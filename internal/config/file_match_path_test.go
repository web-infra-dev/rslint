package config

import (
	"fmt"
	"math/rand"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

// These helpers freeze the pre-reuse path preparation. The lower-level glob
// and ignore evaluators are intentionally shared so this oracle isolates the
// behavior changed by fileMatchPath.
func preReusePositiveFilePatternMatched(filePath string, pattern string, cwd string) bool {
	normalizedPath := filePath
	if cwd != "" {
		normalizedPath = normalizePath(filePath, cwd)
	}
	normalizedPattern := normalizePattern(pattern)
	if MatchGlob(normalizedPattern, normalizedPath) {
		return true
	}
	if normalizedPath != filePath && MatchGlob(normalizedPattern, filePath) {
		return true
	}
	unixPath := strings.ReplaceAll(normalizedPath, "\\", "/")
	return unixPath != normalizedPath && MatchGlob(normalizedPattern, unixPath)
}

func preReuseSingleFilePatternMatched(filePath string, pattern string, cwd string) bool {
	negated := false
	for strings.HasPrefix(pattern, "!") {
		negated = !negated
		pattern = strings.TrimPrefix(pattern, "!")
	}
	matched := preReusePositiveFilePatternMatched(filePath, pattern, cwd)
	if negated {
		return !matched
	}
	return matched
}

func preReuseFileIgnored(filePath string, patterns []IgnorePattern, cwd string) bool {
	if cwd == "" {
		return isFileIgnoredNormalized(filePath, strings.ReplaceAll(filePath, "\\", "/"), patterns)
	}
	normalizedPath := normalizePath(filePath, cwd)
	unixPath := strings.ReplaceAll(normalizedPath, "\\", "/")
	if pathEscapesCwd(unixPath) && hasCaseInsensitivePattern(patterns) {
		normalizedPath = normalizePathWithCaseSensitivity(filePath, cwd, false)
		unixPath = strings.ReplaceAll(normalizedPath, "\\", "/")
	}
	return isFileIgnoredNormalized(normalizedPath, unixPath, patterns)
}

func TestFileMatchPathMatchesPreReuseBehavior(t *testing.T) {
	tests := []struct {
		name     string
		filePath string
		cwd      string
	}{
		{name: "posix within cwd", filePath: "/repo/src/app.ts", cwd: "/repo"},
		{name: "posix outside cwd", filePath: "/other/src/app.ts", cwd: "/repo"},
		{name: "relative normalized", filePath: "./src/../src/app.ts", cwd: "/repo"},
		{name: "empty cwd windows separators", filePath: `src\windows\app.ts`, cwd: ""},
		{name: "windows drive case", filePath: "C:/Users/Project/src/App.ts", cwd: "c:/users/project"},
		{name: "windows backslashes", filePath: `C:\Users\Project\src\App.ts`, cwd: `c:\users\project`},
		{name: "unc share case", filePath: "//SERVER/Share/Repo/src/App.ts", cwd: "//server/share/repo"},
		{name: "empty path", filePath: "", cwd: ""},
	}
	selectorPatterns := []string{
		"src/**/*.ts",
		"**/app.ts",
		"C:/Users/Project/src/*.ts",
		`src\windows\*.ts`,
		"!!src/**",
		"!!!**/*.test.ts",
		"",
	}
	ignoreSets := [][]IgnorePattern{
		nil,
		ParseIgnorePatterns([]string{"**/*.ts"}),
		ParseIgnorePatterns([]string{"src/**", "!src/app.ts"}),
	}
	caseInsensitive := ParseIgnorePatterns([]string{"SRC/GENERATED/**", "src/app.ts"})
	for index := range caseInsensitive {
		caseInsensitive[index].CaseInsensitive = true
	}
	ignoreSets = append(ignoreSets, caseInsensitive)

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			matchPath := newFileMatchPath(test.filePath, test.cwd)
			for _, pattern := range selectorPatterns {
				want := preReuseSingleFilePatternMatched(test.filePath, pattern, test.cwd)
				if got := matchPath.matchesSingle(pattern); got != want {
					t.Fatalf("selector %q: got %v, want %v", pattern, got, want)
				}
			}
			for _, patterns := range ignoreSets {
				want := preReuseFileIgnored(test.filePath, patterns, test.cwd)
				if got := matchPath.isIgnored(patterns); got != want {
					t.Fatalf("ignores %#v: got %v, want %v", patterns, got, want)
				}
			}
		})
	}
}

func TestFileIgnoreMatcherMatchesSequentialEvaluation(t *testing.T) {
	random := rand.New(rand.NewSource(0x51a7))
	literals := []string{
		"src/app.ts", "src/other.ts", "src/app.test.ts", "src/nested/app.ts",
		"", "src/", "src/中文.ts", "src/UPPER.ts", "src/name!.ts", "src/../root.ts",
	}
	otherPatterns := []string{
		"!src/app.ts", "!src/**/*.ts", "src/**", "src/*.{js,ts}",
		"src/[ab]*.ts", "src/?.ts", "src/[", "src/{", "src/\ufffd.ts", "src/\xff.ts",
	}
	targets := []struct{ path, cwd string }{
		{"/repo/src/app.ts", "/repo"},
		{"/repo/src/other.ts", "/repo"},
		{"/repo/src/app.test.ts", "/repo"},
		{"/repo/src/nested/app.ts", "/repo"},
		{"/repo/src/中文.ts", "/repo"},
		{"/repo/src/UPPER.ts", "/repo"},
		{"/repo/src/upper.ts", "/repo"},
		{"/repo/src/\xff.ts", "/repo"},
		{"/repo/root.ts", "/repo"},
		{"/other/src/app.ts", "/repo"},
		{"", ""},
		{`src\app.ts`, ""},
		{`C:\Repo\src\app.ts`, "C:/Repo"},
		{"//server/share/src/app.ts", "//server/share"},
	}
	for sample := range 300 {
		var raw []string
		for range 3 {
			for range 8 + random.Intn(8) {
				raw = append(raw, literals[random.Intn(len(literals))])
			}
			for range 1 + random.Intn(4) {
				raw = append(raw, otherPatterns[random.Intn(len(otherPatterns))])
			}
		}
		patterns := ParseIgnorePatterns(raw)
		matcher := newReusableFileIgnoreMatcher(raw)
		if matcher.literals == nil {
			t.Fatal("the differential corpus must exercise indexed literals")
		}
		for _, target := range targets {
			legacy := newFileMatchPath(target.path, target.cwd)
			prepared := newFileMatchPath(target.path, target.cwd)
			if got, want := matcher.isIgnored(&prepared), legacy.isIgnored(patterns); got != want {
				t.Fatalf("sample %d target %+v: got %v, want %v; patterns %q", sample, target, got, want, raw)
			}
		}
	}

	for _, unsupported := range []IgnorePattern{
		{Glob: "src/app.ts", GitPattern: true},
		{Glob: "src/app.ts", CaseInsensitive: true},
	} {
		patterns := append(ParseIgnorePatterns(literals), unsupported)
		matcher := newOneShotFileIgnoreMatcher(patterns)
		if matcher.literals != nil {
			t.Fatalf("special path semantics must use the unindexed matcher: %+v", unsupported)
		}
		for _, target := range targets {
			legacy := newFileMatchPath(target.path, target.cwd)
			direct := newFileMatchPath(target.path, target.cwd)
			if got, want := matcher.isIgnored(&direct), legacy.isIgnored(patterns); got != want {
				t.Fatalf("unsupported %+v target %+v: got %v, want %v", unsupported, target, got, want)
			}
		}
	}
}

func literalFileIgnoresForTest(count int) []string {
	patterns := make([]string, count)
	for index := range patterns {
		patterns[index] = fmt.Sprintf("src/generated/file%d.ts", index)
	}
	return patterns
}

func TestFileIgnoreMatcherOrderedOverrides(t *testing.T) {
	literals := literalFileIgnoresForTest(8)
	target := literals[0]
	for _, test := range []struct {
		name     string
		patterns []string
		path     string
		cwd      string
		want     bool
	}{
		{"literal hit", literals, target, "", true},
		{"literal miss", literals, "src/other.ts", "", false},
		{"literal is not a directory block", literals, target + "/child.ts", "", false},
		{"trailing separator", literals, target + "/", "", false},
		{"case remains significant", literals, strings.ToUpper(target), "", false},
		{"unix fallback", literals, strings.ReplaceAll(target, "/", `\`), "", true},
		{"relative normalization", literals, "/repo/src/../" + target, "/repo", true},
		{"later negation", slices.Concat(literals, []string{"!" + target}), target, "", false},
		{"earlier negation", slices.Concat([]string{"!" + target}, literals), target, "", true},
		{"later literal segment", slices.Concat(literals, []string{"!**/*.ts"}, literals), target, "", true},
		{"earlier glob survives literal miss", slices.Concat([]string{"src/**"}, literals), "src/other.ts", "", true},
		{"later negated glob", slices.Concat(literals, []string{"!src/**"}), target, "", false},
		{"later positive glob", slices.Concat(literals, []string{"!" + target, "src/**"}), target, "", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			matcher := newReusableFileIgnoreMatcher(test.patterns)
			path := newFileMatchPath(test.path, test.cwd)
			if got := matcher.isIgnored(&path); got != test.want {
				t.Fatalf("isIgnored(%q) = %v, want %v", test.path, got, test.want)
			}
		})
	}
}

func TestFileIgnoreMatcherLastMatchAcrossGlobs(t *testing.T) {
	// Exhaust all four-rule sequences. Padding guarantees an index even
	// when the four rules are all globs.
	rules := []string{"src/a.ts", "!./src/a.ts", "[id]/../src/a.ts", "!src\\a.ts",
		"src/**", "!**/*.ts", "src/[ab].ts", "!src/b.ts"}
	padding := literalFileIgnoresForTest(8)
	var pairs [][]string
	for _, first := range rules {
		for _, second := range rules {
			pairs = append(pairs, []string{first, second})
		}
	}
	for _, before := range pairs {
		for _, after := range pairs {
			raw := slices.Concat(before, padding, after)
			m := newReusableFileIgnoreMatcher(raw)
			sequential := ParseIgnorePatterns(raw)
			for _, name := range []string{"src/a.ts", "src\\a.ts", "src/b.ts", "src/c.js", padding[0], "other.ts"} {
				path := newFileMatchPath(name, "")
				if got, want := m.isIgnored(&path), path.isIgnored(sequential); got != want {
					t.Fatalf("%q with %q: ignored = %v, want %v", name, raw, got, want)
				}
			}
		}
	}
}

func TestFileIgnoreMatcherIndexesNegatedLiterals(t *testing.T) {
	raw := literalFileIgnoresForTest(4096)
	for j := 7; j < len(raw); j += 8 {
		raw[j] = "!./" + raw[j-1]
	}
	matcher := newReusableFileIgnoreMatcher(raw)
	if len(matcher.patterns) != 0 || len(matcher.literals) != len(raw)-len(raw)/8 {
		t.Fatal("negated literals should share one index with positive literals")
	}
	for name, want := range map[string]bool{
		"src/generated/file0.ts":      true,
		"src/generated/file6.ts":      false,
		"src\\generated\\file4094.ts": false,
		"src/generated/file4093.ts":   true,
		"src/other.ts":                false,
	} {
		path := newFileMatchPath(name, "")
		if got := matcher.isIgnored(&path); got != want {
			t.Errorf("%q ignored = %v, want %v", name, got, want)
		}
	}
}

func TestFileIgnoreMatcherIndexesNormalizedRuns(t *testing.T) {
	for _, interval := range []int{7, 8, 9, 17} {
		raw := literalFileIgnoresForTest(1152)
		for j := interval - 1; j < len(raw); j += interval {
			raw[j] = "[id]/../" + raw[j]
		}
		m := newReusableFileIgnoreMatcher(raw)
		if cap(m.patterns) != 0 || len(m.literals) != len(raw) {
			t.Errorf("every %dth path collapses to a literal, indexed %d of %d paths", interval, len(m.literals), len(raw))
		}
	}
}

func TestFileIgnoreMatcherCollapsedPathsReleaseStorage(t *testing.T) {
	for _, plain := range []int{minimumIndexedLiterals - 1, minimumIndexedLiterals} {
		raw := literalFileIgnoresForTest(4096)
		for i := plain; i < len(raw); i++ {
			raw[i] = "[id]/../" + raw[i]
		}
		m := newReusableFileIgnoreMatcher(raw)
		if cap(m.patterns) != 0 || len(m.literals) != len(raw) {
			t.Fatalf("%d plain paths: retained %d glob slots and %d indexed paths, want 0 and %d", plain, cap(m.patterns), len(m.literals), len(raw))
		}
	}
}

func TestFileIgnoreMatcherNormalizedBoundaries(t *testing.T) {
	literals := literalFileIgnoresForTest(8)
	raw := slices.Concat(
		[]string{"packages/**/src/../fixtures/index.ts", "**/fixtures/*.{js,ts}", "[id]/../first.ts"},
		literals,
		[]string{"!*/../src/generated/file0.ts", "packages/pkg/src/../**/*.ts", "**/keep/../[ab].ts"},
		literals,
		[]string{"!**/src/../test.ts", "[id]/../v1..v2/last.ts"},
	)
	m := newReusableFileIgnoreMatcher(raw)
	if len(m.patterns) != 5 || len(m.literals) != 10 {
		t.Fatalf("got %d globs and %d distinct paths, want 5 and 10", len(m.patterns), len(m.literals))
	}
	sequential := ParseIgnorePatterns(raw)
	for _, name := range []string{"first.ts", "src/generated/file0.ts", "packages/pkg/x.ts", "packages/pkg/fixtures/index.ts", "a.ts", "test.ts", "v1..v2/last.ts", "other.ts"} {
		path := newFileMatchPath(name, "")
		if got, want := m.isIgnored(&path), path.isIgnored(sequential); got != want {
			t.Errorf("%q ignored = %v, want %v", name, got, want)
		}
	}
}

func TestFileIgnoreMatcherFallback(t *testing.T) {
	for _, count := range []int{0, 1, 7, 8} {
		matcher := newReusableFileIgnoreMatcher(literalFileIgnoresForTest(count))
		if indexed := matcher.literals != nil; indexed != (count == 8) {
			t.Fatalf("%d literals: indexed = %v", count, indexed)
		}
		path := newFileMatchPath("/repo/src/generated/file0.ts", "/repo")
		if got := matcher.isIgnored(&path); got != (count > 0) {
			t.Fatalf("%d literals: ignored = %v", count, got)
		}
		if count == 0 && path.ready {
			t.Fatal("empty ignores must not normalize the file path")
		}
	}
	// These patterns cannot use byte equality, even when every pattern in the
	// list is the same. The glob engine expands wildcards and decodes invalid
	// bytes as RuneError.
	for _, test := range []struct{ raw, path string }{
		{"src/*.ts", "src/a.ts"},
		{"src/\ufffd.ts", "src/\xff.ts"},
		{"src/\xfe.ts", "src/\xff.ts"},
	} {
		raw := make([]string, 8)
		for index := range raw {
			raw[index] = test.raw
		}
		matcher := newReusableFileIgnoreMatcher(raw)
		path := newFileMatchPath(test.path, "")
		if matcher.literals != nil || !matcher.isIgnored(&path) {
			t.Fatalf("pattern %q must keep glob semantics for %q", test.raw, test.path)
		}
	}
}

func FuzzFileIgnoreMatcherMatchesSequentialEvaluation(f *testing.F) {
	f.Add("!src/generated/file0.ts", "src/generated/file0.ts", "")
	f.Add("src/**\n!src/generated/file0.ts", "/repo/src/generated/file0.ts", "/repo")
	f.Add("src/\ufffd.ts", "src/\xff.ts", "")
	f.Add("!**/*.ts\nsrc/*.ts", `src\generated\file0.ts`, "")
	f.Add("src/[a-z].ts\nsrc/{a,b}.ts", "C:/Repo/src/a.ts", "C:/Repo")
	f.Add("packages/pkg0/v1..v2/**/fixtures/*.{js,ts}", "/repo/packages/pkg0/v1..v2/a/fixtures/x.ts", "/repo")
	f.Add("packages/pkg0/src/../**/fixtures/*.{js,ts}", "/repo/packages/pkg0/a/fixtures/x.ts", "/repo")
	f.Add("packages/[id]/../file.ts\npackages/*/src/../file.ts", "/repo/packages/file.ts", "/repo")
	f.Add("C:*foo/..\nsrc/\ufffd/../file.ts\nsrc/.../../file.ts", "C:file.ts", "")
	f.Fuzz(func(t *testing.T, encodedPatterns, filePath, cwd string) {
		if len(encodedPatterns) > 512 || len(filePath) > 256 || len(cwd) > 256 {
			t.Skip()
		}
		split := strings.Split(encodedPatterns, "\n")
		limitFuzzIgnoreAlternatives(t, split)
		// Surround arbitrary ordered patterns with literal runs so mutations
		// exercise exact overrides before and after arbitrary globs.
		raw := slices.Concat(literalFileIgnoresForTest(8), split)
		for index := range 8 {
			raw = append(raw, fmt.Sprintf("other/file%d.ts", index))
		}
		patterns := ParseIgnorePatterns(raw)
		matcher := newReusableFileIgnoreMatcher(raw)
		path := newFileMatchPath(filePath, cwd)
		legacy := newFileMatchPath(filePath, cwd)
		if got, want := matcher.isIgnored(&path), legacy.isIgnored(patterns); got != want {
			t.Fatalf("file=%q cwd=%q patterns=%q: got %v, want %v", filePath, cwd, raw, got, want)
		}
	})
}

func BenchmarkFileIgnoreMatcher(b *testing.B) {
	for _, count := range []int{0, 4, 8, 512} {
		matcher := newReusableFileIgnoreMatcher(literalFileIgnoresForTest(count))
		for _, target := range []struct{ name, path string }{
			{"miss_shared_prefix", "/repo/src/generated/not-ignored.ts"},
			{"miss_other_prefix", "/repo/packages/example/main.ts"},
			{"hit", "/repo/src/generated/file0.ts"},
		} {
			b.Run(fmt.Sprintf("patterns=%d/%s", count, target.name), func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					path := newFileMatchPath(target.path, "/repo")
					matcher.isIgnored(&path)
				}
			})
		}
	}
}

func TestFileMatchPathPreservesLazyAndNestedSelectorSemantics(t *testing.T) {
	matchPath := newFileMatchPath("/repo/src/app.ts", "/repo")
	if matchPath.isIgnored(nil) || matchPath.matchesAny(nil) {
		t.Fatal("empty matcher unexpectedly matched")
	}
	if !matchPath.matchesConfigEntry(ConfigEntry{FilePatternGroups: [][]string{{}}}) {
		t.Fatal("empty nested selector must remain vacuously true")
	}
	if matchPath.ready {
		t.Fatal("empty matchers must not normalize the file path")
	}

	entry := ConfigEntry{FilePatternGroups: [][]string{{"src/**", "**/*.ts", "!**/*.test.ts"}}}
	if !matchPath.matchesConfigEntry(entry) {
		t.Fatal("nested AND selector unexpectedly rejected matching file")
	}
	if !matchPath.ready {
		t.Fatal("non-empty selector did not prepare the file path")
	}
}

func TestFileMatchPathCaseInsensitiveFallbackDoesNotLeak(t *testing.T) {
	const filePath = "/Repo/src/file.ts"
	const cwd = "/repo"
	matchPath := newFileMatchPath(filePath, cwd)
	baseNormalized, baseUnix := matchPath.normalizedPaths()
	fallbackNormalized := normalizePathWithCaseSensitivity(filePath, cwd, false)
	if fallbackNormalized == baseNormalized {
		t.Fatalf("attack fixture did not exercise fallback: both normalized to %q", baseNormalized)
	}

	caseInsensitive := ParseIgnorePatterns([]string{"src/other.ts"})
	caseInsensitive[0].CaseInsensitive = true
	if matchPath.isIgnored(caseInsensitive) {
		t.Fatal("non-matching case-insensitive pattern unexpectedly ignored file")
	}
	if matchPath.normalized != baseNormalized || matchPath.unix != baseUnix {
		t.Fatalf("fallback polluted cached path: got (%q, %q), want (%q, %q)",
			matchPath.normalized, matchPath.unix, baseNormalized, baseUnix)
	}

	caseSensitive := []IgnorePattern{{Glob: baseNormalized}}
	if got, want := matchPath.isIgnored(caseSensitive), preReuseFileIgnored(filePath, caseSensitive, cwd); got != want || !got {
		t.Fatalf("case-sensitive matcher after fallback: got %v, want %v", got, want)
	}
}

func FuzzFileMatchPathMatchesPreReuse(f *testing.F) {
	f.Add("/repo/src/app.ts", "/repo", "!!src/**/*.ts", "src/**", false)
	f.Add(`C:\Users\Project\src\App.ts`, `c:\users\project`, "src/**/*.ts", "SRC/**", true)
	f.Add("//SERVER/Share/Repo/src/App.ts", "//server/share/repo", "**/*.ts", "src/**", true)
	f.Add(`src\windows\app.ts`, "", "src/**/*.ts", "src/**", false)

	f.Fuzz(func(t *testing.T, filePath string, cwd string, selector string, ignore string, caseInsensitive bool) {
		if len(filePath) > 256 || len(cwd) > 256 || len(selector) > 256 || len(ignore) > 256 {
			t.Skip()
		}
		matchPath := newFileMatchPath(filePath, cwd)
		if got, want := matchPath.matchesSingle(selector), preReuseSingleFilePatternMatched(filePath, selector, cwd); got != want {
			t.Fatalf("selector mismatch: file=%q cwd=%q selector=%q got=%v want=%v",
				filePath, cwd, selector, got, want)
		}
		patterns := ParseIgnorePatterns([]string{ignore})
		patterns[0].CaseInsensitive = caseInsensitive
		if got, want := matchPath.isIgnored(patterns), preReuseFileIgnored(filePath, patterns, cwd); got != want {
			t.Fatalf("ignore mismatch: file=%q cwd=%q ignore=%q insensitive=%v got=%v want=%v",
				filePath, cwd, ignore, caseInsensitive, got, want)
		}
	})
}

func TestConfigShapeResolutionMatchesLegacyAlgorithm(t *testing.T) {
	random := rand.New(rand.NewSource(0x5a17_2026))
	paths := []string{
		"/repo/src/app.ts",
		"/repo/src/app.test.ts",
		"/repo/src/special.ts",
		"/repo/src/generated/app.ts",
		"/repo/test/app.js",
		"/repo/component.vue",
		"/repo/component.unsupported",
	}

	for sample := range 100 {
		entryCount := 1 + random.Intn(80)
		config := make(RslintConfig, entryCount)
		for index := range config {
			entry := ConfigEntry{Name: fmt.Sprintf("sample-%d-entry-%d", sample, index)}
			switch random.Intn(6) {
			case 1:
				entry.Files = []string{"src/**/*.ts"}
			case 2:
				entry.Files = []string{"**/*.vue"}
			case 3:
				entry.Files = []string{"src/special.ts"}
			case 4:
				entry.FilePatternGroups = [][]string{{"src/**", "**/*.ts", "!**/*.test.ts"}}
			case 5:
				entry.FilePatternGroups = [][]string{{}}
			}
			if random.Intn(4) == 0 {
				ignores := slices.Concat(literalFileIgnoresForTest(16), []string{
					"src/app.ts", "**/*.test.ts", "src/generated/**", "!src/generated/keep.ts",
				})
				entry.Ignores = ignores[:len(ignores)-random.Intn(4)]
			}
			if random.Intn(3) != 0 {
				severities := []any{"off", "warn", "error", []any{"error", map[string]any{"allow": []any{"warn"}}}}
				entry.Rules = Rules{"no-console": severities[random.Intn(len(severities))]}
			}
			if random.Intn(4) == 0 {
				entry.Settings = Settings{
					"shared": map[string]any{
						"sample": sample,
						"entry":  index,
					},
				}
			}
			if random.Intn(6) == 0 {
				entry.LanguageOptions = &LanguageOptions{Raw: map[string]any{
					"globals": map[string]any{"testGlobal": "readonly"},
				}}
			}
			if random.Intn(8) == 0 {
				entry.Plugins = []string{"@typescript-eslint"}
			}
			config[index] = entry
		}

		resolver := NewFileConfigResolver(config, "/repo", baseRuleCatalog())
		for _, filePath := range paths {
			want := legacyMergedConfigForTest(config, filePath, "/repo")
			if got := config.GetConfigForFile(filePath, "/repo"); !reflect.DeepEqual(got, want) {
				t.Fatalf("sample %d path %s direct mismatch:\nnew:    %#v\nlegacy: %#v", sample, filePath, got, want)
			}
			if got := resolver.ConfigForFile(filePath); !reflect.DeepEqual(got, want) {
				t.Fatalf("sample %d path %s resolver mismatch:\nnew:    %#v\nlegacy: %#v", sample, filePath, got, want)
			}
		}
	}
}

func TestFileConfigResolverMatchesDirectResolutionAcrossShapes(t *testing.T) {
	config := RslintConfig{
		{Ignores: []string{"generated/**"}},
		{
			Rules: Rules{
				"no-console": []any{"warn", map[string]any{"allow": []any{"warn"}}},
			},
			Settings: Settings{"shared": map[string]any{"base": true}},
		},
		{
			Files: []string{"src/**/*.ts"},
			Rules: Rules{
				"no-debugger": "error",
			},
			Settings: Settings{"shared": map[string]any{"typed": true}},
			LanguageOptions: &LanguageOptions{Raw: map[string]any{
				"globals": map[string]any{"typedGlobal": "readonly"},
			}},
		},
		{
			Files: []string{"src/special.ts"},
			Rules: Rules{
				"no-console": "error",
			},
		},
		{
			Files:   []string{"src/**/*.ts"},
			Ignores: append(literalFileIgnoresForTest(8), "**/*.test.ts"),
			Rules: Rules{
				"eqeqeq": "warn",
			},
		},
		{
			FilePatternGroups: [][]string{{"src/**", "**/*.ts"}},
			Rules: Rules{
				"no-alert": "warn",
			},
		},
		{
			Files: []string{"**/*.vue"},
			Rules: Rules{
				"no-debugger": "warn",
			},
		},
	}

	resolver := NewFileConfigResolver(config, "/repo", baseRuleCatalog())
	paths := []string{
		"/repo/src/a.ts",
		"/repo/src/b.ts",
		"/repo/src/special.ts",
		"/repo/src/a.test.ts",
		"/repo/src/a.js",
		"/repo/src/generated/file0.ts",
		"/repo/src/generated/file0.ts/child.ts",
		"/repo/components/view.vue",
		"/repo/generated/skip.ts",
		"/repo/outside.unsupported",
	}
	for _, filePath := range paths {
		directMerged := config.GetConfigForFile(filePath, "/repo")
		directRules := ConfiguredRules(baseRuleCatalog(), directMerged)
		resolvedRules, resolvedMerged := resolver.EnabledRulesForFile(filePath)
		if !reflect.DeepEqual(resolvedMerged, directMerged) {
			t.Fatalf("%s merged config mismatch:\nresolver: %#v\ndirect:   %#v", filePath, resolvedMerged, directMerged)
		}
		if got, want := configuredRuleViews(resolvedRules), configuredRuleViews(directRules); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s enabled rules mismatch:\nresolver: %#v\ndirect:   %#v", filePath, got, want)
		}
	}

	first := resolver.planForFile("/repo/src/a.ts")
	if second := resolver.planForFile("/repo/src/b.ts"); first == nil || second != first {
		t.Fatal("files with the same exact config shape did not share one effective plan")
	}
	if special := resolver.planForFile("/repo/src/special.ts"); special == nil || special == first {
		t.Fatal("files with different config shapes shared an effective plan")
	}
}

func TestFileConfigResolverDistinguishesMatchedZeroRulesAndMisses(t *testing.T) {
	config := RslintConfig{{Settings: Settings{}}}
	resolver := NewFileConfigResolver(config, "/repo", baseRuleCatalog())

	rules, merged := resolver.EnabledRulesForFile("/repo/src/file.ts")
	if merged == nil || len(rules) != 0 {
		t.Fatalf("default-selected zero-rule file resolved to rules=%v merged=%#v", rules, merged)
	}
	if rules, merged = resolver.EnabledRulesForFile("/repo/src/file.vue"); rules != nil || merged != nil {
		t.Fatalf("unsupported unselected file resolved to rules=%v merged=%#v", rules, merged)
	}
}

func TestFileConfigResolverShapeKeyPreservesEntriesBeyond64(t *testing.T) {
	config := make(RslintConfig, 72)
	for index := range config {
		config[index] = ConfigEntry{Name: fmt.Sprintf("base-%d", index)}
	}
	config[63] = ConfigEntry{
		Name:  "low-special",
		Files: []string{"src/low.ts"},
		Rules: Rules{"no-alert": "warn"},
	}
	config[64] = ConfigEntry{
		Name:  "tail-special",
		Files: []string{"src/tail.ts"},
		Rules: Rules{"no-debugger": "error"},
	}
	config[71] = ConfigEntry{
		Name:  "tail-vue",
		Files: []string{"**/*.vue"},
		Rules: Rules{"no-console": "warn"},
	}

	resolver := NewFileConfigResolver(config, "/repo", baseRuleCatalog())
	paths := []string{
		"/repo/src/ordinary.ts",
		"/repo/src/low.ts",
		"/repo/src/tail.ts",
		"/repo/component.vue",
		"/repo/component.unsupported",
	}
	plans := make(map[string]*effectiveConfigPlan, len(paths))
	for _, filePath := range paths {
		resolvedRules, resolvedMerged := resolver.EnabledRulesForFile(filePath)
		directMerged := config.GetConfigForFile(filePath, "/repo")
		directRules := ConfiguredRules(baseRuleCatalog(), directMerged)
		if !reflect.DeepEqual(resolvedMerged, directMerged) ||
			!reflect.DeepEqual(configuredRuleViews(resolvedRules), configuredRuleViews(directRules)) {
			t.Fatalf("resolution mismatch for %s", filePath)
		}
		plans[filePath] = resolver.planForFile(filePath)
	}
	if plans["/repo/src/ordinary.ts"] == plans["/repo/src/low.ts"] ||
		plans["/repo/src/ordinary.ts"] == plans["/repo/src/tail.ts"] ||
		plans["/repo/src/ordinary.ts"] == plans["/repo/component.vue"] {
		t.Fatal("entry bits at or beyond the 64-entry boundary collided")
	}
	if plans["/repo/component.unsupported"] != nil {
		t.Fatal("unsupported file with only unscoped matches should remain unselected")
	}
}

func TestFileConfigResolverPreservesWindowsPathMatching(t *testing.T) {
	config := RslintConfig{{
		Files:   []string{"src/**/*.ts"},
		Ignores: []string{"src/generated/**"},
		Rules:   Rules{"no-console": "error"},
	}}
	tests := []struct {
		filePath string
		cwd      string
	}{
		{"C:/Users/project/src/index.ts", "C:/Users/project"},
		{"C:/Users/project/src/index.ts", `C:\Users\project`},
		{"C:/Users/project/src/generated/index.ts", `C:\Users\project`},
		{"C:/repo/packages/foo/src/index.ts", "C:/repo"},
	}
	for _, test := range tests {
		resolver := NewFileConfigResolver(config, test.cwd, baseRuleCatalog())
		got := resolver.ConfigForFile(test.filePath)
		want := config.GetConfigForFile(test.filePath, test.cwd)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("filePath=%q cwd=%q: resolver=%#v direct=%#v", test.filePath, test.cwd, got, want)
		}
	}
}

func TestFileConfigResolverConcurrentShapePublication(t *testing.T) {
	config := RslintConfig{{
		Ignores: literalFileIgnoresForTest(16),
		Files:   []string{"src/**/*.ts"},
		Rules: Rules{
			"no-console":  "warn",
			"no-debugger": "error",
		},
	}}
	resolver := NewFileConfigResolver(config, "/repo", baseRuleCatalog())
	plans := make(chan *effectiveConfigPlan, 128)
	var waitGroup sync.WaitGroup
	for index := range 128 {
		waitGroup.Add(1)
		go func() {
			defer waitGroup.Done()
			plans <- resolver.planForFile(fmt.Sprintf("/repo/src/file-%d.ts", index))
		}()
	}
	waitGroup.Wait()
	close(plans)

	var first *effectiveConfigPlan
	for plan := range plans {
		if plan == nil {
			t.Fatal("matching file resolved to a nil plan")
		}
		if first == nil {
			first = plan
			continue
		}
		if plan != first {
			t.Fatal("concurrent files with one shape published multiple effective plans")
		}
	}
}

func TestFileConfigResolverConcurrentDirectoryBlockCache(t *testing.T) {
	config := RslintConfig{
		{Ignores: []string{"dist/**"}},
		{Files: []string{"**/*.ts"}, Settings: Settings{}},
	}
	resolver := NewFileConfigResolver(config, "/repo", baseRuleCatalog())

	var waitGroup sync.WaitGroup
	results := make(chan *MergedConfig, 128)
	for index := range 128 {
		waitGroup.Add(1)
		go func() {
			defer waitGroup.Done()
			results <- resolver.ConfigForFile(fmt.Sprintf("/repo/src/pkg/file-%d.ts", index))
		}()
	}
	waitGroup.Wait()
	close(results)
	for merged := range results {
		if merged == nil {
			t.Fatal("non-ignored file resolved to nil config")
		}
	}

	if merged := resolver.ConfigForFile("/repo/dist/pkg/blocked.ts"); merged != nil {
		t.Fatal("directory-blocked file resolved to a config")
	}
}

type configuredRuleView struct {
	name               string
	settings           map[string]interface{}
	globals            map[string]utils.GlobalAccess
	severity           int
	requiresTypeInfo   bool
	isEslintPluginRule bool
	options            []any
	hasRun             bool
}

func configuredRuleViews(rules []rule.ConfiguredRule) []configuredRuleView {
	views := make([]configuredRuleView, len(rules))
	for index, configuredRule := range rules {
		views[index] = configuredRuleView{
			name:               configuredRule.Name,
			settings:           configuredRule.Environment.Settings,
			globals:            configuredRule.Environment.Globals,
			severity:           int(configuredRule.Severity),
			requiresTypeInfo:   configuredRule.RequiresTypeInfo,
			isEslintPluginRule: configuredRule.IsEslintPluginRule,
			options:            configuredRule.Options,
			hasRun:             configuredRule.Run != nil,
		}
	}
	return views
}

// legacyMergedConfigForTest is the pre-interning selection and merge algorithm.
// Keeping this independent test-only oracle attacks semantic drift introduced
// when the production path combines selection and entry matching into one pass.
func legacyMergedConfigForTest(
	config RslintConfig,
	filePath string,
	cwd string,
) *MergedConfig {
	var globalIgnorePatterns []IgnorePattern
	for _, entry := range config {
		if isGlobalIgnoreEntry(entry) {
			globalIgnorePatterns = append(globalIgnorePatterns, ParseIgnorePatterns(entry.Ignores)...)
		}
	}
	merged := &MergedConfig{
		Rules:   make(map[string]*RuleConfig),
		Plugins: make(map[string]struct{}),
	}
	if len(globalIgnorePatterns) > 0 &&
		(isDirBlockedByIgnores(filePath, globalIgnorePatterns, cwd) ||
			isFileIgnored(filePath, globalIgnorePatterns, cwd)) {
		return nil
	}
	matchPath := newFileMatchPath(filePath, cwd)
	selected := isDefaultLintFile(filePath)
	if !selected {
		for _, entry := range config {
			if !isGlobalIgnoreEntry(entry) &&
				hasFileSelectors(entry) &&
				matchPath.matchesConfigEntry(entry) &&
				!isFileIgnored(filePath, ParseIgnorePatterns(entry.Ignores), cwd) {
				selected = true
				break
			}
		}
	}
	if !selected {
		return nil
	}

	entryMatched := false
	for _, entry := range config {
		if isGlobalIgnoreEntry(entry) {
			continue
		}
		if hasFileSelectors(entry) && !matchPath.matchesConfigEntry(entry) {
			continue
		}
		if isFileIgnored(filePath, ParseIgnorePatterns(entry.Ignores), cwd) {
			continue
		}
		entryMatched = true

		for ruleName, ruleValue := range entry.Rules {
			next, hasOptions, err := parseRuleConfigValue(ruleValue)
			if err != nil {
				continue
			}
			if previous := merged.Rules[ruleName]; !hasOptions && previous != nil {
				next.Options = append([]interface{}(nil), previous.Options...)
			}
			merged.Rules[ruleName] = next
		}
		for _, plugin := range entry.Plugins {
			merged.Plugins[NormalizePluginName(plugin)] = struct{}{}
		}
		if entry.Settings != nil {
			merged.Settings = Settings(deepMergeConfigObjects(
				map[string]any(merged.Settings),
				map[string]any(entry.Settings),
			))
		}
		merged.LanguageOptions = mergeLanguageOptions(merged.LanguageOptions, entry.LanguageOptions)
	}
	if !entryMatched {
		return nil
	}
	return merged
}

func TestFileConfigResolverTargetMatchCompatibility(t *testing.T) {
	base := RslintConfig{
		{Ignores: []string{"generated/**", "!generated/keep.ts"}},
		{Files: []string{"src/**/*.ts"}, Rules: Rules{"no-console": "warn"}},
		{FilePatternGroups: [][]string{{"src/**", "**/*.ts"}}, Rules: Rules{"no-debugger": "error"}},
	}
	for _, test := range []struct {
		name   string
		change func(RslintConfig) RslintConfig
		reuse  bool
	}{
		{"same", func(c RslintConfig) RslintConfig { return c }, true},
		{"execution values", func(c RslintConfig) RslintConfig {
			c[1].Rules = Rules{"no-console": "off"}
			c[1].Settings = Settings{"execution": true}
			c[1].LanguageOptions = &LanguageOptions{Raw: map[string]any{"globals": map[string]any{"defined": "readonly"}}}
			return c
		}, true},
		{"unconditional overlay", func(c RslintConfig) RslintConfig { return append(c, ConfigEntry{Rules: Rules{"no-console": "error"}}) }, true},
		{"changed selectors", func(c RslintConfig) RslintConfig { c[1].Files = []string{"**/*.vue"}; return c }, false},
		{"changed AND group", func(c RslintConfig) RslintConfig {
			c[2].FilePatternGroups = [][]string{{"other/**", "**/*.ts"}}
			return c
		}, false},
		{"changed local ignores", func(c RslintConfig) RslintConfig { c[1].Ignores = []string{"src/a.ts"}; return c }, false},
		{"changed ignore order", func(c RslintConfig) RslintConfig {
			c[0].Ignores = []string{"!generated/keep.ts", "generated/**"}
			return c
		}, false},
		{"global becomes local", func(c RslintConfig) RslintConfig { c[0].Rules = Rules{}; return c }, false},
		{"authored origin", func(c RslintConfig) RslintConfig { return ConfigWithAuthoredPathBase(c, "/other") }, false},
		{"scoped base", func(c RslintConfig) RslintConfig { value := "src"; c[1].BasePath = &value; return c }, false},
		{"appended selector", func(c RslintConfig) RslintConfig { return append(c, ConfigEntry{Files: []string{"**/*.vue"}}) }, false},
		{"appended ignore", func(c RslintConfig) RslintConfig { return append(c, ConfigEntry{Ignores: []string{"src/**"}}) }, false},
		{"appended scoped entry", func(c RslintConfig) RslintConfig {
			value := "src"
			return append(c, ConfigEntry{BasePath: &value, Rules: Rules{"no-console": "off"}})
		}, false},
		{"shortened array", func(c RslintConfig) RslintConfig { return c[:1] }, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			final := test.change(slices.Clone(base))
			spaces := NewPathSpaceSnapshot(map[string]RslintConfig{"/repo": append(slices.Clone(base), final...)}, nil)
			matcher, err := NewTargetMatcherWithPathSpaces(base, "/repo", nil, spaces, nil)
			if err != nil {
				t.Fatal(err)
			}
			resolver, err := NewFileConfigResolverWithPathSpaces(final, "/repo", nil, spaces, baseRuleCatalog(), nil)
			if err != nil {
				t.Fatal(err)
			}
			for _, path := range []string{"/repo/src/a.ts", "/repo/src/a.vue", "/repo/generated/a.ts", "/repo/generated/keep.ts", "/other/a.ts"} {
				identity := PathIdentity{Path: path, CanonicalPath: path, CanonicalParentPath: path[:strings.LastIndex(path, "/")]}
				match := matcher.MatchFile(identity)
				decision, reused := resolver.reuseTargetMatch(identity, &match)
				if reused != test.reuse {
					t.Fatalf("%s: reuse = %v, want %v", path, reused, test.reuse)
				}
				if reused && decision != resolver.getTargetResolver().resolveTarget(identity) {
					t.Fatalf("%s: reused decision differs from full matching", path)
				}
				assertTargetMatchResolution(t, resolver, identity, &match)
			}
		})
	}
}

func assertTargetMatchResolution(t testing.TB, resolver *FileConfigResolver, identity PathIdentity, match *TargetMatch) {
	t.Helper()
	got := resolver.ResolveTargetWithMatch(identity, match)
	fresh := newFileConfigResolver(resolver.config, resolver.configDirectory, resolver.catalog, resolver.getTargetResolver())
	want := fresh.ResolveTarget(identity)
	if got.GloballyIgnored != want.GloballyIgnored || !reflect.DeepEqual(got.MergedConfig, want.MergedConfig) ||
		!reflect.DeepEqual(configuredRuleViews(got.EnabledRules), configuredRuleViews(want.EnabledRules)) {
		t.Fatalf("%s: discovery match changed resolved configuration", identity.Path)
	}
}

func TestFileConfigResolverTargetMatchProvenance(t *testing.T) {
	entries := RslintConfig{{Files: []string{"src/**"}, Rules: Rules{"no-console": "error"}}}
	spaces := NewPathSpaceSnapshot(map[string]RslintConfig{"/repo": entries, "/other": entries}, nil)
	matcher, err := NewTargetMatcherWithPathSpaces(entries, "/repo", nil, spaces, nil)
	if err != nil {
		t.Fatal(err)
	}
	identity := PathIdentity{Path: "/repo/src/a.ts", CanonicalPath: "/physical/a.ts", CanonicalParentPath: "/physical"}
	match := matcher.MatchFile(identity)
	for _, test := range []struct {
		name     string
		owner    string
		spaces   *PathSpaceSnapshot
		identity PathIdentity
		match    *TargetMatch
		reuse    bool
	}{
		{"same", "/repo", spaces, identity, &match, true},
		{"nil match", "/repo", spaces, identity, nil, false},
		{"zero match", "/repo", spaces, identity, &TargetMatch{}, false},
		{"lexical alias", "/repo", spaces, PathIdentity{Path: "/repo/other/a.ts", CanonicalPath: identity.CanonicalPath, CanonicalParentPath: identity.CanonicalParentPath}, &match, false},
		{"canonical file", "/repo", spaces, PathIdentity{Path: identity.Path, CanonicalPath: "/changed/a.ts", CanonicalParentPath: identity.CanonicalParentPath}, &match, false},
		{"canonical parent", "/repo", spaces, PathIdentity{Path: identity.Path, CanonicalPath: identity.CanonicalPath, CanonicalParentPath: "/changed"}, &match, false},
		{"incomplete identity", "/repo", spaces, PathIdentity{Path: identity.Path}, &match, false},
		{"other owner", "/other", spaces, identity, &match, false},
		{"other generation", "/repo", NewPathSpaceSnapshot(map[string]RslintConfig{"/repo": entries}, nil), identity, &match, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			resolver, err := NewFileConfigResolverWithPathSpaces(entries, test.owner, nil, test.spaces, baseRuleCatalog(), nil)
			if err != nil {
				t.Fatal(err)
			}
			_, reused := resolver.reuseTargetMatch(test.identity, test.match)
			if reused != test.reuse {
				t.Fatalf("reuse = %v, want %v", reused, test.reuse)
			}
			assertTargetMatchResolution(t, resolver, test.identity, test.match)
		})
	}
	// Matching without a frozen path-space generation cannot consume a match.
	plain := NewFileConfigResolver(entries, "/repo", baseRuleCatalog())
	if _, reused := plain.reuseTargetMatch(identity, &match); reused {
		t.Fatal("reused a match without a generation")
	}
	assertTargetMatchResolution(t, plain, identity, &match)
}

func TestFileConfigResolverTargetMatchOverlayBitsets(t *testing.T) {
	for _, count := range []int{0, 1, 63, 64, 65, 72, 128, 129} {
		for _, appended := range []int{0, 1, 8} {
			t.Run(fmt.Sprintf("entries-%d-overlay-%d", count, appended), func(t *testing.T) {
				before := make(RslintConfig, count)
				for index := range before {
					before[index] = ConfigEntry{Files: []string{"src/**/*.ts"}, Settings: Settings{fmt.Sprintf("entry%d", index): true}}
				}
				if count > 0 {
					before[0] = ConfigEntry{Ignores: []string{"generated/**"}}
				}
				after := slices.Clone(before)
				for index := range appended {
					after = append(after, ConfigEntry{Rules: Rules{"no-console": "off"}, Settings: Settings{fmt.Sprintf("overlay%d", index): true}})
				}
				spaces := NewPathSpaceSnapshot(map[string]RslintConfig{"/repo": before}, nil)
				matcher, err := NewTargetMatcherWithPathSpaces(before, "/repo", nil, spaces, nil)
				if err != nil {
					t.Fatal(err)
				}
				resolver, err := NewFileConfigResolverWithPathSpaces(after, "/repo", nil, spaces, baseRuleCatalog(), nil)
				if err != nil {
					t.Fatal(err)
				}
				for _, path := range []string{"/repo/src/a.ts", "/repo/other/a.ts", "/repo/src/a.vue", "/repo/generated/a.ts"} {
					identity := PathIdentity{Path: path, CanonicalPath: path, CanonicalParentPath: path[:strings.LastIndex(path, "/")]}
					match := matcher.MatchFile(identity)
					decision, reused := resolver.reuseTargetMatch(identity, &match)
					if !reused || decision != resolver.getTargetResolver().resolveTarget(identity) {
						t.Fatalf("%s: bitset or selection changed", path)
					}
					assertTargetMatchResolution(t, resolver, identity, &match)
				}
			})
		}
	}
}

func TestFileConfigResolverTargetMatchConcurrentPublication(t *testing.T) {
	entries := RslintConfig{{Files: []string{"**/*.ts"}, Rules: Rules{"no-console": "error"}}}
	spaces := NewPathSpaceSnapshot(map[string]RslintConfig{"/repo": entries}, nil)
	matcher, err := NewTargetMatcherWithPathSpaces(entries, "/repo", nil, spaces, nil)
	if err != nil {
		t.Fatal(err)
	}
	resolver, err := NewFileConfigResolverWithPathSpaces(entries, "/repo", nil, spaces, baseRuleCatalog(), nil)
	if err != nil {
		t.Fatal(err)
	}
	results := make(chan *MergedConfig, 128)
	var group sync.WaitGroup
	for index := range 128 {
		group.Go(func() {
			path := fmt.Sprintf("/repo/file%d.ts", index%16)
			identity := PathIdentity{Path: path, CanonicalPath: path, CanonicalParentPath: "/repo"}
			match := matcher.MatchFile(identity)
			results <- resolver.ResolveTargetWithMatch(identity, &match).MergedConfig
		})
	}
	group.Wait()
	close(results)
	var first *MergedConfig
	for merged := range results {
		if merged == nil {
			t.Fatal("selected file lost its config")
		}
		if first == nil {
			first = merged
		} else if merged != first {
			t.Fatal("concurrent matches published different shape plans")
		}
	}
}

func TestFileConfigResolverTargetMatchFilesystemMode(t *testing.T) {
	entries := RslintConfig{{Files: []string{"**/*.ts"}}}
	spaces := NewPathSpaceSnapshot(map[string]RslintConfig{"/repo": entries}, nil)
	matcher, err := NewTargetMatcherWithPathSpaces(entries, "/repo", nil, spaces, nil)
	if err != nil {
		t.Fatal(err)
	}
	identity := PathIdentity{Path: "/repo/a.ts", CanonicalPath: "/repo/a.ts", CanonicalParentPath: "/repo"}
	match := matcher.MatchFile(identity)
	for _, sensitive := range []bool{false, true} {
		fsys := &pathSpaceTestFS{caseSensitive: sensitive}
		resolver, err := NewFileConfigResolverWithPathSpaces(entries, "/repo", fsys, spaces, baseRuleCatalog(), nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, reused := resolver.reuseTargetMatch(identity, &match); reused {
			t.Fatal("reused across filesystem matching modes")
		}
		assertTargetMatchResolution(t, resolver, identity, &match)
	}
}

func FuzzTargetMatchReuse(f *testing.F) {
	for _, seed := range [][]byte{{0, 0}, {1, 1}, {63, 2, 5}, {64, 2, 3, 4}, {65, 3, 2, 1}, {129, 4, 7}, {72, 5, 6}, {2, 6, 1}, {5, 7, 9}} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) < 2 {
			return
		}
		at := func(index int) byte { return data[index%len(data)] }
		patterns := []string{"**/*.ts", "src/**", "**/*.vue", "!src/a.ts", "**/*.{js,ts}"}
		before := make(RslintConfig, int(data[0])%132)
		for index := range before {
			value := at(index + 2)
			entry := ConfigEntry{Rules: Rules{"no-console": "warn"}}
			if value&1 != 0 {
				entry.Files = []string{patterns[int(value)%len(patterns)]}
			}
			if value&2 != 0 {
				entry.Ignores = []string{"src/**", "!src/a.ts"}
			}
			if value&4 != 0 {
				entry.Rules = nil
			}
			if value&8 != 0 {
				entry.FilePatternGroups = [][]string{{"src/**", "**/*.ts"}}
			}
			before[index] = entry
		}
		after := slices.Clone(before)
		switch data[1] % 8 {
		case 0:
		case 1:
			if len(after) > 0 {
				after[0].Rules = Rules{"no-console": "error"}
			}
		case 2:
			for range int(at(2)%10) + 1 {
				after = append(after, ConfigEntry{Rules: Rules{"no-console": "off"}})
			}
		case 3:
			after = append(after, ConfigEntry{Files: []string{"**/*.vue"}})
		case 4:
			if len(after) > 0 {
				after[0].Ignores = []string{"src/**"}
			}
		case 5:
			if len(after) > 0 {
				after = after[:len(after)-1]
			}
		case 6:
			after = ConfigWithAuthoredPathBase(after, "/other")
		case 7:
			value := "src"
			after = append(after, ConfigEntry{BasePath: &value, Rules: Rules{"no-console": "error"}})
		}
		spaces := NewPathSpaceSnapshot(map[string]RslintConfig{"/repo": append(slices.Clone(before), after...)}, nil)
		matcher, err := NewTargetMatcherWithPathSpaces(before, "/repo", nil, spaces, nil)
		if err != nil {
			t.Fatal(err)
		}
		resolver, err := NewFileConfigResolverWithPathSpaces(after, "/repo", nil, spaces, baseRuleCatalog(), nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{"/repo/src/a.ts", "/repo/src/a.vue", "/repo/other/b.ts"} {
			identity := PathIdentity{Path: path, CanonicalPath: path, CanonicalParentPath: path[:strings.LastIndex(path, "/")]}
			match := matcher.MatchFile(identity)
			if decision, reused := resolver.reuseTargetMatch(identity, &match); reused && decision != resolver.getTargetResolver().resolveTarget(identity) {
				t.Fatalf("%s: reused decision differs from full matching", path)
			}
			assertTargetMatchResolution(t, resolver, identity, &match)
		}
	})
}

func preReuseEntryMatched(filePath string, entry ConfigEntry, cwd string) bool {
	for _, pattern := range entry.Files {
		if preReuseSingleFilePatternMatched(filePath, pattern, cwd) {
			return true
		}
	}
	for _, group := range entry.FilePatternGroups {
		matched := true
		for _, pattern := range group {
			if !preReuseSingleFilePatternMatched(filePath, pattern, cwd) {
				matched = false
				break
			}
		}
		if matched {
			return true
		}
	}
	return false
}

func TestCompiledEntrySelectorsMatchLegacyEvaluation(t *testing.T) {
	entries := []ConfigEntry{
		{Files: []string{"**"}},
		{Files: []string{"**/*.ts"}},
		{Files: []string{"**/*.{js,mjs,cjs,jsx,ts,tsx,mts,cts}"}},
		{Files: []string{"src/**/*.{ts,tsx}", "packages/{core,{cli,utils}}/**/*.ts"}},
		{Files: []string{"src/**{/index.ts,/index.tsx}"}},
		{Files: []string{"src/{**,lib}/index.ts"}},
		{Files: []string{"src/{/**,lib}"}},
		{Files: []string{"src/**/{,foo}"}},
		{Files: []string{"*{.ts,.tsx}"}},
		{Files: []string{"a/{,**/}b", "src/{,/}index.ts"}},
		{Files: []string{"src/**", "**/app.ts", "*.config.js", "!*.cjs", "!!src/**/*.test.ts", "!!!**/*.spec.ts"}},
		{Files: []string{"src/{}", "src/{a,}", "src/{", "src/}", `src/\*.ts`, "src/[ab]*.ts", "src/\ufffd.ts", "src/\xff.ts", ""}},
		{FilePatternGroups: [][]string{{}}},
		{FilePatternGroups: [][]string{{"src/**", "**/*.{ts,tsx}", "!**/*.test.ts"}}},
	}
	targets := []struct{ path, cwd string }{
		{"/repo/src/app.ts", "/repo"},
		{"/repo/src/app.test.ts", "/repo"},
		{"/repo/src/index.ts", "/repo"},
		{"/repo/src/lib/index.ts", "/repo"},
		{"/repo/src/lib/nested/index.ts", "/repo"},
		{"/repo/src/nested/Button.tsx", "/repo"},
		{"/repo/packages/cli/index.ts", "/repo"},
		{"/repo/rslint.config.js", "/repo"},
		{"/repo/rslint.config.cjs", "/repo"},
		{"/repo/src", "/repo"},
		{"/repo/src/", "/repo"},
		{"/repo/src/lib", "/repo"},
		{"/repo/src/a/foo", "/repo"},
		{"/repo/a/b", "/repo"},
		{"/repo/src/*.ts", "/repo"},
		{"/repo/src/\xff.ts", "/repo"},
		{"/other/src/app.ts", "/repo"},
		{"", ""},
		{`src\windows\app.ts`, ""},
		{`C:\Users\Project\src\App.ts`, `c:\users\project`},
		{"//SERVER/Share/Repo/src/App.ts", "//server/share/repo"},
	}

	for entryIdx, entry := range entries {
		compiled := compileEntrySelectors(entry)
		for _, target := range targets {
			gotPath := newFileMatchPath(target.path, target.cwd)
			entryPath := newFileMatchPath(target.path, target.cwd)
			got := compiled.matches(&gotPath)
			entryGot := entryPath.matchesConfigEntry(entry)
			want := preReuseEntryMatched(target.path, entry, target.cwd)
			if got != want || entryGot != want {
				t.Fatalf("entry[%d]=%+v target=%+v: compiled=%v matchesConfigEntry=%v doublestar=%v",
					entryIdx, entry, target, got, entryGot, want)
			}
			if gotPath.ready != entryPath.ready {
				t.Fatalf("entry[%d] target=%+v: lazy normalization changed (got ready=%v, want %v)",
					entryIdx, target, gotPath.ready, entryPath.ready)
			}
		}
	}
}

func TestBraceWildcardBoundaryParityAcrossResolvers(t *testing.T) {
	cases := []struct {
		pattern string
		relPath string
		want    bool
	}{
		{"src/**{/index.ts,/index.tsx}", "src/index.ts", false},
		{"src/**{/index.ts,/index.tsx}", "src/lib/index.ts", true},
		{"src/**{/index.ts,/index.tsx}", "src/lib/nested/index.ts", false},
		{"src/{**,lib}/index.ts", "src/index.ts", true},
		{"src/{**,lib}/index.ts", "src/lib/index.ts", true},
		{"src/{**,lib}/index.ts", "src/lib/nested/index.ts", true},
		{"src/{**,lib.ts}", "src", false},
		{"src/**/{,foo.ts}", "src", false},
		{"*{.ts,.tsx}", "index.ts", true},
		{"*{.ts,.tsx}", "src/index.ts", false},
		{"**/*.{ts,tsx}", "index.ts", true},
		{"**/*.{ts,tsx}", "src/index.tsx", true},
		{"**/*.{ts,tsx}", "src/lib/nested/index.ts", true},
		{"**/*.{ts,tsx}", "src/index.js", false},
		{"a/{,**/}b", "a/b", true},
		{"a/{,**/}b", "a/x/y/b", true},
		{"src/{,/}index.ts", "src/index.ts", true},
	}

	basePath := "packages/core"
	for _, tc := range cases {
		if doublestarWant := MatchGlob(tc.pattern, tc.relPath); doublestarWant != tc.want {
			t.Fatalf("MatchGlob(%q, %q) = %v, expected %v", tc.pattern, tc.relPath, doublestarWant, tc.want)
		}
		cfg := RslintConfig{{
			Files: []string{tc.pattern},
			Rules: Rules{"no-console": "error"},
		}}
		resolver := NewFileConfigResolver(cfg, "/repo", baseRuleCatalog())
		fullPath := "/repo/" + tc.relPath
		gotDirect := cfg.GetConfigForFile(fullPath, "/repo") != nil
		gotResolver := resolver.ConfigForFile(fullPath) != nil
		if gotDirect != tc.want || gotResolver != tc.want {
			t.Fatalf("pattern=%q path=%q: GetConfigForFile=%v ConfigForFile=%v, want %v",
				tc.pattern, tc.relPath, gotDirect, gotResolver, tc.want)
		}

		scopedCfg := RslintConfig{{
			BasePath: &basePath,
			Files:    []string{tc.pattern},
			Rules:    Rules{"no-console": "error"},
		}}
		scopedResolver := NewFileConfigResolver(scopedCfg, "/repo", baseRuleCatalog())
		scopedPath := "/repo/packages/core/" + tc.relPath
		gotScopedDirect := scopedCfg.GetConfigForFile(scopedPath, "/repo") != nil
		gotScopedResolver := scopedResolver.ConfigForFile(scopedPath) != nil
		if gotScopedDirect != tc.want || gotScopedResolver != tc.want {
			t.Fatalf("scoped pattern=%q path=%q: GetConfigForFile=%v ConfigForFile=%v, want %v",
				tc.pattern, tc.relPath, gotScopedDirect, gotScopedResolver, tc.want)
		}
	}
}

func TestDirectGetConfigForFileDoesNotPrecompileBraces(t *testing.T) {
	t.Run("unscoped_direct_lookup", func(t *testing.T) {
		withBraces := RslintConfig{{
			Files: []string{"packages/core/**/*.{js,mjs,cjs,jsx,ts,tsx,mts,cts}"},
			Rules: Rules{"no-console": "error"},
		}}
		withoutBraces := RslintConfig{{
			Files: []string{"packages/core/**/*.ts"},
			Rules: Rules{"no-console": "error"},
		}}
		braceAllocs := testing.AllocsPerRun(100, func() {
			if got := withBraces.GetConfigForFile("/repo/src/app.ts", "/repo"); got != nil {
				t.Fatalf("unexpected match: %#v", got)
			}
		})
		plainAllocs := testing.AllocsPerRun(100, func() {
			if got := withoutBraces.GetConfigForFile("/repo/src/app.ts", "/repo"); got != nil {
				t.Fatalf("unexpected match: %#v", got)
			}
		})
		if braceAllocs > plainAllocs {
			t.Fatalf("direct GetConfigForFile allocated extra brace slices on prefix miss: braces=%.1f plain=%.1f", braceAllocs, plainAllocs)
		}
	})

	t.Run("basePath_direct_lookup", func(t *testing.T) {
		basePath := "packages/core"
		withBraces := RslintConfig{{
			BasePath: &basePath,
			Files:    []string{"src/**/*.{js,mjs,cjs,jsx,ts,tsx,mts,cts}"},
			Rules:    Rules{"no-console": "error"},
		}}
		withoutBraces := RslintConfig{{
			BasePath: &basePath,
			Files:    []string{"src/**/*.ts"},
			Rules:    Rules{"no-console": "error"},
		}}
		braceAllocs := testing.AllocsPerRun(100, func() {
			if got := withBraces.GetConfigForFile("/repo/packages/core/test/app.ts", "/repo"); got != nil {
				t.Fatalf("unexpected match: %#v", got)
			}
		})
		plainAllocs := testing.AllocsPerRun(100, func() {
			if got := withoutBraces.GetConfigForFile("/repo/packages/core/test/app.ts", "/repo"); got != nil {
				t.Fatalf("unexpected match: %#v", got)
			}
		})
		if braceAllocs > plainAllocs {
			t.Fatalf("basePath GetConfigForFile allocated extra brace slices on prefix miss: braces=%.1f plain=%.1f", braceAllocs, plainAllocs)
		}
	})

	t.Run("global_ignore_matcher_with_path_spaces", func(t *testing.T) {
		withBraces := RslintConfig{
			{Ignores: []string{"dist/**"}},
			{
				Files: []string{"src/**/*.{js,mjs,cjs,jsx,ts,tsx,mts,cts}"},
				Rules: Rules{"no-console": "error"},
			},
		}
		withoutBraces := RslintConfig{
			{Ignores: []string{"dist/**"}},
			{
				Files: []string{"src/**/*.ts"},
				Rules: Rules{"no-console": "error"},
			},
		}
		spaces := NewPathSpaceSnapshot(map[string]RslintConfig{"/repo": withBraces}, nil)
		if _, err := NewGlobalIgnoreMatcherWithPathSpaces(withBraces, "/repo", nil, nil); err == nil {
			t.Fatal("expected nil snapshot error")
		}
		braceAllocs := testing.AllocsPerRun(100, func() {
			matcher, err := NewGlobalIgnoreMatcherWithPathSpaces(withBraces, "/repo", nil, spaces)
			if err != nil {
				t.Fatal(err)
			}
			if !matcher.BlocksDirectory("/repo/dist", "") {
				t.Fatal("expected dist to be blocked")
			}
		})
		plainAllocs := testing.AllocsPerRun(100, func() {
			matcher, err := NewGlobalIgnoreMatcherWithPathSpaces(withoutBraces, "/repo", nil, spaces)
			if err != nil {
				t.Fatal(err)
			}
			if !matcher.BlocksDirectory("/repo/dist", "") {
				t.Fatal("expected dist to be blocked")
			}
		})
		if braceAllocs > plainAllocs {
			t.Fatalf("NewGlobalIgnoreMatcherWithPathSpaces compiled file selectors: braces=%.1f plain=%.1f", braceAllocs, plainAllocs)
		}
	})
}

func BenchmarkGetConfigForFileDirectBraceMiss(b *testing.B) {
	cfg := RslintConfig{{
		Files: []string{"packages/core/**/*.{js,mjs,cjs,jsx,ts,tsx,mts,cts}"},
		Rules: Rules{"no-console": "error"},
	}}
	b.ReportAllocs()
	for b.Loop() {
		cfg.GetConfigForFile("/repo/src/app.ts", "/repo")
	}
}

func BenchmarkGetConfigForFileBasePathBraceMiss(b *testing.B) {
	basePath := "packages/core"
	cfg := RslintConfig{{
		BasePath: &basePath,
		Files:    []string{"src/**/*.{js,mjs,cjs,jsx,ts,tsx,mts,cts}"},
		Rules:    Rules{"no-console": "error"},
	}}
	b.ReportAllocs()
	for b.Loop() {
		cfg.GetConfigForFile("/repo/packages/core/test/app.ts", "/repo")
	}
}

func BenchmarkNewGlobalIgnoreMatcherWithPathSpacesBraceEntry(b *testing.B) {
	cfg := RslintConfig{
		{Ignores: []string{"dist/**"}},
		{
			Files: []string{"src/**/*.{js,mjs,cjs,jsx,ts,tsx,mts,cts}"},
			Rules: Rules{"no-console": "error"},
		},
	}
	spaces := NewPathSpaceSnapshot(map[string]RslintConfig{"/repo": cfg}, nil)
	b.ReportAllocs()
	for b.Loop() {
		_, err := NewGlobalIgnoreMatcherWithPathSpaces(cfg, "/repo", nil, spaces)
		if err != nil {
			b.Fatal(err)
		}
	}
}

func TestSparseCompiledSelectorsAllocation(t *testing.T) {
	rulesOnly := make(RslintConfig, 64)
	sparse := make(RslintConfig, 64)
	for i := range 64 {
		entry := ConfigEntry{Rules: Rules{"no-console": "off"}}
		rulesOnly[i] = entry
		sparse[i] = entry
	}
	sparse[63] = ConfigEntry{
		Files: []string{"src/**/*.ts"},
		Rules: Rules{"no-console": "error"},
	}
	catalog := baseRuleCatalog()

	resolver := NewFileConfigResolver(sparse, "/repo", catalog)
	for i := range 63 {
		if resolver.targetResolver.entries[i].selectors != nil {
			t.Fatalf("entry[%d] without files unexpectedly allocated compiled selectors", i)
		}
	}
	if resolver.targetResolver.entries[63].selectors == nil {
		t.Fatal("entry[63] with files expected compiled selectors")
	}
	if got := resolver.ConfigForFile("/repo/src/app.ts"); got == nil || got.Rules["no-console"].Level != "error" {
		t.Fatalf("unexpected resolved config for /repo/src/app.ts: %#v", got)
	}
	if got := resolver.ConfigForFile("/repo/test/app.ts"); got == nil || got.Rules["no-console"].Level != "off" {
		t.Fatalf("unexpected resolved config for /repo/test/app.ts: %#v", got)
	}

	baseBench := testing.Benchmark(func(b *testing.B) {
		for b.Loop() {
			NewFileConfigResolver(rulesOnly, "/repo", catalog)
		}
	})
	sparseBench := testing.Benchmark(func(b *testing.B) {
		for b.Loop() {
			NewFileConfigResolver(sparse, "/repo", catalog)
		}
	})
	if delta := sparseBench.AllocedBytesPerOp() - baseBench.AllocedBytesPerOp(); delta > 512 {
		t.Fatalf("sparse compiled selectors over-allocated empty slots: rulesOnly=%d B sparse=%d B (delta=%d B)",
			baseBench.AllocedBytesPerOp(), sparseBench.AllocedBytesPerOp(), delta)
	}
}

func BenchmarkNewFileConfigResolverSparseSelectors(b *testing.B) {
	rulesOnly := make(RslintConfig, 64)
	sparse := make(RslintConfig, 64)
	for i := range 64 {
		entry := ConfigEntry{Rules: Rules{"no-console": "off"}}
		rulesOnly[i] = entry
		sparse[i] = entry
	}
	sparse[63] = ConfigEntry{
		Files: []string{"src/**/*.ts"},
		Rules: Rules{"no-console": "error"},
	}
	catalog := baseRuleCatalog()

	b.Run("rules_only_64", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			NewFileConfigResolver(rulesOnly, "/repo", catalog)
		}
	})
	b.Run("sparse_1_of_64", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			NewFileConfigResolver(sparse, "/repo", catalog)
		}
	})
}

func BenchmarkCompiledEntrySelectors(b *testing.B) {
	entry := ConfigEntry{
		Files:             []string{"**/*.{js,mjs,cjs,jsx,ts,tsx,mts,cts}"},
		FilePatternGroups: [][]string{{"src/**", "**/*.{ts,tsx}", "!**/*.test.tsx"}},
	}
	compiled := compileEntrySelectors(entry)
	target := "/repo/packages/core/src/components/Button/Button.tsx"

	b.Run("compiled", func(b *testing.B) {
		b.ReportAllocs()
		matchPath := newFileMatchPath(target, "/repo")
		matchPath.normalizedPaths()
		for b.Loop() {
			compiled.matches(&matchPath)
		}
	})
	b.Run("legacy", func(b *testing.B) {
		b.ReportAllocs()
		matchPath := newFileMatchPath(target, "/repo")
		matchPath.normalizedPaths()
		for b.Loop() {
			matchPath.matchesConfigEntry(entry)
		}
	})
}

func TestDefaultExcludedSegmentsParity(t *testing.T) {
	for _, tc := range []struct {
		path          string
		caseSensitive bool
		want          bool
	}{
		{"packages/core/src/Button.tsx", true, false},
		{"packages/node_modules/pkg/index.js", true, true},
		{"packages/NODE_MODULES/pkg/index.js", true, false},
		{"packages/NODE_MODULES/pkg/index.js", false, true},
		{".git/config", true, true},
		{".GIT/config", true, false},
		{".GIT/config", false, true},
		{"node_module\u017f/pkg/index.js", false, pathsEqual("node_module\u017f", "node_modules", false)},
	} {
		if got := hasDefaultExcludedSegment(tc.path, tc.caseSensitive); got != tc.want {
			t.Fatalf("hasDefaultExcludedSegment(%q, %v) = %v, want %v", tc.path, tc.caseSensitive, got, tc.want)
		}
	}
}

func BenchmarkHasDefaultExcludedSegment(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		hasDefaultExcludedSegment("packages/core/src/components/Button/Button.tsx", true)
	}
}

func TestFileConfigResolverLazyTargetResolver(t *testing.T) {
	baseEntries := RslintConfig{
		{Ignores: []string{"dist/**"}},
		{Files: []string{"src/**/*.ts"}, Rules: Rules{"no-console": "error"}},
	}
	finalEntries := append(slices.Clone(baseEntries), ConfigEntry{
		Rules: Rules{"no-console": "warn"},
	})
	spaces := NewPathSpaceSnapshot(map[string]RslintConfig{"/repo": baseEntries}, nil)
	matcher, err := NewTargetMatcherWithPathSpaces(baseEntries, "/repo", nil, spaces, nil)
	if err != nil {
		t.Fatal(err)
	}
	resolver, err := NewFileConfigResolverWithPathSpaces(finalEntries, "/repo", nil, spaces, baseRuleCatalog(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if resolver.targetResolver != nil {
		t.Fatal("NewFileConfigResolverWithPathSpaces eagerly initialized targetResolver")
	}

	identity := PathIdentity{
		Path:                "/repo/src/a.ts",
		CanonicalPath:       "/repo/src/a.ts",
		CanonicalParentPath: "/repo/src",
	}
	match := matcher.MatchFile(identity)
	resolved := resolver.ResolveTargetWithMatch(identity, &match)
	if resolved.MergedConfig == nil || resolved.MergedConfig.Rules["no-console"].Level != "warn" {
		t.Fatalf("reused match resolved unexpected config: %+v", resolved.MergedConfig)
	}
	if resolver.targetResolver != nil {
		t.Fatal("compatible TargetMatch reuse unexpectedly initialized targetResolver")
	}

	// Concurrent misses (match == nil) must lazily initialize targetResolver
	// exactly once and produce identical results to an eager resolver.
	missIdentity := PathIdentity{
		Path:                "/repo/src/b.ts",
		CanonicalPath:       "/repo/src/b.ts",
		CanonicalParentPath: "/repo/src",
	}
	var wg sync.WaitGroup
	results := make([]ResolvedFileConfig, 8)
	for i := range results {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			results[idx] = resolver.ResolveTargetWithMatch(missIdentity, nil)
		}(i)
	}
	wg.Wait()
	if resolver.targetResolver == nil {
		t.Fatal("resolution miss did not lazily initialize targetResolver")
	}
	for i, got := range results {
		if got.MergedConfig == nil || got.MergedConfig.Rules["no-console"].Level != "warn" {
			t.Fatalf("worker %d resolved unexpected config: %+v", i, got.MergedConfig)
		}
	}
}

func TestDirectoryTargetMatcherParity(t *testing.T) {
	entries := RslintConfig{
		{Ignores: []string{"generated/**", "!generated/keep.ts"}},
		{Files: []string{"**/*.ts"}, Rules: Rules{"no-console": "error"}},
	}
	spaces := NewPathSpaceSnapshot(map[string]RslintConfig{"/repo": entries}, nil)
	matcher, err := NewTargetMatcherWithPathSpaces(entries, "/repo", nil, spaces, nil)
	if err != nil {
		t.Fatal(err)
	}

	for _, dir := range []string{"/repo/src", "/repo/generated"} {
		for _, gitBlocked := range []bool{false, true} {
			dirMatcher := matcher.ForDirectory(dir, gitBlocked)
			candidates := []PathIdentity{
				{Path: dir + "/a.ts", CanonicalPath: dir + "/a.ts", CanonicalParentPath: dir},
				{Path: dir + "/keep.ts", CanonicalPath: dir + "/keep.ts", CanonicalParentPath: dir},
				// Leaf symlink whose canonical path diverges from canonical parent.
				{Path: dir + "/link.ts", CanonicalPath: "/other/real.ts", CanonicalParentPath: dir},
			}
			for _, id := range candidates {
				got := dirMatcher.MatchFile(id)
				want := matcher.MatchFileWithGitEntryBlock(id, gitBlocked)
				if got.Selected() != want.Selected() || got.GloballyIgnored() != want.GloballyIgnored() ||
					got.decision != want.decision {
					t.Fatalf("dir=%q gitBlocked=%v id=%+v: got %+v, want %+v", dir, gitBlocked, id, got.decision, want.decision)
				}
			}
		}
	}
}
