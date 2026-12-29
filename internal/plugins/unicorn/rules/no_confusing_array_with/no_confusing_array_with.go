// Ported from eslint-plugin-unicorn v81.0.2; see LICENSE.
package no_confusing_array_with

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/unicornutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
)

const expressionWrappers = ast.OEKParentheses | ast.OEKAssertions | ast.OEKExpressionsWithTypeArguments

var (
	minWithArguments = 1
	withCallOptions  = unicornutil.DotMethodCallOptions{
		Method:           "with",
		MinimumArguments: &minWithArguments,
	}
	arrayReceiverOptions = unicornutil.ArrayReceiverOptions{
		CheckArrayProducers:    true,
		CheckInterfaceHeritage: true,
		ReadJSDoc:              true,
	}
	negativeIndexMessage = rule.RuleMessage{
		Id:          "negative-index",
		Description: "Avoid using a negative index with `Array#with()`.",
	}
	lengthIndexMessage = rule.RuleMessage{
		Id:          "length-index",
		Description: "Avoid using `.length` as the index in `Array#with()`.",
	}
)

// NoConfusingArrayWithRule disallows confusing uses of `Array#with()`,
// specifically static negative indices (which throw a RangeError on empty
// arrays) and `.length` on the same receiver (which is always out of bounds).
//
// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/docs/rules/no-confusing-array-with.md
var NoConfusingArrayWithRule = rule.Rule{
	Name:   "unicorn/no-confusing-array-with",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, _ []any) rule.RuleListeners {
		if !utils.SourceFileMayHaveIdentifier(ctx.SourceFile, "with") {
			return nil
		}
		// Copy after early exit so ctx does not escape on the fast path.
		ruleCtx := ctx
		return rule.RuleListeners{
			ast.KindCallExpression: func(node *ast.Node) {
				call, ok := unicornutil.MatchDotMethodCall(node, withCallOptions)
				if !ok {
					return
				}

				message := confusingIndexMessage(call.Call.Arguments()[0], call.Object)
				if message == nil || unicornutil.ShouldSkipKnownNonArrayReceiverWithOptions(ruleCtx, call.Object, arrayReceiverOptions) {
					return
				}

				ruleCtx.ReportNode(call.Property, *message)
			},
		}
	},
}

func confusingIndexMessage(indexNode, object *ast.Node) *rule.RuleMessage {
	if isNegativeStaticIndex(indexNode) {
		return &negativeIndexMessage
	}
	if isLengthOf(indexNode, object) {
		return &lengthIndexMessage
	}
	return nil
}

// isNegativeStaticIndex reports whether indexNode evaluates to a static numeric
// literal (optionally signed with unary `+` / `-` and wrapped in parentheses or
// TypeScript assertions) whose truncated integer value is negative (`<= -1`).
func isNegativeStaticIndex(node *ast.Node) bool {
	negative := false
	for {
		if node == nil {
			return false
		}
		node = ast.SkipOuterExpressions(node, expressionWrappers)
		if node == nil {
			return false
		}
		if node.Kind != ast.KindPrefixUnaryExpression {
			break
		}
		unary := node.AsPrefixUnaryExpression()
		switch unary.Operator {
		case ast.KindMinusToken:
			negative = !negative
		case ast.KindPlusToken:
		default:
			return false
		}
		node = unary.Operand
	}
	if !negative || node.Kind != ast.KindNumericLiteral {
		return false
	}
	// Every JS numeric literal is non-negative, so Math.trunc(-v) < 0 holds
	// iff v >= 1 (including +Inf from overflow literals like 1e309).
	value, ok := ecmascript.StringToNumber(node.Text())
	return ok && value >= 1
}

// isLengthOf reports whether node is a non-optional, non-computed `.length`
// property access on an expression referencing the same value as object.
func isLengthOf(node, object *ast.Node) bool {
	if node == nil {
		return false
	}
	node = ast.SkipOuterExpressions(node, expressionWrappers)
	if node == nil || !ast.IsPropertyAccessExpression(node) || ast.IsOptionalChain(node) {
		return false
	}
	name := node.Name()
	return name != nil &&
		ast.IsIdentifier(name) &&
		name.Text() == "length" &&
		unicornutil.IsSameComparisonOperand(node.Expression(), object)
}
