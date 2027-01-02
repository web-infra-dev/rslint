// cspell:ignore dgimsvy
package regexputil

import (
	"strings"
	"testing"

	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
)

func TestIsValidRegexFlags(t *testing.T) {
	tests := []struct {
		flags string
		want  bool
	}{
		{"", true},
		{"g", true},
		{"dgimsuy", true},
		{"dgimsvy", true},
		{"gg", false},
		{"uv", false},
		{"guv", false},
		{"z", false},
		{"G", false},
	}
	for _, tc := range tests {
		if got := IsValidRegexFlags(tc.flags); got != tc.want {
			t.Errorf("IsValidRegexFlags(%q) = %v, want %v", tc.flags, got, tc.want)
		}
	}
}

func TestCanMatchEmpty(t *testing.T) {
	highSurrogate := ecmascript.StringFromCodeUnits([]uint16{0xD83D})
	lowSurrogate := ecmascript.StringFromCodeUnits([]uint16{0xDE00})

	tests := []struct {
		name    string
		pattern string
		flags   string
		want    bool
	}{
		// Empty and assertion-only patterns
		{name: "empty pattern", pattern: "", flags: "g", want: true},
		{name: "empty non-capturing group", pattern: "(?:)", flags: "g", want: true},
		{name: "empty capturing group", pattern: "()", flags: "g", want: true},
		{name: "start anchor", pattern: "^", flags: "g", want: true},
		{name: "end anchor", pattern: "$", flags: "g", want: true},
		{name: "word boundary", pattern: `\b`, flags: "g", want: true},
		{name: "non-word boundary", pattern: `\B`, flags: "g", want: true},
		{name: "positive lookahead", pattern: "(?=foo)", flags: "g", want: true},
		{name: "negative lookahead", pattern: "(?!foo)", flags: "g", want: true},
		{name: "positive lookbehind", pattern: "(?<=foo)", flags: "g", want: true},
		{name: "negative lookbehind", pattern: "(?<!foo)", flags: "g", want: true},
		{name: "lookahead plus literal", pattern: "(?=foo)bar", flags: "g", want: false},
		{name: "lookbehind plus literal", pattern: "(?<=foo)bar", flags: "g", want: false},
		{name: "empty alternative right", pattern: "foo|", flags: "g", want: true},
		{name: "empty alternative left", pattern: "|foo", flags: "g", want: true},

		// Basic non-empty patterns
		{name: "plain literal", pattern: "foo", flags: "g", want: false},
		{name: "disjunction of non-empty", pattern: "foo|bar", flags: "g", want: false},
		{name: "character class plus", pattern: "[a-z]+", flags: "g", want: false},
		{name: "empty positive class matches nothing", pattern: "[]", flags: "g", want: false},
		{name: "optional empty positive class matches empty", pattern: "[]?", flags: "g", want: true},
		{name: "negated empty class consumes one char", pattern: "[^]", flags: "g", want: false},
		{name: "optional negated empty class matches empty", pattern: "[^]?", flags: "g", want: true},
		{name: "nested quantifier non-empty", pattern: "(a+)+b", flags: "g", want: false},
		{name: "dot", pattern: ".", flags: "g", want: false},
		{name: "digit escape", pattern: `\d`, flags: "g", want: false},

		// Quantifiers
		{name: "star quantifier", pattern: "a*", flags: "g", want: true},
		{name: "lazy star quantifier", pattern: "a*?", flags: "g", want: true},
		{name: "optional quantifier", pattern: "a?", flags: "g", want: true},
		{name: "lazy optional quantifier", pattern: "a??", flags: "g", want: true},
		{name: "plus quantifier", pattern: "a+", flags: "g", want: false},
		{name: "lazy plus quantifier", pattern: "a+?", flags: "g", want: false},
		{name: "zero exact brace quantifier", pattern: "a{0}", flags: "g", want: true},
		{name: "leading zero brace quantifier", pattern: "a{00}", flags: "g", want: true},
		{name: "zero min range quantifier", pattern: "a{0,3}", flags: "g", want: true},
		{name: "zero open range quantifier", pattern: "a{0,}", flags: "g", want: true},
		{name: "positive min range quantifier", pattern: "a{1,3}", flags: "g", want: false},
		{name: "positive open range quantifier", pattern: "a{2,}", flags: "g", want: false},
		{name: "optional group", pattern: "(?:foo)?", flags: "g", want: true},
		{name: "non-empty group with optional prefix", pattern: "(?:a|b?)c", flags: "g", want: false},
		{name: "literal brace in legacy mode", pattern: "a{,2}", flags: "g", want: false},
		{name: "literal brace word in legacy mode", pattern: "a{foo}", flags: "g", want: false},
		{name: "anchor plus literal brace in legacy mode", pattern: "^{,2}", flags: "g", want: false},
		{name: "anchor plus optional literal brace in legacy mode", pattern: "^{?", flags: "g", want: true},
		{name: "legacy quantified lookahead optional", pattern: "(?=a)?", flags: "g", want: true},
		{name: "legacy quantified lookahead zero", pattern: "(?=a){0}", flags: "g", want: true},
		{name: "legacy quantified negative lookahead star", pattern: "(?!a)*", flags: "g", want: true},
		{name: "unicode quantified lookahead invalid", pattern: "(?=a)?", flags: "gu", want: true},
		{name: "quantified lookbehind invalid", pattern: "(?<=a)?", flags: "g", want: true},
		{name: "quantified anchor invalid", pattern: "^?", flags: "g", want: true},
		{name: "quantified word boundary invalid", pattern: `\b?`, flags: "g", want: true},

		// Backreferences and Annex B numeric/identity escapes
		{name: "numeric backreference alternative", pattern: `(a)|\1`, flags: "g", want: true},
		{name: "multi-digit backreference", pattern: `(a)(b)(c)(d)(e)(f)(g)(h)(i)(j)|\10`, flags: "g", want: true},
		{name: "backreference after non-empty", pattern: `(a)\1`, flags: "g", want: false},
		{name: "out-of-range numeric escape is octal not backreference", pattern: `(a)|\2`, flags: "g", want: false},
		{name: "greedy decimal escape fallback splits digit", pattern: `(?=(a))\18?`, flags: "g", want: false},
		{name: "named backreference alternative", pattern: `(?<x>a)|\k<x>`, flags: "g", want: true},
		{name: "escaped named capture backreference", pattern: `(?<\u{61}>x)|\k<a>`, flags: "gu", want: true},
		{name: "duplicate named capture non-empty", pattern: `(?<a>x)|(?<a>y)`, flags: "g", want: false},
		{name: "duplicate named capture empty alt", pattern: `(?<a>x)|(?<a>)`, flags: "g", want: true},
		{name: "legacy identity k escape without named group", pattern: `\k<x>`, flags: "g", want: false},
		{name: "legacy identity k escape with empty class", pattern: `\k<[]>`, flags: "g", want: false},
		{name: "legacy identity k escape with inline modifier", pattern: `\k<(?i:a)>`, flags: "g", want: false},
		{name: "legacy identity k escape invalid quantifier fails closed", pattern: `\k<^?>`, flags: "g", want: true},
		{name: "legacy identity u brace quantifier", pattern: `\u{0}`, flags: "g", want: true},
		{name: "legacy identity p brace quantifier", pattern: `\p{0}`, flags: "g", want: true},
		{name: "legacy identity P brace quantifier", pattern: `\P{0}`, flags: "g", want: true},
		{name: "legacy identity q brace quantifier", pattern: `\q{0}`, flags: "g", want: true},
		{name: "legacy identity u optional", pattern: `\u?`, flags: "g", want: true},
		{name: "legacy identity x optional", pattern: `\x?`, flags: "g", want: true},
		{name: "legacy identity k optional", pattern: `\k?`, flags: "g", want: true},
		{name: "legacy nul optional", pattern: `\0?`, flags: "g", want: true},
		{name: "legacy 3-digit nul octal optional", pattern: `\000?`, flags: "g", want: true},
		{name: "legacy 4-digit nul octal splits digit", pattern: `\0000?`, flags: "g", want: false},
		{name: "legacy nul plus 8 splits digit", pattern: `\08?`, flags: "g", want: false},
		{name: "legacy non-octal 8 optional", pattern: `\8?`, flags: "g", want: true},
		{name: "legacy non-octal 80 splits digit", pattern: `\80?`, flags: "g", want: false},
		{name: "legacy octal escape optional", pattern: `\10?`, flags: "g", want: true},
		{name: "legacy octal overflow splits digit", pattern: `\400?`, flags: "g", want: false},
		{name: "legacy nul octal optional", pattern: `\01?`, flags: "g", want: true},
		{name: "legacy bare control escape optional", pattern: `\c1?`, flags: "g", want: false},
		{name: "legacy bare control escape question", pattern: `\c?`, flags: "g", want: false},
		{name: "control letter escape optional", pattern: `\cA?`, flags: "g", want: true},

		// Surrogate pairs, WTF-8 lone surrogates, and astral characters
		{name: "raw astral optional non-u", pattern: "😀?", flags: "g", want: false},
		{name: "raw astral optional u", pattern: "😀?", flags: "gu", want: true},
		{name: "escaped raw astral optional non-u", pattern: `\😀?`, flags: "g", want: false},
		{name: "surrogate escape optional non-u", pattern: `\uD83D\uDE00?`, flags: "g", want: false},
		{name: "surrogate escape optional u", pattern: `\uD83D\uDE00?`, flags: "gu", want: true},
		{name: "braced surrogate escapes stay separate in u", pattern: `\u{D83D}\u{DE00}?`, flags: "gu", want: false},
		{name: "WTF-8 lone high surrogate optional non-u", pattern: highSurrogate + "?", flags: "g", want: true},
		{name: "WTF-8 lone high surrogate optional u", pattern: highSurrogate + "?", flags: "gu", want: true},
		{name: "WTF-8 lone high surrogate optional v", pattern: highSurrogate + "?", flags: "gv", want: true},
		{name: "WTF-8 lone low surrogate star u", pattern: lowSurrogate + "*", flags: "gu", want: true},
		{name: "WTF-8 escaped lone high surrogate optional non-u", pattern: `\` + highSurrogate + "?", flags: "g", want: true},
		{name: "WTF-8 uncombined surrogate pair optional non-u", pattern: highSurrogate + lowSurrogate + "?", flags: "g", want: false},
		{name: "WTF-8 uncombined surrogate pair optional u", pattern: highSurrogate + lowSurrogate + "?", flags: "gu", want: true},
		{name: "WTF-8 uncombined surrogate pair optional v", pattern: highSurrogate + lowSurrogate + "?", flags: "gv", want: true},

		// Unicode and UnicodeSets (v flag)
		{name: "unicode property escape u", pattern: `\p{L}+`, flags: "gu", want: false},
		{name: "unicode property escape v", pattern: `\p{L}+`, flags: "gv", want: false},
		{name: "unicode property of strings v", pattern: `\p{Basic_Emoji}`, flags: "gv", want: false},
		{name: "v class string empty", pattern: `[\q{}]`, flags: "gv", want: true},
		{name: "v class string empty alt", pattern: `[\q{a|}]`, flags: "gv", want: true},
		{name: "v class string unicode escape with empty alt", pattern: `[\q{\u{61}|}]`, flags: "gv", want: true},
		{name: "v class string escaped brace with empty alt", pattern: `[\q{\}|}]`, flags: "gv", want: true},
		{name: "v class string non-empty conservative", pattern: `[\q{a}]`, flags: "gv", want: true},
		{name: "v escaped backslash before q literal", pattern: `[\\q\{\}]`, flags: "gv", want: false},
		{name: "v nested class subtraction with q", pattern: `[[\q{}]--[a]]`, flags: "gv", want: true},
		{name: "v nested class subtraction without q", pattern: `[[a-z]--[b]]`, flags: "gv", want: false},

		// ES2025 inline modifier groups
		{name: "inline modifier non-empty", pattern: "(?i:foo)", flags: "g", want: false},
		{name: "inline modifier non-empty u", pattern: "(?i:foo)", flags: "gu", want: false},
		{name: "inline modifier non-empty v", pattern: "(?i:foo)", flags: "gv", want: false},
		{name: "inline modifier trailing dash non-empty", pattern: "(?i-:foo)", flags: "g", want: false},
		{name: "inline modifier negation non-empty", pattern: "(?-i:foo)", flags: "g", want: false},
		{name: "inline modifier empty", pattern: "(?i:)", flags: "g", want: true},
		{name: "inline modifier negation empty", pattern: "(?-ims:)", flags: "gu", want: true},
		{name: "inline modifier empty alternative", pattern: "(?i:foo|)", flags: "g", want: true},
		{name: "inline modifier invalid duplicate fails closed", pattern: "(?i-i:foo)", flags: "g", want: true},
		{name: "inline modifier invalid bare dash fails closed", pattern: "(?-:foo)", flags: "g", want: true},

		// Invalid patterns fail closed
		{name: "unclosed group", pattern: "(foo", flags: "g", want: true},
		{name: "unclosed class", pattern: "[abc", flags: "g", want: true},
		{name: "conflicting u and v flags", pattern: "foo", flags: "guv", want: true},
		{name: "dangling backslash", pattern: `foo\`, flags: "g", want: true},
		{name: "out-of-order quantifier range fails closed", pattern: "a{1,0}", flags: "g", want: true},

		// Additional Annex B / quantifier / backref edge cases
		{name: "huge quantifier non-zero min in legacy mode does not overflow", pattern: "a{999999999999999999999}", flags: "g", want: false},
		{name: "huge out-of-order quantifier in legacy mode fails closed", pattern: "a{999999999999999999999,999999999999999999998}", flags: "g", want: true},
		{name: "huge quantifier non-zero min u does not overflow", pattern: "a{999999999999999999999}", flags: "gu", want: false},
		{name: "huge quantifier zero min", pattern: "a{0,999999999999999999999}", flags: "g", want: true},
		{name: "Annex B literal open brace with zero quantifier", pattern: "{{0}", flags: "g", want: true},
		{name: "Annex B literal close brace with zero quantifier", pattern: "}{0}", flags: "g", want: true},
		{name: "Annex B literal close bracket with zero quantifier", pattern: "]{0}", flags: "g", want: true},
		{name: "Annex B legacy k with empty alternation", pattern: `\k<|>?`, flags: "g", want: true},
		{name: "leading-zero octal is not backreference", pattern: `(a)|\01`, flags: "g", want: false},
		{name: "self backreference can match empty", pattern: `(\1)`, flags: "g", want: true},
		{name: "forward backreference with required atom", pattern: `(\1a)`, flags: "g", want: false},
		{name: "backreference to optional group can match empty", pattern: `(a)?\1`, flags: "g", want: true},
		{name: "bare control escape before underscore outside class", pattern: `\c_?`, flags: "g", want: false},
		{name: "control escape before underscore inside class", pattern: `[\c_]?`, flags: "g", want: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := CanMatchEmpty(tc.pattern, ParseRegexFlags(tc.flags))
			if got != tc.want {
				t.Errorf("CanMatchEmpty(%q, %q) = %v, want %v", tc.pattern, tc.flags, got, tc.want)
			}
		})
	}
}

func TestCanMatchEmptyDeepNesting(t *testing.T) {
	depth := 100
	pattern := strings.Repeat("(?:", depth) + "a" + strings.Repeat(")", depth)
	if CanMatchEmpty(pattern, RegexFlags{}) {
		t.Fatalf("expected deeply nested non-empty pattern to return false")
	}
	emptyPattern := strings.Repeat("(?:", depth) + strings.Repeat(")", depth)
	if !CanMatchEmpty(emptyPattern, RegexFlags{}) {
		t.Fatalf("expected deeply nested empty pattern to return true")
	}
}
