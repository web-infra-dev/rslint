package lsp

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
	"unsafe"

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

type byteSpan struct {
	start int
	end   int
}

// applyDocumentChanges applies LSP content changes in order. Partial ranges are
// interpreted against the document produced by the preceding change, as
// required by the LSP protocol. The returned content is transactional: malformed
// input leaves the original document unchanged.
func applyDocumentChanges(
	content string,
	changes []lsproto.TextDocumentContentChangePartialOrWholeDocument,
) (string, error) {
	if len(changes) == 0 {
		return content, nil
	}

	original := content
	if len(changes) == 1 {
		change := changes[0]
		if (change.Partial == nil) == (change.WholeDocument == nil) {
			return original, fmt.Errorf("content change %d must contain exactly one change kind", 0)
		}
		if whole := change.WholeDocument; whole != nil {
			return whole.Text, nil
		}
		return applySinglePartialChange(content, original, 0, change.Partial)
	}

	// Consume any leading WholeDocument replacements without allocating line
	// tables or byte buffers.
	idx := 0
	for idx < len(changes) {
		change := changes[idx]
		if (change.Partial == nil) == (change.WholeDocument == nil) {
			return original, fmt.Errorf("content change %d must contain exactly one change kind", idx)
		}
		if change.WholeDocument == nil {
			break
		}
		content = change.WholeDocument.Text
		idx++
	}
	if idx == len(changes) {
		return content, nil
	}
	if idx == len(changes)-1 {
		return applySinglePartialChange(content, original, idx, changes[idx].Partial)
	}

	// At least two changes remain and changes[idx] is Partial.
	// Fast path: non-overlapping reverse-ordered Partial edits (VS Code's
	// format-on-save / Fix All / multi-cursor edit order) can all be resolved
	// against the initial lineStarts and assembled in a single pass whenever
	// each subsequent edit resolves without clamping inside the untouched prefix
	// before prevStart and cannot be shifted by a CRLF pair forming or splitting
	// across prevStart.
	lineStarts := computeLSPLineStarts(content)
	first := changes[idx].Partial
	start0, _, end0, _ := lspRangeToOffsets(content, lineStarts, first.Range)
	if start0 > end0 {
		return original, fmt.Errorf("content change %d has reversed range", idx)
	}

	rem := len(changes) - idx
	var stackSpans [32]byteSpan
	spans := stackSpans[:1]
	spans[0] = byteSpan{start: start0, end: end0}

	finalLen := len(content) - (end0 - start0) + len(first.Text)
	prevStart := start0
	var (
		survivingByte    byte
		hasSurvivingByte bool
	)
	if len(first.Text) > 0 {
		survivingByte = first.Text[0]
		hasSurvivingByte = true
	} else if end0 < len(content) {
		survivingByte = content[end0]
		hasSurvivingByte = true
	}

	j := idx + 1
	for ; j < len(changes); j++ {
		change := changes[j]
		if (change.Partial == nil) == (change.WholeDocument == nil) {
			return original, fmt.Errorf("content change %d must contain exactly one change kind", j)
		}
		if change.WholeDocument != nil {
			break
		}
		if !hasCleanTrailingUTF8(content, prevStart) {
			break
		}

		partial := change.Partial
		start, end, ok := reverseBatchRangeOffsets(content, lineStarts, partial.Range, prevStart)
		if !ok {
			break
		}
		if (start == prevStart || end == prevStart) &&
			boundaryCouplesCRLF(content, prevStart, survivingByte, hasSurvivingByte) {
			break
		}
		if start > end {
			return original, fmt.Errorf("content change %d has reversed range", j)
		}

		if len(spans) == len(stackSpans) && cap(spans) == len(stackSpans) {
			heapSpans := make([]byteSpan, len(spans), rem)
			copy(heapSpans, spans)
			spans = heapSpans
		}
		spans = append(spans, byteSpan{start: start, end: end})
		finalLen += len(partial.Text) - (end - start)
		if len(partial.Text) > 0 {
			survivingByte = partial.Text[0]
			hasSurvivingByte = true
		} else if end < prevStart {
			survivingByte = content[end]
			hasSurvivingByte = true
		}
		prevStart = start
	}

	if j == len(changes) {
		var out strings.Builder
		out.Grow(finalLen)
		cursor := 0
		for k := len(spans) - 1; k >= 0; k-- {
			sp := spans[k]
			out.WriteString(content[cursor:sp.start])
			out.WriteString(changes[idx+k].Partial.Text)
			cursor = sp.end
		}
		out.WriteString(content[cursor:])
		return out.String(), nil
	}

	// Fallback to incremental []byte buffer + windowed lineStarts maintenance
	// for sequential, overlapping, clamped, CRLF-splitting, or mixed batches.
	var (
		buf             []byte
		curStr          string
		hasBuf          bool
		lineStartsValid bool
	)

	if changes[j].WholeDocument != nil {
		// All preceding edits [idx..j-1] were already validated; WholeDocument
		// supersedes their content.
		curStr = changes[j].WholeDocument.Text
		j++
	} else if len(spans) == 1 {
		buf = make([]byte, 0, finalLen+max(finalLen/8, 256))
		buf = append(buf, content[:start0]...)
		buf = append(buf, first.Text...)
		buf = append(buf, content[end0:]...)
		lineStarts = updateLSPLineStarts(
			buf,
			lineStarts,
			first.Range.Start.Line,
			start0,
			first.Range.End.Line,
			end0,
			len(first.Text),
		)
		hasBuf = true
		lineStartsValid = true
	} else {
		buf = make([]byte, 0, finalLen+max(finalLen/8, 256))
		cursor := 0
		for k := len(spans) - 1; k >= 0; k-- {
			sp := spans[k]
			buf = append(buf, content[cursor:sp.start]...)
			buf = append(buf, changes[idx+k].Partial.Text...)
			cursor = sp.end
		}
		buf = append(buf, content[cursor:]...)
		lineStarts = computeLSPLineStartsBytesInto(buf, lineStarts[:0])
		hasBuf = true
		lineStartsValid = true
	}

	for i := j; i < len(changes); i++ {
		change := changes[i]
		if (change.Partial == nil) == (change.WholeDocument == nil) {
			return original, fmt.Errorf("content change %d must contain exactly one change kind", i)
		}
		if whole := change.WholeDocument; whole != nil {
			curStr = whole.Text
			hasBuf = false
			lineStartsValid = false
			continue
		}

		partial := change.Partial
		if !hasBuf {
			if i == len(changes)-1 {
				return applySinglePartialChange(curStr, original, i, partial)
			}
			if cap(buf) >= len(curStr) {
				buf = append(buf[:0], curStr...)
			} else {
				buf = make([]byte, 0, len(curStr)+max(len(curStr)/8, 256))
				buf = append(buf, curStr...)
			}
			hasBuf = true
			lineStartsValid = false
		}
		if !lineStartsValid {
			lineStarts = computeLSPLineStartsBytesInto(buf, lineStarts[:0])
			lineStartsValid = true
		}

		start, _, end, _ := lspRangeToOffsets(bytesStringView(buf), lineStarts, partial.Range)
		if start > end {
			return original, fmt.Errorf("content change %d has reversed range", i)
		}

		buf = replaceBytes(buf, start, end, partial.Text)
		if i+1 < len(changes) && changes[i+1].Partial != nil && changes[i+1].WholeDocument == nil {
			lineStarts = updateLSPLineStarts(
				buf,
				lineStarts,
				partial.Range.Start.Line,
				start,
				partial.Range.End.Line,
				end,
				len(partial.Text),
			)
		} else {
			lineStartsValid = false
		}
	}

	if !hasBuf {
		return curStr, nil
	}
	return finalizeDocumentBuffer(buf), nil
}

func bytesStringView(buf []byte) string {
	if len(buf) == 0 {
		return ""
	}
	return unsafe.String(unsafe.SliceData(buf), len(buf))
}

// finalizeDocumentBuffer returns buf as a string without copying when its
// backing slice is reasonably utilized, or allocates an exact-sized string
// when deletions left large unused capacity so open-document mirrors do not
// retain oversized backing arrays.
func finalizeDocumentBuffer(buf []byte) string {
	if len(buf) == 0 {
		return ""
	}
	if cap(buf)-len(buf) > max(4096, len(buf)) {
		return string(buf)
	}
	return unsafe.String(unsafe.SliceData(buf), len(buf))
}

// applySinglePartialChange applies one Partial edit without allocating a line
// table, scanning forward only up to max(Start.Line, End.Line).
func applySinglePartialChange(
	content string,
	original string,
	changeIndex int,
	partial *lsproto.TextDocumentContentChangePartial,
) (string, error) {
	start, end := singleEditOffsets(content, partial.Range.Start, partial.Range.End)
	if start > end {
		return original, fmt.Errorf("content change %d has reversed range", changeIndex)
	}
	if start == end && partial.Text == "" {
		return content, nil
	}
	if start == 0 && end == len(content) {
		return partial.Text, nil
	}

	var updated strings.Builder
	updated.Grow(len(content) - (end - start) + len(partial.Text))
	updated.WriteString(content[:start])
	updated.WriteString(partial.Text)
	updated.WriteString(content[end:])
	return updated.String(), nil
}

func singleEditOffsets(content string, startPos, endPos lsproto.Position) (int, int) {
	if startPos.Line == endPos.Line {
		lineStart, ok := findLSPLineStart(content, 0, 0, startPos.Line)
		if !ok {
			return len(content), len(content)
		}
		start, _, end, _ := sameLineRangeOffsets(
			content,
			lineStart,
			len(content),
			uint64(startPos.Character),
			uint64(endPos.Character),
		)
		return start, end
	}

	if startPos.Line < endPos.Line {
		startLineOffset, ok := findLSPLineStart(content, 0, 0, startPos.Line)
		if !ok {
			return len(content), len(content)
		}
		start, _, _ := advanceUTF16Line(content, startLineOffset, len(content), 0, uint64(startPos.Character))
		endLineOffset, ok := findLSPLineStart(content, startLineOffset, startPos.Line, endPos.Line)
		if !ok {
			return start, len(content)
		}
		end, _, _ := advanceUTF16Line(content, endLineOffset, len(content), 0, uint64(endPos.Character))
		return start, end
	}

	endLineOffset, ok := findLSPLineStart(content, 0, 0, endPos.Line)
	if !ok {
		return len(content), len(content)
	}
	end, _, _ := advanceUTF16Line(content, endLineOffset, len(content), 0, uint64(endPos.Character))
	startLineOffset, ok := findLSPLineStart(content, endLineOffset, endPos.Line, startPos.Line)
	if !ok {
		return len(content), end
	}
	start, _, _ := advanceUTF16Line(content, startLineOffset, len(content), 0, uint64(startPos.Character))
	return start, end
}

// findLSPLineStart scans content from (offset, currentLine) until targetLine,
// recognizing only CR, LF, and CRLF line breaks per the LSP specification.
func findLSPLineStart(content string, offset int, currentLine, targetLine uint32) (int, bool) {
	n := len(content)
	for currentLine < targetLine {
		for offset < n && content[offset] > '\r' {
			offset++
		}
		if offset >= n {
			return n, false
		}
		b := content[offset]
		offset++
		switch b {
		case '\n':
			currentLine++
		case '\r':
			if offset < n && content[offset] == '\n' {
				offset++
			}
			currentLine++
		}
	}
	return offset, true
}

// hasCleanTrailingUTF8 reports whether content[:offset] ends on a complete
// UTF-8 boundary so rune decoding strictly before offset cannot read bytes at
// >= offset.
func hasCleanTrailingUTF8(content string, offset int) bool {
	if offset == 0 || content[offset-1] < utf8.RuneSelf {
		return true
	}
	r, size := utf8.DecodeLastRuneInString(content[:offset])
	return r != utf8.RuneError || size == 3
}

// boundaryCouplesCRLF reports whether edits at >= prevStart changed CRLF
// pairing across content[prevStart-1] == '\r' (either splitting an original
// '\r\n' or bringing a surviving '\n' flush against a previously standalone
// '\r'), which can shift position resolution at byte offset prevStart.
func boundaryCouplesCRLF(
	content string,
	prevStart int,
	survivingByte byte,
	hasSurvivingByte bool,
) bool {
	if prevStart == 0 || content[prevStart-1] != '\r' {
		return false
	}
	origWasCRLF := prevStart < len(content) && content[prevStart] == '\n'
	nowIsCRLF := hasSurvivingByte && survivingByte == '\n'
	return origWasCRLF != nowIsCRLF
}

// reverseBatchRangeOffsets resolves r against (s, lineStarts) only when both
// endpoints resolve without clamping to offsets <= prevStart. It exits in O(1)
// when either line starts after prevStart and bounds column scans at prevStart
// so forward edits never decode long trailing non-ASCII text twice.
func reverseBatchRangeOffsets(
	s string,
	lineStarts []int,
	r lsproto.Range,
	prevStart int,
) (start int, end int, ok bool) {
	totalLines := uint64(len(lineStarts))
	startLine := uint64(r.Start.Line)
	if startLine >= totalLines {
		return 0, 0, false
	}
	sIdx := int(startLine)
	sLineStart := lineStarts[sIdx]
	if sLineStart > prevStart {
		return 0, 0, false
	}

	if r.Start.Line == r.End.Line {
		sLineEnd := len(s)
		if startLine+1 < totalLines {
			sLineEnd = lineStarts[sIdx+1]
		}
		start, startExact, end, endExact := sameLineRangeOffsets(
			s,
			sLineStart,
			min(sLineEnd, prevStart),
			uint64(r.Start.Character),
			uint64(r.End.Character),
		)
		if !startExact || !endExact {
			return 0, 0, false
		}
		return start, end, true
	}

	endLine := uint64(r.End.Line)
	if endLine >= totalLines {
		return 0, 0, false
	}
	eIdx := int(endLine)
	eLineStart := lineStarts[eIdx]
	if eLineStart > prevStart {
		return 0, 0, false
	}

	sLineEnd := len(s)
	if startLine+1 < totalLines {
		sLineEnd = lineStarts[sIdx+1]
	}
	startChar := uint64(r.Start.Character)
	start, sU16, _ := advanceUTF16Line(s, sLineStart, min(sLineEnd, prevStart), 0, startChar)
	if sU16 != startChar {
		return 0, 0, false
	}

	eLineEnd := len(s)
	if endLine+1 < totalLines {
		eLineEnd = lineStarts[eIdx+1]
	}
	endChar := uint64(r.End.Character)
	end, eU16, _ := advanceUTF16Line(s, eLineStart, min(eLineEnd, prevStart), 0, endChar)
	if eU16 != endChar {
		return 0, 0, false
	}
	return start, end, true
}

func lspRangeToOffsets(
	s string,
	lineStarts []int,
	r lsproto.Range,
) (start int, startExact bool, end int, endExact bool) {
	if r.Start.Line == r.End.Line {
		line := uint64(r.Start.Line)
		if line >= uint64(len(lineStarts)) {
			return len(s), false, len(s), false
		}
		lineIndex := int(line)
		lineStart := lineStarts[lineIndex]
		lineEnd := len(s)
		if line+1 < uint64(len(lineStarts)) {
			lineEnd = lineStarts[lineIndex+1]
		}
		return sameLineRangeOffsets(
			s,
			lineStart,
			lineEnd,
			uint64(r.Start.Character),
			uint64(r.End.Character),
		)
	}

	start, startExact = lspPositionToOffset(s, lineStarts, r.Start)
	end, endExact = lspPositionToOffset(s, lineStarts, r.End)
	return start, startExact, end, endExact
}

// sameLineRangeOffsets resolves (startChar, endChar) on one LSP line starting
// at lineStart within s[:spanEnd] in a single forward scan by decoding the
// earlier column first and resuming from its reached (offset, u16) state.
func sameLineRangeOffsets(
	s string,
	lineStart int,
	spanEnd int,
	startChar uint64,
	endChar uint64,
) (start int, startExact bool, end int, endExact bool) {
	if startChar == endChar {
		off, u16, _ := advanceUTF16Line(s, lineStart, spanEnd, 0, startChar)
		exact := u16 == startChar
		return off, exact, off, exact
	}
	if startChar < endChar {
		sOff, sU16, hitEnd := advanceUTF16Line(s, lineStart, spanEnd, 0, startChar)
		sExact := sU16 == startChar
		if hitEnd {
			return sOff, sExact, sOff, false
		}
		eOff, eU16, _ := advanceUTF16Line(s, sOff, spanEnd, sU16, endChar)
		return sOff, sExact, eOff, eU16 == endChar
	}
	eOff, eU16, hitEnd := advanceUTF16Line(s, lineStart, spanEnd, 0, endChar)
	eExact := eU16 == endChar
	if hitEnd {
		return eOff, false, eOff, eExact
	}
	sOff, sU16, _ := advanceUTF16Line(s, eOff, spanEnd, eU16, startChar)
	return sOff, sU16 == startChar, eOff, eExact
}

func lspPositionToOffset(
	s string,
	lineStarts []int,
	position lsproto.Position,
) (int, bool) {
	line := uint64(position.Line)
	if line >= uint64(len(lineStarts)) {
		return len(s), false
	}

	lineIndex := int(line)
	lineStart := lineStarts[lineIndex]
	lineEnd := len(s)
	if line+1 < uint64(len(lineStarts)) {
		lineEnd = lineStarts[lineIndex+1]
	}

	character := uint64(position.Character)
	offset, u16, _ := advanceUTF16Line(s, lineStart, lineEnd, 0, character)
	return offset, u16 == character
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
			for offset < limit && s[offset]-0x0e < utf8.RuneSelf-0x0e {
				offset++
			}
			u16 += uint64(offset - start)
			if offset >= spanEnd || u16 >= targetU16 {
				break
			}
			b = s[offset]
			if b < utf8.RuneSelf {
				if b == '\n' {
					return offset + 1, u16 + 1, true
				}
				if b == '\r' {
					if offset+1 < spanEnd && s[offset+1] == '\n' {
						if u16+1 == targetU16 {
							return offset + 1, u16 + 1, false
						}
						return offset + 2, u16 + 2, true
					}
					return offset + 1, u16 + 1, true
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

func replaceBytes(buf []byte, start, end int, text string) []byte {
	oldSpan := end - start
	newSpan := len(text)
	delta := newSpan - oldSpan
	newLen := len(buf) + delta

	if delta == 0 {
		copy(buf[start:end], text)
		return buf
	}
	if delta < 0 {
		copy(buf[start:start+newSpan], text)
		copy(buf[start+newSpan:], buf[end:])
		return buf[:newLen]
	}
	if newLen <= cap(buf) {
		oldLen := len(buf)
		buf = buf[:newLen]
		copy(buf[start+newSpan:], buf[end:oldLen])
		copy(buf[start:start+newSpan], text)
		return buf
	}

	nextCap := max(newLen, cap(buf)+max(cap(buf)/4, 256))
	grown := make([]byte, newLen, nextCap)
	copy(grown, buf[:start])
	copy(grown[start:start+newSpan], text)
	copy(grown[start+newSpan:], buf[end:])
	return grown
}

// computeLSPLineStarts deliberately recognizes only CR, LF, and CRLF. Unicode
// line/paragraph separators are ECMAScript line breaks, but the LSP protocol
// does not treat them as document lines.
func computeLSPLineStarts(content string) []int {
	capHint := strings.Count(content, "\n") + 1
	if capHint == 1 && len(content) >= 64 {
		capHint = strings.Count(content, "\r") + 1
	}
	lineStarts := make([]int, 1, capHint)
	n := len(content)
	for offset := 0; offset < n; {
		for offset < n && content[offset] > '\r' {
			offset++
		}
		if offset >= n {
			break
		}
		switch content[offset] {
		case '\r':
			offset++
			if offset < n && content[offset] == '\n' {
				offset++
			}
			lineStarts = append(lineStarts, offset)
		case '\n':
			offset++
			lineStarts = append(lineStarts, offset)
		default:
			offset++
		}
	}
	return lineStarts
}

func computeLSPLineStartsBytesInto(buf []byte, dst []int) []int {
	needed := bytes.Count(buf, []byte{'\n'}) + 1
	if needed == 1 && len(buf) >= 64 {
		needed = bytes.Count(buf, []byte{'\r'}) + 1
	}
	var lineStarts []int
	if cap(dst) >= needed {
		lineStarts = dst[:1]
		lineStarts[0] = 0
	} else {
		lineStarts = make([]int, 1, needed)
	}
	n := len(buf)
	for offset := 0; offset < n; {
		for offset < n && buf[offset] > '\r' {
			offset++
		}
		if offset >= n {
			break
		}
		switch buf[offset] {
		case '\r':
			offset++
			if offset < n && buf[offset] == '\n' {
				offset++
			}
			lineStarts = append(lineStarts, offset)
		case '\n':
			offset++
			lineStarts = append(lineStarts, offset)
		default:
			offset++
		}
	}
	return lineStarts
}

// updateLSPLineStarts updates lineStarts incrementally over the modified byte
// window after buf[start:end] was replaced by repLen bytes at buf[start:start+repLen].
func updateLSPLineStarts(
	buf []byte,
	lineStarts []int,
	startLine uint32,
	start int,
	endLine uint32,
	end int,
	repLen int,
) []int {
	oldCount := len(lineStarts)

	var prefixLen int
	if start == 0 {
		prefixLen = 1
	} else {
		sIdx := oldCount - 1
		if uint64(startLine) < uint64(oldCount) {
			sIdx = int(startLine)
		}
		if lineStarts[sIdx] == start {
			prefixLen = sIdx
		} else {
			prefixLen = sIdx + 1
		}
	}

	eIdx := oldCount - 1
	if uint64(endLine) < uint64(oldCount) {
		eIdx = int(endLine)
	}
	suffixStart := oldCount
	if eIdx+1 < oldCount {
		if lineStarts[eIdx+1] > end {
			suffixStart = eIdx + 1
		} else if eIdx+2 < oldCount {
			suffixStart = eIdx + 2
		}
	}

	newEnd := start + repLen
	newLen := len(buf)
	scanStart := 0
	if start > 0 {
		scanStart = start - 1
	}

	var stackWin [16]int
	win := stackWin[:0]
	for i := scanStart; i < newEnd; {
		for i < newEnd && buf[i] > '\r' {
			i++
		}
		if i >= newEnd {
			break
		}
		switch buf[i] {
		case '\n':
			win = append(win, i+1)
			i++
		case '\r':
			if i+1 < newLen && buf[i+1] == '\n' {
				if i+1 < newEnd {
					win = append(win, i+2)
				}
				i += 2
			} else {
				win = append(win, i+1)
				i++
			}
		default:
			i++
		}
	}

	lineStarts = slices.Replace(lineStarts, prefixLen, suffixStart, win...)
	if delta := repLen - (end - start); delta != 0 {
		tail := lineStarts[prefixLen+len(win):]
		for k := range tail {
			tail[k] += delta
		}
	}
	return lineStarts
}
