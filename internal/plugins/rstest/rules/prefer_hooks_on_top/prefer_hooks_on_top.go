package prefer_hooks_on_top

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	rstestUtils "github.com/web-infra-dev/rslint/internal/plugins/rstest/utils"
	"github.com/web-infra-dev/rslint/internal/rule"
	shared "github.com/web-infra-dev/rslint/internal/utils/test_framework/rules/prefer_hooks_on_top"
)

var PreferHooksOnTopRule = shared.NewRule(shared.Config{
	Name: "rstest/prefer-hooks-on-top",
	MayRun: func(ctx rule.RuleContext) bool {
		return rstestUtils.MayContainRstestHook(ctx) && rstestUtils.MayContainRstestTest(ctx)
	},
	Prepare: func(ctx rule.RuleContext) shared.Runtime {
		analysis := rstestUtils.GetRstestCallAnalysis(ctx)
		return shared.Runtime{
			Parse: func(node *ast.Node) *shared.ParsedCall {
				parsed := analysis.ParseFnCall(node)
				if parsed == nil {
					return nil
				}
				return &parsed.ParsedCall
			},
		}
	},
})
