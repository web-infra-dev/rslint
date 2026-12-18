package unicornutil

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
)

// NewExpressionToCallFixes removes new while preserving comments, statement
// boundaries, and the grouping of the surrounding expression.
// suffix is inserted after the unparenthesized callee before the expression is
// called, for example ".from".
func NewExpressionToCallFixes(
	sourceFile *ast.SourceFile,
	node *ast.Node,
	nodeRange core.TextRange,
	newExpression *ast.NewExpression,
	callee *ast.Node,
	suffix string,
) []rule.RuleFix {
	if sourceFile == nil || node == nil || newExpression == nil || callee == nil {
		return nil
	}

	expressionRange := utils.TrimNodeTextRange(sourceFile, newExpression.Expression)
	if nodeRange.Pos() >= expressionRange.Pos() || callee.End() > expressionRange.End() {
		return nil
	}

	source := sourceFile.Text()
	removeEnd := nodeRange.Pos() + len("new")
	removeEnd = ecmascript.SkipLeadingWhitespace(source, removeEnd, expressionRange.Pos())

	prefix, afterCall := "", ""
	if newExpression.Arguments == nil {
		// The new expression ends after any type arguments.
		afterCall = "()"
	}

	var fixes []rule.RuleFix
	if IsInUnparenthesizedConstructorCallee(node) {
		// Keep the call's arguments from binding to the outer new.
		prefix = "("
		afterCall += ")"
	} else if opening, closing, ok := operandParenthesesRanges(sourceFile, node, nodeRange.Pos(), expressionRange.Pos()); ok {
		fixes = append(fixes, rule.RuleFixReplaceRange(core.NewTextRange(opening, opening), " ("))
		if closing == node.End() {
			afterCall += ")"
		} else {
			fixes = append(fixes, rule.RuleFixReplaceRange(core.NewTextRange(closing, closing), ")"))
		}
	} else if NeedsSemicolonBefore(sourceFile, node, source[expressionRange.Pos():expressionRange.End()]) {
		prefix = ";"
	}
	fixes = append(fixes, rule.RuleFixReplaceRange(core.NewTextRange(nodeRange.Pos(), removeEnd), prefix))

	if callee.End() == node.End() {
		afterCall = suffix + afterCall
	} else if suffix != "" {
		fixes = append(fixes, rule.RuleFixInsertAfter(callee, suffix))
	}
	if afterCall != "" {
		fixes = append(fixes, rule.RuleFixInsertAfter(node, afterCall))
	}
	return fixes
}

func operandParenthesesRanges(sourceFile *ast.SourceFile, node *ast.Node, newPos, expressionPos int) (int, int, bool) {
	if !ecmascript.ContainsLineTerminator(sourceFile.Text(), newPos, expressionPos) {
		return 0, 0, false
	}

	// A constructor can lead a larger operand, such as `return new Buffer().length`.
	// Follow only ancestors with the same first token: parentheses, a unary
	// operator, or another preceding token already protect against ASI.
	for node.Parent != nil && utils.TrimNodeTextRange(sourceFile, node.Parent).Pos() == newPos {
		node = node.Parent
	}
	statement := node.Parent
	if statement == nil {
		return 0, 0, false
	}
	switch statement.Kind {
	case ast.KindReturnStatement, ast.KindThrowStatement, ast.KindYieldExpression:
	default:
		return 0, 0, false
	}

	statementRange := utils.TrimNodeTextRange(sourceFile, statement)
	keywordLength := len("return")
	switch statement.Kind {
	case ast.KindThrowStatement:
		keywordLength = len("throw")
	case ast.KindYieldExpression:
		keywordLength = len("yield")
	}

	opening := statementRange.Pos() + keywordLength
	if statement.Kind == ast.KindYieldExpression {
		yield := statement.AsYieldExpression()
		if yield != nil && yield.AsteriskToken != nil {
			opening = yield.AsteriskToken.End()
		}
	}
	closing := statementRange.End()
	source := sourceFile.Text()
	closing = ecmascript.SkipTrailingWhitespace(source, statementRange.Pos(), closing)
	if statement.Kind != ast.KindYieldExpression && closing > statementRange.Pos() && source[closing-1] == ';' {
		closing--
	}
	return opening, closing, true
}
