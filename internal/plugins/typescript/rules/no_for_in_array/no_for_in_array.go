package no_for_in_array

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

func buildForInViolationMessage() rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "forInViolation",
		Description: "For-in loops over arrays skips holes, returns indices as strings, and may visit the prototype chain or other enumerable properties. Use a more robust iteration method such as for-of or array.forEach instead.",
	}
}

var NoForInArrayRule = rule.CreateRule(rule.Rule{
	Name:             "no-for-in-array",
	Schema:           rule.EmptyArraySchema,
	RequiresTypeInfo: true,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !utils.SourceFileMayHaveIdentifier(ctx.SourceFile, "for") || !utils.SourceFileMayHaveIdentifier(ctx.SourceFile, "in") {
			return nil
		}
		return buildListeners(ctx)
	},
})

func buildListeners(ctx rule.RuleContext) rule.RuleListeners {
	hasArrayishLength := func(t *checker.Type) bool {
		lengthProperty := checker.Checker_getPropertyOfType(ctx.TypeChecker, t, "length")
		if lengthProperty == nil {
			return false
		}

		return utils.IsTypeFlagSet(checker.Checker_getTypeOfSymbol(ctx.TypeChecker, lengthProperty), checker.TypeFlagsNumberLike)
	}
	isArrayLike := func(t *checker.Type) bool {
		return utils.TypeRecurser(t, func(t *checker.Type) bool {
			return utils.GetNumberIndexType(ctx.TypeChecker, t) != nil && hasArrayishLength(t)
		})
	}

	return rule.RuleListeners{
		ast.KindForInStatement: func(node *ast.Node) {
			t := utils.GetConstrainedTypeAtLocation(ctx.TypeChecker, node.AsForInOrOfStatement().Expression)

			if isArrayLike(t) {
				ctx.ReportRange(
					utils.GetForStatementHeadLoc(ctx.SourceFile, node),
					buildForInViolationMessage(),
				)
			}
		},
	}
}
