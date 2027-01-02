package linter

import (
	"cmp"
	"context"
	"errors"
	"math"
	"runtime"
	"runtime/metrics"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
)

// lintExecution owns private, consumable task slots. The immutable plan and
// producer slices are borrowed only during preparation, never during execution.
// Closing a task drops our references without modifying its Program or ASTs.
type lintExecution struct {
	ctx                      context.Context
	programs                 []*programLintPlan
	typeCheckPrograms        []*program.Program
	autofixRecorder          *autofixObservationRecorder
	options                  programRunOptions
	completePrograms         bool
	typeCheck                bool
	projectTypeCheckSources  bool
	retainedPluginPrograms   []*program.Program
	retainProgramsUntilClose bool
}

func prepareLintExecution(opts RunLinterOptions, mode ProgramExecution, projectTypeCheckSources bool) (*lintExecution, error) {
	return prepareLintExecutionWithAutofix(opts, mode, projectTypeCheckSources, nil, nil)
}

func prepareLintExecutionWithAutofix(
	opts RunLinterOptions,
	mode ProgramExecution,
	projectTypeCheckSources bool,
	autofixCache *autofixNativeCache,
	targetPath func(string) string,
) (*lintExecution, error) {
	if !opts.Consumer.Demand.IsValid() {
		return nil, errors.New("linter: invalid native edit demand")
	}
	if opts.LintPlan != nil && opts.TypeCheckOnlyPrograms != nil {
		return nil, errTypeCheckOnlyProgramsWithPlan
	}
	execution := &lintExecution{
		completePrograms:        mode == ProgramComplete,
		typeCheck:               opts.TypeCheck,
		projectTypeCheckSources: projectTypeCheckSources,
		options: programRunOptions{
			Cwd:                  opts.Cwd,
			CollectExecutedRules: true,
			SingleThreaded:       opts.SingleThreaded,
			Timing:               opts.Timing,
		},
	}
	if opts.LintPlan != nil {
		if err := validateProgramsInPlan(opts.LintPlan); err != nil {
			return nil, err
		}
		if autofixCache != nil && opts.Timing == nil && !execution.completePrograms {
			execution.autofixRecorder = autofixCache.beginObservation(
				opts.LintPlan,
				opts.Cwd,
				opts.TypeCheck,
				opts.Consumer.Demand,
				targetPath,
			)
		}
		recorder := execution.autofixRecorder
		execution.programs = make([]*programLintPlan, 0, len(opts.LintPlan.programs))
		for progIdx, plan := range opts.LintPlan.programs {
			var slot *autofixProgramSlot
			if recorder != nil && recorder.programs[progIdx].record != nil {
				slot = &recorder.programs[progIdx]
			}
			if opts.TypeCheck && !execution.completePrograms && plan.program.CanProvideProgramDiagnostics() {
				if slot != nil && slot.reuseProject {
					execution.typeCheckPrograms = append(execution.typeCheckPrograms, nil)
				} else {
					execution.typeCheckPrograms = append(execution.typeCheckPrograms, plan.program)
				}
				if recorder != nil {
					recorder.typeCheckProgramSlots = append(recorder.typeCheckProgramSlots, slot)
				}
			}
			// Zero-target Programs need a native task slot only in ProgramComplete
			// when that slot also owns their program diagnostics. Skipping them
			// otherwise lets phased type-check release zero-target Programs early.
			if len(plan.files) == 0 && execution.typeCheckWork(plan.program) == 0 {
				continue
			}
			// Only the task container is private. Its files and rules remain
			// immutable shared content, including when a caller reuses the plan.
			task := plan
			execution.programs = append(execution.programs, &task)
			if recorder != nil {
				recorder.programSlots = append(recorder.programSlots, slot)
			}
		}
	} else if opts.TypeCheck {
		if err := validatePrograms(opts.TypeCheckOnlyPrograms); err != nil {
			return nil, err
		}
		for _, sourceProgram := range opts.TypeCheckOnlyPrograms {
			if sourceProgram.CanProvideProgramDiagnostics() {
				execution.typeCheckPrograms = append(execution.typeCheckPrograms, sourceProgram)
			}
		}
	}
	return execution, nil
}

func validateProgramsInPlan(plan *LintPlan) error {
	for _, task := range plan.programs {
		if err := validateProgram(task.program); err != nil {
			return err
		}
	}
	return nil
}

func (e *lintExecution) close() {
	clear(e.programs)
	e.programs = nil
	clear(e.typeCheckPrograms)
	e.typeCheckPrograms = nil
	clear(e.retainedPluginPrograms)
	e.retainedPluginPrograms = nil
	e.options.diagnosticCollector = nil
	if e.autofixRecorder != nil {
		clear(e.autofixRecorder.programSlots)
		e.autofixRecorder.programSlots = nil
		e.autofixRecorder.typeCheckProgramSlots = nil
		e.autofixRecorder = nil
	}
}

func (e *lintExecution) typeCheckWork(source *program.Program) int {
	if e.completePrograms && e.typeCheck && source.CanProvideProgramDiagnostics() {
		return programCheckerHint(source)
	}
	return 0
}

func (e *lintExecution) run(consumer rule.DiagnosticConsumer) (*LintResult, [][]collectedTypeCheckDiagnostic) {
	defer e.close()
	result := &LintResult{ExecutedRules: make(map[string]struct{})}
	programResults := make([]programLintResult, len(e.programs))
	var typeResults [][]collectedTypeCheckDiagnostic
	// Phased execution collects program-wide TypeScript diagnostics before
	// native lint rules so shared checker caches observe source-order checks
	// first (matching --type-check-only / tsc). Type-check-only also uses this
	// path without imposing native scheduling on its independent work.
	programs := e.typeCheckPrograms
	recorder := e.autofixRecorder
	var typeCheckSlots []*autofixProgramSlot
	var programSlots []*autofixProgramSlot
	if recorder != nil {
		typeCheckSlots = recorder.typeCheckProgramSlots
		programSlots = recorder.programSlots
		recorder.typeCheckProgramSlots = nil
		recorder.programSlots = nil
	}
	e.typeCheckPrograms = nil
	if len(programs) > 0 {
		hasActiveTypeCheck := false
		for _, prog := range programs {
			if prog != nil {
				hasActiveTypeCheck = true
				break
			}
		}
		if hasActiveTypeCheck {
			retainsAllPrograms := e.retainProgramsUntilClose
			var retainedPrograms []bool
			if !retainsAllPrograms && (len(e.programs) > 0 || len(e.retainedPluginPrograms) > 0) {
				retained := make(map[*program.Program]struct{}, len(e.programs)+len(e.retainedPluginPrograms))
				for index, task := range e.programs {
					if task == nil || task.program == nil {
						continue
					}
					if index < len(programSlots) && programSlots[index] != nil && programSlots[index].reuseProject {
						continue
					}
					retained[task.program] = struct{}{}
				}
				for _, prog := range e.retainedPluginPrograms {
					if prog != nil {
						retained[prog] = struct{}{}
					}
				}
				if len(retained) > 0 {
					retainedPrograms = make([]bool, len(programs))
					for i, prog := range programs {
						if prog != nil {
							_, retainedPrograms[i] = retained[prog]
						}
					}
				}
			}
			typeResults = runTypeCheckAcrossPrograms(typeCheckRequest{
				Ctx:                e.ctx,
				Programs:           programs,
				SingleThreaded:     e.options.SingleThreaded,
				ProjectSources:     e.projectTypeCheckSources,
				CheckCheckerBudget: e.options.reservation == nil,
				Reservation:        e.options.reservation,
				RetainsAllPrograms: retainsAllPrograms,
				RetainedPrograms:   retainedPrograms,
			})
		} else {
			clear(programs)
			typeResults = make([][]collectedTypeCheckDiagnostic, len(programs))
		}

	}
	if len(e.programs) > 0 {
		if e.completePrograms && e.typeCheck {
			typeResults = make([][]collectedTypeCheckDiagnostic, len(e.programs))
		}
		runProgram := func(index int, reservation *programReservation) {
			task := e.programs[index]
			e.programs[index] = nil
			var slot *autofixProgramSlot
			if index < len(programSlots) {
				slot = programSlots[index]
				programSlots[index] = nil
			}
			defer func() { *task = programLintPlan{} }()
			if slot != nil && slot.reuseProject {
				reservation.ready(0)
				if e.options.diagnosticCollector != nil {
					buf := shardDiagnosticBuffer{collector: e.options.diagnosticCollector}
					for fileIdx := range task.files {
						currFile := task.files[fileIdx].file
						for _, cached := range slot.record.files[fileIdx].diagnostics {
							buf.add(cached.materialize(currFile))
						}
					}
					buf.flush()
				} else {
					for fileIdx := range task.files {
						currFile := task.files[fileIdx].file
						for _, cached := range slot.record.files[fileIdx].diagnostics {
							consumer.Report(cached.materialize(currFile))
						}
					}
				}
				programResults[index] = programLintResult{
					lintedFileCount: int32(len(task.files)),
					executedRules:   cloneExecutedRuleSet(slot.record.executedRules),
				}
				return
			}
			// Reserve process checker memory before instantiating lazy TypeScript
			// checkers so concurrent Programs sharing external .d.ts ASTs still
			// stay within the process checker memory budget.
			preceding := e.typeCheckWork(task.program)
			if reservation != nil {
				if reservation.parent == nil {
					perChecker, configuredCount := program.EstimatedCheckerMemoryBytes(task.program)
					reserveCount := configuredCount
					if preceding == 0 {
						reserveCount = planActiveCheckerSlotCount(task, slot, configuredCount)
					}
					if reserveCount > 0 && perChecker > 0 {
						reserveBytes := cappedMulUint64(reserveCount, perChecker, math.MaxUint64)
						if err := reservation.acquireProgramCheckerMemory(e.ctx, task.program, reserveBytes, perChecker); err != nil {
							return
						}
					}
				} else if preceding == 0 && reservation.needsSlotTighten {
					// Child admission used a cold upper bound without partitioning
					// the checker pool. Now that this Program is admitted, resolve
					// its exact active slots and release any excess upper-bound
					// reservation before materializing checkers.
					perChecker, configuredCount := program.EstimatedCheckerMemoryBytes(task.program)
					if perChecker > 0 && configuredCount > 1 {
						exactSlots := planActiveCheckerSlotCount(task, slot, configuredCount)
						exactBytes := cappedMulUint64(exactSlots, perChecker, math.MaxUint64)
						reservation.tightenProgramCheckerMemory(exactBytes)
					}
				}
			}
			// Collect program diagnostics before native lint rules acquire
			// checkers so rule-driven out-of-order type queries cannot shift or
			// suppress TypeScript diagnostics on the shared checker.
			if preceding > 0 {
				tcWorkers := 0
				if e.options.SingleThreaded {
					tcWorkers = 1
					if reservation != nil {
						reservation.claimShards(1)
					}
				} else if reservation != nil {
					tcWorkers = reservation.claimShards(preceding)
				}
				func() {
					completed := false
					if reservation != nil {
						defer func() {
							if !completed {
								reservation.releaseWorkers()
							}
						}()
					}
					typeResults[index] = runTypeCheckForProgramWithWorkers(e.ctx, task.program, e.projectTypeCheckSources, tcWorkers)
					completed = true
				}()
			}
			options := e.options
			options.reservation = reservation
			programResults[index] = runLintRulesInProgramWithAutofix(task, options, consumer, slot)
			if slot != nil {
				slot.finishProgram(task.program, programResults[index].executedRules)
			}
		}
		if len(e.programs) == 1 && len(programs) <= 1 && e.options.reservation != nil {
			// Loading already acquired this reservation for a single-Program
			// generation. Transfer its progress notifications directly to the
			// native shards instead of admitting twice. Multi-Program phased
			// loads whose remaining native work shrank to 1 still route through
			// the child path below so Phase 2 reacquires bounded shard capacity
			// after Phase 1 released its child shards.
			var singleProg *program.Program
			if e.programs[0] != nil {
				singleProg = e.programs[0].program
			}
			releaseSingleAfterNative := !e.retainProgramsUntilClose &&
				len(e.retainedPluginPrograms) > 0 &&
				singleProg != nil &&
				!slices.Contains(e.retainedPluginPrograms, singleProg)
			clear(e.retainedPluginPrograms)
			e.retainedPluginPrograms = nil
			runProgram(0, e.options.reservation)
			if releaseSingleAfterNative {
				e.options.reservation.releaseProgramCheckerMemory(singleProg)
			}
		} else if e.options.reservation != nil {
			// Multi-Program GenerationLoad shares an outer admission
			// reservation: gate each sibling Program on available shard and
			// per-Program checker memory capacity through the outer admission
			// controller so concurrent children never oversubscribe GOMAXPROCS
			// or checkerMemBudget, while releasing completed Programs' checker
			// reservations when they are not retained for plugins or an owner.
			outer := e.options.reservation
			type childProgramState struct {
				remaining atomic.Int32
				taskCount int
				admitted  int
				slots     activeCheckerSlotSet
			}
			type childProgramPlan struct {
				shardEstimate     int
				upperBoundSlots   int
				perChecker        uint64
				preceding         int
				state             *childProgramState
				retainAfterNative bool
				reused            bool
			}
			childPlans := make([]childProgramPlan, len(e.programs))
			anyRetainedAfterNative := e.retainProgramsUntilClose
			{
				var pluginRetained map[*program.Program]struct{}
				if !e.retainProgramsUntilClose && len(e.retainedPluginPrograms) > 0 {
					pluginRetained = make(map[*program.Program]struct{}, len(e.retainedPluginPrograms))
					for _, prog := range e.retainedPluginPrograms {
						if prog != nil {
							pluginRetained[prog] = struct{}{}
						}
					}
				}
				clear(e.retainedPluginPrograms)
				e.retainedPluginPrograms = nil
				stateByProg := make(map[*program.Program]*childProgramState, len(e.programs))
				for index, task := range e.programs {
					if task == nil || task.program == nil {
						childPlans[index].reused = true
						continue
					}
					var slot *autofixProgramSlot
					if index < len(programSlots) {
						slot = programSlots[index]
					}
					if slot != nil && slot.reuseProject {
						childPlans[index].reused = true
						continue
					}
					prog := task.program
					perChecker, configuredCount := program.EstimatedCheckerMemoryBytes(prog)
					state := stateByProg[prog]
					if state == nil {
						state = &childProgramState{
							slots: activeCheckerSlotSet{maxCount: configuredCount},
						}
						stateByProg[prog] = state
					}
					state.remaining.Add(1)
					state.taskCount++
					preceding := e.typeCheckWork(prog)
					hasNativeWork := preceding > 0
					if !hasNativeWork {
						for fileIdx := range task.files {
							if task.files[fileIdx].rules != nil && len(task.files[fileIdx].rules.native) > 0 {
								hasNativeWork = true
								break
							}
						}
					}
					shardEstimate := 0
					if hasNativeWork {
						shardEstimate = max(1, max(estimateProgramLintShards(task, outer.admission.limit), preceding))
					}
					upperBoundSlots := 0
					if perChecker > 0 && configuredCount > 0 {
						if preceding > 0 {
							upperBoundSlots = configuredCount
						} else {
							upperBoundSlots = planActiveTypedFileUpperBound(task, slot, configuredCount)
						}
					}
					retainChild := e.retainProgramsUntilClose
					if !retainChild && pluginRetained != nil {
						_, retainChild = pluginRetained[prog]
					}
					if retainChild {
						anyRetainedAfterNative = true
					}
					childPlans[index] = childProgramPlan{
						shardEstimate:     shardEstimate,
						upperBoundSlots:   upperBoundSlots,
						perChecker:        perChecker,
						preceding:         preceding,
						state:             state,
						retainAfterNative: retainChild,
					}
				}
				// Drop temporary program-keyed maps before executing children so
				// completed Programs and their checkers become GC-eligible as soon
				// as their budget is released.
			}
			admitChild := func(index int, plan childProgramPlan) (*programReservation, error) {
				var prog *program.Program
				if !plan.reused && e.programs[index] != nil {
					prog = e.programs[index].program
				}
				var slot *autofixProgramSlot
				if index < len(programSlots) {
					slot = programSlots[index]
				}
				targetBytes := cappedMulUint64(plan.upperBoundSlots, plan.perChecker, math.MaxUint64)
				resolvedOnDispatch := false
				if !plan.reused && plan.state != nil && plan.perChecker > 0 && plan.state.admitted > 0 {
					// prog is already admitted by an earlier task; resolve exact
					// slots before acquiring any incremental checker delta.
					if plan.preceding > 0 {
						plan.state.slots.active = plan.state.slots.maxCount
					} else {
						plan.state.slots.addPlan(e.programs[index], slot)
					}
					targetBytes = cappedMulUint64(plan.state.slots.active, plan.perChecker, math.MaxUint64)
					resolvedOnDispatch = true
				}
				child, err := outer.acquireChildProgram(e.ctx, prog, plan.shardEstimate, targetBytes, plan.perChecker)
				if err != nil {
					return nil, err
				}
				if !plan.reused && plan.state != nil {
					plan.state.admitted++
					if !resolvedOnDispatch && plan.perChecker > 0 {
						if plan.state.taskCount > 1 {
							if plan.preceding > 0 {
								plan.state.slots.active = plan.state.slots.maxCount
							} else {
								plan.state.slots.addPlan(e.programs[index], slot)
							}
							if plan.preceding == 0 {
								exactBytes := cappedMulUint64(plan.state.slots.active, plan.perChecker, math.MaxUint64)
								child.tightenProgramCheckerMemory(exactBytes)
							}
						} else if plan.preceding == 0 && plan.upperBoundSlots > 1 && child.acquiredCheckerBytes > 0 && prog != nil && prog.HasReclaimableCheckerPool() {
							child.needsSlotTighten = true
						}
					}
				}
				return child, nil
			}
			outer.beginChildPrograms(len(e.programs))
			defer outer.endChildProgramsReleasing(!anyRetainedAfterNative)
			drainRemaining := func(start int) {
				for idx := start; idx < len(e.programs); idx++ {
					plan := childPlans[idx]
					childPlans[idx] = childProgramPlan{}
					task := e.programs[idx]
					e.programs[idx] = nil
					if !plan.reused && !plan.retainAfterNative && task != nil && task.program != nil &&
						plan.state != nil && plan.state.remaining.Add(-1) == 0 {
						outer.releaseProgramCheckerMemory(task.program)
					}
				}
			}
			if e.options.SingleThreaded {
				dispatched := 0
				defer func() { drainRemaining(dispatched) }()
				for index := range e.programs {
					if e.ctx != nil && e.ctx.Err() != nil {
						break
					}
					plan := childPlans[index]
					childPlans[index] = childProgramPlan{}
					dispatched = index + 1
					child, err := admitChild(index, plan)
					if err != nil {
						if !plan.reused && !plan.retainAfterNative && e.programs[index] != nil && e.programs[index].program != nil &&
							plan.state != nil && plan.state.remaining.Add(-1) == 0 {
							outer.releaseProgramCheckerMemory(e.programs[index].program)
						}
						break
					}
					func() {
						defer func() {
							release := !plan.reused && !plan.retainAfterNative && plan.state != nil && plan.state.remaining.Add(-1) == 0
							child.finishChildReleasing(release)
						}()
						runProgram(index, child)
					}()
				}
			} else {
				var wg sync.WaitGroup
				var panics workerPanic
				dispatched := 0
				for index := range e.programs {
					if (e.ctx != nil && e.ctx.Err() != nil) || panics.aborted.Load() {
						break
					}
					plan := childPlans[index]
					childPlans[index] = childProgramPlan{}
					dispatched = index + 1
					child, err := admitChild(index, plan)
					if err != nil {
						if !plan.reused && !plan.retainAfterNative && e.programs[index] != nil && e.programs[index].program != nil &&
							plan.state != nil && plan.state.remaining.Add(-1) == 0 {
							outer.releaseProgramCheckerMemory(e.programs[index].program)
						}
						break
					}
					if panics.aborted.Load() {
						release := !plan.reused && !plan.retainAfterNative && plan.state != nil && plan.state.remaining.Add(-1) == 0
						child.finishChildReleasing(release)
						break
					}
					taskIndex := index
					taskReused := plan.reused
					taskRetain := plan.retainAfterNative
					taskState := plan.state
					wg.Add(1)
					go func() {
						defer wg.Done()
						defer func() {
							release := !taskReused && !taskRetain && taskState != nil && taskState.remaining.Add(-1) == 0
							child.finishChildReleasing(release)
						}()
						panics.run(func() { runProgram(taskIndex, child) })
					}()
				}
				wg.Wait()
				drainRemaining(dispatched)
				panics.rethrow()
			}
		} else {
			budget := max(1, runtime.GOMAXPROCS(0))
			var memBudget, maxPrograms int
			var checkerBudget uint64
			var estimates, weights []int
			var untypedPrograms []bool
			needsAdmission := false
			if !e.options.SingleThreaded && len(e.programs) > 1 {
				memBudget, maxPrograms, checkerBudget = effectiveSchedulingLimitsWithCheckerBudget(budget)
				estimates = make([]int, len(e.programs))
				weights = make([]int, len(e.programs))
				untypedPrograms = make([]bool, len(e.programs))
				totalShards, totalWeight := 0, 0
				untypedCount := 0
				var totalCheckerBytes uint64
				for index, task := range e.programs {
					isUntyped := !task.program.CanProvideProgramDiagnostics()
					untypedPrograms[index] = isUntyped
					var slot *autofixProgramSlot
					if index < len(programSlots) {
						slot = programSlots[index]
					}
					if slot != nil && slot.reuseProject {
						continue
					}
					if isUntyped {
						untypedCount++
					}
					preceding := e.typeCheckWork(task.program)
					estimates[index] = max(estimateProgramLintShards(task, budget), preceding)
					weights[index] = e.estimateProgramMemoryWeight(task)
					totalShards += estimates[index]
					totalWeight += weights[index]
					if checkerBudget > 0 {
						perChecker, configuredCount := program.EstimatedCheckerMemoryBytes(task.program)
						reserveCount := configuredCount
						if preceding == 0 {
							reserveCount = planActiveTypedFileUpperBound(task, slot, configuredCount)
						}
						if reserveCount > 0 && perChecker > 0 {
							cost := perChecker * uint64(reserveCount)
							if totalCheckerBytes <= math.MaxUint64-cost {
								totalCheckerBytes += cost
							} else {
								totalCheckerBytes = math.MaxUint64
							}
						}
					}
				}
				needsAdmission = len(e.programs) > maxPrograms ||
					untypedCount > min(maxPrograms, maxAdmittedPrograms) ||
					totalShards > budget ||
					totalWeight > memBudget ||
					(checkerBudget > 0 && totalCheckerBytes > checkerBudget)
				if totalCheckerBytes == 0 {
					checkerBudget = 0
				}
			}
			if !e.options.SingleThreaded && needsAdmission {
				admission := newProgramAdmissionWithCheckerBudget(
					budget,
					maxPrograms,
					memBudget,
					checkerBudget,
				)
				if len(e.retainedPluginPrograms) > 0 {
					admission.disablePipelinedGC()
				}
				clear(e.retainedPluginPrograms)
				e.retainedPluginPrograms = nil
				admission.runWithMetadata(estimates, weights, nil, untypedPrograms, runProgram)
			} else {
				work := newLintWorkGroup(e.options.SingleThreaded)
				for index := range e.programs {
					work.Queue(func() { runProgram(index, nil) })
				}
				work.RunAndWait()
			}
		}
		e.programs = nil
	}
	// Delay detaching type diagnostics until native work has established
	// whether each project can actually be replayed.
	if recorder != nil && len(typeCheckSlots) == len(typeResults) {
		for tcIdx, slot := range typeCheckSlots {
			if slot == nil || slot.record == nil {
				continue
			}
			if slot.reuseProject {
				typeResults[tcIdx] = cloneTypeCheckDiagnostics(slot.record.typeDiagnostics)
			} else {
				slot.record.typeDiagnostics = detachTypeCheckDiagnostics(typeResults[tcIdx])
			}
		}
	}
	for _, programResult := range programResults {
		result.LintedFileCount += programResult.lintedFileCount
		for name := range programResult.executedRules {
			result.ExecutedRules[name] = struct{}{}
		}
	}
	// The caller publishes type diagnostics after every native report and
	// chooses dedupe survivors in this original Program order.
	return result, typeResults
}

// planActiveTypedFileUpperBound returns an upper bound in [0, maxCount] on the
// number of checker slots plan can use without initializing or partitioning
// plan.program's checker pool. Used by the serial pre-admission check so queued
// cold projects defer FENNEL graph partitioning until they are admitted, while
// non-reclaimable default compiler pools (which eagerly initialize all maxCount
// checkers on the first eligible file) conservatively return maxCount.
func planActiveTypedFileUpperBound(plan *programLintPlan, slot *autofixProgramSlot, maxCount int) int {
	if plan == nil || !plan.program.CanProvideProgramDiagnostics() || maxCount <= 0 {
		return 0
	}
	lazyPool := plan.program.HasReclaimableCheckerPool()
	activeFiles := 0
	for fileIndex := range plan.files {
		filePlan := &plan.files[fileIndex]
		if !filePlan.hasTypeChecker || filePlan.rules == nil || len(filePlan.rules.native) == 0 {
			continue
		}
		if slot != nil && fileIndex < len(slot.reusableFiles) && slot.reusableFiles[fileIndex] != nil {
			continue
		}
		if !lazyPool {
			return maxCount
		}
		activeFiles++
		if activeFiles >= maxCount {
			return maxCount
		}
	}
	return activeFiles
}

type activeCheckerSlotSet struct {
	mask      uint64
	highSlots map[int]struct{}
	active    int
	maxCount  int
}

func (s *activeCheckerSlotSet) addPlan(plan *programLintPlan, slot *autofixProgramSlot) {
	if s.active >= s.maxCount || plan == nil || !plan.program.CanProvideProgramDiagnostics() || s.maxCount <= 0 {
		return
	}
	for fileIndex := range plan.files {
		filePlan := &plan.files[fileIndex]
		if !filePlan.hasTypeChecker || filePlan.rules == nil || len(filePlan.rules.native) == 0 {
			continue
		}
		if slot != nil && fileIndex < len(slot.reusableFiles) && slot.reusableFiles[fileIndex] != nil {
			continue
		}
		slotIdx, ok := plan.program.CheckerSlotForFile(filePlan.file)
		if !ok {
			s.active = s.maxCount
			return
		}
		if slotIdx < 0 {
			slotIdx = 0
		}
		if slotIdx < 64 {
			bit := uint64(1) << uint(slotIdx)
			if s.mask&bit != 0 {
				continue
			}
			s.mask |= bit
		} else {
			if s.highSlots == nil {
				s.highSlots = make(map[int]struct{})
			}
			if _, exists := s.highSlots[slotIdx]; exists {
				continue
			}
			s.highSlots[slotIdx] = struct{}{}
		}
		s.active++
		if s.active >= s.maxCount {
			s.active = s.maxCount
			return
		}
	}
}

func planActiveCheckerSlotCount(plan *programLintPlan, slot *autofixProgramSlot, maxCount int) int {
	slots := activeCheckerSlotSet{maxCount: maxCount}
	slots.addPlan(plan, slot)
	return slots.active
}

func cappedMulUint64(count int, unit, limit uint64) uint64 {
	if count <= 0 || unit == 0 || limit == 0 {
		return 0
	}
	n := uint64(count)
	if unit > limit/n {
		return limit
	}
	return unit * n
}

func cappedAddUint64(a, b, limit uint64) uint64 {
	if a >= limit {
		return limit
	}
	if b >= limit-a {
		return limit
	}
	return a + b
}

// estimateProgramLintShards reads only the frozen native file projection. It
// must not acquire a checker: admission precedes binding/checker creation.
// The executor corrects this hint after discovering the actual associations.
func estimateProgramLintShards(plan *programLintPlan, maxWorkers int) int {
	capable, plain := 0, 0
	var plainWeight int64
	for _, file := range plan.files {
		if file.rules == nil || len(file.rules.native) == 0 {
			continue
		}
		if file.hasTypeChecker {
			capable++
		} else {
			plain++
			plainWeight += checkerFreeFileSyntaxWeight(file.file)
		}
	}
	if capable == 0 {
		return max(1, checkerFreeLintWorkerCountByWeight(plain, plainWeight, maxWorkers))
	}
	shards := min(capable, programCheckerHint(plan.program))
	if plain > 0 {
		shards++
	}
	return shards
}

// programCheckerHint reads immutable options without creating or locking a
// checker. The pool's default shape is a scheduling hint, not a contract.
func programCheckerHint(source *program.Program) int {
	if source.HasReclaimableCheckerPool() {
		if hint := source.ConfiguredCheckerCount(); hint > 0 {
			return hint
		}
	}
	checkers := 4
	if configured := source.Options().Checkers; configured != nil {
		checkers = max(1, *configured)
	}
	return checkers
}

const (
	// maxAdmittedPrograms is the baseline concurrent-Program cap for standard
	// 8 GiB / unknown-memory hosts. computeProgramSchedulingLimits delegates to
	// program.MaxConcurrentProgramsForResources to scale down to 2 on constrained
	// containers (<= 4 GiB) and grow smoothly on higher-RAM multi-core hosts.
	maxAdmittedPrograms = 4

	// thinRootBuildHeadroomUnit estimates the unmeasured transitive graph
	// expansion headroom (in file-equivalent memory units) required per
	// concurrent thin-root build before post-Acquire reconciliation observes
	// real loaded source graphs.
	thinRootBuildHeadroomUnit = 750
	maxBackfillSkips          = 4

	// maxDetachedPluginUnits bounds how many post-native downgraded units
	// (syntax-only AST frames or single-anchor typed-plugin tails) may stay queued
	// behind slower JS plugin IPC on top of maxPrograms, keeping Node's 6-worker
	// / 7-window dispatch pipeline saturated while memory stays within memBudget.
	maxDetachedPluginUnits = 3

	// defaultProgramMemoryBudget bounds the sum of resident Program memory
	// weights (expressed in file-equivalent units) so small subprojects run
	// 4-way natively (plus up to 3 post-native plugin tails within budget),
	// ~800-file apps pair with lightweight packages, and >=1,300-file projects
	// run solo at the front of the LPT schedule.
	defaultProgramMemoryBudget = 1650

	// Weight model constants in file-equivalent units (~1 MiB per unit on
	// typical TypeScript graphs):
	typedProgramBaseWeight  = 150 // bundled lib.d.ts, @types/*, and first checker
	maxExtraCheckerWeight   = 80  // per additional checker in a medium/large Program
	minExtraCheckerWeight   = 35  // per additional checker in a small Program
	untypedProgramMinWeight = 60 // minimum floor for checker-free AST batches
)

// packProgramWeightASTs encodes full-weight ASTs and external declaration ASTs
// into one slice separated by a single nil sentinel when external declarations
// are present, preserving zero-copy fast paths for first-party-only Programs.
func packProgramWeightASTs(fullWeightASTs, externalDeclASTs []*ast.SourceFile) []*ast.SourceFile {
	if len(externalDeclASTs) == 0 {
		return fullWeightASTs
	}
	packed := make([]*ast.SourceFile, 0, len(fullWeightASTs)+1+len(externalDeclASTs))
	packed = append(packed, fullWeightASTs...)
	packed = append(packed, nil)
	packed = append(packed, externalDeclASTs...)
	return packed
}

// collectProgramWeightASTs gathers all non-default-library ASTs across programs
// and prices first-party files at 1.0 unit (8 eighths) while pricing external /
// non-root declaration files by program.ExternalDeclarationWeightEighths.
func collectProgramWeightASTs(programs []*program.Program) (hasPrograms bool, weightedFiles int, packedASTs []*ast.SourceFile) {
	var single *program.Program
	var nonNil []*program.Program
	for _, prog := range programs {
		if prog == nil {
			continue
		}
		if single == nil && nonNil == nil {
			single = prog
			continue
		}
		if nonNil == nil {
			nonNil = make([]*program.Program, 0, len(programs))
			nonNil = append(nonNil, single)
			single = nil
		}
		nonNil = append(nonNil, prog)
	}
	if single == nil && len(nonNil) == 0 {
		return false, 0, nil
	}
	if single != nil {
		firstParty := single.FirstPartySourceFiles()
		nonDefault := single.NonDefaultLibrarySourceFiles()
		if len(firstParty) >= len(nonDefault) {
			return true, len(firstParty), firstParty
		}
		var firstPartySet map[*ast.SourceFile]struct{}
		if len(firstParty) > 0 {
			firstPartySet = make(map[*ast.SourceFile]struct{}, len(firstParty))
			for _, sf := range firstParty {
				if sf != nil {
					firstPartySet[sf] = struct{}{}
				}
			}
		}
		fullWeight := firstParty
		externalDecls := make([]*ast.SourceFile, 0, len(nonDefault)-len(firstParty))
		totalEighths := len(firstParty) * program.SourceFileWeightUnitEighths
		copiedFull := false
		for _, sf := range nonDefault {
			if sf == nil {
				continue
			}
			if _, ok := firstPartySet[sf]; ok {
				continue
			}
			if !sf.IsDeclarationFile {
				if !copiedFull {
					fullWeight = slices.Clone(firstParty)
					copiedFull = true
				}
				fullWeight = append(fullWeight, sf)
				totalEighths += program.SourceFileWeightUnitEighths
				continue
			}
			externalDecls = append(externalDecls, sf)
			totalEighths += program.ExternalDeclarationWeightEighths(sf)
		}
		return true, program.SourceFileWeightUnitsFromEighths(totalEighths), packProgramWeightASTs(fullWeight, externalDecls)
	}

	fullSeen := make(map[*ast.SourceFile]struct{})
	var fullWeight []*ast.SourceFile
	for _, prog := range nonNil {
		for _, sf := range prog.FirstPartySourceFiles() {
			if sf == nil {
				continue
			}
			if _, dup := fullSeen[sf]; !dup {
				fullSeen[sf] = struct{}{}
				fullWeight = append(fullWeight, sf)
			}
		}
	}
	extSeen := make(map[*ast.SourceFile]struct{})
	var externalDecls []*ast.SourceFile
	totalEighths := len(fullWeight) * program.SourceFileWeightUnitEighths
	for _, prog := range nonNil {
		for _, sf := range prog.NonDefaultLibrarySourceFiles() {
			if sf == nil {
				continue
			}
			if _, ok := fullSeen[sf]; ok {
				continue
			}
			if !sf.IsDeclarationFile {
				fullSeen[sf] = struct{}{}
				fullWeight = append(fullWeight, sf)
				totalEighths += program.SourceFileWeightUnitEighths
				continue
			}
			if _, dup := extSeen[sf]; !dup {
				extSeen[sf] = struct{}{}
				externalDecls = append(externalDecls, sf)
				totalEighths += program.ExternalDeclarationWeightEighths(sf)
			}
		}
	}
	return true, program.SourceFileWeightUnitsFromEighths(totalEighths), packProgramWeightASTs(fullWeight, externalDecls)
}

func extraCheckerMemoryWeight(files int) int {
	return min(maxExtraCheckerWeight, max(minExtraCheckerWeight, files/2))
}

// estimateProgramMemoryWeight estimates a Program's relative resident heap cost
// from its root/target counts and active checker pool. Extra checker caches
// scale with project size so micro-packages are not penalized with large-project
// checker relation-table overhead.
func estimateProgramMemoryWeight(typed bool, rootFileCount, targetCount, checkerCount int) int {
	files := max(rootFileCount, targetCount)
	if !typed {
		return max(untypedProgramMinWeight, (files+1)/2)
	}
	extraCheckers := max(0, checkerCount-1)
	return typedProgramBaseWeight + files + extraCheckers*extraCheckerMemoryWeight(files)
}

func (e *lintExecution) estimateProgramMemoryWeight(plan *programLintPlan) int {
	typed := plan.program.CanProvideProgramDiagnostics()
	checkers := 0
	if typed {
		checkers = programCheckerHint(plan.program)
	}
	return estimateProgramMemoryWeight(typed, program.WeightedSourceFileUnits(plan.program), len(plan.files), checkers)
}

type scheduledProgramTask struct {
	index    int
	estimate int
	weight   int
	thinRoot bool
	untyped  bool
	skipped  int
}

// programAdmission reserves unfinished shards and resident memory weight before
// a Program can construct or create checkers. One dispatcher schedules pending
// units in LPT (heaviest-first) order with bounded non-blocking backfill;
// workers only notify it, so Program goroutines stay bounded without waiter queues.
type liveASTRefs struct {
	fullProgram     int32 // live Programs holding sf at full 1.0-unit weight (8 eighths)
	externalProgram int32 // live Programs holding sf as external .d.ts (extWeight eighths)
	retained        int32 // post-native syntax plugin / retained response AST refs
	extWeight       int32 // cached program.ExternalDeclarationWeightEighths(sf)
}

func (r liveASTRefs) programWeightEighths() int {
	weight := 0
	if r.fullProgram > 0 {
		weight = program.SourceFileWeightUnitEighths
	}
	if r.externalProgram > 0 && int(r.extWeight) > weight {
		weight = int(r.extWeight)
	}
	return weight
}

func (r liveASTRefs) retainedWeightEighths() int {
	if r.fullProgram == 0 && r.externalProgram == 0 && r.retained > 0 {
		return program.SourceFileWeightUnitEighths
	}
	return 0
}

type heapSample struct {
	liveBytes    uint64
	objectsBytes uint64
	gcCycles     uint64
}

const (
	// Minimum released checker bytes since the last GC cycle before a
	// pipelined unit release may trigger a non-blocking GC (scales down to
	// checkerMemBudget/4 on small-memory containers).
	minHeavyReleasedCheckerBytes = 64 << 20
	defaultBgGCCooldown          = 250 * time.Millisecond
)

var (
	hostHeapSample = readHostHeapSample
	hostDrainGC    = runtime.GC
)

func readHostHeapSample() heapSample {
	samples := [3]metrics.Sample{
		{Name: "/gc/heap/live:bytes"},
		{Name: "/memory/classes/heap/objects:bytes"},
		{Name: "/gc/cycles/total:gc-cycles"},
	}
	metrics.Read(samples[:])
	var out heapSample
	if samples[0].Value.Kind() == metrics.KindUint64 {
		out.liveBytes = samples[0].Value.Uint64()
	}
	if samples[1].Value.Kind() == metrics.KindUint64 {
		out.objectsBytes = samples[1].Value.Uint64()
	}
	if samples[2].Value.Kind() == metrics.KindUint64 {
		out.gcCycles = samples[2].Value.Uint64()
	}
	return out
}

func satSubUint64(a, b uint64) uint64 {
	if a <= b {
		return 0
	}
	return a - b
}

type programAdmission struct {
	mu                          sync.Mutex
	cond                        *sync.Cond
	changed                     chan struct{}
	limit                       int
	maxPrograms                 int
	maxUntyped                  int
	maxBuilding                 int
	maxActiveBuilding           int
	memBudget                   int
	checkerMemBudget            uint64
	checkerMemUsed              uint64
	checkerHolders              int
	checkerWaiters              int
	holdingCheckerWaiters       int
	childWaiters                int
	liveHeapSoftBudget          uint64
	liveHeapHardBudget          uint64
	heapSampler                 func() heapSample
	drainGC                     func()
	now                         func() time.Time
	bgGCCooldown                time.Duration
	lastBgGCAt                  time.Time
	bgGCInFlight                atomic.Bool
	bgGCGroup                   sync.WaitGroup
	heapBaseline                uint64
	heapObjectsBaseline         uint64
	trackedLive                 uint64
	lastGCCycle                 uint64
	releasedCheckerBytesSinceGC uint64
	pipelinedGCDisabled         bool
	effMaxPrograms              int
	needsDrainGC                bool
	tracksPending               bool
	pendingUnits                int
	shards                      int
	activeWorkers               int
	idleProgramFloor            int
	programs                    int
	untypedPrograms             int
	untypedUnits                int
	building                    int
	activeBuilding              int
	typedBuilding               int
	activeUnits                 int
	privateMemUsed              int
	programASTWeightEighths     int
	retainedASTWeightEighths    int
	wavePeakMemUsed             int
	wavePeakCheckerUsed         uint64
	liveASTs                    map[*ast.SourceFile]liveASTRefs
}

type programReservation struct {
	admission               *programAdmission
	parent                  *programReservation          // non-nil for sibling program views sharing an outer load reservation
	program                 *program.Program             // Program associated with this child view (nil on parent)
	remaining               int                          // protected by admission.mu
	retained                int                          // minimum capacity until close, protected by admission.mu
	workers                 int                          // active CPU workers currently granted to this reservation, protected by admission.mu
	childWorkers            int                          // sum of active child views' workers on parent, protected by admission.mu
	countedIdleFloor        bool                         // whether this root reservation is counted in admission.idleProgramFloor, protected by admission.mu
	childShards             int                          // sum of active child views' remaining shards, protected by admission.mu
	pendingChildren         int                          // sibling child views not yet admitted, protected by admission.mu
	activeChildren          int                          // sibling child views currently executing with shards > 0, protected by admission.mu
	countedActiveChild    bool                         // whether this child view incremented parent.activeChildren, protected by admission.mu
	countedActiveProgram  bool                         // whether this child view incremented parent.activeProgramChildren[program], protected by admission.mu
	childFinished         bool                         // whether finishChildReleasing has already run for this child, protected by admission.mu
	memWeight             int                          // private Program or base plugin weight, protected by admission.mu
	syntaxWeight          int                          // independent detached syntax-session AST weight, protected by admission.mu
	pluginBaseWeight      int                          // active post-native syntax-plugin floor, protected by admission.mu
	syntaxParsedASTs      int                          // detached ASTs parsed in syntaxSessionData, protected by admission.mu
	checkerMemBytes       uint64                       // currently reserved checker memory bytes, protected by admission.mu
	perCheckerBytes       uint64                       // per-checker byte cost for single-program shard reclamation, protected by admission.mu
	programCheckerBytes   map[*program.Program]uint64  // per-Program live reserved checker bytes on parent, protected by admission.mu
	activeProgramChildren map[*program.Program]int     // active sibling child count per Program on parent, protected by admission.mu
	holdingCheckerWaiting    bool                         // whether this reservation (holding checkerMemBytes > 0) is counted in admission.holdingCheckerWaiters
	minRetainedChecker       uint64                       // minimum checker bytes retained on parent during child shard reclamation
	priorProgramCheckerBytes uint64                       // parent's pre-existing programCheckerBytes[program] when this child was admitted
	acquiredCheckerBytes     uint64                       // incremental checker bytes added by this child's acquireChildProgram call
	needsSlotTighten         bool                         // whether this single-task child should resolve exact slots after admission to release excess upper-bound bytes
	programASTs             []*ast.SourceFile            // packed full-weight [+ nil + external .d.ts] ASTs while held, protected by admission.mu
	pluginASTs              map[*ast.SourceFile]struct{} // pending plugin input ASTs, protected by admission.mu
	retainedASTs            []*ast.SourceFile            // post-native response ASTs retained until close, protected by admission.mu
	pluginASTsPooled        bool                         // whether pluginASTs are registered in liveASTs, protected by admission.mu
	syntaxSessionClosed     bool                         // protected by admission.mu
	holdsProgram            bool                         // protected by admission.mu
	untyped                 bool                         // protected by admission.mu
	building                bool                         // protected by admission.mu
	activeBuilding          bool                         // protected by admission.mu
	typedBuilding           bool                         // protected by admission.mu
}

func (a *programAdmission) memUsedLocked() int {
	return a.privateMemUsed +
		(7*a.programASTWeightEighths)/(8*program.SourceFileWeightUnitEighths) +
		(a.retainedASTWeightEighths+2*program.SourceFileWeightUnitEighths-1)/(2*program.SourceFileWeightUnitEighths)
}

func (a *programAdmission) recordWavePeakMemLocked() {
	if used := a.memUsedLocked(); used > a.wavePeakMemUsed {
		a.wavePeakMemUsed = used
	}
}

func (a *programAdmission) recordWavePeakCheckerLocked() {
	if a.checkerMemUsed > a.wavePeakCheckerUsed {
		a.wavePeakCheckerUsed = a.checkerMemUsed
	}
}

func (a *programAdmission) updateASTRefsLocked(sf *ast.SourceFile, oldRefs, newRefs liveASTRefs) {
	a.programASTWeightEighths += newRefs.programWeightEighths() - oldRefs.programWeightEighths()
	a.retainedASTWeightEighths += newRefs.retainedWeightEighths() - oldRefs.retainedWeightEighths()
	if newRefs.fullProgram == 0 && newRefs.externalProgram == 0 && newRefs.retained == 0 {
		delete(a.liveASTs, sf)
		return
	}
	a.liveASTs[sf] = newRefs
}

func (a *programAdmission) addProgramASTLocked(sf *ast.SourceFile, externalDecl bool) int {
	if sf == nil {
		return 0
	}
	if a.liveASTs == nil {
		a.liveASTs = make(map[*ast.SourceFile]liveASTRefs)
	}
	oldRefs := a.liveASTs[sf]
	newRefs := oldRefs
	var weight int
	if externalDecl {
		if newRefs.extWeight == 0 {
			newRefs.extWeight = int32(program.ExternalDeclarationWeightEighths(sf))
		}
		weight = int(newRefs.extWeight)
		newRefs.externalProgram++
	} else {
		weight = program.SourceFileWeightUnitEighths
		newRefs.fullProgram++
	}
	a.updateASTRefsLocked(sf, oldRefs, newRefs)
	return weight
}

func (a *programAdmission) removeProgramASTLocked(sf *ast.SourceFile, externalDecl bool) {
	if sf == nil {
		return
	}
	oldRefs, ok := a.liveASTs[sf]
	if !ok {
		return
	}
	newRefs := oldRefs
	if externalDecl {
		if newRefs.externalProgram <= 0 {
			return
		}
		newRefs.externalProgram--
	} else {
		if newRefs.fullProgram <= 0 {
			return
		}
		newRefs.fullProgram--
	}
	a.updateASTRefsLocked(sf, oldRefs, newRefs)
}

func (a *programAdmission) addRetainedASTLocked(sf *ast.SourceFile) {
	if sf == nil {
		return
	}
	if a.liveASTs == nil {
		a.liveASTs = make(map[*ast.SourceFile]liveASTRefs)
	}
	oldRefs := a.liveASTs[sf]
	newRefs := oldRefs
	newRefs.retained++
	a.updateASTRefsLocked(sf, oldRefs, newRefs)
}

func (a *programAdmission) removeRetainedASTLocked(sf *ast.SourceFile) {
	if sf == nil {
		return
	}
	oldRefs, ok := a.liveASTs[sf]
	if !ok || oldRefs.retained <= 0 {
		return
	}
	newRefs := oldRefs
	newRefs.retained--
	a.updateASTRefsLocked(sf, oldRefs, newRefs)
}

func newProgramAdmission(limit int, maxPrograms int, memBudget int) *programAdmission {
	var checkerBudget uint64
	if memBudget > 0 {
		checkerBudget = program.CheckerMemoryBudgetBytes(hostMemoryLimit())
	}
	return newProgramAdmissionWithCheckerBudget(limit, maxPrograms, memBudget, checkerBudget)
}

func newProgramAdmissionWithCheckerBudget(limit int, maxPrograms int, memBudget int, checkerMemBudget uint64) *programAdmission {
	maxProgs := max(1, maxPrograms)
	admission := &programAdmission{
		limit:            max(1, limit),
		maxPrograms:      maxProgs,
		maxUntyped:       min(maxProgs, maxAdmittedPrograms),
		memBudget:        memBudget,
		checkerMemBudget: checkerMemBudget,
		effMaxPrograms:   maxProgs,
		now:              time.Now,
		bgGCCooldown:     defaultBgGCCooldown,
		changed:          make(chan struct{}, 1),
	}
	admission.cond = sync.NewCond(&admission.mu)
	if checkerMemBudget > 0 && hostHeapSample != nil {
		admission.enableLiveHeapFeedback(
			checkerMemBudget/2,
			checkerMemBudget*3/4,
			hostHeapSample,
			hostDrainGC,
		)
	}
	return admission
}

// enableLiveHeapFeedback attaches a closed-loop live-heap proportional
// controller anchored to the process baseline at admission start. When
// incremental Go live heap grows across [softBudget, hardBudget], effective
// Program concurrency ramps smoothly from maxPrograms down to 1 so heavy
// generic type-inference caches cannot stack unboundedly across siblings. It
// triggers a pressure-gated, rate-limited single-flight non-blocking GC when
// completed units have released substantial checker memory since the last GC
// cycle while sibling units keep activeUnits > 0, and triggers one lock-free
// drain GC when a heavy batch drains to activeUnits == 0 with more work
// pending so Go reuses freed spans instead of doubling peak RSS.
func (a *programAdmission) enableLiveHeapFeedback(
	softBudget uint64,
	hardBudget uint64,
	sampler func() heapSample,
	drainGC func(),
) {
	if hardBudget == 0 || sampler == nil {
		return
	}
	if softBudget > hardBudget {
		softBudget = hardBudget
	}
	initial := sampler()
	a.liveHeapSoftBudget = softBudget
	a.liveHeapHardBudget = hardBudget
	a.heapSampler = sampler
	a.drainGC = drainGC
	if a.now == nil {
		a.now = time.Now
	}
	if a.bgGCCooldown <= 0 {
		a.bgGCCooldown = defaultBgGCCooldown
	}
	a.heapBaseline = initial.liveBytes
	a.heapObjectsBaseline = initial.objectsBytes
	a.lastGCCycle = initial.gcCycles
	a.trackedLive = 0
	a.releasedCheckerBytesSinceGC = 0
	a.effMaxPrograms = a.maxPrograms
}

func (a *programAdmission) disablePipelinedGC() {
	a.mu.Lock()
	a.pipelinedGCDisabled = true
	a.needsDrainGC = false
	a.mu.Unlock()
}

func (a *programAdmission) sampleHeapLocked() (heapSample, bool) {
	s := a.heapSampler()
	advanced := s.gcCycles != a.lastGCCycle
	if advanced {
		a.lastGCCycle = s.gcCycles
		if s.liveBytes < a.heapBaseline {
			a.heapBaseline = s.liveBytes
		}
		a.trackedLive = satSubUint64(s.liveBytes, a.heapBaseline)
		// Clear the released-checker counter on every observed GC cycle advance
		// so stale pre-cycle releases can never carry into the next cycle across
		// any sampling path (dispatcher, drain recheck, or background GC worker).
		a.releasedCheckerBytesSinceGC = 0
	}
	if s.objectsBytes < a.heapObjectsBaseline {
		a.heapObjectsBaseline = s.objectsBytes
	}
	return s, advanced
}

func (a *programAdmission) sampleLiveHeapLocked() uint64 {
	a.sampleHeapLocked()
	return a.trackedLive
}

func (a *programAdmission) isLowPressureLocked(peakMem int, peakChecker uint64) bool {
	return a.trackedLive < a.liveHeapSoftBudget &&
		(a.memBudget <= 0 || peakMem < a.memBudget*3/4) &&
		(a.checkerMemBudget == 0 || peakChecker < a.checkerMemBudget/4)
}

func (a *programAdmission) hasReleasedCheckerBytesLocked(releasedCheckerBytes uint64) bool {
	if a.checkerMemBudget == 0 {
		return false
	}
	minReleasedChecker := min(minHeavyReleasedCheckerBytes, max(uint64(1), a.checkerMemBudget/4))
	return releasedCheckerBytes >= minReleasedChecker
}

func (a *programAdmission) waitBackgroundGC() {
	a.bgGCGroup.Wait()
}

func (a *programAdmission) refreshLiveHeapLocked() uint64 {
	if a.liveHeapHardBudget == 0 || a.heapSampler == nil || a.activeUnits == 0 {
		a.effMaxPrograms = a.maxPrograms
		return 0
	}
	// Skip runtime/metrics sampling on lightweight workloads whose static
	// memory and checker reservations (including intra-batch peaks prior to
	// checker reclamation or post-native downgrade) stay well below pressure
	// thresholds.
	peakMem := max(a.memUsedLocked(), a.wavePeakMemUsed)
	peakChecker := max(a.checkerMemUsed, a.wavePeakCheckerUsed)
	if a.isLowPressureLocked(peakMem, peakChecker) {
		a.effMaxPrograms = a.maxPrograms
		return a.trackedLive
	}
	live := a.sampleLiveHeapLocked()
	switch {
	case live <= a.liveHeapSoftBudget:
		a.effMaxPrograms = a.maxPrograms
	case live >= a.liveHeapHardBudget:
		a.effMaxPrograms = 1
	default:
		span := a.liveHeapHardBudget - a.liveHeapSoftBudget
		rem := a.liveHeapHardBudget - live
		scaled := 1 + int(uint64(a.maxPrograms-1)*rem/span)
		a.effMaxPrograms = max(1, min(a.maxPrograms, scaled))
	}
	return live
}

func (a *programAdmission) onUnitReleasedLocked(
	prevMemUsed int,
	prevCheckerUsed uint64,
	justReleasedChecker uint64,
) {
	peakMem := max(a.wavePeakMemUsed, prevMemUsed)
	peakChecker := max(a.wavePeakCheckerUsed, prevCheckerUsed)
	if a.activeUnits == 0 {
		a.wavePeakMemUsed = 0
		a.wavePeakCheckerUsed = 0
		a.releasedCheckerBytesSinceGC = 0
		if a.liveHeapHardBudget == 0 || a.heapSampler == nil {
			return
		}
		if !a.pipelinedGCDisabled && a.drainGC != nil && !a.isLowPressureLocked(peakMem, peakChecker) {
			if a.sampleLiveHeapLocked() >= a.liveHeapSoftBudget {
				a.needsDrainGC = true
			}
		}
		a.trackedLive = 0
		a.effMaxPrograms = a.maxPrograms
		return
	}
	// Pipelined multi-project runs keep activeUnits > 0 continuously while
	// completed heavy Programs drop substantial checker memory. When actual
	// released checker bytes since the last GC cycle are significant, heap
	// pressure reaches the admission budget, and more work is pending, trigger
	// one rate-limited, single-flight non-blocking GC so Go reuses freed spans
	// instead of climbing toward 2x live heap.
	if a.pipelinedGCDisabled || a.liveHeapHardBudget == 0 || a.heapSampler == nil || a.drainGC == nil {
		return
	}
	if a.isLowPressureLocked(peakMem, peakChecker) ||
		(a.tracksPending && a.pendingUnits == 0) ||
		a.bgGCInFlight.Load() ||
		(!a.lastBgGCAt.IsZero() && a.now().Sub(a.lastBgGCAt) < a.bgGCCooldown) ||
		!a.hasReleasedCheckerBytesLocked(a.releasedCheckerBytesSinceGC+justReleasedChecker) {
		// Synchronize the GC cycle under pressure even on below-threshold
		// releases so a later dispatch sample cannot erase this contribution.
		a.recordReleasedCheckerBytesLocked(peakMem, peakChecker, justReleasedChecker)
		return
	}
	// Advance cycle first (clearing only prior pre-cycle releases), then credit
	// the checker bytes released by the unit completing right now.
	s, _ := a.sampleHeapLocked()
	a.releasedCheckerBytesSinceGC += justReleasedChecker
	if !a.hasReleasedCheckerBytesLocked(a.releasedCheckerBytesSinceGC) {
		return
	}
	incLive := satSubUint64(s.liveBytes, a.heapBaseline)
	incObjects := satSubUint64(s.objectsBytes, a.heapObjectsBaseline)
	if incLive < a.liveHeapSoftBudget && incObjects < a.liveHeapHardBudget {
		return
	}
	if !a.bgGCInFlight.CompareAndSwap(false, true) {
		return
	}
	a.releasedCheckerBytesSinceGC = 0
	drainGC := a.drainGC
	a.bgGCGroup.Add(1)
	go func() {
		defer a.bgGCGroup.Done()
		defer a.bgGCInFlight.Store(false)
		drainGC()
		a.mu.Lock()
		a.lastBgGCAt = a.now()
		if a.heapSampler != nil {
			a.sampleHeapLocked()
		}
		a.notify()
		a.mu.Unlock()
	}()
}

func newProgramAdmissionWithBuildCap(limit int, maxPrograms int, maxBuilding int, memBudget int) *programAdmission {
	var checkerBudget uint64
	if memBudget > 0 {
		checkerBudget = program.CheckerMemoryBudgetBytes(hostMemoryLimit())
	}
	return newProgramAdmissionWithBuildCapAndCheckerBudget(limit, maxPrograms, maxBuilding, memBudget, checkerBudget)
}

func newProgramAdmissionWithBuildCapAndCheckerBudget(
	limit int,
	maxPrograms int,
	maxBuilding int,
	memBudget int,
	checkerMemBudget uint64,
) *programAdmission {
	admission := newProgramAdmissionWithCheckerBudget(limit, maxPrograms, memBudget, checkerMemBudget)
	if maxBuilding > 0 {
		admission.maxBuilding = maxBuilding
		admission.maxActiveBuilding = min(admission.maxPrograms, maxAdmittedPrograms)
	}
	return admission
}

func runWithWeightedProgramAdmission(
	estimates []int,
	weights []int,
	limit int,
	maxPrograms int,
	memBudget int,
	run func(int, *programReservation),
) {
	if len(estimates) == 0 {
		return
	}
	newProgramAdmission(limit, maxPrograms, memBudget).run(estimates, weights, run)
}

func (a *programAdmission) run(
	estimates []int,
	weights []int,
	run func(int, *programReservation),
) {
	a.runWithThinRoots(estimates, weights, nil, run)
}

func (a *programAdmission) runWithThinRoots(
	estimates []int,
	weights []int,
	thinRoots []bool,
	run func(int, *programReservation),
) {
	a.runWithMetadata(estimates, weights, thinRoots, nil, run)
}

func (a *programAdmission) runWithMetadata(
	estimates []int,
	weights []int,
	thinRoots []bool,
	untyped []bool,
	run func(int, *programReservation),
) {
	if len(estimates) == 0 {
		return
	}
	pending := make([]scheduledProgramTask, len(estimates))
	for index, estimate := range estimates {
		weight := 0
		if index < len(weights) {
			weight = max(0, weights[index])
		}
		thinRoot := index < len(thinRoots) && thinRoots[index]
		isUntyped := index < len(untyped) && untyped[index]
		pending[index] = scheduledProgramTask{
			index:    index,
			estimate: max(0, estimate),
			weight:   weight,
			thinRoot: thinRoot,
			untyped:  isUntyped,
		}
	}
	// Schedule heaviest units first (LPT) whenever memory budgeting is active
	// so multi-thousand-file projects start immediately instead of straggling
	// at the tail; equal weights preserve declaration order, and queue[1:] is
	// guaranteed non-increasing in weight for O(log N) backfill search.
	if len(weights) > 0 && a.memBudget > 0 {
		slices.SortStableFunc(pending, func(left, right scheduledProgramTask) int {
			return cmp.Compare(right.weight, left.weight)
		})
	}
	a.mu.Lock()
	a.tracksPending = true
	a.pendingUnits = len(pending)
	a.mu.Unlock()
	var workers sync.WaitGroup
	var panics workerPanic
	for len(pending) > 0 {
		if panics.aborted.Load() {
			a.mu.Lock()
			a.pendingUnits = 0
			a.mu.Unlock()
			break
		}
		index, reservation := a.acquireNext(&pending)
		if panics.aborted.Load() {
			a.mu.Lock()
			a.pendingUnits = 0
			a.mu.Unlock()
			reservation.close()
			break
		}
		workers.Add(1)
		go func() {
			defer workers.Done()
			defer reservation.close()
			panics.run(func() { run(index, reservation) })
		}()
	}
	workers.Wait()
	a.waitBackgroundGC()
	panics.rethrow()
}

func maxConcurrentThinRootBuilds(memBudget int, maxPrograms int) int {
	// compiler.NewProgram already fans out parse/bind across GOMAXPROCS; cap
	// concurrent thin-root builds at maxAdmittedPrograms to avoid nested
	// WorkGroup contention and pre-measurement AST heap spikes.
	buildCap := min(maxPrograms, maxAdmittedPrograms)
	if buildCap <= 1 {
		return 1
	}
	if memBudget <= 0 {
		return buildCap
	}
	return max(1, min(buildCap, memBudget/thinRootBuildHeadroomUnit))
}

func (a *programAdmission) canFitLocked(weight int, thinRoot bool, untyped bool) bool {
	if a.activeUnits == 0 {
		return true
	}
	effMaxProgs := a.effMaxPrograms
	if effMaxProgs <= 0 {
		effMaxProgs = a.maxPrograms
	}
	if a.shards >= a.limit ||
		a.activeWorkers+a.idleProgramFloor >= a.limit ||
		a.programs >= effMaxProgs ||
		a.activeUnits >= a.maxPrograms+maxDetachedPluginUnits {
		return false
	}
	if untyped && a.maxUntyped > 0 {
		if a.untypedPrograms >= a.maxUntyped ||
			a.untypedUnits >= a.maxUntyped+maxDetachedPluginUnits {
			return false
		}
	}
	// Backpressure from the checker memory gate to Program admission: once a
	// typed Program is already waiting for checker memory (or the checker budget
	// is already saturated while a prefetch build is in flight), stop admitting
	// additional typed Programs so pre-built ASTs do not pile up asleep in RAM.
	if !untyped && a.checkerMemBudget > 0 &&
		(a.checkerWaiters > 0 || (a.checkerMemUsed >= a.checkerMemBudget && a.typedBuilding > 0)) {
		return false
	}
	memAfter := a.memUsedLocked() + weight
	if a.memBudget > 0 && memAfter > a.memBudget {
		return false
	}
	if a.maxActiveBuilding > 0 && a.activeBuilding >= a.maxActiveBuilding {
		return false
	}
	if !untyped && a.maxBuilding > 0 && thinRoot {
		if a.building >= a.maxBuilding {
			return false
		}
		if a.building > 0 && a.memBudget > 0 && a.memBudget-memAfter < thinRootBuildHeadroomUnit {
			return false
		}
	}
	return true
}

func (a *programAdmission) reserveLocked(estimate int, weight int, thinRoot bool, untyped bool) *programReservation {
	// Always admit at least one unit when completely empty, including one
	// larger than the shard or memory budget, guaranteeing forward progress.
	tracksThinRootBuild := !untyped && a.maxBuilding > 0 && thinRoot
	tracksActiveBuild := a.maxActiveBuilding > 0
	tracksTypedBuild := !untyped && tracksActiveBuild
	a.shards += estimate
	a.programs++
	if untyped {
		a.untypedPrograms++
		a.untypedUnits++
	}
	if tracksThinRootBuild {
		a.building++
	}
	if tracksActiveBuild {
		a.activeBuilding++
	}
	if tracksTypedBuild {
		a.typedBuilding++
	}
	a.activeUnits++
	a.privateMemUsed += weight
	a.recordWavePeakMemLocked()
	res := &programReservation{
		admission:      a,
		remaining:      estimate,
		memWeight:      weight,
		holdsProgram:   true,
		untyped:        untyped,
		building:       tracksThinRootBuild,
		activeBuilding: tracksActiveBuild,
		typedBuilding:  tracksTypedBuild,
	}
	res.updateIdleFloorLocked()
	return res
}

// canBackfillLocked reports whether selectNextLocked may scan queue[1:] for a
// lighter or differently categorized backfill candidate while head waits.
// Candidate-independent saturation (shards, effective Program cap, detached
// unit cap, or global active-build cap) returns false in O(1) to avoid scanning
// the pending queue under admission.mu.
func (a *programAdmission) canBackfillLocked(head scheduledProgramTask) bool {
	headOversized := a.memBudget > 0 && head.weight > a.memBudget
	effMaxProgs := a.effMaxPrograms
	if effMaxProgs <= 0 {
		effMaxProgs = a.maxPrograms
	}
	return (!headOversized || a.programs == 0) &&
		head.skipped < min(a.maxPrograms, maxBackfillSkips) &&
		a.shards < a.limit &&
		a.activeWorkers+a.idleProgramFloor < a.limit &&
		a.programs < effMaxProgs &&
		a.activeUnits < a.maxPrograms+maxDetachedPluginUnits &&
		(a.maxActiveBuilding == 0 || a.activeBuilding < a.maxActiveBuilding)
}

func (a *programAdmission) selectNextLocked(pending *[]scheduledProgramTask) (int, *programReservation, bool) {
	a.refreshLiveHeapLocked()
	queue := *pending
	head := queue[0]
	if a.canFitLocked(head.weight, head.thinRoot, head.untyped) {
		*pending = queue[1:]
		a.pendingUnits = len(*pending)
		return head.index, a.reserveLocked(head.estimate, head.weight, head.thinRoot, head.untyped), true
	}
	// Non-blocking backfill: search for a lighter unit only when candidate-
	// independent slots are open and head is waiting for memory headroom,
	// untyped cap, or thin-root cap within head's bounded skip limit.
	if a.canBackfillLocked(head) {
		j := 1
		if a.memBudget > 0 {
			remainingBudget := a.memBudget - a.memUsedLocked()
			j = 1 + sort.Search(len(queue)-1, func(k int) bool {
				return queue[1+k].weight <= remainingBudget
			})
		}
		for ; j < len(queue); j++ {
			if a.canFitLocked(queue[j].weight, queue[j].thinRoot, queue[j].untyped) {
				chosen := queue[j]
				queue[0].skipped++
				*pending = slices.Delete(queue, j, j+1)
				a.pendingUnits = len(*pending)
				return chosen.index, a.reserveLocked(chosen.estimate, chosen.weight, chosen.thinRoot, chosen.untyped), true
			}
		}
	}
	return 0, nil, false
}

func (a *programAdmission) acquireNext(pending *[]scheduledProgramTask) (int, *programReservation) {
	for {
		a.mu.Lock()
		if !a.pipelinedGCDisabled && a.needsDrainGC && a.activeUnits == 0 && a.drainGC != nil {
			a.needsDrainGC = false
			drainGC := a.drainGC
			bgRunning := a.bgGCInFlight.Load()
			a.mu.Unlock()
			if bgRunning {
				a.waitBackgroundGC()
				a.mu.Lock()
				// The joined background GC may have marked while the final
				// active unit was still reachable; recheck live heap now that
				// activeUnits == 0 and run one fresh GC if pressure remains.
				needsFreshGC := false
				if !a.pipelinedGCDisabled && a.activeUnits == 0 {
					if a.heapSampler != nil {
						s, _ := a.sampleHeapLocked()
						needsFreshGC = satSubUint64(s.liveBytes, a.heapBaseline) >= a.liveHeapSoftBudget
					} else {
						needsFreshGC = true
					}
				}
				if needsFreshGC {
					a.mu.Unlock()
					drainGC()
					a.mu.Lock()
					if a.now != nil {
						a.lastBgGCAt = a.now()
					}
					if a.heapSampler != nil {
						a.sampleLiveHeapLocked()
					}
				}
			} else {
				drainGC()
				a.mu.Lock()
				if a.now != nil {
					a.lastBgGCAt = a.now()
				}
				if a.heapSampler != nil {
					a.sampleLiveHeapLocked()
				}
			}
		}
		index, res, ok := a.selectNextLocked(pending)
		a.mu.Unlock()
		if ok {
			return index, res
		}
		<-a.changed
	}
}

// notify is called with mu held. Only the dispatcher waits on changed, and a
// buffered notification makes releases before its next wait observable.
func (a *programAdmission) notify() {
	if a.childWaiters > 0 && a.cond != nil {
		a.cond.Broadcast()
	}
	select {
	case a.changed <- struct{}{}:
	default:
	}
}

func (r *programReservation) updateIdleFloorLocked() {
	if r == nil || r.parent != nil {
		return
	}
	want := r.holdsProgram && r.workers == 0 && r.childWorkers == 0
	if want && !r.countedIdleFloor {
		r.countedIdleFloor = true
		r.admission.idleProgramFloor++
	} else if !want && r.countedIdleFloor {
		r.countedIdleFloor = false
		r.admission.idleProgramFloor--
	}
}

func (r *programReservation) setWorkersLocked(n int) {
	n = max(0, n)
	delta := n - r.workers
	if delta == 0 {
		return
	}
	r.admission.activeWorkers += delta
	r.workers = n
	if p := r.parent; p != nil {
		p.childWorkers += delta
		p.updateIdleFloorLocked()
	} else {
		r.updateIdleFloorLocked()
	}
}

func (r *programReservation) beginChildPrograms(count int) {
	if r == nil {
		return
	}
	a := r.admission
	a.mu.Lock()
	r.setWorkersLocked(0)
	r.childShards = 0
	r.pendingChildren = max(0, count)
	r.activeChildren = 0
	if len(r.activeProgramChildren) > 0 {
		clear(r.activeProgramChildren)
		r.activeProgramChildren = nil
	}
	r.reconcileChildrenLocked()
	a.notify()
	a.mu.Unlock()
}

func (r *programReservation) activeChildCheckerBytesLocked() uint64 {
	if len(r.activeProgramChildren) == 0 || len(r.programCheckerBytes) == 0 {
		return 0
	}
	var total uint64
	for prog, count := range r.activeProgramChildren {
		if count > 0 {
			total = cappedAddUint64(total, r.programCheckerBytes[prog], math.MaxUint64)
		}
	}
	return total
}

func (r *programReservation) addCheckerMemoryBytesLocked(delta uint64) {
	if delta == 0 {
		return
	}
	wasZero := r.checkerMemBytes == 0
	r.checkerMemBytes += delta
	r.admission.checkerMemUsed += delta
	if wasZero {
		r.admission.checkerHolders++
	}
	r.admission.recordWavePeakCheckerLocked()
}

func (r *programReservation) setHoldingCheckerWaitingLocked(waiting bool) {
	a := r.admission
	if waiting {
		if r.checkerMemBytes > 0 && !r.holdingCheckerWaiting {
			r.holdingCheckerWaiting = true
			a.holdingCheckerWaiters++
			a.cond.Broadcast()
		}
		return
	}
	if r.holdingCheckerWaiting {
		r.holdingCheckerWaiting = false
		a.holdingCheckerWaiters--
	}
}

func (r *programReservation) otherActiveHoldersLocked() int {
	a := r.admission
	selfWaiting := 0
	if r.holdingCheckerWaiting {
		selfWaiting = 1
	}
	return (a.checkerHolders - 1) - (a.holdingCheckerWaiters - selfWaiting)
}

// canAcquireAdditionalCheckerBytesLocked reports whether r may reserve need
// additional checker bytes now. Caller must hold a.mu.
func (r *programReservation) canAcquireAdditionalCheckerBytesLocked(need uint64) bool {
	a := r.admission
	if a.checkerMemBudget == 0 || need == 0 {
		return true
	}
	if need <= a.checkerMemBudget && a.checkerMemUsed <= a.checkerMemBudget-need {
		return true
	}
	otherLoadsChecker := a.checkerMemUsed - r.checkerMemBytes
	activeChildBytes := r.activeChildCheckerBytesLocked()
	if otherLoadsChecker+activeChildBytes == 0 {
		return true
	}
	// Hold-and-wait deadlock breaker: if r already holds checker memory, has no
	// active sibling child making progress, and every other reservation holding
	// checker memory is also blocked waiting for additional checker memory,
	// admit r immediately to break the circular wait.
	if r.checkerMemBytes > 0 && r.activeChildren == 0 && activeChildBytes == 0 {
		if r.otherActiveHoldersLocked() <= 0 {
			return true
		}
	}
	return false
}

// canAcquireChildCheckerMemoryLocked gates a child Program on both its
// incremental reservation delta (need) and its active concurrent checker
// footprint (addedActiveCost), ensuring already-warmed/retained Programs from
// an earlier phase (e.g. ProgramPhases TypeCheck) cannot bypass checkerMemBudget
// concurrently while counting shared Programs once. Caller must hold a.mu.
func (r *programReservation) canAcquireChildCheckerMemoryLocked(need uint64, addedActiveCost uint64) bool {
	a := r.admission
	if a.checkerMemBudget == 0 {
		return true
	}
	if need > 0 && !r.canAcquireAdditionalCheckerBytesLocked(need) {
		return false
	}
	if addedActiveCost == 0 {
		return true
	}
	otherLoadsChecker := a.checkerMemUsed - r.checkerMemBytes
	activeChildBytes := r.activeChildCheckerBytesLocked()
	activeTotal := cappedAddUint64(
		cappedAddUint64(otherLoadsChecker, activeChildBytes, math.MaxUint64),
		addedActiveCost,
		math.MaxUint64,
	)
	if activeTotal <= a.checkerMemBudget {
		return true
	}
	if otherLoadsChecker == 0 && activeChildBytes == 0 {
		return true
	}
	if r.checkerMemBytes > 0 && r.activeChildren == 0 && activeChildBytes == 0 {
		if r.otherActiveHoldersLocked() <= 0 {
			return true
		}
	}
	return false
}

func (r *programReservation) newChildProgram(perCheckerBytes uint64, minRetainedChecker uint64) *programReservation {
	if r == nil {
		return nil
	}
	return &programReservation{
		admission:          r.admission,
		parent:             r,
		perCheckerBytes:    perCheckerBytes,
		minRetainedChecker: minRetainedChecker,
	}
}

// acquireChildProgram gates launching one sibling Program inside a multi-Program
// GenerationLoad on available shard and per-Program checker memory capacity.
// Each individual Program may use the oversized-project forward-progress hatch
// only when neither another load nor any currently executing sibling child holds
// checker memory; shards are gated against global limit while guaranteeing at
// least one active child on an already-admitted load.
//
//nolint:nilnil // A nil parent reservation keeps direct unscheduled execution.
func (r *programReservation) acquireChildProgram(
	ctx context.Context,
	prog *program.Program,
	shardEstimate int,
	targetBytesForProg uint64,
	perCheckerBytes uint64,
) (*programReservation, error) {
	if r == nil {
		return nil, nil
	}
	shardEstimate = max(0, shardEstimate)
	a := r.admission
	a.mu.Lock()
	var (
		waitingChild   bool
		waitingChecker bool
		stopCancel     func() bool
	)
	defer func() {
		r.setHoldingCheckerWaitingLocked(false)
		if waitingChild {
			a.childWaiters--
		}
		if waitingChecker {
			a.checkerWaiters--
			a.notify()
		}
		a.mu.Unlock()
		if stopCancel != nil {
			stopCancel()
		}
	}()

	for {
		if ctx != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var (
			reserved        uint64
			need            uint64
			addedActiveCost uint64
		)
		if a.checkerMemBudget > 0 && prog != nil && targetBytesForProg > 0 {
			reserved = r.programCheckerBytes[prog]
			need = satSubUint64(targetBytesForProg, reserved)
			if r.activeProgramChildren[prog] == 0 {
				addedActiveCost = max(targetBytesForProg, reserved)
			} else {
				addedActiveCost = need
			}
		}
		selfCommitted := 0
		if r.countedIdleFloor {
			selfCommitted = 1
		}
		otherCommitted := (a.activeWorkers + a.idleProgramFloor) - selfCommitted
		otherLoadShards := a.shards - r.remaining
		shardOK := shardEstimate == 0 ||
			r.activeChildren == 0 ||
			(otherLoadShards+r.childShards+shardEstimate <= a.limit &&
				otherCommitted < a.limit)
		memOK := r.canAcquireChildCheckerMemoryLocked(need, addedActiveCost)
		if shardOK && memOK {
			if r.pendingChildren > 0 {
				r.pendingChildren--
			}
			grantedShards := shardEstimate
			if grantedShards > 0 {
				availShards := max(1, a.limit-(otherLoadShards+r.childShards))
				availWorkers := max(1, a.limit-otherCommitted)
				grantedShards = min(grantedShards, min(availShards, availWorkers))
			}
			child := &programReservation{
				admission:                a,
				parent:                   r,
				program:                  prog,
				remaining:                grantedShards,
				perCheckerBytes:          perCheckerBytes,
				priorProgramCheckerBytes: reserved,
				acquiredCheckerBytes:     need,
			}
			if grantedShards > 0 {
				child.setWorkersLocked(grantedShards)
				r.childShards += grantedShards
				r.activeChildren++
				child.countedActiveChild = true
			}
			if prog != nil {
				if r.activeProgramChildren == nil {
					r.activeProgramChildren = make(map[*program.Program]int, 2)
				}
				r.activeProgramChildren[prog]++
				child.countedActiveProgram = true
			}
			if need > 0 {
				r.addCheckerMemoryBytesLocked(need)
				if r.programCheckerBytes == nil {
					r.programCheckerBytes = make(map[*program.Program]uint64, 2)
				}
				r.programCheckerBytes[prog] += need
				if len(r.programCheckerBytes) == 1 && r.checkerMemBytes == r.programCheckerBytes[prog] {
					r.perCheckerBytes = perCheckerBytes
				} else {
					r.perCheckerBytes = 0
				}
			} else if prog != nil && len(r.programCheckerBytes) == 1 &&
				r.programCheckerBytes[prog] > 0 && r.checkerMemBytes == r.programCheckerBytes[prog] {
				r.perCheckerBytes = perCheckerBytes
			}
			r.reconcileChildrenLocked()
			a.notify()
			return child, nil
		}
		if !waitingChild {
			waitingChild = true
			a.childWaiters++
		}
		if !memOK {
			if !waitingChecker {
				waitingChecker = true
				a.checkerWaiters++
			}
			if r.checkerMemBytes > 0 && r.activeChildren == 0 && r.activeChildCheckerBytesLocked() == 0 {
				r.setHoldingCheckerWaitingLocked(true)
			} else {
				r.setHoldingCheckerWaitingLocked(false)
			}
		} else {
			r.setHoldingCheckerWaitingLocked(false)
			if waitingChecker {
				waitingChecker = false
				a.checkerWaiters--
				a.notify()
			}
		}
		if stopCancel == nil && ctx != nil && ctx.Done() != nil {
			stopCancel = context.AfterFunc(ctx, func() {
				a.mu.Lock()
				a.cond.Broadcast()
				a.mu.Unlock()
			})
		}
		a.cond.Wait()
	}
}

func (r *programReservation) reconcileChildrenLocked() {
	target := max(r.retained, r.childShards)
	if r.pendingChildren > 0 {
		target = max(target, 1)
	}
	r.admission.shards += target - r.remaining
	r.remaining = target
}

func (r *programReservation) finishChild() {
	r.finishChildReleasing(false)
}

func (r *programReservation) finishChildReleasing(releaseProgramBytes bool) {
	if r == nil || r.parent == nil {
		return
	}
	a := r.admission
	a.mu.Lock()
	defer a.mu.Unlock()
	if r.childFinished {
		return
	}
	r.childFinished = true
	p := r.parent
	r.setWorkersLocked(0)
	if r.remaining > 0 {
		p.childShards -= r.remaining
		r.remaining = 0
	}
	if r.countedActiveChild {
		p.activeChildren--
		r.countedActiveChild = false
	}
	if r.countedActiveProgram && r.program != nil {
		r.countedActiveProgram = false
		if n := p.activeProgramChildren[r.program] - 1; n <= 0 {
			delete(p.activeProgramChildren, r.program)
		} else {
			p.activeProgramChildren[r.program] = n
		}
	}
	if releaseProgramBytes && r.program != nil {
		if rem := p.programCheckerBytes[r.program]; rem > 0 {
			prevMemUsed := a.memUsedLocked()
			prevCheckerUsed := a.checkerMemUsed
			delete(p.programCheckerBytes, r.program)
			if released := p.releaseCheckerMemoryBytesDeltaLocked(rem); released > 0 {
				a.recordReleasedCheckerBytesLocked(prevMemUsed, prevCheckerUsed, released)
			}
		}
	}
	r.program = nil
	p.reconcileChildrenLocked()
	a.notify()
}

func (r *programReservation) endChildPrograms() {
	r.endChildProgramsReleasing(false)
}

func (r *programReservation) endChildProgramsReleasing(releaseLeftoverPrograms bool) {
	if r == nil {
		return
	}
	a := r.admission
	a.mu.Lock()
	if r.childWorkers > 0 {
		a.activeWorkers -= r.childWorkers
		r.childWorkers = 0
	}
	r.updateIdleFloorLocked()
	r.childShards = 0
	r.pendingChildren = 0
	r.activeChildren = 0
	if len(r.activeProgramChildren) > 0 {
		clear(r.activeProgramChildren)
		r.activeProgramChildren = nil
	}
	if releaseLeftoverPrograms && len(r.programCheckerBytes) > 0 {
		var leftover uint64
		for _, bytes := range r.programCheckerBytes {
			leftover = cappedAddUint64(leftover, bytes, math.MaxUint64)
		}
		clear(r.programCheckerBytes)
		r.programCheckerBytes = nil
		if leftover > 0 {
			r.releaseCheckerMemoryBytesLocked(leftover)
		}
	}
	r.reconcileChildrenLocked()
	a.notify()
	a.mu.Unlock()
}

// claimShards claims active CPU worker slots up to desired within admission's
// global CPU limit without treating retained checker capacity as a minimum
// worker grant, while reserving a 1-worker floor for admitted peer loads that
// are currently idle between phases or still in Acquire.
func (r *programReservation) claimShards(desired int) int {
	if r == nil {
		return max(1, desired)
	}
	a := r.admission
	a.mu.Lock()
	defer a.mu.Unlock()
	desired = max(1, desired)
	root := r
	if r.parent != nil {
		root = r.parent
	}
	selfCommitted := r.workers
	if root.countedIdleFloor {
		selfCommitted = 1
	}
	otherCommitted := (a.activeWorkers + a.idleProgramFloor) - selfCommitted
	availWorkers := max(1, a.limit-otherCommitted)
	workerGrant := max(1, min(desired, availWorkers))
	r.setWorkersLocked(workerGrant)
	if p := r.parent; p != nil {
		p.childShards += workerGrant - r.remaining
		r.remaining = workerGrant
		p.reconcileChildrenLocked()
	} else {
		newRem := max(workerGrant, r.retained)
		a.shards += newRem - r.remaining
		r.remaining = newRem
	}
	a.notify()
	return workerGrant
}

// releaseWorkers returns active CPU worker slots held by r without dropping
// retained admission capacity.
func (r *programReservation) releaseWorkers() {
	if r == nil {
		return
	}
	a := r.admission
	a.mu.Lock()
	if r.workers > 0 {
		r.setWorkersLocked(0)
		a.notify()
	}
	a.mu.Unlock()
}

// grantedShards returns the number of active CPU workers currently held by r
// (falling back to r.remaining when workers have not been explicitly claimed,
// or 0 when unscheduled).
func (r *programReservation) grantedShards() int {
	if r == nil {
		return 0
	}
	a := r.admission
	a.mu.Lock()
	shards := r.workers
	if shards <= 0 {
		shards = r.remaining
	}
	a.mu.Unlock()
	return max(1, shards)
}

// ready replaces the estimate once the executor knows the actual shard groups.
// A nil reservation is the small-project and single-threaded execution path.
func (r *programReservation) ready(shards int) {
	if r == nil {
		return
	}
	a := r.admission
	a.mu.Lock()
	defer a.mu.Unlock()
	if shards <= 0 {
		r.setWorkersLocked(0)
	} else if r.workers > shards {
		r.setWorkersLocked(shards)
	}
	if p := r.parent; p != nil {
		shards = max(0, shards)
		p.childShards += shards - r.remaining
		r.remaining = shards
		p.reconcileChildrenLocked()
		a.notify()
		return
	}
	shards = max(shards, r.retained)
	a.shards += shards - r.remaining
	r.remaining = shards
	a.notify()
}

func (r *programReservation) done() {
	if r == nil {
		return
	}
	a := r.admission
	a.mu.Lock()
	defer a.mu.Unlock()
	if r.workers > 0 {
		r.setWorkersLocked(r.workers - 1)
	}
	if p := r.parent; p != nil {
		if r.remaining > 0 {
			r.remaining--
			p.childShards--
			p.reconcileChildrenLocked()
		}
		a.notify()
		return
	}
	if r.remaining > r.retained {
		r.remaining--
		a.shards--
	}
	a.notify()
}

// ensureAtLeast raises the active reservation before pre-native work when a
// streaming caller's initial hint was smaller than the work about to run,
// without raising retained so native ready()/done() still replenish capacity.
func (r *programReservation) ensureAtLeast(work int) {
	if r == nil || work <= 0 {
		return
	}
	a := r.admission
	a.mu.Lock()
	defer a.mu.Unlock()
	if p := r.parent; p != nil {
		if r.remaining < work {
			p.childShards += work - r.remaining
			r.remaining = work
			p.reconcileChildrenLocked()
		}
		return
	}
	if r.remaining < work {
		a.shards += work - r.remaining
		r.remaining = work
	}
}

// retainUntilClose preserves capacity for work following the native shards.
// The initial estimate includes this hint before admission; native progress
// returns only capacity above it. A nil reservation keeps direct execution.
func (r *programReservation) retainUntilClose(work int) {
	if r == nil || work <= 0 {
		return
	}
	a := r.admission
	a.mu.Lock()
	defer a.mu.Unlock()
	r.retained = max(r.retained, work)
	if r.remaining < r.retained {
		a.shards += r.retained - r.remaining
		r.remaining = r.retained
	}
}

func (r *programReservation) releaseProgramASTsLocked() {
	if len(r.programASTs) == 0 {
		return
	}
	a := r.admission
	external := false
	for _, sf := range r.programASTs {
		if sf == nil {
			external = true
			continue
		}
		a.removeProgramASTLocked(sf, external)
	}
	clear(r.programASTs)
	r.programASTs = nil
}

func (r *programReservation) releasePluginASTsLocked() {
	if len(r.pluginASTs) == 0 {
		return
	}
	if r.pluginASTsPooled {
		a := r.admission
		for sf := range r.pluginASTs {
			a.removeRetainedASTLocked(sf)
		}
	}
	clear(r.pluginASTs)
	r.pluginASTs = nil
	r.pluginASTsPooled = false
}

func (r *programReservation) releaseRetainedASTsLocked() {
	if len(r.retainedASTs) == 0 {
		return
	}
	a := r.admission
	for _, sf := range r.retainedASTs {
		a.removeRetainedASTLocked(sf)
	}
	clear(r.retainedASTs)
	r.retainedASTs = nil
}

func (r *programReservation) reconcilePluginPrivateLocked() {
	a := r.admission
	privateRetained := max(0, r.pluginBaseWeight-r.syntaxWeight)
	a.privateMemUsed += privateRetained - r.memWeight
	r.memWeight = privateRetained
}

// beginPluginInputs records the unique syntax-only plugin inputs whose
// SourceFile borrows remain live until each frame is projected (or cancelled).
// References enter liveASTs only when the reservation downgrades after native
// lint, and each projected window drops its pointers immediately so accounting
// never extends processed AST lifetimes through the final plugin reply.
func (r *programReservation) beginPluginInputs(inputs []EslintPluginFileInput) {
	if r == nil || len(inputs) == 0 {
		return
	}
	a := r.admission
	a.mu.Lock()
	defer a.mu.Unlock()
	r.releasePluginASTsLocked()
	set := make(map[*ast.SourceFile]struct{}, len(inputs))
	for i := range inputs {
		if sf := inputs[i].SourceFile; sf != nil {
			set[sf] = struct{}{}
		}
	}
	if len(set) > 0 {
		r.pluginASTs = set
	}
}

func (r *programReservation) releasePluginInputASTs(released []*ast.SourceFile) {
	if r == nil || len(released) == 0 {
		return
	}
	a := r.admission
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(r.pluginASTs) == 0 {
		return
	}
	prevUsed := a.memUsedLocked()
	for _, sf := range released {
		if sf == nil {
			continue
		}
		if _, ok := r.pluginASTs[sf]; !ok {
			continue
		}
		delete(r.pluginASTs, sf)
		if r.pluginASTsPooled {
			a.removeRetainedASTLocked(sf)
		}
	}
	if len(r.pluginASTs) == 0 {
		r.pluginASTs = nil
	}
	if a.memUsedLocked() < prevUsed {
		a.notify()
	}
}

// recordSyntaxSessionParse accounts for each detached SourceFile parsed on
// demand and cached inside a syntax-only typeservice.Session until close,
// both while native lint is still running and after post-native downgrade.
func (r *programReservation) recordSyntaxSessionParse() {
	if r == nil {
		return
	}
	a := r.admission
	a.mu.Lock()
	defer a.mu.Unlock()
	if r.syntaxSessionClosed {
		return
	}
	r.syntaxParsedASTs++
	nextSyntax := (r.syntaxParsedASTs + 1) / 2
	a.privateMemUsed += nextSyntax - r.syntaxWeight
	r.syntaxWeight = nextSyntax
	if !r.holdsProgram && r.pluginBaseWeight > 0 {
		r.reconcilePluginPrivateLocked()
	}
	a.recordWavePeakMemLocked()
}

func (r *programReservation) releaseSyntaxSession() {
	if r == nil {
		return
	}
	a := r.admission
	a.mu.Lock()
	defer a.mu.Unlock()
	r.syntaxSessionClosed = true
	if r.syntaxWeight == 0 && r.syntaxParsedASTs == 0 {
		return
	}
	prevUsed := a.memUsedLocked()
	a.privateMemUsed -= r.syntaxWeight
	r.syntaxWeight = 0
	r.syntaxParsedASTs = 0
	if !r.holdsProgram && r.pluginBaseWeight > 0 {
		r.reconcilePluginPrivateLocked()
	}
	if a.memUsedLocked() < prevUsed {
		a.notify()
	}
}

// finishBuild releases the reservation's in-flight Acquire build slot and
// reconciles memWeight in either direction once the constructed Program's
// actual loaded source graph is known, waking pending tasks whenever build
// slots or memory headroom open up.
func (r *programReservation) finishBuild(actualWeight int) {
	r.finishBuildWithASTs(actualWeight, nil)
}

func (r *programReservation) releaseBuildSlotsLocked() bool {
	a := r.admission
	released := false
	if r.building {
		r.building = false
		a.building--
		released = true
	}
	if r.activeBuilding {
		r.activeBuilding = false
		a.activeBuilding--
		released = true
	}
	if r.typedBuilding {
		r.typedBuilding = false
		a.typedBuilding--
		released = true
	}
	return released
}

// finishBuildWithASTs reconciles a typed Program's full weight while tracking
// its live non-default-library *ast.SourceFile pointers in admission's
// reference-counted shared AST pool (7/8 of each file's weighted units in the
// pool + 1/8 private per reservation = exact solo weight, discounting only ASTs
// currently co-owned by another live Program and automatically transferring
// base ownership if the first closes).
func (r *programReservation) finishBuildWithASTs(actualFullWeight int, asts []*ast.SourceFile) {
	if r == nil {
		return
	}
	actualFullWeight = max(0, actualFullWeight)
	a := r.admission
	a.mu.Lock()
	defer a.mu.Unlock()
	prevTotal := a.memUsedLocked()
	woke := r.releaseBuildSlotsLocked()
	if r.holdsProgram {
		r.releaseProgramASTsLocked()
		poolShare := 0
		if len(asts) > 0 {
			if a.liveASTs == nil {
				a.liveASTs = make(map[*ast.SourceFile]liveASTRefs, len(asts))
			}
			totalEighths := 0
			external := false
			for _, sf := range asts {
				if sf == nil {
					external = true
					continue
				}
				totalEighths += a.addProgramASTLocked(sf, external)
			}
			r.programASTs = asts
			poolShare = (7 * totalEighths) / (8 * program.SourceFileWeightUnitEighths)
		}
		privateWeight := max(0, actualFullWeight-poolShare)
		a.privateMemUsed += privateWeight - r.memWeight
		r.memWeight = privateWeight
		a.recordWavePeakMemLocked()
		if a.memUsedLocked() < prevTotal {
			woke = true
		}
	}
	if woke {
		a.notify()
	}
}

// acquireCheckerMemory reserves up to totalBytes of the concurrent checker
// memory budget before a unit instantiates TypeScript checkers. It governs
// concurrently executing work within this admission cycle (bounding total live
// checker memory when Programs are released on unit completion, whereas phased
// modes such as ProgramPhases / --fix --type-check retain prepared Programs
// across phases so Phase-2 native lint reuses warmed checkers). It is
// idempotent when the reservation already holds at least totalBytes, always
// admits immediately when no other unit holds checker memory (guaranteeing
// forward progress for a single oversized project), and unblocks promptly on
// context cancellation.
func (r *programReservation) acquireCheckerMemory(ctx context.Context, totalBytes uint64, perCheckerBytes uint64) error {
	if r == nil || totalBytes == 0 {
		return nil
	}
	a := r.admission
	a.mu.Lock()
	var (
		waitingChecker bool
		stopCancel     func() bool
	)
	defer func() {
		r.setHoldingCheckerWaitingLocked(false)
		if waitingChecker {
			a.checkerWaiters--
			a.notify()
		}
		a.mu.Unlock()
		if stopCancel != nil {
			stopCancel()
		}
	}()

	for {
		if a.checkerMemBudget == 0 || r.checkerMemBytes >= totalBytes {
			return nil
		}
		need := totalBytes - r.checkerMemBytes
		if r.canAcquireAdditionalCheckerBytesLocked(need) {
			r.addCheckerMemoryBytesLocked(need)
			r.perCheckerBytes = perCheckerBytes
			if waitingChecker {
				a.notify()
			}
			return nil
		}
		if ctx != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		if !waitingChecker {
			waitingChecker = true
			a.checkerWaiters++
		}
		if r.checkerMemBytes > 0 && r.activeChildren == 0 && r.activeChildCheckerBytesLocked() == 0 {
			r.setHoldingCheckerWaitingLocked(true)
		} else {
			r.setHoldingCheckerWaitingLocked(false)
		}
		if stopCancel == nil && ctx != nil && ctx.Done() != nil {
			stopCancel = context.AfterFunc(ctx, func() {
				a.mu.Lock()
				a.cond.Broadcast()
				a.mu.Unlock()
			})
		}
		a.cond.Wait()
	}
}

// acquireProgramCheckerMemory ensures r holds at least targetBytesForProg
// attributed to prog, waiting on admission's checker memory budget only for
// the positive delta while preserving every other live Program's reservation.
func (r *programReservation) acquireProgramCheckerMemory(
	ctx context.Context,
	prog *program.Program,
	targetBytesForProg uint64,
	perCheckerBytes uint64,
) error {
	if r == nil || prog == nil || targetBytesForProg == 0 {
		return nil
	}
	a := r.admission
	a.mu.Lock()
	var (
		waitingChecker bool
		stopCancel     func() bool
	)
	defer func() {
		r.setHoldingCheckerWaitingLocked(false)
		if waitingChecker {
			a.checkerWaiters--
			a.notify()
		}
		a.mu.Unlock()
		if stopCancel != nil {
			stopCancel()
		}
	}()

	for {
		if a.checkerMemBudget == 0 {
			return nil
		}
		if r.programCheckerBytes[prog] >= targetBytesForProg {
			if len(r.programCheckerBytes) == 1 && r.checkerMemBytes == r.programCheckerBytes[prog] {
				r.perCheckerBytes = perCheckerBytes
			}
			return nil
		}
		need := targetBytesForProg - r.programCheckerBytes[prog]
		if r.canAcquireAdditionalCheckerBytesLocked(need) {
			r.addCheckerMemoryBytesLocked(need)
			if r.programCheckerBytes == nil {
				r.programCheckerBytes = make(map[*program.Program]uint64, 2)
			}
			r.programCheckerBytes[prog] = targetBytesForProg
			if len(r.programCheckerBytes) == 1 && r.checkerMemBytes == targetBytesForProg {
				r.perCheckerBytes = perCheckerBytes
			} else {
				r.perCheckerBytes = 0
			}
			if waitingChecker {
				a.notify()
			}
			return nil
		}
		if ctx != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		if !waitingChecker {
			waitingChecker = true
			a.checkerWaiters++
		}
		if r.checkerMemBytes > 0 && r.activeChildren == 0 && r.activeChildCheckerBytesLocked() == 0 {
			r.setHoldingCheckerWaitingLocked(true)
		} else {
			r.setHoldingCheckerWaitingLocked(false)
		}
		if stopCancel == nil && ctx != nil && ctx.Done() != nil {
			stopCancel = context.AfterFunc(ctx, func() {
				a.mu.Lock()
				a.cond.Broadcast()
				a.mu.Unlock()
			})
		}
		a.cond.Wait()
	}
}

// ensureProgramCheckerAnchors atomically guarantees that every typed-plugin
// Program in anchors has at least its single-anchor checker cost reserved on r
// without holding partial anchors across a budget wait and without disturbing
// higher live reservations held by non-shrinkable sibling Programs.
func (r *programReservation) ensureProgramCheckerAnchors(
	ctx context.Context,
	anchors []programCheckerAnchor,
) error {
	if r == nil || len(anchors) == 0 {
		return nil
	}
	if len(anchors) == 1 {
		a := anchors[0]
		if a.program == nil || a.anchorBytes == 0 {
			return nil
		}
		return r.acquireProgramCheckerMemory(ctx, a.program, a.anchorBytes, a.anchorBytes)
	}
	targets := make(map[*program.Program]uint64, len(anchors))
	for _, anchor := range anchors {
		if anchor.program == nil || anchor.anchorBytes == 0 {
			continue
		}
		if anchor.anchorBytes > targets[anchor.program] {
			targets[anchor.program] = anchor.anchorBytes
		}
	}
	if len(targets) == 0 {
		return nil
	}

	a := r.admission
	a.mu.Lock()
	var (
		waitingChecker bool
		stopCancel     func() bool
	)
	defer func() {
		r.setHoldingCheckerWaitingLocked(false)
		if waitingChecker {
			a.checkerWaiters--
			a.notify()
		}
		a.mu.Unlock()
		if stopCancel != nil {
			stopCancel()
		}
	}()

	for {
		if a.checkerMemBudget == 0 {
			return nil
		}
		var (
			need         uint64
			singleTarget uint64
			missingCount int
		)
		for prog, target := range targets {
			if cur := r.programCheckerBytes[prog]; cur < target {
				need = cappedAddUint64(need, target-cur, math.MaxUint64)
				missingCount++
				singleTarget = target
			}
		}
		if need == 0 {
			return nil
		}
		if r.canAcquireAdditionalCheckerBytesLocked(need) {
			r.addCheckerMemoryBytesLocked(need)
			if r.programCheckerBytes == nil {
				r.programCheckerBytes = make(map[*program.Program]uint64, len(targets))
			}
			for prog, target := range targets {
				if r.programCheckerBytes[prog] < target {
					r.programCheckerBytes[prog] = target
				}
			}
			if len(r.programCheckerBytes) == 1 && missingCount == 1 && r.checkerMemBytes == singleTarget {
				r.perCheckerBytes = singleTarget
			} else {
				r.perCheckerBytes = 0
			}
			if waitingChecker {
				a.notify()
			}
			return nil
		}
		if ctx != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		if !waitingChecker {
			waitingChecker = true
			a.checkerWaiters++
		}
		if r.checkerMemBytes > 0 && r.activeChildren == 0 && r.activeChildCheckerBytesLocked() == 0 {
			r.setHoldingCheckerWaitingLocked(true)
		} else {
			r.setHoldingCheckerWaitingLocked(false)
		}
		if stopCancel == nil && ctx != nil && ctx.Done() != nil {
			stopCancel = context.AfterFunc(ctx, func() {
				a.mu.Lock()
				a.cond.Broadcast()
				a.mu.Unlock()
			})
		}
		a.cond.Wait()
	}
}

// tightenProgramCheckerMemory releases excess not-yet-materialized upper-bound
// checker memory added by this child's acquireChildProgram once post-admission
// slot resolution establishes a smaller exact slot count. It never drops below
// priorProgramCheckerBytes (preserving earlier Phase-1 or typed-plugin
// reservations) and does not credit GC pressure release.
func (r *programReservation) tightenProgramCheckerMemory(exactBytes uint64) {
	if r == nil || r.parent == nil {
		return
	}
	a := r.admission
	a.mu.Lock()
	defer a.mu.Unlock()
	if r.childFinished || r.program == nil || r.acquiredCheckerBytes == 0 {
		return
	}
	p := r.parent
	cur := p.programCheckerBytes[r.program]
	floor := max(exactBytes, r.priorProgramCheckerBytes)
	if cur <= floor {
		return
	}
	excess := min(cur-floor, r.acquiredCheckerBytes)
	if excess == 0 {
		return
	}
	if released := p.releaseCheckerMemoryBytesDeltaLocked(excess); released > 0 {
		r.acquiredCheckerBytes = satSubUint64(r.acquiredCheckerBytes, released)
		next := satSubUint64(cur, released)
		if next == 0 {
			delete(p.programCheckerBytes, r.program)
		} else if p.checkerMemBytes > 0 {
			p.programCheckerBytes[r.program] = next
		}
	}
}

func (r *programReservation) releaseProgramCheckerMemory(prog *program.Program) {
	if r == nil || prog == nil {
		return
	}
	a := r.admission
	a.mu.Lock()
	if bytes := r.programCheckerBytes[prog]; bytes > 0 {
		delete(r.programCheckerBytes, prog)
		r.releaseCheckerMemoryBytesLocked(bytes)
	}
	a.mu.Unlock()
}

func (r *programReservation) releaseCheckerMemoryBytesDeltaLocked(bytes uint64) uint64 {
	if bytes == 0 || r.checkerMemBytes == 0 {
		return 0
	}
	release := min(r.checkerMemBytes, bytes)
	r.checkerMemBytes -= release
	r.admission.checkerMemUsed -= release
	if r.checkerMemBytes == 0 {
		r.admission.checkerHolders--
		if r.holdingCheckerWaiting {
			r.holdingCheckerWaiting = false
			r.admission.holdingCheckerWaiters--
		}
		r.perCheckerBytes = 0
		if len(r.programCheckerBytes) > 0 {
			clear(r.programCheckerBytes)
			r.programCheckerBytes = nil
		}
	}
	r.admission.cond.Broadcast()
	r.admission.notify()
	return release
}

func (a *programAdmission) recordReleasedCheckerBytesLocked(
	prevMemUsed int,
	prevCheckerUsed uint64,
	releasedChecker uint64,
) {
	if releasedChecker == 0 {
		return
	}
	// Under pressure, synchronize the GC cycle before crediting an early
	// release so a later close-time sample observing an already-completed cycle
	// only clears older pre-cycle releases, never this newer release.
	if a.heapSampler != nil && a.liveHeapHardBudget > 0 && !a.pipelinedGCDisabled &&
		!a.isLowPressureLocked(max(prevMemUsed, a.wavePeakMemUsed), max(prevCheckerUsed, a.wavePeakCheckerUsed)) {
		a.sampleHeapLocked()
	}
	a.releasedCheckerBytesSinceGC += releasedChecker
}

func (r *programReservation) releaseCheckerMemoryBytesLocked(bytes uint64) {
	prevMemUsed := r.admission.memUsedLocked()
	prevCheckerUsed := r.admission.checkerMemUsed
	if release := r.releaseCheckerMemoryBytesDeltaLocked(bytes); release > 0 {
		r.admission.recordReleasedCheckerBytesLocked(prevMemUsed, prevCheckerUsed, release)
	}
}

func (r *programReservation) releaseCheckerBytesRetainingDeltaLocked(
	releasedBytes uint64,
	minRetainedCheckerBytes uint64,
) uint64 {
	if releasedBytes > 0 && r.checkerMemBytes > minRetainedCheckerBytes {
		avail := r.checkerMemBytes - minRetainedCheckerBytes
		return r.releaseCheckerMemoryBytesDeltaLocked(min(releasedBytes, avail))
	}
	return 0
}

func (r *programReservation) releaseReclaimedChecker() {
	if r == nil {
		return
	}
	a := r.admission
	a.mu.Lock()
	target := r
	perChecker := r.perCheckerBytes
	minRetained := uint64(0)
	if r.parent != nil {
		target = r.parent
		if perChecker == 0 {
			perChecker = target.perCheckerBytes
		}
		minRetained = r.minRetainedChecker
	}
	var release uint64
	if r.parent != nil && r.program != nil && len(target.programCheckerBytes) > 0 {
		if reserved := target.programCheckerBytes[r.program]; reserved > minRetained {
			avail := reserved - minRetained
			release = target.releaseCheckerMemoryBytesDeltaLocked(min(perChecker, avail))
			if release > 0 {
				next := satSubUint64(reserved, release)
				if next == 0 {
					delete(target.programCheckerBytes, r.program)
				} else {
					target.programCheckerBytes[r.program] = next
				}
			}
		}
	} else {
		release = target.releaseCheckerBytesRetainingDeltaLocked(perChecker, minRetained)
		if release > 0 && r.parent == nil && len(target.programCheckerBytes) == 1 {
			for prog, reserved := range target.programCheckerBytes {
				next := satSubUint64(reserved, release)
				if next == 0 {
					delete(target.programCheckerBytes, prog)
				} else {
					target.programCheckerBytes[prog] = next
				}
			}
		}
	}
	if release > 0 {
		prevMemUsed := a.memUsedLocked()
		prevCheckerUsed := a.checkerMemUsed + release
		a.recordReleasedCheckerBytesLocked(prevMemUsed, prevCheckerUsed, release)
	}
	a.mu.Unlock()
}

func (r *programReservation) releaseShrunkProgramsDeltaLocked(
	shrinks []programCheckerShrink,
) (totalReleased uint64, totalCredit uint64) {
	for _, s := range shrinks {
		if s.releasedBytes == 0 {
			continue
		}
		if s.program != nil {
			reserved := r.programCheckerBytes[s.program]
			if reserved <= s.anchorBytes {
				continue
			}
			avail := reserved - s.anchorBytes
			actual := r.releaseCheckerMemoryBytesDeltaLocked(min(s.releasedBytes, avail))
			if actual == 0 {
				continue
			}
			next := satSubUint64(reserved, actual)
			if next == 0 {
				delete(r.programCheckerBytes, s.program)
			} else {
				r.programCheckerBytes[s.program] = next
			}
			totalReleased = cappedAddUint64(totalReleased, actual, math.MaxUint64)
			totalCredit = cappedAddUint64(totalCredit, min(s.materializedBytes, actual), math.MaxUint64)
			continue
		}
		actual := r.releaseCheckerBytesRetainingDeltaLocked(s.releasedBytes, s.anchorBytes)
		if actual == 0 {
			continue
		}
		totalReleased = cappedAddUint64(totalReleased, actual, math.MaxUint64)
		totalCredit = cappedAddUint64(totalCredit, min(s.materializedBytes, actual), math.MaxUint64)
	}
	return totalReleased, totalCredit
}

func (r *programReservation) releaseReclaimedProgramCheckers(shrinks []programCheckerShrink) {
	if r == nil || len(shrinks) == 0 {
		return
	}
	a := r.admission
	a.mu.Lock()
	target := r
	if r.parent != nil {
		target = r.parent
	}
	prevMemUsed := a.memUsedLocked()
	prevCheckerUsed := a.checkerMemUsed
	if _, credit := target.releaseShrunkProgramsDeltaLocked(shrinks); credit > 0 {
		a.recordReleasedCheckerBytesLocked(prevMemUsed, prevCheckerUsed, credit)
	}
	a.mu.Unlock()
}

func (r *programReservation) releaseReclaimedCheckersRetaining(
	releasedBytes uint64,
	materializedBytes uint64,
	minRetainedCheckerBytes uint64,
) {
	if r == nil || releasedBytes == 0 {
		return
	}
	a := r.admission
	a.mu.Lock()
	target := r
	if r.parent != nil {
		target = r.parent
		minRetainedCheckerBytes = max(minRetainedCheckerBytes, r.minRetainedChecker)
	}
	if release := target.releaseCheckerBytesRetainingDeltaLocked(releasedBytes, minRetainedCheckerBytes); release > 0 {
		if credit := min(materializedBytes, release); credit > 0 {
			prevMemUsed := a.memUsedLocked()
			prevCheckerUsed := a.checkerMemUsed + release
			a.recordReleasedCheckerBytesLocked(prevMemUsed, prevCheckerUsed, credit)
		}
	}
	a.mu.Unlock()
}

func (r *programReservation) releaseAllCheckerMemory() {
	if r == nil {
		return
	}
	a := r.admission
	a.mu.Lock()
	r.releaseCheckerMemoryBytesLocked(r.checkerMemBytes)
	a.mu.Unlock()
}

// downgradeTypedAfterNative releases the active Program compute slot and excess
// native shards once pre-native diagnostics and native lint have joined, while
// keeping the typed Program's shared SourceFile ASTs registered until close,
// keeping any sibling syntax-only cache additive, and deducting only the weight
// of checker instances actually reclaimed.
func (r *programReservation) downgradeTypedAfterNative(retainedShards int, reclaimedCheckerWeight int) {
	r.downgradeTypedAfterNativeWithReclaimed(retainedShards, reclaimedCheckerWeight, 0, 0, 0)
}

func (r *programReservation) downgradeTypedAfterNativeWithShrunk(
	retainedShards int,
	reclaimedCheckerWeight int,
	shrinks []programCheckerShrink,
) {
	if r == nil {
		return
	}
	a := r.admission
	a.mu.Lock()
	defer a.mu.Unlock()
	if !r.holdsProgram {
		return
	}
	prevMemUsed := a.memUsedLocked()
	prevCheckerUsed := a.checkerMemUsed
	r.releaseBuildSlotsLocked()
	r.releaseProgramSlotLocked()
	retainedShards = max(0, min(retainedShards, r.remaining))
	r.setWorkersLocked(0)
	a.shards -= r.remaining - retainedShards
	r.remaining = retainedShards
	r.retained = retainedShards
	if reclaimedCheckerWeight > 0 {
		deduct := min(r.memWeight, reclaimedCheckerWeight)
		a.privateMemUsed -= deduct
		r.memWeight -= deduct
	}
	_, credit := r.releaseShrunkProgramsDeltaLocked(shrinks)
	a.recordReleasedCheckerBytesLocked(prevMemUsed, prevCheckerUsed, credit)
	a.notify()
}

func (r *programReservation) downgradeTypedAfterNativeWithReclaimed(
	retainedShards int,
	reclaimedCheckerWeight int,
	releasedBytes uint64,
	materializedBytes uint64,
	minRetainedCheckerBytes uint64,
) {
	if r == nil {
		return
	}
	a := r.admission
	a.mu.Lock()
	defer a.mu.Unlock()
	if !r.holdsProgram {
		return
	}
	prevMemUsed := a.memUsedLocked()
	prevCheckerUsed := a.checkerMemUsed
	r.releaseBuildSlotsLocked()
	r.releaseProgramSlotLocked()
	retainedShards = max(0, min(retainedShards, r.remaining))
	r.setWorkersLocked(0)
	a.shards -= r.remaining - retainedShards
	r.remaining = retainedShards
	r.retained = retainedShards
	if reclaimedCheckerWeight > 0 {
		deduct := min(r.memWeight, reclaimedCheckerWeight)
		a.privateMemUsed -= deduct
		r.memWeight -= deduct
	}
	releasedChecker := r.releaseCheckerBytesRetainingDeltaLocked(releasedBytes, minRetainedCheckerBytes)
	credit := min(materializedBytes, releasedChecker)
	a.recordReleasedCheckerBytesLocked(prevMemUsed, prevCheckerUsed, credit)
	a.notify()
}

func (r *programReservation) releaseProgramSlotLocked() {
	if !r.holdsProgram {
		return
	}
	a := r.admission
	r.holdsProgram = false
	r.updateIdleFloorLocked()
	a.programs--
	if r.untyped {
		a.untypedPrograms--
	}
}

// downgradeAfterNative releases the active Program compute slot and excess
// checker shards/memory once pre-native diagnostics and native lint have joined,
// leaving only syntax-only plugin dispatch in flight under activeUnits and
// memBudget bounds.
func (r *programReservation) downgradeAfterNative(retainedShards int, retainedWeight int) {
	r.downgradeAfterNativeWithRetainedASTs(retainedShards, retainedWeight, nil)
}

func (r *programReservation) downgradeAfterNativeWithRetainedASTs(
	retainedShards int,
	privateWeight int,
	retainedASTs []*ast.SourceFile,
) {
	if r == nil {
		return
	}
	a := r.admission
	a.mu.Lock()
	defer a.mu.Unlock()
	if !r.holdsProgram {
		return
	}
	prevMemUsed := a.memUsedLocked()
	prevCheckerUsed := a.checkerMemUsed
	r.releaseBuildSlotsLocked()
	r.releaseProgramSlotLocked()
	retainedShards = max(0, min(retainedShards, r.remaining))
	r.setWorkersLocked(0)
	a.shards -= r.remaining - retainedShards
	r.remaining = retainedShards
	r.retained = retainedShards
	a.privateMemUsed -= r.memWeight
	r.memWeight = 0
	releasedChecker := r.releaseCheckerMemoryBytesDeltaLocked(r.checkerMemBytes)
	r.releaseRetainedASTsLocked()
	r.releaseProgramASTsLocked()
	sizeHint := max(len(r.pluginASTs), len(retainedASTs))
	if a.liveASTs == nil && sizeHint > 0 {
		a.liveASTs = make(map[*ast.SourceFile]liveASTRefs, sizeHint)
	}
	if !r.pluginASTsPooled {
		r.pluginASTsPooled = true
		for sf := range r.pluginASTs {
			a.addRetainedASTLocked(sf)
		}
	}
	if len(retainedASTs) > 0 {
		for _, sf := range retainedASTs {
			a.addRetainedASTLocked(sf)
		}
		r.retainedASTs = retainedASTs
	}
	// Keep the active-plugin base floor independent of shared-pool AST
	// ownership so admission never depends on whether co-resident Programs
	// load shared trees before or after this unit finishes native lint.
	r.pluginBaseWeight = max(0, privateWeight)
	r.reconcilePluginPrivateLocked()
	a.recordReleasedCheckerBytesLocked(prevMemUsed, prevCheckerUsed, releasedChecker)
	a.recordWavePeakMemLocked()
	a.notify()
}

// close runs after the admitted Program work and any retained consumers join.
// It returns retained capacity, resident memory weight, and work skipped by an
// abnormal exit, and only then releases the unit and any active Program slot.
func (r *programReservation) close() {
	a := r.admission
	a.mu.Lock()
	defer a.mu.Unlock()
	r.syntaxSessionClosed = true
	prevMemUsed := a.memUsedLocked()
	prevCheckerUsed := a.checkerMemUsed
	r.setWorkersLocked(0)
	if r.childWorkers > 0 {
		a.activeWorkers -= r.childWorkers
		r.childWorkers = 0
	}
	a.shards -= r.remaining
	a.privateMemUsed -= r.memWeight + r.syntaxWeight
	r.memWeight = 0
	r.syntaxWeight = 0
	r.pluginBaseWeight = 0
	r.syntaxParsedASTs = 0
	justReleasedChecker := r.releaseCheckerMemoryBytesDeltaLocked(r.checkerMemBytes)
	r.releasePluginASTsLocked()
	r.releaseProgramASTsLocked()
	r.releaseRetainedASTsLocked()
	r.releaseBuildSlotsLocked()
	r.releaseProgramSlotLocked()
	if r.untyped {
		r.untyped = false
		a.untypedUnits--
	}
	a.activeUnits--
	a.onUnitReleasedLocked(prevMemUsed, prevCheckerUsed, justReleasedChecker)
	a.notify()
}

// lintWorkGroup joins every admitted native borrower before re-raising an
// abnormal worker exit. Nested checker shards use the same barrier, so a
// project task cannot end while one of its file workers still uses it.
type lintWorkGroup struct {
	work   core.WorkGroup
	panics workerPanic
}

// workerPanic preserves the original panic until all sibling borrowers join.
type workerPanic struct {
	panicOnce  sync.Once
	aborted    atomic.Bool
	panicValue any
}

func newLintWorkGroup(singleThreaded bool) *lintWorkGroup {
	return &lintWorkGroup{work: core.NewWorkGroup(core.WorkGroupConcurrency(singleThreaded))}
}

func (w *lintWorkGroup) Queue(run func()) {
	w.work.Queue(func() {
		w.panics.run(run)
	})
}

func (w *lintWorkGroup) RunAndWait() {
	w.work.RunAndWait()
	w.panics.rethrow()
}

func (p *workerPanic) run(run func()) {
	if p.aborted.Load() {
		return
	}
	completed := false
	defer func() {
		if completed {
			return
		}
		value := recover()
		if value == nil {
			value = errors.New("linter: worker exited without completing")
		}
		p.panicOnce.Do(func() {
			p.panicValue = value
			p.aborted.Store(true)
		})
	}()
	run()
	completed = true
}

func (p *workerPanic) rethrow() {
	if p.aborted.Load() {
		panic(p.panicValue)
	}
}
