package lsp

import (
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/lsp/lsproto"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/cachedvfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	"github.com/web-infra-dev/rslint/internal/config"
	"github.com/web-infra-dev/rslint/internal/linter"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rules"
	"github.com/web-infra-dev/rslint/internal/utils"
)

func partialDocumentChange(
	startLine uint32,
	startCharacter uint32,
	endLine uint32,
	endCharacter uint32,
	text string,
) lsproto.TextDocumentContentChangePartialOrWholeDocument {
	return lsproto.TextDocumentContentChangePartialOrWholeDocument{
		Partial: &lsproto.TextDocumentContentChangePartial{
			Range: lsproto.Range{
				Start: lsproto.Position{Line: startLine, Character: startCharacter},
				End:   lsproto.Position{Line: endLine, Character: endCharacter},
			},
			Text: text,
		},
	}
}

func wholeDocumentChange(text string) lsproto.TextDocumentContentChangePartialOrWholeDocument {
	return lsproto.TextDocumentContentChangePartialOrWholeDocument{
		WholeDocument: &lsproto.TextDocumentContentChangeWholeDocument{Text: text},
	}
}

func TestApplyDocumentChanges(t *testing.T) {
	t.Parallel()

	rangeLength := uint32(999)
	tests := []struct {
		name    string
		content string
		changes []lsproto.TextDocumentContentChangePartialOrWholeDocument
		want    string
		wantErr bool
	}{
		{
			name:    "empty change list",
			content: "unchanged",
			want:    "unchanged",
		},
		{
			name:    "whole document fallback",
			content: "old",
			changes: []lsproto.TextDocumentContentChangePartialOrWholeDocument{wholeDocumentChange("new")},
			want:    "new",
		},
		{
			name:    "ASCII insertion",
			content: "abc",
			changes: []lsproto.TextDocumentContentChangePartialOrWholeDocument{partialDocumentChange(0, 1, 0, 1, "X")},
			want:    "aXbc",
		},
		{
			name:    "multiline deletion with CRLF",
			content: "a\r\nb",
			changes: []lsproto.TextDocumentContentChangePartialOrWholeDocument{partialDocumentChange(0, 1, 1, 0, "")},
			want:    "ab",
		},
		{
			name:    "changes use preceding result",
			content: "abc",
			changes: []lsproto.TextDocumentContentChangePartialOrWholeDocument{
				partialDocumentChange(0, 1, 0, 2, "XY"),
				partialDocumentChange(0, 3, 0, 4, "!"),
			},
			want: "aXY!",
		},
		{
			name:    "mixed whole and partial changes",
			content: "ignored",
			changes: []lsproto.TextDocumentContentChangePartialOrWholeDocument{
				wholeDocumentChange("abc"),
				partialDocumentChange(0, 3, 0, 3, "d"),
			},
			want: "abcd",
		},
		{
			name:    "UTF-16 astral character",
			content: "a😀b",
			changes: []lsproto.TextDocumentContentChangePartialOrWholeDocument{partialDocumentChange(0, 3, 0, 4, "c")},
			want:    "a😀c",
		},
		{
			name:    "UTF-16 astral insertion with sequential CRLF edit",
			content: "a😀b\r\nc",
			changes: []lsproto.TextDocumentContentChangePartialOrWholeDocument{
				partialDocumentChange(0, 3, 0, 3, "X\r\nY"),
				partialDocumentChange(1, 1, 1, 2, "B"),
			},
			want: "a😀X\r\nYB\r\nc",
		},
		{
			name:    "UTF-16 CJK character",
			content: "甲乙c",
			changes: []lsproto.TextDocumentContentChangePartialOrWholeDocument{partialDocumentChange(0, 2, 0, 3, "d")},
			want:    "甲乙d",
		},
		{
			name:    "UTF-16 offset inside surrogate pair clamps before rune",
			content: "a😀b",
			changes: []lsproto.TextDocumentContentChangePartialOrWholeDocument{partialDocumentChange(0, 2, 0, 2, "X")},
			want:    "aX😀b",
		},
		{
			name:    "LSP lines exclude Unicode line separator",
			content: "a\u2028b",
			changes: []lsproto.TextDocumentContentChangePartialOrWholeDocument{partialDocumentChange(0, 2, 0, 3, "c")},
			want:    "a\u2028c",
		},
		{
			name:    "out of bounds position clamps to document end",
			content: "abc",
			changes: []lsproto.TextDocumentContentChangePartialOrWholeDocument{partialDocumentChange(99, 99, 99, 99, "d")},
			want:    "abcd",
		},
		{
			name:    "deprecated range length is ignored",
			content: "abc",
			changes: []lsproto.TextDocumentContentChangePartialOrWholeDocument{{
				Partial: &lsproto.TextDocumentContentChangePartial{
					Range:       lsproto.Range{Start: lsproto.Position{Character: 1}, End: lsproto.Position{Character: 2}},
					RangeLength: &rangeLength, //nolint:staticcheck
					Text:        "X",
				},
			}},
			want: "aXc",
		},
		{
			name:    "reversed range is transactional",
			content: "a\nb",
			changes: []lsproto.TextDocumentContentChangePartialOrWholeDocument{
				partialDocumentChange(0, 0, 0, 1, "A"),
				partialDocumentChange(1, 0, 0, 0, "invalid"),
			},
			want:    "a\nb",
			wantErr: true,
		},
		{
			name:    "missing change kind",
			content: "abc",
			changes: []lsproto.TextDocumentContentChangePartialOrWholeDocument{{}},
			want:    "abc",
			wantErr: true,
		},
		{
			name:    "ambiguous change kind",
			content: "abc",
			changes: []lsproto.TextDocumentContentChangePartialOrWholeDocument{{
				Partial:       partialDocumentChange(0, 0, 0, 1, "A").Partial,
				WholeDocument: wholeDocumentChange("whole").WholeDocument,
			}},
			want:    "abc",
			wantErr: true,
		},
		{
			name:    "CRLF split at offset 2 followed by line 1 start edit",
			content: "a\r\nb",
			changes: []lsproto.TextDocumentContentChangePartialOrWholeDocument{
				partialDocumentChange(0, 2, 0, 2, "X"),
				partialDocumentChange(0, 0, 1, 0, "Y"),
			},
			want: "YX\nb",
		},
		{
			name:    "standalone CR merged with inserted LF shifts line 1 start",
			content: "a\rb",
			changes: []lsproto.TextDocumentContentChangePartialOrWholeDocument{
				partialDocumentChange(1, 0, 1, 0, "\nc"),
				partialDocumentChange(0, 0, 1, 0, "Z"),
			},
			want: "Zcb",
		},
		{
			name:    "clamped end at prevStart after tail insertion uses updated line length",
			content: "ab",
			changes: []lsproto.TextDocumentContentChangePartialOrWholeDocument{
				partialDocumentChange(0, 2, 0, 2, "cdef"),
				partialDocumentChange(0, 1, 0, 5, "X"),
			},
			want: "aXf",
		},
		{
			name:    "incomplete UTF-8 lead byte before prevStart completed by preceding edit",
			content: "\xe0a",
			changes: []lsproto.TextDocumentContentChangePartialOrWholeDocument{
				partialDocumentChange(0, 1, 0, 2, "\xa0\x80"),
				partialDocumentChange(0, 0, 0, 1, "Z"),
			},
			want: "Z",
		},
		{
			name:    "reversed range before later WholeDocument still fails transactionally",
			content: "a\nb",
			changes: []lsproto.TextDocumentContentChangePartialOrWholeDocument{
				partialDocumentChange(1, 0, 0, 0, "bad"),
				wholeDocumentChange("ignored"),
			},
			want:    "a\nb",
			wantErr: true,
		},
		{
			name:    "missing change kind before later WholeDocument fails transactionally",
			content: "a\nb",
			changes: []lsproto.TextDocumentContentChangePartialOrWholeDocument{
				{},
				wholeDocumentChange("ignored"),
			},
			want:    "a\nb",
			wantErr: true,
		},
		{
			name:    "reversed range in reverse-ordered batch rolls back to original",
			content: "a\nb\nc\nd",
			changes: []lsproto.TextDocumentContentChangePartialOrWholeDocument{
				partialDocumentChange(3, 0, 3, 1, "D"),
				partialDocumentChange(2, 0, 1, 0, "bad"),
			},
			want:    "a\nb\nc\nd",
			wantErr: true,
		},
		{
			name:    "single partial no-op and full-range replacement",
			content: "hello\nworld",
			changes: []lsproto.TextDocumentContentChangePartialOrWholeDocument{
				partialDocumentChange(1, 2, 1, 2, ""),
			},
			want: "hello\nworld",
		},
		{
			name:    "single partial replacing entire content",
			content: "hello\nworld",
			changes: []lsproto.TextDocumentContentChangePartialOrWholeDocument{
				partialDocumentChange(0, 0, 99, 99, "replaced"),
			},
			want: "replaced",
		},
		{
			name:    "single partial same out-of-bounds line different characters clamps to end",
			content: "abc",
			changes: []lsproto.TextDocumentContentChangePartialOrWholeDocument{
				partialDocumentChange(99, 1, 99, 5, "d"),
			},
			want: "abcd",
		},
		{
			name:    "single partial same line reversed characters fails",
			content: "abc",
			changes: []lsproto.TextDocumentContentChangePartialOrWholeDocument{
				partialDocumentChange(0, 2, 0, 1, "bad"),
			},
			want:    "abc",
			wantErr: true,
		},
		{
			name:    "single partial same line both overflowing characters succeeds",
			content: "abc",
			changes: []lsproto.TextDocumentContentChangePartialOrWholeDocument{
				partialDocumentChange(0, 10, 0, 5, "d"),
			},
			want: "abcd",
		},
		{
			name:    "single partial distinct out-of-bounds lines ascending clamps to end",
			content: "abc",
			changes: []lsproto.TextDocumentContentChangePartialOrWholeDocument{
				partialDocumentChange(10, 0, 20, 0, "d"),
			},
			want: "abcd",
		},
		{
			name:    "single partial distinct out-of-bounds lines descending clamps to end",
			content: "abc",
			changes: []lsproto.TextDocumentContentChangePartialOrWholeDocument{
				partialDocumentChange(20, 0, 10, 0, "d"),
			},
			want: "abcd",
		},
		{
			name:    "single partial reversed lines fails",
			content: "a\nb",
			changes: []lsproto.TextDocumentContentChangePartialOrWholeDocument{
				partialDocumentChange(1, 0, 0, 0, "bad"),
			},
			want:    "a\nb",
			wantErr: true,
		},
		{
			name:    "single partial out-of-bounds start line to valid end line fails",
			content: "abc",
			changes: []lsproto.TextDocumentContentChangePartialOrWholeDocument{
				partialDocumentChange(5, 0, 0, 1, "bad"),
			},
			want:    "abc",
			wantErr: true,
		},
		{
			name:    "multi-edit batch deleting entire buffer returns empty string",
			content: "abc\ndef",
			changes: []lsproto.TextDocumentContentChangePartialOrWholeDocument{
				partialDocumentChange(0, 0, 0, 4, ""),
				partialDocumentChange(0, 0, 0, 3, ""),
			},
			want: "",
		},
		{
			name:    "mixed forward partials then WholeDocument then multiple partials reuses buffer",
			content: "abcdef",
			changes: []lsproto.TextDocumentContentChangePartialOrWholeDocument{
				partialDocumentChange(0, 0, 0, 1, "A"),
				partialDocumentChange(0, 1, 0, 2, "B"),
				wholeDocumentChange("xy"),
				partialDocumentChange(0, 0, 0, 1, "X"),
				partialDocumentChange(0, 1, 0, 2, "Y"),
			},
			want: "XY",
		},
		{
			name:    "reverse-ordered prefix followed by forward partial transitions multi-span prefix cleanly",
			content: "a\nb\nc\n",
			changes: []lsproto.TextDocumentContentChangePartialOrWholeDocument{
				partialDocumentChange(2, 0, 2, 1, "C"),
				partialDocumentChange(1, 0, 1, 1, "B"),
				partialDocumentChange(2, 0, 2, 1, "c2"),
			},
			want: "a\nB\nc2\n",
		},
		{
			name:    "missing change kind after valid first partial fails transactionally",
			content: "a\nb",
			changes: []lsproto.TextDocumentContentChangePartialOrWholeDocument{
				partialDocumentChange(1, 0, 1, 1, "B"),
				{},
			},
			want:    "a\nb",
			wantErr: true,
		},
		{
			name:    "missing change kind in incremental phase fails transactionally",
			content: "a\nb",
			changes: []lsproto.TextDocumentContentChangePartialOrWholeDocument{
				partialDocumentChange(0, 0, 0, 1, "A"),
				partialDocumentChange(1, 0, 1, 1, "B"),
				{},
			},
			want:    "a\nb",
			wantErr: true,
		},
		{
			name:    "leading WholeDocuments only",
			content: "old",
			changes: []lsproto.TextDocumentContentChangePartialOrWholeDocument{
				wholeDocumentChange("mid"),
				wholeDocumentChange("final"),
			},
			want: "final",
		},
		{
			name:    "reverse-ordered prefix followed by trailing WholeDocument",
			content: "a\nb\nc",
			changes: []lsproto.TextDocumentContentChangePartialOrWholeDocument{
				partialDocumentChange(2, 0, 2, 1, "C"),
				partialDocumentChange(1, 0, 1, 1, "B"),
				wholeDocumentChange("reset"),
			},
			want: "reset",
		},
		{
			name:    "standalone CR with non-LF insertion at line 1 keeps adjacent line 0 edit exact",
			content: "a\rb\rc",
			changes: []lsproto.TextDocumentContentChangePartialOrWholeDocument{
				partialDocumentChange(1, 0, 1, 0, "//"),
				partialDocumentChange(0, 0, 1, 0, "X\r"),
			},
			want: "X\r//b\rc",
		},
		{
			name:    "standalone CR deletion exposing LF merges CRLF and shifts line 1 start",
			content: "a\rb\nc",
			changes: []lsproto.TextDocumentContentChangePartialOrWholeDocument{
				partialDocumentChange(1, 0, 1, 1, ""),
				partialDocumentChange(0, 0, 1, 0, "Z"),
			},
			want: "Zc",
		},
		{
			name:    "CRLF split at mid-terminator offset followed by edit at same offset",
			content: "a\r\nb",
			changes: []lsproto.TextDocumentContentChangePartialOrWholeDocument{
				partialDocumentChange(0, 2, 0, 3, "X"),
				partialDocumentChange(0, 0, 0, 2, "Y"),
			},
			want: "YXb",
		},
		{
			name:    "adversarial CRLF coupling when deleting CR-terminated middle segment before CRLF",
			content: "a\rb\r\n",
			changes: []lsproto.TextDocumentContentChangePartialOrWholeDocument{
				partialDocumentChange(1, 0, 1, 2, ""),
				partialDocumentChange(0, 0, 1, 0, "Z"),
			},
			want: "Z",
		},
		{
			name:    "clamped out-of-bounds End.Character across deleted LF line break",
			content: "hello\nworld",
			changes: []lsproto.TextDocumentContentChangePartialOrWholeDocument{
				partialDocumentChange(0, 5, 1, 0, ""),
				partialDocumentChange(0, 0, 0, 8, "Z"),
			},
			want: "Zld",
		},
		{
			name:    "clamped out-of-bounds End.Character across tail insertion at EOF",
			content: "hello",
			changes: []lsproto.TextDocumentContentChangePartialOrWholeDocument{
				partialDocumentChange(0, 5, 0, 5, "world"),
				partialDocumentChange(0, 0, 0, 8, "Z"),
			},
			want: "Zld",
		},
		{
			name:    "adjacent whole-line deletions on standalone CR lines",
			content: "a\rb\rc\rd\r",
			changes: []lsproto.TextDocumentContentChangePartialOrWholeDocument{
				partialDocumentChange(2, 0, 3, 0, ""),
				partialDocumentChange(1, 0, 2, 0, ""),
			},
			want: "a\rd\r",
		},
		{
			name:    "deletion to EOF after standalone CR followed by adjacent edit",
			content: "a\rb\rc",
			changes: []lsproto.TextDocumentContentChangePartialOrWholeDocument{
				partialDocumentChange(1, 0, 2, 1, ""),
				partialDocumentChange(0, 0, 1, 0, "X\r"),
			},
			want: "X\r",
		},
		{
			name:    "batch same-line inverted range clamping and reversed check",
			content: "a😀b\ncde",
			changes: []lsproto.TextDocumentContentChangePartialOrWholeDocument{
				partialDocumentChange(0, 2, 0, 1, "X"),
				partialDocumentChange(1, 10, 1, 5, "Y"),
			},
			want: "aX😀b\ncdeY",
		},
		{
			name:    "batch out-of-bounds same-line range followed by earlier line edit",
			content: "abc\ndef",
			changes: []lsproto.TextDocumentContentChangePartialOrWholeDocument{
				partialDocumentChange(99, 1, 99, 5, "!"),
				partialDocumentChange(0, 0, 0, 1, "A"),
			},
			want: "Abc\ndef!",
		},
		{
			name:    "single partial mid-CRLF start to after-CRLF end on same line",
			content: "a\r\nb",
			changes: []lsproto.TextDocumentContentChangePartialOrWholeDocument{
				partialDocumentChange(0, 2, 0, 3, "X"),
			},
			want: "a\rXb",
		},
		{
			name:    "single partial control tab character on line",
			content: "a\tb\nc",
			changes: []lsproto.TextDocumentContentChangePartialOrWholeDocument{
				partialDocumentChange(0, 2, 0, 3, "B"),
			},
			want: "a\tB\nc",
		},
		{
			name:    "forward edit on later out-of-bounds line transitions to sequential path",
			content: "abc\ndef",
			changes: []lsproto.TextDocumentContentChangePartialOrWholeDocument{
				partialDocumentChange(0, 1, 0, 2, "B"),
				partialDocumentChange(99, 0, 99, 0, "!"),
			},
			want: "aBc\ndef!",
		},
		{
			name:    "multiline edit whose End.Line is out-of-bounds transitions to sequential path",
			content: "abc\ndef",
			changes: []lsproto.TextDocumentContentChangePartialOrWholeDocument{
				partialDocumentChange(1, 0, 1, 1, "D"),
				partialDocumentChange(0, 1, 99, 0, "Z"),
			},
			want: "aZ",
		},
		{
			name:    "multiline edit whose End.Line starts past prevStart transitions to sequential path",
			content: "abc\ndef\nghi",
			changes: []lsproto.TextDocumentContentChangePartialOrWholeDocument{
				partialDocumentChange(0, 1, 0, 2, "B"),
				partialDocumentChange(0, 0, 2, 1, "X"),
			},
			want: "Xhi",
		},
		{
			name:    "multiline edit whose Start.Character exceeds prevStart on same line transitions cleanly",
			content: "abcdef\nghi",
			changes: []lsproto.TextDocumentContentChangePartialOrWholeDocument{
				partialDocumentChange(1, 1, 1, 2, "H"),
				partialDocumentChange(0, 99, 1, 1, "X"),
			},
			want: "abcdef\nXHi",
		},
		{
			name:    "multiline edit whose End.Character exceeds prevStart on later line transitions cleanly",
			content: "abc\ndefghi",
			changes: []lsproto.TextDocumentContentChangePartialOrWholeDocument{
				partialDocumentChange(1, 2, 1, 3, "F"),
				partialDocumentChange(0, 1, 1, 5, "X"),
			},
			want: "aXi",
		},
		{
			name:    "reversed range on later line after forward break fails transactionally",
			content: "const oldName = 0;\nconst value = 'éééé';\n",
			changes: []lsproto.TextDocumentContentChangePartialOrWholeDocument{
				partialDocumentChange(0, 6, 0, 13, "newName"),
				partialDocumentChange(1, 18, 1, 15, "bad"),
			},
			want:    "const oldName = 0;\nconst value = 'éééé';\n",
			wantErr: true,
		},
		{
			name:    "reversed range later on same line after forward break fails transactionally",
			content: "const oldName = 'éééé';\n",
			changes: []lsproto.TextDocumentContentChangePartialOrWholeDocument{
				partialDocumentChange(0, 6, 0, 13, "newName"),
				partialDocumentChange(0, 20, 0, 17, "bad"),
			},
			want:    "const oldName = 'éééé';\n",
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := applyDocumentChanges(tt.content, tt.changes)
			if (err != nil) != tt.wantErr {
				t.Fatalf("applyDocumentChanges() error = %v, wantErr %v", err, tt.wantErr)
			}
			if got != tt.want {
				t.Fatalf("applyDocumentChanges() = %q, want %q", got, tt.want)
			}

			refGot, refErr := applyDocumentChangesReference(tt.content, tt.changes)
			if (err != nil) != (refErr != nil) {
				t.Fatalf("error parity mismatch: got %v, ref %v", err, refErr)
			}
			if err != nil && err.Error() != refErr.Error() {
				t.Fatalf("error message mismatch: got %q, ref %q", err.Error(), refErr.Error())
			}
			if got != refGot {
				t.Fatalf("output parity mismatch: got %q, ref %q", got, refGot)
			}
		})
	}
}

func applyDocumentChangesReference(
	content string,
	changes []lsproto.TextDocumentContentChangePartialOrWholeDocument,
) (string, error) {
	original := content
	for i, change := range changes {
		if (change.Partial == nil) == (change.WholeDocument == nil) {
			return original, fmt.Errorf("content change %d must contain exactly one change kind", i)
		}

		if whole := change.WholeDocument; whole != nil {
			content = whole.Text
			continue
		}

		partial := change.Partial
		lineStarts := computeLSPLineStartsReference(content)
		start := lspUTF16PositionToOffsetReference(content, lineStarts, partial.Range.Start)
		end := lspUTF16PositionToOffsetReference(content, lineStarts, partial.Range.End)
		if start > end {
			return original, fmt.Errorf("content change %d has reversed range", i)
		}

		var updated strings.Builder
		updated.Grow(len(content) - (end - start) + len(partial.Text))
		updated.WriteString(content[:start])
		updated.WriteString(partial.Text)
		updated.WriteString(content[end:])
		content = updated.String()
	}

	return content, nil
}

func lspUTF16PositionToOffsetReference(content string, lineStarts []int, position lsproto.Position) int {
	line := uint64(position.Line)
	if line >= uint64(len(lineStarts)) {
		return len(content)
	}

	lineIndex := int(line)
	lineStart := lineStarts[lineIndex]
	lineEnd := len(content)
	if line+1 < uint64(len(lineStarts)) {
		lineEnd = lineStarts[lineIndex+1]
	}

	offset := lineStart
	character := uint64(position.Character)
	var utf16Offset uint64
	for offset < lineEnd {
		r, size := utf8.DecodeRuneInString(content[offset:lineEnd])
		units := uint64(utf16.RuneLen(r))
		if utf16Offset+units > character {
			break
		}
		utf16Offset += units
		offset += size
	}
	return offset
}

func computeLSPLineStartsReference(content string) []int {
	lineStarts := make([]int, 1, strings.Count(content, "\n")+1)
	for offset := 0; offset < len(content); {
		switch content[offset] {
		case '\r':
			offset++
			if offset < len(content) && content[offset] == '\n' {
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

func randomLSPFragment(rng *rand.Rand, allowInvalidUTF8 bool, maxTokens int) string {
	tokens := []string{
		"", "a", "bc", "XYZ", " ", "\t",
		"\n", "\r", "\r\n", "\r\r\n", "\n\r",
		"\u2028", "\u2029",
		"甲", "乙丙", "😀", "🧪🚀", "a😀\r\nb",
	}
	invalidTokens := []string{
		"\x80", "\xc0", "\xe0", "\xe0\xa0", "\xa0\x80", "\xf0\x9f", "\xff",
	}
	count := rng.IntN(maxTokens + 1)
	var b strings.Builder
	for range count {
		if allowInvalidUTF8 && rng.IntN(5) == 0 {
			b.WriteString(invalidTokens[rng.IntN(len(invalidTokens))])
		} else {
			b.WriteString(tokens[rng.IntN(len(tokens))])
		}
	}
	return b.String()
}

func byteOffsetToExactLSPPosition(content string, lineStarts []int, targetOffset int) (lsproto.Position, bool) {
	if targetOffset < 0 || targetOffset > len(content) {
		return lsproto.Position{}, false
	}
	lineIdx, found := slices.BinarySearch(lineStarts, targetOffset)
	if !found {
		lineIdx--
	}
	// If targetOffset == len(content) and lineStarts ends with len(content), BinarySearch finds it.
	lineStart := lineStarts[lineIdx]
	var utf16Col uint32
	off := lineStart
	for off < targetOffset {
		r, size := utf8.DecodeRuneInString(content[off:targetOffset])
		if off+size > targetOffset {
			return lsproto.Position{}, false
		}
		utf16Col += uint32(utf16.RuneLen(r))
		off += size
	}
	pos := lsproto.Position{Line: uint32(lineIdx), Character: utf16Col}
	if lspUTF16PositionToOffsetReference(content, lineStarts, pos) != targetOffset {
		return lsproto.Position{}, false
	}
	return pos, true
}

func TestApplyDocumentChangesDifferentialRandomized(t *testing.T) {
	t.Parallel()

	rng := rand.New(rand.NewPCG(0x20261209, 0x52534c494e54))
	const totalSequences = 3000

	for seq := range totalSequences {
		regime := seq % 5
		allowInvalid := regime == 3 || (regime == 4 && rng.IntN(3) == 0)
		initial := randomLSPFragment(rng, allowInvalid, 40)

		var changes []lsproto.TextDocumentContentChangePartialOrWholeDocument

		switch regime {
		case 0:
			// Reverse-sorted non-overlapping partial edits (up to 70 edits so
			// stackSpans -> heapSpans promotion past 32 entries is exercised).
			if seq%2 == 0 {
				initial = randomLSPFragment(rng, false, 180)
			}
			lineStarts := computeLSPLineStartsReference(initial)
			var validOffsets []int
			for off := 0; off <= len(initial); off++ {
				if _, ok := byteOffsetToExactLSPPosition(initial, lineStarts, off); ok {
					validOffsets = append(validOffsets, off)
				}
			}
			k := 1 + rng.IntN(70)
			cursor := len(validOffsets) - 1
			smallSteps := seq%2 == 0
			for range k {
				if cursor < 0 {
					break
				}
				var startIdx, endIdx int
				if smallSteps {
					endStep := rng.IntN(min(3, cursor+1))
					endIdx = cursor - endStep
					startStep := rng.IntN(min(3, endIdx+1))
					startIdx = endIdx - startStep
				} else {
					endIdx = rng.IntN(cursor + 1)
					startIdx = rng.IntN(endIdx + 1)
				}
				sPos, _ := byteOffsetToExactLSPPosition(initial, lineStarts, validOffsets[startIdx])
				ePos, _ := byteOffsetToExactLSPPosition(initial, lineStarts, validOffsets[endIdx])
				rep := randomLSPFragment(rng, false, 8)
				changes = append(changes, partialDocumentChange(sPos.Line, sPos.Character, ePos.Line, ePos.Character, rep))
				// Allow adjacent edits (end_next == start_prev) half the time.
				if rng.IntN(2) == 0 {
					cursor = startIdx
				} else {
					cursor = startIdx - 1
				}
			}

		case 1:
			// Forward-ordered sequential edits evaluated against evolving document.
			sim := initial
			k := 1 + rng.IntN(50)
			prevLine := uint32(0)
			for range k {
				ls := computeLSPLineStartsReference(sim)
				totalLines := uint32(len(ls))
				sLine := prevLine
				if sLine < totalLines {
					sLine += uint32(rng.IntN(int(totalLines - sLine)))
				}
				eLine := sLine + uint32(rng.IntN(3))
				sChar := uint32(rng.IntN(10))
				eChar := sChar + uint32(rng.IntN(6))
				if eLine > sLine {
					eChar = uint32(rng.IntN(10))
				}
				rep := randomLSPFragment(rng, false, 10)
				ch := partialDocumentChange(sLine, sChar, eLine, eChar, rep)
				nextSim, err := applyDocumentChangesReference(sim, []lsproto.TextDocumentContentChangePartialOrWholeDocument{ch})
				if err == nil {
					changes = append(changes, ch)
					sim = nextSim
					prevLine = sLine
				}
			}

		case 2:
			// Arbitrary overlapping, boundary-clamping, CRLF-splitting, and large
			// multi-newline insertions (overflowing stackWin [16]int).
			k := 1 + rng.IntN(55)
			for range k {
				maxLine := uint32(12)
				if rng.IntN(8) == 0 {
					maxLine = 50
				}
				sLine := uint32(rng.IntN(int(maxLine)))
				eLine := sLine
				if rng.IntN(3) == 0 {
					eLine = sLine + uint32(rng.IntN(4))
				}
				sChar := uint32(rng.IntN(12))
				eChar := sChar + uint32(rng.IntN(8))
				if eLine > sLine {
					eChar = uint32(rng.IntN(12))
				}
				maxTok := 8
				if rng.IntN(10) == 0 {
					maxTok = 45 // Exercise >16 newlines in a single edit window.
				}
				rep := randomLSPFragment(rng, false, maxTok)
				changes = append(changes, partialDocumentChange(sLine, sChar, eLine, eChar, rep))
			}

		case 3:
			// Invalid UTF-8 + emojis + CRLF boundary soup.
			k := 1 + rng.IntN(40)
			for range k {
				sLine := uint32(rng.IntN(10))
				eLine := sLine + uint32(rng.IntN(3))
				sChar := uint32(rng.IntN(10))
				eChar := sChar + uint32(rng.IntN(6))
				if eLine > sLine {
					eChar = uint32(rng.IntN(10))
				}
				rep := randomLSPFragment(rng, true, 8)
				changes = append(changes, partialDocumentChange(sLine, sChar, eLine, eChar, rep))
			}

		case 4:
			// Mixed WholeDocument + Partial + injected malformed/reversed entries.
			k := rng.IntN(35)
			for range k {
				roll := rng.IntN(20)
				switch {
				case roll < 3:
					changes = append(changes, wholeDocumentChange(randomLSPFragment(rng, allowInvalid, 25)))
				case roll == 3:
					// Potentially reversed range.
					changes = append(changes, partialDocumentChange(
						uint32(1+rng.IntN(8)), uint32(rng.IntN(8)),
						uint32(rng.IntN(4)), uint32(rng.IntN(4)),
						randomLSPFragment(rng, allowInvalid, 4),
					))
				case roll == 4 && rng.IntN(4) == 0:
					// Missing kind.
					changes = append(changes, lsproto.TextDocumentContentChangePartialOrWholeDocument{})
				case roll == 5 && rng.IntN(4) == 0:
					// Ambiguous kind.
					changes = append(changes, lsproto.TextDocumentContentChangePartialOrWholeDocument{
						Partial:       partialDocumentChange(0, 0, 0, 0, "x").Partial,
						WholeDocument: wholeDocumentChange("y").WholeDocument,
					})
				default:
					sLine := uint32(rng.IntN(8))
					eLine := sLine + uint32(rng.IntN(3))
					sChar := uint32(rng.IntN(8))
					eChar := sChar + uint32(rng.IntN(6))
					if eLine > sLine {
						eChar = uint32(rng.IntN(8))
					}
					changes = append(changes, partialDocumentChange(
						sLine, sChar, eLine, eChar,
						randomLSPFragment(rng, allowInvalid, 8),
					))
				}
			}
		}

		want, wantErr := applyDocumentChangesReference(initial, changes)
		got, gotErr := applyDocumentChanges(initial, changes)

		if (gotErr != nil) != (wantErr != nil) {
			t.Fatalf("seq %d (regime %d): error mismatch: gotErr=%v, wantErr=%v", seq, regime, gotErr, wantErr)
		}
		if gotErr != nil {
			if gotErr.Error() != wantErr.Error() {
				t.Fatalf("seq %d (regime %d): error string mismatch: got %q, want %q", seq, regime, gotErr.Error(), wantErr.Error())
			}
			if got != initial {
				t.Fatalf("seq %d (regime %d): failed batch did not roll back to original", seq, regime)
			}
		}
		if got != want {
			t.Fatalf("seq %d (regime %d): content mismatch:\ngot:  %q\nwant: %q", seq, regime, got, want)
		}
	}
}

func TestUpdateLSPLineStartsIncrementalDifferential(t *testing.T) {
	t.Parallel()

	rng := rand.New(rand.NewPCG(0x99887766, 0x11223344))
	const sequences = 2000

	for seq := range sequences {
		initial := randomLSPFragment(rng, true, 30)
		buf := []byte(initial)
		lineStarts := computeLSPLineStarts(initial)
		if wantLS := computeLSPLineStartsReference(initial); !slices.Equal(lineStarts, wantLS) {
			t.Fatalf("seq %d initial lineStarts = %v, want %v", seq, lineStarts, wantLS)
		}

		for step := range 15 {
			sPos := lsproto.Position{
				Line:      uint32(rng.IntN(len(lineStarts) + 3)),
				Character: uint32(rng.IntN(12)),
			}
			ePos := lsproto.Position{
				Line:      sPos.Line + uint32(rng.IntN(4)),
				Character: uint32(rng.IntN(12)),
			}
			if rng.IntN(3) == 0 {
				ePos.Line = sPos.Line
				ePos.Character = sPos.Character + uint32(rng.IntN(6))
			}

			start, _ := lspPositionToOffset(bytesStringView(buf), lineStarts, sPos)
			end, _ := lspPositionToOffset(bytesStringView(buf), lineStarts, ePos)
			if start > end {
				continue
			}

			maxTok := 8
			if rng.IntN(12) == 0 {
				maxTok = 40
			}
			rep := randomLSPFragment(rng, true, maxTok)
			buf = replaceBytes(buf, start, end, rep)
			lineStarts = updateLSPLineStarts(buf, lineStarts, sPos.Line, start, ePos.Line, end, len(rep))

			wantLS := computeLSPLineStartsReference(string(buf))
			if !slices.Equal(lineStarts, wantLS) {
				t.Fatalf(
					"seq %d step %d: incremental lineStarts = %v, want %v (buf=%q, start=%d, end=%d, rep=%q)",
					seq, step, lineStarts, wantLS, string(buf), start, end, rep,
				)
			}
		}
	}
}

func TestComputeLSPLineStarts(t *testing.T) {
	t.Parallel()

	content := "a\r\nb\rc\nd\u2028e"
	want := []int{0, 3, 5, 7}
	got := computeLSPLineStarts(content)
	if len(got) != len(want) {
		t.Fatalf("computeLSPLineStarts() = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("computeLSPLineStarts() = %v, want %v", got, want)
		}
	}
}

func FuzzApplyDocumentChanges(f *testing.F) {
	f.Add("a😀b\r\nc", "X", uint32(0), uint32(1), uint32(0), uint32(3))
	f.Add("甲乙\nc", "", uint32(0), uint32(1), uint32(1), uint32(0))
	f.Add("", "content", uint32(99), uint32(99), uint32(99), uint32(99))

	f.Fuzz(func(
		t *testing.T,
		content string,
		replacement string,
		startLine uint32,
		startCharacter uint32,
		endLine uint32,
		endCharacter uint32,
	) {
		changes := []lsproto.TextDocumentContentChangePartialOrWholeDocument{
			partialDocumentChange(startLine, startCharacter, endLine, endCharacter, replacement),
		}
		want, wantErr := applyDocumentChangesReference(content, changes)
		updated, err := applyDocumentChanges(content, changes)
		if (err != nil) != (wantErr != nil) {
			t.Fatalf("error mismatch: got %v, want %v", err, wantErr)
		}
		if err != nil {
			if updated != content {
				t.Fatalf("failed change returned partial content %q, want original %q", updated, content)
			}
			return
		}
		if updated != want {
			t.Fatalf("updated = %q, want %q", updated, want)
		}
		if utf8.ValidString(content) && utf8.ValidString(replacement) && !utf8.ValidString(updated) {
			t.Fatalf("valid inputs produced invalid UTF-8: %q", updated)
		}
	})
}

var benchmarkDocumentContent string

func buildBenchmark150KBDocument() (string, int) {
	const lineTemplate = "export const value_%04d = computeItem(%d, 'alpha');\n"
	var b strings.Builder
	b.Grow(160 << 10)
	lines := 0
	for b.Len() < 150*1024 {
		fmt.Fprintf(&b, lineTemplate, lines, lines*7)
		lines++
	}
	return b.String(), lines
}

func BenchmarkApplyDocumentChanges(b *testing.B) {
	for _, tt := range []struct {
		name string
		size int
	}{
		{name: "4KiB", size: 4 << 10},
		{name: "256KiB", size: 256 << 10},
		{name: "1MiB", size: 1 << 20},
	} {
		content := strings.Repeat("a", tt.size)
		change := []lsproto.TextDocumentContentChangePartialOrWholeDocument{
			partialDocumentChange(0, uint32(tt.size/2), 0, uint32(tt.size/2), "x"),
		}
		b.Run(tt.name, func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(tt.size))
			for range b.N {
				updated, err := applyDocumentChanges(content, change)
				if err != nil {
					b.Fatal(err)
				}
				benchmarkDocumentContent = updated
			}
		})
	}
}

func BenchmarkApplyDocumentChanges_SingleKeystroke(b *testing.B) {
	content, _ := buildBenchmark150KBDocument()
	change := []lsproto.TextDocumentContentChangePartialOrWholeDocument{
		partialDocumentChange(50, 18, 50, 18, "x"),
	}
	b.ReportAllocs()
	b.SetBytes(int64(len(content)))
	b.ResetTimer()
	for range b.N {
		updated, err := applyDocumentChanges(content, change)
		if err != nil {
			b.Fatal(err)
		}
		benchmarkDocumentContent = updated
	}
}

func TestApplyDocumentChangesReleasesShrunkBuffer(t *testing.T) {
	// Intentionally non-parallel so runtime.ReadMemStats observes heap retention
	// without concurrent test allocations.
	for _, tc := range []struct {
		name        string
		replacement string
	}{
		{name: "one-byte result", replacement: "x"},
		{name: "multi-byte compact result", replacement: "compact_result_12345"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runtime.GC()
			runtime.GC()
			var before runtime.MemStats
			runtime.ReadMemStats(&before)

			results := applyShrinking8MiBChanges(t, tc.replacement)
			for i, got := range results {
				if got != tc.replacement {
					t.Fatalf("result[%d] = %q, want %q", i, got, tc.replacement)
				}
			}

			runtime.GC()
			runtime.GC()
			var after runtime.MemStats
			runtime.ReadMemStats(&after)
			runtime.KeepAlive(&results)

			// Four uncompacted 9 MiB buffers would retain ~36 MiB. Require retained
			// delta to stay well below a single 8 MiB document buffer.
			const maxRetainedDelta = 4 << 20
			if after.HeapAlloc > before.HeapAlloc+maxRetainedDelta {
				t.Fatalf(
					"shrunk documents retained %d bytes (before=%d, after=%d), want <= %d extra bytes",
					after.HeapAlloc-before.HeapAlloc, before.HeapAlloc, after.HeapAlloc, maxRetainedDelta,
				)
			}
		})
	}
}

//go:noinline
func applyShrinking8MiBChanges(t *testing.T, replacement string) [4]string {
	t.Helper()
	const docSize = 8 << 20
	initial := strings.Repeat("a", docSize)
	repCols := uint32(len(replacement))
	changes := []lsproto.TextDocumentContentChangePartialOrWholeDocument{
		partialDocumentChange(0, 0, 0, 1, replacement),
		partialDocumentChange(0, repCols, 0, uint32(docSize-1)+repCols, ""),
	}
	var out [4]string
	for i := range out {
		got, err := applyDocumentChanges(initial, changes)
		if err != nil {
			t.Fatalf("applyDocumentChanges(%d): %v", i, err)
		}
		out[i] = got
	}
	return out
}

func TestApplyDocumentChangesReverseBatch33PlusDisjointEdits(t *testing.T) {
	t.Parallel()

	for _, editCount := range []int{33, 48} {
		t.Run(fmt.Sprintf("%d_disjoint_reverse_edits", editCount), func(t *testing.T) {
			t.Parallel()
			var src strings.Builder
			var want strings.Builder
			changes := make([]lsproto.TextDocumentContentChangePartialOrWholeDocument, 0, editCount)

			for line := range editCount {
				fmt.Fprintf(&src, "line_%02d = old_%02d;\n", line, line)
				fmt.Fprintf(&want, "line_%02d = new_distinct_%02d;\n", line, line)
			}
			for line := editCount - 1; line >= 0; line-- {
				rep := fmt.Sprintf("new_distinct_%02d", line)
				changes = append(changes, partialDocumentChange(uint32(line), 10, uint32(line), 16, rep))
			}

			content := src.String()
			got, err := applyDocumentChanges(content, changes)
			if err != nil {
				t.Fatalf("applyDocumentChanges() error = %v", err)
			}
			if got != want.String() {
				t.Fatalf("applyDocumentChanges() mismatch:\ngot:  %q\nwant: %q", got, want.String())
			}
			ref, refErr := applyDocumentChangesReference(content, changes)
			if refErr != nil || got != ref {
				t.Fatalf("reference parity mismatch: refErr=%v, match=%v", refErr, got == ref)
			}

			// Also verify transitioning a >32 promoted span list into the sequential
			// fallback when a trailing forward edit is appended.
			withTrailingForward := append(
				slices.Clone(changes),
				partialDocumentChange(uint32(editCount-1), 0, uint32(editCount-1), 4, "tail"),
			)
			gotMixed, errMixed := applyDocumentChanges(content, withTrailingForward)
			wantMixed, wantErrMixed := applyDocumentChangesReference(content, withTrailingForward)
			if errMixed != nil || wantErrMixed != nil || gotMixed != wantMixed {
				t.Fatalf("promoted reverse prefix + forward edit mismatch: err=%v, match=%v", errMixed, gotMixed == wantMixed)
			}
		})
	}
}

func buildStandaloneCRDocument(totalLines int) string {
	var b strings.Builder
	b.Grow(totalLines * 26)
	for i := range totalLines {
		fmt.Fprintf(&b, "const item_%04d = %04d;\r", i, i)
	}
	return b.String()
}

func TestApplyDocumentChangesReverseBatchStandaloneCR512(t *testing.T) {
	t.Parallel()

	const (
		totalLines = 4096
		editCount  = 512
		step       = totalLines / editCount
	)
	content := buildStandaloneCRDocument(totalLines)
	changes := make([]lsproto.TextDocumentContentChangePartialOrWholeDocument, 0, editCount)
	for i := editCount - 1; i >= 0; i-- {
		line := uint32(i * step)
		changes = append(changes, partialDocumentChange(line, 0, line, 0, "//"))
	}

	got, err := applyDocumentChanges(content, changes)
	if err != nil {
		t.Fatalf("applyDocumentChanges() error = %v", err)
	}
	want, err := applyDocumentChangesReference(content, changes)
	if err != nil {
		t.Fatalf("applyDocumentChangesReference() error = %v", err)
	}
	if got != want {
		t.Fatalf("standalone CR 512-edit batch mismatch (len got=%d, want=%d)", len(got), len(want))
	}
}

func buildLongCJKLiteralDocument(runeCount int) string {
	return `const s = "` + strings.Repeat("界", runeCount) + `";`
}

func TestApplyDocumentChangesLongCJKLine(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name      string
		runeCount int
		batch     int
	}{
		{name: "12KiB_single_replacement", runeCount: 4096, batch: 1},
		{name: "192KiB_single_replacement", runeCount: 65536, batch: 1},
		{name: "192KiB_reverse_32_replacements", runeCount: 65536, batch: 32},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			content := buildLongCJKLiteralDocument(tc.runeCount)
			baseCol := uint32(len(`const s = "`) + (tc.runeCount*3)/4)
			changes := make([]lsproto.TextDocumentContentChangePartialOrWholeDocument, 0, tc.batch)
			for i := tc.batch - 1; i >= 0; i-- {
				col := baseCol + uint32(i*2)
				changes = append(changes, partialDocumentChange(0, col, 0, col+1, "中"))
			}

			got, err := applyDocumentChanges(content, changes)
			if err != nil {
				t.Fatalf("applyDocumentChanges() error = %v", err)
			}
			want, err := applyDocumentChangesReference(content, changes)
			if err != nil {
				t.Fatalf("applyDocumentChangesReference() error = %v", err)
			}
			if got != want {
				t.Fatalf("CJK replacement mismatch (len got=%d, want=%d)", len(got), len(want))
			}
		})
	}
}

func buildStandaloneCRValueDocument(totalLines int) string {
	return strings.Repeat("const value = 1234567890;\r", totalLines)
}

func TestApplyDocumentChangesReverseDeleteStandaloneCR512(t *testing.T) {
	t.Parallel()

	const (
		totalLines = 4096
		firstLine  = 1536
		editCount  = 512
	)
	content := buildStandaloneCRValueDocument(totalLines)
	changes := make([]lsproto.TextDocumentContentChangePartialOrWholeDocument, 0, editCount)
	for line := firstLine + editCount - 1; line >= firstLine; line-- {
		changes = append(changes, partialDocumentChange(uint32(line), 0, uint32(line+1), 0, ""))
	}

	got, err := applyDocumentChanges(content, changes)
	if err != nil {
		t.Fatalf("applyDocumentChanges() error = %v", err)
	}
	want, err := applyDocumentChangesReference(content, changes)
	if err != nil {
		t.Fatalf("applyDocumentChangesReference() error = %v", err)
	}
	if got != want {
		t.Fatalf("standalone CR 512 adjacent deletion mismatch (len got=%d, want=%d)", len(got), len(want))
	}
}

func BenchmarkApplyDocumentChanges_LongCJKLine(b *testing.B) {
	for _, tc := range []struct {
		name      string
		runeCount int
		batch     int
	}{
		{name: "12KiB_Single", runeCount: 4096, batch: 1},
		{name: "192KiB_Single", runeCount: 65536, batch: 1},
		{name: "192KiB_Reverse32", runeCount: 65536, batch: 32},
	} {
		content := buildLongCJKLiteralDocument(tc.runeCount)
		baseCol := uint32(len(`const s = "`) + (tc.runeCount*3)/4)
		changes := make([]lsproto.TextDocumentContentChangePartialOrWholeDocument, 0, tc.batch)
		for i := tc.batch - 1; i >= 0; i-- {
			col := baseCol + uint32(i*2)
			changes = append(changes, partialDocumentChange(0, col, 0, col+1, "中"))
		}
		want, err := applyDocumentChangesReference(content, changes)
		if err != nil {
			b.Fatal(err)
		}
		if got, err := applyDocumentChanges(content, changes); err != nil || got != want {
			b.Fatalf("%s parity mismatch: err=%v, match=%v", tc.name, err, got == want)
		}

		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(content)))
			b.ResetTimer()
			for range b.N {
				updated, err := applyDocumentChanges(content, changes)
				if err != nil {
					b.Fatal(err)
				}
				benchmarkDocumentContent = updated
			}
			if benchmarkDocumentContent != want {
				b.Fatalf("%s output diverged from reference", tc.name)
			}
		})
	}
}

func BenchmarkApplyDocumentChanges_ReverseDeleteStandaloneCR512(b *testing.B) {
	const (
		totalLines = 4096
		firstLine  = 1536
		editCount  = 512
	)
	content := buildStandaloneCRValueDocument(totalLines)
	changes := make([]lsproto.TextDocumentContentChangePartialOrWholeDocument, 0, editCount)
	for line := firstLine + editCount - 1; line >= firstLine; line-- {
		changes = append(changes, partialDocumentChange(uint32(line), 0, uint32(line+1), 0, ""))
	}
	want, err := applyDocumentChangesReference(content, changes)
	if err != nil {
		b.Fatal(err)
	}
	if got, err := applyDocumentChanges(content, changes); err != nil || got != want {
		b.Fatalf("ReverseDeleteStandaloneCR512 parity mismatch: err=%v, match=%v", err, got == want)
	}

	b.ReportAllocs()
	b.SetBytes(int64(len(content)))
	b.ResetTimer()
	for range b.N {
		updated, err := applyDocumentChanges(content, changes)
		if err != nil {
			b.Fatal(err)
		}
		benchmarkDocumentContent = updated
	}
	if benchmarkDocumentContent != want {
		b.Fatal("ReverseDeleteStandaloneCR512 output diverged from reference")
	}
}

func buildForwardNonASCIIFixture(payload string, sameLine bool) (string, []lsproto.TextDocumentContentChangePartialOrWholeDocument) {
	payloadUTF16Len := uint32(len(utf16.Encode([]rune(payload))))
	if sameLine {
		const prefix = `const oldName = "`
		content := prefix + payload + `";` + "\n"
		// After renaming oldName (7 chars) -> newName (7 chars), string literal
		// contents start at UTF-16 column len(prefix) == 17.
		strStart := uint32(len(prefix))
		return content, []lsproto.TextDocumentContentChangePartialOrWholeDocument{
			partialDocumentChange(0, 6, 0, 13, "newName"),
			partialDocumentChange(0, strStart, 0, strStart+payloadUTF16Len, "fresh value"),
		}
	}
	const line1Prefix = `const value = "`
	content := "const oldName = 0;\n" + line1Prefix + payload + `";` + "\n"
	strStart := uint32(len(line1Prefix))
	return content, []lsproto.TextDocumentContentChangePartialOrWholeDocument{
		partialDocumentChange(0, 6, 0, 13, "newName"),
		partialDocumentChange(1, strStart, 1, strStart+payloadUTF16Len, "fresh value"),
	}
}

func TestApplyDocumentChangesForwardLongNonASCIILine(t *testing.T) {
	t.Parallel()

	latinPayload := strings.Repeat("é", 65536)
	cyrillicPayload := strings.Repeat("Документ сохранён. Изменения доступны всем участникам. ", 1191)

	for _, tc := range []struct {
		name     string
		payload  string
		sameLine bool
	}{
		{name: "next_line_65536_latin_e_acute", payload: latinPayload, sameLine: false},
		{name: "next_line_65505_cyrillic_prose", payload: cyrillicPayload, sameLine: false},
		{name: "same_line_65536_latin_e_acute", payload: latinPayload, sameLine: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			content, changes := buildForwardNonASCIIFixture(tc.payload, tc.sameLine)
			got, err := applyDocumentChanges(content, changes)
			if err != nil {
				t.Fatalf("applyDocumentChanges() error = %v", err)
			}
			want, err := applyDocumentChangesReference(content, changes)
			if err != nil {
				t.Fatalf("applyDocumentChangesReference() error = %v", err)
			}
			if got != want {
				t.Fatalf("%s mismatch:\ngot:  %q\nwant: %q", tc.name, got, want)
			}
		})
	}
}

func TestPrefixSlicedLSPRangeToOffsetsEquivalence(t *testing.T) {
	t.Parallel()

	documents := []string{
		"",
		"a\r\nb",
		"a\r\nb\n",
		"a\rb\r\n",
		"\r\n\r\r\n",
		"a😀\r\n甲乙\rc\n",
		"a\xe0b\r\nc",
	}

	for _, content := range documents {
		lineStarts := computeLSPLineStarts(content)
		maxTestLines := uint32(len(lineStarts) + 2)
		const maxTestCols = uint32(7)

		for prevStart := 0; prevStart <= len(content); prevStart++ {
			if !hasCleanTrailingUTF8(content, prevStart) {
				continue
			}
			for sLine := range maxTestLines {
				for eLine := range maxTestLines {
					for sChar := range maxTestCols {
						for eChar := range maxTestCols {
							r := lsproto.Range{
								Start: lsproto.Position{Line: sLine, Character: sChar},
								End:   lsproto.Position{Line: eLine, Character: eChar},
							}

							fullStart, fullStartExact, fullEnd, fullEndExact := lspRangeToOffsets(content, lineStarts, r)
							fullOK := fullStart <= prevStart && fullStartExact && fullEnd <= prevStart && fullEndExact

							var gotStart, gotEnd int
							gotOK := false
							maxLine := max(r.Start.Line, r.End.Line)
							if uint64(maxLine) < uint64(len(lineStarts)) {
								maxLineIdx := int(maxLine)
								if lineStarts[maxLineIdx] <= prevStart {
									textLimit := prevStart
									if maxLineIdx+1 < len(lineStarts) && lineStarts[maxLineIdx+1] < textLimit {
										textLimit = lineStarts[maxLineIdx+1]
									}
									sOff, sEx, eOff, eEx := lspRangeToOffsets(
										content[:textLimit],
										lineStarts[:maxLineIdx+1],
										r,
									)
									if sEx && eEx {
										gotStart, gotEnd, gotOK = sOff, eOff, true
									}
								}
							}

							if gotOK != fullOK || (gotOK && (gotStart != fullStart || gotEnd != fullEnd)) {
								t.Fatalf(
									"prefix lookup mismatch on %q prevStart=%d range=%+v: got (%d,%d,%v), full (%d,%d,%v)",
									content, prevStart, r, gotStart, gotEnd, gotOK, fullStart, fullEnd, fullOK,
								)
							}
						}
					}
				}
			}
		}

		// Also exhaustively check two-edit batches around CRLF mid-split where
		// both origWasCRLF and nowIsCRLF are true (e.g. "a\r\nb\n" deleting "\nb").
		for _, firstEdit := range []lsproto.TextDocumentContentChangePartialOrWholeDocument{
			partialDocumentChange(0, 2, 1, 1, ""),
			partialDocumentChange(0, 2, 0, 2, "\nx"),
			partialDocumentChange(0, 2, 0, 3, "X"),
		} {
			for sLine := range uint32(3) {
				for eLine := range uint32(3) {
					for sChar := range uint32(5) {
						for eChar := range uint32(5) {
							batch := []lsproto.TextDocumentContentChangePartialOrWholeDocument{
								firstEdit,
								partialDocumentChange(sLine, sChar, eLine, eChar, "Y"),
							}
							want, wantErr := applyDocumentChangesReference(content, batch)
							got, gotErr := applyDocumentChanges(content, batch)
							if (gotErr != nil) != (wantErr != nil) || got != want {
								t.Fatalf(
									"two-edit CRLF boundary mismatch on %q batch=%+v: got (%q,%v), want (%q,%v)",
									content, batch, got, gotErr, want, wantErr,
								)
							}
						}
					}
				}
			}
		}
	}
}

func BenchmarkApplyDocumentChanges_ForwardLongNonASCIILine(b *testing.B) {
	latinPayload := strings.Repeat("é", 65536)
	cyrillicPayload := strings.Repeat("Документ сохранён. Изменения доступны всем участникам. ", 1191)

	for _, tc := range []struct {
		name     string
		payload  string
		sameLine bool
	}{
		{name: "NextLine_65536_LatinEAcute", payload: latinPayload, sameLine: false},
		{name: "NextLine_65505_CyrillicProse", payload: cyrillicPayload, sameLine: false},
		{name: "SameLine_65536_LatinEAcute", payload: latinPayload, sameLine: true},
	} {
		content, changes := buildForwardNonASCIIFixture(tc.payload, tc.sameLine)
		want, err := applyDocumentChangesReference(content, changes)
		if err != nil {
			b.Fatal(err)
		}
		if got, err := applyDocumentChanges(content, changes); err != nil || got != want {
			b.Fatalf("%s parity mismatch: err=%v, match=%v", tc.name, err, got == want)
		}

		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(content)))
			b.ResetTimer()
			for range b.N {
				updated, err := applyDocumentChanges(content, changes)
				if err != nil {
					b.Fatal(err)
				}
				benchmarkDocumentContent = updated
			}
			if benchmarkDocumentContent != want {
				b.Fatalf("%s output diverged from reference", tc.name)
			}
		})
	}
}

func BenchmarkApplyDocumentChanges_ReverseBatch300(b *testing.B) {
	content, totalLines := buildBenchmark150KBDocument()
	const editCount = 300
	step := totalLines / editCount
	changes := make([]lsproto.TextDocumentContentChangePartialOrWholeDocument, 0, editCount)
	for i := editCount - 1; i >= 0; i-- {
		line := uint32(i * step)
		changes = append(changes, partialDocumentChange(line, 7, line, 12, "let"))
	}
	want, err := applyDocumentChangesReference(content, changes)
	if err != nil {
		b.Fatal(err)
	}
	if got, err := applyDocumentChanges(content, changes); err != nil || got != want {
		b.Fatalf("ReverseBatch300 parity mismatch: err=%v, match=%v", err, got == want)
	}

	b.ReportAllocs()
	b.SetBytes(int64(len(content)))
	b.ResetTimer()
	for range b.N {
		updated, err := applyDocumentChanges(content, changes)
		if err != nil {
			b.Fatal(err)
		}
		benchmarkDocumentContent = updated
	}
	if benchmarkDocumentContent != want {
		b.Fatal("ReverseBatch300 output diverged from reference")
	}
}

func BenchmarkApplyDocumentChanges_ReverseBatchStandaloneCR512(b *testing.B) {
	const (
		totalLines = 4096
		editCount  = 512
		step       = totalLines / editCount
	)
	content := buildStandaloneCRDocument(totalLines)
	changes := make([]lsproto.TextDocumentContentChangePartialOrWholeDocument, 0, editCount)
	for i := editCount - 1; i >= 0; i-- {
		line := uint32(i * step)
		changes = append(changes, partialDocumentChange(line, 0, line, 0, "//"))
	}
	want, err := applyDocumentChangesReference(content, changes)
	if err != nil {
		b.Fatal(err)
	}
	if got, err := applyDocumentChanges(content, changes); err != nil || got != want {
		b.Fatalf("ReverseBatchStandaloneCR512 parity mismatch: err=%v, match=%v", err, got == want)
	}

	b.ReportAllocs()
	b.SetBytes(int64(len(content)))
	b.ResetTimer()
	for range b.N {
		updated, err := applyDocumentChanges(content, changes)
		if err != nil {
			b.Fatal(err)
		}
		benchmarkDocumentContent = updated
	}
	if benchmarkDocumentContent != want {
		b.Fatal("ReverseBatchStandaloneCR512 output diverged from reference")
	}
}

func BenchmarkApplyDocumentChanges_ForwardOverlappingBatch300(b *testing.B) {
	content, totalLines := buildBenchmark150KBDocument()
	const editCount = 300
	step := totalLines / editCount
	changes := make([]lsproto.TextDocumentContentChangePartialOrWholeDocument, 0, editCount)
	for i := range editCount {
		line := uint32(i * step)
		if i%3 == 1 && i > 0 {
			// Overlap / re-edit the line just modified by the preceding edit.
			prevLine := uint32((i - 1) * step)
			changes = append(changes, partialDocumentChange(prevLine, 7, prevLine, 10, "const /*updated*/"))
		} else {
			changes = append(changes, partialDocumentChange(line, 7, line, 12, "let"))
		}
	}
	want, err := applyDocumentChangesReference(content, changes)
	if err != nil {
		b.Fatal(err)
	}
	if got, err := applyDocumentChanges(content, changes); err != nil || got != want {
		b.Fatalf("ForwardOverlappingBatch300 parity mismatch: err=%v, match=%v", err, got == want)
	}

	b.ReportAllocs()
	b.SetBytes(int64(len(content)))
	b.ResetTimer()
	for range b.N {
		updated, err := applyDocumentChanges(content, changes)
		if err != nil {
			b.Fatal(err)
		}
		benchmarkDocumentContent = updated
	}
	if benchmarkDocumentContent != want {
		b.Fatal("ForwardOverlappingBatch300 output diverged from reference")
	}
}

// bom is the Unicode byte order mark, U+FEFF, spelled as an escape: a literal
// one in a source file is invisible.
const bom = "\uFEFF"

func TestRuleFixToTextEditUsesEditorBOM(t *testing.T) {
	for _, test := range []struct {
		name, text, replacement, want string
		start, end                    int
	}{
		{name: "remove BOM", text: bom + "export {};\n", start: -1, end: 0, want: "export {};\n"},
		{name: "unmarked prefix", text: "export {};\n", start: -1, end: 0, replacement: "#!/usr/bin/env node\n", want: "#!/usr/bin/env node\nexport {};\n"},
		{name: "preserve BOM", text: bom + "var value = 1;\n", start: 0, end: 3, replacement: "let", want: bom + "let value = 1;\n"},
		{name: "UTF-16 after BOM", text: bom + "'😀'; var value = 1;\n", start: len("'😀'; "), end: len("'😀'; var"), replacement: "let", want: bom + "'😀'; let value = 1;\n"},
		{name: "later line", text: bom + "// 😀\r\nvar value = 1;\n", start: len("// 😀\r\n"), end: len("// 😀\r\nvar"), replacement: "let", want: bom + "// 😀\r\nlet value = 1;\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			source := textOnlySourceFile{text: strings.TrimPrefix(test.text, bom)}
			edit := ruleFixToTextEdit(source, rule.RuleFix{
				Range: core.NewTextRange(test.start, test.end), Text: test.replacement,
			}, strings.HasPrefix(test.text, bom))
			updated, err := applyDocumentChanges(test.text, []lsproto.TextDocumentContentChangePartialOrWholeDocument{{
				Partial: &lsproto.TextDocumentContentChangePartial{Range: edit.Range, Text: edit.NewText},
			}})
			if err != nil || updated != test.want {
				t.Fatalf("applied edit = %q, %v; want %q", updated, err, test.want)
			}
		})
	}
}

// programOver writes a file with exactly the given bytes and returns a Program
// over it, plus the normalized path.
func programOver(t *testing.T, content string) (string, string, *compiler.Program, vfs.FS) {
	t.Helper()

	dir := t.TempDir()
	file := tspath.NormalizePath(filepath.Join(dir, "subject.ts"))
	if err := os.WriteFile(file, []byte(content), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}

	fs := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	host := utils.CreateCompilerHost(dir, fs)
	program, err := utils.CreateProgramFromOptionsLenient(true, &core.CompilerOptions{
		Target: core.ScriptTargetESNext,
		Module: core.ModuleKindESNext,
	}, []string{file}, host)
	if err != nil {
		t.Fatalf("CreateProgramFromOptionsLenient: %v", err)
	}
	return dir, file, program, fs
}

// lintOffTheEditorPath runs the configured rules the way everything that is not
// the language server does, with no filtering in between.
func lintOffTheEditorPath(program *compiler.Program, file string, resolver *config.FileConfigResolver) []rule.RuleDiagnostic {
	var reported []rule.RuleDiagnostic
	linter.LintSingleFile(linter.LintSingleFileOptions{
		Program: lintprogram.NewFromCompiler(program),
		File:    file,
		GetRulesForFile: func(f *ast.SourceFile) []rule.ConfiguredRule {
			rules, _ := resolver.EnabledRulesForFile(f.FileName().AsString())
			return rules
		},
		Consumer: rule.DiagnosticConsumer{
			Demand: rule.EditDemandAll,
			Report: func(d rule.RuleDiagnostic) { reported = append(reported, d) },
		},
	})
	return reported
}

// The language server does not run unicode-bom, in either direction: a marked
// file under `never` and an unmarked one under `always` both come back silent.
// An editor's document holds decoded text, so the mark it would report on is
// not in the document, cannot be reached by a text edit, and — for an unsaved
// buffer — is only answerable from a file on disk the buffer may already
// disagree with.
//
// Each case is run off the editor path too, where it does report: the silence
// is the language server's doing, and not a rule that never had anything to say.
func TestUnicodeBomIsNotServedToEditors(t *testing.T) {

	for _, test := range []struct {
		name    string
		content string
		option  any
		// The fix the rule reports off the editor path. Removal is ESLint's
		// [-1, 0], one position ahead of the text, because the mark is not in
		// the text; `rslint --fix` rewrites the file and can act on it.
		fixPos, fixEnd int
		fixText        string
	}{
		{
			name:    "never on a marked file",
			content: bom + "let a = 1;\n",
			option:  "error",
			fixPos:  -1, fixEnd: 0, fixText: "",
		},
		{
			name:    "always on an unmarked file",
			content: "let a = 1;\n",
			option:  []any{"error", "always"},
			fixPos:  0, fixEnd: 0, fixText: bom,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir, file, program, fs := programOver(t, test.content)
			sourceFile := sourceFileForPath(program, file, fs)
			if sourceFile == nil {
				t.Fatal("fixture is not in the program")
			}

			cfg := config.RslintConfig{{Rules: config.Rules{"unicode-bom": test.option}}}
			resolver := config.NewFileConfigResolver(cfg, dir, rules.All())

			target := lspConfigTarget(file, dir, fs)
			generation := newLintGeneration(
				program, sourceFile, target, dir, true,
				resolver.ResolveTarget(target.Identity()).EnabledRules,
				nil, nil,
			)
			result, err := runLSPGenerationForTest(
				context.Background(), generation, nil,
				linter.ArtifactDemand{Native: rule.EditDemandAll},
			)
			if err != nil {
				t.Fatal(err)
			}
			served := result.Observation.Native.Diagnostics

			if len(served) != 0 {
				t.Errorf("the editor should be served nothing, got %+v", served)
			}

			direct := lintOffTheEditorPath(program, file, resolver)
			if len(direct) != 1 || direct[0].RuleName != "unicode-bom" {
				t.Fatalf("expected one unicode-bom diagnostic off the editor path, got %+v", direct)
			}
			fixes := direct[0].Fixes()
			if len(fixes) != 1 {
				t.Fatalf("expected one fix off the editor path, got %+v", fixes)
			}
			if fixes[0].Range.Pos() != test.fixPos || fixes[0].Range.End() != test.fixEnd || fixes[0].Text != test.fixText {
				t.Errorf("expected a fix over [%d, %d] with %q, got %+v",
					test.fixPos, test.fixEnd, test.fixText, fixes[0])
			}
		})
	}
}

// Only unicode-bom is held back: another rule configured for the same file in
// the same pass reports and keeps its fix.
func TestOtherRulesStillRunInTheEditor(t *testing.T) {

	// `export` makes this a module and the function gives the `var` a local
	// scope: no-var declines to fix a global in script mode, and the point here
	// is a second rule that really does carry a fix.
	dir, file, program, fs := programOver(t, bom+"export function f() {\n  var a = 1;\n  return a;\n}\n")
	sourceFile := sourceFileForPath(program, file, fs)
	if sourceFile == nil {
		t.Fatal("fixture is not in the program")
	}

	cfg := config.RslintConfig{{
		Rules: config.Rules{
			"unicode-bom": "error",
			"no-var":      "error",
		},
	}}
	resolver := config.NewFileConfigResolver(cfg, dir, rules.All())

	target := lspConfigTarget(file, dir, fs)
	generation := newLintGeneration(
		program, sourceFile, target, dir, true,
		resolver.ResolveTarget(target.Identity()).EnabledRules,
		nil, nil,
	)
	result, err := runLSPGenerationForTest(
		context.Background(), generation, nil,
		linter.ArtifactDemand{Native: rule.EditDemandAll},
	)
	if err != nil {
		t.Fatal(err)
	}
	served := result.Observation.Native.Diagnostics

	byRule := make(map[string][]rule.RuleFix, len(served))
	for _, d := range served {
		byRule[d.RuleName] = d.Fixes()
	}
	if fixes, found := byRule["unicode-bom"]; found {
		t.Errorf("unicode-bom should not have run, got %+v", fixes)
	}
	fixes, found := byRule["no-var"]
	if !found {
		t.Fatalf("expected a no-var diagnostic, got %v", byRule)
	}
	if len(fixes) == 0 {
		t.Error("no-var must keep its fix")
	}
}
