package unicornutil

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

func isProblematicKeywordToken(token utils.SourceToken) bool {
	if token.Text == "of" || token.Text == "await" || token.Text == "as" || token.Text == "satisfies" {
		return true
	}
	// @typescript-eslint/parser exposes only ECMAScript keywords through
	// ESLint's `Keyword` token type. The contextual identifiers above also
	// need spacing when a replacement changes its boundary tokens.
	if token.Kind < ast.KindFirstKeyword ||
		token.Kind > ast.KindLastFutureReservedWord ||
		token.Text == "" {
		return false
	}
	for _, character := range token.Text {
		if character < 'a' || character > 'z' {
			return false
		}
	}
	return true
}

// SpaceAroundKeywordFixes mirrors Unicorn's fixSpaceAroundKeyword helper. It
// adds spaces only when the complete parenthesized range directly touches a
// lowercase keyword or a contextual operator identifier.
func SpaceAroundKeywordFixes(sourceFile *ast.SourceFile, node *ast.Node) []rule.RuleFix {
	if sourceFile == nil || node == nil {
		return nil
	}

	// JSDoc casts insert wrappers that ESTree does not expose. Cross those
	// wrappers as well as parentheses to find the complete source range.
	outer := node
	for outer.Parent != nil &&
		(ast.IsParenthesizedExpression(outer.Parent) || utils.IsJSDocTypeCastWrapper(outer.Parent)) &&
		outer.Parent.Expression() == outer {
		outer = outer.Parent
	}
	textRange := utils.TrimNodeTextRange(sourceFile, outer)
	sourceText := sourceFile.Text()
	var fixes []rule.RuleFix

	// Problematic keyword tokens are lowercase ASCII words; skip token scanning
	// unless the adjacent byte can end/start one.
	if textRange.Pos() > 0 && textRange.Pos() <= len(sourceText) && isASCIILower(sourceText[textRange.Pos()-1]) {
		if before, ok := utils.TokenBeforePosition(sourceFile, textRange.Pos()); ok &&
			before.End == textRange.Pos() && isProblematicKeywordToken(before) {
			fixes = append(fixes, rule.RuleFixReplaceRange(
				core.NewTextRange(textRange.Pos(), textRange.Pos()),
				" ",
			))
		}
	}

	if textRange.End() >= 0 && textRange.End() < len(sourceText) && isASCIILower(sourceText[textRange.End()]) {
		if after, ok := utils.TokenAtOrAfter(sourceFile, textRange.End()); ok &&
			after.Start == textRange.End() && isProblematicKeywordToken(after) {
			fixes = append(fixes, rule.RuleFixReplaceRange(
				core.NewTextRange(textRange.End(), textRange.End()),
				" ",
			))
		}
	}
	return fixes
}

func isASCIILower(b byte) bool {
	return b >= 'a' && b <= 'z'
}

// ReturnOrThrowParenthesesFixes protects an unparenthesized return or throw
// expression when removing its leading operator exposes a line terminator.
func ReturnOrThrowParenthesesFixes(sourceFile *ast.SourceFile, node *ast.Node, operandStart int) []rule.RuleFix {
	parent := node.Parent
	if parent == nil || (parent.Kind != ast.KindReturnStatement && parent.Kind != ast.KindThrowStatement) {
		return nil
	}
	keyword, _ := utils.TokenAtOrAfter(sourceFile, utils.TrimNodeTextRange(sourceFile, parent).Pos())
	if utils.IsSameLine(sourceFile, keyword.Start, operandStart) {
		return nil
	}
	last, _ := utils.TokenBeforePosition(sourceFile, parent.End())
	end := parent.End()
	if last.Kind == ast.KindSemicolonToken {
		end = last.Start
	}
	return []rule.RuleFix{
		rule.RuleFixReplaceRange(core.NewTextRange(keyword.End, keyword.End), " ("),
		rule.RuleFixReplaceRange(core.NewTextRange(end, end), ")"),
	}
}
