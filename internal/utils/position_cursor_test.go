package utils

import (
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
)

func TestLineColumnCursorMatchesScanner(t *testing.T) {
	t.Parallel()

	makeFile := func(name, text string) *ast.SourceFile {
		return parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: tspath.RootedFilePath(name),
			PathKey:  tspath.PathKey(name),
		}, text, core.ScriptKindTS)
	}

	files := []*ast.SourceFile{
		makeFile("/empty.ts", ""),
		makeFile("/crlf_unicode.ts", "\uFEFFconst a = '😀你好';\r\nconst b = '🚀';\rconst c = 1;\u2028const d = '🎉';\u2029const e = 2;"),
		makeFile("/minified.ts", strings.Repeat("const v = '😀α';", 40)),
	}

	var cursor LineColumnCursor
	check := func(label string, sf *ast.SourceFile, pos int) {
		t.Helper()
		gotLine, gotCol := cursor.LineAndUTF16Column(sf, pos)
		wantLine, wantCol := scanner.GetECMALineAndUTF16CharacterOfPosition(sf, pos)
		if gotLine != wantLine || gotCol != int(wantCol) {
			t.Fatalf("%s pos=%d: got (%d,%d), want (%d,%d)", label, pos, gotLine, gotCol, wantLine, wantCol)
		}
	}

	for _, sf := range files {
		text := sf.Text()
		// Forward monotonic scan across every byte offset (including mid-UTF-8 bytes).
		for pos := 0; pos <= len(text); pos++ {
			check(sf.FileName().AsString()+"/fwd", sf, pos)
		}
		// Repeated lookup at same offset.
		check(sf.FileName().AsString()+"/same", sf, len(text))
		// Reverse scan (exercises both close and far same-line rewinds and backward line jumps).
		for pos := len(text); pos >= 0; pos-- {
			check(sf.FileName().AsString()+"/rev", sf, pos)
		}
	}

	// Non-monotonic jumps across lines and file switches.
	unicodeFile := files[1]
	minFile := files[2]
	minLen := len(minFile.Text())
	check("jump/min-end", minFile, minLen-1)
	check("jump/min-near-end", minFile, minLen-8) // close rewind: lineBytePos - pos <= pos - lineStart
	check("jump/min-near-start", minFile, 5)      // far rewind: lineBytePos - pos > pos - lineStart
	check("jump/unicode-mid", unicodeFile, len(unicodeFile.Text())/2)
	check("jump/empty", files[0], 0)
	check("jump/unicode-0", unicodeFile, 0)

	// Nil Bind resets state without panicking and subsequent Bind works cleanly.
	cursor.Bind(nil)
	check("after-nil", unicodeFile, len(unicodeFile.Text()))
}
