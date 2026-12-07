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
}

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

  const { blockDirectives, lineDisabled } = collectDirectives(opts.directives);

  if (blockDirectives.length === 0 && lineDisabled.size === 0) {
    return opts.diagnostics.slice();
  }

  const out: Diagnostic[] = [];
  for (const d of opts.diagnostics) {
    const loc =
      getDiagnosticStartLoc(d) ??
      (opts.lineStartOffsets.length === 0
        ? { line: 1, column: d.startPos }
        : offsetToLineColumn(d.startPos, opts.lineStartOffsets));
    if (
      lineDisabled.size > 0 &&
      isLineDisabled(lineDisabled, loc, d.ruleName)
    ) {
      continue;
    }
    if (
      blockDirectives.length > 0 &&
      isBlockDisabled(blockDirectives, loc, d.ruleName)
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
  blockDirectives: BlockDirective[];
  lineDisabled: Map<number, LineDisableEntry>;
}

function collectDirectives(
  directives: readonly EngineDisableDirective[],
): CollectedDirectives {
  const blockDirectives: BlockDirective[] = [];
  const lineDisabled = new Map<number, LineDisableEntry>();

  for (const d of directives) {
    const ruleIds = parseDirectiveRuleIds(d.value);

    if (d.type === 'disable' || d.type === 'enable') {
      pushPerRule(blockDirectives, d.type, d.startLine, d.startColumn, ruleIds);
    } else {
      // `disable-next-line` anchors on `endLine + 1` so a multi-line block
      // comment suppresses the line after it closes; `disable-line` targets
      // its own line (`startLine`).
      const targetLine =
        d.type === 'disable-line' ? d.startLine : d.endLine + 1;
      addLineDisable(lineDisabled, targetLine, ruleIds);
    }
  }

  blockDirectives.sort(byLoc);
  return { blockDirectives, lineDisabled };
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
    dst.push({ type, line, column, ruleId: null });
    return;
  }
  for (const r of ruleIds) dst.push({ type, line, column, ruleId: r });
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
