package linter

import (
	"context"
	"errors"
	"fmt"
	"math"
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
	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	"github.com/web-infra-dev/rslint/internal/linter/sysmem"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/no_unsafe_assignment"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/no_unsafe_call"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule/typeglobals"
	"github.com/web-infra-dev/rslint/internal/typeservice"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func TestPreparedRuleSetsPublishCompleteConcurrentViews(t *testing.T) {
	input := make([]rule.ConfiguredRule, 100)
	for index := range input {
		input[index] = rule.ConfiguredRule{Name: "rule", RequiresTypeInfo: index%2 == 0, IsEslintPluginRule: index%3 == 0}
	}
	var builder ruleSetBuilder
	var workers sync.WaitGroup
	start := make(chan struct{})
	results := make([]*preparedRuleSet, 32)
	for index := range results {
		workers.Go(func() {
			<-start
			results[index] = builder.prepare(input, index%2 == 0)
		})
	}
	close(start)
	workers.Wait()
	for index, got := range results {
		want := prepareRuleSet(input, index%2 == 0)
		if !reflect.DeepEqual(got, want) || got != results[index%2] {
			t.Fatal("concurrent cold readers did not receive one complete immutable result")
		}
	}
}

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

func TestProgramReservationEnsureAtLeastReplenishesOnNativeReady(t *testing.T) {
	slotOneEntered := make(chan struct{})
	ensureApplied := make(chan struct{})
	slotOneClosed := make(chan struct{})
	releasePreNative := make(chan struct{})
	var releasePreNativeOnce sync.Once
	unblockPreNative := func() { releasePreNativeOnce.Do(func() { close(releasePreNative) }) }
	releaseNative := make(chan struct{})
	var releaseNativeOnce sync.Once
	unblockNative := func() { releaseNativeOnce.Do(func() { close(releaseNative) }) }
	nextEntered := make(chan struct{})
	finished := make(chan struct{})
	t.Cleanup(func() {
		unblockPreNative()
		unblockNative()
		joinProgramAdmissionTestWorker(t, finished)
	})

	go func() {
		defer close(finished)
		// Wait until both index 0 and index 1 have entered under limit=2
		// (shards=2, programs=2), blocking index 2. Only then does index 0
		// call ensureAtLeast(2) (shards=3) before index 1 closes (shards=2,
		// programs=1), so index 2 stays blocked until index 0's ready(1)
		// replenishes shards back to 1.
		runWithProgramAdmission([]int{1, 1, 1}, 2, func(index int, reservation *programReservation) {
			switch index {
			case 0:
				<-slotOneEntered
				reservation.ensureAtLeast(2)
				close(ensureApplied)
				<-releasePreNative
				reservation.ready(1)
				<-releaseNative
				reservation.done()
			case 1:
				close(slotOneEntered)
				<-ensureApplied
				defer close(slotOneClosed)
			case 2:
				close(nextEntered)
			}
		})
	}()

	select {
	case <-slotOneClosed:
	case <-time.After(5 * time.Second):
		t.Fatal("slot 1 did not close after ensureAtLeast")
	}
	select {
	case <-nextEntered:
		t.Fatal("next program entered while ensureAtLeast held the full budget")
	case <-time.After(20 * time.Millisecond):
	}
	unblockPreNative()
	select {
	case <-nextEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("native ready(1) did not replenish capacity after pre-native work")
	}
	unblockNative()
}

func TestCheckerFreeLintWorkerCountKeepsSmallSetsSerial(t *testing.T) {
	tests := []struct {
		files int
		procs int
		want  int
	}{
		{files: 0, procs: 10, want: 0},
		{files: 1, procs: 10, want: 1},
		{files: 255, procs: 10, want: 1},
		{files: 256, procs: 10, want: 2},
		{files: 1119, procs: 10, want: 8},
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
	if len(prepared.plan.Targets()) != 4 {
		t.Fatalf("prepared targets = %d, want 4", len(prepared.plan.Targets()))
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
	if gotTargets := plan.Targets(); len(gotTargets) != len(wantOrder) {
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
	if targets := plan.Targets(); len(targets) != 2 {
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
	targets := plan.Targets()
	if len(targets) != 2 || targets[0].File.FileName().AsString() != paths["b.ts"] || targets[1].File.FileName().AsString() != paths["a.ts"] {
		t.Fatalf("deduplicated target order = %v, want [%q %q]", targetFileNames(targets), paths["b.ts"], paths["a.ts"])
	}
}

func targetFileNames(targets []LintTarget) []string {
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
	first := firstOptions.LintPlan.programs[0]
	fastFile = first.files[0].file.FileName().AsString()
	slowFile = first.files[minCheckerFreeFilesPerLintWorker].file.FileName().AsString()
	followingOptions, followingPaths := programAdmissionTestOptions(t, 2, false, run)
	following := followingOptions.LintPlan.programs
	nextFile = followingPaths[0]
	firstTargets := make([]string, len(first.files))
	for index, file := range first.files {
		firstTargets[index] = file.file.FileName().AsString()
	}
	plan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
		Programs:         []*program.Program{first.program, following[0].program, following[1].program},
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
		if got.err != nil || got.result == nil || got.result.LintedFileCount != int32(len(first.files)+len(followingPaths)) {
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
	plain := checkerFreeExecutionTestOptions(t, false, run).LintPlan.programs[0]
	plainTargets := make([]string, len(plain.files))
	for index, file := range plain.files {
		plainTargets[index] = file.file.FileName().AsString()
	}
	// Keep a shared compiler, a checker-free Program large enough to split,
	// a plugin-only task and an empty task in the same reusable plan.
	programs = append(programs, plain.program, programs[1], programs[0], programs[0])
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
			if result.LintedFileCount != 273 || calls.Load()-before != 264 ||
				!reflect.DeepEqual(result.ExecutedRules, map[string]struct{}{"native/admission": {}, "plugin": {}}) {
				t.Fatalf("reused plan: result=%+v native calls=%d", result, calls.Load()-before)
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
	if got := loadedProgramWeightFiles(smallProg); got != 3 {
		t.Fatalf("loadedProgramWeightFiles(1 root + 2 .d.ts + libs) = %d, want 3", got)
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
			held = append(held, admission.reserveLocked(1, 300, false))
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
		held := admission.reserveLocked(4, 300, false)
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
		held = append(held, admission.reserveLocked(1, 300, false))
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
		{sysmem.MemoryLimit{Bytes: 64 * gib, Known: true, UnresolvedConstraint: true}, 8, 1200, 2},
		{sysmem.MemoryLimit{UnresolvedConstraint: true}, 8, 1200, 2},
		{sysmem.MemoryLimit{Bytes: 0, Known: true}, 8, 1200, 2},
		{sysmem.MemoryLimit{Bytes: 1 * gib, Known: true}, 8, 1200, 2},
		{sysmem.MemoryLimit{Bytes: 2 * gib, Known: true}, 1, 1200, 1},
		{sysmem.MemoryLimit{Bytes: 4 * gib, Known: true}, 8, 1200, 2},
		{sysmem.MemoryLimit{Bytes: 4*gib + 1, Known: true}, 8, defaultProgramMemoryBudget, 4},
		{sysmem.MemoryLimit{Bytes: 6 * gib, Known: true}, 3, defaultProgramMemoryBudget, 3},
		{sysmem.MemoryLimit{Bytes: 8 * gib, Known: true}, 8, defaultProgramMemoryBudget, 4},
		{sysmem.MemoryLimit{Bytes: 12 * gib, Known: true}, 8, 2125, 4},
		{sysmem.MemoryLimit{Bytes: 16 * gib, Known: true}, 12, 2600, 4},
		{sysmem.MemoryLimit{Bytes: 24 * gib, Known: true}, 12, 2850, 4},
		{sysmem.MemoryLimit{Bytes: 32 * gib, Known: true}, 16, 3100, 4},
		{sysmem.MemoryLimit{Bytes: 48 * gib, Known: true}, 18, 3600, 4},
		{sysmem.MemoryLimit{Bytes: 64 * gib, Known: true}, 18, 3600, 4},
		{sysmem.MemoryLimit{Bytes: math.MaxUint64, Known: true}, 18, 3600, 4},
		// Smooth high-core / high-RAM build-server scaling (>= 20 cores, zero 16->17GiB or 47->48GiB cliffs):
		{sysmem.MemoryLimit{Bytes: 16 * gib, Known: true}, 64, 2600, 4},
		{sysmem.MemoryLimit{Bytes: 17 * gib, Known: true}, 32, 2631, 4},
		{sysmem.MemoryLimit{Bytes: 20 * gib, Known: true}, 32, 3406, 5},
		{sysmem.MemoryLimit{Bytes: 24 * gib, Known: true}, 32, 4275, 6},
		{sysmem.MemoryLimit{Bytes: 32 * gib, Known: true}, 32, 6200, 8},
		{sysmem.MemoryLimit{Bytes: 48 * gib, Known: true}, 64, 9600, 12},
		{sysmem.MemoryLimit{Bytes: 64 * gib, Known: true}, 32, 7200, 8},
		{sysmem.MemoryLimit{Bytes: 64 * gib, Known: true}, 64, 9600, 16},
		{sysmem.MemoryLimit{Bytes: 128 * gib, Known: true}, 64, 9600, 16},
	}
	for _, tc := range cases {
		gotBudget, gotProg := computeProgramSchedulingLimits(tc.limit, tc.procs)
		if gotBudget != tc.wantBudget || gotProg != tc.wantMaxProg {
			t.Errorf("computeProgramSchedulingLimits(%+v, procs=%d) = (%d, %d), want (%d, %d)",
				tc.limit, tc.procs, gotBudget, gotProg, tc.wantBudget, tc.wantMaxProg)
		}
	}
	// Verify host burst cap aligns cleanly with deterministic 8-partition burst.
	if got := burstCapForHost(18, constrainedSoloExtraCheckerBudget); got != 0 {
		t.Fatalf("burstCapForHost(18, 4GiB) = %d, want 0", got)
	}
	if got := burstCapForHost(18, standardSoloExtraCheckerBudget); got != 0 {
		t.Fatalf("burstCapForHost(18, 8GiB) = %d, want 0", got)
	}
	if got := burstCapForHost(4, midSoloExtraCheckerBudget); got != 4 {
		t.Fatalf("burstCapForHost(4, 16GiB) = %d, want 4", got)
	}
	if got := burstCapForHost(18, midSoloExtraCheckerBudget); got != 8 {
		t.Fatalf("burstCapForHost(18, 16GiB) = %d, want 8", got)
	}
	if got := burstCapForHost(32, maxSoloExtraCheckerBudget); got != 8 {
		t.Fatalf("burstCapForHost(32, 64GiB) = %d, want 8", got)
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

func TestSoloExtraCheckerMemoryBudget(t *testing.T) {
	cases := []struct {
		limit sysmem.MemoryLimit
		want  int
	}{
		{sysmem.MemoryLimit{UnresolvedConstraint: true}, constrainedSoloExtraCheckerBudget},
		{sysmem.MemoryLimit{Bytes: 2 * gib, Known: true}, constrainedSoloExtraCheckerBudget},
		{sysmem.MemoryLimit{Bytes: 4 * gib, Known: true}, standardSoloExtraCheckerBudget},
		{sysmem.MemoryLimit{}, standardSoloExtraCheckerBudget},
		{sysmem.MemoryLimit{Bytes: 8 * gib, Known: true}, standardSoloExtraCheckerBudget},
		{sysmem.MemoryLimit{Bytes: 16 * gib, Known: true}, midSoloExtraCheckerBudget},
		{sysmem.MemoryLimit{Bytes: 32 * gib, Known: true}, midSoloExtraCheckerBudget + (maxSoloExtraCheckerBudget-midSoloExtraCheckerBudget)/2},
		{sysmem.MemoryLimit{Bytes: 48 * gib, Known: true}, maxSoloExtraCheckerBudget},
		{sysmem.MemoryLimit{Bytes: 64 * gib, Known: true}, maxSoloExtraCheckerBudget},
	}
	for _, tc := range cases {
		if got := soloExtraCheckerMemoryBudget(tc.limit); got != tc.want {
			t.Errorf("soloExtraCheckerMemoryBudget(%+v) = %d, want %d", tc.limit, got, tc.want)
		}
	}
}

func TestProgramAdmissionElasticClaimPreReserveAndPipelineYield(t *testing.T) {
	t.Run("pre-reserve-conversion-refund-and-idempotent-release", func(t *testing.T) {
		admission := newProgramAdmission(8, 4, 2600)
		admission.soloExtraMemBudget = 240
		r := admission.reserveLocked(1, 740, false) // 500 base + 240 pre-reserve
		r.splitReservedElasticMem(240)
		if r.memWeight != 500 || r.reservedElasticMem != 240 || admission.privateMemUsed != 740 {
			t.Fatalf("after split: memWeight=%d reserved=%d private=%d", r.memWeight, r.reservedElasticMem, admission.privateMemUsed)
		}

		// First claim consumes from reservedElasticMem with zero net privateMemUsed delta.
		c1, ok := r.claimElasticChecker(80, false)
		if !ok {
			t.Fatal("first claimElasticChecker unexpectedly denied")
		}
		if r.reservedElasticMem != 160 || r.elasticMem != 80 || r.elasticShards != 1 || admission.shards != 2 || admission.privateMemUsed != 740 {
			t.Fatalf("after claim1: reserved=%d elasticMem=%d elasticShards=%d shards=%d private=%d",
				r.reservedElasticMem, r.elasticMem, r.elasticShards, admission.shards, admission.privateMemUsed)
		}

		// Refund unused 160 pre-reserve after ramp-up.
		r.releaseReservedElasticMem()
		if r.reservedElasticMem != 0 || admission.privateMemUsed != 580 {
			t.Fatalf("after releaseReservedElasticMem: reserved=%d private=%d, want 0 and 580",
				r.reservedElasticMem, admission.privateMemUsed)
		}

		// Idempotent double-release must subtract once.
		c1.Release()
		c1.Release()
		if r.elasticMem != 0 || r.elasticShards != 0 || admission.shards != 1 || admission.privateMemUsed != 500 {
			t.Fatalf("after double release: elasticMem=%d elasticShards=%d shards=%d private=%d",
				r.elasticMem, r.elasticShards, admission.shards, admission.privateMemUsed)
		}

		// Claims after downgradeTypedAfterNative must be denied cleanly.
		r.downgradeTypedAfterNative(1, 0)
		if _, ok := r.claimElasticChecker(80, false); ok {
			t.Fatal("claimElasticChecker succeeded after downgradeTypedAfterNative")
		}
		r.close()
		if admission.shards != 0 || admission.privateMemUsed != 0 || admission.activeUnits != 0 || len(admission.activePrograms) != 0 {
			t.Fatalf("after close: shards=%d private=%d activeUnits=%d activePrograms=%d, want all 0",
				admission.shards, admission.privateMemUsed, admission.activeUnits, len(admission.activePrograms))
		}
	})

	t.Run("pipeline-bubble-yield-reserves-shards-for-fitting-pending-units", func(t *testing.T) {
		admission := newProgramAdmission(4, 4, 2600)
		r0 := admission.reserveTaskLocked(1, 4, 400, false)
		r1 := admission.reserveTaskLocked(1, 1, 400, false)
		defer r0.close()
		defer r1.close()

		// One pending unit fits in memory (800 + 400 <= 2600): must keep 1 shard open.
		admission.pending = []scheduledProgramTask{{index: 2, estimate: 1, weight: 400}}
		c3, ok := r0.claimElasticChecker(80, false)
		if !ok {
			t.Fatal("expected shard 3 to be granted while leaving shard 4 for pending unit")
		}
		if _, ok := r0.claimElasticChecker(80, false); ok {
			t.Fatal("shard 4 was grabbed by elastic helper despite a fitting pending unit")
		}
		c3.Release()

		// Oversized pending unit does NOT fit in memory: elastic helpers may use all 4 cores.
		admission.pending = []scheduledProgramTask{{index: 2, estimate: 1, weight: 2000}}
		cA, okA := r0.claimElasticChecker(80, false)
		cB, okB := r0.claimElasticChecker(80, false)
		if !okA || !okB || admission.shards != 4 {
			t.Fatalf("expected all 4 shards when pending unit cannot fit memory: okA=%v okB=%v shards=%d", okA, okB, admission.shards)
		}
		cA.Release()
		cB.Release()
	})

	t.Run("solo-headroom-unblocks-oversized-single-project-while-multi-enforces-budget", func(t *testing.T) {
		admission := newProgramAdmission(8, 4, 2600)
		admission.soloExtraMemBudget = midSoloExtraCheckerBudget // 480 (16 GiB host)
		r0 := admission.reserveTaskLocked(1, 4, 5000, false)     // exceeds 2600 memBudget alone

		var claims []program.ElasticHelperClaim
		for i := range 3 {
			c, ok := r0.claimElasticChecker(80, false)
			if !ok {
				t.Fatalf("solo oversized project denied helper %d within soloExtraMemBudget=480", i+1)
			}
			claims = append(claims, c)
		}
		// Verified solo adaptive burst uses the same RAM-scaled soloExtraMemBudget (480)
		// cleanly without an inverted standard-vs-burst cap cliff.
		burstClaim, ok := r0.claimElasticChecker(80, true)
		if !ok {
			t.Fatal("solo adaptive burst denied despite idle cores and soloExtraMemBudget=480")
		}
		// With a second active unit (activeUnits == 2), burst immediately yields and memBudget is strict.
		r1 := admission.reserveTaskLocked(1, 4, 100, false)
		if !burstClaim.TryYield() {
			t.Fatal("burst helper did not cooperatively yield when a second active unit arrived")
		}
		if _, ok := r0.claimElasticChecker(80, false); ok {
			t.Fatal("multi-unit run bypassed strict memBudget via soloExtraMemBudget")
		}
		for _, c := range claims {
			c.Release()
		}
		r1.close()
		r0.close()
		if admission.shards != 0 || admission.privateMemUsed != 0 {
			t.Fatalf("non-zero state after close: shards=%d private=%d", admission.shards, admission.privateMemUsed)
		}
	})

	t.Run("cross-program-fair-share-prevents-monopolization-and-rebalances", func(t *testing.T) {
		admission := newProgramAdmission(8, 4, 3600)
		small := admission.reserveTaskLocked(1, 4, 300, false)
		big := admission.reserveTaskLocked(1, 4, 1000, false)
		peer := admission.reserveTaskLocked(1, 4, 500, false)
		tiny := admission.reserveTaskLocked(1, 1, 200, false) // wants only 1 shard!
		defer small.close()
		defer big.close()
		defer peer.close()
		defer tiny.close()

		// 8 cores / 4 programs => fairShare = 2.
		// big & peer each reserve 1 under-share shard (2 total); tiny reserves 0.
		// small starts at 1, can grow to 2 (its fair share) and 3 (borrowing tiny's spare),
		// and MUST be denied 4 so big and peer each retain their 2-shard fair share.
		c1, ok1 := small.claimElasticChecker(80, false)
		c2, ok2 := small.claimElasticChecker(80, false)
		if !ok1 || !ok2 {
			t.Fatalf("expected small to reach 3 shards (fairShare=2 + tiny's spare), got ok1=%v ok2=%v", ok1, ok2)
		}
		if _, ok3 := small.claimElasticChecker(80, false); ok3 {
			t.Fatal("small monopolized 4th shard, starving big/peer below fairShare=2")
		}
		// Now tiny scales up its demand to 4 (or a new heavy unit arrives):
		// small (at 3 > fairShare=2) must cooperatively yield EXACTLY ONE helper without stampeding.
		tiny.setMaxWantedShards(4)
		if !c2.TryYield() {
			t.Fatal("small helper above fairShare did not yield when siblings needed fair share")
		}
		if c1.TryYield() {
			t.Fatal("second small helper stampeded after pressure was already resolved")
		}
		if small.totalShardsLocked() != 2 || admission.shards != 5 {
			t.Fatalf("after fair-share yield: smallShards=%d totalShards=%d, want 2 and 5",
				small.totalShardsLocked(), admission.shards)
		}
		c1.Release()
	})

	t.Run("cooperative-yield-no-stampede-single-helper-retires", func(t *testing.T) {
		admission := newProgramAdmission(4, 4, 2600)
		r0 := admission.reserveTaskLocked(1, 4, 400, false)
		defer r0.close()

		c1, ok1 := r0.claimElasticChecker(80, false)
		c2, ok2 := r0.claimElasticChecker(80, false)
		c3, ok3 := r0.claimElasticChecker(80, false)
		if !ok1 || !ok2 || !ok3 || admission.shards != 4 {
			t.Fatalf("setup failed: ok=(%v,%v,%v) shards=%d", ok1, ok2, ok3, admission.shards)
		}
		// A fitting pending unit appears (needs 1 shard => 4 + 1 > 4).
		admission.pending = []scheduledProgramTask{{index: 1, estimate: 1, weight: 400}}
		yielded := 0
		for _, c := range []program.ElasticHelperClaim{c1, c2, c3} {
			if c.TryYield() {
				yielded++
			}
		}
		if yielded != 1 || admission.shards != 3 {
			t.Fatalf("expected exactly 1 helper to yield (no stampede), got yielded=%d shards=%d", yielded, admission.shards)
		}
		c1.Release()
		c2.Release()
		c3.Release()
	})

	t.Run("draining-elastic-and-shrinking-static-units-reserve-zero-phantom-shards", func(t *testing.T) {
		admission := newProgramAdmission(6, 4, 3600)
		active := admission.reserveTaskLocked(1, 4, 300, false)
		draining := admission.reserveTaskLocked(1, 4, 300, false)
		staticUnit := admission.reserveTaskLocked(4, 4, 300, false)
		defer active.close()
		defer draining.close()
		defer staticUnit.close()

		// Static unit snaps to 2 shards then completes both: maxWantedShards must track 2 -> 1 -> 0.
		staticUnit.ready(2)
		staticUnit.done()
		staticUnit.done()
		if staticUnit.maxWantedShards != 0 {
			t.Fatalf("finished static unit retained maxWantedShards=%d, want 0", staticUnit.maxWantedShards)
		}

		// Elastic sibling finishes primary while 1 helper is still draining:
		// markPrimaryDone() zeroes maxWantedShards so active sibling sees 0 under-share reserve.
		drainHelper, ok := draining.claimElasticChecker(80, false)
		if !ok {
			t.Fatal("setup: draining unit failed to claim helper")
		}
		draining.markPrimaryDone()
		draining.done()
		if draining.maxWantedShards != 0 {
			t.Fatalf("draining elastic unit retained maxWantedShards=%d, want 0", draining.maxWantedShards)
		}
		fs := admission.fairShareReserveLocked(active, 0, false)
		if fs.otherReserve != 0 {
			t.Fatalf("fairShareReserveLocked.otherReserve = %d with only finished static & draining elastic siblings, want 0", fs.otherReserve)
		}

		// Active unit should freely claim remaining idle cores without phantom blocking.
		c1, ok1 := active.claimElasticChecker(80, false)
		c2, ok2 := active.claimElasticChecker(80, false)
		c3, ok3 := active.claimElasticChecker(80, false)
		if !ok1 || !ok2 || !ok3 {
			t.Fatalf("active unit blocked by phantom shards: ok=(%v,%v,%v)", ok1, ok2, ok3)
		}
		c1.Release()
		c2.Release()
		c3.Release()
		drainHelper.Release()
	})

	t.Run("multi-unit-over-budget-denies-pre-reserved-claim-instead-of-spawn-then-yield", func(t *testing.T) {
		admission := newProgramAdmission(8, 4, 2000)
		r0 := admission.reserveTaskLocked(1, 4, 1000, false)
		r0.splitReservedElasticMem(240)
		r1 := admission.reserveTaskLocked(1, 4, 1000, false)
		defer r0.close()
		defer r1.close()

		// Sibling finishes build and reconciles upward past memBudget (total = 2400 > 2000).
		r1.finishBuild(1400)
		if admission.memUsedLocked() <= admission.memBudget {
			t.Fatalf("setup precondition failed: memUsed=%d <= memBudget=%d", admission.memUsedLocked(), admission.memBudget)
		}
		if _, ok := r0.claimElasticChecker(80, false); ok {
			t.Fatal("multi-unit over-budget reservation granted pre-reserved helper that would immediately yield")
		}
		// Refunding unused pre-reserve drops total pressure cleanly.
		r0.releaseReservedElasticMem()
		if r0.reservedElasticMem != 0 {
			t.Fatalf("expected reservedElasticMem=0 after release, got %d", r0.reservedElasticMem)
		}
	})

	t.Run("constrained-host-never-expands-burst-cap-above-constrained-solo-budget", func(t *testing.T) {
		admission := newProgramAdmission(8, 2, constrainedProgramMemoryBudget)
		admission.soloExtraMemBudget = constrainedSoloExtraCheckerBudget // 160 (4 GiB host)
		r := admission.reserveTaskLocked(1, 4, 2000, false)
		defer r.close()

		c1, ok1 := r.claimElasticChecker(80, false)
		c2, ok2 := r.claimElasticChecker(80, false)
		if !ok1 || !ok2 {
			t.Fatalf("expected 2 helpers within constrainedSoloExtraCheckerBudget=160, got ok=(%v,%v)", ok1, ok2)
		}
		if _, ok := r.claimElasticChecker(80, true); ok {
			t.Fatal("constrained host expanded solo burst budget above constrainedSoloExtraCheckerBudget")
		}
		c1.Release()
		c2.Release()

		// Even if reservedElasticMem was pre-split to 240 on an oversized solo unit,
		// constrained soloExtraMemBudget=160 still caps extra checkers at 160.
		r.splitReservedElasticMem(240)
		rc1, rok1 := r.claimElasticChecker(80, false)
		rc2, rok2 := r.claimElasticChecker(80, false)
		if !rok1 || !rok2 {
			t.Fatalf("expected 2 pre-reserved helpers within 160, got ok=(%v,%v)", rok1, rok2)
		}
		if _, ok := r.claimElasticChecker(80, false); ok {
			t.Fatal("oversized solo constrained unit bypassed soloExtraMemBudget=160 via pre-reserve")
		}
		rc1.Release()
		rc2.Release()

		solo := newSoloElasticLimiter(8, constrainedSoloExtraCheckerBudget, sysmem.MemoryLimit{Bytes: 4 * gib, Known: true})
		s1, sok1 := solo.tryClaim(80, false)
		s2, sok2 := solo.tryClaim(80, false)
		if !sok1 || !sok2 {
			t.Fatalf("solo constrained setup failed: ok=(%v,%v)", sok1, sok2)
		}
		if _, ok := solo.tryClaim(80, true); ok {
			t.Fatal("soloElasticLimiter expanded burst budget on constrained 4 GiB host")
		}
		s1.Release()
		s2.Release()
	})

	t.Run("work-weighted-minimax-fair-share-optimizes-completion-and-resists-ping-pong", func(t *testing.T) {
		admission := newProgramAdmission(8, 4, 3600)
		heavy := admission.reserveTaskWithWorkLocked(1, 4, 400, 4_400_000, false)
		med := admission.reserveTaskWithWorkLocked(1, 4, 400, 640_000, false)
		small := admission.reserveTaskWithWorkLocked(1, 4, 400, 480_000, false)
		tiny := admission.reserveTaskWithWorkLocked(1, 4, 400, 140_000, false)
		defer heavy.close()
		defer med.close()
		defer small.close()
		defer tiny.close()

		// Highest-averages minimax shares on 8 cores: heavy=4, med=2, small=1, tiny=1.
		heavyShare := admission.fairShareReserveLocked(heavy, 0, false).targetShare
		medShare := admission.fairShareReserveLocked(med, 0, false).targetShare
		smallShare := admission.fairShareReserveLocked(small, 0, false).targetShare
		tinyShare := admission.fairShareReserveLocked(tiny, 0, false).targetShare
		if heavyShare != 4 || medShare != 2 || smallShare != 1 || tinyShare != 1 {
			t.Fatalf("minimax shares = (%d,%d,%d,%d), want (4,2,1,1)",
				heavyShare, medShare, smallShare, tinyShare)
		}

		// Heavy critical-path Program can immediately claim all 3 helpers (4 shards),
		// while tiny cannot steal med's 2nd shard.
		hc1, ok1 := heavy.claimElasticChecker(80, false)
		hc2, ok2 := heavy.claimElasticChecker(80, false)
		hc3, ok3 := heavy.claimElasticChecker(80, false)
		if !ok1 || !ok2 || !ok3 {
			t.Fatalf("heavy critical-path Program denied its 4-shard share: (%v,%v,%v)", ok1, ok2, ok3)
		}
		if _, ok := tiny.claimElasticChecker(80, false); ok {
			t.Fatal("tiny sibling stole med's fair-share shard")
		}
		mc1, mok := med.claimElasticChecker(80, false)
		if !mok || admission.shards != 8 {
			t.Fatalf("med denied its 2nd shard: ok=%v shards=%d", mok, admission.shards)
		}

		// When heavy finishes 98% of its work and med becomes the heaviest remaining
		// critical path, heavy's helpers cooperatively yield down to its new share.
		heavy.setRemainingWork(100_000)
		med.setRemainingWork(3_000_000)
		if !hc3.TryYield() {
			t.Fatal("drained heavy helper did not cooperatively yield after remainingWork dropped below med")
		}
		if !hc2.TryYield() {
			t.Fatal("second drained heavy helper did not yield down to fair share")
		}
		// Overflow safety with math.MaxInt64 remainingWork.
		med.setRemainingWork(math.MaxInt64)
		if share := admission.fairShareReserveLocked(med, 0, false).targetShare; share != 4 {
			t.Fatalf("MaxInt64 remainingWork fair share = %d, want 4", share)
		}
		hc1.Release()
		mc1.Release()

		// Verify highest-averages eliminates rounding discontinuity on near-equal workloads:
		// 1) [99_999, 100_000] on 4 cores -> [2, 2] (not [1, 3]).
		adm4 := newProgramAdmission(4, 4, 3600)
		a0 := adm4.reserveTaskWithWorkLocked(1, 4, 300, 99_999, false)
		a1 := adm4.reserveTaskWithWorkLocked(1, 4, 300, 100_000, false)
		if s0, s1 := adm4.fairShareReserveLocked(a0, 0, false).targetShare, adm4.fairShareReserveLocked(a1, 0, false).targetShare; s0 != 2 || s1 != 2 {
			t.Fatalf("[99_999, 100_000] on 4c = (%d,%d), want (2,2)", s0, s1)
		}
		a0.close()
		a1.close()

		// 2) [375_000, 400_000] on 6 cores -> [3, 3] (not [2, 4]).
		adm6 := newProgramAdmission(6, 4, 3600)
		b0 := adm6.reserveTaskWithWorkLocked(1, 4, 300, 375_000, false)
		b1 := adm6.reserveTaskWithWorkLocked(1, 4, 300, 400_000, false)
		if s0, s1 := adm6.fairShareReserveLocked(b0, 0, false).targetShare, adm6.fairShareReserveLocked(b1, 0, false).targetShare; s0 != 3 || s1 != 3 {
			t.Fatalf("[375k, 400k] on 6c = (%d,%d), want (3,3)", s0, s1)
		}
		b0.close()
		b1.close()

		// 3) [1000, 600, 600] on 6 cores -> [2, 2, 2] (minimax completion = 500, not [4, 1, 1]).
		adm6b := newProgramAdmission(6, 4, 3600)
		m0 := adm6b.reserveTaskWithWorkLocked(1, 4, 300, 1000, false)
		m1 := adm6b.reserveTaskWithWorkLocked(1, 4, 300, 600, false)
		m2 := adm6b.reserveTaskWithWorkLocked(1, 4, 300, 600, false)
		if s0, s1, s2 := adm6b.fairShareReserveLocked(m0, 0, false).targetShare, adm6b.fairShareReserveLocked(m1, 0, false).targetShare, adm6b.fairShareReserveLocked(m2, 0, false).targetShare; s0 != 2 || s1 != 2 || s2 != 2 {
			t.Fatalf("[1000, 600, 600] on 6c = (%d,%d,%d), want (2,2,2)", s0, s1, s2)
		}
		m0.close()
		m1.close()
		m2.close()

		// 4) Warm-checker hysteresis: [3, 3, 2] on 8c with small 6% work drift does NOT
		// evict a warm checker (p2 already has 2 shards, imbalance < 1.5x).
		adm8 := newProgramAdmission(8, 4, 3600)
		w0 := adm8.reserveTaskWithWorkLocked(1, 4, 300, 100_000, false)
		w1 := adm8.reserveTaskWithWorkLocked(1, 4, 300, 100_000, false)
		w2 := adm8.reserveTaskWithWorkLocked(1, 4, 300, 100_000, false)
		defer w0.close()
		defer w1.close()
		defer w2.close()
		wc0a, _ := w0.claimElasticChecker(80, false)
		wc0b, _ := w0.claimElasticChecker(80, false)
		wc1a, _ := w1.claimElasticChecker(80, false)
		wc1b, _ := w1.claimElasticChecker(80, false)
		wc2a, _ := w2.claimElasticChecker(80, false)
		w0.setRemainingWork(94_000) // slight 6% dip shifts minimax share to [2, 3, 3]
		if wc0b.TryYield() {
			t.Fatal("warm helper ping-ponged on minor 6% work fluctuation despite hysteresis")
		}
		wc0a.Release()
		wc0b.Release()
		wc1a.Release()
		wc1b.Release()
		wc2a.Release()

		// 5) Detached plugin tails (unshared shards) reduce avail accurately:
		// 6 cores, 2 plugin tails (2 unshared shards) -> avail=4 -> [2, 2], so P1 (at 3) yields to P2 (at 1).
		admTail := newProgramAdmission(6, 4, 3600)
		tail1 := admTail.reserveTaskLocked(1, 1, 200, false)
		tail2 := admTail.reserveTaskLocked(1, 1, 200, false)
		tail1.downgradeAfterNative(1, 100)
		tail2.downgradeAfterNative(1, 100)
		p1 := admTail.reserveTaskWithWorkLocked(1, 4, 300, 100_000, false)
		p2 := admTail.reserveTaskWithWorkLocked(1, 4, 300, 100_000, false)
		defer tail1.close()
		defer tail2.close()
		defer p1.close()
		defer p2.close()
		// Pretend p1 grabbed 2 helpers before p2 wanted them (shards=6: 2 tails + 3 p1 + 1 p2).
		p2.setMaxWantedShards(1)
		p1a, ok1a := p1.claimElasticChecker(80, false)
		p1b, ok1b := p1.claimElasticChecker(80, false)
		if !ok1a || !ok1b {
			t.Fatalf("detached tail setup failed: (%v,%v)", ok1a, ok1b)
		}
		p2.setMaxWantedShards(4)
		if !p1b.TryYield() {
			t.Fatal("p1 did not rebalance 3:1 -> 2:2 when detached plugin tails occupied 2 of 6 cores")
		}
		p1a.Release()
	})

	t.Run("cpu-fair-share-yield-does-not-trigger-memory-hysteresis-for-sibling-handoff", func(t *testing.T) {
		prevClock := heapClockNow
		t.Cleanup(func() { heapClockNow = prevClock })
		now := time.Unix(1_700_000_000, 0)
		heapClockNow = func() time.Time { return now }

		// memBudget = 2000, memUsed = 1920 (96% > 90%, healthy with 80 spare).
		// P0 yields a helper purely for CPU fair share -> P1 MUST immediately claim that shard.
		admission := newProgramAdmission(4, 4, 2000)
		p0 := admission.reserveTaskWithWorkLocked(1, 4, 920, 100_000, false)
		p1 := admission.reserveTaskWithWorkLocked(1, 1, 920, 100_000, false)
		defer p0.close()
		defer p1.close()

		c0a, ok0a := p0.claimElasticChecker(40, false)
		c0b, ok0b := p0.claimElasticChecker(40, false)
		if !ok0a || !ok0b {
			t.Fatalf("setup failed: (%v,%v)", ok0a, ok0b)
		}
		p1.setMaxWantedShards(4)
		if !c0b.TryYield() {
			t.Fatal("p0 did not yield for CPU fair share")
		}
		// Total memUsed = 920 + 920 + 40 = 1880; 1880 + 40 = 1920 <= 2000 (but > 90% = 1800).
		// Because p0's yield was CPU-only (not memory), p1 must NOT be blocked by 90% memory hysteresis.
		c1, ok1 := p1.claimElasticChecker(40, false)
		if !ok1 {
			t.Fatal("CPU fair-share yield falsely triggered 90% memory hysteresis, stalling sibling handoff")
		}
		c1.Release()
		c0a.Release()
	})

	t.Run("work-conserving-solo-burst-when-pending-cannot-fit-and-yields-when-fitting", func(t *testing.T) {
		admission := newProgramAdmission(8, 4, 3600)
		admission.soloExtraMemBudget = standardSoloExtraCheckerBudget
		solo := admission.reserveTaskLocked(1, 4, 2200, false)
		defer solo.close()

		// Pending unit weighs 2000 (2200 + 2000 > 3600): pendingShardReserveLocked == 0.
		// Solo heavyweight may burst onto idle cores instead of stalling.
		admission.pending = []scheduledProgramTask{{index: 1, estimate: 1, weight: 2000}}
		burstClaim, ok := solo.claimElasticChecker(80, true)
		if !ok {
			t.Fatal("solo heavyweight denied burst despite pending unit unable to fit in memBudget")
		}
		if burstClaim.TryYield() {
			t.Fatal("solo burst yielded while pending unit still cannot fit")
		}

		// Once a fitting pending unit (weight=400) is queued, burst yields immediately.
		admission.pending = []scheduledProgramTask{{index: 1, estimate: 1, weight: 400}}
		if !burstClaim.TryYield() {
			t.Fatal("solo burst did not yield immediately when a fitting pending unit arrived")
		}
		if _, ok := solo.claimElasticChecker(80, true); ok {
			t.Fatal("solo burst allowed while a fitting pending unit is queued")
		}
	})

	t.Run("post-yield-admission-memory-hysteresis-prevents-reclaim-thrash", func(t *testing.T) {
		prevClock := heapClockNow
		t.Cleanup(func() { heapClockNow = prevClock })
		now := time.Unix(1_700_000_000, 0)
		heapClockNow = func() time.Time { return now }

		admission := newProgramAdmission(8, 4, 2000)
		r0 := admission.reserveTaskLocked(1, 4, 800, false)
		r1 := admission.reserveTaskLocked(1, 4, 800, false)
		defer r0.close()
		defer r1.close()

		c1, ok1 := r0.claimElasticChecker(80, false)
		if !ok1 {
			t.Fatal("setup: initial claim failed")
		}
		// Minor post-Acquire reconciliation over-budget within the 100%-110%
		// hysteresis band (2080 <= 2200) must NOT thrash a warm helper.
		r1.finishBuild(1200)
		if c1.TryYield() {
			t.Fatal("warm helper yielded inside 100%-110% memory hysteresis band")
		}
		// Substantial over-budget past 110% of memBudget (2280 > 2200) -> c1 yields.
		r1.finishBuild(1400)
		if !c1.TryYield() {
			t.Fatal("expected helper to yield once multi-unit memory exceeded 110% hysteresis ceiling")
		}
		// Drop r1 to 1020 so total memUsed = 1820 (<= 2000, but 1820 + 80 = 1900 > 90% of 2000 = 1800).
		// During cooldown, 90% hysteresis band blocks immediate re-spawn thrashing.
		r1.finishBuild(1020)
		if _, ok := r0.claimElasticChecker(80, false); ok {
			t.Fatal("re-claim bypassed 90% post-yield memory hysteresis band during cooldown")
		}
		// Advance clock past admissionYieldReclaimCooldown -> full 100% budget resumes.
		now = now.Add(admissionYieldReclaimCooldown + time.Millisecond)
		c2, ok2 := r0.claimElasticChecker(80, false)
		if !ok2 {
			t.Fatal("claim still blocked after post-yield hysteresis cooldown expired")
		}
		c2.Release()
	})

	t.Run("extra-checker-memory-weight-scales-smoothly-for-huge-graphs", func(t *testing.T) {
		if got := extraCheckerMemoryWeight(50); got != minExtraCheckerWeight {
			t.Fatalf("extraCheckerMemoryWeight(50) = %d, want %d", got, minExtraCheckerWeight)
		}
		if got := extraCheckerMemoryWeight(8000); got != maxExtraCheckerWeight {
			t.Fatalf("extraCheckerMemoryWeight(8000) = %d, want %d", got, maxExtraCheckerWeight)
		}
		if got := extraCheckerMemoryWeight(16000); got != 160 {
			t.Fatalf("extraCheckerMemoryWeight(16000) = %d, want 160", got)
		}
		if got := extraCheckerMemoryWeight(24000); got != hugeExtraCheckerWeight {
			t.Fatalf("extraCheckerMemoryWeight(24000) = %d, want %d", got, hugeExtraCheckerWeight)
		}
		if got := extraCheckerMemoryWeight(100000); got != hugeExtraCheckerWeight {
			t.Fatalf("extraCheckerMemoryWeight(100000) = %d, want %d", got, hugeExtraCheckerWeight)
		}
	})
}

func TestRuntimeHeapPressureFeedbackAndGCGatedYield(t *testing.T) {
	prevReader := readRuntimeHeap
	prevInterval := heapSampleInterval
	prevClock := heapClockNow
	t.Cleanup(func() {
		readRuntimeHeap = prevReader
		heapSampleInterval = prevInterval
		heapClockNow = prevClock
	})

	var currentSnap runtimeHeapSnapshot
	now := time.Unix(1_700_000_000, 0)
	readRuntimeHeap = func() runtimeHeapSnapshot { return currentSnap }
	heapSampleInterval = 0
	heapClockNow = func() time.Time { return now }

	// Verify GOMEMLIMIT threshold math (70% soft stop, 56% burst stop, 82% high yield, 92% emergency),
	// non-binding GOMEMLIMIT > container RAM fallback to host watermarks, UnresolvedConstraint clamp,
	// and uint64 overflow safety near math.MaxInt64.
	th := computeHeapPressureThresholds(sysmem.MemoryLimit{Bytes: 16 * gib, Known: true}, 10*gib)
	if th.softStopBytes != 7*gib || th.burstSoftStopBytes != pctOf(7*gib, 80) ||
		th.highYieldBytes != pctOf(10*gib, 82) || th.emergencyYieldBytes != pctOf(10*gib, 92) {
		t.Fatalf("unexpected GOMEMLIMIT thresholds: %+v", th)
	}
	// Container 4 GiB with inherited GOMEMLIMIT=8GiB MUST use host watermarks (55%/68%/80%) on 4 GiB.
	containerTh := computeHeapPressureThresholds(sysmem.MemoryLimit{Bytes: 4 * gib, Known: true}, 8*gib)
	if containerTh.softStopBytes != pctOf(4*gib, hostLimitSoftStopPct) ||
		containerTh.highYieldBytes != pctOf(4*gib, hostLimitHighYieldPct) ||
		containerTh.emergencyYieldBytes != pctOf(4*gib, hostLimitEmergencyYieldPct) {
		t.Fatalf("non-binding GOMEMLIMIT > container RAM misapplied GOMEMLIMIT pcts: %+v", containerTh)
	}
	// UnresolvedConstraint with 64 GiB host RAM MUST clamp ceiling to 4 GiB.
	unresolvedTh := computeHeapPressureThresholds(sysmem.MemoryLimit{Bytes: 64 * gib, Known: true, UnresolvedConstraint: true}, 0)
	if unresolvedTh.softStopBytes != pctOf(4*gib, hostLimitSoftStopPct) {
		t.Fatalf("UnresolvedConstraint did not clamp ceiling to 4 GiB: %+v", unresolvedTh)
	}
	bigCeiling := uint64(math.MaxInt64 - 1)
	bigTh := computeHeapPressureThresholds(sysmem.MemoryLimit{Bytes: bigCeiling, Known: true}, bigCeiling)
	if bigTh.burstSoftStopBytes == 0 ||
		bigTh.burstSoftStopBytes >= bigTh.softStopBytes ||
		bigTh.softStopBytes >= bigTh.highYieldBytes ||
		bigTh.highYieldBytes >= bigTh.emergencyYieldBytes ||
		bigTh.emergencyYieldBytes >= bigCeiling {
		t.Fatalf("uint64 overflow in computeHeapPressureThresholds(%d): %+v", bigCeiling, bigTh)
	}

	// Program admission with 10 GiB GOMEMLIMIT.
	admission := newProgramAdmission(8, 4, 3600)
	admission.soloExtraMemBudget = midSoloExtraCheckerBudget
	admission.heap.limit = sysmem.MemoryLimit{Bytes: 16 * gib, Known: true}
	r := admission.reserveTaskLocked(1, 4, 400, false)
	defer r.close()

	// Healthy heap (4 GiB live, 4 GiB inUse): both normal and burst claims allowed.
	currentSnap = runtimeHeapSnapshot{liveBytes: 4 * gib, inUseBytes: 4 * gib, goMemLimit: 10 * gib, gcCycles: 10}
	c1, ok1 := r.claimElasticChecker(80, false)
	c2, ok2 := r.claimElasticChecker(80, false)
	b1, bok1 := r.claimElasticChecker(80, true)
	b2, bok2 := r.claimElasticChecker(80, true)
	if !ok1 || !ok2 || !bok1 || !bok2 {
		t.Fatalf("expected claims under healthy heap, got ok=(%v,%v) burst=(%v,%v)", ok1, ok2, bok1, bok2)
	}
	// At 6 GiB (>= 5.6 GiB burst stop, < 7 GiB soft stop): new burst claims blocked,
	// existing burst helpers MUST NOT yield (14% hysteresis band prevents sawtooth oscillation),
	// and standard claims remain allowed.
	currentSnap.liveBytes = 6 * gib
	currentSnap.inUseBytes = 6*gib + 900*(1<<20) // sawtooth inUse near 6.9 GiB (< 7 GiB live)
	if _, ok := r.claimElasticChecker(80, true); ok {
		t.Fatal("burst claim allowed above burst soft stop watermark")
	}
	if b1.TryYield() || b2.TryYield() {
		t.Fatal("burst helper yielded inside 56%-70% hysteresis band")
	}
	c3, ok3 := r.claimElasticChecker(80, false)
	if !ok3 {
		t.Fatal("standard claim denied below 70% soft stop watermark")
	}
	// At 7.1 GiB live (>= 70% soft stop, < 82% high yield, GC cycle 10):
	// new standard claims blocked, standard helpers do NOT yield, and EXACTLY ONE
	// burst helper yields in cycle 10 (GC-cycle anti-stampede).
	currentSnap.liveBytes = 7*gib + 100*(1<<20)
	currentSnap.inUseBytes = currentSnap.liveBytes
	if _, ok := r.claimElasticChecker(80, false); ok {
		t.Fatal("standard claim allowed above 70% soft stop watermark")
	}
	if c1.TryYield() || c2.TryYield() || c3.TryYield() {
		t.Fatal("standard helper yielded below 82% high yield watermark")
	}
	if !b2.TryYield() {
		t.Fatal("expected 1st burst helper to yield at 71% live heap")
	}
	if b1.TryYield() {
		t.Fatal("2nd burst helper stampeded in the same GC cycle 10")
	}
	// Next GC cycle (cycle 11) with live heap still 7.1 GiB: 2nd burst helper yields cleanly.
	currentSnap.gcCycles = 11
	if !b1.TryYield() {
		t.Fatal("expected 2nd burst helper to yield in GC cycle 11")
	}

	// At 8.5 GiB (>= 82% high yield, GC cycle 12): EXACTLY ONE standard helper yields per GC cycle.
	currentSnap.gcCycles = 12
	currentSnap.liveBytes = 8*gib + 512*(1<<20)
	currentSnap.inUseBytes = currentSnap.liveBytes
	if !c3.TryYield() {
		t.Fatal("expected 1st standard helper to yield at 85% live heap")
	}
	if c2.TryYield() || c1.TryYield() {
		t.Fatal("second helper yielded in the same GC cycle (GC-cycle anti-stampede violated)")
	}
	// Next GC cycle (cycle 13) with live heap still 8.5 GiB: a 2nd helper yields cleanly.
	currentSnap.gcCycles = 13
	if !c2.TryYield() {
		t.Fatal("expected 2nd helper to yield after next GC cycle remained >= 82%")
	}
	if c1.TryYield() {
		t.Fatal("3rd helper yielded in same GC cycle 13")
	}
	c1.Release()

	// Verify soloElasticLimiter applies the exact same hysteresis & GC-gated yield loop.
	solo := newSoloElasticLimiter(8, midSoloExtraCheckerBudget, sysmem.MemoryLimit{Bytes: 16 * gib, Known: true})
	currentSnap = runtimeHeapSnapshot{liveBytes: 4 * gib, inUseBytes: 4 * gib, goMemLimit: 10 * gib, gcCycles: 20}
	sc1, sok1 := solo.tryClaim(80, false)
	sb1, sbok1 := solo.tryClaim(80, true)
	sb2, sbok2 := solo.tryClaim(80, true)
	if !sok1 || !sbok1 || !sbok2 {
		t.Fatalf("soloElasticLimiter denied claim under healthy heap: (%v,%v,%v)", sok1, sbok1, sbok2)
	}
	// Inside 56%-70% band: new burst claim denied, existing burst helpers stay alive.
	currentSnap = runtimeHeapSnapshot{liveBytes: 6 * gib, inUseBytes: 6 * gib, goMemLimit: 10 * gib, gcCycles: 20}
	if _, ok := solo.tryClaim(80, true); ok {
		t.Fatal("soloElasticLimiter allowed burst claim above 56% burst stop watermark")
	}
	if sb1.TryYield() || sb2.TryYield() {
		t.Fatal("soloElasticLimiter burst helper yielded inside 56%-70% hysteresis band")
	}
	// At 71% live heap: 1 burst helper yields per GC cycle (no stampede), standard helper stays alive.
	currentSnap = runtimeHeapSnapshot{liveBytes: 7*gib + 100*(1<<20), inUseBytes: 7*gib + 100*(1<<20), goMemLimit: 10 * gib, gcCycles: 21}
	if sc1.TryYield() {
		t.Fatal("soloElasticLimiter standard helper yielded below 82% live heap")
	}
	if !sb2.TryYield() {
		t.Fatal("soloElasticLimiter 1st burst helper did not yield at 71% live heap")
	}
	if sb1.TryYield() {
		t.Fatal("soloElasticLimiter 2nd burst helper stampeded in same GC cycle 21")
	}
	sb1.Release()
	// At 85% live heap in GC cycle 22: standard helper yields.
	currentSnap = runtimeHeapSnapshot{liveBytes: 8*gib + 512*(1<<20), inUseBytes: 8*gib + 512*(1<<20), goMemLimit: 10 * gib, gcCycles: 22}
	if _, ok := solo.tryClaim(80, false); ok {
		t.Fatal("soloElasticLimiter allowed claim above soft stop watermark")
	}
	if !sc1.TryYield() {
		t.Fatal("soloElasticLimiter helper did not yield above 82% live heap")
	}
	sc1.Release()

	// Verify two-level Program admission heap gating:
	// 1) When activeUnits == 0, even 95% live heap admits the first Program (no deadlock).
	// 2) While Program 0 is active and live heap >= 70% GOMEMLIMIT, Program 1 waits.
	// 3) As soon as GC drops live heap < 70%, acquireNext wakes and admits Program 1
	//    without requiring Program 0 to exit first.
	var atomicSnap atomic.Pointer[runtimeHeapSnapshot]
	setSnap := func(s runtimeHeapSnapshot) {
		copied := s
		atomicSnap.Store(&copied)
	}
	readRuntimeHeap = func() runtimeHeapSnapshot { return *atomicSnap.Load() }
	// Verify non-sawtooth blocksProgramAdmissionLocked semantics in isolation:
	// transient pre-GC inUseBytes at 85% (< 92% emergency) with healthy liveBytes
	// (50%) must NOT stall admitting a second Program; emergency inUseBytes (>= 92%)
	// MUST block.
	hc := heapController{limit: sysmem.MemoryLimit{Bytes: 16 * gib, Known: true}}
	setSnap(runtimeHeapSnapshot{liveBytes: 5 * gib, inUseBytes: 8*gib + 512*(1<<20), goMemLimit: 10 * gib, gcCycles: 29})
	if hc.blocksProgramAdmissionLocked() {
		t.Fatal("transient 85% inUseBytes with 50% liveBytes falsely blocked Program admission")
	}
	setSnap(runtimeHeapSnapshot{liveBytes: 5 * gib, inUseBytes: 9*gib + 512*(1<<20), goMemLimit: 10 * gib, gcCycles: 29})
	hc.hasSample = false
	if !hc.blocksProgramAdmissionLocked() {
		t.Fatal("emergency 95% inUseBytes failed to block Program admission")
	}

	setSnap(runtimeHeapSnapshot{liveBytes: 9*gib + 512*(1<<20), inUseBytes: 9*gib + 512*(1<<20), goMemLimit: 10 * gib, gcCycles: 30})

	p0Entered := make(chan struct{})
	p1Entered := make(chan struct{}, 1)
	releaseP0 := make(chan struct{})
	unblockP0 := sync.OnceFunc(func() { close(releaseP0) })
	finished := make(chan struct{})
	t.Cleanup(func() {
		unblockP0()
		joinProgramAdmissionTestWorker(t, finished)
	})

	gateAdmission := newProgramAdmission(8, 4, 3600)
	gateAdmission.heap.limit = sysmem.MemoryLimit{Bytes: 16 * gib, Known: true}
	go func() {
		defer close(finished)
		gateAdmission.run([]int{1, 1}, []int{400, 400}, func(index int, _ *programReservation) {
			if index == 0 {
				close(p0Entered)
				<-releaseP0
				return
			}
			p1Entered <- struct{}{}
		})
	}()

	select {
	case <-p0Entered:
	case <-time.After(5 * time.Second):
		t.Fatal("first Program deadlocked under 95% live heap when activeUnits == 0")
	}
	select {
	case <-p1Entered:
		t.Fatal("second Program bypassed 70% live heap admission gate")
	case <-time.After(60 * time.Millisecond):
	}
	// Simulate GC reclaiming live heap below 70%: Program 1 must wake while Program 0 still runs.
	setSnap(runtimeHeapSnapshot{liveBytes: 5 * gib, inUseBytes: 5 * gib, goMemLimit: 10 * gib, gcCycles: 31})
	select {
	case <-p1Entered:
	case <-time.After(5 * time.Second):
		t.Fatal("second Program did not wake after GC reduced live heap below 70% while Program 0 was active")
	}
	unblockP0()
	joinProgramAdmissionTestWorker(t, finished)
}

func TestElasticPipelineConstrainedFourCoreAdmitsFourConcurrentPrograms(t *testing.T) {
	pinStandardTestMemoryBudget(t)
	prevProcs := runtime.GOMAXPROCS(4)
	t.Cleanup(func() { runtime.GOMAXPROCS(prevProcs) })

	fourActive := make(chan struct{})
	markFour := sync.OnceFunc(func() { close(fourActive) })
	releaseAll := make(chan struct{})
	unblockAll := sync.OnceFunc(func() { close(releaseAll) })
	finished := make(chan struct{})
	t.Cleanup(func() {
		unblockAll()
		joinProgramAdmissionTestWorker(t, finished)
	})

	var active, peak atomic.Int32
	loads := make([]GenerationLoad, 4)
	for i := range loads {
		idx := i
		loads[i] = GenerationLoad{
			TargetCount:     1,
			RootFileCount:   20,
			CheckerCount:    4,
			ElasticCheckers: true,
			Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
				root := fmt.Sprintf("/elastic-4c-prog-%d", idx)
				file := tspath.ResolvePath(root, "index.ts")
				fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
					file: fmt.Sprintf("export const v%d: number = %d;\n", idx, idx),
				})
				host := hostfs.CreateCompilerHost(root, fsys)
				cfg := testLinterParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue}, []string{file}, host)
				cp, err := hostfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
					false,
					cfg,
					host,
					false,
					program.NewReclaimableCheckerPoolFactory(1, []string{file}),
				)
				if err != nil {
					return Generation{}, nil, err
				}
				return Generation{
					Native: NativeGeneration{
						Programs:         wrapTestPrograms(cp),
						TargetsByProgram: [][]string{{file}},
						RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
							return []rule.ConfiguredRule{{
								Name:             "native/hold-elastic",
								RequiresTypeInfo: true,
								Run: func(rule.RuleContext) rule.RuleListeners {
									cur := active.Add(1)
									updateProgramAdmissionPeak(&peak, cur)
									if cur == 4 {
										markFour()
									}
									<-releaseAll
									active.Add(-1)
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
	case <-fourActive:
	case <-time.After(5 * time.Second):
		t.Fatalf("expected 4 elastic Programs to run concurrently on 4 cores, peak=%d", peak.Load())
	}
	unblockAll()
	if err := <-done; err != nil {
		t.Fatalf("RunPipeline: %v", err)
	}
	if got := peak.Load(); got != 4 {
		t.Fatalf("peak concurrent elastic Programs on 4 cores = %d, want 4", got)
	}
}

func TestElasticMixedTypedAndPlainWithUMDDefaultLibNoDeadlock(t *testing.T) {
	prevProcs := runtime.GOMAXPROCS(4)
	t.Cleanup(func() { runtime.GOMAXPROCS(prevProcs) })

	root := "/elastic-umd-mixed-test"
	libFile := tspath.ResolvePath(bundled.LibPath().AsString(), "lib.d.ts")
	overlay := map[string]string{
		libFile: "export interface UmdGlobalType { ok: boolean; }\nexport as namespace UmdGlobalType;\n",
	}
	names := make([]string, 0, 26)
	var body strings.Builder
	for line := range 20 {
		fmt.Fprintf(&body, "export function f_%d(a: number): number { return a + %d; }\n", line, line)
	}
	fileBody := body.String()
	for i := range 26 {
		name := tspath.ResolvePath(root, fmt.Sprintf("m_%02d.ts", i))
		overlay[name] = fileBody
		names = append(names, name)
	}
	fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), overlay)
	host := hostfs.CreateCompilerHost(root, fsys)
	cfg := testLinterParsedCommandLine(&core.CompilerOptions{
		Strict:               core.TSTrue,
		IsolatedDeclarations: core.TSTrue,
	}, names, host)
	cp, err := hostfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
		false,
		cfg,
		host,
		false,
		program.NewReclaimableCheckerPoolFactory(len(names), names),
	)
	if err != nil {
		t.Fatalf("CreateProgramFromParsedConfigLenientWithCheckerPool: %v", err)
	}
	prog := program.NewFromCompiler(cp)

	var linted atomic.Int32
	umdRule := rule.ConfiguredRule{
		Name: "native/umd-globals",
		Run: func(rc rule.RuleContext) rule.RuleListeners {
			_ = typeglobals.DefaultLibraryTypeGlobalsFor(prog, rc.TypeChecker)
			linted.Add(1)
			return nil
		},
	}
	rs := prepareRuleSet([]rule.ConfiguredRule{umdRule}, false)
	plan := programLintPlan{
		program: prog,
		files:   make([]lintFilePlan, len(names)),
	}
	for i, name := range names {
		plan.files[i] = lintFilePlan{
			file:           prog.GetSourceFile(name),
			rules:          rs,
			hasTypeChecker: i < len(names)-2, // mix typed and plain files on one Program
		}
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		runLintRulesInProgram(&plan, programRunOptions{
			elasticEnabled: true,
		}, normalizeDiagnosticConsumer(rule.DiagnosticConsumer{}))
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("mixed typed + plain elastic lint deadlocked on UMD default lib lookup")
	}
	if got := int(linted.Load()); got != len(names) {
		t.Fatalf("linted = %d, want %d", got, len(names))
	}
}

func TestElasticMultiProgramRunLinterInnerAdmission(t *testing.T) {
	pinStandardTestMemoryBudget(t)
	prevProcs := runtime.GOMAXPROCS(8)
	t.Cleanup(func() { runtime.GOMAXPROCS(prevProcs) })

	buildProg := func(tag string, count int) (*program.Program, []string) {
		root := "/elastic-inner-" + tag
		overlay := make(map[string]string, count)
		names := make([]string, 0, count)
		var body strings.Builder
		for line := range 20 {
			fmt.Fprintf(&body, "export function g_%d(x: number): number { return x + %d; }\n", line, line)
		}
		fileBody := body.String()
		for i := range count {
			name := tspath.ResolvePath(root, fmt.Sprintf("f_%02d.ts", i))
			overlay[name] = fileBody
			names = append(names, name)
		}
		fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), overlay)
		host := hostfs.CreateCompilerHost(root, fsys)
		cfg := testLinterParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue}, names, host)
		cp, err := hostfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
			false,
			cfg,
			host,
			false,
			program.NewReclaimableCheckerPoolFactory(len(names), names),
		)
		if err != nil {
			t.Fatalf("CreateProgramFromParsedConfigLenientWithCheckerPool(%s): %v", tag, err)
		}
		return program.NewFromCompiler(cp), names
	}

	p1, names1 := buildProg("a", 32)
	p2, names2 := buildProg("b", 32)
	var linted atomic.Int32
	plan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
		Programs:         []*program.Program{p1, p2},
		TargetsByProgram: [][]string{names1, names2},
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:             "native/inner-elastic",
				RequiresTypeInfo: true,
				Run: func(rc rule.RuleContext) rule.RuleListeners {
					if rc.TypeChecker == nil {
						t.Error("expected non-nil TypeChecker")
					}
					linted.Add(1)
					return nil
				},
			}}
		},
	})
	res, err := RunLinter(RunLinterOptions{LintPlan: plan})
	if err != nil {
		t.Fatalf("RunLinter: %v", err)
	}
	if int(linted.Load()) != len(names1)+len(names2) || int(res.LintedFileCount) != len(names1)+len(names2) {
		t.Fatalf("linted=%d res.LintedFileCount=%d, want %d", linted.Load(), res.LintedFileCount, len(names1)+len(names2))
	}
	if p1.ConfiguredCheckerCount() != 1 || p2.ConfiguredCheckerCount() != 1 {
		t.Fatalf("expected post-elastic 1-slot view on both programs, got (%d, %d)",
			p1.ConfiguredCheckerCount(), p2.ConfiguredCheckerCount())
	}
}

func TestElasticPipelineStopOnTargetSyntaxErrors(t *testing.T) {
	pinStandardTestMemoryBudget(t)
	prevProcs := runtime.GOMAXPROCS(4)
	t.Cleanup(func() { runtime.GOMAXPROCS(prevProcs) })

	var linted atomic.Int32
	loads := make([]GenerationLoad, 2)
	for i := range loads {
		idx := i
		loads[i] = GenerationLoad{
			TargetCount:     24,
			RootFileCount:   24,
			CheckerCount:    4,
			ElasticCheckers: true,
			Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
				root := fmt.Sprintf("/elastic-syntax-gate-%d", idx)
				overlay := make(map[string]string, 24)
				names := make([]string, 0, 24)
				var body strings.Builder
				for line := range 20 {
					fmt.Fprintf(&body, "export function h_%d(x: number): number { return x + %d; }\n", line, line)
				}
				fileBody := body.String()
				for j := range 24 {
					name := tspath.ResolvePath(root, fmt.Sprintf("f_%02d.ts", j))
					overlay[name] = fileBody
					names = append(names, name)
				}
				fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), overlay)
				host := hostfs.CreateCompilerHost(root, fsys)
				cfg := testLinterParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue}, names, host)
				cp, err := hostfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
					false,
					cfg,
					host,
					false,
					program.NewReclaimableCheckerPoolFactory(len(names), names),
				)
				if err != nil {
					return Generation{}, nil, err
				}
				return Generation{
					Native: NativeGeneration{
						Programs:         wrapTestPrograms(cp),
						TargetsByProgram: [][]string{names},
						RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
							return []rule.ConfiguredRule{{
								Name:             "native/syntax-gate-elastic",
								RequiresTypeInfo: true,
								Run: func(rule.RuleContext) rule.RuleListeners {
									linted.Add(1)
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

	req := NewAutofixRequest(
		pipelinePlanProvider{plan: GenerationPlan{Loads: loads}},
		ObservationPolicy{
			ProgramExecution: ProgramPhases,
			Demand:           ArtifactDemand{Native: rule.EditDemandAutofix},
		},
		AutofixPolicy{StopOnTargetSyntaxErrors: true, maxRounds: 1},
		nil,
	)
	if _, err := RunPipeline(context.Background(), req); err != nil {
		t.Fatalf("RunPipeline(NewAutofixRequest): %v", err)
	}
	if got := int(linted.Load()); got != 48 {
		t.Fatalf("linted = %d, want 48", got)
	}
}

func TestElasticMixedTypedAndPlainFanOut(t *testing.T) {
	pinStandardTestMemoryBudget(t)
	prevProcs := runtime.GOMAXPROCS(4)
	t.Cleanup(func() { runtime.GOMAXPROCS(prevProcs) })

	// 1) Mixed typed + plain Program with many plain files fans out plain files
	//    across multiple workers and returns admission shards cleanly to 0.
	root := "/elastic-mixed-plain-fanout"
	const typedCount = 20
	const plainCount = 2 * minCheckerFreeFilesPerLintWorker
	overlay := make(map[string]string, typedCount+plainCount)
	names := make([]string, 0, typedCount+plainCount)
	for i := range typedCount + plainCount {
		name := tspath.ResolvePath(root, fmt.Sprintf("f_%03d.ts", i))
		overlay[name] = fmt.Sprintf("export const v_%d: number = %d;\n", i, i)
		names = append(names, name)
	}
	fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), overlay)
	host := hostfs.CreateCompilerHost(root, fsys)
	cfg := testLinterParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue}, names, host)
	cp, err := hostfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
		false,
		cfg,
		host,
		false,
		program.NewReclaimableCheckerPoolFactory(typedCount, names[:typedCount]),
	)
	if err != nil {
		t.Fatalf("CreateProgramFromParsedConfigLenientWithCheckerPool: %v", err)
	}
	prog := program.NewFromCompiler(cp)

	var (
		plainInFlight atomic.Int32
		plainPeak     atomic.Int32
		linted        = make([]atomic.Int32, len(names))
	)
	plainBarrier := make(chan struct{})
	openBarrier := sync.OnceFunc(func() { close(plainBarrier) })
	typedRule := prepareRuleSet([]rule.ConfiguredRule{{
		Name:             "native/typed-noop",
		RequiresTypeInfo: true,
		Run: func(rc rule.RuleContext) rule.RuleListeners {
			for i, name := range names {
				if string(rc.SourceFile.FileName()) == name {
					linted[i].Add(1)
					break
				}
			}
			return nil
		},
	}}, true)
	plainRule := prepareRuleSet([]rule.ConfiguredRule{{
		Name: "native/plain-fanout",
		Run: func(rc rule.RuleContext) rule.RuleListeners {
			cur := plainInFlight.Add(1)
			updateProgramAdmissionPeak(&plainPeak, cur)
			if cur >= 2 {
				openBarrier()
			} else {
				select {
				case <-plainBarrier:
				case <-time.After(100 * time.Millisecond):
					openBarrier()
				}
			}
			defer plainInFlight.Add(-1)
			for i, name := range names {
				if string(rc.SourceFile.FileName()) == name {
					linted[i].Add(1)
					break
				}
			}
			return nil
		},
	}}, false)

	plan := programLintPlan{
		program: prog,
		files:   make([]lintFilePlan, len(names)),
	}
	for i, name := range names {
		isTyped := i < typedCount
		rs := plainRule
		if isTyped {
			rs = typedRule
		}
		plan.files[i] = lintFilePlan{
			file:           prog.GetSourceFile(name),
			rules:          rs,
			hasTypeChecker: isTyped,
		}
	}

	admission := newProgramAdmission(4, 4, 2000)
	res := admission.reserveTaskLocked(1, 4, 400, false)
	runLintRulesInProgram(&plan, programRunOptions{
		elasticEnabled: true,
		reservation:    res,
	}, normalizeDiagnosticConsumer(rule.DiagnosticConsumer{}))

	admission.mu.Lock()
	shardsBeforeClose := admission.shards
	admission.mu.Unlock()
	if shardsBeforeClose != 0 {
		t.Fatalf("admission.shards before close after mixed typed+plain fan-out = %d, want 0", shardsBeforeClose)
	}
	res.close()

	admission.mu.Lock()
	remainingShards := admission.shards
	admission.mu.Unlock()
	if remainingShards != 0 {
		t.Fatalf("admission.shards after close = %d, want 0", remainingShards)
	}
	if plainPeak.Load() < 2 {
		t.Fatalf("expected plain tail fan-out concurrency >= 2 on 4 cores, got peak=%d", plainPeak.Load())
	}
	for i := range linted {
		if got := linted[i].Load(); got != 1 {
			t.Fatalf("file %d linted %d times, want 1", i, got)
		}
	}

	// 1b) Panic inside elastic plain-tail fan-out on a FRESH uninitialized
	//     Program (exercising w > 0 worker panic + retained plugin shard = 0 and 1)
	//     must return every claimed extra shard before rethrowing without leaks.
	for _, retained := range []int{0, 1} {
		panicCP, err := hostfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
			false,
			cfg,
			host,
			false,
			program.NewReclaimableCheckerPoolFactory(typedCount, names[:typedCount]),
		)
		if err != nil {
			t.Fatalf("CreateProgramFromParsedConfigLenientWithCheckerPool(panic retained=%d): %v", retained, err)
		}
		panicProg := program.NewFromCompiler(panicCP)
		// Panic on the first file of worker w=1 (plainIndices[plainCount/2]).
		panicTarget := names[typedCount+plainCount/2]
		panicRule := prepareRuleSet([]rule.ConfiguredRule{{
			Name: "native/plain-panic",
			Run: func(rc rule.RuleContext) rule.RuleListeners {
				if string(rc.SourceFile.FileName()) == panicTarget {
					panic("plain-tail-boom")
				}
				return nil
			},
		}}, false)
		panicPlan := programLintPlan{
			program: panicProg,
			files:   make([]lintFilePlan, len(names)),
		}
		for i, name := range names {
			isTyped := i < typedCount
			rs := panicRule
			if isTyped {
				rs = typedRule
			}
			panicPlan.files[i] = lintFilePlan{
				file:           panicProg.GetSourceFile(name),
				rules:          rs,
				hasTypeChecker: isTyped,
			}
		}
		panicAdmission := newProgramAdmission(4, 4, 2000)
		panicRes := panicAdmission.reserveTaskLocked(1, 4, 400, false)
		if retained > 0 {
			panicRes.retainUntilClose(retained)
		}
		var recovered any
		func() {
			defer func() { recovered = recover() }()
			runLintRulesInProgram(&panicPlan, programRunOptions{
				elasticEnabled: true,
				reservation:    panicRes,
			}, normalizeDiagnosticConsumer(rule.DiagnosticConsumer{}))
		}()
		if recovered != "plain-tail-boom" {
			t.Fatalf("panic in plain tail (retained=%d) = %v, want plain-tail-boom", retained, recovered)
		}
		// Elastic path collapses pool configuredCount to 1 (proving we did not
		// silently fall back to the static checkerGroups path).
		if got := panicProg.ConfiguredCheckerCount(); got != 1 {
			t.Fatalf("panicProg.ConfiguredCheckerCount() = %d, want 1 (elastic path)", got)
		}
		panicAdmission.mu.Lock()
		panicShardsBeforeClose := panicAdmission.shards
		panicAdmission.mu.Unlock()
		if panicShardsBeforeClose != retained {
			t.Fatalf("admission.shards before close after plain-tail panic (retained=%d) = %d, want %d", retained, panicShardsBeforeClose, retained)
		}
		panicRes.close()
		panicAdmission.mu.Lock()
		panicShardsAfterClose := panicAdmission.shards
		panicAdmission.mu.Unlock()
		if panicShardsAfterClose != 0 {
			t.Fatalf("admission.shards after close (retained=%d) = %d, want 0", retained, panicShardsAfterClose)
		}
	}
}

func TestElasticPluginOnlyLoadDoesNotDoubleRefundUnpaidCheckers(t *testing.T) {
	// Regression: an elastic typed load pays for only 1 checker in r.memWeight
	// plus a temporary reservedElasticMem. When the load has ONLY typed JS
	// plugin rules (zero native typed rules), native lint skips
	// RunElasticNativeLint and releases reservedElasticMem, while the pool still
	// advertises 4 planned checkers. Shrinking before plugin dispatch MUST NOT
	// deduct 3 unpaid static checker weights from the live project's base weight.
	prevLimit := hostMemoryLimit
	hostMemoryLimit = func() sysmem.MemoryLimit {
		return sysmem.MemoryLimit{Bytes: 8 * gib, Known: true}
	}
	t.Cleanup(func() { hostMemoryLimit = prevLimit })

	prevProcs := runtime.GOMAXPROCS(4)
	t.Cleanup(func() { runtime.GOMAXPROCS(prevProcs) })

	// 1) Direct reservation accounting verification:
	//    - Elastic load (800 files, base weight 950, staticExtra=0, reserve=240):
	//      downgradeTypedAfterNative(1, 240) refunds reserve=240 and deducts 0
	//      from memWeight, leaving 950 (so second 800-weight load must wait under
	//      memBudget=1650).
	//    - Static load (800 files, 4 static checkers => weight 950+240=1190,
	//      staticExtra=240, reserve=0): downgradeTypedAfterNative(1, 240) deducts
	//      exactly 240, leaving 950.
	adm := newProgramAdmission(4, 4, defaultProgramMemoryBudget) // memBudget = 1650
	elasticRes := adm.reserveTaskLocked(1, 4, 950+240, false)
	elasticRes.finishBuildWithASTsAndReserve(950, 0, 240, nil)
	elasticRes.downgradeTypedAfterNative(1, 3*80)
	adm.mu.Lock()
	elasticMemAfterDowngrade := adm.memUsedLocked()
	canAdmitSecondWhileElasticPluginOpen := adm.canFitLocked(1, 800, false, false)
	adm.mu.Unlock()
	if elasticMemAfterDowngrade != 950 {
		t.Fatalf("elastic plugin-only memUsed after shrink downgrade = %d, want 950 (must not double-refund unpaid checkers)", elasticMemAfterDowngrade)
	}
	if canAdmitSecondWhileElasticPluginOpen {
		t.Fatalf("second 800-weight load should NOT fit under memBudget=1650 while 950-weight elastic plugin load is open")
	}
	elasticRes.close()

	staticRes := adm.reserveTaskLocked(4, 4, 950+240, false)
	staticRes.finishBuildWithASTsAndReserve(950+240, 240, 0, nil)
	staticRes.downgradeTypedAfterNative(1, 3*80)
	adm.mu.Lock()
	staticMemAfterDowngrade := adm.memUsedLocked()
	adm.mu.Unlock()
	if staticMemAfterDowngrade != 950 {
		t.Fatalf("static 4-checker load memUsed after shrinking 3 checkers = %d, want 950", staticMemAfterDowngrade)
	}
	staticRes.close()

	// Empty-program lintExecution (e.g., plugin-only load with RulesForFile == nil)
	// must also release reservedElasticMem and phantom maxWantedShards immediately
	// when native phase returns.
	emptyExecRes := adm.reserveTaskLocked(1, 4, 950+240, false)
	emptyExecRes.finishBuildWithASTsAndReserve(950, 0, 240, nil)
	(&lintExecution{options: programRunOptions{reservation: emptyExecRes}}).run(rule.DiagnosticConsumer{})
	adm.mu.Lock()
	emptyExecMem := adm.memUsedLocked()
	emptyExecMaxWanted := emptyExecRes.maxWantedShards
	adm.mu.Unlock()
	if emptyExecMem != 950 || emptyExecMaxWanted != 0 {
		t.Fatalf("empty-program elastic lintExecution memUsed=%d maxWanted=%d, want 950/0", emptyExecMem, emptyExecMaxWanted)
	}
	emptyExecRes.close()

	// 2) End-to-end streaming pipeline reproduction:
	//    Load 0 (800 files, ElasticCheckers=true, CheckerCount=4, ONLY typed JS
	//    plugin rule, holding plugin session open) + Load 1 (650 files, 800 weight)
	//    on 4 cores / 8 GiB (memBudget=1650). Load 1 must wait until Load 0's
	//    plugin session completes.
	buildProgram := func(root string, count int) (*program.Program, []string) {
		overlay := make(map[string]string, count)
		names := make([]string, 0, count)
		for i := range count {
			name := tspath.ResolvePath(root, fmt.Sprintf("f_%04d.ts", i))
			overlay[name] = fmt.Sprintf("export const x_%d: number = %d;\n", i, i)
			names = append(names, name)
		}
		fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), overlay)
		host := hostfs.CreateCompilerHost(root, fsys)
		cfg := testLinterParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue}, names, host)
		cp, err := hostfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
			false,
			cfg,
			host,
			false,
			program.NewReclaimableCheckerPoolFactory(count, names),
		)
		if err != nil {
			t.Fatalf("CreateProgram(%s): %v", root, err)
		}
		return program.NewFromCompiler(cp), names
	}
	prog0, names0 := buildProgram("/elastic-plugin-only-load0", 800)
	prog1, names1 := buildProgram("/elastic-plugin-only-load1", 650)

	pluginEntered := make(chan struct{})
	releasePlugin := make(chan struct{})
	var load1StartedWhilePluginOpen atomic.Bool
	var pluginClosed atomic.Bool

	dispatcher := EslintPluginDispatchFunc(func(_ context.Context, req EslintPluginLintRequest) (*EslintPluginLintResult, error) {
		close(pluginEntered)
		<-releasePlugin
		pluginClosed.Store(true)
		results := make([]EslintPluginFileResult, len(req.Files))
		for i, f := range req.Files {
			results[i].FilePath = f.Path
		}
		return &EslintPluginLintResult{Results: results}, nil
	})

	loads := []GenerationLoad{
		{
			TargetCount:     len(names0),
			RootFileCount:   len(names0),
			CheckerCount:    4,
			ElasticCheckers: true,
			Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
				return Generation{
					Native: NativeGeneration{
						Programs:         []*program.Program{prog0},
						TargetsByProgram: [][]string{names0},
						Cwd:              "/elastic-plugin-only-load0",
						RulesForFile: func(sf *ast.SourceFile) []rule.ConfiguredRule {
							if sf != nil && sf.FileName().AsString() == names0[0] {
								return []rule.ConfiguredRule{{
									Name:               "typed-plugin/rule",
									Severity:           rule.SeverityError,
									RequiresTypeInfo:   true,
									IsEslintPluginRule: true,
								}}
							}
							return nil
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
		},
		{
			TargetCount:     len(names1),
			RootFileCount:   len(names1),
			CheckerCount:    4,
			ElasticCheckers: true,
			Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
				if !pluginClosed.Load() {
					load1StartedWhilePluginOpen.Store(true)
				}
				return Generation{
					Native: NativeGeneration{
						Programs:         []*program.Program{prog1},
						TargetsByProgram: [][]string{names1},
						Cwd:              "/elastic-plugin-only-load1",
						RulesForFile:     func(*ast.SourceFile) []rule.ConfiguredRule { return nil },
					},
					Target: TargetProjection{
						ReadText: func(_ string, source ast.SourceFileLike) (string, error) { return source.Text(), nil },
					},
				}, nil, nil
			},
		},
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := RunPipeline(ctx, NewLintRequest(
			pipelinePlanProvider{plan: GenerationPlan{Loads: loads}},
			ObservationPolicy{ProgramExecution: ProgramPhases},
			dispatcher,
		))
		done <- err
	}()

	select {
	case <-pluginEntered:
	case <-time.After(10 * time.Second):
		cancel()
		close(releasePlugin)
		<-done
		t.Fatal("timed out waiting for load 0 typed plugin dispatch to start")
	}
	// Hold the plugin session open briefly so load 1 would admit immediately if
	// shrinkCheckersAfterNative double-refunded unpaid checkers.
	time.Sleep(100 * time.Millisecond)
	close(releasePlugin)

	if err := <-done; err != nil {
		t.Fatalf("RunPipeline: %v", err)
	}
	if load1StartedWhilePluginOpen.Load() {
		t.Fatal("load 1 admitted while 950-weight elastic plugin-only load 0 held plugin session open (unpaid checker double-refund)")
	}

	// 3) PluginAfterNativeJoined typed-plugin-only load on 16c / 8 GiB:
	//    - With ElasticCheckers=true, EnsureElasticPool initializes progAfter0 as
	//      a single-slot elastic-only pool before plugin IPC so plugin queries
	//      create at most 1 checker (650 units, never 4 unshrunk static checkers).
	//    - With ElasticCheckers=false, the static 4-checker pool (890 units)
	//      keeps Load 1 (890 units, 890+890=1780 > 1650) queued until Load 0's
	//      plugin session finishes.
	runtime.GOMAXPROCS(16)
	for _, elasticAfter := range []bool{true, false} {
		progAfter0, namesAfter0 := buildProgram(fmt.Sprintf("/elastic-plugin-after-native-%v-0", elasticAfter), 500)
		progAfter1, namesAfter1 := buildProgram(fmt.Sprintf("/elastic-plugin-after-native-%v-1", elasticAfter), 500)
		afterEntered := make(chan struct{})
		releaseAfter := make(chan struct{})
		var afterLoad1AdmittedEarly atomic.Bool
		var afterPluginClosed atomic.Bool
		afterDispatcher := EslintPluginDispatchFunc(func(_ context.Context, req EslintPluginLintRequest) (*EslintPluginLintResult, error) {
			close(afterEntered)
			<-releaseAfter
			afterPluginClosed.Store(true)
			results := make([]EslintPluginFileResult, len(req.Files))
			for i, f := range req.Files {
				results[i].FilePath = f.Path
			}
			return &EslintPluginLintResult{Results: results}, nil
		})
		afterLoads := []GenerationLoad{
			{
				TargetCount:     len(namesAfter0),
				RootFileCount:   len(namesAfter0),
				CheckerCount:    4,
				ElasticCheckers: elasticAfter,
				Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					return Generation{
						Native: NativeGeneration{
							Programs:         []*program.Program{progAfter0},
							TargetsByProgram: [][]string{namesAfter0},
							Cwd:              fmt.Sprintf("/elastic-plugin-after-native-%v-0", elasticAfter),
							RulesForFile: func(sf *ast.SourceFile) []rule.ConfiguredRule {
								if sf != nil && sf.FileName().AsString() == namesAfter0[0] {
									return []rule.ConfiguredRule{{
										Name:               "typed-plugin/rule",
										Severity:           rule.SeverityError,
										RequiresTypeInfo:   true,
										IsEslintPluginRule: true,
									}}
								}
								return nil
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
			},
			{
				TargetCount:     len(namesAfter1),
				RootFileCount:   len(namesAfter1),
				CheckerCount:    4,
				ElasticCheckers: elasticAfter,
				Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					if !afterPluginClosed.Load() {
						afterLoad1AdmittedEarly.Store(true)
					}
					return Generation{
						Native: NativeGeneration{
							Programs:         []*program.Program{progAfter1},
							TargetsByProgram: [][]string{namesAfter1},
							Cwd:              fmt.Sprintf("/elastic-plugin-after-native-%v-1", elasticAfter),
							RulesForFile:     func(*ast.SourceFile) []rule.ConfiguredRule { return nil },
						},
						Target: TargetProjection{
							ReadText: func(_ string, source ast.SourceFileLike) (string, error) { return source.Text(), nil },
						},
					}, nil, nil
				},
			},
		}
		ctxAfter, cancelAfter := context.WithCancel(context.Background())
		afterDone := make(chan error, 1)
		go func() {
			_, err := RunPipeline(ctxAfter, NewLintRequest(
				pipelinePlanProvider{plan: GenerationPlan{Loads: afterLoads}},
				ObservationPolicy{ProgramExecution: ProgramPhases, Plugin: PluginAfterNativeJoined},
				afterDispatcher,
			))
			afterDone <- err
		}()
		select {
		case <-afterEntered:
		case <-time.After(10 * time.Second):
			cancelAfter()
			close(releaseAfter)
			<-afterDone
			t.Fatalf("elastic=%v: timed out waiting for PluginAfterNativeJoined typed plugin dispatch", elasticAfter)
		}
		time.Sleep(100 * time.Millisecond)
		if elasticAfter {
			if progAfter0.ConfiguredCheckerCount() != 1 || !progAfter0.CanRunElasticNativeLint() {
				close(releaseAfter)
				cancelAfter()
				<-afterDone
				t.Fatalf("elastic typed-plugin-only load did not initialize 1-slot elastic pool: configured=%d elastic=%v",
					progAfter0.ConfiguredCheckerCount(), progAfter0.CanRunElasticNativeLint())
			}
		}
		close(releaseAfter)
		if err := <-afterDone; err != nil {
			cancelAfter()
			t.Fatalf("RunPipeline(PluginAfterNativeJoined, elastic=%v): %v", elasticAfter, err)
		}
		cancelAfter()
		if !elasticAfter && afterLoad1AdmittedEarly.Load() {
			t.Fatal("static PluginAfterNativeJoined: load 1 admitted while unshrunk 4-checker pool was held open")
		}
	}
}

func TestRunLinterInitializedReclaimablePoolsHonorMemoryBudget(t *testing.T) {
	// Regression: when RunLinter reuses reclaimable Programs whose pools were
	// already initialized (e.g. via NoEmitDiagnostics) with TypeCheck=false,
	// admission MUST treat them as static rather than elastic so their active
	// multi-checker pools remain fully budgeted (peak 4 checkers instead of 8
	// on two 890-weight 500-file programs under an 8 GiB / 1650 budget).
	prevLimit := hostMemoryLimit
	hostMemoryLimit = func() sysmem.MemoryLimit {
		return sysmem.MemoryLimit{Bytes: 8 * gib, Known: true}
	}
	t.Cleanup(func() { hostMemoryLimit = prevLimit })

	prev := runtime.GOMAXPROCS(16)
	t.Cleanup(func() { runtime.GOMAXPROCS(prev) })

	buildInitialized := func(root string, count int) (*program.Program, []string) {
		t.Helper()
		overlay := make(map[string]string, count)
		names := make([]string, 0, count)
		for i := range count {
			name := tspath.ResolvePath(root, fmt.Sprintf("f%03d.ts", i))
			overlay[name] = fmt.Sprintf("export const v%03d: number = %d;\n", i, i)
			names = append(names, name)
		}
		fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), overlay)
		host := hostfs.CreateCompilerHost(root, fsys)
		cfg := testLinterParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue}, names, host)
		cp, err := hostfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
			false,
			cfg,
			host,
			false,
			program.NewReclaimableCheckerPoolFactory(count, names),
		)
		if err != nil {
			t.Fatalf("CreateProgram(%s): %v", root, err)
		}
		prog := program.NewFromCompiler(cp)
		if !prog.CanRunElasticNativeLint() {
			t.Fatalf("%s: fresh reclaimable pool should be elastic-eligible before init", root)
		}
		_ = prog.NoEmitDiagnostics(context.Background())
		if !prog.HasReclaimableCheckerPool() {
			t.Fatalf("%s: initialized reclaimable pool must remain reclaimable", root)
		}
		if prog.CanRunElasticNativeLint() {
			t.Fatalf("%s: initialized reclaimable pool must not be classified elastic", root)
		}
		return prog, names
	}

	prog0, names0 := buildInitialized("/init-pool-mem-0", 500)
	prog1, names1 := buildInitialized("/init-pool-mem-1", 500)

	var (
		activeShards atomic.Int32
		peakShards   atomic.Int32
		lintedFiles  atomic.Int32
		firstFourHit = make(chan struct{})
		releaseFirst = make(chan struct{})
		markFirst    = sync.OnceFunc(func() { close(firstFourHit) })
		firstMu      sync.Mutex
		seenCheckers = make(map[any]struct{})
	)

	blockingRun := func(ctx rule.RuleContext) rule.RuleListeners {
		lintedFiles.Add(1)
		if ctx.TypeChecker == nil {
			t.Errorf("expected non-nil TypeChecker for %s", ctx.SourceFile.FileName().AsString())
			return nil
		}
		firstMu.Lock()
		_, alreadySeen := seenCheckers[ctx.TypeChecker]
		if !alreadySeen {
			seenCheckers[ctx.TypeChecker] = struct{}{}
		}
		totalSeen := len(seenCheckers)
		firstMu.Unlock()
		if !alreadySeen {
			cur := activeShards.Add(1)
			for {
				old := peakShards.Load()
				if cur <= old || peakShards.CompareAndSwap(old, cur) {
					break
				}
			}
			if totalSeen == 4 {
				markFirst()
			}
			<-releaseFirst
			activeShards.Add(-1)
		}
		return nil
	}

	plan, err := PrepareLintPlan(PrepareLintPlanOptions{
		Programs:         []*program.Program{prog0, prog1},
		TargetsByProgram: [][]string{names0, names1},
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:             "test/blocking-typed-initialized-pool",
				Severity:         rule.SeverityError,
				RequiresTypeInfo: true,
				Run:              blockingRun,
			}}
		},
	})
	if err != nil {
		t.Fatalf("PrepareLintPlan: %v", err)
	}

	done := make(chan error, 1)
	go func() {
		_, runErr := RunLinter(RunLinterOptions{
			LintPlan:  plan,
			TypeCheck: false,
		})
		done <- runErr
	}()

	select {
	case <-firstFourHit:
	case <-time.After(10 * time.Second):
		close(releaseFirst)
		<-done
		t.Fatal("timed out waiting for first program's 4 static checkers to enter rule")
	}
	// Hold all 4 checkers of program 0 active briefly: if program 0 had been
	// misclassified elastic and refunded 240 weight on static fallback, program 1
	// would admit immediately and drive peakShards above 4 (up to 8).
	time.Sleep(100 * time.Millisecond)
	peakWhileHeld := peakShards.Load()
	close(releaseFirst)

	if err := <-done; err != nil {
		t.Fatalf("RunLinter: %v", err)
	}
	if peakWhileHeld > 4 {
		t.Fatalf("peak concurrent checkers while first 890-weight initialized program ran = %d, want <= 4", peakWhileHeld)
	}
	if got := peakShards.Load(); got > 4 {
		t.Fatalf("overall peak concurrent checkers = %d, want <= 4", got)
	}
	if got := lintedFiles.Load(); got != 1000 {
		t.Fatalf("linted files = %d, want 1000", got)
	}
}

func TestElasticStaticFallbackCommitsCheckerMemoryBudget(t *testing.T) {
	// Defense-in-depth: even if a pool becomes initialized AFTER elastic
	// admission (forcing RunElasticNativeLint to return handled=false),
	// acquireStaticFallback must charge active static checkers into
	// memWeight + staticExtraCheckerMem, gate budget/shards, and refund only
	// unused reserve headroom.
	adm := newProgramAdmission(16, 4, defaultProgramMemoryBudget) // memBudget = 1650

	// 1) Exact match: reserve=240, fallback needs 240 -> private stays 890,
	//    staticExtraCheckerMem=240, second 890-weight program cannot fit.
	rExact := adm.reserveTaskLocked(1, 4, 650+240, false)
	rExact.splitReservedElasticMem(240)
	if err := rExact.acquireStaticFallback(context.Background(), 240, 4); err != nil {
		t.Fatalf("acquireStaticFallback(exact): %v", err)
	}
	adm.mu.Lock()
	exactMem := adm.memUsedLocked()
	exactFitsSecond := adm.canFitLocked(4, 890, false, false)
	exactStaticExtra := rExact.staticExtraCheckerMem
	exactReserve := rExact.reservedElasticMem
	adm.mu.Unlock()
	if exactMem != 890 || exactStaticExtra != 240 || exactReserve != 0 || exactFitsSecond {
		t.Fatalf("exact fallback: mem=%d staticExtra=%d reserve=%d fitsSecond=%v, want 890/240/0/false",
			exactMem, exactStaticExtra, exactReserve, exactFitsSecond)
	}
	// Subsequent downgradeTypedAfterNative reclaiming 3 checkers cleanly refunds 240.
	rExact.downgradeTypedAfterNative(1, 240)
	adm.mu.Lock()
	afterShrink := adm.memUsedLocked()
	adm.mu.Unlock()
	if afterShrink != 650 {
		t.Fatalf("after shrinking fallback static checkers: mem=%d, want 650", afterShrink)
	}
	rExact.close()

	// 2) Surplus refund: reserve=240, fallback needs 80 -> private drops to 730.
	rSurplus := adm.reserveTaskLocked(1, 4, 650+240, false)
	rSurplus.splitReservedElasticMem(240)
	if err := rSurplus.acquireStaticFallback(context.Background(), 80, 2); err != nil {
		t.Fatalf("acquireStaticFallback(surplus): %v", err)
	}
	adm.mu.Lock()
	surplusMem := adm.memUsedLocked()
	adm.mu.Unlock()
	if surplusMem != 730 {
		t.Fatalf("surplus fallback: mem=%d, want 730", surplusMem)
	}
	rSurplus.close()

	// 3) Deficit charge: reserve=80 (e.g. capped expectedCap), fallback runs 4
	//    checkers needing 240 -> deficit +160 is charged, private reaches 890.
	rDeficit := adm.reserveTaskLocked(1, 4, 650+80, false)
	rDeficit.splitReservedElasticMem(80)
	if err := rDeficit.acquireStaticFallback(context.Background(), 240, 4); err != nil {
		t.Fatalf("acquireStaticFallback(deficit): %v", err)
	}
	adm.mu.Lock()
	deficitMem := adm.memUsedLocked()
	deficitFitsSecond := adm.canFitLocked(4, 890, false, false)
	adm.mu.Unlock()
	if deficitMem != 890 || deficitFitsSecond {
		t.Fatalf("deficit fallback: mem=%d fitsSecond=%v, want 890/false", deficitMem, deficitFitsSecond)
	}
	rDeficit.close()

	// 4) Zero static checkers (skipped plugin-only elastic load): refunds all 240.
	rZero := adm.reserveTaskLocked(1, 4, 650+240, false)
	rZero.splitReservedElasticMem(240)
	if err := rZero.acquireStaticFallback(context.Background(), 0, 0); err != nil {
		t.Fatalf("acquireStaticFallback(zero): %v", err)
	}
	adm.mu.Lock()
	zeroMem := adm.memUsedLocked()
	zeroStaticExtra := rZero.staticExtraCheckerMem
	adm.mu.Unlock()
	if zeroMem != 650 || zeroStaticExtra != 0 {
		t.Fatalf("zero fallback: mem=%d staticExtra=%d, want 650/0", zeroMem, zeroStaticExtra)
	}
	rZero.close()

	// Verify exact conservation back to 0.
	adm.mu.Lock()
	finalMem := adm.memUsedLocked()
	adm.mu.Unlock()
	if finalMem != 0 {
		t.Fatalf("final memUsed after closing all reservations = %d, want 0", finalMem)
	}

	// 5) Live fallback through runLintRulesInProgramWithAutofix when an elastic
	//    reservation's pool is initialized AFTER admission (forcing
	//    RunElasticNativeLint to return handled=false).
	overlay := make(map[string]string, 500)
	names := make([]string, 0, 500)
	root := "/live-fallback-mem"
	for i := range 500 {
		name := tspath.ResolvePath(root, fmt.Sprintf("f%03d.ts", i))
		overlay[name] = fmt.Sprintf("export const v%03d: number = %d;\n", i, i)
		names = append(names, name)
	}
	fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), overlay)
	host := hostfs.CreateCompilerHost(root, fsys)
	cfg := testLinterParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue}, names, host)
	cp, err := hostfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
		false,
		cfg,
		host,
		false,
		program.NewReclaimableCheckerPoolFactory(len(names), names),
	)
	if err != nil {
		t.Fatalf("CreateProgram: %v", err)
	}
	prog := program.NewFromCompiler(cp)

	liveAdm := newProgramAdmission(16, 4, defaultProgramMemoryBudget)
	var observedMemDuringStatic atomic.Int64
	plan, err := PrepareLintPlan(PrepareLintPlanOptions{
		Programs:         []*program.Program{prog},
		TargetsByProgram: [][]string{names},
		GetRulesForFile: func(sf *ast.SourceFile) []rule.ConfiguredRule {
			runFn := func(rule.RuleContext) rule.RuleListeners { return nil }
			if sf != nil && sf.FileName().AsString() == names[0] {
				runFn = func(rule.RuleContext) rule.RuleListeners {
					liveAdm.mu.Lock()
					observedMemDuringStatic.Store(int64(liveAdm.memUsedLocked()))
					liveAdm.mu.Unlock()
					return nil
				}
			}
			return []rule.ConfiguredRule{{
				Name:             "test/inspect-fallback-budget",
				Severity:         rule.SeverityError,
				RequiresTypeInfo: true,
				Run:              runFn,
			}}
		},
	})
	if err != nil {
		t.Fatalf("PrepareLintPlan: %v", err)
	}

	// Admit as elastic (base=650, reserve=80 < full 240 to exercise deficit charging),
	// then initialize the pool BEFORE native lint runs so RunElasticNativeLint
	// returns handled=false and falls back to static 4-checker shards.
	liveRes := liveAdm.reserveTaskLocked(1, 4, 650+80, false)
	liveRes.splitReservedElasticMem(80)
	_ = prog.NoEmitDiagnostics(context.Background())

	runLintRulesInProgramWithAutofix(
		context.Background(),
		&plan.programs[0],
		programRunOptions{
			reservation:           liveRes,
			elasticEnabled:        true,
			perExtraCheckerWeight: extraCheckerMemoryWeight(500),
		},
		normalizeDiagnosticConsumer(rule.DiagnosticConsumer{}),
		nil,
	)
	liveRes.close()
	if got := observedMemDuringStatic.Load(); got != 890 {
		t.Fatalf("memUsed during static fallback execution = %d, want 890 (base 650 + 3*80 static checkers)", got)
	}
	liveAdm.mu.Lock()
	liveFinalMem := liveAdm.memUsedLocked()
	liveAdm.mu.Unlock()
	if liveFinalMem != 0 {
		t.Fatalf("live fallback final memUsed = %d, want 0", liveFinalMem)
	}
}

func TestReviewPipelineStaticBeforeAdmission(t *testing.T) {
	// Regression: on GOMAXPROCS=8 / 8 GiB (memBudget=1650), two 500-file loads
	// marked ElasticCheckers=true admit initially at 730 units each (1460<=1650).
	// When post-Acquire eligibility discovers static 4-checker execution is
	// required (890 units each -> 1780 > 1650), acquireStaticExecution must
	// defer the second load's static execution until the first completes so
	// peak concurrent native checkers never exceeds 4.
	prevLimit := hostMemoryLimit
	hostMemoryLimit = func() sysmem.MemoryLimit {
		return sysmem.MemoryLimit{Bytes: 8 * gib, Known: true}
	}
	t.Cleanup(func() { hostMemoryLimit = prevLimit })

	prev := runtime.GOMAXPROCS(8)
	t.Cleanup(func() { runtime.GOMAXPROCS(prev) })

	buildProgram := func(root string, count int, preInit bool) (*program.Program, []string) {
		t.Helper()
		overlay := make(map[string]string, count)
		names := make([]string, 0, count)
		for i := range count {
			name := tspath.ResolvePath(root, fmt.Sprintf("f%03d.ts", i))
			overlay[name] = fmt.Sprintf("export const v%03d: number = %d;\n", i, i)
			names = append(names, name)
		}
		fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), overlay)
		host := hostfs.CreateCompilerHost(root, fsys)
		cfg := testLinterParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue}, names, host)
		cp, err := hostfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
			false,
			cfg,
			host,
			false,
			program.NewReclaimableCheckerPoolFactory(count, names),
		)
		if err != nil {
			t.Fatalf("CreateProgram(%s): %v", root, err)
		}
		prog := program.NewFromCompiler(cp)
		if preInit {
			_ = prog.NoEmitDiagnostics(context.Background())
		}
		return prog, names
	}

	modes := []struct {
		name         string
		elasticHint  bool
		preInit      bool
		typedPlugin  bool
		pluginPolicy PluginExecution
	}{
		{
			name:         "static-hint-from-start",
			elasticHint:  false,
			preInit:      false,
			typedPlugin:  false,
			pluginPolicy: PluginConcurrentJoined,
		},
		{
			name:         "elastic-hint-pools-initialized-with-NoEmitDiagnostics",
			elasticHint:  true,
			preInit:      true,
			typedPlugin:  false,
			pluginPolicy: PluginConcurrentJoined,
		},
		{
			name:         "elastic-hint-preinit-pools-typed-plugin-PluginAfterNativeJoined",
			elasticHint:  true,
			preInit:      true,
			typedPlugin:  true,
			pluginPolicy: PluginAfterNativeJoined,
		},
	}

	for _, tc := range modes {
		t.Run(tc.name, func(t *testing.T) {
			prog0, names0 := buildProgram("/pipe-static-"+tc.name+"-0", 500, tc.preInit)
			prog1, names1 := buildProgram("/pipe-static-"+tc.name+"-1", 500, tc.preInit)

			var (
				activeShards atomic.Int32
				peakShards   atomic.Int32
				lintedFiles  atomic.Int32
				firstFourHit = make(chan struct{})
				releaseFirst = make(chan struct{})
				markFirst    = sync.OnceFunc(func() { close(firstFourHit) })
				mu           sync.Mutex
				seenCheckers = make(map[any]struct{})
			)
			blockingRun := func(ctx rule.RuleContext) rule.RuleListeners {
				lintedFiles.Add(1)
				mu.Lock()
				_, alreadySeen := seenCheckers[ctx.TypeChecker]
				if !alreadySeen {
					seenCheckers[ctx.TypeChecker] = struct{}{}
				}
				totalSeen := len(seenCheckers)
				mu.Unlock()
				if !alreadySeen {
					cur := activeShards.Add(1)
					for {
						old := peakShards.Load()
						if cur <= old || peakShards.CompareAndSwap(old, cur) {
							break
						}
					}
					if totalSeen == 4 {
						markFirst()
					}
					<-releaseFirst
					activeShards.Add(-1)
				}
				return nil
			}
			makeLoad := func(cwd string, prog *program.Program, names []string) GenerationLoad {
				return GenerationLoad{
					TargetCount:     len(names),
					RootFileCount:   len(names),
					CheckerCount:    4,
					ElasticCheckers: tc.elasticHint,
					Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
						gen := Generation{
							Native: NativeGeneration{
								Programs:         []*program.Program{prog},
								TargetsByProgram: [][]string{names},
								Cwd:              cwd,
								RulesForFile: func(sf *ast.SourceFile) []rule.ConfiguredRule {
									out := []rule.ConfiguredRule{{
										Name:             "test/blocking-native-typed",
										Severity:         rule.SeverityError,
										RequiresTypeInfo: true,
										Run:              blockingRun,
									}}
									if tc.typedPlugin && sf != nil && sf.FileName().AsString() == names[0] {
										out = append(out, rule.ConfiguredRule{
											Name:               "typed-plugin/rule",
											Severity:           rule.SeverityError,
											RequiresTypeInfo:   true,
											IsEslintPluginRule: true,
										})
									}
									return out
								},
							},
							Target: TargetProjection{
								ReadText: func(_ string, source ast.SourceFileLike) (string, error) { return source.Text(), nil },
							},
						}
						if tc.typedPlugin {
							gen.Plugin = &PluginGeneration{
								ConfigForFile: func(string) EslintPluginFileConfig {
									return EslintPluginFileConfig{TypeServices: true}
								},
							}
						}
						return gen, nil, nil
					},
				}
			}

			var dispatcher EslintPluginDispatcher
			if tc.typedPlugin {
				dispatcher = EslintPluginDispatchFunc(func(_ context.Context, req EslintPluginLintRequest) (*EslintPluginLintResult, error) {
					results := make([]EslintPluginFileResult, len(req.Files))
					for i, f := range req.Files {
						results[i].FilePath = f.Path
					}
					return &EslintPluginLintResult{Results: results}, nil
				})
			}

			loads := []GenerationLoad{
				makeLoad("/pipe-static-"+tc.name+"-0", prog0, names0),
				makeLoad("/pipe-static-"+tc.name+"-1", prog1, names1),
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() {
				_, err := RunPipeline(ctx, NewLintRequest(
					pipelinePlanProvider{plan: GenerationPlan{Loads: loads}},
					ObservationPolicy{ProgramExecution: ProgramPhases, Plugin: tc.pluginPolicy},
					dispatcher,
				))
				done <- err
			}()

			select {
			case <-firstFourHit:
			case <-time.After(10 * time.Second):
				cancel()
				close(releaseFirst)
				<-done
				t.Fatal("timed out waiting for 4 static checkers on first load")
			}
			time.Sleep(100 * time.Millisecond)
			peakWhileHeld := peakShards.Load()
			close(releaseFirst)

			if err := <-done; err != nil {
				t.Fatalf("RunPipeline(%s): %v", tc.name, err)
			}
			if peakWhileHeld > 4 {
				t.Fatalf("%s: peak concurrent native checkers while load 0 held = %d, want <= 4", tc.name, peakWhileHeld)
			}
			if got := peakShards.Load(); got > 4 {
				t.Fatalf("%s: overall peak concurrent native checkers = %d, want <= 4", tc.name, got)
			}
			if got := lintedFiles.Load(); got != 1000 {
				t.Fatalf("%s: linted files = %d, want 1000", tc.name, got)
			}
		})
	}

	t.Run("oversized-solo-and-simultaneous-upgrade-deadlock-free", func(t *testing.T) {
		// 1) Single oversized load (2000 > 1650) upgrades immediately without hanging.
		admSolo := newProgramAdmission(8, 4, defaultProgramMemoryBudget)
		rSolo := admSolo.reserveTaskLocked(1, 4, 1500, false)
		if err := rSolo.acquireStaticExecution(context.Background(), 2000, 240, 4, nil); err != nil {
			t.Fatalf("oversized solo acquireStaticExecution: %v", err)
		}
		rSolo.close()

		// 2) Three simultaneous loads whose combined base+upgrade exceeds budget
		//    must serialize cleanly via the deadlock breaker (never hang).
		admTri := newProgramAdmission(8, 4, defaultProgramMemoryBudget)
		r0 := admTri.reserveTaskLocked(1, 4, 550, false)
		r1 := admTri.reserveTaskLocked(1, 4, 550, false)
		r2 := admTri.reserveTaskLocked(1, 4, 550, false)
		var active, peak atomic.Int32
		var wg sync.WaitGroup
		for _, res := range []*programReservation{r0, r1, r2} {
			wg.Add(1)
			go func(r *programReservation) {
				defer wg.Done()
				defer r.close()
				if err := r.acquireStaticExecution(context.Background(), 790, 240, 4, nil); err != nil {
					t.Errorf("acquireStaticExecution: %v", err)
					return
				}
				cur := active.Add(1)
				for {
					old := peak.Load()
					if cur <= old || peak.CompareAndSwap(old, cur) {
						break
					}
				}
				time.Sleep(25 * time.Millisecond)
				active.Add(-1)
			}(res)
		}
		wg.Wait()
		if admTri.memUsedLocked() != 0 || len(admTri.staticUpgradeWaits) != 0 {
			t.Fatalf("after 3-way upgrade: memUsed=%d waiting=%d, want 0/0", admTri.memUsedLocked(), len(admTri.staticUpgradeWaits))
		}

		// 3) Context cancellation unblocks a parked upgrade cleanly.
		admCancel := newProgramAdmission(8, 4, defaultProgramMemoryBudget)
		holder := admCancel.reserveTaskLocked(4, 4, 1000, false)
		waiter := admCancel.reserveTaskLocked(1, 4, 600, false)
		ctx, cancel := context.WithCancel(context.Background())
		errCh := make(chan error, 1)
		go func() {
			errCh <- waiter.acquireStaticExecution(ctx, 840, 240, 4, nil)
		}()
		time.Sleep(30 * time.Millisecond)
		cancel()
		if err := <-errCh; !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled acquireStaticExecution err = %v, want context.Canceled", err)
		}
		waiter.close()
		holder.close()
		if admCancel.memUsedLocked() != 0 || len(admCancel.staticUpgradeWaits) != 0 {
			t.Fatalf("after cancel: memUsed=%d waiting=%d, want 0/0", admCancel.memUsedLocked(), len(admCancel.staticUpgradeWaits))
		}

		// 4) Parked static upgrade only evicts elastic helpers when helper
		//    retirement can actually unblock the waiter, and does NOT crush
		//    healthy elastic siblings whose base memory alone exceeds budget.
		admSmart := newProgramAdmission(18, 4, 2600)
		sibA := admSmart.reserveTaskLocked(1, 4, 2100, false)
		claimA, ok := sibA.claimElasticChecker(100, false)
		if !ok {
			t.Fatal("sibA failed to claim initial elastic helper")
		}
		waiterB := admSmart.reserveTaskLocked(1, 4, 650, false)
		bDone := make(chan error, 1)
		go func() {
			// Base (2100 + 650 = 2750) + extra (240) = 2990 > 2600 even with 0 helpers!
			bDone <- waiterB.acquireStaticExecution(context.Background(), 890, 240, 4, nil)
		}()
		deadline := time.Now().Add(2 * time.Second)
		for {
			admSmart.mu.Lock()
			parked := len(admSmart.staticUpgradeWaits) == 1
			admSmart.mu.Unlock()
			if parked {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("timed out waiting for waiterB to park")
			}
			time.Sleep(2 * time.Millisecond)
		}
		// Retiring sibA's 100-unit helper cannot unblock waiterB -> MUST NOT yield!
		if claimA.TryYield() {
			t.Fatal("sibA helper yielded even though retiring all helpers cannot unblock waiterB")
		}
		claimA.Release()
		sibA.close()
		if err := <-bDone; err != nil {
			t.Fatalf("waiterB acquireStaticExecution: %v", err)
		}
		waiterB.close()

		// Conversely, when elastic helpers ARE the headroom blocking waiterB,
		// TryYield retires helpers so waiterB unblocks immediately.
		admYield := newProgramAdmission(18, 4, 2000)
		sibC := admYield.reserveTaskLocked(1, 4, 1000, false)
		claimC1, ok1 := sibC.claimElasticChecker(300, false)
		claimC2, ok2 := sibC.claimElasticChecker(300, false)
		if !ok1 || !ok2 {
			t.Fatalf("sibC elastic claims = (%v, %v), want (true, true)", ok1, ok2)
		}
		waiterD := admYield.reserveTaskLocked(1, 4, 400, false)
		dDone := make(chan error, 1)
		go func() {
			// Base (1000 + 400 = 1400) + extra (240) = 1640 <= 2000 once helpers clear!
			dDone <- waiterD.acquireStaticExecution(context.Background(), 640, 240, 4, nil)
		}()
		deadline = time.Now().Add(2 * time.Second)
		for {
			admYield.mu.Lock()
			parked := len(admYield.staticUpgradeWaits) == 1
			admYield.mu.Unlock()
			if parked {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("timed out waiting for waiterD to park")
			}
			time.Sleep(2 * time.Millisecond)
		}
		if !claimC1.TryYield() {
			t.Fatal("expected sibC helper to yield when helper headroom unblocks waiterD")
		}
		select {
		case err := <-dDone:
			if err != nil {
				t.Fatalf("waiterD acquireStaticExecution: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("waiterD did not unblock after sibC yielded blocking helper")
		}
		claimC2.Release()
		sibC.close()
		waiterD.close()

		// 5) Heap pressure blocks static upgrade beside an active sibling until
		//    heap drops below soft-stop (re-checked via heapAdmissionPollInterval).
		prevReader := readRuntimeHeap
		prevInterval := heapSampleInterval
		t.Cleanup(func() {
			readRuntimeHeap = prevReader
			heapSampleInterval = prevInterval
		})
		var liveBytes atomic.Uint64
		liveBytes.Store(8 * gib) // 80% of 10 GiB GOMEMLIMIT (> 70% soft-stop)
		readRuntimeHeap = func() runtimeHeapSnapshot {
			v := liveBytes.Load()
			return runtimeHeapSnapshot{liveBytes: v, inUseBytes: v, goMemLimit: 10 * gib, gcCycles: 1}
		}
		heapSampleInterval = 0
		admHeap := newProgramAdmission(8, 4, 4000)
		admHeap.heap.limit = sysmem.MemoryLimit{Bytes: 16 * gib, Known: true}
		activeSib := admHeap.reserveTaskLocked(1, 4, 500, false)
		heapWaiter := admHeap.reserveTaskLocked(1, 4, 500, false)
		heapDone := make(chan error, 1)
		go func() {
			heapDone <- heapWaiter.acquireStaticExecution(context.Background(), 740, 240, 4, nil)
		}()
		select {
		case err := <-heapDone:
			t.Fatalf("heapWaiter bypassed heap soft-stop while activeSib ran: %v", err)
		case <-time.After(40 * time.Millisecond):
		}
		liveBytes.Store(3 * gib) // drop below soft-stop -> timer wakes waiter
		select {
		case err := <-heapDone:
			if err != nil {
				t.Fatalf("heapWaiter acquireStaticExecution: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("heapWaiter did not wake after live heap dropped below soft-stop")
		}
		heapWaiter.close()
		activeSib.close()

		// 6) Idle-core helper envelope & building sibling fair-share cap:
		//    - When 2 active Programs fill memBudget (3588/3600) with pendingReserve==0
		//      and 2 cores idle (shards 2/4), helpers within soloExtraMemBudget are
		//      admitted and not spuriously evicted by memYieldHysteresisPct.
		//    - A sibling still in CreateProgram (building==true) does not reserve
		//      extra fair-share shards away from an active linting sibling.
		admEnv := newProgramAdmissionWithBuildCap(4, 4, 2, 3600)
		admEnv.soloExtraMemBudget = 240
		pBuild := admEnv.reserveTaskLocked(1, 4, 1800, true) // building=true, 1 shard
		pLint := admEnv.reserveTaskLocked(1, 4, 1788, false) // baseMem=3588 <= 3600
		admEnv.pending = []scheduledProgramTask{{index: 2, estimate: 1, weight: 500}}
		// pBuild is still building, so pLint can claim both idle shards (2 -> 4)
		// using the idle-core soloExtraMemBudget envelope (160 <= 240).
		ec1, ok1 := pLint.claimElasticChecker(80, false)
		ec2, ok2 := pLint.claimElasticChecker(80, false)
		if !ok1 || !ok2 {
			t.Fatalf("expected idle-core envelope + building cap to grant 2 helpers, got (%v, %v)", ok1, ok2)
		}
		// Helpers admitted under the idle-core envelope must NOT immediately yield
		// while pendingReserve==0 and baseMem<=memBudget.
		if ec1.TryYield() {
			t.Fatal("helper admitted under idle-core envelope spuriously yielded")
		}
		// Once a 3rd helper would exceed soloExtraMemBudget (240) or shards==limit, deny.
		if _, ok3 := pLint.claimElasticChecker(100, false); ok3 {
			t.Fatal("idle-core envelope exceeded limit/soloExtraMemBudget")
		}
		// Once pBuild finishes building, pLint's surplus helper yields for fair share.
		pBuild.finishBuild(1800)
		if !ec2.TryYield() {
			t.Fatal("expected surplus helper to yield once building sibling entered lint")
		}
		// 7) Shard-based static upgrade gate & helper coordination:
		//    - A 4-shard upgrade must not bypass limit=4 while 3 shards are held.
		//    - Elastic helpers yield when their retirement unblocks a shard-blocked
		//      waiter (baseShards + extraShards <= limit) and do NOT yield when base
		//      shards alone exceed limit (baseShards + extraShards > limit).
		//    - New elastic helper claims are denied when they would block a waiter
		//      that can fit without helpers, and allowed when they cannot.
		//    - An oversized static upgrade (extraShards > limit) waits for active
		//      siblings and proceeds deadlock-free once solo.
		admShardYield := newProgramAdmission(4, 4, 4000)
		elSib := admShardYield.reserveTaskLocked(1, 4, 200, false)
		elH1, okH1 := elSib.claimElasticChecker(50, false)
		elH2, okH2 := elSib.claimElasticChecker(50, false)
		if !okH1 || !okH2 {
			t.Fatalf("elSib claims = (%v, %v), want (true, true)", okH1, okH2)
		}
		shardWaiter := admShardYield.reserveTaskLocked(1, 4, 200, false)
		swDone := make(chan error, 1)
		go func() {
			// Needs 3 shards on limit=4 while elSib holds 1 primary + 2 helpers (shards=3).
			// Base shards = 1, 1 + 3 = 4 <= 4 -> retiring helpers unblocks shardWaiter!
			swDone <- shardWaiter.acquireStaticExecution(context.Background(), 300, 100, 3, nil)
		}()
		deadline = time.Now().Add(2 * time.Second)
		for {
			admShardYield.mu.Lock()
			parked := len(admShardYield.staticUpgradeWaits) == 1
			admShardYield.mu.Unlock()
			if parked {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("timed out waiting for shardWaiter to park")
			}
			time.Sleep(2 * time.Millisecond)
		}
		if _, denied := elSib.claimElasticChecker(50, false); denied {
			t.Fatal("elSib claimed another helper while shardWaiter could fit without helpers")
		}
		if !elH1.TryYield() {
			t.Fatal("expected elH1 to yield to unblock shardWaiter")
		}
		// Still shards=2 (2+3=5 > 4), so shardWaiter remains parked until elH2 yields.
		select {
		case err := <-swDone:
			t.Fatalf("shardWaiter unblocked prematurely with 2 shards still held: %v", err)
		case <-time.After(25 * time.Millisecond):
		}
		if _, denied := elSib.claimElasticChecker(50, false); denied {
			t.Fatal("elSib reclaimed helper that would keep shardWaiter blocked")
		}
		if !elH2.TryYield() {
			t.Fatal("expected elH2 to yield to unblock shardWaiter")
		}
		select {
		case err := <-swDone:
			if err != nil {
				t.Fatalf("shardWaiter acquireStaticExecution: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("shardWaiter did not unblock once shards dropped to 1 (1+3<=4)")
		}
		shardWaiter.close()
		elSib.close()

		// Unfixable shard waiter (baseShards=2 + extraShards=4 > limit=4):
		// elastic sibling keeps its helper and finishes faster; once sibling closes,
		// oversized/4-shard waiter proceeds deadlock-free.
		admUnfix := newProgramAdmission(4, 4, 4000)
		staticBase := admUnfix.reserveTaskLocked(1, 1, 200, false)
		elBase := admUnfix.reserveTaskLocked(1, 4, 200, false)
		elKeep, okKeep := elBase.claimElasticChecker(50, false)
		if !okKeep {
			t.Fatal("elBase failed to claim helper")
		}
		bigWaiter := admUnfix.reserveTaskLocked(1, 8, 200, false)
		bigDone := make(chan error, 1)
		go func() {
			// Needs 8 shards (> limit=4): cannot fit even with 0 helpers while siblings run.
			bigDone <- bigWaiter.acquireStaticExecution(context.Background(), 300, 100, 8, nil)
		}()
		deadline = time.Now().Add(2 * time.Second)
		for {
			admUnfix.mu.Lock()
			parked := len(admUnfix.staticUpgradeWaits) == 1
			admUnfix.mu.Unlock()
			if parked {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("timed out waiting for bigWaiter to park")
			}
			time.Sleep(2 * time.Millisecond)
		}
		if elKeep.TryYield() {
			t.Fatal("elBase helper yielded even though retiring helpers cannot unblock 8-shard bigWaiter")
		}
		elKeep.Release()
		elBase.close()
		select {
		case err := <-bigDone:
			t.Fatalf("oversized bigWaiter unblocked while staticBase still active: %v", err)
		case <-time.After(25 * time.Millisecond):
		}
		staticBase.close()
		select {
		case err := <-bigDone:
			if err != nil {
				t.Fatalf("oversized bigWaiter acquireStaticExecution: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("oversized bigWaiter deadlocked after all siblings closed")
		}
		bigWaiter.close()
	})

	t.Run("non-reclaimable-owner-leased-elastic-hint-retains-full-checker-count", func(t *testing.T) {
		prevLimit := hostMemoryLimit
		hostMemoryLimit = func() sysmem.MemoryLimit {
			// 4 GiB sets maxPrograms=2 so load 2 stays queued while loads 0 & 1
			// start; GOMAXPROCS=4 sets limit=4 shards total.
			return sysmem.MemoryLimit{Bytes: 4 * gib, Known: true}
		}
		t.Cleanup(func() { hostMemoryLimit = prevLimit })
		prevProcs := runtime.GOMAXPROCS(4)
		t.Cleanup(func() { runtime.GOMAXPROCS(prevProcs) })

		root := "/non-reclaimable-retain"
		overlay := make(map[string]string, 40)
		names := make([]string, 0, 40)
		for i := range 40 {
			name := tspath.ResolvePath(root, fmt.Sprintf("f_%02d.ts", i))
			overlay[name] = fmt.Sprintf("export const x_%d: number = %d;\n", i, i)
			names = append(names, name)
		}
		fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), overlay)
		host := hostfs.CreateCompilerHost(root, fs)
		cfg := testLinterParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue}, names, host)
		raw, err := hostfs.CreateProgramFromParsedConfigLenient(false, cfg, host)
		if err != nil {
			t.Fatalf("CreateProgram: %v", err)
		}
		prog := program.NewFromCompiler(raw)
		if prog.HasReclaimableCheckerPool() {
			t.Fatal("expected non-reclaimable default checker pool")
		}

		// Load 0 has ElasticCheckers=true, CheckerCount=4, non-reclaimable pool,
		// and owner-leased ReleaseFunc != nil. Load 1 holds 1 shard initially so
		// Load 0 must wait in acquireStaticExecution instead of oversubscribing
		// 1+4=5 > 4 shards (and while parked, Load 2 must not sneak ahead). Once
		// Load 1 closes, Load 0 upgrades to all 4 shards (== limit) and enters
		// its plugin dispatch; because Load 0 retains all 4 shards until close,
		// Load 2 must stay blocked until Load 0 exits its plugin.
		inPlugin := make(chan struct{})
		releasePlugin := make(chan struct{})
		load0Prepared := make(chan struct{})
		markLoad0Prepared := sync.OnceFunc(func() { close(load0Prepared) })
		load1Entered := make(chan struct{})
		releaseLoad1 := make(chan struct{})
		load2Started := make(chan struct{})
		markLoad2 := sync.OnceFunc(func() { close(load2Started) })

		loads := []GenerationLoad{
			{
				TargetCount:     len(names),
				RootFileCount:   len(names),
				CheckerCount:    4,
				ElasticCheckers: true,
				Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					return Generation{
						Native: NativeGeneration{
							Programs:         []*program.Program{prog},
							TargetsByProgram: [][]string{names},
							Cwd:              root,
							RulesForFile: func(sf *ast.SourceFile) []rule.ConfiguredRule {
								if sf != nil && sf.FileName().AsString() == names[0] {
									return []rule.ConfiguredRule{{
										Name:               "typed-plugin/rule",
										Severity:           rule.SeverityError,
										RequiresTypeInfo:   true,
										IsEslintPluginRule: true,
									}}
								}
								return nil
							},
						},
						Plugin: &PluginGeneration{
							ConfigForFile: func(string) EslintPluginFileConfig {
								return EslintPluginFileConfig{TypeServices: true}
							},
						},
						Target: TargetProjection{
							ReadText: func(_ string, source ast.SourceFileLike) (string, error) {
								markLoad0Prepared()
								return source.Text(), nil
							},
						},
					}, func() {}, nil
				},
			},
			{
				TargetCount:     1,
				RootFileCount:   1,
				CheckerCount:    1,
				ElasticCheckers: false,
				Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					// Wait until load 0 has finished target preparation so load 0
					// reaches acquireStaticExecution before load 1 is released.
					<-load0Prepared
					close(load1Entered)
					<-releaseLoad1
					return Generation{
						Native: NativeGeneration{
							Programs:         []*program.Program{prog},
							TargetsByProgram: [][]string{names[:1]},
							Cwd:              root,
							RulesForFile:     func(*ast.SourceFile) []rule.ConfiguredRule { return nil },
						},
					}, nil, nil
				},
			},
			{
				TargetCount:     1,
				RootFileCount:   1,
				CheckerCount:    1,
				ElasticCheckers: false,
				Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					markLoad2()
					return Generation{
						Native: NativeGeneration{
							Programs:         []*program.Program{prog},
							TargetsByProgram: [][]string{names[:1]},
							Cwd:              root,
							RulesForFile:     func(*ast.SourceFile) []rule.ConfiguredRule { return nil },
						},
					}, nil, nil
				},
			},
		}
		disp := EslintPluginDispatchFunc(func(_ context.Context, req EslintPluginLintRequest) (*EslintPluginLintResult, error) {
			close(inPlugin)
			<-releasePlugin
			results := make([]EslintPluginFileResult, len(req.Files))
			for i, f := range req.Files {
				results[i].FilePath = f.Path
			}
			return &EslintPluginLintResult{Results: results}, nil
		})
		done := make(chan error, 1)
		go func() {
			_, err := RunPipeline(context.Background(), NewLintRequest(
				pipelinePlanProvider{plan: GenerationPlan{Loads: loads}},
				ObservationPolicy{ProgramExecution: ProgramPhases, Plugin: PluginAfterNativeJoined},
				disp,
			))
			done <- err
		}()
		select {
		case <-load1Entered:
		case err := <-done:
			close(releasePlugin)
			t.Fatalf("RunPipeline exited early before load 1 entered: %v", err)
		case <-time.After(5 * time.Second):
			close(releasePlugin)
			close(releaseLoad1)
			t.Fatal("timed out waiting for load 1 to enter")
		}
		// While load 1 holds 1 shard on GOMAXPROCS=4, load 0 (needing 4 static
		// shards) must NOT oversubscribe into plugin dispatch, nor let load 2 start.
		select {
		case <-inPlugin:
			close(releaseLoad1)
			close(releasePlugin)
			t.Fatal("load 0 upgraded to 4 static shards while load 1 still held 1 shard on limit=4")
		case <-load2Started:
			close(releaseLoad1)
			close(releasePlugin)
			t.Fatal("load 2 started while load 0 and load 1 were active")
		case <-time.After(60 * time.Millisecond):
		}
		close(releaseLoad1)
		select {
		case <-inPlugin:
		case err := <-done:
			t.Fatalf("RunPipeline exited early before plugin: %v", err)
		case <-time.After(5 * time.Second):
			close(releasePlugin)
			t.Fatal("timed out waiting for load 0 plugin dispatch")
		}
		select {
		case <-load2Started:
			close(releasePlugin)
			t.Fatal("load 2 started while owner-leased non-reclaimable load 0 should still retain all 4 shards")
		case <-time.After(80 * time.Millisecond):
		}
		close(releasePlugin)
		if err := <-done; err != nil {
			t.Fatalf("RunPipeline: %v", err)
		}
	})
}

func buildCircularDefaultsReuseFixture(t *testing.T, root string, explicitCheckers *int) (*program.Program, []string) {
	t.Helper()
	genExports := func(n int) string {
		var sb strings.Builder
		for i := range n {
			fmt.Fprintf(&sb, "export const v%02d = %d;\n", i, i)
		}
		return sb.String()
	}
	filler40 := genExports(40)
	overlay := make(map[string]string, 20)
	names := make([]string, 0, 20)
	addFile := func(base, text string) {
		name := tspath.ResolvePath(root, base)
		overlay[name] = text
		names = append(names, name)
	}
	// Nine 40-export files before a.ts, then a.ts, b.ts, then nine 40-export files
	// after b.ts so fixed elastic partitioning places a.ts and b.ts in separate
	// partitions (testing reuse invariance across observations).
	for i := range 9 {
		addFile(fmt.Sprintf("pre_%02d.ts", i), filler40)
	}
	addFile("a.ts", "import { f } from './b';\n// eslint-disable-next-line test/circular-any-call\nf();\n"+genExports(100))
	addFile("b.ts", "// eslint-disable-next-line test/circular-any-call\nexport const f = (x = g()) => x;\nconst g = (x = f()) => x;\nf();\n")
	for i := range 9 {
		addFile(fmt.Sprintf("post_%02d.ts", i), filler40)
	}
	fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), overlay)
	host := hostfs.CreateCompilerHost(root, fs)
	opts := &core.CompilerOptions{
		NoLib:         core.TSTrue,
		Strict:        core.TSTrue,
		NoImplicitAny: core.TSFalse,
		Checkers:      explicitCheckers,
	}
	cfg := testLinterParsedCommandLine(opts, names, host)
	raw, err := hostfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
		false,
		cfg,
		host,
		false,
		program.NewReclaimableCheckerPoolFactory(len(names), names),
	)
	if err != nil {
		t.Fatalf("CreateProgram(%s): %v", root, err)
	}
	return program.NewFromCompiler(raw), names
}

func circularUnsafeCallTestRule(onFile func(fileName string, chk *checker.Checker)) rule.ConfiguredRule {
	return rule.ConfiguredRule{
		Name:             "test/circular-any-call",
		RequiresTypeInfo: true,
		Run: func(ctx rule.RuleContext) rule.RuleListeners {
			if onFile != nil && ctx.SourceFile != nil {
				onFile(ctx.SourceFile.FileName().AsString(), ctx.TypeChecker)
			}
			return rule.RuleListeners{
				ast.KindVariableDeclaration: func(node *ast.Node) {
					if ctx.TypeChecker == nil || node == nil {
						return
					}
					decl := node.AsVariableDeclaration()
					if decl == nil || decl.Initializer == nil {
						return
					}
					_ = ctx.TypeChecker.GetTypeAtLocation(decl.Initializer)
				},
				ast.KindCallExpression: func(node *ast.Node) {
					if ctx.TypeChecker == nil || node == nil {
						return
					}
					call := node.AsCallExpression()
					if call == nil || call.Expression == nil {
						return
					}
					typ := ctx.TypeChecker.GetTypeAtLocation(call.Expression)
					if typ != nil && typ.Flags()&checker.TypeFlagsAny != 0 {
						ctx.ReportNode(node, rule.RuleMessage{
							Id:          "unsafeCall",
							Description: "unsafe call of any-typed value",
						})
					}
				},
			}
		},
	}
}

func sortedDiagnosticKeys(diags []rule.RuleDiagnostic) []string {
	out := make([]string, 0, len(diags))
	for _, d := range diags {
		base := tspath.GetBaseFileName(d.FilePath)
		out = append(out, fmt.Sprintf("%s:%d:%s", base, d.Range.Pos(), d.RuleName))
	}
	slices.Sort(out)
	return out
}

// Regression test: reusing an unchanged Program across multiple RunLinter calls
// on the same immutable LintPlan must preserve identical elastic checker
// partitions and produce identical diagnostics on every call.
func TestReviewPlanReuseWithFixedPartitions(t *testing.T) {
	prevProcs := runtime.GOMAXPROCS(4)
	t.Cleanup(func() { runtime.GOMAXPROCS(prevProcs) })

	explicitTwo := 2
	cases := []struct {
		name     string
		checkers *int
	}{
		{name: "automatic-sizing", checkers: nil},
		{name: "explicit-checkers-2", checkers: &explicitTwo},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			prog, names := buildCircularDefaultsReuseFixture(t, "/review-plan-reuse-"+tc.name, tc.checkers)
			var chkMu sync.Mutex
			var aChk, bChk *checker.Checker
			testRule := circularUnsafeCallTestRule(func(fileName string, chk *checker.Checker) {
				chkMu.Lock()
				switch tspath.GetBaseFileName(fileName) {
				case "a.ts":
					aChk = chk
				case "b.ts":
					bChk = chk
				}
				chkMu.Unlock()
			})
			plan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
				Programs:         []*program.Program{prog},
				TargetsByProgram: [][]string{names},
				GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
					return []rule.ConfiguredRule{testRule}
				},
			})

			runOnce := func(callLabel string) []string {
				chkMu.Lock()
				aChk, bChk = nil, nil
				chkMu.Unlock()
				var mu sync.Mutex
				var diags []rule.RuleDiagnostic
				res, err := RunLinter(RunLinterOptions{
					LintPlan: plan,
					Consumer: rule.DiagnosticConsumer{
						Report: func(d rule.RuleDiagnostic) {
							mu.Lock()
							diags = append(diags, d)
							mu.Unlock()
						},
					},
				})
				if err != nil {
					t.Fatalf("RunLinter(%s): %v", callLabel, err)
				}
				if res.LintedFileCount != int32(len(names)) {
					t.Fatalf("%s: LintedFileCount = %d, want %d", callLabel, res.LintedFileCount, len(names))
				}
				chkMu.Lock()
				gotA, gotB := aChk, bChk
				chkMu.Unlock()
				if gotA == nil || gotB == nil {
					t.Fatalf("%s: missing checker observation a=%p b=%p", callLabel, gotA, gotB)
				}
				if tc.checkers == nil && gotA == gotB {
					t.Fatalf("%s: automatic elastic reuse collapsed a.ts and b.ts onto the same checker %p", callLabel, gotA)
				}
				return sortedDiagnosticKeys(diags)
			}

			first := runOnce("call-1")
			second := runOnce("call-2")
			if !reflect.DeepEqual(first, second) {
				t.Fatalf("%s: reused immutable plan diverged between call 1 and call 2: first=%v second=%v",
					tc.name, first, second)
			}

			// Interleave GetChecker + ShrinkCheckersAfterNative and re-run a 3rd time.
			sf := prog.GetSourceFile(names[0])
			chk, rel := prog.TypeCheckerForFileExclusive(context.Background(), sf)
			if chk == nil {
				t.Fatal("TypeCheckerForFileExclusive returned nil")
			}
			rel()
			prog.ShrinkCheckersAfterNative(sf)
			third := runOnce("call-3")
			if !reflect.DeepEqual(first, third) {
				t.Fatalf("%s: reused immutable plan diverged on call 3 after GetChecker/Shrink: first=%v third=%v",
					tc.name, first, third)
			}
			// Verify fixture sensitivity: single-threaded (a.ts + b.ts on one checker)
			// produces diagnostics on b.ts whereas separate elastic partitions do not.
			if tc.checkers == nil {
				if len(first) != 0 {
					t.Fatalf("automatic-sizing separate partitions diagnostics = %v, want empty", first)
				}
				progSingle, namesSingle := buildCircularDefaultsReuseFixture(t, "/review-plan-reuse-single-check", nil)
				singlePlan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
					Programs:         []*program.Program{progSingle},
					TargetsByProgram: [][]string{namesSingle},
					GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
						return []rule.ConfiguredRule{circularUnsafeCallTestRule(nil)}
					},
				})
				var singleDiags []rule.RuleDiagnostic
				if _, err := RunLinter(RunLinterOptions{
					LintPlan:       singlePlan,
					SingleThreaded: true,
					Consumer: rule.DiagnosticConsumer{
						Report: func(d rule.RuleDiagnostic) { singleDiags = append(singleDiags, d) },
					},
				}); err != nil {
					t.Fatalf("RunLinter(SingleThreaded): %v", err)
				}
				if len(singleDiags) == 0 {
					t.Fatal("fixture failed to reproduce circular-default cross-file sensitivity on single checker")
				}
			}
		})
	}
}

// Regression test: two RunPipeline calls borrowing the same owner-managed
// Program must release both leases and produce identical diagnostics on every
// observation (both single-load and multi-load elastic plans).
func TestReviewBorrowedGeneration(t *testing.T) {
	prevProcs := runtime.GOMAXPROCS(4)
	t.Cleanup(func() { runtime.GOMAXPROCS(prevProcs) })

	for _, multiLoad := range []bool{false, true} {
		name := "single-load"
		if multiLoad {
			name = "multi-load-elastic"
		}
		t.Run(name, func(t *testing.T) {
			root := "/review-borrowed-" + name
			prog, names := buildCircularDefaultsReuseFixture(t, root, nil)
			var chkMu sync.Mutex
			var aChk, bChk *checker.Checker
			testRule := circularUnsafeCallTestRule(func(fileName string, chk *checker.Checker) {
				chkMu.Lock()
				switch tspath.GetBaseFileName(fileName) {
				case "a.ts":
					aChk = chk
				case "b.ts":
					bChk = chk
				}
				chkMu.Unlock()
			})

			var extraProg *program.Program
			var extraNames []string
			if multiLoad {
				extraProg, extraNames = buildCircularDefaultsReuseFixture(t, root+"-sibling", nil)
			}

			runObservation := func(obsLabel string) []string {
				chkMu.Lock()
				aChk, bChk = nil, nil
				chkMu.Unlock()
				var leasesReleased atomic.Int32
				loads := []GenerationLoad{{
					TargetCount:     len(names),
					RootFileCount:   len(names),
					CheckerCount:    4,
					ElasticCheckers: true,
					Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
						return Generation{
							Native: NativeGeneration{
								Programs:         []*program.Program{prog},
								TargetsByProgram: [][]string{names},
								Cwd:              root,
								RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
									return []rule.ConfiguredRule{testRule}
								},
							},
						}, func() { leasesReleased.Add(1) }, nil
					},
				}}
				wantLeases := int32(1)
				if multiLoad {
					wantLeases = 2
					loads = append(loads, GenerationLoad{
						TargetCount:     len(extraNames),
						RootFileCount:   len(extraNames),
						CheckerCount:    4,
						ElasticCheckers: true,
						Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
							return Generation{
								Native: NativeGeneration{
									Programs:         []*program.Program{extraProg},
									TargetsByProgram: [][]string{extraNames},
									Cwd:              root + "-sibling",
									RulesForFile:     func(*ast.SourceFile) []rule.ConfiguredRule { return nil },
								},
							}, func() { leasesReleased.Add(1) }, nil
						},
					})
				}
				res, err := RunPipeline(context.Background(), NewLintRequest(
					pipelinePlanProvider{plan: GenerationPlan{Loads: loads}},
					ObservationPolicy{ProgramExecution: ProgramPhases, Plugin: PluginAfterNativeJoined},
					nil,
				))
				if err != nil {
					t.Fatalf("RunPipeline: %v", err)
				}
				if got := leasesReleased.Load(); got != wantLeases {
					t.Fatalf("%s: leases released = %d, want %d", obsLabel, got, wantLeases)
				}
				chkMu.Lock()
				gotA, gotB := aChk, bChk
				chkMu.Unlock()
				if gotA == nil || gotB == nil || gotA == gotB {
					t.Fatalf("%s: borrowed elastic observation collapsed a.ts and b.ts onto same checker (%p vs %p)", obsLabel, gotA, gotB)
				}
				return sortedDiagnosticKeys(res.Observation.Native.Diagnostics)
			}

			first := runObservation("obs-1")
			second := runObservation("obs-2")
			if !reflect.DeepEqual(first, second) {
				t.Fatalf("%s: borrowed Program diagnostics diverged between observation 1 and 2: first=%v second=%v",
					name, first, second)
			}
			if len(first) != 0 {
				t.Fatalf("%s: borrowed elastic separate-partition diagnostics = %v, want empty", name, first)
			}
		})
	}
}

// Regression test: on GOMAXPROCS=4, a four-shard static upgrade (elastic-hinted
// 200-file load pre-initialized via NoEmitDiagnostics) must check the full
// shard increase (4) against available slots instead of starting with only one
// free slot beside a 3-shard static load (which previously ran 7 overlapping
// native checker callbacks on 4 cores).
func TestReviewStaticShardsOnFourCores(t *testing.T) {
	prevProcs := runtime.GOMAXPROCS(4)
	t.Cleanup(func() { runtime.GOMAXPROCS(prevProcs) })
	prevLimit := hostMemoryLimit
	hostMemoryLimit = func() sysmem.MemoryLimit {
		return sysmem.MemoryLimit{Bytes: 16 * gib, Known: true}
	}
	t.Cleanup(func() { hostMemoryLimit = prevLimit })

	buildInitPool := func(root string, fileCount int, checkers int) (*program.Program, []string) {
		overlay := make(map[string]string, fileCount)
		names := make([]string, 0, fileCount)
		for i := range fileCount {
			name := tspath.ResolvePath(root, fmt.Sprintf("f_%03d.ts", i))
			overlay[name] = fmt.Sprintf("export const v_%d: number = %d;\n", i, i)
			names = append(names, name)
		}
		fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), overlay)
		host := hostfs.CreateCompilerHost(root, fs)
		c := checkers
		cfg := testLinterParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue, Checkers: &c}, names, host)
		if checkers == 4 {
			// Leave Checkers nil on the 200-file load so it uses automatic reclaimable
			// sizing (4 checkers) and carries ElasticCheckers=true, then pre-initialize
			// via NoEmitDiagnostics so acquireStaticExecution must gate its 4-shard upgrade.
			cfg = testLinterParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue}, names, host)
		}
		raw, err := hostfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
			false,
			cfg,
			host,
			false,
			program.NewReclaimableCheckerPoolFactory(fileCount, names),
		)
		if err != nil {
			t.Fatalf("CreateProgram(%s): %v", root, err)
		}
		prog := program.NewFromCompiler(raw)
		_ = prog.NoEmitDiagnostics(context.Background())
		if got := prog.ConfiguredCheckerCount(); got != checkers {
			t.Fatalf("%s: ConfiguredCheckerCount = %d, want %d", root, got, checkers)
		}
		return prog, names
	}

	for _, elasticHint := range []bool{true, false} {
		label := "static-both"
		if elasticHint {
			label = "elastic-hint-4-plus-static-3"
		}
		t.Run(label, func(t *testing.T) {
			prog200, names200 := buildInitPool("/review-static-4c-200-"+label, 200, 4)
			prog40, names40 := buildInitPool("/review-static-4c-40-"+label, 40, 3)

			var (
				activeCallbacks atomic.Int32
				peakCallbacks   atomic.Int32
				lintedFiles     atomic.Int32
				static3Started  = make(chan struct{})
				markStatic3     = sync.OnceFunc(func() { close(static3Started) })
			)
			recordPeak := func(cur int32) {
				for {
					old := peakCallbacks.Load()
					if cur <= old || peakCallbacks.CompareAndSwap(old, cur) {
						return
					}
				}
			}
			makeRule := func(hold time.Duration, onEnter func()) rule.ConfiguredRule {
				return rule.ConfiguredRule{
					Name:             "test/count-overlapping-checkers",
					RequiresTypeInfo: true,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						if onEnter != nil {
							onEnter()
						}
						cur := activeCallbacks.Add(1)
						recordPeak(cur)
						time.Sleep(hold)
						activeCallbacks.Add(-1)
						lintedFiles.Add(1)
						return nil
					},
				}
			}

			loads := []GenerationLoad{
				{
					TargetCount:     len(names200),
					RootFileCount:   len(names200),
					CheckerCount:    4,
					ElasticCheckers: elasticHint,
					Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
						if elasticHint {
							// Wait briefly so the 40-file static load claims its 3 shards
							// before the 200-file load hits acquireStaticExecution, reliably
							// exercising the 3-occupied + 4-requested > 4 upgrade boundary.
							select {
							case <-static3Started:
							case <-time.After(2 * time.Second):
							}
						}
						return Generation{
							Native: NativeGeneration{
								Programs:         []*program.Program{prog200},
								TargetsByProgram: [][]string{names200},
								Cwd:              "/review-static-4c-200-" + label,
								RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
									return []rule.ConfiguredRule{makeRule(2*time.Millisecond, nil)}
								},
							},
						}, nil, nil
					},
				},
				{
					TargetCount:     len(names40),
					RootFileCount:   len(names40),
					CheckerCount:    3,
					ElasticCheckers: false,
					Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
						return Generation{
							Native: NativeGeneration{
								Programs:         []*program.Program{prog40},
								TargetsByProgram: [][]string{names40},
								Cwd:              "/review-static-4c-40-" + label,
								RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
									return []rule.ConfiguredRule{makeRule(5*time.Millisecond, markStatic3)}
								},
							},
						}, nil, nil
					},
				},
			}

			_, err := RunPipeline(context.Background(), NewLintRequest(
				pipelinePlanProvider{plan: GenerationPlan{Loads: loads}},
				ObservationPolicy{ProgramExecution: ProgramPhases, Plugin: PluginAfterNativeJoined},
				nil,
			))
			if err != nil {
				t.Fatalf("RunPipeline(%s): %v", label, err)
			}
			if got := lintedFiles.Load(); got != 240 {
				t.Fatalf("%s: linted files = %d, want 240", label, got)
			}
			if got := peakCallbacks.Load(); got > 4 {
				t.Fatalf("%s: peak concurrent native checker callbacks = %d, want <= 4", label, got)
			}
		})
	}
}

// Regression test: live typeservice.Session checker identity must survive
// subsequent RunElasticNativeLint calls on the same elastic-only Program
// (covering progressive enrichment and concurrent/sequential reuse).
func TestReviewTypeserviceSessionSurvivesElasticReuse(t *testing.T) {
	prevProcs := runtime.GOMAXPROCS(4)
	t.Cleanup(func() { runtime.GOMAXPROCS(prevProcs) })

	for _, fileCount := range []int{2, 20} {
		label := fmt.Sprintf("files-%d", fileCount)
		t.Run(label, func(t *testing.T) {
			root := "/review-ts-session-reuse-" + label
			overlay := make(map[string]string, fileCount)
			names := make([]string, 0, fileCount)
			for i := range fileCount {
				name := tspath.ResolvePath(root, fmt.Sprintf("f_%02d.ts", i))
				overlay[name] = fmt.Sprintf("export const x_%d: number = %d;\n", i, i)
				names = append(names, name)
			}
			fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), overlay)
			host := hostfs.CreateCompilerHost(root, fs)
			cfg := testLinterParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue}, names, host)
			raw, err := hostfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
				false, cfg, host, false, program.NewReclaimableCheckerPoolFactory(len(names), names),
			)
			if err != nil {
				t.Fatalf("CreateProgram: %v", err)
			}
			prog := program.NewFromCompiler(raw)
			sfs := make([]*ast.SourceFile, 0, len(names))
			for _, name := range names {
				sfs = append(sfs, prog.GetSourceFile(name))
			}

			// Call 1: initialize pool in elastic-only mode.
			plan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
				Programs:         []*program.Program{prog},
				TargetsByProgram: [][]string{names},
				GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
					return []rule.ConfiguredRule{{
						Name:             "test/noop-typed",
						RequiresTypeInfo: true,
						Run:              func(rule.RuleContext) rule.RuleListeners { return nil },
					}}
				},
			})
			if _, err := RunLinter(RunLinterOptions{LintPlan: plan}); err != nil {
				t.Fatalf("RunLinter(call 1): %v", err)
			}

			// Open a live typeservice.Session and bind primarySlot.checker via Query 1.
			sess, err := typeservice.New(context.Background(), prog, sfs)
			if err != nil {
				t.Fatalf("typeservice.New: %v", err)
			}
			defer sess.Close()
			binding, err := sess.BindTarget(sfs[0])
			if err != nil {
				t.Fatalf("BindTarget: %v", err)
			}
			if _, err := sess.Query(context.Background(), typeservice.Query{
				Scope:   binding.Scope,
				Request: &typeservice.CheckerRequest{Op: "void"},
			}); err != nil {
				t.Fatalf("typeservice Query 1: %v", err)
			}

			// Call 2: RunLinter reuses the same Program via RunElasticNativeLint.
			if _, err := RunLinter(RunLinterOptions{LintPlan: plan}); err != nil {
				t.Fatalf("RunLinter(call 2): %v", err)
			}

			// Query 2 on the still-live Session must succeed without ErrClosed.
			if _, err := sess.Query(context.Background(), typeservice.Query{
				Scope:   binding.Scope,
				Request: &typeservice.CheckerRequest{Op: "void"},
			}); err != nil {
				t.Fatalf("typeservice Query 2 after elastic reuse failed: %v", err)
			}
		})
	}
}

// Regression test: RunPipeline must apply identical elastic gating across
// single-load and multi-load plans (ElasticCheckers=false, borrowed/typed-plugin
// non-downgradable modes, and NativeGeneration.SingleThreaded=true).
func TestReviewPipelineSingleAndMultiLoadElasticParity(t *testing.T) {
	prevProcs := runtime.GOMAXPROCS(4)
	t.Cleanup(func() { runtime.GOMAXPROCS(prevProcs) })

	// 1) Borrowed Program reused between 1-load and 2-load with ElasticCheckers=false:
	//    both observations must use static execution and emit identical diagnostics.
	t.Run("borrowed-elastic-false-1-load-vs-2-load", func(t *testing.T) {
		root := "/review-parity-elastic-false"
		prog, names := buildCircularDefaultsReuseFixture(t, root, nil)
		siblingProg, siblingNames := buildCircularDefaultsReuseFixture(t, root+"-sib", nil)
		testRule := circularUnsafeCallTestRule(nil)

		runObs := func(twoLoads bool) []string {
			loads := []GenerationLoad{{
				TargetCount:     len(names),
				RootFileCount:   len(names),
				CheckerCount:    4,
				ElasticCheckers: false,
				Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					return Generation{
						Native: NativeGeneration{
							Programs:         []*program.Program{prog},
							TargetsByProgram: [][]string{names},
							Cwd:              root,
							RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
								return []rule.ConfiguredRule{testRule}
							},
						},
					}, func() {}, nil
				},
			}}
			if twoLoads {
				loads = append(loads, GenerationLoad{
					TargetCount:     len(siblingNames),
					RootFileCount:   len(siblingNames),
					CheckerCount:    4,
					ElasticCheckers: false,
					Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
						return Generation{
							Native: NativeGeneration{
								Programs:         []*program.Program{siblingProg},
								TargetsByProgram: [][]string{siblingNames},
								Cwd:              root + "-sib",
								RulesForFile:     func(*ast.SourceFile) []rule.ConfiguredRule { return nil },
							},
						}, func() {}, nil
					},
				})
			}
			res, err := RunPipeline(context.Background(), NewLintRequest(
				pipelinePlanProvider{plan: GenerationPlan{Loads: loads}},
				ObservationPolicy{ProgramExecution: ProgramPhases, Plugin: PluginAfterNativeJoined},
				nil,
			))
			if err != nil {
				t.Fatalf("RunPipeline(twoLoads=%v): %v", twoLoads, err)
			}
			return sortedDiagnosticKeys(res.Observation.Native.Diagnostics)
		}

		oneLoad := runObs(false)
		twoLoads := runObs(true)
		if !reflect.DeepEqual(oneLoad, twoLoads) {
			t.Fatalf("ElasticCheckers=false diverged between 1-load and 2-load: 1-load=%v 2-load=%v", oneLoad, twoLoads)
		}
		if prog.CanRunElasticNativeLint() {
			t.Fatal("ElasticCheckers=false 1-load unexpectedly ran elastic mode instead of static")
		}
	})

	// 2) NativeGeneration.SingleThreaded=true with GenerationPlan.SingleThreaded=false
	//    and ElasticCheckers=true must route through acquireStaticExecution rather
	//    than bypassing static memory/shard admission.
	t.Run("native-single-threaded-routes-through-static-gate", func(t *testing.T) {
		prevLimit := hostMemoryLimit
		hostMemoryLimit = func() sysmem.MemoryLimit {
			return sysmem.MemoryLimit{Bytes: 8 * gib, Known: true}
		}
		t.Cleanup(func() { hostMemoryLimit = prevLimit })

		buildFresh := func(root string, count int) (*program.Program, []string) {
			overlay := make(map[string]string, count)
			names := make([]string, 0, count)
			for i := range count {
				name := tspath.ResolvePath(root, fmt.Sprintf("f_%03d.ts", i))
				overlay[name] = fmt.Sprintf("export const v_%d: number = %d;\n", i, i)
				names = append(names, name)
			}
			fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), overlay)
			host := hostfs.CreateCompilerHost(root, fs)
			cfg := testLinterParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue}, names, host)
			raw, err := hostfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
				false, cfg, host, false, program.NewReclaimableCheckerPoolFactory(count, names),
			)
			if err != nil {
				t.Fatalf("CreateProgram(%s): %v", root, err)
			}
			return program.NewFromCompiler(raw), names
		}

		prog0, names0 := buildFresh("/review-native-st-0", 500)
		prog1, names1 := buildFresh("/review-native-st-1", 500)
		var activeLoads, peakLoads atomic.Int32
		makeLoad := func(prog *program.Program, names []string, root string) GenerationLoad {
			return GenerationLoad{
				TargetCount:     len(names),
				RootFileCount:   len(names),
				CheckerCount:    4,
				ElasticCheckers: true,
				Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					return Generation{
						Native: NativeGeneration{
							Programs:         []*program.Program{prog},
							TargetsByProgram: [][]string{names},
							Cwd:              root,
							SingleThreaded:   true,
							RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
								return []rule.ConfiguredRule{{
									Name:             "test/track-load",
									RequiresTypeInfo: true,
									Run: func(rule.RuleContext) rule.RuleListeners {
										return nil
									},
								}}
							},
						},
					}, func() {}, nil
				},
			}
		}
		// Wrap first file callback to track concurrent loads in native lint.
		loads := []GenerationLoad{
			makeLoad(prog0, names0, "/review-native-st-0"),
			makeLoad(prog1, names1, "/review-native-st-1"),
		}
		for idx := range loads {
			origAcquire := loads[idx].Acquire
			target0 := names0[0]
			if idx == 1 {
				target0 = names1[0]
			}
			loads[idx].Acquire = func(ctx context.Context) (Generation, ReleaseFunc, error) {
				gen, rel, err := origAcquire(ctx)
				if err != nil {
					return gen, rel, err
				}
				var entered sync.Once
				gen.Native.RulesForFile = func(sf *ast.SourceFile) []rule.ConfiguredRule {
					if sf != nil && sf.FileName().AsString() == target0 {
						return []rule.ConfiguredRule{{
							Name:             "test/track-concurrent-st",
							RequiresTypeInfo: true,
							Run: func(rule.RuleContext) rule.RuleListeners {
								entered.Do(func() {
									cur := activeLoads.Add(1)
									for {
										old := peakLoads.Load()
										if cur <= old || peakLoads.CompareAndSwap(old, cur) {
											break
										}
									}
									time.Sleep(40 * time.Millisecond)
									activeLoads.Add(-1)
								})
								return nil
							},
						}}
					}
					return nil
				}
				return gen, rel, nil
			}
		}
		if _, err := RunPipeline(context.Background(), NewLintRequest(
			pipelinePlanProvider{plan: GenerationPlan{Loads: loads}},
			ObservationPolicy{ProgramExecution: ProgramPhases, Plugin: PluginAfterNativeJoined},
			nil,
		)); err != nil {
			t.Fatalf("RunPipeline: %v", err)
		}
		if got := peakLoads.Load(); got > 1 {
			t.Fatalf("NativeGeneration.SingleThreaded loads bypassed static admission: peak concurrent = %d, want 1", got)
		}
	})

	// 3) Single-load ElasticCheckers=true with mixed [reclaimable, unboundSourceOnly]
	//    (e.g., 1 tsconfig + unbound .js config) OR multi-Program BuildProjects fallback
	//    must still run RunElasticNativeLint on each eligible reclaimable Program.
	t.Run("single-load-mixed-unbound-and-multi-program-runs-elastic", func(t *testing.T) {
		buildReclaim := func(root string, count int) (*program.Program, []string) {
			overlay := make(map[string]string, count)
			names := make([]string, 0, count)
			for i := range count {
				name := tspath.ResolvePath(root, fmt.Sprintf("m_%02d.ts", i))
				overlay[name] = fmt.Sprintf("export const v_%d: number = %d;\n", i, i)
				names = append(names, name)
			}
			fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), overlay)
			host := hostfs.CreateCompilerHost(root, fs)
			cfg := testLinterParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue}, names, host)
			raw, err := hostfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
				false, cfg, host, false, program.NewReclaimableCheckerPoolFactory(count, names),
			)
			if err != nil {
				t.Fatalf("CreateProgram(%s): %v", root, err)
			}
			return program.NewFromCompiler(raw), names
		}

		// Case A: 1 reclaimable typed Program + 1 unbound source-only Program in one load.
		typedProg, typedNames := buildReclaim("/review-mixed-unbound-typed", 24)
		unboundRaw, unboundPaths := createTestProgramWithFiles(t, map[string]string{
			"unbound.ts": "export default [];\n",
		})
		unboundSF := unboundRaw.GetSourceFile(tspath.RootedFilePathFromAbsolute(unboundPaths["unbound.ts"]))
		if unboundSF == nil {
			t.Fatal("unbound fixture did not include unbound.ts")
		}
		unboundPath := unboundSF.FileName().AsString()
		unboundProg := mustSourceOnlyTestProgram(t, unboundRaw, []*ast.SourceFile{unboundSF})
		if _, err := RunPipeline(context.Background(), NewLintRequest(
			pipelinePlanProvider{plan: GenerationPlan{Loads: []GenerationLoad{{
				ElasticCheckers: true,
				Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					return Generation{
						Native: NativeGeneration{
							Programs:         []*program.Program{typedProg, unboundProg},
							TargetsByProgram: [][]string{typedNames, {unboundPath}},
							Cwd:              "/review-mixed-unbound-typed",
							RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
								return []rule.ConfiguredRule{{
									Name:             "test/noop-typed",
									RequiresTypeInfo: true,
									Run:              func(rule.RuleContext) rule.RuleListeners { return nil },
								}}
							},
						},
					}, nil, nil
				},
			}}}},
			ObservationPolicy{ProgramExecution: ProgramPhases, Plugin: PluginAfterNativeJoined},
			nil,
		)); err != nil {
			t.Fatalf("RunPipeline(mixed unbound): %v", err)
		}
		if !typedProg.CanRunElasticNativeLint() || typedProg.ConfiguredCheckerCount() != 1 {
			t.Fatalf("mixed typed+unbound single-load did not run elastic: canElastic=%v configured=%d",
				typedProg.CanRunElasticNativeLint(), typedProg.ConfiguredCheckerCount())
		}

		// Case B: 2 reclaimable Programs in one single-load BuildProjects fallback.
		p1, n1 := buildReclaim("/review-multi-fallback-1", 24)
		p2, n2 := buildReclaim("/review-multi-fallback-2", 24)
		if _, err := RunPipeline(context.Background(), NewLintRequest(
			pipelinePlanProvider{plan: GenerationPlan{Loads: []GenerationLoad{{
				ElasticCheckers: true,
				Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					return Generation{
						Native: NativeGeneration{
							Programs:         []*program.Program{p1, p2},
							TargetsByProgram: [][]string{n1, n2},
							Cwd:              "/review-multi-fallback",
							RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
								return []rule.ConfiguredRule{{
									Name:             "test/noop-typed",
									RequiresTypeInfo: true,
									Run:              func(rule.RuleContext) rule.RuleListeners { return nil },
								}}
							},
						},
					}, nil, nil
				},
			}}}},
			ObservationPolicy{ProgramExecution: ProgramPhases, Plugin: PluginAfterNativeJoined},
			nil,
		)); err != nil {
			t.Fatalf("RunPipeline(multi-program fallback): %v", err)
		}
		if !p1.CanRunElasticNativeLint() || !p2.CanRunElasticNativeLint() ||
			p1.ConfiguredCheckerCount() != 1 || p2.ConfiguredCheckerCount() != 1 {
			t.Fatalf("multi-program single-load fallback did not run elastic: p1=(%v,%d) p2=(%v,%d)",
				p1.CanRunElasticNativeLint(), p1.ConfiguredCheckerCount(),
				p2.CanRunElasticNativeLint(), p2.ConfiguredCheckerCount())
		}
	})

	// 4) Retained typed-plugin mode (PluginAfterNativeJoined + ElasticCheckers=true)
	//    must use static execution identically on 1-load and 2-load plans.
	t.Run("typed-plugin-retained-1-load-vs-2-load-parity", func(t *testing.T) {
		root := "/review-parity-typed-plugin"
		prog, names := buildCircularDefaultsReuseFixture(t, root, nil)
		sibProg, sibNames := buildCircularDefaultsReuseFixture(t, root+"-sib", nil)
		testRule := circularUnsafeCallTestRule(nil)
		disp := EslintPluginDispatchFunc(func(_ context.Context, req EslintPluginLintRequest) (*EslintPluginLintResult, error) {
			results := make([]EslintPluginFileResult, len(req.Files))
			for i, f := range req.Files {
				results[i].FilePath = f.Path
			}
			return &EslintPluginLintResult{Results: results}, nil
		})
		runObs := func(twoLoads bool) []string {
			loads := []GenerationLoad{{
				TargetCount:     len(names),
				RootFileCount:   len(names),
				CheckerCount:    4,
				ElasticCheckers: true,
				Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					return Generation{
						Native: NativeGeneration{
							Programs:         []*program.Program{prog},
							TargetsByProgram: [][]string{names},
							Cwd:              root,
							RulesForFile: func(sf *ast.SourceFile) []rule.ConfiguredRule {
								rules := []rule.ConfiguredRule{testRule}
								if sf != nil && sf.FileName().AsString() == names[0] {
									rules = append(rules, rule.ConfiguredRule{
										Name:               "plugin/typed",
										Severity:           rule.SeverityError,
										RequiresTypeInfo:   true,
										IsEslintPluginRule: true,
									})
								}
								return rules
							},
						},
						Plugin: &PluginGeneration{
							ConfigForFile: func(string) EslintPluginFileConfig {
								return EslintPluginFileConfig{TypeServices: true}
							},
						},
						Target: TargetProjection{
							ReadText: func(_ string, source ast.SourceFileLike) (string, error) { return source.Text(), nil },
						},
					}, func() {}, nil
				},
			}}
			if twoLoads {
				loads = append(loads, GenerationLoad{
					TargetCount:     len(sibNames),
					RootFileCount:   len(sibNames),
					CheckerCount:    4,
					ElasticCheckers: true,
					Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
						return Generation{
							Native: NativeGeneration{
								Programs:         []*program.Program{sibProg},
								TargetsByProgram: [][]string{sibNames},
								Cwd:              root + "-sib",
								RulesForFile:     func(*ast.SourceFile) []rule.ConfiguredRule { return nil },
							},
						}, func() {}, nil
					},
				})
			}
			res, err := RunPipeline(context.Background(), NewLintRequest(
				pipelinePlanProvider{plan: GenerationPlan{Loads: loads}},
				ObservationPolicy{ProgramExecution: ProgramPhases, Plugin: PluginAfterNativeJoined},
				disp,
			))
			if err != nil {
				t.Fatalf("RunPipeline(twoLoads=%v): %v", twoLoads, err)
			}
			return sortedDiagnosticKeys(res.Observation.Native.Diagnostics)
		}
		one := runObs(false)
		two := runObs(true)
		if !reflect.DeepEqual(one, two) {
			t.Fatalf("retained typed-plugin parity diverged: 1-load=%v 2-load=%v", one, two)
		}
		if !prog.CanRunElasticNativeLint() || prog.ConfiguredCheckerCount() != 1 {
			t.Fatalf("retained typed-plugin 1-load did not keep 1-slot elastic pool: elastic=%v configured=%d",
				prog.CanRunElasticNativeLint(), prog.ConfiguredCheckerCount())
		}
	})
}

// Regression test: fairShareReserveLocked must never double-count immovable
// static shards or mid-partition elastic shards into an idle-core dead-zone,
// and must yield elastic helpers to starved siblings beside static Programs.
func TestReviewFairShareNoIdleCoreDeadZoneOrStaticDistortion(t *testing.T) {
	// 1) Repro A (static 4-checker + 2 elastic siblings on 8 cores, 2 idle cores):
	//    both elastic siblings must be able to claim the 2 idle cores.
	admStatic := newProgramAdmission(8, 4, 3600)
	progA := admStatic.reserveTaskWithWorkLocked(4, 4, 300, 100, false)
	progB := admStatic.reserveTaskWithWorkLocked(1, 4, 300, 1000, false)
	progC := admStatic.reserveTaskWithWorkLocked(1, 4, 300, 1000, false)
	cb, okB := progB.claimElasticChecker(80, false)
	cc, okC := progC.claimElasticChecker(80, false)
	if !okB || !okC {
		t.Fatalf("static-floor idle-core claims = (%v, %v), want (true, true)", okB, okC)
	}
	cb.Release()
	cc.Release()
	progC.close()
	progB.close()
	progA.close()

	// 2) Repro B (static 4-checker + elastic B holding 3 + starved C holding 1 on 8 cores):
	//    B must yield 1 helper so C reaches fair share [4, 2, 2].
	admYield := newProgramAdmission(8, 4, 3600)
	sA := admYield.reserveTaskWithWorkLocked(4, 4, 300, 100, false)
	eB := admYield.reserveTaskWithWorkLocked(1, 4, 300, 1000, false)
	c1, ok1 := eB.claimElasticChecker(80, false)
	c2, ok2 := eB.claimElasticChecker(80, false)
	if !ok1 || !ok2 {
		t.Fatalf("eB initial claims = (%v, %v), want (true, true)", ok1, ok2)
	}
	eC := admYield.reserveTaskWithWorkLocked(1, 4, 300, 1000, false)
	if !c2.TryYield() {
		t.Fatal("eB refused to yield surplus helper to starved sibling eC beside immovable 4-shard static sA")
	}
	c1.Release()
	eC.close()
	eB.close()
	sA.close()

	// 3) Mid-partition elastic A holding 4 shards (work=100) + B(1, work=1000) + C(1, work=1000)
	//    on 8 cores: B and C must claim the 2 idle cores without mutual starvation,
	//    while A still yields helpers on TryYield.
	admEl := newProgramAdmission(8, 4, 3600)
	elA := admEl.reserveTaskWithWorkLocked(1, 4, 300, 100, false)
	hA1, _ := elA.claimElasticChecker(80, false)
	hA2, _ := elA.claimElasticChecker(80, false)
	hA3, _ := elA.claimElasticChecker(80, false)
	elB := admEl.reserveTaskWithWorkLocked(1, 4, 300, 1000, false)
	elC := admEl.reserveTaskWithWorkLocked(1, 4, 300, 1000, false)
	hB, okHB := elB.claimElasticChecker(80, false)
	hC, okHC := elC.claimElasticChecker(80, false)
	if !okHB || !okHC {
		t.Fatalf("mid-partition elastic idle-core claims = (%v, %v), want (true, true)", okHB, okHC)
	}
	if !hA3.TryYield() {
		t.Fatal("over-share elastic elA failed to yield helper back to higher-work siblings")
	}
	hC.Release()
	hB.Release()
	hA2.Release()
	hA1.Release()
	elC.close()
	elB.close()
	elA.close()
}

// Regression test: helpersCanUnblockStaticUpgradeLocked must include
// reservedElasticMem during initial ramp-up so pre-NewChecker helpers yield
// cleanly when releasing reserve + helpers unblocks a parked static upgrade,
// and acquireStaticFallback must gate memory & shards just like acquireStaticExecution.
func TestReviewRampUpYieldAndStaticFallbackGate(t *testing.T) {
	// 1) Pre-NewChecker ramp-up yield with reservedElasticMem > 0.
	adm := newProgramAdmission(8, 4, 2000)
	sibA := adm.reserveTaskLocked(1, 4, 1500, false)
	sibA.splitReservedElasticMem(200) // base=1300, reserve=200
	h1, ok := sibA.claimElasticChecker(100, false) // base=1300, reserve=100, elasticMem=100
	if !ok {
		t.Fatal("sibA failed to claim helper 1")
	}
	waiter := adm.reserveTaskLocked(1, 4, 400, false) // memUsed = 1900; base = 1700; 1700+240 = 1940 <= 2000
	wDone := make(chan error, 1)
	go func() {
		wDone <- waiter.acquireStaticExecution(context.Background(), 640, 240, 4, nil)
	}()
	deadline := time.Now().Add(2 * time.Second)
	for {
		adm.mu.Lock()
		parked := len(adm.staticUpgradeWaits) == 1
		adm.mu.Unlock()
		if parked {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for waiter to park")
		}
		time.Sleep(2 * time.Millisecond)
	}
	if !h1.TryYield() {
		t.Fatal("helper failed to yield during ramp-up while reservedElasticMem + elasticMem unblock waiter")
	}
	sibA.releaseReservedElasticMem()
	select {
	case err := <-wDone:
		if err != nil {
			t.Fatalf("waiter acquireStaticExecution: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("waiter did not unblock after helper yield + reserve release")
	}
	waiter.close()
	sibA.close()

	// 2) acquireStaticFallback blocks when sibling holds 3/4 shards or tight memBudget,
	//    unblocks cleanly when sibling finishes, and honors ctx cancellation.
	admFB := newProgramAdmission(4, 4, 1650)
	holder := admFB.reserveTaskLocked(3, 3, 890, false)
	fb := admFB.reserveTaskLocked(1, 4, 650, false)
	fbDone := make(chan error, 1)
	go func() {
		fbDone <- fb.acquireStaticFallback(context.Background(), 240, 4)
	}()
	select {
	case err := <-fbDone:
		t.Fatalf("acquireStaticFallback bypassed 4-core / 1650-mem gate: %v", err)
	case <-time.After(35 * time.Millisecond):
	}
	holder.close()
	select {
	case err := <-fbDone:
		if err != nil {
			t.Fatalf("acquireStaticFallback: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("acquireStaticFallback did not unblock after holder closed")
	}
	fb.close()
	if admFB.shards != 0 || admFB.memUsedLocked() != 0 {
		t.Fatalf("after fallback close: shards=%d mem=%d, want 0/0", admFB.shards, admFB.memUsedLocked())
	}
}

// Regression test: grouping the same eligible Programs across RunPipeline loads
// ([A, B, C] vs [A, B] [C] vs [A] [B] [C], plus mixed unbound/static/zero-target
// grouped loads) must preserve identical elastic partition boundaries and
// diagnostics across all load layouts.
func TestReviewGroupedLoadPolicy(t *testing.T) {
	prevProcs := runtime.GOMAXPROCS(4)
	t.Cleanup(func() { runtime.GOMAXPROCS(prevProcs) })

	t.Run("disjoint-programs-fresh-and-reused-match-across-all-load-groupings", func(t *testing.T) {
		type programSpec struct {
			prog  *program.Program
			names []string
			root  string
		}
		makeTriple := func(prefix string) [3]programSpec {
			var out [3]programSpec
			for i := range 3 {
				root := fmt.Sprintf("/%s-%c", prefix, 'a'+i)
				prog, names := buildCircularDefaultsReuseFixture(t, root, nil)
				out[i] = programSpec{prog: prog, names: names, root: root}
			}
			return out
		}
		runLayout := func(t *testing.T, specs [3]programSpec, groups [][]int, elasticCheckers bool, stopOnSyntax bool) (diags []string, chkA, chkB *checker.Checker) {
			t.Helper()
			var mu sync.Mutex
			aFile := specs[0].names[9]  // a.ts
			bFile := specs[0].names[10] // b.ts
			testRule := circularUnsafeCallTestRule(func(fileName string, chk *checker.Checker) {
				mu.Lock()
				switch fileName {
				case aFile:
					chkA = chk
				case bFile:
					chkB = chk
				}
				mu.Unlock()
			})
			loads := make([]GenerationLoad, 0, len(groups))
			for _, grp := range groups {
				progs := make([]*program.Program, 0, len(grp))
				targets := make([][]string, 0, len(grp))
				totalFiles := 0
				for _, idx := range grp {
					progs = append(progs, specs[idx].prog)
					targets = append(targets, specs[idx].names)
					totalFiles += len(specs[idx].names)
				}
				cwd := specs[grp[0]].root
				loads = append(loads, GenerationLoad{
					TargetCount:     totalFiles,
					RootFileCount:   totalFiles,
					CheckerCount:    len(grp) * 2,
					ElasticCheckers: elasticCheckers,
					Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
						return Generation{
							Native: NativeGeneration{
								Programs:         progs,
								TargetsByProgram: targets,
								Cwd:              cwd,
								RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
									return []rule.ConfiguredRule{testRule}
								},
							},
							Target: TargetProjection{
								ReadText: func(_ string, source ast.SourceFileLike) (string, error) { return source.Text(), nil },
							},
						}, nil, nil
					},
				})
			}
			provider := pipelinePlanProvider{plan: GenerationPlan{Loads: loads}}
			policy := ObservationPolicy{ProgramExecution: ProgramPhases, Plugin: PluginAfterNativeJoined}
			var req PipelineRequest
			if stopOnSyntax {
				policy.Demand = ArtifactDemand{Native: rule.EditDemandAutofix}
				req = NewAutofixRequest(provider, policy, AutofixPolicy{StopOnTargetSyntaxErrors: true}, nil)
			} else {
				req = NewLintRequest(provider, policy, nil)
			}
			res, err := RunPipeline(context.Background(), req)
			if err != nil {
				t.Fatalf("RunPipeline(groups=%v elastic=%v stopOnSyntax=%v): %v", groups, elasticCheckers, stopOnSyntax, err)
			}
			return sortedDiagnosticKeys(res.Observation.Native.Diagnostics), chkA, chkB
		}

		layouts := []struct {
			name   string
			groups [][]int
		}{
			{name: "[A,B,C]", groups: [][]int{{0, 1, 2}}},
			{name: "[A,B][C]", groups: [][]int{{0, 1}, {2}}},
			{name: "[A][B][C]", groups: [][]int{{0}, {1}, {2}}},
		}

		// Fresh Programs with ElasticCheckers=true (streaming + stopOnTargetSyntaxErrors).
		for _, stopOnSyntax := range []bool{false, true} {
			var baseline []string
			for idx, layout := range layouts {
				specs := makeTriple(fmt.Sprintf("review-grouped-fresh-%v-%d", stopOnSyntax, idx))
				diags, chkA, chkB := runLayout(t, specs, layout.groups, true, stopOnSyntax)
				if chkA == nil || chkB == nil {
					t.Fatalf("%s (stopOnSyntax=%v): missing checker identity chkA=%v chkB=%v", layout.name, stopOnSyntax, chkA, chkB)
				}
				if chkA == chkB {
					t.Fatalf("%s (stopOnSyntax=%v): A's a.ts and b.ts unexpectedly shared one checker", layout.name, stopOnSyntax)
				}
				if len(diags) != 0 {
					t.Fatalf("%s (stopOnSyntax=%v): diagnostics = %v, want 0", layout.name, stopOnSyntax, diags)
				}
				for pIdx, sp := range specs {
					if !sp.prog.CanRunElasticNativeLint() || sp.prog.ConfiguredCheckerCount() != 1 {
						t.Fatalf("%s: program %d not elastic-only after run: canElastic=%v configured=%d",
							layout.name, pIdx, sp.prog.CanRunElasticNativeLint(), sp.prog.ConfiguredCheckerCount())
					}
				}
				if idx == 0 {
					baseline = diags
				} else if !reflect.DeepEqual(diags, baseline) {
					t.Fatalf("%s diverged from baseline: got %v, want %v", layout.name, diags, baseline)
				}
			}
		}

		// Reused Programs across all three groupings in sequence.
		reused := makeTriple("review-grouped-reused")
		for _, layout := range layouts {
			diags, chkA, chkB := runLayout(t, reused, layout.groups, true, false)
			if chkA == nil || chkB == nil || chkA == chkB {
				t.Fatalf("reused %s: expected separate non-nil checkers for a.ts/b.ts, got %v vs %v", layout.name, chkA, chkB)
			}
			if len(diags) != 0 {
				t.Fatalf("reused %s: diagnostics = %v, want 0", layout.name, diags)
			}
		}

		// ElasticCheckers=false must also stay identical across all three groupings (static).
		var staticBaseline []string
		for idx, layout := range layouts {
			specs := makeTriple(fmt.Sprintf("review-grouped-static-%d", idx))
			diags, chkA, chkB := runLayout(t, specs, layout.groups, false, false)
			if chkA == nil || chkB == nil {
				t.Fatalf("static %s: missing checker identity", layout.name)
			}
			if specs[0].prog.CanRunElasticNativeLint() {
				t.Fatalf("static %s: ElasticCheckers=false unexpectedly ran elastic", layout.name)
			}
			if idx == 0 {
				staticBaseline = diags
			} else if !reflect.DeepEqual(diags, staticBaseline) {
				t.Fatalf("static %s diverged from baseline: got %v, want %v", layout.name, diags, staticBaseline)
			}
		}
	})

	t.Run("mixed-grouped-loads-unbound-static-and-zero-target-respect-partitions-and-budget", func(t *testing.T) {
		// 1) [A(elastic), unbound] [C(elastic)]: A preserves elastic partitions.
		progA, namesA := buildCircularDefaultsReuseFixture(t, "/review-grouped-mix-a", nil)
		progC, namesC := buildCircularDefaultsReuseFixture(t, "/review-grouped-mix-c", nil)
		unboundRaw, unboundPaths := createTestProgramWithFiles(t, map[string]string{
			"unbound.ts": "export const u = 1;\n",
		})
		unboundSF := unboundRaw.GetSourceFile(tspath.RootedFilePathFromAbsolute(unboundPaths["unbound.ts"]))
		unboundPath := unboundSF.FileName().AsString()
		unboundProg := mustSourceOnlyTestProgram(t, unboundRaw, []*ast.SourceFile{unboundSF})

		var mu sync.Mutex
		var chkA, chkB *checker.Checker
		testRule := circularUnsafeCallTestRule(func(fileName string, chk *checker.Checker) {
			mu.Lock()
			switch fileName {
			case namesA[9]:
				chkA = chk
			case namesA[10]:
				chkB = chk
			}
			mu.Unlock()
		})
		res, err := RunPipeline(context.Background(), NewLintRequest(
			pipelinePlanProvider{plan: GenerationPlan{Loads: []GenerationLoad{
				{
					TargetCount:     len(namesA) + 1,
					RootFileCount:   len(namesA) + 1,
					CheckerCount:    2,
					ElasticCheckers: true,
					Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
						return Generation{
							Native: NativeGeneration{
								Programs:         []*program.Program{progA, unboundProg},
								TargetsByProgram: [][]string{namesA, {unboundPath}},
								Cwd:              "/review-grouped-mix-a",
								RulesForFile:     func(*ast.SourceFile) []rule.ConfiguredRule { return []rule.ConfiguredRule{testRule} },
							},
						}, nil, nil
					},
				},
				{
					TargetCount:     len(namesC),
					RootFileCount:   len(namesC),
					CheckerCount:    2,
					ElasticCheckers: true,
					Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
						return Generation{
							Native: NativeGeneration{
								Programs:         []*program.Program{progC},
								TargetsByProgram: [][]string{namesC},
								Cwd:              "/review-grouped-mix-c",
								RulesForFile:     func(*ast.SourceFile) []rule.ConfiguredRule { return []rule.ConfiguredRule{testRule} },
							},
						}, nil, nil
					},
				},
			}}},
			ObservationPolicy{ProgramExecution: ProgramPhases, Plugin: PluginAfterNativeJoined},
			nil,
		))
		if err != nil {
			t.Fatalf("RunPipeline([A,unbound][C]): %v", err)
		}
		if chkA == nil || chkB == nil || chkA == chkB {
			t.Fatalf("[A,unbound][C]: expected separate non-nil checkers for a.ts/b.ts, got %v vs %v", chkA, chkB)
		}
		if len(res.Observation.Native.Diagnostics) != 0 {
			t.Fatalf("[A,unbound][C]: unexpected diagnostics: %v", sortedDiagnosticKeys(res.Observation.Native.Diagnostics))
		}

		// 2) [A(elastic, 0 targets), B(elastic, 20 targets)] [C(elastic)]:
		//    len(e.programs)==1 inside a useSerialElastic load must still run B elastic.
		progZero, _ := buildCircularDefaultsReuseFixture(t, "/review-grouped-zero-0", nil)
		progB, namesB := buildCircularDefaultsReuseFixture(t, "/review-grouped-zero-b", nil)
		progC2, namesC2 := buildCircularDefaultsReuseFixture(t, "/review-grouped-zero-c", nil)
		chkA, chkB = nil, nil
		testRuleB := circularUnsafeCallTestRule(func(fileName string, chk *checker.Checker) {
			mu.Lock()
			switch fileName {
			case namesB[9]:
				chkA = chk
			case namesB[10]:
				chkB = chk
			}
			mu.Unlock()
		})
		resZero, err := RunPipeline(context.Background(), NewLintRequest(
			pipelinePlanProvider{plan: GenerationPlan{Loads: []GenerationLoad{
				{
					TargetCount:     len(namesB),
					RootFileCount:   len(namesB),
					CheckerCount:    2,
					ElasticCheckers: true,
					Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
						return Generation{
							Native: NativeGeneration{
								Programs:         []*program.Program{progZero, progB},
								TargetsByProgram: [][]string{nil, namesB},
								Cwd:              "/review-grouped-zero-b",
								RulesForFile:     func(*ast.SourceFile) []rule.ConfiguredRule { return []rule.ConfiguredRule{testRuleB} },
							},
						}, nil, nil
					},
				},
				{
					TargetCount:     len(namesC2),
					RootFileCount:   len(namesC2),
					CheckerCount:    2,
					ElasticCheckers: true,
					Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
						return Generation{
							Native: NativeGeneration{
								Programs:         []*program.Program{progC2},
								TargetsByProgram: [][]string{namesC2},
								Cwd:              "/review-grouped-zero-c",
								RulesForFile:     func(*ast.SourceFile) []rule.ConfiguredRule { return []rule.ConfiguredRule{testRuleB} },
							},
						}, nil, nil
					},
				},
			}}},
			ObservationPolicy{ProgramExecution: ProgramPhases, Plugin: PluginAfterNativeJoined},
			nil,
		))
		if err != nil {
			t.Fatalf("RunPipeline([zero,B][C]): %v", err)
		}
		if chkA == nil || chkB == nil || chkA == chkB {
			t.Fatalf("[zero,B][C]: expected separate non-nil checkers for B's a.ts/b.ts, got %v vs %v", chkA, chkB)
		}
		if len(resZero.Observation.Native.Diagnostics) != 0 {
			t.Fatalf("[zero,B][C]: unexpected diagnostics: %v", sortedDiagnosticKeys(resZero.Observation.Native.Diagnostics))
		}

		// 3) [A(elastic), staticB(4 checkers)] [staticC(3 checkers)] on GOMAXPROCS=4:
		//    A preserves elastic partitions AND peak concurrent native callbacks never exceeds 4.
		buildStaticProg := func(root string, count, explicit int) (*program.Program, []string) {
			overlay := make(map[string]string, count)
			names := make([]string, 0, count)
			for i := range count {
				name := tspath.ResolvePath(root, fmt.Sprintf("f_%03d.ts", i))
				overlay[name] = fmt.Sprintf("export const s_%d: number = %d;\n", i, i)
				names = append(names, name)
			}
			fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), overlay)
			host := hostfs.CreateCompilerHost(root, fs)
			c := explicit
			cfg := testLinterParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue, Checkers: &c}, names, host)
			raw, err := hostfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
				false, cfg, host, false, program.NewReclaimableCheckerPoolFactory(count, names),
			)
			if err != nil {
				t.Fatalf("CreateProgram(%s): %v", root, err)
			}
			return program.NewFromCompiler(raw), names
		}
		progA3, namesA3 := buildCircularDefaultsReuseFixture(t, "/review-grouped-static-mix-a", nil)
		staticB, namesStaticB := buildStaticProg("/review-grouped-static-mix-b", 40, 4)
		staticC, namesStaticC := buildStaticProg("/review-grouped-static-mix-c", 40, 3)

		var activeCallbacks, peakCallbacks atomic.Int32
		staticCStarted := make(chan struct{})
		markStaticC := sync.OnceFunc(func() { close(staticCStarted) })
		chkA, chkB = nil, nil
		baseRuleA3 := circularUnsafeCallTestRule(func(fileName string, chk *checker.Checker) {
			mu.Lock()
			switch fileName {
			case namesA3[9]:
				chkA = chk
			case namesA3[10]:
				chkB = chk
			}
			mu.Unlock()
		})
		trackRule := func(delay time.Duration, onEnter func()) rule.ConfiguredRule {
			return rule.ConfiguredRule{
				Name:             "test/track-grouped-budget",
				RequiresTypeInfo: true,
				Run: func(rule.RuleContext) rule.RuleListeners {
					if onEnter != nil {
						onEnter()
					}
					cur := activeCallbacks.Add(1)
					for {
						old := peakCallbacks.Load()
						if cur <= old || peakCallbacks.CompareAndSwap(old, cur) {
							break
						}
					}
					time.Sleep(delay)
					activeCallbacks.Add(-1)
					return nil
				},
			}
		}
		_, err = RunPipeline(context.Background(), NewLintRequest(
			pipelinePlanProvider{plan: GenerationPlan{Loads: []GenerationLoad{
				{
					TargetCount:     len(namesA3) + len(namesStaticB),
					RootFileCount:   len(namesA3) + len(namesStaticB),
					CheckerCount:    4,
					ElasticCheckers: true,
					Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
						select {
						case <-staticCStarted:
						case <-time.After(2 * time.Second):
						}
						return Generation{
							Native: NativeGeneration{
								Programs:         []*program.Program{progA3, staticB},
								TargetsByProgram: [][]string{namesA3, namesStaticB},
								Cwd:              "/review-grouped-static-mix-a",
								RulesForFile: func(sf *ast.SourceFile) []rule.ConfiguredRule {
									if sf != nil && strings.HasPrefix(sf.FileName().AsString(), "/review-grouped-static-mix-a/") {
										return []rule.ConfiguredRule{baseRuleA3, trackRule(time.Millisecond, nil)}
									}
									return []rule.ConfiguredRule{trackRule(2*time.Millisecond, nil)}
								},
							},
						}, nil, nil
					},
				},
				{
					TargetCount:     len(namesStaticC),
					RootFileCount:   len(namesStaticC),
					CheckerCount:    3,
					ElasticCheckers: false,
					Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
						return Generation{
							Native: NativeGeneration{
								Programs:         []*program.Program{staticC},
								TargetsByProgram: [][]string{namesStaticC},
								Cwd:              "/review-grouped-static-mix-c",
								RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
									return []rule.ConfiguredRule{trackRule(3*time.Millisecond, markStaticC)}
								},
							},
						}, nil, nil
					},
				},
			}}},
			ObservationPolicy{ProgramExecution: ProgramPhases, Plugin: PluginAfterNativeJoined},
			nil,
		))
		if err != nil {
			t.Fatalf("RunPipeline([A,staticB][staticC]): %v", err)
		}
		if chkA == nil || chkB == nil || chkA == chkB {
			t.Fatalf("[A,staticB][staticC]: expected separate non-nil checkers for A's a.ts/b.ts, got %v vs %v", chkA, chkB)
		}
		if got := peakCallbacks.Load(); got > 4 {
			t.Fatalf("[A,staticB][staticC]: peak concurrent native callbacks = %d, want <= 4", got)
		}
	})

	t.Run("per-program-typed-plugin-and-syntax-block-parity-across-groupings", func(t *testing.T) {
		disp := EslintPluginDispatchFunc(func(_ context.Context, req EslintPluginLintRequest) (*EslintPluginLintResult, error) {
			results := make([]EslintPluginFileResult, len(req.Files))
			for i, f := range req.Files {
				results[i].FilePath = f.Path
			}
			return &EslintPluginLintResult{Results: results}, nil
		})

		// 1) A (native-only) + B (retained typed plugin): A must stay elastic
		//    with separate checkers & 0 diagnostics across [A,B], [A][B], and [A,B][C],
		//    under both PluginAfterNativeJoined and PluginConcurrentJoined with owner ReleaseFunc.
		for _, pluginPolicy := range []PluginExecution{PluginAfterNativeJoined, PluginConcurrentJoined} {
			for _, layout := range []struct {
				name   string
				groups [][]int
			}{
				{name: "[A,B]", groups: [][]int{{0, 1}}},
				{name: "[A][B]", groups: [][]int{{0}, {1}}},
				{name: "[A,B][C]", groups: [][]int{{0, 1}, {2}}},
			} {
				progA, namesA := buildCircularDefaultsReuseFixture(t, fmt.Sprintf("/review-perprog-%d-%s-a", pluginPolicy, layout.name), nil)
				progB, namesB := buildCircularDefaultsReuseFixture(t, fmt.Sprintf("/review-perprog-%d-%s-b", pluginPolicy, layout.name), nil)
				progC, namesC := buildCircularDefaultsReuseFixture(t, fmt.Sprintf("/review-perprog-%d-%s-c", pluginPolicy, layout.name), nil)
				allProgs := []*program.Program{progA, progB, progC}
				allNames := [][]string{namesA, namesB, namesC}

				var mu sync.Mutex
				var chkA, chkB *checker.Checker
				testRule := circularUnsafeCallTestRule(func(fileName string, chk *checker.Checker) {
					mu.Lock()
					switch fileName {
					case namesA[9]:
						chkA = chk
					case namesA[10]:
						chkB = chk
					}
					mu.Unlock()
				})
				loads := make([]GenerationLoad, 0, len(layout.groups))
				for _, grp := range layout.groups {
					progs := make([]*program.Program, 0, len(grp))
					targets := make([][]string, 0, len(grp))
					total := 0
					for _, idx := range grp {
						progs = append(progs, allProgs[idx])
						targets = append(targets, allNames[idx])
						total += len(allNames[idx])
					}
					loads = append(loads, GenerationLoad{
						TargetCount:     total,
						RootFileCount:   total,
						CheckerCount:    len(grp) * 2,
						ElasticCheckers: true,
						Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
							return Generation{
								Native: NativeGeneration{
									Programs:         progs,
									TargetsByProgram: targets,
									Cwd:              "/",
									RulesForFile: func(sf *ast.SourceFile) []rule.ConfiguredRule {
										if sf != nil && sf.FileName().AsString() == namesB[0] {
											return []rule.ConfiguredRule{
												{
													Name:             "test/noop-native-on-b",
													RequiresTypeInfo: true,
													Run:              func(rule.RuleContext) rule.RuleListeners { return nil },
												},
												{
													Name:               "plugin/typed-only-on-b",
													Severity:           rule.SeverityError,
													RequiresTypeInfo:   true,
													IsEslintPluginRule: true,
												},
											}
										}
										if sf != nil && strings.HasPrefix(sf.FileName().AsString(), fmt.Sprintf("/review-perprog-%d-%s-a/", pluginPolicy, layout.name)) {
											return []rule.ConfiguredRule{testRule}
										}
										return nil
									},
								},
								Plugin: &PluginGeneration{
									ConfigForFile: func(string) EslintPluginFileConfig {
										return EslintPluginFileConfig{TypeServices: true}
									},
								},
								Target: TargetProjection{
									ReadText: func(_ string, source ast.SourceFileLike) (string, error) { return source.Text(), nil },
								},
							}, func() {}, nil
						},
					})
				}
				res, err := RunPipeline(context.Background(), NewLintRequest(
					pipelinePlanProvider{plan: GenerationPlan{Loads: loads}},
					ObservationPolicy{ProgramExecution: ProgramPhases, Plugin: pluginPolicy},
					disp,
				))
				if err != nil {
					t.Fatalf("policy=%d layout=%s: RunPipeline: %v", pluginPolicy, layout.name, err)
				}
				if chkA == nil || chkB == nil || chkA == chkB {
					t.Fatalf("policy=%d layout=%s: A's a.ts and b.ts did not run on separate checkers (%v vs %v)", pluginPolicy, layout.name, chkA, chkB)
				}
				if len(res.Observation.Native.Diagnostics) != 0 {
					t.Fatalf("policy=%d layout=%s: unexpected diagnostics: %v", pluginPolicy, layout.name, sortedDiagnosticKeys(res.Observation.Native.Diagnostics))
				}
				if !progA.CanRunElasticNativeLint() {
					t.Fatalf("policy=%d layout=%s: native-only Program A lost elastic mode due to sibling Program B's typed plugin", pluginPolicy, layout.name)
				}
				if !progB.CanRunElasticNativeLint() || progB.ConfiguredCheckerCount() != 1 {
					t.Fatalf("policy=%d layout=%s: elastic typed-plugin Program B did not keep 1-slot elastic pool: elastic=%v configured=%d",
						pluginPolicy, layout.name, progB.CanRunElasticNativeLint(), progB.ConfiguredCheckerCount())
				}
			}
		}

		// 2) Cross-load stopOnTargetSyntaxErrors=true: A (typed plugin, clean) + B (syntax error)
		//    must run A identically (elastic, separate checkers) in both [A,B] and [A][B].
		for _, twoLoads := range []bool{false, true} {
			prefix := fmt.Sprintf("/review-syntax-block-%v", twoLoads)
			progA, namesA := buildCircularDefaultsReuseFixture(t, prefix+"-a", nil)
			badRoot := prefix + "-b"
			badPath := tspath.ResolvePath(badRoot, "bad.ts")
			badFS := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
				badPath: "export const broken = ;\n",
			})
			badHost := hostfs.CreateCompilerHost(badRoot, badFS)
			badCfg := testLinterParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue}, []string{badPath}, badHost)
			badRaw, badErr := hostfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
				false, badCfg, badHost, false, program.NewReclaimableCheckerPoolFactory(1, []string{badPath}),
			)
			if badErr != nil {
				t.Fatalf("CreateProgram(bad.ts): %v", badErr)
			}
			progB := program.NewFromCompiler(badRaw)

			var mu sync.Mutex
			var chkA, chkB *checker.Checker
			testRule := circularUnsafeCallTestRule(func(fileName string, chk *checker.Checker) {
				mu.Lock()
				switch fileName {
				case namesA[9]:
					chkA = chk
				case namesA[10]:
					chkB = chk
				}
				mu.Unlock()
			})
			rulesForFile := func(sf *ast.SourceFile) []rule.ConfiguredRule {
				if sf != nil && sf.FileName().AsString() == namesA[0] {
					return []rule.ConfiguredRule{
						testRule,
						{
							Name:               "plugin/typed-blocked-by-syntax",
							Severity:           rule.SeverityError,
							RequiresTypeInfo:   true,
							IsEslintPluginRule: true,
						},
					}
				}
				if sf != nil && strings.HasPrefix(sf.FileName().AsString(), prefix+"-a/") {
					return []rule.ConfiguredRule{testRule}
				}
				return nil
			}
			var loads []GenerationLoad
			if !twoLoads {
				loads = []GenerationLoad{{
					TargetCount:     len(namesA) + 1,
					RootFileCount:   len(namesA) + 1,
					CheckerCount:    4,
					ElasticCheckers: true,
					Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
						return Generation{
							Native: NativeGeneration{
								Programs:         []*program.Program{progA, progB},
								TargetsByProgram: [][]string{namesA, {badPath}},
								Cwd:              "/",
								RulesForFile:     rulesForFile,
							},
							Plugin: &PluginGeneration{
								ConfigForFile: func(string) EslintPluginFileConfig { return EslintPluginFileConfig{TypeServices: true} },
							},
							Target: TargetProjection{
								ReadText: func(_ string, source ast.SourceFileLike) (string, error) { return source.Text(), nil },
							},
						}, func() {}, nil
					},
				}}
			} else {
				loads = []GenerationLoad{
					{
						TargetCount:     len(namesA),
						RootFileCount:   len(namesA),
						CheckerCount:    4,
						ElasticCheckers: true,
						Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
							return Generation{
								Native: NativeGeneration{
									Programs:         []*program.Program{progA},
									TargetsByProgram: [][]string{namesA},
									Cwd:              "/",
									RulesForFile:     rulesForFile,
								},
								Plugin: &PluginGeneration{
									ConfigForFile: func(string) EslintPluginFileConfig { return EslintPluginFileConfig{TypeServices: true} },
								},
								Target: TargetProjection{
									ReadText: func(_ string, source ast.SourceFileLike) (string, error) { return source.Text(), nil },
								},
							}, func() {}, nil
						},
					},
					{
						TargetCount:     1,
						RootFileCount:   1,
						CheckerCount:    1,
						ElasticCheckers: true,
						Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
							return Generation{
								Native: NativeGeneration{
									Programs:         []*program.Program{progB},
									TargetsByProgram: [][]string{{badPath}},
									Cwd:              "/",
									RulesForFile:     rulesForFile,
								},
								Target: TargetProjection{
									ReadText: func(_ string, source ast.SourceFileLike) (string, error) { return source.Text(), nil },
								},
							}, func() {}, nil
						},
					},
				}
			}
			_, err := RunPipeline(context.Background(), NewAutofixRequest(
				pipelinePlanProvider{plan: GenerationPlan{Loads: loads}},
				ObservationPolicy{
					Demand:           ArtifactDemand{Native: rule.EditDemandAutofix},
					ProgramExecution: ProgramPhases,
					Plugin:           PluginAfterNativeJoined,
				},
				AutofixPolicy{StopOnTargetSyntaxErrors: true},
				disp,
			))
			if err != nil {
				t.Fatalf("stopOnTargetSyntaxErrors twoLoads=%v: %v", twoLoads, err)
			}
			if chkA == nil || chkB == nil || chkA == chkB {
				t.Fatalf("stopOnTargetSyntaxErrors twoLoads=%v: expected separate checkers for A's a.ts/b.ts, got %v vs %v", twoLoads, chkA, chkB)
			}
			if !progA.CanRunElasticNativeLint() {
				t.Fatalf("stopOnTargetSyntaxErrors twoLoads=%v: Program A remained pinned to static after cross-load syntax block cleared plugins", twoLoads)
			}
		}
	})

	t.Run("grouped-concurrent-static-fallback-and-mixed-static-accounting-respect-budget", func(t *testing.T) {
		prevLimit := hostMemoryLimit
		prevReadHeap := readRuntimeHeap
		hostMemoryLimit = func() sysmem.MemoryLimit {
			return sysmem.MemoryLimit{Bytes: 8 * gib, Known: true}
		}
		readRuntimeHeap = func() runtimeHeapSnapshot {
			return runtimeHeapSnapshot{liveBytes: 64 << 20, inUseBytes: 64 << 20}
		}
		t.Cleanup(func() {
			hostMemoryLimit = prevLimit
			readRuntimeHeap = prevReadHeap
		})

		buildProg := func(root string, count int, explicit *int) (*program.Program, []string) {
			overlay := make(map[string]string, count)
			names := make([]string, 0, count)
			for i := range count {
				name := tspath.ResolvePath(root, fmt.Sprintf("f_%03d.ts", i))
				overlay[name] = fmt.Sprintf("export const g_%d: number = %d;\n", i, i)
				names = append(names, name)
			}
			fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), overlay)
			host := hostfs.CreateCompilerHost(root, fs)
			cfg := testLinterParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue, Checkers: explicit}, names, host)
			raw, err := hostfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
				false, cfg, host, false, program.NewReclaimableCheckerPoolFactory(count, names),
			)
			if err != nil {
				t.Fatalf("CreateProgram(%s): %v", root, err)
			}
			return program.NewFromCompiler(raw), names
		}

		// Path A: [A(elastic), B(elastic)] [C(static, 3 checkers)] on GOMAXPROCS=4.
		// While A runs, B is concurrently statically initialized to 4 checkers.
		// acquireGroupedStaticFallback must gate B so peak concurrent callbacks <= 4.
		progA, namesA := buildProg("/review-gfb-a", 20, nil)
		progB, namesB := buildProg("/review-gfb-b", 120, nil)
		three := 3
		progC, namesC := buildProg("/review-gfb-c", 80, &three)

		var activeCB, peakCB atomic.Int32
		var initBOnce sync.Once
		cStarted := make(chan struct{})
		markC := sync.OnceFunc(func() { close(cStarted) })
		makeTrackRule := func(delay time.Duration, onEnter func()) rule.ConfiguredRule {
			return rule.ConfiguredRule{
				Name:             "test/track-gfb",
				RequiresTypeInfo: true,
				Run: func(rule.RuleContext) rule.RuleListeners {
					if onEnter != nil {
						onEnter()
					}
					cur := activeCB.Add(1)
					for {
						old := peakCB.Load()
						if cur <= old || peakCB.CompareAndSwap(old, cur) {
							break
						}
					}
					time.Sleep(delay)
					activeCB.Add(-1)
					return nil
				},
			}
		}
		_, err := RunPipeline(context.Background(), NewLintRequest(
			pipelinePlanProvider{plan: GenerationPlan{Loads: []GenerationLoad{
				{
					TargetCount:     len(namesA) + len(namesB),
					RootFileCount:   len(namesA) + len(namesB),
					CheckerCount:    4,
					ElasticCheckers: true,
					Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
						return Generation{
							Native: NativeGeneration{
								Programs:         []*program.Program{progA, progB},
								TargetsByProgram: [][]string{namesA, namesB},
								Cwd:              "/",
								RulesForFile: func(sf *ast.SourceFile) []rule.ConfiguredRule {
									if sf != nil && strings.HasPrefix(sf.FileName().AsString(), "/review-gfb-a/") {
										return []rule.ConfiguredRule{makeTrackRule(time.Millisecond, func() {
											initBOnce.Do(func() {
												select {
												case <-cStarted:
												case <-time.After(2 * time.Second):
												}
												// Force static 4-checker initialization on B after prepare.
												_, rel := progB.TypeCheckerForFile(context.Background(), progB.GetSourceFile(namesB[0]))
												rel()
											})
										})}
									}
									return []rule.ConfiguredRule{makeTrackRule(2*time.Millisecond, nil)}
								},
							},
						}, nil, nil
					},
				},
				{
					TargetCount:     len(namesC),
					RootFileCount:   len(namesC),
					CheckerCount:    3,
					ElasticCheckers: false,
					Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
						return Generation{
							Native: NativeGeneration{
								Programs:         []*program.Program{progC},
								TargetsByProgram: [][]string{namesC},
								Cwd:              "/",
								RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
									return []rule.ConfiguredRule{makeTrackRule(3*time.Millisecond, markC)}
								},
							},
						}, nil, nil
					},
				},
			}}},
			ObservationPolicy{ProgramExecution: ProgramPhases, Plugin: PluginAfterNativeJoined},
			nil,
		))
		if err != nil {
			t.Fatalf("RunPipeline(grouped fallback Path A): %v", err)
		}
		if got := peakCB.Load(); got > 4 {
			t.Fatalf("grouped fallback Path A oversubscribed 4 cores: peak callbacks = %d, want <= 4", got)
		}

		// Path B: [zeroTargetElastic, A(elastic)] [C(static, 3 checkers)] with
		// stopOnTargetSyntaxErrors=true, statically initializing A during C's Acquire.
		progZeroB, _ := buildProg("/review-gfb2-zero", 20, nil)
		progA2, namesA2 := buildProg("/review-gfb2-a", 120, nil)
		progC2, namesC2 := buildProg("/review-gfb2-c", 80, &three)
		activeCB.Store(0)
		peakCB.Store(0)
		_, err = RunPipeline(context.Background(), NewAutofixRequest(
			pipelinePlanProvider{plan: GenerationPlan{Loads: []GenerationLoad{
				{
					TargetCount:     len(namesA2),
					RootFileCount:   len(namesA2),
					CheckerCount:    4,
					ElasticCheckers: true,
					Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
						return Generation{
							Native: NativeGeneration{
								Programs:         []*program.Program{progZeroB, progA2},
								TargetsByProgram: [][]string{nil, namesA2},
								Cwd:              "/",
								RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
									return []rule.ConfiguredRule{makeTrackRule(2*time.Millisecond, nil)}
								},
							},
							Target: TargetProjection{
								ReadText: func(_ string, source ast.SourceFileLike) (string, error) { return source.Text(), nil },
							},
						}, nil, nil
					},
				},
				{
					TargetCount:     len(namesC2),
					RootFileCount:   len(namesC2),
					CheckerCount:    3,
					ElasticCheckers: false,
					Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
						// Statically initialize progA2 after Load 0 prepared as elastic!
						_, rel := progA2.TypeCheckerForFile(context.Background(), progA2.GetSourceFile(namesA2[0]))
						rel()
						return Generation{
							Native: NativeGeneration{
								Programs:         []*program.Program{progC2},
								TargetsByProgram: [][]string{namesC2},
								Cwd:              "/",
								RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
									return []rule.ConfiguredRule{makeTrackRule(3*time.Millisecond, nil)}
								},
							},
							Target: TargetProjection{
								ReadText: func(_ string, source ast.SourceFileLike) (string, error) { return source.Text(), nil },
							},
						}, nil, nil
					},
				},
			}}},
			ObservationPolicy{
				Demand:           ArtifactDemand{Native: rule.EditDemandAutofix},
				ProgramExecution: ProgramPhases,
				Plugin:           PluginAfterNativeJoined,
			},
			AutofixPolicy{StopOnTargetSyntaxErrors: true},
			nil,
		))
		if err != nil {
			t.Fatalf("RunPipeline(grouped fallback Path B): %v", err)
		}
		if got := peakCB.Load(); got > 4 {
			t.Fatalf("grouped fallback Path B oversubscribed 4 cores: peak callbacks = %d, want <= 4", got)
		}

		// Mixed [A(reclaimable, 4 checkers, retained typed plugin), unbound] with
		// low CheckerCount=1 + ElasticCheckers=true alongside [C(static, 4 checkers)]:
		// staticCheckerSum must not be zeroed by unbound, so peak callbacks <= 4.
		four := 4
		progMixA, namesMixA := buildProg("/review-mix-static-unbound-a", 120, &four)
		progMixC, namesMixC := buildProg("/review-mix-static-unbound-c", 80, &four)
		unboundRaw, unboundPaths := createTestProgramWithFiles(t, map[string]string{"u.ts": "export const u = 1;\n"})
		unboundSF := unboundRaw.GetSourceFile(tspath.RootedFilePathFromAbsolute(unboundPaths["u.ts"]))
		unboundPath := unboundSF.FileName().AsString()
		unboundProg := mustSourceOnlyTestProgram(t, unboundRaw, []*ast.SourceFile{unboundSF})
		activeCB.Store(0)
		peakCB.Store(0)
		mixCStarted := make(chan struct{})
		markMixC := sync.OnceFunc(func() { close(mixCStarted) })
		_, err = RunPipeline(context.Background(), NewLintRequest(
			pipelinePlanProvider{plan: GenerationPlan{Loads: []GenerationLoad{
				{
					TargetCount:     len(namesMixA) + 1,
					RootFileCount:   len(namesMixA) + 1,
					CheckerCount:    1,
					ElasticCheckers: true,
					Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
						select {
						case <-mixCStarted:
						case <-time.After(2 * time.Second):
						}
						return Generation{
							Native: NativeGeneration{
								Programs:         []*program.Program{progMixA, unboundProg},
								TargetsByProgram: [][]string{namesMixA, {unboundPath}},
								Cwd:              "/",
								RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
									return []rule.ConfiguredRule{makeTrackRule(2*time.Millisecond, nil)}
								},
							},
						}, nil, nil
					},
				},
				{
					TargetCount:     len(namesMixC),
					RootFileCount:   len(namesMixC),
					CheckerCount:    4,
					ElasticCheckers: false,
					Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
						return Generation{
							Native: NativeGeneration{
								Programs:         []*program.Program{progMixC},
								TargetsByProgram: [][]string{namesMixC},
								Cwd:              "/",
								RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
									return []rule.ConfiguredRule{makeTrackRule(3*time.Millisecond, markMixC)}
								},
							},
						}, nil, nil
					},
				},
			}}},
			ObservationPolicy{ProgramExecution: ProgramPhases, Plugin: PluginAfterNativeJoined},
			nil,
		))
		if err != nil {
			t.Fatalf("RunPipeline([A(4),unbound][C(4)]): %v", err)
		}
		if got := peakCB.Load(); got > 4 {
			t.Fatalf("[A(4),unbound][C(4)] oversubscribed 4 cores: peak callbacks = %d, want <= 4", got)
		}

		// Single-Program untyped load (500 unbound files, CheckerCount=0, ElasticCheckers=true)
		// alongside [staticC(3 checkers)] under stopOnTargetSyntaxErrors=true on GOMAXPROCS=4:
		// estimates[0] must keep its checker-free worker count (3), keeping peak callbacks <= 4.
		unboundFiles := make(map[string]string, 500)
		for i := range 500 {
			unboundFiles[fmt.Sprintf("u_%03d.ts", i)] = fmt.Sprintf("export const u_%d = %d;\n", i, i)
		}
		unbound500Raw, unbound500Paths := createTestProgramWithFiles(t, unboundFiles)
		unbound500SFs := make([]*ast.SourceFile, 0, len(unbound500Paths))
		unbound500Names := make([]string, 0, len(unbound500Paths))
		for i := range 500 {
			p := unbound500Paths[fmt.Sprintf("u_%03d.ts", i)]
			sf := unbound500Raw.GetSourceFile(tspath.RootedFilePathFromAbsolute(p))
			unbound500SFs = append(unbound500SFs, sf)
			unbound500Names = append(unbound500Names, sf.FileName().AsString())
		}
		unbound500Prog := mustSourceOnlyTestProgram(t, unbound500Raw, unbound500SFs)
		progStatic3, namesStatic3 := buildProg("/review-untyped-st-static3", 80, &three)
		activeCB.Store(0)
		peakCB.Store(0)
		untypedTrackRule := func(delay time.Duration) rule.ConfiguredRule {
			return rule.ConfiguredRule{
				Name: "test/track-untyped-budget",
				Run: func(rule.RuleContext) rule.RuleListeners {
					cur := activeCB.Add(1)
					for {
						old := peakCB.Load()
						if cur <= old || peakCB.CompareAndSwap(old, cur) {
							break
						}
					}
					time.Sleep(delay)
					activeCB.Add(-1)
					return nil
				},
			}
		}
		_, err = RunPipeline(context.Background(), NewAutofixRequest(
			pipelinePlanProvider{plan: GenerationPlan{Loads: []GenerationLoad{
				{
					TargetCount:     len(unbound500Names),
					RootFileCount:   len(unbound500Names),
					CheckerCount:    0,
					ElasticCheckers: true,
					Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
						return Generation{
							Native: NativeGeneration{
								Programs:         []*program.Program{unbound500Prog},
								TargetsByProgram: [][]string{unbound500Names},
								Cwd:              "/",
								RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
									return []rule.ConfiguredRule{untypedTrackRule(time.Millisecond)}
								},
							},
							Target: TargetProjection{
								ReadText: func(_ string, source ast.SourceFileLike) (string, error) { return source.Text(), nil },
							},
						}, nil, nil
					},
				},
				{
					TargetCount:     len(namesStatic3),
					RootFileCount:   len(namesStatic3),
					CheckerCount:    3,
					ElasticCheckers: false,
					Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
						return Generation{
							Native: NativeGeneration{
								Programs:         []*program.Program{progStatic3},
								TargetsByProgram: [][]string{namesStatic3},
								Cwd:              "/",
								RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
									return []rule.ConfiguredRule{makeTrackRule(2*time.Millisecond, nil)}
								},
							},
							Target: TargetProjection{
								ReadText: func(_ string, source ast.SourceFileLike) (string, error) { return source.Text(), nil },
							},
						}, nil, nil
					},
				},
			}}},
			ObservationPolicy{
				Demand:           ArtifactDemand{Native: rule.EditDemandAutofix},
				ProgramExecution: ProgramPhases,
				Plugin:           PluginAfterNativeJoined,
			},
			AutofixPolicy{StopOnTargetSyntaxErrors: true},
			nil,
		))
		if err != nil {
			t.Fatalf("RunPipeline([unbound(500)][static3]): %v", err)
		}
		if got := peakCB.Load(); got > 4 {
			t.Fatalf("[unbound(500)][static3] with stopOnTargetSyntaxErrors oversubscribed 4 cores: peak callbacks = %d, want <= 4", got)
		}
	})
}

// Regression test: pendingAdmissionDemandLocked and shouldYieldOneHelperLocked
// must account for reclaimable elasticMem so an active Program's ephemeral
// helper checkers yield to unblock a memory-blocked pending Program and never
// expand into burst helpers behind queued work.
func TestReviewPendingAdmissionReclaimableElasticMem(t *testing.T) {
	adm := newProgramAdmission(8, 4, 1650)
	adm.soloExtraMemBudget = standardSoloExtraCheckerBudget // 240

	r0 := adm.reserveTaskLocked(1, 4, 1200, false)
	defer r0.close()

	c1, ok1 := r0.claimElasticChecker(80, false)
	c2, ok2 := r0.claimElasticChecker(80, false)
	c3, ok3 := r0.claimElasticChecker(80, false)
	if !ok1 || !ok2 || !ok3 || adm.memUsedLocked() != 1440 {
		t.Fatalf("setup failed: ok=(%v,%v,%v) mem=%d", ok1, ok2, ok3, adm.memUsedLocked())
	}

	// P2 (weight=400) fits in baseMem (1200+400=1600 <= 1650) once helpers yield,
	// even though current memUsed (1440+400=1840 > 1650) temporarily blocks it.
	adm.pending = []scheduledProgramTask{{index: 2, estimate: 1, weight: 400}}

	// Burst and additional helpers must be denied while P2 is waiting.
	if _, ok := r0.claimElasticChecker(80, true); ok {
		t.Fatal("burst helper granted while pending P2 was blocked solely by elasticMem")
	}
	if _, ok := r0.claimElasticChecker(80, false); ok {
		t.Fatal("standard helper granted while pending P2 was blocked solely by elasticMem")
	}

	// Helpers must yield one by one until memUsed + 400 <= 1650 (1200), unblocking P2.
	yielded := 0
	for _, c := range []program.ElasticHelperClaim{c1, c2, c3} {
		if c.TryYield() {
			yielded++
		}
	}
	if yielded != 3 || adm.memUsedLocked() != 1200 {
		t.Fatalf("yielded=%d memUsed=%d, want 3 and 1200 to unblock P2(400)", yielded, adm.memUsedLocked())
	}
	if !adm.canFitLocked(1, 400, false, false) {
		t.Fatal("P2(400) still does not fit after elastic helpers yielded")
	}

	// With a smaller pending P3 (weight=300), only 2 helpers should yield
	// (1440 -> 1360 -> 1280, where 1280+300=1580 <= 1650), leaving helper 3 running.
	adm.pending = nil
	d1, okD1 := r0.claimElasticChecker(80, false)
	d2, okD2 := r0.claimElasticChecker(80, false)
	d3, okD3 := r0.claimElasticChecker(80, false)
	if !okD1 || !okD2 || !okD3 {
		t.Fatalf("re-claim setup failed: ok=(%v,%v,%v)", okD1, okD2, okD3)
	}
	adm.pending = []scheduledProgramTask{{index: 3, estimate: 1, weight: 300}}
	yielded = 0
	for _, c := range []program.ElasticHelperClaim{d1, d2, d3} {
		if c.TryYield() {
			yielded++
		}
	}
	if yielded != 2 || adm.memUsedLocked() != 1280 || r0.elasticShards != 1 {
		t.Fatalf("for P3(300): yielded=%d memUsed=%d elasticShards=%d, want 2 / 1280 / 1 (no stampede)",
			yielded, adm.memUsedLocked(), r0.elasticShards)
	}
	d1.Release()
	d2.Release()
	d3.Release()
}

func reviewOneTargetProgram(t *testing.T, root string, roots int) (*program.Program, []string) {
	t.Helper()
	paths := make([]string, roots)
	sources := make(map[string]string, roots)
	for i := range paths {
		paths[i] = tspath.ResolvePath(root, fmt.Sprintf("f%03d.ts", i))
		sources[paths[i]] = fmt.Sprintf("export const v%d = %d;\n", i, i)
	}
	host := hostfs.CreateCompilerHost(root, hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), sources))
	opts := &core.CompilerOptions{NoLib: core.TSTrue}
	cfg := testLinterParsedCommandLine(opts, paths, host)
	raw, err := hostfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
		false, cfg, host, false, program.NewReclaimableCheckerPoolFactory(1, paths[:1]),
	)
	if err != nil {
		t.Fatal(err)
	}
	prog := program.NewFromCompiler(raw)
	if n := len(prog.FirstPartySourceFiles()); n != roots {
		t.Fatalf("first-party files %d, want %d", n, roots)
	}
	return prog, paths[:1]
}

// Regression test: completed Programs in a single-load multi-Program elastic
// run must become GC-collectible before later Programs execute (no strong
// *program.Program pointer retention in execution metadata).
func TestReviewCompletedElasticProgramsCollectible(t *testing.T) {
	prev := runtime.GOMAXPROCS(4)
	defer runtime.GOMAXPROCS(prev)
	prevLimit := hostMemoryLimit
	hostMemoryLimit = func() sysmem.MemoryLimit { return sysmem.MemoryLimit{Bytes: 4 * gib, Known: true} }
	defer func() { hostMemoryLimit = prevLimit }()
	budget, _ := effectiveSchedulingLimits(4)
	const projects, files = 4, 500
	weight := estimateProgramMemoryWeight(true, files, 1, 1)
	if 2*weight <= budget {
		t.Fatalf("two Programs unexpectedly fit in memory")
	}
	for _, elastic := range []bool{false, true} {
		t.Run(fmt.Sprintf("elastic=%t", elastic), func(t *testing.T) {
			var mu sync.Mutex
			var programs []weak.Pointer[program.Program]
			var checkers []weak.Pointer[checker.Checker]
			var sources []weak.Pointer[ast.SourceFile]
			countLive := func() (int, int, int) {
				var pp, cc, ss int
				for k := range programs {
					if programs[k].Value() != nil {
						pp++
					}
					if checkers[k].Value() != nil {
						cc++
					}
					if sources[k].Value() != nil {
						ss++
					}
				}
				return pp, cc, ss
			}
			track := rule.ConfiguredRule{
				Name:             "test/lifetime",
				RequiresTypeInfo: true,
				Run: func(ctx rule.RuleContext) rule.RuleListeners {
					mu.Lock()
					defer mu.Unlock()
					if len(programs) == projects-1 {
						runtime.GC()
						runtime.GC()
						p, c, s := countLive()
						if p != 0 || c != 0 || s != 0 {
							t.Errorf("completed Programs still reachable during last task: Programs=%d checkers=%d ASTs=%d", p, c, s)
						}
					}
					programs = append(programs, weak.Make(program.FromContext(&ctx)))
					checkers = append(checkers, weak.Make(ctx.TypeChecker))
					sources = append(sources, weak.Make(ctx.SourceFile))
					return nil
				},
			}
			load := GenerationLoad{
				RootFileCount:   projects * files,
				TargetCount:     projects,
				CheckerCount:    projects,
				ElasticCheckers: elastic,
				Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					native := NativeGeneration{
						Cwd:          "/lifetime",
						RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule { return []rule.ConfiguredRule{track} },
					}
					for i := range projects {
						p, f := reviewOneTargetProgram(t, fmt.Sprintf("/lifetime/p%d", i), files)
						native.Programs = append(native.Programs, p)
						native.TargetsByProgram = append(native.TargetsByProgram, f)
					}
					return Generation{Native: native}, nil, nil
				},
			}
			result, err := RunPipeline(
				t.Context(),
				NewLintRequest(pipelinePlanProvider{plan: GenerationPlan{Loads: []GenerationLoad{load}}}, ObservationPolicy{ProgramExecution: ProgramPhases}, nil),
			)
			if err != nil {
				t.Fatal(err)
			}
			if result.Observation.Native.Lint.LintedFileCount != projects || len(programs) != projects {
				t.Fatal("missing targets")
			}
			runtime.GC()
			runtime.GC()
			if p, c, s := countLive(); p != 0 || c != 0 || s != 0 {
				t.Fatalf("objects still reachable after RunPipeline: Programs=%d checkers=%d ASTs=%d", p, c, s)
			}
		})
	}
}

// Regression test: grouped multi-Program loads must charge every Program whose
// primary/static checker slot can stay resident through the load lease, keeping
// resident memory weight decoupled from serial CPU shard count so sibling loads
// cannot admit over memory budget while earlier Programs' checkers remain live.
func TestReviewGroupResidentSlots(t *testing.T) {
	prev := runtime.GOMAXPROCS(4)
	defer runtime.GOMAXPROCS(prev)
	prevLimit := hostMemoryLimit
	hostMemoryLimit = func() sysmem.MemoryLimit { return sysmem.MemoryLimit{Bytes: 4 * gib, Known: true} }
	defer func() { hostMemoryLimit = prevLimit }()
	budget, _ := effectiveSchedulingLimits(4)
	for _, leased := range []bool{false, true} {
		for _, elastic := range []bool{false, true} {
			for _, undersizedHint := range []bool{false, true} {
				t.Run(fmt.Sprintf("leased=%t/elastic=%t/undersizedHint=%t", leased, elastic, undersizedHint), func(t *testing.T) {
					a, ta := reviewOneTargetProgram(t, "/ab/a", 320)
					b, tb := reviewOneTargetProgram(t, "/ab/b", 320)
					c, tc := reviewOneTargetProgram(t, "/ab/c", 240)
					var first weak.Pointer[checker.Checker]
					var aRemains, overlap atomic.Bool
					rendezvous := make(chan struct{})
					ruleFor := func(sf *ast.SourceFile) []rule.ConfiguredRule {
						return []rule.ConfiguredRule{{
							Name:             "test/resident",
							RequiresTypeInfo: true,
							Run: func(ctx rule.RuleContext) rule.RuleListeners {
								if ctx.TypeChecker == nil {
									t.Error("missing checker")
								}
								switch sf.FileName().AsString() {
								case ta[0]:
									first = weak.Make(ctx.TypeChecker)
								case tb[0]:
									runtime.GC()
									prevChecker := first.Value()
									aRemains.Store(prevChecker != nil && prevChecker != ctx.TypeChecker)
									select {
									case <-rendezvous:
										overlap.Store(true)
									case <-time.After(150 * time.Millisecond):
									}
								case tc[0]:
									select {
									case rendezvous <- struct{}{}:
									case <-time.After(150 * time.Millisecond):
									}
								}
								return nil
							},
						}}
					}
					load := func(progs []*program.Program, files [][]string, roots int, hint bool) GenerationLoad {
						checkerHint := len(progs)
						if undersizedHint && len(progs) > 1 {
							checkerHint = 1
						}
						return GenerationLoad{
							TargetCount:     len(files),
							RootFileCount:   roots,
							CheckerCount:    checkerHint,
							ElasticCheckers: hint,
							Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
								var release ReleaseFunc
								if leased && len(progs) > 1 {
									release = func() { runtime.KeepAlive(progs) }
								}
								return Generation{
									Native: NativeGeneration{
										Programs:         progs,
										TargetsByProgram: files,
										Cwd:              "/ab",
										RulesForFile:     ruleFor,
									},
								}, release, nil
							},
						}
					}
					loads := []GenerationLoad{
						load([]*program.Program{a, b}, [][]string{ta, tb}, 640, elastic),
						load([]*program.Program{c}, [][]string{tc}, 240, false),
					}
					result, err := RunPipeline(
						t.Context(),
						NewLintRequest(pipelinePlanProvider{plan: GenerationPlan{Loads: loads}}, ObservationPolicy{ProgramExecution: ProgramPhases}, nil),
					)
					if err != nil {
						t.Fatal(err)
					}
					if result.Observation.Native.Lint.LintedFileCount != 3 {
						t.Fatal("missing targets")
					}
					total := estimateProgramMemoryWeight(true, 640, 2, 2) + estimateProgramMemoryWeight(true, 240, 1, 1)
					if aRemains.Load() && overlap.Load() && total > budget {
						t.Errorf("sibling admitted while two checkers remained resident in grouped load (total=%d > budget=%d)", total, budget)
					}
				})
			}
		}
	}
}

// Regression test: elastic reuse must charge an already-populated retained
// primarySlot.checker (such as a live typeservice.Session checker) against the
// extra checker memory budget in both soloElasticLimiter and programAdmission,
// preserving session checker identity without oversubscribing resident memory.
func TestReviewRetainedCheckerAccounting(t *testing.T) {
	prevProcs := runtime.GOMAXPROCS(4)
	t.Cleanup(func() { runtime.GOMAXPROCS(prevProcs) })

	prevLimit := hostMemoryLimit
	prevReadHeap := readRuntimeHeap
	hostMemoryLimit = func() sysmem.MemoryLimit {
		return sysmem.MemoryLimit{Bytes: 8 * gib, Known: true}
	}
	readRuntimeHeap = func() runtimeHeapSnapshot {
		return runtimeHeapSnapshot{liveBytes: 64 << 20, inUseBytes: 64 << 20}
	}
	t.Cleanup(func() {
		hostMemoryLimit = prevLimit
		readRuntimeHeap = prevReadHeap
	})

	t.Run("solo-200-file-8gib-respects-240-budget-with-live-session", func(t *testing.T) {
		const fileCount = 200
		root := "/review-retained-checker-accounting"
		overlay := make(map[string]string, fileCount)
		names := make([]string, 0, fileCount)
		for i := range fileCount {
			name := tspath.ResolvePath(root, fmt.Sprintf("f_%03d.ts", i))
			overlay[name] = fmt.Sprintf("export const v_%d: number = %d;\nexport function fn_%d(x: number): number { return x + v_%d; }\n", i, i, i, i)
			names = append(names, name)
		}
		fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), overlay)
		host := hostfs.CreateCompilerHost(root, fs)
		cfg := testLinterParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue}, names, host)
		raw, err := hostfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
			false, cfg, host, false, program.NewReclaimableCheckerPoolFactory(len(names), names),
		)
		if err != nil {
			t.Fatalf("CreateProgram: %v", err)
		}
		prog := program.NewFromCompiler(raw)
		sfs := make([]*ast.SourceFile, 0, len(names))
		for _, n := range names {
			sfs = append(sfs, prog.GetSourceFile(n))
		}

		var (
			activeNative atomic.Int32
			peakNative   atomic.Int32
			lintedCount  atomic.Int32
			seenMu       sync.Mutex
			seenCheckers map[*checker.Checker]struct{}
		)
		resetRunMetrics := func() {
			activeNative.Store(0)
			peakNative.Store(0)
			lintedCount.Store(0)
			seenMu.Lock()
			seenCheckers = make(map[*checker.Checker]struct{})
			seenMu.Unlock()
		}

		plan := mustPrepareLintPlan(t, PrepareLintPlanOptions{
			Programs:         []*program.Program{prog},
			TargetsByProgram: [][]string{names},
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name:             "test/measure-concurrent-checkers",
					RequiresTypeInfo: true,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						cur := activeNative.Add(1)
						for {
							old := peakNative.Load()
							if cur <= old || peakNative.CompareAndSwap(old, cur) {
								break
							}
						}
						seenMu.Lock()
						seenCheckers[ctx.TypeChecker] = struct{}{}
						seenMu.Unlock()
						lintedCount.Add(1)
						time.Sleep(2 * time.Millisecond)
						activeNative.Add(-1)
						return nil
					},
				}}
			},
		})

		// Run 1: fresh elastic pool (no retained primarySlot.checker).
		// 8 GiB soloExtraCheckerMemoryBudget = 240, extraWeight(200) = 80 -> up to 4 native / 4 resident.
		resetRunMetrics()
		if _, err := RunLinter(RunLinterOptions{LintPlan: plan}); err != nil {
			t.Fatalf("RunLinter(run 1): %v", err)
		}
		if got := lintedCount.Load(); got != fileCount {
			t.Fatalf("run 1 linted %d files, want %d", got, fileCount)
		}
		run1PeakNative := int(peakNative.Load())
		if run1PeakNative != 4 {
			t.Fatalf("run 1 peak active native checkers = %d, want 4", run1PeakNative)
		}

		// Open a live typeservice.Session and query the Program so primarySlot.checker is populated.
		sess, err := typeservice.New(context.Background(), prog, sfs)
		if err != nil {
			t.Fatalf("typeservice.New: %v", err)
		}
		defer sess.Close()
		binding, err := sess.BindTarget(sfs[0])
		if err != nil {
			t.Fatalf("BindTarget: %v", err)
		}
		if _, err := sess.Query(context.Background(), typeservice.Query{
			Scope:   binding.Scope,
			Request: &typeservice.CheckerRequest{Op: "void"},
		}); err != nil {
			t.Fatalf("typeservice Query 1: %v", err)
		}
		sessionChk, releaseSessionChk := prog.TypeCheckerForFile(context.Background(), sfs[0])
		releaseSessionChk()
		if sessionChk == nil {
			t.Fatal("expected non-nil retained primarySlot.checker after typeservice Query 1")
		}

		// Run 2: elastic reuse with live typeservice.Session holding primarySlot.checker.
		// Retained checker consumes 80 of the 240 extra budget, leaving room for
		// 1 native primary + at most 2 helpers = 3 native / 4 resident (240 <= 240).
		resetRunMetrics()
		if _, err := RunLinter(RunLinterOptions{LintPlan: plan}); err != nil {
			t.Fatalf("RunLinter(run 2): %v", err)
		}
		if got := lintedCount.Load(); got != fileCount {
			t.Fatalf("run 2 linted %d files, want %d", got, fileCount)
		}
		run2PeakNative := int(peakNative.Load())
		run2PeakResident := run2PeakNative + 1 // +1 retained session checker
		extraWeight := extraCheckerMemoryWeight(fileCount)
		run2ExtraWeight := (run2PeakResident - 1) * extraWeight
		if run2PeakNative > 3 || run2PeakResident > 4 || run2ExtraWeight > standardSoloExtraCheckerBudget {
			t.Fatalf("run 2 exceeded solo budget with retained session checker: peakNative=%d peakResident=%d extraWeight=%d (budget=%d)",
				run2PeakNative, run2PeakResident, run2ExtraWeight, standardSoloExtraCheckerBudget)
		}
		if run2PeakNative < 2 {
			t.Fatalf("run 2 peakNative=%d, expected helpers to still scale within remaining budget", run2PeakNative)
		}
		seenMu.Lock()
		_, reusedSessionChk := seenCheckers[sessionChk]
		seenMu.Unlock()
		if reusedSessionChk {
			t.Fatal("run 2 unexpectedly executed native partition lint on the retained session checker")
		}

		// Verify live typeservice.Session remains usable with identical checker pointer.
		if _, err := sess.Query(context.Background(), typeservice.Query{
			Scope:   binding.Scope,
			Request: &typeservice.CheckerRequest{Op: "void"},
		}); err != nil {
			t.Fatalf("typeservice Query 2 after elastic reuse failed: %v", err)
		}
		afterChk, releaseAfterChk := prog.TypeCheckerForFile(context.Background(), sfs[0])
		releaseAfterChk()
		if afterChk != sessionChk {
			t.Fatalf("retained session checker identity changed across elastic reuse: %p -> %p", sessionChk, afterChk)
		}
	})

	t.Run("program-admission-charges-retained-primary-against-solo-and-idle-budgets", func(t *testing.T) {
		// 1) Oversized solo Program in programAdmission (memWeight=2000 > memBudget=1650, soloCap=240).
		adm := newProgramAdmission(4, 4, 1650)
		adm.soloExtraMemBudget = standardSoloExtraCheckerBudget // 240
		r := adm.reserveTaskLocked(1, 4, 2240, false)           // 2000 base + 240 pre-reserve
		r.splitReservedElasticMem(240)

		relRetained := r.chargeRetainedChecker(80)
		if r.retainedPrimaryMem != 80 || r.reservedElasticMem != 160 || adm.privateMemUsed != 2240 {
			t.Fatalf("after chargeRetainedChecker: retained=%d reserved=%d private=%d",
				r.retainedPrimaryMem, r.reservedElasticMem, adm.privateMemUsed)
		}
		c1, ok1 := r.claimElasticChecker(80, false)
		c2, ok2 := r.claimElasticChecker(80, false)
		if !ok1 || !ok2 {
			t.Fatalf("expected 2 helpers within soloCap=240 alongside retained primary, got ok=(%v,%v)", ok1, ok2)
		}
		if _, ok3 := r.claimElasticChecker(80, false); ok3 {
			t.Fatal("3rd helper bypassed soloExtraMemBudget=240 alongside retainedPrimaryMem=80")
		}
		c1.Release()
		c2.Release()
		relRetained()
		relRetained() // idempotent double release
		if r.retainedPrimaryMem != 0 || adm.privateMemUsed != 2000 {
			t.Fatalf("after release: retained=%d private=%d, want 0 and 2000", r.retainedPrimaryMem, adm.privateMemUsed)
		}
		r.close()
		if adm.privateMemUsed != 0 || adm.shards != 0 {
			t.Fatalf("after close: private=%d shards=%d, want 0/0", adm.privateMemUsed, adm.shards)
		}

		// 2) Multi-unit idle-core envelope (baseMem=1600 <= memBudget=1650, soloCap=240):
		//    retainedPrimaryMem=80 on r0 leaves room for 2 helpers total (160), denying a 3rd.
		admEnv := newProgramAdmission(6, 4, 1650)
		admEnv.soloExtraMemBudget = standardSoloExtraCheckerBudget // 240
		r0 := admEnv.reserveTaskLocked(1, 4, 900, false)
		r1 := admEnv.reserveTaskLocked(1, 4, 700, false)
		rel0 := r0.chargeRetainedChecker(80)
		h1, okH1 := r0.claimElasticChecker(80, false)
		h2, okH2 := r1.claimElasticChecker(80, false)
		if !okH1 || !okH2 {
			t.Fatalf("idle-core envelope denied helpers within 240: ok=(%v,%v)", okH1, okH2)
		}
		if _, okH3 := r1.claimElasticChecker(80, false); okH3 {
			t.Fatal("idle-core envelope exceeded soloCap=240 when retainedPrimaryMem=80 was active")
		}
		// Close without calling rel0 must still zero accounting cleanly (panic safety).
		h1.Release()
		h2.Release()
		r1.close()
		r0.close()
		rel0() // safe after close
		if admEnv.privateMemUsed != 0 || admEnv.shards != 0 {
			t.Fatalf("after un-released retained close: private=%d shards=%d, want 0/0", admEnv.privateMemUsed, admEnv.shards)
		}
	})
}

// Regression suite covering whole-framework scheduling, accounting, cancel,
// duplicate-Program, phantom-shrink, pre-populated retained-primary, and
// grouped non-elastic invariants.
func TestReviewFrameworkWholeLifecycleInvariants(t *testing.T) {
	t.Run("pre-canceled-context-rejected-on-uncontended-upgrade-fast-paths", func(t *testing.T) {
		canceledCtx, cancel := context.WithCancel(context.Background())
		cancel()

		adm := newProgramAdmission(4, 4, 1650)
		// 1) acquireStaticExecution solo fast path (otherActive == 0) + zero-extra fast path.
		rExec := adm.reserveTaskLocked(1, 4, 890, false)
		rExec.splitElasticStartupMem(240, 0)
		if err := rExec.acquireStaticExecution(canceledCtx, 890, 240, 4, nil); !errors.Is(err, context.Canceled) {
			t.Fatalf("acquireStaticExecution(canceled, solo) = %v, want context.Canceled", err)
		}
		if rExec.reservedElasticMem != 0 || rExec.remaining != 0 {
			t.Fatalf("acquireStaticExecution(canceled) did not release reserve/shards: reserve=%d rem=%d",
				rExec.reservedElasticMem, rExec.remaining)
		}
		rExec.close()

		// 2) acquireStaticFallback zero-extra fast path and solo upgrade fast path.
		rFBZero := adm.reserveTaskLocked(1, 4, 890, false)
		rFBZero.splitElasticStartupMem(160, 80)
		if err := rFBZero.acquireStaticFallback(canceledCtx, 0, 1); !errors.Is(err, context.Canceled) {
			t.Fatalf("acquireStaticFallback(canceled, zero) = %v, want context.Canceled", err)
		}
		if rFBZero.reservedElasticMem != 0 || rFBZero.preChargedRetainedMem != 0 || rFBZero.remaining != 0 {
			t.Fatalf("acquireStaticFallback(canceled, zero) leaked: reserve=%d pre=%d rem=%d",
				rFBZero.reservedElasticMem, rFBZero.preChargedRetainedMem, rFBZero.remaining)
		}
		rFBZero.close()

		rFBSolo := adm.reserveTaskLocked(1, 4, 890, false)
		rFBSolo.splitReservedElasticMem(240)
		if err := rFBSolo.acquireStaticFallback(canceledCtx, 240, 4); !errors.Is(err, context.Canceled) {
			t.Fatalf("acquireStaticFallback(canceled, solo) = %v, want context.Canceled", err)
		}
		rFBSolo.close()

		// 3) acquireGroupedStaticFallback zero-extra fast path and solo upgrade fast path.
		rGrpZero := adm.reserveTaskLocked(1, 4, 890, false)
		rGrpZero.splitReservedElasticMem(80)
		if _, err := rGrpZero.acquireGroupedStaticFallback(canceledCtx, 0, 0, 1); !errors.Is(err, context.Canceled) {
			t.Fatalf("acquireGroupedStaticFallback(canceled, zero) = %v, want context.Canceled", err)
		}
		rGrpZero.close()

		rGrpSolo := adm.reserveTaskLocked(1, 4, 890, false)
		if _, err := rGrpSolo.acquireGroupedStaticFallback(canceledCtx, 240, 240, 4); !errors.Is(err, context.Canceled) {
			t.Fatalf("acquireGroupedStaticFallback(canceled, solo) = %v, want context.Canceled", err)
		}
		rGrpSolo.close()

		if adm.privateMemUsed != 0 || adm.shards != 0 || adm.activeUnits != 0 {
			t.Fatalf("admission leaked after canceled upgrades: mem=%d shards=%d active=%d",
				adm.privateMemUsed, adm.shards, adm.activeUnits)
		}
	})

	t.Run("duplicate-program-in-grouped-load-preserves-elastic-and-single-pool-accounting", func(t *testing.T) {
		prev := runtime.GOMAXPROCS(4)
		t.Cleanup(func() { runtime.GOMAXPROCS(prev) })
		prevLimit := hostMemoryLimit
		hostMemoryLimit = func() sysmem.MemoryLimit { return sysmem.MemoryLimit{Bytes: 4 * gib, Known: true} }
		t.Cleanup(func() { hostMemoryLimit = prevLimit })

		// Build one 320-file elastic Program P with two distinct target files,
		// passed twice in the same grouped load: Programs: [P, P], Targets: [[f0], [f1]].
		// Distinct pool accounting charges P's 320-file graph once plus 1 retained
		// primary checker for slice 1 (150 + 320 + 80 = 550, NOT doubled 640-file
		// graph = 790), so a 480-file sibling (150 + 480 = 630; 550 + 630 = 1,180 <= 1,200)
		// fits concurrently while BOTH slices of [P, P] stay in elastic mode.
		root := "/dup-prog-load"
		overlay := make(map[string]string, 320)
		names := make([]string, 0, 320)
		for i := range 320 {
			name := tspath.ResolvePath(root, fmt.Sprintf("f%03d.ts", i))
			names = append(names, name)
			overlay[name] = fmt.Sprintf("export const v%d: number = %d;\n", i, i)
		}
		fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), overlay)
		host := hostfs.CreateCompilerHost(root, fsys)
		cfg := testLinterParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue}, names, host)
		rawP, err := hostfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
			false, cfg, host, false, program.NewReclaimableCheckerPoolFactory(2, names[:2]),
		)
		if err != nil {
			t.Fatalf("create P: %v", err)
		}
		progP := program.NewFromCompiler(rawP)
		progSib, sibTargets := reviewOneTargetProgram(t, "/dup-prog-sib", 480)

		rendezvous := make(chan struct{})
		var overlapped atomic.Bool
		var lintedP atomic.Int32
		loads := []GenerationLoad{
			{
				TargetCount:     2,
				RootFileCount:   320,
				CheckerCount:    1,
				ElasticCheckers: true,
				Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					return Generation{
						Native: NativeGeneration{
							Programs:         []*program.Program{progP, progP},
							TargetsByProgram: [][]string{{names[0]}, {names[1]}},
							Cwd:              root,
							RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
								return []rule.ConfiguredRule{{
									Name:             "test/dup-p",
									RequiresTypeInfo: true,
									Run: func(rc rule.RuleContext) rule.RuleListeners {
										if rc.TypeChecker == nil {
											t.Error("missing checker on duplicate Program")
										}
										if lintedP.Add(1) == 1 {
											select {
											case <-rendezvous:
												overlapped.Store(true)
											case <-time.After(300 * time.Millisecond):
											}
										}
										return nil
									},
								}}
							},
						},
					}, nil, nil
				},
			},
			{
				TargetCount:     1,
				RootFileCount:   480,
				CheckerCount:    1,
				ElasticCheckers: false,
				Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					return Generation{
						Native: NativeGeneration{
							Programs:         []*program.Program{progSib},
							TargetsByProgram: [][]string{sibTargets},
							Cwd:              "/dup-prog-sib",
							RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
								return []rule.ConfiguredRule{{
									Name:             "test/dup-sib",
									RequiresTypeInfo: true,
									Run: func(rule.RuleContext) rule.RuleListeners {
										select {
										case rendezvous <- struct{}{}:
										case <-time.After(300 * time.Millisecond):
										}
										return nil
									},
								}}
							},
						},
					}, nil, nil
				},
			},
		}
		res, err := RunPipeline(
			t.Context(),
			NewLintRequest(pipelinePlanProvider{plan: GenerationPlan{Loads: loads}}, ObservationPolicy{ProgramExecution: ProgramPhases}, nil),
		)
		if err != nil {
			t.Fatalf("RunPipeline([P, P]): %v", err)
		}
		if res.Observation.Native.Lint.LintedFileCount != 3 || lintedP.Load() != 2 {
			t.Fatalf("linted=%d lintedP=%d, want 3 and 2", res.Observation.Native.Lint.LintedFileCount, lintedP.Load())
		}
		if !progP.CanRunElasticNativeLint() {
			t.Fatal("duplicate [P, P] entry fell back to static pool instead of staying elastic on both slices")
		}
		if !overlapped.Load() {
			t.Fatal("sibling did not overlap [P, P] (P's graph was double-counted)")
		}

		// Part B: Fresh [P(420), P(420)] populates primarySlot.checker on slice 0 and
		// allocates a 2nd concurrent checker on slice 1 (570 + 80 = 650), so a 450-file
		// sibling (600; 650 + 600 = 1,250 > 1,200) must NOT overlap slice 1.
		rootB := "/dup-fresh-gate"
		overlayB := make(map[string]string, 420)
		namesB := make([]string, 0, 420)
		for i := range 420 {
			name := tspath.ResolvePath(rootB, fmt.Sprintf("g%03d.ts", i))
			namesB = append(namesB, name)
			overlayB[name] = fmt.Sprintf("export const g%d: number = %d;\n", i, i)
		}
		fsysB := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), overlayB)
		hostB := hostfs.CreateCompilerHost(rootB, fsysB)
		cfgB := testLinterParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue}, namesB, hostB)
		rawPB, err := hostfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
			false, cfgB, hostB, false, program.NewReclaimableCheckerPoolFactory(2, namesB[:2]),
		)
		if err != nil {
			t.Fatalf("create PB: %v", err)
		}
		progPB := program.NewFromCompiler(rawPB)
		progCB, cbTargets := reviewOneTargetProgram(t, "/dup-fresh-c", 450)

		rvB := make(chan struct{})
		var overlapB atomic.Bool
		loadsB := []GenerationLoad{
			{
				TargetCount:     2,
				RootFileCount:   420,
				CheckerCount:    1,
				ElasticCheckers: true,
				Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					return Generation{Native: NativeGeneration{
						Programs:         []*program.Program{progPB, progPB},
						TargetsByProgram: [][]string{{namesB[0]}, {namesB[1]}},
						Cwd:              rootB,
						RulesForFile: func(sf *ast.SourceFile) []rule.ConfiguredRule {
							return []rule.ConfiguredRule{{
								Name:             "test/dup-fresh-p",
								RequiresTypeInfo: true,
								Run: func(rule.RuleContext) rule.RuleListeners {
									if sf.FileName().AsString() == namesB[1] {
										select {
										case <-rvB:
											overlapB.Store(true)
										case <-time.After(150 * time.Millisecond):
										}
									}
									return nil
								},
							}}
						},
					}}, nil, nil
				},
			},
			{
				TargetCount:     1,
				RootFileCount:   450,
				CheckerCount:    1,
				ElasticCheckers: false,
				Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					return Generation{Native: NativeGeneration{
						Programs:         []*program.Program{progCB},
						TargetsByProgram: [][]string{cbTargets},
						Cwd:              "/dup-fresh-c",
						RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
							return []rule.ConfiguredRule{{
								Name:             "test/dup-fresh-c",
								RequiresTypeInfo: true,
								Run: func(rule.RuleContext) rule.RuleListeners {
									select {
									case rvB <- struct{}{}:
									case <-time.After(150 * time.Millisecond):
									}
									return nil
								},
							}}
						},
					}}, nil, nil
				},
			},
		}
		if _, err := RunPipeline(
			t.Context(),
			NewLintRequest(pipelinePlanProvider{plan: GenerationPlan{Loads: loadsB}}, ObservationPolicy{ProgramExecution: ProgramPhases}, nil),
		); err != nil {
			t.Fatalf("RunPipeline(fresh [P, P] gate): %v", err)
		}
		if overlapB.Load() {
			t.Fatal("sibling C overlapped fresh duplicate [P, P] slice 1 holding retained primary + partChk (1,250 > 1,200)")
		}
	})

	t.Run("phantom-shrink-and-grouped-fallback-preserve-sibling-anchors", func(t *testing.T) {
		prev := runtime.GOMAXPROCS(4)
		t.Cleanup(func() { runtime.GOMAXPROCS(prev) })
		prevLimit := hostMemoryLimit
		hostMemoryLimit = func() sysmem.MemoryLimit { return sysmem.MemoryLimit{Bytes: 4 * gib, Known: true} }
		t.Cleanup(func() { hostMemoryLimit = prevLimit })

		// Part A: Grouped load [A(elastic, plugin-only, configuredCount=4), B(elastic), D(elastic), E(elastic)].
		// Total 4*100 = 400 ASTs, base=150, 3 sibling anchors = 3*80 = 240 -> weight = 790.
		// Sibling C has 300 ASTs -> weight = 450 (790 + 450 = 1,240 > 1,200).
		// When A enters typed plugin IPC and shrinks its uninitialized 4->1 pool,
		// shrinkableStaticExtraMem == 0 so B/D/E's 240 anchor units stay intact
		// and C must remain blocked until Load 0 closes.
		makeReclaimable := func(dir string, fileCount int, targetHint int) (*program.Program, []string) {
			overlay := make(map[string]string, fileCount)
			names := make([]string, 0, fileCount)
			for i := range fileCount {
				name := tspath.ResolvePath(dir, fmt.Sprintf("f%03d.ts", i))
				names = append(names, name)
				overlay[name] = fmt.Sprintf("export const x%d: number = %d;\n", i, i)
			}
			fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), overlay)
			host := hostfs.CreateCompilerHost(dir, fsys)
			cfg := testLinterParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue}, names, host)
			raw, err := hostfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
				false, cfg, host, false, program.NewReclaimableCheckerPoolFactory(targetHint, names[:min(targetHint, len(names))]),
			)
			if err != nil {
				t.Fatalf("create %s: %v", dir, err)
			}
			return program.NewFromCompiler(raw), names
		}
		progA, filesA := makeReclaimable("/phantom-a", 100, 64) // configuredCount = 4
		progB, filesB := makeReclaimable("/phantom-b", 100, 1)
		progD, filesD := makeReclaimable("/phantom-d", 100, 1)
		progE, filesE := makeReclaimable("/phantom-e", 100, 1)
		progC, filesC := reviewOneTargetProgram(t, "/phantom-c", 300)

		if progA.ConfiguredCheckerCount() != 4 {
			t.Fatalf("progA configured checkers = %d, want 4", progA.ConfiguredCheckerCount())
		}
		pluginEntered := make(chan struct{})
		releasePlugin := make(chan struct{})
		var sibAdmittedDuringPlugin atomic.Bool
		var inPlugin atomic.Bool

		loads := []GenerationLoad{
			{
				TargetCount:     4,
				RootFileCount:   400,
				CheckerCount:    4,
				ElasticCheckers: true,
				Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					return Generation{
						Native: NativeGeneration{
							Programs:         []*program.Program{progA, progB, progD, progE},
							TargetsByProgram: [][]string{{filesA[0]}, {filesB[0]}, {filesD[0]}, {filesE[0]}},
							Cwd:              "/",
							RulesForFile: func(sf *ast.SourceFile) []rule.ConfiguredRule {
								if sf.FileName().AsString() == filesA[0] {
									// Plugin-only on A: RunElasticNativeLint is skipped so A stays v == nil with configuredCount=4.
									return []rule.ConfiguredRule{{Name: "plugin/typed", IsEslintPluginRule: true, Severity: rule.SeverityError}}
								}
								return []rule.ConfiguredRule{{
									Name:             "native/typed",
									RequiresTypeInfo: true,
									Run:              func(rule.RuleContext) rule.RuleListeners { return nil },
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
				TargetCount:     1,
				RootFileCount:   300,
				CheckerCount:    1,
				ElasticCheckers: false,
				Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					if inPlugin.Load() {
						sibAdmittedDuringPlugin.Store(true)
					}
					return Generation{
						Native: NativeGeneration{
							Programs:         []*program.Program{progC},
							TargetsByProgram: [][]string{filesC},
							Cwd:              "/phantom-c",
							RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
								return []rule.ConfiguredRule{{
									Name:             "native/c",
									RequiresTypeInfo: true,
									Run:              func(rule.RuleContext) rule.RuleListeners { return nil },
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
			_, runErr := RunPipeline(
				context.Background(),
				NewLintRequest(
					pipelinePlanProvider{plan: GenerationPlan{Loads: loads}},
					ObservationPolicy{ProgramExecution: ProgramComplete},
					EslintPluginDispatchFunc(func(_ context.Context, req EslintPluginLintRequest) (*EslintPluginLintResult, error) {
						inPlugin.Store(true)
						close(pluginEntered)
						<-releasePlugin
						inPlugin.Store(false)
						return &EslintPluginLintResult{Results: []EslintPluginFileResult{{FilePath: req.Files[0].Path}}}, nil
					}),
				),
			)
			done <- runErr
		}()

		<-pluginEntered
		time.Sleep(120 * time.Millisecond)
		close(releasePlugin)
		if runErr := <-done; runErr != nil {
			t.Fatalf("phantom shrink pipeline: %v", runErr)
		}
		if sibAdmittedDuringPlugin.Load() {
			t.Fatal("sibling admitted during typed plugin IPC: phantom ShrinkProgramCheckers erased B/D/E anchor checker weights")
		}

		// Part B: Grouped fallback weight unit parity: fallback adds 3*80 (load's perExtraCheckerWeight)
		// and downgradeTypedAfterNative deducts 3*80, leaving sibling B's 80-unit anchor untouched.
		adm := newProgramAdmission(4, 4, 1200)
		r := adm.reserveTaskLocked(1, 1, 150+640+80, false) // base 150 + 640 ASTs + 1 sibling anchor (80)
		r.finishBuildWithASTsAndDetails(150+640+80, 80, 0, 0, 0, -1, nil)
		restore, err := r.acquireGroupedStaticFallback(context.Background(), 3*80, 3*80, 4)
		if err != nil {
			t.Fatalf("acquireGroupedStaticFallback: %v", err)
		}
		restore()
		r.downgradeTypedAfterNative(1, 3*80)
		adm.mu.Lock()
		remainingMem := adm.memUsedLocked()
		remainingStatic := r.staticExtraCheckerMem
		adm.mu.Unlock()
		if remainingMem != 150+640+80 || remainingStatic != 80 {
			t.Fatalf("after grouped fallback + shrink: mem=%d staticExtra=%d, want %d and 80",
				remainingMem, remainingStatic, 150+640+80)
		}
		r.close()
	})

	t.Run("pre-populated-retained-primary-checker-gated-at-admission", func(t *testing.T) {
		prevLimit := hostMemoryLimit
		hostMemoryLimit = func() sysmem.MemoryLimit { return sysmem.MemoryLimit{Bytes: 4 * gib, Known: true} }
		t.Cleanup(func() { hostMemoryLimit = prevLimit })

		makePopulatedElastic := func(dir string, fileCount int) (*program.Program, []string) {
			prog, files := reviewOneTargetProgram(t, dir, fileCount)
			// Run one single-partition elastic pass so primarySlot.checker is populated
			// while the pool remains elastic-only (HasRetainedPrimaryChecker() == true).
			sf := prog.GetSourceFile(files[0])
			if !prog.RunElasticNativeLint(t.Context(), []*ast.SourceFile{sf}, program.ElasticNativeLintOptions{MaxCheckers: 1}, func() func(int, *checker.Checker) {
				return func(int, *checker.Checker) {}
			}) {
				t.Fatalf("initial elastic populate on %s returned false", dir)
			}
			if !prog.CanRunElasticNativeLint() || !prog.HasRetainedPrimaryChecker() {
				t.Fatalf("%s: expected elastic-only with retained primary checker (elastic=%v retained=%v)",
					dir, prog.CanRunElasticNativeLint(), prog.HasRetainedPrimaryChecker())
			}
			return prog, files
		}

		// Part A: Grouped [B(260), A(260, reused with populated primary)] vs [C(280)] on 4 GiB (memBudget=1200).
		// Load 0 needs 150 + 520 + 80 (B+A resident) + 80 (A's concurrent partChk) = 830.
		// Load 1 (C) needs 150 + 280 = 430. 830 + 430 = 1,260 > 1,200 -> must NOT overlap.
		t.Run("grouped-load", func(t *testing.T) {
			prev := runtime.GOMAXPROCS(4)
			t.Cleanup(func() { runtime.GOMAXPROCS(prev) })
			progB, tb := reviewOneTargetProgram(t, "/prepop-grp-b", 260)
			progA, ta := makePopulatedElastic("/prepop-grp-a", 260)
			progC, tc := reviewOneTargetProgram(t, "/prepop-grp-c", 280)

			rendezvous := make(chan struct{})
			var overlap atomic.Bool
			ruleFor := func(sf *ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name:             "test/prepop-grp",
					RequiresTypeInfo: true,
					Run: func(rule.RuleContext) rule.RuleListeners {
						switch sf.FileName().AsString() {
						case ta[0]:
							select {
							case <-rendezvous:
								overlap.Store(true)
							case <-time.After(150 * time.Millisecond):
							}
						case tc[0]:
							select {
							case rendezvous <- struct{}{}:
							case <-time.After(150 * time.Millisecond):
							}
						}
						return nil
					},
				}}
			}
			loads := []GenerationLoad{
				{
					TargetCount:     2,
					RootFileCount:   520,
					CheckerCount:    2,
					ElasticCheckers: true,
					Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
						return Generation{Native: NativeGeneration{
							Programs:         []*program.Program{progB, progA},
							TargetsByProgram: [][]string{tb, ta},
							Cwd:              "/",
							RulesForFile:     ruleFor,
						}}, nil, nil
					},
				},
				{
					TargetCount:     1,
					RootFileCount:   280,
					CheckerCount:    1,
					ElasticCheckers: false,
					Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
						return Generation{Native: NativeGeneration{
							Programs:         []*program.Program{progC},
							TargetsByProgram: [][]string{tc},
							Cwd:              "/prepop-grp-c",
							RulesForFile:     ruleFor,
						}}, nil, nil
					},
				},
			}
			if _, err := RunPipeline(
				t.Context(),
				NewLintRequest(pipelinePlanProvider{plan: GenerationPlan{Loads: loads}}, ObservationPolicy{ProgramExecution: ProgramPhases}, nil),
			); err != nil {
				t.Fatalf("RunPipeline(grouped pre-populated): %v", err)
			}
			if overlap.Load() {
				t.Fatal("sibling C overlapped grouped load holding pre-populated retained primary + partChk (1,260 > 1,200)")
			}
		})

		// Part B: Single-Program [A(420, 1-target, populated primary)] vs [C(450)] on 2 cores / 4 GiB.
		// On 2 cores, expectedElasticCap=1 -> reservedElasticMem=0, so preChargedRetainedMem=80
		// must gate Load 0 (570+80=650) vs Load 1 (600): 650 + 600 = 1,250 > 1,200.
		t.Run("single-program-zero-reserve", func(t *testing.T) {
			prev := runtime.GOMAXPROCS(2)
			t.Cleanup(func() { runtime.GOMAXPROCS(prev) })
			progA, ta := makePopulatedElastic("/prepop-solo-a", 420)
			progC, tc := reviewOneTargetProgram(t, "/prepop-solo-c", 450)

			rendezvous := make(chan struct{})
			var overlap atomic.Bool
			ruleFor := func(sf *ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name:             "test/prepop-solo",
					RequiresTypeInfo: true,
					Run: func(rule.RuleContext) rule.RuleListeners {
						switch sf.FileName().AsString() {
						case ta[0]:
							select {
							case <-rendezvous:
								overlap.Store(true)
							case <-time.After(150 * time.Millisecond):
							}
						case tc[0]:
							select {
							case rendezvous <- struct{}{}:
							case <-time.After(150 * time.Millisecond):
							}
						}
						return nil
					},
				}}
			}
			loads := []GenerationLoad{
				{
					TargetCount:     1,
					RootFileCount:   420,
					CheckerCount:    1,
					ElasticCheckers: true,
					Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
						return Generation{Native: NativeGeneration{
							Programs:         []*program.Program{progA},
							TargetsByProgram: [][]string{ta},
							Cwd:              "/prepop-solo-a",
							RulesForFile:     ruleFor,
						}}, nil, nil
					},
				},
				{
					TargetCount:     1,
					RootFileCount:   450,
					CheckerCount:    1,
					ElasticCheckers: false,
					Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
						return Generation{Native: NativeGeneration{
							Programs:         []*program.Program{progC},
							TargetsByProgram: [][]string{tc},
							Cwd:              "/prepop-solo-c",
							RulesForFile:     ruleFor,
						}}, nil, nil
					},
				},
			}
			if _, err := RunPipeline(
				t.Context(),
				NewLintRequest(pipelinePlanProvider{plan: GenerationPlan{Loads: loads}}, ObservationPolicy{ProgramExecution: ProgramPhases}, nil),
			); err != nil {
				t.Fatalf("RunPipeline(single-program pre-populated): %v", err)
			}
			if overlap.Load() {
				t.Fatal("sibling C overlapped single-Program elastic load with pre-populated retained primary checker (1,250 > 1,200)")
			}
		})
	})

	t.Run("grouped-non-elastic-releases-unused-cpu-shard-and-reconciles-undersized-hint", func(t *testing.T) {
		prevLimit := hostMemoryLimit
		hostMemoryLimit = func() sysmem.MemoryLimit { return sysmem.MemoryLimit{Bytes: 4 * gib, Known: true} }
		t.Cleanup(func() { hostMemoryLimit = prevLimit })

		makeNonReclaimableOneChecker := func(dir string, fileCount int) (*program.Program, []string) {
			overlay := make(map[string]string, fileCount)
			names := make([]string, 0, fileCount)
			for i := range fileCount {
				name := tspath.ResolvePath(dir, fmt.Sprintf("f%03d.ts", i))
				names = append(names, name)
				overlay[name] = fmt.Sprintf("export const v%d: number = %d;\n", i, i)
			}
			fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), overlay)
			host := hostfs.CreateCompilerHost(dir, fsys)
			one := 1
			cfg := testLinterParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue, Checkers: &one}, names, host)
			raw, err := hostfs.CreateProgramFromParsedConfigLenient(false, cfg, host)
			if err != nil {
				t.Fatalf("create %s: %v", dir, err)
			}
			return program.NewFromCompiler(raw), names[:1]
		}

		// Part A: On GOMAXPROCS=2, Load 0 = [A(1), B(1)] with ElasticCheckers: false, CheckerCount: 2
		// runs A and B serially on 1 CPU shard and must release the unused 2nd shard so sibling C
		// runs concurrently rather than starving until Load 0 finishes.
		t.Run("releases-unused-cpu-shard", func(t *testing.T) {
			prev := runtime.GOMAXPROCS(2)
			t.Cleanup(func() { runtime.GOMAXPROCS(prev) })
			progA, ta := makeNonReclaimableOneChecker("/grp-shard-a", 40)
			progB, tb := makeNonReclaimableOneChecker("/grp-shard-b", 40)
			progC, tc := makeNonReclaimableOneChecker("/grp-shard-c", 40)

			rendezvous := make(chan struct{})
			var overlapped atomic.Bool
			ruleFor := func(sf *ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name:             "test/grp-shard",
					RequiresTypeInfo: true,
					Run: func(rule.RuleContext) rule.RuleListeners {
						switch sf.FileName().AsString() {
						case ta[0]:
							select {
							case <-rendezvous:
								overlapped.Store(true)
							case <-time.After(300 * time.Millisecond):
							}
						case tc[0]:
							select {
							case rendezvous <- struct{}{}:
							case <-time.After(300 * time.Millisecond):
							}
						}
						return nil
					},
				}}
			}
			loads := []GenerationLoad{
				{
					TargetCount:     2,
					RootFileCount:   80,
					CheckerCount:    2,
					ElasticCheckers: false,
					Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
						return Generation{Native: NativeGeneration{
							Programs:         []*program.Program{progA, progB},
							TargetsByProgram: [][]string{ta, tb},
							Cwd:              "/",
							RulesForFile:     ruleFor,
						}}, nil, nil
					},
				},
				{
					TargetCount:     1,
					RootFileCount:   40,
					CheckerCount:    1,
					ElasticCheckers: false,
					Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
						return Generation{Native: NativeGeneration{
							Programs:         []*program.Program{progC},
							TargetsByProgram: [][]string{tc},
							Cwd:              "/grp-shard-c",
							RulesForFile:     ruleFor,
						}}, nil, nil
					},
				},
			}
			if _, err := RunPipeline(
				t.Context(),
				NewLintRequest(pipelinePlanProvider{plan: GenerationPlan{Loads: loads}}, ObservationPolicy{ProgramExecution: ProgramPhases}, nil),
			); err != nil {
				t.Fatalf("RunPipeline(grouped CPU shard release): %v", err)
			}
			if !overlapped.Load() {
				t.Fatal("sibling C starved on GOMAXPROCS=2: grouped ElasticCheckers=false load held unused 2nd CPU shard")
			}
		})

		// Part B: Non-reclaimable [A(320, Checkers:1), B(320, Checkers:1)] with ElasticCheckers: false
		// and undersized CheckerCount: 1 vs sibling C(240) on 4 GiB (memBudget=1200):
		// actual resident weight = 150 + 640 + 80 = 870; 870 + 390 = 1,260 > 1,200 -> must NOT overlap.
		t.Run("reconciles-undersized-non-reclaimable-hint", func(t *testing.T) {
			prev := runtime.GOMAXPROCS(4)
			t.Cleanup(func() { runtime.GOMAXPROCS(prev) })
			progA, ta := makeNonReclaimableOneChecker("/grp-undersized-a", 320)
			progB, tb := makeNonReclaimableOneChecker("/grp-undersized-b", 320)
			progC, tc := makeNonReclaimableOneChecker("/grp-undersized-c", 240)

			rendezvous := make(chan struct{})
			var overlap atomic.Bool
			ruleFor := func(sf *ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name:             "test/grp-undersized",
					RequiresTypeInfo: true,
					Run: func(rule.RuleContext) rule.RuleListeners {
						switch sf.FileName().AsString() {
						case tb[0]:
							select {
							case <-rendezvous:
								overlap.Store(true)
							case <-time.After(150 * time.Millisecond):
							}
						case tc[0]:
							select {
							case rendezvous <- struct{}{}:
							case <-time.After(150 * time.Millisecond):
							}
						}
						return nil
					},
				}}
			}
			loads := []GenerationLoad{
				{
					TargetCount:     2,
					RootFileCount:   640,
					CheckerCount:    1, // undersized hint for 2 non-reclaimable Programs
					ElasticCheckers: false,
					Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
						return Generation{Native: NativeGeneration{
							Programs:         []*program.Program{progA, progB},
							TargetsByProgram: [][]string{ta, tb},
							Cwd:              "/",
							RulesForFile:     ruleFor,
						}}, nil, nil
					},
				},
				{
					TargetCount:     1,
					RootFileCount:   240,
					CheckerCount:    1,
					ElasticCheckers: false,
					Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
						return Generation{Native: NativeGeneration{
							Programs:         []*program.Program{progC},
							TargetsByProgram: [][]string{tc},
							Cwd:              "/grp-undersized-c",
							RulesForFile:     ruleFor,
						}}, nil, nil
					},
				},
			}
			if _, err := RunPipeline(
				t.Context(),
				NewLintRequest(pipelinePlanProvider{plan: GenerationPlan{Loads: loads}}, ObservationPolicy{ProgramExecution: ProgramPhases}, nil),
			); err != nil {
				t.Fatalf("RunPipeline(grouped undersized non-reclaimable): %v", err)
			}
			if overlap.Load() {
				t.Fatal("sibling C overlapped non-reclaimable grouped load with undersized CheckerCount hint (1,260 > 1,200)")
			}
		})

		// Part C: Non-reclaimable grouped load with omitted CheckerCount: 0 must still
		// classify as typed and charge resident checker weight (870 + 390 = 1,260 > 1,200).
		t.Run("reconciles-zero-checker-hint-on-typed-non-reclaimable-group", func(t *testing.T) {
			prev := runtime.GOMAXPROCS(4)
			t.Cleanup(func() { runtime.GOMAXPROCS(prev) })
			progA, ta := makeNonReclaimableOneChecker("/grp-zero-a", 320)
			progB, tb := makeNonReclaimableOneChecker("/grp-zero-b", 320)
			progC, tc := makeNonReclaimableOneChecker("/grp-zero-c", 240)

			rendezvous := make(chan struct{})
			var overlap atomic.Bool
			ruleFor := func(sf *ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name:             "test/grp-zero-hint",
					RequiresTypeInfo: true,
					Run: func(rule.RuleContext) rule.RuleListeners {
						switch sf.FileName().AsString() {
						case tb[0]:
							select {
							case <-rendezvous:
								overlap.Store(true)
							case <-time.After(150 * time.Millisecond):
							}
						case tc[0]:
							select {
							case rendezvous <- struct{}{}:
							case <-time.After(150 * time.Millisecond):
							}
						}
						return nil
					},
				}}
			}
			loads := []GenerationLoad{
				{
					TargetCount:     2,
					RootFileCount:   640,
					CheckerCount:    0, // omitted hint on typed non-reclaimable group
					ElasticCheckers: false,
					Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
						return Generation{Native: NativeGeneration{
							Programs:         []*program.Program{progA, progB},
							TargetsByProgram: [][]string{ta, tb},
							Cwd:              "/",
							RulesForFile:     ruleFor,
						}}, nil, nil
					},
				},
				{
					TargetCount:     1,
					RootFileCount:   240,
					CheckerCount:    1,
					ElasticCheckers: false,
					Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
						return Generation{Native: NativeGeneration{
							Programs:         []*program.Program{progC},
							TargetsByProgram: [][]string{tc},
							Cwd:              "/grp-zero-c",
							RulesForFile:     ruleFor,
						}}, nil, nil
					},
				},
			}
			if _, err := RunPipeline(
				t.Context(),
				NewLintRequest(pipelinePlanProvider{plan: GenerationPlan{Loads: loads}}, ObservationPolicy{ProgramExecution: ProgramPhases}, nil),
			); err != nil {
				t.Fatalf("RunPipeline(grouped zero hint): %v", err)
			}
			if overlap.Load() {
				t.Fatal("sibling C overlapped non-reclaimable grouped load with CheckerCount=0 (1,260 > 1,200)")
			}
		})
	})

	t.Run("unbound-grouped-load-releases-unused-cpu-shards-and-atomic-build-finish", func(t *testing.T) {
		// Part A: Unbound multi-Program grouped load (CheckerCount=0, TargetCount=512 ->
		// pre-Acquire estimates=4 == GOMAXPROCS) runs serially on 1 core and must release
		// the 3 unused CPU shards so sibling C runs concurrently.
		prev := runtime.GOMAXPROCS(4)
		t.Cleanup(func() { runtime.GOMAXPROCS(prev) })
		prevLimit := hostMemoryLimit
		hostMemoryLimit = func() sysmem.MemoryLimit { return sysmem.MemoryLimit{Bytes: 8 * gib, Known: true} }
		t.Cleanup(func() { hostMemoryLimit = prevLimit })

		makeUnbound := func(dir string, fileCount int) (*program.Program, []string) {
			overlay := make(map[string]string, fileCount)
			names := make([]string, 0, fileCount)
			for i := range fileCount {
				name := tspath.ResolvePath(dir, fmt.Sprintf("u%03d.ts", i))
				names = append(names, name)
				overlay[name] = fmt.Sprintf("export const u%d = %d;\n", i, i)
			}
			fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), overlay)
			host := hostfs.CreateCompilerHost(dir, fsys)
			cfg := testLinterParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue}, names, host)
			raw, err := hostfs.CreateProgramFromParsedConfigLenient(false, cfg, host)
			if err != nil {
				t.Fatalf("create unbound %s: %v", dir, err)
			}
			return program.NewSourceOnlyFromCompiler(raw), names
		}
		u1, tu1 := makeUnbound("/unbound-grp-1", 256)
		u2, tu2 := makeUnbound("/unbound-grp-2", 256)
		progC, tc := reviewOneTargetProgram(t, "/unbound-grp-c", 100)

		rendezvous := make(chan struct{})
		var overlapped atomic.Bool
		loads := []GenerationLoad{
			{
				TargetCount:     512,
				RootFileCount:   512,
				CheckerCount:    0,
				ElasticCheckers: false,
				Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					return Generation{Native: NativeGeneration{
						Programs:         []*program.Program{u1, u2},
						TargetsByProgram: [][]string{tu1, tu2},
						Cwd:              "/",
						RulesForFile: func(sf *ast.SourceFile) []rule.ConfiguredRule {
							return []rule.ConfiguredRule{{
								Name: "test/unbound-grp",
								Run: func(rule.RuleContext) rule.RuleListeners {
									if sf.FileName().AsString() == tu1[0] {
										select {
										case <-rendezvous:
											overlapped.Store(true)
										case <-time.After(300 * time.Millisecond):
										}
									}
									return nil
								},
							}}
						},
					}}, nil, nil
				},
			},
			{
				TargetCount:     1,
				RootFileCount:   100,
				CheckerCount:    1,
				ElasticCheckers: false,
				Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					return Generation{Native: NativeGeneration{
						Programs:         []*program.Program{progC},
						TargetsByProgram: [][]string{tc},
						Cwd:              "/unbound-grp-c",
						RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
							return []rule.ConfiguredRule{{
								Name: "test/unbound-sib",
								Run: func(rule.RuleContext) rule.RuleListeners {
									select {
									case rendezvous <- struct{}{}:
									case <-time.After(300 * time.Millisecond):
									}
									return nil
								},
							}}
						},
					}}, nil, nil
				},
			},
		}
		if _, err := RunPipeline(
			t.Context(),
			NewLintRequest(pipelinePlanProvider{plan: GenerationPlan{Loads: loads}}, ObservationPolicy{ProgramExecution: ProgramPhases}, nil),
		); err != nil {
			t.Fatalf("RunPipeline(unbound grouped): %v", err)
		}
		if !overlapped.Load() {
			t.Fatal("sibling C starved while unbound multi-Program grouped load ran serially on 1 shard")
		}

		// Part B: Atomic finishBuildWithASTsAndDetails commits actualWeight (1070)
		// and releases shards (2 -> 1) under a single lock so a 650-unit waiting
		// sibling can never observe stale pre-Acquire weight (300) with freed shards.
		adm := newProgramAdmission(2, 2, 1200)
		r0 := adm.reserveTaskLocked(2, 2, 300, false)
		r0.finishBuildWithASTsAndDetails(1070, 80, 0, 0, 0, 1, nil)
		adm.mu.Lock()
		canFitSib := adm.canFitLocked(1, 650, false, false)
		shards := adm.shards
		mem := adm.memUsedLocked()
		adm.mu.Unlock()
		if canFitSib || shards != 1 || mem != 1070 {
			t.Fatalf("after atomic build finish: canFitSib=%v shards=%d mem=%d, want false/1/1070",
				canFitSib, shards, mem)
		}
		r0.close()
	})

	t.Run("grouped-static-fallback-program-gc-collectible", func(t *testing.T) {
		prev := runtime.GOMAXPROCS(4)
		t.Cleanup(func() { runtime.GOMAXPROCS(prev) })
		prevLimit := hostMemoryLimit
		hostMemoryLimit = func() sysmem.MemoryLimit { return sysmem.MemoryLimit{Bytes: 8 * gib, Known: true} }
		t.Cleanup(func() { hostMemoryLimit = prevLimit })

		var weakP0 weak.Pointer[program.Program]
		var weakChk0 weak.Pointer[checker.Checker]
		var p0Checked atomic.Bool
		var p0CollectedDuringP1 atomic.Bool
		var p0InitMu sync.Mutex
		var p0ToTrigger *program.Program
		var p0TriggerFile string

		makeElastic64 := func(dir string) (*program.Program, []string) {
			overlay := make(map[string]string, 64)
			names := make([]string, 0, 64)
			for i := range 64 {
				name := tspath.ResolvePath(dir, fmt.Sprintf("m%03d.ts", i))
				names = append(names, name)
				overlay[name] = fmt.Sprintf("export const m%d: number = %d;\n", i, i)
			}
			fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), overlay)
			host := hostfs.CreateCompilerHost(dir, fsys)
			cfg := testLinterParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue}, names, host)
			raw, err := hostfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
				false, cfg, host, false, program.NewReclaimableCheckerPoolFactory(len(names), names),
			)
			if err != nil {
				t.Fatalf("create %s: %v", dir, err)
			}
			return program.NewFromCompiler(raw), names
		}

		loads := []GenerationLoad{
			{
				TargetCount:     66,
				RootFileCount:   192,
				CheckerCount:    4,
				ElasticCheckers: true,
				Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					pTrig, fTrig := reviewOneTargetProgram(t, "/gc-fb-trig", 16)
					p0, f0 := makeElastic64("/gc-fb-p0")
					p1, f1 := reviewOneTargetProgram(t, "/gc-fb-p1", 16)
					p0InitMu.Lock()
					p0ToTrigger = p0
					p0TriggerFile = f0[0]
					p0InitMu.Unlock()
					return Generation{Native: NativeGeneration{
						Programs:         []*program.Program{pTrig, p0, p1},
						TargetsByProgram: [][]string{fTrig, f0, f1},
						Cwd:              "/",
						RulesForFile: func(sf *ast.SourceFile) []rule.ConfiguredRule {
							return []rule.ConfiguredRule{{
								Name:             "test/gc-fb",
								RequiresTypeInfo: true,
								Run: func(rc rule.RuleContext) rule.RuleListeners {
									switch sf.FileName().AsString() {
									case fTrig[0]:
										// Statically initialize p0 into a 4-checker static pool AFTER prepare,
										// then drop our reference so p0 falls back in acquireGroupedStaticFallback.
										p0InitMu.Lock()
										targetP0 := p0ToTrigger
										targetFile := p0TriggerFile
										p0ToTrigger = nil
										p0InitMu.Unlock()
										if targetP0 != nil {
											_, rel := targetP0.TypeCheckerForFile(context.Background(), targetP0.GetSourceFile(targetFile))
											rel()
										}
									case f0[0]:
										weakP0 = weak.Make(program.FromContext(&rc))
										weakChk0 = weak.Make(rc.TypeChecker)
										p0Checked.Store(true)
									case f1[0]:
										runtime.GC()
										runtime.GC()
										if weakP0.Value() == nil && weakChk0.Value() == nil {
											p0CollectedDuringP1.Store(true)
										}
									}
									return nil
								},
							}}
						},
					}}, nil, nil
				},
			},
			{
				TargetCount:     1,
				RootFileCount:   16,
				CheckerCount:    1,
				ElasticCheckers: false,
				Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					pSib, fSib := reviewOneTargetProgram(t, "/gc-fb-sib", 16)
					return Generation{Native: NativeGeneration{
						Programs:         []*program.Program{pSib},
						TargetsByProgram: [][]string{fSib},
						Cwd:              "/gc-fb-sib",
						RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
							return []rule.ConfiguredRule{{
								Name: "test/gc-fb-sib",
								Run:  func(rule.RuleContext) rule.RuleListeners { return nil },
							}}
						},
					}}, nil, nil
				},
			},
		}
		if _, err := RunPipeline(
			t.Context(),
			NewLintRequest(pipelinePlanProvider{plan: GenerationPlan{Loads: loads}}, ObservationPolicy{ProgramExecution: ProgramPhases}, nil),
		); err != nil {
			t.Fatalf("RunPipeline(gc fallback): %v", err)
		}
		if !p0Checked.Load() {
			t.Fatal("p0 did not execute fallback lint")
		}
		if !p0CollectedDuringP1.Load() {
			t.Fatal("fallback-charged Program p0 or its static checker remained reachable while p1 ran")
		}
	})
}

func reviewSharedPoolFixture(t *testing.T, root string) (*program.Program, *program.Program, []string) {
	t.Helper()
	var names []string
	ov := map[string]string{}
	write := func(name, content string) {
		p := tspath.ResolvePath(root, name)
		ov[p] = content
		names = append(names, p)
	}
	fill := func(n int) string {
		var v strings.Builder
		for j := range n {
			fmt.Fprintf(&v, "export const v%02d = %d;\n", j, j)
		}
		return v.String()
	}
	for i := range 9 {
		write(fmt.Sprintf("%02d.ts", i), fill(40))
	}
	write("a.ts", "import { f } from './b';\n// eslint-disable-next-line @typescript-eslint/no-unsafe-call\nf();\n"+fill(100))
	write("b.ts", "/* eslint-disable @typescript-eslint/no-unsafe-assignment */\n// eslint-disable-next-line @typescript-eslint/no-unsafe-call\nexport const f = (x = g()) => x;\nconst g = (x = f()) => x;\nf();\n")
	for i := range 9 {
		write(fmt.Sprintf("f%d.ts", i), fill(40))
	}
	write("plugin.ts", "export const pluginTarget = 1;\n")
	host := hostfs.CreateCompilerHost(root, hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), ov))
	opts := &core.CompilerOptions{Strict: core.TSTrue, NoImplicitAny: core.TSFalse, SkipLibCheck: core.TSTrue, Target: core.ScriptTargetES2022}

	cfg := testLinterParsedCommandLine(opts, names, host)
	cp, err := hostfs.CreateProgramFromParsedConfigLenientWithCheckerPool(false, cfg, host, false, program.NewReclaimableCheckerPoolFactory(len(names), names))
	if err != nil {
		t.Fatal(err)
	}
	return program.NewFromCompiler(cp), program.NewFromCompiler(cp), names
}

func TestReviewFacadesSharingOnePool(t *testing.T) {
	pinStandardTestMemoryBudget(t)
	prev := runtime.GOMAXPROCS(0)
	defer runtime.GOMAXPROCS(prev)
	for _, cores := range []int{1, 4} {
		t.Run(fmt.Sprintf("workers=%d", cores), func(t *testing.T) {
			runtime.GOMAXPROCS(cores)
			run := func(samePointer, grouped bool) []string {
				a, b, names := reviewSharedPoolFixture(t, "/shared-pool")
				if samePointer {
					b = a
				}
				c, tc := reviewOneTargetProgram(t, "/other", 1)
				var mu sync.Mutex
				seen := map[string]*checker.Checker{}
				var rules []rule.ConfiguredRule
				for _, r := range []rule.Rule{no_unsafe_assignment.NoUnsafeAssignmentRule, no_unsafe_call.NoUnsafeCallRule} {
					rules = append(rules, rule.ConfiguredRule{Name: r.Name, Severity: rule.SeverityError, RequiresTypeInfo: true, Run: func(ctx rule.RuleContext) rule.RuleListeners {
						mu.Lock()
						seen[ctx.SourceFile.FileName().AsString()] = ctx.TypeChecker
						mu.Unlock()
						return r.Run(ctx, nil)
					}})
				}

				pluginRule := rule.ConfiguredRule{Name: "plugin/check", Severity: rule.SeverityError, RequiresTypeInfo: true, IsEslintPluginRule: true}
				forFile := func(sf *ast.SourceFile) []rule.ConfiguredRule {
					switch sf.FileName().AsString() {
					case names[20]:
						return []rule.ConfiguredRule{rules[0], rules[1], pluginRule}
					default:
						return rules
					}
				}
				load := func(ps []*program.Program, files [][]string, n, checkers int) GenerationLoad {
					return GenerationLoad{TargetCount: n, RootFileCount: n, CheckerCount: checkers, ElasticCheckers: true,
						Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
							return Generation{Native: NativeGeneration{Programs: ps, TargetsByProgram: files, Cwd: "/", RulesForFile: forFile},
								Target: TargetProjection{ReadText: func(_ string, s ast.SourceFileLike) (string, error) { return s.Text(), nil }},
								Plugin: &PluginGeneration{ConfigForFile: func(string) EslintPluginFileConfig { return EslintPluginFileConfig{TypeServices: true} }}}, nil, nil
						}}
				}
				loads := []GenerationLoad{load([]*program.Program{a, b, c}, [][]string{names[:20], names[20:], tc}, 22, 3)}
				if grouped {
					loads = []GenerationLoad{load([]*program.Program{a, b}, [][]string{names[:20], names[20:]}, 21, 2), load([]*program.Program{c}, [][]string{tc}, 1, 1)}
				}
				var dispatched atomic.Int32
				disp := EslintPluginDispatchFunc(func(_ context.Context, req EslintPluginLintRequest) (*EslintPluginLintResult, error) {
					results := make([]EslintPluginFileResult, len(req.Files))
					for i, f := range req.Files {
						if f.TypeServices == nil || f.TypeServices.SyntaxOnly {
							t.Error("expected typed plugin")
						}
						results[i].FilePath = f.Path
						dispatched.Add(1)
					}
					return &EslintPluginLintResult{Results: results}, nil
				})
				res, err := RunPipeline(t.Context(), NewLintRequest(pipelinePlanProvider{plan: GenerationPlan{Loads: loads}},
					ObservationPolicy{ProgramExecution: ProgramPhases, Plugin: PluginAfterNativeJoined}, disp))
				if err != nil {
					t.Fatal(err)
				}
				if dispatched.Load() != 1 || res.Observation.Native.Lint.LintedFileCount != 22 || seen[names[9]] == nil || seen[names[10]] == nil {
					t.Fatalf("missing targets or plugin dispatch")
				}
				got := sortedDiagnosticKeys(res.Observation.Native.Diagnostics)
				t.Logf("sameFacade=%v grouped=%v sharedChecker=%v elastic=%v diagnostics=%v", samePointer, grouped, seen[names[9]] == seen[names[10]], a.CanRunElasticNativeLint(), got)
				for _, d := range res.Observation.Native.Diagnostics {
					t.Logf("%s:%d %s", d.FilePath, strings.Count(a.GetSourceFile(d.FilePath).Text()[:d.Range.Pos()], "\n")+1, d.RuleName)
				}
				return got
			}
			same := run(true, true)
			split := run(false, true)
			if !slices.Equal(same, split) {
				t.Error("wrapping the same compiler twice changed native diagnostics")
			}
			if cores == 1 {
				together := run(false, false)
				if !slices.Equal(together, split) {
					t.Error("repacking the same targets with one shared compiler changed native diagnostics")
				}
			}
		})
	}
}

func TestReviewRetainedCheckerAfterPrepare(t *testing.T) {
	prev := runtime.GOMAXPROCS(2)
	defer runtime.GOMAXPROCS(prev)
	prevLimit := hostMemoryLimit
	hostMemoryLimit = func() sysmem.MemoryLimit { return sysmem.MemoryLimit{Bytes: 4 * gib, Known: true} }
	defer func() { hostMemoryLimit = prevLimit }()
	budget, _ := effectiveSchedulingLimits(2)
	for _, late := range []bool{false, true} {
		t.Run(fmt.Sprintf("populateAfterPrepare=%t", late), func(t *testing.T) {
			a, ta := reviewOneTargetProgram(t, "/late/a", 420)
			c, tc := reviewOneTargetProgram(t, "/late/c", 450)
			// A previous multi-partition observation left the elastic primary slot empty.
			if !a.RunElasticNativeLint(t.Context(), a.FirstPartySourceFiles(), program.ElasticNativeLintOptions{MaxCheckers: 1},
				func() func(int, *checker.Checker) { return func(int, *checker.Checker) {} }) || !a.CanRunElasticNativeLint() || a.HasRetainedPrimaryChecker() {
				t.Fatal("expected empty elastic primary slot")
			}
			sf := a.GetSourceFile(ta[0])
			session, err := typeservice.New(t.Context(), a, []*ast.SourceFile{sf})
			if err != nil {
				t.Fatal(err)
			}
			defer session.Close()
			binding, err := session.BindTarget(sf)
			if err != nil {
				t.Fatal(err)
			}
			if a.HasRetainedPrimaryChecker() {
				t.Fatal("unexpected checker before the first query")
			}
			var anchor *checker.Checker
			populate := func() {
				if _, err := session.Query(t.Context(), typeservice.Query{Scope: binding.Scope, Request: &typeservice.CheckerRequest{Op: "void"}}); err != nil {
					t.Error(err)
				}
				if !a.HasRetainedPrimaryChecker() {
					t.Error("query should populate the checker")
				}
				chk, done := a.TypeCheckerForFileExclusive(t.Context(), sf)
				anchor = chk
				done()
				if !a.CanRunElasticNativeLint() || !a.HasRetainedPrimaryChecker() {
					t.Error("expected a retained primary")
				}
			}
			if !late {
				populate()
			}
			rendezvous := make(chan struct{})
			var overlap, distinct atomic.Bool
			ruleFor := func(sf *ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{Name: "test/late-anchor", RequiresTypeInfo: true, Run: func(ctx rule.RuleContext) rule.RuleListeners {
					if ctx.TypeChecker == nil {
						t.Error("missing native checker")
					}
					if sf.FileName().AsString() == ta[0] {
						distinct.Store(anchor != nil && ctx.TypeChecker != anchor)
						select {
						case <-rendezvous:
							overlap.Store(true)
						case <-time.After(400 * time.Millisecond):
						}
					} else {
						select {
						case rendezvous <- struct{}{}:
						case <-time.After(400 * time.Millisecond):
						}
					}
					return nil
				}}}
			}
			makeLoad := func(p *program.Program, targets []string, n int, elastic bool) GenerationLoad {
				return GenerationLoad{RootFileCount: n, TargetCount: 1, CheckerCount: 1, ElasticCheckers: elastic,
					Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
						// Syntax gating prepares A, then C, before scheduling either task.
						if late && p == c {
							populate()
						}
						return Generation{Native: NativeGeneration{Programs: []*program.Program{p}, TargetsByProgram: [][]string{targets}, Cwd: "/late", RulesForFile: ruleFor},
							Target: TargetProjection{ReadText: func(_ string, s ast.SourceFileLike) (string, error) { return s.Text(), nil }}}, func() {}, nil
					}}
			}
			loads := []GenerationLoad{makeLoad(a, ta, 420, true), makeLoad(c, tc, 450, false)}
			res, err := RunPipeline(t.Context(), NewAutofixRequest(pipelinePlanProvider{plan: GenerationPlan{Loads: loads}},
				ObservationPolicy{ProgramExecution: ProgramPhases, Plugin: PluginAfterNativeJoined, Demand: ArtifactDemand{Native: rule.EditDemandAutofix}},
				AutofixPolicy{StopOnTargetSyntaxErrors: true}, nil))
			if err != nil {
				t.Fatal(err)
			}
			chk, done := a.TypeCheckerForFileExclusive(t.Context(), a.GetSourceFile(ta[0]))
			done()
			if res.Observation.Native.Lint.LintedFileCount != 2 || !distinct.Load() || chk != anchor {
				t.Fatal("expected a retained primary plus a distinct native checker and both targets")
			}
			total := estimateProgramMemoryWeight(true, 420, 1, 2) + estimateProgramMemoryWeight(true, 450, 1, 1)
			t.Logf("overlap=%v combined weight if concurrent=%d budget=%d", overlap.Load(), total, budget)
			if overlap.Load() && total > budget {
				t.Error("the new retained checker bypassed admission")
			}
		})
	}
}

func TestReviewLeasedZeroTargetChecker(t *testing.T) {
	prev := runtime.GOMAXPROCS(4)
	defer runtime.GOMAXPROCS(prev)
	prevLimit := hostMemoryLimit
	hostMemoryLimit = func() sysmem.MemoryLimit { return sysmem.MemoryLimit{Bytes: 4 * gib, Known: true} }
	defer func() { hostMemoryLimit = prevLimit }()
	budget, _ := effectiveSchedulingLimits(4)
	for _, mode := range []string{"active-static", "empty-static", "empty-elastic"} {
		t.Run(mode, func(t *testing.T) {
			a, ta := reviewOneTargetProgram(t, "/zero/a", 320)
			b, tb := reviewOneTargetProgram(t, "/zero/b", 320)
			c, tc := reviewOneTargetProgram(t, "/zero/c", 240)
			sfB := b.GetSourceFile(tb[0])
			var previous weak.Pointer[checker.Checker]
			if mode == "empty-elastic" {
				if !b.RunElasticNativeLint(t.Context(), []*ast.SourceFile{sfB}, program.ElasticNativeLintOptions{MaxCheckers: 1}, func() func(int, *checker.Checker) {
					return func(_ int, chk *checker.Checker) { previous = weak.Make(chk) }
				}) || !b.HasRetainedPrimaryChecker() {
					t.Fatal("expected a populated elastic slot")
				}
			} else {
				chk, done := b.TypeCheckerForFileExclusive(t.Context(), sfB)
				previous = weak.Make(chk)
				done()
				if b.CanRunElasticNativeLint() {
					t.Fatal("expected an initialized static pool")
				}
			}
			if mode != "active-static" {
				tb = nil
			}
			var overlap, stillLive atomic.Bool
			rendezvous := make(chan struct{})
			ruleFor := func(sf *ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{Name: "test/zero-target", RequiresTypeInfo: true, Run: func(ctx rule.RuleContext) rule.RuleListeners {
					if ctx.TypeChecker == nil {
						t.Error("missing native checker")
					}
					switch sf.FileName().AsString() {
					case ta[0]:
						runtime.GC()
						stillLive.Store(previous.Value() != nil)
						select {
						case <-rendezvous:
							overlap.Store(true)
						case <-time.After(400 * time.Millisecond):
						}
					case tc[0]:
						select {
						case rendezvous <- struct{}{}:
						case <-time.After(400 * time.Millisecond):
						}
					}
					return nil
				}}}
			}
			loads := []GenerationLoad{
				{TargetCount: len(ta) + len(tb), RootFileCount: 640, CheckerCount: 2, ElasticCheckers: true, Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					return Generation{Native: NativeGeneration{Programs: []*program.Program{a, b}, TargetsByProgram: [][]string{ta, tb}, Cwd: "/zero", RulesForFile: ruleFor}},
						func() { runtime.KeepAlive(b) }, nil
				}},
				{TargetCount: 1, RootFileCount: 240, CheckerCount: 1, Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					return Generation{Native: NativeGeneration{Programs: []*program.Program{c}, TargetsByProgram: [][]string{tc}, Cwd: "/zero", RulesForFile: ruleFor}}, nil, nil
				}},
			}
			res, err := RunPipeline(t.Context(), NewLintRequest(pipelinePlanProvider{plan: GenerationPlan{Loads: loads}}, ObservationPolicy{ProgramExecution: ProgramPhases}, nil))
			if err != nil {
				t.Fatal(err)
			}
			if got := int(res.Observation.Native.Lint.LintedFileCount); got != 2+len(tb) {
				t.Fatalf("unexpected linted target count %d", got)
			}
			weight := estimateProgramMemoryWeight(true, 640, len(ta)+len(tb), 2) + estimateProgramMemoryWeight(true, 240, 1, 1)
			t.Logf("B targets=%d B checker resident=%v A and C overlap=%v combined weight if concurrent=%d budget=%d", len(tb), stillLive.Load(), overlap.Load(), weight, budget)
			if !stillLive.Load() {
				t.Fatal("owner did not retain the checker")
			}
			if overlap.Load() && weight > budget {
				t.Error("resident checker was omitted when its Program had no selected target")
			}
		})
	}
}

// Companion regression test: verify empty uninitialized zero-target Programs stay
// free (allowing sibling overlap within budget), while populated non-reclaimable
// zero-target Programs are charged for their resident checker slots.
func TestReviewZeroTargetEmptyAndNonReclaimableCheckers(t *testing.T) {
	prev := runtime.GOMAXPROCS(4)
	defer runtime.GOMAXPROCS(prev)
	prevLimit := hostMemoryLimit
	hostMemoryLimit = func() sysmem.MemoryLimit { return sysmem.MemoryLimit{Bytes: 4 * gib, Known: true} }
	defer func() { hostMemoryLimit = prevLimit }()

	t.Run("uninitialized-zero-target-remains-free", func(t *testing.T) {
		a, ta := reviewOneTargetProgram(t, "/zero-free/a", 320)
		b, _ := reviewOneTargetProgram(t, "/zero-free/b", 320) // uninitialized (PopulatedCheckerCount == 0)
		c, tc := reviewOneTargetProgram(t, "/zero-free/c", 240)
		if b.PopulatedCheckerCount() != 0 {
			t.Fatalf("expected uninitialized B to report 0 populated checkers, got %d", b.PopulatedCheckerCount())
		}
		var overlapped atomic.Bool
		rendezvous := make(chan struct{})
		ruleFor := func(sf *ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{Name: "test/zero-free", RequiresTypeInfo: true, Run: func(rule.RuleContext) rule.RuleListeners {
				switch sf.FileName().AsString() {
				case ta[0]:
					select {
					case <-rendezvous:
						overlapped.Store(true)
					case <-time.After(300 * time.Millisecond):
					}
				case tc[0]:
					select {
					case rendezvous <- struct{}{}:
					case <-time.After(300 * time.Millisecond):
					}
				}
				return nil
			}}}
		}
		loads := []GenerationLoad{
			{TargetCount: 1, RootFileCount: 640, CheckerCount: 1, ElasticCheckers: true, Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
				return Generation{Native: NativeGeneration{Programs: []*program.Program{a, b}, TargetsByProgram: [][]string{ta, nil}, Cwd: "/zero-free", RulesForFile: ruleFor}},
					func() { runtime.KeepAlive(b) }, nil
			}},
			{TargetCount: 1, RootFileCount: 240, CheckerCount: 1, Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
				return Generation{Native: NativeGeneration{Programs: []*program.Program{c}, TargetsByProgram: [][]string{tc}, Cwd: "/zero-free", RulesForFile: ruleFor}}, nil, nil
			}},
		}
		if _, err := RunPipeline(t.Context(), NewLintRequest(pipelinePlanProvider{plan: GenerationPlan{Loads: loads}}, ObservationPolicy{ProgramExecution: ProgramPhases}, nil)); err != nil {
			t.Fatal(err)
		}
		if !overlapped.Load() {
			t.Fatal("empty uninitialized zero-target B was overcharged and blocked sibling C (1,180 <= 1,200)")
		}
	})

	t.Run("non-reclaimable-populated-zero-target-is-charged", func(t *testing.T) {
		a, ta := reviewOneTargetProgram(t, "/zero-nr/a", 320)
		c, tc := reviewOneTargetProgram(t, "/zero-nr/c", 240)
		// Build a non-reclaimable 1-checker Program B and populate its pool.
		ov := make(map[string]string, 320)
		names := make([]string, 0, 320)
		for i := range 320 {
			p := tspath.ResolvePath("/zero-nr/b", fmt.Sprintf("f%03d.ts", i))
			names = append(names, p)
			ov[p] = fmt.Sprintf("export const v%d: number = %d;\n", i, i)
		}
		host := hostfs.CreateCompilerHost("/zero-nr/b", hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), ov))
		one := 1
		cfg := testLinterParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue, Checkers: &one}, names, host)
		rawB, err := hostfs.CreateProgramFromParsedConfigLenient(false, cfg, host)
		if err != nil {
			t.Fatal(err)
		}
		b := program.NewFromCompiler(rawB)
		if b.PopulatedCheckerCount() != 0 {
			t.Fatalf("unqueried non-reclaimable B populated=%d, want 0", b.PopulatedCheckerCount())
		}
		_, rel := b.TypeCheckerForFileExclusive(t.Context(), b.GetSourceFile(names[0]))
		rel()
		if b.PopulatedCheckerCount() != 1 {
			t.Fatalf("queried non-reclaimable B populated=%d, want 1", b.PopulatedCheckerCount())
		}
		var overlap atomic.Bool
		rendezvous := make(chan struct{})
		ruleFor := func(sf *ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{Name: "test/zero-nr", RequiresTypeInfo: true, Run: func(rule.RuleContext) rule.RuleListeners {
				switch sf.FileName().AsString() {
				case ta[0]:
					select {
					case <-rendezvous:
						overlap.Store(true)
					case <-time.After(250 * time.Millisecond):
					}
				case tc[0]:
					select {
					case rendezvous <- struct{}{}:
					case <-time.After(250 * time.Millisecond):
					}
				}
				return nil
			}}}
		}
		loads := []GenerationLoad{
			{TargetCount: 1, RootFileCount: 640, CheckerCount: 2, ElasticCheckers: true, Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
				return Generation{Native: NativeGeneration{Programs: []*program.Program{a, b}, TargetsByProgram: [][]string{ta, nil}, Cwd: "/zero-nr", RulesForFile: ruleFor}},
					func() { runtime.KeepAlive(b) }, nil
			}},
			{TargetCount: 1, RootFileCount: 240, CheckerCount: 1, Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
				return Generation{Native: NativeGeneration{Programs: []*program.Program{c}, TargetsByProgram: [][]string{tc}, Cwd: "/zero-nr", RulesForFile: ruleFor}}, nil, nil
			}},
		}
		if _, err := RunPipeline(t.Context(), NewLintRequest(pipelinePlanProvider{plan: GenerationPlan{Loads: loads}}, ObservationPolicy{ProgramExecution: ProgramPhases}, nil)); err != nil {
			t.Fatal(err)
		}
		if overlap.Load() {
			t.Fatal("populated non-reclaimable zero-target B was omitted from admission (1,260 > 1,200)")
		}
	})
}

type sharedLinterTestCheckerPool struct {
	mu   sync.Mutex
	tag  int
	pool compiler.CheckerPool
}

func (p *sharedLinterTestCheckerPool) GetChecker(ctx context.Context, file *ast.SourceFile) (*checker.Checker, func()) {
	p.mu.Lock()
	inner := p.pool
	p.mu.Unlock()
	if inner == nil {
		return nil, func() {}
	}
	return inner.GetChecker(ctx, file)
}

// Holistic regression suite covering:
//  1. acquireRetainedChecker rejecting ungated reservedElasticMem fast path under
//     over-budget thin-root expansion and runtime heap pressure.
//  2. RunPipeline(ctx) cancellation waking parked acquireRetainedChecker and
//     aborting RunElasticNativeLint without static fallback.
//  3. Opaque non-reclaimable zero-target Programs warmed directly on *compiler.Program
//     (with ReleaseFunc == nil) still being charged in grouped admission.
//  4. Shared custom CheckerPool across two distinct compiler.Programs preserving
//     both Programs' first-party AST counts in loadedWeightFiles.
//  5. Mixed [unbound(1000 files), typed(20 files)] keeping perExtraCheckerWeight
//     sized to the typed checker graph instead of unbound files.
//  6. Empty-Programs and unbound-only loads marked ElasticCheckers=true,
//     CheckerCount=4 not triggering phantom acquireStaticExecutionFull.
//  7. Cross-load shared-pool reconciliation under StopOnTargetSyntaxErrors=true
//     staying deterministic across load orders and GOMAXPROCS.
func TestReviewHolisticSchedulingInvariants(t *testing.T) {
	t.Run("acquireRetainedChecker-rejects-ungated-reserve-when-over-budget-or-heap-blocked", func(t *testing.T) {
		// 1a) Over-budget thin-root expansion: r0 holds 600 + 200 ungated reserve,
		// sibling r1 holds 400 -> memUsed=1200 > memBudget=1000.
		adm := newProgramAdmission(4, 2, 1000)
		r0 := adm.reserveTaskLocked(1, 4, 600, false)
		r1 := adm.reserveTaskLocked(1, 4, 400, false)
		r0.finishBuildWithASTsAndDetails(600, 0, 0, 200, 0, -1, nil)
		type res struct {
			rel func()
			ok  bool
		}
		done := make(chan res, 1)
		go func() {
			rel, ok := r0.acquireRetainedChecker(context.Background(), 200)
			done <- res{rel: rel, ok: ok}
		}()
		select {
		case got := <-done:
			t.Fatalf("acquireRetainedChecker bypassed over-budget gate via ungated reservedElasticMem: ok=%v", got.ok)
		case <-time.After(40 * time.Millisecond):
		}
		r1.close()
		select {
		case got := <-done:
			if !got.ok || got.rel == nil {
				t.Fatalf("acquireRetainedChecker did not grant after sibling closed: ok=%v rel=%v", got.ok, got.rel != nil)
			}
			got.rel()
		case <-time.After(2 * time.Second):
			t.Fatal("acquireRetainedChecker remained parked after sibling closed")
		}
		r0.close()
		adm.mu.Lock()
		finalMem := adm.memUsedLocked()
		adm.mu.Unlock()
		if finalMem != 0 {
			t.Fatalf("over-budget test final memUsed = %d, want 0", finalMem)
		}

		// 1b) Heap pressure blocks reserve fast path even when within memBudget.
		prevReader := readRuntimeHeap
		prevInterval := heapSampleInterval
		t.Cleanup(func() {
			readRuntimeHeap = prevReader
			heapSampleInterval = prevInterval
		})
		var liveBytes atomic.Uint64
		liveBytes.Store(8 * gib)
		readRuntimeHeap = func() runtimeHeapSnapshot {
			v := liveBytes.Load()
			return runtimeHeapSnapshot{liveBytes: v, inUseBytes: v, goMemLimit: 10 * gib, gcCycles: 1}
		}
		heapSampleInterval = 0
		admHeap := newProgramAdmission(4, 2, 2000)
		admHeap.heap.limit = sysmem.MemoryLimit{Bytes: 16 * gib, Known: true}
		h0 := admHeap.reserveTaskLocked(1, 4, 500, false)
		h1 := admHeap.reserveTaskLocked(1, 4, 500, false)
		h0.finishBuildWithASTsAndDetails(500, 0, 0, 200, 0, -1, nil)
		heapDone := make(chan res, 1)
		go func() {
			rel, ok := h0.acquireRetainedChecker(context.Background(), 200)
			heapDone <- res{rel: rel, ok: ok}
		}()
		select {
		case got := <-heapDone:
			t.Fatalf("acquireRetainedChecker bypassed heap soft-stop via reservedElasticMem: ok=%v", got.ok)
		case <-time.After(40 * time.Millisecond):
		}
		liveBytes.Store(3 * gib)
		select {
		case got := <-heapDone:
			if !got.ok || got.rel == nil {
				t.Fatalf("acquireRetainedChecker did not wake after heap recovered: ok=%v", got.ok)
			}
			got.rel()
		case <-time.After(2 * time.Second):
			t.Fatal("acquireRetainedChecker did not wake after heap recovered")
		}
		h0.close()
		h1.close()

		// 1c) Pre-charged retained memory STILL takes fast path immediately.
		admPre := newProgramAdmission(4, 2, 1000)
		p0 := admPre.reserveTaskLocked(1, 4, 800, false)
		p1 := admPre.reserveTaskLocked(1, 4, 400, false)
		p0.splitElasticStartupMem(0, 200)
		relPre, okPre := p0.acquireRetainedChecker(context.Background(), 200)
		if !okPre || relPre == nil {
			t.Fatalf("pre-charged retained checker should grant immediately: ok=%v", okPre)
		}
		relPre()
		p0.close()
		p1.close()
	})

	t.Run("run-pipeline-ctx-cancellation-wakes-parked-acquireRetainedChecker", func(t *testing.T) {
		prev := runtime.GOMAXPROCS(4)
		defer runtime.GOMAXPROCS(prev)
		prevLimit := hostMemoryLimit
		hostMemoryLimit = func() sysmem.MemoryLimit { return sysmem.MemoryLimit{Bytes: 4 * gib, Known: true} }
		defer func() { hostMemoryLimit = prevLimit }()

		// On 4 GiB / 4 cores (memBudget=1200):
		// Load 0: progA (350 files -> weight 500).
		// Load 1: [progG0 (100 files), progG1 (350 files)] -> groupedSerial weight =
		//   150 + 450 + 1*extraChecker(450) = 672 -> 500 + 672 = 1172 <= 1200.
		// While progG0 runs, it warms progG1's elastic primarySlot.checker AFTER
		// prepare. When groupedSerial advances to progG1, RunElasticNativeLint
		// invokes AcquireRetainedChecker(ctx) which needs +72 (1172+72=1244 > 1200)
		// and parks. Canceling RunPipeline's ctx must wake progG1 promptly and
		// abort without falling back to static sharding.
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var bRulesRan atomic.Int32
		makeReclaimable := func(root string, fileCount int, targetCount int) (*program.Program, []string) {
			t.Helper()
			ov := make(map[string]string, fileCount)
			names := make([]string, 0, fileCount)
			for i := range fileCount {
				p := tspath.ResolvePath(root, fmt.Sprintf("f%03d.ts", i))
				names = append(names, p)
				ov[p] = fmt.Sprintf("export const v%d: number = %d;\n", i, i)
			}
			host := hostfs.CreateCompilerHost(root, hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), ov))
			cfg := testLinterParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue}, names, host)
			raw, err := hostfs.CreateProgramFromParsedConfigLenientWithCheckerPool(false, cfg, host, false, program.NewReclaimableCheckerPoolFactory(targetCount, names[:targetCount]))
			if err != nil {
				t.Fatal(err)
			}
			return program.NewFromCompiler(raw), names[:targetCount]
		}
		progA, namesA := makeReclaimable("/holistic-cancel/a3", 350, 1)
		progG0, namesG0 := makeReclaimable("/holistic-cancel/g0b", 100, 1)
		progG1, namesG1 := makeReclaimable("/holistic-cancel/g1b", 350, 32)
		g0WarmedG1 := make(chan struct{})
		markWarmed := sync.OnceFunc(func() { close(g0WarmedG1) })
		aEntered2 := make(chan struct{})
		markA2 := sync.OnceFunc(func() { close(aEntered2) })
		cancelRule := func(sf *ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:             "test/cancel-retained",
				RequiresTypeInfo: true,
				Run: func(rule.RuleContext) rule.RuleListeners {
					switch sf.FileName().AsString() {
					case namesA[0]:
						markA2()
						<-ctx.Done()
					case namesG0[0]:
						<-aEntered2
						if !progG1.RunElasticNativeLint(context.Background(), []*ast.SourceFile{progG1.GetSourceFile(namesG1[0])}, program.ElasticNativeLintOptions{MaxCheckers: 1}, func() func(int, *checker.Checker) {
							return func(int, *checker.Checker) {}
						}) {
							t.Error("failed to warm progG1 after prepare")
						}
						markWarmed()
					default:
						bRulesRan.Add(1)
					}
					return nil
				},
			}}
		}
		cancelLoads := []GenerationLoad{
			{TargetCount: 1, RootFileCount: 350, CheckerCount: 1, ElasticCheckers: true, Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
				return Generation{Native: NativeGeneration{Programs: []*program.Program{progA}, TargetsByProgram: [][]string{namesA}, Cwd: "/holistic-cancel", RulesForFile: cancelRule}}, nil, nil
			}},
			{TargetCount: 33, RootFileCount: 450, CheckerCount: 1, ElasticCheckers: true, Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
				return Generation{Native: NativeGeneration{Programs: []*program.Program{progG0, progG1}, TargetsByProgram: [][]string{namesG0, namesG1}, Cwd: "/holistic-cancel", RulesForFile: cancelRule}}, nil, nil
			}},
		}
		errCh := make(chan error, 1)
		go func() {
			_, runErr := RunPipeline(ctx, NewLintRequest(pipelinePlanProvider{plan: GenerationPlan{Loads: cancelLoads}}, ObservationPolicy{ProgramExecution: ProgramPhases}, nil))
			errCh <- runErr
		}()
		select {
		case <-g0WarmedG1:
		case <-time.After(3 * time.Second):
			t.Fatal("progG0 did not warm progG1")
		}
		// Give progG1 a brief window to park inside acquireRetainedChecker, then cancel.
		time.Sleep(50 * time.Millisecond)
		if bRulesRan.Load() != 0 {
			t.Fatalf("progG1 bypassed acquireRetainedChecker while progA held 500 units (rules ran=%d)", bRulesRan.Load())
		}
		cancel()
		select {
		case runErr := <-errCh:
			if !errors.Is(runErr, context.Canceled) {
				t.Fatalf("RunPipeline error = %v, want context.Canceled", runErr)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("RunPipeline hung after ctx cancellation while parked in acquireRetainedChecker")
		}
		if bRulesRan.Load() != 0 {
			t.Fatalf("progG1 fell back to static execution after ctx cancellation (rules ran=%d)", bRulesRan.Load())
		}
	})

	t.Run("direct-raw-warmed-non-reclaimable-zero-target-charged-without-release", func(t *testing.T) {
		prev := runtime.GOMAXPROCS(4)
		defer runtime.GOMAXPROCS(prev)
		prevLimit := hostMemoryLimit
		hostMemoryLimit = func() sysmem.MemoryLimit { return sysmem.MemoryLimit{Bytes: 4 * gib, Known: true} }
		defer func() { hostMemoryLimit = prevLimit }()

		a, ta := reviewOneTargetProgram(t, "/holistic-raw-nr/a", 320)
		c, tc := reviewOneTargetProgram(t, "/holistic-raw-nr/c", 240)
		ov := make(map[string]string, 320)
		names := make([]string, 0, 320)
		for i := range 320 {
			p := tspath.ResolvePath("/holistic-raw-nr/b", fmt.Sprintf("f%03d.ts", i))
			names = append(names, p)
			ov[p] = fmt.Sprintf("export const v%d: number = %d;\n", i, i)
		}
		host := hostfs.CreateCompilerHost("/holistic-raw-nr/b", hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), ov))
		one := 1
		cfg := testLinterParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue, Checkers: &one}, names, host)
		rawB, err := hostfs.CreateProgramFromParsedConfigLenient(false, cfg, host)
		if err != nil {
			t.Fatal(err)
		}
		// Warm directly via *compiler.Program (bypassing program.Program) and pass
		// ReleaseFunc == nil.
		_, rawRel := rawB.GetTypeCheckerForFile(t.Context(), rawB.GetSourceFile(tspath.RootedFilePathFromAbsolute(names[0])))
		rawRel()
		b := program.NewFromCompiler(rawB)
		if b.PopulatedCheckerCount() != 0 {
			t.Fatalf("expected direct-raw warmed B to report PopulatedCheckerCount=0, got %d", b.PopulatedCheckerCount())
		}
		var overlap atomic.Bool
		rendezvous := make(chan struct{})
		ruleFor := func(sf *ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{Name: "test/raw-nr", RequiresTypeInfo: true, Run: func(rule.RuleContext) rule.RuleListeners {
				switch sf.FileName().AsString() {
				case ta[0]:
					select {
					case <-rendezvous:
						overlap.Store(true)
					case <-time.After(250 * time.Millisecond):
					}
				case tc[0]:
					select {
					case rendezvous <- struct{}{}:
					case <-time.After(250 * time.Millisecond):
					}
				}
				return nil
			}}}
		}
		loads := []GenerationLoad{
			{TargetCount: 1, RootFileCount: 640, CheckerCount: 2, ElasticCheckers: true, Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
				return Generation{Native: NativeGeneration{Programs: []*program.Program{a, b}, TargetsByProgram: [][]string{ta, nil}, Cwd: "/holistic-raw-nr", RulesForFile: ruleFor}}, nil, nil
			}},
			{TargetCount: 1, RootFileCount: 240, CheckerCount: 1, Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
				return Generation{Native: NativeGeneration{Programs: []*program.Program{c}, TargetsByProgram: [][]string{tc}, Cwd: "/holistic-raw-nr", RulesForFile: ruleFor}}, nil, nil
			}},
		}
		if _, err := RunPipeline(t.Context(), NewLintRequest(pipelinePlanProvider{plan: GenerationPlan{Loads: loads}}, ObservationPolicy{ProgramExecution: ProgramPhases}, nil)); err != nil {
			t.Fatal(err)
		}
		if overlap.Load() {
			t.Fatal("opaque non-reclaimable zero-target B warmed directly on raw compiler escaped admission accounting")
		}
	})

	t.Run("shared-custom-pool-across-distinct-programs-preserves-all-AST-weights", func(t *testing.T) {
		prev := runtime.GOMAXPROCS(4)
		defer runtime.GOMAXPROCS(prev)
		prevLimit := hostMemoryLimit
		hostMemoryLimit = func() sysmem.MemoryLimit { return sysmem.MemoryLimit{Bytes: 4 * gib, Known: true} }
		defer func() { hostMemoryLimit = prevLimit }()

		buildWithPool := func(root string, count int, pool compiler.CheckerPool) (*program.Program, []string) {
			ov := make(map[string]string, count)
			names := make([]string, 0, count)
			for i := range count {
				p := tspath.ResolvePath(root, fmt.Sprintf("f%03d.ts", i))
				names = append(names, p)
				ov[p] = fmt.Sprintf("export const v%d: number = %d;\n", i, i)
			}
			host := hostfs.CreateCompilerHost(root, hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), ov))
			one := 1
			cfg := testLinterParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue, Checkers: &one}, names, host)
			raw, err := hostfs.CreateProgramFromParsedConfigLenientWithCheckerPool(false, cfg, host, false, func(*compiler.Program) compiler.CheckerPool {
				return pool
			})
			if err != nil {
				t.Fatal(err)
			}
			return program.NewFromCompiler(raw), names
		}
		sharedPool := &sharedLinterTestCheckerPool{tag: 7}
		a, ta := buildWithPool("/holistic-sh-ast/a", 350, sharedPool)
		b, _ := buildWithPool("/holistic-sh-ast/b", 350, sharedPool)
		// If b's 350 ASTs were skipped by seenGraphPools, Load 0 weight would drop from
		// 150+700=850 to 150+350=500, letting sibling c (150+300=450; 850+450=1300 > 1200) overlap!
		c, tc := reviewOneTargetProgram(t, "/holistic-sh-ast/c", 300)
		var overlap atomic.Bool
		rendezvous := make(chan struct{})
		ruleFor := func(sf *ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{Name: "test/sh-ast", Run: func(rule.RuleContext) rule.RuleListeners {
				switch sf.FileName().AsString() {
				case ta[0]:
					select {
					case <-rendezvous:
						overlap.Store(true)
					case <-time.After(250 * time.Millisecond):
					}
				case tc[0]:
					select {
					case rendezvous <- struct{}{}:
					case <-time.After(250 * time.Millisecond):
					}
				}
				return nil
			}}}
		}
		loads := []GenerationLoad{
			{TargetCount: 1, RootFileCount: 700, CheckerCount: 1, ElasticCheckers: true, Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
				return Generation{Native: NativeGeneration{Programs: []*program.Program{a, b}, TargetsByProgram: [][]string{ta[:1], nil}, Cwd: "/holistic-sh-ast", RulesForFile: ruleFor}}, nil, nil
			}},
			{TargetCount: 1, RootFileCount: 300, CheckerCount: 1, Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
				return Generation{Native: NativeGeneration{Programs: []*program.Program{c}, TargetsByProgram: [][]string{tc}, Cwd: "/holistic-sh-ast", RulesForFile: ruleFor}}, nil, nil
			}},
		}
		if _, err := RunPipeline(t.Context(), NewLintRequest(pipelinePlanProvider{plan: GenerationPlan{Loads: loads}}, ObservationPolicy{ProgramExecution: ProgramPhases}, nil)); err != nil {
			t.Fatal(err)
		}
		if overlap.Load() {
			t.Fatal("duplicate CheckerPoolIdentity skipped distinct program's ASTs in loadedWeightFiles (850+450=1300 > 1200)")
		}
	})

	t.Run("mixed-unbound-does-not-inflate-typed-perExtraCheckerWeight", func(t *testing.T) {
		prev := runtime.GOMAXPROCS(8)
		defer runtime.GOMAXPROCS(prev)
		prevLimit := hostMemoryLimit
		hostMemoryLimit = func() sysmem.MemoryLimit { return sysmem.MemoryLimit{Bytes: 8 * gib, Known: true} }
		defer func() { hostMemoryLimit = prevLimit }()
		// memBudget = 1650.
		// Load 0: [unbound(900 files), typedStatic2(20 files, 2 checkers)].
		//   Exact weight = 150 + 920 + 1*extraCheckerMemoryWeight(20) = 1070 + 8 = 1078.
		//   Inflated weight would be 1070 + extraCheckerMemoryWeight(920) = 1070 + 147 = 1217.
		// Load 1: sibling c (350 files -> 150 + 350 = 500).
		//   1078 + 500 = 1578 <= 1650 (must overlap!); inflated 1217 + 500 = 1717 > 1650 (would serialize!).
		unboundMap := make(map[string]string, 900)
		for i := range 900 {
			unboundMap[fmt.Sprintf("u%04d.ts", i)] = fmt.Sprintf("export const u%d = %d;\n", i, i)
		}
		rawU, uPaths := createTestProgramWithFiles(t, unboundMap)
		uSFs := make([]*ast.SourceFile, 0, len(uPaths))
		uNames := make([]string, 0, len(uPaths))
		for i := range 900 {
			sf := rawU.GetSourceFile(tspath.RootedFilePathFromAbsolute(uPaths[fmt.Sprintf("u%04d.ts", i)]))
			uSFs = append(uSFs, sf)
			uNames = append(uNames, sf.FileName().AsString())
		}
		unboundProg := mustSourceOnlyTestProgram(t, rawU, uSFs)

		ovT := make(map[string]string, 20)
		tNames := make([]string, 0, 20)
		for i := range 20 {
			p := tspath.ResolvePath("/holistic-mix/t", fmt.Sprintf("t%02d.ts", i))
			tNames = append(tNames, p)
			ovT[p] = fmt.Sprintf("export const t%d: number = %d;\n", i, i)
		}
		hostT := hostfs.CreateCompilerHost("/holistic-mix/t", hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), ovT))
		two := 2
		cfgT := testLinterParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue, Checkers: &two}, tNames, hostT)
		rawT, err := hostfs.CreateProgramFromParsedConfigLenientWithCheckerPool(false, cfgT, hostT, false, program.NewReclaimableCheckerPoolFactory(len(tNames), tNames))
		if err != nil {
			t.Fatal(err)
		}
		typedProg := program.NewFromCompiler(rawT)
		sibC, tc := reviewOneTargetProgram(t, "/holistic-mix/c", 350)

		var overlapped atomic.Bool
		rendezvous := make(chan struct{})
		ruleFor := func(sf *ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{Name: "test/mix-weight", Run: func(rule.RuleContext) rule.RuleListeners {
				switch sf.FileName().AsString() {
				case tNames[0]:
					select {
					case <-rendezvous:
						overlapped.Store(true)
					case <-time.After(300 * time.Millisecond):
					}
				case tc[0]:
					select {
					case rendezvous <- struct{}{}:
					case <-time.After(300 * time.Millisecond):
					}
				}
				return nil
			}}}
		}
		loads := []GenerationLoad{
			{TargetCount: 901, RootFileCount: 920, CheckerCount: 1, ElasticCheckers: true, Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
				return Generation{Native: NativeGeneration{Programs: []*program.Program{unboundProg, typedProg}, TargetsByProgram: [][]string{uNames[:1], tNames[:1]}, Cwd: "/holistic-mix", RulesForFile: ruleFor}}, nil, nil
			}},
			{TargetCount: 1, RootFileCount: 350, CheckerCount: 1, Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
				return Generation{Native: NativeGeneration{Programs: []*program.Program{sibC}, TargetsByProgram: [][]string{tc}, Cwd: "/holistic-mix", RulesForFile: ruleFor}}, nil, nil
			}},
		}
		if _, err := RunPipeline(t.Context(), NewLintRequest(pipelinePlanProvider{plan: GenerationPlan{Loads: loads}}, ObservationPolicy{ProgramExecution: ProgramPhases}, nil)); err != nil {
			t.Fatal(err)
		}
		if !overlapped.Load() {
			t.Fatal("unbound ASTs inflated typed perExtraCheckerWeight and blocked fitting sibling C (1078+500=1578 <= 1650)")
		}
	})

	t.Run("empty-and-unbound-loads-with-elastic-hint-skip-phantom-static-upgrade", func(t *testing.T) {
		prev := runtime.GOMAXPROCS(4)
		defer runtime.GOMAXPROCS(prev)
		prevLimit := hostMemoryLimit
		hostMemoryLimit = func() sysmem.MemoryLimit { return sysmem.MemoryLimit{Bytes: 4 * gib, Known: true} }
		defer func() { hostMemoryLimit = prevLimit }()
		// memBudget = 1200. Sibling A takes 150 + 800 = 950 (leaving 250 units and 3 shards).
		// Load 1 has ElasticCheckers=true, CheckerCount=4, RootFileCount=20, TargetCount=20:
		// initial estimate = 150 + 20 + 0 (expectedElasticCap=1 on 4c? Wait: 170 <= 250 so it admits!).
		// If Acquire returns Programs: nil (or [unbound20]), phantom static upgrade would demand
		// 4 shards (1+4=5 > 4) and block behind A! Without phantom upgrade, Load 1 completes while A is paused.
		for _, mode := range []string{"empty", "unbound-only"} {
			t.Run(mode, func(t *testing.T) {
				sibA, ta := reviewOneTargetProgram(t, "/holistic-empty/"+mode+"/a", 800)
				uMap := map[string]string{"u0.ts": "export const u0 = 1;\n"}
				rawU, uPaths := createTestProgramWithFiles(t, uMap)
				uSF := rawU.GetSourceFile(tspath.RootedFilePathFromAbsolute(uPaths["u0.ts"]))
				uProg := mustSourceOnlyTestProgram(t, rawU, []*ast.SourceFile{uSF})
				uName := uSF.FileName().AsString()

				aPaused := make(chan struct{})
				markAPaused := sync.OnceFunc(func() { close(aPaused) })
				releaseA := make(chan struct{})
				load1Done := make(chan struct{})
				markLoad1Done := sync.OnceFunc(func() { close(load1Done) })

				loads := []GenerationLoad{
					{TargetCount: 1, RootFileCount: 800, CheckerCount: 1, Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
						return Generation{Native: NativeGeneration{Programs: []*program.Program{sibA}, TargetsByProgram: [][]string{ta}, Cwd: "/holistic-empty", RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
							return []rule.ConfiguredRule{{Name: "test/pause-a", Run: func(rule.RuleContext) rule.RuleListeners {
								markAPaused()
								<-releaseA
								return nil
							}}}
						}}}, nil, nil
					}},
					{TargetCount: 1, RootFileCount: 20, CheckerCount: 4, ElasticCheckers: true, Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
						<-aPaused
						if mode == "empty" {
							return Generation{Native: NativeGeneration{Cwd: "/holistic-empty", RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule { return nil }}}, markLoad1Done, nil
						}
						return Generation{Native: NativeGeneration{Programs: []*program.Program{uProg}, TargetsByProgram: [][]string{{uName}}, Cwd: "/holistic-empty", RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
							return []rule.ConfiguredRule{{Name: "test/u", Run: func(rule.RuleContext) rule.RuleListeners { return nil }}}
						}}}, markLoad1Done, nil
					}},
				}
				errCh := make(chan error, 1)
				go func() {
					_, runErr := RunPipeline(t.Context(), NewLintRequest(pipelinePlanProvider{plan: GenerationPlan{Loads: loads}}, ObservationPolicy{ProgramExecution: ProgramPhases}, nil))
					errCh <- runErr
				}()
				select {
				case <-load1Done:
				case <-time.After(1 * time.Second):
					close(releaseA)
					t.Fatalf("%s load with ElasticCheckers=true, CheckerCount=4 blocked on phantom static upgrade while sibling A ran", mode)
				}
				close(releaseA)
				if err := <-errCh; err != nil {
					t.Fatalf("RunPipeline(%s): %v", mode, err)
				}
			})
		}
	})

	t.Run("cross-load-shared-pool-reconciliation-under-stopOnTargetSyntaxErrors", func(t *testing.T) {
		runPair := func(procs int, reverse bool, secondElastic bool) (canElasticAfter bool, checkerIDs map[string]int) {
			prev := runtime.GOMAXPROCS(procs)
			defer runtime.GOMAXPROCS(prev)

			ov := make(map[string]string, 40)
			names := make([]string, 0, 40)
			for i := range 40 {
				p := tspath.ResolvePath("/holistic-xload", fmt.Sprintf("f%02d.ts", i))
				names = append(names, p)
				ov[p] = fmt.Sprintf("export const v%d: number = %d;\n", i, i)
			}
			host := hostfs.CreateCompilerHost("/holistic-xload", hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), ov))
			cfg := testLinterParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue}, names, host)
			raw, err := hostfs.CreateProgramFromParsedConfigLenientWithCheckerPool(false, cfg, host, false, program.NewReclaimableCheckerPoolFactory(len(names), names))
			if err != nil {
				t.Fatal(err)
			}
			a := program.NewFromCompiler(raw)
			b := program.NewFromCompiler(raw)

			var mu sync.Mutex
			seenCheckers := make(map[*checker.Checker]int)
			checkerIDs = make(map[string]int, len(names))
			ruleFor := func(sf *ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name:             "test/xload",
					RequiresTypeInfo: true,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						mu.Lock()
						id, ok := seenCheckers[ctx.TypeChecker]
						if !ok {
							id = len(seenCheckers) + 1
							seenCheckers[ctx.TypeChecker] = id
						}
						checkerIDs[sf.FileName().AsString()] = id
						mu.Unlock()
						return nil
					},
				}}
			}
			readText := func(_ string, source ast.SourceFileLike) (string, error) { return source.Text(), nil }
			loadA := GenerationLoad{
				TargetCount: 20, RootFileCount: 40, CheckerCount: 2, ElasticCheckers: true,
				Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					return Generation{
						Native: NativeGeneration{Programs: []*program.Program{a}, TargetsByProgram: [][]string{names[:20]}, Cwd: "/holistic-xload", RulesForFile: ruleFor},
						Target: TargetProjection{ReadText: readText},
					}, nil, nil
				},
			}
			loadB := GenerationLoad{
				TargetCount: 20, RootFileCount: 40, CheckerCount: 2, ElasticCheckers: secondElastic,
				Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					return Generation{
						Native: NativeGeneration{Programs: []*program.Program{b}, TargetsByProgram: [][]string{names[20:]}, Cwd: "/holistic-xload", RulesForFile: ruleFor},
						Target: TargetProjection{ReadText: readText},
					}, nil, nil
				},
			}
			loads := []GenerationLoad{loadA, loadB}
			if reverse {
				loads = []GenerationLoad{loadB, loadA}
			}
			if _, err := RunPipeline(
				t.Context(),
				NewAutofixRequest(
					pipelinePlanProvider{plan: GenerationPlan{Loads: loads}},
					ObservationPolicy{Demand: ArtifactDemand{Native: rule.EditDemandAutofix}, ProgramExecution: ProgramPhases, Plugin: PluginAfterNativeJoined},
					AutofixPolicy{StopOnTargetSyntaxErrors: true},
					nil,
				),
			); err != nil {
				t.Fatalf("RunPipeline(procs=%d reverse=%v secondElastic=%v): %v", procs, reverse, secondElastic, err)
			}
			if len(checkerIDs) != len(names) {
				t.Fatalf("linted %d files, want %d", len(checkerIDs), len(names))
			}
			return a.CanRunElasticNativeLint(), checkerIDs
		}

		// Mixed (Load A elastic, Load B static): must reconcile BOTH to static
		// regardless of load order or GOMAXPROCS.
		for _, procs := range []int{1, 4} {
			for _, reverse := range []bool{false, true} {
				canElastic, _ := runPair(procs, reverse, false)
				if canElastic {
					t.Fatalf("mixed cross-load shared pool (procs=%d reverse=%v) stayed elastic instead of reconciling to static", procs, reverse)
				}
			}
		}

		// Both elastic: both remain elastic deterministically under both orders & GOMAXPROCS.
		for _, procs := range []int{1, 4} {
			for _, reverse := range []bool{false, true} {
				canElastic, _ := runPair(procs, reverse, true)
				if !canElastic {
					t.Fatalf("both-elastic cross-load shared pool (procs=%d reverse=%v) unexpectedly fell back to static", procs, reverse)
				}
			}
		}
	})
}

func reviewQueryDispatcher(t *testing.T, dispatched *atomic.Int32) EslintPluginDispatchFunc {
	return EslintPluginDispatchFunc(func(ctx context.Context, req EslintPluginLintRequest) (*EslintPluginLintResult, error) {
		results := make([]EslintPluginFileResult, len(req.Files))
		for i, f := range req.Files {
			service := f.TypeServices
			if service == nil || service.SyntaxOnly {
				t.Error("expected a typed session")
				continue
			}
			read := EslintPluginTypeRequest{Session: service.Session, Generation: service.Binding.Generation, Queries: []typeservice.Query{{Scope: service.Binding.Scope, Request: &typeservice.CheckerRequest{Op: "void"}}}}
			if _, err := QueryEslintPluginTypes(ctx, read); err != nil {
				t.Error(err)
			}
			results[i].FilePath = f.Path
			dispatched.Add(1)
		}
		return &EslintPluginLintResult{Results: results}, nil
	})
}

func TestReviewStreamedPoolTiming(t *testing.T) {
	pinStandardTestMemoryBudget(t)
	prev := runtime.GOMAXPROCS(4)
	defer runtime.GOMAXPROCS(prev)
	run := func(pluginFirst bool, policy PluginExecution) []string {
		p, _, names := reviewSharedPoolFixture(t, "/streamed-pool")
		started := make(chan struct{})
		signal := sync.OnceFunc(func() { close(started) })
		var mu sync.Mutex
		seen := map[string]*checker.Checker{}
		var native []rule.ConfiguredRule
		for _, r := range []rule.Rule{no_unsafe_assignment.NoUnsafeAssignmentRule, no_unsafe_call.NoUnsafeCallRule} {
			native = append(native, rule.ConfiguredRule{Name: r.Name, Severity: rule.SeverityError, RequiresTypeInfo: true, Run: func(ctx rule.RuleContext) rule.RuleListeners {
				mu.Lock()
				seen[ctx.SourceFile.FileName().AsString()] = ctx.TypeChecker
				mu.Unlock()
				signal()
				return r.Run(ctx, nil)
			}})
		}
		forFile := func(sf *ast.SourceFile) []rule.ConfiguredRule {
			if sf.FileName().AsString() == names[20] {
				return []rule.ConfiguredRule{native[0], native[1], {Name: "plugin/check", Severity: rule.SeverityError, RequiresTypeInfo: true, IsEslintPluginRule: true}}
			}
			return native
		}
		load := func(targets []string, withPlugin bool) GenerationLoad {
			// Only vary which acquisition returns after the other enters a native callback.
			return GenerationLoad{TargetCount: len(targets), RootFileCount: len(names), CheckerCount: 2, ElasticCheckers: true,
				Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					if withPlugin != pluginFirst {
						select {
						case <-started:
						case <-time.After(3 * time.Second):
							t.Error("timed out waiting for first load")
						}
					}
					return Generation{Native: NativeGeneration{Programs: []*program.Program{p}, TargetsByProgram: [][]string{targets}, Cwd: "/", RulesForFile: forFile},
						Target: TargetProjection{ReadText: func(_ string, s ast.SourceFileLike) (string, error) { return s.Text(), nil }},
						Plugin: &PluginGeneration{ConfigForFile: func(string) EslintPluginFileConfig { return EslintPluginFileConfig{TypeServices: true} }}}, func() { runtime.KeepAlive(p) }, nil
				}}
		}
		loads := []GenerationLoad{load(names[:20], false), load(names[20:], true)}
		var dispatched atomic.Int32
		dispatch := reviewQueryDispatcher(t, &dispatched)
		res, err := RunPipeline(t.Context(), NewLintRequest(pipelinePlanProvider{plan: GenerationPlan{Loads: loads}},
			ObservationPolicy{ProgramExecution: ProgramPhases, Plugin: policy}, dispatch))
		if err != nil {
			t.Fatal(err)
		}
		if dispatched.Load() != 1 || len(seen) != 21 || res.Observation.Native.Lint.LintedFileCount != 21 {
			t.Fatal("incomplete execution")
		}
		got := sortedDiagnosticKeys(res.Observation.Native.Diagnostics)
		t.Logf("plugin load first=%v elastic=%v same checker for a.ts and b.ts=%v diagnostics=%v", pluginFirst, p.CanRunElasticNativeLint(), seen[names[9]] == seen[names[10]], got)
		for _, d := range res.Observation.Native.Diagnostics {
			t.Logf("%s:%d %s", d.FilePath, strings.Count(p.GetSourceFile(d.FilePath).Text()[:d.Range.Pos()], "\n")+1, d.RuleName)
		}
		return got
	}
	for _, policy := range []PluginExecution{PluginAfterNativeJoined, PluginConcurrentJoined} {
		t.Logf("PluginConcurrentJoined=%t", policy == PluginConcurrentJoined)
		if !slices.Equal(run(false, policy), run(true, policy)) {
			t.Error("acquisition timing changed the diagnostics for an unchanged generation plan")
		}
	}
}

func TestReviewSingleLoadPendingTypedPlugin(t *testing.T) {
	prev := runtime.GOMAXPROCS(2)
	defer runtime.GOMAXPROCS(prev)
	prevLimit := hostMemoryLimit
	hostMemoryLimit = func() sysmem.MemoryLimit { return sysmem.MemoryLimit{Bytes: 4 * gib, Known: true} }
	defer func() { hostMemoryLimit = prevLimit }()
	budget, _ := effectiveSchedulingLimits(2)
	for _, mode := range []string{"elastic-no-plugin", "static-typed-plugin", "elastic-typed-plugin"} {
		typedPlugin := mode != "elastic-no-plugin"
		elastic := mode != "static-typed-plugin"
		t.Run(mode, func(t *testing.T) {
			var first weak.Pointer[checker.Checker]
			var firstAST weak.Pointer[ast.SourceFile]
			firstDone := make(chan struct{})
			rendezvous := make(chan struct{})
			var overlap, alive, astAlive atomic.Bool
			var count atomic.Int32
			var files [3]string
			ruleFor := func(sf *ast.SourceFile) []rule.ConfiguredRule {
				path := sf.FileName().AsString()
				rules := []rule.ConfiguredRule{{Name: "test/session", RequiresTypeInfo: true, Run: func(ctx rule.RuleContext) rule.RuleListeners {
					if ctx.TypeChecker == nil {
						t.Error("missing native checker")
					}
					switch path {
					case files[0]:
						first = weak.Make(ctx.TypeChecker)
						firstAST = weak.Make(ctx.SourceFile)
						close(firstDone)
					case files[1]:
						select {
						case rendezvous <- struct{}{}:
						case <-time.After(600 * time.Millisecond):
						}
					case files[2]:
						select {
						case <-firstDone:
						default:
							t.Error("the heaviest Program did not start first")
							return nil
						}
						runtime.GC()
						runtime.GC()
						alive.Store(first.Value() != nil)
						astAlive.Store(firstAST.Value() != nil)
						select {
						case <-rendezvous:
							overlap.Store(true)
						case <-time.After(600 * time.Millisecond):
						}
					}
					return nil
				}}}
				if typedPlugin && path == files[0] {
					rules = append(rules, rule.ConfiguredRule{Name: "plugin/check", Severity: rule.SeverityError, IsEslintPluginRule: true, RequiresTypeInfo: true})
				}
				return rules
			}
			// A is heaviest and must run alone. B and C then fit if A's checker was reclaimed.
			load := GenerationLoad{RootFileCount: 1358, TargetCount: 35, CheckerCount: 5, ElasticCheckers: elastic,
				Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					g := Generation{Native: NativeGeneration{Cwd: "/held", RulesForFile: ruleFor},
						Target: TargetProjection{ReadText: func(_ string, s ast.SourceFileLike) (string, error) { return s.Text(), nil }},
						Plugin: &PluginGeneration{ConfigForFile: func(string) EslintPluginFileConfig { return EslintPluginFileConfig{TypeServices: true} }}}
					for i, n := range []int{508, 425, 425} {
						p, paths := reviewOneTargetProgram(t, fmt.Sprintf("/held/p%d", i), n)
						if i > 0 {
							paths = nil
							for k := range 17 {
								paths = append(paths, tspath.ResolvePath(fmt.Sprintf("/held/p%d", i), fmt.Sprintf("f%03d.ts", k)))
							}
							p.ConfigureReclaimableTargets(len(paths), paths)
							if p.ConfiguredCheckerCount() != 2 {
								t.Error("expected two configured slots per sibling")
							}
						}
						files[i] = paths[0]
						g.Native.Programs = append(g.Native.Programs, p)
						g.Native.TargetsByProgram = append(g.Native.TargetsByProgram, paths)
					}
					return g, nil, nil
				}}
			dispatcher := reviewQueryDispatcher(t, &count)
			result, err := RunPipeline(t.Context(), NewLintRequest(pipelinePlanProvider{plan: GenerationPlan{Loads: []GenerationLoad{load}}},
				ObservationPolicy{ProgramExecution: ProgramPhases, Plugin: PluginConcurrentJoined}, dispatcher))
			if err != nil {
				t.Fatal(err)
			}
			if result.Observation.Native.Lint.LintedFileCount != 35 || typedPlugin != (count.Load() == 1) {
				t.Fatal("incomplete run")
			}
			combined := 2*estimateProgramMemoryWeight(true, 425, 17, 1) + extraCheckerMemoryWeight(508)
			t.Logf("A checker alive=%t AST alive=%t B+C overlap=%t", alive.Load(), astAlive.Load(), overlap.Load())
			if overlap.Load() && alive.Load() && combined > budget {
				t.Errorf("the pending typed plugin retained A's checker after its reservation closed, %d > %d", combined, budget)
			}
		})
	}
}

func TestReviewIdlePoolChangedDuringPreparation(t *testing.T) {
	prev := runtime.GOMAXPROCS(3)
	defer runtime.GOMAXPROCS(prev)
	prevLimit := hostMemoryLimit
	hostMemoryLimit = func() sysmem.MemoryLimit { return sysmem.MemoryLimit{Bytes: 4 * gib, Known: true} }
	defer func() { hostMemoryLimit = prevLimit }()
	budget, _ := effectiveSchedulingLimits(3)
	for _, late := range []bool{false, true} {
		t.Run(fmt.Sprintf("queryDuringSecondAcquire=%t", late), func(t *testing.T) {
			a, ta := reviewOneTargetProgram(t, "/idle/a", 360)
			b, tb := reviewOneTargetProgram(t, "/idle/b", 180)
			c, tc := reviewOneTargetProgram(t, "/idle/c", 315)
			sf := b.GetSourceFile(tb[0])
			session, err := typeservice.New(t.Context(), b, []*ast.SourceFile{sf})
			if err != nil {
				t.Fatal(err)
			}
			defer session.Close()
			binding, err := session.BindTarget(sf)
			if err != nil {
				t.Fatal(err)
			}
			if b.PopulatedCheckerCount() != 0 {
				t.Fatal("expected empty B pool")
			}
			query := func() {
				if _, err := session.Query(t.Context(), typeservice.Query{Scope: binding.Scope, Request: &typeservice.CheckerRequest{Op: "void"}}); err != nil {
					t.Error(err)
				}
				if b.PopulatedCheckerCount() != 1 {
					t.Error("expected one B checker before scheduling")
				}
			}
			if !late {
				query()
			}
			rendezvous := make(chan struct{})
			var overlap atomic.Bool
			ruleFor := func(sf *ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{Name: "test/idle", RequiresTypeInfo: true, Run: func(ctx rule.RuleContext) rule.RuleListeners {
					if ctx.TypeChecker == nil || b.PopulatedCheckerCount() != 1 {
						t.Error("expected an active native checker and populated B slot")
					}
					switch sf.FileName().AsString() {
					case ta[0]:
						select {
						case <-rendezvous:
							overlap.Store(true)
						case <-time.After(350 * time.Millisecond):
						}
					case tc[0]:
						select {
						case rendezvous <- struct{}{}:
						case <-time.After(350 * time.Millisecond):
						}
					default:
						t.Error("unexpected B target")
					}
					return nil
				}}}
			}
			target := TargetProjection{ReadText: func(_ string, s ast.SourceFileLike) (string, error) { return s.Text(), nil }}
			loads := []GenerationLoad{
				{TargetCount: 1, RootFileCount: 540, CheckerCount: 2, ElasticCheckers: true, Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					return Generation{Native: NativeGeneration{Programs: []*program.Program{a, b}, TargetsByProgram: [][]string{ta, nil}, Cwd: "/idle", RulesForFile: ruleFor}, Target: target}, func() { runtime.KeepAlive(b) }, nil
				}},
				{TargetCount: 1, RootFileCount: 315, CheckerCount: 1, Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
					// Both loads are fully prepared before native scheduling.
					if late {
						query()
					}
					return Generation{Native: NativeGeneration{Programs: []*program.Program{c}, TargetsByProgram: [][]string{tc}, Cwd: "/idle", RulesForFile: ruleFor}, Target: target}, nil, nil
				}},
			}
			res, err := RunPipeline(t.Context(), NewAutofixRequest(pipelinePlanProvider{plan: GenerationPlan{Loads: loads}},
				ObservationPolicy{ProgramExecution: ProgramPhases, Plugin: PluginAfterNativeJoined, Demand: ArtifactDemand{Native: rule.EditDemandAutofix}},
				AutofixPolicy{StopOnTargetSyntaxErrors: true}, nil))
			if err != nil {
				t.Fatal(err)
			}
			if res.Observation.Native.Lint.LintedFileCount != 2 {
				t.Fatal("incomplete run")
			}
			total := estimateProgramMemoryWeight(true, 540, 1, 2) + estimateProgramMemoryWeight(true, 315, 1, 1)
			t.Logf("B slots=%d A and C overlap=%t weight if concurrent=%d budget=%d", b.PopulatedCheckerCount(), overlap.Load(), total, budget)
			if overlap.Load() && total > budget {
				t.Error("the first load's slot count was stale when scheduling began")
			}
		})
	}
}

// Companion adversarial tests for round-9b3af6bfe fixes:
//  1. Streamed shared-pool timing invariance even when the typed-plugin load
//     has ZERO native rules (execCount == 0) so EnsureElasticPool initializes
//     the 1-slot elastic-only pool before plugin queries.
//  2. Single-load multi-Program inner admission pre-seeding pinnedResidentMem
//     for a typed-plugin-only Program (execCount == 0) alongside sibling native
//     Programs B and C.
func TestReviewStreamedPluginOnlyAndSingleLoadPinnedCompanion(t *testing.T) {
	t.Run("streamed-typed-plugin-only-zero-native-rules-preserves-elastic-parity", func(t *testing.T) {
		pinStandardTestMemoryBudget(t)
		prev := runtime.GOMAXPROCS(4)
		defer runtime.GOMAXPROCS(prev)
		run := func(pluginFirst bool, policy PluginExecution) []string {
			p, _, names := reviewSharedPoolFixture(t, "/streamed-plugin-only")
			started := make(chan struct{})
			signal := sync.OnceFunc(func() { close(started) })
			var native []rule.ConfiguredRule
			for _, r := range []rule.Rule{no_unsafe_assignment.NoUnsafeAssignmentRule, no_unsafe_call.NoUnsafeCallRule} {
				native = append(native, rule.ConfiguredRule{Name: r.Name, Severity: rule.SeverityError, RequiresTypeInfo: true, Run: func(ctx rule.RuleContext) rule.RuleListeners {
					signal()
					return r.Run(ctx, nil)
				}})
			}
			forFile := func(sf *ast.SourceFile) []rule.ConfiguredRule {
				if sf.FileName().AsString() == names[20] {
					// Zero native rules on names[20], ONLY a typed plugin rule!
					return []rule.ConfiguredRule{{Name: "plugin/only", Severity: rule.SeverityError, RequiresTypeInfo: true, IsEslintPluginRule: true}}
				}
				return native
			}
			var dispatched atomic.Int32
			baseDisp := reviewQueryDispatcher(t, &dispatched)
			disp := EslintPluginDispatchFunc(func(ctx context.Context, req EslintPluginLintRequest) (*EslintPluginLintResult, error) {
				res, err := baseDisp(ctx, req)
				signal()
				return res, err
			})
			load := func(targets []string, withPlugin bool) GenerationLoad {
				return GenerationLoad{TargetCount: len(targets), RootFileCount: len(names), CheckerCount: 2, ElasticCheckers: true,
					Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
						if withPlugin != pluginFirst {
							select {
							case <-started:
							case <-time.After(3 * time.Second):
								t.Error("timed out waiting for first load")
							}
						}
						return Generation{Native: NativeGeneration{Programs: []*program.Program{p}, TargetsByProgram: [][]string{targets}, Cwd: "/", RulesForFile: forFile},
							Target: TargetProjection{ReadText: func(_ string, s ast.SourceFileLike) (string, error) { return s.Text(), nil }},
							Plugin: &PluginGeneration{ConfigForFile: func(string) EslintPluginFileConfig { return EslintPluginFileConfig{TypeServices: true} }}}, func() { runtime.KeepAlive(p) }, nil
					}}
			}
			loads := []GenerationLoad{load(names[:20], false), load(names[20:], true)}
			res, err := RunPipeline(t.Context(), NewLintRequest(pipelinePlanProvider{plan: GenerationPlan{Loads: loads}},
				ObservationPolicy{ProgramExecution: ProgramPhases, Plugin: policy}, disp))
			if err != nil {
				t.Fatal(err)
			}
			if dispatched.Load() != 1 || !p.CanRunElasticNativeLint() || p.ConfiguredCheckerCount() != 1 {
				t.Fatalf("expected 1-slot elastic pool after plugin-only+native streamed loads: dispatched=%d elastic=%v configured=%d",
					dispatched.Load(), p.CanRunElasticNativeLint(), p.ConfiguredCheckerCount())
			}
			return sortedDiagnosticKeys(res.Observation.Native.Diagnostics)
		}
		for _, policy := range []PluginExecution{PluginAfterNativeJoined, PluginConcurrentJoined} {
			if !slices.Equal(run(false, policy), run(true, policy)) {
				t.Fatalf("policy=%d: plugin-only load timing changed native diagnostics", policy)
			}
		}
	})

	t.Run("single-load-typed-plugin-only-program-pins-resident-memory", func(t *testing.T) {
		prev := runtime.GOMAXPROCS(2)
		defer runtime.GOMAXPROCS(prev)
		prevLimit := hostMemoryLimit
		hostMemoryLimit = func() sysmem.MemoryLimit { return sysmem.MemoryLimit{Bytes: 4 * gib, Known: true} }
		defer func() { hostMemoryLimit = prevLimit }()

		rendezvous := make(chan struct{})
		var overlap atomic.Bool
		var dispatched atomic.Int32
		var files [3]string
		ruleFor := func(sf *ast.SourceFile) []rule.ConfiguredRule {
			path := sf.FileName().AsString()
			if path == files[0] {
				// Program A has ZERO native rules, ONLY a typed plugin rule!
				return []rule.ConfiguredRule{{Name: "plugin/only-a", Severity: rule.SeverityError, IsEslintPluginRule: true, RequiresTypeInfo: true}}
			}
			return []rule.ConfiguredRule{{Name: "test/native-bc", RequiresTypeInfo: true, Run: func(rule.RuleContext) rule.RuleListeners {
				switch path {
				case files[1]:
					select {
					case rendezvous <- struct{}{}:
					case <-time.After(400 * time.Millisecond):
					}
				case files[2]:
					select {
					case <-rendezvous:
						overlap.Store(true)
					case <-time.After(400 * time.Millisecond):
					}
				}
				return nil
			}}}
		}
		load := GenerationLoad{RootFileCount: 1358, TargetCount: 3, CheckerCount: 3, ElasticCheckers: true,
			Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
				g := Generation{Native: NativeGeneration{Cwd: "/pinned-plugin-only", RulesForFile: ruleFor},
					Target: TargetProjection{ReadText: func(_ string, s ast.SourceFileLike) (string, error) { return s.Text(), nil }},
					Plugin: &PluginGeneration{ConfigForFile: func(string) EslintPluginFileConfig { return EslintPluginFileConfig{TypeServices: true} }}}
				for i, n := range []int{508, 425, 425} {
					p, paths := reviewOneTargetProgram(t, fmt.Sprintf("/pinned-plugin-only/p%d", i), n)
					files[i] = paths[0]
					g.Native.Programs = append(g.Native.Programs, p)
					g.Native.TargetsByProgram = append(g.Native.TargetsByProgram, paths)
				}
				return g, nil, nil
			}}
		if _, err := RunPipeline(t.Context(), NewLintRequest(pipelinePlanProvider{plan: GenerationPlan{Loads: []GenerationLoad{load}}},
			ObservationPolicy{ProgramExecution: ProgramPhases, Plugin: PluginConcurrentJoined}, reviewQueryDispatcher(t, &dispatched))); err != nil {
			t.Fatal(err)
		}
		if dispatched.Load() != 1 {
			t.Fatalf("dispatched = %d, want 1", dispatched.Load())
		}
		if overlap.Load() {
			t.Fatal("B and C overlapped despite 658-unit typed-plugin-only Program A pinned in the same load")
		}
	})
}

func TestReviewLifecycleAndPinningFollowUps(t *testing.T) {
	t.Run("multi-load-progressive-deferred-typed-pins-and-shrinks", func(t *testing.T) {
		prev := runtime.GOMAXPROCS(2)
		defer runtime.GOMAXPROCS(prev)
		prevLimit := hostMemoryLimit
		hostMemoryLimit = func() sysmem.MemoryLimit { return sysmem.MemoryLimit{Bytes: 4 * gib, Known: true} }
		defer func() { hostMemoryLimit = prevLimit }()

		// Part A: 3 elastic loads [A(508, typed plugin), B(425), C(425)] under
		// NewProgressiveLintRequest. After A completes native lint, results[0].deferredTask
		// keeps A's Program, populated checker, and ASTs strongly alive until the caller
		// runs or closes DeferredPluginRun, so B and C must not overlap above memBudget.
		var chkA weak.Pointer[checker.Checker]
		var sfA weak.Pointer[ast.SourceFile]
		var aliveInC, astAliveInC, overlapBC atomic.Bool
		aDone := make(chan struct{})
		rendezvous := make(chan struct{})
		a, ta := reviewOneTargetProgram(t, "/prog-pin/a", 508)
		b, tb := reviewOneTargetProgram(t, "/prog-pin/b", 425)
		c, tc := reviewOneTargetProgram(t, "/prog-pin/c", 425)
		ruleFor := func(sf *ast.SourceFile) []rule.ConfiguredRule {
			path := sf.FileName().AsString()
			rules := []rule.ConfiguredRule{{Name: "test/prog-pin", RequiresTypeInfo: true, Run: func(ctx rule.RuleContext) rule.RuleListeners {
				switch path {
				case ta[0]:
					chkA = weak.Make(ctx.TypeChecker)
					sfA = weak.Make(ctx.SourceFile)
					close(aDone)
				case tb[0]:
					select {
					case rendezvous <- struct{}{}:
					case <-time.After(350 * time.Millisecond):
					}
				case tc[0]:
					select {
					case <-aDone:
					default:
						t.Error("heaviest load A did not finish before C")
					}
					runtime.GC()
					runtime.GC()
					aliveInC.Store(chkA.Value() != nil)
					astAliveInC.Store(sfA.Value() != nil)
					select {
					case <-rendezvous:
						overlapBC.Store(true)
					case <-time.After(350 * time.Millisecond):
					}
				}
				return nil
			}}}
			if path == ta[0] {
				rules = append(rules, rule.ConfiguredRule{Name: "plugin/prog-a", Severity: rule.SeverityError, IsEslintPluginRule: true, RequiresTypeInfo: true})
			}
			return rules
		}
		target := TargetProjection{ReadText: func(_ string, s ast.SourceFileLike) (string, error) { return s.Text(), nil }}
		loads := []GenerationLoad{
			{TargetCount: 1, RootFileCount: 508, CheckerCount: 1, ElasticCheckers: true, Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
				return Generation{
					Native: NativeGeneration{Programs: []*program.Program{a}, TargetsByProgram: [][]string{ta}, Cwd: "/prog-pin", RulesForFile: ruleFor},
					Target: target,
					Plugin: &PluginGeneration{ConfigForFile: func(string) EslintPluginFileConfig { return EslintPluginFileConfig{TypeServices: true} }},
				}, nil, nil
			}},
			{TargetCount: 1, RootFileCount: 425, CheckerCount: 1, ElasticCheckers: true, Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
				return Generation{Native: NativeGeneration{Programs: []*program.Program{b}, TargetsByProgram: [][]string{tb}, Cwd: "/prog-pin", RulesForFile: ruleFor}, Target: target}, nil, nil
			}},
			{TargetCount: 1, RootFileCount: 425, CheckerCount: 1, ElasticCheckers: true, Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
				return Generation{Native: NativeGeneration{Programs: []*program.Program{c}, TargetsByProgram: [][]string{tc}, Cwd: "/prog-pin", RulesForFile: ruleFor}, Target: target}, nil, nil
			}},
		}
		pres := &pipelineProgressiveDiagnostics{}
		if _, err := RunPipeline(t.Context(), NewProgressiveLintRequest(pipelinePlanProvider{plan: GenerationPlan{Loads: loads}}, ArtifactDemand{}, pres)); err != nil {
			t.Fatal(err)
		}
		if pres.run == nil {
			t.Fatal("expected deferred progressive plugin run")
		}
		pres.run.Close()
		if !aliveInC.Load() || !astAliveInC.Load() {
			t.Fatalf("expected deferredTask to retain A's checker and AST during C (chk=%v ast=%v)", aliveInC.Load(), astAliveInC.Load())
		}
		if overlapBC.Load() {
			t.Fatal("B and C overlapped above memBudget while load A's deferredTask pinned 658 units")
		}

		// Part B: Request-owned static 4-checker load in NewProgressiveLintRequest
		// shrinks its reclaimable pool to 1 anchor checker before handing off deferredTask.
		ov := make(map[string]string, 64)
		sNames := make([]string, 0, 64)
		for i := range 64 {
			p := tspath.ResolvePath("/prog-shrink", fmt.Sprintf("f%03d.ts", i))
			sNames = append(sNames, p)
			ov[p] = fmt.Sprintf("export const v%d: number = %d;\n", i, i)
		}
		host := hostfs.CreateCompilerHost("/prog-shrink", hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), ov))
		cfg := testLinterParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue}, sNames, host)
		rawS, err := hostfs.CreateProgramFromParsedConfigLenientWithCheckerPool(false, cfg, host, false, program.NewReclaimableCheckerPoolFactory(64, sNames))
		if err != nil {
			t.Fatal(err)
		}
		staticProg := program.NewFromCompiler(rawS)
		if staticProg.ConfiguredCheckerCount() != 4 {
			t.Fatalf("expected 4 configured static checkers, got %d", staticProg.ConfiguredCheckerCount())
		}
		shrinkPres := &pipelineProgressiveDiagnostics{}
		shrinkLoads := []GenerationLoad{{
			TargetCount: len(sNames), RootFileCount: len(sNames), CheckerCount: 4, ElasticCheckers: false,
			Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
				return Generation{
					Native: NativeGeneration{
						Programs:         []*program.Program{staticProg},
						TargetsByProgram: [][]string{sNames},
						Cwd:              "/prog-shrink",
						RulesForFile: func(sf *ast.SourceFile) []rule.ConfiguredRule {
							rules := []rule.ConfiguredRule{{Name: "test/static-native", RequiresTypeInfo: true, Run: func(rule.RuleContext) rule.RuleListeners { return nil }}}
							if sf.FileName().AsString() == sNames[0] {
								rules = append(rules, rule.ConfiguredRule{Name: "plugin/static-typed", Severity: rule.SeverityError, IsEslintPluginRule: true, RequiresTypeInfo: true})
							}
							return rules
						},
					},
					Target: target,
					Plugin: &PluginGeneration{ConfigForFile: func(string) EslintPluginFileConfig { return EslintPluginFileConfig{TypeServices: true} }},
				}, nil, nil
			},
		}}
		if _, err := RunPipeline(t.Context(), NewProgressiveLintRequest(pipelinePlanProvider{plan: GenerationPlan{Loads: shrinkLoads}}, ArtifactDemand{}, shrinkPres)); err != nil {
			t.Fatal(err)
		}
		if shrinkPres.run == nil {
			t.Fatal("expected deferred progressive plugin run for staticProg")
		}
		if got := staticProg.PopulatedCheckerCount(); got != 1 {
			t.Fatalf("static progressive load did not shrink to anchor before deferred handoff: populated=%d, want 1", got)
		}
		shrinkPres.run.Close()
	})

	t.Run("grouped-load-ensure-elastic-pools-gates-raced-static-before-earlier-program", func(t *testing.T) {
		prev := runtime.GOMAXPROCS(2)
		defer runtime.GOMAXPROCS(prev)
		prevLimit := hostMemoryLimit
		hostMemoryLimit = func() sysmem.MemoryLimit { return sysmem.MemoryLimit{Bytes: 4 * gib, Known: true} }
		defer func() { hostMemoryLimit = prevLimit }()

		// Load 0: X (500 files, weight 650) runs first.
		// Load 1: grouped [A(175 files, native), B(175 files, plugin-only, 4 configured slots)]
		//   initial weight = 150 + 350 + 80 = 580.
		// Load 2: C (425 files, weight 575).
		// While X runs (after preparation refresh), B is queried externally and populates
		// 4 live static checkers (+240 -> Load 1 true weight 820). Load 1's ensureElasticPools()
		// must gate those 3 extra static checkers BEFORE A runs, preventing A and C from
		// overlapping above the 1,200 budget (820 + 575 = 1,395 > 1,200).
		x, tx := reviewOneTargetProgram(t, "/grp-race/x", 500)
		a, ta := reviewOneTargetProgram(t, "/grp-race/a", 175)
		c, tc := reviewOneTargetProgram(t, "/grp-race/c", 425)

		ovB := make(map[string]string, 175)
		namesB := make([]string, 0, 175)
		for i := range 175 {
			p := tspath.ResolvePath("/grp-race/b", fmt.Sprintf("f%03d.ts", i))
			namesB = append(namesB, p)
			ovB[p] = fmt.Sprintf("export const v%d: number = %d;\n", i, i)
		}
		hostB := hostfs.CreateCompilerHost("/grp-race/b", hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), ovB))
		cfgB := testLinterParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue}, namesB, hostB)
		rawB, err := hostfs.CreateProgramFromParsedConfigLenientWithCheckerPool(false, cfgB, hostB, false, program.NewReclaimableCheckerPoolFactory(64, namesB[:64]))
		if err != nil {
			t.Fatal(err)
		}
		b := program.NewFromCompiler(rawB)
		if b.ConfiguredCheckerCount() != 4 {
			t.Fatalf("expected 4 configured slots on B, got %d", b.ConfiguredCheckerCount())
		}
		sfB := b.GetSourceFile(namesB[0])
		extSession, err := typeservice.New(t.Context(), b, []*ast.SourceFile{sfB})
		if err != nil {
			t.Fatal(err)
		}
		defer extSession.Close()
		extBinding, err := extSession.BindTarget(sfB)
		if err != nil {
			t.Fatal(err)
		}

		rendezvous := make(chan struct{})
		var overlapAC atomic.Bool
		var dispatched atomic.Int32
		ruleFor := func(sf *ast.SourceFile) []rule.ConfiguredRule {
			path := sf.FileName().AsString()
			if path == namesB[0] {
				return []rule.ConfiguredRule{{Name: "plugin/grp-b", Severity: rule.SeverityError, IsEslintPluginRule: true, RequiresTypeInfo: true}}
			}
			return []rule.ConfiguredRule{{Name: "test/grp-race", RequiresTypeInfo: true, Run: func(rule.RuleContext) rule.RuleListeners {
				switch path {
				case tx[0]:
					// Race B into a 4-checker static pool AFTER stopOnTargetSyntaxErrors refresh.
					if _, qErr := extSession.Query(t.Context(), typeservice.Query{Scope: extBinding.Scope, Request: &typeservice.CheckerRequest{Op: "void"}}); qErr != nil {
						t.Error(qErr)
					}
					if b.PopulatedCheckerCount() != 4 {
						t.Errorf("expected 4 populated static checkers on B, got %d", b.PopulatedCheckerCount())
					}
				case ta[0]:
					select {
					case <-rendezvous:
						overlapAC.Store(true)
					case <-time.After(350 * time.Millisecond):
					}
				case tc[0]:
					select {
					case rendezvous <- struct{}{}:
					case <-time.After(350 * time.Millisecond):
					}
				}
				return nil
			}}}
		}
		target := TargetProjection{ReadText: func(_ string, s ast.SourceFileLike) (string, error) { return s.Text(), nil }}
		loads := []GenerationLoad{
			{TargetCount: 1, RootFileCount: 500, CheckerCount: 1, ElasticCheckers: true, Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
				return Generation{Native: NativeGeneration{Programs: []*program.Program{x}, TargetsByProgram: [][]string{tx}, Cwd: "/grp-race", RulesForFile: ruleFor}, Target: target}, nil, nil
			}},
			{TargetCount: 2, RootFileCount: 350, CheckerCount: 2, ElasticCheckers: true, Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
				return Generation{
					Native: NativeGeneration{Programs: []*program.Program{a, b}, TargetsByProgram: [][]string{ta, namesB[:1]}, Cwd: "/grp-race", RulesForFile: ruleFor},
					Target: target,
					Plugin: &PluginGeneration{ConfigForFile: func(string) EslintPluginFileConfig { return EslintPluginFileConfig{TypeServices: true} }},
				}, func() { runtime.KeepAlive(b) }, nil
			}},
			{TargetCount: 1, RootFileCount: 425, CheckerCount: 1, ElasticCheckers: true, Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
				return Generation{Native: NativeGeneration{Programs: []*program.Program{c}, TargetsByProgram: [][]string{tc}, Cwd: "/grp-race", RulesForFile: ruleFor}, Target: target}, nil, nil
			}},
		}
		if _, err := RunPipeline(t.Context(), NewAutofixRequest(
			pipelinePlanProvider{plan: GenerationPlan{Loads: loads}},
			ObservationPolicy{ProgramExecution: ProgramPhases, Plugin: PluginConcurrentJoined, Demand: ArtifactDemand{Native: rule.EditDemandAutofix}},
			AutofixPolicy{StopOnTargetSyntaxErrors: true},
			reviewQueryDispatcher(t, &dispatched),
		)); err != nil {
			t.Fatal(err)
		}
		if dispatched.Load() != 1 {
			t.Fatalf("dispatched = %d, want 1", dispatched.Load())
		}
		if overlapAC.Load() {
			t.Fatal("A and C overlapped while B's 4 raced static checkers were uncharged before A ran")
		}
	})

	t.Run("single-load-autofix-round2-replay-pinned-and-unpinned", func(t *testing.T) {
		prev := runtime.GOMAXPROCS(2)
		defer runtime.GOMAXPROCS(prev)
		prevLimit := hostMemoryLimit
		hostMemoryLimit = func() sysmem.MemoryLimit { return sysmem.MemoryLimit{Bytes: 4 * gib, Known: true} }
		defer func() { hostMemoryLimit = prevLimit }()

		for _, ownerLeased := range []bool{true, false} {
			t.Run(fmt.Sprintf("ownerLeased=%v", ownerLeased), func(t *testing.T) {
				makeOwned := func(root string, n int, content0 string) (*program.Program, []string) {
					t.Helper()
					ov := make(map[string]string, n)
					names := make([]string, 0, n)
					for i := range n {
						p := tspath.ResolvePath(root, fmt.Sprintf("f%03d.ts", i))
						names = append(names, p)
						if i == 0 && content0 != "" {
							ov[p] = content0
						} else {
							ov[p] = fmt.Sprintf("export const v%d: number = %d;\n", i, i)
						}
					}
					host := hostfs.CreateCompilerHost(root, hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), ov))
					cfg := testLinterParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue, Types: []string{}}, names, host)
					raw, err := hostfs.CreateProgramFromParsedConfigLenientWithCheckerPool(false, cfg, host, false, program.NewReclaimableCheckerPoolFactory(1, names[:1]))
					if err != nil {
						t.Fatal(err)
					}
					return program.NewOwnedFromProjectPlan([]*compiler.Program{raw}, new(byte))[0], names[:1]
				}

				a, ta := makeOwned("/af-r2/a", 508, "")
				b1, tb := makeOwned("/af-r2/b", 425, "export const fixme: number = 1;\n")
				c1, tc := makeOwned("/af-r2/c", 425, "")

				var round atomic.Int32
				var aRuns atomic.Int32
				var chkA weak.Pointer[checker.Checker]
				var overlapR2, aliveR2 atomic.Bool
				rendezvousR2 := make(chan struct{})

				stableRule := []rule.ConfiguredRule{{
					Name:             "test/af-r2",
					Severity:         rule.SeverityError,
					RequiresTypeInfo: true,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						path := ctx.SourceFile.FileName().AsString()
						switch path {
						case ta[0]:
							aRuns.Add(1)
							chkA = weak.Make(ctx.TypeChecker)
						case tb[0]:
							if strings.Contains(ctx.SourceFile.Text(), "fixme") {
								idx := strings.Index(ctx.SourceFile.Text(), "fixme")
								ctx.ReportRangeWithFixes(
									core.NewTextRange(idx, idx+len("fixme")),
									rule.RuleMessage{Id: "fix", Description: "rename fixme"},
									rule.RuleFixReplaceRange(core.NewTextRange(idx, idx+len("fixme")), "fixed"),
								)
								return nil
							}
							if round.Load() >= 2 {
								select {
								case rendezvousR2 <- struct{}{}:
								case <-time.After(350 * time.Millisecond):
								}
							}
						case tc[0]:
							if round.Load() >= 2 {
								runtime.GC()
								runtime.GC()
								aliveR2.Store(chkA.Value() != nil)
								select {
								case <-rendezvousR2:
									overlapR2.Store(true)
								case <-time.After(350 * time.Millisecond):
								}
							}
						}
						return nil
					},
				}}
				ruleFor := func(*ast.SourceFile) []rule.ConfiguredRule { return stableRule }

				provider := GenerationProviderFunc(func(_ context.Context, snap SourceSnapshot) (Generation, ReleaseFunc, error) {
					r := round.Add(1)
					progA := a
					var progB, progC *program.Program
					if r == 1 {
						progB = b1
						progC = c1
					} else {
						bText := "export const fixed: number = 1;\n"
						if overlay, ok := snap.Text(tb[0]); ok {
							bText = overlay
						}
						progB, _ = makeOwned("/af-r2/b", 425, bText)
						progC, _ = makeOwned("/af-r2/c", 425, "")
					}
					var rel ReleaseFunc
					if ownerLeased {
						rel = func() { runtime.KeepAlive(progA) }
					} else {
						// Drop test-side reference to a on Round 2 so only e.programs[0]
						// could retain it if replay were deferred behind LPT pending.
						if r >= 2 {
							a = nil
						}
					}
					return Generation{
						Native: NativeGeneration{
							Programs:         []*program.Program{progA, progB, progC},
							TargetsByProgram: [][]string{ta, tb, tc},
							Cwd:              "/af-r2",
							RulesForFile:     ruleFor,
						},
						Target: TargetProjection{
							ReadText: func(_ string, s ast.SourceFileLike) (string, error) { return s.Text(), nil },
						},
					}, rel, nil
				})

				res, err := RunPipeline(t.Context(), NewAutofixRequest(
					provider,
					ObservationPolicy{ProgramExecution: ProgramPhases, Plugin: PluginConcurrentJoined, Demand: ArtifactDemand{Native: rule.EditDemandAutofix}},
					AutofixPolicy{StableRuleSets: true},
					nil,
				))
				if err != nil {
					t.Fatal(err)
				}
				applied, ok := res.AppliedFixes()
				if !ok || round.Load() != 2 || len(applied.FinalChanges) != 1 {
					t.Fatalf("expected 2 autofix rounds with 1 change, got ok=%v rounds=%d changes=%d", ok, round.Load(), len(applied.FinalChanges))
				}
				if aRuns.Load() != 1 {
					t.Fatalf("expected unchanged A to replay on Round 2 (aRuns=1), got %d", aRuns.Load())
				}
				if ownerLeased {
					if !aliveR2.Load() {
						t.Fatal("expected owner lease to retain A's checker in Round 2")
					}
					if overlapR2.Load() {
						t.Fatal("owner-leased Round 2 B_v2 and C overlapped above memBudget while replayed A pinned 658 units")
					}
				} else {
					if aliveR2.Load() && overlapR2.Load() {
						t.Fatal("unpinned Round 2 replayed A was retained behind LPT pending while B_v2 and C overlapped")
					}
				}
			})
		}
	})

	t.Run("single-load-lighter-already-populated-program-pre-seeds-and-unpins", func(t *testing.T) {
		prev := runtime.GOMAXPROCS(2)
		defer runtime.GOMAXPROCS(prev)
		prevLimit := hostMemoryLimit
		hostMemoryLimit = func() sysmem.MemoryLimit { return sysmem.MemoryLimit{Bytes: 4 * gib, Known: true} }
		defer func() { hostMemoryLimit = prevLimit }()

		for _, ownerLeased := range []bool{true, false} {
			t.Run(fmt.Sprintf("ownerLeased=%v", ownerLeased), func(t *testing.T) {
				// Lighter A (350 files, already populated -> 500 units) alongside heavier
				// fresh B (425 -> 575) and C (425 -> 575). Under LPT, B and C sort ahead
				// of A; A's 500 resident units must be pre-seeded BEFORE B and C admit so
				// B and C do not overlap while A is still live.
				a, ta := reviewOneTargetProgram(t, "/preseed/a", 350)
				b, tb := reviewOneTargetProgram(t, "/preseed/b", 425)
				c, tc := reviewOneTargetProgram(t, "/preseed/c", 425)
				// Populate A's single checker before RunPipeline.
				_, relA := a.TypeCheckerForFileExclusive(t.Context(), a.GetSourceFile(ta[0]))
				relA()
				if a.PopulatedCheckerCount() != 1 {
					t.Fatalf("expected 1 populated checker on A, got %d", a.PopulatedCheckerCount())
				}

				aStarted := make(chan struct{})
				markA := sync.OnceFunc(func() { close(aStarted) })
				releaseA := make(chan struct{})
				unblockA := sync.OnceFunc(func() { close(releaseA) })
				defer unblockA()
				var aFinished atomic.Bool
				var cStartedBeforeAFinished, overlapBC atomic.Bool
				rendezvous := make(chan struct{})

				ruleFor := func(sf *ast.SourceFile) []rule.ConfiguredRule {
					path := sf.FileName().AsString()
					return []rule.ConfiguredRule{{Name: "test/preseed", RequiresTypeInfo: true, Run: func(rule.RuleContext) rule.RuleListeners {
						switch path {
						case ta[0]:
							markA()
							if !ownerLeased {
								<-releaseA
								aFinished.Store(true)
							}
						case tb[0]:
							if ownerLeased {
								select {
								case rendezvous <- struct{}{}:
								case <-time.After(350 * time.Millisecond):
								}
							} else {
								// Wait for A to backfill alongside B, confirm C is still blocked,
								// then release A so A closes, unpins, and lets C run alongside B.
								select {
								case <-aStarted:
								case <-time.After(2 * time.Second):
									t.Error("A did not backfill alongside B")
								}
								time.Sleep(80 * time.Millisecond)
								unblockA()
								select {
								case rendezvous <- struct{}{}:
								case <-time.After(2 * time.Second):
								}
							}
						case tc[0]:
							if !ownerLeased && !aFinished.Load() {
								cStartedBeforeAFinished.Store(true)
							}
							select {
							case <-rendezvous:
								overlapBC.Store(true)
							case <-time.After(350 * time.Millisecond):
							}
						}
						return nil
					}}}
				}
				var rel ReleaseFunc
				if ownerLeased {
					rel = func() { runtime.KeepAlive(a) }
				}
				load := GenerationLoad{RootFileCount: 1200, TargetCount: 3, CheckerCount: 3, ElasticCheckers: true,
					Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
						return Generation{
							Native: NativeGeneration{
								Programs:         []*program.Program{a, b, c},
								TargetsByProgram: [][]string{ta, tb, tc},
								Cwd:              "/preseed",
								RulesForFile:     ruleFor,
							},
						}, rel, nil
					}}
				if _, err := RunPipeline(t.Context(), NewLintRequest(pipelinePlanProvider{plan: GenerationPlan{Loads: []GenerationLoad{load}}}, ObservationPolicy{ProgramExecution: ProgramPhases}, nil)); err != nil {
					t.Fatal(err)
				}
				if ownerLeased {
					if overlapBC.Load() {
						t.Fatal("owner-leased B and C overlapped while lighter already-populated A held 500 units")
					}
				} else {
					if cStartedBeforeAFinished.Load() {
						t.Fatal("C started before unpinned already-populated A finished and unpinned")
					}
					if !overlapBC.Load() {
						t.Fatal("C failed to start alongside B after unpinned A finished and released its 500 pre-seeded units")
					}
				}
			})
		}
	})

	t.Run("stop-on-syntax-refresh-shrinks-cpu-shards-and-ignores-zero-rule-targets", func(t *testing.T) {
		pinStandardTestMemoryBudget(t)
		prev := runtime.GOMAXPROCS(4)
		defer runtime.GOMAXPROCS(prev)

		// Part A: Static reclaimable Load 0 (CheckerCount hint 2, live pool 4) shrinks to
		// 1 checker during Load 1's Acquire; Load 0's estimates[0] must update 4 -> 1 so
		// Load 0 (1 shard) and Load 1 (3 shards) overlap on a 4-core host.
		ov0 := make(map[string]string, 64)
		names0 := make([]string, 0, 64)
		for i := range 64 {
			p := tspath.ResolvePath("/shrink-est/p0", fmt.Sprintf("f%03d.ts", i))
			names0 = append(names0, p)
			ov0[p] = fmt.Sprintf("export const v%d: number = %d;\n", i, i)
		}
		host0 := hostfs.CreateCompilerHost("/shrink-est/p0", hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), ov0))
		cfg0 := testLinterParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue}, names0, host0)
		raw0, err := hostfs.CreateProgramFromParsedConfigLenientWithCheckerPool(false, cfg0, host0, false, program.NewReclaimableCheckerPoolFactory(64, names0))
		if err != nil {
			t.Fatal(err)
		}
		p0 := program.NewFromCompiler(raw0)
		if p0.ConfiguredCheckerCount() != 4 {
			t.Fatalf("expected 4 initial configured slots on p0, got %d", p0.ConfiguredCheckerCount())
		}
		ov1 := make(map[string]string, 48)
		names1 := make([]string, 0, 48)
		for i := range 48 {
			p := tspath.ResolvePath("/shrink-est/p1", fmt.Sprintf("f%03d.ts", i))
			names1 = append(names1, p)
			ov1[p] = fmt.Sprintf("export const u%d: number = %d;\n", i, i)
		}
		host1 := hostfs.CreateCompilerHost("/shrink-est/p1", hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), ov1))
		three := 3
		cfg1 := testLinterParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue, Checkers: &three}, names1, host1)
		raw1, err := hostfs.CreateProgramFromParsedConfigLenient(false, cfg1, host1)
		if err != nil {
			t.Fatal(err)
		}
		p1 := program.NewFromCompiler(raw1)

		rendezvous := make(chan struct{})
		var overlapped atomic.Bool
		ruleFor := func(sf *ast.SourceFile) []rule.ConfiguredRule {
			path := sf.FileName().AsString()
			return []rule.ConfiguredRule{{Name: "test/shrink-est", RequiresTypeInfo: true, Run: func(rule.RuleContext) rule.RuleListeners {
				switch path {
				case names0[0]:
					select {
					case <-rendezvous:
						overlapped.Store(true)
					case <-time.After(400 * time.Millisecond):
					}
				case names1[0]:
					select {
					case rendezvous <- struct{}{}:
					case <-time.After(400 * time.Millisecond):
					}
				}
				return nil
			}}}
		}
		target := TargetProjection{ReadText: func(_ string, s ast.SourceFileLike) (string, error) { return s.Text(), nil }}
		loads := []GenerationLoad{
			{TargetCount: 1, RootFileCount: 64, CheckerCount: 2, ElasticCheckers: false, Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
				return Generation{Native: NativeGeneration{Programs: []*program.Program{p0}, TargetsByProgram: [][]string{names0[:1]}, Cwd: "/shrink-est", RulesForFile: ruleFor}, Target: target}, nil, nil
			}},
			{TargetCount: 1, RootFileCount: 48, CheckerCount: 3, ElasticCheckers: false, Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
				// Shrink p0 from 4 configured slots to 1 during Load 1 Acquire.
				p0.EnsureElasticCheckerPool()
				if p0.ConfiguredCheckerCount() != 1 {
					t.Errorf("expected p0 configuredCount=1 after shrink, got %d", p0.ConfiguredCheckerCount())
				}
				return Generation{Native: NativeGeneration{Programs: []*program.Program{p1}, TargetsByProgram: [][]string{names1[:1]}, Cwd: "/shrink-est", RulesForFile: ruleFor}, Target: target}, nil, nil
			}},
		}
		if _, err := RunPipeline(t.Context(), NewAutofixRequest(
			pipelinePlanProvider{plan: GenerationPlan{Loads: loads}},
			ObservationPolicy{ProgramExecution: ProgramPhases, Demand: ArtifactDemand{Native: rule.EditDemandAutofix}},
			AutofixPolicy{StopOnTargetSyntaxErrors: true},
			nil,
		)); err != nil {
			t.Fatal(err)
		}
		if !overlapped.Load() {
			t.Fatal("stale estimates[0]=4 blocked 3-shard Load 1 after p0 shrunk to 1 checker during preparation")
		}

		// Part B: Zero-rule target in non-elastic Load 1 sharing pool with elastic Load 0
		// must NOT force Load 0 to static under StopOnTargetSyntaxErrors=true.
		sharedP, _, sharedNames := reviewSharedPoolFixture(t, "/zero-rule-reconcile")
		nativeRules := []rule.ConfiguredRule{
			{Name: no_unsafe_assignment.NoUnsafeAssignmentRule.Name, Severity: rule.SeverityError, RequiresTypeInfo: true, Run: func(ctx rule.RuleContext) rule.RuleListeners {
				return no_unsafe_assignment.NoUnsafeAssignmentRule.Run(ctx, nil)
			}},
			{Name: no_unsafe_call.NoUnsafeCallRule.Name, Severity: rule.SeverityError, RequiresTypeInfo: true, Run: func(ctx rule.RuleContext) rule.RuleListeners {
				return no_unsafe_call.NoUnsafeCallRule.Run(ctx, nil)
			}},
		}
		zeroRuleLoads := []GenerationLoad{
			{TargetCount: 20, RootFileCount: len(sharedNames), CheckerCount: 2, ElasticCheckers: true, Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
				return Generation{Native: NativeGeneration{Programs: []*program.Program{sharedP}, TargetsByProgram: [][]string{sharedNames[:20]}, Cwd: "/", RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule { return nativeRules }}, Target: target}, nil, nil
			}},
			{TargetCount: 1, RootFileCount: len(sharedNames), CheckerCount: 2, ElasticCheckers: false, Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
				// Target file selected, but RulesForFile returns nil (zero native & zero plugin rules).
				return Generation{Native: NativeGeneration{Programs: []*program.Program{sharedP}, TargetsByProgram: [][]string{sharedNames[20:]}, Cwd: "/", RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule { return nil }}, Target: target}, nil, nil
			}},
		}
		if _, err := RunPipeline(t.Context(), NewAutofixRequest(
			pipelinePlanProvider{plan: GenerationPlan{Loads: zeroRuleLoads}},
			ObservationPolicy{ProgramExecution: ProgramPhases, Demand: ArtifactDemand{Native: rule.EditDemandAutofix}},
			AutofixPolicy{StopOnTargetSyntaxErrors: true},
			nil,
		)); err != nil {
			t.Fatal(err)
		}
		if !sharedP.CanRunElasticNativeLint() {
			t.Fatal("zero-rule non-elastic sibling falsely forced shared pool from elastic to static under StopOnTargetSyntaxErrors")
		}
	})

	t.Run("single-load-owner-zero-target-asts-and-demand-source-files-pinning", func(t *testing.T) {
		prev := runtime.GOMAXPROCS(2)
		defer runtime.GOMAXPROCS(prev)
		prevLimit := hostMemoryLimit
		hostMemoryLimit = func() sysmem.MemoryLimit { return sysmem.MemoryLimit{Bytes: 4 * gib, Known: true} }
		defer func() { hostMemoryLimit = prevLimit }()

		// Part A: Owner-leased zero-target uninitialized Program Z (1,000 files, populated=0 ->
		// 500 retained AST units) alongside B (425 -> 575) and C (425 -> 575).
		// 500 + 575 + 575 = 1,650 > 1,200 -> B and C must not overlap.
		z, _ := reviewOneTargetProgram(t, "/owner-zero-ast/z", 1000)
		b, tb := reviewOneTargetProgram(t, "/owner-zero-ast/b", 425)
		c, tc := reviewOneTargetProgram(t, "/owner-zero-ast/c", 425)
		if z.PopulatedCheckerCount() != 0 {
			t.Fatalf("expected uninitialized Z, got populated=%d", z.PopulatedCheckerCount())
		}
		rendezvousA := make(chan struct{})
		var overlapA atomic.Bool
		ruleForA := func(sf *ast.SourceFile) []rule.ConfiguredRule {
			path := sf.FileName().AsString()
			return []rule.ConfiguredRule{{Name: "test/owner-zero-ast", RequiresTypeInfo: true, Run: func(rule.RuleContext) rule.RuleListeners {
				switch path {
				case tb[0]:
					select {
					case rendezvousA <- struct{}{}:
					case <-time.After(350 * time.Millisecond):
					}
				case tc[0]:
					select {
					case <-rendezvousA:
						overlapA.Store(true)
					case <-time.After(350 * time.Millisecond):
					}
				}
				return nil
			}}}
		}
		loadA := GenerationLoad{RootFileCount: 1850, TargetCount: 2, CheckerCount: 3, ElasticCheckers: true, Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
			return Generation{
				Native: NativeGeneration{Programs: []*program.Program{z, b, c}, TargetsByProgram: [][]string{nil, tb, tc}, Cwd: "/owner-zero-ast", RulesForFile: ruleForA},
			}, func() { runtime.KeepAlive(z) }, nil
		}}
		if _, err := RunPipeline(t.Context(), NewLintRequest(pipelinePlanProvider{plan: GenerationPlan{Loads: []GenerationLoad{loadA}}}, ObservationPolicy{ProgramExecution: ProgramPhases}, nil)); err != nil {
			t.Fatal(err)
		}
		if overlapA.Load() {
			t.Fatal("B and C overlapped despite owner-leased zero-target Program Z retaining 1,000 parsed ASTs (500 units)")
		}

		// Part B: Request-owned single-load with Demand.SourceFiles=true.
		// A has 600 target files (weight 750 -> runs alone first, then retains 300 AST units
		// in Native.Files after close); B (425 -> 575) and C (425 -> 575) then total
		// 300 + 575 + 575 = 1,450 > 1,200 and must not overlap.
		ovP := make(map[string]string, 600)
		taAll := make([]string, 0, 600)
		for i := range 600 {
			p := tspath.ResolvePath("/sf-pin/a", fmt.Sprintf("f%03d.ts", i))
			taAll = append(taAll, p)
			ovP[p] = fmt.Sprintf("export const a%d: number = %d;\n", i, i)
		}
		hostP := hostfs.CreateCompilerHost("/sf-pin/a", hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), ovP))
		cfgP := testLinterParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue}, taAll, hostP)
		rawP, err := hostfs.CreateProgramFromParsedConfigLenientWithCheckerPool(false, cfgP, hostP, false, program.NewReclaimableCheckerPoolFactory(1, taAll[:1]))
		if err != nil {
			t.Fatal(err)
		}
		pA := program.NewFromCompiler(rawP)
		pB, tb2 := reviewOneTargetProgram(t, "/sf-pin/b", 425)
		pC, tc2 := reviewOneTargetProgram(t, "/sf-pin/c", 425)
		rendezvousB := make(chan struct{})
		var overlapB atomic.Bool
		ruleForB := func(sf *ast.SourceFile) []rule.ConfiguredRule {
			path := sf.FileName().AsString()
			return []rule.ConfiguredRule{{Name: "test/sf-pin", RequiresTypeInfo: true, Run: func(rule.RuleContext) rule.RuleListeners {
				switch path {
				case tb2[0]:
					select {
					case rendezvousB <- struct{}{}:
					case <-time.After(350 * time.Millisecond):
					}
				case tc2[0]:
					select {
					case <-rendezvousB:
						overlapB.Store(true)
					case <-time.After(350 * time.Millisecond):
					}
				}
				return nil
			}}}
		}
		loadB := GenerationLoad{RootFileCount: 1450, TargetCount: 602, CheckerCount: 3, ElasticCheckers: true, Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
			return Generation{
				Native: NativeGeneration{Programs: []*program.Program{pA, pB, pC}, TargetsByProgram: [][]string{taAll, tb2, tc2}, Cwd: "/sf-pin", RulesForFile: ruleForB},
			}, nil, nil
		}}
		if _, err := RunPipeline(t.Context(), NewLintRequest(pipelinePlanProvider{plan: GenerationPlan{Loads: []GenerationLoad{loadB}}}, ObservationPolicy{ProgramExecution: ProgramPhases, Demand: ArtifactDemand{SourceFiles: true}}, nil)); err != nil {
			t.Fatal(err)
		}
		if overlapB.Load() {
			t.Fatal("B and C overlapped despite Demand.SourceFiles=true retaining A's 600 target ASTs (300 units)")
		}
	})

	t.Run("fresh-non-reclaimable-and-prepopulated-static-preserve-concurrency-and-LPT", func(t *testing.T) {
		// Part A: 5 fresh unqueried non-reclaimable Programs (Checkers=1, 200 files -> 350 each;
		// total 1,750 > 1,200 on 4 GiB / 2 cores) must NOT pre-pin as populated; pairs (700 <= 1,200)
		// must run concurrently, and [Small(200), Small(200), Huge(900)] must run Huge first (LPT).
		prev := runtime.GOMAXPROCS(2)
		defer runtime.GOMAXPROCS(prev)
		prevLimit := hostMemoryLimit
		hostMemoryLimit = func() sysmem.MemoryLimit { return sysmem.MemoryLimit{Bytes: 4 * gib, Known: true} }
		defer func() { hostMemoryLimit = prevLimit }()

		makeNonReclaimable := func(root string, n int) (*program.Program, []string) {
			t.Helper()
			ov := make(map[string]string, n)
			names := make([]string, 0, n)
			for i := range n {
				p := tspath.ResolvePath(root, fmt.Sprintf("f%03d.ts", i))
				names = append(names, p)
				ov[p] = fmt.Sprintf("export const v%d: number = %d;\n", i, i)
			}
			host := hostfs.CreateCompilerHost(root, hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), ov))
			one := 1
			cfg := testLinterParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue, Checkers: &one}, names, host)
			raw, err := hostfs.CreateProgramFromParsedConfigLenient(false, cfg, host)
			if err != nil {
				t.Fatal(err)
			}
			return program.NewFromCompiler(raw), names[:1]
		}

		progs := make([]*program.Program, 5)
		targets := make([][]string, 5)
		for i := range 5 {
			progs[i], targets[i] = makeNonReclaimable(fmt.Sprintf("/nr-conc/p%d", i), 200)
		}
		var active, maxActive atomic.Int32
		ruleConc := func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{Name: "test/nr-conc", RequiresTypeInfo: true, Run: func(rule.RuleContext) rule.RuleListeners {
				cur := active.Add(1)
				for {
					prevMax := maxActive.Load()
					if cur <= prevMax || maxActive.CompareAndSwap(prevMax, cur) {
						break
					}
				}
				time.Sleep(60 * time.Millisecond)
				active.Add(-1)
				return nil
			}}}
		}
		loadConc := GenerationLoad{RootFileCount: 1000, TargetCount: 5, CheckerCount: 5, ElasticCheckers: false, Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
			return Generation{Native: NativeGeneration{Programs: progs, TargetsByProgram: targets, Cwd: "/nr-conc", RulesForFile: ruleConc}}, nil, nil
		}}
		if _, err := RunPipeline(t.Context(), NewLintRequest(pipelinePlanProvider{plan: GenerationPlan{Loads: []GenerationLoad{loadConc}}}, ObservationPolicy{ProgramExecution: ProgramPhases}, nil)); err != nil {
			t.Fatal(err)
		}
		if maxActive.Load() < 2 {
			t.Fatalf("fresh non-reclaimable Programs serialized (maxActive=%d, want >= 2)", maxActive.Load())
		}

		// Part B: Genuinely pre-populated static Programs [Small0(200), Small1(200), Huge(900)]
		// (total initialPinnedMem = 350 + 350 + 1050 = 1750 > 1200, weights = [0, 0, 0]):
		// must NOT serialize 1-by-1 (weight == 0 allocates 0 new checkers) AND must start
		// Huge ahead of Small1 via pinnedWeight LPT tie-break.
		s0, ts0 := makeNonReclaimable("/prepop-lpt/s0", 200)
		s1, ts1 := makeNonReclaimable("/prepop-lpt/s1", 200)
		huge, thuge := makeNonReclaimable("/prepop-lpt/huge", 900)
		for idx, pair := range []struct {
			p *program.Program
			f string
		}{{s0, ts0[0]}, {s1, ts1[0]}, {huge, thuge[0]}} {
			_, rel := pair.p.TypeCheckerForFileExclusive(t.Context(), pair.p.GetSourceFile(pair.f))
			rel()
			if pair.p.PopulatedCheckerCount() != 1 {
				t.Fatalf("program %d populated=%d, want 1", idx, pair.p.PopulatedCheckerCount())
			}
		}
		var popActive, popMaxActive atomic.Int32
		var orderMu sync.Mutex
		var startOrder []string
		rulePrepop := func(sf *ast.SourceFile) []rule.ConfiguredRule {
			path := sf.FileName().AsString()
			return []rule.ConfiguredRule{{Name: "test/prepop-lpt", RequiresTypeInfo: true, Run: func(rule.RuleContext) rule.RuleListeners {
				orderMu.Lock()
				startOrder = append(startOrder, path)
				orderMu.Unlock()
				cur := popActive.Add(1)
				for {
					prevMax := popMaxActive.Load()
					if cur <= prevMax || popMaxActive.CompareAndSwap(prevMax, cur) {
						break
					}
				}
				time.Sleep(80 * time.Millisecond)
				popActive.Add(-1)
				return nil
			}}}
		}
		loadPrepop := GenerationLoad{RootFileCount: 1300, TargetCount: 3, CheckerCount: 3, ElasticCheckers: false, Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
			return Generation{Native: NativeGeneration{
				Programs:         []*program.Program{s0, s1, huge},
				TargetsByProgram: [][]string{ts0, ts1, thuge},
				Cwd:              "/prepop-lpt",
				RulesForFile:     rulePrepop,
			}}, nil, nil
		}}
		if _, err := RunPipeline(t.Context(), NewLintRequest(pipelinePlanProvider{plan: GenerationPlan{Loads: []GenerationLoad{loadPrepop}}}, ObservationPolicy{ProgramExecution: ProgramPhases}, nil)); err != nil {
			t.Fatal(err)
		}
		if popMaxActive.Load() < 2 {
			t.Fatalf("pre-populated weight=0 static Programs serialized (maxActive=%d, want >= 2)", popMaxActive.Load())
		}
		if len(startOrder) != 3 || (startOrder[0] != thuge[0] && startOrder[1] != thuge[0]) {
			t.Fatalf("pre-populated Huge was not prioritized in first wave (order=%v)", startOrder)
		}
	})

	t.Run("shared-static-pool-across-loads-disables-shrink-in-progressive-mode", func(t *testing.T) {
		pinStandardTestMemoryBudget(t)
		prev := runtime.GOMAXPROCS(2)
		defer runtime.GOMAXPROCS(prev)

		// Build a 2-slot static reclaimable Program shared across two ReleaseFunc==nil
		// loads under NewProgressiveLintRequest (StopOnTargetSyntaxErrors=true).
		// On GOMAXPROCS=2, ordering [pluginLoad, nativeLoad] finishes pluginLoad's
		// pluginProgressiveAfterNative handoff BEFORE nativeLoad enters native lint;
		// ShrinkToAnchor must NOT run on the shared pool in either order.
		runSchedule := func(pluginFirst bool) ([]string, int) {
			p, _, names := reviewSharedPoolFixture(t, "/prog-shared-static")
			ov := make(map[string]string, len(names))
			for _, name := range names {
				ov[name] = p.GetSourceFile(name).Text()
			}
			host := hostfs.CreateCompilerHost("/prog-shared-static", hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), ov))
			two := 2
			cfg := testLinterParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue, Checkers: &two}, names, host)
			raw, err := hostfs.CreateProgramFromParsedConfigLenientWithCheckerPool(false, cfg, host, false, program.NewReclaimableCheckerPoolFactory(len(names), names))
			if err != nil {
				t.Fatal(err)
			}
			shared := program.NewFromCompiler(raw)
			if shared.ConfiguredCheckerCount() != 2 {
				t.Fatalf("expected 2 configured slots, got %d", shared.ConfiguredCheckerCount())
			}

			var nativeRules []rule.ConfiguredRule
			for _, r := range []rule.Rule{no_unsafe_assignment.NoUnsafeAssignmentRule, no_unsafe_call.NoUnsafeCallRule} {
				nativeRules = append(nativeRules, rule.ConfiguredRule{Name: r.Name, Severity: rule.SeverityError, RequiresTypeInfo: true, Run: func(ctx rule.RuleContext) rule.RuleListeners {
					return r.Run(ctx, nil)
				}})
			}
			pluginRuleFor := func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{
					{Name: "plugin/shared-static", Severity: rule.SeverityError, RequiresTypeInfo: true, IsEslintPluginRule: true},
				}
			}
			target := TargetProjection{ReadText: func(_ string, s ast.SourceFileLike) (string, error) { return s.Text(), nil }}
			nativeLoad := GenerationLoad{TargetCount: 20, RootFileCount: len(names), CheckerCount: 2, ElasticCheckers: false, Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
				return Generation{Native: NativeGeneration{Programs: []*program.Program{shared}, TargetsByProgram: [][]string{names[:20]}, Cwd: "/", RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule { return nativeRules }}, Target: target}, nil, nil
			}}
			pluginLoad := GenerationLoad{TargetCount: 1, RootFileCount: len(names), CheckerCount: 2, ElasticCheckers: false, Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
				return Generation{
					Native: NativeGeneration{Programs: []*program.Program{shared}, TargetsByProgram: [][]string{names[20:]}, Cwd: "/", RulesForFile: pluginRuleFor},
					Target: target,
					Plugin: &PluginGeneration{ConfigForFile: func(string) EslintPluginFileConfig { return EslintPluginFileConfig{TypeServices: true} }},
				}, nil, nil
			}}
			loads := []GenerationLoad{nativeLoad, pluginLoad}
			if pluginFirst {
				loads = []GenerationLoad{pluginLoad, nativeLoad}
			}
			pres := &pipelineProgressiveDiagnostics{}
			res, err := RunPipeline(t.Context(), NewProgressiveLintRequest(pipelinePlanProvider{plan: GenerationPlan{Loads: loads}}, ArtifactDemand{}, pres))
			if err != nil {
				t.Fatal(err)
			}
			if pres.run == nil {
				t.Fatal("expected deferred progressive plugin run")
			}
			configuredAfter := shared.ConfiguredCheckerCount()
			pres.run.Close()
			return sortedDiagnosticKeys(res.Observation.Native.Diagnostics), configuredAfter
		}

		diagNativeFirst, slotsNativeFirst := runSchedule(false)
		diagPluginFirst, slotsPluginFirst := runSchedule(true)
		if slotsNativeFirst != 2 || slotsPluginFirst != 2 {
			t.Fatalf("shared static pool shrunk across loads: nativeFirst=%d pluginFirst=%d, want 2", slotsNativeFirst, slotsPluginFirst)
		}
		if !slices.Equal(diagNativeFirst, diagPluginFirst) {
			t.Fatalf("schedule changed diagnostics on shared static progressive pool: nativeFirst=%v pluginFirst=%v", diagNativeFirst, diagPluginFirst)
		}
	})

	t.Run("mixed-prepopulated-and-fresh-drains-pinned-before-fresh-overshoot", func(t *testing.T) {
		prev := runtime.GOMAXPROCS(2)
		defer runtime.GOMAXPROCS(prev)
		prevLimit := hostMemoryLimit
		hostMemoryLimit = func() sysmem.MemoryLimit { return sysmem.MemoryLimit{Bytes: 4 * gib, Known: true} }
		defer func() { hostMemoryLimit = prevLimit }()

		// Case 1: Fully pre-populated A (850 files, Checkers=1 -> 1,000 pinned, weight=0)
		// alongside fresh B (850 files, Checkers=1 -> weight=1,000) on 4 GiB (memBudget=1,200).
		// A must drain and unpin BEFORE B starts so A and B never overlap at 2,000 > 1,200.
		makeNR := func(root string, n int) (*program.Program, []string) {
			t.Helper()
			ov := make(map[string]string, n)
			names := make([]string, 0, n)
			for i := range n {
				p := tspath.ResolvePath(root, fmt.Sprintf("f%03d.ts", i))
				names = append(names, p)
				ov[p] = fmt.Sprintf("export const v%d: number = %d;\n", i, i)
			}
			host := hostfs.CreateCompilerHost(root, hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), ov))
			one := 1
			cfg := testLinterParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue, Checkers: &one}, names, host)
			raw, err := hostfs.CreateProgramFromParsedConfigLenient(false, cfg, host)
			if err != nil {
				t.Fatal(err)
			}
			return program.NewFromCompiler(raw), names[:1]
		}
		a, ta := makeNR("/drain-pin/a", 850)
		b, tb := makeNR("/drain-pin/b", 850)
		weakChkA := func() weak.Pointer[checker.Checker] {
			chkA, relA := a.TypeCheckerForFileExclusive(t.Context(), a.GetSourceFile(ta[0]))
			defer relA()
			return weak.Make(chkA)
		}()

		rendezvous := make(chan struct{})
		var overlap, aAliveInB atomic.Bool
		var aDone atomic.Bool
		ruleFor := func(sf *ast.SourceFile) []rule.ConfiguredRule {
			path := sf.FileName().AsString()
			return []rule.ConfiguredRule{{Name: "test/drain-pin", RequiresTypeInfo: true, Run: func(rule.RuleContext) rule.RuleListeners {
				switch path {
				case ta[0]:
					select {
					case rendezvous <- struct{}{}:
					case <-time.After(250 * time.Millisecond):
					}
					aDone.Store(true)
				case tb[0]:
					runtime.GC()
					runtime.GC()
					aAliveInB.Store(weakChkA.Value() != nil)
					select {
					case <-rendezvous:
						overlap.Store(true)
					case <-time.After(250 * time.Millisecond):
					}
				}
				return nil
			}}}
		}
		load := GenerationLoad{RootFileCount: 1700, TargetCount: 2, CheckerCount: 2, ElasticCheckers: false, Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
			progA, progB := a, b
			a, b = nil, nil
			return Generation{Native: NativeGeneration{Programs: []*program.Program{progA, progB}, TargetsByProgram: [][]string{ta, tb}, Cwd: "/drain-pin", RulesForFile: ruleFor}}, nil, nil
		}}
		if _, err := RunPipeline(t.Context(), NewLintRequest(pipelinePlanProvider{plan: GenerationPlan{Loads: []GenerationLoad{load}}}, ObservationPolicy{ProgramExecution: ProgramPhases}, nil)); err != nil {
			t.Fatal(err)
		}
		if overlap.Load() || !aDone.Load() || aAliveInB.Load() {
			t.Fatalf("fresh B overshot memBudget before pre-populated A drained: overlap=%v aDone=%v aAliveInB=%v", overlap.Load(), aDone.Load(), aAliveInB.Load())
		}

		// Case 2: Partially pre-populated A (1 of 2 reclaimable checkers populated -> prePinned=600,
		// incremental weight=80 -> 680 <= 1,200) alongside fresh B (850 files -> weight=1,000).
		// A must drain before B starts so they never overlap at 1,680 > 1,200.
		ovPA := make(map[string]string, 450)
		namesPA := make([]string, 0, 450)
		for i := range 450 {
			p := tspath.ResolvePath("/drain-partial/a", fmt.Sprintf("f%03d.ts", i))
			namesPA = append(namesPA, p)
			ovPA[p] = fmt.Sprintf("export const v%d: number = %d;\n", i, i)
		}
		hostPA := hostfs.CreateCompilerHost("/drain-partial/a", hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), ovPA))
		cfgPA := testLinterParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue}, namesPA, hostPA)
		rawPA, err := hostfs.CreateProgramFromParsedConfigLenientWithCheckerPool(false, cfgPA, hostPA, false, program.NewReclaimableCheckerPoolFactory(17, namesPA[:17]))
		if err != nil {
			t.Fatal(err)
		}
		pA := program.NewFromCompiler(rawPA)
		// Populate 1 elastic checker on pA so PopulatedCheckerCount() == 1 while
		// static ConfiguredCheckerCount() == 2 (incremental = +80 on elastic/static).
		if !pA.RunElasticNativeLint(t.Context(), []*ast.SourceFile{pA.GetSourceFile(namesPA[0])}, program.ElasticNativeLintOptions{MaxCheckers: 1}, func() func(int, *checker.Checker) {
			return func(int, *checker.Checker) {}
		}) {
			t.Fatal("failed to warm partial pA")
		}
		pB, tpB := makeNR("/drain-partial/b", 850)
		rendezvous2 := make(chan struct{})
		var overlap2 atomic.Bool
		ruleFor2 := func(sf *ast.SourceFile) []rule.ConfiguredRule {
			path := sf.FileName().AsString()
			return []rule.ConfiguredRule{{Name: "test/drain-partial", RequiresTypeInfo: true, Run: func(rule.RuleContext) rule.RuleListeners {
				switch path {
				case namesPA[0]:
					select {
					case rendezvous2 <- struct{}{}:
					case <-time.After(250 * time.Millisecond):
					}
				case tpB[0]:
					select {
					case <-rendezvous2:
						overlap2.Store(true)
					case <-time.After(250 * time.Millisecond):
					}
				}
				return nil
			}}}
		}
		load2 := GenerationLoad{RootFileCount: 1300, TargetCount: 2, CheckerCount: 2, ElasticCheckers: true, Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
			return Generation{Native: NativeGeneration{Programs: []*program.Program{pA, pB}, TargetsByProgram: [][]string{namesPA[:1], tpB}, Cwd: "/drain-partial", RulesForFile: ruleFor2}}, nil, nil
		}}
		if _, err := RunPipeline(t.Context(), NewLintRequest(pipelinePlanProvider{plan: GenerationPlan{Loads: []GenerationLoad{load2}}}, ObservationPolicy{ProgramExecution: ProgramPhases}, nil)); err != nil {
			t.Fatal(err)
		}
		if overlap2.Load() {
			t.Fatal("fresh B overlapped with partially pre-populated A above memBudget")
		}

		// Case 3: Elastic helpers yield & stop scaling up when a queued weight==0,
		// pinnedWeight>0 task is blocked by activeWorkingMemLocked(), and solo
		// pinned-drain picks lower-weight partially pre-populated candidates ahead
		// of heavier fresh head when pinnedMem+cand.weight > memBudget.
		adm := newProgramAdmission(6, 2, 1200)
		adm.soloExtraMemBudget = 600
		adm.pinnedMem = 700
		resA := adm.reserveTaskWithWorkLocked(1, 4, 400, 100_000, false)
		resA.splitReservedElasticMem(200)
		resC := adm.reserveTaskWithWorkLocked(1, 1, 50, 10_000, false)
		adm.pending = []scheduledProgramTask{{index: 2, estimate: 1, maxCheckers: 1, weight: 0, pinnedWeight: 700}}
		h1, ok1 := resA.claimElasticChecker(200, false)
		h2, ok2 := resA.claimElasticChecker(200, false)
		if !ok1 || !ok2 {
			t.Fatalf("expected 2 initial helpers while maxPrograms full: ok1=%v ok2=%v", ok1, ok2)
		}
		resC.close()
		// Now activeUnits=1, activeWorkingMem=600, B needs 600+700=1300 > 1200:
		// A must NOT claim a 3rd helper and h1 must yield to unblock B.
		if _, ok3 := resA.claimElasticChecker(200, false); ok3 {
			t.Fatal("elastic unit scaled up while queued weight=0 pinned task B was blocked by activeWorkingMem")
		}
		if !h1.TryYield() {
			t.Fatal("elastic helper failed to yield to unblock queued weight=0 pinned task B")
		}
		h2.Release()
		resA.close()

		// Solo pinned-drain fallback when no pinned candidate fits inside memBudget:
		// [B(1000, pin=0), A1(240, pin=600), A2(240, pin=600)] with pinnedMem=1200, memBudget=1200.
		admSolo := newProgramAdmission(4, 2, 1200)
		admSolo.pinnedMem = 1200
		queue := []scheduledProgramTask{
			{index: 0, estimate: 1, maxCheckers: 1, weight: 1000, pinnedWeight: 0},
			{index: 1, estimate: 1, maxCheckers: 1, weight: 240, pinnedWeight: 600},
			{index: 2, estimate: 1, maxCheckers: 1, weight: 240, pinnedWeight: 600},
		}
		admSolo.mu.Lock()
		pickedIdx, pickedRes, okPick := admSolo.selectNextWithHeapLocked(&queue, false)
		admSolo.mu.Unlock()
		if !okPick || pickedIdx != 1 {
			t.Fatalf("solo pinned-drain picked idx=%d ok=%v, want idx=1 (A1 at 1,440 instead of B at 2,200)", pickedIdx, okPick)
		}
		pickedRes.close()
	})
}
