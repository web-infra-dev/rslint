package no_interpolation_in_snapshots

import (
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/plugins/jest/utils"
	"github.com/web-infra-dev/rslint/internal/rule"
	rslintUtils "github.com/web-infra-dev/rslint/internal/utils"
)

var inlineSnapshotMatchers = []string{
	"toMatchInlineSnapshot",
	"toThrowErrorMatchingInlineSnapshot",
}

func buildNoInterpolationMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "noInterpolation",
		Description: "Do not use string interpolation inside of snapshots",
	}
}

var NoInterpolationInSnapshotsRule = rule.Rule{
	Name:   "jest/no-interpolation-in-snapshots",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !utils.MayContainJestExpect(ctx) ||
			!rslintUtils.SourceFileMayHaveAnyIdentifier(ctx.SourceFile, inlineSnapshotMatchers...) ||
			(ctx.SourceFile != nil && !strings.Contains(ctx.SourceFile.Text(), "${")) {
			return nil
		}
		ruleCtx := ctx
		analysis := utils.GetJestCallAnalysis(ruleCtx)
		return rule.RuleListeners{
			ast.KindCallExpression: func(node *ast.Node) {
				jestFnCall := analysis.ParseExpectCall(node)

				if jestFnCall == nil ||
					!utils.INLINE_SNAPSHOT_MATCHERS[jestFnCall.Matcher] {
					return
				}

				for _, arg := range node.Arguments() {
					if arg := ast.SkipParentheses(arg); arg != nil && arg.Kind == ast.KindTemplateExpression {
						ruleCtx.ReportNode(arg, buildNoInterpolationMessage())
					}
				}
			},
		}
	},
}
