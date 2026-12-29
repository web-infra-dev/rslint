/** Source positions shared by frame decoding, SourceCode, and diagnostics. */
export interface LocPosition {
  line: number;
  column: number;
}

export interface SourceLocation {
  start: LocPosition;
  end: LocPosition;
}

/**
 * Build a line-start-offset table for fast offset → (line, column)
 * conversion. Index 0 holds the offset of line 1's first character (0).
 *
 * Recognises every ECMAScript LineTerminator (§ 11.3): LF (U+000A),
 * CR (U+000D), `\r\n` (one terminator), LS (U+2028), PS (U+2029).
 * `source-code.ts`'s `getLocFromIndex` and the frame decoder both
 * call this so a file containing any of those terminators reports
 * identical `(line, column)` regardless of which surface the caller
 * went through — `node.loc.line` matches `sourceCode.getLocFromIndex(
 * node.range[0]).line` byte-for-byte. Pre-fix this function only
 * split on LF and disagreed with the SourceCode side on bare CR / LS
 * / PS files.
 *
 * Offsets are UTF-16 code-unit indices — the same unit JavaScript
 * strings use natively (`.length`, `.charCodeAt`, `.slice`). The
 * runner operates entirely in this unit; conversion to UTF-8 bytes
 * happens at the IPC boundary when handing diagnostics to the Go
 * side.
 *
 * O(N) over the source text. Reused across all nodes in a single file.
 */
export function buildLineStartOffsets(text: string): number[] {
  const offsets = [0];
  // Fast path for LF-only files: delegate newline search to V8's SIMD
  // StringIndexOf instead of scanning every UTF-16 code unit in JS.
  if (
    !text.includes('\r') &&
    !text.includes('\u2028') &&
    !text.includes('\u2029')
  ) {
    let pos = 0;
    for (;;) {
      const nl = text.indexOf('\n', pos);
      if (nl === -1) break;
      pos = nl + 1;
      offsets.push(pos);
    }
    return offsets;
  }
  for (let i = 0; i < text.length; i++) {
    const ch = text.charCodeAt(i);
    if (ch === 0x0a /* \n */) {
      offsets.push(i + 1);
    } else if (ch === 0x0d /* \r */) {
      // `\r\n` is ONE terminator — skip the trailing LF so the next
      // iteration doesn't count it as a second break.
      if (text.charCodeAt(i + 1) === 0x0a) {
        offsets.push(i + 2);
        i++;
      } else {
        offsets.push(i + 1);
      }
    } else if (ch === 0x2028 /* LS */ || ch === 0x2029 /* PS */) {
      offsets.push(i + 1);
    }
  }
  return offsets;
}

/**
 * Build a UTF-16-code-unit → UTF-8-byte lookup table for the source.
 *
 * Why this exists:
 *
 *   Inside the runner, ranges are UTF-16 code-unit indices — matching
 *   the way JavaScript strings are natively indexed (`.length`,
 *   `.charCodeAt(i)`, `.slice(a, b)`). the frame also carries offsets
 *   in this same UTF-16 unit, so token API / `sourceCode.getText` all
 *   round-trip naturally.
 *
 *   The Go side, however, uses TypeScript's `scanner.GetECMALineAnd
 *   UTF16CharacterOfPosition`, whose `pos` parameter is documented as
 *   a UTF-8 BYTE offset (we verified this empirically — see
 *   `TestScannerPosUnit_UTF8Bytes` in `internal/linter`). Without
 *   converting at the IPC boundary, Go interprets the runner's
 *   utf-16 char offset as a byte position. On ASCII-only files the
 *   two units coincide so nothing's visibly wrong; the moment a file
 *   contains an emoji / CJK / arrow / any multi-byte UTF-8 character,
 *   every diagnostic AFTER that character is reported with a column
 *   shift of (utf8_bytes_consumed_so_far - utf16_units_consumed).
 *
 *   This map provides the conversion: `utf16ToByte[utf16Idx]` is the
 *   UTF-8 byte offset where the character at utf-16 index `utf16Idx`
 *   begins. Callers convert each diagnostic's `startPos`/`endPos`/fix
 *   range right before shipping the result back to Go.
 *
 *   For a surrogate pair (BMP astral chars: emoji etc.), both the high
 *   and low surrogate utf-16 indices map to the SAME byte offset (the
 *   start of the 4-byte UTF-8 sequence). The end-of-string sentinel
 *   `map[text.length]` holds the total byte length so callers can
 *   convert `endPos` (one-past-end) without a bounds check.
 */
export function buildUtf16ToByteMap(text: string): number[] {
  const len = text.length;
  const map = new Array<number>(len + 1);
  let byteIdx = 0;
  let i = 0;
  while (i < len) {
    map[i] = byteIdx;
    const c = text.charCodeAt(i);
    if (c < 0x80) {
      byteIdx += 1;
      i++;
    } else if (c < 0x800) {
      byteIdx += 2;
      i++;
    } else if (c >= 0xd800 && c <= 0xdbff && i + 1 < len) {
      const next = text.charCodeAt(i + 1);
      if (next >= 0xdc00 && next <= 0xdfff) {
        // Surrogate pair → astral plane codepoint → 4 UTF-8 bytes.
        // Both halves of the pair map to the start of the 4-byte run.
        map[i + 1] = byteIdx;
        byteIdx += 4;
        i += 2;
      } else {
        // Unpaired high surrogate. WHATWG-style encoders substitute
        // U+FFFD (3 bytes); match that to stay consistent with how
        // Go's runtime (and most other UTF-8 encoders) handle the case.
        byteIdx += 3;
        i++;
      }
    } else {
      byteIdx += 3;
      i++;
    }
  }
  map[len] = byteIdx;
  return map;
}

export interface Utf16ToByteMapper {
  toByte(u16Offset: number): number;
  isSplitScalar(u16Offset: number): boolean;
}

const BLOCK_SHIFT = 4; // 16 UTF-16 code units per cumulative byte checkpoint
const BLOCK_MASK = (1 << BLOCK_SHIFT) - 1;
const neverSplitScalar = (): boolean => false;

function clampUtf16Offset(pos: number, max: number): number {
  if (pos > 0 && pos <= max) return Math.trunc(pos);
  return pos > max ? max : 0;
}

/**
 * Build a compact UTF-16-code-unit → UTF-8-byte mapper for the source.
 *
 * Pure ASCII sources allocate no lookup buffer and retain no reference to
 * `text`. Non-ASCII sources scan code units directly (avoiding `RegExp` so
 * V8's static `RegExp.input` slot never retains `text`) into a fixed
 * 16-code-unit cumulative prefix table (`Uint32Array((len >>> 4) + 1)`),
 * paired with a 2-slot recent-endpoint register cache so repeated diagnostic
 * + autofix `[start, end]` conversions hit in O(1) and misses scan at most
 * 15 code units — matching `buildUtf16ToByteMap` at every offset, including
 * surrogate pairs straddling block boundaries and lone surrogates.
 */
export function createUtf16ToByteMapper(text: string): Utf16ToByteMapper {
  const len = text.length;
  let firstNonAscii = -1;
  for (let i = 0; i < len; i++) {
    if (text.charCodeAt(i) >= 0x80) {
      firstNonAscii = i;
      break;
    }
  }
  if (firstNonAscii < 0) {
    return {
      toByte: (u16Offset) => clampUtf16Offset(u16Offset, len),
      isSplitScalar: neverSplitScalar,
    };
  }

  const blockBytes = new Uint32Array((len >>> BLOCK_SHIFT) + 1);
  const firstBlock = firstNonAscii >>> BLOCK_SHIFT;
  for (let b = 0; b <= firstBlock; b++) {
    blockBytes[b] = b << BLOCK_SHIFT;
  }

  let byteIdx = firstNonAscii;
  let i = firstNonAscii;
  while (i < len) {
    if ((i & BLOCK_MASK) === 0) {
      blockBytes[i >>> BLOCK_SHIFT] = byteIdx;
    }
    const c = text.charCodeAt(i);
    if (c < 0x80) {
      byteIdx += 1;
      i++;
    } else if (c < 0x800) {
      byteIdx += 2;
      i++;
    } else if (c >= 0xd800 && c <= 0xdbff && i + 1 < len) {
      const next = text.charCodeAt(i + 1);
      if (next >= 0xdc00 && next <= 0xdfff) {
        if (((i + 1) & BLOCK_MASK) === 0) {
          blockBytes[(i + 1) >>> BLOCK_SHIFT] = byteIdx;
        }
        byteIdx += 4;
        i += 2;
      } else {
        byteIdx += 3;
        i++;
      }
    } else {
      byteIdx += 3;
      i++;
    }
  }
  if ((len & BLOCK_MASK) === 0) {
    blockBytes[len >>> BLOCK_SHIFT] = byteIdx;
  }
  const totalBytes = byteIdx;

  let prevU0 = -1;
  let prevB0 = 0;
  let prevU1 = -1;
  let prevB1 = 0;

  return {
    toByte(u16Offset: number): number {
      const u = clampUtf16Offset(u16Offset, len);
      if (u <= firstNonAscii) return u;
      if (u === len) return totalBytes;
      if (u === prevU0) return prevB0;
      if (u === prevU1) return prevB1;
      const b = u >>> BLOCK_SHIFT;
      let idx = b << BLOCK_SHIFT;
      let bytes = blockBytes[b];
      if (u !== idx) {
        if (prevU1 > idx && prevU1 < u) {
          idx = prevU1;
          bytes = prevB1;
        }
        if (prevU0 > idx && prevU0 < u) {
          idx = prevU0;
          bytes = prevB0;
        }
        if (
          idx > 0 &&
          (text.charCodeAt(idx) & 0xfc00) === 0xdc00 &&
          (text.charCodeAt(idx - 1) & 0xfc00) === 0xd800
        ) {
          bytes += 4;
          idx++;
        }
        while (idx < u) {
          const c = text.charCodeAt(idx);
          if (c < 0x80) {
            bytes += 1;
            idx++;
          } else if (c < 0x800) {
            bytes += 2;
            idx++;
          } else if (c >= 0xd800 && c <= 0xdbff && idx + 1 < len) {
            const next = text.charCodeAt(idx + 1);
            if (next >= 0xdc00 && next <= 0xdfff) {
              if (idx + 1 === u) break;
              bytes += 4;
              idx += 2;
            } else {
              bytes += 3;
              idx++;
            }
          } else {
            bytes += 3;
            idx++;
          }
        }
      }
      prevU1 = prevU0;
      prevB1 = prevB0;
      prevU0 = u;
      prevB0 = bytes;
      return bytes;
    },
    isSplitScalar(u16Offset: number): boolean {
      if (!(u16Offset > 0 && u16Offset < len)) return false;
      return (
        (text.charCodeAt(u16Offset - 1) & 0xfc00) === 0xd800 &&
        (text.charCodeAt(u16Offset) & 0xfc00) === 0xdc00
      );
    },
  };
}

/**
 * Convert a UTF-16 code-unit offset into a 1-indexed line / 0-indexed
 * column pair using `lineStartOffsets`. Binary search; O(log N) per
 * lookup.
 *
 * ESLint convention: line is 1-based, column is 0-based. We match
 * that. The `column` field of the returned `LocPosition` is therefore
 * a UTF-16 code-unit index relative to the line start — the same
 * unit ESLint's own `loc.column` uses.
 */
export function offsetToLineColumn(
  offset: number,
  lineStartOffsets: readonly number[],
): LocPosition {
  let lo = 0;
  let hi = lineStartOffsets.length - 1;
  while (lo < hi) {
    const mid = (lo + hi + 1) >> 1;
    if (lineStartOffsets[mid] <= offset) lo = mid;
    else hi = mid - 1;
  }
  return { line: lo + 1, column: offset - lineStartOffsets[lo] };
}

export interface LineCursor {
  locate(offset: number): LocPosition;
  locFromRange(start: number, end: number): SourceLocation;
}

/**
 * Stateful cursor over `lineStartOffsets` for sequential AST/token `loc`
 * resolution. Maintains the active `[curStart, nextStart)` line window,
 * checks 1-line forward/backward steps in O(1), and falls back to bounded
 * binary search over the remaining prefix or suffix.
 */
export function createLineCursor(
  lineStartOffsets: readonly number[],
): LineCursor {
  const lastIdx = lineStartOffsets.length - 1;
  let lineIdx = 0;
  let curStart = lineStartOffsets[0] ?? 0;
  let nextStart = lastIdx > 0 ? lineStartOffsets[1] : Infinity;

  const locate = (offset: number): LocPosition => {
    if (offset >= curStart && offset < nextStart) {
      return { line: lineIdx + 1, column: offset - curStart };
    }
    if (offset >= nextStart && lineIdx < lastIdx) {
      const nextIdx = lineIdx + 1;
      const afterNext =
        nextIdx < lastIdx ? lineStartOffsets[nextIdx + 1] : Infinity;
      if (nextIdx === lastIdx || offset < afterNext) {
        lineIdx = nextIdx;
        curStart = nextStart;
        nextStart = afterNext;
        return { line: nextIdx + 1, column: offset - curStart };
      }
      let lo = nextIdx + 1;
      let hi = lastIdx;
      while (lo < hi) {
        const mid = (lo + hi + 1) >> 1;
        if (lineStartOffsets[mid] <= offset) lo = mid;
        else hi = mid - 1;
      }
      lineIdx = lo;
      curStart = lineStartOffsets[lo];
      nextStart = lo < lastIdx ? lineStartOffsets[lo + 1] : Infinity;
      return { line: lo + 1, column: offset - curStart };
    }
    if (lineIdx > 0 && !(offset >= curStart)) {
      const prevIdx = lineIdx - 1;
      const prevStart = lineStartOffsets[prevIdx];
      if (prevIdx === 0 || offset >= prevStart) {
        lineIdx = prevIdx;
        nextStart = curStart;
        curStart = prevStart;
        return { line: prevIdx + 1, column: offset - prevStart };
      }
      let lo = 0;
      let hi = prevIdx - 1;
      while (lo < hi) {
        const mid = (lo + hi + 1) >> 1;
        if (lineStartOffsets[mid] <= offset) lo = mid;
        else hi = mid - 1;
      }
      lineIdx = lo;
      curStart = lineStartOffsets[lo];
      nextStart = lineStartOffsets[lo + 1];
      return { line: lo + 1, column: offset - curStart };
    }
    return { line: lineIdx + 1, column: offset - curStart };
  };

  const locFromRange = (start: number, end: number): SourceLocation => {
    const startLoc = locate(start);
    return {
      start: startLoc,
      end:
        end >= curStart && end < nextStart
          ? { line: startLoc.line, column: end - curStart }
          : locate(end),
    };
  };

  return { locate, locFromRange };
}

// ─────────────────────────────────────────────────────────────────────
// Line-start offset lookup — shared safe accessor for `lso[line - 1]`
// ─────────────────────────────────────────────────────────────────────

/**
 * Return the UTF-16 offset where `line1Based` starts. Clamps both ends so
 * out-of-range inputs (a rule reporting `loc.line` beyond EOF, line < 1)
 * resolve to a safe in-range offset instead of `undefined`.
 *
 *   line < 1                        → 0
 *   line > lso.length               → textLength
 *   otherwise                       → lso[line - 1]
 *
 * Centralising this avoids each call site re-deriving the clamp; a prior
 * inline `lso[Math.max(0, line - 1)]` only clamped the low end and let
 * NaN/undefined propagate into diagnostic ranges.
 */
export function lineStartOffset(
  lso: readonly number[],
  line1Based: number,
  textLength: number,
): number {
  if (line1Based <= 0) return 0;
  if (line1Based - 1 >= lso.length) return textLength;
  return lso[line1Based - 1];
}
