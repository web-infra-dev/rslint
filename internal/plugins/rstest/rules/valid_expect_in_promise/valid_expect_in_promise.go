package valid_expect_in_promise

import (
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	rstestUtils "github.com/web-infra-dev/rslint/internal/plugins/rstest/utils"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	shared "github.com/web-infra-dev/rslint/internal/utils/test_framework/rules/valid_expect_in_promise"
)

var ValidExpectInPromiseRule = shared.NewRule(shared.Config{
	Name:               "rstest/valid-expect-in-promise",
	MayRun:             rstestUtils.MayContainRstestTest,
	MessageDescription: "This promise should either be returned or awaited to ensure the assertions in its chain are called",
	Prepare: func(ctx rule.RuleContext) shared.Runtime {
		analysis := rstestUtils.GetRstestCallAnalysis(ctx)
		return shared.Runtime{
			TestCallbackFunctions: analysis.Callbacks().Functions,
			IsAssertionCall: func(node *ast.Node) bool {
				return analysis.IsExpectCall(node) || analysis.IsAssertCall(node)
			},
			IsAsyncAssertionSink: func(callNode, value *ast.Node) bool {
				if callNode == nil || callNode.Kind != ast.KindCallExpression {
					return false
				}
				top := rstestUtils.FindTopMostCallExpression(callNode)
				parsed := analysis.ParseExpectCall(top)
				if parsed == nil ||
					(!slices.Contains(parsed.Modifiers, "resolves") &&
						!slices.Contains(parsed.Modifiers, "rejects")) ||
					parsed.Head == nil || parsed.Head.AsCallExpression().Arguments == nil ||
					len(parsed.Head.AsCallExpression().Arguments.Nodes) == 0 {
					return false
				}
				return utils.SkipAssertionsAndParens(parsed.Head.AsCallExpression().Arguments.Nodes[0]) ==
					utils.SkipAssertionsAndParens(value)
			},
		}
	},
})
