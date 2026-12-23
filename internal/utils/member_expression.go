package utils

import (
	"regexp"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
)

var decimalIntegerPattern = regexp.MustCompile(`^(?:0|0[0-7]*[89][0-9]*|[1-9](?:_?[0-9])*)$`)

// IsInUnparenthesizedConstructorCallee reports whether introducing a call at
// node would turn its argument list into the arguments to an enclosing new.
func IsInUnparenthesizedConstructorCallee(node *ast.Node) bool {
	if node == nil {
		return false
	}
	for node.Parent != nil {
		parent := node.Parent
		switch {
		case ast.IsNewExpression(parent):
			return ast.IsNewExpressionTarget(node, false, false)
		case ast.IsTaggedTemplateExpression(parent):
			if !ast.IsTaggedTemplateTag(node, false, false) {
				return false
			}
		case ast.IsAccessExpression(parent), ast.IsOuterExpression(parent, ast.OEKAssertions|ast.OEKExpressionsWithTypeArguments):
			if parent.Expression() != node {
				return false
			}
		default:
			return false
		}
		node = parent
	}
	return false
}

// ShouldAddParenthesesToMemberExpressionObject conservatively reports whether
// turning node into the object of a member expression needs parentheses. This
// is not a general precedence check: decimal integers need parentheses for
// lexical validity (`1.flat()`), and uncommon expression kinds default to
// parentheses.
func ShouldAddParenthesesToMemberExpressionObject(
	sourceFile *ast.SourceFile,
	node *ast.Node,
) bool {
	node = ast.SkipParentheses(node)
	if node == nil {
		return false
	}

	switch node.Kind {
	case ast.KindIdentifier,
		ast.KindPropertyAccessExpression,
		ast.KindElementAccessExpression,
		ast.KindNoSubstitutionTemplateLiteral,
		ast.KindTemplateExpression,
		ast.KindThisKeyword,
		ast.KindArrayLiteralExpression,
		ast.KindFunctionExpression,
		ast.KindStringLiteral,
		ast.KindBigIntLiteral,
		ast.KindRegularExpressionLiteral,
		ast.KindTrueKeyword,
		ast.KindFalseKeyword,
		ast.KindNullKeyword:
		return false
	case ast.KindCallExpression:
		// ESTree represents dynamic import as ImportExpression, which falls
		// through to the conservative parenthesized form upstream. tsgo
		// represents it as a CallExpression whose callee is `import`.
		callee := ast.SkipParentheses(node.AsCallExpression().Expression)
		return callee != nil && callee.Kind == ast.KindImportKeyword
	case ast.KindNewExpression:
		return node.AsNewExpression().Arguments == nil
	case ast.KindNumericLiteral:
		return sourceFile == nil ||
			decimalIntegerPattern.MatchString(TrimmedNodeText(sourceFile, node))
	default:
		return true
	}
}

// ShouldAddParenthesesToMemberExpressionObjectAt also accounts for the source
// position an expression will occupy, including statement, concise arrow-body,
// for-initializer, and default-export starts.
func ShouldAddParenthesesToMemberExpressionObjectAt(source *ast.SourceFile, node, replacement *ast.Node) bool {
	if node == nil {
		return false
	}
	prefix := declarationLikePrefix(source, node)
	if prefix != ast.KindUnknown && source != nil && replacement != nil {
		for current := replacement; current.Parent != nil; current = current.Parent {
			parent := current.Parent
			if ast.IsParenthesizedExpression(parent) {
				break
			}
			if parent.Kind == ast.KindExpressionStatement ||
				(parent.Kind == ast.KindArrowFunction && parent.Body() == current && prefix == ast.KindOpenBraceToken) ||
				(parent.Kind == ast.KindForStatement && parent.Initializer() == current && prefix == ast.KindLetKeyword) ||
				(parent.Kind == ast.KindExportAssignment && !parent.AsExportAssignment().IsExportEquals && parent.Expression() == current &&
					(prefix == ast.KindFunctionKeyword || prefix == ast.KindClassKeyword)) {
				return true
			}
			if TrimNodeTextRange(source, parent).Pos() != TrimNodeTextRange(source, current).Pos() {
				break
			}
		}
	}
	switch node.Kind {
	case ast.KindFunctionExpression, ast.KindObjectLiteralExpression:
		return true
	case ast.KindTaggedTemplateExpression, ast.KindNonNullExpression, ast.KindMetaProperty, ast.KindSuperKeyword:
		return false
	case ast.KindCallExpression:
		return false
	default:
		return ShouldAddParenthesesToMemberExpressionObject(source, node)
	}
}

// StartsWithDeclarationLikeToken reports whether the raw expression text
// needs parentheses to start a standalone expression statement (`{`, `class`,
// `function`, `async function`, or `let [`).
func StartsWithDeclarationLikeToken(source *ast.SourceFile, node *ast.Node) bool {
	return declarationLikePrefix(source, node) != ast.KindUnknown
}

func declarationLikePrefix(source *ast.SourceFile, node *ast.Node) ast.Kind {
	if source == nil || node == nil {
		return ast.KindUnknown
	}
	switch node.Kind {
	case ast.KindIdentifier:
		text := node.Text()
		if text != "let" && text != "async" {
			return ast.KindUnknown
		}
	case ast.KindStringLiteral, ast.KindNumericLiteral, ast.KindBigIntLiteral,
		ast.KindRegularExpressionLiteral, ast.KindNoSubstitutionTemplateLiteral,
		ast.KindTemplateExpression, ast.KindArrayLiteralExpression,
		ast.KindThisKeyword, ast.KindSuperKeyword, ast.KindTrueKeyword,
		ast.KindFalseKeyword, ast.KindNullKeyword:
		return ast.KindUnknown
	}
	first, ok := TokenAtOrAfter(source, TrimNodeTextRange(source, node).Pos())
	if !ok {
		return ast.KindUnknown
	}
	switch first.Kind {
	case ast.KindOpenBraceToken, ast.KindClassKeyword, ast.KindFunctionKeyword:
		return first.Kind
	}
	switch first.Text {
	case "async":
		if next, ok := TokenAtOrAfter(source, first.End); ok &&
			next.End <= node.End() &&
			next.Kind == ast.KindFunctionKeyword &&
			IsSameLine(source, first.End, next.Start) {
			return ast.KindFunctionKeyword
		}
	case "let":
		if next, ok := TokenAtOrAfter(source, first.End); ok &&
			next.End <= node.End() &&
			next.Kind == ast.KindOpenBracketToken {
			return ast.KindLetKeyword
		}
	}
	return ast.KindUnknown
}
