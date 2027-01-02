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
	"github.com/web-infra-dev/rslint/internal/linter/engine"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rules"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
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
			name:    "partial edits restart after a whole-document replacement",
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
			name:    "inserted CR joins the next LF before a later line lookup",
			content: "\n\nabcde",
			changes: []documentChange{
				partialDocumentChange(1, 3, 3, 6, "Q"),
				partialDocumentChange(1, 0, 1, 0, "abc\r"),
				partialDocumentChange(2, 0, 2, 1, "Z"),
			},
			want: "\nabc\r\nZ",
		},
		{
			name:    "adjacent deletion exposes a newly inserted LF after CR",
			content: "a\rbcZ",
			changes: []documentChange{
				partialDocumentChange(1, 1, 1, 2, "\n"),
				partialDocumentChange(1, 0, 1, 1, ""),
				partialDocumentChange(0, 0, 1, 0, "X"),
			},
			want: "XZ",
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
		{
			name:    "forward edits use updated UTF-16 columns across adjacent replacements",
			content: "a甲b\r\ncd",
			changes: []documentChange{
				partialDocumentChange(0, 0, 0, 1, "😀"),
				partialDocumentChange(0, 2, 0, 3, "ef"),
				partialDocumentChange(0, 4, 0, 5, "!"),
				partialDocumentChange(1, 1, 1, 2, "X"),
			},
			want: "😀ef!\r\ncX",
		},
		{
			name:    "forward range at the line end cannot consume the next line",
			content: "a\nbcd",
			changes: []documentChange{
				partialDocumentChange(0, 2, 0, 3, "x"),
				partialDocumentChange(1, 1, 1, 2, "Y"),
			},
			want: "a\nxYcd",
		},
		{
			name:    "joining UTF-8 fragments changes the next forward column",
			content: "\xc2a\x80b",
			changes: []documentChange{
				partialDocumentChange(0, 1, 0, 2, ""),
				partialDocumentChange(0, 1, 0, 2, "!"),
			},
			want: "\xc2\x80!",
		},
		{
			name:    "equal byte length replacement changes the number of line breaks",
			content: "a\r\nb",
			changes: []documentChange{
				partialDocumentChange(0, 0, 0, 0, "x"),
				partialDocumentChange(0, 2, 1, 0, "\n\n"),
				partialDocumentChange(2, 0, 2, 1, "y"),
			},
			want: "xa\n\ny",
		},
		{
			name:    "forward overlap resumes inside the replacement after a width change",
			content: "abcdefg",
			changes: []documentChange{
				partialDocumentChange(0, 0, 0, 2, "bc"),
				partialDocumentChange(0, 5, 0, 7, "efgh"),
				partialDocumentChange(0, 7, 0, 8, "!"),
			},
			want: "bccdeef!h",
		},
		{
			name:    "a reversed range before a reset depends on the preceding insertion",
			content: "",
			changes: []documentChange{
				partialDocumentChange(0, 0, 0, 0, "ab"),
				partialDocumentChange(0, 2, 0, 1, ""),
				partialDocumentChange(0, 0, 0, 1, "c"),
				wholeDocumentChange("new"),
			},
			wantErr: true,
		},
		{
			name:    "a reused column observes the new line end after a split",
			content: "a😀bcdef",
			changes: []documentChange{
				partialDocumentChange(0, 3, 0, 4, "b\nc"),
				partialDocumentChange(0, 8, 0, 8, "!"),
			},
			want: "a😀b\n!ccdef",
		},
		{
			name:    "a deletion after CR can expose LF and merge two line breaks",
			content: "a\rb\nc",
			changes: []documentChange{
				partialDocumentChange(0, 0, 0, 1, "A"),
				partialDocumentChange(1, 0, 1, 1, ""),
				partialDocumentChange(1, 0, 1, 1, "C"),
			},
			want: "A\r\nC",
		},
		{
			name:    "repeated insertions at one position keep notification order",
			content: "a😀b",
			changes: []documentChange{
				partialDocumentChange(0, 3, 0, 3, "x"),
				partialDocumentChange(0, 3, 0, 3, "y"),
				partialDocumentChange(0, 3, 0, 3, "z"),
			},
			want: "a😀zyxb",
		},
		{
			name:    "line-end aliases diverge after forming CRLF at the snapshot boundary",
			content: "\r",
			changes: []documentChange{
				partialDocumentChange(1, 0, 1, 0, "X"),
				partialDocumentChange(0, 1, 1, 0, "\n\r"),
				partialDocumentChange(0, 1, 0, 1, "\n\r"),
				partialDocumentChange(1, 0, 0, 1, "Z"),
			},
			want:    "\r",
			wantErr: true,
		},
		{
			name:    "mixed line endings grow the line index without overwriting later starts",
			content: "a\nb\nc\n",
			changes: []documentChange{
				partialDocumentChange(1, 0, 1, 0, "x\ry\nz\rw\n"),
				partialDocumentChange(6, 0, 6, 1, "C"),
			},
			want: "a\nx\ry\nz\rw\nb\nC\n",
		},
		{
			name:    "new reverse run after a sequential edit updates the next range",
			content: "a\nb\nc\nd\n",
			changes: []documentChange{
				partialDocumentChange(0, 0, 0, 1, "A"),
				partialDocumentChange(3, 0, 3, 1, "DD"),
				partialDocumentChange(2, 0, 2, 1, "C\r\nX"),
				partialDocumentChange(1, 0, 1, 1, "BB"),
				partialDocumentChange(4, 2, 4, 2, "!"),
			},
			want: "A\nBB\nC\r\nX\nDD!\n",
		},
		{
			name:    "intermediate growth exceeds net growth in the mutable buffer",
			content: "A\none\ntwo\nthree\nend",
			changes: []documentChange{
				partialDocumentChange(0, 0, 0, 1, "a"),
				partialDocumentChange(3, 0, 3, 5, "x"),
				partialDocumentChange(2, 0, 2, 3, "2\nT"),
				partialDocumentChange(1, 0, 1, 3, "ONE-LONG"),
				partialDocumentChange(5, 0, 5, 3, "done"),
			},
			want: "a\nONE-LONG\n2\nT\nx\ndone",
		},
		{
			name:    "adjacent insertion and deletion do not move the surviving suffix",
			content: "a\nabcde!\n",
			changes: []documentChange{
				partialDocumentChange(0, 0, 0, 1, "A"),
				partialDocumentChange(1, 0, 1, 5, ""),
				partialDocumentChange(1, 0, 1, 0, "12345"),
				partialDocumentChange(1, 5, 1, 6, "?"),
			},
			want: "A\n12345?\n",
		},
		{
			name:    "a right-moving gap followed by a left-moving gap",
			content: "a\n12345678!\n",
			changes: []documentChange{
				partialDocumentChange(0, 0, 0, 1, "A"),
				partialDocumentChange(1, 4, 1, 8, ""),
				partialDocumentChange(1, 0, 1, 1, "XX"),
				partialDocumentChange(1, 5, 1, 6, "?"),
			},
			want: "A\nXX234?\n",
		},
		{
			name:    "inverted positions on opposite sides of one line boundary",
			content: "a\nb",
			changes: []documentChange{
				partialDocumentChange(1, 0, 0, 2, "x"),
				partialDocumentChange(0, 0, 0, 1, "A"),
			},
			want: "A\nxb",
		},
		{
			name:    "empty working document accepts subsequent edits",
			content: "old",
			changes: []documentChange{
				partialDocumentChange(0, 0, 0, 3, ""),
				partialDocumentChange(1, 0, 1, 0, "value"),
				partialDocumentChange(0, 5, 0, 5, "!"),
			},
			want: "value!",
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
			// Reverse-sorted non-overlapping partial edits.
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

			// The final group normally skips index maintenance. Exercise it
			// directly, including adjacent edits that may split a CRLF.
			spans := make([]byteSpan, len(changes))
			n := new(lineCursor).planReverseEdits(initial, lineStarts, changes, spans)
			checkBatchLineStarts(t, initial, lineStarts, changes[:n], spans[:n], false)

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
			// multi-newline insertions.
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
					maxTok = 45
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

			start := lspUTF16PositionToOffsetReference(string(buf), lineStarts, sPos)
			end := lspUTF16PositionToOffsetReference(string(buf), lineStarts, ePos)
			if start > end {
				continue
			}

			maxTok := 8
			if rng.IntN(12) == 0 {
				maxTok = 40
			}
			rep := randomLSPFragment(rng, true, maxTok)
			buf = slices.Replace(buf, start, end, []byte(rep)...)
			change := partialDocumentChange(sPos.Line, sPos.Character, ePos.Line, ePos.Character, rep)
			lineStarts = updateLSPLineStarts(string(buf), lineStarts, []documentChange{change}, []byteSpan{{start: start, end: end}})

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

func TestUpdateLSPLineStartsBatch(t *testing.T) {
	t.Parallel()
	content := "ab\ncd\nef\ngh\n"
	for _, tc := range []struct {
		changes           []documentChange
		reuseWithTwoSpare bool
	}{
		{changes: []documentChange{
			partialDocumentChange(2, 0, 3, 0, ""),
			partialDocumentChange(1, 1, 1, 2, "Y\r\nZ"),
			partialDocumentChange(0, 1, 0, 1, "\rX\n"),
		}},
		{changes: []documentChange{
			// Two distant insertions only need space for the two new starts.
			partialDocumentChange(3, 0, 3, 0, "new\n"),
			partialDocumentChange(0, 0, 0, 0, "first\n"),
		}, reuseWithTwoSpare: true},
		{changes: []documentChange{
			// The final gap covers exactly half the remaining table.
			partialDocumentChange(2, 0, 2, 0, "new\n"),
			partialDocumentChange(0, 0, 0, 0, "first\n"),
		}, reuseWithTwoSpare: true},
		{changes: []documentChange{
			// Swapping the first two lines cancels the pending start before the final edit.
			partialDocumentChange(3, 0, 3, 2, "GH"),
			partialDocumentChange(1, 0, 2, 0, ""),
			partialDocumentChange(0, 0, 0, 0, "cd\n"),
		}, reuseWithTwoSpare: true},
	} {
		changes := tc.changes
		spans := make([]byteSpan, len(changes))
		lines := computeLSPLineStartsReference(content)
		if n := new(lineCursor).planReverseEdits(content, lines, changes, spans); n != len(changes) {
			t.Fatalf("planned %d edits, want %d", n, len(changes))
		}
		checkBatchLineStarts(t, content, lines, changes, spans, tc.reuseWithTwoSpare)
	}
}

func checkBatchLineStarts(t *testing.T, content string, lines []int, changes []documentChange, spans []byteSpan, reuseWithTwoSpare bool) {
	t.Helper()
	updated, err := applyDocumentChangesReference(content, changes)
	if err != nil {
		t.Fatal(err)
	}
	want := computeLSPLineStartsReference(updated)
	for _, spare := range []int{0, 2, len(want)} {
		input := make([]int, len(lines), len(lines)+spare)
		copy(input, lines)
		got := updateLSPLineStarts(updated, input, changes, spans)
		if !slices.Equal(got, want) {
			t.Fatalf("text %q, spare %d: got line starts %v, want %v", updated, spare, got, want)
		}
		if reuseWithTwoSpare && spare == 2 && &got[0] != &input[0] {
			t.Fatalf("grew the table to copy an unchanged gap in %q", updated)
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
		change := partialDocumentChange(startLine, startCharacter, endLine, endCharacter, replacement)
		// Exercise both single-edit decoding and an adjacent batch whose
		// trailing edit can observe an updated line map.
		for _, changes := range [][]documentChange{
			{change},
			{
				partialDocumentChange(endLine, endCharacter, endLine, endCharacter, replacement),
				change,
				partialDocumentChange(startLine, startCharacter, startLine, startCharacter, "x"),
				partialDocumentChange(endLine, endCharacter, endLine, endCharacter, "!"),
			},
		} {
			want, wantErr := applyDocumentChangesReference(content, changes)
			updated, err := applyDocumentChanges(content, changes)
			if (err != nil) != (wantErr != nil) || err != nil && err.Error() != wantErr.Error() {
				t.Fatalf("error mismatch: got %v, want %v", err, wantErr)
			}
			if updated != want {
				t.Fatalf("updated = %q, want %q", updated, want)
			}
			if utf8.ValidString(content) && utf8.ValidString(replacement) && !utf8.ValidString(updated) {
				t.Fatalf("valid inputs produced invalid UTF-8: %q", updated)
			}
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

func TestInitialDocumentCapacityOverlappingReplacements(t *testing.T) {
	t.Parallel()
	const content = "甲乙"
	replace := []documentChange{
		partialDocumentChange(0, 0, 0, 2, ""),
		partialDocumentChange(0, 0, 0, 0, content),
	}
	once := initialDocumentCapacity(len(content), nil, replace)
	repeated := initialDocumentCapacity(len(content), nil, slices.Repeat(replace, 128))
	if repeated != once {
		t.Fatalf("replacing the same range repeatedly increased the reservation from %d to %d", once, repeated)
	}
}

func TestInitialDocumentCapacityShiftedReplacements(t *testing.T) {
	t.Parallel()
	const width, rounds = 64, 128
	text := strings.Repeat("甲", width)
	var combined, split []documentChange
	for line := range uint32(rounds) {
		combined = append(combined, partialDocumentChange(line, 0, line, width, "\n"+text))
		split = append(split,
			partialDocumentChange(line, 0, line, 0, "\n"),
			partialDocumentChange(line+1, 0, line+1, width, text),
		)
	}
	// Each round adds one newline. Allow room for one full replacement
	// beyond the final size, regardless of how the edits are grouped.
	for _, changes := range [][]documentChange{combined, split} {
		if n := initialDocumentCapacity(len(text), nil, changes); n > len(text)+rounds+len(text) {
			t.Fatalf("%d edits reserved %d bytes for a %d-byte result", len(changes), n, len(text)+rounds)
		}
	}
}

func TestInitialDocumentCapacityForwardRenames(t *testing.T) {
	t.Parallel()
	const rows = 1024
	size := len("变量名\n") * rows
	var changes []documentChange
	for line := range uint32(rows) {
		changes = append(changes, partialDocumentChange(line, 0, line, 3, "新变量"))
	}
	if n := initialDocumentCapacity(size, nil, changes); n > size+len("新变量") {
		t.Fatalf("equal-width renames reserved %d bytes for a %d-byte result", n, size)
	}
}

func TestInitialDocumentCapacityWholeLines(t *testing.T) {
	t.Parallel()
	content := "甲\nnext\n"
	lines := computeLSPLineStartsReference(content)
	changes := []documentChange{partialDocumentChange(0, 0, 1, 0, "甲!\n")}
	if n := initialDocumentCapacity(len(content), lines, changes); n != len(content)+1 {
		t.Fatalf("replacing one line with one extra byte reserved %d bytes, want %d", n, len(content)+1)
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

func TestApplyDocumentChangesDisjointReverseEdits(t *testing.T) {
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

			// A later forward edit must see the assembled batch.
			withTrailingForward := append(
				slices.Clone(changes),
				partialDocumentChange(uint32(editCount-1), 0, uint32(editCount-1), 4, "tail"),
			)
			gotMixed, errMixed := applyDocumentChanges(content, withTrailingForward)
			wantMixed, wantErrMixed := applyDocumentChangesReference(content, withTrailingForward)
			if errMixed != nil || wantErrMixed != nil || gotMixed != wantMixed {
				t.Fatalf("reverse prefix + forward edit mismatch: err=%v, match=%v", errMixed, gotMixed == wantMixed)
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
		{name: "192KiB_Reverse256", runeCount: 65536, batch: 256},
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

func TestWriteForwardKeepsIndependentPrefix(t *testing.T) {
	t.Parallel()
	content := "abcde"
	changes := []documentChange{
		partialDocumentChange(0, 0, 0, 1, "😀"),
		partialDocumentChange(0, 2, 0, 3, "B"),
		partialDocumentChange(0, 3, 0, 4, "C"),
		partialDocumentChange(0, 4, 0, 5, "xyz"),
		partialDocumentChange(0, 5, 0, 6, "!"),
	}
	doc := documentBuffer{source: content}
	if n := doc.writeForward(changes); n != 3 || doc.text() != "😀BCde" {
		t.Fatalf("wrote %d edits, got %q", n, doc.text())
	}
	if got, err := applyDocumentChanges(content, changes); err != nil || got != "😀BCx!ze" {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestPlanReverseEditsKeepsIndependentPrefix(t *testing.T) {
	t.Parallel()
	content := "a\nb\nc\nd\n"
	edits := []documentChange{
		partialDocumentChange(3, 0, 3, 99, ""),
		partialDocumentChange(2, 0, 3, 0, ""),
		partialDocumentChange(1, 0, 2, 0, ""),
		partialDocumentChange(0, 0, 0, 99, ""),
	}
	spans := make([]byteSpan, len(edits))
	if n := new(lineCursor).planReverseEdits(content, computeLSPLineStarts(content), edits, spans); n != 3 {
		t.Fatalf("planned %d edits, want the first 3", n)
	}
}

func TestPlanReverseEdits(t *testing.T) {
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
		// Resolve the expected offsets with the sequential reference. A
		// zero-width, empty first edit leaves every byte boundary intact.
		type endpoint struct {
			position lsproto.Position
			offset   int
			exact    bool
		}
		var points []endpoint
		for line := range uint32(len(lineStarts) + 2) {
			for column := range uint32(7) {
				pos := lsproto.Position{Line: line, Character: column}
				offset := lspUTF16PositionToOffsetReference(content, lineStarts, pos)
				exact := int(line) < len(lineStarts) && len(utf16.Encode([]rune(content[lineStarts[line]:offset]))) == int(column)
				points = append(points, endpoint{pos, offset, exact})
			}
		}
		for boundary := 0; boundary <= len(content); boundary++ {
			pos, ok := byteOffsetToExactLSPPosition(content, lineStarts, boundary)
			_, lastWidth := utf8.DecodeLastRuneInString(content[:boundary])
			if !ok || !utf8.ValidString(content[boundary-lastWidth:boundary]) {
				continue
			}
			first := partialDocumentChange(pos.Line, pos.Character, pos.Line, pos.Character, "")
			for _, start := range points {
				for _, end := range points {
					second := partialDocumentChange(start.position.Line, start.position.Character, end.position.Line, end.position.Character, "Y")
					edits := []documentChange{first, second}
					spans := make([]byteSpan, 2)
					got := reverseRunLength(edits) == 2 && new(lineCursor).planReverseEdits(content, lineStarts, edits, spans) == 2
					want := start.offset <= end.offset && (end.offset < boundary || end.offset == boundary && end.exact && (start.exact || start.offset < boundary))
					want = want && lsproto.ComparePositions(end.position, pos) <= 0
					if got != want || (got && (spans[0] != (byteSpan{start: boundary, end: boundary}) || spans[1].start != start.offset || spans[1].end != end.offset)) {
						t.Fatalf("planning %q at %d with %v: got %v %v, want %v [%d,%d)", content, boundary, second.Partial.Range, got, spans, want, start.offset, end.offset)
					}
				}
			}
		}

		// Exercise splitting, forming and preserving CRLF across a splice.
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

func BenchmarkApplyDocumentChanges_MultilinePaste(b *testing.B) {
	const rows = 32768
	for _, tc := range []struct{ name, pair string }{
		{"LF", "  42,\n  42,\n"},
		{"CRLF", "  42,\r\n  42,\r\n"},
		{"Mixed", "  42,\r  42,\n"},
	} {
		b.Run(tc.name, func(b *testing.B) {
			content := "const values = [\n];\n"
			changes := []documentChange{
				partialDocumentChange(1, 0, 1, 0, strings.Repeat(tc.pair, rows/2)),
				partialDocumentChange(rows+1, 0, rows+1, 0, "  123,\n"),
			}
			benchmarkDocumentEdits(b, content, changes)
		})
	}
	b.Run("RepeatedBlocks", func(b *testing.B) {
		content := strings.Repeat("a;\n", rows)
		var changes []documentChange
		for i := range uint32(64) {
			line := 5 + i*3
			changes = append(changes, partialDocumentChange(line, 0, line, 0, "b;\nb;\n"))
		}
		benchmarkDocumentEdits(b, content, changes)
	})
}

func BenchmarkApplyDocumentChanges_ForwardRename(b *testing.B) {
	const rows = 1024
	content := strings.Repeat("sink.push(value);\n", rows)
	for _, name := range []string{"send", "append"} {
		b.Run(name, func(b *testing.B) {
			var changes []documentChange
			for line := range uint32(rows) {
				changes = append(changes, partialDocumentChange(line, 5, line, 9, name))
			}
			benchmarkDocumentEdits(b, content, changes)
		})
	}
	b.Run("LateOverlap", func(b *testing.B) {
		content := strings.Repeat(strings.Repeat("a", 255)+"\n", 4096)
		benchmarkDocumentEdits(b, content, []documentChange{
			partialDocumentChange(4095, 0, 4095, 2, "bc"),
			partialDocumentChange(4095, 5, 4095, 7, "efgh"),
			partialDocumentChange(4095, 7, 4095, 8, "!"),
		})
	})
}

func BenchmarkApplyDocumentChanges_ForwardRenameLongLine(b *testing.B) {
	const count = 1024
	call := `sink.push("` + strings.Repeat("甲", 64) + `");`
	width := uint32(core.UTF16Len(call))
	var changes []documentChange
	for i := range uint32(count) {
		start := i*width + 5
		changes = append(changes, partialDocumentChange(0, start, 0, start+4, "send"))
	}
	content := strings.Repeat(call, count)
	b.Run("Disjoint", func(b *testing.B) { benchmarkDocumentEdits(b, content, changes) })
	b.Run("AfterReverseEdit", func(b *testing.B) {
		edits := append([]documentChange{partialDocumentChange(1, 0, 1, 1, "Z")}, changes...)
		benchmarkDocumentEdits(b, content+"\nz", edits)
	})
	b.Run("LateOverlap", func(b *testing.B) {
		at := (count-1)*width + 6
		benchmarkDocumentEdits(b, content, append(changes, partialDocumentChange(0, at, 0, at+1, "!")))
	})
}

func BenchmarkApplyDocumentChanges_MixedReverseRuns(b *testing.B) {
	content := "// Draft\n" + strings.Repeat("doWork();\n", 32768)
	changes := []documentChange{partialDocumentChange(0, 3, 0, 8, "Final")}
	for line := uint32(512); line > 0; line -= 2 {
		changes = append(changes, partialDocumentChange(line, 0, line, 0, "  "))
	}
	benchmarkDocumentEdits(b, content, changes)
}

func BenchmarkApplyDocumentChanges_AfterBoundaryChange(b *testing.B) {
	content := strings.Repeat("doWork();\r", 32768)
	changes := []documentChange{
		partialDocumentChange(301, 0, 301, 1, "\n"),
		partialDocumentChange(300, 0, 301, 0, ""),
	}
	for line := uint32(256); line > 0; line-- {
		changes = append(changes, partialDocumentChange(line, 0, line, 0, "  "))
	}
	benchmarkDocumentEdits(b, content, changes)
}

func BenchmarkApplyDocumentChanges_MixedShifts(b *testing.B) {
	content := strings.Repeat("a", 128<<10)
	var changes []documentChange
	for range 128 {
		changes = append(changes,
			partialDocumentChange(0, 8, 0, 8, "x"),
			partialDocumentChange(0, 4, 0, 6, ""),
			partialDocumentChange(0, 2, 0, 2, "y"),
		)
	}
	benchmarkDocumentEdits(b, content, changes)
}

func BenchmarkApplyDocumentChanges_SwapFirstLines(b *testing.B) {
	const rows = 65536
	content := strings.Repeat("a\nb\n", rows/2)
	var swaps, distant []documentChange
	for range 64 {
		for _, line := range []string{"b\n", "a\n"} {
			remove := partialDocumentChange(1, 0, 2, 0, "")
			insert := partialDocumentChange(0, 0, 0, 0, line)
			swaps = append(swaps, remove, insert)
			distant = append(distant, partialDocumentChange(rows-1, 0, rows-1, 1, line[:1]), remove, insert)
		}
	}
	b.Run("Swap", func(b *testing.B) { benchmarkDocumentEdits(b, content, swaps) })
	b.Run("WithDistantEdit", func(b *testing.B) { benchmarkDocumentEdits(b, content, distant) })
}

func BenchmarkApplyDocumentChanges_SparsePairs(b *testing.B) {
	const rows = 4096
	content := strings.Repeat("export const value = compute(123456, 'alpha');\r\n", rows)
	for _, other := range []uint32{1805, rows - 5} {
		b.Run(fmt.Sprintf("Gap%d", other-5), func(b *testing.B) {
			var changes []documentChange
			for i := range uint32(32) {
				col := 13 + i
				changes = append(changes,
					partialDocumentChange(other, col, other, col, "_"),
					partialDocumentChange(5, col, 5, col, "_"),
				)
			}
			benchmarkDocumentEdits(b, content, changes)
		})
	}
}

func benchmarkDocumentEdits(b *testing.B, content string, changes []documentChange) {
	b.Helper()
	want, err := applyDocumentChangesReference(content, changes)
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		benchmarkDocumentContent, err = applyDocumentChanges(content, changes)
		if err != nil {
			b.Fatal(err)
		}
	}
	if benchmarkDocumentContent != want {
		b.Fatal("result differs from sequential reference")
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
	host := hostfs.CreateCompilerHost(dir, fs)
	program, err := hostfs.CreateProgramFromOptionsLenient(true, &core.CompilerOptions{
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
	engine.LintSingleFile(engine.LintSingleFileOptions{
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
