// Package empty_brace_spaces ports eslint-plugin-unicorn's
// `empty-brace-spaces` rule.
package empty_brace_spaces

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
)

var messageEmptyBraceSpaces = rule.RuleMessage{
	Id:          "empty-brace-spaces",
	Description: "Do not add spaces between braces.",
}

// isStaticBlockBody reports whether a Block is the body tsgo nests inside a
// `static {}` block. ESTree has no such node — upstream sees a single
// StaticBlock — so the outer KindClassStaticBlockDeclaration listener already
// covers this brace pair and observing the nested Block too would report the
// identical span twice.
func isStaticBlockBody(node *ast.Node) bool {
	return node.Parent != nil && node.Parent.Kind == ast.KindClassStaticBlockDeclaration
}

// hasChildren reports whether the node already holds content, in which case
// the braces are not an empty pair. `SemicolonClassElement` entries are stray
// `;` between class members and have no ESTree counterpart, so they keep a
// class body "empty" the way upstream's `node.body` does.
func hasChildren(node *ast.Node) bool {
	switch node.Kind {
	case ast.KindObjectLiteralExpression:
		return len(node.AsObjectLiteralExpression().Properties.Nodes) > 0
	case ast.KindBlock, ast.KindClassStaticBlockDeclaration:
		// tsgo keeps the Block of a `static {}` block on the declaration's
		// own `Body` field, while `Block.Body()` is the node itself.
		body := node
		if node.Kind == ast.KindClassStaticBlockDeclaration {
			body = node.AsClassStaticBlockDeclaration().Body
		}
		if body == nil {
			return false
		}
		return len(body.AsBlock().Statements.Nodes) > 0
	default:
		members := node.Members()
		for _, member := range members {
			if member != nil && !ast.IsSemicolonClassElement(member) {
				return true
			}
		}
		return false
	}
}

// innerBraceRange returns the span strictly between the node's own braces. The
// node's last token is always its closing brace, so the pair is located by
// walking the node's tokens and remembering the `{` that leaves the nesting
// depth at zero. Scanning for the first `{` instead would pick up a brace that
// belongs to the node's header — `class A extends mixin({}) { }` — or to a
// header type, leaving the real pair unreported.
func innerBraceRange(node *ast.Node, sourceFile *ast.SourceFile) (core.TextRange, bool) {
	end := node.End()
	depth := 0
	opening := -1

	utils.ForEachToken(node, func(token *ast.Node) {
		switch token.Kind {
		case ast.KindOpenBraceToken:
			if depth == 0 {
				opening = token.End()
			}
			depth++
		case ast.KindCloseBraceToken:
			depth--
		}
	}, sourceFile)

	text := sourceFile.Text()
	if opening < 0 || depth != 0 || end <= opening || end > len(text) || text[end-1] != '}' {
		return core.TextRange{}, false
	}
	return core.NewTextRange(opening, end-1), true
}

// isWhitespaceOnly reports whether text is made up solely of ECMAScript
// whitespace, mirroring upstream's `/^\s+$/` test. `ecmascript.IsBlank`
// matches JavaScript's `\s` exactly, unlike `strings.TrimSpace`.
func isWhitespaceOnly(text string) bool {
	return text != "" && ecmascript.IsBlank(text)
}

// EmptyBraceSpacesRule disallows whitespace between the braces of an empty
// block, class body, static block, or object literal.
//
// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v73.0.0/rules/empty-brace-spaces.js
var EmptyBraceSpacesRule = rule.Rule{
	Name:   "unicorn/empty-brace-spaces",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		sourceText := ctx.SourceFile.Text()
		check := func(node *ast.Node) {
			if isStaticBlockBody(node) || hasChildren(node) {
				return
			}

			end := node.End()
			if end <= 0 || end > len(sourceText) || sourceText[end-1] != '}' {
				return
			}
			// 2-byte `{}` fast path: no characters exist between `{` and `}`,
			// so skip scanning tokens for the common formatted empty-braces case.
			if end >= 2 && end-2 >= node.Pos() && sourceText[end-2] == '{' {
				return
			}

			inner, ok := innerBraceRange(node, ctx.SourceFile)
			if !ok {
				return
			}
			if !isWhitespaceOnly(sourceText[inner.Pos():inner.End()]) {
				return
			}

			ctx.ReportRangeWithDeferredFixes(inner, messageEmptyBraceSpaces, func() []rule.RuleFix {
				return []rule.RuleFix{rule.RuleFixRemoveRange(inner)}
			})
		}

		return rule.RuleListeners{
			ast.KindBlock:                       check,
			ast.KindClassDeclaration:            check,
			ast.KindClassExpression:             check,
			ast.KindClassStaticBlockDeclaration: check,
			ast.KindObjectLiteralExpression:     check,
		}
	},
}
