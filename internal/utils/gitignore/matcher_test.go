// cspell:ignore ignorecase
package gitignore

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"unsafe"
	"weak"
)

func TestMatcherExplicitPatterns(t *testing.T) {
	cases := []struct {
		patterns  []string
		path      string
		sensitive bool
		want      bool
	}{
		{[]string{"*.js\n!a.js"}, "b.js", false, false},
		{[]string{"*.js", "!a.js"}, "b.js", false, true},
		{[]string{"a\nb"}, "a\nb", false, true},
		{[]string{"[!b]oo.js"}, "foo.js", false, true},
		{[]string{"[^b]oo.js"}, "foo.js", false, true},
		{[]string{"[!b]oo.js"}, "!oo.js", false, true},
		{[]string{"[^b]oo.js"}, "^oo.js", false, true},
		{[]string{"[fb]oo.js"}, "foo.js", false, true},
		{[]string{"[!b]oo.js"}, "boo.js", false, false},
		{[]string{"[^b]oo.js"}, "boo.js", false, false},
		{[]string{"a\u00a0"}, "a\u00a0", false, true},
		{[]string{"a\t"}, "a\t", false, true},
		{[]string{"??.js"}, "😀.js", false, true},
		{[]string{"?.js"}, "😀.js", false, false},
		{[]string{"[😀].js"}, "😀.js", false, false},
		{[]string{"K.js", "[K].js"}, "K.js", false, false},
		{[]string{"K.js"}, "k.js", false, true},
		{[]string{" a"}, " a", false, true},
		{[]string{"a\u00a0"}, "a", false, false},
		{[]string{"a\n"}, "a", false, false},
		{[]string{"a\\\t"}, "a\t", false, true},
		{[]string{"a\\\u00a0"}, "a\u00a0", false, true},
		{[]string{"a\\  "}, "a ", false, true},
		{[]string{"a\\\\ "}, "a\\", false, true},
		{[]string{"\ufeff#a"}, "#a", false, false},
		{[]string{"\ufeff!a"}, "!a", false, false},
		{[]string{"a//b"}, "a/b", false, false},
		// Preserve glob meaning even where ignore 5 interprets regexp escapes.
		{[]string{`a\*`}, "a.js", false, false},
		{[]string{`a\*`}, "a*", false, true},
		{[]string{`a\?`}, "a?", false, true},
		{[]string{`a\b`}, "ab", false, true},
		{[]string{"[abc"}, "[abc", false, true},
		{[]string{"[z-a]"}, "[z-a]", false, true},
		{[]string{"[z-a0-9]"}, "0", false, false},
		{[]string{"**/a"}, "b\n/a", false, true},

		{[]string{"*.js"}, "nested/a.js", true, true},
		{[]string{"/*.js"}, "nested/a.js", true, false},
		{[]string{"build/", "!build/a.js"}, "build/a.js", true, true},
		{[]string{"build/*", "!build/a.js"}, "build/a.js", true, false},
		{[]string{"build/", "!build/", "build/drop.js"}, "build/drop.js", true, true},
		{[]string{"build/", "!build/", "build/drop.js"}, "build/keep.js", true, false},
		{[]string{"cache/"}, "cache", true, false},
		{[]string{"cache/"}, "cache/", true, true},
		{[]string{"cache/**"}, "cache", true, false},
		{[]string{"cache/**"}, "cache/file.js", true, true},
		{[]string{"cache/**/"}, "cache/", true, false},
		{[]string{"cache/**/"}, "cache/file.js", true, false},
		{[]string{"cache/**/"}, "cache/sub/", true, true},
		{[]string{"cache/**/"}, "cache/sub/file.js", true, true},
		{[]string{`\#literal`, `\!literal`, `trailing\ `, "# comment"}, "#literal", true, true},
		{[]string{`\#literal`, `\!literal`, `trailing\ `}, "!literal", true, true},
		{[]string{`trailing\ `}, "trailing ", true, true},
		{[]string{"*.JS"}, "a.js", false, true},
		{[]string{"*.JS"}, "a.js", true, false},
		{[]string{"**"}, "../a.js", true, false},
		{[]string{"**"}, "./a.js", true, false},
		{[]string{"**"}, "a//b.js", true, false},
		{[]string{"**"}, "/a.js", true, false},
		{[]string{"**"}, "", true, false},
	}
	for _, test := range cases {
		if got := NewMatcher(test.patterns, test.sensitive).Match(test.path); got != test.want {
			t.Errorf("patterns %q, path %q: got %v, want %v", test.patterns, test.path, got, test.want)
		}
	}
}

func TestMatcherFromText(t *testing.T) {
	for _, text := range []string{"*.js\n!a.js", "*.js\r\n!a.js"} {
		matcher := NewMatcherFromText(text, false)
		if !matcher.Match("b.js") || matcher.Match("a.js") {
			t.Errorf("text %q did not preserve separate rules", text)
		}
	}
}

// Validate intended glob meaning against Git, independently of ignore's
// JavaScript implementation. No path needs to exist for --no-index matching.
func TestMatcherGitPatternMeaning(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not installed")
	}
	directory := t.TempDir()
	if out, err := exec.Command(git, "init", "-q", "--template=", directory).CombinedOutput(); err != nil {
		t.Fatalf("git init: %s: %v", out, err)
	}
	cases := []struct {
		pattern string
		names   []string
	}{
		{"[!b]oo.js", []string{"foo.js", "boo.js", "!oo.js"}},
		{"[^b]oo.js", []string{"foo.js", "boo.js", "^oo.js"}},
		{`cli\*`, []string{"cli*", "cli.js"}},
		{`cli\?`, []string{"cli?", "cli1"}},
		{`a\b.js`, []string{"ab.js", "a.js"}},
		{"a\u00a0", []string{"a", "a\u00a0"}},
		{"a\t", []string{"a", "a\t"}},
		{"a\\\t", []string{"a ", "a\t"}},
		{"**/cli.js", []string{"dir/cli.js", "dir\n/cli.js"}},
		{"build/\n!build/a.js", []string{"build/a.js", "build/b.js"}},
		{"build/*\n!build/a.js", []string{"build/a.js", "build/b.js"}},
	}
	for _, test := range cases {
		t.Run(test.pattern, func(t *testing.T) {
			if err := os.WriteFile(filepath.Join(directory, ".gitignore"), []byte(test.pattern+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
			command := exec.Command(git, "-C", directory, "-c", "core.ignorecase=false", "-c", "core.excludesFile="+filepath.Join(directory, "no-global-excludes"), "check-ignore", "--no-index", "--stdin", "-z")
			command.Stdin = strings.NewReader(strings.Join(test.names, "\x00") + "\x00")
			output, err := command.Output()
			if err != nil {
				var exit *exec.ExitError
				if !errors.As(err, &exit) || exit.ExitCode() != 1 {
					t.Fatal(err)
				}
			}
			ignored := map[string]bool{}
			for _, name := range strings.Split(string(output), "\x00") {
				ignored[name] = true
			}
			matcher := NewMatcherFromText(test.pattern, true)
			for _, name := range test.names {
				if got := matcher.Match(name); got != ignored[name] {
					t.Errorf("%q: matcher=%v git=%v", name, got, ignored[name])
				}
			}
		})
	}
}

func TestMatcherScopedText(t *testing.T) {
	matcher := NewMatcherFromTextSources([]TextSource{
		{Text: "*.js\r\nblocked/\r\n"},
		{BaseDir: "sub", Text: "!keep.js\n/root-only.txt\n[!b]oo.txt\nliteral\\?.txt\ntrailing\\ \n\tname\t"},
		{BaseDir: "blocked", Text: "!keep.js"},
		{BaseDir: "lib[1]", Text: "hidden.txt"},
	}, false)
	for _, test := range []struct {
		path string
		want bool
	}{
		{"keep.js", true}, {"sub/keep.js", false}, {"sub/deep/keep.js", false},
		{"blocked/keep.js", true}, {"sub/root-only.txt", true}, {"sub/deep/root-only.txt", false},
		{"sub/foo.txt", true}, {"sub/boo.txt", false},
		{"sub/literal?.txt", true}, {"sub/literalX.txt", false},
		{"sub/trailing ", true}, {"sub/trailing", false}, {"sub/\tname\t", true},
		{"lib[1]/hidden.txt", true}, {"lib1/hidden.txt", false},
	} {
		if got := matcher.Match(test.path); got != test.want {
			t.Errorf("Match(%q) = %v, want %v", test.path, got, test.want)
		}
	}
}

func TestMatcherRejectMalformedClass(t *testing.T) {
	for _, tc := range []struct {
		name     string
		patterns []string
		ignored  []string
		kept     []string
	}{
		{
			name:     "empty negated and unclosed bracket classes match nothing",
			patterns: []string{"pkg/[!]", "pkg/[^]", "pkg/[]", "pkg/[abc", "pkg/[a/", "pkg/[a/b]", "pkg/[z-a]", "pkg/[!-z-a]*"},
			kept:     []string{"pkg/a", "pkg/!", "pkg/^", "pkg/[!]", "pkg/[^]", "pkg/[]", "pkg/[abc", "pkg/[a/", "pkg/[a/x", "pkg/[a/b]", "pkg/[z-a]", "pkg/[!-z-a].js"},
		},
		{
			name:     "negated class with leading hyphen matches like trailing hyphen",
			patterns: []string{"pkg/[!- ]*"},
			ignored:  []string{"pkg/[!- ].js", "pkg/a.js", "pkg/!.js"},
			kept:     []string{"pkg/-.js", "pkg/ .js"},
		},
		{
			name:     "negated class with literal leading right bracket",
			patterns: []string{"pkg/[!]]"},
			ignored:  []string{"pkg/a", "pkg/!"},
			kept:     []string{"pkg/]"},
		},
		{
			name:     "negated class with leading hyphen still folds case",
			patterns: []string{"pkg/[!- a]*"},
			ignored:  []string{"pkg/banana", "pkg/^x"},
			kept:     []string{"pkg/Apple", "pkg/apple", "pkg/-x", "pkg/ x"},
		},
		{
			name:     "escaped hyphen inside bracket class stays literal",
			patterns: []string{`pkg/[!]a\-z]*`},
			ignored:  []string{"pkg/beta"},
			kept:     []string{"pkg/-private", "pkg/a", "pkg/A", "pkg/z", "pkg/]x"},
		},
		{
			name:     "escaped hyphen before descending range skips malformed pattern",
			patterns: []string{`pkg/[a\-z-a]*`},
			kept:     []string{"pkg/beta", "pkg/a", "pkg/-"},
		},
		{
			name:     "POSIX character class inside negated bracket class",
			patterns: []string{"pkg/[!][:digit:]]*"},
			ignored:  []string{"pkg/a]", "pkg/a"},
			kept:     []string{"pkg/1]", "pkg/1", "pkg/]"},
		},
		{
			name:     "escaped bracket remains literal and valid classes still match",
			patterns: []string{`pkg/\[abc`, `pkg/\[!]`, "pkg/[!a]", "pkg/[!😀]"},
			ignored:  []string{"pkg/[abc", "pkg/[!]", "pkg/b"},
			kept:     []string{"pkg/😀"},
		},
		{
			name:     "malformed negation does not cancel an earlier match",
			patterns: []string{"pkg/*", "!pkg/[abc"},
			ignored:  []string{"pkg/[abc", "pkg/foo"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			matcher := NewMatcherWithOptions(tc.patterns, Options{
				AllowRelativePaths:   true,
				RejectMalformedClass: true,
			})
			for _, path := range tc.ignored {
				if !matcher.Match(path) {
					t.Errorf("Match(%q) = false, want true", path)
				}
			}
			for _, path := range tc.kept {
				if matcher.Match(path) {
					t.Errorf("Match(%q) = true, want false", path)
				}
			}
		})
	}
}

func TestMatcherAllowRelativePaths(t *testing.T) {
	cases := []struct {
		name      string
		patterns  []string
		sensitive bool
		ignored   []string
		kept      []string
	}{
		{
			name:     "trailing globstar excludes directory itself",
			patterns: []string{"shared/lib/**"},
			ignored:  []string{"shared/lib/internal", "shared/lib/a/b", "shared/lib//"},
			kept:     []string{"shared/lib", "shared/lib/"},
		},
		{
			name:     "trailing globstar with slash matches directory and contents",
			patterns: []string{"shared/lib/**/"},
			ignored:  []string{"shared/lib/", "shared/lib/x", "shared/lib/a/b"},
			kept:     []string{"shared/lib"},
		},
		{
			name:     "wildcard and repeated globstar with trailing slash",
			patterns: []string{"shared/lib*/**/"},
			ignored:  []string{"shared/lib/internal", "shared/lib-extra/a"},
			kept:     []string{"shared/lib"},
		},
		{
			name:     "consecutive globstar segments with trailing slash",
			patterns: []string{"shared/**/**/"},
			ignored:  []string{"shared/", "shared/lib", "shared/a/b"},
			kept:     []string{"shared"},
		},
		{
			name:     "globstar only and directory-only globstar",
			patterns: []string{"**/"},
			ignored:  []string{"/", "/index.js", "foo/", "a/b"},
			kept:     []string{"foo"},
		},
		{
			name:     "bare globstar matches root and relative paths",
			patterns: []string{"**"},
			ignored:  []string{"/", "foo", "../foo", "./foo", ".", ".."},
		},
		{
			name:     "rooted star requires non-empty segment",
			patterns: []string{"/*"},
			ignored:  []string{"a", "a/b", "..", "."},
			kept:     []string{"/", "/a"},
		},
		{
			name:     "repeated separators preserved",
			patterns: []string{"shared/lib/*"},
			ignored:  []string{"shared/lib/x"},
			kept:     []string{"shared/lib/", "shared/lib//"},
		},
		{
			name:     "relative patterns and paths",
			patterns: []string{"../foo", "**/my/relative-module"},
			ignored:  []string{"../foo", "../foo/bar", "../../my/relative-module", "./my/relative-module"},
			kept:     []string{"foo", "a/../foo"},
		},
		{
			name:     "unanchored matches absolute import path",
			patterns: []string{"foo"},
			ignored:  []string{"foo", "/foo", "../foo", "./foo"},
			kept:     []string{"bar"},
		},
		{
			name:     "directory-only negation cannot reopen excluded parent",
			patterns: []string{"shared/*/", "!shared/lib/**"},
			ignored:  []string{"shared/lib/", "shared/lib/x"},
			kept:     []string{"shared/lib"},
		},
		{
			name:     "negation cannot reopen child of excluded directory",
			patterns: []string{"foo", "!foo/bar"},
			ignored:  []string{"foo", "foo/bar"},
		},
		{
			name:     "negation re-includes directory itself",
			patterns: []string{"shared/*", "!shared/lib"},
			ignored:  []string{"shared/ui"},
			kept:     []string{"shared/lib", "shared/lib/x"},
		},
		{
			name:     "UTF-16 character classes and question marks",
			patterns: []string{"pkg/[!😀]", "pkg/??"},
			ignored:  []string{"pkg/a", "pkg/!", "pkg/ab", "pkg/😀"},
			kept:     []string{"pkg/a😀"},
		},
		{
			name:     "negated UTF-16 class does not match astral rune",
			patterns: []string{"pkg/[!😀]"},
			ignored:  []string{"pkg/a", "pkg/!"},
			kept:     []string{"pkg/😀"},
		},
		{
			name:     "odd trailing backslashes are ignored",
			patterns: []string{`a\`, `a\\\`, `a\\`},
			ignored:  []string{`a\`},
			kept:     []string{`a`, `a\\`, `a\\\`},
		},
		{
			name:      "case sensitivity respected",
			patterns:  []string{"Shared/Lib/"},
			sensitive: true,
			ignored:   []string{"Shared/Lib/x"},
			kept:      []string{"shared/lib/x", "SHARED/LIB/"},
		},
		{
			name:     "deep paths over stack buffer and repeated globstar segments",
			patterns: []string{"d0/**/d30/**/d70"},
			ignored:  []string{deepPath(71)},
			kept:     []string{deepPath(70)},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			matcher := NewMatcherWithOptions(tc.patterns, Options{
				CaseSensitive:      tc.sensitive,
				AllowRelativePaths: true,
			})
			for _, path := range tc.ignored {
				if !matcher.Match(path) {
					t.Errorf("Match(%q) = false, want true", path)
				}
			}
			for _, path := range tc.kept {
				if matcher.Match(path) {
					t.Errorf("Match(%q) = true, want false", path)
				}
			}
		})
	}
}

func TestMatcherCacheConcurrentAndBounded(t *testing.T) {
	// Exercise two-generation cache rotation beyond capacity and concurrent lookups under -race.
	patterns := make([]string, compiledPatternCacheMaxPerGen*2+32)
	for i := range patterns {
		patterns[i] = "pkg-" + string(rune('a'+i%26)) + "/" + strings.Repeat("x", i%7+1) + "/**"
	}
	done := make(chan struct{})
	for range 8 {
		go func() {
			defer func() { done <- struct{}{} }()
			m := NewMatcherWithOptions(patterns, Options{AllowRelativePaths: true})
			if !m.Match("pkg-a/x/internal") || m.Match("pkg-a/x") {
				t.Errorf("unexpected match result during concurrent cache access")
			}
		}()
	}
	for range 8 {
		<-done
	}
	if n := patternCache.Len(); n > 2*compiledPatternCacheMaxPerGen {
		t.Fatalf("patternCache.Len() = %d, exceeds 2*maxPerGen (%d)", n, 2*compiledPatternCacheMaxPerGen)
	}
}

func TestMatcherCachePromotionDoesNotRetainLookupBuffer(t *testing.T) {
	opts := Options{AllowRelativePaths: true}
	const target = "promotion-target-unique-sentinel/*.log"
	if _, ok := compileCachedPattern(target, "", opts); !ok {
		t.Fatal("failed to compile sentinel pattern")
	}
	// Rotate target into the previous generation.
	for i := range compiledPatternCacheMaxPerGen {
		p := "rot-" + string(rune('a'+i%26)) + "/" + strings.Repeat("p", i/26+1) + "/*.tmp"
		_, _ = compileCachedPattern(p, "", opts)
	}

	// Promote target using a lookup string sliced into a 1 MiB buffer.
	weakBuf := func() weak.Pointer[byte] {
		bigBuf := make([]byte, 1<<20)
		copy(bigBuf, target)
		lookup := unsafe.String(&bigBuf[0], len(target))
		if _, ok := compileCachedPattern(lookup, "", opts); !ok {
			t.Fatal("failed to promote sentinel pattern")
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
		t.Fatal("promoting gitignore cache entry retained caller's 1 MiB lookup buffer")
	}
}

func deepPath(segments int) string {
	parts := make([]string, segments)
	for i := range segments {
		parts[i] = "d" + string(rune('0'+i/10)) + string(rune('0'+i%10))
		if i < 10 {
			parts[i] = "d" + string(rune('0'+i))
		}
	}
	return strings.Join(parts, "/")
}

func BenchmarkMatcherDeepPathFirstDirHit(b *testing.B) {
	matcher := NewMatcherWithOptions([]string{"d0"}, Options{AllowRelativePaths: true})
	path := deepPath(64)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if !matcher.Match(path) {
			b.Fatal("expected match")
		}
	}
}

func BenchmarkMatcherNew10Patterns(b *testing.B) {
	patterns := []string{
		"shared/lib/**",
		"!shared/lib/public",
		"internal/*/",
		"@app/api/*",
		"!@app/api/enums",
		"**/legacy/**",
		"../private/*",
		"*.internal.js",
		"pkg/[!a]*/**",
		"legacy-dir/",
	}
	opts := Options{AllowRelativePaths: true}
	// Warm once as subsequent files in a lint run see cached compiled patterns.
	_ = NewMatcherWithOptions(patterns, opts)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_ = NewMatcherWithOptions(patterns, opts)
	}
}
