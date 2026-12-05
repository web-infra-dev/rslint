/**
 * Per-file `eslint-disable` / `rslint-disable` / `*-enable` diagnostic filter.
 *
 * Mirrors both ESLint v10's independent block/line suppression semantics and
 * Go's `internal/rule/disable_manager.go`:
 *
 *   1. Block directives (`/* eslint-disable rule *\/` ... `/* eslint-enable
 *      rule *\/`) form an ordered stream of open-ended disable/enable events
 *      compared against `diagnostic.startPos`.
 *   2. Line directives (`// eslint-disable-line`,
 *      `// eslint-disable-next-line`) are indexed directly by 1-based target
 *      line number (`Map<line, Set<ruleId> | null>`), avoiding synthetic
 *      offset-interval clamping around EOF or same-line directive collisions.
 *
 * Block and line directives are independent: a line directive never clears an
 * active block disable, and a block enable never clears a line disable.
 * Unused-directive reporting is intentionally omitted (making line-then-block
 * suppression order-independent), and line lookup uses the diagnostic's clamped
 * UTF-16 `startPos` to match Go's offset-based `DisableManager`.
 */

import type { Comment } from '../../languages/js/token-builder.js';
import type { Diagnostic } from './diagnostic-builder.js';
import { offsetToLineColumn } from '../../languages/js/positions.js';
import {
  parseDirectiveRuleIds,
  parseInlineDirective,
} from '../source-code/directive-comments.js';

interface BlockDirective {
  type: 'disable' | 'enable';
  pos: number;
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
  comments: readonly Comment[];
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

  const { blockDirectives, lineDisabled } = collectDirectives(opts.comments);

  if (blockDirectives.length === 0 && lineDisabled.size === 0) {
    return opts.diagnostics.slice();
  }

  const out: Diagnostic[] = [];
  for (const d of opts.diagnostics) {
    if (
      lineDisabled.size > 0 &&
      isLineDisabled(lineDisabled, d, opts.lineStartOffsets)
    ) {
      continue;
    }
    if (blockDirectives.length > 0 && isBlockDisabled(blockDirectives, d)) {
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

function collectDirectives(comments: readonly Comment[]): CollectedDirectives {
  const blockDirectives: BlockDirective[] = [];
  const lineDisabled = new Map<number, LineDisableEntry>();

  for (const c of comments) {
    const parsed = parseInlineDirective(c);
    if (!parsed || parsed.disableKind === null) continue;

    if (
      parsed.disableKind === 'disable-line' &&
      c.loc.start.line !== c.loc.end.line
    ) {
      continue;
    }

    const ruleIds = parseDirectiveRuleIds(parsed.value);

    if (parsed.disableKind === 'disable' || parsed.disableKind === 'enable') {
      pushPerRule(blockDirectives, parsed.disableKind, c.range[0], ruleIds);
    } else {
      // `disable-next-line` anchors on `loc.end.line + 1` so a multi-line
      // block comment suppresses the line after it closes; `disable-line`
      // targets its own line (`loc.start.line`).
      const targetLine =
        parsed.disableKind === 'disable-line'
          ? c.loc.start.line
          : c.loc.end.line + 1;
      addLineDisable(lineDisabled, targetLine, ruleIds);
    }
  }

  blockDirectives.sort(byPos);
  return { blockDirectives, lineDisabled };
}

function byPos(a: BlockDirective, b: BlockDirective): number {
  return a.pos - b.pos;
}

function pushPerRule(
  dst: BlockDirective[],
  type: 'disable' | 'enable',
  pos: number,
  ruleIds: string[] | null,
): void {
  if (ruleIds === null) {
    dst.push({ type, pos, ruleId: null });
    return;
  }
  for (const r of ruleIds) dst.push({ type, pos, ruleId: r });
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
  diagnostic: Diagnostic,
  lineStartOffsets: readonly number[],
): boolean {
  const line =
    lineStartOffsets.length === 0
      ? 1
      : offsetToLineColumn(diagnostic.startPos, lineStartOffsets).line;
  const entry = lineDisabled.get(line);
  if (entry === undefined) return false;
  return entry === null || entry.has(diagnostic.ruleName);
}

function isBlockDisabled(
  sortedDirectives: readonly BlockDirective[],
  diagnostic: Diagnostic,
): boolean {
  let active = 0;
  for (let i = 0; i < sortedDirectives.length; i++) {
    const dir = sortedDirectives[i];
    if (dir.pos > diagnostic.startPos) break;
    if (dir.ruleId === null || dir.ruleId === diagnostic.ruleName) {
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
