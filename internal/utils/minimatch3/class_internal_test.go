package minimatch3

import (
	"strings"
	"testing"

	"github.com/dlclark/regexp2"
	esregexp "github.com/web-infra-dev/rslint/internal/utils/ecmascript/regexp"
)

func TestIsValidJSClass(t *testing.T) {
	tests := []struct {
		name  string
		class string
		want  bool
	}{
		{name: "ordinary", class: "[a-z]", want: true},
		{name: "nested opening bracket", class: "[[]", want: true},
		{name: "descending range", class: "[z-a]", want: false},
		{name: "ambiguous closing bracket", class: "[]^?]", want: false},
		{name: "descending range to line feed", class: "[!-\n]", want: false},
		{name: "line feed", class: "[a\n]", want: true},
		{name: "escaped line feed starts range", class: "[\\\n-a]", want: true},
		{name: "two backslashes before line feed", class: "[\\\\\n-a]", want: true},
		{name: "descending carriage return range", class: "[\r-\n]", want: false},
		{name: "escaped line separator starts descending range", class: "[\\\u2028-a]", want: false},
		{name: "slash", class: "[/]", want: true},
		{name: "escaped slash", class: "[\\/]", want: true},
		{name: "slash after two backslashes", class: "[\\\\/]", want: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := isValidJSClass(test.class); got != test.want {
				t.Errorf("isValidJSClass(%q) = %v, want %v", test.class, got, test.want)
			}
		})
	}
}

func TestHasBraceSetParity(t *testing.T) {
	reference := regexp2.MustCompile(`\{(?:(?!\{)`+nonTerminator+`)*\}`, regexp2.None)
	cases := []string{
		"", "plain", "src/**/*.ts",
		"{", "}", "}{", "{}", "{a}", "{a,b}", "{{}", "{a{b}c}", "{a,{b,c}}",
		`\{a,b\}`, `\{a`, `a\}`, `\\{a,b}`,
		"{a\nb}", "{a\rb}", "{a\r\nb}", "{a\u2028b}", "{a\u2029b}",
		"{a\u2028{b}}", "{a\u2029{b}}", "{a\u2027b}", "{a\u202ab}",
		"{a{b\nc}", "{a{b\u2028c}d}", "{a\n{b}c}", "}{a\u2028b}{c}",
		"{a\xE2\x80b}", "{a\xE2\xE2\x80\xA8b}", "{a\xE2\xE2\x80\xA9b}",
		"{a\xFFb}", "{a\xED\xA0\x80b}", "\xF0\xE2\x80\xA8", "{\xF0\xE2\x80\xA8}",
	}
	for _, s := range cases {
		want, err := reference.MatchString(s)
		if err != nil {
			t.Fatalf("reference.MatchString(%q) err: %v", s, err)
		}
		if got := hasBraceSet(s); got != want {
			t.Errorf("hasBraceSet(%q) = %v, want %v", s, got, want)
		}
	}

	// Exhaustively check all strings up to length 4 over brace/line-terminator tokens.
	tokens := []string{"{", "}", "a", `\`, "\n", "\r", "\u2028", "\u2029"}
	var walk func(prefix string, depth int)
	walk = func(prefix string, depth int) {
		want, err := reference.MatchString(prefix)
		if err != nil {
			t.Fatalf("reference.MatchString(%q) err: %v", prefix, err)
		}
		if got := hasBraceSet(prefix); got != want {
			t.Fatalf("hasBraceSet(%q) = %v, want %v", prefix, got, want)
		}
		if depth == 0 {
			return
		}
		for _, tok := range tokens {
			walk(prefix+tok, depth-1)
		}
	}
	walk("", 4)
}

func TestAffixStarLazyRegexSourceParity(t *testing.T) {
	patterns := []string{
		"*", "***", "*.ts", "a*.ts", "1*.ts", ".a*.ts", ".*",
		"*a*b*c*", "a**b***c*", "foo.{bar}*.ts", "^a*$", "a$b*c^d",
		"{unclosed*.ts", "a*b.c*d", "组件*.ts", "😀*.ts", "a*😀*b",
	}
	for _, dot := range []bool{false, true} {
		for _, noCase := range []bool{false, true} {
			for _, noBrace := range []bool{false, true} {
				opts := Options{Dot: dot, NoCase: noCase, NoBrace: noBrace}
				m := &Matcher{options: opts}
				for _, pat := range patterns {
					part, ok, eligible := m.tryCompileAffixStar(pat, false, false)
					if !eligible {
						continue
					}
					if !ok || part.affix == nil {
						t.Fatalf("tryCompileAffixStar(%q, %+v) failed", pat, opts)
					}
					got := part.affix.regexSource()
					want, _, wantOK := m.parseSource(pat, false, false, false, false)
					if !wantOK {
						t.Fatalf("parseSource(%q, %+v) returned !ok", pat, opts)
					}
					if got != want {
						t.Errorf("regexSource(%q, %+v) = %q, want %q", pat, opts, got, want)
					}
				}
			}
		}
	}

	// Defensive check: under NoExt + allowEmpty, '|' is permitted in affixStar
	// and must still be escaped if regexSource() is ever called.
	m := &Matcher{options: Options{NoExt: true}}
	part, ok, eligible := m.tryCompileAffixStar("a|b*c", true, true)
	if !eligible || !ok || part.affix == nil {
		t.Fatalf("tryCompileAffixStar(a|b*c, allowEmpty) failed")
	}
	if got := part.affix.regexSource(); got != `a\|b[^/]*?c` {
		t.Errorf("regexSource(a|b*c) = %q, want %q", got, `a\|b[^/]*?c`)
	}
}

func TestASCIIUpperByteMatchesCanonicalize(t *testing.T) {
	for a := range 256 {
		for b := range 128 {
			got := asciiUpperByte(byte(a)) == asciiUpperByte(byte(b))
			want := a < 0x80 && esregexp.Canonicalize(rune(a), false) == esregexp.Canonicalize(rune(b), false)
			if got != want {
				t.Fatalf("byte pair (%d, %d): asciiUpperByte match = %v, Canonicalize match = %v", a, b, got, want)
			}
		}
	}
}

func TestLongPatternParseSourceAndMakeRe(t *testing.T) {
	// Exercise parseSource []byte buffer growth, reClassStart truncation,
	// CaseCloseClass, unclosed classes/lists, and negativeLists on long patterns.
	longPattern := strings.Repeat("a?", 200) + "[z-a][^][a-z]!(foo|bar)+(x|y"
	for _, noCase := range []bool{false, true} {
		opts := Options{NoCase: noCase}
		m := New(longPattern, opts)
		re := m.MakeRe()
		if re == nil {
			t.Fatalf("MakeRe(longPattern, NoCase=%v) = nil", noCase)
		}
		validPath := strings.Repeat("a1", 200) + "[z-a]Z" + "M" + "baz+(x|y"
		if !noCase {
			validPath = strings.Repeat("a1", 200) + "[z-a]Z" + "m" + "baz+(x|y"
		}
		if !m.Match(validPath) || !re.Test(validPath) {
			t.Errorf("longPattern (NoCase=%v) did not match validPath (Match=%v MakeRe=%v)",
				noCase, m.Match(validPath), re.Test(validPath))
		}
		rejectedPath := strings.Repeat("a1", 200) + "[z-a]Z" + "m" + "foo+(x|y"
		if m.Match(rejectedPath) || re.Test(rejectedPath) {
			t.Errorf("longPattern (NoCase=%v) matched rejectedPath (Match=%v MakeRe=%v)",
				noCase, m.Match(rejectedPath), re.Test(rejectedPath))
		}
	}
}
