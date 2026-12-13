package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/cachedvfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	rslintconfig "github.com/web-infra-dev/rslint/internal/config"
	"github.com/web-infra-dev/rslint/internal/linter"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/program/loader"
	"github.com/web-infra-dev/rslint/internal/testutil/txtarfs"
)

func TestCLIGenerationProviderTransfersInitialOwnership(t *testing.T) {
	loaded := loader.LoadResult{Programs: []*program.Program{
		program.NewFromCompiler(createTestProgram(t, map[string]string{"source.ts": "const value = 1;"})),
	}}
	fsys := osvfs.FS()
	provider := &cliGenerationProvider{
		initial: func(context.Context) (loader.LoadResult, vfs.FS, error) { return loaded, fsys, nil },
		generation: func(binding loader.LoadResult, generationFS vfs.FS) linter.Generation {
			if generationFS != fsys {
				t.Fatal("generation lost its filesystem")
			}
			return linter.Generation{Native: linter.NativeGeneration{Programs: binding.Programs}}
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := provider.AcquireGeneration(ctx, linter.SourceSnapshot{}); !errors.Is(err, context.Canceled) || provider.initial == nil {
		t.Fatalf("canceled acquisition changed initial ownership: %v", err)
	}
	generation, release, err := provider.AcquireGeneration(context.Background(), linter.SourceSnapshot{})
	if err != nil || release != nil || provider.initial != nil {
		t.Fatalf("initial acquisition = release:%v error:%v", release != nil, err)
	}
	if generation.Native.Programs[0] != loaded.Programs[0] || len(generation.Native.Programs[0].SourceFiles()) == 0 {
		t.Fatal("ownership transfer invalidated published Program artifacts")
	}
	var rebuilds int
	wantErr := errors.New("rebuild failure")
	provider.rebuild = func(_ context.Context, snapshot linter.SourceSnapshot) (loader.LoadResult, vfs.FS, error) {
		if !snapshot.Empty() {
			t.Fatal("unexpected rebuild snapshot")
		}
		rebuilds++
		return loaded, fsys, wantErr
	}
	if _, _, err := provider.AcquireGeneration(context.Background(), linter.SourceSnapshot{}); !errors.Is(err, wantErr) {
		t.Fatalf("rebuild error = %v", err)
	}
	wantErr = nil
	if _, _, err := provider.AcquireGeneration(context.Background(), linter.SourceSnapshot{}); err != nil || rebuilds != 2 || provider.initial != nil {
		t.Fatalf("released initial generation was reused: rebuilds=%d error=%v", rebuilds, err)
	}
}

type lintTargetContractDiagnostic struct {
	RuleName string `json:"ruleName"`
	FilePath string `json:"filePath"`
}

func writeLintTargetContractFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for relative, content := range files {
		fileName := filepath.Join(root, filepath.FromSlash(relative))
		if err := os.MkdirAll(filepath.Dir(fileName), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", filepath.Dir(fileName), err)
		}
		if err := os.WriteFile(fileName, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", fileName, err)
		}
	}
}

func parseLintTargetContractDiagnostics(t *testing.T, stdout string) []lintTargetContractDiagnostic {
	t.Helper()
	var diagnostics []lintTargetContractDiagnostic
	scanner := bufio.NewScanner(strings.NewReader(stdout))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var diagnostic lintTargetContractDiagnostic
		if err := json.Unmarshal([]byte(line), &diagnostic); err != nil {
			t.Fatalf("decode JSONLine diagnostic %q: %v", line, err)
		}
		diagnostics = append(diagnostics, diagnostic)
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("scan JSONLine diagnostics: %v", err)
	}
	return diagnostics
}

func lintTargetContractPaths(
	t *testing.T,
	cwd string,
	diagnostics []lintTargetContractDiagnostic,
	matchRule func(string) bool,
) []string {
	t.Helper()
	paths := make([]string, 0, len(diagnostics))
	for _, diagnostic := range diagnostics {
		if !matchRule(diagnostic.RuleName) {
			continue
		}
		fileName := filepath.FromSlash(diagnostic.FilePath)
		if !filepath.IsAbs(fileName) {
			fileName = filepath.Join(cwd, fileName)
		}
		paths = append(paths, tspath.NormalizePath(fileName))
	}
	sort.Strings(paths)
	return paths
}

func TestCLINoArgsUsesDefaultScriptExtensions(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"source.js":   "debugger;\n",
		"source.mjs":  "debugger;\n",
		"source.cjs":  "debugger;\n",
		"source.jsx":  "debugger;\n",
		"source.ts":   "debugger;\n",
		"source.mts":  "debugger;\n",
		"source.cts":  "debugger;\n",
		"source.tsx":  "debugger;\n",
		"source.css":  "debugger;\n",
		"source.json": "debugger;\n",
	}
	writeLintTargetContractFiles(t, dir, files)

	code, stdout, stderr := runLintCommandForTest(t, dir, lintArgs{
		ConfigCatalog: explicitConfigCatalogForTest(dir, rslintconfig.RslintConfig{{
			Rules: rslintconfig.Rules{"no-debugger": "error"},
		}}),
		Format:         "default",
		NoColor:        true,
		SingleThreaded: true,
	})
	if code != 1 {
		t.Fatalf("default-extension lint exit code = %d, want 1; stdout=%q stderr=%q", code, stdout, stderr)
	}

	for _, extension := range []string{".js", ".mjs", ".cjs", ".jsx", ".ts", ".mts", ".cts", ".tsx"} {
		if !strings.Contains(stdout, "source"+extension+":") {
			t.Errorf("default scan missed source%s: stdout=%q stderr=%q", extension, stdout, stderr)
		}
	}
	for _, extension := range []string{".css", ".json"} {
		if strings.Contains(stdout, "source"+extension+":") {
			t.Errorf("default scan linted unsupported source%s: stdout=%q stderr=%q", extension, stdout, stderr)
		}
	}
	if !strings.Contains(stdout, "(8 files, 1 rule, 1 thread)") {
		t.Fatalf("default scan did not lint exactly 8 script files: stdout=%q stderr=%q", stdout, stderr)
	}
}

func TestCLITypeCheckKeepsLintTargetsAndChecksWholeProject(t *testing.T) {
	dir := t.TempDir()
	writeLintTargetContractFiles(t, dir, map[string]string{
		"tsconfig.json": `{
			"compilerOptions": {"strict": true},
			"files": ["selected.ts", "unselected.ts"]
		}`,
		"selected.ts":   "debugger;\nexport const selected = true;\n",
		"unselected.ts": "debugger;\nexport const broken: number = 'value';\n",
	})
	selected := tspath.NormalizePath(filepath.Join(dir, "selected.ts"))
	unselected := tspath.NormalizePath(filepath.Join(dir, "unselected.ts"))

	run := func(t *testing.T, typeCheck bool) []lintTargetContractDiagnostic {
		t.Helper()
		args := lintArgs{
			ConfigCatalog: explicitConfigCatalogForTest(dir, rslintconfig.RslintConfig{{
				Files: []string{"**/*.ts"},
				LanguageOptions: &rslintconfig.LanguageOptions{
					ParserOptions: &rslintconfig.ParserOptions{
						Project: rslintconfig.ProjectPaths{"./tsconfig.json"},
					},
				},
				Rules: rslintconfig.Rules{"no-debugger": "error"},
			}}),
			Positional:     []string{"selected*.ts"},
			Format:         "jsonline",
			NoColor:        true,
			SingleThreaded: true,
			TypeCheck:      typeCheck,
		}
		t.Chdir(dir)
		args.FS = bundled.WrapFS(cachedvfs.From(osvfs.FS()))
		if err := prepareCLIInputs(context.Background(), &args); err != nil {
			t.Fatal(err)
		}
		code, stdout, stderr := runLintCommandForTest(t, dir, args)
		if code != 1 {
			t.Fatalf("typeCheck=%v exit code = %d, want 1; stdout=%q stderr=%q", typeCheck, code, stdout, stderr)
		}
		return parseLintTargetContractDiagnostics(t, stdout)
	}

	plainDiagnostics := run(t, false)
	typeCheckDiagnostics := run(t, true)
	wantLintTargets := []string{selected}
	for name, diagnostics := range map[string][]lintTargetContractDiagnostic{
		"plain":      plainDiagnostics,
		"type-check": typeCheckDiagnostics,
	} {
		got := lintTargetContractPaths(t, dir, diagnostics, func(ruleName string) bool {
			return ruleName == "no-debugger"
		})
		if !slices.Equal(got, wantLintTargets) {
			t.Fatalf("%s no-debugger targets = %v, want %v", name, got, wantLintTargets)
		}
	}

	plainTypeCheckPaths := lintTargetContractPaths(t, dir, plainDiagnostics, func(ruleName string) bool {
		return strings.HasPrefix(ruleName, "TypeScript(TS")
	})
	if len(plainTypeCheckPaths) != 0 {
		t.Fatalf("plain lint unexpectedly reported project diagnostics: diagnostics=%+v", plainDiagnostics)
	}
	typeCheckPaths := lintTargetContractPaths(t, dir, typeCheckDiagnostics, func(ruleName string) bool {
		return strings.HasPrefix(ruleName, "TypeScript(TS")
	})
	if !slices.Equal(typeCheckPaths, []string{unselected}) {
		t.Fatalf("--type-check project diagnostic targets = %v, want [%s]: diagnostics=%+v", typeCheckPaths, unselected, typeCheckDiagnostics)
	}
	if !slices.ContainsFunc(typeCheckDiagnostics, func(diagnostic lintTargetContractDiagnostic) bool {
		return diagnostic.RuleName == "TypeScript(TS2322)"
	}) {
		t.Fatalf("--type-check did not report TS2322 from the unselected tsconfig file: diagnostics=%+v", typeCheckDiagnostics)
	}
}

func TestCLIFixOnlyWritesSelectedTargets(t *testing.T) {
	dir := t.TempDir()
	writeLintTargetContractFiles(t, dir, map[string]string{
		"selected.js":   "var selected = 1;\nexport { selected };\n",
		"unselected.js": "var unselected = 1;\nexport { unselected };\n",
	})
	selected := tspath.NormalizePath(filepath.Join(dir, "selected.js"))
	unselected := filepath.Join(dir, "unselected.js")

	args := lintArgs{
		ConfigCatalog: explicitConfigCatalogForTest(dir, rslintconfig.RslintConfig{{
			Files: []string{"**/*.js"},
			Rules: rslintconfig.Rules{"no-var": "error"},
		}}),
		Positional:     []string{"selected*.js", "select*.js", "selected.js"},
		Fix:            true,
		Format:         "jsonline",
		NoColor:        true,
		SingleThreaded: true,
	}
	t.Chdir(dir)
	args.FS = bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	if err := prepareCLIInputs(context.Background(), &args); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr := runLintCommandForTest(t, dir, args)
	if code != 0 || stdout != "" {
		t.Fatalf("targeted fix failed: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	selectedContent, err := os.ReadFile(selected)
	if err != nil {
		t.Fatalf("read selected file: %v", err)
	}
	if strings.Contains(string(selectedContent), "var selected") {
		t.Fatalf("selected file was not fixed: %q", selectedContent)
	}
	unselectedContent, err := os.ReadFile(unselected)
	if err != nil {
		t.Fatalf("read unselected file: %v", err)
	}
	if string(unselectedContent) != "var unselected = 1;\nexport { unselected };\n" {
		t.Fatalf("--fix changed an unselected file: %q", unselectedContent)
	}
}

func TestCLIImportOnlyGapKeepsTypeCheckScope(t *testing.T) {
	dir := tspath.NormalizePath(txtarfs.MustParseFile(t, "testdata/project_membership.txtar").Materialize(t, ""))
	for _, service := range []bool{false, true} {
		options := &rslintconfig.ParserOptions{Project: rslintconfig.ProjectPaths{"./tsconfig.json"}}
		if service {
			options = &rslintconfig.ParserOptions{ProjectService: rslintconfig.BoolPtr(true)}
		}
		config := rslintconfig.RslintConfig{{
			Files: []string{"**/*.ts"}, Plugins: []string{"@typescript-eslint"},
			LanguageOptions: &rslintconfig.LanguageOptions{ParserOptions: options},
			Rules:           rslintconfig.Rules{"no-debugger": "error", "@typescript-eslint/no-unnecessary-condition": "error"},
		}}
		for _, mode := range []string{"plain", "type-check", "type-check-only"} {
			for _, scope := range []string{"default", "directory", "file", "overlap"} {
				name := "explicit/"
				if service {
					name = "service/"
				}
				t.Run(name+mode+"/"+scope, func(t *testing.T) {
					args := lintArgs{ConfigCatalog: explicitConfigCatalogForTest(dir, config),
						TypeCheck: mode != "plain", TypeCheckOnly: mode == "type-check-only", Format: "jsonline", NoColor: true,
					}
					wantSyntax, wantTyped, wantTS := 2, 1, 0
					if mode != "plain" {
						wantTS = 1
					}
					switch scope {
					case "directory":
						args.AllowDirs = []string{dir}
					case "file":
						args.AllowFiles = []string{tspath.ResolvePath(dir, "gap.ts")}
						wantSyntax, wantTyped = 1, 0
						if service {
							wantTS = 0
						}
					case "overlap":
						args.AllowDirs = []string{dir}
						args.AllowFiles = []string{tspath.ResolvePath(dir, "gap.ts")}
					}
					if mode == "type-check-only" {
						wantSyntax, wantTyped = 0, 0
					}
					code, stdout, stderr := runLintCommandForTest(t, dir, args)
					diagnostics := parseLintTargetContractDiagnostics(t, stdout)
					counts := make(map[string]int)
					for _, diagnostic := range diagnostics {
						counts[diagnostic.RuleName]++
						if diagnostic.RuleName == "@typescript-eslint/no-unnecessary-condition" && strings.HasSuffix(diagnostic.FilePath, "gap.ts") {
							t.Fatal("import-only gap ran a type-aware lint rule")
						}
					}
					wantExit := 1
					if wantSyntax+wantTyped+wantTS == 0 {
						wantExit = 0
					}
					if code != wantExit || len(diagnostics) != wantSyntax+wantTyped+wantTS || counts["no-debugger"] != wantSyntax || counts["@typescript-eslint/no-unnecessary-condition"] != wantTyped || counts["TypeScript(TS2322)"] != wantTS {
						t.Fatalf("exit=%d diagnostics=%+v stderr=%q; want syntax=%d typed=%d TS=%d", code, diagnostics, stderr, wantSyntax, wantTyped, wantTS)
					}
				})
			}
		}
	}
}

func TestCLIUnsupportedExplicitFileWarnings(t *testing.T) {
	dir := txtarfs.MustParseFile(t, "testdata/explicit_files.txtar").Materialize(t, "")
	t.Chdir(dir)
	// Project service keeps target planning active even in type-check-only mode.
	config := rslintconfig.RslintConfig{
		{Ignores: []string{"ignored.md"}},
		{
			LanguageOptions: &rslintconfig.LanguageOptions{ParserOptions: &rslintconfig.ParserOptions{
				ProjectService: rslintconfig.BoolPtr(true),
			}},
			Rules: rslintconfig.Rules{"no-debugger": "error"},
		},
	}

	runPositional := func(t *testing.T, positional []string, typeCheckOnly bool) (int, string, string) {
		t.Helper()
		args := lintArgs{
			ConfigCatalog:  explicitConfigCatalogForTest(dir, config),
			Positional:     positional,
			Format:         "jsonline",
			NoColor:        true,
			SingleThreaded: true,
			TypeCheck:      typeCheckOnly,
			TypeCheckOnly:  typeCheckOnly,
			MaxWarnings:    0,
			FS:             bundled.WrapFS(cachedvfs.From(osvfs.FS())),
		}
		if err := prepareCLIInputs(context.Background(), &args); err != nil {
			t.Fatal(err)
		}
		return runLintCommandForTest(t, dir, args)
	}

	t.Run("literal unsupported file warns without failing max-warnings", func(t *testing.T) {
		code, stdout, stderr := runPositional(t, []string{"src/ok.ts", "README.md", "ignored.md", "gitignored.md", "missing.md"}, false)
		got := strings.Split(strings.TrimSuffix(stderr, "\n"), "\n")
		slices.Sort(got)
		want := []string{
			"warning: README.md is an unsupported file type, skipping",
			"warning: gitignored.md is ignored because of a matching ignore pattern",
			"warning: ignored.md is ignored because of a matching ignore pattern",
			"warning: missing.md was not found, skipping",
		}
		if code != 0 || stdout != "" || !slices.Equal(got, want) {
			t.Fatalf("code=%d stdout=%q stderr=%q, want exit 0 with only %q on stderr", code, stdout, stderr, want)
		}
	})

	t.Run("glob and directory inputs skip unsupported files silently", func(t *testing.T) {
		code, stdout, stderr := runPositional(t, []string{"*.md", "docs"}, false)
		if code != 0 || stdout != "" || stderr != "" {
			t.Fatalf("glob/dir unsupported scan = code=%d stdout=%q stderr=%q, want silent exit 0", code, stdout, stderr)
		}
	})

	t.Run("a literal overlapping a glob warns once with no lintable targets", func(t *testing.T) {
		code, stdout, stderr := runPositional(t, []string{"*.md", "README.md"}, false)
		if code != 0 || stdout != "" || stderr != "warning: README.md is an unsupported file type, skipping\n" {
			t.Fatalf("overlapping inputs = code=%d stdout=%q stderr=%q, want one notice", code, stdout, stderr)
		}
	})

	t.Run("type-check-only suppresses unsupported file warning", func(t *testing.T) {
		code, stdout, stderr := runPositional(t, []string{"README.md"}, true)
		if code != 0 || stdout != "" || stderr != "" {
			t.Fatalf("--type-check-only unsupported file = code=%d stdout=%q stderr=%q, want silent exit 0", code, stdout, stderr)
		}
	})
}
