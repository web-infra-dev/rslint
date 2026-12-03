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
		name string
		code string
		want bool
	}{
		{
			name: "JSDoc type cast wrapping array destructuring target",
			code: `(/** @type {any} */ ([target]) = [1]);`,
			want: true,
		},
		{
			name: "JSDoc satisfies cast wrapping nested array inside default value",
			code: `([x = /** @satisfies {any} */ ([target])] = arr);`,
			want: false,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
				FileName: "/case.js",
				Path:     "/case.js",
			}, test.code, core.ScriptKindJS)

			var arr *ast.Node
			VisitDescendants(sourceFile.AsNode(), func(node *ast.Node) bool {
				if node.Kind == ast.KindIdentifier && node.Text() == "target" {
					arr = ESTreeParent(node)
					return false
				}
				return true
			})
			if arr == nil || arr.Kind != ast.KindArrayLiteralExpression {
				t.Fatalf("expected ArrayLiteralExpression parent for target, got %v", arr)
			}
			if got := IsInDestructuringAssignment(arr); got != test.want {
				t.Fatalf("IsInDestructuringAssignment() = %v, want %v", got, test.want)
			}
		})
	}
}
