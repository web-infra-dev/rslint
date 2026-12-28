package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	rslintconfig "github.com/web-infra-dev/rslint/internal/config"
	configLint "github.com/web-infra-dev/rslint/internal/config/lint"
	"github.com/web-infra-dev/rslint/internal/config/target"
	"github.com/web-infra-dev/rslint/internal/linter"
	"github.com/web-infra-dev/rslint/internal/rules"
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
