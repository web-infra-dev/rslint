package no_error_equal

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	jestUtils "github.com/web-infra-dev/rslint/internal/plugins/jest/utils"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	rslintUtils "github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/typeutil"
)

var errorEqualMatchers = []string{"toEqual", "toStrictEqual"}

var NoErrorEqualRule = rule.Rule{
	Name:             "jest/no-error-equal",
	RequiresTypeInfo: true,
	Schema:           rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !jestUtils.MayContainJestExpect(ctx) ||
			!rslintUtils.SourceFileMayHaveAnyIdentifier(ctx.SourceFile, errorEqualMatchers...) {
			return nil
		}
		ruleCtx := ctx
		analysis := jestUtils.GetJestCallAnalysis(ruleCtx)
		return rule.RuleListeners{
			ast.KindCallExpression: func(node *ast.Node) {
				parsed := analysis.ParseExpectCall(node)
				if parsed == nil || (parsed.Matcher != "toEqual" && parsed.Matcher != "toStrictEqual") {
					return
				}

				// The head must be called directly: expect(value).toEqual(...),
				// not a member such as expect.extend(...).toEqual(...).
				head := parsed.Head.Local.Node
				if head == nil {
					return
				}
				headCall := ast.WalkUpParenthesizedExpressions(head.Parent)
				if headCall == nil || headCall.Kind != ast.KindCallExpression ||
					ast.SkipParentheses(headCall.AsCallExpression().Expression) != head {
					return
				}

				// A missing argument has no type to inspect and is never an Error.
				arguments := headCall.AsCallExpression().Arguments
				if arguments == nil || len(arguments.Nodes) == 0 {
					return
				}

				argument := arguments.Nodes[0]
				if !typeutil.IsBuiltinSymbolLike(program.FromContext(&ruleCtx), ruleCtx.TypeChecker, ruleCtx.TypeChecker.GetTypeAtLocation(argument), "Error") {
					return
				}

				ruleCtx.ReportNode(node, rule.RuleMessage{
					Id:          "equalError",
					Description: "Avoid using equality matchers to check errors",
				})
			},
		}
	},
}
