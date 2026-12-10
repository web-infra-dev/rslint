package linter

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/collections"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/cachedvfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"

	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

func TestAutofixPipelineOwnsMemoryRoundsAndReobservesSnapshots(t *testing.T) {
	root := tspath.NormalizePath(t.TempDir())
	provider := &pipelineAutofixProvider{
		t:        t,
		root:     root,
		fileName: tspath.ResolvePath(root, "source.ts"),
		initial:  "a",
		next:     map[string]string{"a": "b", "b": "c"},
	}
	result, err := RunPipeline(context.Background(), NewAutofixRequest(
		GenerationProviderFunc(func(ctx context.Context, snapshot SourceSnapshot) (Generation, ReleaseFunc, error) {
			generation, release, err := provider.AcquireGeneration(ctx, snapshot)
			if snapshot.Empty() {
				generation.ProgramRootIdentities = []string{provider.fileName}
			}
			return generation, release, err
		}),
		ObservationPolicy{Demand: ArtifactDemand{Native: rule.EditDemandAutofix}},
		AutofixPolicy{},
		nil,
	))
	if err != nil {
		t.Fatal(err)
	}
	applied, ok := result.AppliedFixes()
	if !ok || !applied.Verified || len(applied.Rounds) != 2 ||
		provider.acquisitions != 3 || strings.Join(provider.observed, ",") != "a,b,c" {
		t.Fatalf("result/provider = %+v / %+v", applied, provider)
	}
	if len(applied.FinalChanges) != 1 || applied.FinalChanges[0].Before != "a" || applied.FinalChanges[0].After != "c" {
		t.Fatalf("final in-memory delta = %+v", applied.FinalChanges)
	}
	if applied.Rounds[0].AppliedDiagnostics != 1 || applied.Rounds[1].AppliedDiagnostics != 1 {
		t.Fatalf("applied diagnostic counts = %+v", applied.Rounds)
	}
	if len(applied.Initial.ProgramRootIdentities) != 1 || applied.Initial.ProgramRootIdentities[0] != provider.fileName ||
		applied.Last.ProgramRootIdentities != nil {
		t.Fatalf("initial root metadata leaked into rebuilt observations: initial=%v last=%v", applied.Initial.ProgramRootIdentities, applied.Last.ProgramRootIdentities)
	}
}

func TestAutofixSyntaxGateStopsBeforeAfterNativePluginDispatch(t *testing.T) {
	root := tspath.NormalizePath(t.TempDir())
	provider := &pipelineAutofixProvider{
		t:        t,
		root:     root,
		fileName: tspath.ResolvePath(root, "source.ts"),
		initial:  "const value = ;",
		next:     map[string]string{},
		rules: func(string) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{Name: "plugin/check", IsEslintPluginRule: true}}
		},
	}
	dispatches := 0
	result, err := RunPipeline(context.Background(), NewAutofixRequest(
		provider,
		ObservationPolicy{
			Demand: ArtifactDemand{
				Native: rule.EditDemandAutofix,
				Plugin: rule.EditDemandAutofix,
			},
			Plugin:        PluginAfterNativeJoined,
			PluginFailure: PluginDiscardOnFailure,
		},
		AutofixPolicy{StopOnTargetSyntaxErrors: true},
		EslintPluginDispatchFunc(func(context.Context, EslintPluginLintRequest) (*EslintPluginLintResult, error) {
			dispatches++
			return &EslintPluginLintResult{}, nil
		}),
	))
	if err != nil {
		t.Fatal(err)
	}
	applied, ok := result.AppliedFixes()
	if !ok || !applied.Verified || len(applied.Rounds) != 0 || !result.Observation.Native.HasTargetSyntaxErrors {
		t.Fatalf("syntax-gated applied result = %+v", applied)
	}
	if dispatches != 0 {
		t.Fatalf("plugin dispatches after target syntax error = %d, want 0", dispatches)
	}
}

func TestAutofixSyntaxGateStopsConcurrentPluginBeforeDispatch(t *testing.T) {
	root := tspath.NormalizePath(t.TempDir())
	brokenPath := tspath.ResolvePath(root, "broken.ts")
	pluginPath := tspath.ResolvePath(root, "plugin.ts")
	generation := Generation{
		Native: NativeGeneration{
			Programs: []*program.Program{
				pipelineTestProgram(t, root, brokenPath, "const value = ;"),
				pipelineTestProgram(t, root, pluginPath, "const value = 1;"),
			},
			TargetsByProgram: [][]string{{brokenPath}, {pluginPath}},
			SingleThreaded:   true,
			RulesForFile: func(source *ast.SourceFile) []rule.ConfiguredRule {
				if source.FileName().AsString() != pluginPath {
					return nil
				}
				return []rule.ConfiguredRule{{Name: "plugin/fix", IsEslintPluginRule: true}}
			},
		},
		Target: TargetProjection{ReadText: func(_ string, source ast.SourceFileLike) (string, error) {
			return source.Text(), nil
		}},
		Plugin: &PluginGeneration{},
	}
	dispatches := 0
	result, err := RunPipeline(context.Background(), NewAutofixRequest(
		pipelineTestProvider(generation, nil),
		ObservationPolicy{
			Demand: ArtifactDemand{Plugin: rule.EditDemandAutofix},
			Plugin: PluginConcurrentJoined,
		},
		autofixPolicyForTest(1, AutofixPolicy{StopOnTargetSyntaxErrors: true}),
		EslintPluginDispatchFunc(func(context.Context, EslintPluginLintRequest) (*EslintPluginLintResult, error) {
			dispatches++
			return &EslintPluginLintResult{}, nil
		}),
	))
	if err != nil {
		t.Fatal(err)
	}
	applied, ok := result.AppliedFixes()
	if !ok || !applied.Verified || len(applied.Rounds) != 0 ||
		!result.Observation.Native.HasTargetSyntaxErrors || dispatches != 0 {
		t.Fatalf("syntax-gated result/dispatches = %+v/%d", applied, dispatches)
	}
}

func TestAutofixUsesProductRoundLimitThenVerifiesOnce(t *testing.T) {
	root := tspath.NormalizePath(t.TempDir())
	next := make(map[string]string, maxFixRounds)
	for round := range maxFixRounds {
		next[strconv.Itoa(round)] = strconv.Itoa(round + 1)
	}
	var fixArtifactBuilds atomic.Int32
	provider := &pipelineAutofixProvider{
		t:        t,
		root:     root,
		fileName: tspath.ResolvePath(root, "source.ts"),
		initial:  "0",
		next:     next,
		rules: func(string) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name: "native/demand-probe",
				Run: func(ruleCtx rule.RuleContext) rule.RuleListeners {
					probeRange := core.NewTextRange(0, 0)
					ruleCtx.ReportRangeWithDeferredFixes(
						probeRange,
						rule.RuleMessage{Description: "probe"},
						func() []rule.RuleFix {
							fixArtifactBuilds.Add(1)
							return nil
						},
					)
					return nil
				},
			}}
		},
	}
	result, err := RunPipeline(context.Background(), NewAutofixRequest(
		provider,
		ObservationPolicy{Demand: ArtifactDemand{Native: rule.EditDemandAutofix}},
		AutofixPolicy{
			VerifyAfterLastRound: true,
			VerificationDemand: ArtifactDemand{
				Native:      rule.EditDemandSuggestion,
				LintedFiles: true,
			},
		},
		nil,
	))
	if err != nil {
		t.Fatal(err)
	}
	applied, ok := result.AppliedFixes()
	if !ok || !applied.Verified || len(applied.Rounds) != maxFixRounds || applied.Last.Index != maxFixRounds {
		t.Fatalf("applied result = %+v", applied)
	}
	if applied.Initial.Native.Files != nil || len(applied.Last.Native.Files) != 1 {
		t.Fatalf(
			"per-observation linted-file demand = initial:%+v verification:%+v",
			applied.Initial.Native.Files,
			applied.Last.Native.Files,
		)
	}
	if provider.acquisitions != maxFixRounds+1 || provider.observed[len(provider.observed)-1] != strconv.Itoa(maxFixRounds) {
		t.Fatalf("provider acquisitions/observations = %d/%+v", provider.acquisitions, provider.observed)
	}
	if fixArtifactBuilds.Load() != maxFixRounds {
		t.Fatalf("autofix artifact builds = %d, want %d; final verification demand was not isolated", fixArtifactBuilds.Load(), maxFixRounds)
	}
}

func TestAutofixCanStopAtRoundLimitWithoutVerification(t *testing.T) {
	root := tspath.NormalizePath(t.TempDir())
	provider := &pipelineAutofixProvider{
		t:        t,
		root:     root,
		fileName: tspath.ResolvePath(root, "source.ts"),
		initial:  "a",
		next:     map[string]string{"a": "b", "b": "c", "c": "d"},
	}
	result, err := RunPipeline(context.Background(), NewAutofixRequest(
		provider,
		ObservationPolicy{Demand: ArtifactDemand{Native: rule.EditDemandAutofix}},
		autofixPolicyForTest(2, AutofixPolicy{}),
		nil,
	))
	if err != nil {
		t.Fatal(err)
	}
	applied, ok := result.AppliedFixes()
	if !ok || applied.Verified || len(applied.Rounds) != 2 || applied.Last.Index != 1 {
		t.Fatalf("unverified applied result = %+v", applied)
	}
	if provider.acquisitions != 2 || strings.Join(provider.observed, ",") != "a,b" ||
		len(applied.FinalChanges) != 1 || applied.FinalChanges[0].After != "c" {
		t.Fatalf("provider/result = %+v / %+v", provider, applied)
	}
}

func TestAutofixRestoredInitialReusesInitialObservation(t *testing.T) {
	root := tspath.NormalizePath(t.TempDir())
	provider := &pipelineAutofixProvider{
		t:        t,
		root:     root,
		fileName: tspath.ResolvePath(root, "source.ts"),
		initial:  "a",
		next:     map[string]string{"a": "b", "b": "a"},
	}
	result, err := RunPipeline(context.Background(), NewAutofixRequest(
		provider,
		ObservationPolicy{Demand: ArtifactDemand{Native: rule.EditDemandAutofix}},
		autofixPolicyForTest(3, AutofixPolicy{}),
		nil,
	))
	if err != nil {
		t.Fatal(err)
	}
	applied, ok := result.AppliedFixes()
	if !ok || !applied.Verified || len(applied.Rounds) != 2 || !applied.Rounds[1].RestoredInitial ||
		applied.Last.Index != applied.Initial.Index || result.Observation.Index != 0 || len(applied.FinalChanges) != 0 ||
		len(applied.FinalSources) != 1 || applied.FinalSources[0].Path != provider.fileName || applied.FinalSources[0].Text != "a" {
		t.Fatalf("restored applied result/provider = %+v / %+v", applied, provider)
	}
	if provider.acquisitions != 2 || strings.Join(provider.observed, ",") != "a,b" {
		t.Fatalf("restored cycle provider = %+v", provider)
	}
	initial := applied.Initial.Native.Diagnostics[0].SourceFile
	last := applied.Last.Native.Diagnostics[0].SourceFile
	if initial != last || last.Text() != "a" {
		t.Fatal("restored observation lost its initial diagnostic source")
	}
	if _, retained := last.(*ast.SourceFile); retained {
		t.Fatal("restored observation retained its initial compiler AST")
	}
}

func TestAutofixSameTextFixConsumesRound(t *testing.T) {
	root := tspath.NormalizePath(t.TempDir())
	provider := &pipelineAutofixProvider{
		t:        t,
		root:     root,
		fileName: tspath.ResolvePath(root, "source.ts"),
		initial:  "a",
		next:     map[string]string{"a": "a"},
	}
	result, err := RunPipeline(context.Background(), NewAutofixRequest(
		provider,
		ObservationPolicy{Demand: ArtifactDemand{Native: rule.EditDemandAutofix}},
		autofixPolicyForTest(1, AutofixPolicy{}),
		nil,
	))
	if err != nil {
		t.Fatal(err)
	}
	applied, ok := result.AppliedFixes()
	if !ok || !applied.Verified || len(applied.Rounds) != 1 || len(applied.FinalChanges) != 0 ||
		len(applied.FinalSources) != 1 || applied.FinalSources[0].Text != "a" ||
		len(applied.Rounds[0].ChangedPaths) != 1 || applied.Rounds[0].AppliedDiagnostics != 1 {
		t.Fatalf("same-text applied result/provider = %+v / %+v", applied, provider)
	}
}

func TestAutofixFinalSourcesIncludePartiallyRestoredFiles(t *testing.T) {
	state := newAutofixState()
	if _, err := state.apply([]FileChange{
		{Path: "a.js", Before: "a", After: "b", AppliedDiagnostics: 1},
		{Path: "b.js", Before: "x", After: "y", AppliedDiagnostics: 1},
	}); err != nil {
		t.Fatal(err)
	}
	round, err := state.apply([]FileChange{
		{Path: "a.js", Before: "b", After: "a", AppliedDiagnostics: 1},
	})
	if err != nil {
		t.Fatal(err)
	}
	if round.RestoredInitial {
		t.Fatal("one restored file must not hide another file's remaining change")
	}
	changes := state.finalChanges()
	if len(changes) != 1 || changes[0].Path != "b.js" || changes[0].After != "y" {
		t.Fatalf("net changes = %+v, want only b.js", changes)
	}
	sources := state.finalSources()
	if len(sources) != 2 ||
		sources[0] != (SourceFileSnapshot{Path: "a.js", Text: "a"}) ||
		sources[1] != (SourceFileSnapshot{Path: "b.js", Text: "y"}) {
		t.Fatalf("final fixed sources = %+v", sources)
	}
}

func TestAutofixRejectsRoundLimitAboveProductBound(t *testing.T) {
	provider := &pipelineAutofixProvider{}
	_, err := RunPipeline(context.Background(), NewAutofixRequest(
		provider,
		ObservationPolicy{Demand: ArtifactDemand{Native: rule.EditDemandAutofix}},
		autofixPolicyForTest(maxFixRounds+1, AutofixPolicy{}),
		nil,
	))
	if err == nil || !strings.Contains(err.Error(), "product safety bound") {
		t.Fatalf("round bound error = %v", err)
	}
	if provider.acquisitions != 0 {
		t.Fatalf("invalid request acquired %d generations", provider.acquisitions)
	}
}

func TestAutofixReobserveFailurePreservesLastSuccessfulObservation(t *testing.T) {
	root := tspath.NormalizePath(t.TempDir())
	nativeFinished := make(chan struct{})
	provider := &pipelineAutofixProvider{
		t:        t,
		root:     root,
		fileName: tspath.ResolvePath(root, "source.ts"),
		initial:  "a",
		next:     map[string]string{"a": "b"},
		rules: func(content string) []rule.ConfiguredRule {
			rules := []rule.ConfiguredRule{{Name: "plugin/check", IsEslintPluginRule: true}}
			if content == "b" {
				rules = append(rules, rule.ConfiguredRule{
					Name: "native/second-only",
					Run: func(rule.RuleContext) rule.RuleListeners {
						close(nativeFinished)
						return nil
					},
				})
			}
			return rules
		},
	}
	committer := &pipelineFinalChangeRecorder{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var dispatches atomic.Int32
	result, err := RunPipeline(ctx, NewAutofixRequestWithCommitter(
		provider,
		committer,
		ObservationPolicy{
			Demand: ArtifactDemand{
				Native: rule.EditDemandAutofix,
				Plugin: rule.EditDemandAutofix,
			},
			Plugin:        PluginConcurrentJoined,
			PluginFailure: PluginDiscardOnFailure,
		},
		autofixPolicyForTest(1, AutofixPolicy{VerifyAfterLastRound: true}),
		EslintPluginDispatchFunc(func(dispatchCtx context.Context, request EslintPluginLintRequest) (*EslintPluginLintResult, error) {
			if dispatches.Add(1) == 2 {
				<-nativeFinished
				cancel()
				return nil, dispatchCtx.Err()
			}
			return &EslintPluginLintResult{Results: []EslintPluginFileResult{{
				FilePath: request.Files[0].Path,
			}}}, nil
		}),
	))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("pipeline error = %v, want context.Canceled", err)
	}
	applied, ok := result.AppliedFixes()
	if !ok || applied.Verified || applied.Last.Index != 0 || result.Observation.Index != 0 ||
		len(applied.FinalChanges) != 1 || applied.FinalChanges[0].After != "b" || committer.commits != 0 {
		t.Fatalf("applied result = %+v, observation=%+v", applied, result.Observation)
	}
	records := result.PluginOutcomes()
	if len(records) != 2 || records[1].Observation != 1 || !errors.Is(records[1].DispatchError, context.Canceled) {
		t.Fatalf("plugin records = %+v, want failed observation 1 retained", records)
	}
	if _, leaked := result.ExecutedRules()["native/second-only"]; leaked {
		t.Fatal("failed re-observation polluted successful rule aggregation")
	}
}

func TestAutofixRejectsProviderThatIgnoresMemorySnapshot(t *testing.T) {
	root := tspath.NormalizePath(t.TempDir())
	fileName := tspath.ResolvePath(root, "source.ts")
	generation := pipelineTestGeneration(t, root, fileName, "a", []rule.ConfiguredRule{{
		Name: "native/fix",
		Run: func(ruleCtx rule.RuleContext) rule.RuleListeners {
			textRange := core.NewTextRange(0, 1)
			ruleCtx.ReportRangeWithFixes(textRange, rule.RuleMessage{Description: "fix"}, rule.RuleFix{Range: textRange, Text: "b"})
			return nil
		},
	}}, nil)
	acquisitions := 0
	provider := GenerationProviderFunc(func(context.Context, SourceSnapshot) (Generation, ReleaseFunc, error) {
		acquisitions++
		return generation, nil, nil
	})
	result, err := RunPipeline(context.Background(), NewAutofixRequest(
		provider,
		ObservationPolicy{Demand: ArtifactDemand{Native: rule.EditDemandAutofix}},
		autofixPolicyForTest(2, AutofixPolicy{}),
		nil,
	))
	if err == nil || !strings.Contains(err.Error(), "did not materialize in-memory target") {
		t.Fatalf("stale generation error = %v", err)
	}
	applied, ok := result.AppliedFixes()
	if !ok || acquisitions != 2 || len(applied.FinalChanges) != 1 || applied.FinalChanges[0].After != "b" {
		t.Fatalf("stale provider result/acquisitions = %+v/%d", applied, acquisitions)
	}
}

func snapshotOverlayMap(snapshot SourceSnapshot) map[string]string {
	files := snapshot.Files()
	if len(files) == 0 {
		return nil
	}
	m := make(map[string]string, len(files))
	for _, f := range files {
		m[tspath.NormalizePath(f.Path)] = f.Text
	}
	return m
}

func TestAutofixDirtyConeSkipsUntouchedProgramsAndPureSyntaxFiles(t *testing.T) {
	root := tspath.NormalizePath(t.TempDir())
	writeFiles := func(files map[string]string) {
		for rel, content := range files {
			full := tspath.ResolvePath(root, rel)
			if err := os.MkdirAll(tspath.GetDirectoryPath(full), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	writeFiles(map[string]string{
		"pkg-a/tsconfig.json": `{"compilerOptions":{"strict":true},"files":["a1.ts","a2.ts"]}`,
		"pkg-a/a1.ts":         "export let a1 = 1;\n",
		"pkg-a/a2.ts":         "import { a1 } from './a1';\nexport const a2 = a1;\n",
		"pkg-b/tsconfig.json": `{"compilerOptions":{"strict":true},"files":["b1.ts"]}`,
		"pkg-b/b1.ts":         "export const b1: string = 123;\n",
		"scripts/c1.js":       "let c1 = 1;\n",
		"scripts/c2.js":       "// eslint-disable-next-line test/fix-let\nlet suppressed = 1;\nexport const keepWarn = 2;\n",
		"scripts/c3.js":       "export const c3 = 3;\n",
	})

	a1Path := tspath.ResolvePath(root, "pkg-a/a1.ts")
	a2Path := tspath.ResolvePath(root, "pkg-a/a2.ts")
	b1Path := tspath.ResolvePath(root, "pkg-b/b1.ts")
	c1Path := tspath.ResolvePath(root, "scripts/c1.js")
	c2Path := tspath.ResolvePath(root, "scripts/c2.js")
	c3Path := tspath.ResolvePath(root, "scripts/c3.js")

	baseFS := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	parseCache := utils.NewParseCache()

	var countsMu sync.Mutex
	ruleRuns := make(map[string]int)
	recordRun := func(path string) {
		countsMu.Lock()
		ruleRuns[tspath.NormalizePath(path)]++
		countsMu.Unlock()
	}

	configured := []rule.ConfiguredRule{
		{
			Name:     "test/fix-let",
			Severity: rule.SeverityError,
			Run: func(ctx rule.RuleContext) rule.RuleListeners {
				recordRun(ctx.SourceFile.FileName().AsString())
				text := ctx.SourceFile.Text()
				if idx := strings.Index(text, "let "); idx >= 0 {
					r := core.NewTextRange(idx, idx+3)
					ctx.ReportRangeWithFixes(r, rule.RuleMessage{Id: "let", Description: "use const"}, rule.RuleFix{
						Range: r,
						Text:  "const",
					})
				}
				return nil
			},
		},
		{
			Name:     "test/unfixable-marker",
			Severity: rule.SeverityWarning,
			Run: func(ctx rule.RuleContext) rule.RuleListeners {
				text := ctx.SourceFile.Text()
				if strings.Contains(text, "b1:") || strings.Contains(text, "keepWarn") {
					ctx.ReportRange(core.NewTextRange(0, 6), rule.RuleMessage{Id: "warn", Description: "marker"})
				}
				return nil
			},
		},
	}

	provider := GenerationProviderFunc(func(_ context.Context, snapshot SourceSnapshot) (Generation, ReleaseFunc, error) {
		overrides := snapshotOverlayMap(snapshot)
		fsys := baseFS
		makeHost := func(cwd string) *utils.ParseCache {
			if len(overrides) == 0 {
				return nil
			}
			ov := utils.NewTypedOverlayVFS(baseFS, overrides)
			fsys = ov
			return parseCache.OverlaySources(ov)
		}
		view := makeHost(root)
		hostFor := func(cwd string) (vfs.FS, *utils.ParseCache) {
			return fsys, view
		}
		buildTyped := func(pkgDir string) *program.Program {
			fsView, ovView := hostFor(pkgDir)
			baseHost := utils.CreateCompilerHost(pkgDir, fsView)
			host := utils.WithParseCache(baseHost, parseCache)
			if ovView != nil {
				host = utils.WithCompilerCaches(baseHost, parseCache, ovView)
			}
			cp, err := utils.CreateProgram(true, fsView, pkgDir, "tsconfig.json", host)
			if err != nil {
				t.Fatalf("CreateProgram(%s): %v", pkgDir, err)
			}
			return wrapTestPrograms(cp)[0]
		}
		progA := buildTyped(tspath.ResolvePath(root, "pkg-a"))
		progB := buildTyped(tspath.ResolvePath(root, "pkg-b"))

		baseRootHost := utils.CreateCompilerHost(root, fsys)
		rootHost := utils.WithParseCache(baseRootHost, parseCache)
		if view != nil {
			rootHost = utils.WithCompilerCaches(baseRootHost, parseCache, view)
		}
		progC, err := program.NewFromRoots(program.RootOptions{
			RootFileNames:   []string{c1Path, c2Path, c3Path},
			Host:            rootHost,
			CompilerOptions: &core.CompilerOptions{},
			SingleThreaded:  true,
		})
		if err != nil {
			t.Fatalf("NewFromRoots: %v", err)
		}
		parseCache.RetainOnlyFileGroups([][]*ast.SourceFile{
			progA.SourceFiles(),
			progB.SourceFiles(),
			progC.SourceFiles(),
		})
		return Generation{
			Native: NativeGeneration{
				Programs:         []*program.Program{progA, progB, progC},
				TargetsByProgram: [][]string{{a1Path, a2Path}, {b1Path}, {c1Path, c2Path, c3Path}},
				SingleThreaded:   true,
				TypeCheck:        true,
				Cwd:              root,
				RulesForFile:     func(*ast.SourceFile) []rule.ConfiguredRule { return configured },
			},
			Target: TargetProjection{
				ReadText: func(path string, source ast.SourceFileLike) (string, error) {
					return utils.RestoreSourceBOM(fsys, path, source.Text())
				},
			},
		}, nil, nil
	})

	result, err := RunPipeline(context.Background(), NewAutofixRequest(
		provider,
		ObservationPolicy{Demand: ArtifactDemand{Native: rule.EditDemandAutofix}},
		AutofixPolicy{
			VerifyAfterLastRound: true,
			VerificationDemand:   ArtifactDemand{Native: rule.EditDemandNone},
		},
		nil,
	))
	if err != nil {
		t.Fatalf("RunPipeline: %v", err)
	}
	applied, ok := result.AppliedFixes()
	if !ok || !applied.Verified || len(applied.Rounds) != 1 {
		t.Fatalf("applied fixes = %+v", applied)
	}

	// Touched typed Program A must re-evaluate BOTH a1.ts and untouched sibling a2.ts.
	if ruleRuns[a1Path] != 2 || ruleRuns[a2Path] != 2 {
		t.Fatalf("typed Program A runs = a1:%d a2:%d, want 2 and 2", ruleRuns[a1Path], ruleRuns[a2Path])
	}
	// Untouched typed Program B must skip Round 2 native execution (Tier 1).
	if ruleRuns[b1Path] != 1 {
		t.Fatalf("untouched typed Program B runs = %d, want 1", ruleRuns[b1Path])
	}
	// Checker-free Program C must re-run touched c1.js and skip untouched c2.js/c3.js (Tier 2).
	if ruleRuns[c1Path] != 2 || ruleRuns[c2Path] != 1 || ruleRuns[c3Path] != 1 {
		t.Fatalf("checker-free Program C runs = c1:%d c2:%d c3:%d, want 2, 1, 1", ruleRuns[c1Path], ruleRuns[c2Path], ruleRuns[c3Path])
	}

	// Final observation must still carry Program B's unfixable warning + TS2322
	// type-check error and c2.js's unfixable warning (with its disabled let error suppressed).
	diags, complete := result.Observation.CompleteDiagnostics()
	if !complete {
		t.Fatal("final observation incomplete")
	}
	var gotSummary []string
	for _, d := range diags {
		gotSummary = append(gotSummary, fmt.Sprintf("%s:%s", tspath.GetBaseFileName(d.FilePath), d.RuleName))
	}
	wantSummary := []string{
		"c2.js:test/unfixable-marker",
		"b1.ts:test/unfixable-marker",
		"b1.ts:TypeScript(TS2322)",
	}
	if strings.Join(gotSummary, ",") != strings.Join(wantSummary, ",") {
		t.Fatalf("final diagnostics = %v, want %v", gotSummary, wantSummary)
	}
	if result.Observation.Native.Lint == nil || result.Observation.Native.Lint.LintedFileCount != 6 {
		t.Fatalf("final LintedFileCount = %+v, want 6", result.Observation.Native.Lint)
	}
}

func TestAutofixReevaluatesUntouchedImporterInTypedProgram(t *testing.T) {
	root := tspath.NormalizePath(t.TempDir())
	exporterPath := tspath.ResolvePath(root, "exporter.ts")
	importerPath := tspath.ResolvePath(root, "importer.ts")
	for rel, content := range map[string]string{
		"tsconfig.json": `{"compilerOptions":{"strict":true},"files":["exporter.ts","importer.ts"]}`,
		"exporter.ts":   "export let exportedValue: string | number = 'legacy';\n",
		"importer.ts":   "import { exportedValue } from './exporter';\nexport const received: string = exportedValue;\n",
	} {
		if err := os.WriteFile(tspath.ResolvePath(root, rel), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	baseFS := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	parseCache := utils.NewParseCache()
	var opportunisticNumberSeen atomic.Int32
	var typedNumberSeen atomic.Int32

	rulesForTest := []rule.ConfiguredRule{
		{
			Name:     "test/narrow-exporter",
			Severity: rule.SeverityError,
			Run: func(ctx rule.RuleContext) rule.RuleListeners {
				if tspath.NormalizePath(ctx.SourceFile.FileName().AsString()) != exporterPath {
					return nil
				}
				text := ctx.SourceFile.Text()
				if strings.Contains(text, "string | number") {
					r := core.NewTextRange(0, len(text))
					ctx.ReportRangeWithFixes(r, rule.RuleMessage{Id: "narrow", Description: "narrow"}, rule.RuleFix{
						Range: r,
						Text:  "export const exportedValue = 42;\n",
					})
				}
				return nil
			},
		},
		{
			// RequiresTypeInfo: true rule inspecting imported binding's type on untouched importer.ts.
			Name:             "test/typed-import-check",
			Severity:         rule.SeverityError,
			RequiresTypeInfo: true,
			Run: func(ctx rule.RuleContext) rule.RuleListeners {
				if tspath.NormalizePath(ctx.SourceFile.FileName().AsString()) != importerPath || ctx.TypeChecker == nil {
					return nil
				}
				return rule.RuleListeners{
					ast.KindIdentifier: func(node *ast.Node) {
						if node.Text() != "exportedValue" || !ast.IsVariableDeclaration(node.Parent) {
							return
						}
						typ := ctx.TypeChecker.GetTypeAtLocation(node)
						if typ != nil && typ.Flags()&checker.TypeFlagsNumberLiteral != 0 {
							typedNumberSeen.Add(1)
							ctx.ReportNode(node, rule.RuleMessage{Id: "num", Description: "imported number literal"})
						}
					},
				}
			},
		},
		{
			// Opportunistic TypeChecker consumer with RequiresTypeInfo == false!
			// Must ALSO re-run on untouched importer.ts when exporter.ts changes in a typed Program.
			Name:             "test/opportunistic-checker",
			Severity:         rule.SeverityWarning,
			RequiresTypeInfo: false,
			Run: func(ctx rule.RuleContext) rule.RuleListeners {
				if tspath.NormalizePath(ctx.SourceFile.FileName().AsString()) != importerPath || ctx.TypeChecker == nil {
					return nil
				}
				return rule.RuleListeners{
					ast.KindIdentifier: func(node *ast.Node) {
						if node.Text() != "exportedValue" || !ast.IsVariableDeclaration(node.Parent) {
							return
						}
						typ := ctx.TypeChecker.GetTypeAtLocation(node)
						if typ != nil && typ.Flags()&checker.TypeFlagsNumberLiteral != 0 {
							opportunisticNumberSeen.Add(1)
						}
					},
				}
			},
		},
	}

	provider := GenerationProviderFunc(func(_ context.Context, snapshot SourceSnapshot) (Generation, ReleaseFunc, error) {
		overrides := snapshotOverlayMap(snapshot)
		fsys := baseFS
		baseHost := utils.CreateCompilerHost(root, fsys)
		host := utils.WithParseCache(baseHost, parseCache)
		if len(overrides) > 0 {
			ov := utils.NewTypedOverlayVFS(baseFS, overrides)
			fsys = ov
			baseHost = utils.CreateCompilerHost(root, fsys)
			host = utils.WithCompilerCaches(baseHost, parseCache, parseCache.OverlaySources(ov))
		}
		cp, err := utils.CreateProgram(true, fsys, root, "tsconfig.json", host)
		if err != nil {
			t.Fatal(err)
		}
		prog := wrapTestPrograms(cp)[0]
		parseCache.RetainOnlyFileGroups([][]*ast.SourceFile{prog.SourceFiles()})
		return Generation{
			Native: NativeGeneration{
				Programs:         []*program.Program{prog},
				TargetsByProgram: [][]string{{exporterPath, importerPath}},
				SingleThreaded:   true,
				TypeCheck:        true,
				Cwd:              root,
				RulesForFile:     func(*ast.SourceFile) []rule.ConfiguredRule { return rulesForTest },
			},
			Target: TargetProjection{
				ReadText: func(_ string, source ast.SourceFileLike) (string, error) {
					return source.Text(), nil
				},
			},
		}, nil, nil
	})

	result, err := RunPipeline(context.Background(), NewAutofixRequest(
		provider,
		ObservationPolicy{Demand: ArtifactDemand{Native: rule.EditDemandAutofix}},
		AutofixPolicy{VerifyAfterLastRound: true},
		nil,
	))
	if err != nil {
		t.Fatal(err)
	}
	if typedNumberSeen.Load() != 1 {
		t.Fatalf("RequiresTypeInfo rule on untouched importer saw updated export %d times, want 1", typedNumberSeen.Load())
	}
	if opportunisticNumberSeen.Load() != 1 {
		t.Fatalf("opportunistic TypeChecker rule on untouched importer saw updated export %d times, want 1", opportunisticNumberSeen.Load())
	}
	diags, _ := result.Observation.CompleteDiagnostics()
	foundTypedRule := false
	foundTS2322 := false
	for _, d := range diags {
		if tspath.NormalizePath(d.FilePath) == importerPath && d.RuleName == "test/typed-import-check" {
			foundTypedRule = true
		}
		if tspath.NormalizePath(d.FilePath) == importerPath && strings.Contains(d.RuleName, "TS2322") {
			foundTS2322 = true
		}
	}
	if !foundTypedRule || !foundTS2322 {
		t.Fatalf("untouched importer diagnostics missing after exporter autofix: typed=%v ts2322=%v diags=%+v", foundTypedRule, foundTS2322, diags)
	}
}

func TestAutofixReevaluatesUntouchedImporterForCrossFileASTRules(t *testing.T) {
	root := tspath.NormalizePath(t.TempDir())
	exporterPath := tspath.ResolvePath(root, "exporter.js")
	importerPath := tspath.ResolvePath(root, "importer.js")
	for path, content := range map[string]string{
		exporterPath: "export const legacyName = 1;\n",
		importerPath: "import { legacyName } from './exporter.js';\nexport const x = legacyName;\n",
	} {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	baseFS := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	parseCache := utils.NewParseCache()

	crossFileRules := []rule.ConfiguredRule{
		{
			Name:     "test/rename-export",
			Severity: rule.SeverityError,
			Run: func(ctx rule.RuleContext) rule.RuleListeners {
				if tspath.NormalizePath(ctx.SourceFile.FileName().AsString()) != exporterPath {
					return nil
				}
				text := ctx.SourceFile.Text()
				if idx := strings.Index(text, "legacyName"); idx >= 0 {
					r := core.NewTextRange(idx, idx+len("legacyName"))
					ctx.ReportRangeWithFixes(r, rule.RuleMessage{Id: "rename", Description: "rename"}, rule.RuleFix{
						Range: r,
						Text:  "modernName",
					})
				}
				return nil
			},
		},
		{
			Name:                 "test/check-named-import",
			Severity:             rule.SeverityError,
			RequiresCrossFileAST: true,
			Run: func(ctx rule.RuleContext) rule.RuleListeners {
				if tspath.NormalizePath(ctx.SourceFile.FileName().AsString()) != importerPath {
					return nil
				}
				exporterSF := ctx.Program().GetSourceFile(exporterPath)
				if exporterSF != nil && !strings.Contains(exporterSF.Text(), "legacyName") {
					ctx.ReportRange(core.NewTextRange(0, 6), rule.RuleMessage{
						Id:          "missingExport",
						Description: "legacyName is no longer exported",
					})
				}
				return nil
			},
		},
	}

	provider := GenerationProviderFunc(func(_ context.Context, snapshot SourceSnapshot) (Generation, ReleaseFunc, error) {
		overrides := snapshotOverlayMap(snapshot)
		fsys := baseFS
		baseHost := utils.CreateCompilerHost(root, fsys)
		host := utils.WithParseCache(baseHost, parseCache)
		if len(overrides) > 0 {
			ov := utils.NewTypedOverlayVFS(baseFS, overrides)
			fsys = ov
			baseHost = utils.CreateCompilerHost(root, fsys)
			host = utils.WithCompilerCaches(baseHost, parseCache, parseCache.OverlaySources(ov))
		}
		prog, err := program.NewFromRoots(program.RootOptions{
			RootFileNames:   []string{exporterPath, importerPath},
			Host:            host,
			CompilerOptions: &core.CompilerOptions{},
			SingleThreaded:  true,
		})
		if err != nil {
			t.Fatal(err)
		}
		parseCache.RetainOnlyFileGroups([][]*ast.SourceFile{prog.SourceFiles()})
		return Generation{
			Native: NativeGeneration{
				Programs:         []*program.Program{prog},
				TargetsByProgram: [][]string{{exporterPath, importerPath}},
				SingleThreaded:   true,
				Cwd:              root,
				RulesForFile:     func(*ast.SourceFile) []rule.ConfiguredRule { return crossFileRules },
			},
			Target: TargetProjection{
				ReadText: func(_ string, source ast.SourceFileLike) (string, error) {
					return source.Text(), nil
				},
			},
		}, nil, nil
	})

	result, err := RunPipeline(context.Background(), NewAutofixRequest(
		provider,
		ObservationPolicy{Demand: ArtifactDemand{Native: rule.EditDemandAutofix}},
		AutofixPolicy{VerifyAfterLastRound: true},
		nil,
	))
	if err != nil {
		t.Fatal(err)
	}
	diags, _ := result.Observation.CompleteDiagnostics()
	if len(diags) != 1 || tspath.NormalizePath(diags[0].FilePath) != importerPath || diags[0].RuleName != "test/check-named-import" {
		t.Fatalf("expected cross-file AST diagnostic on untouched importer in round 2, got %+v", diags)
	}
}

func TestAutofixBOMOnlyEditDoesNotReplayStaleBOMDiagnostic(t *testing.T) {
	root := tspath.NormalizePath(t.TempDir())
	markedPath := tspath.ResolvePath(root, "marked.js")
	multiPath := tspath.ResolvePath(root, "multi.js")
	if err := os.WriteFile(markedPath, []byte(utils.BOM+"export const marked = 1;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(multiPath, []byte("step0"), 0o644); err != nil {
		t.Fatal(err)
	}

	baseFS := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	parseCache := utils.NewParseCache()
	var markedASTs []*ast.SourceFile

	bomAndStepRules := []rule.ConfiguredRule{
		{
			Name:     "unicode-bom",
			Severity: rule.SeverityError,
			Run: func(ctx rule.RuleContext) rule.RuleListeners {
				if ctx.HasBOM() {
					r := core.NewTextRange(-1, 0)
					ctx.ReportRangeWithFixes(core.NewTextRange(0, 0), rule.RuleMessage{Id: "unexpected", Description: "Unexpected Unicode BOM"}, rule.RuleFix{
						Range: r,
						Text:  "",
					})
				}
				return nil
			},
		},
		{
			Name:     "test/two-rounds",
			Severity: rule.SeverityError,
			Run: func(ctx rule.RuleContext) rule.RuleListeners {
				if tspath.NormalizePath(ctx.SourceFile.FileName().AsString()) != multiPath {
					return nil
				}
				next := map[string]string{"step0": "step1", "step1": "export const done = 1;\n"}
				if repl, ok := next[ctx.SourceFile.Text()]; ok {
					r := core.NewTextRange(0, len(ctx.SourceFile.Text()))
					ctx.ReportRangeWithFixes(r, rule.RuleMessage{Id: "step", Description: "step"}, rule.RuleFix{
						Range: r,
						Text:  repl,
					})
				}
				return nil
			},
		},
	}

	provider := GenerationProviderFunc(func(_ context.Context, snapshot SourceSnapshot) (Generation, ReleaseFunc, error) {
		overrides := snapshotOverlayMap(snapshot)
		fsys := baseFS
		baseHost := utils.CreateCompilerHost(root, fsys)
		host := utils.WithParseCache(baseHost, parseCache)
		if len(overrides) > 0 {
			ov := utils.NewTypedOverlayVFS(baseFS, overrides)
			fsys = ov
			baseHost = utils.CreateCompilerHost(root, fsys)
			host = utils.WithCompilerCaches(baseHost, parseCache, parseCache.OverlaySources(ov))
		}
		prog, err := program.NewFromRoots(program.RootOptions{
			RootFileNames:   []string{markedPath, multiPath},
			Host:            host,
			CompilerOptions: &core.CompilerOptions{},
			SingleThreaded:  true,
		})
		if err != nil {
			t.Fatal(err)
		}
		markedASTs = append(markedASTs, prog.GetSourceFile(markedPath))
		parseCache.RetainOnlyFileGroups([][]*ast.SourceFile{prog.SourceFiles()})
		return Generation{
			Native: NativeGeneration{
				Programs:         []*program.Program{prog},
				TargetsByProgram: [][]string{{markedPath, multiPath}},
				SingleThreaded:   true,
				Cwd:              root,
				RulesForFile:     func(*ast.SourceFile) []rule.ConfiguredRule { return bomAndStepRules },
			},
			Target: TargetProjection{
				ReadText: func(path string, source ast.SourceFileLike) (string, error) {
					return utils.RestoreSourceBOM(fsys, path, source.Text())
				},
			},
		}, nil, nil
	})

	result, err := RunPipeline(context.Background(), NewAutofixRequest(
		provider,
		ObservationPolicy{Demand: ArtifactDemand{Native: rule.EditDemandAutofix}},
		AutofixPolicy{VerifyAfterLastRound: true},
		nil,
	))
	if err != nil {
		t.Fatal(err)
	}
	if len(markedASTs) != 3 || markedASTs[0] != markedASTs[1] || markedASTs[1] != markedASTs[2] {
		t.Fatalf("expected BOM-stripped ParseCache AST pointer to stay identical across 3 observations: %v", markedASTs)
	}
	diags, _ := result.Observation.CompleteDiagnostics()
	if len(diags) != 0 {
		t.Fatalf("stale BOM diagnostic survived after BOM removal: %+v", diags)
	}
	applied, _ := result.AppliedFixes()
	var gotMarked string
	for _, change := range applied.FinalChanges {
		if tspath.NormalizePath(change.Path) == markedPath {
			gotMarked = change.After
		}
	}
	if gotMarked != "export const marked = 1;\n" {
		t.Fatalf("marked.js final output = %q", gotMarked)
	}
}

func BenchmarkPipelineOneShotLintAllocations(b *testing.B) {
	root := "/proj"
	filePath := "/proj/one_shot.ts"
	prog := pipelineTestProgram(b, root, filePath, "export const value = 1;\n")
	configured := []rule.ConfiguredRule{{
		Name:     "bench/noop",
		Severity: rule.SeverityError,
		Run:      func(rule.RuleContext) rule.RuleListeners { return nil },
	}}
	generation := Generation{
		Native: NativeGeneration{
			Programs:         []*program.Program{prog},
			TargetsByProgram: [][]string{{filePath}},
			SingleThreaded:   true,
			Cwd:              root,
			RulesForFile:     func(*ast.SourceFile) []rule.ConfiguredRule { return configured },
		},
	}
	req := NewLintRequest(pipelineTestProvider(generation, nil), ObservationPolicy{
		ProgramExecution: ProgramComplete,
	}, nil)
	ctx := context.Background()

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := RunPipeline(ctx, req); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkPipelineSingleTargetAutofix1000SourcesAllocations(b *testing.B) {
	root := "/proj"
	files := make(map[string]string, 1001)
	rootNames := make([]string, 0, 1000)
	for i := range 1000 {
		path := fmt.Sprintf("/proj/src/file_%04d.ts", i)
		files[path] = fmt.Sprintf("export const value_%d = %d;\n", i, i)
		rootNames = append(rootNames, path)
	}
	targetFile := rootNames[0]
	fsys := utils.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files)
	rawProg, err := utils.CreateProgramFromOptions(
		true,
		&core.CompilerOptions{NoLib: core.TSTrue, Strict: core.TSTrue},
		rootNames,
		utils.CreateCompilerHost(root, fsys),
	)
	if err != nil {
		b.Fatal(err)
	}
	prog := program.NewFromCompiler(rawProg)
	configured := []rule.ConfiguredRule{{
		Name:     "bench/noop",
		Severity: rule.SeverityError,
		Run:      func(rule.RuleContext) rule.RuleListeners { return nil },
	}}
	generation := Generation{
		Native: NativeGeneration{
			Programs:         []*program.Program{prog},
			TargetsByProgram: [][]string{{targetFile}},
			SingleThreaded:   true,
			Cwd:              root,
			RulesForFile:     func(*ast.SourceFile) []rule.ConfiguredRule { return configured },
		},
		Target: TargetProjection{
			Path: func(string) string { return targetFile },
			ReadText: func(_ string, source ast.SourceFileLike) (string, error) {
				return source.Text(), nil
			},
		},
	}
	req := NewAutofixRequest(
		pipelineTestProvider(generation, nil),
		ObservationPolicy{Demand: ArtifactDemand{Native: rule.EditDemandAutofix}},
		AutofixPolicy{VerifyAfterLastRound: true},
		nil,
	)
	ctx := context.Background()

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := RunPipeline(ctx, req); err != nil {
			b.Fatal(err)
		}
	}
}

func TestAutofixCacheMatchesEquivalentCompilerOptionsWithDistinctEmptyPaths(t *testing.T) {
	root := tspath.NormalizePath(t.TempDir())
	touchPath := tspath.ResolvePath(root, "touch.js")
	stayPath := tspath.ResolvePath(root, "stay.js")
	for path, content := range map[string]string{
		touchPath: "let touch = 1;\n",
		stayPath:  "export const stay = 2;\n",
	} {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	baseFS := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	parseCache := utils.NewParseCache()
	var stayRuns atomic.Int32
	var roundNum atomic.Int32

	configured := []rule.ConfiguredRule{{
		Name:     "test/fix-let-count-stay",
		Severity: rule.SeverityError,
		Run: func(ctx rule.RuleContext) rule.RuleListeners {
			filePath := tspath.NormalizePath(ctx.SourceFile.FileName().AsString())
			if filePath == stayPath {
				stayRuns.Add(1)
			}
			text := ctx.SourceFile.Text()
			if idx := strings.Index(text, "let "); idx >= 0 {
				r := core.NewTextRange(idx, idx+3)
				ctx.ReportRangeWithFixes(r, rule.RuleMessage{Id: "let", Description: "use const"}, rule.RuleFix{
					Range: r,
					Text:  "const",
				})
			}
			return nil
		},
	}}

	provider := GenerationProviderFunc(func(_ context.Context, snapshot SourceSnapshot) (Generation, ReleaseFunc, error) {
		overrides := snapshotOverlayMap(snapshot)
		fsys := baseFS
		baseHost := utils.CreateCompilerHost(root, fsys)
		host := utils.WithParseCache(baseHost, parseCache)
		if len(overrides) > 0 {
			ov := utils.NewTypedOverlayVFS(baseFS, overrides)
			fsys = ov
			baseHost = utils.CreateCompilerHost(root, fsys)
			host = utils.WithCompilerCaches(baseHost, parseCache, parseCache.OverlaySources(ov))
		}
		// Construct two non-nil empty Paths OrderedMaps with different allocation
		// histories: round 0 uses a zero-allocated empty OrderedMap, while round 1
		// inserts and deletes a key so reflect.DeepEqual is false while
		// CompilerOptions.Equals is true.
		emptyZero := &collections.OrderedMap[string, []string]{}
		emptyMutated := &collections.OrderedMap[string, []string]{}
		emptyMutated.Set("@app/*", []string{"./src/*"})
		emptyMutated.Delete("@app/*")
		opts0 := &core.CompilerOptions{Paths: emptyZero}
		opts1 := &core.CompilerOptions{Paths: emptyMutated}
		if reflect.DeepEqual(opts0, opts1) || !opts0.Equals(opts1) {
			t.Fatalf("fixture precondition failed: DeepEqual=%v Equals=%v", reflect.DeepEqual(opts0, opts1), opts0.Equals(opts1))
		}
		opts := opts0
		if roundNum.Add(1) > 1 {
			opts = opts1
		}
		prog, err := program.NewFromRoots(program.RootOptions{
			RootFileNames:   []string{touchPath, stayPath},
			Host:            host,
			CompilerOptions: opts,
			SingleThreaded:  true,
		})
		if err != nil {
			t.Fatal(err)
		}
		parseCache.RetainOnlyFileGroups([][]*ast.SourceFile{prog.SourceFiles()})
		return Generation{
			Native: NativeGeneration{
				Programs:         []*program.Program{prog},
				TargetsByProgram: [][]string{{touchPath, stayPath}},
				SingleThreaded:   true,
				Cwd:              root,
				RulesForFile:     func(*ast.SourceFile) []rule.ConfiguredRule { return configured },
			},
			Target: TargetProjection{
				ReadText: func(_ string, source ast.SourceFileLike) (string, error) {
					return source.Text(), nil
				},
			},
		}, nil, nil
	})

	if _, err := RunPipeline(context.Background(), NewAutofixRequest(
		provider,
		ObservationPolicy{Demand: ArtifactDemand{Native: rule.EditDemandAutofix}},
		AutofixPolicy{VerifyAfterLastRound: true},
		nil,
	)); err != nil {
		t.Fatal(err)
	}
	if stayRuns.Load() != 1 {
		t.Fatalf("stay.js ran %d times across equivalent empty-Paths CompilerOptions, want 1", stayRuns.Load())
	}
}

func TestAutofixTypeCheckAndTypedRulesRerunOnSubpathImportRemapBetweenExistingRoots(t *testing.T) {
	realDir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := tspath.NormalizePath(realDir)
	manifestPath := tspath.ResolvePath(root, "manifest.json")
	pkgPath := tspath.ResolvePath(root, "package.json")
	appPath := tspath.ResolvePath(root, "app.ts")
	strPath := tspath.ResolvePath(root, "str.ts")
	numPath := tspath.ResolvePath(root, "num.ts")
	tsconfigPath := tspath.ResolvePath(root, "tsconfig.json")

	for path, content := range map[string]string{
		manifestPath: `{"name":"subpath-remap","imports":{"#value":"./str.ts"}}`,
		tsconfigPath: `{"compilerOptions":{"module":"esnext","moduleResolution":"bundler","strict":true},"files":["str.ts","num.ts","app.ts"]}`,
		appPath:      "import { v } from '#value';\nexport const s: string = v;\n",
		strPath:      "export const v = 'ok';\n",
		numPath:      "export const v = 42;\n",
	} {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(manifestPath, pkgPath); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}

	baseFS := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	parseCache := utils.NewParseCache()
	var appASTs []*ast.SourceFile
	var typedNumberObservations atomic.Int32

	rulesForFile := func(sf *ast.SourceFile) []rule.ConfiguredRule {
		filePath := tspath.NormalizePath(sf.FileName().AsString())
		if filePath == manifestPath {
			return []rule.ConfiguredRule{{
				Name:     "test/remap-subpath",
				Severity: rule.SeverityError,
				Run: func(ctx rule.RuleContext) rule.RuleListeners {
					text := ctx.SourceFile.Text()
					if idx := strings.Index(text, "./str.ts"); idx >= 0 {
						r := core.NewTextRange(idx, idx+len("./str.ts"))
						ctx.ReportRangeWithFixes(r, rule.RuleMessage{Id: "remap", Description: "remap to num"}, rule.RuleFix{
							Range: r,
							Text:  "./num.ts",
						})
					}
					return nil
				},
			}}
		}
		return []rule.ConfiguredRule{{
			Name:             "test/typed-subpath-value",
			Severity:         rule.SeverityError,
			RequiresTypeInfo: true,
			Run: func(ctx rule.RuleContext) rule.RuleListeners {
				if tspath.NormalizePath(ctx.SourceFile.FileName().AsString()) != appPath || ctx.TypeChecker == nil {
					return nil
				}
				return rule.RuleListeners{
					ast.KindIdentifier: func(node *ast.Node) {
						if node.Text() != "v" || !ast.IsVariableDeclaration(node.Parent) {
							return
						}
						typ := ctx.TypeChecker.GetTypeAtLocation(node)
						if typ != nil && typ.Flags()&checker.TypeFlagsNumberLiteral != 0 {
							typedNumberObservations.Add(1)
							ctx.ReportNode(node, rule.RuleMessage{
								Id:          "numberSubpath",
								Description: "subpath import resolved to number",
							})
						}
					},
				}
			},
		}}
	}

	provider := GenerationProviderFunc(func(_ context.Context, snapshot SourceSnapshot) (Generation, ReleaseFunc, error) {
		overrides := snapshotOverlayMap(snapshot)
		fsys := baseFS
		tsHost := utils.WithParseCache(utils.CreateCompilerHost(root, fsys), parseCache)
		rootHost := utils.WithParseCache(utils.CreateCompilerHost(root, fsys), parseCache)
		if len(overrides) > 0 {
			ov := utils.NewTypedOverlayVFS(baseFS, overrides)
			fsys = ov
			view := parseCache.OverlaySources(ov)
			tsHost = utils.WithCompilerCaches(utils.CreateCompilerHost(root, fsys), parseCache, view)
			rootHost = utils.WithCompilerCaches(utils.CreateCompilerHost(root, fsys), parseCache, view)
		}
		cp, err := utils.CreateProgram(true, fsys, root, "tsconfig.json", tsHost)
		if err != nil {
			t.Fatal(err)
		}
		tsProg := wrapTestPrograms(cp)[0]
		appASTs = append(appASTs, tsProg.GetSourceFile(appPath))

		manifestProg, err := program.NewFromRoots(program.RootOptions{
			RootFileNames:   []string{manifestPath},
			Host:            rootHost,
			CompilerOptions: &core.CompilerOptions{},
			SingleThreaded:  true,
		})
		if err != nil {
			t.Fatal(err)
		}
		parseCache.RetainOnlyFileGroups([][]*ast.SourceFile{tsProg.SourceFiles(), manifestProg.SourceFiles()})
		return Generation{
			Native: NativeGeneration{
				Programs:         []*program.Program{tsProg, manifestProg},
				TargetsByProgram: [][]string{{appPath, strPath, numPath}, {manifestPath}},
				SingleThreaded:   true,
				TypeCheck:        true,
				Cwd:              root,
				RulesForFile:     rulesForFile,
			},
			Target: TargetProjection{
				ReadText: func(_ string, source ast.SourceFileLike) (string, error) {
					return source.Text(), nil
				},
			},
		}, nil, nil
	})

	result, err := RunPipeline(context.Background(), NewAutofixRequest(
		provider,
		ObservationPolicy{Demand: ArtifactDemand{Native: rule.EditDemandAutofix}},
		AutofixPolicy{VerifyAfterLastRound: true},
		nil,
	))
	if err != nil {
		t.Fatal(err)
	}
	if len(appASTs) != 2 || appASTs[0] != appASTs[1] {
		t.Fatalf("expected app.ts AST pointer reuse across rounds: %v", appASTs)
	}
	if typedNumberObservations.Load() != 1 {
		t.Fatalf("typed rule observed remapped number %d times, want 1", typedNumberObservations.Load())
	}
	diags, _ := result.Observation.CompleteDiagnostics()
	foundTS2322 := false
	foundTypedRule := false
	for _, d := range diags {
		if tspath.NormalizePath(d.FilePath) == appPath && strings.Contains(d.RuleName, "TS2322") {
			foundTS2322 = true
		}
		if tspath.NormalizePath(d.FilePath) == appPath && d.RuleName == "test/typed-subpath-value" {
			foundTypedRule = true
		}
	}
	if !foundTS2322 || !foundTypedRule {
		t.Fatalf("expected TS2322 and typed rule diagnostic after #value remap: ts2322=%v typed=%v diags=%+v", foundTS2322, foundTypedRule, diags)
	}
}

func TestAutofixSourceFilesEnumerationPreservesUntouchedProjectReuseAndRerunsTouchedTier2(t *testing.T) {
	root := tspath.NormalizePath(t.TempDir())
	editA := tspath.ResolvePath(root, "proj-a/edit.ts")
	tsconfigA := tspath.ResolvePath(root, "proj-a/tsconfig.json")
	scriptB := tspath.ResolvePath(root, "proj-b/script.ts")
	tsconfigB := tspath.ResolvePath(root, "proj-b/tsconfig.json")
	cEdit := tspath.ResolvePath(root, "scripts/c_edit.js")
	cStay := tspath.ResolvePath(root, "scripts/c_stay.js")

	for _, dir := range []string{"proj-a", "proj-b", "scripts"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for path, content := range map[string]string{
		tsconfigA: `{"compilerOptions":{"noLib":true,"strict":true},"files":["edit.ts"]}`,
		editA:     "let a = 1;\nexport const outA = a;\n",
		tsconfigB: `{"compilerOptions":{"noLib":true,"strict":true},"files":["script.ts"]}`,
		scriptB:   "const topLevelScriptVar = 1;\n",
		cEdit:     "let c = 1;\nexport const outC = c;\n",
		cStay:     "export const stay = 1;\n",
	} {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	baseFS := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	parseCache := utils.NewParseCache()
	var untouchedScriptRuns atomic.Int32
	var touchedSiblingRuns atomic.Int32

	configured := []rule.ConfiguredRule{
		{
			Name:     "test/fix-let",
			Severity: rule.SeverityError,
			Run: func(ctx rule.RuleContext) rule.RuleListeners {
				text := ctx.SourceFile.Text()
				if idx := strings.Index(text, "let "); idx >= 0 {
					r := core.NewTextRange(idx, idx+3)
					ctx.ReportRangeWithFixes(r, rule.RuleMessage{Id: "let", Description: "use const"}, rule.RuleFix{
						Range: r,
						Text:  "const",
					})
				}
				return nil
			},
		},
		{
			// Intentionally omits RequiresCrossFileAST while calling Program.SourceFiles()
			// (mirroring default-library global enumeration in no-unused-vars on scripts).
			Name:     "test/enumerate-program-sources",
			Severity: rule.SeverityError,
			Run: func(ctx rule.RuleContext) rule.RuleListeners {
				_ = ctx.Program().SourceFiles()
				filePath := tspath.NormalizePath(ctx.SourceFile.FileName().AsString())
				if filePath == scriptB {
					untouchedScriptRuns.Add(1)
				}
				if filePath == cStay {
					touchedSiblingRuns.Add(1)
				}
				return nil
			},
		},
	}

	provider := GenerationProviderFunc(func(_ context.Context, snapshot SourceSnapshot) (Generation, ReleaseFunc, error) {
		overrides := snapshotOverlayMap(snapshot)
		fsys := baseFS
		hostFor := func(cwd string) compiler.CompilerHost {
			baseHost := utils.CreateCompilerHost(cwd, fsys)
			if len(overrides) > 0 {
				ov, _ := fsys.(*utils.OverlayVFS)
				return utils.WithCompilerCaches(baseHost, parseCache, parseCache.OverlaySources(ov))
			}
			return utils.WithParseCache(baseHost, parseCache)
		}
		if len(overrides) > 0 {
			fsys = utils.NewTypedOverlayVFS(baseFS, overrides)
		}
		cpA, err := utils.CreateProgram(true, fsys, tspath.ResolvePath(root, "proj-a"), "tsconfig.json", hostFor(tspath.ResolvePath(root, "proj-a")))
		if err != nil {
			t.Fatal(err)
		}
		cpB, err := utils.CreateProgram(true, fsys, tspath.ResolvePath(root, "proj-b"), "tsconfig.json", hostFor(tspath.ResolvePath(root, "proj-b")))
		if err != nil {
			t.Fatal(err)
		}
		progA := wrapTestPrograms(cpA)[0]
		progB := wrapTestPrograms(cpB)[0]
		progC, err := program.NewFromRoots(program.RootOptions{
			RootFileNames:   []string{cEdit, cStay},
			Host:            hostFor(root),
			CompilerOptions: &core.CompilerOptions{},
			SingleThreaded:  true,
		})
		if err != nil {
			t.Fatal(err)
		}
		parseCache.RetainOnlyFileGroups([][]*ast.SourceFile{progA.SourceFiles(), progB.SourceFiles(), progC.SourceFiles()})
		return Generation{
			Native: NativeGeneration{
				Programs:         []*program.Program{progA, progB, progC},
				TargetsByProgram: [][]string{{editA}, {scriptB}, {cEdit, cStay}},
				SingleThreaded:   true,
				Cwd:              root,
				RulesForFile:     func(*ast.SourceFile) []rule.ConfiguredRule { return configured },
			},
			Target: TargetProjection{
				ReadText: func(_ string, source ast.SourceFileLike) (string, error) {
					return source.Text(), nil
				},
			},
		}, nil, nil
	})

	if _, err := RunPipeline(context.Background(), NewAutofixRequest(
		provider,
		ObservationPolicy{Demand: ArtifactDemand{Native: rule.EditDemandAutofix}},
		AutofixPolicy{VerifyAfterLastRound: true},
		nil,
	)); err != nil {
		t.Fatal(err)
	}
	if untouchedScriptRuns.Load() != 1 {
		t.Fatalf("untouched project script calling Program.SourceFiles() ran %d times across 2-round autofix, want 1", untouchedScriptRuns.Load())
	}
	if touchedSiblingRuns.Load() != 2 {
		t.Fatalf("unchanged sibling in touched project calling Program.SourceFiles() ran %d times, want 2", touchedSiblingRuns.Load())
	}
}

func TestAutofixDirectCompilerProgramDistinguishesRenamedUnknownConfigOption(t *testing.T) {
	root := tspath.NormalizePath(t.TempDir())
	baseConfigPath := tspath.ResolvePath(root, "base.json")
	tsconfigPath := tspath.ResolvePath(root, "tsconfig.json")
	appPath := tspath.ResolvePath(root, "app.ts")

	for path, content := range map[string]string{
		baseConfigPath: `{"compilerOptions":{"badOptionA":true}}`,
		tsconfigPath:   `{"extends":"./base.json","compilerOptions":{"noLib":true,"strict":true},"files":["app.ts"]}`,
		appPath:        "export const x: number = 1;\n",
	} {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	baseFS := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	parseCache := utils.NewParseCache()

	rulesForFile := func(sf *ast.SourceFile) []rule.ConfiguredRule {
		if tspath.NormalizePath(sf.FileName().AsString()) != baseConfigPath {
			return []rule.ConfiguredRule{{
				Name:     "test/noop",
				Severity: rule.SeverityError,
				Run:      func(rule.RuleContext) rule.RuleListeners { return nil },
			}}
		}
		return []rule.ConfiguredRule{{
			Name:     "test/rename-bad-option",
			Severity: rule.SeverityError,
			Run: func(ctx rule.RuleContext) rule.RuleListeners {
				text := ctx.SourceFile.Text()
				if idx := strings.Index(text, "badOptionA"); idx >= 0 {
					r := core.NewTextRange(idx, idx+len("badOptionA"))
					ctx.ReportRangeWithFixes(r, rule.RuleMessage{Id: "rename", Description: "rename option"}, rule.RuleFix{
						Range: r,
						Text:  "badOptionB",
					})
				}
				return nil
			},
		}}
	}

	provider := GenerationProviderFunc(func(_ context.Context, snapshot SourceSnapshot) (Generation, ReleaseFunc, error) {
		overrides := snapshotOverlayMap(snapshot)
		fsys := baseFS
		tsHost := utils.WithParseCache(utils.CreateCompilerHost(root, fsys), parseCache)
		rootHost := utils.WithParseCache(utils.CreateCompilerHost(root, fsys), parseCache)
		if len(overrides) > 0 {
			ov := utils.NewTypedOverlayVFS(baseFS, overrides)
			fsys = ov
			view := parseCache.OverlaySources(ov)
			tsHost = utils.WithCompilerCaches(utils.CreateCompilerHost(root, fsys), parseCache, view)
			rootHost = utils.WithCompilerCaches(utils.CreateCompilerHost(root, fsys), parseCache, view)
		}
		cp, err := utils.CreateProgram(true, fsys, root, "tsconfig.json", tsHost)
		if err != nil {
			t.Fatal(err)
		}
		tsProg := program.NewFromCompiler(cp)
		baseProg, err := program.NewFromRoots(program.RootOptions{
			RootFileNames:   []string{baseConfigPath},
			Host:            rootHost,
			CompilerOptions: &core.CompilerOptions{},
			SingleThreaded:  true,
		})
		if err != nil {
			t.Fatal(err)
		}
		parseCache.RetainOnlyFileGroups([][]*ast.SourceFile{tsProg.SourceFiles(), baseProg.SourceFiles()})
		return Generation{
			Native: NativeGeneration{
				Programs:         []*program.Program{tsProg, baseProg},
				TargetsByProgram: [][]string{{appPath}, {baseConfigPath}},
				SingleThreaded:   true,
				TypeCheck:        true,
				Cwd:              root,
				RulesForFile:     rulesForFile,
			},
			Target: TargetProjection{
				ReadText: func(_ string, source ast.SourceFileLike) (string, error) {
					return source.Text(), nil
				},
			},
		}, nil, nil
	})

	result, err := RunPipeline(context.Background(), NewAutofixRequest(
		provider,
		ObservationPolicy{Demand: ArtifactDemand{Native: rule.EditDemandAutofix}},
		AutofixPolicy{VerifyAfterLastRound: true},
		nil,
	))
	if err != nil {
		t.Fatal(err)
	}
	diags, _ := result.Observation.CompleteDiagnostics()
	foundB := false
	for _, d := range diags {
		if strings.Contains(d.Message.Description, "'badOptionA'") {
			t.Fatalf("stale diagnostic replayed old option name badOptionA: %+v", d)
		}
		if strings.Contains(d.Message.Description, "'badOptionB'") {
			foundB = true
		}
	}
	if !foundB {
		t.Fatalf("expected TS5023 diagnostic naming 'badOptionB', got %+v", diags)
	}
}

func build1000Source999ImportProgram(tb testing.TB) (*compiler.Program, string, []string) {
	tb.Helper()
	const root = "/proj"
	files := make(map[string]string, 1000)
	rootNames := make([]string, 0, 1000)
	for i := range 1000 {
		path := fmt.Sprintf("/proj/src/file_%04d.ts", i)
		if i+1 < 1000 {
			files[path] = fmt.Sprintf("import { value_%d } from './file_%04d';\nexport const value_%d = value_%d + 1;\n", i+1, i+1, i, i+1)
		} else {
			files[path] = fmt.Sprintf("export const value_%d = %d;\n", i, i)
		}
		rootNames = append(rootNames, path)
	}
	fsys := utils.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files)
	rawProg, err := utils.CreateProgramFromOptions(
		true,
		&core.CompilerOptions{
			NoLib:            core.TSTrue,
			Strict:           core.TSTrue,
			Module:           core.ModuleKindESNext,
			ModuleResolution: core.ModuleResolutionKindBundler,
		},
		rootNames,
		utils.CreateCompilerHost(root, fsys),
	)
	if err != nil {
		tb.Fatal(err)
	}
	return rawProg, root, []string{rootNames[0], rootNames[1]}
}

func TestAutofixTwoCleanTargets1000Sources999ImportsSkipsWholeProjectSnapshot(t *testing.T) {
	rawProg, root, targets := build1000Source999ImportProgram(t)
	configured := []rule.ConfiguredRule{{
		Name:     "bench/noop",
		Severity: rule.SeverityError,
		Run:      func(rule.RuleContext) rule.RuleListeners { return nil },
	}}
	ctx := context.Background()
	runOnce := func() {
		prog := program.NewFromCompiler(rawProg)
		generation := Generation{
			Native: NativeGeneration{
				Programs:         []*program.Program{prog},
				TargetsByProgram: [][]string{targets},
				SingleThreaded:   true,
				Cwd:              root,
				RulesForFile:     func(*ast.SourceFile) []rule.ConfiguredRule { return configured },
			},
			Target: TargetProjection{
				ReadText: func(_ string, source ast.SourceFileLike) (string, error) {
					return source.Text(), nil
				},
			},
		}
		req := NewAutofixRequest(
			pipelineTestProvider(generation, nil),
			ObservationPolicy{Demand: ArtifactDemand{Native: rule.EditDemandAutofix}},
			AutofixPolicy{VerifyAfterLastRound: true},
			nil,
		)
		if _, err := RunPipeline(ctx, req); err != nil {
			t.Fatal(err)
		}
	}

	// Warm one-time global tables and compiler caches.
	runOnce()

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	const runs = 20
	for range runs {
		runOnce()
	}
	runtime.ReadMemStats(&after)
	bytesPerRun := (after.TotalAlloc - before.TotalAlloc) / runs
	// Pre-fix this allocated ~392 KiB/run due to eager 1,000-file + 999-import
	// ResolutionSnapshot construction. Consumer-gated lazy materialization must
	// stay well under 20 KiB/run (~8-9 KiB/run).
	if bytesPerRun > 20*1024 {
		t.Fatalf("clean 2-target autofix in 1000-source/999-import project allocated %d B/run, want <= 20480 B/run", bytesPerRun)
	}
}

func BenchmarkPipelineTwoCleanTargetsAutofix1000Sources999ImportsAllocations(b *testing.B) {
	rawProg, root, targets := build1000Source999ImportProgram(b)
	configured := []rule.ConfiguredRule{{
		Name:     "bench/noop",
		Severity: rule.SeverityError,
		Run:      func(rule.RuleContext) rule.RuleListeners { return nil },
	}}
	ctx := context.Background()

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		prog := program.NewFromCompiler(rawProg)
		generation := Generation{
			Native: NativeGeneration{
				Programs:         []*program.Program{prog},
				TargetsByProgram: [][]string{targets},
				SingleThreaded:   true,
				Cwd:              root,
				RulesForFile:     func(*ast.SourceFile) []rule.ConfiguredRule { return configured },
			},
			Target: TargetProjection{
				ReadText: func(_ string, source ast.SourceFileLike) (string, error) {
					return source.Text(), nil
				},
			},
		}
		req := NewAutofixRequest(
			pipelineTestProvider(generation, nil),
			ObservationPolicy{Demand: ArtifactDemand{Native: rule.EditDemandAutofix}},
			AutofixPolicy{VerifyAfterLastRound: true},
			nil,
		)
		if _, err := RunPipeline(ctx, req); err != nil {
			b.Fatal(err)
		}
	}
}

func TestAutofixDirectCompilerProgramDetectsCompositeRootListChangeTS6307(t *testing.T) {
	root := tspath.NormalizePath(t.TempDir())
	tsconfigPath := tspath.ResolvePath(root, "tsconfig.json")
	appPath := tspath.ResolvePath(root, "app.ts")
	onePath := tspath.ResolvePath(root, "one.ts")

	initialTSConfig := `{"compilerOptions":{"composite":true,"strict":true,"module":"esnext","moduleResolution":"bundler"},"files":["app.ts","one.ts"]}`
	updatedTSConfig := `{"compilerOptions":{"composite":true,"strict":true,"module":"esnext","moduleResolution":"bundler"},"files":["app.ts"]}`

	for path, content := range map[string]string{
		tsconfigPath: initialTSConfig,
		appPath:      "import { one } from './one';\nexport const total = one + 1;\n",
		onePath:      "export const one = 1;\n",
	} {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	baseFS := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	parseCache := utils.NewParseCache()

	rulesForFile := func(sf *ast.SourceFile) []rule.ConfiguredRule {
		if tspath.NormalizePath(sf.FileName().AsString()) != tsconfigPath {
			return []rule.ConfiguredRule{{
				Name:     "test/noop",
				Severity: rule.SeverityError,
				Run:      func(rule.RuleContext) rule.RuleListeners { return nil },
			}}
		}
		return []rule.ConfiguredRule{{
			Name:     "test/drop-composite-root",
			Severity: rule.SeverityError,
			Run: func(ctx rule.RuleContext) rule.RuleListeners {
				text := ctx.SourceFile.Text()
				if text == initialTSConfig {
					r := core.NewTextRange(0, len(text))
					ctx.ReportRangeWithFixes(r, rule.RuleMessage{Id: "drop", Description: "remove one.ts from files"}, rule.RuleFix{
						Range: r,
						Text:  updatedTSConfig,
					})
				}
				return nil
			},
		}}
	}

	provider := GenerationProviderFunc(func(_ context.Context, snapshot SourceSnapshot) (Generation, ReleaseFunc, error) {
		overrides := snapshotOverlayMap(snapshot)
		fsys := baseFS
		tsHost := utils.WithParseCache(utils.CreateCompilerHost(root, fsys), parseCache)
		cfgHost := utils.WithParseCache(utils.CreateCompilerHost(root, fsys), parseCache)
		if len(overrides) > 0 {
			ov := utils.NewTypedOverlayVFS(baseFS, overrides)
			fsys = ov
			view := parseCache.OverlaySources(ov)
			tsHost = utils.WithCompilerCaches(utils.CreateCompilerHost(root, fsys), parseCache, view)
			cfgHost = utils.WithCompilerCaches(utils.CreateCompilerHost(root, fsys), parseCache, view)
		}
		cp, err := utils.CreateProgram(true, fsys, root, "tsconfig.json", tsHost)
		if err != nil {
			t.Fatal(err)
		}
		tsProg := program.NewFromCompiler(cp)
		cfgProg, err := program.NewFromRoots(program.RootOptions{
			RootFileNames:   []string{tsconfigPath},
			Host:            cfgHost,
			CompilerOptions: &core.CompilerOptions{},
			SingleThreaded:  true,
		})
		if err != nil {
			t.Fatal(err)
		}
		parseCache.RetainOnlyFileGroups([][]*ast.SourceFile{tsProg.SourceFiles(), cfgProg.SourceFiles()})
		return Generation{
			Native: NativeGeneration{
				Programs:         []*program.Program{tsProg, cfgProg},
				TargetsByProgram: [][]string{{appPath}, {tsconfigPath}},
				SingleThreaded:   true,
				TypeCheck:        true,
				Cwd:              root,
				RulesForFile:     rulesForFile,
			},
			Target: TargetProjection{
				ReadText: func(_ string, source ast.SourceFileLike) (string, error) {
					return source.Text(), nil
				},
			},
		}, nil, nil
	})

	result, err := RunPipeline(context.Background(), NewAutofixRequest(
		provider,
		ObservationPolicy{Demand: ArtifactDemand{Native: rule.EditDemandAutofix}},
		AutofixPolicy{VerifyAfterLastRound: true},
		nil,
	))
	if err != nil {
		t.Fatal(err)
	}
	applied, ok := result.AppliedFixes()
	if !ok || !applied.Verified {
		t.Fatalf("expected verified autofix result, got ok=%v applied=%+v", ok, applied)
	}
	diags, _ := result.Observation.CompleteDiagnostics()
	foundTS6307 := false
	for _, d := range diags {
		if d.RuleName == "TypeScript(TS6307)" || strings.Contains(d.Message.Description, "not listed within the file list of project") {
			foundTS6307 = true
			break
		}
	}
	if !foundTS6307 {
		t.Fatalf("expected TS6307 diagnostic after removing one.ts from composite files list, got %+v", diags)
	}
}

func runTwoRoundExternalFSRead1000SourceScenario(
	tb testing.TB,
	rawProg *compiler.Program,
	root string,
	targets []string,
	rawFixRound0 *compiler.Program,
	rawFixRound1 *compiler.Program,
	fixPath string,
) int32 {
	tb.Helper()
	var fsRuleRuns atomic.Int32
	fsQueryRule := []rule.ConfiguredRule{{
		Name:     "bench/fs-exists",
		Severity: rule.SeverityError,
		Run: func(ctx rule.RuleContext) rule.RuleListeners {
			fsRuleRuns.Add(1)
			_ = ctx.Program().FileExists(ctx.SourceFile.FileName().AsString())
			return nil
		},
	}}
	fixerRule := []rule.ConfiguredRule{{
		Name:     "bench/fix-second-project",
		Severity: rule.SeverityError,
		Run: func(ctx rule.RuleContext) rule.RuleListeners {
			text := ctx.SourceFile.Text()
			if idx := strings.Index(text, "let fixed = 1"); idx >= 0 {
				r := core.NewTextRange(idx, idx+len("let fixed = 1"))
				ctx.ReportRangeWithFixes(r, rule.RuleMessage{Id: "fix", Description: "use const"}, rule.RuleFix{
					Range: r,
					Text:  "const fixed = 1",
				})
			}
			return nil
		},
	}}
	rulesForFile := func(sf *ast.SourceFile) []rule.ConfiguredRule {
		if sf.FileName().AsString() == fixPath {
			return fixerRule
		}
		return fsQueryRule
	}

	provider := GenerationProviderFunc(func(_ context.Context, snapshot SourceSnapshot) (Generation, ReleaseFunc, error) {
		prog1 := program.NewFromCompiler(rawProg)
		raw2 := rawFixRound0
		if len(snapshot.Files()) > 0 {
			raw2 = rawFixRound1
		}
		prog2 := program.NewFromCompiler(raw2)
		return Generation{
			Native: NativeGeneration{
				Programs:         []*program.Program{prog1, prog2},
				TargetsByProgram: [][]string{targets, {fixPath}},
				SingleThreaded:   true,
				Cwd:              root,
				RulesForFile:     rulesForFile,
			},
			Target: TargetProjection{
				ReadText: func(_ string, source ast.SourceFileLike) (string, error) {
					return source.Text(), nil
				},
			},
		}, nil, nil
	})

	res, err := RunPipeline(context.Background(), NewAutofixRequest(
		provider,
		ObservationPolicy{Demand: ArtifactDemand{Native: rule.EditDemandAutofix}},
		AutofixPolicy{VerifyAfterLastRound: true},
		nil,
	))
	if err != nil {
		tb.Fatal(err)
	}
	applied, ok := res.AppliedFixes()
	if !ok || !applied.Verified || len(applied.FinalChanges) != 1 {
		tb.Fatalf("unexpected fix result: ok=%v verified=%v changes=%d", ok, applied.Verified, len(applied.FinalChanges))
	}
	return fsRuleRuns.Load()
}

func buildSecondProjectFixPrograms(tb testing.TB) (*compiler.Program, *compiler.Program, string) {
	tb.Helper()
	const (
		root2   = "/proj2"
		fixPath = "/proj2/fix.ts"
	)
	opts := &core.CompilerOptions{NoLib: core.TSTrue, Strict: core.TSTrue}
	fs0 := utils.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
		fixPath: "export let fixed = 1;\n",
	})
	raw0, err := utils.CreateProgramFromOptions(true, opts, []string{fixPath}, utils.CreateCompilerHost(root2, fs0))
	if err != nil {
		tb.Fatal(err)
	}
	fs1 := utils.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
		fixPath: "export const fixed = 1;\n",
	})
	raw1, err := utils.CreateProgramFromOptions(true, opts, []string{fixPath}, utils.CreateCompilerHost(root2, fs1))
	if err != nil {
		tb.Fatal(err)
	}
	return raw0, raw1, fixPath
}

func TestAutofixTwoRoundExternalFSReadSkipsWholeProjectSnapshot(t *testing.T) {
	rawProg, root, targets := build1000Source999ImportProgram(t)
	rawFix0, rawFix1, fixPath := buildSecondProjectFixPrograms(t)

	if runs := runTwoRoundExternalFSRead1000SourceScenario(t, rawProg, root, targets, rawFix0, rawFix1, fixPath); runs != 4 {
		t.Fatalf("external-FS rule runs across 2 observations = %d, want 4", runs)
	}

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	const iterations = 20
	for range iterations {
		if runs := runTwoRoundExternalFSRead1000SourceScenario(t, rawProg, root, targets, rawFix0, rawFix1, fixPath); runs != 4 {
			t.Fatalf("external-FS rule runs = %d, want 4", runs)
		}
	}
	runtime.ReadMemStats(&after)
	bytesPerRun := (after.TotalAlloc - before.TotalAlloc) / iterations
	// Pre-fix this allocated ~345 KiB/run building a discarded 1,000-file
	// ResolutionSnapshot. Skipping whole-Program snapshot capture when
	// anyExternalFS is observed keeps allocations around ~31 KiB/run.
	if bytesPerRun > 50*1024 {
		t.Fatalf("two-round autofix with external-FS rule allocated %d B/run, want <= 51200 B/run", bytesPerRun)
	}

	// Verify eligible pure-syntax per-file records inside a checker-free Program
	// are still retained when a sibling target observed an external FS read.
	var fsFileRuns, pureFileRuns atomic.Int32
	const (
		fsTarget   = "/unbound/fs.ts"
		pureTarget = "/unbound/pure.ts"
	)
	unboundFS := utils.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
		fsTarget:   "export const a = 1;\n",
		pureTarget: "export const b = 2;\n",
	})
	unboundProg, err := program.NewFromRoots(program.RootOptions{
		RootFileNames:   []string{fsTarget, pureTarget},
		Host:            utils.CreateCompilerHost("/unbound", unboundFS),
		CompilerOptions: &core.CompilerOptions{},
		SingleThreaded:  true,
	})
	if err != nil {
		t.Fatal(err)
	}
	fsOnlyRule := []rule.ConfiguredRule{{
		Name:     "test/fs-check",
		Severity: rule.SeverityError,
		Run: func(ctx rule.RuleContext) rule.RuleListeners {
			fsFileRuns.Add(1)
			_ = ctx.Program().FileExists(ctx.SourceFile.FileName().AsString())
			return nil
		},
	}}
	pureOnlyRule := []rule.ConfiguredRule{{
		Name:     "test/pure-syntax",
		Severity: rule.SeverityError,
		Run: func(rule.RuleContext) rule.RuleListeners {
			pureFileRuns.Add(1)
			return nil
		},
	}}
	fixerOnlyRule := []rule.ConfiguredRule{{
		Name:     "test/fixer",
		Severity: rule.SeverityError,
		Run: func(ctx rule.RuleContext) rule.RuleListeners {
			text := ctx.SourceFile.Text()
			if idx := strings.Index(text, "let fixed = 1"); idx >= 0 {
				r := core.NewTextRange(idx, idx+len("let fixed = 1"))
				ctx.ReportRangeWithFixes(r, rule.RuleMessage{Id: "fix", Description: "use const"}, rule.RuleFix{
					Range: r,
					Text:  "const fixed = 1",
				})
			}
			return nil
		},
	}}
	tier2Provider := GenerationProviderFunc(func(_ context.Context, snapshot SourceSnapshot) (Generation, ReleaseFunc, error) {
		raw2 := rawFix0
		if len(snapshot.Files()) > 0 {
			raw2 = rawFix1
		}
		return Generation{
			Native: NativeGeneration{
				Programs:         []*program.Program{unboundProg, program.NewFromCompiler(raw2)},
				TargetsByProgram: [][]string{{fsTarget, pureTarget}, {fixPath}},
				SingleThreaded:   true,
				Cwd:              "/unbound",
				RulesForFile: func(sf *ast.SourceFile) []rule.ConfiguredRule {
					switch sf.FileName().AsString() {
					case fsTarget:
						return fsOnlyRule
					case pureTarget:
						return pureOnlyRule
					default:
						return fixerOnlyRule
					}
				},
			},
			Target: TargetProjection{
				ReadText: func(_ string, source ast.SourceFileLike) (string, error) {
					return source.Text(), nil
				},
			},
		}, nil, nil
	})
	if _, err := RunPipeline(context.Background(), NewAutofixRequest(
		tier2Provider,
		ObservationPolicy{Demand: ArtifactDemand{Native: rule.EditDemandAutofix}},
		AutofixPolicy{VerifyAfterLastRound: true},
		nil,
	)); err != nil {
		t.Fatal(err)
	}
	if fsFileRuns.Load() != 2 {
		t.Fatalf("external-FS file in checker-free Program ran %d times, want 2", fsFileRuns.Load())
	}
	if pureFileRuns.Load() != 1 {
		t.Fatalf("eligible pure-syntax sibling in checker-free Program ran %d times, want 1", pureFileRuns.Load())
	}
}

func BenchmarkPipelineTwoRoundExternalFSRead1000Sources999ImportsAllocations(b *testing.B) {
	rawProg, root, targets := build1000Source999ImportProgram(b)
	rawFix0, rawFix1, fixPath := buildSecondProjectFixPrograms(b)

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if runs := runTwoRoundExternalFSRead1000SourceScenario(b, rawProg, root, targets, rawFix0, rawFix1, fixPath); runs != 4 {
			b.Fatalf("external-FS rule runs = %d, want 4", runs)
		}
	}
}
