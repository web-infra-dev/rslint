package linter

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
	"weak"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/microsoft/TypeScript/tsc/shim/tsoptions"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"

	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/program/checkerpool"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/typeservice"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs/projectfs"
	"github.com/web-infra-dev/rslint/internal/utils/sysmem"
)

func TestPipelineReclaimsCompletedProgramWhileOtherConsumersRun(t *testing.T) {
	for _, mode := range []PluginExecution{PluginConcurrentJoined, PluginAfterNativeJoined} {
		for _, singleThreaded := range []bool{false, true} {
			for _, demand := range []rule.EditDemand{rule.EditDemandNone, rule.EditDemandAll, rule.EditDemandAutofix} {
				fixing := demand == rule.EditDemandAutofix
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
						completedSource = weak.Make(completed.GetSourceFile(tspath.RootedFilePathFromAbsolute(completedPaths["completed.ts"])))
						// A plugin rule may carry Go-only fields in the prepared plan.
						// Its wire projection must never keep this native closure.
						pluginRun := func(rule.RuleContext) rule.RuleListeners {
							runtime.KeepAlive(completed)
							return nil
						}
						readText := func(_ string, source ast.SourceFileLike) (string, error) {
							return source.Text(), nil
						}
						if !fixing {
							// Non-fix requests only need this closure during preparation.
							readText = func(_ string, source ast.SourceFileLike) (string, error) {
								runtime.KeepAlive(completed)
								return source.Text(), nil
							}
						}
						return Generation{
							Native: NativeGeneration{
								// Serial work groups execute in reverse queue order.
								Programs:         program.NewOwnedFromProjectPlan([]*compiler.Program{other, completed}, new(byte)),
								TargetsByProgram: [][]string{{otherPaths["other.ts"]}, {completedPaths["completed.ts"]}},
								SingleThreaded:   singleThreaded,
								RulesForFile: func(file *ast.SourceFile) []rule.ConfiguredRule {
									if strings.HasSuffix(file.FileName().AsString(), "/other.ts") {
										return []rule.ConfiguredRule{{Name: "native/wait", Run: func(rule.RuleContext) rule.RuleListeners {
											close(otherStarted)
											<-resume
											return nil
										}}}
									}
									return []rule.ConfiguredRule{
										{Name: "native/check", Run: func(ctx rule.RuleContext) rule.RuleListeners {
											span := core.NewTextRange(6, 11)
											if fixing {
												ctx.ReportRange(span, rule.RuleMessage{Description: "native"})
												return nil
											}
											ctx.ReportRangeWithDeferredFixes(span, rule.RuleMessage{Description: "native"}, func() []rule.RuleFix {
												return []rule.RuleFix{rule.RuleFixReplaceRange(span, "replacement")}
											})
											return nil
										}},
										{Name: "plugin/check", IsEslintPluginRule: true, Run: pluginRun},
									}
								},
							},
							Target: TargetProjection{ReadText: readText},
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
						policy := ObservationPolicy{
							Plugin: mode,
							Demand: ArtifactDemand{Native: demand, Plugin: demand},
						}
						dispatch := EslintPluginDispatchFunc(func(_ context.Context, request EslintPluginLintRequest) (*EslintPluginLintResult, error) {
							close(pluginStarted)
							<-resume
							return &EslintPluginLintResult{Results: []EslintPluginFileResult{{
								FilePath:    request.Files[0].Path,
								Diagnostics: []EslintPluginDiagnostic{{RuleName: "plugin/check", Message: "plugin", StartPos: 6, EndPos: 11}},
							}}}, nil
						})
						request := NewLintRequest(provider, policy, dispatch)
						if fixing {
							request = NewAutofixRequest(provider, policy, AutofixPolicy{StableRuleSets: true, VerifyAfterLastRound: true}, dispatch)
						}
						result, err := RunPipeline(context.Background(), request)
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
					for completedProgram.Value() != nil || (!fixing && completedSource.Value() != nil) {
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
		completedSource = weak.Make(completed.GetSourceFile(tspath.RootedFilePathFromAbsolute(paths["completed.ts"])))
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
				if file.FileName().AsString() == waitPath {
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
	secondShardSuffix := fmt.Sprintf("/file-%03d.ts", minCheckerFreeFilesPerLintWorker)
	run := func(ctx rule.RuleContext) rule.RuleListeners {
		switch {
		case strings.HasSuffix(ctx.SourceFile.FileName().AsString(), "/file-000.ts"):
			<-waitStarted
			close(panicTriggered)
			panic(marker)
		case strings.HasSuffix(ctx.SourceFile.FileName().AsString(), secondShardSuffix):
			close(waitStarted)
			<-resume
			if !program.FromContext(&ctx).IsValid() || ctx.SourceFile.Text() != "const value = 1;" {
				t.Error("sibling shard lost its source generation")
			}
			ctx.ReportRange(core.NewTextRange(0, 5), rule.RuleMessage{Description: "sibling still reporting"})
			close(waitStopped)
		}
		return nil
	}
	options := checkerFreeExecutionTestOptions(t, false, run)
	plan := options.LintPlan.Programs()[0]
	paths := make([]string, len(plan.Files))
	for index, file := range plan.Files {
		paths[index] = file.File.FileName().AsString()
	}
	generation := Generation{Native: NativeGeneration{
		Programs:         []*program.Program{plan.Program},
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
					if strings.HasSuffix(ctx.SourceFile.FileName().AsString(), "/second.ts") {
						close(blocked)
						<-resume
						if !program.FromContext(&ctx).IsValid() || len(program.FromContext(&ctx).SourceFiles()) != 2 || ctx.TypeChecker == nil {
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

func TestPipelineJoinedPluginLazyLineMap(t *testing.T) {
	const repeatCount = 10_000
	const lineText = "void 0;\n"
	text := strings.Repeat(lineText, repeatCount)

	t.Run("clean-plugin-skips-line-map", func(t *testing.T) {
		root := tspath.NormalizePath(t.TempDir())
		path := tspath.ResolvePath(root, "large.ts")
		generation := pipelineTestGeneration(t, root, path, text, []rule.ConfiguredRule{
			{Name: "plugin/check", IsEslintPluginRule: true, Severity: rule.SeverityError},
		}, &EslintPluginFileConfig{})
		sf := generation.Native.Programs[0].SourceFiles()[0]
		ecmaLineMapField := reflect.ValueOf(sf).Elem().FieldByName("ecmaLineMap")
		if !ecmaLineMapField.IsValid() {
			t.Fatal("ast.SourceFile missing expected ecmaLineMap field")
		}
		if ecmaLineMapField.Len() != 0 {
			t.Fatalf("precondition failed: SourceFile ecmaLineMap already populated (%d entries)", ecmaLineMapField.Len())
		}

		dispatch := EslintPluginDispatchFunc(func(_ context.Context, request EslintPluginLintRequest) (*EslintPluginLintResult, error) {
			return &EslintPluginLintResult{Results: []EslintPluginFileResult{{
				FilePath: request.Files[0].Path,
			}}}, nil
		})
		result, err := RunPipeline(context.Background(), NewLintRequest(
			pipelineTestProvider(generation, nil),
			ObservationPolicy{
				Plugin: PluginConcurrentJoined,
				Demand: ArtifactDemand{SourceFiles: true},
			},
			dispatch,
		))
		if err != nil {
			t.Fatalf("RunPipeline: %v", err)
		}
		outcome, joined := result.Observation.JoinedPluginOutcome()
		if !joined {
			t.Fatal("joined plugin result is missing")
		}
		if len(outcome.Diagnostics) != 0 || len(result.Observation.Native.Diagnostics) != 0 {
			t.Fatalf("unexpected diagnostics: native=%d plugin=%d",
				len(result.Observation.Native.Diagnostics), len(outcome.Diagnostics))
		}
		if gotLen := reflect.ValueOf(sf).Elem().FieldByName("ecmaLineMap").Len(); gotLen != 0 {
			t.Fatalf("clean joined plugin run eagerly populated SourceFile ecmaLineMap (%d entries)", gotLen)
		}
		projected, ok := diagnosticTextSource(sf).(*textSourceFile)
		if !ok {
			t.Fatalf("diagnosticTextSource type = %T, want *textSourceFile", diagnosticTextSource(sf))
		}
		if projected.lineMap != nil {
			t.Fatalf("clean joined plugin run eagerly populated textSourceFile.lineMap (%d entries)", len(projected.lineMap))
		}
	})

	t.Run("diagnostic-computes-line-map-without-retaining-ast", func(t *testing.T) {
		root := tspath.NormalizePath(t.TempDir())
		path := tspath.ResolvePath(root, "large.ts")
		lastLineStart := len(text) - len(lineText)
		lastLineEnd := lastLineStart + len("void 0")

		var weakSource weak.Pointer[ast.SourceFile]
		provider := GenerationProviderFunc(func(context.Context, SourceSnapshot) (Generation, ReleaseFunc, error) {
			generation := pipelineTestGeneration(t, root, path, text, []rule.ConfiguredRule{
				{Name: "plugin/check", IsEslintPluginRule: true, Severity: rule.SeverityError},
			}, &EslintPluginFileConfig{})
			weakSource = weak.Make(generation.Native.Programs[0].SourceFiles()[0])
			return generation, nil, nil
		})
		dispatch := EslintPluginDispatchFunc(func(_ context.Context, request EslintPluginLintRequest) (*EslintPluginLintResult, error) {
			return &EslintPluginLintResult{Results: []EslintPluginFileResult{{
				FilePath: request.Files[0].Path,
				Diagnostics: []EslintPluginDiagnostic{{
					RuleName: "plugin/check",
					Message:  "void",
					StartPos: lastLineStart,
					EndPos:   lastLineEnd,
				}},
			}}}, nil
		})
		result, err := RunPipeline(context.Background(), NewLintRequest(
			provider,
			ObservationPolicy{Plugin: PluginConcurrentJoined},
			dispatch,
		))
		if err != nil {
			t.Fatalf("RunPipeline: %v", err)
		}
		outcome, joined := result.Observation.JoinedPluginOutcome()
		if !joined || len(outcome.Diagnostics) != 1 {
			t.Fatalf("joined=%v diagnostics=%d, want true / 1", joined, len(outcome.Diagnostics))
		}
		diag := outcome.Diagnostics[0]
		tsf, ok := diag.SourceFile.(*textSourceFile)
		if !ok {
			t.Fatalf("diagnostic SourceFile type = %T, want *textSourceFile", diag.SourceFile)
		}
		if tsf.lineMap != nil {
			t.Fatalf("diagnostic SourceFile eagerly populated lineMap before position lookup (%d entries)", len(tsf.lineMap))
		}

		deadline := time.Now().Add(5 * time.Second)
		for weakSource.Value() != nil {
			if time.Now().After(deadline) {
				t.Fatal("diagnostic textSourceFile retained original *ast.SourceFile across GC")
			}
			runtime.GC()
			runtime.Gosched()
		}

		startLine, startCol := scanner.GetECMALineAndUTF16CharacterOfPosition(diag.SourceFile, lastLineStart)
		endLine, endCol := scanner.GetECMALineAndUTF16CharacterOfPosition(diag.SourceFile, lastLineEnd)
		if startLine != repeatCount-1 || startCol != 0 || endLine != repeatCount-1 || endCol != 6 {
			t.Fatalf("position = (%d:%d)-(%d:%d), want (%d:0)-(%d:6)",
				startLine, startCol, endLine, endCol, repeatCount-1, repeatCount-1)
		}
		if want := core.ComputeECMALineStarts(text); !slices.Equal(diag.SourceFile.ECMALineMap(), want) {
			t.Fatal("lazy ECMALineMap() did not match ComputeECMALineStarts(text)")
		}
		runtime.KeepAlive(diag)
	})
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
	pinStandardTestMemoryBudget(t)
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
						source = weak.Make(cp.GetSourceFile(tspath.RootedFilePathFromAbsolute(paths["file.ts"])))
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
		defer close(done)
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
	pinStandardTestMemoryBudget(t)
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

func createInMemoryCompilerProgramAt(
	root string,
	sourceFiles map[string]string,
	parseCache *projectfs.ParseCache,
) (*compiler.Program, map[string]string, error) {
	overlay := make(map[string]string, len(sourceFiles))
	paths := make(map[string]string, len(sourceFiles))
	roots := make([]string, 0, len(sourceFiles))
	for name, content := range sourceFiles {
		full := tspath.ResolvePath(root, name)
		overlay[full] = content
		paths[name] = full
		roots = append(roots, full)
	}
	slices.Sort(roots)
	fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), overlay)
	host := hostfs.CreateCompilerHost(root, fs)
	if parseCache != nil {
		host = projectfs.WithParseCache(host, parseCache)
	}
	cp, err := hostfs.CreateProgramFromOptionsLenient(
		false,
		&core.CompilerOptions{NoLib: core.TSTrue},
		roots,
		host,
	)
	return cp, paths, err
}

func createInMemoryCompilerProgram(
	t *testing.T,
	sourceFiles map[string]string,
) (*compiler.Program, map[string]string) {
	t.Helper()
	cp, paths, err := createInMemoryCompilerProgramAt(tspath.NormalizePath(t.TempDir()), sourceFiles, nil)
	if err != nil {
		t.Fatalf("CreateProgramFromOptionsLenient: %v", err)
	}
	return cp, paths
}

func TestPipelineTypedPluginDowngradesShardsWhileKeepingProgramAndMemoryBudget(t *testing.T) {
	pinStandardTestMemoryBudget(t)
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
	firstFiles := make(map[string]string, 800)
	firstFiles["first.ts"] = "export const first = 1;"
	for idx := 1; idx < 800; idx++ {
		firstFiles[fmt.Sprintf("dep_%03d.ts", idx)] = "export const v = 1;"
	}
	heavyFiles := make(map[string]string, 300)
	heavyFiles["heavy.ts"] = "export const heavy = 2;"
	for idx := 1; idx < 300; idx++ {
		heavyFiles[fmt.Sprintf("heavy_%03d.ts", idx)] = "export const v = 2;"
	}
	loads := []GenerationLoad{
		{
			TargetCount:   1,
			RootFileCount: 800,
			CheckerCount:  4,
			Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
				cp, paths := createInMemoryCompilerProgram(t, firstFiles)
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
				cp, paths := createInMemoryCompilerProgram(t, heavyFiles)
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
	pinStandardTestMemoryBudget(t)
	t.Run("admits four 192-file batches before native lint under GOMAXPROCS=4", func(t *testing.T) {
		previous := runtime.GOMAXPROCS(4)
		t.Cleanup(func() { runtime.GOMAXPROCS(previous) })

		const batchCount = 4
		const filesPerBatch = 192
		fourAdmitted := make(chan struct{})
		releaseAcquire := make(chan struct{})
		unblockAcquire := sync.OnceFunc(func() { close(releaseAcquire) })
		finished := make(chan struct{})
		t.Cleanup(func() {
			unblockAcquire()
			joinProgramAdmissionTestWorker(t, finished)
		})

		var admittedBeforeNative atomic.Int32
		var signaled atomic.Bool
		var lintedFiles atomic.Int32
		loads := make([]GenerationLoad, batchCount)
		for b := range loads {
			batchIdx := b
			batchRoot := tspath.NormalizePath(t.TempDir())
			batchFiles := make(map[string]string, filesPerBatch)
			for f := range filesPerBatch {
				batchFiles[fmt.Sprintf("b%d_f%03d.ts", batchIdx, f)] = "export const v = 1;\n"
			}
			loads[b] = GenerationLoad{
				TargetCount:   filesPerBatch,
				RootFileCount: filesPerBatch,
				CheckerCount:  0,
				Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					if admittedBeforeNative.Add(1) == batchCount && signaled.CompareAndSwap(false, true) {
						close(fourAdmitted)
					}
					<-releaseAcquire
					overlay := make(map[string]string, filesPerBatch)
					targets := make([]string, 0, filesPerBatch)
					for name, text := range batchFiles {
						full := tspath.ResolvePath(batchRoot, name)
						overlay[full] = text
						targets = append(targets, full)
					}
					fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), overlay)
					prog, err := program.NewFromRoots(program.RootOptions{
						RootFileNames:   targets,
						Host:            hostfs.CreateCompilerHost(batchRoot, fs),
						CompilerOptions: &core.CompilerOptions{},
						SingleThreaded:  true,
					})
					if err != nil {
						return Generation{}, nil, err
					}
					return Generation{
						Native: NativeGeneration{
							Programs:         []*program.Program{prog},
							TargetsByProgram: [][]string{targets},
							RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
								return []rule.ConfiguredRule{{
									Name: "native/count",
									Run: func(rule.RuleContext) rule.RuleListeners {
										lintedFiles.Add(1)
										return nil
									},
								}}
							},
						},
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
					nil,
				),
			)
			done <- err
		}()

		select {
		case <-fourAdmitted:
		case <-time.After(5 * time.Second):
			t.Fatalf("admitted %d of %d 192-file batches before native lint under GOMAXPROCS=4, want %d",
				admittedBeforeNative.Load(), batchCount, batchCount)
		}
		unblockAcquire()
		if err := <-done; err != nil {
			t.Fatalf("RunPipeline: %v", err)
		}
		if got := lintedFiles.Load(); got != batchCount*filesPerBatch {
			t.Fatalf("lintedFiles = %d, want %d", got, batchCount*filesPerBatch)
		}
	})

	t.Run("splits 192-file streamed batch across 4 native workers when CPU budget allows", func(t *testing.T) {
		previous := runtime.GOMAXPROCS(12)
		t.Cleanup(func() { runtime.GOMAXPROCS(previous) })

		const filesPerBatch = 192
		fourShardsActive := make(chan struct{})
		releaseShards := make(chan struct{})
		unblockShards := sync.OnceFunc(func() { close(releaseShards) })
		secondRelease := make(chan struct{})
		unblockSecond := sync.OnceFunc(func() { close(secondRelease) })
		finished := make(chan struct{})
		t.Cleanup(func() {
			unblockShards()
			unblockSecond()
			joinProgramAdmissionTestWorker(t, finished)
		})

		batchRoots := [2]string{
			tspath.NormalizePath(t.TempDir()),
			tspath.NormalizePath(t.TempDir()),
		}
		var inBatch0Native atomic.Int32
		var signaled atomic.Bool
		buildBatch := func(batchIdx int, trackShards bool) (Generation, error) {
			root := batchRoots[batchIdx]
			overlay := make(map[string]string, filesPerBatch)
			targets := make([]string, 0, filesPerBatch)
			for f := range filesPerBatch {
				full := tspath.ResolvePath(root, fmt.Sprintf("b%d_f%03d.ts", batchIdx, f))
				overlay[full] = "export const v = 1;\n"
				targets = append(targets, full)
			}
			fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), overlay)
			prog, err := program.NewFromRoots(program.RootOptions{
				RootFileNames:   targets,
				Host:            hostfs.CreateCompilerHost(root, fs),
				CompilerOptions: &core.CompilerOptions{},
				SingleThreaded:  true,
			})
			if err != nil {
				return Generation{}, err
			}
			return Generation{
				Native: NativeGeneration{
					Programs:         []*program.Program{prog},
					TargetsByProgram: [][]string{targets},
					RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
						return []rule.ConfiguredRule{{
							Name: "native/barrier",
							Run: func(rule.RuleContext) rule.RuleListeners {
								if trackShards {
									if inBatch0Native.Add(1) >= 4 && signaled.CompareAndSwap(false, true) {
										close(fourShardsActive)
									}
									<-releaseShards
									inBatch0Native.Add(-1)
								}
								return nil
							},
						}}
					},
				},
				Target: TargetProjection{
					ReadText: func(_ string, source ast.SourceFileLike) (string, error) { return source.Text(), nil },
				},
			}, nil
		}

		loads := []GenerationLoad{
			{
				TargetCount:   filesPerBatch,
				RootFileCount: filesPerBatch,
				CheckerCount:  0,
				Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					gen, err := buildBatch(0, true)
					return gen, nil, err
				},
			},
			{
				TargetCount:   filesPerBatch,
				RootFileCount: filesPerBatch,
				CheckerCount:  0,
				Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					<-secondRelease
					gen, err := buildBatch(1, false)
					return gen, nil, err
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
		case <-fourShardsActive:
		case <-time.After(5 * time.Second):
			t.Fatal("192-file streamed batch did not fan out across 4 native workers under GOMAXPROCS=12")
		}
		unblockShards()
		unblockSecond()
		if err := <-done; err != nil {
			t.Fatalf("RunPipeline: %v", err)
		}
	})
}

func TestPipelineBidirectionalWeightReconciliationAndPrivateImports(t *testing.T) {
	pinStandardTestMemoryBudget(t)
	t.Run("shrinks reservation when referenced files are not imported", func(t *testing.T) {
		previous := runtime.GOMAXPROCS(8)
		t.Cleanup(func() { runtime.GOMAXPROCS(previous) })

		firstNativeStarted := make(chan struct{})
		releaseFirstNative := make(chan struct{})
		unblockFirst := sync.OnceFunc(func() { close(releaseFirstNative) })
		secondAcquired := make(chan struct{}, 1)
		finished := make(chan struct{})
		t.Cleanup(func() {
			unblockFirst()
			joinProgramAdmissionTestWorker(t, finished)
		})

		// Pre-load: Load 0 estimates 900 roots (weight=1290) from an unimported
		// project reference while Load 1 has 800 roots (weight=1190; 1290+1190 > 1650).
		// Once Load 0's Acquire loads only 1 actual file (shrinking weight to 256),
		// Load 1 wakes immediately without waiting for Load 0's native lint to finish.
		entryDir := tspath.NormalizePath(t.TempDir())
		secondDir := tspath.NormalizePath(t.TempDir())
		secondFiles := make(map[string]string, 800)
		secondFiles["second.ts"] = "export const second = 2;"
		for i := 1; i < 800; i++ {
			secondFiles[fmt.Sprintf("s_%03d.ts", i)] = "export const v = 2;"
		}
		loads := []GenerationLoad{
			{
				TargetCount:   1,
				RootFileCount: 900,
				CheckerCount:  4,
				ThinRoot:      true,
				Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					cp, paths, err := createInMemoryCompilerProgramAt(entryDir, map[string]string{"entry.ts": "export const entry = 1;"}, nil)
					if err != nil {
						return Generation{}, nil, err
					}
					var once sync.Once
					return Generation{
						Native: NativeGeneration{
							Programs:         wrapTestPrograms(cp),
							TargetsByProgram: [][]string{{paths["entry.ts"]}},
							RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
								return []rule.ConfiguredRule{{
									Name: "native/hold",
									Run: func(rule.RuleContext) rule.RuleListeners {
										once.Do(func() { close(firstNativeStarted) })
										<-releaseFirstNative
										return nil
									},
								}}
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
				RootFileCount: 800,
				CheckerCount:  4,
				Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					secondAcquired <- struct{}{}
					cp, paths, err := createInMemoryCompilerProgramAt(secondDir, secondFiles, nil)
					if err != nil {
						return Generation{}, nil, err
					}
					return Generation{
						Native: NativeGeneration{
							Programs:         wrapTestPrograms(cp),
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
					nil,
				),
			)
			done <- err
		}()

		select {
		case <-firstNativeStarted:
		case <-time.After(5 * time.Second):
			t.Fatal("first unit did not enter native lint")
		}
		select {
		case <-secondAcquired:
		case <-time.After(5 * time.Second):
			t.Fatal("second unit stayed blocked on stale pre-load estimate instead of waking after downward reconciliation")
		}
		unblockFirst()
		if err := <-done; err != nil {
			t.Fatalf("RunPipeline: %v", err)
		}
	})

	t.Run("counts private implementation imports at full weight even with 5 roots", func(t *testing.T) {
		previous := runtime.GOMAXPROCS(4)
		t.Cleanup(func() { runtime.GOMAXPROCS(previous) })

		firstNativeStarted := make(chan struct{})
		releaseFirstNative := make(chan struct{})
		unblockFirst := sync.OnceFunc(func() { close(releaseFirstNative) })
		secondAcquired := make(chan struct{}, 1)
		finished := make(chan struct{})
		t.Cleanup(func() {
			unblockFirst()
			joinProgramAdmissionTestWorker(t, finished)
		})

		// Under GOMAXPROCS=4:
		// - Load 0 has 5 configured roots and CheckerCount=4 (pre-load weight=260,
		//   estimates[0]=4 == limit, so Load 0 enters Acquire alone). Its 5 roots
		//   pull in 1,600 private implementation files (1,605 total -> actualWeight =
		//   150 + 1605 + 240 = 1995 > 1650). When Load 0 enters native lint on 1
		//   target file, ready(1) frees 3 of its 4 CPU shards.
		// - Load 1 (RootFileCount=50, CheckerCount=1, weight=200 <= initial 260)
		//   fits in the 3 freed CPU shards, and under a 1/8 private-file discount
		//   (5 + 1600/8 = 205 -> weight=595) would falsely enter Acquire (595+200 <= 1650).
		//   Full 1:1 pricing keeps Load 0 at 1995 > 1650, blocking Load 1 until Load 0 closes.
		privateGraph := make(map[string]string, 1605)
		for i := range 5 {
			privateGraph[fmt.Sprintf("entry_%d.ts", i)] = "export const e = 1;"
		}
		for i := range 1600 {
			privateGraph[fmt.Sprintf("priv_%04d.ts", i)] = "export const p = 1;"
		}

		privDir := tspath.NormalizePath(t.TempDir())
		sibDir := tspath.NormalizePath(t.TempDir())
		loads := []GenerationLoad{
			{
				TargetCount:   1,
				RootFileCount: 5,
				CheckerCount:  4,
				ThinRoot:      false,
				Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					cp, paths, err := createInMemoryCompilerProgramAt(privDir, privateGraph, nil)
					if err != nil {
						return Generation{}, nil, err
					}
					var once sync.Once
					return Generation{
						Native: NativeGeneration{
							Programs:         wrapTestPrograms(cp),
							TargetsByProgram: [][]string{{paths["entry_0.ts"]}},
							RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
								return []rule.ConfiguredRule{{
									Name: "native/hold",
									Run: func(rule.RuleContext) rule.RuleListeners {
										once.Do(func() { close(firstNativeStarted) })
										<-releaseFirstNative
										return nil
									},
								}}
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
				RootFileCount: 50,
				CheckerCount:  1,
				Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					secondAcquired <- struct{}{}
					cp, paths, err := createInMemoryCompilerProgramAt(sibDir, map[string]string{"s0.ts": "export const s = 1;"}, nil)
					if err != nil {
						return Generation{}, nil, err
					}
					return Generation{
						Native: NativeGeneration{
							Programs:         wrapTestPrograms(cp),
							TargetsByProgram: [][]string{{paths["s0.ts"]}},
							RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
								return []rule.ConfiguredRule{{Name: "native/s", Run: func(rule.RuleContext) rule.RuleListeners { return nil }}}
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
					nil,
				),
			)
			done <- err
		}()

		select {
		case <-firstNativeStarted:
		case <-time.After(5 * time.Second):
			t.Fatal("first unit did not enter native lint")
		}
		select {
		case <-secondAcquired:
			t.Fatal("second unit bypassed full 1,605-file memory weight of 5-root private graph")
		case <-time.After(30 * time.Millisecond):
		}
		unblockFirst()
		select {
		case <-secondAcquired:
		case <-time.After(5 * time.Second):
			t.Fatal("second unit did not run after first unit completed")
		}
		if err := <-done; err != nil {
			t.Fatalf("RunPipeline: %v", err)
		}
	})
}

func TestPipelineTypedPluginReleasesComputeSlotAcrossSubprojects(t *testing.T) {
	pinStandardTestMemoryBudget(t)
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

func TestPipelineLiveSharedASTReferenceCounting(t *testing.T) {
	pinStandardTestMemoryBudget(t)
	t.Run("discounts co-resident ParseCache ASTs and transfers base weight when first sharer closes", func(t *testing.T) {
		previous := runtime.GOMAXPROCS(8)
		t.Cleanup(func() { runtime.GOMAXPROCS(previous) })

		root := tspath.NormalizePath(t.TempDir())
		probeRoot := tspath.NormalizePath(t.TempDir())
		parseCache := projectfs.NewWeakParseCache()
		sharedFiles := make(map[string]string, 960)
		for i := range 960 {
			sharedFiles[fmt.Sprintf("shared_%03d.ts", i)] = "export const s = 1;"
		}
		appAFiles := make(map[string]string, 961)
		for k, v := range sharedFiles {
			appAFiles[k] = v
		}
		appAFiles["appA.ts"] = "export const a = 1;"

		appBFiles := make(map[string]string, 961)
		for k, v := range sharedFiles {
			appBFiles[k] = v
		}
		appBFiles["appB.ts"] = "export const b = 1;"

		heavyCFiles := map[string]string{"c.ts": "export const c = 1;"}

		aNative := make(chan struct{})
		releaseA := make(chan struct{})
		unblockA := sync.OnceFunc(func() { close(releaseA) })
		bNative := make(chan struct{})
		releaseB := make(chan struct{})
		unblockB := sync.OnceFunc(func() { close(releaseB) })
		cAcquired := make(chan struct{}, 1)
		dDone := make(chan struct{}, 1)
		finished := make(chan struct{})
		t.Cleanup(func() {
			unblockA()
			unblockB()
			joinProgramAdmissionTestWorker(t, finished)
		})

		// Pre-load LPT order:
		// 0: appA   (RootFileCount=850, CheckerCount=2 -> weight=1080)
		// 1: appB   (RootFileCount=340, CheckerCount=2 -> weight=570; 1080+570=1650 fits!)
		// 2: heavyC (RootFileCount=390, CheckerCount=1 -> weight=540)
		// 3: probeD (RootFileCount=192, CheckerCount=0 -> weight=96)
		//
		// Post-load: appA & appB each hold 960 shared *ast.SourceFile pointers + 1 own
		// file (full solo weight = 150 + 961 + 80 = 1191; pool=840, private=351).
		// Together memUsed = 841 + 351 + 351 = 1543, so probeD (96: 1543+96=1639 <= 1650)
		// backfills while BOTH appA and appB are live, whereas heavyC (540) waits.
		// When appA closes FIRST, appB inherits the 840-unit base AST pool (memUsed =
		// 840 + 351 = 1191; 1191 + 540 = 1731 > 1650), keeping heavyC blocked until appB closes.
		loads := []GenerationLoad{
			{
				TargetCount:   1,
				RootFileCount: 850,
				CheckerCount:  2,
				Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					cp, paths, err := createInMemoryCompilerProgramAt(root, appAFiles, parseCache)
					if err != nil {
						return Generation{}, nil, err
					}
					var once sync.Once
					return Generation{
						Native: NativeGeneration{
							Programs:         wrapTestPrograms(cp),
							TargetsByProgram: [][]string{{paths["appA.ts"]}},
							RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
								return []rule.ConfiguredRule{{
									Name: "native/a",
									Run: func(rule.RuleContext) rule.RuleListeners {
										once.Do(func() { close(aNative) })
										<-releaseA
										return nil
									},
								}}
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
				RootFileCount: 340,
				CheckerCount:  2,
				Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					<-aNative
					cp, paths, err := createInMemoryCompilerProgramAt(root, appBFiles, parseCache)
					if err != nil {
						return Generation{}, nil, err
					}
					var once sync.Once
					return Generation{
						Native: NativeGeneration{
							Programs:         wrapTestPrograms(cp),
							TargetsByProgram: [][]string{{paths["appB.ts"]}},
							RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
								return []rule.ConfiguredRule{{
									Name: "native/b",
									Run: func(rule.RuleContext) rule.RuleListeners {
										once.Do(func() { close(bNative) })
										<-releaseB
										return nil
									},
								}}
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
				RootFileCount: 390,
				CheckerCount:  1,
				Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					cAcquired <- struct{}{}
					cp, paths, err := createInMemoryCompilerProgramAt(root, heavyCFiles, nil)
					if err != nil {
						return Generation{}, nil, err
					}
					return Generation{
						Native: NativeGeneration{
							Programs:         wrapTestPrograms(cp),
							TargetsByProgram: [][]string{{paths["c.ts"]}},
							RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
								return []rule.ConfiguredRule{{Name: "native/c", Run: func(rule.RuleContext) rule.RuleListeners { return nil }}}
							},
						},
						Target: TargetProjection{
							ReadText: func(_ string, source ast.SourceFileLike) (string, error) { return source.Text(), nil },
						},
					}, nil, nil
				},
			},
			{
				TargetCount:   192,
				RootFileCount: 192,
				CheckerCount:  0,
				Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					<-bNative
					pPath := tspath.ResolvePath(probeRoot, "probe.ts")
					fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{pPath: "export const d = 1;"})
					prog, err := program.NewFromRoots(program.RootOptions{
						RootFileNames:   []string{pPath},
						Host:            hostfs.CreateCompilerHost(probeRoot, fs),
						CompilerOptions: &core.CompilerOptions{},
						SingleThreaded:  true,
					})
					if err != nil {
						return Generation{}, nil, err
					}
					return Generation{
						Native: NativeGeneration{
							Programs:         []*program.Program{prog},
							TargetsByProgram: [][]string{{pPath}},
							RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
								return []rule.ConfiguredRule{{
									Name: "native/d",
									Run: func(rule.RuleContext) rule.RuleListeners {
										dDone <- struct{}{}
										return nil
									},
								}}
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
					nil,
				),
			)
			done <- err
		}()

		select {
		case <-dDone:
		case <-time.After(5 * time.Second):
			t.Fatal("probeD did not backfill alongside co-resident ParseCache-sharing Programs")
		}
		select {
		case <-cAcquired:
			t.Fatal("heavyC entered while appA and appB were both live")
		case <-time.After(20 * time.Millisecond):
		}

		// Close appA while appB remains live: appB must retain the 840-unit base AST
		// pool (memUsed=1191), keeping heavyC (540; 1191+540=1731 > 1650) blocked!
		unblockA()
		select {
		case <-cAcquired:
			t.Fatal("heavyC bypassed appB's inherited base AST weight after appA closed")
		case <-time.After(35 * time.Millisecond):
		}

		unblockB()
		select {
		case <-cAcquired:
		case <-time.After(5 * time.Second):
			t.Fatal("heavyC did not run after appB closed")
		}
		if err := <-done; err != nil {
			t.Fatalf("RunPipeline: %v", err)
		}
	})

	t.Run("preserves full weight for first-party declaration-file projects", func(t *testing.T) {
		previous := runtime.GOMAXPROCS(4)
		t.Cleanup(func() { runtime.GOMAXPROCS(previous) })

		root := tspath.NormalizePath(t.TempDir())
		sibRoot := tspath.NormalizePath(t.TempDir())
		dtsStarted := make(chan struct{})
		releaseDTS := make(chan struct{})
		unblockDTS := sync.OnceFunc(func() { close(releaseDTS) })
		sibAcquired := make(chan struct{}, 1)
		finished := make(chan struct{})
		t.Cleanup(func() {
			unblockDTS()
			joinProgramAdmissionTestWorker(t, finished)
		})

		dtsProject := make(map[string]string, 1501)
		dtsProject["entry.ts"] = "export const x: GlobalThing = 1;"
		for i := range 1500 {
			dtsProject[fmt.Sprintf("types_%04d.d.ts", i)] = "type GlobalThing = number;"
		}
		loads := []GenerationLoad{
			{
				TargetCount:   1,
				RootFileCount: 1501,
				CheckerCount:  4,
				Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					cp, paths, err := createInMemoryCompilerProgramAt(root, dtsProject, nil)
					if err != nil {
						return Generation{}, nil, err
					}
					var once sync.Once
					return Generation{
						Native: NativeGeneration{
							Programs:         wrapTestPrograms(cp),
							TargetsByProgram: [][]string{{paths["entry.ts"]}},
							RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
								return []rule.ConfiguredRule{{
									Name: "native/dts",
									Run: func(rule.RuleContext) rule.RuleListeners {
										once.Do(func() { close(dtsStarted) })
										<-releaseDTS
										return nil
									},
								}}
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
				RootFileCount: 50,
				CheckerCount:  1,
				Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					sibAcquired <- struct{}{}
					cp, paths, err := createInMemoryCompilerProgramAt(sibRoot, map[string]string{"s.ts": "export const s = 1;"}, nil)
					if err != nil {
						return Generation{}, nil, err
					}
					return Generation{
						Native: NativeGeneration{
							Programs:         wrapTestPrograms(cp),
							TargetsByProgram: [][]string{{paths["s.ts"]}},
							RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
								return []rule.ConfiguredRule{{Name: "native/s", Run: func(rule.RuleContext) rule.RuleListeners { return nil }}}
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
					nil,
				),
			)
			done <- err
		}()

		select {
		case <-dtsStarted:
		case <-time.After(5 * time.Second):
			t.Fatal("dts project did not enter native lint")
		}
		select {
		case <-sibAcquired:
			t.Fatal("sibling bypassed 1,500-file first-party .d.ts project memory weight")
		case <-time.After(30 * time.Millisecond):
		}
		unblockDTS()
		select {
		case <-sibAcquired:
		case <-time.After(5 * time.Second):
			t.Fatal("sibling did not run after dts project closed")
		}
		if err := <-done; err != nil {
			t.Fatalf("RunPipeline: %v", err)
		}
	})
}

type noopProgressiveConsumer struct{}

func (noopProgressiveConsumer) PublishBaseline(context.Context, []rule.RuleDiagnostic) {}
func (noopProgressiveConsumer) Submit(_ context.Context, run DeferredPluginRun) {
	if run != nil {
		run.Close()
	}
}

func TestSingleLoadProgressiveObservationDoesNotScanWholeProject(t *testing.T) {
	root := tspath.NormalizePath(t.TempDir())
	projectFiles := make(map[string]string, 2001)
	projectFiles["open.ts"] = "export const openDoc = 1;"
	projectFiles["ambient.d.ts"] = "declare const GLOBAL_FLAG: boolean;"
	for i := range 1999 {
		projectFiles[fmt.Sprintf("mod_%04d.ts", i)] = "export const v = 1;"
	}
	cp, paths, err := createInMemoryCompilerProgramAt(root, projectFiles, nil)
	if err != nil {
		t.Fatalf("createInMemoryCompilerProgramAt: %v", err)
	}
	prog := program.NewFromCompiler(cp)
	openPath := paths["open.ts"]

	provider := GenerationProviderFunc(func(context.Context, SourceSnapshot) (Generation, ReleaseFunc, error) {
		return Generation{
			Native: NativeGeneration{
				Programs:         []*program.Program{prog},
				TargetsByProgram: [][]string{{openPath}},
				SingleThreaded:   true,
				RulesForFile:     func(*ast.SourceFile) []rule.ConfiguredRule { return nil },
			},
			Target: TargetProjection{
				ReadText: func(_ string, source ast.SourceFileLike) (string, error) { return source.Text(), nil },
			},
		}, func() {}, nil
	})

	// Warm up once, then verify single-document progressive lint does not
	// allocate a whole-project FirstPartySourceFiles slice/map (~120+ KiB).
	var memBefore, memAfter runtime.MemStats
	req := NewProgressiveLintRequest(
		provider,
		ArtifactDemand{Native: rule.EditDemandAll, Plugin: rule.EditDemandAll},
		noopProgressiveConsumer{},
	)
	if _, err := RunPipeline(t.Context(), req); err != nil {
		t.Fatalf("warmup RunPipeline: %v", err)
	}
	runtime.ReadMemStats(&memBefore)
	const runs = 20
	for range runs {
		if _, err := RunPipeline(t.Context(), req); err != nil {
			t.Fatalf("RunPipeline: %v", err)
		}
	}
	runtime.ReadMemStats(&memAfter)
	bytesPerRequest := (memAfter.TotalAlloc - memBefore.TotalAlloc) / runs
	if bytesPerRequest > 16<<10 {
		t.Fatalf("allocated %d B per single-document progressive request on 2,001-file project, want <= 16384 B", bytesPerRequest)
	}
}

func TestPipelineRetainedResultASTsPreserveFullUntypedWeightDuringSyntaxPlugin(t *testing.T) {
	pinStandardTestMemoryBudget(t)
	t.Run("solo retained SourceFiles keep 800-unit untyped weight after native completion", func(t *testing.T) {
		previous := runtime.GOMAXPROCS(8)
		t.Cleanup(func() { runtime.GOMAXPROCS(previous) })

		firstDir := tspath.NormalizePath(t.TempDir())
		secondDir := tspath.NormalizePath(t.TempDir())
		firstFiles := make(map[string]string, 1600)
		firstTargets := make([]string, 0, 1600)
		for i := range 1600 {
			name := fmt.Sprintf("f_%04d.ts", i)
			firstFiles[name] = "export const v = 1;"
		}
		cpFirst, firstPaths, err := createInMemoryCompilerProgramAt(firstDir, firstFiles, nil)
		if err != nil {
			t.Fatalf("createInMemoryCompilerProgramAt: %v", err)
		}
		for i := range 1600 {
			firstTargets = append(firstTargets, firstPaths[fmt.Sprintf("f_%04d.ts", i)])
		}
		pluginTarget := firstTargets[0]
		cpSecond, secondPaths, err := createInMemoryCompilerProgramAt(secondDir, map[string]string{"s.ts": "export const s = 1;"}, nil)
		if err != nil {
			t.Fatalf("createInMemoryCompilerProgramAt second: %v", err)
		}

		synctest.Test(t, func(t *testing.T) {
			pluginStarted := make(chan struct{})
			releasePlugin := make(chan struct{})
			unblockPlugin := sync.OnceFunc(func() { close(releasePlugin) })
			defer unblockPlugin()

			var nativeCount atomic.Int32
			secondAcquired := make(chan struct{}, 1)
			loads := []GenerationLoad{
				{
					TargetCount:   1600,
					RootFileCount: 1600,
					CheckerCount:  4,
					Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
						return Generation{
							Native: NativeGeneration{
								Programs:         wrapTestPrograms(cpFirst),
								TargetsByProgram: [][]string{firstTargets},
								RulesForFile: func(sf *ast.SourceFile) []rule.ConfiguredRule {
									nativeRule := rule.ConfiguredRule{
										Name: "native/count",
										Run: func(rule.RuleContext) rule.RuleListeners {
											nativeCount.Add(1)
											return nil
										},
									}
									if sf.FileName().AsString() == pluginTarget {
										return []rule.ConfiguredRule{
											nativeRule,
											{Name: "plugin/syntax", IsEslintPluginRule: true, Severity: rule.SeverityError},
										}
									}
									return []rule.ConfiguredRule{nativeRule}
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
					// RootFileCount=610, CheckerCount=4 -> pre-load weight = 150 + 610 + 240 = 1000!
					TargetCount:   1,
					RootFileCount: 610,
					CheckerCount:  4,
					Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
						secondAcquired <- struct{}{}
						return Generation{
							Native: NativeGeneration{
								Programs:         wrapTestPrograms(cpSecond),
								TargetsByProgram: [][]string{{secondPaths["s.ts"]}},
								RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
									return []rule.ConfiguredRule{{Name: "native/s", Run: func(rule.RuleContext) rule.RuleListeners { return nil }}}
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
				_, runErr := RunPipeline(
					context.Background(),
					NewLintRequest(
						pipelinePlanProvider{plan: GenerationPlan{Loads: loads}},
						ObservationPolicy{
							ProgramExecution: ProgramComplete,
							Demand:           ArtifactDemand{SourceFiles: true},
						},
						EslintPluginDispatchFunc(func(_ context.Context, req EslintPluginLintRequest) (*EslintPluginLintResult, error) {
							close(pluginStarted)
							<-releasePlugin
							return &EslintPluginLintResult{Results: []EslintPluginFileResult{{FilePath: req.Files[0].Path}}}, nil
						}),
					),
				)
				done <- runErr
			}()

			<-pluginStarted
			// Wait until native lint across all 1,600 files AND downgradeAfterNative
			// have settled to durably blocked state inside the synctest bubble.
			synctest.Wait()
			if got := nativeCount.Load(); got != 1600 {
				t.Fatalf("nativeCount = %d, want all 1600 files completed before checking post-native admission", got)
			}
			select {
			case <-secondAcquired:
				t.Fatal("second 1,000-unit project bypassed 800-unit retained SourceFiles weight during syntax-only plugin")
			default:
			}

			unblockPlugin()
			synctest.Wait()
			select {
			case <-secondAcquired:
			default:
				t.Fatal("second project did not enter after syntax-only plugin completed")
			}
			if runErr := <-done; runErr != nil {
				t.Fatalf("RunPipeline: %v", runErr)
			}
		})
	})

	t.Run("co-resident shared ASTs keep shared pool ownership on downgrade without double-charging", func(t *testing.T) {
		previous := runtime.GOMAXPROCS(8)
		t.Cleanup(func() { runtime.GOMAXPROCS(previous) })

		sharedRoot := tspath.NormalizePath(t.TempDir())
		thirdRoot := tspath.NormalizePath(t.TempDir())
		parseCache := projectfs.NewWeakParseCache()
		sharedFiles := make(map[string]string, 1000)
		for i := range 1000 {
			sharedFiles[fmt.Sprintf("shared_%04d.ts", i)] = "export const s = 1;"
		}
		p0Files := make(map[string]string, 1001)
		for k, v := range sharedFiles {
			p0Files[k] = v
		}
		p0Files["own0.ts"] = "export const a = 1;"
		cp0, paths0, err := createInMemoryCompilerProgramAt(sharedRoot, p0Files, parseCache)
		if err != nil {
			t.Fatalf("cp0: %v", err)
		}
		targets0 := make([]string, 0, 1001)
		targets0 = append(targets0, paths0["own0.ts"])
		for i := range 1000 {
			targets0 = append(targets0, paths0[fmt.Sprintf("shared_%04d.ts", i)])
		}

		p1Files := make(map[string]string, 1001)
		for k, v := range sharedFiles {
			p1Files[k] = v
		}
		p1Files["own1.ts"] = "export const b = 1;"
		cp1, paths1, err := createInMemoryCompilerProgramAt(sharedRoot, p1Files, parseCache)
		if err != nil {
			t.Fatalf("cp1: %v", err)
		}

		cp2, paths2, err := createInMemoryCompilerProgramAt(thirdRoot, map[string]string{"t.ts": "export const t = 1;"}, nil)
		if err != nil {
			t.Fatalf("cp2: %v", err)
		}

		synctest.Test(t, func(t *testing.T) {
			releaseNative0 := make(chan struct{})
			unblockNative0 := sync.OnceFunc(func() { close(releaseNative0) })
			defer unblockNative0()
			releasePlugin0 := make(chan struct{})
			unblockPlugin0 := sync.OnceFunc(func() { close(releasePlugin0) })
			defer unblockPlugin0()
			releaseNative1 := make(chan struct{})
			unblockNative1 := sync.OnceFunc(func() { close(releaseNative1) })
			defer unblockNative1()

			thirdAcquired := make(chan struct{}, 1)
			// Both Project 0 and Project 1 use CheckerCount=2 and share 1,000 ASTs + 1 own:
			// - Pre-load LPT: P0 (RootFileCount=1001, CheckerCount=2 -> 1231),
			//   P1 (RootFileCount=180, CheckerCount=2 -> 410; 1231+410=1641 <= 1650),
			//   P2 (RootFileCount=20, CheckerCount=1 -> 170).
			// - While BOTH P0 and P1 run native lint: pool = (7*1002)/8 = 876,
			//   private = 356 + 356 = 712 -> memUsed = 1588 (1588 + 170 = 1758 > 1650 -> P2 blocked!).
			// - When P0 finishes native lint and waits in syntax-only plugin with 1,001
			//   retained SourceFiles: shared ownership keeps the 1,000 shared ASTs in P1's
			//   pool (pool = 875 + 1 = 876, private = 0 + 356 = 356 -> memUsed drops from
			//   1588 down to 1232; 1232 + 170 = 1402 <= 1650 -> P2 MUST start immediately!).
			pluginTarget0 := paths0["own0.ts"]
			loads := []GenerationLoad{
				{
					TargetCount:   1001,
					RootFileCount: 1001,
					CheckerCount:  2,
					Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
						return Generation{
							Native: NativeGeneration{
								Programs:         wrapTestPrograms(cp0),
								TargetsByProgram: [][]string{targets0},
								RulesForFile: func(sf *ast.SourceFile) []rule.ConfiguredRule {
									if sf.FileName().AsString() == pluginTarget0 {
										return []rule.ConfiguredRule{
											{
												Name: "native/hold0",
												Run: func(rule.RuleContext) rule.RuleListeners {
													<-releaseNative0
													return nil
												},
											},
											{Name: "plugin/syntax0", IsEslintPluginRule: true, Severity: rule.SeverityError},
										}
									}
									return []rule.ConfiguredRule{{Name: "native/noop", Run: func(rule.RuleContext) rule.RuleListeners { return nil }}}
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
					RootFileCount: 180,
					CheckerCount:  2,
					Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
						return Generation{
							Native: NativeGeneration{
								Programs:         wrapTestPrograms(cp1),
								TargetsByProgram: [][]string{{paths1["own1.ts"]}},
								RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
									return []rule.ConfiguredRule{{
										Name: "native/hold1",
										Run: func(rule.RuleContext) rule.RuleListeners {
											<-releaseNative1
											return nil
										},
									}}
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
					RootFileCount: 20,
					CheckerCount:  1,
					Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
						thirdAcquired <- struct{}{}
						return Generation{
							Native: NativeGeneration{
								Programs:         wrapTestPrograms(cp2),
								TargetsByProgram: [][]string{{paths2["t.ts"]}},
								RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
									return []rule.ConfiguredRule{{Name: "native/t", Run: func(rule.RuleContext) rule.RuleListeners { return nil }}}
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
				_, runErr := RunPipeline(
					context.Background(),
					NewLintRequest(
						pipelinePlanProvider{plan: GenerationPlan{Loads: loads}},
						ObservationPolicy{
							ProgramExecution: ProgramComplete,
							Demand:           ArtifactDemand{SourceFiles: true},
						},
						EslintPluginDispatchFunc(func(_ context.Context, req EslintPluginLintRequest) (*EslintPluginLintResult, error) {
							<-releasePlugin0
							return &EslintPluginLintResult{Results: []EslintPluginFileResult{{FilePath: req.Files[0].Path}}}, nil
						}),
					),
				)
				done <- runErr
			}()

			// Phase 1: Both P0 and P1 blocked in native lint (memUsed=1588; 1588+170 > 1650).
			synctest.Wait()
			select {
			case <-thirdAcquired:
				t.Fatal("170-unit third project bypassed 1,588-unit native budget while both P0 and P1 ran native lint")
			default:
			}

			// Phase 2: P0 finishes native lint and enters syntax-only plugin wait while P1
			// still holds the 1,000 shared ASTs in native lint (memUsed drops 1588 -> 1291:
			// pool 876 + P1 private 356 + P0 private plugin floor 59 = 1291).
			// P2 (170: 1291+170=1461 <= 1650) MUST now start!
			unblockNative0()
			synctest.Wait()
			select {
			case <-thirdAcquired:
			default:
				t.Fatal("finishing native lint on P0 blocked fitting 170-unit third project instead of freeing headroom")
			}

			unblockNative1()
			unblockPlugin0()
			if runErr := <-done; runErr != nil {
				t.Fatalf("RunPipeline: %v", runErr)
			}
		})
	})

	t.Run("scheduling while syntax-only plugin waits is invariant to Demand.SourceFiles when response adds no unshared ASTs", func(t *testing.T) {
		previous := runtime.GOMAXPROCS(8)
		t.Cleanup(func() { runtime.GOMAXPROCS(previous) })

		sharedRoot := tspath.NormalizePath(t.TempDir())
		thirdRoot := tspath.NormalizePath(t.TempDir())
		parseCache := projectfs.NewWeakParseCache()
		sharedFiles := make(map[string]string, 1000)
		for i := range 1000 {
			sharedFiles[fmt.Sprintf("shared_%04d.ts", i)] = "export const s = 1;"
		}
		p0Files := make(map[string]string, 1001)
		for k, v := range sharedFiles {
			p0Files[k] = v
		}
		p0Files["own0.ts"] = "export const a = 1;"
		cp0, paths0, err := createInMemoryCompilerProgramAt(sharedRoot, p0Files, parseCache)
		if err != nil {
			t.Fatalf("cp0: %v", err)
		}
		targets0 := make([]string, 0, 1001)
		targets0 = append(targets0, paths0["own0.ts"])
		for i := range 1000 {
			targets0 = append(targets0, paths0[fmt.Sprintf("shared_%04d.ts", i)])
		}

		// Subcase A: Plugin covers all 1,001 files of P0 while P1 (CheckerCount=1 -> 1151)
		// holds the 1,000 shared ASTs.
		// - While both P0 and P1 are held in native lint: combined weight = 1,428
		//   (pool 876 + P0 private 276 + P1 private 276 = 1,428). P2 has weight 300
		//   (1,428 + 300 = 1,728 > 1,650), so P2 MUST NOT start before unblockNative0.
		// - Once P0 finishes native lint and waits in its 1,001-file syntax-only plugin:
		//   combined weight drops to <= 1,152 in BOTH Demand.SourceFiles=false and true
		//   (1,152 + 300 = 1,452 <= 1,650), so P2 MUST start only after that transition.
		p1FilesA := make(map[string]string, 1001)
		for k, v := range sharedFiles {
			p1FilesA[k] = v
		}
		p1FilesA["own1.ts"] = "export const b = 1;"
		cp1A, paths1A, err := createInMemoryCompilerProgramAt(sharedRoot, p1FilesA, parseCache)
		if err != nil {
			t.Fatalf("cp1A: %v", err)
		}
		cp2, paths2, err := createInMemoryCompilerProgramAt(thirdRoot, map[string]string{"t.ts": "export const t = 1;"}, nil)
		if err != nil {
			t.Fatalf("cp2: %v", err)
		}

		for _, includeSourceFiles := range []bool{false, true} {
			synctest.Test(t, func(t *testing.T) {
				p0EnteredNative := make(chan struct{})
				markP0Native := sync.OnceFunc(func() { close(p0EnteredNative) })
				p1EnteredNative := make(chan struct{})
				markP1Native := sync.OnceFunc(func() { close(p1EnteredNative) })

				releaseNative0 := make(chan struct{})
				unblockNative0 := sync.OnceFunc(func() { close(releaseNative0) })
				defer unblockNative0()
				releasePlugin0 := make(chan struct{})
				unblockPlugin0 := sync.OnceFunc(func() { close(releasePlugin0) })
				defer unblockPlugin0()
				releaseNative1 := make(chan struct{})
				unblockNative1 := sync.OnceFunc(func() { close(releaseNative1) })
				defer unblockNative1()

				var native0Done atomic.Int32
				thirdAcquired := make(chan struct{}, 1)
				holdTarget0 := paths0["own0.ts"]
				loads := []GenerationLoad{
					{
						TargetCount:   1001,
						RootFileCount: 1001,
						CheckerCount:  1,
						Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
							return Generation{
								Native: NativeGeneration{
									Programs:         wrapTestPrograms(cp0),
									TargetsByProgram: [][]string{targets0},
									RulesForFile: func(sf *ast.SourceFile) []rule.ConfiguredRule {
										nativeRule := rule.ConfiguredRule{
											Name: "native/count0",
											Run: func(rule.RuleContext) rule.RuleListeners {
												if sf.FileName().AsString() == holdTarget0 {
													markP0Native()
													<-releaseNative0
												}
												native0Done.Add(1)
												return nil
											},
										}
										return []rule.ConfiguredRule{
											nativeRule,
											{Name: "plugin/all", IsEslintPluginRule: true, Severity: rule.SeverityError},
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
						RootFileCount: 300,
						CheckerCount:  1,
						Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
							return Generation{
								Native: NativeGeneration{
									Programs:         wrapTestPrograms(cp1A),
									TargetsByProgram: [][]string{{paths1A["own1.ts"]}},
									RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
										return []rule.ConfiguredRule{{
											Name: "native/hold1",
											Run: func(rule.RuleContext) rule.RuleListeners {
												markP1Native()
												<-releaseNative1
												return nil
											},
										}}
									},
								},
								Target: TargetProjection{
									ReadText: func(_ string, source ast.SourceFileLike) (string, error) { return source.Text(), nil },
								},
							}, nil, nil
						},
					},
					{
						// Pre-load weight = 150 + 150 = 300 (< P1's 450 in LPT order;
						// 1,428 + 300 = 1,728 > 1,650 before downgrade; 1,152 + 300 = 1,452 <= 1,650 after).
						TargetCount:   1,
						RootFileCount: 150,
						CheckerCount:  1,
						Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
							thirdAcquired <- struct{}{}
							return Generation{
								Native: NativeGeneration{
									Programs:         wrapTestPrograms(cp2),
									TargetsByProgram: [][]string{{paths2["t.ts"]}},
									RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
										return []rule.ConfiguredRule{{Name: "native/t", Run: func(rule.RuleContext) rule.RuleListeners { return nil }}}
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
					_, runErr := RunPipeline(
						context.Background(),
						NewLintRequest(
							pipelinePlanProvider{plan: GenerationPlan{Loads: loads}},
							ObservationPolicy{
								ProgramExecution: ProgramComplete,
								Demand:           ArtifactDemand{SourceFiles: includeSourceFiles},
							},
							EslintPluginDispatchFunc(func(_ context.Context, req EslintPluginLintRequest) (*EslintPluginLintResult, error) {
								<-releasePlugin0
								res := make([]EslintPluginFileResult, len(req.Files))
								for i := range req.Files {
									res[i] = EslintPluginFileResult{FilePath: req.Files[i].Path}
								}
								return &EslintPluginLintResult{Results: res}, nil
							}),
						),
					)
					done <- runErr
				}()

				<-p0EnteredNative
				<-p1EnteredNative
				synctest.Wait()
				select {
				case <-thirdAcquired:
					t.Fatalf("includeSourceFiles=%v: 300-unit third project started before P0 native lint finished (expected 1,428 + 300 > 1,650)", includeSourceFiles)
				default:
				}

				unblockNative0()
				synctest.Wait()
				if got := native0Done.Load(); got != 1001 {
					t.Fatalf("includeSourceFiles=%v: native0Done = %d, want 1001", includeSourceFiles, got)
				}
				select {
				case <-thirdAcquired:
				default:
					t.Fatalf("includeSourceFiles=%v: 300-unit third project failed to start after P0 downgraded (expected <= 1,152 + 300 <= 1,650)", includeSourceFiles)
				}

				unblockNative1()
				unblockPlugin0()
				if runErr := <-done; runErr != nil {
					t.Fatalf("includeSourceFiles=%v: RunPipeline: %v", includeSourceFiles, runErr)
				}
			})
		}

		// Subcase B: Plugin covers ONLY 1 file (own0.ts) while P1 has reconciled weight 1,430
		// (1,000 shared + 40 private roots, CheckerCount=4 -> 150 + 1040 + 240 = 1430).
		// Hold P0 in native lint until P1 enters native lint (guaranteeing P1's actual
		// 1,430 weight is registered before P0 downgrades). After P0 downgrades, its
		// 59-unit private plugin charge keeps combined weight at >= 1,489 (+ 170 >= 1,659 > 1,650),
		// so P2 MUST stay blocked in BOTH modes until P0's plugin completes.
		p1FilesB := make(map[string]string, 1040)
		for k, v := range sharedFiles {
			p1FilesB[k] = v
		}
		for i := range 40 {
			p1FilesB[fmt.Sprintf("p1_extra_%02d.ts", i)] = "export const e = 1;"
		}
		cp1B, paths1B, err := createInMemoryCompilerProgramAt(sharedRoot, p1FilesB, parseCache)
		if err != nil {
			t.Fatalf("cp1B: %v", err)
		}
		for _, includeSourceFiles := range []bool{false, true} {
			synctest.Test(t, func(t *testing.T) {
				p0EnteredNative := make(chan struct{})
				markP0Native := sync.OnceFunc(func() { close(p0EnteredNative) })
				p1EnteredNative := make(chan struct{})
				markP1Native := sync.OnceFunc(func() { close(p1EnteredNative) })

				releaseNative0 := make(chan struct{})
				unblockNative0 := sync.OnceFunc(func() { close(releaseNative0) })
				defer unblockNative0()
				releasePlugin0 := make(chan struct{})
				unblockPlugin0 := sync.OnceFunc(func() { close(releasePlugin0) })
				defer unblockPlugin0()
				releaseNative1 := make(chan struct{})
				unblockNative1 := sync.OnceFunc(func() { close(releaseNative1) })
				defer unblockNative1()

				var native0Done atomic.Int32
				thirdAcquired := make(chan struct{}, 1)
				pluginTarget0 := paths0["own0.ts"]
				loads := []GenerationLoad{
					{
						TargetCount:   1001,
						RootFileCount: 1001,
						CheckerCount:  1,
						Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
							return Generation{
								Native: NativeGeneration{
									Programs:         wrapTestPrograms(cp0),
									TargetsByProgram: [][]string{targets0},
									RulesForFile: func(sf *ast.SourceFile) []rule.ConfiguredRule {
										nativeRule := rule.ConfiguredRule{
											Name: "native/count0",
											Run: func(rule.RuleContext) rule.RuleListeners {
												if sf.FileName().AsString() == pluginTarget0 {
													markP0Native()
													<-releaseNative0
												}
												native0Done.Add(1)
												return nil
											},
										}
										if sf.FileName().AsString() == pluginTarget0 {
											return []rule.ConfiguredRule{
												nativeRule,
												{Name: "plugin/one", IsEslintPluginRule: true, Severity: rule.SeverityError},
											}
										}
										return []rule.ConfiguredRule{nativeRule}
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
						RootFileCount: 100,
						CheckerCount:  4,
						Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
							return Generation{
								Native: NativeGeneration{
									Programs:         wrapTestPrograms(cp1B),
									TargetsByProgram: [][]string{{paths1B["p1_extra_00.ts"]}},
									RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
										return []rule.ConfiguredRule{{
											Name: "native/hold1",
											Run: func(rule.RuleContext) rule.RuleListeners {
												markP1Native()
												<-releaseNative1
												return nil
											},
										}}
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
						RootFileCount: 20,
						CheckerCount:  1,
						Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
							thirdAcquired <- struct{}{}
							return Generation{
								Native: NativeGeneration{
									Programs:         wrapTestPrograms(cp2),
									TargetsByProgram: [][]string{{paths2["t.ts"]}},
									RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
										return []rule.ConfiguredRule{{Name: "native/t", Run: func(rule.RuleContext) rule.RuleListeners { return nil }}}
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
					_, runErr := RunPipeline(
						context.Background(),
						NewLintRequest(
							pipelinePlanProvider{plan: GenerationPlan{Loads: loads}},
							ObservationPolicy{
								ProgramExecution: ProgramComplete,
								Demand:           ArtifactDemand{SourceFiles: includeSourceFiles},
							},
							EslintPluginDispatchFunc(func(_ context.Context, req EslintPluginLintRequest) (*EslintPluginLintResult, error) {
								<-releasePlugin0
								return &EslintPluginLintResult{Results: []EslintPluginFileResult{{FilePath: req.Files[0].Path}}}, nil
							}),
						),
					)
					done <- runErr
				}()

				<-p0EnteredNative
				<-p1EnteredNative
				synctest.Wait()
				select {
				case <-thirdAcquired:
					t.Fatalf("includeSourceFiles=%v: 170-unit third project started while both P0 and P1 ran native lint", includeSourceFiles)
				default:
				}

				unblockNative0()
				synctest.Wait()
				if got := native0Done.Load(); got != 1001 {
					t.Fatalf("includeSourceFiles=%v: native0Done = %d, want 1001", includeSourceFiles, got)
				}
				select {
				case <-thirdAcquired:
					t.Fatalf("includeSourceFiles=%v: 170-unit third project bypassed >= 1,489-unit combined weight (P0 private plugin floor was lost)", includeSourceFiles)
				default:
				}

				unblockPlugin0()
				synctest.Wait()
				select {
				case <-thirdAcquired:
				default:
					t.Fatalf("includeSourceFiles=%v: 170-unit third project did not start after P0 plugin finished", includeSourceFiles)
				}

				unblockNative1()
				if runErr := <-done; runErr != nil {
					t.Fatalf("includeSourceFiles=%v: RunPipeline: %v", includeSourceFiles, runErr)
				}
			})
		}

		// Subcase C: Source-only unit (CheckerCount=0, 560 files: 559 shared with
		// active 1,350-unit configured project + 1 private plugin file -> 280-unit
		// reservation). Regardless of whether the configured project finishes loading
		// shared trees BEFORE or AFTER the source-only unit finishes native lint, the
		// 60-unit active plugin floor stays live (1,410 without response ASTs, 1,411
		// with response ASTs), so a 275-unit third project MUST wait in all four
		// combinations until the plugin replies, then start immediately (1,350+275=1,625).
		cfgFilesC := make(map[string]string, 960)
		for i := range 960 {
			if i < 559 {
				cfgFilesC[fmt.Sprintf("shared_%04d.ts", i)] = sharedFiles[fmt.Sprintf("shared_%04d.ts", i)]
			} else {
				cfgFilesC[fmt.Sprintf("cfg_only_%04d.ts", i)] = "export const c = 1;"
			}
		}
		cpCfgC, pathsCfgC, err := createInMemoryCompilerProgramAt(sharedRoot, cfgFilesC, parseCache)
		if err != nil {
			t.Fatalf("cpCfgC: %v", err)
		}
		soFilesC := make(map[string]string, 560)
		for i := range 559 {
			soFilesC[fmt.Sprintf("shared_%04d.ts", i)] = sharedFiles[fmt.Sprintf("shared_%04d.ts", i)]
		}
		soFilesC["so_private.ts"] = "export const p = 1;"
		cpSOC, pathsSOC, err := createInMemoryCompilerProgramAt(sharedRoot, soFilesC, parseCache)
		if err != nil {
			t.Fatalf("cpSOC: %v", err)
		}
		targetsSOC := make([]string, 0, 560)
		targetsSOC = append(targetsSOC, pathsSOC["so_private.ts"])
		for i := range 559 {
			targetsSOC = append(targetsSOC, pathsSOC[fmt.Sprintf("shared_%04d.ts", i)])
		}
		for _, peerLoadsAfterDowngrade := range []bool{false, true} {
			for _, includeSourceFiles := range []bool{false, true} {
				synctest.Test(t, func(t *testing.T) {
					cfgAcquireStarted := make(chan struct{})
					markCfgAcquire := sync.OnceFunc(func() { close(cfgAcquireStarted) })
					cfgEnteredNative := make(chan struct{})
					markCfgNative := sync.OnceFunc(func() { close(cfgEnteredNative) })
					soEnteredNative := make(chan struct{})
					markSONative := sync.OnceFunc(func() { close(soEnteredNative) })
					soPluginDispatched := make(chan struct{})
					markSOPlugin := sync.OnceFunc(func() { close(soPluginDispatched) })

					releaseCfgAcquire := make(chan struct{})
					unblockCfgAcquire := sync.OnceFunc(func() { close(releaseCfgAcquire) })
					defer unblockCfgAcquire()
					releaseCfgNative := make(chan struct{})
					unblockCfgNative := sync.OnceFunc(func() { close(releaseCfgNative) })
					defer unblockCfgNative()
					releaseSONative := make(chan struct{})
					unblockSONative := sync.OnceFunc(func() { close(releaseSONative) })
					defer unblockSONative()
					releaseSOPlugin := make(chan struct{})
					unblockSOPlugin := sync.OnceFunc(func() { close(releaseSOPlugin) })
					defer unblockSOPlugin()

					var soNativeDone atomic.Int32
					thirdAcquired := make(chan struct{}, 1)
					soPluginTarget := pathsSOC["so_private.ts"]
					loads := []GenerationLoad{
						{
							// Weight = 150 + 960 + 240 = 1,350.
							TargetCount:   1,
							RootFileCount: 960,
							CheckerCount:  4,
							Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
								if peerLoadsAfterDowngrade {
									markCfgAcquire()
									<-releaseCfgAcquire
								}
								return Generation{
									Native: NativeGeneration{
										Programs:         wrapTestPrograms(cpCfgC),
										TargetsByProgram: [][]string{{pathsCfgC["shared_0000.ts"]}},
										RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
											return []rule.ConfiguredRule{{
												Name: "native/hold_cfg",
												Run: func(rule.RuleContext) rule.RuleListeners {
													markCfgNative()
													<-releaseCfgNative
													return nil
												},
											}}
										},
									},
									Target: TargetProjection{
										ReadText: func(_ string, source ast.SourceFileLike) (string, error) { return source.Text(), nil },
									},
								}, nil, nil
							},
						},
						{
							// Source-only unit: CheckerCount=0, 560 files -> 280-unit reservation
							// (1,350 + 280 = 1,630 <= 1,650).
							TargetCount:   560,
							RootFileCount: 560,
							CheckerCount:  0,
							Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
								return Generation{
									Native: NativeGeneration{
										Programs:         wrapTestPrograms(cpSOC),
										TargetsByProgram: [][]string{targetsSOC},
										RulesForFile: func(sf *ast.SourceFile) []rule.ConfiguredRule {
											nativeRule := rule.ConfiguredRule{
												Name: "native/so",
												Run: func(rule.RuleContext) rule.RuleListeners {
													if sf.FileName().AsString() == soPluginTarget {
														markSONative()
														<-releaseSONative
													}
													soNativeDone.Add(1)
													return nil
												},
											}
											if sf.FileName().AsString() == soPluginTarget {
												return []rule.ConfiguredRule{
													nativeRule,
													{Name: "plugin/so_one", IsEslintPluginRule: true, Severity: rule.SeverityError},
												}
											}
											return []rule.ConfiguredRule{nativeRule}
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
							// Weight = 150 + 125 = 275.
							TargetCount:   1,
							RootFileCount: 125,
							CheckerCount:  1,
							Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
								thirdAcquired <- struct{}{}
								return Generation{
									Native: NativeGeneration{
										Programs:         wrapTestPrograms(cp2),
										TargetsByProgram: [][]string{{paths2["t.ts"]}},
										RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
											return []rule.ConfiguredRule{{Name: "native/t", Run: func(rule.RuleContext) rule.RuleListeners { return nil }}}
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
						_, runErr := RunPipeline(
							context.Background(),
							NewLintRequest(
								pipelinePlanProvider{plan: GenerationPlan{Loads: loads}},
								ObservationPolicy{
									ProgramExecution: ProgramComplete,
									Demand:           ArtifactDemand{SourceFiles: includeSourceFiles},
								},
								EslintPluginDispatchFunc(func(_ context.Context, req EslintPluginLintRequest) (*EslintPluginLintResult, error) {
									markSOPlugin()
									<-releaseSOPlugin
									return &EslintPluginLintResult{Results: []EslintPluginFileResult{{FilePath: req.Files[0].Path}}}, nil
								}),
							),
						)
						done <- runErr
					}()

					if peerLoadsAfterDowngrade {
						<-cfgAcquireStarted
						<-soEnteredNative
						unblockSONative()
						<-soPluginDispatched
						synctest.Wait()
						if got := soNativeDone.Load(); got != 560 {
							t.Fatalf("peerLoadsAfterDowngrade=%v includeSourceFiles=%v: soNativeDone = %d, want 560", peerLoadsAfterDowngrade, includeSourceFiles, got)
						}
						unblockCfgAcquire()
						<-cfgEnteredNative
						synctest.Wait()
					} else {
						<-cfgEnteredNative
						<-soEnteredNative
						synctest.Wait()
						select {
						case <-thirdAcquired:
							t.Fatalf("peerLoadsAfterDowngrade=%v includeSourceFiles=%v: 275-unit third project started while 1,350+280=1,630 units were active", peerLoadsAfterDowngrade, includeSourceFiles)
						default:
						}
						unblockSONative()
						<-soPluginDispatched
						synctest.Wait()
						if got := soNativeDone.Load(); got != 560 {
							t.Fatalf("peerLoadsAfterDowngrade=%v includeSourceFiles=%v: soNativeDone = %d, want 560", peerLoadsAfterDowngrade, includeSourceFiles, got)
						}
					}

					select {
					case <-thirdAcquired:
						t.Fatalf("peerLoadsAfterDowngrade=%v includeSourceFiles=%v: 275-unit third project bypassed 60-unit active plugin floor", peerLoadsAfterDowngrade, includeSourceFiles)
					default:
					}

					unblockSOPlugin()
					synctest.Wait()
					select {
					case <-thirdAcquired:
					default:
						t.Fatalf("peerLoadsAfterDowngrade=%v includeSourceFiles=%v: 275-unit third project did not start after source-only plugin finished", peerLoadsAfterDowngrade, includeSourceFiles)
					}

					unblockCfgNative()
					if runErr := <-done; runErr != nil {
						t.Fatalf("peerLoadsAfterDowngrade=%v includeSourceFiles=%v: RunPipeline: %v", peerLoadsAfterDowngrade, includeSourceFiles, runErr)
					}
				})
			}
		}
	})
}

func TestScheduledSyntaxPluginReclaimsProjectedASTsBeforeLastReply(t *testing.T) {
	previous := runtime.GOMAXPROCS(2)
	t.Cleanup(func() { runtime.GOMAXPROCS(previous) })

	const fileCount = 256
	var weakProg weak.Pointer[compiler.Program]
	weakSources := make([]weak.Pointer[ast.SourceFile], fileCount)

	allBatchesReachedHost := make(chan struct{})
	markAllReached := sync.OnceFunc(func() { close(allBatchesReachedHost) })
	secondAcquired := make(chan struct{}, 1)
	releaseLastReply := make(chan struct{})
	unblockLastReply := sync.OnceFunc(func() { close(releaseLastReply) })
	defer unblockLastReply()

	firstDir := tspath.NormalizePath(t.TempDir())
	secondDir := tspath.NormalizePath(t.TempDir())

	loads := []GenerationLoad{
		{
			TargetCount:   fileCount,
			RootFileCount: fileCount,
			CheckerCount:  2,
			Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
				files := make(map[string]string, fileCount)
				for i := range fileCount {
					files[fmt.Sprintf("f_%03d.ts", i)] = fmt.Sprintf("export const v_%d = %d;\n", i, i)
				}
				cp, paths, err := createInMemoryCompilerProgramAt(firstDir, files, nil)
				if err != nil {
					return Generation{}, nil, err
				}
				weakProg = weak.Make(cp)
				targets := make([]string, 0, fileCount)
				for i := range fileCount {
					p := paths[fmt.Sprintf("f_%03d.ts", i)]
					targets = append(targets, p)
					weakSources[i] = weak.Make(cp.GetSourceFile(tspath.RootedFilePathFromAbsolute(p)))
				}
				return Generation{
					Native: NativeGeneration{
						Programs:         wrapTestPrograms(cp),
						TargetsByProgram: [][]string{targets},
						RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
							return []rule.ConfiguredRule{
								{Name: "native/noop", Run: func(rule.RuleContext) rule.RuleListeners { return nil }},
								{Name: "plugin/syntax", IsEslintPluginRule: true, Severity: rule.SeverityError},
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
			// Under GOMAXPROCS=2, Load 0 holds 2 shards during native lint and
			// downgrades to 1 shard post-native, so Load 1 (1 shard) starts strictly
			// after Load 0 has completed nativeWork.close() and downgradeAfterNative.
			TargetCount:   1,
			RootFileCount: 1,
			CheckerCount:  1,
			Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
				secondAcquired <- struct{}{}
				cp2, paths2, err := createInMemoryCompilerProgramAt(secondDir, map[string]string{"s.ts": "export const s = 1;"}, nil)
				if err != nil {
					return Generation{}, nil, err
				}
				return Generation{
					Native: NativeGeneration{
						Programs:         wrapTestPrograms(cp2),
						TargetsByProgram: [][]string{{paths2["s.ts"]}},
						RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
							return []rule.ConfiguredRule{{Name: "native/s", Run: func(rule.RuleContext) rule.RuleListeners { return nil }}}
						},
					},
					Target: TargetProjection{
						ReadText: func(_ string, source ast.SourceFileLike) (string, error) { return source.Text(), nil },
					},
				}, nil, nil
			},
		},
	}

	var reachedFiles atomic.Int32
	done := make(chan error, 1)
	t.Cleanup(func() {
		unblockLastReply()
		<-done
	})
	go func() {
		defer close(done)
		_, err := RunPipeline(
			context.Background(),
			NewLintRequest(
				pipelinePlanProvider{plan: GenerationPlan{Loads: loads}},
				ObservationPolicy{
					ProgramExecution: ProgramComplete,
					Demand:           ArtifactDemand{SourceFiles: false},
				},
				EslintPluginDispatchFunc(func(_ context.Context, req EslintPluginLintRequest) (*EslintPluginLintResult, error) {
					total := reachedFiles.Add(int32(len(req.Files)))
					if total >= fileCount {
						markAllReached()
						<-releaseLastReply
					}
					res := make([]EslintPluginFileResult, len(req.Files))
					for i := range req.Files {
						res[i] = EslintPluginFileResult{FilePath: req.Files[i].Path}
					}
					return &EslintPluginLintResult{Results: res}, nil
				}),
			),
		)
		done <- err
	}()

	syncTimer := time.NewTimer(5 * time.Second)
	defer syncTimer.Stop()
	select {
	case <-allBatchesReachedHost:
	case err := <-done:
		t.Fatalf("pipeline exited before all 256 plugin files reached host: %v", err)
	case <-syncTimer.C:
		t.Fatal("timed out waiting for all 256 plugin files to reach host")
	}
	select {
	case <-secondAcquired:
	case err := <-done:
		t.Fatalf("pipeline exited before second load acquired after downgrade: %v", err)
	case <-syncTimer.C:
		t.Fatal("timed out waiting for second load to acquire while final plugin reply was held")
	}

	deadline := time.Now().Add(5 * time.Second)
	for {
		runtime.GC()
		runtime.Gosched()
		aliveASTs := 0
		for i := range weakSources {
			if weakSources[i].Value() != nil {
				aliveASTs++
			}
		}
		if weakProg.Value() == nil && aliveASTs == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("while waiting for final plugin reply: compiler.Program alive=%v, SourceFile ASTs still reachable=%d (want 0)", weakProg.Value() != nil, aliveASTs)
		}
	}

	unblockLastReply()
	if err := <-done; err != nil {
		t.Fatalf("RunPipeline: %v", err)
	}
}

func TestActiveSyntaxPluginRetainsRequestAndSyntaxSessionWeight(t *testing.T) {
	pinStandardTestMemoryBudget(t)
	t.Run("120 initial files with 119 completed retains exact 60-unit active plugin weight on same 1-file request", func(t *testing.T) {
		previous := runtime.GOMAXPROCS(8)
		t.Cleanup(func() { runtime.GOMAXPROCS(previous) })

		peerDir := tspath.NormalizePath(t.TempDir())
		pluginDir := tspath.NormalizePath(t.TempDir())
		thirdDir := tspath.NormalizePath(t.TempDir())

		cpPeer, peerPaths, err := createInMemoryCompilerProgramAt(peerDir, map[string]string{"peer.ts": "export const p = 1;"}, nil)
		if err != nil {
			t.Fatalf("cpPeer: %v", err)
		}
		pluginFiles := make(map[string]string, 140)
		for i := range 140 {
			pluginFiles[fmt.Sprintf("f_%03d.ts", i)] = "export const x = 1;"
		}
		cpPlugin, pluginPaths, err := createInMemoryCompilerProgramAt(pluginDir, pluginFiles, nil)
		if err != nil {
			t.Fatalf("cpPlugin: %v", err)
		}
		cpThird, thirdPaths, err := createInMemoryCompilerProgramAt(thirdDir, map[string]string{"w.ts": "export const w = 1;"}, nil)
		if err != nil {
			t.Fatalf("cpThird: %v", err)
		}

		pausedPath := pluginPaths["f_000.ts"]
		for _, initialPluginFiles := range []int{1, 120} {
			synctest.Test(t, func(t *testing.T) {
				peerEnteredNative := make(chan struct{})
				markPeerNative := sync.OnceFunc(func() { close(peerEnteredNative) })
				pluginEnteredNative := make(chan struct{})
				markPluginNative := sync.OnceFunc(func() { close(pluginEnteredNative) })

				releasePeerNative := make(chan struct{})
				unblockPeerNative := sync.OnceFunc(func() { close(releasePeerNative) })
				defer unblockPeerNative()
				releasePluginNative := make(chan struct{})
				unblockPluginNative := sync.OnceFunc(func() { close(releasePluginNative) })
				defer unblockPluginNative()
				releasePausedReply := make(chan struct{})
				unblockPausedReply := sync.OnceFunc(func() { close(releasePausedReply) })
				defer unblockPausedReply()

				targets := make([]string, 0, initialPluginFiles)
				for i := range initialPluginFiles - 1 {
					targets = append(targets, pluginPaths[fmt.Sprintf("f_%03d.ts", i+1)])
				}
				targets = append(targets, pausedPath)

				var nativeDone atomic.Int32
				var completedBeforePause atomic.Int32
				var pausedBatchSize atomic.Int32
				thirdAcquired := make(chan struct{}, 1)

				loads := []GenerationLoad{
					{
						// Peer weight = 150 + 960 + 240 = 1,350.
						TargetCount:   960,
						RootFileCount: 960,
						CheckerCount:  4,
						Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
							return Generation{
								Native: NativeGeneration{
									Programs:         wrapTestPrograms(cpPeer),
									TargetsByProgram: [][]string{{peerPaths["peer.ts"]}},
									RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
										return []rule.ConfiguredRule{{
											Name: "native/peer",
											Run: func(rule.RuleContext) rule.RuleListeners {
												markPeerNative()
												<-releasePeerNative
												return nil
											},
										}}
									},
								},
								Target: TargetProjection{
									ReadText: func(_ string, source ast.SourceFileLike) (string, error) { return source.Text(), nil },
								},
							}, nil, nil
						},
					},
					{
						// Pre-downgrade weight = 150 + 140 = 290 (> 241 in LPT order, and
						// 1,350 + 290 = 1,640 <= 1,650 so Peer + Plugin start ahead of Third).
						TargetCount:   initialPluginFiles,
						RootFileCount: 140,
						CheckerCount:  1,
						Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
							return Generation{
								Native: NativeGeneration{
									Programs:         wrapTestPrograms(cpPlugin),
									TargetsByProgram: [][]string{targets},
									RulesForFile: func(sf *ast.SourceFile) []rule.ConfiguredRule {
										return []rule.ConfiguredRule{
											{
												Name: "native/plugin_unit",
												Run: func(rule.RuleContext) rule.RuleListeners {
													if sf.FileName().AsString() == pausedPath {
														markPluginNative()
														<-releasePluginNative
													}
													nativeDone.Add(1)
													return nil
												},
											},
											{Name: "plugin/syntax", IsEslintPluginRule: true, Severity: rule.SeverityError},
										}
									},
								},
								Plugin: &PluginGeneration{
									// Isolate pausedPath into its own 1-file request in both runs so
									// all 119 preceding files have completely returned while the exact
									// same single-file request remains paused in the plugin host.
									ConfigForFile: func(filePath string) EslintPluginFileConfig {
										if filePath == pausedPath {
											return EslintPluginFileConfig{ConfigKey: "paused-one"}
										}
										return EslintPluginFileConfig{ConfigKey: "completed-bulk"}
									},
								},
								Target: TargetProjection{
									ReadText: func(_ string, source ast.SourceFileLike) (string, error) { return source.Text(), nil },
								},
							}, nil, nil
						},
					},
					{
						// Exact 60-unit boundary check: weight = 150 + 91 = 241.
						// - With 60-unit active plugin weight: 1,350 + 60 + 241 = 1,651 > 1,650 (blocked!).
						// - With <= 59 units: 1,350 + 59 + 241 = 1,650 <= 1,650 (would start!).
						TargetCount:   1,
						RootFileCount: 91,
						CheckerCount:  1,
						Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
							thirdAcquired <- struct{}{}
							return Generation{
								Native: NativeGeneration{
									Programs:         wrapTestPrograms(cpThird),
									TargetsByProgram: [][]string{{thirdPaths["w.ts"]}},
									RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
										return []rule.ConfiguredRule{{Name: "native/w", Run: func(rule.RuleContext) rule.RuleListeners { return nil }}}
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
					_, runErr := RunPipeline(
						context.Background(),
						NewLintRequest(
							pipelinePlanProvider{plan: GenerationPlan{Loads: loads}},
							ObservationPolicy{
								ProgramExecution: ProgramComplete,
								Demand:           ArtifactDemand{SourceFiles: false},
							},
							EslintPluginDispatchFunc(func(_ context.Context, req EslintPluginLintRequest) (*EslintPluginLintResult, error) {
								if len(req.Files) == 1 && req.Files[0].Path == pausedPath {
									pausedBatchSize.Store(int32(len(req.Files)))
									<-releasePausedReply
								} else {
									completedBeforePause.Add(int32(len(req.Files)))
								}
								res := make([]EslintPluginFileResult, len(req.Files))
								for i := range req.Files {
									res[i] = EslintPluginFileResult{FilePath: req.Files[i].Path}
								}
								return &EslintPluginLintResult{Results: res}, nil
							}),
						),
					)
					done <- runErr
				}()

				<-peerEnteredNative
				<-pluginEnteredNative
				synctest.Wait()
				if got := completedBeforePause.Load(); got != int32(initialPluginFiles-1) {
					t.Fatalf("initialPluginFiles=%d: completedBeforePause = %d, want %d", initialPluginFiles, got, initialPluginFiles-1)
				}
				if got := pausedBatchSize.Load(); got != 1 {
					t.Fatalf("initialPluginFiles=%d: pausedBatchSize = %d, want 1", initialPluginFiles, got)
				}

				unblockPluginNative()
				synctest.Wait()
				if got := nativeDone.Load(); got != int32(initialPluginFiles) {
					t.Fatalf("initialPluginFiles=%d: nativeDone = %d, want %d", initialPluginFiles, got, initialPluginFiles)
				}
				select {
				case <-thirdAcquired:
					t.Fatalf("initialPluginFiles=%d: 241-unit waiting project started before reply (active plugin weight < 60)", initialPluginFiles)
				default:
				}

				unblockPausedReply()
				synctest.Wait()
				select {
				case <-thirdAcquired:
				default:
					t.Fatalf("initialPluginFiles=%d: 241-unit waiting project did not start after active plugin completed", initialPluginFiles)
				}

				unblockPeerNative()
				if runErr := <-done; runErr != nil {
					t.Fatalf("initialPluginFiles=%d: RunPipeline: %v", initialPluginFiles, runErr)
				}
			})
		}
	})

	t.Run("syntax projection queries reuse live weak ASTs and charge 128 units only after detached fallback parse", func(t *testing.T) {
		previous := runtime.GOMAXPROCS(12)
		t.Cleanup(func() { runtime.GOMAXPROCS(previous) })

		peerDir := tspath.NormalizePath(t.TempDir())
		peer0Dir := tspath.NormalizePath(t.TempDir())
		pluginDir := tspath.NormalizePath(t.TempDir())
		thirdDir := tspath.NormalizePath(t.TempDir())

		cpPeer, peerPaths, err := createInMemoryCompilerProgramAt(peerDir, map[string]string{"peer.ts": "export const p = 1;"}, nil)
		if err != nil {
			t.Fatalf("cpPeer: %v", err)
		}
		cpPeer0, peer0Paths, err := createInMemoryCompilerProgramAt(peer0Dir, map[string]string{"peer0.ts": "export const p0 = 1;"}, nil)
		if err != nil {
			t.Fatalf("cpPeer0: %v", err)
		}
		const queryFiles = 256
		pluginFiles := make(map[string]string, queryFiles)
		for i := range queryFiles {
			pluginFiles[fmt.Sprintf("q_%03d.ts", i)] = fmt.Sprintf("export const q_%d = %d;\n", i, i)
		}
		cpPlugin, pluginPaths, err := createInMemoryCompilerProgramAt(pluginDir, pluginFiles, nil)
		if err != nil {
			t.Fatalf("cpPlugin: %v", err)
		}
		targets := make([]string, 0, queryFiles)
		for i := range queryFiles {
			targets = append(targets, pluginPaths[fmt.Sprintf("q_%03d.ts", i)])
		}
		cpThird, thirdPaths, err := createInMemoryCompilerProgramAt(thirdDir, map[string]string{"w.ts": "export const w = 1;"}, nil)
		if err != nil {
			t.Fatalf("cpThird: %v", err)
		}

		// Part 1: While native lint is STILL running on the 256-file checker-free unit
		// (128 units), 256 AST projection queries reuse the live weak SourceFile ASTs
		// with zero detached parses (+0 units). When Peer 0 finishes leaving 1,250 + 128 = 1,378
		// base units, the 190-unit waiting project admits immediately (1,378 + 190 = 1,568 <= 1,650)
		// whether or not projection queries ran.
		for _, issueQueries := range []bool{false, true} {
			synctest.Test(t, func(t *testing.T) {
				peer0Entered := make(chan struct{})
				markPeer0 := sync.OnceFunc(func() { close(peer0Entered) })
				peer1Entered := make(chan struct{})
				markPeer1 := sync.OnceFunc(func() { close(peer1Entered) })
				pluginEntered := make(chan struct{})
				markPlugin := sync.OnceFunc(func() { close(pluginEntered) })

				releasePeer0 := make(chan struct{})
				unblockPeer0 := sync.OnceFunc(func() { close(releasePeer0) })
				defer unblockPeer0()
				releasePeer1 := make(chan struct{})
				unblockPeer1 := sync.OnceFunc(func() { close(releasePeer1) })
				defer unblockPeer1()
				releasePluginNative := make(chan struct{})
				unblockPluginNative := sync.OnceFunc(func() { close(releasePluginNative) })
				defer unblockPluginNative()
				releaseLastPluginReply := make(chan struct{})
				unblockLastPluginReply := sync.OnceFunc(func() { close(releaseLastPluginReply) })
				defer unblockLastPluginReply()

				holdTarget := targets[0]
				var dispatched atomic.Int32
				waitingAcquired := make(chan struct{}, 1)

				loads := []GenerationLoad{
					{
						// Peer 1 holds 150 + 860 + 240 = 1,250 units throughout.
						TargetCount:   860,
						RootFileCount: 860,
						CheckerCount:  4,
						Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
							return Generation{
								Native: NativeGeneration{
									Programs:         wrapTestPrograms(cpPeer),
									TargetsByProgram: [][]string{{peerPaths["peer.ts"]}},
									RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
										return []rule.ConfiguredRule{{
											Name: "native/peer1",
											Run: func(rule.RuleContext) rule.RuleListeners {
												markPeer1()
												<-releasePeer1
												return nil
											},
										}}
									},
								},
								Target: TargetProjection{
									ReadText: func(_ string, source ast.SourceFileLike) (string, error) { return source.Text(), nil },
								},
							}, nil, nil
						},
					},
					{
						// Peer 0 holds 150 + 50 = 200 units initially (1,250 + 200 + 195 = 1,645 <= 1,650),
						// then finishes AFTER Plugin has entered native lint and issued all 256 queries!
						TargetCount:   50,
						RootFileCount: 50,
						CheckerCount:  1,
						Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
							return Generation{
								Native: NativeGeneration{
									Programs:         wrapTestPrograms(cpPeer0),
									TargetsByProgram: [][]string{{peer0Paths["peer0.ts"]}},
									RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
										return []rule.ConfiguredRule{{
											Name: "native/peer0",
											Run: func(rule.RuleContext) rule.RuleListeners {
												markPeer0()
												<-releasePeer0
												return nil
											},
										}}
									},
								},
								Target: TargetProjection{
									ReadText: func(_ string, source ast.SourceFileLike) (string, error) { return source.Text(), nil },
								},
							}, nil, nil
						},
					},
					{
						// Checker-free 256-file unit: pre-load 390/2 = 195 (< 200, > 190 in LPT order),
						// reconciled to 256/2 = 128!
						TargetCount:   queryFiles,
						RootFileCount: 390,
						CheckerCount:  0,
						Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
							return Generation{
								Native: NativeGeneration{
									Programs:         wrapTestPrograms(cpPlugin),
									TargetsByProgram: [][]string{targets},
									RulesForFile: func(sf *ast.SourceFile) []rule.ConfiguredRule {
										return []rule.ConfiguredRule{
											{
												Name: "native/plugin_hold",
												Run: func(rule.RuleContext) rule.RuleListeners {
													if sf.FileName().AsString() == holdTarget {
														markPlugin()
														<-releasePluginNative
													}
													return nil
												},
											},
											{Name: "plugin/syntax_query", IsEslintPluginRule: true, Severity: rule.SeverityError},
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
						// Waiting project: 150 + 40 = 190 (< 195 in LPT order).
						TargetCount:   1,
						RootFileCount: 40,
						CheckerCount:  1,
						Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
							waitingAcquired <- struct{}{}
							return Generation{
								Native: NativeGeneration{
									Programs:         wrapTestPrograms(cpThird),
									TargetsByProgram: [][]string{{thirdPaths["w.ts"]}},
									RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
										return []rule.ConfiguredRule{{Name: "native/w", Run: func(rule.RuleContext) rule.RuleListeners { return nil }}}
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
					_, runErr := RunPipeline(
						context.Background(),
						NewLintRequest(
							pipelinePlanProvider{plan: GenerationPlan{Loads: loads}},
							ObservationPolicy{
								ProgramExecution: ProgramComplete,
								Demand:           ArtifactDemand{SourceFiles: false},
							},
							EslintPluginDispatchFunc(func(ctx context.Context, req EslintPluginLintRequest) (*EslintPluginLintResult, error) {
								if issueQueries {
									for i := range req.Files {
										ts := req.Files[i].TypeServices
										if ts == nil {
											return nil, errors.New("missing syntax-only TypeServices")
										}
										src := ts.Binding.SourceFileName
										if _, qErr := QueryEslintPluginTypes(ctx, EslintPluginTypeRequest{
											Session:    ts.Session,
											Generation: ts.Binding.Generation,
											Projection: &src,
										}); qErr != nil {
											return nil, qErr
										}
									}
								}
								if dispatched.Add(int32(len(req.Files))) >= queryFiles {
									<-releaseLastPluginReply
								}
								res := make([]EslintPluginFileResult, len(req.Files))
								for i := range req.Files {
									res[i] = EslintPluginFileResult{FilePath: req.Files[i].Path}
								}
								return &EslintPluginLintResult{Results: res}, nil
							}),
						),
					)
					done <- runErr
				}()

				// Wait until all three (Peer 1, Peer 0, Plugin) have entered native lint
				// AND all 256 projection queries have executed before Peer 0 finishes.
				<-peer1Entered
				<-peer0Entered
				<-pluginEntered
				synctest.Wait()
				if got := dispatched.Load(); got != queryFiles {
					t.Fatalf("issueQueries=%v: dispatched = %d, want %d", issueQueries, got, queryFiles)
				}
				select {
				case <-waitingAcquired:
					t.Fatalf("issueQueries=%v: waiting project started before Peer 0 finished", issueQueries)
				default:
				}

				unblockPeer0()
				synctest.Wait()
				// Weak AST reuse avoids parsing detached copies while native lint
				// retains the Program, so 1,250 + 128 + 190 = 1,568 <= 1,650 admits
				// immediately for both issueQueries=false and issueQueries=true.
				select {
				case <-waitingAcquired:
				default:
					t.Fatalf("issueQueries=%v: 190-unit waiting project did not admit at 1,378 units", issueQueries)
				}
				unblockPluginNative()
				unblockLastPluginReply()

				unblockPeer1()
				if runErr := <-done; runErr != nil {
					t.Fatalf("issueQueries=%v: RunPipeline: %v", issueQueries, runErr)
				}
			})
		}

		// Part 2: After native lint finishes on a 256-file checker-free unit with
		// Demand.SourceFiles=true, the 256 original response ASTs remain live
		// (128 units) and syntax projection queries reuse them via weak pointers
		// without allocating 256 detached duplicates, so 1,150 + 128 + 246 = 1,524 <= 1,650 admits.
		synctest.Test(t, func(t *testing.T) {
			peerEntered := make(chan struct{})
			markPeer := sync.OnceFunc(func() { close(peerEntered) })
			peer0Entered := make(chan struct{})
			markPeer0 := sync.OnceFunc(func() { close(peer0Entered) })
			pluginEntered := make(chan struct{})
			markPlugin := sync.OnceFunc(func() { close(pluginEntered) })

			releasePeer := make(chan struct{})
			unblockPeer := sync.OnceFunc(func() { close(releasePeer) })
			defer unblockPeer()
			releasePeer0 := make(chan struct{})
			unblockPeer0 := sync.OnceFunc(func() { close(releasePeer0) })
			defer unblockPeer0()
			releasePluginNative := make(chan struct{})
			unblockPluginNative := sync.OnceFunc(func() { close(releasePluginNative) })
			defer unblockPluginNative()
			releaseLastPluginReply := make(chan struct{})
			unblockLastPluginReply := sync.OnceFunc(func() { close(releaseLastPluginReply) })
			defer unblockLastPluginReply()

			holdTarget := targets[0]
			var nativeDone atomic.Int32
			var queriedFiles atomic.Int32
			waitingAcquired := make(chan struct{}, 1)

			loads := []GenerationLoad{
				{
					// Peer 1 weight = 150 + 760 + 240 = 1,150.
					TargetCount:   760,
					RootFileCount: 760,
					CheckerCount:  4,
					Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
						return Generation{
							Native: NativeGeneration{
								Programs:         wrapTestPrograms(cpPeer),
								TargetsByProgram: [][]string{{peerPaths["peer.ts"]}},
								RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
									return []rule.ConfiguredRule{{
										Name: "native/peer",
										Run: func(rule.RuleContext) rule.RuleListeners {
											markPeer()
											<-releasePeer
											return nil
										},
									}}
								},
							},
							Target: TargetProjection{
								ReadText: func(_ string, source ast.SourceFileLike) (string, error) { return source.Text(), nil },
							},
						}, nil, nil
					},
				},
				{
					// Peer 0 weight = 150 + 102 = 252 (1,150 + 252 + 248 = 1,650 <= 1,650),
					// preventing Waiting (246) from starting before the 256 queries execute.
					TargetCount:   102,
					RootFileCount: 102,
					CheckerCount:  1,
					Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
						return Generation{
							Native: NativeGeneration{
								Programs:         wrapTestPrograms(cpPeer0),
								TargetsByProgram: [][]string{{peer0Paths["peer0.ts"]}},
								RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
									return []rule.ConfiguredRule{{
										Name: "native/peer0_part2",
										Run: func(rule.RuleContext) rule.RuleListeners {
											markPeer0()
											<-releasePeer0
											return nil
										},
									}}
								},
							},
							Target: TargetProjection{
								ReadText: func(_ string, source ast.SourceFileLike) (string, error) { return source.Text(), nil },
							},
						}, nil, nil
					},
				},
				{
					// Checker-free 256-file unit (pre-load 496/2 = 248 > 246 LPT, reconciled 128).
					TargetCount:   queryFiles,
					RootFileCount: 496,
					CheckerCount:  0,
					Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
						return Generation{
							Native: NativeGeneration{
								Programs:         wrapTestPrograms(cpPlugin),
								TargetsByProgram: [][]string{targets},
								RulesForFile: func(sf *ast.SourceFile) []rule.ConfiguredRule {
									return []rule.ConfiguredRule{
										{
											Name: "native/plugin_unit",
											Run: func(rule.RuleContext) rule.RuleListeners {
												if sf.FileName().AsString() == holdTarget {
													markPlugin()
													<-releasePluginNative
												}
												nativeDone.Add(1)
												return nil
											},
										},
										{Name: "plugin/syntax_query", IsEslintPluginRule: true, Severity: rule.SeverityError},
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
					// Weight = 150 + 96 = 246:
					// - Clipped bug (128): 1,150 + 128 + 246 = 1,524 <= 1,650 (would start!).
					// - Independent response (128) + query cache (128) = 256: 1,150 + 256 + 246 = 1,652 > 1,650 (waits!).
					TargetCount:   1,
					RootFileCount: 96,
					CheckerCount:  1,
					Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
						waitingAcquired <- struct{}{}
						return Generation{
							Native: NativeGeneration{
								Programs:         wrapTestPrograms(cpThird),
								TargetsByProgram: [][]string{{thirdPaths["w.ts"]}},
								RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
									return []rule.ConfiguredRule{{Name: "native/w", Run: func(rule.RuleContext) rule.RuleListeners { return nil }}}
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
				_, runErr := RunPipeline(
					context.Background(),
					NewLintRequest(
						pipelinePlanProvider{plan: GenerationPlan{Loads: loads}},
						ObservationPolicy{
							ProgramExecution: ProgramComplete,
							Demand:           ArtifactDemand{SourceFiles: true},
						},
						EslintPluginDispatchFunc(func(ctx context.Context, req EslintPluginLintRequest) (*EslintPluginLintResult, error) {
							for i := range req.Files {
								ts := req.Files[i].TypeServices
								if ts == nil {
									return nil, errors.New("missing syntax-only TypeServices")
								}
								src := ts.Binding.SourceFileName
								if _, qErr := QueryEslintPluginTypes(ctx, EslintPluginTypeRequest{
									Session:    ts.Session,
									Generation: ts.Binding.Generation,
									Projection: &src,
								}); qErr != nil {
									return nil, qErr
								}
							}
							if queriedFiles.Add(int32(len(req.Files))) >= queryFiles {
								<-releaseLastPluginReply
							}
							res := make([]EslintPluginFileResult, len(req.Files))
							for i := range req.Files {
								res[i] = EslintPluginFileResult{FilePath: req.Files[i].Path}
							}
							return &EslintPluginLintResult{Results: res}, nil
						}),
					),
				)
				done <- runErr
			}()

			<-peerEntered
			<-peer0Entered
			<-pluginEntered
			synctest.Wait()
			if got := queriedFiles.Load(); got != queryFiles {
				t.Fatalf("queriedFiles = %d, want %d", got, queryFiles)
			}

			unblockPluginNative()
			unblockPeer0()
			synctest.Wait()
			if got := nativeDone.Load(); got != queryFiles {
				t.Fatalf("nativeDone = %d, want %d", got, queryFiles)
			}
			select {
			case <-waitingAcquired:
			default:
				t.Fatal("246-unit waiting project did not admit when syntax projection reused retained response ASTs")
			}

			unblockLastPluginReply()
			unblockPeer()
			if runErr := <-done; runErr != nil {
				t.Fatalf("RunPipeline: %v", runErr)
			}
		})

		// Part 3: When native lint completes with Demand.SourceFiles=false and the
		// original Program ASTs are GC-reclaimed before projection queries run, the
		// weak pointers expire, detached fallback parsing runs, and recordSyntaxSessionParse
		// charges +128 units until the syntax session closes.
		synctest.Test(t, func(t *testing.T) {
			peerEntered := make(chan struct{})
			markPeer := sync.OnceFunc(func() { close(peerEntered) })
			peer0Entered := make(chan struct{})
			markPeer0 := sync.OnceFunc(func() { close(peer0Entered) })
			pluginEntered := make(chan struct{})
			markPlugin := sync.OnceFunc(func() { close(pluginEntered) })
			pluginDispatchEntered := make(chan struct{})
			markPluginDispatch := sync.OnceFunc(func() { close(pluginDispatchEntered) })
			queriesDone := make(chan struct{})
			markQueriesDone := sync.OnceFunc(func() { close(queriesDone) })

			releasePeer := make(chan struct{})
			unblockPeer := sync.OnceFunc(func() { close(releasePeer) })
			defer unblockPeer()
			releasePeer0 := make(chan struct{})
			unblockPeer0 := sync.OnceFunc(func() { close(releasePeer0) })
			defer unblockPeer0()
			releasePluginNative := make(chan struct{})
			unblockPluginNative := sync.OnceFunc(func() { close(releasePluginNative) })
			defer unblockPluginNative()
			allowPluginQueries := make(chan struct{})
			unblockPluginQueries := sync.OnceFunc(func() { close(allowPluginQueries) })
			defer unblockPluginQueries()
			releaseLastPluginReply := make(chan struct{})
			unblockLastPluginReply := sync.OnceFunc(func() { close(releaseLastPluginReply) })
			defer unblockLastPluginReply()

			const gcQueryFiles = 520
			gcPluginDir := tspath.NormalizePath(t.TempDir())
			gcPluginFiles := make(map[string]string, gcQueryFiles)
			gcTargets := make([]string, 0, gcQueryFiles)
			for i := range gcQueryFiles {
				name := fmt.Sprintf("g_%03d.ts", i)
				gcPluginFiles[name] = fmt.Sprintf("export const g_%d = %d;\n", i, i)
				gcTargets = append(gcTargets, tspath.ResolvePath(gcPluginDir, name))
			}
			holdTarget := gcTargets[0]
			var nativeDone atomic.Int32
			var dispatchedFiles atomic.Int32
			var weakProgram atomic.Pointer[weak.Pointer[compiler.Program]]
			var weakSources atomic.Pointer[[]weak.Pointer[ast.SourceFile]]
			var collectedMu sync.Mutex
			collectedTS := make([]*EslintPluginFileTypeServices, 0, gcQueryFiles)
			waitingAcquired := make(chan struct{}, 1)

			loads := []GenerationLoad{
				{
					// Peer 1 weight = 150 + 836 + 240 = 1,226.
					TargetCount:   836,
					RootFileCount: 836,
					CheckerCount:  4,
					Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
						return Generation{
							Native: NativeGeneration{
								Programs:         wrapTestPrograms(cpPeer),
								TargetsByProgram: [][]string{{peerPaths["peer.ts"]}},
								RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
									return []rule.ConfiguredRule{{
										Name: "native/peer_gc",
										Run: func(rule.RuleContext) rule.RuleListeners {
											markPeer()
											<-releasePeer
											return nil
										},
									}}
								},
							},
							Target: TargetProjection{
								ReadText: func(_ string, source ast.SourceFileLike) (string, error) { return source.Text(), nil },
							},
						}, nil, nil
					},
				},
				{
					// Peer 0 weight = 150 + 62 = 212 (1,226 + 212 + 210 = 1,648 <= 1,650),
					// keeping Waiting (205) queued until detached fallback parses run.
					TargetCount:   62,
					RootFileCount: 62,
					CheckerCount:  1,
					Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
						return Generation{
							Native: NativeGeneration{
								Programs:         wrapTestPrograms(cpPeer0),
								TargetsByProgram: [][]string{{peer0Paths["peer0.ts"]}},
								RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
									return []rule.ConfiguredRule{{
										Name: "native/peer0_gc",
										Run: func(rule.RuleContext) rule.RuleListeners {
											markPeer0()
											<-releasePeer0
											return nil
										},
									}}
								},
							},
							Target: TargetProjection{
								ReadText: func(_ string, source ast.SourceFileLike) (string, error) { return source.Text(), nil },
							},
						}, nil, nil
					},
				},
				{
					// Ephemeral 520-file checker-free unit (pre-load 420/2 = 210 < 212, > 205)
					// built inside Acquire with no outer strong reference so its ASTs become
					// GC-eligible once native lint finishes; detached fallback parses 520 files (+260 units).
					TargetCount:   1,
					RootFileCount: 420,
					CheckerCount:  0,
					Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
						freshCP, _, freshErr := createInMemoryCompilerProgramAt(gcPluginDir, gcPluginFiles, nil)
						if freshErr != nil {
							return Generation{}, nil, freshErr
						}
						wp := weak.Make(freshCP)
						weakProgram.Store(&wp)
						sfs := freshCP.SourceFiles()
						ws := make([]weak.Pointer[ast.SourceFile], 0, len(sfs))
						for _, sf := range sfs {
							ws = append(ws, weak.Make(sf))
						}
						weakSources.Store(&ws)
						return Generation{
							Native: NativeGeneration{
								Programs:         wrapTestPrograms(freshCP),
								TargetsByProgram: [][]string{gcTargets},
								RulesForFile: func(sf *ast.SourceFile) []rule.ConfiguredRule {
									return []rule.ConfiguredRule{
										{
											Name: "native/plugin_gc",
											Run: func(rule.RuleContext) rule.RuleListeners {
												if sf.FileName().AsString() == holdTarget {
													markPlugin()
													<-releasePluginNative
												}
												nativeDone.Add(1)
												return nil
											},
										},
										{Name: "plugin/syntax_query_gc", IsEslintPluginRule: true, Severity: rule.SeverityError},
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
					// Waiting weight = 150 + 55 = 205 (< 210 in LPT order):
					// - With 260 detached query-cache units: 1,226 + 260 + 205 = 1,691 > 1,650 (waits!).
					// - After syntax session closes: 1,226 + 205 = 1,431 <= 1,650 (admits!).
					TargetCount:   1,
					RootFileCount: 55,
					CheckerCount:  1,
					Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
						waitingAcquired <- struct{}{}
						return Generation{
							Native: NativeGeneration{
								Programs:         wrapTestPrograms(cpThird),
								TargetsByProgram: [][]string{{thirdPaths["w.ts"]}},
								RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
									return []rule.ConfiguredRule{{Name: "native/w_gc", Run: func(rule.RuleContext) rule.RuleListeners { return nil }}}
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
				_, runErr := RunPipeline(
					context.Background(),
					NewLintRequest(
						pipelinePlanProvider{plan: GenerationPlan{Loads: loads}},
						ObservationPolicy{
							ProgramExecution: ProgramComplete,
							Demand:           ArtifactDemand{SourceFiles: false},
						},
						EslintPluginDispatchFunc(func(ctx context.Context, req EslintPluginLintRequest) (*EslintPluginLintResult, error) {
							collectedMu.Lock()
							for i := range req.Files {
								if req.Files[i].TypeServices == nil {
									collectedMu.Unlock()
									return nil, errors.New("missing syntax-only TypeServices")
								}
								collectedTS = append(collectedTS, req.Files[i].TypeServices)
							}
							collectedMu.Unlock()
							if dispatchedFiles.Add(int32(len(req.Files))) >= gcQueryFiles {
								markPluginDispatch()
								<-allowPluginQueries
								collectedMu.Lock()
								allTS := slices.Clone(collectedTS)
								collectedMu.Unlock()
								for _, ts := range allTS {
									src := ts.Binding.SourceFileName
									if _, qErr := QueryEslintPluginTypes(ctx, EslintPluginTypeRequest{
										Session:    ts.Session,
										Generation: ts.Binding.Generation,
										Projection: &src,
									}); qErr != nil {
										return nil, qErr
									}
								}
								markQueriesDone()
								<-releaseLastPluginReply
							}
							res := make([]EslintPluginFileResult, len(req.Files))
							for i := range req.Files {
								res[i] = EslintPluginFileResult{FilePath: req.Files[i].Path}
							}
							return &EslintPluginLintResult{Results: res}, nil
						}),
					),
				)
				done <- runErr
			}()

			<-peerEntered
			<-peer0Entered
			<-pluginEntered
			<-pluginDispatchEntered
			// Finish native lint once all plugin input ASTs have been projected
			// and released so the ephemeral Program and all 520 original SourceFiles
			// are GC-reclaimed before any syntax projection query runs.
			unblockPluginNative()
			synctest.Wait()
			if got := nativeDone.Load(); got != gcQueryFiles {
				t.Fatalf("nativeDone = %d, want %d", got, gcQueryFiles)
			}
			wp := weakProgram.Load()
			ws := weakSources.Load()
			if wp == nil || ws == nil {
				t.Fatal("missing weakProgram/weakSources pointers")
			}
			allCollected := func() bool {
				if wp.Value() != nil {
					return false
				}
				for _, wsf := range *ws {
					if wsf.Value() != nil {
						return false
					}
				}
				return true
			}
			for range 64 {
				if allCollected() {
					break
				}
				runtime.GC()
				runtime.Gosched()
			}
			if !allCollected() {
				t.Fatal("ephemeral syntax-only Program or SourceFiles remained reachable after native lint completed")
			}

			unblockPluginQueries()
			<-queriesDone
			unblockPeer0()
			synctest.Wait()
			select {
			case <-waitingAcquired:
				t.Fatal("205-unit waiting project started while 260 detached query-cache units held 1,486 units")
			default:
			}

			unblockLastPluginReply()
			synctest.Wait()
			select {
			case <-waitingAcquired:
			default:
				t.Fatal("205-unit waiting project did not admit after detached syntax session closed")
			}

			unblockPeer()
			if runErr := <-done; runErr != nil {
				t.Fatalf("RunPipeline: %v", runErr)
			}
		})
	})

	t.Run("mixed typed and syntax-only generation reuses live Program ASTs without adding query cache weight", func(t *testing.T) {
		previous := runtime.GOMAXPROCS(12)
		t.Cleanup(func() { runtime.GOMAXPROCS(previous) })

		peerDir := tspath.NormalizePath(t.TempDir())
		peer0Dir := tspath.NormalizePath(t.TempDir())
		mixedDir := tspath.NormalizePath(t.TempDir())
		thirdDir := tspath.NormalizePath(t.TempDir())

		cpPeer, peerPaths, err := createInMemoryCompilerProgramAt(peerDir, map[string]string{"peer.ts": "export const p = 1;"}, nil)
		if err != nil {
			t.Fatalf("cpPeer: %v", err)
		}
		cpPeer0, peer0Paths, err := createInMemoryCompilerProgramAt(peer0Dir, map[string]string{"peer0.ts": "export const p0 = 1;"}, nil)
		if err != nil {
			t.Fatalf("cpPeer0: %v", err)
		}
		const syntaxCount = 256
		mixedFiles := make(map[string]string, syntaxCount+1)
		mixedFiles["typed.ts"] = "export const typedVal: number = 1;\n"
		for i := range syntaxCount {
			mixedFiles[fmt.Sprintf("s_%03d.ts", i)] = fmt.Sprintf("export const s_%d = %d;\n", i, i)
		}
		cpMixed, mixedPaths, err := createInMemoryCompilerProgramAt(mixedDir, mixedFiles, nil)
		if err != nil {
			t.Fatalf("cpMixed: %v", err)
		}
		typedPath := mixedPaths["typed.ts"]
		mixedTargets := make([]string, 0, syntaxCount+1)
		mixedTargets = append(mixedTargets, typedPath)
		for i := range syntaxCount {
			mixedTargets = append(mixedTargets, mixedPaths[fmt.Sprintf("s_%03d.ts", i)])
		}
		cpThird, thirdPaths, err := createInMemoryCompilerProgramAt(thirdDir, map[string]string{"w.ts": "export const w = 1;"}, nil)
		if err != nil {
			t.Fatalf("cpThird: %v", err)
		}

		for _, reclaimable := range []bool{false, true} {
			for _, borrowed := range []bool{false, true} {
				for _, issueQueries := range []bool{false, true} {
					synctest.Test(t, func(t *testing.T) {
						peer1Entered := make(chan struct{})
						markPeer1 := sync.OnceFunc(func() { close(peer1Entered) })
						peer0Entered := make(chan struct{})
						markPeer0 := sync.OnceFunc(func() { close(peer0Entered) })
						allDispatched := make(chan struct{})
						markAllDispatched := sync.OnceFunc(func() { close(allDispatched) })

						releasePeer1 := make(chan struct{})
						unblockPeer1 := sync.OnceFunc(func() { close(releasePeer1) })
						defer unblockPeer1()
						releasePeer0 := make(chan struct{})
						unblockPeer0 := sync.OnceFunc(func() { close(releasePeer0) })
						defer unblockPeer0()
						releaseMixedPlugin := make(chan struct{})
						unblockMixedPlugin := sync.OnceFunc(func() { close(releaseMixedPlugin) })
						defer unblockMixedPlugin()

						var readyFiles atomic.Int32
						waitingAcquired := make(chan struct{}, 1)

						var mixedRelease ReleaseFunc
						if borrowed {
							mixedRelease = func() {}
						}

						loads := []GenerationLoad{
							{
								// Peer 1 weight = 150 + 640 + 240 = 1,030.
								TargetCount:   640,
								RootFileCount: 640,
								CheckerCount:  4,
								Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
									return Generation{
										Native: NativeGeneration{
											Programs:         wrapTestPrograms(cpPeer),
											TargetsByProgram: [][]string{{peerPaths["peer.ts"]}},
											RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
												return []rule.ConfiguredRule{{
													Name: "native/peer1_mixed",
													Run: func(rule.RuleContext) rule.RuleListeners {
														markPeer1()
														<-releasePeer1
														return nil
													},
												}}
											},
										},
										Target: TargetProjection{
											ReadText: func(_ string, source ast.SourceFileLike) (string, error) { return source.Text(), nil },
										},
									}, nil, nil
								},
							},
							{
								// Mixed unit weight = 150 + 257 = 407 (1 typed + 256 syntax-only plugin files).
								TargetCount:   syntaxCount + 1,
								RootFileCount: syntaxCount + 1,
								CheckerCount:  1,
								Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
									activeMixed := cpMixed
									if reclaimable {
										overlay := make(map[string]string, len(mixedFiles))
										for name, content := range mixedFiles {
											overlay[mixedPaths[name]] = content
										}
										fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), overlay)
										host := hostfs.CreateCompilerHost(mixedDir, fsys)
										cfg := testLinterParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue}, mixedTargets, host)
										var poolErr error
										activeMixed, poolErr = projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
											false,
											cfg,
											host,
											false,
											checkerpool.NewReclaimableCheckerPoolFactory(1, []string{typedPath}),
										)
										if poolErr != nil {
											return Generation{}, nil, poolErr
										}
									}
									return Generation{
										Native: NativeGeneration{
											Programs:         wrapTestPrograms(activeMixed),
											TargetsByProgram: [][]string{mixedTargets},
											RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
												return []rule.ConfiguredRule{
													{Name: "native/mixed_noop", Run: func(rule.RuleContext) rule.RuleListeners { return nil }},
													{Name: "plugin/mixed", IsEslintPluginRule: true, Severity: rule.SeverityError},
												}
											},
										},
										Plugin: &PluginGeneration{
											ConfigForFile: func(filePath string) EslintPluginFileConfig {
												if filePath == typedPath {
													return EslintPluginFileConfig{TypeServices: true, ConfigKey: "typed-one"}
												}
												return EslintPluginFileConfig{TypeServices: false, ConfigKey: "syntax-bulk"}
											},
										},
										Target: TargetProjection{
											ReadText: func(_ string, source ast.SourceFileLike) (string, error) { return source.Text(), nil },
										},
									}, mixedRelease, nil
								},
							},
							{
								// Peer 0 weight = 150 + 46 = 196 (1,030 + 407 + 196 = 1,633 <= 1,650),
								// keeping Waiting (190) queued until all post-native queries have run.
								TargetCount:   46,
								RootFileCount: 46,
								CheckerCount:  1,
								Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
									return Generation{
										Native: NativeGeneration{
											Programs:         wrapTestPrograms(cpPeer0),
											TargetsByProgram: [][]string{{peer0Paths["peer0.ts"]}},
											RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
												return []rule.ConfiguredRule{{
													Name: "native/peer0_mixed",
													Run: func(rule.RuleContext) rule.RuleListeners {
														markPeer0()
														<-releasePeer0
														return nil
													},
												}}
											},
										},
										Target: TargetProjection{
											ReadText: func(_ string, source ast.SourceFileLike) (string, error) { return source.Text(), nil },
										},
									}, nil, nil
								},
							},
							{
								// Waiting weight = 150 + 40 = 190:
								// - Control (0 syntax queries): 1,030 + 407 + 190 = 1,627 <= 1,650 (admits!).
								// - 256 syntax queries (+128): 1,030 + 407 + 128 + 190 = 1,755 > 1,650 (waits!).
								TargetCount:   1,
								RootFileCount: 40,
								CheckerCount:  1,
								Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
									waitingAcquired <- struct{}{}
									return Generation{
										Native: NativeGeneration{
											Programs:         wrapTestPrograms(cpThird),
											TargetsByProgram: [][]string{{thirdPaths["w.ts"]}},
											RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
												return []rule.ConfiguredRule{{Name: "native/w_mixed", Run: func(rule.RuleContext) rule.RuleListeners { return nil }}}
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
							_, runErr := RunPipeline(
								context.Background(),
								NewLintRequest(
									pipelinePlanProvider{plan: GenerationPlan{Loads: loads}},
									ObservationPolicy{
										ProgramExecution: ProgramComplete,
										Demand:           ArtifactDemand{SourceFiles: false},
									},
									EslintPluginDispatchFunc(func(ctx context.Context, req EslintPluginLintRequest) (*EslintPluginLintResult, error) {
										<-peer0Entered
										if issueQueries && len(req.Files) > 0 && req.Files[0].ConfigKey == "syntax-bulk" {
											for i := range req.Files {
												ts := req.Files[i].TypeServices
												if ts == nil {
													return nil, errors.New("missing syntax-only TypeServices in mixed generation")
												}
												src := ts.Binding.SourceFileName
												if _, qErr := QueryEslintPluginTypes(ctx, EslintPluginTypeRequest{
													Session:    ts.Session,
													Generation: ts.Binding.Generation,
													Projection: &src,
												}); qErr != nil {
													return nil, qErr
												}
											}
										}
										if readyFiles.Add(int32(len(req.Files))) >= syntaxCount+1 {
											markAllDispatched()
											<-releaseMixedPlugin
										}
										res := make([]EslintPluginFileResult, len(req.Files))
										for i := range req.Files {
											res[i] = EslintPluginFileResult{FilePath: req.Files[i].Path}
										}
										return &EslintPluginLintResult{Results: res}, nil
									}),
								),
							)
							done <- runErr
						}()

						<-peer1Entered
						<-peer0Entered
						<-allDispatched
						synctest.Wait()
						select {
						case <-waitingAcquired:
							t.Fatalf("reclaimable=%v borrowed=%v issueQueries=%v: waiting project started before Peer 0 finished", reclaimable, borrowed, issueQueries)
						default:
						}

						unblockPeer0()
						synctest.Wait()
						// Because the mixed typed Program keeps all 256 syntax-only ASTs alive,
						// weak AST reuse avoids detached parses so 1,030 + 407 + 190 = 1,627 <= 1,650
						// admits immediately for both issueQueries=false and issueQueries=true.
						select {
						case <-waitingAcquired:
						default:
							t.Fatalf("reclaimable=%v borrowed=%v issueQueries=%v: 190-unit waiting project did not admit at 1,437 units", reclaimable, borrowed, issueQueries)
						}
						unblockMixedPlugin()

						unblockPeer1()
						if runErr := <-done; runErr != nil {
							t.Fatalf("reclaimable=%v borrowed=%v issueQueries=%v: RunPipeline: %v", reclaimable, borrowed, issueQueries, runErr)
						}
					})
				}
			}
		}
	})
}

func TestPipelineReclaimablePoolShrinksTypedPluginCheckersAndUnblocksBudget(t *testing.T) {
	pinStandardTestMemoryBudget(t)
	previous := runtime.GOMAXPROCS(8)
	t.Cleanup(func() { runtime.GOMAXPROCS(previous) })

	// Paired with TestPipelineTypedPluginDowngradesShardsWhileKeepingProgramAndMemoryBudget:
	// - Load 0 has 800 real files with a 4-checker reclaimable pool:
	//   4-checker weight = 150 + 800 + 240 = 1,190;
	//   1-checker post-native weight = 150 + 800 = 950.
	// - Load 1 has 300 real files with 4 checkers: weight = 150 + 300 + 240 = 690.
	// While Load 0 is in native lint (1,190 + 690 = 1,880 > 1,650), Load 1 stays
	// blocked. Once Load 0 enters typed plugin IPC, shrinking its reclaimable pool
	// to 1 anchor checker drops its resident weight to 950 (950 + 690 = 1,640 <= 1,650),
	// immediately admitting Load 1 and reclaiming the 3 non-anchor checkers via GC.
	nativeEntered := make(chan struct{})
	markNativeEntered := sync.OnceFunc(func() { close(nativeEntered) })
	releaseNative := make(chan struct{})
	unblockNative := sync.OnceFunc(func() { close(releaseNative) })
	pluginEntered := make(chan struct{})
	releasePlugin := make(chan struct{})
	unblockPlugin := sync.OnceFunc(func() { close(releasePlugin) })
	siblingAcquired := make(chan struct{}, 1)
	siblingNativeDone := make(chan struct{})
	finished := make(chan struct{})
	t.Cleanup(func() {
		unblockNative()
		unblockPlugin()
		joinProgramAdmissionTestWorker(t, finished)
	})

	var checkerMu sync.Mutex
	var weakCheckers []weak.Pointer[checker.Checker]

	firstRoot := "/reclaimable-pipeline-load0"
	firstOverlay := make(map[string]string, 800)
	firstNames := make([]string, 0, 800)
	for i := range 800 {
		name := tspath.ResolvePath(firstRoot, fmt.Sprintf("mod_%03d.ts", i))
		firstNames = append(firstNames, name)
		firstOverlay[name] = fmt.Sprintf("export const v%d: number = %d;\n", i, i)
	}
	secondFiles := make(map[string]string, 300)
	secondFiles["sibling.ts"] = "export const sibling = 2;\n"
	for i := 1; i < 300; i++ {
		secondFiles[fmt.Sprintf("sib_%03d.ts", i)] = "export const s = 2;\n"
	}

	loads := []GenerationLoad{
		{
			TargetCount:   800,
			RootFileCount: 800,
			CheckerCount:  4,
			Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
				fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), firstOverlay)
				host := hostfs.CreateCompilerHost(firstRoot, fsys)
				fourCheckers := 4
				cfg := testLinterParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue, Checkers: &fourCheckers}, firstNames, host)
				cp, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
					false,
					cfg,
					host,
					false,
					checkerpool.NewReclaimableCheckerPoolFactory(len(firstNames), firstNames),
				)
				if err != nil {
					return Generation{}, nil, err
				}
				prog := program.NewOwnedFromCompilers([]*compiler.Program{cp})[0]
				seen := make(map[*checker.Checker]struct{})
				recordChecker := func(rc rule.RuleContext) {
					if rc.TypeChecker == nil {
						return
					}
					checkerMu.Lock()
					if _, dup := seen[rc.TypeChecker]; !dup {
						seen[rc.TypeChecker] = struct{}{}
						weakCheckers = append(weakCheckers, weak.Make(rc.TypeChecker))
					}
					checkerMu.Unlock()
				}
				return Generation{
					Native: NativeGeneration{
						Programs:         []*program.Program{prog},
						TargetsByProgram: [][]string{firstNames},
						RulesForFile: func(sf *ast.SourceFile) []rule.ConfiguredRule {
							if sf.FileName().AsString() == firstNames[0] {
								return []rule.ConfiguredRule{
									{
										Name:             "native/typed",
										RequiresTypeInfo: true,
										Run: func(rc rule.RuleContext) rule.RuleListeners {
											recordChecker(rc)
											markNativeEntered()
											<-releaseNative
											return nil
										},
									},
									{Name: "plugin/typed", IsEslintPluginRule: true, Severity: rule.SeverityError},
								}
							}
							return []rule.ConfiguredRule{{
								Name:             "native/typed",
								RequiresTypeInfo: true,
								Run: func(rc rule.RuleContext) rule.RuleListeners {
									recordChecker(rc)
									return nil
								},
							}}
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
				siblingAcquired <- struct{}{}
				cp, paths := createInMemoryCompilerProgram(t, secondFiles)
				return Generation{
					Native: NativeGeneration{
						Programs:         wrapTestPrograms(cp),
						TargetsByProgram: [][]string{{paths["sibling.ts"]}},
						RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
							return []rule.ConfiguredRule{{
								Name: "native/sibling",
								Run: func(rule.RuleContext) rule.RuleListeners {
									close(siblingNativeDone)
									return nil
								},
							}}
						},
					},
					Target: TargetProjection{
						ReadText: func(_ string, source ast.SourceFileLike) (string, error) { return source.Text(), nil },
					},
				}, nil, nil
			},
		},
	}

	var pluginQueryErr error
	done := make(chan error, 1)
	go func() {
		defer close(finished)
		_, err := RunPipeline(
			context.Background(),
			NewLintRequest(
				pipelinePlanProvider{plan: GenerationPlan{Loads: loads}},
				ObservationPolicy{ProgramExecution: ProgramComplete},
				EslintPluginDispatchFunc(func(ctx context.Context, request EslintPluginLintRequest) (*EslintPluginLintResult, error) {
					if len(request.Files) == 0 {
						return &EslintPluginLintResult{}, nil
					}
					ts := request.Files[0].TypeServices
					if ts == nil {
						pluginQueryErr = errors.New("missing TypeServices on dispatched file")
					} else if _, qErr := QueryEslintPluginTypes(ctx, EslintPluginTypeRequest{
						Session:    ts.Session,
						Generation: ts.Binding.Generation,
						Open:       true,
					}); qErr != nil {
						pluginQueryErr = qErr
					}
					close(pluginEntered)
					<-releasePlugin
					return &EslintPluginLintResult{Results: []EslintPluginFileResult{{FilePath: request.Files[0].Path}}}, nil
				}),
			),
		)
		done <- err
	}()

	select {
	case <-nativeEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("Load 0 did not enter native lint")
	}
	select {
	case <-siblingAcquired:
		t.Fatal("Load 1 bypassed 1,650 memory budget while Load 0 held 4-checker weight (1,190 + 690 = 1,880)")
	case <-time.After(30 * time.Millisecond):
	}
	unblockNative()

	select {
	case <-pluginEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("Load 0 did not enter typed plugin dispatch")
	}
	if pluginQueryErr != nil {
		t.Fatalf("QueryEslintPluginTypes after checker shrink: %v", pluginQueryErr)
	}
	select {
	case <-siblingNativeDone:
	case <-time.After(5 * time.Second):
		t.Fatal("Load 1 did not run within 1,650 budget after Load 0 shrunk from 4 checkers to 1 anchor checker")
	}

	deadline := time.Now().Add(5 * time.Second)
	for {
		checkerMu.Lock()
		totalCheckers := len(weakCheckers)
		liveCheckers := 0
		for _, wp := range weakCheckers {
			if wp.Value() != nil {
				liveCheckers++
			}
		}
		checkerMu.Unlock()
		if totalCheckers < 2 {
			t.Fatalf("expected >= 2 checkers during Load 0 native lint, got %d", totalCheckers)
		}
		if liveCheckers == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected 1 retained anchor checker during typed plugin IPC, got %d live of %d", liveCheckers, totalCheckers)
		}
		runtime.GC()
		runtime.Gosched()
	}

	unblockPlugin()
	if err := <-done; err != nil {
		t.Fatalf("RunPipeline: %v", err)
	}
}

func TestPipelineSingleLoadReclaimablePoolShrinksCheckersBeforeTypedPlugin(t *testing.T) {
	previous := runtime.GOMAXPROCS(8)
	t.Cleanup(func() { runtime.GOMAXPROCS(previous) })

	pluginEntered := make(chan struct{})
	releasePlugin := make(chan struct{})
	unblockPlugin := sync.OnceFunc(func() { close(releasePlugin) })
	finished := make(chan struct{})
	t.Cleanup(func() {
		unblockPlugin()
		joinProgramAdmissionTestWorker(t, finished)
	})

	var checkerMu sync.Mutex
	var weakCheckers []weak.Pointer[checker.Checker]

	root := "/single-load-reclaimable-test"
	overlay := make(map[string]string, 64)
	names := make([]string, 0, 64)
	for i := range 64 {
		name := tspath.ResolvePath(root, fmt.Sprintf("f_%02d.ts", i))
		names = append(names, name)
		overlay[name] = fmt.Sprintf("export const x%d: number = %d;\n", i, i)
	}

	loads := []GenerationLoad{{
		TargetCount:   len(names),
		RootFileCount: len(names),
		CheckerCount:  4,
		Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
			fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), overlay)
			host := hostfs.CreateCompilerHost(root, fsys)
			fourCheckers := 4
			cfg := testLinterParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue, Checkers: &fourCheckers}, names, host)
			cp, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
				false,
				cfg,
				host,
				false,
				checkerpool.NewReclaimableCheckerPoolFactory(len(names), names),
			)
			if err != nil {
				return Generation{}, nil, err
			}
			prog := program.NewOwnedFromCompilers([]*compiler.Program{cp})[0]
			seen := make(map[*checker.Checker]struct{})
			return Generation{
				Native: NativeGeneration{
					Programs:         []*program.Program{prog},
					TargetsByProgram: [][]string{names},
					RulesForFile: func(sf *ast.SourceFile) []rule.ConfiguredRule {
						rules := []rule.ConfiguredRule{{
							Name:             "native/typed",
							RequiresTypeInfo: true,
							Run: func(rc rule.RuleContext) rule.RuleListeners {
								if rc.TypeChecker != nil {
									checkerMu.Lock()
									if _, dup := seen[rc.TypeChecker]; !dup {
										seen[rc.TypeChecker] = struct{}{}
										weakCheckers = append(weakCheckers, weak.Make(rc.TypeChecker))
									}
									checkerMu.Unlock()
								}
								return nil
							},
						}}
						if sf.FileName().AsString() == names[len(names)-1] {
							rules = append(rules, rule.ConfiguredRule{
								Name:               "plugin/typed",
								IsEslintPluginRule: true,
								Severity:           rule.SeverityError,
							})
						}
						return rules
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
	}}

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
					close(pluginEntered)
					<-releasePlugin
					return &EslintPluginLintResult{Results: []EslintPluginFileResult{{FilePath: request.Files[0].Path}}}, nil
				}),
			),
		)
		done <- err
	}()

	select {
	case <-pluginEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("single-load typed plugin did not enter dispatch")
	}

	deadline := time.Now().Add(5 * time.Second)
	for {
		checkerMu.Lock()
		total := len(weakCheckers)
		live := 0
		for _, wp := range weakCheckers {
			if wp.Value() != nil {
				live++
			}
		}
		checkerMu.Unlock()
		if total != 4 {
			t.Fatalf("expected 4 checkers during native lint, got %d", total)
		}
		if live == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("single-load observation retained %d of %d checkers during typed plugin IPC, want 1", live, total)
		}
		runtime.GC()
		runtime.Gosched()
	}

	unblockPlugin()
	if err := <-done; err != nil {
		t.Fatalf("RunPipeline: %v", err)
	}
}

func TestPipelineReclaimablePoolSharedASTsPreserveExactTypedPluginReservation(t *testing.T) {
	pinStandardTestMemoryBudget(t)
	previous := runtime.GOMAXPROCS(8)
	t.Cleanup(func() { runtime.GOMAXPROCS(previous) })

	sharedRoot := tspath.NormalizePath(t.TempDir())
	peerDir := tspath.NormalizePath(t.TempDir())
	waitDir := tspath.NormalizePath(t.TempDir())
	cpPeer, peerPaths, err := createInMemoryCompilerProgramAt(peerDir, map[string]string{"peer.ts": "export const p = 1;"}, nil)
	if err != nil {
		t.Fatalf("cpPeer: %v", err)
	}
	cpWait, waitPaths, err := createInMemoryCompilerProgramAt(waitDir, map[string]string{"wait.ts": "export const w = 1;"}, nil)
	if err != nil {
		t.Fatalf("cpWait: %v", err)
	}

	const sharedCount = 600
	overlay := make(map[string]string, sharedCount)
	roots := make([]string, 0, sharedCount)
	for i := range sharedCount {
		full := tspath.ResolvePath(sharedRoot, fmt.Sprintf("shared_%03d.ts", i))
		overlay[full] = "export const sharedVal: number = 1;\n"
		roots = append(roots, full)
	}

	buildSharedOneChecker := func(parseCache *projectfs.ParseCache) (*program.Program, error) {
		fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), overlay)
		host := projectfs.WithParseCache(hostfs.CreateCompilerHost(sharedRoot, fsys), parseCache)
		cfg := testLinterParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue}, roots, host)
		cp, poolErr := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
			false,
			cfg,
			host,
			false,
			checkerpool.NewReclaimableCheckerPoolFactory(1, roots[:1]),
		)
		if poolErr != nil {
			return nil, poolErr
		}
		return program.NewOwnedFromCompilers([]*compiler.Program{cp})[0], nil
	}

	// Two 1-checker reclaimable Programs sharing 600 syntax trees:
	// - Solo weight each: 150 + 600 = 750.
	// - Shared pool: (7 * 600) / 8 = 525; private each: 750 - 525 = 225.
	// - Exact combined charge: 525 + 225 + 225 = 975 (NOT 1,500).
	// Verify exact 975-unit post-native reservation at both boundaries against 1,650:
	// - waitingRoots=525 (weight 675: 975 + 675 = 1,650 <= 1,650) admits immediately!
	// - waitingRoots=526 (weight 676: 975 + 676 = 1,651 > 1,650) blocks until P0 closes!
	t.Run("admits 675-unit waiting project at exact 975-unit shared charge", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			parseCache := projectfs.NewWeakParseCache()
			p0Native := make(chan struct{})
			markP0Native := sync.OnceFunc(func() { close(p0Native) })
			p1Native := make(chan struct{})
			markP1Native := sync.OnceFunc(func() { close(p1Native) })
			peerNative := make(chan struct{})
			markPeerNative := sync.OnceFunc(func() { close(peerNative) })
			p0Plugin := make(chan struct{})
			p1Plugin := make(chan struct{})

			releaseP0Native := make(chan struct{})
			unblockP0Native := sync.OnceFunc(func() { close(releaseP0Native) })
			defer unblockP0Native()
			releaseP1Native := make(chan struct{})
			unblockP1Native := sync.OnceFunc(func() { close(releaseP1Native) })
			defer unblockP1Native()
			releasePeerNative := make(chan struct{})
			unblockPeerNative := sync.OnceFunc(func() { close(releasePeerNative) })
			defer unblockPeerNative()
			releasePlugins := make(chan struct{})
			unblockPlugins := sync.OnceFunc(func() { close(releasePlugins) })
			defer unblockPlugins()

			waitingAcquired := make(chan struct{}, 1)
			loads := []GenerationLoad{
				{
					TargetCount:   1,
					RootFileCount: sharedCount,
					CheckerCount:  1,
					Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
						prog, pErr := buildSharedOneChecker(parseCache)
						if pErr != nil {
							return Generation{}, nil, pErr
						}
						return Generation{
							Native: NativeGeneration{
								Programs:         []*program.Program{prog},
								TargetsByProgram: [][]string{roots[:1]},
								RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
									return []rule.ConfiguredRule{
										{Name: "native/p0", Run: func(rule.RuleContext) rule.RuleListeners {
											markP0Native()
											<-releaseP0Native
											return nil
										}},
										{Name: "plugin/p0", IsEslintPluginRule: true, Severity: rule.SeverityError},
									}
								},
							},
							Plugin: &PluginGeneration{ConfigForFile: func(string) EslintPluginFileConfig {
								return EslintPluginFileConfig{TypeServices: true, ConfigKey: "p0"}
							}},
							Target: TargetProjection{
								ReadText: func(_ string, source ast.SourceFileLike) (string, error) { return source.Text(), nil },
							},
						}, nil, nil
					},
				},
				{
					TargetCount:   1,
					RootFileCount: sharedCount,
					CheckerCount:  1,
					Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
						prog, pErr := buildSharedOneChecker(parseCache)
						if pErr != nil {
							return Generation{}, nil, pErr
						}
						return Generation{
							Native: NativeGeneration{
								Programs:         []*program.Program{prog},
								TargetsByProgram: [][]string{roots[:1]},
								RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
									return []rule.ConfiguredRule{
										{Name: "native/p1", Run: func(rule.RuleContext) rule.RuleListeners {
											markP1Native()
											<-releaseP1Native
											return nil
										}},
										{Name: "plugin/p1", IsEslintPluginRule: true, Severity: rule.SeverityError},
									}
								},
							},
							Plugin: &PluginGeneration{ConfigForFile: func(string) EslintPluginFileConfig {
								return EslintPluginFileConfig{TypeServices: true, ConfigKey: "p1"}
							}},
							Target: TargetProjection{
								ReadText: func(_ string, source ast.SourceFileLike) (string, error) { return source.Text(), nil },
							},
						}, nil, nil
					},
				},
				{
					// Weight = 150 + 525 = 675 (975 + 675 = 1,650 <= 1,650 holds Waiting queued during native).
					TargetCount:   1,
					RootFileCount: 525,
					CheckerCount:  1,
					Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
						return Generation{
							Native: NativeGeneration{
								Programs:         wrapTestPrograms(cpPeer),
								TargetsByProgram: [][]string{{peerPaths["peer.ts"]}},
								RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
									return []rule.ConfiguredRule{{Name: "native/peer", Run: func(rule.RuleContext) rule.RuleListeners {
										markPeerNative()
										<-releasePeerNative
										return nil
									}}}
								},
							},
							Target: TargetProjection{
								ReadText: func(_ string, source ast.SourceFileLike) (string, error) { return source.Text(), nil },
							},
						}, nil, nil
					},
				},
				{
					// Weight = 150 + 525 = 675 (fits at 975 + 675 = 1,650; blocked if overcounted to 1,500).
					TargetCount:   1,
					RootFileCount: 525,
					CheckerCount:  1,
					Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
						waitingAcquired <- struct{}{}
						return Generation{
							Native: NativeGeneration{
								Programs:         wrapTestPrograms(cpWait),
								TargetsByProgram: [][]string{{waitPaths["wait.ts"]}},
								RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
									return []rule.ConfiguredRule{{Name: "native/wait", Run: func(rule.RuleContext) rule.RuleListeners { return nil }}}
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
				_, runErr := RunPipeline(
					context.Background(),
					NewLintRequest(
						pipelinePlanProvider{plan: GenerationPlan{Loads: loads}},
						ObservationPolicy{ProgramExecution: ProgramComplete},
						EslintPluginDispatchFunc(func(_ context.Context, req EslintPluginLintRequest) (*EslintPluginLintResult, error) {
							if len(req.Files) > 0 {
								switch req.Files[0].ConfigKey {
								case "p0":
									close(p0Plugin)
								case "p1":
									close(p1Plugin)
								}
							}
							<-releasePlugins
							return &EslintPluginLintResult{Results: []EslintPluginFileResult{{FilePath: req.Files[0].Path}}}, nil
						}),
					),
				)
				done <- runErr
			}()

			<-p0Native
			<-p1Native
			<-peerNative
			synctest.Wait()
			select {
			case <-waitingAcquired:
				t.Fatal("Waiting started while Peer held 675 units on top of 975")
			default:
			}

			unblockP0Native()
			unblockP1Native()
			<-p0Plugin
			<-p1Plugin
			synctest.Wait()

			unblockPeerNative()
			synctest.Wait()
			select {
			case <-waitingAcquired:
			default:
				t.Fatal("675-unit waiting project stayed blocked during typed plugin IPC (shared ASTs overcounted above 975)")
			}

			unblockPlugins()
			if runErr := <-done; runErr != nil {
				t.Fatalf("RunPipeline: %v", runErr)
			}
		})
	})

	t.Run("blocks 676-unit waiting project until one shared typed plugin closes", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			parseCache := projectfs.NewWeakParseCache()
			p0Plugin := make(chan struct{})
			p1Plugin := make(chan struct{})
			releaseP0Plugin := make(chan struct{})
			unblockP0Plugin := sync.OnceFunc(func() { close(releaseP0Plugin) })
			defer unblockP0Plugin()
			releaseP1Plugin := make(chan struct{})
			unblockP1Plugin := sync.OnceFunc(func() { close(releaseP1Plugin) })
			defer unblockP1Plugin()

			waitingAcquired := make(chan struct{}, 1)
			loads := []GenerationLoad{
				{
					TargetCount:   1,
					RootFileCount: sharedCount,
					CheckerCount:  1,
					Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
						prog, pErr := buildSharedOneChecker(parseCache)
						if pErr != nil {
							return Generation{}, nil, pErr
						}
						return Generation{
							Native: NativeGeneration{
								Programs:         []*program.Program{prog},
								TargetsByProgram: [][]string{roots[:1]},
								RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
									return []rule.ConfiguredRule{
										{Name: "native/p0", Run: func(rule.RuleContext) rule.RuleListeners { return nil }},
										{Name: "plugin/p0", IsEslintPluginRule: true, Severity: rule.SeverityError},
									}
								},
							},
							Plugin: &PluginGeneration{ConfigForFile: func(string) EslintPluginFileConfig {
								return EslintPluginFileConfig{TypeServices: true, ConfigKey: "p0"}
							}},
							Target: TargetProjection{
								ReadText: func(_ string, source ast.SourceFileLike) (string, error) { return source.Text(), nil },
							},
						}, nil, nil
					},
				},
				{
					TargetCount:   1,
					RootFileCount: sharedCount,
					CheckerCount:  1,
					Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
						prog, pErr := buildSharedOneChecker(parseCache)
						if pErr != nil {
							return Generation{}, nil, pErr
						}
						return Generation{
							Native: NativeGeneration{
								Programs:         []*program.Program{prog},
								TargetsByProgram: [][]string{roots[:1]},
								RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
									return []rule.ConfiguredRule{
										{Name: "native/p1", Run: func(rule.RuleContext) rule.RuleListeners { return nil }},
										{Name: "plugin/p1", IsEslintPluginRule: true, Severity: rule.SeverityError},
									}
								},
							},
							Plugin: &PluginGeneration{ConfigForFile: func(string) EslintPluginFileConfig {
								return EslintPluginFileConfig{TypeServices: true, ConfigKey: "p1"}
							}},
							Target: TargetProjection{
								ReadText: func(_ string, source ast.SourceFileLike) (string, error) { return source.Text(), nil },
							},
						}, nil, nil
					},
				},
				{
					// Weight = 150 + 526 = 676 (975 + 676 = 1,651 > 1,650 blocks; 750 + 676 = 1,426 <= 1,650 after P0 closes).
					TargetCount:   1,
					RootFileCount: 526,
					CheckerCount:  1,
					Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
						waitingAcquired <- struct{}{}
						return Generation{
							Native: NativeGeneration{
								Programs:         wrapTestPrograms(cpWait),
								TargetsByProgram: [][]string{{waitPaths["wait.ts"]}},
								RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
									return []rule.ConfiguredRule{{Name: "native/wait", Run: func(rule.RuleContext) rule.RuleListeners { return nil }}}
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
				_, runErr := RunPipeline(
					context.Background(),
					NewLintRequest(
						pipelinePlanProvider{plan: GenerationPlan{Loads: loads}},
						ObservationPolicy{ProgramExecution: ProgramComplete},
						EslintPluginDispatchFunc(func(_ context.Context, req EslintPluginLintRequest) (*EslintPluginLintResult, error) {
							if len(req.Files) > 0 {
								switch req.Files[0].ConfigKey {
								case "p0":
									close(p0Plugin)
									<-releaseP0Plugin
								case "p1":
									close(p1Plugin)
									<-releaseP1Plugin
								}
							}
							return &EslintPluginLintResult{Results: []EslintPluginFileResult{{FilePath: req.Files[0].Path}}}, nil
						}),
					),
				)
				done <- runErr
			}()

			<-p0Plugin
			<-p1Plugin
			synctest.Wait()
			select {
			case <-waitingAcquired:
				t.Fatal("676-unit waiting project bypassed 975-unit shared typed-plugin reservation (975 + 676 = 1,651 > 1,650)")
			default:
			}

			unblockP0Plugin()
			synctest.Wait()
			select {
			case <-waitingAcquired:
			default:
				t.Fatal("676-unit waiting project did not start after P0 closed leaving P1 at 750 units")
			}

			unblockP1Plugin()
			if runErr := <-done; runErr != nil {
				t.Fatalf("RunPipeline: %v", runErr)
			}
		})
	})
}

func testLinterParsedCommandLine(options *core.CompilerOptions, fileNames []string, host compiler.CompilerHost) *tsoptions.ParsedCommandLine {
	cwd := hostfs.HostCurrentDirectory(host)
	rooted := make([]tspath.RootedFilePath, len(fileNames))
	for i, name := range fileNames {
		rooted[i] = tspath.ToRootedFilePath(name, cwd)
	}
	return tsoptions.NewParsedCommandLine(options, rooted, nil, cwd, host.FS().CaseSensitivity())
}

func TestRunLinterFullProgramPoolDistributesNativeRulesAcrossAllCheckers(t *testing.T) {
	const root = "/full-program-native-checker-distribution"
	for _, tc := range []struct {
		name               string
		skipLibCheck       bool
		noCheckFirst       bool
		wantTypeCheckCount int
	}{
		{
			name:               "default library checks enabled",
			skipLibCheck:       false,
			noCheckFirst:       false,
			wantTypeCheckCount: 5,
		},
		{
			name:               "skipLibCheck with ts-nocheck on first 63 files",
			skipLibCheck:       true,
			noCheckFirst:       true,
			wantTypeCheckCount: 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entries := make(map[string]string, 64)
			names := make([]string, 0, 64)
			for i := range 64 {
				name := tspath.ResolvePath(root, fmt.Sprintf("mod_%02d.ts", i))
				var src string
				if i == 63 || (!tc.noCheckFirst && i%16 == 0) {
					src = fmt.Sprintf("export const value%02d: number = \"%02d\";\n", i, i)
				} else {
					src = fmt.Sprintf("export const value%02d: number = %d;\n", i, 1000+i)
				}
				if tc.noCheckFirst && i != 63 {
					src = "// @ts-nocheck\n" + src
				}
				entries[name] = src
				names = append(names, name)
			}

			runCase := func(useFullProgramPool bool) (groups []int, diags []string, linted int, configured int) {
				fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), entries)
				host := hostfs.CreateCompilerHost(root, fsys)
				fourCheckers := 4
				opts := &core.CompilerOptions{
					Strict:   core.TSTrue,
					Module:   core.ModuleKindESNext,
					Target:   core.ScriptTargetES2022,
					Checkers: &fourCheckers,
				}
				if tc.skipLibCheck {
					opts.SkipLibCheck = core.TSTrue
				}
				cfg := testLinterParsedCommandLine(opts, names, host)
				var factory func(*compiler.Program) compiler.CheckerPool
				if useFullProgramPool {
					factory = checkerpool.NewFullProgramReclaimableCheckerPoolFactory(len(names))
				}
				raw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(false, cfg, host, false, factory)
				if err != nil {
					t.Fatalf("CreateProgramFromParsedConfigLenientWithCheckerPool: %v", err)
				}
				prog := program.NewOwnedFromCompilers([]*compiler.Program{raw})[0]
				if useFullProgramPool {
					prog.ConfigureReclaimableTargets(len(names), names)
					configured = prog.ConfiguredCheckerCount()
				}

				var mu sync.Mutex
				counts := make(map[*checker.Checker]int, 4)
				seenCheckerByFile := make(map[*ast.SourceFile]*checker.Checker, len(names))
				ruleList := []rule.ConfiguredRule{{
					Name:             "native/typed-probe",
					RequiresTypeInfo: true,
					Severity:         rule.SeverityError,
					Run: func(rc rule.RuleContext) rule.RuleListeners {
						mu.Lock()
						counts[rc.TypeChecker]++
						seenCheckerByFile[rc.SourceFile] = rc.TypeChecker
						mu.Unlock()
						return rule.RuleListeners{
							ast.KindVariableDeclaration: func(node *ast.Node) {
								if rc.TypeChecker == nil {
									t.Errorf("missing TypeChecker for %q", rc.SourceFile.FileName())
									return
								}
								decl := node.AsVariableDeclaration()
								if decl == nil || decl.Initializer == nil {
									return
								}
								if ty := rc.TypeChecker.GetTypeAtLocation(decl.Initializer); ty != nil {
									rc.ReportNode(node, rule.RuleMessage{
										Id:          "probe",
										Description: rc.TypeChecker.TypeToString(ty),
									})
								}
							},
						}
					},
				}}
				plan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
					Programs:         []*program.Program{prog},
					TargetsByProgram: [][]string{names},
					GetRulesForFile:  func(_ *ast.SourceFile) []rule.ConfiguredRule { return ruleList },
				})

				var diagMu sync.Mutex
				var collected []string
				res, err := RunLinter(RunLinterOptions{
					TypeCheck: true,
					LintPlan:  plan,
					Consumer: rule.DiagnosticConsumer{
						Report: func(d rule.RuleDiagnostic) {
							diagMu.Lock()
							collected = append(collected, fmt.Sprintf(
								"%d|%s|%s|%d:%d|%s|%s",
								d.Origin, d.FilePath, d.RuleName, d.Range.Pos(), d.Range.End(), d.Message.Id, d.Message.Description,
							))
							diagMu.Unlock()
						},
					},
				})
				if err != nil {
					t.Fatalf("RunLinter: %v", err)
				}
				slices.Sort(collected)

				if useFullProgramPool {
					ctx := t.Context()
					for sf, lintChecker := range seenCheckerByFile {
						poolChecker, release := prog.TypeCheckerForFile(ctx, sf)
						release()
						if poolChecker != lintChecker {
							t.Fatalf("checker assignment for %q changed between type-check and native lint", sf.FileName())
						}
					}
				}

				total := 0
				for c, n := range counts {
					if c == nil {
						t.Fatal("native rule received nil TypeChecker")
					}
					groups = append(groups, n)
					total += n
				}
				if total != len(names) {
					t.Fatalf("got %d native rule invocations, want %d", total, len(names))
				}
				slices.Sort(groups)
				return groups, collected, int(res.LintedFileCount), configured
			}

			baseGroups, baseDiags, baseLinted, _ := runCase(false)
			fullGroups, fullDiags, fullLinted, configured := runCase(true)
			t.Logf("baseline groups=%v full-program configured=%d groups=%v linted=%d diags=%d",
				baseGroups, configured, fullGroups, fullLinted, len(fullDiags))

			if configured != 4 {
				t.Fatalf("ConfiguredCheckerCount = %d, want 4", configured)
			}
			if fullLinted != 64 || baseLinted != 64 {
				t.Fatalf("LintedFileCount full=%d base=%d, want 64", fullLinted, baseLinted)
			}
			if !slices.Equal(fullGroups, []int{16, 16, 16, 16}) {
				t.Fatalf("full-program native rule calls per checker = %v, want [16 16 16 16]", fullGroups)
			}
			if !slices.Equal(fullDiags, baseDiags) {
				t.Fatalf("diagnostics mismatch between full-program pool (%d) and baseline (%d)", len(fullDiags), len(baseDiags))
			}
			wantTotalDiags := 64 + tc.wantTypeCheckCount
			if len(fullDiags) != wantTotalDiags {
				t.Fatalf("got %d total diagnostics (64 native + %d type-check), want %d", len(fullDiags), len(fullDiags)-64, wantTotalDiags)
			}
		})
	}

	t.Run("skewed target sizes balance identically across root orders", func(t *testing.T) {
		const skewRoot = "/full-program-skewed-targets"
		entries := make(map[string]string, 64)
		baseNames := make([]string, 0, 64)
		for i := range 64 {
			name := tspath.ResolvePath(skewRoot, fmt.Sprintf("mod_%02d.ts", i))
			src := "export const value = 1;\n"
			if i == 63 {
				var b strings.Builder
				for j := range 256 {
					fmt.Fprintf(&b, "export const value%d = %d;\n", j, j)
				}
				src = b.String()
			}
			entries[name] = src
			baseNames = append(baseNames, name)
		}

		for _, order := range []string{"large-first", "large-last"} {
			t.Run(order, func(t *testing.T) {
				roots := slices.Clone(baseNames)
				if order == "large-first" {
					slices.Reverse(roots)
				}
				fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), entries)
				host := hostfs.CreateCompilerHost(skewRoot, fsys)
				fourCheckers := 4
				opts := &core.CompilerOptions{
					Strict:       core.TSTrue,
					Module:       core.ModuleKindESNext,
					Target:       core.ScriptTargetES2022,
					SkipLibCheck: core.TSTrue,
					Checkers:     &fourCheckers,
				}
				cfg := testLinterParsedCommandLine(opts, roots, host)
				raw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
					false,
					cfg,
					host,
					false,
					checkerpool.NewFullProgramReclaimableCheckerPoolFactory(len(roots)),
				)
				if err != nil {
					t.Fatalf("CreateProgramFromParsedConfigLenientWithCheckerPool: %v", err)
				}
				prog := program.NewOwnedFromCompilers([]*compiler.Program{raw})[0]
				prog.ConfigureReclaimableTargets(len(roots), roots)
				if got := prog.ConfiguredCheckerCount(); got != 4 {
					t.Fatalf("ConfiguredCheckerCount = %d, want 4", got)
				}

				var mu sync.Mutex
				fileCounts := make(map[*checker.Checker]int, 4)
				queryCounts := make(map[*checker.Checker]int, 4)
				ruleList := []rule.ConfiguredRule{{
					Name:             "native/skew-probe",
					RequiresTypeInfo: true,
					Severity:         rule.SeverityError,
					Run: func(rc rule.RuleContext) rule.RuleListeners {
						c := rc.TypeChecker
						mu.Lock()
						fileCounts[c]++
						mu.Unlock()
						return rule.RuleListeners{
							ast.KindVariableDeclaration: func(n *ast.Node) {
								if c.GetTypeAtLocation(n.AsVariableDeclaration().Initializer) == nil {
									t.Errorf("missing type for %q", rc.SourceFile.FileName())
								}
								mu.Lock()
								queryCounts[c]++
								mu.Unlock()
							},
						}
					},
				}}
				plan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
					Programs:         []*program.Program{prog},
					TargetsByProgram: [][]string{roots},
					GetRulesForFile:  func(_ *ast.SourceFile) []rule.ConfiguredRule { return ruleList },
				})

				var diags atomic.Int32
				res, err := RunLinter(RunLinterOptions{
					TypeCheck: true,
					LintPlan:  plan,
					Consumer: rule.DiagnosticConsumer{
						Report: func(rule.RuleDiagnostic) { diags.Add(1) },
					},
				})
				if err != nil {
					t.Fatalf("RunLinter: %v", err)
				}
				if res.LintedFileCount != 64 {
					t.Fatalf("LintedFileCount = %d, want 64", res.LintedFileCount)
				}
				if got := diags.Load(); got != 0 {
					t.Fatalf("unexpected diagnostics = %d, want 0", got)
				}

				counts := make([]int, 0, len(fileCounts))
				queries := make([]int, 0, len(queryCounts))
				for c, n := range fileCounts {
					counts = append(counts, n)
					queries = append(queries, queryCounts[c])
				}
				slices.Sort(counts)
				slices.Sort(queries)
				if !slices.Equal(counts, []int{1, 21, 21, 21}) {
					t.Fatalf("%s per-checker file counts = %v, want [1 21 21 21]", order, counts)
				}
				if !slices.Equal(queries, []int{21, 21, 21, 256}) {
					t.Fatalf("%s per-checker type queries = %v, want [21 21 21 256]", order, queries)
				}
			})
		}
	})
}

func TestPipelineExternalDTSWeightPricingAndSharedDeduplication(t *testing.T) {
	pinStandardTestMemoryBudget(t)
	previous := runtime.GOMAXPROCS(8)
	t.Cleanup(func() { runtime.GOMAXPROCS(previous) })

	t.Run("external node_modules d.ts uses fractional weight without falsely serializing siblings while bounding overload", func(t *testing.T) {
		const extCount = 1400
		extRoot := "/external-dts-overload"
		extFiles := make(map[string]string, extCount+3)
		var imports strings.Builder
		for i := range extCount {
			rel := fmt.Sprintf("node_modules/ext-pkg/m_%04d.d.ts", i)
			extFiles[tspath.ResolvePath(extRoot, rel)] = fmt.Sprintf("export declare const e%d: number;\n", i)
			fmt.Fprintf(&imports, "import { e%d } from 'ext-pkg/m_%04d';\n", i, i)
		}
		extFiles[tspath.ResolvePath(extRoot, "node_modules/ext-pkg/package.json")] = `{"name":"ext-pkg","version":"1.0.0"}`
		entryPath := tspath.ResolvePath(extRoot, "entry.ts")
		extFiles[entryPath] = imports.String() + "export const ok = 1;\n"

		fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), extFiles)
		host := hostfs.CreateCompilerHost(extRoot, fsys)
		fourCheckers := 4
		cfg := testLinterParsedCommandLine(&core.CompilerOptions{
			Module:           core.ModuleKindESNext,
			ModuleResolution: core.ModuleResolutionKindBundler,
			NoLib:            core.TSTrue,
			Checkers:         &fourCheckers,
		}, []string{entryPath}, host)
		cpExt, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(false, cfg, host, false, nil)
		if err != nil {
			t.Fatalf("CreateProgram ext: %v", err)
		}
		extProg := program.NewOwnedFromCompilers([]*compiler.Program{cpExt})[0]
		if got := len(extProg.FirstPartySourceFiles()); got != 1 {
			t.Fatalf("FirstPartySourceFiles = %d, want 1", got)
		}
		if got := len(extProg.NonDefaultLibrarySourceFiles()); got != extCount+1 {
			t.Fatalf("NonDefaultLibrarySourceFiles = %d, want %d", got, extCount+1)
		}
		// 1 first-party .ts (8 eighths) + 1,400 tiny .d.ts stubs (1 eighth each) = 1,408 eighths = 176 units.
		if got := program.WeightedSourceFileUnits(extProg); got != 176 {
			t.Fatalf("WeightedSourceFileUnits = %d, want 176", got)
		}

		sibCP, sibPaths := createInMemoryCompilerProgram(t, map[string]string{"sib.ts": "export const s = 1;\n"})

		extEntered := make(chan struct{})
		releaseExt := make(chan struct{})
		unblockExt := sync.OnceFunc(func() { close(releaseExt) })
		fitSibEntered := make(chan struct{}, 1)
		blockedSibAcquired := make(chan struct{}, 1)
		finished := make(chan struct{})
		t.Cleanup(func() {
			unblockExt()
			joinProgramAdmissionTestWorker(t, finished)
		})

		// Load 0 starts first under LPT (pre-load weight 150+1050+240=1,440) and
		// reconciles post-Acquire to 150 + 176 + 240 = 566 units (instead of 1,791
		// under 1:1 pricing):
		// - Load 1 (weight 150+935=1,085; 566+1,085=1,651 > 1,650) stays blocked
		//   until Load 0 closes, proving external .d.ts weight is still enforced.
		// - Load 2 (weight 150+934=1,084; 566+1,084=1,650 <= 1,650) backfills
		//   concurrently while Load 0 is still held, proving 1,400 tiny .d.ts stubs
		//   do not monopolize the 1,650 budget.
		loads := []GenerationLoad{
			{
				TargetCount:   1,
				RootFileCount: 1050,
				CheckerCount:  4,
				ThinRoot:      false,
				Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					return Generation{
						Native: NativeGeneration{
							Programs:         []*program.Program{extProg},
							TargetsByProgram: [][]string{{entryPath}},
							RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
								return []rule.ConfiguredRule{{
									Name: "native/ext-hold",
									Run: func(rule.RuleContext) rule.RuleListeners {
										close(extEntered)
										<-releaseExt
										return nil
									},
								}}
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
				RootFileCount: 935,
				CheckerCount:  1,
				ThinRoot:      false,
				Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					blockedSibAcquired <- struct{}{}
					return Generation{
						Native: NativeGeneration{
							Programs:         wrapTestPrograms(sibCP),
							TargetsByProgram: [][]string{{sibPaths["sib.ts"]}},
							RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
								return []rule.ConfiguredRule{{Name: "native/sib-blocked", Run: func(rule.RuleContext) rule.RuleListeners { return nil }}}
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
				RootFileCount: 934,
				CheckerCount:  1,
				ThinRoot:      false,
				Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					return Generation{
						Native: NativeGeneration{
							Programs:         wrapTestPrograms(sibCP),
							TargetsByProgram: [][]string{{sibPaths["sib.ts"]}},
							RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
								return []rule.ConfiguredRule{{
									Name: "native/sib-fit",
									Run: func(rule.RuleContext) rule.RuleListeners {
										fitSibEntered <- struct{}{}
										return nil
									},
								}}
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
			_, runErr := RunPipeline(
				context.Background(),
				NewLintRequest(
					pipelinePlanProvider{plan: GenerationPlan{Loads: loads}},
					ObservationPolicy{ProgramExecution: ProgramComplete},
					nil,
				),
			)
			done <- runErr
		}()

		select {
		case <-extEntered:
		case <-time.After(5 * time.Second):
			t.Fatal("external .d.ts project did not enter native lint")
		}
		select {
		case <-fitSibEntered:
		case <-time.After(5 * time.Second):
			t.Fatal("fitting sibling (566 + 1,084 = 1,650) was falsely serialized by 1,400 tiny external .d.ts stubs")
		}
		select {
		case <-blockedSibAcquired:
			t.Fatal("1,085-unit sibling bypassed 566-unit external .d.ts project weight (566 + 1,085 = 1,651 > 1,650)")
		case <-time.After(35 * time.Millisecond):
		}
		unblockExt()
		select {
		case <-blockedSibAcquired:
		case <-time.After(5 * time.Second):
			t.Fatal("blocked sibling did not run after external .d.ts project closed")
		}
		if err := <-done; err != nil {
			t.Fatalf("RunPipeline: %v", err)
		}
	})

	t.Run("shared external d.ts ASTs deduplicate in liveASTs while bounding third project", func(t *testing.T) {
		const extCount = 960
		sharedRoot := "/shared-ext-dts"
		parseCache := projectfs.NewWeakParseCache()
		baseFiles := make(map[string]string, extCount+3)
		var imports strings.Builder
		for i := range extCount {
			rel := fmt.Sprintf("node_modules/shared-types/t_%03d.d.ts", i)
			baseFiles[tspath.ResolvePath(sharedRoot, rel)] = fmt.Sprintf("export declare const t%d: number;\n", i)
			fmt.Fprintf(&imports, "import { t%d } from 'shared-types/t_%03d';\n", i, i)
		}
		baseFiles[tspath.ResolvePath(sharedRoot, "node_modules/shared-types/package.json")] = `{"name":"shared-types","version":"1.0.0"}`
		aPath := tspath.ResolvePath(sharedRoot, "app_a.ts")
		bPath := tspath.ResolvePath(sharedRoot, "app_b.ts")
		baseFiles[aPath] = imports.String() + "export const a = 1;\n"
		baseFiles[bPath] = imports.String() + "export const b = 2;\n"

		buildApp := func(entry string) (*program.Program, error) {
			fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), baseFiles)
			host := projectfs.WithParseCache(hostfs.CreateCompilerHost(sharedRoot, fsys), parseCache)
			oneChecker := 1
			cfg := testLinterParsedCommandLine(&core.CompilerOptions{
				Module:           core.ModuleKindESNext,
				ModuleResolution: core.ModuleResolutionKindBundler,
				NoLib:            core.TSTrue,
				Checkers:         &oneChecker,
			}, []string{entry}, host)
			cp, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(false, cfg, host, false, nil)
			if err != nil {
				return nil, err
			}
			return program.NewOwnedFromCompilers([]*compiler.Program{cp})[0], nil
		}

		cCP, cPaths := createInMemoryCompilerProgram(t, map[string]string{"c.ts": "export const c = 3;\n"})
		aEntered := make(chan struct{})
		bEntered := make(chan struct{})
		releaseAB := make(chan struct{})
		unblockAB := sync.OnceFunc(func() { close(releaseAB) })
		fitCAcquired := make(chan struct{}, 1)
		blockDAcquired := make(chan struct{}, 1)
		finished := make(chan struct{})
		t.Cleanup(func() {
			unblockAB()
			joinProgramAdmissionTestWorker(t, finished)
		})

		// Solo weight each = 150 + 121 = 271 (8 + 960 = 968 eighths);
		// pool = (7*968)/64 = 105, private = 271 - 105 = 166.
		// Shared liveASTs combined = (7*(8+8+960))/64 + 166 + 166 = 106 + 332 = 438
		// (vs 542 without deduplication):
		// - FitC (RootFileCount=1062 -> weight 1,212; 438 + 1,212 = 1,650 <= 1,650)
		//   backfills concurrently alongside A & B (only possible with deduplication).
		// - BlockD (RootFileCount=1063 -> weight 1,213; 438 + 1,213 = 1,651 > 1,650)
		//   waits until A & B close.
		loads := []GenerationLoad{
			{
				TargetCount:   1,
				RootFileCount: 1250,
				CheckerCount:  1,
				Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					prog, err := buildApp(aPath)
					if err != nil {
						return Generation{}, nil, err
					}
					return Generation{
						Native: NativeGeneration{
							Programs:         []*program.Program{prog},
							TargetsByProgram: [][]string{{aPath}},
							RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
								return []rule.ConfiguredRule{{
									Name: "native/a",
									Run: func(rule.RuleContext) rule.RuleListeners {
										close(aEntered)
										<-releaseAB
										return nil
									},
								}}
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
				RootFileCount: 1100,
				CheckerCount:  1,
				Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					<-aEntered
					prog, err := buildApp(bPath)
					if err != nil {
						return Generation{}, nil, err
					}
					return Generation{
						Native: NativeGeneration{
							Programs:         []*program.Program{prog},
							TargetsByProgram: [][]string{{bPath}},
							RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
								return []rule.ConfiguredRule{{
									Name: "native/b",
									Run: func(rule.RuleContext) rule.RuleListeners {
										close(bEntered)
										<-releaseAB
										return nil
									},
								}}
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
				RootFileCount: 1063,
				CheckerCount:  1,
				Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					blockDAcquired <- struct{}{}
					return Generation{
						Native: NativeGeneration{
							Programs:         wrapTestPrograms(cCP),
							TargetsByProgram: [][]string{{cPaths["c.ts"]}},
							RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
								return []rule.ConfiguredRule{{Name: "native/d", Run: func(rule.RuleContext) rule.RuleListeners { return nil }}}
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
				RootFileCount: 1062,
				CheckerCount:  1,
				Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					fitCAcquired <- struct{}{}
					return Generation{
						Native: NativeGeneration{
							Programs:         wrapTestPrograms(cCP),
							TargetsByProgram: [][]string{{cPaths["c.ts"]}},
							RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
								return []rule.ConfiguredRule{{Name: "native/c", Run: func(rule.RuleContext) rule.RuleListeners { return nil }}}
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
			_, runErr := RunPipeline(
				context.Background(),
				NewLintRequest(
					pipelinePlanProvider{plan: GenerationPlan{Loads: loads}},
					ObservationPolicy{ProgramExecution: ProgramComplete},
					nil,
				),
			)
			done <- runErr
		}()

		select {
		case <-bEntered:
		case <-time.After(5 * time.Second):
			t.Fatal("project B did not overlap with project A despite sharing 960 external .d.ts ASTs")
		}
		select {
		case <-fitCAcquired:
		case <-time.After(5 * time.Second):
			t.Fatal("1,212-unit project C did not backfill at exact 438-unit deduplicated shared external .d.ts charge")
		}
		select {
		case <-blockDAcquired:
			t.Fatal("1,213-unit project D bypassed 438-unit shared external .d.ts weight (438 + 1,213 = 1,651 > 1,650)")
		case <-time.After(35 * time.Millisecond):
		}
		unblockAB()
		select {
		case <-blockDAcquired:
		case <-time.After(5 * time.Second):
			t.Fatal("project D did not run after A and B closed")
		}
		if err := <-done; err != nil {
			t.Fatalf("RunPipeline: %v", err)
		}
	})
}

func TestPipelinePureNativeOneShotReclaimsCompletedShardCheckerBeforeSlowShardFinishes(t *testing.T) {
	previous := runtime.GOMAXPROCS(8)
	t.Cleanup(func() { runtime.GOMAXPROCS(previous) })

	for _, allowShrink := range []bool{true, false} {
		t.Run(fmt.Sprintf("allowShrink=%t", allowShrink), func(t *testing.T) {
			root := fmt.Sprintf("/pure-native-reclaim-%t", allowShrink)
			const fileCount = 64
			overlay := make(map[string]string, fileCount)
			names := make([]string, 0, fileCount)
			for i := range fileCount {
				p := tspath.ResolvePath(root, fmt.Sprintf("f_%02d.ts", i))
				names = append(names, p)
				overlay[p] = fmt.Sprintf("export const x%d: number = %d;\n", i, i)
			}

			slowEntered := make(chan struct{})
			releaseSlow := make(chan struct{})
			unblockSlow := sync.OnceFunc(func() { close(releaseSlow) })
			finished := make(chan struct{})
			t.Cleanup(func() {
				unblockSlow()
				joinProgramAdmissionTestWorker(t, finished)
			})

			var mu sync.Mutex
			seen := make(map[*checker.Checker]weak.Pointer[checker.Checker], 4)
			var slowChecker *checker.Checker
			var doneCount atomic.Int32

			fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), overlay)
			host := hostfs.CreateCompilerHost(root, fsys)
			four := 4
			cfg := testLinterParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue, Checkers: &four}, names, host)
			cp, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
				false,
				cfg,
				host,
				false,
				checkerpool.NewRightSizedCheckerPoolFactory(len(names), names, allowShrink),
			)
			if err != nil {
				t.Fatalf("CreateProgram: %v", err)
			}
			prog := program.NewOwnedFromCompilers([]*compiler.Program{cp})[0]
			slowFile := names[0]

			gen := Generation{
				Native: NativeGeneration{
					Programs:         []*program.Program{prog},
					TargetsByProgram: [][]string{names},
					RulesForFile: func(sf *ast.SourceFile) []rule.ConfiguredRule {
						return []rule.ConfiguredRule{{
							Name:             "native/typed-shard-reclaim",
							RequiresTypeInfo: true,
							Run: func(rc rule.RuleContext) rule.RuleListeners {
								if rc.TypeChecker != nil {
									mu.Lock()
									if _, dup := seen[rc.TypeChecker]; !dup {
										seen[rc.TypeChecker] = weak.Make(rc.TypeChecker)
									}
									if rc.SourceFile.FileName().AsString() == slowFile {
										slowChecker = rc.TypeChecker
									}
									mu.Unlock()
								}
								if rc.SourceFile.FileName().AsString() == slowFile {
									close(slowEntered)
									<-releaseSlow
								}
								doneCount.Add(1)
								return nil
							},
						}}
					},
				},
				Target: TargetProjection{
					ReadText: func(_ string, source ast.SourceFileLike) (string, error) { return source.Text(), nil },
				},
			}

			done := make(chan error, 1)
			go func() {
				defer close(finished)
				_, runErr := RunPipeline(
					context.Background(),
					NewLintRequest(pipelineTestProvider(gen, nil), ObservationPolicy{ProgramExecution: ProgramComplete}, nil),
				)
				done <- runErr
			}()

			select {
			case <-slowEntered:
			case <-time.After(5 * time.Second):
				t.Fatal("slow shard did not enter native lint")
			}

			// Wait until the other 3 shards finish all 48 of their files (16 per shard).
			deadline := time.Now().Add(5 * time.Second)
			for doneCount.Load() < 48 {
				if time.Now().After(deadline) {
					t.Fatalf("expected 3 fast shards (48 files) to finish, got %d", doneCount.Load())
				}
				runtime.Gosched()
			}

			// Snapshot weak pointers and clear map keys so our test itself holds
			// no strong references to finished shards' checkers.
			mu.Lock()
			weaks := make([]weak.Pointer[checker.Checker], 0, len(seen))
			for ptr, wp := range seen {
				if ptr != slowChecker {
					weaks = append(weaks, wp)
				}
			}
			clear(seen)
			mu.Unlock()
			if len(weaks) != 3 {
				t.Fatalf("expected 3 non-slow shard checkers, got %d", len(weaks))
			}

			if allowShrink {
				gcDeadline := time.Now().Add(5 * time.Second)
				for {
					alive := 0
					for _, wp := range weaks {
						if wp.Value() != nil {
							alive++
						}
					}
					if alive == 0 {
						break
					}
					if time.Now().After(gcDeadline) {
						t.Fatalf("expected all 3 finished shards' checkers to be reclaimed while slow shard ran, got %d still live", alive)
					}
					runtime.GC()
					runtime.Gosched()
				}
			} else {
				for range 4 {
					runtime.GC()
				}
				alive := 0
				for _, wp := range weaks {
					if wp.Value() != nil {
						alive++
					}
				}
				if alive != 3 {
					t.Fatalf("allowShrink=false unexpectedly reclaimed %d of 3 finished shards' checkers", 3-alive)
				}
			}

			unblockSlow()
			if err := <-done; err != nil {
				t.Fatalf("RunPipeline: %v", err)
			}
			runtime.KeepAlive(prog)
		})
	}
}

func TestPipelineConcurrentCheckerPoolsRespectMemoryBudgetUnderAdmissionOvershoot(t *testing.T) {
	const (
		limitBytes  = 2 * gib
		budgetBytes = limitBytes / 4 // 512 MiB
	)

	type projectSpec struct {
		rootCount         int
		targetCount       int
		extDTSCount       int
		constantsPerRoot  int
		wantCheckersAt2G  int
		wantPerCheckerMiB uint64
	}

	perCheckerBytes := func(graphFiles int) uint64 {
		return uint64(32<<20) + uint64(graphFiles)*uint64(48<<10)
	}

	runCase := func(t *testing.T, slug string, gomaxprocs int, specs [2]projectSpec) {
		t.Helper()

		prevGOMAXPROCS := runtime.GOMAXPROCS(gomaxprocs)
		t.Cleanup(func() { runtime.GOMAXPROCS(prevGOMAXPROCS) })
		prevMemLimit := debug.SetMemoryLimit(int64(limitBytes))
		t.Cleanup(func() { debug.SetMemoryLimit(prevMemLimit) })
		prevHostLimit := hostMemoryLimit
		hostMemoryLimit = func() sysmem.MemoryLimit {
			return sysmem.MemoryLimit{Bytes: limitBytes, Known: true}
		}
		t.Cleanup(func() { hostMemoryLimit = prevHostLimit })

		effectiveLimit := sysmem.EffectiveMemoryLimit()
		effectiveBudget := budgetBytes
		if effectiveLimit.Known && !effectiveLimit.UnresolvedConstraint && effectiveLimit.Bytes/4 < effectiveBudget {
			effectiveBudget = effectiveLimit.Bytes / 4
		}

		var sharedMemCache checkerpool.MemoryLimitCache
		sharedMemCache.SetConcurrentPrograms(2)

		releaseShards := make(chan struct{})
		unblockShards := sync.OnceFunc(func() { close(releaseShards) })
		finished := make(chan struct{})
		t.Cleanup(func() {
			unblockShards()
			joinProgramAdmissionTestWorker(t, finished)
		})

		var (
			mu                  sync.Mutex
			distinctByProject   [2]map[*checker.Checker]struct{}
			configuredByProject [2]int
			acquiredPrograms    int
			allShardsHeld       = make(chan struct{})
			signalAllHeld       = sync.OnceFunc(func() { close(allShardsHeld) })
		)
		distinctByProject[0] = make(map[*checker.Checker]struct{})
		distinctByProject[1] = make(map[*checker.Checker]struct{})

		checkAllHeldLocked := func() {
			if acquiredPrograms != 2 || len(distinctByProject[0]) == 0 || len(distinctByProject[1]) == 0 {
				return
			}
			// Concurrent root native workers are capped at gomaxprocs, so at
			// most min(conf0+conf1, gomaxprocs) shards can hold the barrier
			// simultaneously; remaining shards run once the barrier releases.
			targetHeld := min(configuredByProject[0]+configuredByProject[1], gomaxprocs)
			if len(distinctByProject[0])+len(distinctByProject[1]) >= targetHeld {
				signalAllHeld()
			}
		}

		buildProjectLoad := func(idx int, spec projectSpec) GenerationLoad {
			totalGraphFiles := spec.rootCount + spec.extDTSCount
			if got := perCheckerBytes(totalGraphFiles) >> 20; got != spec.wantPerCheckerMiB {
				t.Fatalf("spec[%d] perCheckerMiB = %d, want %d", idx, got, spec.wantPerCheckerMiB)
			}
			projectRoot := fmt.Sprintf("/checker-budget-%s-%d", slug, idx)
			files := make(map[string]string, totalGraphFiles+1)
			// Spread external declaration imports evenly across target roots so
			// target syntax weights stay balanced rather than skewing root_00.ts.
			importsByTarget := make([]strings.Builder, max(1, spec.targetCount))
			for i := range spec.extDTSCount {
				rel := fmt.Sprintf("node_modules/ext-pkg/d_%04d.d.ts", i)
				files[tspath.ResolvePath(projectRoot, rel)] = fmt.Sprintf("export declare const d%d: number;\n", i)
				fmt.Fprintf(&importsByTarget[i%len(importsByTarget)], "import { d%d } from 'ext-pkg/d_%04d';\n", i, i)
			}
			files[tspath.ResolvePath(projectRoot, "node_modules/ext-pkg/package.json")] = `{"name":"ext-pkg","version":"1.0.0"}`
			var rootBody string
			if spec.constantsPerRoot > 0 {
				var b strings.Builder
				for j := range spec.constantsPerRoot {
					fmt.Fprintf(&b, "export const c%d: number = %d;\n", j, j)
				}
				rootBody = b.String()
			}
			roots := make([]string, 0, spec.rootCount)
			for i := range spec.rootCount {
				p := tspath.ResolvePath(projectRoot, fmt.Sprintf("root_%02d.ts", i))
				roots = append(roots, p)
				body := rootBody
				if body == "" {
					body = fmt.Sprintf("export const r%d: number = %d;\n", i, i)
				}
				if i < len(importsByTarget) && importsByTarget[i].Len() > 0 {
					files[p] = importsByTarget[i].String() + body
				} else {
					files[p] = body
				}
			}
			targets := roots[:spec.targetCount]
			plannedInitialCheckers := checkerpool.PlannedCheckerCountWithMemoryCache(
				false,
				spec.targetCount,
				spec.rootCount,
				nil,
				&sharedMemCache,
			)

			return GenerationLoad{
				TargetCount:   spec.targetCount,
				RootFileCount: spec.rootCount,
				CheckerCount:  plannedInitialCheckers,
				Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files)
					host := hostfs.CreateCompilerHost(projectRoot, fsys)
					cfg := testLinterParsedCommandLine(&core.CompilerOptions{
						Module:           core.ModuleKindESNext,
						ModuleResolution: core.ModuleResolutionKindBundler,
						NoLib:            core.TSTrue,
					}, roots, host)
					cp, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
						false,
						cfg,
						host,
						false,
						checkerpool.NewRightSizedCheckerPoolFactoryWithMemoryCache(len(targets), targets, true, &sharedMemCache),
					)
					if err != nil {
						return Generation{}, nil, err
					}
					prog := program.NewOwnedFromCompilers([]*compiler.Program{cp})[0]
					if got := len(prog.SourceFiles()); got != totalGraphFiles {
						return Generation{}, nil, fmt.Errorf("project %d SourceFiles = %d, want %d", idx, got, totalGraphFiles)
					}
					mu.Lock()
					acquiredPrograms++
					configuredByProject[idx] = prog.ConfiguredCheckerCount()
					checkAllHeldLocked()
					mu.Unlock()

					return Generation{
						Native: NativeGeneration{
							Programs:         []*program.Program{prog},
							TargetsByProgram: [][]string{targets},
							RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
								return []rule.ConfiguredRule{{
									Name:             "native/checker-budget-probe",
									RequiresTypeInfo: true,
									Run: func(rc rule.RuleContext) rule.RuleListeners {
										if rc.TypeChecker == nil {
											return nil
										}
										firstForChecker := false
										mu.Lock()
										if _, seen := distinctByProject[idx][rc.TypeChecker]; !seen {
											distinctByProject[idx][rc.TypeChecker] = struct{}{}
											firstForChecker = true
											checkAllHeldLocked()
										}
										mu.Unlock()
										if firstForChecker {
											<-releaseShards
										}
										return nil
									},
								}}
							},
						},
						Target: TargetProjection{
							ReadText: func(_ string, source ast.SourceFileLike) (string, error) { return source.Text(), nil },
						},
					}, nil, nil
				},
			}
		}

		loads := []GenerationLoad{
			buildProjectLoad(0, specs[0]),
			buildProjectLoad(1, specs[1]),
		}
		done := make(chan error, 1)
		go func() {
			defer close(finished)
			_, runErr := RunPipeline(
				context.Background(),
				NewLintRequest(
					pipelinePlanProvider{plan: GenerationPlan{Loads: loads}},
					ObservationPolicy{ProgramExecution: ProgramComplete},
					nil,
				),
			)
			done <- runErr
		}()

		select {
		case <-allShardsHeld:
		case <-time.After(5 * time.Second):
			unblockShards()
			t.Fatal("both concurrent projects did not overlap active native typed shards up to CPU budget")
		}

		mu.Lock()
		held0, held1 := len(distinctByProject[0]), len(distinctByProject[1])
		conf0, conf1 := configuredByProject[0], configuredByProject[1]
		mu.Unlock()
		if held0+held1 > gomaxprocs {
			unblockShards()
			t.Fatalf("concurrent active native shards (%d + %d) exceeded GOMAXPROCS=%d", held0, held1, gomaxprocs)
		}

		unblockShards()
		if err := <-done; err != nil {
			t.Fatalf("RunPipeline: %v", err)
		}

		mu.Lock()
		live0, live1 := len(distinctByProject[0]), len(distinctByProject[1])
		mu.Unlock()

		estimatedBytes := uint64(live0)*perCheckerBytes(specs[0].rootCount+specs[0].extDTSCount) +
			uint64(live1)*perCheckerBytes(specs[1].rootCount+specs[1].extDTSCount)
		if estimatedBytes > effectiveBudget {
			t.Fatalf("concurrent live checkers (%d + %d -> %d MiB) exceeded checker budget %d MiB",
				live0, live1, estimatedBytes>>20, effectiveBudget>>20)
		}
		if effectiveLimit.Known && !effectiveLimit.UnresolvedConstraint && effectiveLimit.Bytes == limitBytes {
			if live0 != specs[0].wantCheckersAt2G || live1 != specs[1].wantCheckersAt2G ||
				conf0 != specs[0].wantCheckersAt2G || conf1 != specs[1].wantCheckersAt2G {
				t.Fatalf("under 2 GiB / %d CPU expected (%d, %d) concurrent checkers, got live=(%d, %d) configured=(%d, %d)",
					gomaxprocs, specs[0].wantCheckersAt2G, specs[1].wantCheckersAt2G, live0, live1, conf0, conf1)
			}
		}
	}

	t.Run("equal 1024-file projects at GOMAXPROCS=6", func(t *testing.T) {
		runCase(t, "equal-6cpu", 6, [2]projectSpec{
			{rootCount: 64, targetCount: 64, extDTSCount: 960, wantCheckersAt2G: 3, wantPerCheckerMiB: 80},
			{rootCount: 64, targetCount: 64, extDTSCount: 960, wantCheckersAt2G: 3, wantPerCheckerMiB: 80},
		})
	})

	t.Run("heterogeneous project sizes at GOMAXPROCS=3", func(t *testing.T) {
		// 2 × 128 MiB + 2 × 101 MiB = 458 MiB <= 512 MiB.
		runCase(t, "heterogeneous-3cpu", 3, [2]projectSpec{
			{rootCount: 96, targetCount: 32, extDTSCount: 1952, wantCheckersAt2G: 2, wantPerCheckerMiB: 128},
			{rootCount: 48, targetCount: 48, extDTSCount: 1424, wantCheckersAt2G: 2, wantPerCheckerMiB: 101},
		})
	})

	t.Run("post-admission syntax-weight pool growth at GOMAXPROCS=4", func(t *testing.T) {
		// Pre-load estimates 3 checkers for 48 targets (3 < 4 admits both);
		// target syntax weight (510 constants/root) pushes wanted demand to 4, while
		// the conservative per-project share (256 MiB / 71 MiB = 3) caps both
		// pools at 3 -> 3 × 71 + 3 × 71 = 426 MiB <= 512 MiB.
		runCase(t, "growth-4cpu", 4, [2]projectSpec{
			{rootCount: 48, targetCount: 48, extDTSCount: 784, constantsPerRoot: 510, wantCheckersAt2G: 3, wantPerCheckerMiB: 71},
			{rootCount: 48, targetCount: 48, extDTSCount: 784, constantsPerRoot: 510, wantCheckersAt2G: 3, wantPerCheckerMiB: 71},
		})
	})

	t.Run("shared 5864 external d.ts projects with 1 checker each serialize within 512 MiB", func(t *testing.T) {
		const (
			roots        = 24
			declarations = 5864
			graphFiles   = roots + declarations
		)
		prevGOMAXPROCS := runtime.GOMAXPROCS(4)
		t.Cleanup(func() { runtime.GOMAXPROCS(prevGOMAXPROCS) })
		prevMemLimit := debug.SetMemoryLimit(int64(limitBytes))
		t.Cleanup(func() { debug.SetMemoryLimit(prevMemLimit) })
		prevHostLimit := hostMemoryLimit
		hostMemoryLimit = func() sysmem.MemoryLimit {
			return sysmem.MemoryLimit{Bytes: limitBytes, Known: true}
		}
		t.Cleanup(func() { hostMemoryLimit = prevHostLimit })

		effectiveLimit := sysmem.EffectiveMemoryLimit()
		if !effectiveLimit.Known || effectiveLimit.UnresolvedConstraint || effectiveLimit.Bytes != limitBytes {
			t.Skipf("requires an effective 2 GiB limit, got %+v", effectiveLimit)
		}

		sharedRoot := "/checker-budget-shared-5864"
		parseCache := projectfs.NewWeakParseCache()
		baseFiles := make(map[string]string, declarations+2*roots+1)
		var imports strings.Builder
		for i := range declarations {
			rel := fmt.Sprintf("node_modules/lib/d%d.d.ts", i)
			baseFiles[tspath.ResolvePath(sharedRoot, rel)] = fmt.Sprintf("export declare const d%d: number;\n", i)
			fmt.Fprintf(&imports, "import 'lib/d%d';\n", i)
		}
		baseFiles[tspath.ResolvePath(sharedRoot, "node_modules/lib/package.json")] = `{"name":"lib","version":"1.0.0"}`

		var sharedMemCache checkerpool.MemoryLimitCache
		sharedMemCache.SetConcurrentPrograms(2)
		plannedCheckers := checkerpool.PlannedCheckerCountWithMemoryCache(false, roots, roots, nil, &sharedMemCache)

		perCheckerCost := perCheckerBytes(graphFiles) // 32 MiB + 5,888 × 48 KiB = 308 MiB
		if got := perCheckerCost >> 20; got != 308 {
			t.Fatalf("perCheckerCost = %d MiB, want 308 MiB", got)
		}

		var (
			mu            sync.Mutex
			seenCheckers  = make(map[*checker.Checker]bool)
			seenSources   = make(map[*ast.SourceFile]bool)
			sharedASTs    int
			activeBytes   uint64
			peakBytes     uint64
			bothSeen      = make(chan struct{})
			closeBothSeen = sync.OnceFunc(func() { close(bothSeen) })
		)

		makeLoad := func(pkg string) GenerationLoad {
			pkgRoots := make([]string, 0, roots)
			for i := range roots {
				p := tspath.ResolvePath(sharedRoot, fmt.Sprintf("%s/src/f%d.ts", pkg, i))
				pkgRoots = append(pkgRoots, p)
				src := "export const n = 1;\n"
				if i == 0 {
					src = imports.String() + src
				}
				baseFiles[p] = src
			}
			return GenerationLoad{
				TargetCount:   roots,
				RootFileCount: roots,
				CheckerCount:  plannedCheckers,
				ThinRoot:      true,
				Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), baseFiles)
					host := projectfs.WithParseCache(hostfs.CreateCompilerHost(sharedRoot, fsys), parseCache)
					cfg := testLinterParsedCommandLine(&core.CompilerOptions{
						Module:           core.ModuleKindESNext,
						ModuleResolution: core.ModuleResolutionKindBundler,
						NoLib:            core.TSTrue,
					}, pkgRoots, host)
					cp, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
						false,
						cfg,
						host,
						false,
						checkerpool.NewRightSizedCheckerPoolFactoryWithMemoryCache(roots, pkgRoots, true, &sharedMemCache),
					)
					if err != nil {
						return Generation{}, nil, err
					}
					prog := program.NewOwnedFromCompilers([]*compiler.Program{cp})[0]
					if got := len(prog.SourceFiles()); got != graphFiles {
						return Generation{}, nil, fmt.Errorf("%s SourceFiles = %d, want %d", pkg, got, graphFiles)
					}
					if got := prog.ConfiguredCheckerCount(); got != 1 {
						return Generation{}, nil, fmt.Errorf("%s ConfiguredCheckerCount = %d, want 1", pkg, got)
					}
					mu.Lock()
					for _, sf := range prog.SourceFiles() {
						if seenSources[sf] {
							sharedASTs++
						}
						seenSources[sf] = true
					}
					mu.Unlock()
					return Generation{
						Native: NativeGeneration{
							Programs:         []*program.Program{prog},
							TargetsByProgram: [][]string{pkgRoots},
							RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
								return []rule.ConfiguredRule{{
									Name:             "native/shared-dts-checker-budget",
									RequiresTypeInfo: true,
									Run: func(rc rule.RuleContext) rule.RuleListeners {
										if rc.TypeChecker == nil {
											return nil
										}
										mu.Lock()
										if seenCheckers[rc.TypeChecker] {
											mu.Unlock()
											return nil
										}
										seenCheckers[rc.TypeChecker] = true
										activeBytes += perCheckerCost
										if activeBytes > peakBytes {
											peakBytes = activeBytes
										}
										if len(seenCheckers) == 2 {
											closeBothSeen()
										}
										mu.Unlock()
										// Hold briefly to expose any concurrent overlap if checker
										// memory reservation fails to serialize the second 308 MiB pool.
										select {
										case <-bothSeen:
										case <-time.After(60 * time.Millisecond):
										}
										mu.Lock()
										activeBytes -= perCheckerCost
										mu.Unlock()
										return nil
									},
								}}
							},
						},
						Target: TargetProjection{
							ReadText: func(_ string, source ast.SourceFileLike) (string, error) { return source.Text(), nil },
						},
					}, nil, nil
				},
			}
		}

		loads := []GenerationLoad{makeLoad("a"), makeLoad("b")}
		if _, err := RunPipeline(
			context.Background(),
			NewLintRequest(
				pipelinePlanProvider{plan: GenerationPlan{Loads: loads}},
				ObservationPolicy{ProgramExecution: ProgramComplete},
				nil,
			),
		); err != nil {
			t.Fatalf("RunPipeline: %v", err)
		}

		if sharedASTs != declarations {
			t.Fatalf("shared external .d.ts ASTs = %d, want %d", sharedASTs, declarations)
		}
		if len(seenCheckers) != 2 {
			t.Fatalf("distinct checkers observed = %d, want 2 (both projects must run)", len(seenCheckers))
		}
		if peakBytes > budgetBytes {
			t.Fatalf("peak concurrent checker estimate = %d MiB, exceeds %d MiB budget", peakBytes>>20, budgetBytes>>20)
		}
	})

	t.Run("single oversized checker project still makes forward progress", func(t *testing.T) {
		const (
			smallLimit = 512 << 20 // 512 MiB host limit -> 128 MiB checker budget
			roots      = 16
			extCount   = 2560 // 2,576 graph units -> 32 + 120.75 = 152 MiB > 128 MiB budget
			graphFiles = roots + extCount
		)
		prevGOMAXPROCS := runtime.GOMAXPROCS(4)
		t.Cleanup(func() { runtime.GOMAXPROCS(prevGOMAXPROCS) })
		prevMemLimit := debug.SetMemoryLimit(int64(smallLimit))
		t.Cleanup(func() { debug.SetMemoryLimit(prevMemLimit) })
		prevHostLimit := hostMemoryLimit
		hostMemoryLimit = func() sysmem.MemoryLimit {
			return sysmem.MemoryLimit{Bytes: smallLimit, Known: true}
		}
		t.Cleanup(func() { hostMemoryLimit = prevHostLimit })

		rootDir := "/oversized-checker-forward-progress"
		files := make(map[string]string, graphFiles+1)
		var imports strings.Builder
		for i := range extCount {
			rel := fmt.Sprintf("node_modules/ext/d%d.d.ts", i)
			files[tspath.ResolvePath(rootDir, rel)] = fmt.Sprintf("export declare const d%d: number;\n", i)
			fmt.Fprintf(&imports, "import 'ext/d%d';\n", i)
		}
		files[tspath.ResolvePath(rootDir, "node_modules/ext/package.json")] = `{"name":"ext","version":"1.0.0"}`
		rootPaths := make([]string, 0, roots)
		for i := range roots {
			p := tspath.ResolvePath(rootDir, fmt.Sprintf("f%d.ts", i))
			rootPaths = append(rootPaths, p)
			if i == 0 {
				files[p] = imports.String() + "export const x = 1;\n"
			} else {
				files[p] = "export const x = 1;\n"
			}
		}

		var ran atomic.Int32
		makeSingleLoad := func(name string) GenerationLoad {
			return GenerationLoad{
				TargetCount:   roots,
				RootFileCount: roots,
				CheckerCount:  1,
				ThinRoot:      true,
				Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files)
					host := hostfs.CreateCompilerHost(rootDir, fsys)
					cfg := testLinterParsedCommandLine(&core.CompilerOptions{
						Module:           core.ModuleKindESNext,
						ModuleResolution: core.ModuleResolutionKindBundler,
						NoLib:            core.TSTrue,
					}, rootPaths, host)
					cp, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
						false,
						cfg,
						host,
						false,
						checkerpool.NewRightSizedCheckerPoolFactory(roots, rootPaths, true),
					)
					if err != nil {
						return Generation{}, nil, err
					}
					prog := program.NewOwnedFromCompilers([]*compiler.Program{cp})[0]
					return Generation{
						Native: NativeGeneration{
							Programs:         []*program.Program{prog},
							TargetsByProgram: [][]string{rootPaths},
							RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
								return []rule.ConfiguredRule{{
									Name:             "native/oversized-" + name,
									RequiresTypeInfo: true,
									Run: func(rc rule.RuleContext) rule.RuleListeners {
										if rc.SourceFile.FileName().AsString() == rootPaths[0] && rc.TypeChecker != nil {
											ran.Add(1)
										}
										return nil
									},
								}}
							},
						},
						Target: TargetProjection{
							ReadText: func(_ string, source ast.SourceFileLike) (string, error) { return source.Text(), nil },
						},
					}, nil, nil
				},
			}
		}

		// Two loads ensure RunPipeline enters programAdmission; each load's single
		// 152 MiB checker exceeds the 128 MiB budget yet both must complete cleanly.
		loads := []GenerationLoad{makeSingleLoad("first"), makeSingleLoad("second")}
		if _, err := RunPipeline(
			context.Background(),
			NewLintRequest(
				pipelinePlanProvider{plan: GenerationPlan{Loads: loads}},
				ObservationPolicy{ProgramExecution: ProgramComplete},
				nil,
			),
		); err != nil {
			t.Fatalf("RunPipeline: %v", err)
		}
		if got := ran.Load(); got != 2 {
			t.Fatalf("oversized typed loads completed = %d, want 2", got)
		}
	})
}

func TestPipelineAutofixReclaimsShardCheckersAndPreservesMultiRoundAndTypeCheck(t *testing.T) {
	previous := runtime.GOMAXPROCS(8)
	t.Cleanup(func() { runtime.GOMAXPROCS(previous) })

	t.Run("multi-round autofix reclaims completed shard checkers while slow shard runs", func(t *testing.T) {
		const root = "/autofix-shard-reclaim"
		const fileCount = 64
		baseOverlay := make(map[string]string, fileCount)
		names := make([]string, 0, fileCount)
		for i := range fileCount {
			p := tspath.ResolvePath(root, fmt.Sprintf("f_%02d.ts", i))
			names = append(names, p)
			if i == 0 {
				baseOverlay[p] = "export const x0: number = 100;\n"
			} else {
				baseOverlay[p] = fmt.Sprintf("export const x%d: number = %d;\n", i, i)
			}
		}

		slowEntered := make(chan struct{})
		releaseSlow := make(chan struct{})
		unblockSlow := sync.OnceFunc(func() { close(releaseSlow) })
		finished := make(chan struct{})
		t.Cleanup(func() {
			unblockSlow()
			joinProgramAdmissionTestWorker(t, finished)
		})

		var (
			mu          sync.Mutex
			roundSeen   = make(map[*checker.Checker]weak.Pointer[checker.Checker], 4)
			slowChecker *checker.Checker
			round0Done  atomic.Int32
			builds      atomic.Int32
			parseCache  = projectfs.NewWeakParseCache()
		)
		slowFile := names[0]

		provider := GenerationProviderFunc(func(_ context.Context, snapshot SourceSnapshot) (Generation, ReleaseFunc, error) {
			round := builds.Add(1)
			overlay := make(map[string]string, len(baseOverlay))
			for k, v := range baseOverlay {
				overlay[k] = v
			}
			for _, f := range snapshot.Files() {
				overlay[f.Path] = f.Text
			}
			fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), overlay)
			host := projectfs.WithParseCache(hostfs.CreateCompilerHost(root, fsys), parseCache)
			four := 4
			cfg := testLinterParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue, Checkers: &four}, names, host)
			cp, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
				false,
				cfg,
				host,
				false,
				checkerpool.NewRightSizedCheckerPoolFactory(len(names), names, true),
			)
			if err != nil {
				return Generation{}, nil, err
			}
			prog := program.NewOwnedFromCompilers([]*compiler.Program{cp})[0]
			return Generation{
				Native: NativeGeneration{
					Programs:         []*program.Program{prog},
					TargetsByProgram: [][]string{names},
					RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
						return []rule.ConfiguredRule{{
							Name:             "native/autofix-shard-reclaim",
							RequiresTypeInfo: true,
							Severity:         rule.SeverityError,
							Run: func(rc rule.RuleContext) rule.RuleListeners {
								if round == 1 && rc.TypeChecker != nil {
									mu.Lock()
									if _, dup := roundSeen[rc.TypeChecker]; !dup {
										roundSeen[rc.TypeChecker] = weak.Make(rc.TypeChecker)
									}
									if rc.SourceFile.FileName().AsString() == slowFile {
										slowChecker = rc.TypeChecker
									}
									mu.Unlock()
								}
								if round == 1 && rc.SourceFile.FileName().AsString() == slowFile {
									close(slowEntered)
									<-releaseSlow
								}
								if round == 1 {
									round0Done.Add(1)
								}
								text := rc.SourceFile.Text()
								if idx := strings.Index(text, "= 100"); idx >= 0 {
									r := core.NewTextRange(idx+2, idx+5)
									rc.ReportRangeWithDeferredFixes(r, rule.RuleMessage{Id: "fix100", Description: "replace 100"}, func() []rule.RuleFix {
										return []rule.RuleFix{{Range: r, Text: "200"}}
									})
								}
								return nil
							},
						}}
					},
				},
				Target: TargetProjection{
					ReadText: func(_ string, source ast.SourceFileLike) (string, error) { return source.Text(), nil },
				},
			}, nil, nil
		})

		type resultPair struct {
			res PipelineResult
			err error
		}
		done := make(chan resultPair, 1)
		go func() {
			defer close(finished)
			res, err := RunPipeline(
				context.Background(),
				NewAutofixRequest(
					provider,
					ObservationPolicy{Demand: ArtifactDemand{Native: rule.EditDemandAutofix}},
					AutofixPolicy{StableRuleSets: true, VerifyAfterLastRound: true},
					nil,
				),
			)
			done <- resultPair{res: res, err: err}
		}()

		select {
		case <-slowEntered:
		case <-time.After(5 * time.Second):
			t.Fatal("slow shard did not enter round-0 autofix lint")
		}

		// Wait until the 3 fast shards finish all 48 of their files.
		deadline := time.Now().Add(5 * time.Second)
		for round0Done.Load() < 48 {
			if time.Now().After(deadline) {
				t.Fatalf("expected 3 fast shards (48 files) to finish on round 0, got %d", round0Done.Load())
			}
			runtime.Gosched()
		}

		mu.Lock()
		weaks := make([]weak.Pointer[checker.Checker], 0, len(roundSeen))
		for ptr, wp := range roundSeen {
			if ptr != slowChecker {
				weaks = append(weaks, wp)
			}
		}
		clear(roundSeen)
		mu.Unlock()
		if len(weaks) != 3 {
			t.Fatalf("expected 3 non-slow shard checkers on round 0, got %d", len(weaks))
		}

		// All 3 fast shards' checkers must be reclaimed during round-0 autofix while slow shard is still blocked.
		gcDeadline := time.Now().Add(5 * time.Second)
		for {
			alive := 0
			for _, wp := range weaks {
				if wp.Value() != nil {
					alive++
				}
			}
			if alive == 0 {
				break
			}
			if time.Now().After(gcDeadline) {
				t.Fatalf("autofix round 0 retained %d of 3 finished shards' checkers while slow shard ran", alive)
			}
			runtime.GC()
			runtime.Gosched()
		}

		unblockSlow()
		got := <-done
		if got.err != nil {
			t.Fatalf("RunPipeline autofix: %v", got.err)
		}
		applied, ok := got.res.AppliedFixes()
		if !ok || len(applied.Rounds) != 1 || len(applied.FinalChanges) != 1 {
			t.Fatalf("unexpected applied fixes: ok=%v rounds=%d changes=%d", ok, len(applied.Rounds), len(applied.FinalChanges))
		}
		if applied.FinalChanges[0].After != "export const x0: number = 200;\n" {
			t.Fatalf("final fixed text = %q, want %q", applied.FinalChanges[0].After, "export const x0: number = 200;\n")
		}
		if len(got.res.Observation.Native.Diagnostics) != 0 {
			t.Fatalf("expected 0 diagnostics after fix, got %d", len(got.res.Observation.Native.Diagnostics))
		}
		if builds.Load() != 2 {
			t.Fatalf("expected 2 fresh round builds, got %d", builds.Load())
		}
	})

	t.Run("autofix with --type-check completes Phase-1 type-checking before Phase-2 shard reclamation", func(t *testing.T) {
		const root = "/autofix-typecheck-reclaim"
		const fileCount = 64
		baseOverlay := make(map[string]string, fileCount)
		names := make([]string, 0, fileCount)
		for i := range fileCount {
			p := tspath.ResolvePath(root, fmt.Sprintf("f_%02d.ts", i))
			names = append(names, p)
			switch i {
			case 0:
				// Starts with a type error ("bad" assigned to number) that our autofix rule rewrites to 42.
				baseOverlay[p] = `export const fixed: number = "bad";` + "\n"
			case 63:
				// Persistent type error on another shard to prove type-check ran cleanly on every round.
				baseOverlay[p] = `export const persistentErr: number = "still-bad";` + "\n"
			default:
				baseOverlay[p] = fmt.Sprintf("export const v%d: number = %d;\n", i, i)
			}
		}

		var builds atomic.Int32
		var round0Programs []*program.Program
		parseCache := projectfs.NewWeakParseCache()
		provider := GenerationProviderFunc(func(_ context.Context, snapshot SourceSnapshot) (Generation, ReleaseFunc, error) {
			round := builds.Add(1)
			overlay := make(map[string]string, len(baseOverlay))
			for k, v := range baseOverlay {
				overlay[k] = v
			}
			for _, f := range snapshot.Files() {
				overlay[f.Path] = f.Text
			}
			fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), overlay)
			host := projectfs.WithParseCache(hostfs.CreateCompilerHost(root, fsys), parseCache)
			four := 4
			cfg := testLinterParsedCommandLine(&core.CompilerOptions{
				Strict:       core.TSTrue,
				Target:       core.ScriptTargetES2022,
				Module:       core.ModuleKindESNext,
				SkipLibCheck: core.TSTrue,
				Checkers:     &four,
			}, names, host)
			cp, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
				false,
				cfg,
				host,
				false,
				checkerpool.NewFullProgramRightSizedCheckerPoolFactoryWithMemoryCache(len(names), true, nil),
			)
			if err != nil {
				return Generation{}, nil, err
			}
			prog := program.NewOwnedFromCompilers([]*compiler.Program{cp})[0]
			if round == 1 {
				round0Programs = append(round0Programs, prog)
			}
			return Generation{
				Native: NativeGeneration{
					Programs:         []*program.Program{prog},
					TargetsByProgram: [][]string{names},
					TypeCheck:        true,
					RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
						return []rule.ConfiguredRule{{
							Name:             "native/fix-bad-string",
							RequiresTypeInfo: true,
							Severity:         rule.SeverityError,
							Run: func(rc rule.RuleContext) rule.RuleListeners {
								if rc.TypeChecker == nil {
									t.Error("expected non-nil TypeChecker during autofix + type-check")
									return nil
								}
								text := rc.SourceFile.Text()
								if idx := strings.Index(text, `"bad"`); idx >= 0 {
									r := core.NewTextRange(idx, idx+5)
									rc.ReportRangeWithDeferredFixes(r, rule.RuleMessage{Id: "fix-bad", Description: "use number literal"}, func() []rule.RuleFix {
										return []rule.RuleFix{{Range: r, Text: "42"}}
									})
								}
								return nil
							},
						}}
					},
				},
				Target: TargetProjection{
					ReadText: func(_ string, source ast.SourceFileLike) (string, error) { return source.Text(), nil },
				},
			}, nil, nil
		})

		res, err := RunPipeline(
			context.Background(),
			NewAutofixRequest(
				provider,
				ObservationPolicy{
					ProgramExecution: ProgramPhases,
					Demand:           ArtifactDemand{Native: rule.EditDemandAutofix},
				},
				AutofixPolicy{StableRuleSets: true, VerifyAfterLastRound: true},
				nil,
			),
		)
		if err != nil {
			t.Fatalf("RunPipeline autofix + type-check: %v", err)
		}
		applied, ok := res.AppliedFixes()
		if !ok || len(applied.Rounds) != 1 || len(applied.FinalChanges) != 1 {
			t.Fatalf("unexpected applied fixes: ok=%v rounds=%d changes=%d", ok, len(applied.Rounds), len(applied.FinalChanges))
		}
		if applied.FinalChanges[0].After != "export const fixed: number = 42;\n" {
			t.Fatalf("final text = %q", applied.FinalChanges[0].After)
		}
		// Round 0 had 2 TS2322 type errors + 1 native fixable error; after fixing f_00.ts, only f_63.ts TS2322 remains.
		if len(applied.Initial.Native.Diagnostics) != 3 {
			t.Fatalf("initial round-0 diagnostics = %d, want 3 (1 native + 2 TS2322)", len(applied.Initial.Native.Diagnostics))
		}
		if len(res.Observation.Native.Diagnostics) != 1 || res.Observation.Native.Diagnostics[0].FilePath != names[63] {
			t.Fatalf("unexpected final diagnostics: %+v", res.Observation.Native.Diagnostics)
		}
		// Round 0's Program must have reclaimed all 4 shard checkers after Phase-2 native lint completed.
		if len(round0Programs) != 1 {
			t.Fatalf("expected 1 round-0 program, got %d", len(round0Programs))
		}
		for _, name := range names {
			sf := round0Programs[0].GetSourceFile(name)
			if round0Programs[0].ReclaimNativeShardChecker(sf) {
				t.Fatalf("round-0 shard checker for %q was not reclaimed after native lint", name)
			}
		}
	})

	t.Run("autofix with typed ESLint plugins shrinks pool to anchor before plugin IPC while owner lease preserves checkers", func(t *testing.T) {
		for _, hasOwnerLease := range []bool{false, true} {
			t.Run(fmt.Sprintf("ownerLease=%t", hasOwnerLease), func(t *testing.T) {
				root := fmt.Sprintf("/autofix-typed-plugin-shrink-%t", hasOwnerLease)
				const fileCount = 64
				overlay := make(map[string]string, fileCount)
				names := make([]string, 0, fileCount)
				for i := range fileCount {
					p := tspath.ResolvePath(root, fmt.Sprintf("m_%02d.ts", i))
					names = append(names, p)
					overlay[p] = fmt.Sprintf("export const v%d: number = %d;\n", i, i)
				}

				pluginEntered := make(chan struct{})
				releasePlugin := make(chan struct{})
				unblockPlugin := sync.OnceFunc(func() { close(releasePlugin) })
				finished := make(chan struct{})
				t.Cleanup(func() {
					unblockPlugin()
					joinProgramAdmissionTestWorker(t, finished)
				})

				var (
					checkerMu    sync.Mutex
					weakCheckers []weak.Pointer[checker.Checker]
					progRef      *program.Program
				)

				provider := GenerationProviderFunc(func(context.Context, SourceSnapshot) (Generation, ReleaseFunc, error) {
					fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), overlay)
					host := hostfs.CreateCompilerHost(root, fsys)
					four := 4
					cfg := testLinterParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue, Checkers: &four}, names, host)
					cp, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
						false,
						cfg,
						host,
						false,
						checkerpool.NewReclaimableCheckerPoolFactory(len(names), names),
					)
					if err != nil {
						return Generation{}, nil, err
					}
					prog := program.NewOwnedFromCompilers([]*compiler.Program{cp})[0]
					progRef = prog
					seen := make(map[*checker.Checker]struct{}, 4)
					var release ReleaseFunc
					if hasOwnerLease {
						release = func() {}
					}
					return Generation{
						Native: NativeGeneration{
							Programs:         []*program.Program{prog},
							TargetsByProgram: [][]string{names},
							RulesForFile: func(sf *ast.SourceFile) []rule.ConfiguredRule {
								rules := []rule.ConfiguredRule{{
									Name:             "native/typed",
									RequiresTypeInfo: true,
									Run: func(rc rule.RuleContext) rule.RuleListeners {
										if rc.TypeChecker != nil {
											checkerMu.Lock()
											if _, dup := seen[rc.TypeChecker]; !dup {
												seen[rc.TypeChecker] = struct{}{}
												weakCheckers = append(weakCheckers, weak.Make(rc.TypeChecker))
											}
											checkerMu.Unlock()
										}
										return nil
									},
								}}
								if sf.FileName().AsString() == names[len(names)-1] {
									rules = append(rules, rule.ConfiguredRule{
										Name:               "plugin/typed",
										IsEslintPluginRule: true,
										Severity:           rule.SeverityError,
									})
								}
								return rules
							},
						},
						Plugin: &PluginGeneration{ConfigForFile: func(string) EslintPluginFileConfig {
							return EslintPluginFileConfig{TypeServices: true}
						}},
						Target: TargetProjection{
							ReadText: func(_ string, source ast.SourceFileLike) (string, error) { return source.Text(), nil },
						},
					}, release, nil
				})

				done := make(chan error, 1)
				go func() {
					defer close(finished)
					_, err := RunPipeline(
						context.Background(),
						NewAutofixRequest(
							provider,
							ObservationPolicy{Demand: ArtifactDemand{Native: rule.EditDemandAutofix, Plugin: rule.EditDemandAutofix}},
							AutofixPolicy{StableRuleSets: true},
							EslintPluginDispatchFunc(func(_ context.Context, request EslintPluginLintRequest) (*EslintPluginLintResult, error) {
								if len(request.Files) == 0 {
									return &EslintPluginLintResult{}, nil
								}
								close(pluginEntered)
								<-releasePlugin
								return &EslintPluginLintResult{Results: []EslintPluginFileResult{{FilePath: request.Files[0].Path}}}, nil
							}),
						),
					)
					done <- err
				}()

				select {
				case <-pluginEntered:
				case <-time.After(5 * time.Second):
					t.Fatal("typed plugin did not enter dispatch")
				}

				if !hasOwnerLease {
					deadline := time.Now().Add(5 * time.Second)
					for {
						checkerMu.Lock()
						total := len(weakCheckers)
						live := 0
						for _, wp := range weakCheckers {
							if wp.Value() != nil {
								live++
							}
						}
						checkerMu.Unlock()
						if total != 4 {
							t.Fatalf("expected 4 checkers during native lint, got %d", total)
						}
						if live == 1 {
							break
						}
						if time.Now().After(deadline) {
							t.Fatalf("autofix typed plugin retained %d of 4 checkers during IPC, want 1", live)
						}
						runtime.GC()
						runtime.Gosched()
					}
				} else {
					for range 4 {
						runtime.GC()
					}
					if got := progRef.ConfiguredCheckerCount(); got != 4 {
						t.Fatalf("owner-leased autofix shrunk ConfiguredCheckerCount to %d, want 4", got)
					}
				}

				unblockPlugin()
				if err := <-done; err != nil {
					t.Fatalf("RunPipeline autofix typed plugin: %v", err)
				}
				runtime.KeepAlive(progRef)
			})
		}
	})
}
