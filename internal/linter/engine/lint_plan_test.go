package engine

import (
	"context"
	"fmt"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func TestPreparedRuleSetsPreserveExactInputs(t *testing.T) {
	environment := &rule.RuleEnvironment{Settings: map[string]any{"setting": "value"}}
	input := []rule.ConfiguredRule{
		{Name: "first", Environment: environment, Severity: rule.SeverityWarning, Options: []any{"option"}},
		{Name: "typed", RequiresTypeInfo: true},
		{Name: "plugin", IsEslintPluginRule: true, Options: []any{map[string]any{"flag": true}}},
	}
	original := slices.Clone(input)
	var builder ruleSetBuilder
	filtered := builder.prepare(input, false)
	if !reflect.DeepEqual(filtered.All, []rule.ConfiguredRule{input[0], input[2]}) {
		t.Fatalf("filtered descriptors changed: %+v", filtered)
	}
	if !reflect.DeepEqual(input, original) {
		t.Fatal("filtering changed the shared input")
	}
	if got := builder.prepare(input, false); got != filtered {
		t.Fatal("same input did not reuse the filtered slice")
	}
	// Capacity is not part of a read-only view's identity.
	short := builder.prepare(input[:1], false)
	if got := builder.prepare(input[:1:1], false); got != short {
		t.Fatal("same range with a different capacity did not reuse its view")
	}
	if !reflect.DeepEqual(short.All, input[:1]) {
		t.Fatal("a shorter range reused the full input's result")
	}
	if got := builder.prepare(input[1:], false); !reflect.DeepEqual(got.All, input[2:]) {
		t.Fatal("a shifted range reused another input's result")
	}
	separate := slices.Clone(input)
	separate[0].Severity = rule.SeverityError
	separate[0].Options = []any{"different"}
	separate[0].Environment = &rule.RuleEnvironment{}
	if got := builder.prepare(separate, false); !reflect.DeepEqual(got.All, []rule.ConfiguredRule{separate[0], separate[2]}) {
		t.Fatal("equal rule names conflated distinct configurations")
	}
	for _, rules := range [][]rule.ConfiguredRule{nil, {}, input[1:2], input[:1]} {
		got, want := builder.prepare(rules, false), rule.FilterNonTypeAwareRules(rules)
		if (got == nil) != (len(want) == 0) || got != nil && !reflect.DeepEqual(got.All, want) {
			t.Fatalf("empty, fully excluded, or syntax-only input changed: got %#v, want %#v", got, want)
		}
	}
}

func TestPreparedRuleSetKeyPreservesPreFilterIdentityAndCapability(t *testing.T) {
	input := []rule.ConfiguredRule{
		{Name: "syntax"},
		{Name: "typed", RequiresTypeInfo: true},
	}
	// Even though hasTypeChecker=false allocates a fresh filtered slice on each
	// PrepareRuleSet call, Key() tracks the original pre-filter input slice so
	// autofix caches match across rounds.
	round1 := PrepareRuleSet(input, false)
	round2 := PrepareRuleSet(input, false)
	typed := PrepareRuleSet(input, true)
	if round1 == nil || round2 == nil || typed == nil {
		t.Fatal("expected non-nil prepared rule sets")
	}
	if &round1.All[0] == &round2.All[0] {
		t.Fatal("expected FilterNonTypeAwareRules to allocate distinct filtered slices")
	}
	if round1.Key() != round2.Key() || round1.Key() == (RuleSetKey{}) {
		t.Fatalf("Key() did not preserve pre-filter identity across rounds: %v vs %v", round1.Key(), round2.Key())
	}
	if round1.Key() == typed.Key() {
		t.Fatal("Key() collided across distinct hasTypeChecker capabilities")
	}
	if (*PreparedRuleSet)(nil).Key() != (RuleSetKey{}) {
		t.Fatal("nil PreparedRuleSet.Key() must be zero")
	}
	if (*PreparedRuleSet)(nil).optionCache() != nil {
		t.Fatal("nil PreparedRuleSet.optionCache() must be nil")
	}

	// Verify RuleSetKey uses weak references and does not pin rule slices after GC.
	key := func() RuleSetKey {
		transient := []rule.ConfiguredRule{{Name: "transient"}}
		return PrepareRuleSet(transient, false).Key()
	}()
	for range 4 {
		runtime.GC()
	}
	if key.first.Value() != nil {
		t.Fatal("RuleSetKey strongly retained transient ConfiguredRule slice across GC")
	}
}

func TestPreparedRuleSetsPreserveExecutorMetadata(t *testing.T) {
	nativeEnvironment := &rule.RuleEnvironment{LanguageOptions: rule.LanguageOptions{ECMAVersion: 2018, SourceType: "script"}}
	pluginEnvironment := &rule.RuleEnvironment{LanguageOptions: rule.LanguageOptions{ECMAVersion: 2020, SourceType: "module"}}
	typedEnvironment := &rule.RuleEnvironment{LanguageOptions: rule.LanguageOptions{ECMAVersion: 2022, SourceType: "commonjs"}}
	input := []rule.ConfiguredRule{
		{Name: "native/nil"},
		{Name: "plugin/first", IsEslintPluginRule: true},
		{Name: "native/first", Environment: nativeEnvironment, Severity: rule.SeverityWarning, Options: []any{"first"}},
		{Name: "plugin/last", IsEslintPluginRule: true, Environment: pluginEnvironment},
		{Name: "native/typed", RequiresTypeInfo: true, Environment: typedEnvironment},
		{Name: "plugin/typed", IsEslintPluginRule: true, RequiresTypeInfo: true},
	}
	var builder ruleSetBuilder
	full := builder.prepare(input, true)
	limited := builder.prepare(input, false)
	if full == limited || &full.All[0] != &input[0] || !reflect.DeepEqual(limited.All, input[:4]) {
		t.Fatal("checker capabilities did not select separate coherent rule sets")
	}
	if !reflect.DeepEqual(full.Native, []rule.ConfiguredRule{input[0], input[2], input[4]}) ||
		!reflect.DeepEqual(full.Plugins, []rule.ConfiguredRule{input[1], input[3], input[5]}) ||
		!reflect.DeepEqual(limited.Native, []rule.ConfiguredRule{input[0], input[2]}) ||
		!reflect.DeepEqual(limited.Plugins, []rule.ConfiguredRule{input[1], input[3]}) {
		t.Fatal("executor projections changed rule order or descriptors")
	}
	if full.Environment != nativeEnvironment || limited.Environment != nativeEnvironment ||
		full.PluginLanguageOptions != typedEnvironment.LanguageOptions || limited.PluginLanguageOptions != pluginEnvironment.LanguageOptions {
		t.Fatal("preparation changed native or plugin environment selection")
	}
	for _, index := range []int{0, 1} {
		uniform := builder.prepare(input[index:index+1], true)
		projection := uniform.Native
		if index == 1 {
			projection = uniform.Plugins
		}
		if len(projection) != 1 || &projection[0] != &input[index] {
			t.Fatal("uniform executor projection did not reuse its input")
		}
	}
	if got := builder.prepare(input[4:], false); got != nil || builder.prepare(input[4:], false) != nil {
		t.Fatal("a fully excluded rule set did not remain empty on reuse")
	}
}

func TestPreparedRuleSetsPublishCompleteConcurrentViews(t *testing.T) {
	input := make([]rule.ConfiguredRule, 100)
	for index := range input {
		input[index] = rule.ConfiguredRule{Name: "rule", RequiresTypeInfo: index%2 == 0, IsEslintPluginRule: index%3 == 0}
	}
	var builder ruleSetBuilder
	var workers sync.WaitGroup
	start := make(chan struct{})
	results := make([]*PreparedRuleSet, 32)
	for index := range results {
		workers.Go(func() {
			<-start
			results[index] = builder.prepare(input, index%2 == 0)
		})
	}
	close(start)
	workers.Wait()
	for index, got := range results {
		want := PrepareRuleSet(input, index%2 == 0)
		if !reflect.DeepEqual(got, want) || got != results[index%2] {
			t.Fatal("concurrent cold readers did not receive one complete immutable result")
		}
	}
}

func TestExactLintProjectionReusesUnchangedProgramUniverse(t *testing.T) {
	raw, paths := createEngineTestProgram(t, map[string]string{
		"a.ts": "export const a = 1;",
		"b.ts": "export const b = 1;",
	})
	a := raw.GetSourceFile(tspath.RootedFilePathFromAbsolute(paths["a.ts"]))
	b := raw.GetSourceFile(tspath.RootedFilePathFromAbsolute(paths["b.ts"]))
	if a == nil || b == nil {
		t.Fatal("fixture Program did not contain both source files")
	}
	sourceProgram, err := program.NewFromBoundSources(raw, []*ast.SourceFile{a, b})
	if err != nil {
		t.Fatalf("NewFromBoundSources: %v", err)
	}
	universe := sourceProgram.SourceFiles()

	exact, err := resolveExactProgramFiles(sourceProgram, []string{a.FileName().AsString(), b.FileName().AsString()})
	if err != nil {
		t.Fatal(err)
	}
	if len(exact) != len(universe) || &exact[0] != &universe[0] {
		t.Fatal("unchanged exact projection copied the Program source universe")
	}

	subset, err := resolveExactProgramFiles(sourceProgram, []string{a.FileName().AsString()})
	if err != nil {
		t.Fatal(err)
	}
	if len(subset) != 1 || subset[0] != a || len(universe) != 2 || universe[1] != b {
		t.Fatalf("subset projection=%v corrupted universe=%v", subset, universe)
	}
}

func TestLintPlanKeepsCleanSyntacticProjectionSparse(t *testing.T) {
	previousProcs := runtime.GOMAXPROCS(2)
	defer runtime.GOMAXPROCS(previousProcs)

	raw, paths := createEngineTestProgram(t, map[string]string{
		"first.ts":  "const first = 1;\n",
		"second.ts": "const second = 2;\n",
	})
	plan, err := PrepareLintPlan(PrepareLintPlanOptions{
		Programs:         []*program.Program{program.NewFromCompiler(raw)},
		TargetsByProgram: [][]string{{paths["first.ts"], paths["second.ts"]}},
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if plan.syntacticDiagnosticGroups != nil || plan.HasSyntacticDiagnostics() {
		t.Fatalf("clean syntax projection = %+v, want nil", plan.syntacticDiagnosticGroups)
	}
}

func BenchmarkPreparedRuleSets(b *testing.B) {
	for _, files := range []int{1, 1000} {
		for _, shared := range []bool{true, false} {
			for _, mixed := range []bool{false, true} {
				inputs := make([][]rule.ConfiguredRule, files)
				for file := range inputs {
					if shared && file > 0 {
						inputs[file] = inputs[0]
						continue
					}
					inputs[file] = make([]rule.ConfiguredRule, 100)
					for index := range inputs[file] {
						inputs[file][index] = rule.ConfiguredRule{Name: "rule", RequiresTypeInfo: index%2 == 0, IsEslintPluginRule: mixed && index%3 == 0}
					}
				}
				for _, checker := range []bool{false, true} {
					for _, cached := range []bool{false, true} {
						b.Run(fmt.Sprintf("files=%d/shared=%t/mixed=%t/checker=%t/cached=%t", files, shared, mixed, checker, cached), func(b *testing.B) {
							// Compare per-file preparation with shared preparation, retaining
							// every file's complete set of projections for the whole plan.
							views := make([]*PreparedRuleSet, files)
							b.ReportAllocs()
							b.ResetTimer()
							if cached {
								for b.Loop() {
									var builder ruleSetBuilder
									for file, rules := range inputs {
										views[file] = builder.prepare(rules, checker)
									}
								}
							} else {
								for b.Loop() {
									for file, rules := range inputs {
										views[file] = PrepareRuleSet(rules, checker)
									}
								}
							}
							runtime.KeepAlive(views)
						})
					}
				}
			}
		}
	}
}

func TestRetainRulesBeforeCheckerFilterSkipsEmptyRules(t *testing.T) {
	raw, paths := createEngineTestProgram(t, map[string]string{
		"empty.ts":   "export const a = 1;\n",
		"dropped.ts": "export const b = 2;\n",
		"kept.ts":    "export const c = 3;\n",
	})
	emptySF := raw.GetSourceFile(tspath.RootedFilePathFromAbsolute(paths["empty.ts"]))
	droppedSF := raw.GetSourceFile(tspath.RootedFilePathFromAbsolute(paths["dropped.ts"]))
	keptSF := raw.GetSourceFile(tspath.RootedFilePathFromAbsolute(paths["kept.ts"]))
	sourceOnly, err := program.NewFromBoundSources(raw, []*ast.SourceFile{emptySF, droppedSF, keptSF})
	if err != nil {
		t.Fatalf("NewFromBoundSources: %v", err)
	}

	plan, err := PrepareLintPlan(PrepareLintPlanOptions{
		Programs:                       []*program.Program{sourceOnly},
		TargetsByProgram:               [][]string{{paths["empty.ts"], paths["dropped.ts"], paths["kept.ts"]}},
		SingleThreaded:                 true,
		RetainRulesBeforeCheckerFilter: true,
		GetRulesForFile: func(sf *ast.SourceFile) []rule.ConfiguredRule {
			switch sf.FileName().AsString() {
			case paths["empty.ts"]:
				// Non-nil empty slice: zero rules dropped -> must remain nil in RulesBeforeCheckerFilter.
				return []rule.ConfiguredRule{}
			case paths["dropped.ts"]:
				return []rule.ConfiguredRule{{Name: "typed-only", RequiresTypeInfo: true}}
			default:
				return []rule.ConfiguredRule{{Name: "syntax-only"}}
			}
		},
	})
	if err != nil {
		t.Fatalf("PrepareLintPlan: %v", err)
	}
	retained := plan.Programs()[0].RulesBeforeCheckerFilter
	if len(retained) != 3 {
		t.Fatalf("len(RulesBeforeCheckerFilter) = %d, want 3", len(retained))
	}
	if retained[0] != nil {
		t.Fatalf("empty.ts RulesBeforeCheckerFilter = %#v, want nil when zero rules were dropped", retained[0])
	}
	if len(retained[1]) != 1 || retained[1][0].Name != "typed-only" {
		t.Fatalf("dropped.ts RulesBeforeCheckerFilter = %+v, want [typed-only]", retained[1])
	}
	if retained[2] != nil {
		t.Fatalf("kept.ts RulesBeforeCheckerFilter = %#v, want nil when no type-aware rule was dropped", retained[2])
	}
}

func TestCollectFileSyntacticDiagnosticsProjectsTypeScriptFields(t *testing.T) {
	dir := tspath.NormalizePath(t.TempDir())
	targetPath := tspath.ResolvePath(dir, "broken.ts")
	fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
		targetPath: "const value = ;\n",
	})
	compilerProgram, err := hostfs.CreateProgramFromOptionsLenient(
		true,
		&core.CompilerOptions{NoLib: core.TSTrue},
		[]string{targetPath},
		hostfs.CreateCompilerHost(dir, fs),
	)
	if err != nil {
		t.Fatalf("CreateProgramFromOptionsLenient: %v", err)
	}
	sourceFile := compilerProgram.GetSourceFile(tspath.RootedFilePathFromAbsolute(targetPath))
	if sourceFile == nil {
		t.Fatalf("compiler Program does not contain %q", targetPath)
	}
	prog := program.NewFromCompiler(compilerProgram)
	raw := prog.SyntacticDiagnostics(context.Background(), sourceFile)
	diagnostics := collectFileSyntacticDiagnostics(context.Background(), prog, sourceFile)
	if len(raw) == 0 || len(diagnostics) != len(raw) {
		t.Fatalf("projected diagnostics = %d, raw diagnostics = %d", len(diagnostics), len(raw))
	}

	got := diagnostics[0]
	want := raw[0]
	if got.SourceFile != sourceFile || got.FilePath != targetPath {
		t.Fatalf("source identity = (%T, %q), want source file and %q", got.SourceFile, got.FilePath, targetPath)
	}
	if got.Range.Pos() != want.Loc().Pos() || got.Range.End() != want.Loc().End() {
		t.Fatalf("range = [%d,%d), want [%d,%d)", got.Range.Pos(), got.Range.End(), want.Loc().Pos(), want.Loc().End())
	}
	if !strings.HasPrefix(got.RuleName, "TypeScript(TS") || got.Message.Description != want.String() {
		t.Fatalf("identity/message = (%q, %q), want TypeScript code and %q", got.RuleName, got.Message.Description, want.String())
	}
	if got.Severity != rule.SeverityError || got.Origin != rule.DiagnosticOriginTypeScript || !got.PreFormatted {
		t.Fatalf("severity/origin/preformatted = (%v, %v, %v)", got.Severity, got.Origin, got.PreFormatted)
	}
}
