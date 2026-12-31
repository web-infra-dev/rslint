package utils

import (
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/rule"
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

	// Nil SourceFile queries (both untyped nil and typed (*ast.SourceFile)(nil))
	// return zero coordinates without panicking.
	if l := cursor.Line(nil, 5); l != 0 {
		t.Fatalf("Line(nil, 5) = %d, want 0", l)
	}
	if l, col := cursor.LineAndUTF16Column(nil, 5); l != 0 || col != 0 {
		t.Fatalf("LineAndUTF16Column(nil, 5) = (%d,%d), want (0,0)", l, col)
	}
	var nilSF *ast.SourceFile
	cursor.Bind(nilSF)
	if l := cursor.Line(nilSF, 5); l != 0 {
		t.Fatalf("Line((*ast.SourceFile)(nil), 5) = %d, want 0", l)
	}
	if l, col := cursor.LineAndUTF16Column(nilSF, 5); l != 0 || col != 0 {
		t.Fatalf("LineAndUTF16Column((*ast.SourceFile)(nil), 5) = (%d,%d), want (0,0)", l, col)
	}
}

func TestLineCursorForAndLineMethod(t *testing.T) {
	t.Parallel()

	sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: tspath.RootedFilePath("/cursor_cache.ts"),
		PathKey:  tspath.PathKey("/cursor_cache.ts"),
	}, "const a = '😀';\nconst b = '你好';\r\nconst c = 1;\n", core.ScriptKindTS)

	cache := rule.NewFileCache()
	c1 := LineCursorFor((rule.RuleContext{SourceFile: sf}).WithFileCache(cache))
	if c1.hasFile || c1.lineMap != nil {
		t.Fatal("expected LineCursorFor to defer Bind until the first coordinate query")
	}
	c2 := LineCursorFor((rule.RuleContext{SourceFile: sf}).WithFileCache(cache))
	if c1 != c2 {
		t.Fatal("expected LineCursorFor to share one cursor within a FileCache")
	}
	if c1.hasFile || c1.lineMap != nil {
		t.Fatal("expected repeated LineCursorFor calls to keep cursor unbound until queried")
	}

	cOther := LineCursorFor((rule.RuleContext{SourceFile: sf}).WithFileCache(rule.NewFileCache()))
	if cOther == c1 {
		t.Fatal("expected separate FileCache instances not to share a cursor")
	}

	cUncached := LineCursorFor(rule.RuleContext{SourceFile: sf})
	if cUncached == c1 {
		t.Fatal("expected context without FileCache to return a fresh cursor")
	}
	if cUncached.hasFile || cUncached.lineMap != nil {
		t.Fatal("expected uncached LineCursorFor to remain unbound until queried")
	}

	// Interleave Line and LineAndUTF16Column in forward, reverse, and jump orders
	// to verify lazy binding and that Line preserves the cursor's UTF-16 invariant.
	text := sf.Text()
	lineMap := sf.ECMALineMap()
	for pos := 0; pos <= len(text); pos++ {
		if got, want := c1.Line(sf, pos), scanner.ComputeLineOfPosition(lineMap, pos); got != want {
			t.Fatalf("fwd Line(%d) = %d, want %d", pos, got, want)
		}
		if pos == 0 && (!c1.hasFile || len(c1.lineMap) == 0) {
			t.Fatal("expected first Line query to lazily bind the cursor")
		}
		gotL, gotC := c1.LineAndUTF16Column(sf, pos)
		wantL, wantC := scanner.GetECMALineAndUTF16CharacterOfPosition(sf, pos)
		if gotL != wantL || gotC != int(wantC) {
			t.Fatalf("fwd interleaved LineAndUTF16Column(%d) = (%d,%d), want (%d,%d)", pos, gotL, gotC, wantL, wantC)
		}
	}
	for pos := len(text); pos >= 0; pos-- {
		if got, want := c1.Line(sf, pos), scanner.ComputeLineOfPosition(lineMap, pos); got != want {
			t.Fatalf("rev Line(%d) = %d, want %d", pos, got, want)
		}
		if pos%3 == 0 {
			gotL, gotC := c1.LineAndUTF16Column(sf, pos)
			wantL, wantC := scanner.GetECMALineAndUTF16CharacterOfPosition(sf, pos)
			if gotL != wantL || gotC != int(wantC) {
				t.Fatalf("rev interleaved LineAndUTF16Column(%d) = (%d,%d), want (%d,%d)", pos, gotL, gotC, wantL, wantC)
			}
		}
	}
}
