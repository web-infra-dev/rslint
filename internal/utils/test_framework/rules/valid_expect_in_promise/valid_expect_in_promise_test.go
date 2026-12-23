package valid_expect_in_promise

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/binder"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule/ruleruntime"
)

func TestResolveFunctionCachesPositiveAndNegativeSymbols(t *testing.T) {
	code := `
function check(x: number) { expect(x).toBe(1); }
type check = (x: number) => void;
let mutableHandler = (x: number) => { expect(x).toBe(1); };
mutableHandler = () => {};
load().then(check);
load().then(check);
load().then(mutableHandler);
load().then(mutableHandler);
`
	sourceFile := parser.ParseSourceFile(
		ast.SourceFileParseOptions{
			FileName: "/resolve-cache.test.ts",
			PathKey:  "/resolve-cache.test.ts",
		},
		code,
		core.ScriptKindTS,
	)
	binder.BindSourceFile(sourceFile)
	refs := ruleruntime.NewRefStore(sourceFile, &core.CompilerOptions{}, nil, ruleruntime.RefStoreInit{})

	a := &analyzer{
		ctx: rule.RuleContext{
			SourceFile: sourceFile,
			Refs:       refs,
		},
		resolvedFunctions: map[*ast.Symbol]*ast.Node{},
	}

	var checkIds, mutableIds []*ast.Node
	var walk func(*ast.Node) bool
	walk = func(node *ast.Node) bool {
		if node.Kind == ast.KindCallExpression {
			call := node.AsCallExpression()
			if call.Arguments != nil && len(call.Arguments.Nodes) == 1 {
				arg := call.Arguments.Nodes[0]
				if arg.Kind == ast.KindIdentifier {
					switch arg.AsIdentifier().Text {
					case "check":
						checkIds = append(checkIds, arg)
					case "mutableHandler":
						mutableIds = append(mutableIds, arg)
					}
				}
			}
		}
		return node.ForEachChild(walk)
	}
	sourceFile.AsNode().ForEachChild(walk)

	if len(checkIds) != 2 || len(mutableIds) != 2 {
		t.Fatalf("expected 2 check and 2 mutableHandler refs, got %d and %d", len(checkIds), len(mutableIds))
	}

	firstCheck := a.resolveFunction(checkIds[0])
	if firstCheck == nil || firstCheck.Kind != ast.KindFunctionDeclaration {
		t.Fatalf("expected FunctionDeclaration for check, got %v", firstCheck)
	}
	if secondCheck := a.resolveFunction(checkIds[1]); secondCheck != firstCheck {
		t.Fatalf("expected cached FunctionDeclaration on second lookup, got %v", secondCheck)
	}
	if got := a.resolveFunction(mutableIds[0]); got != nil {
		t.Fatalf("expected nil for mutableHandler, got %v", got)
	}
	if got := a.resolveFunction(mutableIds[1]); got != nil {
		t.Fatalf("expected cached nil for mutableHandler, got %v", got)
	}

	checkSym := refs.Resolve(checkIds[0])
	mutableSym := refs.Resolve(mutableIds[0])
	if resolved, cached := a.resolvedFunctions[checkSym]; !cached || resolved != firstCheck {
		t.Fatalf("expected positive cache entry for checkSym, got cached=%t resolved=%v", cached, resolved)
	}
	if resolved, cached := a.resolvedFunctions[mutableSym]; !cached || resolved != nil {
		t.Fatalf("expected negative cache entry for mutableSym, got cached=%t resolved=%v", cached, resolved)
	}
}
