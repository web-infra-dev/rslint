package consistent_date_clone

import (
	"cmp"
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/unicornutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

const messageID = "consistent-date-clone/error"

var unnecessaryGetTimeMessage = rule.RuleMessage{
	Id:          messageID,
	Description: "Unnecessary `.getTime()` call.",
}

func isSingleArgumentDateConstruction(node *ast.Node) bool {
	if node == nil || !ast.IsNewExpression(node) {
		return false
	}

	arguments := node.Arguments()
	if len(arguments) != 1 || ast.IsSpreadElement(arguments[0]) {
		return false
	}

	callee := ast.SkipParentheses(node.Expression())
	return callee != nil && ast.IsIdentifier(callee) && callee.AsIdentifier().Text == "Date"
}

var (
	zeroArguments      = 0
	getTimeCallOptions = unicornutil.DotMethodCallOptions{
		Method:          "getTime",
		ArgumentsLength: &zeroArguments,
	}
)

// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v74.0.0/docs/rules/consistent-date-clone.md
var ConsistentDateCloneRule = rule.Rule{
	Name:   "unicorn/consistent-date-clone",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !utils.SourceFileMayHaveIdentifier(ctx.SourceFile, "getTime") ||
			!utils.SourceFileMayHaveIdentifier(ctx.SourceFile, "Date") {
			return nil
		}
		// Copy after early exit so ctx does not escape on the fast path.
		ruleCtx := ctx
		type pendingClone struct {
			node        *ast.Node
			reportRange core.TextRange
			getTimeCall unicornutil.DotMethodCall
		}
		var pending []pendingClone
		return rule.RuleListeners{
			ast.KindNewExpression: func(node *ast.Node) {
				if !isSingleArgumentDateConstruction(node) {
					return
				}

				argument := ast.SkipParentheses(node.Arguments()[0])
				if argument == nil || ast.IsOptionalChain(argument) {
					return
				}
				getTimeCall, ok := unicornutil.MatchDotMethodCall(argument, getTimeCallOptions)
				if !ok {
					return
				}

				reportRange := utils.TrimNodeTextRange(ruleCtx.SourceFile, getTimeCall.Property).
					WithEnd(getTimeCall.Call.End())
				pending = append(pending, pendingClone{node: node, reportRange: reportRange, getTimeCall: getTimeCall})
			},
			// Emit in post-order so a nested clone reports before its enclosing
			// clone, matching ESLint's source-ordered diagnostics without
			// enabling exit dispatch on every AST node.
			rule.ListenerOnExit(ast.KindEndOfFile): func(*ast.Node) {
				if len(pending) == 0 {
					return
				}
				if len(pending) > 1 {
					slices.SortFunc(pending, func(a, b pendingClone) int {
						if d := cmp.Compare(a.node.End(), b.node.End()); d != 0 {
							return d
						}
						return cmp.Compare(b.node.Pos(), a.node.Pos())
					})
				}
				for _, item := range pending {
					getTimeCall := item.getTimeCall
					ruleCtx.ReportRangeWithDeferredFixes(item.reportRange, unnecessaryGetTimeMessage, func() []rule.RuleFix {
						return unicornutil.RemoveMethodCallFixes(getTimeCall)
					})
				}
			},
		}
	},
}
