package lsp

import (
	"slices"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/lsp/lsproto"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
)

// Rules use BOM-stripped source offsets. ESLint's -1 prefix offset includes
// the BOM, which may still be present in the editor's document text.
func sourcePositionToLSP(sourceFile ast.SourceFileLike, position int, editorHasBOM bool) lsproto.Position {
	if position == -1 {
		return lsproto.Position{}
	}
	line, character := scanner.GetECMALineAndUTF16CharacterOfPosition(sourceFile, position)
	if editorHasBOM && line == 0 {
		character++
	}
	return lsproto.Position{Line: uint32(line), Character: uint32(character)}
}

// A single edit needs no line table. Find the earlier endpoint first so the
// search for the second can start on the same line.
func singleEditOffsets(text string, start, end lsproto.Position) (int, int) {
	if lsproto.ComparePositions(start, end) > 0 {
		endOffset, startOffset := singleEditOffsets(text, end, start)
		return startOffset, endOffset
	}

	lineStart, ok := findLSPLineStart(text, 0, 0, start.Line)
	if !ok {
		return len(text), len(text)
	}
	if start.Line == end.Line {
		from, to, _ := sameLineOffsets(text, lineStart, 0, start.Character, end.Character)
		return from, to
	}
	startOffset, _, _ := advanceUTF16Line(text, lineStart, len(text), 0, uint64(start.Character))
	lineStart, ok = findLSPLineStart(text, lineStart, start.Line, end.Line)
	if !ok {
		return startOffset, len(text)
	}
	endOffset, _, _ := advanceUTF16Line(text, lineStart, len(text), 0, uint64(end.Character))
	return startOffset, endOffset
}

// Resolve ordered columns without scanning past a line ending, even when
// the first column is out of bounds. Report whether both were exact.
func sameLineOffsets(text string, at int, column uint64, start, end uint32) (int, int, bool) {
	from, left, ended := advanceUTF16Line(text, at, len(text), column, uint64(start))
	if ended || start == end {
		return from, from, start == end && left == uint64(start)
	}
	to, right, _ := advanceUTF16Line(text, from, len(text), left, uint64(end))
	return from, to, left == uint64(start) && right == uint64(end)
}

func findLSPLineStart(text string, offset int, current, target uint32) (int, bool) {
	for current < target {
		for offset < len(text) && text[offset] > '\r' {
			offset++
		}
		if offset == len(text) {
			return offset, false
		}
		if width := lspLineBreakWidth(text, offset); width > 0 {
			offset += width
			current++
		} else {
			offset++
		}
	}
	return offset, true
}

// A seek resumes at the last decoded column until the line changes or
// the caller rewinds. The line end always comes from the current snapshot.
type lineCursor struct {
	line   uint32
	offset int
	column uint64
}

func (cursor *lineCursor) resolve(text string, lines []int, r lsproto.Range) byteSpan {
	start, startExact := cursor.seek(text, lines, r.Start)
	end, endExact := cursor.seek(text, lines, r.End)
	return byteSpan{start: start, end: end, boundaryClamped: !endExact || start == end && !startExact}
}

func (cursor *lineCursor) seek(text string, lines []int, p lsproto.Position) (int, bool) {
	if uint64(p.Line) >= uint64(len(lines)) {
		return len(text), false
	}
	target := uint64(p.Character)
	if p.Line != cursor.line || target < cursor.column {
		cursor.line = p.Line
		cursor.column = 0
		cursor.offset = lines[p.Line]
	}
	limit := len(text)
	if next := int(p.Line) + 1; next < len(lines) {
		limit = lines[next]
	}
	cursor.offset, cursor.column, _ = advanceUTF16Line(text, cursor.offset, limit, cursor.column, target)
	return cursor.offset, cursor.column == target
}

// advanceUTF16Line is the single owner of LSP UTF-16 column-to-byte-offset
// decoding on a line within s[:spanEnd]. Starting from (offset, u16) on that
// line, it advances in one pass until u16 reaches targetU16 or the line ends
// (at CR, LF, CRLF, or spanEnd), returning the resulting byte offset, reached
// UTF-16 column, and whether the end of the line was reached.
func advanceUTF16Line(
	s string,
	offset int,
	spanEnd int,
	u16 uint64,
	targetU16 uint64,
) (int, uint64, bool) {
	for offset < spanEnd && u16 < targetU16 {
		b := s[offset]
		if b < utf8.RuneSelf {
			limit := offset + int(min(uint64(spanEnd-offset), targetU16-u16))
			start := offset
			// One unsigned range check skips ASCII bytes above CR.
			// Both line terminators and all UTF-8 sequences stop the scan.
			const first = '\r' + 1
			for offset < limit && s[offset]-first < utf8.RuneSelf-first {
				offset++
			}
			u16 += uint64(offset - start)
			if offset >= spanEnd || u16 >= targetU16 {
				break
			}
			if s[offset] < utf8.RuneSelf {
				if width := lspLineBreakWidth(s, offset); width > 0 {
					if u16+uint64(width) > targetU16 {
						return offset + 1, u16 + 1, false // between CR and LF
					}
					return offset + width, u16 + uint64(width), true
				}
				offset++
				u16++
				continue
			}
		}
		r, size := utf8.DecodeRuneInString(s[offset:spanEnd])
		units := uint64(utf16.RuneLen(r))
		if u16+units > targetU16 {
			return offset, u16, false
		}
		u16 += units
		offset += size
	}
	return offset, u16, offset == spanEnd
}

// LSP recognizes CR, LF and CRLF. ECMAScript line and paragraph
// separators are ordinary characters in the editor's line map.
func lspLineBreakWidth(text string, i int) int {
	switch text[i] {
	case '\n':
		return 1
	case '\r':
		if i+1 < len(text) && text[i+1] == '\n' {
			return 2
		}
		return 1
	}
	return 0
}

// Equal-sized replacements preserve the index if every CR and LF stays
// at the same byte offset, including both edges of a CRLF pair.
func sameLineBreaks(old, replacement string) bool {
	if !hasLineBreak(replacement) {
		return !hasLineBreak(old)
	}
	for i := range len(old) {
		if old[i] != replacement[i] && (lspLineBreakWidth(old, i) != 0 || lspLineBreakWidth(replacement, i) != 0) {
			return false
		}
	}
	return true
}

func hasLineBreak(text string) bool {
	return strings.IndexByte(text, '\n') >= 0 || strings.IndexByte(text, '\r') >= 0
}

// Lower bound on the number of line breaks, exact for LF, CRLF or
// CR alone. Mixed endings can grow the buffer during the same scan.
func lineBreakCapacity(text string) int {
	return max(strings.Count(text, "\n"), strings.Count(text, "\r"))
}

func computeLSPLineStarts(text string) []int {
	lines := slices.Grow([]int{}, 1+lineBreakCapacity(text))
	b := lineStartBuffer{lines: append(lines, 0)}
	b.insert(text, 0, len(text))
	return b.lines
}

// Write into consumed entries until the next start would overwrite unread
// data. Store overflow after the original table until enough entries have
// been consumed or the remaining starts can be spliced in at the end.
type lineStartBuffer struct {
	lines    []int
	original int
	written  int
	read     int
}

func (b *lineStartBuffer) retain(n, delta int) {
	gap := b.lines[b.read : b.read+n]
	b.read += n
	if delta != 0 {
		for i := range gap {
			gap[i] += delta
		}
	}
	pending := b.lines[b.original:]
	if len(pending) == 0 {
		b.written += copy(b.lines[b.written:b.read], gap)
		return
	}

	// Preserve only the displaced end of the gap. Once the pending starts
	// fit, move the retained starts to the right before filling the front.
	fit := b.read - b.written - len(pending)
	if fit < 0 {
		b.lines = append(b.lines, gap...)
		return
	}
	b.lines = append(b.lines, gap[fit:]...)
	copy(b.lines[b.read-fit:b.read], gap[:fit])
	copy(b.lines[b.written:], pending)
	b.written = b.read
	b.lines = slices.Delete(b.lines, b.original, b.original+len(pending))
}

func (b *lineStartBuffer) discard(n int) {
	b.read += n
	// When a deletion cancels earlier insertions, resume writing in place
	// before copying any more unchanged gaps into the overflow.
	pending := b.lines[b.original:]
	if len(pending) != 0 && len(pending) <= b.read-b.written {
		b.written += copy(b.lines[b.written:b.read], pending)
		b.lines = b.lines[:b.original]
	}
}

func (b *lineStartBuffer) insert(text string, from, to int) {
	window := text[:to]
	for i := from; i < len(window); {
		for i < len(window) && window[i] > '\r' {
			i++
		}
		if i == len(window) {
			break
		}
		width := lspLineBreakWidth(text, i)
		if width == 0 {
			i++
			continue
		}
		if i+width > to { // A split CRLF belongs to the window containing the LF.
			break
		}
		if len(b.lines) == b.original && b.written < b.read {
			b.lines[b.written] = i + width
			b.written++
		} else {
			if len(b.lines) == cap(b.lines) {
				b.lines = slices.Grow(b.lines, lineBreakCapacity(window[i:]))
			}
			b.lines = append(b.lines, i+width)
		}
		i += width
	}
}

// The spans already contain clamped byte positions. Use the old index to
// find affected line starts, so no LSP position needs to be interpreted twice.
func updateLSPLineStarts(text string, lines []int, changes []documentChange, spans []byteSpan) []int {
	b := lineStartBuffer{lines: lines, original: len(lines), read: 1, written: 1}
	previousEnd, delta := 0, 0
	for i := len(spans) - 1; i >= 0; i-- {
		span := spans[i]
		from := span.start
		// A preceding CR can become or cease to be a standalone break.
		// Adjacent replacements have no original byte between them.
		if from > previousEnd && text[from+delta-1] == '\r' {
			from--
		}
		gap, _ := slices.BinarySearch(b.lines[b.read:b.original], from+1)
		b.retain(gap, delta)
		if span.end > from {
			removed, _ := slices.BinarySearch(b.lines[b.read:b.original], span.end+1)
			b.discard(removed)
		}
		to := span.start + delta + len(changes[i].Partial.Text)
		b.insert(text, from+delta, to)
		previousEnd, delta = span.end, to-span.end
	}
	if delta != 0 {
		tail := b.lines[b.read:b.original]
		for i := range tail {
			tail[i] += delta
		}
	}
	// An aliased insert rotates the entire suffix. Use spare capacity
	// beyond the result for a disjoint source when it fits.
	pending := b.lines[b.original:]
	if b.read < b.original && len(pending) <= cap(b.lines)-len(b.lines) {
		pending = append(b.lines[len(b.lines):], pending...)
	}
	return slices.Replace(b.lines[:b.original], b.written, b.read, pending...)
}
