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
	start0, _ := lspPositionToOffset(content, lineStarts, first.Range.Start)
	end0, _ := lspPositionToOffset(content, lineStarts, first.Range.End)
	if start0 > end0 {
		return original, fmt.Errorf("content change %d has reversed range", idx)
	}

	rem := len(changes) - idx
	var stackSpans [32]byteSpan
	spans := stackSpans[:1]
	spans[0] = byteSpan{start: start0, end: end0}

	finalLen := len(content) - (end0 - start0) + len(first.Text)
	prevStart := start0
	prevText := first.Text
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
		start, startExact := lspPositionToOffset(content, lineStarts, partial.Range.Start)
		if start > prevStart || !startExact {
			break
		}
		end, endExact := lspPositionToOffset(content, lineStarts, partial.Range.End)
		if end > prevStart || !endExact {
			break
		}
		if (start == prevStart || end == prevStart) && boundaryCanCoupleCRLF(content, prevStart, prevText) {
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
		prevStart = start
		prevText = partial.Text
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

		start, _ := lspPositionToOffset(buf, lineStarts, partial.Range.Start)
		end, _ := lspPositionToOffset(buf, lineStarts, partial.Range.End)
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
	if startPos == endPos {
		lineStart, ok := findLSPLineStart(content, 0, 0, startPos.Line)
		if !ok {
			return len(content), len(content)
		}
		off := singleLineColumnOffset(content, lineStart, startPos.Character)
		return off, off
	}

	if startPos.Line == endPos.Line {
		lineStart, ok := findLSPLineStart(content, 0, 0, startPos.Line)
		if !ok {
			return len(content), len(content)
		}
		start := singleLineColumnOffset(content, lineStart, startPos.Character)
		end := singleLineColumnOffset(content, lineStart, endPos.Character)
		return start, end
	}

	if startPos.Line < endPos.Line {
		startLineOffset, ok := findLSPLineStart(content, 0, 0, startPos.Line)
		if !ok {
			return len(content), len(content)
		}
		start := singleLineColumnOffset(content, startLineOffset, startPos.Character)
		endLineOffset, ok := findLSPLineStart(content, startLineOffset, startPos.Line, endPos.Line)
		if !ok {
			return start, len(content)
		}
		end := singleLineColumnOffset(content, endLineOffset, endPos.Character)
		return start, end
	}

	endLineOffset, ok := findLSPLineStart(content, 0, 0, endPos.Line)
	if !ok {
		return len(content), len(content)
	}
	end := singleLineColumnOffset(content, endLineOffset, endPos.Character)
	startLineOffset, ok := findLSPLineStart(content, endLineOffset, endPos.Line, startPos.Line)
	if !ok {
		return len(content), end
	}
	start := singleLineColumnOffset(content, startLineOffset, startPos.Character)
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

// singleLineColumnOffset locates the line terminator bound for character on
// the LSP line starting at lineStart (bounded by 3*character+4 UTF-8 bytes so
// single-line megabyte files stop near character) and delegates UTF-16 column
// decoding to scanUTF16Column.
func singleLineColumnOffset(content string, lineStart int, character uint32) int {
	if character == 0 {
		return lineStart
	}
	n := len(content)
	searchEnd := n
	if maxSpan := 3*uint64(character) + 4; maxSpan < uint64(n-lineStart) {
		searchEnd = lineStart + int(maxSpan)
	}
	lineEnd := searchEnd
	for i := lineStart; i < searchEnd; {
		for i < searchEnd && content[i] > '\r' {
			i++
		}
		if i >= searchEnd {
			break
		}
		switch content[i] {
		case '\n':
			lineEnd = i + 1
			i = searchEnd
		case '\r':
			if i+1 < n && content[i+1] == '\n' {
				lineEnd = i + 2
			} else {
				lineEnd = i + 1
			}
			i = searchEnd
		default:
			i++
		}
	}
	offset, _ := scanUTF16Column(content, lineStart, lineEnd, uint64(character))
	return offset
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

// boundaryCanCoupleCRLF reports whether an edit starting at prevStart with
// replacement prevText can form or split a CRLF pair with content[prevStart-1]
// and thereby shift line-start resolution at byte offset prevStart.
func boundaryCanCoupleCRLF(content string, prevStart int, prevText string) bool {
	if prevStart == 0 || content[prevStart-1] != '\r' {
		return false
	}
	if prevStart < len(content) && content[prevStart] == '\n' {
		return true
	}
	return prevText == "" || prevText[0] == '\n'
}

func lspPositionToOffset[S ~string | ~[]byte](
	s S,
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

	return scanUTF16Column(s, lineStart, lineEnd, uint64(position.Character))
}

// scanUTF16Column is the single owner of LSP UTF-16 column-to-byte-offset
// conversion within a line span s[lineStart:lineEnd] (including any CR/LF/CRLF
// terminator). It returns the resolved byte offset and whether character
// matched an exact UTF-16 code-unit boundary without clamping at lineEnd or
// before a surrogate pair.
func scanUTF16Column[S ~string | ~[]byte](
	s S,
	lineStart int,
	lineEnd int,
	character uint64,
) (int, bool) {
	if character == 0 {
		return lineStart, true
	}

	offset := lineStart
	var utf16Offset uint64
	for offset < lineEnd && utf16Offset < character {
		limit := offset + int(min(uint64(lineEnd-offset), character-utf16Offset))
		start := offset
		for offset < limit && s[offset] < utf8.RuneSelf {
			offset++
		}
		utf16Offset += uint64(offset - start)
		if offset >= lineEnd || utf16Offset >= character {
			break
		}
		r, size := decodeRuneAt(s, offset, lineEnd)
		units := uint64(utf16.RuneLen(r))
		if utf16Offset+units > character {
			return offset, false
		}
		utf16Offset += units
		offset += size
	}
	return offset, utf16Offset == character
}

func decodeRuneAt[S ~string | ~[]byte](s S, offset, limit int) (rune, int) {
	var tmp [utf8.UTFMax]byte
	n := min(limit-offset, utf8.UTFMax)
	for i := range n {
		tmp[i] = s[offset+i]
	}
	return utf8.DecodeRune(tmp[:n])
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
