package utils

import (
	"sort"
	"sync"
	"sync/atomic"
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

type tokenSpanCache struct {
	once  sync.Once
	ready atomic.Bool
	spans []tokenSpan
}

var sourceTokenIndexKey = ast.NewSourceFileDataKey[*tokenSpanCache]()

func tokenSpanCacheForFile(sourceFile *ast.SourceFile) *tokenSpanCache {
	return sourceFile.GetOrComputeData(sourceTokenIndexKey, func(*ast.SourceFile) *tokenSpanCache {
		return &tokenSpanCache{}
	})
}

func sourceTokenIndex(sourceFile *ast.SourceFile) []tokenSpan {
	cache := tokenSpanCacheForFile(sourceFile)
	cache.once.Do(func() {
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
		cache.spans = spans
		cache.ready.Store(true)
	})
	return cache.spans
}

func peekSourceTokenIndex(sourceFile *ast.SourceFile) ([]tokenSpan, bool) {
	cache := tokenSpanCacheForFile(sourceFile)
	if !cache.ready.Load() {
		return nil, false
	}
	return cache.spans, true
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

func searchTokenSpanBefore(spans []tokenSpan, minStart int, searchPos int, sourceText string) (SourceToken, bool) {
	index := sort.Search(len(spans), func(index int) bool {
		return int(spans[index].end) > searchPos
	})
	if index == 0 {
		return SourceToken{}, false
	}
	span := spans[index-1]
	if int(span.start) < minStart {
		return SourceToken{}, false
	}
	return span.sourceToken(sourceText), true
}

// TokenBeforePosition returns the last non-trivia parser token whose end is
// not after pos. Reading the parsed tree preserves lexical context across
// templates and recognizes regular-expression literals as single tokens.
func TokenBeforePosition(sourceFile *ast.SourceFile, pos int) (SourceToken, bool) {
	return searchTokenSpanBefore(sourceTokenIndex(sourceFile), 0, pos, sourceFile.Text())
}

// PreviousTokenBefore returns the last token in node whose end is not after pos.
// It reuses the compact file token index in O(log N) when already built, and
// otherwise scans only within node up to pos so a single local lookup does not
// index the whole file.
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
	if node == sourceFile.AsNode() {
		return searchTokenSpanBefore(sourceTokenIndex(sourceFile), nodeStart, searchPos, sourceFile.Text())
	}
	if spans, ok := peekSourceTokenIndex(sourceFile); ok {
		return searchTokenSpanBefore(spans, nodeStart, searchPos, sourceFile.Text())
	}
	var previous tokenSpan
	found := false
	forEachToken(node, func(token *ast.Node) bool {
		if token.Pos() >= searchPos {
			return true
		}
		trimmed := TrimNodeTextRange(sourceFile, token)
		if trimmed.Pos() >= trimmed.End() {
			return false
		}
		if trimmed.Pos() >= searchPos {
			return true
		}
		if trimmed.End() <= searchPos {
			previous = tokenSpan{
				start: int32(trimmed.Pos()),
				end:   int32(trimmed.End()),
				kind:  token.Kind,
			}
			found = true
		}
		return false
	}, sourceFile)
	if !found {
		return SourceToken{}, false
	}
	return previous.sourceToken(sourceFile.Text()), true
}

// NeedsLeadingSpaceBefore reports whether inserting or replacing with
// replacement at pos in sourceFile would merge with the immediately preceding
// non-trivia token (when no whitespace or comment separates that token from pos).
func NeedsLeadingSpaceBefore(sourceFile *ast.SourceFile, pos int, replacement string) bool {
	if sourceFile == nil || pos <= 0 || replacement == "" {
		return false
	}
	src := sourceFile.Text()
	if pos > len(src) {
		return false
	}
	// Fast path: when whitespace or a line terminator immediately precedes pos,
	// no non-trivia token can touch pos, avoiding building the file token index.
	switch src[pos-1] {
	case ' ', '\t', '\n', '\r', '\v', '\f':
		return false
	default:
		if src[pos-1] >= utf8.RuneSelf {
			if prevRune, _ := utf8.DecodeLastRuneInString(src[:pos]); ecmascript.IsWhiteSpaceOrLineTerminator(prevRune) {
				return false
			}
		}
	}
	if firstRune, _ := utf8.DecodeRuneInString(replacement); ecmascript.IsWhiteSpaceOrLineTerminator(firstRune) {
		return false
	}
	before, ok := TokenBeforePosition(sourceFile, pos)
	return ok && before.End == pos && !CanTokenTextsBeAdjacent(before.Text, replacement)
}

// SafeReplacementText adds a single leading or trailing space when replacing
// node with replacement would otherwise merge with an adjacent token.
func SafeReplacementText(sourceFile *ast.SourceFile, node *ast.Node, replacement string) string {
	nodeRange := TrimNodeTextRange(sourceFile, node)
	output := replacement

	if NeedsLeadingSpaceBefore(sourceFile, nodeRange.Pos(), output) {
		output = " " + output
	}

	if output != "" {
		if lastRune, _ := utf8.DecodeLastRuneInString(output); !ecmascript.IsWhiteSpaceOrLineTerminator(lastRune) {
			if after, ok := TokenAtOrAfter(sourceFile, nodeRange.End()); ok &&
				after.Start == nodeRange.End() &&
				!CanTokenTextsBeAdjacent(output, after.Text) {
				output += " "
			}
		}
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

	leftIsIdentPart := scanner.IsIdentifierPart(leftRune) || endsWithEscapedIdentifierPart(left)
	rightIsIdentPart := scanner.IsIdentifierPart(rightRune) || startsWithEscapedIdentifier(right)

	if leftIsIdentPart && rightIsIdentPart {
		return false
	}
	// Keep a regexp delimiter distinct from a word-like token, and keep a
	// trailing decimal point (`1.`) from swallowing a following identifier,
	// keyword, or digit (while still allowing `.`, `?.`, and `...` before
	// identifiers).
	if (leftIsIdentPart && rightRune == '/' && startsWithRegularExpressionLiteral(right)) ||
		(leftRune == '/' && rightIsIdentPart && endsWithRegularExpressionLiteral(left)) ||
		(endsWithTrailingDecimalPoint(left) && rightIsIdentPart) {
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

func endsWithTrailingDecimalPoint(text string) bool {
	if len(text) < 2 || text[len(text)-1] != '.' {
		return false
	}
	i := len(text) - 2
	if text[i] < '0' || text[i] > '9' {
		return false
	}
	for i > 0 {
		if text[i-1] >= '0' && text[i-1] <= '9' {
			i--
			continue
		}
		if text[i-1] == '_' && i >= 2 && text[i-2] >= '0' && text[i-2] <= '9' {
			i -= 2
			continue
		}
		break
	}
	if i == 0 {
		return true
	}
	prev, _ := utf8.DecodeLastRuneInString(text[:i])
	return !scanner.IsIdentifierPart(prev) && prev != '.'
}

func endsWithEscapedIdentifierPart(text string) bool {
	if len(text) < 5 || text[len(text)-1] != '}' {
		return false
	}
	i := len(text) - 2
	for i >= 0 && IsHexDigit(text[i]) {
		i--
	}
	if i == len(text)-2 || i < 2 || text[i] != '{' || text[i-1] != 'u' || text[i-2] != '\\' {
		return false
	}
	var cp uint32
	for _, b := range []byte(text[i+1 : len(text)-1]) {
		cp = (cp << 4) | parseHexByte(b)
		if cp > 0x10FFFF {
			return false
		}
	}
	return scanner.IsIdentifierPart(rune(cp))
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
	kind := s.Scan()
	return (kind == ast.KindIdentifier || ast.IsKeywordKind(kind)) && s.TokenStart() == 0
}

// IsSameLine reports whether two positions are on the same ECMAScript line.
func IsSameLine(sourceFile *ast.SourceFile, a int, b int) bool {
	lineMap := sourceFile.ECMALineMap()
	return scanner.ComputeLineOfPosition(lineMap, a) == scanner.ComputeLineOfPosition(lineMap, b)
}
