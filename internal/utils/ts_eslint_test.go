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
