package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	api "github.com/web-infra-dev/rslint/internal/api"
	rslintconfig "github.com/web-infra-dev/rslint/internal/config"
	"github.com/web-infra-dev/rslint/internal/config/discovery"
	"github.com/web-infra-dev/rslint/internal/ipc"
	"github.com/web-infra-dev/rslint/internal/languages/js/estree"
	"github.com/web-infra-dev/rslint/internal/linter"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/testutil/txtarfs"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs/projectfs"
)

type canonicalPathBaseFS struct {
	vfs.FS
	realpathCalls atomic.Int32
}

func writeProgramTestFiles(t *testing.T, directory string, files map[string]string) {
	t.Helper()
	for relativePath, content := range files {
		fileName := filepath.Join(directory, relativePath)
		if err := os.MkdirAll(filepath.Dir(fileName), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", filepath.Dir(fileName), err)
		}
		if err := os.WriteFile(fileName, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", fileName, err)
		}
	}
}

func captureAPIStderr(t *testing.T, run func()) string {
	t.Helper()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatalf("create stderr pipe: %v", err)
	}
	previous := os.Stderr
	os.Stderr = writer
	defer func() {
		os.Stderr = previous
		reader.Close()
	}()

	run()
	if err := writer.Close(); err != nil {
		t.Fatalf("close stderr writer: %v", err)
	}
	output, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("read stderr: %v", err)
	}
	return string(output)
}

func TestHandleLintInvalidOptionsDoesNotReportPluginShadowWarning(t *testing.T) {
	var lintErr error
	stderr := captureAPIStderr(t, func() {
		_, lintErr = (&Handler{}).HandleLintWithContext(context.Background(), api.LintRequest{
			Config:           json.RawMessage(`[{"rules":{"no-console":["error",{"allow":"warn"}]}}]`),
			WorkingDirectory: t.TempDir(),
			EslintPlugins: []api.EslintPluginEntry{{
				Prefix:    "@typescript-eslint",
				RuleNames: []string{"no-explicit-any"},
			}},
		}, nil)
	})
	if lintErr == nil || !strings.Contains(lintErr.Error(), "invalid rule options") {
		t.Fatalf("HandleLintWithContext error = %v, want invalid rule options", lintErr)
	}
	if strings.Contains(stderr, "shadowed by a built-in rule") {
		t.Fatalf("plugin shadow warning was reported before options validation: %q", stderr)
	}
}

func (fs *canonicalPathBaseFS) Realpath(filePath tspath.RootedPath) tspath.RootedPath {
	fs.realpathCalls.Add(1)
	return fs.FS.Realpath(filePath)
}

func TestCanonicalPathVFS_UsesRequestHintBeforeBaseFilesystem(t *testing.T) {
	base := &canonicalPathBaseFS{FS: osvfs.FS()}
	fsys := &canonicalPathVFS{
		FS:             base,
		canonicalPaths: map[string]string{rslintconfig.ExactPathID("/lexical/a.ts"): "/physical/a.ts"},
	}
	if hostfs.HasCachedMetadata(fsys) {
		t.Fatal("canonical hints do not cache file metadata")
	}
	fsys.FS = projectfs.CachedFS(base)
	if !hostfs.HasCachedMetadata(fsys) {
		t.Fatal("canonical hints must preserve the underlying metadata cache")
	}
	if got := fsys.Realpath("/lexical/a.ts"); got != "/physical/a.ts" {
		t.Fatalf("Realpath returned %q, want request hint", got)
	}
	if calls := base.realpathCalls.Load(); calls != 0 {
		t.Fatalf("request hint must avoid base realpath, got %d calls", calls)
	}
}

func TestCanonicalPathVFSRefreshesMetadataAndPreservesHints(t *testing.T) {
	root := tspath.NormalizePath(t.TempDir())
	path := tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(root, "a.ts"))
	physical := tspath.ResolvePath(root, "physical.ts")
	original := &canonicalPathVFS{
		FS:             projectfs.NewCachedDiskFS(),
		canonicalPaths: map[string]string{rslintconfig.ExactPathID(path.AsString()): physical},
	}
	if original.FileExists(path) {
		t.Fatal("unexpected file before creation")
	}
	writeProgramTestFiles(t, root, map[string]string{"a.ts": "export {};"})
	next := hostfs.NextSourceFS(original)
	if !next.FileExists(path) || original.FileExists(path) {
		t.Fatal("the new view must refresh metadata without changing the old view")
	}
	if got := next.Realpath(path.AsPath()); got.AsString() != physical {
		t.Fatalf("new view lost canonical hint: got %q, want %q", got, physical)
	}
	hostfs.InvalidateSourceFS(original, false)
	if !original.FileExists(path) {
		t.Fatal("explicit invalidation did not reach the underlying disk cache")
	}
}

func TestHandleLint_RejectsMismatchedCanonicalFiles(t *testing.T) {
	_, err := (&Handler{}).HandleLint(api.LintRequest{
		Files:          []string{"a.ts"},
		CanonicalFiles: []string{"a.ts", "b.ts"},
	})
	if err == nil || !strings.Contains(err.Error(), "canonicalFiles must be parallel to files") {
		t.Fatalf("expected canonicalFiles length error, got %v", err)
	}
}

func TestHandleLint_PluginWirePathUsesProgramIdentityWhileResultsUseRequestedAlias(t *testing.T) {
	for _, symlink := range []bool{false, true} {
		t.Run(fmt.Sprintf("symlink=%t", symlink), func(t *testing.T) {
			root := t.TempDir()
			realPath := filepath.Join(root, "real.ts")
			aliasPath := filepath.Join(root, "alias.ts")
			if err := os.WriteFile(realPath, []byte("const value = 1;\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(
				filepath.Join(root, "tsconfig.json"),
				[]byte(`{"compilerOptions":{"noLib":true},"files":["real.ts"]}`),
				0o644,
			); err != nil {
				t.Fatal(err)
			}
			if symlink {
				if err := os.Symlink(realPath, aliasPath); err != nil {
					t.Skipf("symlink unavailable: %v", err)
				}
			}
			var wirePath string
			response, err := (&Handler{}).handleLint(
				context.Background(),
				api.LintRequest{
					Files:          []string{aliasPath},
					CanonicalFiles: []string{realPath},
					FileContents:   map[string]string{aliasPath: "const value = 1;\n"},
					Config: json.RawMessage(`[{
						"files":["**/*.ts"],
						"plugins":["community"],
						"languageOptions":{"parserOptions":{"project":["./tsconfig.json"]}},
						"rules":{"community/check":"error"}
					}]`),
					ConfigDirectory:  root,
					WorkingDirectory: root,
					EslintPlugins: []api.EslintPluginEntry{{
						Prefix:    "community",
						RuleNames: []string{"check"},
					}},
				},
				linter.EslintPluginDispatchFunc(func(_ context.Context, request linter.EslintPluginLintRequest) (*linter.EslintPluginLintResult, error) {
					if len(request.Files) == 0 {
						return &linter.EslintPluginLintResult{}, nil
					}
					if len(request.Files) != 1 {
						return nil, fmt.Errorf("plugin files = %d, want 1", len(request.Files))
					}
					wirePath = request.Files[0].Path
					return &linter.EslintPluginLintResult{Results: []linter.EslintPluginFileResult{{
						FilePath: wirePath,
						Diagnostics: []linter.EslintPluginDiagnostic{{
							RuleName: "community/check",
							Message:  "reported",
							StartPos: 0,
							EndPos:   5,
						}},
					}}}, nil
				}),
				nil,
			)
			if err != nil {
				t.Fatal(err)
			}
			if wirePath != tspath.NormalizePath(realPath) {
				t.Fatalf("plugin wire path = %q, want Program identity %q", wirePath, tspath.NormalizePath(realPath))
			}
			if len(response.Diagnostics) != 1 || response.Diagnostics[0].FilePath != "alias.ts" {
				t.Fatalf("projected diagnostics = %+v, want requested alias", response.Diagnostics)
			}
			if !reflect.DeepEqual(response.LintedFiles, []string{"alias.ts"}) {
				t.Fatalf("linted files = %v, want requested alias", response.LintedFiles)
			}
		})
	}
}

func TestHandleLint_DefaultsToLintAllFiles(t *testing.T) {
	fixturesDir, err := filepath.Abs(filepath.Join("..", "..", "..", "packages", "rslint", "fixtures"))
	if err != nil {
		t.Fatalf("resolve fixtures dir: %v", err)
	}
	// Rules come solely from the config object (no separate ruleOptions
	// surface); a single-rule config keeps the diagnostic count deterministic.
	config := json.RawMessage(`[{
		"files": ["**/*.ts"],
		"languageOptions": { "parserOptions": { "project": ["./tsconfig.json"] } },
		"rules": { "@typescript-eslint/no-unsafe-member-access": "error" },
		"plugins": ["@typescript-eslint"]
	}]`)

	handler := &Handler{}
	response, err := handler.HandleLint(api.LintRequest{
		Config:           config,
		ConfigDirectory:  fixturesDir,
		WorkingDirectory: fixturesDir,
	})
	if err != nil {
		t.Fatalf("HandleLint returned error: %v", err)
	}

	// The fixture tsconfig covers 9 src/*.ts files; .gitignore removes one, so 8
	// are linted and no-unsafe-member-access reports 5 diagnostics across them.
	// Exact counts catch a partial-lint regression (the "lint all" default
	// silently dropping files) that a >0 check would miss.
	if response.FileCount != 8 {
		t.Fatalf("expected all 8 fixture files linted, got FileCount=%d", response.FileCount)
	}
	if len(response.Diagnostics) != 5 {
		t.Fatalf("expected 5 diagnostics across the fixture, got %d", len(response.Diagnostics))
	}
}

// A global-ignore entry must drop its files from LintedFiles, FileCount, and the
// diagnostics — and LintedFiles must share Diagnostic.FilePath's path space so
// the JS side seeds one result per actually-linted file.
func TestHandleLint_LintedFilesExcludesIgnored(t *testing.T) {
	fixturesDir, err := filepath.Abs(filepath.Join("..", "..", "..", "packages", "rslint", "fixtures"))
	if err != nil {
		t.Fatalf("resolve fixtures dir: %v", err)
	}
	config := json.RawMessage(`[
		{ "ignores": ["src/index.ts"] },
		{
			"files": ["**/*.ts"],
			"languageOptions": { "parserOptions": { "project": ["./tsconfig.json"] } },
			"rules": { "@typescript-eslint/no-unsafe-member-access": "error" },
			"plugins": ["@typescript-eslint"]
		}
	]`)

	handler := &Handler{}
	response, err := handler.HandleLint(api.LintRequest{
		Config:           config,
		ConfigDirectory:  fixturesDir,
		WorkingDirectory: fixturesDir,
	})
	if err != nil {
		t.Fatalf("HandleLint returned error: %v", err)
	}

	// 9 fixture files minus the gitignored fixture and the config-ignored entry.
	if len(response.LintedFiles) != 7 {
		t.Fatalf("expected 7 linted files (9 minus two ignored files), got %d: %v", len(response.LintedFiles), response.LintedFiles)
	}
	if response.FileCount != 7 {
		t.Fatalf("expected FileCount=7 (== len(LintedFiles)), got %d", response.FileCount)
	}
	linted := make(map[string]bool, len(response.LintedFiles))
	for _, f := range response.LintedFiles {
		if f == "src/index.ts" {
			t.Fatalf("ignored file src/index.ts must be absent from LintedFiles, got %v", response.LintedFiles)
		}
		if f == "src/gitignored.ts" {
			t.Fatalf("gitignored file src/gitignored.ts must be absent from LintedFiles, got %v", response.LintedFiles)
		}
		linted[f] = true
	}
	// LintedFiles is the same path space as Diagnostic.FilePath: every diagnostic
	// lands on a linted file, and none on the ignored one.
	for _, d := range response.Diagnostics {
		if d.FilePath == "src/index.ts" {
			t.Fatalf("no diagnostic should be reported on the ignored file, got %+v", d)
		}
		if !linted[d.FilePath] {
			t.Fatalf("diagnostic on %q is not in LintedFiles %v", d.FilePath, response.LintedFiles)
		}
	}
}

// When the only requested file is config-ignored, LintedFiles must be an empty
// (non-nil) slice — it serializes as `[]` so the JS side yields zero results
// rather than falling back to the glob matches (the phantom-empty-result bug).
func TestHandleLint_AllIgnored_EmptyLintedFiles(t *testing.T) {
	fixturesDir, err := filepath.Abs(filepath.Join("..", "..", "..", "packages", "rslint", "fixtures"))
	if err != nil {
		t.Fatalf("resolve fixtures dir: %v", err)
	}
	config := json.RawMessage(`[
		{ "ignores": ["src/index.ts"] },
		{
			"files": ["**/*.ts"],
			"languageOptions": { "parserOptions": { "project": ["./tsconfig.json"] } },
			"rules": { "@typescript-eslint/no-unsafe-member-access": "error" },
			"plugins": ["@typescript-eslint"]
		}
	]`)

	handler := &Handler{}
	response, err := handler.HandleLint(api.LintRequest{
		Config:           config,
		ConfigDirectory:  fixturesDir,
		WorkingDirectory: fixturesDir,
		Files:            []string{filepath.Join(fixturesDir, "src", "index.ts")},
	})
	if err != nil {
		t.Fatalf("HandleLint returned error: %v", err)
	}
	if len(response.LintedFiles) != 0 {
		t.Fatalf("expected empty LintedFiles for an all-ignored lint, got %v", response.LintedFiles)
	}
	// Pin the WIRE shape, not just len(): an empty (non-nil) slice must serialize
	// as `[]`, never `null` (a nil slice) or an absent field (omitempty). The JS
	// side keys its glob-fallback on the field being ABSENT, so a nil/omitempty
	// collapse would re-seed phantom empty results — and len()==0 is blind to
	// all three cases.
	b, err := json.Marshal(response)
	if err != nil {
		t.Fatalf("marshal response: %v", err)
	}
	if !strings.Contains(string(b), `"lintedFiles":[]`) {
		t.Fatalf(`LintedFiles must serialize as "lintedFiles":[] (not null/absent), got: %s`, string(b))
	}
	if response.FileCount != 0 {
		t.Fatalf("expected FileCount=0, got %d", response.FileCount)
	}
	if len(response.Diagnostics) != 0 {
		t.Fatalf("expected zero diagnostics, got %d", len(response.Diagnostics))
	}
}

func TestHandleLint_AllIgnoredDoesNotResolveInactiveProject(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "ignored.ts")
	if err := os.WriteFile(target, []byte("debugger;\n"), 0o644); err != nil {
		t.Fatalf("write target: %v", err)
	}
	config := json.RawMessage(`[
		{ "ignores": ["ignored.ts"] },
		{
			"languageOptions": { "parserOptions": { "project": ["./missing.json"] } },
			"rules": { "no-debugger": "error" }
		}
	]`)

	response, err := (&Handler{}).HandleLint(api.LintRequest{
		Config:           config,
		ConfigDirectory:  dir,
		WorkingDirectory: dir,
		Files:            []string{target},
	})
	if err != nil {
		t.Fatalf("an inactive project must not fail plain API lint: %v", err)
	}
	if response.FileCount != 0 || len(response.LintedFiles) != 0 {
		t.Fatalf("ignored request should lint no files: %+v", response)
	}
}

func TestHandleLint_SelectedTargetResolvesGoverningProject(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "selected.ts")
	if err := os.WriteFile(target, []byte("debugger;\n"), 0o644); err != nil {
		t.Fatalf("write target: %v", err)
	}
	config := json.RawMessage(`[{
		"languageOptions": { "parserOptions": { "project": ["./missing.json"] } },
		"rules": { "no-debugger": "error" }
	}]`)

	_, err := (&Handler{}).HandleLint(api.LintRequest{
		Config:           config,
		ConfigDirectory:  dir,
		WorkingDirectory: dir,
		Files:            []string{target},
	})
	if err == nil || !strings.Contains(err.Error(), "missing.json") {
		t.Fatalf("selected target must resolve its governing project, got %v", err)
	}
}

func TestHandleLint_ProjectServiceUsesTargetConfigAndOverlay(t *testing.T) {
	dir := tspath.NormalizePath(txtarfs.MustParseFile(t, "testdata/project_service.txtar").Materialize(t, ""))
	for _, test := range []struct {
		name            string
		projectEntries  string
		wantDiagnostics int
		wantError       string
	}{
		{name: "nearest service", projectEntries: `{"languageOptions":{"parserOptions":{"projectService":true}}}`},
		{name: "explicit root", projectEntries: `{"languageOptions":{"parserOptions":{"projectService":false,"project":"tsconfig.json"}}}`, wantDiagnostics: 1},
		{name: "later project selects nested", projectEntries: `{"languageOptions":{"parserOptions":{"project":"tsconfig.json"}}},{"languageOptions":{"parserOptions":{"project":"pkg/tsconfig.json"}}}`},
		{name: "later project selects root", projectEntries: `{"languageOptions":{"parserOptions":{"project":"pkg/tsconfig.json"}}},{"languageOptions":{"parserOptions":{"project":"tsconfig.json"}}}`, wantDiagnostics: 1},
		{name: "unmatched missing project is unused", projectEntries: `{"languageOptions":{"parserOptions":{"project":"pkg/tsconfig.json"}}},{"files":["unused.ts"],"languageOptions":{"parserOptions":{"project":"missing.json"}}}`},
		{name: "effective missing project fails", projectEntries: `{"languageOptions":{"parserOptions":{"project":"missing.json"}}}`, wantError: "missing.json"},
		{name: "omitted project does not use root tsconfig", projectEntries: `{}`},
		{name: "empty project clears prior project", projectEntries: `{"languageOptions":{"parserOptions":{"project":"tsconfig.json"}}},{"languageOptions":{"parserOptions":{"project":[]}}}`},
		{name: "unmatched service is neutral", projectEntries: `{"languageOptions":{"parserOptions":{"project":"pkg/tsconfig.json"}}},{"files":["unused.ts"],"languageOptions":{"parserOptions":{"projectService":true}}}`},
		{name: "matched project false is gap", projectEntries: `{"languageOptions":{"parserOptions":{"project":"tsconfig.json"}}},{"languageOptions":{"parserOptions":{"project":false}}}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			config := json.RawMessage(`[{"plugins":["@typescript-eslint"],"rules":{"@typescript-eslint/no-unnecessary-condition":"error","no-debugger":"error"}},` + test.projectEntries + `]`)
			response, err := (&Handler{}).HandleLint(api.LintRequest{
				Config: config, ConfigDirectory: dir, WorkingDirectory: dir,
				Files:        []string{tspath.ResolvePath(dir, "pkg/file.ts")},
				FileContents: map[string]string{tspath.ResolvePath(dir, "pkg/file.ts"): `export function keep(x: string | undefined) { return x != null; }`},
			})
			if test.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantError) {
					t.Fatalf("error=%v, want %q", err, test.wantError)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if response.FileCount != 1 {
				t.Fatalf("wrong API target scope: %+v", response)
			}
			if len(response.Diagnostics) != test.wantDiagnostics {
				t.Fatalf("wrong effective TypeScript options: %+v", response)
			}
		})
	}
}

func TestHandleLint_ProjectServiceDefaultRootUsesInvocation(t *testing.T) {
	dir := tspath.NormalizePath(txtarfs.MustParseFile(t, "testdata/project_service.txtar").Materialize(t, "root-default"))
	cwd := tspath.ResolvePath(dir, "pkg")
	rootJSON, err := json.Marshal(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name, entries string
		wantTyped     int
	}{
		{name: "omitted uses invocation cwd"},
		{name: "null restores invocation cwd", entries: `,{"languageOptions":{"parserOptions":{"tsconfigRootDir":` + string(rootJSON) + `}}},{"languageOptions":{"parserOptions":{"tsconfigRootDir":null}}}`},
		{name: "explicit root reaches parent", entries: `,{"languageOptions":{"parserOptions":{"tsconfigRootDir":` + string(rootJSON) + `}}}`, wantTyped: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			config := json.RawMessage(`[{"plugins":["@typescript-eslint"],"languageOptions":{"parserOptions":{"projectService":true}},"rules":{"@typescript-eslint/no-unnecessary-condition":"error","no-debugger":"error"}}` + test.entries + `]`)
			response, err := (&Handler{}).HandleLint(api.LintRequest{
				Config: config, ConfigDirectory: dir, WorkingDirectory: cwd,
				Files: []string{tspath.ResolvePath(cwd, "file.ts")},
			})
			if err != nil {
				t.Fatal(err)
			}
			counts := make(map[string]int)
			for _, diagnostic := range response.Diagnostics {
				counts[diagnostic.RuleName]++
			}
			if response.FileCount != 1 || counts["no-debugger"] != 1 || counts["@typescript-eslint/no-unnecessary-condition"] != test.wantTyped {
				t.Fatalf("inline config default borrowed its synthetic ConfigDirectory: %+v", response)
			}
		})
	}
}

func TestHandleLint_ProjectServiceKeepsGapResultsAndRules(t *testing.T) {
	dir := tspath.NormalizePath(txtarfs.MustParseFile(t, "testdata/project_service.txtar").Materialize(t, ""))
	config := json.RawMessage(`[{"plugins":["@typescript-eslint"],"languageOptions":{"parserOptions":{"projectService":true}},"rules":{"@typescript-eslint/no-for-in-array":"error","no-debugger":"error"}}]`)
	covered := tspath.ResolvePath(dir, "pkg/file.ts")
	response, err := (&Handler{}).HandleLint(api.LintRequest{
		Config: config, ConfigDirectory: dir, WorkingDirectory: dir,
		Files:        []string{covered, tspath.ResolvePath(dir, "loose.ts"), tspath.ResolvePath(dir, "loose.js")},
		FileContents: map[string]string{covered: "export const values = [1, 2];\nfor (const key in values) {}\ndebugger;\n"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if response.FileCount != 3 || len(response.Diagnostics) != 4 {
		t.Fatalf("gap request lost results or ran typed gap rules: %+v", response)
	}
	counts := make(map[string]int)
	for _, diagnostic := range response.Diagnostics {
		counts[diagnostic.RuleName]++
		if diagnostic.RuleName == "@typescript-eslint/no-for-in-array" && diagnostic.FilePath != "pkg/file.ts" {
			t.Fatalf("gap file ran a type-aware rule: %+v", diagnostic)
		}
	}
	if counts["no-debugger"] != 3 || counts["@typescript-eslint/no-for-in-array"] != 1 {
		t.Fatalf("wrong syntax/typed rule projection: %v", counts)
	}
}

// When multiple declared projects contain a target, the first project owns the
// lint pass and the API reports one caller-visible result.
func TestHandleLint_FirstContainingProgramReportsFileOnce(t *testing.T) {
	dir := t.TempDir()

	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	write("shared.ts", "let a: Array<string> = [];\n")
	write("tsconfig.a.json", `{"include": ["shared.ts"]}`)
	write("tsconfig.b.json", `{"include": ["shared.ts"]}`)

	config := json.RawMessage(`[{
		"files": ["**/*.ts"],
		"languageOptions": { "parserOptions": { "project": ["./tsconfig.a.json", "./tsconfig.b.json"] } },
		"rules": { "@typescript-eslint/array-type": "error" },
		"plugins": ["@typescript-eslint"]
	}]`)

	handler := &Handler{}
	response, err := handler.HandleLint(api.LintRequest{
		Config:           config,
		ConfigDirectory:  dir,
		WorkingDirectory: dir,
		Files:            []string{filepath.Join(dir, "shared.ts")},
	})
	if err != nil {
		t.Fatalf("HandleLint returned error: %v", err)
	}
	// shared.ts belongs to both programs → linted (and diagnosed) twice, but it
	// is ONE physical file: LintedFiles dedupes it and FileCount mirrors that.
	// Reverting FileCount to lintResult.LintedFileCount makes this report 2.
	if len(response.LintedFiles) != 1 {
		t.Fatalf("expected 1 unique linted file, got %d: %v", len(response.LintedFiles), response.LintedFiles)
	}
	if response.FileCount != 1 {
		t.Fatalf("expected FileCount=1 (deduped across programs), got %d — the per-program visit count must not leak into FileCount", response.FileCount)
	}
}

func TestHandleLint_IndependentProjectsPreserveRequestedArtifacts(t *testing.T) {
	dir := tspath.NormalizePath(txtarfs.MustParseFile(t, "testdata/project_service.txtar").Materialize(t, ""))
	config := json.RawMessage(`[{"languageOptions":{"parserOptions":{"project":["./tsconfig.json","./root-default/tsconfig.json"]}},"rules":{"no-debugger":"error"}}]`)
	wantPaths := []string{"pkg/file.ts", "root-default/pkg/file.ts"}
	for _, includeSources := range []bool{false, true} {
		t.Run(fmt.Sprintf("encoded-sources-%t", includeSources), func(t *testing.T) {
			response, err := (&Handler{}).HandleLint(api.LintRequest{
				Config: config, ConfigDirectory: dir, WorkingDirectory: dir,
				Files: []string{
					tspath.ResolvePath(dir, wantPaths[1]), tspath.ResolvePath(dir, wantPaths[0]),
				},
				IncludeEncodedSourceFiles: includeSources,
			})
			if err != nil {
				t.Fatal(err)
			}
			if response.FileCount != len(wantPaths) || !slices.Equal(response.LintedFiles, wantPaths) {
				t.Fatalf("independent projects changed selected files: count=%d paths=%v", response.FileCount, response.LintedFiles)
			}
			if len(response.Diagnostics) != len(wantPaths) {
				t.Fatalf("independent projects lost diagnostics: %+v", response.Diagnostics)
			}
			for i, diagnostic := range response.Diagnostics {
				if diagnostic.FilePath != wantPaths[i] || diagnostic.RuleName != "no-debugger" {
					t.Fatalf("diagnostic lost its selected path or rule: %+v", diagnostic)
				}
			}
			if !includeSources {
				if len(response.EncodedSourceFiles) != 0 {
					t.Fatal("source artifacts were returned without a request")
				}
				return
			}
			if len(response.EncodedSourceFiles) != len(wantPaths) {
				t.Fatalf("independent projects lost encoded sources: %v", response.EncodedSourceFiles)
			}
			for _, path := range wantPaths {
				if len(response.EncodedSourceFiles[path]) == 0 {
					t.Fatalf("missing encoded source for selected path %q", path)
				}
			}
		})
	}
}

func TestHandleLint_ExplicitFilesRestrictsScope(t *testing.T) {
	fixturesDir, err := filepath.Abs(filepath.Join("..", "..", "..", "packages", "rslint", "fixtures"))
	if err != nil {
		t.Fatalf("resolve fixtures dir: %v", err)
	}
	config := json.RawMessage(`[{
		"files": ["**/*.ts"],
		"languageOptions": { "parserOptions": { "project": ["./tsconfig.json"] } },
		"rules": { "@typescript-eslint/no-unsafe-member-access": "error" },
		"plugins": ["@typescript-eslint"]
	}]`)
	targetFile := filepath.Join(fixturesDir, "src", "index.ts")

	handler := &Handler{}
	response, err := handler.HandleLint(api.LintRequest{
		Config:           config,
		ConfigDirectory:  fixturesDir,
		Files:            []string{targetFile},
		WorkingDirectory: fixturesDir,
	})
	if err != nil {
		t.Fatalf("HandleLint returned error: %v", err)
	}

	if response.FileCount != 1 {
		t.Fatalf("expected lint to process exactly one file, got %d", response.FileCount)
	}
	if len(response.Diagnostics) == 0 {
		t.Fatal("expected lint to report diagnostics for the explicitly requested file")
	}
	for _, diagnostic := range response.Diagnostics {
		if diagnostic.FilePath != "src/index.ts" {
			t.Fatalf("expected diagnostics to be limited to src/index.ts, got %q", diagnostic.FilePath)
		}
	}
}

func TestHandleLint_ExplicitFileOutsideFilesIsCountedWithNoRules(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "explicit.js")
	if err := os.WriteFile(target, []byte("debugger;\n"), 0o644); err != nil {
		t.Fatalf("write target: %v", err)
	}

	config := json.RawMessage(`[{
		"files": ["**/*.ts"],
		"rules": { "no-debugger": "error" }
	}]`)

	handler := &Handler{}
	response, err := handler.HandleLint(api.LintRequest{
		Config:           config,
		ConfigDirectory:  dir,
		WorkingDirectory: dir,
		Files:            []string{target},
	})
	if err != nil {
		t.Fatalf("HandleLint returned error: %v", err)
	}
	if response.FileCount != 1 {
		t.Fatalf("explicit files-scope miss should still count as one lint result, got %d", response.FileCount)
	}
	if len(response.LintedFiles) != 1 || response.LintedFiles[0] != "explicit.js" {
		t.Fatalf("expected explicit.js in LintedFiles, got %v", response.LintedFiles)
	}
	if len(response.Diagnostics) != 0 {
		t.Fatalf("expected no diagnostics because no rules match the file, got %+v", response.Diagnostics)
	}
	if response.RuleCount != 0 {
		t.Fatalf("expected no executed rules, got %d", response.RuleCount)
	}
}

func TestHandleLint_ExplicitMalformedFileOutsideFilesReportsSyntaxDiagnostic(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "explicit.js")
	if err := os.WriteFile(target, []byte("const = ;\n"), 0o644); err != nil {
		t.Fatalf("write target: %v", err)
	}

	config := json.RawMessage(`[{
		"files": ["**/*.ts"],
		"rules": { "no-debugger": "error" }
	}]`)

	handler := &Handler{}
	response, err := handler.HandleLint(api.LintRequest{
		Config:           config,
		ConfigDirectory:  dir,
		WorkingDirectory: dir,
		Files:            []string{target},
	})
	if err != nil {
		t.Fatalf("HandleLint returned error: %v", err)
	}
	if response.FileCount != 1 {
		t.Fatalf("explicit files-scope miss should still count as one lint result, got %d", response.FileCount)
	}
	if len(response.Diagnostics) != 1 || response.Diagnostics[0].RuleName != "TypeScript(TS1134)" {
		t.Fatalf("expected the selected zero-rule target to report TS1134, got %+v", response.Diagnostics)
	}
	if response.RuleCount != 0 {
		t.Fatalf("expected no executed rules, got %d", response.RuleCount)
	}
}

func TestHandleLint_MalformedFileDoesNotRunRules(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "explicit.js")
	if err := os.WriteFile(target, []byte("debugger;\nconst = ;\n"), 0o644); err != nil {
		t.Fatalf("write target: %v", err)
	}

	response, err := (&Handler{}).HandleLint(api.LintRequest{
		Config:           json.RawMessage(`[{"rules":{"no-debugger":"error"}}]`),
		ConfigDirectory:  dir,
		WorkingDirectory: dir,
		Files:            []string{target},
	})
	if err != nil {
		t.Fatalf("HandleLint returned error: %v", err)
	}
	if response.FileCount != 1 {
		t.Fatalf("malformed target should still count as one linted file, got %d", response.FileCount)
	}
	if len(response.Diagnostics) != 1 || response.Diagnostics[0].RuleName != "TypeScript(TS1134)" {
		t.Fatalf("expected only TS1134 and no rule diagnostics, got %+v", response.Diagnostics)
	}
	if response.RuleCount != 0 {
		t.Fatalf("malformed target must not execute rules, got %d", response.RuleCount)
	}
}

func TestHandleLint_FileContentsDependenciesDoNotWidenExplicitTargets(t *testing.T) {
	dir := t.TempDir()
	writeProgramTestFiles(t, dir, map[string]string{
		"target.ts":     "import './dependency';\ndebugger;\n",
		"dependency.ts": "export const clean = true;\n",
		"tsconfig.json": `{"include":["*.ts"]}`,
	})
	target := filepath.Join(dir, "target.ts")
	dependency := filepath.Join(dir, "dependency.ts")
	config := json.RawMessage(`[{
		"languageOptions": { "parserOptions": { "project": ["./tsconfig.json"] } },
		"rules": { "no-debugger": "error" }
	}]`)

	for _, patterns := range [][]string{nil, {"target.*"}} {
		files := []string{target}
		if patterns != nil {
			files = nil
		}
		response, err := (&Handler{}).HandleLint(api.LintRequest{
			Config:           config,
			ConfigDirectory:  dir,
			WorkingDirectory: dir,
			Files:            files,
			Patterns:         patterns,
			FileContents: map[string]string{
				dependency: "debugger;\n",
			},
		})
		if err != nil {
			t.Fatalf("HandleLint returned error: %v", err)
		}
		if response.FileCount != 1 || len(response.LintedFiles) != 1 || response.LintedFiles[0] != "target.ts" {
			t.Fatalf("overlay dependency must not widen explicit targets: count=%d files=%v", response.FileCount, response.LintedFiles)
		}
		if len(response.Diagnostics) != 1 || response.Diagnostics[0].FilePath != "target.ts" || response.Diagnostics[0].RuleName != "no-debugger" {
			t.Fatalf("expected only target.ts no-debugger diagnostic, got %+v", response.Diagnostics)
		}
	}
}

func TestHandleLint_FilesPresenceControlsWhetherFileContentsAreTargets(t *testing.T) {
	dir := t.TempDir()
	virtualFile := filepath.Join(dir, "virtual.ts")
	config := json.RawMessage(`[{"rules":{"no-debugger":"error"}}]`)

	tests := []struct {
		name            string
		files           []string
		patterns        []string
		wantFileCount   int
		wantDiagnostics int
	}{
		{
			name:            "files omitted",
			files:           nil,
			wantFileCount:   2,
			wantDiagnostics: 2,
		},
		{
			name:            "files explicitly empty",
			files:           []string{},
			wantFileCount:   0,
			wantDiagnostics: 0,
		},
		{name: "patterns explicitly empty", patterns: []string{}},
		{name: "pattern does not select virtual dependencies", patterns: []string{"*.ts"}},
		{name: "unmatched pattern is not a virtual literal fallback", patterns: []string{"[virtual].ts"}},
		{name: "exact virtual glob characters", files: []string{filepath.Join(dir, "[virtual].ts")}, wantFileCount: 1, wantDiagnostics: 1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			request := api.LintRequest{
				Config:           config,
				ConfigDirectory:  dir,
				WorkingDirectory: dir,
				Files:            tt.files,
				Patterns:         tt.patterns,
				FileContents:     map[string]string{virtualFile: "debugger;\n", filepath.Join(dir, "[virtual].ts"): "debugger;\n"},
			}
			// Exercise the wire representation: empty target arrays must survive
			// serialization rather than falling back to FileContents targets.
			payload, err := json.Marshal(request)
			if err != nil {
				t.Fatal(err)
			}
			var decoded api.LintRequest
			if err := json.Unmarshal(payload, &decoded); err != nil {
				t.Fatal(err)
			}
			response, err := (&Handler{}).HandleLint(decoded)
			if err != nil {
				t.Fatalf("HandleLint returned error: %v", err)
			}
			if response.FileCount != tt.wantFileCount || len(response.Diagnostics) != tt.wantDiagnostics {
				t.Fatalf("got fileCount=%d diagnostics=%d, want fileCount=%d diagnostics=%d", response.FileCount, len(response.Diagnostics), tt.wantFileCount, tt.wantDiagnostics)
			}
		})
	}
}

func TestHandleLint_SourceSnapshotsAreRequestScoped(t *testing.T) {
	dir := t.TempDir()
	virtualFile := filepath.Join(dir, "virtual.ts")
	config := json.RawMessage(`[{"rules":{"no-debugger":"error"}}]`)
	handler := &Handler{}

	request := func(content string) *api.LintResponse {
		t.Helper()
		response, err := handler.HandleLint(api.LintRequest{
			Config:           config,
			ConfigDirectory:  dir,
			WorkingDirectory: dir,
			Files:            []string{virtualFile},
			FileContents:     map[string]string{virtualFile: content},
		})
		if err != nil {
			t.Fatalf("HandleLint returned error: %v", err)
		}
		return response
	}

	withDebugger := request("debugger;\n")
	if len(withDebugger.Diagnostics) != 1 || withDebugger.Diagnostics[0].RuleName != "no-debugger" {
		t.Fatalf("first request did not lint its overlay content: %+v", withDebugger.Diagnostics)
	}
	clean := request("export const clean = true;\n")
	if len(clean.Diagnostics) != 0 {
		t.Fatalf("second request reused the first request's source snapshot: %+v", clean.Diagnostics)
	}
}

func TestHandleLint_ExplicitFileEntryIgnoredIsCountedWithNoRules(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "ignored.js")
	if err := os.WriteFile(target, []byte("debugger;\n"), 0o644); err != nil {
		t.Fatalf("write target: %v", err)
	}

	config := json.RawMessage(`[{
		"files": ["**/*.js"],
		"ignores": ["ignored.js"],
		"rules": { "no-debugger": "error" }
	}]`)

	handler := &Handler{}
	response, err := handler.HandleLint(api.LintRequest{
		Config:           config,
		ConfigDirectory:  dir,
		WorkingDirectory: dir,
		Files:            []string{target},
	})
	if err != nil {
		t.Fatalf("HandleLint returned error: %v", err)
	}
	if response.FileCount != 1 {
		t.Fatalf("entry-level ignores should not remove an explicit file from the result set, got FileCount=%d", response.FileCount)
	}
	if len(response.LintedFiles) != 1 || response.LintedFiles[0] != "ignored.js" {
		t.Fatalf("expected ignored.js in LintedFiles, got %v", response.LintedFiles)
	}
	if len(response.Diagnostics) != 0 {
		t.Fatalf("expected no diagnostics because entry-level ignores leave no matching rules, got %+v", response.Diagnostics)
	}
	if response.RuleCount != 0 {
		t.Fatalf("expected no executed rules, got %d", response.RuleCount)
	}
}

func TestHandleLint_ExplicitFileGloballyIgnoredIsSkipped(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "ignored.js")
	if err := os.WriteFile(target, []byte("debugger;\n"), 0o644); err != nil {
		t.Fatalf("write target: %v", err)
	}

	config := json.RawMessage(`[
		{ "ignores": ["ignored.js"] },
		{ "files": ["**/*.js"], "rules": { "no-debugger": "error" } }
	]`)

	handler := &Handler{}
	response, err := handler.HandleLint(api.LintRequest{
		Config:           config,
		ConfigDirectory:  dir,
		WorkingDirectory: dir,
		Files:            []string{target},
	})
	if err != nil {
		t.Fatalf("HandleLint returned error: %v", err)
	}
	if response.FileCount != 0 {
		t.Fatalf("globally ignored explicit files should be skipped, got FileCount=%d", response.FileCount)
	}
	if len(response.LintedFiles) != 0 {
		t.Fatalf("globally ignored file must not be in LintedFiles, got %v", response.LintedFiles)
	}
	if len(response.Diagnostics) != 0 {
		t.Fatalf("expected no diagnostics for globally ignored file, got %+v", response.Diagnostics)
	}
}

func TestHandleLint_ExplicitFileGitignoredIsSkipped(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "ignored.js")
	if err := os.WriteFile(target, []byte("debugger;\n"), 0o644); err != nil {
		t.Fatalf("write target: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("ignored.js\n"), 0o644); err != nil {
		t.Fatalf("write .gitignore: %v", err)
	}
	config := json.RawMessage(`[
		{ "files": ["**/*.js"], "rules": { "no-debugger": "error" } }
	]`)

	handler := &Handler{}
	response, err := handler.HandleLint(api.LintRequest{
		Config:           config,
		ConfigDirectory:  dir,
		WorkingDirectory: dir,
		Files:            []string{target},
	})
	if err != nil {
		t.Fatalf("HandleLint returned error: %v", err)
	}
	if response.FileCount != 0 {
		t.Fatalf("gitignored explicit files should be skipped, got FileCount=%d", response.FileCount)
	}
	if len(response.LintedFiles) != 0 {
		t.Fatalf("gitignored file must not be in LintedFiles, got %v", response.LintedFiles)
	}
	if len(response.Diagnostics) != 0 {
		t.Fatalf("expected no diagnostics for gitignored file, got %+v", response.Diagnostics)
	}
}

func TestHandleLint_LowLevelResponsePathsRemainRelativeToConfigDirectory(t *testing.T) {
	workingDirectory := t.TempDir()
	configDirectory := filepath.Join(workingDirectory, "config")
	target := filepath.Join(configDirectory, "src", "source.js")
	writeProgramTestFiles(t, configDirectory, map[string]string{
		"src/source.js": "debugger;\n",
	})

	response, err := (&Handler{}).HandleLint(api.LintRequest{
		Config:           json.RawMessage(`[{"rules":{"no-debugger":"error"}}]`),
		ConfigDirectory:  configDirectory,
		WorkingDirectory: workingDirectory,
		Files:            []string{target},
	})
	if err != nil {
		t.Fatalf("HandleLint: %v", err)
	}
	if len(response.Diagnostics) != 1 || response.Diagnostics[0].FilePath != "src/source.js" {
		t.Fatalf("diagnostic paths = %+v, want config-relative source", response.Diagnostics)
	}
	if !reflect.DeepEqual(response.LintedFiles, []string{"src/source.js"}) {
		t.Fatalf("linted files = %v, want config-relative source", response.LintedFiles)
	}
}

func TestHandleLint_LowLevelConfigResolvesBasePathFromConfigDirectory(t *testing.T) {
	dir := t.TempDir()
	inside := filepath.Join(dir, "src", "inside.js")
	outside := filepath.Join(dir, "outside.js")
	writeProgramTestFiles(t, dir, map[string]string{
		"src/inside.js": "debugger;\n",
		"outside.js":    "debugger;\n",
	})

	response, err := (&Handler{}).HandleLint(api.LintRequest{
		Config: json.RawMessage(`[
			{"basePath":"src","files":["*.js"],"rules":{"no-debugger":"error"}}
		]`),
		ConfigDirectory:  dir,
		WorkingDirectory: dir,
		Files:            []string{inside, outside},
	})
	if err != nil {
		t.Fatalf("HandleLint: %v", err)
	}
	if response.FileCount != 2 || len(response.Diagnostics) != 1 || response.Diagnostics[0].FilePath != "src/inside.js" {
		t.Fatalf("basePath scope was not resolved at the config boundary: %+v", response)
	}
}

func TestHandleLint_LowLevelExternalConfigSeparatesAuthoredAndScanRoots(t *testing.T) {
	root := t.TempDir()
	configDirectory := filepath.Join(root, "config")
	physicalWorkingDirectory := filepath.Join(root, "physical-workspace")
	workingDirectory := filepath.Join(root, "workspace-alias")
	for _, directory := range []string{configDirectory, physicalWorkingDirectory} {
		if err := os.MkdirAll(directory, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(physicalWorkingDirectory, workingDirectory); err != nil {
		t.Skipf("working-directory symlink unavailable: %v", err)
	}
	target := filepath.Join(physicalWorkingDirectory, "target.js")
	ignored := filepath.Join(physicalWorkingDirectory, "ignored.js")
	for path, content := range map[string]string{
		filepath.Join(configDirectory, ".gitignore"):  "target.js\n",
		filepath.Join(workingDirectory, ".gitignore"): "ignored.js\n",
		target:  "debugger;\n",
		ignored: "debugger;\n",
	} {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	target = tspath.NormalizePath(osvfs.FS().Realpath(tspath.RootedPathFromAbsolute(target)).AsString())
	ignored = tspath.NormalizePath(osvfs.FS().Realpath(tspath.RootedPathFromAbsolute(ignored)).AsString())

	response, err := (&Handler{}).HandleLint(api.LintRequest{
		Config:           json.RawMessage(`[{"files":["../physical-workspace/*.js"],"rules":{"no-debugger":"error"}}]`),
		ConfigDirectory:  configDirectory,
		WorkingDirectory: workingDirectory,
		Files:            []string{target, ignored},
	})
	if err != nil {
		t.Fatal(err)
	}
	if response.FileCount != 1 || len(response.Diagnostics) != 1 ||
		filepath.Base(response.Diagnostics[0].FilePath) != "target.js" {
		t.Fatalf("external config roots were conflated: %+v", response)
	}
}

func TestHandleLint_OverlayGitignoreIsApplied(t *testing.T) {
	for _, mode := range []string{"direct", "directory alias", "directory alias with external config"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			physical := filepath.Join(root, "workspace")
			if err := os.Mkdir(physical, 0o755); err != nil {
				t.Fatal(err)
			}
			workingDirectory := physical
			if mode != "direct" {
				workingDirectory = filepath.Join(root, "alias")
				if err := os.Symlink(physical, workingDirectory); err != nil {
					t.Skipf("directory symlink unavailable: %v", err)
				}
			}
			configDirectory := workingDirectory
			if mode == "directory alias with external config" {
				configDirectory = filepath.Join(root, "external-config")
				if err := os.Mkdir(configDirectory, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			target := tspath.NormalizePath(filepath.Join(workingDirectory, "source.js"))
			if err := os.WriteFile(target, []byte("debugger;\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			request := api.LintRequest{
				Config: json.RawMessage(`[{"rules":{"no-debugger":"error"}}]`), ConfigDirectory: configDirectory,
				WorkingDirectory: workingDirectory, Files: []string{target},
			}
			response, err := (&Handler{}).HandleLint(request)
			if err != nil || response.FileCount != 1 || len(response.Diagnostics) != 1 {
				t.Fatalf("target without overlay: response=%+v error=%v", response, err)
			}
			request.FileContents = map[string]string{filepath.Join(workingDirectory, ".gitignore"): "source.js\n"}
			response, err = (&Handler{}).HandleLint(request)
			if err != nil {
				t.Fatalf("HandleLint returned error: %v", err)
			}
			if response.FileCount != 0 || len(response.LintedFiles) != 0 || len(response.Diagnostics) != 0 {
				t.Fatalf("overlay .gitignore was not applied: %+v", response)
			}
		})
	}
}

func TestHandleLint_GitignoredParentBlocksNestedNegation(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "ignored", "src", "file.js")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatalf("mkdir target dir: %v", err)
	}
	if err := os.WriteFile(target, []byte("debugger;\n"), 0o644); err != nil {
		t.Fatalf("write target: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("ignored/\n"), 0o644); err != nil {
		t.Fatalf("write root .gitignore: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ignored", ".gitignore"), []byte("!src/file.js\n"), 0o644); err != nil {
		t.Fatalf("write nested .gitignore: %v", err)
	}
	config := json.RawMessage(`[
		{ "files": ["**/*.js"], "rules": { "no-debugger": "error" } }
	]`)

	handler := &Handler{}
	response, err := handler.HandleLint(api.LintRequest{
		Config:           config,
		ConfigDirectory:  dir,
		WorkingDirectory: dir,
		Files:            []string{target},
	})
	if err != nil {
		t.Fatalf("HandleLint returned error: %v", err)
	}
	if response.FileCount != 0 {
		t.Fatalf("parent-gitignored explicit file should stay skipped despite nested negation, got FileCount=%d", response.FileCount)
	}
	if len(response.LintedFiles) != 0 {
		t.Fatalf("parent-gitignored file must not be in LintedFiles, got %v", response.LintedFiles)
	}
	if len(response.Diagnostics) != 0 {
		t.Fatalf("expected no diagnostics for parent-gitignored file, got %+v", response.Diagnostics)
	}
}

func TestHandleLint_ParentGitignoreAppliesAcrossConfigRoot(t *testing.T) {
	dir := t.TempDir()
	appDir := filepath.Join(dir, "packages", "app")
	target := filepath.Join(appDir, "src", "file.js")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatalf("mkdir target dir: %v", err)
	}
	if err := os.WriteFile(target, []byte("debugger;\n"), 0o644); err != nil {
		t.Fatalf("write target: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("packages/\n"), 0o644); err != nil {
		t.Fatalf("write root .gitignore: %v", err)
	}
	if err := os.WriteFile(filepath.Join(appDir, ".gitignore"), []byte("!src/file.js\n"), 0o644); err != nil {
		t.Fatalf("write app .gitignore: %v", err)
	}
	config := json.RawMessage(`[
		{ "files": ["**/*.js"], "rules": { "no-debugger": "error" } }
	]`)

	handler := &Handler{}
	response, err := handler.HandleLint(api.LintRequest{
		Config:           config,
		ConfigDirectory:  appDir,
		WorkingDirectory: appDir,
		Files:            []string{target},
	})
	if err != nil {
		t.Fatalf("HandleLint returned error: %v", err)
	}
	if response.FileCount != 0 || len(response.LintedFiles) != 0 || len(response.Diagnostics) != 0 {
		t.Fatalf("ancestor Git policy must suppress the target: %+v", response)
	}
}

func TestHandleLint_IntermediateParentGitignoreIsNotRead(t *testing.T) {
	dir := t.TempDir()
	appDir := filepath.Join(dir, "packages", "app")
	target := filepath.Join(appDir, "src", "file.js")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatalf("mkdir target dir: %v", err)
	}
	if err := os.WriteFile(target, []byte("debugger;\n"), 0o644); err != nil {
		t.Fatalf("write target: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("packages/\n"), 0o644); err != nil {
		t.Fatalf("write root .gitignore: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "packages", ".gitignore"), []byte("!app/src/file.js\n"), 0o644); err != nil {
		t.Fatalf("write packages .gitignore: %v", err)
	}
	config := json.RawMessage(`[
		{ "files": ["**/*.js"], "rules": { "no-debugger": "error" } }
	]`)

	handler := &Handler{}
	response, err := handler.HandleLint(api.LintRequest{
		Config:           config,
		ConfigDirectory:  appDir,
		WorkingDirectory: appDir,
		Files:            []string{target},
	})
	if err != nil {
		t.Fatalf("HandleLint returned error: %v", err)
	}
	if response.FileCount != 0 || len(response.LintedFiles) != 0 || len(response.Diagnostics) != 0 {
		t.Fatalf("ancestor Git policy must suppress the target: %+v", response)
	}
}

func TestHandleLint_ParentWildcardReadsReachableIntermediateGitignore(t *testing.T) {
	dir := t.TempDir()
	appDir := filepath.Join(dir, "packages", "app")
	target := filepath.Join(appDir, "src", "generated", "file.js")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatalf("mkdir target dir: %v", err)
	}
	if err := os.WriteFile(target, []byte("debugger;\n"), 0o644); err != nil {
		t.Fatalf("write target: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("packages/*\n!packages/app/\n"), 0o644); err != nil {
		t.Fatalf("write root .gitignore: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "packages", ".gitignore"), []byte("app/src/generated/\n"), 0o644); err != nil {
		t.Fatalf("write packages .gitignore: %v", err)
	}
	config := json.RawMessage(`[
		{ "files": ["**/*.js"], "rules": { "no-debugger": "error" } }
	]`)

	handler := &Handler{}
	response, err := handler.HandleLint(api.LintRequest{
		Config:           config,
		ConfigDirectory:  appDir,
		WorkingDirectory: appDir,
		Files:            []string{target},
	})
	if err != nil {
		t.Fatalf("HandleLint returned error: %v", err)
	}
	if response.FileCount != 0 || len(response.LintedFiles) != 0 || len(response.Diagnostics) != 0 {
		t.Fatalf("ancestor Git policy must suppress the target: %+v", response)
	}
}

func TestHandleLint_NoFilesEntryScansDefaultExtensions(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"a.jsx":      "debugger;\n",
		"b.cjs":      "debugger;\n",
		"c.cts":      "debugger;\n",
		"styles.css": "debugger;\n",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}

	config := json.RawMessage(`[{
		"rules": { "no-debugger": "error" }
	}]`)

	handler := &Handler{}
	response, err := handler.HandleLint(api.LintRequest{
		Config:           config,
		ConfigDirectory:  dir,
		WorkingDirectory: dir,
	})
	if err != nil {
		t.Fatalf("HandleLint returned error: %v", err)
	}

	expectedFiles := []string{"a.jsx", "b.cjs", "c.cts"}
	if strings.Join(response.LintedFiles, ",") != strings.Join(expectedFiles, ",") {
		t.Fatalf("expected default lint files %v, got %v", expectedFiles, response.LintedFiles)
	}
	if response.FileCount != len(expectedFiles) {
		t.Fatalf("expected FileCount=%d, got %d", len(expectedFiles), response.FileCount)
	}
	if len(response.Diagnostics) != len(expectedFiles) {
		t.Fatalf("expected one no-debugger diagnostic per default file, got %d: %+v", len(response.Diagnostics), response.Diagnostics)
	}
	for _, diagnostic := range response.Diagnostics {
		if diagnostic.FilePath == "styles.css" {
			t.Fatalf("unsupported css file must not be linted, diagnostics=%+v", response.Diagnostics)
		}
	}
}

func TestHandleLint_NoConfigEnablesNoRules(t *testing.T) {
	fixturesDir, err := filepath.Abs(filepath.Join("..", "..", "..", "packages", "rslint", "fixtures"))
	if err != nil {
		t.Fatalf("resolve fixtures dir: %v", err)
	}

	handler := &Handler{}
	// No Config: the JS side resolves config; an absent config means "no rules"
	// (clean 0-diagnostic return, NOT a crash and NOT auto-discovery). Mirrors
	// ESLint flat-config (a file matched by no config runs no rules).
	response, err := handler.HandleLint(api.LintRequest{
		ConfigDirectory:  fixturesDir,
		WorkingDirectory: fixturesDir,
		Files:            []string{filepath.Join(fixturesDir, "src", "index.ts")},
	})
	if err != nil {
		t.Fatalf("HandleLint returned error: %v", err)
	}
	if len(response.Diagnostics) != 0 {
		t.Fatalf("expected zero diagnostics with no config, got %d", len(response.Diagnostics))
	}
}

func TestHandleLint_FileContentsKeepTypeInfoWhenProgramUsesSymlinkSource(t *testing.T) {
	realDir := t.TempDir()
	linkDir := filepath.Join(filepath.Dir(realDir), filepath.Base(realDir)+"-link")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	defer os.Remove(linkDir)

	srcDir := filepath.Join(realDir, "src")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatalf("mkdir src: %v", err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "a.ts"), []byte("const clean = 1;\n"), 0o644); err != nil {
		t.Fatalf("write source: %v", err)
	}
	if err := os.WriteFile(filepath.Join(realDir, "tsconfig.json"), []byte(`{"include":["src/a.ts"]}`), 0o644); err != nil {
		t.Fatalf("write tsconfig: %v", err)
	}

	config := json.RawMessage(`[{
		"languageOptions": { "parserOptions": { "project": ["./tsconfig.json"] } },
		"plugins": ["@typescript-eslint"],
		"rules": { "@typescript-eslint/no-unsafe-member-access": "error" }
	}]`)
	realTarget := filepath.Join(realDir, "src", "a.ts")

	handler := &Handler{}
	response, err := handler.HandleLint(api.LintRequest{
		Config:                    config,
		ConfigDirectory:           linkDir,
		WorkingDirectory:          linkDir,
		Files:                     []string{realTarget},
		FileContents:              map[string]string{realTarget: "let b: any = 10;\nb.c = 20;\n"},
		IncludeEncodedSourceFiles: true,
	})
	if err != nil {
		t.Fatalf("HandleLint returned error: %v", err)
	}
	if len(response.Diagnostics) != 1 {
		t.Fatalf("expected one type-aware overlay diagnostic, got %d: %+v", len(response.Diagnostics), response.Diagnostics)
	}
	if got := response.Diagnostics[0].RuleName; got != "@typescript-eslint/no-unsafe-member-access" {
		t.Fatalf("expected no-unsafe-member-access diagnostic from typed overlay content, got %q", got)
	}
	expectedPath, err := filepath.Rel(linkDir, realTarget)
	if err != nil {
		t.Fatalf("relative target path: %v", err)
	}
	expectedPath = filepath.ToSlash(expectedPath)
	if len(response.LintedFiles) != 1 || response.LintedFiles[0] != expectedPath {
		t.Fatalf("expected requested target path %q in LintedFiles, got %v", expectedPath, response.LintedFiles)
	}
	if response.Diagnostics[0].FilePath != expectedPath {
		t.Fatalf("expected requested target path %q in diagnostic, got %q", expectedPath, response.Diagnostics[0].FilePath)
	}
	if _, ok := response.EncodedSourceFiles[expectedPath]; !ok {
		t.Fatalf("expected requested target path %q in encoded source files, got keys %v", expectedPath, response.EncodedSourceFiles)
	}
}

func TestHandleLint_FileContentsPreferRequestedAliasAcrossGenerations(t *testing.T) {
	for _, project := range []bool{false, true} {
		for _, symlink := range []bool{false, true} {
			for _, fix := range []bool{false, true} {
				t.Run(fmt.Sprintf("project=%v/symlink=%v/fix=%v", project, symlink, fix), func(t *testing.T) {
					dir := tspath.NormalizePath(osvfs.FS().Realpath(tspath.RootedPathFromAbsolute(t.TempDir())).AsString())
					canonical := tspath.ResolvePath(dir, "real.ts")
					alias := tspath.ResolvePath(dir, "alias.ts")
					dependency := tspath.ResolvePath(dir, "dependency.ts")
					const diskSource = "export const diskValue = 0;\n"
					const buffer = "\uFEFFvar value = 1; debugger;\n"
					writeProgramTestFiles(t, dir, map[string]string{
						"real.ts":       diskSource,
						"tsconfig.json": `{"compilerOptions":{"noLib":true},"files":["alias.ts"]}`,
					})
					if symlink {
						if err := os.Symlink(canonical, alias); err != nil {
							t.Skipf("file symlink unavailable: %v", err)
						}
					}
					config := json.RawMessage(`[{"rules":{"no-var":"error","no-debugger":"error"}}]`)
					if project {
						config = json.RawMessage(`[{"languageOptions":{"parserOptions":{"project":["./tsconfig.json"]}},"rules":{"no-var":"error","no-debugger":"error"}}]`)
					}
					response, err := (&Handler{}).HandleLint(api.LintRequest{
						Config: config, ConfigDirectory: dir, WorkingDirectory: dir,
						Files: []string{alias}, CanonicalFiles: []string{canonical},
						FileContents: map[string]string{
							alias:      buffer,
							canonical:  "export const canonicalBuffer = 2;\n",
							dependency: "debugger;\n",
						},
						Fix: fix, IncludeEncodedSourceFiles: true,
					})
					if err != nil {
						t.Fatal(err)
					}
					wantDiagnostics := 2
					if fix {
						wantDiagnostics = 1
						if got := response.Output["alias.ts"]; got != strings.Replace(buffer, "var value", "let value", 1) || len(response.Output) != 1 {
							t.Fatalf("fix generation lost requested buffer/BOM: %v", response.Output)
						}
					} else if len(response.Output) != 0 {
						t.Fatalf("lint returned fix output: %v", response.Output)
					}
					if response.FileCount != 1 || !reflect.DeepEqual(response.LintedFiles, []string{"alias.ts"}) || len(response.Diagnostics) != wantDiagnostics {
						t.Fatalf("requested buffer was replaced or dependency became a target: %+v", response)
					}
					for _, diagnostic := range response.Diagnostics {
						if diagnostic.FilePath != "alias.ts" || (fix && diagnostic.RuleName != "no-debugger") {
							t.Errorf("unexpected requested-buffer diagnostic: %+v", diagnostic)
						}
					}
					if _, ok := response.EncodedSourceFiles["alias.ts"]; !ok || len(response.EncodedSourceFiles) != 1 {
						t.Fatalf("encoded sources lost caller path: %v", response.EncodedSourceFiles)
					}
					if got, err := os.ReadFile(canonical); err != nil || string(got) != diskSource {
						t.Fatalf("API modified disk source: text=%q error=%v", got, err)
					}
					if _, err := os.Stat(dependency); !os.IsNotExist(err) {
						t.Fatalf("API persisted overlay dependency: %v", err)
					}
				})
			}
		}
	}
}

// An in-memory target outside every tsconfig Program must still run
// non-type-aware rules through the fallback Program.
func TestHandleLint_GapFile_NonTypeAwareRuleRuns(t *testing.T) {
	fixturesDir, err := filepath.Abs(filepath.Join("..", "..", "..", "packages", "rslint", "fixtures"))
	if err != nil {
		t.Fatalf("resolve fixtures dir: %v", err)
	}
	// The tsconfig only covers src/, so a selected file at the fixtures root is
	// bound to the non-project-backed fallback. array-type is a non-type-aware
	// (syntactic) rule, so it must still run there.
	config := json.RawMessage(`[{
		"files": ["**/*.ts"],
		"languageOptions": { "parserOptions": { "project": ["./tsconfig.json"] } },
		"rules": { "@typescript-eslint/array-type": "error" },
		"plugins": ["@typescript-eslint"]
	}]`)
	gapFile := filepath.Join(fixturesDir, "gap-scenario-b.ts")

	handler := &Handler{}
	response, err := handler.HandleLint(api.LintRequest{
		Config:           config,
		ConfigDirectory:  fixturesDir,
		WorkingDirectory: fixturesDir,
		Files:            []string{gapFile},
		FileContents:     map[string]string{gapFile: "let a: Array<string> = [];\n"},
	})
	if err != nil {
		t.Fatalf("HandleLint returned error: %v", err)
	}
	if response.FileCount != 1 {
		t.Fatalf("expected the gap file to be linted (fileCount=1), got %d", response.FileCount)
	}
	if len(response.Diagnostics) != 1 {
		t.Fatalf("expected exactly one diagnostic on the gap file, got %d: %+v", len(response.Diagnostics), response.Diagnostics)
	}
	if got := response.Diagnostics[0].RuleName; got != "@typescript-eslint/array-type" {
		t.Fatalf("expected array-type diagnostic, got rule %q", got)
	}
	if got := response.Diagnostics[0].MessageId; got != "errorStringArray" {
		t.Fatalf("expected messageId errorStringArray, got %q", got)
	}
}

// A type-aware rule on a gap file must be filtered before execution. Running
// it with a nil TypeChecker would crash the process.
func TestHandleLint_GapFile_TypeAwareRuleGatedOff(t *testing.T) {
	fixturesDir, err := filepath.Abs(filepath.Join("..", "..", "..", "packages", "rslint", "fixtures"))
	if err != nil {
		t.Fatalf("resolve fixtures dir: %v", err)
	}
	// array-type (non-type-aware) + no-unsafe-member-access (type-aware) on the
	// SAME gap file. The gate must drop the type-aware rule but keep array-type,
	// so array-type firing proves the file was actually linted — without it, the
	// "no type-aware diagnostic" assertion would also hold if the file were
	// silently not linted at all (a false green this distinguishes against).
	config := json.RawMessage(`[{
		"files": ["**/*.ts"],
		"languageOptions": { "parserOptions": { "project": ["./tsconfig.json"] } },
		"rules": {
			"@typescript-eslint/no-unsafe-member-access": "error",
			"@typescript-eslint/array-type": "error"
		},
		"plugins": ["@typescript-eslint"]
	}]`)
	gapFile := filepath.Join(fixturesDir, "gap-scenario-a.ts")

	handler := &Handler{}
	response, err := handler.HandleLint(api.LintRequest{
		Config:           config,
		ConfigDirectory:  fixturesDir,
		WorkingDirectory: fixturesDir,
		Files:            []string{gapFile},
		FileContents:     map[string]string{gapFile: "let a: Array<string> = [];\nlet b: any = 10;\nb.c = 20;\n"},
	})
	if err != nil {
		t.Fatalf("HandleLint returned error: %v", err)
	}
	sawArrayType := false
	for _, d := range response.Diagnostics {
		if d.RuleName == "@typescript-eslint/no-unsafe-member-access" {
			t.Fatalf("type-aware rule must be gated off the gap file, but it reported: %+v", d)
		}
		if d.RuleName == "@typescript-eslint/array-type" {
			sawArrayType = true
		}
	}
	if !sawArrayType {
		t.Fatal("expected the non-type-aware array-type rule to fire on the gap file: " +
			"its absence would mean the file was never linted, making the " +
			"\"no type-aware diagnostic\" assertion vacuous")
	}
}

func TestHandleLint_MalformedConfigReturnsError(t *testing.T) {
	fixturesDir, err := filepath.Abs(filepath.Join("..", "..", "..", "packages", "rslint", "fixtures"))
	if err != nil {
		t.Fatalf("resolve fixtures dir: %v", err)
	}

	handler := &Handler{}
	// A config that is not a RslintConfigEntry[] must surface as an IPC error,
	// not panic / kill the long-lived --api process.
	_, err = handler.HandleLint(api.LintRequest{
		Config:           json.RawMessage(`{"not":"an array"}`),
		ConfigDirectory:  fixturesDir,
		WorkingDirectory: fixturesDir,
	})
	if err == nil {
		t.Fatal("expected an error for a malformed (non-array) config")
	}
}

func TestHandleLint_RejectsEmptyFilesArrayConfig(t *testing.T) {
	fixturesDir, err := filepath.Abs(filepath.Join("..", "..", "..", "packages", "rslint", "fixtures"))
	if err != nil {
		t.Fatalf("resolve fixtures dir: %v", err)
	}

	handler := &Handler{}
	_, err = handler.HandleLint(api.LintRequest{
		Config:           json.RawMessage(`[{"files":[],"rules":{"no-console":"error"}}]`),
		ConfigDirectory:  fixturesDir,
		WorkingDirectory: fixturesDir,
	})
	if err == nil {
		t.Fatal("expected an error for empty files array")
		return
	}
	if !strings.Contains(err.Error(), `key "files": expected value to be a non-empty array`) {
		t.Fatalf("unexpected error: %v", err)
	}
}

// ④: severity is emitted as a string ("error"/"warning") and counts are split
// by level — errorCount counts only errors, not the total (ESLint semantics).
func TestHandleLint_SeverityStringAndCountBuckets(t *testing.T) {
	fixturesDir, err := filepath.Abs(filepath.Join("..", "..", "..", "packages", "rslint", "fixtures"))
	if err != nil {
		t.Fatalf("resolve fixtures dir: %v", err)
	}
	gapFile := filepath.Join(fixturesDir, "gap-severity.ts")
	const content = "let a: Array<string> = [];\n" // array-type fires exactly once

	run := func(level string) *api.LintResponse {
		config := json.RawMessage(`[{
			"files": ["**/*.ts"],
			"languageOptions": { "parserOptions": { "project": ["./tsconfig.json"] } },
			"rules": { "@typescript-eslint/array-type": "` + level + `" },
			"plugins": ["@typescript-eslint"]
		}]`)
		handler := &Handler{}
		resp, runErr := handler.HandleLint(api.LintRequest{
			Config:           config,
			ConfigDirectory:  fixturesDir,
			WorkingDirectory: fixturesDir,
			Files:            []string{gapFile},
			FileContents:     map[string]string{gapFile: content},
		})
		if runErr != nil {
			t.Fatalf("HandleLint(%s): %v", level, runErr)
		}
		return resp
	}

	errResp := run("error")
	if len(errResp.Diagnostics) != 1 {
		t.Fatalf("error level: expected 1 diagnostic, got %d", len(errResp.Diagnostics))
	}
	if errResp.Diagnostics[0].Severity != "error" {
		t.Fatalf("error level: expected severity \"error\", got %q", errResp.Diagnostics[0].Severity)
	}
	if errResp.ErrorCount != 1 || errResp.WarningCount != 0 {
		t.Fatalf("error level: expected errorCount=1 warningCount=0, got %d/%d", errResp.ErrorCount, errResp.WarningCount)
	}

	warnResp := run("warn")
	if len(warnResp.Diagnostics) != 1 {
		t.Fatalf("warn level: expected 1 diagnostic, got %d", len(warnResp.Diagnostics))
	}
	// rslint's DiagnosticSeverity.String() uses config-level spelling ("warn",
	// not "warning"); the ESLint numeric mapping (1|2) is the new Rslint
	// class's job, not Go's.
	if warnResp.Diagnostics[0].Severity != "warn" {
		t.Fatalf("warn level: expected severity \"warn\", got %q", warnResp.Diagnostics[0].Severity)
	}
	if warnResp.ErrorCount != 0 || warnResp.WarningCount != 1 {
		t.Fatalf("warn level: expected errorCount=0 warningCount=1, got %d/%d", warnResp.ErrorCount, warnResp.WarningCount)
	}
}

// ④: suggestions (optional, user-selected fixes) are converted from the rule
// diagnostic with messageId / message / fixes preserved.
func TestHandleLint_SuggestionsConverted(t *testing.T) {
	fixturesDir, err := filepath.Abs(filepath.Join("..", "..", "..", "packages", "rslint", "fixtures"))
	if err != nil {
		t.Fatalf("resolve fixtures dir: %v", err)
	}
	// no-explicit-any is non-type-aware and emits exactly two suggestions
	// (unknown / never) for a plain `any`.
	config := json.RawMessage(`[{
		"files": ["**/*.ts"],
		"languageOptions": { "parserOptions": { "project": ["./tsconfig.json"] } },
		"rules": { "@typescript-eslint/no-explicit-any": "error" },
		"plugins": ["@typescript-eslint"]
	}]`)
	gapFile := filepath.Join(fixturesDir, "gap-suggestions.ts")

	handler := &Handler{}
	resp, err := handler.HandleLint(api.LintRequest{
		Config:           config,
		ConfigDirectory:  fixturesDir,
		WorkingDirectory: fixturesDir,
		Files:            []string{gapFile},
		FileContents:     map[string]string{gapFile: "let a: any;\n"},
	})
	if err != nil {
		t.Fatalf("HandleLint returned error: %v", err)
	}

	var anyDiag *api.Diagnostic
	for i := range resp.Diagnostics {
		if resp.Diagnostics[i].RuleName == "@typescript-eslint/no-explicit-any" {
			anyDiag = &resp.Diagnostics[i]
			break
		}
	}
	if anyDiag == nil {
		t.Fatalf("expected a no-explicit-any diagnostic, got %+v", resp.Diagnostics)
		return
	}
	if anyDiag.MessageId != "unexpectedAny" {
		t.Fatalf("expected messageId unexpectedAny, got %q", anyDiag.MessageId)
	}
	if len(anyDiag.Suggestions) != 2 {
		t.Fatalf("expected 2 suggestions (unknown/never), got %d: %+v", len(anyDiag.Suggestions), anyDiag.Suggestions)
	}
	if anyDiag.Suggestions[0].MessageId != "suggestUnknown" {
		t.Fatalf("expected suggestion[0] messageId suggestUnknown, got %q", anyDiag.Suggestions[0].MessageId)
	}
	if len(anyDiag.Suggestions[0].Fixes) != 1 || anyDiag.Suggestions[0].Fixes[0].Text != "unknown" {
		t.Fatalf("expected suggestion[0] single fix text \"unknown\", got %+v", anyDiag.Suggestions[0].Fixes)
	}
	if anyDiag.Suggestions[1].MessageId != "suggestNever" {
		t.Fatalf("expected suggestion[1] messageId suggestNever, got %q", anyDiag.Suggestions[1].MessageId)
	}
	if len(anyDiag.Suggestions[1].Fixes) != 1 || anyDiag.Suggestions[1].Fixes[0].Text != "never" {
		t.Fatalf("expected suggestion[1] single fix text \"never\", got %+v", anyDiag.Suggestions[1].Fixes)
	}
}

// F2: pins the suggestion `data` conversion in lint.go.
// no-explicit-any's suggestions carry no data, so use no-restricted-types whose
// suggestion carries {name, replacement}.
func TestHandleLint_SuggestionDataConverted(t *testing.T) {
	fixturesDir, err := filepath.Abs(filepath.Join("..", "..", "..", "packages", "rslint", "fixtures"))
	if err != nil {
		t.Fatalf("resolve fixtures dir: %v", err)
	}
	config := json.RawMessage(`[{
		"files": ["**/*.ts"],
		"languageOptions": { "parserOptions": { "project": ["./tsconfig.json"] } },
		"rules": { "@typescript-eslint/no-restricted-types": ["error", { "types": { "Foo": { "suggest": ["Bar"] } } }] },
		"plugins": ["@typescript-eslint"]
	}]`)
	gapFile := filepath.Join(fixturesDir, "gap-restricted.ts")

	handler := &Handler{}
	resp, err := handler.HandleLint(api.LintRequest{
		Config:           config,
		ConfigDirectory:  fixturesDir,
		WorkingDirectory: fixturesDir,
		Files:            []string{gapFile},
		FileContents:     map[string]string{gapFile: "let x: Foo;\n"},
	})
	if err != nil {
		t.Fatalf("HandleLint returned error: %v", err)
	}
	var diag *api.Diagnostic
	for i := range resp.Diagnostics {
		if resp.Diagnostics[i].RuleName == "@typescript-eslint/no-restricted-types" {
			diag = &resp.Diagnostics[i]
			break
		}
	}
	if diag == nil {
		t.Fatalf("expected a no-restricted-types diagnostic, got %+v", resp.Diagnostics)
		return
	}
	if len(diag.Suggestions) != 1 {
		t.Fatalf("expected 1 suggestion, got %d: %+v", len(diag.Suggestions), diag.Suggestions)
	}
	s := diag.Suggestions[0]
	if s.MessageId != "bannedTypeReplacement" {
		t.Fatalf("expected suggestion messageId bannedTypeReplacement, got %q", s.MessageId)
	}
	if s.Data["name"] != "Foo" || s.Data["replacement"] != "Bar" {
		t.Fatalf("expected suggestion data {name:Foo, replacement:Bar}, got %+v", s.Data)
	}
	if len(s.Fixes) != 1 || s.Fixes[0].Text != "Bar" {
		t.Fatalf("expected suggestion fix text \"Bar\", got %+v", s.Fixes)
	}
}

// ⑥: fix/suggestion ranges are flat UTF-16 offsets, not byte offsets. A CJK
// char before the fix (1 UTF-16 unit but 3 UTF-8 bytes) makes the two diverge.
func TestHandleLint_FixRangeIsUTF16(t *testing.T) {
	fixturesDir, err := filepath.Abs(filepath.Join("..", "..", "..", "packages", "rslint", "fixtures"))
	if err != nil {
		t.Fatalf("resolve fixtures dir: %v", err)
	}
	config := json.RawMessage(`[{
		"files": ["**/*.ts"],
		"languageOptions": { "parserOptions": { "project": ["./tsconfig.json"] } },
		"rules": { "@typescript-eslint/array-type": "error" },
		"plugins": ["@typescript-eslint"]
	}]`)
	gapFile := filepath.Join(fixturesDir, "gap-utf16.ts")

	// "type 名 = Array<string>;" — `Array<string>` begins at UTF-16 offset 9
	// ("type 名 = " is 9 UTF-16 units) but byte offset 11 (名 is 3 bytes).
	handler := &Handler{}
	resp, err := handler.HandleLint(api.LintRequest{
		Config:           config,
		ConfigDirectory:  fixturesDir,
		WorkingDirectory: fixturesDir,
		Files:            []string{gapFile},
		FileContents:     map[string]string{gapFile: "type 名 = Array<string>;\n"},
	})
	if err != nil {
		t.Fatalf("HandleLint returned error: %v", err)
	}
	if len(resp.Diagnostics) != 1 || len(resp.Diagnostics[0].Fixes) != 1 {
		t.Fatalf("expected 1 diagnostic with 1 fix, got %+v", resp.Diagnostics)
	}
	if got := resp.Diagnostics[0].Fixes[0].StartPos; got != 9 {
		t.Fatalf("expected fix StartPos 9 (UTF-16 offset, not byte 11), got %d", got)
	}
}

type apiRequesterFunc func(context.Context, ipc.MessageKind, any) (*ipc.Message, error)

func (f apiRequesterFunc) SendRequest(ctx context.Context, kind ipc.MessageKind, payload any, _ ...ipc.Attachment) (*ipc.Message, error) {
	return f(ctx, kind, payload)
}

type apiAttachmentRequesterFunc func(context.Context, ipc.MessageKind, any, ...ipc.Attachment) (*ipc.Message, error)

func (f apiAttachmentRequesterFunc) SendRequest(ctx context.Context, kind ipc.MessageKind, payload any, attachments ...ipc.Attachment) (*ipc.Message, error) {
	return f(ctx, kind, payload, attachments...)
}

type apiPeerCapabilityRequester struct {
	apiRequesterFunc
	capabilities map[string]struct{}
}

func (requester apiPeerCapabilityRequester) PeerSupportsCapability(capability string) bool {
	_, ok := requester.capabilities[capability]
	return ok
}

func mustAPIConfig(t *testing.T, source string) rslintconfig.RslintConfig {
	t.Helper()
	var config rslintconfig.RslintConfig
	if err := json.Unmarshal([]byte(source), &config); err != nil {
		t.Fatalf("parse test config: %v", err)
	}
	return config
}

func TestHandleLint_ConfigDiscoveryLoadsActivatesAndRoutesNestedOwners(t *testing.T) {
	root := t.TempDir()
	nestedDir := filepath.Join(root, "packages", "app")
	rootConfigPath := filepath.Join(root, "rslint.config.js")
	nestedConfigPath := filepath.Join(nestedDir, "rslint.config.js")
	rootTarget := filepath.Join(root, "src", "root.js")
	nestedTarget := filepath.Join(nestedDir, "src", "app.js")
	writeProgramTestFiles(t, root, map[string]string{
		"rslint.config.js":              "export default [];\n",
		"src/root.js":                   "debugger;\n",
		"packages/app/rslint.config.js": "export default [];\n",
		"packages/app/src/app.js":       "const bad = 1;\n",
	})

	rootEntries := mustAPIConfig(t, `[{"rules":{"no-debugger":"error"}}]`)
	nestedEntries := mustAPIConfig(t, `[{"plugins":["community"],"rules":{"community/check":"error"}}]`)
	var loadRequests []discovery.ConfigLoadBatchRequest
	var activationRequests []discovery.ConfigActivationRequest
	var pluginRequests []linter.EslintPluginLintRequest
	var callKinds []ipc.MessageKind
	loadedIDs := make(map[string]struct{})

	requester := apiRequesterFunc(func(_ context.Context, kind ipc.MessageKind, payload any) (*ipc.Message, error) {
		callKinds = append(callKinds, kind)
		switch kind {
		case api.KindLoadConfigs:
			request, ok := payload.(discovery.ConfigLoadBatchRequest)
			if !ok {
				return nil, fmt.Errorf("unexpected loadConfigs payload %T", payload)
			}
			loadRequests = append(loadRequests, request)
			response := discovery.ConfigLoadBatchResponse{TransactionID: request.TransactionID}
			for _, candidate := range request.Candidates {
				if request.ProtocolVersion != discovery.ConfigDiscoveryProtocolVersion {
					return nil, fmt.Errorf("load protocol version = %d", request.ProtocolVersion)
				}
				if request.LoadMode != discovery.ConfigModuleLoadFresh {
					return nil, fmt.Errorf("API load mode = %q, want fresh", request.LoadMode)
				}
				if !filepath.IsAbs(candidate.ConfigPath) || !filepath.IsAbs(candidate.ConfigDirectory) {
					return nil, fmt.Errorf("candidate paths must be absolute: %+v", candidate)
				}
				loadedIDs[candidate.ID] = struct{}{}
				result := discovery.ConfigLoadResult{
					ID:     candidate.ID,
					Status: "loaded",
				}
				switch filepath.Clean(candidate.ConfigPath) {
				case filepath.Clean(osvfs.FS().Realpath(tspath.RootedPathFromAbsolute(rootConfigPath)).AsString()):
					if filepath.Clean(candidate.ConfigDirectory) != filepath.Clean(root) {
						return nil, fmt.Errorf("root configDirectory = %q, want %q", candidate.ConfigDirectory, root)
					}
					result.Entries = rootEntries
				case filepath.Clean(osvfs.FS().Realpath(tspath.RootedPathFromAbsolute(nestedConfigPath)).AsString()):
					if filepath.Clean(candidate.ConfigDirectory) != filepath.Clean(nestedDir) {
						return nil, fmt.Errorf("nested configDirectory = %q, want %q", candidate.ConfigDirectory, nestedDir)
					}
					result.Entries = nestedEntries
				default:
					return nil, fmt.Errorf("unexpected config candidate %q", candidate.ConfigPath)
				}
				response.Results = append(response.Results, result)
			}
			return ipc.NewMessage(ipc.KindResponse, 1, response)

		case api.KindActivateConfigs:
			request, ok := payload.(discovery.ConfigActivationRequest)
			if !ok {
				return nil, fmt.Errorf("unexpected activateConfigs payload %T", payload)
			}
			activationRequests = append(activationRequests, request)
			if request.ProtocolVersion != discovery.ConfigDiscoveryProtocolVersion {
				return nil, fmt.Errorf("activation protocol version = %d", request.ProtocolVersion)
			}
			if len(request.EffectiveConfigIDs) != len(loadedIDs) {
				return nil, fmt.Errorf("effective IDs = %v, loaded IDs = %v", request.EffectiveConfigIDs, loadedIDs)
			}
			for _, id := range request.EffectiveConfigIDs {
				if _, ok := loadedIDs[id]; !ok {
					return nil, fmt.Errorf("activation contains unknown candidate ID %q", id)
				}
			}
			return ipc.NewMessage(ipc.KindResponse, 1, discovery.ConfigActivationResponse{
				TransactionID: request.TransactionID,
				EslintPluginEntries: []rslintconfig.EslintPluginEntry{{
					Prefix:    "community",
					RuleNames: []string{"check"},
				}},
			})

		case api.KindPluginLint:
			request, ok := payload.(linter.EslintPluginLintRequest)
			if !ok {
				return nil, fmt.Errorf("unexpected pluginLint payload %T", payload)
			}
			pluginRequests = append(pluginRequests, request)
			if len(request.Files) != 1 {
				return nil, fmt.Errorf("plugin files = %d, want 1", len(request.Files))
			}
			file := request.Files[0]
			if !filepath.IsAbs(file.ConfigKey) || filepath.Clean(file.ConfigKey) != filepath.Clean(nestedDir) {
				return nil, fmt.Errorf("plugin configKey = %q, want absolute owner %q", file.ConfigKey, nestedDir)
			}
			if filepath.Clean(file.Path) != filepath.Clean(nestedTarget) {
				return nil, fmt.Errorf("plugin file = %q, want nested target %q", file.Path, nestedTarget)
			}
			return ipc.NewMessage(ipc.KindResponse, 1, linter.EslintPluginLintResult{
				Results: []linter.EslintPluginFileResult{{
					FilePath: file.Path,
					Diagnostics: []linter.EslintPluginDiagnostic{{
						RuleName:  "community/check",
						MessageId: "found",
						Message:   "community check",
						StartPos:  0,
						EndPos:    5,
					}},
				}},
			})

		default:
			return nil, fmt.Errorf("unexpected reverse request kind %q", kind)
		}
	})

	response, err := (&Handler{}).HandleLintWithContext(context.Background(), api.LintRequest{
		Files:            []string{rootTarget, nestedTarget},
		WorkingDirectory: root,
		ConfigDiscovery:  &api.ConfigDiscoveryRequest{},
	}, requester)
	if err != nil {
		t.Fatalf("HandleLintWithContext: %v", err)
	}
	if len(loadRequests) == 0 {
		t.Fatal("config discovery did not issue loadConfigs")
	}
	if len(activationRequests) != 1 {
		t.Fatalf("activateConfigs calls = %d, want 1", len(activationRequests))
	}
	if len(pluginRequests) != 1 {
		t.Fatalf("pluginLint calls = %d, want 1", len(pluginRequests))
	}
	if len(callKinds) < 3 || callKinds[len(callKinds)-2] != api.KindActivateConfigs || callKinds[len(callKinds)-1] != api.KindPluginLint {
		t.Fatalf("reverse request order = %v, want load... activate pluginLint", callKinds)
	}
	if response.FileCount != 2 {
		t.Fatalf("FileCount = %d, want 2 (%v)", response.FileCount, response.LintedFiles)
	}
	diagnosticRules := make(map[string]string, len(response.Diagnostics))
	for _, diagnostic := range response.Diagnostics {
		diagnosticRules[filepath.ToSlash(diagnostic.FilePath)] = diagnostic.RuleName
	}
	if diagnosticRules["src/root.js"] != "no-debugger" {
		t.Fatalf("root target did not use root owner config: %+v", response.Diagnostics)
	}
	if diagnosticRules["packages/app/src/app.js"] != "community/check" {
		t.Fatalf("nested target did not use nested owner config: %+v", response.Diagnostics)
	}
}

func TestHandleLint_ConfigDiscoveryRequiresPluginCapabilityOnlyWhenDiscovered(t *testing.T) {
	tests := []struct {
		name        string
		entries     rslintconfig.RslintConfig
		plugins     []rslintconfig.EslintPluginEntry
		wantCapErr  bool
		wantFileCnt int
	}{
		{
			name:        "native config does not require plugin capability",
			entries:     mustAPIConfig(t, `[{"rules":{"no-debugger":"error"}}]`),
			wantFileCnt: 1,
		},
		{
			name:       "object plugin requires plugin capability",
			entries:    mustAPIConfig(t, `[{"plugins":["community"],"rules":{"community/check":"error"}}]`),
			plugins:    []rslintconfig.EslintPluginEntry{{Prefix: "community", RuleNames: []string{"check"}}},
			wantCapErr: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			target := filepath.Join(root, "src", "input.js")
			writeProgramTestFiles(t, root, map[string]string{
				"rslint.config.js": "export default [];\n",
				"src/input.js":     "debugger;\n",
			})

			var pluginLintCalls atomic.Int32
			requester := apiPeerCapabilityRequester{
				capabilities: map[string]struct{}{
					api.CapabilityReverseConfigLoad: {},
				},
			}
			requester.apiRequesterFunc = func(_ context.Context, kind ipc.MessageKind, payload any) (*ipc.Message, error) {
				switch kind {
				case api.KindLoadConfigs:
					request := payload.(discovery.ConfigLoadBatchRequest)
					results := make([]discovery.ConfigLoadResult, 0, len(request.Candidates))
					for _, candidate := range request.Candidates {
						results = append(results, discovery.ConfigLoadResult{
							ID:      candidate.ID,
							Status:  "loaded",
							Entries: test.entries,
						})
					}
					return ipc.NewMessage(ipc.KindResponse, 1, discovery.ConfigLoadBatchResponse{
						TransactionID: request.TransactionID,
						Results:       results,
					})
				case api.KindActivateConfigs:
					request := payload.(discovery.ConfigActivationRequest)
					return ipc.NewMessage(ipc.KindResponse, 1, discovery.ConfigActivationResponse{
						TransactionID:       request.TransactionID,
						EslintPluginEntries: test.plugins,
					})
				case api.KindPluginLint:
					pluginLintCalls.Add(1)
					return nil, errors.New("pluginLint must not be reached without its capability")
				default:
					return nil, fmt.Errorf("unexpected reverse request kind %q", kind)
				}
			}

			response, err := (&Handler{}).HandleLintWithContext(context.Background(), api.LintRequest{
				Files:            []string{target},
				WorkingDirectory: root,
				ConfigDiscovery:  &api.ConfigDiscoveryRequest{},
			}, requester)
			if test.wantCapErr {
				if err == nil || !strings.Contains(err.Error(), "does not advertise reversePluginLint capability required by discovered ESLint plugins") {
					t.Fatalf("error = %v, want discovered-plugin capability error", err)
				}
			} else {
				if err != nil {
					t.Fatalf("native-only discovery unexpectedly required pluginLint: %v", err)
				}
				if response == nil || response.FileCount != test.wantFileCnt {
					t.Fatalf("response = %+v, want fileCount %d", response, test.wantFileCnt)
				}
			}
			if calls := pluginLintCalls.Load(); calls != 0 {
				t.Fatalf("pluginLint calls = %d, want 0", calls)
			}
		})
	}
}

func TestHandleLint_ConfigDiscoveryDirectoriesOnlyLoadTargetAncestorBranches(t *testing.T) {
	root := t.TempDir()
	rootConfigPath := filepath.Join(root, "rslint.config.js")
	unrelatedConfigPath := filepath.Join(root, "src", "deep", "rslint.config.js")
	target := filepath.Join(root, "src", "index.js")
	writeProgramTestFiles(t, root, map[string]string{
		"rslint.config.js":          "export default [];\n",
		"src/index.js":              "debugger;\n",
		"src/deep/rslint.config.js": "export default [];\n",
	})

	rootEntries := mustAPIConfig(t, `[{"rules":{"no-debugger":"error"}}]`)
	var requestedPaths []string
	requester := apiRequesterFunc(func(_ context.Context, kind ipc.MessageKind, payload any) (*ipc.Message, error) {
		switch kind {
		case api.KindLoadConfigs:
			request, ok := payload.(discovery.ConfigLoadBatchRequest)
			if !ok {
				return nil, fmt.Errorf("unexpected loadConfigs payload %T", payload)
			}
			response := discovery.ConfigLoadBatchResponse{TransactionID: request.TransactionID}
			for _, candidate := range request.Candidates {
				requestedPaths = append(requestedPaths, filepath.Clean(candidate.ConfigPath))
				if filepath.Clean(candidate.ConfigPath) == filepath.Clean(osvfs.FS().Realpath(tspath.RootedPathFromAbsolute(unrelatedConfigPath)).AsString()) {
					return nil, fmt.Errorf("unrelated config was evaluated: %q", candidate.ConfigPath)
				}
				if filepath.Clean(candidate.ConfigPath) != filepath.Clean(osvfs.FS().Realpath(tspath.RootedPathFromAbsolute(rootConfigPath)).AsString()) {
					return nil, fmt.Errorf("unexpected config candidate %q", candidate.ConfigPath)
				}
				response.Results = append(response.Results, discovery.ConfigLoadResult{
					ID:      candidate.ID,
					Status:  "loaded",
					Entries: rootEntries,
				})
			}
			return ipc.NewMessage(ipc.KindResponse, 1, response)
		case api.KindActivateConfigs:
			request, ok := payload.(discovery.ConfigActivationRequest)
			if !ok {
				return nil, fmt.Errorf("unexpected activateConfigs payload %T", payload)
			}
			return ipc.NewMessage(ipc.KindResponse, 1, discovery.ConfigActivationResponse{
				TransactionID: request.TransactionID,
			})
		default:
			return nil, fmt.Errorf("unexpected reverse request kind %q", kind)
		}
	})

	response, err := (&Handler{}).HandleLintWithContext(context.Background(), api.LintRequest{
		Files:            []string{target},
		WorkingDirectory: root,
		ConfigDiscovery: &api.ConfigDiscoveryRequest{
			Directories:   []string{root},
			ExplicitFiles: []bool{false},
		},
	}, requester)
	if err != nil {
		t.Fatalf("HandleLintWithContext: %v", err)
	}
	if !reflect.DeepEqual(requestedPaths, []string{filepath.Clean(osvfs.FS().Realpath(tspath.RootedPathFromAbsolute(rootConfigPath)).AsString())}) {
		t.Fatalf("requested config paths = %v, want only root", requestedPaths)
	}
	if response.FileCount != 1 || len(response.Diagnostics) != 1 || response.Diagnostics[0].RuleName != "no-debugger" {
		t.Fatalf("unexpected target response: %+v", response)
	}
	requestedPaths = nil
	response, err = (&Handler{}).HandleLintWithContext(context.Background(), api.LintRequest{
		Files:            []string{},
		WorkingDirectory: root,
		ConfigDiscovery:  &api.ConfigDiscoveryRequest{Directories: []string{root}},
	}, requester)
	if err != nil {
		t.Fatalf("empty expanded set: %v", err)
	}
	if len(requestedPaths) != 0 || response.FileCount != 0 || len(response.Diagnostics) != 0 {
		t.Fatalf("empty expanded set triggered discovery or lint: configs=%v, response=%+v", requestedPaths, response)
	}
}

func TestHandleLint_ConfigDiscoveryExpandedFilesKeepTheirScanEntries(t *testing.T) {
	root := tspath.NormalizePath(t.TempDir())
	writeProgramTestFiles(t, root, map[string]string{
		".git/HEAD":                "ref: refs/heads/main\n",
		".gitignore":               "nested/\n",
		"rslint.config.js":         "export default [];\n",
		"control.js":               "debugger;\n",
		"nested/.git/HEAD":         "ref: refs/heads/main\n",
		"nested/selected/keep.js":  "debugger;\n",
		"nested/selected/other.js": "debugger;\n",
	})
	entries := mustAPIConfig(t, `[{"rules":{"no-debugger":"error"}}]`)
	requester := apiRequesterFunc(func(_ context.Context, kind ipc.MessageKind, payload any) (*ipc.Message, error) {
		switch kind {
		case api.KindLoadConfigs:
			request := payload.(discovery.ConfigLoadBatchRequest)
			response := discovery.ConfigLoadBatchResponse{TransactionID: request.TransactionID}
			for _, candidate := range request.Candidates {
				response.Results = append(response.Results, discovery.ConfigLoadResult{
					ID: candidate.ID, Status: "loaded", Entries: entries,
				})
			}
			return ipc.NewMessage(ipc.KindResponse, 1, response)
		case api.KindActivateConfigs:
			request := payload.(discovery.ConfigActivationRequest)
			return ipc.NewMessage(ipc.KindResponse, 1, discovery.ConfigActivationResponse{TransactionID: request.TransactionID})
		default:
			return nil, fmt.Errorf("unexpected reverse request %q", kind)
		}
	})
	for _, mode := range []string{"automatic", "explicit", "inline"} {
		for _, test := range []struct {
			name     string
			scans    [][]string
			explicit []bool
		}{
			{name: "raw patterns"},
			{name: "outer then inner", scans: [][]string{{"."}, {"."}, {"nested/selected", "./nested/selected"}, {}}},
			{name: "inner then outer", scans: [][]string{{"."}, {"nested/selected"}, {"."}, {"."}}},
			{name: "scan then literal", scans: [][]string{{"."}, {"."}, nil, {"."}}},
			{name: "literal then scan", scans: [][]string{{"."}, nil, {"."}, {"."}}},
			{name: "scan then literal flags", explicit: []bool{false, false, true, false}},
			{name: "literal then scan flags", explicit: []bool{false, true, false, false}},
		} {
			if mode == "inline" && test.explicit != nil {
				continue // This metadata belongs to ConfigDiscovery requests.
			}
			t.Run(mode+"/"+test.name, func(t *testing.T) {
				configDiscovery := &api.ConfigDiscoveryRequest{}
				if mode == "explicit" {
					configDiscovery.ExplicitConfigPath = tspath.ResolvePath(root, "rslint.config.js")
				}
				request := api.LintRequest{
					WorkingDirectory: root,
					ConfigDiscovery:  configDiscovery,
				}
				if test.scans == nil && test.explicit == nil {
					request.Patterns = []string{"**/{control,keep,other}.js", "nested/selected/keep.*"}
				} else {
					request.Files = []string{"control.js", "nested/selected/keep.js", tspath.ResolvePath(root, "nested/selected/keep.js"), "nested/selected/other.js"}
					request.FileScanDirectories = test.scans
					if test.explicit != nil {
						configDiscovery.Directories = []string{root}
						configDiscovery.ExplicitFiles = test.explicit
					}
				}
				if mode == "inline" {
					request.ConfigDiscovery = nil
					request.Config = json.RawMessage(`[{"rules":{"no-debugger":"error"}}]`)
					request.ConfigDirectory = root
				}
				response, err := (&Handler{}).HandleLintWithContext(context.Background(), request, requester)
				if err != nil {
					t.Fatal(err)
				}
				var files []string
				for _, diagnostic := range response.Diagnostics {
					files = append(files, diagnostic.FilePath)
				}
				slices.Sort(files)
				if response.FileCount != 2 || !reflect.DeepEqual(files, []string{"control.js", "nested/selected/keep.js"}) {
					t.Fatalf("expanded files borrowed another input's scan entry: %+v", response)
				}
			})
		}
	}
}

func TestHandleLint_ConfigDiscoveryConfigNegationOverridesGitignore(t *testing.T) {
	root := t.TempDir()
	configPath := filepath.Join(root, "rslint.config.js")
	foo := filepath.Join(root, "foo.js")
	bar := filepath.Join(root, "bar.js")
	writeProgramTestFiles(t, root, map[string]string{
		"rslint.config.js": "export default [];\n",
		".gitignore":       "foo.js\nbar.js\n",
		"foo.js":           "debugger;\n",
		"bar.js":           "debugger;\n",
	})
	entries := mustAPIConfig(t, `[{"ignores":["!foo.js"]},{"rules":{"no-debugger":"error"}}]`)
	requester := apiRequesterFunc(func(_ context.Context, kind ipc.MessageKind, payload any) (*ipc.Message, error) {
		switch kind {
		case api.KindLoadConfigs:
			request := payload.(discovery.ConfigLoadBatchRequest)
			response := discovery.ConfigLoadBatchResponse{TransactionID: request.TransactionID}
			for _, candidate := range request.Candidates {
				if filepath.Clean(candidate.ConfigPath) != filepath.Clean(osvfs.FS().Realpath(tspath.RootedPathFromAbsolute(configPath)).AsString()) {
					return nil, fmt.Errorf("unexpected config candidate %q", candidate.ConfigPath)
				}
				response.Results = append(response.Results, discovery.ConfigLoadResult{
					ID:      candidate.ID,
					Status:  "loaded",
					Entries: entries,
				})
			}
			return ipc.NewMessage(ipc.KindResponse, 1, response)
		case api.KindActivateConfigs:
			request := payload.(discovery.ConfigActivationRequest)
			return ipc.NewMessage(ipc.KindResponse, 1, discovery.ConfigActivationResponse{
				TransactionID: request.TransactionID,
			})
		default:
			return nil, fmt.Errorf("unexpected reverse request kind %q", kind)
		}
	})

	run := func(files []string) *api.LintResponse {
		t.Helper()
		response, err := (&Handler{}).HandleLintWithContext(context.Background(), api.LintRequest{
			Files:            files,
			WorkingDirectory: root,
			ConfigDiscovery: &api.ConfigDiscoveryRequest{
				Directories:   []string{root},
				ExplicitFiles: make([]bool, len(files)),
			},
		}, requester)
		if err != nil {
			t.Fatalf("HandleLintWithContext(%v): %v", files, err)
		}
		return response
	}

	fooOnly := run([]string{foo})
	if fooOnly.FileCount != 1 || len(fooOnly.Diagnostics) != 1 || fooOnly.Diagnostics[0].FilePath != "foo.js" {
		t.Fatalf("config negation did not restore gitignored foo: %+v", fooOnly)
	}
	withBar := run([]string{foo, bar})
	if withBar.FileCount != 1 || len(withBar.Diagnostics) != 1 ||
		withBar.Diagnostics[0].FilePath != "foo.js" || withBar.Diagnostics[0].RuleName != "no-debugger" {
		t.Fatalf("config negation restored the wrong gitignored target: %+v", withBar)
	}
}

func TestHandleLint_ConfigDiscoveryOverrideNegationReopensGitHiddenConfig(t *testing.T) {
	root := t.TempDir()
	ignoredDir := filepath.Join(root, "ignored")
	rootConfigPath := filepath.Join(root, "rslint.config.js")
	nestedConfigPath := filepath.Join(ignoredDir, "rslint.config.js")
	target := filepath.Join(ignoredDir, "index.js")
	writeProgramTestFiles(t, root, map[string]string{
		"rslint.config.js":         "export default [];\n",
		".gitignore":               "ignored/\n",
		"ignored/rslint.config.js": "export default [];\n",
		"ignored/index.js":         "debugger;\n",
	})

	rootEntries := mustAPIConfig(t, `[{"rules":{"no-console":"error"}}]`)
	nestedEntries := mustAPIConfig(t, `[{"rules":{"no-debugger":"error"}}]`)
	var requestedPaths []string
	requester := apiRequesterFunc(func(_ context.Context, kind ipc.MessageKind, payload any) (*ipc.Message, error) {
		switch kind {
		case api.KindLoadConfigs:
			request := payload.(discovery.ConfigLoadBatchRequest)
			response := discovery.ConfigLoadBatchResponse{TransactionID: request.TransactionID}
			for _, candidate := range request.Candidates {
				requestedPaths = append(requestedPaths, filepath.Clean(candidate.ConfigPath))
				result := discovery.ConfigLoadResult{
					ID:     candidate.ID,
					Status: "loaded",
				}
				switch filepath.Clean(candidate.ConfigPath) {
				case filepath.Clean(osvfs.FS().Realpath(tspath.RootedPathFromAbsolute(rootConfigPath)).AsString()):
					result.Entries = rootEntries
				case filepath.Clean(osvfs.FS().Realpath(tspath.RootedPathFromAbsolute(nestedConfigPath)).AsString()):
					result.Entries = nestedEntries
				default:
					return nil, fmt.Errorf("unexpected config candidate %q", candidate.ConfigPath)
				}
				response.Results = append(response.Results, result)
			}
			return ipc.NewMessage(ipc.KindResponse, 1, response)
		case api.KindActivateConfigs:
			request := payload.(discovery.ConfigActivationRequest)
			return ipc.NewMessage(ipc.KindResponse, 1, discovery.ConfigActivationResponse{
				TransactionID: request.TransactionID,
			})
		default:
			return nil, fmt.Errorf("unexpected reverse request kind %q", kind)
		}
	})

	response, err := (&Handler{}).HandleLintWithContext(context.Background(), api.LintRequest{
		Files:            []string{target},
		WorkingDirectory: root,
		ConfigDiscovery: &api.ConfigDiscoveryRequest{
			Directories:    []string{root},
			ExplicitFiles:  []bool{false},
			OverrideConfig: json.RawMessage(`[{"ignores":["!ignored/**"]}]`),
		},
	}, requester)
	if err != nil {
		t.Fatalf("HandleLintWithContext: %v", err)
	}
	wantRequestedPaths := []string{
		filepath.Clean(osvfs.FS().Realpath(tspath.RootedPathFromAbsolute(rootConfigPath)).AsString()),
		filepath.Clean(osvfs.FS().Realpath(tspath.RootedPathFromAbsolute(nestedConfigPath)).AsString()),
	}
	if !reflect.DeepEqual(requestedPaths, wantRequestedPaths) {
		t.Fatalf("requested config paths = %v, want %v", requestedPaths, wantRequestedPaths)
	}
	if response.FileCount != 1 || len(response.Diagnostics) != 1 ||
		response.Diagnostics[0].FilePath != filepath.ToSlash(filepath.Join("ignored", "index.js")) ||
		response.Diagnostics[0].RuleName != "no-debugger" {
		t.Fatalf("override negation did not restore the nested config owner: %+v", response)
	}
}

func TestHandleLint_ConfigDiscoveryExplicitOnlyOwnerDoesNotBlockParentGitignore(t *testing.T) {
	root := t.TempDir()
	ignoredDir := filepath.Join(root, "ignored")
	rootConfigPath := filepath.Join(root, "rslint.config.js")
	nestedConfigPath := filepath.Join(ignoredDir, "rslint.config.js")
	explicitTarget := filepath.Join(ignoredDir, "explicit.js")
	automaticTarget := filepath.Join(ignoredDir, "automatic.js")
	writeProgramTestFiles(t, root, map[string]string{
		"rslint.config.js":         "export default [];\n",
		"ignored/rslint.config.js": "export default [];\n",
		"ignored/.gitignore":       "automatic.js\n",
		"ignored/explicit.js":      "debugger;\nconsole.log('explicit');\n",
		"ignored/automatic.js":     "debugger;\nconsole.log('automatic');\n",
	})

	rootEntries := mustAPIConfig(t, `[{"ignores":["ignored/rslint.config.js"]},{"rules":{"no-console":"error"}}]`)
	nestedEntries := mustAPIConfig(t, `[{"rules":{"no-debugger":"error"}}]`)
	loadedIDs := make(map[string]map[string]struct{})
	requester := apiRequesterFunc(func(_ context.Context, kind ipc.MessageKind, payload any) (*ipc.Message, error) {
		switch kind {
		case api.KindLoadConfigs:
			request := payload.(discovery.ConfigLoadBatchRequest)
			transactionIDs := loadedIDs[request.TransactionID]
			if transactionIDs == nil {
				transactionIDs = make(map[string]struct{})
				loadedIDs[request.TransactionID] = transactionIDs
			}
			response := discovery.ConfigLoadBatchResponse{TransactionID: request.TransactionID}
			for _, candidate := range request.Candidates {
				transactionIDs[candidate.ID] = struct{}{}
				result := discovery.ConfigLoadResult{
					ID:     candidate.ID,
					Status: "loaded",
				}
				switch filepath.Clean(candidate.ConfigPath) {
				case filepath.Clean(osvfs.FS().Realpath(tspath.RootedPathFromAbsolute(rootConfigPath)).AsString()):
					result.Entries = rootEntries
				case filepath.Clean(osvfs.FS().Realpath(tspath.RootedPathFromAbsolute(nestedConfigPath)).AsString()):
					result.Entries = nestedEntries
				default:
					return nil, fmt.Errorf("unexpected config candidate %q", candidate.ConfigPath)
				}
				response.Results = append(response.Results, result)
			}
			return ipc.NewMessage(ipc.KindResponse, 1, response)
		case api.KindActivateConfigs:
			request := payload.(discovery.ConfigActivationRequest)
			transactionIDs := loadedIDs[request.TransactionID]
			if len(request.EffectiveConfigIDs) != len(transactionIDs) {
				return nil, fmt.Errorf("effective IDs = %v, loaded IDs = %v", request.EffectiveConfigIDs, transactionIDs)
			}
			return ipc.NewMessage(ipc.KindResponse, 1, discovery.ConfigActivationResponse{
				TransactionID: request.TransactionID,
			})
		default:
			return nil, fmt.Errorf("unexpected reverse request kind %q", kind)
		}
	})

	run := func(files []string, explicitFiles []bool) *api.LintResponse {
		t.Helper()
		response, err := (&Handler{}).HandleLintWithContext(context.Background(), api.LintRequest{
			Files:            files,
			WorkingDirectory: root,
			ConfigDiscovery: &api.ConfigDiscoveryRequest{
				Directories:   []string{ignoredDir},
				ExplicitFiles: explicitFiles,
			},
		}, requester)
		if err != nil {
			t.Fatalf("HandleLintWithContext: %v", err)
		}
		return response
	}

	automaticOnly := run([]string{automaticTarget}, []bool{false})
	if automaticOnly.FileCount != 0 || len(automaticOnly.Diagnostics) != 0 {
		t.Fatalf("parent-owned automatic target ignored by nested .gitignore was linted: %+v", automaticOnly)
	}

	response := run(
		[]string{explicitTarget, automaticTarget},
		[]bool{true, false},
	)
	if response.FileCount != 1 || len(response.Diagnostics) != 1 {
		t.Fatalf("adding a literal changed the automatic target's ignore result: %+v", response)
	}
	if response.Diagnostics[0].FilePath != "ignored/explicit.js" || response.Diagnostics[0].RuleName != "no-debugger" {
		t.Fatalf("explicit target did not retain nested owner: %+v", response.Diagnostics)
	}
}

func TestHandleLint_ExplicitConfigUsesEachTargetGitignore(t *testing.T) {
	workingDirectory := t.TempDir()
	targetDirectory := t.TempDir()
	configPath := filepath.Join(workingDirectory, "custom.config.mjs")
	targetPath := filepath.Join(targetDirectory, "outside.js")
	insideIgnoredPath := filepath.Join(workingDirectory, "src/ignored.js")
	writeProgramTestFiles(t, workingDirectory, map[string]string{
		"custom.config.mjs": "export default [];\n",
		".gitignore":        "src/ignored.js\n",
		"src/ignored.js":    "debugger;\n",
	})
	if err := os.WriteFile(targetPath, []byte("debugger;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(targetDirectory, ".gitignore"), []byte("outside.js\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	requester := apiRequesterFunc(func(_ context.Context, kind ipc.MessageKind, payload any) (*ipc.Message, error) {
		switch kind {
		case api.KindLoadConfigs:
			request := payload.(discovery.ConfigLoadBatchRequest)
			if len(request.Candidates) != 1 || filepath.Clean(request.Candidates[0].ConfigPath) != filepath.Clean(osvfs.FS().Realpath(tspath.RootedPathFromAbsolute(configPath)).AsString()) {
				return nil, fmt.Errorf("unexpected explicit candidates: %+v", request.Candidates)
			}
			return ipc.NewMessage(ipc.KindResponse, 1, discovery.ConfigLoadBatchResponse{
				TransactionID: request.TransactionID,
				Results: []discovery.ConfigLoadResult{{
					ID:      request.Candidates[0].ID,
					Status:  "loaded",
					Entries: mustAPIConfig(t, `[{"rules":{"no-debugger":"error"}}]`),
				}},
			})
		case api.KindActivateConfigs:
			request := payload.(discovery.ConfigActivationRequest)
			return ipc.NewMessage(ipc.KindResponse, 1, discovery.ConfigActivationResponse{TransactionID: request.TransactionID})
		default:
			return nil, fmt.Errorf("unexpected reverse request kind %q", kind)
		}
	})

	response, err := (&Handler{}).HandleLintWithContext(context.Background(), api.LintRequest{
		Files:            []string{targetPath, insideIgnoredPath},
		WorkingDirectory: workingDirectory,
		ConfigDiscovery: &api.ConfigDiscoveryRequest{
			ExplicitConfigPath: configPath,
			ExplicitFiles:      []bool{true, true},
		},
	}, requester)
	if err != nil {
		t.Fatalf("HandleLintWithContext: %v", err)
	}
	if response.FileCount != 0 || len(response.Diagnostics) != 0 {
		t.Fatalf("explicit config must apply the target tree's Git policy even outside cwd: %+v", response)
	}
}

func TestHandleLint_ExplicitExternalConfigUsesWorkingDirectoryResponsePaths(t *testing.T) {
	root := t.TempDir()
	configDirectory := filepath.Join(root, "configuration")
	workingDirectory := filepath.Join(root, "workspace", "deep")
	configPath := filepath.Join(configDirectory, "custom.config.mjs")
	targetPath := filepath.Join(workingDirectory, "src", "index.js")
	writeProgramTestFiles(t, root, map[string]string{
		"configuration/custom.config.mjs": "export default [];\n",
		"workspace/deep/src/index.js":     "debugger;\n",
	})

	requester := apiRequesterFunc(func(_ context.Context, kind ipc.MessageKind, payload any) (*ipc.Message, error) {
		switch kind {
		case api.KindLoadConfigs:
			request := payload.(discovery.ConfigLoadBatchRequest)
			if len(request.Candidates) != 1 || filepath.Clean(request.Candidates[0].ConfigDirectory) != filepath.Clean(configDirectory) {
				return nil, fmt.Errorf("unexpected explicit candidate: %+v", request.Candidates)
			}
			return ipc.NewMessage(ipc.KindResponse, 1, discovery.ConfigLoadBatchResponse{
				TransactionID: request.TransactionID,
				Results: []discovery.ConfigLoadResult{{
					ID:      request.Candidates[0].ID,
					Status:  "loaded",
					Entries: mustAPIConfig(t, `[{"files":["../workspace/deep/src/*.js"],"rules":{"no-debugger":"error"}}]`),
				}},
			})
		case api.KindActivateConfigs:
			request := payload.(discovery.ConfigActivationRequest)
			return ipc.NewMessage(ipc.KindResponse, 1, discovery.ConfigActivationResponse{TransactionID: request.TransactionID})
		default:
			return nil, fmt.Errorf("unexpected reverse request kind %q", kind)
		}
	})

	response, err := (&Handler{}).HandleLintWithContext(context.Background(), api.LintRequest{
		Files:            []string{targetPath},
		WorkingDirectory: workingDirectory,
		ConfigDiscovery: &api.ConfigDiscoveryRequest{
			ExplicitConfigPath: configPath,
			ExplicitFiles:      []bool{true},
		},
	}, requester)
	if err != nil {
		t.Fatalf("HandleLintWithContext: %v", err)
	}
	wantPath := tspath.NormalizePath(filepath.Join("src", "index.js"))
	if len(response.Diagnostics) != 1 || response.Diagnostics[0].FilePath != wantPath {
		t.Fatalf("diagnostic paths = %+v, want working-directory-relative %q", response.Diagnostics, wantPath)
	}
	if !reflect.DeepEqual(response.LintedFiles, []string{wantPath}) {
		t.Fatalf("linted files = %v, want working-directory-relative %q", response.LintedFiles, wantPath)
	}
}

func TestHandleLint_ConfigAndConfigDiscoveryAreMutuallyExclusive(t *testing.T) {
	var reverseCalls atomic.Int32
	requester := apiRequesterFunc(func(context.Context, ipc.MessageKind, any) (*ipc.Message, error) {
		reverseCalls.Add(1)
		return nil, errors.New("reverse request must not run")
	})

	_, err := (&Handler{}).HandleLintWithContext(context.Background(), api.LintRequest{
		Config:           json.RawMessage(`[]`),
		ConfigDiscovery:  &api.ConfigDiscoveryRequest{},
		WorkingDirectory: t.TempDir(),
	}, requester)
	if err == nil || !strings.Contains(err.Error(), "config and configDiscovery are mutually exclusive") {
		t.Fatalf("expected mutual-exclusion error, got %v", err)
	}
	if reverseCalls.Load() != 0 {
		t.Fatalf("invalid request issued %d reverse calls", reverseCalls.Load())
	}
}

func TestHandleLint_ConfigDiscoveryExplicitFilesMustMatchFiles(t *testing.T) {
	var reverseCalls atomic.Int32
	requester := apiRequesterFunc(func(context.Context, ipc.MessageKind, any) (*ipc.Message, error) {
		reverseCalls.Add(1)
		return nil, errors.New("reverse request must not run")
	})
	dir := t.TempDir()

	_, err := (&Handler{}).HandleLintWithContext(context.Background(), api.LintRequest{
		Files:            []string{filepath.Join(dir, "a.js"), filepath.Join(dir, "b.js")},
		WorkingDirectory: dir,
		ConfigDiscovery: &api.ConfigDiscoveryRequest{
			ExplicitFiles: []bool{true},
		},
	}, requester)
	if err == nil || !strings.Contains(err.Error(), "configDiscovery.explicitFiles must be parallel to files") {
		t.Fatalf("expected explicitFiles length error, got %v", err)
	}
	if reverseCalls.Load() != 0 {
		t.Fatalf("invalid request issued %d reverse calls", reverseCalls.Load())
	}
}

func TestHandleLint_ConfigDiscoveryWithoutCandidateUsesOverrideOrSyntaxOnly(t *testing.T) {
	tests := []struct {
		name           string
		targetRelative string
		source         string
		override       json.RawMessage
		wantPrefix     string
	}{
		{
			name:       "override config",
			source:     "debugger;\n",
			override:   json.RawMessage(`[{"rules":{"no-debugger":"error"}}]`),
			wantPrefix: "no-debugger",
		},
		{
			name:           "override config basePath",
			targetRelative: "src/input.js",
			source:         "debugger;\n",
			override:       json.RawMessage(`[{"basePath":"src","files":["*.js"],"rules":{"no-debugger":"error"}}]`),
			wantPrefix:     "no-debugger",
		},
		{
			name:       "syntax only",
			source:     "const = ;\n",
			wantPrefix: "TypeScript(TS",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			targetRelative := test.targetRelative
			if targetRelative == "" {
				targetRelative = "input.js"
			}
			target := filepath.Join(dir, targetRelative)
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				t.Fatalf("create target directory: %v", err)
			}
			if err := os.WriteFile(target, []byte(test.source), 0o644); err != nil {
				t.Fatalf("write target: %v", err)
			}
			var reverseCalls atomic.Int32
			requester := apiRequesterFunc(func(context.Context, ipc.MessageKind, any) (*ipc.Message, error) {
				reverseCalls.Add(1)
				return nil, errors.New("an empty catalog must not activate Node state")
			})

			response, err := (&Handler{}).HandleLintWithContext(context.Background(), api.LintRequest{
				Files:            []string{target},
				WorkingDirectory: dir,
				ConfigDiscovery: &api.ConfigDiscoveryRequest{
					OverrideConfig: test.override,
				},
			}, requester)
			if err != nil {
				t.Fatalf("HandleLintWithContext: %v", err)
			}
			if reverseCalls.Load() != 0 {
				t.Fatalf("no-candidate discovery issued %d reverse calls", reverseCalls.Load())
			}
			if len(response.Diagnostics) != 1 || !strings.HasPrefix(response.Diagnostics[0].RuleName, test.wantPrefix) {
				t.Fatalf("diagnostics = %+v, want rule prefix %q", response.Diagnostics, test.wantPrefix)
			}
		})
	}
}

func TestHandleLint_ConfigDiscoveryAllCandidatesFail(t *testing.T) {
	dir := t.TempDir()
	writeProgramTestFiles(t, dir, map[string]string{
		"rslint.config.js": "export default [];\n",
		"input.js":         "debugger;\n",
	})
	var loadCalls atomic.Int32
	var activateCalls atomic.Int32
	requester := apiRequesterFunc(func(_ context.Context, kind ipc.MessageKind, payload any) (*ipc.Message, error) {
		switch kind {
		case api.KindLoadConfigs:
			loadCalls.Add(1)
			request, ok := payload.(discovery.ConfigLoadBatchRequest)
			if !ok {
				return nil, fmt.Errorf("unexpected loadConfigs payload %T", payload)
			}
			response := discovery.ConfigLoadBatchResponse{TransactionID: request.TransactionID}
			for _, candidate := range request.Candidates {
				response.Results = append(response.Results, discovery.ConfigLoadResult{
					ID:     candidate.ID,
					Status: "failed",
					Error:  &discovery.ConfigModuleError{Code: "ERR_MODULE", Message: "broken config"},
				})
			}
			return ipc.NewMessage(ipc.KindResponse, 1, response)
		case api.KindActivateConfigs:
			activateCalls.Add(1)
			return nil, errors.New("all-failed discovery must not activate")
		default:
			return nil, fmt.Errorf("unexpected reverse request kind %q", kind)
		}
	})

	_, err := (&Handler{}).HandleLintWithContext(context.Background(), api.LintRequest{
		Files:            []string{filepath.Join(dir, "input.js")},
		WorkingDirectory: dir,
		ConfigDiscovery:  &api.ConfigDiscoveryRequest{},
	}, requester)
	if !errors.Is(err, discovery.ErrAllConfigsFailed) {
		t.Fatalf("error = %v, want ErrAllConfigsFailed", err)
	}
	if loadCalls.Load() == 0 {
		t.Fatal("all-failed discovery never requested its candidate")
	}
	if activateCalls.Load() != 0 {
		t.Fatalf("all-failed discovery issued %d activation calls", activateCalls.Load())
	}
}

func TestHandleLint_EslintPluginDiagnosticAndFix(t *testing.T) {
	dir := t.TempDir()
	pluginConfigDirectory := filepath.Join(dir, "authored-config")
	target := tspath.NormalizePath(filepath.Join(dir, "input.js"))
	const source = "const bad = 1;\n"
	config := json.RawMessage(`[{
		"plugins": ["community"],
		"rules": { "community/rename": ["error", { "replacement": "good" }] }
	}]`)

	var calls atomic.Int32
	send := apiAttachmentRequesterFunc(func(_ context.Context, kind ipc.MessageKind, payload any, attachments ...ipc.Attachment) (*ipc.Message, error) {
		call := calls.Add(1)
		if kind != api.KindPluginLint {
			t.Fatalf("expected pluginLint reverse request, got %q", kind)
		}
		req, ok := payload.(linter.EslintPluginLintRequest)
		if !ok {
			t.Fatalf("unexpected pluginLint payload type %T", payload)
		}
		if !req.CollectFixes || req.SuggestionsMode != linter.SuggestionsModeEager {
			t.Fatalf("unexpected edit settings: collectFixes=%v suggestions=%q", req.CollectFixes, req.SuggestionsMode)
		}
		if len(req.Files) != 1 {
			t.Fatalf("plugin request must carry the exact overlay text, got %+v", req.Files)
		}
		wantText := source
		if call == 2 {
			wantText = "const good = 1;\n"
		}
		if req.Files[0].Frame != nil || req.Files[0].FrameAttachment == nil || *req.Files[0].FrameAttachment != 0 || len(attachments) != 1 {
			t.Fatalf("invalid frame attachments: %+v", req)
		}
		// Assert the same bytes as a direct projection of this generation.
		var builder estree.Builder
		syntax := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: tspath.RootedFilePath(target), PathKey: tspath.PathKey(target)}, strings.TrimPrefix(wantText, "\ufeff"), core.GetScriptKindFromFileName(tspath.RootedFilePath(target)))
		expectedFrame, frameErr := builder.Build(context.Background(), syntax, estree.Options{SourceType: "module", HasBOM: strings.HasPrefix(wantText, "\ufeff")})
		if frameErr != nil || !reflect.DeepEqual(attachments, []ipc.Attachment{ipc.Bytes(expectedFrame)}) {
			t.Fatal("plugin frame did not freeze the generation")
		}

		if req.Files[0].ConfigKey != pluginConfigDirectory {
			t.Fatalf("expected configKey %q, got %q", pluginConfigDirectory, req.Files[0].ConfigKey)
		}
		ruleConfig, ok := req.Rules["community/rename"]
		if !ok || len(ruleConfig.Options) != 1 {
			t.Fatalf("missing normalized plugin rule options: %+v", req.Rules)
		}

		result := linter.EslintPluginLintResult{Results: []linter.EslintPluginFileResult{{FilePath: req.Files[0].Path}}}
		if call == 1 {
			result.Results[0].Diagnostics = []linter.EslintPluginDiagnostic{{
				RuleName:  "community/rename",
				MessageId: "rename",
				Message:   "rename bad",
				StartPos:  6,
				EndPos:    9,
				Fixes: []linter.EslintPluginFix{{
					Range: [2]int{6, 9},
					Text:  "good",
				}},
			}}
		}
		return ipc.NewMessage(ipc.KindResponse, 1, result)
	})

	var requester api.Requester = send

	response, err := (&Handler{}).HandleLintWithContext(context.Background(), api.LintRequest{
		Config:                config,
		ConfigDirectory:       dir,
		PluginConfigDirectory: pluginConfigDirectory,
		WorkingDirectory:      dir,
		Files:                 []string{target},
		FileContents:          map[string]string{target: source},
		EslintPlugins: []api.EslintPluginEntry{{
			Prefix:    "community",
			RuleNames: []string{"rename"},
		}},
		Fix: true,
	}, requester)
	if err != nil {
		t.Fatalf("HandleLintWithContext returned error: %v", err)
	}
	if calls.Load() != 2 {
		t.Fatalf("pluginLint requests = %d, want fixing and final observations", calls.Load())
	}
	if len(response.Diagnostics) != 0 {
		t.Fatalf("final plugin diagnostics = %+v, want none", response.Diagnostics)
	}
	if response.ErrorCount != 0 || response.FixableErrorCount != 0 || response.RuleCount != 1 {
		t.Fatalf("unexpected plugin counts: errors=%d fixable=%d rules=%d", response.ErrorCount, response.FixableErrorCount, response.RuleCount)
	}
	if got := response.Output["input.js"]; got != "const good = 1;\n" {
		t.Fatalf("expected plugin fix in Output, got %q", got)
	}
}

func TestHandleLint_EslintPluginEditsWithoutAutofix(t *testing.T) {
	dir := t.TempDir()
	pluginConfigDirectory := filepath.Join(dir, "authored-config")
	target := filepath.Join(dir, "input.js")
	const source = "const bad = 1;\n"
	config := json.RawMessage(`[{
		"plugins": ["community"],
		"rules": { "community/rename": "warn" }
	}]`)

	var calls atomic.Int32
	requester := apiRequesterFunc(func(_ context.Context, kind ipc.MessageKind, payload any) (*ipc.Message, error) {
		calls.Add(1)
		if kind != api.KindPluginLint {
			t.Fatalf("expected pluginLint reverse request, got %q", kind)
		}
		req, ok := payload.(linter.EslintPluginLintRequest)
		if !ok {
			t.Fatalf("unexpected pluginLint payload type %T", payload)
		}
		if !req.CollectFixes || req.SuggestionsMode != linter.SuggestionsModeEager {
			t.Fatalf("unexpected edit settings: collectFixes=%v suggestions=%q", req.CollectFixes, req.SuggestionsMode)
		}
		if len(req.Files) != 1 || req.Files[0].FrameAttachment == nil || *req.Files[0].FrameAttachment != 0 {
			t.Fatalf("plugin request must carry the exact overlay text, got %+v", req.Files)
		}
		result := linter.EslintPluginLintResult{Results: []linter.EslintPluginFileResult{{
			FilePath: req.Files[0].Path,
			Diagnostics: []linter.EslintPluginDiagnostic{{
				RuleName:  "community/rename",
				MessageId: "rename",
				Message:   "rename bad",
				StartPos:  6,
				EndPos:    9,
				Fixes: []linter.EslintPluginFix{{
					Range: [2]int{6, 9},
					Text:  "good",
				}},
				Suggestions: []linter.EslintPluginSuggestion{{
					MessageId: "suggestRename",
					Desc:      "Rename to better",
					Fixes: []linter.EslintPluginFix{{
						Range: [2]int{6, 9},
						Text:  "better",
					}},
				}},
			}},
		}}}
		return ipc.NewMessage(ipc.KindResponse, 1, result)
	})

	response, err := (&Handler{}).HandleLintWithContext(context.Background(), api.LintRequest{
		Config:                config,
		ConfigDirectory:       dir,
		PluginConfigDirectory: pluginConfigDirectory,
		WorkingDirectory:      dir,
		Files:                 []string{target},
		FileContents:          map[string]string{target: source},
		EslintPlugins: []api.EslintPluginEntry{{
			Prefix:    "community",
			RuleNames: []string{"rename"},
		}},
	}, requester)
	if err != nil {
		t.Fatalf("HandleLintWithContext returned error: %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("pluginLint requests = %d, want one non-mutating observation", calls.Load())
	}
	if len(response.Diagnostics) != 1 {
		t.Fatalf("plugin diagnostics = %+v, want one", response.Diagnostics)
	}
	diagnostic := response.Diagnostics[0]
	if len(diagnostic.Fixes) != 1 || diagnostic.Fixes[0].Text != "good" {
		t.Fatalf("plugin autofix payload = %+v, want replacement good", diagnostic.Fixes)
	}
	if len(diagnostic.Suggestions) != 1 || len(diagnostic.Suggestions[0].Fixes) != 1 ||
		diagnostic.Suggestions[0].Fixes[0].Text != "better" {
		t.Fatalf("plugin suggestion payload = %+v, want replacement better", diagnostic.Suggestions)
	}
	if response.WarningCount != 1 || response.FixableWarningCount != 1 || response.ErrorCount != 0 {
		t.Fatalf("unexpected plugin counts: warnings=%d fixableWarnings=%d errors=%d",
			response.WarningCount, response.FixableWarningCount, response.ErrorCount)
	}
	if len(response.Output) != 0 {
		t.Fatalf("non-autofix request unexpectedly produced output: %+v", response.Output)
	}
}

func TestHandleLint_EslintPluginSyntaxErrorSkipsDispatch(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "broken.js")
	var calls atomic.Int32
	requester := apiRequesterFunc(func(context.Context, ipc.MessageKind, any) (*ipc.Message, error) {
		calls.Add(1)
		return nil, errors.New("plugin dispatcher must not be called for a syntax error")
	})

	response, err := (&Handler{}).HandleLintWithContext(context.Background(), api.LintRequest{
		Config:           json.RawMessage(`[{"plugins":["syntax-plugin"],"rules":{"syntax-plugin/rule":"error"}}]`),
		ConfigDirectory:  dir,
		WorkingDirectory: dir,
		Files:            []string{target},
		FileContents:     map[string]string{target: "const = ;\n"},
		EslintPlugins: []api.EslintPluginEntry{{
			Prefix:    "syntax-plugin",
			RuleNames: []string{"rule"},
		}},
	}, requester)
	if err != nil {
		t.Fatalf("HandleLintWithContext returned error: %v", err)
	}
	if calls.Load() != 0 {
		t.Fatalf("syntax-error file issued %d pluginLint requests", calls.Load())
	}
	if len(response.Diagnostics) != 1 || !strings.HasPrefix(response.Diagnostics[0].RuleName, "TypeScript(TS") {
		t.Fatalf("expected only the syntax diagnostic, got %+v", response.Diagnostics)
	}
	if response.RuleCount != 0 {
		t.Fatalf("syntax-error file must execute no rules, got %d", response.RuleCount)
	}
}

func TestHandleLint_EslintPluginRelativeBackslashWorkingDirectoryResolvedAbs(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("leading backslash is root-relative on Windows rather than a literal directory name")
	}
	serviceDir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}
	if err := os.Mkdir(filepath.Join(serviceDir, `\pkg`), 0o755); err != nil {
		t.Fatalf("mkdir \\pkg: %v", err)
	}
	target := filepath.Join(serviceDir, "input.js")
	if err := os.WriteFile(target, []byte("const value = 1;\n"), 0o644); err != nil {
		t.Fatalf("write target: %v", err)
	}
	t.Chdir(serviceDir)

	var gotCwd string
	requester := apiRequesterFunc(func(_ context.Context, _ ipc.MessageKind, payload any) (*ipc.Message, error) {
		req := payload.(linter.EslintPluginLintRequest)
		gotCwd = req.Cwd
		return ipc.NewMessage(ipc.KindResponse, 1, linter.EslintPluginLintResult{
			Results: []linter.EslintPluginFileResult{{FilePath: req.Files[0].Path}},
		})
	})

	_, err = (&Handler{}).HandleLintWithContext(context.Background(), api.LintRequest{
		Config:           json.RawMessage(`[{"plugins":["cwd-plugin"],"rules":{"cwd-plugin/probe":"error"}}]`),
		ConfigDirectory:  serviceDir,
		WorkingDirectory: `\pkg/..`,
		Files:            []string{target},
		EslintPlugins: []api.EslintPluginEntry{{
			Prefix:    "cwd-plugin",
			RuleNames: []string{"probe"},
		}},
	}, requester)
	if err != nil {
		t.Fatalf("HandleLintWithContext returned error: %v", err)
	}
	if !filepath.IsAbs(gotCwd) || gotCwd != serviceDir {
		t.Fatalf("pluginLint Cwd = %q, want absolute serviceDir %q", gotCwd, serviceDir)
	}
}

func TestHandleLint_SymlinkedWorkspaceKeepsConfigAndPluginCwdConsistent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX logical $PWD symlink semantics")
	}
	baseDir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}
	logicalDir := filepath.Join(baseDir, "logical")
	logicalWorkspace := filepath.Join(logicalDir, "workspace")
	logicalSibling := filepath.Join(logicalDir, "sibling")
	physicalProject := filepath.Join(baseDir, "physical", "project")
	physicalSibling := filepath.Join(baseDir, "physical", "sibling")
	for _, dir := range []string{logicalSibling, physicalProject, physicalSibling} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("MkdirAll(%q): %v", dir, err)
		}
	}
	if err := os.Symlink(filepath.Join("..", "physical", "project"), logicalWorkspace); err != nil {
		t.Fatalf("symlink workspace: %v", err)
	}
	parentConfig := filepath.Join(logicalDir, "rslint.config.mjs")
	logicalSiblingConfig := filepath.Join(logicalSibling, "rslint.config.mjs")
	physicalSiblingConfig := filepath.Join(physicalSibling, "rslint.config.mjs")
	for path, content := range map[string]string{
		parentConfig:                           "export default [];\n",
		logicalSiblingConfig:                   "export default [];\n",
		physicalSiblingConfig:                  "export default [];\n",
		filepath.Join(physicalProject, "a.js"): "debugger;\n",
		filepath.Join(logicalSibling, "a.js"):  "debugger;\n",
		filepath.Join(physicalSibling, "a.js"): "debugger;\n",
	} {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatalf("write %q: %v", path, err)
		}
	}

	t.Chdir(physicalProject)
	t.Setenv("PWD", logicalWorkspace)

	entries := rslintconfig.RslintConfig{{
		Files:   []string{"**/*.js"},
		Plugins: []string{"cwd-plugin"},
		Rules: rslintconfig.Rules{
			"no-debugger":      "error",
			"cwd-plugin/probe": "error",
		},
	}}

	for _, tc := range []struct {
		name           string
		req            api.LintRequest
		wantConfigPath string
		wantFilePath   string
		wantPluginCwd  string
	}{
		{
			name: "omitted workingDirectory keeps parent config discovery and physical plugin cwd",
			req: api.LintRequest{
				Patterns:        []string{"a.js"},
				ConfigDiscovery: &api.ConfigDiscoveryRequest{},
			},
			wantConfigPath: parentConfig,
			wantFilePath:   filepath.Join(logicalWorkspace, "a.js"),
			wantPluginCwd:  physicalProject,
		},
		{
			name: "explicit absolute symlink workingDirectory forwards symlink to plugins",
			req: api.LintRequest{
				WorkingDirectory: logicalWorkspace,
				Patterns:         []string{"a.js"},
				ConfigDiscovery:  &api.ConfigDiscoveryRequest{},
			},
			wantConfigPath: parentConfig,
			wantFilePath:   filepath.Join(logicalWorkspace, "a.js"),
			wantPluginCwd:  logicalWorkspace,
		},
		{
			name: "explicit absolute logical sibling stays in logical sibling",
			req: api.LintRequest{
				WorkingDirectory: logicalSibling,
				Patterns:         []string{"a.js"},
				ConfigDiscovery:  &api.ConfigDiscoveryRequest{},
			},
			wantConfigPath: logicalSiblingConfig,
			wantFilePath:   filepath.Join(logicalSibling, "a.js"),
			wantPluginCwd:  logicalSibling,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var discoveredConfigs []string
			var gotPluginCwd string
			var gotPluginFile string
			requester := apiRequesterFunc(func(_ context.Context, kind ipc.MessageKind, payload any) (*ipc.Message, error) {
				switch kind {
				case api.KindLoadConfigs:
					req := payload.(discovery.ConfigLoadBatchRequest)
					resp := discovery.ConfigLoadBatchResponse{TransactionID: req.TransactionID}
					for _, candidate := range req.Candidates {
						discoveredConfigs = append(discoveredConfigs, filepath.Clean(candidate.ConfigPath))
						resp.Results = append(resp.Results, discovery.ConfigLoadResult{
							ID:      candidate.ID,
							Status:  "loaded",
							Entries: entries,
						})
					}
					return ipc.NewMessage(ipc.KindResponse, 1, resp)
				case api.KindActivateConfigs:
					req := payload.(discovery.ConfigActivationRequest)
					return ipc.NewMessage(ipc.KindResponse, 1, discovery.ConfigActivationResponse{
						TransactionID: req.TransactionID,
						EslintPluginEntries: []rslintconfig.EslintPluginEntry{{
							Prefix:    "cwd-plugin",
							RuleNames: []string{"probe"},
						}},
					})
				case api.KindPluginLint:
					req := payload.(linter.EslintPluginLintRequest)
					gotPluginCwd = req.Cwd
					if len(req.Files) == 1 {
						gotPluginFile = filepath.Clean(req.Files[0].Path)
					}
					results := make([]linter.EslintPluginFileResult, len(req.Files))
					for i, file := range req.Files {
						results[i] = linter.EslintPluginFileResult{FilePath: file.Path}
					}
					return ipc.NewMessage(ipc.KindResponse, 1, linter.EslintPluginLintResult{Results: results})
				default:
					return nil, fmt.Errorf("unexpected reverse request kind %q", kind)
				}
			})

			response, err := (&Handler{}).HandleLintWithContext(context.Background(), tc.req, requester)
			if err != nil {
				t.Fatalf("HandleLintWithContext returned error: %v", err)
			}
			if !slices.Contains(discoveredConfigs, filepath.Clean(tc.wantConfigPath)) {
				t.Fatalf("discovered configs = %v, want %q", discoveredConfigs, tc.wantConfigPath)
			}
			if response.ErrorCount != 1 || len(response.Diagnostics) != 1 || response.Diagnostics[0].RuleName != "no-debugger" {
				t.Fatalf("diagnostics = %+v (errors=%d), want single no-debugger diagnostic", response.Diagnostics, response.ErrorCount)
			}
			if gotPluginFile != filepath.Clean(tc.wantFilePath) {
				t.Fatalf("pluginLint file = %q, want %q", gotPluginFile, tc.wantFilePath)
			}
			if gotPluginCwd != tc.wantPluginCwd {
				t.Fatalf("pluginLint Cwd = %q, want %q", gotPluginCwd, tc.wantPluginCwd)
			}
		})
	}

	t.Run("resolvePluginWorkingDirectory anchors omitted and relative paths at physical cwd and preserves explicit absolute spellings", func(t *testing.T) {
		for _, tc := range []struct {
			raw  string
			want string
		}{
			{raw: "", want: physicalProject},
			{raw: "../sibling", want: physicalSibling},
			{raw: ".", want: physicalProject},
			{raw: logicalWorkspace, want: logicalWorkspace},
			{raw: logicalSibling, want: logicalSibling},
		} {
			got, err := resolvePluginWorkingDirectory(tc.raw)
			if err != nil {
				t.Fatalf("resolvePluginWorkingDirectory(%q): %v", tc.raw, err)
			}
			if got != tc.want {
				t.Fatalf("resolvePluginWorkingDirectory(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		}
	})

	t.Run("built-in only request with relative workingDirectory succeeds after launch directory is removed", func(t *testing.T) {
		launchDir := filepath.Join(baseDir, "ephemeral-launch")
		projectDir := filepath.Join(baseDir, "builtin-project")
		for _, dir := range []string{launchDir, projectDir} {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatalf("MkdirAll(%q): %v", dir, err)
			}
		}
		entry := filepath.Join(projectDir, "entry.js")
		if err := os.WriteFile(entry, []byte("debugger;\n"), 0o644); err != nil {
			t.Fatalf("write entry: %v", err)
		}
		t.Chdir(launchDir)
		if err := os.Remove(launchDir); err != nil {
			t.Fatalf("remove launch dir: %v", err)
		}

		resp, err := (&Handler{}).HandleLintWithContext(context.Background(), api.LintRequest{
			Config: json.RawMessage(`[
				{"files":["**/*.ts"],"plugins":["only-ts"],"rules":{"only-ts/probe":"error"}},
				{"files":["**/*.js"],"rules":{"no-debugger":"error"}}
			]`),
			ConfigDirectory:  projectDir,
			WorkingDirectory: ".",
			Files:            []string{entry},
			EslintPlugins: []api.EslintPluginEntry{{
				Prefix:    "only-ts",
				RuleNames: []string{"probe"},
			}},
		}, nil)
		if err != nil {
			t.Fatalf("HandleLintWithContext returned error after removing launch dir: %v", err)
		}
		if resp.ErrorCount != 1 || len(resp.Diagnostics) != 1 || resp.Diagnostics[0].RuleName != "no-debugger" {
			t.Fatalf("diagnostics = %+v (errors=%d), want single no-debugger diagnostic", resp.Diagnostics, resp.ErrorCount)
		}
	})

	t.Run("in-memory buffer inside POSIX backslash workspace preserves relative response key", func(t *testing.T) {
		parentDir := filepath.Join(baseDir, "lint-text-backslash")
		workspaceDir := filepath.Join(parentDir, `app\site`)
		if err := os.MkdirAll(workspaceDir, 0o755); err != nil {
			t.Fatalf("MkdirAll(%q): %v", workspaceDir, err)
		}
		parentCfg := filepath.Join(parentDir, "rslint.config.mjs")
		if err := os.WriteFile(parentCfg, []byte("export default [];\n"), 0o644); err != nil {
			t.Fatalf("write parent config: %v", err)
		}
		bufferPath := filepath.Join(workspaceDir, "draft.js")
		const source = "var live = 1;\ndebugger;\n"

		rulesEntries := rslintconfig.RslintConfig{{
			Files: []string{"**/*.js"},
			Rules: rslintconfig.Rules{
				"no-var":      "error",
				"no-debugger": "error",
			},
		}}
		requester := apiRequesterFunc(func(_ context.Context, kind ipc.MessageKind, payload any) (*ipc.Message, error) {
			switch kind {
			case api.KindLoadConfigs:
				req := payload.(discovery.ConfigLoadBatchRequest)
				resp := discovery.ConfigLoadBatchResponse{TransactionID: req.TransactionID}
				for _, candidate := range req.Candidates {
					resp.Results = append(resp.Results, discovery.ConfigLoadResult{
						ID:      candidate.ID,
						Status:  "loaded",
						Entries: rulesEntries,
					})
				}
				return ipc.NewMessage(ipc.KindResponse, 1, resp)
			case api.KindActivateConfigs:
				req := payload.(discovery.ConfigActivationRequest)
				return ipc.NewMessage(ipc.KindResponse, 1, discovery.ConfigActivationResponse{
					TransactionID: req.TransactionID,
				})
			default:
				return nil, fmt.Errorf("unexpected reverse request kind %q", kind)
			}
		})

		for _, fix := range []bool{false, true} {
			resp, err := (&Handler{}).HandleLintWithContext(context.Background(), api.LintRequest{
				WorkingDirectory: workspaceDir,
				Files:            []string{bufferPath},
				CanonicalFiles:   []string{bufferPath},
				FileContents:     map[string]string{bufferPath: source},
				ConfigDiscovery:  &api.ConfigDiscoveryRequest{ExplicitFiles: []bool{true}},
				Fix:              fix,
			}, requester)
			if err != nil {
				t.Fatalf("HandleLintWithContext(fix=%v) returned error: %v", fix, err)
			}
			if !slices.Equal(resp.LintedFiles, []string{"draft.js"}) {
				t.Fatalf("fix=%v: LintedFiles = %v, want [\"draft.js\"]", fix, resp.LintedFiles)
			}
			for _, diag := range resp.Diagnostics {
				if diag.FilePath != "draft.js" {
					t.Fatalf("fix=%v: diag FilePath = %q, want \"draft.js\"", fix, diag.FilePath)
				}
			}
			if !fix {
				if resp.ErrorCount != 2 || len(resp.Diagnostics) != 2 {
					t.Fatalf("fix=false: diagnostics = %+v (errors=%d), want 2 errors", resp.Diagnostics, resp.ErrorCount)
				}
			} else {
				if resp.ErrorCount != 1 || len(resp.Diagnostics) != 1 || resp.Diagnostics[0].RuleName != "no-debugger" {
					t.Fatalf("fix=true: diagnostics = %+v (errors=%d), want 1 no-debugger error", resp.Diagnostics, resp.ErrorCount)
				}
				if got := resp.Output["draft.js"]; got != "let live = 1;\ndebugger;\n" {
					t.Fatalf("fix=true: Output = %v, want key \"draft.js\" -> %q", resp.Output, "let live = 1;\ndebugger;\n")
				}
			}
		}
	})
}

func TestHandleLint_NoEslintPluginMetadataDoesNotDispatchStalePlaceholder(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "input.js")
	const source = "const value = 1;\n"
	config := json.RawMessage(`[{"plugins":["request-plugin"],"rules":{"request-plugin/rule":"error"}}]`)
	var calls atomic.Int32
	requester := apiRequesterFunc(func(_ context.Context, _ ipc.MessageKind, payload any) (*ipc.Message, error) {
		calls.Add(1)
		req := payload.(linter.EslintPluginLintRequest)
		return ipc.NewMessage(ipc.KindResponse, 1, linter.EslintPluginLintResult{Results: []linter.EslintPluginFileResult{{
			FilePath: req.Files[0].Path,
		}}})
	})
	handler := &Handler{}
	baseRequest := api.LintRequest{
		Config:           config,
		ConfigDirectory:  dir,
		WorkingDirectory: dir,
		Files:            []string{target},
		FileContents:     map[string]string{target: source},
	}

	withMetadata := baseRequest
	withMetadata.EslintPlugins = []api.EslintPluginEntry{{Prefix: "request-plugin", RuleNames: []string{"rule"}}}
	if _, err := handler.HandleLintWithContext(context.Background(), withMetadata, requester); err != nil {
		t.Fatalf("lint with plugin metadata: %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("expected initial plugin dispatch, got %d", calls.Load())
	}

	response, err := handler.HandleLintWithContext(context.Background(), baseRequest, requester)
	if err != nil {
		t.Fatalf("lint without metadata: %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("request without metadata unexpectedly dispatched pluginLint; calls=%d", calls.Load())
	}
	if response.RuleCount != 0 || len(response.Diagnostics) != 0 {
		t.Fatalf("stale placeholder leaked into metadata-free request: rules=%d diagnostics=%+v", response.RuleCount, response.Diagnostics)
	}
}

func TestHandleLint_ImportOnlyGapKeepsOverlayAndFixes(t *testing.T) {
	const fixturePath = "testdata/project_membership.txtar"
	fixture, err := os.ReadFile(fixturePath)
	if err != nil {
		t.Fatal(err)
	}
	fixtureText := strings.ReplaceAll(string(fixture), "\r\n", "\n")
	content := "declare const opaque: any;\nexport const result = (() => { var value = opaque.member; return value; })();\n"
	config := json.RawMessage(`[{"plugins":["@typescript-eslint"],"languageOptions":{"parserOptions":{"project":["./tsconfig.json"]}},"rules":{"no-var":"error","@typescript-eslint/no-unsafe-member-access":"error"}}]`)
	for _, test := range []struct {
		name       string
		lineEnding string
	}{
		{name: "LF", lineEnding: "\n"},
		{name: "CRLF", lineEnding: "\r\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			archive, err := txtarfs.Parse(fixturePath, []byte(strings.ReplaceAll(fixtureText, "\n", test.lineEnding)))
			if err != nil {
				t.Fatal(err)
			}
			dir := tspath.NormalizePath(archive.Materialize(t, ""))
			gap := tspath.ResolvePath(dir, "gap.ts")
			original, err := os.ReadFile(gap)
			if err != nil {
				t.Fatal(err)
			}
			for _, withRoot := range []bool{false, true} {
				for _, fix := range []bool{false, true} {
					files := []string{gap}
					wantTyped := 0
					if withRoot {
						files = append(files, tspath.ResolvePath(dir, "main.ts"))
						wantTyped = 1
					}
					response, err := (&Handler{}).HandleLint(api.LintRequest{
						Config: config, ConfigDirectory: dir, WorkingDirectory: dir, Files: files,
						FileContents: map[string]string{gap: content}, Fix: fix,
					})
					if err != nil {
						t.Fatal(err)
					}
					counts := make(map[string]int)
					for _, diagnostic := range response.Diagnostics {
						counts[diagnostic.RuleName]++
						if diagnostic.RuleName == "@typescript-eslint/no-unsafe-member-access" && diagnostic.FilePath == "gap.ts" {
							t.Fatal("gap borrowed a retained Program")
						}
					}
					wantSyntax := 1
					if fix {
						wantSyntax = 0
					}
					if response.FileCount != len(files) || len(response.Diagnostics) != wantTyped+wantSyntax || counts["no-var"] != wantSyntax || counts["@typescript-eslint/no-unsafe-member-access"] != wantTyped {
						t.Fatalf("withRoot=%v fix=%v: %+v", withRoot, fix, response)
					}
					if fix && response.Output["gap.ts"] != strings.Replace(content, "var value", "let value", 1) {
						t.Fatalf("lost gap fix: %v", response.Output)
					}
					data, err := os.ReadFile(gap)
					if err != nil {
						t.Fatal(err)
					}
					if !bytes.Equal(data, original) {
						t.Fatalf("withRoot=%v fix=%v: API changed disk source: got %q, want %q", withRoot, fix, data, original)
					}
				}
			}
		})
	}
}

func TestHandleLint_ExplicitRootMembershipTracksConfigChanges(t *testing.T) {
	dir := tspath.NormalizePath(txtarfs.MustParseFile(t, "testdata/project_membership.txtar").Materialize(t, ""))
	config := json.RawMessage(`[{"plugins":["@typescript-eslint"],"languageOptions":{"parserOptions":{"project":["./tsconfig.json"]}},"rules":{"no-debugger":"error","@typescript-eslint/no-unnecessary-condition":"error"}}]`)
	handler := &Handler{}
	for _, roots := range []string{`["main.ts"]`, `["main.ts","gap.ts"]`, `["main.ts"]`} {
		writeProgramTestFiles(t, dir, map[string]string{"tsconfig.json": `{"compilerOptions":{"strict":true},"files":` + roots + `}`})
		gap := tspath.ResolvePath(dir, "gap.ts")
		response, err := handler.HandleLint(api.LintRequest{Config: config, ConfigDirectory: dir, WorkingDirectory: dir, Files: []string{gap},
			FileContents: map[string]string{gap: "export const value = true; if (value) {} debugger;"},
		})
		if err != nil {
			t.Fatal(err)
		}
		want := 1
		if strings.Contains(roots, "gap.ts") {
			want = 2
		}
		if response.FileCount != 1 || len(response.Diagnostics) != want {
			t.Fatalf("roots=%s stale membership: %+v", roots, response)
		}
	}
}

func TestHandleLint_ConfigGitignoreIndependentOfWorkingDirectory(t *testing.T) {
	root := t.TempDir()
	writeProgramTestFiles(t, root, map[string]string{
		".gitignore":                 "dist/\n",
		"rslint.config.mjs":          "export default [];\n",
		"packages/app/.gitignore":    "local.js\n",
		"packages/app/dist/index.js": "debugger;\n",
		"packages/app/src/index.js":  "debugger;\n",
	})
	if err := os.Mkdir(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	entries := mustAPIConfig(t, `[{"files":["**/*.js"],"rules":{"no-debugger":"error"}}]`)
	requester := apiRequesterFunc(func(_ context.Context, kind ipc.MessageKind, payload any) (*ipc.Message, error) {
		switch kind {
		case api.KindLoadConfigs:
			request := payload.(discovery.ConfigLoadBatchRequest)
			response := discovery.ConfigLoadBatchResponse{TransactionID: request.TransactionID}
			for _, candidate := range request.Candidates {
				response.Results = append(response.Results, discovery.ConfigLoadResult{ID: candidate.ID, Status: "loaded", Entries: entries})
			}
			return ipc.NewMessage(ipc.KindResponse, 1, response)
		case api.KindActivateConfigs:
			request := payload.(discovery.ConfigActivationRequest)
			return ipc.NewMessage(ipc.KindResponse, 1, discovery.ConfigActivationResponse{TransactionID: request.TransactionID})
		default:
			return nil, fmt.Errorf("unexpected reverse kind %q", kind)
		}
	})
	for _, explicit := range []bool{false, true} {
		for _, cwd := range []string{root, filepath.Join(root, "packages/app")} {
			t.Run(fmt.Sprintf("explicit=%t/cwd=%s", explicit, filepath.Base(cwd)), func(t *testing.T) {
				selection := &api.ConfigDiscoveryRequest{}
				if explicit {
					selection.ExplicitConfigPath = filepath.Join(root, "rslint.config.mjs")
				}
				visible := filepath.Join(root, "packages/app/src/index.js")
				response, err := (&Handler{}).HandleLintWithContext(context.Background(), api.LintRequest{
					WorkingDirectory: cwd,
					Files:            []string{filepath.Join(root, "packages/app/dist/index.js"), visible, visible},
					ConfigDiscovery:  selection,
				}, requester)
				if err != nil {
					t.Fatal(err)
				}
				if response.FileCount != 1 || len(response.Diagnostics) != 1 || response.Diagnostics[0].RuleName != "no-debugger" {
					t.Fatalf("target Git policy changed with cwd/config mode or repeated inputs: %+v", response)
				}
			})
		}
	}
}

func TestHandleLint_VirtualDirectoryAliasesInheritAncestorGitignore(t *testing.T) {
	root := tspath.NormalizePath(osvfs.FS().Realpath(tspath.RootedPathFromAbsolute(t.TempDir())).AsString())
	repo := tspath.ResolvePath(root, "repo")
	physical := tspath.ResolvePath(repo, "packages/app")
	writeProgramTestFiles(t, repo, map[string]string{
		".gitignore":           "generated/\n",
		"packages/app/keep.js": "",
	})
	if err := os.Mkdir(tspath.ResolvePath(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	alias := tspath.ResolvePath(root, "alias")
	if err := os.Symlink(physical, alias); err != nil {
		t.Skipf("directory symlink unavailable: %v", err)
	}
	for _, test := range []struct {
		path    string
		ignored bool
	}{
		{"generated/new.js", true},
		{"generated/deep/nested/new.js", true},
		{"src/new.js", false},
		{"src/deep/nested/new.js", false},
	} {
		for _, spelling := range []string{physical, alias} {
			for _, canonicalHint := range []bool{false, true} {
				for _, fix := range []bool{false, true} {
					t.Run(fmt.Sprintf("%s/%s/canonical=%t/fix=%t", test.path, filepath.Base(spelling), canonicalHint, fix), func(t *testing.T) {
						file := tspath.ResolvePath(spelling, test.path)
						request := api.LintRequest{
							Config:           json.RawMessage(`[{"rules":{"no-debugger":"error","no-var":"error"}}]`),
							ConfigDirectory:  repo,
							WorkingDirectory: repo,
							Files:            []string{file},
							FileContents:     map[string]string{file: "var value = 1; debugger;\n"},
							Fix:              fix,
						}
						if canonicalHint {
							request.CanonicalFiles = []string{tspath.ResolvePath(physical, test.path)}
						}
						response, err := (&Handler{}).HandleLint(request)
						if err != nil {
							t.Fatal(err)
						}
						wantFiles, wantDiagnostics, wantOutput := 0, 0, 0
						if !test.ignored {
							wantFiles, wantDiagnostics = 1, 2
							if fix {
								wantDiagnostics, wantOutput = 1, 1
							}
						}
						if response.FileCount != wantFiles || len(response.LintedFiles) != wantFiles || len(response.Diagnostics) != wantDiagnostics || len(response.Output) != wantOutput {
							t.Fatalf("virtual target ignored=%t: %+v", test.ignored, response)
						}
						if wantFiles > 0 {
							wantPath := tspath.GetRelativePathFromDirectory(repo, file, tspath.CaseSensitive)
							if response.LintedFiles[0] != wantPath {
								t.Fatalf("lost caller path %s: %v", wantPath, response.LintedFiles)
							}
							for _, diagnostic := range response.Diagnostics {
								if diagnostic.FilePath != wantPath {
									t.Fatalf("diagnostic changed caller path: %+v", diagnostic)
								}
							}
							if wantOutput > 0 && response.Output[wantPath] == "" {
								t.Fatalf("fix output changed caller path: %v", response.Output)
							}
						}
						if _, err := os.Stat(tspath.GetDirectoryPath(file)); !os.IsNotExist(err) {
							t.Fatalf("virtual parent must remain absent: %v", err)
						}
					})
				}
			}
		}
	}
}

func TestHandleLint_VirtualDirectoryAliasOverlayGitignore(t *testing.T) {
	root := tspath.NormalizePath(osvfs.FS().Realpath(tspath.RootedPathFromAbsolute(t.TempDir())).AsString())
	physical := tspath.ResolvePath(root, "repo/packages/app")
	if err := os.MkdirAll(physical, 0o755); err != nil {
		t.Fatal(err)
	}
	alias := tspath.ResolvePath(root, "alias")
	if err := os.Symlink(physical, alias); err != nil {
		t.Skipf("directory symlink unavailable: %v", err)
	}
	for _, spelling := range []string{physical, alias} {
		t.Run(filepath.Base(spelling), func(t *testing.T) {
			file := tspath.ResolvePath(spelling, "virtual/deep/new.js")
			request := api.LintRequest{
				Config:           json.RawMessage(`[{"rules":{"no-debugger":"error"}}]`),
				ConfigDirectory:  tspath.ResolvePath(root, "repo"),
				WorkingDirectory: tspath.ResolvePath(root, "repo"),
				Files:            []string{file},
				FileContents: map[string]string{
					file: "debugger;\n",
					tspath.ResolvePath(spelling, "virtual/.gitignore"): "deep/\n",
				},
			}
			response, err := (&Handler{}).HandleLint(request)
			if err != nil {
				t.Fatal(err)
			}
			if response.FileCount != 0 || len(response.Diagnostics) != 0 {
				t.Fatalf("overlay Git source lost its physical alias: %+v", response)
			}
		})
	}
}

func TestHandleLint_FileSymlinkKeepsContainingRepositoryGitPolicy(t *testing.T) {
	root := tspath.NormalizePath(osvfs.FS().Realpath(tspath.RootedPathFromAbsolute(t.TempDir())).AsString())
	repo, external := tspath.ResolvePath(root, "repo"), tspath.ResolvePath(root, "external")
	writeProgramTestFiles(t, repo, map[string]string{".gitignore": "ignored-link.js\n", "packages/app/keep.js": ""})
	writeProgramTestFiles(t, external, map[string]string{".gitignore": "ignored.js\n", "ignored.js": "", "visible.js": ""})
	for _, directory := range []string{repo, external} {
		if err := os.Mkdir(tspath.ResolvePath(directory, ".git"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, test := range []struct {
		name, destination string
		ignored           bool
	}{
		{"ignored-link.js", "visible.js", true},
		{"visible-link.js", "ignored.js", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			file := tspath.ResolvePath(repo, "packages/app/"+test.name)
			destination := tspath.ResolvePath(external, test.destination)
			if err := os.Symlink(destination, file); err != nil {
				t.Skipf("file symlink unavailable: %v", err)
			}
			response, err := (&Handler{}).HandleLint(api.LintRequest{
				Config:           json.RawMessage(`[{"rules":{"no-debugger":"error"}}]`),
				ConfigDirectory:  repo,
				WorkingDirectory: repo,
				Files:            []string{file},
				CanonicalFiles:   []string{destination},
				FileContents:     map[string]string{file: "debugger;\n"},
			})
			if err != nil {
				t.Fatal(err)
			}
			want := 1
			if test.ignored {
				want = 0
			}
			if response.FileCount != want || len(response.Diagnostics) != want {
				t.Fatalf("file symlink used its destination's Git policy: %+v", response)
			}
		})
	}
}

func TestHandleLint_ConfigDiscoveryPreservesExactOverlayTargets(t *testing.T) {
	for _, test := range []struct {
		name            string
		explicit, empty bool
	}{
		{name: "omitted files"}, {name: "explicit config", explicit: true}, {name: "empty exact list", empty: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			writeProgramTestFiles(t, root, map[string]string{"unrelated.js": "debugger;\n"})
			selection := &api.ConfigDiscoveryRequest{OverrideConfig: json.RawMessage(`[{"rules":{"no-debugger":"error"}}]`)}
			requester := apiRequesterFunc(func(_ context.Context, kind ipc.MessageKind, payload any) (*ipc.Message, error) {
				switch kind {
				case api.KindLoadConfigs:
					request := payload.(discovery.ConfigLoadBatchRequest)
					response := discovery.ConfigLoadBatchResponse{TransactionID: request.TransactionID}
					for _, candidate := range request.Candidates {
						response.Results = append(response.Results, discovery.ConfigLoadResult{ID: candidate.ID, Status: "loaded", Entries: mustAPIConfig(t, `[{"rules":{"no-debugger":"error"}}]`)})
					}
					return ipc.NewMessage(ipc.KindResponse, 1, response)
				case api.KindActivateConfigs:
					request := payload.(discovery.ConfigActivationRequest)
					return ipc.NewMessage(ipc.KindResponse, 1, discovery.ConfigActivationResponse{TransactionID: request.TransactionID})
				default:
					return nil, fmt.Errorf("unexpected reverse request %s", kind)
				}
			})
			if test.explicit {
				selection.ExplicitConfigPath = filepath.Join(root, "custom.config.mjs")
				writeProgramTestFiles(t, root, map[string]string{"custom.config.mjs": "export default [];\n"})
			}
			request := api.LintRequest{WorkingDirectory: root, ConfigDiscovery: selection, FileContents: map[string]string{filepath.Join(root, "overlay.js"): "debugger;\n"}}
			want := 1
			if test.empty {
				request.Files = []string{}
				want = 0
			}
			response, err := (&Handler{}).HandleLintWithContext(context.Background(), request, requester)
			if err != nil {
				t.Fatal(err)
			}
			if response.FileCount != want || len(response.Diagnostics) != want {
				t.Fatalf("exact overlay targets widened or disappeared: %+v", response)
			}
			if want > 0 && response.Diagnostics[0].FilePath != "overlay.js" {
				t.Fatalf("disk target outside the requested set was linted: %+v", response)
			}
		})
	}
}

func TestUnboundMethodAPICapability(t *testing.T) {
	const fixture = `-- tsconfig.json --
{"compilerOptions":{"strict":true,"target":"esnext","module":"esnext","moduleResolution":"bundler","lib":["esnext","dom"]},"files":["input.ts","service.ts","ambient.d.ts"]}
-- service.ts --
export class Service {
  method() { return this; }
  safe(this: void) {}
  static method() {}
  bound = () => this;
}
export function getService(): Service { return new Service(); }
-- ambient.d.ts --
declare const ambient: { method(): void; safe(this: void): void };
declare const expect: any;
declare const rs: any;
-- input.ts --
import { Service, getService } from './service';
const service = getService();
const detached = service.method;
const external = ambient.method;
const native = Math.floor;
const promiseMethod = Promise.all;
function constrained<T extends Service>(value: T) {
  const method = value.method;
}
function narrowed(value: Service | null) {
  if (value !== null) {
    const method = value.method;
  }
}
expect(service.method).toHaveBeenCalled();
expect(service.method).not.toThrow();
rs.mocked(service.method);
const safe = service.safe;
const bound = service.bound;
const ambientSafe = ambient.safe;
const computed = service['method'];
const staticMethod = Service.method;
const promise = Promise.resolve(service);
const thenable = { then(resolve: (value: Service) => void, reject: (error: unknown) => void) { resolve(service); } };
async function awaited() { const result = await promise; return result; }
`
	archive, err := txtarfs.Parse("unbound_method_capabilities.txtar", []byte(fixture))
	if err != nil {
		t.Fatal(err)
	}
	root := tspath.NormalizePath(archive.Materialize(t, ""))
	response, err := (&Handler{}).HandleLint(api.LintRequest{
		WorkingDirectory: root, ConfigDirectory: root, Files: []string{tspath.ResolvePath(root, "input.ts")},
		Config: json.RawMessage(`[{"plugins":["rstest"],"languageOptions":{"parserOptions":{"project":["./tsconfig.json"]}},"rules":{"rstest/unbound-method":"error"}}]`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if response.RuleCount != 1 || len(response.Diagnostics) != 8 {
		t.Fatalf("API capability: %+v", response)
	}
}

func TestHandleLintCanonicalFilesPreservesIncompleteOverlayOnExecuteOnlyDir(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("execute-only directory test requires non-root Unix")
	}
	physical, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := tspath.NormalizePath(physical)
	pkg := tspath.CombinePaths(root, "pkg")
	input := tspath.CombinePaths(pkg, "input.js")
	childConfig := tspath.CombinePaths(pkg, "rslint.config.js")
	writeProgramTestFiles(t, root, map[string]string{
		".git/HEAD":            "ref: refs/heads/main\n",
		"rslint.config.js":     "export default [];\n",
		"pkg/rslint.config.js": "export default [];\n",
		"pkg/.gitignore":       "input.js\n",
		"pkg/input.js":         "debugger;\n",
	})
	if err := os.Chmod(pkg, 0o111); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(pkg, 0o755) })
	if _, err := os.ReadDir(pkg); !os.IsPermission(err) {
		t.Skip("requires an execute-only directory and an unprivileged user")
	}
	for _, file := range []string{input, childConfig, tspath.CombinePaths(pkg, ".gitignore")} {
		if _, err := os.ReadFile(file); err != nil {
			t.Fatal(err)
		}
	}
	for _, useHint := range []bool{false, true} {
		t.Run(fmt.Sprintf("canonicalFiles=%v", useHint), func(t *testing.T) {
			var requested []string
			entries := mustAPIConfig(t, `[{"rules":{"no-debugger":"error"}}]`)
			requester := apiRequesterFunc(func(_ context.Context, kind ipc.MessageKind, payload any) (*ipc.Message, error) {
				switch kind {
				case api.KindLoadConfigs:
					load := payload.(discovery.ConfigLoadBatchRequest)
					response := discovery.ConfigLoadBatchResponse{TransactionID: load.TransactionID}
					for _, candidate := range load.Candidates {
						requested = append(requested, candidate.ConfigPath)
						response.Results = append(response.Results, discovery.ConfigLoadResult{
							ID: candidate.ID, Status: "loaded", Entries: entries,
						})
					}
					return ipc.NewMessage(ipc.KindResponse, 1, response)
				case api.KindActivateConfigs:
					activate := payload.(discovery.ConfigActivationRequest)
					return ipc.NewMessage(ipc.KindResponse, 1, discovery.ConfigActivationResponse{TransactionID: activate.TransactionID})
				default:
					return nil, fmt.Errorf("unexpected reverse request %q", kind)
				}
			})
			request := api.LintRequest{
				WorkingDirectory:    root,
				Files:               []string{input},
				FileScanDirectories: [][]string{{root}},
				FileContents:        map[string]string{input: "debugger;\n"},
				ConfigDiscovery:     &api.ConfigDiscoveryRequest{},
			}
			if useHint {
				request.CanonicalFiles = []string{input}
			}
			result, err := (&Handler{}).HandleLintWithContext(context.Background(), request, requester)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(requested, childConfig) {
				t.Errorf("requested configs = %v, missing %s", requested, childConfig)
			}
			if result.FileCount != 0 || len(result.Diagnostics) != 0 {
				t.Errorf("pkg/.gitignore should exclude pkg/input.js: files=%d diagnostics=%d", result.FileCount, len(result.Diagnostics))
			}
		})
	}
}

func TestHandleLintListOnlyDirInaccessibleGitMarkerKeepsParentGitignore(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("list-only directory test requires non-root Unix")
	}
	physical, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := tspath.NormalizePath(physical)
	dir := tspath.CombinePaths(root, "pkg")
	input := tspath.CombinePaths(dir, "input.js")
	marker := tspath.CombinePaths(dir, ".git")
	writeProgramTestFiles(t, root, map[string]string{
		".git/HEAD":     "ref: refs/heads/main\n",
		".gitignore":    "input.js\n",
		"pkg/.git/HEAD": "ref: refs/heads/main\n",
		"pkg/input.js":  "debugger;\n",
	})
	if err := os.Chmod(dir, 0o444); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	_, statErr := os.Stat(marker)
	fs := hostfs.NewOverlayVFS(projectfs.NewCachedDiskFS(), map[string]string{input: "debugger;\n"})
	listing := hostfs.VFSGetAccessibleEntriesWithCompleteness(fs, dir)
	if !slices.Contains(listing.Directories, ".git") || !os.IsPermission(statErr) {
		t.Skip("requires directory listing without search permission")
	}
	if hostfs.VFSDirectoryExists(fs, marker) || hostfs.VFSFileExists(fs, marker) {
		t.Fatal("expected the marker to be inaccessible")
	}
	for _, scanned := range []bool{false, true} {
		t.Run(fmt.Sprintf("scanned=%v", scanned), func(t *testing.T) {
			request := api.LintRequest{
				WorkingDirectory: root,
				ConfigDirectory:  root,
				Config:           json.RawMessage(`[{"rules":{"no-debugger":"error"}}]`),
				Files:            []string{input},
				FileContents:     map[string]string{input: "debugger;\n"},
			}
			if scanned {
				request.FileScanDirectories = [][]string{{root}}
			}
			result, err := (&Handler{}).HandleLint(request)
			if err != nil {
				t.Fatal(err)
			}
			if result.FileCount != 0 || len(result.Diagnostics) != 0 {
				t.Errorf("inaccessible marker reset parent .gitignore: files=%d diagnostics=%d", result.FileCount, len(result.Diagnostics))
			}
		})
	}
}

func (f apiRequesterFunc) NewRequestOutput(ctx context.Context) (*ipc.RequestOutput, error) {
	return ipc.NewRequestOutput(ctx), nil
}
func (f apiAttachmentRequesterFunc) NewRequestOutput(ctx context.Context) (*ipc.RequestOutput, error) {
	return ipc.NewRequestOutput(ctx), nil
}

func TestSingleFileAPINonFixUsesOneShotSingleCheckerPool(t *testing.T) {
	root := tspath.NormalizePath(t.TempDir())
	var fileList strings.Builder
	for i := range 64 {
		name := fmt.Sprintf("mod_%02d.ts", i)
		if i > 0 {
			fileList.WriteByte(',')
		}
		fmt.Fprintf(&fileList, "%q", name)
		content := fmt.Sprintf("export function fn%d(x: number): Promise<number> { return Promise.resolve(x + %d); }\n", i, i)
		if i == 0 {
			content += "fn0(1);\n"
		}
		if err := os.WriteFile(filepath.Join(filepath.FromSlash(root), name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	tsconfig := fmt.Sprintf(`{"compilerOptions":{"strict":true,"target":"esnext","module":"esnext","lib":["es2022"]},"files":[%s]}`, fileList.String())
	if err := os.WriteFile(filepath.Join(filepath.FromSlash(root), "tsconfig.json"), []byte(tsconfig), 0o644); err != nil {
		t.Fatal(err)
	}
	targetFile := tspath.ResolvePath(root, "mod_00.ts")
	cfgJSON := json.RawMessage(`[{"files":["**/*.ts"],"plugins":["@typescript-eslint"],"languageOptions":{"parserOptions":{"project":["./tsconfig.json"]}},"rules":{"@typescript-eslint/no-floating-promises":"error"}}]`)

	t.Run("non-fix lintFiles uses 1-checker reclaimable pool", func(t *testing.T) {
		var observed []*lintprogram.Program
		h := &Handler{
			onGenerationPrograms: func(programs []*lintprogram.Program) {
				observed = append(observed, programs...)
			},
		}
		resp, err := h.HandleLint(api.LintRequest{
			WorkingDirectory: root,
			ConfigDirectory:  root,
			Files:            []string{targetFile},
			Config:           cfgJSON,
		})
		if err != nil {
			t.Fatalf("HandleLint: %v", err)
		}
		if resp.FileCount != 1 || len(resp.Diagnostics) != 1 {
			t.Fatalf("unexpected lintFiles response: FileCount=%d Diagnostics=%d", resp.FileCount, len(resp.Diagnostics))
		}
		if len(observed) != 1 {
			t.Fatalf("expected 1 program, got %d", len(observed))
		}
		if !observed[0].HasReclaimableCheckerPool() {
			t.Fatal("expected non-fix API lintFiles to use reclaimableCheckerPool")
		}
		if got := observed[0].ConfiguredCheckerCount(); got != 1 {
			t.Fatalf("non-fix single-file ConfiguredCheckerCount = %d, want 1", got)
		}
	})

	t.Run("non-fix lintText via FileContents uses 1-checker reclaimable pool", func(t *testing.T) {
		var observed []*lintprogram.Program
		h := &Handler{
			onGenerationPrograms: func(programs []*lintprogram.Program) {
				observed = append(observed, programs...)
			},
		}
		resp, err := h.HandleLint(api.LintRequest{
			WorkingDirectory: root,
			ConfigDirectory:  root,
			Files:            []string{targetFile},
			FileContents: map[string]string{
				targetFile: "export function fn0(x: number): Promise<number> { return Promise.resolve(x); }\nfn0(2);\n",
			},
			Config: cfgJSON,
		})
		if err != nil {
			t.Fatalf("HandleLint: %v", err)
		}
		if resp.FileCount != 1 || len(resp.Diagnostics) != 1 {
			t.Fatalf("unexpected lintText response: FileCount=%d Diagnostics=%d", resp.FileCount, len(resp.Diagnostics))
		}
		if len(observed) != 1 || !observed[0].HasReclaimableCheckerPool() || observed[0].ConfiguredCheckerCount() != 1 {
			t.Fatalf("expected 1-checker reclaimable pool for non-fix lintText, got len=%d", len(observed))
		}
	})

	t.Run("fix request right-sizes single-file pool with checker reclamation enabled", func(t *testing.T) {
		var observed []*lintprogram.Program
		h := &Handler{
			onGenerationPrograms: func(programs []*lintprogram.Program) {
				observed = append(observed, programs...)
			},
		}
		_, err := h.HandleLint(api.LintRequest{
			WorkingDirectory: root,
			ConfigDirectory:  root,
			Files:            []string{targetFile},
			Fix:              true,
			Config:           cfgJSON,
		})
		if err != nil {
			t.Fatalf("HandleLint(Fix=true): %v", err)
		}
		if len(observed) == 0 {
			t.Fatal("expected at least 1 program for Fix=true")
		}
		for i, prog := range observed {
			if !prog.HasReclaimableCheckerPool() {
				t.Fatalf("program[%d] expected right-sized checker pool when Fix=true", i)
			}
			if got := prog.ConfiguredCheckerCount(); got != 1 {
				t.Fatalf("program[%d] Fix=true single-file ConfiguredCheckerCount = %d, want 1", i, got)
			}
		}
	})
}

func TestOverlayManifestFSPropagation(t *testing.T) {
	t.Parallel()

	pkgOverlay := hostfs.NewTypedOverlayVFS(osvfs.FS(), map[string]string{
		"/repo/pkg/package.json": `{"name":"pkg"}`,
	})
	plainOverlay := hostfs.NewTypedOverlayVFS(osvfs.FS(), map[string]string{
		"/repo/src/index.ts": "export {};",
	})

	t.Run("canonicalPathVFS", func(t *testing.T) {
		t.Parallel()
		var nilCanonical *canonicalPathVFS
		if hostfs.HasOverlayPackageJSON(nilCanonical) {
			t.Fatal("nil canonicalPathVFS must report false")
		}
		if hostfs.HasVirtualOverlayEntries(nilCanonical) {
			t.Fatal("nil canonicalPathVFS must report false for HasVirtualOverlayEntries")
		}
		if hostfs.HasOverlayPackageJSON(&canonicalPathVFS{FS: plainOverlay}) {
			t.Fatal("canonicalPathVFS without virtual package.json must report false")
		}
		if !hostfs.HasVirtualOverlayEntries(&canonicalPathVFS{FS: plainOverlay}) {
			t.Fatal("canonicalPathVFS wrapping plain virtual overlay must report true for HasVirtualOverlayEntries")
		}
		if !hostfs.HasOverlayPackageJSON(&canonicalPathVFS{FS: pkgOverlay}) {
			t.Fatal("canonicalPathVFS wrapping overlay package.json must report true")
		}
		if !hostfs.HasOverlayPackageJSON(&canonicalPathVFS{FS: projectfs.BundledFS(projectfs.CachedFS(pkgOverlay.Snapshot()))}) {
			t.Fatal("canonicalPathVFS wrapping bundled cached overlay package.json must report true")
		}
		if hostfs.HasVirtualOverlayEntries(&canonicalPathVFS{FS: osvfs.FS()}) {
			t.Fatal("canonicalPathVFS wrapping plain disk FS must report false for HasVirtualOverlayEntries")
		}

		// canonicalPathVFS forwards CachedAccessibleEntriesWithCompleteness to warmed
		// cached layers without bypassing overlays or overflowing on cycles.
		dir := tspath.NormalizePath(t.TempDir())
		writeProgramTestFiles(t, dir, map[string]string{"index.ts": "export const x = 1;\n"})
		rootedDir, ok := hostfs.RootedDirectoryPath(dir)
		if !ok {
			t.Fatalf("expected rooted directory path for %q", dir)
		}
		cachedDisk := projectfs.NewCachedDiskFS()
		canonical := &canonicalPathVFS{FS: cachedDisk}
		if _, hit := hostfs.CachedAccessibleEntriesWithCompleteness(canonical, rootedDir); hit {
			t.Fatal("cold canonicalPathVFS must report cache miss")
		}
		_ = hostfs.GetAccessibleEntriesWithCompleteness(cachedDisk, rootedDir)
		if entries, hit := hostfs.CachedAccessibleEntriesWithCompleteness(canonical, rootedDir); !hit || !entries.IsComplete() {
			t.Fatalf("warm canonicalPathVFS: got hit=%v complete=%v, want true, true", hit, entries.IsComplete())
		}
		if _, hit := hostfs.CachedAccessibleEntriesWithCompleteness(&canonicalPathVFS{FS: plainOverlay}, rootedDir); hit {
			t.Fatal("canonicalPathVFS over virtual overlay must report cache miss")
		}
		cyclicCanonical := &canonicalPathVFS{}
		cyclicCanonical.FS = cyclicCanonical
		if _, hit := hostfs.CachedAccessibleEntriesWithCompleteness(cyclicCanonical, rootedDir); hit {
			t.Fatal("cyclic canonicalPathVFS must terminate and report cache miss")
		}
	})

	t.Run("scopedOverrideVFS", func(t *testing.T) {
		t.Parallel()
		var nilScoped *scopedOverrideVFS
		if hostfs.HasOverlayPackageJSON(nilScoped) {
			t.Fatal("nil scopedOverrideVFS must report false")
		}
		if hostfs.HasVirtualOverlayEntries(nilScoped) {
			t.Fatal("nil scopedOverrideVFS must report false for HasVirtualOverlayEntries")
		}
		if hostfs.HasOverlayPackageJSON(newScopedOverrideVFS(osvfs.FS(), plainOverlay, nil, nil, nil, nil)) {
			t.Fatal("scopedOverrideVFS without virtual package.json must report false")
		}
		if !hostfs.HasVirtualOverlayEntries(newScopedOverrideVFS(osvfs.FS(), plainOverlay, nil, nil, nil, nil)) {
			t.Fatal("scopedOverrideVFS with plain baseOverlay must report true for HasVirtualOverlayEntries")
		}
		if !hostfs.HasOverlayPackageJSON(newScopedOverrideVFS(osvfs.FS(), pkgOverlay, nil, nil, nil, nil)) {
			t.Fatal("scopedOverrideVFS with package.json in baseOverlay must report true")
		}
		if !hostfs.HasOverlayPackageJSON(newScopedOverrideVFS(pkgOverlay, nil, nil, nil, nil, nil)) {
			t.Fatal("scopedOverrideVFS with package.json in underlying FS must report true")
		}
		withOverrideFile := newScopedOverrideVFS(
			osvfs.FS(),
			nil,
			nil,
			nil,
			map[string]selectedDirectBuffer{
				"/repo/src/a.ts": {path: "/repo/src/a.ts", content: "export const a = 1;"},
			},
			nil,
		)
		if !hostfs.HasVirtualOverlayEntries(withOverrideFile) {
			t.Fatal("scopedOverrideVFS with file in overrideView must report true for HasVirtualOverlayEntries")
		}
		withOverridePkg := newScopedOverrideVFS(
			osvfs.FS(),
			plainOverlay,
			nil,
			nil,
			map[string]selectedDirectBuffer{
				"/repo/pkg/package.json": {path: "/repo/pkg/package.json", content: `{"name":"override"}`},
			},
			nil,
		)
		if !hostfs.HasOverlayPackageJSON(withOverridePkg) {
			t.Fatal("scopedOverrideVFS with package.json in overrideView must report true")
		}
		cyclicScoped := &scopedOverrideVFS{}
		cyclicScoped.FS = cyclicScoped
		if hostfs.HasOverlayPackageJSON(cyclicScoped) {
			t.Fatal("cyclic scopedOverrideVFS must return false")
		}
		if hostfs.HasVirtualOverlayEntries(cyclicScoped) {
			t.Fatal("cyclic scopedOverrideVFS must return false for HasVirtualOverlayEntries")
		}
	})
}

func TestHandleLint_FrozenSourceMappingsAndTakeDiagnosticsPreserveOutput(t *testing.T) {
	root := t.TempDir()
	realPath := filepath.Join(root, "real.ts")
	aliasPath := filepath.Join(root, "alias.ts")
	const initialSource = "let value = 1;\nconsole.log(value);\n"
	const fixedSource = "const value = 1;\nconsole.log(value);\n"

	writeProgramTestFiles(t, root, map[string]string{
		"real.ts":       initialSource,
		"tsconfig.json": `{"compilerOptions":{"noLib":true},"files":["real.ts"]}`,
	})

	t.Run("native_only_lint_and_fix", func(t *testing.T) {
		cfg := json.RawMessage(`[{
			"files": ["**/*.ts"],
			"languageOptions": {"parserOptions": {"project": ["./tsconfig.json"]}},
			"rules": {
				"prefer-const": "error",
				"no-console": "warn"
			}
		}]`)

		lintResp, err := (&Handler{}).handleLint(context.Background(), api.LintRequest{
			Files:            []string{aliasPath},
			CanonicalFiles:   []string{realPath},
			FileContents:     map[string]string{aliasPath: initialSource},
			Config:           cfg,
			ConfigDirectory:  root,
			WorkingDirectory: root,
			Fix:              false,
		}, nil, nil)
		if err != nil {
			t.Fatalf("Fix=false failed: %v", err)
		}
		if lintResp.ErrorCount != 1 || lintResp.WarningCount != 1 || lintResp.FixableErrorCount != 1 || lintResp.FixableWarningCount != 0 {
			t.Fatalf("Fix=false counts = (err=%d warn=%d fixErr=%d fixWarn=%d), want (1, 1, 1, 0)",
				lintResp.ErrorCount, lintResp.WarningCount, lintResp.FixableErrorCount, lintResp.FixableWarningCount)
		}
		if len(lintResp.Diagnostics) != 2 ||
			lintResp.Diagnostics[0].RuleName != "prefer-const" || lintResp.Diagnostics[0].FilePath != "alias.ts" ||
			lintResp.Diagnostics[1].RuleName != "no-console" || lintResp.Diagnostics[1].FilePath != "alias.ts" {
			t.Fatalf("Fix=false diagnostics = %+v", lintResp.Diagnostics)
		}
		if !reflect.DeepEqual(lintResp.LintedFiles, []string{"alias.ts"}) {
			t.Fatalf("Fix=false LintedFiles = %v, want [alias.ts]", lintResp.LintedFiles)
		}
		if lintResp.Output != nil {
			t.Fatalf("Fix=false Output = %v, want nil", lintResp.Output)
		}

		fixResp, err := (&Handler{}).handleLint(context.Background(), api.LintRequest{
			Files:            []string{aliasPath},
			CanonicalFiles:   []string{realPath},
			FileContents:     map[string]string{aliasPath: initialSource},
			Config:           cfg,
			ConfigDirectory:  root,
			WorkingDirectory: root,
			Fix:              true,
		}, nil, nil)
		if err != nil {
			t.Fatalf("Fix=true failed: %v", err)
		}
		if fixResp.ErrorCount != 0 || fixResp.WarningCount != 1 || fixResp.FixableErrorCount != 0 {
			t.Fatalf("Fix=true counts = (err=%d warn=%d fixErr=%d), want (0, 1, 0)",
				fixResp.ErrorCount, fixResp.WarningCount, fixResp.FixableErrorCount)
		}
		if len(fixResp.Diagnostics) != 1 ||
			fixResp.Diagnostics[0].RuleName != "no-console" || fixResp.Diagnostics[0].FilePath != "alias.ts" {
			t.Fatalf("Fix=true diagnostics = %+v, want single no-console diagnostic on alias.ts", fixResp.Diagnostics)
		}
		if got := fixResp.Output["alias.ts"]; got != fixedSource {
			t.Fatalf("Fix=true Output[alias.ts] = %q, want %q", got, fixedSource)
		}
		if !reflect.DeepEqual(fixResp.LintedFiles, []string{"alias.ts"}) {
			t.Fatalf("Fix=true LintedFiles = %v, want [alias.ts]", fixResp.LintedFiles)
		}
	})

	t.Run("native_and_plugin_joined_lint_and_fix", func(t *testing.T) {
		cfg := json.RawMessage(`[{
			"files": ["**/*.ts"],
			"plugins": ["community"],
			"languageOptions": {"parserOptions": {"project": ["./tsconfig.json"]}},
			"rules": {
				"prefer-const": "error",
				"community/note": "warn"
			}
		}]`)
		dispatch := linter.EslintPluginDispatchFunc(func(_ context.Context, request linter.EslintPluginLintRequest) (*linter.EslintPluginLintResult, error) {
			results := make([]linter.EslintPluginFileResult, 0, len(request.Files))
			for _, f := range request.Files {
				results = append(results, linter.EslintPluginFileResult{
					FilePath: f.Path,
					Diagnostics: []linter.EslintPluginDiagnostic{{
						RuleName: "community/note",
						Message:  "plugin warning",
						StartPos: 0,
						EndPos:   3,
					}},
				})
			}
			return &linter.EslintPluginLintResult{Results: results}, nil
		})
		plugins := []api.EslintPluginEntry{{Prefix: "community", RuleNames: []string{"note"}}}

		lintResp, err := (&Handler{}).handleLint(context.Background(), api.LintRequest{
			Files:            []string{aliasPath},
			CanonicalFiles:   []string{realPath},
			FileContents:     map[string]string{aliasPath: initialSource},
			Config:           cfg,
			ConfigDirectory:  root,
			WorkingDirectory: root,
			EslintPlugins:    plugins,
			Fix:              false,
		}, dispatch, nil)
		if err != nil {
			t.Fatalf("joined Fix=false failed: %v", err)
		}
		if lintResp.ErrorCount != 1 || lintResp.WarningCount != 1 || len(lintResp.Diagnostics) != 2 {
			t.Fatalf("joined Fix=false = (err=%d warn=%d diags=%+v), want 1 error + 1 plugin warning",
				lintResp.ErrorCount, lintResp.WarningCount, lintResp.Diagnostics)
		}
		for _, diag := range lintResp.Diagnostics {
			if diag.FilePath != "alias.ts" {
				t.Fatalf("joined Fix=false diag FilePath = %q, want alias.ts", diag.FilePath)
			}
		}

		fixResp, err := (&Handler{}).handleLint(context.Background(), api.LintRequest{
			Files:            []string{aliasPath},
			CanonicalFiles:   []string{realPath},
			FileContents:     map[string]string{aliasPath: initialSource},
			Config:           cfg,
			ConfigDirectory:  root,
			WorkingDirectory: root,
			EslintPlugins:    plugins,
			Fix:              true,
		}, dispatch, nil)
		if err != nil {
			t.Fatalf("joined Fix=true failed: %v", err)
		}
		if fixResp.ErrorCount != 0 || fixResp.WarningCount != 1 || len(fixResp.Diagnostics) != 1 ||
			fixResp.Diagnostics[0].RuleName != "community/note" || fixResp.Diagnostics[0].FilePath != "alias.ts" {
			t.Fatalf("joined Fix=true = (err=%d warn=%d diags=%+v), want single plugin warning on alias.ts",
				fixResp.ErrorCount, fixResp.WarningCount, fixResp.Diagnostics)
		}
		if got := fixResp.Output["alias.ts"]; got != fixedSource {
			t.Fatalf("joined Fix=true Output[alias.ts] = %q, want %q", got, fixedSource)
		}
	})
}

type scopedOverrideStubFS struct {
	vfs.FS
	files     map[string]string
	realPaths map[string]string
	realpathN int
}

func (f *scopedOverrideStubFS) CaseSensitivity() tspath.CaseSensitivity { return tspath.CaseSensitive }

func (f *scopedOverrideStubFS) FileExists(path tspath.RootedFilePath) bool {
	_, ok := f.files[path.AsString()]
	return ok
}

func (f *scopedOverrideStubFS) ReadFile(path tspath.RootedFilePath) (string, bool) {
	src, ok := f.files[path.AsString()]
	return src, ok
}

func (f *scopedOverrideStubFS) Realpath(path tspath.RootedPath) tspath.RootedPath {
	f.realpathN++
	if rp, ok := f.realPaths[path.AsString()]; ok {
		return tspath.RootedPathFromAbsolute(rp)
	}
	return path
}

func TestScopedOverrideVFSFileExistsPositiveDiskFastPathAndRealpathFallback(t *testing.T) {
	t.Parallel()

	raw := &scopedOverrideStubFS{
		FS: osvfs.FS(),
		files: map[string]string{
			"/repo/disk.ts":         "export const disk = 1;",
			"/repo/link/on-disk.ts": "export const diskOld = 1;",
		},
		realPaths: map[string]string{
			"/repo/disk.ts":                  "/repo/disk.ts",
			"/repo/link/unsaved-override.ts": "/repo/real/unsaved-override.ts",
			"/repo/link/unsaved-base.ts":     "/repo/real/unsaved-base.ts",
			"/repo/link/on-disk.ts":          "/repo/real/on-disk.ts",
		},
	}
	baseOverlay := hostfs.NewTypedOverlayVFS(raw, map[string]string{
		"/repo/base-direct.ts":       "export const baseDirect = 1;",
		"/repo/real/unsaved-base.ts": "export const unsavedBase = 1;",
	})
	scoped := &scopedOverrideVFS{
		FS:          raw,
		baseOverlay: baseOverlay,
		overrideView: hostfs.OverlayVFS{
			VirtualFiles: map[string]string{
				"/repo/override-direct.ts":       "export const overrideDirect = 1;",
				"/repo/real/unsaved-override.ts": "export const unsavedOverride = 1;",
				"/repo/real/on-disk.ts":          "export const virtualOverride = 2;",
			},
		},
	}

	// Direct virtual hits (override & base) skip Realpath.
	if !scoped.FileExists("/repo/override-direct.ts") || !scoped.FileExists("/repo/base-direct.ts") {
		t.Fatal("FileExists(direct virtual) = false, want true")
	}
	if raw.realpathN != 0 {
		t.Fatalf("direct virtual FileExists called Realpath %d times, want 0", raw.realpathN)
	}

	// Existing disk file skips Realpath.
	if !scoped.FileExists("/repo/disk.ts") {
		t.Fatal("FileExists(disk) = false, want true")
	}
	if raw.realpathN != 0 {
		t.Fatalf("existing disk FileExists called Realpath %d times, want 0", raw.realpathN)
	}

	// Symlinked virtual files over missing disk paths fall back to Realpath.
	if !scoped.FileExists("/repo/link/unsaved-override.ts") {
		t.Fatal("FileExists(symlinked override virtual over missing disk) = false, want true")
	}
	if !scoped.FileExists("/repo/link/unsaved-base.ts") {
		t.Fatal("FileExists(symlinked base virtual over missing disk) = false, want true")
	}
	if raw.realpathN != 2 {
		t.Fatalf("disk-miss FileExists called Realpath %d times, want 2", raw.realpathN)
	}

	// Missing non-virtual file returns false after Realpath check.
	if scoped.FileExists("/repo/missing.ts") {
		t.Fatal("FileExists(missing) = true, want false")
	}
	if raw.realpathN != 3 {
		t.Fatalf("missing FileExists called Realpath %d times, want 3", raw.realpathN)
	}

	// Empty override and empty base skip Realpath even on disk miss.
	emptyScoped := &scopedOverrideVFS{FS: raw}
	if emptyScoped.FileExists("/repo/missing.ts") {
		t.Fatal("empty scopedOverrideVFS FileExists(missing) = true, want false")
	}
	if raw.realpathN != 3 {
		t.Fatalf("empty scopedOverrideVFS called Realpath %d times, want 3", raw.realpathN)
	}

	// ReadFile and Stat still resolve Realpath before disk when disk file exists.
	if text, ok := scoped.ReadFile("/repo/link/on-disk.ts"); !ok || text != "export const virtualOverride = 2;" {
		t.Fatalf("ReadFile(symlinked override over disk) = (%q, %v), want virtual override", text, ok)
	}
	if info := scoped.Stat("/repo/link/on-disk.ts"); info == nil || info.Size() != int64(len("export const virtualOverride = 2;")) {
		t.Fatalf("Stat(symlinked override over disk) = %v, want virtual size", info)
	}
}

func TestHandleLintSnapshotsInitialOverlayVFS(t *testing.T) {
	t.Parallel()

	for _, fix := range []bool{false, true} {
		t.Run(fmt.Sprintf("fix=%v", fix), func(t *testing.T) {
			t.Parallel()
			rawRoot := t.TempDir()
			if resolved, err := filepath.EvalSymlinks(rawRoot); err == nil {
				rawRoot = resolved
			}
			root := tspath.NormalizePath(rawRoot)
			filePath := tspath.ResolvePath(root, "src/index.ts")
			cfg := json.RawMessage(`[{"files":["src/**/*.ts"],"rules":{"no-var":"error"}}]`)

			var sawOverlay *hostfs.OverlayVFS
			var indexedSnapshot bool
			handler := &Handler{
				wrapSourceFS: func(fsys vfs.FS) vfs.FS {
					switch v := fsys.(type) {
					case *hostfs.OverlayVFS:
						sawOverlay = v
					case *trackingOverlayVFS:
						sawOverlay = v.OverlayVFS
					}
					if sawOverlay != nil {
						// A snapshotted OverlayVFS serves DirectoryExists from
						// its immutable snapshot index rather than rescanning
						// live map insertions.
						probeFile := tspath.ResolvePath(root, "__live_map_probe__/x.ts")
						probeDir := tspath.RootedDirectoryPathFromAbsolute(tspath.ResolvePath(root, "__live_map_probe__"))
						sawOverlay.VirtualFiles[probeFile] = "export {};"
						indexedSnapshot = !sawOverlay.DirectoryExists(probeDir)
						delete(sawOverlay.VirtualFiles, probeFile)
					}
					return fsys
				},
			}

			resp, err := handler.handleLint(context.Background(), api.LintRequest{
				Files:            []string{filePath},
				FileContents:     map[string]string{filePath: "var x = 1;\n"},
				Config:           cfg,
				ConfigDirectory:  root,
				WorkingDirectory: root,
				Fix:              fix,
			}, nil, nil)
			if err != nil {
				t.Fatalf("handleLint(fix=%v) failed: %v", fix, err)
			}
			if sawOverlay == nil {
				t.Fatalf("expected *hostfs.OverlayVFS for fix=%v", fix)
			}
			if !indexedSnapshot {
				t.Fatalf("initialOverlayFS for fix=%v was not snapshotted/indexed before wrapping", fix)
			}
			if fix {
				if got := resp.Output["src/index.ts"]; got != "let x = 1;\n" {
					t.Fatalf("fix output = %q, want %q", got, "let x = 1;\n")
				}
			} else if resp.ErrorCount != 1 {
				t.Fatalf("lint ErrorCount = %d, want 1", resp.ErrorCount)
			}
		})
	}
}
