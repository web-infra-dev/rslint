package globmatch

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/bmatcuk/doublestar/v4"
)

func TestCompiledMatchesDoublestarParity(t *testing.T) {
	patterns := []string{
		"",
		"**",
		"**/**",
		"**/*",
		"*",
		"*.log",
		"dist-*",
		"dist",
		"packages/app/dist",
		"/dist",
		"foo/**",
		"foo/**/*",
		"foo/**/*.ts",
		"packages/app/**/tmp",
		"a/b/**/b",
		"/foo/**/bar",
		"**/dist",
		"**/dist-*",
		"**/*.log",
		"**/dist/**",
		"**/dist/**/*",
		"**/dist/**/*.ts",
		"**/a/b/**/*.log",
		"packages/*/temp",
		"report.[0-9]*.json",
		"**/literal[*].ts",
		"a/**/**",
		"foo//**/bar",
		"/**/bar",
		"bad\xff",
		"bad" + string(utf8.RuneError),
	}

	candidates := []string{
		"",
		"/",
		"a",
		"a/",
		"/a",
		"dist",
		"dist/",
		"/dist",
		"/dist/",
		"a/dist",
		"a/dist/",
		"a/dist/x",
		"a/dist/x.ts",
		"a/dist/.ts",
		"dist-a",
		"dist-",
		"dist-a/",
		"/dist-a",
		"a/dist-a",
		"a/dist-a/sub",
		"a.log",
		".log",
		"a/.log",
		"a/b.log",
		"a.log/",
		"foo",
		"foo/",
		"foo/a",
		"foo/a/",
		"foo/a.ts",
		"foo/.ts",
		"foo/sub/a.ts",
		"foo/bar",
		"/foo/bar",
		"/foo/x/bar",
		"foobar/a",
		"packages/app/tmp",
		"packages/app/x/y/tmp",
		"packages/app/tmp/sub",
		"packages/app/tmp/",
		"packages/app//tmp",
		"packages/app",
		"packages/app/dist",
		"packages/x/temp",
		"a/b",
		"a/b/b",
		"a/b/x/b",
		"a/b/x.log",
		"a/b/.log",
		"x/a/b/.log",
		"x/a/b/c.log",
		"report.1.json",
		"literal*.ts",
		"bad\xff",
		"bad" + string(utf8.RuneError),
	}

	seenKinds := make(map[Kind]bool)
	for _, pat := range patterns {
		compiled := Compile(pat)
		seenKinds[compiled.Kind()] = true
		for _, cand := range candidates {
			want := doublestar.MatchUnvalidated(pat, cand)
			if got := compiled.Match(cand); got != want {
				t.Fatalf("Compile(%q) [kind=%d].Match(%q) = %v, want %v", pat, compiled.Kind(), cand, got, want)
			}
			lastSlash := strings.LastIndexByte(cand, '/')
			baseName := cand[lastSlash+1:]
			if got := compiled.MatchSplit(cand, baseName, lastSlash); got != want {
				t.Fatalf("Compile(%q) [kind=%d].MatchSplit(%q) = %v, want %v", pat, compiled.Kind(), cand, got, want)
			}
		}
	}

	for _, kind := range []Kind{
		KindFallback,
		KindAny,
		KindAnyNonEmpty,
		KindLiteral,
		KindSubtree,
		KindStarSuffix,
		KindStarPrefix,
		KindAnyDepthSuffix,
		KindAnyDepthBasename,
		KindAnyDepthBasenamePrefix,
		KindDirAnyDepthBasename,
		KindDirAnyDepthSuffix,
		KindAnyDepthSubtree,
		KindAnyDepthDirSuffix,
	} {
		if !seenKinds[kind] {
			t.Errorf("expected Kind %d to be exercised by parity test", kind)
		}
	}

	// Pin empty-candidate behavior explicitly for wildcard-all shapes.
	if !Compile("**").Match("") {
		t.Fatal(`Compile("**").Match("") = false, want true`)
	}
	for _, pat := range []string{"**/**", "**/*"} {
		if Compile(pat).Match("") {
			t.Fatalf("Compile(%q).Match(%q) = true, want false", pat, "")
		}
		if Compile(pat).MatchSplit("", "", -1) {
			t.Fatalf("Compile(%q).MatchSplit(%q) = true, want false", pat, "")
		}
	}
}
