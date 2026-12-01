package linter

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"weak"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"

	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/typeservice"
)

func TestPipelineReclaimsCompletedProgramWhileOtherConsumersRun(t *testing.T) {
	for _, mode := range []PluginExecution{PluginConcurrentJoined, PluginAfterNativeJoined} {
		for _, singleThreaded := range []bool{false, true} {
			for _, demand := range []rule.EditDemand{rule.EditDemandNone, rule.EditDemandAll} {
				t.Run(fmt.Sprintf("mode-%d-serial-%t-demand-%d", mode, singleThreaded, demand), func(t *testing.T) {
					var completedProgram weak.Pointer[compiler.Program]
					var completedSource weak.Pointer[ast.SourceFile]
					otherStarted := make(chan struct{})
					pluginStarted := make(chan struct{})
					resume := make(chan struct{})
					var resumeOnce sync.Once
					unblock := func() { resumeOnce.Do(func() { close(resume) }) }
					defer unblock()
					var releases atomic.Int32
					provider := GenerationProviderFunc(func(context.Context, SourceSnapshot) (Generation, ReleaseFunc, error) {
						completed, completedPaths := createTestProgramWithFilesAndCompilerOptions(t,
							map[string]string{"completed.ts": "const value = 1;"}, `{"noLib":true}`)
						other, otherPaths := createTestProgramWithFilesAndCompilerOptions(t,
							map[string]string{"other.ts": "const other = 1;"}, `{"noLib":true}`)
						completedProgram = weak.Make(completed)
						completedSource = weak.Make(completed.GetSourceFile(completedPaths["completed.ts"]))
						// A plugin rule may carry Go-only fields in the prepared plan.
						// Its wire projection must never keep this native closure.
						pluginRun := func(rule.RuleContext) rule.RuleListeners {
							runtime.KeepAlive(completed)
							return nil
						}
						return Generation{
							Native: NativeGeneration{
								// Serial work groups execute in reverse queue order.
								Programs:         []*program.Program{program.NewFromCompiler(other), program.NewFromCompiler(completed)},
								TargetsByProgram: [][]string{{otherPaths["other.ts"]}, {completedPaths["completed.ts"]}},
								SingleThreaded:   singleThreaded,
								RulesForFile: func(file *ast.SourceFile) []rule.ConfiguredRule {
									if strings.HasSuffix(file.FileName(), "/other.ts") {
										return []rule.ConfiguredRule{{Name: "native/wait", Run: func(rule.RuleContext) rule.RuleListeners {
											close(otherStarted)
											<-resume
											return nil
										}}}
									}
									return []rule.ConfiguredRule{
										{Name: "native/check", Run: func(ctx rule.RuleContext) rule.RuleListeners {
											span := core.NewTextRange(6, 11)
											ctx.ReportRangeWithDeferredFixes(span, rule.RuleMessage{Description: "native"}, func() []rule.RuleFix {
												return []rule.RuleFix{rule.RuleFixReplaceRange(span, "replacement")}
											})
											return nil
										}},
										{Name: "plugin/check", IsEslintPluginRule: true, Run: pluginRun},
									}
								},
							},
							Target: TargetProjection{ReadText: func(_ string, source ast.SourceFileLike) (string, error) {
								// Even an adapter reader that captures the compiler is
								// preparation-only when no source changes are planned.
								runtime.KeepAlive(completed)
								return source.Text(), nil
							}},
							Plugin: &PluginGeneration{ConfigForFile: func(string) EslintPluginFileConfig { return EslintPluginFileConfig{} }},
						}, func() { releases.Add(1) }, nil
					})
					type outcome struct {
						result PipelineResult
						err    error
					}
					done := make(chan outcome, 1)
					t.Cleanup(func() {
						unblock()
						<-done
					})
					go func() {
						defer close(done)
						result, err := RunPipeline(context.Background(), NewLintRequest(provider, ObservationPolicy{
							Plugin: mode,
							Demand: ArtifactDemand{Native: demand, Plugin: demand},
						}, EslintPluginDispatchFunc(func(_ context.Context, request EslintPluginLintRequest) (*EslintPluginLintResult, error) {
							close(pluginStarted)
							<-resume
							return &EslintPluginLintResult{Results: []EslintPluginFileResult{{
								FilePath:    request.Files[0].Path,
								Diagnostics: []EslintPluginDiagnostic{{RuleName: "plugin/check", Message: "plugin", StartPos: 6, EndPos: 11}},
							}}}, nil
						})))
						done <- outcome{result, err}
					}()
					startedConsumers := []<-chan struct{}{otherStarted}
					if mode == PluginConcurrentJoined {
						startedConsumers = append(startedConsumers, pluginStarted)
					}
					for _, started := range startedConsumers {
						select {
						case <-started:
						case got := <-done:
							t.Fatalf("pipeline ended before the blocking consumers started: %v", got.err)
						}
					}
					deadline := time.Now().Add(5 * time.Second)
					for completedProgram.Value() != nil || completedSource.Value() != nil {
						if time.Now().After(deadline) {
							t.Fatal("completed project remains reachable while another project and the plugin are blocked")
						}
						runtime.GC()
						runtime.Gosched()
					}
					if releases.Load() != 0 {
						t.Fatal("producer finalizer ran before all generation consumers joined")
					}
					unblock()
					got := <-done
					if got.err != nil || releases.Load() != 1 {
						t.Fatalf("pipeline error/releases = %v/%d", got.err, releases.Load())
					}
					if got.result.Observation.Native.Lint.LintedFileCount != 2 || len(got.result.Observation.Native.Diagnostics) != 1 {
						t.Fatalf("native result = %+v", got.result.Observation.Native)
					}
					plugin, joined := got.result.Observation.JoinedPluginOutcome()
					if !joined || len(plugin.Diagnostics) != 1 ||
						(mode == PluginConcurrentJoined && plugin.Diagnostics[0].SourceFile != got.result.Observation.Native.Diagnostics[0].SourceFile) {
						t.Fatal("native/plugin diagnostics lost their exact shared source frame")
					}
				})
			}
		}
	}
}

func TestPipelineCompletesTypeCheckBeforeReleasingProgram(t *testing.T) {
	var completedProgram weak.Pointer[compiler.Program]
	var completedSource weak.Pointer[ast.SourceFile]
	blocked := make(chan struct{})
	resume := make(chan struct{})
	var resumeOnce sync.Once
	unblock := func() { resumeOnce.Do(func() { close(resume) }) }
	defer unblock()
	provider := GenerationProviderFunc(func(context.Context, SourceSnapshot) (Generation, ReleaseFunc, error) {
		completed, paths := createTestProgramWithFilesAndCompilerOptions(t,
			map[string]string{"completed.ts": `export const value: number = "wrong";`}, `{}`)
		other, otherPaths := createTestProgramWithFilesAndCompilerOptions(t,
			map[string]string{"other.ts": `export const value = 1;`}, `{}`)
		completedProgram = weak.Make(completed)
		completedSource = weak.Make(completed.GetSourceFile(paths["completed.ts"]))
		return Generation{Native: NativeGeneration{
			Programs: wrapTestPrograms(other, completed),
			// The zero-target Program must still run type checking. The
			// serial work group visits the last queued Program first.
			TargetsByProgram: [][]string{{otherPaths["other.ts"]}, nil},
			TypeCheck:        true, SingleThreaded: true,
			RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{Name: "native/wait", Run: func(rule.RuleContext) rule.RuleListeners {
					close(blocked)
					<-resume
					return nil
				}}}
			},
		}}, nil, nil
	})
	type outcome struct {
		result PipelineResult
		err    error
	}
	done := make(chan outcome, 1)
	t.Cleanup(func() { unblock(); <-done })
	go func() {
		defer close(done)
		result, err := RunPipeline(context.Background(), NewLintRequest(provider, ObservationPolicy{ProgramExecution: ProgramComplete}, nil))
		done <- outcome{result, err}
	}()
	select {
	case <-blocked:
	case got := <-done:
		t.Fatalf("pipeline ended before the other Program blocked: %v", got.err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for completedProgram.Value() != nil || completedSource.Value() != nil {
		if time.Now().After(deadline) {
			t.Fatal("completed type-check task or its buffered diagnostic retained the Program/AST")
		}
		runtime.GC()
		runtime.Gosched()
	}
	unblock()
	got := <-done
	if got.err != nil || len(got.result.Observation.Native.Diagnostics) != 1 || got.result.Observation.Native.Diagnostics[0].RuleName != "TypeScript(TS2322)" {
		t.Fatalf("zero-target Program diagnostics/error = %+v/%v", got.result.Observation.Native.Diagnostics, got.err)
	}
}

func TestConcurrentPipelineJoinsPluginBatchesBeforeReleaseOnPanic(t *testing.T) {
	root := tspath.NormalizePath(t.TempDir())
	panicPath := tspath.ResolvePath(root, "panic.ts")
	waitPath := tspath.ResolvePath(root, "wait.ts")
	waitStarted := make(chan struct{})
	waitStopped := make(chan struct{})
	panicTriggered := make(chan struct{})
	resume := make(chan struct{})
	var resumeOnce sync.Once
	unblock := func() { resumeOnce.Do(func() { close(resume) }) }
	generation := Generation{
		Native: NativeGeneration{
			Programs:         []*program.Program{pipelineTestProgram(t, root, panicPath, "a"), pipelineTestProgram(t, root, waitPath, "b")},
			TargetsByProgram: [][]string{{panicPath}, {waitPath}},
			SingleThreaded:   true,
			RulesForFile: func(file *ast.SourceFile) []rule.ConfiguredRule {
				name := "plugin/panic"
				if file.FileName() == waitPath {
					name = "plugin/wait"
				}
				return []rule.ConfiguredRule{{Name: name, IsEslintPluginRule: true}}
			},
		},
		Target: TargetProjection{ReadText: func(_ string, source ast.SourceFileLike) (string, error) { return source.Text(), nil }},
		Plugin: &PluginGeneration{ConfigForFile: func(string) EslintPluginFileConfig { return EslintPluginFileConfig{} }},
	}
	var releases atomic.Int32
	const marker = "plugin failed"
	type outcome struct {
		result PipelineResult
		err    error
	}
	done := make(chan outcome, 1)
	t.Cleanup(func() { unblock(); <-done })
	go func() {
		defer close(done)
		result, err := RunPipeline(context.Background(), NewLintRequest(
			pipelineTestProvider(generation, func() {
				select {
				case <-waitStopped:
				default:
					t.Error("released generation before sibling plugin batch joined")
				}
				releases.Add(1)
			}),
			ObservationPolicy{PluginFailure: PluginKeepPartialWithSynthetic},
			EslintPluginDispatchFunc(func(_ context.Context, request EslintPluginLintRequest) (*EslintPluginLintResult, error) {
				if _, waiting := request.Rules["plugin/wait"]; waiting {
					close(waitStarted)
					<-resume
					close(waitStopped)
					return &EslintPluginLintResult{Results: []EslintPluginFileResult{{
						FilePath:    request.Files[0].Path,
						Diagnostics: []EslintPluginDiagnostic{{RuleName: "plugin/wait", Message: "surviving batch"}},
					}}}, nil
				}
				<-waitStarted
				close(panicTriggered)
				panic(marker)
			}),
		))
		done <- outcome{result, err}
	}()
	select {
	case <-panicTriggered:
	case got := <-done:
		t.Fatalf("pipeline ended before the panic batch started: %v", got.err)
	}
	select {
	case got := <-done:
		t.Fatalf("pipeline returned before its surviving plugin batch joined: %v", got.err)
	case <-time.After(30 * time.Millisecond):
	}
	unblock()
	got := <-done
	plugin, joined := got.result.Observation.JoinedPluginOutcome()
	if got.err != nil || !joined || plugin.DispatchError == nil || !strings.Contains(plugin.DispatchError.Error(), marker) ||
		len(plugin.Diagnostics) != 2 || releases.Load() != 1 {
		t.Fatalf("pipeline/plugin/releases = %v/%+v/%d, want recovered plugin error, surviving diagnostics, release once", got.err, plugin, releases.Load())
	}
}

func TestConcurrentPipelineJoinsNativeShardsBeforeReleaseOnPanic(t *testing.T) {
	previousProcs := runtime.GOMAXPROCS(2)
	defer runtime.GOMAXPROCS(previousProcs)
	waitStarted := make(chan struct{})
	waitStopped := make(chan struct{})
	panicTriggered := make(chan struct{})
	resume := make(chan struct{})
	var resumeOnce sync.Once
	unblock := func() { resumeOnce.Do(func() { close(resume) }) }
	const marker = "native shard failed"
	run := func(ctx rule.RuleContext) rule.RuleListeners {
		switch {
		case strings.HasSuffix(ctx.SourceFile.FileName(), "/file-000.ts"):
			<-waitStarted
			close(panicTriggered)
			panic(marker)
		case strings.HasSuffix(ctx.SourceFile.FileName(), "/file-128.ts"):
			close(waitStarted)
			<-resume
			if !ctx.Program().IsValid() || ctx.SourceFile.Text() != "const value = 1;" {
				t.Error("sibling shard lost its source generation")
			}
			ctx.ReportRange(core.NewTextRange(0, 5), rule.RuleMessage{Description: "sibling still reporting"})
			close(waitStopped)
		}
		return nil
	}
	options := checkerFreeExecutionTestOptions(t, false, run)
	plan := options.LintPlan.programs[0]
	paths := make([]string, len(plan.files))
	for index, file := range plan.files {
		paths[index] = file.file.FileName()
	}
	generation := Generation{Native: NativeGeneration{
		Programs:         []*program.Program{plan.program},
		TargetsByProgram: [][]string{paths},
		RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{Name: "native/panic", Run: run}}
		},
	}}
	var releases atomic.Int32
	done := make(chan any, 1)
	t.Cleanup(func() { unblock(); <-done })
	go func() {
		defer close(done)
		defer func() { done <- recover() }()
		_, _ = RunPipeline(context.Background(), NewLintRequest(pipelineTestProvider(generation, func() {
			select {
			case <-waitStopped:
			default:
				t.Error("released generation while a native sibling shard still borrowed it")
			}
			releases.Add(1)
		}), ObservationPolicy{}, nil))
	}()
	select {
	case <-panicTriggered:
	case value := <-done:
		t.Fatalf("pipeline ended before the panic shard started: %v", value)
	}
	select {
	case value := <-done:
		t.Fatalf("pipeline propagated panic before its native sibling joined: %v", value)
	case <-time.After(30 * time.Millisecond):
	}
	unblock()
	if value := <-done; value != marker || releases.Load() != 1 {
		t.Fatalf("panic/releases = %v/%d, want original panic/1", value, releases.Load())
	}
}

func TestPipelineSharedCompilerRemainsValidUntilLastProjectCompletes(t *testing.T) {
	var firstFacade weak.Pointer[program.Program]
	var sharedCompiler weak.Pointer[compiler.Program]
	blocked := make(chan struct{})
	resume := make(chan struct{})
	var resumeOnce sync.Once
	unblock := func() { resumeOnce.Do(func() { close(resume) }) }
	defer unblock()
	provider := GenerationProviderFunc(func(context.Context, SourceSnapshot) (Generation, ReleaseFunc, error) {
		raw, paths := createTestProgramWithFilesAndCompilerOptions(t,
			map[string]string{"first.ts": "const first = 1;", "second.ts": "const second = 2;"}, `{"noLib":true}`)
		first := program.NewFromCompiler(raw)
		second := program.NewFromCompiler(raw)
		firstFacade = weak.Make(first)
		sharedCompiler = weak.Make(raw)
		return Generation{Native: NativeGeneration{
			Programs:         []*program.Program{second, first},
			TargetsByProgram: [][]string{{paths["second.ts"]}, {paths["first.ts"]}},
			SingleThreaded:   true,
			RulesForFile: func(file *ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{Name: "native/shared", Run: func(ctx rule.RuleContext) rule.RuleListeners {
					if strings.HasSuffix(ctx.SourceFile.FileName(), "/second.ts") {
						close(blocked)
						<-resume
						if !ctx.Program().IsValid() || len(ctx.Program().SourceFiles()) != 2 || ctx.TypeChecker == nil {
							t.Error("ending the first task invalidated the shared compiler generation")
						}
					}
					ctx.ReportRange(core.NewTextRange(0, 5), rule.RuleMessage{Description: "valid source"})
					return nil
				}}}
			},
		}}, nil, nil
	})
	done := make(chan error, 1)
	t.Cleanup(func() { unblock(); <-done })
	go func() {
		defer close(done)
		_, err := RunPipeline(context.Background(), NewLintRequest(provider, ObservationPolicy{}, nil))
		done <- err
	}()
	select {
	case <-blocked:
	case err := <-done:
		t.Fatalf("pipeline finished before the second project blocked: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for firstFacade.Value() != nil {
		if time.Now().After(deadline) {
			t.Fatal("completed facade remains reachable")
		}
		runtime.GC()
		runtime.Gosched()
	}
	if sharedCompiler.Value() == nil {
		t.Fatal("shared compiler was collected while the second project still borrowed it")
	}
	unblock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestPipelinePublishesTextDiagnosticSources(t *testing.T) {
	for _, mode := range []PluginExecution{PluginConcurrentJoined, PluginAfterNativeJoined, pluginProgressiveAfterNative} {
		t.Run(fmt.Sprintf("mode-%d", mode), func(t *testing.T) {
			root := tspath.NormalizePath(t.TempDir())
			path := tspath.ResolvePath(root, "source.ts")
			const text = "const value = 1;\r\n"
			generation := pipelineTestGeneration(t, root, path, text, []rule.ConfiguredRule{
				{
					Name: "native/check", Severity: rule.SeverityWarning,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						ctx.ReportRange(core.NewTextRange(6, 11), rule.RuleMessage{Id: "value", Description: "value"})
						return nil
					},
				},
				{Name: "plugin/check", IsEslintPluginRule: true, Severity: rule.SeverityError},
			}, &EslintPluginFileConfig{})
			original := generation.Native.Programs[0].SourceFiles()[0]
			var releases int
			provider := pipelineTestProvider(generation, func() { releases++ })
			dispatch := EslintPluginDispatchFunc(func(_ context.Context, request EslintPluginLintRequest) (*EslintPluginLintResult, error) {
				if mode != PluginConcurrentJoined && releases != 1 {
					t.Fatalf("detached dispatch preceded generation release: %d", releases)
				}
				return &EslintPluginLintResult{Results: []EslintPluginFileResult{{
					FilePath:    request.Files[0].Path,
					Diagnostics: []EslintPluginDiagnostic{{RuleName: "plugin/check", Message: "plugin", StartPos: 6, EndPos: 11}},
				}}}, nil
			})
			var result PipelineResult
			var err error
			var pluginDiagnostics []rule.RuleDiagnostic
			if mode == pluginProgressiveAfterNative {
				presentation := &pipelineProgressiveDiagnostics{}
				result, err = RunPipeline(context.Background(), NewProgressiveLintRequest(provider, ArtifactDemand{}, presentation))
				if err != nil || presentation.run == nil || len(presentation.baseline) != 1 {
					t.Fatalf("progressive observation = %+v, error = %v", presentation, err)
				}
				if _, retained := presentation.baseline[0].SourceFile.(*ast.SourceFile); retained {
					t.Fatal("progressive baseline retained a compiler AST")
				}
				outcome, runErr := presentation.run.Run(context.Background(), dispatch)
				if runErr != nil || outcome.DispatchError != nil {
					t.Fatalf("progressive plugin errors = %v / %v", runErr, outcome.DispatchError)
				}
				pluginDiagnostics = outcome.Diagnostics
			} else {
				result, err = RunPipeline(context.Background(), NewLintRequest(provider, ObservationPolicy{
					Plugin: mode, Demand: ArtifactDemand{SourceFiles: true},
				}, dispatch))
				if err != nil {
					t.Fatal(err)
				}
				outcome, joined := result.Observation.JoinedPluginOutcome()
				if !joined {
					t.Fatal("joined plugin result is missing")
				}
				pluginDiagnostics = outcome.Diagnostics
				files := result.Observation.Native.Files
				if len(files) != 1 || files[0].SourceFile != original {
					t.Fatal("detaching diagnostics changed an explicitly requested AST artifact")
				}
			}
			if releases != 1 || len(result.Observation.Native.Diagnostics) != 1 || len(pluginDiagnostics) != 1 {
				t.Fatalf("release/native/plugin counts = %d / %d / %d", releases, len(result.Observation.Native.Diagnostics), len(pluginDiagnostics))
			}
			native := result.Observation.Native.Diagnostics[0]
			if native.FilePath != path || native.Severity != rule.SeverityWarning || native.Message.Id != "value" || native.Range != core.NewTextRange(6, 11) {
				t.Fatalf("native diagnostic metadata changed: %+v", native)
			}
			for _, diagnostic := range []rule.RuleDiagnostic{native, pluginDiagnostics[0]} {
				if _, retained := diagnostic.SourceFile.(*ast.SourceFile); retained {
					t.Fatal("published diagnostic retained a compiler AST")
				}
				if diagnostic.SourceFile.Text() != text {
					t.Fatalf("diagnostic text = %q", diagnostic.SourceFile.Text())
				}
			}
			if mode == PluginConcurrentJoined && native.SourceFile != pluginDiagnostics[0].SourceFile {
				t.Fatal("diagnostics from one source object did not share a text projection")
			}
		})
	}
}

func TestDiagnosticSourceProjectionPreservesIdentityAndPositions(t *testing.T) {
	root := tspath.NormalizePath(t.TempDir())
	path := tspath.ResolvePath(root, "source.ts")
	const text = "// 😀\r\nconst café = 1;\u2028debugger;\u2029"
	first := pipelineTestProgram(t, root, path, text).SourceFiles()[0]
	second := pipelineTestProgram(t, root, path, "const other = 2;").SourceFiles()[0]
	alreadyText := newTextSourceFile(text)
	fixes := []rule.RuleFix{{Range: core.NewTextRange(0, 0), Text: "// fix\n"}}
	suggestions := []rule.RuleSuggestion{{Message: rule.RuleMessage{Description: "suggestion"}, FixesArr: fixes}}
	original := rule.RuleDiagnostic{
		FilePath: path, SourceFile: first, RuleName: "native/check", Severity: rule.SeverityError,
		Message: rule.RuleMessage{Id: "message", Description: "message"}, Range: core.NewTextRange(0, len(text)),
		FixesPtr: &fixes, Suggestions: &suggestions, Origin: rule.DiagnosticOriginTypeScript, PreFormatted: true,
	}
	key := typeCheckDedupeKey{path: "/physical/source.ts", code: 2322, message: "type"}
	execution := observationUnitExecution{
		native: nativeObservationUnit{
			syntacticDiagnostics: []rule.RuleDiagnostic{{FilePath: path, SourceFile: first}},
			diagnostics: []rule.RuleDiagnostic{
				original,
				{FilePath: path, SourceFile: second},
				{FilePath: path, SourceFile: alreadyText},
				{FilePath: path},
			},
			typeDiagnostics: [][]collectedTypeCheckDiagnostic{{{
				key: key, ruleDiagnostic: rule.RuleDiagnostic{FilePath: path, SourceFile: first},
			}}},
		},
		pluginOutcome: EslintPluginDispatchOutcome{Diagnostics: []rule.RuleDiagnostic{{FilePath: path, SourceFile: first}}},
	}
	execution.detachDiagnosticSources()
	projected := execution.native.diagnostics[0]
	if _, retained := projected.SourceFile.(*ast.SourceFile); retained {
		t.Fatal("compiler source was not detached")
	}
	if projected.SourceFile != execution.pluginOutcome.Diagnostics[0].SourceFile || projected.SourceFile == execution.native.diagnostics[1].SourceFile {
		t.Fatal("source identity was replaced with path identity")
	}
	if execution.native.diagnostics[1].SourceFile.Text() != "const other = 2;" || execution.native.diagnostics[2].SourceFile != alreadyText || execution.native.diagnostics[3].SourceFile != nil {
		t.Fatal("projection changed a distinct, text-only, or missing source")
	}
	typeDiagnostic := execution.native.typeDiagnostics[0][0]
	if typeDiagnostic.key != key || typeDiagnostic.ruleDiagnostic.SourceFile != projected.SourceFile ||
		execution.native.syntacticDiagnostics[0].SourceFile != projected.SourceFile {
		t.Fatal("projection changed a frozen type key or source identity across diagnostic groups")
	}
	frame := projected.SourceFile
	projected.SourceFile = original.SourceFile
	if !reflect.DeepEqual(projected, original) {
		t.Fatal("projection changed diagnostic metadata, fixes, or suggestions")
	}
	execution.detachDiagnosticSources()
	if execution.native.diagnostics[0].SourceFile != frame {
		t.Fatal("repeated projection changed text source identity")
	}
	wantLines := first.ECMALineMap()
	var readers sync.WaitGroup
	for range 8 {
		readers.Go(func() {
			if frame.Text() != text || !slices.Equal(frame.ECMALineMap(), wantLines) {
				t.Error("source text or ECMAScript line map changed")
			}
			for pos := range text {
				line, column := scanner.GetECMALineAndUTF16CharacterOfPosition(frame, pos)
				wantLine, wantColumn := scanner.GetECMALineAndUTF16CharacterOfPosition(first, pos)
				if line != wantLine || column != wantColumn {
					t.Errorf("position %d = %d:%d, want %d:%d", pos, line, column, wantLine, wantColumn)
				}
			}
		})
	}
	readers.Wait()
}

func TestPipelineDetachesTypeCheckOnlyDiagnostics(t *testing.T) {
	program, _ := createTestProgramWithFiles(t, map[string]string{
		"source.ts": "const value: number = 'text';",
	})
	generation := Generation{Native: NativeGeneration{
		Programs: wrapTestPrograms(program), TypeCheck: true, SingleThreaded: true,
	}}
	result, err := RunPipeline(context.Background(), NewLintRequest(
		pipelineTestProvider(generation, nil), ObservationPolicy{}, nil,
	))
	if err != nil {
		t.Fatal(err)
	}
	diagnostics := result.Observation.Native.Diagnostics
	if len(diagnostics) == 0 {
		t.Fatal("missing type-check-only diagnostics")
	}
	for _, diagnostic := range diagnostics {
		if _, retained := diagnostic.SourceFile.(*ast.SourceFile); retained {
			t.Fatal("type-check-only diagnostic retained a compiler AST")
		}
	}
}

func TestProgressivePipelineChecksCancellationAfterRelease(t *testing.T) {
	root := tspath.NormalizePath(t.TempDir())
	fileName := tspath.ResolvePath(root, "source.ts")
	generation := pipelineTestGeneration(t, root, fileName, "a", nil, nil)
	ctx, cancel := context.WithCancel(context.Background())
	presentation := &pipelineProgressiveDiagnostics{}
	result, err := RunPipeline(ctx, NewProgressiveLintRequest(
		pipelineTestProvider(generation, ReleaseFunc(cancel)),
		ArtifactDemand{},
		presentation,
	))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("pipeline error = %v, want cancellation raised by release", err)
	}
	if result.Observation.Native.Lint != nil {
		t.Fatal("post-release canceled observation was published")
	}
	if presentation.baseline != nil || presentation.run != nil {
		t.Fatal("canceled progressive result reached presentation ports")
	}
}

func TestProgressivePipelineOwnsReleasePresentationGateAndSubmissionOrder(t *testing.T) {
	t.Run("eligible enrichment", func(t *testing.T) {
		root := tspath.NormalizePath(t.TempDir())
		fileName := tspath.ResolvePath(root, "source.ts")
		generation := pipelineTestGeneration(
			t,
			root,
			fileName,
			"const value = 1;",
			[]rule.ConfiguredRule{{Name: "plugin/check", IsEslintPluginRule: true}},
			&EslintPluginFileConfig{},
		)
		released := false
		presented := false
		presentation := &pipelineProgressiveDiagnostics{
			onPublish: func() {
				if !released {
					t.Fatal("baseline was published before generation release")
				}
				presented = true
			},
			onSubmit: func() {
				if !presented {
					t.Fatal("enrichment was submitted before baseline publication")
				}
			},
		}
		result, err := RunPipeline(context.Background(), NewProgressiveLintRequest(
			pipelineTestProvider(generation, func() { released = true }),
			ArtifactDemand{Plugin: rule.EditDemandAll},
			presentation,
		))
		if err != nil {
			t.Fatal(err)
		}
		if presentation.run == nil || !released || !presented {
			t.Fatalf("run/released/presented = %v/%v/%v", presentation.run != nil, released, presented)
		}
		if _, complete := result.Observation.CompleteDiagnostics(); complete {
			t.Fatal("progressive result reported complete before enrichment")
		}
	})

	for _, test := range []struct {
		name         string
		text         string
		pluginConfig *EslintPluginFileConfig
		rules        []rule.ConfiguredRule
	}{
		{
			name:         "target syntax error",
			text:         "const value = ;",
			pluginConfig: &EslintPluginFileConfig{},
			rules:        []rule.ConfiguredRule{{Name: "plugin/check", IsEslintPluginRule: true}},
		},
		{name: "no plugin work", text: "const value = 1;"},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := tspath.NormalizePath(t.TempDir())
			fileName := tspath.ResolvePath(root, "source.ts")
			generation := pipelineTestGeneration(t, root, fileName, test.text, test.rules, test.pluginConfig)
			presentation := &pipelineProgressiveDiagnostics{}
			result, err := RunPipeline(context.Background(), NewProgressiveLintRequest(
				pipelineTestProvider(generation, nil),
				ArtifactDemand{Plugin: rule.EditDemandAll},
				presentation,
			))
			if err != nil {
				t.Fatal(err)
			}
			if presentation.run != nil {
				t.Fatal("ineligible enrichment was submitted")
			}
			if _, complete := result.Observation.CompleteDiagnostics(); !complete {
				t.Fatal("baseline without enrichment was reported incomplete")
			}
		})
	}
}

func TestConcurrentPipelineChecksCancellationAfterRelease(t *testing.T) {
	root := tspath.NormalizePath(t.TempDir())
	fileName := tspath.ResolvePath(root, "source.ts")
	generation := pipelineTestGeneration(t, root, fileName, "a", nil, nil)
	ctx, cancel := context.WithCancel(context.Background())
	result, err := RunPipeline(ctx, NewLintRequest(
		pipelineTestProvider(generation, ReleaseFunc(cancel)),
		ObservationPolicy{Plugin: PluginConcurrentJoined},
		nil,
	))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("pipeline error = %v, want cancellation raised by release", err)
	}
	if result.Observation.Native.Lint != nil {
		t.Fatal("post-release canceled observation was published")
	}
}

func TestPipelineAfterNativeReleasesBeforePluginDispatch(t *testing.T) {
	root := tspath.NormalizePath(t.TempDir())
	fileName := tspath.ResolvePath(root, "source.ts")
	generation := pipelineTestGeneration(
		t,
		root,
		fileName,
		"a",
		[]rule.ConfiguredRule{{Name: "plugin/check", IsEslintPluginRule: true}},
		&EslintPluginFileConfig{},
	)
	var releases atomic.Int32
	_, err := RunPipeline(context.Background(), NewLintRequest(
		pipelineTestProvider(generation, func() { releases.Add(1) }),
		ObservationPolicy{
			Demand:        ArtifactDemand{Plugin: rule.EditDemandAll},
			Plugin:        PluginAfterNativeJoined,
			PluginFailure: PluginDiscardOnFailure,
		},
		EslintPluginDispatchFunc(func(_ context.Context, request EslintPluginLintRequest) (*EslintPluginLintResult, error) {
			if releases.Load() != 1 {
				t.Fatalf("release count at plugin dispatch = %d, want 1", releases.Load())
			}
			return &EslintPluginLintResult{Results: []EslintPluginFileResult{{FilePath: request.Files[0].Path}}}, nil
		}),
	))
	if err != nil {
		t.Fatal(err)
	}
	if releases.Load() != 1 {
		t.Fatalf("release calls = %d, want 1", releases.Load())
	}
}

func TestProgressivePluginRunIsFrozenAndSingleUse(t *testing.T) {
	root := tspath.NormalizePath(t.TempDir())
	fileName := tspath.ResolvePath(root, "source.ts")
	settings := map[string]any{"value": "frozen"}
	options := []any{map[string]any{"choice": "frozen"}}
	generation := pipelineTestGeneration(
		t,
		root,
		fileName,
		"const value = 1;",
		[]rule.ConfiguredRule{{
			Name:               "plugin/check",
			IsEslintPluginRule: true,
			Options:            options,
		}},
		&EslintPluginFileConfig{Settings: settings},
	)
	var releases atomic.Int32
	presentation := &pipelineProgressiveDiagnostics{}
	_, err := RunPipeline(context.Background(), NewProgressiveLintRequest(
		pipelineTestProvider(generation, func() { releases.Add(1) }),
		ArtifactDemand{Plugin: rule.EditDemandAll},
		presentation,
	))
	if err != nil {
		t.Fatal(err)
	}
	if presentation.run == nil || releases.Load() != 1 {
		t.Fatalf("enrichment/release = %v/%d, want non-nil/1", presentation.run != nil, releases.Load())
	}
	settings["value"] = "mutated"
	options[0].(map[string]any)["choice"] = "mutated"
	var request EslintPluginLintRequest
	outcome, err := presentation.run.Run(context.Background(), EslintPluginDispatchFunc(func(_ context.Context, got EslintPluginLintRequest) (*EslintPluginLintResult, error) {
		request = got
		return &EslintPluginLintResult{Results: []EslintPluginFileResult{{FilePath: got.Files[0].Path}}}, nil
	}))
	if err != nil || outcome.DispatchError != nil {
		t.Fatalf("work errors = %v/%v", err, outcome.DispatchError)
	}
	frozenOptions := request.Rules["plugin/check"].Options
	if request.Files[0].Settings["value"] != "frozen" ||
		len(frozenOptions) != 1 || frozenOptions[0].(map[string]any)["choice"] != "frozen" {
		t.Fatalf("deferred request retained mutable config: %+v", request)
	}
	if _, err := presentation.run.Run(context.Background(), EslintPluginDispatchFunc(func(context.Context, EslintPluginLintRequest) (*EslintPluginLintResult, error) {
		return &EslintPluginLintResult{}, nil
	})); !errors.Is(err, ErrDeferredPluginRunAlreadyInvoked) {
		t.Fatalf("second run error = %v, want ErrDeferredPluginRunAlreadyInvoked", err)
	}
}

func TestConcurrentPipelineCancelsAndJoinsPluginBeforeReleaseOnNativePanic(t *testing.T) {
	root := tspath.NormalizePath(t.TempDir())
	fileName := tspath.ResolvePath(root, "source.ts")
	pluginStarted := make(chan struct{})
	pluginStopped := make(chan struct{})
	generation := pipelineTestGeneration(
		t,
		root,
		fileName,
		"a",
		[]rule.ConfiguredRule{
			{
				Name: "native/panic",
				Run: func(rule.RuleContext) rule.RuleListeners {
					<-pluginStarted
					panic("native failed")
				},
			},
			{Name: "plugin/check", IsEslintPluginRule: true},
		},
		&EslintPluginFileConfig{},
	)
	var releases atomic.Int32
	var recovered any
	func() {
		defer func() { recovered = recover() }()
		_, _ = RunPipeline(context.Background(), NewLintRequest(
			pipelineTestProvider(generation, func() {
				select {
				case <-pluginStopped:
				default:
					t.Fatal("generation released before plugin dispatch joined")
				}
				releases.Add(1)
			}),
			ObservationPolicy{Plugin: PluginConcurrentJoined},
			EslintPluginDispatchFunc(func(pluginCtx context.Context, _ EslintPluginLintRequest) (*EslintPluginLintResult, error) {
				close(pluginStarted)
				<-pluginCtx.Done()
				close(pluginStopped)
				return nil, pluginCtx.Err()
			}),
		))
	}()
	if recovered == nil || releases.Load() != 1 {
		t.Fatalf("panic/releases = %v/%d, want panic/1", recovered, releases.Load())
	}
}

func TestPipelineAdmitsLoadingAndReclaimsBeforeNextLoad(t *testing.T) {
	t.Run("memory-budget-gates-acquisition", func(t *testing.T) {
		previous := runtime.GOMAXPROCS(8)
		t.Cleanup(func() { runtime.GOMAXPROCS(previous) })

		root := tspath.NormalizePath(t.TempDir())
		firstPath := tspath.ResolvePath(root, "first.ts")
		secondPath := tspath.ResolvePath(root, "second.ts")
		firstEntered := make(chan struct{})
		releaseFirst := make(chan struct{})
		unblockFirst := sync.OnceFunc(func() { close(releaseFirst) })
		secondAcquireStarted := make(chan struct{}, 1)
		finished := make(chan struct{})
		t.Cleanup(func() {
			unblockFirst()
			joinProgramAdmissionTestWorker(t, finished)
		})

		loads := []GenerationLoad{
			{
				TargetCount:   1,
				RootFileCount: 1400,
				CheckerCount:  4,
				Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					return pipelineTestGeneration(t, root, firstPath, "export const first = 1;", []rule.ConfiguredRule{{
						Name: "native/first",
						Run: func(rule.RuleContext) rule.RuleListeners {
							close(firstEntered)
							<-releaseFirst
							return nil
						},
					}}, nil), nil, nil
				},
			},
			{
				TargetCount:   1,
				RootFileCount: 1400,
				CheckerCount:  4,
				Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					secondAcquireStarted <- struct{}{}
					return pipelineTestGeneration(t, root, secondPath, "export const second = 2;", []rule.ConfiguredRule{{
						Name: "native/second",
						Run:  func(rule.RuleContext) rule.RuleListeners { return nil },
					}}, nil), nil, nil
				},
			},
		}

		done := make(chan error, 1)
		go func() {
			defer close(finished)
			_, err := RunPipeline(
				context.Background(),
				NewLintRequest(
					pipelinePlanProvider{plan: GenerationPlan{Loads: loads}},
					ObservationPolicy{ProgramExecution: ProgramComplete},
					nil,
				),
			)
			done <- err
		}()

		select {
		case <-firstEntered:
		case <-time.After(5 * time.Second):
			t.Fatal("first heavy load did not start")
		}
		// Despite GOMAXPROCS=8 and only 1 active Program, the second 1,400-root
		// load exceeds defaultProgramMemoryBudget and must NOT enter Acquire yet.
		select {
		case <-secondAcquireStarted:
			t.Fatal("second heavy load entered Acquire before first load released its memory budget")
		case <-time.After(30 * time.Millisecond):
		}
		unblockFirst()
		select {
		case <-secondAcquireStarted:
		case <-time.After(5 * time.Second):
			t.Fatal("second heavy load never entered Acquire after first load finished")
		}
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("RunPipeline: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("lint pipeline did not finish")
		}
	})

	for _, mixed := range []bool{false, true} {
		t.Run(fmt.Sprintf("mixed-%t", mixed), func(t *testing.T) {
			previous := runtime.GOMAXPROCS(1)
			defer runtime.GOMAXPROCS(previous)
			var completed weak.Pointer[compiler.Program]
			var source weak.Pointer[ast.SourceFile]
			var running atomic.Bool
			var releases atomic.Int32
			loads := make([]GenerationLoad, 2)
			for index := range loads {
				loads[index] = GenerationLoad{TargetCount: 1, CheckerCount: 1, Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					if running.Load() {
						t.Error("next Program constructed before the previous native work released capacity")
					}
					if index == 1 {
						if releases.Load() != 1 {
							t.Error("previous lease was not released before the next load")
						}
						deadline := time.Now().Add(5 * time.Second)
						for completed.Value() != nil || source.Value() != nil {
							if time.Now().After(deadline) {
								t.Error("completed Program or diagnostic AST retained into the next load")
								break
							}
							runtime.GC()
							runtime.Gosched()
						}
					}
					cp, paths := createTestProgramWithFilesAndCompilerOptions(t, map[string]string{"file.ts": "const value = 1;"}, `{"noLib":true}`)
					if index == 0 {
						completed = weak.Make(cp)
						source = weak.Make(cp.GetSourceFile(paths["file.ts"]))
					}
					generation := Generation{Native: NativeGeneration{
						Programs: []*program.Program{program.NewFromCompiler(cp)}, TargetsByProgram: [][]string{{paths["file.ts"]}},
						RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
							rules := []rule.ConfiguredRule{{Name: "native/check", Run: func(ctx rule.RuleContext) rule.RuleListeners {
								running.Store(true)
								defer running.Store(false)
								runtime.Gosched()
								ctx.ReportRange(core.NewTextRange(6, 11), rule.RuleMessage{Description: "native"})
								return nil
							}}}
							if mixed {
								rules = append(rules, rule.ConfiguredRule{Name: "plugin/check", IsEslintPluginRule: true, Severity: rule.SeverityError})
							}
							return rules
						},
					}, Target: TargetProjection{
						Path:     func(string) string { return fmt.Sprintf("target-%d.ts", index) },
						ReadText: func(_ string, source ast.SourceFileLike) (string, error) { return source.Text(), nil },
					}}
					if mixed {
						generation.Plugin = &PluginGeneration{}
					}
					return generation, func() { releases.Add(1) }, nil
				}}
			}
			provider := pipelinePlanProvider{plan: GenerationPlan{Loads: loads}}
			result, err := RunPipeline(context.Background(), NewLintRequest(provider, ObservationPolicy{ProgramExecution: ProgramComplete, Demand: ArtifactDemand{LintedFiles: true}}, EslintPluginDispatchFunc(func(_ context.Context, request EslintPluginLintRequest) (*EslintPluginLintResult, error) {
				return &EslintPluginLintResult{Results: []EslintPluginFileResult{{FilePath: request.Files[0].Path, Diagnostics: []EslintPluginDiagnostic{{RuleName: "plugin/check", Message: "plugin"}}}}}, nil
			})))
			if err != nil {
				t.Fatal(err)
			}
			if releases.Load() != 2 {
				t.Fatalf("release count: %d", releases.Load())
			}
			observation := result.Observation.Native
			if len(observation.Files) != 2 {
				t.Fatalf("selected paths = %+v", observation.Files)
			}
			for index, file := range observation.Files {
				if file.Path != fmt.Sprintf("target-%d.ts", index) || file.SourceFile != nil {
					t.Fatalf("path-only result changed selection or retained an AST: %+v", file)
				}
			}
			wantRules := 1
			if mixed {
				wantRules++
			}
			if observation.Lint.LintedFileCount != 2 || len(observation.Diagnostics) != 2 || len(observation.Lint.ExecutedRules) != wantRules {
				t.Fatalf("incomplete admitted result: %+v", observation)
			}
			for index, diagnostic := range observation.Diagnostics {
				if diagnostic.FilePath != fmt.Sprintf("target-%d.ts", index) || diagnostic.SourceFile.Text() != "const value = 1;" {
					t.Fatalf("lost target identity or text: %+v", diagnostic)
				}
			}
			if mixed {
				outcome, ok := result.Observation.JoinedPluginOutcome()
				if !ok || len(outcome.Diagnostics) != 2 {
					t.Fatalf("lost mixed results: %+v", outcome)
				}
			}
		})
	}
}

func TestPipelineJoinsAcquiredUnitsAfterLoadFailure(t *testing.T) {
	root := tspath.NormalizePath(t.TempDir())
	path := tspath.ResolvePath(root, "file.ts")
	var released atomic.Int32
	wantErr := errors.New("compiler rejected a planned root")
	provider := pipelinePlanProvider{plan: GenerationPlan{Loads: []GenerationLoad{
		{TargetCount: 1, Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
			return pipelineTestGeneration(t, root, path, "const value = 1;", nil, nil), func() { released.Add(1) }, nil
		}},
		{TargetCount: 1, Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
			return Generation{}, nil, wantErr
		}},
	}}}
	result, err := RunPipeline(context.Background(), NewLintRequest(provider, ObservationPolicy{}, nil))
	if !errors.Is(err, wantErr) || len(result.Observation.Native.Diagnostics) != 0 || released.Load() != 1 {
		t.Fatalf("failed partial observation escaped: error=%v result=%+v released=%d", err, result, released.Load())
	}
}

func TestPipelineRetainsConfiguredPoolUntilLastPluginBorrower(t *testing.T) {
	previous := runtime.GOMAXPROCS(4)
	defer runtime.GOMAXPROCS(previous)
	pluginStarted := make(chan struct{})
	resume := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(resume) })
	defer unblock()
	var releases atomic.Int32
	var query atomic.Pointer[EslintPluginTypeRequest]
	loads := make([]GenerationLoad, 2)
	for index := range loads {
		loads[index] = GenerationLoad{TargetCount: 1, CheckerCount: 4, Acquire: func(ctx context.Context) (Generation, ReleaseFunc, error) {
			if index == 1 {
				if releases.Load() != 1 {
					t.Error("next pool was constructed before the previous binding's last borrower joined")
				}
				if request := query.Load(); request != nil {
					if _, err := QueryEslintPluginTypes(ctx, *request); !errors.Is(err, ErrPluginTypeSessionClosed) {
						t.Errorf("next pool saw a live previous session: %v", err)
					}
				}
			}
			cp, paths := createTestProgramWithFilesAndCompilerOptions(t,
				map[string]string{"file.ts": "const value = 1;"}, `{"noLib":true}`)
			return Generation{
				Native: NativeGeneration{
					Programs: wrapTestPrograms(cp), TargetsByProgram: [][]string{{paths["file.ts"]}},
					RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
						if index == 0 {
							return []rule.ConfiguredRule{
								{Name: "native/check", Run: func(rule.RuleContext) rule.RuleListeners { return nil }},
								{Name: "plugin/check", IsEslintPluginRule: true},
							}
						}
						return nil
					},
				},
				Plugin: &PluginGeneration{ConfigForFile: func(string) EslintPluginFileConfig {
					return EslintPluginFileConfig{TypeServices: true}
				}},
				Target: TargetProjection{ReadText: func(_ string, source ast.SourceFileLike) (string, error) { return source.Text(), nil }},
			}, func() { releases.Add(1) }, nil
		}}
	}
	done := make(chan error, 1)
	go func() {
		_, err := RunPipeline(context.Background(), NewLintRequest(
			pipelinePlanProvider{plan: GenerationPlan{Loads: loads}}, ObservationPolicy{},
			EslintPluginDispatchFunc(func(ctx context.Context, request EslintPluginLintRequest) (*EslintPluginLintResult, error) {
				if len(request.Files) == 0 {
					return &EslintPluginLintResult{}, nil
				}
				file := request.Files[0]
				if file.TypeServices == nil {
					return nil, errors.New("plugin file did not receive type services")
				}
				service := file.TypeServices
				read := EslintPluginTypeRequest{Session: service.Session, Generation: service.Binding.Generation, Queries: []typeservice.Query{{Scope: service.Binding.Scope, Request: &typeservice.CheckerRequest{Op: "void"}}}}
				result, err := QueryEslintPluginTypes(ctx, read)
				if err != nil {
					return nil, fmt.Errorf("query before joining the plugin: %w", err)
				}
				if len(result.Packets) != 1 {
					return nil, fmt.Errorf("typed plugin query returned %d packets", len(result.Packets))
				}
				query.Store(&read)
				close(pluginStarted)
				<-resume
				return &EslintPluginLintResult{Results: []EslintPluginFileResult{{FilePath: file.Path}}}, nil
			}),
		))
		done <- err
	}()
	select {
	case <-pluginStarted:
	case err := <-done:
		t.Fatalf("pipeline ended before the last borrower started: %v", err)
	}
	if releases.Load() != 0 {
		t.Error("binding released while its plugin borrower was blocked")
	}
	unblock()
	if err := <-done; err != nil || releases.Load() != 2 {
		t.Fatalf("error=%v, releases=%d", err, releases.Load())
	}
}

func TestPipelineLoadsPreserveTypeCheckOrderAndDeduplication(t *testing.T) {
	root := tspath.NormalizePath(t.TempDir())
	paths := writeFiles(t, root, map[string]string{
		"shared.d.ts":     "interface Parent { value: string; } interface Child extends Parent { value: number; }",
		"a/tsconfig.json": `{"files":["file.ts","../shared.d.ts"]}`,
		"b/tsconfig.json": `{"files":["file.ts","../shared.d.ts"]}`,
		"c/tsconfig.json": `{"files":["file.ts"]}`,
		"a/file.ts":       "export const value = 1;",
		"b/file.ts":       "export const value = 2;",
		"c/file.ts":       `export const value: number = "wrong";`,
	})
	for _, mode := range []ProgramExecution{ProgramPhases, ProgramComplete} {
		for _, typeCheckOnly := range []bool{false, true} {
			t.Run(fmt.Sprintf("mode-%d-only-%t", mode, typeCheckOnly), func(t *testing.T) {
				loads := make([]GenerationLoad, 3)
				for index, name := range []string{"a", "b", "c"} {
					loads[index] = GenerationLoad{TargetCount: 1, CheckerCount: 4, Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
						cp := createProgramFromTsconfigDir(t, tspath.ResolvePath(root, name))
						generation := Generation{
							Native: NativeGeneration{Programs: wrapTestPrograms(cp), TypeCheck: true},
							Target: TargetProjection{Path: func(path string) string {
								if path == paths["shared.d.ts"] {
									return tspath.ResolvePath(root, name+"/shared.d.ts")
								}
								return path
							}},
						}
						if !typeCheckOnly {
							generation.Native.TargetsByProgram = [][]string{nil}
							if index < 2 {
								generation.Native.TargetsByProgram[0] = []string{paths[name+"/file.ts"]}
							}
							generation.Native.RulesForFile = func(*ast.SourceFile) []rule.ConfiguredRule {
								return []rule.ConfiguredRule{{Name: "native/query", RequiresTypeInfo: true, Run: func(ctx rule.RuleContext) rule.RuleListeners {
									ctx.ReportRange(core.NewTextRange(13, 18), rule.RuleMessage{Description: "native"})
									return rule.RuleListeners{ast.KindIdentifier: func(node *ast.Node) { ctx.TypeChecker.GetTypeAtLocation(node) }}
								}}}
							}
						}
						return generation, nil, nil
					}}
				}
				result, err := RunPipeline(context.Background(), NewLintRequest(
					pipelinePlanProvider{plan: GenerationPlan{Loads: loads}}, ObservationPolicy{ProgramExecution: mode}, nil))
				if err != nil {
					t.Fatal(err)
				}
				counts := make(map[string]int)
				seenType := false
				var typeOrder []string
				for _, diagnostic := range result.Observation.Native.Diagnostics {
					counts[diagnostic.RuleName]++
					if strings.HasPrefix(diagnostic.RuleName, "TypeScript(") {
						seenType = true
						typeOrder = append(typeOrder, diagnostic.RuleName+" "+diagnostic.FilePath)
						if _, retainsAST := diagnostic.SourceFile.(*ast.SourceFile); retainsAST {
							t.Fatal("frozen type diagnostics retained a compiler AST")
						}
					} else if seenType {
						t.Fatal("type diagnostics preceded native reports from a later load")
					}
				}
				wantNative := 2
				if typeCheckOnly {
					wantNative = 0
				}
				if counts["native/query"] != wantNative || counts["TypeScript(TS2430)"] != 1 || counts["TypeScript(TS2322)"] != 1 {
					t.Fatalf("lost native/type-only coverage or cross-load deduplication: %v", counts)
				}
				wantTypeOrder := []string{
					"TypeScript(TS2430) " + tspath.ResolvePath(root, "a/shared.d.ts"),
					"TypeScript(TS2322) " + paths["c/file.ts"],
				}
				if !slices.Equal(typeOrder, wantTypeOrder) {
					t.Fatalf("changed Program diagnostic order or first-declaration survivor: got %v, want %v", typeOrder, wantTypeOrder)
				}
			})
		}
	}
}

func TestPipelineLoadsPublishSyntaxBeforeNativeReports(t *testing.T) {
	root := tspath.NormalizePath(t.TempDir())
	validPath := tspath.ResolvePath(root, "valid.ts")
	brokenPath := tspath.ResolvePath(root, "broken.ts")
	loads := []GenerationLoad{
		{TargetCount: 1, Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
			return pipelineTestGeneration(t, root, validPath, "const value = 1;", []rule.ConfiguredRule{{
				Name: "native/report", Run: func(ctx rule.RuleContext) rule.RuleListeners {
					ctx.ReportRange(core.NewTextRange(0, 5), rule.RuleMessage{Description: "native"})
					return nil
				},
			}}, nil), nil, nil
		}},
		{TargetCount: 1, Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
			return pipelineTestGeneration(t, root, brokenPath, "const value = ;", nil, nil), nil, nil
		}},
	}
	result, err := RunPipeline(context.Background(), NewLintRequest(
		pipelinePlanProvider{plan: GenerationPlan{Loads: loads, SingleThreaded: true}}, ObservationPolicy{}, nil))
	if err != nil {
		t.Fatal(err)
	}
	diagnostics := result.Observation.Native.Diagnostics
	if len(diagnostics) != 2 || diagnostics[0].Origin != rule.DiagnosticOriginTypeScript ||
		diagnostics[0].FilePath != brokenPath || diagnostics[1].RuleName != "native/report" || diagnostics[1].FilePath != validPath {
		t.Fatalf("later load's syntax diagnostic must precede earlier native reports: %+v", diagnostics)
	}
}

func TestPipelineSyntaxOnlyPluginDowngradesAndReclaimsProgramBeforePluginCompletes(t *testing.T) {
	previous := runtime.GOMAXPROCS(8)
	t.Cleanup(func() { runtime.GOMAXPROCS(previous) })

	var firstProgram weak.Pointer[compiler.Program]
	pluginBlocked := make(chan struct{})
	releasePlugin := make(chan struct{})
	unblockPlugin := sync.OnceFunc(func() { close(releasePlugin) })
	secondAcquired := make(chan struct{}, 1)
	finished := make(chan struct{})
	t.Cleanup(func() {
		unblockPlugin()
		joinProgramAdmissionTestWorker(t, finished)
	})

	loads := []GenerationLoad{
		{
			TargetCount:   1,
			RootFileCount: 1100,
			CheckerCount:  4,
			Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
				cp, paths := createTestProgramWithFilesAndCompilerOptions(
					t,
					map[string]string{"first.ts": "export const first = 1;"},
					`{"noLib":true}`,
				)
				firstProgram = weak.Make(cp)
				return Generation{
					Native: NativeGeneration{
						Programs:         []*program.Program{program.NewFromCompiler(cp)},
						TargetsByProgram: [][]string{{paths["first.ts"]}},
						RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
							return []rule.ConfiguredRule{
								{Name: "native/first", Run: func(rule.RuleContext) rule.RuleListeners { return nil }},
								{Name: "plugin/first", IsEslintPluginRule: true, Severity: rule.SeverityError},
							}
						},
					},
					Plugin: &PluginGeneration{},
					Target: TargetProjection{
						ReadText: func(_ string, source ast.SourceFileLike) (string, error) { return source.Text(), nil },
					},
				}, nil, nil
			},
		},
		{
			TargetCount:   1,
			RootFileCount: 1000,
			CheckerCount:  4,
			Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
				cp, paths := createTestProgramWithFilesAndCompilerOptions(
					t,
					map[string]string{"second.ts": "export const second = 2;"},
					`{"noLib":true}`,
				)
				secondAcquired <- struct{}{}
				return Generation{
					Native: NativeGeneration{
						Programs:         []*program.Program{program.NewFromCompiler(cp)},
						TargetsByProgram: [][]string{{paths["second.ts"]}},
						RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
							return []rule.ConfiguredRule{{Name: "native/second", Run: func(rule.RuleContext) rule.RuleListeners { return nil }}}
						},
					},
					Target: TargetProjection{
						ReadText: func(_ string, source ast.SourceFileLike) (string, error) { return source.Text(), nil },
					},
				}, nil, nil
			},
		},
	}

	done := make(chan error, 1)
	go func() {
		defer close(finished)
		_, err := RunPipeline(
			context.Background(),
			NewLintRequest(
				pipelinePlanProvider{plan: GenerationPlan{Loads: loads}},
				ObservationPolicy{ProgramExecution: ProgramComplete},
				EslintPluginDispatchFunc(func(_ context.Context, request EslintPluginLintRequest) (*EslintPluginLintResult, error) {
					close(pluginBlocked)
					<-releasePlugin
					return &EslintPluginLintResult{Results: []EslintPluginFileResult{{FilePath: request.Files[0].Path}}}, nil
				}),
			),
		)
		done <- err
	}()

	select {
	case <-pluginBlocked:
	case <-time.After(5 * time.Second):
		t.Fatal("first unit did not enter plugin dispatch")
	}
	// Because the first unit is request-owned (ReleaseFunc == nil) and its
	// plugin is syntax-only, downgradeAfterNative must immediately admit the
	// second heavy unit and allow GC to reclaim the first compiler.Program
	// while plugin IPC is still blocked.
	select {
	case <-secondAcquired:
	case <-time.After(5 * time.Second):
		t.Fatal("second heavy load remained blocked while first unit awaited syntax-only plugin IPC")
	}
	deadline := time.Now().Add(5 * time.Second)
	for firstProgram.Value() != nil {
		if time.Now().After(deadline) {
			t.Fatal("first compiler.Program remained reachable while awaiting syntax-only plugin IPC")
		}
		runtime.GC()
		runtime.Gosched()
	}
	unblockPlugin()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("RunPipeline: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("pipeline did not finish after unblocking plugin")
	}
}

func TestPipelineTypedPluginDowngradesShardsWhileKeepingProgramAndMemoryBudget(t *testing.T) {
	previous := runtime.GOMAXPROCS(4)
	t.Cleanup(func() { runtime.GOMAXPROCS(previous) })

	pluginStarted := make(chan struct{})
	releasePlugin := make(chan struct{})
	unblockPlugin := sync.OnceFunc(func() { close(releasePlugin) })
	heavyAcquired := make(chan struct{}, 1)
	lightAcquired := make(chan struct{}, 1)
	finished := make(chan struct{})
	t.Cleanup(func() {
		unblockPlugin()
		joinProgramAdmissionTestWorker(t, finished)
	})

	// Under GOMAXPROCS=4 and defaultProgramMemoryBudget=1650:
	// - Load 0 (RootFileCount=800, CheckerCount=4, weight=1190) runs native lint
	//   then enters post-native typed plugin dispatch (`pluginAfterNative`),
	//   releasing holdsProgram and 3 of 4 CPU shards while preserving its full
	//   4-checker resident weight (1190).
	// - Load 1 (RootFileCount=300, CheckerCount=4, weight=690) stays blocked on
	//   memory budget (1190 + 690 = 1880 > 1650), proving checkerPool memory is
	//   never prematurely discounted while typeservice.Session is active.
	// - Load 2 (RootFileCount=100, CheckerCount=2, weight=300) backfills onto the
	//   freed shards immediately (1 + 2 < 4, 1190 + 300 <= 1650).
	loads := []GenerationLoad{
		{
			TargetCount:   1,
			RootFileCount: 800,
			CheckerCount:  4,
			Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
				cp, paths := createTestProgramWithFilesAndCompilerOptions(
					t,
					map[string]string{"first.ts": "export const first = 1;"},
					`{"noLib":true}`,
				)
				return Generation{
					Native: NativeGeneration{
						Programs:         wrapTestPrograms(cp),
						TargetsByProgram: [][]string{{paths["first.ts"]}},
						RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
							return []rule.ConfiguredRule{
								{Name: "native/first", Run: func(rule.RuleContext) rule.RuleListeners { return nil }},
								{Name: "plugin/typed", IsEslintPluginRule: true, Severity: rule.SeverityError},
							}
						},
					},
					Plugin: &PluginGeneration{ConfigForFile: func(string) EslintPluginFileConfig {
						return EslintPluginFileConfig{TypeServices: true}
					}},
					Target: TargetProjection{
						ReadText: func(_ string, source ast.SourceFileLike) (string, error) { return source.Text(), nil },
					},
				}, nil, nil
			},
		},
		{
			TargetCount:   1,
			RootFileCount: 300,
			CheckerCount:  4,
			Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
				heavyAcquired <- struct{}{}
				cp, paths := createTestProgramWithFilesAndCompilerOptions(
					t,
					map[string]string{"heavy.ts": "export const heavy = 2;"},
					`{"noLib":true}`,
				)
				return Generation{
					Native: NativeGeneration{
						Programs:         wrapTestPrograms(cp),
						TargetsByProgram: [][]string{{paths["heavy.ts"]}},
						RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
							return []rule.ConfiguredRule{{Name: "native/heavy", Run: func(rule.RuleContext) rule.RuleListeners { return nil }}}
						},
					},
					Target: TargetProjection{
						ReadText: func(_ string, source ast.SourceFileLike) (string, error) { return source.Text(), nil },
					},
				}, nil, nil
			},
		},
		{
			TargetCount:   1,
			RootFileCount: 100,
			CheckerCount:  2,
			Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
				lightAcquired <- struct{}{}
				cp, paths := createTestProgramWithFilesAndCompilerOptions(
					t,
					map[string]string{"light.ts": "export const light = 3;"},
					`{"noLib":true}`,
				)
				return Generation{
					Native: NativeGeneration{
						Programs:         wrapTestPrograms(cp),
						TargetsByProgram: [][]string{{paths["light.ts"]}},
						RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
							return []rule.ConfiguredRule{{Name: "native/light", Run: func(rule.RuleContext) rule.RuleListeners { return nil }}}
						},
					},
					Target: TargetProjection{
						ReadText: func(_ string, source ast.SourceFileLike) (string, error) { return source.Text(), nil },
					},
				}, nil, nil
			},
		},
	}

	done := make(chan error, 1)
	go func() {
		defer close(finished)
		_, err := RunPipeline(
			context.Background(),
			NewLintRequest(
				pipelinePlanProvider{plan: GenerationPlan{Loads: loads}},
				ObservationPolicy{ProgramExecution: ProgramComplete},
				EslintPluginDispatchFunc(func(_ context.Context, request EslintPluginLintRequest) (*EslintPluginLintResult, error) {
					if len(request.Files) == 0 {
						return &EslintPluginLintResult{}, nil
					}
					close(pluginStarted)
					<-releasePlugin
					return &EslintPluginLintResult{Results: []EslintPluginFileResult{{FilePath: request.Files[0].Path}}}, nil
				}),
			),
		)
		done <- err
	}()

	select {
	case <-pluginStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("typed plugin dispatch did not start")
	}
	select {
	case <-lightAcquired:
	case <-time.After(5 * time.Second):
		t.Fatal("lightweight sibling did not backfill after typed plugin released excess native shards")
	}
	select {
	case <-heavyAcquired:
		t.Fatal("heavy sibling bypassed retained Program memory budget while typed plugin was active")
	case <-time.After(30 * time.Millisecond):
	}
	unblockPlugin()
	select {
	case <-heavyAcquired:
	case <-time.After(5 * time.Second):
		t.Fatal("heavy sibling did not enter Acquire after typed plugin completed")
	}
	if err := <-done; err != nil {
		t.Fatalf("RunPipeline: %v", err)
	}
}

func TestPipelineStreamedSmallCheckerFreeBatchesPipelineConcurrently(t *testing.T) {
	previous := runtime.GOMAXPROCS(12)
	t.Cleanup(func() { runtime.GOMAXPROCS(previous) })

	root := tspath.NormalizePath(t.TempDir())
	threeActive := make(chan struct{})
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	finished := make(chan struct{})
	t.Cleanup(func() {
		unblock()
		joinProgramAdmissionTestWorker(t, finished)
	})

	var activeLoads atomic.Int32
	var signaled atomic.Bool
	loads := make([]GenerationLoad, 3)
	for i := range loads {
		filePath := tspath.ResolvePath(root, fmt.Sprintf("batch-%d.ts", i))
		loads[i] = GenerationLoad{
			TargetCount:   256,
			RootFileCount: 256,
			CheckerCount:  0,
			Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
				if activeLoads.Add(1) >= 3 && signaled.CompareAndSwap(false, true) {
					close(threeActive)
				}
				<-release
				activeLoads.Add(-1)
				return pipelineTestGeneration(t, root, filePath, "export const v = 1;", []rule.ConfiguredRule{{
					Name: "native/noop",
					Run:  func(rule.RuleContext) rule.RuleListeners { return nil },
				}}, nil), nil, nil
			},
		}
	}

	done := make(chan error, 1)
	go func() {
		defer close(finished)
		_, err := RunPipeline(
			context.Background(),
			NewLintRequest(
				pipelinePlanProvider{plan: GenerationPlan{Loads: loads}},
				ObservationPolicy{ProgramExecution: ProgramComplete},
				nil,
			),
		)
		done <- err
	}()

	select {
	case <-threeActive:
	case <-time.After(5 * time.Second):
		t.Fatal("three 256-file checker-free loads did not pipeline concurrently under GOMAXPROCS=12")
	}
	unblock()
	if err := <-done; err != nil {
		t.Fatalf("RunPipeline: %v", err)
	}
}

func TestPipelineTypedPluginReleasesComputeSlotAcrossSubprojects(t *testing.T) {
	previous := runtime.GOMAXPROCS(8)
	t.Cleanup(func() { runtime.GOMAXPROCS(previous) })

	// Fill all maxAdmittedPrograms (4) with lightweight typed-plugin subprojects
	// that finish native lint and block inside typed plugin IPC (`pluginAfterNative`).
	// Because downgradeAfterNative releases holdsProgram (while activeUnits <= 4 + 3
	// and full 4-checker weight 5 * 275 = 1375 <= 1650), the next subproject
	// immediately enters Acquire and finishes native lint without waiting for the
	// first 4 subprojects' Node IPC to finish.
	const initialCount = maxAdmittedPrograms
	allPluginsBlocked := make(chan struct{})
	releasePlugins := make(chan struct{})
	unblockPlugins := sync.OnceFunc(func() { close(releasePlugins) })
	extraNativeFinished := make(chan struct{})
	finished := make(chan struct{})
	t.Cleanup(func() {
		unblockPlugins()
		joinProgramAdmissionTestWorker(t, finished)
	})

	var blockedPlugins atomic.Int32
	var signaled atomic.Bool
	loads := make([]GenerationLoad, initialCount+1)
	for i := range loads {
		idx := i
		loads[i] = GenerationLoad{
			TargetCount:   1,
			RootFileCount: 20,
			CheckerCount:  4,
			Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
				fileName := fmt.Sprintf("sub-%d.ts", idx)
				cp, paths := createTestProgramWithFilesAndCompilerOptions(
					t,
					map[string]string{fileName: "export const v = 1;"},
					`{"noLib":true}`,
				)
				if idx == initialCount {
					return Generation{
						Native: NativeGeneration{
							Programs:         wrapTestPrograms(cp),
							TargetsByProgram: [][]string{{paths[fileName]}},
							RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
								return []rule.ConfiguredRule{{
									Name: "native/extra",
									Run: func(rule.RuleContext) rule.RuleListeners {
										close(extraNativeFinished)
										return nil
									},
								}}
							},
						},
						Target: TargetProjection{
							ReadText: func(_ string, source ast.SourceFileLike) (string, error) { return source.Text(), nil },
						},
					}, nil, nil
				}
				return Generation{
					Native: NativeGeneration{
						Programs:         wrapTestPrograms(cp),
						TargetsByProgram: [][]string{{paths[fileName]}},
						RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
							return []rule.ConfiguredRule{
								{Name: "native/check", Run: func(rule.RuleContext) rule.RuleListeners { return nil }},
								{Name: "plugin/typed", IsEslintPluginRule: true, Severity: rule.SeverityError},
							}
						},
					},
					Plugin: &PluginGeneration{ConfigForFile: func(string) EslintPluginFileConfig {
						return EslintPluginFileConfig{TypeServices: true}
					}},
					Target: TargetProjection{
						ReadText: func(_ string, source ast.SourceFileLike) (string, error) { return source.Text(), nil },
					},
				}, nil, nil
			},
		}
	}

	done := make(chan error, 1)
	go func() {
		defer close(finished)
		_, err := RunPipeline(
			context.Background(),
			NewLintRequest(
				pipelinePlanProvider{plan: GenerationPlan{Loads: loads}},
				ObservationPolicy{ProgramExecution: ProgramComplete},
				EslintPluginDispatchFunc(func(_ context.Context, request EslintPluginLintRequest) (*EslintPluginLintResult, error) {
					if len(request.Files) == 0 {
						return &EslintPluginLintResult{}, nil
					}
					if blockedPlugins.Add(1) == initialCount && signaled.CompareAndSwap(false, true) {
						close(allPluginsBlocked)
					}
					<-releasePlugins
					return &EslintPluginLintResult{Results: []EslintPluginFileResult{{FilePath: request.Files[0].Path}}}, nil
				}),
			),
		)
		done <- err
	}()

	select {
	case <-allPluginsBlocked:
	case <-time.After(5 * time.Second):
		t.Fatalf("%d typed-plugin subprojects did not enter pluginAfterNative", initialCount)
	}
	select {
	case <-extraNativeFinished:
	case <-time.After(5 * time.Second):
		t.Fatal("next subproject remained stalled on holdsProgram while prior units awaited typed plugin IPC")
	}
	unblockPlugins()
	if err := <-done; err != nil {
		t.Fatalf("RunPipeline: %v", err)
	}
}
