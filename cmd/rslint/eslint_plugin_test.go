package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	rslintconfig "github.com/web-infra-dev/rslint/internal/config"
	configLint "github.com/web-infra-dev/rslint/internal/config/lint"
	"github.com/web-infra-dev/rslint/internal/config/target"
	"github.com/web-infra-dev/rslint/internal/linter"
	"github.com/web-infra-dev/rslint/internal/rules"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs/projectfs"
)

func newPluginLintResolverForTest(options configLint.ResolverOptions) *configLint.Resolver {
	options.Catalog = rules.All()
	configs := options.ConfigsByOwner
	if configs == nil {
		configs = map[string]rslintconfig.RslintConfig{
			options.ConfigDirectory: options.Config,
		}
	}
	options.PathSpaces = rslintconfig.NewPathSpaceSnapshot(configs, options.FS)
	return configLint.NewResolver(options)
}

func TestPluginConfigResolverUsesOwnerAsRoutingKey(t *testing.T) {
	configDirectory := tspath.NormalizePath(`C:\proj`)
	sourcePath := configDirectory + "/src/a.ts"
	configMap := map[string]rslintconfig.RslintConfig{
		configDirectory: {{
			Settings: rslintconfig.Settings{"owner": "go"},
			Rules:    rslintconfig.Rules{"no-debugger": "error"},
		}},
	}
	resolver := eslintPluginConfigResolver{
		lintResolver: newPluginLintResolverForTest(configLint.ResolverOptions{
			ConfigsByOwner: configMap,
			TargetsBySourcePath: map[string]target.File{
				sourcePath: pluginTargetForTest(sourcePath, configDirectory),
			},
		}),
	}

	resolved := resolver.resolve(sourcePath)
	if resolved.ConfigKey != configDirectory {
		t.Errorf("routing key = %q, want owner %q", resolved.ConfigKey, configDirectory)
	}
	if resolved.Settings["owner"] != "go" {
		t.Errorf("settings = %v, want the resolved owner config", resolved.Settings)
	}
}

func TestPluginConfigResolverPreservesResolutionModes(t *testing.T) {
	configMap := map[string]rslintconfig.RslintConfig{
		"/repo": {{Rules: rslintconfig.Rules{"no-debugger": "error"}}},
	}

	multi := eslintPluginConfigResolver{
		lintResolver: newPluginLintResolverForTest(configLint.ResolverOptions{
			ConfigsByOwner: configMap,
		}),
	}
	if got := multi.resolve("/elsewhere/a.ts"); got.ConfigKey != "" || got.LanguageOptions != nil || got.Settings != nil {
		t.Errorf("unbound multi-config source = %+v, want empty projection", got)
	}

	single := eslintPluginConfigResolver{
		lintResolver: newPluginLintResolverForTest(configLint.ResolverOptions{
			Config:          configMap["/repo"],
			ConfigDirectory: "/repo",
		}),
	}
	if got := single.resolve("/repo/a.ts").ConfigKey; got != "/repo" {
		t.Errorf("single-config routing key = %q, want /repo", got)
	}
}

func TestReportEslintPluginDispatchOutcome(t *testing.T) {
	var stderr strings.Builder
	writeEslintPluginDispatchOutcome(&stderr, linter.EslintPluginDispatchOutcome{
		Notices: []linter.EslintPluginProtocolNotice{
			{Kind: linter.EslintPluginMissingFileResult, FilePath: "/repo/a.ts"},
			{Kind: linter.EslintPluginUnconfiguredDiagnostic, FilePath: "/repo/b.ts", RuleName: "plugin/extra"},
		},
		DispatchError: errors.New("transport closed"),
	})
	if want := "rslint: plugin-lint returned no result for \"/repo/a.ts\"\n" +
		"rslint: plugin diagnostic for unconfigured rule \"plugin/extra\" in \"/repo/b.ts\"\n" +
		"rslint: eslint-plugin lint error: transport closed\n"; stderr.String() != want {
		t.Fatalf("stderr = %q, want %q", stderr.String(), want)
	}

	stderr.Reset()
	writeEslintPluginDispatchOutcome(&stderr, linter.EslintPluginDispatchOutcome{
		DispatchError: context.Canceled,
	})
	if stderr.Len() != 0 {
		t.Fatalf("cancellation stderr = %q, want none", stderr.String())
	}
}

func pluginTargetForTest(path string, configDirectory string) target.File {
	return target.File{
		PathIdentity:    rslintconfig.PathIdentity{Path: path, CanonicalPath: path},
		ConfigDirectory: configDirectory,
	}
}

func TestCLIPluginEditDemand_LintFixAndVerification(t *testing.T) {
	type observedDemand struct {
		collectFixes    bool
		suggestionsMode string
	}

	runCase := func(t *testing.T, fix bool, alwaysEmitFix bool) []observedDemand {
		t.Helper()
		dir := t.TempDir()
		filePath := filepath.Join(dir, "sample.ts")
		if err := os.WriteFile(filePath, []byte("const a = 0;\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		targetPath := tspath.NormalizePath(filePath)
		entries := rslintconfig.RslintConfig{{
			Files:   []string{"**/*.ts"},
			Plugins: []string{"mock"},
			Rules:   rslintconfig.Rules{"mock/rule": "error"},
		}}
		catalog := explicitConfigCatalogForTest(dir, entries)
		catalog.EslintPlugins = []rslintconfig.EslintPluginEntry{{
			Prefix:    "mock",
			RuleNames: []string{"rule"},
		}}

		var (
			mu       sync.Mutex
			observed []observedDemand
			round    int
		)
		code, stdout, stderr := runLintCommandWithDispatcherForTest(
			t,
			dir,
			lintArgs{
				ConfigCatalog:  catalog,
				AllowFiles:     []string{targetPath},
				Format:         "jsonline",
				NoColor:        true,
				SingleThreaded: true,
				Fix:            fix,
			},
			linter.EslintPluginDispatchFunc(func(_ context.Context, req linter.EslintPluginLintRequest) (*linter.EslintPluginLintResult, error) {
				mu.Lock()
				round++
				cur := round
				observed = append(observed, observedDemand{
					collectFixes:    req.CollectFixes,
					suggestionsMode: req.SuggestionsMode,
				})
				mu.Unlock()
				results := make([]linter.EslintPluginFileResult, len(req.Files))
				for i, f := range req.Files {
					fr := linter.EslintPluginFileResult{FilePath: f.Path}
					if alwaysEmitFix && req.CollectFixes {
						// Produce a fresh unique edit every round so autofix hits maxRounds
						// and triggers VerificationDemand on the final verification pass.
						replacement := fmt.Sprintf("const a = %d;\n", cur)
						prev := fmt.Sprintf("const a = %d;\n", cur-1)
						fr.Diagnostics = []linter.EslintPluginDiagnostic{{
							RuleName: "mock/rule",
							Message:  "keep changing",
							StartPos: 0,
							EndPos:   len(prev),
							Fixes:    []linter.EslintPluginFix{{Range: [2]int{0, len(prev)}, Text: replacement}},
						}}
					} else if cur == 1 && req.CollectFixes {
						fr.Diagnostics = []linter.EslintPluginDiagnostic{{
							RuleName: "mock/rule",
							Message:  "fix once",
							StartPos: 0,
							EndPos:   12,
							Fixes:    []linter.EslintPluginFix{{Range: [2]int{0, 12}, Text: "const b = 1;"}},
						}}
					}
					results[i] = fr
				}
				return &linter.EslintPluginLintResult{Results: results}, nil
			}),
		)
		if !alwaysEmitFix && code != 0 {
			t.Fatalf("unexpected CLI exit code %d: stdout=%q stderr=%q", code, stdout, stderr)
		}
		return observed
	}

	t.Run("lint without fix", func(t *testing.T) {
		got := runCase(t, false, false)
		if len(got) != 1 || got[0] != (observedDemand{collectFixes: false, suggestionsMode: linter.SuggestionsModeOff}) {
			t.Fatalf("lint demands = %+v, want [{false off}]", got)
		}
	})

	t.Run("fix single round disables suggestions", func(t *testing.T) {
		got := runCase(t, true, false)
		if len(got) != 2 {
			t.Fatalf("fix demands = %+v, want 2 rounds", got)
		}
		for i, d := range got {
			if !d.collectFixes || d.suggestionsMode != linter.SuggestionsModeOff {
				t.Fatalf("round %d demand = %+v, want {collectFixes:true suggestionsMode:off}", i, d)
			}
		}
	})

	t.Run("fix verification round disables both fixes and suggestions", func(t *testing.T) {
		got := runCase(t, true, true)
		if len(got) < 2 {
			t.Fatalf("expected multiple rounds plus verification, got %+v", got)
		}
		for i, d := range got[:len(got)-1] {
			if !d.collectFixes || d.suggestionsMode != linter.SuggestionsModeOff {
				t.Fatalf("autofix round %d demand = %+v, want {collectFixes:true suggestionsMode:off}", i, d)
			}
		}
		last := got[len(got)-1]
		if last.collectFixes || last.suggestionsMode != linter.SuggestionsModeOff {
			t.Fatalf("verification round demand = %+v, want {collectFixes:false suggestionsMode:off}", last)
		}
	})
}

func TestCLISkipSourceBindingPredicateAndExecution(t *testing.T) {
	t.Run("predicate_classifies_plugin_only_native_mixed_overrides_and_shadowed", func(t *testing.T) {
		const root = "/repo"
		plugins := []rslintconfig.EslintPluginEntry{
			{
				Prefix:    "community",
				RuleNames: []string{"custom"},
			},
			{
				// Shadow an existing native plugin rule ("import/no-unresolved"):
				// native rules take precedence over shadowed plugin declarations,
				// so the predicate must NOT skip binding for files enabling it.
				Prefix:    "import",
				RuleNames: []string{"no-unresolved"},
			},
		}
		catalog, _ := rules.All().ForESLintPlugins(plugins)
		entries := rslintconfig.RslintConfig{
			{
				Files:   []string{"**/*.js", "**/*.ts"},
				Plugins: []string{"community"},
				Rules:   rslintconfig.Rules{"community/custom": "error"},
			},
			{
				Files: []string{"src/native.ts"},
				Rules: rslintconfig.Rules{"no-debugger": "error"},
			},
			{
				Files:   []string{"src/shadowed.ts"},
				Plugins: []string{"import"},
				Rules:   rslintconfig.Rules{"import/no-unresolved": "error"},
			},
			{
				Files: []string{"src/turned_off.ts"},
				Rules: rslintconfig.Rules{"no-debugger": "error"},
			},
			{
				Files: []string{"src/turned_off.ts"},
				Rules: rslintconfig.Rules{"no-debugger": "off"},
			},
			{
				Files: []string{"src/zero_rules.ts"},
				Rules: rslintconfig.Rules{"community/custom": "off"},
			},
		}
		pathSpaces := rslintconfig.NewPathSpaceSnapshot(map[string]rslintconfig.RslintConfig{root: entries}, nil)
		resolver := configLint.NewResolver(configLint.ResolverOptions{
			Config:               entries,
			ConfigDirectory:      root,
			DefaultRootDirectory: root,
			Catalog:              catalog,
			PathSpaces:           pathSpaces,
		})
		predicate := resolver.SkipSourceBindingPredicate()
		if predicate == nil {
			t.Fatal("expected non-nil predicate")
		}
		cases := []struct {
			path string
			want bool
		}{
			{path: root + "/src/plugin_only.js", want: true},
			{path: root + "/src/native.ts", want: false},
			{path: root + "/src/shadowed.ts", want: false},
			{path: root + "/src/turned_off.ts", want: true},
			{path: root + "/src/zero_rules.ts", want: true},
		}
		for _, tc := range cases {
			tf := pluginTargetForTest(tc.path, root)
			if got := predicate(tf); got != tc.want {
				t.Errorf("predicate(%q) = %v, want %v", tc.path, got, tc.want)
			}
		}
	})

	t.Run("pure_plugin_only_streamed_with_syntax_typeservice_projection", func(t *testing.T) {
		const totalFiles = 200
		dir := t.TempDir()
		paths := make([]string, totalFiles)
		for i := range totalFiles {
			rel := fmt.Sprintf("f_%03d.ts", i)
			full := filepath.Join(dir, rel)
			src := fmt.Sprintf("export const item%d: number = %d;\n", i, i)
			if err := os.WriteFile(full, []byte(src), 0o644); err != nil {
				t.Fatal(err)
			}
			paths[i] = tspath.NormalizePath(full)
		}
		entries := rslintconfig.RslintConfig{{
			Files:   []string{"**/*.ts"},
			Plugins: []string{"mock"},
			Rules:   rslintconfig.Rules{"mock/rule": "error"},
		}}
		catalog := explicitConfigCatalogForTest(dir, entries)
		catalog.EslintPlugins = []rslintconfig.EslintPluginEntry{{
			Prefix:    "mock",
			RuleNames: []string{"rule"},
		}}

		var projectedCount atomic.Int32
		code, stdout, stderr := runLintCommandWithDispatcherForTest(
			t,
			dir,
			lintArgs{
				ConfigCatalog: catalog,
				AllowFiles:    paths,
				Format:        "jsonline",
				NoColor:       true,
			},
			linter.EslintPluginDispatchFunc(func(ctx context.Context, req linter.EslintPluginLintRequest) (*linter.EslintPluginLintResult, error) {
				results := make([]linter.EslintPluginFileResult, len(req.Files))
				for i, f := range req.Files {
					results[i] = linter.EslintPluginFileResult{FilePath: f.Path}
					if i == 0 && f.TypeServices != nil {
						name := f.TypeServices.Binding.SourceFileName
						res, err := linter.QueryEslintPluginTypes(ctx, linter.EslintPluginTypeRequest{
							Session:    f.TypeServices.Session,
							Generation: f.TypeServices.Binding.Generation,
							Open:       true,
							Projection: &name,
						})
						if err != nil {
							return nil, fmt.Errorf("syntax projection fallback failed for %s: %w", f.Path, err)
						}
						if res == nil || res.Descriptor == nil || res.Projection == nil || len(res.Projection.Tree) == 0 {
							return nil, fmt.Errorf("incomplete syntax projection for %s: %+v", f.Path, res)
						}
						projectedCount.Add(1)
					}
				}
				return &linter.EslintPluginLintResult{Results: results}, nil
			}),
		)
		if code != 0 || stderr != "" || strings.TrimSpace(stdout) != "" {
			t.Fatalf("streamed plugin-only CLI: code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
		if projectedCount.Load() == 0 {
			t.Fatal("expected syntax-only typeservice fallback projection to execute")
		}
	})

	t.Run("mixed_native_and_plugin_and_cli_rule_override", func(t *testing.T) {
		dir := t.TempDir()
		pluginOnlyFile := filepath.Join(dir, "plugin_only.ts")
		nativeFile := filepath.Join(dir, "native.ts")
		if err := os.WriteFile(pluginOnlyFile, []byte("const unusedPlugin = 1;\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(nativeFile, []byte("const unusedNative = 1;\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		pluginOnlyPath := tspath.NormalizePath(pluginOnlyFile)
		nativePath := tspath.NormalizePath(nativeFile)

		entries := rslintconfig.RslintConfig{
			{
				Files:   []string{"**/*.ts"},
				Plugins: []string{"mock"},
				Rules:   rslintconfig.Rules{"mock/rule": "error"},
			},
			{
				Files: []string{"native.ts"},
				Rules: rslintconfig.Rules{"no-unused-vars": "error"},
			},
		}
		catalog := explicitConfigCatalogForTest(dir, entries)
		catalog.EslintPlugins = []rslintconfig.EslintPluginEntry{{
			Prefix:    "mock",
			RuleNames: []string{"rule"},
		}}

		dispatch := linter.EslintPluginDispatchFunc(func(_ context.Context, req linter.EslintPluginLintRequest) (*linter.EslintPluginLintResult, error) {
			results := make([]linter.EslintPluginFileResult, len(req.Files))
			for i, f := range req.Files {
				results[i] = linter.EslintPluginFileResult{
					FilePath: f.Path,
					Diagnostics: []linter.EslintPluginDiagnostic{{
						RuleName: "mock/rule",
						Message:  "plugin hit",
						StartPos: 0,
						EndPos:   5,
					}},
				}
			}
			return &linter.EslintPluginLintResult{Results: results}, nil
		})

		// Mixed config: native no-unused-vars (requires binder/scopes) runs on
		// native.ts while mock/rule runs on both files.
		code, stdout, stderr := runLintCommandWithDispatcherForTest(t, dir, lintArgs{
			ConfigCatalog: catalog,
			AllowFiles:    []string{pluginOnlyPath, nativePath},
			Format:        "jsonline",
			NoColor:       true,
		}, dispatch)
		if code != 1 || stderr != "" {
			t.Fatalf("mixed CLI: code=%d stderr=%q stdout=%q", code, stderr, stdout)
		}
		var sawNativeUnused, sawPluginOnPluginOnly, sawPluginOnNative bool
		for _, line := range strings.Split(strings.TrimSpace(stdout), "\n") {
			var row struct {
				RuleName string `json:"ruleName"`
				FilePath string `json:"filePath"`
			}
			if err := json.Unmarshal([]byte(line), &row); err != nil {
				t.Fatalf("invalid jsonline %q: %v", line, err)
			}
			if row.RuleName == "no-unused-vars" && row.FilePath == "native.ts" {
				sawNativeUnused = true
			}
			if row.RuleName == "mock/rule" && row.FilePath == "plugin_only.ts" {
				sawPluginOnPluginOnly = true
			}
			if row.RuleName == "mock/rule" && row.FilePath == "native.ts" {
				sawPluginOnNative = true
			}
		}
		if !sawNativeUnused || !sawPluginOnPluginOnly || !sawPluginOnNative {
			t.Fatalf("missing expected mixed diagnostics (native=%v pluginOnly=%v pluginNative=%v): %s",
				sawNativeUnused, sawPluginOnPluginOnly, sawPluginOnNative, stdout)
		}

		// Pure plugin-only config + --rule no-unused-vars:error override must
		// NOT skip binding and must report no-unused-vars on plugin_only.ts.
		pluginOnlyEntries := rslintconfig.RslintConfig{{
			Files:   []string{"**/*.ts"},
			Plugins: []string{"mock"},
			Rules:   rslintconfig.Rules{"mock/rule": "error"},
		}}
		overrideCatalog := explicitConfigCatalogForTest(dir, pluginOnlyEntries)
		overrideCatalog.EslintPlugins = catalog.EslintPlugins
		code, stdout, stderr = runLintCommandWithDispatcherForTest(t, dir, lintArgs{
			ConfigCatalog: overrideCatalog,
			AllowFiles:    []string{pluginOnlyPath},
			RuleFlags:     []string{"no-unused-vars:error"},
			Format:        "jsonline",
			NoColor:       true,
		}, dispatch)
		if code != 1 || stderr != "" {
			t.Fatalf("override CLI: code=%d stderr=%q stdout=%q", code, stderr, stdout)
		}
		if !strings.Contains(stdout, `"ruleName":"no-unused-vars"`) {
			t.Fatalf("expected --rule no-unused-vars:error diagnostic on plugin_only.ts, got: %s", stdout)
		}
	})

	t.Run("type_check_with_plugin_rules_skips_source_only_binding_and_reports_type_errors", func(t *testing.T) {
		dir := t.TempDir()
		writeProgramTestFiles(t, dir, map[string]string{
			"package.json":                       `{"name":"tc-mixed","type":"module"}`,
			"node_modules/lazy-pkg/package.json": `{"name":"lazy-pkg","main":"./index.js"}`,
			"node_modules/lazy-pkg/index.js":     "export const v = 1;\n",
			"tsconfig.json":                      `{"compilerOptions":{"strict":true},"files":["typed.ts"]}`,
			"typed.ts":                           "export const num: number = 'not-a-number';\n",
			"unbound.ts":                         "import { v } from 'lazy-pkg';\nexport const ok = v;\n",
		})
		typedPath := tspath.NormalizePath(filepath.Join(dir, "typed.ts"))
		unboundPath := tspath.NormalizePath(filepath.Join(dir, "unbound.ts"))
		probeFS := &commandProbeCountingFS{FS: projectfs.NewCachedDiskFS()}
		entries := rslintconfig.RslintConfig{{
			Files:           []string{"**/*.ts"},
			Plugins:         []string{"mock"},
			LanguageOptions: &rslintconfig.LanguageOptions{ParserOptions: &rslintconfig.ParserOptions{Project: rslintconfig.ProjectPaths{"./tsconfig.json"}}},
			Rules:           rslintconfig.Rules{"mock/rule": "warn"},
		}}
		catalog := explicitConfigCatalogForTest(dir, entries)
		catalog.EslintPlugins = []rslintconfig.EslintPluginEntry{{
			Prefix:    "mock",
			RuleNames: []string{"rule"},
		}}
		var syntaxProjected atomic.Int32
		code, stdout, stderr := runLintCommandWithDispatcherForTest(t, dir, lintArgs{
			ConfigCatalog: catalog,
			AllowFiles:    []string{typedPath, unboundPath},
			TypeCheck:     true,
			Format:        "jsonline",
			NoColor:       true,
			FS:            probeFS,
		}, linter.EslintPluginDispatchFunc(func(ctx context.Context, req linter.EslintPluginLintRequest) (*linter.EslintPluginLintResult, error) {
			results := make([]linter.EslintPluginFileResult, len(req.Files))
			for i, f := range req.Files {
				results[i] = linter.EslintPluginFileResult{FilePath: f.Path}
				if f.Path == unboundPath && f.TypeServices != nil {
					name := f.TypeServices.Binding.SourceFileName
					res, err := linter.QueryEslintPluginTypes(ctx, linter.EslintPluginTypeRequest{
						Session:    f.TypeServices.Session,
						Generation: f.TypeServices.Binding.Generation,
						Open:       true,
						Projection: &name,
					})
					if err != nil {
						return nil, fmt.Errorf("syntax projection failed for %s: %w", f.Path, err)
					}
					if res != nil && res.Projection != nil && len(res.Projection.Tree) > 0 {
						syntaxProjected.Add(1)
					}
				}
			}
			return &linter.EslintPluginLintResult{Results: results}, nil
		}))
		if code != 1 || stderr != "" {
			t.Fatalf("--type-check + plugin CLI: code=%d stderr=%q stdout=%q", code, stderr, stdout)
		}
		if !strings.Contains(stdout, `"ruleName":"TypeScript(TS2322)"`) {
			t.Fatalf("expected TS2322 diagnostic from --type-check, got: %s", stdout)
		}
		if syntaxProjected.Load() == 0 {
			t.Fatal("expected syntax projection fallback on unbound source-only target under --type-check")
		}
		for _, probed := range probeFS.snapshot() {
			if strings.Contains(probed, "node_modules/lazy-pkg") {
				t.Fatalf("source-only target under --type-check eagerly probed %q", probed)
			}
		}
	})
}
