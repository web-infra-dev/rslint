package utils

import (
	"errors"
	"iter"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
)

// TrimNodeTextRange returns node's span with leading trivia stripped while
// guaranteeing a valid node.Loc never inverts past node.End().
// Keep in sync with rule.trimNodeTextRange (internal/rule cannot import
// internal/utils).
func TrimNodeTextRange(sourceFile *ast.SourceFile, node *ast.Node) core.TextRange {
	pos, end := node.Pos(), node.End()
	if pos < 0 || pos >= end {
		return core.NewTextRange(pos, end)
	}
	if node.Kind == ast.KindJsxText || node.Kind == ast.KindJsxTextAllWhiteSpaces || ast.IsJSDocNode(node) {
		text := sourceFile.Text()
		limit := min(end, len(text))
		for pos < limit {
			r, size := utf8.DecodeRuneInString(text[pos:limit])
			if !isNodeTrimWhitespace(r) {
				break
			}
			pos += size
		}
		return core.NewTextRange(pos, end)
	}
	trimmedPos := scanner.GetTokenPosOfNode(node, sourceFile, false)
	if trimmedPos > end {
		trimmedPos = end
	}
	return core.NewTextRange(trimmedPos, end)
}

// isNodeTrimWhitespace matches tsgo's stringutil.IsWhiteSpaceLike without
// invoking comment or merge-conflict trivia skipping.
func isNodeTrimWhitespace(r rune) bool {
	switch r {
	case ' ', '\t', '\v', '\f', '\n', '\r',
		0x0085, 0x00A0, 0x1680,
		0x2000, 0x2001, 0x2002, 0x2003, 0x2004, 0x2005,
		0x2006, 0x2007, 0x2008, 0x2009, 0x200A, 0x200B,
		0x2028, 0x2029, 0x202F, 0x205F, 0x3000, 0xFEFF:
		return true
	}
	return false
}

// BracedNodeInnerRange returns the span between a braced node's opening and
// closing braces. Callers should pass Block-like nodes whose trimmed text starts
// with "{" and ends with "}".
func BracedNodeInnerRange(sourceFile *ast.SourceFile, node *ast.Node) core.TextRange {
	nodeRange := TrimNodeTextRange(sourceFile, node)
	if nodeRange.End() <= nodeRange.Pos()+1 {
		return core.NewTextRange(nodeRange.Pos(), nodeRange.Pos())
	}
	return core.NewTextRange(nodeRange.Pos()+1, nodeRange.End()-1)
}

// GetVarKeywordRange returns the range of the kind keyword (`var`/`let`/`const`/
// `using` or `await` for `await using`) inside a VariableStatement or
// VariableDeclarationList. For VariableStatement it skips the modifier list
// (e.g. `export`/`declare`) so the returned range starts at the actual kind
// keyword. Used by rules that synthesize fixes around the kind keyword
// (one-var, no-var, prefer-const, etc.).
func GetVarKeywordRange(node *ast.Node, sourceFile *ast.SourceFile) core.TextRange {
	pos := TrimNodeTextRange(sourceFile, node).Pos()
	if node.Kind == ast.KindVariableStatement {
		if mods := node.Modifiers(); mods != nil && len(mods.Nodes) > 0 {
			pos = mods.End()
		}
	}
	return scanner.GetRangeOfTokenAtPosition(sourceFile, pos)
}

// GetVarDeclListKind returns the kind keyword for a VariableDeclarationList:
// "var", "let", "const", "using", "await using", or "" if the node is not a
// VariableDeclarationList. Uses tsgo's IsVar* helpers (which apply
// GetCombinedNodeFlags and correctly handle the `NodeFlagsConst|NodeFlagsUsing`
// encoding of `await using`). Centralizes what was duplicated across no-var,
// prefer-const, no-loop-func, and one-var.
func GetVarDeclListKind(node *ast.Node) string {
	if node == nil || node.Kind != ast.KindVariableDeclarationList {
		return ""
	}
	switch {
	case ast.IsVarAwaitUsing(node):
		return "await using"
	case ast.IsVarUsing(node):
		return "using"
	case ast.IsVarConst(node):
		return "const"
	case ast.IsVarLet(node):
		return "let"
	default:
		return "var"
	}
}

// TrimmedNodeText returns the source text for node over the same span as TrimNodeTextRange.
func TrimmedNodeText(sourceFile *ast.SourceFile, node *ast.Node) string {
	r := TrimNodeTextRange(sourceFile, node)
	return sourceFile.Text()[r.Pos():r.End()]
}

// IsESTreeLiteralKind reports whether kind maps to ESTree's Literal node.
// Template literals are intentionally excluded: ESTree represents them with
// TemplateLiteral even when they contain no substitutions.
func IsESTreeLiteralKind(kind ast.Kind) bool {
	switch kind {
	case ast.KindStringLiteral,
		ast.KindNumericLiteral,
		ast.KindBigIntLiteral,
		ast.KindRegularExpressionLiteral,
		ast.KindTrueKeyword,
		ast.KindFalseKeyword,
		ast.KindNullKeyword:
		return true
	}
	return false
}

// RangeEnclosingDelimiters widens the inner range [start, end) outward to the
// nearest enclosing `open`/`closeCh` delimiter pair and returns the widened
// offsets. Given the span of a comma-separated list whose own range excludes
// the surrounding brackets, it scans left from `start` to the `open` byte and
// scans right from `end` to `closeCh`, skipping trivia (whitespace and
// comments) and at most one trailing comma before `closeCh`.
//
// The backward search scans raw bytes without full lexical context; callers
// with an *ast.SourceFile should prefer [RangeEnclosingDelimitersInFile] (or
// [SliceEnclosingDelimitersInFile]) so opening-delimiter characters inside
// preceding comments are skipped accurately.
//
// ok is false when either delimiter is missing, so callers that build fixer
// text never emit a silently truncated span.
func RangeEnclosingDelimiters(text string, start, end int, open byte, closeCh byte) (int, int, bool) {
	start, end, ok := clampDelimiterRange(len(text), start, end)
	if !ok {
		return 0, 0, false
	}

	openPos := start
	for openPos > 0 && text[openPos-1] != open {
		openPos--
	}
	if openPos == 0 {
		return 0, 0, false
	}
	openPos--

	closeEnd, ok := findCloseDelimiterAtOrAfter(text, end, closeCh)
	if !ok {
		return 0, 0, false
	}

	if openPos > closeEnd {
		return 0, 0, false
	}
	return openPos, closeEnd, true
}

// RangeEnclosingDelimitersInFile widens the inner range [start, end) outward
// to the nearest enclosing `open`/`closeCh` delimiter tokens in sourceFile,
// returning the widened range including both delimiters. It skips comments
// (including comments containing delimiter characters), whitespace, and at
// most one trailing comma before `closeCh`, reusing sourceFile's cached token
// index when comments or non-ASCII trivia sit before `start`.
//
// ok is false when sourceFile is nil or either delimiter token is missing.
func RangeEnclosingDelimitersInFile(sourceFile *ast.SourceFile, start, end int, open byte, closeCh byte) (core.TextRange, bool) {
	if sourceFile == nil {
		return core.TextRange{}, false
	}
	text := sourceFile.Text()
	start, end, ok := clampDelimiterRange(len(text), start, end)
	if !ok {
		return core.TextRange{}, false
	}

	openPos, ok := findOpenDelimiterInFile(sourceFile, text, start, open)
	if !ok {
		return core.TextRange{}, false
	}

	closeEnd, ok := findCloseDelimiterAtOrAfter(text, end, closeCh)
	if !ok {
		return core.TextRange{}, false
	}

	if openPos > closeEnd {
		return core.TextRange{}, false
	}
	return core.NewTextRange(openPos, closeEnd), true
}

// SliceEnclosingDelimitersInFile returns the source text of the range computed
// by RangeEnclosingDelimitersInFile, including both delimiters. ok is false
// when sourceFile is nil or either delimiter token is missing.
func SliceEnclosingDelimitersInFile(sourceFile *ast.SourceFile, start, end int, open byte, closeCh byte) (string, bool) {
	r, ok := RangeEnclosingDelimitersInFile(sourceFile, start, end, open, closeCh)
	if !ok {
		return "", false
	}
	return sourceFile.Text()[r.Pos():r.End()], true
}

func clampDelimiterRange(textLen, start, end int) (int, int, bool) {
	if start > textLen {
		start = textLen
	}
	if start < 0 {
		start = 0
	}
	if end < 0 {
		end = 0
	}
	if end > textLen {
		end = textLen
	}
	if start > end {
		return 0, 0, false
	}
	return start, end, true
}

func findOpenDelimiterInFile(sourceFile *ast.SourceFile, text string, start int, open byte) (int, bool) {
	if start <= 0 {
		return 0, false
	}

	// Fast path: walk backwards over ASCII whitespace. When no newline is
	// crossed (or the line containing `open` has no line-comment/hashbang
	// introducer before `open`) and `open` is not the tail byte of a multi-byte
	// token (`<<`, `${`), `open` is guaranteed to be the standalone token
	// immediately preceding `start`.
	i := start
	crossedNewline := false
	for i > 0 {
		switch text[i-1] {
		case ' ', '\t', '\v', '\f':
			i--
			continue
		case '\r', '\n':
			crossedNewline = true
			i--
			continue
		}
		break
	}
	if i > 0 && text[i-1] == open &&
		isStandaloneOpenDelimiterCandidate(text, i-1, open) &&
		(!crossedNewline || !linePrefixMayContainComment(text, i-1)) {
		return i - 1, true
	}

	// Slow path: reuse sourceFile's cached parser token index (exact
	// ScriptKind, zero re-parsing) so delimiter characters inside comments,
	// strings, templates, regexes, or JSX text are never matched.
	tok, ok := TokenBeforePosition(sourceFile, start)
	if !ok || tok.End-tok.Start != 1 || text[tok.Start] != open {
		return 0, false
	}
	return tok.Start, true
}

func isStandaloneOpenDelimiterCandidate(text string, pos int, open byte) bool {
	if pos <= 0 {
		return true
	}
	switch open {
	case '<':
		// Reject `<<` (left shift) as a `<` delimiter; fall back to tokens.
		return text[pos-1] != '<'
	case '{':
		// Reject `${` (template head) as a `{` delimiter; fall back to tokens.
		return text[pos-1] != '$'
	default:
		return true
	}
}

func linePrefixMayContainComment(text string, pos int) bool {
	for i := pos - 1; i >= 0; i-- {
		c := text[i]
		if c == '\n' || c == '\r' {
			return false
		}
		// Stop at Unicode line terminators U+2028 / U+2029 (0xE2 0x80 0xA8/0xA9).
		if i >= 2 && text[i-2] == 0xE2 && text[i-1] == 0x80 && (c == 0xA8 || c == 0xA9) {
			return false
		}
		if c == '/' && i > 0 && text[i-1] == '/' {
			return true
		}
		if c == '-' && i >= 3 && text[i-3] == '<' && text[i-2] == '!' && text[i-1] == '-' {
			return true
		}
		if c == '>' && i >= 2 && text[i-2] == '-' && text[i-1] == '-' {
			return true
		}
		if i == 1 && c == '!' && text[0] == '#' {
			return true
		}
	}
	return false
}

func findCloseDelimiterAtOrAfter(text string, end int, closeCh byte) (int, bool) {
	pos := end
	seenComma := false
	for {
		pos = scanner.SkipTrivia(text, pos)
		if pos >= len(text) {
			return 0, false
		}
		if text[pos] == closeCh {
			return pos + 1, true
		}
		// Lists may have at most one trailing comma between the last element
		// and the closing delimiter (e.g. `f(a, /* ) */)` or `<T, /* > */>`).
		if !seenComma && text[pos] == ',' {
			seenComma = true
			pos++
			continue
		}
		return 0, false
	}
}

// SliceEnclosingDelimiters returns the source text of the range computed by
// RangeEnclosingDelimiters, including both delimiters. ok is false when either
// delimiter is missing.
func SliceEnclosingDelimiters(text string, start, end int, open byte, closeCh byte) (string, bool) {
	start, end, ok := RangeEnclosingDelimiters(text, start, end, open, closeCh)
	if !ok {
		return "", false
	}
	return text[start:end], true
}

// commentNodeFactory is shared across comment-range scans. tsgo's scanner only
// calls NewCommentRange on it, which constructs a CommentRange value without
// reading or mutating factory state.
var commentNodeFactory = &ast.NodeFactory{}

func emptyCommentRangeSeq(func(ast.CommentRange) bool) {}

func rangeMayHaveCommentStart(text string, inRange core.TextRange) bool {
	start := inRange.Pos()
	end := inRange.End()
	if start < 0 || start >= len(text) || start >= end {
		return false
	}
	if end > len(text) {
		end = len(text)
	}
	// Check single byte '/', not "//" or "/*": a comment starting at end-1 has
	// its second delimiter byte at end yet still satisfies commentRange.Pos() < end.
	return strings.IndexByte(text[start:end], '/') >= 0
}

func GetCommentsInRange(sourceFile *ast.SourceFile, inRange core.TextRange) iter.Seq[ast.CommentRange] {
	text := sourceFile.Text()
	if !rangeMayHaveCommentStart(text, inRange) {
		return emptyCommentRangeSeq
	}

	return func(yield func(ast.CommentRange) bool) {
		for commentRange := range scanner.GetTrailingCommentRanges(commentNodeFactory, text, inRange.Pos()) {
			if commentRange.Pos() >= inRange.End() {
				break
			}
			if !yield(commentRange) {
				return
			}
		}

		for commentRange := range scanner.GetLeadingCommentRanges(commentNodeFactory, text, inRange.Pos()) {
			if commentRange.Pos() >= inRange.End() {
				break
			}
			if !yield(commentRange) {
				return
			}
		}
	}
}

func HasCommentsInRange(sourceFile *ast.SourceFile, inRange core.TextRange) bool {
	text := sourceFile.Text()
	if !rangeMayHaveCommentStart(text, inRange) {
		return false
	}
	found := false
	end := inRange.End()
	check := func(commentRange ast.CommentRange) bool {
		if commentRange.Pos() < end {
			found = true
		}
		return false
	}
	scanner.GetTrailingCommentRanges(commentNodeFactory, text, inRange.Pos())(check)
	if found {
		return true
	}
	scanner.GetLeadingCommentRanges(commentNodeFactory, text, inRange.Pos())(check)
	return found
}

// HasCommentInsideNode reports whether node contains a real line or block
// comment. It walks parser-owned tokens, so comment-like text inside strings,
// templates, or regex literals is ignored.
func HasCommentInsideNode(sourceFile *ast.SourceFile, node *ast.Node) bool {
	if sourceFile == nil || node == nil {
		return false
	}
	nodeRange := TrimNodeTextRange(sourceFile, node)
	if findNextCommentStartInRange(sourceFile.Text(), nodeRange.Pos(), nodeRange.End()) < 0 {
		return false
	}
	return forEachComment(node, func(comment *ast.CommentRange) bool {
		return comment.Pos() >= nodeRange.Pos() && comment.End() <= nodeRange.End()
	}, sourceFile, false)
}

// CommentsInSpan returns a read-only view of the comments that overlap the
// half-open source span [start, end). sourceComments must be sorted by
// position — pass ctx.Comments.All(), which the linter builds lazily once per
// file. The result aliases sourceComments and runs in O(log k + m), where m is
// the number of returned comments.
func CommentsInSpan(sourceComments []*ast.CommentRange, start int, end int) []*ast.CommentRange {
	if start >= end {
		return nil
	}

	first := firstCommentOverlappingSpan(sourceComments, start)
	if first == len(sourceComments) || sourceComments[first].Pos() >= end {
		return nil
	}
	last := first + sort.Search(len(sourceComments)-first, func(i int) bool {
		return sourceComments[first+i].Pos() >= end
	})
	return sourceComments[first:last]
}

// HasCommentInSpan reports whether any comment in sourceComments overlaps the
// half-open source span [start, end). It has the same input contract as
// CommentsInSpan and runs in O(log k).
func HasCommentInSpan(sourceComments []*ast.CommentRange, start int, end int) bool {
	if start >= end {
		return false
	}
	first := firstCommentOverlappingSpan(sourceComments, start)
	return first < len(sourceComments) && sourceComments[first].Pos() < end
}

func firstCommentOverlappingSpan(sourceComments []*ast.CommentRange, start int) int {
	first := sort.Search(len(sourceComments), func(i int) bool { return sourceComments[i].Pos() >= start })
	if first > 0 && sourceComments[first-1].End() > start {
		return first - 1
	}
	return first
}

func TypeRecurser(t *checker.Type, predicate func(t *checker.Type) /* should stop */ bool) bool {
	if IsTypeFlagSet(t, checker.TypeFlagsUnionOrIntersection) {
		for _, subtype := range t.Types() {
			if TypeRecurser(subtype, predicate) {
				return true
			}
		}
		return false
	} else {
		return predicate(t)
	}
}

func GetNumberIndexType(typeChecker *checker.Checker, t *checker.Type) *checker.Type {
	return checker.Checker_getIndexTypeOfType(typeChecker, t, checker.Checker_numberType(typeChecker))
}
func GetHeritageClauses(node *ast.Node) *ast.NodeList {
	switch node.Kind {
	case ast.KindClassDeclaration:
		return node.AsClassDeclaration().HeritageClauses
	case ast.KindClassExpression:
		return node.AsClassExpression().HeritageClauses
	case ast.KindInterfaceDeclaration:
		return node.AsInterfaceDeclaration().HeritageClauses
	}
	return nil
}

// Source: typescript-go/tsc/internal/core/core.go
func Filter[T any](slice []T, f func(T) bool) []T {
	for i, value := range slice {
		if !f(value) {
			result := slices.Clone(slice[:i])
			for i++; i < len(slice); i++ {
				value = slice[i]
				if f(value) {
					result = append(result, value)
				}
			}
			return result
		}
	}
	return slice
}

// Source: typescript-go/tsc/internal/core/core.go
func FilterIndex[T any](slice []T, f func(T, int, []T) bool) []T {
	for i, value := range slice {
		if !f(value, i, slice) {
			result := slices.Clone(slice[:i])
			for i++; i < len(slice); i++ {
				value = slice[i]
				if f(value, i, slice) {
					result = append(result, value)
				}
			}
			return result
		}
	}
	return slice
}

// Source: typescript-go/tsc/internal/core/core.go
func Map[T, U any](slice []T, f func(T) U) []U {
	if len(slice) == 0 {
		return nil
	}
	result := make([]U, len(slice))
	for i, value := range slice {
		result[i] = f(value)
	}
	return result
}

// Source: typescript-go/tsc/internal/core/core.go
func Some[T any](slice []T, f func(T) bool) bool {
	for _, value := range slice {
		if f(value) {
			return true
		}
	}
	return false
}

// Source: typescript-go/tsc/internal/core/core.go
func Every[T any](slice []T, f func(T) bool) bool {
	for _, value := range slice {
		if !f(value) {
			return false
		}
	}
	return true
}

// Source: typescript-go/tsc/internal/core/core.go
func Flatten[T any](array [][]T) []T {
	var result []T
	for _, subArray := range array {
		result = append(result, subArray...)
	}
	return result
}

// IsConstructorName reports whether `name` follows the ESLint constructor
// naming convention: the first character that is not `_`, `$`, or an ASCII
// digit is uppercase. Names consisting only of `_`, `$` and ASCII digits
// (e.g. `_`, `$$`, `_8`) are not treated as constructors.
//
// Matches the `isConstructor` helper used by ESLint's `new-cap` and
// `object-shorthand` rules, including Unicode identifier characters
// (e.g. `Π`). ESLint's regex `/[^_$0-9]/u` pairs an ASCII-only digit range
// with a Unicode-aware `toUpperCase()` check — we mirror that: the digit
// prefix is strictly ASCII while the case test is `c === c.toUpperCase()`,
// which a character with no case of its own passes.
func IsConstructorName(name string) bool {
	for i := 0; i < len(name); {
		r, size := utf8.DecodeRuneInString(name[i:])
		if r == '_' || r == '$' || (r >= '0' && r <= '9') {
			i += size
			continue
		}
		// First non-prefix rune: constructor iff it is its own uppercase.
		// ESLint indexes one UTF-16 code unit, and a lone surrogate is its own
		// uppercase, so a character outside the BMP counts as one.
		if r > 0xFFFF {
			return true
		}
		first := name[i : i+size]
		return ecmascript.StringToUpperCase(first) == first
	}
	return false
}

// IsStringLiteralOrTemplate reports whether node is a string literal or a
// template literal (with or without substitutions). Matches the semantics of
// ESLint's `astUtils.isStringLiteral`, which treats `Literal{string}` and
// `TemplateLiteral` as equivalent. The shim's `ast.IsStringLiteralLike` only
// covers `StringLiteral` and `NoSubstitutionTemplateLiteral`, so we also
// include `TemplateExpression` (templates with `${}`).
func IsStringLiteralOrTemplate(node *ast.Node) bool {
	return node != nil && (ast.IsStringLiteralLike(node) || node.Kind == ast.KindTemplateExpression)
}

// IsPlusBinaryExpression reports whether node is a `+` binary expression.
// Covers both string concatenation and numeric addition — callers that only
// care about concatenation must additionally inspect the operands.
func IsPlusBinaryExpression(node *ast.Node) bool {
	if node == nil || node.Kind != ast.KindBinaryExpression {
		return false
	}
	bin := node.AsBinaryExpression()
	return bin != nil && bin.OperatorToken != nil && bin.OperatorToken.Kind == ast.KindPlusToken
}

func IncludesModifier(node interface{ Modifiers() *ast.ModifierList }, modifier ast.Kind) bool {
	modifiers := node.Modifiers()
	if modifiers == nil {
		return false
	}
	return Some(modifiers.Nodes, func(m *ast.Node) bool {
		return m.Kind == modifier
	})
}

// IsThisVoidParameter reports whether param is TypeScript's synthetic
// `this: void` parameter on the raw compiler AST (without unwrapping
// ParenthesizedType, matching upstream rules like `unbound-method` that
// inspect `ts.ParameterDeclaration.type.kind === ts.SyntaxKind.VoidKeyword`).
// For ESTree-level rules where type parentheses do not produce an AST node
// (such as `max-params`), use [IsESTreeThisVoidParameter].
func IsThisVoidParameter(param *ast.Node) bool {
	if param == nil || !ast.IsThisParameter(param) {
		return false
	}
	t := param.Type()
	return t != nil && t.Kind == ast.KindVoidKeyword
}

// IsESTreeThisVoidParameter reports whether param is `this: void` under
// ESTree semantics where parenthesized types like `this: (void)` are
// transparent.
func IsESTreeThisVoidParameter(param *ast.Node) bool {
	if param == nil || !ast.IsThisParameter(param) {
		return false
	}
	t := param.Type()
	if t == nil {
		return false
	}
	t = ast.SkipTypeParentheses(t)
	return t != nil && t.Kind == ast.KindVoidKeyword
}

// LineContentEnd returns the byte position just past the last character of the
// line whose successor starts at nextLineStart — i.e. nextLineStart with its
// immediately-preceding ECMA line terminator (LF, CR, CRLF, LS, PS) stripped.
// Useful when slicing a single line out of source text without its terminator,
// matching the behavior of ESLint's SourceCode.lines entries.
func LineContentEnd(text string, nextLineStart int) int {
	if nextLineStart >= 2 && text[nextLineStart-2] == '\r' && text[nextLineStart-1] == '\n' {
		return nextLineStart - 2
	}
	if nextLineStart >= 1 {
		c := text[nextLineStart-1]
		if c == '\r' || c == '\n' {
			return nextLineStart - 1
		}
		// U+2028 / U+2029 encode as 0xE2 0x80 0xA8 / 0xA9.
		if nextLineStart >= 3 &&
			text[nextLineStart-3] == 0xE2 &&
			text[nextLineStart-2] == 0x80 &&
			(text[nextLineStart-1] == 0xA8 || text[nextLineStart-1] == 0xA9) {
			return nextLineStart - 3
		}
	}
	return nextLineStart
}

// DefaultExcludeDirNames contains directory names that are always excluded
// from file scanning. This is the single source of truth for default directory
// exclusions used by lint-target discovery and source-only Program roots.
// Aligned with JS-side SCAN_EXCLUDE_DIRS: new Set(['node_modules', '.git']).
var DefaultExcludeDirNames = []string{"node_modules", ".git"}

// DefaultIgnoreDirGlobs returns glob patterns derived from DefaultExcludeDirNames,
// suitable for use with lint-target ignore matching.
func DefaultIgnoreDirGlobs() []string {
	globs := make([]string, len(DefaultExcludeDirNames))
	for i, name := range DefaultExcludeDirNames {
		globs[i] = name + "/**"
	}
	return globs
}

func Must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// ExtractRegexPatternAndFlags splits a RegularExpressionLiteral's text (e.g. "/pattern/gi")
// into the pattern and flags portions. Returns ("", "") for malformed input.
func ExtractRegexPatternAndFlags(text string) (pattern string, flags string) {
	if len(text) < 2 || text[0] != '/' {
		return "", ""
	}
	lastSlash := strings.LastIndex(text[1:], "/")
	if lastSlash == -1 {
		return text[1:], ""
	}
	return text[1 : lastSlash+1], text[lastSlash+2:]
}

// RegExpLiteralStringValue returns the value produced by
// RegExp.prototype.toString for a regular-expression literal. JavaScript emits
// flags in canonical order even when the source authored them differently.
func RegExpLiteralStringValue(text string) string {
	pattern, flags := ExtractRegexPatternAndFlags(text)
	canonicalFlags := []byte(flags)
	slices.Sort(canonicalFlags)
	return "/" + pattern + "/" + string(canonicalFlags)
}

// ResolveLegacyMaxOption resolves ESLint's legacy maximum/max option shape:
// the single option element is either a bare number (`3`) or an object
// (`{max: 3}` / `{maximum: 3}`). `maximum` wins only when it coerces to a
// non-zero number; otherwise `max` is used. If either key is present but
// neither yields a numeric threshold, ESLint ends up comparing against
// `undefined`, which never reports; MaxInt gives the same observable behavior
// in Go.
func ResolveLegacyMaxOption(option any, defaultMax int) int {
	if n, ok := CoerceInt(option); ok {
		return n
	}
	m, _ := option.(map[string]interface{})
	if m == nil {
		return defaultMax
	}
	_, hasMaximum := m["maximum"]
	_, hasMax := m["max"]
	if !hasMaximum && !hasMax {
		return defaultMax
	}
	if hasMaximum {
		if n, ok := CoerceInt(m["maximum"]); ok && n != 0 {
			return n
		}
	}
	if hasMax {
		if n, ok := CoerceInt(m["max"]); ok {
			return n
		}
	}
	return math.MaxInt
}

// CoerceInt converts a JSON-decoded numeric value to int. JSON numbers come in
// as float64 from `encoding/json`, but rule_tester / test fixtures may pass
// raw int / int32 / int64 / float32, so accept all of them. Returns
// (value, true) on success, (0, false) for non-numeric inputs (including nil).
func CoerceInt(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int32:
		return int(n), true
	case int64:
		return int(n), true
	case float64:
		return int(n), true
	case float32:
		return int(n), true
	}
	return 0, false
}

// CoerceIntegral is [CoerceInt] for options declared as a JSON Schema
// "integer": a fractional number is rejected rather than truncated, the way
// ajv rejects it during config validation, so a rule reached through an entry
// point that does not validate options (the Go rule tester, the library API)
// falls back to its default instead of silently rounding.
func CoerceIntegral(v any) (int, bool) {
	switch n := v.(type) {
	case float64:
		if n != math.Trunc(n) {
			return 0, false
		}
	case float32:
		if float64(n) != math.Trunc(float64(n)) {
			return 0, false
		}
	}
	return CoerceInt(v)
}

// ToStringSlice converts a weakly-typed JSON array ([]interface{}) to []string,
// extracting only the string elements. Returns nil if the input is nil, not an array,
// or contains no strings. Useful for parsing serialized rule options.
func ToStringSlice(val interface{}) []string {
	if val == nil {
		return nil
	}
	arr, ok := val.([]interface{})
	if !ok {
		return nil
	}
	result := make([]string, 0, len(arr))
	for _, item := range arr {
		if s, ok := item.(string); ok {
			result = append(result, s)
		}
	}
	if len(result) == 0 {
		return nil
	}
	return result
}

// NaturalCompare ports the natural-compare package, which is what the rules
// that offer a natural order sort by. It returns -1 if a sorts before b, 1 if
// it sorts after, and 0 if the two sort alike.
//
// The package does not order characters by their code unit. It gives each one
// a rank of its own, where `-` sits just below the digits, the digits below
// the capitals and the capitals below the small letters, and everything
// outside printable ASCII keeps its code unit — so `_` sorts before `B` rather
// than after `Z`. A run of digits that starts with `1` through `9` is then
// read as the number it spells, which is what makes `a2` sort before `a10`. A
// run that starts with `0` is not a number, so `a01` sorts before `a1`.
//
// Two runs that spell numbers too large to tell apart as JavaScript numbers
// sort alike, which is why a pair of unequal strings can still come back 0.
//
// https://github.com/litejs/natural-compare-lite
func NaturalCompare(a, b string) int {
	if a == b {
		return 0
	}
	// natural-compare walks the string by the code units JavaScript indexes it
	// by, so a character outside the basic plane compares as the first of the
	// two it is written with.
	left, right := ecmascript.StringCodeUnits(a), ecmascript.StringCodeUnits(b)
	positionA, positionB := 0, 0
	// The walk runs until b is spent, which only happens with a spent as
	// well: any earlier difference has already been answered.
	for rankB := float64(1); rankB != 0; {
		rankA := naturalRank(left, positionA)
		positionA++
		rankB = naturalRank(right, positionB)
		positionB++
		// A rank in this range is a digit from `1` to `9`, so both sides
		// carry a number rather than a character.
		if rankA > 66 && rankA < 76 && rankB > 66 && rankB < 76 {
			rankA, positionA = naturalNumber(left, positionA)
			rankB, positionB = naturalNumber(right, positionB)
		}
		if rankA != rankB {
			if rankA < rankB {
				return -1
			}
			return 1
		}
	}
	return 0
}

// naturalRank is the order natural-compare puts one code unit in. Past the end
// of the string it answers 0, as it does for a NUL, which is what ends the
// walk.
func naturalRank(units []uint16, position int) float64 {
	if position >= len(units) {
		return 0
	}
	code := int(units[position])
	switch {
	case code < 45 || code > 127:
		return float64(code)
	case code < 46: // `-`
		return 65
	case code < 48: // `.` and `/`
		return float64(code - 1)
	case code < 58: // `0` through `9`
		return float64(code + 18)
	case code < 65:
		return float64(code - 11)
	case code < 91: // `A` through `Z`
		return float64(code + 11)
	case code < 97:
		return float64(code - 37)
	case code < 123: // `a` through `z`
		return float64(code + 5)
	default:
		return float64(code - 63)
	}
}

// naturalNumber reads out the digit run whose first digit the caller has just
// stepped over, so position is the one after it. It returns the number the run
// spells, read as JavaScript reads it, and the position just past the run.
func naturalNumber(units []uint16, position int) (float64, int) {
	end := position
	// A `0` ranks 66, which is inside this range although it cannot start a
	// run, so a number carries its trailing zeros.
	for rank := naturalRank(units, end); rank > 65 && rank < 76; rank = naturalRank(units, end) {
		end++
	}
	digits := make([]byte, 0, end-position+1)
	for _, unit := range units[position-1 : end] {
		digits = append(digits, byte(unit))
	}
	// The run is nothing but digits, so the only reading that can fail is one
	// too large for a float, which JavaScript answers with an infinity too.
	value, err := strconv.ParseFloat(string(digits), 64)
	if err != nil && !errors.Is(err, strconv.ErrRange) {
		return 0, end
	}
	return value, end
}
