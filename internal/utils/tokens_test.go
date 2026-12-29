package utils

import (
	"fmt"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/binder"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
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
		{left: "/a/", right: "**", want: true},
		{left: "/a/", right: "*x", want: true},
		{left: "/a/", right: "/x", want: true},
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
	// Out-of-bounds pos must return false without panicking.
	oobSF := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/oob.ts",
		PathKey:  "/oob.ts",
	}, "foo", core.ScriptKindTS)
	if NeedsLeadingSpaceBefore(oobSF, 100, "bar") {
		t.Error("NeedsLeadingSpaceBefore(oob pos) = true, want false")
	}
}

func TestNeedsLeadingSpaceBeforeNode(t *testing.T) {
	if NeedsLeadingSpaceBeforeNode(nil, nil, "Number(foo)") {
		t.Fatal("NeedsLeadingSpaceBeforeNode(nil, nil, ...) = true, want false")
	}

	cases := []struct {
		name        string
		code        string
		kind        core.ScriptKind
		replacement string
	}{
		{name: "typeof-plus", code: "typeof+foo", kind: core.ScriptKindTS, replacement: "Number(foo)"},
		{name: "return-plus", code: "function f(){return+foo}", kind: core.ScriptKindTS, replacement: "Number(foo)"},
		{name: "return-comment-plus", code: "function f(){return/*c*/+foo}", kind: core.ScriptKindTS, replacement: "Number(foo)"},
		{name: "typeof-space-plus", code: "typeof +foo", kind: core.ScriptKindTS, replacement: "Number(foo)"},
		{name: "tight-logical-chain", code: "const selected=+v0||+v1||+v2;", kind: core.ScriptKindTS, replacement: "Number(v)"},
		{name: "leading-space-replacement", code: "typeof+foo", kind: core.ScriptKindTS, replacement: " Number(foo)"},
		{name: "empty-replacement", code: "typeof+foo", kind: core.ScriptKindTS, replacement: ""},
		{name: "jsdoc-reparsed", code: "/** @type {number} */ const x = +v0;", kind: core.ScriptKindJS, replacement: "Number(v0)"},
	}

	for _, tc := range cases {
		for _, bind := range []bool{true, false} {
			mode := "unbound"
			if bind {
				mode = "bound"
			}
			t.Run(tc.name+"/"+mode, func(t *testing.T) {
				sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
					FileName: "/leading-space-node.js",
					PathKey:  "/leading-space-node.js",
				}, tc.code, tc.kind)
				if bind {
					binder.BindSourceFile(sf)
				}
				if NeedsLeadingSpaceBeforeNode(sf, nil, tc.replacement) {
					t.Fatal("NeedsLeadingSpaceBeforeNode(sf, nil, ...) = true, want false")
				}
				var visit func(*ast.Node) bool
				visit = func(node *ast.Node) bool {
					got := NeedsLeadingSpaceBeforeNode(sf, node, tc.replacement)
					want := NeedsLeadingSpaceBefore(sf, TrimNodeTextRange(sf, node).Pos(), tc.replacement)
					if got != want {
						t.Fatalf("%s NeedsLeadingSpaceBeforeNode(kind=%v [%d,%d), %q) = %v, want %v",
							mode, node.Kind, node.Pos(), node.End(), tc.replacement, got, want)
					}
					node.ForEachChild(visit)
					return false
				}
				visit(sf.AsNode())
			})
		}
	}
}

func TestNeedsLeadingSpaceBeforeZeroAllocsAfterWhitespace(t *testing.T) {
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
			allocs := testing.AllocsPerRun(50, func() {
				if NeedsLeadingSpaceBefore(sf, pos, "Number(foo)") {
					panic("unexpected leading space")
				}
			})
			if allocs != 0 {
				t.Fatalf("NeedsLeadingSpaceBefore(%q) allocated %.2f objects/op, want 0", tt.code, allocs)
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
		name     string
		fileName string
		kind     core.ScriptKind
		code     string
	}{
		{
			name:     "ts-regex-template-trivia-generics",
			fileName: "/test.ts",
			kind:     core.ScriptKindTS,
			code: "/* lead */ const rx = /a+b/giu;\n" +
				"const tpl = `head ${left /* mid */ + right} mid ${`inner ${seed /* end */ }`} tail`;\n" +
				"const holes = [ , /* empty */ , rx ];\n" +
				"type Nested = Map<string, Array<number>>;\n" +
				"if (cond) { return call(tpl, holes); } else ; // trailing\n",
		},
		{
			name:     "tsx-jsx-and-unicode",
			fileName: "/test.tsx",
			kind:     core.ScriptKindTSX,
			code:     "const view = <div title=\"hi\">/* comment-like */<span>{αβγ + 1}</span>   <>frag</></div>;\n",
		},
		{
			name:     "decorators-and-containers",
			fileName: "/decorators.ts",
			kind:     core.ScriptKindTS,
			code:     "@dec(1)\nclass C {\n  @methodDec()\n  m(@paramDec x: number) {\n    switch (x) {\n      case 1: return { a: 1, b: [2, , 3] };\n      default: break;\n    }\n  }\n}\nnamespace N { export const v = 1; }\n",
		},
		{
			name:     "js-jsdoc-reparsed",
			fileName: "/jsdoc.js",
			kind:     core.ScriptKindJS,
			code: "/** @typedef {{ a: number }} T */\n" +
				"/** @overload\n * @param {string} x\n * @returns {string}\n */\n" +
				"/** @param {T} x */\n" +
				"function f(x) { /** @type {number[]} */ const arr = [1, 2]; return arr; }\n" +
				"/** @satisfies {Record<string, number>} */ const obj = { a: 1 };\n",
		},
		{
			name:     "syntax-recovery-missing-tokens",
			fileName: "/recovery.ts",
			kind:     core.ScriptKindTS,
			code:     "function broken( { const x = ; if (a) else return /re/g; const arr = [ , , ]; }\n",
		},
		{
			name:     "trivia-only",
			fileName: "/trivia.ts",
			kind:     core.ScriptKindTS,
			code:     "   /* only trivia */   \n",
		},
		{
			name:     "empty",
			fileName: "/empty.ts",
			kind:     core.ScriptKindTS,
			code:     "",
		},
		{
			name:     "shebang-and-arrows",
			fileName: "/arrows.js",
			kind:     core.ScriptKindJS,
			code:     "#!/usr/bin/env node\nfoo(x => x + 1); bar((y) => y); async z => await z;\n",
		},
		{
			name:     "triple-nested-generics-and-empty-containers",
			fileName: "/generics-empty.ts",
			kind:     core.ScriptKindTS,
			code:     "type F<T = A<B<number>>>=1;\nconst e1 = {};\nconst e2 = [];\nswitch (x) {}\nnamespace Empty {}\n",
		},
		{
			name:     "merge-conflict-markers",
			fileName: "/conflict.ts",
			kind:     core.ScriptKindTS,
			code: "const a = 1;\n" +
				"<<<<<<< HEAD\n" +
				"const b = 2;\n" +
				"=======\n" +
				"const b = 3;\n" +
				">>>>>>> branch\n" +
				"const c = 4;\n",
		},
		{
			name:     "specialized-wide-containers-ts",
			fileName: "/specialized.ts",
			kind:     core.ScriptKindTS,
			code: "import { a, b as c, type d } from \"m\";\n" +
				"import {} from \"empty\";\n" +
				"export { a, b as c };\n" +
				"export {};\n" +
				"const x = 1, y = 2, { p, q: [r, , s] } = obj, [t, , u] = arr, {} = e1, [] = e2;\n" +
				"const r1 = fn?.<number, string>(a, /* mid */ b), r2 = fn(), r3 = new C<number>(1, 2), r4 = new C;\n" +
				"const tpl = `a${1}b${2}c`;\n" +
				"type U = A | B | C; type I = A & B & C; type Tup = [string, number?]; type EmptyTup = [];\n" +
				"type TL = { a: number; b?: string }; type EmptyTL = {};\n" +
				"@dec export class CD<T> extends Base implements IF { x = 1; m() {} }\n" +
				"export default class {}\n" +
				"const CE = class K<T> extends Base { y = 2; }, Anon = class {};\n" +
				"export interface IF<T> extends B, C { a: number; b(): void; }\n" +
				"interface EmptyIF {}\n" +
				"export const enum E { A = 1, B }\n" +
				"enum EmptyE {}\n" +
				"switch (x) { case 0: case 1: a(); b(); break; default: c(); }\n" +
				"switch (y) { default: }\n",
		},
		{
			name:     "specialized-jsx-containers-tsx",
			fileName: "/specialized.tsx",
			kind:     core.ScriptKindTSX,
			code: "const a = <Box<number> id=\"1\" /* c */ {...props} flag>text{1}<i></i><>frag{2}<span /></></Box>;\n" +
				"const b = <Empty></Empty>;\n" +
				"const c = <Self />;\n" +
				"const d = <></>;\n",
		},
		{
			name:     "specialized-signatures-and-expressions-ts",
			fileName: "/signatures.ts",
			kind:     core.ScriptKindTS,
			code: "export async function* gen<T>(a: T, b = 1): AsyncGenerator<T> { yield a; }\n" +
				"declare function decl(x: number): void;\n" +
				"const fe = async function* named<T>(x: T): AsyncGenerator<T> { yield x; };\n" +
				"const af = async <T>(a: T, b = 2): Promise<T> => a;\n" +
				"abstract class Svc {\n" +
				"  constructor(public x: number, y?: string) {}\n" +
				"  @dec async *m?<T>(a: T, b?: number): AsyncGenerator<T> { yield a; }\n" +
				"  get prop(): number { return 1; }\n" +
				"  set prop(v: number) {}\n" +
				"  abstract abs(x: number): void;\n" +
				"}\n" +
				"interface Callable {\n" +
				"  <T>(a: T, b?: number): T;\n" +
				"  new <T>(a: T): Svc;\n" +
				"  readonly opt?<T>(a: T): void;\n" +
				"}\n" +
				"type FnT = <T>(a: T, b: number) => T;\n" +
				"type CtorT = abstract new <T>(a: T) => Svc;\n" +
				"const expr = !(a?.b?.[0] ? (c || d && e + f) : g);\n",
		},
	}

	for _, file := range files {
		t.Run(file.name, func(t *testing.T) {
			sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
				FileName: tspath.RootedFilePathFromAbsolute(file.fileName),
				PathKey:  tspath.PathKey(file.fileName),
			}, file.code, file.kind)

			if tok, ok := PreviousTokenBefore(sourceFile, nil, 0); ok || tok != (SourceToken{}) {
				t.Fatalf("PreviousTokenBefore(nil) = %#v, %v, want zero, false", tok, ok)
			}
			if tok, ok := TokenBeforePosition(nil, 0); ok || tok != (SourceToken{}) {
				t.Fatalf("TokenBeforePosition(nil) = %#v, %v, want zero, false", tok, ok)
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

			for pos := -1; pos <= len(file.code)+1; pos++ {
				got, gotOK := TokenBeforePosition(sourceFile, pos)
				want, wantOK := previousTokenBeforeOracle(sourceFile, sourceFile.AsNode(), pos)
				if gotOK != wantOK || got != want {
					t.Fatalf("TokenBeforePosition(pos=%d) = (%#v, %v), want (%#v, %v)",
						pos, got, gotOK, want, wantOK)
				}
			}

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
						t.Fatalf("PreviousTokenBefore(kind=%v [%d,%d), pos=%d) = (%#v, %v), want (%#v, %v)",
							node.Kind, node.Pos(), node.End(), pos, got, gotOK, want, wantOK)
					}
				}
			}
		})
	}
}

func TestTokenBeforePositionLargeMultiStatementFile(t *testing.T) {
	var b strings.Builder
	b.WriteString("/** @typedef {number} Num */\n")
	for i := range 200 {
		fmt.Fprintf(&b, "const v%d = f(%d, /re%d/g, `t${%d}`);\n", i, i, i, i)
	}
	b.WriteString("function wide() {\n")
	for i := range 100 {
		fmt.Fprintf(&b, "  g(%d);\n", i)
	}
	b.WriteString("  const arr = [")
	for i := range 60 {
		if i > 0 {
			b.WriteString(", ")
		}
		if i%5 == 0 {
			continue
		}
		fmt.Fprintf(&b, "%d", i)
	}
	b.WriteString("];\n  const obj = {")
	for i := range 60 {
		if i > 0 {
			b.WriteString(", ")
		}
		fmt.Fprintf(&b, "k%d: %d", i, i)
	}
	b.WriteString("};\n  return [arr, obj];\n}\n")
	code := b.String()
	sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/large.js",
		PathKey:  "/large.js",
	}, code, core.ScriptKindJS)

	oracleTokens := TokensOfNode(sf, sf.AsNode())
	oracleAt := func(pos int) (SourceToken, bool) {
		var prev SourceToken
		found := false
		for _, tok := range oracleTokens {
			if tok.Start >= pos {
				break
			}
			if tok.End <= pos {
				prev = tok
				found = true
			}
		}
		return prev, found
	}

	// Probe around every token boundary (before start, inside, at end, after end)
	// plus file endpoints.
	probe := func(pos int) {
		got, gotOK := TokenBeforePosition(sf, pos)
		want, wantOK := oracleAt(pos)
		if gotOK != wantOK || got != want {
			t.Fatalf("TokenBeforePosition(pos=%d) = (%#v, %v), want (%#v, %v)", pos, got, gotOK, want, wantOK)
		}
	}
	probe(-1)
	probe(0)
	for _, tok := range oracleTokens {
		probe(tok.Start - 1)
		probe(tok.Start)
		if tok.Start+1 < tok.End {
			probe(tok.Start + 1)
		}
		probe(tok.End)
	}
	probe(len(code))
	probe(len(code) + 1)
}

func TestTokenSearchStateOverflowClearsAllPointersAndCapsPool(t *testing.T) {
	// Exercise the default ForEachChild fallback path via an unspecialized wide
	// node (HeritageClause with >64 and >1024 implemented interfaces).
	for _, tc := range []struct {
		name           string
		typeCount      int
		expectResetNil bool
	}{
		{name: "exceeds-default-64", typeCount: 80, expectResetNil: false},
		{name: "exceeds-max-pooled-1024", typeCount: 1100, expectResetNil: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var b strings.Builder
			b.WriteString("class Wide implements ")
			for i := range tc.typeCount {
				if i > 0 {
					b.WriteString(", ")
				}
				fmt.Fprintf(&b, "I%d", i)
			}
			b.WriteString(" {}\n")
			code := b.String()
			sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
				FileName: "/overflow.ts",
				PathKey:  "/overflow.ts",
			}, code, core.ScriptKindTS)
			heritage := sf.Statements.Nodes[0].AsClassDeclaration().HeritageClauses.Nodes[0]

			oracleTokens := TokensOfNode(sf, heritage)
			if len(oracleTokens) == 0 {
				t.Fatal("expected tokens in HeritageClause")
			}

			probePositions := []int{
				heritage.Pos(),
				oracleTokens[0].End,
				oracleTokens[len(oracleTokens)/2].Start,
				oracleTokens[len(oracleTokens)/2].End,
				oracleTokens[len(oracleTokens)-1].Start,
				oracleTokens[len(oracleTokens)-1].End,
				heritage.End() + 1,
			}
			oracleAt := func(pos int) (SourceToken, bool) {
				var prev SourceToken
				found := false
				for _, tok := range oracleTokens {
					if tok.Start >= pos {
						break
					}
					if tok.End <= pos {
						prev = tok
						found = true
					}
				}
				return prev, found
			}
			for _, pos := range probePositions {
				got, gotOK := PreviousTokenBefore(sf, heritage, pos)
				want, wantOK := oracleAt(pos)
				if gotOK != wantOK || got != want {
					t.Fatalf("PreviousTokenBefore(pos=%d) = (%#v, %v), want (%#v, %v)", pos, got, gotOK, want, wantOK)
				}
			}

			// Directly exercise tokenSearchState through an overflow + release cycle
			// and verify zero retained AST pointers and bounded pooled capacity.
			st := acquireTokenSearchState()
			got, ok := st.previousTokenBeforeNode(sf, heritage, heritage.End())
			want := oracleTokens[len(oracleTokens)-1]
			if !ok || got != want {
				t.Fatalf("previousTokenBeforeNode(end) = (%#v, %v), want (%#v, true)", got, ok, want)
			}
			backingBeforeRelease := st.children[:cap(st.children)]
			releaseTokenSearchState(st)

			for idx, ptr := range backingBeforeRelease {
				if ptr != nil {
					t.Fatalf("slot %d retained non-nil *ast.Node pointer after release", idx)
				}
			}
			if tc.expectResetNil {
				if st.children != nil {
					t.Fatalf("expected oversized children slice (cap=%d) to be reset to nil", cap(st.children))
				}
			} else if cap(st.children) > maxPooledTokenSearchChildren {
				t.Fatalf("pooled children cap = %d, want <= %d", cap(st.children), maxPooledTokenSearchChildren)
			}
			if len(st.children) != 0 || st.maxChildren != 0 {
				t.Fatalf("state not reset after release: len=%d maxChildren=%d", len(st.children), st.maxChildren)
			}
		})
	}

	// Verify specialized CallExpression and FunctionDeclaration with 1,100 items
	// never touch st.children.
	t.Run("specialized-wide-call-uses-zero-scratch-children", func(t *testing.T) {
		var b strings.Builder
		b.WriteString("call(")
		for i := range 1100 {
			if i > 0 {
				b.WriteString(", ")
			}
			fmt.Fprintf(&b, "a%d", i)
		}
		b.WriteString(");\n")
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/wide-call.ts",
			PathKey:  "/wide-call.ts",
		}, b.String(), core.ScriptKindTS)
		callExpr := sf.Statements.Nodes[0].AsExpressionStatement().Expression

		st := acquireTokenSearchState()
		got, ok := st.previousTokenBeforeNode(sf, callExpr, callExpr.End()-1)
		if !ok || got.Text != "a1099" {
			t.Fatalf("previousTokenBeforeNode(wide call) = (%#v, %v), want a1099", got, ok)
		}
		if st.maxChildren != 0 {
			t.Fatalf("specialized wide CallExpression used st.maxChildren=%d, want 0", st.maxChildren)
		}
		releaseTokenSearchState(st)
	})

	t.Run("specialized-wide-function-uses-zero-scratch-children", func(t *testing.T) {
		var b strings.Builder
		b.WriteString("function wide(")
		for i := range 1100 {
			if i > 0 {
				b.WriteString(", ")
			}
			fmt.Fprintf(&b, "p%d = %d", i, i)
		}
		b.WriteString(") {}\n")
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/wide-fn.ts",
			PathKey:  "/wide-fn.ts",
		}, b.String(), core.ScriptKindTS)
		fnDecl := sf.Statements.Nodes[0]

		st := acquireTokenSearchState()
		got, ok := st.previousTokenBeforeNode(sf, fnDecl, fnDecl.AsFunctionDeclaration().Body.Pos())
		if !ok || got.Text != ")" {
			t.Fatalf("previousTokenBeforeNode(wide fn) = (%#v, %v), want ')'", got, ok)
		}
		if st.maxChildren != 0 {
			t.Fatalf("specialized wide FunctionDeclaration used st.maxChildren=%d, want 0", st.maxChildren)
		}
		releaseTokenSearchState(st)
	})
}

func TestTokenBeforeNodeMatchesTokenBeforePositionExhaustive(t *testing.T) {
	files := []struct {
		name     string
		fileName string
		kind     core.ScriptKind
		code     string
	}{
		{
			name:     "ts-expressions-and-signatures",
			fileName: "/exprs.ts",
			kind:     core.ScriptKindTS,
			code: "/* lead */ const ok = 0 === x || (1 === x && !(a?.b?.[0] ? c : d));\n" +
				"const rx = /a+b/giu; const tpl = `a${1}b${2}c`;\n" +
				"function f<T>(p0 = 0 === x, p1 = /* c */ 1 === x): T { return p0 as T; }\n" +
				"const holes = [ , /* empty */ , rx ];\n" +
				"if (cond) { return call(tpl, holes); } else ;\n",
		},
		{
			name:     "tsx-jsx-and-fragments",
			fileName: "/view.tsx",
			kind:     core.ScriptKindTSX,
			code:     "const v = <div title=\"hi\">/* text */   <span>{a + 1}</span>   <>frag</></div>;\n",
		},
		{
			name:     "js-jsdoc-reparsed",
			fileName: "/jsdoc.js",
			kind:     core.ScriptKindJS,
			code: "/** @typedef {{ a: number }} T */\n" +
				"/** @overload\n * @param {string} x\n * @returns {string}\n */\n" +
				"/** @param {T} x */\n" +
				"function f(x) { /** @type {number} */ this.val = 1; return x; }\n",
		},
		{
			name:     "syntax-recovery",
			fileName: "/recovery.ts",
			kind:     core.ScriptKindTS,
			code:     "function broken( { const x = ; if (a) else return /re/g; const arr = [ , , ]; }\n",
		},
	}

	if tok, ok := TokenBeforeNode(nil, nil); ok || tok != (SourceToken{}) {
		t.Fatalf("TokenBeforeNode(nil, nil) = (%#v, %v), want zero, false", tok, ok)
	}

	for _, file := range files {
		for _, bind := range []bool{true, false} {
			mode := "unbound"
			if bind {
				mode = "bound"
			}
			t.Run(file.name+"/"+mode, func(t *testing.T) {
				sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
					FileName: tspath.RootedFilePathFromAbsolute(file.fileName),
					PathKey:  tspath.PathKey(file.fileName),
				}, file.code, file.kind)
				if bind {
					binder.BindSourceFile(sf)
				}
				if tok, ok := TokenBeforeNode(sf, nil); ok || tok != (SourceToken{}) {
					t.Fatalf("TokenBeforeNode(sf, nil) = (%#v, %v), want zero, false", tok, ok)
				}

				var visit func(*ast.Node) bool
				visit = func(node *ast.Node) bool {
					got, gotOK := TokenBeforeNode(sf, node)
					want, wantOK := TokenBeforePosition(sf, TrimNodeTextRange(sf, node).Pos())
					if gotOK != wantOK || got != want {
						t.Fatalf("%s TokenBeforeNode(kind=%v [%d,%d)) = (%#v, %v), want (%#v, %v)",
							mode, node.Kind, node.Pos(), node.End(), got, gotOK, want, wantOK)
					}
					node.ForEachChild(visit)
					return false
				}
				visit(sf.AsNode())
			})
		}
	}
}

func TestTokenLookupsLongBinaryChainAndWideParametersLinear(t *testing.T) {
	const count = 4096
	for _, shape := range []string{"logical-or-chain", "parameter-defaults"} {
		t.Run(shape, func(t *testing.T) {
			var b strings.Builder
			if shape == "logical-or-chain" {
				b.WriteString("const ok = ")
				for i := range count {
					if i > 0 {
						b.WriteString(" || ")
					}
					fmt.Fprintf(&b, "%d === x", i)
				}
				b.WriteString(";")
			} else {
				b.WriteString("function f(")
				for i := range count {
					if i > 0 {
						b.WriteString(", ")
					}
					fmt.Fprintf(&b, "p%d = %d === x", i, i)
				}
				b.WriteString(") {}")
			}
			code := b.String()
			sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
				FileName: "/chain-or-params.js",
				PathKey:  "/chain-or-params.js",
			}, code, core.ScriptKindJS)
			binder.BindSourceFile(sf)

			var targets []*ast.Node
			var visit func(*ast.Node) bool
			visit = func(node *ast.Node) bool {
				if node.Kind == ast.KindBinaryExpression &&
					node.AsBinaryExpression().OperatorToken.Kind == ast.KindEqualsEqualsEqualsToken {
					targets = append(targets, node)
				}
				node.ForEachChild(visit)
				return false
			}
			visit(sf.AsNode())
			if len(targets) != count {
				t.Fatalf("collected %d comparisons, want %d", len(targets), count)
			}

			positions := make([]int, len(targets))
			for i, target := range targets {
				positions[i] = TrimNodeTextRange(sf, target).Pos()
			}

			// Measure steady-state TokenBeforePosition directly (from root).
			runtime.GC()
			if _, ok := TokenBeforePosition(sf, positions[0]); !ok {
				t.Fatal("warmup TokenBeforePosition failed")
			}
			var beforePos, afterPos runtime.MemStats
			runtime.ReadMemStats(&beforePos)
			for i, pos := range positions {
				tok, ok := TokenBeforePosition(sf, pos)
				wantText := "="
				if shape == "logical-or-chain" && i > 0 {
					wantText = "||"
				}
				if !ok || tok.Text != wantText {
					t.Fatalf("TokenBeforePosition[%d] = (%#v, %v), want %q", i, tok, ok, wantText)
				}
			}
			runtime.ReadMemStats(&afterPos)
			posDelta := afterPos.TotalAlloc - beforePos.TotalAlloc

			// Measure steady-state TokenBeforeNode (climbing from node.Parent).
			runtime.GC()
			if _, ok := TokenBeforeNode(sf, targets[0]); !ok {
				t.Fatal("warmup TokenBeforeNode failed")
			}
			var beforeNode, afterNode runtime.MemStats
			runtime.ReadMemStats(&beforeNode)
			for i, target := range targets {
				tok, ok := TokenBeforeNode(sf, target)
				wantText := "="
				if shape == "logical-or-chain" && i > 0 {
					wantText = "||"
				}
				if !ok || tok.Text != wantText {
					t.Fatalf("TokenBeforeNode[%d] = (%#v, %v), want %q", i, tok, ok, wantText)
				}
			}
			runtime.ReadMemStats(&afterNode)
			nodeDelta := afterNode.TotalAlloc - beforeNode.TotalAlloc

			t.Logf("%s (%d lookups): TokenBeforePosition TotalAlloc=%d B, TokenBeforeNode TotalAlloc=%d B",
				shape, count, posDelta, nodeDelta)

			if !isRaceBuild() {
				if posDelta > 16*1024 {
					t.Fatalf("TokenBeforePosition allocated %d B, want <= 16 KiB", posDelta)
				}
				if nodeDelta > 16*1024 {
					t.Fatalf("TokenBeforeNode allocated %d B, want <= 16 KiB", nodeDelta)
				}
			} else {
				if posDelta > 16*1024*1024 {
					t.Fatalf("TokenBeforePosition allocated %d B under -race, want <= 16 MiB", posDelta)
				}
				if nodeDelta > 16*1024*1024 {
					t.Fatalf("TokenBeforeNode allocated %d B under -race, want <= 16 MiB", nodeDelta)
				}
			}
		})
	}
}

func TestTokenBeforePositionWideJSXLinear(t *testing.T) {
	const siblingCount = 4096
	code := "const x = <div>" + strings.Repeat("<i></i>", siblingCount) + "</div>;"
	sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/wide-jsx.tsx",
		PathKey:  "/wide-jsx.tsx",
	}, code, core.ScriptKindTSX)

	// Collect the `>` positions of every opening and closing `<i>` / `</i>` tag
	// to exercise TokenBeforePosition directly from SourceFile root.
	gtPositions := make([]int, 0, siblingCount*2)
	prefix := len("const x = <div>")
	for i := range siblingCount {
		base := prefix + i*len("<i></i>")
		gtPositions = append(gtPositions, base+2, base+6)
	}

	// Run GC before warming the pool so the measured loop tests steady-state
	// lookups without cold pool creation noise.
	runtime.GC()
	if tok, ok := TokenBeforePosition(sf, gtPositions[0]); !ok || tok.Text != "i" {
		t.Fatalf("warmup TokenBeforePosition = (%#v, %v), want 'i'", tok, ok)
	}

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for _, pos := range gtPositions {
		tok, ok := TokenBeforePosition(sf, pos)
		if !ok || tok.Kind != ast.KindIdentifier || tok.Text != "i" || tok.End != pos {
			t.Fatalf("TokenBeforePosition(%d) = (%#v, %v), want identifier 'i' ending at %d", pos, tok, ok, pos)
		}
	}
	runtime.ReadMemStats(&after)
	delta := after.TotalAlloc - before.TotalAlloc
	t.Logf("4096-sibling wide JSX (%d TokenBeforePosition lookups): TotalAlloc delta=%d B", len(gtPositions), delta)
	// Without binary search on JsxElement.Children this allocated ~420 MiB;
	// with O(log W) binary search steady-state lookups allocate 0 B (and stay
	// linear even under -race where sync.Pool drops ~25% of Puts).
	if !isRaceBuild() && delta > 16*1024 {
		t.Fatalf("wide JSX TokenBeforePosition allocated %d B, want <= 16 KiB", delta)
	}
	if delta > 16*1024*1024 {
		t.Fatalf("wide JSX TokenBeforePosition allocated %d B under -race, want <= 16 MiB", delta)
	}
}

func TestTokenLookupsConcurrent(t *testing.T) {
	code := strings.Repeat("if (cond) { return compute(a + b, /re/g, `${x}`); }\n", 40)
	sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/concurrent.ts",
		PathKey:  "/concurrent.ts",
	}, code, core.ScriptKindTS)
	oracleTokens := TokensOfNode(sf, sf.AsNode())

	var wg sync.WaitGroup
	for worker := range 8 {
		wg.Add(1)
		go func(offset int) {
			defer wg.Done()
			for i := offset; i < len(oracleTokens); i += 8 {
				pos := oracleTokens[i].End
				got, ok := TokenBeforePosition(sf, pos)
				if !ok || got != oracleTokens[i] {
					t.Errorf("TokenBeforePosition(%d) = (%#v, %v), want (%#v, true)", pos, got, ok, oracleTokens[i])
					return
				}
			}
		}(worker)
	}
	wg.Wait()
}

// isRaceBuild reports whether this test binary was built with -race. Under
// -race, Go's sync.Pool deliberately discards ~25% of Put calls, which causes
// occasional pool-miss allocations even when the steady-state lookup itself
// performs zero allocations.
func isRaceBuild() bool {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return false
	}
	for _, setting := range info.Settings {
		if setting.Key == "-race" && setting.Value == "true" {
			return true
		}
	}
	return false
}

func TestTokenLookupsZeroAllocs(t *testing.T) {
	code := strings.Repeat("if (cond) { return compute(a + b, /re/g, `${x}`); }\n", 20)
	sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/allocs.ts",
		PathKey:  "/allocs.ts",
	}, code, core.ScriptKindTS)
	stmt := sourceFile.Statements.Nodes[len(sourceFile.Statements.Nodes)/2]

	// Warm the shared scanner/search pool once.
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
	if !isRaceBuild() && allocs != 0 {
		t.Fatalf("warm token lookups allocated %.2f objects/op, want 0", allocs)
	}
	if allocs > 8 {
		t.Fatalf("warm token lookups under -race allocated %.2f objects/op, want <= 8", allocs)
	}
}

func TestPreviousTokenBeforeFreshLargeFileZeroAllocs(t *testing.T) {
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
		got2, gotOK2 := TokenBeforePosition(target.sf, len(code))
		if !gotOK2 || got2.Text != ";" {
			panic("unexpected TokenBeforePosition result")
		}
	})
	if !isRaceBuild() && allocs != 0 {
		t.Fatalf("fresh 1,000-call file lookup allocated %.1f objects/op, want 0", allocs)
	}
	if allocs > 16 {
		t.Fatalf("fresh 1,000-call file lookup under -race allocated %.1f objects/op, want <= 16", allocs)
	}
}

func BenchmarkPreviousTokenBefore(b *testing.B) {
	b.Run("block-mid-lookup", func(b *testing.B) {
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

		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			if _, ok := PreviousTokenBefore(sourceFile, fnBody, queryPos); !ok {
				b.Fatal("expected token")
			}
		}
	})

	b.Run("token-before-position-1000-stmts", func(b *testing.B) {
		var src strings.Builder
		for i := range 1000 {
			fmt.Fprintf(&src, "const item_%d = compute(a + b, /re%d/g, `v${%d}`);\n", i, i, i)
		}
		code := src.String()
		sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/bench-root.ts",
			PathKey:  "/bench-root.ts",
		}, code, core.ScriptKindTS)
		midStmt := sourceFile.Statements.Nodes[500]
		queryPos := midStmt.Pos()

		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			if _, ok := TokenBeforePosition(sourceFile, queryPos); !ok {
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
