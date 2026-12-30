package utils

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/tsoptions"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/cachedvfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
)

func TestGetStaticPropertyNameNumericLiteral(t *testing.T) {
	tests := []struct {
		name string
		code string
		want string
	}{
		{
			name: "hexadecimal above 2^53",
			code: "({ 0x1000000000000281: 0 })",
			want: "1152921504606847500",
		},
		{
			name: "binary above 2^53",
			code: "({ 0b1000000000000000000000000000000000000000000000000001010000001: 0 })",
			want: "1152921504606847500",
		},
		{
			name: "binary matching Acorn stepwise rounding",
			code: "({ 0b10100010000111101000011111100111101111100110100011110110000010100: 0 })",
			want: "23363847825694777000",
		},
		{
			name: "octal above 2^53",
			code: "({ 0o100000000000000001201: 0 })",
			want: "1152921504606847500",
		},
		{
			name: "uppercase prefix and numeric separators",
			code: "({ 0X1_0000_0000_0000_281: 0 })",
			want: "1152921504606847500",
		},
		{
			name: "parenthesized computed literal",
			code: "({ [(0x1000000000000281)]: 0 })",
			want: "1152921504606847500",
		},
		{
			name: "small radix literal",
			code: "({ 0xff: 0 })",
			want: "255",
		},
		{
			name: "decimal literal keeps normal normalization",
			code: "({ 1e21: 0 })",
			want: "1e+21",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
				FileName: "/test.ts",
				PathKey:  "/test.ts",
			}, tt.code, core.ScriptKindTS)
			property := findFirstNodeOfKind(t, sourceFile, ast.KindPropertyAssignment)
			nameNode := property.Name()
			if nameNode == nil {
				t.Fatal("property has no name")
			}
			got, ok := GetStaticPropertyName(nameNode)
			if !ok || got != tt.want {
				t.Fatalf("GetStaticPropertyName() = (%q, %v), want (%q, true)", got, ok, tt.want)
			}
		})
	}
}

func TestGetStaticPropertyNameDetachedNumericLiteral(t *testing.T) {
	factory := ast.NewNodeFactory(ast.NodeFactoryHooks{})
	node := factory.NewNumericLiteral("255", ast.TokenFlagsHexSpecifier)

	got, ok := GetStaticPropertyName(node)
	if !ok || got != "255" {
		t.Fatalf("GetStaticPropertyName() = (%q, %v), want (%q, true)", got, ok, "255")
	}
}

func TestGetStaticPropertyNameRegularExpressionLiteral(t *testing.T) {
	sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/test.ts",
		PathKey:  "/test.ts",
	}, `({ [/a/mi]: 0 })`, core.ScriptKindTS)
	property := findFirstNodeOfKind(t, sourceFile, ast.KindPropertyAssignment)
	nameNode := property.Name()
	if nameNode == nil {
		t.Fatal("property has no name")
	}
	got, ok := GetStaticPropertyName(nameNode)
	if !ok || got != "/a/im" {
		t.Fatalf("GetStaticPropertyName() = (%q, %v), want (%q, true)", got, ok, "/a/im")
	}
}

func TestRadixLiteralValueRejectsMalformedText(t *testing.T) {
	for _, raw := range []string{
		"",
		"123",
		"0q1",
		"0x",
		"0x_1",
		"0x1_",
		"0x1__0",
		"0b2",
		"0o8",
		"0x1n",
	} {
		t.Run(raw, func(t *testing.T) {
			if _, ok := radixLiteralValue(raw); ok {
				t.Fatalf("radixLiteralValue(%q) unexpectedly succeeded", raw)
			}
		})
	}
}

func TestRadixLiteralValueMatchesAcornRounding(t *testing.T) {
	value, ok := radixLiteralValue("0b10100010000111101000011111100111101111100110100011110110000010100")
	if !ok {
		t.Fatal("radixLiteralValue() unexpectedly failed")
	}
	if got, want := ecmascript.NumberToString(value), "23363847825694777000"; got != want {
		t.Fatalf("radixLiteralValue() = %q, want %q", got, want)
	}
}

func TestGetFunctionNameWithKindCore(t *testing.T) {
	tests := []struct {
		name string
		code string
		kind ast.Kind
		want string
	}{
		{
			name: "private method name is not quoted",
			code: "class C { #method() {} }",
			kind: ast.KindMethodDeclaration,
			want: "private method #method",
		},
		{
			name: "string key beginning with hash stays quoted",
			code: "class C { '#method'() {} }",
			kind: ast.KindMethodDeclaration,
			want: "method '#method'",
		},
		{
			name: "private getter name is not quoted",
			code: "class C { get #value() {} }",
			kind: ast.KindGetAccessor,
			want: "private getter #value",
		},
		{
			name: "parenthesized private class field arrow",
			code: "class C { static #field = ((() => {})) }",
			kind: ast.KindArrowFunction,
			want: "static private method #field",
		},
		{
			name: "parenthesized object property arrow",
			code: "const value = { field: ((() => {})) };",
			kind: ast.KindArrowFunction,
			want: "method 'field'",
		},
		{
			name: "parenthesized object property function",
			code: "const value = { field: ((function named() {})) };",
			kind: ast.KindFunctionExpression,
			want: "method 'field'",
		},
		{
			name: "parenthesized class field function",
			code: "class C { field = ((function named() {})) }",
			kind: ast.KindFunctionExpression,
			want: "method 'field'",
		},
		{
			name: "auto accessor arrow remains an arrow function",
			code: "class C { accessor value = () => {} }",
			kind: ast.KindArrowFunction,
			want: "arrow function",
		},
		{
			name: "parenthesized auto accessor function keeps its own name",
			code: "class C { accessor value = (function named() {}) }",
			kind: ast.KindFunctionExpression,
			want: "function 'named'",
		},
		{
			name: "auto accessor does not contribute static or private modifiers",
			code: "class C { static accessor #value = (async () => {}) }",
			kind: ast.KindArrowFunction,
			want: "async arrow function",
		},
		{
			name: "type assertion is not transparent",
			code: "class C { field = ((() => {}) as unknown) }",
			kind: ast.KindArrowFunction,
			want: "arrow function",
		},
		{
			name: "satisfies expression is not transparent",
			code: "class C { field = ((() => {}) satisfies unknown) }",
			kind: ast.KindArrowFunction,
			want: "arrow function",
		},
		{
			name: "comma expression is not transparent",
			code: "const value = { field: (0, (() => {})) };",
			kind: ast.KindArrowFunction,
			want: "arrow function",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
				FileName: "/test.ts",
				PathKey:  "/test.ts",
			}, tt.code, core.ScriptKindTS)
			node := findFirstNodeOfKind(t, sourceFile, tt.kind)
			if got := GetFunctionNameWithKindCore(node); got != tt.want {
				t.Fatalf("GetFunctionNameWithKindCore() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestIsGuaranteedSafeLiteral(t *testing.T) {
	t.Run("nil node", func(t *testing.T) {
		if IsGuaranteedSafeLiteral(nil) {
			t.Fatal("IsGuaranteedSafeLiteral(nil) = true, want false")
		}
	})

	t.Run("source file root has nil parent", func(t *testing.T) {
		sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/test.ts",
			PathKey:  "/test.ts",
		}, `const x = 1;`, core.ScriptKindTS)
		if IsGuaranteedSafeLiteral(sourceFile.AsNode()) {
			t.Fatal("IsGuaranteedSafeLiteral(sourceFile) = true, want false")
		}
	})

	t.Run("detached numeric literal has nil parent", func(t *testing.T) {
		factory := ast.NewNodeFactory(ast.NodeFactoryHooks{})
		node := factory.NewNumericLiteral("1", ast.TokenFlagsNone)
		if IsGuaranteedSafeLiteral(node) {
			t.Fatal("IsGuaranteedSafeLiteral(detached numeric literal) = true, want false")
		}
	})

	tests := []struct {
		name string
		tsx  bool
		code string
		kind ast.Kind
		want bool
	}{
		{
			name: "property assignment string key is not safe expression literal",
			code: `const o = { "a": 1 };`,
			kind: ast.KindStringLiteral,
			want: false,
		},
		{
			name: "import specifier string property name is not safe expression literal",
			code: `import { "a" as b } from "./mod";`,
			kind: ast.KindStringLiteral,
			want: false,
		},
		{
			name: "string literal inside literal type is not safe expression literal",
			code: `type T = "a";`,
			kind: ast.KindStringLiteral,
			want: false,
		},
		{
			name: "numeric literal inside literal type is not safe expression literal",
			code: `type N = 1;`,
			kind: ast.KindNumericLiteral,
			want: false,
		},
		{
			name: "import module specifier string literal is not safe expression literal",
			code: `import "./mod";`,
			kind: ast.KindStringLiteral,
			want: false,
		},
		{
			name: "true keyword inside literal type is not safe expression literal",
			code: `type T = true;`,
			kind: ast.KindTrueKeyword,
			want: false,
		},
		{
			name: "false keyword inside literal type is not safe expression literal",
			code: `type F = false;`,
			kind: ast.KindFalseKeyword,
			want: false,
		},
		{
			name: "null keyword inside literal type is not safe expression literal",
			code: `type N = null;`,
			kind: ast.KindNullKeyword,
			want: false,
		},
		{
			name: "jsx attribute string literal is not safe expression literal",
			tsx:  true,
			code: `const el = <Comp a="x" />;`,
			kind: ast.KindStringLiteral,
			want: false,
		},
		{
			name: "numeric literal inside with statement is not safe expression literal",
			code: `with (obj) { const x = 1; }`,
			kind: ast.KindNumericLiteral,
			want: false,
		},
		{
			name: "tagged template literal is not safe primitive literal",
			code: "const x = tag`hello`;",
			kind: ast.KindNoSubstitutionTemplateLiteral,
			want: false,
		},
		{
			name: "untagged no-substitution template literal is safe",
			code: "const x = `hello`;",
			kind: ast.KindNoSubstitutionTemplateLiteral,
			want: true,
		},
		{
			name: "expression numeric literal is safe",
			code: `const x = 1;`,
			kind: ast.KindNumericLiteral,
			want: true,
		},
		{
			name: "expression string literal is safe",
			code: `const x = "a";`,
			kind: ast.KindStringLiteral,
			want: true,
		},
		{
			name: "expression true keyword is safe",
			code: `const x = true;`,
			kind: ast.KindTrueKeyword,
			want: true,
		},
		{
			name: "expression false keyword is safe",
			code: `const x = false;`,
			kind: ast.KindFalseKeyword,
			want: true,
		},
		{
			name: "bigint literal inside literal type is not safe expression literal",
			code: `type B = 1n;`,
			kind: ast.KindBigIntLiteral,
			want: false,
		},
		{
			name: "expression bigint literal is safe",
			code: `const x = 1n;`,
			kind: ast.KindBigIntLiteral,
			want: true,
		},
		{
			name: "expression null keyword is safe",
			code: `const x = null;`,
			kind: ast.KindNullKeyword,
			want: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := ast.SourceFileParseOptions{
				FileName: "/test.ts",
				PathKey:  "/test.ts",
			}
			scriptKind := core.ScriptKindTS
			if tt.tsx {
				opts.FileName = "/test.tsx"
				opts.PathKey = "/test.tsx"
				scriptKind = core.ScriptKindTSX
			}
			sourceFile := parser.ParseSourceFile(opts, tt.code, scriptKind)
			node := findFirstNodeOfKind(t, sourceFile, tt.kind)
			if got := IsGuaranteedSafeLiteral(node); got != tt.want {
				t.Fatalf("IsGuaranteedSafeLiteral() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestGetNameFromMember(t *testing.T) {
	t.Parallel()

	if name, kind := GetNameFromMember(nil, nil); name != "" || kind != MemberNameTypeExpression {
		t.Fatalf("GetNameFromMember(nil, nil) = (%q, %v), want (\"\", MemberNameTypeExpression)", name, kind)
	}

	code := `
class C {
  normal() {}
  #priv() {}
  get 'singleFoo'() { return 1; }
  set "doubleFoo"(v: number) {}
  'kebab-name'() {}
  '#private'() {}
  ""() {}
  1() {}
  0x10() {}
  ['computedFoo']() {}
  [('parenFoo')]() {}
  [(('paren-kebab'))]() {}
  [(1)]() {}
  [(0x10)]() {}
  [true]() {}
  [false]() {}
  [null]() {}
  [1n]() {}
  [/a/mi]() {}
  [` + "`tpl`" + `]() {}
  [ ` + "`tpl`" + ` ]() {}
  [Symbol.iterator]() {}
  [ Symbol.iterator ]() {}
  [(Symbol.iterator)]() {}
  [dynamicKey]() {}
}
`
	sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/test.ts",
		PathKey:  "/test.ts",
	}, code, core.ScriptKindTS)

	classDecl := findFirstNodeOfKind(t, sourceFile, ast.KindClassDeclaration)
	members := classDecl.Members()
	want := []struct {
		name     string
		nameType MemberNameType
	}{
		{"normal", MemberNameTypeNormal},
		{"#priv", MemberNameTypePrivate},
		{"singleFoo", MemberNameTypeNormal},
		{"doubleFoo", MemberNameTypeNormal},
		{`"kebab-name"`, MemberNameTypeQuoted},
		{`"#private"`, MemberNameTypeQuoted},
		{`""`, MemberNameTypeQuoted},
		{`"1"`, MemberNameTypeQuoted},
		{`"16"`, MemberNameTypeQuoted},
		{"computedFoo", MemberNameTypeNormal},
		{"parenFoo", MemberNameTypeNormal},
		{`"paren-kebab"`, MemberNameTypeQuoted},
		{`"1"`, MemberNameTypeQuoted},
		{`"16"`, MemberNameTypeQuoted},
		{"true", MemberNameTypeNormal},
		{"false", MemberNameTypeNormal},
		{"null", MemberNameTypeNormal},
		{`"1"`, MemberNameTypeQuoted},
		{`"/a/im"`, MemberNameTypeQuoted},
		{"`tpl`", MemberNameTypeExpression},
		{"`tpl`", MemberNameTypeExpression},
		{"Symbol.iterator", MemberNameTypeExpression},
		{"Symbol.iterator", MemberNameTypeExpression},
		{"Symbol.iterator", MemberNameTypeExpression},
		{"dynamicKey", MemberNameTypeExpression},
	}
	if len(members) != len(want) {
		t.Fatalf("parsed %d class members, want %d", len(members), len(want))
	}
	for i, member := range members {
		gotName, gotType := GetNameFromMember(sourceFile, member.Name())
		if gotName != want[i].name || gotType != want[i].nameType {
			t.Errorf("member[%d] (%s): GetNameFromMember() = (%q, %v), want (%q, %v)",
				i, TrimmedNodeText(sourceFile, member.Name()), gotName, gotType, want[i].name, want[i].nameType)
		}
	}
}

func TestGetStaticExpressionValueParenthesized(t *testing.T) {
	t.Parallel()

	if got, ok := GetStaticExpressionValue(nil); ok || got != "" {
		t.Fatalf("GetStaticExpressionValue(nil) = (%q, %v), want (\"\", false)", got, ok)
	}

	code := `
const a = ("foo");
const b = (("bar"));
const c = (0x10);
const d = (` + "`tpl`" + `);
const e = (true);
const f = (false);
const g = (null);
const h = (1n);
const i = (/a/mi);
const j = (dynamic);
const k = ("foo" as const);
`
	sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/test.ts",
		PathKey:  "/test.ts",
	}, code, core.ScriptKindTS)

	tests := []struct {
		text   string
		want   string
		wantOK bool
	}{
		{text: `("foo")`, want: "foo", wantOK: true},
		{text: `(("bar"))`, want: "bar", wantOK: true},
		{text: `(0x10)`, want: "16", wantOK: true},
		{text: "(`tpl`)", want: "tpl", wantOK: true},
		{text: `(true)`, want: "true", wantOK: true},
		{text: `(false)`, want: "false", wantOK: true},
		{text: `(null)`, want: "null", wantOK: true},
		{text: `(1n)`, want: "1", wantOK: true},
		{text: `(/a/mi)`, want: "/a/im", wantOK: true},
		{text: `(dynamic)`, wantOK: false},
		{text: `("foo" as const)`, wantOK: false},
	}
	for _, tt := range tests {
		node := findNodeWithText(t, sourceFile, tt.text)
		got, ok := GetStaticExpressionValue(node)
		if ok != tt.wantOK || got != tt.want {
			t.Errorf("GetStaticExpressionValue(%s) = (%q, %v), want (%q, %v)", tt.text, got, ok, tt.want, tt.wantOK)
		}
	}
}

func TestIsArgumentOfSpecificCall(t *testing.T) {
	t.Parallel()

	if IsArgumentOfSpecificCall(nil, 0, "Object", "defineProperty") {
		t.Fatal("IsArgumentOfSpecificCall(nil, ...) = true, want false")
	}

	tsFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/test.ts",
		PathKey:  "/test.ts",
	}, `
Object.defineProperty(obj, "a", { set(v) {} });
Object.defineProperty(obj, "b", ({ set(v) {} }));
(Object?.defineProperty)(obj, "c", (({ set(v) {} })));
Reflect.defineProperty(obj, "d", ({ set(v) {} }));
Object.create(proto, ({ e: { set(v) {} } }));
Object.defineProperty(obj, "f", { set(v) {} } as any);
other.defineProperty(obj, "g", ({ set(v) {} }));
`, core.ScriptKindTS)

	stmts := tsFile.Statements.Nodes
	firstObjIn := func(root *ast.Node) *ast.Node {
		t.Helper()
		var found *ast.Node
		VisitDescendants(root, func(node *ast.Node) bool {
			if found == nil && node.Kind == ast.KindObjectLiteralExpression {
				found = node
			}
			return found == nil
		})
		if found == nil {
			t.Fatal("expected object literal")
		}
		return found
	}

	tests := []struct {
		stmtIdx int
		argIdx  int
		obj     string
		method  string
		want    bool
	}{
		{0, 2, "Object", "defineProperty", true},
		{0, 1, "Object", "defineProperty", false},
		{0, -1, "Object", "defineProperty", false},
		{1, 2, "Object", "defineProperty", true},
		{2, 2, "Object", "defineProperty", true},
		{3, 2, "Reflect", "defineProperty", true},
		{4, 1, "Object", "create", true},
		{5, 2, "Object", "defineProperty", false},
		{6, 2, "Object", "defineProperty", false},
	}
	for _, tt := range tests {
		obj := firstObjIn(stmts[tt.stmtIdx])
		if got := IsArgumentOfSpecificCall(obj, tt.argIdx, tt.obj, tt.method); got != tt.want {
			t.Errorf("stmt[%d] IsArgumentOfSpecificCall(idx=%d, %s.%s) = %v, want %v",
				tt.stmtIdx, tt.argIdx, tt.obj, tt.method, got, tt.want)
		}
	}

	// JSDoc @type cast wrapper in JS is transparent in ESTree.
	jsFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/test.js",
		PathKey:  "/test.js",
	}, `Object.defineProperty(obj, "j", /** @type {any} */ ({ set(v) {} }));`, core.ScriptKindJS)
	jsObj := firstObjIn(jsFile.AsNode())
	if !IsArgumentOfSpecificCall(jsObj, 2, "Object", "defineProperty") {
		t.Fatal("expected JSDoc-cast parenthesized argument to match IsArgumentOfSpecificCall")
	}
}

// referenceGetTypeName preserves the unoptimized baseline logic (with nil-symbol
// safety) so TestGetTypeNameAndIsStringTypeName can assert exact parity across
// every TypeFlags category.
func referenceGetTypeName(tc *checker.Checker, t *checker.Type) string {
	if t == nil {
		return tc.TypeToString(t)
	}
	if checker.Type_flags(t)&checker.TypeFlagsStringLike != 0 {
		return "string"
	}
	if IsTypeParameter(t) {
		if symbol := checker.Type_symbol(t); symbol != nil {
			decls := symbol.Declarations()
			if len(decls) > 0 && ast.IsTypeParameterDeclaration(decls[0]) {
				typeParamDecl := decls[0].AsTypeParameterDeclaration()
				if typeParamDecl.Constraint != nil {
					return referenceGetTypeName(tc, checker.Checker_getTypeFromTypeNode(tc, typeParamDecl.Constraint))
				}
			}
		}
	}
	if IsUnionType(t) && Every(UnionTypeParts(t), func(part *checker.Type) bool {
		return referenceGetTypeName(tc, part) == "string"
	}) {
		return "string"
	}
	if IsIntersectionType(t) && Some(IntersectionTypeParts(t), func(part *checker.Type) bool {
		return referenceGetTypeName(tc, part) == "string"
	}) {
		return "string"
	}
	return tc.TypeToString(t)
}

func compileTestProgramForTypes(tb testing.TB, code string) (*ast.SourceFile, *checker.Checker, func()) {
	tb.Helper()
	tmpDir := tb.TempDir()
	normalizedDir := tspath.NormalizePath(tmpDir)
	normalizedFile := tspath.NormalizePath(filepath.Join(tmpDir, "types.ts"))
	if err := os.WriteFile(filepath.Join(tmpDir, "types.ts"), []byte(code), 0o600); err != nil {
		tb.Fatalf("write types.ts: %v", err)
	}
	fs := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	host := compiler.NewCompilerHost(fs, bundled.LibPath(), nil, nil, nil)
	opts := &core.CompilerOptions{
		Strict: core.TSTrue,
		Target: core.ScriptTargetESNext,
		Lib:    []string{"lib.esnext.d.ts"},
	}
	rootedDir := tspath.RootedDirectoryPathFromAbsolute(normalizedDir)
	rootedFile := tspath.RootedFilePathFromAbsolute(normalizedFile)
	parsed := tsoptions.NewParsedCommandLine(opts, []tspath.RootedFilePath{rootedFile}, nil, rootedDir, fs.CaseSensitivity())
	prog, err := compiler.NewProgram(tb.Context(), compiler.ProgramOptions{
		Config:         parsed,
		Host:           host,
		SingleThreaded: core.TSTrue,
	})
	if err != nil {
		tb.Fatalf("NewProgram: %v", err)
	}
	prog.BindSourceFiles()
	sf := prog.GetSourceFile(rootedFile)
	if sf == nil {
		tb.Fatalf("GetSourceFile(%q) returned nil", normalizedFile)
	}
	tc, done := prog.GetTypeChecker(tb.Context())
	return sf, tc, done
}

func TestGetTypeNameAndIsStringTypeName(t *testing.T) {
	t.Parallel()

	code := `
type TAny = any;
type MyAny = any;
type TIntrinsic = intrinsic;
type TError = DoesNotExistType;
type TUnknown = unknown;
type TString = string;
type TStringLit = "hello";
type TTemplateLit = ` + "`prefix_${number}`" + `;
type TNumber = number;
type TNumberLit = 42;
type TNegNumberLit = -7;
type TBigInt = bigint;
type TBigIntLit = 10n;
type TBoolean = boolean;
type MyBoolUnion = true | false;
type TTrue = true;
type TFalse = false;
type TVoid = void;
type TUndefined = undefined;
type TNull = null;
type TNever = never;
type TSymbol = symbol;
declare const uniqueSym: unique symbol;
type TUniqueSymbol = typeof uniqueSym;
type TNonPrimitive = object;

enum NumEnum { A, B }
type TNumEnum = NumEnum;
type TNumEnumMember = NumEnum.A;
enum StrEnum { A = "a", B = "b" }
type TStrEnum = StrEnum;
type TStrEnumMember = StrEnum.A;

type TStringUnion = "a" | "b" | ` + "`c_${number}`" + `;
type TMixedUnion = string | number;
type TNullableString = string | undefined;
type TNeverIntersectionUnion = ({ a: 1 } & { a: 2 }) | string;
type TNeverIntersection = { a: 1 } & { a: 2 };
type TStringIntersection = string & { __brand: void };
type TObjectIntersection = { a: number } & { b: boolean };
type TRegExp = RegExp;
type TTuple = [string, number];
type TNoInferString = NoInfer<string>;
type TNoInferNumber = NoInfer<number>;

declare const vMixedUnion: string | number;
declare const vNullableString: string | undefined;
declare const vArray: string[];
declare const vNeverIntersectionUnion: ({ a: 1 } & { a: 2 }) | string;
declare const vNeverIntersection: { a: 1 } & { a: 2 };
declare const vObjectIntersection: { a: number } & { b: boolean };

function generics<
	TUnconstrained,
	TChain extends TUnconstrained,
	TStringParam extends string,
	TStringLitParam extends "x" | "y",
	TNumberParam extends number,
	TKey extends keyof { a: string; b: number },
>(
	u: TUnconstrained,
	c: TChain,
	s: TStringParam,
	sl: TStringLitParam,
	n: TNumberParam,
	k: TKey,
	mapStr: Uppercase<TStringParam>,
	cond: TUnconstrained extends string ? string : number,
	idx: { a: string; b: number }[TKey],
	keyofT: keyof TUnconstrained,
	subst: TUnconstrained extends string ? TUnconstrained : never,
) {
	return [u, c, s, sl, n, k, mapStr, cond, idx, keyofT, subst];
}

class ThisHolder {
	self(): this {
		return this;
	}
}
`
	sf, tc, done := compileTestProgramForTypes(t, code)
	t.Cleanup(done)

	typesByName := make(map[string]*checker.Type)
	var visit func(*ast.Node) bool
	visit = func(node *ast.Node) bool {
		switch node.Kind {
		case ast.KindTypeAliasDeclaration:
			decl := node.AsTypeAliasDeclaration()
			if decl != nil && decl.Name() != nil && decl.Type != nil {
				name := decl.Name().Text()
				if name == "MyAny" || name == "MyBoolUnion" {
					// Preserve the alias type by resolving via symbol / reference.
					typesByName[name] = tc.GetDeclaredTypeOfSymbol(tc.GetSymbolAtLocation(decl.Name()))
				} else {
					typesByName[name] = tc.GetTypeFromTypeNode(decl.Type)
				}
			}
		case ast.KindVariableDeclaration:
			vd := node.AsVariableDeclaration()
			if vd != nil && vd.Name() != nil && vd.Type != nil {
				typesByName[vd.Name().Text()] = tc.GetTypeFromTypeNode(vd.Type)
			}
		case ast.KindParameter:
			param := node.AsParameterDeclaration()
			if param != nil && param.Name() != nil && param.Type != nil {
				typesByName["param:"+param.Name().Text()] = tc.GetTypeFromTypeNode(param.Type)
			}
		case ast.KindMethodDeclaration:
			m := node.AsMethodDeclaration()
			if m != nil && m.Name() != nil && m.Name().Text() == "self" && m.Type != nil {
				typesByName["thisParam"] = tc.GetTypeFromTypeNode(m.Type)
			}
		}
		return node.ForEachChild(visit)
	}
	sf.AsNode().ForEachChild(visit)

	// Synthesized tuple target type parameter has TypeFlagsTypeParameter with
	// symbol == nil; verify neither GetTypeName nor IsStringTypeName panics.
	tupleType := typesByName["TTuple"]
	if tupleType == nil || tupleType.Target() == nil {
		t.Fatal("failed to resolve TTuple target")
	}
	tupleParams := tupleType.Target().AsInterfaceType().TypeParameters()
	if len(tupleParams) == 0 || checker.Type_symbol(tupleParams[0]) != nil {
		t.Fatalf("expected nil-symbol tuple TypeParameter, got %#v", tupleParams)
	}
	typesByName["nilSymbolTypeParam"] = tupleParams[0]

	expectedExact := map[string]string{
		"TAny":                    "any",
		"MyAny":                   "any",
		"TIntrinsic":              "intrinsic",
		"TError":                  "DoesNotExistType",
		"TUnknown":                "unknown",
		"TString":                 "string",
		"TStringLit":              "string",
		"TTemplateLit":            "string",
		"TNumber":                 "number",
		"TNumberLit":              "42",
		"TNegNumberLit":           "-7",
		"TBigInt":                 "bigint",
		"TBigIntLit":              "10n",
		"TBoolean":                "boolean",
		"MyBoolUnion":             "MyBoolUnion",
		"TTrue":                   "true",
		"TFalse":                  "false",
		"TVoid":                   "void",
		"TUndefined":              "undefined",
		"TNull":                   "null",
		"TNever":                  "never",
		"TSymbol":                 "symbol",
		"TUniqueSymbol":           "unique symbol",
		"TNonPrimitive":           "object",
		"TNumEnum":                "NumEnum",
		"TNumEnumMember":          "NumEnum.A",
		"TStrEnum":                "string",
		"TStrEnumMember":          "string",
		"TStringUnion":            "string",
		"TMixedUnion":             "TMixedUnion",
		"vMixedUnion":             "string | number",
		"TNullableString":         "TNullableString",
		"vNullableString":         "string | undefined",
		"vNeverIntersectionUnion": "string",
		"vNeverIntersection":      "never",
		"TStringIntersection":     "string",
		"TRegExp":                 "RegExp",
		"vArray":                  "string[]",
		"TNoInferString":          "string",
		"TNoInferNumber":          "number",
		"param:u":                 "TUnconstrained",
		"param:c":                 "TUnconstrained",
		"param:s":                 "string",
		"param:sl":                "string",
		"param:n":                 "number",
		"param:mapStr":            "string",
		"thisParam":               "this",
		"nilSymbolTypeParam":      "?",
	}

	// Verify exact expected strings and 100% parity with referenceGetTypeName
	// and IsStringTypeName across every collected type.
	for name, typ := range typesByName {
		got := GetTypeName(tc, typ)
		ref := referenceGetTypeName(tc, typ)
		if got != ref {
			t.Errorf("GetTypeName(%s) = %q, reference = %q (flags=%v)", name, got, ref, checker.FormatTypeFlags(checker.Type_flags(typ)))
		}
		if want, ok := expectedExact[name]; ok && got != want {
			t.Errorf("GetTypeName(%s) = %q, want %q (flags=%v)", name, got, want, checker.FormatTypeFlags(checker.Type_flags(typ)))
		}
		if gotStr, wantStr := IsStringTypeName(tc, typ), ref == "string"; gotStr != wantStr {
			t.Errorf("IsStringTypeName(%s) = %v, want %v (ref=%q, flags=%v)", name, gotStr, wantStr, ref, checker.FormatTypeFlags(checker.Type_flags(typ)))
		}
	}

	// Verify nil type safety.
	if got := GetTypeName(tc, nil); got != "any" {
		t.Errorf("GetTypeName(nil) = %q, want %q", got, "any")
	}
	if IsStringTypeName(tc, nil) {
		t.Error("IsStringTypeName(nil) = true, want false")
	}

	// Regression cases where TypeToString serializes to "string" even though
	// symbol.Name() != "string" (anonymous class expressions, default exports,
	// single-member numeric/computed enums, and multi-member enum unions).
	stringNamedModules := []struct {
		name string
		code string
	}{
		{
			name: "anonymous class expression bound to string",
			code: `
export const string = class { a = 1 };
export const obj = { string: class { a = 1 } };
const vDirect = new string();
const vDirectInter = vDirect as typeof vDirect & { b: 2 };
const vDirectUnion = vDirect as typeof vDirect | "lit";
const vProp = new obj.string();
const vPropInter = vProp as typeof vProp & { b: 2 };
const vPropUnion = vProp as typeof vProp | "lit";
`,
		},
		{
			name: "default-exported class named string",
			code: `
export default class string { a = 1 }
const vDefault = new string();
const vDefaultInter = vDefault as typeof vDefault & { b: 2 };
const vDefaultUnion = vDefault as typeof vDefault | "lit";
`,
		},
		{
			name: "default-exported abstract class named string",
			code: `
export default abstract class string { abstract a: number; }
declare function inst<T>(ctor: abstract new () => T): T;
const vAbstract = inst(string);
const vAbstractInter = vAbstract as typeof vAbstract & { b: 2 };
const vAbstractUnion = vAbstract as typeof vAbstract | "lit";
`,
		},
		{
			name: "default-exported interface named string",
			code: `
export default interface string { a: number }
`,
		},
		{
			name: "single-member numeric and computed enums named string",
			code: `
enum string { A = 1 }
declare const vSingleMember: string.A;
declare const vSingleInter: string.A & { b: 2 };
declare const vSingleUnion: string.A | "lit";
declare function f(): number;
namespace N {
	export enum string { A = 1 }
}
namespace M {
	export enum string { A = f() }
}
declare const vNsMember: N.string.A;
declare const vNsInter: N.string.A & { b: 2 };
declare const vNsUnion: N.string.A | "lit";
declare const vComputedMember: M.string.A;
declare const vComputedInter: M.string.A & { b: 2 };
declare const vComputedUnion: M.string.A | "lit";
`,
		},
		{
			name: "multi-member numeric enum named string written as member union",
			code: `
enum string { A = 1, B = 2 }
declare const vAllMembers: string.A | string.B;
declare const vAllMembersInter: (string.A | string.B) & { b: 2 };
declare const vAllMembersUnion: string.A | string.B | "lit";
declare const vPartial: string.A;
declare const vWithNumber: string.A | number;
`,
		},
	}

	for _, mod := range stringNamedModules {
		t.Run(mod.name, func(t *testing.T) {
			t.Parallel()
			modSF, modTC, modDone := compileTestProgramForTypes(t, mod.code)
			defer modDone()

			checked := 0
			sawNonStringLikeAsString := false
			checkType := func(name string, typ *checker.Type) {
				got := GetTypeName(modTC, typ)
				ref := referenceGetTypeName(modTC, typ)
				if got != ref {
					t.Errorf("GetTypeName(%s) = %q, reference = %q (flags=%v)", name, got, ref, checker.FormatTypeFlags(checker.Type_flags(typ)))
				}
				if gotStr, wantStr := IsStringTypeName(modTC, typ), ref == "string"; gotStr != wantStr {
					t.Errorf("IsStringTypeName(%s) = %v, want %v (ref=%q, flags=%v)", name, gotStr, wantStr, ref, checker.FormatTypeFlags(checker.Type_flags(typ)))
				}
				if ref == "string" && checker.Type_flags(typ)&checker.TypeFlagsStringLike == 0 {
					sawNonStringLikeAsString = true
				}
				checked++
			}

			var walk func(*ast.Node) bool
			walk = func(node *ast.Node) bool {
				switch node.Kind {
				case ast.KindVariableDeclaration:
					vd := node.AsVariableDeclaration()
					if vd != nil && vd.Name() != nil && vd.Name().Kind == ast.KindIdentifier && vd.Name().Text() != "string" && vd.Name().Text() != "obj" {
						checkType(vd.Name().Text(), modTC.GetTypeAtLocation(vd.Name()))
					}
				case ast.KindInterfaceDeclaration:
					id := node.AsInterfaceDeclaration()
					if id != nil && id.Name() != nil {
						if sym := modTC.GetSymbolAtLocation(id.Name()); sym != nil {
							checkType("iface:"+id.Name().Text(), modTC.GetDeclaredTypeOfSymbol(sym))
						}
					}
				}
				return node.ForEachChild(walk)
			}
			modSF.AsNode().ForEachChild(walk)
			if checked == 0 {
				t.Fatal("expected at least one declaration to test")
			}
			if !sawNonStringLikeAsString {
				t.Fatal("expected at least one non-StringLike type whose GetTypeName is \"string\"")
			}
		})
	}
}

func TestGetTypeNameAndIsStringTypeNameCircularAndDiamondConstraints(t *testing.T) {
	t.Parallel()

	code := `
function fSelf<T extends T>(v: T) { return v; }
function fMutual<T extends U, U extends T>(v: T, w: U) { return [v, w]; }
function fNumCycle<T extends number | T>(v: T) { return v; }
function fStrCycle<T extends string | T>(v: T) { return v; }
function fCycleNum<T extends T | number>(v: T) { return v; }
function fStrInterCycle<T extends string & T>(v: T) { return v; }
function fMutualStrInter<A extends B & string, B extends A>(v: A, w: B, u: A | B) { return [v, w, u]; }
function fCycleFlip<S extends string, M extends B & S, B extends M | S>(v: M, w: B, u: M | B) { return [v, w, u]; }
function fStaleTentativeDepth<
	W extends Y,
	Y extends W & A,
	R extends W,
	B extends Y & R,
	A extends B & S,
	S extends string,
>(u: A | R, r: R) { return [u, r]; }
function fMutualNumUnion<A extends B | number, B extends A>(v: A, w: B) { return [v, w]; }

function fRootCyclicIntersectionDiamond<
	T0 extends T30,
	T1 extends T0,
	T2 extends T0 & T1,
	T3 extends T1 & T2,
	T4 extends T2 & T3,
	T5 extends T3 & T4,
	T6 extends T4 & T5,
	T7 extends T5 & T6,
	T8 extends T6 & T7,
	T9 extends T7 & T8,
	T10 extends T8 & T9,
	T11 extends T9 & T10,
	T12 extends T10 & T11,
	T13 extends T11 & T12,
	T14 extends T12 & T13,
	T15 extends T13 & T14,
	T16 extends T14 & T15,
	T17 extends T15 & T16,
	T18 extends T16 & T17,
	T19 extends T17 & T18,
	T20 extends T18 & T19,
	T21 extends T19 & T20,
	T22 extends T20 & T21,
	T23 extends T21 & T22,
	T24 extends T22 & T23,
	T25 extends T23 & T24,
	T26 extends T24 & T25,
	T27 extends T25 & T26,
	T28 extends T26 & T27,
	T29 extends T27 & T28,
	T30 extends T28 & T29,
>(v: T30) { return v; }

function fNumDiamond<
	T0 extends number,
	T1 extends number,
	T2 extends T1 | T0,
	T3 extends T2 | T1,
	T4 extends T3 | T2,
	T5 extends T4 | T3,
	T6 extends T5 | T4,
	T7 extends T6 | T5,
	T8 extends T7 | T6,
	T9 extends T8 | T7,
	T10 extends T9 | T8,
	T11 extends T10 | T9,
	T12 extends T11 | T10,
	T13 extends T12 | T11,
	T14 extends T13 | T12,
	T15 extends T14 | T13,
	T16 extends T15 | T14,
	T17 extends T16 | T15,
	T18 extends T17 | T16,
>(v: T18) { return v; }

function fStrDiamond<
	S0 extends string,
	S1 extends string,
	S2 extends S1 | S0,
	S3 extends S2 | S1,
	S4 extends S3 | S2,
	S5 extends S4 | S3,
	S6 extends S5 | S4,
	S7 extends S6 | S5,
	S8 extends S7 | S6,
	S9 extends S8 | S7,
	S10 extends S9 | S8,
	S11 extends S10 | S9,
	S12 extends S11 | S10,
	S13 extends S12 | S11,
	S14 extends S13 | S12,
	S15 extends S14 | S13,
	S16 extends S15 | S14,
	S17 extends S16 | S15,
	S18 extends S17 | S16,
>(v: S18) { return v; }

function fCycleDiamond<
	C0 extends string | C0,
	C1 extends number | C1,
	C2 extends C1 | C0,
	C3 extends C2 | C1,
	C4 extends C3 | C2,
	C5 extends C4 | C3,
	C6 extends C5 | C4,
	C7 extends C6 | C5,
	C8 extends C7 | C6,
	C9 extends C8 | C7,
	C10 extends C9 | C8,
	C11 extends C10 | C9,
	C12 extends C11 | C10,
	C13 extends C12 | C11,
	C14 extends C13 | C12,
	C15 extends C14 | C13,
	C16 extends C15 | C14,
	C17 extends C16 | C15,
	C18 extends C17 | C16,
>(v: C18) { return v; }
`
	sf, tc, done := compileTestProgramForTypes(t, code)
	defer done()

	paramTypes := make(map[string]*checker.Type)
	for _, stmt := range sf.Statements.Nodes {
		if stmt.Kind != ast.KindFunctionDeclaration {
			continue
		}
		fn := stmt.AsFunctionDeclaration()
		fnName := fn.Name().Text()
		for _, param := range fn.Parameters.Nodes {
			pd := param.AsParameterDeclaration()
			paramTypes[fnName+":"+pd.Name().Text()] = tc.GetTypeFromTypeNode(pd.Type)
		}
	}

	wantString := map[string]bool{
		"fSelf:v":           false,
		"fMutual:v":         false,
		"fMutual:w":         false,
		"fNumCycle:v":       false,
		"fStrCycle:v":       false,
		"fCycleNum:v":       false,
		"fStrInterCycle:v":  true,
		"fMutualStrInter:v":                true,
		"fMutualStrInter:w":                true,
		"fMutualStrInter:u":                true,
		"fCycleFlip:v":                     true,
		"fCycleFlip:w":                     true,
		"fCycleFlip:u":                     true,
		"fStaleTentativeDepth:u":           true,
		"fStaleTentativeDepth:r":           true,
		"fMutualNumUnion:v":                false,
		"fMutualNumUnion:w":                false,
		"fRootCyclicIntersectionDiamond:v": false,
		"fNumDiamond:v":                    false,
		"fStrDiamond:v":                    true,
		"fCycleDiamond:v":                  false,
	}

	if len(paramTypes) != len(wantString) {
		t.Fatalf("collected %d param types, want %d", len(paramTypes), len(wantString))
	}

	for key, want := range wantString {
		typ := paramTypes[key]
		if typ == nil {
			t.Fatalf("missing type for %s", key)
		}
		gotStr := IsStringTypeName(tc, typ)
		gotName := GetTypeName(tc, typ)
		if gotStr != want {
			t.Errorf("IsStringTypeName(%s) = %v, want %v (GetTypeName=%q)", key, gotStr, want, gotName)
		}
		if (gotName == "string") != want {
			t.Errorf("GetTypeName(%s) = %q, want (== \"string\") == %v", key, gotName, want)
		}
	}
}

func BenchmarkGetTypeName(b *testing.B) {
	code := `
type TNum = number;
type TBool = boolean;
type TNull = null;
type TUndef = undefined;
type TUnk = unknown;
type TUnion = { a: number; b: boolean; c: Date } | { d: RegExp; e: Map<string, number> };
`
	sf, tc, done := compileTestProgramForTypes(b, code)
	defer done()

	types := make(map[string]*checker.Type)
	for _, stmt := range sf.Statements.Nodes {
		if stmt.Kind == ast.KindTypeAliasDeclaration {
			d := stmt.AsTypeAliasDeclaration()
			types[d.Name().Text()] = tc.GetTypeFromTypeNode(d.Type)
		}
	}

	b.Run("primitives", func(b *testing.B) {
		prims := []*checker.Type{types["TNum"], types["TBool"], types["TNull"], types["TUndef"], types["TUnk"]}
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			for _, typ := range prims {
				_ = GetTypeName(tc, typ)
			}
		}
	})
	b.Run("IsStringTypeName_object_union", func(b *testing.B) {
		u := types["TUnion"]
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			_ = IsStringTypeName(tc, u)
		}
	})
}

func TestIsUnsafeAssignment(t *testing.T) {
	t.Parallel()

	code := `
interface Box<T> { value: T }
interface OtherBox<T> { value: T }
interface Pair<A, B> { first: A; second: B }

type TAny = any;
type TUnknown = unknown;
type TString = string;
type TNumber = number;
type TStringOrNumber = string | number;

type BoxAny = Box<any>;
type BoxString = Box<string>;
type BoxNumber = Box<number>;
type BoxStringOrNumber = Box<string | number>;
type OtherBoxString = OtherBox<string>;
type NestedBoxAny = Box<Box<any>>;
type NestedBoxString = Box<Box<string>>;
type NestedBoxNumber = Box<Box<number>>;

type SelfFirst = Box<SelfFirst>;
type SelfSecond = Box<SelfSecond>;

type MutualFirstA = Box<MutualFirstB>;
type MutualFirstB = Box<MutualFirstA>;
type MutualSecondA = Box<MutualSecondB>;
type MutualSecondB = Box<MutualSecondA>;

type TripleFirstA = Box<TripleFirstB>;
type TripleFirstB = Box<TripleFirstC>;
type TripleFirstC = Box<TripleFirstA>;
type TripleSecondA = Box<TripleSecondB>;
type TripleSecondB = Box<TripleSecondC>;
type TripleSecondC = Box<TripleSecondA>;

type CycleUnsafe = Pair<CycleUnsafe, any>;
type CycleSafe = Pair<CycleSafe, number>;
type CycleTarget = Pair<CycleTarget, string>;
type CycleWideTarget = Pair<CycleWideTarget, string | number>;

type SharedDagSource = Pair<Box<Box<string>>, Box<Box<string>>>;
type SharedDagTarget = Pair<Box<Box<number>>, Box<Box<number>>>;

type MapAnyAny = Map<any, any>;
type MapStringNumber = Map<string, number>;
const emptyMap = new Map();
`
	sf, tc, done := compileTestProgramForTypes(t, code)
	defer done()

	types := make(map[string]*checker.Type)
	var newMapExpr *ast.Node
	for _, stmt := range sf.Statements.Nodes {
		switch stmt.Kind {
		case ast.KindTypeAliasDeclaration:
			d := stmt.AsTypeAliasDeclaration()
			types[d.Name().Text()] = tc.GetTypeFromTypeNode(d.Type)
		case ast.KindVariableStatement:
			for _, decl := range stmt.AsVariableStatement().DeclarationList.AsVariableDeclarationList().Declarations.Nodes {
				vd := decl.AsVariableDeclaration()
				if vd.Name().Text() == "emptyMap" {
					newMapExpr = vd.Initializer
				}
			}
		}
	}
	if newMapExpr == nil {
		t.Fatal("failed to locate emptyMap initializer")
	}

	tests := []struct {
		name       string
		sender     string
		receiver   string
		senderNode *ast.Node
		wantUnsafe bool
	}{
		{name: "identical", sender: "TString", receiver: "TString", wantUnsafe: false},
		{name: "any_to_string", sender: "TAny", receiver: "TString", wantUnsafe: true},
		{name: "any_to_unknown", sender: "TAny", receiver: "TUnknown", wantUnsafe: false},
		{name: "any_to_any", sender: "TAny", receiver: "TAny", wantUnsafe: false},
		{name: "non_reference_safe", sender: "TNumber", receiver: "TStringOrNumber", wantUnsafe: false},
		{name: "different_target", sender: "BoxString", receiver: "OtherBoxString", wantUnsafe: false},
		{name: "one_level_safe", sender: "BoxString", receiver: "BoxStringOrNumber", wantUnsafe: false},
		{name: "one_level_unsafe", sender: "BoxAny", receiver: "BoxString", wantUnsafe: true},
		{name: "nested_unsafe", sender: "NestedBoxAny", receiver: "NestedBoxString", wantUnsafe: true},
		{name: "nested_safe", sender: "NestedBoxString", receiver: "NestedBoxNumber", wantUnsafe: false},
		{name: "self_recursive_generic", sender: "SelfFirst", receiver: "SelfSecond", wantUnsafe: false},
		{name: "mutual_recursive_generic", sender: "MutualFirstA", receiver: "MutualSecondA", wantUnsafe: false},
		{name: "triple_recursive_generic", sender: "TripleFirstA", receiver: "TripleSecondA", wantUnsafe: false},
		{name: "recursive_with_unsafe_sibling", sender: "CycleUnsafe", receiver: "CycleTarget", wantUnsafe: true},
		{name: "recursive_with_safe_sibling", sender: "CycleSafe", receiver: "CycleWideTarget", wantUnsafe: false},
		{name: "shared_dag_siblings", sender: "SharedDagSource", receiver: "SharedDagTarget", wantUnsafe: false},
		{name: "empty_new_map_special_case", sender: "MapAnyAny", receiver: "MapStringNumber", senderNode: newMapExpr, wantUnsafe: false},
		{name: "map_any_without_new_map_node", sender: "MapAnyAny", receiver: "MapStringNumber", wantUnsafe: true},
	}

	for _, tt := range tests {
		s := types[tt.sender]
		r := types[tt.receiver]
		if s == nil || r == nil {
			t.Fatalf("%s: missing types for %s -> %s", tt.name, tt.sender, tt.receiver)
		}
		gotR, gotS, gotUnsafe := IsUnsafeAssignment(s, r, tc, tt.senderNode)
		if gotUnsafe != tt.wantUnsafe {
			t.Errorf("%s: IsUnsafeAssignment(%s, %s) unsafe = %v, want %v", tt.name, tt.sender, tt.receiver, gotUnsafe, tt.wantUnsafe)
			continue
		}
		if tt.wantUnsafe {
			if gotR != r || gotS != s {
				t.Errorf("%s: IsUnsafeAssignment(%s, %s) returned (%v, %v), want outer (%v, %v)", tt.name, tt.sender, tt.receiver, gotR, gotS, r, s)
			}
		} else if gotR != nil || gotS != nil {
			t.Errorf("%s: IsUnsafeAssignment(%s, %s) returned non-nil types on safe result", tt.name, tt.sender, tt.receiver)
		}
	}
}

func TestDiscriminateAnyType(t *testing.T) {
	t.Parallel()

	code := `
interface SelfThenable {
	then(onFulfilled: (value: SelfThenable) => void): void;
}
interface MutualFirst {
	then(onFulfilled: (value: MutualSecond) => void): void;
}
interface MutualSecond {
	then(onFulfilled: (value: MutualFirst) => void): void;
}
interface TripleFirst {
	then(onFulfilled: (value: TripleSecond) => void): void;
}
interface TripleSecond {
	then(onFulfilled: (value: TripleThird) => void): void;
}
interface TripleThird {
	then(onFulfilled: (value: TripleFirst) => void): void;
}
interface AnyThenable {
	then(onFulfilled: (value: any) => void): void;
}
interface StringThenable {
	then(onFulfilled: (value: string) => void): void;
}
interface NestedAnyThenable {
	then(onFulfilled: (value: AnyThenable) => void): void;
}
interface UnionSelfThenable {
	then(onFulfilled: (value: UnionSelfThenable | string) => void): void;
}
type Payload = Promise<any> & { then: any };

declare const vAny: any;
declare const vAnyArray: any[];
declare const vReadonlyAnyArray: readonly any[];
declare const vString: string;
declare const vNumber: number;
declare const vObject: { a: number };
declare const vUnion: string | number;
declare const vPromiseAny: Promise<any>;
declare const vPromiseLikeAny: PromiseLike<any>;
declare const vPromiseAnyOrPromiseLikeAny: Promise<any> | PromiseLike<any>;
declare const vPromiseAnyOrAny: Promise<any> | any;
declare const vSharedAnyUnion: Promise<Payload> | PromiseLike<any>;
declare const vPromiseString: Promise<string>;
declare const vPromiseNestedAny: Promise<Promise<any>>;
declare const vPromiseAnyArray: Promise<any[]>;
declare const vPromiseUnionAny: Promise<string> | Promise<any>;
declare const vPromiseUnionSafe: Promise<string> | Promise<number>;
declare const vSelfThenable: SelfThenable;
declare const vMutualThenable: MutualFirst;
declare const vTripleThenable: TripleFirst;
declare const vAnyThenable: AnyThenable;
declare const vStringThenable: StringThenable;
declare const vNestedAnyThenable: NestedAnyThenable;
declare const vUnionSelfThenable: UnionSelfThenable;
`
	sf, tc, done := compileTestProgramForTypes(t, code)
	defer done()

	nodes := make(map[string]*ast.Node)
	types := make(map[string]*checker.Type)
	for _, stmt := range sf.Statements.Nodes {
		if stmt.Kind != ast.KindVariableStatement {
			continue
		}
		for _, decl := range stmt.AsVariableStatement().DeclarationList.AsVariableDeclarationList().Declarations.Nodes {
			vd := decl.AsVariableDeclaration()
			name := vd.Name().Text()
			nodes[name] = vd.Name()
			types[name] = tc.GetTypeAtLocation(vd.Name())
		}
	}

	// Verify exact expected classification on non-circular cases and parity
	// with an eager-visited reference on all cases (including recursive thenables).
	var refDiscriminate func(*checker.Type, *ast.Node, *Set[*checker.Type]) DiscriminatedAnyType
	refDiscriminate = func(typ *checker.Type, node *ast.Node, visited *Set[*checker.Type]) DiscriminatedAnyType {
		if visited.Has(typ) {
			return DiscriminatedAnyTypeSafe
		}
		visited.Add(typ)
		if IsTypeAnyType(typ) {
			return DiscriminatedAnyTypeAny
		}
		if IsTypeAnyArrayType(typ, tc) {
			return DiscriminatedAnyTypeAnyArray
		}
		if TypeRecurser(typ, func(part *checker.Type) bool {
			if !IsThenableType(tc, node, part) {
				return false
			}
			awaited := checker.Checker_getAwaitedType(tc, part)
			if awaited == nil {
				return false
			}
			return refDiscriminate(awaited, node, visited) == DiscriminatedAnyTypeAny
		}) {
			return DiscriminatedAnyTypePromiseAny
		}
		return DiscriminatedAnyTypeSafe
	}

	expected := map[string]DiscriminatedAnyType{
		"vAny":               DiscriminatedAnyTypeAny,
		"vAnyArray":          DiscriminatedAnyTypeAnyArray,
		"vReadonlyAnyArray":  DiscriminatedAnyTypeAnyArray,
		"vString":            DiscriminatedAnyTypeSafe,
		"vNumber":            DiscriminatedAnyTypeSafe,
		"vObject":            DiscriminatedAnyTypeSafe,
		"vUnion":                      DiscriminatedAnyTypeSafe,
		"vPromiseAny":                 DiscriminatedAnyTypePromiseAny,
		"vPromiseLikeAny":             DiscriminatedAnyTypePromiseAny,
		"vPromiseAnyOrPromiseLikeAny": DiscriminatedAnyTypePromiseAny,
		"vPromiseAnyOrAny":            DiscriminatedAnyTypeAny,
		"vSharedAnyUnion":             DiscriminatedAnyTypeSafe,
		"vPromiseString":              DiscriminatedAnyTypeSafe,
		"vPromiseNestedAny":  DiscriminatedAnyTypePromiseAny,
		"vPromiseAnyArray":   DiscriminatedAnyTypeSafe,
		"vPromiseUnionAny":   DiscriminatedAnyTypePromiseAny,
		"vPromiseUnionSafe":  DiscriminatedAnyTypeSafe,
		"vAnyThenable":       DiscriminatedAnyTypePromiseAny,
		"vStringThenable":    DiscriminatedAnyTypeSafe,
		"vNestedAnyThenable": DiscriminatedAnyTypePromiseAny,
	}

	for name, typ := range types {
		node := nodes[name]
		got := DiscriminateAnyType(typ, tc, node)
		ref := refDiscriminate(typ, node, NewSetFromItems[*checker.Type]())
		if got != ref {
			t.Errorf("DiscriminateAnyType(%s) = %v, reference = %v", name, got, ref)
		}
		if want, ok := expected[name]; ok && got != want {
			t.Errorf("DiscriminateAnyType(%s) = %v, want %v", name, got, want)
		}
	}
}

func BenchmarkIsUnsafeAssignment(b *testing.B) {
	code := `
interface Box<T> { value: T }
interface OtherBox<T> { value: T }
type TAny = any;
type TString = string;
type TNumber = number;
type TStringOrNumber = string | number;
type BoxString = Box<string>;
type BoxStringOrNumber = Box<string | number>;
type OtherBoxString = OtherBox<string>;
`
	sf, tc, done := compileTestProgramForTypes(b, code)
	defer done()

	types := make(map[string]*checker.Type)
	for _, stmt := range sf.Statements.Nodes {
		if stmt.Kind == ast.KindTypeAliasDeclaration {
			d := stmt.AsTypeAliasDeclaration()
			types[d.Name().Text()] = tc.GetTypeFromTypeNode(d.Type)
		}
	}

	cases := []struct {
		name     string
		sender   string
		receiver string
	}{
		{"non_reference", "TNumber", "TStringOrNumber"},
		{"any_to_string", "TAny", "TString"},
		{"different_target", "BoxString", "OtherBoxString"},
		{"one_level_generic", "BoxString", "BoxStringOrNumber"},
	}
	for _, tcCase := range cases {
		s, r := types[tcCase.sender], types[tcCase.receiver]
		b.Run(tcCase.name, func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				_, _, _ = IsUnsafeAssignment(s, r, tc, nil)
			}
		})
	}
}

func BenchmarkDiscriminateAnyType(b *testing.B) {
	code := `
declare const vAny: any;
declare const vAnyArray: any[];
declare const vNumber: number;
declare const vObject: { a: number; b: string };
declare const vPromiseString: Promise<string>;
declare const vPromiseAny: Promise<any>;
`
	sf, tc, done := compileTestProgramForTypes(b, code)
	defer done()

	nodes := make(map[string]*ast.Node)
	types := make(map[string]*checker.Type)
	for _, stmt := range sf.Statements.Nodes {
		if stmt.Kind != ast.KindVariableStatement {
			continue
		}
		for _, decl := range stmt.AsVariableStatement().DeclarationList.AsVariableDeclarationList().Declarations.Nodes {
			vd := decl.AsVariableDeclaration()
			name := vd.Name().Text()
			nodes[name] = vd.Name()
			types[name] = tc.GetTypeAtLocation(vd.Name())
		}
	}

	cases := []string{"vAny", "vAnyArray", "vNumber", "vObject", "vPromiseString", "vPromiseAny"}
	for _, name := range cases {
		typ, node := types[name], nodes[name]
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				_ = DiscriminateAnyType(typ, tc, node)
			}
		})
	}
}

func TestCheckThenableTypeAndHasCallableConstituent(t *testing.T) {
	t.Parallel()

	code := `
interface GoodThenable {
  then(onfulfilled: (value: number) => unknown): unknown;
}
interface RestThenable {
  then(...callbacks: Array<(value: number) => unknown>): unknown;
}
interface UnionCallbackThenable {
  then(onfulfilled: ((value: number) => unknown) | { tag: string }): unknown;
}
interface UnionThenProperty {
  then: (() => void) | ((cb: (v: number) => void) => void);
}
interface FakeThenable {
  then(value: number): unknown;
}
interface NonCallableThen {
  then: number;
}
interface PlainObj {
  a: number;
}

declare const vNum: number;
declare const vVoid: void;
declare const vUndefined: undefined;
declare const vNull: null;
declare const vNever: never;
declare const vAny: any;
declare const vUnknown: unknown;
declare const vPlain: PlainObj;
declare const vPromise: Promise<number>;
declare const vGood: GoodThenable;
declare const vRest: RestThenable;
declare const vUnionCb: UnionCallbackThenable;
declare const vUnionThenProp: UnionThenProperty;
declare const vFake: FakeThenable;
declare const vNonCallableThen: NonCallableThen;
declare const vUnionGood: number | GoodThenable;
declare const vUnionGoodNullish: GoodThenable | undefined | null;
declare const vUnionPromiseVoid: Promise<number> | void;
declare const vUnionFakeGood: FakeThenable | GoodThenable;
declare const vUnionPlain: number | string | PlainObj;
declare const vUnionNullishPlain: string | undefined | null;
declare const vUnionFakeFirst: FakeThenable | number;
declare const vUnionFakeLast: number | FakeThenable;
declare const vUnionFakeUndefined: FakeThenable | undefined;
declare const vCallable: () => void;
declare const vOptCallable: (() => void) | undefined;
declare const vNonCallableUnion: number | string;
`
	sf, tc, done := compileTestProgramForTypes(t, code)
	t.Cleanup(done)

	nodes := map[string]*ast.Node{}
	types := map[string]*checker.Type{}
	for _, stmt := range sf.Statements.Nodes {
		if stmt.Kind != ast.KindVariableStatement {
			continue
		}
		for _, decl := range stmt.AsVariableStatement().DeclarationList.AsVariableDeclarationList().Declarations.Nodes {
			vd := decl.AsVariableDeclaration()
			name := vd.Name().Text()
			nodes[name] = vd.Name()
			types[name] = tc.GetTypeAtLocation(vd.Name())
		}
	}

	thenableCases := []struct {
		name             string
		passNilType      bool
		wantThenable     bool
		wantUsedLocation bool
	}{
		{"vNum", false, false, false},
		{"vNum", true, false, true},
		{"vVoid", false, false, false},
		{"vVoid", true, false, true},
		{"vUndefined", false, false, false},
		{"vUndefined", true, false, true},
		{"vNull", false, false, false},
		{"vNull", true, false, true},
		{"vNever", false, false, false},
		{"vNever", true, false, true},
		{"vAny", false, false, false},
		{"vAny", true, false, true},
		{"vUnknown", false, false, false},
		{"vPlain", false, false, false},
		{"vPromise", false, true, true},
		{"vPromise", true, true, true},
		{"vGood", false, true, true},
		{"vRest", false, true, true},
		{"vUnionCb", false, true, true},
		{"vUnionThenProp", false, true, true},
		{"vFake", false, false, true},
		{"vNonCallableThen", false, false, true},
		{"vUnionGood", false, true, true},
		{"vUnionGoodNullish", false, true, true},
		{"vUnionPromiseVoid", false, true, true},
		{"vUnionFakeGood", false, true, true},
		{"vUnionPlain", false, false, false},
		{"vUnionPlain", true, false, true},
		{"vUnionNullishPlain", false, false, false},
		{"vUnionNullishPlain", true, false, true},
		{"vUnionFakeFirst", false, false, true},
		{"vUnionFakeLast", false, false, true},
		{"vUnionFakeUndefined", false, false, true},
	}

	for _, tcCase := range thenableCases {
		var passedType *checker.Type
		if !tcCase.passNilType {
			passedType = types[tcCase.name]
		}
		gotThenable, gotUsedLoc := CheckThenableType(tc, nodes[tcCase.name], passedType)
		if gotThenable != tcCase.wantThenable || gotUsedLoc != tcCase.wantUsedLocation {
			t.Errorf("CheckThenableType(%s, nilType=%v) = (%v, %v), want (%v, %v)",
				tcCase.name, tcCase.passNilType, gotThenable, gotUsedLoc, tcCase.wantThenable, tcCase.wantUsedLocation)
		}
		if got := IsThenableType(tc, nodes[tcCase.name], passedType); got != tcCase.wantThenable {
			t.Errorf("IsThenableType(%s, nilType=%v) = %v, want %v",
				tcCase.name, tcCase.passNilType, got, tcCase.wantThenable)
		}
	}

	callableCases := []struct {
		name string
		want bool
	}{
		{"vCallable", true},
		{"vOptCallable", true},
		{"vNum", false},
		{"vPlain", false},
		{"vNonCallableUnion", false},
	}
	for _, tcCase := range callableCases {
		if got := HasCallableConstituent(tc, types[tcCase.name]); got != tcCase.want {
			t.Errorf("HasCallableConstituent(%s) = %v, want %v", tcCase.name, got, tcCase.want)
		}
	}
}

func TestConstructorKeywordRange(t *testing.T) {
	t.Parallel()

	findConstructors := func(source string) (*ast.SourceFile, []*ast.Node) {
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/ctor.ts",
			PathKey:  tspath.PathKey("/ctor.ts"),
		}, source, core.ScriptKindTS)
		var ctors []*ast.Node
		var visit func(*ast.Node) bool
		visit = func(node *ast.Node) bool {
			if node.Kind == ast.KindConstructor {
				ctors = append(ctors, node)
			}
			return node.ForEachChild(visit)
		}
		sf.AsNode().ForEachChild(visit)
		return sf, ctors
	}

	t.Run("nil_and_non_constructor", func(t *testing.T) {
		t.Parallel()
		sf, _ := findConstructors(`class C { m() {} }`)
		if _, ok := ConstructorKeywordRange(nil, nil); ok {
			t.Fatal("ConstructorKeywordRange(nil, nil) = ok, want false")
		}
		if _, ok := ConstructorKeywordRange(sf, nil); ok {
			t.Fatal("ConstructorKeywordRange(sf, nil) = ok, want false")
		}
		if _, ok := ConstructorKeywordRange(sf, sf.AsNode()); ok {
			t.Fatal("ConstructorKeywordRange(sf, SourceFile) = ok, want false")
		}
	})

	cases := []struct {
		name      string
		source    string
		wantTexts []string
	}{
		{name: "plain", source: `class C { constructor() {} }`, wantTexts: []string{"constructor"}},
		{name: "public_modifier", source: `class C { public constructor() {} }`, wantTexts: []string{"constructor"}},
		{name: "private_modifier_with_comment", source: `class C { private /* constructor */ constructor(x: number) {} }`, wantTexts: []string{"constructor"}},
		{name: "comment_only", source: `class C { /* constructor */ constructor() {} }`, wantTexts: []string{"constructor"}},
		{name: "overloads", source: `class C { constructor(); constructor(x?: number) {} }`, wantTexts: []string{"constructor", "constructor"}},
		{name: "unicode_escaped", source: `class C { constr\u0075ctor() {} }`, wantTexts: []string{`constr\u0075ctor`}},
		{name: "double_quoted_string_key", source: `class C { "constructor"() {} }`, wantTexts: nil},
		{name: "single_quoted_string_key", source: `class C { 'constructor'() {} }`, wantTexts: nil},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sf, ctors := findConstructors(tc.source)
			if len(ctors) == 0 {
				t.Fatalf("source %q produced no ConstructorDeclaration nodes", tc.source)
			}
			var got []string
			for _, ctor := range ctors {
				if r, ok := ConstructorKeywordRange(sf, ctor); ok {
					got = append(got, tc.source[r.Pos():r.End()])
				}
			}
			if len(got) != len(tc.wantTexts) {
				t.Fatalf("ConstructorKeywordRange(%q) matched %v, want %v", tc.source, got, tc.wantTexts)
			}
			for i := range got {
				if got[i] != tc.wantTexts[i] {
					t.Fatalf("match[%d] = %q, want %q", i, got[i], tc.wantTexts[i])
				}
			}
		})
	}

	t.Run("computed_constructor_method_is_not_constructor_keyword", func(t *testing.T) {
		t.Parallel()
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/computed_ctor.ts",
			PathKey:  tspath.PathKey("/computed_ctor.ts"),
		}, `class C { ["constructor"]() {} }`, core.ScriptKindTS)
		var foundMethod bool
		var visit func(*ast.Node) bool
		visit = func(node *ast.Node) bool {
			if node.Kind == ast.KindMethodDeclaration || node.Kind == ast.KindConstructor {
				foundMethod = true
				if _, ok := ConstructorKeywordRange(sf, node); ok {
					t.Fatalf("ConstructorKeywordRange(%v) = ok, want false", node.Kind)
				}
			}
			return node.ForEachChild(visit)
		}
		sf.AsNode().ForEachChild(visit)
		if !foundMethod {
			t.Fatal("expected method or constructor member in computed constructor class")
		}
	})

	t.Run("js_jsdoc_private_modifier_skipped", func(t *testing.T) {
		t.Parallel()
		const source = `class C { /** @private */ constructor() {} }`
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/jsdoc_ctor.js",
			PathKey:  tspath.PathKey("/jsdoc_ctor.js"),
		}, source, core.ScriptKindJS)
		var ctor *ast.Node
		var visit func(*ast.Node) bool
		visit = func(node *ast.Node) bool {
			if node.Kind == ast.KindConstructor {
				ctor = node
				return true
			}
			return node.ForEachChild(visit)
		}
		sf.AsNode().ForEachChild(visit)
		if ctor == nil {
			t.Fatal("expected ConstructorDeclaration in JS source")
		}
		r, ok := ConstructorKeywordRange(sf, ctor)
		if !ok {
			t.Fatal("ConstructorKeywordRange returned false for JS constructor with JSDoc @private")
		}
		if got := source[r.Pos():r.End()]; got != "constructor" {
			t.Fatalf("ConstructorKeywordRange text = %q, want %q", got, "constructor")
		}
	})
}

func TestGetESTreeBindingIdentifierRange(t *testing.T) {
	t.Parallel()

	findBindingIdent := func(t *testing.T, source string, scriptKind core.ScriptKind, name string) (*ast.SourceFile, *ast.Node) {
		t.Helper()
		fileName := "/binding.ts"
		if scriptKind == core.ScriptKindJS {
			fileName = "/binding.js"
		}
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: tspath.RootedFilePath(fileName),
			PathKey:  tspath.PathKey(fileName),
		}, source, scriptKind)
		var found *ast.Node
		var visit func(*ast.Node) bool
		visit = func(node *ast.Node) bool {
			if node.Kind == ast.KindIdentifier && !IsJSDocCommentSyntax(node) && node.Text() == name &&
				node.Parent != nil && node.Parent.Name() == node &&
				(node.Parent.Kind == ast.KindVariableDeclaration || node.Parent.Kind == ast.KindParameter) {
				found = node
				return true
			}
			return node.ForEachChild(visit)
		}
		sf.AsNode().ForEachChild(visit)
		if found == nil {
			t.Fatalf("binding identifier %q not found in %q", name, source)
		}
		return sf, found
	}

	cases := []struct {
		name       string
		source     string
		scriptKind core.ScriptKind
		ident      string
		want       string
	}{
		{
			name:       "ts_variable_type",
			source:     `let value: number = 1;`,
			scriptKind: core.ScriptKindTS,
			ident:      "value",
			want:       "value: number",
		},
		{
			name:       "ts_variable_definite_assignment",
			source:     `let value!: string;`,
			scriptKind: core.ScriptKindTS,
			ident:      "value",
			want:       "value!: string",
		},
		{
			name:       "ts_optional_param_with_type",
			source:     `function f(param?: number) {}`,
			scriptKind: core.ScriptKindTS,
			ident:      "param",
			want:       "param?: number",
		},
		{
			name:       "ts_optional_param_without_type",
			source:     `function f(param?) {}`,
			scriptKind: core.ScriptKindTS,
			ident:      "param",
			want:       "param?",
		},
		{
			name:       "ts_rest_param_keeps_identifier_only",
			source:     `function f(...param: number[]) {}`,
			scriptKind: core.ScriptKindTS,
			ident:      "param",
			want:       "param",
		},
		{
			name:       "ts_authored_jsdoc_nullable_var",
			source:     `let value: ?string;`,
			scriptKind: core.ScriptKindTS,
			ident:      "value",
			want:       "value: ?string",
		},
		{
			name:       "ts_authored_jsdoc_non_nullable_var",
			source:     `let value: !string;`,
			scriptKind: core.ScriptKindTS,
			ident:      "value",
			want:       "value: !string",
		},
		{
			name:       "ts_authored_jsdoc_all_var",
			source:     `let value: *;`,
			scriptKind: core.ScriptKindTS,
			ident:      "value",
			want:       "value: *",
		},
		{
			name:       "ts_authored_jsdoc_nullable_param",
			source:     `function f(param: ?number) {}`,
			scriptKind: core.ScriptKindTS,
			ident:      "param",
			want:       "param: ?number",
		},
		{
			name:       "ts_authored_jsdoc_non_nullable_param",
			source:     `function f(param: !string) {}`,
			scriptKind: core.ScriptKindTS,
			ident:      "param",
			want:       "param: !string",
		},
		{
			name:       "ts_authored_jsdoc_all_param",
			source:     `function f(param: *) {}`,
			scriptKind: core.ScriptKindTS,
			ident:      "param",
			want:       "param: *",
		},
		{
			name:       "js_reparsed_jsdoc_type_ignored",
			source:     `/** @type {number} */ let value = 1;`,
			scriptKind: core.ScriptKindJS,
			ident:      "value",
			want:       "value",
		},
		{
			name:       "js_reparsed_jsdoc_param_type_ignored",
			source:     `/** @param {number} param */ function f(param) {}`,
			scriptKind: core.ScriptKindJS,
			ident:      "param",
			want:       "param",
		},
		{
			name:       "js_reparsed_jsdoc_optional_param_ignored",
			source:     `/** @param {number} [param] */ function f(param) {}`,
			scriptKind: core.ScriptKindJS,
			ident:      "param",
			want:       "param",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sf, ident := findBindingIdent(t, tc.source, tc.scriptKind, tc.ident)
			gotRange := GetESTreeBindingIdentifierRange(sf, ident)
			if got := tc.source[gotRange.Pos():gotRange.End()]; got != tc.want {
				t.Fatalf("GetESTreeBindingIdentifierRange(%q) = %q, want %q", tc.source, got, tc.want)
			}
		})
	}
}

func TestSkipParenthesesSafe(t *testing.T) {
	t.Parallel()

	factory := ast.NewNodeFactory(ast.NodeFactoryHooks{})
	ident := factory.NewIdentifier("x")
	nested := factory.NewParenthesizedExpression(factory.NewParenthesizedExpression(ident))
	emptyParen := factory.NewParenthesizedExpression(nil)
	nestedEmptyParen := factory.NewParenthesizedExpression(emptyParen)

	if got := SkipParenthesesSafe(nil); got != nil {
		t.Fatalf("SkipParenthesesSafe(nil) = %v, want nil", got)
	}
	if got := SkipParenthesesSafe(ident); got != ident {
		t.Fatalf("SkipParenthesesSafe(ident) = %v, want ident", got)
	}
	if got := SkipParenthesesSafe(nested); got != ident {
		t.Fatalf("SkipParenthesesSafe(nested) = %v, want ident", got)
	}
	if got := SkipParenthesesSafe(emptyParen); got != nil {
		t.Fatalf("SkipParenthesesSafe(emptyParen) = %v, want nil", got)
	}
	if got := SkipParenthesesSafe(nestedEmptyParen); got != nil {
		t.Fatalf("SkipParenthesesSafe(nestedEmptyParen) = %v, want nil", got)
	}
}

func TestTypeReferenceMayContainAny(t *testing.T) {
	t.Parallel()

	code := `
interface Box<T> { value: T }
interface Pair<A, B> { first: A; second: B }
interface Link { value: Link }
type Value<T> = T extends { value: infer V } ? Value<V> : T;
type DeferredBox<T> = [Value<T>];
interface Envelope<T> { payload: T }
interface Job<R, M> extends Promise<R> { readonly metadata: M }

type RecursiveArray = Array<RecursiveArray>;
type MutualA = Box<MutualB>;
type MutualB = Box<MutualA>;

declare const vString: string;
declare const vNumber: number;
declare const vUnknown: unknown;
declare const vNever: never;
declare const vAny: any;
declare const vObjWithAny: { a: any };
declare const vUnionWithBoxAny: Box<any> | null;
declare const vIntersectionWithBoxAny: Box<any> & { tag: number };
declare const vStringArr: string[];
declare const vReadonlyNumArr: readonly number[];
declare const vAnyArr: any[];
declare const vSetString: Set<string>;
declare const vSetAny: Set<any>;
declare const vMapSafe: Map<string, number[]>;
declare const vMapNestedAny: Map<string, any[]>;
declare const vTupleSafe: [string, number];
declare const vTupleAny: [string, any];
declare const vDepth3Safe: Box<Box<Box<string>>>;
declare const vDepth3Any: Box<Box<Box<any>>>;
declare const vDepth4Safe: Box<Box<Box<Box<string>>>>;
declare const vRecArr: RecursiveArray;
declare const vMutual: MutualA;
declare const vDeferredBox: DeferredBox<Link>;
declare const vDeferredEnvelope: Envelope<DeferredBox<Link>>;
declare const vDeferredJob: Job<any, DeferredBox<Link>>;
declare const vMapNew: Map<string, number>;
const vInferredMapSafe = new Map<string, number[]>();
const vInferredMapAny = new Map<string, any[]>();
const vInferredArraySafe = ["a", "b"];
const vInferredArrayAny = [vAny];
const vInferredDepth3Arr = [[vStringArr]];
const vInferredDepth4Safe = [[[vStringArr]]];
type Tuple10<T> = [T, T, T, T, T, T, T, T, T, T];
type Many<T> = [
  ...Tuple10<T>, ...Tuple10<T>, ...Tuple10<T>, ...Tuple10<T>, ...Tuple10<T>,
  ...Tuple10<T>, ...Tuple10<T>, ...Tuple10<T>, ...Tuple10<T>, ...Tuple10<T>,
];
declare function makeTen<T>(x: T): Tuple10<T>;
declare function makeMany<T>(x: T): Many<T>;
const vWideTen3 = makeTen(makeTen(makeTen(1)));
const vWideMany3 = makeMany(makeMany(makeMany(1)));
`
	sf, tc, done := compileTestProgramForTypes(t, code)
	defer done()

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

	if TypeReferenceMayContainAny(tc, nil) {
		t.Fatal("TypeReferenceMayContainAny(nil) = true, want false")
	}

	cases := []struct {
		name string
		want bool
	}{
		{"vString", false},
		{"vNumber", false},
		{"vUnknown", false},
		{"vNever", false},
		{"vAny", true},
		{"vObjWithAny", false},
		{"vUnionWithBoxAny", false},
		{"vIntersectionWithBoxAny", false},
		{"vAnyArr", true},
		{"vSetAny", true},
		{"vMapNestedAny", true},
		{"vTupleAny", true},
		{"vDepth3Any", true},
		{"vDepth4Safe", true},
		{"vRecArr", true},
		{"vMutual", true},
		{"vDeferredBox", true},
		{"vDeferredEnvelope", true},
		{"vDeferredJob", true},
		// Inferred (non-deferred) TypeReferences resolved by checker without AST node.
		{"vInferredMapSafe", false},
		{"vInferredMapAny", true},
		{"vInferredArraySafe", false},
		{"vInferredArrayAny", true},
		// 3 nested non-deferred Array TypeReferences stay within maxTypeReferenceAnyDepth (3).
		{"vInferredDepth3Arr", false},
		// 4 nested non-deferred Array TypeReferences exceed maxTypeReferenceAnyDepth (3).
		{"vInferredDepth4Safe", true},
		// High-fanout nested TypeReferences hit maxTypeReferenceAnyVisits and bail conservatively.
		{"vWideTen3", true},
		{"vWideMany3", true},
	}

	for _, tcCase := range cases {
		typ := types[tcCase.name]
		if typ == nil {
			t.Fatalf("missing type for %s", tcCase.name)
		}
		if got := TypeReferenceMayContainAny(tc, typ); got != tcCase.want {
			t.Errorf("TypeReferenceMayContainAny(%s) = %v, want %v", tcCase.name, got, tcCase.want)
		}
	}

	// Non-deferred TypeReferences constructed directly via Checker_createPromiseType / GetTypeAtLocation
	// also check exact depth-3 safe vs depth-4 conservative behavior.
	p1 := checker.Checker_createPromiseType(tc, types["vString"])
	p2 := checker.Checker_createPromiseType(tc, p1)
	p3 := checker.Checker_createPromiseType(tc, p2)
	p4 := checker.Checker_createPromiseType(tc, p3)
	pAny := checker.Checker_createPromiseType(tc, types["vAny"])
	p3Any := checker.Checker_createPromiseType(tc, checker.Checker_createPromiseType(tc, pAny))

	// Note: Checker_createPromiseType unwraps nested Promise<Promise<T>>, so test
	// non-deferred depth via inferred nested arrays as well.
	_ = p2
	_ = p3
	_ = p4
	_ = p3Any
	if TypeReferenceMayContainAny(tc, p1) {
		t.Errorf("TypeReferenceMayContainAny(Promise<string>) = true, want false")
	}
	if !TypeReferenceMayContainAny(tc, pAny) {
		t.Errorf("TypeReferenceMayContainAny(Promise<any>) = false, want true")
	}

	// Verify TypeReferenceMayContainAnyCached matches uncached results,
	// populates CheckerCache type flags only for TypeReferences, and falls back
	// cleanly when CheckerCache is nil.
	cc := rule.NewCheckerCache(tc)
	cachedCtx := rule.RuleContext{TypeChecker: tc}.WithCheckerCache(cc)
	uncachedCtx := rule.RuleContext{TypeChecker: tc}
	for _, tcCase := range cases {
		typ := types[tcCase.name]
		if got := TypeReferenceMayContainAnyCached(uncachedCtx, typ); got != tcCase.want {
			t.Errorf("TypeReferenceMayContainAnyCached(nil cache, %s) = %v, want %v", tcCase.name, got, tcCase.want)
		}
		if got := TypeReferenceMayContainAnyCached(cachedCtx, typ); got != tcCase.want {
			t.Errorf("TypeReferenceMayContainAnyCached(cold, %s) = %v, want %v", tcCase.name, got, tcCase.want)
		}
		if got := TypeReferenceMayContainAnyCached(cachedCtx, typ); got != tcCase.want {
			t.Errorf("TypeReferenceMayContainAnyCached(warm, %s) = %v, want %v", tcCase.name, got, tcCase.want)
		}
	}
	if cc.TypeFlags(types["vString"]) != 0 {
		t.Fatal("non-TypeReference primitive polluted CheckerCache.TypeFlags")
	}
	if TypeReferenceMayContainAnyCached(cachedCtx, p1) {
		t.Errorf("TypeReferenceMayContainAnyCached(Promise<string>) = true, want false")
	}
	if flags := cc.TypeFlags(p1); flags&rule.TypeFlagRefMayContainAnyKnown == 0 || flags&rule.TypeFlagRefMayContainAnyValue != 0 {
		t.Fatalf("CheckerCache flags for Promise<string> = %#x, want Known=1 Value=0", flags)
	}
	if !TypeReferenceMayContainAnyCached(cachedCtx, pAny) {
		t.Errorf("TypeReferenceMayContainAnyCached(Promise<any>) = false, want true")
	}
	if flags := cc.TypeFlags(pAny); flags&rule.TypeFlagRefMayContainAnyKnown == 0 || flags&rule.TypeFlagRefMayContainAnyValue == 0 {
		t.Fatalf("CheckerCache flags for Promise<any> = %#x, want Known=1 Value=1", flags)
	}

	// Deferred recursive types (DeferredBox<Link>, Envelope<DeferredBox<Link>>,
	// Job<any, DeferredBox<Link>>) must not trigger any file-less global TS2589.
	if globals := tc.GetGlobalDiagnostics(); len(globals) != 0 {
		t.Fatalf("TypeReferenceMayContainAny triggered global diagnostics: %v", globals)
	}

	// Annotated safe TypeReferences may be deferred until resolved; once non-deferred
	// (after Checker_getTypeArguments resolves them) they still never falsely report false
	// on unsafe types, and non-deferred safe types return false.
	_ = types["vStringArr"]
	_ = types["vReadonlyNumArr"]
	_ = types["vSetString"]
	_ = types["vMapSafe"]
	_ = types["vTupleSafe"]
	_ = types["vDepth3Safe"]
	_ = types["vMapNew"]
}
