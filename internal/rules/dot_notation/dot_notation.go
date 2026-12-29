package dot_notation

import (
	_ "embed"
	"regexp"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"

	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	esregexp "github.com/web-infra-dev/rslint/internal/utils/ecmascript/regexp"
)

//go:embed dot_notation.schema.json
var schemaJSON []byte

// Options mirrors ESLint core's dot-notation rule options
// (see eslint/lib/rules/dot-notation.js meta.schema).
type Options struct {
	AllowKeywords bool
	AllowPattern  string
}

func parseOptions(options []any) Options {
	opts := Options{AllowKeywords: true}
	if len(options) == 0 {
		return opts
	}
	optsMap, _ := options[0].(map[string]any)
	if v, ok := optsMap["allowKeywords"].(bool); ok {
		opts.AllowKeywords = v
	}
	if v, ok := optsMap["allowPattern"].(string); ok {
		opts.AllowPattern = v
	}
	return opts
}

// Reserved word set mirrored from ESLint's core dot-notation rule
// (see eslint/lib/rules/utils/keywords.js). This is the ES3 reserved-word
// list, which the core rule uses for its keyword check regardless of
// ECMAScript version, because bracket notation on these names is the only
// ES3-compatible form.
var keywordSet = map[string]struct{}{
	"abstract": {}, "boolean": {}, "break": {}, "byte": {}, "case": {}, "catch": {},
	"char": {}, "class": {}, "const": {}, "continue": {}, "debugger": {}, "default": {},
	"delete": {}, "do": {}, "double": {}, "else": {}, "enum": {}, "export": {},
	"extends": {}, "false": {}, "final": {}, "finally": {}, "float": {}, "for": {},
	"function": {}, "goto": {}, "if": {}, "implements": {}, "import": {}, "in": {},
	"instanceof": {}, "int": {}, "interface": {}, "long": {}, "native": {}, "new": {},
	"null": {}, "package": {}, "private": {}, "protected": {}, "public": {}, "return": {},
	"short": {}, "static": {}, "super": {}, "switch": {}, "synchronized": {}, "this": {},
	"throw": {}, "throws": {}, "transient": {}, "true": {}, "try": {}, "typeof": {},
	"var": {}, "void": {}, "volatile": {}, "while": {}, "with": {},
}

func isKeyword(name string) bool {
	_, ok := keywordSet[name]
	return ok
}

func isASCIIIdentStart(c byte) bool {
	return (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || c == '_' || c == '$'
}

func isASCIIIdentContinue(c byte) bool {
	return isASCIIIdentStart(c) || (c >= '0' && c <= '9')
}

// isValidIdentifier mirrors upstream's ASCII-only `/^[a-zA-Z_$][\w$]*$/u`.
func isValidIdentifier(name string) bool {
	if len(name) == 0 || !isASCIIIdentStart(name[0]) {
		return false
	}
	for i := 1; i < len(name); i++ {
		if !isASCIIIdentContinue(name[i]) {
			return false
		}
	}
	return true
}

// decimalIntegerRE mirrors upstream's DECIMAL_INTEGER_PATTERN from ast-utils.js:
// /^(?:0|0[0-7]*[89]\d*|[1-9](?:_?\d)*)$/u
var decimalIntegerRE = regexp.MustCompile(`^(?:0|0[0-7]*[89]\d*|[1-9](?:_?\d)*)$`)

// isDecimalIntegerLiteral reports whether node is a numeric literal whose raw
// source text is a plain decimal integer (as opposed to an octal-style legacy
// literal such as `0123`, or a hex/octal/binary literal such as `0x1`/`0b1`).
// Appending `.prop` directly after such a literal is ambiguous with the start
// of a fractional part, so the autofix must insert a separating space.
func isDecimalIntegerLiteral(sourceFile *ast.SourceFile, node *ast.Node) bool {
	if node.Kind != ast.KindNumericLiteral {
		return false
	}
	raw := utils.TrimmedNodeText(sourceFile, node)
	return decimalIntegerRE.MatchString(raw)
}

// identContinueRE matches a single identifier-continue character. Used to
// detect whether the property name we're about to splice in via dot notation
// would fuse with the token that immediately follows the original bracket
// access (e.g. `foo['bar']instanceof baz` -> `foo.bar instanceof baz`, not
// `foo.bar` fused directly into `instanceof` with no separating space).
var identContinueRE = regexp.MustCompile(`^[A-Za-z0-9_$]`)

func buildUseDotMessage(key string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "useDot",
		Description: "[" + key + "] is better written in dot notation.",
		Data:        map[string]string{"key": key},
	}
}

func buildUseBracketsMessage(key string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "useBrackets",
		Description: "." + key + " is a syntax error.",
		Data:        map[string]string{"key": key},
	}
}

// literalKeyValue returns the unquoted property key value for the set of
// computed-key forms ESLint's core rule handles: string literals,
// no-substitution template literals (a[`foo`]), and the bare `null` / `true` /
// `false` keyword literals (`a[null]` / `a[true]` / `a[false]`). Numeric
// literals and any other computed expression return ok=false.
func literalKeyValue(n *ast.Node) (value string, ok bool) {
	if ast.IsStringLiteralLike(n) {
		return n.Text(), true
	}
	switch n.Kind {
	case ast.KindNullKeyword:
		return "null", true
	case ast.KindTrueKeyword:
		return "true", true
	case ast.KindFalseKeyword:
		return "false", true
	}
	return "", false
}

// formatLiteralKey formats a validated ASCII identifier key for diagnostic
// messages, matching JS's JSON.stringify for string literals (for valid ASCII
// identifiers, no escaping is needed) and backtick quoting for no-substitution
// template literals.
func formatLiteralKey(n *ast.Node, value string) string {
	switch n.Kind {
	case ast.KindNoSubstitutionTemplateLiteral:
		return "`" + value + "`"
	case ast.KindStringLiteral:
		return `"` + value + `"`
	default:
		return value
	}
}

// EligibleComputedKey describes an ElementAccessExpression key that passed
// ESLint core's syntactic dot-notation eligibility checks.
type EligibleComputedKey struct {
	KeyNode      *ast.Node
	Value        string
	FormattedKey string
}

// ComputedPropertyMatcher checks whether an ElementAccessExpression has a
// static literal key eligible for dot notation under ESLint core's syntactic
// rules (`allowKeywords`, `allowPattern`, and ASCII identifier validity).
// Shared with `@typescript-eslint/dot-notation` so type-aware allowances only
// query the TypeChecker for syntactically eligible accesses.
type ComputedPropertyMatcher struct {
	allowKeywords bool
	allowRE       *esregexp.RegExp
}

// NewComputedPropertyMatcher compiles allowPattern once (using ECMAScript
// Unicode semantics) and returns a matcher for ElementAccessExpression keys.
func NewComputedPropertyMatcher(allowKeywords bool, allowPattern string) ComputedPropertyMatcher {
	// ECMAScript + Unicode flags mirror ESLint's `new RegExp(pattern, 'u')`
	// so user patterns using lookaround, backreferences, or `\p{...}` work
	// identically to the original rule (Go's standard `regexp` / RE2 does
	// not support those). Upstream throws at rule-load time on an invalid
	// pattern; rslint's equivalent fail-fast surface is config validation,
	// where the schema's `format: "regex"` on allowPattern rejects the
	// config before linting starts - so the compile-error branch here is
	// only defensive.
	var allowRE *esregexp.RegExp
	if allowPattern != "" {
		if re, err := esregexp.Compile(allowPattern, "u"); err == nil {
			allowRE = re
		}
	}
	return ComputedPropertyMatcher{
		allowKeywords: allowKeywords,
		allowRE:       allowRE,
	}
}

// MatchElementAccess checks whether elem uses a computed literal key that
// core `dot-notation` would flag. Parentheses around the key are unwrapped so
// shapes like `a[('foo')]` match and report on the inner literal node.
func (m *ComputedPropertyMatcher) MatchElementAccess(elem *ast.ElementAccessExpression) (EligibleComputedKey, bool) {
	if elem == nil || elem.ArgumentExpression == nil {
		return EligibleComputedKey{}, false
	}
	keyNode := ast.SkipParentheses(elem.ArgumentExpression)
	value, ok := literalKeyValue(keyNode)
	if !ok {
		return EligibleComputedKey{}, false
	}
	if !isValidIdentifier(value) {
		return EligibleComputedKey{}, false
	}
	if !m.allowKeywords && isKeyword(value) {
		return EligibleComputedKey{}, false
	}
	if m.allowRE != nil && m.allowRE.TestOrTimeout(value) {
		return EligibleComputedKey{}, false
	}
	return EligibleComputedKey{
		KeyNode:      keyNode,
		Value:        value,
		FormattedKey: formatLiteralKey(keyNode, value),
	}, true
}

// ReportEligibleComputedKey reports and (when safe) autofixes a bracket access
// that already passed MatchElementAccess.
func ReportEligibleComputedKey(
	ctx rule.RuleContext,
	node *ast.Node,
	elem *ast.ElementAccessExpression,
	key EligibleComputedKey,
) {
	sourceFile := ctx.SourceFile
	ctx.ReportNodeWithDeferredFixes(key.KeyNode, buildUseDotMessage(key.FormattedKey), func() []rule.RuleFix {
		return buildUseDotFix(sourceFile, ctx.Comments.All(), node, elem, key.Value)
	})
}

// NewPropertyAccessListener returns the PropertyAccessExpression listener used
// when `allowKeywords` is false (converting dot accesses on ES3 reserved words
// to bracket notation).
func NewPropertyAccessListener(ctx rule.RuleContext) func(*ast.Node) {
	sourceFile := ctx.SourceFile
	return func(node *ast.Node) {
		pae := node.AsPropertyAccessExpression()
		if pae == nil || pae.Name() == nil || pae.Expression == nil {
			return
		}
		if !ast.IsIdentifier(pae.Name()) {
			return
		}
		name := pae.Name().Text()
		if !isKeyword(name) {
			return
		}

		// `let[...]` parses as a destructuring variable declaration, not
		// a MemberExpression: suppress the autofix in that exact shape
		// (non-optional access on a bare `let` identifier), matching
		// upstream's fixer guard.
		isOptional := pae.QuestionDotToken != nil
		if !isOptional && ast.IsIdentifier(pae.Expression) && pae.Expression.Text() == "let" {
			ctx.ReportNode(pae.Name(), buildUseBracketsMessage(name))
			return
		}

		ctx.ReportNodeWithDeferredFixes(pae.Name(), buildUseBracketsMessage(name), func() []rule.RuleFix {
			return buildUseBracketsFix(sourceFile, ctx.Comments.All(), pae, name, isOptional)
		})
	}
}

// buildUseDotFix constructs the bracket-to-dot replacement after the rule has
// already decided to report. Keeping token and comment inspection here lets
// diagnostics-only consumers skip every fix-specific source operation.
func buildUseDotFix(
	sourceFile *ast.SourceFile,
	sourceComments []*ast.CommentRange,
	node *ast.Node,
	elem *ast.ElementAccessExpression,
	value string,
) []rule.RuleFix {
	text := sourceFile.Text()
	nodeRange := utils.TrimNodeTextRange(sourceFile, node)
	exprRange := utils.TrimNodeTextRange(sourceFile, elem.Expression)

	// Locate the opening `[` via the real token stream (skipping
	// comments/whitespace, and the "?." operator node when present)
	// rather than scanning raw bytes for a literal '[' - a byte scan
	// stops at a '[' that happens to appear inside an intervening
	// comment, e.g. `foo /* [ */ ['bar']`.
	hasQuestionDot := elem.QuestionDotToken != nil
	operatorEnd := exprRange.End()
	if hasQuestionDot {
		operatorEnd = utils.TrimNodeTextRange(sourceFile, elem.QuestionDotToken).End()
	}
	bracketStart := operatorEnd
	if bracketTok, ok := utils.TokenAtOrAfter(sourceFile, operatorEnd); ok {
		bracketStart = bracketTok.Start
	}
	bracketEnd := nodeRange.End() - 1
	for bracketEnd > bracketStart && text[bracketEnd] != ']' {
		bracketEnd--
	}

	if utils.HasCommentInSpan(sourceComments, bracketStart+1, bracketEnd) {
		// A comment lives inside the brackets (anywhere, including inside
		// nested parens around the key), so replacing the bracket span would
		// drop it.
		return nil
	}

	// Replace only the bracket part `['key']` itself, mirroring upstream's
	// fixer range [leftBracket, rightBracket]. Everything before `[` (object,
	// `?.` operator, whitespace, comments) stays untouched, so fixes on nested
	// accesses like `a['b']['c']` don't overlap and can apply in one pass.
	var replacement string
	if hasQuestionDot {
		// The untouched `?.` operator already supplies the dot:
		// `a?.['b']` -> `a?.b`.
		replacement = value
	} else {
		sep := "."
		if isDecimalIntegerLiteral(sourceFile, elem.Expression) {
			sep = " ."
		}
		replacement = sep + value
	}

	// Guard against the replacement identifier fusing with whatever token
	// immediately follows the closing bracket, e.g.
	// `foo['bar']instanceof baz`.
	nextCharIdx := bracketEnd + 1
	if nextCharIdx < len(text) && identContinueRE.MatchString(string(text[nextCharIdx])) {
		replacement += " "
	}

	return []rule.RuleFix{rule.RuleFixReplaceRange(
		core.NewTextRange(bracketStart, bracketEnd+1),
		replacement,
	)}
}

// buildUseBracketsFix constructs the dot-to-bracket replacement after the
// keyword access has been detected. Its inputs are fix-specific, making the
// reporting path independent of token and comment materialization.
func buildUseBracketsFix(
	sourceFile *ast.SourceFile,
	sourceComments []*ast.CommentRange,
	pae *ast.PropertyAccessExpression,
	name string,
	isOptional bool,
) []rule.RuleFix {
	nameRange := utils.TrimNodeTextRange(sourceFile, pae.Name())
	objRange := utils.TrimNodeTextRange(sourceFile, pae.Expression)

	// Locate the access operator (either `?.` or `.`) via the real token
	// stream rather than scanning raw bytes for a literal '?' or '.' - a byte
	// scan stops inside an intervening comment, e.g. `foo /* ? */ .while`.
	accessStart := objRange.End()
	opLen := 1
	if isOptional {
		qRange := utils.TrimNodeTextRange(sourceFile, pae.QuestionDotToken)
		accessStart = qRange.Pos()
		opLen = qRange.End() - qRange.Pos()
	} else if opTok, ok := utils.TokenAtOrAfter(sourceFile, objRange.End()); ok {
		accessStart = opTok.Start
		opLen = opTok.End - opTok.Start
	}
	gapStart := accessStart + opLen
	if gapStart > nameRange.Pos() {
		gapStart = nameRange.Pos()
	}
	if utils.HasCommentInSpan(sourceComments, gapStart, nameRange.Pos()) {
		// A comment lives between the operator and property name, so replacing
		// that span would drop it.
		return nil
	}

	// Replace only the operator + property name (`.while` / `?.while`),
	// mirroring upstream's fixer range [dotToken, property]. The object and
	// trivia before the operator stay untouched, so fixes on nested keyword
	// accesses like `a.if.while` don't overlap and can apply in one pass.
	replacement := "[\"" + name + "\"]"
	if isOptional {
		replacement = "?.[\"" + name + "\"]"
	}
	return []rule.RuleFix{rule.RuleFixReplaceRange(
		core.NewTextRange(accessStart, nameRange.End()),
		replacement,
	)}
}

type compiledOptions struct {
	allowKeywords bool
	matcher       ComputedPropertyMatcher
}

var defaultCompiledOptions = &compiledOptions{
	allowKeywords: true,
	matcher:       ComputedPropertyMatcher{allowKeywords: true},
}

func getCompiledOptions(ctx rule.RuleContext, options []any) *compiledOptions {
	if len(options) == 0 {
		return defaultCompiledOptions
	}
	return rule.CachedByOptions(ctx, options, func() *compiledOptions {
		opts := parseOptions(options)
		return &compiledOptions{
			allowKeywords: opts.AllowKeywords,
			matcher:       NewComputedPropertyMatcher(opts.AllowKeywords, opts.AllowPattern),
		}
	})
}

// DotNotationRule enforces dot notation whenever possible, matching ESLint
// core's `dot-notation` rule (eslint/lib/rules/dot-notation.js) 1:1. This is
// the plain, non-type-aware port; the TypeScript-enhanced variant with
// allow{Private,Protected}ClassPropertyAccess / allowIndexSignaturePropertyAccess
// is registered separately as "@typescript-eslint/dot-notation"
// (internal/plugins/typescript/rules/dot_notation).
var DotNotationRule = rule.Rule{
	Name:   "dot-notation",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		compiled := getCompiledOptions(ctx, options)

		listeners := rule.RuleListeners{
			ast.KindElementAccessExpression: func(node *ast.Node) {
				elem := node.AsElementAccessExpression()
				if eligible, ok := compiled.matcher.MatchElementAccess(elem); ok {
					ReportEligibleComputedKey(ctx, node, elem, eligible)
				}
			},
		}

		// Handle dot -> bracket (PropertyAccessExpression) only when keywords
		// are disallowed. Omitting the listener when allowKeywords is true
		// avoids a callback for every ordinary dot access.
		if !compiled.allowKeywords {
			listeners[ast.KindPropertyAccessExpression] = NewPropertyAccessListener(ctx)
		}

		return listeners
	},
}
