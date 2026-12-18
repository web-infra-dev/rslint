package regexputil

import (
	"strings"
	"testing"
)

func TestCanMatchEmpty(t *testing.T) {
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
		{name: "negated empty class consumes one char", pattern: "[^]", flags: "g", want: false},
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

		// Backreferences and Annex B numeric escapes
		{name: "numeric backreference alternative", pattern: `(a)|\1`, flags: "g", want: true},
		{name: "multi-digit backreference", pattern: `(a)(b)(c)(d)(e)(f)(g)(h)(i)(j)|\10`, flags: "g", want: true},
		{name: "backreference after non-empty", pattern: `(a)\1`, flags: "g", want: false},
		{name: "named backreference alternative", pattern: `(?<x>a)|\k<x>`, flags: "g", want: true},
		{name: "legacy identity k escape without named group", pattern: `\k<x>`, flags: "g", want: false},
		{name: "legacy octal escape optional", pattern: `\10?`, flags: "g", want: true},
		{name: "legacy octal overflow splits digit", pattern: `\400?`, flags: "g", want: false},
		{name: "legacy nul octal optional", pattern: `\01?`, flags: "g", want: true},
		{name: "legacy bare control escape optional", pattern: `\c1?`, flags: "g", want: false},
		{name: "control letter escape optional", pattern: `\cA?`, flags: "g", want: true},

		// Surrogate pairs and astral characters
		{name: "raw astral optional non-u", pattern: "😀?", flags: "g", want: false},
		{name: "raw astral optional u", pattern: "😀?", flags: "gu", want: true},
		{name: "surrogate escape optional non-u", pattern: `\uD83D\uDE00?`, flags: "g", want: false},
		{name: "surrogate escape optional u", pattern: `\uD83D\uDE00?`, flags: "gu", want: true},

		// Unicode and UnicodeSets (v flag)
		{name: "unicode property escape u", pattern: `\p{L}+`, flags: "gu", want: false},
		{name: "unicode property escape v", pattern: `\p{L}+`, flags: "gv", want: false},
		{name: "v class string empty", pattern: `[\q{}]`, flags: "gv", want: true},
		{name: "v class string empty alt", pattern: `[\q{a|}]`, flags: "gv", want: true},
		{name: "v class string non-empty conservative", pattern: `[\q{a}]`, flags: "gv", want: true},
		{name: "v nested class subtraction with q", pattern: `[[\q{}]--[a]]`, flags: "gv", want: true},
		{name: "v nested class subtraction without q", pattern: `[[a-z]--[b]]`, flags: "gv", want: false},

		// ES2025 inline modifier groups
		{name: "inline modifier non-empty", pattern: "(?i:foo)", flags: "g", want: false},
		{name: "inline modifier negation non-empty", pattern: "(?-i:foo)", flags: "g", want: false},
		{name: "inline modifier empty", pattern: "(?i:)", flags: "g", want: true},
		{name: "inline modifier empty alternative", pattern: "(?i:foo|)", flags: "g", want: true},

		// Invalid patterns fail closed
		{name: "unclosed group", pattern: "(foo", flags: "g", want: true},
		{name: "unclosed class", pattern: "[abc", flags: "g", want: true},
		{name: "conflicting u and v flags", pattern: "foo", flags: "guv", want: true},
		{name: "dangling backslash", pattern: `foo\`, flags: "g", want: true},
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
