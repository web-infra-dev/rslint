package config

import (
	"strings"
	"testing"

	"github.com/bmatcuk/doublestar/v4"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
)

// Permanent differential guard for the IgnorePattern refactor.
//
// This refactor replaced the pre-refactor []string ignore pipeline
// (isFileIgnored / isFileLevelPattern / isDirPathBlocked, each re-deriving
// normalization and directory-role from the raw string per call) with the
// structured IgnorePattern pipeline (ParseIgnorePattern → Glob/Negated/Kind,
// consumed by isFileIgnored / isDirAbsolutelyBlocked). The refactor's contract
// is byte-for-byte identical LINT decisions; the `./*` regression slipped past
// one review round precisely because nothing pinned old==new.
//
// The functions below (mainX_*) are vendored verbatim from main @930924a7's
// internal/config/config.go. They are the OLD oracle. We assert that the OLD
// per-file lint decision (dir-block OR file-ignore) equals the NEW one over a
// corpus engineered to stress every divergence-prone edge:
//   - normalize-unstable raw patterns (`./`, `//`, `/.`, `/..`) whose suffix
//     class differs before vs after normalization (the `./*` class),
//   - the three suffix roles (X/**/* file-level cover, X/* single level,
//     X/** absolute) and their `!`-negated forms,
//   - glob metachars (`?`, `[abc]`, `{a,b}`, `**`) in both name and extension
//     position,
//   - sequential `!` override ordering, rooted vs unrooted.
//
// If a future change to ParseIgnorePattern / isDirAbsolutelyBlocked /
// isFileIgnored reintroduces a `./*`-class misclassification, the new decision
// diverges from this frozen oracle and the test fails. Keep mainX_* frozen — do
// NOT "fix" them to track the new code; that would defeat the guard.

// --- OLD oracle, verbatim from main @930924a7 (operates on []string) ---

func mainX_isFileIgnored(filePath string, ignorePatterns []string, cwd string) bool {
	if cwd == "" {
		return mainX_isFileIgnoredSimple(filePath, ignorePatterns)
	}
	normalizedPath := normalizePath(filePath, cwd)
	unixPath := strings.ReplaceAll(normalizedPath, "\\", "/")
	ignored := false
	for _, pattern := range ignorePatterns {
		negated := false
		if strings.HasPrefix(pattern, "!") {
			negated = true
			pattern = pattern[1:]
		}
		normalizedPattern := normalizePattern(pattern)
		matched := MatchGlob(normalizedPattern, normalizedPath)
		if !matched && unixPath != normalizedPath {
			matched = MatchGlob(normalizedPattern, unixPath)
		}
		if matched {
			ignored = !negated
		}
	}
	return ignored
}

func mainX_isFileLevelPattern(pattern string) bool {
	return strings.HasSuffix(pattern, "/**/*") ||
		(strings.HasSuffix(pattern, "/*") && !strings.HasSuffix(pattern, "/**"))
}

func mainX_isDirBlockedByIgnores(filePath string, ignorePatterns []string, cwd string) bool {
	var dirPath string
	if cwd != "" {
		dirPath = normalizePath(tspath.GetDirectoryPath(filePath), cwd)
	} else {
		dirPath = tspath.GetDirectoryPath(filePath)
	}
	dirPath = strings.ReplaceAll(dirPath, "\\", "/")
	dirPath = strings.TrimSuffix(dirPath, "/")
	if dirPath == "" || dirPath == "." {
		return false
	}
	return mainX_isDirPathBlocked(dirPath, ignorePatterns)
}

func mainX_isDirPathBlocked(dirPath string, ignorePatterns []string) bool {
	for _, pattern := range ignorePatterns {
		if pattern == "" || strings.HasPrefix(pattern, "!") {
			continue
		}
		if mainX_isFileLevelPattern(pattern) {
			continue
		}
		normalizedPattern := normalizePattern(pattern)
		if MatchGlob(normalizedPattern, dirPath) || MatchGlob(normalizedPattern, dirPath+"/x") {
			return true
		}
		segments := strings.Split(dirPath, "/")
		for i := 1; i < len(segments); i++ {
			partial := strings.Join(segments[:i], "/")
			if MatchGlob(normalizedPattern, partial) || MatchGlob(normalizedPattern, partial+"/x") {
				return true
			}
		}
	}
	return false
}

func mainX_isFileIgnoredSimple(filePath string, ignorePatterns []string) bool {
	ignored := false
	for _, pattern := range ignorePatterns {
		negated := false
		if strings.HasPrefix(pattern, "!") {
			negated = true
			pattern = pattern[1:]
		}
		normalizedPattern := normalizePattern(pattern)
		if matched, err := doublestar.Match(normalizedPattern, filePath); err == nil && matched {
			ignored = !negated
		}
	}
	return ignored
}

// oldDecision is the OLD linter's per-file ignore decision: a file is excluded
// iff its directory is absolutely blocked OR it is file-ignored. Mirrors the
// pre-refactor GetConfigForFile/IsFileIgnored composition.
func oldDecision(filePath string, patterns []string, cwd string) bool {
	return mainX_isDirBlockedByIgnores(filePath, patterns, cwd) ||
		mainX_isFileIgnored(filePath, patterns, cwd)
}

// newDecision exercises the production RslintConfig.IsFileIgnored entry point
// (backed by configTargetResolver) against the same ignore pattern set.
func newDecision(filePath string, patterns []string, cwd string) bool {
	return RslintConfig{{Ignores: patterns}}.IsFileIgnored(filePath, cwd)
}

// differentialCorpus pairs each ignore-pattern set with probe paths chosen so
// the dir-block vs file-ignore split, the suffix classes, and the normalize
// edges all matter. Every (patternSet × path) must yield old==new.
var differentialCorpus = []struct {
	name     string
	patterns []string
	paths    []string
}{
	// The regression itself: `./*` normalizes to bare `*`. Old isFileLevelPattern
	// sees raw `./*` ends `/*` → file-level → NOT a dir block. New classifies raw
	// `./*` → dirNone likewise. A nested file must stay lintable under both.
	{"dotstar regression", []string{"./*"}, []string{
		"src/app/main.ts", "src/main.ts", "top.ts", "a/b/c/d.ts",
	}},
	{"dotstar double-slash", []string{".//*"}, []string{"src/app/main.ts", "top.ts"}},
	{"dotstar negated", []string{"**/*", "!./*"}, []string{"src/main.ts", "top.ts"}},

	// Suffix roles + negation. file-level cover allows `!` re-include; absolute
	// block does not; single-level covers one depth only.
	{"file-level cover", []string{"target/**/*"}, []string{
		"target/a.ts", "target/sub/b.ts", "target.ts", "src/a.ts",
	}},
	{"file-level cover negated child", []string{"target/**/*", "!target/keep/**/*"}, []string{
		"target/a.ts", "target/keep/k.ts", "target/keep/deep/d.ts", "target/other/o.ts",
	}},
	{"absolute block", []string{"build/**"}, []string{
		"build/a.ts", "build/sub/b.ts", "build", "buildx/a.ts", "src/a.ts",
	}},
	{"absolute block defeats negation", []string{"build/**", "!build/keep.ts"}, []string{
		"build/keep.ts", "build/other.ts",
	}},
	{"single level X/*", []string{"dist/*"}, []string{
		"dist/a.ts", "dist/sub/b.ts", "dist/sub/deep/c.ts",
	}},

	// Normalize-unstable mid-pattern segments.
	{"dotdot segment", []string{"src/../lib/**/*"}, []string{"lib/a.ts", "src/a.ts", "lib/sub/b.ts"}},
	{"dot segment", []string{"src/./gen/**/*"}, []string{"src/gen/a.ts", "src/other/b.ts"}},
	{"double-slash mid", []string{"a//b/**/*"}, []string{"a/b/c.ts", "a/b.ts", "a/x/c.ts"}},

	// Glob metachars across name and extension positions.
	{"question name", []string{"di?t/**"}, []string{"dist/a.ts", "dixt/a.ts", "distx/a.ts"}},
	{"bracket name", []string{"[bd]ist/**"}, []string{"dist/a.ts", "bist/a.ts", "list/a.ts"}},
	{"brace name cover", []string{"**/{target,dist}/**/*"}, []string{
		"target/a.ts", "dist/sub/b.ts", "other/c.ts",
	}},
	{"brace ext filter not dir-level", []string{"target/**/*.{ts,tsx}"}, []string{
		"target/a.ts", "target/sub/b.tsx", "target/c.js",
	}},
	{"ext filter not dir-level", []string{"logs/**/*.log"}, []string{
		"logs/a.log", "logs/sub/b.log", "logs/a.ts",
	}},
	{"doublestar bare", []string{"**/node_modules/**"}, []string{
		"node_modules/x/a.ts", "pkg/node_modules/y/b.ts", "src/a.ts",
	}},

	// Sequential override ordering (file-level so ! is meaningful at file level).
	{"sequential re-ignore", []string{"**/*", "!src/**/*", "src/test/**/*", "!src/test/keep.ts"}, []string{
		"README.md", "src/index.ts", "src/test/u.ts", "src/test/keep.ts",
	}},
	{"negation before positive", []string{"!build/test.js", "build/**"}, []string{
		"build/test.js", "build/other.js",
	}},

	// Bare names and rooted forms (dir-level; ancestor scan).
	{"bare name dir", []string{"target"}, []string{"target/a.ts", "target/sub/b.ts", "targetx/a.ts"}},
	{"wildcard mid dir", []string{"packages/*/dist/**"}, []string{
		"packages/app/dist/a.ts", "packages/app/src/b.ts", "packages/dist/c.ts",
	}},
}

// TestDifferential_OldEqualsNew is the permanent guard: the NEW structured
// pipeline's per-file lint decision must equal the OLD []string pipeline's, for
// every (patternSet × path) in the corpus, under both cwd modes.
func TestDifferential_OldEqualsNew(t *testing.T) {
	const cwd = "/repo"
	for _, c := range differentialCorpus {
		for _, rel := range c.paths {
			// cwd mode: absolute file resolved relative to cwd.
			absPath := "/repo/" + rel
			oldA := oldDecision(absPath, c.patterns, cwd)
			newA := newDecision(absPath, c.patterns, cwd)
			if oldA != newA {
				t.Errorf("[cwd] %s: decision diverged for %q under %v: old=%v new=%v",
					c.name, rel, c.patterns, oldA, newA)
			}
			// cwd="" simple mode: raw relative path, doublestar.Match only.
			oldS := oldDecision(rel, c.patterns, "")
			newS := newDecision(rel, c.patterns, "")
			if oldS != newS {
				t.Errorf("[simple] %s: decision diverged for %q under %v: old=%v new=%v",
					c.name, rel, c.patterns, oldS, newS)
			}
		}
	}
}

func TestIsFileIgnored_EmptyCwdNormalizesDotSlashPrefix(t *testing.T) {
	// RslintConfig.IsFileIgnored routes through configTargetResolver, which
	// normalizes "./dist/app.js" to "dist/app.js" even with an empty cwd
	// (unlike the retired unnormalized isFileIgnoredSimple fallback).
	cfg := RslintConfig{{Ignores: []string{"dist/**"}}}
	if !cfg.IsFileIgnored("./dist/app.js", "") {
		t.Fatal(`expected IsFileIgnored("./dist/app.js", "") to ignore under dist/**`)
	}
}

// TestDifferential_DirBlockComponentMatches isolates the directory-block
// component (the part the `./*` regression corrupted): the NEW
// isDirAbsolutelyBlocked over parsed patterns must agree with the OLD
// isDirPathBlocked over raw strings, directly on directory paths (no file
// wrapper). This pins the Kind classification independently of file-level
// matching, so a misroute can't be masked by isFileIgnored happening to agree.
func TestDifferential_DirBlockComponentMatches(t *testing.T) {
	dirCorpus := []struct {
		patterns []string
		dirs     []string
	}{
		{[]string{"./*"}, []string{"src", "src/app", "a/b/c"}},
		{[]string{"target/**"}, []string{"target", "target/sub", "targetx"}},
		{[]string{"target/**/*"}, []string{"target", "target/sub"}},
		{[]string{"dist/*"}, []string{"dist", "dist/sub"}},
		{[]string{"**/build"}, []string{"build", "a/build", "a/b/build", "buildx"}},
		{[]string{"packages/*/dist/**"}, []string{"packages/app/dist", "packages/app/src", "packages/dist"}},
		{[]string{"[bd]ist/**"}, []string{"dist", "bist", "list"}},
		{[]string{"di?t/**"}, []string{"dist", "dixt", "distx"}},
		{[]string{"**/{target,dist}/**/*"}, []string{"target", "dist/sub", "other"}},
		{[]string{"src/../lib/**"}, []string{"lib", "lib/sub", "src"}},
		{[]string{"a//b/**"}, []string{"a/b", "a/b/c", "a/x"}},
		{[]string{"foo"}, []string{"foo", "foo/bar", "foobar"}},
		// Empty-normalizing patterns (`foo/..` → ""). Pre-refactor isDirPathBlocked
		// keeps them absolute, and its empty normalized glob matches the empty
		// LEADING segment of an ABSOLUTE dir path via the ancestor-segment scan —
		// so it blocks "/repo" but not relative "src". Two review agents wrongly
		// declared this unobservable (the empty glob looks harmless until the
		// absolute-path ancestor loop). The empty guard keys on the raw body, not
		// the normalized Glob, precisely to keep this byte-equivalent. Pin both
		// directions (absolute dir blocked, relative dir not).
		{[]string{"foo/.."}, []string{"/repo", "/a/b", "src", "src/app"}},
		{[]string{"./a/.."}, []string{"/repo", "src"}},
		{[]string{"."}, []string{"/repo", "src"}},
	}
	for _, c := range dirCorpus {
		parsed := ParseIgnorePatterns(c.patterns)
		for _, d := range c.dirs {
			oldB := mainX_isDirPathBlocked(d, c.patterns)
			newB := isDirAbsolutelyBlocked(d, parsed)
			if oldB != newB {
				t.Errorf("dir-block diverged for dir %q under %v: old=%v new=%v",
					d, c.patterns, oldB, newB)
			}
		}
	}
}

// structuredDirBlockReference freezes the pre-optimization structured
// matcher. Unlike mainX_isDirPathBlocked, it consumes IgnorePattern directly,
// so this isolates ancestor enumeration from raw-pattern classification.
func structuredDirBlockReference(dirPath string, patterns []IgnorePattern) bool {
	for i := range patterns {
		p := patterns[i]
		if p.Negated || p.Kind != dirAbsoluteBlock {
			continue
		}
		if ignorePatternMatches(p, dirPath) || ignorePatternMatches(p, dirPath+"/x") {
			return true
		}
		segments := strings.Split(dirPath, "/")
		for j := 1; j < len(segments); j++ {
			partial := strings.Join(segments[:j], "/")
			if ignorePatternMatches(p, partial) || ignorePatternMatches(p, partial+"/x") {
				return true
			}
		}
	}
	return false
}

func TestIsDirAbsolutelyBlocked_PathShapeDifferential(t *testing.T) {
	patterns := ParseIgnorePatterns([]string{
		"a/**",
		"**/b",
		"foo/..",
		"!negated/**",
		"cover/**/*",
		"[xy]/**",
	})
	for _, dirPath := range []string{
		"",
		".",
		"/",
		"//",
		"/repo",
		"repo/",
		"a//b",
		"a///b/",
		"a/b/c",
		"x/y/z",
		"α/β/γ",
	} {
		want := structuredDirBlockReference(dirPath, patterns)
		if got := isDirAbsolutelyBlocked(dirPath, patterns); got != want {
			t.Errorf("isDirAbsolutelyBlocked(%q) = %v, want frozen structured result %v", dirPath, got, want)
		}
	}
}

func FuzzIsDirAbsolutelyBlockedMatchesStructuredReference(f *testing.F) {
	f.Add("src/vs/workbench/contrib/chat", "**/dist/**\x00src/**\x00!src/keep/**", false)
	f.Add("/repo", "foo/..\x00**/node_modules/**", false)
	f.Add("a///b/", "a/**\x00**/b\x00a/**/*", true)
	f.Add("α/β/γ", "**/β\x00[αβ]/**", false)

	f.Fuzz(func(t *testing.T, dirPath string, encodedPatterns string, caseInsensitive bool) {
		if len(dirPath) > 256 || len(encodedPatterns) > 512 {
			t.Skip()
		}
		patterns := ParseIgnorePatterns(strings.Split(encodedPatterns, "\x00"))
		if caseInsensitive {
			for i := range patterns {
				patterns[i].CaseInsensitive = true
			}
		}
		want := structuredDirBlockReference(dirPath, patterns)
		if got := isDirAbsolutelyBlocked(dirPath, patterns); got != want {
			t.Fatalf("dir=%q patterns=%q caseInsensitive=%v: got %v, want %v",
				dirPath, encodedPatterns, caseInsensitive, got, want)
		}
		prepared := append([]IgnorePattern(nil), patterns...)
		prepareIgnorePatterns(prepared)
		idx := buildDirBlockIndex(prepared)
		if got := idx.matches(dirPath, 0, false); got != want {
			t.Fatalf("dirBlockIndex dir=%q patterns=%q caseInsensitive=%v: got %v, want %v",
				dirPath, encodedPatterns, caseInsensitive, got, want)
		}
	})
}

func structuredDirBlockReferenceAboveFloor(dirPath string, patterns []IgnorePattern, minimumDepth int) bool {
	depth := 1 + strings.Count(dirPath, "/")
	if depth <= minimumDepth {
		return false
	}
	segments := strings.Split(dirPath, "/")
	for i := range patterns {
		p := patterns[i]
		if p.Negated || p.Kind != dirAbsoluteBlock {
			continue
		}
		for d := depth; d > minimumDepth; d-- {
			partial := strings.Join(segments[:d], "/")
			if ignorePatternMatches(p, partial) || ignorePatternMatches(p, partial+"/x") {
				return true
			}
		}
	}
	return false
}

func TestDirBlockIndexDifferential(t *testing.T) {
	patternSets := [][]string{
		// Single-segment any-depth subtrees, brace subtrees, basenames, literals, subtrees,
		// first-segment bucketed patterns, duplicates, negations, and file-level covers.
		{
			"**/node_modules/**",
			"**/dist/**",
			"**/dist/**", // duplicate
			"**/{build,coverage,out}/**",
			"**/__fixtures__",
			"packages/app/generated/**",
			"packages/app/vendor",
			"packages/*/dist/**",
			"apps/*/.next",
			"**/*.generated.ts",
			"**/*.{spec,test}.ts",
			"!packages/app/generated/keep/**",
			"logs/**/*",
			"tmp/*",
		},
		// Synthetic "/x" probe edge cases: patterns literally matching "x" or ending in "/x".
		{"**/x/**"},
		{"**/x"},
		{"**/{dist,x}/**"},
		{"foo/x"},
		{"foo/x/**"},
		{"/x"},
		{"x"},
		// Empty-normalizing and leading-slash patterns.
		{"foo/..", "/dist/**", "/public", "a/b/**"},
		// Escaped and character-class patterns.
		{"\\foo/bar/**", "[bd]ist/**", "{dist,build}/**", "di?t/**"},
	}
	dirs := []string{
		"",
		".",
		"/",
		"//",
		"/repo",
		"/dist",
		"/dist/sub",
		"/public",
		"src",
		"src/app",
		"x",
		"a/x",
		"foo",
		"foo/bar",
		"foo/x",
		"foo/x/y",
		"packages/app/src/components",
		"packages/app/generated",
		"packages/app/generated/sub",
		"packages/app/vendor",
		"packages/app/vendor/sub",
		"packages/web/dist",
		"packages/web/dist/assets",
		"packages/web/build/assets",
		"packages/web/coverage",
		"packages/web/__fixtures__/a",
		"apps/web/.next",
		"apps/web/.next/cache",
		"PACKAGES/WEB/DIST/ASSETS",
		"PACKAGES/APP/GENERATED/SUB",
		"Packages/Web/Build",
		"dist",
		"bist/sub",
		"dixt/sub",
		"a//b",
		"a/b/",
		"α/β/γ",
	}

	for _, caseInsensitive := range []bool{false, true} {
		for _, rawPatterns := range patternSets {
			parsed := ParseIgnorePatterns(rawPatterns)
			if caseInsensitive {
				for i := range parsed {
					parsed[i].CaseInsensitive = true
				}
			}
			prepared := append([]IgnorePattern(nil), parsed...)
			prepareIgnorePatterns(prepared)
			idx := buildDirBlockIndex(prepared)

			for _, dir := range dirs {
				for _, minDepth := range []int{0, 1, 2, 3} {
					want := structuredDirBlockReferenceAboveFloor(dir, parsed, minDepth)
					if got := isDirAbsolutelyBlockedAboveFloor(dir, parsed, minDepth); got != want {
						t.Fatalf("isDirAbsolutelyBlockedAboveFloor(dir=%q, pats=%v, ci=%v, floor=%d) = %v, want %v",
							dir, rawPatterns, caseInsensitive, minDepth, got, want)
					}
					if got := idx.matches(dir, minDepth, false); got != want {
						t.Fatalf("dirBlockIndex.matches(dir=%q, pats=%v, ci=%v, floor=%d, onlySelf=false) = %v, want %v",
							dir, rawPatterns, caseInsensitive, minDepth, got, want)
					}
				}
				// Verify onlySelf=true parity whenever the strict parent is genuinely non-blocked.
				if lastSlash := strings.LastIndexByte(dir, '/'); lastSlash > 0 && !strings.HasSuffix(dir, "/") {
					parent := dir[:lastSlash]
					if !structuredDirBlockReference(parent, parsed) {
						want := structuredDirBlockReference(dir, parsed)
						if got := idx.matches(dir, 0, true); got != want {
							t.Fatalf("dirBlockIndex.matches(dir=%q, pats=%v, ci=%v, onlySelf=true) = %v, want %v",
								dir, rawPatterns, caseInsensitive, got, want)
						}
					}
				}
			}
		}
	}
}
