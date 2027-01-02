// cspell:ignore Dedup

// Package no_misleading_character_class implements ESLint's
// no-misleading-character-class rule on top of the layered regex / JS string
// utilities in `internal/utils`.
//
// Architecture:
//   - utils.IterateRegexCharacterClasses + utils.ParseRegexCharacterClass
//     produce the per-class element list with byte-level source positions.
//   - utils.ParseJSStringLiteralSource / utils.ParseJSTemplateLiteralSource
//     turn a `RegExp(str, flags)` argument into a code-unit stream that the
//     same regex character-class parser can run over.
//   - This file is the rule's "detector wiring" only: it maps elements into
//     character sequences and runs the six pattern checks.
package no_misleading_character_class

import (
	_ "embed"
	"strings"
	"unicode"
	"unicode/utf16"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
	"github.com/web-infra-dev/rslint/internal/utils/referencetracker"
	"github.com/web-infra-dev/rslint/internal/utils/regexputil"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval/rulectx"
)

//go:embed no_misleading_character_class.schema.json
var schemaJSON []byte

// https://eslint.org/docs/latest/rules/no-misleading-character-class
var NoMisleadingCharacterClassRule = rule.Rule{
	Name:   "no-misleading-character-class",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		opts := parseOptions(options)
		var regExpCalls map[*ast.Node]int
		if sourceMayUseDeclaredRegExp(ctx) {
			regExpCalls = referencetracker.GlobalCallCounts(ctx, "RegExp")
		}
		listeners := rule.RuleListeners{
			ast.KindRegularExpressionLiteral: func(node *ast.Node) {
				handleRegexLiteral(ctx, node, opts, regExpCalls)
			},
		}
		if len(regExpCalls) == 0 {
			return listeners
		}
		var eval *staticeval.StaticStringEvaluator
		getEval := func() *staticeval.StaticStringEvaluator {
			if eval == nil {
				eval = rulectx.For(ctx)
			}
			return eval
		}
		check := func(node *ast.Node) {
			if count := regExpCalls[node]; count > 0 {
				handleRegExpConstructor(ctx, node, count, opts, getEval)
			}
		}
		listeners[ast.KindCallExpression] = check
		listeners[ast.KindNewExpression] = check
		return listeners
	},
}

func sourceMayUseDeclaredRegExp(ctx rule.RuleContext) bool {
	return referencetracker.SourceMayUseGlobal(ctx, "RegExp")
}

type ruleOptions struct {
	allowEscape bool
}

func parseOptions(options []any) ruleOptions {
	opts := ruleOptions{}
	if len(options) == 0 {
		return opts
	}
	m, _ := options[0].(map[string]any)
	if v, ok := m["allowEscape"].(bool); ok {
		opts.allowEscape = v
	}
	return opts
}

// ---------------------------------------------------------------------------
// One regex character as the detectors see it.
// ---------------------------------------------------------------------------

// regexChar is a single UTF-16 code unit (or combined astral code point under
// u/v) inside a character class, with its absolute source byte range.
type regexChar struct {
	value    uint32
	srcStart int
	srcEnd   int
	isUBrace bool
	raw      string // raw source text for this char, used by allowEscape; empty when unavailable
}

// foundMatch is a single detector hit.
type foundMatch struct {
	kind     string
	srcStart int
	srcEnd   int
}

// ---------------------------------------------------------------------------
// Listeners
// ---------------------------------------------------------------------------

func handleRegexLiteral(ctx rule.RuleContext, node *ast.Node, opts ruleOptions, regExpCalls map[*ast.Node]int) {
	// Skip the regex literal if its immediate context is a RegExp(...)/new RegExp(...)
	// call with an explicit flags argument — in that case, the constructor
	// listener will handle it (using the override flags).
	if isRegexLiteralHandledByConstructor(node, regExpCalls) {
		return
	}
	text := node.Text()
	pattern, flags := utils.ExtractRegexPatternAndFlags(text)
	if (pattern == "" && flags == "") || !regexputil.IsValidRegexFlags(flags) {
		return
	}
	rxFlags := regexputil.ParseRegexFlags(flags)

	trimmed := utils.TrimNodeTextRange(ctx.SourceFile, node)
	patternStart := trimmed.Pos() + 1 // skip leading "/"

	matches := scanPatternForMatches(pattern, rxFlags, opts, patternStart)
	if len(matches) == 0 || !regexputil.IsValidRegexPattern(pattern, rxFlags) {
		return
	}

	var makeFixes func() []rule.RuleFix
	if !rxFlags.UV() {
		makeFixes = func() []rule.RuleFix {
			return []rule.RuleFix{rule.RuleFixInsertAfter(node, "u")}
		}
	}
	uFlagValid := uFlagValidityCheck{
		pattern:     pattern,
		ecmaVersion: ctx.LanguageOptions.EffectiveECMAVersion(),
	}
	for _, m := range matches {
		emitMatch(ctx, m, &uFlagValid, makeFixes)
	}
}

func handleRegExpConstructor(ctx rule.RuleContext, callNode *ast.Node, count int, opts ruleOptions, getEval func() *staticeval.StaticStringEvaluator) {
	args := callNode.ArgumentList()
	if args == nil || len(args.Nodes) == 0 {
		return
	}

	patternNode := ast.SkipParentheses(args.Nodes[0])
	if patternNode == nil {
		return
	}

	// Pattern arg = regex literal with no flags arg → handled by the literal listener.
	if patternNode.Kind == ast.KindRegularExpressionLiteral && len(args.Nodes) == 1 {
		return
	}

	// Determine flags first — they affect how patterns are parsed (u/v collapse).
	flags, hasFlags, flagsKnown := readFlagsArg(args, getEval)
	if !flagsKnown || !regexputil.IsValidRegexFlags(flags) {
		return
	}

	rxFlags := regexputil.ParseRegexFlags(flags)

	var matches []foundMatch
	var patternForUFlagCheck string
	switch patternNode.Kind {
	case ast.KindStringLiteral:
		patternForUFlagCheck = patternNode.AsStringLiteral().Text
		matches = scanStringLiteralForMatches(ctx, patternNode, rxFlags, opts)
	case ast.KindNoSubstitutionTemplateLiteral:
		patternForUFlagCheck = patternNode.AsNoSubstitutionTemplateLiteral().Text
		matches = scanTemplateLiteralForMatches(ctx, patternNode, rxFlags, opts)
	case ast.KindRegularExpressionLiteral:
		patternForUFlagCheck, _ = utils.ExtractRegexPatternAndFlags(patternNode.Text())
		trimmed := utils.TrimNodeTextRange(ctx.SourceFile, patternNode)
		matches = scanPatternForMatches(patternForUFlagCheck, rxFlags, opts, trimmed.Pos()+1)
	default:
		// Fallback: evaluate to a static string. This covers identifiers with
		// statically known string bindings (including cross-file script consts),
		// TemplateExpression with all-constant spans, BinaryExpression `+`
		// concatenation, and `String.raw\`...\`` tagged templates. Identifiers
		// bound to regex literals return ok = false here, matching ESLint's
		// `getStaticValueOrRegex` (so `const r = /x/u; new RegExp(r, "")` is not
		// re-analyzed under override flags). Positions are reported at the whole
		// `patternNode` argument loc in `ctx.SourceFile` (matching ESLint's
		// whole-node reporting for identifiers and non-literal expressions).
		value, ok := getEval().Eval(patternNode)
		if !ok {
			return
		}
		patternForUFlagCheck = value
		matches = scanStringValueForMatches(ctx, patternNode, value, rxFlags)
	}

	if len(matches) == 0 || !regexputil.IsValidRegexPattern(patternForUFlagCheck, rxFlags) {
		return
	}
	var makeFixes func() []rule.RuleFix
	if !rxFlags.UV() {
		makeFixes = func() []rule.RuleFix {
			return buildAddUFlagFixesForCall(ctx.SourceFile, callNode, args, hasFlags)
		}
	}
	uFlagValid := uFlagValidityCheck{
		pattern:     patternForUFlagCheck,
		ecmaVersion: ctx.LanguageOptions.EffectiveECMAVersion(),
	}
	for range count {
		for _, m := range matches {
			emitMatch(ctx, m, &uFlagValid, makeFixes)
		}
	}
}

// scanStringValueForMatches runs detection on a resolved string that has no
// per-codeUnit source mapping (because it came from a static evaluator, not a
// literal). Matches are collapsed to at most one diagnostic per kind at the
// full `reportNode` range, matching ESLint's whole-node fallback for the
// identifier / substituted-template paths.
//
// ESLint's `allowEscape` is gated to syntactic regex/string/no-substitution
// template literals, so computed expressions always run with `allowEscape: false`.
func scanStringValueForMatches(ctx rule.RuleContext, reportNode *ast.Node, value string, flags regexputil.RegexFlags) []foundMatch {
	// Combine adjacent raw WTF-8 surrogates (e.g. split across a JS line
	// continuation) into astral code points while leaving raw+escaped pairs
	// (`"\uD83D\\uDC4D"`) distinct, matching ECMAScript u/v regex semantics.
	inner := scanPatternForMatches(ecmascript.CombineSurrogatePairs(value), flags, ruleOptions{}, 0)
	if len(inner) == 0 {
		return nil
	}
	nodeRange := utils.TrimNodeTextRange(ctx.SourceFile, reportNode)
	seen := map[string]bool{}
	out := make([]foundMatch, 0, len(inner))
	for _, m := range inner {
		if seen[m.kind] {
			continue
		}
		seen[m.kind] = true
		out = append(out, foundMatch{kind: m.kind, srcStart: nodeRange.Pos(), srcEnd: nodeRange.End()})
	}
	return out
}

// isRegexLiteralHandledByConstructor reports whether `node` (a regex literal)
// is the first argument of a RegExp()/new RegExp() call that supplies an
// explicit flags argument. When true, the constructor listener owns the
// pattern (running under the override flags) and this literal listener
// defers so we don't double-report. This mirrors ESLint's `checkedPatternNodes`
// which routes inline regex-literal args through the Program handler so the
// flag-string-level autofix (inserting `u` into the flags arg) can apply.
func isRegexLiteralHandledByConstructor(node *ast.Node, regExpCalls map[*ast.Node]int) bool {
	if len(regExpCalls) == 0 {
		return false
	}
	parent := node.Parent
	// Walk through parenthesized expressions upward.
	for parent != nil && parent.Kind == ast.KindParenthesizedExpression {
		parent = parent.Parent
	}
	if parent == nil {
		return false
	}
	if regExpCalls[parent] == 0 {
		return false
	}
	args := parent.ArgumentList()
	if args == nil || len(args.Nodes) < 2 {
		return false
	}
	// Confirm node is the first argument (possibly through parens). An
	// explicit flags argument overrides the literal's own flags even when it
	// is dynamic, so the literal listener must not report against stale flags.
	if first := ast.SkipParentheses(args.Nodes[0]); first != node {
		return false
	}
	return true
}

func readFlagsArg(args *ast.NodeList, getEval func() *staticeval.StaticStringEvaluator) (flags string, hasFlags bool, known bool) {
	if len(args.Nodes) < 2 {
		return "", false, true
	}
	node := ast.SkipParentheses(args.Nodes[1])
	if node == nil {
		return "", true, false
	}
	// Any expression that statically evaluates to a string — this covers
	// `"u"`, `` `u` ``, `"u" + ""`, `String.raw\`u\``, and `const F = "u"; ...F`.
	if value, ok := getEval().Eval(node); ok {
		return value, true, true
	}
	return "", true, false
}

// ---------------------------------------------------------------------------
// Scanning entry points
// ---------------------------------------------------------------------------

// Sentinel values used in the regexChar stream to mark positions where
// sequences should break. They occupy the out-of-range uint32 space so real
// code units / code points never collide with them.
const (
	sentinelBreaker       uint32 = 0xFFFFFF00 // CharacterSet (\d, \p{}, \q{}, nested class, set op)
	sentinelRangeBoundary uint32 = 0xFFFFFFFF // split point between min/max of a CharacterClassRange
)

// scanPatternForMatches walks `pattern` (as raw regex source, e.g. the body
// of a regex literal between the `/` delimiters), finds each character class,
// parses its elements, and runs the detectors. `srcOffset` is added to each
// element's byte position to translate into absolute source positions.
func scanPatternForMatches(pattern string, flags regexputil.RegexFlags, opts ruleOptions, srcOffset int) []foundMatch {
	var matches []foundMatch
	valid := true
	ok := regexputil.IterateRegexCharacterClasses(pattern, flags, func(start, end int) {
		if !valid {
			return
		}
		els, _, classOK := regexputil.ParseRegexCharacterClassWithEnd(pattern, start, end, flags)
		if !classOK {
			valid = false
			return
		}
		matches = append(matches, runDetectorsOnElements(els, flags, opts, srcOffset, pattern)...)
	})
	if !ok || !valid {
		return nil
	}
	return matches
}

// scanStringLiteralForMatches handles `RegExp(stringLiteral, ...)`. The
// string's resolved value is the regex pattern; positions are mapped through
// the per-code-unit table so reports point to the source.
func scanStringLiteralForMatches(ctx rule.RuleContext, node *ast.Node, flags regexputil.RegexFlags, opts ruleOptions) []foundMatch {
	nodeText := nodeRawText(ctx.SourceFile, node)
	units := utils.ParseJSStringLiteralSource(nodeText)
	if units == nil {
		return nil
	}
	return scanLiteralUnitsForMatches(units, nodeText, flags, opts, utils.TrimNodeTextRange(ctx.SourceFile, node).Pos())
}

func scanTemplateLiteralForMatches(ctx rule.RuleContext, node *ast.Node, flags regexputil.RegexFlags, opts ruleOptions) []foundMatch {
	nodeText := nodeRawText(ctx.SourceFile, node)
	units := utils.ParseJSTemplateLiteralSource(nodeText)
	if units == nil {
		return nil
	}
	return scanLiteralUnitsForMatches(units, nodeText, flags, opts, utils.TrimNodeTextRange(ctx.SourceFile, node).Pos())
}

// scanLiteralUnitsForMatches turns a code-unit stream into a Go string we can
// hand to the existing pattern scanner, then translates element positions
// (which are byte offsets within the resolved string) back through the unit
// table into absolute source positions.
//
// Lone UTF-16 surrogates are preserved in WTF-8 via ecmascript.StringFromCodeUnits
// (and adjacent raw surrogate pairs are combined under u/v mode) so regexputil
// sees exact code-unit / code-point values, including for character-class range
// ordering.
func scanLiteralUnitsForMatches(units []utils.StringCodeUnit, nodeText string, flags regexputil.RegexFlags, opts ruleOptions, nodeStart int) []foundMatch {
	// Build resolved-bytes buffer + byte→unit index map.
	var sb strings.Builder
	byteToUnit := make([]int, 0, len(units)*2)
	for i := 0; i < len(units); i++ {
		u := units[i]
		writeStart := sb.Len()
		if flags.UV() && u.Value >= 0xD800 && u.Value <= 0xDBFF &&
			i+1 < len(units) && units[i+1].Value >= 0xDC00 && units[i+1].Value <= 0xDFFF {
			sb.WriteRune(utf16.DecodeRune(rune(u.Value), rune(units[i+1].Value)))
			// Map leading UTF-8 bytes to the high surrogate and the final byte to
			// the low surrogate so litElementSourceSpan/elementUnitRange span [i, i+1].
			writeEnd := sb.Len()
			for b := writeStart; b < writeEnd-1; b++ {
				byteToUnit = append(byteToUnit, i)
			}
			byteToUnit = append(byteToUnit, i+1)
			i++
			continue
		}
		switch {
		case u.Value <= 0x7F:
			sb.WriteByte(byte(u.Value))
		case u.Value <= 0xFFFF && (u.Value < 0xD800 || u.Value > 0xDFFF):
			sb.WriteRune(rune(u.Value))
		default:
			// Lone surrogate — preserve exact 0xD800..0xDFFF value in WTF-8.
			sb.WriteString(ecmascript.StringFromCodeUnits([]uint16{uint16(u.Value)}))
		}
		writeEnd := sb.Len()
		// Record the unit index for each resolved byte produced.
		for b := writeStart; b < writeEnd; b++ {
			_ = b
			byteToUnit = append(byteToUnit, i)
		}
	}
	resolved := sb.String()

	var matches []foundMatch
	valid := true
	ok := regexputil.IterateRegexCharacterClasses(resolved, flags, func(start, end int) {
		if !valid {
			return
		}
		els, _, classOK := regexputil.ParseRegexCharacterClassWithEnd(resolved, start, end, flags)
		if !classOK {
			valid = false
			return
		}
		matches = append(matches, runDetectorsOnLiteralElements(els, units, byteToUnit, nodeText, flags, opts, nodeStart)...)
	})
	if !ok || !valid {
		return nil
	}
	return matches
}

// ---------------------------------------------------------------------------
// Element → detector pipeline
// ---------------------------------------------------------------------------

// runDetectorsOnElements produces detector matches from char-class elements
// where the elements' Start/End are byte offsets in the regex pattern source
// (with `srcOffset` to apply for absolute position).
func runDetectorsOnElements(els []regexputil.RegexCharElement, flags regexputil.RegexFlags, opts ruleOptions, srcOffset int, pattern string) []foundMatch {
	transformed := make([]regexChar, 0, transformedElementCapacity(els))
	patternSlice := func(start, end int) string {
		if start >= 0 && start <= end && end <= len(pattern) {
			return pattern[start:end]
		}
		return ""
	}
	for _, e := range els {
		if e.Kind == regexputil.RegexCharBreaker {
			transformed = append(transformed, regexChar{
				value: sentinelBreaker, srcStart: srcOffset + e.Start, srcEnd: srcOffset + e.End,
			})
			continue
		}
		if e.Kind == regexputil.RegexCharRange {
			minEnd := e.MinEnd
			if minEnd == 0 {
				minEnd = e.End
			}
			maxStart := e.MaxStart
			if maxStart == 0 {
				maxStart = e.Start
			}
			transformed = append(transformed,
				makeRegexChar(e.Value, e.IsUBrace, srcOffset+e.Start, srcOffset+minEnd, patternSlice(e.Start, minEnd)),
				rangeBoundaryMarker(),
				makeRegexChar(e.Max, e.MaxIsUBrace, srcOffset+maxStart, srcOffset+e.End, patternSlice(maxStart, e.End)),
			)
		} else {
			transformed = append(transformed,
				regexChar{value: e.Value, srcStart: srcOffset + e.Start, srcEnd: srcOffset + e.End, isUBrace: e.IsUBrace, raw: patternSlice(e.Start, e.End)},
			)
		}
	}
	return runDetectorsOnChars(transformed, flags, opts)
}

func makeRegexChar(value uint32, isUBrace bool, srcStart, srcEnd int, raw string) regexChar {
	return regexChar{
		value: value, srcStart: srcStart, srcEnd: srcEnd, isUBrace: isUBrace, raw: raw,
	}
}

// runDetectorsOnLiteralElements is the variant for string-literal patterns.
// Because scanLiteralUnitsForMatches preserves lone surrogates in WTF-8 (and
// combines raw pairs under u/v), e.Value and e.Max already carry exact values.
// We map spans back through units to recover exact source positions and raw
// source text (for allowEscape).
func runDetectorsOnLiteralElements(els []regexputil.RegexCharElement, units []utils.StringCodeUnit, byteToUnit []int, nodeText string, flags regexputil.RegexFlags, opts ruleOptions, nodeStart int) []foundMatch {
	transformed := make([]regexChar, 0, transformedElementCapacity(els))
	for _, e := range els {
		if e.Kind == regexputil.RegexCharBreaker {
			s, en := litByteRangeSourceSpan(e.Start, e.End, units, byteToUnit, nodeStart)
			transformed = append(transformed, regexChar{value: sentinelBreaker, srcStart: s, srcEnd: en})
			continue
		}
		if e.Kind == regexputil.RegexCharRange {
			minEnd := e.MinEnd
			if minEnd == 0 {
				minEnd = e.End
			}
			maxStart := e.MaxStart
			if maxStart == 0 {
				maxStart = e.Start
			}
			minS, minEn, minRaw := litByteRangeSpanAndRaw(e.Start, minEnd, units, byteToUnit, nodeText, nodeStart)
			maxS, maxEn, maxRaw := litByteRangeSpanAndRaw(maxStart, e.End, units, byteToUnit, nodeText, nodeStart)
			transformed = append(transformed,
				regexChar{value: e.Value, srcStart: minS, srcEnd: minEn, isUBrace: e.IsUBrace, raw: minRaw},
				rangeBoundaryMarker(),
				regexChar{value: e.Max, srcStart: maxS, srcEnd: maxEn, isUBrace: e.MaxIsUBrace, raw: maxRaw},
			)
		} else {
			s, en, raw := litByteRangeSpanAndRaw(e.Start, e.End, units, byteToUnit, nodeText, nodeStart)
			transformed = append(transformed,
				regexChar{value: e.Value, srcStart: s, srcEnd: en, isUBrace: e.IsUBrace, raw: raw},
			)
		}
	}
	return runDetectorsOnChars(transformed, flags, opts)
}

func transformedElementCapacity(els []regexputil.RegexCharElement) int {
	capacity := len(els)
	for _, element := range els {
		if element.Kind == regexputil.RegexCharRange {
			capacity += 2 // min, boundary, max replace one input element
		}
	}
	return capacity
}

func litByteRangeSourceSpan(start, end int, units []utils.StringCodeUnit, byteToUnit []int, nodeStart int) (int, int) {
	if start < 0 || start >= len(byteToUnit) || end-1 >= len(byteToUnit) || end-1 < 0 {
		return nodeStart, nodeStart
	}
	return nodeStart + units[byteToUnit[start]].Start, nodeStart + units[byteToUnit[end-1]].End
}

func litByteRangeSpanAndRaw(start, end int, units []utils.StringCodeUnit, byteToUnit []int, nodeText string, nodeStart int) (int, int, string) {
	s, en := litByteRangeSourceSpan(start, end, units, byteToUnit, nodeStart)
	if start < 0 || end <= 0 || start >= len(byteToUnit) || end-1 >= len(byteToUnit) {
		return s, en, ""
	}
	startUnitIdx, endUnitIdx := byteToUnit[start], byteToUnit[end-1]
	raw := ""
	if startUnitIdx >= 0 && endUnitIdx >= 0 && startUnitIdx < len(units) && endUnitIdx < len(units) {
		raw = nodeText[units[startUnitIdx].Start:units[endUnitIdx].End]
	}
	return s, en, raw
}

// rangeBoundaryMarker returns a sentinel regexChar that splits sequences but
// otherwise is invisible to detectors.
func rangeBoundaryMarker() regexChar {
	return regexChar{value: sentinelRangeBoundary}
}

// runDetectorsOnChars splits a flat character stream at breaker and
// range-boundary sentinels without materializing per-sequence slices or one
// heap pointer per character.
func runDetectorsOnChars(chars []regexChar, flags regexputil.RegexFlags, opts ruleOptions) []foundMatch {
	var matches []foundMatch
	sequenceStart := 0
	for i := 0; i <= len(chars); i++ {
		atEnd := i == len(chars)
		if !atEnd {
			switch chars[i].value {
			case sentinelBreaker, sentinelRangeBoundary:
			default:
				continue
			}
		}
		if sequenceStart < i {
			matches = appendDetectorMatches(matches, chars[sequenceStart:i], flags, opts.allowEscape)
		}
		sequenceStart = i + 1
	}
	return matches
}

// ---------------------------------------------------------------------------
// Detectors
// ---------------------------------------------------------------------------

func appendDetectorMatches(matches []foundMatch, chars []regexChar, flags regexputil.RegexFlags, allowEscape bool) []foundMatch {
	uvMode := flags.UV()

	// 1. surrogatePairWithoutUFlag — any uncombined high+low surrogate pair
	//    where neither char uses `\u{...}` (includes mixed raw+escaped pairs
	//    that stay separate even under u/v mode, matching ESLint).
	for i := 1; i < len(chars); i++ {
		prev, cur := &chars[i-1], &chars[i]
		if !detectorCharActive(prev, allowEscape) || !detectorCharActive(cur, allowEscape) {
			continue
		}
		if isSurrogatePair(prev.value, cur.value) && !prev.isUBrace && !cur.isUBrace {
			matches = append(matches, foundMatch{kind: "surrogatePairWithoutUFlag", srcStart: prev.srcStart, srcEnd: cur.srcEnd})
		}
	}
	// 2. surrogatePair (uv only, with at least one \u{...})
	if uvMode {
		for i := 1; i < len(chars); i++ {
			prev, cur := &chars[i-1], &chars[i]
			if !detectorCharActive(prev, allowEscape) || !detectorCharActive(cur, allowEscape) {
				continue
			}
			if isSurrogatePair(prev.value, cur.value) && (prev.isUBrace || cur.isUBrace) {
				matches = append(matches, foundMatch{kind: "surrogatePair", srcStart: prev.srcStart, srcEnd: cur.srcEnd})
			}
		}
	}
	// 3. combiningClass — combining char preceded by a non-combining char.
	//    Use unfiltered for the previous-char check (allowEscape semantics).
	for i := 1; i < len(chars); i++ {
		prev, cur := &chars[i-1], &chars[i]
		if !detectorCharActive(cur, allowEscape) {
			continue
		}
		if isCombiningCharacter(cur.value) && !isCombiningCharacter(prev.value) {
			matches = append(matches, foundMatch{kind: "combiningClass", srcStart: prev.srcStart, srcEnd: cur.srcEnd})
		}
	}
	// 4. emojiModifier
	for i := 1; i < len(chars); i++ {
		prev, cur := &chars[i-1], &chars[i]
		if !detectorCharActive(prev, allowEscape) || !detectorCharActive(cur, allowEscape) {
			continue
		}
		if isEmojiModifier(cur.value) && !isEmojiModifier(prev.value) {
			matches = append(matches, foundMatch{kind: "emojiModifier", srcStart: prev.srcStart, srcEnd: cur.srcEnd})
		}
	}
	// 5. regionalIndicatorSymbol — both adjacent chars are RIS.
	for i := 1; i < len(chars); i++ {
		prev, cur := &chars[i-1], &chars[i]
		if !detectorCharActive(prev, allowEscape) || !detectorCharActive(cur, allowEscape) {
			continue
		}
		if isRegionalIndicatorSymbol(cur.value) && isRegionalIndicatorSymbol(prev.value) {
			matches = append(matches, foundMatch{kind: "regionalIndicatorSymbol", srcStart: prev.srcStart, srcEnd: cur.srcEnd})
		}
	}
	// 6. zwj — character sequence joined by U+200D, possibly chained.
	seqStart, seqEnd := -1, -1
	for i := 1; i < len(chars)-1; i++ {
		prev, cur, next := &chars[i-1], &chars[i], &chars[i+1]
		if !detectorCharActive(prev, allowEscape) ||
			!detectorCharActive(cur, allowEscape) ||
			!detectorCharActive(next, allowEscape) {
			continue
		}
		if cur.value == 0x200D && prev.value != 0x200D && next.value != 0x200D {
			if seqStart >= 0 && seqEnd == prev.srcEnd {
				seqEnd = next.srcEnd
			} else {
				if seqStart >= 0 {
					matches = append(matches, foundMatch{kind: "zwj", srcStart: seqStart, srcEnd: seqEnd})
				}
				seqStart = prev.srcStart
				seqEnd = next.srcEnd
			}
		}
	}
	if seqStart >= 0 {
		matches = append(matches, foundMatch{kind: "zwj", srcStart: seqStart, srcEnd: seqEnd})
	}
	return matches
}

func detectorCharActive(char *regexChar, allowEscape bool) bool {
	return !allowEscape || !isAcceptableEscape(char)
}

// ---------------------------------------------------------------------------
// Predicates
// ---------------------------------------------------------------------------

func isSurrogatePair(hi, lo uint32) bool {
	return hi >= 0xD800 && hi <= 0xDBFF && lo >= 0xDC00 && lo <= 0xDFFF
}
func isSurrogateValue(v uint32) bool { return v >= 0xD800 && v <= 0xDFFF }
func isCombiningCharacter(cp uint32) bool {
	return cp <= 0x10FFFF && unicode.Is(unicode.M, rune(cp))
}
func isEmojiModifier(cp uint32) bool { return cp >= 0x1F3FB && cp <= 0x1F3FF }
func isRegionalIndicatorSymbol(cp uint32) bool {
	return cp >= 0x1F1E6 && cp <= 0x1F1FF
}

// isAcceptableEscape mirrors ESLint's checkForAcceptableEscape:
//
//	if (!charSource.startsWith("\\")) return false;
//	const match = /(?<=^\\+).$/su.exec(charSource);
//	return match?.[0] !== String.fromCodePoint(char.value);
//
// A backslash escape is acceptable under `allowEscape: true` unless it is an
// identity escape (`\`+ followed by a single character equal to the resolved
// value, including `\\` -> `\`, or an identity escape of a raw astral/surrogate
// character whose UTF-16 code unit matches `c.value`). A standalone `\` (from
// Annex B `\c` without a valid control letter) has length 1, so ESLint's
// lookbehind regex does not match and returns `true`.
func isAcceptableEscape(c *regexChar) bool {
	if c == nil || c.raw == "" || c.raw[0] != '\\' {
		return false
	}
	if len(c.raw) == 1 {
		return true
	}
	rest := strings.TrimLeft(c.raw, "\\")
	if rest == "" {
		return c.value != '\\'
	}
	r, size := ecmascript.DecodeStringRune(rest)
	if size != len(rest) {
		return true
	}
	if r > 0xFFFF && isSurrogateValue(c.value) {
		hi, lo := utf16.EncodeRune(r)
		return c.value != uint32(hi) && c.value != uint32(lo)
	}
	return uint32(r) != c.value
}

// ---------------------------------------------------------------------------
// Reporting
// ---------------------------------------------------------------------------

type uFlagValidityCheck struct {
	pattern     string
	ecmaVersion int
	checked     bool
	valid       bool
}

func (c *uFlagValidityCheck) isValid() bool {
	if !c.checked {
		c.valid = patternValidWithUFlag(c.pattern, c.ecmaVersion)
		c.checked = true
	}
	return c.valid
}

func emitMatch(ctx rule.RuleContext, m foundMatch, uFlagValid *uFlagValidityCheck, makeFixes func() []rule.RuleFix) {
	msg := rule.RuleMessage{Id: m.kind, Description: messageDescriptionFor(m.kind)}
	r := core.NewTextRange(m.srcStart, m.srcEnd)
	if m.kind != "surrogatePairWithoutUFlag" || makeFixes == nil {
		ctx.ReportRange(r, msg)
		return
	}
	ctx.ReportRangeWithDeferredSuggestions(r, msg, func() []rule.RuleSuggestion {
		if !uFlagValid.isValid() {
			return nil
		}
		fixes := makeFixes()
		if fixes == nil {
			return nil
		}
		return []rule.RuleSuggestion{{
			Message:  rule.RuleMessage{Id: "suggestUnicodeFlag", Description: "Add unicode 'u' flag to regex."},
			FixesArr: fixes,
		}}
	})
}

func messageDescriptionFor(kind string) string {
	switch kind {
	case "surrogatePairWithoutUFlag":
		return "Unexpected surrogate pair in character class. Use 'u' flag."
	case "surrogatePair":
		return "Unexpected surrogate pair in character class."
	case "combiningClass":
		return "Unexpected combined character in character class."
	case "emojiModifier":
		return "Unexpected modified Emoji in character class."
	case "regionalIndicatorSymbol":
		return "Unexpected national flag in character class."
	case "zwj":
		return "Unexpected joined character sequence in character class."
	}
	return ""
}

// patternValidWithUFlag reports whether adding the `u` flag would keep the
// pattern syntactically valid for the configured ECMAScript edition. Used to
// decide whether the `suggestUnicodeFlag` fix is safe to offer.
func patternValidWithUFlag(pattern string, ecmaVersion int) bool {
	return regexputil.IsValidRegexPatternForECMAVersion(pattern, regexputil.RegexFlags{Unicode: true}, ecmaVersion)
}

// ---------------------------------------------------------------------------
// Suggestion fix builders
// ---------------------------------------------------------------------------

func buildAddUFlagFixesForCall(sf *ast.SourceFile, _ *ast.Node, args *ast.NodeList, hasFlags bool) []rule.RuleFix {
	if !hasFlags {
		// Insert `, "u"` immediately after the last argument. This is safe
		// whether or not a trailing comma follows — ES2017+ allows trailing
		// commas in argument lists, so `Fn(a,)` → `Fn(a, "u",)` stays valid,
		// and `Fn(a)` → `Fn(a, "u")` is the canonical non-trailing form.
		lastArg := args.Nodes[len(args.Nodes)-1]
		lastArgEnd := utils.TrimNodeTextRange(sf, lastArg).End()
		return []rule.RuleFix{{
			Range: core.NewTextRange(lastArgEnd, lastArgEnd),
			Text:  `, "u"`,
		}}
	}

	flagsNode := ast.SkipParentheses(args.Nodes[1])
	if flagsNode == nil {
		return nil
	}
	if flagsNode.Kind != ast.KindStringLiteral && flagsNode.Kind != ast.KindNoSubstitutionTemplateLiteral {
		return nil
	}
	flagsRange := utils.TrimNodeTextRange(sf, flagsNode)
	insertAt := flagsRange.End() - 1
	return []rule.RuleFix{{
		Range: core.NewTextRange(insertAt, insertAt),
		Text:  "u",
	}}
}

func nodeRawText(sf *ast.SourceFile, n *ast.Node) string {
	r := utils.TrimNodeTextRange(sf, n)
	return sf.Text()[r.Pos():r.End()]
}
