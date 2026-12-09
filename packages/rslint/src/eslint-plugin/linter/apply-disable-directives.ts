/**
 * Per-file `eslint-disable` / `rslint-disable` / `*-enable` diagnostic filter.
 *
 * Mirrors ESLint v10's independent block/line suppression semantics using
 * declared 1-based line / 0-based column locations:
 *
 *   1. Block directives (`/* eslint-disable rule *\/` ... `/* eslint-enable
 *      rule *\/`) form an ordered stream of open-ended disable/enable events
 *      compared against each diagnostic's declared `(line, column)`.
 *   2. Line directives (`// eslint-disable-line`,
 *      `// eslint-disable-next-line`) are indexed directly by 1-based target
 *      line number (`Map<line, Set<ruleId> | null>`), matching ESLint's
 *      half-open 0-based interval `[(L, 0), (L + 1, -1))` (`column >= 0` on
 *      line `L`, `column < -1` on line `L + 1`, while `column === -1` falls
 *      between both intervals and stays unsuppressed — preserving ESLint's
 *      `column: -1` bypass used by rules like `unicorn/no-abusive-eslint-disable`
 *      and `@eslint-community/eslint-comments/no-unlimited-disable`).
 *
 * Directives are consumed via the engine-private `getEngineDisableDirectives()`
 * snapshot so comments are parsed at most once per file and plugin mutations
 * to `sourceCode.getDisableDirectives()` cannot affect suppression. Unused-directive
 * reporting is intentionally omitted (making line-then-block suppression
 * order-independent).
 */

import {
  getDiagnosticStartLoc,
  type Diagnostic,
} from './diagnostic-builder.js';
import {
  offsetToLineColumn,
  type LocPosition,
} from '../../languages/js/positions.js';
import {
  parseDirectiveRuleIds,
  type EngineDisableDirective,
} from '../source-code/directive-comments.js';

interface BlockDirective {
  type: 'disable' | 'enable';
  line: number;
  column: number;
  // null = applies to all rules; otherwise the specific rule id this
  // directive targets.
  ruleId: string | null;
  // Monotonic index in the `(line, column)`-sorted directive stream, used to
  // tie-break wildcard (`ruleId === null`) vs rule-specific events in O(1).
  order: number;
}

interface BlockDirectiveIndex {
  readonly wildcards: readonly BlockDirective[];
  readonly byRule: ReadonlyMap<string, readonly BlockDirective[]>;
}

// Below these thresholds, linear scan avoids allocating the per-rule bucket
// Map and wrapper arrays so cold/small files pay zero extra allocations.
const BLOCK_INDEX_MIN_DIRECTIVES = 5;
const BLOCK_INDEX_MIN_DIAGNOSTICS = 2;

/**
 * Per-line suppression entry: `null` suppresses all rules on that line;
 * otherwise a `Set` of specific rule names suppressed on that line.
 */
type LineDisableEntry = Set<string> | null;

export interface ApplyDisableOptions {
  directives: readonly EngineDisableDirective[];
  diagnostics: readonly Diagnostic[];
  lineStartOffsets: readonly number[];
}

/**
 * Returns a new diagnostic array with every diagnostic suppressed by an
 * `eslint-disable` / `rslint-disable` / `*-disable-line` / `*-disable-next-line`
 * directive removed.
 *
 * Pure function — does not mutate inputs.
 */
export function applyDisableDirectives(
  opts: ApplyDisableOptions,
): Diagnostic[] {
  if (opts.diagnostics.length === 0) return [];
  if (opts.directives.length === 0) return opts.diagnostics.slice();

  const { blockDirectives, lineDisabled, hasNaNBlockLoc } = collectDirectives(
    opts.directives,
  );

  const hasBlocks = blockDirectives !== undefined && blockDirectives.length > 0;
  const hasLines = lineDisabled !== undefined && lineDisabled.size > 0;
  if (!hasBlocks && !hasLines) {
    return opts.diagnostics.slice();
  }

  const blockIndex =
    hasBlocks &&
    !hasNaNBlockLoc &&
    blockDirectives.length >= BLOCK_INDEX_MIN_DIRECTIVES &&
    opts.diagnostics.length >= BLOCK_INDEX_MIN_DIAGNOSTICS
      ? buildBlockDirectiveIndex(blockDirectives)
      : undefined;

  const out: Diagnostic[] = [];
  for (const d of opts.diagnostics) {
    const loc =
      getDiagnosticStartLoc(d) ??
      (opts.lineStartOffsets.length === 0
        ? { line: 1, column: d.startPos }
        : offsetToLineColumn(d.startPos, opts.lineStartOffsets));
    if (hasLines && isLineDisabled(lineDisabled, loc, d.ruleName)) {
      continue;
    }
    if (
      hasBlocks &&
      (blockIndex !== undefined
        ? isBlockDisabledIndexed(blockIndex, loc, d.ruleName)
        : isBlockDisabled(blockDirectives, loc, d.ruleName))
    ) {
      continue;
    }
    out.push(d);
  }
  return out;
}

// ─────────────────────────────────────────────────────────────────────
// Internals
// ─────────────────────────────────────────────────────────────────────

interface CollectedDirectives {
  blockDirectives: BlockDirective[] | undefined;
  lineDisabled: Map<number, LineDisableEntry> | undefined;
  hasNaNBlockLoc: boolean;
}

function collectDirectives(
  directives: readonly EngineDisableDirective[],
): CollectedDirectives {
  let blockDirectives: BlockDirective[] | undefined;
  let lineDisabled: Map<number, LineDisableEntry> | undefined;
  let hasNaNBlockLoc = false;

  for (const d of directives) {
    const ruleIds = parseDirectiveRuleIds(d.value);

    if (d.type === 'disable' || d.type === 'enable') {
      blockDirectives ??= [];
      if (Number.isNaN(d.startLine) || Number.isNaN(d.startColumn)) {
        hasNaNBlockLoc = true;
      }
      pushPerRule(blockDirectives, d.type, d.startLine, d.startColumn, ruleIds);
    } else {
      // `disable-next-line` anchors on `endLine + 1` so a multi-line block
      // comment suppresses the line after it closes; `disable-line` targets
      // its own line (`startLine`).
      lineDisabled ??= new Map<number, LineDisableEntry>();
      const targetLine =
        d.type === 'disable-line' ? d.startLine : d.endLine + 1;
      addLineDisable(lineDisabled, targetLine, ruleIds);
    }
  }

  if (blockDirectives !== undefined && blockDirectives.length > 1) {
    blockDirectives.sort(byLoc);
  }
  return { blockDirectives, lineDisabled, hasNaNBlockLoc };
}

function byLoc(a: BlockDirective, b: BlockDirective): number {
  return a.line - b.line || a.column - b.column;
}

function pushPerRule(
  dst: BlockDirective[],
  type: 'disable' | 'enable',
  line: number,
  column: number,
  ruleIds: string[] | null,
): void {
  if (ruleIds === null) {
    dst.push({ type, line, column, ruleId: null, order: 0 });
    return;
  }
  for (const r of ruleIds) {
    dst.push({ type, line, column, ruleId: r, order: 0 });
  }
}

function buildBlockDirectiveIndex(
  sortedDirectives: BlockDirective[],
): BlockDirectiveIndex {
  const wildcards: BlockDirective[] = [];
  const byRule = new Map<string, BlockDirective[]>();
  for (let i = 0; i < sortedDirectives.length; i++) {
    const dir = sortedDirectives[i];
    dir.order = i;
    if (dir.ruleId === null) {
      wildcards.push(dir);
    } else {
      const bucket = byRule.get(dir.ruleId);
      if (bucket !== undefined) {
        bucket.push(dir);
      } else {
        byRule.set(dir.ruleId, [dir]);
      }
    }
  }
  return { wildcards, byRule };
}

function findLastAtOrBefore(
  arr: readonly BlockDirective[],
  line: number,
  column: number,
): BlockDirective | undefined {
  if (Number.isNaN(line)) return undefined;
  let lo = 0;
  let hi = arr.length;
  if (Number.isNaN(column)) {
    // When `loc.column` is NaN (omitted column on `context.report({ loc: { line } })`),
    // `dir.column <= NaN` is always false, so only `dir.line < loc.line` fires.
    while (lo < hi) {
      const mid = (lo + hi) >>> 1;
      if (arr[mid].line < line) {
        lo = mid + 1;
      } else {
        hi = mid;
      }
    }
  } else {
    while (lo < hi) {
      const mid = (lo + hi) >>> 1;
      const dir = arr[mid];
      if (dir.line < line || (dir.line === line && dir.column <= column)) {
        lo = mid + 1;
      } else {
        hi = mid;
      }
    }
  }
  return lo > 0 ? arr[lo - 1] : undefined;
}

/**
 * O(log B_wildcard + log B_rule) equivalent of `isBlockDisabled`.
 *
 * In ESLint v10's block-directive state machine, any matching `disable`
 * increments active > 0 and any matching `enable` resets active = 0 (not a
 * decrement). Consequently, whether `ruleName` is suppressed at `loc` depends
 * strictly on whether the latest matching directive at or before `loc` (across
 * `{ ruleId === null } ∪ { ruleId === ruleName }` ordered by `order`) has
 * `type === 'disable'`.
 */
function isBlockDisabledIndexed(
  index: BlockDirectiveIndex,
  loc: LocPosition,
  ruleName: string,
): boolean {
  const w =
    index.wildcards.length > 0
      ? findLastAtOrBefore(index.wildcards, loc.line, loc.column)
      : undefined;
  const ruleBucket = index.byRule.get(ruleName);
  const r =
    ruleBucket !== undefined
      ? findLastAtOrBefore(ruleBucket, loc.line, loc.column)
      : undefined;
  if (w === undefined) return r !== undefined && r.type === 'disable';
  if (r === undefined) return w.type === 'disable';
  return (w.order > r.order ? w.type : r.type) === 'disable';
}

function addLineDisable(
  dst: Map<number, LineDisableEntry>,
  line: number,
  ruleIds: string[] | null,
): void {
  if (ruleIds === null) {
    dst.set(line, null);
    return;
  }
  const existing = dst.get(line);
  if (existing === null) return; // already wildcard-disabled
  if (existing === undefined) {
    dst.set(line, new Set(ruleIds));
    return;
  }
  for (const r of ruleIds) existing.add(r);
}

function isLineDisabled(
  lineDisabled: ReadonlyMap<number, LineDisableEntry>,
  loc: LocPosition,
  ruleName: string,
): boolean {
  // Exact match to ESLint's `compareLocations(event, problem) <= 0` over line
  // `L`'s disable at `(L, 0)` and closing enable at `(L + 1, -1)`:
  //   - `loc.column >= 0`: line `L`'s disable has fired (and its enable on
  //     `L + 1` has not), so consult `loc.line`.
  //   - `!(loc.column >= -1)` (i.e. `< -1` or `NaN`): line `loc.line - 1`'s
  //     disable has fired and its closing enable `(loc.line, -1)` has not, so
  //     consult `loc.line - 1`.
  //   - Otherwise (`[-1, 0)`): line `loc.line - 1` is already closed and
  //     `loc.line` has not opened yet.
  let targetLine: number;
  if (loc.column >= 0) {
    targetLine = loc.line;
  } else if (!(loc.column >= -1)) {
    targetLine = loc.line - 1;
  } else {
    return false;
  }
  const entry = lineDisabled.get(targetLine);
  if (entry === undefined) return false;
  return entry === null || entry.has(ruleName);
}

function isBlockDisabled(
  sortedDirectives: readonly BlockDirective[],
  loc: LocPosition,
  ruleName: string,
): boolean {
  let active = 0;
  for (let i = 0; i < sortedDirectives.length; i++) {
    const dir = sortedDirectives[i];
    if (!(
      dir.line < loc.line ||
      (dir.line === loc.line && dir.column <= loc.column)
    )) {
      break;
    }
    if (dir.ruleId === null || dir.ruleId === ruleName) {
      if (dir.type === 'disable') {
        active++;
      } else {
        // ESLint's `disableDirectivesForProblem = []` — any matching
        // `enable` resets the active count to 0 (not a decrement).
        active = 0;
      }
    }
  }
  return active > 0;
}
