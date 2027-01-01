package estree

import (
	"context"
	"errors"
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
)

type projectedToken struct {
	typeCode   uint8
	start, end uint32
}
type projectedComment struct{ kind, start, end uint32 }

// Frame source offsets use uint32. Keep this temporary index compact and
// pointer-free, within the encoding's range checked before visiting syntax.
type tokenCover struct {
	typeCode   uint8
	kind       ast.Kind
	start, end uint32
}

func (p *estreeProjector) recordTokenCover(node *ast.Node, jsxName bool) {
	if !p.needTokens {
		return
	}
	// Projection already knows the name context. Walking every property's
	// ancestors to rediscover JSX would make long member chains quadratic.
	if cover, start, ok := p.coverForNode(node, jsxName); ok {
		cover.start = uint32(start)
		p.tokenCovers = append(p.tokenCovers, cover)
	}
}

// recordOmittedTokenCovers records token covers for a syntax subtree that the
// projection deliberately leaves out of the ESTree. Upstream derives tokens
// from the TypeScript syntax rather than from ESTree nodes, so an omitted
// subtree must still classify its tokens; without covers, a template literal
// type would be scanned again as a closing brace followed by unrelated tokens.
// No ESTree records are created. JSX tag and attribute names keep their
// JSX-name context.
func (p *estreeProjector) recordOmittedTokenCovers(node *ast.Node) {
	if !p.needTokens || node == nil {
		return
	}
	var walk func(child *ast.Node, jsxName bool)
	walk = func(child *ast.Node, jsxName bool) {
		if child == nil || isJSDocCommentSyntax(child) {
			return
		}
		p.maybeCheck()
		p.recordTokenCover(child, jsxName)
		child.ForEachChild(func(grandchild *ast.Node) bool {
			walk(grandchild, isOmittedJsxNameChild(child, grandchild, jsxName))
			return false
		})
	}
	walk(node, false)
}

func isOmittedJsxNameChild(parent, child *ast.Node, parentJsxName bool) bool {
	switch parent.Kind {
	case ast.KindJsxOpeningElement:
		return child == parent.AsJsxOpeningElement().TagName
	case ast.KindJsxSelfClosingElement:
		return child == parent.AsJsxSelfClosingElement().TagName
	case ast.KindJsxClosingElement:
		return child == parent.AsJsxClosingElement().TagName
	case ast.KindJsxAttribute:
		return child == parent.Name()
	case ast.KindJsxNamespacedName:
		return true
	case ast.KindPropertyAccessExpression:
		return parentJsxName
	default:
		return false
	}
}

func scanTokensAndCommentsInto(
	ctx context.Context,
	scan *scanner.Scanner,
	file *ast.SourceFile,
	isTypeScript bool,
	offsets utf16Offsets,
	covers []tokenCover,
	tokens []projectedToken,
	comments []projectedComment,
	budget int,
) ([]projectedToken, []projectedComment) {
	// Projection order can differ from source order. Stable sorting preserves
	// the last recorded cover at a repeated position, like index assignment.
	if len(covers) > 1 {
		slices.SortStableFunc(covers, func(a, b tokenCover) int {
			return int(a.start) - int(b.start)
		})
	}
	coverIndex := 0
	isJSX := file.LanguageVariant == core.LanguageVariantJSX
	scan.SetText(file.Text())
	scan.SetLanguageVariant(file.LanguageVariant)
	scan.SetSkipTrivia(false)
	if comments == nil {
		comments = make([]projectedComment, 0, 8)
	}
	if shebang := scanner.GetShebang(file.Text()); shebang != "" {
		if uint64(len(tokens))*9+uint64(len(comments)+1)*12 > uint64(budget) {
			failProjection(errors.New("ESTree token columns do not fit frame encoding"))
		}
		comments = append(comments, projectedComment{kind: 2, start: 0, end: offsets.At(len(shebang))})
	}
	scanned := 0
	for kind := scan.Scan(); kind != ast.KindEndOfFile; kind = scan.Scan() {
		if scanned&1023 == 0 && ctx != nil {
			if err := ctx.Err(); err != nil {
				failProjection(err)
			}
		}
		scanned++
		// Whitespace and newlines never emit tokens or comments unless covered
		// by a JSXText span (which starts at node.Pos() including leading
		// whitespace/newlines). Skip them before cover lookup and UTF-16 mapping.
		if kind == ast.KindWhitespaceTrivia || kind == ast.KindNewLineTrivia {
			if !isJSX || coverIndex >= len(covers) || uint32(scan.TokenStart()) < covers[coverIndex].start {
				continue
			}
		}
		if uint64(len(tokens))*9+uint64(len(comments))*12+18 > uint64(budget) {
			failProjection(errors.New("ESTree token columns do not fit frame encoding"))
		}
		start := scan.TokenStart()
		end := scan.TokenEnd()
		for coverIndex < len(covers) && covers[coverIndex].start <= uint32(start) {
			coverIndex++
		}
		var cover tokenCover
		covered := coverIndex > 0 && covers[coverIndex-1].start == uint32(start)
		if covered {
			cover = covers[coverIndex-1]
		}
		coverEnd := int(cover.end)
		// The syntax tree resolves contexts a plain scanner cannot: compound
		// '>' operators versus generic closers, and JSX strings without JS escapes.
		if covered && (isReplacementKind(cover.kind) || cover.typeCode == tokenPunctuator ||
			cover.typeCode == tokenJSXTextRaw ||
			(cover.kind == ast.KindIdentifier && coverEnd > end)) {
			kind = cover.kind
			end = coverEnd
			scan.ResetTokenState(end)
		}
		if kind == ast.KindSingleLineCommentTrivia || kind == ast.KindMultiLineCommentTrivia {
			commentKind := uint32(0)
			if kind == ast.KindMultiLineCommentTrivia {
				commentKind = 1
			}
			comments = append(comments, projectedComment{kind: commentKind, start: offsets.At(start), end: offsets.At(end)})
			continue
		}
		if kind >= ast.KindFirstTriviaToken && kind <= ast.KindLastTriviaToken {
			continue
		}
		utf16Start := offsets.At(start)
		utf16End := offsets.At(end)
		if kind == ast.KindLessThanSlashToken && end == start+2 {
			tokens = append(tokens,
				projectedToken{typeCode: tokenPunctuator, start: utf16Start, end: offsets.At(start + 1)},
				projectedToken{typeCode: tokenPunctuator, start: offsets.At(start + 1), end: utf16End},
			)
			continue
		}
		typeCode := classifyTokenKind(kind, isTypeScript)
		if covered && end <= coverEnd {
			jsKeywordException := !isTypeScript && cover.typeCode == tokenIdentifier &&
				(kind == ast.KindStaticKeyword || kind == ast.KindLetKeyword || kind == ast.KindYieldKeyword)
			if !jsKeywordException {
				typeCode = cover.typeCode
			}
		}
		tokens = append(tokens, projectedToken{typeCode: typeCode, start: utf16Start, end: utf16End})
	}
	return tokens, comments
}

func (p *estreeProjector) coverForNode(node *ast.Node, jsxName bool) (tokenCover, int, bool) {
	start := node.Pos()
	cover := tokenCover{kind: node.Kind, end: uint32(node.End())}
	switch node.Kind {
	case ast.KindThisKeyword:
		if !p.isJS || !jsxName {
			return tokenCover{}, 0, false
		}
		start = p.tokenStart(node)
		cover.typeCode = tokenJSXIdentifier
	case ast.KindGreaterThanEqualsToken, ast.KindGreaterThanGreaterThanToken,
		ast.KindGreaterThanGreaterThanGreaterThanToken, ast.KindGreaterThanGreaterThanEqualsToken,
		ast.KindGreaterThanGreaterThanGreaterThanEqualsToken:
		start = p.tokenStart(node)
		cover.typeCode = tokenPunctuator
	case ast.KindJSDocAllType:
		// tsgo splits `*=` in a type position into `*` followed by `=`.
		// GetTokenPosOfNode stops at comments for JSDoc nodes, so skip trivia
		// directly to reach the operator token.
		start = scanner.SkipTrivia(p.text, node.Pos())
		if start < 0 || start >= node.End() || p.text[start] != '*' {
			return tokenCover{}, 0, false
		}
		cover.kind = ast.KindAsteriskToken
		cover.end = uint32(start + 1)
		cover.typeCode = tokenPunctuator
	case ast.KindJSDocNullableType:
		// tsgo splits prefix `??` in a type position into two `?` tokens.
		if operand := node.Type(); operand != nil && operand.Pos() == node.Pos() {
			return tokenCover{}, 0, false
		}
		start = scanner.SkipTrivia(p.text, node.Pos())
		if start < 0 || start >= node.End() || p.text[start] != '?' {
			return tokenCover{}, 0, false
		}
		cover.kind = ast.KindQuestionToken
		cover.end = uint32(start + 1)
		cover.typeCode = tokenPunctuator
	case ast.KindIdentifier:
		if !jsxName {
			// Ordinary non-JSX identifiers are already classified identically by
			// the plain scanner; only keep covers for lowercase keywords that the
			// scanner would otherwise classify as non-identifier tokens (e.g.
			// property names like `obj.default` or `obj.true`).
			text := node.Text()
			if len(text) < 2 || text[0] < 'a' || text[0] > 'z' {
				return tokenCover{}, 0, false
			}
			tok := scanner.StringToToken(text)
			if tok == ast.KindUnknown || classifyTokenKind(tok, !p.isJS) == identTokenCode(!p.isJS) {
				return tokenCover{}, 0, false
			}
		}
		start = p.tokenStart(node)
		cover.typeCode = identTokenCode(!p.isJS)
		if jsxName {
			cover.typeCode = tokenJSXIdentifier
			if !p.isJS && node.Parent != nil && node.Parent.Kind == ast.KindJsxNamespacedName {
				cover.typeCode = tokenIdentifierRaw
			}
		}
	case ast.KindStringLiteral:
		if node.Parent == nil || node.Parent.Kind != ast.KindJsxAttribute {
			return tokenCover{}, 0, false
		}
		start = p.tokenStart(node)
		cover.typeCode = tokenJSXTextRaw
	case ast.KindRegularExpressionLiteral:
		start = p.tokenStart(node)
		cover.typeCode = tokenRegexp
	case ast.KindNoSubstitutionTemplateLiteral, ast.KindTemplateHead:
		start = p.tokenStart(node)
		cover.typeCode = tokenTemplate
	case ast.KindTemplateMiddle, ast.KindTemplateTail:
		start = p.tokenStart(node)
		cover.typeCode = tokenTemplate
	case ast.KindJsxText, ast.KindJsxTextAllWhiteSpaces:
		cover.typeCode = tokenJSXText
		if !p.isJS {
			cover.typeCode = tokenJSXTextRaw
		}
	default:
		return tokenCover{}, 0, false
	}
	return cover, start, true
}

func isReplacementKind(kind ast.Kind) bool {
	return kind == ast.KindRegularExpressionLiteral ||
		kind == ast.KindNoSubstitutionTemplateLiteral ||
		kind == ast.KindTemplateHead ||
		kind == ast.KindTemplateMiddle ||
		kind == ast.KindTemplateTail ||
		kind == ast.KindJsxText ||
		kind == ast.KindJsxTextAllWhiteSpaces
}

const (
	tokenIdentifier uint8 = iota
	tokenKeyword
	tokenPunctuator
	tokenString
	tokenNumeric
	tokenRegexp
	tokenTemplate
	tokenBoolean
	tokenNull
	tokenPrivateIdentifier
	tokenJSXIdentifier
	tokenJSXText
	tokenJSXTextRaw
	tokenIdentifierRaw
	tokenPrivateIdentifierRaw
)

func identTokenCode(isTypeScript bool) uint8 {
	if isTypeScript {
		return tokenIdentifierRaw
	}
	return tokenIdentifier
}

func privateIdentTokenCode(isTypeScript bool) uint8 {
	if isTypeScript {
		return tokenPrivateIdentifierRaw
	}
	return tokenPrivateIdentifier
}

var tokenKindTable [2][ast.KindCount]uint8

func init() {
	for kind := range ast.KindCount {
		tokenKindTable[0][kind] = computeTokenKind(kind, false)
		tokenKindTable[1][kind] = computeTokenKind(kind, true)
	}
}

func classifyTokenKind(kind ast.Kind, isTypeScript bool) uint8 {
	if uint(kind) < uint(ast.KindCount) {
		if isTypeScript {
			return tokenKindTable[1][kind]
		}
		return tokenKindTable[0][kind]
	}
	return computeTokenKind(kind, isTypeScript)
}

func computeTokenKind(kind ast.Kind, isTypeScript bool) uint8 {
	switch kind {
	case ast.KindIdentifier, ast.KindAwaitKeyword:
		return identTokenCode(isTypeScript)
	case ast.KindPrivateIdentifier:
		return privateIdentTokenCode(isTypeScript)
	case ast.KindStringLiteral:
		return tokenString
	case ast.KindNumericLiteral, ast.KindBigIntLiteral:
		return tokenNumeric
	case ast.KindRegularExpressionLiteral:
		return tokenRegexp
	case ast.KindNoSubstitutionTemplateLiteral, ast.KindTemplateHead, ast.KindTemplateMiddle, ast.KindTemplateTail:
		return tokenTemplate
	case ast.KindTrueKeyword, ast.KindFalseKeyword:
		return tokenBoolean
	case ast.KindNullKeyword:
		return tokenNull
	case ast.KindJsxText, ast.KindJsxTextAllWhiteSpaces:
		if isTypeScript {
			return tokenJSXTextRaw
		}
		return tokenJSXText
	case ast.KindEnumKeyword:
		if isTypeScript {
			return tokenKeyword
		}
		return tokenIdentifier
	}
	if isContextualKeyword(kind) {
		return identTokenCode(isTypeScript)
	}
	if isFutureReservedKeyword(kind) {
		if isTypeScript {
			return tokenKeyword
		}
		return tokenIdentifier
	}
	if kind >= ast.KindFirstKeyword && kind <= ast.KindLastKeyword {
		return tokenKeyword
	}
	return tokenPunctuator
}

func isContextualKeyword(kind ast.Kind) bool {
	values := [...]ast.Kind{
		ast.KindAbstractKeyword, ast.KindAccessorKeyword, ast.KindAsKeyword,
		ast.KindAssertsKeyword, ast.KindAssertKeyword, ast.KindAnyKeyword,
		ast.KindAsyncKeyword, ast.KindAwaitKeyword, ast.KindBooleanKeyword,
		ast.KindConstructorKeyword, ast.KindDeclareKeyword, ast.KindGetKeyword,
		ast.KindInferKeyword, ast.KindIntrinsicKeyword,
		ast.KindIsKeyword, ast.KindKeyOfKeyword, ast.KindModuleKeyword,
		ast.KindNamespaceKeyword, ast.KindNeverKeyword, ast.KindOutKeyword,
		ast.KindReadonlyKeyword, ast.KindRequireKeyword, ast.KindNumberKeyword,
		ast.KindObjectKeyword, ast.KindSatisfiesKeyword, ast.KindSetKeyword,
		ast.KindStringKeyword, ast.KindSymbolKeyword, ast.KindTypeKeyword,
		ast.KindUndefinedKeyword, ast.KindUniqueKeyword, ast.KindUnknownKeyword,
		ast.KindUsingKeyword, ast.KindFromKeyword, ast.KindGlobalKeyword,
		ast.KindBigIntKeyword, ast.KindOverrideKeyword, ast.KindOfKeyword,
		ast.KindDeferKeyword, ast.KindSourceKeyword,
	}
	for _, value := range values {
		if kind == value {
			return true
		}
	}
	return false
}

func isFutureReservedKeyword(kind ast.Kind) bool {
	return kind == ast.KindImplementsKeyword || kind == ast.KindInterfaceKeyword ||
		kind == ast.KindPackageKeyword || kind == ast.KindPrivateKeyword ||
		kind == ast.KindProtectedKeyword || kind == ast.KindPublicKeyword
}
