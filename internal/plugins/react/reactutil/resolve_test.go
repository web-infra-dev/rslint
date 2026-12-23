package reactutil

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/plugins/react/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
	scopeAnalysis "github.com/web-infra-dev/rslint/internal/utils/scopeanalysis"
)

func createTypedProgram(t *testing.T, files map[string]string, mainFile string) (*ast.SourceFile, *checker.Checker, func()) {
	t.Helper()
	rootDir := fixtures.GetRootDir()
	overlay := make(map[string]string, len(files)+1)
	fileNames := make([]string, 0, len(files))
	for name, content := range files {
		overlay[tspath.ResolvePath(rootDir.Dir, name)] = content
		fileNames = append(fileNames, name)
	}
	slices.Sort(fileNames)
	tsconfigBytes, err := json.Marshal(map[string]any{
		"compilerOptions": map[string]any{
			"allowJs":         true,
			"jsx":             "preserve",
			"target":          "esnext",
			"module":          "commonjs",
			"strict":          true,
			"esModuleInterop": true,
			"lib":             []string{"es2015", "es2017", "esnext", "DOM"},
			"types":           []string{},
		},
		"files": fileNames,
	})
	if err != nil {
		t.Fatalf("marshal tsconfig: %v", err)
	}
	overlay[tspath.ResolvePath(rootDir.Dir, "tsconfig.json")] = string(tsconfigBytes)
	fs := hostfs.NewOverlayVFS(rootDir.FS, overlay)
	prog, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
	if err != nil {
		t.Fatalf("CreateProgram: %v", err)
	}
	mainPath := tspath.ResolvePath(rootDir.Dir, mainFile)
	sf := prog.GetSourceFile(tspath.RootedFilePathFromAbsolute(mainPath))
	if sf == nil {
		t.Fatalf("GetSourceFile(%q) returned nil", mainPath)
	}
	tc, done := prog.GetTypeChecker(t.Context())
	return sf, tc, done
}

func findReturnIdentifier(t *testing.T, sf *ast.SourceFile, name string) *ast.Node {
	t.Helper()
	var found *ast.Node
	utils.VisitDescendants(sf.AsNode(), func(node *ast.Node) bool {
		if node.Kind == ast.KindReturnStatement {
			expr := node.AsReturnStatement().Expression
			if expr != nil && expr.Kind == ast.KindIdentifier && expr.AsIdentifier().Text == name {
				found = expr
				return false
			}
		}
		return true
	})
	if found == nil {
		t.Fatalf("return identifier %q not found", name)
	}
	return found
}

func TestResolveIdentifierInitializerShadowingAndSwitch(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		code     string
		ident    string // defaults to "x"
		wantKind ast.Kind
	}{
		{
			name:     "unshadowed outer const JSX",
			code:     `const x = <div />; function Foo() { return x; }`,
			wantKind: ast.KindJsxSelfClosingElement,
		},
		{
			name:     "shadowed by parameter",
			code:     `const x = <div />; function Foo(x: any) { return x; }`,
			wantKind: 0,
		},
		{
			name:     "shadowed by destructured parameter",
			code:     `const x = <div />; function Foo({ x }: any) { return x; }`,
			wantKind: 0,
		},
		{
			name:     "shadowed by uninitialized let",
			code:     `const x = <div />; function Foo() { let x: any; return x; }`,
			wantKind: 0,
		},
		{
			name:     "shadowed by destructured variable",
			code:     `const x = <div />; function Foo(p: any) { const { x } = p; return x; }`,
			wantKind: 0,
		},
		{
			name:     "shadowed by function declaration",
			code:     `const x = <div />; function Foo() { function x() {} return x; }`,
			wantKind: 0,
		},
		{
			name:     "shadowed by class declaration",
			code:     `const x = <div />; function Foo() { class x {} return x; }`,
			wantKind: 0,
		},
		{
			name:     "shadowed by catch binding",
			code:     `const x = <div />; function Foo() { try {} catch (x) { return x; } }`,
			wantKind: 0,
		},
		{
			name:     "shadowed by for-of binding",
			code:     `const x = <div />; function Foo(items: any[]) { for (const x of items) { return x; } }`,
			wantKind: 0,
		},
		{
			name:     "shadowed by named function expression",
			code:     `const x = <div />; const f = function x() { return x; };`,
			wantKind: 0,
		},
		{
			name:     "shadowed by named class expression",
			code:     `const x = <div />; const C = class x { m() { return x; } };`,
			wantKind: 0,
		},
		{
			name:     "shadowed by import binding",
			code:     `import x from './other'; function Foo() { return x; }`,
			wantKind: 0,
		},
		{
			name:     "type-only alias does not shadow outer value",
			code:     `const x = <div />; function Foo() { type x = number; return x; }`,
			wantKind: ast.KindJsxSelfClosingElement,
		},
		{
			name:     "type-only alias before const in same scope still resolves const",
			code:     `type x = number; const x = <div />; function Foo() { return x; }`,
			wantKind: ast.KindJsxSelfClosingElement,
		},
		{
			name:     "parameter before body var JSX initializer stops at parameter",
			code:     `function Foo(x: any) { var x = <div />; return x; }`,
			wantKind: 0,
		},
		{
			name:     "uninitialized var before conditional var JSX stops at first definition",
			code:     `function GetTag(flag: boolean) { var el: any; if (flag) { var el = <div />; return el.type; } return el; }`,
			ident:    "el",
			wantKind: 0,
		},
		{
			name:     "hoisted uninitialized var in nested block shadows outer const",
			code:     `const x = <div />; function Identity(cond: boolean) { if (cond) { var x: any; } return x; }`,
			wantKind: 0,
		},
		{
			name:     "hoisted initialized var in nested block shadows outer JSX",
			code:     `const x = <div />; function Identity(cond: boolean) { if (cond) { var x = 1; } return x; }`,
			wantKind: ast.KindNumericLiteral,
		},
		{
			name:     "hoisted var JSX initializer in nested block",
			code:     `function Comp(cond: boolean) { if (cond) { var view = <div />; } return view; }`,
			ident:    "view",
			wantKind: ast.KindJsxSelfClosingElement,
		},
		{
			name:     "switch case clause local const",
			code:     `function Foo(a: number) { switch (a) { case 1: const x = <span />; return x; } }`,
			wantKind: ast.KindJsxSelfClosingElement,
		},
		{
			name:     "switch default clause local const",
			code:     `function Foo(a: number) { switch (a) { default: const x = <span />; return x; } }`,
			wantKind: ast.KindJsxSelfClosingElement,
		},
		{
			name:     "switch fallthrough case clause const",
			code:     `function Foo(a: number) { switch (a) { case 1: const x = <span />; case 2: return x; } }`,
			wantKind: ast.KindJsxSelfClosingElement,
		},
		{
			name:     "multi-clause switch var with earlier initializer",
			code:     `function Foo(a: number) { switch (a) { case 1: var x = <div />; break; case 2: var x: any; return x; } }`,
			wantKind: ast.KindJsxSelfClosingElement,
		},
		{
			name:     "multi-clause switch var with earlier uninitialized declaration stops",
			code:     `function Foo(a: number) { switch (a) { case 1: var x: any; break; case 2: var x = <div />; return x; } }`,
			wantKind: 0,
		},
		{
			name:     "switch case shadows outer const with uninitialized let",
			code:     `const x = <div />; function Foo(a: number) { switch (a) { case 1: let x: any; return x; } }`,
			wantKind: 0,
		},
		{
			name:     "computed method key not shadowed by method parameter",
			code:     `const x = <div />; const obj = { [(() => { return x; })()](x: number) {} };`,
			wantKind: ast.KindJsxSelfClosingElement,
		},
		{
			name:     "for statement initialized binding",
			code:     `function Foo() { for (const x = <span />; ; ) { return x; } }`,
			wantKind: ast.KindJsxSelfClosingElement,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sf, typeChecker, done := createTypedProgram(t, map[string]string{"file.tsx": tc.code}, "file.tsx")
			defer done()

			identName := tc.ident
			if identName == "" {
				identName = "x"
			}
			ident := findReturnIdentifier(t, sf, identName)
			ctx := rule.RuleContext{SourceFile: sf}.WithFileCache(rule.NewFileCache())
			scopes := scopeAnalysis.For(ctx)

			for _, mode := range []struct {
				name string
				tc   *checker.Checker
			}{
				{name: "typed", tc: typeChecker},
				{name: "source-only", tc: nil},
			} {
				got := ResolveIdentifierInitializer(ident, mode.tc, scopes)
				if tc.wantKind == 0 {
					if got != nil {
						t.Fatalf("[%s] ResolveIdentifierInitializer() = kind %v, want nil", mode.name, got.Kind)
					}
					continue
				}
				if got == nil || got.Kind != tc.wantKind {
					var gotKind ast.Kind
					if got != nil {
						gotKind = got.Kind
					}
					t.Fatalf("[%s] ResolveIdentifierInitializer() = kind %v, want %v", mode.name, gotKind, tc.wantKind)
				}
			}
		})
	}
}

func TestResolveIdentifierInitializerShorthandProperty(t *testing.T) {
	t.Parallel()

	sf, typeChecker, done := createTypedProgram(t, map[string]string{
		"file.tsx": `const view = <div />; const obj = { view };`,
	}, "file.tsx")
	defer done()

	var ident *ast.Node
	utils.VisitDescendants(sf.AsNode(), func(node *ast.Node) bool {
		if node.Kind == ast.KindShorthandPropertyAssignment {
			ident = node.AsShorthandPropertyAssignment().Name()
			return false
		}
		return true
	})
	if ident == nil {
		t.Fatal("shorthand property identifier not found")
	}
	ctx := rule.RuleContext{SourceFile: sf}.WithFileCache(rule.NewFileCache())
	scopes := scopeAnalysis.For(ctx)

	for _, mode := range []struct {
		name string
		tc   *checker.Checker
	}{
		{name: "typed", tc: typeChecker},
		{name: "source-only", tc: nil},
	} {
		got := ResolveIdentifierInitializer(ident, mode.tc, scopes)
		if got == nil || got.Kind != ast.KindJsxSelfClosingElement {
			t.Fatalf("[%s] ResolveIdentifierInitializer(shorthand) = %v, want JsxSelfClosingElement", mode.name, got)
		}
	}
}

func TestResolveIdentifierInitializerSkipsJSDocTypeDeclarationsInJSX(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		code string
	}{
		{
			name: "JSDoc typedef before const JSX",
			code: "/** @typedef {number} View */\nconst View = <div />;\nfunction Foo() { return View; }\n",
		},
		{
			name: "JSDoc callback before const JSX",
			code: "/** @callback View */\nconst View = <div />;\nfunction Foo() { return View; }\n",
		},
		{
			name: "JSDoc import before const JSX",
			code: "/** @import { View } from './types' */\nconst View = <div />;\nfunction Foo() { return View; }\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sf, typeChecker, done := createTypedProgram(t, map[string]string{"file.jsx": tc.code}, "file.jsx")
			defer done()

			ident := findReturnIdentifier(t, sf, "View")
			ctx := rule.RuleContext{SourceFile: sf}.WithFileCache(rule.NewFileCache())
			scopes := scopeAnalysis.For(ctx)

			for _, mode := range []struct {
				name string
				tc   *checker.Checker
			}{
				{name: "typed", tc: typeChecker},
				{name: "source-only", tc: nil},
			} {
				got := ResolveIdentifierInitializer(ident, mode.tc, scopes)
				if got == nil || got.Kind != ast.KindJsxSelfClosingElement {
					t.Fatalf("[%s] ResolveIdentifierInitializer() = %v, want JsxSelfClosingElement", mode.name, got)
				}
			}
		})
	}
}

func TestResolveIdentifierInitializerDoesNotLeakForeignFile(t *testing.T) {
	t.Parallel()

	sf, typeChecker, done := createTypedProgram(t, map[string]string{
		"other.tsx": `const sharedView = <div />;`,
		"file.tsx":  `function Foo() { return sharedView; }`,
	}, "file.tsx")
	defer done()

	ident := findReturnIdentifier(t, sf, "sharedView")
	ctx := rule.RuleContext{SourceFile: sf}.WithFileCache(rule.NewFileCache())
	scopes := scopeAnalysis.For(ctx)
	if got := ResolveIdentifierInitializer(ident, typeChecker, scopes); got != nil {
		t.Fatalf("ResolveIdentifierInitializer() leaked foreign AST node from %v", ast.GetSourceFileOfNode(got).FileName())
	}
}
