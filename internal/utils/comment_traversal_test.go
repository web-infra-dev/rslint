package utils

import (
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
)

type traversalCommentExpectation struct {
	text    string
	kind    ast.Kind
	newline bool
}

func parseCommentTraversalSource(source string, kind core.ScriptKind) *ast.SourceFile {
	return parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/comments.tsx",
		PathKey:  "/comments.tsx",
	}, source, kind)
}

func assertTraversalComments(t *testing.T, sourceFile *ast.SourceFile, node *ast.Node, expected []traversalCommentExpectation) {
	t.Helper()
	var want []ast.CommentRange
	for _, comment := range expected {
		pos := strings.Index(sourceFile.Text(), comment.text)
		if pos < 0 || comment.text == "" {
			t.Fatalf("expected comment %q is missing from the fixture", comment.text)
		}
		want = append(want, ast.CommentRange{
			TextRange:          core.NewTextRange(pos, pos+len(comment.text)),
			Kind:               comment.kind,
			HasTrailingNewLine: comment.newline,
		})
	}
	var got []ast.CommentRange
	ForEachComment(node, func(comment *ast.CommentRange) {
		got = append(got, *comment)
	}, sourceFile)
	// Compare raw callbacks, without sorting or deduplicating them.
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("raw comments = %#v, want %#v", got, want)
	}
}

func TestCommentTraversalTriviaAndSyntax(t *testing.T) {
	const (
		block = ast.KindMultiLineCommentTrivia
		line  = ast.KindSingleLineCommentTrivia
	)
	tests := []struct {
		name      string
		source    string
		want      []traversalCommentExpectation
		malformed bool
	}{
		{name: "empty"},
		{name: "whitespace only", source: " \t\v\f\r\n\u00a0\ufeff"},
		{name: "shebang only", source: "#!/usr/bin/env node"},
		{
			name:   "comments after shebang",
			source: "#!/usr/bin/env node\r\n/* first */\r\n// last",
			want:   []traversalCommentExpectation{{"/* first */", block, true}, {"// last", line, false}},
		},
		{
			name:   "comment only source",
			source: "/* first */\n// second",
			want:   []traversalCommentExpectation{{"/* first */", block, true}, {"// second", line, false}},
		},
		{
			name:      "unterminated comment",
			source:    "/* incomplete",
			want:      []traversalCommentExpectation{{"/* incomplete", block, false}},
			malformed: true,
		},
		{
			name:   "BOM and trailing CRLF",
			source: "\ufeff/* first */\nconst value = 1; // last\r\n",
			want:   []traversalCommentExpectation{{"/* first */", block, true}, {"// last", line, true}},
		},
		{
			name:   "Unicode line breaks",
			source: "// first\u2028/* second */\u2029const value = 1;",
			want:   []traversalCommentExpectation{{"// first", line, true}, {"/* second */", block, true}},
		},
		{
			name:   "trailing and leading ownership",
			source: "let first = 1; /* same line */\r\n/* next line */\r\nlet second = 2;",
			want:   []traversalCommentExpectation{{"/* same line */", block, false}, {"/* next line */", block, true}},
		},
		{
			name:   "string and regex markers",
			source: `const a = '/* string */'; const b = /[/*]/; const c = /https?:\/\//; /* real */`,
			want:   []traversalCommentExpectation{{"/* real */", block, false}},
		},
		{
			name:   "template expression and raw text",
			source: "const value = `/* raw */ ${1 /* expression */ + 2} // raw`; // end\n",
			want:   []traversalCommentExpectation{{"/* expression */", block, false}, {"// end", line, true}},
		},
		{
			name:      "missing initializer",
			source:    "const value = ; // recovered\n",
			want:      []traversalCommentExpectation{{"// recovered", line, true}},
			malformed: true,
		},
		{
			name:      "unterminated string",
			source:    "const value = 'unfinished\n/* recovered */ const next = 1;",
			want:      []traversalCommentExpectation{{"/* recovered */", block, false}},
			malformed: true,
		},
		{
			name:      "unterminated template expression",
			source:    "const value = `/* raw */ ${1 /* real */",
			want:      []traversalCommentExpectation{{"/* real */", block, false}},
			malformed: true,
		},
		{
			name:      "invalid UTF-8 before comment",
			source:    "const first = 1;\xff/* recovered */const next = 2;",
			malformed: true,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			sourceFile := parseCommentTraversalSource(test.source, core.ScriptKindTS)
			if test.malformed && len(sourceFile.Diagnostics()) == 0 {
				t.Fatal("fixture must exercise parser recovery")
			}
			assertTraversalComments(t, sourceFile, sourceFile.AsNode(), test.want)
		})
	}
}

func TestCommentTraversalJSXTriviaOwners(t *testing.T) {
	const block = ast.KindMultiLineCommentTrivia
	tests := []struct {
		name   string
		source string
		want   []traversalCommentExpectation
	}{
		{
			name:   "closing element keeps existing trailing behavior",
			source: "const value = <><A></A>/* text */</>; /* real */",
			// The existing closing-element case permits this trailing scan,
			// even though a closing fragment at the same depth does not.
			want: []traversalCommentExpectation{{"/* text */", block, false}, {"/* real */", block, false}},
		},
		{
			name:   "nested closing fragment excludes text",
			source: "const value = <><></>/* text */</>; /* real */",
			want:   []traversalCommentExpectation{{"/* real */", block, false}},
		},
		{
			name:   "self closing element and expression exclude text",
			source: "const value = <><A />/* first text */{1 /* expression */}/* second text */</>; /* real */",
			want:   []traversalCommentExpectation{{"/* expression */", block, false}, {"/* real */", block, false}},
		},
		{
			name:   "type arguments and attributes own trivia",
			source: "const value = <A<T /* type */> prop={1 /* attribute */}>/* text */</A>; /* real */",
			want:   []traversalCommentExpectation{{"/* type */", block, false}, {"/* attribute */", block, false}, {"/* real */", block, false}},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			sourceFile := parseCommentTraversalSource(test.source, core.ScriptKindTSX)
			if len(sourceFile.Diagnostics()) != 0 {
				t.Fatal("JSX fixture must parse without errors")
			}
			assertTraversalComments(t, sourceFile, sourceFile.AsNode(), test.want)
		})
	}
}

func TestCommentTraversalLongTrivia(t *testing.T) {
	for _, length := range []int{7, 8, 9, 64} {
		t.Run(strconv.Itoa(length), func(t *testing.T) {
			padding := strings.Repeat(" ", length)
			source := padding + "/* leading */\r\nconst value = 1;" + padding + "/* same line */\r\n" + padding + "// next line\n"
			sourceFile := parseCommentTraversalSource(source, core.ScriptKindTS)
			assertTraversalComments(t, sourceFile, sourceFile.AsNode(), []traversalCommentExpectation{
				{"/* leading */", ast.KindMultiLineCommentTrivia, true},
				{"/* same line */", ast.KindMultiLineCommentTrivia, false},
				{"// next line", ast.KindSingleLineCommentTrivia, true},
			})
		})
	}
}

func TestCommentTraversalSkipsReparsedJSDoc(t *testing.T) {
	tests := []struct {
		name string
		doc  string
		code string
	}{
		{"type", "/** @type {number[]} */", "const values = [1, 2];"},
		{"parameter", "/** @param {number[]} values */", "function use(values) { return values; }"},
		{"template", "/** @template T\n * @param {T} value\n */", "function identity(value) { return value; }"},
		{"overload", "/** @overload\n * @param {string} value\n * @returns {string}\n */", "function identity(value) { return value; }"},
		{"import", "/** @import { Widget } from 'pkg' */", "const value = 1;"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			sourceFile := parseCommentTraversalSource(test.doc+"\n"+test.code+" // after\n", core.ScriptKindJS)
			reparsed := 0
			var visit func(*ast.Node) bool
			visit = func(node *ast.Node) bool {
				if node.Flags&ast.NodeFlagsReparsed != 0 {
					reparsed++
				}
				node.ForEachChild(visit)
				return false
			}
			visit(sourceFile.AsNode())
			if reparsed == 0 {
				t.Fatal("JS fixture must contain reparsed JSDoc nodes")
			}
			assertTraversalComments(t, sourceFile, sourceFile.AsNode(), []traversalCommentExpectation{
				{test.doc, ast.KindMultiLineCommentTrivia, true},
				{"// after", ast.KindSingleLineCommentTrivia, true},
			})
		})
	}
}

func TestCommentTraversalColdSubtrees(t *testing.T) {
	const source = "/* before first */\nfunction first() { /* inside first */ }\n" +
		"// before second\nfunction second() { /* inside second */ }\n/* after second */"
	for _, bodyOnly := range []bool{false, true} {
		name := "function"
		if bodyOnly {
			name = "body"
		}
		t.Run(name, func(t *testing.T) {
			// Parse separately for each subtree so no prior walk can populate
			// its token cache or accidentally supply file-wide comments.
			sourceFile := parseCommentTraversalSource(source, core.ScriptKindTS)
			if len(sourceFile.Statements.Nodes) != 2 {
				t.Fatal("fixture must contain two functions")
			}
			node := sourceFile.Statements.Nodes[1]
			want := []traversalCommentExpectation{{"// before second", ast.KindSingleLineCommentTrivia, true}}
			if bodyOnly {
				node = node.Body()
				want = nil
			}
			if node == nil {
				t.Fatal("subtree is missing")
			}
			want = append(want, traversalCommentExpectation{"/* inside second */", ast.KindMultiLineCommentTrivia, false})
			assertTraversalComments(t, sourceFile, node, want)
		})
	}
}

func TestCommentTraversalMissingTokenHasNoFileFallback(t *testing.T) {
	sourceFile := parseCommentTraversalSource("const value = ; /* outside */", core.ScriptKindTS)
	var missing *ast.Node
	var visit func(*ast.Node) bool
	visit = func(node *ast.Node) bool {
		if ast.IsIdentifier(node) && node.Pos() == node.End() {
			missing = node
			return true
		}
		return node.ForEachChild(visit)
	}
	visit(sourceFile.AsNode())
	if missing == nil {
		t.Fatal("fixture must contain a zero-width missing identifier")
	}
	assertTraversalComments(t, sourceFile, missing, nil)
}

func TestForEachCommentSubtreeTrailingAndNoSlash(t *testing.T) {
	t.Run("subtree without internal slash still yields trailing comment", func(t *testing.T) {
		const source = "const a = 1; // trailing after first\nconst b = 2;\n"
		sourceFile := parseCommentTraversalSource(source, core.ScriptKindTS)
		firstStmt := sourceFile.Statements.Nodes[0]
		if strings.IndexByte(source[firstStmt.Pos():firstStmt.End()], '/') >= 0 {
			t.Fatalf("fixture precondition failed: statement range %q contains '/'", source[firstStmt.Pos():firstStmt.End()])
		}
		assertTraversalComments(t, sourceFile, firstStmt, []traversalCommentExpectation{
			{"// trailing after first", ast.KindSingleLineCommentTrivia, true},
		})
	})

	t.Run("subtree without internal slash yields long-padded trailing comment", func(t *testing.T) {
		const source = "const a = 1;            /* padded trailing */\nconst b = 2;\n"
		sourceFile := parseCommentTraversalSource(source, core.ScriptKindTS)
		firstStmt := sourceFile.Statements.Nodes[0]
		assertTraversalComments(t, sourceFile, firstStmt, []traversalCommentExpectation{
			{"/* padded trailing */", ast.KindMultiLineCommentTrivia, false},
		})
	})

	t.Run("slash-free subtree inside large file with comments elsewhere", func(t *testing.T) {
		source := "// top file comment\n" +
			"const first = 0;\n" +
			"const target = 1 + 2;\n" +
			strings.Repeat("const pad = 1; /* elsewhere */\n", 128)
		sourceFile := parseCommentTraversalSource(source, core.ScriptKindTS)
		// Statements[0] owns the leading "// top file comment"; Statements[1]
		// is `const target = 1 + 2;` with no internal slash and no trailing comment.
		targetStmt := sourceFile.Statements.Nodes[1]
		assertTraversalComments(t, sourceFile, targetStmt, nil)
	})

	t.Run("no-slash file yields no comments", func(t *testing.T) {
		const source = "const a = 1;\nfunction add(x: number, y: number) { return x + y; }\n"
		sourceFile := parseCommentTraversalSource(source, core.ScriptKindTS)
		assertTraversalComments(t, sourceFile, sourceFile.AsNode(), nil)
		assertTraversalComments(t, sourceFile, sourceFile.Statements.Nodes[0], nil)
	})
}

func TestGetAndHasCommentsInRangeBoundaries(t *testing.T) {
	collect := func(sf *ast.SourceFile, r core.TextRange) []string {
		var out []string
		for c := range GetCommentsInRange(sf, r) {
			out = append(out, sf.Text()[c.Pos():c.End()])
		}
		return out
	}

	t.Run("line comment starting at end-1", func(t *testing.T) {
		const source = "const a = 1;  // trailing\nconst b = 2;"
		sf := parseCommentTraversalSource(source, core.ScriptKindTS)
		semiEnd := strings.IndexByte(source, ';') + 1
		slashPos := strings.Index(source, "//")
		// end = slashPos+1 puts '/' at end-1 and the second '/' at end.
		r := core.NewTextRange(semiEnd, slashPos+1)
		want := []string{"// trailing"}
		if got := collect(sf, r); !reflect.DeepEqual(got, want) {
			t.Fatalf("GetCommentsInRange(%v) = %#v, want %#v", r, got, want)
		}
		if !HasCommentsInRange(sf, r) {
			t.Fatalf("HasCommentsInRange(%v) = false, want true", r)
		}
		// One byte earlier excludes the comment start.
		before := core.NewTextRange(semiEnd, slashPos)
		if got := collect(sf, before); len(got) != 0 {
			t.Fatalf("GetCommentsInRange(%v) = %#v, want empty", before, got)
		}
		if HasCommentsInRange(sf, before) {
			t.Fatalf("HasCommentsInRange(%v) = true, want false", before)
		}
	})

	t.Run("block comment starting at end-1", func(t *testing.T) {
		const source = "const a = 1;\n  /* leading */\nconst b = 2;"
		sf := parseCommentTraversalSource(source, core.ScriptKindTS)
		semiEnd := strings.IndexByte(source, ';') + 1
		slashPos := strings.Index(source, "/*")
		r := core.NewTextRange(semiEnd, slashPos+1)
		want := []string{"/* leading */"}
		if got := collect(sf, r); !reflect.DeepEqual(got, want) {
			t.Fatalf("GetCommentsInRange(%v) = %#v, want %#v", r, got, want)
		}
		if !HasCommentsInRange(sf, r) {
			t.Fatalf("HasCommentsInRange(%v) = false, want true", r)
		}
	})

	t.Run("out of bounds empty and inverted ranges", func(t *testing.T) {
		const source = "const a = 1; /* c */"
		sf := parseCommentTraversalSource(source, core.ScriptKindTS)
		for _, r := range []core.TextRange{
			core.NewTextRange(-5, 10),
			core.NewTextRange(-1, -1),
			core.NewTextRange(len(source), len(source)+5),
			core.NewTextRange(5, 5),
			core.NewTextRange(10, 5),
		} {
			if got := collect(sf, r); len(got) != 0 {
				t.Fatalf("GetCommentsInRange(%v) = %#v, want empty", r, got)
			}
			if HasCommentsInRange(sf, r) {
				t.Fatalf("HasCommentsInRange(%v) = true, want false", r)
			}
		}
		// End past len(source) clamps cleanly and still finds the comment.
		overEnd := core.NewTextRange(strings.IndexByte(source, ';')+1, len(source)+100)
		if got := collect(sf, overEnd); !reflect.DeepEqual(got, []string{"/* c */"}) {
			t.Fatalf("GetCommentsInRange(%v) = %#v, want [/* c */]", overEnd, got)
		}
		if !HasCommentsInRange(sf, overEnd) {
			t.Fatalf("HasCommentsInRange(%v) = false, want true", overEnd)
		}
	})

	t.Run("slash without comment in range", func(t *testing.T) {
		const source = "const a = 6 / 2;"
		sf := parseCommentTraversalSource(source, core.ScriptKindTS)
		r := core.NewTextRange(strings.IndexByte(source, '6')+1, len(source))
		if got := collect(sf, r); len(got) != 0 {
			t.Fatalf("GetCommentsInRange(%v) = %#v, want empty", r, got)
		}
		if HasCommentsInRange(sf, r) {
			t.Fatalf("HasCommentsInRange(%v) = true, want false", r)
		}
	})
}

func TestHasCommentInsideNodeEdgeCases(t *testing.T) {
	t.Run("regex template and JSX non-comments vs real comments", func(t *testing.T) {
		const source = "const r = /\\/\\* fake \\*\\//;\n" +
			"const t = `/* fake */ ${1 + 2} // fake`;\n" +
			"const j = <A>/* fake */</A>;\n" +
			"const jReal = <A>{1 /* real */}</A>;\n" +
			"/* leading */ const outer = 1 + 2; // trailing\n" +
			"const plain = 1 + 2;\n"
		sf := parseCommentTraversalSource(source, core.ScriptKindTSX)
		stmts := sf.Statements.Nodes
		if len(stmts) != 6 {
			t.Fatalf("got %d statements, want 6", len(stmts))
		}
		want := []struct {
			name string
			node *ast.Node
			want bool
		}{
			{"regex fake comment", stmts[0], false},
			{"template fake comment", stmts[1], false},
			{"JSX text fake comment", stmts[2], false},
			{"JSX expression real comment", stmts[3], true},
			{"only leading and trailing comments outside node", stmts[4], false},
			{"no slash at all", stmts[5], false},
		}
		for _, tc := range want {
			if got := HasCommentInsideNode(sf, tc.node); got != tc.want {
				t.Errorf("%s: HasCommentInsideNode() = %v, want %v", tc.name, got, tc.want)
			}
		}
	})

	t.Run("short-circuits on early comment inside large node", func(t *testing.T) {
		source := "const arr = [/* first */ 0" + strings.Repeat(", 1", 2048) + "];"
		sf := parseCommentTraversalSource(source, core.ScriptKindTS)
		if !HasCommentInsideNode(sf, sf.Statements.Nodes[0]) {
			t.Fatal("expected HasCommentInsideNode to detect early comment")
		}
	})

	t.Run("nil inputs return false", func(t *testing.T) {
		sf := parseCommentTraversalSource("const a = 1;", core.ScriptKindTS)
		if HasCommentInsideNode(nil, sf.Statements.Nodes[0]) || HasCommentInsideNode(sf, nil) {
			t.Fatal("nil sourceFile or node must return false")
		}
	})
}

func TestCommentTraversalMonotonicPruningEdgeCases(t *testing.T) {
	const (
		block = ast.KindMultiLineCommentTrivia
		line  = ast.KindSingleLineCommentTrivia
	)

	t.Run("sparse comments across large file", func(t *testing.T) {
		body := strings.Repeat("const item = 1 + 2;\n", 128)
		source := "// top\n" + body + "/* middle */\n" + body + "const last = 1; // end\r\n"
		sf := parseCommentTraversalSource(source, core.ScriptKindTS)
		assertTraversalComments(t, sf, sf.AsNode(), []traversalCommentExpectation{
			{"// top", line, true},
			{"/* middle */", block, true},
			{"// end", line, true},
		})
	})

	t.Run("trailing comments at end of large function and tight/padded/unicode spacing", func(t *testing.T) {
		stmts := strings.Repeat("  const v = 1 + 2;\n", 64)
		source := "function big() {\n" + stmts + "} // after big\n" +
			"const tight = 1;/* tight */\n" +
			"const padded = 2;            /* padded */\n" +
			"const nbsp = 3;\u00a0/* nbsp */\n" +
			"const uls = 4;\u2028/* after ls */\n" +
			"const tail = 5;\n"
		sf := parseCommentTraversalSource(source, core.ScriptKindTS)
		assertTraversalComments(t, sf, sf.AsNode(), []traversalCommentExpectation{
			{"// after big", line, true},
			{"/* tight */", block, false},
			{"/* padded */", block, false},
			{"/* nbsp */", block, false},
			// TypeScript's trailing comment scanner treats U+2028 as non-ASCII
			// whitespace rather than stopping at it, so it owns `/* after ls */`
			// as trailing trivia of `;` (with HasTrailingNewLine=false).
			{"/* after ls */", block, false},
		})
	})

	t.Run("regexes strings and divisions with sparse real comments", func(t *testing.T) {
		source := "const div = 10 / 2 / 5;\n" +
			"const url = \"https://example.com/*not*/\";\n" +
			"const rx = /https?:\\/\\/[^/*]+/g;\n" +
			strings.Repeat("const pad = 1;\n", 64) +
			"/* real after fakes */\n" +
			"const more = \"// fake tail\";\n" +
			"const divEnd = 8 / 4;\n"
		sf := parseCommentTraversalSource(source, core.ScriptKindTS)
		assertTraversalComments(t, sf, sf.AsNode(), []traversalCommentExpectation{
			{"/* real after fakes */", block, true},
		})
	})

	t.Run("division only and shebang with double slash", func(t *testing.T) {
		tests := []struct {
			name   string
			source string
			want   []traversalCommentExpectation
		}{
			{name: "division only", source: "const a = 6 / 2; const b = 8 / 4;"},
			{name: "shebang double slash only", source: "#!//bin/sh\nconst a = 1;"},
			{
				name:   "shebang double slash with comment only",
				source: "#!//bin/sh\r\n/* only */\r\n",
				want:   []traversalCommentExpectation{{"/* only */", block, true}},
			},
			{
				name:   "comment only with leading BOM and whitespace",
				source: "\ufeff   \r\n/* bom comment */",
				want:   []traversalCommentExpectation{{"/* bom comment */", block, false}},
			},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				sf := parseCommentTraversalSource(tc.source, core.ScriptKindTS)
				assertTraversalComments(t, sf, sf.AsNode(), tc.want)
			})
		}
	})

	t.Run("subtree with both internal and trailing comments keeps both without scanning past end", func(t *testing.T) {
		const source = "const a = /* inner */ 1; /* trailing */\nconst b = 2; // later\n"
		sf := parseCommentTraversalSource(source, core.ScriptKindTS)
		firstStmt := sf.Statements.Nodes[0]
		assertTraversalComments(t, sf, firstStmt, []traversalCommentExpectation{
			{"/* inner */", block, false},
			{"/* trailing */", block, false},
		})
		if !HasCommentInsideNode(sf, firstStmt) {
			t.Fatal("expected HasCommentInsideNode to find internal comment")
		}
		secondStmt := sf.Statements.Nodes[1]
		if HasCommentInsideNode(sf, secondStmt) {
			t.Fatal("trailing comment after secondStmt must not count as inside secondStmt")
		}
	})

	t.Run("repeated division-slash statements stay bounded per subtree", func(t *testing.T) {
		const count = 4000
		var b strings.Builder
		for range count {
			b.WriteString("Math.pow(x / 2, 2);\n")
		}
		b.WriteString("Math.pow(x / 2, f(\"http://example.com\")); // tail\n")
		b.WriteString("Math.pow(x / /* real */ 2, 2);\n")
		sf := parseCommentTraversalSource(b.String(), core.ScriptKindTS)
		stmts := sf.Statements.Nodes
		if len(stmts) != count+2 {
			t.Fatalf("got %d statements, want %d", len(stmts), count+2)
		}
		for i := range count {
			stmt := stmts[i]
			if HasCommentInsideNode(sf, stmt) {
				t.Fatalf("statement %d unexpectedly reported a comment", i)
			}
			var found int
			ForEachComment(stmt, func(*ast.CommentRange) { found++ }, sf)
			if found != 0 {
				t.Fatalf("ForEachComment on division statement %d found %d comments, want 0", i, found)
			}
		}
		urlStmt := stmts[count]
		if HasCommentInsideNode(sf, urlStmt) {
			t.Fatal("string URL inside Math.pow must not count as a comment")
		}
		assertTraversalComments(t, sf, urlStmt, []traversalCommentExpectation{
			{"// tail", line, true},
		})
		realStmt := stmts[count+1]
		if !HasCommentInsideNode(sf, realStmt) {
			t.Fatal("expected real block comment inside final Math.pow statement")
		}
	})
}
