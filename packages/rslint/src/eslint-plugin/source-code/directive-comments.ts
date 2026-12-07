import { ConfigCommentParser } from '@eslint/plugin-kit';
import type { Comment } from '../../languages/js/token-builder.js';

// Single shared stateless parser from `@eslint/plugin-kit` (the same one ESLint
// v10 uses internally) so `getInlineConfigNodes`, `getDisableDirectives`, and
// `applyDisableDirectives` agree on every comment, prefix, and Unicode whitespace.
const parser = new ConfigCommentParser();

export type DisableDirectiveKind =
  'disable' | 'enable' | 'disable-line' | 'disable-next-line';

export interface ParsedInlineDirective {
  readonly label: string;
  readonly value: string;
  readonly justification: string;
  readonly disableKind: DisableDirectiveKind | null;
}

export interface DisableDirective {
  type: DisableDirectiveKind;
  node: Comment;
  value: string;
  justification: string;
}

/**
 * Engine-private disable/enable directive snapshot with frozen coordinates.
 * Kept separate from the plugin-visible `SourceCode.getDisableDirectives()`
 * objects so mutating the public array or directive fields cannot alter
 * suppression for other rules.
 */
export interface EngineDisableDirective {
  readonly type: DisableDirectiveKind;
  readonly value: string;
  readonly startLine: number;
  readonly startColumn: number;
  readonly endLine: number;
}

const DISABLE_LABEL_KIND: ReadonlyMap<string, DisableDirectiveKind> = new Map([
  ['eslint-disable', 'disable'],
  ['rslint-disable', 'disable'],
  ['eslint-enable', 'enable'],
  ['rslint-enable', 'enable'],
  ['eslint-disable-line', 'disable-line'],
  ['rslint-disable-line', 'disable-line'],
  ['eslint-disable-next-line', 'disable-next-line'],
  ['rslint-disable-next-line', 'disable-next-line'],
]);

const INLINE_CONFIG_LABELS = new Set<string>([
  ...DISABLE_LABEL_KIND.keys(),
  'eslint',
  'eslint-env',
  'global',
  'globals',
  'exported',
]);

/**
 * Parse a comment if it is a valid inline ESLint/Rslint configuration or
 * disable directive comment.
 *
 * Enforces ESLint v10's carrier rules:
 *   - `Shebang` comments are never directives.
 *   - `Line` comments are valid only for `*-disable-line` / `*-disable-next-line`.
 *   - `Block` comments accept any recognized inline-config label.
 */
export function parseInlineDirective(
  type: Comment['type'],
  value: string,
): ParsedInlineDirective | null {
  if (type !== 'Line' && type !== 'Block') return null;

  const parsed = parser.parseDirective(value);
  if (!parsed || !INLINE_CONFIG_LABELS.has(parsed.label)) return null;

  const disableKind = DISABLE_LABEL_KIND.get(parsed.label) ?? null;
  if (
    type === 'Line' &&
    disableKind !== 'disable-line' &&
    disableKind !== 'disable-next-line'
  ) {
    return null;
  }

  return {
    label: parsed.label,
    value: parsed.value,
    justification: parsed.justification,
    disableKind,
  };
}

/**
 * Parse the comma-separated rule list from a disable/enable directive's value.
 * Returns `null` when no rule names are listed (wildcard: applies to all rules).
 */
export function parseDirectiveRuleIds(value: string): string[] | null {
  const trimmed = value.trim();
  if (trimmed === '') return null;
  const ids = Object.keys(parser.parseListConfig(trimmed));
  return ids.length === 0 ? null : ids;
}

/**
 * Parse a `/* global ... *\/` / `/* globals ... *\/` directive's value into a
 * map of global name to raw access string (or `null` when omitted, which
 * ESLint normalizes to `'readonly'`).
 */
export function parseGlobalComment(
  value: string,
): Record<string, string | null> {
  return parser.parseStringConfig(value);
}

/**
 * Parse an `/* exported ... *\/` directive's value into the declared global
 * variable names (matching ESLint v10's `ConfigCommentParser.parseListConfig`).
 */
export function parseExportedComment(value: string): string[] {
  return Object.keys(parser.parseListConfig(value));
}
