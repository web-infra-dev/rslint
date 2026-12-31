package config

import (
	"fmt"
	"strings"
	"testing"
	"unsafe"

	"github.com/web-infra-dev/rslint/internal/config/gitignore"
	"github.com/web-infra-dev/rslint/internal/config/internal/globmatch"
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

func TestDirectoryBlockCandidatesMatchSequentialEvaluation(t *testing.T) {
	// Enumerate the lexical prefixes independently, including empty components.
	for _, dir := range []string{"", "a", "a/b/c", "/a/b", "a//b", "a/b/", "../a/b", "C:/src/a", "//server/share/a/b", "a/中文/b"} {
		parts := strings.Split(dir, "/")
		for _, raw := range []string{"a", "a/x", "a/b/x", "**/b", "**/share/**", "**/a/**/*", "a/*", "!a", "**/x", "a//x", "foo/..", "**/中文", "C:/src", "**/[ab]", "**/a/**"} {
			unprepared := ParseIgnorePatterns([]string{"!a/**", "a/**/*", "missing/**", raw})
			prepared := ParseIgnorePatterns([]string{"!a/**", "a/**/*", "missing/**", raw})
			prepareIgnorePatterns(prepared)
			for floor := 0; floor <= len(parts)+1; floor++ {
				want := false
				for depth := floor + 1; depth <= len(parts); depth++ {
					prefix := strings.Join(parts[:depth], "/")
					for _, p := range unprepared {
						if !p.Negated && p.Kind == dirAbsoluteBlock && (MatchGlob(p.Glob, prefix) || MatchGlob(p.Glob, prefix+"/x")) {
							want = true
						}
					}
				}
				for _, patterns := range [][]IgnorePattern{unprepared, prepared} {
					if got := isDirAbsolutelyBlockedAboveFloor(dir, patterns, floor); got != want {
						t.Fatalf("dir=%q rule=%q floor=%d: got %v, want %v", dir, raw, floor, got, want)
					}
				}
			}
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
		"{a,dir}/{b,sub}/*.{js,ts}",
		"{,}{,}x",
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

	if globmatch.Compile("**/dist/**").Kind() != globmatch.KindAnyDepthSubtree {
		t.Fatalf("expected KindAnyDepthSubtree for **/dist/**, got %d", globmatch.Compile("**/dist/**").Kind())
	}
	if globmatch.Compile("**/dist/**/*").Kind() != globmatch.KindAnyDepthDirSuffix {
		t.Fatalf("expected KindAnyDepthDirSuffix for **/dist/**/*, got %d", globmatch.Compile("**/dist/**/*").Kind())
	}
	if globmatch.Compile("**/dist/**/*.ts").Kind() != globmatch.KindAnyDepthDirSuffix {
		t.Fatalf("expected KindAnyDepthDirSuffix for **/dist/**/*.ts, got %d", globmatch.Compile("**/dist/**/*.ts").Kind())
	}

	csSlice := make([]IgnorePattern, len(patterns))
	ciSlice := make([]IgnorePattern, len(patterns))
	for i, pat := range patterns {
		csSlice[i] = IgnorePattern{Glob: pat}
		ciSlice[i] = IgnorePattern{Glob: pat, CaseInsensitive: true}
	}
	prepareIgnorePatterns(csSlice)
	prepareIgnorePatterns(ciSlice)

	for i, pat := range patterns {
		cg := globmatch.Compile(pat)
		parsed := ParseIgnorePattern(pat)
		parsedSlice := []IgnorePattern{parsed}
		prepareIgnorePatterns(parsedSlice)

		for _, cand := range candidates {
			wantCS := MatchGlob(pat, cand)
			if got := cg.Match(cand); got != wantCS {
				t.Fatalf("globmatch.Compile(%q) [kind=%d].Match(%q) = %v, want %v", pat, cg.Kind(), cand, got, wantCS)
			}
			if got := ignorePatternMatches(csSlice[i], cand); got != wantCS {
				t.Fatalf("ignorePatternMatches CS(%q, %q) = %v, want %v", pat, cand, got, wantCS)
			}
			if got := ignorePatternMatches(IgnorePattern{Glob: pat}, cand); got != wantCS {
				t.Fatalf("ignorePatternMatches direct CS(%q, %q) = %v, want %v", pat, cand, got, wantCS)
			}

			wantParsed := MatchGlob(parsed.Glob, cand)
			if got := ignorePatternMatches(parsedSlice[0], cand); got != wantParsed {
				t.Fatalf("parsed compiled(%q -> %q, %q) = %v, want %v", pat, parsed.Glob, cand, got, wantParsed)
			}

			wantCI := MatchGlob(strings.ToLower(pat), strings.ToLower(cand))
			if got := ignorePatternMatches(ciSlice[i], cand); got != wantCI {
				t.Fatalf("ignorePatternMatches CI(%q, %q) = %v, want %v", pat, cand, got, wantCI)
			}
			if got := ignorePatternMatches(IgnorePattern{Glob: pat, CaseInsensitive: true}, cand); got != wantCI {
				t.Fatalf("ignorePatternMatches direct CI(%q, %q) = %v, want %v", pat, cand, got, wantCI)
			}
		}
	}
}

func TestIgnoreOverlappingDirectories(t *testing.T) {
	const segment = "aa/"
	for _, tail := range []string{"/**", "/**/*", "/**/*.ts"} {
		pattern := "**/" + strings.Repeat(segment, 64) + "a" + tail
		glob := globmatch.Compile(pattern)
		for _, end := range []string{"a", "aa", "a/", "a/.ts", "a/x.ts", "aa/x.ts", "a/x.js"} {
			name := strings.Repeat(segment, 128) + end
			if got, want := glob.Match(name), MatchGlob(pattern, name); got != want {
				t.Fatalf("pattern suffix %q path ending %q got %v want %v", tail, end, got, want)
			}
		}
	}
}

func TestIgnoreDirectorySuffixWidth(t *testing.T) {
	for _, size := range []int{0, 14, 255, 256, 1024} {
		suffix := strings.Repeat("s", size)
		for _, prefix := range []string{"packages/lib", "**/lib"} {
			glob := prefix + "/**/*" + suffix
			patterns := ParseIgnorePatterns([]string{glob})
			prepareIgnorePatterns(patterns)
			for _, name := range []string{"packages/lib/x" + suffix, "packages/lib/sub/file" + suffix, "packages/lib/" + suffix, "packages/other/x" + suffix, "packages/lib/"} {
				if got, want := ignorePatternMatches(patterns[0], name), MatchGlob(glob, name); got != want {
					t.Fatalf("%q against %q = %v, want %v", glob, name, got, want)
				}
			}
		}
	}
}

func TestIgnorePreparationStorage(t *testing.T) {
	if unsafe.Sizeof(uintptr(0)) == 8 {
		if unsafe.Sizeof(IgnorePattern{}) > 32 {
			t.Fatalf("sizeof(IgnorePattern) = %d, want at most 32 bytes on 64-bit platforms", unsafe.Sizeof(IgnorePattern{}))
		}
		if unsafe.Sizeof(configTargetEntry{}) > 48 {
			t.Fatalf("sizeof(configTargetEntry) = %d, want at most 48 bytes on 64-bit platforms", unsafe.Sizeof(configTargetEntry{}))
		}
	}

	for _, fast := range []int{0, 1, 4096} {
		patterns := make([]IgnorePattern, 4096)
		for i := range patterns {
			glob := "packages/pkg/**/test-*.ts"
			if i < fast {
				glob = "**/ignored/**"
			}
			patterns[i] = ParseIgnorePattern(glob)
		}
		if n := testing.AllocsPerRun(10, func() { prepareIgnorePatterns(patterns) }); n != 0 {
			t.Fatalf("preparing %d fast paths in %d patterns allocated %.1f times", fast, len(patterns), n)
		}
	}
}

func TestReusableIgnoreStorage(t *testing.T) {
	for _, count := range []int{512, 513, 4096} {
		raw := literalFileIgnoresForTest(count)
		for _, prefix := range []string{"", "./", "src/../"} {
			raw[0] = prefix + "src/generated/file0.ts"
			for _, slash := range []string{"/", "\\"} {
				paths := make([]string, count)
				for i, s := range raw {
					paths[i] = strings.ReplaceAll(s, "/", slash)
				}
				m := newReusableFileIgnoreMatcher(paths)
				if len(m.patterns) != 0 || len(m.literals) != count || !m.literals["src/generated/file0.ts"].ignored {
					t.Fatalf("%d paths with prefix %q separator %q did not produce a single normalized index", count, prefix, slash)
				}
			}
		}
	}

	first, last := ordered17GlobsAnd4079LiteralsForTest()
	threshold := append(literalFileIgnoresForTest(7), "packages/[id]/../file0007.ts")
	for _, tc := range []struct {
		name              string
		raw               []string
		retained, indexed int
	}{
		{"threshold after normalization", append(threshold, first[:17]...), 17, 8},
		{"leading globs", first, 17, 4079},
		{"trailing globs", last, 17, 4079},
		{"collapsed component", collapsedBracketSuffix4096ForTest(), 17, 4079},
		{"all collapsed", allCollapsedBracketLiterals4096ForTest(), 17, 4079},
		{"dots within directory", dotDotDirGlobs4096ForTest(), 4096, 0},
		{"parent before glob", parentBeforeGlob4096ForTest(), 4096, 0},
		{"glob before parent", globBeforeParent4096ForTest(), 4096, 0},
		{"replacement rune", replacementInterleavedIgnoresForTest(1152, "src/\ufffd.ts"), 128, 1024},
		{"invalid UTF-8", replacementInterleavedIgnoresForTest(1152, "src/\xff.ts"), 128, 1024},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := newReusableFileIgnoreMatcher(tc.raw)
			retained, indexed := len(m.patterns), len(m.literals)
			if cap(m.patterns)-retained > retained {
				t.Errorf("retained %d slots for %d globs", cap(m.patterns), retained)
			}
			if retained != tc.retained || indexed != tc.indexed {
				t.Fatalf("retained %d patterns, indexed %d keys, want %d and %d", retained, indexed, tc.retained, tc.indexed)
			}
			sequential := ParseIgnorePatterns(tc.raw)
			for _, name := range []string{"src/generated/file0.ts", "src/generated/file4078.ts", "packages/file0007.ts", "packages/file4078.ts", "packages/pkg0/sub/fixtures/file.ts", "packages/pkg0017/sub/fixtures/index.ts", "packages/pkg4095/fixtures/index.ts", "src/\xfe.ts", "other.ts"} {
				path := newFileMatchPath(name, "")
				if got, want := m.isIgnored(&path), path.isIgnored(sequential); got != want {
					t.Errorf("%q ignored = %v, want %v", name, got, want)
				}
			}
		})
	}
}

func TestIgnorePreparationByResolverMode(t *testing.T) {
	catalog := baseRuleCatalog()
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
	if oneShot.entries[0].ignorePatternGroups[0].patterns[0].matchKind != globmatch.KindUnprepared {
		t.Fatal("one-shot resolver unexpectedly precompiled global ignore group")
	}
	if oneShot.entries[1].fileIgnores == nil || oneShot.entries[1].fileIgnores.patterns[0].matchKind != globmatch.KindUnprepared || oneShot.entries[1].fileIgnores.literals != nil {
		t.Fatal("one-shot resolver unexpectedly precompiled entry-local fileIgnores")
	}
	oneShotGlobal := newOneShotGlobalIgnoreTargetResolver(scopedCfg, "/repo")
	if oneShotGlobal.entries[0].ignorePatternGroups[0].patterns[0].matchKind != globmatch.KindUnprepared {
		t.Fatal("one-shot global-ignore resolver unexpectedly precompiled global ignore group")
	}

	// Reusable resolvers and GlobalIgnoreMatcher DO precompile non-fallback globs.
	reusable := newConfigTargetResolver(scopedCfg, "/repo", nil)
	if reusable.entries[0].ignorePatternGroups[0].patterns[0].matchKind != globmatch.KindSubtree {
		t.Fatal("reusable resolver did not precompile global ignore group")
	}
	if reusable.entries[1].fileIgnores == nil || reusable.entries[1].fileIgnores.patterns[0].matchKind != globmatch.KindSubtree {
		t.Fatal("reusable resolver did not precompile entry-local fileIgnores")
	}

	global := NewGlobalIgnoreMatcher(scopedCfg, "/repo", nil)
	if global.resolver.entries[0].ignorePatternGroups[0].patterns[0].matchKind != globmatch.KindSubtree {
		t.Fatal("global ignore matcher did not precompile dist/**")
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
		if len(source.patterns) != 1 || len(source.fileRules) != 1 {
			t.Fatalf("caseSensitive=%v: unexpected source state patterns=%d fileRules=%d",
				caseSensitive, len(source.patterns), len(source.fileRules))
		}
		if got := source.patterns[0].matchKind; got != globmatch.KindDirAnyDepthSuffix {
			t.Fatalf("caseSensitive=%v: Git projection %q got kind %d, want a compiled directory suffix", caseSensitive, source.patterns[0].Glob, got)
		}
		if source.patterns[0].matcher() != source.fileRules[0].glob {
			t.Fatalf("caseSensitive=%v: projection glob %+v was not shared with fileRule %+v",
				caseSensitive, source.patterns[0].matcher(), source.fileRules[0].glob)
		}
		if !policy.ignored("/Repo/Build/out.js") {
			t.Fatalf("caseSensitive=%v: expected /Repo/Build/out.js to be ignored", caseSensitive)
		}
		if got := policy.ignored("/Repo/build/out.js"); got != !caseSensitive {
			t.Fatalf("caseSensitive=%v: /Repo/build/out.js ignored=%v, want %v", caseSensitive, got, !caseSensitive)
		}
	}
}

// Doublestar recursively expands the product of brace alternatives. Fuzz
// one group per pattern and cover combinations with fixed parity cases.
func limitFuzzIgnoreAlternatives(t *testing.T, patterns []string) {
	t.Helper()
	for _, pattern := range patterns {
		if strings.Count(pattern, "{") > 1 {
			t.Skip()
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
		limitFuzzIgnoreAlternatives(t, shapes)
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
		prepareIgnorePatterns(csPatterns)
		prepareIgnorePatterns(ciPatterns)
		prepareIgnorePatterns(parsedPatterns)
		reusableMatcher := newReusableFileIgnoreMatcher(shapes)
		directMatcher := newOneShotFileIgnoreMatcher(ParseIgnorePatterns(shapes))

		for _, cand := range candidates {
			for i, pat := range shapes {
				wantCS := MatchGlob(pat, cand)
				if got := ignorePatternMatches(csPatterns[i], cand); got != wantCS {
					t.Fatalf("compiledCS(%q, %q) = %v, want %v", pat, cand, got, wantCS)
				}
				if got := ignorePatternMatches(IgnorePattern{Glob: pat}, cand); got != wantCS {
					t.Fatalf("directCS(%q, %q) = %v, want %v", pat, cand, got, wantCS)
				}

				wantParsed := MatchGlob(parsedPatterns[i].Glob, cand)
				if got := ignorePatternMatches(parsedPatterns[i], cand); got != wantParsed {
					t.Fatalf("parsed(%q -> %q, %q) = %v, want %v", pat, parsedPatterns[i].Glob, cand, got, wantParsed)
				}

				wantCI := MatchGlob(strings.ToLower(pat), strings.ToLower(cand))
				if got := ignorePatternMatches(ciPatterns[i], cand); got != wantCI {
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
	prepareIgnorePatterns(patterns)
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
				ignorePatternMatches(patterns[j], path)
			}
		}
	})

	ciPatterns := append([]IgnorePattern(nil), patterns...)
	for i := range ciPatterns {
		ciPatterns[i].CaseInsensitive = true
	}
	prepareIgnorePatterns(ciPatterns)
	b.Run("case_insensitive", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; b.Loop(); i++ {
			path := paths[i&3]
			for j := range ciPatterns {
				ignorePatternMatches(ciPatterns[j], path)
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
		prepareIgnorePatterns(patterns)
		b.ReportAllocs()
		for i := 0; b.Loop(); i++ {
			isDirAbsolutelyBlockedAboveFloor(dirs[i&3], patterns, 1)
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
		prepareIgnorePatterns(patterns)
		b.ReportAllocs()
		for i := 0; b.Loop(); i++ {
			isDirAbsolutelyBlockedAboveFloor(dirs[i&3], patterns, 1)
		}
	})
}

func benchmarkBuildResolverIgnores(b *testing.B, ignores []string) {
	cfg := RslintConfig{{Files: []string{"**/*.ts"}, Ignores: ignores}}
	catalog := baseRuleCatalog()
	b.ReportAllocs()
	for b.Loop() {
		NewFileConfigResolver(cfg, "/repo", catalog)
	}
}

func BenchmarkBuildResolver512IndexedLiterals(b *testing.B) {
	benchmarkBuildResolverIgnores(b, literalFileIgnoresForTest(512))
}

func BenchmarkBuildResolver513IndexedLiterals(b *testing.B) {
	benchmarkBuildResolverIgnores(b, literalFileIgnoresForTest(513))
}

func BenchmarkBuildResolver512DotSlashLiterals(b *testing.B) {
	ignores := literalFileIgnoresForTest(512)
	for i := range ignores {
		ignores[i] = "./" + ignores[i]
	}
	benchmarkBuildResolverIgnores(b, ignores)
}

func BenchmarkBuildResolver512BackslashLiterals(b *testing.B) {
	ignores := make([]string, 512)
	for i := range ignores {
		ignores[i] = fmt.Sprintf(`packages\web\src\generated\models\file%03d.ts`, i)
	}
	benchmarkBuildResolverIgnores(b, ignores)
}

func BenchmarkBuildResolver511BackslashLiteralsPlusNegation(b *testing.B) {
	ignores := make([]string, 512)
	for i := range 511 {
		ignores[i] = fmt.Sprintf(`packages\web\src\generated\models\file%03d.ts`, i)
	}
	ignores[511] = "!packages/web/src/generated/models/file000.ts"
	benchmarkBuildResolverIgnores(b, ignores)
}

func BenchmarkBuildResolver512MixedIgnores(b *testing.B) {
	benchmarkBuildMixedIgnores(b, 512)
}

func BenchmarkBuildResolver513MixedIgnores(b *testing.B) {
	benchmarkBuildMixedIgnores(b, 513)
}

func benchmarkBuildMixedIgnores(b *testing.B, size int) {
	ignores := make([]string, 0, size)
	for i := range size - 8 {
		if i == 256 {
			ignores = append(ignores, literalFileIgnoresForTest(8)...)
		}
		ignores = append(ignores, fmt.Sprintf("packages/pkg%d/**/fixtures/*.{js,ts}", i))
	}
	benchmarkBuildResolverIgnores(b, ignores)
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
	benchmarkBuildResolverIgnores(b, dotDotDirGlobs4096ForTest())
}

func BenchmarkBuildResolver4096ParentBeforeGlob(b *testing.B) {
	benchmarkBuildResolverIgnores(b, parentBeforeGlob4096ForTest())
}

func BenchmarkBuildResolver4096CollapsedBracketLiterals(b *testing.B) {
	benchmarkBuildResolverIgnores(b, collapsedBracketSuffix4096ForTest())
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
	benchmarkBuildResolverIgnores(b, globBeforeParent4096ForTest())
}

func BenchmarkBuildResolver4096AllCollapsedBracketLiterals(b *testing.B) {
	benchmarkBuildResolverIgnores(b, allCollapsedBracketLiterals4096ForTest())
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
	benchmarkBuildResolverIgnores(b, replacementInterleavedIgnoresForTest(1152, "src/file\ufffd.ts"))
}

func BenchmarkBuildResolver2304ReplacementCharEvery9(b *testing.B) {
	benchmarkBuildResolverIgnores(b, replacementInterleavedIgnoresForTest(2304, "src/file\ufffd.ts"))
}

func BenchmarkBuildResolver4096GlobsFirst17(b *testing.B) {
	first, _ := ordered17GlobsAnd4079LiteralsForTest()
	benchmarkBuildResolverIgnores(b, first)
}

func BenchmarkBuildResolver4096GlobsLast17(b *testing.B) {
	_, last := ordered17GlobsAnd4079LiteralsForTest()
	benchmarkBuildResolverIgnores(b, last)
}

func BenchmarkGetConfigForFile64FallbackIgnores(b *testing.B) {
	benchmarkGetConfigForFile64FallbackIgnores(b, "")
}

func benchmarkGetConfigForFile64FallbackIgnores(b *testing.B, base string) {
	ignores := make([]string, 64)
	for i := range ignores {
		ignores[i] = fmt.Sprintf("packages/pkg%d/**/fixtures/*.{js,ts}", i)
	}
	cfg := RslintConfig{{
		Files:   []string{"**/*.ts"},
		Ignores: ignores,
	}}
	file := "/repo/src/app.ts"
	if base != "" {
		cfg[0].BasePath = &base
		file = "/repo/" + base + "/src/app.ts"
	}
	b.ReportAllocs()
	for b.Loop() {
		cfg.GetConfigForFile(file, "/repo")
	}
}

func BenchmarkGetConfigForFile64ScopedFallbackIgnores(b *testing.B) {
	benchmarkGetConfigForFile64FallbackIgnores(b, "packages/core")
}

// Vary the number of apparent literals without changing the normalized list.
func BenchmarkBuildResolverNormalizedLiterals(b *testing.B) {
	for _, plain := range []int{7, 8, 2040, 4078} {
		b.Run(fmt.Sprintf("plain_%d", plain), func(b *testing.B) {
			raw := allCollapsedBracketLiterals4096ForTest()
			for i := range plain {
				raw[17+i] = fmt.Sprintf("packages/file%04d.ts", i)
			}
			benchmarkBuildResolverIgnores(b, raw)
		})
	}
}

func BenchmarkIgnoreOverlappingDirectories(b *testing.B) {
	for _, n := range []int{64, 256, 1024} {
		b.Run(fmt.Sprintf("depth_%d", n), func(b *testing.B) {
			glob := globmatch.Compile("**/" + strings.Repeat("aa/", n) + "a/**")
			path := strings.Repeat("aa/", 2*n) + "file.ts"
			b.ReportAllocs()
			for b.Loop() {
				glob.Match(path)
			}
		})
	}
}

func BenchmarkBuildResolverSparseGlobs(b *testing.B) {
	for _, tc := range []struct{ name, pattern string }{
		{"oneSpecialized", "**/ignored/**"},
		{"dotsInName", "v1..v2/**"},
		{"parentBeforeGlob", "src/../**/*.ts"},
		{"collapsed", "[id]/../file.ts"},
	} {
		b.Run(tc.name, func(b *testing.B) {
			raw := literalFileIgnoresForTest(4096)
			raw[2048] = tc.pattern
			benchmarkBuildResolverIgnores(b, raw)
		})
	}
}

func BenchmarkBuildResolverMixedParentGlobs(b *testing.B) {
	raw := parentBeforeGlob4096ForTest()
	raw[0] = "**/fixtures/*.{js,ts}"
	benchmarkBuildResolverIgnores(b, raw)
}

func BenchmarkDirBlockIndexVsLinear(b *testing.B) {
	raw := []string{
		"**/node_modules/**",
		"**/dist/**",
		"**/build/**",
		"**/coverage/**",
		"**/{.next,.turbo,.cache,out}/**",
		"**/__fixtures__",
		"**/__snapshots__",
		"packages/legacy-a/generated/**",
		"packages/legacy-b/generated/**",
		"packages/legacy-c/vendor/**",
		"apps/*/dist/**",
		"tools/*/tmp/**",
		"**/*.generated.ts",
		"**/*.{min,bundle}.js",
	}
	for i := range 32 {
		raw = append(raw, fmt.Sprintf("services/svc-%02d/dist/**", i))
	}
	dirs := []string{
		"packages/workbench/src/contrib/chat/browser/actions",
		"packages/editor/src/browser/widget/diffEditor/components",
		"packages/platform/src/instantiation/common/extensions",
		"packages/base/src/common/observableInternal/reactions",
	}

	for _, caseInsensitive := range []bool{false, true} {
		parsed := ParseIgnorePatterns(raw)
		if caseInsensitive {
			for i := range parsed {
				parsed[i].CaseInsensitive = true
			}
		}
		prepareIgnorePatterns(parsed)
		idx := buildDirBlockIndex(parsed)
		name := "case_sensitive"
		if caseInsensitive {
			name = "case_insensitive"
		}

		b.Run("linear/"+name, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; b.Loop(); i++ {
				_ = isDirAbsolutelyBlockedAboveFloor(dirs[i&3], parsed, 0)
			}
		})
		b.Run("indexed_full/"+name, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; b.Loop(); i++ {
				_ = idx.matches(dirs[i&3], 0, false)
			}
		})
		b.Run("indexed_only_self/"+name, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; b.Loop(); i++ {
				_ = idx.matches(dirs[i&3], 0, true)
			}
		})
	}
}

func BenchmarkResolverWalkAndMatchDirectoryBlocks(b *testing.B) {
	ignores := []string{
		"**/node_modules/**",
		"**/dist/**",
		"**/build/**",
		"**/{coverage,out,.next,.turbo}/**",
		"packages/legacy/generated/**",
		"apps/*/dist/**",
		"**/*.generated.ts",
	}
	for i := range 24 {
		ignores = append(ignores, fmt.Sprintf("services/svc-%02d/dist/**", i))
	}
	cfg := RslintConfig{
		{Ignores: ignores},
		{Files: []string{"**/*.{ts,tsx}"}, Rules: Rules{"no-console": "error"}},
	}

	// Build a 6-level directory tree with 4 files per leaf directory.
	var dirs []string
	var files []PathIdentity
	for p := range 8 {
		d1 := fmt.Sprintf("/repo/packages/pkg-%02d", p)
		d2 := d1 + "/src"
		d3 := d2 + "/features"
		d4 := d3 + "/editor"
		d5 := d4 + "/components"
		dirs = append(dirs, d1, d2, d3, d4, d5)
		for f := range 4 {
			fp := fmt.Sprintf("%s/file-%02d.ts", d5, f)
			files = append(files, PathIdentity{Path: fp, CanonicalPath: fp, CanonicalParentPath: d5})
		}
	}

	b.ReportAllocs()
	for b.Loop() {
		resolver := newConfigTargetResolver(cfg, "/repo", nil)
		for _, d := range dirs {
			_ = resolver.canPruneDirectory(d, d)
		}
		for _, f := range files {
			_ = resolver.resolveTarget(f)
		}
	}
}
