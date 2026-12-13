package utils

import (
	"math"
	"slices"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
)

type sharedDirectoryEntriesFS struct {
	vfs.FS
	entries     vfs.Entries
	sensitivity tspath.CaseSensitivity
}

func (fs *sharedDirectoryEntriesFS) CaseSensitivity() tspath.CaseSensitivity {
	return fs.sensitivity
}

func (fs *sharedDirectoryEntriesFS) GetAccessibleEntries(tspath.RootedDirectoryPath) vfs.Entries {
	return fs.entries
}

func TestOverlayVFSDirectoryEntriesDoNotMutateBase(t *testing.T) {
	t.Parallel()
	files := []string{"disk.ts", "file sentinel"}
	directories := []string{"disk-dir", "directory sentinel"}
	base := &sharedDirectoryEntriesFS{entries: vfs.Entries{
		Files:       files[:1],
		Directories: directories[:1],
	}}
	overlay := NewOverlayVFS(base, map[string]string{
		"/repo/disk.ts":               "edited",
		"/repo/disk-dir/add.ts":       "new",
		"/repo/virtual-dir/add.ts":    "new",
		"/repo/virtual.ts":            "export {};",
		"/repo/virtual-dir/source.ts": "export {};",
	})
	entries := overlay.GetAccessibleEntries("/repo")
	if !slices.Equal(entries.Files, []string{"disk.ts", "virtual.ts"}) ||
		!slices.Equal(entries.Directories, []string{"disk-dir", "virtual-dir"}) {
		t.Fatalf("overlay entries = %+v", entries)
	}
	// A declaration must precede its JavaScript sibling whether it was
	// edited in place or newly created in the overlay.
	for _, disk := range [][]string{{"foo.d.ts", "foo.js"}, {"foo.js"}} {
		base.entries.Files = disk
		overlay := NewOverlayVFS(base, map[string]string{"/repo/foo.d.ts": "export {}"})
		if got := overlay.GetAccessibleEntries("/repo").Files; !slices.Equal(got, []string{"foo.d.ts", "foo.js"}) {
			t.Fatalf("base %v, overlay files = %v", disk, got)
		}
	}
	base.sensitivity = tspath.CaseInsensitive
	base.entries = vfs.Entries{Files: []string{"A.js", "a.d.ts", "entry.ts"}, Directories: []string{"src"}}
	aliases := NewOverlayVFS(base, map[string]string{"/repo/Entry.ts": "", "/repo/Src/new.ts": "", "/repo/unused.txt": ""})
	got := aliases.GetAccessibleEntries("/repo")
	if !slices.Equal(got.Files, []string{"A.js", "a.d.ts", "entry.ts", "Entry.ts", "unused.txt"}) || !slices.Equal(got.Directories, []string{"src", "Src"}) {
		t.Fatalf("virtual aliases shadow disk entries: %+v", got)
	}
	if files[1] != "file sentinel" || directories[1] != "directory sentinel" {
		t.Fatal("overlay entries overwrote the backing filesystem's shared slices")
	}
}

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
	}, "function f(this: void, value: void) {}\nfunction g(this: Foo) {}\n", core.ScriptKindTS)

	if IsThisVoidParameter(nil) {
		t.Fatal("IsThisVoidParameter(nil) = true, want false")
	}
	if got := IsThisVoidParameter(findNodeWithText(t, sourceFile, "this: void")); !got {
		t.Fatal("IsThisVoidParameter(this: void) = false, want true")
	}
	if got := IsThisVoidParameter(findNodeWithText(t, sourceFile, "value: void")); got {
		t.Fatal("IsThisVoidParameter(value: void) = true, want false")
	}
	if got := IsThisVoidParameter(findNodeWithText(t, sourceFile, "this: Foo")); got {
		t.Fatal("IsThisVoidParameter(this: Foo) = true, want false")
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
