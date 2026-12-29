// cspell:ignore globrex
package nodeutil

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
	esregexp "github.com/web-infra-dev/rslint/internal/utils/ecmascript/regexp"
)

// Reference: globrex 0.1.2 with {globstar: true}, as used by eslint-plugin-n.
func TestCompileGlob(t *testing.T) {
	for _, tc := range []struct {
		pattern, name string
		want          bool
	}{
		{"*", "", true},
		{"*", "foo", true},
		{"*", "a/b", false},
		{"*", ".", true},
		{"**", "../foo", true},
		{"**", "a/../b", true},
		{"pkg/*", "pkg/", true},
		{"pkg/*", "pkg/a/b", false},
		{"pkg/**", "pkg/a/b", true},
		{"pkg/**", "pkg/", true},
		{"pkg/**", "pkg", false},
		{"pkg/**/file", "pkg/file", true},
		{"pkg/**/file", "pkg/a/file", true},
		{"pkg/**/file", "pkg/.hidden/file", true},
		{"pkg/**/file", "pkg/../file", true},
		{"pkg/***", "pkg/a/b", true},
		{"pkg/a**b", "pkg/a/x/b", false},
		{"pkg/a**b", "pkg/a-long-b", true},
		{"a//b", "a/b", true},
		{"a//b", "a//b", true},
		{"a/b", "a//b", false},
		{"file?", "files", false},
		{"file?", "file?", true},
		{"[ab]", "a", false},
		{"[ab]", "[ab]", true},
		{"{a,b}", "{a,b}", true},
		{"{a,b}", "a", false},
		{"@(a|b)", "@(a|b)", true},
		{"@(a|b)", "a", false},
		{"!(a)", "!(a)", true},
		{"a\\*", "a\\file", true},
		{"a\\*", "a*", false},
		{"#name", "#name", true},
		{" name ", " name ", true},
		{" name ", "name", false},
		{"模块/*", "模块/💡", true},
		{"\xed\xa0\xbd*", "💡", true},
		{"*\xed\xb2\xa1", "💡", true},
		{"*\xed\xa0\xbd", "\xed\xa0\xbd", true},
		{"\xed\xa0\xbd*", "�", false},
		{"*\xed\xa0\xbd", "\xed\xb0\x80", false},
		{"💡*", "\xed\xa0\xbd\xed\xb2\xa1", true},
		{"*", "\n", true},
		{"name", "name\n", false},
		{"$+^|(){}[]?\\", "$+^|(){}[]?\\", true},
		{"a*\nb", "a\nb", true},
		{"a/", "a/", true},
		{"a/", "a", false},
		{"", "", true},
		{"", "\n", false},
		// ASCII vs non-ASCII fast paths and surrogate boundaries.
		{"pkg/*", "pkg/foo.ts", true},
		{"pkg/*", "pkg/💡", true},
		{"pkg/*", "pkg/\xed\xa0\xbd", true},
		{"src/**/*.ts", "src/a/b/c.ts", true},
		{"src/**/*.ts", "src/a/b/c.js", false},
		{"src/**/*.ts", "src/模块/c.ts", true},
		{"\x00*", "\x00abc", true},
		{"\x00*", "abc", false},
		{"模块/*", "pkg/foo.ts", false},
		{"模块/**", "src/a/b.ts", false},
		{"💡*", "ascii", false},
		{"模块/exact", "模块/exact", true},
		{"模块/exact", "ascii", false},
	} {
		if got := CompileGlob(tc.pattern).Match(tc.name); got != tc.want {
			t.Errorf("CompileGlob(%q).Match(%q) = %v, want %v", tc.pattern, tc.name, got, tc.want)
		}
	}
}

func TestCompileGlobEquivalenceWithESRegExp(t *testing.T) {
	// Reference globrex 0.1.2 compiler backed directly by esregexp.
	compileRef := func(pattern string) *esregexp.RegExp {
		units := ecmascript.StringCodeUnitRunes(pattern)
		var source strings.Builder
		source.WriteByte('^')
		for i := 0; i < len(units); i++ {
			switch c := units[i]; c {
			case '*':
				start := i
				for i+1 < len(units) && units[i+1] == '*' {
					i++
				}
				if i > start && (start == 0 || units[start-1] == '/') && (i+1 == len(units) || units[i+1] == '/') {
					source.WriteString(`(?:[^/]*(?:/|$))*`)
					i++
				} else {
					source.WriteString(`[^/]*`)
				}
			case '/':
				source.WriteByte('/')
				if i+1 < len(units) && units[i+1] == '/' {
					source.WriteByte('?')
				}
			default:
				if c > 0x7f {
					fmt.Fprintf(&source, `\u%04x`, c)
					continue
				}
				if strings.ContainsRune(`\^$.+?()[]{}|`, c) {
					source.WriteByte('\\')
				}
				source.WriteByte(byte(c))
			}
		}
		source.WriteByte('$')
		return esregexp.MustCompile(source.String(), "")
	}

	patterns := []string{
		"*", "**", "***", "**/*", "**/**", "/**", "/**/", "a/**", "a/**/", "a**/",
		"a//b", "a///b", "a///*b", "**//b", "a/*//*", "a*b*c", "a*b*c*d",
		"src/**/internal/*.ts", "src/**/*", "*/a/*", "*a*b", "foo/bar",
		"pkg/**/**/x", "a/*/b/*/c", "a//b//c//d",
		"*a*", "*a*b*", "**/*a*", "*/*a*", "**/*a*b", "*a*/*b*",
		"**/a/**/b", "**/a/b/**/c", "a/**/b/**", "a/**/b/**/c", "a/**/b/*",
		"**/a/", "a/**/*/", "a/**//", "a/**//b", "a/**//**", "**//", "**//**",
		"/**//*", "/*/", "ab*bc", "a*a*a", "**a*", "a**b", "a*b**c*",
		"**/a/b/**", "**/a/b", "a/b/**", "**/a/b/**/c/d/**", "**/a/b/**/c/d",
		"**/a*/b/**", "**/a/b*/**", "**/a*/b*/**", "a/**/b*/c/**/d",
		"**//a/**", "**/a/b/**//",
	}
	inputs := []string{
		"", "/", "//", "///", "a", "b", "aa", "aaa", "ab", "abc", "abbc",
		"a/b", "a//b", "a///b", "a////b", "/a", "a/", "/a/", "a//", "/a/b", "/a//b",
		"/a/b/", "xa/b", "xa/b/", "a/bx", "a/bx/", "a/a/b", "a/a/b/", "x/a/b/y",
		"x/a/b/", "/a/b/c", "a/b//", "x//a/y", "a/b/c/d/", "a1/b/", "x/a1/b/y",
		"/b", "x/b", "a/x/b", "a/x//b", "a/x/y", "a/x/", "a/x//", "a/x//y", "a/b/",
		"a/b/c", "a/b/y", "a/x/b/y", "a/x/b/", "a/a/b/c", "x/a/b/y/c", "a/b/b/c",
		"a-b-c", "a-b-c-d", "x-a-y", "x-a-y-b", "ba", "aa-bb", "aa/bb", "aa/bb/cc",
		"src/internal/foo.ts", "src/a/b/internal/foo.ts", "src/a/internal/b/foo.ts",
		"src/a/internal/foo.js", "a/foo/b/bar/c", "a/b/c/d", "a//b//c//d",
		"pkg/x", "pkg/y/z/x", "pkg/💡", "a/\xed\xa0\xbd/b", "a/\n/b", "💡a💡",
	}

	for _, pattern := range patterns {
		matcher := CompileGlob(pattern)
		ref := compileRef(pattern)
		for _, input := range inputs {
			got := matcher.Match(input)
			want := ref.TestRunes(ecmascript.StringCodeUnitRunes(input))
			if got != want {
				t.Errorf("CompileGlob(%q).Match(%q) = %v, want %v (ref)", pattern, input, got, want)
			}
		}
	}
}

func TestCompileGlobLinearTimeMultiStar(t *testing.T) {
	// Regression: multi-star patterns in a single segment or across globstar
	// wildcards must not perform quadratic scanning on long inputs.
	longA := strings.Repeat("a", 256*1024)
	cases := []struct {
		pattern string
		input   string
		want    bool
	}{
		{"*a*", longA + "/b", false},
		{"*a*b", longA + "/b", false},
		{"*a*", longA, true},
		{"a*b*c", "a" + strings.Repeat("b", 256*1024) + "/c", false},
		{"**/*a*", longA + "/b", false},
		{"*/*a*", "x/" + longA + "/b", false},
		{"**/a/**/b", strings.Repeat("a/", 64*1024) + "c", false},
	}

	start := time.Now()
	for _, tc := range cases {
		if got := CompileGlob(tc.pattern).Match(tc.input); got != tc.want {
			t.Errorf("CompileGlob(%q).Match(<len %d>) = %v, want %v", tc.pattern, len(tc.input), got, tc.want)
		}
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("multi-star glob matching took %v, expected linear time", elapsed)
	}

	multiStar := CompileGlob("src/**/internal/*a*.ts")
	if allocs := testing.AllocsPerRun(100, func() {
		if !multiStar.Match("src/x/y/internal/bab.ts") {
			t.Fatal("expected glob match")
		}
	}); allocs != 0 {
		t.Fatalf("multi-star ASCII glob Match allocated %v times, want 0", allocs)
	}
}

func TestCompileGlobRepeatedMiddleRunLinearTime(t *testing.T) {
	// Regression: long literal middle runs between globstar wildcards must
	// scan in O(N + M) via stdlib strings.Index rather than O(N * M) segment
	// restarts.
	pattern := "**/" + strings.Repeat("a/", 1024) + "b/**"
	name := strings.Repeat("a/", 256<<10)
	matcher := CompileGlob(pattern)
	if matcher.ascii == nil {
		t.Fatal("expected literal middle-run glob to use ASCII fast path")
	}

	start := time.Now()
	if matcher.Match(name) {
		t.Fatal("expected missing final segment not to match")
	}
	if elapsed := time.Since(start); elapsed >= 50*time.Millisecond {
		t.Fatalf("non-matching repeated middle run took %v, want < 50ms", elapsed)
	}

	matchInput := name + "b/end"
	start = time.Now()
	if !matcher.Match(matchInput) {
		t.Fatal("expected repeated middle run with trailing b/end to match")
	}
	if elapsed := time.Since(start); elapsed >= 50*time.Millisecond {
		t.Fatalf("matching repeated middle run took %v, want < 50ms", elapsed)
	}

	litMiddle := CompileGlob("**/a/b/**")
	if litMiddle.ascii == nil {
		t.Fatal("expected **/a/b/** to use ASCII fast path")
	}
	for _, tc := range []struct {
		name string
		want bool
	}{
		{"a/b", false},
		{"a/b/", true},
		{"/a/b", false},
		{"/a/b/", true},
		{"xa/b", false},
		{"xa/b/", false},
		{"a/bx", false},
		{"a/bx/", false},
		{"a/a/b", false},
		{"a/a/b/", true},
		{"a/a/b/c", true},
		{"x/a/b/y", true},
	} {
		if got := litMiddle.Match(tc.name); got != tc.want {
			t.Errorf("CompileGlob(\"**/a/b/**\").Match(%q) = %v, want %v", tc.name, got, tc.want)
		}
	}
	if allocs := testing.AllocsPerRun(100, func() {
		if !litMiddle.Match("x/a/b/y") {
			t.Fatal("expected glob match")
		}
	}); allocs != 0 {
		t.Fatalf("literal middle-run ASCII glob Match allocated %v times, want 0", allocs)
	}

	// Multi-segment wildcard middle runs fall back to the time-limited esregexp engine.
	wildcardMiddle := CompileGlob("**/a*/b/**")
	if wildcardMiddle.ascii != nil || wildcardMiddle.expression == nil {
		t.Fatal("expected **/a*/b/** to fall back to esregexp")
	}
	for _, tc := range []struct {
		name string
		want bool
	}{
		{"a/b", false},
		{"a/b/", true},
		{"ax/b/y", true},
		{"x/a123/b/y", true},
		{"xa/b/y", false},
		{"a/bx/y", false},
	} {
		if got := wildcardMiddle.Match(tc.name); got != tc.want {
			t.Errorf("CompileGlob(\"**/a*/b/**\").Match(%q) = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestParseRestrictionsCachingAndConcurrency(t *testing.T) {
	options := []any{[]any{
		"fs",
		map[string]any{"name": []any{"lodash/*", "!lodash/fp", "模块/*"}, "message": "Use safe helpers."},
	}}
	fc := rule.NewFileCache()
	fc.Options = new(rule.OptionCache)
	ctx := (rule.RuleContext{}).WithFileCache(fc)

	first := ParseRestrictions(ctx, options)
	second := ParseRestrictions(ctx, options)
	if len(first) != 2 || len(second) != 2 || &first[0] != &second[0] {
		t.Fatalf("expected ParseRestrictions to return cached slice for identical options")
	}

	if allocs := testing.AllocsPerRun(100, func() {
		if len(ParseRestrictions(ctx, options)) != 2 {
			t.Fatal("unexpected restrictions length")
		}
	}); allocs != 0 {
		t.Fatalf("warm ParseRestrictions allocated %v times, want 0", allocs)
	}

	// Verify concurrent Match calls on cached GlobMatchers (ASCII + non-ASCII) are race-free.
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			r := ParseRestrictions(ctx, options)
			for range 100 {
				if r.Match("fs", func() string { return "" }) == nil {
					t.Error("expected fs to match")
				}
				if r.Match("lodash/debounce", func() string { return "" }) == nil {
					t.Error("expected lodash/debounce to match")
				}
				if r.Match("lodash/fp", func() string { return "" }) != nil {
					t.Error("expected !lodash/fp negation to exclude lodash/fp")
				}
				if r.Match("模块/💡", func() string { return "" }) == nil {
					t.Error("expected non-ASCII glob to match")
				}
				if r.Match("react", func() string { return "" }) != nil {
					t.Error("expected react not to match")
				}
			}
		})
	}
	wg.Wait()
}
