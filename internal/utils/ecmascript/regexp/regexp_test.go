package regexp

import (
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"
	"weak"

	"github.com/dlclark/regexp2"

	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
)

func TestNormalizeAnnexBEscapesForParser(t *testing.T) {
	tests := []struct {
		source  string
		want    string
		offsets []int
	}{
		{source: "abc", want: "abc"},
		{source: `\k<a>`, want: `\k<a>`},
		{
			source:  `\u{41}*\x00`,
			want:    `u{41}*\u0000`,
			offsets: []int{0, 2, 3, 4, 5, 6, 7, 7, 7, 7, 7, 7, 11},
		},
		{
			source:  `\01a`,
			want:    `\u0001a`,
			offsets: []int{0, 0, 0, 0, 0, 0, 3, 4},
		},
	}

	for _, test := range tests {
		t.Run(test.source, func(t *testing.T) {
			got, offsets := NormalizeAnnexBEscapesForParser(test.source)
			if got != test.want || !slices.Equal(offsets, test.offsets) {
				t.Fatalf("NormalizeAnnexBEscapesForParser(%q) = (%q, %v), want (%q, %v)", test.source, got, offsets, test.want, test.offsets)
			}
		})
	}
}

func TestCapturingGroupCount(t *testing.T) {
	for _, test := range []struct {
		source string
		count  int
		named  bool
	}{
		{source: `(?:a)(b)[(](?<name>c)`, count: 2, named: true},
		{source: `\((a)(?=b)`, count: 1},
	} {
		count, named := CapturingGroupCount(test.source)
		if count != test.count || named != test.named {
			t.Errorf("CapturingGroupCount(%q) = (%d, %v), want (%d, %v)", test.source, count, named, test.count, test.named)
		}
	}
}

// Every expectation below is what `new RegExp(source, flags).test(subject)`
// answers in JavaScript.
func TestTest(t *testing.T) {
	const (
		LS = "\u2028"
		PS = "\u2029"
	)

	tests := []struct {
		name    string
		source  string
		flags   string
		subject string
		want    bool
	}{
		// ---- `.` stops at every line terminator, not just `\n` ----
		{name: "dot vs LF", source: "^.$", subject: "\n"},
		{name: "dot vs CR", source: "^.$", subject: "\r"},
		{name: "dot vs LS", source: "^.$", subject: LS},
		{name: "dot vs PS", source: "^.$", subject: PS},
		{name: "dot vs letter", source: "^.$", subject: "a", want: true},
		{name: "dotAll vs LS", source: "^.$", flags: "s", subject: LS, want: true},
		{name: "dotAll vs LF", source: "^.$", flags: "s", subject: "\n", want: true},

		// ---- anchors without `m` mean the very ends ----
		{name: "end before trailing LF", source: "^a$", subject: "a\n"},
		{name: "start after leading LF", source: "^a$", subject: "\na"},
		{name: "exact", source: "^a$", subject: "a", want: true},

		// ---- anchors with `m` break on all four terminators ----
		{name: "m start after LF", source: "^b", flags: "m", subject: "a\nb", want: true},
		{name: "m start after CR", source: "^b", flags: "m", subject: "a\rb", want: true},
		{name: "m start after LS", source: "^b", flags: "m", subject: "a" + LS + "b", want: true},
		{name: "m start after PS", source: "^b", flags: "m", subject: "a" + PS + "b", want: true},
		{name: "m start mid-word", source: "^b", flags: "m", subject: "ab"},
		{name: "m end before CR", source: "a$", flags: "m", subject: "a\rb", want: true},
		{name: "m end before LS", source: "a$", flags: "m", subject: "a" + LS + "b", want: true},
		{name: "m end mid-word", source: "a$", flags: "m", subject: "ab"},

		// ---- `i` compares the way JavaScript compares ----
		{name: "i ascii", source: "^a$", flags: "i", subject: "A", want: true},
		{name: "i sigma final", source: "^\u03a3$", flags: "i", subject: "\u03c2", want: true},
		{name: "i sigma small", source: "^\u03a3$", flags: "i", subject: "\u03c3", want: true},
		// A character outside ASCII never folds into ASCII, so these do not
		// match — which is where Unicode folding gives the other answer.
		{name: "i kelvin sign", source: "^k$", flags: "i", subject: "\u212a"},
		{name: "i long s", source: "^s$", flags: "i", subject: "\u017f"},
		{name: "i eszett", source: "^\u00df$", flags: "i", subject: "\u1e9e"},
		{name: "i range covers case", source: "^[a-z]$", flags: "i", subject: "K", want: true},
		{name: "i range excludes kelvin", source: "^[a-z]$", flags: "i", subject: "\u212a"},
		{name: "i escaped range", source: `^[\u0041-\u005A]$`, flags: "i", subject: "k", want: true},
		{name: "i negated class", source: "^[^a]$", flags: "i", subject: "A"},
		{name: "i trailing dash class", source: "^[a-]$", flags: "i", subject: "A", want: true},
		{name: "i trailing dash literal", source: "^[a-]$", flags: "i", subject: "-", want: true},
		{name: "i unicode escape", source: `^\u0041$`, flags: "i", subject: "a", want: true},
		// A group name is not text, so widening must leave it alone.
		{name: "i named group", source: "^(?<n>a)$", flags: "i", subject: "A", want: true},
		{name: "i named backreference", source: `^(?<w>a)\k<w>$`, flags: "i", subject: "aA", want: true},
		{name: "i numbered backreference", source: `^(a)\1$`, flags: "i", subject: "Aa", want: true},
		{name: "mixed numeric first capture", source: `^(?<dir>src)/(.*)/\1$`, subject: "src/cli/src", want: true},
		{name: "mixed numeric second capture", source: `^(?<dir>src)/(.*)/\2$`, subject: "src/cli/cli", want: true},
		{name: "mixed numeric wrong order", source: `^(?<dir>src)/(.*)/\1$`, subject: "src/cli/cli"},
		{name: "nested mixed captures", source: `^(?<a>a(b))(?<c>c)(d)\1\2\3\4$`, subject: "abcdabbcd", want: true}, // cspell:ignore abcdabbcd
		{name: "mixed named backreference", source: `^(?<a>a)(b)\k<a>\2$`, subject: "abab", want: true},
		{name: "mixed forward reference", source: `^\1(?<a>a)(b)$`, subject: "ab", want: true},
		{name: "mixed optional reference", source: `^(?<a>a)?(b)\1$`, subject: "b", want: true},
		{name: "mixed class numeric escape", source: `^(?<a>a)(b)[\1]$`, subject: "ab\x01", want: true},
		{name: "mixed octal escape", source: `^(?<a>a)(b)\12$`, subject: "ab\n", want: true},
		{name: "mixed lookaround capture", source: `^(?=(?<a>a))(a)\1\2$`, subject: "aaa", want: true},

		// ---- `u` switches `i` to simple case folding, which has no rule
		// about ASCII, so every pair the plain `i` cases above keep apart
		// joins back up ----
		{name: "iu kelvin sign", source: "^k$", flags: "iu", subject: "\u212a", want: true},
		{name: "iu long s", source: "^s$", flags: "iu", subject: "\u017f", want: true},
		{name: "iu angstrom sign", source: "^\u00e5$", flags: "iu", subject: "\u212b", want: true},
		{name: "iu ohm sign", source: "^\u03c9$", flags: "iu", subject: "\u2126", want: true},
		{name: "iu eszett", source: "^\u00df$", flags: "iu", subject: "\u1e9e", want: true},
		// What both readings agree on stays put.
		{name: "iu ascii", source: "^k$", flags: "iu", subject: "K", want: true},
		{name: "iu sigma final", source: "^\u03a3$", flags: "iu", subject: "\u03c2", want: true},
		{name: "iu unicode escape", source: `^\u0041$`, flags: "iu", subject: "a", want: true},
		// A class is widened by the same reading as a literal.
		{name: "iu class covers kelvin", source: "^[k]$", flags: "iu", subject: "\u212a", want: true},
		{name: "iu range covers kelvin", source: "^[a-z]$", flags: "iu", subject: "\u212a", want: true},
		{name: "iu range covers long s", source: "^[a-z]$", flags: "iu", subject: "\u017f", want: true},
		// A negated class goes on negating whatever the widened class covers.
		{name: "iu negated class", source: "^[^a]$", flags: "iu", subject: "A"},
		{name: "iu negated class kelvin", source: "^[^k]$", flags: "iu", subject: "\u212a"},

		// ---- a property escape names a set the pattern cannot spell back, so
		// under `i` it is compared by regexp2 rather than widened. Its name is
		// part of the escape and must not be widened as text ----
		{name: "u property escape", source: `^\p{Ll}$`, flags: "u", subject: "a", want: true},
		{name: "u property escape is exact", source: `^\p{Ll}$`, flags: "u", subject: "A"},
		{name: "iu property escape", source: `^\p{Ll}$`, flags: "iu", subject: "A", want: true},
		{name: "iu property escape in class", source: `^[\p{Ll}]$`, flags: "iu", subject: "A", want: true},
		{name: "iu property escape beside a literal", source: `^[\p{Ll}x]$`, flags: "iu", subject: "X", want: true},
		{name: "iu property escape the other way", source: `^\p{Lu}$`, flags: "iu", subject: "a", want: true},

		// ---- `(?i-m:…)` turns a flag on or off over one group ----
		{name: "modifier group turns i on", source: "^(?i:a)$", subject: "A", want: true},
		{name: "modifier group ends at its close", source: "^(?i:a)b$", subject: "AB"},
		{name: "modifier group restores at its close", source: "^(?i:a)b$", subject: "Ab", want: true},
		{name: "modifier group turns i off", source: "^(?-i:b)$", flags: "i", subject: "B"},
		{name: "modifier group turns i off and matches", source: "^(?-i:b)$", flags: "i", subject: "b", want: true},
		{name: "modifier group nests", source: "^(?i:a(?-i:b)c)$", subject: "AbC", want: true},
		{name: "modifier group nests and holds", source: "^(?i:a(?-i:b)c)$", subject: "ABC"},
		{name: "modifier group turns s on", source: "^(?s:.)$", subject: "\n", want: true},
		{name: "modifier group turns s off", source: "^(?-s:.)$", flags: "s", subject: "\n"},
		{name: "modifier group turns m on", source: "(?m:^b)", subject: "a\nb", want: true},
		{name: "modifier group turns m off", source: "(?-m:^b)", flags: "m", subject: "a\nb"},
		{name: "modifier group takes both sides", source: "^(?i-m:a)$", flags: "m", subject: "A", want: true},
		{name: "modifier group takes an empty second side", source: "^(?i-:a)$", subject: "A", want: true},
		{name: "modifier group reaches a word boundary", source: `(?i:\b)`, flags: "u", subject: "\u017f", want: true},

		// ---- an escape that resolves to a character is written as that
		// character; passed through, .NET would read its own meaning ----
		{name: "identity A anchor", source: `\A`, flags: "", subject: "B"},
		{name: "identity A anchor matches A", source: `\A`, flags: "", subject: "A", want: true},
		{name: "identity alarm", source: `\a`, flags: "", subject: "a", want: true},
		{name: "identity escape char", source: `\e`, flags: "", subject: "e", want: true},
		{name: "identity in class", source: `[\a]`, flags: "", subject: "a", want: true},
		{name: "property escape without u", source: `[\p]`, flags: "", subject: "p", want: true},
		// Annex B: a `\c` no control letter follows is a backslash and a `c`.
		{name: "bare control escape in class", source: `[\c]`, flags: "", subject: "c", want: true},
		{name: "bare control escape in class takes backslash", source: `[\c]`, flags: "", subject: "\\", want: true},
		{name: "control escape still works", source: `\cA`, flags: "", subject: "\x01", want: true},
		// ---- a word boundary is ASCII, where .NET reads a Unicode word set ----
		{name: "boundary between two greek letters", source: `\b`, flags: "", subject: "\u03a3\u03c3"},
		{name: "boundary after a non-ascii letter", source: `\bfoo`, flags: "", subject: "\u00e9foo", want: true},
		{name: "non-boundary between greek letters", source: `\B`, flags: "", subject: "\u03a3\u03c3", want: true},
		{name: "boundary inside a word", source: `a\bb`, flags: "", subject: "ab"},
		{name: "underscore is a word character", source: `^_\b`, flags: "", subject: "_", want: true},
		// Under `u` and `i` the two characters that fold into ASCII join the set.
		{name: "long s is a word character under iu", source: `\b`, flags: "iu", subject: "\u017f", want: true},
		{name: "long s is not one otherwise", source: `\b`, flags: "", subject: "\u017f"},
		// ---- a sticky pattern anchors at lastIndex, which is 0 here ----
		{name: "sticky anchors at the start", source: `b`, flags: "y", subject: "ab"},
		{name: "sticky matches at the start", source: `b`, flags: "y", subject: "ba", want: true},
		{name: "sticky anchors every branch", source: `a|b`, flags: "y", subject: "ba", want: true},

		// ---- classes only JavaScript spells ----
		{name: "empty class never matches", source: "[]", subject: "a"},
		{name: "negated empty class", source: "^[^]$", subject: "\n", want: true},

		// ---- syntax RE2 cannot take at all ----
		{name: "lookahead", source: "^(?=.*b)a", subject: "ab", want: true},
		{name: "lookahead negative", source: "^(?!.*x)a", subject: "ab", want: true},
		{name: "lookbehind", source: "(?<=a)b", subject: "ab", want: true},
		{name: "backreference", source: `^(a)\1$`, subject: "aa", want: true},

		// ---- `\d` and `\w` stay ASCII, as they do without `u` ----
		{name: "digit vs arabic-indic", source: `^\d$`, subject: "\u0660"},
		{name: "word vs e-acute", source: `^\w$`, subject: "\u00e9"},
		// Under `u` and `i` together `\w` gains the two characters that fold
		// into it, the same two a word boundary gains.
		{name: "iu word vs kelvin sign", source: `^\w$`, flags: "iu", subject: "\u212a", want: true},
		{name: "iu word vs long s", source: `^\w$`, flags: "iu", subject: "\u017f", want: true},
		{name: "iu non-word vs kelvin sign", source: `^\W$`, flags: "iu", subject: "\u212a"},
		{name: "iu word class vs kelvin sign", source: `^[\w]$`, flags: "iu", subject: "\u212a", want: true},
		{name: "iu non-word class vs long s", source: `^[\W]$`, flags: "iu", subject: "\u017f"},
		{name: "iu non-word class vs a space", source: `^[\W]$`, flags: "iu", subject: " ", want: true},
		{name: "iu word class beside a literal", source: `^[\wx]$`, flags: "iu", subject: "\u212a", want: true},
		{name: "i word vs kelvin sign", source: `^\w$`, flags: "i", subject: "\u212a"},
		{name: "u word vs kelvin sign", source: `^\w$`, flags: "u", subject: "\u212a"},

		// ---- an escape is read whole, and only then widened ----
		{name: "i control escape", source: `^\cA$`, flags: "i", subject: "\x01", want: true},
		{name: "i control escape is not its letter", source: `^\cA$`, flags: "i", subject: "a"},
		{name: "i control escape in class", source: `^[\cA]$`, flags: "i", subject: "\x01", want: true},
		{name: "i control escape on a lowercase letter", source: `^\ca$`, flags: "i", subject: "\x01", want: true},
		// A class is the one place Annex B lets a digit or an underscore name
		// the control character.
		{name: "control escape on a digit in class", source: `^[\c1]$`, subject: "\x11", want: true},

		// ---- Annex B's legacy octal escapes, which `u` has no room for ----
		{name: "legacy octal of two digits", source: `^\07$`, subject: "\a", want: true},
		{name: "legacy octal of three", source: `^\077$`, subject: "?", want: true},
		{name: "legacy octal stops at three", source: `^\0777$`, subject: "?7", want: true},
		{name: "legacy octal past the third", source: `^\47$`, subject: "'", want: true},
		{name: "legacy octal in class", source: `^[\07]$`, subject: "\a", want: true},
		{name: "nul then a digit", source: `^\08$`, subject: "\x008", want: true},
		// A number no group answers to is an octal escape rather than a
		// backreference.
		{name: "octal where no group answers", source: `^\1$`, subject: "\x01", want: true},
		{name: "octal in class where a group does", source: `^(a)[\1]$`, subject: "a\x01", want: true},

		// ---- without `u`, an escape no hex digits complete is its letter ----
		{name: "i incomplete hex escape", source: `^\x$`, flags: "i", subject: "X", want: true},
		{name: "i incomplete unicode escape", source: `^\u$`, flags: "i", subject: "U", want: true},
		{name: "i incomplete hex escape in class", source: `^[\x]$`, flags: "i", subject: "X", want: true},
		{name: "i hex escape on no hex digits", source: `^\xZZ$`, flags: "i", subject: "XZZ", want: true},
		{name: "legacy k without named capturing groups", source: `^\k<x>$`, subject: "k<x>", want: true},
		{name: "i legacy k without named capturing groups", source: `^\k<x>$`, flags: "i", subject: "K<X>", want: true},

		// ---- inside a class `\b` is a backspace and `\B` is a letter ----
		{name: "i negated boundary in class", source: `^[\B]$`, flags: "i", subject: "b", want: true},
		{name: "backspace in class", source: `^[\b]$`, subject: "\b", want: true},
		{name: "backspace bounds a range", source: `^[\b-\r]$`, subject: "\n", want: true},

		// ---- a set escape bounds no range, so the `-` beside it is a `-` ----
		{name: "i set then dash", source: `^[\d-A]$`, flags: "i", subject: "a", want: true},
		{name: "i set then dash takes the dash", source: `^[\d-A]$`, flags: "i", subject: "-", want: true},
		{name: "i set then dash takes the set", source: `^[\d-A]$`, flags: "i", subject: "5", want: true},
		{name: "i dash then set", source: `^[A-\d]$`, flags: "i", subject: "a", want: true},
		{name: "i word set then dash", source: `^[\w-A]$`, flags: "i", subject: "a", want: true},
		{name: "i range is still a range", source: `^[A-C]$`, flags: "i", subject: "b", want: true},

		// ---- what a quantifier may follow ----
		{name: "quantified lookahead without u", source: `^(?=a)*a$`, subject: "a", want: true},
		{name: "brace that no bound closes", source: "^{", subject: "{", want: true},
		{name: "quantified escaped anchor", source: `^\^?a$`, subject: "a", want: true},
		{name: "anchor in a class", source: "^[$^]$", subject: "^", want: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			re, err := Compile(test.source, test.flags)
			if err != nil {
				t.Fatalf("Compile(%q, %q) = %v", test.source, test.flags, err)
			}
			if got := re.Test(test.subject); got != test.want {
				t.Errorf("/%s/%s.test(%q) = %v, want %v", test.source, test.flags, test.subject, got, test.want)
			}
		})
	}
}

func TestCompileRejects(t *testing.T) {
	tests := []struct {
		name   string
		source string
		flags  string
		is     error
	}{
		{name: "unknown flag", source: "a", flags: "q", is: ErrUnsupportedFlag},
		{name: "repeated flag", source: "a", flags: "ii", is: ErrUnsupportedFlag},
		{name: "v flag", source: "a", flags: "v", is: ErrUnsupportedFlag},
		// `(?i)` sets a flag in .NET and is a syntax error in JavaScript.
		// Taking it would give the pattern a meaning its author never wrote.
		{name: "inline flags", source: "(?i)a", is: ErrUnsupportedSyntax},
		{name: "atomic group", source: "(?>a)", is: ErrUnsupportedSyntax},
		// A modifier group names each of `i`, `m` and `s` once at most, over
		// both of its sides, and names at least one of them.
		{name: "modifier repeated", source: "(?ii:a)", is: ErrUnsupportedSyntax},
		{name: "modifier on both sides", source: "(?i-i:a)", is: ErrUnsupportedSyntax},
		{name: "modifier group naming none", source: "(?-:a)", is: ErrUnsupportedSyntax},
		{name: "modifier group naming a flag it cannot turn", source: "(?u:a)", is: ErrUnsupportedSyntax},

		// A quantifier has to have something to repeat, which has to be judged
		// before an assertion is lowered into syntax regexp2 reads otherwise.
		{name: "quantified start anchor", source: "^*", is: ErrUnsupportedSyntax},
		{name: "quantified end anchor", source: "$+", is: ErrUnsupportedSyntax},
		{name: "quantified boundary", source: `\b{1}`, is: ErrUnsupportedSyntax},
		{name: "quantified negated boundary", source: `\B?`, is: ErrUnsupportedSyntax},
		{name: "quantified anchor after an identity escape", source: `\p^?`, is: ErrUnsupportedSyntax},
		{name: "quantified lookbehind", source: `(?<=a)*`, is: ErrUnsupportedSyntax},
		{name: "quantified lookahead under u", source: `(?=a)*`, flags: "u", is: ErrUnsupportedSyntax},

		// `u` takes back what Annex B allows.
		{name: "u incomplete hex escape", source: `\x`, flags: "u", is: ErrUnsupportedSyntax},
		{name: "u incomplete unicode escape", source: `\u12`, flags: "u", is: ErrUnsupportedSyntax},
		{name: "u unicode escape naming no character", source: `\u{110000}`, flags: "u", is: ErrUnsupportedSyntax},
		{name: "u legacy octal", source: `\07`, flags: "u", is: ErrUnsupportedSyntax},
		{name: "u backreference no group answers", source: `\1`, flags: "u", is: ErrUnsupportedSyntax},
		{name: "u k without named capturing groups", source: `\k<x>`, flags: "u", is: ErrUnsupportedSyntax},
		{name: "u control escape naming nothing", source: `\c`, flags: "u", is: ErrUnsupportedSyntax},
		{name: "u identity escape", source: `\a`, flags: "u", is: ErrUnsupportedSyntax},
		{name: "u set at the end of a range", source: `[\d-A]`, flags: "u", is: ErrUnsupportedSyntax},
		{name: "range running backwards", source: "[b-a]", is: ErrUnsupportedSyntax},
		{name: "dash as the end of a range", source: "[}--]", is: ErrUnsupportedSyntax},
		{name: "legacy class escape property then dash range", source: `[\p{L}--[a-z]]`, is: ErrUnsupportedSyntax},
		{name: "class that no bracket closes", source: "[abc", is: ErrUnsupportedSyntax},
		{name: "backslash at the end", source: `a\`, is: ErrUnsupportedSyntax},
		{name: "duplicate capture names", source: `(?<a>x)|(?<a>y)`, is: ErrUnsupportedSyntax},
		{name: "backend numeric capture slot", source: `(?<3>a)(b)`, is: ErrUnsupportedSyntax},
		{name: "backend balancing capture", source: `(?<a>a)(?<b-a>b)`, is: ErrUnsupportedSyntax},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := Compile(test.source, test.flags)
			if !errors.Is(err, test.is) {
				t.Errorf("Compile(%q, %q) error = %v, want %v", test.source, test.flags, err, test.is)
			}
		})
	}
}

func TestDashAsRangeEndpointAcceptsValidClasses(t *testing.T) {
	for _, source := range []string{`[--a]`, `[a-]`, `[-a]`, `[--]`, `[a-\d]`} {
		if _, err := Compile(source, ""); err != nil {
			t.Errorf("Compile(%q) error = %v, want none", source, err)
		}
	}
}

func TestAccessorsKeepTheWrittenForm(t *testing.T) {
	re := MustCompile("^a.b$", "im")
	if re.Source() != "^a.b$" {
		t.Errorf("Source() = %q, want the pattern as written", re.Source())
	}
	if re.Flags() != "im" {
		t.Errorf("Flags() = %q, want %q", re.Flags(), "im")
	}
	if re.String() != "/^a.b$/im" {
		t.Errorf("String() = %q, want %q", re.String(), "/^a.b$/im")
	}
}

// TestMatchingIsBounded covers the bound on how long one subject may spend in
// one pattern. A pattern a user wrote can backtrack exponentially, so this
// reads the bound off the compiled pattern rather than handing it one that
// needs it — running the pathological case to watch it stop costs a core for
// as long as the bound allows, every time the suite runs.
func TestMatchingIsBounded(t *testing.T) {
	if MatchTimeout <= 0 {
		t.Fatalf("MatchTimeout = %s, want a finite bound", MatchTimeout)
	}
	for _, source := range []string{"(a|aa)+$", "^a$", "[a-z]+", `(?<n>x)\k<n>`} {
		re := MustCompile(source, "")
		if got := re.Unwrap().MatchTimeout; got != MatchTimeout {
			t.Errorf("%q compiled with MatchTimeout %s, want %s", source, got, MatchTimeout)
		}
	}
}

// TestOrTimeoutFailsOpen covers the answer a caller wants where a no is what
// produces a report. The bound is pulled in rather than waited out, so the
// pathological pattern stops at the first check rather than costing a core for
// a second.
func TestTestOrTimeoutFailsOpen(t *testing.T) {
	re := MustCompile(`^(?:(a+)+b|a+)$`, "")
	re.Unwrap().MatchTimeout = time.Nanosecond
	subject := strings.Repeat("a", 200)

	if re.Test(subject) {
		t.Fatal("the match settled inside the bound, so there is nothing to fail open on")
	}
	if !re.TestOrTimeout(subject) {
		t.Error("TestOrTimeout read a bound match as no match, which is what turns a skipped report into a false positive")
	}
}

// cspell:ignore FFFD DFFF
func TestTestRunes(t *testing.T) {
	tests := []struct {
		name    string
		source  string
		flags   string
		subject []rune
		want    bool
	}{
		{name: "lone surrogate does not match U+FFFD", source: `\uFFFD`, subject: []rune{0xD83D}, want: false},
		{name: "lone surrogate matches single dot", source: `^.$`, subject: []rune{0xD83D}, want: true},
		{name: "lone surrogate matches exact escape", source: `^\uD83D$`, subject: []rune{0xD83D}, want: true},
		{name: "lone surrogate matches surrogate range", source: `^[\uD800-\uDFFF]$`, subject: []rune{0xD83D}, want: true},
		{name: "embedded lone surrogate matches", source: `^a\uD83Db$`, subject: []rune{'a', 0xD83D, 'b'}, want: true},
		{name: "embedded lone surrogate does not match U+FFFD", source: `\uFFFD`, subject: []rune{'a', 0xD83D, 'b'}, want: false},
		{name: "real U+FFFD matches", source: `^\uFFFD$`, subject: []rune{0xFFFD}, want: true},
		{name: "u flag lone surrogate exact", source: `^\uD83D$`, flags: "u", subject: []rune{0xD83D}, want: true},
		{name: "u flag lone surrogate braced", source: `^\u{D83D}$`, flags: "u", subject: []rune{0xD83D}, want: true},
		{name: "u flag lone surrogate dot", source: `^.$`, flags: "u", subject: []rune{0xD83D}, want: true},
		{name: "i flag with lone surrogate", source: `^a\uD83Db$`, flags: "i", subject: []rune{'A', 0xD83D, 'B'}, want: true},
		{name: "s flag with lone surrogate", source: `^.\uD83D.$`, flags: "s", subject: []rune{'\n', 0xD83D, '\r'}, want: true},
		{name: "mixed astral and lone surrogate", source: `^😀\uD83D$`, subject: []rune{0x1F600, 0xD83D}, want: true},
		{name: "u flag mixed astral and lone surrogate", source: `^\u{1F600}\uD83D$`, flags: "u", subject: []rune{0x1F600, 0xD83D}, want: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			re, err := Compile(test.source, test.flags)
			if err != nil {
				t.Fatalf("Compile(%q, %q) = %v", test.source, test.flags, err)
			}
			if got := re.TestRunes(test.subject); got != test.want {
				t.Errorf("/%s/%s.TestRunes(%U) = %v, want %v", test.source, test.flags, test.subject, got, test.want)
			}
		})
	}
	var nilRE *RegExp
	if nilRE.TestRunes([]rune{'a'}) {
		t.Error("nil RegExp.TestRunes matched")
	}
}

func TestTestRunesWithErr(t *testing.T) {
	re := MustCompile(`^a\uD83Db$`, "i")
	matched, err := re.TestRunesWithErr([]rune{'A', 0xD83D, 'B'})
	if err != nil || !matched {
		t.Fatalf("TestRunesWithErr(match) = (%v, %v), want (true, nil)", matched, err)
	}
	matched, err = re.TestRunesWithErr([]rune{'A', 0xFFFD, 'B'})
	if err != nil || matched {
		t.Fatalf("TestRunesWithErr(mismatch) = (%v, %v), want (false, nil)", matched, err)
	}

	// Nil and zero handles return (false, nil) safely.
	for _, empty := range []*RegExp{nil, {}} {
		if matched, err := empty.TestRunesWithErr([]rune{'a'}); matched || err != nil {
			t.Fatalf("empty TestRunesWithErr = (%v, %v), want (false, nil)", matched, err)
		}
	}

	// Unwrapped handle propagates MatchTimeout error.
	pathological := MustCompile(`^(?:(a+)+b|a+)$`, "")
	pathological.Unwrap().MatchTimeout = time.Nanosecond
	subject := []rune(strings.Repeat("a", 200))
	if matched, err := pathological.TestRunesWithErr(subject); matched || err == nil {
		t.Fatalf("timed out unwrapped TestRunesWithErr = (%v, %v), want (false, non-nil err)", matched, err)
	}

	// Pooled handle propagates MatchTimeout error and discards the timed-out backend.
	rewritten, options, captures, timedBackend, compileErr := compileBackend(`^(?:(a+)+b|a+)$`, "", false)
	if compileErr != nil {
		t.Fatal(compileErr)
	}
	timedBackend.MatchTimeout = time.Nanosecond
	pooledPattern := &compiledPattern{
		key:       patternKey{source: `^(?:(a+)+b|a+)$`},
		rewritten: rewritten,
		options:   options,
		captures:  captures,
	}
	pooledPattern.backends.Put(timedBackend)
	pooledRE := &RegExp{pattern: pooledPattern}
	if matched, err := pooledRE.TestRunesWithErr(subject); matched || err == nil {
		t.Fatalf("timed out pooled TestRunesWithErr = (%v, %v), want (false, non-nil err)", matched, err)
	}
	// A subsequent borrow must receive a fresh backend with MatchTimeout (not the discarded timedBackend).
	fresh, isPooled := pooledRE.borrow()
	if !isPooled || fresh == timedBackend || fresh.MatchTimeout != MatchTimeout {
		t.Fatalf("timed-out backend was not discarded from pool: pooled=%v same=%v timeout=%s",
			isPooled, fresh == timedBackend, fresh.MatchTimeout)
	}
	pooledPattern.backends.Put(fresh)

	// Concurrent pooled TestRunesWithErr calls must stay race-free.
	shared := MustCompile(`^(?:foo|bar)-\d+$`, "")
	var wg sync.WaitGroup
	for worker := range 16 {
		wg.Go(func() {
			yes := []rune(fmt.Sprintf("foo-%d", worker))
			no := []rune(fmt.Sprintf("baz-%d", worker))
			for range 50 {
				if ok, err := shared.TestRunesWithErr(yes); err != nil || !ok {
					t.Errorf("concurrent TestRunesWithErr(yes) = (%v, %v)", ok, err)
				}
				if ok, err := shared.TestRunesWithErr(no); err != nil || ok {
					t.Errorf("concurrent TestRunesWithErr(no) = (%v, %v)", ok, err)
				}
			}
		})
	}
	wg.Wait()
}

func TestNilIsSafe(t *testing.T) {
	var re *RegExp
	if re.Test("anything") {
		t.Error("a nil RegExp matched")
	}
	if re.Unwrap() != nil {
		t.Error("a nil RegExp unwrapped to something")
	}
	for _, re := range []*RegExp{nil, {}} {
		if got, err := re.ReplaceFirst("input", "replacement"); got != "input" || err != nil {
			t.Errorf("nil/zero RegExp.ReplaceFirst = %q, %v", got, err)
		}
	}
}

func TestReplaceFirst(t *testing.T) {
	// Expectations are from JavaScript String#replace with a non-global RegExp.
	for _, test := range []struct{ source, input, replacement, want string }{
		{`^src/(.+)$`, "src/bin/test.js", "$1", "bin/test.js"},
		{`a`, "aaa", "b", "baa"},
		{`z`, "abc", "x", "abc"},
		{`b`, "abc", "$$:$&:$`:$'", "a$:b:a:cc"},
		{`(a)(b)?`, "a", "$2-$1-$3-$0-$_-$+-${1}", "-a-$3-$0-$_-$+-${1}"},
		{`(a)`, "a", "$12:$01:$00:$99", "a2:a:$00:$99"},
		{`(?<name>a)`, "a", "$<name>:$<missing>:$<name", "a::$<name"},
		{`(?<name>a)(b)`, "ab", "$1:$2:$<name>", "a:b:a"},
		{`(?<dir>src)/(.*)`, "src/cli.js", "$1/$2", "src/cli.js"},
		{`(a)(?<name>b)(c)`, "abc", "$1:$2:$3:$<name>", "a:b:c:b"},
		{`(?<a>a(b))(?<c>c)(d)`, "abcd", "$1:$2:$3:$4", "ab:b:c:d"},
		{`(?<a>a)?(b)`, "b", "$1:$2:$<a>", ":b:"},
		{`(?<a>a)|(b)`, "b", "$1:$2:$<a>", ":b:"},
		{`(?<a>a)`, "a", "$<0>:$<1>:$<>:$<a>", ":::a"},
		{`(?<__proto__>a)(b)`, "ab", "$<__proto__>:$1:$2", "a:a:b"},
		{`(a)`, "a", "$<name>", "$<name>"},
		{`b`, "😀b中文", "$&$", "😀b$中文"},
		{`(中文)`, "😀中文尾", "$1:$`:$'", "😀中文:😀:尾尾"},
		{`^`, "abc", "$", "$abc"},
		{`$`, "中文", "$`", "中文中文"},
		{`(?<=src/)(.+)`, "src/cli.js", "dist/$1", "src/dist/cli.js"},
		{`(?<=(?<dir>src)/)(.*)`, "src/cli.js", "$1:$2", "src/src:cli.js"},
		{`(?<a>a)(b)\1`, "aba", "$1:$2", "a:b"},
		{``, "", "$&:$1", ":$1"},
	} {
		t.Run(test.source+"/"+test.replacement, func(t *testing.T) {
			re := MustCompile(test.source, "")
			got, err := re.ReplaceFirst(test.input, test.replacement)
			if err != nil || got != test.want {
				t.Errorf("ReplaceFirst(%q, %q) = %q, %v; want %q", test.input, test.replacement, got, err, test.want)
			}
		})
	}
	// The method always replaces once, even if the compiled pattern accepts g.
	if got, err := MustCompile("a", "g").ReplaceFirst("aaa", "b"); err != nil || got != "baa" {
		t.Errorf("global ReplaceFirst = %q, %v", got, err)
	}
	// Ten or more captures disambiguate $12 and retain $100's final zero.
	if got, err := MustCompile(strings.Repeat("(a)", 12), "").ReplaceFirst(strings.Repeat("a", 12), "$12:$100"); err != nil || got != "a:a0" {
		t.Errorf("two-digit ReplaceFirst = %q, %v", got, err)
	}
}

func TestReplaceFirstTimeout(t *testing.T) {
	re := MustCompile(`^(a+)+b$`, "")
	re.Unwrap().MatchTimeout = time.Nanosecond
	input := strings.Repeat("a", 200)
	if got, err := re.ReplaceFirst(input, "changed"); err == nil || got != input {
		t.Errorf("timed out ReplaceFirst = %q, %v; want unchanged input and error", got, err)
	}
}

func TestReplaceFirstConcurrent(t *testing.T) {
	re := MustCompile(`(?<dir>src)/(.*)`, "")
	var workers sync.WaitGroup
	for range 16 {
		workers.Go(func() {
			for range 50 {
				got, err := re.ReplaceFirst("src/cli.js", "$2:$<dir>:$1")
				if err != nil || got != "cli.js:src:src" || !re.Test("src/cli.js") {
					t.Errorf("shared regexp returned %q, %v", got, err)
				}
			}
		})
	}
	workers.Wait()
}

func TestCompileHandlesAreIndependent(t *testing.T) {
	first := MustCompile(`^original$`, "i")
	second := MustCompile(`^original$`, "i")
	backend := first.Unwrap()
	backend.MatchTimeout = time.Nanosecond
	if second.Unwrap().MatchTimeout != MatchTimeout {
		t.Fatal("changing one handle's timeout affected another")
	}
	if err := backend.UnmarshalText([]byte(`^modified$`)); err != nil {
		t.Fatal(err)
	}
	if first.Unwrap() != backend || !first.Test("modified") || first.Test("ORIGINAL") {
		t.Fatal("Unwrap mutations did not persist on the original handle")
	}
	for _, re := range []*RegExp{second, MustCompile(`^original$`, "i")} {
		if !re.Test("ORIGINAL") || re.Test("modified") {
			t.Fatal("Unwrap mutations escaped to another compilation")
		}
		if got, err := re.ReplaceFirst("ORIGINAL", "replaced"); err != nil || got != "replaced" {
			t.Fatalf("independent replacement = %q, %v", got, err)
		}
	}
	if first.Source() != `^original$` || first.Flags() != "i" {
		t.Fatal("Unwrap changed the written form")
	}
}

func TestCompileConcurrentHandles(t *testing.T) {
	const source = `^(?<prefix>worker)-(\d+)$`
	shared := MustCompile(source, "")
	var workers sync.WaitGroup
	for worker := range 24 {
		workers.Go(func() {
			re := MustCompile(source, "")
			input := fmt.Sprintf("worker-%d", worker)
			want := fmt.Sprintf("%d:worker:worker", worker)
			for i := range 50 {
				if !re.Test(input) || re.Test("unrelated") || !shared.Test(input) {
					t.Error("concurrent test disagreed")
				}
				if got, err := re.ReplaceFirst(input, "$2:$1:$<prefix>"); got != want || err != nil {
					t.Errorf("concurrent replacement = %q, %v; want %q", got, err, want)
				}
				if i == 25 {
					// Pin both private and shared handles while other matches run.
					sharedBackend, privateBackend := shared.Unwrap(), re.Unwrap()
					if sharedBackend != shared.Unwrap() || privateBackend != re.Unwrap() {
						t.Error("concurrent Unwrap returned different backends")
					}
				}
			}
		})
	}
	workers.Wait()
}

func TestPatternCacheConcurrentMisses(t *testing.T) {
	var cache patternCache
	start := make(chan struct{})
	var workers sync.WaitGroup
	for range 24 {
		workers.Go(func() {
			<-start
			for range 20 {
				pattern, err := cache.compile(patternKey{source: `^(?<name>cold)-\1$`, flags: "i"})
				if err != nil {
					t.Error(err)
					return
				}
				re := &RegExp{pattern: pattern}
				if got, err := re.ReplaceFirst("COLD-COLD", "$1:$<name>"); err != nil || got != "COLD:COLD" {
					t.Errorf("cold concurrent replacement = %q, %v", got, err)
				}
			}
		})
	}
	close(start)
	workers.Wait()
}

func TestPatternCacheEvictionAndCollection(t *testing.T) {
	var cache patternCache
	key := patternKey{source: `(?<name>retain)(ed)`, flags: "i"}
	pattern, err := cache.compile(key)
	if err != nil {
		t.Fatal(err)
	}
	hotKey := patternKey{source: `^hot_promoted$`, flags: ""}
	hotPattern, err := cache.compile(hotKey)
	if err != nil {
		t.Fatal(err)
	}
	re := &RegExp{pattern: pattern}
	// Insert past two generations so cold entries evict while promoted hot entries survive.
	for i := range patternCacheMaxPerGen*2 + 1 {
		if _, err := cache.compile(patternKey{source: fmt.Sprintf("pattern%d", i)}); err != nil {
			t.Fatal(err)
		}
		if i%128 == 0 {
			got, err := cache.compile(hotKey)
			if err != nil || got != hotPattern {
				t.Fatalf("hot pattern was not retained across rotation at i=%d: err=%v", i, err)
			}
		}
	}
	if n := cache.rotating().Len(); n > 2*patternCacheMaxPerGen {
		t.Fatalf("cache capacity was not enforced: Len() = %d > %d", n, 2*patternCacheMaxPerGen)
	}
	if _, ok := cache.rotating().Peek(key); ok {
		t.Fatal("old cold pattern was not evicted after two rotations")
	}
	if got, ok := cache.rotating().Peek(hotKey); !ok || got.pattern != hotPattern {
		t.Fatal("promoted hot pattern did not survive rotation")
	}
	// Pools may discard all idle backends; recreation must keep JS captures,
	// flags and timeout semantics, and eviction must not invalidate live handles.
	runtime.GC()
	runtime.GC()
	if !re.Test("RETAINED") || re.Unwrap().MatchTimeout != MatchTimeout {
		t.Fatal("live handle lost its matching semantics after eviction/GC")
	}
	if got, err := re.ReplaceFirst("RETAINED", "$2:$<name>:$1"); err != nil || got != "ED:RETAIN:RETAIN" {
		t.Fatalf("replacement after eviction/GC = %q, %v", got, err)
	}
}

func TestPatternCachePromotionDoesNotRetainLookupBuffer(t *testing.T) {
	var cache patternCache
	const targetSource = `^promotion_sentinel_regex$`
	const targetFlags = "i"
	orig, err := cache.compile(patternKey{source: targetSource, flags: targetFlags})
	if err != nil {
		t.Fatal(err)
	}
	// Rotate target into previous generation.
	for i := range patternCacheMaxPerGen {
		if _, err := cache.compile(patternKey{source: fmt.Sprintf(`^rot_%d$`, i)}); err != nil {
			t.Fatal(err)
		}
	}

	// Promote target using source/flags sliced from a 1 MiB buffer.
	weakBuf := func() weak.Pointer[byte] {
		bigBuf := make([]byte, 1<<20)
		copy(bigBuf, targetSource)
		copy(bigBuf[len(targetSource):], targetFlags)
		lookupSource := unsafe.String(&bigBuf[0], len(targetSource))
		lookupFlags := unsafe.String(&bigBuf[len(targetSource)], len(targetFlags))
		got, err := cache.compile(patternKey{source: lookupSource, flags: lookupFlags})
		if err != nil || got != orig {
			t.Fatalf("promoted pattern mismatch: got=%p orig=%p err=%v", got, orig, err)
		}
		return weak.Make(&bigBuf[0])
	}()

	for range 20 {
		runtime.GC()
		if weakBuf.Value() == nil {
			break
		}
	}
	if weakBuf.Value() != nil {
		t.Fatal("promoting regexp cache entry retained caller's 1 MiB lookup buffer")
	}
}

func TestPatternCacheAdmissionAndErrors(t *testing.T) {
	var cache patternCache
	for _, key := range []patternKey{
		{source: strings.Repeat("a", maxCachedSourceBytes+1)},
		{source: strings.Repeat(".", maxCachedSourceBytes)},
	} {
		if _, err := cache.compile(key); err != nil {
			t.Fatal(err)
		}
		if cache.rotating().Len() != 0 {
			t.Fatal("oversized source or rewrite was retained")
		}
	}
	for _, key := range []patternKey{
		{source: `ok`, flags: "ii"},
		{source: `ok`, flags: "v"},
		{source: `(?<0>a)`},
		{source: `(`, flags: "i"},
	} {
		_, cold := cache.compile(key)
		_, warm := cache.compile(key)
		if cold == nil || warm == nil || cold.Error() != warm.Error() ||
			errors.Is(cold, ErrUnsupportedFlag) != errors.Is(warm, ErrUnsupportedFlag) ||
			errors.Is(cold, ErrUnsupportedSyntax) != errors.Is(warm, ErrUnsupportedSyntax) {
			t.Fatalf("compile error changed for %+v: %v -> %v", key, cold, warm)
		}
	}
	for _, flags := range []string{"", "i", "ig", "gi"} {
		pattern, err := cache.compile(patternKey{source: "a", flags: flags})
		if err != nil {
			t.Fatal(err)
		}
		re := &RegExp{pattern: pattern}
		if re.Flags() != flags || re.Test("A") != strings.Contains(flags, "i") {
			t.Fatalf("flags were conflated: %q", flags)
		}
	}
}

func TestCaseCloseClass(t *testing.T) {
	tests := []struct {
		body       string
		unicode    bool
		wantPrefix string
		wantExtras string
	}{
		// Negated classes with a leading literal hyphen must not read `^-<ch>` as a range.
		{body: "^- a", unicode: false, wantPrefix: "^- a", wantExtras: "A"},
		{body: "^-z", unicode: false, wantPrefix: "^-z", wantExtras: "Z"},
		{body: "^a-", unicode: false, wantPrefix: `^a\-`, wantExtras: "A"},
		{body: "^-", unicode: false, wantPrefix: "^-", wantExtras: ""},
		{body: "^", unicode: false, wantPrefix: "^", wantExtras: ""},
		// A second `^` after negation is a literal member and can bound a range.
		{body: "^^a", unicode: false, wantPrefix: "^^a", wantExtras: "A"},
		{body: `^\^a`, unicode: false, wantPrefix: `^\^a`, wantExtras: "A"},
		{body: `\^a`, unicode: false, wantPrefix: `\^a`, wantExtras: "A"},
		{body: `^\]a\-z`, unicode: false, wantPrefix: `^\]a\-z`, wantExtras: "AZ"},
	}
	for _, tt := range tests {
		got := CaseCloseClass(tt.body, tt.unicode)
		if !strings.HasPrefix(got, tt.wantPrefix) {
			t.Errorf("CaseCloseClass(%q, %v) = %q, want prefix %q", tt.body, tt.unicode, got, tt.wantPrefix)
			continue
		}
		gotExtras := []rune(got[len(tt.wantPrefix):])
		slices.Sort(gotExtras)
		if string(gotExtras) != tt.wantExtras {
			t.Errorf("CaseCloseClass(%q, %v) extras = %q (full %q), want %q", tt.body, tt.unicode, string(gotExtras), got, tt.wantExtras)
		}
	}
}

func FuzzCompileAndReplace(f *testing.F) {
	for _, source := range []string{`(?<a>a)(b)\1`, `(?<3>a)(b)`, `(?<0>a)`, `(?<a>a)(?<b-a>b)`, `(?<x>a)|(?<x>b)`, `\((a)[()]`, `(?<=a)(b)`} {
		f.Add(source, "ab", "$1:$2:$<a>:$<0>:$99")
	}
	f.Fuzz(func(t *testing.T, source, input, replacement string) {
		if len(source) > 128 || len(input) > 128 || len(replacement) > 128 {
			return
		}
		re, err := Compile(source, "")
		if err != nil {
			return
		}
		re.Unwrap().MatchTimeout = time.Millisecond
		if got, err := re.ReplaceFirst(input, replacement); err != nil && got != input {
			t.Fatalf("failed replacement changed input: %q -> %q", input, got)
		}
	})
}

func BenchmarkReplaceFirst(b *testing.B) {
	for _, test := range []struct{ name, source, replacement string }{
		{"plain", `^src/(.*)\.ts$`, "dist/$1.js"},
		{"mixed", `(?<dir>src)/(.*)`, "$1/$2"},
		{"named", `(?<dir>src)/(?<file>.*)`, "$<dir>/$<file>"},
		{"no_match", `^lib/(.*)`, "dist/$1"},
	} {
		b.Run(test.name, func(b *testing.B) {
			re := MustCompile(test.source, "")
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				if _, err := re.ReplaceFirst("src/cli.ts", test.replacement); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkRegExp(b *testing.B) {
	for _, test := range []struct{ name, source, input string }{
		{"plain", `^src/(.*)\.ts$`, "src/cli.ts"},
		{"named", `^(?<dir>src)/(?<file>.*)\.ts$`, "src/cli.ts"},
		{"mixed", `^(?<dir>src)/(.*)\.ts$`, "src/cli.ts"},
		{"backreference", `^(?<dir>src)/(.*)/\1$`, "src/cli/src"},
	} {
		b.Run(test.name, func(b *testing.B) {
			b.Run("compile", func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					if _, err := Compile(test.source, ""); err != nil {
						b.Fatal(err)
					}
				}
			})
			b.Run("test", func(b *testing.B) {
				re := MustCompile(test.source, "")
				b.ReportAllocs()
				b.ResetTimer()
				for b.Loop() {
					re.Test(test.input)
				}
			})
		})
	}
}

func BenchmarkRegExpParallel(b *testing.B) {
	const source = `^(?!legacy_)[A-Za-z_$][A-Za-z0-9_$]*$`
	for _, compile := range []bool{false, true} {
		b.Run(fmt.Sprintf("compile_%t", compile), func(b *testing.B) {
			re := MustCompile(source, "")
			b.ReportAllocs()
			b.RunParallel(func(pb *testing.PB) {
				for pb.Next() {
					current := re
					if compile {
						current = MustCompile(source, "")
					}
					for range 8 {
						if !current.Test("identifier") || current.Test("legacy_identifier") {
							b.Error("unexpected match")
						}
					}
				}
			})
		})
	}
}

func BenchmarkRegExpDistinctPatterns(b *testing.B) {
	b.ReportAllocs()
	for i := 0; b.Loop(); i++ {
		re := MustCompile(fmt.Sprintf(`^pattern%d$`, i), "")
		if !re.Test(fmt.Sprintf("pattern%d", i)) {
			b.Fatal("unexpected match")
		}
	}
}

func TestValidateMatchesCompileAndDoesNotEvictCache(t *testing.T) {
	sentinelKey := patternKey{source: `^(?<sentinel>keep_me_cached)$`, flags: "i"}
	sentinel, err := Compile(sentinelKey.source, sentinelKey.flags)
	if err != nil {
		t.Fatalf("Compile sentinel: %v", err)
	}

	beforeEntry, ok := patterns.rotating().Peek(sentinelKey)
	beforeLen := patterns.rotating().Len()
	if !ok || beforeEntry.pattern != sentinel.pattern {
		t.Fatal("sentinel pattern was not cached by Compile")
	}

	// Validate more than 2*patternCacheMaxPerGen distinct valid and invalid
	// patterns, serially and concurrently; none may enter or evict from cache.
	for i := range patternCacheMaxPerGen*2 + 32 {
		if err := Validate(fmt.Sprintf(`^validate_only_%d$`, i), "u"); err != nil {
			t.Fatalf("Validate valid pattern %d: %v", i, err)
		}
		if err := Validate(fmt.Sprintf(`(unclosed_%d`, i), ""); err == nil {
			t.Fatalf("Validate invalid pattern %d: expected error", i)
		}
	}
	var wg sync.WaitGroup
	for worker := range 8 {
		wg.Go(func() {
			for i := range 64 {
				if err := Validate(fmt.Sprintf(`^concurrent_validate_%d_%d$`, worker, i), "im"); err != nil {
					t.Errorf("concurrent Validate failed: %v", err)
				}
			}
		})
	}
	wg.Wait()

	afterEntry, stillCached := patterns.rotating().Peek(sentinelKey)
	afterLen := patterns.rotating().Len()
	_, leakedValid := patterns.rotating().Peek(patternKey{source: `^validate_only_0$`, flags: "u"})
	_, leakedInvalid := patterns.rotating().Peek(patternKey{source: `(unclosed_0`, flags: ""})

	if !stillCached || afterEntry.pattern != beforeEntry.pattern {
		t.Fatal("Validate evicted or replaced sentinel pattern from shared cache")
	}
	if afterLen != beforeLen || leakedValid || leakedInvalid {
		t.Fatalf("Validate mutated shared pattern cache: len %d->%d leaked=(%v,%v)",
			beforeLen, afterLen, leakedValid, leakedInvalid)
	}

	// Verify exact error parity with Compile across valid and invalid inputs.
	cases := []patternKey{
		{source: "", flags: ""},
		{source: `^foo$`, flags: "imsu"}, // cspell:ignore imsu
		{source: `(?<name>a)\k<name>`, flags: "u"},
		{source: `foo|bar`, flags: "y"},
		{source: `ok`, flags: "gd"},
		{source: `ok`, flags: "ii"},
		{source: `ok`, flags: "v"},
		{source: `ok`, flags: "z"},
		{source: `(?<0>a)`, flags: ""},
		{source: `(?<a>a)(?<a>b)`, flags: ""},
		{source: `(?<a>a)(?<b-a>b)`, flags: ""},
		{source: `(`, flags: "i"},
		{source: `ok(`, flags: "i"},
		{source: `[a-`, flags: "u"},
		{source: `*`, flags: ""},
		{source: `\k<missing>`, flags: "u"},
	}
	for _, tc := range cases {
		var isolated patternCache
		_, compileErr := isolated.compile(tc)
		validateErr := Validate(tc.source, tc.flags)
		if (compileErr == nil) != (validateErr == nil) {
			t.Errorf("Validate(%q, %q) err=%v, Compile err=%v", tc.source, tc.flags, validateErr, compileErr)
			continue
		}
		if compileErr == nil {
			continue
		}
		if validateErr.Error() != compileErr.Error() ||
			errors.Is(validateErr, ErrUnsupportedFlag) != errors.Is(compileErr, ErrUnsupportedFlag) ||
			errors.Is(validateErr, ErrUnsupportedSyntax) != errors.Is(compileErr, ErrUnsupportedSyntax) {
			t.Errorf("Validate(%q, %q) err=%q (flag=%v syntax=%v), Compile err=%q (flag=%v syntax=%v)",
				tc.source, tc.flags,
				validateErr.Error(), errors.Is(validateErr, ErrUnsupportedFlag), errors.Is(validateErr, ErrUnsupportedSyntax),
				compileErr.Error(), errors.Is(compileErr, ErrUnsupportedFlag), errors.Is(compileErr, ErrUnsupportedSyntax))
		}
	}
}

func TestCompileCaseInsensitiveBitmasks(t *testing.T) {
	// Verify parseFlags accepts every valid flag combination and rejects duplicates
	// and unsupported flags with identical error kinds.
	validFlags := []string{"", "i", "m", "s", "u", "y", "g", "d", "imsuygd", "dgyusmi"} // cspell:ignore imsuygd dgyusmi
	for _, flags := range validFlags {
		if _, err := parseFlags(flags); err != nil {
			t.Errorf("parseFlags(%q) unexpected error: %v", flags, err)
		}
	}
	for _, flags := range []string{"ii", "mm", "ss", "uu", "yy", "gg", "dd", "igi", "dgd", "v", "vv", "z", "zz", "iz", "😀"} {
		if _, err := parseFlags(flags); !errors.Is(err, ErrUnsupportedFlag) {
			t.Errorf("parseFlags(%q) error = %v, want ErrUnsupportedFlag", flags, err)
		}
	}

	// Verify modifierGroup bitmask handling across enable/disable combinations.
	for _, tc := range []struct {
		source  string
		wantOK  bool
		wantI   bool
		wantM   bool
		wantS   bool
		wantLen int
	}{
		{source: "(?i:a)", wantOK: true, wantI: true, wantLen: 4},
		{source: "(?ims:a)", wantOK: true, wantI: true, wantM: true, wantS: true, wantLen: 6},
		{source: "(?i-ms:a)", wantOK: true, wantI: true, wantM: false, wantS: false, wantLen: 7},
		{source: "(?-i:a)", wantOK: true, wantI: false, wantLen: 5},
		{source: "(?ii:a)", wantOK: false},
		{source: "(?mm:a)", wantOK: false},
		{source: "(?ss:a)", wantOK: false},
		{source: "(?i-i:a)", wantOK: false},
		{source: "(?m-m:a)", wantOK: false},
		{source: "(?s-s:a)", wantOK: false},
		{source: "(?--i:a)", wantOK: false},
		{source: "(?-:a)", wantOK: false},
		{source: "(?u:a)", wantOK: false},
		{source: "(?:a)", wantOK: false},
	} {
		got, width, ok := modifierGroup(tc.source, rewriteOptions{})
		if ok != tc.wantOK {
			t.Errorf("modifierGroup(%q) ok = %v, want %v", tc.source, ok, tc.wantOK)
			continue
		}
		if ok && (width != tc.wantLen || got.ignoreCase != tc.wantI || got.multiline != tc.wantM || got.dotAll != tc.wantS) {
			t.Errorf("modifierGroup(%q) = (%+v, %d), want (i=%v m=%v s=%v, %d)",
				tc.source, got, width, tc.wantI, tc.wantM, tc.wantS, tc.wantLen)
		}
	}
}

func BenchmarkValidateDistinctPatterns(b *testing.B) {
	b.Run("serial", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; b.Loop(); i++ {
			if err := Validate(fmt.Sprintf(`^pattern%d$`, i), "u"); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("parallel", func(b *testing.B) {
		b.ReportAllocs()
		b.RunParallel(func(pb *testing.PB) {
			for i := 0; pb.Next(); i++ {
				if err := Validate(fmt.Sprintf(`^pattern%d$`, i), "u"); err != nil {
					b.Fatal(err)
				}
			}
		})
	})
}

func TestBackendPoolLargeThenSmallHeapRetention(t *testing.T) {
	pattern, err := compilePattern(patternKey{source: `^([a-z])+$`, flags: ""})
	if err != nil {
		t.Fatal(err)
	}
	// Give backends headroom under -race so the large match succeeds cleanly
	// rather than timing out (proving GC reclamation, not timeout discard).
	_ = pattern.backends.Get()
	pattern.backends.New = func() any {
		re := regexp2.MustCompile(pattern.rewritten, pattern.options)
		re.MatchTimeout = 10 * time.Second
		return re
	}
	re := &RegExp{pattern: pattern}
	if !re.Test("a") {
		t.Fatal("initial small match failed")
	}

	readLiveHeap := func() uint64 {
		runtime.GC()
		runtime.GC()
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		return ms.HeapAlloc
	}
	before := readLiveHeap()

	// Scope the large subject inside a helper so it is unreachable after return.
	// 512 KiB of repeated single-char captures grows regexp2's runner buffers to
	// ~44 MiB; sync.Pool lets GC reclaim all idle backends and their buffers.
	runLarge := func() {
		large := strings.Repeat("a", 512<<10)
		matched, matchErr := re.TestOrError(large)
		if matchErr != nil || !matched {
			t.Fatalf("large match = (%v, %v), want (true, nil)", matched, matchErr)
		}
	}
	runLarge()

	if !re.Test("a") {
		t.Fatal("post-large small match failed")
	}

	after := readLiveHeap()
	runtime.KeepAlive(pattern)
	runtime.KeepAlive(re)
	const maxAllowedRetained = 16 << 20
	if after > before+maxAllowedRetained {
		t.Fatalf("live heap grew from %d to %d (+%d bytes) after large-then-small match; backend buffers appear retained",
			before, after, after-before)
	}
}

func TestBackendPoolShortInputLargeRepetitionHeapRetention(t *testing.T) {
	pattern, err := compilePattern(patternKey{source: `^(?:b|(a?){524288})$`, flags: ""})
	if err != nil {
		t.Fatal(err)
	}
	// Give backends headroom under -race so the 524,288-iteration match succeeds
	// cleanly rather than timing out.
	_ = pattern.backends.Get()
	pattern.backends.New = func() any {
		re := regexp2.MustCompile(pattern.rewritten, pattern.options)
		re.MatchTimeout = 10 * time.Second
		return re
	}
	re := &RegExp{pattern: pattern}
	if !re.Test("b") {
		t.Fatal("initial small match failed")
	}

	readLiveHeap := func() uint64 {
		runtime.GC()
		runtime.GC()
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		return ms.HeapAlloc
	}
	before := readLiveHeap()

	// A 1-byte match against a large mandatory repetition grows regexp2's
	// backtracking and capture buffers to ~64 MiB. Keeping the pattern alive
	// across GC verifies that sync.Pool reclaims those buffers without relying
	// on subject-size or pattern-shape heuristics.
	matched, matchErr := re.TestOrError("a")
	if matchErr != nil || !matched {
		t.Fatalf("short-input large-repetition match = (%v, %v), want (true, nil)", matched, matchErr)
	}
	if !re.Test("b") {
		t.Fatal("post-repetition small match failed")
	}

	after := readLiveHeap()
	runtime.KeepAlive(pattern)
	runtime.KeepAlive(re)
	const maxAllowedRetained = 16 << 20
	if after > before+maxAllowedRetained {
		t.Fatalf("live heap grew from %d to %d (+%d bytes) after short-input large-repetition match; backend buffers appear retained",
			before, after, after-before)
	}
}

func TestBackendPoolDiscardsOnTimeout(t *testing.T) {
	subject := strings.Repeat("a", 200) // small subject, triggers timeout

	for _, tc := range []struct {
		name      string
		trigger   func(t *testing.T, re *RegExp)
		checkGood func(t *testing.T, re *RegExp)
	}{
		{
			name: "TestOrError",
			trigger: func(t *testing.T, re *RegExp) {
				t.Helper()
				matched, err := re.TestOrError(subject)
				if err == nil || matched {
					t.Fatalf("TestOrError timeout = (%v, %v), want (false, non-nil err)", matched, err)
				}
			},
			checkGood: func(t *testing.T, re *RegExp) {
				t.Helper()
				matched, err := re.TestOrError("ab")
				if err != nil || !matched {
					t.Fatalf("post-timeout TestOrError(\"ab\") = (%v, %v), want (true, nil)", matched, err)
				}
			},
		},
		{
			name: "TestRunes",
			trigger: func(t *testing.T, re *RegExp) {
				t.Helper()
				if re.TestRunes([]rune(subject)) {
					t.Fatal("TestRunes timeout = true, want false")
				}
			},
			checkGood: func(t *testing.T, re *RegExp) {
				t.Helper()
				if !re.TestRunes([]rune("ab")) {
					t.Fatal("post-timeout TestRunes(\"ab\") = false, want true")
				}
			},
		},
		{
			name: "ReplaceFirst",
			trigger: func(t *testing.T, re *RegExp) {
				t.Helper()
				got, err := re.ReplaceFirst(subject, "x")
				if err == nil || got != subject {
					t.Fatalf("ReplaceFirst timeout = (%q, %v), want unchanged input and non-nil err", got, err)
				}
			},
			checkGood: func(t *testing.T, re *RegExp) {
				t.Helper()
				got, err := re.ReplaceFirst("ab", "x")
				if err != nil || got != "x" {
					t.Fatalf("post-timeout ReplaceFirst(\"ab\") = (%q, %v), want (\"x\", nil)", got, err)
				}
			},
		},
		{
			name: "FindString",
			trigger: func(t *testing.T, re *RegExp) {
				t.Helper()
				got, ok, err := re.FindString(subject)
				if err == nil || ok || got != "" {
					t.Fatalf("FindString timeout = (%q, %v, %v), want (\"\", false, non-nil err)", got, ok, err)
				}
			},
			checkGood: func(t *testing.T, re *RegExp) {
				t.Helper()
				got, ok, err := re.FindString("ab")
				if err != nil || !ok || got != "ab" {
					t.Fatalf("post-timeout FindString(\"ab\") = (%q, %v, %v), want (\"ab\", true, nil)", got, ok, err)
				}
			},
		},
		{
			name: "FindStringSubmatch",
			trigger: func(t *testing.T, re *RegExp) {
				t.Helper()
				got, err := re.FindStringSubmatch(subject)
				if err == nil || got != nil {
					t.Fatalf("FindStringSubmatch timeout = (%v, %v), want (nil, non-nil err)", got, err)
				}
			},
			checkGood: func(t *testing.T, re *RegExp) {
				t.Helper()
				got, err := re.FindStringSubmatch("ab")
				if err != nil || !slices.Equal(got, []string{"ab", "a"}) {
					t.Fatalf("post-timeout FindStringSubmatch(\"ab\") = (%v, %v), want ([ab a], nil)", got, err)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pattern, err := compilePattern(patternKey{source: `^(a+)+b$`, flags: ""})
			if err != nil {
				t.Fatal(err)
			}
			// Drain initial backend and provide a short-timeout backend so the
			// trigger always times out quickly (even if -race drops sync.Pool puts).
			_ = pattern.backends.Get()
			pattern.backends.New = func() any {
				b := regexp2.MustCompile(pattern.rewritten, pattern.options)
				b.MatchTimeout = time.Nanosecond
				return b
			}

			re := &RegExp{pattern: pattern}
			tc.trigger(t, re)
			pattern.backends.New = nil
			if got := pattern.backends.Get(); got != nil {
				t.Fatalf("timed-out backend %p was returned to sync.Pool", got)
			}

			// Subsequent normal match compiles a fresh backend with default MatchTimeout.
			tc.checkGood(t, re)
		})
	}
}

func TestFindStringSubmatch(t *testing.T) {
	t.Parallel()

	// Nil and zero-value handles behave safely without panicking.
	for _, empty := range []*RegExp{nil, {}} {
		if s, ok, err := empty.FindString("abc"); s != "" || ok || err != nil {
			t.Fatalf("empty FindString = (%q, %v, %v), want (\"\", false, nil)", s, ok, err)
		}
		if m, err := empty.FindStringSubmatch("abc"); m != nil || err != nil {
			t.Fatalf("empty FindStringSubmatch = (%v, %v), want (nil, nil)", m, err)
		}
	}

	// Mixed named and unnamed captures preserve JavaScript left-to-right numbering.
	re := MustCompile(`(?<dir>src)/(\w+)(?:\.(\w+))?`, "")
	gotStr, ok, err := re.FindString("prefix src/cli.ts suffix")
	if err != nil || !ok || gotStr != "src/cli.ts" {
		t.Fatalf("FindString = (%q, %v, %v), want (\"src/cli.ts\", true, nil)", gotStr, ok, err)
	}
	gotSub, err := re.FindStringSubmatch("prefix src/cli.ts suffix")
	if err != nil || !slices.Equal(gotSub, []string{"src/cli.ts", "src", "cli", "ts"}) {
		t.Fatalf("FindStringSubmatch = (%q, %v), want [src/cli.ts src cli ts]", gotSub, err)
	}
	gotOptional, err := re.FindStringSubmatch("src/cli")
	if err != nil || !slices.Equal(gotOptional, []string{"src/cli", "src", "cli", ""}) {
		t.Fatalf("FindStringSubmatch(optional) = (%q, %v), want [src/cli src cli \"\"]", gotOptional, err)
	}
	if s, matched, noErr := re.FindString("unmatched"); noErr != nil || matched || s != "" {
		t.Fatalf("FindString(no match) = (%q, %v, %v), want (\"\", false, nil)", s, matched, noErr)
	}
	if m, noErr := re.FindStringSubmatch("unmatched"); noErr != nil || m != nil {
		t.Fatalf("FindStringSubmatch(no match) = (%v, %v), want (nil, nil)", m, noErr)
	}
	if re.unwrapped.Load() != nil {
		t.Fatal("FindString/FindStringSubmatch must not pin unwrapped backend")
	}

	// Empty match distinguishes (\"\", true, nil) / []string{\"\"} from no match.
	emptyRe := MustCompile(`^`, "")
	if s, matched, emptyErr := emptyRe.FindString("abc"); emptyErr != nil || !matched || s != "" {
		t.Fatalf("empty match FindString = (%q, %v, %v), want (\"\", true, nil)", s, matched, emptyErr)
	}
	if m, emptyErr := emptyRe.FindStringSubmatch("abc"); emptyErr != nil || !slices.Equal(m, []string{""}) {
		t.Fatalf("empty match FindStringSubmatch = (%q, %v), want [\"\"]", m, emptyErr)
	}
}

func TestFindStringSubmatchConcurrent(t *testing.T) {
	t.Parallel()

	re := MustCompile(`(?<prefix>worker)-(\d+)(?::(\w+))?`, "i")
	var wg sync.WaitGroup
	for worker := range 24 {
		wg.Go(func() {
			input := fmt.Sprintf("HEAD WORKER-%d:ok TAIL", worker)
			wantFull := fmt.Sprintf("WORKER-%d:ok", worker)
			wantNum := strconv.Itoa(worker)
			for range 100 {
				gotStr, ok, err := re.FindString(input)
				if err != nil || !ok || gotStr != wantFull {
					t.Errorf("concurrent FindString(%q) = (%q, %v, %v), want (%q, true, nil)", input, gotStr, ok, err, wantFull)
					return
				}
				gotSub, err := re.FindStringSubmatch(input)
				if err != nil || !slices.Equal(gotSub, []string{wantFull, "WORKER", wantNum, "ok"}) {
					t.Errorf("concurrent FindStringSubmatch(%q) = (%q, %v)", input, gotSub, err)
					return
				}
				if miss, err := re.FindStringSubmatch("unrelated"); err != nil || miss != nil {
					t.Errorf("concurrent miss = (%v, %v), want (nil, nil)", miss, err)
					return
				}
			}
		})
	}
	wg.Wait()

	if re.unwrapped.Load() != nil {
		t.Fatal("concurrent FindString/FindStringSubmatch pinned unwrapped backend")
	}
}

func TestValidateECMAScriptEdgeCases(t *testing.T) {
	wtf8 := func(units ...uint16) string {
		return ecmascript.StringFromCodeUnits(units)
	}

	validCases := []struct {
		name   string
		source string
		flags  string
	}{
		{
			name:   "legacy raw WTF-8 lone surrogate ascending range",
			source: "[" + wtf8(0xD83D) + "-" + wtf8(0xE000) + "]",
		},
		{
			name:   "legacy raw WTF-8 lone surrogate outside class",
			source: wtf8(0xD83D) + "+",
		},
		{
			name:   "legacy Annex B class-escape-dash triple before hyphen",
			source: `[\d-z-a]`,
		},
		{
			name:   "legacy raw astral to BMP upper bound",
			source: "[😀-\\uFFFF]",
		},
		{
			name:   "legacy chained range through raw astral",
			source: "[a-😀-\\uFFFF]",
		},
		{
			name:   "large exact quantifier beyond int32",
			source: `[😀]{2147483648}`,
		},
		{
			name:   "large lazy quantifier beyond int32",
			source: `a{2147483648}?`,
		},
		{
			name:   "large equal bounds beyond int32",
			source: `[😀]{2147483648,2147483648}`,
		},
		{
			name:   "large unbounded quantifier beyond uint64",
			source: `a{999999999999999999999999999999,}`,
		},
		{
			name:   "large bounded quantifier with leading zeros",
			source: `a{0002147483648,2147483649}`,
		},
	}
	for _, tc := range validCases {
		t.Run("valid/"+tc.name, func(t *testing.T) {
			if err := Validate(tc.source, tc.flags); err != nil {
				t.Fatalf("Validate(%q, %q) unexpected error: %v", tc.source, tc.flags, err)
			}
		})
	}

	invalidCases := []struct {
		name   string
		source string
		flags  string
	}{
		{
			name:   "legacy raw WTF-8 lone surrogate reversed range",
			source: "[" + wtf8(0xDC00) + "-" + wtf8(0xD800) + "]",
		},
		{
			name:   "legacy raw astral to raw astral reversed code-unit range",
			source: "[😀-😁]",
		},
		{
			name:   "legacy raw astral to low surrogate below trail unit",
			source: "[👍-\\uDC4C]",
		},
		{
			name:   "large reversed bounds beyond int32",
			source: `[😀]{2147483648,2147483647}`,
		},
		{
			name:   "large reversed bounds beyond uint64",
			source: `a{999999999999999999999999999999,999999999999999999999999999998}`,
		},
		{
			name:   "large reversed bounds with leading zeros",
			source: `a{2147483648,0002147483647}`,
		},
		{
			name:   "nothing to repeat with large quantifier",
			source: `{2147483648}`,
		},
		{
			name:   "double lazy modifier after large quantifier",
			source: `a{2147483648}??`,
		},
	}
	for _, tc := range invalidCases {
		t.Run("invalid/"+tc.name, func(t *testing.T) {
			if err := Validate(tc.source, tc.flags); err == nil {
				t.Fatalf("Validate(%q, %q) succeeded, want error", tc.source, tc.flags)
			}
		})
	}

	// Annex B class-escape-dash triple must consume all three atoms (`\d`, `-`, `a`)
	// so `-c` stays literal `-` and `c` rather than forming an `a-c` range.
	re := MustCompile(`[\d-a-c]`, "")
	for _, s := range []string{"0", "-", "a", "c"} {
		if !re.Test(s) {
			t.Fatalf("Test(%q) = false, want true", s)
		}
	}
	if re.Test("b") {
		t.Fatalf("Test(\"b\") = true, want false")
	}

	// Runtime Compile must still match astral runes in legacy character classes.
	astralRe := MustCompile(`[😀]`, "")
	if !astralRe.Test("😀") {
		t.Fatalf("Compile([😀]).Test(\"😀\") = false, want true")
	}
}
