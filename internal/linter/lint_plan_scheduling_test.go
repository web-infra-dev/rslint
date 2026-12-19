package linter

import (
	"context"
	"fmt"
	"math"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	"github.com/web-infra-dev/rslint/internal/linter/sysmem"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule/typeglobals"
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
	// Verify smooth host burst cap scaling across RAM and CPU tiers (no cliff at 17 GiB).
	if got := burstCapForHost(18, constrainedSoloExtraCheckerBudget); got != 0 {
		t.Fatalf("burstCapForHost(18, 4GiB) = %d, want 0", got)
	}
	if got := burstCapForHost(18, standardSoloExtraCheckerBudget); got != 0 {
		t.Fatalf("burstCapForHost(18, 8GiB) = %d, want 0", got)
	}
	if got := burstCapForHost(18, midSoloExtraCheckerBudget); got != 8 {
		t.Fatalf("burstCapForHost(18, 16GiB) = %d, want 8", got)
	}
	if got := burstCapForHost(32, soloExtraCheckerMemoryBudget(sysmem.MemoryLimit{Bytes: 17 * gib, Known: true})); got != 8 {
		t.Fatalf("burstCapForHost(32, 17GiB) = %d, want 8 (no cliff above 16GiB)", got)
	}
	if got := burstCapForHost(32, soloExtraCheckerMemoryBudget(sysmem.MemoryLimit{Bytes: 32 * gib, Known: true})); got != 8 {
		t.Fatalf("burstCapForHost(32, 32GiB) = %d, want 8", got)
	}
	if got := burstCapForHost(32, soloExtraCheckerMemoryBudget(sysmem.MemoryLimit{Bytes: 40 * gib, Known: true})); got != 12 {
		t.Fatalf("burstCapForHost(32, 40GiB) = %d, want 12", got)
	}
	if got := burstCapForHost(32, maxSoloExtraCheckerBudget); got != 16 {
		t.Fatalf("burstCapForHost(32, 64GiB) = %d, want 16", got)
	}
	if got := burstCapForHost(64, maxSoloExtraCheckerBudget); got != 16 {
		t.Fatalf("burstCapForHost(64, 64GiB) = %d, want 16", got)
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
		{sysmem.MemoryLimit{Bytes: 4 * gib, Known: true}, constrainedSoloExtraCheckerBudget},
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
		fs := admission.fairShareReserveLocked(active, 0)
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
		heavyShare := admission.fairShareReserveLocked(heavy, 0).targetShare
		medShare := admission.fairShareReserveLocked(med, 0).targetShare
		smallShare := admission.fairShareReserveLocked(small, 0).targetShare
		tinyShare := admission.fairShareReserveLocked(tiny, 0).targetShare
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
		if share := admission.fairShareReserveLocked(med, 0).targetShare; share != 4 {
			t.Fatalf("MaxInt64 remainingWork fair share = %d, want 4", share)
		}
		hc1.Release()
		mc1.Release()

		// Verify highest-averages eliminates rounding discontinuity on near-equal workloads:
		// 1) [99_999, 100_000] on 4 cores -> [2, 2] (not [1, 3]).
		adm4 := newProgramAdmission(4, 4, 3600)
		a0 := adm4.reserveTaskWithWorkLocked(1, 4, 300, 99_999, false)
		a1 := adm4.reserveTaskWithWorkLocked(1, 4, 300, 100_000, false)
		if s0, s1 := adm4.fairShareReserveLocked(a0, 0).targetShare, adm4.fairShareReserveLocked(a1, 0).targetShare; s0 != 2 || s1 != 2 {
			t.Fatalf("[99_999, 100_000] on 4c = (%d,%d), want (2,2)", s0, s1)
		}
		a0.close()
		a1.close()

		// 2) [375_000, 400_000] on 6 cores -> [3, 3] (not [2, 4]).
		adm6 := newProgramAdmission(6, 4, 3600)
		b0 := adm6.reserveTaskWithWorkLocked(1, 4, 300, 375_000, false)
		b1 := adm6.reserveTaskWithWorkLocked(1, 4, 300, 400_000, false)
		if s0, s1 := adm6.fairShareReserveLocked(b0, 0).targetShare, adm6.fairShareReserveLocked(b1, 0).targetShare; s0 != 3 || s1 != 3 {
			t.Fatalf("[375k, 400k] on 6c = (%d,%d), want (3,3)", s0, s1)
		}
		b0.close()
		b1.close()

		// 3) [1000, 600, 600] on 6 cores -> [2, 2, 2] (minimax completion = 500, not [4, 1, 1]).
		adm6b := newProgramAdmission(6, 4, 3600)
		m0 := adm6b.reserveTaskWithWorkLocked(1, 4, 300, 1000, false)
		m1 := adm6b.reserveTaskWithWorkLocked(1, 4, 300, 600, false)
		m2 := adm6b.reserveTaskWithWorkLocked(1, 4, 300, 600, false)
		if s0, s1, s2 := adm6b.fairShareReserveLocked(m0, 0).targetShare, adm6b.fairShareReserveLocked(m1, 0).targetShare, adm6b.fairShareReserveLocked(m2, 0).targetShare; s0 != 2 || s1 != 2 || s2 != 2 {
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
	canAdmitSecondWhileElasticPluginOpen := adm.canFitLocked(800, false, false)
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
	//    expectedElasticCap=4 gives each 500-file load initial weight 650+240=890
	//    (890+890=1780 > memBudget=1650, so Load 1 waits at t=0). Because
	//    shrinkCheckersAfterNative never runs in PluginAfterNativeJoined, Load 0
	//    must stay static (890) rather than refunding its 240 reserve (which
	//    would drop to 650+890=1540 <= 1650 and admit Load 1 while Load 0 lazily
	//    initializes all 4 checkers during plugin IPC).
	runtime.GOMAXPROCS(16)
	progAfter0, namesAfter0 := buildProgram("/elastic-plugin-after-native-0", 500)
	progAfter1, namesAfter1 := buildProgram("/elastic-plugin-after-native-1", 500)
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
			ElasticCheckers: true,
			Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
				return Generation{
					Native: NativeGeneration{
						Programs:         []*program.Program{progAfter0},
						TargetsByProgram: [][]string{namesAfter0},
						Cwd:              "/elastic-plugin-after-native-0",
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
			ElasticCheckers: true,
			Acquire: func(context.Context) (Generation, ReleaseFunc, error) {
				if !afterPluginClosed.Load() {
					afterLoad1AdmittedEarly.Store(true)
				}
				return Generation{
					Native: NativeGeneration{
						Programs:         []*program.Program{progAfter1},
						TargetsByProgram: [][]string{namesAfter1},
						Cwd:              "/elastic-plugin-after-native-1",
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
	defer cancelAfter()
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
		t.Fatal("timed out waiting for PluginAfterNativeJoined typed plugin dispatch")
	}
	time.Sleep(100 * time.Millisecond)
	close(releaseAfter)
	if err := <-afterDone; err != nil {
		t.Fatalf("RunPipeline(PluginAfterNativeJoined): %v", err)
	}
	if afterLoad1AdmittedEarly.Load() {
		t.Fatal("load 1 admitted during PluginAfterNativeJoined typed-plugin session (unshrunk 4-checker pool was unbudgeted)")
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
	// commitStaticFallbackCheckers must charge active static checkers into
	// memWeight + staticExtraCheckerMem and refund only unused reserve headroom.
	adm := newProgramAdmission(16, 4, defaultProgramMemoryBudget) // memBudget = 1650

	// 1) Exact match: reserve=240, fallback needs 240 -> private stays 890,
	//    staticExtraCheckerMem=240, second 890-weight program cannot fit.
	rExact := adm.reserveTaskLocked(1, 4, 650+240, false)
	rExact.splitReservedElasticMem(240)
	rExact.commitStaticFallbackCheckers(240)
	adm.mu.Lock()
	exactMem := adm.memUsedLocked()
	exactFitsSecond := adm.canFitLocked(890, false, false)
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
	rSurplus.commitStaticFallbackCheckers(80)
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
	rDeficit.commitStaticFallbackCheckers(240)
	adm.mu.Lock()
	deficitMem := adm.memUsedLocked()
	deficitFitsSecond := adm.canFitLocked(890, false, false)
	adm.mu.Unlock()
	if deficitMem != 890 || deficitFitsSecond {
		t.Fatalf("deficit fallback: mem=%d fitsSecond=%v, want 890/false", deficitMem, deficitFitsSecond)
	}
	rDeficit.close()

	// 4) Zero static checkers (skipped plugin-only elastic load): refunds all 240.
	rZero := adm.reserveTaskLocked(1, 4, 650+240, false)
	rZero.splitReservedElasticMem(240)
	rZero.commitStaticFallbackCheckers(0)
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
