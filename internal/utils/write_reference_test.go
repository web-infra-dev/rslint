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
		PathKey:  "/write-reference.ts",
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
				PathKey:  "/case.js",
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

func TestReferenceIndexShorthandDestructuringNoDuplicates(t *testing.T) {
	sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/case.js",
		PathKey:  "/case.js",
	}, `({ target } = obj); ({ target = fallback } = obj); target();`, core.ScriptKindJS)

	index := NewReferenceIndex(sourceFile, nil)
	var seen []*ast.Node
	index.ForEachReferenceByName("target", nil, func(node *ast.Node) bool {
		seen = append(seen, node)
		return false
	})
	if len(seen) != 3 {
		t.Fatalf("ForEachReferenceByName(\"target\") yielded %d nodes, want 3 (no duplicates)", len(seen))
	}
	if seen[0] == seen[1] || seen[1] == seen[2] || seen[0] == seen[2] {
		t.Fatalf("ForEachReferenceByName(\"target\") returned duplicate AST nodes: %v", seen)
	}
	if seen[0].Pos() >= seen[1].Pos() || seen[1].Pos() >= seen[2].Pos() {
		t.Fatalf("ForEachReferenceByName(\"target\") yielded out-of-order nodes")
	}

	// Decorated/modified shorthand property in destructuring assignment must
	// still visit modifier references before the property name without duplicating.
	decoratedFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/decorated.ts",
		PathKey:  "/decorated.ts",
	}, `({ export @target target } = obj);`, core.ScriptKindTS)
	decIndex := NewReferenceIndex(decoratedFile, nil)
	var decSeen []*ast.Node
	decIndex.ForEachReferenceByName("target", nil, func(node *ast.Node) bool {
		decSeen = append(decSeen, node)
		return false
	})
	if len(decSeen) != 2 {
		t.Fatalf("ForEachReferenceByName(\"target\") on decorated shorthand yielded %d nodes, want 2", len(decSeen))
	}
	if decSeen[0] == decSeen[1] || decSeen[0].Pos() >= decSeen[1].Pos() {
		t.Fatalf("ForEachReferenceByName(\"target\") on decorated shorthand was duplicated or out of order: %v", decSeen)
	}
}
