package prefer_math_min_max

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

const (
	messageID    = "prefer-math-min-max"
	suggestionID = "replace-with-math-min-max"
)

// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v80.0.0/rules/prefer-math-min-max.js
var PreferMathMinMaxRule = rule.Rule{
	Name:   "unicorn/prefer-math-min-max",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, _ []any) rule.RuleListeners {
		analyzer := operandAnalyzer{
			ctx:          &ctx,
			isTypeScript: isTypeScriptSourceFile(ctx.SourceFile),
		}
		return rule.RuleListeners{
			ast.KindConditionalExpression: func(node *ast.Node) {
				conditional := node.AsConditionalExpression()
				test := utils.ESTreeRuntimeExpression(conditional.Condition)
				if !ast.IsBinaryExpression(test) {
					return
				}
				comparison := test.AsBinaryExpression()
				method := mathMethod(ctx.SourceFile, comparison, conditional)
				if method == "" {
					return
				}

				left, right := comparison.Left, comparison.Right
				if analyzer.skipOperand(left) || analyzer.skipOperand(right) {
					return
				}

				span := utils.TrimNodeTextRange(ctx.SourceFile, node)
				data := map[string]string{"method": method}
				ctx.ReportRangeWithDeferredSuggestions(span, rule.RuleMessage{
					Id:          messageID,
					Description: "Prefer `Math." + method + "()` to simplify ternary expressions.",
					Data:        data,
				}, func() []rule.RuleSuggestion {
					fixes := mathCallFixes(&ctx, node, span, left, right, method)
					if len(fixes) == 0 {
						return nil
					}
					return []rule.RuleSuggestion{{
						Message: rule.RuleMessage{
							Id:          suggestionID,
							Description: "Replace with `Math." + method + "()`.",
							Data:        data,
						},
						FixesArr: fixes,
					}}
				})
			},
		}
	},
}

func isTypeScriptSourceFile(file *ast.SourceFile) bool {
	if file == nil {
		return false
	}
	kind := file.ScriptKind
	if kind == core.ScriptKindUnknown {
		kind = core.GetScriptKindFromFileName(file.FileName())
	}
	return kind == core.ScriptKindTS || kind == core.ScriptKindTSX
}

func mathMethod(file *ast.SourceFile, comparison *ast.BinaryExpression, conditional *ast.ConditionalExpression) string {
	var whenOrdered, whenReversed string
	switch comparison.OperatorToken.Kind {
	case ast.KindLessThanToken, ast.KindLessThanEqualsToken:
		whenOrdered, whenReversed = "min", "max"
	case ast.KindGreaterThanToken, ast.KindGreaterThanEqualsToken:
		whenOrdered, whenReversed = "max", "min"
	default:
		return ""
	}

	// Upstream compares source spelling after unwrapping casts. Keep distinct
	// spellings such as obj.key and obj["key"] distinct.
	source := file.Text()
	left := scanner.GetTextOfNodeFromSourceText(source, unwrapOperand(comparison.Left), false)
	consequent := scanner.GetTextOfNodeFromSourceText(source, unwrapOperand(conditional.WhenTrue), false)
	if left == consequent {
		right := scanner.GetTextOfNodeFromSourceText(source, unwrapOperand(comparison.Right), false)
		alternate := scanner.GetTextOfNodeFromSourceText(source, unwrapOperand(conditional.WhenFalse), false)
		if right != alternate {
			return ""
		}
		// When all four expressions match, upstream prefers min.
		if left == right {
			return "min"
		}
		return whenOrdered
	}

	right := scanner.GetTextOfNodeFromSourceText(source, unwrapOperand(comparison.Right), false)
	if right != consequent {
		return ""
	}
	alternate := scanner.GetTextOfNodeFromSourceText(source, unwrapOperand(conditional.WhenFalse), false)
	if left == alternate {
		return whenReversed
	}
	return ""
}

func unwrapOperand(node *ast.Node) *ast.Node {
	node = utils.ESTreeRuntimeExpression(node)
	if node == nil {
		return nil
	}
	return ast.SkipOuterExpressions(node, ast.OEKParentheses|ast.OEKTypeAssertions|ast.OEKNonNullAssertions)
}
