package reactutil

import (
	"strings"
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

func TestKnownSiblingComponentsMatchesDirectScanAndSharesFileCache(t *testing.T) {
	t.Parallel()
	code := `
		class ClassComp {}
		const ArrowComp = () => <div />;
		const WrappedArrow = ((() => <div />) as any);
		function FuncComp() { return <div />; }
		const NotArrow = function() { return <div />; };

		const W1 = React.memo(() => <ClassComp />);
		const W2 = React.memo(() => <ArrowComp />);
		const W3 = React.memo(() => <WrappedArrow />);
		const W4 = React.memo(() => <FuncComp />);
		const W5 = React.memo(() => <NotArrow />);
		const W6 = React.memo(() => <DeclaredLater />);
		const W7 = memo(() => <ArrowComp />);

		const DeclaredLater = () => <div />;
		class ClassCompDup {}
	`
	sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/siblings.tsx",
		PathKey:  "/siblings.tsx",
	}, code, core.ScriptKindTSX)

	fc := rule.NewFileCache()
	ctx1 := rule.RuleContext{SourceFile: sf}.WithFileCache(fc)
	ctx2 := rule.RuleContext{SourceFile: sf}.WithFileCache(fc)
	idx1 := KnownSiblingComponentsFor(ctx1)
	idx2 := KnownSiblingComponentsFor(ctx2)
	if idx1 != idx2 {
		t.Fatal("KnownSiblingComponentsFor did not share index across calls on the same FileCache")
	}
	otherIdx := KnownSiblingComponentsFor(rule.RuleContext{SourceFile: sf}.WithFileCache(rule.NewFileCache()))
	if otherIdx == idx1 {
		t.Fatal("KnownSiblingComponentsFor unexpectedly shared index across distinct FileCaches")
	}
	if idx1.indexed {
		t.Fatal("KnownSiblingComponentsFor should index lazily, not on construction")
	}

	var calls []*ast.Node
	utils.VisitDescendants(sf.AsNode(), func(node *ast.Node) bool {
		if node.Kind == ast.KindCallExpression {
			calls = append(calls, node)
		}
		return true
	})
	if len(calls) != 7 {
		t.Fatalf("expected 7 wrapper calls, got %d", len(calls))
	}
	want := []bool{true, true, true, false, false, false, false}
	for i, call := range calls {
		fn := SkipExpressionWrappers(call.AsCallExpression().Arguments.Nodes[0])
		direct := WrapperWrapsKnownSiblingComponent(call, fn)
		indexed := idx1.WrapperWrapsKnownSiblingComponent(call, fn)
		if direct != want[i] || indexed != direct {
			t.Fatalf("call #%d: indexed=%v direct=%v want=%v", i+1, indexed, direct, want[i])
		}
	}
	if !idx1.indexed {
		t.Fatal("expected lazy index to be populated after querying MemberExpression wrappers")
	}

	// Verify earliest-position semantics for duplicate names and boundary checks.
	for _, name := range []string{"ClassComp", "ArrowComp", "WrappedArrow", "FuncComp", "NotArrow", "DeclaredLater", "Missing"} {
		for _, pos := range []int{0, 10, 100, 300, len(code)} {
			got := idx1.HasComponentNamedBefore(name, pos)
			ref := SourceHasComponentNamedBefore(sf.AsNode(), name, pos)
			if got != ref {
				t.Fatalf("HasComponentNamedBefore(%q, %d) = %v, want %v", name, pos, got, ref)
			}
		}
	}
}

func TestFunctionReturnsOnlyNullStatementSubtrees(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		code string
		want bool
	}{
		{name: "arrow null expr", code: `const f = () => null;`, want: true},
		{name: "arrow parenthesized null", code: `const f = () => ((null));`, want: true},
		{name: "arrow jsx expr", code: `const f = () => <div />;`, want: false},
		{name: "block empty", code: `function f() {}`, want: false},
		{name: "block single null return", code: `function f() { return null; }`, want: true},
		{name: "block bare return and null", code: `function f(x) { if (x) return; return null; }`, want: false},
		{name: "block iife returning non-null plus outer null", code: `function f() { const v = (() => 123)(); const w = (function() { return <div />; })(); return null; }`, want: true},
		{name: "block iife returning null only", code: `function f() { (() => { return null; })(); }`, want: false},
		{name: "block nested function declaration returning jsx plus outer null", code: `function f() { function inner() { return <span />; } return null; }`, want: true},
		{name: "block if/else both null", code: `function f(x) { if (x) return null; else return (null); }`, want: true},
		{name: "block if/else mixed", code: `function f(x) { if (x) return <div />; else return null; }`, want: false},
		{name: "block switch case and default all null", code: `function f(x) { switch (x) { case 1: return null; default: return null; } }`, want: true},
		{name: "block switch case non-null", code: `function f(x) { switch (x) { case 1: return null; default: return <div />; } }`, want: false},
		{name: "block try/catch/finally all null", code: `function f() { try { return null; } catch (e) { return null; } finally { return null; } }`, want: true},
		{name: "block try/catch with non-null finally", code: `function f() { try { return null; } catch (e) { return null; } finally { return 1; } }`, want: false},
		{name: "block loops and label", code: `function f(xs) { outer: for (const x of xs) { while (x) { do { return null; } while (false); } } for (let i = 0; i < 1; i++) { return null; } for (const k in xs) { return null; } }`, want: true},
		{name: "block loop with non-null return", code: `function f(xs) { for (const x of xs) { return x; } return null; }`, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
				FileName: "/null.tsx",
				PathKey:  "/null.tsx",
			}, tc.code, core.ScriptKindTSX)
			var target *ast.Node
			utils.VisitDescendants(sf.AsNode(), func(node *ast.Node) bool {
				if target == nil && (node.Kind == ast.KindFunctionDeclaration || node.Kind == ast.KindArrowFunction) {
					target = node
					return false
				}
				return true
			})
			if target == nil {
				t.Fatalf("function not found in %q", tc.code)
			}
			if got := functionReturnsOnlyNull(target); got != tc.want {
				t.Fatalf("functionReturnsOnlyNull(%q) = %v, want %v", tc.code, got, tc.want)
			}
		})
	}
}

func TestReactGenericArgumentNilSourceFileAndCachedImports(t *testing.T) {
	t.Parallel()

	// Detached nodes (nil Parent / nil SourceFile) must not panic.
	detachedSF := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/detached.tsx",
		PathKey:  "/detached.tsx",
	}, `type T = React.FC<{ a: string }>;`, core.ScriptKindTSX)
	var typeRef *ast.Node
	utils.VisitDescendants(detachedSF.AsNode(), func(node *ast.Node) bool {
		if typeRef == nil && node.Kind == ast.KindTypeReference {
			typeRef = node
			return false
		}
		return true
	})
	if typeRef == nil {
		t.Fatal("TypeReference not found")
	}
	typeName := typeRef.AsTypeReferenceNode().TypeName
	typeArgs := typeRef.AsTypeReferenceNode().TypeArguments
	typeName.Parent = nil
	if got := ReactGenericArgument(typeName, typeArgs, func(*ast.Node) *ast.Symbol { return nil }); got != nil {
		t.Fatalf("ReactGenericArgument on detached node = %v, want nil", got)
	}
	if got := ReactGenericArgumentWithAmbient(typeName, typeArgs, func(*ast.Node) *ast.Symbol { return nil }); got != typeArgs.Nodes[0] {
		t.Fatalf("ReactGenericArgumentWithAmbient on detached ambient React.FC = %v, want first type arg", got)
	}

	// Large statement list with cached React imports resolves repeatedly without rescanning all statements.
	var sb strings.Builder
	sb.WriteString("import React, { FC as MyFC } from 'react';\n")
	for range 500 {
		sb.WriteString("const x = 1;\n")
	}
	sb.WriteString("type A = React.FC<{ a: string }>;\ntype B = MyFC<{ b: number }>;\n")
	largeSF := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/large.tsx",
		PathKey:  "/large.tsx",
	}, sb.String(), core.ScriptKindTSX)
	var refs []*ast.Node
	utils.VisitDescendants(largeSF.AsNode(), func(node *ast.Node) bool {
		if node.Kind == ast.KindTypeReference {
			refs = append(refs, node)
		}
		return true
	})
	if len(refs) != 2 {
		t.Fatalf("expected 2 type references, got %d", len(refs))
	}
	for i, ref := range refs {
		tr := ref.AsTypeReferenceNode()
		if got := ReactGenericArgument(tr.TypeName, tr.TypeArguments, func(*ast.Node) *ast.Symbol { return nil }); got != tr.TypeArguments.Nodes[0] {
			t.Fatalf("ref[%d]: ReactGenericArgument = %v, want first type arg", i, got)
		}
	}
}
