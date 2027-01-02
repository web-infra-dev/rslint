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

	rslintconfig "github.com/web-infra-dev/rslint/internal/config"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/program/loader"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/testutil/txtarfs"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs/projectfs"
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
			ruleCtx.ReportRangeWithDeferredFixes(textRange, rule.RuleMessage{Description: "fix"}, func() []rule.RuleFix {
				return []rule.RuleFix{{Range: textRange, Text: "b"}}
			})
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

func TestAutofixProviderReusesRuleBufferAfterRelease(t *testing.T) {
	// The provider owns a reusable selection buffer for the unchanged target.
	// Its content is immutable until the generation is released.
	environment := &rule.RuleEnvironment{}
	rewrite := func(name string, options []any, next string) rule.ConfiguredRule {
		return rule.ConfiguredRule{
			Name:        name,
			Severity:    rule.SeverityError,
			Environment: environment,
			Options:     options,
			Run: func(ctx rule.RuleContext) rule.RuleListeners {
				old := rule.CachedByOptions(ctx, options, func() string { return options[0].(string) })
				if ctx.SourceFile.Text() == old {
					r := core.NewTextRange(0, len(old))
					ctx.ReportRangeWithDeferredFixes(r, rule.RuleMessage{Id: "rewrite", Description: "rewrite"}, func() []rule.RuleFix {
						return []rule.RuleFix{{Range: r, Text: next}}
					})
				}
				return nil
			},
		}
	}
	hot := []rule.ConfiguredRule{rewrite("test/first", []any{"a"}, "b")}
	options := []any{"x"}
	cold := []rule.ConfiguredRule{rewrite("test/second", options, "d")}
	base := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{"/proj/a.js": "a", "/proj/b.js": "c"})
	pc := projectfs.NewParseCache()
	paths := []string{"/proj/a.js", "/proj/b.js"}
	provider := GenerationProviderFunc(func(_ context.Context, snapshot SourceSnapshot) (Generation, ReleaseFunc, error) {
		ov := hostfs.NewTypedOverlayVFS(base, snapshotOverlayMap(snapshot))
		host := projectfs.WithCompilerCaches(hostfs.CreateCompilerHost("/proj", ov), pc, pc.OverlaySources(ov))
		prog, err := program.NewFromRoots(program.RootOptions{RootFileNames: paths, Host: host, CompilerOptions: &core.CompilerOptions{}, SingleThreaded: true})
		if err != nil {
			t.Fatal(err)
		}
		release := func() {
			options[0] = "c"
			cold[0] = rewrite("test/second", options, "d")
		}
		return Generation{Native: NativeGeneration{
			Programs: []*program.Program{prog}, TargetsByProgram: [][]string{paths}, SingleThreaded: true, Cwd: "/proj",
			RulesForFile: func(file *ast.SourceFile) []rule.ConfiguredRule {
				if file.FileName().AsString() == paths[1] {
					return cold
				}
				return hot
			}},
			Target: TargetProjection{ReadText: func(path string, source ast.SourceFileLike) (string, error) { return source.Text(), nil }},
		}, release, nil
	})
	result, err := RunPipeline(context.Background(), NewAutofixRequest(provider, ObservationPolicy{Demand: ArtifactDemand{Native: rule.EditDemandAutofix}}, AutofixPolicy{}, nil))
	if err != nil {
		t.Fatal(err)
	}
	applied, ok := result.AppliedFixes()
	if !ok || len(applied.FinalChanges) != 2 {
		t.Fatalf("expected fixes for both files, got %+v", applied.FinalChanges)
	}
}

// Load each round through a real request session. Stable compiler inputs
// must hit even after the previous round's compiler has been collected.
func autofixProjects(t *testing.T, fs vfs.FS, root string, configs ...string) func(*hostfs.OverlayVFS) []*program.Program {
	t.Helper()
	session := loader.NewSession(fs)
	session.EnableASTReuse()
	req := loader.ProjectBuildRequest{
		Scope: loader.AllDeclared, SingleThreaded: true,
		Configs: map[string]rslintconfig.RslintConfig{root: {{
			LanguageOptions: &rslintconfig.LanguageOptions{ParserOptions: &rslintconfig.ParserOptions{Project: configs}},
		}}},
	}
	return func(overlay *hostfs.OverlayVFS) []*program.Program {
		t.Helper()
		current := session
		if overlay != nil {
			current = session.WithOverlay(overlay)
		}
		set, err := current.BuildProjects(req)
		if err != nil || set.Len() != len(configs) {
			t.Fatalf("BuildProjects: len=%d err=%v", set.Len(), err)
		}
		return set.Programs()
	}
}

func TestAutofixDirtyConeSkipsUntouchedProgramsAndPureSyntaxFiles(t *testing.T) {
	root := tspath.NormalizePath(txtarfs.MustParseFile(t, "testdata/autofix.txtar").Materialize(t, "mixed"))

	a1Path := tspath.ResolvePath(root, "pkg-a/a1.ts")
	a2Path := tspath.ResolvePath(root, "pkg-a/a2.ts")
	b1Path := tspath.ResolvePath(root, "pkg-b/b1.ts")
	c1Path := tspath.ResolvePath(root, "scripts/c1.js")
	c2Path := tspath.ResolvePath(root, "scripts/c2.js")
	c3Path := tspath.ResolvePath(root, "scripts/c3.js")

	baseFS := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	parseCache := projectfs.NewParseCache()
	projects := autofixProjects(t, baseFS, root, "pkg-a/tsconfig.json", "pkg-b/tsconfig.json")

	var countsMu sync.Mutex
	ruleRuns := make(map[string]int)
	recordRun := func(path string) {
		countsMu.Lock()
		ruleRuns[tspath.NormalizePath(path)]++
		countsMu.Unlock()
	}

	environment := &rule.RuleEnvironment{}
	options := []any{"let"}
	configured := []rule.ConfiguredRule{
		{
			Name:        "test/fix-let",
			Environment: environment,
			Options:     options,
			Severity:    rule.SeverityError,
			Run: func(ctx rule.RuleContext) rule.RuleListeners {
				recordRun(ctx.SourceFile.FileName().AsString())
				text := ctx.SourceFile.Text()
				keyword := rule.CachedByOptions(ctx, options, func() string { return options[0].(string) })
				if idx := strings.Index(text, keyword+" "); idx >= 0 {
					r := core.NewTextRange(idx, idx+len(keyword))
					ctx.ReportRangeWithDeferredFixes(r, rule.RuleMessage{Id: "let", Description: "use const"}, func() []rule.RuleFix {
						return []rule.RuleFix{{Range: r, Text: "const"}}
					})
				}
				return nil
			},
		},
		{
			Name:        "test/unfixable-marker",
			Environment: environment,
			Severity:    rule.SeverityWarning,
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
		var ov *hostfs.OverlayVFS
		if len(overrides) > 0 {
			ov = hostfs.NewTypedOverlayVFS(baseFS, overrides)
			fsys = ov
		}
		typed := projects(ov)
		rootHost := projectfs.WithParseCache(hostfs.CreateCompilerHost(root, fsys), parseCache)
		if ov != nil {
			rootHost = projectfs.WithCompilerCaches(hostfs.CreateCompilerHost(root, fsys), parseCache, parseCache.OverlaySources(ov))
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
		parseCache.RetainOnlyFileGroups([][]*ast.SourceFile{progC.SourceFiles()})
		return Generation{
			Native: NativeGeneration{
				Programs:         append(typed, progC),
				TargetsByProgram: [][]string{{a1Path, a2Path}, {b1Path}, {c1Path, c2Path, c3Path}},
				SingleThreaded:   true,
				TypeCheck:        true,
				Cwd:              root,
				RulesForFile:     func(*ast.SourceFile) []rule.ConfiguredRule { return configured },
			},
			Target: TargetProjection{
				ReadText: func(path string, source ast.SourceFileLike) (string, error) {
					// By the time fix texts are read, all native workers have
					// released their compilers. Reuse must survive that collection.
					runtime.GC()
					return utils.RestoreSourceBOM(fsys, path, source.Text())
				},
			},
		}, nil, nil
	})

	result, err := RunPipeline(context.Background(), NewAutofixRequest(
		provider,
		ObservationPolicy{Demand: ArtifactDemand{Native: rule.EditDemandAutofix}},
		AutofixPolicy{
			StableRuleSets:       true,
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

	// A typed plugin observes the checker after native execution, even
	// without --type-check. A syntax-only plugin needs no such preparation.
	for _, typed := range []bool{false, true} {
		t.Run(fmt.Sprintf("plugin types=%t", typed), func(t *testing.T) {
			clear(ruleRuns)
			withPlugin := append(configured[:len(configured):len(configured)], rule.ConfiguredRule{
				Name: "plugin/check", Severity: rule.SeverityError, IsEslintPluginRule: true,
			})
			acquire := GenerationProviderFunc(func(ctx context.Context, snapshot SourceSnapshot) (Generation, ReleaseFunc, error) {
				gen, release, err := provider(ctx, snapshot)
				gen.Native.TypeCheck = false
				gen.Native.RulesForFile = func(sf *ast.SourceFile) []rule.ConfiguredRule {
					if sf.FileName().AsString() == b1Path {
						return withPlugin
					}
					return configured
				}
				gen.Plugin = &PluginGeneration{ConfigForFile: func(string) EslintPluginFileConfig { return EslintPluginFileConfig{TypeServices: typed} }}
				return gen, release, err
			})
			var dispatched atomic.Int32
			dispatch := EslintPluginDispatchFunc(func(_ context.Context, req EslintPluginLintRequest) (*EslintPluginLintResult, error) {
				out := &EslintPluginLintResult{}
				for _, file := range req.Files {
					dispatched.Add(1)
					out.Results = append(out.Results, EslintPluginFileResult{FilePath: file.Path})
				}
				return out, nil
			})
			_, err := RunPipeline(t.Context(), NewAutofixRequest(acquire,
				ObservationPolicy{Demand: ArtifactDemand{Native: rule.EditDemandAutofix}},
				AutofixPolicy{StableRuleSets: true, VerifyAfterLastRound: true}, dispatch))
			want := 1
			if typed {
				want = 2
			}
			if err != nil || dispatched.Load() != 2 || ruleRuns[b1Path] != want {
				t.Fatalf("native runs %d, want %d, plugin files %d, err %v", ruleRuns[b1Path], want, dispatched.Load(), err)
			}
		})
	}
}

func TestAutofixReevaluatesUntouchedImporterInTypedProgram(t *testing.T) {
	root := tspath.NormalizePath(txtarfs.MustParseFile(t, "testdata/autofix.txtar").Materialize(t, "imports"))
	exporterPath := tspath.ResolvePath(root, "exporter.ts")
	importerPath := tspath.ResolvePath(root, "importer.ts")
	stablePath := tspath.ResolvePath(root, "stable.ts")

	baseFS := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	projects := autofixProjects(t, baseFS, root, "app.json", "editor.json", "stable.json")
	var stableRuns atomic.Int32
	var importer *ast.SourceFile
	var opportunisticNumberSeen atomic.Int32
	var typedNumberSeen atomic.Int32

	rulesForTest := []rule.ConfiguredRule{
		{
			Name:     "test/narrow-exporter",
			Severity: rule.SeverityError,
			Run: func(ctx rule.RuleContext) rule.RuleListeners {
				if ctx.SourceFile.FileName().AsString() == stablePath {
					stableRuns.Add(1)
				}
				if tspath.NormalizePath(ctx.SourceFile.FileName().AsString()) != exporterPath {
					return nil
				}
				text := ctx.SourceFile.Text()
				if strings.Contains(text, "string | number") {
					r := core.NewTextRange(0, len(text))
					ctx.ReportRangeWithDeferredFixes(r, rule.RuleMessage{Id: "narrow", Description: "narrow"}, func() []rule.RuleFix {
						return []rule.RuleFix{{Range: r, Text: "export const exportedValue = 42;\n"}}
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
		var ov *hostfs.OverlayVFS
		if !snapshot.Empty() {
			ov = hostfs.NewTypedOverlayVFS(baseFS, snapshotOverlayMap(snapshot))
		}
		programs := projects(ov)
		current := programs[0].GetSourceFile(importerPath)
		if current == nil || (importer != nil && importer != current) {
			t.Fatal("expected the same importer AST in both rounds")
		}
		importer = current
		return Generation{
			Native: NativeGeneration{
				Programs:         programs,
				TargetsByProgram: [][]string{{importerPath}, {exporterPath}, {stablePath}},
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
		AutofixPolicy{StableRuleSets: true, VerifyAfterLastRound: true},
		nil,
	))
	if err != nil {
		t.Fatal(err)
	}
	if stableRuns.Load() != 1 {
		t.Fatalf("untouched project ran %d times, want 1", stableRuns.Load())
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
	for _, separate := range []bool{false, true} {
		t.Run(fmt.Sprintf("separate-owner=%t", separate), func(t *testing.T) {
			testAutofixImporter(t, separate)
		})
	}
}

func testAutofixImporter(t *testing.T, separate bool) {
	t.Helper()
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
	parseCache := projectfs.NewParseCache()

	var exporter *ast.SourceFile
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
					ctx.ReportRangeWithDeferredFixes(r, rule.RuleMessage{Id: "rename", Description: "rename"}, func() []rule.RuleFix {
						return []rule.RuleFix{{Range: r, Text: "modernName"}}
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
				// The provider supplies the AST directly. There is no dynamic
				// Program query, so the rule declaration must be sufficient.
				if !strings.Contains(exporter.Text(), "legacyName") {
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
		baseHost := hostfs.CreateCompilerHost(root, fsys)
		host := projectfs.WithParseCache(baseHost, parseCache)
		if len(overrides) > 0 {
			ov := hostfs.NewTypedOverlayVFS(baseFS, overrides)
			fsys = ov
			baseHost = hostfs.CreateCompilerHost(root, fsys)
			host = projectfs.WithCompilerCaches(baseHost, parseCache, parseCache.OverlaySources(ov))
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
		exporter = prog.GetSourceFile(exporterPath)
		programs := []*program.Program{prog}
		targets := [][]string{{exporterPath, importerPath}}
		if separate {
			owner, err := program.NewFromRoots(program.RootOptions{
				RootFileNames: []string{exporterPath}, Host: host,
				CompilerOptions: &core.CompilerOptions{}, SingleThreaded: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			programs = append(programs, owner)
			targets = [][]string{{importerPath}, {exporterPath}}
		}
		parseCache.RetainOnlyFileGroups([][]*ast.SourceFile{prog.SourceFiles()})
		return Generation{
			Native: NativeGeneration{
				Programs:         programs,
				TargetsByProgram: targets,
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
		AutofixPolicy{StableRuleSets: true, VerifyAfterLastRound: true},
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

func TestAutofixCrossFileMetadataChangesWithStableASTs(t *testing.T) {
	const app, dep, manifest = "/proj/app.ts", "/proj/sub/types.d.ts", "/proj/sub/package.json"
	fs := hostfs.NewTypedOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
		app:      "export {};",
		dep:      "export declare const a: number;",
		manifest: `{"type":"commonjs"}`,
	})
	cache := projectfs.NewParseCache()
	rules := []rule.ConfiguredRule{{
		Name: "test/package-type", Severity: rule.SeverityError, RequiresCrossFileAST: true,
		Run: func(ctx rule.RuleContext) rule.RuleListeners {
			switch ctx.SourceFile.FileName().AsString() {
			case manifest:
				if i := strings.Index(ctx.SourceFile.Text(), "commonjs"); i >= 0 {
					r := core.NewTextRange(i, i+len("commonjs"))
					ctx.ReportRangeWithDeferredFixes(r, rule.RuleMessage{Id: "change", Description: "use module"}, func() []rule.RuleFix {
						return []rule.RuleFix{{Range: r, Text: "module"}}
					})
				}
			case app:
				p := program.FromContext(&ctx)
				if p.SourceFileMetadata(p.GetSourceFile(dep)).PackageJsonType == "module" {
					ctx.ReportRange(core.NewTextRange(0, 6), rule.RuleMessage{Id: "esm", Description: "ESM dependency"})
				}
			}
			return nil
		},
	}}
	var original *ast.SourceFile
	provider := GenerationProviderFunc(func(_ context.Context, snapshot SourceSnapshot) (Generation, ReleaseFunc, error) {
		ov := hostfs.NewTypedOverlayVFS(fs, snapshotOverlayMap(snapshot))
		host := projectfs.WithCompilerCaches(hostfs.CreateCompilerHost("/proj", ov), cache, cache.OverlaySources(ov))
		build := func(roots ...string) *program.Program {
			p, err := program.NewFromRoots(program.RootOptions{
				RootFileNames: roots, Host: host, SingleThreaded: true,
				CompilerOptions: &core.CompilerOptions{Module: core.ModuleKindNodeNext, ModuleResolution: core.ModuleResolutionKindNodeNext},
			})
			if err != nil {
				t.Fatal(err)
			}
			return p
		}
		p := build(app, dep)
		if original == nil {
			original = p.GetSourceFile(dep)
		} else if original != p.GetSourceFile(dep) {
			t.Fatal("expected a reused declaration AST")
		}
		return Generation{
			Native: NativeGeneration{
				Programs: []*program.Program{p, build(manifest)}, TargetsByProgram: [][]string{{app}, {manifest}},
				Cwd: "/proj", SingleThreaded: true, RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule { return rules },
			},
			Target: TargetProjection{ReadText: func(_ string, source ast.SourceFileLike) (string, error) { return source.Text(), nil }},
		}, nil, nil
	})
	result, err := RunPipeline(t.Context(), NewAutofixRequest(provider, ObservationPolicy{Demand: ArtifactDemand{Native: rule.EditDemandAutofix}}, AutofixPolicy{StableRuleSets: true, VerifyAfterLastRound: true}, nil))
	if err != nil {
		t.Fatal(err)
	}
	diags, _ := result.Observation.CompleteDiagnostics()
	if len(diags) != 1 || diags[0].FilePath != app {
		t.Fatalf("expected updated module type on app.ts, got %+v", diags)
	}
}

func TestAutofixBOMOnlyEditDoesNotReplayStaleBOMDiagnostic(t *testing.T) {
	t.Run("direct", func(t *testing.T) { testAutofixBOM(t, false) })
	t.Run("alias", func(t *testing.T) { testAutofixBOM(t, true) })
}

func testAutofixBOM(t *testing.T, throughAlias bool) {
	realDir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := tspath.NormalizePath(realDir)
	markedPath := tspath.ResolvePath(root, "marked.js")
	multiPath := tspath.ResolvePath(root, "multi.js")
	if err := os.WriteFile(markedPath, []byte(utils.BOM+"export const marked = 1;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(multiPath, []byte("step0"), 0o644); err != nil {
		t.Fatal(err)
	}

	paths := []string{markedPath, multiPath}
	aliasPath := tspath.ResolvePath(root, "alias.js")
	if throughAlias {
		if err := os.Symlink(markedPath, aliasPath); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
		paths = append(paths, aliasPath)
	}
	var aliasRuns int
	var aliasAST *ast.SourceFile
	baseFS := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	parseCache := projectfs.NewParseCache()
	var markedASTs []*ast.SourceFile

	bomAndStepRules := []rule.ConfiguredRule{
		{
			Name:     "unicode-bom",
			Severity: rule.SeverityError,
			Run: func(ctx rule.RuleContext) rule.RuleListeners {
				// Only the physical spelling is edited. The alias keeps the
				// same AST and never appears in the changed-path set.
				if ctx.SourceFile.FileName().AsString() == aliasPath {
					aliasRuns++
					if ctx.HasBOM() {
						ctx.ReportRange(core.NewTextRange(0, 0), rule.RuleMessage{Id: "alias", Description: "BOM through alias"})
					}
					return nil
				}
				if ctx.HasBOM() {
					r := core.NewTextRange(-1, 0)
					ctx.ReportRangeWithDeferredFixes(core.NewTextRange(0, 0), rule.RuleMessage{Id: "unexpected", Description: "Unexpected Unicode BOM"}, func() []rule.RuleFix {
						return []rule.RuleFix{{Range: r, Text: ""}}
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
					ctx.ReportRangeWithDeferredFixes(r, rule.RuleMessage{Id: "step", Description: "step"}, func() []rule.RuleFix {
						return []rule.RuleFix{{Range: r, Text: repl}}
					})
				}
				return nil
			},
		},
	}

	provider := GenerationProviderFunc(func(_ context.Context, snapshot SourceSnapshot) (Generation, ReleaseFunc, error) {
		overrides := snapshotOverlayMap(snapshot)
		fsys := baseFS
		baseHost := hostfs.CreateCompilerHost(root, fsys)
		host := projectfs.WithParseCache(baseHost, parseCache)
		if len(overrides) > 0 {
			ov := hostfs.NewTypedOverlayVFS(baseFS, overrides)
			fsys = ov
			baseHost = hostfs.CreateCompilerHost(root, fsys)
			host = projectfs.WithCompilerCaches(baseHost, parseCache, parseCache.OverlaySources(ov))
		}
		prog, err := program.NewFromRoots(program.RootOptions{
			RootFileNames:   paths,
			Host:            host,
			CompilerOptions: &core.CompilerOptions{},
			SingleThreaded:  true,
		})
		if err != nil {
			t.Fatal(err)
		}
		if throughAlias {
			sf := prog.GetSourceFile(aliasPath)
			if sf == nil || (aliasAST != nil && sf != aliasAST) {
				t.Fatal("expected a stable alias AST")
			}
			aliasAST = sf
		}
		markedASTs = append(markedASTs, prog.GetSourceFile(markedPath))
		parseCache.RetainOnlyFileGroups([][]*ast.SourceFile{prog.SourceFiles()})
		return Generation{
			Native: NativeGeneration{
				Programs:         []*program.Program{prog},
				TargetsByProgram: [][]string{paths},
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
		AutofixPolicy{StableRuleSets: true, VerifyAfterLastRound: true},
		nil,
	))
	if err != nil {
		t.Fatal(err)
	}
	if throughAlias && aliasRuns != 2 {
		t.Fatalf("alias ran %d times, want a miss on the BOM change and a subsequent hit", aliasRuns)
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
	fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files)
	rawProg, err := hostfs.CreateProgramFromOptions(
		true,
		&core.CompilerOptions{NoLib: core.TSTrue, Strict: core.TSTrue},
		rootNames,
		hostfs.CreateCompilerHost(root, fsys),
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
		AutofixPolicy{StableRuleSets: true, VerifyAfterLastRound: true},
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
	parseCache := projectfs.NewParseCache()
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
				ctx.ReportRangeWithDeferredFixes(r, rule.RuleMessage{Id: "let", Description: "use const"}, func() []rule.RuleFix {
					return []rule.RuleFix{{Range: r, Text: "const"}}
				})
			}
			return nil
		},
	}}

	provider := GenerationProviderFunc(func(_ context.Context, snapshot SourceSnapshot) (Generation, ReleaseFunc, error) {
		overrides := snapshotOverlayMap(snapshot)
		fsys := baseFS
		baseHost := hostfs.CreateCompilerHost(root, fsys)
		host := projectfs.WithParseCache(baseHost, parseCache)
		if len(overrides) > 0 {
			ov := hostfs.NewTypedOverlayVFS(baseFS, overrides)
			fsys = ov
			baseHost = hostfs.CreateCompilerHost(root, fsys)
			host = projectfs.WithCompilerCaches(baseHost, parseCache, parseCache.OverlaySources(ov))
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
		AutofixPolicy{StableRuleSets: true, VerifyAfterLastRound: true},
		nil,
	)); err != nil {
		t.Fatal(err)
	}
	if stayRuns.Load() != 1 {
		t.Fatalf("stay.js ran %d times across equivalent empty-Paths CompilerOptions, want 1", stayRuns.Load())
	}
}

func TestAutofixTypeCheckAndTypedRulesRerunOnSubpathImportRemapBetweenExistingRoots(t *testing.T) {
	t.Run("same resolution", func(t *testing.T) { testAutofixSubpath(t, false) })
	t.Run("changed resolution", func(t *testing.T) { testAutofixSubpath(t, true) })
}

func testAutofixSubpath(t *testing.T, remap bool) {
	t.Helper()
	realDir, err := filepath.EvalSymlinks(txtarfs.MustParseFile(t, "testdata/autofix.txtar").Materialize(t, "remap"))
	if err != nil {
		t.Fatal(err)
	}
	root := tspath.NormalizePath(realDir)
	manifestPath := tspath.ResolvePath(root, "manifest.json")
	pkgPath := tspath.ResolvePath(root, "package.json")
	appPath := tspath.ResolvePath(root, "app.ts")
	strPath := tspath.ResolvePath(root, "str.ts")
	numPath := tspath.ResolvePath(root, "num.ts")

	if !remap {
		content, err := os.ReadFile(manifestPath)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(pkgPath, content, 0o644); err != nil {
			t.Fatal(err)
		}
	} else if err := os.Symlink(manifestPath, pkgPath); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}

	baseFS := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	parseCache := projectfs.NewParseCache()
	var appASTs []*ast.SourceFile
	var typedNumberObservations atomic.Int32

	// Only the remap case exposes the edited file through package.json.
	projects := autofixProjects(t, baseFS, root, "tsconfig.json")
	var appRuns int
	from, to := "./str.ts", "./num.ts"
	if !remap {
		from, to = `:"./str.ts"`, `: "./str.ts"`
	}
	edit := []rule.ConfiguredRule{{
		Name:     "test/remap-subpath",
		Severity: rule.SeverityError,
		Run: func(ctx rule.RuleContext) rule.RuleListeners {
			text := ctx.SourceFile.Text()
			if idx := strings.Index(text, from); idx >= 0 {
				r := core.NewTextRange(idx, idx+len(from))
				ctx.ReportRangeWithDeferredFixes(r, rule.RuleMessage{Id: "remap", Description: "edit package imports"}, func() []rule.RuleFix {
					return []rule.RuleFix{{Range: r, Text: to}}
				})
			}
			return nil
		},
	}}
	typed := []rule.ConfiguredRule{{
		Name:             "test/typed-subpath-value",
		Severity:         rule.SeverityError,
		RequiresTypeInfo: true,
		Run: func(ctx rule.RuleContext) rule.RuleListeners {
			if tspath.NormalizePath(ctx.SourceFile.FileName().AsString()) != appPath || ctx.TypeChecker == nil {
				return nil
			}
			appRuns++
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
	rulesForFile := func(sf *ast.SourceFile) []rule.ConfiguredRule {
		if tspath.NormalizePath(sf.FileName().AsString()) == manifestPath {
			return edit
		}
		return typed
	}

	provider := GenerationProviderFunc(func(_ context.Context, snapshot SourceSnapshot) (Generation, ReleaseFunc, error) {
		overrides := snapshotOverlayMap(snapshot)
		fsys := baseFS
		var ov *hostfs.OverlayVFS
		rootHost := projectfs.WithParseCache(hostfs.CreateCompilerHost(root, fsys), parseCache)
		if len(overrides) > 0 {
			ov = hostfs.NewTypedOverlayVFS(baseFS, overrides)
			fsys = ov
			rootHost = projectfs.WithCompilerCaches(hostfs.CreateCompilerHost(root, fsys), parseCache, parseCache.OverlaySources(ov))
		}
		tsProg := projects(ov)[0]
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
		parseCache.RetainOnlyFileGroups([][]*ast.SourceFile{manifestProg.SourceFiles()})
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
		AutofixPolicy{StableRuleSets: true, VerifyAfterLastRound: true},
		nil,
	))
	if err != nil {
		t.Fatal(err)
	}
	if len(appASTs) != 2 || appASTs[0] != appASTs[1] {
		t.Fatalf("expected app.ts AST pointer reuse across rounds: %v", appASTs)
	}
	if !remap {
		diags, _ := result.Observation.CompleteDiagnostics()
		if appRuns != 1 || len(diags) != 0 {
			t.Fatalf("whitespace change: %d app runs and %d diagnostics, want 1 and 0", appRuns, len(diags))
		}
		return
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
	root := tspath.NormalizePath(txtarfs.MustParseFile(t, "testdata/autofix.txtar").Materialize(t, "enumeration"))
	editA := tspath.ResolvePath(root, "proj-a/edit.ts")
	scriptB := tspath.ResolvePath(root, "proj-b/script.ts")
	cEdit := tspath.ResolvePath(root, "scripts/c_edit.js")
	cStay := tspath.ResolvePath(root, "scripts/c_stay.js")

	baseFS := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	parseCache := projectfs.NewParseCache()
	projects := autofixProjects(t, baseFS, root, "proj-a/tsconfig.json", "proj-b/tsconfig.json")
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
					ctx.ReportRangeWithDeferredFixes(r, rule.RuleMessage{Id: "let", Description: "use const"}, func() []rule.RuleFix {
						return []rule.RuleFix{{Range: r, Text: "const"}}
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
				_ = program.FromContext(&ctx).SourceFiles()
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
		var ov *hostfs.OverlayVFS
		if len(overrides) > 0 {
			ov = hostfs.NewTypedOverlayVFS(baseFS, overrides)
			fsys = ov
		}
		typed := projects(ov)
		rootHost := projectfs.WithParseCache(hostfs.CreateCompilerHost(root, fsys), parseCache)
		if ov != nil {
			rootHost = projectfs.WithCompilerCaches(hostfs.CreateCompilerHost(root, fsys), parseCache, parseCache.OverlaySources(ov))
		}
		progC, err := program.NewFromRoots(program.RootOptions{
			RootFileNames:   []string{cEdit, cStay},
			Host:            rootHost,
			CompilerOptions: &core.CompilerOptions{},
			SingleThreaded:  true,
		})
		if err != nil {
			t.Fatal(err)
		}
		parseCache.RetainOnlyFileGroups([][]*ast.SourceFile{progC.SourceFiles()})
		return Generation{
			Native: NativeGeneration{
				Programs:         append(typed, progC),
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
		AutofixPolicy{StableRuleSets: true, VerifyAfterLastRound: true},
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
	testAutofixConfigDiagnostic(t, "badOptionA", "badOptionB", "badOptionB")
}

func TestAutofixDirectCompilerProgramRefreshesConfigDiagnosticSource(t *testing.T) {
	// The byte range and the TS5023 message are identical, but the UTF-16
	// column changes when the comment shrinks from three characters to one.
	testAutofixConfigDiagnostic(t, "xyz", "中", "badOptionA")
}

func testAutofixConfigDiagnostic(t *testing.T, from, to, want string) {
	t.Helper()
	root := tspath.NormalizePath(t.TempDir())
	baseConfigPath := tspath.ResolvePath(root, "base.json")
	tsconfigPath := tspath.ResolvePath(root, "tsconfig.json")
	appPath := tspath.ResolvePath(root, "app.ts")

	for path, content := range map[string]string{
		baseConfigPath: `{"compilerOptions":{/*xyz*/"badOptionA":true}}`,
		tsconfigPath:   `{"extends":"./base.json","compilerOptions":{"noLib":true,"strict":true},"files":["app.ts"]}`,
		appPath:        "export const x: number = 1;\n",
	} {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	baseFS := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	parseCache := projectfs.NewParseCache()

	// Hold provenance constant so both the native and type-check caches
	// have to validate the compiler inputs.
	token := new(byte)
	var appRuns int
	noop := []rule.ConfiguredRule{{
		Name:     "test/noop",
		Severity: rule.SeverityError,
		Run:      func(rule.RuleContext) rule.RuleListeners { appRuns++; return nil },
	}}
	rulesForFile := func(sf *ast.SourceFile) []rule.ConfiguredRule {
		if tspath.NormalizePath(sf.FileName().AsString()) != baseConfigPath {
			return noop
		}
		return []rule.ConfiguredRule{{
			Name:     "test/rename-bad-option",
			Severity: rule.SeverityError,
			Run: func(ctx rule.RuleContext) rule.RuleListeners {
				text := ctx.SourceFile.Text()
				if idx := strings.Index(text, from); idx >= 0 {
					r := core.NewTextRange(idx, idx+len(from))
					ctx.ReportRangeWithDeferredFixes(r, rule.RuleMessage{Id: "rename", Description: "rename option"}, func() []rule.RuleFix {
						return []rule.RuleFix{{Range: r, Text: to}}
					})
				}
				return nil
			},
		}}
	}

	provider := GenerationProviderFunc(func(_ context.Context, snapshot SourceSnapshot) (Generation, ReleaseFunc, error) {
		overrides := snapshotOverlayMap(snapshot)
		fsys := baseFS
		tsHost := projectfs.WithParseCache(hostfs.CreateCompilerHost(root, fsys), parseCache)
		rootHost := projectfs.WithParseCache(hostfs.CreateCompilerHost(root, fsys), parseCache)
		if len(overrides) > 0 {
			ov := hostfs.NewTypedOverlayVFS(baseFS, overrides)
			fsys = ov
			view := parseCache.OverlaySources(ov)
			tsHost = projectfs.WithCompilerCaches(hostfs.CreateCompilerHost(root, fsys), parseCache, view)
			rootHost = projectfs.WithCompilerCaches(hostfs.CreateCompilerHost(root, fsys), parseCache, view)
		}
		cp, err := hostfs.CreateProgram(true, fsys, root, "tsconfig.json", tsHost)
		if err != nil {
			t.Fatal(err)
		}
		tsProg := program.NewOwnedFromProjectPlan([]*compiler.Program{cp}, token)[0]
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
		AutofixPolicy{StableRuleSets: true, VerifyAfterLastRound: true},
		nil,
	))
	if err != nil {
		t.Fatal(err)
	}
	if appRuns != 2 {
		t.Fatalf("compiler inputs changed, got %d app runs, want 2", appRuns)
	}
	diags, _ := result.Observation.CompleteDiagnostics()
	applied, ok := result.AppliedFixes()
	if !ok || !applied.Verified || len(applied.FinalChanges) != 1 {
		t.Fatalf("unexpected edits: %+v", applied)
	}
	for _, d := range diags {
		if !strings.Contains(d.RuleName, "TS5023") {
			continue
		}
		if !strings.Contains(d.Message.Description, "'"+want+"'") || d.SourceFile.Text() != applied.FinalChanges[0].After {
			t.Fatalf("stale config diagnostic: %s on %q, want %q on %q", d.Message.Description, d.SourceFile.Text(), want, applied.FinalChanges[0].After)
		}
		return
	}
	t.Fatalf("missing TS5023 for %q: %+v", want, diags)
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
	fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files)
	rawProg, err := hostfs.CreateProgramFromOptions(
		true,
		&core.CompilerOptions{
			NoLib:            core.TSTrue,
			Strict:           core.TSTrue,
			Module:           core.ModuleKindESNext,
			ModuleResolution: core.ModuleResolutionKindBundler,
		},
		rootNames,
		hostfs.CreateCompilerHost(root, fsys),
	)
	if err != nil {
		tb.Fatal(err)
	}
	return rawProg, root, []string{rootNames[0], rootNames[1]}
}

func TestAutofixSingleTypedProjectSkipsRecording(t *testing.T) {
	raw, root, targets := build1000Source999ImportProgram(t)
	configured := []rule.ConfiguredRule{{Name: "test/noop", Severity: rule.SeverityError, Run: func(rule.RuleContext) rule.RuleListeners { return nil }}}
	plan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
		Programs:         program.NewOwnedFromProjectPlan([]*compiler.Program{raw}, new(byte)),
		TargetsByProgram: [][]string{targets},
		GetRulesForFile:  func(*ast.SourceFile) []rule.ConfiguredRule { return configured },
	})
	cache := &autofixNativeCache{prev: &autofixObservationSnapshot{cwd: root, demand: rule.EditDemandAutofix}}
	if cache.beginObservation(plan, root, false, rule.EditDemandAutofix, nil) != nil {
		t.Fatal("a single typed project cannot reuse results after its own edit")
	}
	cache.advanceRound(targets[:1])
	if cache.prev != nil {
		t.Fatal("a skipped observation retained an older snapshot")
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
		generation := Generation{
			Native: NativeGeneration{
				Programs:         program.NewOwnedFromProjectPlan([]*compiler.Program{rawProg}, new(byte)),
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
			AutofixPolicy{StableRuleSets: true, VerifyAfterLastRound: true},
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
	parseCache := projectfs.NewParseCache()

	// Hold provenance constant so both the native and type-check caches
	// have to validate the compiler inputs.
	token := new(byte)
	var appRuns int
	noop := []rule.ConfiguredRule{{
		Name:     "test/noop",
		Severity: rule.SeverityError,
		Run:      func(rule.RuleContext) rule.RuleListeners { appRuns++; return nil },
	}}
	rulesForFile := func(sf *ast.SourceFile) []rule.ConfiguredRule {
		if tspath.NormalizePath(sf.FileName().AsString()) != tsconfigPath {
			return noop
		}
		return []rule.ConfiguredRule{{
			Name:     "test/drop-composite-root",
			Severity: rule.SeverityError,
			Run: func(ctx rule.RuleContext) rule.RuleListeners {
				text := ctx.SourceFile.Text()
				if text == initialTSConfig {
					r := core.NewTextRange(0, len(text))
					ctx.ReportRangeWithDeferredFixes(r, rule.RuleMessage{Id: "drop", Description: "remove one.ts from files"}, func() []rule.RuleFix {
						return []rule.RuleFix{{Range: r, Text: updatedTSConfig}}
					})
				}
				return nil
			},
		}}
	}

	provider := GenerationProviderFunc(func(_ context.Context, snapshot SourceSnapshot) (Generation, ReleaseFunc, error) {
		overrides := snapshotOverlayMap(snapshot)
		fsys := baseFS
		tsHost := projectfs.WithParseCache(hostfs.CreateCompilerHost(root, fsys), parseCache)
		cfgHost := projectfs.WithParseCache(hostfs.CreateCompilerHost(root, fsys), parseCache)
		if len(overrides) > 0 {
			ov := hostfs.NewTypedOverlayVFS(baseFS, overrides)
			fsys = ov
			view := parseCache.OverlaySources(ov)
			tsHost = projectfs.WithCompilerCaches(hostfs.CreateCompilerHost(root, fsys), parseCache, view)
			cfgHost = projectfs.WithCompilerCaches(hostfs.CreateCompilerHost(root, fsys), parseCache, view)
		}
		cp, err := hostfs.CreateProgram(true, fsys, root, "tsconfig.json", tsHost)
		if err != nil {
			t.Fatal(err)
		}
		tsProg := program.NewOwnedFromProjectPlan([]*compiler.Program{cp}, token)[0]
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
		AutofixPolicy{StableRuleSets: true, VerifyAfterLastRound: true},
		nil,
	))
	if err != nil {
		t.Fatal(err)
	}
	applied, ok := result.AppliedFixes()
	if !ok || !applied.Verified {
		t.Fatalf("expected verified autofix result, got ok=%v applied=%+v", ok, applied)
	}
	if appRuns != 2 {
		t.Fatalf("compiler inputs changed, got %d app runs, want 2", appRuns)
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
			_ = program.FromContext(&ctx).FileExists(ctx.SourceFile.FileName().AsString())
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
				ctx.ReportRangeWithDeferredFixes(r, rule.RuleMessage{Id: "fix", Description: "use const"}, func() []rule.RuleFix {
					return []rule.RuleFix{{Range: r, Text: "const fixed = 1"}}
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

	generation := new(byte)
	provider := GenerationProviderFunc(func(_ context.Context, snapshot SourceSnapshot) (Generation, ReleaseFunc, error) {
		raw2 := rawFixRound0
		if len(snapshot.Files()) > 0 {
			raw2 = rawFixRound1
		}
		return Generation{
			Native: NativeGeneration{
				Programs:         program.NewOwnedFromProjectPlan([]*compiler.Program{rawProg, raw2}, generation),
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
		AutofixPolicy{StableRuleSets: true, VerifyAfterLastRound: true},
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
	fs0 := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
		fixPath: "export let fixed = 1;\n",
	})
	raw0, err := hostfs.CreateProgramFromOptions(true, opts, []string{fixPath}, hostfs.CreateCompilerHost(root2, fs0))
	if err != nil {
		tb.Fatal(err)
	}
	fs1 := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
		fixPath: "export const fixed = 1;\n",
	})
	raw1, err := hostfs.CreateProgramFromOptions(true, opts, []string{fixPath}, hostfs.CreateCompilerHost(root2, fs1))
	if err != nil {
		tb.Fatal(err)
	}
	return raw0, raw1, fixPath
}

func TestAutofixNativeAndTypeDiagnosticsShareCheckerOrder(t *testing.T) {
	const dependency = "/proj/dep.ts"
	paths := []string{"/proj/a.ts", "/proj/b.ts"}
	fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
		paths[0]:   "export const a: string = 0;",
		paths[1]:   "export const b = 1;",
		dependency: "export {};",
	})
	raw, err := hostfs.CreateProgramFromOptions(true, &core.CompilerOptions{Strict: core.TSTrue}, append(paths, dependency), hostfs.CreateCompilerHost("/proj", fs))
	if err != nil {
		t.Fatal(err)
	}
	t.Run("late reads discard only the replay copy", func(t *testing.T) {
		prog := program.NewOwnedFromProjectPlan([]*compiler.Program{raw}, new(byte))[0]
		for _, localOnly := range []bool{false, true} {
			var reports int
			record := autofixFileRecord{pureCandidate: localOnly}
			consumer, tracker := record.begin(rule.DiagnosticConsumer{
				Report: func(rule.RuleDiagnostic) { reports++ },
			}, nil)
			tracked := prog.WithExternalReadTracker(tracker)
			consumer.Report(rule.RuleDiagnostic{})
			tracked.ObserveRuleAccess()
			if !localOnly {
				_ = tracked.FileExists(dependency)
			}
			consumer.Report(rule.RuleDiagnostic{})
			if reports != 2 || len(record.diagnostics) != 1 {
				t.Fatalf("forwarded %d diagnostics, copied %d", reports, len(record.diagnostics))
			}
			if record.finish(nil, tracker) || record.diagnostics != nil || record.pureCandidate {
				t.Fatal("invalidated diagnostics remained eligible for replay")
			}
		}
	})
	t.Run("record only replayable native inputs", func(t *testing.T) {
		source, err := program.NewFromRoots(program.RootOptions{
			RootFileNames: paths, Host: hostfs.CreateCompilerHost("/proj", fs),
			CompilerOptions: &core.CompilerOptions{}, SingleThreaded: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		typed := program.NewOwnedFromProjectPlan([]*compiler.Program{raw}, new(byte))[0]
		local := rule.ConfiguredRule{Name: "test/local", Severity: rule.SeverityError, Run: func(rule.RuleContext) rule.RuleListeners { return nil }}
		cross := local
		cross.Name, cross.RequiresCrossFileAST = "test/cross", true
		plugin := rule.ConfiguredRule{Name: "plugin/external", Severity: rule.SeverityError, IsEslintPluginRule: true}
		selections := map[string][]rule.ConfiguredRule{paths[0]: {local}, paths[1]: {cross}, dependency: {plugin}}
		plan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
			Programs: []*program.Program{source, typed}, TargetsByProgram: [][]string{paths, {dependency}},
			GetRulesForFile: func(sf *ast.SourceFile) []rule.ConfiguredRule { return selections[sf.FileName().AsString()] },
		})
		var projected []string
		cache := &autofixNativeCache{}
		recorder := cache.beginObservation(plan, "/proj", false, rule.EditDemandAutofix, func(path string) string {
			projected = append(projected, path)
			return path
		})
		if !reflect.DeepEqual(projected, paths[:1]) || recorder.programs[1].record != nil {
			t.Fatalf("unexpected recording of cross-file or plugin-only inputs: %v", projected)
		}
	})
	for _, tc := range []struct {
		name                     string
		stableBase, externalRead bool
	}{
		{"stable filesystem with external rule input", true, true},
		{"stable filesystem with local rule", true, false},
		{"unversioned filesystem with local rule", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var generation *byte
			if tc.stableBase {
				generation = new(byte)
			}
			programs := program.NewOwnedFromProjectPlan([]*compiler.Program{raw}, generation)
			// A second project owns the edit that advances the observation.
			other := pipelineTestProgram(t, "/other", "/other/input.ts", "let marker = 1;")
			programs = append(programs, other)
			var calls int
			rules := []rule.ConfiguredRule{{
				Name: "test/read", Severity: rule.SeverityError,
				Run: func(ctx rule.RuleContext) rule.RuleListeners {
					if tc.externalRead {
						_ = program.FromContext(&ctx).FileExists("/other/input.ts")
					}
					calls++
					return nil
				},
			}}
			plan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
				Programs: programs, TargetsByProgram: [][]string{paths, {"/other/input.ts"}},
				GetRulesForFile: func(sf *ast.SourceFile) []rule.ConfiguredRule {
					if sf.FileName().AsString() == "/other/input.ts" {
						return nil
					}
					return rules
				},
			})
			options := RunLinterOptions{SingleThreaded: true, TypeCheck: true, LintPlan: plan, Consumer: rule.DiagnosticConsumer{Report: func(rule.RuleDiagnostic) {}}}
			cache := &autofixNativeCache{}
			var want int
			for round := range 3 {
				execution, err := prepareLintExecutionWithAutofix(options, ProgramPhases, false, cache, func(path string) string {
					if path == dependency {
						t.Fatal("non-target dependency reached target path projection")
					}
					return path
				})
				if err != nil {
					t.Fatal(err)
				}
				if (execution.typeCheckPrograms[0] != nil) != (round == 0 || tc.externalRead || !tc.stableBase) {
					t.Fatalf("unexpected type-check scheduling in round %d", round)
				}
				_, diags := execution.run(options.Consumer)
				if round == 0 {
					want = len(diags[0])
				}
				expectedCalls := len(paths)
				if tc.externalRead || !tc.stableBase {
					expectedCalls *= round + 1
				}
				if want == 0 || len(diags[0]) != want || calls != expectedCalls {
					t.Fatalf("round %d: %d type diagnostics, %d rule executions", round, len(diags[0]), calls)
				}
				cache.advanceRound([]string{"/other/input.ts"})
			}
		})
	}
}

func TestAutofixTwoRoundExternalFSReadSkipsWholeProjectSnapshot(t *testing.T) {
	rawProg, root, targets := build1000Source999ImportProgram(t)
	rawFix0, rawFix1, fixPath := buildSecondProjectFixPrograms(t)

	// Keep the compiler fixture stable and the derived cache cold.
	if runs := runTwoRoundExternalFSRead1000SourceScenario(t, rawProg, root, targets, rawFix0, rawFix1, fixPath); runs != 4 {
		t.Fatalf("external-FS rule runs across 2 observations = %d, want 4", runs)
	}

	prog := program.NewOwnedFromProjectPlan([]*compiler.Program{rawProg}, new(byte))[0]
	record := &autofixProgramRecord{project: prog.ProjectKey(), files: make([]autofixFileRecord, 2)}
	slot := &autofixProgramSlot{record: record}
	if !slot.shouldRecord(0) {
		t.Fatal("expected a recordable project")
	}
	tracker := &program.ExternalReadTracker{}
	_ = prog.WithExternalReadTracker(tracker).FS()
	slot.finishFile(0, nil, tracker)
	if slot.shouldRecord(1) {
		t.Fatal("still tracking a sibling after an external read")
	}
	slot.finishProgram(prog, nil)
	if slot.record != nil || record.sourceFiles != nil {
		t.Fatal("an external read must discard the project before source capture")
	}
	record.captureSources(prog)
	if len(record.sourceFiles) != len(prog.SourceFiles()) {
		t.Fatal("missing source identities without an external read")
	}

	// Verify eligible pure-syntax per-file records inside a checker-free Program
	// are still retained when a sibling target observed an external FS read.
	var fsFileRuns, pureFileRuns atomic.Int32
	const (
		fsTarget   = "/unbound/fs.ts"
		pureTarget = "/unbound/pure.ts"
	)
	unboundFS := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
		fsTarget:   "export const a = 1;\n",
		pureTarget: "export const b = 2;\n",
	})
	unboundProg, err := program.NewFromRoots(program.RootOptions{
		RootFileNames:   []string{fsTarget, pureTarget},
		Host:            hostfs.CreateCompilerHost("/unbound", unboundFS),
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
			_ = program.FromContext(&ctx).FileExists(ctx.SourceFile.FileName().AsString())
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
				ctx.ReportRangeWithDeferredFixes(r, rule.RuleMessage{Id: "fix", Description: "use const"}, func() []rule.RuleFix {
					return []rule.RuleFix{{Range: r, Text: "const fixed = 1"}}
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
		AutofixPolicy{StableRuleSets: true, VerifyAfterLastRound: true},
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
