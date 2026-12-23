import assert from 'node:assert/strict';
import type { Diagnostic, LintResponse } from '@rslint/core/internal';

export interface ReparseTarget {
  output: string;
  label: string;
}

const SYNTAX_RULE_NAME = /^TypeScript\(TS\d+\)$/;
const MAX_FULL_OUTPUT_LENGTH = 1_000;
const MAX_FULL_OUTPUT_LINES = 20;
const MAX_SNIPPET_LINE_LENGTH = 200;
const SNIPPET_CONTEXT_LINES = 4;

/**
 * Reports whether a diagnostic from rslint's `--api` (which never runs
 * semantic type-checking) is a tsgo syntactic diagnostic.
 */
export function isSyntaxDiagnostic(
  diagnostic: Pick<Diagnostic, 'ruleName'>,
): boolean {
  return SYNTAX_RULE_NAME.test(diagnostic.ruleName);
}

function isMidSurrogatePair(text: string, pos: number): boolean {
  if (pos <= 0 || pos >= text.length) return false;
  const prev = text.charCodeAt(pos - 1);
  const next = text.charCodeAt(pos);
  return prev >= 0xd800 && prev <= 0xdbff && next >= 0xdc00 && next <= 0xdfff;
}

function clamp(value: number, min: number, max: number): number {
  return Math.min(Math.max(value, min), max);
}

function formatSnippetLine(
  line: string,
  maxLength: number,
  focusColumn?: number,
): string {
  if (line.length <= maxLength) {
    return line;
  }
  let start = 0;
  let end = maxLength;
  if (focusColumn !== undefined && Number.isFinite(focusColumn)) {
    const focus = clamp(Math.trunc(focusColumn) - 1, 0, line.length);
    start = clamp(
      focus - Math.floor(maxLength / 2),
      0,
      line.length - maxLength,
    );
    end = start + maxLength;
  }
  if (isMidSurrogatePair(line, start)) {
    start += 1;
  }
  if (isMidSurrogatePair(line, end)) {
    end -= 1;
  }
  if (start > end) {
    start = end;
  }
  const leading = start > 0 ? '...' : '';
  const trailing = end < line.length ? '...' : '';
  return `${leading}${line.slice(start, end)}${trailing}`;
}

function formatOutputSnippet(
  output: string,
  firstErrorLine: number | undefined,
  firstErrorColumn: number | undefined,
): string {
  const lines = output.split(/\r\n|[\r\n\u2028\u2029]/);
  if (
    output.length <= MAX_FULL_OUTPUT_LENGTH &&
    lines.length <= MAX_FULL_OUTPUT_LINES
  ) {
    return output;
  }
  const lineNumber =
    firstErrorLine !== undefined && Number.isFinite(firstErrorLine)
      ? Math.trunc(firstErrorLine)
      : 1;
  const targetLine = clamp(lineNumber, 1, Math.max(lines.length, 1));
  const start = Math.max(0, targetLine - 1 - SNIPPET_CONTEXT_LINES);
  const end = Math.min(lines.length, targetLine + SNIPPET_CONTEXT_LINES);
  const excerpt = lines
    .slice(start, end)
    .map((line, offset) => {
      const currentLine = start + offset + 1;
      const rendered = formatSnippetLine(
        line,
        MAX_SNIPPET_LINE_LENGTH,
        currentLine === targetLine ? firstErrorColumn : undefined,
      );
      return `${currentLine} | ${rendered}`;
    })
    .join('\n');
  const prefix = start > 0 ? '...\n' : '';
  const suffix = end < lines.length ? '\n...' : '';
  return `${prefix}${excerpt}${suffix}`;
}

/**
 * Formats syntactic diagnostics and the offending output snippet for a clear
 * assertion failure message.
 */
export function formatSyntaxErrors(
  label: string,
  diagnostics: readonly Diagnostic[],
  output: string,
): string {
  const details = diagnostics
    .map(
      (diagnostic) =>
        `  ${diagnostic.range.start.line}:${diagnostic.range.start.column} ${diagnostic.ruleName}: ${diagnostic.message}`,
    )
    .join('\n');
  const firstStart = diagnostics[0]?.range.start;
  const snippet = formatOutputSnippet(
    output,
    firstStart?.line,
    firstStart?.column,
  );
  return `${label} produced invalid syntax:\n${details}\nOutput:\n${snippet}`;
}

/**
 * Asserts that a diagnostic list contains no tsgo syntactic diagnostics.
 */
export function checkNoSyntaxErrors(
  diagnostics: readonly Diagnostic[],
  output: string,
  label: string,
): void {
  const syntaxErrors = diagnostics.filter(isSyntaxDiagnostic);
  if (syntaxErrors.length > 0) {
    assert.fail(formatSyntaxErrors(label, syntaxErrors, output));
  }
}

/**
 * Asserts that a zero-rule re-parse lint response parsed the target file
 * cleanly with no diagnostics.
 */
export function checkParseResult(
  result: Pick<LintResponse, 'fileCount' | 'ruleCount' | 'diagnostics'>,
  output: string,
  label: string,
): void {
  assert.equal(
    result.fileCount,
    1,
    `Expected exactly one parsed file while validating ${label}`,
  );
  assert.equal(
    result.ruleCount,
    0,
    `Expected zero executed rules while validating ${label}`,
  );
  if (result.diagnostics.length > 0) {
    assert.fail(formatSyntaxErrors(label, result.diagnostics, output));
  }
}
