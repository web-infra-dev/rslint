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
  readonly type: 'disable' | 'enable';
  readonly line: number;
  readonly column: number;
  readonly order: number;
}

// The null bucket holds wildcard events. A rule queries only that bucket and its own.
type BlockIndex = Map<string | null, BlockDirective[]>;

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

  let lineDisabled: Map<number, LineDisableEntry> | undefined;
  let hasBlocks = false;
  for (const d of opts.directives) {
    if (d.type === 'disable' || d.type === 'enable') {
      hasBlocks = true;
      continue;
    }
    const line = d.type === 'disable-line' ? d.startLine : d.endLine + 1;
    addLineDisable(
      (lineDisabled ??= new Map<number, LineDisableEntry>()),
      line,
      parseDirectiveRuleIds(d.value),
    );
  }

  let blocks: BlockIndex | undefined;
  const out: Diagnostic[] = [];
  for (const d of opts.diagnostics) {
    const loc =
      getDiagnosticStartLoc(d) ??
      (opts.lineStartOffsets.length === 0
        ? { line: 1, column: d.startPos }
        : offsetToLineColumn(d.startPos, opts.lineStartOffsets));
    if (lineDisabled && isLineDisabled(lineDisabled, loc, d.ruleName)) continue;
    if (hasBlocks) {
      // Avoid even parsing block rule IDs when line directives cover every report.
      blocks ??= indexBlocks(opts.directives);
      const wildcard = lastAtOrBefore(blocks.get(null), loc);
      const rule = lastAtOrBefore(blocks.get(d.ruleName), loc);
      // Any matching enable resets suppression, so the last matching event wins.
      const last =
        !wildcard || (rule && byLoc(wildcard, rule) < 0) ? rule : wildcard;
      if (last?.type === 'disable') continue;
    }
    out.push(d);
  }
  return out;
}

function byLoc(a: BlockDirective, b: BlockDirective): number {
  return a.line - b.line || a.column - b.column || a.order - b.order;
}

function indexBlocks(
  directives: readonly EngineDisableDirective[],
): BlockIndex {
  const index: BlockIndex = new Map();
  for (let order = 0; order < directives.length; order++) {
    const d = directives[order];
    if (d.type !== 'disable' && d.type !== 'enable') continue;
    const event: BlockDirective = {
      type: d.type,
      line: d.startLine,
      column: d.startColumn,
      order,
    };
    for (const rule of parseDirectiveRuleIds(d.value) ?? [null]) {
      const bucket = index.get(rule);
      if (bucket) bucket.push(event);
      else index.set(rule, [event]);
    }
  }
  for (const bucket of index.values()) {
    if (bucket.length > 1) bucket.sort(byLoc);
  }
  return index;
}

function lastAtOrBefore(
  events: readonly BlockDirective[] | undefined,
  loc: Readonly<LocPosition>,
): BlockDirective | undefined {
  if (!events) return undefined;
  let lo = 0;
  let hi = events.length;
  while (lo < hi) {
    const mid = (lo + hi) >>> 1;
    const d = events[mid];
    // An omitted report column (NaN) excludes every event on that same line.
    if (d.line < loc.line || (d.line === loc.line && d.column <= loc.column))
      lo = mid + 1;
    else hi = mid;
  }
  return events[lo - 1];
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
