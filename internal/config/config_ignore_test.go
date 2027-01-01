package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
)

func TestIsFileIgnored_Negation(t *testing.T) {
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("Unable to get working directory: %v", err)
	}

	tests := []struct {
		name         string
		filePath     string
		patterns     []string
		shouldIgnore bool
	}{
		{
			name:         "basic negation re-includes file",
			filePath:     "build/test.js",
			patterns:     []string{"build/**/*", "!build/test.js"},
			shouldIgnore: false,
		},
		{
			name:         "negation does not re-include non-matching files",
			filePath:     "build/other.js",
			patterns:     []string{"build/**/*", "!build/test.js"},
			shouldIgnore: true,
		},
		{
			name:         "negation with directory glob",
			filePath:     "vendor/keep/src/b.ts",
			patterns:     []string{"vendor/**/*", "!vendor/keep/**/*"},
			shouldIgnore: false,
		},
		{
			name:         "negation does not affect other directories",
			filePath:     "vendor/lib/src/a.ts",
			patterns:     []string{"vendor/**/*", "!vendor/keep/**/*"},
			shouldIgnore: true,
		},
		{
			name:         "only negation pattern does not ignore",
			filePath:     "src/index.ts",
			patterns:     []string{"!src/**"},
			shouldIgnore: false,
		},
		{
			name:         "later ignore overrides earlier negation",
			filePath:     "dist/a.js",
			patterns:     []string{"dist/**", "!dist/**", "dist/**"},
			shouldIgnore: true,
		},
		{
			name:         "negation at end re-includes",
			filePath:     "dist/a.js",
			patterns:     []string{"dist/**", "!dist/**"},
			shouldIgnore: false,
		},
		{
			name:         "exact file negation in nested directory",
			filePath:     "vendor/keep/config.ts",
			patterns:     []string{"vendor/**/*", "!vendor/keep/config.ts"},
			shouldIgnore: false,
		},
		{
			name:         "negation with **/ prefix pattern",
			filePath:     "packages/app/dist/index.js",
			patterns:     []string{"**/dist/**/*", "!**/dist/index.js"},
			shouldIgnore: false,
		},
		{
			name:         "negation with **/ prefix does not affect other files",
			filePath:     "packages/app/dist/other.js",
			patterns:     []string{"**/dist/**/*", "!**/dist/index.js"},
			shouldIgnore: true,
		},
		{
			name:         "multiple negation patterns first file",
			filePath:     "build/keep-a.js",
			patterns:     []string{"build/**/*", "!build/keep-a.js", "!build/keep-b.js"},
			shouldIgnore: false,
		},
		{
			name:         "multiple negation patterns second file",
			filePath:     "build/keep-b.js",
			patterns:     []string{"build/**/*", "!build/keep-a.js", "!build/keep-b.js"},
			shouldIgnore: false,
		},
		{
			name:         "multiple negation patterns non-matching file still ignored",
			filePath:     "build/other.js",
			patterns:     []string{"build/**/*", "!build/keep-a.js", "!build/keep-b.js"},
			shouldIgnore: true,
		},
		{
			name:         "non-matching negation pattern is harmless",
			filePath:     "dist/a.js",
			patterns:     []string{"dist/**/*", "!nonexistent/**"},
			shouldIgnore: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := isFileIgnored(tt.filePath, ParseIgnorePatterns(tt.patterns), cwd)
			if result != tt.shouldIgnore {
				t.Errorf("isFileIgnored(%q, %v) = %v, expected %v",
					tt.filePath, tt.patterns, result, tt.shouldIgnore)
			}
		})
	}
}

func TestGetConfigForFile_NegationInGlobalIgnore(t *testing.T) {
	config := RslintConfig{
		{
			Ignores: []string{"build/**/*", "!build/test.js"},
		},
		{
			Files: []string{"**/*.js"},
			Rules: Rules{"no-debugger": "error"},
		},
	}

	merged := config.GetConfigForFile("build/test.js", "")
	if merged == nil {
		t.Fatal("Expected build/test.js to NOT be ignored (re-included by !)")
		return
	}
	if _, ok := merged.Rules["no-debugger"]; !ok {
		t.Error("Expected no-debugger rule for re-included file")
	}

	merged2 := config.GetConfigForFile("build/other.js", "")
	if merged2 != nil {
		t.Error("Expected build/other.js to be ignored")
	}

	merged3 := config.GetConfigForFile("src/index.js", "")
	if merged3 == nil {
		t.Fatal("Expected src/index.js to be linted")
		return
	}
}

func TestGetConfigForFile_NegationInEntryIgnore(t *testing.T) {
	config := RslintConfig{
		{
			Files:   []string{"**/*.ts"},
			Ignores: []string{"vendor/**/*", "!vendor/keep/**/*"},
			Rules:   Rules{"no-debugger": "error"},
		},
	}

	merged := config.GetConfigForFile("vendor/keep/src/b.ts", "")
	if merged == nil {
		t.Fatal("Expected vendor/keep/src/b.ts to NOT be ignored (re-included by !)")
		return
	}
	if _, ok := merged.Rules["no-debugger"]; !ok {
		t.Error("Expected no-debugger rule for re-included file")
	}

	merged2 := config.GetConfigForFile("vendor/lib/src/a.ts", "")
	if merged2 != nil {
		t.Error("Expected vendor/lib/src/a.ts to be ignored by entry-level ignores")
	}
}

func TestIsFileIgnored_NegationBeforePositive(t *testing.T) {
	cwd, _ := os.Getwd()

	// Negation before positive pattern: ! has nothing to negate yet,
	// then positive pattern ignores. Result: ignored.
	result := isFileIgnored("build/test.js", ParseIgnorePatterns([]string{"!build/test.js", "build/**"}), cwd)
	if !result {
		t.Error("Expected ignored: negation before positive has no effect, positive wins")
	}
}

func TestIsFileIgnored_FileExtensionNegation(t *testing.T) {
	cwd, _ := os.Getwd()

	tests := []struct {
		name         string
		filePath     string
		patterns     []string
		shouldIgnore bool
	}{
		{
			name:         "ignore all test files except integration tests",
			filePath:     "src/utils.integration.test.ts",
			patterns:     []string{"**/*.test.ts", "!**/*.integration.test.ts"},
			shouldIgnore: false,
		},
		{
			name:         "non-integration test file stays ignored",
			filePath:     "src/utils.unit.test.ts",
			patterns:     []string{"**/*.test.ts", "!**/*.integration.test.ts"},
			shouldIgnore: true,
		},
		{
			name:         "non-test file not affected",
			filePath:     "src/utils.ts",
			patterns:     []string{"**/*.test.ts", "!**/*.integration.test.ts"},
			shouldIgnore: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := isFileIgnored(tt.filePath, ParseIgnorePatterns(tt.patterns), cwd)
			if result != tt.shouldIgnore {
				t.Errorf("isFileIgnored(%q, %v) = %v, expected %v",
					tt.filePath, tt.patterns, result, tt.shouldIgnore)
			}
		})
	}
}

func TestIsFileIgnored_MultiLevelNegateAndReIgnore(t *testing.T) {
	cwd, _ := os.Getwd()

	// Complex: ignore everything → re-include src → re-ignore src/test → re-include keep.ts
	patterns := []string{"**/*", "!src/**/*", "src/test/**/*", "!src/test/keep.ts"}

	tests := []struct {
		name         string
		filePath     string
		shouldIgnore bool
	}{
		{"root file ignored", "README.md", true},
		{"src file re-included", "src/index.ts", false},
		{"src/test file re-ignored", "src/test/utils.ts", true},
		{"src/test/keep.ts re-included", "src/test/keep.ts", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := isFileIgnored(tt.filePath, ParseIgnorePatterns(patterns), cwd)
			if result != tt.shouldIgnore {
				t.Errorf("isFileIgnored(%q) = %v, expected %v", tt.filePath, result, tt.shouldIgnore)
			}
		})
	}
}

func TestIsFileIgnored_EmptyCwdNegation(t *testing.T) {
	tests := []struct {
		name         string
		filePath     string
		patterns     []string
		shouldIgnore bool
	}{
		{
			name:         "basic negation re-includes",
			filePath:     "build/test.js",
			patterns:     []string{"build/**/*", "!build/test.js"},
			shouldIgnore: false,
		},
		{
			name:         "non-negated file stays ignored",
			filePath:     "build/other.js",
			patterns:     []string{"build/**/*", "!build/test.js"},
			shouldIgnore: true,
		},
		{
			name:         "only negation does not ignore",
			filePath:     "src/a.ts",
			patterns:     []string{"!src/**"},
			shouldIgnore: false,
		},
		{
			name:         "empty negation pattern is harmless",
			filePath:     "src/a.ts",
			patterns:     []string{"src/**", "!"},
			shouldIgnore: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := isFileIgnored(tt.filePath, ParseIgnorePatterns(tt.patterns), "")
			if result != tt.shouldIgnore {
				t.Errorf("isFileIgnored(%q, %v, \"\") = %v, expected %v",
					tt.filePath, tt.patterns, result, tt.shouldIgnore)
			}
		})
	}
}

func TestGetConfigForFile_NegationWithEmptyCwd(t *testing.T) {
	config := RslintConfig{
		{
			Ignores: []string{"vendor/**/*", "!vendor/keep/**/*"},
		},
		{
			Files: []string{"**/*.ts"},
			Rules: Rules{"no-debugger": "error"},
		},
	}

	merged := config.GetConfigForFile("vendor/keep/src/b.ts", "")
	if merged == nil {
		t.Fatal("Expected vendor/keep/src/b.ts to be re-included with empty cwd")
		return
	}

	merged2 := config.GetConfigForFile("vendor/lib/src/a.ts", "")
	if merged2 != nil {
		t.Error("Expected vendor/lib/src/a.ts to be ignored with empty cwd")
	}
}

func TestGetConfigForFile_NegationGlobalAndEntryInteraction(t *testing.T) {
	config := RslintConfig{
		// Global ignore re-includes build/test.js
		{
			Ignores: []string{"build/**/*", "!build/test.js"},
		},
		// Entry-level ignore then excludes build/test.js again
		{
			Files:   []string{"**/*.js"},
			Ignores: []string{"build/**"},
			Rules:   Rules{"no-debugger": "error"},
		},
	}

	// build/test.js: global re-includes it, but entry-level ignores it again
	merged := config.GetConfigForFile("build/test.js", "")
	if merged != nil {
		t.Error("Expected build/test.js to be excluded by entry-level ignores even though global re-included it")
	}

	// src/index.js: not in any ignore → linted
	merged2 := config.GetConfigForFile("src/index.js", "")
	if merged2 == nil {
		t.Fatal("Expected src/index.js to be linted")
		return
	}
}

func TestGetConfigForFile_NegationAcrossGlobalIgnoreEntries(t *testing.T) {
	// build/** is directory-level → blocks entirely, ! cannot undo.
	// To allow negation, use build/**/* (file-level) instead.
	config := RslintConfig{
		{Ignores: []string{"build/**"}},
		{Ignores: []string{"!build/test.js"}},
		{Files: []string{"**/*.js"}, Rules: Rules{"no-debugger": "error"}},
	}

	// build/test.js: build/** blocks directory → ! has no effect → ignored
	merged := config.GetConfigForFile("build/test.js", "")
	if merged != nil {
		t.Error("Expected build/test.js to be ignored (dir/** blocks, ! cannot undo)")
	}

	// build/other.js: also ignored
	merged2 := config.GetConfigForFile("build/other.js", "")
	if merged2 != nil {
		t.Error("Expected build/other.js to remain ignored")
	}

	// With file-level pattern build/**/* → negation DOES work
	config2 := RslintConfig{
		{Ignores: []string{"build/**/*"}},
		{Ignores: []string{"!build/test.js"}},
		{Files: []string{"**/*.js"}, Rules: Rules{"no-debugger": "error"}},
	}
	merged3 := config2.GetConfigForFile("build/test.js", "")
	if merged3 == nil {
		t.Fatal("Expected build/test.js to be re-included with build/**/* (file-level)")
		return
	}

	// Same-entry with dir/** + ! → dir blocks, ! has no effect
	config3 := RslintConfig{
		{Ignores: []string{"build/**", "!build/test.js"}},
		{Files: []string{"**/*.js"}, Rules: Rules{"no-debugger": "error"}},
	}
	merged4 := config3.GetConfigForFile("build/test.js", "")
	if merged4 != nil {
		t.Error("Expected build/test.js to be ignored (dir/** blocks even in same entry)")
	}
}

func TestGetConfigForFile_NegationSequentialOverride(t *testing.T) {
	// dist/** is directory-level → blocks entirely, ! cannot undo
	config := RslintConfig{
		{
			Ignores: []string{"dist/**", "!dist/**", "dist/generated/**"},
		},
		{
			Files: []string{"**/*.js"},
			Rules: Rules{"no-debugger": "error"},
		},
	}

	// dist/** blocks directory → dist/index.js ignored (! cannot undo dir/**)
	merged := config.GetConfigForFile("dist/index.js", "")
	if merged != nil {
		t.Error("Expected dist/index.js to be ignored (dir/** blocks, ! cannot undo)")
	}

	// With file-level pattern: sequential override works
	config2 := RslintConfig{
		{
			Ignores: []string{"dist/**/*", "!dist/**/*", "dist/generated/**/*"},
		},
		{
			Files: []string{"**/*.js"},
			Rules: Rules{"no-debugger": "error"},
		},
	}

	// dist/**/* → ignored, !dist/**/* → re-included, dist/generated/**/* → re-ignored
	merged2 := config2.GetConfigForFile("dist/index.js", "")
	if merged2 == nil {
		t.Fatal("Expected dist/index.js to be linted (file-level sequential override)")
		return
	}

	merged3 := config2.GetConfigForFile("dist/generated/a.js", "")
	if merged3 != nil {
		t.Error("Expected dist/generated/a.js to be ignored")
	}
}

// IsFileIgnored reports only on global ignores, distinct from GetConfigForFile
// which ALSO returns nil when no entry matched the file. This distinction
// matters for --type-check: ignored files must be silenced, but files outside
// rslint's `files` scope should still receive type diagnostics.
func TestIsFileIgnored_OnlyReflectsIgnores(t *testing.T) {
	config := RslintConfig{
		{Ignores: []string{"**/fixtures/**", "**/*.gen.ts"}},
		{Files: []string{"**/*.ts"}, Rules: Rules{"r": "error"}},
	}

	tests := []struct {
		name    string
		path    string
		ignored bool
	}{
		{"directory pattern hits", "packages/x/fixtures/a.ts", true},
		{"file pattern hits", "src/schema.gen.ts", true},
		{"in-scope file not ignored", "src/index.ts", false},
		// Critical: a file that no entry matches (e.g. .js when only **/*.ts
		// has rules) is NOT ignored — it's just out of rslint's scope.
		// GetConfigForFile returns nil for both cases, but IsFileIgnored
		// distinguishes them so --type-check can still report on out-of-scope files.
		{"out-of-scope file not ignored", "src/index.js", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := config.IsFileIgnored(tt.path, ""); got != tt.ignored {
				t.Errorf("IsFileIgnored(%q) = %v, want %v", tt.path, got, tt.ignored)
			}
		})
	}
}

// Empty patterns short-circuit — no config with ignores should never flag a file.
func TestIsFileIgnored_NoPatterns(t *testing.T) {
	config := RslintConfig{
		{Files: []string{"**/*.ts"}, Rules: Rules{"r": "error"}},
	}
	if config.IsFileIgnored("any/file.ts", "") {
		t.Error("IsFileIgnored should return false when config has no ignore patterns")
	}
}

// Directory-level blocking cannot be undone by `!` negation, matching
// ESLint v10's isDirectoryIgnored. IsFileIgnored must reflect this so
// --type-check honors the same blocking rule.
func TestIsFileIgnored_DirectoryBlockingBeatsNegation(t *testing.T) {
	config := RslintConfig{
		{Ignores: []string{"blocked/**", "!blocked/keep.ts"}},
	}
	if !config.IsFileIgnored("blocked/keep.ts", "") {
		t.Error("directory-level block should ignore blocked/keep.ts even with negation")
	}
}

func TestGlobalIgnores_OnlyGlobalEntries(t *testing.T) {
	config := RslintConfig{
		{Ignores: []string{"**/tests/**"}},
		{Files: []string{"**/*.ts"}, Rules: Rules{"r": "error"}},
		{Ignores: []string{"scripts/**"}},
		{Files: []string{}, Ignores: []string{"not-global-empty/**"}},
		{Ignores: []string{"vendor/**"}, Rules: Rules{"r": "error"}},
		{Files: []string{"**/*.js"}, Ignores: []string{"not-global/**"}},
	}

	for _, ignoredPath := range []string{"/repo/pkg/tests/a.ts", "/repo/scripts/build.ts"} {
		if !config.IsFileIgnored(ignoredPath, "/repo") {
			t.Fatalf("expected global ignore to exclude %q", ignoredPath)
		}
	}
	for _, keptPath := range []string{
		"/repo/not-global-empty/a.ts",
		"/repo/vendor/a.ts",
		"/repo/not-global/a.js",
	} {
		if config.IsFileIgnored(keptPath, "/repo") {
			t.Fatalf("expected entry-local ignore not to globally exclude %q", keptPath)
		}
	}
}

func TestGlobalIgnores_MultipleEntries(t *testing.T) {
	config := RslintConfig{
		{Ignores: []string{"**/tests/**", "packages/example/compiled/**"}},
		{Ignores: []string{"crates/**"}},
	}

	for _, ignoredPath := range []string{
		"/repo/src/tests/a.ts",
		"/repo/packages/example/compiled/a.ts",
		"/repo/crates/lib.ts",
	} {
		if !config.IsFileIgnored(ignoredPath, "/repo") {
			t.Fatalf("expected global ignores to exclude %q", ignoredPath)
		}
	}
	if config.IsFileIgnored("/repo/src/index.ts", "/repo") {
		t.Fatal("expected /repo/src/index.ts not to be globally ignored")
	}
}

func TestGlobalIgnoreMatcher_BlocksDirectoryNeverBlocksConfigArrayAncestor(t *testing.T) {
	basePath := "../.."
	cfg := ConfigWithResolvedBasePaths(RslintConfig{
		{BasePath: &basePath, Ignores: []string{"workspace", "workspace/repo/blocked/**", "!workspace/repo/keep.js"}},
		{Files: []string{"**/*.js"}, Rules: Rules{"no-debugger": "error"}},
	}, "/workspace/repo")

	for _, fileFirst := range []bool{false, true} {
		name := "dir-first"
		if fileFirst {
			name = "file-first"
		}
		t.Run(name, func(t *testing.T) {
			matcher := NewGlobalIgnoreMatcher(cfg, "/workspace/repo", nil)
			if fileFirst {
				if !matcher.IgnoresFile(PathIdentity{Path: "/workspace/other.js"}) {
					t.Fatal("expected /workspace/other.js outside configArrayBase to be globally ignored")
				}
			}

			// /workspace is an ancestor of configArrayBase (/workspace/repo):
			// BlocksDirectory must be false (preserving BlocksDirectory => CanPruneDirectory)
			// and must not short-circuit MayReopenGitDescendants.
			if matcher.BlocksDirectory("/workspace", "") {
				t.Fatal("BlocksDirectory(/workspace) = true, want false for ancestor of configArrayBase")
			}
			if matcher.CanPruneDirectory("/workspace", "") {
				t.Fatal("CanPruneDirectory(/workspace) = true, want false for ancestor of configArrayBase")
			}
			if !matcher.MayReopenGitDescendants("/workspace", "") {
				t.Fatal("MayReopenGitDescendants(/workspace) = false, want true when descendant negation exists")
			}

			// Descendant blocked directory inside configArrayBase satisfies both
			// BlocksDirectory and CanPruneDirectory.
			if !matcher.BlocksDirectory("/workspace/repo/blocked", "") {
				t.Fatal("BlocksDirectory(/workspace/repo/blocked) = false, want true")
			}
			if !matcher.CanPruneDirectory("/workspace/repo/blocked", "") {
				t.Fatal("CanPruneDirectory(/workspace/repo/blocked) = false, want true")
			}
			if matcher.MayReopenGitDescendants("/workspace/repo/blocked", "") {
				t.Fatal("MayReopenGitDescendants(/workspace/repo/blocked) = true, want false for absolutely blocked dir")
			}

			// File outside configArrayBase still respects the directory block in both orders.
			if !matcher.IgnoresFile(PathIdentity{Path: "/workspace/other.js"}) {
				t.Fatal("expected /workspace/other.js to be globally ignored")
			}
			if matcher.IgnoresFile(PathIdentity{Path: "/workspace/repo/keep.js"}) {
				t.Fatal("expected /workspace/repo/keep.js to remain visible")
			}
		})
	}
}

func TestGlobalIgnoreMatcher_UnscopedDescendantAuthoredBaseReopensAncestorSubtree(t *testing.T) {
	// Simulates an unscoped overrideConfig authored from a subdirectory cwd
	// (/repo/a/b) re-including a file under a parent/Git-ignored subtree (/repo/a).
	override := ConfigWithAuthoredPathBase(RslintConfig{
		{Ignores: []string{"!keep.js"}},
	}, "/repo/a/b")
	combined := append(RslintConfig{
		{Ignores: []string{"a/**/*"}},
	}, override...)
	combined = append(combined, ConfigEntry{
		Files: []string{"**/*.js"},
		Rules: Rules{"no-debugger": "error"},
	})

	resolver := newConfigTargetResolver(combined, "/repo", nil)
	if combined.GetConfigForFile("/repo/a/b/keep.js", "/repo") == nil {
		t.Fatal("expected /repo/a/b/keep.js to be re-included by subdirectory overrideConfig")
	}
	if resolver.canPruneDirectory("/repo/a", "") {
		t.Fatal("canPruneDirectory(/repo/a) = true, want false (ancestor of unscoped descendant authored base with negation)")
	}
	if resolver.canPruneDirectory("/repo/a/b", "") {
		t.Fatal("canPruneDirectory(/repo/a/b) = true, want false (at unscoped authored base with negation)")
	}

	matcher := NewGlobalIgnoreMatcher(combined, "/repo", nil)
	if !matcher.MayReopenGitDescendants("/repo/a", "") {
		t.Fatal("MayReopenGitDescendants(/repo/a) = false, want true for ancestor of unscoped descendant authored base")
	}
	if !matcher.MayReopenGitDescendants("/repo/a/b", "") {
		t.Fatal("MayReopenGitDescendants(/repo/a/b) = false, want true at unscoped authored base")
	}
	if matcher.MayReopenGitDescendants("/repo/unrelated", "") {
		t.Fatal("MayReopenGitDescendants(/repo/unrelated) = true, want false for sibling outside authored base")
	}

	t.Run("physical alias ancestor contains descendant authored base", func(t *testing.T) {
		root := t.TempDir()
		physical := filepath.Join(root, "physical")
		aliasOne := filepath.Join(root, "alias-one")
		aliasTwo := filepath.Join(root, "alias-two")
		if err := os.MkdirAll(filepath.Join(physical, "pkg"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(physical, aliasOne); err != nil {
			t.Skipf("directory symlinks unavailable: %v", err)
		}
		if err := os.Symlink(physical, aliasTwo); err != nil {
			t.Skipf("directory symlinks unavailable: %v", err)
		}
		target := filepath.Join(aliasTwo, "pkg", "keep.js")
		if err := os.WriteFile(target, []byte("debugger;\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		fsys := osvfs.FS()
		normRoot := tspath.NormalizePath(root)
		normPhysical := tspath.NormalizePath(fsys.Realpath(tspath.RootedPathFromAbsolute(physical)).AsString())
		normAliasTwo := tspath.NormalizePath(aliasTwo)
		normAliasOnePkg := tspath.NormalizePath(filepath.Join(aliasOne, "pkg"))

		cfg := append(RslintConfig{
			{Ignores: []string{"alias-two/**/*"}},
		}, ConfigWithAuthoredPathBase(RslintConfig{
			{Ignores: []string{"!keep.js"}},
		}, normAliasOnePkg)...)
		cfg = append(cfg, ConfigEntry{Files: []string{"**/*.js"}, Rules: Rules{"no-debugger": "error"}})

		snapshot := NewPathSpaceSnapshot(map[string]RslintConfig{normRoot: cfg}, fsys)
		gMatcher, err := NewGlobalIgnoreMatcherWithPathSpaces(cfg, normRoot, fsys, snapshot)
		if err != nil {
			t.Fatalf("NewGlobalIgnoreMatcherWithPathSpaces: %v", err)
		}
		if gMatcher.CanPruneDirectory(normAliasTwo, normPhysical) {
			t.Fatal("CanPruneDirectory(aliasTwo, physical) = true, want false")
		}
		if !gMatcher.MayReopenGitDescendants(normAliasTwo, normPhysical) {
			t.Fatal("MayReopenGitDescendants(aliasTwo, physical) = false, want true")
		}
	})
}

func TestDirMatchesBaseLexicallyForSharing_WindowsDriveLetterCase(t *testing.T) {
	t.Parallel()

	base := configTargetBase{
		directory:         "C:/repo/link",
		physicalDirectory: "C:/repo",
	}
	// A lowercase drive-letter ancestor of base.directory ("c:/repo") must NOT
	// share directory block cache entries across directory/file targets because
	// base.directory ("C:/repo/link") is a descendant of c:/repo on Windows.
	if dirMatchesBaseLexicallyForSharing("c:/repo", base) {
		t.Fatal("dirMatchesBaseLexicallyForSharing(\"c:/repo\") = true, want false when base.directory is C:/repo/link")
	}
	if dirMatchesBaseLexicallyForSharing("C:/repo", base) {
		t.Fatal("dirMatchesBaseLexicallyForSharing(\"C:/repo\") = true, want false when base.directory is C:/repo/link")
	}
	// Sibling directory under physicalDirectory that is NOT an ancestor of
	// base.directory may still share with either drive-letter case.
	if !dirMatchesBaseLexicallyForSharing("c:/repo/other", base) {
		t.Fatal("dirMatchesBaseLexicallyForSharing(\"c:/repo/other\") = false, want true")
	}
	if !dirMatchesBaseLexicallyForSharing("c:/repo/link/sub", base) {
		t.Fatal("dirMatchesBaseLexicallyForSharing(\"c:/repo/link/sub\") = false, want true")
	}
}
