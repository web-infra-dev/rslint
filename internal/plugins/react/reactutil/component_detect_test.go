package reactutil

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	scopeAnalysis "github.com/web-infra-dev/rslint/internal/utils/scopeanalysis"
)

func TestIsStatelessReactComponentBranches7_8_13(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		code string
		kind core.ScriptKind
		want bool
	}{
		// Branch 7/8: parenthesized outer function & object shorthand methods.
		{
			name: "lowercase assignment to parenthesized function returning arrow",
			code: `foo = (function() { return () => <div />; });`,
			kind: core.ScriptKindTSX,
			want: false,
		},
		{
			name: "uppercase assignment to parenthesized function returning arrow",
			code: `Foo = (function() { return () => <div />; });`,
			kind: core.ScriptKindTSX,
			want: true,
		},
		{
			name: "lowercase object shorthand method returning arrow",
			code: `const obj = { foo() { return () => <div />; } };`,
			kind: core.ScriptKindTSX,
			want: false,
		},
		{
			name: "uppercase object shorthand method returning arrow",
			code: `const obj = { Foo() { return () => <div />; } };`,
			kind: core.ScriptKindTSX,
			want: true,
		},
		{
			name: "lowercase object getter returning arrow",
			code: `const obj = { get foo() { return () => <div />; } };`,
			kind: core.ScriptKindTSX,
			want: false,
		},
		{
			name: "uppercase object getter returning arrow",
			code: `const obj = { get Foo() { return () => <div />; } };`,
			kind: core.ScriptKindTSX,
			want: true,
		},
		{
			name: "lowercase property assignment to parenthesized function returning arrow",
			code: `const obj = { foo: (function() { return () => <div />; }) };`,
			kind: core.ScriptKindTSX,
			want: false,
		},
		{
			name: "uppercase property assignment to parenthesized function returning arrow",
			code: `const obj = { Foo: (function() { return () => <div />; }) };`,
			kind: core.ScriptKindTSX,
			want: true,
		},
		{
			name: "lowercase computed shorthand method returning arrow",
			code: `const obj = { [foo]() { return () => <div />; } };`,
			kind: core.ScriptKindTSX,
			want: false,
		},
		{
			name: "uppercase computed shorthand method returning arrow",
			code: `const obj = { [Foo]() { return () => <div />; } };`,
			kind: core.ScriptKindTSX,
			want: true,
		},
		{
			name: "lowercase computed property returning arrow",
			code: `const obj = { [foo]: function() { return () => <div />; } };`,
			kind: core.ScriptKindTSX,
			want: false,
		},
		{
			name: "uppercase computed property returning arrow",
			code: `const obj = { [Foo]: function() { return () => <div />; } };`,
			kind: core.ScriptKindTSX,
			want: true,
		},
		// Branch 13: computed key, IsLowercaseFirstLetter, ESTreeParameters.
		{
			name: "computed lowercase property with param is not component",
			code: `const obj = { [bar]: (x) => <div /> };`,
			kind: core.ScriptKindTSX,
			want: false,
		},
		{
			name: "computed lowercase property without param is component",
			code: `const obj = { [bar]: () => <div /> };`,
			kind: core.ScriptKindTSX,
			want: true,
		},
		{
			name: "computed uppercase property with param is component",
			code: `const obj = { [Bar]: (x) => <div /> };`,
			kind: core.ScriptKindTSX,
			want: true,
		},
		{
			name: "computed underscore-prefixed property with param is not component",
			code: `const obj = { [_Bar]: (x) => <div /> };`,
			kind: core.ScriptKindTSX,
			want: false,
		},
		{
			name: "underscore-prefixed property with named FE and param is not component",
			code: `const obj = { _Bar: function Foo(x) { return <div />; } };`,
			kind: core.ScriptKindTSX,
			want: false,
		},
		{
			name: "computed lowercase property with JSDoc param only has zero ESTree params",
			code: `const obj = { [bar]: /** @param {any} x */ () => <div /> };`,
			kind: core.ScriptKindJSX,
			want: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
				FileName: "/detect.tsx",
				PathKey:  "/detect.tsx",
			}, tc.code, tc.kind)
			ctx := rule.RuleContext{SourceFile: sf}.WithFileCache(rule.NewFileCache())
			scopes := scopeAnalysis.For(ctx)

			// Pick the innermost arrow or named FunctionExpression under test.
			var target *ast.Node
			utils.VisitDescendants(sf.AsNode(), func(node *ast.Node) bool {
				if node.Kind == ast.KindArrowFunction ||
					(node.Kind == ast.KindFunctionExpression && node.Name() != nil) {
					target = node
				}
				return true
			})
			if target == nil {
				t.Fatalf("target function not found in %q", tc.code)
			}
			if got := IsStatelessReactComponent(target, "React", scopes); got != tc.want {
				t.Fatalf("IsStatelessReactComponent(%q) = %v, want %v", tc.code, got, tc.want)
			}
		})
	}
}
