/**
 * Rebuild ESLint Token objects from Go-projected token columns with UTF-16
 * offsets. Go uses the Program AST to disambiguate regex, template and JSX
 * tokens. Values come from the exact frame source; loc and regex metadata
 * follow ESLint's token API.
 *
 * SourceCode builds queried tokens on demand and uses the full rebuild when
 * exposing a complete array. Files whose rules never touch tokens pay nothing here.
 */
import {
  createLineCursor,
  offsetToLineColumn,
  type LineCursor,
  type SourceLocation,
} from './positions.js';
import { decodeJsxText } from './decode-entities.js';

export type TokenType =
  | 'Identifier'
  | 'PrivateIdentifier'
  | 'Keyword'
  | 'Punctuator'
  | 'String'
  | 'Numeric'
  | 'RegularExpression'
  | 'Template'
  | 'Boolean'
  | 'Null'
  | 'JSXIdentifier'
  | 'JSXText';

export interface Token {
  type: TokenType;
  value: string;
  range: [number, number];
  loc: SourceLocation;
  /**
   * Only on `RegularExpression` tokens — espree's shape. Plugins (`eslint-plugin-regexp`,
   * core `no-invalid-regexp` / `prefer-regex-literals`) read `token.regex.{pattern,flags}`.
   */
  regex?: { pattern: string; flags: string };
}

export interface Comment {
  // ESLint v10's three comment kinds. `Shebang` is a leading `#!` line.
  type: 'Line' | 'Block' | 'Shebang';
  value: string;
  range: [number, number];
  loc: SourceLocation;
}

// Identifier, PrivateIdentifier and JSXText each have two value modes:
// Espree's decoded JS value, and TypeScript ESTree's verbatim source value
// (plus verbatim JSX attribute strings).
const TYPE_BY_CODE: readonly TokenType[] = [
  'Identifier', // 0   Espree identifier → unicode-escape-decoded value
  'Keyword', // 1      Keyword (incl. Espree escaped static/let/yield → decoded)
  'Punctuator', // 2
  'String', // 3
  'Numeric', // 4
  'RegularExpression', // 5
  'Template', // 6
  'Boolean', // 7
  'Null', // 8
  'PrivateIdentifier', // 9   Espree private identifier → '#' stripped, escapes decoded
  'JSXIdentifier', // 10
  'JSXText', // 11  Espree JsxText → entity-decoded + CRLF-folded value
  'JSXText', // 12  JSX attribute strings and TSESTree JSXText → verbatim source
  'Identifier', // 13  TSESTree identifier → verbatim source
  'PrivateIdentifier', // 14  TSESTree private identifier → '#' stripped, verbatim source
];

// Value side-paths keyed by code (everything else is a verbatim slice).
const CODE_IDENTIFIER = 0;
const CODE_KEYWORD = 1;
const CODE_REGEXP = 5;
const CODE_PRIVATE_IDENTIFIER = 9;
const CODE_JSX_TEXT = 11;
const CODE_PRIVATE_IDENTIFIER_RAW = 14;

function parseRegexLiteral(raw: string): { pattern: string; flags: string } {
  if (raw.charCodeAt(0) !== 47 /* / */) {
    return { pattern: '', flags: '' };
  }
  const lastSlash = raw.lastIndexOf('/');
  if (lastSlash <= 0) {
    return { pattern: '', flags: '' };
  }
  for (let i = lastSlash + 1; i < raw.length; i++) {
    const ch = raw.charCodeAt(i);
    if (ch < 97 /* a */ || ch > 122 /* z */) {
      return { pattern: '', flags: '' };
    }
  }
  return {
    pattern: raw.slice(1, lastSlash),
    flags: raw.slice(lastSlash + 1),
  };
}

/**
 * Rebuild the token array from projected columns. `text` is the Program source
 * (BOM-stripped) so `slice(range)` recovers values verbatim. `lso` is the line-
 * start-offset table for lazy loc.
 */
export function buildTokens(
  types: Uint8Array,
  starts: Uint32Array,
  ends: Uint32Array,
  text: string,
  lso: readonly number[],
): Token[] {
  const n = types.length;
  const out: Token[] = new Array(n);
  const cursor = createLineCursor(lso);
  for (let i = 0; i < n; i++) {
    const start = starts[i];
    const end = ends[i];
    out[i] = materializeToken(
      types[i],
      start,
      end,
      text,
      cursor.locFromRange(start, end),
    );
  }
  return out;
}

/** Materialize one ordinary token from the owned language columns. */
export function buildToken(
  code: number,
  start: number,
  end: number,
  text: string,
  lso: readonly number[],
  cursor?: LineCursor,
): Token {
  let loc: SourceLocation;
  if (cursor !== undefined) {
    loc = cursor.locFromRange(start, end);
  } else {
    const startLoc = offsetToLineColumn(start, lso);
    const lineIdx = startLoc.line - 1;
    const curStart = lso[lineIdx];
    const nextStart = lineIdx + 1 < lso.length ? lso[lineIdx + 1] : Infinity;
    loc = {
      start: startLoc,
      end:
        end >= curStart && end < nextStart
          ? { line: startLoc.line, column: end - curStart }
          : offsetToLineColumn(end, lso),
    };
  }
  return materializeToken(code, start, end, text, loc);
}

function materializeToken(
  code: number,
  start: number,
  end: number,
  text: string,
  loc: SourceLocation,
): Token {
  const raw = text.slice(start, end);

  let value = raw;
  let regex: { pattern: string; flags: string } | undefined;
  switch (code) {
    case CODE_PRIVATE_IDENTIFIER:
      // Espree strips leading '#' and decodes unicode escapes (`#f\u006fo` → `foo`).
      value = raw.slice(1);
      if (value.includes('\\')) value = decodeIdentEscapes(value);
      break;
    case CODE_PRIVATE_IDENTIFIER_RAW:
      // TSESTree strips leading '#' and keeps raw source spelling (`#f\u006fo` → `f\u006fo`).
      value = raw.slice(1);
      break;
    case CODE_IDENTIFIER:
    case CODE_KEYWORD:
      // Espree decodes unicode escapes in identifier values and in escaped
      // `static`/`let`/`yield` keywords (`st\u0061tic` → `static`). Valid
      // TSESTree keywords never contain escapes.
      if (raw.includes('\\')) value = decodeIdentEscapes(raw);
      break;
    case CODE_JSX_TEXT:
      value = decodeJsxText(raw); // entity decode + CRLF→LF (JSX text only, NOT attr string)
      break;
    case CODE_REGEXP: {
      regex = parseRegexLiteral(raw);
      break;
    }
    // default (incl. raw JSXText=12 and TSESTree Identifier=13): value is the verbatim slice.
  }

  const tok: Token = {
    type: TYPE_BY_CODE[code],
    value,
    range: [start, end],
    loc,
  };
  if (regex !== undefined) tok.regex = regex;
  return tok;
}

// ── identifier unicode-escape decoding ───────────────────────────────
// Migrated from the deleted hand-written tokenizer. espree resolves `\uXXXX` / `\u{…}` in an
// identifier's value while keeping `range` over the raw source span.

function decodeIdentEscapes(raw: string): string {
  let out = '';
  let i = 0;
  const n = raw.length;
  while (i < n) {
    if (
      raw.charCodeAt(i) === 92 /* \ */ &&
      raw.charCodeAt(i + 1) === 117 /* u */
    ) {
      const dec = decodeOneEscape(raw, i);
      if (dec != null) {
        out += String.fromCodePoint(dec.codepoint);
        i = dec.next;
        continue;
      }
    }
    out += raw[i];
    i++;
  }
  return out;
}

/** Decode a single `\uXXXX` / `\u{…}` escape at `i`, or null if malformed. */
function decodeOneEscape(
  raw: string,
  i: number,
): { codepoint: number; next: number } | null {
  // \u{HexDigits} variable-length form (ECMAScript allows leading zeros, e.g. \u{00000061})
  if (raw.charCodeAt(i + 2) === 123 /* { */) {
    let j = i + 3;
    let cp = 0;
    while (j < raw.length) {
      const digit = hexDigitValue(raw.charCodeAt(j));
      if (digit < 0) break;
      cp = (cp << 4) | digit;
      if (cp > 0x10ffff) return null;
      j++;
    }
    if (j === i + 3 || raw.charCodeAt(j) !== 125 /* } */) return null;
    return { codepoint: cp, next: j + 1 };
  }
  // \uXXXX fixed 4-hex form
  if (i + 6 > raw.length) return null;
  let cp = 0;
  for (let k = 0; k < 4; k++) {
    const digit = hexDigitValue(raw.charCodeAt(i + 2 + k));
    if (digit < 0) return null;
    cp = (cp << 4) | digit;
  }
  return { codepoint: cp, next: i + 6 };
}

function hexDigitValue(ch: number): number {
  if (ch >= 48 && ch <= 57) return ch - 48;
  if (ch >= 65 && ch <= 70) return ch - 55;
  if (ch >= 97 && ch <= 102) return ch - 87;
  return -1;
}

/**
 * One entry of a sorted, non-overlapping source stream. The two lookups below run over the
 * code-token array, the comment array, and the merged tokens+comments stream alike, so they
 * take this shape rather than `Token`.
 */
export interface Span {
  range: [number, number];
}

/**
 * Index of the first span starting at or after `offset` (binary search on `range[0]`), or
 * -1 if none. Migrated from the deleted tokenizer; used by the SourceCode token and comment
 * getters.
 */
export function spanIndexStartingAtOrAfter(
  spans: readonly Span[],
  offset: number,
): number {
  let lo = 0;
  let hi = spans.length;
  while (lo < hi) {
    const mid = (lo + hi) >> 1;
    if (spans[mid].range[0] < offset) lo = mid + 1;
    else hi = mid;
  }
  return lo < spans.length ? lo : -1;
}

/**
 * Index of the LAST span whose `range[1]` is at or before `offset`, or -1 if none. The
 * end-bounded counterpart to `spanIndexStartingAtOrAfter`.
 *
 * Binary search is valid on `range[1]` for the same reason it is on `range[0]`: the stream
 * is sorted by start and its entries never overlap, so ends are increasing too. Callers
 * must therefore pass one of those streams and not an arbitrarily-ordered array.
 */
export function spanIndexEndingAtOrBefore(
  spans: readonly Span[],
  offset: number,
): number {
  let lo = 0;
  let hi = spans.length;
  while (lo < hi) {
    const mid = (lo + hi) >> 1;
    if (spans[mid].range[1] <= offset) lo = mid + 1;
    else hi = mid;
  }
  return lo - 1;
}
