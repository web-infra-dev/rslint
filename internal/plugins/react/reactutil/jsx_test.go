package reactutil

import (
	"fmt"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/rule"
	scopeAnalysis "github.com/web-infra-dev/rslint/internal/utils/scopeanalysis"
)

func TestSourceFileMayHaveJSX(t *testing.T) {
	t.Parallel()
	if SourceFileMayHaveJSX(nil) {
		t.Fatal("SourceFileMayHaveJSX(nil) = true, want false")
	}

	cases := []struct {
		name       string
		fileName   tspath.RootedFilePath
		pathKey    tspath.PathKey
		scriptKind core.ScriptKind
		code       string
		want       bool
	}{
		{
			name:       "ts file with comparison operator",
			fileName:   "/a.ts",
			pathKey:    "/a.ts",
			scriptKind: core.ScriptKindTS,
			code:       "export const x = a < b && c > d; type T = Array<string>;",
			want:       false,
		},
		{
			name:       "ts file without angle bracket",
			fileName:   "/b.ts",
			pathKey:    "/b.ts",
			scriptKind: core.ScriptKindTS,
			code:       "export const x = 1 + 2;",
			want:       false,
		},
		{
			name:       "tsx file without angle bracket",
			fileName:   "/c.tsx",
			pathKey:    "/c.tsx",
			scriptKind: core.ScriptKindTSX,
			code:       "export const x = 1 + 2;",
			want:       false,
		},
		{
			name:       "tsx file with jsx element",
			fileName:   "/d.tsx",
			pathKey:    "/d.tsx",
			scriptKind: core.ScriptKindTSX,
			code:       "export const C = () => <div />;",
			want:       true,
		},
		{
			name:       "tsx file with jsx fragment",
			fileName:   "/e.tsx",
			pathKey:    "/e.tsx",
			scriptKind: core.ScriptKindTSX,
			code:       "export const C = () => <>hi</>;",
			want:       true,
		},
		{
			name:       "jsx file without angle bracket",
			fileName:   "/f.jsx",
			pathKey:    "/f.jsx",
			scriptKind: core.ScriptKindJSX,
			code:       "export function add(a, b) { return a + b; }",
			want:       false,
		},
		{
			name:       "jsx file with jsx",
			fileName:   "/g.jsx",
			pathKey:    "/g.jsx",
			scriptKind: core.ScriptKindJSX,
			code:       "export const C = () => <span />;",
			want:       true,
		},
		{
			name:       "js file without angle bracket",
			fileName:   "/h.js",
			pathKey:    "/h.js",
			scriptKind: core.ScriptKindJS,
			code:       "export const x = 42;",
			want:       false,
		},
		{
			name:       "js file with angle bracket",
			fileName:   "/i.js",
			pathKey:    "/i.js",
			scriptKind: core.ScriptKindJS,
			code:       "export const C = () => <div />;",
			want:       true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sf := parser.ParseSourceFile(
				ast.SourceFileParseOptions{FileName: tc.fileName, PathKey: tc.pathKey},
				tc.code,
				tc.scriptKind,
			)
			if got := SourceFileMayHaveJSX(sf); got != tc.want {
				t.Fatalf("SourceFileMayHaveJSX(%s) = %v, want %v (variant=%v)", tc.fileName, got, tc.want, sf.LanguageVariant)
			}
		})
	}
}

func TestGetJsxStringLiteralValue(t *testing.T) {
	t.Parallel()
	for _, testCase := range []struct {
		name, code, want string
	}{
		{name: "entity forms token", code: `<iframe sandbox="allow&#x2D;forms" />`, want: "allow-forms"},
		{name: "entity forms delimiter", code: `<iframe sandbox="allow-forms&#x20;allow-modals" />`, want: "allow-forms allow-modals"},
		{name: "plain string", code: `<iframe sandbox="allow-popups" />`, want: "allow-popups"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			sourceFile := parser.ParseSourceFile(
				ast.SourceFileParseOptions{FileName: "/component.tsx", PathKey: "/component.tsx"},
				testCase.code,
				core.ScriptKindTSX,
			)
			var initializer *ast.Node
			var visit func(*ast.Node) bool
			visit = func(node *ast.Node) bool {
				if node.Kind == ast.KindJsxAttribute && GetJsxPropName(node) == "sandbox" {
					initializer = node.AsJsxAttribute().Initializer
					return true
				}
				node.ForEachChild(visit)
				return false
			}
			visit(sourceFile.AsNode())

			got, ok := GetJsxStringLiteralValue(sourceFile, initializer)
			if !ok || got != testCase.want {
				t.Fatalf("GetJsxStringLiteralValue() = %q, %v; want %q, true", got, ok, testCase.want)
			}
		})
	}
}

func TestFunctionReturnsJSXBranches(t *testing.T) {
	t.Parallel()
	sf := parser.ParseSourceFile(
		ast.SourceFileParseOptions{FileName: "/comp.tsx", PathKey: "/comp.tsx"},
		`function NullComp() { if (ok) return null; }
function PragmaComp() { if (ok) return h.createElement("div", null); }
function ThirdComp() { return <span />; }
function FourthComp() { return <p />; }
function FifthComp() { return 0; }
function Early() { if (ok) return <span />; return null; }
function Outer() { const Inner = () => { return <span />; }; return 0; }
function Cases() { try { switch (x) { case 1: return <i/>; } } finally { done(); } }
function Loading({children, loading}) { if (loading) return <Loader/>; return children; }`,
		core.ScriptKindTSX,
	)
	var fns []*ast.Node
	sf.AsNode().ForEachChild(func(n *ast.Node) bool {
		if n.Kind == ast.KindFunctionDeclaration {
			fns = append(fns, n)
		}
		return false
	})
	if len(fns) != 9 {
		t.Fatalf("expected 9 functions, got %d", len(fns))
	}

	ctx := (rule.RuleContext{SourceFile: sf}).WithFileCache(rule.NewFileCache())
	scopes := scopeAnalysis.For(ctx)

	if !FunctionReturnsJSXOrNull(fns[0], "", scopes) {
		t.Fatal("ReturnsJSXOrNull should accept null return")
	}
	if FunctionReturnsJSX(fns[0], "", scopes) {
		t.Fatal("ReturnsJSX must not reuse acceptNull=true result")
	}
	if FunctionReturnsJSX(fns[1], "", scopes) {
		t.Fatal("ReturnsJSX with pragma React should not match h.createElement")
	}
	if !FunctionReturnsJSX(fns[1], "h", scopes) {
		t.Fatal("ReturnsJSX with pragma h must not collide with pragma React")
	}
	if !FunctionReturnsJSX(fns[2], "", scopes) || !FunctionReturnsJSX(fns[3], "", scopes) || FunctionReturnsJSX(fns[4], "", scopes) {
		t.Fatal("incorrect direct return classification")
	}
	if !FunctionReturnsJSX(fns[5], "", scopes) || FunctionReturnsJSXOrNull(fns[6], "", scopes) || !FunctionReturnsJSX(fns[7], "", scopes) || !FunctionReturnsJSX(fns[8], "", scopes) {
		t.Fatal("expected only returns in the current function, including earlier branches")
	}
}

func BenchmarkJSXReturnsInBranches64(b *testing.B) {
	var sb strings.Builder
	for i := range 64 {
		fmt.Fprintf(&sb, "export function Comp%d() { if (ok) return <div>%d</div>; }\n", i, i)
	}
	sf := parser.ParseSourceFile(
		ast.SourceFileParseOptions{FileName: "/many.tsx", PathKey: "/many.tsx"},
		sb.String(),
		core.ScriptKindTSX,
	)
	var fns []*ast.Node
	sf.AsNode().ForEachChild(func(n *ast.Node) bool {
		if ast.IsFunctionLike(n) {
			fns = append(fns, n)
		}
		return false
	})
	ctx := (rule.RuleContext{SourceFile: sf}).WithFileCache(rule.NewFileCache())
	scopes := scopeAnalysis.For(ctx)
	for _, fn := range fns {
		if !FunctionReturnsJSX(fn, "React", scopes) {
			b.Fatal("expected JSX return")
		}
	}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		for _, fn := range fns {
			if !FunctionReturnsJSX(fn, "React", scopes) {
				b.Fatal("expected JSX return")
			}
		}
	}
}

func BenchmarkFunctionReturnsJSXRepeated(b *testing.B) {
	var sb strings.Builder
	sb.WriteString("export function BigComponent(props: any) {\n")
	for i := range 40 {
		fmt.Fprintf(&sb, "  const v%d = compute(%d, props.a, props.b);\n", i, i)
	}
	sb.WriteString("  return <div>{v0}</div>;\n}\n")
	sf := parser.ParseSourceFile(
		ast.SourceFileParseOptions{FileName: "/big.tsx", PathKey: "/big.tsx"},
		sb.String(),
		core.ScriptKindTSX,
	)
	var fn *ast.Node
	sf.AsNode().ForEachChild(func(n *ast.Node) bool {
		if ast.IsFunctionLike(n) {
			fn = n
			return true
		}
		return false
	})

	// Perform the three component classifications used on the same file.
	b.ReportAllocs()
	for b.Loop() {
		ctx := (rule.RuleContext{SourceFile: sf}).WithFileCache(rule.NewFileCache())
		scopes := scopeAnalysis.For(ctx)
		for range 3 {
			if !IsStatelessReactComponent(fn, "React", scopes) {
				b.Fatal("expected true")
			}
		}
	}
}
