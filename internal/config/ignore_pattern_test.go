package config

import (
	"fmt"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"testing"
	"unsafe"

	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/config/gitignore"
	"github.com/web-infra-dev/rslint/internal/utils"
	"gotest.tools/v3/assert"
)

// Unit tests for ignore_pattern.go: the structured IgnorePattern pipeline and
// the unified directory-prune predicate (canPruneDir) plus its negation-reach
// helpers. The walk integration that consumes them lives in
// file_discovery_dir_prune_test.go.

// --- Unit: ParseIgnorePattern classification ---
// ParseIgnorePattern is the SINGLE source of truth for (raw → Glob, Negated,
// Kind); every predicate downstream reads these fields. Indirect coverage via
// the predicates can mask a misclassification (e.g. target/**/*.ext lands in
// dirAbsoluteBlock but canPruneDir still returns false because the matchGlob
// probe misses), so pin every switch arm and boundary directly here.

func TestParseIgnorePattern_Classification(t *testing.T) {
	cases := []struct {
		raw     string
		glob    string
		negated bool
		kind    dirKind
	}{
		{"build", "build", false, dirAbsoluteBlock},                                  // bare name → default arm
		{"*.log", "*.log", false, dirAbsoluteBlock},                                  // pure file pattern → default arm
		{"**/build", "**/build", false, dirAbsoluteBlock},                            // **/ prefix bare
		{"dir/*", "dir/*", false, dirNone},                                           // single level → none
		{"dir/**", "dir/**", false, dirAbsoluteBlock},                                // dir-level absolute
		{"dir/**/*", "dir/**/*", false, dirFileLevelCover},                           // file-level cover
		{"dir/**/*.ext", "dir/**/*.ext", false, dirAbsoluteBlock},                    // ext filter → not /**/* suffix → default
		{"", "", false, dirNone},                                                     // empty → none arm
		{"!", "", true, dirNone},                                                     // negated-then-empty → none
		{"!dir/**", "dir/**", true, dirAbsoluteBlock},                                // negation does not change Kind
		{"!dir/**/*", "dir/**/*", true, dirFileLevelCover},                           // negated file-level
		{"{a,b}", "{a,b}", false, dirAbsoluteBlock},                                  // brace bare
		{"**/{target,dist}/**/*", "**/{target,dist}/**/*", false, dirFileLevelCover}, // brace name + /**/*
		{"target/**/*.{ts,tsx}", "target/**/*.{ts,tsx}", false, dirAbsoluteBlock},    // brace ext filter
		{"./dir/**", "dir/**", false, dirAbsoluteBlock},                              // ./ normalized away
		{"dir//**", "dir/**", false, dirAbsoluteBlock},                               // // collapsed
		{"node_modules/**", "node_modules/**", false, dirAbsoluteBlock},              // default-ignore glob actual class
	}
	for _, c := range cases {
		p := ParseIgnorePattern(c.raw)
		if p.Glob != c.glob || p.Negated != c.negated || p.Kind != c.kind {
			t.Errorf("ParseIgnorePattern(%q) = {Glob:%q Negated:%v Kind:%d}, want {Glob:%q Negated:%v Kind:%d}",
				c.raw, p.Glob, p.Negated, p.Kind, c.glob, c.negated, c.kind)
		}
	}
}

// The directory role is classified on the RAW suffix (after `!`-strip), NOT the
// normalized Glob — required for byte-equivalence with the linter's pre-refactor
// isFileLevelPattern. The `./*` case is the regression that drove this: it
// normalizes to bare `*`; classifying the Glob would make it dirAbsoluteBlock
// and silently drop nested files (isDirAbsolutelyBlocked("src") true, but
// isFileIgnored("src/sub/f") false). On the raw `./*` it ends `/*` → dirNone, so
// nothing is over-blocked. Glob remains the normalized matcher. Values verified
// by running ParseIgnorePattern directly.
func TestParseIgnorePattern_RawSuffixClassification(t *testing.T) {
	cases := []struct {
		raw  string
		glob string
		kind dirKind
	}{
		{"./*", "*", dirNone},                               // REGRESSION: raw ends "/*" → none (NOT absolute on bare "*")
		{".//*", "*", dirNone},                              // same, double slash
		{"./{a,b}/../*", "*", dirNone},                      // normalizes to bare "*" but raw ends "/*" → none
		{"weird/*/.", "weird/*", dirAbsoluteBlock},          // raw ends "/." (not "/*" nor "/**/*") → absolute
		{"target/../dist", "dist", dirAbsoluteBlock},        // raw has no dir suffix → absolute
		{"x/./y/**/*", "x/y/**/*", dirFileLevelCover},       // raw ends "/**/*" → file-level cover
		{"a//b", "a/b", dirAbsoluteBlock},                   // raw has no dir suffix → absolute
		{"./target/**/*", "target/**/*", dirFileLevelCover}, // raw ends "/**/*" → still prunable (rspack path safe)
		{"foo/..", "", dirAbsoluteBlock},                    // normalizes to empty but raw non-empty → absolute (empty Glob; matches main's empty-block quirk on absolute dirs)
		{"", "", dirNone},                                   // raw empty → none (matches main's pattern=="" skip)
		{"!", "", dirNone},                                  // !-only → empty body → none
	}
	for _, c := range cases {
		p := ParseIgnorePattern(c.raw)
		if p.Glob != c.glob || p.Kind != c.kind {
			t.Errorf("ParseIgnorePattern(%q) = {Glob:%q Kind:%d}, want {Glob:%q Kind:%d}",
				c.raw, p.Glob, p.Kind, c.glob, c.kind)
		}
	}
}

// Regression for the silent-skip bug: ignores ["./*"] must NOT cause a nested
// file's dir to be treated as absolutely blocked. The prune decision must agree
// with the file-level decision (sound), and GetConfigForFile must still lint the
// nested file.
func TestParseIgnorePattern_DotStarDoesNotOverBlock(t *testing.T) {
	pats := ParseIgnorePatterns([]string{"./*"})
	if isDirAbsolutelyBlocked("src", pats) {
		t.Error(`"./*" must not absolutely-block dir "src"`)
	}
	if canPruneDir("src", pats, buildNegReach(pats)) {
		t.Error(`"./*" must not prune dir "src"`)
	}
	cfg := RslintConfig{
		{Ignores: []string{"./*"}},
		{Files: []string{"**/*.ts"}, Rules: Rules{"r": "error"}},
	}
	if cfg.GetConfigForFile("/repo/src/app/main.ts", "/repo") == nil {
		t.Error(`nested file src/app/main.ts must still be linted under ignores ["./*"]`)
	}
}

func TestCollectedGitignoreDirectoryNegationIsNodeScoped(t *testing.T) {
	patterns := parseCollectedGitignorePatterns([]gitignore.Pattern{
		{Glob: "**/dist/**/*", NodeGlob: "**/dist", DirectoryOnly: true},
		{Glob: "**/dist-*/**/*", NodeGlob: "**/dist-*", DirectoryOnly: true},
		{Glob: "!**/dist-path/**/*", NodeGlob: "**/dist-path", Negated: true, DirectoryOnly: true},
	}, false)

	assert.Assert(t, !isFileIgnored("dist-path/src/source.ts", patterns, ""))
	assert.Assert(t, isFileIgnored("dist-path/dist/output.ts", patterns, ""))
}

func TestCollectedGitignoreDirectoryNegationBeyondBitsetDepth(t *testing.T) {
	path := "dist-path/" + strings.Repeat("level/", 64) + "dist/output.ts"
	patterns := parseCollectedGitignorePatterns([]gitignore.Pattern{
		{Glob: "**/dist/**/*", NodeGlob: "**/dist", DirectoryOnly: true},
		{Glob: "**/dist-*/**/*", NodeGlob: "**/dist-*", DirectoryOnly: true},
		{Glob: "!**/dist-path/**/*", NodeGlob: "**/dist-path", Negated: true, DirectoryOnly: true},
	}, false)

	assert.Assert(t, isFileIgnored(path, patterns, ""), "the descendant match above depth 64 must survive the ancestor negation")
}

func TestCollectedGitignoreNegationResolvesNodeBeyondBitsetDepth(t *testing.T) {
	path := strings.Repeat("level/", 65) + "keep.ts"
	patterns := parseCollectedGitignorePatterns([]gitignore.Pattern{
		{Glob: path, NodeGlob: path},
		{Glob: "!" + path, NodeGlob: path, Negated: true},
	}, false)

	assert.Assert(t, !isFileIgnored(path, patterns, ""), "the final negation must resolve a file node above depth 64")
}

func TestCollectedGitignoreNegationCannotReincludeBelowIgnoredParent(t *testing.T) {
	patterns := parseCollectedGitignorePatterns([]gitignore.Pattern{
		{Glob: "**/blocked/**/*", NodeGlob: "**/blocked", DirectoryOnly: true},
		{Glob: "!blocked/keep.ts", NodeGlob: "blocked/keep.ts", Negated: true},
	}, false)

	assert.Assert(t, isFileIgnored("blocked/keep.ts", patterns, ""))
}

func TestCollectedGitignoreCaseInsensitiveWindowsPathSpace(t *testing.T) {
	patterns := parseCollectedGitignorePatterns([]gitignore.Pattern{{
		Glob:     "src/ignored.ts",
		NodeGlob: "src/ignored.ts",
	}}, true)
	for _, test := range []struct {
		name string
		file string
		cwd  string
	}{
		{
			name: "drive letter separators and directory case",
			file: `c:\REPO\SRC\IGNORED.TS`,
			cwd:  "C:/repo",
		},
		{
			name: "UNC server share and directory case",
			file: `//SERVER/Share/REPO/SRC/IGNORED.TS`,
			cwd:  "//server/share/repo",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			assert.Assert(t, isFileIgnored(test.file, patterns, test.cwd))
		})
	}
}

// --- Unit: literalSegmentPrefix ---

func TestLiteralSegmentPrefix(t *testing.T) {
	cases := []struct{ in, want string }{
		{"tests/e2e/**/*", "tests/e2e"},
		{"target/keep/**/*", "target/keep"},
		{"sub/path/target/**/*", "sub/path/target"},
		{"target/important.ts", "target/important.ts"}, // no metachar
		{"target/", "target"},                          // trailing slash trimmed
		{"a/b*c/d", "a"},                               // '*' metachar in 2nd segment
		{"a/b?c/d", "a"},                               // '?' metachar in 2nd segment
		{"tests/{e2e,unit}/**/*", "tests"},             // brace in 2nd segment
		{"*.log", ""},                                  // leading wildcard, no concrete segment
		{"**/keep/**/*", ""},                           // leading **/ (handled as unrooted upstream)
		{"[abc]/x", ""},                                // leading bracket
		{"{a,b}/x", ""},                                // leading brace
		{"a?b/x", ""},                                  // '?' in first segment
	}
	for _, c := range cases {
		if got := literalSegmentPrefix(c.in); got != c.want {
			t.Errorf("literalSegmentPrefix(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// --- Unit: buildNegReach ---

func TestBuildNegReach(t *testing.T) {
	got := buildNegReach(ParseIgnorePatterns([]string{
		"**/target/**/*",                    // positive, ignored
		"!sub/path/target/**/*",             // rooted negation
		"!**/keep/**/*",                     // unrooted negation
		"!*.log",                            // leading wildcard → unrooted (conservative)
		"!tests/rspack-test/*/node_modules", // metachar in middle → literal up to it
		"!./dotslash/dir/**/*",              // normalized → literal "dotslash/dir"
		"!src/{a,b}/keep/**/*",              // brace metachar → literal up to it
	})).prefixes
	want := []negPrefix{
		{literal: "sub/path/target"},
		{unrooted: true},
		{unrooted: true},
		{literal: "tests/rspack-test"},
		{literal: "dotslash/dir"},
		{literal: "src"},
	}
	assert.Equal(t, len(got), len(want), "got %+v", got)
	for i := range want {
		assert.Equal(t, got[i], want[i], "entry %d", i)
	}
}

// --- Unit: canPruneDir predicate table ---
// Mirrors the adversarial review matrix. Each row: ignore set + dir → prune?
// canPruneDir is the UNIFIED predicate: it prunes both absolute blocks (dir/**)
// and negation-aware file-level covers (dir/**/*), so a bare dir/** returns true
// here (the pre-refactor walk pruned absolute blocks via isDirPathBlocked only).

func TestCanPruneDir(t *testing.T) {
	cases := []struct {
		name    string
		ignores []string
		dir     string
		want    bool
	}{
		{"file-level target, no negation", []string{"**/target/**/*"}, "target", true},
		{"file-level target, nested dir", []string{"**/target/**/*"}, "target/build", true},
		{"negation re-includes child of excluded → no prune", []string{"target/**/*", "!target/keep/**/*"}, "target", false},
		{"negation re-includes child → keep dir itself not pruned", []string{"target/**/*", "!target/keep/**/*"}, "target/keep", false},
		{"negation re-includes child → sibling still pruned", []string{"target/**/*", "!target/keep/**/*"}, "target/other", true},
		{"negation full path → top-level target pruned", []string{"**/target/**/*", "!sub/path/target/**/*"}, "target", true},
		{"negation full path → the re-included target not pruned", []string{"**/target/**/*", "!sub/path/target/**/*"}, "sub/path/target", false},
		{"negation full path → ancestor of re-included not pruned", []string{"**/tests/**/*", "!tests/e2e/**/*"}, "tests", false},
		{"unrooted negation → conservative, never prune", []string{"**/build/**/*", "!**/keep/**/*"}, "build", false},
		{"sibling-name negation does not protect", []string{"**/target/**/*", "!targetX/keep/**/*"}, "target", true},
		{"unrelated negation does not protect", []string{"target/**/*", "!dist/keep/**/*"}, "target", true},
		{"directory-level pattern dir/** is an absolute block → prune", []string{"target/**"}, "target", true},
		{"no matching pattern", []string{"**/dist/**/*"}, "target", false},
		{"plain file pattern is not a directory cover", []string{"**/*.log"}, "target", false},
		{"single-star X/* covers one level only → no prune", []string{"build/*"}, "build", false},
		{"extension-filtered X/**/*.ext does not cover subtree", []string{"target/**/*.log"}, "target", false},
		{"dotslash negation protects after normalize", []string{"target/**/*", "!./target/keep/**/*"}, "target", false},
		{"double-slash negation protects after normalize", []string{"target/**/*", "!target//keep/**/*"}, "target", false},
		{"uppercase pattern does not prune lowercase dir", []string{"**/Target/**/*"}, "target", false},
		{"case-exact pattern prunes", []string{"**/Target/**/*"}, "Target", true},
		{"brace-extension filter does not cover subtree", []string{"target/**/*.{ts,tsx}"}, "target", false},
		{"brace-name dir cover prunes", []string{"**/{target,dist}/**/*"}, "target", true},
	}
	for _, c := range cases {
		parsed := ParseIgnorePatterns(c.ignores)
		if got := canPruneDir(c.dir, parsed, buildNegReach(parsed)); got != c.want {
			t.Errorf("%s: canPruneDir(%q, %v) = %v, want %v", c.name, c.dir, c.ignores, got, c.want)
		}
	}
}

func TestGlobalIgnoreMatcherReopensMatchingDirectoryNode(t *testing.T) {
	for _, test := range []struct {
		name    string
		pattern string
		want    bool
	}{
		{name: "bare directory node", pattern: "!ignored", want: true},
		{name: "rooted directory does not match relative node", pattern: "!/ignored", want: false},
		{name: "directory-only node", pattern: "!ignored/", want: true},
		{name: "directory and contents", pattern: "!ignored/**", want: true},
		{name: "directory files", pattern: "!ignored/**/*", want: false},
		{name: "one file", pattern: "!ignored/keep.ts", want: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			matcher := NewGlobalIgnoreMatcher(
				RslintConfig{{Ignores: []string{test.pattern}}},
				"/repo",
				nil,
			)
			assert.Equal(t, matcher.ReopensDirectoryNode("/repo/ignored", ""), test.want)
		})
	}

	for _, test := range []struct {
		name     string
		patterns []string
		want     bool
	}{
		{name: "single-level descendant", patterns: []string{"!dir/*"}, want: true},
		{name: "recursive descendant", patterns: []string{"!dir/**/*"}, want: true},
		{name: "exact descendant", patterns: []string{"!dir/child"}, want: true},
		{name: "later positive wins", patterns: []string{"!dir/child/", "dir/*"}, want: false},
		{name: "later negation wins", patterns: []string{"dir/*", "!dir/child/"}, want: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			matcher := NewGlobalIgnoreMatcher(
				RslintConfig{{Ignores: test.patterns}},
				"/repo",
				nil,
			)
			assert.Equal(t, matcher.ReopensDirectoryNode("/repo/dir/child", ""), test.want)
		})
	}
}

// --- Unit: ParseIgnorePattern remaining switch-arm inputs ---
// TestParseIgnorePattern_Classification already pins braces/`**`/`./`/`//`. This
// fills the glob-metachar and rooted/trailing forms the task flags: `?`,
// `[abc]`, rooted `/foo`, trailing `foo/`, bare `**`. All land in
// dirAbsoluteBlock (none ends `/**/*` nor `/*`-not-`/**`), so a future switch
// change that special-cased any of them would flip a Kind here. Values verified
// by running ParseIgnorePattern directly.
func TestParseIgnorePattern_GlobMetacharAndRootedArms(t *testing.T) {
	cases := []struct {
		raw     string
		glob    string
		negated bool
		kind    dirKind
	}{
		{"?", "?", false, dirAbsoluteBlock},                  // single-char wildcard, no dir suffix
		{"[abc]", "[abc]", false, dirAbsoluteBlock},          // bracket class, no dir suffix
		{"**", "**", false, dirAbsoluteBlock},                // bare doublestar
		{"/foo", "/foo", false, dirAbsoluteBlock},            // rooted: leading "/" survives NormalizePath
		{"foo/", "foo/", false, dirAbsoluteBlock},            // trailing slash: not "/*" nor "/**/*"
		{"src/?.ts", "src/?.ts", false, dirAbsoluteBlock},    // `?` in name, file-ish, still default arm
		{"a[bc]d", "a[bc]d", false, dirAbsoluteBlock},        // bracket mid-segment
		{"!?", "?", true, dirAbsoluteBlock},                  // negated single-char wildcard
		{"![abc]/x", "[abc]/x", true, dirAbsoluteBlock},      // negated bracket dir (no /**/* suffix)
		{"!/foo/**/*", "/foo/**/*", true, dirFileLevelCover}, // rooted negated file-level cover
	}
	for _, c := range cases {
		p := ParseIgnorePattern(c.raw)
		if p.Glob != c.glob || p.Negated != c.negated || p.Kind != c.kind {
			t.Errorf("ParseIgnorePattern(%q) = {Glob:%q Negated:%v Kind:%d}, want {Glob:%q Negated:%v Kind:%d}",
				c.raw, p.Glob, p.Negated, p.Kind, c.glob, c.negated, c.kind)
		}
	}
}

// --- Unit: isDirAbsolutelyBlocked ancestor-segment scan ---
// The predicate matches dirPath itself AND every ancestor prefix (probing both
// `partial` and `partial+"/x"`). This is the "directory blocking is absolute"
// machinery shared by GetConfigForFile and canPruneDir. The existing coverage
// reaches it only indirectly (single-segment dirs in the canPruneDir table, or
// via the walk); pin the multi-segment ancestor scan directly so a regression
// in the segment loop (e.g. off-by-one on `j`, or dropping the `/x` probe)
// can't hide behind file-level agreement. Values verified by running
// isDirAbsolutelyBlocked directly.
func TestIsDirAbsolutelyBlocked_AncestorScan(t *testing.T) {
	cases := []struct {
		name    string
		dir     string
		ignores []string
		want    bool
	}{
		// pattern matches a MIDDLE ancestor segment of a/b/c.
		{"**/b blocks via ancestor a/b", "a/b/c", []string{"**/b"}, true},
		{"**/b/** blocks via ancestor a/b", "a/b/c", []string{"**/b/**"}, true},
		{"a/** blocks via ancestor a", "a/b/c", []string{"a/**"}, true},
		{"bare ancestor name blocks descendant", "foo/bar/baz", []string{"foo"}, true},
		{"bare name blocks self", "foo", []string{"foo"}, true},
		// negative: no ancestor segment matches.
		{"**/b does not block x/y/z", "x/y/z", []string{"**/b"}, false},
		{"sibling-name ancestor not matched", "target/sub", []string{"targetx"}, false},
		// the `dir+"/x"` probe is what lets a bare-dir pattern match a leaf dir:
		// `build` matches "build" directly; `**/dist` matches "a/dist" leaf.
		{"**/dist blocks leaf dist via /x probe", "a/dist", []string{"**/dist"}, true},
		// file-level and negation patterns are excluded by Kind — never block.
		{"file-level cover never dir-blocks", "target/sub", []string{"target/**/*"}, false},
		{"single-level X/* never dir-blocks", "dist/sub", []string{"dist/*"}, false},
		{"negated absolute never dir-blocks", "build/sub", []string{"!build/**"}, false},
	}
	for _, c := range cases {
		parsed := ParseIgnorePatterns(c.ignores)
		if got := isDirAbsolutelyBlocked(c.dir, parsed); got != c.want {
			t.Errorf("%s: isDirAbsolutelyBlocked(%q, %v) = %v, want %v", c.name, c.dir, c.ignores, got, c.want)
		}
	}
}

func TestDirectoryBlockMatcherCachesLexicalDirectory(t *testing.T) {
	patterns := ParseIgnorePatterns([]string{"dist/**", "**/build", "!dist/keep.ts"})
	tests := []struct {
		name      string
		cwd       string
		filePaths []string
	}{
		{"unix", "/repo", []string{
			"/repo/src/a.ts",
			"/repo/src/b.ts",
			"/repo/dist/a.ts",
			"/repo/dist/b.ts",
		}},
		{"windows separators", `C:\repo`, []string{
			`C:\repo\src\a.ts`,
			`C:\repo\src\b.ts`,
			"C:/repo/src/c.ts",
		}},
		{"relative root", "", []string{"a.ts", "b.ts"}},
	}

	for _, test := range tests {
		matcher := newDirectoryBlockMatcher(patterns, test.cwd)
		uniqueDirectories := make(map[string]struct{})
		for _, filePath := range test.filePaths {
			got := matcher.blocksFileDirectory(filePath)
			want := isDirBlockedByIgnores(filePath, patterns, test.cwd)
			if got != want {
				t.Errorf("%s filePath=%q cwd=%q: cached=%v direct=%v", test.name, filePath, test.cwd, got, want)
			}
			uniqueDirectories[tspath.GetDirectoryPath(filePath)] = struct{}{}
		}

		cacheEntries := 0
		matcher.results.entries.Range(func(_, _ any) bool {
			cacheEntries++
			return true
		})
		if cacheEntries != len(uniqueDirectories) {
			t.Fatalf("%s cache entries = %d, want one per lexical directory (%d)", test.name, cacheEntries, len(uniqueDirectories))
		}
	}
}

func TestIsDirAbsolutelyBlockedAboveFloor(t *testing.T) {
	for _, test := range []struct {
		patterns []string
		floor    int
		want     bool
	}{
		{[]string{"unrelated", "a"}, 0, true},
		{[]string{"unrelated", "a"}, 1, false},
		{[]string{"unrelated", "a/b"}, 1, true},
		{[]string{"unrelated", "a/b"}, 2, false},
		{[]string{"unrelated", "a/b/c"}, 2, true},
		{[]string{"unrelated", "a/b/c"}, 3, false},
		{[]string{"!a/**", "a/**/*"}, 0, false},
		{[]string{"unrelated", "a/b", "!a/b/c"}, 1, true},
	} {
		if got := isDirAbsolutelyBlockedAboveFloor("a/b/c", ParseIgnorePatterns(test.patterns), test.floor); got != test.want {
			t.Errorf("patterns=%v floor=%d: got %v, want %v", test.patterns, test.floor, got, test.want)
		}
	}
}

// --- Unit: segPrefixEither / negReach.overlaps segment boundary ---
// overlaps drives the negation-aware half of canPruneDir. Its correctness hinges
// on segPrefixEither being SEGMENT-anchored (bidirectional): a negation target
// inside the dir, OR the dir inside the negation's covered range, but never a
// mere string-prefix collision (`foo` vs `foobar`). The canPruneDir table hits
// the happy paths; pin the boundary directly — especially the false cases that a
// naive strings.HasPrefix would wrongly report true.
func TestSegPrefixEither_Boundary(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"target", "target", true},        // equal
		{"target", "target/keep", true},   // a is segment-prefix of b
		{"tests/e2e", "tests", true},      // b is segment-prefix of a (dir inside negation range)
		{"tests", "tests/e2e/spec", true}, // a is deep segment-prefix of b
		{"target", "targetX", false},      // string-prefix but NOT segment-prefix
		{"foo", "foobar", false},          // classic non-overlap
		{"foobar", "foo", false},          // reversed non-overlap
		{"a/b", "a/bc", false},            // segment boundary inside second segment
		{"a/b", "a/b/c", true},            // nested
		{"", "anything", false},           // empty is NOT a segment-prefix of a non-empty path (no leading "/")
		{"", "", true},                    // empty equals empty
	}
	for _, c := range cases {
		if got := segPrefixEither(c.a, c.b); got != c.want {
			t.Errorf("segPrefixEither(%q, %q) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}

// overlaps composes segPrefixEither over a built negReach. Pin the boundary at
// the negReach level too: a sibling-name negation (`!targetX/...`) must NOT
// protect `target`, and an unrooted negation always overlaps. This is the exact
// soundness lever canPruneDir relies on.
func TestNegReach_OverlapsBoundary(t *testing.T) {
	cases := []struct {
		name     string
		negation string
		dir      string
		want     bool
	}{
		{"exact target protects target", "!target/keep/**/*", "target", true},
		{"sibling targetX does not protect target", "!targetX/keep/**/*", "target", false},
		{"foo negation does not overlap foobar", "!foo/**/*", "foobar", false},
		{"deep negation protects ancestor dir", "!tests/e2e/**/*", "tests", true},
		{"deep negation protects exact dir", "!tests/e2e/**/*", "tests/e2e", true},
		{"unrooted negation overlaps anything", "!**/keep/**/*", "whatever/deep", true},
		{"leading-wildcard negation is unrooted", "!*.log", "anything", true},
	}
	for _, c := range cases {
		parsed := ParseIgnorePatterns([]string{c.negation})
		neg := buildNegReach(parsed)
		if got := neg.overlaps(c.dir); got != c.want {
			t.Errorf("%s: overlaps(%q) under %q = %v, want %v", c.name, c.dir, c.negation, got, c.want)
		}
	}
}

// A case-insensitive filesystem changes matching, not whether an anchored
// negation has an anchored prefix. Preserve that prefix and fold only the
// overlap comparison; otherwise one unrelated negation disables every
// file-level directory prune on macOS/Windows.
func TestNegReach_CaseInsensitiveAnchoredPrefix(t *testing.T) {
	parsed := ParseIgnorePatterns([]string{
		"**/TARGET/**/*",
		"!Scripts/**/Debug",
	})
	for i := range parsed {
		parsed[i].CaseInsensitive = true
	}

	neg := buildNegReach(parsed)
	assert.Equal(t, len(neg.prefixes), 1)
	assert.Equal(t, neg.prefixes[0].unrooted, false)
	assert.Equal(t, neg.prefixes[0].literal, "Scripts")
	assert.Equal(t, neg.prefixes[0].caseInsensitive, true)
	assert.Assert(t, neg.overlaps("scripts"), "case-folded exact prefix must overlap")
	assert.Assert(t, neg.overlaps("SCRIPTS/pkg"), "case-folded descendant must overlap")
	assert.Assert(t, !neg.overlaps("target"), "unrelated target must remain prunable")
	assert.Assert(t, canPruneDir("target", parsed, neg), "unrelated ignored target must be pruned")
}

// --- Unit: buildNegReach with glob-metachar / double-slash negations ---
// TestBuildNegReach covers brace, dotslash, and mid-pattern metachars. Fill the
// `?`, `[abc]`, and double-slash forms: literalSegmentPrefix must stop at the
// first metachar (so `?`/`[` in the FIRST segment → unrooted; in a LATER segment
// → literal up to the segment before it), and normalize must collapse `//`
// before the literal is extracted. Values verified by running buildNegReach
// directly.
func TestBuildNegReach_MetacharAndDoubleSlash(t *testing.T) {
	got := buildNegReach(ParseIgnorePatterns([]string{
		"!src/a?b/keep/**/*",   // `?` in 2nd segment → literal "src"
		"!src/[abc]/keep/**/*", // bracket in 2nd segment → literal "src"
		"!a?b/keep/**/*",       // `?` in 1st segment → no concrete prefix → unrooted
		"![abc]/keep/**/*",     // bracket in 1st segment → unrooted
		"!a/b//c/**/*",         // double-slash collapses → literal "a/b/c"
		"!deep/path/no/meta",   // no metachar at all → whole path is the literal
	})).prefixes
	want := []negPrefix{
		{literal: "src"},
		{literal: "src"},
		{unrooted: true},
		{unrooted: true},
		{literal: "a/b/c"},
		{literal: "deep/path/no/meta"},
	}
	assert.Equal(t, len(got), len(want), "got %+v", got)
	for i := range want {
		assert.Equal(t, got[i], want[i], "entry %d", i)
	}
}

func TestIgnorePatternCompiledGlobParity(t *testing.T) {
	longUnderscores := strings.Repeat("_", 96)
	patterns := []string{
		"",
		"*",
		"**",
		"**/*",
		"*.js",
		"**/*.js",
		"**/*.test.ts",
		"**/*_foo",
		"**/foo",
		"**/.git",
		"**/a.js",
		"dir",
		"dir/",
		"/dir",
		"/dir/",
		"/",
		"//",
		"a/b",
		"a//b",
		`a\b`,
		"dir/*",
		"dir/**",
		"dir/**/*",
		"dir/**/*.js",
		"dir/**/*_foo",
		"a/b/**",
		"a/b/**/*",
		"a/b/**/*.test.ts",
		"/dir/**",
		"/dir/**/*",
		"/dir/**/*.js",
		"a//b/**",
		"a//b/**/*",
		"**/dist/**",
		"**/dist/**/*",
		"**/dist/**/*.ts",
		"**/a/b/**",
		"**/a/b/**/*",
		"**/a/b/**/*.ts",
		"**/a/a/**",
		"**/a/a/**/*",
		"**/ab/a/**",
		"**/ab/a/**/*",
		"**/aa/**",
		"**/aa/**/*",
		"**/__/**",
		"**/__/**/*",
		"**/__/**/*.ts",
		"**//dist/**",
		"**/dist//**",
		"**//dist/**/*",
		"**/dist///**/*",
		"/**",
		"/**/*",
		"/**/foo",
		"**/**",
		"dir/**/**",
		"dir/[ab]*",
		"dir/{a,b}",
		"dir/?.js",
		`dir/\*.js`,
		".env",
		".git/**",
		".vscode/**/*",
		"src/\ufffd.ts",
		"src/\xff.ts",
		"**/*\ufffd",
		"**/*\xff",
		"DIR/**",
		"**/FOO",
		"DIR/**/*.JS",
		"İ/**",
		"**/İ",
		"İ/**/*",
	}
	candidates := []string{
		"",
		"/",
		"//",
		"a",
		"a.js",
		"A.JS",
		".js",
		"/.js",
		"foo",
		"FOO",
		"foo/",
		"/foo",
		"/foo/",
		"a/foo",
		"a/FOO",
		"a/foo/",
		"a//foo",
		"dir",
		"DIR",
		"dir/",
		"dir//",
		"/dir",
		"/dir/",
		"/dir/a",
		"/dir/a.js",
		"/dir/a/",
		"dir/a",
		"dir/a/",
		"dir/a.js",
		"DIR/A.JS",
		"dir/.js",
		"dir//.js",
		"dir/foo",
		"dir/test_foo",
		"dir/sub",
		"dir/sub/",
		"dir/sub/a",
		"dir/sub/a.js",
		"dir/sub/test_foo",
		"a/b",
		"a/b/",
		"a/b/c",
		"a/b/c.js",
		"a/b/c.test.ts",
		"a/b/sub/",
		"a//b",
		"a//b/",
		"a//b/c.js",
		"dist",
		"dist/",
		"/dist",
		"/dist/",
		"/dist/a",
		"/dist/a.ts",
		"a/dist",
		"a/dist/",
		"a/dist/a.ts",
		"a/dist/.ts",
		"a/dist/sub/",
		"a/dist/sub/a.ts",
		"a/dist/dist/",
		"prefix_dist/dist/a.js",
		"prefix_dist/dist/a.ts",
		"dist_old/prefix_dist/dist",
		"dist_old/prefix_dist/dist/",
		"dist_old/prefix_dist/dist/a.ts",
		"x/a/b",
		"x/a/b/",
		"x/a/b/c.ts",
		"a/a/a",
		"a/a/a/b.ts",
		"a/ab/a/a",
		"a/ab/a/a/b.ts",
		"ab/ab/a",
		"ab/ab/a/b.ts",
		"xa/a/a",
		"xa/a/a/",
		"xa/a/a/b.ts",
		"aaa/aa",
		"aaa/aa/",
		"aaa/aa/x",
		"src/" + longUnderscores + "/app.ts",
		"src/" + longUnderscores + "/__/app.ts",
		`a\b`,
		`dir\a.js`,
		`dir/a\b.js`,
		"./dir/a.js",
		".env",
		"dir/.env",
		".git",
		".git/",
		".git/config",
		"a/.git",
		"a/.git/",
		"\xff",
		"dir/\xff",
		"dir/\xff.js",
		"src/\xff.ts",
		"\ufffd",
		"dir/\ufffd.js",
		"src/\ufffd.ts",
		"İ",
		"İ/a.js",
		"i\u0307/a.js",
	}

	if compileDoublestarGlob("**/dist/**").kind != compiledGlobAnyDepthSubtree {
		t.Fatalf("expected compiledGlobAnyDepthSubtree for **/dist/**, got %d", compileDoublestarGlob("**/dist/**").kind)
	}
	if compileDoublestarGlob("**/dist/**/*").kind != compiledGlobAnyDepthDirSuffix {
		t.Fatalf("expected compiledGlobAnyDepthDirSuffix for **/dist/**/*, got %d", compileDoublestarGlob("**/dist/**/*").kind)
	}
	if compileDoublestarGlob("**/dist/**/*.ts").kind != compiledGlobAnyDepthDirSuffix {
		t.Fatalf("expected compiledGlobAnyDepthDirSuffix for **/dist/**/*.ts, got %d", compileDoublestarGlob("**/dist/**/*.ts").kind)
	}

	csSlice := make([]IgnorePattern, len(patterns))
	ciSlice := make([]IgnorePattern, len(patterns))
	for i, pat := range patterns {
		csSlice[i] = IgnorePattern{Glob: pat}
		ciSlice[i] = IgnorePattern{Glob: pat, CaseInsensitive: true}
	}
	compiledCS := compileIgnorePatternGlobs(csSlice)
	compiledCI := compileIgnorePatternGlobs(ciSlice)

	for i, pat := range patterns {
		cg := compileDoublestarGlob(pat)
		parsed := ParseIgnorePattern(pat)
		parsedSlice := []IgnorePattern{parsed}
		parsedCompiled := compileIgnorePatternGlobs(parsedSlice)

		for _, cand := range candidates {
			wantCS := utils.MatchGlob(pat, cand)
			if got := cg.match(cand); got != wantCS {
				t.Fatalf("compileDoublestarGlob(%q) [kind=%d].match(%q) = %v, want %v", pat, cg.kind, cand, got, wantCS)
			}
			if got := ignorePatternMatchesAt(csSlice, compiledCS, i, cand); got != wantCS {
				t.Fatalf("ignorePatternMatchesAt CS(%q, %q) = %v, want %v", pat, cand, got, wantCS)
			}
			if got := ignorePatternMatchesAt(csSlice, nil, i, cand); got != wantCS {
				t.Fatalf("ignorePatternMatchesAt nil CS(%q, %q) = %v, want %v", pat, cand, got, wantCS)
			}

			wantParsed := utils.MatchGlob(parsed.Glob, cand)
			if got := ignorePatternMatchesAt(parsedSlice, parsedCompiled, 0, cand); got != wantParsed {
				t.Fatalf("parsed compiled(%q -> %q, %q) = %v, want %v", pat, parsed.Glob, cand, got, wantParsed)
			}

			wantCI := utils.MatchGlob(strings.ToLower(pat), strings.ToLower(cand))
			if got := ignorePatternMatchesAt(ciSlice, compiledCI, i, cand); got != wantCI {
				t.Fatalf("ignorePatternMatchesAt CI(%q, %q) = %v, want %v", pat, cand, got, wantCI)
			}
			if got := ignorePatternMatchesAt(ciSlice, nil, i, cand); got != wantCI {
				t.Fatalf("ignorePatternMatchesAt nil CI(%q, %q) = %v, want %v", pat, cand, got, wantCI)
			}
		}
	}
}

func TestIgnorePatternWholeSystemAllocationInvariants(t *testing.T) {
	if unsafe.Sizeof(uintptr(0)) == 8 {
		if unsafe.Sizeof(IgnorePattern{}) != 32 {
			t.Fatalf("sizeof(IgnorePattern) = %d, want 32 bytes on 64-bit platforms", unsafe.Sizeof(IgnorePattern{}))
		}
		if unsafe.Sizeof(configTargetEntry{}) != 48 {
			t.Fatalf("sizeof(configTargetEntry) = %d, want 48 bytes on 64-bit platforms", unsafe.Sizeof(configTargetEntry{}))
		}
	}

	// All-fallback pattern lists must allocate zero []compiledGlob slices.
	fallbackRaw := make([]string, 64)
	for i := range fallbackRaw {
		fallbackRaw[i] = fmt.Sprintf("packages/pkg%d/**/fixtures/*.{js,ts}", i)
	}
	fallbackPatterns := ParseIgnorePatterns(fallbackRaw)
	if allocs := testing.AllocsPerRun(100, func() {
		if compiled := compileIgnorePatternGlobs(fallbackPatterns); compiled != nil {
			t.Fatalf("expected nil compiled slice for all-fallback patterns, got len=%d", len(compiled))
		}
	}); allocs != 0 {
		t.Fatalf("compileIgnorePatternGlobs allocated %.1f allocs/op on all-fallback patterns, want 0", allocs)
	}

	// Reusable resolver with 512 and 513 indexed literal paths (plain and
	// leading ./) must not retain patterns, allocate compiledGlob slices, or
	// suffer a 512-pattern cutoff cliff.
	catalog := baseRuleCatalog()
	for _, count := range []int{512, 513, 4096} {
		plainLiterals := literalFileIgnoresForTest(count)
		dotSlashLiterals := append([]string(nil), plainLiterals...)
		dotSlashLiterals[0] = "./" + dotSlashLiterals[0]

		plainCfg := RslintConfig{{Files: []string{"**/*.ts"}, Ignores: plainLiterals}}
		dotSlashCfg := RslintConfig{{Files: []string{"**/*.ts"}, Ignores: dotSlashLiterals}}

		literalResolver := NewFileConfigResolver(plainCfg, "/repo", catalog)
		fm := literalResolver.targetResolver.entries[0].fileIgnores
		if fm == nil || fm.patterns != nil || fm.compiled != nil || len(fm.steps) != 1 || len(fm.steps[0].literals) != count {
			t.Fatalf("%d-literal fileIgnoreMatcher retained unexpected state: %+v", count, fm)
		}
		dotSlashResolver := NewFileConfigResolver(dotSlashCfg, "/repo", catalog)
		dotFM := dotSlashResolver.targetResolver.entries[0].fileIgnores
		if dotFM == nil || dotFM.patterns != nil || dotFM.compiled != nil || len(dotFM.steps) != 1 || len(dotFM.steps[0].literals) != count {
			t.Fatalf("%d-dotslash-literal fileIgnoreMatcher retained unexpected state: %+v", count, dotFM)
		}
		if _, ok := dotFM.steps[0].literals["src/generated/file0.ts"]; !ok {
			t.Fatalf("%d: leading ./ literal key was not canonically normalized into map", count)
		}

		plainAllocs := testing.AllocsPerRun(50, func() {
			NewFileConfigResolver(plainCfg, "/repo", catalog)
		})
		dotSlashAllocs := testing.AllocsPerRun(50, func() {
			NewFileConfigResolver(dotSlashCfg, "/repo", catalog)
		})
		// At 512..513 literals, SwissTable uses one table (12 allocs total);
		// at 4096 literals, SwissTable preallocates 8 sub-tables upfront (26 allocs)
		// with zero intermediate split allocations.
		wantAllocs := 12.0
		if count == 4096 {
			wantAllocs = 26.0
		}
		if plainAllocs != wantAllocs || dotSlashAllocs != wantAllocs {
			t.Fatalf("count=%d literal resolver allocs: plain=%.1f dotSlash=%.1f, want %.1f", count, plainAllocs, dotSlashAllocs, wantAllocs)
		}
		if count == 4096 {
			continue
		}

		// Normalizing inputs (backslashes, interior /./) must be parsed at most once
		// per entry during reusable resolver construction at both 512 and 513, even
		// when a trailing negation follows a long literal run.
		backslashLits := make([]string, count)
		interiorDotLits := make([]string, count)
		for i := range count {
			backslashLits[i] = fmt.Sprintf(`packages\web\src\generated\models\file%03d.ts`, i)
			interiorDotLits[i] = fmt.Sprintf("packages/web/./src/generated/models/file%03d.ts", i)
		}
		backslashNeg := append([]string(nil), backslashLits[:count-1]...)
		backslashNeg = append(backslashNeg, "!packages/web/src/generated/models/file000.ts")

		maxSingleParseAllocs := float64(count + 18)
		for _, tc := range []struct {
			name    string
			ignores []string
		}{
			{fmt.Sprintf("%d_backslash_literals", count), backslashLits},
			{fmt.Sprintf("%d_interior_dot_literals", count), interiorDotLits},
			{fmt.Sprintf("%d_backslash_plus_negation", count-1), backslashNeg},
		} {
			cfg := RslintConfig{{
				Files:   []string{"**/*.ts"},
				Ignores: tc.ignores,
				Rules:   Rules{"no-console": "error"},
			}}
			allocs := testing.AllocsPerRun(50, func() {
				NewFileConfigResolver(cfg, "/repo", catalog)
			})
			if allocs > maxSingleParseAllocs {
				t.Fatalf("%s double-parsed normalizing ignores: got %.1f allocs/op, want <= %.1f", tc.name, allocs, maxSingleParseAllocs)
			}
			res := NewFileConfigResolver(cfg, "/repo", catalog)
			for _, probe := range []string{
				"/repo/packages/web/src/generated/models/file000.ts",
				"/repo/packages/web/src/generated/models/file001.ts",
				fmt.Sprintf("/repo/packages/web/src/generated/models/file%03d.ts", count-2),
				fmt.Sprintf("/repo/packages/web/src/generated/models/file%03d.ts", count-1),
				"/repo/packages/web/src/app.ts",
			} {
				got := res.ConfigForFile(probe) != nil
				want := cfg.GetConfigForFile(probe, "/repo") != nil
				if got != want {
					t.Fatalf("%s probe %s: reusable=%v oneShot=%v", tc.name, probe, got, want)
				}
			}
		}

		// Mixed fallback-dominated lists (256 fallback + 8 literals + tail fallback)
		// must share one backing slice across both non-literal steps through
		// NewFileConfigResolver at 512 and 513 entries.
		tailFallbackCount := count - 256 - 8
		mixed := make([]string, 0, count)
		for i := range 256 {
			mixed = append(mixed, fmt.Sprintf("packages/pkg%d/**/fixtures/*.{js,ts}", i))
		}
		mixed = append(mixed, literalFileIgnoresForTest(8)...)
		for i := 256; i < 256+tailFallbackCount; i++ {
			mixed = append(mixed, fmt.Sprintf("packages/pkg%d/**/fixtures/*.{js,ts}", i))
		}
		mixedCfg := RslintConfig{{
			Files:   []string{"**/*.ts"},
			Ignores: mixed,
			Rules:   Rules{"no-console": "error"},
		}}
		mixedRes := NewFileConfigResolver(mixedCfg, "/repo", catalog)
		mixedResFM := mixedRes.targetResolver.entries[0].fileIgnores
		if mixedResFM == nil || len(mixedResFM.steps) != 3 ||
			mixedResFM.steps[0].compiled != nil || mixedResFM.steps[2].compiled != nil ||
			len(mixedResFM.steps[0].patterns) != 256 || len(mixedResFM.steps[2].patterns) != tailFallbackCount {
			t.Fatalf("count=%d unexpected resolver mixed steps: %+v", count, mixedResFM)
		}
		stepByteSpan := uintptr(unsafe.Pointer(&mixedResFM.steps[2].patterns[0])) - uintptr(unsafe.Pointer(&mixedResFM.steps[0].patterns[0]))
		if stepByteSpan != 256*unsafe.Sizeof(IgnorePattern{}) {
			t.Fatalf("count=%d resolver mixed fallback segments did not share one contiguous backing slice (span=%d B)", count, stepByteSpan)
		}
		if gotCap := cap(mixedResFM.steps[0].patterns); gotCap != 256+tailFallbackCount {
			t.Fatalf("count=%d mixed retained backing cap=%d, want %d", count, gotCap, 256+tailFallbackCount)
		}
		if mixedAllocs := testing.AllocsPerRun(50, func() {
			NewFileConfigResolver(mixedCfg, "/repo", catalog)
		}); mixedAllocs > 12 {
			t.Fatalf("count=%d resolver mixed fallback allocated extra copies: got %.1f allocs/op, want <= 12", count, mixedAllocs)
		}
		for _, probe := range []string{
			"/repo/packages/pkg0/sub/fixtures/a.ts",
			"/repo/src/generated/file0.ts",
			fmt.Sprintf("/repo/packages/pkg%d/sub/fixtures/b.ts", 256+tailFallbackCount-1),
			"/repo/packages/pkg0/src/app.ts",
		} {
			if got, want := mixedRes.ConfigForFile(probe) != nil, mixedCfg.GetConfigForFile(probe, "/repo") != nil; got != want {
				t.Fatalf("count=%d mixed probe %s: reusable=%v oneShot=%v", count, probe, got, want)
			}
		}

		// Conversely, literal-dominated mixed lists (2 globs + (count-4) literals + 2 globs)
		// must compact the 4 retained globs into one 4-element backing slice through
		// NewFileConfigResolver at 512 and 513 entries.
		sparseGlobs := make([]string, 0, count)
		sparseGlobs = append(sparseGlobs, "dist/**", "build/**")
		sparseGlobs = append(sparseGlobs, literalFileIgnoresForTest(count-4)...)
		sparseGlobs = append(sparseGlobs, "out/**", "coverage/**")
		sparseCfg := RslintConfig{{
			Files:   []string{"**/*.ts"},
			Ignores: sparseGlobs,
			Rules:   Rules{"no-console": "error"},
		}}
		sparseRes := NewFileConfigResolver(sparseCfg, "/repo", catalog)
		sparseResFM := sparseRes.targetResolver.entries[0].fileIgnores
		if sparseResFM == nil || len(sparseResFM.steps) != 3 ||
			cap(sparseResFM.steps[0].patterns) != 4 ||
			cap(sparseResFM.steps[2].patterns) != 2 {
			t.Fatalf("count=%d resolver literal-dominated mixed list did not compact into 4-element backing slice: cap0=%d cap2=%d",
				count, cap(sparseResFM.steps[0].patterns), cap(sparseResFM.steps[2].patterns))
		}
		sparseByteSpan := uintptr(unsafe.Pointer(&sparseResFM.steps[2].patterns[0])) - uintptr(unsafe.Pointer(&sparseResFM.steps[0].patterns[0]))
		if sparseByteSpan != 2*unsafe.Sizeof(IgnorePattern{}) {
			t.Fatalf("count=%d resolver literal-dominated segments did not share one 4-element compact slice (span=%d B)", count, sparseByteSpan)
		}
		for _, probe := range []string{
			"/repo/dist/app.ts",
			"/repo/src/generated/file0.ts",
			"/repo/coverage/report.ts",
			"/repo/src/app.ts",
		} {
			if got, want := sparseRes.ConfigForFile(probe) != nil, sparseCfg.GetConfigForFile(probe, "/repo") != nil; got != want {
				t.Fatalf("count=%d sparse probe %s: reusable=%v oneShot=%v", count, probe, got, want)
			}
		}
	}

	// Paths containing U+FFFD or invalid UTF-8 every 9th entry (8 literals + 1
	// non-literal repeated) must stop lookahead at each boundary so each 8-literal
	// map uses a single 8-slot SwissTable group (2 allocs/map) rather than scanning
	// past boundaries and over-sizing maps quadratically.
	for _, sepPattern := range []string{"src/file\ufffd.ts", "src/file\xff.ts"} {
		ignores1152 := replacementInterleavedIgnoresForTest(1152, sepPattern)
		cfg1152 := RslintConfig{{Files: []string{"**/*.ts"}, Ignores: ignores1152, Rules: Rules{"no-console": "error"}}}
		allocs1152 := testing.AllocsPerRun(20, func() {
			NewFileConfigResolver(cfg1152, "/repo", catalog)
		})

		ignores2304 := replacementInterleavedIgnoresForTest(2304, sepPattern)
		cfg2304 := RslintConfig{{Files: []string{"**/*.ts"}, Ignores: ignores2304, Rules: Rules{"no-console": "error"}}}
		allocs2304 := testing.AllocsPerRun(20, func() {
			NewFileConfigResolver(cfg2304, "/repo", catalog)
		})

		// 128 runs * 2 allocs/map + ~15 fixed allocs = 271 allocs (any mapHint > 8
		// allocates >= 4 objects/map, jumping > 520 allocs at 1152 and > 1040 at 2304).
		if allocs1152 > 280 || allocs2304 > 540 {
			t.Fatalf("sep=%q over-allocated literal maps across boundaries: 1152=%.1f allocs (want <= 280), 2304=%.1f allocs (want <= 540)",
				sepPattern, allocs1152, allocs2304)
		}
		res := NewFileConfigResolver(cfg1152, "/repo", catalog)
		if gotSteps, wantSteps := len(res.targetResolver.entries[0].fileIgnores.steps), 2*(1152/9); gotSteps != wantSteps {
			t.Fatalf("sep=%q steps=%d, want %d", sepPattern, gotSteps, wantSteps)
		}
		for _, probe := range []string{"/repo/src/generated/file0.ts", "/repo/src/file\xff.ts", "/repo/src/app.ts"} {
			if got, want := res.ConfigForFile(probe) != nil, cfg1152.GetConfigForFile(probe, "/repo") != nil; got != want {
				t.Fatalf("sep=%q probe %q: reusable=%v oneShot=%v", sepPattern, probe, got, want)
			}
		}
	}

	// Moving 17 fallback globs before vs after 4,079 literal paths (4,096 total)
	// must size the unclipped retained backing slice to exact cap=17 in both
	// orderings (if over-reserved e.g. 34, unclipped cap(patterns) fails immediately).
	globsFirst4096, globsLast4096 := ordered17GlobsAnd4079LiteralsForTest()
	globsFirstCfg := RslintConfig{{Files: []string{"**/*.ts"}, Ignores: globsFirst4096, Rules: Rules{"no-console": "error"}}}
	globsLastCfg := RslintConfig{{Files: []string{"**/*.ts"}, Ignores: globsLast4096, Rules: Rules{"no-console": "error"}}}
	firstRes := NewFileConfigResolver(globsFirstCfg, "/repo", catalog)
	lastRes := NewFileConfigResolver(globsLastCfg, "/repo", catalog)
	if gotCap := cap(firstRes.targetResolver.entries[0].fileIgnores.steps[0].patterns); gotCap != 17 {
		t.Fatalf("17-globs-first unclipped retained backing cap=%d, want 17", gotCap)
	}
	if gotCap := cap(lastRes.targetResolver.entries[0].fileIgnores.steps[1].patterns); gotCap != 17 {
		t.Fatalf("17-globs-last unclipped retained backing cap=%d, want 17", gotCap)
	}
	for _, probe := range []string{
		"/repo/packages/pkg0/sub/fixtures/a.ts",
		"/repo/packages/pkg16/sub/fixtures/b.ts",
		"/repo/src/generated/file0.ts",
		"/repo/src/generated/file4078.ts",
		"/repo/src/app.ts",
	} {
		want := globsFirstCfg.GetConfigForFile(probe, "/repo") != nil
		if gotFirst, gotLast := firstRes.ConfigForFile(probe) != nil, lastRes.ConfigForFile(probe) != nil; gotFirst != want || gotLast != want {
			t.Fatalf("4096 17-glob probe %s: first=%v last=%v want=%v", probe, gotFirst, gotLast, want)
		}
	}
	firstAllocs := testing.AllocsPerRun(20, func() {
		NewFileConfigResolver(globsFirstCfg, "/repo", catalog)
	})
	lastAllocs := testing.AllocsPerRun(20, func() {
		NewFileConfigResolver(globsLastCfg, "/repo", catalog)
	})
	if firstAllocs != lastAllocs || firstAllocs != 27 {
		t.Fatalf("17-globs-first allocs=%.1f, 17-globs-last allocs=%.1f, want both 27", firstAllocs, lastAllocs)
	}

	// Globs containing ".." in directory names (v1..v2) or redundant parent
	// prefixes before wildcards (src/../**) must be counted accurately in the
	// retained backing buffer (single 4,096-element slice, zero growth copies),
	// while paths whose metacharacters collapse away ([id]/../) must be indexed
	// as literals without bloating the 17-element retained backing buffer.
	dotDotDirGlobs := dotDotDirGlobs4096ForTest()
	dotDotDirCfg := RslintConfig{{Files: []string{"**/*.ts"}, Ignores: dotDotDirGlobs}}
	dotDotDirRes := NewFileConfigResolver(dotDotDirCfg, "/repo", catalog)
	dotDotDirFM := dotDotDirRes.targetResolver.entries[0].fileIgnores
	if dotDotDirFM == nil || len(dotDotDirFM.steps) != 0 || len(dotDotDirFM.patterns) != 4096 || cap(dotDotDirFM.patterns) != 4096 {
		t.Fatalf("4096 v1..v2 globs unexpected storage: %+v cap=%d", dotDotDirFM, cap(dotDotDirFM.patterns))
	}
	if dotDotDirAllocs := testing.AllocsPerRun(20, func() {
		NewFileConfigResolver(dotDotDirCfg, "/repo", catalog)
	}); dotDotDirAllocs > 10 {
		t.Fatalf("4096 v1..v2 globs grew slice repeatedly: allocs=%.1f, want <= 10", dotDotDirAllocs)
	}

	parentBeforeGlobs := parentBeforeGlob4096ForTest()
	parentBeforeCfg := RslintConfig{{Files: []string{"**/*.ts"}, Ignores: parentBeforeGlobs}}
	parentBeforeRes := NewFileConfigResolver(parentBeforeCfg, "/repo", catalog)
	parentBeforeFM := parentBeforeRes.targetResolver.entries[0].fileIgnores
	if parentBeforeFM == nil || len(parentBeforeFM.steps) != 0 || len(parentBeforeFM.patterns) != 4096 || cap(parentBeforeFM.patterns) != 4096 {
		t.Fatalf("4096 src/../** globs unexpected storage: %+v cap=%d", parentBeforeFM, cap(parentBeforeFM.patterns))
	}
	parseOnlyAllocs := testing.AllocsPerRun(20, func() {
		ParseIgnorePatterns(parentBeforeGlobs)
	})
	if parentBeforeAllocs := testing.AllocsPerRun(20, func() {
		NewFileConfigResolver(parentBeforeCfg, "/repo", catalog)
	}); parentBeforeAllocs > parseOnlyAllocs+10 {
		t.Fatalf("4096 src/../** globs double-parsed or grew slice repeatedly: resolver=%.1f allocs, parseOnly=%.1f allocs",
			parentBeforeAllocs, parseOnlyAllocs)
	}

	collapsedBracket := collapsedBracketSuffix4096ForTest()
	collapsedBracketCfg := RslintConfig{{Files: []string{"**/*.ts"}, Ignores: collapsedBracket, Rules: Rules{"no-console": "error"}}}
	collapsedBracketRes := NewFileConfigResolver(collapsedBracketCfg, "/repo", catalog)
	collapsedFM := collapsedBracketRes.targetResolver.entries[0].fileIgnores
	if collapsedFM == nil || len(collapsedFM.steps) != 2 ||
		cap(collapsedFM.steps[0].patterns) != 17 || len(collapsedFM.steps[1].literals) != 4079 {
		t.Fatalf("17 globs + 4079 collapsed-bracket literals unexpected storage: %+v cap0=%d",
			collapsedFM, cap(collapsedFM.steps[0].patterns))
	}
	for _, probe := range []string{
		"/repo/packages/pkg0/sub/fixtures/a.ts",
		"/repo/packages/file0007.ts",
		"/repo/src/generated/file0.ts",
		"/repo/packages/other.ts",
	} {
		if got, want := collapsedBracketRes.ConfigForFile(probe) != nil, collapsedBracketCfg.GetConfigForFile(probe, "/repo") != nil; got != want {
			t.Fatalf("collapsed-bracket probe %s: reusable=%v oneShot=%v", probe, got, want)
		}
	}
	collapsedParseOnlyAllocs := testing.AllocsPerRun(20, func() {
		ParseIgnorePatterns(collapsedBracket)
	})
	if collapsedAllocs := testing.AllocsPerRun(20, func() {
		NewFileConfigResolver(collapsedBracketCfg, "/repo", catalog)
	}); collapsedAllocs > collapsedParseOnlyAllocs+30 {
		t.Fatalf("collapsed-bracket literals normalized more than once: resolver=%.1f allocs, parseOnly=%.1f allocs",
			collapsedAllocs, collapsedParseOnlyAllocs)
	}

	globBeforeParent := globBeforeParent4096ForTest()
	globBeforeParentCfg := RslintConfig{{Files: []string{"**/*.ts"}, Ignores: globBeforeParent}}
	globBeforeParentRes := NewFileConfigResolver(globBeforeParentCfg, "/repo", catalog)
	globBeforeParentFM := globBeforeParentRes.targetResolver.entries[0].fileIgnores
	if globBeforeParentFM == nil || len(globBeforeParentFM.steps) != 0 ||
		len(globBeforeParentFM.patterns) != 4096 || cap(globBeforeParentFM.patterns) != 4096 {
		t.Fatalf("4096 **/src/.. globs unexpected storage: %+v cap=%d", globBeforeParentFM, cap(globBeforeParentFM.patterns))
	}
	globBeforeParentParseAllocs := testing.AllocsPerRun(20, func() {
		ParseIgnorePatterns(globBeforeParent)
	})
	if globBeforeParentAllocs := testing.AllocsPerRun(20, func() {
		NewFileConfigResolver(globBeforeParentCfg, "/repo", catalog)
	}); globBeforeParentAllocs > globBeforeParentParseAllocs+12 {
		t.Fatalf("4096 **/src/.. globs normalized more than once: resolver=%.1f allocs, parseOnly=%.1f allocs",
			globBeforeParentAllocs, globBeforeParentParseAllocs)
	}

	allCollapsed := allCollapsedBracketLiterals4096ForTest()
	allCollapsedCfg := RslintConfig{{Files: []string{"**/*.ts"}, Ignores: allCollapsed, Rules: Rules{"no-console": "error"}}}
	allCollapsedRes := NewFileConfigResolver(allCollapsedCfg, "/repo", catalog)
	allCollapsedFM := allCollapsedRes.targetResolver.entries[0].fileIgnores
	if allCollapsedFM == nil || len(allCollapsedFM.steps) != 2 ||
		cap(allCollapsedFM.steps[0].patterns) != 17 || len(allCollapsedFM.steps[1].literals) != 4079 {
		t.Fatalf("17 globs + 4079 all-collapsed-bracket literals unexpected storage: %+v cap0=%d",
			allCollapsedFM, cap(allCollapsedFM.steps[0].patterns))
	}
	allCollapsedParseAllocs := testing.AllocsPerRun(20, func() {
		ParseIgnorePatterns(allCollapsed)
	})
	if allCollapsedAllocs := testing.AllocsPerRun(20, func() {
		NewFileConfigResolver(allCollapsedCfg, "/repo", catalog)
	}); allCollapsedAllocs > allCollapsedParseAllocs+30 {
		t.Fatalf("4079 all-collapsed-bracket literals normalized more than once: resolver=%.1f allocs, parseOnly=%.1f allocs",
			allCollapsedAllocs, allCollapsedParseAllocs)
	}

	// Medium literal run followed by a large non-literal tail (65 literals + 2048
	// fallback globs) must size the literal map to 65 entries (single SwissTable,
	// 13 allocs total) rather than over-sizing to total (2113 entries, 4 tables = 19 allocs).
	mediumPrefixMixed := make([]string, 0, 65+2048)
	mediumPrefixMixed = append(mediumPrefixMixed, literalFileIgnoresForTest(65)...)
	for i := range 2048 {
		mediumPrefixMixed = append(mediumPrefixMixed, fmt.Sprintf("packages/pkg%d/**/fixtures/*.{js,ts}", i))
	}
	mediumPrefixCfg := RslintConfig{{
		Files:   []string{"**/*.ts"},
		Ignores: mediumPrefixMixed,
	}}
	if mediumAllocs := testing.AllocsPerRun(50, func() {
		NewFileConfigResolver(mediumPrefixCfg, "/repo", catalog)
	}); mediumAllocs != 13 {
		t.Fatalf("65-literal + 2048-glob resolver allocated %.1f allocs/op, want 13 (single-table literal map)", mediumAllocs)
	}

	// Rules-only entries with no ignores must allocate zero fileIgnoreMatcher slots.
	rulesOnly64 := make(RslintConfig, 64)
	for i := range rulesOnly64 {
		rulesOnly64[i] = ConfigEntry{Rules: Rules{"no-console": "error"}}
	}
	rulesOnlyResolver := NewFileConfigResolver(rulesOnly64, "/repo", catalog)
	for i, entry := range rulesOnlyResolver.targetResolver.entries {
		if entry.fileIgnores != nil {
			t.Fatalf("rules-only entry[%d] unexpectedly allocated fileIgnores", i)
		}
	}

	// One-shot resolvers must never precompile global or entry-local ignore globs.
	basePath := "packages/core"
	scopedCfg := RslintConfig{
		{BasePath: &basePath, Ignores: []string{"dist/**"}},
		{
			BasePath: &basePath,
			Files:    []string{"src/**/*.ts"},
			Ignores:  []string{"src/generated/**"},
			Rules:    Rules{"no-console": "error"},
		},
	}
	oneShot := newOneShotConfigTargetResolver(scopedCfg, "/repo", nil)
	if oneShot.entries[0].ignorePatternGroups[0].compiled != nil {
		t.Fatal("one-shot resolver unexpectedly precompiled global ignore group")
	}
	if oneShot.entries[1].fileIgnores == nil || oneShot.entries[1].fileIgnores.compiled != nil || oneShot.entries[1].fileIgnores.steps != nil {
		t.Fatal("one-shot resolver unexpectedly precompiled entry-local fileIgnores")
	}
	oneShotGlobal := newOneShotGlobalIgnoreTargetResolver(scopedCfg, "/repo")
	if oneShotGlobal.entries[0].ignorePatternGroups[0].compiled != nil {
		t.Fatal("one-shot global-ignore resolver unexpectedly precompiled global ignore group")
	}

	// Reusable resolvers and GlobalIgnoreMatcher DO precompile non-fallback globs.
	reusable := newConfigTargetResolver(scopedCfg, "/repo", nil)
	if len(reusable.entries[0].ignorePatternGroups[0].compiled) != 1 {
		t.Fatal("reusable resolver did not precompile global ignore group")
	}
	if reusable.entries[1].fileIgnores == nil || len(reusable.entries[1].fileIgnores.compiled) != 1 {
		t.Fatal("reusable resolver did not precompile entry-local fileIgnores")
	}

	// GitPolicy compiles a contents-only rule's subtree projection once and
	// shares it with compileGitFileRules in both case modes.
	for _, caseSensitive := range []bool{true, false} {
		cursor := gitignore.NewCursor("/Repo", caseSensitive)
		_, gitPatterns := cursor.AppendSourcePatterns("/Repo", "Build/**\n")
		policy := NewGitPolicy(gitignore.Snapshot{
			UseCaseSensitive: caseSensitive,
			Roots:            []string{"/Repo"},
			Sources:          []gitignore.Source{{Directory: "/Repo", Patterns: gitPatterns}},
		})
		source := policy.sources[policy.pathID("/Repo")]
		if len(source.compiled) != 1 || len(source.fileRules) != 1 {
			t.Fatalf("caseSensitive=%v: unexpected source state compiled=%d fileRules=%d",
				caseSensitive, len(source.compiled), len(source.fileRules))
		}
		if source.compiled[0] != source.fileRules[0].glob {
			t.Fatalf("caseSensitive=%v: projection compiledGlob %+v was not shared with fileRule %+v",
				caseSensitive, source.compiled[0], source.fileRules[0].glob)
		}
		if !policy.ignored("/Repo/Build/out.js") {
			t.Fatalf("caseSensitive=%v: expected /Repo/Build/out.js to be ignored", caseSensitive)
		}
		if got := policy.ignored("/Repo/build/out.js"); got != !caseSensitive {
			t.Fatalf("caseSensitive=%v: /Repo/build/out.js ignored=%v, want %v", caseSensitive, got, !caseSensitive)
		}
	}
}

func FuzzIgnorePatternCompiledGlobParity(f *testing.F) {
	seeds := [][2]string{
		{"", ""},
		{"**", ""},
		{"**", "/"},
		{"**/*", ""},
		{"**/*", "/"},
		{"**/*", "dir/"},
		{"**/*.js", ".js"},
		{"**/*.js", "dir/"},
		{"**/foo", "foo"},
		{"**/foo", "foo/"},
		{"**/foo", "/foo"},
		{"*", ""},
		{"*", "/"},
		{"*.js", ".js"},
		{"dir/**", "dir"},
		{"dir/**", "dir/"},
		{"dir/**/*", "dir"},
		{"dir/**/*", "dir/"},
		{"dir/**/*", "dir/sub/"},
		{"dir/**/*.js", "dir/.js"},
		{"/dir/**", "/dir"},
		{"/dir/**/*", "/dir/a"},
		{"src/\ufffd.ts", "src/\xff.ts"},
		{`a\b`, `a\b`},
		{"SRC/GENERATED/**", "src/generated/file.ts"},
		{"İ/**/*", "i\u0307/file.ts"},
		{"**/dist/**", "prefix_dist/dist/a.js"},
		{"**/dist/**/*", "dist_old/prefix_dist/dist"},
		{"**/dist/**/*", "a/dist/sub/"},
		{"**/a/a/**", "xa/a/a"},
		{"**/a/a/**", "a/ab/a/a"},
		{"**/__/**", "src/________________________________/app.ts"},
	}
	for _, s := range seeds {
		f.Add(s[0], s[1])
	}
	f.Fuzz(func(t *testing.T, a, b string) {
		if len(a) > 128 || len(b) > 128 {
			t.Skip()
		}
		shapes := []string{
			a,
			"**/*" + a,
			"**/" + a,
			"*" + a,
			a + "/**",
			a + "/**/*",
			a + "/**/*" + b,
			"**/" + a + "/**",
			"**/" + a + "/**/*",
			"**/" + a + "/**/*" + b,
			normalizePattern(a),
		}
		candidates := []string{
			b,
			"",
			"/",
			a,
			a + "/",
			"/" + a,
			a + "/" + b,
			a + "//" + b,
			"x" + a + "/" + a + "/" + b,
			a + "_old/x" + a + "/" + a,
			"src/" + strings.Repeat("_", 32) + "/" + b,
		}
		csPatterns := make([]IgnorePattern, len(shapes))
		ciPatterns := make([]IgnorePattern, len(shapes))
		parsedPatterns := make([]IgnorePattern, len(shapes))
		for i, pat := range shapes {
			csPatterns[i] = IgnorePattern{Glob: pat}
			ciPatterns[i] = IgnorePattern{Glob: pat, CaseInsensitive: true}
			parsedPatterns[i] = ParseIgnorePattern(pat)
		}
		csCompiled := compileIgnorePatternGlobs(csPatterns)
		ciCompiled := compileIgnorePatternGlobs(ciPatterns)
		parsedCompiled := compileIgnorePatternGlobs(parsedPatterns)
		reusableMatcher := newReusableFileIgnoreMatcher(shapes)
		directMatcher := newOneShotFileIgnoreMatcher(parsedPatterns)

		for _, cand := range candidates {
			for i, pat := range shapes {
				wantCS := utils.MatchGlob(pat, cand)
				if got := ignorePatternMatchesAt(csPatterns, csCompiled, i, cand); got != wantCS {
					t.Fatalf("compiledCS(%q, %q) = %v, want %v", pat, cand, got, wantCS)
				}
				if got := ignorePatternMatchesAt(csPatterns, nil, i, cand); got != wantCS {
					t.Fatalf("nilCS(%q, %q) = %v, want %v", pat, cand, got, wantCS)
				}

				wantParsed := utils.MatchGlob(parsedPatterns[i].Glob, cand)
				if got := ignorePatternMatchesAt(parsedPatterns, parsedCompiled, i, cand); got != wantParsed {
					t.Fatalf("parsed(%q -> %q, %q) = %v, want %v", pat, parsedPatterns[i].Glob, cand, got, wantParsed)
				}

				wantCI := utils.MatchGlob(strings.ToLower(pat), strings.ToLower(cand))
				if got := ignorePatternMatchesAt(ciPatterns, ciCompiled, i, cand); got != wantCI {
					t.Fatalf("compiledCI(%q, %q) = %v, want %v", pat, cand, got, wantCI)
				}
			}
			p1 := newFileMatchPath(cand, "")
			p2 := newFileMatchPath(cand, "")
			if got, want := reusableMatcher.isIgnored(&p1), directMatcher.isIgnored(&p2); got != want {
				t.Fatalf("reusableFileIgnoreMatcher(%q) = %v, want %v (shapes=%q)", cand, got, want, shapes)
			}
		}
	})
}

func BenchmarkIgnorePatternMatches(b *testing.B) {
	patterns := ParseIgnorePatterns([]string{
		"**/node_modules/**",
		"**/dist/**",
		"coverage/**",
		"packages/legacy/**/*",
		"**/*.generated.ts",
		"**/*.snap",
		"*.log",
		"**/__snapshots__",
		"scripts/internal/build.mjs",
		"packages/*/.turbo/**",
	})
	compiledCS := compileIgnorePatternGlobs(patterns)
	paths := []string{
		"packages/core/src/components/Button/Button.tsx",
		"packages/core/src/components/Button/Button.test.tsx",
		"packages/cli/src/commands/lint.ts",
		"packages/utils/src/path/normalize.ts",
	}

	b.Run("case_sensitive", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; b.Loop(); i++ {
			path := paths[i&3]
			for j := range patterns {
				ignorePatternMatchesAt(patterns, compiledCS, j, path)
			}
		}
	})

	ciPatterns := append([]IgnorePattern(nil), patterns...)
	for i := range ciPatterns {
		ciPatterns[i].CaseInsensitive = true
	}
	compiledCI := compileIgnorePatternGlobs(ciPatterns)
	b.Run("case_insensitive", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; b.Loop(); i++ {
			path := paths[i&3]
			for j := range ciPatterns {
				ignorePatternMatchesAt(ciPatterns, compiledCI, j, path)
			}
		}
	})
}

func BenchmarkDirectoryPruningBlockedAboveFloor(b *testing.B) {
	dirs := []string{
		"packages/workbench/src/contrib/chat/browser/actions",
		"packages/editor/src/browser/widget/diffEditor/components",
		"packages/platform/src/instantiation/common/extensions",
		"packages/base/src/common/observableInternal/reactions",
	}
	b.Run("compiled_shapes", func(b *testing.B) {
		patterns := ParseIgnorePatterns([]string{
			"node_modules/**",
			"dist/**",
			"build/**",
			"coverage/**",
			"out/**",
			".next/**",
			".turbo/**",
			"**/__fixtures__",
			"packages/deprecated/**",
			"**/*.generated.ts",
		})
		compiled := compileIgnorePatternGlobs(patterns)
		b.ReportAllocs()
		for i := 0; b.Loop(); i++ {
			isDirAbsolutelyBlockedAboveFloorCompiled(dirs[i&3], patterns, compiled, 1)
		}
	})
	b.Run("any_depth_subtrees", func(b *testing.B) {
		patterns := ParseIgnorePatterns([]string{
			"**/node_modules/**",
			"**/dist/**",
			"build/**",
			"coverage/**",
			"out/**",
			".next/**",
			".turbo/**",
			"**/__fixtures__/**",
			"packages/deprecated/**",
			"vendor/**",
		})
		compiled := compileIgnorePatternGlobs(patterns)
		b.ReportAllocs()
		for i := 0; b.Loop(); i++ {
			isDirAbsolutelyBlockedAboveFloorCompiled(dirs[i&3], patterns, compiled, 1)
		}
	})
}

func TestResolverStackFootprintAcross128Goroutines(t *testing.T) {
	catalog := baseRuleCatalog()
	cfg := RslintConfig{{
		Files:   []string{"**/*.ts"},
		Ignores: []string{"src/generated/file0.ts"},
	}}
	prevGC := debug.SetGCPercent(-1)
	defer debug.SetGCPercent(prevGC)

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)

	const goroutines = 128
	var ready sync.WaitGroup
	ready.Add(goroutines)
	release := make(chan struct{})
	var done sync.WaitGroup
	done.Add(goroutines)
	resolvers := make([]*FileConfigResolver, goroutines)
	for i := range goroutines {
		go func(slot int) {
			defer done.Done()
			resolvers[slot] = NewFileConfigResolver(cfg, "/repo", catalog)
			ready.Done()
			<-release
		}(i)
	}
	ready.Wait()
	runtime.ReadMemStats(&after)
	close(release)
	done.Wait()
	runtime.KeepAlive(resolvers)

	var stackDelta uint64
	if after.StackInuse > before.StackInuse {
		stackDelta = after.StackInuse - before.StackInuse
	}
	t.Logf("128-goroutine 1-ignore resolver StackInuse delta: %d B (%.2f MiB)", stackDelta, float64(stackDelta)/(1024*1024))
	// Non-race fresh process uses ~0.25 MiB (128 * 2 KiB); under -race Go's
	// minimum goroutine stack is 8 KiB (~1.03 MiB across 128 goroutines), whereas
	// a 16 KiB stack buffer forces 32 KiB stacks (>= 3.75 MiB).
	const maxAllowedStackDelta = 1536 << 10 // 1.50 MiB
	if stackDelta > maxAllowedStackDelta {
		t.Fatalf("excessive goroutine stack growth for 1-ignore resolver: delta=%d B (%.2f MiB), want <= %.2f MiB",
			stackDelta, float64(stackDelta)/(1024*1024), float64(maxAllowedStackDelta)/(1024*1024))
	}
}

func BenchmarkBuildResolver512IndexedLiterals(b *testing.B) {
	cfg := RslintConfig{{
		Files:   []string{"**/*.ts"},
		Ignores: literalFileIgnoresForTest(512),
	}}
	catalog := baseRuleCatalog()
	b.ReportAllocs()
	for b.Loop() {
		NewFileConfigResolver(cfg, "/repo", catalog)
	}
}

func BenchmarkBuildResolver513IndexedLiterals(b *testing.B) {
	cfg := RslintConfig{{
		Files:   []string{"**/*.ts"},
		Ignores: literalFileIgnoresForTest(513),
	}}
	catalog := baseRuleCatalog()
	b.ReportAllocs()
	for b.Loop() {
		NewFileConfigResolver(cfg, "/repo", catalog)
	}
}

func BenchmarkBuildResolver512DotSlashLiterals(b *testing.B) {
	ignores := literalFileIgnoresForTest(512)
	ignores[0] = "./" + ignores[0]
	cfg := RslintConfig{{
		Files:   []string{"**/*.ts"},
		Ignores: ignores,
	}}
	catalog := baseRuleCatalog()
	b.ReportAllocs()
	for b.Loop() {
		NewFileConfigResolver(cfg, "/repo", catalog)
	}
}

func BenchmarkBuildResolver512BackslashLiterals(b *testing.B) {
	ignores := make([]string, 512)
	for i := range ignores {
		ignores[i] = fmt.Sprintf(`packages\web\src\generated\models\file%03d.ts`, i)
	}
	cfg := RslintConfig{{
		Files:   []string{"**/*.ts"},
		Ignores: ignores,
	}}
	catalog := baseRuleCatalog()
	b.ReportAllocs()
	for b.Loop() {
		NewFileConfigResolver(cfg, "/repo", catalog)
	}
}

func BenchmarkBuildResolver511BackslashLiteralsPlusNegation(b *testing.B) {
	ignores := make([]string, 512)
	for i := range 511 {
		ignores[i] = fmt.Sprintf(`packages\web\src\generated\models\file%03d.ts`, i)
	}
	ignores[511] = "!packages/web/src/generated/models/file000.ts"
	cfg := RslintConfig{{
		Files:   []string{"**/*.ts"},
		Ignores: ignores,
	}}
	catalog := baseRuleCatalog()
	b.ReportAllocs()
	for b.Loop() {
		NewFileConfigResolver(cfg, "/repo", catalog)
	}
}

func BenchmarkBuildResolver512MixedIgnores(b *testing.B) {
	ignores := make([]string, 0, 512)
	for i := range 256 {
		ignores = append(ignores, fmt.Sprintf("packages/pkg%d/**/fixtures/*.{js,ts}", i))
	}
	ignores = append(ignores, literalFileIgnoresForTest(8)...)
	for i := 256; i < 504; i++ {
		ignores = append(ignores, fmt.Sprintf("packages/pkg%d/**/fixtures/*.{js,ts}", i))
	}
	cfg := RslintConfig{{
		Files:   []string{"**/*.ts"},
		Ignores: ignores,
	}}
	catalog := baseRuleCatalog()
	b.ReportAllocs()
	for b.Loop() {
		NewFileConfigResolver(cfg, "/repo", catalog)
	}
}

func BenchmarkBuildResolver513MixedIgnores(b *testing.B) {
	ignores := make([]string, 0, 513)
	for i := range 256 {
		ignores = append(ignores, fmt.Sprintf("packages/pkg%d/**/fixtures/*.{js,ts}", i))
	}
	ignores = append(ignores, literalFileIgnoresForTest(8)...)
	for i := 256; i < 505; i++ {
		ignores = append(ignores, fmt.Sprintf("packages/pkg%d/**/fixtures/*.{js,ts}", i))
	}
	cfg := RslintConfig{{
		Files:   []string{"**/*.ts"},
		Ignores: ignores,
	}}
	catalog := baseRuleCatalog()
	b.ReportAllocs()
	for b.Loop() {
		NewFileConfigResolver(cfg, "/repo", catalog)
	}
}

func BenchmarkBuildResolver64RulesOnlyEntries(b *testing.B) {
	cfg := make(RslintConfig, 64)
	for i := range cfg {
		cfg[i] = ConfigEntry{Rules: Rules{"no-console": "error"}}
	}
	catalog := baseRuleCatalog()
	b.ReportAllocs()
	for b.Loop() {
		NewFileConfigResolver(cfg, "/repo", catalog)
	}
}

func dotDotDirGlobs4096ForTest() []string {
	out := make([]string, 4096)
	for i := range out {
		out[i] = fmt.Sprintf("packages/pkg%04d/v1..v2/**/fixtures/*.{js,ts}", i)
	}
	return out
}

func parentBeforeGlob4096ForTest() []string {
	out := make([]string, 4096)
	for i := range out {
		out[i] = fmt.Sprintf("packages/pkg%04d/src/../**/fixtures/*.{js,ts}", i)
	}
	return out
}

func collapsedBracketSuffix4096ForTest() []string {
	out := make([]string, 0, 4096)
	for i := range 17 {
		out = append(out, fmt.Sprintf("packages/pkg%d/**/fixtures/*.{js,ts}", i))
	}
	for i := range 4079 {
		if i%8 == 7 {
			out = append(out, fmt.Sprintf("packages/[id]/../file%04d.ts", i))
		} else {
			out = append(out, fmt.Sprintf("src/generated/file%d.ts", i))
		}
	}
	return out
}

func BenchmarkBuildResolver4096DotDotDirGlobs(b *testing.B) {
	cfg := RslintConfig{{
		Files:   []string{"**/*.ts"},
		Ignores: dotDotDirGlobs4096ForTest(),
	}}
	catalog := baseRuleCatalog()
	b.ReportAllocs()
	for b.Loop() {
		NewFileConfigResolver(cfg, "/repo", catalog)
	}
}

func BenchmarkBuildResolver4096ParentBeforeGlob(b *testing.B) {
	cfg := RslintConfig{{
		Files:   []string{"**/*.ts"},
		Ignores: parentBeforeGlob4096ForTest(),
	}}
	catalog := baseRuleCatalog()
	b.ReportAllocs()
	for b.Loop() {
		NewFileConfigResolver(cfg, "/repo", catalog)
	}
}

func BenchmarkBuildResolver4096CollapsedBracketLiterals(b *testing.B) {
	cfg := RslintConfig{{
		Files:   []string{"**/*.ts"},
		Ignores: collapsedBracketSuffix4096ForTest(),
	}}
	catalog := baseRuleCatalog()
	b.ReportAllocs()
	for b.Loop() {
		NewFileConfigResolver(cfg, "/repo", catalog)
	}
}

func globBeforeParent4096ForTest() []string {
	out := make([]string, 4096)
	for i := range out {
		out[i] = fmt.Sprintf("packages/pkg%04d/**/src/../fixtures/index.ts", i)
	}
	return out
}

func allCollapsedBracketLiterals4096ForTest() []string {
	out := make([]string, 0, 4096)
	for i := range 17 {
		out = append(out, fmt.Sprintf("packages/pkg%d/**/fixtures/*.{js,ts}", i))
	}
	for i := range 4079 {
		out = append(out, fmt.Sprintf("packages/[id]/../file%04d.ts", i))
	}
	return out
}

func BenchmarkBuildResolver4096GlobBeforeParent(b *testing.B) {
	cfg := RslintConfig{{
		Files:   []string{"**/*.ts"},
		Ignores: globBeforeParent4096ForTest(),
	}}
	catalog := baseRuleCatalog()
	b.ReportAllocs()
	for b.Loop() {
		NewFileConfigResolver(cfg, "/repo", catalog)
	}
}

func BenchmarkBuildResolver4096AllCollapsedBracketLiterals(b *testing.B) {
	cfg := RslintConfig{{
		Files:   []string{"**/*.ts"},
		Ignores: allCollapsedBracketLiterals4096ForTest(),
	}}
	catalog := baseRuleCatalog()
	b.ReportAllocs()
	for b.Loop() {
		NewFileConfigResolver(cfg, "/repo", catalog)
	}
}

func replacementInterleavedIgnoresForTest(total int, sep string) []string {
	out := make([]string, total)
	litIndex := 0
	for i := range out {
		if i%9 == 8 {
			out[i] = sep
		} else {
			out[i] = fmt.Sprintf("src/generated/file%d.ts", litIndex)
			litIndex++
		}
	}
	return out
}

func ordered17GlobsAnd4079LiteralsForTest() ([]string, []string) {
	globs := make([]string, 17)
	for i := range globs {
		globs[i] = fmt.Sprintf("packages/pkg%d/**/fixtures/*.{js,ts}", i)
	}
	lits := literalFileIgnoresForTest(4079)
	first := make([]string, 0, 4096)
	first = append(first, globs...)
	first = append(first, lits...)
	last := make([]string, 0, 4096)
	last = append(last, lits...)
	last = append(last, globs...)
	return first, last
}

func BenchmarkBuildResolver1152ReplacementCharEvery9(b *testing.B) {
	cfg := RslintConfig{{
		Files:   []string{"**/*.ts"},
		Ignores: replacementInterleavedIgnoresForTest(1152, "src/file\ufffd.ts"),
	}}
	catalog := baseRuleCatalog()
	b.ReportAllocs()
	for b.Loop() {
		NewFileConfigResolver(cfg, "/repo", catalog)
	}
}

func BenchmarkBuildResolver2304ReplacementCharEvery9(b *testing.B) {
	cfg := RslintConfig{{
		Files:   []string{"**/*.ts"},
		Ignores: replacementInterleavedIgnoresForTest(2304, "src/file\ufffd.ts"),
	}}
	catalog := baseRuleCatalog()
	b.ReportAllocs()
	for b.Loop() {
		NewFileConfigResolver(cfg, "/repo", catalog)
	}
}

func BenchmarkBuildResolver4096GlobsFirst17(b *testing.B) {
	first, _ := ordered17GlobsAnd4079LiteralsForTest()
	cfg := RslintConfig{{
		Files:   []string{"**/*.ts"},
		Ignores: first,
	}}
	catalog := baseRuleCatalog()
	b.ReportAllocs()
	for b.Loop() {
		NewFileConfigResolver(cfg, "/repo", catalog)
	}
}

func BenchmarkBuildResolver4096GlobsLast17(b *testing.B) {
	_, last := ordered17GlobsAnd4079LiteralsForTest()
	cfg := RslintConfig{{
		Files:   []string{"**/*.ts"},
		Ignores: last,
	}}
	catalog := baseRuleCatalog()
	b.ReportAllocs()
	for b.Loop() {
		NewFileConfigResolver(cfg, "/repo", catalog)
	}
}

func BenchmarkGetConfigForFile64FallbackIgnores(b *testing.B) {
	ignores := make([]string, 64)
	for i := range ignores {
		ignores[i] = fmt.Sprintf("packages/pkg%d/**/fixtures/*.{js,ts}", i)
	}
	cfg := RslintConfig{{
		Files:   []string{"**/*.ts"},
		Ignores: ignores,
	}}
	b.ReportAllocs()
	for b.Loop() {
		cfg.GetConfigForFile("/repo/src/app.ts", "/repo")
	}
}
