package minimatch3_test

import (
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
	"github.com/web-infra-dev/rslint/internal/utils/minimatch3"
)

func TestLiteral(t *testing.T) {
	for _, test := range []struct {
		pattern, want string
		literal       bool
	}{
		{`src/\[dir\]`, "src/[dir]", true},
		{"//server/share/src", "//server/share/src", true},
		{"//server/share/{1..1}", "//server/share/1", true},
		{"src/brace{dir}", "src/brace{dir}", true},
		{"src/{a,b}", "", false},
		{"src/@(a|b)", "", false},
		{"src/**", "", false},
		{"!!src", "", false},
	} {
		got, literal := minimatch3.New(test.pattern, minimatch3.Options{}).Literal()
		if got != test.want || literal != test.literal {
			t.Errorf("Literal(%q) = (%q, %v), want (%q, %v)", test.pattern, got, literal, test.want, test.literal)
		}
	}
}

// TestMatch pins this port against minimatch 3.1.5 itself: every expectation
// below is what `minimatch(path, pattern)` answers on that version.
func TestMatch(t *testing.T) {
	tests := []struct {
		pattern string
		path    string
		want    bool
	}{
		// ---- extended glob: zero or one ----
		{"/src/?(server)/*", "/src/server/a.ts", true},
		{"/src/?(server)/*", "/src/a.ts", false},
		{"/src/?(server)/*", "/src/x(server)/a.ts", false},
		{"/src/?(server)/*", "/src/?(server)/a.ts", false},

		// ---- extended glob: exactly one of ----
		{"/src/@(server|shared)/**/*", "/src/server/a/b.ts", true},
		{"/src/@(server|shared)/**/*", "/src/shared/a.ts", true},
		{"/src/@(server|shared)/**/*", "/src/client/a.ts", false},
		{"/src/@(server|shared)/**/*", "/src/@(server|shared)/a.ts", false},

		// ---- extended glob: one or more, zero or more ----
		{"/src/+(server)/*", "/src/server/a.ts", true},
		{"/src/+(server)/*", "/src/serverserver/a.ts", true},
		{"/src/+(server)/*", "/src/a.ts", false},
		{"/src/*(server)/*", "/src/server/a.ts", true},
		{"/src/*(server)/*", "/src/serverserver/a.ts", true},
		{"/src/*(server)/*", "/src/other/a.ts", false},

		// ---- extended glob: negation ----
		{"/src/!(server)/**/*", "/src/client/a.ts", true},
		{"/src/!(server)/**/*", "/src/server/a.ts", false},
		{"/src/!(server)/**/*", "/src/client/deep/a.ts", true},
		{"/src/!(server|shared)/*", "/src/client/a.ts", true},
		{"/src/!(server|shared)/*", "/src/server/a.ts", false},
		{"/src/!(server|shared)/*", "/src/shared/a.ts", false},
		{"*.!(js)", "a.ts", true},
		{"*.!(js)", "a.js", false},
		{"*.!(js)", "a.json", true},

		// The lookahead of a leading negated list has to reach the end of the
		// pattern, or `a.xyz.yz` would slip past `*.!(x).!(y|z)`.
		{"*.!(x).!(y|z)", "a.xyz.yz", true},
		{"*.!(x).!(y|z)", "a.b.c", true},
		{"*.!(x).!(y|z)", "a.x.y", false},

		// A negated list nested in a list that never closes still compiles.
		{"/src/!(a!(a|b)", "/src/x", false},
		{"/src/!(a!(a|b)", "/src/!(ax", true},
		{"/src/!(a*(*.js|!(*.json))", "/src/x", false},

		// ---- extended glob: combined and nested lists ----
		{"/src/@(a|b)/+(c|d)/*", "/src/a/c/x.ts", true},
		{"/src/@(a|b)/+(c|d)/*", "/src/b/dd/x.ts", true},
		{"/src/@(a|b)/+(c|d)/*", "/src/c/c/x.ts", false},
		{"/src/*(*.js|!(*.json))", "/src/a.js", true},
		{"/src/*(*.js|!(*.json))", "/src/a.json", true},
		{"/src/*(*.js|!(*.json))", "/src/a.ts", true},

		// A list left open at the end of a part matches itself.
		{"/src/+(a|b", "/src/+(a|b", true},
		{"/src/+(a|b", "/src/a", false},

		// ---- wildcards and dot names ----
		{"/src/**/*", "/src/a.ts", true},
		{"/src/**/*", "/src/a/b.ts", true},
		{"/src/**/*", "/src/.hidden.ts", false},
		{"/src/**/*", "/src/.d/b.ts", false},
		{"/src/*", "/src/a.ts", true},
		{"/src/*", "/src/.hidden.ts", false},
		{"/src/*", "/src/a/b.ts", false},
		{"/src/a?c.ts", "/src/abc.ts", true},
		{"/src/a?c.ts", "/src/ac.ts", false},
		{"/src/**", "/src/a.ts", true},
		{"/src/**", "/src/a/b/c.ts", true},
		{"/src/**", "/src", false},
		{"a/**/b", "a/b", true},
		{"a/**/b", "a/x/b", true},
		{"a/**/b", "a/x/y/b", true},

		// A trailing separator leaves an empty final part, which `*` covers but
		// only as the very last one.
		{"a/*", "a/b/", true},
		{"a/*", "a/b", true},
		{"a/*", "a/", false},

		// ---- brace expansion ----
		{"/src/{a,b}/*.ts", "/src/a/x.ts", true},
		{"/src/{a,b}/*.ts", "/src/b/x.ts", true},
		{"/src/{a,b}/*.ts", "/src/c/x.ts", false},
		{"/src/{0..3}.ts", "/src/0.ts", true},
		{"/src/{0..3}.ts", "/src/2.ts", true},
		{"/src/{0..3}.ts", "/src/4.ts", false},
		{"/src/{a,b/c}/d", "/src/a/d", true},
		{"/src/{a,b/c}/d", "/src/b/c/d", true},
		{"/src/{a,b/c}/d", "/src/b/d", false},

		// ---- character classes ----
		{"/src/[abc].ts", "/src/a.ts", true},
		{"/src/[abc].ts", "/src/d.ts", false},
		{"/src/[!abc].ts", "/src/a.ts", false},
		{"/src/[!abc].ts", "/src/d.ts", true},

		// An invalid or unterminated class matches itself.
		{"/src/[z-a]/x", "/src/[z-a]/x", true},
		{"/src/[z-a]/x", "/src/a/x", false},
		{"[!-\n]", "[!-\n]", true},
		{"[!-\n]", "a", false},
		{"[]^?]", "[]^?]", true},
		{"[]^?]", "]", false},
		{"/src/[abc/x", "/src/[abc/x", true},
		{"/src/[abc/x", "/src/a/x", false},

		// A class naming nothing matches any one character.
		{"/src/[!]", "/src/a", true},
		{"/src/[!]", "/src/]", true},
		{"/src/[!]", "/src/.", false},
		{"/src/[!]", "/src/ab", false},
		{"/src/[^]", "/src/a", true},
		{"/src/[^]", "/src/.", false},
		{"/src/x[!]y", "/src/x.y", true},
		{"/src/[!]]", "/src/a]", true},
		{"/src/[!]]", "/src/]", false},

		// A class naming a character a regexp reads as syntax of its own is
		// still a class, and names that character.
		{"/src/[[]", "/src/[", true},
		{"/src/[[]", "/src/a", false},
		{`/src/[\z]`, "/src/z", true},
		{`/src/[\z]`, "/src/a", false},
		{"/src/[!-[]", "/src/a", true},
		{"/src/[!-[]", "/src/[", false},

		// ---- line terminators ----
		// The guard that keeps a wildcard from matching an empty name is a
		// JavaScript `.`, which no line terminator matches, and the end of a
		// name is the end of it rather than the newline that ends it.
		{"?", "\r", false},
		{"?", "\n", false},
		{"?", "\u2028", false},
		{"?", "\u2029", false},
		{"*", "a\n", true},
		{"a*", "a\r", true},
		{"a", "a\n", false},
		{"@(a)", "a\n", false},
		{"*$", "a$", true},
		{"*$", "a$\n", false},
		{"@($|a)", "$", true},

		// The scan that decides a pattern is worth expanding stops at a line
		// terminator too, so this brace set is never expanded at all.
		{"{a\rb,c}", "c", false},
		{"{a\rb,c}", "{a\rb,c}", true},
		{"{a,c}", "c", true},

		// ---- surrounding whitespace ----
		// A pattern is trimmed the way JavaScript trims a string, which reads
		// U+FEFF as blank and U+0085 as a character of its own.
		{"\ufeffa", "a", true},
		{"a\ufeff", "a", true},
		{"\u00a0a", "a", true},
		{"\va", "a", true},
		{"\u0085a", "a", false},
		{"\u0085a", "\u0085a", true},

		// ---- characters outside ASCII ----
		{"/src/caf*", "/src/café", true},
		{"/src/*é", "/src/café", true},
		{"/src/?é", "/src/aé", true},
		{"/src/日本*", "/src/日本語", true},
		{"/src/*(é|a)", "/src/é", true},
		{"/src/[é]", "/src/é", true},
		{"/src/[é]", "/src/a", false},

		// ---- escaping and negated patterns ----
		// A `\` escapes on every platform: it is never a path separator, so
		// these answer the same wherever the test runs.
		{`/src/\*.ts`, "/src/*.ts", true},
		{`/src/\*.ts`, "/src/a.ts", false},
		{`a\*b/*`, "a*b/ooo", true},
		{`[\\]`, `\`, true},
		{"!/src/**", "/src/a.ts", false},
		{"!/src/**", "/other/a.ts", true},

		// ---- a Windows drive path is nothing special to the matcher ----
		{"C:/repo/server/**/*", "C:/repo/server/a.ts", true},
		{"C:/repo/server/**/*", "C:/repo/client/a.ts", false},
	}

	for _, test := range tests {
		t.Run(test.pattern+" vs "+test.path, func(t *testing.T) {
			got := minimatch3.Match(test.pattern, test.path, minimatch3.Options{})
			if got != test.want {
				t.Errorf("Match(%q, %q) = %v, want %v", test.pattern, test.path, got, test.want)
			}
		})
	}
}

func TestMatchUTF16(t *testing.T) {
	descending := ecmascript.StringFromCodeUnits([]uint16{'[', 0xDFFF, '-', 0xD800, ']'})
	// JavaScript minimatch 3.1.5 compiles globs without the Unicode regexp flag.
	for _, test := range []struct {
		pattern, path string
		want          bool
	}{
		{"?", "😀", false},
		{"??", "😀", true},
		{"@(??)", "😀", true},
		{"src/@(??).js", "src/😀.js", true},
		{"[😀]", "😀", false},
		{"[😀][😀]", "😀", true},
		{"[!a]", "😀", false},
		{"[!a][!a]", "😀", true},
		{"😀?", "😀a", true},
		{"😀?", "😀😀", false},
		{"[😀-😁]", "[😀-😁]", true},
		{"[😀-😁]", "😀", false},
		{"[😀", "[😀", true},
		{`\😀?`, "😀a", true},
		{"[中]", "中", true},
		{"[中]?", "中😀", false},
		{"{😀,中}?", "😀a", true},
		{"**/@(😀|??).js", "src/😀.js", true},
		{"!(??)", "😀", false},
		{"[!]", "😀", false},
		{"[!][!]", "😀", true},
		{descending, descending, true},
	} {
		for _, noCase := range []bool{false, true} {
			if got := minimatch3.New(test.pattern, minimatch3.Options{NoCase: noCase, NoNegate: true}).Match(test.path); got != test.want {
				t.Errorf("Match(%q, %q, NoCase=%v) = %v, want %v", test.pattern, test.path, noCase, got, test.want)
			}
		}
	}
	// Compiler strings may spell a surrogate pair as adjacent WTF-8 pieces.
	pair := string([]byte{0xED, 0xA0, 0xBD, 0xED, 0xB8, 0x80})
	for _, pattern := range []string{"😀", pair, "[😀][😀]", "??"} {
		for _, input := range []string{"😀", pair} {
			if !minimatch3.New(pattern, minimatch3.Options{}).Match(input) {
				t.Errorf("Match(%q, %q) lost a surrogate pair", pattern, input)
			}
		}
	}
	lone := ecmascript.StringFromCodeUnits([]uint16{0xD83D})
	for _, pattern := range []string{"?", "[😀]", lone} {
		if !minimatch3.New(pattern, minimatch3.Options{}).Match(lone) {
			t.Errorf("Match(%q, lone surrogate) = false", pattern)
		}
	}
}

func FuzzMatchUTF16(f *testing.F) {
	for _, input := range []string{"a", "中文", "😀", "a😀中", "𐐀", "a\n"} {
		f.Add(input)
	}
	f.Fuzz(func(t *testing.T, input string) {
		if len(input) == 0 || len(input) > 64 || !utf8.ValidString(input) || strings.Contains(input, "/") || input == "." || input == ".." || strings.ContainsRune("\n\r\u2028\u2029", []rune(input)[0]) {
			return
		}
		count := len(utf16.Encode([]rune(input)))
		for _, size := range []int{count, count + 1} {
			pattern := "@(" + strings.Repeat("?", size) + ")"
			if got := minimatch3.New(pattern, minimatch3.Options{Dot: true}).Match(input); got != (size == count) {
				t.Errorf("Match(%q, %q) = %v", pattern, input, got)
			}
		}
	})
}

// TestMatchOptions covers the options this port carries over from minimatch.
func TestMatchOptions(t *testing.T) {
	tests := []struct {
		name    string
		pattern string
		path    string
		options minimatch3.Options
		want    bool
	}{
		{name: "default trims pattern whitespace", pattern: " file ", path: "file", want: true},
		{name: "preserved whitespace is literal", pattern: " file ", path: " file ", options: minimatch3.Options{PreserveWhitespace: true}, want: true},
		{name: "preserved whitespace does not select trimmed name", pattern: " file ", path: "file", options: minimatch3.Options{PreserveWhitespace: true}, want: false},
		{name: "preserved non-ASCII whitespace", pattern: "file\u00a0", path: "file\u00a0", options: minimatch3.Options{PreserveWhitespace: true}, want: true},

		{
			name:    "Dot lets a wildcard reach a dot name",
			pattern: "/src/*",
			path:    "/src/.hidden.ts",
			options: minimatch3.Options{Dot: true},
			want:    true,
		},
		{
			name:    "NoExt leaves a list to match literally",
			pattern: "/src/?(server)/*",
			path:    "/src/server/a.ts",
			options: minimatch3.Options{NoExt: true},
			want:    false,
		},
		{
			name:    "NoBrace leaves a brace set to match literally",
			pattern: "/src/{a,b}/x.ts",
			path:    "/src/a/x.ts",
			options: minimatch3.Options{NoBrace: true},
			want:    false,
		},
		{
			name:    "NoCase ignores case",
			pattern: "/src/Server/*.ts",
			path:    "/src/server/a.ts",
			options: minimatch3.Options{NoCase: true},
			want:    true,
		},
		{
			name:    "NoGlobStar keeps `**` inside one part",
			pattern: "/src/**/a.ts",
			path:    "/src/one/two/a.ts",
			options: minimatch3.Options{NoGlobStar: true},
			want:    false,
		},
		{
			name:    "NoNegate keeps a leading `!` literal",
			pattern: "!/src/a.ts",
			path:    "/src/a.ts",
			options: minimatch3.Options{NoNegate: true},
			want:    false,
		},
		{
			name:    "MatchBase matches a slashless pattern against the basename",
			pattern: "a?c.ts",
			path:    "/src/deep/abc.ts",
			options: minimatch3.Options{MatchBase: true},
			want:    true,
		},
		{
			name:    "FlipNegate reports the hit of a negated pattern",
			pattern: "!/src/**",
			path:    "/src/a.ts",
			options: minimatch3.Options{FlipNegate: true},
			want:    true,
		},
		{
			name:    "a comment matches nothing",
			pattern: "#/src/a.ts",
			path:    "#/src/a.ts",
			options: minimatch3.Options{},
			want:    false,
		},
		{
			name:    "NoComment keeps a leading `#` literal",
			pattern: "#/src/a.ts",
			path:    "#/src/a.ts",
			options: minimatch3.Options{NoComment: true},
			want:    true,
		},
		{
			name:    "an empty pattern matches only the empty path",
			pattern: "",
			path:    "",
			options: minimatch3.Options{},
			want:    true,
		},
		{
			name:    "Partial accepts a matching prefix",
			pattern: "a/b",
			path:    "a",
			options: minimatch3.Options{Partial: true},
			want:    true,
		},
		{
			name:    "Partial rejects a mismatched prefix",
			pattern: "a/b",
			path:    "x",
			options: minimatch3.Options{Partial: true},
			want:    false,
		},
		{
			name:    "Partial treats the filesystem root as every pattern prefix",
			pattern: "a/b",
			path:    "/",
			options: minimatch3.Options{Partial: true},
			want:    true,
		},
		{
			name:    "Partial lets globstar consume the current path suffix",
			pattern: "a/**/b",
			path:    "a/x/y",
			options: minimatch3.Options{Partial: true},
			want:    true,
		},
		{
			name:    "Partial rejects a hidden suffix globstar cannot consume",
			pattern: "a/**/b",
			path:    "a/.hidden",
			options: minimatch3.Options{Partial: true},
			want:    false,
		},
		{
			name:    "Partial follows the multi-globstar prefix cutoff",
			pattern: "a/**/b/**/c",
			path:    "a/.hidden",
			options: minimatch3.Options{Partial: true},
			want:    true,
		},
		{
			name:    "Partial still rejects a hidden part inside the search window",
			pattern: "a/**/b/**/c",
			path:    "a/.hidden/y",
			options: minimatch3.Options{Partial: true},
			want:    false,
		},
		{
			name:    "Partial accepts a hidden prefix before a long globstar section",
			pattern: "**/a/b",
			path:    ".hidden",
			options: minimatch3.Options{Partial: true},
			want:    true,
		},
		{
			name:    "Partial safely rejects an exhausted multi-globstar cursor",
			pattern: "*/**/**",
			path:    "x",
			options: minimatch3.Options{Partial: true},
			want:    false,
		},
		{
			name:    "Partial follows the dot-enabled exhausted cursor result",
			pattern: "*/**/**",
			path:    "x",
			options: minimatch3.Options{Partial: true, Dot: true},
			want:    true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := minimatch3.Match(test.pattern, test.path, test.options)
			if got != test.want {
				t.Errorf("Match(%q, %q, %+v) = %v, want %v", test.pattern, test.path, test.options, got, test.want)
			}
		})
	}
}

// TestMatchNoCase pins NoCase against the `i` flag of a JavaScript regexp
// written without the `u` flag, which minimatch hands its compiled pattern.
// JavaScript compares two characters by their uppercase, with the one rule
// that a character outside ASCII never uppercases into it: U+03A3 Σ, U+03C3 σ
// and U+03C2 ς are one character to it, while U+212A K and `k` are two, and
// neither answer is the one Unicode case folding gives.
func TestMatchNoCase(t *testing.T) {
	type testCase struct {
		pattern string
		path    string
		want    bool
	}
	tests := []testCase{
		{"/src/Server/*.ts", "/src/server/a.ts", true},
		{"caf\u00e9", "CAF\u00c9", true},
		{"@(a|b)", "B", true},

		// a capital sigma, a small sigma and a final sigma are one character
		{"\u03a3", "\u03c2", true},
		{"\u03a3", "\u03c3", true},
		{"\u03c2", "\u03a3", true},
		{"[\u03a3]", "\u03c2", true},

		// a kelvin sign is not a `k`, and a long s is not an `s`
		{"\u212a", "k", false},
		{"k", "\u212a", false},
		{"K", "k", true},
		{"[a-z]", "\u212a", false},
		{"[a-z]", "\u017f", false},
		{"[a-z]", "K", true},
		{"[a-z]", "s", true},

		// a capital eszett does not uppercase onto the small one
		{"\u00df", "\u1e9e", false},

		// a regexp without `u` does not fold a supplementary-plane letter
		{"\U00010428", "\U00010400", false},
		{"\U00010400", "\U00010428", false},

		// a negated class turns down whatever the widened class covers
		{"[!a]", "A", false},
		{"[!a-z]", "K", false},

		// a `-` that ends a class stands for itself, widened class or not
		{"[a-]", "a", true},
		{"[a-]", "A", true},
		{"[a-]", "-", true},
	}

	// These mappings arrived in Unicode 16 and 17, which is the edition Node 26
	// canonicalizes a regexp on.
	unicode17Pairs := [][2]rune{
		{0x019B, 0xA7DC},
		{0x0264, 0xA7CB},
		{0x1C8A, 0x1C89},
		{0xA7CD, 0xA7CC},
		{0xA7CF, 0xA7CE},
		{0xA7D3, 0xA7D2},
		{0xA7D5, 0xA7D4},
		{0xA7DB, 0xA7DA},
	}
	for _, pair := range unicode17Pairs {
		tests = append(tests,
			testCase{pattern: string(pair[0]), path: string(pair[1]), want: true},
			testCase{pattern: string(pair[1]), path: string(pair[0]), want: true},
			testCase{pattern: "[" + string(pair[0]) + "]", path: string(pair[1]), want: true},
			testCase{pattern: "[" + string(pair[1]) + "]", path: string(pair[0]), want: true},
		)
	}

	// Full uppercase expands each of these into multiple UTF-16 code units,
	// so ECMAScript keeps it distinct from Go's simple uppercase character.
	multiUnitUppercase := [][2]rune{{0x1FB3, 0x1FBC}, {0x1FC3, 0x1FCC}, {0x1FF3, 0x1FFC}}
	for _, bounds := range [][2]rune{{0x1F80, 0x1F87}, {0x1F90, 0x1F97}, {0x1FA0, 0x1FA7}} {
		for r := bounds[0]; r <= bounds[1]; r++ {
			multiUnitUppercase = append(multiUnitUppercase, [2]rune{r, r + 8})
		}
	}
	for _, pair := range multiUnitUppercase {
		tests = append(tests,
			testCase{pattern: string(pair[0]), path: string(pair[1]), want: false},
			testCase{pattern: string(pair[1]), path: string(pair[0]), want: false},
			testCase{pattern: "[" + string(pair[0]) + "]", path: string(pair[1]), want: false},
			testCase{pattern: "[" + string(pair[1]) + "]", path: string(pair[0]), want: false},
		)
	}

	for _, test := range tests {
		t.Run(test.pattern+" vs "+test.path, func(t *testing.T) {
			got := minimatch3.Match(test.pattern, test.path, minimatch3.Options{NoCase: true})
			if got != test.want {
				t.Errorf("Match(%q, %q, NoCase) = %v, want %v", test.pattern, test.path, got, test.want)
			}
		})
	}
}

// TestMatchOverLongPattern covers the length minimatch refuses a pattern past,
// which it measures before it reads anything else about the pattern. Nothing
// the pattern says is honored after that, a leading `!` included, so a pattern
// this long matches nothing rather than everything.
//
// The length is the one String.prototype.length reports, in UTF-16 code units,
// so a pattern written in characters that take three bytes to spell fits three
// times what its size in memory would allow.
// Compare the optimized ASCII literal branch against the existing regexp path.
// A character class forces actual regexp matching for each tested first byte.
func TestNoCaseLiteralMatchesRegexp(t *testing.T) {
	for _, literal := range []string{"a", "K", "S", "I", "tools", "TOOL.JS", ".hidden", "0", "_", "file-name"} {
		expression := "[" + literal[:1] + "]" + literal[1:]
		plain := minimatch3.New(literal, minimatch3.Options{NoCase: true, Dot: true})
		regex := minimatch3.New(expression, minimatch3.Options{NoCase: true, Dot: true})
		names := []string{literal, "", literal + "x", "K", "ſ", "ı", "İ", "😀", "\n", "\r", "\u2028"}
		for b := byte(0); b < 128; b++ {
			names = append(names, string(b)+literal[1:])
		}
		for _, name := range names {
			if got, want := plain.Match(name), regex.Match(name); got != want {
				t.Errorf("%q with %q: literal=%v regexp=%v", literal, name, got, want)
			}
		}
	}
}

func TestAffixStarMatchesRegexpAndMakeRe(t *testing.T) {
	cases := []struct {
		affix string
		regex string
	}{
		{"*.ts", "*.[t]s"},
		{"*.test.tsx", "*.[t]est.tsx"},
		{"prefix*", "[p]refix*"},
		{"pre*suf", "[p]re*suf"},
		{"ab*bc", "[a]b*bc"},
		{"*a*b*", "*[a]*b*"},
		{"a**b***c", "[a]**b***c"},
		{"*Test-1.TS", "*[T]est-1.TS"},
		{".*.ts", ".*.[t]s"},
		{"😀*中", "@(😀*中)"},
	}
	pair := string([]byte{0xED, 0xA0, 0xBD, 0xED, 0xB8, 0x80})
	names := []string{
		"", ".", "..", "...", ".ts", ".hidden.ts", ".a.ts",
		"a.ts", "A.TS", "button.test.tsx", "BUTTON.TEST.TSX",
		"prefix", "prefix123", "PREFIX123",
		"presuf", "preXsuf", "abc", "abbc",
		"ab", "xaybz", "XAYBZ", "xbzay", "ac", "aXbc", "aXbYc",
		"fooTest-1.ts", "fooKest-1.ts", "fooſest-1.ts",
		"\n.ts", "\r.ts", "\u2028.ts", "\u2029.ts", "a\n.ts",
		"😀x中", pair + "x中", "😀中",
	}
	optionSets := []minimatch3.Options{
		{},
		{Dot: true},
		{NoCase: true},
		{Dot: true, NoCase: true},
	}

	for _, tc := range cases {
		for _, opts := range optionSets {
			affixMatcher := minimatch3.New(tc.affix, opts)
			regexMatcher := minimatch3.New(tc.regex, opts)
			if _, ok := affixMatcher.Literal(); ok {
				t.Fatalf("Literal(%q) unexpectedly succeeded", tc.affix)
			}
			affixRe := affixMatcher.MakeRe()
			regexRe := regexMatcher.MakeRe()
			for _, name := range names {
				if got, want := affixMatcher.Match(name), regexMatcher.Match(name); got != want {
					t.Errorf("Match(%q vs %q, %+v) on %q: got %v, want %v", tc.affix, tc.regex, opts, name, got, want)
				}
				if got, want := affixRe.Test(name), regexRe.Test(name); got != want {
					t.Errorf("MakeRe(%q vs %q, %+v) on %q: got %v, want %v", tc.affix, tc.regex, opts, name, got, want)
				}
			}
		}
		for _, allowDots := range []bool{false, true} {
			for _, allowEmpty := range []bool{false, true} {
				for _, noCase := range []bool{false, true} {
					if strings.HasPrefix(tc.regex, "@(") {
						continue
					}
					partOpts := minimatch3.PartOptions{
						NoCase:     noCase,
						NoExt:      true,
						AllowDots:  allowDots,
						AllowEmpty: allowEmpty,
					}
					affixPart, ok1 := minimatch3.CompilePart(tc.affix, partOpts)
					regexPart, ok2 := minimatch3.CompilePart(tc.regex, partOpts)
					if !ok1 || !ok2 {
						t.Fatalf("CompilePart failed for %q / %q", tc.affix, tc.regex)
					}
					for _, name := range names {
						if got, want := affixPart.Match(name), regexPart.Match(name); got != want {
							t.Errorf("CompilePart(%q vs %q, %+v) on %q: got %v, want %v", tc.affix, tc.regex, partOpts, name, got, want)
						}
					}
				}
			}
		}
	}

	// Verify paths deeper than the stack split buffer (64 segments) still match identically.
	deepPath := strings.Repeat("dir/", 80) + "button.test.tsx"
	if !minimatch3.New("**/*.test.tsx", minimatch3.Options{}).Match(deepPath) {
		t.Fatalf("expected deep path (>64 segments) to match **/*.test.tsx")
	}

	// Verify literal `|`, `)`, `]` immediately after `*` preserve minimatch 3.1.5's
	// pre-clearStateChar emission order when extglobs are enabled, and normal
	// immediate-flush order when NoExt is true, matching MakeRe().Test on both.
	for _, tc := range []struct {
		pattern string
		name    string
		noExt   bool
		want    bool
	}{
		{"foo*|bar.ts", "foo|extra-bar.ts", false, true},
		{"foo*|bar.ts", "foo-extra|bar.ts", false, false},
		{"foo*|bar.ts", "foo|extra-bar.ts", true, false},
		{"foo*|bar.ts", "foo-extra|bar.ts", true, true},
		{"foo*)bar.ts", "foo)extra-bar.ts", false, true},
		{"foo*)bar.ts", "foo-extra)bar.ts", false, false},
		{"foo*]bar.ts", "foo]extra-bar.ts", false, true},
		{"foo*]bar.ts", "foo-extra]bar.ts", false, false},
	} {
		opts := minimatch3.Options{NoExt: tc.noExt}
		m := minimatch3.New(tc.pattern, opts)
		if got := m.Match(tc.name); got != tc.want {
			t.Errorf("Match(%q, %q, NoExt=%v) = %v, want %v", tc.pattern, tc.name, tc.noExt, got, tc.want)
		}
		if got := m.MakeRe().Test(tc.name); got != tc.want {
			t.Errorf("MakeRe(%q, NoExt=%v).Test(%q) = %v, want %v", tc.pattern, tc.noExt, tc.name, got, tc.want)
		}
	}
}

func TestMatchOverLongPattern(t *testing.T) {
	longest := strings.Repeat("a/", 32767) + "a"
	tooLong := strings.Repeat("a/", 32768) + "a"
	wideLongest := strings.Repeat("界", 65536)
	wideTooLong := strings.Repeat("界", 65537)

	tests := []struct {
		name    string
		pattern string
		path    string
		want    bool
	}{
		{name: "the longest pattern still compiles", pattern: longest, path: longest, want: true},
		{name: "negating the longest pattern still compiles", pattern: "!" + longest, path: "x", want: true},
		{name: "one code unit past matches nothing", pattern: tooLong, path: tooLong, want: false},
		{name: "negating one code unit past matches nothing either", pattern: "!" + tooLong, path: "x", want: false},
		{name: "the longest pattern of wide characters still compiles", pattern: wideLongest, path: wideLongest, want: true},
		{name: "one wide character past matches nothing", pattern: wideTooLong, path: wideTooLong, want: false},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := minimatch3.Match(test.pattern, test.path, minimatch3.Options{})
			if got != test.want {
				t.Errorf("Match(<%d bytes>, <%d bytes>) = %v, want %v", len(test.pattern), len(test.path), got, test.want)
			}
		})
	}
}

// TestMatchManyGlobstarSegments covers a pattern carrying more `**` than any rule
// would write. Dividing the path between them is a search, and one that misses
// explores every division, so the answer has to come from a walk that
// remembers where it has already failed rather than from raw backtracking.
func TestMatchManyGlobstarSegments(t *testing.T) {
	parts := make([]string, 0, 32)
	for i := range 32 {
		parts = append(parts, string(rune('a'+i%26))+strconv.Itoa(i))
	}
	path := strings.Join(parts, "/")

	globstarPattern := strings.TrimSuffix(strings.Repeat("**/", 16), "/")

	tests := []struct {
		name    string
		pattern string
		want    bool
	}{
		{name: "a miss on the last part", pattern: globstarPattern + "/zz", want: false},
		{name: "a hit on the last part", pattern: globstarPattern + "/" + parts[len(parts)-1], want: true},
		{name: "a miss in the middle", pattern: globstarPattern + "/zz/**", want: false},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			start := time.Now()
			got := minimatch3.Match(test.pattern, path, minimatch3.Options{})
			if got != test.want {
				t.Errorf("Match(%q, %q) = %v, want %v", test.pattern, path, got, test.want)
			}
			if elapsed := time.Since(start); elapsed > 5*time.Second {
				t.Errorf("Match(%q, %q) took %s, want a walk that does not backtrack exponentially", test.pattern, path, elapsed)
			}
		})
	}
}

// TestBraceExpand pins the brace expansion against brace-expansion 1.1.16,
// the version minimatch 3.1.5 resolves its `^1.1.7` dependency to.
func TestBraceExpand(t *testing.T) {
	tests := []struct {
		pattern string
		want    []string
	}{
		{"a{b,c}d", []string{"abd", "acd"}},
		{"a{b,}c", []string{"abc", "ac"}},
		{"a{0..3}d", []string{"a0d", "a1d", "a2d", "a3d"}},
		{"a{b,c{d,e}f}g", []string{"abg", "acdfg", "acefg"}},
		{"a{b,c}d{e,f}g", []string{"abdeg", "abdfg", "acdeg", "acdfg"}},
		{"a{01..3}d", []string{"a01d", "a02d", "a03d"}},
		{"a{3..1}d", []string{"a3d", "a2d", "a1d"}},
		{"a{0..6..2}d", []string{"a0d", "a2d", "a4d", "a6d"}},
		{"a{a..c}d", []string{"aad", "abd", "acd"}},
		{"a{-3..-1}d", []string{"a-3d", "a-2d", "a-1d"}},
		{"a{-03..-1}d", []string{"a-03d", "a-02d", "a-01d"}},
		// A step of zero counts as one.
		{"a{1..3..0}d", []string{"a1d", "a2d", "a3d"}},
		// An endpoint is the number JavaScript reads it as, which stops
		// counting in whole numbers past 2^53 but never wraps around: a step
		// that would carry the sequence past its end point ends it instead.
		{"a{2147483647..2147483648}d", []string{"a2147483647d", "a2147483648d"}},
		{"a{-2147483648..-2147483649}d", []string{"a-2147483648d", "a-2147483649d"}},
		{"{9223372036854770000..9223372036854775807..4096}", []string{"9223372036854770000", "9223372036854774000"}},
		{"{-9223372036854770000..-9223372036854775807..4096}", []string{"-9223372036854770000", "-9223372036854774000"}},
		// The `{a},b}` rewrite starts over at the top level, where an
		// expansion that reduces to nothing drops out.
		{"{{}},}", []string{"{}}"}},
		{"{{}},,a}", []string{"{}}", "a"}},
		// The `}` that rewrite looks for has to be on the comma's own line.
		{"a{b}c,\n}", []string{"a{b}c,\n}"}},
		// Invalid sets are left alone.
		{"a{2..}b", []string{"a{2..}b"}},
		{"a{b}c", []string{"a{b}c"}},
		{"a{b,c}", []string{"ab", "ac"}},
		{`a\{b,c}d`, []string{"a{b,c}d"}},
		{"x{{a,b}}y", []string{"x{a}y", "x{b}y"}},
	}

	for _, test := range tests {
		t.Run(test.pattern, func(t *testing.T) {
			got := minimatch3.BraceExpand(test.pattern)
			if len(got) != len(test.want) {
				t.Fatalf("BraceExpand(%q) = %q, want %q", test.pattern, got, test.want)
			}
			for i := range got {
				if got[i] != test.want[i] {
					t.Fatalf("BraceExpand(%q) = %q, want %q", test.pattern, got, test.want)
				}
			}
		})
	}
}

func TestCompilePart(t *testing.T) {
	if _, ok := minimatch3.CompilePart("a/b", minimatch3.PartOptions{AllowDots: true, NoExt: true}); ok {
		t.Fatal("CompilePart should reject segments containing '/'")
	}
	opts := minimatch3.PartOptions{NoCase: true, NoExt: true, AllowDots: true, AllowEmpty: true}
	for _, tc := range []struct {
		segment string
		opts    minimatch3.PartOptions
		name    string
		want    bool
	}{
		{"*", opts, "", true},
		{"*", opts, ".", true},
		{"*", opts, "..", true},
		{"*", opts, "\n", true},
		{"*", minimatch3.PartOptions{NoCase: true, NoExt: true, AllowDots: true, AllowEmpty: false}, "", false},
		{"*", minimatch3.PartOptions{NoCase: true, NoExt: true, AllowDots: true, AllowEmpty: false}, "a", true},
		{"*", minimatch3.PartOptions{NoCase: true, NoExt: true, AllowDots: true, AllowEmpty: false}, "..", true},
		{"??", opts, "..", true},
		{"??", opts, "😀", true},
		{"?", opts, "😀", false},
		{"[!😀]", opts, "😀", false},
		{"[!😀]", opts, "a", true},
		{"[😀]", opts, "😀", false},
		{"*.js", opts, "\n.js", true},
		{"@scope", opts, "@SCOPE", true},
		{`\#foo`, opts, "#FOO", true},
		{`a\*b`, opts, "A*B", true},
		{`a\*b`, opts, "axb", false},
		{"", opts, "", true},
		{"", opts, "a", false},
		{"k", opts, "K", false},
	} {
		part, ok := minimatch3.CompilePart(tc.segment, tc.opts)
		if !ok {
			t.Fatalf("CompilePart(%q) failed unexpectedly", tc.segment)
		}
		if got := part.Match(tc.name); got != tc.want {
			t.Errorf("CompilePart(%q).Match(%q) = %v, want %v", tc.segment, tc.name, got, tc.want)
		}
	}

	strict := minimatch3.PartOptions{NoCase: true, NoExt: true, AllowDots: true, AllowEmpty: true, RejectMalformedClass: true}
	for _, malformed := range []string{
		"[!]", "[^]", "[]", "[abc", "[!abc", "[z-a]", "[z-a0-9]", "[!-z-a]", "[]z-a]", `[\!- ]`, "[😀-😁]", `[a\]`,
		`[a\-z-a]*`, `[a-\-]`, "[a--z]", "[0--]", "[[:unknown:]]*", "[[:DIGIT:]]*", "[[::]]*", "[[:digit:]",
		"[0-[:lower:]]*", "[a-[:digit:]]*", "[--[:lower:]]*", "[!]-[:lower:]]*", "[]-[:lower:]]*", "[[:digit:][:invalid:]]*",
	} {
		if _, ok := minimatch3.CompilePart(malformed, strict); ok {
			t.Errorf("CompilePart(%q, RejectMalformedClass=true) unexpectedly succeeded", malformed)
		}
	}
	for _, valid := range []struct {
		segment, name string
		want          bool
	}{
		{"[!a]", "b", true},
		{"[!a]", "a", false},
		{"[!- ]*", "[!- ].js", true},
		{"[!- ]*", "a.js", true},
		{"[!- ]*", "-.js", false},
		{"[!- ]*", " .js", false},
		{"[! -]*", "[!- ].js", true},
		{"[! -]*", "-.js", false},
		{"[!- a]*", "Apple", false},
		{"[!- a]*", "apple", false},
		{"[!- a]*", "-x", false},
		{"[!- a]*", " x", false},
		{"[!- a]*", "banana", true},
		{"[!-z]*", "Apple", true},
		{"[!-z]*", "Zebra", false},
		{"[!-z]*", "-x", false},
		{"[^- a]*", "Apple", false},
		{"[^-z]*", "Apple", true},
		{`[!]a\-z]*`, "-private", false},
		{`[!]a\-z]*`, "apple", false},
		{`[!]a\-z]*`, "Apple", false},
		{`[!]a\-z]*`, "zebra", false},
		{`[!]a\-z]*`, "]x", false},
		{`[!]a\-z]*`, "beta", true},
		{`[\--0]*`, ".x", true},
		{`[\--0]*`, "1x", false},
		{`[a!-\-]*`, "$x", true},
		{`[a!-\-]*`, "bx", false},
		{"[---]*", "-x", true},
		{"[---]*", "ax", false},
		{"[!-\n]", "a", true},
		{"[!-\n]", "-", false},
		{"[!-\n]", "\n", false},
		{"[!]]", "a", true},
		{"[!]]", "]", false},
		{"[^]]", "a", true},
		{"[^]]", "]", false},
		{"[!][:digit:]]*", "1]", false},
		{"[!][:digit:]]*", "1", false},
		{"[!][:digit:]]*", "]", false},
		{"[!][:digit:]]*", "a]", true},
		{"[!][:digit:]]*", "a", true},
		{"[[:digit:]]*", "1", true},
		{"[[:digit:]]*", "a", false},
		{"[[:lower:]]*", "A", true},
		{"[[:upper:]]*", "a", true},
		{"[[:blank:]-a]*", " ", true},
		{"[[:blank:]-a]*", "\t", true},
		{"[[:blank:]-a]*", "-", true},
		{"[[:blank:]-a]*", "a", true},
		{"[[:blank:]-a]*", "A", true},
		{"[[:blank:]-a]*", "0", false},
		{"[[:digit:]-z]*", "1", true},
		{"[[:digit:]-z]*", "-", true},
		{"[[:digit:]-z]*", "z", true},
		{"[[:digit:]-z]*", "a", false},
		{"[[:digit:]-[:lower:]]*", "1", true},
		{"[[:digit:]-[:lower:]]*", "-", true},
		{"[[:digit:]-[:lower:]]*", "a", true},
		{"[[:digit:]--z]*", "a", true},
		{"[[:punct:]]*", "-", true},
		{"[[:punct:]]*", "]", true},
		{"[[:punct:]]*", "[", true},
		{"[[:punct:]]*", "a", false},
		{"[-[:lower:]]*", "-", true},
		{"[-[:lower:]]*", "a", true},
		{"[!-[:lower:]]*", "-", false},
		{"[!-[:lower:]]*", "a", false},
		{"[!-[:lower:]]*", "0", true},
		{"[a-z-[:digit:]]*", "-", true},
		{"[a-z-[:digit:]]*", "1", true},
		{"[a-z-[:digit:]]*", "a", true},
		{`[\[:digit:]]*`, "[]", true},
		{`[\[:digit:]]*`, "1", false},
		{"[[:a]b[:digit:]]*", "[b:]", true},
		{"[[:a]b[:digit:]]*", "ab1", false},
		{"[[:]]*", "[]", true},
		{"[[:]]*", "[", false},
		{`[\@]*`, "@x", true},
		{`\@*`, "@foo", true},
		{"[!😀]", "😀", false},
		{"[!😀]", "a", true},
		{`\[abc`, "[abc", true},
		{`\[!]`, "[!]", true},
		{"[]a]", "]", true},
		{"[]a]", "a", true},
		{`[a\]b]`, "]", true},
		{`[!\]]`, "a", true},
		{`[!\]]`, "]", false},
		{"a]b", "a]b", true},
	} {
		part, ok := minimatch3.CompilePart(valid.segment, strict)
		if !ok {
			t.Fatalf("CompilePart(%q, RejectMalformedClass=true) failed unexpectedly", valid.segment)
		}
		if got := part.Match(valid.name); got != valid.want {
			t.Errorf("CompilePart(%q).Match(%q) = %v, want %v", valid.segment, valid.name, got, valid.want)
		}
	}

	strictCase := minimatch3.PartOptions{NoCase: false, NoExt: true, AllowDots: true, AllowEmpty: true, RejectMalformedClass: true}
	for _, tc := range []struct {
		segment, name string
		want          bool
	}{
		{"[[:lower:]]*", "a", true},
		{"[[:lower:]]*", "A", false},
		{"[[:upper:]]*", "A", true},
		{"[[:upper:]]*", "a", false},
		{"[!- a]*", "Apple", true},
		{"[!- a]*", "apple", false},
	} {
		part, ok := minimatch3.CompilePart(tc.segment, strictCase)
		if !ok {
			t.Fatalf("CompilePart(%q, NoCase=false) failed unexpectedly", tc.segment)
		}
		if got := part.Match(tc.name); got != tc.want {
			t.Errorf("CompilePart(%q, NoCase=false).Match(%q) = %v, want %v", tc.segment, tc.name, got, tc.want)
		}
	}

	// Default minimatch 3.1.5 mode must preserve its escaped-`@` behavior
	// (unchanged by Git-specific RejectMalformedClass rules).
	for _, tc := range []struct {
		pattern, path string
		opts          minimatch3.Options
		want          bool
	}{
		{`[\@]scope/*`, `[@]scope/pkg`, minimatch3.Options{}, true},
		{`[\@]scope/*`, `@scope/pkg`, minimatch3.Options{}, false},
		{`a\@*`, `a*@`, minimatch3.Options{NoCase: true}, true},
		{`a\@*`, `a@*`, minimatch3.Options{NoCase: true}, false},
		{`\@(`, `(@`, minimatch3.Options{NoCase: true}, true},
		{`\@(`, `@(`, minimatch3.Options{NoCase: true}, false},
	} {
		if got := minimatch3.Match(tc.pattern, tc.path, tc.opts); got != tc.want {
			t.Errorf("Match(%q, %q, %+v) = %v, want %v", tc.pattern, tc.path, tc.opts, got, tc.want)
		}
	}
	if _, ok := minimatch3.New(`a\b`, minimatch3.Options{NoCase: true}).Literal(); ok {
		t.Errorf("New(`a\\b`, NoCase:true).Literal() unexpectedly succeeded")
	}
}

func TestCompileLiteralPart(t *testing.T) {
	for _, tc := range []struct {
		literal string
		noCase  bool
		name    string
		want    bool
	}{
		{"lib[1]", false, "lib[1]", true},
		{"lib[1]", false, "lib1", false},
		{"lib[1]", true, "LIB[1]", true},
		{"lib[1]", true, "lib1", false},
		{"中文 space[1]", true, "中文 SPACE[1]", true},
		{"中文 space[1]", true, "中文 space1", false},
		{"Ä[a]", true, "ä[A]", true},
		{"k", true, "K", false},
	} {
		part := minimatch3.CompileLiteralPart(tc.literal, tc.noCase)
		if got := part.Match(tc.name); got != tc.want {
			t.Errorf("CompileLiteralPart(%q, %v).Match(%q) = %v, want %v", tc.literal, tc.noCase, tc.name, got, tc.want)
		}
	}
}

func BenchmarkMatch(b *testing.B) {
	for _, test := range []struct{ name, pattern, path string }{
		{"literal", "src/components/Button.tsx", "src/components/Button.tsx"},
		{"ascii", "src/**/*.ts", "src/components/button.ts"},
		{"long_ascii", "**/*.ts", "src/" + strings.Repeat("component", 24) + ".ts"},
		{"bmp", "src/**/*.ts", "src/组件/按钮.ts"},
		{"astral", "src/**/*.ts", "src/😀/button.ts"},
		{"extglob", "src/@(??|cli).ts", "src/😀.ts"},
	} {
		b.Run(test.name, func(b *testing.B) {
			matcher := minimatch3.New(test.pattern, minimatch3.Options{})
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				matcher.Match(test.path)
			}
		})
	}
}

func BenchmarkNew(b *testing.B) {
	for _, test := range []struct {
		name    string
		pattern string
		opts    minimatch3.Options
	}{
		{"star_ext", "**/*.ts", minimatch3.Options{}},
		{"affix_star", "src/prefix-*.test.tsx", minimatch3.Options{}},
		{"affix_star_nocase", "src/*.ts", minimatch3.Options{NoCase: true}},
		{"literal_path", "src/components/Button.tsx", minimatch3.Options{}},
		{"braces", "src/**/*.{ts,tsx,js,jsx}", minimatch3.Options{}},
		{"long_parse_source", "src/" + strings.Repeat("a?", 200), minimatch3.Options{}},
	} {
		b.Run(test.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				_ = minimatch3.New(test.pattern, test.opts)
			}
		})
	}
}

func BenchmarkMatchNoCaseLiteral(b *testing.B) {
	matcher := minimatch3.New("src/components/ButtonComponent.tsx", minimatch3.Options{NoCase: true})
	b.ReportAllocs()
	for b.Loop() {
		if !matcher.Match("SRC/COMPONENTS/buttoncomponent.TSX") {
			b.Fatal("unexpected mismatch")
		}
	}
}

func TestMatcherExpansionAndPartCounts(t *testing.T) {
	var nilMatcher *minimatch3.Matcher
	if got := nilMatcher.ExpansionCount(); got != 0 {
		t.Fatalf("nil ExpansionCount() = %d, want 0", got)
	}
	if got := nilMatcher.CompiledPartCount(); got != 0 {
		t.Fatalf("nil CompiledPartCount() = %d, want 0", got)
	}

	tests := []struct {
		pattern    string
		expansions int
		parts      int
	}{
		{"", 0, 0},
		{"**/src/*.ts", 1, 3},
		{"**/*.{ts,tsx}", 2, 4},
		{"src/{a,b}/{c,d,e}/*.ts", 6, 24},
	}
	for _, tt := range tests {
		m := minimatch3.New(tt.pattern, minimatch3.Options{PreserveWhitespace: true})
		if got := m.ExpansionCount(); got != tt.expansions {
			t.Errorf("%q: ExpansionCount() = %d, want %d", tt.pattern, got, tt.expansions)
		}
		if got := m.CompiledPartCount(); got != tt.parts {
			t.Errorf("%q: CompiledPartCount() = %d, want %d", tt.pattern, got, tt.parts)
		}
	}
}
