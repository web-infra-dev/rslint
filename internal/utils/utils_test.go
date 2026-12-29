package utils

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/jsnum"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/tsoptions"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/cachedvfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
)

func TestIsStrictCompilerOptionEnabled(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		strict core.Tristate
		option core.Tristate
		want   bool
	}{
		{"both omitted", core.TSUnknown, core.TSUnknown, true},
		{"strict omitted, option enabled", core.TSUnknown, core.TSTrue, true},
		{"strict omitted, option disabled", core.TSUnknown, core.TSFalse, false},
		{"strict enabled, option omitted", core.TSTrue, core.TSUnknown, true},
		{"both enabled", core.TSTrue, core.TSTrue, true},
		{"strict enabled, option disabled", core.TSTrue, core.TSFalse, false},
		{"strict disabled, option omitted", core.TSFalse, core.TSUnknown, false},
		{"strict disabled, option enabled", core.TSFalse, core.TSTrue, true},
		{"both disabled", core.TSFalse, core.TSFalse, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			options := &core.CompilerOptions{Strict: tt.strict}
			if got := IsStrictCompilerOptionEnabled(options, tt.option); got != tt.want {
				t.Errorf("IsStrictCompilerOptionEnabled() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestExtractRegexPatternAndFlags(t *testing.T) {
	tests := []struct {
		input   string
		pattern string
		flags   string
	}{
		{`/abc/`, `abc`, ``},
		{`/abc/gi`, `abc`, `gi`},
		{`/abc/v`, `abc`, `v`},
		{`/a\/b/`, `a\/b`, ``},
		{`//`, ``, ``},
		{"/abc/gi" + "ms", "abc", "gi" + "ms"},
		{``, ``, ``},
		{`x`, ``, ``},
	}
	for _, tt := range tests {
		p, f := ExtractRegexPatternAndFlags(tt.input)
		if p != tt.pattern || f != tt.flags {
			t.Errorf("ExtractRegexPatternAndFlags(%q) = (%q, %q), want (%q, %q)", tt.input, p, f, tt.pattern, tt.flags)
		}
	}
}

func TestRegExpLiteralStringValueCanonicalizesFlags(t *testing.T) {
	if got := RegExpLiteralStringValue(`/a/mi`); got != `/a/im` {
		t.Fatalf("RegExpLiteralStringValue() = %q, want %q", got, `/a/im`)
	}
}

func TestIsSameReferenceNumericLiteralUsesJavaScriptValue(t *testing.T) {
	sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/test.ts",
		PathKey:  "/test.ts",
	}, `0x10000000000000801; 18446744073709552000;`, core.ScriptKindTS)

	left := findNodeWithText(t, sourceFile, `0x10000000000000801`)
	right := findNodeWithText(t, sourceFile, `18446744073709552000`)
	if !IsSameReference(left, right, false) {
		t.Fatal("IsSameReference() = false, want equal JavaScript Number values")
	}
}

func TestIsDefaultValueInDestructuringAssignment(t *testing.T) {
	t.Parallel()

	if IsDefaultValueInDestructuringAssignment(nil) {
		t.Fatal("IsDefaultValueInDestructuringAssignment(nil) = true, want false")
	}

	tests := []struct {
		name     string
		code     string
		nodeText string
		want     bool
	}{
		{
			name:     "direct array default",
			code:     `[a = a || b] = array`,
			nodeText: `a = a || b`,
			want:     true,
		},
		{
			name:     "array default inside rest pattern",
			code:     `[...[a = a || b]] = array`,
			nodeText: `a = a || b`,
			want:     true,
		},
		{
			name:     "array default inside nested rest patterns",
			code:     `[...[...[a = a || b]]] = array`,
			nodeText: `a = a || b`,
			want:     true,
		},
		{
			name:     "nested object and array default",
			code:     `({ x: [...[a = a || b]] } = object)`,
			nodeText: `a = a || b`,
			want:     true,
		},
		{
			name:     "array rest containing object pattern",
			code:     `[...{ x: a = a || b }] = array`,
			nodeText: `a = a || b`,
			want:     true,
		},
		{
			name:     "object shorthand default is not a binary expression",
			code:     `({ a = a || b } = object)`,
			nodeText: `a = a || b`,
			want:     false,
		},
		{
			name:     "for-of rest pattern",
			code:     `for ([...[a = a || b]] of arrays) {}`,
			nodeText: `a = a || b`,
			want:     true,
		},
		{
			name:     "for-in rest pattern",
			code:     `for ([...[a = a || b]] in objects) {}`,
			nodeText: `a = a || b`,
			want:     true,
		},
		{
			name:     "for-of object pattern",
			code:     `for ({ x: a = a || b } of objects) {}`,
			nodeText: `a = a || b`,
			want:     true,
		},
		{
			name:     "for-in object pattern",
			code:     `for ({ x: a = a || b } in objects) {}`,
			nodeText: `a = a || b`,
			want:     true,
		},
		{
			name:     "ordinary assignment",
			code:     `a = a || b`,
			nodeText: `a = a || b`,
			want:     false,
		},
		{
			name:     "compound assignment",
			code:     `[a += a || b] = array`,
			nodeText: `a += a || b`,
			want:     false,
		},
		{
			name:     "assignment in default right-hand side",
			code:     `[x = (a = a || b)] = array`,
			nodeText: `a = a || b`,
			want:     false,
		},
		{
			name:     "assignment in computed element",
			code:     `[object[a = a || b] = value] = array`,
			nodeText: `a = a || b`,
			want:     false,
		},
		{
			name:     "assignment in computed property",
			code:     `({ [a = a || b]: value } = object)`,
			nodeText: `a = a || b`,
			want:     false,
		},
		{
			name:     "array expression rather than assignment target",
			code:     `consume([a = a || b])`,
			nodeText: `a = a || b`,
			want:     false,
		},
		{
			name:     "type wrapper keeps ordinary assignment an expression",
			code:     `[(a = a || b) as any] = array`,
			nodeText: `a = a || b`,
			want:     false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
				FileName: "/test.ts",
				PathKey:  "/test.ts",
			}, tt.code, core.ScriptKindTS)
			node := findNodeWithText(t, sourceFile, tt.nodeText)
			if got := IsDefaultValueInDestructuringAssignment(node); got != tt.want {
				t.Errorf("IsDefaultValueInDestructuringAssignment(%q) = %v, want %v", tt.nodeText, got, tt.want)
			}
		})
	}
}

func TestIsESTreeLiteralKind(t *testing.T) {
	literals := []ast.Kind{
		ast.KindStringLiteral,
		ast.KindNumericLiteral,
		ast.KindBigIntLiteral,
		ast.KindRegularExpressionLiteral,
		ast.KindTrueKeyword,
		ast.KindFalseKeyword,
		ast.KindNullKeyword,
	}
	for _, kind := range literals {
		if !IsESTreeLiteralKind(kind) {
			t.Errorf("IsESTreeLiteralKind(%v) = false, want true", kind)
		}
	}
	for _, kind := range []ast.Kind{ast.KindIdentifier, ast.KindNoSubstitutionTemplateLiteral, ast.KindTemplateExpression} {
		if IsESTreeLiteralKind(kind) {
			t.Errorf("IsESTreeLiteralKind(%v) = true, want false", kind)
		}
	}
}

func TestHasCommentInsideNode(t *testing.T) {
	source := "const a = \"https://example.com/*x*/\";\n" +
		"const b = /\\/\\//;\n" +
		"const c = `// raw`;\n" +
		"const d = 1 /* keep */ + 2;\n"
	sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/test.ts",
		PathKey:  "/test.ts",
	}, source, core.ScriptKindTS)

	tests := []struct {
		name string
		text string
		want bool
	}{
		{name: "string containing comment-like text", text: "\"https://example.com/*x*/\"", want: false},
		{name: "regex containing slash text", text: "/\\/\\//", want: false},
		{name: "template containing line-comment text", text: "`// raw`", want: false},
		{name: "actual block comment", text: "1 /* keep */ + 2", want: true},
	}
	for _, tt := range tests {
		node := findNodeWithText(t, sourceFile, tt.text)
		if got := HasCommentInsideNode(sourceFile, node); got != tt.want {
			t.Errorf("%s: HasCommentInsideNode() = %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestBracedNodeInnerRange(t *testing.T) {
	source := "class Foo { static {} }\n" +
		"class Bar {\n" +
		"  static {\n" +
		"    \n" +
		"  }\n" +
		"}\n" +
		"function work() { doWork(); }\n"
	sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/test.ts",
		PathKey:  "/test.ts",
	}, source, core.ScriptKindTS)

	tests := []struct {
		name      string
		blockText string
		want      string
	}{
		{name: "empty one-line block", blockText: "{}", want: ""},
		{name: "whitespace-only multiline block", blockText: "{\n    \n  }", want: "\n    \n  "},
		{name: "non-empty function block", blockText: "{ doWork(); }", want: " doWork(); "},
	}
	for _, tt := range tests {
		node := findNodeWithText(t, sourceFile, tt.blockText)
		gotRange := BracedNodeInnerRange(sourceFile, node)
		if got := sourceFile.Text()[gotRange.Pos():gotRange.End()]; got != tt.want {
			t.Errorf("%s: BracedNodeInnerRange() text = %q, want %q", tt.name, got, tt.want)
		}
	}
}

func TestGetStaticStringLiteralValue(t *testing.T) {
	source := "const empty = \"\";\n" +
		"const template = `raw`;\n" +
		"const number = 0;\n" +
		"const parenthesized = (\"x\");\n"
	sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/test.ts",
		PathKey:  "/test.ts",
	}, source, core.ScriptKindTS)

	tests := []struct {
		name     string
		text     string
		want     string
		wantOkay bool
	}{
		{name: "empty string", text: `""`, want: "", wantOkay: true},
		{name: "no substitution template", text: "`raw`", want: "raw", wantOkay: true},
		{name: "numeric literal", text: "0", want: "", wantOkay: false},
		{name: "parentheses are caller controlled", text: `("x")`, want: "", wantOkay: false},
	}
	for _, tt := range tests {
		node := findNodeWithText(t, sourceFile, tt.text)
		got, ok := GetStaticStringLiteralValue(node)
		if got != tt.want || ok != tt.wantOkay {
			t.Errorf("%s: GetStaticStringLiteralValue() = (%q, %v), want (%q, %v)", tt.name, got, ok, tt.want, tt.wantOkay)
		}
	}
}

func TestAccessExpressionStaticName(t *testing.T) {
	source := "object.property;\n" +
		"object[\"property\"];\n" +
		"object[(\"property\")];\n" +
		"object[\"property\" as const];\n" +
		"object[/a/mi];\n" +
		"object[dynamic];\n" +
		"class C { #property; m() { this.#property; this[\"#property\"]; } }\n"
	sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/test.ts",
		PathKey:  "/test.ts",
	}, source, core.ScriptKindTS)

	tests := []struct {
		name     string
		text     string
		want     string
		wantOkay bool
	}{
		{name: "dot property", text: `object.property`, want: "property", wantOkay: true},
		{name: "static string element", text: `object["property"]`, want: "property", wantOkay: true},
		{name: "parenthesized element key", text: `object[("property")]`, want: "property", wantOkay: true},
		{name: "asserted element key", text: `object["property" as const]`, want: "property", wantOkay: true},
		{name: "regexp element key", text: `object[/a/mi]`, want: "/a/im", wantOkay: true},
		{name: "dynamic element key", text: `object[dynamic]`, wantOkay: false},
		// A private name is its own equivalence class: ESLint's
		// getStaticPropertyName accepts a dotted key only when it is an
		// Identifier, so `#property` has no static name and never pairs up with
		// the string "#property".
		{name: "private name", text: `this.#property`, wantOkay: false},
		{name: "private-looking string key", text: `this["#property"]`, want: "#property", wantOkay: true},
	}
	for _, tt := range tests {
		node := findNodeWithText(t, sourceFile, tt.text)
		got, ok := AccessExpressionStaticName(node)
		if got != tt.want || ok != tt.wantOkay {
			t.Errorf("%s: AccessExpressionStaticName() = (%q, %v), want (%q, %v)", tt.name, got, ok, tt.want, tt.wantOkay)
		}
	}
}

func TestIsIntegerElementAccess(t *testing.T) {
	source := "array[0];\n" +
		"array[(1e2)];\n" +
		"array[0x10];\n" +
		"array[0x0];\n" +
		"array[0b0];\n" +
		"array[0o0];\n" +
		"array[0b101];\n" +
		"array[0o77];\n" +
		"array[0X1_0];\n" +
		"array[1_000];\n" +
		"array[1e-400];\n" +
		"array?.[0];\n" +
		"array[1.5];\n" +
		"array[5e-324];\n" +
		"array[1e309];\n" +
		"array[-1];\n" +
		"array[1n];\n" +
		"array[\"0\"];\n" +
		"array[0 as number];\n" +
		"array.value;\n"
	sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/test.ts",
		PathKey:  "/test.ts",
	}, source, core.ScriptKindTS)

	tests := []struct {
		text string
		want bool
	}{
		{text: "array[0]", want: true},
		{text: "array[(1e2)]", want: true},
		{text: "array[0x10]", want: true},
		{text: "array[0x0]", want: true},
		{text: "array[0b0]", want: true},
		{text: "array[0o0]", want: true},
		{text: "array[0b101]", want: true},
		{text: "array[0o77]", want: true},
		{text: "array[0X1_0]", want: true},
		{text: "array[1_000]", want: true},
		// tsgo normalizes this tiny literal to zero.
		{text: "array[1e-400]", want: true},
		// Optionality is a separate concern for callers; the key is still an integer.
		{text: "array?.[0]", want: true},
		{text: "array[1.5]", want: false},
		{text: "array[5e-324]", want: false},
		{text: "array[1e309]", want: false},
		{text: "array[-1]", want: false},
		{text: "array[1n]", want: false},
		{text: "array[\"0\"]", want: false},
		{text: "array[0 as number]", want: false},
		{text: "array.value", want: false},
	}
	for _, tt := range tests {
		node := findNodeWithText(t, sourceFile, tt.text)
		if got := IsIntegerElementAccess(node); got != tt.want {
			t.Errorf("IsIntegerElementAccess(%q) = %v, want %v", tt.text, got, tt.want)
		}
	}
	if IsIntegerElementAccess(nil) {
		t.Fatal("IsIntegerElementAccess(nil) = true, want false")
	}

	// Verify synthetic/unnormalized NumericLiteral texts with explicit radix
	// prefixes (which strconv.ParseFloat rejects).
	factory := ast.NewNodeFactory(ast.NodeFactoryHooks{})
	syntheticCases := []struct {
		text  string
		flags ast.TokenFlags
		want  bool
	}{
		{text: "0x0", flags: ast.TokenFlagsHexSpecifier, want: true},
		{text: "0b0", flags: ast.TokenFlagsBinarySpecifier, want: true},
		{text: "0o0", flags: ast.TokenFlagsOctalSpecifier, want: true},
		{text: "0x10", flags: ast.TokenFlagsHexSpecifier, want: true},
		{text: "0b101", flags: ast.TokenFlagsBinarySpecifier, want: true},
		{text: "0o77", flags: ast.TokenFlagsOctalSpecifier, want: true},
		{text: "1_0", flags: ast.TokenFlagsNone, want: true},
		{text: "0x1_0", flags: ast.TokenFlagsHexSpecifier, want: true},
		{text: "0b1_01", flags: ast.TokenFlagsBinarySpecifier, want: true},
		{text: "0o7_7", flags: ast.TokenFlagsOctalSpecifier, want: true},
		{text: "1e-400", flags: ast.TokenFlagsNone, want: true},
		{text: "1e309", flags: ast.TokenFlagsNone, want: false},
		{text: "1.5", flags: ast.TokenFlagsNone, want: false},
		{text: "1_0.5", flags: ast.TokenFlagsNone, want: false},
		{text: "", flags: ast.TokenFlagsNone, want: false},
		{text: "   ", flags: ast.TokenFlagsNone, want: false},
		{text: " 1 ", flags: ast.TokenFlagsNone, want: false},
		{text: "1 ", flags: ast.TokenFlagsNone, want: false},
		{text: "-1", flags: ast.TokenFlagsNone, want: false},
		{text: "+1", flags: ast.TokenFlagsNone, want: false},
		{text: "-0", flags: ast.TokenFlagsNone, want: false},
		{text: "Infinity", flags: ast.TokenFlagsNone, want: false},
		{text: "0x", flags: ast.TokenFlagsHexSpecifier, want: false},
		{text: "1__0", flags: ast.TokenFlagsNone, want: false},
		{text: "0x_1", flags: ast.TokenFlagsHexSpecifier, want: false},
		{text: "1_", flags: ast.TokenFlagsNone, want: false},
		{text: "_1", flags: ast.TokenFlagsNone, want: false},
	}
	for _, tt := range syntheticCases {
		elem := factory.NewElementAccessExpression(
			factory.NewIdentifier("array"),
			nil,
			factory.NewNumericLiteral(tt.text, tt.flags),
			ast.NodeFlagsNone,
		)
		if got := IsIntegerElementAccess(elem); got != tt.want {
			t.Errorf("IsIntegerElementAccess(synthetic %q) = %v, want %v", tt.text, got, tt.want)
		}
	}
}

func TestEslintLikePrecedence(t *testing.T) {
	source := "(a, b);\n" +
		"(a = b);\n" +
		"(() => value);\n" +
		"(condition ? yes : no);\n" +
		"call();\n" +
		"object.property;\n" +
		"object?.property;\n" +
		"(object?.property!);\n" +
		"(object?.property!!);\n" +
		"((object?.property)!);\n" +
		"((object?.property!)!);\n" +
		"(object!);\n" +
		"(object as any);\n" +
		"(<div />);\n" +
		"(<section>text</section>);\n" +
		"(<></>);\n"
	sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/test.tsx",
		PathKey:  "/test.tsx",
	}, source, core.ScriptKindTSX)

	tests := []struct {
		text string
		want int
	}{
		{text: "a, b", want: 0},
		{text: "a = b", want: 1},
		{text: "() => value", want: 1},
		{text: "condition ? yes : no", want: 3},
		{text: "call()", want: 18},
		{text: "object.property", want: 20},
		{text: "object?.property", want: 18},
		// @typescript-eslint/parser exposes this complete optional chain as a
		// ChainExpression even though tsgo's outer node is NonNullExpression.
		{text: "object?.property!", want: 18},
		{text: "object?.property!!", want: 18},
		{text: "(object?.property)!", want: -1},
		{text: "(object?.property!)!", want: -1},
		{text: "object!", want: -1},
		{text: "object as any", want: -1},
	}
	for _, tt := range tests {
		node := findNodeWithText(t, sourceFile, tt.text)
		if got := EslintLikePrecedence(node); got != tt.want {
			t.Errorf("EslintLikePrecedence(%q) = %d, want %d", tt.text, got, tt.want)
		}
	}
	for _, kind := range []ast.Kind{
		ast.KindJsxSelfClosingElement,
		ast.KindJsxElement,
		ast.KindJsxFragment,
	} {
		node := findFirstNodeOfKind(t, sourceFile, kind)
		if got := EslintLikePrecedence(node); got != 20 {
			t.Errorf("EslintLikePrecedence(%v) = %d, want 20", kind, got)
		}
	}
	if got := EslintLikePrecedence(nil); got != -1 {
		t.Fatalf("EslintLikePrecedence(nil) = %d, want -1", got)
	}
}

func TestResolveLegacyMaxOption(t *testing.T) {
	tests := []struct {
		name       string
		options    any
		defaultMax int
		want       int
	}{
		{name: "nil uses default", defaultMax: 3, want: 3},
		{name: "bare number", options: 4, defaultMax: 3, want: 4},
		{name: "json-decoded number", options: float64(5), defaultMax: 3, want: 5},
		{name: "max object", options: map[string]interface{}{"max": 6}, defaultMax: 3, want: 6},
		{name: "maximum wins over max", options: map[string]interface{}{"maximum": 7, "max": 1}, defaultMax: 3, want: 7},
		{name: "zero maximum falls through to max", options: map[string]interface{}{"maximum": 0, "max": 8}, defaultMax: 3, want: 8},
		{name: "zero maximum without fallback disables", options: map[string]interface{}{"maximum": 0}, defaultMax: 3, want: math.MaxInt},
		{name: "nonnumeric max disables", options: map[string]interface{}{"max": "wide"}, defaultMax: 3, want: math.MaxInt},
		{name: "object without max keys uses default", options: map[string]interface{}{"foo": 1}, defaultMax: 3, want: 3},
	}

	for _, tt := range tests {
		if got := ResolveLegacyMaxOption(tt.options, tt.defaultMax); got != tt.want {
			t.Errorf("%s: ResolveLegacyMaxOption() = %d, want %d", tt.name, got, tt.want)
		}
	}
}

func TestGetPropertyDisplayName(t *testing.T) {
	source := "const obj = {\n" +
		"  id() {},\n" +
		"  \"quoted\"() {},\n" +
		"  0() {},\n" +
		"  [`computed`]() {},\n" +
		"  [dynamic]() {},\n" +
		"};\n" +
		"class C { #private() {} }\n"
	sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/test.ts",
		PathKey:  "/test.ts",
	}, source, core.ScriptKindTS)

	tests := []struct {
		name       string
		memberText string
		want       string
	}{
		{name: "identifier", memberText: "id() {}", want: "id"},
		{name: "string literal", memberText: `"quoted"() {}`, want: "quoted"},
		{name: "numeric literal", memberText: "0() {}", want: "0"},
		{name: "static computed template", memberText: "[`computed`]() {}", want: "computed"},
		{name: "dynamic computed", memberText: "[dynamic]() {}", want: ""},
		{name: "private identifier", memberText: "#private() {}", want: "#private"},
	}
	for _, tt := range tests {
		member := findNodeWithText(t, sourceFile, tt.memberText)
		if got := GetPropertyDisplayName(member.Name()); got != tt.want {
			t.Errorf("%s: GetPropertyDisplayName() = %q, want %q", tt.name, got, tt.want)
		}
	}
}

func TestIsThisVoidParameter(t *testing.T) {
	sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/test.ts",
		PathKey:  "/test.ts",
	}, "function f(this: void, value: void) {}\n"+
		"function g(this: Foo) {}\n"+
		"function h(this: (void)) {}\n"+
		"function i(this: ((void))) {}\n"+
		"function j(this: (Foo)) {}\n"+
		"function k(value: (void)) {}\n"+
		"function l(this) {}\n", core.ScriptKindTS)

	if IsThisVoidParameter(nil) {
		t.Fatal("IsThisVoidParameter(nil) = true, want false")
	}
	if IsESTreeThisVoidParameter(nil) {
		t.Fatal("IsESTreeThisVoidParameter(nil) = true, want false")
	}
	tests := []struct {
		text       string
		wantRaw    bool
		wantESTree bool
	}{
		{text: "this: void", wantRaw: true, wantESTree: true},
		{text: "this: (void)", wantRaw: false, wantESTree: true},
		{text: "this: ((void))", wantRaw: false, wantESTree: true},
		{text: "value: void", wantRaw: false, wantESTree: false},
		{text: "value: (void)", wantRaw: false, wantESTree: false},
		{text: "this: Foo", wantRaw: false, wantESTree: false},
		{text: "this: (Foo)", wantRaw: false, wantESTree: false},
		{text: "this", wantRaw: false, wantESTree: false},
	}
	for _, tt := range tests {
		node := findNodeWithText(t, sourceFile, tt.text)
		if got := IsThisVoidParameter(node); got != tt.wantRaw {
			t.Errorf("IsThisVoidParameter(%q) = %v, want %v", tt.text, got, tt.wantRaw)
		}
		if got := IsESTreeThisVoidParameter(node); got != tt.wantESTree {
			t.Errorf("IsESTreeThisVoidParameter(%q) = %v, want %v", tt.text, got, tt.wantESTree)
		}
	}
}

func TestNestedTryTraversalCountLinear(t *testing.T) {
	t.Parallel()

	for _, depth := range []int{12, 16, 20} {
		body := "work();"
		for range depth {
			body = "try { " + body + " } catch { return; } work();"
		}
		sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/nested-try.ts",
			PathKey:  "/nested-try.ts",
		}, "function f() { "+body+" }", core.ScriptKindTS)
		fnBody := sourceFile.Statements.Nodes[0].Body()

		a := flowAnalyzer{treatProcessExit: true}
		res := a.analyzeStatementList(fnBody.Statements())
		if res.toCompletion() != CompletionFallsThrough {
			t.Fatalf("depth=%d: completion = %v, want CompletionFallsThrough", depth, res.toCompletion())
		}
		// 1 outer block + depth try blocks + depth catch blocks = 2*depth + 1.
		wantVisits := 2*depth + 1
		if a.listVisits != wantVisits {
			t.Errorf("depth=%d: analyzeStatementList visits = %d, want %d (must stay strictly linear)", depth, a.listVisits, wantVisits)
		}

		b := flowAnalyzer{treatProcessExit: false}
		if b.analyzeStatementList(fnBody.Statements()).throwOutcome == blockTerminatesCleanly {
			t.Fatalf("depth=%d: throwOutcome = blockTerminatesCleanly, want throwing", depth)
		}
		if b.listVisits != wantVisits {
			t.Errorf("depth=%d: CanBlockThrow visits = %d, want %d (must stay strictly linear)", depth, b.listVisits, wantVisits)
		}
	}
}

func TestLongStringConcatTraversalCountLinear(t *testing.T) {
	t.Parallel()
	for _, n := range []int{64, 512, 1024} {
		var sb strings.Builder
		sb.WriteString("function f() { return ")
		for i := range n {
			if i > 0 {
				sb.WriteString(" + ")
			}
			sb.WriteString("'a'")
		}
		sb.WriteString("; }")

		sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/long-concat.ts",
			PathKey:  "/long-concat.ts",
		}, sb.String(), core.ScriptKindTS)
		fnBody := sourceFile.Statements.Nodes[0].Body()

		a := flowAnalyzer{treatProcessExit: true}
		res := a.analyzeStatementList(fnBody.Statements())
		if res.toCompletion() != CompletionTerminates {
			t.Fatalf("n=%d: completion = %v, want CompletionTerminates", n, res.toCompletion())
		}
		if res.throwOutcome != blockTerminatesCleanly {
			t.Fatalf("n=%d: throwOutcome = %v, want blockTerminatesCleanly", n, res.throwOutcome)
		}
		// n string literals + (n - 1) binary `+` expressions = 2*n - 1 expression nodes.
		wantExprVisits := 2*n - 1
		if a.exprVisits != wantExprVisits {
			t.Errorf("n=%d: analyzeExpressionThrow visits = %d, want %d (must stay strictly linear)", n, a.exprVisits, wantExprVisits)
		}
	}
}

func TestNestedReachableTryThrowCacheLinear(t *testing.T) {
	t.Parallel()
	for _, depth := range []int{64, 128} {
		body := "work();"
		for range depth {
			body = "try { " + body + " } catch (e) { log(e); }"
		}
		sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/nested-reachable-try.ts",
			PathKey:  "/nested-reachable-try.ts",
		}, "function f() { "+body+" }", core.ScriptKindTS)

		// Collect every TryBlock in source order, simulating repeated top-down
		// CanBlockThrow checks across all nested try statements.
		var tryBlocks []*ast.Node
		var collect func(*ast.Node)
		collect = func(n *ast.Node) {
			if n == nil {
				return
			}
			if n.Kind == ast.KindTryStatement {
				if ts := n.AsTryStatement(); ts != nil && ts.TryBlock != nil {
					tryBlocks = append(tryBlocks, ts.TryBlock)
				}
			}
			n.ForEachChild(func(child *ast.Node) bool {
				collect(child)
				return false
			})
		}
		collect(&sourceFile.Node)
		if len(tryBlocks) != depth {
			t.Fatalf("depth=%d: collected %d try blocks, want %d", depth, len(tryBlocks), depth)
		}

		var cache BlockThrowCache
		// Query every TryBlock twice (mirroring statement-list + try-statement checks).
		for _, tb := range tryBlocks {
			if !cache.CanBlockThrow(tb) {
				t.Fatalf("depth=%d: CanBlockThrow = false, want true", depth)
			}
			if !cache.CanBlockThrow(tb) {
				t.Fatalf("depth=%d: second CanBlockThrow = false, want true", depth)
			}
		}

		// Each of the `depth` try blocks + `depth` catch blocks is analyzed once: 2*depth - 1
		// (outermost try's catch is not entered from its TryBlock; inner `depth-1` try+catch
		// plus outermost TryBlock = 2*depth - 1).
		wantVisits := 2*depth - 1
		if cache.listVisits != wantVisits {
			t.Errorf("depth=%d: cached listVisits = %d, want %d (must stay strictly linear)", depth, cache.listVisits, wantVisits)
		}
	}
}

func TestInDerivedConstructor(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		code string
		want bool
	}{
		{
			name: "object computed method name",
			code: `class B extends A { constructor() { ({ [void this]() {} }); } }`,
			want: true,
		},
		{
			name: "nested class computed method name",
			code: `class B extends A { constructor() { class C { [void this]() {} } } }`,
			want: true,
		},
		{
			name: "nested class computed field name",
			code: `class B extends A { constructor() { class C { [void this] = 1; } } }`,
			want: true,
		},
		{
			name: "nested class extends clause",
			code: `class B extends A { constructor() { class C extends (void this) {} } }`,
			want: true,
		},
		{
			name: "nested class static field initializer",
			code: `class B extends A { constructor() { class C { static x = void this; } } }`,
			want: false,
		},
		{
			name: "nested class instance field initializer",
			code: `class B extends A { constructor() { class C { x = void this; } } }`,
			want: false,
		},
		{
			name: "nested object method body",
			code: `class B extends A { constructor() { ({ m() { void this; } }); } }`,
			want: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
				FileName: "/derived-ctor.ts",
				PathKey:  "/derived-ctor.ts",
			}, tt.code, core.ScriptKindTS)
			thisNode := findFirstNodeOfKind(t, sf, ast.KindThisKeyword)
			if got := inDerivedConstructor(thisNode); got != tt.want {
				t.Errorf("inDerivedConstructor(%s) = %v, want %v", tt.code, got, tt.want)
			}
		})
	}
}

func findNodeWithText(t *testing.T, sourceFile *ast.SourceFile, text string) *ast.Node {
	t.Helper()
	var found *ast.Node
	var visit func(*ast.Node)
	visit = func(node *ast.Node) {
		if found != nil || node == nil {
			return
		}
		if TrimmedNodeText(sourceFile, node) == text {
			found = node
			return
		}
		node.ForEachChild(func(child *ast.Node) bool {
			visit(child)
			return found != nil
		})
	}
	visit(&sourceFile.Node)
	if found == nil {
		t.Fatalf("missing node with text %q", text)
	}
	return found
}

func findFirstNodeOfKind(t *testing.T, sourceFile *ast.SourceFile, kind ast.Kind) *ast.Node {
	t.Helper()
	var found *ast.Node
	var visit func(*ast.Node)
	visit = func(node *ast.Node) {
		if found != nil || node == nil {
			return
		}
		if node.Kind == kind {
			found = node
			return
		}
		node.ForEachChild(func(child *ast.Node) bool {
			visit(child)
			return found != nil
		})
	}
	visit(&sourceFile.Node)
	if found == nil {
		t.Fatalf("missing node of kind %v", kind)
	}
	return found
}

func TestDefaultIgnoreDirGlobs(t *testing.T) {
	globs := DefaultIgnoreDirGlobs()

	if len(globs) != len(DefaultExcludeDirNames) {
		t.Fatalf("Expected %d globs, got %d", len(DefaultExcludeDirNames), len(globs))
	}

	for i, name := range DefaultExcludeDirNames {
		expected := name + "/**"
		if globs[i] != expected {
			t.Errorf("Expected glob %q for dir %q, got %q", expected, name, globs[i])
		}
	}
}

func TestDefaultExcludeDirNames_ContainsExpected(t *testing.T) {
	expected := map[string]bool{"node_modules": false, ".git": false}

	for _, name := range DefaultExcludeDirNames {
		if _, ok := expected[name]; ok {
			expected[name] = true
		}
	}

	for name, found := range expected {
		if !found {
			t.Errorf("Expected %q in DefaultExcludeDirNames", name)
		}
	}
}

// Every expectation here is what natural-compare@1.4.0 answers, which is the
// package the rules that sort naturally hand the pair to.
func TestNaturalCompare(t *testing.T) {
	// A lone surrogate has no UTF-8 encoding of its own, so the compiler
	// carries one as the three bytes UTF-8 would spell the code point with.
	loneD800 := string([]byte{0xED, 0xA0, 0x80})
	loneD801 := string([]byte{0xED, 0xA0, 0x81})
	tests := []struct {
		a, b string
		want int
	}{
		// basic
		{"a", "b", -1},
		{"b", "a", 1},
		{"a", "a", 0},
		// numeric segments
		{"a2", "a10", -1},
		{"a10", "a2", 1},
		{"a1", "a1", 0},
		{"a1b2", "a1b10", -1},
		{"a1", "a1b", -1},
		{"a10", "a1b", 1},
		// A run that starts with `0` is not a number, so it is read character
		// by character and `a01` lands below `a1`.
		{"a01", "a1", -1},
		{"a1", "a01", 1},
		{"a02", "a1", -1},
		{"a0", "a1", -1},
		{"a00", "a0", 1},
		// A run that starts past `0` carries its zeros, so `a007` is seven.
		{"a007", "a7", -1},
		{"a7", "a007", 1},
		// length difference
		{"a", "ab", -1},
		{"ab", "a", 1},
		// multi-byte UTF-8 characters
		{"\u03B11", "\u03B12", -1},
		{"\u03B12", "\u03B110", -1},
		{"\u4E2D1", "\u4E2D2", -1},
		{"\u4E2D10", "\u4E2D2", 1},
		// A digit of another script does not start a number, so it is read as
		// the character it is and nine sorts after one rather than before ten.
		{"x\u0669", "x\u0661\u0660", 1},
		{"a\u0660\u0662", "a\u0660\u0661\u0660", 1},
		{"\u0669", "\u0661", 1},
		// The order is not the code unit's own: `-` sits just below the
		// digits, and the punctuation around the letters is folded in below
		// them rather than left where ASCII puts it.
		{"B", "_", 1},
		{"_", "A", -1},
		{"Z", "a", -1},
		{"a", "{", 1},
		{"-", "0", -1},
		{".", "-", -1},
		{"a-1", "a.1", 1},
		{"a~", "aA", -1},
		// A character outside the basic plane is walked as its two UTF-16
		// code units, so it compares as the first of them.
		{"\U0001F600", "\uFFFF", -1},
		{"\uFFFF", "\U0001F600", 1},
		// A lone surrogate is the code unit it stands for, so a pair of them
		// still tells apart.
		{loneD800, loneD801, -1},
		{loneD801, loneD800, 1},
		{loneD800, loneD800, 0},
		// A NUL reads as the end of the string does, so a pair that differs
		// only past one of them sorts alike.
		{"a\x001", "a\x002", 0},
		{"a\x00", "ab", -1},
		// Two numbers too large to tell apart as JavaScript numbers sort
		// alike, which is the one way unequal strings come back 0.
		{"a9007199254740993", "a9007199254740992", 0},
		{"a99999999999999999999999999999999", "a99999999999999999999999999999998", 0},
		// empty
		{"", "", 0},
		{"a", "", 1},
		{"", "a", -1},
	}
	for _, tt := range tests {
		got := NaturalCompare(tt.a, tt.b)
		if got != tt.want {
			t.Errorf("NaturalCompare(%q, %q) = %d, want %d", tt.a, tt.b, got, tt.want)
		}
	}
}

func TestIsConstructorName(t *testing.T) {
	tests := []struct {
		name string
		want bool
	}{
		// ── ASCII constructor forms ──
		{"Foo", true},
		{"FooBar", true},
		{"_Foo", true},
		{"$Foo", true},
		{"__Foo", true},
		{"_0Foo", true},
		{"$_Foo", true},
		{"____Foo", true},

		// ── ASCII non-constructor forms ──
		{"foo", false},
		{"fooBar", false},
		{"_foo", false},
		{"$foo", false},
		{"_0foo", false},

		// ── All-prefix → not a constructor ──
		{"", false},
		{"_", false},
		{"$", false},
		{"$$", false},
		{"_8", false},
		{"_0$_", false},

		// ── Unicode uppercase identifiers → constructor ──
		// Greek capital Pi; verifies rune-aware iteration.
		{"Πfoo", true},
		{"_Πfoo", true},
		// Cyrillic capital "Д".
		{"Дelta", true},
		// Latin Extended capital "Ǆ".
		{"ǄName", true},

		// ── Unicode lowercase identifiers → not constructor ──
		{"πfoo", false},
		{"_πfoo", false},
		{"дelta", false},

		// ── Non-ASCII digits are NOT stripped as prefix (matches ESLint's
		// `[0-9]` which only accepts ASCII 0–9). An Arabic-Indic digit at
		// the start is the first non-prefix rune, and it is its own
		// uppercase, so ESLint calls the name a constructor.
		{"٠Foo", true},
		// A character with no case of its own answers the same way.
		{"中Foo", true},
		// A capital Unicode 16 added: its own uppercase, so a constructor,
		// which the toolchain's own tables cannot see yet.
		{"\uA7DCFoo", true},
		// Its lowercase is not.
		{"\u019BFoo", false},

		// ── Bytes that are not UTF-8 ──
		// A source file the scanner never produces, but the walk still has to
		// step one byte at a time rather than the three a replacement
		// character is written in.
		{"\xff", true},
		{"_\xff", true},
		{"$\xed\xa0", true},
	}
	for _, tt := range tests {
		got := IsConstructorName(tt.name)
		if got != tt.want {
			t.Errorf("IsConstructorName(%q) = %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestSliceEnclosingDelimiters(t *testing.T) {
	tests := []struct {
		name        string
		text        string
		start, end  int
		open, close byte
		want        string
		wantOK      bool
	}{
		// Inner range excludes the brackets; the helper widens outward to include them.
		{name: "type args", text: "Foo<T>", start: 4, end: 5, open: '<', close: '>', want: "<T>", wantOK: true},
		{name: "param list", text: "f(a, b)", start: 2, end: 6, open: '(', close: ')', want: "(a, b)", wantOK: true},
		// Trivia between a delimiter and the inner range is absorbed.
		{name: "comment before open", text: "Foo</* c */ T>", start: 12, end: 13, open: '<', close: '>', want: "</* c */ T>", wantOK: true},
		{name: "comment after inner range", text: "Foo<T /* c */>", start: 4, end: 5, open: '<', close: '>', want: "<T /* c */>", wantOK: true},
		{name: "space after close", text: "Foo<T >", start: 4, end: 5, open: '<', close: '>', want: "<T >", wantOK: true},
		// An opening delimiter at offset 0 is still found.
		{name: "open at offset zero", text: "<T>", start: 1, end: 2, open: '<', close: '>', want: "<T>", wantOK: true},
		// A missing delimiter is reported rather than silently truncating the
		// span: callers build fixer text from this and must not emit a partial
		// bracket pair.
		{name: "no close", text: "Foo<T", start: 4, end: 5, open: '<', close: '>', wantOK: false},
		{name: "no open", text: "T>", start: 0, end: 1, open: '<', close: '>', wantOK: false},
		{name: "neither delimiter", text: "abc", start: 1, end: 2, open: '<', close: '>', wantOK: false},
		// Out-of-bounds offsets are clamped before scanning.
		{name: "end past len", text: "<T>", start: 1, end: 99, open: '<', close: '>', wantOK: false},
		{name: "start past len", text: "abc", start: 99, end: 99, open: '<', close: '>', wantOK: false},
		{name: "inverted range", text: "Foo<T>", start: 5, end: 4, open: '<', close: '>', wantOK: false},
		// Closing delimiter scanning skips comments and at most one trailing comma.
		{name: "block comment with close angle", text: "Foo<T /* > */>", start: 4, end: 5, open: '<', close: '>', want: "<T /* > */>", wantOK: true},
		{name: "line comment with close angle", text: "Foo<T // >\n>", start: 4, end: 5, open: '<', close: '>', want: "<T // >\n>", wantOK: true},
		{name: "trailing comma with comment containing close paren", text: "f(a, /* ) */)", start: 2, end: 3, open: '(', close: ')', want: "(a, /* ) */)", wantOK: true},
		{name: "comment before trailing comma and close paren", text: "f(a /* ) */, /* ) */)", start: 2, end: 3, open: '(', close: ')', want: "(a /* ) */, /* ) */)", wantOK: true},
		{name: "double trailing comma rejected", text: "f(a,,)", start: 2, end: 3, open: '(', close: ')', wantOK: false},
		{name: "consecutive closing angles", text: "Array<Map<string, number>>", start: 10, end: 24, open: '<', close: '>', want: "<string, number>", wantOK: true},
		{name: "close only inside unclosed block comment", text: "Foo<T /* >", start: 4, end: 5, open: '<', close: '>', wantOK: false},
		{name: "close only inside line comment at EOF", text: "Foo<T // >", start: 4, end: 5, open: '<', close: '>', wantOK: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := SliceEnclosingDelimiters(tt.text, tt.start, tt.end, tt.open, tt.close)
			if ok != tt.wantOK || got != tt.want {
				t.Errorf("SliceEnclosingDelimiters(%q, %d, %d, %q, %q) = (%q, %v), want (%q, %v)",
					tt.text, tt.start, tt.end, tt.open, tt.close, got, ok, tt.want, tt.wantOK)
			}
		})
	}
}

func TestSliceEnclosingDelimitersInFile(t *testing.T) {
	t.Parallel()

	if _, ok := RangeEnclosingDelimitersInFile(nil, 0, 0, '(', ')'); ok {
		t.Fatal("RangeEnclosingDelimitersInFile(nil, ...) = true, want false")
	}
	if _, ok := SliceEnclosingDelimitersInFile(nil, 0, 0, '(', ')'); ok {
		t.Fatal("SliceEnclosingDelimitersInFile(nil, ...) = true, want false")
	}

	tests := []struct {
		name        string
		text        string
		tsx         bool
		start, end  int
		open, close byte
		want        string
		wantOK      bool
	}{
		{name: "type args", text: "Foo<T>", start: 4, end: 5, open: '<', close: '>', want: "<T>", wantOK: true},
		{name: "param list", text: "f(a, b)", start: 2, end: 6, open: '(', close: ')', want: "(a, b)", wantOK: true},
		{name: "block comment with open angle", text: "Foo</* < */ T>", start: 12, end: 13, open: '<', close: '>', want: "</* < */ T>", wantOK: true},
		{name: "block comment with nested /* and open angle", text: "Foo</* < /* */ T>", start: 15, end: 16, open: '<', close: '>', want: "</* < /* */ T>", wantOK: true},
		{name: "block comment with close angle", text: "Foo<T /* > */>", start: 4, end: 5, open: '<', close: '>', want: "<T /* > */>", wantOK: true},
		{name: "line comment with open angle", text: "Foo<\n  // <\n  T>", start: 14, end: 15, open: '<', close: '>', want: "<\n  // <\n  T>", wantOK: true},
		{name: "line comment with close angle", text: "Foo<T // >\n>", start: 4, end: 5, open: '<', close: '>', want: "<T // >\n>", wantOK: true},
		{name: "block comments with parens on both sides", text: "f(/* ( */ a /* ) */)", start: 10, end: 11, open: '(', close: ')', want: "(/* ( */ a /* ) */)", wantOK: true},
		{name: "trailing comma with comment containing close paren", text: "f(a, /* ) */)", start: 2, end: 3, open: '(', close: ')', want: "(a, /* ) */)", wantOK: true},
		{name: "double trailing comma rejected", text: "f(a,,)", start: 2, end: 3, open: '(', close: ')', wantOK: false},
		{name: "multiline params without comments", text: "interface A {\n  foo(\n    a: string,\n  ): void;\n}", start: 25, end: 34, open: '(', close: ')', want: "(\n    a: string,\n  )", wantOK: true},
		{name: "consecutive closing angles", text: "Array<Map<string, number>>", start: 10, end: 24, open: '<', close: '>', want: "<string, number>", wantOK: true},
		{name: "preceding string containing open and /*", text: `const s = "(/*"; f(/* ( */ a)`, start: 27, end: 28, open: '(', close: ')', want: "(/* ( */ a)", wantOK: true},
		{name: "preceding regex containing /*", text: `const r = /[/*]/; f(/* ( */ a)`, start: 28, end: 29, open: '(', close: ')', want: "(/* ( */ a)", wantOK: true},
		{name: "preceding template containing /*", text: "const s = `a ${x} /* b`; f(/* ( */ a)", start: 35, end: 36, open: '(', close: ')', want: "(/* ( */ a)", wantOK: true},
		{name: "preceding JSX text containing /*", text: "const el = <div>/*</div>; f(/* ( */ a)", tsx: true, start: 36, end: 37, open: '(', close: ')', want: "(/* ( */ a)", wantOK: true},
		{name: "preceding JSX text with apostrophe before commented open paren", text: "const el = <div>don't</div>; f(\n  // ' (\n  a)", tsx: true, start: 43, end: 44, open: '(', close: ')', want: "(\n  // ' (\n  a)", wantOK: true},
		{name: "same-line string with // before multiline open", text: `const u = "http://x"; f(` + "\n  a)", start: 27, end: 28, open: '(', close: ')', want: "(\n  a)", wantOK: true},
		{name: "generic arrow with comments", text: "const f = </* < */ T /* > */>(a: T) => a", start: 19, end: 20, open: '<', close: '>', want: "</* < */ T /* > */>", wantOK: true},
		{name: "left-shift << is not a < delimiter", text: "a << b>", start: 5, end: 6, open: '<', close: '>', wantOK: false},
		{name: "hashbang containing open paren is trivia", text: "#!(\na)", start: 4, end: 5, open: '(', close: ')', wantOK: false},
		{name: "open only inside block comment", text: "/* ( */ a)", start: 8, end: 9, open: '(', close: ')', wantOK: false},
		{name: "open only inside line comment", text: "// (\na)", start: 5, end: 6, open: '(', close: ')', wantOK: false},
		{name: "close only inside unclosed block comment", text: "Foo<T /* >", start: 4, end: 5, open: '<', close: '>', wantOK: false},
		{name: "close only inside line comment at EOF", text: "Foo<T // >", start: 4, end: 5, open: '<', close: '>', wantOK: false},
		{name: "inverted range", text: "Foo<T>", start: 5, end: 4, open: '<', close: '>', wantOK: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			opts := ast.SourceFileParseOptions{FileName: "/case.ts", PathKey: "/case.ts"}
			kind := core.ScriptKindTS
			if tt.tsx {
				opts = ast.SourceFileParseOptions{FileName: "/case.tsx", PathKey: "/case.tsx"}
				kind = core.ScriptKindTSX
			}
			sf := parser.ParseSourceFile(opts, tt.text, kind)
			got, ok := SliceEnclosingDelimitersInFile(sf, tt.start, tt.end, tt.open, tt.close)
			if ok != tt.wantOK || got != tt.want {
				t.Errorf("SliceEnclosingDelimitersInFile(%q, %d, %d, %q, %q) = (%q, %v), want (%q, %v)",
					tt.text, tt.start, tt.end, tt.open, tt.close, got, ok, tt.want, tt.wantOK)
			}
		})
	}
}

func TestTrimNodeTextRange(t *testing.T) {
	t.Run("missing and omitted zero-width nodes stay non-inverted", func(t *testing.T) {
		omittedSF := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/omitted.ts",
			PathKey:  "/omitted.ts",
		}, "const a = [ , 1];", core.ScriptKindTS)
		omittedDecl := omittedSF.Statements.Nodes[0].AsVariableStatement().DeclarationList.AsVariableDeclarationList().Declarations.Nodes[0]
		omitted := omittedDecl.AsVariableDeclaration().Initializer.AsArrayLiteralExpression().Elements.Nodes[0]
		if omitted.Kind != ast.KindOmittedExpression {
			t.Fatalf("kind = %s, want OmittedExpression", omitted.Kind)
		}
		if r := TrimNodeTextRange(omittedSF, omitted); r.Pos() != r.End() {
			t.Fatalf("omitted TrimNodeTextRange() = %v, want zero-width range", r)
		}
		if text := TrimmedNodeText(omittedSF, omitted); text != "" {
			t.Fatalf("omitted TrimmedNodeText() = %q, want empty", text)
		}

		missingSF := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/missing.ts",
			PathKey:  "/missing.ts",
		}, "const x =  ;", core.ScriptKindTS)
		missingDecl := missingSF.Statements.Nodes[0].AsVariableStatement().DeclarationList.AsVariableDeclarationList().Declarations.Nodes[0]
		missingInit := missingDecl.AsVariableDeclaration().Initializer
		if !ast.NodeIsMissing(missingInit) {
			t.Fatalf("expected missing initializer node, got %s %v", missingInit.Kind, missingInit.Loc)
		}
		if r := TrimNodeTextRange(missingSF, missingInit); r.Pos() != r.End() {
			t.Fatalf("missing TrimNodeTextRange() = %v, want zero-width range", r)
		}
		if text := TrimmedNodeText(missingSF, missingInit); text != "" {
			t.Fatalf("missing TrimmedNodeText() = %q, want empty", text)
		}
	})

	t.Run("JSDoc comment, tag, lazy TS JSDoc, and conflict-marker JSDocText", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			opts       ast.SourceFileParseOptions
			code       string
			scriptKind core.ScriptKind
		}{
			{
				name:       "JS eager JSDoc",
				opts:       ast.SourceFileParseOptions{FileName: "/jsdoc.js", PathKey: "/jsdoc.js"},
				code:       "/** @param {number} x */\nfunction f(x) {}",
				scriptKind: core.ScriptKindJS,
			},
			{
				name:       "TS lazy JSDoc",
				opts:       ast.SourceFileParseOptions{FileName: "/jsdoc.ts", PathKey: "/jsdoc.ts"},
				code:       "/** @param {number} x */\nfunction f(x: number) {}",
				scriptKind: core.ScriptKindTS,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				sf := parser.ParseSourceFile(tc.opts, tc.code, tc.scriptKind)
				jsdocNodes := sf.Statements.Nodes[0].JSDoc(sf)
				if len(jsdocNodes) == 0 {
					t.Fatal("expected JSDoc node")
				}
				if got := TrimmedNodeText(sf, jsdocNodes[0]); got != "/** @param {number} x */" {
					t.Fatalf("JSDoc TrimmedNodeText() = %q, want %q", got, "/** @param {number} x */")
				}
				tags := jsdocNodes[0].AsJSDoc().Tags
				if tags == nil || len(tags.Nodes) == 0 {
					t.Fatal("expected JSDoc tag")
				}
				tagRange := TrimNodeTextRange(sf, tags.Nodes[0])
				if tagRange.Pos() >= tagRange.End() {
					t.Fatalf("tag TrimNodeTextRange() = %v, want non-empty non-inverted range", tagRange)
				}
			})
		}

		const conflictDoc = "/**\n * {@link a}\n=======\n */\nfunction f() {}"
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/jsdoc-conflict.js",
			PathKey:  "/jsdoc-conflict.js",
		}, conflictDoc, core.ScriptKindJS)
		jsdocNodes := sf.Statements.Nodes[0].JSDoc(sf)
		if len(jsdocNodes) == 0 {
			t.Fatal("expected JSDoc node")
		}
		var jsdocText *ast.Node
		var find func(*ast.Node) bool
		find = func(n *ast.Node) bool {
			if n.Kind == ast.KindJSDocText && strings.Contains(conflictDoc[n.Pos():n.End()], "=======") {
				jsdocText = n
				return true
			}
			return n.ForEachChild(find)
		}
		jsdocNodes[0].ForEachChild(find)
		if jsdocText == nil {
			t.Fatal("expected JSDocText node containing conflict marker")
		}
		r := TrimNodeTextRange(sf, jsdocText)
		wantStart := strings.Index(conflictDoc, "=======")
		if r != core.NewTextRange(wantStart, jsdocText.End()) {
			t.Fatalf("JSDocText TrimNodeTextRange() = %v, want [%d, %d)", r, wantStart, jsdocText.End())
		}
		if got := TrimmedNodeText(sf, jsdocText); !strings.HasPrefix(got, "=======") {
			t.Fatalf("JSDocText TrimmedNodeText() = %q, want prefix %q", got, "=======")
		}
	})

	t.Run("JsxText starting with comment-like or merge-conflict tokens", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			code string
			want string
		}{
			{name: "unterminated block comment", code: "const el = <div>/*</div>;", want: "/*"},
			{name: "conflict marker =======", code: "const el = <div>\n=======\n</div>;", want: "=======\n"},
			{name: "conflict marker ||||||| foo", code: "const el = <div>\n||||||| foo\n</div>;", want: "||||||| foo\n"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
					FileName: "/jsx.tsx",
					PathKey:  "/jsx.tsx",
				}, tc.code, core.ScriptKindTSX)
				jsxText := findFirstNodeOfKind(t, sf, ast.KindJsxText)
				if got := TrimmedNodeText(sf, jsxText); got != tc.want {
					t.Fatalf("JsxText TrimmedNodeText() = %q, want %q", got, tc.want)
				}
			})
		}
	})
}

func compileNoLibTestProgram(t *testing.T, code string) (*ast.SourceFile, *checker.Checker, func()) {
	t.Helper()
	tmpDir := t.TempDir()
	normalizedDir := tspath.NormalizePath(tmpDir)
	normalizedFile := tspath.NormalizePath(filepath.Join(tmpDir, "no_lib.ts"))
	if err := os.WriteFile(filepath.Join(tmpDir, "no_lib.ts"), []byte(code), 0o600); err != nil {
		t.Fatalf("write no_lib.ts: %v", err)
	}
	fs := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	host := compiler.NewCompilerHost(fs, bundled.LibPath(), nil, nil, nil)
	opts := &core.CompilerOptions{
		Strict: core.TSTrue,
		NoLib:  core.TSTrue,
		Types:  []string{},
	}
	rootedDir := tspath.RootedDirectoryPathFromAbsolute(normalizedDir)
	rootedFile := tspath.RootedFilePathFromAbsolute(normalizedFile)
	parsed := tsoptions.NewParsedCommandLine(opts, []tspath.RootedFilePath{rootedFile}, nil, rootedDir, fs.CaseSensitivity())
	prog, err := compiler.NewProgram(t.Context(), compiler.ProgramOptions{
		Config:         parsed,
		Host:           host,
		SingleThreaded: core.TSTrue,
	})
	if err != nil {
		t.Fatalf("NewProgram: %v", err)
	}
	prog.BindSourceFiles()
	sf := prog.GetSourceFile(rootedFile)
	if sf == nil {
		t.Fatalf("GetSourceFile(%q) returned nil", normalizedFile)
	}
	tc, done := prog.GetTypeChecker(t.Context())
	return sf, tc, done
}

func collectDeclaredVarTypes(sf *ast.SourceFile, tc *checker.Checker) map[string]*checker.Type {
	types := make(map[string]*checker.Type)
	for _, stmt := range sf.Statements.Nodes {
		if stmt.Kind != ast.KindVariableStatement {
			continue
		}
		for _, decl := range stmt.AsVariableStatement().DeclarationList.AsVariableDeclarationList().Declarations.Nodes {
			vd := decl.AsVariableDeclaration()
			types[vd.Name().Text()] = tc.GetTypeAtLocation(vd.Name())
		}
	}
	return types
}

func TestIsTypeAnyAndUnknownArrayType(t *testing.T) {
	t.Parallel()

	t.Run("standard_lib", func(t *testing.T) {
		t.Parallel()

		code := `
declare const anyArr: any[];
declare const readonlyAnyArr: readonly any[];
declare const unknownArr: unknown[];
declare const readonlyUnknownArr: readonly unknown[];
declare const strArr: string[];
declare const num: number;
declare const bareArray: Array;
declare const emptyGenericArray: Array<>;
declare const emptyGenericReadonlyArray: ReadonlyArray<>;
`
		sf, tc, done := compileTestProgramForTypes(t, code)
		defer done()
		types := collectDeclaredVarTypes(sf, tc)

		cases := []struct {
			name        string
			wantAny     bool
			wantUnknown bool
		}{
			{"anyArr", true, false},
			{"readonlyAnyArr", true, false},
			{"unknownArr", false, true},
			{"readonlyUnknownArr", false, true},
			{"strArr", false, false},
			{"num", false, false},
			{"bareArray", false, false},
			{"emptyGenericArray", false, false},
			{"emptyGenericReadonlyArray", false, false},
		}
		for _, tcCase := range cases {
			typ := types[tcCase.name]
			if typ == nil {
				t.Fatalf("missing type for %q", tcCase.name)
			}
			if got := IsTypeAnyArrayType(typ, tc); got != tcCase.wantAny {
				t.Errorf("IsTypeAnyArrayType(%s) = %v, want %v", tcCase.name, got, tcCase.wantAny)
			}
			if got := IsTypeUnknownArrayType(typ, tc); got != tcCase.wantUnknown {
				t.Errorf("IsTypeUnknownArrayType(%s) = %v, want %v", tcCase.name, got, tcCase.wantUnknown)
			}
		}
	})

	t.Run("no_lib_zero_param_and_missing_array", func(t *testing.T) {
		t.Parallel()

		for _, tcCase := range []struct {
			name        string
			code        string
			wantAny     bool
			wantUnknown bool
		}{
			{
				name: "zero_param_array_interface",
				code: `
interface Array {}
declare const anyArr: any[];
declare const unknownArr: unknown[];
declare const bareArr: Array;
`,
				wantAny:     false,
				wantUnknown: false,
			},
			{
				name: "missing_array_interface",
				code: `
declare const anyArr: any[];
declare const unknownArr: unknown[];
declare const bareArr: Array;
`,
				wantAny:     false,
				wantUnknown: false,
			},
			{
				name: "single_param_array_without_index",
				code: `
interface Array<T> {}
declare const anyArr: any[];
declare const unknownArr: unknown[];
declare const bareArr: Array;
`,
				wantAny:     true,
				wantUnknown: true,
			},
		} {
			t.Run(tcCase.name, func(t *testing.T) {
				t.Parallel()
				sf, tc, done := compileNoLibTestProgram(t, tcCase.code)
				defer done()
				types := collectDeclaredVarTypes(sf, tc)

				if got := IsTypeAnyArrayType(types["anyArr"], tc); got != tcCase.wantAny {
					t.Errorf("IsTypeAnyArrayType(anyArr) = %v, want %v", got, tcCase.wantAny)
				}
				if got := IsTypeUnknownArrayType(types["unknownArr"], tc); got != tcCase.wantUnknown {
					t.Errorf("IsTypeUnknownArrayType(unknownArr) = %v, want %v", got, tcCase.wantUnknown)
				}
				if got := IsTypeAnyArrayType(types["bareArr"], tc); got {
					t.Errorf("IsTypeAnyArrayType(bareArr) = true, want false")
				}
				if got := IsTypeUnknownArrayType(types["bareArr"], tc); got {
					t.Errorf("IsTypeUnknownArrayType(bareArr) = true, want false")
				}
			})
		}
	})

	t.Run("empty_type_args_guard_direct", func(t *testing.T) {
		t.Parallel()

		code := `
declare const anyVal: any;
declare const unknownVal: unknown;
declare const strVal: string;
`
		sf, tc, done := compileTestProgramForTypes(t, code)
		defer done()
		types := collectDeclaredVarTypes(sf, tc)
		anyType := types["anyVal"]
		unknownType := types["unknownVal"]
		strType := types["strVal"]

		for _, tcCase := range []struct {
			name     string
			isArray  bool
			typeArgs []*checker.Type
			flag     checker.TypeFlags
			want     bool
		}{
			{"nil typeArgs any", true, nil, checker.TypeFlagsAny, false},
			{"empty typeArgs any", true, []*checker.Type{}, checker.TypeFlagsAny, false},
			{"nil typeArgs unknown", true, nil, checker.TypeFlagsUnknown, false},
			{"empty typeArgs unknown", true, []*checker.Type{}, checker.TypeFlagsUnknown, false},
			{"non-array with any elem", false, []*checker.Type{anyType}, checker.TypeFlagsAny, false},
			{"non-array with unknown elem", false, []*checker.Type{unknownType}, checker.TypeFlagsUnknown, false},
			{"array with any elem matches any", true, []*checker.Type{anyType}, checker.TypeFlagsAny, true},
			{"array with any elem rejects unknown", true, []*checker.Type{anyType}, checker.TypeFlagsUnknown, false},
			{"array with unknown elem matches unknown", true, []*checker.Type{unknownType}, checker.TypeFlagsUnknown, true},
			{"array with unknown elem rejects any", true, []*checker.Type{unknownType}, checker.TypeFlagsAny, false},
			{"array with string elem rejects any", true, []*checker.Type{strType}, checker.TypeFlagsAny, false},
			{"array with string elem rejects unknown", true, []*checker.Type{strType}, checker.TypeFlagsUnknown, false},
		} {
			if got := isArrayTypeWithElementFlag(tcCase.isArray, tcCase.typeArgs, tcCase.flag); got != tcCase.want {
				t.Errorf("%s: isArrayTypeWithElementFlag() = %v, want %v", tcCase.name, got, tcCase.want)
			}
		}
	})
}

func TestIsNumberLiteralZeroOrNaNAndNonUnionHelpers(t *testing.T) {
	t.Run("IsNumberLiteralZeroOrNaN direct jsnum fast path", func(t *testing.T) {
		tests := []struct {
			name string
			val  any
			want bool
		}{
			{"positive zero", jsnum.Number(0), true},
			{"negative zero", jsnum.Number(math.Copysign(0, -1)), true},
			{"NaN", jsnum.NaN(), true},
			{"positive integer", jsnum.Number(42), false},
			{"negative float", jsnum.Number(-3.14), false},
			{"positive infinity", jsnum.Inf(1), false},
			{"negative infinity", jsnum.Inf(-1), false},
			{"string fallback non-number", "hello", false},
		}
		for _, tc := range tests {
			if got := IsNumberLiteralZeroOrNaN(tc.val); got != tc.want {
				t.Errorf("%s: IsNumberLiteralZeroOrNaN() = %v, want %v", tc.name, got, tc.want)
			}
		}

		// Direct jsnum.Number checks must be zero-allocation.
		numVal := any(jsnum.Number(42.5))
		if allocs := testing.AllocsPerRun(100, func() {
			if IsNumberLiteralZeroOrNaN(numVal) {
				panic("unexpected")
			}
		}); allocs != 0 {
			t.Fatalf("IsNumberLiteralZeroOrNaN(jsnum.Number) allocated %.1f times, want 0", allocs)
		}
	})

	t.Run("isBigIntLiteralZero direct PseudoBigInt fast path", func(t *testing.T) {
		tests := []struct {
			name string
			val  any
			want bool
		}{
			{"zero struct", jsnum.PseudoBigInt{}, true},
			{"NewPseudoBigInt zero", jsnum.NewPseudoBigInt("0", false), true},
			{"NewPseudoBigInt negative zero", jsnum.NewPseudoBigInt("0", true), true},
			{"positive bigint", jsnum.NewPseudoBigInt("1", false), false},
			{"negative bigint", jsnum.NewPseudoBigInt("42", true), false},
			{"unnormalized zero", jsnum.PseudoBigInt{Base10Value: "0"}, true},
		}
		for _, tc := range tests {
			if got := isBigIntLiteralZero(tc.val); got != tc.want {
				t.Errorf("%s: isBigIntLiteralZero() = %v, want %v", tc.name, got, tc.want)
			}
		}

		biVal := any(jsnum.NewPseudoBigInt("12345678901234567890", false))
		if allocs := testing.AllocsPerRun(100, func() {
			if isBigIntLiteralZero(biVal) {
				panic("unexpected")
			}
		}); allocs != 0 {
			t.Fatalf("isBigIntLiteralZero(jsnum.PseudoBigInt) allocated %.1f times, want 0", allocs)
		}
	})

	t.Run("truthiness, nullability, and union flag helpers", func(t *testing.T) {
		code := `
declare const numZero: 0;
declare const numNegZero: -0;
declare const numNonZero: 42;
declare const biZero: 0n;
declare const biNonZero: 123n;
declare const biNeg: -5n;
declare const strEmpty: "";
declare const strNonEmpty: "hi";
declare const strWide: string;
declare const boolTrue: true;
declare const boolFalse: false;
declare const nullVal: null;
declare const undefVal: undefined;
declare const unionNullable: string | null;
declare const unionNonNull: 1 | 2n | "ok";
declare const unionMixedFalsy: 1 | 0n;
`
		sf, tc, done := compileNoLibTestProgram(t, code)
		defer done()
		types := collectDeclaredVarTypes(sf, tc)

		for _, entry := range []struct {
			name     string
			nullable bool
			falsy    bool
			truthy   bool
		}{
			{"numZero", false, true, false},
			{"numNegZero", false, true, false},
			{"numNonZero", false, false, true},
			{"biZero", false, true, false},
			{"biNonZero", false, false, true},
			{"biNeg", false, false, true},
			{"strEmpty", false, true, false},
			{"strNonEmpty", false, false, true},
			{"strWide", false, true, true},
			{"boolTrue", false, false, true},
			{"boolFalse", false, true, false},
			{"nullVal", true, true, false},
			{"undefVal", true, true, false},
			{"unionNullable", true, true, true},
			{"unionNonNull", false, false, true},
			{"unionMixedFalsy", false, true, true},
		} {
			typ := types[entry.name]
			if typ == nil {
				t.Fatalf("missing type %q", entry.name)
			}
			if got := IsNullableType(typ); got != entry.nullable {
				t.Errorf("%s: IsNullableType() = %v, want %v", entry.name, got, entry.nullable)
			}
			if got := IsPossiblyFalsy(typ); got != entry.falsy {
				t.Errorf("%s: IsPossiblyFalsy() = %v, want %v", entry.name, got, entry.falsy)
			}
			if got := IsPossiblyTruthy(typ); got != entry.truthy {
				t.Errorf("%s: IsPossiblyTruthy() = %v, want %v", entry.name, got, entry.truthy)
			}
		}

		if !IsTypeFlagSetWithUnion(types["unionNullable"], checker.TypeFlagsNull) {
			t.Error("expected unionNullable to match TypeFlagsNull")
		}
		if IsTypeFlagSetWithUnion(types["strWide"], checker.TypeFlagsNumber) {
			t.Error("expected strWide not to match TypeFlagsNumber")
		}
		if IsTypeFlagSetWithUnion(nil, checker.TypeFlagsAny) || IsNullableType(nil) || IsPossiblyFalsy(nil) || IsPossiblyTruthy(nil) {
			t.Error("nil type checks must return false")
		}

		// Non-union fast path must be zero-allocation.
		numT := types["numNonZero"]
		biT := types["biNonZero"]
		strT := types["strWide"]
		if allocs := testing.AllocsPerRun(100, func() {
			_ = IsTypeFlagSetWithUnion(strT, checker.TypeFlagsString)
			_ = IsNullableType(strT)
			_ = IsPossiblyFalsy(numT)
			_ = IsPossiblyTruthy(numT)
			_ = IsPossiblyFalsy(biT)
			_ = IsPossiblyTruthy(biT)
		}); allocs != 0 {
			t.Fatalf("non-union type helpers allocated %.1f times, want 0", allocs)
		}
	})
}
