// Ported from eslint-plugin-unicorn v81.0.2; see LICENSE.
package require_spread_parentheses

import (
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

var requireSpreadParenthesesMessage = rule.RuleMessage{
	Id:          "require-spread-parentheses",
	Description: "Wrap the spread argument in parentheses.",
}

// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/rules/require-spread-parentheses.js
var RequireSpreadParenthesesRule = rule.Rule{
	Name:   "unicorn/require-spread-parentheses",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, _ []any) rule.RuleListeners {
		if ctx.SourceFile == nil {
			return nil
		}
		checkSpread := func(node *ast.Node) {
			argument := node.Expression()
			if !shouldRequireParentheses(argument, node.Kind) {
				return
			}
			reportSpreadArgument(ctx, node, argument)
		}
		listeners := rule.RuleListeners{
			ast.KindSpreadElement:    checkSpread,
			ast.KindSpreadAssignment: checkSpread,
		}
		if ctx.SourceFile.LanguageVariant == core.LanguageVariantJSX {
			listeners[ast.KindJsxSpreadAttribute] = checkSpread
		}
		return listeners
	},
}

func reportSpreadArgument(ctx rule.RuleContext, node *ast.Node, argument *ast.Node) {
	// In tsgo, destructuring assignment rest targets (`[...a as any] = arr`,
	// `({...a as any} = obj)`) parse as SpreadElement/SpreadAssignment instead
	// of ESTree's RestElement.
	if node.Kind != ast.KindJsxSpreadAttribute && utils.IsInDestructuringAssignment(node) {
		return
	}

	argStart := scanner.GetTokenPosOfNode(argument, ctx.SourceFile, false)
	ctx.ReportRangeWithDeferredFixes(
		core.NewTextRange(argStart, argument.End()),
		requireSpreadParenthesesMessage,
		func() []rule.RuleFix {
			insertStart, ok := leadingFixInsertPos(ctx.SourceFile, argument.Pos(), argStart)
			if !ok {
				return nil
			}
			return []rule.RuleFix{
				rule.RuleFixReplaceRange(core.NewTextRange(insertStart, insertStart), "("),
				rule.RuleFixInsertAfter(argument, ")"),
			}
		},
	)
}

func shouldRequireParentheses(argument *ast.Node, spreadKind ast.Kind) bool {
	if argument == nil {
		return false
	}
	switch argument.Kind {
	case ast.KindBinaryExpression,
		ast.KindConditionalExpression,
		ast.KindAsExpression,
		ast.KindSatisfiesExpression,
		ast.KindTypeAssertionExpression:
		return true
	case ast.KindAwaitExpression, ast.KindYieldExpression:
		return spreadKind != ast.KindJsxSpreadAttribute
	default:
		return false
	}
}

func leadingFixInsertPos(sourceFile *ast.SourceFile, triviaStart, argStart int) (int, bool) {
	if triviaStart >= argStart {
		return argStart, true
	}
	sourceText := sourceFile.Text()
	if strings.IndexByte(sourceText[triviaStart:argStart], '/') < 0 {
		return argStart, true
	}

	insertStart := argStart
	hasLeadingComment := false
	for comment := range utils.GetCommentsInRange(sourceFile, core.NewTextRange(triviaStart, argStart)) {
		// Adding the opening parenthesis can change the line where TypeScript reports an error.
		value := utils.CommentValue(sourceText, &comment)
		if strings.Contains(value, "@ts-expect-error") || strings.Contains(value, "@ts-ignore") {
			return 0, false
		}
		if !hasLeadingComment {
			insertStart = comment.Pos()
			hasLeadingComment = true
		}
	}
	return insertStart, true
}
