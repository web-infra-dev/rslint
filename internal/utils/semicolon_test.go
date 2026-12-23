package utils

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
)

func parseAutofixTestFile(code string, kind core.ScriptKind) *ast.SourceFile {
	var opts ast.SourceFileParseOptions
	switch kind {
	case core.ScriptKindJS:
		opts = ast.SourceFileParseOptions{FileName: "/autofix.js", PathKey: "/autofix.js"}
	case core.ScriptKindTSX:
		opts = ast.SourceFileParseOptions{FileName: "/autofix.tsx", PathKey: "/autofix.tsx"}
	default:
		opts = ast.SourceFileParseOptions{FileName: "/autofix.ts", PathKey: "/autofix.ts"}
	}
	return parser.ParseSourceFile(opts, code, kind)
}

func findFirstNodeWithText(t *testing.T, sf *ast.SourceFile, target string) *ast.Node {
	t.Helper()
	var found *ast.Node
	var visit func(*ast.Node) bool
	visit = func(node *ast.Node) bool {
		if node.Kind != ast.KindExpressionStatement {
			r := TrimNodeTextRange(sf, node)
			if r.Pos() <= r.End() && sf.Text()[r.Pos():r.End()] == target {
				found = node
				return true
			}
		}
		return node.ForEachChild(visit)
	}
	sf.AsNode().ForEachChild(visit)
	if found == nil {
		t.Fatalf("node %q not found in %q", target, sf.Text())
	}
	return found
}

func TestStartsWithSemicolonHazard(t *testing.T) {
	for _, tt := range []struct {
		text string
		want bool
	}{
		{"(x)", true},
		{"[0]", true},
		{"`tpl`", true},
		{"/re/", true},
		{"+1", true},
		{"-1", true},
		{"*2", true},
		{",x", true},
		{".5", true},
		{"<T>x", true},
		{"/* comment */ (x)", true},
		{"// line\n[0]", true},
		{"  +x", true},
		{"++x", false},
		{"--x", false},
		{"/* comment */ foo", false},
		{"// only comment", false},
		{"foo", false},
		{";", false},
		{"}", false},
		{"", false},
		{"   ", false},
	} {
		if got := StartsWithSemicolonHazard(tt.text); got != tt.want {
			t.Errorf("StartsWithSemicolonHazard(%q) = %v, want %v", tt.text, got, tt.want)
		}
	}
}

func TestNeedsSemicolonBeforeASI(t *testing.T) {
	for _, tt := range []struct {
		name        string
		code        string
		kind        core.ScriptKind
		target      string
		replacement string
		want        bool
	}{
		{"identifier before array", "foo\nbar()", core.ScriptKindJS, "bar()", "[1]", true},
		{"call before paren", "foo()\nbar()", core.ScriptKindJS, "bar()", "(1)", true},
		{"function expression before paren", "const f = function() {}\nbar()", core.ScriptKindJS, "bar()", "(1)", true},
		{"class expression before array", "const C = class {}\nbar()", core.ScriptKindJS, "bar()", "[1]", true},
		{"object literal before template", "x = {}\nbar()", core.ScriptKindJS, "bar()", "`a`", true},
		{"arrow function empty block before paren", "const f = () => {}\nbar()", core.ScriptKindJS, "bar()", "(1)", false},
		{"arrow function non-empty return block before array", "const f = () => { return 1 }\nbar()", core.ScriptKindJS, "bar()", "[1]", true},
		{"arrow function non-empty body before paren", "const f = () => { work() }\nbar()", core.ScriptKindJS, "bar()", "(1)", true},
		{"arrow function block before comma", "const f = () => {}\nbar()", core.ScriptKindJS, "bar()", ",1", true},
		{"postfix ++ before array", "a++\nbar()", core.ScriptKindJS, "bar()", "[1]", false},
		{"postfix -- before paren", "a--\nbar()", core.ScriptKindJS, "bar()", "(1)", false},
		{"postfix ++ before binary plus", "a++\nbar()", core.ScriptKindJS, "bar()", "+1", true},
		{"postfix -- before binary minus", "a--\nbar()", core.ScriptKindJS, "bar()", "-1", true},
		{"postfix ++ before regex", "a++\nbar()", core.ScriptKindJS, "bar()", "/re/", true},
		{"postfix ++ before less-than", "a++\nbar()", core.ScriptKindJS, "bar()", "<T>x", true},
		{"prefix ++ replacement is safe", "foo\nbar()", core.ScriptKindJS, "bar()", "++x", false},
		{"prefix -- replacement is safe", "foo\nbar()", core.ScriptKindJS, "bar()", "--x", false},
		{"bare return before array", "function f() {\nreturn\nbar()\n}", core.ScriptKindJS, "bar()", "[1]", false},
		{"return with value before array", "function f() {\nreturn x\nbar()\n}", core.ScriptKindJS, "bar()", "[1]", true},
		{"bare yield before array", "function* f() {\nyield\nbar()\n}", core.ScriptKindJS, "bar()", "[1]", false},
		{"do-while before array", "do {}\nwhile (a)\nbar()", core.ScriptKindJS, "bar()", "[1]", false},
		{"labeled break before array", "foo: break foo\nbar()", core.ScriptKindJS, "bar()", "[1]", false},
		{"import declaration before array", "import x from 'y'\nbar()", core.ScriptKindJS, "bar()", "[1]", false},
		{"uninitialized var before array", "var x\nbar()", core.ScriptKindJS, "bar()", "[1]", false},
		{"uninitialized typed let before array", "let x: Foo\nbar()", core.ScriptKindTS, "bar()", "[1]", false},
		{"property named return before array", "x = this.return\nbar()", core.ScriptKindJS, "bar()", "[1]", true},
		{"embedded if body excluded", "if (ready)\nbar()", core.ScriptKindJS, "bar()", "(1)", false},
		{"parenthesized target excluded", "foo\n(bar())", core.ScriptKindJS, "bar()", "(1)", false},
		{"same-line after explicit semicolon", "foo(); bar()", core.ScriptKindJS, "bar()", "[1]", false},
		{"TS instantiation expression", "value<string>\nbar()", core.ScriptKindTS, "bar()", "(1)", true},
		{"TS new expression with type args", "new Foo<string>\nbar()", core.ScriptKindTS, "bar()", "(1)", true},
		{"TS non-null assertion", "value!\nbar()", core.ScriptKindTS, "bar()", "(1)", true},
		{"TS generic type alias", "type Box = List<string>\nbar()", core.ScriptKindTS, "bar()", "(1)", false},
		{"TS as type literal before binary plus", "foo as { a: number }\nbar()", core.ScriptKindTS, "bar()", "+x", true},
		{"TS satisfies type literal before regex", "foo satisfies { a: number }\nbar()", core.ScriptKindTS, "bar()", "/re/", true},
		{"TS as type literal before paren", "foo as { a: number }\nbar()", core.ScriptKindTS, "bar()", "(x)", false},
		{"TS as type literal before bracket", "foo as { a: number }\nbar()", core.ScriptKindTS, "bar()", "[0]", true},
		{"JSX self-closing before paren", "<Foo />\nbar()", core.ScriptKindTSX, "bar()", "({})", true},
		{"JSX element before paren", "<Foo></Foo>\nbar()", core.ScriptKindTSX, "bar()", "({})", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			sf := parseAutofixTestFile(tt.code, tt.kind)
			node := findFirstNodeWithText(t, sf, tt.target)
			if got := NeedsSemicolonBefore(sf, node, tt.replacement); got != tt.want {
				t.Errorf("NeedsSemicolonBefore(%q, %q) = %v, want %v", tt.code, tt.replacement, got, tt.want)
			}
		})
	}
}

func TestNeedsSemicolonAfterSameLineAndCrossLine(t *testing.T) {
	for _, tt := range []struct {
		code         string
		callWant     bool
		binaryWant   bool
		sameLineWant bool
	}{
		{"value++", false, true, true},
		{"var value = {}", true, true, true},
		{"export default value", true, true, true},
		{"function f() { return", false, false, true},
		{"function f() { return x", true, true, true},
		{"function f() { throw value", true, true, true},
		{"do {} while (ready)", false, false, true},
		{"while (ready) { break", false, false, true},
		{"while (ready) { continue", false, false, true},
		{"outer: while (ready) { break outer", false, false, true},
		{"debugger", false, false, true},
		{"while (ready) {}", false, false, false},
		{"function f() {}", false, false, false},
		{"value++;", false, false, false},
	} {
		sf := parseAutofixTestFile(tt.code, core.ScriptKindJS)
		last, ok := TokenBeforePosition(sf, len(tt.code))
		if !ok {
			t.Fatalf("missing last token in %q", tt.code)
		}
		for _, following := range []string{"[0]", "(value)", "`tpl`"} {
			if got := NeedsSemicolonAfter(sf, last, following, false); got != tt.callWant {
				t.Errorf("NeedsSemicolonAfter(%q, %q, false) = %v, want %v", tt.code, following, got, tt.callWant)
			}
		}
		for _, following := range []string{"/re/", "+1", "-1", "<T>x"} {
			if got := NeedsSemicolonAfter(sf, last, following, false); got != tt.binaryWant {
				t.Errorf("NeedsSemicolonAfter(%q, %q, false) = %v, want %v", tt.code, following, got, tt.binaryWant)
			}
		}
		if got := NeedsSemicolonAfter(sf, last, "value", true); got != tt.sameLineWant {
			t.Errorf("NeedsSemicolonAfter(%q, \"value\", true) = %v, want %v", tt.code, got, tt.sameLineWant)
		}
		if NeedsSemicolonAfter(sf, last, "value", false) {
			t.Errorf("NeedsSemicolonAfter(%q, \"value\", false) = true, want false", tt.code)
		}
		for _, following := range []string{"", ";", "}", "  ;", "/* c */ }"} {
			for _, sameLine := range []bool{false, true} {
				if NeedsSemicolonAfter(sf, last, following, sameLine) {
					t.Errorf("NeedsSemicolonAfter(%q, %q, %v) = true, want false", tt.code, following, sameLine)
				}
			}
		}
	}
}

func TestNeedsSemicolonAfterReplacement(t *testing.T) {
	for _, tt := range []struct {
		name   string
		code   string
		target string
		want   bool
	}{
		{"postfix update before array on next line", "a = b++\n[0]", "a = b++", true},
		{"arrow before paren on next line", "a = () => {}\n(x)()", "a = () => {}", true},
		{"arrow before regex on next line", "a = () => {}\n/re/.test(s)", "a = () => {}", true},
		{"arrow before unary plus", "a = () => {}\n+x", "a = () => {}", true},
		{"arrow before leading-dot decimal", "a = () => {}\n.5", "a = () => {}", true},
		{"arrow before jsx/less-than", "a = () => {}\n<Widget />", "a = () => {}", true},
		{"before prefix ++ on next line", "a = 1\n++x", "a = 1", false},
		{"before prefix -- on next line", "a = 1\n--x", "a = 1", false},
		{"explicit semicolon", "a = b++;\n[0]", "a = b++", false},
		{"parenthesized assignment", "(a = b++)\n[0]", "a = b++", false},
		{"identifier on next line", "a = b++\nfoo()", "a = b++", false},
		{"end of block", "{ a = b++ }", "a = b++", false},
		{"end of file", "a = b++", "a = b++", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			sf := parseAutofixTestFile(tt.code, core.ScriptKindTSX)
			target := findFirstNodeWithText(t, sf, tt.target)
			if got := NeedsSemicolonAfterReplacement(sf, target); got != tt.want {
				t.Errorf("NeedsSemicolonAfterReplacement(%q) = %v, want %v", tt.code, got, tt.want)
			}
		})
	}
}

func TestNeedsSemicolonAfterSameLineTypeScriptAndDeclarations(t *testing.T) {
	for _, tt := range []struct {
		code string
		want bool
	}{
		{"var x: { a: 1 }", true},
		{"var x: Foo<Bar>", true},
		{"type T = { a: 1 }", true},
		{"type T = Foo<Bar>", true},
		{"export { a }", true},
		{"import x from 'y' with { type: 'json' }", true},
		{"declare function f(): { a: 1 }", true},
		{"declare function f(): Foo<Bar>", true},
		{"value!", true},
		{"value<string>", true},
		{"function f() {}", false},
		{"class C {}", false},
		{"interface I {}", false},
		{"enum E {}", false},
		{"namespace N {}", false},
		{"if (c) {}", false},
		{"switch (x) {}", false},
		{"try {} catch {}", false},
	} {
		t.Run(tt.code, func(t *testing.T) {
			sf := parseAutofixTestFile(tt.code, core.ScriptKindTS)
			last, ok := TokenBeforePosition(sf, len(tt.code))
			if !ok {
				t.Fatalf("missing last token in %q", tt.code)
			}
			if got := NeedsSemicolonAfter(sf, last, "bar()", true); got != tt.want {
				t.Errorf("NeedsSemicolonAfter(%q, \"bar()\", true) = %v, want %v", tt.code, got, tt.want)
			}
		})
	}
}

func TestNeedsSemicolonAfterCrossLineLeadingComma(t *testing.T) {
	for _, tt := range []struct {
		code string
		want bool
	}{
		{"let x", true},
		{"let x: Foo", true},
		{"let x: { a: 1 }", true},
		{"let x: Foo<Bar>", true},
		{"const f = () => {}", true},
		{"function* g() { yield", true},
		{"function f() { return", false},
		{"for (;;) { break", false},
		{"type T = Foo<Bar>", false},
		{"function f() {}", false},
	} {
		t.Run(tt.code, func(t *testing.T) {
			sf := parseAutofixTestFile(tt.code, core.ScriptKindTS)
			last, ok := TokenBeforePosition(sf, len(tt.code))
			if !ok {
				t.Fatalf("missing last token in %q", tt.code)
			}
			if got := NeedsSemicolonAfter(sf, last, ", y", false); got != tt.want {
				t.Errorf("NeedsSemicolonAfter(%q, \", y\", false) = %v, want %v", tt.code, got, tt.want)
			}
		})
	}
}
