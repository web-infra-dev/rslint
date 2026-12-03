package prefer_math_min_max

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/unicornutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

func mathCallFixes(ctx *rule.RuleContext, node *ast.Node, span core.TextRange, left, right *ast.Node, method string) []rule.RuleFix {
	// A local Math binding or a disabled global makes the suggested call unsafe.
	if !ctx.Globals.Access("Math").IsDeclared() || !ctx.Refs.IsGlobalNameReference(node, "Math", ast.SymbolFlagsValue) {
		return nil
	}

	if !isSimpleOperand(left) || !isSimpleOperand(right) {
		return nil
	}

	leftSpan := utils.TrimNodeTextRange(ctx.SourceFile, left)
	rightSpan := utils.TrimNodeTextRange(ctx.SourceFile, right)
	for _, comment := range utils.CommentsInSpan(ctx.Comments.All(), span.Pos(), span.End()) {
		inLeft := leftSpan.Pos() <= comment.Pos() && comment.End() <= leftSpan.End()
		inRight := rightSpan.Pos() <= comment.Pos() && comment.End() <= rightSpan.End()
		if !inLeft && !inRight {
			return nil
		}
	}

	fixes := unicornutil.SpaceAroundKeywordFixes(ctx.SourceFile, node)
	call := "Math." + method + "(" + argumentText(ctx, left, leftSpan) + ", " + argumentText(ctx, right, rightSpan) + ")"
	return append(fixes, rule.RuleFixReplaceRange(span, call))
}

// isSimpleOperand mirrors upstream's simple-expression + side-effect-free
// suggestion boundary, excluding calls, assignments, updates, deletes,
// spreads, templates, JSX, and constructed values.
func isSimpleOperand(node *ast.Node) bool {
	node = ast.SkipOuterExpressions(node, ast.OEKParentheses|ast.OEKAssertions|ast.OEKExpressionsWithTypeArguments)
	if node == nil {
		return false
	}
	if utils.IsESTreeLiteralKind(node.Kind) {
		return true
	}
	switch node.Kind {
	case ast.KindIdentifier, ast.KindPrivateIdentifier, ast.KindThisKeyword, ast.KindSuperKeyword:
		return true
	case ast.KindPropertyAccessExpression:
		return isSimpleOperand(node.AsPropertyAccessExpression().Expression)
	case ast.KindElementAccessExpression:
		access := node.AsElementAccessExpression()
		return isSimpleOperand(access.Expression) && isSimpleOperand(access.ArgumentExpression)
	case ast.KindBinaryExpression:
		binary := node.AsBinaryExpression()
		if ast.IsAssignmentOperator(binary.OperatorToken.Kind) {
			return false
		}
		return isSimpleOperand(binary.Left) && isSimpleOperand(binary.Right)
	case ast.KindConditionalExpression:
		conditional := node.AsConditionalExpression()
		return isSimpleOperand(conditional.Condition) &&
			isSimpleOperand(conditional.WhenTrue) &&
			isSimpleOperand(conditional.WhenFalse)
	case ast.KindPrefixUnaryExpression:
		unary := node.AsPrefixUnaryExpression()
		if unary.Operator == ast.KindPlusPlusToken || unary.Operator == ast.KindMinusMinusToken {
			return false
		}
		return isSimpleOperand(unary.Operand)
	case ast.KindTypeOfExpression, ast.KindVoidExpression:
		return isSimpleOperand(node.Expression())
	}
	return false
}

func argumentText(ctx *rule.RuleContext, operand *ast.Node, span core.TextRange) string {
	source := ctx.SourceFile.Text()
	expression := utils.ESTreeRuntimeExpression(operand)
	if expression != operand {
		inner := utils.TrimNodeTextRange(ctx.SourceFile, expression)
		comments := ctx.Comments.All()
		if utils.HasCommentInSpan(comments, span.Pos(), inner.Pos()) ||
			utils.HasCommentInSpan(comments, inner.End(), span.End()) {
			return source[span.Pos():span.End()]
		}
		span = inner
	}
	text := source[span.Pos():span.End()]
	if ast.IsCommaExpression(expression) {
		return "(" + text + ")"
	}
	return text
}
