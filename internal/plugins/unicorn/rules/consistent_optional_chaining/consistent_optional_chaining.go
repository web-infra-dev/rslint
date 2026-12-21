// Ported from eslint-plugin-unicorn v81.0.2; see LICENSE.
package consistent_optional_chaining

import (
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/unicornutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
)

const (
	messageIDRemoveOptional        = "consistent-optional-chaining/remove-optional"
	messageIDUseOptional           = "consistent-optional-chaining/use-optional"
	messageIDSuggestRemoveOptional = "consistent-optional-chaining/suggest-remove-optional"
	messageIDSuggestUseOptional    = "consistent-optional-chaining/suggest-use-optional"

	memberWrapperKinds = ast.OEKParentheses | ast.OEKAssertions | ast.OEKExpressionsWithTypeArguments
)

var (
	removeOptionalMessage = rule.RuleMessage{
		Id:          messageIDRemoveOptional,
		Description: "Remove unnecessary optional chaining.",
	}
	useOptionalMessage = rule.RuleMessage{
		Id:          messageIDUseOptional,
		Description: "Use optional chaining consistently.",
	}
	suggestRemoveOptionalMessage = rule.RuleMessage{
		Id:          messageIDSuggestRemoveOptional,
		Description: "Remove optional chaining.",
	}
	suggestUseOptionalMessage = rule.RuleMessage{
		Id:          messageIDSuggestUseOptional,
		Description: "Use optional chaining.",
	}
)

var ConsistentOptionalChainingRule = rule.Rule{
	Name:   "unicorn/consistent-optional-chaining",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, _ []any) rule.RuleListeners {
		if ctx.SourceFile != nil {
			text := ctx.SourceFile.Text()
			if !strings.Contains(text, "?.") || (!strings.Contains(text, "&&") && !strings.Contains(text, "||")) {
				return nil
			}
		}

		var computedKeys unicornutil.ComputedKeyEvaluator
		return rule.RuleListeners{
			ast.KindBinaryExpression: func(node *ast.Node) {
				checkLogicalExpression(&ctx, node.AsBinaryExpression(), &computedKeys)
			},
		}
	},
}

func checkLogicalExpression(ctx *rule.RuleContext, binary *ast.BinaryExpression, computedKeys *unicornutil.ComputedKeyEvaluator) {
	if binary == nil || binary.OperatorToken == nil {
		return
	}
	operator := binary.OperatorToken.Kind
	if operator != ast.KindAmpersandAmpersandToken && operator != ast.KindBarBarToken {
		return
	}

	rightMember := unwrapMemberExpression(binary.Right)
	if rightMember == nil {
		return
	}
	rightOptional := rightMember.QuestionDotToken() != nil
	if operator == ast.KindAmpersandAmpersandToken && !rightOptional {
		return
	}

	leftMember := unwrapMemberExpression(binary.Left)
	if leftMember == nil {
		return
	}
	leftOptional := leftMember.QuestionDotToken() != nil
	if operator == ast.KindBarBarToken && leftOptional == rightOptional {
		return
	}
	if !rightOptional && rightMember.Kind == ast.KindPropertyAccessExpression {
		if name := rightMember.Name(); name != nil && ast.IsPrivateIdentifier(name) {
			return
		}
	}

	leftBase := unwrapOuterExpressions(leftMember.Expression())
	rightBase := unwrapOuterExpressions(rightMember.Expression())
	if !isSupportedMemberBase(leftBase) || !isSupportedMemberBase(rightBase) {
		return
	}
	if !unicornutil.IsSameComparisonOperandWithKeyEvaluator(leftBase, rightBase, computedKeys.Eval) {
		return
	}

	reportInconsistentOptionalChaining(ctx, operator, leftMember, rightMember, rightOptional)
}

func unwrapOuterExpressions(node *ast.Node) *ast.Node {
	if node == nil {
		return nil
	}
	return ast.SkipOuterExpressions(node, memberWrapperKinds)
}

func unwrapMemberExpression(node *ast.Node) *ast.Node {
	node = unwrapOuterExpressions(node)
	if node != nil && ast.IsAccessExpression(node) {
		return node
	}
	return nil
}

// isSupportedMemberBase accepts Identifier, this, or a chain of member
// accesses rooted in Identifier, this, or super (such as super.foo). Direct
// bare super and error-recovered missing nodes are excluded.
func isSupportedMemberBase(node *ast.Node) bool {
	if node == nil || ast.NodeIsMissing(node) || node.Kind == ast.KindSuperKeyword {
		return false
	}
	for {
		switch node.Kind {
		case ast.KindIdentifier, ast.KindThisKeyword, ast.KindSuperKeyword:
			return !ast.NodeIsMissing(node)
		case ast.KindPropertyAccessExpression:
			name := node.Name()
			if name == nil || ast.NodeIsMissing(name) {
				return false
			}
			node = unwrapOuterExpressions(node.Expression())
			if node == nil || ast.NodeIsMissing(node) {
				return false
			}
		case ast.KindElementAccessExpression:
			arg := node.AsElementAccessExpression().ArgumentExpression
			if arg == nil || ast.NodeIsMissing(arg) {
				return false
			}
			node = unwrapOuterExpressions(node.Expression())
			if node == nil || ast.NodeIsMissing(node) {
				return false
			}
		default:
			return false
		}
	}
}

func reportInconsistentOptionalChaining(
	ctx *rule.RuleContext,
	operator ast.Kind,
	leftMember *ast.Node,
	rightMember *ast.Node,
	removeOptional bool,
) {
	message := useOptionalMessage
	suggestMessage := suggestUseOptionalMessage
	if removeOptional {
		message = removeOptionalMessage
		suggestMessage = suggestRemoveOptionalMessage
	}

	ctx.ReportNodeWithDeferredSuggestions(rightMember, message, func() []rule.RuleSuggestion {
		if ctx.SourceFile == nil {
			return nil
		}
		if removeOptional && removalBreaksOptionalChainShortCircuit(operator, leftMember, rightMember) {
			return nil
		}
		operatorRange, ok := memberAccessOperatorRange(ctx.SourceFile, rightMember)
		if !ok {
			return nil
		}

		// Removing `?.` from `foo<T>?.[baz]` produces `foo<T>[baz]`, which
		// reparses as `(foo < T) > [baz]` or a syntax error in TypeScript.
		// Parenthesize the instantiation base so the suggestion stays a valid
		// element access: `(foo<T>)[baz]`.
		if removeOptional && rightMember.Kind == ast.KindElementAccessExpression {
			if expr := rightMember.Expression(); expr != nil && expr.Kind == ast.KindExpressionWithTypeArguments {
				exprStart := scanner.SkipTrivia(ctx.SourceFile.Text(), expr.Pos())
				if exprStart < 0 || exprStart >= operatorRange.Pos() {
					return nil
				}
				return []rule.RuleSuggestion{{
					Message: suggestMessage,
					FixesArr: []rule.RuleFix{
						rule.RuleFixReplaceRange(core.NewTextRange(exprStart, exprStart), "("),
						rule.RuleFixReplaceRange(operatorRange, ")["),
					},
				}}
			}
		}

		return []rule.RuleSuggestion{{
			Message: suggestMessage,
			FixesArr: []rule.RuleFix{
				rule.RuleFixReplaceRange(operatorRange, memberAccessOperatorReplacement(rightMember, removeOptional)),
			},
		}}
	})
}

// removalBreaksOptionalChainShortCircuit reports whether removing `?.` from
// rightMember would turn a short-circuiting `undefined` into a runtime
// TypeError. Under `||`, if leftMember itself short-circuits via an optional
// chain, a nullish prefix falls through to rightMember; removing `?.` is then
// unsafe when rightMember's base short-circuits through an isolated optional
// chain (parentheses or instantiation grouping) that would leave the resulting
// lookup outside the optional chain.
func removalBreaksOptionalChainShortCircuit(
	operator ast.Kind,
	leftMember *ast.Node,
	rightMember *ast.Node,
) bool {
	if operator != ast.KindBarBarToken || !ast.IsOptionalChain(leftMember) {
		return false
	}
	rightExpr := rightMember.Expression()
	return !isContinuousOptionalChain(rightExpr) && ast.IsOptionalChain(unwrapOuterExpressions(rightExpr))
}

func isContinuousOptionalChain(node *ast.Node) bool {
	for node != nil && node.Kind == ast.KindNonNullExpression {
		node = node.Expression()
	}
	return node != nil && ast.IsOptionalChain(node)
}

func memberAccessOperatorRange(sourceFile *ast.SourceFile, member *ast.Node) (core.TextRange, bool) {
	text := sourceFile.Text()
	switch member.Kind {
	case ast.KindPropertyAccessExpression:
		access := member.AsPropertyAccessExpression()
		name := access.Name()
		if access.Expression == nil || name == nil || ast.NodeIsMissing(name) {
			return core.TextRange{}, false
		}
		start := access.Expression.End()
		end := scanner.SkipTrivia(text, name.Pos())
		if start < 0 || start >= end || end > len(text) {
			return core.TextRange{}, false
		}
		expectedOp := "."
		if access.QuestionDotToken != nil {
			expectedOp = "?."
		}
		if ecmascript.StringTrim(text[start:end]) != expectedOp {
			return core.TextRange{}, false
		}
		return core.NewTextRange(start, end), true
	case ast.KindElementAccessExpression:
		access := member.AsElementAccessExpression()
		if access.Expression == nil || access.ArgumentExpression == nil || ast.NodeIsMissing(access.ArgumentExpression) {
			return core.TextRange{}, false
		}
		start := access.Expression.End()
		afterPos := start
		if access.QuestionDotToken != nil {
			afterPos = access.QuestionDotToken.End()
		}
		openPos := scanner.SkipTrivia(text, afterPos)
		if start < 0 || openPos < start || openPos >= len(text) || text[openPos] != '[' {
			return core.TextRange{}, false
		}
		if access.QuestionDotToken != nil {
			if ecmascript.StringTrim(text[start:openPos]) != "?." {
				return core.TextRange{}, false
			}
		} else if !ecmascript.IsBlank(text[start:openPos]) {
			return core.TextRange{}, false
		}
		return core.NewTextRange(start, openPos+1), true
	default:
		return core.TextRange{}, false
	}
}

func memberAccessOperatorReplacement(member *ast.Node, removeOptional bool) string {
	if member.Kind == ast.KindElementAccessExpression {
		if removeOptional {
			return "["
		}
		return "?.["
	}
	if removeOptional {
		return "."
	}
	return "?."
}
