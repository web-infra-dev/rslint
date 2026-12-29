package prefer_lowercase_title

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	jestUtils "github.com/web-infra-dev/rslint/internal/plugins/jest/utils"
	"github.com/web-infra-dev/rslint/internal/rule"
	testFramework "github.com/web-infra-dev/rslint/internal/utils/test_framework"
	shared "github.com/web-infra-dev/rslint/internal/utils/test_framework/rules/prefer_lowercase_title"
)

var PreferLowercaseTitleRule = shared.NewRule(shared.Config{
	Name:   "jest/prefer-lowercase-title",
	MayRun: jestUtils.MayContainJestBlock,
	DescribeAliases: []string{
		"describe", "fdescribe", "xdescribe", "context",
	},
	TestAliases: []string{
		"test", "xtest",
	},
	ItAliases: []string{
		"it", "xit", "fit",
	},
	Prepare: func(ctx rule.RuleContext) shared.Runtime {
		analysis := jestUtils.GetJestCallAnalysis(ctx)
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
