package prefer_array_find

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/utils"
)

// TestIsReplacementPartIncompatibleVisitedTypeParameter exercises the union
// type-parameter constraint traversal and revisited-type early return in
// isReplacementPartIncompatible, verifying that revisiting a recorded type
// parameter terminates early while a separate incompatible branch still
// prevents autofix.
func TestIsReplacementPartIncompatibleVisitedTypeParameter(t *testing.T) {
	t.Parallel()

	const code = `
interface Rows {
	tag: string;
	filter(fn: (v: unknown) => boolean): unknown[];
}
function check<T extends number[] | string[], U extends T | Rows>(a: T, b: U) {
	return a.filter(v => Boolean(v))[0];
}
`
	prog, sf, err := rule_tester.NewProgramHelper(fixtures.GetRootDir()).CreateTestProgram(code, "visited-type-param.ts", "tsconfig.json")
	if err != nil {
		t.Fatalf("create test program: %v", err)
	}
	chk, done := prog.GetTypeChecker(t.Context())
	defer done()

	var (
		paramA   *ast.Node
		paramB   *ast.Node
		callNode *ast.Node
	)
	var walk func(*ast.Node)
	walk = func(n *ast.Node) {
		if n == nil {
			return
		}
		switch n.Kind {
		case ast.KindParameter:
			if name := n.Name(); name != nil && name.Kind == ast.KindIdentifier {
				switch name.AsIdentifier().Text {
				case "a":
					paramA = n
				case "b":
					paramB = n
				}
			}
		case ast.KindCallExpression:
			if callNode == nil {
				expr := n.AsCallExpression().Expression
				if expr != nil && expr.Kind == ast.KindPropertyAccessExpression && expr.AsPropertyAccessExpression().Name().Text() == "filter" {
					callNode = n
				}
			}
		}
		n.ForEachChild(func(child *ast.Node) bool {
			walk(child)
			return false
		})
	}
	walk(sf.AsNode())

	if paramA == nil || paramB == nil || callNode == nil {
		t.Fatalf("failed to locate AST nodes: paramA=%v paramB=%v callNode=%v", paramA != nil, paramB != nil, callNode != nil)
	}

	typeT := chk.GetTypeAtLocation(paramA)
	typeU := chk.GetTypeAtLocation(paramB)
	cbType := chk.GetTypeAtLocation(callNode.Arguments()[0])
	if !utils.IsTypeParameter(typeT) || !utils.IsTypeParameter(typeU) {
		t.Fatalf("expected type parameters, got T=%v U=%v", utils.IsTypeParameter(typeT), utils.IsTypeParameter(typeU))
	}

	// First visit of T (with nil visited) traverses its union constraint
	// `number[] | string[]` and reports compatible.
	if isReplacementPartIncompatible(chk, callNode, typeT, cbType, nil, "find", 1, 0, nil) {
		t.Fatal("expected compatible union-constrained type parameter T to allow autofix")
	}

	// Shared visited map records T on first traversal, returns early when T is
	// revisited, and still detects incompatibility on the separate U branch
	// (whose union constraint includes Rows without `.find`).
	visited := make(map[*checker.Type]bool)
	if isReplacementPartIncompatible(chk, callNode, typeT, cbType, nil, "find", 1, 0, visited) {
		t.Fatal("expected first visit of T with shared visited map to allow autofix")
	}
	if !visited[typeT] {
		t.Fatal("expected T to be recorded in visited after traversing its union constraint")
	}
	if isReplacementPartIncompatible(chk, callNode, typeT, cbType, nil, "find", 1, 0, visited) {
		t.Fatal("expected revisited type parameter T to return false early")
	}
	if !isReplacementPartIncompatible(chk, callNode, typeU, cbType, nil, "find", 1, 0, visited) {
		t.Fatal("expected separate incompatible branch Rows in U's union constraint to prevent autofix")
	}
	// Pre-marking U as visited verifies the early return short-circuits even
	// when the type parameter's constraint contains an incompatible branch.
	if isReplacementPartIncompatible(chk, callNode, typeU, cbType, nil, "find", 1, 0, visited) {
		t.Fatal("expected revisited type parameter U to return false early")
	}
}
