package lsp

import (
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
	"unsafe"

	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/lsp/lsproto"
)

type documentChange = lsproto.TextDocumentContentChangePartialOrWholeDocument

type byteSpan struct {
	start           int
	end             int
	boundaryClamped bool
}

// Each range refers to the result of the preceding change. An invalid change
// rolls back the entire notification, even before a whole-document edit.
func applyDocumentChanges(content string, changes []documentChange) (string, error) {
	original := content
	for i := 0; i < len(changes); {
		change := changes[i]
		if (change.Partial == nil) == (change.WholeDocument == nil) {
			return original, fmt.Errorf("content change %d must contain exactly one change kind", i)
		}
		if whole := change.WholeDocument; whole != nil {
			content = whole.Text
			i++
			continue
		}

		end := i + 1
		for end < len(changes) && changes[end].Partial != nil && changes[end].WholeDocument == nil {
			end++
		}
		var err error
		content, err = applyPartialChanges(content, changes[i:end], i, end == len(changes))
		if err != nil {
			return original, err
		}
		i = end
	}
	return content, nil
}

func applyPartialChanges(content string, changes []documentChange, first int, keep bool) (string, error) {
	// A whole replacement or an invalid entry makes the output unobservable.
	// Ordered positions cannot reverse under clamping. Only an inverted
	// range needs the preceding text to decide whether its offsets coincide.
	if !keep {
		for len(changes) > 0 {
			r := changes[len(changes)-1].Partial.Range
			if lsproto.ComparePositions(r.Start, r.End) > 0 {
				break
			}
			changes = changes[:len(changes)-1]
		}
		if len(changes) == 0 {
			return content, nil
		}
	}
	if len(changes) == 1 {
		partial := changes[0].Partial
		start, end := singleEditOffsets(content, partial.Range.Start, partial.Range.End)
		if start > end {
			return "", fmt.Errorf("content change %d has reversed range", first)
		}
		if start == end && partial.Text == "" {
			return content, nil
		}
		if start == 0 && end == len(content) {
			return partial.Text, nil
		}
		var out strings.Builder
		out.Grow(len(content) - (end - start) + len(partial.Text))
		out.WriteString(content[:start])
		out.WriteString(partial.Text)
		out.WriteString(content[end:])
		return out.String(), nil
	}

	doc := documentBuffer{source: content}
	i := doc.writeForward(changes)
	if i == len(changes) {
		return doc.finish(), nil
	}

	doc.lines = computeLSPLineStarts(doc.text())
	spans := make([]byteSpan, 0, 32)
	var prefix lineCursor
	for i < len(changes) {
		end := i + reverseRunLength(changes[i:])
		run := changes[i:end]
		spans = slices.Grow(spans[:0], len(run))[:len(run)]
		window := spans
		n := prefix.planReverseEdits(doc.text(), doc.lines, run, window)
		untouched := len(doc.text())
		for {
			if n == 0 {
				return "", fmt.Errorf("content change %d has reversed range", first+i)
			}
			untouched = min(untouched, window[n-1].start)
			doc.apply(changes[i:], window[:n], i+n < len(changes))
			i += n
			if i == end {
				break
			}

			// Re-resolve the dependent edit on live text. Once it starts
			// strictly inside the original prefix, all earlier positions
			// can use the snapshot again. Each range is visited at most twice.
			window = window[n:]
			run = run[n:]
			var cursor lineCursor
			window[0] = cursor.resolve(doc.text(), doc.lines, run[0].Partial.Range)
			if window[0].start >= untouched {
				n = independentPrefix(doc.text(), run[:1], window[:1])
			} else {
				n = independentPrefix(doc.text(), run, window)
			}
		}
	}
	return doc.finish(), nil
}

// Check the end of each replacement in the updated coordinates before
// scanning the source. Its byte length bounds its UTF-16 width.
// At a change of direction, leave both edits for the general path so
// the first edit of a reverse run can still be grouped with its neighbors.
func forwardRunLength(changes []documentChange) int {
	for i, change := range changes {
		edit := change.Partial
		start, end := edit.Range.Start, edit.Range.End
		if start.Line != end.Line || start.Character > end.Character || hasLineBreak(edit.Text) {
			return i
		}
		if i == 0 {
			continue
		}
		prev := changes[i-1].Partial
		left := prev.Range.Start
		if start.Line < left.Line {
			return i - 1
		}
		if start.Line == left.Line {
			gap := int64(start.Character) - int64(left.Character)
			if gap < int64(len(prev.Text)) && (gap <= 0 || gap < int64(core.UTF16Len(prev.Text))) {
				return i - 1
			}
		}
	}
	return len(changes)
}

// A run ends at the first edit that might refer to already edited text.
// Position order is only a candidate filter. Byte offsets are checked below.
func reverseRunLength(changes []documentChange) int {
	for i := 1; i < len(changes); i++ {
		prev := changes[i-1].Partial.Range
		// An inverted range breaks position order, but its endpoints can
		// still clamp to the same byte. Validate it before scanning on.
		if lsproto.ComparePositions(prev.Start, prev.End) > 0 ||
			lsproto.ComparePositions(changes[i].Partial.Range.End, prev.Start) > 0 {
			return i
		}
	}
	return len(changes)
}

// Visit endpoints from left to right so each line prefix is decoded once.
// Spans keep the input order, including multiple insertions at the same point.
// Return the number of leading edits that can use this snapshot.
func (prefix *lineCursor) planReverseEdits(text string, lines []int, run []documentChange, spans []byteSpan) int {
	// The bytes before the leftmost start survive the entire run. Save
	// that position for the next run, then scan the rest on a copy.
	start, exact := prefix.seek(text, lines, run[len(run)-1].Partial.Range.Start)
	cursor := *prefix
	for i := len(run) - 1; i >= 0; i-- {
		spans[i] = cursor.resolve(text, lines, run[i].Partial.Range)
	}
	n := independentPrefix(text, run, spans)
	// A dependent edit can move the boundary. A trailing CR or incomplete
	// UTF-8 sequence can join the replacement and change the position.
	if n != len(run) || !exact || start > 0 && text[start-1] == '\r' || !hasCleanTrailingUTF8(text, start) {
		*prefix = lineCursor{}
	}
	return n
}

func independentPrefix(text string, run []documentChange, spans []byteSpan) int {
	// Replay only the boundaries in notification order. For adjacent
	// deletions the first surviving byte can be several edits to the right.
	boundary := len(text)
	suffixLF := false
	for i, span := range spans {
		if span.start > span.end {
			return i
		}
		if i > 0 {
			// A clamped endpoint strictly before the boundary already
			// found its line break or surrogate pair in unchanged bytes.
			if span.end > boundary || span.end == boundary && span.boundaryClamped || !hasCleanTrailingUTF8(text, boundary) {
				return i
			}
			if span.end == boundary && boundary > 0 && text[boundary-1] == '\r' {
				wasCRLF := boundary < len(text) && text[boundary] == '\n'
				if wasCRLF != suffixLF {
					return i
				}
			}
		}
		if replacement := run[i].Partial.Text; len(replacement) > 0 {
			suffixLF = replacement[0] == '\n'
		} else if span.end < boundary {
			suffixLF = text[span.end] == '\n'
		}
		boundary = span.start
	}
	return len(spans)
}

// A malformed UTF-8 tail can combine with replacement bytes and change the
// decoding of a position in the otherwise untouched prefix.
func hasCleanTrailingUTF8(content string, offset int) bool {
	if offset == 0 || content[offset-1] < utf8.RuneSelf {
		return true
	}
	r, size := utf8.DecodeLastRuneInString(content[:offset])
	return r != utf8.RuneError || size == 3
}

// documentBuffer owns the working bytes and line index for one sequence of
// partial edits. The first write materializes the original string only once.
type documentBuffer struct {
	source string
	buf    []byte
	lines  []int
}

// A borrowed view is valid only until the next edit.
func (doc *documentBuffer) text() string {
	if doc.buf == nil {
		return doc.source
	}
	return bytesStringView(doc.buf)
}

// The output prefix is final and the rest is still a suffix of content.
// Track its original byte offset and its column in the edited document.
// If a range depends on an earlier edit, keep the completed prefix so
// the general path can resume in the same buffer.
func (doc *documentBuffer) writeForward(changes []documentChange) int {
	n := forwardRunLength(changes)
	if n < 2 {
		return 0
	}
	content := doc.source
	var line uint32
	var column uint64
	var cursor, written int
	for i, change := range changes[:n] {
		edit := change.Partial
		start, end := edit.Range.Start, edit.Range.End
		at := cursor
		if start.Line != line {
			var ok bool
			at, ok = findLSPLineStart(content, cursor, line, start.Line)
			if !ok {
				break
			}
			line, column = start.Line, 0
		}
		from, to, exact := sameLineOffsets(content, at, column, start.Character, end.Character)
		if !exact || hasLineBreak(content[at:to]) {
			break
		}
		// Only a deletion can expose LF after a standalone CR here.
		if edit.Text == "" && from > 0 && content[from-1] == '\r' {
			break
		}
		if !hasCleanTrailingUTF8(content, from) || !hasCleanTrailingUTF8(edit.Text, len(edit.Text)) {
			break
		}
		if i == 0 {
			size := len(content) - (to - from) + len(edit.Text)
			doc.buf = slices.Grow([]byte{}, initialDocumentCapacity(size, doc.lines, changes[1:]))
		}
		doc.buf = append(doc.buf, content[cursor:from]...)
		doc.buf = append(doc.buf, edit.Text...)
		cursor = to
		written++
		if i+1 < n && changes[i+1].Partial.Range.Start.Line == line {
			column = uint64(start.Character) + uint64(core.UTF16Len(edit.Text))
		}
	}
	if written != 0 {
		doc.buf = append(doc.buf, content[cursor:]...)
		doc.source = ""
	}
	return written
}

// Write the planned prefix, then update its line index once. Later edits
// can only observe the result of the entire group.
func (doc *documentBuffer) apply(changes []documentChange, spans []byteSpan, updateLines bool) {
	if len(spans) == 1 && doc.buf != nil {
		span, replacement := spans[0], changes[0].Partial.Text
		if updateLines && len(replacement) == span.end-span.start {
			updateLines = !sameLineBreaks(doc.text()[span.start:span.end], replacement)
		}
		doc.buf = slices.Replace(doc.buf, span.start, span.end, []byte(replacement)...)
	} else {
		doc.writeBatch(changes, spans)
	}
	if updateLines {
		doc.lines = updateLSPLineStarts(doc.text(), doc.lines, changes[:len(spans)], spans)
	}
}

// Gaps between edits keep their order. Move left-shifting gaps from
// left to right, then right-shifting gaps from right to left. Neither
// pass can overwrite a gap the other pass still needs to read.
func (doc *documentBuffer) writeBatch(changes []documentChange, spans []byteSpan) {
	delta := 0
	for i := len(spans) - 1; i >= 0; i-- {
		span := spans[i]
		delta += len(changes[i].Partial.Text) - (span.end - span.start)
		if doc.buf != nil && delta < 0 {
			next := len(doc.buf)
			if i > 0 {
				next = spans[i-1].start
			}
			copy(doc.buf[span.end+delta:], doc.buf[span.end:next])
		}
	}
	if doc.buf == nil {
		doc.materialize(changes, spans, len(doc.source)+delta)
		return
	}

	// Place replacements during the backwards pass, after every gap
	// to their right has reached its final location.
	cursor := len(doc.buf)
	size := cursor + delta
	buf := doc.buf
	if delta > 0 {
		buf = slices.Grow(buf, delta)[:size]
	}
	for i, span := range spans {
		if delta > 0 {
			copy(buf[span.end+delta:], buf[span.end:cursor])
		}
		replacement := changes[i].Partial.Text
		at := span.end + delta - len(replacement)
		copy(buf[at:], replacement)
		cursor, delta = span.start, at-span.start
	}
	doc.buf = buf[:size]
}

// The initial batch can copy directly from the immutable document.
func (doc *documentBuffer) materialize(changes []documentChange, spans []byteSpan, size int) {
	buf := slices.Grow([]byte{}, initialDocumentCapacity(size, doc.lines, changes[len(spans):]))
	cursor := 0
	for i := len(spans) - 1; i >= 0; i-- {
		span := spans[i]
		buf = append(buf, doc.source[cursor:span.start]...)
		buf = append(buf, changes[i].Partial.Text...)
		cursor = span.end
	}
	doc.buf = append(buf, doc.source[cursor:]...)
	doc.source = ""
}

// A valid single-line range consumes at least one byte per UTF-16 unit.
// Reserve space for each replacement, but only carry growth across ASCII
// edits. Multibyte payloads may replace the same bytes many times.
func initialDocumentCapacity(size int, lines []int, remaining []documentChange) int {
	// An insertion prefix has exact byte growth, including non-ASCII text.
	for len(remaining) > 0 && remaining[0].Partial.Range.Start == remaining[0].Partial.Range.End {
		size += len(remaining[0].Partial.Text)
		remaining = remaining[1:]
	}
	var growth, peak int64
	for i, change := range remaining {
		edit := change.Partial
		start, end := edit.Range.Start, edit.Range.End
		if start.Line != end.Line || start.Character > end.Character {
			// Estimate a whole-line replacement from the original table.
			// Earlier edits can move lines, so don't carry this estimate forward.
			if start.Line < end.Line && start.Character == 0 && end.Character == 0 && uint64(end.Line) < uint64(len(lines)) {
				width := lines[end.Line] - lines[start.Line]
				peak = max(peak, growth+int64(len(edit.Text)-width))
			}
			growth = 0
			continue
		}
		growth += int64(len(edit.Text)) - int64(end.Character-start.Character)
		peak = max(peak, growth)
		if i+1 < len(remaining) && growth > 0 && strings.IndexFunc(edit.Text, func(r rune) bool { return r >= utf8.RuneSelf }) >= 0 {
			growth = 0
		}
	}
	return size + int(peak)
}

func bytesStringView(buf []byte) string {
	return unsafe.String(unsafe.SliceData(buf), len(buf))
}

// Transfer ownership to the document mirror. Compact a buffer that would
// otherwise retain more unused storage than the document itself.
func (doc *documentBuffer) finish() string {
	if cap(doc.buf)-len(doc.buf) > len(doc.buf) {
		return string(doc.buf)
	}
	return bytesStringView(doc.buf)
}
