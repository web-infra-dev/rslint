package no_non_null_asserted_optional_chain

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/rule"
)

// isUnparenthesizedOptionalChain reports whether node belongs to an optional
// chain without crossing a ParenthesizedExpression boundary — matching
// TSESTree's ChainExpression membership across member access, call, and
// non-null assertion nodes (independent of tsgo's NodeFlagsOptionalChain,
// which is not set on NonNullExpression before `?.` or chained `!`).
func isUnparenthesizedOptionalChain(node *ast.Node) bool {
	for node != nil {
		switch node.Kind {
		case ast.KindPropertyAccessExpression:
			if node.AsPropertyAccessExpression().QuestionDotToken != nil {
				return true
			}
			node = node.AsPropertyAccessExpression().Expression
		case ast.KindElementAccessExpression:
			if node.AsElementAccessExpression().QuestionDotToken != nil {
				return true
			}
			node = node.AsElementAccessExpression().Expression
		case ast.KindCallExpression:
			if node.AsCallExpression().QuestionDotToken != nil {
				return true
			}
			node = node.AsCallExpression().Expression
		case ast.KindNonNullExpression:
			node = node.AsNonNullExpression().Expression
		default:
			return false
		}
	}
	return false
}

// isContinuedByOptionalChain reports whether node is the immediate base
// expression of an enclosing member access, call, or non-null assertion
// without intervening parentheses — i.e., NOT the outermost expression of its
// TSESTree ChainExpression.
func isContinuedByOptionalChain(node *ast.Node) bool {
	parent := node.Parent
	if parent == nil {
		return false
	}
	switch parent.Kind {
	case ast.KindPropertyAccessExpression:
		return parent.AsPropertyAccessExpression().Expression == node
	case ast.KindElementAccessExpression:
		return parent.AsElementAccessExpression().Expression == node
	case ast.KindCallExpression:
		return parent.AsCallExpression().Expression == node
	case ast.KindNonNullExpression:
		return parent.AsNonNullExpression().Expression == node
	default:
		return false
	}
}

var NoNonNullAssertedOptionalChainRule = rule.CreateRule(rule.Rule{
	Name:   "no-non-null-asserted-optional-chain",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		msg := rule.RuleMessage{
			Id:          "noNonNullOptionalChain",
			Description: "Optional chain expressions can return undefined by design - using a non-null assertion is unsafe and wrong.",
		}
		suggestMsg := rule.RuleMessage{
			Id:          "suggestRemovingNonNull",
			Description: "You should remove the non-null assertion.",
		}

		return rule.RuleListeners{
			ast.KindNonNullExpression: func(node *ast.Node) {
				expression := node.AsNonNullExpression().Expression

				// Case 1 (`ChainExpression > TSNonNullExpression`):
				// NonNullExpression is at the outermost end of an unparenthesized
				// optional chain, e.g., `foo?.bar!`, `(foo?.bar!)`, `foo?.bar!!`.
				if isUnparenthesizedOptionalChain(node) && !isContinuedByOptionalChain(node) {
					s := scanner.GetScannerForSourceFile(ctx.SourceFile, expression.End())
					fix := rule.RuleFixRemoveRange(s.TokenRange())
					ctx.ReportNodeWithSuggestions(node, msg,
						rule.RuleSuggestion{
							Message:  suggestMsg,
							FixesArr: []rule.RuleFix{fix},
						},
					)
					return
				}

				// Case 2 (`TSNonNullExpression > ChainExpression`):
				// NonNullExpression wraps a parenthesized optional chain,
				// e.g., `(foo?.bar)!`, `(foo?.bar)!.baz`, `((foo?.bar))!`.
				if expression.Kind == ast.KindParenthesizedExpression && isUnparenthesizedOptionalChain(ast.SkipParentheses(expression)) {
					s := scanner.GetScannerForSourceFile(ctx.SourceFile, expression.End())
					fix := rule.RuleFixRemoveRange(s.TokenRange())
					ctx.ReportNodeWithSuggestions(node, msg,
						rule.RuleSuggestion{
							Message:  suggestMsg,
							FixesArr: []rule.RuleFix{fix},
						},
					)
					return
				}
			},
		}
	},
})
