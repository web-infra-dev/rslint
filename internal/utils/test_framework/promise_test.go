package test_framework_test

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	testFramework "github.com/web-infra-dev/rslint/internal/utils/test_framework"
)

func firstCall(t *testing.T, code string) *ast.Node {
	t.Helper()
	sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/test.ts",
		PathKey:  "/test.ts",
	}, code, core.ScriptKindTS)

	var found *ast.Node
	var visit func(*ast.Node) bool
	visit = func(node *ast.Node) bool {
		if node.Kind == ast.KindCallExpression {
			found = node
			return true
		}
		return node.ForEachChild(visit)
	}
	sourceFile.AsNode().ForEachChild(visit)
	if found == nil {
		t.Fatalf("no call expression in %q", code)
	}
	return found
}

func firstPromiseTestNode(t *testing.T, code string, kind ast.Kind) *ast.Node {
	t.Helper()
	sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/test.ts",
		PathKey:  "/test.ts",
	}, code, core.ScriptKindTS)

	var found *ast.Node
	var visit func(*ast.Node) bool
	visit = func(node *ast.Node) bool {
		if node.Kind == kind {
			found = node
			return true
		}
		return node.ForEachChild(visit)
	}
	sourceFile.AsNode().ForEachChild(visit)
	if found == nil {
		t.Fatalf("no %v node in %q", kind, code)
	}
	return found
}

func TestIsPromiseChainCall(t *testing.T) {
	tests := []struct {
		code string
		want bool
	}{
		{`promise.then(fn);`, true},
		{`promise.then(fn, onError);`, true},
		{`promise.then(a, b, c);`, false},
		{`promise.then();`, false},
		{`promise.catch(fn);`, true},
		{`promise.catch(a, b);`, false},
		{`promise.finally(fn);`, true},
		{`promise.finally(a, b);`, false},
		{`promise["then"](fn);`, true},
		{"promise[`catch`](fn);", true},
		{`promise[thenName](fn);`, false},
		{`promise.other(fn);`, false},
		{`then(fn);`, false},
		{`(promise.then)(fn);`, true},
		{`(promise.then as any)(fn);`, true},
		{`promise["then" as const](fn);`, true},
		{`promise!.then(fn);`, true},
		{`promise?.then(fn);`, true},
	}
	for _, test := range tests {
		t.Run(test.code, func(t *testing.T) {
			if got := testFramework.IsPromiseChainCall(firstCall(t, test.code)); got != test.want {
				t.Errorf("IsPromiseChainCall = %t, want %t", got, test.want)
			}
		})
	}

	if testFramework.IsPromiseChainCall(nil) {
		t.Error("IsPromiseChainCall(nil) should be false")
	}
}

func TestIsPromiseChainMethodCall(t *testing.T) {
	tests := []struct {
		code string
		want bool
	}{
		{`promise.then();`, true},
		{`promise.catch();`, true},
		{`promise.finally();`, true},
		{`promise.then(fn);`, true},
		{`promise.then(a, b, c);`, false},
		{`promise.catch(a, b);`, false},
		{`promise.finally(a, b);`, false},
		{`promise.other();`, false},
	}
	for _, test := range tests {
		t.Run(test.code, func(t *testing.T) {
			if got := testFramework.IsPromiseChainMethodCall(firstCall(t, test.code)); got != test.want {
				t.Errorf("IsPromiseChainMethodCall = %t, want %t", got, test.want)
			}
		})
	}

	if testFramework.IsPromiseChainMethodCall(nil) {
		t.Error("IsPromiseChainMethodCall(nil) should be false")
	}
}

func TestAbruptCompletionPropagatesFailure(t *testing.T) {
	tests := []struct {
		name string
		code string
		kind ast.Kind
		want bool
	}{
		{
			name: "catch does not intercept returned promise rejection",
			code: `function callback() { try { return pending; } catch (error) {} }`,
			kind: ast.KindReturnStatement,
			want: true,
		},
		{
			name: "catch intercepts awaited promise rejection",
			code: `async function callback() { try { return await pending; } catch (error) {} }`,
			kind: ast.KindAwaitExpression,
			want: false,
		},
		{
			name: "rethrow preserves awaited promise rejection",
			code: `async function callback() { try { await pending; } catch (error) { throw error; } }`,
			kind: ast.KindAwaitExpression,
			want: true,
		},
		{
			name: "finally return suppresses returned promise",
			code: `function callback() { try { return pending; } finally { return; } }`,
			kind: ast.KindReturnStatement,
			want: false,
		},
		{
			name: "uncaught throw propagates failure",
			code: `function callback() { throw new Error("no"); }`,
			kind: ast.KindThrowStatement,
			want: true,
		},
		{
			name: "catch suppresses throw",
			code: `function callback() { try { throw new Error("caught"); } catch {} }`,
			kind: ast.KindThrowStatement,
			want: false,
		},
		{
			name: "rethrow preserves thrown failure",
			code: `function callback() { try { throw new Error("caught"); } catch (error) { throw error; } }`,
			kind: ast.KindThrowStatement,
			want: true,
		},
		{
			name: "finally return suppresses throw",
			code: `function callback() { try { throw new Error("suppressed"); } finally { return; } }`,
			kind: ast.KindThrowStatement,
			want: false,
		},
		{
			name: "switch break inside catch still reaches rethrow",
			code: `async function callback() { try { await pending; } catch (e) { switch (e) { case 1: log(e); break; } throw e; } }`,
			kind: ast.KindAwaitExpression,
			want: true,
		},
		{
			name: "loop break inside catch still reaches rethrow",
			code: `async function callback() { try { await pending; } catch (e) { for (const x of items) { if (x) break; } throw e; } }`,
			kind: ast.KindAwaitExpression,
			want: true,
		},
		{
			name: "local labeled break inside catch still reaches rethrow",
			code: `async function callback() { try { await pending; } catch (e) { L: { break L; } throw e; } }`,
			kind: ast.KindAwaitExpression,
			want: true,
		},
		{
			name: "outer labeled break inside catch skips rethrow",
			code: `async function callback() { outer: for (const x of items) { try { await pending; } catch (e) { break outer; throw e; } } }`,
			kind: ast.KindAwaitExpression,
			want: false,
		},
		{
			name: "continue targeting outer loop inside switch skips rethrow",
			code: `async function callback() { for (const x of items) { try { await pending; } catch (e) { switch (e) { case 1: continue; } throw e; } } }`,
			kind: ast.KindAwaitExpression,
			want: false,
		},
		{
			name: "switch break inside finally does not suppress rejection",
			code: `async function callback() { try { await pending; } finally { switch (x) { case 1: break; } } }`,
			kind: ast.KindAwaitExpression,
			want: true,
		},
		{
			name: "conditional early return inside catch suppresses rejection",
			code: `async function callback() { try { await pending; } catch (e) { if (cond) return; throw e; } }`,
			kind: ast.KindAwaitExpression,
			want: false,
		},
		{
			name: "finally return inside catch suppresses rethrow",
			code: `async function callback() { try { await pending; } catch (e) { try { throw e; } finally { return; } } }`,
			kind: ast.KindAwaitExpression,
			want: false,
		},
		{
			name: "return inside nested helper function in catch does not suppress rethrow",
			code: `async function callback() { try { await pending; } catch (e) { const helper = () => { return 1; }; throw e; } }`,
			kind: ast.KindAwaitExpression,
			want: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			node := firstPromiseTestNode(t, test.code, test.kind)
			if got := testFramework.AbruptCompletionPropagatesFailure(node, nil); got != test.want {
				t.Errorf("AbruptCompletionPropagatesFailure = %t, want %t", got, test.want)
			}
		})
	}
}
