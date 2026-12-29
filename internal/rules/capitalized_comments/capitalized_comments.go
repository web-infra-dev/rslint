package capitalized_comments

import (
	_ "embed"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
	esregexp "github.com/web-infra-dev/rslint/internal/utils/ecmascript/regexp"
)

//go:embed capitalized_comments.schema.json
var schemaJSON []byte

// defaultIgnorePattern ports astUtils.COMMENTS_IGNORE_PATTERN: words this rule
// always ignores at the start of a comment, regardless of any configured
// ignorePattern. It also accepts the `rslint` prefix this linter recognizes
// alongside `eslint`, so its own directive comments stay exempt and no fix
// rewrites one into a form DisableManager no longer recognizes.
var defaultIgnorePattern = esregexp.MustCompile(`^\s*(?:eslint|rslint|jshint\s+|jslint\s+|istanbul\s+|globals?\s+|exported\s+|jscs)`, "u")

// maybeURL ports upstream's MAYBE_URL: a comment that starts with something
// that looks like a `scheme://` URL is never reported.
var maybeURL = esregexp.MustCompile(`^\s*[^:/?#\s]+://[^?#]`, "u")

// CapitalizedCommentsRule enforces or disallows capitalization of the first
// letter of a comment.
// https://eslint.org/docs/latest/rules/capitalized-comments
var CapitalizedCommentsRule = rule.Rule{
	Name:   "capitalized-comments",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		comments := ctx.Comments.All()
		if len(comments) == 0 {
			return nil
		}
		opts := getOptions(ctx, options)
		text := ctx.SourceFile.Text()

		// Only the inline and consecutive checks need the token stream, and
		// only for a comment that gets as far as them, so the walk that
		// answers it happens at most once per file and only on demand.
		var precedingEnds, followingStarts []int
		boundaries := func() {
			if precedingEnds == nil {
				precedingEnds, followingStarts = tokenBoundaries(ctx.SourceFile, comments)
			}
		}
		precedingEnd := func(index int) int {
			boundaries()
			return precedingEnds[index]
		}
		followingStart := func(index int) int {
			boundaries()
			return followingStarts[index]
		}

		for i := range comments {
			checkComment(ctx, text, comments, i, opts, precedingEnd, followingStart)
		}

		return nil
	},
}

type commentOptions struct {
	IgnorePattern             *esregexp.RegExp
	IgnoreInlineComments      bool
	IgnoreConsecutiveComments bool
}

type ruleOptions struct {
	Capitalize string
	Line       commentOptions
	Block      commentOptions
}

var defaultOptions = ruleOptions{Capitalize: "always"}

func getOptions(ctx rule.RuleContext, options []any) ruleOptions {
	if len(options) == 0 {
		return defaultOptions
	}
	return rule.CachedByOptions(ctx, options, func() ruleOptions {
		return parseOptions(options)
	})
}

func parseOptions(options []any) ruleOptions {
	opts := ruleOptions{Capitalize: "always"}
	if len(options) > 0 {
		if s, ok := options[0].(string); ok {
			opts.Capitalize = s
		}
	}
	var raw map[string]any
	if len(options) > 1 {
		raw, _ = options[1].(map[string]any)
	}
	lineSub, hasLine := raw["line"].(map[string]any)
	blockSub, hasBlock := raw["block"].(map[string]any)
	if !hasLine && !hasBlock {
		// Flat options apply identically to line and block comments, so compile
		// ignorePattern once and share the compiled matcher between both.
		shared := parseCommentOptions(raw)
		opts.Line = shared
		opts.Block = shared
		return opts
	}
	if hasLine {
		opts.Line = parseCommentOptions(lineSub)
	} else {
		opts.Line = parseCommentOptions(raw)
	}
	if hasBlock {
		opts.Block = parseCommentOptions(blockSub)
	} else {
		opts.Block = parseCommentOptions(raw)
	}
	return opts
}

// parseCommentOptions parses a single comment-option object (either the top-level
// flat options map or a `line` / `block` sub-object).
func parseCommentOptions(source map[string]any) commentOptions {
	var result commentOptions
	if v, ok := source["ignoreInlineComments"].(bool); ok {
		result.IgnoreInlineComments = v
	}
	if v, ok := source["ignoreConsecutiveComments"].(bool); ok {
		result.IgnoreConsecutiveComments = v
	}
	if pattern, ok := source["ignorePattern"].(string); ok && pattern != "" {
		// Upstream builds the RegExp when the rule is created, so a pattern the
		// engine rejects surfaces as a configuration error. Rules here have no
		// channel for reporting one, so a pattern that fails to compile is
		// dropped and exempts nothing.
		if re, err := esregexp.Compile(`^\s*(?:`+pattern+`)`, "u"); err == nil {
			result.IgnorePattern = re
		}
	}
	return result
}

func checkComment(ctx rule.RuleContext, text string, comments []*ast.CommentRange, index int, opts ruleOptions, precedingEnd, followingStart func(int) int) {
	comment := comments[index]
	value := utils.CommentValue(text, comment)

	commentOpts := opts.Line
	if comment.Kind == ast.KindMultiLineCommentTrivia {
		commentOpts = opts.Block
	}

	isInline := func() bool {
		return isInlineComment(ctx.SourceFile, comments, index, precedingEnd(index), followingStart(index))
	}
	isConsecutive := func() bool { return isConsecutiveComment(comments, index, precedingEnd(index)) }

	if isCommentValid(value, opts.Capitalize, commentOpts, isInline, isConsecutive) {
		return
	}

	messageId := "unexpectedUppercaseComment"
	description := "Comments should not begin with an uppercase character."
	if opts.Capitalize == "always" {
		messageId = "unexpectedLowercaseComment"
		description = "Comments should not begin with a lowercase character."
	}

	textRange := core.NewTextRange(comment.Pos(), comment.End())
	msg := rule.RuleMessage{Id: messageId, Description: description}

	ctx.ReportRangeWithDeferredFixes(textRange, msg, func() []rule.RuleFix {
		return buildFix(comment, value, opts.Capitalize)
	})
}

// isCommentValid ports isCommentValid 1:1: a comment is valid (not reported)
// if it hits any of the early-exit checks below, or if its first letter
// already has the configured case.
func isCommentValid(value string, capitalize string, opts commentOptions, isInline func() bool, isConsecutive func() bool) bool {
	// 1. Default ignore pattern.
	if defaultIgnorePattern.Test(value) {
		return true
	}

	withoutAsterisks := value
	if strings.ContainsRune(value, '*') {
		withoutAsterisks = strings.ReplaceAll(value, "*", "")
	}

	// 2. Custom ignore pattern.
	if opts.IgnorePattern != nil && opts.IgnorePattern.TestOrTimeout(withoutAsterisks) {
		return true
	}

	// 3. Inline comments.
	if opts.IgnoreInlineComments && isInline() {
		return true
	}

	// 4. Consecutive comments.
	if opts.IgnoreConsecutiveComments && isConsecutive() {
		return true
	}

	// 5. Does the comment start with a possible URL?
	if maybeURL.Test(withoutAsterisks) {
		return true
	}

	// 6. Is the initial word character a letter?
	firstChar, ok := firstNonWhitespaceRune(withoutAsterisks)
	if !ok {
		return true
	}

	// 7. Check the case of the initial word character.
	if firstChar < utf8.RuneSelf {
		if firstChar >= 'a' && firstChar <= 'z' {
			return capitalize != "always"
		}
		if firstChar >= 'A' && firstChar <= 'Z' {
			return capitalize != "never"
		}
		return true
	}
	if !unicode.IsLetter(firstChar) {
		return true
	}

	firstCharStr := string(firstChar)
	isUppercase := firstCharStr != ecmascript.StringToLocaleLowerCase(firstCharStr)
	isLowercase := firstCharStr != ecmascript.StringToLocaleUpperCase(firstCharStr)

	if capitalize == "always" && isLowercase {
		return false
	}
	if capitalize == "never" && isUppercase {
		return false
	}
	return true
}

// firstNonWhitespaceRune returns the first rune in s that is not an ECMAScript
// `\s` character (WhiteSpace or LineTerminator), matching the first character of
// upstream's `.replace(/\s/gu, "")` without allocating a stripped copy.
func firstNonWhitespaceRune(s string) (rune, bool) {
	for i := 0; i < len(s); {
		if b := s[i]; b < utf8.RuneSelf {
			switch b {
			case ' ', '\t', '\n', '\r', '\v', '\f':
				i++
				continue
			default:
				return rune(b), true
			}
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if !ecmascript.IsWhiteSpaceOrLineTerminator(r) {
			return r, true
		}
		i += size
	}
	return 0, false
}

// buildFix locates the same character isCommentValid found invalid — the
// first Unicode letter in the raw comment value — and replaces it with its
// upper/lowercase form, offset by the 2-byte comment opener (`//` or `/*`).
func buildFix(comment *ast.CommentRange, value string, capitalize string) []rule.RuleFix {
	idx := -1
	var char rune
	for i, r := range value {
		if unicode.IsLetter(r) {
			idx = i
			char = r
			break
		}
	}
	if idx < 0 {
		return nil
	}

	charStart := comment.Pos() + 2 + idx
	charEnd := charStart + utf8.RuneLen(char)

	replacement := ecmascript.StringToLocaleLowerCase(string(char))
	if capitalize == "always" {
		replacement = ecmascript.StringToLocaleUpperCase(string(char))
	}

	return []rule.RuleFix{rule.RuleFixReplaceRange(core.NewTextRange(charStart, charEnd), replacement)}
}

// tokenBoundaries returns, for each comment, the end of the last real token
// before it and the start of the first real token after it, or -1 when absent.
// Tokens and comments both arrive in source order, so one walk of the token
// tree answers both sides for every comment at once. Walking parser tokens
// rather than scanning keeps a regular-expression literal whole, which a
// standalone scanner splits into division punctuators.
func tokenBoundaries(sourceFile *ast.SourceFile, comments []*ast.CommentRange) (precedingEnds, followingStarts []int) {
	precedingEnds = make([]int, len(comments))
	followingStarts = make([]int, len(comments))
	for i := range followingStarts {
		followingStarts[i] = -1
	}
	precedingCursor := 0
	followingCursor := 0
	last := -1
	utils.ForEachToken(sourceFile.AsNode(), func(token *ast.Node) {
		tokenRange := utils.TrimNodeTextRange(sourceFile, token)
		if tokenRange.Pos() >= tokenRange.End() {
			return
		}
		for precedingCursor < len(comments) && comments[precedingCursor].Pos() < tokenRange.End() {
			precedingEnds[precedingCursor] = last
			precedingCursor++
		}
		for followingCursor < len(comments) && comments[followingCursor].End() <= tokenRange.Pos() {
			followingStarts[followingCursor] = tokenRange.Pos()
			followingCursor++
		}
		last = tokenRange.End()
	}, sourceFile)
	for ; precedingCursor < len(comments); precedingCursor++ {
		precedingEnds[precedingCursor] = last
	}
	return precedingEnds, followingStarts
}

// isInlineComment ports isInlineComment: a comment is inline when both the
// nearest preceding and following token-or-comment share its start/end line.
// Only block comments can ever be inline — a line comment always consumes
// the rest of its own line, so there can be no "next token on the same line".
func isInlineComment(sourceFile *ast.SourceFile, comments []*ast.CommentRange, index int, precedingEnd, followingStart int) bool {
	prevEnd, ok := nearestBeforeEnd(comments, index, precedingEnd)
	if !ok {
		return false
	}
	nextStart, ok := nearestAfterStart(comments, index, comments[index].End(), followingStart)
	if !ok {
		return false
	}
	comment := comments[index]
	return utils.IsSameLine(sourceFile, comment.Pos(), prevEnd) && utils.IsSameLine(sourceFile, comment.End(), nextStart)
}

// isConsecutiveComment ports isConsecutiveComment: true when the nearest
// preceding token-or-comment is itself a comment.
func isConsecutiveComment(comments []*ast.CommentRange, index int, precedingEnd int) bool {
	if index == 0 {
		return false
	}
	// A real token past the previous comment's end sits between the two.
	return precedingEnd <= comments[index-1].End()
}

// nearestBeforeEnd returns the End() of whichever comes later: the nearest
// real token before the comment, or the immediately preceding sibling comment
// (comments[index-1]) when no real token sits between them.
func nearestBeforeEnd(comments []*ast.CommentRange, index int, precedingEnd int) (int, bool) {
	best := precedingEnd
	if index > 0 {
		if prevEnd := comments[index-1].End(); prevEnd <= comments[index].Pos() && prevEnd > best {
			best = prevEnd
		}
	}
	if best < 0 {
		return 0, false
	}
	return best, true
}

// nearestAfterStart is the mirror of nearestBeforeEnd for the position
// immediately following pos.
func nearestAfterStart(comments []*ast.CommentRange, index int, pos int, followingStart int) (int, bool) {
	best := followingStart
	if index+1 < len(comments) {
		if nextStart := comments[index+1].Pos(); nextStart >= pos && (best < 0 || nextStart < best) {
			best = nextStart
		}
	}
	if best < 0 {
		return 0, false
	}
	return best, true
}
