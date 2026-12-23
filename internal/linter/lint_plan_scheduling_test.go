package linter

import (
	"context"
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

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	"github.com/web-infra-dev/rslint/internal/linter/sysmem"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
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
						reservation.downgradeTypedAfterNative(1, 0, 0)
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
			held = append(held, admission.reserveLocked(1, 300, 0, false))
		}
		defer func() {
			for _, res := range held {
				res.close()
			}
		}()
		q := newScheduledProgramQueue([]scheduledProgramTask{
			{index: 4, estimate: 1, weight: 600},
			{index: 5, estimate: 1, weight: 10},
		}, false)
		if _, res, ok := admission.selectNextFromQueueLocked(q); ok || res != nil {
			t.Fatal("selectNextFromQueueLocked admitted a backfill task while all Program slots were occupied")
		}
		if q.remaining != 2 || q.tasks[0].skipped != 0 {
			t.Fatalf("full Program slots touched queue state: remaining=%d skipped=%d", q.remaining, q.tasks[0].skipped)
		}
	})

	t.Run("shard-slots-full", func(t *testing.T) {
		admission := newProgramAdmission(4, 4, 1650)
		held := admission.reserveLocked(4, 300, 0, false)
		defer held.close()

		q := newScheduledProgramQueue([]scheduledProgramTask{
			{index: 1, estimate: 1, weight: 1500},
			{index: 2, estimate: 1, weight: 10},
		}, false)
		if _, res, ok := admission.selectNextFromQueueLocked(q); ok || res != nil {
			t.Fatal("selectNextFromQueueLocked admitted a backfill task while all shard slots were occupied")
		}
		if q.remaining != 2 || q.tasks[0].skipped != 0 {
			t.Fatalf("full shard slots touched queue state: remaining=%d skipped=%d", q.remaining, q.tasks[0].skipped)
		}
	})
}

func BenchmarkWeightedProgramAdmissionSlotsFull(b *testing.B) {
	admission := newProgramAdmission(16, 4, 1650)
	var held []*programReservation
	for range 4 {
		held = append(held, admission.reserveLocked(1, 300, 0, false))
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
	q := newScheduledProgramQueue(pending, false)

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if _, _, ok := admission.selectNextFromQueueLocked(q); ok {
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
		{sysmem.MemoryLimit{Bytes: 24 * gib, Known: true}, 12, 3100, 4},
		{sysmem.MemoryLimit{Bytes: 32 * gib, Known: true}, 16, 3600, 5},
		{sysmem.MemoryLimit{Bytes: 48 * gib, Known: true}, 18, 4800, 6},
		{sysmem.MemoryLimit{Bytes: 64 * gib, Known: true}, 4, 2600, 4},
		{sysmem.MemoryLimit{Bytes: 64 * gib, Known: true}, 18, 6000, 6},
		{sysmem.MemoryLimit{Bytes: 96 * gib, Known: true}, 18, 7200, 6},
		{sysmem.MemoryLimit{Bytes: math.MaxUint64, Known: true}, 18, 7200, 6},
	}
	for _, tc := range cases {
		gotBudget, gotProg := computeProgramSchedulingLimits(tc.limit, tc.procs)
		if gotBudget != tc.wantBudget || gotProg != tc.wantMaxProg {
			t.Errorf("computeProgramSchedulingLimits(%+v, procs=%d) = (%d, %d), want (%d, %d)",
				tc.limit, tc.procs, gotBudget, gotProg, tc.wantBudget, tc.wantMaxProg)
		}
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

func TestComputeSchedulingLimitsSymmetricRAMAndCPUMonotonicity(t *testing.T) {
	ramTiers := []sysmem.MemoryLimit{
		{Bytes: 0, Known: true},
		{Bytes: 2 * gib, Known: true},
		{Bytes: 4 * gib, Known: true},
		{Bytes: 8 * gib, Known: true},
		{Bytes: 16 * gib, Known: true},
		{Bytes: 32 * gib, Known: true},
		{Bytes: 48 * gib, Known: true},
		{Bytes: 64 * gib, Known: true},
		{Bytes: 96 * gib, Known: true},
		{Bytes: math.MaxUint64, Known: true},
	}
	cpuTiers := []int{-1, 0, 1, 2, 3, 4, 6, 8, 12, 16, 32, math.MaxInt / 2, math.MaxInt}

	for r, ram := range ramTiers {
		for c, cpu := range cpuTiers {
			got := computeSchedulingLimits(ram, cpu)
			if got.memBudget <= 0 || got.maxPrograms <= 0 || got.maxActiveCheckers < 4 {
				t.Fatalf("computeSchedulingLimits(%+v, cpu=%d) = %+v, invalid non-positive limit", ram, cpu, got)
			}
			if r > 0 {
				prev := computeSchedulingLimits(ramTiers[r-1], cpu)
				if got.memBudget < prev.memBudget || got.maxPrograms < prev.maxPrograms || got.maxActiveCheckers < prev.maxActiveCheckers {
					t.Fatalf("RAM monotonicity violated at (%+v, cpu=%d): %+v < %+v", ram, cpu, got, prev)
				}
			}
			if c > 0 {
				prev := computeSchedulingLimits(ram, cpuTiers[c-1])
				if got.memBudget < prev.memBudget || got.maxPrograms < prev.maxPrograms || got.maxActiveCheckers < prev.maxActiveCheckers {
					t.Fatalf("CPU monotonicity violated at (%+v, cpu=%d): %+v < %+v", ram, cpu, got, prev)
				}
			}
		}
	}

	// Verify 4-core high-RAM container bounds (matches 4-vCPU CI runners on big hosts).
	p4 := computeSchedulingLimits(sysmem.MemoryLimit{Bytes: 64 * gib, Known: true}, 4)
	if p4.memBudget != standardProgramMemoryBudget || p4.maxPrograms != 4 || p4.maxActiveCheckers != 8 {
		t.Fatalf("64 GiB / 4 cores = %+v, want budget=%d maxPrograms=4 maxActiveCheckers=8", p4, standardProgramMemoryBudget)
	}
	p8 := computeSchedulingLimits(sysmem.MemoryLimit{Bytes: 64 * gib, Known: true}, 8)
	if p8.maxActiveCheckers != standardMaxActiveCheckers {
		t.Fatalf("64 GiB / 8 cores maxActiveCheckers = %d, want %d", p8.maxActiveCheckers, standardMaxActiveCheckers)
	}
}

func TestProgramAdmissionActiveCheckersCapReconciliationAndDowngrade(t *testing.T) {
	t.Run("enforces maxActiveCheckers and backfills checker-free work", func(t *testing.T) {
		firstStarted := make(chan struct{})
		syntaxRan := make(chan struct{}, 1)
		releaseFirst := make(chan struct{})
		unblockFirst := sync.OnceFunc(func() { close(releaseFirst) })
		finished := make(chan struct{})
		t.Cleanup(func() {
			unblockFirst()
			joinProgramAdmissionTestWorker(t, finished)
		})

		admission := newProgramAdmission(16, 4, 4000)
		admission.maxActiveCheckers = 4
		var active, peak atomic.Int32

		go func() {
			defer close(finished)
			admission.runWithThinRootsAndCheckers(
				[]int{4, 4, 1},
				[]int{1000, 900, 100},
				[]int{4, 4, 0},
				nil,
				func(index int, _ *programReservation) {
					if index == 2 {
						syntaxRan <- struct{}{}
						return
					}
					cur := active.Add(4)
					for {
						prev := peak.Load()
						if cur <= prev || peak.CompareAndSwap(prev, cur) {
							break
						}
					}
					defer active.Add(-4)
					if index == 0 {
						close(firstStarted)
						<-releaseFirst
					}
				},
			)
		}()

		select {
		case <-firstStarted:
		case <-time.After(5 * time.Second):
			t.Fatal("first typed unit did not start")
		}
		select {
		case <-syntaxRan:
		case <-time.After(5 * time.Second):
			t.Fatal("checker-free unit should backfill while maxActiveCheckers is full")
		}
		unblockFirst()
		joinProgramAdmissionTestWorker(t, finished)
		if got := peak.Load(); got != 4 {
			t.Fatalf("peak concurrent active checkers = %d, want 4", got)
		}
	})

	t.Run("finishBuildWithASTsAndCheckers and downgradeTypedAfterNative release reclaimed slots", func(t *testing.T) {
		secondEntered := make(chan struct{}, 1)
		thirdEntered := make(chan struct{}, 1)
		releaseAll := make(chan struct{})
		unblockAll := sync.OnceFunc(func() { close(releaseAll) })
		finished := make(chan struct{})
		t.Cleanup(func() {
			unblockAll()
			joinProgramAdmissionTestWorker(t, finished)
		})

		admission := newProgramAdmission(16, 4, 4000)
		admission.maxActiveCheckers = 5

		go func() {
			defer close(finished)
			admission.runWithThinRootsAndCheckers(
				[]int{4, 3, 4},
				[]int{1000, 900, 800},
				[]int{4, 3, 4},
				nil,
				func(index int, reservation *programReservation) {
					switch index {
					case 0:
						// Shrinks 4 -> 2 post-build, waking index 1 (3 checkers -> total 5).
						reservation.finishBuildWithASTsAndCheckers(1000, nil, 2)
						<-secondEntered
						// Reclaim 1 checker on typed-plugin downgrade -> total 4; still blocks index 2 (4+4 > 5).
						reservation.downgradeTypedAfterNative(1, 1, 0)
						<-releaseAll
					case 1:
						secondEntered <- struct{}{}
						// Releases all 3 checkers on syntax-only plugin downgrade -> total 1; wakes index 2 (1+4 <= 5).
						// Without index 0's typed-plugin release (2+4 > 5), index 2 could not enter.
						reservation.downgradeAfterNative(1, 100)
						<-releaseAll
					case 2:
						thirdEntered <- struct{}{}
					}
				},
			)
		}()

		select {
		case <-thirdEntered:
		case <-time.After(5 * time.Second):
			t.Fatal("third unit did not start after earlier checker slots were released")
		}
		unblockAll()
		joinProgramAdmissionTestWorker(t, finished)
		if admission.activeCheckers != 0 {
			t.Fatalf("admission.activeCheckers after run = %d, want 0", admission.activeCheckers)
		}
	})

	t.Run("oversized checker load still makes forward progress when activeUnits == 0", func(t *testing.T) {
		admission := newProgramAdmission(16, 4, 4000)
		admission.maxActiveCheckers = 4
		ran := 0
		admission.runWithThinRootsAndCheckers(
			[]int{8},
			[]int{500},
			[]int{8},
			nil,
			func(_ int, res *programReservation) {
				ran++
				// Verify close is idempotent and nil-safe even if called early.
				res.close()
				res.close()
			},
		)
		var nilRes *programReservation
		nilRes.close()
		if ran != 1 || admission.activeCheckers != 0 || admission.activeUnits != 0 || admission.shards != 0 {
			t.Fatalf("ran=%d activeCheckers=%d activeUnits=%d shards=%d, want 1/0/0/0",
				ran, admission.activeCheckers, admission.activeUnits, admission.shards)
		}
	})
}

func createMultithreadedTestProgram(
	t *testing.T,
	dir string,
	sourceFiles map[string]string,
	compilerOptions string,
) (*compiler.Program, map[string]string) {
	t.Helper()
	overlay := make(map[string]string, len(sourceFiles)+1)
	filesJSON := make([]string, 0, len(sourceFiles))
	paths := make(map[string]string, len(sourceFiles))
	for name, content := range sourceFiles {
		full := tspath.ResolvePath(dir, name)
		overlay[full] = content
		paths[name] = full
		filesJSON = append(filesJSON, fmt.Sprintf("%q", name))
	}
	slices.Sort(filesJSON)
	overlay[tspath.ResolvePath(dir, "tsconfig.json")] = fmt.Sprintf(
		`{"compilerOptions":%s,"files":[%s]}`,
		compilerOptions,
		strings.Join(filesJSON, ","),
	)
	fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), overlay)
	cp, err := hostfs.CreateProgram(false, fsys, dir, "tsconfig.json", hostfs.CreateCompilerHost(dir, fsys))
	if err != nil {
		t.Fatalf("CreateProgram(%s): %v", dir, err)
	}
	return cp, paths
}

func TestRunPipelineEnforcesMaxActiveCheckersOnLowCoreHosts(t *testing.T) {
	prevLimit := hostMemoryLimit
	hostMemoryLimit = func() sysmem.MemoryLimit {
		return sysmem.MemoryLimit{Bytes: 64 * gib, Known: true}
	}
	t.Cleanup(func() { hostMemoryLimit = prevLimit })

	// 2 cores => cpuActiveCheckersCap(2) = 4, even on a 64 GiB host.
	prevProcs := runtime.GOMAXPROCS(2)
	t.Cleanup(func() { runtime.GOMAXPROCS(prevProcs) })

	firstEntered := make(chan struct{})
	secondEntered := make(chan struct{}, 1)
	releaseFirst := make(chan struct{})
	unblockFirst := sync.OnceFunc(func() { close(releaseFirst) })
	finished := make(chan struct{})
	t.Cleanup(func() {
		unblockFirst()
		joinProgramAdmissionTestWorker(t, finished)
	})

	var active, peak atomic.Int32
	loads := make([]GenerationLoad, 2)
	for i := range loads {
		idx := i
		cp, paths := createMultithreadedTestProgram(
			t,
			fmt.Sprintf("/virtual-lowcore-%d", idx),
			map[string]string{
				"a.ts": "export const a = 1;",
				"b.ts": "export const b = 2;",
				"c.ts": "export const c = 3;",
				"d.ts": "export const d = 4;",
			},
			`{"noLib":true,"types":[]}`,
		)
		progs := wrapTestPrograms(cp)
		if got := progs[0].ConfiguredCheckerCount(); got != 4 {
			t.Fatalf("4-file multithreaded Program ConfiguredCheckerCount() = %d, want 4", got)
		}
		targetPath := paths["a.ts"]
		loads[i] = GenerationLoad{
			TargetCount:   1,
			RootFileCount: 4,
			CheckerCount:  4,
			Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
				// Return a nil ReleaseFunc (matching CLI GenerationLoads) so
				// ready(1) drops load 0's active shards from 4 -> 1 < limit(2),
				// leaving maxActiveCheckers == 4 as the sole gate blocking load 1.
				return Generation{
					Native: NativeGeneration{
						Programs:         progs,
						TargetsByProgram: [][]string{{targetPath}},
						RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
							return []rule.ConfiguredRule{{
								Name: "native/hold",
								Run: func(rule.RuleContext) rule.RuleListeners {
									cur := active.Add(1)
									for {
										prev := peak.Load()
										if cur <= prev || peak.CompareAndSwap(prev, cur) {
											break
										}
									}
									defer active.Add(-1)
									if idx == 0 {
										close(firstEntered)
										<-releaseFirst
									} else {
										secondEntered <- struct{}{}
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
		t.Fatal("first load did not enter")
	}
	select {
	case <-secondEntered:
		t.Fatal("second 4-checker load admitted concurrently despite GOMAXPROCS=2 maxActiveCheckers=4")
	case <-time.After(30 * time.Millisecond):
	}
	unblockFirst()
	if err := <-done; err != nil {
		t.Fatalf("RunPipeline: %v", err)
	}
	if got := peak.Load(); got != 1 {
		t.Fatalf("peak concurrent 4-checker loads on GOMAXPROCS=2 = %d, want 1", got)
	}
}

func TestRunLinterPreloadedMultithreadedProgramsRespectFileCountCheckerCap(t *testing.T) {
	prevLimit := hostMemoryLimit
	hostMemoryLimit = func() sysmem.MemoryLimit {
		return sysmem.MemoryLimit{Bytes: 64 * gib, Known: true}
	}
	t.Cleanup(func() { hostMemoryLimit = prevLimit })

	// 2 cores => maxActiveCheckers = 4, maxPrograms = 2.
	prevProcs := runtime.GOMAXPROCS(2)
	t.Cleanup(func() { runtime.GOMAXPROCS(prevProcs) })

	t.Run("two 1-file multithreaded noLib programs overlap because each pool has 1 checker", func(t *testing.T) {
		cpA, pathsA := createMultithreadedTestProgram(t, "/virtual-1file-a", map[string]string{"a.ts": "export const a = 1;"}, `{"noLib":true,"types":[]}`)
		cpB, pathsB := createMultithreadedTestProgram(t, "/virtual-1file-b", map[string]string{"b.ts": "export const b = 2;"}, `{"noLib":true,"types":[]}`)
		progs := wrapTestPrograms(cpA, cpB)
		for i, p := range progs {
			if got := p.ConfiguredCheckerCount(); got != 1 {
				t.Fatalf("1-file program[%d].ConfiguredCheckerCount() = %d, want 1", i, got)
			}
		}

		bothEntered := make(chan struct{})
		markBoth := sync.OnceFunc(func() { close(bothEntered) })
		release := make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		finished := make(chan struct{})
		t.Cleanup(func() {
			unblock()
			joinProgramAdmissionTestWorker(t, finished)
		})

		var active, peak atomic.Int32
		plan, err := PrepareLintPlan(PrepareLintPlanOptions{
			Programs:         progs,
			TargetsByProgram: [][]string{{pathsA["a.ts"]}, {pathsB["b.ts"]}},
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name:             "native/typed-hold",
					RequiresTypeInfo: true,
					Run: func(rule.RuleContext) rule.RuleListeners {
						cur := active.Add(1)
						for {
							prev := peak.Load()
							if cur <= prev || peak.CompareAndSwap(prev, cur) {
								break
							}
						}
						if cur == 2 {
							markBoth()
						}
						<-release
						active.Add(-1)
						return nil
					},
				}}
			},
		})
		if err != nil {
			t.Fatalf("PrepareLintPlan: %v", err)
		}

		done := make(chan error, 1)
		go func() {
			defer close(finished)
			_, runErr := RunLinter(RunLinterOptions{
				LintPlan: plan,
				Consumer: rule.DiagnosticConsumer{Report: func(rule.RuleDiagnostic) {}},
			})
			done <- runErr
		}()

		select {
		case <-bothEntered:
		case <-time.After(5 * time.Second):
			t.Fatal("two 1-file multithreaded programs did not run concurrently under maxActiveCheckers=4")
		}
		unblock()
		if err := <-done; err != nil {
			t.Fatalf("RunLinter: %v", err)
		}
		if got := peak.Load(); got != 2 {
			t.Fatalf("peak concurrent 1-file programs = %d, want 2", got)
		}
	})

	t.Run("two 4-file multithreaded programs serialize under maxActiveCheckers=4", func(t *testing.T) {
		files := map[string]string{
			"a.ts": "export const a = 1;",
			"b.ts": "export const b = 2;",
			"c.ts": "export const c = 3;",
			"d.ts": "export const d = 4;",
		}
		cpA, pathsA := createMultithreadedTestProgram(t, "/virtual-4file-a", files, `{"noLib":true,"types":[]}`)
		cpB, pathsB := createMultithreadedTestProgram(t, "/virtual-4file-b", files, `{"noLib":true,"types":[]}`)
		progs := wrapTestPrograms(cpA, cpB)
		for i, p := range progs {
			if got := p.ConfiguredCheckerCount(); got != 4 {
				t.Fatalf("4-file program[%d].ConfiguredCheckerCount() = %d, want 4", i, got)
			}
		}

		firstEntered := make(chan struct{})
		secondEntered := make(chan struct{}, 1)
		releaseFirst := make(chan struct{})
		unblockFirst := sync.OnceFunc(func() { close(releaseFirst) })
		finished := make(chan struct{})
		t.Cleanup(func() {
			unblockFirst()
			joinProgramAdmissionTestWorker(t, finished)
		})

		var active, peak atomic.Int32
		plan, err := PrepareLintPlan(PrepareLintPlanOptions{
			Programs:         progs,
			TargetsByProgram: [][]string{{pathsA["a.ts"]}, {pathsB["a.ts"]}},
			GetRulesForFile: func(sf *ast.SourceFile) []rule.ConfiguredRule {
				isFirst := sf.FileName().AsString() == pathsA["a.ts"]
				return []rule.ConfiguredRule{{
					Name:             "native/typed-hold",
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
						if isFirst {
							close(firstEntered)
							<-releaseFirst
						} else {
							secondEntered <- struct{}{}
						}
						return nil
					},
				}}
			},
		})
		if err != nil {
			t.Fatalf("PrepareLintPlan: %v", err)
		}

		done := make(chan error, 1)
		go func() {
			defer close(finished)
			_, runErr := RunLinter(RunLinterOptions{
				LintPlan: plan,
				Consumer: rule.DiagnosticConsumer{Report: func(rule.RuleDiagnostic) {}},
			})
			done <- runErr
		}()

		select {
		case <-firstEntered:
		case <-time.After(5 * time.Second):
			t.Fatal("first 4-file program did not enter")
		}
		select {
		case <-secondEntered:
			t.Fatal("second 4-file program admitted concurrently despite maxActiveCheckers=4")
		case <-time.After(30 * time.Millisecond):
		}
		unblockFirst()
		if err := <-done; err != nil {
			t.Fatalf("RunLinter: %v", err)
		}
		if got := peak.Load(); got != 1 {
			t.Fatalf("peak concurrent 4-file programs = %d, want 1", got)
		}
	})
}

func TestRunPipelineReconcilesDefaultPoolCheckersForSmallProjects(t *testing.T) {
	prevLimit := hostMemoryLimit
	hostMemoryLimit = func() sysmem.MemoryLimit {
		return sysmem.MemoryLimit{Bytes: 64 * gib, Known: true}
	}
	t.Cleanup(func() { hostMemoryLimit = prevLimit })

	// 3 cores => maxActiveCheckers = 5, maxPrograms = 3.
	// Two 1-file default-pool projects (like streamed --type-check / AllDeclared)
	// each reserve 4 checkers pre-load, then reconcile to 1 after construction
	// so 1 + 4 <= 5 allows both to run concurrently.
	prevProcs := runtime.GOMAXPROCS(3)
	t.Cleanup(func() { runtime.GOMAXPROCS(prevProcs) })

	bothEntered := make(chan struct{})
	markBoth := sync.OnceFunc(func() { close(bothEntered) })
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	finished := make(chan struct{})
	t.Cleanup(func() {
		unblock()
		joinProgramAdmissionTestWorker(t, finished)
	})

	var active, peak atomic.Int32
	loads := make([]GenerationLoad, 2)
	for i := range loads {
		idx := i
		cp, paths := createMultithreadedTestProgram(
			t,
			fmt.Sprintf("/virtual-alldeclared-%d", idx),
			map[string]string{"a.ts": "export const a = 1;"},
			`{"noLib":true,"types":[]}`,
		)
		progs := wrapTestPrograms(cp)
		if got := progs[0].ConfiguredCheckerCount(); got != 1 {
			t.Fatalf("1-file default-pool Program ConfiguredCheckerCount() = %d, want 1", got)
		}
		targetPath := paths["a.ts"]
		loads[i] = GenerationLoad{
			TargetCount:   1,
			RootFileCount: 1,
			CheckerCount:  4,
			Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
				return Generation{
					Native: NativeGeneration{
						Programs:         progs,
						TargetsByProgram: [][]string{{targetPath}},
						RulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
							return []rule.ConfiguredRule{{
								Name:             "native/typed-hold",
								RequiresTypeInfo: true,
								Run: func(rule.RuleContext) rule.RuleListeners {
									cur := active.Add(1)
									for {
										prev := peak.Load()
										if cur <= prev || peak.CompareAndSwap(prev, cur) {
											break
										}
									}
									if cur == 2 {
										markBoth()
									}
									<-release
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
	case <-bothEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("two 1-file default-pool loads did not overlap after post-load checker reconciliation")
	}
	unblock()
	if err := <-done; err != nil {
		t.Fatalf("RunPipeline: %v", err)
	}
	if got := peak.Load(); got != 2 {
		t.Fatalf("peak concurrent 1-file default-pool loads = %d, want 2", got)
	}
}

func TestProgramAdmissionQueueBackfillUniformAndMixedQueues(t *testing.T) {
	t.Run("skips impossible scan when checker slots full and still backfills checker-free", func(t *testing.T) {
		admission := newProgramAdmission(16, 4, 4000)
		admission.maxActiveCheckers = 4
		held := admission.reserveLocked(1, 100, 4, false)
		defer held.close()

		pending := make([]scheduledProgramTask, 0, 4097)
		for i := range 4096 {
			pending = append(pending, scheduledProgramTask{index: i, estimate: 1, weight: 100, checkers: 4})
		}
		q := newScheduledProgramQueue(pending, true)
		if _, res, ok := admission.selectNextFromQueueLocked(q); ok || res != nil {
			t.Fatal("selectNextFromQueueLocked admitted a 4-checker task while maxActiveCheckers=4 was full")
		}

		pending = append(pending, scheduledProgramTask{index: 4096, estimate: 1, weight: 100, checkers: 0})
		q = newScheduledProgramQueue(pending, true)
		idx, res, ok := admission.selectNextFromQueueLocked(q)
		if !ok || res == nil || idx != 4096 {
			t.Fatalf("selectNextFromQueueLocked backfill = (idx=%d, ok=%v), want (4096, true)", idx, ok)
		}
		res.close()
		if _, res2, ok2 := admission.selectNextFromQueueLocked(q); ok2 || res2 != nil {
			t.Fatal("selectNextFromQueueLocked admitted a 4-checker task after sole 0-checker task ran")
		}
	})

	t.Run("mixed 4-checker and 1-checker queue jumps directly to eligible bucket in LPT order", func(t *testing.T) {
		admission := newProgramAdmission(16, 4, 4000)
		admission.maxActiveCheckers = 5
		const half = 2048
		pending := make([]scheduledProgramTask, 0, 2*half)
		for i := range half {
			pending = append(pending, scheduledProgramTask{index: i, estimate: 1, weight: 259, checkers: 4})
		}
		for i := range half {
			pending = append(pending, scheduledProgramTask{index: half + i, estimate: 1, weight: 151, checkers: 1})
		}
		q := newScheduledProgramQueue(pending, true)
		// Drain the entire mixed queue in alternating (4-checker + 1-checker backfill)
		// pairs, verifying exact LPT backfill selection and bucket cursor advancement.
		for pair := range half {
			idx4, res4, ok4 := admission.selectNextFromQueueLocked(q)
			if !ok4 || idx4 != pair {
				t.Fatalf("pair %d: heavy head = (idx=%d, ok=%v), want (%d, true)", pair, idx4, ok4, pair)
			}
			idx1, res1, ok1 := admission.selectNextFromQueueLocked(q)
			if !ok1 || idx1 != half+pair {
				t.Fatalf("pair %d: 1-checker backfill = (idx=%d, ok=%v), want (%d, true)", pair, idx1, ok1, half+pair)
			}
			res1.close()
			res4.close()
		}
		if q.remaining != 0 {
			t.Fatalf("queue remaining = %d, want 0", q.remaining)
		}
	})

	t.Run("same-bucket memory-limited backfill skips consumed ranges without dropping heavier heads", func(t *testing.T) {
		for _, indexed := range []bool{true, false} {
			name := "unbucketed"
			if indexed {
				name = "bucketed"
			}
			t.Run(name, func(t *testing.T) {
				admission := newProgramAdmission(16, 4, 1200)
				if indexed {
					admission.maxActiveCheckers = 8
				}
				const half = 2048
				pending := make([]scheduledProgramTask, 0, 2*half)
				for i := range half {
					pending = append(pending, scheduledProgramTask{index: i, estimate: 1, weight: 650, checkers: 4})
				}
				for i := range half {
					pending = append(pending, scheduledProgramTask{index: half + i, estimate: 1, weight: 400, checkers: 4})
				}
				q := newScheduledProgramQueue(pending, indexed)
				for pair := range half {
					idxHeavy, resHeavy, okHeavy := admission.selectNextFromQueueLocked(q)
					if !okHeavy || idxHeavy != pair {
						t.Fatalf("pair %d: heavy head = (idx=%d, ok=%v), want (%d, true)", pair, idxHeavy, okHeavy, pair)
					}
					idxLight, resLight, okLight := admission.selectNextFromQueueLocked(q)
					if !okLight || idxLight != half+pair {
						t.Fatalf("pair %d: light backfill = (idx=%d, ok=%v), want (%d, true)", pair, idxLight, okLight, half+pair)
					}
					resLight.close()
					resHeavy.close()
				}
				if q.remaining != 0 {
					t.Fatalf("queue remaining = %d, want 0", q.remaining)
				}
			})
		}
	})
}

func BenchmarkWeightedProgramAdmissionSameBucketMemoryBackfill(b *testing.B) {
	const half = 2048
	base := make([]scheduledProgramTask, 0, 2*half)
	for i := range half {
		base = append(base, scheduledProgramTask{index: i, estimate: 1, weight: 650, checkers: 4})
	}
	for i := range half {
		base = append(base, scheduledProgramTask{index: half + i, estimate: 1, weight: 400, checkers: 4})
	}

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		admission := newProgramAdmission(16, 4, 1200)
		admission.maxActiveCheckers = 8
		tasks := slices.Clone(base)
		q := newScheduledProgramQueue(tasks, true)
		for range half {
			_, resH, okH := admission.selectNextFromQueueLocked(q)
			_, resL, okL := admission.selectNextFromQueueLocked(q)
			if !okH || !okL {
				b.Fatal("expected heavy + light pair admission")
			}
			resL.close()
			resH.close()
		}
	}
}

func BenchmarkWeightedProgramAdmissionCheckerSlotsFull(b *testing.B) {
	admission := newProgramAdmission(16, 4, 4000)
	admission.maxActiveCheckers = 4
	held := admission.reserveLocked(1, 100, 4, false)
	defer held.close()
	pending := make([]scheduledProgramTask, 0, 4096)
	for i := range 4096 {
		pending = append(pending, scheduledProgramTask{index: i, estimate: 1, weight: 100, checkers: 4})
	}
	q := newScheduledProgramQueue(pending, true)

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if _, _, ok := admission.selectNextFromQueueLocked(q); ok {
			b.Fatal("unexpected admission while checker slots full")
		}
	}
}

func BenchmarkWeightedProgramAdmissionMixedQueueBackfill(b *testing.B) {
	const half = 2048
	base := make([]scheduledProgramTask, 0, 2*half)
	for i := range half {
		base = append(base, scheduledProgramTask{index: i, estimate: 1, weight: 259, checkers: 4})
	}
	for i := range half {
		base = append(base, scheduledProgramTask{index: half + i, estimate: 1, weight: 151, checkers: 1})
	}

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		admission := newProgramAdmission(16, 4, 4000)
		admission.maxActiveCheckers = 5
		tasks := slices.Clone(base)
		q := newScheduledProgramQueue(tasks, true)
		for range half {
			_, res4, ok4 := admission.selectNextFromQueueLocked(q)
			_, res1, ok1 := admission.selectNextFromQueueLocked(q)
			if !ok4 || !ok1 {
				b.Fatal("expected heavy + light pair admission")
			}
			res1.close()
			res4.close()
		}
	}
}
