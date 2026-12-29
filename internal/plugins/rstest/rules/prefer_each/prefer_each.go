package prefer_each

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	rstestUtils "github.com/web-infra-dev/rslint/internal/plugins/rstest/utils"
	"github.com/web-infra-dev/rslint/internal/rule"
	internalUtils "github.com/web-infra-dev/rslint/internal/utils"
	testFramework "github.com/web-infra-dev/rslint/internal/utils/test_framework"
	shared "github.com/web-infra-dev/rslint/internal/utils/test_framework/rules/prefer_each"
)

var PreferEachRule = shared.NewRule(shared.Config{
	Name: "rstest/prefer-each",
	MayRun: func(ctx rule.RuleContext) bool {
		return rstestUtils.MayContainRstestFnCall(ctx) && internalUtils.SourceFileMayHaveIdentifier(ctx.SourceFile, "for")
	},
	// @rstest/playwright has no `it` and globals can be disabled, so a single
	// registered test is recommended under the API name it actually resolved to.
	SingleTestFn: func(name string) string {
		if name == "it" {
			return "it"
		}
		return "test"
	},
	Prepare: func(ctx rule.RuleContext) shared.Runtime {
		analysis := rstestUtils.GetRstestCallAnalysis(ctx)
		return shared.Runtime{
			Parse: func(node *ast.Node) *testFramework.ParsedCall {
				parsed := analysis.ParseFnCall(node)
				if parsed == nil {
					return nil
				}
				return &parsed.ParsedCall
			},
		}
	},
})
