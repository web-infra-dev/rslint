package utils_test

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/utils"
)

func TestGetFunctionNameWithKindCoreJSDocCasts(t *testing.T) {
	tests := []struct {
		name string
		code string
		kind ast.Kind
		want string
	}{
		{
			name: "class field arrow",
			code: "class C { field = /** @type {Function} */ (() => {}) }",
			kind: ast.KindArrowFunction,
			want: "method 'field'",
		},
		{
			name: "static private async class field arrow",
			code: "class C { static #field = /** @type {Function} */ (async () => {}) }",
			kind: ast.KindArrowFunction,
			want: "static private async method #field",
		},
		{
			name: "class field async generator function prefers owner name",
			code: "class C { field = /** @type {Function} */ (async function* named() {}) }",
			kind: ast.KindFunctionExpression,
			want: "async generator method 'field'",
		},
		{
			name: "object property arrow",
			code: "const value = { field: /** @type {Function} */ (() => {}) };",
			kind: ast.KindArrowFunction,
			want: "method 'field'",
		},
		{
			name: "dynamic class field falls back to function name",
			code: "class C { [key] = /** @type {Function} */ (function named() {}) }",
			kind: ast.KindFunctionExpression,
			want: "method 'named'",
		},
		{
			name: "nested type and satisfies casts",
			code: "class C { field = /** @type {Function} */ (/** @satisfies {Function} */ (() => {})) }",
			kind: ast.KindArrowFunction,
			want: "method 'field'",
		},
		{
			name: "auto accessor remains a plain arrow function",
			code: "class C { static accessor #field = /** @type {Function} */ (async () => {}) }",
			kind: ast.KindArrowFunction,
			want: "async arrow function",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sourceFile := parseJSFile(t, tt.code)
			node := findFirstNodeOfKind(t, sourceFile, tt.kind)
			if got := utils.GetFunctionNameWithKindCore(node); got != tt.want {
				t.Fatalf("GetFunctionNameWithKindCore() = %q, want %q", got, tt.want)
			}
		})
	}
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
