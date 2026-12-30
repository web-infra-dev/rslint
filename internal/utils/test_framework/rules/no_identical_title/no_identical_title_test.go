package no_identical_title

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/rule"
	testFramework "github.com/web-infra-dev/rslint/internal/utils/test_framework"
)

func TestNewRuleParsesEachCallOnce(t *testing.T) {
	parseCount := 0
	sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/test.ts",
		PathKey:  "/test.ts",
	}, "describe(); nested();", core.ScriptKindTS)
	calls := make([]*ast.Node, 0, 2)
	var collectCalls func(*ast.Node) bool
	collectCalls = func(node *ast.Node) bool {
		if node.Kind == ast.KindCallExpression {
			calls = append(calls, node)
		}
		return node.ForEachChild(collectCalls)
	}
	sourceFile.AsNode().ForEachChild(collectCalls)
	if len(calls) != 2 {
		t.Fatalf("parsed %d CallExpressions, want 2", len(calls))
	}
	describeCall, nestedCall := calls[0], calls[1]
	r := NewRule(Config{
		Name: "test/no-identical-title",
		Prepare: func(ctx rule.RuleContext) Runtime {
			return Runtime{
				Parse: func(node *ast.Node) *ParsedCall {
					parseCount++
					if node != describeCall {
						return nil
					}
					return &ParsedCall{Call: &testFramework.ParsedCall{Kind: testFramework.FnKindDescribe}}
				},
			}
		},
	})

	listeners := r.Run(rule.RuleContext{}, nil)
	if len(listeners) != 1 || listeners[ast.KindCallExpression] == nil {
		t.Fatalf("expected only KindCallExpression enter listener, got %v", listeners)
	}
	for kind := range listeners {
		if kind >= rule.ListenerPhaseStride {
			t.Fatalf("unexpected non-enter listener registered: %v", kind)
		}
	}

	listeners[ast.KindCallExpression](describeCall)
	listeners[ast.KindCallExpression](nestedCall)

	if parseCount != 2 {
		t.Fatalf("Parse called %d times, want once for each CallExpression", parseCount)
	}
}

func TestNewRuleEnterOnlyDescribeScopePruning(t *testing.T) {
	t.Parallel()

	source := `
describe("a", () => describe("b", () => {
  it("same", () => {});
  it("same", () => {});
}));
it("same", () => {});
describe("a", () => {});
`
	sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/test.ts",
		PathKey:  "/test.ts",
	}, source, core.ScriptKindTS)

	var diagnostics []rule.RuleDiagnostic
	ctx := rule.RuleContext{SourceFile: sourceFile}.WithReporter(
		"test/no-identical-title",
		rule.SeverityError,
		func(d rule.RuleDiagnostic) {
			diagnostics = append(diagnostics, d)
		},
	)
	r := NewRule(Config{
		Name: "test/no-identical-title",
		Prepare: func(rule.RuleContext) Runtime {
			return Runtime{
				Parse: func(node *ast.Node) *ParsedCall {
					if node.Kind != ast.KindCallExpression {
						return nil
					}
					callee := ast.SkipParentheses(node.AsCallExpression().Expression)
					if callee == nil || callee.Kind != ast.KindIdentifier {
						return nil
					}
					switch callee.AsIdentifier().Text {
					case "describe":
						return &ParsedCall{Call: &testFramework.ParsedCall{Kind: testFramework.FnKindDescribe}}
					case "it":
						return &ParsedCall{Call: &testFramework.ParsedCall{Kind: testFramework.FnKindTest}}
					default:
						return nil
					}
				},
			}
		},
	})

	listeners := r.Run(ctx, nil)
	for kind := range listeners {
		if kind >= rule.ListenerPhaseStride {
			t.Fatalf("unexpected non-enter listener registered: %v", kind)
		}
	}

	var visit func(*ast.Node) bool
	visit = func(node *ast.Node) bool {
		if fn := listeners[node.Kind]; fn != nil {
			fn(node)
		}
		return node.ForEachChild(visit)
	}
	sourceFile.AsNode().ForEachChild(visit)

	if len(diagnostics) != 2 {
		t.Fatalf("reported %d diagnostics, want 2: %+v", len(diagnostics), diagnostics)
	}
	if diagnostics[0].Message.Id != "multipleTestTitle" {
		t.Errorf("diagnostics[0].Message.Id = %q, want multipleTestTitle", diagnostics[0].Message.Id)
	}
	if diagnostics[1].Message.Id != "multipleDescribeTitle" {
		t.Errorf("diagnostics[1].Message.Id = %q, want multipleDescribeTitle", diagnostics[1].Message.Id)
	}
}
