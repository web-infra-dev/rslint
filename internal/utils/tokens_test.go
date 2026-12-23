package utils

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"unsafe"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
)

func TestSourceTokenRange(t *testing.T) {
	token := SourceToken{Kind: ast.KindIdentifier, Start: 3, End: 8, Text: "value"}
	r := token.Range()
	if r.Pos() != token.Start || r.End() != token.End {
		t.Fatalf("Range() = [%d,%d), want [%d,%d)", r.Pos(), r.End(), token.Start, token.End)
	}
}

func TestTokenBeforePositionRecoversRegularExpressionLiteral(t *testing.T) {
	code := "/before/giu\nnext()"
	sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/test.ts",
		PathKey:  "/test.ts",
	}, code, core.ScriptKindTS)

	token, ok := TokenBeforePosition(sourceFile, strings.Index(code, "next"))
	if !ok {
		t.Fatal("TokenBeforePosition() did not find the regular expression")
	}
	if token.Kind != ast.KindRegularExpressionLiteral ||
		token.Text != "/before/giu" ||
		token.Start != 0 ||
		token.End != len("/before/giu") {
		t.Fatalf("TokenBeforePosition() = %#v, want the complete regular-expression token", token)
	}
}

func TestTokenBeforePositionDoesNotTreatDivisionAsRegularExpression(t *testing.T) {
	code := "left / right\nnext()"
	sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/test.ts",
		PathKey:  "/test.ts",
	}, code, core.ScriptKindTS)

	token, ok := TokenBeforePosition(sourceFile, strings.Index(code, "next"))
	if !ok {
		t.Fatal("TokenBeforePosition() did not find the division operand")
	}
	if token.Kind != ast.KindIdentifier || token.Text != "right" {
		t.Fatalf("TokenBeforePosition() = %#v, want the identifier after division", token)
	}
}

func TestTokenBeforePositionAfterInterpolatedTemplate(t *testing.T) {
	code := "`${seed}`; function *f(){yield(1)<a}"
	sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/test.ts",
		PathKey:  "/test.ts",
	}, code, core.ScriptKindTS)

	token, ok := TokenBeforePosition(sourceFile, strings.Index(code, "(1)"))
	if !ok || token.Kind != ast.KindYieldKeyword || token.Text != "yield" {
		t.Fatalf("TokenBeforePosition() = %#v, %v, want the yield keyword", token, ok)
	}
}

func TestCanTokenTextsBeAdjacentFixBoundaries(t *testing.T) {
	for _, tt := range []struct {
		left, right string
		want        bool
	}{
		{left: "return", right: "/a/", want: false},
		{left: "/a/", right: "instanceof", want: false},
		{left: "return", right: "/a/ > value", want: false},
		{left: "value > /a/", right: "instanceof", want: false},
		{left: "/", right: "0b111", want: true},
		{left: "foo/", right: "bar", want: true},
		{left: "foo", right: "/bar", want: true},
		{left: "1.", right: "satisfies", want: false},
		{left: "1.", right: "0", want: false},
		{left: "1.", right: `\u0061`, want: false},
		{left: "1_0.", right: "in", want: false},
		{left: "_1.", right: "foo", want: true},
		{left: " _1.", right: "foo", want: true},
		{left: "1__0.", right: "foo", want: true},
		{left: "foo_1.", right: "foo", want: true},
		{left: "...", right: "new Array()", want: true},
		{left: "...", right: "Number(x)", want: true},
		{left: ".", right: "foo", want: true},
		{left: "?.", right: "foo", want: true},
		{left: "return", right: `"a"`, want: true},
		{left: `"a"`, right: "instanceof", want: true},
		{left: "return", right: "`a`", want: true},
		{left: "return", right: "1", want: false},
		{left: "else", right: `\u0061()`, want: false},
		{left: "else", right: `\u0067et()`, want: false},
		{left: "return", right: `\u{61}sync`, want: false},
		{left: `\u{61}`, right: "in", want: false},
		{left: `\u{61}`, right: `\u{62}`, want: false},
		{left: `\u{20}`, right: "in", want: true},
		{left: "/a/", right: `\u0069n`, want: false},
		{left: "do", right: `\u0074ype`, want: false},
		{left: "else", right: `\u0061s`, want: false},
		{left: "else", right: `\u0066rom`, want: false},
		{left: "else", right: `\u0020`, want: true},
		{left: "+", right: "+x", want: false},
		{left: "-", right: "-x", want: false},
		{left: "/", right: "/a/", want: false},
		{left: "/", right: "*x", want: false},
	} {
		if got := CanTokenTextsBeAdjacent(tt.left, tt.right); got != tt.want {
			t.Errorf("CanTokenTextsBeAdjacent(%q, %q) = %v, want %v", tt.left, tt.right, got, tt.want)
		}
	}
}

func TestNeedsLeadingSpaceBefore(t *testing.T) {
	tests := []struct {
		name        string
		code        string
		target      string
		replacement string
		want        bool
	}{
		{name: "keyword touching identifier replacement", code: "typeof+foo", target: "+foo", replacement: "Number(foo)", want: true},
		{name: "keyword touching numeric replacement", code: "function f(){return!!1}", target: "!!1", replacement: "1", want: true},
		{name: "keyword touching unicode escape replacement", code: `function f(){return!!\u0061}`, target: `!!\u0061`, replacement: `\u0061`, want: true},
		{name: "keyword touching regex replacement", code: "function f(){return!!/a/}", target: "!!/a/", replacement: "/a/", want: true},
		{name: "plus touching unary plus", code: "a+!!+b", target: "!!+b", replacement: "+b", want: true},
		{name: "minus touching unary minus", code: "a-!!-b", target: "!!-b", replacement: "-b", want: true},
		{name: "slash touching regex literal", code: "a/!!/b/", target: "!!/b/", replacement: "/b/", want: true},
		{name: "unicode brace escaped identifier before replacement", code: `const x = \u{61}+b`, target: "+b", replacement: "in c", want: true},
		{name: "spread operator does not add space", code: "[...Array()]", target: "Array()", replacement: "new Array()", want: false},
		{name: "comment between keyword and target separates tokens", code: "function f(){return/*c*/+foo}", target: "+foo", replacement: "Number(foo)", want: false},
		{name: "existing whitespace separates tokens", code: "typeof +foo", target: "+foo", replacement: "Number(foo)", want: false},
		{name: "replacement already starts with space", code: "typeof+foo", target: "+foo", replacement: " Number(foo)", want: false},
		{name: "start of file", code: "Date()", target: "Date()", replacement: "String(new Date())", want: false},
		{name: "empty replacement", code: "typeof+foo", target: "+foo", replacement: "", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
				FileName: "/leading-space.ts",
				PathKey:  "/leading-space.ts",
			}, tt.code, core.ScriptKindTS)
			pos := strings.Index(tt.code, tt.target)
			if pos < 0 {
				t.Fatalf("target %q not found in %q", tt.target, tt.code)
			}
			if got := NeedsLeadingSpaceBefore(sf, pos, tt.replacement); got != tt.want {
				t.Errorf("NeedsLeadingSpaceBefore(%q, %d, %q) = %v, want %v", tt.code, pos, tt.replacement, got, tt.want)
			}
		})
	}

	if NeedsLeadingSpaceBefore(nil, 1, "foo") {
		t.Error("NeedsLeadingSpaceBefore(nil, ...) = true, want false")
	}
	// Out-of-bounds pos must return false without panicking or indexing tokens.
	oobSF := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/oob.ts",
		PathKey:  "/oob.ts",
	}, "foo", core.ScriptKindTS)
	if NeedsLeadingSpaceBefore(oobSF, 100, "bar") {
		t.Error("NeedsLeadingSpaceBefore(oob pos) = true, want false")
	}
	if _, ready := peekSourceTokenIndex(oobSF); ready {
		t.Error("NeedsLeadingSpaceBefore(oob pos) unexpectedly built source token index")
	}
}

func TestNeedsLeadingSpaceBeforeSkipsTokenIndexAfterWhitespace(t *testing.T) {
	for _, tt := range []struct {
		name   string
		code   string
		target string
	}{
		{"space", "const found = ~items.indexOf(x);", "~items.indexOf(x)"},
		{"tab", "function f(){return\t+foo}", "+foo"},
		{"newline", "function f(){\n+foo}", "+foo"},
		{"nbsp", "const found =\u00A0~items.indexOf(x);", "~items.indexOf(x)"},
		{"line separator", "const found =\u2028~items.indexOf(x);", "~items.indexOf(x)"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
				FileName: "/ws-fast-path.ts",
				PathKey:  "/ws-fast-path.ts",
			}, tt.code+strings.Repeat("\nwork();", 500), core.ScriptKindTS)
			pos := strings.Index(tt.code, tt.target)
			if pos < 0 {
				t.Fatalf("target %q not found in %q", tt.target, tt.code)
			}
			if NeedsLeadingSpaceBefore(sf, pos, "Number(foo)") {
				t.Fatalf("NeedsLeadingSpaceBefore(%q) = true, want false", tt.code)
			}
			if _, ready := peekSourceTokenIndex(sf); ready {
				t.Fatalf("NeedsLeadingSpaceBefore(%q) unexpectedly built whole-file token index", tt.code)
			}
		})
	}
}

func TestSafeReplacementTextPreservesExistingBoundaryWhitespace(t *testing.T) {
	code := "function f(){return+foo}"
	sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/safe-replacement.ts",
		PathKey:  "/safe-replacement.ts",
	}, code, core.ScriptKindTS)
	ret := sf.Statements.Nodes[0].Body().AsBlock().Statements.Nodes[0].AsReturnStatement()
	expr := ret.Expression

	if got := SafeReplacementText(sf, expr, "Number(foo)"); got != " Number(foo)" {
		t.Fatalf("SafeReplacementText() = %q, want %q", got, " Number(foo)")
	}
	if got := SafeReplacementText(sf, expr, " Number(foo)"); got != " Number(foo)" {
		t.Fatalf("SafeReplacementText() with leading space = %q, want %q", got, " Number(foo)")
	}
}

func TestTokenSpanLayoutIsCompactAndPointerFree(t *testing.T) {
	if got := unsafe.Sizeof(tokenSpan{}); got != 12 {
		t.Fatalf("unsafe.Sizeof(tokenSpan{}) = %d, want 12", got)
	}
	typ := reflect.TypeFor[tokenSpan]()
	for i := range typ.NumField() {
		switch typ.Field(i).Type.Kind() {
		case reflect.Int16, reflect.Int32:
		default:
			t.Fatalf("field %s has kind %v, want pointer-free integer scalar", typ.Field(i).Name, typ.Field(i).Type.Kind())
		}
	}
}

func previousTokenBeforeOracle(sourceFile *ast.SourceFile, node *ast.Node, pos int) (SourceToken, bool) {
	if node == nil {
		return SourceToken{}, false
	}
	var previous SourceToken
	found := false
	for _, token := range TokensOfNode(sourceFile, node) {
		if token.Start >= pos {
			break
		}
		if token.End <= pos {
			previous = token
			found = true
		}
	}
	return previous, found
}

func TestPreviousTokenBeforeMatchesTokensOfNodeExhaustive(t *testing.T) {
	files := []struct {
		name string
		kind core.ScriptKind
		code string
	}{
		{
			name: "ts-regex-template-trivia-generics",
			kind: core.ScriptKindTS,
			code: "/* lead */ const rx = /a+b/giu;\n" +
				"const tpl = `head ${left /* mid */ + right} mid ${`inner ${seed /* end */ }`} tail`;\n" +
				"const holes = [ , /* empty */ , rx ];\n" +
				"type Nested = Map<string, Array<number>>;\n" +
				"if (cond) { return call(tpl, holes); } else ; // trailing\n",
		},
		{
			name: "tsx-jsx-and-unicode",
			kind: core.ScriptKindTSX,
			code: "const view = <div title=\"hi\">/* comment-like */<span>{αβγ + 1}</span><>frag</></div>;\n",
		},
		{
			name: "trivia-only",
			kind: core.ScriptKindTS,
			code: "   /* only trivia */   \n",
		},
	}

	for _, file := range files {
		t.Run(file.name, func(t *testing.T) {
			sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
				FileName: "/test.tsx",
				PathKey:  "/test.tsx",
			}, file.code, file.kind)

			if tok, ok := PreviousTokenBefore(sourceFile, nil, 0); ok || tok != (SourceToken{}) {
				t.Fatalf("PreviousTokenBefore(nil) = %#v, %v, want zero, false", tok, ok)
			}

			var nodes []*ast.Node
			var collect func(*ast.Node) bool
			collect = func(node *ast.Node) bool {
				if node.Flags&ast.NodeFlagsReparsed != 0 {
					return false
				}
				nodes = append(nodes, node)
				node.ForEachChild(collect)
				return false
			}
			collect(sourceFile.AsNode())

			checkAllNodes := func(mode string) {
				for _, node := range nodes {
					oracleTokens := TokensOfNode(sourceFile, node)
					oracleAt := func(pos int) (SourceToken, bool) {
						var prev SourceToken
						found := false
						for _, token := range oracleTokens {
							if token.Start >= pos {
								break
							}
							if token.End <= pos {
								prev = token
								found = true
							}
						}
						return prev, found
					}
					for pos := -1; pos <= len(file.code)+1; pos++ {
						got, gotOK := PreviousTokenBefore(sourceFile, node, pos)
						want, wantOK := oracleAt(pos)
						if gotOK != wantOK || got != want {
							t.Fatalf("%s PreviousTokenBefore(kind=%v [%d,%d), pos=%d) = (%#v, %v), want (%#v, %v)",
								mode, node.Kind, node.Pos(), node.End(), pos, got, gotOK, want, wantOK)
						}
					}
				}
			}

			// Verify non-root nodes on a cold file token index first (local node walk).
			nodes = nodes[1:]
			checkAllNodes("cold")
			if _, ready := peekSourceTokenIndex(sourceFile); ready {
				t.Fatal("non-root PreviousTokenBefore lookups unexpectedly built the whole-file token index")
			}

			// Warm the whole-file token index via TokenBeforePosition and verify the
			// binary-search path agrees on every node (including root) and position.
			nodes = append([]*ast.Node{sourceFile.AsNode()}, nodes...)
			rootOracle := previousTokenBeforeOracle
			for pos := -1; pos <= len(file.code)+1; pos++ {
				got, gotOK := TokenBeforePosition(sourceFile, pos)
				want, wantOK := rootOracle(sourceFile, sourceFile.AsNode(), pos)
				if gotOK != wantOK || got != want {
					t.Fatalf("TokenBeforePosition(pos=%d) = (%#v, %v), want (%#v, %v)",
						pos, got, gotOK, want, wantOK)
				}
			}
			checkAllNodes("warm")
		})
	}
}

func TestTokenLookupsZeroAllocsWhenIndexed(t *testing.T) {
	code := strings.Repeat("if (cond) { return compute(a + b, /re/g, `${x}`); }\n", 20)
	sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/allocs.ts",
		PathKey:  "/allocs.ts",
	}, code, core.ScriptKindTS)
	stmt := sourceFile.Statements.Nodes[len(sourceFile.Statements.Nodes)/2]

	// Warm the per-file token index once.
	_, _ = TokenBeforePosition(sourceFile, stmt.End())

	allocs := testing.AllocsPerRun(100, func() {
		tok, ok := PreviousTokenBefore(sourceFile, stmt, stmt.End()-2)
		if !ok || tok.Text == "" {
			panic("expected token")
		}
		tok2, ok2 := TokenBeforePosition(sourceFile, stmt.Pos())
		if !ok2 || tok2.Text == "" {
			panic("expected preceding token")
		}
	})
	if allocs != 0 {
		t.Fatalf("warm token lookups allocated %.2f objects/op, want 0", allocs)
	}
}

func TestPreviousTokenBeforeColdSingleLookupDoesNotIndexWholeFile(t *testing.T) {
	var src strings.Builder
	src.WriteString("function f(ok) { if (ok) return 1; else return 2; }\n")
	for i := range 1000 {
		fmt.Fprintf(&src, "record(\"event-%d\");\n", i)
	}
	code := src.String()
	elseStart := strings.Index(code, "else")
	parseFresh := func() (*ast.SourceFile, *ast.Node) {
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/cold.js",
			PathKey:  "/cold.js",
		}, code, core.ScriptKindJS)
		return sf, sf.Statements.Nodes[0].Body().AsBlock().Statements.Nodes[0]
	}

	sourceFile, ifStmt := parseFresh()
	tok, ok := PreviousTokenBefore(sourceFile, ifStmt, elseStart)
	if !ok || tok.Text != ";" {
		t.Fatalf("PreviousTokenBefore() = %#v, %v; want ';', true", tok, ok)
	}
	if _, ready := peekSourceTokenIndex(sourceFile); ready {
		t.Fatal("single local PreviousTokenBefore lookup should not build the whole-file token index")
	}

	const runs = 10
	type coldTarget struct {
		sf     *ast.SourceFile
		ifStmt *ast.Node
	}
	fresh := make([]coldTarget, 0, runs+1)
	for range runs + 1 {
		sf, stmt := parseFresh()
		fresh = append(fresh, coldTarget{sf: sf, ifStmt: stmt})
	}
	cursor := 0
	allocs := testing.AllocsPerRun(runs, func() {
		target := fresh[cursor]
		cursor++
		got, gotOK := PreviousTokenBefore(target.sf, target.ifStmt, elseStart)
		if !gotOK || got.Text != ";" {
			panic("unexpected PreviousTokenBefore result")
		}
	})
	if allocs > 64 {
		t.Fatalf("cold single lookup on fresh 1,000-call file allocated %.1f objects/op, want <= 64", allocs)
	}
}

func BenchmarkPreviousTokenBefore(b *testing.B) {
	b.Run("warm-index", func(b *testing.B) {
		code := "function large() {\n" +
			strings.Repeat("  if (alpha && beta) { return gamma(delta + epsilon, [1, 2, 3], { k: `v${n}` }); }\n", 200) +
			"}\n"
		sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/bench.ts",
			PathKey:  "/bench.ts",
		}, code, core.ScriptKindTS)
		fnBody := sourceFile.Statements.Nodes[0].Body()
		midStmt := fnBody.AsBlock().Statements.Nodes[100]
		queryPos := midStmt.End()

		// Warm the file-wide token index via TokenBeforePosition.
		_, _ = TokenBeforePosition(sourceFile, queryPos)

		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			if _, ok := PreviousTokenBefore(sourceFile, fnBody, queryPos); !ok {
				b.Fatal("expected token")
			}
		}
	})

	b.Run("cold-single-lookup-1000-calls", func(b *testing.B) {
		var src strings.Builder
		src.WriteString("function f(ok) { if (ok) return 1; else return 2; }\n")
		for i := range 1000 {
			fmt.Fprintf(&src, "record(\"event-%d\");\n", i)
		}
		code := src.String()
		elseStart := strings.Index(code, "else")

		const batchSize = 64
		type coldTarget struct {
			sf     *ast.SourceFile
			ifStmt *ast.Node
		}
		batch := make([]coldTarget, 0, batchSize)

		b.ReportAllocs()
		b.ResetTimer()
		for i := range b.N {
			if i%batchSize == 0 {
				b.StopTimer()
				clear(batch)
				batch = batch[:0]
				count := min(batchSize, b.N-i)
				for range count {
					sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
						FileName: "/cold.js",
						PathKey:  "/cold.js",
					}, code, core.ScriptKindJS)
					batch = append(batch, coldTarget{
						sf:     sf,
						ifStmt: sf.Statements.Nodes[0].Body().AsBlock().Statements.Nodes[0],
					})
				}
				b.StartTimer()
			}
			target := batch[i%batchSize]
			tok, ok := PreviousTokenBefore(target.sf, target.ifStmt, elseStart)
			if !ok || tok.Text != ";" {
				b.Fatalf("PreviousTokenBefore() = %#v, %v", tok, ok)
			}
		}
	})
}
