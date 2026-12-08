package utils

import (
	"sort"
	"unicode/utf8"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
)

// SourceToken is a source-backed token with its kind, byte span, and text.
type SourceToken struct {
	Kind       ast.Kind
	Start, End int
	Text       string
}

type tokenSpan struct {
	start int32
	end   int32
	kind  ast.Kind
}

func (s tokenSpan) sourceToken(sourceText string) SourceToken {
	return SourceToken{
		Kind:  s.kind,
		Start: int(s.start),
		End:   int(s.end),
		Text:  sourceText[s.start:s.end],
	}
}

var sourceTokenIndexKey = ast.NewSourceFileDataKey[[]tokenSpan]()

func sourceTokenIndex(sourceFile *ast.SourceFile) []tokenSpan {
	return sourceFile.GetOrComputeData(sourceTokenIndexKey, func(sourceFile *ast.SourceFile) []tokenSpan {
		spans := []tokenSpan{}
		ForEachToken(sourceFile.AsNode(), func(token *ast.Node) {
			trimmed := TrimNodeTextRange(sourceFile, token)
			if trimmed.Pos() >= trimmed.End() {
				return
			}
			spans = append(spans, tokenSpan{
				start: int32(trimmed.Pos()),
				end:   int32(trimmed.End()),
				kind:  token.Kind,
			})
		}, sourceFile)
		return spans
	})
}

// Range returns the token's source span.
func (t SourceToken) Range() core.TextRange {
	return core.NewTextRange(t.Start, t.End)
}

// TokensOfNode returns all parser tokens contained in node, in source order.
func TokensOfNode(sourceFile *ast.SourceFile, node *ast.Node) []SourceToken {
	tokens := []SourceToken{}
	sourceText := sourceFile.Text()
	ForEachToken(node, func(token *ast.Node) {
		trimmed := TrimNodeTextRange(sourceFile, token)
		if trimmed.Pos() >= trimmed.End() {
			return
		}
		tokens = append(tokens, SourceToken{
			Kind:  token.Kind,
			Start: trimmed.Pos(),
			End:   trimmed.End(),
			Text:  sourceText[trimmed.Pos():trimmed.End()],
		})
	}, sourceFile)
	return tokens
}

// TokenAtOrAfter returns the first non-trivia token at or after pos.
func TokenAtOrAfter(sourceFile *ast.SourceFile, pos int) (SourceToken, bool) {
	sourceText := sourceFile.Text()
	if pos < 0 {
		pos = 0
	}
	if pos >= len(sourceText) {
		return SourceToken{}, false
	}

	start := scanner.SkipTrivia(sourceText, pos)
	if start >= len(sourceText) {
		return SourceToken{}, false
	}

	tokenRange := scanner.GetRangeOfTokenAtPosition(sourceFile, start)
	if tokenRange.Pos() >= tokenRange.End() || tokenRange.End() > len(sourceText) {
		return SourceToken{}, false
	}
	return SourceToken{
		Kind:  scanner.ScanTokenAtPosition(sourceFile, start),
		Start: tokenRange.Pos(),
		End:   tokenRange.End(),
		Text:  sourceText[tokenRange.Pos():tokenRange.End()],
	}, true
}

// TokenBeforePosition returns the last non-trivia parser token whose end is
// not after pos. Reading the parsed tree preserves lexical context across
// templates and recognizes regular-expression literals as single tokens.
func TokenBeforePosition(sourceFile *ast.SourceFile, pos int) (SourceToken, bool) {
	spans := sourceTokenIndex(sourceFile)
	index := sort.Search(len(spans), func(index int) bool {
		return int(spans[index].end) > pos
	})
	if index == 0 {
		return SourceToken{}, false
	}
	return spans[index-1].sourceToken(sourceFile.Text()), true
}

// PreviousTokenBefore returns the last token in node whose end is not after pos.
func PreviousTokenBefore(sourceFile *ast.SourceFile, node *ast.Node, pos int) (SourceToken, bool) {
	if node == nil {
		return SourceToken{}, false
	}
	nodeStart := node.Pos()
	nodeEnd := node.End()
	if nodeStart >= nodeEnd {
		return SourceToken{}, false
	}
	searchPos := min(pos, nodeEnd)
	if searchPos <= nodeStart {
		return SourceToken{}, false
	}
	spans := sourceTokenIndex(sourceFile)
	index := sort.Search(len(spans), func(index int) bool {
		return int(spans[index].end) > searchPos
	})
	if index == 0 {
		return SourceToken{}, false
	}
	span := spans[index-1]
	if int(span.start) < nodeStart {
		return SourceToken{}, false
	}
	return span.sourceToken(sourceFile.Text()), true
}

// SafeReplacementText adds a single leading or trailing space when replacing
// node with replacement would otherwise merge with an adjacent token.
func SafeReplacementText(sourceFile *ast.SourceFile, node *ast.Node, replacement string) string {
	nodeRange := TrimNodeTextRange(sourceFile, node)
	output := replacement

	if before, ok := TokenBeforePosition(sourceFile, nodeRange.Pos()); ok &&
		before.End == nodeRange.Pos() &&
		!CanTokenTextsBeAdjacent(before.Text, output) {
		output = " " + output
	}

	if after, ok := TokenAtOrAfter(sourceFile, nodeRange.End()); ok &&
		after.Start == nodeRange.End() &&
		!CanTokenTextsBeAdjacent(output, after.Text) {
		output += " "
	}

	return output
}

// CanTokenTextsBeAdjacent is a small source-text analogue of ESLint's
// astUtils.canTokensBeAdjacent. It returns false for token pairs that would
// merge into a different token if printed without whitespace.
func CanTokenTextsBeAdjacent(left string, right string) bool {
	left = ecmascript.StringTrim(left)
	right = ecmascript.StringTrim(right)
	if left == "" || right == "" {
		return true
	}

	leftRune, _ := utf8.DecodeLastRuneInString(left)
	rightRune, _ := utf8.DecodeRuneInString(right)
	if leftRune == utf8.RuneError || rightRune == utf8.RuneError {
		return true
	}

	if scanner.IsIdentifierPart(leftRune) && scanner.IsIdentifierPart(rightRune) {
		return false
	}
	if scanner.IsIdentifierPart(leftRune) && startsWithEscapedIdentifier(right) {
		return false
	}
	// Keep a regexp delimiter distinct from a word-like token, and keep a
	// trailing decimal point from swallowing the following word operator.
	// These boundaries occur when fixes move regexp and `1.` literals next to
	// statement keywords or operators such as `in`, `as`, and `satisfies`.
	if (scanner.IsIdentifierPart(leftRune) && rightRune == '/' && startsWithRegularExpressionLiteral(right)) ||
		(leftRune == '/' && scanner.IsIdentifierPart(rightRune) && endsWithRegularExpressionLiteral(left)) ||
		(leftRune == '.' && scanner.IsIdentifierPart(rightRune)) {
		return false
	}
	if (leftRune == '+' && rightRune == '+') || (leftRune == '-' && rightRune == '-') {
		return false
	}
	if leftRune == '/' && (rightRune == '/' || rightRune == '*') {
		return false
	}
	return true
}

func startsWithRegularExpressionLiteral(text string) bool {
	tokens := tokensOfText(text)
	return len(tokens) > 0 &&
		tokens[0].Start == 0 &&
		tokens[0].Kind == ast.KindRegularExpressionLiteral &&
		ecmascript.IsValidRegexLiteral(tokens[0].Text)
}

func endsWithRegularExpressionLiteral(text string) bool {
	tokens := tokensOfText(text)
	return len(tokens) > 0 &&
		tokens[len(tokens)-1].End == len(text) &&
		tokens[len(tokens)-1].Kind == ast.KindRegularExpressionLiteral &&
		ecmascript.IsValidRegexLiteral(tokens[len(tokens)-1].Text)
}

func tokensOfText(text string) []SourceToken {
	sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/token-adjacency.ts",
		PathKey:  "/token-adjacency.ts",
	}, text, core.ScriptKindTS)
	return TokensOfNode(sourceFile, sourceFile.AsNode())
}

func startsWithEscapedIdentifier(text string) bool {
	if text == "" || text[0] != '\\' {
		return false
	}
	s := scanner.NewScanner()
	s.SetText(text)
	return s.Scan() == ast.KindIdentifier && s.TokenStart() == 0
}

// IsSameLine reports whether two positions are on the same ECMAScript line.
func IsSameLine(sourceFile *ast.SourceFile, a int, b int) bool {
	lineMap := sourceFile.ECMALineMap()
	return scanner.ComputeLineOfPosition(lineMap, a) == scanner.ComputeLineOfPosition(lineMap, b)
}
