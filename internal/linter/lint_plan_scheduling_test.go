package linter

import (
	"context"
	"errors"
	"fmt"
	"math"
	"reflect"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"weak"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	"github.com/web-infra-dev/rslint/internal/linter/engine"
	"github.com/web-infra-dev/rslint/internal/program"
	programbudget "github.com/web-infra-dev/rslint/internal/program/budget"
	"github.com/web-infra-dev/rslint/internal/program/checkerpool"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/typeservice"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs/projectfs"
	"github.com/web-infra-dev/rslint/internal/utils/sysmem"
)

func TestRunLinterSharesEnvironmentCacheAcrossFiles(t *testing.T) {
	raw, paths := createTestProgramWithFiles(t, map[string]string{
		"a.ts": "export {};", "b.ts": "export {};",
	})
	p := program.NewFromCompiler(raw)
	environment := &rule.RuleEnvironment{Settings: map[string]any{"configured": true}}
	var builds atomic.Int32
	type environmentTestKey struct{}
	configured := []rule.ConfiguredRule{{
		Name: "test/environment", Environment: environment,
		Run: func(ctx rule.RuleContext) rule.RuleListeners {
			if ctx.Settings["configured"] != true {
				t.Error("environment settings were not forwarded")
			}
			program.CachedByEnvironment(ctx, environmentTestKey{}, func() int { return int(builds.Add(1)) })
			return nil
		},
	}}
	plan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
		Programs: []*program.Program{p}, TargetsByProgram: [][]string{{paths["a.ts"], paths["b.ts"]}},
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule { return configured },
	})
	for range 2 {
		result, err := RunLinter(RunLinterOptions{LintPlan: plan})
		if err != nil {
			t.Fatal(err)
		}
		if result.LintedFileCount != 2 {
			t.Fatalf("linted %d files, want 2", result.LintedFileCount)
		}
	}
	if builds.Load() != 1 {
		t.Fatalf("environment preparation ran %d times across files and passes, want 1", builds.Load())
	}
}

func TestRunLinterRuleCachedByEnvironmentConcurrentPrograms(t *testing.T) {
	rawA, pathsA := createTestProgramWithFiles(t, map[string]string{
		"a1.ts": "export const a1 = 1;", "a2.ts": "export const a2 = 2;",
	})
	rawB, pathsB := createTestProgramWithFiles(t, map[string]string{
		"b1.ts": "export const b1 = 1;", "b2.ts": "export const b2 = 2;",
	})
	progA := program.NewFromCompiler(rawA)
	progB := program.NewFromCompiler(rawB)
	sharedEnv := &rule.RuleEnvironment{Settings: map[string]any{"shared": "yes"}}

	type ruleEnvKey struct{}
	type parsedEnv struct{ value string }
	var builds atomic.Int32
	var seenMu sync.Mutex
	var seen []*parsedEnv

	configured := []rule.ConfiguredRule{{
		Name:        "test/rule-env-cache",
		Environment: sharedEnv,
		Run: func(ctx rule.RuleContext) rule.RuleListeners {
			got := rule.CachedByEnvironment(ctx, ruleEnvKey{}, func() *parsedEnv {
				builds.Add(1)
				return &parsedEnv{value: ctx.Settings["shared"].(string)}
			})
			seenMu.Lock()
			seen = append(seen, got)
			seenMu.Unlock()
			return nil
		},
	}}
	plan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
		Programs: []*program.Program{progA, progB},
		TargetsByProgram: [][]string{
			{pathsA["a1.ts"], pathsA["a2.ts"]},
			{pathsB["b1.ts"], pathsB["b2.ts"]},
		},
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule { return configured },
	})
	if _, err := RunLinter(RunLinterOptions{LintPlan: plan}); err != nil {
		t.Fatal(err)
	}
	if builds.Load() != 1 {
		t.Fatalf("rule.CachedByEnvironment built %d times across concurrent programs, want 1", builds.Load())
	}
	if len(seen) != 4 {
		t.Fatalf("expected 4 file observations, got %d", len(seen))
	}
	for i := 1; i < len(seen); i++ {
		if seen[i] != seen[0] {
			t.Fatalf("file %d saw distinct cached pointer", i)
		}
	}
}

func TestRunLinterShardCheckerCacheLifecycleAndReuse(t *testing.T) {
	raw, paths := createTestProgramWithFiles(t, map[string]string{
		"a.ts": "export const a: number = 1;",
		"b.ts": "export const b: string = 'x';",
	})
	p := program.NewFromCompiler(raw)

	type shardCacheKey struct{}
	type shardPayload struct{ id int }

	var passCaches []*rule.CheckerCache
	var passPayloads []*shardPayload
	var weakFirstCache weak.Pointer[rule.CheckerCache]
	var builds int

	configured := []rule.ConfiguredRule{{
		Name:             "test/shard-checker-cache",
		RequiresTypeInfo: true,
		Run: func(ctx rule.RuleContext) rule.RuleListeners {
			cc := ctx.CheckerCache()
			if cc == nil {
				t.Error("expected non-nil shard CheckerCache for typed file")
				return nil
			}
			payload := rule.CachedByChecker(ctx, shardCacheKey{}, func() *shardPayload {
				builds++
				return &shardPayload{id: builds}
			})
			passCaches = append(passCaches, cc)
			passPayloads = append(passPayloads, payload)
			return nil
		},
	}}
	plan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
		Programs:         []*program.Program{p},
		TargetsByProgram: [][]string{{paths["a.ts"], paths["b.ts"]}},
		SingleThreaded:   true,
		GetRulesForFile:  func(*ast.SourceFile) []rule.ConfiguredRule { return configured },
	})

	// Pass 1: single-threaded run on one shard reuses one CheckerCache across both files.
	if _, err := RunLinter(RunLinterOptions{LintPlan: plan, SingleThreaded: true}); err != nil {
		t.Fatal(err)
	}
	if len(passCaches) != 2 || passCaches[0] != passCaches[1] {
		t.Fatalf("files on same shard did not share one CheckerCache: len=%d same=%v", len(passCaches), len(passCaches) == 2 && passCaches[0] == passCaches[1])
	}
	if builds != 1 || passPayloads[0] != passPayloads[1] {
		t.Fatalf("CachedByChecker did not reuse value across files in same shard: builds=%d", builds)
	}
	weakFirstCache = weak.Make(passCaches[0])
	firstPayloadID := passPayloads[0].id
	passCaches = nil
	passPayloads = nil

	// Pass 2: a fresh shard lease allocates a brand-new CheckerCache (zero cross-run retention).
	if _, err := RunLinter(RunLinterOptions{LintPlan: plan, SingleThreaded: true}); err != nil {
		t.Fatal(err)
	}
	if len(passCaches) != 2 || passCaches[0] != passCaches[1] {
		t.Fatalf("pass 2 files did not share one CheckerCache")
	}
	if builds != 2 || passPayloads[0].id == firstPayloadID {
		t.Fatalf("pass 2 unexpectedly reused pass 1 shard cache: builds=%d", builds)
	}
	passCaches = nil
	passPayloads = nil

	// Pass 1's CheckerCache must be collectible right after shard exit (even while Program is still live).
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		runtime.GC()
		runtime.Gosched()
		if weakFirstCache.Value() == nil {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if weakFirstCache.Value() != nil {
		t.Fatal("first shard CheckerCache was retained after shard exit")
	}

	// Checker-free Program must receive nil CheckerCache.
	root := tspath.NormalizePath(t.TempDir())
	cfPath := tspath.ResolvePath(root, "plain.js")
	cfProg := pipelineTestProgram(t, root, cfPath, "const x = 1;")
	sawNil := false
	cfPlan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
		Programs:         []*program.Program{cfProg},
		TargetsByProgram: [][]string{{cfPath}},
		SingleThreaded:   true,
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name: "test/no-checker-cache",
				Run: func(ctx rule.RuleContext) rule.RuleListeners {
					if ctx.CheckerCache() != nil {
						t.Error("expected nil CheckerCache on checker-free file")
					}
					sawNil = true
					return nil
				},
			}}
		},
	})
	if _, err := RunLinter(RunLinterOptions{LintPlan: cfPlan, SingleThreaded: true}); err != nil {
		t.Fatal(err)
	}
	if !sawNil {
		t.Fatal("checker-free rule did not execute")
	}
}

func TestCompleteProgramsJoinsBorrowersBeforeRethrowing(t *testing.T) {
	previousProcs := runtime.GOMAXPROCS(2)
	defer runtime.GOMAXPROCS(previousProcs)
	for _, abnormalExit := range []bool{false, true} {
		t.Run(fmt.Sprintf("goexit=%t", abnormalExit), func(t *testing.T) {
			started := make(chan struct{})
			failed := make(chan struct{})
			resume := make(chan struct{})
			var resumeOnce sync.Once
			unblock := func() { resumeOnce.Do(func() { close(resume) }) }
			defer unblock()
			marker := new(int)
			done := make(chan any, 1)
			go func() {
				defer func() { done <- recover() }()
				runWithProgramAdmission([]int{1, 1, 1}, 2, func(index int, reservation *programReservation) {
					reservation.retainUntilClose(1)
					reservation.ready(1)
					reservation.done()
					switch index {
					case 0:
						close(started)
						<-resume
					case 1:
						<-started
						defer close(failed)
						if abnormalExit {
							runtime.Goexit()
						}
						panic(marker)
					}
				})
			}()
			// The signal precedes admission observing the worker's exit, so
			// another task may start before the failure is recorded.
			<-failed
			select {
			case <-done:
				t.Fatal("abnormal exit escaped before the other borrower joined")
			default:
			}
			unblock()
			value := <-done
			if value == nil || (!abnormalExit && value != marker) {
				t.Fatalf("panic = %v, want original panic or abnormal-worker panic", value)
			}
		})
	}
}

func TestCompleteProgramsRetainsCapacityAfterNativeJoins(t *testing.T) {
	for _, shards := range []int{0, 3} {
		t.Run(fmt.Sprintf("native-shards=%d", shards), func(t *testing.T) {
			nativeJoined := make(chan struct{})
			nextEntered := make(chan struct{})
			release := make(chan struct{})
			var releaseOnce sync.Once
			unblock := func() { releaseOnce.Do(func() { close(release) }) }
			finished := make(chan struct{})
			t.Cleanup(func() {
				unblock()
				joinProgramAdmissionTestWorker(t, finished)
			})
			go func() {
				defer close(finished)
				runWithProgramAdmission([]int{max(shards, 2), 1}, 2, func(index int, reservation *programReservation) {
					if index == 1 {
						close(nextEntered)
						return
					}
					reservation.retainUntilClose(2)
					reservation.ready(shards)
					for range shards {
						reservation.done()
					}
					close(nativeJoined)
					<-release // Retained consumer (e.g. streamed binding/plugin) still borrows capacity.
				})
			}()
			select {
			case <-nativeJoined:
			case <-time.After(5 * time.Second):
				t.Fatal("native shards did not join")
			}
			select {
			case <-nextEntered:
				t.Fatal("native completion returned capacity still retained until close")
			case <-time.After(20 * time.Millisecond):
			}
			unblock()
			select {
			case <-nextEntered:
			case <-time.After(5 * time.Second):
				t.Fatal("closing reservation did not return retained capacity")
			}
		})
	}
}

func TestCheckerFreeLintWorkerCountKeepsSmallSetsSerial(t *testing.T) {
	tests := []struct {
		files int
		procs int
		want  int
	}{
		{files: 0, procs: 10, want: 0},
		{files: 1, procs: 10, want: 1},
		{files: 63, procs: 10, want: 1},
		{files: 64, procs: 10, want: 2},
		{files: 128, procs: 10, want: 4},
		{files: 255, procs: 10, want: 7},
		{files: 10200, procs: 10, want: 10},
	}
	for _, test := range tests {
		if got := checkerFreeLintWorkerCount(test.files, test.procs); got != test.want {
			t.Fatalf("checkerFreeLintWorkerCount(%d, %d) = %d, want %d", test.files, test.procs, got, test.want)
		}
	}
}

func TestRunLinterParallelizesCheckerFreeFiles(t *testing.T) {
	previousProcs := runtime.GOMAXPROCS(2)
	defer runtime.GOMAXPROCS(previousProcs)

	release := make(chan struct{})
	twoActive := make(chan struct{})
	var active atomic.Int32
	var signaled atomic.Bool
	opts := checkerFreeExecutionTestOptions(t, false, func(rule.RuleContext) rule.RuleListeners {
		if active.Add(1) >= 2 && signaled.CompareAndSwap(false, true) {
			close(twoActive)
		}
		<-release
		active.Add(-1)
		return nil
	})

	type outcome struct {
		result *LintResult
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		result, err := RunLinter(opts)
		done <- outcome{result: result, err: err}
	}()

	select {
	case <-twoActive:
		close(release)
	case <-time.After(5 * time.Second):
		close(release)
		result := <-done
		if result.err != nil {
			t.Fatalf("RunLinter: %v", result.err)
		}
		t.Fatal("checker-free files did not overlap across workers")
	}
	result := <-done
	if result.err != nil {
		t.Fatalf("RunLinter: %v", result.err)
	}
	wantFiles := int32(minCheckerFreeFilesPerLintWorker * 2)
	if result.result.LintedFileCount != wantFiles {
		t.Fatalf("LintedFileCount = %d, want %d", result.result.LintedFileCount, wantFiles)
	}
}

func TestRunLinterSingleThreadedSerializesCheckerFreeFiles(t *testing.T) {
	previousProcs := runtime.GOMAXPROCS(2)
	defer runtime.GOMAXPROCS(previousProcs)

	var active atomic.Int32
	var maxActive atomic.Int32
	opts := checkerFreeExecutionTestOptions(t, true, func(rule.RuleContext) rule.RuleListeners {
		current := active.Add(1)
		for observed := maxActive.Load(); current > observed; observed = maxActive.Load() {
			if maxActive.CompareAndSwap(observed, current) {
				break
			}
		}
		time.Sleep(time.Millisecond)
		active.Add(-1)
		return nil
	})
	result, err := RunLinter(opts)
	if err != nil {
		t.Fatalf("RunLinter: %v", err)
	}
	wantFiles := int32(minCheckerFreeFilesPerLintWorker * 2)
	if result.LintedFileCount != wantFiles {
		t.Fatalf("LintedFileCount = %d, want %d", result.LintedFileCount, wantFiles)
	}
	if maxActive.Load() != 1 {
		t.Fatalf("single-threaded checker-free execution had %d active files", maxActive.Load())
	}
}

func TestPrepareLintPlanParallelizesRuleResolution(t *testing.T) {
	previousProcs := runtime.GOMAXPROCS(2)
	defer runtime.GOMAXPROCS(previousProcs)

	program, paths := createTestProgramWithFiles(t, map[string]string{
		"a.ts": "const a = 1;",
		"b.ts": "const b = 1;",
		"c.ts": "const c = 1;",
		"d.ts": "const d = 1;",
	})
	release := make(chan struct{})
	twoActive := make(chan struct{})
	type prepareResult struct {
		plan *LintPlan
		err  error
	}
	done := make(chan prepareResult, 1)
	var active atomic.Int32
	var signaled atomic.Bool

	opts := PrepareLintPlanOptions{
		Programs:         wrapTestPrograms(program),
		TargetsByProgram: [][]string{{paths["a.ts"], paths["b.ts"], paths["c.ts"], paths["d.ts"]}},
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			if active.Add(1) >= 2 && signaled.CompareAndSwap(false, true) {
				close(twoActive)
			}
			<-release
			active.Add(-1)
			return noopRule()
		},
	}
	go func() {
		plan, err := PrepareLintPlan(opts)
		done <- prepareResult{plan: plan, err: err}
	}()

	select {
	case <-twoActive:
		close(release)
	case <-time.After(5 * time.Second):
		close(release)
		<-done
		t.Fatal("rule resolution did not overlap across workers")
	}
	prepared := <-done
	if prepared.err != nil {
		t.Fatalf("PrepareLintPlan: %v", prepared.err)
	}
	if len(planTargets(prepared.plan)) != 4 {
		t.Fatalf("prepared targets = %d, want 4", len(planTargets(prepared.plan)))
	}
}

func TestPrepareLintPlanHonorsSingleThreadedOrder(t *testing.T) {
	program, paths := createTestProgramWithFiles(t, map[string]string{
		"a.ts": "const a = 1;",
		"b.ts": "const b = 1;",
		"c.ts": "const c = 1;",
	})
	wantOrder := []string{paths["c.ts"], paths["a.ts"], paths["b.ts"]}
	var gotOrder []string
	plan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
		Programs:         wrapTestPrograms(program),
		SingleThreaded:   true,
		TargetsByProgram: [][]string{wantOrder},
		GetRulesForFile: func(file *ast.SourceFile) []rule.ConfiguredRule {
			gotOrder = append(gotOrder, file.FileName().AsString())
			return noopRule()
		},
	})
	if !reflect.DeepEqual(gotOrder, wantOrder) {
		t.Fatalf("single-threaded resolution order = %v, want %v", gotOrder, wantOrder)
	}
	if gotTargets := planTargets(plan); len(gotTargets) != len(wantOrder) {
		t.Fatalf("single-threaded prepared targets = %d, want %d", len(gotTargets), len(wantOrder))
	}
}

func TestPreparedLintPlanPreservesSameFileAcrossProgramsInParallel(t *testing.T) {
	program, paths := createTestProgramWithFiles(t, map[string]string{
		"shared.ts": "const shared = 1;",
	})
	var calls atomic.Int32
	programs := wrapTestPrograms(program, program)
	plan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
		Programs:         programs,
		TargetsByProgram: [][]string{{paths["shared.ts"]}, {paths["shared.ts"]}},
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			calls.Add(1)
			return noopRule()
		},
	})
	if targets := planTargets(plan); len(targets) != 2 {
		t.Fatalf("prepared targets = %d, want one entry per Program", len(targets))
	}
	result, err := RunLinter(RunLinterOptions{
		LintPlan: plan,
	})
	if err != nil {
		t.Fatalf("RunLinter failed: %v", err)
	}
	if result.LintedFileCount != 2 {
		t.Fatalf("LintedFileCount = %d, want one count per Program", result.LintedFileCount)
	}
	if calls.Load() != 2 {
		t.Fatalf("GetRulesForFile calls = %d, want one per Program and no execution-time repeats", calls.Load())
	}
}

func TestPrepareLintPlanDeduplicatesTargetsInFirstOccurrenceOrder(t *testing.T) {
	raw, paths := createTestProgramWithFiles(t, map[string]string{
		"a.ts": "const a = 1;",
		"b.ts": "const b = 1;",
	})
	plan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
		Programs:         wrapTestPrograms(raw),
		TargetsByProgram: [][]string{{paths["b.ts"], paths["a.ts"], paths["b.ts"]}},
		SingleThreaded:   true,
		GetRulesForFile:  func(*ast.SourceFile) []rule.ConfiguredRule { return noopRule() },
	})
	targets := planTargets(plan)
	if len(targets) != 2 || targets[0].File.FileName().AsString() != paths["b.ts"] || targets[1].File.FileName().AsString() != paths["a.ts"] {
		t.Fatalf("deduplicated target order = %v, want [%q %q]", targetFileNames(targets), paths["b.ts"], paths["a.ts"])
	}
}

type testLintTarget struct {
	File  *ast.SourceFile
	Rules []rule.ConfiguredRule
}

func planTargets(plan *LintPlan) []testLintTarget {
	if plan == nil {
		return nil
	}
	var targets []testLintTarget
	for _, programPlan := range plan.Programs() {
		for _, filePlan := range programPlan.Files {
			if filePlan.Rules == nil {
				continue
			}
			targets = append(targets, testLintTarget{File: filePlan.File, Rules: filePlan.Rules.All})
		}
	}
	return targets
}

func targetFileNames(targets []testLintTarget) []string {
	fileNames := make([]string, len(targets))
	for index, target := range targets {
		fileNames[index] = target.File.FileName().AsString()
	}
	return fileNames
}

func TestRunLinterLimitsProgramAdmission(t *testing.T) {
	previousProcs := runtime.GOMAXPROCS(2)
	t.Cleanup(func() { runtime.GOMAXPROCS(previousProcs) })
	const programCount = 6
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	entered := make(chan struct{}, programCount)
	var active, peak, completed atomic.Int32
	opts, _ := programAdmissionTestOptions(t, programCount, false, func(rule.RuleContext) rule.RuleListeners {
		current := active.Add(1)
		updateProgramAdmissionPeak(&peak, current)
		entered <- struct{}{}
		<-release
		active.Add(-1)
		completed.Add(1)
		return nil
	})
	done := make(chan programAdmissionOutcome, 1)
	finished := make(chan struct{})
	t.Cleanup(func() {
		unblock()
		joinProgramAdmissionTestWorker(t, finished)
	})
	go func() {
		defer close(finished)
		result, err := RunLinter(opts)
		done <- programAdmissionOutcome{result: result, err: err}
	}()
	for range 2 {
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("two independent Programs did not become active")
		}
	}
	select {
	case <-entered:
		t.Fatal("a third Program entered while two admitted Programs remained blocked")
	case <-time.After(30 * time.Millisecond):
	}
	unblock()
	select {
	case got := <-done:
		if got.err != nil || got.result == nil || got.result.LintedFileCount != programCount ||
			completed.Load() != programCount || peak.Load() != 2 || active.Load() != 0 {
			t.Fatalf("result/error/completed/peak/active = %+v/%v/%d/%d/%d", got.result, got.err, completed.Load(), peak.Load(), active.Load())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("admitted and pending Programs did not all complete")
	}
}

func TestRunLinterProgramAdmissionSingleWorker(t *testing.T) {
	for _, test := range []struct {
		name           string
		procs          int
		singleThreaded bool
	}{{name: "GOMAXPROCS-one", procs: 1}, {name: "single-threaded", procs: 2, singleThreaded: true}} {
		t.Run(test.name, func(t *testing.T) {
			previousProcs := runtime.GOMAXPROCS(test.procs)
			defer runtime.GOMAXPROCS(previousProcs)
			const programCount = 5
			var active, peak atomic.Int32
			var orderMu sync.Mutex
			var gotOrder []string
			opts, paths := programAdmissionTestOptions(t, programCount, test.singleThreaded, func(ctx rule.RuleContext) rule.RuleListeners {
				current := active.Add(1)
				updateProgramAdmissionPeak(&peak, current)
				orderMu.Lock()
				gotOrder = append(gotOrder, ctx.SourceFile.FileName().AsString())
				orderMu.Unlock()
				runtime.Gosched()
				active.Add(-1)
				return nil
			})
			done := make(chan programAdmissionOutcome, 1)
			go func() {
				result, err := RunLinter(opts)
				done <- programAdmissionOutcome{result: result, err: err}
			}()
			select {
			case got := <-done:
				if got.err != nil || got.result == nil || got.result.LintedFileCount != programCount || peak.Load() != 1 || active.Load() != 0 {
					t.Fatalf("result/error/peak/active = %+v/%v/%d/%d", got.result, got.err, peak.Load(), active.Load())
				}
			case <-time.After(5 * time.Second):
				t.Fatal("single-worker Program admission deadlocked")
			}
			if test.singleThreaded {
				// core's serial workgroup consumes its submitted callbacks in reverse order.
				// Program admission must keep that existing execution order.
				wantOrder := make([]string, len(paths))
				for index := range paths {
					wantOrder[index] = paths[len(paths)-1-index]
				}
				if !reflect.DeepEqual(gotOrder, wantOrder) {
					t.Fatalf("single-threaded Program order = %v, want %v", gotOrder, wantOrder)
				}
			}
		})
	}
}

func TestLintWorkGroupJoinsAbnormalWorkers(t *testing.T) {
	previousProcs := runtime.GOMAXPROCS(2)
	defer runtime.GOMAXPROCS(previousProcs)
	for _, exit := range []string{"panic", "Goexit"} {
		for _, siblingExits := range []bool{false, true} {
			name := fmt.Sprintf("%s/sibling-abnormal-%t", exit, siblingExits)
			t.Run(name, func(t *testing.T) {
				const taskCount = 8
				const marker = "lint worker failed"
				work := newLintWorkGroup(false)
				started := make(chan struct{}, 2)
				releaseFailure := make(chan struct{})
				releaseSibling := make(chan struct{})
				failureStopped := make(chan struct{})
				siblingStopped := make(chan struct{})
				var failureOnce, siblingOnce sync.Once
				unblockFailure := func() { failureOnce.Do(func() { close(releaseFailure) }) }
				unblockSibling := func() { siblingOnce.Do(func() { close(releaseSibling) }) }
				abort := func() {
					if exit == "Goexit" {
						runtime.Goexit()
					}
					panic(marker)
				}
				var pendingRan atomic.Int32
				queued := make(chan struct{})
				submitPending := make(chan struct{})
				var submitOnce sync.Once
				submit := func() { submitOnce.Do(func() { close(submitPending) }) }
				done := make(chan any, 1)
				finished := make(chan struct{})
				t.Cleanup(func() {
					unblockFailure()
					unblockSibling()
					submit()
					joinProgramAdmissionTestWorker(t, finished)
				})
				go func() {
					defer close(finished)
					defer func() { done <- recover() }()
					work.Queue(func() {
						defer close(failureStopped)
						started <- struct{}{}
						<-releaseFailure
						abort()
					})
					work.Queue(func() {
						defer close(siblingStopped)
						started <- struct{}{}
						<-releaseSibling
						if siblingExits {
							abort()
						}
					})
					<-submitPending
					for range taskCount - 2 {
						work.Queue(func() { pendingRan.Add(1) })
					}
					close(queued)
					work.RunAndWait()
				}()
				for range 2 {
					select {
					case <-started:
					case <-time.After(5 * time.Second):
						t.Fatal("both lint callbacks did not start")
					}
				}
				unblockFailure()
				select {
				case <-failureStopped:
				case <-time.After(5 * time.Second):
					t.Fatal("abnormal lint callback did not exit")
				}
				// The callback's defer precedes workerPanic's abort publication.
				// Wait for that publication only to arrange the already-aborted scenario.
				abortDeadline := time.Now().Add(5 * time.Second)
				for !work.panics.aborted.Load() {
					if time.Now().After(abortDeadline) {
						t.Fatal("abnormal lint exit was not recorded")
					}
					runtime.Gosched()
				}
				submit()
				select {
				case <-queued:
				case <-time.After(5 * time.Second):
					t.Fatal("pending lint callbacks could not be submitted")
				}
				select {
				case got := <-done:
					t.Fatalf("abnormal exit propagated before admitted sibling joined: %v", got)
				case <-time.After(30 * time.Millisecond):
				}
				unblockSibling()
				select {
				case got := <-done:
					if exit == "panic" && got != marker {
						t.Fatalf("panic = %v, want original %q", got, marker)
					}
					if exit == "Goexit" {
						err, ok := got.(error)
						if !ok || err == nil {
							t.Fatalf("Goexit outcome = %v, want abnormal-worker panic", got)
						}
					}
					select {
					case <-siblingStopped:
					default:
						t.Fatal("workgroup returned before the admitted sibling stopped")
					}
					if pendingRan.Load() != 0 {
						t.Fatalf("%d pending lint callbacks ran after the workgroup aborted", pendingRan.Load())
					}
				case <-time.After(5 * time.Second):
					t.Fatal("abnormal or skipped callbacks blocked join")
				}
			})
		}
	}
}

type programAdmissionOutcome struct {
	result *LintResult
	err    error
}

func updateProgramAdmissionPeak(peak *atomic.Int32, current int32) {
	for observed := peak.Load(); current > observed; observed = peak.Load() {
		if peak.CompareAndSwap(observed, current) {
			return
		}
	}
}

func joinProgramAdmissionTestWorker(t *testing.T, finished <-chan struct{}) {
	t.Helper()
	select {
	case <-finished:
	case <-time.After(2 * time.Second):
		t.Error("Program admission worker did not finish during cleanup")
	}
}

func programAdmissionTestOptions(t *testing.T, count int, singleThreaded bool, run func(rule.RuleContext) rule.RuleListeners) (RunLinterOptions, []string) {
	t.Helper()
	root := tspath.NormalizePath(t.TempDir())
	programs := make([]*program.Program, count)
	paths := make([]string, count)
	targets := make([][]string, count)
	for index := range programs {
		paths[index] = tspath.ResolvePath(root, fmt.Sprintf("project-%02d/file.ts", index))
		// This existing helper builds a distinct parser/binder Program for each root.
		programs[index] = pipelineTestProgram(t, root, paths[index], "const value = 1;")
		if programs[index].CanProvideProgramDiagnostics() {
			t.Fatal("Program admission fixture unexpectedly owns compiler checkers")
		}
		targets[index] = []string{paths[index]}
	}
	plan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
		Programs: programs, TargetsByProgram: targets, SingleThreaded: singleThreaded,
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{Name: "native/program-admission", Run: run}}
		},
	})
	return RunLinterOptions{LintPlan: plan, SingleThreaded: singleThreaded}, paths
}

func TestDynamicProgramAdmissionReplenishesBeforeProgramCompletes(t *testing.T) {
	previousProcs := runtime.GOMAXPROCS(2)
	defer runtime.GOMAXPROCS(previousProcs)
	started := make(chan struct{}, 2)
	nextEntered := make(chan struct{})
	fastRelease, slowRelease := make(chan struct{}), make(chan struct{})
	var fastOnce, slowOnce sync.Once
	releaseFast := func() { fastOnce.Do(func() { close(fastRelease) }) }
	releaseSlow := func() { slowOnce.Do(func() { close(slowRelease) }) }
	var fastFile, slowFile, nextFile string
	run := func(ctx rule.RuleContext) rule.RuleListeners {
		switch ctx.SourceFile.FileName().AsString() {
		case fastFile:
			started <- struct{}{}
			<-fastRelease
		case slowFile:
			started <- struct{}{}
			<-slowRelease
		case nextFile:
			close(nextEntered)
		}
		return nil
	}
	firstOptions := checkerFreeExecutionTestOptions(t, false, run)
	first := firstOptions.LintPlan.Programs()[0]
	fastFile = first.Files[0].File.FileName().AsString()
	slowFile = first.Files[minCheckerFreeFilesPerLintWorker].File.FileName().AsString()
	followingOptions, followingPaths := programAdmissionTestOptions(t, 2, false, run)
	following := followingOptions.LintPlan.Programs()
	nextFile = followingPaths[0]
	firstTargets := make([]string, len(first.Files))
	for index, file := range first.Files {
		firstTargets[index] = file.File.FileName().AsString()
	}
	plan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
		Programs:         []*program.Program{first.Program, following[0].Program, following[1].Program},
		TargetsByProgram: [][]string{firstTargets, {followingPaths[0]}, {followingPaths[1]}},
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{Name: "native/admission", Run: run}}
		},
	})
	done := make(chan programAdmissionOutcome, 1)
	finished := make(chan struct{})
	t.Cleanup(func() {
		releaseFast()
		releaseSlow()
		joinProgramAdmissionTestWorker(t, finished)
	})
	go func() {
		defer close(finished)
		result, err := RunLinter(RunLinterOptions{LintPlan: plan})
		done <- programAdmissionOutcome{result: result, err: err}
	}()
	// The first Program has two real native shards. Both must be blocked
	// before we return one shard's capacity while retaining the other borrower.
	for range 2 {
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Fatal("both native shards did not start")
		}
	}
	select {
	case <-nextEntered:
		t.Fatal("admitted another Program before any shard completed")
	case <-time.After(20 * time.Millisecond):
	}
	releaseFast()
	select {
	case <-nextEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("did not replenish after one native shard completed while its Program was still active")
	}
	select {
	case <-done:
		t.Fatal("RunLinter returned while the slow native shard was still active")
	default:
	}
	releaseSlow()
	select {
	case got := <-done:
		if got.err != nil || got.result == nil || got.result.LintedFileCount != int32(len(first.Files)+len(followingPaths)) {
			t.Fatalf("RunLinter: result=%+v error=%v", got.result, got.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("native shards and following Programs did not all complete")
	}
}

func TestDynamicProgramAdmissionReusesMixedPlan(t *testing.T) {
	previousProcs := runtime.GOMAXPROCS(2)
	defer runtime.GOMAXPROCS(previousProcs)
	var calls atomic.Int32
	run := func(rule.RuleContext) rule.RuleListeners {
		calls.Add(1)
		return nil
	}
	raw, paths := createTestProgramWithFilesAndCompilerOptions(t, map[string]string{
		"one.ts":    "export const one = 1;",
		"two.ts":    "export const two = 2;",
		"plugin.ts": "export {};",
		"empty.ts":  "export {};",
	}, `{"noLib":true}`)
	template := program.NewFromCompiler(raw)
	var programs []*program.Program
	var targets [][]string
	for _, count := range []int{1, 4, 8} {
		options := *raw.Options()
		options.Checkers = &count
		parallel, err := hostfs.CreateProgramFromOptions(false, &options, template.RootFileNames(),
			hostfs.CreateCompilerHost(template.CurrentDirectory(), template.FS()))
		if err != nil {
			t.Fatal(err)
		}
		programs = append(programs, program.NewFromCompiler(parallel))
		targets = append(targets, []string{paths["one.ts"], paths["two.ts"], paths["plugin.ts"], paths["empty.ts"]})
	}
	plain := checkerFreeExecutionTestOptions(t, false, run).LintPlan.Programs()[0]
	plainTargets := make([]string, len(plain.Files))
	for index, file := range plain.Files {
		plainTargets[index] = file.File.FileName().AsString()
	}
	// Keep a shared compiler, a checker-free Program large enough to split,
	// a plugin-only task and an empty task in the same reusable plan.
	programs = append(programs, plain.Program, programs[1], programs[0], programs[0])
	targets = append(targets, plainTargets, targets[1], []string{paths["plugin.ts"]}, nil)
	plan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
		Programs: programs, TargetsByProgram: targets,
		GetRulesForFile: func(file *ast.SourceFile) []rule.ConfiguredRule {
			switch file.FileName().AsString() {
			case paths["empty.ts"]:
				return nil
			case paths["plugin.ts"]:
				return []rule.ConfiguredRule{{Name: "plugin", IsEslintPluginRule: true}}
			default:
				return []rule.ConfiguredRule{{Name: "native/admission", Run: run}}
			}
		},
	})
	for _, single := range []bool{false, true} {
		for _, typeCheck := range []bool{false, true} {
			before := calls.Load()
			result, err := RunLinter(RunLinterOptions{
				LintPlan: plan, SingleThreaded: single, TypeCheck: typeCheck,
				Consumer: rule.DiagnosticConsumer{Report: func(rule.RuleDiagnostic) {}},
			})
			if err != nil || result == nil {
				t.Fatalf("RunLinter: result=%v error=%v", result, err)
			}
			wantFiles := int32(len(plain.Files) + 17)
			wantCalls := int32(len(plain.Files) + 8)
			if result.LintedFileCount != wantFiles || calls.Load()-before != wantCalls ||
				!reflect.DeepEqual(result.ExecutedRules, map[string]struct{}{"native/admission": {}, "plugin": {}}) {
				t.Fatalf("reused plan: result=%+v native calls=%d (want files=%d calls=%d)", result, calls.Load()-before, wantFiles, wantCalls)
			}
		}
	}
}

func TestDynamicProgramAdmissionJoinsAbnormalWorkers(t *testing.T) {
	for _, exit := range []string{"panic", "Goexit"} {
		t.Run(exit, func(t *testing.T) {
			release := make(chan struct{})
			var releaseOnce sync.Once
			unblock := func() { releaseOnce.Do(func() { close(release) }) }
			started := make(chan struct{}, 2)
			failed := make(chan struct{})
			done := make(chan any, 1)
			finished := make(chan struct{})
			t.Cleanup(func() {
				unblock()
				joinProgramAdmissionTestWorker(t, finished)
			})
			go func() {
				defer close(finished)
				defer func() { done <- recover() }()
				runWithProgramAdmission([]int{1, 1, 4, 4, 4}, 2, func(index int, reservation *programReservation) {
					if index > 1 {
						return
					}
					started <- struct{}{}
					if index == 0 {
						<-started
						<-started
						defer close(failed)
						// Fail before ready, leaving the estimate to be returned.
						if exit == "Goexit" {
							runtime.Goexit()
						}
						panic("admission-marker")
					}
					reservation.ready(3)
					reservation.done()
					<-release // close must return the two unstarted shards.
				})
			}()
			select {
			case <-failed:
			case <-time.After(5 * time.Second):
				t.Fatal("first Program did not fail")
			}
			select {
			case failure := <-done:
				t.Fatalf("propagated abnormal exit before its sibling joined: %v", failure)
			case <-time.After(20 * time.Millisecond):
			}
			unblock()
			select {
			case failure := <-done:
				if failure == nil || (exit == "panic" && failure != "admission-marker") {
					t.Fatalf("lost original abnormal exit: %v", failure)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("abnormal worker stranded the dispatcher")
			}
		})
	}
}

func runWithProgramAdmission(estimates []int, limit int, run func(int, *programReservation)) {
	runWithWeightedProgramAdmission(estimates, nil, limit, limit, 0, run)
}

func TestWeightedProgramAdmissionRespectsMemoryBudgetAndCloseLifetime(t *testing.T) {
	t.Run("holds memory weight until close even after shards finish", func(t *testing.T) {
		releaseFirst := make(chan struct{})
		unblockFirst := sync.OnceFunc(func() { close(releaseFirst) })
		firstDoneShards := make(chan struct{})
		secondEntered := make(chan struct{}, 1)
		finished := make(chan struct{})
		t.Cleanup(func() {
			unblockFirst()
			joinProgramAdmissionTestWorker(t, finished)
		})

		var active, peak atomic.Int32
		go func() {
			defer close(finished)
			runWithWeightedProgramAdmission(
				[]int{2, 1},
				[]int{1000, 900},
				8,
				4,
				1700,
				func(index int, reservation *programReservation) {
					current := active.Add(1)
					updateProgramAdmissionPeak(&peak, current)
					defer active.Add(-1)
					if index == 0 {
						reservation.ready(2)
						reservation.done()
						reservation.done() // CPU shards returned, but Program heap is still resident.
						close(firstDoneShards)
						<-releaseFirst
						return
					}
					secondEntered <- struct{}{}
				},
			)
		}()

		select {
		case <-firstDoneShards:
		case <-time.After(5 * time.Second):
			t.Fatal("first Program did not finish its shards")
		}
		select {
		case <-secondEntered:
			t.Fatal("second Program entered while combined memory weight exceeded budget")
		case <-time.After(30 * time.Millisecond):
		}
		unblockFirst()
		select {
		case <-secondEntered:
		case <-time.After(5 * time.Second):
			t.Fatal("second Program did not enter after first Program closed")
		}
		joinProgramAdmissionTestWorker(t, finished)
		if peak.Load() != 1 {
			t.Fatalf("peak concurrent Programs = %d, want 1", peak.Load())
		}
	})

	t.Run("LPT prioritizes oversized Program first and runs it solo", func(t *testing.T) {
		var order []int
		var mu sync.Mutex
		var active, oversizedPeak atomic.Int32
		runWithWeightedProgramAdmission(
			[]int{1, 8, 1, 1},
			[]int{500, defaultProgramMemoryBudget + 1000, 500, 500},
			4,
			maxAdmittedPrograms,
			defaultProgramMemoryBudget,
			func(index int, _ *programReservation) {
				current := active.Add(1)
				defer active.Add(-1)
				if index == 1 {
					updateProgramAdmissionPeak(&oversizedPeak, current)
					time.Sleep(15 * time.Millisecond)
					updateProgramAdmissionPeak(&oversizedPeak, active.Load())
				}
				mu.Lock()
				order = append(order, index)
				mu.Unlock()
			},
		)
		if len(order) != 4 || order[0] != 1 {
			t.Fatalf("execution order = %v, want oversized Program 1 scheduled first under LPT", order)
		}
		if oversizedPeak.Load() != 1 {
			t.Fatalf("concurrent Programs during oversized Program = %d, want 1", oversizedPeak.Load())
		}
	})

	t.Run("LPT backfills lightweight units alongside an in-flight large Program without starving next large Program", func(t *testing.T) {
		largeStarted := make(chan struct{})
		releaseLarge := make(chan struct{})
		unblockLarge := sync.OnceFunc(func() { close(releaseLarge) })
		backfilled := make(chan int, 6)
		secondLargeEntered := make(chan struct{}, 1)
		finished := make(chan struct{})
		t.Cleanup(func() {
			unblockLarge()
			joinProgramAdmissionTestWorker(t, finished)
		})

		// Inputs: 2 large units (1200) and 6 lightweight units (300) under
		// maxPrograms=4, budget=1600. Index 1 (1200) starts first; index 2 (1200)
		// waits at queue head. At most maxPrograms (4) lightweight units may skip
		// ahead of index 2 before the starvation cap halts further backfill.
		go func() {
			defer close(finished)
			runWithWeightedProgramAdmission(
				[]int{1, 2, 2, 1, 1, 1, 1, 1},
				[]int{300, 1200, 1200, 300, 300, 300, 300, 300},
				8,
				4,
				1600,
				func(index int, _ *programReservation) {
					switch index {
					case 1:
						close(largeStarted)
						<-releaseLarge
					case 2:
						secondLargeEntered <- struct{}{}
					default:
						backfilled <- index
					}
				},
			)
		}()

		select {
		case <-largeStarted:
		case <-time.After(5 * time.Second):
			t.Fatal("heaviest Program did not start first")
		}
		for range 4 {
			select {
			case <-backfilled:
			case <-time.After(5 * time.Second):
				t.Fatal("4 lightweight Programs did not backfill alongside in-flight large Program")
			}
		}
		// The 5th and 6th lightweight units must NOT skip ahead once head.skipped == 4.
		select {
		case extra := <-backfilled:
			t.Fatalf("lightweight unit %d bypassed starvation cap (head.skipped >= maxPrograms)", extra)
		case <-secondLargeEntered:
			t.Fatal("second large Program entered while first large Program still held 1200/1600 budget")
		case <-time.After(30 * time.Millisecond):
		}
		unblockLarge()
		select {
		case <-secondLargeEntered:
		case <-time.After(5 * time.Second):
			t.Fatal("second large Program did not enter after first large Program closed")
		}
		for range 2 {
			select {
			case <-backfilled:
			case <-time.After(5 * time.Second):
				t.Fatal("remaining lightweight units did not complete after second large Program")
			}
		}
		joinProgramAdmissionTestWorker(t, finished)
	})

	t.Run("downgradeAfterNative frees Program slot while still bounding memory-exceeding follow-ups", func(t *testing.T) {
		downgraded := make(chan struct{})
		releaseFirst := make(chan struct{})
		unblockFirst := sync.OnceFunc(func() { close(releaseFirst) })
		blockedLargeEntered := make(chan struct{}, 1)
		lightBackfilled := make(chan struct{}, 1)
		finished := make(chan struct{})
		t.Cleanup(func() {
			unblockFirst()
			joinProgramAdmissionTestWorker(t, finished)
		})

		// Under LPT: index 0 (1980) runs first and downgrades to weight 60
		// (releasing its Program slot while activeUnits remains 1). Index 1
		// (1960) exceeds remaining budget (60 + 1960 > 2000) and must NOT bypass
		// memBudget via activeUnits==0, whereas index 2 (900) backfills
		// immediately (60 + 900 <= 2000).
		go func() {
			defer close(finished)
			runWithWeightedProgramAdmission(
				[]int{4, 4, 2},
				[]int{1980, 1960, 900},
				8,
				1, // maxPrograms=1: follow-up Program can only enter because index 0 downgraded.
				2000,
				func(index int, reservation *programReservation) {
					switch index {
					case 0:
						reservation.retainUntilClose(4)
						reservation.ready(4)
						reservation.downgradeAfterNative(1, 60)
						close(downgraded)
						<-releaseFirst
					case 1:
						blockedLargeEntered <- struct{}{}
					case 2:
						lightBackfilled <- struct{}{}
					}
				},
			)
		}()

		select {
		case <-downgraded:
		case <-time.After(5 * time.Second):
			t.Fatal("first unit did not downgrade")
		}
		select {
		case <-lightBackfilled:
		case <-time.After(5 * time.Second):
			t.Fatal("lightweight follow-up remained blocked after first unit downgraded")
		}
		select {
		case <-blockedLargeEntered:
			t.Fatal("1960-weight unit bypassed 2000 memory budget while 60-weight downgraded unit was still active")
		case <-time.After(30 * time.Millisecond):
		}
		unblockFirst()
		select {
		case <-blockedLargeEntered:
		case <-time.After(5 * time.Second):
			t.Fatal("1960-weight unit did not enter after downgraded unit closed")
		}
		joinProgramAdmissionTestWorker(t, finished)
	})

	t.Run("downgradeTypedAfterNative frees Program slot and CPU shards while preserving full memory weight", func(t *testing.T) {
		downgraded := make(chan struct{})
		releaseFirst := make(chan struct{})
		unblockFirst := sync.OnceFunc(func() { close(releaseFirst) })
		heavyEntered := make(chan struct{}, 1)
		lightEntered := make(chan struct{}, 1)
		finished := make(chan struct{})
		t.Cleanup(func() {
			unblockFirst()
			joinProgramAdmissionTestWorker(t, finished)
		})

		// limit=4, maxPrograms=1, memBudget=1600.
		// Index 0 (1000, 4 shards) runs first and downgrades shards 4 -> 1 with
		// 0 reclaimed checkers so holdsProgram=false (freeing the sole Program slot)
		// while full memWeight=1000 stays accounted. Index 1 (700) stays blocked on
		// memBudget (1000 + 700 > 1600), while index 2 (400, 3 shards) backfills
		// on the freed Program slot and 3 freed shards.
		go func() {
			defer close(finished)
			runWithWeightedProgramAdmission(
				[]int{4, 3, 3},
				[]int{1000, 700, 400},
				4,
				1,
				1600,
				func(index int, reservation *programReservation) {
					switch index {
					case 0:
						reservation.retainUntilClose(4)
						reservation.ready(4)
						reservation.downgradeTypedAfterNative(1, 0)
						close(downgraded)
						<-releaseFirst
					case 1:
						heavyEntered <- struct{}{}
					case 2:
						lightEntered <- struct{}{}
					}
				},
			)
		}()

		select {
		case <-downgraded:
		case <-time.After(5 * time.Second):
			t.Fatal("first unit did not downgrade shards")
		}
		select {
		case <-lightEntered:
		case <-time.After(5 * time.Second):
			t.Fatal("lightweight unit did not backfill onto freed Program slot and shards")
		}
		select {
		case <-heavyEntered:
			t.Fatal("700-weight unit bypassed preserved 1000-weight reservation")
		case <-time.After(30 * time.Millisecond):
		}
		unblockFirst()
		select {
		case <-heavyEntered:
		case <-time.After(5 * time.Second):
			t.Fatal("700-weight unit did not enter after first unit closed")
		}
		joinProgramAdmissionTestWorker(t, finished)
	})

	t.Run("oversized queue head allows lightweight backfill during detached plugin tail when no Program is active", func(t *testing.T) {
		firstDowngraded := make(chan struct{})
		releaseFirst := make(chan struct{})
		unblockFirst := sync.OnceFunc(func() { close(releaseFirst) })
		secondOversizedEntered := make(chan struct{}, 1)
		lightBackfilled := make(chan int, 2)
		finished := make(chan struct{})
		t.Cleanup(func() {
			unblockFirst()
			joinProgramAdmissionTestWorker(t, finished)
		})

		// Both oversized units (2200, 2100) exceed memBudget=1650. Once index 0
		// downgrades after native (a.programs == 0, a.activeUnits == 1), index 1
		// (2100) still waits for solo admission, while lightweight units (200)
		// backfill idle Go cores during index 0's detached plugin tail.
		go func() {
			defer close(finished)
			runWithWeightedProgramAdmission(
				[]int{4, 4, 2, 2},
				[]int{2200, 2100, 200, 200},
				8,
				4,
				1650,
				func(index int, reservation *programReservation) {
					switch index {
					case 0:
						reservation.downgradeAfterNative(1, 100)
						close(firstDowngraded)
						<-releaseFirst
					case 1:
						secondOversizedEntered <- struct{}{}
					default:
						lightBackfilled <- index
					}
				},
			)
		}()

		select {
		case <-firstDowngraded:
		case <-time.After(5 * time.Second):
			t.Fatal("first oversized unit did not downgrade")
		}
		for range 2 {
			select {
			case <-lightBackfilled:
			case <-time.After(5 * time.Second):
				t.Fatal("lightweight units did not backfill during detached plugin tail")
			}
		}
		select {
		case <-secondOversizedEntered:
			t.Fatal("second oversized unit entered before first unit's detached plugin tail closed")
		case <-time.After(30 * time.Millisecond):
		}
		unblockFirst()
		select {
		case <-secondOversizedEntered:
		case <-time.After(5 * time.Second):
			t.Fatal("second oversized unit did not enter after detached plugin tail closed")
		}
		joinProgramAdmissionTestWorker(t, finished)
	})

	t.Run("downgraded detached plugin units stay bounded by maxPrograms plus maxDetachedPluginUnits", func(t *testing.T) {
		releaseDetached := make(chan struct{})
		unblockDetached := sync.OnceFunc(func() { close(releaseDetached) })
		capReached := make(chan struct{})
		seventhEntered := make(chan struct{}, 1)
		finished := make(chan struct{})
		t.Cleanup(func() {
			unblockDetached()
			joinProgramAdmissionTestWorker(t, finished)
		})

		const maxPrograms = 4
		const capActiveUnits = maxPrograms + maxDetachedPluginUnits
		var active atomic.Int32
		var signaled atomic.Bool
		estimates := make([]int, capActiveUnits+1)
		weights := make([]int, capActiveUnits+1)
		for i := range estimates {
			estimates[i] = 2
			weights[i] = 96
		}
		go func() {
			defer close(finished)
			runWithWeightedProgramAdmission(
				estimates,
				weights,
				18,
				maxPrograms,
				1650,
				func(index int, reservation *programReservation) {
					if index == capActiveUnits {
						seventhEntered <- struct{}{}
						return
					}
					reservation.downgradeAfterNative(1, 96)
					if active.Add(1) == capActiveUnits && signaled.CompareAndSwap(false, true) {
						close(capReached)
					}
					<-releaseDetached
					active.Add(-1)
				},
			)
		}()

		select {
		case <-capReached:
		case <-time.After(5 * time.Second):
			t.Fatalf("%d downgraded units did not enter", capActiveUnits)
		}
		select {
		case <-seventhEntered:
			t.Fatalf("extra unit bypassed activeUnits cap (%d)", capActiveUnits)
		case <-time.After(30 * time.Millisecond):
		}
		unblockDetached()
		select {
		case <-seventhEntered:
		case <-time.After(5 * time.Second):
			t.Fatal("extra unit did not enter after detached units closed")
		}
		joinProgramAdmissionTestWorker(t, finished)
	})

	t.Run("finishBuild caps concurrent pending Acquires and reconciles thin-root weight upward", func(t *testing.T) {
		twoBuilding := make(chan struct{})
		releaseBuilds := make(chan struct{})
		unblockBuilds := sync.OnceFunc(func() { close(releaseBuilds) })
		thirdEntered := make(chan struct{}, 1)
		releaseNative := make(chan struct{})
		unblockNative := sync.OnceFunc(func() { close(releaseNative) })
		finished := make(chan struct{})
		t.Cleanup(func() {
			unblockBuilds()
			unblockNative()
			joinProgramAdmissionTestWorker(t, finished)
		})

		// maxBuilding=2, maxPrograms=4, memBudget=1750.
		// Three explicit ThinRoot units initially report reference-boosted weight=350
		// (3 * 350 <= 1750), proving maxBuilding=2 gates on ThinRoot even when
		// reference roots raise initial weight above a bare 1-file config. Atomically
		// with releasing its build slot, the first unit to finish building reconciles
		// its weight to 1150 (1150 + 350 + 350 = 1850 > 1750), keeping the 3rd
		// blocked on memBudget until an active unit closes.
		var buildingNow atomic.Int32
		var signaled atomic.Bool
		go func() {
			defer close(finished)
			newProgramAdmissionWithBuildCap(8, 4, 2, 1750).runWithThinRoots(
				[]int{2, 2, 2},
				[]int{350, 350, 350},
				[]bool{true, true, true},
				func(index int, reservation *programReservation) {
					if index == 2 {
						thirdEntered <- struct{}{}
						reservation.finishBuild(1150)
						return
					}
					if buildingNow.Add(1) == 2 && signaled.CompareAndSwap(false, true) {
						close(twoBuilding)
					}
					<-releaseBuilds
					reservation.finishBuild(1150)
					<-releaseNative
				},
			)
		}()

		select {
		case <-twoBuilding:
		case <-time.After(5 * time.Second):
			t.Fatal("first two thin-root units did not enter build")
		}
		select {
		case <-thirdEntered:
			t.Fatal("third thin-root unit bypassed maxBuilding cap")
		case <-time.After(30 * time.Millisecond):
		}
		// As soon as the first unit finishes building and atomically reconciles to
		// 1150 (1150 + 200 >= 1350; + 200 > 1500), the third unit stays blocked.
		unblockBuilds()
		select {
		case <-thirdEntered:
			t.Fatal("third unit bypassed reconciled post-build memory weight")
		case <-time.After(30 * time.Millisecond):
		}
		unblockNative()
		select {
		case <-thirdEntered:
		case <-time.After(5 * time.Second):
			t.Fatal("third unit did not enter after reconciled units closed")
		}
		joinProgramAdmissionTestWorker(t, finished)
	})
}

func TestRunLinterCapsConcurrentProgramsBelowHighGOMAXPROCS(t *testing.T) {
	pinStandardTestMemoryBudget(t)
	previousProcs := runtime.GOMAXPROCS(12)
	t.Cleanup(func() { runtime.GOMAXPROCS(previousProcs) })
	const programCount = maxAdmittedPrograms + 3
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	entered := make(chan struct{}, programCount)
	var active, peak, completed atomic.Int32
	opts, _ := programAdmissionTestOptions(t, programCount, false, func(rule.RuleContext) rule.RuleListeners {
		current := active.Add(1)
		updateProgramAdmissionPeak(&peak, current)
		entered <- struct{}{}
		<-release
		active.Add(-1)
		completed.Add(1)
		return nil
	})
	done := make(chan programAdmissionOutcome, 1)
	finished := make(chan struct{})
	t.Cleanup(func() {
		unblock()
		joinProgramAdmissionTestWorker(t, finished)
	})
	go func() {
		defer close(finished)
		result, err := RunLinter(opts)
		done <- programAdmissionOutcome{result: result, err: err}
	}()
	for range maxAdmittedPrograms {
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatalf("%d independent Programs did not become active", maxAdmittedPrograms)
		}
	}
	select {
	case <-entered:
		t.Fatalf("more than %d Programs entered concurrently despite GOMAXPROCS=12", maxAdmittedPrograms)
	case <-time.After(30 * time.Millisecond):
	}
	unblock()
	select {
	case got := <-done:
		if got.err != nil || got.result == nil || got.result.LintedFileCount != programCount ||
			completed.Load() != programCount || peak.Load() != maxAdmittedPrograms || active.Load() != 0 {
			t.Fatalf("result/error/completed/peak/active = %+v/%v/%d/%d/%d",
				got.result, got.err, completed.Load(), peak.Load(), active.Load())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("admitted and pending Programs did not all complete")
	}
}

type countingRealpathFS struct {
	vfs.FS
	target string
	calls  *atomic.Int32
}

func (f countingRealpathFS) Realpath(path tspath.RootedPath) tspath.RootedPath {
	if path.AsString() == f.target {
		f.calls.Add(1)
	}
	return f.FS.Realpath(path)
}

type blockingRealpathFS struct {
	vfs.FS
	target  string
	armed   *atomic.Bool
	seen    *atomic.Bool
	onEnter func()
	onExit  func()
}

func (f blockingRealpathFS) Realpath(path tspath.RootedPath) tspath.RootedPath {
	if f.armed.Load() && path.AsString() == f.target && f.seen.CompareAndSwap(false, true) {
		f.onEnter()
		defer f.onExit()
	}
	return f.FS.Realpath(path)
}

func TestLoadedProgramWeightCountsTransitiveSourceFiles(t *testing.T) {
	pinStandardTestMemoryBudget(t)
	previousProcs := runtime.GOMAXPROCS(8)
	t.Cleanup(func() { runtime.GOMAXPROCS(previousProcs) })

	const importedCount = 1400
	baseFS := bundled.WrapFS(osvfs.FS())

	// Bundled default libraries (lib.*.d.ts) must not be double-counted on top
	// of typedProgramBaseWeight, while external .d.ts declarations ARE counted
	// without rebuilding default-library paths per file.
	smallVirtual := map[string]string{
		"/virtual-small/index.ts":      "import './ext_0.js';\nimport './ext_1.js';\nexport const small = 1;",
		"/virtual-small/ext_0.d.ts":    "export declare const e0: number;",
		"/virtual-small/ext_1.d.ts":    "export declare const e1: string;",
		"/virtual-small/tsconfig.json": `{"compilerOptions":{"lib":["es2022","dom","dom.iterable"]},"files":["./index.ts"]}`,
	}
	smallFS := hostfs.NewOverlayVFS(baseFS, smallVirtual)
	smallCP, err := hostfs.CreateProgram(false, smallFS, "/virtual-small", "tsconfig.json", hostfs.CreateCompilerHost("/virtual-small", smallFS))
	if err != nil {
		t.Fatalf("CreateProgram small: %v", err)
	}
	smallProg := program.NewFromCompiler(smallCP)
	if len(smallProg.SourceFiles()) < 6 {
		t.Fatalf("expected bundled libs + declarations in SourceFiles, got %d", len(smallProg.SourceFiles()))
	}
	// 1 first-party .ts (8 eighths) + 2 tiny .d.ts (1 eighth each) = 10 eighths -> 2 weighted units;
	// bundled lib.*.d.ts files are excluded completely.
	if got := program.WeightedSourceFileUnits(smallProg); got != 2 {
		t.Fatalf("WeightedSourceFileUnits(1 root + 2 tiny .d.ts + libs) = %d, want 2", got)
	}

	var secondRealpathCalls atomic.Int32
	buildSingleRootLargeProgram := func(prefix string, withDiag bool) (*program.Program, string) {
		dir := "/virtual-transitive-" + prefix
		virtualFiles := make(map[string]string, importedCount+2)
		var imports strings.Builder
		for i := range importedCount {
			dep := fmt.Sprintf("dep_%04d.ts", i)
			content := fmt.Sprintf("export const v%d = %d;", i, i)
			if withDiag && i == 0 {
				content = "export const v0 = ;"
			}
			virtualFiles[tspath.ResolvePath(dir, dep)] = content
			fmt.Fprintf(&imports, "import './%s';\n", strings.TrimSuffix(dep, ".ts"))
		}
		entryPath := tspath.ResolvePath(dir, "index.ts")
		virtualFiles[entryPath] = imports.String() + "export const entry = 1;"
		virtualFiles[tspath.ResolvePath(dir, "tsconfig.json")] = `{"compilerOptions":{"noLib":true},"files":["./index.ts"]}`

		fsys := hostfs.NewOverlayVFS(baseFS, virtualFiles)
		if withDiag {
			fsys = countingRealpathFS{
				FS:     fsys,
				target: tspath.ResolvePath(dir, "dep_0000.ts"),
				calls:  &secondRealpathCalls,
			}
		}
		host := hostfs.CreateCompilerHost(dir, fsys)
		cp, err := hostfs.CreateProgramLenient(false, fsys, dir, "tsconfig.json", host)
		if err != nil {
			t.Fatalf("CreateProgramLenient: %v", err)
		}
		p := program.NewFromCompiler(cp)
		if gotRoots := len(p.RootFileNames()); gotRoots != 1 {
			t.Fatalf("RootFileNames = %d, want 1", gotRoots)
		}
		if gotSources := len(p.SourceFiles()); gotSources != importedCount+1 {
			t.Fatalf("SourceFiles = %d, want %d", gotSources, importedCount+1)
		}
		return p, entryPath
	}

	firstProg, firstEntry := buildSingleRootLargeProgram("a", false)
	secondProg, secondEntry := buildSingleRootLargeProgram("b", true)

	firstEntered := make(chan struct{})
	releaseFirst := make(chan struct{})
	unblockFirst := sync.OnceFunc(func() { close(releaseFirst) })
	secondEntered := make(chan struct{}, 1)
	var active, peak atomic.Int32

	plan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
		Programs:         []*program.Program{firstProg, secondProg},
		TargetsByProgram: [][]string{{firstEntry}, {secondEntry}},
		GetRulesForFile: func(sf *ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name: "native/transitive-weight",
				Run: func(ctx rule.RuleContext) rule.RuleListeners {
					current := active.Add(1)
					updateProgramAdmissionPeak(&peak, current)
					if ctx.SourceFile.FileName().AsString() == firstEntry {
						close(firstEntered)
						<-releaseFirst
					} else {
						secondEntered <- struct{}{}
					}
					active.Add(-1)
					return nil
				},
			}}
		},
	})

	done := make(chan programAdmissionOutcome, 1)
	finished := make(chan struct{})
	t.Cleanup(func() {
		unblockFirst()
		joinProgramAdmissionTestWorker(t, finished)
	})
	go func() {
		defer close(finished)
		res, runErr := RunLinter(RunLinterOptions{LintPlan: plan})
		done <- programAdmissionOutcome{result: res, err: runErr}
	}()

	select {
	case <-firstEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("first Program did not start")
	}
	select {
	case <-secondEntered:
		t.Fatal("second 1,401-source-file Program ran concurrently despite exceeding memory budget")
	case <-time.After(30 * time.Millisecond):
	}
	unblockFirst()
	select {
	case got := <-done:
		if got.err != nil || peak.Load() != 1 {
			t.Fatalf("err=%v peak=%d, want nil and 1", got.err, peak.Load())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("RunLinter did not finish")
	}

	// Exercise runTypeCheckAcrossPrograms directly: hold an exclusive checker on
	// firstProg so its NoEmitDiagnostics blocks, and verify secondProg has not
	// collected its dep_0000.ts syntactic diagnostic (which calls Realpath on
	// dep_0000.ts) until firstProg's checker is released.
	secondRealpathCalls.Store(0)
	_, releaseFirstChecker := firstProg.TypeCheckerForFileExclusive(context.Background(), firstProg.GetSourceFile(firstEntry))
	releaseFirstCheckerOnce := sync.OnceFunc(releaseFirstChecker)
	tcFinished := make(chan struct{})
	tcDone := make(chan error, 1)
	t.Cleanup(func() {
		releaseFirstCheckerOnce()
		joinProgramAdmissionTestWorker(t, tcFinished)
	})
	go func() {
		defer close(tcFinished)
		_, tcErr := RunLinter(RunLinterOptions{
			TypeCheckOnlyPrograms: []*program.Program{firstProg, secondProg},
			TypeCheck:             true,
		})
		tcDone <- tcErr
	}()
	time.Sleep(30 * time.Millisecond)
	if secondRealpathCalls.Load() != 0 {
		t.Fatal("second 1,401-source-file Program ran phased type-check concurrently while first Program was blocked")
	}
	releaseFirstCheckerOnce()
	select {
	case tcErr := <-tcDone:
		if tcErr != nil {
			t.Fatalf("type-check RunLinter: %v", tcErr)
		}
		if secondRealpathCalls.Load() == 0 {
			t.Fatal("expected secondProg diagnostic identity lookup after firstProg completed")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("phased type-check RunLinter did not finish")
	}
}

func TestWeightedProgramAdmissionSkipsBackfillScanWhenSlotsFull(t *testing.T) {
	t.Run("program-slots-full", func(t *testing.T) {
		admission := newProgramAdmission(16, 4, 1650)
		var held []*programReservation
		for range 4 {
			held = append(held, admission.reserveLocked(1, 300, false, false))
		}
		defer func() {
			for _, res := range held {
				res.close()
			}
		}()
		pending := []scheduledProgramTask{
			{index: 4, estimate: 1, weight: 600},
			{index: 5, estimate: 1, weight: 10},
		}
		if _, res, ok := admission.selectNextLocked(&pending); ok || res != nil {
			t.Fatal("selectNextLocked admitted a backfill task while all Program slots were occupied")
		}
		if len(pending) != 2 || pending[0].skipped != 0 {
			t.Fatalf("full Program slots touched queue state: len=%d skipped=%d", len(pending), pending[0].skipped)
		}
	})

	t.Run("shard-slots-full", func(t *testing.T) {
		admission := newProgramAdmission(4, 4, 1650)
		held := admission.reserveLocked(4, 300, false, false)
		defer held.close()

		pending := []scheduledProgramTask{
			{index: 1, estimate: 1, weight: 1500},
			{index: 2, estimate: 1, weight: 10},
		}
		if _, res, ok := admission.selectNextLocked(&pending); ok || res != nil {
			t.Fatal("selectNextLocked admitted a backfill task while all shard slots were occupied")
		}
		if len(pending) != 2 || pending[0].skipped != 0 {
			t.Fatalf("full shard slots touched queue state: len=%d skipped=%d", len(pending), pending[0].skipped)
		}
	})
}

func BenchmarkWeightedProgramAdmissionSlotsFull(b *testing.B) {
	admission := newProgramAdmission(16, 4, 1650)
	var held []*programReservation
	for range 4 {
		held = append(held, admission.reserveLocked(1, 300, false, false))
	}
	defer func() {
		for _, res := range held {
			res.close()
		}
	}()
	pending := make([]scheduledProgramTask, 4096)
	for i := range pending {
		pending[i] = scheduledProgramTask{index: i, estimate: 1, weight: 10}
	}
	pending[0].weight = 600

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if _, _, ok := admission.selectNextLocked(&pending); ok {
			b.Fatal("unexpected admission while slots full")
		}
	}
}

const gib = uint64(1) << 30

func pinStandardTestMemoryBudget(t *testing.T) {
	t.Helper()
	prev := hostMemoryLimit
	hostMemoryLimit = func() sysmem.MemoryLimit {
		return sysmem.MemoryLimit{Bytes: 8 << 30, Known: true}
	}
	t.Cleanup(func() { hostMemoryLimit = prev })
}

func TestComputeProgramSchedulingLimits(t *testing.T) {
	cases := []struct {
		limit       sysmem.MemoryLimit
		procs       int
		wantBudget  int
		wantMaxProg int
	}{
		{sysmem.MemoryLimit{}, 1, defaultProgramMemoryBudget, 1},
		{sysmem.MemoryLimit{}, 8, defaultProgramMemoryBudget, 4},
		{sysmem.MemoryLimit{Bytes: 64 * gib, Known: true, UnresolvedConstraint: true}, 8, constrainedProgramMemoryBudget, 2},
		{sysmem.MemoryLimit{UnresolvedConstraint: true}, 8, constrainedProgramMemoryBudget, 2},
		{sysmem.MemoryLimit{Bytes: 0, Known: true}, 8, constrainedProgramMemoryBudget, 2},
		{sysmem.MemoryLimit{Bytes: 1 * gib, Known: true}, 8, constrainedProgramMemoryBudget, 2},
		{sysmem.MemoryLimit{Bytes: 2 * gib, Known: true}, 1, constrainedProgramMemoryBudget, 1},
		{sysmem.MemoryLimit{Bytes: 4 * gib, Known: true}, 8, constrainedProgramMemoryBudget, 2},
		{sysmem.MemoryLimit{Bytes: 6 * gib, Known: true}, 3, defaultProgramMemoryBudget, 3},
		{sysmem.MemoryLimit{Bytes: 8 * gib, Known: true}, 8, defaultProgramMemoryBudget, 4},
		{sysmem.MemoryLimit{Bytes: 16 * gib, Known: true}, 12, 2333, 4},
		{sysmem.MemoryLimit{Bytes: 32 * gib, Known: true}, 16, 3300, 5},
		{sysmem.MemoryLimit{Bytes: 64 * gib, Known: true}, 18, 4666, 6},
		{sysmem.MemoryLimit{Bytes: 128 * gib, Known: true}, 18, 6600, 8},
	}
	for _, tc := range cases {
		gotBudget, gotProg := computeProgramSchedulingLimits(tc.limit, tc.procs)
		if gotBudget != tc.wantBudget || gotProg != tc.wantMaxProg {
			t.Errorf("computeProgramSchedulingLimits(%+v, procs=%d) = (%d, %d), want (%d, %d)",
				tc.limit, tc.procs, gotBudget, gotProg, tc.wantBudget, tc.wantMaxProg)
		}
	}
	// Very high memory continues growing smoothly without a hardcoded tier cliff
	// while remaining bounded by GOMAXPROCS.
	hugeBudget, hugeProgs := computeProgramSchedulingLimits(sysmem.MemoryLimit{Bytes: math.MaxUint64, Known: true}, 18)
	if hugeBudget <= 6600 || hugeProgs != 18 {
		t.Errorf("computeProgramSchedulingLimits(MaxUint64, 18) = (%d, %d), want (>6600, 18)", hugeBudget, hugeProgs)
	}
}

func TestConstrainedMemoryLimitCapsConcurrentProgramsAtTwo(t *testing.T) {
	prevLimit := hostMemoryLimit
	hostMemoryLimit = func() sysmem.MemoryLimit {
		return sysmem.MemoryLimit{Bytes: 2 * gib, Known: true}
	}
	t.Cleanup(func() { hostMemoryLimit = prevLimit })

	prevProcs := runtime.GOMAXPROCS(8)
	t.Cleanup(func() { runtime.GOMAXPROCS(prevProcs) })

	twoAdmitted := make(chan struct{})
	markTwo := sync.OnceFunc(func() { close(twoAdmitted) })
	releaseFirstWave := make(chan struct{})
	unblockFirstWave := sync.OnceFunc(func() { close(releaseFirstWave) })
	thirdEntered := make(chan struct{}, 1)
	finished := make(chan struct{})
	t.Cleanup(func() {
		unblockFirstWave()
		joinProgramAdmissionTestWorker(t, finished)
	})

	var active atomic.Int32
	var peak atomic.Int32
	var completed atomic.Int32
	loads := make([]GenerationLoad, 4)
	for i := range loads {
		idx := i
		loads[i] = GenerationLoad{
			TargetCount:   1,
			RootFileCount: 10,
			CheckerCount:  1,
			Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
				cur := active.Add(1)
				for {
					prev := peak.Load()
					if cur <= prev || peak.CompareAndSwap(prev, cur) {
						break
					}
				}
				if cur == 2 {
					markTwo()
				}
				if idx >= 2 {
					select {
					case thirdEntered <- struct{}{}:
					default:
					}
				}
				cp, paths := createTestProgramWithFilesAndCompilerOptions(
					t,
					map[string]string{"index.ts": "export const x = 1;"},
					`{"noLib":true}`,
				)
				return Generation{
					Native: NativeGeneration{
						Programs:         wrapTestPrograms(cp),
						TargetsByProgram: [][]string{{paths["index.ts"]}},
						RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
							return []rule.ConfiguredRule{{
								Name: "native/hold",
								Run: func(rule.RuleContext) rule.RuleListeners {
									<-releaseFirstWave
									completed.Add(1)
									return nil
								},
							}}
						},
					},
					Target: TargetProjection{
						ReadText: func(_ string, source ast.SourceFileLike) (string, error) { return source.Text(), nil },
					},
				}, func() { active.Add(-1) }, nil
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
	case <-twoAdmitted:
	case <-time.After(5 * time.Second):
		t.Fatal("did not admit 2 Programs concurrently under 2 GiB limit")
	}
	select {
	case <-thirdEntered:
		t.Fatal("admitted a 3rd concurrent Program under 2 GiB constrained limit")
	case <-time.After(30 * time.Millisecond):
	}
	unblockFirstWave()
	if err := <-done; err != nil {
		t.Fatalf("RunPipeline: %v", err)
	}
	if got := completed.Load(); got != 4 {
		t.Fatalf("completed Programs = %d, want 4", got)
	}
	if got := peak.Load(); got != 2 {
		t.Fatalf("peak concurrent Programs under 2 GiB limit = %d, want 2", got)
	}
}

func TestSingleThreadedPipelineSkipsMemoryLimitProbe(t *testing.T) {
	prevLimit := hostMemoryLimit
	var probes atomic.Int32
	hostMemoryLimit = func() sysmem.MemoryLimit {
		probes.Add(1)
		return sysmem.MemoryLimit{Bytes: 8 * gib, Known: true}
	}
	t.Cleanup(func() { hostMemoryLimit = prevLimit })

	loads := make([]GenerationLoad, 4)
	for i := range loads {
		loads[i] = GenerationLoad{
			TargetCount:   1,
			RootFileCount: 1,
			CheckerCount:  1,
			Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
				cp, paths := createTestProgramWithFilesAndCompilerOptions(
					t,
					map[string]string{"index.ts": "export const x = 1;"},
					`{"noLib":true}`,
				)
				return Generation{
					Native: NativeGeneration{
						Programs:         wrapTestPrograms(cp),
						TargetsByProgram: [][]string{{paths["index.ts"]}},
						SingleThreaded:   true,
						RulesForFile:     func(*ast.SourceFile) []rule.ConfiguredRule { return nil },
					},
					Target: TargetProjection{
						ReadText: func(_ string, source ast.SourceFileLike) (string, error) { return source.Text(), nil },
					},
				}, nil, nil
			},
		}
	}

	if _, err := RunPipeline(
		context.Background(),
		NewLintRequest(
			pipelinePlanProvider{plan: GenerationPlan{Loads: loads, SingleThreaded: true}},
			ObservationPolicy{ProgramExecution: ProgramComplete},
			nil,
		),
	); err != nil {
		t.Fatalf("RunPipeline: %v", err)
	}
	if got := probes.Load(); got != 0 {
		t.Fatalf("SingleThreaded pipeline probed hostMemoryLimitBytes %d times, want 0", got)
	}
}

func TestCheckerFreeWeightSizingAndStreamedShardCap(t *testing.T) {
	// 50 large JS files (200k total syntax weight) must scale across all 8 cores
	// instead of being serialized onto 1 worker by fileCount/32.
	if got := checkerFreeLintWorkerCountByWeight(50, 200_000, 8); got != 8 {
		t.Fatalf("checkerFreeLintWorkerCountByWeight(50, 200k, 8) = %d, want 8", got)
	}
	// A single giant file can never use more than 1 worker.
	if got := checkerFreeLintWorkerCountByWeight(1, 500_000, 8); got != 1 {
		t.Fatalf("checkerFreeLintWorkerCountByWeight(1, 500k, 8) = %d, want 1", got)
	}
	// Streamed fair shard cap removes the 192->193 inverted scaling cliff:
	// 2 active batches on 16 cores each get up to 8 shards (16 total) instead of 4.
	if got := streamedCheckerFreeShardCap(2, 4, 16); got != 8 {
		t.Fatalf("streamedCheckerFreeShardCap(2, 4, 16) = %d, want 8", got)
	}
	if got := streamedCheckerFreeShardCap(6, 4, 16); got != 4 {
		t.Fatalf("streamedCheckerFreeShardCap(6, 4, 16) = %d, want 4", got)
	}
	if got := streamedCheckerFreeShardCap(6, 4, 32); got != 8 {
		t.Fatalf("streamedCheckerFreeShardCap(6, 4, 32) = %d, want 8", got)
	}
	if got := streamedCheckerFreeShardCap(4, 2, 2); got != 1 {
		t.Fatalf("streamedCheckerFreeShardCap(4, 2, 2) = %d, want 1", got)
	}
}

func TestCheckerFreeDynamicWorkStealingDeterministicDiagnosticOrder(t *testing.T) {
	prevProcs := runtime.GOMAXPROCS(4)
	t.Cleanup(func() { runtime.GOMAXPROCS(prevProcs) })

	// Create 64 files where the last file is much larger than the rest so
	// descending-weight dynamic stealing processes it first while output
	// diagnostics must still emit in exact original file index order.
	const fileCount = 64
	dir := t.TempDir()
	files := make(map[string]string, fileCount)
	names := make([]string, 0, fileCount)
	for i := range fileCount {
		rel := fmt.Sprintf("file_%03d.ts", i)
		var body string
		if i == fileCount-1 {
			var b strings.Builder
			for j := range 200 {
				fmt.Fprintf(&b, "const giant_%d = %d;\n", j, j)
			}
			body = b.String()
		} else {
			body = fmt.Sprintf("const x_%d = %d;\n", i, i)
		}
		files[rel] = body
		names = append(names, norm(dir, rel))
	}
	writeTestFiles(t, dir, files)

	prog, err := program.NewFromRoots(program.RootOptions{
		RootFileNames:   names,
		Host:            hostfs.CreateCompilerHost(dir, osvfs.FS()),
		CompilerOptions: program.SourceOnlyCompilerOptions(),
	})
	if err != nil {
		t.Fatalf("NewFromRoots: %v", err)
	}
	runRule := func(ctx rule.RuleContext) rule.RuleListeners {
		ctx.ReportRange(core.NewTextRange(0, 5), rule.RuleMessage{Description: ctx.SourceFile.FileName().AsString()})
		return nil
	}
	gen := Generation{
		Native: NativeGeneration{
			Programs:         []*program.Program{prog},
			TargetsByProgram: [][]string{names},
			RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{Name: "native/order", Run: runRule}}
			},
		},
		Target: TargetProjection{
			ReadText: func(_ string, s ast.SourceFileLike) (string, error) { return s.Text(), nil },
		},
	}

	for attempt := range 5 {
		res, err := RunPipeline(context.Background(), NewLintRequest(pipelineTestProvider(gen, nil), ObservationPolicy{}, nil))
		if err != nil {
			t.Fatalf("attempt %d RunPipeline: %v", attempt, err)
		}
		diags := res.Observation.Native.Diagnostics
		if len(diags) != fileCount {
			t.Fatalf("attempt %d diagnostics = %d, want %d", attempt, len(diags), fileCount)
		}
		for i, d := range diags {
			if d.FilePath != names[i] {
				t.Fatalf("attempt %d diag[%d].FilePath = %q, want %q (deterministic original index order)", attempt, i, d.FilePath, names[i])
			}
		}
	}
}

func TestPrepareLintPlanDynamicWorkStealingDeterministicSyntaxOrder(t *testing.T) {
	prevProcs := runtime.GOMAXPROCS(4)
	t.Cleanup(func() { runtime.GOMAXPROCS(prevProcs) })

	const fileCount = 32
	dir := t.TempDir()
	files := make(map[string]string, fileCount)
	names := make([]string, 0, fileCount)
	for i := range fileCount {
		rel := fmt.Sprintf("broken_%02d.ts", i)
		files[rel] = fmt.Sprintf("const x_%d = ;\n", i)
		names = append(names, norm(dir, rel))
	}
	writeTestFiles(t, dir, files)
	prog, err := program.NewFromRoots(program.RootOptions{
		RootFileNames:   names,
		Host:            hostfs.CreateCompilerHost(dir, osvfs.FS()),
		CompilerOptions: program.SourceOnlyCompilerOptions(),
	})
	if err != nil {
		t.Fatalf("NewFromRoots: %v", err)
	}

	for attempt := range 5 {
		plan, err := PrepareLintPlan(PrepareLintPlanOptions{
			Programs:         []*program.Program{prog},
			TargetsByProgram: [][]string{names},
			GetRulesForFile:  func(*ast.SourceFile) []rule.ConfiguredRule { return nil },
		})
		if err != nil {
			t.Fatalf("attempt %d PrepareLintPlan: %v", attempt, err)
		}
		diags := plan.SyntacticDiagnostics(false)
		if len(diags) < fileCount {
			t.Fatalf("attempt %d syntactic diagnostics = %d, want >= %d", attempt, len(diags), fileCount)
		}
		seen := make([]string, 0, fileCount)
		for _, d := range diags {
			if len(seen) == 0 || seen[len(seen)-1] != d.FilePath {
				seen = append(seen, d.FilePath)
			}
		}
		if !slices.Equal(seen, names) {
			t.Fatalf("attempt %d syntactic diagnostic file order diverged:\ngot:  %v\nwant: %v", attempt, seen[:min(5, len(seen))], names[:5])
		}
	}
}

func TestMaxConcurrentThinRootBuildsScalesWithMemoryHeadroom(t *testing.T) {
	cases := []struct {
		memBudget   int
		maxPrograms int
		want        int
	}{
		{constrainedProgramMemoryBudget, 2, 1},
		{defaultProgramMemoryBudget, 4, 2},
		{2580, 5, 3},
		{3250, 6, 4},
		{4096, 8, 4},
		{5160, 10, 4},
		{4096, 3, 3},
		{4096, 1, 1},
	}
	for _, tc := range cases {
		if got := maxConcurrentThinRootBuilds(tc.memBudget, tc.maxPrograms); got != tc.want {
			t.Errorf("maxConcurrentThinRootBuilds(%d, %d) = %d, want %d", tc.memBudget, tc.maxPrograms, got, tc.want)
		}
	}
}

func TestRunLinterScalesConcurrentProgramsOnHighResourceHost(t *testing.T) {
	prevLimit := hostMemoryLimit
	hostMemoryLimit = func() sysmem.MemoryLimit {
		return sysmem.MemoryLimit{Bytes: 64 * gib, Known: true}
	}
	t.Cleanup(func() { hostMemoryLimit = prevLimit })

	previousProcs := runtime.GOMAXPROCS(16)
	t.Cleanup(func() { runtime.GOMAXPROCS(previousProcs) })

	t.Run("typed-programs-scale-to-host-concurrency", func(t *testing.T) {
		const wantConcurrency = 6
		const programCount = wantConcurrency + 3
		release := make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		entered := make(chan struct{}, programCount)
		var active, peak, completed atomic.Int32
		programs := make([]*program.Program, programCount)
		targets := make([][]string, programCount)
		for i := range programCount {
			cp, paths := createTestProgramWithFilesAndCompilerOptions(
				t,
				map[string]string{fmt.Sprintf("p%02d.ts", i): "export const value = 1;"},
				`{"noLib":true}`,
			)
			programs[i] = wrapTestPrograms(cp)[0]
			targets[i] = []string{paths[fmt.Sprintf("p%02d.ts", i)]}
		}
		plan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
			Programs: programs, TargetsByProgram: targets,
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name: "native/program-admission",
					Run: func(rule.RuleContext) rule.RuleListeners {
						current := active.Add(1)
						updateProgramAdmissionPeak(&peak, current)
						entered <- struct{}{}
						<-release
						active.Add(-1)
						completed.Add(1)
						return nil
					},
				}}
			},
		})
		done := make(chan programAdmissionOutcome, 1)
		finished := make(chan struct{})
		t.Cleanup(func() {
			unblock()
			joinProgramAdmissionTestWorker(t, finished)
		})
		go func() {
			defer close(finished)
			result, err := RunLinter(RunLinterOptions{LintPlan: plan})
			done <- programAdmissionOutcome{result: result, err: err}
		}()
		for range wantConcurrency {
			select {
			case <-entered:
			case <-time.After(5 * time.Second):
				t.Fatalf("%d independent typed Programs did not become active on 64 GiB / 16 CPU host", wantConcurrency)
			}
		}
		select {
		case <-entered:
			t.Fatalf("more than %d typed Programs entered concurrently on 64 GiB / 16 CPU host", wantConcurrency)
		case <-time.After(30 * time.Millisecond):
		}
		unblock()
		select {
		case got := <-done:
			if got.err != nil || got.result == nil || got.result.LintedFileCount != programCount ||
				completed.Load() != programCount || peak.Load() != wantConcurrency || active.Load() != 0 {
				t.Fatalf("result/error/completed/peak/active = %+v/%v/%d/%d/%d",
					got.result, got.err, completed.Load(), peak.Load(), active.Load())
			}
		case <-time.After(5 * time.Second):
			t.Fatal("admitted and pending typed Programs did not all complete")
		}
	})

	t.Run("untyped-programs-stay-capped-at-maxAdmittedPrograms", func(t *testing.T) {
		const programCount = 8
		release := make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		entered := make(chan struct{}, programCount)
		var active, peak, completed atomic.Int32
		opts, _ := programAdmissionTestOptions(t, programCount, false, func(rule.RuleContext) rule.RuleListeners {
			current := active.Add(1)
			updateProgramAdmissionPeak(&peak, current)
			entered <- struct{}{}
			<-release
			active.Add(-1)
			completed.Add(1)
			return nil
		})
		done := make(chan programAdmissionOutcome, 1)
		finished := make(chan struct{})
		t.Cleanup(func() {
			unblock()
			joinProgramAdmissionTestWorker(t, finished)
		})
		go func() {
			defer close(finished)
			result, err := RunLinter(opts)
			done <- programAdmissionOutcome{result: result, err: err}
		}()
		for range maxAdmittedPrograms {
			select {
			case <-entered:
			case <-time.After(5 * time.Second):
				t.Fatalf("%d untyped Programs did not become active", maxAdmittedPrograms)
			}
		}
		select {
		case <-entered:
			t.Fatalf("more than %d untyped Programs entered concurrently on 64 GiB / 16 CPU host", maxAdmittedPrograms)
		case <-time.After(30 * time.Millisecond):
		}
		unblock()
		select {
		case got := <-done:
			if got.err != nil || got.result == nil || got.result.LintedFileCount != programCount ||
				completed.Load() != programCount || peak.Load() != maxAdmittedPrograms || active.Load() != 0 {
				t.Fatalf("result/error/completed/peak/active = %+v/%v/%d/%d/%d",
					got.result, got.err, completed.Load(), peak.Load(), active.Load())
			}
		case <-time.After(5 * time.Second):
			t.Fatal("admitted and pending untyped Programs did not all complete")
		}
	})
}

func TestSourceFileWeightEighthsPricingAndConstrainedProtection(t *testing.T) {
	if got := program.ExternalDeclarationWeightEighths(nil); got != 0 {
		t.Fatalf("ExternalDeclarationWeightEighths(nil) = %d, want 0", got)
	}
	if got := program.SourceFileWeightUnitsFromEighths(0); got != 0 {
		t.Fatalf("SourceFileWeightUnitsFromEighths(0) = %d, want 0", got)
	}

	impl := &ast.SourceFile{IsDeclarationFile: false, NodeCount: 10}
	if got := program.ExternalDeclarationWeightEighths(impl); got != 8 {
		t.Fatalf("implementation file weight = %d eighths, want 8 (1.0 unit)", got)
	}

	tinyDecl := &ast.SourceFile{IsDeclarationFile: true, NodeCount: 10}
	if got := program.ExternalDeclarationWeightEighths(tinyDecl); got != 1 {
		t.Fatalf("tiny declaration file weight = %d eighths, want 1 (0.125 unit)", got)
	}

	mediumDecl := &ast.SourceFile{IsDeclarationFile: true, NodeCount: 1_000}
	if got := program.ExternalDeclarationWeightEighths(mediumDecl); got != 3 {
		t.Fatalf("1,000-node declaration file weight = %d eighths, want 3", got)
	}

	giantDecl := &ast.SourceFile{IsDeclarationFile: true, NodeCount: 300_000}
	if got := program.ExternalDeclarationWeightEighths(giantDecl); got != 601 {
		t.Fatalf("300,000-node declaration file weight = %d eighths, want 601", got)
	}

	// 10,000 tiny .d.ts stubs still weigh 1,250 units (+150 base = 1,400 > 1,200),
	// keeping constrained 2-4 GiB containers strictly protected from concurrent overload.
	stubUnits := program.SourceFileWeightUnitsFromEighths(10_000 * program.ExternalDeclarationWeightEighths(tinyDecl))
	if stubUnits != 1250 {
		t.Fatalf("10,000 tiny .d.ts stubs = %d units, want 1250", stubUnits)
	}
	if weight := estimateProgramMemoryWeight(true, stubUnits, 1, 1); weight <= constrainedProgramMemoryBudget {
		t.Fatalf("10,000-stub typed Program weight = %d, want > constrained budget %d", weight, constrainedProgramMemoryBudget)
	}

	// Shared liveASTs accounting charges weighted external .d.ts ASTs once across
	// concurrent Programs and transfers base pool ownership cleanly on close.
	sharedDecls := make([]*ast.SourceFile, 960)
	for i := range sharedDecls {
		sharedDecls[i] = &ast.SourceFile{IsDeclarationFile: true, NodeCount: 10}
	}
	ownA := &ast.SourceFile{IsDeclarationFile: false, NodeCount: 10}
	ownB := &ast.SourceFile{IsDeclarationFile: false, NodeCount: 10}
	astsA := packProgramWeightASTs([]*ast.SourceFile{ownA}, sharedDecls)
	astsB := packProgramWeightASTs([]*ast.SourceFile{ownB}, sharedDecls)

	weightA := estimateProgramMemoryWeight(true, program.SourceFileWeightUnitsFromEighths(8+960), 1, 1) // 150 + 121 = 271
	weightB := estimateProgramMemoryWeight(true, program.SourceFileWeightUnitsFromEighths(8+960), 1, 1) // 150 + 121 = 271
	if weightA != 271 || weightB != 271 {
		t.Fatalf("solo weights = (%d, %d), want (271, 271)", weightA, weightB)
	}

	admission := newProgramAdmission(8, 4, defaultProgramMemoryBudget)
	admission.mu.Lock()
	resA := admission.reserveLocked(1, 500, false, false)
	resB := admission.reserveLocked(1, 500, false, false)
	admission.mu.Unlock()

	resA.finishBuildWithASTs(weightA, astsA)
	resB.finishBuildWithASTs(weightB, astsB)
	admission.mu.Lock()
	// Solo pool = (7 * 968) / 64 = 105, private = 271 - 105 = 166 each.
	// Combined unique eighths = 8 + 8 + 960 = 976 -> pool = (7 * 976) / 64 = 106.
	// Combined memUsed = 166 + 166 + 106 = 438 (vs 542 without deduplication).
	combined := admission.memUsedLocked()
	admission.mu.Unlock()
	if combined != 438 {
		t.Fatalf("combined shared external .d.ts memUsed = %d, want 438", combined)
	}

	resA.close()
	admission.mu.Lock()
	afterAClose := admission.memUsedLocked()
	admission.mu.Unlock()
	if afterAClose != weightB {
		t.Fatalf("memUsed after A closed = %d, want exact solo weight %d", afterAClose, weightB)
	}
	resB.close()

	// Mixed ownership: Program C holds 160 declaration files as first-party roots
	// (full 8 eighths each -> 160 units), while Program D holds the exact same
	// *ast.SourceFile pointers as external declarations (1 eighth each -> 20 units).
	// When C closes first, pool ownership transitions cleanly from 160 -> 20 units
	// leaving D at its exact solo weight without drift.
	mixedDecls := make([]*ast.SourceFile, 160)
	for i := range mixedDecls {
		mixedDecls[i] = &ast.SourceFile{IsDeclarationFile: true, NodeCount: 10}
	}
	weightC := estimateProgramMemoryWeight(true, 160, 1, 1) // 310
	weightD := estimateProgramMemoryWeight(true, 20, 1, 1)  // 170
	admission.mu.Lock()
	resC := admission.reserveLocked(1, 310, false, false)
	resD := admission.reserveLocked(1, 170, false, false)
	admission.mu.Unlock()
	resC.finishBuildWithASTs(weightC, mixedDecls)
	resD.finishBuildWithASTs(weightD, packProgramWeightASTs(nil, mixedDecls))
	resC.close()
	admission.mu.Lock()
	afterCClose := admission.memUsedLocked()
	admission.mu.Unlock()
	if afterCClose != weightD {
		t.Fatalf("mixed ownership memUsed after first-party C closed = %d, want exact external D solo weight %d", afterCClose, weightD)
	}
	resD.close()
	admission.mu.Lock()
	afterAllClosed := admission.memUsedLocked()
	remainingLive := len(admission.liveASTs)
	admission.mu.Unlock()
	if afterAllClosed != 0 || remainingLive != 0 {
		t.Fatalf("after all closed: memUsed=%d liveASTs=%d, want 0/0", afterAllClosed, remainingLive)
	}
}

func TestProgramAdmissionCheckerMemoryBudget(t *testing.T) {
	const (
		mib          = uint64(1) << 20
		budget512MiB = 512 * mib
		cost308MiB   = 308 * mib
		cost700MiB   = 700 * mib
	)

	t.Run("serializes two 308 MiB checkers under 512 MiB budget and stays idempotent", func(t *testing.T) {
		admission := newProgramAdmissionWithCheckerBudget(4, 2, constrainedProgramMemoryBudget, budget512MiB)
		admission.mu.Lock()
		resA := admission.reserveLocked(1, 500, false, false)
		resB := admission.reserveLocked(1, 500, false, false)
		admission.mu.Unlock()
		defer resB.close()

		if err := resA.acquireCheckerMemory(context.Background(), cost308MiB, cost308MiB); err != nil {
			t.Fatalf("resA acquireCheckerMemory: %v", err)
		}
		// Idempotent re-acquire by the same reservation must not block or double-charge.
		if err := resA.acquireCheckerMemory(context.Background(), cost308MiB, cost308MiB); err != nil {
			t.Fatalf("resA re-acquireCheckerMemory: %v", err)
		}
		admission.mu.Lock()
		used := admission.checkerMemUsed
		admission.mu.Unlock()
		if used != cost308MiB {
			t.Fatalf("checkerMemUsed after idempotent re-acquire = %d, want %d", used, cost308MiB)
		}

		bAcquired := make(chan error, 1)
		go func() {
			bAcquired <- resB.acquireCheckerMemory(context.Background(), cost308MiB, cost308MiB)
		}()
		select {
		case err := <-bAcquired:
			t.Fatalf("resB bypassed 512 MiB checker budget while resA held 308 MiB (err=%v)", err)
		case <-time.After(30 * time.Millisecond):
		}

		resA.close()
		select {
		case err := <-bAcquired:
			if err != nil {
				t.Fatalf("resB acquireCheckerMemory after resA closed: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("resB did not wake after resA released checker memory")
		}
	})

	t.Run("oversized single project makes forward progress while blocking second project", func(t *testing.T) {
		admission := newProgramAdmissionWithCheckerBudget(4, 2, constrainedProgramMemoryBudget, budget512MiB)
		admission.mu.Lock()
		resBig := admission.reserveLocked(1, 500, false, false)
		resSmall := admission.reserveLocked(1, 100, false, false)
		admission.mu.Unlock()
		defer resSmall.close()

		if err := resBig.acquireCheckerMemory(context.Background(), cost700MiB, cost700MiB); err != nil {
			t.Fatalf("oversized single project blocked instead of making forward progress: %v", err)
		}
		smallAcquired := make(chan error, 1)
		go func() {
			smallAcquired <- resSmall.acquireCheckerMemory(context.Background(), 64*mib, 64*mib)
		}()
		select {
		case err := <-smallAcquired:
			t.Fatalf("second project entered while oversized project held 700 MiB (err=%v)", err)
		case <-time.After(30 * time.Millisecond):
		}
		resBig.close()
		select {
		case err := <-smallAcquired:
			if err != nil {
				t.Fatalf("second project failed after oversized project closed: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("second project did not wake after oversized project closed")
		}
	})

	t.Run("partial release on typed downgrade wakes waiting project and cancellation unblocks promptly", func(t *testing.T) {
		admission := newProgramAdmissionWithCheckerBudget(8, 2, constrainedProgramMemoryBudget, budget512MiB)
		admission.mu.Lock()
		resA := admission.reserveLocked(4, 500, false, false)
		resB := admission.reserveLocked(1, 200, false, false)
		resC := admission.reserveLocked(1, 200, false, false)
		admission.mu.Unlock()
		defer resA.close()
		defer resB.close()
		defer resC.close()

		// resA holds 4 checkers × 100 MiB = 400 MiB; resB wants 200 MiB (400 + 200 > 512).
		if err := resA.acquireCheckerMemory(context.Background(), 400*mib, 100*mib); err != nil {
			t.Fatalf("resA acquire: %v", err)
		}
		bAcquired := make(chan error, 1)
		go func() {
			bAcquired <- resB.acquireCheckerMemory(context.Background(), 200*mib, 200*mib)
		}()
		ctx, cancel := context.WithCancel(context.Background())
		cAcquired := make(chan error, 1)
		go func() {
			cAcquired <- resC.acquireCheckerMemory(ctx, 300*mib, 300*mib)
		}()
		select {
		case err := <-bAcquired:
			t.Fatalf("resB entered early: %v", err)
		case <-time.After(25 * time.Millisecond):
		}

		// Canceling resC's context unblocks it immediately with context.Canceled.
		cancel()
		select {
		case err := <-cAcquired:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("canceled waiter err = %v, want context.Canceled", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("canceled waiter did not unblock")
		}

		// Shrinking resA from 4 -> 1 checkers releases 300 MiB (leaving 100 MiB),
		// immediately waking resB (100 + 200 = 300 MiB <= 512 MiB).
		resA.downgradeTypedAfterNativeWithShrunk(1, 0, []programCheckerShrink{{
			releasedBytes:     300 * mib,
			materializedBytes: 300 * mib,
			anchorBytes:       100 * mib,
		}})
		select {
		case err := <-bAcquired:
			if err != nil {
				t.Fatalf("resB after partial release: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("resB did not wake after resA shrunk from 4 checkers to 1")
		}
	})

	t.Run("typed downgrade preserves anchor reservation when native reserved fewer lazy slots", func(t *testing.T) {
		admission := newProgramAdmissionWithCheckerBudget(8, 2, constrainedProgramMemoryBudget, 512*mib)
		admission.mu.Lock()
		resA := admission.reserveLocked(4, 500, false, false)
		resB := admission.reserveLocked(1, 200, false, false)
		admission.mu.Unlock()
		defer resA.close()
		defer resB.close()

		// Native lint lazily reserved 1 active slot (100 MiB) out of 4 configured slots;
		// sibling resB fills the remaining 412 MiB of the 512 MiB budget.
		if err := resA.acquireCheckerMemory(t.Context(), 100*mib, 100*mib); err != nil {
			t.Fatalf("resA acquire: %v", err)
		}
		if err := resB.acquireCheckerMemory(t.Context(), 412*mib, 412*mib); err != nil {
			t.Fatalf("resB acquire: %v", err)
		}

		// Shrinking a 4-slot pool to 1 reports 300 MiB dropped, but retaining
		// anchorBytes=100 MiB must keep resA at 100 MiB instead of dropping
		// to 0 and forcing a blocking re-acquire behind resB.
		resA.downgradeTypedAfterNativeWithShrunk(1, 0, []programCheckerShrink{{
			releasedBytes:     300 * mib,
			materializedBytes: 100 * mib,
			anchorBytes:       100 * mib,
		}})
		admission.mu.Lock()
		aBytes := resA.checkerMemBytes
		used := admission.checkerMemUsed
		admission.mu.Unlock()
		if aBytes != 100*mib || used != 512*mib {
			t.Fatalf("after 1-slot lazy downgrade: resA=%d used=%d, want %d and %d", aBytes, used, 100*mib, 512*mib)
		}
		if err := resA.acquireCheckerMemory(t.Context(), 100*mib, 100*mib); err != nil {
			t.Fatalf("idempotent post-downgrade acquire blocked/failed: %v", err)
		}

		// With 2 lazy slots reserved (200 MiB) and 300 MiB dropped, downgrade
		// releases only the excess 100 MiB above anchorBytes=100 MiB.
		admission2 := newProgramAdmissionWithCheckerBudget(8, 2, constrainedProgramMemoryBudget, 512*mib)
		admission2.mu.Lock()
		resTwo := admission2.reserveLocked(4, 500, false, false)
		resZero := admission2.reserveLocked(1, 200, false, false)
		admission2.mu.Unlock()
		defer resTwo.close()
		defer resZero.close()

		if err := resTwo.acquireCheckerMemory(t.Context(), 200*mib, 100*mib); err != nil {
			t.Fatalf("resTwo acquire: %v", err)
		}
		resTwo.downgradeTypedAfterNativeWithShrunk(1, 0, []programCheckerShrink{{
			releasedBytes:     300 * mib,
			materializedBytes: 200 * mib,
			anchorBytes:       100 * mib,
		}})
		admission2.mu.Lock()
		twoBytes := resTwo.checkerMemBytes
		twoUsed := admission2.checkerMemUsed
		admission2.mu.Unlock()
		if twoBytes != 100*mib || twoUsed != 100*mib {
			t.Fatalf("after 2-slot lazy downgrade: resTwo=%d used=%d, want %d and %d", twoBytes, twoUsed, 100*mib, 100*mib)
		}

		// Pure typed-plugin runs (0 native checker bytes) stay at 0 on downgrade
		// and acquire the anchor checker normally afterward.
		resZero.downgradeTypedAfterNativeWithShrunk(1, 0, []programCheckerShrink{{
			releasedBytes:     300 * mib,
			materializedBytes: 0,
			anchorBytes:       100 * mib,
		}})
		admission2.mu.Lock()
		zeroBytes := resZero.checkerMemBytes
		admission2.mu.Unlock()
		if zeroBytes != 0 {
			t.Fatalf("pure typed-plugin downgrade changed checkerMemBytes to %d, want 0", zeroBytes)
		}
		if err := resZero.acquireCheckerMemory(t.Context(), 100*mib, 100*mib); err != nil {
			t.Fatalf("pure typed-plugin post-downgrade acquire: %v", err)
		}
	})
}

func TestRunTypeCheckAcrossProgramsEnforcesCheckerMemoryBudget(t *testing.T) {
	const (
		limitBytes   = 1 * gib // 1 GiB -> 256 MiB checker budget
		extDTSCount  = 3071    // 1 root + 3,071 .d.ts = 3,072 files -> 535 weight units, 176 MiB/checker
		graphFiles   = 1 + extDTSCount
		wantPerCheck = uint64(32<<20) + uint64(graphFiles)*uint64(48<<10) // 176 MiB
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

	sharedRoot := "/typecheck-checker-budget"
	baseFiles := make(map[string]string, extDTSCount+3)
	var imports strings.Builder
	for i := range extDTSCount {
		rel := fmt.Sprintf("node_modules/lib/d%d.d.ts", i)
		content := fmt.Sprintf("export declare const x%d: number;\n", i)
		if i == 0 {
			content = "declare global { interface Array<T> {} interface Boolean {} interface CallableFunction {} interface Function {} interface IArguments {} interface NewableFunction {} interface Number {} interface Object {} interface RegExp {} interface String {} }\n" + content
		}
		baseFiles[tspath.ResolvePath(sharedRoot, rel)] = content
		fmt.Fprintf(&imports, "import 'lib/d%d';\n", i)
	}
	baseFiles[tspath.ResolvePath(sharedRoot, "node_modules/lib/package.json")] = `{"name":"lib","version":"1.0.0"}`

	type symmetricTypeCheckGate struct {
		armed         atomic.Bool
		active        atomic.Int32
		peak          atomic.Int32
		entered       atomic.Int32
		firstEntered  chan struct{}
		secondEntered chan struct{}
		releaseFirst  chan struct{}
		releaseOnce   func()
	}
	newGate := func() *symmetricTypeCheckGate {
		g := &symmetricTypeCheckGate{
			firstEntered:  make(chan struct{}),
			secondEntered: make(chan struct{}, 1),
			releaseFirst:  make(chan struct{}),
		}
		g.releaseOnce = sync.OnceFunc(func() { close(g.releaseFirst) })
		return g
	}
	onEnter := func(g *symmetricTypeCheckGate) {
		cur := g.active.Add(1)
		for {
			prev := g.peak.Load()
			if cur <= prev || g.peak.CompareAndSwap(prev, cur) {
				break
			}
		}
		if g.entered.Add(1) == 1 {
			close(g.firstEntered)
			<-g.releaseFirst
			return
		}
		select {
		case g.secondEntered <- struct{}{}:
		default:
		}
	}
	onExit := func(g *symmetricTypeCheckGate) {
		g.active.Add(-1)
	}

	buildProject := func(pkg string, parseCache *projectfs.ParseCache, memCache *checkerpool.MemoryLimitCache, gate *symmetricTypeCheckGate) (*program.Program, string) {
		entryPath := tspath.ResolvePath(sharedRoot, pkg+"/index.ts")
		files := make(map[string]string, len(baseFiles)+2)
		for k, v := range baseFiles {
			files[k] = v
		}
		files[entryPath] = imports.String() + `export const bad: number = "err";` + "\n"
		files[tspath.ResolvePath(sharedRoot, pkg+"/tsconfig.json")] = `{"compilerOptions":{"noLib":true,"module":"esnext","moduleResolution":"bundler"},"files":["index.ts"]}`

		fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files)
		if gate != nil {
			var seen atomic.Bool
			fsys = blockingRealpathFS{
				FS:      fsys,
				target:  entryPath,
				armed:   &gate.armed,
				seen:    &seen,
				onEnter: func() { onEnter(gate) },
				onExit:  func() { onExit(gate) },
			}
		}
		host := projectfs.WithParseCache(hostfs.CreateCompilerHost(tspath.ResolvePath(sharedRoot, pkg), fsys), parseCache)
		cfg := testLinterParsedCommandLine(&core.CompilerOptions{
			NoLib:            core.TSTrue,
			Module:           core.ModuleKindESNext,
			ModuleResolution: core.ModuleResolutionKindBundler,
		}, []string{entryPath}, host)
		cp, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
			false,
			cfg,
			host,
			false,
			checkerpool.NewFullProgramRightSizedCheckerPoolFactoryWithMemoryCache(1, false, memCache),
		)
		if err != nil {
			t.Fatalf("CreateProgram %s: %v", pkg, err)
		}
		prog := program.NewFromCompiler(cp)
		if got := len(prog.SourceFiles()); got != graphFiles {
			t.Fatalf("%s SourceFiles = %d, want %d", pkg, got, graphFiles)
		}
		if got := program.WeightedSourceFileUnits(prog); got != 385 {
			t.Fatalf("%s WeightedSourceFileUnits = %d, want 385 (535 total weight <= 600)", pkg, got)
		}
		perChecker, count := program.EstimatedCheckerMemoryBytes(prog)
		if perChecker != wantPerCheck || count != 1 {
			t.Fatalf("%s EstimatedCheckerMemoryBytes = (%d, %d), want (%d, 1)", pkg, perChecker, count, wantPerCheck)
		}
		return prog, entryPath
	}

	assertSerialized := func(t *testing.T, gate *symmetricTypeCheckGate, contextLabel string) {
		t.Helper()
		select {
		case <-gate.firstEntered:
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: neither project reached type-check diagnostic path", contextLabel)
		}
		select {
		case <-gate.secondEntered:
			t.Fatalf("%s: second 176 MiB project ran type-check concurrently while first 176 MiB project held the 256 MiB checker budget", contextLabel)
		case <-time.After(40 * time.Millisecond):
		}
		if gotActive, gotPeak := gate.active.Load(), gate.peak.Load(); gotActive != 1 || gotPeak != 1 {
			t.Fatalf("%s: while first project held checker budget, active/peak = %d/%d, want 1/1", contextLabel, gotActive, gotPeak)
		}
		gate.releaseOnce()
		select {
		case <-gate.secondEntered:
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: second project did not run after first project released checker memory", contextLabel)
		}
	}

	t.Run("type-check-only serializes concurrent type-check execution within 256 MiB budget", func(t *testing.T) {
		parseCache := projectfs.NewWeakParseCache()
		var memCache checkerpool.MemoryLimitCache
		memCache.SetConcurrentPrograms(2)
		gate := newGate()

		firstProg, _ := buildProject("tc-a", parseCache, &memCache, gate)
		secondProg, _ := buildProject("tc-b", parseCache, &memCache, gate)

		finished := make(chan struct{})
		done := make(chan error, 1)
		t.Cleanup(func() {
			gate.releaseOnce()
			joinProgramAdmissionTestWorker(t, finished)
		})

		var diags atomic.Int32
		gate.armed.Store(true)
		go func() {
			defer close(finished)
			_, err := RunLinter(RunLinterOptions{
				TypeCheckOnlyPrograms: []*program.Program{firstProg, secondProg},
				TypeCheck:             true,
				Consumer: rule.DiagnosticConsumer{
					Report: func(rule.RuleDiagnostic) { diags.Add(1) },
				},
			})
			done <- err
		}()

		assertSerialized(t, gate, "type-check-only")
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("RunLinter: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("type-check-only RunLinter did not finish")
		}
		if gotEntered, gotPeak, gotActive := gate.entered.Load(), gate.peak.Load(), gate.active.Load(); gotEntered != 2 || gotPeak != 1 || gotActive != 0 {
			t.Fatalf("entered/peak/active = %d/%d/%d, want 2/1/0", gotEntered, gotPeak, gotActive)
		}
		if got := diags.Load(); got != 2 {
			t.Fatalf("reported type-check diagnostics = %d, want 2", got)
		}
	})

	// Under ProgramPhases (--fix --type-check), Phase-2 native lint still
	// retains prepared Programs for the round; Phase-1 admission guarantees
	// that concurrent type-check execution and checker-pool initialization stay
	// serialized within the 256 MiB checker budget.
	t.Run("autofix phased type-check serializes Phase-1 checker initialization within 256 MiB budget", func(t *testing.T) {
		parseCache := projectfs.NewWeakParseCache()
		var memCache checkerpool.MemoryLimitCache
		memCache.SetConcurrentPrograms(2)
		gate := newGate()

		firstProg, firstEntry := buildProject("fix-a", parseCache, &memCache, gate)
		secondProg, secondEntry := buildProject("fix-b", parseCache, &memCache, gate)

		finished := make(chan struct{})
		type outcome struct {
			res PipelineResult
			err error
		}
		done := make(chan outcome, 1)
		t.Cleanup(func() {
			gate.releaseOnce()
			joinProgramAdmissionTestWorker(t, finished)
		})

		provider := GenerationProviderFunc(func(context.Context, SourceSnapshot) (Generation, ReleaseFunc, error) {
			return Generation{
				Native: NativeGeneration{
					Programs:         []*program.Program{firstProg, secondProg},
					TargetsByProgram: [][]string{{firstEntry}, {secondEntry}},
					TypeCheck:        true,
					RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
						return []rule.ConfiguredRule{{
							Name: "native/noop",
							Run:  func(rule.RuleContext) rule.RuleListeners { return nil },
						}}
					},
				},
				Target: TargetProjection{
					ReadText: func(_ string, source ast.SourceFileLike) (string, error) { return source.Text(), nil },
				},
			}, nil, nil
		})

		gate.armed.Store(true)
		go func() {
			defer close(finished)
			res, err := RunPipeline(
				context.Background(),
				NewAutofixRequest(
					provider,
					ObservationPolicy{
						Demand: ArtifactDemand{Native: rule.EditDemandAutofix},
					},
					AutofixPolicy{StableRuleSets: true},
					nil,
				),
			)
			done <- outcome{res: res, err: err}
		}()

		assertSerialized(t, gate, "autofix phased type-check")
		select {
		case got := <-done:
			if got.err != nil {
				t.Fatalf("RunPipeline autofix: %v", got.err)
			}
			if len(got.res.Observation.Native.Diagnostics) != 2 {
				t.Fatalf("autofix type-check diagnostics = %d, want 2", len(got.res.Observation.Native.Diagnostics))
			}
		case <-time.After(5 * time.Second):
			t.Fatal("autofix RunPipeline did not finish")
		}
		if gotEntered, gotPeak, gotActive := gate.entered.Load(), gate.peak.Load(), gate.active.Load(); gotEntered != 2 || gotPeak != 1 || gotActive != 0 {
			t.Fatalf("entered/peak/active = %d/%d/%d, want 2/1/0", gotEntered, gotPeak, gotActive)
		}
	})
}

func TestProgramAdmissionCapsUntypedBatchesInMixedWorkload(t *testing.T) {
	// With maxPrograms=8 on a high-RAM host, untyped batches stay capped at
	// maxAdmittedPrograms (4 active compute slots, 4+3=7 total incl. detached
	// post-native plugin tails) while typed Programs can backfill remaining slots.
	admission := newProgramAdmissionWithCheckerBudget(16, 8, 4096, 4*gib)
	var heldUntyped []*programReservation
	admission.mu.Lock()
	for range maxAdmittedPrograms {
		heldUntyped = append(heldUntyped, admission.reserveLocked(1, 100, false, true))
	}
	pending := []scheduledProgramTask{
		{index: 10, estimate: 1, weight: 100, untyped: true},
		{index: 11, estimate: 1, weight: 100, untyped: false},
	}
	// Head is untyped and blocked at maxUntyped=4; typed task at index 11 backfills.
	idx, typedRes, ok := admission.selectNextLocked(&pending)
	admission.mu.Unlock()
	if !ok || idx != 11 || typedRes == nil {
		t.Fatalf("expected typed task 11 to backfill past untyped cap, got idx=%d res=%v ok=%v", idx, typedRes, ok)
	}
	defer typedRes.close()

	// With only untyped tasks remaining, none may enter while 4 untyped compute
	// slots are occupied.
	admission.mu.Lock()
	if _, res, admitted := admission.selectNextLocked(&pending); admitted || res != nil {
		admission.mu.Unlock()
		t.Fatal("admitted 5th concurrent untyped batch beyond maxUntyped=4")
	}
	admission.mu.Unlock()

	// Downgrading 3 untyped batches to post-native plugin tails frees 3 untyped
	// compute slots while keeping them counted against untypedUnits (<= 7).
	for i := range 3 {
		heldUntyped[i].downgradeAfterNative(1, untypedProgramMinWeight)
	}
	admission.mu.Lock()
	for range 3 {
		heldUntyped = append(heldUntyped, admission.reserveLocked(1, 100, false, true))
	}
	// Now 4 active untyped + 3 downgraded = 7 untypedUnits (at cap 4+3=7).
	if admission.canFitLocked(100, false, true) {
		admission.mu.Unlock()
		t.Fatal("admitted 8th untyped unit beyond maxUntyped+maxDetachedPluginUnits=7")
	}
	admission.mu.Unlock()

	for _, res := range heldUntyped {
		res.close()
	}
	admission.mu.Lock()
	if admission.untypedPrograms != 0 || admission.untypedUnits != 0 {
		t.Fatalf("untyped counters after close = (%d, %d), want (0, 0)", admission.untypedPrograms, admission.untypedUnits)
	}
	admission.mu.Unlock()
}

func TestNativeShardReclamationProgressivelyReleasesCheckerMemoryBudget(t *testing.T) {
	const mib = uint64(1) << 20
	admission := newProgramAdmissionWithCheckerBudget(8, 2, constrainedProgramMemoryBudget, 512*mib)
	admission.mu.Lock()
	resA := admission.reserveLocked(4, 300, false, false)
	resB := admission.reserveLocked(1, 200, false, false)
	admission.mu.Unlock()
	defer resA.close()
	defer resB.close()

	// Project A reserves 4 × 100 MiB = 400 MiB; Project B needs 200 MiB (400 + 200 > 512).
	if err := resA.acquireCheckerMemory(context.Background(), 400*mib, 100*mib); err != nil {
		t.Fatalf("resA acquireCheckerMemory: %v", err)
	}
	bAcquired := make(chan error, 1)
	go func() {
		bAcquired <- resB.acquireCheckerMemory(context.Background(), 200*mib, 200*mib)
	}()
	select {
	case err := <-bAcquired:
		t.Fatalf("resB entered before any shard of resA was reclaimed (err=%v)", err)
	case <-time.After(30 * time.Millisecond):
	}

	// Reclaiming a completed native shard frees 100 MiB (400 -> 300 MiB), waking resB (300 + 200 <= 512).
	resA.releaseReclaimedChecker()
	select {
	case err := <-bAcquired:
		if err != nil {
			t.Fatalf("resB acquireCheckerMemory after shard reclamation: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("resB did not wake after resA reclaimed a completed native shard checker")
	}

	// Verify ReclaimNativeShardChecker reports true only when a live checker slot is actually cleared.
	prevProcs := runtime.GOMAXPROCS(4)
	t.Cleanup(func() { runtime.GOMAXPROCS(prevProcs) })
	files := map[string]string{"a.ts": "export const a = 1;"}
	cp, paths := createTestProgramWithFilesAndCompilerOptions(t, files, `{"noLib":true}`)
	prog := wrapTestPrograms(cp)[0]
	sf := prog.GetSourceFile(paths["a.ts"])
	if prog.ReclaimNativeShardChecker(sf) {
		t.Fatal("expected ReclaimNativeShardChecker == false on non-reclaimable test Program")
	}
}

func TestProgramAdmissionUniversalBuildCapAndCheckerWaiterBackpressure(t *testing.T) {
	t.Run("maxTypedBuilding caps non-thinRoot typed Acquire builds at maxAdmittedPrograms until finishBuild", func(t *testing.T) {
		fourBuilding := make(chan struct{})
		releaseBuilds := make(chan struct{})
		unblockBuilds := sync.OnceFunc(func() { close(releaseBuilds) })
		fifthEntered := make(chan struct{}, 2)
		releaseNative := make(chan struct{})
		unblockNative := sync.OnceFunc(func() { close(releaseNative) })
		finished := make(chan struct{})
		t.Cleanup(func() {
			unblockBuilds()
			unblockNative()
			joinProgramAdmissionTestWorker(t, finished)
		})

		var buildingNow atomic.Int32
		var signaled atomic.Bool
		go func() {
			defer close(finished)
			admission := newProgramAdmissionWithBuildCap(16, 6, 4, 4666)
			admission.runWithMetadata(
				[]int{1, 1, 1, 1, 1, 1},
				[]int{300, 300, 300, 300, 300, 300},
				[]bool{false, false, false, false, false, false},
				[]bool{false, false, false, false, false, false},
				func(index int, reservation *programReservation) {
					if index >= maxAdmittedPrograms {
						fifthEntered <- struct{}{}
						reservation.finishBuild(300)
						return
					}
					if buildingNow.Add(1) == maxAdmittedPrograms && signaled.CompareAndSwap(false, true) {
						close(fourBuilding)
					}
					<-releaseBuilds
					reservation.finishBuild(300)
					<-releaseNative
				},
			)
		}()

		select {
		case <-fourBuilding:
		case <-time.After(5 * time.Second):
			t.Fatal("first four non-thinRoot typed builds did not enter")
		}
		select {
		case <-fifthEntered:
			t.Fatal("fifth non-thinRoot typed build bypassed maxTypedBuilding=4 cap")
		case <-time.After(30 * time.Millisecond):
		}
		// Finishing build phase releases build slots so units 4 and 5 enter while 0..3 stay in native lint.
		unblockBuilds()
		for range 2 {
			select {
			case <-fifthEntered:
			case <-time.After(5 * time.Second):
				t.Fatal("remaining typed builds did not enter after finishBuild released build slots")
			}
		}
		unblockNative()
		joinProgramAdmissionTestWorker(t, finished)
	})

	t.Run("checkerWaiters applies 1-deep prefetch backpressure to typed admission and wakes on cancel or release", func(t *testing.T) {
		const mib = uint64(1) << 20
		admission := newProgramAdmissionWithCheckerBudget(16, 6, 4000, 512*mib)
		admission.maxBuilding = 4
		admission.maxActiveBuilding = maxAdmittedPrograms
		admission.mu.Lock()
		resA := admission.reserveLocked(1, 300, false, false)
		resB := admission.reserveLocked(1, 300, false, false)
		admission.mu.Unlock()
		defer resB.close()
		resA.finishBuild(300)
		resB.finishBuild(300)

		// resA saturates 400/512 MiB; resB blocks waiting for 200 MiB (checkerWaiters == 1).
		if err := resA.acquireCheckerMemory(context.Background(), 400*mib, 400*mib); err != nil {
			t.Fatalf("resA acquireCheckerMemory: %v", err)
		}
		ctxB, cancelB := context.WithCancel(context.Background())
		bDone := make(chan error, 1)
		go func() {
			bDone <- resB.acquireCheckerMemory(ctxB, 200*mib, 200*mib)
		}()
		deadline := time.Now().Add(5 * time.Second)
		for {
			admission.mu.Lock()
			waiters := admission.checkerWaiters
			admission.mu.Unlock()
			if waiters == 1 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("resB did not register as checker waiter")
			}
			time.Sleep(time.Millisecond)
		}

		// With 1 typed waiter queued, typed admission is blocked while untyped batches still fit.
		admission.mu.Lock()
		typedFitsWhileWaiting := admission.canFitLocked(300, false, false)
		untypedFitsWhileWaiting := admission.canFitLocked(100, false, true)
		admission.mu.Unlock()
		if typedFitsWhileWaiting {
			t.Fatal("typed Program admitted despite active checkerWaiter backpressure")
		}
		if !untypedFitsWhileWaiting {
			t.Fatal("untyped batch should not be blocked by typed checkerWaiter backpressure")
		}

		// Canceling waiter wakes admission immediately; if budget is full and a build is in flight,
		// a second typed build is still gated (1-deep prefetch).
		cancelB()
		select {
		case err := <-bDone:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("resB cancel err = %v, want context.Canceled", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("canceled checker waiter did not exit")
		}
		admission.mu.Lock()
		typedFitsAfterCancel := admission.canFitLocked(300, false, false)
		admission.mu.Unlock()
		if !typedFitsAfterCancel {
			t.Fatal("typed Program stayed blocked after waiter canceled and checkerMemUsed < budget")
		}

		// Saturate full 512 MiB budget and start 1 prefetch build: next typed build is blocked.
		if err := resA.acquireCheckerMemory(context.Background(), 512*mib, 512*mib); err != nil {
			t.Fatalf("resA expand acquireCheckerMemory: %v", err)
		}
		admission.mu.Lock()
		resPrefetch := admission.reserveLocked(1, 300, false, false)
		typedFitsSecondPrefetch := admission.canFitLocked(300, false, false)
		admission.mu.Unlock()
		if typedFitsSecondPrefetch {
			t.Fatal("admitted second typed prefetch build while checker budget was saturated and one build was already in flight")
		}
		resPrefetch.close()
		resA.close()
	})
}

func TestProgramAdmissionLiveHeapProportionalControlAndDrainGC(t *testing.T) {
	const mib = uint64(1) << 20

	t.Run("subtracts host baseline, bypasses sampling below pressure, ramps concurrency smoothly over [soft, hard], and guarantees forward progress", func(t *testing.T) {
		var mu sync.Mutex
		var sampleCalls atomic.Int32
		curSample := heapSample{liveBytes: 500 * mib, gcCycles: 10}
		sampler := func() heapSample {
			sampleCalls.Add(1)
			mu.Lock()
			defer mu.Unlock()
			return curSample
		}
		setSample := func(live uint64, cycle uint64) {
			mu.Lock()
			curSample = heapSample{liveBytes: live, gcCycles: cycle}
			mu.Unlock()
		}

		// Checker budget 1,000 MiB -> soft = 500 MiB, hard = 750 MiB, maxPrograms = 6.
		// Pre-existing host baseline = 500 MiB must be subtracted out.
		admission := newProgramAdmissionWithCheckerBudget(16, 6, 1000, 0)
		admission.checkerMemBudget = 1000 * mib
		admission.enableLiveHeapFeedback(500*mib, 750*mib, sampler, nil)
		baselineCalls := sampleCalls.Load()

		// Below static pressure (< 3/4 memBudget and < 1/4 checkerBudget), refresh skips runtime/metrics reads.
		admission.mu.Lock()
		resLight := admission.reserveLocked(1, 500, false, false)
		admission.refreshLiveHeapLocked()
		if got := sampleCalls.Load(); got != baselineCalls {
			admission.mu.Unlock()
			t.Fatalf("lightweight workload invoked sampler %d extra times, want 0", got-baselineCalls)
		}
		admission.mu.Unlock()
		resLight.close()

		// Occupy 1 unit holding >= memBudget*3/4 (800/1000) so live-heap sampling is active.
		admission.mu.Lock()
		res0 := admission.reserveLocked(1, 800, false, false)

		// Baseline 500 MiB + 400 MiB incremental = 900 MiB total -> 400 MiB <= 500 MiB soft -> full 6.
		setSample(900*mib, 11)
		admission.refreshLiveHeapLocked()
		if admission.effMaxPrograms != 6 {
			admission.mu.Unlock()
			t.Fatalf("below soft budget: effMaxPrograms = %d, want 6", admission.effMaxPrograms)
		}

		// Incremental live = 625 MiB (midpoint of [500, 750]) -> 1 + 5*125/250 = 3.
		setSample(1125*mib, 12)
		admission.refreshLiveHeapLocked()
		if admission.effMaxPrograms != 3 {
			admission.mu.Unlock()
			t.Fatalf("midpoint of [soft, hard]: effMaxPrograms = %d, want 3", admission.effMaxPrograms)
		}

		// Incremental live = 800 MiB (>= 750 MiB hard) -> clamped to 1 (blocks 2nd concurrent unit).
		setSample(1300*mib, 13)
		admission.refreshLiveHeapLocked()
		if admission.effMaxPrograms != 1 {
			admission.mu.Unlock()
			t.Fatalf("above hard budget: effMaxPrograms = %d, want 1", admission.effMaxPrograms)
		}
		if admission.canFitLocked(100, false, false) {
			admission.mu.Unlock()
			t.Fatal("admitted 2nd Program while incremental live heap exceeded hard budget")
		}
		admission.mu.Unlock()

		// Closing sole unit resets activeUnits to 0; next unit is admitted unconditionally.
		res0.close()
		admission.mu.Lock()
		fitsEmpty := admission.canFitLocked(100, false, false)
		admission.mu.Unlock()
		if !fitsEmpty {
			t.Fatal("empty admission failed forward-progress guarantee after high live-heap wave")
		}
	})

	t.Run("wave-drain GC runs outside lock only when heavy wave drains with pending work", func(t *testing.T) {
		var mu sync.Mutex
		curSample := heapSample{liveBytes: 100 * mib, gcCycles: 1}
		sampler := func() heapSample {
			mu.Lock()
			defer mu.Unlock()
			return curSample
		}
		var drainCalls atomic.Int32
		var drainRanWithoutLock atomic.Bool
		var admission *programAdmission
		drainGC := func() {
			// Verify admission.mu is not held while drainGC runs.
			if admission.mu.TryLock() {
				drainRanWithoutLock.Store(true)
				admission.mu.Unlock()
			}
			drainCalls.Add(1)
			mu.Lock()
			curSample = heapSample{liveBytes: 100 * mib, gcCycles: curSample.gcCycles + 1}
			mu.Unlock()
		}

		// Soft = 200 MiB, Hard = 300 MiB; memBudget = 1000 so three 800-weight waves (>= 3/4 budget) run serially.
		admission = newProgramAdmissionWithCheckerBudget(8, 4, 1000, 0)
		admission.checkerMemBudget = 400 * mib
		admission.enableLiveHeapFeedback(200*mib, 300*mib, sampler, drainGC)

		admission.run(
			[]int{1, 1, 1},
			[]int{800, 800, 800},
			func(index int, _ *programReservation) {
				mu.Lock()
				switch index {
				case 0:
					// Heavy wave 0 pushes incremental live to 250 MiB (>= 200 MiB soft): must trigger 1 drain GC before wave 1.
					curSample = heapSample{liveBytes: 350 * mib, gcCycles: curSample.gcCycles + 1}
				case 1:
					// Light wave 1 stays at 50 MiB (< 200 MiB soft): must NOT trigger drain GC before wave 2.
					curSample = heapSample{liveBytes: 150 * mib, gcCycles: curSample.gcCycles + 1}
				case 2:
					// Final wave 2 is heavy (280 MiB), but no pending work remains: must NOT trigger drain GC at exit.
					curSample = heapSample{liveBytes: 380 * mib, gcCycles: curSample.gcCycles + 1}
				}
				mu.Unlock()
			},
		)

		if got := drainCalls.Load(); got != 1 {
			t.Fatalf("drainGC calls = %d, want exactly 1 (only between heavy wave 0 and wave 1)", got)
		}
		if !drainRanWithoutLock.Load() {
			t.Fatal("drainGC executed while admission.mu was held")
		}
	})

	t.Run("concurrent heavy wave handoffs never admit next unit before pending drain GC runs", func(t *testing.T) {
		const waveCount = 2000
		var mu sync.Mutex
		curSample := heapSample{liveBytes: 100 * mib, gcCycles: 1}
		sampler := func() heapSample {
			mu.Lock()
			defer mu.Unlock()
			return curSample
		}
		var drainCalls atomic.Int32
		var missedBeforeAdmit atomic.Int32
		var admission *programAdmission
		drainGC := func() {
			drainCalls.Add(1)
			mu.Lock()
			curSample = heapSample{liveBytes: 100 * mib, gcCycles: curSample.gcCycles + 1}
			mu.Unlock()
		}

		admission = newProgramAdmissionWithCheckerBudget(8, 4, 1000, 0)
		admission.checkerMemBudget = 400 * mib
		admission.enableLiveHeapFeedback(200*mib, 300*mib, sampler, drainGC)

		estimates := make([]int, waveCount)
		weights := make([]int, waveCount)
		for i := range waveCount {
			estimates[i] = 1
			weights[i] = 800 // > memBudget/2 so every unit runs solo and every drain checks live heap
		}

		admission.run(estimates, weights, func(index int, _ *programReservation) {
			admission.mu.Lock()
			pendingDrain := admission.needsDrainGC
			admission.mu.Unlock()
			if pendingDrain || int(drainCalls.Load()) != index {
				missedBeforeAdmit.Add(1)
			}
			mu.Lock()
			curSample = heapSample{liveBytes: 350 * mib, gcCycles: curSample.gcCycles + 1}
			mu.Unlock()
		})

		if got := missedBeforeAdmit.Load(); got != 0 {
			t.Fatalf("admitted %d wave(s) before requested drain GC ran", got)
		}
		if got := drainCalls.Load(); got != waveCount-1 {
			t.Fatalf("drainGC calls = %d, want %d across %d serialized heavy handoffs", got, waveCount-1, waveCount)
		}
	})

	t.Run("selectNextLocked skips backfill scan when global active build cap is full while allowing thin-root-only backfill", func(t *testing.T) {
		// Global build cap full (4/4 activeBuilding) with 6 program slots and ample memory:
		// canBackfillLocked must short-circuit in O(1) so selectNextLocked never scans queue[1:].
		admission := newProgramAdmissionWithBuildCapAndCheckerBudget(16, 6, 4, 4666, 0)
		var held []*programReservation
		admission.mu.Lock()
		for range maxAdmittedPrograms {
			held = append(held, admission.reserveLocked(1, 200, false, false))
		}
		pending := make([]scheduledProgramTask, 128)
		for i := range pending {
			pending[i] = scheduledProgramTask{index: i, estimate: 1, weight: 100, untyped: i%2 == 1}
		}
		if admission.canBackfillLocked(pending[0]) {
			admission.mu.Unlock()
			t.Fatal("canBackfillLocked returned true while global activeBuilding cap was full")
		}
		if _, res, ok := admission.selectNextLocked(&pending); ok || res != nil {
			admission.mu.Unlock()
			t.Fatal("admitted task while global activeBuilding cap was full")
		}
		if len(pending) != 128 || pending[0].skipped != 0 {
			admission.mu.Unlock()
			t.Fatalf("queue mutated while global build cap was full: len=%d skipped=%d", len(pending), pending[0].skipped)
		}
		admission.mu.Unlock()
		for _, res := range held {
			res.close()
		}

		// Thin-root cap full (2/2 building) while global build cap still has room (2/4 activeBuilding):
		// canBackfillLocked stays enabled and a non-thinRoot task backfills ahead of a thinRoot queue head.
		admission2 := newProgramAdmissionWithBuildCapAndCheckerBudget(16, 4, 2, 1650, 0)
		admission2.mu.Lock()
		thinA := admission2.reserveLocked(1, 200, true, false)
		thinB := admission2.reserveLocked(1, 200, true, false)
		pending2 := []scheduledProgramTask{
			{index: 10, estimate: 1, weight: 200, thinRoot: true},
			{index: 11, estimate: 1, weight: 200, thinRoot: false},
		}
		if !admission2.canBackfillLocked(pending2[0]) {
			admission2.mu.Unlock()
			t.Fatal("canBackfillLocked returned false when only thinRoot cap was full")
		}
		idx, chosen, ok := admission2.selectNextLocked(&pending2)
		admission2.mu.Unlock()
		if !ok || idx != 11 || chosen == nil {
			t.Fatalf("expected non-thinRoot task 11 to backfill when only thinRoot cap was full, got idx=%d ok=%v", idx, ok)
		}
		chosen.close()
		thinA.close()
		thinB.close()
	})

	t.Run("wave-drain GC still triggers after all shard checkers are reclaimed before close", func(t *testing.T) {
		var mu sync.Mutex
		var sampleCalls atomic.Int32
		curSample := heapSample{liveBytes: 100 * mib, gcCycles: 1}
		sampler := func() heapSample {
			sampleCalls.Add(1)
			mu.Lock()
			defer mu.Unlock()
			return curSample
		}
		var drainCalls atomic.Int32
		drainGC := func() {
			drainCalls.Add(1)
			mu.Lock()
			curSample = heapSample{liveBytes: 100 * mib, gcCycles: curSample.gcCycles + 1}
			mu.Unlock()
		}

		// memBudget = 2000 so weight 200 stays well below memBudget*3/4 (1500);
		// checkerMemBudget = 800 MiB (threshold 1/4 = 200 MiB), soft = 200 MiB, hard = 300 MiB.
		// maxPrograms = 1 forces waves 0, 1, 2 to drain cleanly between units.
		admission := newProgramAdmissionWithCheckerBudget(8, 1, 2000, 800*mib)
		admission.enableLiveHeapFeedback(200*mib, 300*mib, sampler, drainGC)

		admission.run(
			[]int{1, 1, 1},
			[]int{200, 200, 200},
			func(index int, res *programReservation) {
				switch index {
				case 0:
					// Reserve 300 MiB across 3 shards (>= 200 MiB threshold), then reclaim ALL 3
					// shards so checkerMemUsed == 0 at close().
					if err := res.acquireCheckerMemory(t.Context(), 300*mib, 100*mib); err != nil {
						t.Errorf("wave 0 acquireCheckerMemory: %v", err)
						return
					}
					for range 3 {
						res.releaseReclaimedChecker()
					}
					admission.mu.Lock()
					usedAtClose := admission.checkerMemUsed
					peakAtClose := admission.wavePeakCheckerUsed
					admission.mu.Unlock()
					if usedAtClose != 0 || peakAtClose != 300*mib {
						t.Errorf("wave 0 before close: checkerMemUsed=%d peak=%d, want 0 and %d", usedAtClose, peakAtClose, 300*mib)
					}
					mu.Lock()
					curSample = heapSample{liveBytes: 350 * mib, gcCycles: curSample.gcCycles + 1}
					mu.Unlock()
				case 1:
					// Wave 1 must start with peaks reset to 0; keep weight/checkers light
					// so wave 1 does NOT sample or trigger drain GC before wave 2.
					admission.mu.Lock()
					if admission.wavePeakCheckerUsed != 0 {
						t.Errorf("wave 1 started with stale wavePeakCheckerUsed=%d", admission.wavePeakCheckerUsed)
					}
					admission.mu.Unlock()
					beforeWave1Samples := sampleCalls.Load()
					// Even if heap jumped, light wave below both peak thresholds skips sampling.
					mu.Lock()
					curSample = heapSample{liveBytes: 350 * mib, gcCycles: curSample.gcCycles + 1}
					mu.Unlock()
					if sampleCalls.Load() != beforeWave1Samples {
						t.Errorf("unexpected extra sample during light wave 1")
					}
				case 2:
					// Wave 2 verifies wave 1 did not trigger a second drain GC.
					if got := drainCalls.Load(); got != 1 {
						t.Errorf("at wave 2 start: drainGC calls = %d, want 1", got)
					}
				}
			},
		)

		if got := drainCalls.Load(); got != 1 {
			t.Fatalf("drainGC calls = %d, want exactly 1 (triggered by wave 0 peak despite 0 checkerMemUsed at close)", got)
		}
	})

	t.Run("wave-drain GC and live-heap refresh still observe wave peak after downgradeAfterNativeWithRetainedASTs", func(t *testing.T) {
		var mu sync.Mutex
		curSample := heapSample{liveBytes: 100 * mib, gcCycles: 1}
		sampler := func() heapSample {
			mu.Lock()
			defer mu.Unlock()
			return curSample
		}
		var drainCalls atomic.Int32
		drainGC := func() {
			drainCalls.Add(1)
			mu.Lock()
			curSample = heapSample{liveBytes: 100 * mib, gcCycles: curSample.gcCycles + 1}
			mu.Unlock()
		}

		// Unit 0 reserves weight 800 (>= 1000*3/4) + 250 MiB checkers (>= 800/4),
		// then downgrades after native lint to weight 60 and 0 checkerMemUsed.
		admission := newProgramAdmissionWithCheckerBudget(8, 1, 1000, 800*mib)
		admission.enableLiveHeapFeedback(200*mib, 300*mib, sampler, drainGC)

		// Keep unit 0 heaviest (runs first) and unit 1 unable to co-reside with
		// unit 0's downgraded 60-weight floor (60 + 950 > 1000) so unit 1 waits
		// deterministically until unit 0 closes and triggers drainGC.
		admission.run(
			[]int{1, 1},
			[]int{980, 950},
			func(index int, res *programReservation) {
				if index != 0 {
					return
				}
				if err := res.acquireCheckerMemory(t.Context(), 250*mib, 125*mib); err != nil {
					t.Errorf("acquireCheckerMemory: %v", err)
					return
				}
				res.downgradeAfterNativeWithRetainedASTs(1, untypedProgramMinWeight, nil)
				mu.Lock()
				curSample = heapSample{liveBytes: 420 * mib, gcCycles: curSample.gcCycles + 1}
				mu.Unlock()

				// While downgraded unit is still active (memUsed=60, checkerMemUsed=0),
				// refreshLiveHeapLocked must still sample because wave peaks crossed pressure.
				admission.mu.Lock()
				memNow := admission.memUsedLocked()
				checkerNow := admission.checkerMemUsed
				live := admission.refreshLiveHeapLocked()
				eff := admission.effMaxPrograms
				admission.mu.Unlock()
				if memNow != untypedProgramMinWeight || checkerNow != 0 {
					t.Errorf("post-downgrade state: memUsed=%d checkerMemUsed=%d, want %d and 0", memNow, checkerNow, untypedProgramMinWeight)
				}
				if live != 320*mib || eff != 1 {
					t.Errorf("post-downgrade refreshLiveHeapLocked: live=%d effMaxPrograms=%d, want %d and 1", live, eff, 320*mib)
				}
			},
		)

		if got := drainCalls.Load(); got != 1 {
			t.Fatalf("drainGC calls after downgraded wave = %d, want 1", got)
		}
	})

	t.Run("wave-drain GC triggers when heavy sibling closes before light sibling drains the wave", func(t *testing.T) {
		var mu sync.Mutex
		curSample := heapSample{liveBytes: 100 * mib, gcCycles: 1}
		sampler := func() heapSample {
			mu.Lock()
			defer mu.Unlock()
			return curSample
		}
		var drainCalls atomic.Int32
		drainGC := func() {
			drainCalls.Add(1)
			mu.Lock()
			curSample = heapSample{liveBytes: 100 * mib, gcCycles: curSample.gcCycles + 1}
			mu.Unlock()
		}

		// Two overlapping units in Wave 0: heavy (800) + light (100) -> wavePeakMemUsed = 900 (>= 1000*3/4).
		// Heavy closes first while light holds activeUnits == 1; light closes last with prevMemUsed == 100 (< 750).
		admission := newProgramAdmissionWithCheckerBudget(8, 2, 1000, 800*mib)
		admission.enableLiveHeapFeedback(200*mib, 300*mib, sampler, drainGC)

		admission.mu.Lock()
		heavy := admission.reserveLocked(1, 800, false, false)
		light := admission.reserveLocked(1, 100, false, false)
		admission.mu.Unlock()

		mu.Lock()
		curSample = heapSample{liveBytes: 360 * mib, gcCycles: curSample.gcCycles + 1}
		mu.Unlock()

		// Heavy closes while light is still active -> wave has not drained yet.
		heavy.close()
		admission.mu.Lock()
		if admission.needsDrainGC || admission.wavePeakMemUsed != 900 {
			admission.mu.Unlock()
			t.Fatalf("after heavy close: needsDrainGC=%v wavePeakMemUsed=%d, want false and 900", admission.needsDrainGC, admission.wavePeakMemUsed)
		}
		admission.mu.Unlock()

		// Light closes last with prevMemUsed=100 -> must still trigger needsDrainGC via wavePeakMemUsed=900 and reset peaks.
		light.close()
		admission.mu.Lock()
		needsDrain := admission.needsDrainGC
		peakMemAfter := admission.wavePeakMemUsed
		peakCheckerAfter := admission.wavePeakCheckerUsed
		admission.mu.Unlock()
		if !needsDrain {
			t.Fatal("light sibling draining a heavy wave did not set needsDrainGC")
		}
		if peakMemAfter != 0 || peakCheckerAfter != 0 {
			t.Fatalf("wave peaks not reset after drain: mem=%d checker=%d", peakMemAfter, peakCheckerAfter)
		}

		// Next acquireNext runs drainGC outside the lock before admitting the follow-up unit.
		pending := []scheduledProgramTask{{index: 0, estimate: 1, weight: 100}}
		_, nextRes := admission.acquireNext(&pending)
		nextRes.close()
		if got := drainCalls.Load(); got != 1 {
			t.Fatalf("drainGC calls = %d, want 1", got)
		}
	})

	t.Run("pressure-gated non-blocking pipelined GC runs single-flight and rate-limited while activeUnits > 0", func(t *testing.T) {
		var mu sync.Mutex
		now := time.Unix(1_700_000_000, 0)
		curSample := heapSample{liveBytes: 100 * mib, objectsBytes: 100 * mib, gcCycles: 1}
		sampler := func() heapSample {
			mu.Lock()
			defer mu.Unlock()
			return curSample
		}
		clock := func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			return now
		}

		gcStarted := make(chan struct{}, 4)
		releaseGC := make(chan struct{})
		var gcCalls atomic.Int32
		drainGC := func() {
			call := gcCalls.Add(1)
			gcStarted <- struct{}{}
			if call == 1 {
				<-releaseGC
			}
			mu.Lock()
			curSample = heapSample{
				liveBytes:    curSample.liveBytes,
				objectsBytes: curSample.liveBytes,
				gcCycles:     curSample.gcCycles + 1,
			}
			mu.Unlock()
		}

		// Checker budget = 4 GiB -> soft = 2 GiB, hard = 3 GiB, minReleasedChecker = 64 MiB.
		admission := newProgramAdmissionWithCheckerBudget(16, 6, 4000, 4*gib)
		admission.now = clock
		admission.bgGCCooldown = 250 * time.Millisecond
		admission.enableLiveHeapFeedback(2*gib, 3*gib, sampler, drainGC)

		admission.mu.Lock()
		anchor := admission.reserveLocked(2, 1200, false, false)
		heavyLowPressure := admission.reserveLocked(2, 600, false, false)
		heavy1 := admission.reserveLocked(2, 600, false, false)
		heavy2 := admission.reserveLocked(2, 600, false, false)
		heavy3 := admission.reserveLocked(2, 600, false, false)
		light := admission.reserveLocked(1, 100, false, false)
		admission.mu.Unlock()
		defer anchor.close()

		// Acquire >= 64 MiB checker memory on heavy units so releasing them satisfies hasReleasedResourcesLocked.
		for _, res := range []*programReservation{heavyLowPressure, heavy1, heavy2, heavy3} {
			if err := res.acquireCheckerMemory(t.Context(), 100*mib, 50*mib); err != nil {
				t.Fatalf("acquireCheckerMemory: %v", err)
			}
		}

		// Light unit release below released-resource threshold must not trigger GC even above pressure.
		mu.Lock()
		curSample = heapSample{liveBytes: 2200 * mib, objectsBytes: 2900 * mib, gcCycles: 2}
		mu.Unlock()
		light.close()
		if got := gcCalls.Load(); got != 0 {
			t.Fatalf("light close triggered %d GCs, want 0", got)
		}

		// Below unified pressure gate (incLive = 1,700 MiB < 2,048 MiB = soft AND
		// incObjects = 2,500 MiB < 3,072 MiB = hard), releasing a heavy unit must
		// NOT pay spurious background GC.
		mu.Lock()
		curSample = heapSample{liveBytes: 1800 * mib, objectsBytes: 2600 * mib, gcCycles: 2}
		mu.Unlock()
		heavyLowPressure.close()
		admission.waitBackgroundGC()
		if got := gcCalls.Load(); got != 0 {
			t.Fatalf("heavy close below pressure gate triggered %d GCs, want 0", got)
		}

		// Above soft budget (incLive = 2,100 MiB >= 2,048 MiB) after heavy unit release:
		// closing heavy1 while activeUnits > 0 triggers ONE non-blocking background GC.
		mu.Lock()
		curSample = heapSample{liveBytes: 2200 * mib, objectsBytes: 2900 * mib, gcCycles: 2}
		mu.Unlock()
		heavy1.close()

		select {
		case <-gcStarted:
		case <-time.After(5 * time.Second):
			t.Fatal("heavy unit release under pressure did not launch non-blocking background GC")
		}

		// Single-flight: closing heavy2 while bgGC #1 is still in flight must NOT spawn a second GC.
		heavy2.close()
		select {
		case <-gcStarted:
			t.Fatal("concurrent heavy release bypassed bgGCInFlight single-flight guard")
		case <-time.After(30 * time.Millisecond):
		}

		// Let bgGC #1 complete and join it.
		close(releaseGC)
		admission.waitBackgroundGC()
		if got := gcCalls.Load(); got != 1 {
			t.Fatalf("after bgGC #1 completed: gcCalls = %d, want 1", got)
		}

		// Rate-limiting: closing heavy3 within cooldown (50ms < 250ms) must NOT trigger GC.
		mu.Lock()
		now = now.Add(50 * time.Millisecond)
		curSample = heapSample{liveBytes: 2200 * mib, objectsBytes: 3000 * mib, gcCycles: curSample.gcCycles}
		mu.Unlock()
		heavy3.close()
		admission.waitBackgroundGC()
		if got := gcCalls.Load(); got != 1 {
			t.Fatalf("within cooldown: gcCalls = %d, want 1", got)
		}

		// Advance clock past cooldown (300ms >= 250ms); trigger via incObjects >= hard (3,200 MiB >= 3,072 MiB)
		// even when incLive (1,700 MiB) < soft -> triggers bgGC #2.
		admission.mu.Lock()
		heavy4 := admission.reserveLocked(2, 600, false, false)
		admission.mu.Unlock()
		if err := heavy4.acquireCheckerMemory(t.Context(), 100*mib, 50*mib); err != nil {
			t.Fatalf("heavy4 acquireCheckerMemory: %v", err)
		}
		mu.Lock()
		now = now.Add(300 * time.Millisecond)
		curSample = heapSample{liveBytes: 1800 * mib, objectsBytes: 3300 * mib, gcCycles: curSample.gcCycles}
		mu.Unlock()
		heavy4.close()
		admission.waitBackgroundGC()
		if got := gcCalls.Load(); got != 2 {
			t.Fatalf("after cooldown elapsed with incObjects >= hard: gcCalls = %d, want 2", got)
		}
	})

	t.Run("pipelined GC skips tail when no pending units remain and drain rechecks live heap after joining bgGC", func(t *testing.T) {
		var mu sync.Mutex
		curSample := heapSample{liveBytes: 100 * mib, objectsBytes: 100 * mib, gcCycles: 1}
		sampler := func() heapSample {
			mu.Lock()
			defer mu.Unlock()
			return curSample
		}
		var gcCalls atomic.Int32
		drainGC := func() {
			gcCalls.Add(1)
			mu.Lock()
			curSample = heapSample{
				liveBytes:    100 * mib,
				objectsBytes: 100 * mib,
				gcCycles:     curSample.gcCycles + 1,
			}
			mu.Unlock()
		}

		// 2 concurrent heavy units with no remaining pending queue after both start -> closing unit 0
		// while unit 1 finishes sees pendingUnits == 0 and skips pipelined GC at exit.
		admission := newProgramAdmissionWithCheckerBudget(8, 2, 4000, 4*gib)
		admission.enableLiveHeapFeedback(2*gib, 3*gib, sampler, drainGC)
		bothEntered := make(chan struct{})
		var entered atomic.Int32
		admission.run([]int{1, 1}, []int{2000, 2000}, func(index int, res *programReservation) {
			if err := res.acquireCheckerMemory(t.Context(), 600*mib, 300*mib); err != nil {
				t.Errorf("acquireCheckerMemory: %v", err)
				return
			}
			if entered.Add(1) == 2 {
				close(bothEntered)
			}
			<-bothEntered
			mu.Lock()
			curSample = heapSample{liveBytes: 2200 * mib, objectsBytes: 3400 * mib, gcCycles: 2}
			mu.Unlock()
			if index == 1 {
				time.Sleep(15 * time.Millisecond)
			}
		})
		if got := gcCalls.Load(); got != 0 {
			t.Fatalf("tail with pendingUnits==0 triggered %d background GCs, want 0", got)
		}

		// Case 1: joined bgGC already drops live heap below softBudget -> single-cycle fast path (1 GC total).
		t.Run("joined bgGC clears live pressure", func(t *testing.T) {
			bgEntered := make(chan struct{}, 1)
			releaseBG := make(chan struct{})
			var joinCalls atomic.Int32
			joinDrain := func() {
				joinCalls.Add(1)
				select {
				case bgEntered <- struct{}{}:
				default:
				}
				<-releaseBG
				mu.Lock()
				curSample = heapSample{liveBytes: 100 * mib, objectsBytes: 100 * mib, gcCycles: curSample.gcCycles + 1}
				mu.Unlock()
			}
			mu.Lock()
			curSample = heapSample{liveBytes: 100 * mib, objectsBytes: 100 * mib, gcCycles: 10}
			mu.Unlock()
			adm := newProgramAdmissionWithCheckerBudget(8, 2, 1000, 800*mib)
			adm.enableLiveHeapFeedback(200*mib, 300*mib, sampler, joinDrain)
			adm.mu.Lock()
			u0 := adm.reserveLocked(1, 500, false, false)
			u1 := adm.reserveLocked(1, 500, false, false)
			adm.mu.Unlock()
			if err := u0.acquireCheckerMemory(t.Context(), 80*mib, 80*mib); err != nil {
				t.Fatalf("acquireCheckerMemory: %v", err)
			}
			mu.Lock()
			curSample = heapSample{liveBytes: 350 * mib, objectsBytes: 350 * mib, gcCycles: 11}
			mu.Unlock()
			u0.close()
			select {
			case <-bgEntered:
			case <-time.After(5 * time.Second):
				t.Fatal("u0.close did not launch background GC")
			}
			u1.close()

			nextDone := make(chan struct{})
			pending := []scheduledProgramTask{{index: 0, estimate: 1, weight: 100}}
			go func() {
				_, res := adm.acquireNext(&pending)
				res.close()
				close(nextDone)
			}()
			select {
			case <-nextDone:
				t.Fatal("acquireNext admitted next unit before in-flight bgGC finished")
			case <-time.After(30 * time.Millisecond):
			}
			close(releaseBG)
			select {
			case <-nextDone:
			case <-time.After(5 * time.Second):
				t.Fatal("acquireNext did not resume after in-flight bgGC finished")
			}
			if got := joinCalls.Load(); got != 1 {
				t.Fatalf("drain after clearing bgGC ran %d GCs, want 1", got)
			}
		})

		// Case 2: joined bgGC marked while u1 was still alive (leaving incLive >= softBudget),
		// so acquireNext must run one fresh drainGC before admitting the queued project.
		t.Run("joined bgGC marked while final unit was still live", func(t *testing.T) {
			bgEntered := make(chan struct{}, 1)
			releaseBG := make(chan struct{})
			var gcCount atomic.Int32
			var u2ObservedGC atomic.Int32
			overlapDrain := func() {
				call := gcCount.Add(1)
				if call == 1 {
					select {
					case bgEntered <- struct{}{}:
					default:
					}
					<-releaseBG
					// Cycle 1 marked while u1 was still reachable: live stays >= softBudget (250 MiB >= 200 MiB).
					mu.Lock()
					curSample = heapSample{liveBytes: 350 * mib, objectsBytes: 350 * mib, gcCycles: curSample.gcCycles + 1}
					mu.Unlock()
					return
				}
				// Cycle 2 runs after u1 released and activeUnits == 0: collects u1's memory down to baseline.
				mu.Lock()
				curSample = heapSample{liveBytes: 100 * mib, objectsBytes: 100 * mib, gcCycles: curSample.gcCycles + 1}
				mu.Unlock()
			}
			mu.Lock()
			curSample = heapSample{liveBytes: 100 * mib, objectsBytes: 100 * mib, gcCycles: 20}
			mu.Unlock()
			adm := newProgramAdmissionWithCheckerBudget(8, 2, 1000, 800*mib)
			adm.enableLiveHeapFeedback(200*mib, 300*mib, sampler, overlapDrain)
			adm.mu.Lock()
			u0 := adm.reserveLocked(1, 500, false, false)
			u1 := adm.reserveLocked(1, 500, false, false)
			adm.mu.Unlock()
			if err := u0.acquireCheckerMemory(t.Context(), 80*mib, 80*mib); err != nil {
				t.Fatalf("acquireCheckerMemory: %v", err)
			}
			mu.Lock()
			curSample = heapSample{liveBytes: 350 * mib, objectsBytes: 350 * mib, gcCycles: 21}
			mu.Unlock()
			u0.close()
			select {
			case <-bgEntered:
			case <-time.After(5 * time.Second):
				t.Fatal("u0.close did not launch background GC")
			}
			// u1 closes while bgGC #1 is still in flight -> sets needsDrainGC with activeUnits == 0.
			u1.close()

			nextDone := make(chan struct{})
			pending := []scheduledProgramTask{{index: 0, estimate: 1, weight: 100}}
			go func() {
				_, res := adm.acquireNext(&pending)
				u2ObservedGC.Store(gcCount.Load())
				res.close()
				close(nextDone)
			}()
			select {
			case <-nextDone:
				t.Fatal("acquireNext admitted u2 before bgGC #1 finished")
			case <-time.After(30 * time.Millisecond):
			}
			close(releaseBG)
			select {
			case <-nextDone:
			case <-time.After(5 * time.Second):
				t.Fatal("acquireNext did not complete fresh drainGC and admit u2")
			}
			if got := gcCount.Load(); got != 2 {
				t.Fatalf("overlap drain GC count = %d, want 2 (joined bgGC + fresh post-drain GC)", got)
			}
			if got := u2ObservedGC.Load(); got != 2 {
				t.Fatalf("u2 admitted after %d GCs, want 2", got)
			}
		})
	})

	t.Run("tracks released resources and independent objects baseline and respects RetainsPrograms", func(t *testing.T) {
		t.Run("newly allocated live objects without heavy released unit trigger 0 GCs", func(t *testing.T) {
			var mu sync.Mutex
			curSample := heapSample{liveBytes: 100 * mib, objectsBytes: 100 * mib, gcCycles: 1}
			sampler := func() heapSample {
				mu.Lock()
				defer mu.Unlock()
				return curSample
			}
			var gcCalls atomic.Int32
			drainGC := func() { gcCalls.Add(1) }

			// Checker budget 1 GiB -> soft 512 MiB, hard 768 MiB, minReleasedChecker 64 MiB.
			adm := newProgramAdmissionWithCheckerBudget(8, 4, 1000, 1*gib)
			adm.enableLiveHeapFeedback(512*mib, 768*mib, sampler, drainGC)

			adm.mu.Lock()
			anchor := adm.reserveLocked(2, 800, false, false) // crosses memBudget*3/4 (750)
			light := adm.reserveLocked(1, 50, false, false)   // below memBudget/2 (500)
			adm.mu.Unlock()
			defer anchor.close()

			// 40 MiB newly allocated and still reachable on live heap above softBudget;
			// closing only a light unit releases no heavy resources -> 0 forced GCs.
			mu.Lock()
			curSample = heapSample{liveBytes: 650 * mib, objectsBytes: 690 * mib, gcCycles: 2}
			mu.Unlock()
			light.close()
			adm.waitBackgroundGC()
			if got := gcCalls.Load(); got != 0 {
				t.Fatalf("reachable allocation growth with light release triggered %d GCs, want 0", got)
			}
		})

		t.Run("heavy unit released after previous mark with objects==live triggers 1 GC", func(t *testing.T) {
			var mu sync.Mutex
			curSample := heapSample{liveBytes: 100 * mib, objectsBytes: 100 * mib, gcCycles: 1}
			sampler := func() heapSample {
				mu.Lock()
				defer mu.Unlock()
				return curSample
			}
			var gcCalls atomic.Int32
			drainGC := func() {
				gcCalls.Add(1)
				mu.Lock()
				curSample = heapSample{liveBytes: 100 * mib, objectsBytes: 100 * mib, gcCycles: curSample.gcCycles + 1}
				mu.Unlock()
			}

			// Checker budget 400 MiB -> 1/4 = 100 MiB, minReleasedChecker = 64 MiB, soft = 200 MiB, hard = 300 MiB.
			adm := newProgramAdmissionWithCheckerBudget(8, 4, 2000, 400*mib)
			adm.enableLiveHeapFeedback(200*mib, 300*mib, sampler, drainGC)

			adm.mu.Lock()
			anchor := adm.reserveLocked(1, 200, false, false)
			heavy := adm.reserveLocked(1, 200, false, false)
			adm.mu.Unlock()
			defer anchor.close()
			if err := anchor.acquireCheckerMemory(t.Context(), 80*mib, 80*mib); err != nil {
				t.Fatalf("anchor acquireCheckerMemory: %v", err)
			}
			if err := heavy.acquireCheckerMemory(t.Context(), 80*mib, 80*mib); err != nil {
				t.Fatalf("heavy acquireCheckerMemory: %v", err)
			}

			// Previous GC cycle marked heavy's 80 MiB while live, so objectsBytes == liveBytes (objects - live == 0).
			// Closing heavy releases 80 MiB (>= 64 MiB) while incLive = 250 MiB >= 200 MiB -> triggers 1 forced GC.
			mu.Lock()
			curSample = heapSample{liveBytes: 350 * mib, objectsBytes: 350 * mib, gcCycles: 2}
			mu.Unlock()
			heavy.close()
			adm.waitBackgroundGC()
			if got := gcCalls.Load(); got != 1 {
				t.Fatalf("post-mark 80 MiB release with objects==live triggered %d GCs, want 1", got)
			}
		})

		t.Run("pre-admission objectsBytes baseline prevents false object-pressure GC", func(t *testing.T) {
			var mu sync.Mutex
			// 100 MiB pre-existing uncollected objects before admission starts (live = 20 MiB, objects = 120 MiB).
			curSample := heapSample{liveBytes: 20 * mib, objectsBytes: 120 * mib, gcCycles: 1}
			sampler := func() heapSample {
				mu.Lock()
				defer mu.Unlock()
				return curSample
			}
			var gcCalls atomic.Int32
			drainGC := func() { gcCalls.Add(1) }

			// Soft = 50 MiB, Hard = 80 MiB, checkerBudget = 160 MiB (1/4 = 40 MiB, minReleasedChecker = 40 MiB).
			adm := newProgramAdmissionWithCheckerBudget(8, 4, 1000, 160*mib)
			adm.enableLiveHeapFeedback(50*mib, 80*mib, sampler, drainGC)

			adm.mu.Lock()
			anchor := adm.reserveLocked(1, 200, false, false)
			heavy := adm.reserveLocked(1, 200, false, false)
			adm.mu.Unlock()
			defer anchor.close()
			if err := anchor.acquireCheckerMemory(t.Context(), 50*mib, 50*mib); err != nil {
				t.Fatalf("anchor acquireCheckerMemory: %v", err)
			}
			if err := heavy.acquireCheckerMemory(t.Context(), 50*mib, 50*mib); err != nil {
				t.Fatalf("heavy acquireCheckerMemory: %v", err)
			}

			// Less than 1 MiB allocated after admission: incObjects = 512 KiB < 80 MiB and incLive = 0 < 50 MiB.
			mu.Lock()
			curSample = heapSample{liveBytes: 20 * mib, objectsBytes: 120*mib + 512*(1<<10), gcCycles: 1}
			mu.Unlock()
			heavy.close()
			adm.waitBackgroundGC()
			if got := gcCalls.Load(); got != 0 {
				t.Fatalf("pre-admission objectsBytes baseline tripped %d GCs, want 0", got)
			}
		})

		t.Run("disablePipelinedGC and RetainsPrograms suppress pipelined GC while type-check-only keeps it enabled", func(t *testing.T) {
			var mu sync.Mutex
			curSample := heapSample{liveBytes: 100 * mib, objectsBytes: 100 * mib, gcCycles: 1}
			sampler := func() heapSample {
				mu.Lock()
				defer mu.Unlock()
				return curSample
			}
			var gcCalls atomic.Int32
			drainGC := func() {
				gcCalls.Add(1)
				mu.Lock()
				curSample = heapSample{liveBytes: 100 * mib, objectsBytes: 100 * mib, gcCycles: curSample.gcCycles + 1}
				mu.Unlock()
			}

			adm := newProgramAdmissionWithCheckerBudget(8, 4, 2000, 400*mib)
			adm.enableLiveHeapFeedback(200*mib, 300*mib, sampler, drainGC)
			adm.disablePipelinedGC()

			adm.mu.Lock()
			anchor := adm.reserveLocked(1, 200, false, false)
			heavy := adm.reserveLocked(1, 200, false, false)
			adm.mu.Unlock()
			defer anchor.close()
			if err := anchor.acquireCheckerMemory(t.Context(), 80*mib, 80*mib); err != nil {
				t.Fatalf("anchor acquireCheckerMemory: %v", err)
			}
			if err := heavy.acquireCheckerMemory(t.Context(), 80*mib, 80*mib); err != nil {
				t.Fatalf("heavy acquireCheckerMemory: %v", err)
			}

			mu.Lock()
			curSample = heapSample{liveBytes: 350 * mib, objectsBytes: 350 * mib, gcCycles: 2}
			mu.Unlock()
			heavy.close()
			adm.waitBackgroundGC()
			if got := gcCalls.Load(); got != 0 {
				t.Fatalf("disablePipelinedGC triggered %d GCs, want 0", got)
			}

			// Regression: draining all active units to activeUnits == 0 under
			// disablePipelinedGC() while pendingUnits > 0 must NOT arm
			// needsDrainGC or invoke drainGC when the next unit is acquired.
			drainAdm := newProgramAdmissionWithCheckerBudget(8, 2, 2000, 400*mib)
			drainAdm.enableLiveHeapFeedback(200*mib, 300*mib, sampler, drainGC)
			drainAdm.disablePipelinedGC()

			drainAdm.mu.Lock()
			drainAdm.tracksPending = true
			drainAdm.pendingUnits = 1
			pending := []scheduledProgramTask{{index: 1, estimate: 1, weight: 200}}
			first := drainAdm.reserveLocked(1, 200, false, false)
			drainAdm.mu.Unlock()
			if err := first.acquireCheckerMemory(t.Context(), 120*mib, 120*mib); err != nil {
				t.Fatalf("first acquireCheckerMemory: %v", err)
			}
			mu.Lock()
			curSample = heapSample{liveBytes: 350 * mib, objectsBytes: 350 * mib, gcCycles: 3}
			mu.Unlock()
			first.close()
			drainAdm.mu.Lock()
			needsDrainAfterClose := drainAdm.needsDrainGC
			drainAdm.mu.Unlock()
			if needsDrainAfterClose {
				t.Fatal("disablePipelinedGC allowed needsDrainGC = true when draining to activeUnits == 0")
			}
			_, second := drainAdm.acquireNext(&pending)
			second.close()
			drainAdm.waitBackgroundGC()
			if got := gcCalls.Load(); got != 0 {
				t.Fatalf("disablePipelinedGC drain to activeUnits==0 with pendingUnits>0 triggered %d GCs, want 0", got)
			}

			// Verify end-to-end runTypeCheckAcrossPrograms wiring for RetainsPrograms true vs false.
			prevGOMAXPROCS := runtime.GOMAXPROCS(4)
			t.Cleanup(func() { runtime.GOMAXPROCS(prevGOMAXPROCS) })
			prevHostLimit := hostMemoryLimit
			hostMemoryLimit = func() sysmem.MemoryLimit {
				return sysmem.MemoryLimit{Bytes: 512 * mib, Known: true}
			}
			t.Cleanup(func() { hostMemoryLimit = prevHostLimit })
			prevHeapSample := hostHeapSample
			prevDrainGC := hostDrainGC
			t.Cleanup(func() {
				hostHeapSample = prevHeapSample
				hostDrainGC = prevDrainGC
			})

			for _, retainsPrograms := range []bool{true, false} {
				t.Run(fmt.Sprintf("RetainsPrograms=%t", retainsPrograms), func(t *testing.T) {
					var sampleMu sync.Mutex
					sample := heapSample{liveBytes: 100 * mib, objectsBytes: 100 * mib, gcCycles: 1}
					var tcGCCalls atomic.Int32
					hostHeapSample = func() heapSample {
						sampleMu.Lock()
						defer sampleMu.Unlock()
						return sample
					}
					hostDrainGC = func() {
						tcGCCalls.Add(1)
						sampleMu.Lock()
						sample = heapSample{liveBytes: 100 * mib, objectsBytes: 100 * mib, gcCycles: sample.gcCycles + 1}
						sampleMu.Unlock()
					}

					var armed atomic.Bool
					p1Entered := make(chan struct{})
					p2Entered := make(chan struct{})
					releaseP1 := make(chan struct{})
					unblockP1 := sync.OnceFunc(func() { close(releaseP1) })
					t.Cleanup(unblockP1)

					buildTCProg := func(name string, onEnter func()) *program.Program {
						root := fmt.Sprintf("/tc-retains-%t-%s", retainsPrograms, name)
						entry := tspath.ResolvePath(root, "index.ts")
						fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
							entry: `export const bad: number = "err";` + "\n",
						})
						if onEnter != nil {
							var seen atomic.Bool
							fsys = blockingRealpathFS{
								FS:      fsys,
								target:  entry,
								armed:   &armed,
								seen:    &seen,
								onEnter: onEnter,
								onExit:  func() {},
							}
						}
						host := hostfs.CreateCompilerHost(root, fsys)
						oneChecker := 1
						cfg := testLinterParsedCommandLine(&core.CompilerOptions{SkipLibCheck: core.TSTrue, Checkers: &oneChecker}, []string{entry}, host)
						cp, err := projectfs.CreateProgramFromParsedConfigLenient(false, cfg, host)
						if err != nil {
							t.Fatalf("CreateProgram %s: %v", name, err)
						}
						return program.NewFromCompiler(cp)
					}

					// At 512 MiB host limit: maxPrograms = 2, checkerBudget = 128 MiB (1/4 = 32 MiB),
					// minReleasedChecker = 32 MiB, soft = 64 MiB. Each 1-file program reserves ~33 MiB.
					// Hold p1 active while p0 completes and closes (with p2 pending in queue), then wait
					// until p2 starts so p0's release has already run before releasing p1.
					p0 := buildTCProg("p0", func() {
						select {
						case <-p1Entered:
						case <-time.After(5 * time.Second):
							t.Error("timed out waiting for p1 to enter type-check")
						}
						// incLive == soft (64 MiB): triggers pressure-gated pipelined GC without
						// clamping effMaxPrograms below 2 so p2 can enter while p1 stays held.
						sampleMu.Lock()
						sample = heapSample{liveBytes: 164 * mib, objectsBytes: 164 * mib, gcCycles: 2}
						sampleMu.Unlock()
					})
					p1 := buildTCProg("p1", func() {
						close(p1Entered)
						<-releaseP1
					})
					p2 := buildTCProg("p2", func() {
						close(p2Entered)
					})

					done := make(chan struct{})
					t.Cleanup(func() {
						unblockP1()
						joinProgramAdmissionTestWorker(t, done)
					})
					armed.Store(true)
					go func() {
						defer close(done)
						runTypeCheckAcrossPrograms(typeCheckRequest{
							Ctx:                context.Background(),
							Programs:           []*program.Program{p0, p1, p2},
							CheckCheckerBudget: true,
							RetainsAllPrograms: retainsPrograms,
						})
					}()

					select {
					case <-p2Entered:
					case <-time.After(5 * time.Second):
						t.Fatal("p2 did not enter type-check after p0 finished")
					}
					// Drop sample below softBudget before p1 & p2 drain so synchronous drain GC does not fire.
					sampleMu.Lock()
					sample = heapSample{liveBytes: 100 * mib, objectsBytes: 100 * mib, gcCycles: sample.gcCycles + 1}
					sampleMu.Unlock()
					unblockP1()
					select {
					case <-done:
					case <-time.After(5 * time.Second):
						t.Fatal("runTypeCheckAcrossPrograms did not finish")
					}

					want := int32(1)
					if retainsPrograms {
						want = 0
					}
					if got := tcGCCalls.Load(); got != want {
						t.Fatalf("RetainsPrograms=%t: pipelined GC calls = %d, want %d", retainsPrograms, got, want)
					}
				})
			}
		})
	})

	t.Run("low-pressure guard skips heap sampling across 51 single-file typed projects at 4 GiB", func(t *testing.T) {
		var sampleCalls atomic.Int32
		sampler := func() heapSample {
			sampleCalls.Add(1)
			return heapSample{liveBytes: 100 * mib, objectsBytes: 100 * mib, gcCycles: 1}
		}
		var gcCalls atomic.Int32
		drainGC := func() { gcCalls.Add(1) }

		// 4 GiB container limits: memBudget = 1,200 (3/4 = 900), checkerMemBudget = 1,024 MiB (1/4 = 256 MiB),
		// maxPrograms = 2, soft = 512 MiB, hard = 768 MiB.
		const projectCount = 51
		estimates := make([]int, projectCount)
		weights := make([]int, projectCount)
		for i := range projectCount {
			estimates[i] = 1
			weights[i] = 151
		}

		adm := newProgramAdmissionWithCheckerBudget(4, 2, constrainedProgramMemoryBudget, 1024*mib)
		adm.enableLiveHeapFeedback(512*mib, 768*mib, sampler, drainGC)
		baselineCalls := sampleCalls.Load()

		adm.run(estimates, weights, func(_ int, res *programReservation) {
			// Single-file typed project: 33 MiB checker memory; with 2 active, peakMem = 302 < 900
			// and peakChecker = 66 MiB < 256 MiB.
			if err := res.acquireCheckerMemory(t.Context(), 33*mib, 33*mib); err != nil {
				t.Errorf("acquireCheckerMemory: %v", err)
			}
		})

		if got := sampleCalls.Load() - baselineCalls; got != 0 {
			t.Fatalf("sampler calls after init across %d single-file typed projects = %d, want 0", projectCount, got)
		}
		if got := gcCalls.Load(); got != 0 {
			t.Fatalf("gcCalls across %d single-file typed projects = %d, want 0", projectCount, got)
		}
	})

	t.Run("closing syntax-only plugin after early shard reclamation does not double-count peak", func(t *testing.T) {
		var sampleMu sync.Mutex
		cur := heapSample{liveBytes: 100 * mib, objectsBytes: 100 * mib, gcCycles: 1}
		sampler := func() heapSample {
			sampleMu.Lock()
			defer sampleMu.Unlock()
			return cur
		}
		var calls atomic.Int32
		adm := newProgramAdmissionWithCheckerBudget(4, 2, 1200, 128*mib)
		adm.enableLiveHeapFeedback(64*mib, 96*mib, sampler, func() { calls.Add(1) })
		adm.mu.Lock()
		adm.tracksPending = true
		adm.pendingUnits = 1
		slow := adm.reserveLocked(1, 250, false, false)
		plugin := adm.reserveLocked(2, 250, false, false)
		adm.mu.Unlock()
		defer slow.close()
		if err := plugin.acquireCheckerMemory(t.Context(), 80*mib, 40*mib); err != nil {
			t.Fatalf("acquireCheckerMemory: %v", err)
		}
		plugin.releaseReclaimedChecker()
		plugin.releaseReclaimedChecker()
		plugin.downgradeAfterNative(1, untypedProgramMinWeight)

		// An intervening GC clears the earlier released bytes while heap pressure remains high.
		sampleMu.Lock()
		cur = heapSample{liveBytes: 180 * mib, objectsBytes: 180 * mib, gcCycles: 2}
		sampleMu.Unlock()
		adm.mu.Lock()
		adm.refreshLiveHeapLocked()
		adm.mu.Unlock()

		plugin.close()
		adm.waitBackgroundGC()
		if got := calls.Load(); got != 0 {
			t.Fatalf("closing syntax-only plugin with 0 remaining checker bytes triggered %d GCs, want 0", got)
		}
	})

	t.Run("background GC cycle advance resets pre-cycle release counters", func(t *testing.T) {
		now := time.Unix(1_700_000_000, 0)
		var sampleMu sync.Mutex
		cur := heapSample{liveBytes: 100 * mib, objectsBytes: 100 * mib, gcCycles: 1}
		sampler := func() heapSample {
			sampleMu.Lock()
			defer sampleMu.Unlock()
			return cur
		}
		var calls atomic.Int32
		beforeMark := make(chan struct{})
		mark := make(chan struct{})
		drain := func() {
			if calls.Add(1) == 1 {
				close(beforeMark)
				<-mark
			}
			sampleMu.Lock()
			cur = heapSample{liveBytes: 180 * mib, objectsBytes: 180 * mib, gcCycles: cur.gcCycles + 1}
			sampleMu.Unlock()
		}

		adm := newProgramAdmissionWithCheckerBudget(4, 2, 1200, 128*mib)
		adm.enableLiveHeapFeedback(64*mib, 96*mib, sampler, drain)
		adm.now = func() time.Time { return now }
		adm.mu.Lock()
		adm.tracksPending = true
		adm.pendingUnits = 1
		hold := adm.reserveLocked(1, 60, false, true)
		small := adm.reserveLocked(1, 60, false, true)
		adm.mu.Unlock()
		hold.downgradeAfterNative(1, 60)
		small.downgradeAfterNative(1, 60)
		defer hold.close()

		adm.mu.Lock()
		trigger := adm.reserveLocked(1, 250, false, false)
		second := adm.reserveLocked(1, 250, false, false)
		adm.mu.Unlock()
		for _, r := range []*programReservation{trigger, second} {
			if err := r.acquireCheckerMemory(t.Context(), 40*mib, 40*mib); err != nil {
				t.Fatalf("acquireCheckerMemory: %v", err)
			}
		}

		sampleMu.Lock()
		cur = heapSample{liveBytes: 180 * mib, objectsBytes: 180 * mib, gcCycles: 1}
		sampleMu.Unlock()
		trigger.close()
		select {
		case <-beforeMark:
		case <-time.After(3 * time.Second):
			t.Fatal("first bgGC did not start")
		}
		// Release second unit while bgGC #1 is paused before mark; bgGC #1 must clear it when cycle advances.
		second.close()
		close(mark)
		adm.waitBackgroundGC()

		adm.mu.Lock()
		remaining := adm.releasedCheckerBytesSinceGC
		adm.mu.Unlock()
		if remaining != 0 {
			t.Fatalf("releasedCheckerBytesSinceGC after bgGC worker observed new cycle = %d, want 0", remaining)
		}

		now = now.Add(300 * time.Millisecond)
		small.close()
		adm.waitBackgroundGC()
		if got := calls.Load(); got != 1 {
			t.Fatalf("small close after bgGC cycle advance triggered %d total GCs, want 1", got)
		}
	})

	t.Run("autofix with typed plugins suppresses pipelined GC before plugin dispatch", func(t *testing.T) {
		prevProcs := runtime.GOMAXPROCS(4)
		prevLimit, prevSample, prevDrain := hostMemoryLimit, hostHeapSample, hostDrainGC
		t.Cleanup(func() {
			runtime.GOMAXPROCS(prevProcs)
			hostMemoryLimit, hostHeapSample, hostDrainGC = prevLimit, prevSample, prevDrain
		})
		hostMemoryLimit = func() sysmem.MemoryLimit { return sysmem.MemoryLimit{Bytes: 512 * mib, Known: true} }

		var sampleMu sync.Mutex
		cur := heapSample{liveBytes: 100 * mib, objectsBytes: 100 * mib, gcCycles: 1}
		hostHeapSample = func() heapSample {
			sampleMu.Lock()
			defer sampleMu.Unlock()
			return cur
		}
		var calls, typedInputs atomic.Int32
		hostDrainGC = func() { calls.Add(1) }

		ready := make(chan struct{})
		third := make(chan struct{})
		provider := GenerationProviderFunc(func(context.Context, SourceSnapshot) (Generation, ReleaseFunc, error) {
			var programs []*program.Program
			var targets [][]string
			for i := range 3 {
				root := fmt.Sprintf("/review-typed-retain/p%d", i)
				name := tspath.ResolvePath(root, "entry.ts")
				names := []string{name}
				fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{name: "export const x = 0;"})
				host := hostfs.CreateCompilerHost(root, fsys)
				one := 1
				cfg := testLinterParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue, Checkers: &one}, names, host)
				cp, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(false, cfg, host, false, checkerpool.NewRightSizedCheckerPoolFactory(1, names, true))
				if err != nil {
					return Generation{}, nil, err
				}
				programs = append(programs, program.NewFromCompiler(cp))
				targets = append(targets, names)
			}
			return Generation{
				Native: NativeGeneration{
					Programs: programs, TargetsByProgram: targets,
					RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
						return []rule.ConfiguredRule{
							{Name: "native/observe", RequiresTypeInfo: true, Severity: rule.SeverityError, Run: func(ctx rule.RuleContext) rule.RuleListeners {
								switch ctx.SourceFile.FileName().AsString() {
								case "/review-typed-retain/p0/entry.ts":
									select {
									case <-ready:
									case <-time.After(5 * time.Second):
										t.Error("second project did not start")
									}
									sampleMu.Lock()
									cur = heapSample{liveBytes: 164 * mib, objectsBytes: 164 * mib, gcCycles: 2}
									sampleMu.Unlock()
								case "/review-typed-retain/p1/entry.ts":
									close(ready)
									select {
									case <-third:
									case <-time.After(5 * time.Second):
										t.Error("third project did not start")
									}
								case "/review-typed-retain/p2/entry.ts":
									close(third)
								}
								return nil
							}},
							{Name: "plugin/example", IsEslintPluginRule: true, Severity: rule.SeverityError},
						}
					},
				},
				Plugin: &PluginGeneration{ConfigForFile: func(string) EslintPluginFileConfig { return EslintPluginFileConfig{TypeServices: true} }},
				Target: TargetProjection{ReadText: func(_ string, s ast.SourceFileLike) (string, error) { return s.Text(), nil }},
			}, nil, nil
		})
		dispatcher := EslintPluginDispatchFunc(func(_ context.Context, req EslintPluginLintRequest) (*EslintPluginLintResult, error) {
			result := &EslintPluginLintResult{}
			for _, f := range req.Files {
				if f.TypeServices != nil && !f.TypeServices.SyntaxOnly {
					typedInputs.Add(1)
				}
				result.Results = append(result.Results, EslintPluginFileResult{FilePath: f.Path})
			}
			return result, nil
		})
		_, err := RunPipeline(t.Context(), NewAutofixRequest(provider, ObservationPolicy{Demand: ArtifactDemand{Native: rule.EditDemandAutofix, Plugin: rule.EditDemandAutofix}}, AutofixPolicy{StableRuleSets: true}, dispatcher))
		if err != nil {
			t.Fatal(err)
		}
		if typedInputs.Load() != 3 {
			t.Fatalf("typed inputs = %d, want 3", typedInputs.Load())
		}
		if got := calls.Load(); got != 0 {
			t.Fatalf("autofix with typed plugins forced %d pipelined GCs before plugin dispatch, want 0", got)
		}
	})

	t.Run("late GC observation at close preserves newer post-GC shard checker release", func(t *testing.T) {
		var sampleMu sync.Mutex
		cur := heapSample{liveBytes: 100 * mib, objectsBytes: 100 * mib, gcCycles: 1}
		sampler := func() heapSample {
			sampleMu.Lock()
			defer sampleMu.Unlock()
			return cur
		}
		var calls atomic.Int32
		adm := newProgramAdmissionWithCheckerBudget(4, 2, 1200, 128*mib)
		adm.enableLiveHeapFeedback(64*mib, 96*mib, sampler, func() { calls.Add(1) })
		adm.mu.Lock()
		adm.tracksPending = true
		adm.pendingUnits = 1
		hold := adm.reserveLocked(1, 250, false, false)
		u := adm.reserveLocked(1, 250, false, false)
		adm.mu.Unlock()
		defer hold.close()
		if err := u.acquireCheckerMemory(t.Context(), 80*mib, 80*mib); err != nil {
			t.Fatalf("acquireCheckerMemory: %v", err)
		}

		// A GC completes while u's checker is still live; u's shard then reclaims
		// its checker BEFORE close() runs, so close() must still credit that
		// post-GC release and trigger 1 background GC.
		sampleMu.Lock()
		cur = heapSample{liveBytes: 180 * mib, objectsBytes: 180 * mib, gcCycles: 2}
		sampleMu.Unlock()
		u.releaseReclaimedChecker()
		u.close()
		adm.waitBackgroundGC()
		if got := calls.Load(); got != 1 {
			t.Fatalf("post-GC shard checker release followed by close triggered %d GCs, want 1", got)
		}
	})

	t.Run("weight-only releases without checker bytes never trigger pipelined GC", func(t *testing.T) {
		var sampleMu sync.Mutex
		cur := heapSample{liveBytes: 100 * mib, objectsBytes: 100 * mib, gcCycles: 1}
		sampler := func() heapSample {
			sampleMu.Lock()
			defer sampleMu.Unlock()
			return cur
		}
		var calls atomic.Int32
		adm := newProgramAdmissionWithCheckerBudget(4, 2, 1200, 256*mib)
		adm.enableLiveHeapFeedback(64*mib, 96*mib, sampler, func() { calls.Add(1) })
		adm.mu.Lock()
		adm.tracksPending = true
		adm.pendingUnits = 1
		hold := adm.reserveLocked(1, 350, false, false)
		u := adm.reserveLocked(1, 650, false, false)
		adm.mu.Unlock()
		defer hold.close()

		asts := make([]*ast.SourceFile, 500)
		for i := range asts {
			asts[i] = &ast.SourceFile{}
		}
		u.finishBuildWithASTs(650, asts)
		if err := u.acquireCheckerMemory(t.Context(), 55*mib, 55*mib); err != nil {
			t.Fatalf("acquireCheckerMemory: %v", err)
		}
		sampleMu.Lock()
		cur = heapSample{liveBytes: 180 * mib, objectsBytes: 180 * mib, gcCycles: 1}
		sampleMu.Unlock()
		u.close()
		adm.waitBackgroundGC()
		if got := calls.Load(); got != 0 {
			t.Fatalf("closing 650-weight unit with only 55 MiB checker bytes triggered %d GCs, want 0", got)
		}
		adm.mu.Lock()
		if got := adm.memUsedLocked(); got != 350 {
			adm.mu.Unlock()
			t.Fatalf("memUsedLocked() after close = %d, want 350", got)
		}
		adm.mu.Unlock()
	})

	t.Run("two 35 MiB close-only releases after same GC preserve cumulative checker threshold", func(t *testing.T) {
		var sampleMu sync.Mutex
		cur := heapSample{liveBytes: 100 * mib, objectsBytes: 100 * mib, gcCycles: 1}
		sampler := func() heapSample {
			sampleMu.Lock()
			defer sampleMu.Unlock()
			return cur
		}
		var calls atomic.Int32
		adm := newProgramAdmissionWithCheckerBudget(4, 3, 1200, 256*mib)
		adm.enableLiveHeapFeedback(64*mib, 96*mib, sampler, func() { calls.Add(1) })
		adm.mu.Lock()
		adm.tracksPending = true
		adm.pendingUnits = 1
		hold := adm.reserveLocked(1, 200, false, false)
		u1 := adm.reserveLocked(1, 200, false, false)
		u2 := adm.reserveLocked(1, 200, false, false)
		adm.mu.Unlock()
		defer hold.close()
		for _, r := range []*programReservation{u1, u2} {
			if err := r.acquireCheckerMemory(t.Context(), 35*mib, 35*mib); err != nil {
				t.Fatalf("acquireCheckerMemory: %v", err)
			}
		}

		// GC completes while u1 and u2 are both live; u1 closes (below 64 MiB),
		// then a dispatcher refresh observes the new cycle before u2 closes.
		sampleMu.Lock()
		cur = heapSample{liveBytes: 180 * mib, objectsBytes: 180 * mib, gcCycles: 2}
		sampleMu.Unlock()
		u1.close()
		adm.mu.Lock()
		adm.refreshLiveHeapLocked()
		adm.mu.Unlock()
		u2.close()
		adm.waitBackgroundGC()
		if got := calls.Load(); got != 1 {
			t.Fatalf("two 35 MiB post-GC closes triggered %d GCs, want 1", got)
		}
	})
}

func TestRunLinterLazyCheckerSlotGroupingAndConcurrentInit(t *testing.T) {
	prevProcs := runtime.GOMAXPROCS(8)
	t.Cleanup(func() { runtime.GOMAXPROCS(prevProcs) })

	const root = "/linter-lazy-slot-grouping"
	const fileCount = 64
	files := make(map[string]string, fileCount)
	names := make([]string, 0, fileCount)
	for i := range fileCount {
		p := tspath.ResolvePath(root, fmt.Sprintf("m_%02d.ts", i))
		files[p] = fmt.Sprintf("export const v%d: number = %d;\n", i, i)
		names = append(names, p)
	}
	fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files)
	host := hostfs.CreateCompilerHost(root, fsys)
	four := 4
	cfg := testLinterParsedCommandLine(&core.CompilerOptions{
		Module:   core.ModuleKindESNext,
		NoLib:    core.TSTrue,
		Checkers: &four,
	}, names, host)

	buildProgram := func(t *testing.T) *program.Program {
		t.Helper()
		raw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
			false,
			cfg,
			host,
			false,
			checkerpool.NewReclaimableCheckerPoolFactory(len(names), names),
		)
		if err != nil {
			t.Fatalf("CreateProgram: %v", err)
		}
		return program.NewFromCompiler(raw)
	}

	t.Run("linting one shard leaves unused checker slots cold", func(t *testing.T) {
		prog := buildProgram(t)
		// Group all 64 files via CheckerSlotForFile without materializing checkers
		// to find one representative file per distinct shard.
		repBySlot := make(map[int]*ast.SourceFile, 4)
		for _, name := range names {
			sf := prog.GetSourceFile(name)
			slotIdx, ok := prog.CheckerSlotForFile(sf)
			if !ok {
				t.Fatalf("CheckerSlotForFile(%q) ok = false, want true", name)
			}
			if _, exists := repBySlot[slotIdx]; !exists {
				repBySlot[slotIdx] = sf
			}
		}
		if len(repBySlot) != 4 {
			t.Fatalf("expected 4 distinct slots, got %d", len(repBySlot))
		}

		targetSF := repBySlot[0]
		var linted int32
		plan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
			Programs:         []*program.Program{prog},
			TargetsByProgram: [][]string{{targetSF.FileName().AsString()}},
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name:             "test/lazy-slot-probe",
					RequiresTypeInfo: true,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						if ctx.TypeChecker == nil {
							t.Error("expected non-nil TypeChecker for active shard")
						}
						atomic.AddInt32(&linted, 1)
						return nil
					},
				}}
			},
		})
		if _, err := RunLinter(RunLinterOptions{LintPlan: plan}); err != nil {
			t.Fatalf("RunLinter: %v", err)
		}
		if atomic.LoadInt32(&linted) != 1 {
			t.Fatalf("linted = %d, want 1", linted)
		}

		// Enable reclamation AFTER RunLinter and probe every slot: only slot 0
		// should have a live materialized checker; slots 1..3 must remain nil.
		prog.EnableNativeShardReclamation()
		reclaimedSlots := 0
		for slotIdx, sf := range repBySlot {
			reclaimed := prog.ReclaimNativeShardChecker(sf)
			if slotIdx == 0 && !reclaimed {
				t.Fatalf("active slot 0 did not have a materialized checker after RunLinter")
			}
			if slotIdx != 0 && reclaimed {
				t.Fatalf("unused slot %d unexpectedly materialized a checker during RunLinter", slotIdx)
			}
			if reclaimed {
				reclaimedSlots++
			}
		}
		if reclaimedSlots != 1 {
			t.Fatalf("reclaimedSlots = %d, want 1", reclaimedSlots)
		}
	})

	t.Run("active shards materialize checkers concurrently inside workers without serial grouping init", func(t *testing.T) {
		prog := buildProgram(t)
		prog.EnableNativeShardReclamation()

		// Build a 2-file plan where file 0 needs fresh linting (assigned via
		// CheckerSlotForFile at index 0) and file 1 hits autofix reuse and fires
		// consumer.Report inside the grouping loop BEFORE wg.Queue launches.
		// Inside consumer.Report, slot 0 must NOT be materialized yet.
		sf0 := prog.GetSourceFile(names[0])
		sf1 := prog.GetSourceFile(names[1])
		slot0, ok := prog.CheckerSlotForFile(sf0)
		if !ok {
			t.Fatal("expected CheckerSlotForFile ok == true")
		}
		var groupedReportChecked atomic.Bool
		var materializedDuringGrouping atomic.Bool
		var activeSlotReached atomic.Bool

		checkPlan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
			Programs:         []*program.Program{prog},
			TargetsByProgram: [][]string{{names[0], names[1]}},
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name:             "test/grouping-laziness",
					RequiresTypeInfo: true,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						if ctx.SourceFile == sf0 && ctx.TypeChecker != nil {
							activeSlotReached.Store(true)
						}
						return nil
					},
				}}
			},
		})
		reuseSlot := &autofixProgramSlot{
			record: &autofixProgramRecord{files: make([]autofixFileRecord, 2)},
			reusableFiles: []*autofixPureFileRecord{
				nil,
				{
					diagnostics: []cachedRuleDiagnostic{{
						diagnostic: rule.RuleDiagnostic{
							RuleName: "test/grouping-laziness",
							Message:  rule.RuleMessage{Id: "cached", Description: "cached"},
						},
						usesBoundFile: true,
					}},
				},
			},
		}
		consumer := rule.DiagnosticConsumer{
			Report: func(d rule.RuleDiagnostic) {
				if d.SourceFile == sf1 && !activeSlotReached.Load() {
					groupedReportChecked.Store(true)
					if prog.ReclaimNativeShardChecker(sf0) {
						materializedDuringGrouping.Store(true)
					}
				}
			},
		}
		runLintRulesInProgramWithAutofix(
			&checkPlan.Programs()[0],
			programRunOptions{},
			consumer,
			reuseSlot,
		)
		if !groupedReportChecked.Load() {
			t.Fatalf("expected cached sf1 diagnostic to fire during grouping loop (slot0=%d)", slot0)
		}
		if materializedDuringGrouping.Load() {
			t.Fatal("grouping loop eagerly materialized sf0's checker before shard workers launched")
		}
		if !activeSlotReached.Load() {
			t.Fatal("expected sf0 shard worker to materialize and run with a non-nil checker")
		}

		// Verify all 4 shards execute concurrently with 4 distinct checker instances.
		fullProg := buildProgram(t)
		allEntered := make(chan struct{})
		release := make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		t.Cleanup(unblock)

		var mu sync.Mutex
		seen := make(map[*checker.Checker]struct{}, 4)
		fullPlan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
			Programs:         []*program.Program{fullProg},
			TargetsByProgram: [][]string{names},
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name:             "test/concurrent-4-shards",
					RequiresTypeInfo: true,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						if ctx.TypeChecker == nil {
							return nil
						}
						first := false
						mu.Lock()
						if _, ok := seen[ctx.TypeChecker]; !ok {
							seen[ctx.TypeChecker] = struct{}{}
							first = true
							if len(seen) == 4 {
								close(allEntered)
							}
						}
						mu.Unlock()
						if first {
							<-release
						}
						return nil
					},
				}}
			},
		})
		done := make(chan error, 1)
		go func() {
			_, err := RunLinter(RunLinterOptions{LintPlan: fullPlan})
			done <- err
		}()
		select {
		case <-allEntered:
		case <-time.After(5 * time.Second):
			unblock()
			t.Fatal("all 4 checker shards did not initialize and execute concurrently")
		}
		unblock()
		if err := <-done; err != nil {
			t.Fatalf("4-shard RunLinter: %v", err)
		}
	})
}

func TestPlanActiveCheckerSlotCountAndLazyReservationAccounting(t *testing.T) {
	prevGOMAXPROCS := runtime.GOMAXPROCS(8)
	t.Cleanup(func() { runtime.GOMAXPROCS(prevGOMAXPROCS) })

	const root = "/linter-active-slot-accounting"
	const fileCount = 64
	files := make(map[string]string, fileCount)
	names := make([]string, 0, fileCount)
	for i := range fileCount {
		p := tspath.ResolvePath(root, fmt.Sprintf("f_%02d.ts", i))
		files[p] = fmt.Sprintf("export const v%d: number = %d;\n", i, i)
		names = append(names, p)
	}
	fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files)
	host := hostfs.CreateCompilerHost(root, fsys)
	four := 4
	cfg := testLinterParsedCommandLine(&core.CompilerOptions{
		Module:   core.ModuleKindESNext,
		NoLib:    core.TSTrue,
		Checkers: &four,
	}, names, host)

	buildReclaimableProg := func(t *testing.T) *program.Program {
		t.Helper()
		raw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
			false,
			cfg,
			host,
			false,
			checkerpool.NewReclaimableCheckerPoolFactory(len(names), names),
		)
		if err != nil {
			t.Fatalf("CreateProgram: %v", err)
		}
		return program.NewFromCompiler(raw)
	}

	prog := buildReclaimableProg(t)
	repNames := make([]string, 4)
	foundSlots := 0
	for _, name := range names {
		sf := prog.GetSourceFile(name)
		slotIdx, ok := prog.CheckerSlotForFile(sf)
		if !ok {
			t.Fatalf("CheckerSlotForFile(%q) ok = false, want true", name)
		}
		if slotIdx >= 0 && slotIdx < 4 && repNames[slotIdx] == "" {
			repNames[slotIdx] = name
			foundSlots++
			if foundSlots == 4 {
				break
			}
		}
	}
	if foundSlots != 4 {
		t.Fatalf("found %d distinct slots, want 4", foundSlots)
	}

	typedRule := rule.ConfiguredRule{
		Name:             "test/typed",
		RequiresTypeInfo: true,
		Run:              func(rule.RuleContext) rule.RuleListeners { return nil },
	}
	untypedRule := rule.ConfiguredRule{
		Name: "test/untyped",
		Run:  func(rule.RuleContext) rule.RuleListeners { return nil },
	}

	fullPlan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
		Programs:         []*program.Program{prog},
		TargetsByProgram: [][]string{repNames},
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{typedRule}
		},
	})
	if got := planActiveCheckerSlotCount(nil, nil, 4); got != 0 {
		t.Fatalf("planActiveCheckerSlotCount(nil) = %d, want 0", got)
	}
	if got := planActiveCheckerSlotCount(&fullPlan.Programs()[0], nil, 0); got != 0 {
		t.Fatalf("planActiveCheckerSlotCount(maxCount=0) = %d, want 0", got)
	}
	if got := planActiveCheckerSlotCount(&fullPlan.Programs()[0], nil, 4); got != 4 {
		t.Fatalf("planActiveCheckerSlotCount(all 4 slots active) = %d, want 4", got)
	}

	// Marking 3 of 4 slots as reusable leaves only 1 active slot.
	partialReuse := &autofixProgramSlot{
		record: &autofixProgramRecord{files: make([]autofixFileRecord, 4)},
		reusableFiles: []*autofixPureFileRecord{
			nil,
			{},
			{},
			{},
		},
	}
	if got := planActiveCheckerSlotCount(&fullPlan.Programs()[0], partialReuse, 4); got != 1 {
		t.Fatalf("planActiveCheckerSlotCount(1 non-reusable slot) = %d, want 1", got)
	}

	// Mix: slot 0 typed, slot 1 typed (will be reused), slot 2 non-typed file
	// (!HasTypeChecker), slot 3 zero-native (e.g., per-glob 0-native or plugin-only).
	mixedPlan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
		Programs:         []*program.Program{prog},
		TargetsByProgram: [][]string{repNames},
		GetRulesForFile: func(sf *ast.SourceFile) []rule.ConfiguredRule {
			switch sf.FileName().AsString() {
			case repNames[0], repNames[1]:
				return []rule.ConfiguredRule{typedRule}
			case repNames[2]:
				return []rule.ConfiguredRule{untypedRule}
			default:
				return nil
			}
		},
	})
	mixedPlan.Programs()[0].Files[2].HasTypeChecker = false
	if got := planActiveCheckerSlotCount(&mixedPlan.Programs()[0], nil, 4); got != 2 {
		t.Fatalf("planActiveCheckerSlotCount(2 active typed slots) = %d, want 2", got)
	}
	mixedReuse := &autofixProgramSlot{
		record: &autofixProgramRecord{files: make([]autofixFileRecord, 4)},
		reusableFiles: []*autofixPureFileRecord{
			nil,
			{},
			nil,
			nil,
		},
	}
	if got := planActiveCheckerSlotCount(&mixedPlan.Programs()[0], mixedReuse, 4); got != 1 {
		t.Fatalf("planActiveCheckerSlotCount(1 active typed slot after reuse/non-typed/zero-native) = %d, want 1", got)
	}

	// Non-reclaimable default compiler pool conservatively falls back to maxCount.
	defaultRaw, err := projectfs.CreateProgramFromParsedConfigLenient(false, cfg, host)
	if err != nil {
		t.Fatalf("default CreateProgram: %v", err)
	}
	defaultProg := program.NewFromCompiler(defaultRaw)
	defaultPlan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
		Programs:         []*program.Program{defaultProg},
		TargetsByProgram: [][]string{{names[0]}},
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{typedRule}
		},
	})
	if got := planActiveCheckerSlotCount(&defaultPlan.Programs()[0], nil, 4); got != 4 {
		t.Fatalf("planActiveCheckerSlotCount(non-reclaimable pool) = %d, want conservative fallback 4", got)
	}
	if got := planActiveTypedFileUpperBound(&defaultPlan.Programs()[0], nil, 4); got != 4 {
		t.Fatalf("planActiveTypedFileUpperBound(non-reclaimable pool) = %d, want conservative fallback 4", got)
	}

	// End-to-end execution: with only 1 active slot (out of 4 configured)—slot 0
	// typed, slot 1 zero-native, slot 2 non-typed (!HasTypeChecker), slot 3
	// zero-native—and native shard reclamation enabled, reservation peaks at
	// 1*perChecker (not 4*perChecker) and returns to 0 immediately after the
	// active shard finishes, before res.close().
	execProg := buildReclaimableProg(t)
	execProg.EnableNativeShardReclamation()
	perChecker, configuredCount := program.EstimatedCheckerMemoryBytes(execProg)
	if perChecker == 0 || configuredCount != 4 {
		t.Fatalf("EstimatedCheckerMemoryBytes = (%d, %d), want (>0, 4)", perChecker, configuredCount)
	}
	execPlan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
		Programs:         []*program.Program{execProg},
		TargetsByProgram: [][]string{repNames},
		GetRulesForFile: func(sf *ast.SourceFile) []rule.ConfiguredRule {
			switch sf.FileName().AsString() {
			case repNames[0]:
				return []rule.ConfiguredRule{typedRule}
			case repNames[2]:
				return []rule.ConfiguredRule{untypedRule}
			default:
				return nil
			}
		},
	})
	execPlan.Programs()[0].Files[2].HasTypeChecker = false
	execution, err := prepareLintExecution(RunLinterOptions{
		LintPlan: execPlan,
		Consumer: rule.DiagnosticConsumer{
			Demand: rule.EditDemandNone,
			Report: func(rule.RuleDiagnostic) {},
		},
	}, ProgramComplete, false)
	if err != nil {
		t.Fatalf("prepareLintExecution: %v", err)
	}
	admission := newProgramAdmissionWithCheckerBudget(8, 2, defaultProgramMemoryBudget, 16*perChecker)
	admission.mu.Lock()
	res := admission.reserveLocked(4, 300, false, false)
	admission.mu.Unlock()
	defer res.close()

	execution.ctx = t.Context()
	execution.options.reservation = res
	execution.run(rule.DiagnosticConsumer{Report: func(rule.RuleDiagnostic) {}})

	admission.mu.Lock()
	peak := admission.wavePeakCheckerUsed
	usedAfterRun := admission.checkerMemUsed
	resBytes := res.checkerMemBytes
	admission.mu.Unlock()
	if peak != perChecker {
		t.Fatalf("wavePeakCheckerUsed = %d, want 1*perChecker (%d), not 4*perChecker (%d)", peak, perChecker, 4*perChecker)
	}
	if usedAfterRun != 0 || resBytes != 0 {
		t.Fatalf("checker memory after active shard reclaimed (before close): used=%d res=%d, want 0/0", usedAfterRun, resBytes)
	}

	// planActiveTypedFileUpperBound must bound eligible typed files without
	// initializing or partitioning a cold reclaimable checker pool.
	coldRaw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
		false,
		cfg,
		host,
		false,
		checkerpool.NewReclaimableCheckerPoolFactory(len(names), names),
	)
	if err != nil {
		t.Fatalf("cold CreateProgram: %v", err)
	}
	coldProg := program.NewFromCompiler(coldRaw)
	viewProbe, ok := coldRaw.GetCheckerPool().(interface{ HasInitializedView() bool })
	if !ok {
		t.Fatalf("expected checker pool implementing HasInitializedView, got %T", coldRaw.GetCheckerPool())
	}
	coldPlan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
		Programs:         []*program.Program{coldProg},
		TargetsByProgram: [][]string{names[:6]},
		GetRulesForFile: func(sf *ast.SourceFile) []rule.ConfiguredRule {
			if sf.FileName().AsString() == names[5] {
				return nil
			}
			return []rule.ConfiguredRule{typedRule}
		},
	})
	coldPlan.Programs()[0].Files[4].HasTypeChecker = false
	if got := planActiveTypedFileUpperBound(nil, nil, 4); got != 0 {
		t.Fatalf("planActiveTypedFileUpperBound(nil) = %d, want 0", got)
	}
	if got := planActiveTypedFileUpperBound(&coldPlan.Programs()[0], nil, 0); got != 0 {
		t.Fatalf("planActiveTypedFileUpperBound(maxCount=0) = %d, want 0", got)
	}
	if got := planActiveTypedFileUpperBound(&coldPlan.Programs()[0], nil, 4); got != 4 {
		t.Fatalf("planActiveTypedFileUpperBound(4 eligible) = %d, want 4", got)
	}
	coldReuse := &autofixProgramSlot{
		record: &autofixProgramRecord{files: make([]autofixFileRecord, 6)},
		reusableFiles: []*autofixPureFileRecord{
			nil,
			{},
			{},
			nil,
			nil,
			nil,
		},
	}
	if got := planActiveTypedFileUpperBound(&coldPlan.Programs()[0], coldReuse, 4); got != 2 {
		t.Fatalf("planActiveTypedFileUpperBound(2 eligible after reuse/non-typed/zero-native) = %d, want 2", got)
	}
	if viewProbe.HasInitializedView() {
		t.Fatal("planActiveTypedFileUpperBound unexpectedly initialized checker pool view")
	}
}

func TestMultiProgramPreAdmissionDefersQueuedCheckerPartitioning(t *testing.T) {
	// Constrain GOMAXPROCS to 2 and host memory to 4 GiB (maxPrograms=2,
	// budget=2 shards). Each 4-slot project estimates 4 shards (> budget 2), so
	// admission admits only 1 project at a time and queues the other 3.
	prevGOMAXPROCS := runtime.GOMAXPROCS(2)
	t.Cleanup(func() { runtime.GOMAXPROCS(prevGOMAXPROCS) })
	prevHostLimit := hostMemoryLimit
	hostMemoryLimit = func() sysmem.MemoryLimit {
		return sysmem.MemoryLimit{Bytes: 4 * gib, Known: true}
	}
	t.Cleanup(func() { hostMemoryLimit = prevHostLimit })

	const projectCount = 4
	const filesPerProject = 16
	four := 4

	type viewChecker interface{ HasInitializedView() bool }
	rawViews := make([]viewChecker, projectCount)
	progs := make([]*program.Program, projectCount)
	targets := make([][]string, projectCount)

	for pIdx := range projectCount {
		root := fmt.Sprintf("/linter-deferred-partition-%d", pIdx)
		files := make(map[string]string, filesPerProject)
		names := make([]string, 0, filesPerProject)
		for fIdx := range filesPerProject {
			p := tspath.ResolvePath(root, fmt.Sprintf("f_%02d.ts", fIdx))
			files[p] = fmt.Sprintf("export const v%d_%d: number = %d;\n", pIdx, fIdx, fIdx)
			names = append(names, p)
		}
		fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files)
		host := hostfs.CreateCompilerHost(root, fsys)
		cfg := testLinterParsedCommandLine(&core.CompilerOptions{
			Module:   core.ModuleKindESNext,
			NoLib:    core.TSTrue,
			Checkers: &four,
		}, names, host)
		raw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
			false,
			cfg,
			host,
			false,
			checkerpool.NewReclaimableCheckerPoolFactory(len(names), names),
		)
		if err != nil {
			t.Fatalf("CreateProgram %d: %v", pIdx, err)
		}
		vc, ok := raw.GetCheckerPool().(viewChecker)
		if !ok {
			t.Fatalf("project %d checker pool %T does not implement HasInitializedView", pIdx, raw.GetCheckerPool())
		}
		if vc.HasInitializedView() {
			t.Fatalf("project %d started with initialized view before RunLinter", pIdx)
		}
		rawViews[pIdx] = vc
		progs[pIdx] = program.NewFromCompiler(raw)
		targets[pIdx] = names
	}

	var firstObservedOnce sync.Once
	var unpartitionedAtFirstCallback atomic.Int32
	var initializedAtFirstCallback atomic.Int32

	plan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
		Programs:         progs,
		TargetsByProgram: targets,
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:             "test/observe-queued-views",
				RequiresTypeInfo: true,
				Run: func(rule.RuleContext) rule.RuleListeners {
					firstObservedOnce.Do(func() {
						var cold, warm int32
						for _, vc := range rawViews {
							if vc.HasInitializedView() {
								warm++
							} else {
								cold++
							}
						}
						unpartitionedAtFirstCallback.Store(cold)
						initializedAtFirstCallback.Store(warm)
					})
					return nil
				},
			}}
		},
	})

	if _, err := RunLinter(RunLinterOptions{LintPlan: plan}); err != nil {
		t.Fatalf("RunLinter: %v", err)
	}
	if gotCold, gotWarm := unpartitionedAtFirstCallback.Load(), initializedAtFirstCallback.Load(); gotCold != projectCount-1 || gotWarm != 1 {
		t.Fatalf("at first admitted rule callback: unpartitioned=%d initialized=%d, want %d/%d (queued projects must stay unpartitioned until admitted)",
			gotCold, gotWarm, projectCount-1, 1)
	}
	for pIdx, vc := range rawViews {
		if !vc.HasInitializedView() {
			t.Fatalf("project %d still had uninitialized view after RunLinter finished", pIdx)
		}
	}
}

func TestDefaultCompilerPoolPreAdmissionSerializesSingleFileProjectsUnderCheckerBudget(t *testing.T) {
	// With GOMAXPROCS=4 and a 600 MiB simulated host limit (checkerBudget=150 MiB,
	// maxPrograms=2, memBudget=1200), two 16-file default-pool 4-checker projects
	// targeting 1 file each stay below maxPrograms (2<=2), shard budget (2<=4),
	// and memory weight (~542<=1200), and 2 checkers (~65.5 MiB) would fit in
	// 150 MiB—while their real eager 8-checker cost (~262 MiB) exceeds 150 MiB.
	// Pre-admission must count all 4 checkers per default-pool project so
	// programAdmission engages and serializes the two projects.
	const limitBytes = uint64(600) << 20
	prevGOMAXPROCS := runtime.GOMAXPROCS(4)
	t.Cleanup(func() { runtime.GOMAXPROCS(prevGOMAXPROCS) })
	prevHostLimit := hostMemoryLimit
	hostMemoryLimit = func() sysmem.MemoryLimit {
		return sysmem.MemoryLimit{Bytes: limitBytes, Known: true}
	}
	t.Cleanup(func() { hostMemoryLimit = prevHostLimit })

	four := 4
	buildDefaultProj := func(pkg string) (*program.Program, string) {
		root := "/linter-default-pool-budget-" + pkg
		files := make(map[string]string, 16)
		names := make([]string, 0, 16)
		for i := range 16 {
			p := tspath.ResolvePath(root, fmt.Sprintf("f_%02d.ts", i))
			files[p] = fmt.Sprintf("export const v%d: number = %d;\n", i, i)
			names = append(names, p)
		}
		fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files)
		host := hostfs.CreateCompilerHost(root, fsys)
		cfg := testLinterParsedCommandLine(&core.CompilerOptions{
			Module:   core.ModuleKindESNext,
			NoLib:    core.TSTrue,
			Checkers: &four,
		}, names, host)
		raw, err := projectfs.CreateProgramFromParsedConfigLenient(false, cfg, host)
		if err != nil {
			t.Fatalf("CreateProgram %s: %v", pkg, err)
		}
		prog := program.NewFromCompiler(raw)
		if prog.HasReclaimableCheckerPool() {
			t.Fatalf("%s unexpectedly reported HasReclaimableCheckerPool == true", pkg)
		}
		return prog, names[0]
	}

	progA, entryA := buildDefaultProj("a")
	progB, entryB := buildDefaultProj("b")

	firstEntered := make(chan struct{})
	secondEntered := make(chan struct{}, 1)
	releaseFirst := make(chan struct{})
	releaseOnce := sync.OnceFunc(func() { close(releaseFirst) })
	t.Cleanup(releaseOnce)

	var active, peak, entered atomic.Int32
	plan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
		Programs:         []*program.Program{progA, progB},
		TargetsByProgram: [][]string{{entryA}, {entryB}},
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:             "test/default-pool-serialize",
				RequiresTypeInfo: true,
				Run: func(rule.RuleContext) rule.RuleListeners {
					cur := active.Add(1)
					for {
						prev := peak.Load()
						if cur <= prev || peak.CompareAndSwap(prev, cur) {
							break
						}
					}
					defer active.Add(-1)
					if entered.Add(1) == 1 {
						close(firstEntered)
						<-releaseFirst
					} else {
						select {
						case secondEntered <- struct{}{}:
						default:
						}
					}
					return nil
				},
			}}
		},
	})

	finished := make(chan struct{})
	done := make(chan error, 1)
	t.Cleanup(func() {
		releaseOnce()
		joinProgramAdmissionTestWorker(t, finished)
	})
	go func() {
		defer close(finished)
		_, err := RunLinter(RunLinterOptions{LintPlan: plan})
		done <- err
	}()

	select {
	case <-firstEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("neither default-pool project entered rule callback")
	}
	select {
	case <-secondEntered:
		t.Fatal("second 4-checker default-pool project ran concurrently while first held the 150 MiB checker budget")
	case <-time.After(40 * time.Millisecond):
	}
	if gotActive, gotPeak := active.Load(), peak.Load(); gotActive != 1 || gotPeak != 1 {
		t.Fatalf("while first project held checker budget: active/peak = %d/%d, want 1/1", gotActive, gotPeak)
	}
	releaseOnce()
	select {
	case <-secondEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("second project did not run after first released checker memory")
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("RunLinter: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("RunLinter did not finish")
	}
	if gotEntered, gotPeak, gotActive := entered.Load(), peak.Load(), active.Load(); gotEntered != 2 || gotPeak != 1 || gotActive != 0 {
		t.Fatalf("entered/peak/active = %d/%d/%d, want 2/1/0", gotEntered, gotPeak, gotActive)
	}
}

func TestShrinkSplitAccountingDoesNotInflateGCReleaseForColdSlots(t *testing.T) {
	t.Parallel()

	const mib = 1 << 20

	t.Run("cold dropped slots lower memWeight and checkerMemBytes without crediting releasedCheckerBytesSinceGC", func(t *testing.T) {
		t.Parallel()
		admission := newProgramAdmissionWithCheckerBudget(8, 4, constrainedProgramMemoryBudget, 512*mib)
		admission.mu.Lock()
		res := admission.reserveLocked(4, 1000, false, false)
		admission.mu.Unlock()
		defer res.close()

		prog := new(program.Program)
		if err := res.acquireProgramCheckerMemory(t.Context(), prog, 400*mib, 100*mib); err != nil {
			t.Fatalf("acquireProgramCheckerMemory: %v", err)
		}
		res.downgradeTypedAfterNativeWithShrunk(1, 300, []programCheckerShrink{{
			program:           prog,
			releasedBytes:     300 * mib,
			materializedBytes: 0,
			anchorBytes:       100 * mib,
		}})

		admission.mu.Lock()
		gotWeight := res.memWeight
		gotCheckerMem := res.checkerMemBytes
		gotProgMem := res.programCheckerBytes[prog]
		gotUsed := admission.checkerMemUsed
		gotReleasedSinceGC := admission.releasedCheckerBytesSinceGC
		admission.mu.Unlock()

		if gotWeight != 700 {
			t.Fatalf("memWeight = %d, want 700", gotWeight)
		}
		if gotCheckerMem != 100*mib || gotProgMem != 100*mib || gotUsed != 100*mib {
			t.Fatalf("checkerMemBytes/prog/used = %d/%d/%d, want %d/%d/%d", gotCheckerMem, gotProgMem, gotUsed, 100*mib, 100*mib, 100*mib)
		}
		if gotReleasedSinceGC != 0 {
			t.Fatalf("releasedCheckerBytesSinceGC = %d, want 0 for cold dropped slots", gotReleasedSinceGC)
		}
	})

	t.Run("partial materialized drop credits only materialized bytes even when checkerMemBytes drops to zero", func(t *testing.T) {
		t.Parallel()
		admission := newProgramAdmissionWithCheckerBudget(8, 4, constrainedProgramMemoryBudget, 512*mib)
		admission.mu.Lock()
		res := admission.reserveLocked(4, 1000, false, false)
		admission.mu.Unlock()
		defer res.close()

		prog := new(program.Program)
		if err := res.acquireProgramCheckerMemory(t.Context(), prog, 300*mib, 100*mib); err != nil {
			t.Fatalf("acquireProgramCheckerMemory: %v", err)
		}
		// Dropping 3 slots (300 MiB) with anchorBytes=0 zeroes res.checkerMemBytes
		// and res.perCheckerBytes while crediting only the 1 materialized checker
		// (100 MiB, not 0 or 300 MiB).
		res.releaseReclaimedProgramCheckers([]programCheckerShrink{{
			program:           prog,
			releasedBytes:     300 * mib,
			materializedBytes: 100 * mib,
			anchorBytes:       0,
		}})

		admission.mu.Lock()
		gotCheckerMem := res.checkerMemBytes
		gotPerChecker := res.perCheckerBytes
		gotProgEntries := len(res.programCheckerBytes)
		gotReleasedSinceGC := admission.releasedCheckerBytesSinceGC
		admission.mu.Unlock()

		if gotCheckerMem != 0 || gotPerChecker != 0 || gotProgEntries != 0 {
			t.Fatalf("checkerMemBytes/perChecker/progEntries = %d/%d/%d, want 0/0/0", gotCheckerMem, gotPerChecker, gotProgEntries)
		}
		if gotReleasedSinceGC != 100*mib {
			t.Fatalf("releasedCheckerBytesSinceGC = %d, want %d", gotReleasedSinceGC, 100*mib)
		}
	})
}

func TestMultiProgramGenerationLoadWithOuterReservation(t *testing.T) {
	t.Parallel()

	rawA, pathsA := createTestProgramWithFiles(t, map[string]string{
		"a.ts": "export const a: number = 1;\n",
	})
	rawB, pathsB := createTestProgramWithFiles(t, map[string]string{
		"b.ts": "export const b: number = 2;\n",
	})
	programs := wrapTestPrograms(rawA, rawB)
	perA, _ := program.EstimatedCheckerMemoryBytes(programs[0])
	perB, _ := program.EstimatedCheckerMemoryBytes(programs[1])
	if perA == 0 || perB == 0 {
		t.Fatalf("expected non-zero checker estimates, got (%d, %d)", perA, perB)
	}

	makePlan := func(t *testing.T, progs []*program.Program, targets [][]string, typedRules bool) *LintPlan {
		t.Helper()
		return mustPrepareLintPlan(t, PrepareLintPlanOptions{
			Programs:         progs,
			TargetsByProgram: targets,
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name:             "test/multi-prog-outer-res",
					RequiresTypeInfo: typedRules,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						return rule.RuleListeners{
							ast.KindIdentifier: func(node *ast.Node) {
								if typedRules && ctx.TypeChecker != nil {
									_ = ctx.TypeChecker.GetTypeAtLocation(node)
								}
							},
						}
					},
				}}
			},
		})
	}

	t.Run("deduplicates repeated Programs and tracks per-Program reservations when retained", func(t *testing.T) {
		t.Parallel()
		// Include programs[0] twice plus programs[1] to verify deduplication
		// and per-Program byte tracking when retained for plugins/owner.
		plan := makePlan(t, []*program.Program{programs[0], programs[0], programs[1]}, [][]string{
			{pathsA["a.ts"]},
			{pathsA["a.ts"]},
			{pathsB["b.ts"]},
		}, true)
		exec, err := prepareLintExecution(RunLinterOptions{LintPlan: plan}, ProgramComplete, false)
		if err != nil {
			t.Fatalf("prepareLintExecution: %v", err)
		}

		admission := newProgramAdmissionWithCheckerBudget(8, 2, constrainedProgramMemoryBudget, (perA+perB)*4)
		admission.mu.Lock()
		res := admission.reserveLocked(2, 100, false, false)
		admission.mu.Unlock()
		defer res.close()

		exec.ctx = t.Context()
		exec.options.reservation = res
		exec.retainProgramsUntilClose = true
		lintRes, _ := exec.run(rule.DiagnosticConsumer{Report: func(rule.RuleDiagnostic) {}})
		if lintRes.LintedFileCount != 3 {
			t.Fatalf("LintedFileCount = %d, want 3", lintRes.LintedFileCount)
		}

		admission.mu.Lock()
		gotBytes := res.checkerMemBytes
		gotPerChecker := res.perCheckerBytes
		gotA := res.programCheckerBytes[programs[0]]
		gotB := res.programCheckerBytes[programs[1]]
		admission.mu.Unlock()
		if gotBytes != perA+perB {
			t.Fatalf("reservation.checkerMemBytes = %d, want perA+perB (%d)", gotBytes, perA+perB)
		}
		if gotA != perA || gotB != perB {
			t.Fatalf("programCheckerBytes = (A=%d, B=%d), want (%d, %d)", gotA, gotB, perA, perB)
		}
		if gotPerChecker != 0 {
			t.Fatalf("reservation.perCheckerBytes = %d, want 0 when multiple Programs reserved", gotPerChecker)
		}
	})

	t.Run("unions distinct active checker slots across repeated tasks on one reclaimable Program", func(t *testing.T) {
		t.Parallel()
		const root = "/linter-multi-prog-slot-union"
		const fileCount = 16
		files := make(map[string]string, fileCount)
		names := make([]string, 0, fileCount)
		for i := range fileCount {
			p := tspath.ResolvePath(root, fmt.Sprintf("f%02d.ts", i))
			files[p] = fmt.Sprintf("export const v%d: number = %d;\n", i, i)
			names = append(names, p)
		}
		fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files)
		host := hostfs.CreateCompilerHost(root, fsys)
		four := 4
		cfg := testLinterParsedCommandLine(&core.CompilerOptions{
			Module:   core.ModuleKindESNext,
			NoLib:    core.TSTrue,
			Checkers: &four,
		}, names, host)
		rawMulti, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
			false,
			cfg,
			host,
			false,
			checkerpool.NewReclaimableCheckerPoolFactory(len(names), names),
		)
		if err != nil {
			t.Fatalf("CreateProgram: %v", err)
		}
		progMulti := program.NewFromCompiler(rawMulti)

		// Find two files assigned to distinct checker slots (and two in the same slot).
		var firstPath, disjointPath, sameSlotPath string
		firstSlot := -1
		for _, p := range names {
			sf := progMulti.GetSourceFile(p)
			if sf == nil {
				t.Fatalf("missing source file %s", p)
			}
			slotIdx, ok := progMulti.CheckerSlotForFile(sf)
			if !ok {
				t.Fatalf("expected reclaimable checker slot for %s", p)
			}
			if firstSlot == -1 {
				firstSlot = slotIdx
				firstPath = p
			} else if slotIdx == firstSlot && sameSlotPath == "" {
				sameSlotPath = p
			} else if slotIdx != firstSlot && disjointPath == "" {
				disjointPath = p
			}
		}
		if disjointPath == "" || sameSlotPath == "" {
			t.Fatalf("failed to find disjoint (%q) and same-slot (%q) files across 4-slot pool", disjointPath, sameSlotPath)
		}
		perMulti, _ := program.EstimatedCheckerMemoryBytes(progMulti)

		// Disjoint slots across two tasks sharing progMulti -> peak reservation
		// must be 2 * perMulti, and non-retained runs release back to 0 on exit.
		disjointPlan := makePlan(t, []*program.Program{progMulti, progMulti}, [][]string{
			{firstPath},
			{disjointPath},
		}, true)
		disjointExec, err := prepareLintExecution(RunLinterOptions{LintPlan: disjointPlan}, ProgramComplete, false)
		if err != nil {
			t.Fatalf("prepareLintExecution disjoint: %v", err)
		}
		admissionDisjoint := newProgramAdmissionWithCheckerBudget(8, 2, constrainedProgramMemoryBudget, perMulti*8)
		admissionDisjoint.mu.Lock()
		resDisjoint := admissionDisjoint.reserveLocked(2, 100, false, false)
		admissionDisjoint.mu.Unlock()
		defer resDisjoint.close()
		disjointExec.ctx = t.Context()
		disjointExec.options.reservation = resDisjoint
		disjointExec.run(rule.DiagnosticConsumer{Report: func(rule.RuleDiagnostic) {}})
		admissionDisjoint.mu.Lock()
		gotDisjointPeak := admissionDisjoint.wavePeakCheckerUsed
		gotDisjointAfter := resDisjoint.checkerMemBytes
		admissionDisjoint.mu.Unlock()
		if gotDisjointPeak != 2*perMulti {
			t.Fatalf("disjoint slots peak checkerMemUsed = %d, want 2*perMulti (%d)", gotDisjointPeak, 2*perMulti)
		}
		if gotDisjointAfter != 0 {
			t.Fatalf("disjoint slots checkerMemBytes after non-retained run = %d, want 0", gotDisjointAfter)
		}

		// Overlapping slots across two tasks sharing progMulti -> peak reservation
		// must be 1 * perMulti (and stays at 1 * perMulti when retained for plugins).
		overlapPlan := makePlan(t, []*program.Program{progMulti, progMulti}, [][]string{
			{firstPath},
			{sameSlotPath},
		}, true)
		overlapExec, err := prepareLintExecution(RunLinterOptions{LintPlan: overlapPlan}, ProgramComplete, false)
		if err != nil {
			t.Fatalf("prepareLintExecution overlap: %v", err)
		}
		admissionOverlap := newProgramAdmissionWithCheckerBudget(8, 2, constrainedProgramMemoryBudget, perMulti*8)
		admissionOverlap.mu.Lock()
		resOverlap := admissionOverlap.reserveLocked(2, 100, false, false)
		admissionOverlap.mu.Unlock()
		defer resOverlap.close()
		overlapExec.ctx = t.Context()
		overlapExec.options.reservation = resOverlap
		overlapExec.retainProgramsUntilClose = true
		overlapExec.run(rule.DiagnosticConsumer{Report: func(rule.RuleDiagnostic) {}})
		admissionOverlap.mu.Lock()
		gotOverlapPeak := admissionOverlap.wavePeakCheckerUsed
		gotOverlapAfter := resOverlap.checkerMemBytes
		admissionOverlap.mu.Unlock()
		if gotOverlapPeak != perMulti || gotOverlapAfter != perMulti {
			t.Fatalf("overlapping slots (peak, after) = (%d, %d), want (%d, %d)", gotOverlapPeak, gotOverlapAfter, perMulti, perMulti)
		}
	})

	t.Run("returns cleanly when outer reservation acquire is canceled", func(t *testing.T) {
		t.Parallel()
		plan := makePlan(t, programs, [][]string{{pathsA["a.ts"]}, {pathsB["b.ts"]}}, true)
		exec, err := prepareLintExecution(RunLinterOptions{LintPlan: plan}, ProgramComplete, false)
		if err != nil {
			t.Fatalf("prepareLintExecution: %v", err)
		}

		// Hold the entire budget in a sibling reservation so exec blocks on acquireCheckerMemory.
		budget := perA + perB
		admission := newProgramAdmissionWithCheckerBudget(8, 2, constrainedProgramMemoryBudget, budget)
		admission.mu.Lock()
		holder := admission.reserveLocked(1, 100, false, false)
		waiter := admission.reserveLocked(1, 100, false, false)
		admission.mu.Unlock()
		defer holder.close()
		defer waiter.close()
		if err := holder.acquireCheckerMemory(t.Context(), budget, budget); err != nil {
			t.Fatalf("holder acquire: %v", err)
		}

		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		exec.ctx = ctx
		exec.options.reservation = waiter
		lintRes, typeRes := exec.run(rule.DiagnosticConsumer{Report: func(rule.RuleDiagnostic) {}})
		if lintRes.LintedFileCount != 0 || typeRes != nil {
			t.Fatalf("canceled multi-program run = (files=%d, typeRes=%v), want (0, nil)", lintRes.LintedFileCount, typeRes)
		}
	})

	t.Run("routes shard claims, shard updates, and reclaimed checker release through child views", func(t *testing.T) {
		t.Parallel()
		const mib = uint64(1) << 20
		admission := newProgramAdmissionWithCheckerBudget(8, 2, constrainedProgramMemoryBudget, 400*mib)
		admission.mu.Lock()
		outer := admission.reserveLocked(2, 100, false, false)
		admission.mu.Unlock()
		defer outer.close()
		outer.retainUntilClose(1)

		progA := new(program.Program)
		progB := new(program.Program)
		outer.beginChildPrograms(2)
		childA, err := outer.acquireChildProgram(t.Context(), progA, 2, 40*mib, 40*mib)
		if err != nil {
			t.Fatalf("acquireChildProgram(progA): %v", err)
		}
		childB, err := outer.acquireChildProgram(t.Context(), progB, 2, 60*mib, 60*mib)
		if err != nil {
			t.Fatalf("acquireChildProgram(progB): %v", err)
		}

		if granted := childA.claimShards(4); granted != 4 {
			t.Fatalf("childA.claimShards(4) = %d, want 4", granted)
		}
		if granted := childB.claimShards(4); granted != 4 {
			t.Fatalf("childB.claimShards(4) = %d, want 4", granted)
		}
		admission.mu.Lock()
		if admission.shards != 8 {
			admission.mu.Unlock()
			t.Fatalf("admission.shards after claims = %d, want 8", admission.shards)
		}
		admission.mu.Unlock()

		childA.ready(2)
		childB.ready(2)
		admission.mu.Lock()
		if admission.shards != 4 {
			admission.mu.Unlock()
			t.Fatalf("admission.shards after both ready(2) = %d, want 4", admission.shards)
		}
		admission.mu.Unlock()

		childA.releaseReclaimedChecker()
		admission.mu.Lock()
		if outer.checkerMemBytes != 60*mib || admission.checkerMemUsed != 60*mib ||
			outer.programCheckerBytes[progA] != 0 || outer.programCheckerBytes[progB] != 60*mib {
			gotOuter, gotUsed := outer.checkerMemBytes, admission.checkerMemUsed
			gotA, gotB := outer.programCheckerBytes[progA], outer.programCheckerBytes[progB]
			admission.mu.Unlock()
			t.Fatalf("after childA release: outer=%d used=%d progA=%d progB=%d, want 60MiB/60MiB/0/60MiB", gotOuter, gotUsed, gotA, gotB)
		}
		admission.mu.Unlock()

		// Shrinking progB by 60MiB with a 20MiB anchor floor keeps progB at 20MiB.
		outer.releaseReclaimedProgramCheckers([]programCheckerShrink{{
			program:           progB,
			releasedBytes:     60 * mib,
			materializedBytes: 60 * mib,
			anchorBytes:       20 * mib,
		}})
		admission.mu.Lock()
		if outer.checkerMemBytes != 20*mib || admission.checkerMemUsed != 20*mib ||
			outer.programCheckerBytes[progB] != 20*mib {
			gotOuter, gotUsed, gotB := outer.checkerMemBytes, admission.checkerMemUsed, outer.programCheckerBytes[progB]
			admission.mu.Unlock()
			t.Fatalf("after progB shrink with 20MiB anchor: outer=%d used=%d progB=%d, want 20MiB", gotOuter, gotUsed, gotB)
		}
		admission.mu.Unlock()

		childA.done()
		childA.done()
		childA.finishChild()
		childB.done()
		childB.finishChild() // intentionally leave 1 shard unfinished to verify cleanup
		outer.endChildPrograms()

		admission.mu.Lock()
		gotShards, gotRemaining := admission.shards, outer.remaining
		admission.mu.Unlock()
		if gotShards != 1 || gotRemaining != 1 {
			t.Fatalf("after endChildPrograms: shards=%d remaining=%d, want retained floor 1", gotShards, gotRemaining)
		}
	})
}

func TestPostNativeTypedPluginShrinkPerProgramByteAccounting(t *testing.T) {
	t.Parallel()

	buildReclaimableProgram := func(t *testing.T, root string, fileCount int, declsPerFile int) (*program.Program, []string) {
		t.Helper()
		files := make(map[string]string, fileCount)
		names := make([]string, 0, fileCount)
		for i := range fileCount {
			p := tspath.ResolvePath(root, fmt.Sprintf("f%02d.ts", i))
			var sb strings.Builder
			for d := range declsPerFile {
				fmt.Fprintf(&sb, "export const v_%d_%d: number = %d;\n", i, d, d)
			}
			files[p] = sb.String()
			names = append(names, p)
		}
		fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files)
		host := hostfs.CreateCompilerHost(root, fsys)
		four := 4
		cfg := testLinterParsedCommandLine(&core.CompilerOptions{
			Module:   core.ModuleKindESNext,
			NoLib:    core.TSTrue,
			Checkers: &four,
		}, names, host)
		raw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
			false,
			cfg,
			host,
			false,
			checkerpool.NewReclaimableCheckerPoolFactory(len(names), names),
		)
		if err != nil {
			t.Fatalf("CreateProgram %s: %v", root, err)
		}
		prog := program.NewFromCompiler(raw)
		if got := prog.ConfiguredCheckerCount(); got != 4 {
			t.Fatalf("%s ConfiguredCheckerCount = %d, want 4", root, got)
		}
		return prog, names
	}

	stubDispatcher := func(onDispatch func(EslintPluginLintRequest)) EslintPluginDispatcher {
		return EslintPluginDispatchFunc(func(_ context.Context, req EslintPluginLintRequest) (*EslintPluginLintResult, error) {
			if len(req.Files) > 0 && onDispatch != nil {
				onDispatch(req)
			}
			return &EslintPluginLintResult{}, nil
		})
	}

	t.Run("multi-program typed plugin shrink releases exact per-program sum and materialized credit", func(t *testing.T) {
		t.Parallel()
		progSmall, namesSmall := buildReclaimableProgram(t, "/multi-typed-shrink-small", 12, 1)
		progLarge, namesLarge := buildReclaimableProgram(t, "/multi-typed-shrink-large", 32, 80)

		perSmall, countSmall := program.EstimatedCheckerMemoryBytes(progSmall)
		perLarge, countLarge := program.EstimatedCheckerMemoryBytes(progLarge)
		if countSmall != 4 || countLarge != 4 || perSmall == 0 || perLarge <= perSmall {
			t.Fatalf("unexpected checker estimates: small=(%d,%d) large=(%d,%d)", perSmall, countSmall, perLarge, countLarge)
		}

		// Unit-level lease verification with partial cold slots on progLarge:
		// materialize all 4 slots on progSmall (3 non-anchor materialized) and
		// only 1 non-anchor slot on progLarge (anchor + 1 non-anchor -> 2 cold slots dropped).
		for _, p := range namesSmall {
			sf := progSmall.GetSourceFile(p)
			_, rel := progSmall.TypeCheckerForFileExclusive(t.Context(), sf)
			rel()
		}
		anchorLarge := progLarge.GetSourceFile(namesLarge[0])
		anchorLargeSlot, ok := progLarge.CheckerSlotForFile(anchorLarge)
		if !ok {
			t.Fatal("missing checker slot for progLarge anchor")
		}
		var otherLargeSF *ast.SourceFile
		for _, p := range namesLarge[1:] {
			sf := progLarge.GetSourceFile(p)
			if slot, ok := progLarge.CheckerSlotForFile(sf); ok && slot != anchorLargeSlot {
				otherLargeSF = sf
				break
			}
		}
		if otherLargeSF == nil {
			t.Fatal("failed to find non-anchor slot file in progLarge")
		}
		_, relOther := progLarge.TypeCheckerForFileExclusive(t.Context(), otherLargeSF)
		relOther()

		plan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
			Programs:         []*program.Program{progSmall, progLarge},
			TargetsByProgram: [][]string{{namesSmall[0]}, {namesLarge[0]}},
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{Name: "plugin/typed", IsEslintPluginRule: true, RequiresTypeInfo: true}}
			},
		})
		inputs := buildEslintPluginFileInputs(plan, func(string) EslintPluginFileConfig {
			return EslintPluginFileConfig{TypeServices: true}
		}, true)
		lease, err := bindPluginTypeServices(t.Context(), plan, inputs)
		if err != nil {
			t.Fatalf("bindPluginTypeServices: %v", err)
		}
		defer lease.close()

		anchors := lease.typedPluginAnchors()
		if len(anchors) != 2 || anchors[0].program != progSmall || anchors[0].anchorBytes != perSmall ||
			anchors[1].program != progLarge || anchors[1].anchorBytes != perLarge {
			t.Fatalf("lease.typedPluginAnchors() = %+v, want [(small,%d), (large,%d)]", anchors, perSmall, perLarge)
		}

		slotsDropped, shrinks := lease.shrinkCheckersAfterNative()
		wantReleased := 3*perSmall + 3*perLarge
		wantMaterialized := 3*perSmall + 1*perLarge
		var gotReleased, gotMaterialized uint64
		for _, s := range shrinks {
			gotReleased += s.releasedBytes
			gotMaterialized += s.materializedBytes
		}
		if slotsDropped != 6 || len(shrinks) != 2 || gotReleased != wantReleased || gotMaterialized != wantMaterialized {
			t.Fatalf("shrinkCheckersAfterNative() = (slots=%d, shrinks=%+v, released=%d, mat=%d), want (6, 2, %d, %d)",
				slotsDropped, shrinks, gotReleased, gotMaterialized, wantReleased, wantMaterialized)
		}

		// Apply to a multi-Program outer reservation (perCheckerBytes == 0): must
		// release exact per-Program sum (NOT 0!) and credit only materializedBytes.
		totalBudget := 4*perSmall + 4*perLarge
		admission := newProgramAdmissionWithCheckerBudget(8, 4, defaultProgramMemoryBudget, totalBudget*2)
		admission.mu.Lock()
		res := admission.reserveLocked(4, 1000, false, false)
		admission.mu.Unlock()
		defer res.close()

		if err := res.acquireProgramCheckerMemory(t.Context(), progSmall, 4*perSmall, perSmall); err != nil {
			t.Fatalf("acquireProgramCheckerMemory small: %v", err)
		}
		if err := res.acquireProgramCheckerMemory(t.Context(), progLarge, 4*perLarge, perLarge); err != nil {
			t.Fatalf("acquireProgramCheckerMemory large: %v", err)
		}
		res.downgradeTypedAfterNativeWithShrunk(1, 0, shrinks)

		admission.mu.Lock()
		gotMem := res.checkerMemBytes
		gotUsed := admission.checkerMemUsed
		gotCredit := admission.releasedCheckerBytesSinceGC
		gotSmall := res.programCheckerBytes[progSmall]
		gotLarge := res.programCheckerBytes[progLarge]
		admission.mu.Unlock()
		if gotMem != perSmall+perLarge || gotUsed != perSmall+perLarge || gotSmall != perSmall || gotLarge != perLarge {
			t.Fatalf("after multi-Program shrink: checkerMem/used/small/large = (%d, %d, %d, %d), want (%d, %d, %d, %d)",
				gotMem, gotUsed, gotSmall, gotLarge, perSmall+perLarge, perSmall+perLarge, perSmall, perLarge)
		}
		if gotCredit != wantMaterialized {
			t.Fatalf("releasedCheckerBytesSinceGC = %d, want %d (materialized only)", gotCredit, wantMaterialized)
		}
	})

	t.Run("end-to-end multi-program typed observation shrinks and releases across both programs", func(t *testing.T) {
		t.Parallel()
		progSmall, namesSmall := buildReclaimableProgram(t, "/e2e-multi-typed-small", 12, 1)
		progLarge, namesLarge := buildReclaimableProgram(t, "/e2e-multi-typed-large", 32, 80)

		perSmall, _ := program.EstimatedCheckerMemoryBytes(progSmall)
		perLarge, _ := program.EstimatedCheckerMemoryBytes(progLarge)
		if perSmall == 0 || perLarge <= perSmall {
			t.Fatalf("unexpected checker estimates: small=%d large=%d", perSmall, perLarge)
		}

		budget := (4*perSmall + 4*perLarge) * 2
		admission := newProgramAdmissionWithCheckerBudget(8, 4, defaultProgramMemoryBudget, budget)
		admission.mu.Lock()
		res := admission.reserveLocked(4, 1000, false, false)
		admission.mu.Unlock()
		defer res.close()

		var (
			observedCheckerMem uint64
			observedCredit     uint64
			observedDispatches int
		)
		dispatcher := stubDispatcher(func(EslintPluginLintRequest) {
			admission.mu.Lock()
			observedDispatches++
			observedCheckerMem = res.checkerMemBytes
			observedCredit = admission.releasedCheckerBytesSinceGC
			admission.mu.Unlock()
		})

		policy := ObservationPolicy{
			Plugin:           PluginConcurrentJoined,
			ProgramExecution: ProgramComplete,
		}
		prepared, err := prepareObservation(
			t.Context(),
			func(context.Context) (Generation, ReleaseFunc, error) {
				return Generation{
					Native: NativeGeneration{
						Programs:         []*program.Program{progSmall, progLarge},
						TargetsByProgram: [][]string{namesSmall, namesLarge},
						RulesForFile: func(sf *ast.SourceFile) []rule.ConfiguredRule {
							rules := []rule.ConfiguredRule{{
								Name:             "test/native-typed",
								RequiresTypeInfo: true,
								Run: func(ctx rule.RuleContext) rule.RuleListeners {
									return rule.RuleListeners{
										ast.KindIdentifier: func(node *ast.Node) {
											if ctx.TypeChecker != nil {
												_ = ctx.TypeChecker.GetTypeAtLocation(node)
											}
										},
									}
								},
							}}
							if sf.FileName().AsString() == namesSmall[0] || sf.FileName().AsString() == namesLarge[0] {
								rules = append(rules, rule.ConfiguredRule{
									Name:               "plugin/typed",
									IsEslintPluginRule: true,
									RequiresTypeInfo:   true,
								})
							}
							return rules
						},
					},
					Target: TargetProjection{
						ReadText: func(_ string, source ast.SourceFileLike) (string, error) { return source.Text(), nil },
					},
					Plugin: &PluginGeneration{
						ConfigForFile: func(string) EslintPluginFileConfig {
							return EslintPluginFileConfig{TypeServices: true}
						},
					},
				}, nil, nil
			},
			SourceSnapshot{},
			policy,
			dispatcher,
			false,
			false,
			false,
			res,
			make(pluginSourceReadSlots, 2),
			nil,
		)
		if err != nil {
			t.Fatalf("prepareObservation: %v", err)
		}
		if len(prepared.typedPluginAnchors) != 2 ||
			prepared.typedPluginAnchors[0].anchorBytes+prepared.typedPluginAnchors[1].anchorBytes != perSmall+perLarge {
			t.Fatalf("prepared.typedPluginAnchors = %+v, want 2 anchors summing to %d",
				prepared.typedPluginAnchors, perSmall+perLarge)
		}
		if prepared.actualCheckerCount != 8 {
			t.Fatalf("prepared.actualCheckerCount = %d, want 8", prepared.actualCheckerCount)
		}

		if _, err := executePreparedObservation(t.Context(), prepared, SourceSnapshot{}, policy, dispatcher, false, false); err != nil {
			t.Fatalf("executePreparedObservation: %v", err)
		}
		if observedDispatches == 0 {
			t.Fatal("expected typed plugin dispatch to run")
		}
		if observedCheckerMem != perSmall+perLarge {
			t.Fatalf("checkerMemBytes during typed plugin = %d, want %d (released 3*small + 3*large)",
				observedCheckerMem, perSmall+perLarge)
		}
		wantCredit := 3*perSmall + 3*perLarge
		if observedCredit != wantCredit {
			t.Fatalf("releasedCheckerBytesSinceGC during typed plugin = %d, want %d", observedCredit, wantCredit)
		}
	})

	t.Run("mixed native and typed-plugin generation releases plugin program price not native program price", func(t *testing.T) {
		t.Parallel()
		buildNonShrinkableProgram := func(t *testing.T, root string, fileCount int, extraDecls int) (*program.Program, []string) {
			t.Helper()
			files := make(map[string]string, fileCount+extraDecls)
			var names []string
			for i := range fileCount {
				p := tspath.ResolvePath(root, fmt.Sprintf("f%d.ts", i))
				files[p] = fmt.Sprintf("export const v%d: number = %d;\n", i, i)
				names = append(names, p)
			}
			for i := range extraDecls {
				p := tspath.ResolvePath(root, fmt.Sprintf("d%d.d.ts", i))
				files[p] = fmt.Sprintf("declare const d%d: number;\n", i)
				names = append(names, p)
			}
			four := 4
			host := hostfs.CreateCompilerHost(root, hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files))
			cfg := testLinterParsedCommandLine(&core.CompilerOptions{
				Module:   core.ModuleKindESNext,
				NoLib:    core.TSTrue,
				Checkers: &four,
			}, names, host)
			raw, err := projectfs.CreateProgramFromParsedConfigLenient(false, cfg, host)
			if err != nil {
				t.Fatalf("CreateProgram(%s): %v", root, err)
			}
			return program.NewFromCompiler(raw), names[:fileCount]
		}

		// Non-shrinkable Program A is larger (higher perChecker, all 4 slots stay
		// live during plugin dispatch because A also has a typed plugin rule);
		// reclaimable Program B is smaller.
		progNonShrink, namesNonShrink := buildNonShrinkableProgram(t, "/mixed-native-prog", 32, 80)
		progPlugin, namesPlugin := buildReclaimableProgram(t, "/mixed-plugin-prog", 12, 1)

		perNative, _ := program.EstimatedCheckerMemoryBytes(progNonShrink)
		perPlugin, _ := program.EstimatedCheckerMemoryBytes(progPlugin)
		if perPlugin == 0 || perNative <= perPlugin {
			t.Fatalf("unexpected checker estimates: native=%d plugin=%d", perNative, perPlugin)
		}

		// Subcase A: progNonShrink runs native typed rules across all 4 slots and
		// stays retained for its typed plugin rule (4*perNative reserved and
		// non-shrinkable), while progPlugin runs only a typed plugin rule (0
		// native bytes reserved; 3 cold slots dropped on shrink). Dropping
		// progPlugin's unreserved slots MUST NOT reduce progNonShrink's balance,
		// and progPlugin's 1 anchor must be reserved before plugin dispatch.
		budget := (4*perNative + 4*perPlugin) * 2
		admissionA := newProgramAdmissionWithCheckerBudget(8, 4, defaultProgramMemoryBudget, budget)
		admissionA.mu.Lock()
		resA := admissionA.reserveLocked(4, 1000, false, false)
		admissionA.mu.Unlock()
		defer resA.close()

		var (
			observedMemA    uint64
			observedCreditA uint64
			dispatchesA     int
		)
		dispatcherA := stubDispatcher(func(EslintPluginLintRequest) {
			admissionA.mu.Lock()
			dispatchesA++
			observedMemA = resA.checkerMemBytes
			observedCreditA = admissionA.releasedCheckerBytesSinceGC
			admissionA.mu.Unlock()
		})
		policy := ObservationPolicy{
			Plugin:           PluginConcurrentJoined,
			ProgramExecution: ProgramComplete,
		}
		nativeSet := make(map[string]struct{}, len(namesNonShrink))
		for _, p := range namesNonShrink {
			nativeSet[p] = struct{}{}
		}
		preparedA, err := prepareObservation(
			t.Context(),
			func(context.Context) (Generation, ReleaseFunc, error) {
				return Generation{
					Native: NativeGeneration{
						Programs:         []*program.Program{progNonShrink, progPlugin},
						TargetsByProgram: [][]string{namesNonShrink, {namesPlugin[0]}},
						RulesForFile: func(sf *ast.SourceFile) []rule.ConfiguredRule {
							if _, isNative := nativeSet[sf.FileName().AsString()]; isNative {
								rules := []rule.ConfiguredRule{{
									Name:             "test/native-only-typed",
									RequiresTypeInfo: true,
									Run: func(ctx rule.RuleContext) rule.RuleListeners {
										return rule.RuleListeners{
											ast.KindIdentifier: func(node *ast.Node) {
												if ctx.TypeChecker != nil {
													_ = ctx.TypeChecker.GetTypeAtLocation(node)
												}
											},
										}
									},
								}}
								if sf.FileName().AsString() == namesNonShrink[0] {
									rules = append(rules, rule.ConfiguredRule{
										Name:               "plugin/non-shrink-anchor",
										IsEslintPluginRule: true,
										RequiresTypeInfo:   true,
									})
								}
								return rules
							}
							return []rule.ConfiguredRule{{
								Name:               "plugin/typed-only",
								IsEslintPluginRule: true,
								RequiresTypeInfo:   true,
							}}
						},
					},
					Target: TargetProjection{
						ReadText: func(_ string, source ast.SourceFileLike) (string, error) { return source.Text(), nil },
					},
					Plugin: &PluginGeneration{
						ConfigForFile: func(string) EslintPluginFileConfig {
							return EslintPluginFileConfig{TypeServices: true}
						},
					},
				}, nil, nil
			},
			SourceSnapshot{},
			policy,
			dispatcherA,
			false,
			false,
			false,
			resA,
			make(pluginSourceReadSlots, 2),
			nil,
		)
		if err != nil {
			t.Fatalf("prepareObservation subcase A: %v", err)
		}
		if _, err := executePreparedObservation(t.Context(), preparedA, SourceSnapshot{}, policy, dispatcherA, false, false); err != nil {
			t.Fatalf("executePreparedObservation subcase A: %v", err)
		}
		if dispatchesA == 0 {
			t.Fatal("subcase A: expected plugin dispatch")
		}
		wantMemA := 4*perNative + perPlugin
		if observedMemA != wantMemA {
			t.Fatalf("subcase A: checkerMemBytes = %d, want 4*perNative + perPlugin = %d (dropping B's unreserved slots must not reduce A's balance)",
				observedMemA, wantMemA)
		}
		if observedCreditA != 0 {
			t.Fatalf("subcase A: releasedCheckerBytesSinceGC = %d, want 0 (plugin slots were cold)", observedCreditA)
		}

		// Subcase B: both progNonShrink2 (non-shrinkable) and progPlugin2
		// (reclaimable) run native typed rules across all 4 slots AND have typed
		// plugin anchors (outer.perCheckerBytes == 0). Shrinking progPlugin2
		// releases 3*perPlugin (leaving 4*perNative + 1*perPlugin) and credits
		// 3*perPlugin materialized bytes without touching progNonShrink2.
		progNonShrink2, namesNonShrink2 := buildNonShrinkableProgram(t, "/mixed-native-prog-b", 32, 80)
		progPlugin2, namesPlugin2 := buildReclaimableProgram(t, "/mixed-plugin-prog-b", 12, 1)
		perNative2, _ := program.EstimatedCheckerMemoryBytes(progNonShrink2)
		perPlugin2, _ := program.EstimatedCheckerMemoryBytes(progPlugin2)

		admissionB := newProgramAdmissionWithCheckerBudget(8, 4, defaultProgramMemoryBudget, (4*perNative2+4*perPlugin2)*2)
		admissionB.mu.Lock()
		resB := admissionB.reserveLocked(4, 1000, false, false)
		admissionB.mu.Unlock()
		defer resB.close()

		var (
			observedMemB    uint64
			observedCreditB uint64
			dispatchesB     int
		)
		dispatcherB := stubDispatcher(func(EslintPluginLintRequest) {
			admissionB.mu.Lock()
			dispatchesB++
			observedMemB = resB.checkerMemBytes
			observedCreditB = admissionB.releasedCheckerBytesSinceGC
			admissionB.mu.Unlock()
		})
		preparedB, err := prepareObservation(
			t.Context(),
			func(context.Context) (Generation, ReleaseFunc, error) {
				return Generation{
					Native: NativeGeneration{
						Programs:         []*program.Program{progNonShrink2, progPlugin2},
						TargetsByProgram: [][]string{namesNonShrink2, namesPlugin2},
						RulesForFile: func(sf *ast.SourceFile) []rule.ConfiguredRule {
							rules := []rule.ConfiguredRule{{
								Name:             "test/native-typed",
								RequiresTypeInfo: true,
								Run: func(ctx rule.RuleContext) rule.RuleListeners {
									return rule.RuleListeners{
										ast.KindIdentifier: func(node *ast.Node) {
											if ctx.TypeChecker != nil {
												_ = ctx.TypeChecker.GetTypeAtLocation(node)
											}
										},
									}
								},
							}}
							if sf.FileName().AsString() == namesNonShrink2[0] || sf.FileName().AsString() == namesPlugin2[0] {
								rules = append(rules, rule.ConfiguredRule{
									Name:               "plugin/typed",
									IsEslintPluginRule: true,
									RequiresTypeInfo:   true,
								})
							}
							return rules
						},
					},
					Target: TargetProjection{
						ReadText: func(_ string, source ast.SourceFileLike) (string, error) { return source.Text(), nil },
					},
					Plugin: &PluginGeneration{
						ConfigForFile: func(string) EslintPluginFileConfig {
							return EslintPluginFileConfig{TypeServices: true}
						},
					},
				}, nil, nil
			},
			SourceSnapshot{},
			policy,
			dispatcherB,
			false,
			false,
			false,
			resB,
			make(pluginSourceReadSlots, 2),
			nil,
		)
		if err != nil {
			t.Fatalf("prepareObservation subcase B: %v", err)
		}
		if _, err := executePreparedObservation(t.Context(), preparedB, SourceSnapshot{}, policy, dispatcherB, false, false); err != nil {
			t.Fatalf("executePreparedObservation subcase B: %v", err)
		}
		if dispatchesB == 0 {
			t.Fatal("subcase B: expected plugin dispatch")
		}
		wantMemB := 4*perNative2 + perPlugin2
		if observedMemB != wantMemB {
			t.Fatalf("subcase B: checkerMemBytes = %d, want 4*perNative + perPlugin = %d", observedMemB, wantMemB)
		}
		if observedCreditB != 3*perPlugin2 {
			t.Fatalf("subcase B: releasedCheckerBytesSinceGC = %d, want 3*perPlugin = %d", observedCreditB, 3*perPlugin2)
		}

		// Subcase C: a native-only sibling Program with NO plugin anchor and NO
		// owner lease releases its checker reservation as soon as its native pass
		// finishes, leaving only the anchored plugin Program charged at dispatch.
		progNativeOnly, namesNativeOnly := buildReclaimableProgram(t, "/mixed-native-only-c", 32, 80)
		progPlugin3, namesPlugin3 := buildReclaimableProgram(t, "/mixed-plugin-prog-c", 12, 1)
		perNative3, _ := program.EstimatedCheckerMemoryBytes(progNativeOnly)
		perPlugin3, _ := program.EstimatedCheckerMemoryBytes(progPlugin3)

		admissionC := newProgramAdmissionWithCheckerBudget(8, 4, defaultProgramMemoryBudget, (4*perNative3+4*perPlugin3)*2)
		admissionC.mu.Lock()
		resC := admissionC.reserveLocked(4, 1000, false, false)
		admissionC.mu.Unlock()
		defer resC.close()

		var (
			observedMemC uint64
			dispatchesC  int
		)
		dispatcherC := stubDispatcher(func(EslintPluginLintRequest) {
			admissionC.mu.Lock()
			dispatchesC++
			observedMemC = resC.checkerMemBytes
			admissionC.mu.Unlock()
		})
		nativeOnlySet := make(map[string]struct{}, len(namesNativeOnly))
		for _, p := range namesNativeOnly {
			nativeOnlySet[p] = struct{}{}
		}
		preparedC, err := prepareObservation(
			t.Context(),
			func(context.Context) (Generation, ReleaseFunc, error) {
				return Generation{
					Native: NativeGeneration{
						Programs:         []*program.Program{progNativeOnly, progPlugin3},
						TargetsByProgram: [][]string{namesNativeOnly, {namesPlugin3[0]}},
						RulesForFile: func(sf *ast.SourceFile) []rule.ConfiguredRule {
							if _, isNative := nativeOnlySet[sf.FileName().AsString()]; isNative {
								return []rule.ConfiguredRule{{
									Name:             "test/native-only",
									RequiresTypeInfo: true,
									Run: func(ctx rule.RuleContext) rule.RuleListeners {
										return rule.RuleListeners{
											ast.KindIdentifier: func(node *ast.Node) {
												if ctx.TypeChecker != nil {
													_ = ctx.TypeChecker.GetTypeAtLocation(node)
												}
											},
										}
									},
								}}
							}
							return []rule.ConfiguredRule{{
								Name:               "plugin/typed-only",
								IsEslintPluginRule: true,
								RequiresTypeInfo:   true,
							}}
						},
					},
					Target: TargetProjection{
						ReadText: func(_ string, source ast.SourceFileLike) (string, error) { return source.Text(), nil },
					},
					Plugin: &PluginGeneration{
						ConfigForFile: func(string) EslintPluginFileConfig {
							return EslintPluginFileConfig{TypeServices: true}
						},
					},
				}, nil, nil
			},
			SourceSnapshot{},
			policy,
			dispatcherC,
			false,
			false,
			false,
			resC,
			make(pluginSourceReadSlots, 2),
			nil,
		)
		if err != nil {
			t.Fatalf("prepareObservation subcase C: %v", err)
		}
		if _, err := executePreparedObservation(t.Context(), preparedC, SourceSnapshot{}, policy, dispatcherC, false, false); err != nil {
			t.Fatalf("executePreparedObservation subcase C: %v", err)
		}
		if dispatchesC == 0 {
			t.Fatal("subcase C: expected plugin dispatch")
		}
		if observedMemC != perPlugin3 {
			t.Fatalf("subcase C: checkerMemBytes = %d, want only anchored perPlugin (%d)", observedMemC, perPlugin3)
		}
	})

	t.Run("prepareObservation deduplicates duplicate programs in actualCheckerCount and guards nil lease", func(t *testing.T) {
		t.Parallel()
		progDup, namesDup := buildReclaimableProgram(t, "/dup-actual-checker-count", 12, 1)
		prepared, err := prepareObservation(
			t.Context(),
			func(context.Context) (Generation, ReleaseFunc, error) {
				return Generation{
					Native: NativeGeneration{
						Programs:         []*program.Program{progDup, progDup},
						TargetsByProgram: [][]string{{namesDup[0]}, {namesDup[1]}},
						RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
							return nil
						},
					},
				}, nil, nil
			},
			SourceSnapshot{},
			ObservationPolicy{Plugin: PluginConcurrentJoined, ProgramExecution: ProgramComplete},
			nil,
			false,
			false,
			false,
			nil,
			make(pluginSourceReadSlots, 1),
			nil,
		)
		if err != nil {
			t.Fatalf("prepareObservation: %v", err)
		}
		defer prepared.lease.close()
		defer prepared.native.close()
		if prepared.actualCheckerCount != 4 {
			t.Fatalf("actualCheckerCount with duplicate program = %d, want 4 (deduplicated)", prepared.actualCheckerCount)
		}
		if (&pluginTask{types: []*pluginTypeLease{nil}}).usesTypeCheckers() {
			t.Fatal("pluginTask with nil lease unexpectedly reported usesTypeCheckers() = true")
		}
	})

	t.Run("shrinking unused slots on typed-plugin-only Program B preserves non-shrinkable Program A checkers and reserves B anchor", func(t *testing.T) {
		t.Parallel()
		buildFourSlotProgram := func(root string, allowShrink bool) (*program.Program, []string) {
			const fileCount = 12
			files := make(map[string]string, fileCount)
			names := make([]string, 0, fileCount)
			for i := range fileCount {
				p := tspath.ResolvePath(root, fmt.Sprintf("f%02d.ts", i))
				files[p] = fmt.Sprintf("export const v_%d: number = %d;\n", i, i)
				names = append(names, p)
			}
			fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files)
			host := hostfs.CreateCompilerHost(root, fsys)
			four := 4
			cfg := testLinterParsedCommandLine(&core.CompilerOptions{
				Module:   core.ModuleKindESNext,
				NoLib:    core.TSTrue,
				Checkers: &four,
			}, names, host)
			raw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
				false,
				cfg,
				host,
				false,
				checkerpool.NewRightSizedCheckerPoolFactory(len(names), names, allowShrink),
			)
			if err != nil {
				t.Fatalf("CreateProgram %s: %v", root, err)
			}
			prog := program.NewFromCompiler(raw)
			if got := prog.ConfiguredCheckerCount(); got != 4 {
				t.Fatalf("%s ConfiguredCheckerCount = %d, want 4", root, got)
			}
			return prog, names
		}

		// Program A: 4-slot pool with shrinking disabled, native rules on all 4 slots + typed plugin.
		// Program B: identical 4-slot pool with shrinking enabled, 0 native rules + typed plugin.
		progA, namesA := buildFourSlotProgram("/shrink-preserve-a", false)
		progB, namesB := buildFourSlotProgram("/shrink-preserve-b", true)
		perA, _ := program.EstimatedCheckerMemoryBytes(progA)
		perB, _ := program.EstimatedCheckerMemoryBytes(progB)
		if perA == 0 || perA != perB {
			t.Fatalf("expected identical non-zero checker estimates, got A=%d B=%d", perA, perB)
		}

		budget := (4*perA + 4*perB) * 2
		admission := newProgramAdmissionWithCheckerBudget(8, 4, defaultProgramMemoryBudget, budget)
		admission.mu.Lock()
		res := admission.reserveLocked(4, 1000, false, false)
		admission.mu.Unlock()
		defer res.close()

		var (
			observedTotal   uint64
			observedA       uint64
			observedB       uint64
			observedCredit  uint64
			queriedSessions int
		)
		dispatcher := EslintPluginDispatchFunc(func(ctx context.Context, req EslintPluginLintRequest) (*EslintPluginLintResult, error) {
			if len(req.Files) == 0 {
				return &EslintPluginLintResult{}, nil
			}
			for _, f := range req.Files {
				if f.TypeServices == nil {
					return nil, fmt.Errorf("missing TypeServices on %s", f.Path)
				}
				svc := f.TypeServices
				result, err := QueryEslintPluginTypes(ctx, EslintPluginTypeRequest{
					Session:    svc.Session,
					Generation: svc.Binding.Generation,
					Queries:    []typeservice.Query{{Scope: svc.Binding.Scope, Request: &typeservice.CheckerRequest{Op: "void"}}},
				})
				if err != nil {
					return nil, fmt.Errorf("QueryEslintPluginTypes(%s): %w", f.Path, err)
				}
				if len(result.Packets) != 1 {
					return nil, fmt.Errorf("QueryEslintPluginTypes(%s) returned %d packets, want 1", f.Path, len(result.Packets))
				}
			}
			admission.mu.Lock()
			queriedSessions += len(req.Files)
			observedTotal = res.checkerMemBytes
			observedA = res.programCheckerBytes[progA]
			observedB = res.programCheckerBytes[progB]
			observedCredit = admission.releasedCheckerBytesSinceGC
			admission.mu.Unlock()
			return &EslintPluginLintResult{}, nil
		})

		aSet := make(map[string]struct{}, len(namesA))
		for _, p := range namesA {
			aSet[p] = struct{}{}
		}
		policy := ObservationPolicy{
			Plugin:           PluginConcurrentJoined,
			ProgramExecution: ProgramComplete,
		}
		prepared, err := prepareObservation(
			t.Context(),
			func(context.Context) (Generation, ReleaseFunc, error) {
				return Generation{
					Native: NativeGeneration{
						Programs:         []*program.Program{progA, progB},
						TargetsByProgram: [][]string{namesA, {namesB[0]}},
						RulesForFile: func(sf *ast.SourceFile) []rule.ConfiguredRule {
							name := sf.FileName().AsString()
							if _, isA := aSet[name]; isA {
								rules := []rule.ConfiguredRule{{
									Name:             "test/native-a",
									RequiresTypeInfo: true,
									Run: func(ctx rule.RuleContext) rule.RuleListeners {
										return rule.RuleListeners{
											ast.KindIdentifier: func(node *ast.Node) {
												if ctx.TypeChecker != nil {
													_ = ctx.TypeChecker.GetTypeAtLocation(node)
												}
											},
										}
									},
								}}
								if name == namesA[0] {
									rules = append(rules, rule.ConfiguredRule{
										Name:               "plugin/typed-a",
										IsEslintPluginRule: true,
										RequiresTypeInfo:   true,
									})
								}
								return rules
							}
							return []rule.ConfiguredRule{{
								Name:               "plugin/typed-b",
								IsEslintPluginRule: true,
								RequiresTypeInfo:   true,
							}}
						},
					},
					Target: TargetProjection{
						ReadText: func(_ string, source ast.SourceFileLike) (string, error) { return source.Text(), nil },
					},
					Plugin: &PluginGeneration{
						ConfigForFile: func(string) EslintPluginFileConfig {
							return EslintPluginFileConfig{TypeServices: true}
						},
					},
				}, nil, nil
			},
			SourceSnapshot{},
			policy,
			dispatcher,
			false,
			false,
			false,
			res,
			make(pluginSourceReadSlots, 2),
			nil,
		)
		if err != nil {
			t.Fatalf("prepareObservation: %v", err)
		}
		if _, err := executePreparedObservation(t.Context(), prepared, SourceSnapshot{}, policy, dispatcher, false, false); err != nil {
			t.Fatalf("executePreparedObservation: %v", err)
		}
		if queriedSessions != 2 {
			t.Fatalf("queriedSessions = %d, want 2 (both Program A and Program B plugin sessions)", queriedSessions)
		}
		if gotA, gotB := progA.ConfiguredCheckerCount(), progB.ConfiguredCheckerCount(); gotA != 4 || gotB != 1 {
			t.Fatalf("post-shrink ConfiguredCheckerCount = (A=%d, B=%d), want (4, 1)", gotA, gotB)
		}
		// Program A keeps all 4 live checkers (non-shrinkable) and Program B uses 1 anchor -> 5 checkers total.
		wantTotal := 4*perA + perB
		if observedTotal != wantTotal || observedA != 4*perA || observedB != perB {
			t.Fatalf("at plugin dispatch: (total=%d, A=%d, B=%d), want (total=%d, A=%d, B=%d)",
				observedTotal, observedA, observedB, wantTotal, 4*perA, perB)
		}
		if observedCredit != 0 {
			t.Fatalf("releasedCheckerBytesSinceGC = %d, want 0 (Program B dropped only unreserved cold slots)", observedCredit)
		}
	})
}

func TestMultiProgramGenerationLoadRespectsBudgetsInRunPipeline(t *testing.T) {
	t.Run("two typed programs exceeding 48 MiB checker budget run sequentially", func(t *testing.T) {
		prevProcs := runtime.GOMAXPROCS(2)
		t.Cleanup(func() { runtime.GOMAXPROCS(prevProcs) })
		prevLimit := hostMemoryLimit
		hostMemoryLimit = func() sysmem.MemoryLimit {
			return sysmem.MemoryLimit{Known: true, Bytes: 192 << 20} // 48 MiB checker budget
		}
		t.Cleanup(func() { hostMemoryLimit = prevLimit })

		buildOneCheckerProgram := func(root, fileName string) (*program.Program, string) {
			p := tspath.ResolvePath(root, fileName)
			fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
				p: "export const x: number = 1;\n",
			})
			host := hostfs.CreateCompilerHost(root, fsys)
			one := 1
			cfg := testLinterParsedCommandLine(&core.CompilerOptions{
				Module:   core.ModuleKindESNext,
				NoLib:    core.TSTrue,
				Checkers: &one,
			}, []string{p}, host)
			raw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(false, cfg, host, false, nil)
			if err != nil {
				t.Fatalf("CreateProgram %s: %v", root, err)
			}
			prog := program.NewFromCompiler(raw)
			per, count := program.EstimatedCheckerMemoryBytes(prog)
			budget := programbudget.CheckerMemoryBudgetBytes(hostMemoryLimit())
			if count != 1 || per == 0 || per >= budget || 2*per <= budget {
				t.Fatalf("unexpected setup: per=%d count=%d budget=%d (want per < budget < 2*per)", per, count, budget)
			}
			return prog, p
		}

		progA, pathA := buildOneCheckerProgram("/pipeline-budget-a", "a.ts")
		progB, pathB := buildOneCheckerProgram("/pipeline-budget-b", "b.ts")

		var inFlight, peakInFlight, ran atomic.Int32
		provider := pipelinePlanProvider{
			plan: GenerationPlan{
				Loads: []GenerationLoad{
					{
						CheckerCount:  2,
						RootFileCount: 2,
						TargetCount:   2,
						Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
							return Generation{
								Native: NativeGeneration{
									Programs:         []*program.Program{progA, progB},
									TargetsByProgram: [][]string{{pathA}, {pathB}},
									RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
										return []rule.ConfiguredRule{{
											Name:             "test/typed-budget",
											RequiresTypeInfo: true,
											Run: func(ctx rule.RuleContext) rule.RuleListeners {
												return rule.RuleListeners{
													ast.KindVariableStatement: func(*ast.Node) {
														cur := inFlight.Add(1)
														for {
															prev := peakInFlight.Load()
															if cur <= prev || peakInFlight.CompareAndSwap(prev, cur) {
																break
															}
														}
														time.Sleep(40 * time.Millisecond)
														ran.Add(1)
														inFlight.Add(-1)
													},
												}
											},
										}}
									},
								},
							}, nil, nil
						},
					},
					{
						// Second empty load triggers top-level programAdmission scheduling
						// so Load 0 runs with an outer programReservation.
						Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
							return Generation{}, nil, nil
						},
					},
				},
			},
		}

		if _, err := RunPipeline(t.Context(), NewLintRequest(
			provider,
			ObservationPolicy{Plugin: PluginConcurrentJoined, ProgramExecution: ProgramComplete},
			nil,
		)); err != nil {
			t.Fatalf("RunPipeline: %v", err)
		}
		if gotRan := ran.Load(); gotRan != 2 {
			t.Fatalf("ran = %d, want 2", gotRan)
		}
		if gotPeak := peakInFlight.Load(); gotPeak != 1 {
			t.Fatalf("peak concurrent typed programs = %d, want 1 (2 × ~32 MiB exceeds 48 MiB budget)", gotPeak)
		}
	})

	t.Run("three single-file source-only programs respect GOMAXPROCS=2 active shard limit", func(t *testing.T) {
		prevProcs := runtime.GOMAXPROCS(2)
		t.Cleanup(func() { runtime.GOMAXPROCS(prevProcs) })

		makeSourceOnly := func(root, fileName string) (*program.Program, string) {
			p := tspath.ResolvePath(root, fileName)
			fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
				p: "export const v = 1;\n",
			})
			host := hostfs.CreateCompilerHost(root, fsys)
			cfg := testLinterParsedCommandLine(&core.CompilerOptions{
				Module: core.ModuleKindESNext,
				NoLib:  core.TSTrue,
			}, []string{p}, host)
			raw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(false, cfg, host, false, nil)
			if err != nil {
				t.Fatalf("CreateProgram %s: %v", root, err)
			}
			return program.NewSourceOnlyFromCompiler(raw), p
		}

		prog0, p0 := makeSourceOnly("/pipeline-shards-0", "a.ts")
		prog1, p1 := makeSourceOnly("/pipeline-shards-1", "b.ts")
		prog2, p2 := makeSourceOnly("/pipeline-shards-2", "c.ts")
		progs := []*program.Program{prog0, prog1, prog2}

		var inFlight, peakInFlight, ran atomic.Int32
		provider := pipelinePlanProvider{
			plan: GenerationPlan{
				Loads: []GenerationLoad{
					{
						TargetCount: 3,
						Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
							return Generation{
								Native: NativeGeneration{
									Programs:         progs,
									TargetsByProgram: [][]string{{p0}, {p1}, {p2}},
									RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
										return []rule.ConfiguredRule{{
											Name: "test/source-only-shard-cap",
											Run: func(ctx rule.RuleContext) rule.RuleListeners {
												return rule.RuleListeners{
													ast.KindVariableStatement: func(*ast.Node) {
														cur := inFlight.Add(1)
														for {
															prev := peakInFlight.Load()
															if cur <= prev || peakInFlight.CompareAndSwap(prev, cur) {
																break
															}
														}
														time.Sleep(40 * time.Millisecond)
														ran.Add(1)
														inFlight.Add(-1)
													},
												}
											},
										}}
									},
								},
							}, nil, nil
						},
					},
					{
						Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
							return Generation{}, nil, nil
						},
					},
				},
			},
		}

		if _, err := RunPipeline(t.Context(), NewLintRequest(
			provider,
			ObservationPolicy{Plugin: PluginConcurrentJoined, ProgramExecution: ProgramComplete},
			nil,
		)); err != nil {
			t.Fatalf("RunPipeline: %v", err)
		}
		if gotRan := ran.Load(); gotRan != 3 {
			t.Fatalf("ran = %d, want 3", gotRan)
		}
		if gotPeak := peakInFlight.Load(); gotPeak > 2 {
			t.Fatalf("peak overlapping source-only rule callbacks = %d, want <= 2 (GOMAXPROCS=2)", gotPeak)
		}
	})

	t.Run("oversized single typed program still makes forward progress without overlapping sibling", func(t *testing.T) {
		prevProcs := runtime.GOMAXPROCS(2)
		t.Cleanup(func() { runtime.GOMAXPROCS(prevProcs) })
		prevLimit := hostMemoryLimit
		hostMemoryLimit = func() sysmem.MemoryLimit {
			// 64 MiB host limit -> 16 MiB checker budget (< ~32 MiB single checker).
			return sysmem.MemoryLimit{Known: true, Bytes: 64 << 20}
		}
		t.Cleanup(func() { hostMemoryLimit = prevLimit })

		rawA, pathsA := createTestProgramWithFiles(t, map[string]string{"a.ts": "export const a: number = 1;\n"})
		rawB, pathsB := createTestProgramWithFiles(t, map[string]string{"b.ts": "export const b: number = 2;\n"})
		progs := wrapTestPrograms(rawA, rawB)

		var inFlight, peakInFlight, ran atomic.Int32
		provider := pipelinePlanProvider{
			plan: GenerationPlan{
				Loads: []GenerationLoad{
					{
						CheckerCount:  2,
						RootFileCount: 2,
						TargetCount:   2,
						Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
							return Generation{
								Native: NativeGeneration{
									Programs:         progs,
									TargetsByProgram: [][]string{{pathsA["a.ts"]}, {pathsB["b.ts"]}},
									RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
										return []rule.ConfiguredRule{{
											Name:             "test/oversized-single",
											RequiresTypeInfo: true,
											Run: func(ctx rule.RuleContext) rule.RuleListeners {
												return rule.RuleListeners{
													ast.KindVariableStatement: func(*ast.Node) {
														cur := inFlight.Add(1)
														for {
															prev := peakInFlight.Load()
															if cur <= prev || peakInFlight.CompareAndSwap(prev, cur) {
																break
															}
														}
														time.Sleep(30 * time.Millisecond)
														ran.Add(1)
														inFlight.Add(-1)
													},
												}
											},
										}}
									},
								},
							}, nil, nil
						},
					},
					{
						Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
							return Generation{}, nil, nil
						},
					},
				},
			},
		}

		if _, err := RunPipeline(t.Context(), NewLintRequest(
			provider,
			ObservationPolicy{Plugin: PluginConcurrentJoined, ProgramExecution: ProgramComplete},
			nil,
		)); err != nil {
			t.Fatalf("RunPipeline: %v", err)
		}
		if gotRan := ran.Load(); gotRan != 2 {
			t.Fatalf("ran = %d, want 2", gotRan)
		}
		if gotPeak := peakInFlight.Load(); gotPeak != 1 {
			t.Fatalf("peak concurrent oversized typed programs = %d, want 1", gotPeak)
		}
	})

	t.Run("ProgramPhases TypeCheck warm checkers still respect 48 MiB native concurrency limit", func(t *testing.T) {
		prevProcs := runtime.GOMAXPROCS(2)
		t.Cleanup(func() { runtime.GOMAXPROCS(prevProcs) })
		prevLimit := hostMemoryLimit
		hostMemoryLimit = func() sysmem.MemoryLimit {
			return sysmem.MemoryLimit{Known: true, Bytes: 192 << 20} // 48 MiB checker budget
		}
		t.Cleanup(func() { hostMemoryLimit = prevLimit })

		buildOneCheckerProgram := func(root, fileName string) (*program.Program, string) {
			p := tspath.ResolvePath(root, fileName)
			fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
				p: "export const x: number = 1;\n",
			})
			host := hostfs.CreateCompilerHost(root, fsys)
			one := 1
			cfg := testLinterParsedCommandLine(&core.CompilerOptions{
				Module:   core.ModuleKindESNext,
				NoLib:    core.TSTrue,
				Checkers: &one,
			}, []string{p}, host)
			raw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(false, cfg, host, false, nil)
			if err != nil {
				t.Fatalf("CreateProgram %s: %v", root, err)
			}
			return program.NewFromCompiler(raw), p
		}

		progA, pathA := buildOneCheckerProgram("/pipeline-warm-a", "a.ts")
		progB, pathB := buildOneCheckerProgram("/pipeline-warm-b", "b.ts")

		var inFlight, peakInFlight, ran atomic.Int32
		provider := pipelinePlanProvider{
			plan: GenerationPlan{
				Loads: []GenerationLoad{
					{
						CheckerCount:  2,
						RootFileCount: 2,
						TargetCount:   2,
						Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
							return Generation{
								Native: NativeGeneration{
									Programs:         []*program.Program{progA, progB},
									TargetsByProgram: [][]string{{pathA}, {pathB}},
									TypeCheck:        true,
									RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
										return []rule.ConfiguredRule{{
											Name:             "test/warm-typed-budget",
											RequiresTypeInfo: true,
											Run: func(ctx rule.RuleContext) rule.RuleListeners {
												return rule.RuleListeners{
													ast.KindVariableStatement: func(*ast.Node) {
														cur := inFlight.Add(1)
														for {
															prev := peakInFlight.Load()
															if cur <= prev || peakInFlight.CompareAndSwap(prev, cur) {
																break
															}
														}
														time.Sleep(40 * time.Millisecond)
														ran.Add(1)
														inFlight.Add(-1)
													},
												}
											},
										}}
									},
								},
							}, nil, nil
						},
					},
					{
						Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
							return Generation{}, nil, nil
						},
					},
				},
			},
		}

		if _, err := RunPipeline(t.Context(), NewLintRequest(
			provider,
			ObservationPolicy{Plugin: PluginConcurrentJoined, ProgramExecution: ProgramPhases},
			nil,
		)); err != nil {
			t.Fatalf("RunPipeline: %v", err)
		}
		if gotRan := ran.Load(); gotRan != 2 {
			t.Fatalf("ran = %d, want 2", gotRan)
		}
		if gotPeak := peakInFlight.Load(); gotPeak != 1 {
			t.Fatalf("peak concurrent warm-checker native callbacks = %d, want 1 (64 MiB exceeds 48 MiB budget)", gotPeak)
		}
	})

	t.Run("first child in second load respects GOMAXPROCS=2 while first load is busy", func(t *testing.T) {
		prevProcs := runtime.GOMAXPROCS(2)
		t.Cleanup(func() { runtime.GOMAXPROCS(prevProcs) })

		makeSourceOnlyBatch := func(root string, count int) (*program.Program, []string) {
			files := make(map[string]string, count)
			names := make([]string, 0, count)
			for i := range count {
				p := tspath.ResolvePath(root, fmt.Sprintf("f%02d.ts", i))
				files[p] = fmt.Sprintf("export const v%d = %d;\n", i, i)
				names = append(names, p)
			}
			fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files)
			host := hostfs.CreateCompilerHost(root, fsys)
			cfg := testLinterParsedCommandLine(&core.CompilerOptions{
				Module: core.ModuleKindESNext,
				NoLib:  core.TSTrue,
			}, names, host)
			raw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(false, cfg, host, false, nil)
			if err != nil {
				t.Fatalf("CreateProgram %s: %v", root, err)
			}
			return program.NewSourceOnlyFromCompiler(raw), names
		}

		progLoad1, pathsLoad1 := makeSourceOnlyBatch("/pipeline-load1", 1)
		progLoad2Big, pathsLoad2Big := makeSourceOnlyBatch("/pipeline-load2-big", 64)
		progLoad2Small, pathsLoad2Small := makeSourceOnlyBatch("/pipeline-load2-small", 1)

		load1Started := make(chan struct{})
		load2Started := make(chan struct{})
		var (
			load1Once    sync.Once
			load2Once    sync.Once
			inFlight     atomic.Int32
			peakInFlight atomic.Int32
			ran          atomic.Int32
		)

		trackCallback := func(onEnter func(), hold func()) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name: "test/load-shard-cap",
				Run: func(ctx rule.RuleContext) rule.RuleListeners {
					return rule.RuleListeners{
						ast.KindVariableStatement: func(*ast.Node) {
							cur := inFlight.Add(1)
							for {
								prev := peakInFlight.Load()
								if cur <= prev || peakInFlight.CompareAndSwap(prev, cur) {
									break
								}
							}
							if onEnter != nil {
								onEnter()
							}
							if hold != nil {
								hold()
							}
							ran.Add(1)
							inFlight.Add(-1)
						},
					}
				},
			}}
		}

		provider := pipelinePlanProvider{
			plan: GenerationPlan{
				Loads: []GenerationLoad{
					{
						TargetCount: 1,
						Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
							return Generation{
								Native: NativeGeneration{
									Programs:         []*program.Program{progLoad1},
									TargetsByProgram: [][]string{pathsLoad1},
									RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
										return trackCallback(
											func() { load1Once.Do(func() { close(load1Started) }) },
											func() {
												select {
												case <-load2Started:
												case <-time.After(2 * time.Second):
												}
												time.Sleep(60 * time.Millisecond)
											},
										)
									},
								},
							}, nil, nil
						},
					},
					{
						TargetCount: 65,
						Acquire: func(ctx context.Context) (Generation, ReleaseFunc, error) {
							select {
							case <-load1Started:
							case <-ctx.Done():
								return Generation{}, nil, ctx.Err()
							case <-time.After(2 * time.Second):
							}
							return Generation{
								Native: NativeGeneration{
									Programs:         []*program.Program{progLoad2Big, progLoad2Small},
									TargetsByProgram: [][]string{pathsLoad2Big, pathsLoad2Small},
									RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
										return trackCallback(
											func() { load2Once.Do(func() { close(load2Started) }) },
											func() { time.Sleep(2 * time.Millisecond) },
										)
									},
								},
							}, nil, nil
						},
					},
				},
			},
		}

		if _, err := RunPipeline(t.Context(), NewLintRequest(
			provider,
			ObservationPolicy{Plugin: PluginConcurrentJoined, ProgramExecution: ProgramComplete},
			nil,
		)); err != nil {
			t.Fatalf("RunPipeline: %v", err)
		}
		if gotRan := ran.Load(); gotRan != 66 {
			t.Fatalf("ran = %d, want 66", gotRan)
		}
		if gotPeak := peakInFlight.Load(); gotPeak > 2 {
			t.Fatalf("peak overlapping callbacks across loads = %d, want <= 2 (GOMAXPROCS=2)", gotPeak)
		}

		// Also verify child.claimShards shrinks an overestimated initial shard grant.
		admission := newProgramAdmissionWithCheckerBudget(2, 2, defaultProgramMemoryBudget, 0)
		admission.mu.Lock()
		outer := admission.reserveLocked(1, 100, false, false)
		admission.mu.Unlock()
		defer outer.close()
		outer.beginChildPrograms(2)
		defer outer.endChildPrograms()
		child, err := outer.acquireChildProgram(t.Context(), nil, 2, 0, 0)
		if err != nil {
			t.Fatalf("acquireChildProgram: %v", err)
		}
		defer child.finishChild()
		if got := child.claimShards(1); got != 1 {
			t.Fatalf("child.claimShards(1) after grant=2 = %d, want 1", got)
		}
		admission.mu.Lock()
		gotShards := admission.shards
		gotChildShards := outer.childShards
		admission.mu.Unlock()
		if gotShards != 1 || gotChildShards != 1 {
			t.Fatalf("after shrink claimShards(1): (admission.shards=%d, outer.childShards=%d), want (1, 1)", gotShards, gotChildShards)
		}
	})

	t.Run("completed single-checker programs and checkers become GC-eligible while later children run", func(t *testing.T) {
		prevProcs := runtime.GOMAXPROCS(2)
		t.Cleanup(func() { runtime.GOMAXPROCS(prevProcs) })
		prevLimit := hostMemoryLimit
		hostMemoryLimit = func() sysmem.MemoryLimit {
			return sysmem.MemoryLimit{Known: true, Bytes: 192 << 20} // 48 MiB checker budget
		}
		t.Cleanup(func() { hostMemoryLimit = prevLimit })

		var (
			weakProg0    weak.Pointer[program.Program]
			weakChecker0 atomic.Pointer[weak.Pointer[checker.Checker]]
			checkedInP1  atomic.Bool
			p0Collected  atomic.Bool
			c0Collected  atomic.Bool
			ran          atomic.Int32
		)
		path0 := tspath.ResolvePath("/pipeline-gc-0", "f0.ts")
		path1 := tspath.ResolvePath("/pipeline-gc-1", "f1.ts")
		path2 := tspath.ResolvePath("/pipeline-gc-2", "f2.ts")
		path3 := tspath.ResolvePath("/pipeline-gc-3", "f3.ts")

		buildFreshProgram := func(p string) *program.Program {
			root := tspath.GetDirectoryPath(p)
			fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
				p: "export const val: number = 1;\n",
			})
			host := hostfs.CreateCompilerHost(root, fsys)
			one := 1
			cfg := testLinterParsedCommandLine(&core.CompilerOptions{
				Module:   core.ModuleKindESNext,
				NoLib:    core.TSTrue,
				Checkers: &one,
			}, []string{p}, host)
			raw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(false, cfg, host, false, nil)
			if err != nil {
				t.Fatalf("CreateProgram %s: %v", p, err)
			}
			return program.NewFromCompiler(raw)
		}

		provider := pipelinePlanProvider{
			plan: GenerationPlan{
				Loads: []GenerationLoad{
					{
						CheckerCount:  4,
						RootFileCount: 4,
						TargetCount:   4,
						Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
							p0 := buildFreshProgram(path0)
							weakProg0 = weak.Make(p0)
							progs := []*program.Program{
								p0,
								buildFreshProgram(path1),
								buildFreshProgram(path2),
								buildFreshProgram(path3),
							}
							return Generation{
								Native: NativeGeneration{
									Programs:         progs,
									TargetsByProgram: [][]string{{path0}, {path1}, {path2}, {path3}},
									RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
										return []rule.ConfiguredRule{{
											Name:             "test/gc-completed-program",
											RequiresTypeInfo: true,
											Run: func(ctx rule.RuleContext) rule.RuleListeners {
												name := ctx.SourceFile.FileName().AsString()
												return rule.RuleListeners{
													ast.KindVariableStatement: func(node *ast.Node) {
														if ctx.TypeChecker != nil {
															_ = ctx.TypeChecker.GetTypeAtLocation(node)
														}
														if name == path0 && ctx.TypeChecker != nil {
															wp := weak.Make(ctx.TypeChecker)
															weakChecker0.Store(&wp)
														}
														if name == path1 {
															checkedInP1.Store(true)
															for range 12 {
																runtime.GC()
																pGone := weakProg0.Value() == nil
																wc := weakChecker0.Load()
																cGone := wc != nil && wc.Value() == nil
																if pGone && cGone {
																	p0Collected.Store(true)
																	c0Collected.Store(true)
																	break
																}
																time.Sleep(2 * time.Millisecond)
															}
														}
														ran.Add(1)
													},
												}
											},
										}}
									},
								},
							}, nil, nil
						},
					},
					{
						Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
							return Generation{}, nil, nil
						},
					},
				},
			},
		}

		if _, err := RunPipeline(t.Context(), NewLintRequest(
			provider,
			ObservationPolicy{Plugin: PluginConcurrentJoined, ProgramExecution: ProgramComplete},
			nil,
		)); err != nil {
			t.Fatalf("RunPipeline: %v", err)
		}
		if gotRan := ran.Load(); gotRan != 4 {
			t.Fatalf("ran = %d, want 4", gotRan)
		}
		if !checkedInP1.Load() {
			t.Fatal("expected GC check to execute during program 1")
		}
		if !p0Collected.Load() || !c0Collected.Load() {
			t.Fatalf("while program 1 ran: weakProg0 collected=%v, weakChecker0 collected=%v, want both true",
				p0Collected.Load(), c0Collected.Load())
		}
	})
}

func TestCheckerMemoryHoldAndWaitDeadlockFreedom(t *testing.T) {
	t.Parallel()

	const mib = uint64(1) << 20

	t.Run("concurrent ensureProgramCheckerAnchors acquires atomically without AB-BA deadlock", func(t *testing.T) {
		t.Parallel()
		admission := newProgramAdmissionWithCheckerBudget(8, 2, defaultProgramMemoryBudget, 300*mib)
		admission.mu.Lock()
		res1 := admission.reserveLocked(1, 100, false, false)
		res2 := admission.reserveLocked(1, 100, false, false)
		admission.mu.Unlock()

		progA, progB := &program.Program{}, &program.Program{}
		progC, progD := &program.Program{}, &program.Program{}

		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()

		var (
			inFlight        atomic.Int32
			peakInFlight    atomic.Int32
			peakCheckerUsed uint64
		)
		done1 := make(chan error, 1)
		done2 := make(chan error, 1)
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			err := res1.ensureProgramCheckerAnchors(ctx, []programCheckerAnchor{
				{program: progA, anchorBytes: 150 * mib},
				{program: progB, anchorBytes: 200 * mib},
			})
			if err == nil {
				cur := inFlight.Add(1)
				for {
					prev := peakInFlight.Load()
					if cur <= prev || peakInFlight.CompareAndSwap(prev, cur) {
						break
					}
				}
				admission.mu.Lock()
				gotA := res1.programCheckerBytes[progA]
				gotB := res1.programCheckerBytes[progB]
				if admission.checkerMemUsed > peakCheckerUsed {
					peakCheckerUsed = admission.checkerMemUsed
				}
				admission.mu.Unlock()
				if gotA != 150*mib || gotB != 200*mib {
					err = fmt.Errorf("res1 anchors = (%d, %d), want (%d, %d)", gotA, gotB, 150*mib, 200*mib)
				}
				time.Sleep(15 * time.Millisecond)
				inFlight.Add(-1)
			}
			res1.close()
			done1 <- err
		}()
		go func() {
			defer wg.Done()
			err := res2.ensureProgramCheckerAnchors(ctx, []programCheckerAnchor{
				{program: progC, anchorBytes: 150 * mib},
				{program: progD, anchorBytes: 200 * mib},
			})
			if err == nil {
				cur := inFlight.Add(1)
				for {
					prev := peakInFlight.Load()
					if cur <= prev || peakInFlight.CompareAndSwap(prev, cur) {
						break
					}
				}
				admission.mu.Lock()
				gotC := res2.programCheckerBytes[progC]
				gotD := res2.programCheckerBytes[progD]
				if admission.checkerMemUsed > peakCheckerUsed {
					peakCheckerUsed = admission.checkerMemUsed
				}
				admission.mu.Unlock()
				if gotC != 150*mib || gotD != 200*mib {
					err = fmt.Errorf("res2 anchors = (%d, %d), want (%d, %d)", gotC, gotD, 150*mib, 200*mib)
				}
				time.Sleep(15 * time.Millisecond)
				inFlight.Add(-1)
			}
			res2.close()
			done2 <- err
		}()

		for _, ch := range []chan error{done1, done2} {
			select {
			case err := <-ch:
				if err != nil {
					t.Fatalf("ensureProgramCheckerAnchors failed: %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("deadlock in concurrent ensureProgramCheckerAnchors")
			}
		}
		wg.Wait()

		if gotPeak := peakInFlight.Load(); gotPeak != 1 {
			t.Fatalf("peak concurrent atomic anchor holders = %d, want 1 (350 MiB each > 300 MiB budget)", gotPeak)
		}
		admission.mu.Lock()
		gotUsed := admission.checkerMemUsed
		gotHolders := admission.checkerHolders
		gotWaitingHolders := admission.holdingCheckerWaiters
		gotPeakBytes := peakCheckerUsed
		admission.mu.Unlock()
		if gotUsed != 0 || gotHolders != 0 || gotWaitingHolders != 0 {
			t.Fatalf("after close: (used=%d, holders=%d, holdingWaiters=%d), want (0, 0, 0)", gotUsed, gotHolders, gotWaitingHolders)
		}
		if gotPeakBytes != 350*mib {
			t.Fatalf("peakCheckerUsed = %d, want %d (atomic serialization)", gotPeakBytes, 350*mib)
		}
	})

	t.Run("concurrent multi-Program loads with retained checkers break AB-BA hold-and-wait cycle", func(t *testing.T) {
		t.Parallel()
		admission := newProgramAdmissionWithCheckerBudget(8, 2, defaultProgramMemoryBudget, 300*mib)
		admission.mu.Lock()
		res1 := admission.reserveLocked(1, 100, false, false)
		res2 := admission.reserveLocked(1, 100, false, false)
		admission.mu.Unlock()

		progA, progB := &program.Program{}, &program.Program{}
		progC, progD := &program.Program{}, &program.Program{}

		res1.beginChildPrograms(2)
		res2.beginChildPrograms(2)

		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()

		// Both loads acquire and finish their first retained Program (150 MiB each = 300 MiB budget).
		c1, err := res1.acquireChildProgram(ctx, progA, 1, 150*mib, 150*mib)
		if err != nil {
			t.Fatalf("res1 progA: %v", err)
		}
		c1.finishChildReleasing(false)

		c2, err := res2.acquireChildProgram(ctx, progC, 1, 150*mib, 150*mib)
		if err != nil {
			t.Fatalf("res2 progC: %v", err)
		}
		c2.finishChildReleasing(false)

		// Now both loads concurrently need +200 MiB for their second Program while retaining 150 MiB.
		done1 := make(chan error, 1)
		done2 := make(chan error, 1)
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			child, err := res1.acquireChildProgram(ctx, progB, 1, 200*mib, 200*mib)
			if err == nil {
				time.Sleep(10 * time.Millisecond)
				child.finishChildReleasing(false)
			}
			res1.endChildProgramsReleasing(false)
			res1.close()
			done1 <- err
		}()
		go func() {
			defer wg.Done()
			child, err := res2.acquireChildProgram(ctx, progD, 1, 200*mib, 200*mib)
			if err == nil {
				time.Sleep(10 * time.Millisecond)
				child.finishChildReleasing(false)
			}
			res2.endChildProgramsReleasing(false)
			res2.close()
			done2 <- err
		}()

		for _, ch := range []chan error{done1, done2} {
			select {
			case err := <-ch:
				if err != nil {
					t.Fatalf("second retained child acquire failed: %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("AB-BA hold-and-wait deadlock across concurrent retained loads")
			}
		}
		wg.Wait()

		admission.mu.Lock()
		gotUsed := admission.checkerMemUsed
		gotHolders := admission.checkerHolders
		gotWaitingHolders := admission.holdingCheckerWaiters
		admission.mu.Unlock()
		if gotUsed != 0 || gotHolders != 0 || gotWaitingHolders != 0 {
			t.Fatalf("after close: (used=%d, holders=%d, holdingWaiters=%d), want (0, 0, 0)", gotUsed, gotHolders, gotWaitingHolders)
		}
	})

	t.Run("concurrent ensureProgramCheckerAnchors after partial native retention breaks AB-BA cycle", func(t *testing.T) {
		t.Parallel()
		admission := newProgramAdmissionWithCheckerBudget(8, 2, defaultProgramMemoryBudget, 300*mib)
		admission.mu.Lock()
		res1 := admission.reserveLocked(1, 100, false, false)
		res2 := admission.reserveLocked(1, 100, false, false)
		admission.mu.Unlock()

		progA, progB := &program.Program{}, &program.Program{}
		progC, progD := &program.Program{}, &program.Program{}

		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()

		if err := res1.acquireProgramCheckerMemory(ctx, progA, 150*mib, 150*mib); err != nil {
			t.Fatalf("res1 progA: %v", err)
		}
		if err := res2.acquireProgramCheckerMemory(ctx, progC, 150*mib, 150*mib); err != nil {
			t.Fatalf("res2 progC: %v", err)
		}

		done1 := make(chan error, 1)
		done2 := make(chan error, 1)
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			err := res1.ensureProgramCheckerAnchors(ctx, []programCheckerAnchor{
				{program: progA, anchorBytes: 150 * mib},
				{program: progB, anchorBytes: 200 * mib},
			})
			time.Sleep(10 * time.Millisecond)
			res1.close()
			done1 <- err
		}()
		go func() {
			defer wg.Done()
			err := res2.ensureProgramCheckerAnchors(ctx, []programCheckerAnchor{
				{program: progC, anchorBytes: 150 * mib},
				{program: progD, anchorBytes: 200 * mib},
			})
			time.Sleep(10 * time.Millisecond)
			res2.close()
			done2 <- err
		}()

		for _, ch := range []chan error{done1, done2} {
			select {
			case err := <-ch:
				if err != nil {
					t.Fatalf("ensureProgramCheckerAnchors failed: %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("AB-BA hold-and-wait deadlock in ensureProgramCheckerAnchors")
			}
		}
		wg.Wait()

		admission.mu.Lock()
		gotUsed := admission.checkerMemUsed
		gotHolders := admission.checkerHolders
		gotWaitingHolders := admission.holdingCheckerWaiters
		admission.mu.Unlock()
		if gotUsed != 0 || gotHolders != 0 || gotWaitingHolders != 0 {
			t.Fatalf("after close: (used=%d, holders=%d, holdingWaiters=%d), want (0, 0, 0)", gotUsed, gotHolders, gotWaitingHolders)
		}
	})

	t.Run("non-holding reservation never breaks budget while active holders exist", func(t *testing.T) {
		t.Parallel()
		admission := newProgramAdmissionWithCheckerBudget(8, 3, defaultProgramMemoryBudget, 300*mib)
		admission.mu.Lock()
		res1 := admission.reserveLocked(1, 100, false, false)
		res2 := admission.reserveLocked(1, 100, false, false)
		res3 := admission.reserveLocked(1, 100, false, false)
		admission.mu.Unlock()
		defer res2.close()
		defer res3.close()

		progA, progB, progC := &program.Program{}, &program.Program{}, &program.Program{}
		if err := res1.acquireProgramCheckerMemory(t.Context(), progA, 150*mib, 150*mib); err != nil {
			t.Fatalf("res1 acquire: %v", err)
		}
		if err := res2.acquireProgramCheckerMemory(t.Context(), progB, 150*mib, 150*mib); err != nil {
			t.Fatalf("res2 acquire: %v", err)
		}

		acquired := make(chan error, 1)
		go func() {
			acquired <- res3.acquireProgramCheckerMemory(t.Context(), progC, 100*mib, 100*mib)
		}()

		select {
		case err := <-acquired:
			t.Fatalf("non-holding res3 bypassed budget while res1/res2 active: err=%v", err)
		case <-time.After(25 * time.Millisecond):
		}

		res1.close()
		select {
		case err := <-acquired:
			if err != nil {
				t.Fatalf("res3 acquire after res1 closed: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("res3 did not unblock after res1 closed")
		}
	})

	t.Run("two blocked holding waiters do not spin-wake each other while a third holder is working", func(t *testing.T) {
		t.Parallel()
		admission := newProgramAdmissionWithCheckerBudget(8, 3, defaultProgramMemoryBudget, 300*mib)
		admission.mu.Lock()
		res1 := admission.reserveLocked(1, 100, false, false)
		res2 := admission.reserveLocked(1, 100, false, false)
		res3 := admission.reserveLocked(1, 100, false, false)
		admission.mu.Unlock()

		p1a, p1b := &program.Program{}, &program.Program{}
		p2a, p2b := &program.Program{}, &program.Program{}
		p3 := &program.Program{}
		if err := res1.acquireProgramCheckerMemory(t.Context(), p1a, 100*mib, 100*mib); err != nil {
			t.Fatalf("res1 initial: %v", err)
		}
		if err := res2.acquireProgramCheckerMemory(t.Context(), p2a, 100*mib, 100*mib); err != nil {
			t.Fatalf("res2 initial: %v", err)
		}
		if err := res3.acquireProgramCheckerMemory(t.Context(), p3, 100*mib, 100*mib); err != nil {
			t.Fatalf("res3 initial: %v", err)
		}

		ctx1 := &countingErrContext{Context: t.Context()}
		ctx2 := &countingErrContext{Context: t.Context()}

		done1 := make(chan error, 1)
		done2 := make(chan error, 1)
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			err := res1.acquireProgramCheckerMemory(ctx1, p1b, 100*mib, 100*mib)
			res1.close()
			done1 <- err
		}()
		go func() {
			defer wg.Done()
			err := res2.acquireProgramCheckerMemory(ctx2, p2b, 100*mib, 100*mib)
			res2.close()
			done2 <- err
		}()

		deadline := time.Now().Add(5 * time.Second)
		for {
			admission.mu.Lock()
			holding := admission.holdingCheckerWaiters
			admission.mu.Unlock()
			if holding == 2 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("timed out waiting for both holding waiters to register")
			}
			time.Sleep(time.Millisecond)
		}

		// Keep res3 working while res1 and res2 are both blocked waiting.
		// Without stable waiter registration, res1 and res2 ping-pong broadcasts endlessly.
		time.Sleep(50 * time.Millisecond)

		c1 := ctx1.errCalls.Load()
		c2 := ctx2.errCalls.Load()
		if c1 > 6 || c2 > 6 {
			res3.close()
			wg.Wait()
			t.Fatalf("blocked holding waiters spin-woke while res3 worked: errCalls = (%d, %d), want <= 6 each", c1, c2)
		}

		// Release res3 and confirm both waiters complete cleanly without deadlock.
		res3.close()
		for _, ch := range []chan error{done1, done2} {
			select {
			case err := <-ch:
				if err != nil {
					t.Fatalf("waiter acquire failed after res3 closed: %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("waiter did not complete after res3 closed")
			}
		}
		wg.Wait()

		admission.mu.Lock()
		gotHolders := admission.checkerHolders
		gotHoldingWaiters := admission.holdingCheckerWaiters
		gotUsed := admission.checkerMemUsed
		admission.mu.Unlock()
		if gotHolders != 0 || gotHoldingWaiters != 0 || gotUsed != 0 {
			t.Fatalf("after close: (holders=%d, holdingWaiters=%d, used=%d), want (0, 0, 0)", gotHolders, gotHoldingWaiters, gotUsed)
		}
	})
}

type countingErrContext struct {
	context.Context
	errCalls atomic.Int32
}

func (c *countingErrContext) Err() error {
	c.errCalls.Add(1)
	return c.Context.Err()
}

func TestDuplicateProgramActiveChildRefcountPreventsBudgetBypass(t *testing.T) {
	t.Parallel()

	const mib = uint64(1) << 20

	for _, retain := range []bool{false, true} {
		name := "non-retained"
		if retain {
			name = "retained"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			admission := newProgramAdmissionWithCheckerBudget(8, 2, defaultProgramMemoryBudget, 500*mib)
			admission.mu.Lock()
			outer := admission.reserveLocked(2, 100, false, false)
			admission.mu.Unlock()
			defer outer.close()

			progA, progB := &program.Program{}, &program.Program{}
			outer.beginChildPrograms(3)
			defer outer.endChildProgramsReleasing(!retain)

			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()

			// task1 and task2 share progA (400 MiB). task1 pays need=400; task2 pays need=0.
			child1, err := outer.acquireChildProgram(ctx, progA, 1, 400*mib, 400*mib)
			if err != nil {
				t.Fatalf("child1 acquire: %v", err)
			}
			child2, err := outer.acquireChildProgram(ctx, progA, 1, 400*mib, 400*mib)
			if err != nil {
				t.Fatalf("child2 acquire: %v", err)
			}

			// Finish child1 while child2 is still active on progA.
			child1.finishChildReleasing(false)

			admission.mu.Lock()
			activeBytes := outer.activeChildCheckerBytesLocked()
			activeRef := outer.activeProgramChildren[progA]
			admission.mu.Unlock()
			if activeBytes != 400*mib || activeRef != 1 {
				t.Fatalf("while child2 still active: (activeBytes=%d, ref=%d), want (%d, 1)", activeBytes, activeRef, 400*mib)
			}

			// task3 wants progB (400 MiB) under 500 MiB budget -> MUST block until child2 finishes.
			child3Done := make(chan struct {
				child *programReservation
				err   error
			}, 1)
			go func() {
				child, err := outer.acquireChildProgram(ctx, progB, 1, 400*mib, 400*mib)
				child3Done <- struct {
					child *programReservation
					err   error
				}{child: child, err: err}
			}()

			deadline := time.Now().Add(5 * time.Second)
			for {
				admission.mu.Lock()
				waiters := admission.checkerWaiters
				admission.mu.Unlock()
				if waiters == 1 {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("timed out waiting for child3(progB) to block behind child2(progA)")
				}
				time.Sleep(time.Millisecond)
			}

			select {
			case got := <-child3Done:
				t.Fatalf("child3(progB) bypassed 500 MiB budget while child2(progA) was still active: err=%v", got.err)
			case <-time.After(25 * time.Millisecond):
			}

			// Once child2 finishes, child3 must unblock cleanly.
			child2.finishChildReleasing(!retain)
			select {
			case got := <-child3Done:
				if got.err != nil {
					t.Fatalf("child3 acquire after child2 finished: %v", got.err)
				}
				got.child.finishChildReleasing(!retain)
			case <-time.After(5 * time.Second):
				t.Fatal("child3 did not unblock after child2 finished")
			}

			if !retain {
				admission.mu.Lock()
				gotPeak := admission.wavePeakCheckerUsed
				admission.mu.Unlock()
				if gotPeak != 400*mib {
					t.Fatalf("non-retained wavePeakCheckerUsed = %d, want %d (progA and progB never overlapped)", gotPeak, 400*mib)
				}
			}
		})
	}
}

func TestAcquireCheckerMemoryMultiPhasePerCheckerBytes(t *testing.T) {
	t.Parallel()

	const mib = uint64(1) << 20

	t.Run("fast path does not clobber intentionally zeroed perCheckerBytes", func(t *testing.T) {
		t.Parallel()
		admission := newProgramAdmissionWithCheckerBudget(8, 2, defaultProgramMemoryBudget, 512*mib)
		admission.mu.Lock()
		res := admission.reserveLocked(2, 100, false, false)
		admission.mu.Unlock()
		defer res.close()

		if err := res.acquireCheckerMemory(t.Context(), 200*mib, 0); err != nil {
			t.Fatalf("initial multi-program acquire: %v", err)
		}
		if err := res.acquireCheckerMemory(t.Context(), 100*mib, 100*mib); err != nil {
			t.Fatalf("smaller follow-up acquire: %v", err)
		}
		if err := res.acquireCheckerMemory(t.Context(), 200*mib, 50*mib); err != nil {
			t.Fatalf("equal follow-up acquire: %v", err)
		}

		admission.mu.Lock()
		gotBytes := res.checkerMemBytes
		gotPer := res.perCheckerBytes
		admission.mu.Unlock()
		if gotBytes != 200*mib || gotPer != 0 {
			t.Fatalf("after fast-path follow-ups: (checkerMemBytes, perCheckerBytes) = (%d, %d), want (%d, 0)",
				gotBytes, gotPer, 200*mib)
		}
	})

	t.Run("uncontended upgrade to perCheckerBytes zero clears stale single-program price", func(t *testing.T) {
		t.Parallel()
		admission := newProgramAdmissionWithCheckerBudget(8, 2, defaultProgramMemoryBudget, 512*mib)
		admission.mu.Lock()
		res := admission.reserveLocked(2, 100, false, false)
		admission.mu.Unlock()
		defer res.close()

		if err := res.acquireCheckerMemory(t.Context(), 100*mib, 100*mib); err != nil {
			t.Fatalf("initial single-program acquire: %v", err)
		}
		if err := res.acquireCheckerMemory(t.Context(), 250*mib, 0); err != nil {
			t.Fatalf("upgrade to multi-program/floored acquire: %v", err)
		}

		admission.mu.Lock()
		gotBytes := res.checkerMemBytes
		gotPer := res.perCheckerBytes
		admission.mu.Unlock()
		if gotBytes != 250*mib || gotPer != 0 {
			t.Fatalf("after uncontended upgrade: (checkerMemBytes, perCheckerBytes) = (%d, %d), want (%d, 0)",
				gotBytes, gotPer, 250*mib)
		}
	})

	t.Run("blocking upgrade to perCheckerBytes zero clears stale single-program price", func(t *testing.T) {
		t.Parallel()
		admission := newProgramAdmissionWithCheckerBudget(8, 2, defaultProgramMemoryBudget, 300*mib)
		admission.mu.Lock()
		holder := admission.reserveLocked(1, 100, false, false)
		res := admission.reserveLocked(1, 100, false, false)
		admission.mu.Unlock()
		defer res.close()

		if err := holder.acquireCheckerMemory(t.Context(), 200*mib, 200*mib); err != nil {
			t.Fatalf("holder acquire: %v", err)
		}
		if err := res.acquireCheckerMemory(t.Context(), 100*mib, 100*mib); err != nil {
			t.Fatalf("initial res acquire: %v", err)
		}

		upgraded := make(chan error, 1)
		go func() {
			upgraded <- res.acquireCheckerMemory(t.Context(), 250*mib, 0)
		}()

		deadline := time.Now().Add(5 * time.Second)
		for {
			admission.mu.Lock()
			waiters := admission.checkerWaiters
			admission.mu.Unlock()
			if waiters == 1 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("timed out waiting for res upgrade to block on checker budget")
			}
			time.Sleep(time.Millisecond)
		}

		holder.close()
		select {
		case err := <-upgraded:
			if err != nil {
				t.Fatalf("blocking upgrade acquire: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("blocking upgrade did not resume after holder closed")
		}

		admission.mu.Lock()
		gotBytes := res.checkerMemBytes
		gotPer := res.perCheckerBytes
		admission.mu.Unlock()
		if gotBytes != 250*mib || gotPer != 0 {
			t.Fatalf("after blocking upgrade: (checkerMemBytes, perCheckerBytes) = (%d, %d), want (%d, 0)",
				gotBytes, gotPer, 250*mib)
		}
	})
}

func makeColdReclaimableTypedProgram(
	t *testing.T,
	root string,
	checkerCount int,
	fileCount int,
) (*program.Program, []string, interface{ HasInitializedView() bool }) {
	t.Helper()
	files := make(map[string]string, fileCount)
	paths := make([]string, 0, fileCount)
	for i := range fileCount {
		path := tspath.ResolvePath(root, fmt.Sprintf("file%d.ts", i))
		files[path] = fmt.Sprintf("export const v%d = %d;\n", i, i)
		paths = append(paths, path)
	}
	host := hostfs.CreateCompilerHost(root, hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files))
	cfg := testLinterParsedCommandLine(&core.CompilerOptions{
		Module:   core.ModuleKindESNext,
		NoLib:    core.TSTrue,
		Checkers: &checkerCount,
	}, paths, host)
	raw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
		false,
		cfg,
		host,
		false,
		checkerpool.NewReclaimableCheckerPoolFactory(checkerCount, paths),
	)
	if err != nil {
		t.Fatalf("CreateProgram(%s): %v", root, err)
	}
	prog := program.NewFromCompiler(raw)
	if got := prog.ConfiguredCheckerCount(); got != checkerCount {
		t.Fatalf("ConfiguredCheckerCount(%s) = %d, want %d", root, got, checkerCount)
	}
	view, ok := raw.GetCheckerPool().(interface{ HasInitializedView() bool })
	if !ok {
		t.Fatalf("expected reclaimable checker pool with HasInitializedView on %s", root)
	}
	return prog, paths, view
}

func TestMultiProgramChildSchedulerInvariants(t *testing.T) {
	t.Run("typed child workers do not exceed granted shard capacity", func(t *testing.T) {
		prev := runtime.GOMAXPROCS(2)
		defer runtime.GOMAXPROCS(prev)
		oldMem := hostMemoryLimit
		hostMemoryLimit = func() sysmem.MemoryLimit { return sysmem.MemoryLimit{Bytes: 4 << 30, Known: true} }
		defer func() { hostMemoryLimit = oldMem }()

		small, first, _ := makeColdReclaimableTypedProgram(t, "/child-grant-first", 1, 1)
		big, last, _ := makeColdReclaimableTypedProgram(t, "/child-grant-second", 2, 2)

		var active, peak, completed atomic.Int32
		busy := make(chan struct{})
		release := make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		defer unblock()

		run := func(ctx rule.RuleContext) rule.RuleListeners {
			n := active.Add(1)
			defer active.Add(-1)
			defer completed.Add(1)
			updateProgramAdmissionPeak(&peak, n)
			name := ctx.SourceFile.FileName().AsString()
			if name == first[0] {
				select {
				case <-busy:
				case <-time.After(2 * time.Second):
					t.Error("other load did not start")
				}
				return nil
			}
			if name == "/child-grant-other/other.ts" {
				close(busy)
			} else if ctx.TypeChecker == nil {
				t.Error("expected non-nil TypeChecker on typed shard")
			}
			if n >= 3 {
				unblock()
			}
			select {
			case <-release:
			case <-time.After(250 * time.Millisecond):
				unblock()
			}
			return nil
		}

		other := pipelineTestGeneration(
			t,
			"/child-grant-other",
			"/child-grant-other/other.ts",
			"export const o = 0;",
			[]rule.ConfiguredRule{{Name: "test/other", Run: run}},
			nil,
		)
		loads := []GenerationLoad{
			{
				TargetCount:   3,
				RootFileCount: 3,
				CheckerCount:  3,
				Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					return Generation{Native: NativeGeneration{
						Programs:         []*program.Program{small, big},
						TargetsByProgram: [][]string{first, last},
						TypeCheck:        true,
						RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
							return []rule.ConfiguredRule{{Name: "test/typed", RequiresTypeInfo: true, Run: run}}
						},
					}}, nil, nil
				},
			},
			{
				TargetCount:   1,
				RootFileCount: 1,
				Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					return other, nil, nil
				},
			},
		}
		if _, err := RunPipeline(
			t.Context(),
			NewLintRequest(pipelinePlanProvider{plan: GenerationPlan{Loads: loads}}, ObservationPolicy{ProgramExecution: ProgramComplete}, nil),
		); err != nil {
			t.Fatalf("RunPipeline: %v", err)
		}
		if gotCompleted, gotPeak := completed.Load(), peak.Load(); gotCompleted != 4 || gotPeak > 2 {
			t.Fatalf("typed child exceeded granted worker capacity: completed=%d (want 4), peak=%d (want <= 2)", gotCompleted, gotPeak)
		}
	})

	t.Run("phased type checking releases zero-target Program before Phase-2 native lint", func(t *testing.T) {
		prev := runtime.GOMAXPROCS(2)
		defer runtime.GOMAXPROCS(prev)
		const budget = 80 << 20
		a := newProgramAdmissionWithCheckerBudget(2, 2, defaultProgramMemoryBudget, budget)
		a.mu.Lock()
		outer := a.reserveLocked(2, 10, false, false)
		a.mu.Unlock()
		defer outer.close()

		var zero weak.Pointer[program.Program]
		var price uint64
		var callbacks atomic.Int32
		run := func(ctx rule.RuleContext) rule.RuleListeners {
			callbacks.Add(1)
			if ctx.TypeChecker == nil {
				t.Error("expected TypeChecker during Phase-2 native lint")
			}
			for range 6 {
				runtime.GC()
			}
			a.mu.Lock()
			used := a.checkerMemUsed
			zeroProg := zero.Value()
			zeroCharged := uint64(0)
			if zeroProg != nil {
				zeroCharged = outer.programCheckerBytes[zeroProg]
			}
			other := &programReservation{admission: a}
			fits := other.canAcquireAdditionalCheckerBytesLocked(price)
			a.mu.Unlock()
			if zeroProg != nil || zeroCharged != 0 || used != price || !fits {
				t.Errorf("zero-target Program retained during Phase-2 native lint: alive=%v, charged=%d, used=%d (want %d), peerFits=%t",
					zeroProg != nil, zeroCharged, used, price, fits)
			}
			return nil
		}

		exec := func() *lintExecution {
			p, _, _ := makeColdReclaimableTypedProgram(t, "/phased-type-only", 1, 1)
			zero = weak.Make(p)
			q, names, _ := makeColdReclaimableTypedProgram(t, "/phased-with-targets", 1, 1)
			price, _ = program.EstimatedCheckerMemoryBytes(q)
			plan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
				Programs:         []*program.Program{p, q},
				TargetsByProgram: [][]string{nil, names},
				GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
					return []rule.ConfiguredRule{{Name: "test/zero-target", RequiresTypeInfo: true, Run: run}}
				},
			})
			exec, err := prepareLintExecution(RunLinterOptions{LintPlan: plan, TypeCheck: true}, ProgramPhases, true)
			if err != nil {
				t.Fatalf("prepareLintExecution: %v", err)
			}
			return exec
		}()
		exec.ctx = t.Context()
		exec.options.reservation = outer
		if len(exec.programs) != 1 || len(exec.typeCheckPrograms) != 2 {
			t.Fatalf("unexpected execution plan: %d native, %d type-check", len(exec.programs), len(exec.typeCheckPrograms))
		}
		_, results := exec.run(rule.DiagnosticConsumer{Report: func(rule.RuleDiagnostic) {}})
		if len(results) != 2 || callbacks.Load() != 1 {
			t.Fatalf("phased run = (typeResults=%d, callbacks=%d), want (2, 1)", len(results), callbacks.Load())
		}
	})

	t.Run("queued multi-Program children defer checker pool partitioning until admitted", func(t *testing.T) {
		prev := runtime.GOMAXPROCS(2)
		defer runtime.GOMAXPROCS(prev)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		var views []interface{ HasInitializedView() bool }
		var native NativeGeneration
		for i := range 4 {
			p, files, view := makeColdReclaimableTypedProgram(t, fmt.Sprintf("/queue-partition-%d", i), 2, 2)
			if view.HasInitializedView() {
				t.Fatalf("expected cold checker pool before run for program %d", i)
			}
			views = append(views, view)
			native.Programs = append(native.Programs, p)
			native.TargetsByProgram = append(native.TargetsByProgram, files)
		}

		var once sync.Once
		var ran, initialized atomic.Int32
		native.RulesForFile = func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:             "test/partition",
				RequiresTypeInfo: true,
				Run: func(ctx rule.RuleContext) rule.RuleListeners {
					ran.Add(1)
					once.Do(func() {
						for _, v := range views {
							if v.HasInitializedView() {
								initialized.Add(1)
							}
						}
						cancel()
					})
					return nil
				},
			}}
		}

		loads := []GenerationLoad{
			{
				TargetCount:   8,
				RootFileCount: 8,
				CheckerCount:  8,
				Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					return Generation{Native: native}, nil, nil
				},
			},
			{
				Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					return Generation{}, nil, nil
				},
			},
		}
		_, err := RunPipeline(
			ctx,
			NewLintRequest(pipelinePlanProvider{plan: GenerationPlan{Loads: loads}}, ObservationPolicy{ProgramExecution: ProgramComplete}, nil),
		)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("RunPipeline err = %v, want context.Canceled", err)
		}
		if got := initialized.Load(); got != 1 {
			t.Fatalf("initialized checker pool views at first callback = %d of %d, want 1 (ran=%d)", got, len(views), ran.Load())
		}
	})

	t.Run("post-admission slot tightening releases excess upper-bound bytes without erasing prior reservation", func(t *testing.T) {
		const mib = uint64(1) << 20
		// Create a 4-checker program with 8 files so at least two files share a slot.
		probeProg, probeNames, _ := makeColdReclaimableTypedProgram(t, "/tighten-probe", 4, 8)
		slotSeen := make(map[int]string)
		var sameSlotFiles []string
		for _, p := range probeNames {
			sf := probeProg.GetSourceFile(p)
			slotIdx, ok := probeProg.CheckerSlotForFile(sf)
			if !ok {
				t.Fatalf("missing slot for %s", p)
			}
			if first, exists := slotSeen[slotIdx]; exists {
				sameSlotFiles = []string{first, p}
				break
			}
			slotSeen[slotIdx] = p
		}
		if len(sameSlotFiles) != 2 {
			t.Fatal("failed to find two files sharing a checker slot")
		}

		// Build a fresh cold program with identical file layout so its pool starts uninitialized.
		coldProg, _, coldView := makeColdReclaimableTypedProgram(t, "/tighten-probe", 4, 8)
		if coldView.HasInitializedView() {
			t.Fatal("expected cold pool")
		}
		otherProg, otherNames, _ := makeColdReclaimableTypedProgram(t, "/tighten-other", 1, 1)
		perCold, _ := program.EstimatedCheckerMemoryBytes(coldProg)

		a := newProgramAdmissionWithCheckerBudget(4, 2, defaultProgramMemoryBudget, 1024*mib)
		a.mu.Lock()
		outer := a.reserveLocked(2, 10, false, false)
		a.mu.Unlock()
		defer outer.close()

		var observedDuringCallback uint64
		plan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
			Programs:         []*program.Program{coldProg, otherProg},
			TargetsByProgram: [][]string{sameSlotFiles, otherNames},
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name:             "test/tighten",
					RequiresTypeInfo: true,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						if ctx.SourceFile.FileName().AsString() == sameSlotFiles[0] {
							a.mu.Lock()
							observedDuringCallback = outer.programCheckerBytes[coldProg]
							a.mu.Unlock()
						}
						return nil
					},
				}}
			},
		})
		exec, err := prepareLintExecution(RunLinterOptions{LintPlan: plan, SingleThreaded: true}, ProgramComplete, false)
		if err != nil {
			t.Fatalf("prepareLintExecution: %v", err)
		}
		exec.ctx = t.Context()
		exec.options.reservation = outer
		exec.retainProgramsUntilClose = true
		exec.run(rule.DiagnosticConsumer{Report: func(rule.RuleDiagnostic) {}})

		if observedDuringCallback != perCold {
			t.Fatalf("coldProg reserved bytes during callback = %d, want tightened 1*perCold (%d)", observedDuringCallback, perCold)
		}

		// Verify tightening never drops below a pre-existing Phase-1 / anchor reservation.
		a2 := newProgramAdmissionWithCheckerBudget(4, 2, defaultProgramMemoryBudget, 1024*mib)
		a2.mu.Lock()
		outer2 := a2.reserveLocked(2, 10, false, false)
		a2.mu.Unlock()
		defer outer2.close()
		pDummy := &program.Program{}
		if err := outer2.acquireProgramCheckerMemory(t.Context(), pDummy, 200*mib, 50*mib); err != nil {
			t.Fatalf("initial reserve: %v", err)
		}
		outer2.beginChildPrograms(1)
		child, err := outer2.acquireChildProgram(t.Context(), pDummy, 1, 300*mib, 50*mib)
		if err != nil {
			t.Fatalf("acquireChildProgram: %v", err)
		}
		child.tightenProgramCheckerMemory(50 * mib)
		a2.mu.Lock()
		gotAfterTighten := outer2.programCheckerBytes[pDummy]
		gotTotal := outer2.checkerMemBytes
		a2.mu.Unlock()
		child.finishChildReleasing(false)
		outer2.endChildProgramsReleasing(false)
		if gotAfterTighten != 200*mib || gotTotal != 200*mib {
			t.Fatalf("tighten dropped below prior reservation: (prog=%d, total=%d), want (%d, %d)",
				gotAfterTighten, gotTotal, 200*mib, 200*mib)
		}
	})

	t.Run("typed child workers stay within available shards after ProgramComplete TypeCheck ensureAtLeast", func(t *testing.T) {
		prev := runtime.GOMAXPROCS(2)
		defer runtime.GOMAXPROCS(prev)
		oldMem := hostMemoryLimit
		hostMemoryLimit = func() sysmem.MemoryLimit { return sysmem.MemoryLimit{Bytes: 4 << 30, Known: true} }
		defer func() { hostMemoryLimit = oldMem }()

		small, first, _ := makeColdReclaimableTypedProgram(t, "/child-tc-first", 1, 1)
		big, last, _ := makeColdReclaimableTypedProgram(t, "/child-tc-second", 2, 2)

		var active, peak, completed atomic.Int32
		busy := make(chan struct{})
		release := make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		defer unblock()

		run := func(ctx rule.RuleContext) rule.RuleListeners {
			n := active.Add(1)
			defer active.Add(-1)
			defer completed.Add(1)
			updateProgramAdmissionPeak(&peak, n)
			name := ctx.SourceFile.FileName().AsString()
			if name == first[0] {
				select {
				case <-busy:
				case <-time.After(2 * time.Second):
					t.Error("other load did not start")
				}
				return nil
			}
			if name == "/child-tc-other/other.ts" {
				close(busy)
			} else if ctx.TypeChecker == nil {
				t.Error("expected non-nil TypeChecker on typed shard")
			}
			if n >= 3 {
				unblock()
			}
			select {
			case <-release:
			case <-time.After(250 * time.Millisecond):
				unblock()
			}
			return nil
		}

		other := pipelineTestGeneration(
			t,
			"/child-tc-other",
			"/child-tc-other/other.ts",
			"export const o = 0;",
			[]rule.ConfiguredRule{{Name: "test/other", Run: run}},
			nil,
		)
		loads := []GenerationLoad{
			{
				TargetCount:   3,
				RootFileCount: 3,
				CheckerCount:  3,
				Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					return Generation{Native: NativeGeneration{
						Programs:         []*program.Program{small, big},
						TargetsByProgram: [][]string{first, last},
						TypeCheck:        true,
						RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
							return []rule.ConfiguredRule{{Name: "test/typed", RequiresTypeInfo: true, Run: run}}
						},
					}}, nil, nil
				},
			},
			{
				TargetCount:   1,
				RootFileCount: 1,
				Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					return other, nil, nil
				},
			},
		}
		if _, err := RunPipeline(
			t.Context(),
			NewLintRequest(
				pipelinePlanProvider{plan: GenerationPlan{Loads: loads}},
				ObservationPolicy{ProgramExecution: ProgramComplete},
				nil,
			),
		); err != nil {
			t.Fatalf("RunPipeline(ProgramComplete, TypeCheck=true): %v", err)
		}
		if gotCompleted, gotPeak := completed.Load(), peak.Load(); gotCompleted != 4 || gotPeak > 2 {
			t.Fatalf("typed child after TypeCheck ensureAtLeast exceeded available shards: completed=%d (want 4), peak=%d (want <= 2)",
				gotCompleted, gotPeak)
		}
	})

	t.Run("phased single-target lint restores perCheckerBytes and reclaims native shards after zero-target release", func(t *testing.T) {
		prev := runtime.GOMAXPROCS(2)
		defer runtime.GOMAXPROCS(prev)
		const budget = 256 << 20
		a := newProgramAdmissionWithCheckerBudget(2, 2, defaultProgramMemoryBudget, budget)
		a.mu.Lock()
		outer := a.reserveLocked(2, 10, false, false)
		a.mu.Unlock()
		defer outer.close()

		zeroProg, _, _ := makeColdReclaimableTypedProgram(t, "/phased-reclaim-zero", 1, 1)
		lintProg, lintNames, _ := makeColdReclaimableTypedProgram(t, "/phased-reclaim-lint", 2, 2)
		lintProg.EnableNativeShardReclamation()
		perLint, lintCount := program.EstimatedCheckerMemoryBytes(lintProg)
		if lintCount != 2 || perLint == 0 {
			t.Fatalf("unexpected lintProg checker estimate: (per=%d, count=%d)", perLint, lintCount)
		}

		var observedPer uint64
		var callbacks atomic.Int32
		plan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
			Programs:         []*program.Program{zeroProg, lintProg},
			TargetsByProgram: [][]string{nil, lintNames},
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name:             "test/phased-reclaim",
					RequiresTypeInfo: true,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						if callbacks.Add(1) == 1 {
							a.mu.Lock()
							observedPer = outer.perCheckerBytes
							a.mu.Unlock()
						}
						return nil
					},
				}}
			},
		})
		exec, err := prepareLintExecution(RunLinterOptions{LintPlan: plan, TypeCheck: true}, ProgramPhases, true)
		if err != nil {
			t.Fatalf("prepareLintExecution: %v", err)
		}
		exec.ctx = t.Context()
		exec.options.reservation = outer
		_, typeResults := exec.run(rule.DiagnosticConsumer{Report: func(rule.RuleDiagnostic) {}})
		if len(typeResults) != 2 || callbacks.Load() != 2 {
			t.Fatalf("phased reclaim run = (typeResults=%d, callbacks=%d), want (2, 2)", len(typeResults), callbacks.Load())
		}
		if observedPer != perLint {
			t.Fatalf("outer.perCheckerBytes during Phase-2 native lint = %d, want restored %d", observedPer, perLint)
		}
		a.mu.Lock()
		gotRemaining := outer.checkerMemBytes
		gotProgBytes := outer.programCheckerBytes[lintProg]
		gotUsed := a.checkerMemUsed
		a.mu.Unlock()
		if gotRemaining != 0 || gotProgBytes != 0 || gotUsed != 0 {
			t.Fatalf("after Phase-2 native shard reclamation: (outer=%d, prog=%d, used=%d), want (0, 0, 0)",
				gotRemaining, gotProgBytes, gotUsed)
		}
	})

	t.Run("SingleThreaded type-check releases duplicate non-retained Program on early cancel", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		progA, _, _ := makeColdReclaimableTypedProgram(t, "/st-dup-cancel-a", 1, 1)
		progB, _, _ := makeColdReclaimableTypedProgram(t, "/st-dup-cancel-b", 1, 1)
		perA, _ := program.EstimatedCheckerMemoryBytes(progA)
		perB, _ := program.EstimatedCheckerMemoryBytes(progB)
		if perA == 0 || perB == 0 {
			t.Fatalf("unexpected zero checker estimate: (%d, %d)", perA, perB)
		}

		// Budget fits holder (perB) + progA (perA), so slot 0 (progA) runs and
		// retains its reservation (remainingBySlot[0]==0 because progA repeats
		// at slot 2), then slot 1 (progB) blocks on checker memory where we
		// cancel ctx and verify the post-loop drain releases progA cleanly.
		budget := perA + perB
		a := newProgramAdmissionWithCheckerBudget(2, 2, defaultProgramMemoryBudget, budget)
		a.mu.Lock()
		holder := a.reserveLocked(1, 10, false, false)
		outer := a.reserveLocked(1, 10, false, false)
		a.mu.Unlock()
		defer holder.close()
		defer outer.close()

		if err := holder.acquireCheckerMemory(t.Context(), perB, perB); err != nil {
			t.Fatalf("holder acquire: %v", err)
		}

		done := make(chan struct{})
		go func() {
			defer close(done)
			runTypeCheckAcrossPrograms(typeCheckRequest{
				Ctx:            ctx,
				Programs:       []*program.Program{progA, progB, progA},
				SingleThreaded: true,
				Reservation:    outer,
			})
		}()

		deadline := time.Now().Add(5 * time.Second)
		for {
			a.mu.Lock()
			waiters := a.checkerWaiters
			progABytes := outer.programCheckerBytes[progA]
			a.mu.Unlock()
			if waiters == 1 && progABytes == perA {
				break
			}
			if time.Now().After(deadline) {
				cancel()
				<-done
				t.Fatalf("timed out waiting for slot 1 (progB) to block with progA charged: waiters=%d, progABytes=%d", waiters, progABytes)
			}
			time.Sleep(time.Millisecond)
		}

		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("SingleThreaded runTypeCheckAcrossPrograms did not unblock on cancel")
		}

		a.mu.Lock()
		gotProgABytes := outer.programCheckerBytes[progA]
		gotOuterBytes := outer.checkerMemBytes
		gotUsed := a.checkerMemUsed
		a.mu.Unlock()
		if gotProgABytes != 0 || gotOuterBytes != 0 || gotUsed != perB {
			t.Fatalf("SingleThreaded duplicate non-retained Program leaked after early cancel: (progA=%d, outer=%d, used=%d), want (0, 0, %d)",
				gotProgABytes, gotOuterBytes, gotUsed, perB)
		}
	})

	for _, firstHasTargets := range []bool{true, false} {
		t.Run(fmt.Sprintf("phased prewarm and native workers stay within limit (firstHasTargets=%v)", firstHasTargets), func(t *testing.T) {
			prev := runtime.GOMAXPROCS(2)
			defer runtime.GOMAXPROCS(prev)
			oldMem := hostMemoryLimit
			hostMemoryLimit = func() sysmem.MemoryLimit { return sysmem.MemoryLimit{Bytes: 4 << 30, Known: true} }
			defer func() { hostMemoryLimit = oldMem }()

			first, names, _ := makeColdReclaimableTypedProgram(t, "/phased-limit-first", 1, 1)
			second, targets, _ := makeColdReclaimableTypedProgram(t, "/phased-limit-second", 2, 2)
			// Keep the first type check in flight until the peer load occupies a worker.
			_, unlock := first.TypeCheckerForFileExclusive(t.Context(), first.GetSourceFile(names[0]))
			start := sync.OnceFunc(unlock)
			defer start()
			watchdog := time.AfterFunc(3*time.Second, start)
			defer watchdog.Stop()

			var busy, linting, lintPeak, completed atomic.Int32
			bothLint := make(chan struct{})
			finishLint := sync.OnceFunc(func() { close(bothLint) })
			meet := func(n int32, release func(), ch chan struct{}) {
				if n >= 2 {
					release()
				}
				select {
				case <-ch:
				case <-time.After(300 * time.Millisecond):
					release()
				}
			}
			peer := pipelineTestGeneration(
				t,
				"/phased-limit-other",
				"/phased-limit-other/other.ts",
				"export const x = 1;",
				[]rule.ConfiguredRule{{Name: "test/peer", Run: func(rule.RuleContext) rule.RuleListeners {
					busy.Add(1)
					defer busy.Add(-1)
					start()
					select {
					case <-bothLint:
					case <-time.After(2500 * time.Millisecond):
						t.Error("peer timed out")
					}
					return nil
				}}},
				nil,
			)
			var firstTargets []string
			if firstHasTargets {
				firstTargets = names
			}
			native := NativeGeneration{
				Programs:         []*program.Program{first, second},
				TargetsByProgram: [][]string{firstTargets, targets},
				TypeCheck:        true,
				RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
					return []rule.ConfiguredRule{{
						Name:             "test/typed",
						RequiresTypeInfo: true,
						Run: func(ctx rule.RuleContext) rule.RuleListeners {
							if ctx.TypeChecker == nil {
								t.Error("missing checker")
							}
							if ctx.SourceFile.FileName().AsString() == names[0] {
								return nil
							}
							n := linting.Add(1)
							defer linting.Add(-1)
							updateProgramAdmissionPeak(&lintPeak, n+busy.Load())
							meet(n, finishLint, bothLint)
							completed.Add(1)
							return nil
						},
					}}
				},
			}
			loads := []GenerationLoad{
				{
					TargetCount:   2 + len(firstTargets),
					RootFileCount: 3,
					CheckerCount:  3,
					Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
						return Generation{Native: native}, nil, nil
					},
				},
				{
					TargetCount:   1,
					RootFileCount: 1,
					Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
						return peer, nil, nil
					},
				},
			}
			if _, err := RunPipeline(
				t.Context(),
				NewLintRequest(pipelinePlanProvider{plan: GenerationPlan{Loads: loads}}, ObservationPolicy{ProgramExecution: ProgramPhases}, nil),
			); err != nil {
				t.Fatalf("RunPipeline: %v", err)
			}
			if completed.Load() != 2 {
				t.Fatalf("completed files in second program = %d, want 2", completed.Load())
			}
			if got := lintPeak.Load(); got < 1 || got > 2 {
				t.Fatalf("native lint peak (+peer) = %d, want in [1, 2]", got)
			}
		})
	}

	t.Run("typed plugin retains only anchored Program and releases zero-target sibling before dispatch", func(t *testing.T) {
		const budget = 80 << 20
		a := newProgramAdmissionWithCheckerBudget(2, 2, defaultProgramMemoryBudget, budget)
		a.mu.Lock()
		res := a.reserveLocked(2, 10, false, false)
		a.mu.Unlock()
		defer res.close()

		var zero weak.Pointer[program.Program]
		var price uint64
		var dispatched atomic.Int32
		dispatcher := EslintPluginDispatchFunc(func(_ context.Context, req EslintPluginLintRequest) (*EslintPluginLintResult, error) {
			if len(req.Files) == 0 {
				return &EslintPluginLintResult{}, nil
			}
			dispatched.Add(1)
			for range 6 {
				runtime.GC()
			}
			a.mu.Lock()
			used := a.checkerMemUsed
			p := zero.Value()
			zeroCost := uint64(0)
			if p != nil {
				zeroCost = res.programCheckerBytes[p]
			}
			fits := (&programReservation{admission: a}).canAcquireAdditionalCheckerBytesLocked(price)
			a.mu.Unlock()
			if p != nil || zeroCost != 0 || used != price || !fits {
				t.Errorf("zero-target sibling retained during typed plugin dispatch: alive=%v, zeroCost=%d, used=%d (want %d), peerFits=%t",
					p != nil, zeroCost, used, price, fits)
			}
			return &EslintPluginLintResult{}, nil
		})
		policy := ObservationPolicy{Plugin: PluginConcurrentJoined, ProgramExecution: ProgramPhases}
		acquire := func(context.Context) (Generation, ReleaseFunc, error) {
			p, _, _ := makeColdReclaimableTypedProgram(t, "/plugin-zero-unreferenced", 1, 1)
			q, names, _ := makeColdReclaimableTypedProgram(t, "/plugin-zero-anchored", 1, 1)
			zero = weak.Make(p)
			price, _ = program.EstimatedCheckerMemoryBytes(q)
			return Generation{
				Native: NativeGeneration{
					Programs:         []*program.Program{p, q},
					TargetsByProgram: [][]string{nil, names},
					TypeCheck:        true,
					RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
						return []rule.ConfiguredRule{{Name: "test/typed-plugin", IsEslintPluginRule: true, RequiresTypeInfo: true}}
					},
				},
				Target: TargetProjection{ReadText: func(_ string, source ast.SourceFileLike) (string, error) { return source.Text(), nil }},
				Plugin: &PluginGeneration{ConfigForFile: func(string) EslintPluginFileConfig { return EslintPluginFileConfig{TypeServices: true} }},
			}, nil, nil
		}
		prepared, err := prepareObservation(t.Context(), acquire, SourceSnapshot{}, policy, dispatcher, false, false, true, res, make(pluginSourceReadSlots, 2), nil)
		if err != nil {
			t.Fatalf("prepareObservation: %v", err)
		}
		res.retainUntilClose(1)
		if len(prepared.typedPluginAnchors) != 1 || prepared.typedPluginAnchors[0].program == zero.Value() || prepared.lease.hasOwnerRelease() {
			t.Fatal("expected single plugin anchor on target Program without owner lease")
		}
		if _, err := executePreparedObservation(t.Context(), prepared, SourceSnapshot{}, policy, dispatcher, false, false); err != nil {
			t.Fatalf("executePreparedObservation: %v", err)
		}
		if dispatched.Load() != 1 {
			t.Fatalf("plugin dispatches = %d, want 1", dispatched.Load())
		}
	})
}

func TestTypeCheckAndRootNativeWorkerGrantsRespectCPUBudget(t *testing.T) {
	t.Run("direct scheduler worker grants cap concurrent type-check prewarm within CPU limit", func(t *testing.T) {
		// Under limit=3, two concurrent 2-checker root loads receive 2 and 1
		// workers respectively (never 2+2=4) so the second load's 1-worker grant
		// skips parallel prewarming until the first releases its workers.
		a := newProgramAdmission(3, 2, defaultProgramMemoryBudget)
		a.mu.Lock()
		resA := a.reserveLocked(2, 100, false, false)
		resB := a.reserveLocked(2, 100, false, false)
		a.mu.Unlock()
		defer resA.close()
		defer resB.close()

		if gA := resA.claimShards(2); gA != 2 {
			t.Fatalf("resA.claimShards(2) = %d, want 2 (1 idle floor reserved for resB)", gA)
		}
		if gB := resB.claimShards(2); gB != 1 {
			t.Fatalf("resB.claimShards(2) while resA holds 2 = %d, want 1", gB)
		}
		a.mu.Lock()
		gotActive := a.activeWorkers
		a.mu.Unlock()
		if gotActive != 3 {
			t.Fatalf("activeWorkers = %d, want 3", gotActive)
		}
		resA.releaseWorkers()
		if gB := resB.claimShards(2); gB != 2 {
			t.Fatalf("resB.claimShards(2) after resA.releaseWorkers = %d, want 2", gB)
		}

		// Under limit=2 with a peer load occupying 1 worker, a multi-Program
		// load's child requesting 2 workers receives a 1-worker grant.
		a2 := newProgramAdmission(2, 2, defaultProgramMemoryBudget)
		a2.mu.Lock()
		peer := a2.reserveLocked(1, 50, false, true)
		outer := a2.reserveLocked(2, 100, false, false)
		a2.mu.Unlock()
		defer peer.close()
		defer outer.close()

		if gp := peer.claimShards(1); gp != 1 {
			t.Fatalf("peer.claimShards(1) = %d, want 1", gp)
		}
		outer.beginChildPrograms(1)
		child, err := outer.acquireChildProgram(t.Context(), new(program.Program), 2, 0, 0)
		if err != nil {
			t.Fatalf("acquireChildProgram: %v", err)
		}
		defer outer.endChildPrograms()
		defer child.finishChild()
		if gc := child.claimShards(2); gc != 1 {
			t.Fatalf("child.claimShards(2) while peer holds 1 of 2 workers = %d, want 1", gc)
		}
	})

	t.Run("type-check pipeline completes cleanly across single load and owner-leased loads", func(t *testing.T) {
		previous := runtime.GOMAXPROCS(3)
		defer runtime.GOMAXPROCS(previous)
		oldMem := hostMemoryLimit
		hostMemoryLimit = func() sysmem.MemoryLimit { return sysmem.MemoryLimit{Bytes: 4 << 30, Known: true} }
		defer func() { hostMemoryLimit = oldMem }()

		for _, tc := range []struct {
			name         string
			split, lease bool
		}{
			{name: "single_load"},
			{name: "two_loads_with_owner", split: true, lease: true},
			{name: "two_loads_without_owner", split: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				a, _, _ := makeColdReclaimableTypedProgram(t, "/localA-"+tc.name, 2, 2)
				b, _, _ := makeColdReclaimableTypedProgram(t, "/localB-"+tc.name, 2, 2)
				var closed atomic.Int32
				load := func(progs ...*program.Program) GenerationLoad {
					return GenerationLoad{
						CheckerCount:  2 * len(progs),
						RootFileCount: 2 * len(progs),
						Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
							var closeLease ReleaseFunc
							if tc.lease {
								closeLease = func() { closed.Add(1) }
							}
							return Generation{Native: NativeGeneration{Programs: progs, TypeCheck: true}}, closeLease, nil
						},
					}
				}
				loads := []GenerationLoad{load(a, b)}
				if tc.split {
					loads = []GenerationLoad{load(a), load(b)}
				}
				if _, err := RunPipeline(
					t.Context(),
					NewLintRequest(pipelinePlanProvider{plan: GenerationPlan{Loads: loads}}, ObservationPolicy{ProgramExecution: ProgramPhases}, nil),
				); err != nil {
					t.Fatalf("RunPipeline: %v", err)
				}
				if tc.lease && closed.Load() != 2 {
					t.Fatalf("closed %d owner leases, want 2", closed.Load())
				}
			})
		}
	})

	t.Run("root single-Program native lint respects available CPU workers in both modes", func(t *testing.T) {
		previous := runtime.GOMAXPROCS(2)
		defer runtime.GOMAXPROCS(previous)
		oldMem := hostMemoryLimit
		hostMemoryLimit = func() sysmem.MemoryLimit { return sysmem.MemoryLimit{Bytes: 4 << 30, Known: true} }
		defer func() { hostMemoryLimit = oldMem }()

		for _, mode := range []ProgramExecution{ProgramPhases, ProgramComplete} {
			name := "ProgramPhases"
			if mode == ProgramComplete {
				name = "ProgramComplete"
			}
			t.Run(name, func(t *testing.T) {
				// 64 roots make the one-checker load the heaviest, so admission starts it first.
				a, first, _ := makeColdReclaimableTypedProgram(t, "/rootA-"+name, 1, 64)
				b, second, _ := makeColdReclaimableTypedProgram(t, "/rootB-"+name, 2, 2)
				var active, peak, completed atomic.Int32
				busy, release := make(chan struct{}), make(chan struct{})
				unblock := sync.OnceFunc(func() { close(release) })
				defer unblock()
				rules := func(*ast.SourceFile) []rule.ConfiguredRule {
					return []rule.ConfiguredRule{{
						Name:             "test/typed",
						RequiresTypeInfo: true,
						Run: func(ctx rule.RuleContext) rule.RuleListeners {
							if ctx.TypeChecker == nil {
								t.Error("expected TypeChecker")
							}
							n := active.Add(1)
							defer active.Add(-1)
							defer completed.Add(1)
							updateProgramAdmissionPeak(&peak, n)
							if ctx.SourceFile.FileName().AsString() == first[0] {
								close(busy)
							}
							if n >= 3 {
								unblock()
							}
							select {
							case <-release:
							case <-time.After(300 * time.Millisecond):
								unblock()
							}
							return nil
						},
					}}
				}
				makeLoad := func(p *program.Program, targets []string) GenerationLoad {
					return GenerationLoad{
						TargetCount:   len(targets),
						RootFileCount: program.WeightedSourceFileUnits(p),
						CheckerCount:  p.ConfiguredCheckerCount(),
						Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
							if p == b {
								select {
								case <-busy:
								case <-time.After(2 * time.Second):
									return Generation{}, nil, errors.New("first load did not start")
								}
							}
							return Generation{Native: NativeGeneration{
								Programs:         []*program.Program{p},
								TargetsByProgram: [][]string{targets},
								TypeCheck:        true,
								RulesForFile:     rules,
							}}, nil, nil
						},
					}
				}
				loads := []GenerationLoad{makeLoad(a, first[:1]), makeLoad(b, second)}
				if _, err := RunPipeline(
					t.Context(),
					NewLintRequest(pipelinePlanProvider{plan: GenerationPlan{Loads: loads}}, ObservationPolicy{ProgramExecution: mode}, nil),
				); err != nil {
					t.Fatalf("RunPipeline: %v", err)
				}
				if got := completed.Load(); got != 3 {
					t.Fatalf("completed typed callbacks = %d, want 3", got)
				}
				if got := peak.Load(); got > 2 {
					t.Fatalf("root native lint peak callbacks = %d, want <= 2", got)
				}
			})
		}
	})

	t.Run("arrival-order inversion respects idle peer floor on GOMAXPROCS=2 and cleans up counters", func(t *testing.T) {
		previous := runtime.GOMAXPROCS(2)
		defer runtime.GOMAXPROCS(previous)
		oldMem := hostMemoryLimit
		hostMemoryLimit = func() sysmem.MemoryLimit { return sysmem.MemoryLimit{Bytes: 4 << 30, Known: true} }
		defer func() { hostMemoryLimit = oldMem }()

		// Load A (1 checker, 64 roots) is admitted first and waits inside Acquire
		// (workers == 0, countedIdleFloor == true) until Load B (2 checkers, 2 roots)
		// enters native lint first. Load B must reserve 1 worker for idle Load A so
		// when Load A subsequently enters native lint, peak overlap stays <= 2.
		a, first, _ := makeColdReclaimableTypedProgram(t, "/invertA", 1, 64)
		b, second, _ := makeColdReclaimableTypedProgram(t, "/invertB", 2, 2)
		var active, peak, completed atomic.Int32
		bEntered := make(chan struct{})
		markBEntered := sync.OnceFunc(func() { close(bEntered) })
		release := make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		defer unblock()

		rules := func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:             "test/typed",
				RequiresTypeInfo: true,
				Run: func(ctx rule.RuleContext) rule.RuleListeners {
					if ctx.TypeChecker == nil {
						t.Error("expected TypeChecker")
					}
					n := active.Add(1)
					defer active.Add(-1)
					defer completed.Add(1)
					updateProgramAdmissionPeak(&peak, n)
					if ctx.SourceFile.FileName().AsString() != first[0] {
						markBEntered()
					}
					if n >= 3 {
						unblock()
					}
					select {
					case <-release:
					case <-time.After(300 * time.Millisecond):
						unblock()
					}
					return nil
				},
			}}
		}
		loads := []GenerationLoad{
			{
				TargetCount:   1,
				RootFileCount: program.WeightedSourceFileUnits(a),
				CheckerCount:  a.ConfiguredCheckerCount(),
				Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					select {
					case <-bEntered:
					case <-time.After(2 * time.Second):
						return Generation{}, nil, errors.New("second load did not enter native lint first")
					}
					return Generation{Native: NativeGeneration{
						Programs:         []*program.Program{a},
						TargetsByProgram: [][]string{first[:1]},
						RulesForFile:     rules,
					}}, nil, nil
				},
			},
			{
				TargetCount:   len(second),
				RootFileCount: program.WeightedSourceFileUnits(b),
				CheckerCount:  b.ConfiguredCheckerCount(),
				Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					return Generation{Native: NativeGeneration{
						Programs:         []*program.Program{b},
						TargetsByProgram: [][]string{second},
						RulesForFile:     rules,
					}}, nil, nil
				},
			},
		}
		if _, err := RunPipeline(
			t.Context(),
			NewLintRequest(pipelinePlanProvider{plan: GenerationPlan{Loads: loads}}, ObservationPolicy{ProgramExecution: ProgramComplete}, nil),
		); err != nil {
			t.Fatalf("RunPipeline: %v", err)
		}
		if got := completed.Load(); got != 3 {
			t.Fatalf("completed callbacks = %d, want 3", got)
		}
		if got := peak.Load(); got > 2 {
			t.Fatalf("arrival-order inversion peak callbacks = %d, want <= 2", got)
		}

		// Verify idleProgramFloor and activeWorkers return cleanly to zero across
		// root, child, and close transitions.
		adm := newProgramAdmissionWithCheckerBudget(2, 2, defaultProgramMemoryBudget, 256<<20)
		adm.mu.Lock()
		resA := adm.reserveLocked(1, 10, false, false)
		resB := adm.reserveLocked(2, 10, false, false)
		gotIdleBoth := adm.idleProgramFloor
		adm.mu.Unlock()
		if gotIdleBoth != 2 {
			t.Fatalf("idleProgramFloor with two idle roots = %d, want 2", gotIdleBoth)
		}
		if got := resB.claimShards(2); got != 1 {
			t.Fatalf("resB.claimShards(2) with idle peer resA = %d, want 1", got)
		}
		resA.beginChildPrograms(1)
		childA, err := resA.acquireChildProgram(t.Context(), nil, 2, 0, 0)
		if err != nil {
			t.Fatalf("acquireChildProgram: %v", err)
		}
		if got := childA.claimShards(2); got != 1 {
			t.Fatalf("childA.claimShards(2) while resB holds 1 worker = %d, want 1", got)
		}
		childA.finishChildReleasing(false)
		resA.endChildProgramsReleasing(false)
		resB.done()
		resA.close()
		resB.close()

		adm.mu.Lock()
		gotActive := adm.activeWorkers
		gotIdle := adm.idleProgramFloor
		adm.mu.Unlock()
		if gotActive != 0 || gotIdle != 0 {
			t.Fatalf("after close: (activeWorkers=%d, idleProgramFloor=%d), want (0, 0)", gotActive, gotIdle)
		}
	})

	t.Run("phase boundary preserves idle floor against queued load and sibling child admission", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			sibling bool
			limit   int
		}{
			{name: "new_load", sibling: false, limit: 3},
			{name: "existing_load_next_child", sibling: true, limit: 2},
		} {
			t.Run(tc.name, func(t *testing.T) {
				a := newProgramAdmissionWithCheckerBudget(tc.limit, tc.limit, defaultProgramMemoryBudget, 512<<20)
				pending := []scheduledProgramTask{
					{index: 0, estimate: 2, weight: estimateProgramMemoryWeight(true, 256, 2, 2)},
					{index: 1, estimate: 2, weight: estimateProgramMemoryWeight(true, 2, 2, 2)},
					{index: 2, estimate: 1, weight: estimateProgramMemoryWeight(true, 1, 1, 1)},
				}
				next := func() *programReservation {
					a.mu.Lock()
					defer a.mu.Unlock()
					_, res, ok := a.selectNextLocked(&pending)
					if !ok {
						return nil
					}
					return res
				}
				busy := next()
				if busy == nil {
					t.Fatal("first load was not admitted")
				}
				defer busy.close()

				startChild := func(parent *programReservation, prog *program.Program, wait time.Duration) *programReservation {
					ctx, cancel := context.WithTimeout(t.Context(), wait)
					defer cancel()
					price, _ := program.EstimatedCheckerMemoryBytes(prog)
					child, err := parent.acquireChildProgram(ctx, prog, 1, price, price)
					if errors.Is(err, context.DeadlineExceeded) {
						return nil
					}
					if err != nil {
						t.Fatalf("acquireChildProgram: %v", err)
					}
					child.claimShards(1)
					return child
				}
				if tc.sibling {
					busy.beginChildPrograms(2)
					defer busy.endChildProgramsReleasing(true)
					p, _, _ := makeColdReclaimableTypedProgram(t, "/acct-busy-first", 1, 128)
					first := startChild(busy, p, time.Second)
					if first == nil {
						t.Fatal("first child unexpectedly blocked")
					}
					defer first.finishChildReleasing(true)
				} else if got := busy.claimShards(2); got != 2 {
					t.Fatalf("initial busy claimShards(2) = %d, want 2", got)
				}

				phase := next()
				if phase == nil {
					t.Fatal("second phased load was not admitted")
				}
				defer phase.close()
				one, _, _ := makeColdReclaimableTypedProgram(t, "/acct-phase-one-"+tc.name, 1, 1)
				two, _, _ := makeColdReclaimableTypedProgram(t, "/acct-phase-two-"+tc.name, 1, 1)
				runTypeCheckAcrossPrograms(typeCheckRequest{
					Ctx:              t.Context(),
					Programs:         []*program.Program{one, two},
					Reservation:      phase,
					RetainedPrograms: []bool{true, true},
				})

				// Between Phase 1 and Phase 2, phase holds 1 idleProgramFloor slot.
				// Neither an extra child on busy nor a queued 3rd root load may steal it.
				if tc.sibling {
					p, _, _ := makeColdReclaimableTypedProgram(t, "/acct-busy-second", 1, 128)
					if second := startChild(busy, p, 40*time.Millisecond); second != nil {
						second.finishChildReleasing(true)
						t.Fatal("sibling child stole the CPU slot reserved for idle phased load")
					}
				} else {
					if queued := next(); queued != nil {
						queued.close()
						t.Fatal("queued third load stole the CPU slot reserved for idle phased load")
					}
				}

				// The resuming phased load consumes its own reserved slot within limit.
				phase.beginChildPrograms(2)
				defer phase.endChildProgramsReleasing(true)
				native := startChild(phase, one, time.Second)
				if native == nil {
					t.Fatal("resuming phased native child did not receive its reserved slot")
				}
				defer native.finishChildReleasing(true)
				a.mu.Lock()
				gotActive := a.activeWorkers
				gotIdle := a.idleProgramFloor
				a.mu.Unlock()
				if gotActive > tc.limit || gotActive+gotIdle > tc.limit {
					t.Fatalf("after native child resumed: (activeWorkers=%d, idleProgramFloor=%d), want sum <= %d",
						gotActive, gotIdle, tc.limit)
				}
			})
		}
	})

	t.Run("end-to-end phased pipeline does not double-grant idle slot to queued third load", func(t *testing.T) {
		prev := runtime.GOMAXPROCS(3)
		defer runtime.GOMAXPROCS(prev)
		oldMem := hostMemoryLimit
		hostMemoryLimit = func() sysmem.MemoryLimit { return sysmem.MemoryLimit{Bytes: 8 << 30, Known: true} }
		defer func() { hostMemoryLimit = oldMem }()

		big, bigFiles, _ := makeColdReclaimableTypedProgram(t, "/phase-boundary-busy", 2, 256)
		var selected [2]string
		for _, name := range bigFiles {
			if i, ok := big.CheckerSlotForFile(big.GetSourceFile(name)); ok {
				selected[i] = name
			}
			if selected[0] != "" && selected[1] != "" {
				break
			}
		}
		if selected[0] == "" || selected[1] == "" {
			t.Fatal("expected two distinct checker slots in busy program")
		}
		var middle []*program.Program
		var targets [][]string
		for i := range 8 {
			p, names, _ := makeColdReclaimableTypedProgram(t, fmt.Sprintf("/phase-boundary-mid-%d", i), 1, 1)
			middle = append(middle, p)
			targets = append(targets, names)
		}
		last, lastFiles, _ := makeColdReclaimableTypedProgram(t, "/phase-boundary-queued", 1, 1)
		busy, release := make(chan struct{}), make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		defer unblock()

		var started, active, peak, completed atomic.Int32
		rules := func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:             "test/typed",
				RequiresTypeInfo: true,
				Run: func(c rule.RuleContext) rule.RuleListeners {
					if c.TypeChecker == nil {
						t.Error("expected TypeChecker")
					}
					n := active.Add(1)
					updateProgramAdmissionPeak(&peak, n)
					if strings.HasPrefix(c.SourceFile.FileName().AsString(), "/phase-boundary-busy/") && started.Add(1) == 2 {
						close(busy)
					}
					if n >= 4 {
						unblock()
					}
					select {
					case <-release:
					case <-time.After(300 * time.Millisecond):
						unblock()
					}
					active.Add(-1)
					completed.Add(1)
					return nil
				},
			}}
		}
		loads := []GenerationLoad{
			{
				TargetCount:   2,
				RootFileCount: len(bigFiles),
				CheckerCount:  2,
				Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					return Generation{Native: NativeGeneration{
						Programs:         []*program.Program{big},
						TargetsByProgram: [][]string{selected[:]},
						RulesForFile:     rules,
					}}, nil, nil
				},
			},
			{
				TargetCount:   len(middle),
				RootFileCount: len(middle),
				CheckerCount:  len(middle),
				Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					select {
					case <-busy:
					case <-time.After(2 * time.Second):
						return Generation{}, nil, errors.New("first two workers did not start")
					}
					return Generation{Native: NativeGeneration{
						Programs:         middle,
						TargetsByProgram: targets,
						TypeCheck:        true,
						RulesForFile:     rules,
					}}, nil, nil
				},
			},
			{
				TargetCount:   1,
				RootFileCount: 1,
				CheckerCount:  1,
				Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					return Generation{Native: NativeGeneration{
						Programs:         []*program.Program{last},
						TargetsByProgram: [][]string{lastFiles},
						RulesForFile:     rules,
					}}, nil, nil
				},
			},
		}
		if _, err := RunPipeline(
			t.Context(),
			NewLintRequest(pipelinePlanProvider{plan: GenerationPlan{Loads: loads}}, ObservationPolicy{ProgramExecution: ProgramPhases}, nil),
		); err != nil {
			t.Fatalf("RunPipeline: %v", err)
		}
		if got := int(completed.Load()); got != len(middle)+3 {
			t.Fatalf("completed callbacks = %d, want %d", got, len(middle)+3)
		}
		if got := peak.Load(); got > 3 {
			t.Fatalf("phase boundary peak typed callbacks = %d, want <= 3", got)
		}
	})
}

func TestLintExecutionRetainProgramsUntilCloseDisablesPipelinedGC(t *testing.T) {
	const mib = uint64(1) << 20
	prevGOMAXPROCS := runtime.GOMAXPROCS(4)
	t.Cleanup(func() { runtime.GOMAXPROCS(prevGOMAXPROCS) })
	prevHostLimit := hostMemoryLimit
	hostMemoryLimit = func() sysmem.MemoryLimit {
		return sysmem.MemoryLimit{Bytes: 512 * mib, Known: true}
	}
	t.Cleanup(func() { hostMemoryLimit = prevHostLimit })
	prevHeapSample := hostHeapSample
	prevDrainGC := hostDrainGC
	t.Cleanup(func() {
		hostHeapSample = prevHeapSample
		hostDrainGC = prevDrainGC
	})

	for _, retainUntilClose := range []bool{true, false} {
		t.Run(fmt.Sprintf("retainProgramsUntilClose=%t", retainUntilClose), func(t *testing.T) {
			var sampleMu sync.Mutex
			sample := heapSample{liveBytes: 100 * mib, objectsBytes: 100 * mib, gcCycles: 1}
			var gcCalls atomic.Int32
			hostHeapSample = func() heapSample {
				sampleMu.Lock()
				defer sampleMu.Unlock()
				return sample
			}
			hostDrainGC = func() {
				gcCalls.Add(1)
				sampleMu.Lock()
				sample = heapSample{liveBytes: 100 * mib, objectsBytes: 100 * mib, gcCycles: sample.gcCycles + 1}
				sampleMu.Unlock()
			}

			p0, p0Files, _ := makeColdReclaimableTypedProgram(t, fmt.Sprintf("/retain-gc-%t-p0", retainUntilClose), 1, 1)
			p1, p1Files, _ := makeColdReclaimableTypedProgram(t, fmt.Sprintf("/retain-gc-%t-p1", retainUntilClose), 1, 1)
			p2, p2Files, _ := makeColdReclaimableTypedProgram(t, fmt.Sprintf("/retain-gc-%t-p2", retainUntilClose), 1, 1)

			p1Entered := make(chan struct{})
			p2Entered := make(chan struct{})
			releaseP1 := make(chan struct{})
			unblockP1 := sync.OnceFunc(func() { close(releaseP1) })
			t.Cleanup(unblockP1)

			plan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
				Programs:         []*program.Program{p0, p1, p2},
				TargetsByProgram: [][]string{p0Files, p1Files, p2Files},
				GetRulesForFile: func(sf *ast.SourceFile) []rule.ConfiguredRule {
					name := sf.FileName().AsString()
					return []rule.ConfiguredRule{{
						Name:             "test/typed-gc-guard",
						RequiresTypeInfo: true,
						Run: func(rule.RuleContext) rule.RuleListeners {
							switch name {
							case p0Files[0]:
								select {
								case <-p1Entered:
								case <-time.After(5 * time.Second):
									t.Error("timed out waiting for p1 to start")
								}
								sampleMu.Lock()
								sample = heapSample{liveBytes: 164 * mib, objectsBytes: 164 * mib, gcCycles: 2}
								sampleMu.Unlock()
							case p1Files[0]:
								close(p1Entered)
								<-releaseP1
							case p2Files[0]:
								close(p2Entered)
							}
							return nil
						},
					}}
				},
			})

			exec, err := prepareLintExecution(RunLinterOptions{
				LintPlan: plan,
				Consumer: rule.DiagnosticConsumer{Report: discardDiagnostic},
			}, ProgramPhases, false)
			if err != nil {
				t.Fatalf("prepareLintExecution: %v", err)
			}
			exec.retainProgramsUntilClose = retainUntilClose

			done := make(chan struct{})
			t.Cleanup(func() {
				unblockP1()
				joinProgramAdmissionTestWorker(t, done)
			})
			go func() {
				defer close(done)
				exec.run(rule.DiagnosticConsumer{Report: discardDiagnostic})
			}()

			select {
			case <-p2Entered:
			case <-time.After(5 * time.Second):
				t.Fatal("p2 did not enter after p0 completed")
			}
			sampleMu.Lock()
			sample = heapSample{liveBytes: 100 * mib, objectsBytes: 100 * mib, gcCycles: sample.gcCycles + 1}
			sampleMu.Unlock()
			unblockP1()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("lintExecution.run did not complete")
			}

			want := int32(1)
			if retainUntilClose {
				want = 0
			}
			if got := gcCalls.Load(); got != want {
				t.Fatalf("retainProgramsUntilClose=%t: pipelined GC calls = %d, want %d", retainUntilClose, got, want)
			}
		})
	}
}

func TestRunLintRulesInProgramZeroTargetsReleasesReservation(t *testing.T) {
	t.Run("direct zero-target run calls reservation.ready(0)", func(t *testing.T) {
		prog, _, _ := makeColdReclaimableTypedProgram(t, "/zero-target-direct", 2, 2)
		a := newProgramAdmissionWithCheckerBudget(4, 2, defaultProgramMemoryBudget, 256<<20)
		a.mu.Lock()
		res := a.reserveLocked(2, 10, false, false)
		a.mu.Unlock()
		defer res.close()

		if got := res.claimShards(2); got != 2 {
			t.Fatalf("claimShards(2) = %d, want 2", got)
		}
		got := runLintRulesInProgramWithAutofix(
			&engine.ProgramPlan{Program: prog},
			programRunOptions{reservation: res},
			rule.DiagnosticConsumer{Report: discardDiagnostic},
			nil,
		)
		if got.LintedFileCount != 0 {
			t.Fatalf("LintedFileCount = %d, want 0", got.LintedFileCount)
		}
		a.mu.Lock()
		workers, remaining, activeWorkers, shards := res.workers, res.remaining, a.activeWorkers, a.shards
		a.mu.Unlock()
		if workers != 0 || remaining != 0 || activeWorkers != 0 || shards != 0 {
			t.Fatalf("reservation not released on zero-target early return: workers=%d remaining=%d activeWorkers=%d shards=%d, want all 0",
				workers, remaining, activeWorkers, shards)
		}
	})

	t.Run("engine.RunPlan groups reclaimable slot shards and skips reclamation for foreign file", func(t *testing.T) {
		prog, paths, view := makeColdReclaimableTypedProgram(t, "/engine-slot-groups", 2, 4)
		prog.EnableNativeShardReclamation()
		var runs int
		plan, err := engine.PrepareLintPlan(engine.PrepareLintPlanOptions{
			Programs:         []*program.Program{prog},
			TargetsByProgram: [][]string{paths},
			SingleThreaded:   true,
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name:             "typed/slot-probe",
					RequiresTypeInfo: true,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						runs++
						if ctx.TypeChecker == nil {
							t.Error("expected non-nil TypeChecker in slotGroups shard")
						}
						return nil
					},
				}}
			},
		})
		if err != nil {
			t.Fatalf("PrepareLintPlan: %v", err)
		}
		res, err := engine.RunPlan(plan, engine.RunPlanOptions{})
		if err != nil || res.LintedFileCount != int32(len(paths)) || runs != len(paths) {
			t.Fatalf("RunPlan(slotGroups) = (%+v, %v) runs=%d, want %d files", res, err, runs, len(paths))
		}
		if !view.HasInitializedView() {
			t.Fatal("RunPlan(slotGroups) never materialized the reclaimable checker slot view")
		}
		for _, p := range paths {
			if prog.ReclaimNativeShardChecker(prog.GetSourceFile(p)) {
				t.Fatalf("RunPlan(slotGroups) did not reclaim checker for %s after shard completion", p)
			}
		}

		// Warm slot 0, then run a synthetic single-file ProgramPlan with a
		// foreign SourceFile and HasTypeChecker=true. Because no checker is
		// acquired (chk == nil), slot 0 must not be spuriously reclaimed.
		sf0 := prog.GetSourceFile(paths[0])
		chk0, done0 := prog.TypeCheckerForFileExclusive(t.Context(), sf0)
		done0()
		if chk0 == nil {
			t.Fatal("expected non-nil checker for sf0")
		}
		otherRaw, otherPaths := createTestProgramWithFiles(t, map[string]string{"foreign.ts": "export const x = 1;\n"})
		foreignSF := otherRaw.GetSourceFile(tspath.RootedFilePathFromAbsolute(otherPaths["foreign.ts"]))
		synthetic := engine.NewLintPlan([]engine.ProgramPlan{{
			Program: prog,
			Files: []engine.FilePlan{{
				File:           foreignSF,
				HasTypeChecker: true,
				Rules: engine.PrepareRuleSet([]rule.ConfiguredRule{{
					Name: "probe",
					Run:  func(rule.RuleContext) rule.RuleListeners { return nil },
				}}, true),
			}},
		}})
		var recovered any
		func() {
			defer func() { recovered = recover() }()
			_, _ = engine.RunPlan(synthetic, engine.RunPlanOptions{})
		}()
		if recovered == nil {
			t.Fatal("expected BindContext panic for foreign SourceFile in synthetic RunPlan")
		}
		// Even after the foreign-file panic unwind, slot 0 must still be live
		// because chk was nil and runTypedShard must not reclaim slot 0.
		if !prog.ReclaimNativeShardChecker(sf0) {
			t.Fatal("synthetic foreign-file RunPlan spuriously reclaimed live slot 0 checker")
		}
	})

	t.Run("ProgramComplete zero-target type-check releases reservation immediately", func(t *testing.T) {
		const root = "/zero-target-complete-tc"
		entry := tspath.ResolvePath(root, "err.ts")
		host := hostfs.CreateCompilerHost(root, hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
			entry: `export const bad: number = "err";` + "\n",
		}))
		two := 2
		cfg := testLinterParsedCommandLine(&core.CompilerOptions{SkipLibCheck: core.TSTrue, Checkers: &two}, []string{entry}, host)
		raw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
			false,
			cfg,
			host,
			false,
			checkerpool.NewFullProgramReclaimableCheckerPoolFactory(2),
		)
		if err != nil {
			t.Fatalf("CreateProgram: %v", err)
		}
		prog := program.NewFromCompiler(raw)
		plan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
			Programs:         []*program.Program{prog},
			TargetsByProgram: [][]string{{}},
			GetRulesForFile:  func(*ast.SourceFile) []rule.ConfiguredRule { return nil },
		})
		exec, err := prepareLintExecution(RunLinterOptions{
			LintPlan:  plan,
			TypeCheck: true,
			Consumer:  rule.DiagnosticConsumer{Report: discardDiagnostic},
		}, ProgramComplete, false)
		if err != nil {
			t.Fatalf("prepareLintExecution: %v", err)
		}

		a := newProgramAdmissionWithCheckerBudget(4, 2, defaultProgramMemoryBudget, 256<<20)
		a.mu.Lock()
		res := a.reserveLocked(2, 10, false, false)
		a.mu.Unlock()
		defer res.close()
		exec.options.reservation = res

		_, typeDiags := exec.run(rule.DiagnosticConsumer{Report: discardDiagnostic})
		if len(typeDiags) != 1 || len(typeDiags[0]) == 0 {
			t.Fatalf("expected type-check diagnostics from zero-target ProgramComplete run, got %v", typeDiags)
		}
		a.mu.Lock()
		workers, remaining, activeWorkers, shards := res.workers, res.remaining, a.activeWorkers, a.shards
		a.mu.Unlock()
		if workers != 0 || remaining != 0 || activeWorkers != 0 || shards != 0 {
			t.Fatalf("ProgramComplete zero-target type-check leaked reservation: workers=%d remaining=%d activeWorkers=%d shards=%d, want all 0",
				workers, remaining, activeWorkers, shards)
		}
	})
}

type panicInjectingReclaimablePool struct {
	program.ReclaimableCheckerPool
	onCheckerSlotForFile func(*ast.SourceFile)
	onCheckerCount       func()
	onGetGlobalDiags     func()
}

func (p *panicInjectingReclaimablePool) CheckerSlotForFile(file *ast.SourceFile) int {
	if p.onCheckerSlotForFile != nil {
		p.onCheckerSlotForFile(file)
	}
	return p.ReclaimableCheckerPool.CheckerSlotForFile(file)
}

func (p *panicInjectingReclaimablePool) CheckerCount() int {
	if p.onCheckerCount != nil {
		p.onCheckerCount()
	}
	return p.ReclaimableCheckerPool.CheckerCount()
}

func (p *panicInjectingReclaimablePool) GetGlobalDiagnostics() []*ast.Diagnostic {
	if p.onGetGlobalDiags != nil {
		p.onGetGlobalDiags()
	}
	return p.ReclaimableCheckerPool.GetGlobalDiagnostics()
}

func makePanicInjectableProgram(
	t *testing.T,
	root string,
	checkerCount int,
	fileCount int,
	configure func(*panicInjectingReclaimablePool),
) (*program.Program, []string) {
	t.Helper()
	files := make(map[string]string, fileCount)
	paths := make([]string, 0, fileCount)
	for i := range fileCount {
		path := tspath.ResolvePath(root, fmt.Sprintf("file%d.ts", i))
		files[path] = fmt.Sprintf("export const v%d: number = %d;\n", i, i)
		paths = append(paths, path)
	}
	host := hostfs.CreateCompilerHost(root, hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files))
	cfg := testLinterParsedCommandLine(&core.CompilerOptions{
		Module:   core.ModuleKindESNext,
		NoLib:    core.TSTrue,
		Checkers: &checkerCount,
	}, paths, host)
	baseFactory := checkerpool.NewReclaimableCheckerPoolFactory(checkerCount, paths)
	raw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
		false,
		cfg,
		host,
		false,
		func(rawProg *compiler.Program) compiler.CheckerPool {
			wrapped := &panicInjectingReclaimablePool{
				ReclaimableCheckerPool: baseFactory(rawProg).(program.ReclaimableCheckerPool),
			}
			if configure != nil {
				configure(wrapped)
			}
			return wrapped
		},
	)
	if err != nil {
		t.Fatalf("CreateProgram(%s): %v", root, err)
	}
	return program.NewFromCompiler(raw), paths
}

func TestChildProgramPanicCleanup(t *testing.T) {
	catchPanic := func(fn func()) (recovered any) {
		defer func() { recovered = recover() }()
		fn()
		return nil
	}

	assertCleanOuter := func(t *testing.T, a *programAdmission, outer *programReservation, wantCheckerBytes uint64) {
		t.Helper()
		a.mu.Lock()
		defer a.mu.Unlock()
		if outer.activeChildren != 0 || outer.childWorkers != 0 || outer.childShards != 0 ||
			outer.pendingChildren != 0 || len(outer.activeProgramChildren) != 0 ||
			outer.workers != 0 || a.activeWorkers != 0 {
			t.Fatalf("leaked child accounting: activeChildren=%d childWorkers=%d childShards=%d pending=%d activeProgs=%d outerWorkers=%d activeWorkers=%d",
				outer.activeChildren, outer.childWorkers, outer.childShards, outer.pendingChildren,
				len(outer.activeProgramChildren), outer.workers, a.activeWorkers)
		}
		if outer.checkerMemBytes != wantCheckerBytes || a.checkerMemUsed != wantCheckerBytes {
			t.Fatalf("checker memory mismatch: outer=%d admission=%d, want %d (perProg=%v)",
				outer.checkerMemBytes, a.checkerMemUsed, wantCheckerBytes, outer.programCheckerBytes)
		}
	}

	for _, singleThreaded := range []bool{false, true} {
		t.Run(fmt.Sprintf("lintExecution admitChild panic after acquireChildProgram singleThreaded=%t", singleThreaded), func(t *testing.T) {
			p0, p0Files, _ := makeColdReclaimableTypedProgram(t, fmt.Sprintf("/admit-panic-p0-%t", singleThreaded), 1, 1)
			var p1PanicArmed atomic.Bool
			p1, p1Files := makePanicInjectableProgram(t, fmt.Sprintf("/admit-panic-p1-%t", singleThreaded), 2, 2, func(pool *panicInjectingReclaimablePool) {
				pool.onCheckerSlotForFile = func(*ast.SourceFile) {
					if p1PanicArmed.Load() {
						panic("boom-admit-after-acquire")
					}
				}
			})

			var p0Active, p0Finished atomic.Int32
			p0Started := make(chan struct{})
			var p0Once sync.Once
			plan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
				Programs:         []*program.Program{p0, p1, p1},
				TargetsByProgram: [][]string{p0Files, p1Files[:1], p1Files[1:]},
				GetRulesForFile: func(sf *ast.SourceFile) []rule.ConfiguredRule {
					name := sf.FileName().AsString()
					return []rule.ConfiguredRule{{
						Name:             "test/typed",
						RequiresTypeInfo: true,
						Run: func(rule.RuleContext) rule.RuleListeners {
							if name == p0Files[0] {
								p0Active.Add(1)
								defer func() {
									p0Finished.Add(1)
									p0Active.Add(-1)
								}()
								p0Once.Do(func() { close(p0Started) })
								if !singleThreaded {
									time.Sleep(25 * time.Millisecond)
								}
							}
							return nil
						},
					}}
				},
			})

			exec, err := prepareLintExecution(RunLinterOptions{
				LintPlan:       plan,
				SingleThreaded: singleThreaded,
				Consumer:       rule.DiagnosticConsumer{Report: discardDiagnostic},
			}, ProgramPhases, false)
			if err != nil {
				t.Fatalf("prepareLintExecution: %v", err)
			}
			a := newProgramAdmissionWithCheckerBudget(4, 2, defaultProgramMemoryBudget, 512<<20)
			a.mu.Lock()
			outer := a.reserveLocked(4, 10, false, false)
			a.mu.Unlock()
			defer outer.close()
			exec.options.reservation = outer

			// Arm panic only during execution so prepareLintPlan succeeds cleanly.
			// Because p1 appears twice (taskCount == 2), admitChild acquires child
			// checker memory first and then calls plan.state.slots.addPlan ->
			// CheckerSlotForFile, triggering the post-acquireChildProgram panic path.
			p1PanicArmed.Store(true)
			got := catchPanic(func() {
				exec.run(rule.DiagnosticConsumer{Report: discardDiagnostic})
			})
			if got != "boom-admit-after-acquire" {
				t.Fatalf("recovered panic = %v, want boom-admit-after-acquire", got)
			}
			if p0Active.Load() != 0 {
				t.Fatalf("sibling goroutine p0 still active (%d) after panic unwind", p0Active.Load())
			}
			if p0Finished.Load() != 1 {
				t.Fatalf("expected p0 to finish before unwind, got %d", p0Finished.Load())
			}
			assertCleanOuter(t, a, outer, 0)
		})

		t.Run(fmt.Sprintf("lintExecution worker panic joins siblings and drains remaining singleThreaded=%t", singleThreaded), func(t *testing.T) {
			p0, p0Files, _ := makeColdReclaimableTypedProgram(t, fmt.Sprintf("/worker-panic-p0-%t", singleThreaded), 1, 1)
			p1, p1Files, _ := makeColdReclaimableTypedProgram(t, fmt.Sprintf("/worker-panic-p1-%t", singleThreaded), 1, 1)
			p2, p2Files, _ := makeColdReclaimableTypedProgram(t, fmt.Sprintf("/worker-panic-p2-%t", singleThreaded), 1, 1)

			var p0Active, p0Finished atomic.Int32
			p0Started := make(chan struct{})
			var p0Once sync.Once
			plan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
				Programs:         []*program.Program{p0, p1, p2},
				TargetsByProgram: [][]string{p0Files, p1Files, p2Files},
				GetRulesForFile: func(sf *ast.SourceFile) []rule.ConfiguredRule {
					name := sf.FileName().AsString()
					return []rule.ConfiguredRule{{
						Name:             "test/typed",
						RequiresTypeInfo: true,
						Run: func(rule.RuleContext) rule.RuleListeners {
							switch name {
							case p0Files[0]:
								p0Active.Add(1)
								defer func() {
									p0Finished.Add(1)
									p0Active.Add(-1)
								}()
								p0Once.Do(func() { close(p0Started) })
								if !singleThreaded {
									time.Sleep(25 * time.Millisecond)
								}
							case p1Files[0]:
								if !singleThreaded {
									<-p0Started
								}
								panic("boom-lint-worker")
							}
							return nil
						},
					}}
				},
			})

			exec, err := prepareLintExecution(RunLinterOptions{
				LintPlan:       plan,
				SingleThreaded: singleThreaded,
				Consumer:       rule.DiagnosticConsumer{Report: discardDiagnostic},
			}, ProgramPhases, false)
			if err != nil {
				t.Fatalf("prepareLintExecution: %v", err)
			}
			a := newProgramAdmissionWithCheckerBudget(4, 2, defaultProgramMemoryBudget, 512<<20)
			a.mu.Lock()
			outer := a.reserveLocked(4, 10, false, false)
			a.mu.Unlock()
			defer outer.close()
			exec.options.reservation = outer

			got := catchPanic(func() {
				exec.run(rule.DiagnosticConsumer{Report: discardDiagnostic})
			})
			if got != "boom-lint-worker" {
				t.Fatalf("recovered panic = %v, want boom-lint-worker", got)
			}
			if p0Active.Load() != 0 {
				t.Fatalf("sibling goroutine p0 still active (%d) after worker panic", p0Active.Load())
			}
			if p0Finished.Load() != 1 {
				t.Fatalf("expected p0 to finish before unwind, got %d", p0Finished.Load())
			}
			assertCleanOuter(t, a, outer, 0)
		})
	}

	t.Run("runTypeCheckAcrossPrograms single-threaded panic releases current and remaining checker memory", func(t *testing.T) {
		p0, _ := makePanicInjectableProgram(t, "/tc-st-panic-p0", 1, 1, func(pool *panicInjectingReclaimablePool) {
			pool.onGetGlobalDiags = func() { panic("boom-tc-st") }
		})
		p1, _, _ := makeColdReclaimableTypedProgram(t, "/tc-st-panic-p1", 1, 1)

		a := newProgramAdmissionWithCheckerBudget(2, 2, defaultProgramMemoryBudget, 512<<20)
		a.mu.Lock()
		outer := a.reserveLocked(2, 10, false, false)
		a.mu.Unlock()
		defer outer.close()

		// Pre-reserve p1's checker memory on outer to prove the loop-level defer
		// drains remaining unretained slots even when p0 panics mid-check.
		perP1, cntP1 := program.EstimatedCheckerMemoryBytes(p1)
		if err := outer.acquireProgramCheckerMemory(t.Context(), p1, perP1*uint64(cntP1), perP1); err != nil {
			t.Fatalf("pre-reserve p1: %v", err)
		}

		got := catchPanic(func() {
			runTypeCheckAcrossPrograms(typeCheckRequest{
				Ctx:              t.Context(),
				Programs:         []*program.Program{p0, p1},
				SingleThreaded:   true,
				Reservation:      outer,
				RetainedPrograms: []bool{false, false},
			})
		})
		if got != "boom-tc-st" {
			t.Fatalf("recovered panic = %v, want boom-tc-st", got)
		}
		assertCleanOuter(t, a, outer, 0)
	})

	t.Run("runTypeCheckAcrossPrograms parallel main-loop panic joins launched workers and drains remaining", func(t *testing.T) {
		var p0Active, p0Finished atomic.Int32
		p0Started := make(chan struct{})
		var p0Once sync.Once
		p0, _ := makePanicInjectableProgram(t, "/tc-par-loop-panic-p0", 1, 1, func(pool *panicInjectingReclaimablePool) {
			pool.onGetGlobalDiags = func() {
				p0Active.Add(1)
				defer func() {
					p0Finished.Add(1)
					p0Active.Add(-1)
				}()
				p0Once.Do(func() { close(p0Started) })
				time.Sleep(25 * time.Millisecond)
			}
		})
		var p1PanicArmed atomic.Bool
		p1, _ := makePanicInjectableProgram(t, "/tc-par-loop-panic-p1", 1, 1, func(pool *panicInjectingReclaimablePool) {
			pool.onCheckerCount = func() {
				if p1PanicArmed.Load() {
					<-p0Started
					panic("boom-tc-par-loop")
				}
			}
		})
		p2, _, _ := makeColdReclaimableTypedProgram(t, "/tc-par-loop-panic-p2", 1, 1)

		a := newProgramAdmissionWithCheckerBudget(4, 2, defaultProgramMemoryBudget, 512<<20)
		a.mu.Lock()
		outer := a.reserveLocked(4, 10, false, false)
		a.mu.Unlock()
		defer outer.close()

		perP0, cntP0 := program.EstimatedCheckerMemoryBytes(p0)
		wantP0 := perP0 * uint64(cntP0)
		perP2, cntP2 := program.EstimatedCheckerMemoryBytes(p2)
		if err := outer.acquireProgramCheckerMemory(t.Context(), p2, perP2*uint64(cntP2), perP2); err != nil {
			t.Fatalf("pre-reserve p2: %v", err)
		}

		// Retain p0 so endChildProgramsReleasing(!anyRetained) passes false and
		// cannot mask a missing deferred drainRemaining(dispatched) for p2.
		p1PanicArmed.Store(true)
		got := catchPanic(func() {
			runTypeCheckAcrossPrograms(typeCheckRequest{
				Ctx:              t.Context(),
				Programs:         []*program.Program{p0, p1, p2},
				SingleThreaded:   false,
				Reservation:      outer,
				RetainedPrograms: []bool{true, false, false},
			})
		})
		if got != "boom-tc-par-loop" {
			t.Fatalf("recovered panic = %v, want boom-tc-par-loop", got)
		}
		if p0Active.Load() != 0 {
			t.Fatalf("sibling typecheck worker p0 still active (%d) after main-loop panic", p0Active.Load())
		}
		if p0Finished.Load() == 0 {
			t.Fatal("expected p0 typecheck worker to join before unwind")
		}
		assertCleanOuter(t, a, outer, wantP0)
		a.mu.Lock()
		gotP0Bytes := outer.programCheckerBytes[p0]
		gotP2Bytes := outer.programCheckerBytes[p2]
		a.mu.Unlock()
		if gotP0Bytes != wantP0 || gotP2Bytes != 0 {
			t.Fatalf("programCheckerBytes after parallel main-loop panic: p0=%d (want %d), p2=%d (want 0)",
				gotP0Bytes, wantP0, gotP2Bytes)
		}
	})

	t.Run("lintExecution admitChild panic preserves prior checker reservation when retained", func(t *testing.T) {
		var p1PanicArmed atomic.Bool
		var sawAcquiredSecondChecker atomic.Bool
		a := newProgramAdmissionWithCheckerBudget(4, 2, defaultProgramMemoryBudget, 512<<20)
		a.mu.Lock()
		outer := a.reserveLocked(4, 10, false, false)
		a.mu.Unlock()
		defer outer.close()

		var p1 *program.Program
		var perP1 uint64
		p1, p1Files := makePanicInjectableProgram(t, "/admit-panic-retained-p1", 2, 3, func(pool *panicInjectingReclaimablePool) {
			pool.onCheckerSlotForFile = func(*ast.SourceFile) {
				if p1PanicArmed.Load() {
					a.mu.Lock()
					gotBeforePanic := outer.programCheckerBytes[p1]
					a.mu.Unlock()
					if gotBeforePanic == 2*perP1 {
						sawAcquiredSecondChecker.Store(true)
					}
					panic("boom-admit-retained")
				}
			}
		})

		// Task 0 has 2 typed files on a 2-checker reclaimable pool so admitChild
		// acquires an incremental 2nd checker above the prior 1-checker Phase-1
		// reservation before panicking in addPlan; the panic-only defer must
		// roll back that incremental acquisition via tightenProgramCheckerMemory(0).
		plan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
			Programs:         []*program.Program{p1, p1},
			TargetsByProgram: [][]string{p1Files[:2], p1Files[2:]},
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{Name: "test/typed", RequiresTypeInfo: true}}
			},
		})
		exec, err := prepareLintExecution(RunLinterOptions{
			LintPlan: plan,
			Consumer: rule.DiagnosticConsumer{Report: discardDiagnostic},
		}, ProgramPhases, false)
		if err != nil {
			t.Fatalf("prepareLintExecution: %v", err)
		}
		exec.retainProgramsUntilClose = true
		exec.options.reservation = outer

		perP1, _ = program.EstimatedCheckerMemoryBytes(p1)
		if err := outer.acquireProgramCheckerMemory(t.Context(), p1, perP1, perP1); err != nil {
			t.Fatalf("pre-reserve p1: %v", err)
		}

		p1PanicArmed.Store(true)
		got := catchPanic(func() {
			exec.run(rule.DiagnosticConsumer{Report: discardDiagnostic})
		})
		if got != "boom-admit-retained" {
			t.Fatalf("recovered panic = %v, want boom-admit-retained", got)
		}
		if !sawAcquiredSecondChecker.Load() {
			t.Fatal("expected admitChild to acquire a 2nd checker before panicking")
		}
		assertCleanOuter(t, a, outer, perP1)
		a.mu.Lock()
		gotP1Bytes := outer.programCheckerBytes[p1]
		a.mu.Unlock()
		if gotP1Bytes != perP1 {
			t.Fatalf("outer.programCheckerBytes[p1] = %d, want %d (prior reservation only)", gotP1Bytes, perP1)
		}
	})

	t.Run("runTypeCheckAcrossPrograms parallel worker panic joins sibling workers and drains remaining", func(t *testing.T) {
		var p0Active, p0Finished atomic.Int32
		p0Started := make(chan struct{})
		var p0Once sync.Once
		p0, _ := makePanicInjectableProgram(t, "/tc-par-worker-panic-p0", 1, 1, func(pool *panicInjectingReclaimablePool) {
			pool.onGetGlobalDiags = func() {
				p0Active.Add(1)
				defer func() {
					p0Finished.Add(1)
					p0Active.Add(-1)
				}()
				p0Once.Do(func() { close(p0Started) })
				time.Sleep(25 * time.Millisecond)
			}
		})
		p1, _ := makePanicInjectableProgram(t, "/tc-par-worker-panic-p1", 1, 1, func(pool *panicInjectingReclaimablePool) {
			pool.onGetGlobalDiags = func() {
				<-p0Started
				panic("boom-tc-par-worker")
			}
		})
		// Limit admission to 2 shards so p0 (1 shard) and p1 (1 shard) start
		// concurrently while pBlock (2 shards) cannot be admitted until both p0
		// and p1 exit. Because p1 always sets panics.aborted before releasing
		// its shard, dispatch always breaks at or before pBlock, guaranteeing p2
		// stays undispatched and must be released by drainRemaining(dispatched).
		pBlock, _, _ := makeColdReclaimableTypedProgram(t, "/tc-par-worker-panic-pblock", 2, 2)
		var p2Armed atomic.Bool
		var p2Touched atomic.Int32
		p2, _ := makePanicInjectableProgram(t, "/tc-par-worker-panic-p2", 1, 1, func(pool *panicInjectingReclaimablePool) {
			pool.onCheckerCount = func() {
				if p2Armed.Load() {
					p2Touched.Add(1)
				}
			}
			pool.onGetGlobalDiags = func() {
				if p2Armed.Load() {
					p2Touched.Add(1)
				}
			}
		})

		a := newProgramAdmissionWithCheckerBudget(2, 2, defaultProgramMemoryBudget, 512<<20)
		a.mu.Lock()
		outer := a.reserveLocked(2, 10, false, false)
		a.mu.Unlock()
		defer outer.close()

		perP0, cntP0 := program.EstimatedCheckerMemoryBytes(p0)
		wantP0 := perP0 * uint64(cntP0)
		perP2, cntP2 := program.EstimatedCheckerMemoryBytes(p2)
		if err := outer.acquireProgramCheckerMemory(t.Context(), p2, perP2*uint64(cntP2), perP2); err != nil {
			t.Fatalf("pre-reserve p2: %v", err)
		}
		p2Armed.Store(true)

		got := catchPanic(func() {
			runTypeCheckAcrossPrograms(typeCheckRequest{
				Ctx:              t.Context(),
				Programs:         []*program.Program{p0, p1, pBlock, p2},
				SingleThreaded:   false,
				Reservation:      outer,
				RetainedPrograms: []bool{true, false, false, false},
			})
		})
		if got != "boom-tc-par-worker" {
			t.Fatalf("recovered panic = %v, want boom-tc-par-worker", got)
		}
		if gotTouched := p2Touched.Load(); gotTouched != 0 {
			t.Fatalf("expected p2 to stay undispatched after p1 panic, got %d touches", gotTouched)
		}
		if p0Active.Load() != 0 {
			t.Fatalf("sibling typecheck worker p0 still active (%d) after worker panic", p0Active.Load())
		}
		if p0Finished.Load() == 0 {
			t.Fatal("expected p0 typecheck worker to join before unwind")
		}
		assertCleanOuter(t, a, outer, wantP0)
		a.mu.Lock()
		gotP0Bytes := outer.programCheckerBytes[p0]
		gotP2Bytes := outer.programCheckerBytes[p2]
		a.mu.Unlock()
		if gotP0Bytes != wantP0 || gotP2Bytes != 0 {
			t.Fatalf("programCheckerBytes after parallel worker panic: p0=%d (want %d), p2=%d (want 0)",
				gotP0Bytes, wantP0, gotP2Bytes)
		}
	})

	t.Run("lintExecution SingleThreaded early cancel drains unretained while preserving retained", func(t *testing.T) {
		pRetained, retainedFiles, _ := makeColdReclaimableTypedProgram(t, "/st-cancel-retained", 1, 1)
		pUnretained, unretainedFiles, _ := makeColdReclaimableTypedProgram(t, "/st-cancel-unretained", 1, 1)

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		plan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
			Programs:         []*program.Program{pRetained, pUnretained},
			TargetsByProgram: [][]string{retainedFiles, unretainedFiles},
			GetRulesForFile: func(sf *ast.SourceFile) []rule.ConfiguredRule {
				name := sf.FileName().AsString()
				return []rule.ConfiguredRule{{
					Name:             "test/typed",
					RequiresTypeInfo: true,
					Run: func(rule.RuleContext) rule.RuleListeners {
						if name == retainedFiles[0] {
							cancel()
						}
						return nil
					},
				}}
			},
		})
		exec, err := prepareLintExecution(RunLinterOptions{
			LintPlan:       plan,
			SingleThreaded: true,
			Consumer:       rule.DiagnosticConsumer{Report: discardDiagnostic},
		}, ProgramPhases, false)
		if err != nil {
			t.Fatalf("prepareLintExecution: %v", err)
		}
		exec.ctx = ctx
		exec.retainedPluginPrograms = []*program.Program{pRetained}

		a := newProgramAdmissionWithCheckerBudget(4, 2, defaultProgramMemoryBudget, 512<<20)
		a.mu.Lock()
		outer := a.reserveLocked(4, 10, false, false)
		a.mu.Unlock()
		defer outer.close()
		exec.options.reservation = outer

		// Simulate prior Phase-1 reservations on both programs.
		perRetained, _ := program.EstimatedCheckerMemoryBytes(pRetained)
		perUnretained, _ := program.EstimatedCheckerMemoryBytes(pUnretained)
		if err := outer.acquireProgramCheckerMemory(t.Context(), pRetained, perRetained, perRetained); err != nil {
			t.Fatalf("pre-reserve pRetained: %v", err)
		}
		if err := outer.acquireProgramCheckerMemory(t.Context(), pUnretained, perUnretained, perUnretained); err != nil {
			t.Fatalf("pre-reserve pUnretained: %v", err)
		}

		exec.run(rule.DiagnosticConsumer{Report: discardDiagnostic})

		// Before outer.close(), unretained bytes must be drained while retained bytes remain.
		assertCleanOuter(t, a, outer, perRetained)
		a.mu.Lock()
		gotRetained := outer.programCheckerBytes[pRetained]
		gotUnretained := outer.programCheckerBytes[pUnretained]
		a.mu.Unlock()
		if gotRetained != perRetained || gotUnretained != 0 {
			t.Fatalf("programCheckerBytes after SingleThreaded early cancel: retained=%d (want %d), unretained=%d (want 0)",
				gotRetained, perRetained, gotUnretained)
		}
	})

	t.Run("lintExecution SingleThreaded admitChild error drains unretained while preserving retained", func(t *testing.T) {
		pRetained, retainedFiles, _ := makeColdReclaimableTypedProgram(t, "/st-admit-err-retained", 1, 1)
		pUnretained, unretainedFiles, _ := makeColdReclaimableTypedProgram(t, "/st-admit-err-unretained", 2, 2)

		perRetained, _ := program.EstimatedCheckerMemoryBytes(pRetained)
		perUnretained, _ := program.EstimatedCheckerMemoryBytes(pUnretained)

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		// Budget fits pRetained + 1 checker of pUnretained + peer's active hold,
		// forcing pUnretained's 2nd-checker incremental request to wait in
		// acquireChildProgram until canceled.
		budgetBytes := perRetained + perUnretained + perUnretained/2
		a := newProgramAdmissionWithCheckerBudget(4, 2, defaultProgramMemoryBudget, budgetBytes)
		a.mu.Lock()
		outer := a.reserveLocked(2, 10, false, false)
		peer := a.reserveLocked(1, 10, false, false)
		a.mu.Unlock()
		defer outer.close()
		defer peer.close()

		if err := outer.acquireProgramCheckerMemory(t.Context(), pRetained, perRetained, perRetained); err != nil {
			t.Fatalf("pre-reserve pRetained: %v", err)
		}
		if err := outer.acquireProgramCheckerMemory(t.Context(), pUnretained, perUnretained, perUnretained); err != nil {
			t.Fatalf("pre-reserve pUnretained: %v", err)
		}
		if err := peer.acquireCheckerMemory(t.Context(), perUnretained/2, perUnretained/2); err != nil {
			t.Fatalf("peer acquireCheckerMemory: %v", err)
		}

		var retainedDone atomic.Bool
		plan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
			Programs:         []*program.Program{pRetained, pUnretained},
			TargetsByProgram: [][]string{retainedFiles, unretainedFiles},
			GetRulesForFile: func(sf *ast.SourceFile) []rule.ConfiguredRule {
				name := sf.FileName().AsString()
				return []rule.ConfiguredRule{{
					Name:             "test/typed",
					RequiresTypeInfo: true,
					Run: func(rule.RuleContext) rule.RuleListeners {
						if name == retainedFiles[0] {
							retainedDone.Store(true)
						}
						return nil
					},
				}}
			},
		})
		exec, err := prepareLintExecution(RunLinterOptions{
			LintPlan:       plan,
			SingleThreaded: true,
			Consumer:       rule.DiagnosticConsumer{Report: discardDiagnostic},
		}, ProgramPhases, false)
		if err != nil {
			t.Fatalf("prepareLintExecution: %v", err)
		}
		exec.ctx = ctx
		exec.retainedPluginPrograms = []*program.Program{pRetained}
		exec.options.reservation = outer

		// Wait until outer blocks in acquireChildProgram on pUnretained, then cancel ctx.
		cancelerDone := make(chan struct{})
		go func() {
			defer close(cancelerDone)
			deadline := time.Now().Add(5 * time.Second)
			for time.Now().Before(deadline) {
				a.mu.Lock()
				waiting := a.childWaiters > 0 && a.checkerWaiters > 0
				a.mu.Unlock()
				if waiting {
					cancel()
					return
				}
				time.Sleep(time.Millisecond)
			}
			cancel()
		}()

		exec.run(rule.DiagnosticConsumer{Report: discardDiagnostic})
		<-cancelerDone

		if !retainedDone.Load() {
			t.Fatal("expected pRetained to execute before pUnretained blocked in admitChild")
		}
		a.mu.Lock()
		gotRetained := outer.programCheckerBytes[pRetained]
		gotUnretained := outer.programCheckerBytes[pUnretained]
		gotOuterBytes := outer.checkerMemBytes
		gotActiveChildren := outer.activeChildren
		a.mu.Unlock()
		if gotActiveChildren != 0 {
			t.Fatalf("activeChildren = %d, want 0", gotActiveChildren)
		}
		if gotRetained != perRetained || gotUnretained != 0 || gotOuterBytes != perRetained {
			t.Fatalf("checker bytes after SingleThreaded admitChild error: retained=%d (want %d), unretained=%d (want 0), outer=%d (want %d)",
				gotRetained, perRetained, gotUnretained, gotOuterBytes, perRetained)
		}
	})
}
