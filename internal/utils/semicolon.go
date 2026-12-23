package utils

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
)

type semicolonHazardKind uint8

const (
	semicolonHazardNone semicolonHazardKind = iota
	// semicolonHazardCallOrMember covers `(`, `[`, and `` ` ``, which can
	// continue primary/member/call expressions across a line break but cannot
	// attach to postfix `++`/`--` or a block-bodied arrow function.
	semicolonHazardCallOrMember
	// semicolonHazardBinaryOrPunctuator covers `+`, `-`, `/`, `*`, `,`, `.`,
	// and `<`, which can also continue postfix `++`/`--` or TypeScript type
	// assertion object literals (`as { ... }`, `satisfies { ... }`) across a
	// line break. `++`, `--`, `//`, and `/*` are excluded.
	semicolonHazardBinaryOrPunctuator
)

func classifySemicolonHazard(text string) (semicolonHazardKind, byte) {
	start := scanner.SkipTrivia(text, 0)
	if start >= len(text) {
		return semicolonHazardNone, 0
	}
	ch := text[start]
	switch ch {
	case '(', '[', '`':
		return semicolonHazardCallOrMember, ch
	case '+', '-':
		if start+1 < len(text) && text[start+1] == ch {
			return semicolonHazardNone, ch
		}
		return semicolonHazardBinaryOrPunctuator, ch
	case '/', '*', ',', '.', '<':
		return semicolonHazardBinaryOrPunctuator, ch
	default:
		return semicolonHazardNone, ch
	}
}

// StartsWithSemicolonHazard reports whether text's first non-trivia token can
// continue a preceding statement across a line terminator through ASI.
func StartsWithSemicolonHazard(text string) bool {
	hazard, _ := classifySemicolonHazard(text)
	return hazard != semicolonHazardNone
}

func enclosingExpressionStatementAtStart(sourceFile *ast.SourceFile, node *ast.Node) (*ast.Node, int, bool) {
	if sourceFile == nil || node == nil {
		return nil, 0, false
	}
	nodeStart := TrimNodeTextRange(sourceFile, node).Pos()
	for current := node.Parent; current != nil; current = current.Parent {
		if current.Kind == ast.KindParenthesizedExpression {
			return nil, 0, false
		}
		if current.Kind == ast.KindExpressionStatement {
			if nodeStart == TrimNodeTextRange(sourceFile, current).Pos() {
				return current, nodeStart, true
			}
			return nil, 0, false
		}
		if TrimNodeTextRange(sourceFile, current).Pos() != nodeStart {
			return nil, 0, false
		}
	}
	return nil, 0, false
}

// IsStartOfExpressionStatement reports whether node starts an ancestor
// ExpressionStatement without crossing a ParenthesizedExpression.
func IsStartOfExpressionStatement(sourceFile *ast.SourceFile, node *ast.Node) bool {
	_, _, ok := enclosingExpressionStatementAtStart(sourceFile, node)
	return ok
}

func isEmbeddedStatement(statement *ast.Node) bool {
	if statement == nil || statement.Parent == nil {
		return false
	}
	parent := statement.Parent
	switch parent.Kind {
	case ast.KindIfStatement:
		ifStatement := parent.AsIfStatement()
		return ifStatement.ThenStatement == statement ||
			ifStatement.ElseStatement == statement
	case ast.KindForStatement:
		return parent.AsForStatement().Statement == statement
	case ast.KindForInStatement, ast.KindForOfStatement:
		return parent.AsForInOrOfStatement().Statement == statement
	case ast.KindWhileStatement:
		return parent.AsWhileStatement().Statement == statement
	case ast.KindDoStatement:
		return parent.AsDoStatement().Statement == statement
	case ast.KindWithStatement:
		return parent.AsWithStatement().Statement == statement
	default:
		return false
	}
}

// NeedsSemicolonBefore reports whether replacing node with replacement could
// continue the preceding statement through automatic semicolon insertion.
// Expressions inside parentheses or unbraced control-flow bodies are excluded.
func NeedsSemicolonBefore(
	sourceFile *ast.SourceFile,
	node *ast.Node,
	replacement string,
) bool {
	if sourceFile == nil || node == nil || !StartsWithSemicolonHazard(replacement) {
		return false
	}

	stmt, nodeStart, ok := enclosingExpressionStatementAtStart(sourceFile, node)
	if !ok || isEmbeddedStatement(stmt) {
		return false
	}
	previous, ok := TokenBeforePosition(sourceFile, nodeStart)
	if !ok || !ecmascript.ContainsLineTerminator(sourceFile.Text(), previous.End, nodeStart) {
		return false
	}
	return NeedsSemicolonAfter(sourceFile, previous, replacement, false)
}

// NeedsSemicolonAfterReplacement reports whether replacing an unparenthesized
// expression that terminates a semicolon-less ExpressionStatement with a value
// expression (such as a CallExpression) needs a trailing semicolon so the
// following token does not continue the rewritten expression through ASI.
func NeedsSemicolonAfterReplacement(sourceFile *ast.SourceFile, node *ast.Node) bool {
	if sourceFile == nil || node == nil {
		return false
	}
	statement := node.Parent
	if statement == nil || statement.Kind != ast.KindExpressionStatement || statement.End() != node.End() {
		return false
	}
	next, ok := TokenAtOrAfter(sourceFile, node.End())
	if !ok || next.Kind == ast.KindSemicolonToken || next.Kind == ast.KindCloseBraceToken {
		return false
	}
	if next.Kind == ast.KindPlusPlusToken || next.Kind == ast.KindMinusMinusToken {
		return IsSameLine(sourceFile, node.End(), next.Start)
	}
	return StartsWithSemicolonHazard(next.Text)
}

// NeedsSemicolonAfter reports whether a completed statement's last token can
// absorb following source text. sameLine is true when no line terminator will
// separate the statements after editing.
func NeedsSemicolonAfter(sourceFile *ast.SourceFile, previous SourceToken, following string, sameLine bool) bool {
	if sourceFile == nil {
		return false
	}
	switch previous.Kind {
	case ast.KindSemicolonToken, ast.KindOpenBraceToken, ast.KindColonToken, ast.KindEqualsGreaterThanToken:
		return false
	}
	hazard, firstByte := classifySemicolonHazard(following)
	if firstByte == 0 || firstByte == ';' || firstByte == '}' || (!sameLine && hazard == semicolonHazardNone) {
		return false
	}

	if previous.Kind == ast.KindPlusPlusToken || previous.Kind == ast.KindMinusMinusToken {
		return sameLine || hazard == semicolonHazardBinaryOrPunctuator
	}

	prevNode := ast.GetNodeAtPosition(sourceFile, previous.Start, false)
	if prevNode == nil {
		return true
	}

	switch previous.Kind {
	case ast.KindCloseParenToken:
		switch prevNode.Kind {
		case ast.KindForInStatement, ast.KindForOfStatement, ast.KindForStatement,
			ast.KindIfStatement, ast.KindWhileStatement, ast.KindWithStatement:
			return false
		case ast.KindDoStatement:
			return sameLine
		default:
			return true
		}

	case ast.KindCloseBraceToken:
		for n := prevNode; n != nil && n.End() == previous.End; n = n.Parent {
			switch n.Kind {
			case ast.KindObjectLiteralExpression, ast.KindFunctionExpression, ast.KindClassExpression:
				return true
			case ast.KindArrowFunction:
				if sameLine || firstByte == ',' {
					return true
				}
				// A non-empty block arrow (`() => { return 1 }`) can be
				// shortened into a concise arrow (`() => 1`) by another rule
				// (such as `arrow-body-style`) in the same fix pass, turning a
				// following continuation line into part of the returned
				// expression. Empty blocks (`() => {}`) cannot be shortened
				// into an expression body, preserving ESLint's exact ASI
				// behavior for `const f = () => {}\n[]`.
				if body := n.Body(); body != nil && body.Kind == ast.KindBlock {
					block := body.AsBlock()
					return block != nil && block.Statements != nil && len(block.Statements.Nodes) > 0
				}
				return true
			case ast.KindAsExpression, ast.KindSatisfiesExpression:
				return sameLine || hazard == semicolonHazardBinaryOrPunctuator || firstByte == '['
			case ast.KindVariableStatement:
				if sameLine || firstByte == ',' {
					return true
				}
			case ast.KindTypeAliasDeclaration, ast.KindExportDeclaration, ast.KindImportDeclaration,
				ast.KindExportAssignment, ast.KindExpressionStatement,
				ast.KindReturnStatement, ast.KindThrowStatement:
				if sameLine {
					return true
				}
			case ast.KindFunctionDeclaration:
				if sameLine && n.Body() == nil {
					return true
				}
			}
		}
		return false

	case ast.KindGreaterThanToken:
		if sameLine {
			return true
		}
		for n := prevNode; n != nil && n.End() == previous.End; n = n.Parent {
			switch n.Kind {
			case ast.KindExpressionWithTypeArguments,
				ast.KindJsxElement, ast.KindJsxSelfClosingElement,
				ast.KindJsxFragment, ast.KindJsxClosingElement, ast.KindJsxClosingFragment,
				ast.KindAsExpression, ast.KindSatisfiesExpression:
				return true
			case ast.KindVariableStatement:
				if firstByte == ',' {
					return true
				}
			case ast.KindNewExpression:
				// tsgo stores explicit type arguments directly on NewExpression.
				// A generic construction without an argument list can therefore
				// end at the closing `>` and absorb a following line.
				newExpr := n.AsNewExpression()
				if newExpr != nil && newExpr.TypeArguments != nil && len(newExpr.TypeArguments.Nodes) > 0 {
					return true
				}
			}
		}
		return false

	case ast.KindExclamationToken:
		if sameLine {
			return true
		}
		for n := prevNode; n != nil && n.End() == previous.End; n = n.Parent {
			if n.Kind == ast.KindNonNullExpression {
				return true
			}
		}
		return false

	case ast.KindStringLiteral:
		if sameLine {
			return true
		}
		return !isNodeOrParentKind(prevNode, ast.KindExportDeclaration, ast.KindImportDeclaration)

	case ast.KindIdentifier, ast.KindBreakKeyword, ast.KindContinueKeyword, ast.KindDebuggerKeyword,
		ast.KindDoKeyword, ast.KindElseKeyword, ast.KindReturnKeyword, ast.KindYieldKeyword:
		return needsSemicolonAfterIdentifierOrKeyword(previous, prevNode, firstByte, sameLine)

	default:
		return true
	}
}

func isNodeOrParentKind(node *ast.Node, kinds ...ast.Kind) bool {
	for _, kind := range kinds {
		if node.Kind == kind {
			return true
		}
	}
	if parent := node.Parent; parent != nil {
		for _, kind := range kinds {
			if parent.Kind == kind {
				return true
			}
		}
	}
	return false
}

func keywordStatementKind(prevKind ast.Kind) (kind ast.Kind, ok bool) {
	switch prevKind {
	case ast.KindBreakKeyword:
		return ast.KindBreakStatement, true
	case ast.KindContinueKeyword:
		return ast.KindContinueStatement, true
	case ast.KindDebuggerKeyword:
		return ast.KindDebuggerStatement, true
	case ast.KindDoKeyword:
		return ast.KindDoStatement, true
	case ast.KindElseKeyword:
		return ast.KindIfStatement, true
	case ast.KindReturnKeyword:
		return ast.KindReturnStatement, true
	case ast.KindYieldKeyword:
		return ast.KindYieldExpression, true
	}
	return ast.KindUnknown, false
}

func needsSemicolonAfterIdentifierOrKeyword(previous SourceToken, prevNode *ast.Node, firstByte byte, sameLine bool) bool {
	if (previous.Kind == ast.KindDoKeyword && prevNode.Kind == ast.KindDoStatement) ||
		(previous.Kind == ast.KindElseKeyword && prevNode.Kind == ast.KindIfStatement) {
		return false
	}
	if sameLine {
		return true
	}
	for current := prevNode; current != nil && current.End() == previous.End; current = current.Parent {
		if current.Kind == ast.KindVariableDeclaration {
			if vd := current.AsVariableDeclaration(); vd != nil && vd.Initializer == nil {
				return firstByte == ','
			}
			break
		}
		if current.Kind == ast.KindBreakStatement || current.Kind == ast.KindContinueStatement {
			return false
		}
	}
	if expected, ok := keywordStatementKind(previous.Kind); ok {
		if prevNode.Kind == expected {
			return previous.Kind == ast.KindYieldKeyword && firstByte == ','
		}
		return true
	}
	return true
}
