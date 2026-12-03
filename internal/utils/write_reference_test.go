package utils

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
)

func TestIsWriteReferenceThroughSatisfiesExpression(t *testing.T) {
	sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/write-reference.ts",
		Path:     "/write-reference.ts",
	}, `(callback satisfies (() => void)) = replacement;`, core.ScriptKindTS)

	var callback *ast.Node
	sourceFile.AsNode().ForEachChild(func(node *ast.Node) bool {
		var visit func(*ast.Node) bool
		visit = func(current *ast.Node) bool {
			if current.Kind == ast.KindIdentifier && current.Text() == "callback" {
				callback = current
				return true
			}
			return current.ForEachChild(visit)
		}
		return visit(node)
	})
	if callback == nil {
		t.Fatal("callback identifier not found")
	}
	if !IsWriteReference(callback) {
		t.Fatal("satisfies-wrapped assignment target was not classified as a write")
	}
}

func TestIsInDestructuringAssignmentWithJSDocCasts(t *testing.T) {
	tests := []struct {
		name     string
		code     string
		wantKind ast.Kind
		want     bool
	}{
		{
			name:     "JSDoc type cast wrapping array destructuring target",
			code:     `(/** @type {any} */ ([target]) = [1]);`,
			wantKind: ast.KindArrayLiteralExpression,
			want:     true,
		},
		{
			name:     "nested array destructuring element wrapped in JSDoc cast",
			code:     `[[/** @type {string} */ (target)]] = rows;`,
			wantKind: ast.KindArrayLiteralExpression,
			want:     true,
		},
		{
			name:     "array inside object destructuring property",
			code:     `({ k: [/** @type {string} */ (target)] } = obj);`,
			wantKind: ast.KindArrayLiteralExpression,
			want:     true,
		},
		{
			name:     "JSDoc satisfies cast wrapping nested array inside default value",
			code:     `([x = /** @satisfies {any} */ ([target])] = arr);`,
			wantKind: ast.KindArrayLiteralExpression,
			want:     false,
		},
		{
			name:     "array argument inside call expression within destructuring target (JSDoc cast)",
			code:     `[lookup([/** @type {string} */ (target)]).value] = rows;`,
			wantKind: ast.KindArrayLiteralExpression,
			want:     false,
		},
		{
			name:     "array argument inside call expression within destructuring target",
			code:     `[lookup([target]).value] = rows;`,
			wantKind: ast.KindArrayLiteralExpression,
			want:     false,
		},
		{
			name:     "array inside element access index within destructuring target",
			code:     `[obj[[target]]] = rows;`,
			wantKind: ast.KindArrayLiteralExpression,
			want:     false,
		},
		{
			name:     "object argument inside call expression within destructuring target",
			code:     `[lookup({ a: target, ...rest }).value] = rows;`,
			wantKind: ast.KindObjectLiteralExpression,
			want:     false,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
				FileName: "/case.js",
				Path:     "/case.js",
			}, test.code, core.ScriptKindJS)

			var container *ast.Node
			VisitDescendants(sourceFile.AsNode(), func(node *ast.Node) bool {
				if node.Kind == ast.KindIdentifier && node.Text() == "target" {
					for p := ESTreeParent(node); p != nil; p = p.Parent {
						if p.Kind == test.wantKind {
							container = p
							break
						}
					}
					return false
				}
				return true
			})
			if container == nil || container.Kind != test.wantKind {
				t.Fatalf("expected %v ancestor for target, got %v", test.wantKind, container)
			}
			if got := IsInDestructuringAssignment(container); got != test.want {
				t.Fatalf("IsInDestructuringAssignment() = %v, want %v", got, test.want)
			}
		})
	}
}
