// Ported from eslint-plugin-unicorn v81.0.2; see LICENSE.
package no_unused_iterator_helper

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/unicornutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

const (
	ruleName            = "no-unused-iterator-helper"
	suggestionMessageID = ruleName + "/suggestion"
)

var (
	dropMessage    = makeUnusedHelperMessage("drop")
	filterMessage  = makeUnusedHelperMessage("filter")
	flatMapMessage = makeUnusedHelperMessage("flatMap")
	mapMessage     = makeUnusedHelperMessage("map")
	takeMessage    = makeUnusedHelperMessage("take")

	suggestionMessage = rule.RuleMessage{
		Id:          suggestionMessageID,
		Description: "Use `.forEach()` to run the callback.",
	}
)

func makeUnusedHelperMessage(method string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          ruleName,
		Description: "Consume the iterator returned by `." + method + "(…)`; iterator helpers are lazy.",
		Data:        map[string]string{"method": method},
	}
}

func unusedHelperMessage(method string) rule.RuleMessage {
	switch method {
	case "drop":
		return dropMessage
	case "filter":
		return filterMessage
	case "flatMap":
		return flatMapMessage
	case "map":
		return mapMessage
	case "take":
		return takeMessage
	default:
		return makeUnusedHelperMessage(method)
	}
}

// isDiscardedExpression reports whether node is directly discarded (by an
// ExpressionStatement, a `void` expression, or a `for` loop initializer or
// incrementor) after unwrapping parentheses, `await`, and TypeScript
// expression wrappers. hasTSWrapper reports whether an authored TypeScript
// expression wrapper lies between node and the discarding parent.
func isDiscardedExpression(node *ast.Node) (hasTSWrapper bool, ok bool) {
	current := node
	for current.Parent != nil {
		parent := current.Parent
		switch parent.Kind {
		case ast.KindExpressionStatement:
			return hasTSWrapper, parent.AsExpressionStatement().Expression == current
		case ast.KindVoidExpression:
			return hasTSWrapper, parent.AsVoidExpression().Expression == current
		case ast.KindForStatement:
			forStmt := parent.AsForStatement()
			return hasTSWrapper, forStmt.Initializer == current || forStmt.Incrementor == current
		case ast.KindParenthesizedExpression, ast.KindAwaitExpression:
			if parent.Expression() != current {
				return false, false
			}
			current = parent
		case ast.KindAsExpression,
			ast.KindSatisfiesExpression,
			ast.KindNonNullExpression,
			ast.KindTypeAssertionExpression,
			ast.KindExpressionWithTypeArguments:
			if parent.Expression() != current {
				return false, false
			}
			if !utils.IsJSDocTypeCastWrapper(parent) {
				hasTSWrapper = true
			}
			current = parent
		default:
			return false, false
		}
	}
	return false, false
}

func canSuggestForEach(call *ast.Node, method string, hasTSWrapper bool) bool {
	if hasTSWrapper || method != "map" || call.TypeArgumentList() != nil {
		return false
	}
	args := call.Arguments()
	return len(args) == 1 && args[0].Kind != ast.KindSpreadElement
}

var NoUnusedIteratorHelperRule = rule.Rule{
	Name:   "unicorn/" + ruleName,
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, _ []any) rule.RuleListeners {
		if !utils.SourceFileMayHaveAnyIdentifier(ctx.SourceFile, "drop", "filter", "flatMap", "map", "take") {
			return nil
		}

		return rule.RuleListeners{
			ast.KindCallExpression: func(node *ast.Node) {
				hasTSWrapper, ok := isDiscardedExpression(node)
				if !ok {
					return
				}

				call, ok := unicornutil.MatchLazyIteratorHelperCall(&ctx, node)
				if !ok {
					return
				}

				method := call.Property.Text()
				message := unusedHelperMessage(method)
				if !canSuggestForEach(node, method, hasTSWrapper) {
					ctx.ReportNode(call.Property, message)
					return
				}

				ctx.ReportNodeWithDeferredSuggestions(call.Property, message, func() []rule.RuleSuggestion {
					return []rule.RuleSuggestion{{
						Message:  suggestionMessage,
						FixesArr: []rule.RuleFix{rule.RuleFixReplace(ctx.SourceFile, call.Property, "forEach")},
					}}
				})
			},
		}
	},
}
