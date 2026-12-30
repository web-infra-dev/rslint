package no_array_delete

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

func buildNoArrayDeleteMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "noArrayDelete",
		Description: "Using the `delete` operator with an array expression is unsafe.",
	}
}
func buildUseSpliceMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "useSplice",
		Description: "Use `array.splice()` instead.",
	}
}

var NoArrayDeleteRule = rule.CreateRule(rule.Rule{
	Name:             "no-array-delete",
	Schema:           rule.EmptyArraySchema,
	RequiresTypeInfo: true,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !utils.SourceFileMayHaveIdentifier(ctx.SourceFile, "delete") {
			return nil
		}
		return buildListeners(ctx)
	},
})

func buildListeners(ctx rule.RuleContext) rule.RuleListeners {
	isUnderlyingTypeArray := func(t *checker.Type) bool {
		if utils.IsTypeFlagSet(t, checker.TypeFlagsUnion) {
			for _, t := range t.Types() {
				if !checker.Checker_isArrayOrTupleType(ctx.TypeChecker, t) {
					return false
				}
			}
			return true
		}

		if utils.IsTypeFlagSet(t, checker.TypeFlagsIntersection) {
			for _, t := range t.Types() {
				if checker.Checker_isArrayOrTupleType(ctx.TypeChecker, t) {
					return true
				}
			}
			return false
		}

		return checker.Checker_isArrayOrTupleType(ctx.TypeChecker, t)
	}

	return rule.RuleListeners{
		ast.KindDeleteExpression: func(node *ast.Node) {
			if node.Kind != ast.KindDeleteExpression {
				return
			}
			deleteExpression := ast.SkipParentheses(node.AsDeleteExpression().Expression)

			// Upstream ignores ChainExpression (e.g. `delete arr?.[0]`, `delete obj?.arr[0]`).
			// In tsgo, optional chains are represented on the access node itself rather than
			// via a ChainExpression wrapper, so reject them explicitly.
			if !ast.IsElementAccessExpression(deleteExpression) || ast.IsOptionalChain(deleteExpression) {
				return
			}

			expression := deleteExpression.AsElementAccessExpression()

			argType := utils.GetConstrainedTypeAtLocation(ctx.TypeChecker, expression.Expression)

			if !isUnderlyingTypeArray(argType) {
				return
			}

			ctx.ReportNodeWithDeferredSuggestions(node, buildNoArrayDeleteMessage(), func() []rule.RuleSuggestion {
				expressionRange := utils.TrimNodeTextRange(ctx.SourceFile, expression.Expression)
				argumentRange := utils.TrimNodeTextRange(ctx.SourceFile, expression.ArgumentExpression)

				deleteTokenRange := scanner.GetRangeOfTokenAtPosition(ctx.SourceFile, node.Pos())
				leftBracketTokenRange := scanner.GetRangeOfTokenAtPosition(ctx.SourceFile, expressionRange.End())
				rightBracketTokenRange := scanner.GetRangeOfTokenAtPosition(ctx.SourceFile, argumentRange.End())

				openReplacement := ".splice("
				closeReplacement := ", 1)"
				if utils.IsCommaOperator(expression.ArgumentExpression) {
					openReplacement = ".splice(("
					closeReplacement = "), 1)"
				}

				return []rule.RuleSuggestion{
					{
						Message: buildUseSpliceMessage(),
						FixesArr: []rule.RuleFix{
							rule.RuleFixRemoveRange(deleteTokenRange),
							rule.RuleFixReplaceRange(leftBracketTokenRange, openReplacement),
							rule.RuleFixReplaceRange(rightBracketTokenRange, closeReplacement),
						},
					},
				}
			})
		},
	}
}
