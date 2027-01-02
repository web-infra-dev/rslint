package linter

import (
	"fmt"
	"reflect"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/plugins/import/rules/no_cycle"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
)

func mustPrepareLintPlan(t *testing.T, opts PrepareLintPlanOptions) *LintPlan {
	t.Helper()
	plan, err := PrepareLintPlan(opts)
	if err != nil {
		t.Fatalf("PrepareLintPlan: %v", err)
	}
	return plan
}

func TestPreparedLintPlanSharesExecutorRuleViews(t *testing.T) {
	raw, paths := createTestProgramWithFiles(t, map[string]string{
		"a.ts": "export const a = 1;",
		"b.ts": "export const b = 2;",
	})
	files := []*ast.SourceFile{raw.GetSourceFile(tspath.RootedFilePathFromAbsolute(paths["a.ts"])), raw.GetSourceFile(tspath.RootedFilePathFromAbsolute(paths["b.ts"]))}
	sourceOnly := mustSourceOnlyTestProgram(t, raw, files)
	typed := lintprogram.NewFromCompiler(raw)
	environment := &rule.RuleEnvironment{Settings: map[string]any{"setting": "value"}}
	var nativeRuns, typedRuns, pluginRuns, resolutions atomic.Int32
	input := []rule.ConfiguredRule{
		{Name: "native", Environment: environment, Severity: rule.SeverityWarning, Run: func(ctx rule.RuleContext) rule.RuleListeners {
			nativeRuns.Add(1)
			if (ctx.TypeChecker != nil) != lintprogram.FromContext(&ctx).CanProvideTypeChecker(ctx.SourceFile) {
				t.Error("shared rules changed per-file checker authorization")
			}
			return nil
		}},
		{Name: "typed", RequiresTypeInfo: true, Run: func(ctx rule.RuleContext) rule.RuleListeners {
			typedRuns.Add(1)
			if ctx.TypeChecker == nil {
				t.Error("type-aware rule ran without a checker")
			}
			return nil
		}},
		{Name: "external/rule", IsEslintPluginRule: true, Severity: rule.SeverityWarning, Options: []any{"option"}, Run: func(rule.RuleContext) rule.RuleListeners {
			pluginRuns.Add(1)
			return nil
		}},
	}
	opts := PrepareLintPlanOptions{
		Programs:         []*lintprogram.Program{sourceOnly, typed},
		TargetsByProgram: [][]string{{paths["a.ts"], paths["b.ts"]}, {paths["a.ts"], paths["b.ts"]}},
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			resolutions.Add(1)
			return input
		},
	}
	plan := mustPrepareLintPlan(t, opts)
	shared := plan.Programs()[0].Files[0].Rules
	for _, filePlan := range plan.Programs()[0].Files {
		if len(filePlan.Rules.All) != 2 || filePlan.Rules != shared || filePlan.HasTypeChecker || filePlan.Rules.Environment != environment {
			t.Fatal("checker-free files did not share one coherent rule view")
		}
	}
	for _, filePlan := range plan.Programs()[1].Files {
		if len(filePlan.Rules.All) != len(input) || &filePlan.Rules.All[0] != &input[0] || filePlan.Rules != plan.Programs()[1].Files[0].Rules || !filePlan.HasTypeChecker || filePlan.Rules.Environment != environment {
			t.Fatal("sharing filtered rules changed checker-capable files")
		}
	}
	if resolutions.Load() != 4 || len(planTargets(plan)) != 4 {
		t.Fatal("sharing rules changed target projection or per-file resolution")
	}
	pluginInputs := BuildEslintPluginFileInputs(plan, nil)
	if len(pluginInputs) != 4 {
		t.Fatalf("plugin targets = %d, want 4", len(pluginInputs))
	}
	for i, pluginInput := range pluginInputs {
		if pluginInput.SourceFile != files[i%2] || len(pluginInput.Rules) != 1 ||
			pluginInput.Rules[0].Name != input[2].Name || pluginInput.Rules[0].Severity != input[2].Severity ||
			!reflect.DeepEqual(pluginInput.Rules[0].Options, input[2].Options) {
			t.Fatal("sharing rules changed the ordered plugin projection")
		}
		if &pluginInput.Rules[0] != &plan.Programs()[i/2].Files[0].Rules.Plugins[0] {
			t.Fatal("plugin input construction copied the prepared rule projection")
		}
	}
	if _, err := RunLinter(RunLinterOptions{LintPlan: plan}); err != nil {
		t.Fatal(err)
	}
	if nativeRuns.Load() != 4 || typedRuns.Load() != 2 || pluginRuns.Load() != 0 {
		t.Fatalf("unexpected execution: native=%d typed=%d plugin=%d", nativeRuns.Load(), typedRuns.Load(), pluginRuns.Load())
	}
	next := mustPrepareLintPlan(t, opts)
	if next.Programs()[0].Files[0].Rules == shared || resolutions.Load() != 8 {
		t.Fatal("a new plan reused the previous plan's rule cache")
	}
}

func TestPreparedLintPlanPreservesNativeSemanticsAndIsReused(t *testing.T) {
	program, paths := createTestProgramWithFiles(t, map[string]string{
		"a.ts":    "const a = 1;",
		"gap.ts":  "const gap = 1;",
		"zero.ts": "const zero = 1;",
	})
	gapFile := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(paths["gap.ts"]))
	if gapFile == nil {
		t.Fatal("fixture Program did not contain gap.ts")
	}
	typed := lintprogram.NewFromCompiler(program)
	gap := mustSourceOnlyTestProgram(t, program, []*ast.SourceFile{gapFile})
	programs := testPrograms(typed, gap)
	targets := [][]string{
		{paths["a.ts"], paths["zero.ts"]},
		{paths["gap.ts"]},
	}

	newRuleHandler := func(calls map[string]int) RuleHandler {
		return func(file *ast.SourceFile) []rule.ConfiguredRule {
			calls[file.FileName().AsString()]++
			switch file.FileName().AsString() {
			case paths["a.ts"]:
				rules := noopRule()
				return append(rules, rule.ConfiguredRule{
					Name:               "community/plugin-rule",
					Severity:           rule.SeverityWarning,
					IsEslintPluginRule: true,
				})
			case paths["gap.ts"]:
				return []rule.ConfiguredRule{
					{Name: "type-aware-rule", RequiresTypeInfo: true, Severity: rule.SeverityError},
					{Name: "type-aware-warning", RequiresTypeInfo: true, Severity: rule.SeverityWarning},
				}
			default:
				return nil
			}
		}
	}

	preparedCalls := make(map[string]int)
	plan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
		Programs:                       programs,
		SingleThreaded:                 true,
		TargetsByProgram:               targets,
		GetRulesForFile:                newRuleHandler(preparedCalls),
		RetainRulesBeforeCheckerFilter: true,
	})
	if plan.Programs()[1].Files[0].Rules != nil {
		t.Fatal("reporting skipped rules created an executable rule set for gap.ts")
	}
	files, err := projectGenerationTargets(t.Context(), Generation{}, plan, SourceSnapshot{}, ArtifactDemand{IncompleteRuleResults: true})
	if err != nil || len(files) != 3 {
		t.Fatalf("projecting skipped rules: files=%v, err=%v", files, err)
	}
	for _, file := range files {
		var want []string
		if file.Path == paths["gap.ts"] {
			want = []string{"type-aware-rule"}
		}
		if !slices.Equal(file.SkippedErrorRules, want) {
			t.Fatalf("%s: skipped error rules = %v, want %v", file.Path, file.SkippedErrorRules, want)
		}
	}
	pluginTargets := planTargets(plan)
	if len(pluginTargets) != 1 || pluginTargets[0].File.FileName().AsString() != paths["a.ts"] {
		t.Fatalf("prepared plugin projection = %+v, want only a.ts", pluginTargets)
	}
	if len(pluginTargets[0].Rules) != 2 {
		t.Fatalf("prepared a.ts rules = %d, want native and plugin rules", len(pluginTargets[0].Rules))
	}

	for _, singleThreaded := range []bool{true, false} {
		preparedResult, err := RunLinter(RunLinterOptions{
			SingleThreaded: singleThreaded,
			LintPlan:       plan,
		})
		if err != nil {
			t.Fatalf("prepared RunLinter failed (singleThreaded=%t): %v", singleThreaded, err)
		}
		if preparedResult.LintedFileCount != 3 {
			t.Fatalf("prepared LintedFileCount = %d, want zero-rule files included", preparedResult.LintedFileCount)
		}
		if _, ok := preparedResult.ExecutedRules["community/plugin-rule"]; !ok {
			t.Fatal("prepared ExecutedRules omitted the configured plugin rule")
		}
		if _, ok := preparedResult.ExecutedRules["type-aware-rule"]; ok {
			t.Fatal("prepared ExecutedRules retained a type-aware rule for a gap file")
		}
		if !reflect.DeepEqual(planTargets(plan), pluginTargets) {
			t.Fatal("native execution changed the reusable plugin projection")
		}
	}
	if preparedCalls[paths["a.ts"]] != 1 || preparedCalls[paths["gap.ts"]] != 1 || preparedCalls[paths["zero.ts"]] != 1 {
		t.Fatalf("prepared callback should run exactly once per eligible file, got %v", preparedCalls)
	}
}

func TestLintPlanRunsSourceOnlyProgramWithoutChecker(t *testing.T) {
	program, paths := createTestProgramWithFiles(t, map[string]string{
		"gap.ts": "const gap = missing;",
	})
	file := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(paths["gap.ts"]))
	if file == nil {
		t.Fatal("fixture Program did not contain gap.ts")
	}
	sourceOnly := mustSourceOnlyTestProgram(t, program, []*ast.SourceFile{file})
	nativeRuns := 0
	typeAwareRuns := 0
	var reports atomic.Int32
	programs := testPrograms(sourceOnly)
	plan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
		Programs:         programs,
		TargetsByProgram: [][]string{{file.FileName().AsString()}},
		SingleThreaded:   true,
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{
				{
					Name:     "source-only-native",
					Severity: rule.SeverityError,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						nativeRuns++
						if lintprogram.FromContext(&ctx) != sourceOnly || lintprogram.FromContext(&ctx).CanProvideTypeChecker(ctx.SourceFile) || ctx.TypeChecker != nil {
							t.Fatal("source-only Program received the wrong capabilities")
						}
						if !lintprogram.FromContext(&ctx).IsValid() || ctx.Refs == nil || !ctx.SourceFile.IsBound() {
							t.Fatal("source-only Program lost source or binder services")
						}
						return rule.RuleListeners{
							ast.KindIdentifier: func(node *ast.Node) {
								if node.Text() == "missing" {
									ctx.ReportNode(node, rule.RuleMessage{Description: "source-only"})
								}
							},
						}
					},
				},
				{
					Name:             "source-only-type-aware",
					Severity:         rule.SeverityError,
					RequiresTypeInfo: true,
					Run: func(rule.RuleContext) rule.RuleListeners {
						typeAwareRuns++
						return nil
					},
				},
			}
		},
	})
	targets := planTargets(plan)
	if len(targets) != 1 || targets[0].File != file || len(targets[0].Rules) != 1 ||
		targets[0].Rules[0].Name != "source-only-native" {
		t.Fatalf("source-only prepared targets = %+v", targets)
	}
	result, err := RunLinter(RunLinterOptions{
		SingleThreaded: true,
		LintPlan:       plan,
		Consumer: rule.DiagnosticConsumer{
			Demand: rule.EditDemandNone,
			Report: func(rule.RuleDiagnostic) {
				reports.Add(1)
			},
		},
	})
	if err != nil {
		t.Fatalf("RunLinter: %v", err)
	}
	if result.LintedFileCount != 1 || nativeRuns != 1 || typeAwareRuns != 0 || reports.Load() != 1 {
		t.Fatalf(
			"source-only result differs: files=%d native=%d typeAware=%d reports=%d",
			result.LintedFileCount,
			nativeRuns,
			typeAwareRuns,
			reports.Load(),
		)
	}
	if _, ok := result.ExecutedRules["source-only-native"]; !ok {
		t.Fatal("source-only native rule missing from ExecutedRules")
	}
	if _, ok := result.ExecutedRules["source-only-type-aware"]; ok {
		t.Fatal("type-aware rule executed for source-only Program")
	}
}

func TestSourceOnlyPlanSeparatesUniverseFromExecutionProjection(t *testing.T) {
	program, paths := createTestProgramWithFiles(t, map[string]string{
		"a.ts": "export const a = 1;",
		"b.ts": "export const b = 1;",
	})
	a := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(paths["a.ts"]))
	b := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(paths["b.ts"]))
	if a == nil || b == nil {
		t.Fatal("fixture Program did not contain both source files")
	}
	sourceOnly := mustSourceOnlyTestProgram(t, program, []*ast.SourceFile{nil, a, a, a, b})
	var resolved atomic.Int32
	var runs atomic.Int32
	programs := testPrograms(sourceOnly)
	lintPlan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
		Programs:         programs,
		TargetsByProgram: [][]string{{a.FileName().AsString()}},
		SingleThreaded:   true,
		GetRulesForFile: func(file *ast.SourceFile) []rule.ConfiguredRule {
			resolved.Add(1)
			if file != a {
				t.Fatalf("resolved rules for %q, want only a.ts", file.FileName())
			}
			return []rule.ConfiguredRule{{
				Name:     "source-only-projection",
				Severity: rule.SeverityError,
				Run: func(rule.RuleContext) rule.RuleListeners {
					runs.Add(1)
					return nil
				},
			}}
		},
	})
	plan := lintPlan.Programs()[0]
	if !slices.Equal(plan.Program.SourceFiles(), []*ast.SourceFile{a, b}) {
		t.Fatalf("source universe = %v, want [a.ts b.ts]", plan.Program.SourceFiles())
	}
	if len(plan.Files) != 1 || plan.Files[0].File != a {
		t.Fatalf("execution projection = %v, want [a.ts]", plan.Files)
	}
	result, err := RunLinter(RunLinterOptions{
		SingleThreaded: true,
		LintPlan:       lintPlan,
	})
	if err != nil {
		t.Fatalf("RunLinter: %v", err)
	}
	if result.LintedFileCount != 1 || resolved.Load() != 1 || runs.Load() != 1 {
		t.Fatalf(
			"source-only projection result: files=%d resolved=%d runs=%d",
			result.LintedFileCount,
			resolved.Load(),
			runs.Load(),
		)
	}
}

type sourceOnlyDerivedCacheTestKey struct{}

func TestSourceOnlyProgramSharesModuleGraphAndDerivedCache(t *testing.T) {
	program, paths := createTestProgramWithFiles(t, map[string]string{
		"a.ts": `import "./b"; export const a = 1;`,
		"b.ts": `import "./a"; export const b = 1;`,
	})
	files := []*ast.SourceFile{
		program.GetSourceFile(tspath.RootedFilePathFromAbsolute(paths["a.ts"])),
		program.GetSourceFile(tspath.RootedFilePathFromAbsolute(paths["b.ts"])),
	}
	for i, file := range files {
		if file == nil {
			t.Fatalf("fixture Program did not contain source file %d", i)
		}
	}
	sourceOnly := mustSourceOnlyTestProgram(t, program, files)

	var cacheBuilds atomic.Int32
	programs := testPrograms(sourceOnly)
	lintPlan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
		Programs:         programs,
		TargetsByProgram: [][]string{{files[0].FileName().AsString(), files[1].FileName().AsString()}},
		SingleThreaded:   true,
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:     "source-only-modules",
				Severity: rule.SeverityError,
				Run: func(ctx rule.RuleContext) rule.RuleListeners {
					if lintprogram.FromContext(&ctx) != sourceOnly || !lintprogram.FromContext(&ctx).IsValid() || lintprogram.FromContext(&ctx).CanProvideTypeChecker(ctx.SourceFile) {
						t.Fatal("source-only rule context lost its Program capabilities")
					}
					moduleGraph := lintprogram.FromContext(&ctx).ModuleGraph()
					if got := len(moduleGraph.Files()); got != len(files) {
						t.Fatalf("source-only module graph has %d files, want %d", got, len(files))
					}
					references := moduleGraph.References(ctx.SourceFile, lintprogram.ESModuleReferences)
					if len(references) != 1 || references[0].Target == nil {
						t.Fatalf("source-only module references = %+v", references)
					}
					value := lintprogram.CachedByProgram(ctx, sourceOnlyDerivedCacheTestKey{}, func() int {
						cacheBuilds.Add(1)
						return 42
					})
					if value != 42 {
						t.Fatalf("source-only derived cache value = %d", value)
					}
					return nil
				},
			}}
		},
	})
	result, err := RunLinter(RunLinterOptions{
		SingleThreaded: true,
		LintPlan:       lintPlan,
	})
	if err != nil {
		t.Fatalf("RunLinter: %v", err)
	}
	if result.LintedFileCount != int32(len(files)) {
		t.Fatalf("LintedFileCount = %d, want %d", result.LintedFileCount, len(files))
	}
	if got := cacheBuilds.Load(); got != 1 {
		t.Fatalf("source-only derived cache built %d times, want 1", got)
	}
}

func TestSourceOnlyProgramRunsProgramIndexedImportRule(t *testing.T) {
	program, paths := createTestProgramWithFiles(t, map[string]string{
		"a.ts": `import "./b"; export const a = 1;`,
		"b.ts": `import "./a"; export const b = 1;`,
	})
	files := []*ast.SourceFile{
		program.GetSourceFile(tspath.RootedFilePathFromAbsolute(paths["a.ts"])),
		program.GetSourceFile(tspath.RootedFilePathFromAbsolute(paths["b.ts"])),
	}
	for i, file := range files {
		if file == nil {
			t.Fatalf("fixture Program did not contain source file %d", i)
		}
	}
	sourceOnly := mustSourceOnlyTestProgram(t, program, files)

	var reports atomic.Int32
	programs := testPrograms(sourceOnly)
	lintPlan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
		Programs:         programs,
		TargetsByProgram: [][]string{{files[0].FileName().AsString()}},
		SingleThreaded:   true,
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:     no_cycle.NoCycleRule.Name,
				Severity: rule.SeverityError,
				Run: func(ctx rule.RuleContext) rule.RuleListeners {
					if got := lintprogram.FromContext(&ctx).ModuleGraph().Files(); !slices.Equal(got, files) {
						t.Fatalf("module graph files = %v, want complete source set", got)
					}
					return no_cycle.NoCycleRule.Run(ctx, nil)
				},
			}}
		},
	})
	result, err := RunLinter(RunLinterOptions{
		SingleThreaded: true,
		LintPlan:       lintPlan,
		Consumer: rule.DiagnosticConsumer{
			Report: func(diagnostic rule.RuleDiagnostic) {
				if diagnostic.RuleName != no_cycle.NoCycleRule.Name {
					t.Errorf("source-only diagnostic rule = %q", diagnostic.RuleName)
				}
				reports.Add(1)
			},
		},
	})
	if err != nil {
		t.Fatalf("RunLinter: %v", err)
	}
	if result.LintedFileCount != 1 || reports.Load() != 1 {
		t.Fatalf("source-only no-cycle result: files=%d reports=%d", result.LintedFileCount, reports.Load())
	}
}

func checkerFreeExecutionTestOptions(
	t *testing.T,
	singleThreaded bool,
	run func(rule.RuleContext) rule.RuleListeners,
) RunLinterOptions {
	t.Helper()
	fileCount := minCheckerFreeFilesPerLintWorker * 2
	sources := make(map[string]string, fileCount)
	names := make([]string, fileCount)
	for i := range fileCount {
		name := fmt.Sprintf("file-%03d.ts", i)
		names[i] = name
		sources[name] = "const value = 1;"
	}
	program, paths := createTestProgramWithFiles(t, sources)
	files := make([]*ast.SourceFile, 0, fileCount)
	for _, name := range names {
		file := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(paths[name]))
		if file == nil {
			t.Fatalf("fixture Program did not contain %s", name)
		}
		files = append(files, file)
	}
	programs := testPrograms(mustSourceOnlyTestProgram(t, program, files))
	targets := make([]string, len(files))
	for index, file := range files {
		targets[index] = file.FileName().AsString()
	}
	lintPlan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
		Programs:         programs,
		TargetsByProgram: [][]string{targets},
		SingleThreaded:   singleThreaded,
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:     "checker-free-concurrency",
				Severity: rule.SeverityError,
				Run:      run,
			}}
		},
	})
	return RunLinterOptions{
		SingleThreaded: singleThreaded,
		LintPlan:       lintPlan,
	}
}

func mustSourceOnlyTestProgram(t testing.TB, typeScript *compiler.Program, files []*ast.SourceFile) *lintprogram.Program {
	t.Helper()
	sourceProgram, err := lintprogram.NewFromBoundSources(typeScript, files)
	if err != nil {
		t.Fatalf("NewFromBoundSources: %v", err)
	}
	return sourceProgram
}

func wrapTestPrograms(programs ...*compiler.Program) []*lintprogram.Program {
	return lintprogram.NewFromCompilers(programs)
}

func testPrograms(programs ...*lintprogram.Program) []*lintprogram.Program {
	return programs
}
