package reactutil

import (
	"fmt"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/rule"
	scopeAnalysis "github.com/web-infra-dev/rslint/internal/utils/scopeanalysis"
)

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

func TestFunctionReturnsJSXSharedFileCache(t *testing.T) {
	t.Parallel()
	sf := parser.ParseSourceFile(
		ast.SourceFileParseOptions{FileName: "/comp.tsx", PathKey: "/comp.tsx"},
		`function NullComp() { return null; }
function PragmaComp() { return h.createElement("div", null); }
function ThirdComp() { return <span />; }
function FourthComp() { return <p />; }
function FifthComp() { return 0; }`,
		core.ScriptKindTSX,
	)
	var fns []*ast.Node
	sf.AsNode().ForEachChild(func(n *ast.Node) bool {
		if n.Kind == ast.KindFunctionDeclaration {
			fns = append(fns, n)
		}
		return false
	})
	if len(fns) != 5 {
		t.Fatalf("expected 5 functions, got %d", len(fns))
	}

	ctx := (rule.RuleContext{SourceFile: sf}).WithFileCache(rule.NewFileCache())
	scopes := scopeAnalysis.For(ctx)
	reactMatcher := NewJSXReturnMatcher(ctx, "", scopes)
	preactMatcher := NewJSXReturnMatcher(ctx, "h", scopes)

	if !reactMatcher.ReturnsJSXOrNull(fns[0]) {
		t.Fatal("ReturnsJSXOrNull should accept null return")
	}
	if reactMatcher.ReturnsJSX(fns[0]) {
		t.Fatal("ReturnsJSX must not reuse acceptNull=true result")
	}
	if reactMatcher.ReturnsJSX(fns[1]) {
		t.Fatal("ReturnsJSX with pragma React should not match h.createElement")
	}
	if !preactMatcher.ReturnsJSX(fns[1]) {
		t.Fatal("ReturnsJSX with pragma h must not collide with pragma React")
	}
	// Exercise overflow promotion beyond the 4 inline cache slots and confirm
	// inline entries spill into the overflow map so count drops to 0 (0 inline
	// probes on subsequent warm lookups).
	if !reactMatcher.ReturnsJSX(fns[2]) || !reactMatcher.ReturnsJSX(fns[3]) || reactMatcher.ReturnsJSX(fns[4]) {
		t.Fatal("unexpected JSX return result across inline->map overflow promotion")
	}
	rawCache := rule.CachedByFile(ctx, jsxReturnCacheKey{}, newJSXReturnCache)
	if rawCache.entries == nil || rawCache.count != 0 {
		t.Fatalf("expected inline slots to spill into overflow map (entries=%v count=%d)", rawCache.entries != nil, rawCache.count)
	}
	if !reactMatcher.ReturnsJSXOrNull(fns[0]) || !reactMatcher.ReturnsJSX(fns[2]) || reactMatcher.ReturnsJSX(fns[4]) {
		t.Fatal("warm reads across spilled inline and overflow entries returned unexpected result")
	}
}

func BenchmarkJSXReturnMatcherWarm64(b *testing.B) {
	var sb strings.Builder
	for i := range 64 {
		fmt.Fprintf(&sb, "export function Comp%d() { return <div>%d</div>; }\n", i, i)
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
	matcher := NewJSXReturnMatcher(ctx, "React", scopeAnalysis.For(ctx))
	for _, fn := range fns {
		if !matcher.ReturnsJSX(fn) {
			b.Fatal("expected JSX return")
		}
	}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		for _, fn := range fns {
			if !matcher.ReturnsJSX(fn) {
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

	b.Run("unbound", func(b *testing.B) {
		var scopes scopeAnalysis.Provider
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if !FunctionReturnsJSXOrNull(fn, "React", scopes) {
				b.Fatal("expected true")
			}
		}
	})

	b.Run("file_cached_10_rules", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			ctx := (rule.RuleContext{SourceFile: sf}).WithFileCache(rule.NewFileCache())
			scopes := scopeAnalysis.For(ctx)
			for range 10 {
				matcher := NewJSXReturnMatcher(ctx, "React", scopes)
				if !matcher.IsStatelessComponent(fn, nil) {
					b.Fatal("expected true")
				}
			}
		}
	})
}
