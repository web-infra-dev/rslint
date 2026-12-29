package no_conditional_expect

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	rstestUtils "github.com/web-infra-dev/rslint/internal/plugins/rstest/utils"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	shared "github.com/web-infra-dev/rslint/internal/utils/test_framework/rules/no_conditional_expect"
)

func sourceMayContainConditionalRstestExpect(sourceFile *ast.SourceFile) bool {
	return utils.SourceFileMayHaveIdentifier(sourceFile, "expect")
}

var NoConditionalExpectRule = shared.NewRule(shared.Config{
	Name: "rstest/no-conditional-expect",
	MayRun: func(ctx rule.RuleContext) bool {
		return sourceMayContainConditionalRstestExpect(ctx.SourceFile)
	},
	Prepare: func(ctx rule.RuleContext) shared.Runtime {
		analysis := rstestUtils.GetRstestCallAnalysis(ctx)
		return shared.Runtime{
			TestCallbackFunctions: analysis.Callbacks().Functions,
			IsTestCall: func(node *ast.Node) bool {
				return analysis.ParseTestCall(node) != nil
			},
			IsExpectCall: func(node *ast.Node) bool {
				return analysis.IsExpectCall(node)
			},
		}
	},
})
