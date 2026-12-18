package linter

import (
	"cmp"
	"context"
	"errors"
	"runtime"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/web-infra-dev/rslint/internal/linter/sysmem"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
)

// lintExecution owns private, consumable task slots. The immutable plan and
// producer slices are borrowed only during preparation, never during execution.
// Closing a task drops our references without modifying its Program or ASTs.
type lintExecution struct {
	programs                 []*programLintPlan
	typeCheckPrograms        []*program.Program
	execIndexByPlan          []int
	plannedElastic           []bool
	plannedTypedPlugin       []bool
	plannedSharedPool        []bool
	plannedPinnedAfterNative []bool
	pinnedResidentMem        int
	plannedPoolID            []int
	plannedPoolCount         int
	preChargedFallbackPools  []bool
	retainTargetASTs         bool
	autofixRecorder          *autofixObservationRecorder
	options                  programRunOptions
	completePrograms         bool
	typeCheck                bool
	projectTypeCheckSources  bool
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
		execution.execIndexByPlan = make([]int, len(opts.LintPlan.programs))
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
				execution.execIndexByPlan[progIdx] = -1
				continue
			}
			// Only the task container is private. Its files and rules remain
			// immutable shared content, including when a caller reuses the plan.
			execution.execIndexByPlan[progIdx] = len(execution.programs)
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
	e.execIndexByPlan = nil
	e.plannedElastic = nil
	e.plannedTypedPlugin = nil
	e.plannedSharedPool = nil
	e.plannedPinnedAfterNative = nil
	e.pinnedResidentMem = 0
	e.plannedPoolID = nil
	e.plannedPoolCount = 0
	e.preChargedFallbackPools = nil
	e.retainTargetASTs = false
	if e.autofixRecorder != nil {
		clear(e.autofixRecorder.programSlots)
		e.autofixRecorder.programSlots = nil
		e.autofixRecorder.typeCheckProgramSlots = nil
		e.autofixRecorder = nil
	}
}

func (e *lintExecution) isPlannedElastic(index int, source *program.Program) bool {
	if index >= 0 && index < len(e.plannedElastic) {
		return e.plannedElastic[index]
	}
	if e.options.elasticDecisionSet {
		return e.options.elasticEnabled
	}
	return isElasticProgram(source, e.options.SingleThreaded, e.typeCheck)
}

func (e *lintExecution) typeCheckWork(source *program.Program) int {
	if e.completePrograms && e.typeCheck && source.CanProvideProgramDiagnostics() {
		return programCheckerHint(source)
	}
	return 0
}

func (e *lintExecution) run(consumer rule.DiagnosticConsumer) (*LintResult, [][]collectedTypeCheckDiagnostic) {
	return e.runContext(context.Background(), consumer)
}

func (e *lintExecution) runContext(ctx context.Context, consumer rule.DiagnosticConsumer) (*LintResult, [][]collectedTypeCheckDiagnostic) {
	if ctx == nil {
		ctx = context.Background()
	}
	defer e.close()
	defer e.options.reservation.releaseNativeElasticMem()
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
			typeResults = runTypeCheckAcrossPrograms(typeCheckRequest{
				Context:        ctx,
				Programs:       programs,
				SingleThreaded: e.options.SingleThreaded || (e.options.reservation != nil && e.options.elasticSerialOnly),
				ProjectSources: e.projectTypeCheckSources,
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
		runProgram := func(
			index int,
			reservation *programReservation,
			elasticMode bool,
			perExtraCheckerWeight int,
			fallbackCharged []bool,
		) {
			task := e.programs[index]
			e.programs[index] = nil
			var slot *autofixProgramSlot
			if index < len(programSlots) {
				slot = programSlots[index]
				programSlots[index] = nil
			}
			defer func() { *task = programLintPlan{} }()
			defer reservation.releaseNativeElasticMem()
			if ctx.Err() != nil {
				reservation.ready(0)
				return
			}
			if slot != nil && slot.reuseProject {
				reservation.ready(0)
				for fileIdx := range task.files {
					currFile := task.files[fileIdx].file
					for _, cached := range slot.record.files[fileIdx].diagnostics {
						consumer.Report(cached.materialize(currFile))
					}
				}
				programResults[index] = programLintResult{
					lintedFileCount: int32(len(task.files)),
					executedRules:   cloneExecutedRuleSet(slot.record.executedRules),
				}
				return
			}
			// Collect program diagnostics before native lint rules acquire
			// checkers so rule-driven out-of-order type queries cannot shift or
			// suppress TypeScript diagnostics on the shared checker.
			if preceding := e.typeCheckWork(task.program); preceding > 0 {
				reservation.ensureAtLeast(preceding)
				typeResults[index] = runTypeCheckForProgram(ctx, task.program, e.projectTypeCheckSources)
				if ctx.Err() != nil {
					reservation.ready(0)
					return
				}
			}
			options := e.options
			options.reservation = reservation
			options.elasticEnabled = elasticMode
			options.perExtraCheckerWeight = perExtraCheckerWeight
			options.usesTypedPlugin = index >= 0 && index < len(e.plannedTypedPlugin) && e.plannedTypedPlugin[index]
			options.sharedPool = index >= 0 && index < len(e.plannedSharedPool) && e.plannedSharedPool[index]
			options.poolID = -1
			if index >= 0 && index < len(e.plannedPoolID) {
				options.poolID = e.plannedPoolID[index]
			}
			options.fallbackChargedPools = fallbackCharged
			if e.options.reservation != nil && reservation == nil {
				options.retainedCheckerReservation = e.options.reservation
			}
			programResults[index] = runLintRulesInProgramWithAutofix(ctx, task, options, consumer, slot)
			if slot != nil {
				slot.finishProgram(task.program, programResults[index].executedRules)
			}
		}
		if len(e.programs) == 1 && e.options.reservation != nil {
			// Loading already acquired this reservation. Transfer its progress
			// notifications to the native shards instead of admitting twice.
			elasticMode := e.isPlannedElastic(0, e.programs[0].program)
			runProgram(0, e.options.reservation, elasticMode, e.options.perExtraCheckerWeight, e.preChargedFallbackPools)
		} else if e.options.reservation != nil && e.options.elasticSerialOnly {
			// Grouped multi-Program load under an outer admission reservation:
			// run each Program serially within the load's reserved shards while
			// preserving prepare-time elastic classifications and gating any
			// concurrent static fallback through the outer reservation.
			func() {
				defer e.options.reservation.ready(0)
				var fallbackCharged []bool
				if poolCount := max(e.plannedPoolCount, len(e.preChargedFallbackPools)); poolCount > 0 {
					fallbackCharged = make([]bool, poolCount)
					copy(fallbackCharged, e.preChargedFallbackPools)
				}
				for index := range e.programs {
					if ctx.Err() != nil {
						break
					}
					elasticMode := e.isPlannedElastic(index, e.programs[index].program)
					runProgram(index, nil, elasticMode, e.options.perExtraCheckerWeight, fallbackCharged)
				}
			}()
		} else {
			budget := max(1, runtime.GOMAXPROCS(0))
			var memBudget, maxPrograms, soloExtraMemBudget int
			var memLimit sysmem.MemoryLimit
			var runIndices []int
			var estimates, weights, elasticReserves, preChargedRetainedMems, elasticExtraWeights, maxCheckers, taskPoolIDs, taskPinBaseOffsets []int
			var elasticPrograms []bool
			var initialWorks []int64
			var initialPinnedByPool []int
			var poolRemainingTasks []int
			var initialPoolKeepPinned []bool
			var prePinnedRetainedASTs []*ast.SourceFile
			initialPinnedMem := e.pinnedResidentMem
			needsAdmission := false
			hasElasticProgram := false
			if !e.options.SingleThreaded && len(e.programs) > 1 {
				memBudget, maxPrograms, soloExtraMemBudget, memLimit = effectiveElasticSchedulingLimits(budget)
				poolCount := e.plannedPoolCount
				assignedPoolID := make([]int, len(e.programs))
				var fallbackPoolIDByKey map[program.CheckerPoolID]int
				for index, task := range e.programs {
					if index < len(e.plannedPoolID) && e.plannedPoolID[index] >= 0 {
						assignedPoolID[index] = e.plannedPoolID[index]
						if assignedPoolID[index]+1 > poolCount {
							poolCount = assignedPoolID[index] + 1
						}
						continue
					}
					if fallbackPoolIDByKey == nil {
						fallbackPoolIDByKey = make(map[program.CheckerPoolID]int, len(e.programs))
					}
					key := task.program.CheckerPoolIdentity()
					pid, ok := fallbackPoolIDByKey[key]
					if !ok {
						pid = poolCount
						fallbackPoolIDByKey[key] = pid
						poolCount++
					}
					assignedPoolID[index] = pid
				}
				if poolCount > 0 {
					initialPinnedByPool = make([]int, poolCount)
					poolRemainingTasks = make([]int, poolCount)
					initialPoolKeepPinned = make([]bool, poolCount)
				}
				addInitialPoolPin := func(poolID int, weight int) {
					if weight <= 0 {
						return
					}
					if poolID >= 0 && poolID < len(initialPinnedByPool) {
						if prev := initialPinnedByPool[poolID]; weight > prev {
							initialPinnedMem += weight - prev
							initialPinnedByPool[poolID] = weight
						}
						return
					}
					initialPinnedMem += weight
				}
				// Replay unchanged autofix projects up front so unpinned reused
				// Programs release their references before sibling admission
				// starts, while pinned reused Programs (owner-leased or typed-
				// plugin) seed initialPinnedMem instead of sitting at weight 0
				// behind heavier LPT siblings.
				runIndices = make([]int, 0, len(e.programs))
				for index, task := range e.programs {
					var slot *autofixProgramSlot
					if index < len(programSlots) {
						slot = programSlots[index]
					}
					if slot != nil && slot.reuseProject {
						pinAfter := index < len(e.plannedPinnedAfterNative) && e.plannedPinnedAfterNative[index]
						pid := assignedPoolID[index]
						if pinAfter {
							if pid >= 0 && pid < len(initialPoolKeepPinned) {
								initialPoolKeepPinned[pid] = true
							}
							typed := task.program.CanProvideProgramDiagnostics() || task.program.HasReclaimableCheckerPool()
							weightFiles := loadedProgramWeightFiles(task.program)
							populated := task.program.PopulatedCheckerCount()
							if typed && !task.program.HasReclaimableCheckerPool() {
								populated = max(populated, programCheckerHint(task.program))
							}
							if index < len(e.plannedTypedPlugin) && e.plannedTypedPlugin[index] {
								populated = max(1, populated)
								if !e.isPlannedElastic(index, task.program) || !task.program.CanRunElasticNativeLint() {
									populated = max(populated, programCheckerHint(task.program))
								}
							}
							if populated > 0 {
								addInitialPoolPin(pid, estimateProgramMemoryWeight(typed, weightFiles, len(task.files), populated))
							} else if weightFiles > 0 || len(task.files) > 0 {
								addInitialPoolPin(pid, estimateProgramMemoryWeight(false, weightFiles, len(task.files), 1))
							}
						} else if e.retainTargetASTs {
							for fileIdx := range task.files {
								if sf := task.files[fileIdx].file; sf != nil {
									prePinnedRetainedASTs = append(prePinnedRetainedASTs, sf)
								}
							}
						}
						e.programs[index] = nil
						programSlots[index] = nil
						if ctx.Err() == nil {
							for fileIdx := range task.files {
								currFile := task.files[fileIdx].file
								for _, cached := range slot.record.files[fileIdx].diagnostics {
									consumer.Report(cached.materialize(currFile))
								}
							}
							programResults[index] = programLintResult{
								lintedFileCount: int32(len(task.files)),
								executedRules:   cloneExecutedRuleSet(slot.record.executedRules),
							}
						}
						*task = programLintPlan{}
						continue
					}
					runIndices = append(runIndices, index)
				}

				expectedCap := max(1, budget/max(1, maxPrograms))
				var elasticPoolCounts map[program.CheckerPoolID]int
				for _, index := range runIndices {
					task := e.programs[index]
					pid := assignedPoolID[index]
					if pid >= 0 && pid < len(poolRemainingTasks) {
						poolRemainingTasks[pid]++
					}
					typed := task.program.CanProvideProgramDiagnostics() || task.program.HasReclaimableCheckerPool()
					if typed {
						if populated := task.program.PopulatedCheckerCount(); populated > 0 {
							weightFiles := loadedProgramWeightFiles(task.program)
							addInitialPoolPin(pid, estimateProgramMemoryWeight(true, weightFiles, len(task.files), populated))
						}
					}
					if e.options.reservation == nil && e.typeCheckWork(task.program) == 0 &&
						e.isPlannedElastic(index, task.program) && task.program.CanRunElasticNativeLint() {
						if elasticPoolCounts == nil {
							elasticPoolCounts = make(map[program.CheckerPoolID]int, len(runIndices))
						}
						elasticPoolCounts[task.program.CheckerPoolIdentity()]++
					}
				}
				if len(runIndices) > 0 {
					estimates = make([]int, len(runIndices))
					weights = make([]int, len(runIndices))
					elasticReserves = make([]int, len(runIndices))
					preChargedRetainedMems = make([]int, len(runIndices))
					elasticExtraWeights = make([]int, len(runIndices))
					elasticPrograms = make([]bool, len(runIndices))
					maxCheckers = make([]int, len(runIndices))
					initialWorks = make([]int64, len(runIndices))
					taskPoolIDs = make([]int, len(runIndices))
					taskPinBaseOffsets = make([]int, len(runIndices))
					totalShards, totalWeight := 0, 0
					for pos, index := range runIndices {
						task := e.programs[index]
						pid := assignedPoolID[index]
						taskPoolIDs[pos] = pid
						prePinned := 0
						if pid >= 0 && pid < len(initialPinnedByPool) {
							prePinned = initialPinnedByPool[pid]
						}
						taskPinBaseOffsets[pos] = prePinned
						preceding := e.typeCheckWork(task.program)
						elastic := e.options.reservation == nil &&
							preceding == 0 &&
							e.isPlannedElastic(index, task.program) &&
							task.program.CanRunElasticNativeLint()
						initialWorks[pos] = max(int64(1), int64(max(len(task.files), 1))*elasticEstimatedWorkUsPerFile)
						if elastic {
							hasElasticProgram = true
							elasticPrograms[pos] = true
							weightFiles := loadedProgramWeightFiles(task.program)
							hintCheckers := max(
								programCheckerHint(task.program),
								program.PlannedCheckerCount(e.options.SingleThreaded, len(task.files), weightFiles, task.program.Options()),
							)
							expectedCheckers := min(hintCheckers, expectedCap)
							extraWeight := extraCheckerMemoryWeight(max(weightFiles, len(task.files)))
							reserve := max(0, expectedCheckers-1) * extraWeight
							if soloExtraMemBudget > 0 {
								reserve = min(reserve, soloExtraMemBudget)
							}
							preCharged := 0
							if task.program.HasRetainedPrimaryChecker() || elasticPoolCounts[task.program.CheckerPoolIdentity()] > 1 {
								preCharged = extraWeight
								reserve = max(0, reserve-preCharged)
							}
							fullBase := estimateProgramMemoryWeight(true, weightFiles, len(task.files), 1)
							incrementalBase := max(0, fullBase-prePinned)
							estimates[pos] = estimateElasticProgramLintShards(task, budget)
							maxCheckers[pos] = max(estimates[pos], hintCheckers)
							weights[pos] = incrementalBase + preCharged + reserve
							elasticReserves[pos] = reserve
							preChargedRetainedMems[pos] = preCharged
							elasticExtraWeights[pos] = extraWeight
						} else {
							estimates[pos] = max(estimateProgramLintShards(task, budget), preceding)
							maxCheckers[pos] = estimates[pos]
							fullBase := e.estimateProgramMemoryWeight(task)
							weights[pos] = max(0, fullBase-prePinned)
						}
						totalShards += estimates[pos]
						totalWeight += weights[pos]
					}
					retainedASTMem := (len(prePinnedRetainedASTs) + 1) / 2
					needsAdmission = len(runIndices) > maxPrograms ||
						totalShards > budget ||
						totalWeight+initialPinnedMem+retainedASTMem > memBudget ||
						(len(runIndices) > 1 && hasElasticProgram)
				}
			}
			if !e.options.SingleThreaded && needsAdmission {
				admission := newProgramAdmission(budget, maxPrograms, memBudget)
				admission.soloExtraMemBudget = soloExtraMemBudget
				admission.heap.limit = memLimit
				admission.pinnedMem = initialPinnedMem
				admission.pinnedByPool = initialPinnedByPool
				admission.poolRemainingTasks = poolRemainingTasks
				admission.poolKeepPinned = initialPoolKeepPinned
				admission.taskPinnedWeights = taskPinBaseOffsets
				if len(prePinnedRetainedASTs) > 0 {
					admission.liveASTs = make(map[*ast.SourceFile]liveASTRefs, len(prePinnedRetainedASTs))
					for _, sf := range prePinnedRetainedASTs {
						admission.addRetainedASTLocked(sf)
					}
					admission.pinnedRetainedASTs = [][]*ast.SourceFile{prePinnedRetainedASTs}
				}
				admission.runWithTaskPlanAndWork(estimates, weights, nil, maxCheckers, initialWorks, func(pos int, reservation *programReservation) {
					index := runIndices[pos]
					if elasticReserves[pos] > 0 || preChargedRetainedMems[pos] > 0 {
						reservation.splitElasticStartupMem(elasticReserves[pos], preChargedRetainedMems[pos])
					}
					pinAfter := index >= 0 && index < len(e.plannedPinnedAfterNative) && e.plannedPinnedAfterNative[index]
					var responseASTs []*ast.SourceFile
					if !pinAfter && e.retainTargetASTs {
						if task := e.programs[index]; task != nil && len(task.files) > 0 {
							responseASTs = make([]*ast.SourceFile, 0, len(task.files))
							for fileIdx := range task.files {
								if sf := task.files[fileIdx].file; sf != nil {
									responseASTs = append(responseASTs, sf)
								}
							}
						}
					}
					reservation.configureSingleLoadPinning(taskPoolIDs[pos], pinAfter, taskPinBaseOffsets[pos], responseASTs)
					runProgram(index, reservation, elasticPrograms[pos], elasticExtraWeights[pos], nil)
				})
			} else {
				work := newLintWorkGroup(e.options.SingleThreaded)
				for index := range e.programs {
					if e.programs[index] == nil {
						continue
					}
					elasticMode := e.isPlannedElastic(index, e.programs[index].program)
					work.Queue(func() { runProgram(index, nil, elasticMode, 0, nil) })
				}
				work.RunAndWait()
			}
		}
		e.programs = nil
	} else if e.options.reservation != nil {
		// No native programs to run (e.g. plugin-only load with nil RulesForFile):
		// release phantom wanted-shard demand immediately before any plugin IPC.
		e.options.reservation.ready(0)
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

func isElasticProgram(source *program.Program, singleThreaded bool, typeCheck bool) bool {
	if singleThreaded || typeCheck || source == nil {
		return false
	}
	return source.CanRunElasticNativeLint()
}

func estimateElasticProgramLintShards(plan *programLintPlan, maxWorkers int) int {
	capable, plain := 0, 0
	for _, file := range plan.files {
		if file.rules == nil || len(file.rules.native) == 0 {
			continue
		}
		if file.hasTypeChecker {
			capable++
		} else {
			plain++
		}
	}
	if capable == 0 {
		return max(1, checkerFreeLintWorkerCount(plain, maxWorkers))
	}
	return 1
}

// estimateProgramLintShards reads only the frozen native file projection. It
// must not acquire a checker: admission precedes binding/checker creation.
// The executor corrects this hint after discovering the actual associations.
func estimateProgramLintShards(plan *programLintPlan, maxWorkers int) int {
	capable, plain := 0, 0
	for _, file := range plan.files {
		if file.rules == nil || len(file.rules.native) == 0 {
			continue
		}
		if file.hasTypeChecker {
			capable++
		} else {
			plain++
		}
	}
	if capable == 0 {
		return max(1, checkerFreeLintWorkerCount(plain, maxWorkers))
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
	// maxAdmittedPrograms is the baseline concurrent Program cap up to 19 cores
	// (4 x 4 = 16 checkers); maxAdmittedProgramsCeiling bounds smooth scaling on
	// 20-64+ core high-RAM servers without unbounded resident AST/checker heaps.
	maxAdmittedPrograms        = 4
	maxAdmittedProgramsCeiling = 16

	// maxConcurrentProgramBuilds bounds simultaneous pending Acquire() calls on
	// thin-root units (GenerationLoad.ThinRoot) so post-Acquire weight
	// reconciliation observes real transitive module graphs before later thin-root
	// units are admitted, without throttling normal root-enumerated subprojects.
	maxConcurrentProgramBuilds = 3
	maxBackfillSkips           = 4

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
	typedProgramBaseWeight        = 150 // bundled lib.d.ts, @types/*, and first checker
	maxExtraCheckerWeight         = 80  // per additional checker in a medium/large Program (<= 8k files)
	minExtraCheckerWeight         = 35  // per additional checker in a small Program
	largeExtraCheckerSlopeStart   = 8_000
	largeExtraCheckerSlopeDiv     = 100
	hugeExtraCheckerWeight        = 240  // smooth upper bound per additional checker on >=24k-file graphs
	untypedProgramMinWeight       = 60   // minimum floor for checker-free AST batches
	elasticEstimatedWorkUsPerFile = 5000 // ~5ms/file prior matching OnWorkProgress microsecond units
)

func extraCheckerMemoryWeight(files int) int {
	if files > largeExtraCheckerSlopeStart {
		return min(hugeExtraCheckerWeight, maxExtraCheckerWeight+(files-largeExtraCheckerSlopeStart)/largeExtraCheckerSlopeDiv)
	}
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

// loadedProgramWeightFiles counts non-default-library SourceFiles in an already
// constructed Program so transitive imports and external @types/* packages are
// priced accurately without double-counting bundled lib.*.d.ts on top of
// typedProgramBaseWeight.
func loadedProgramWeightFiles(prog *program.Program) int {
	return prog.NonDefaultLibrarySourceFileCount()
}

func (e *lintExecution) estimateProgramMemoryWeight(plan *programLintPlan) int {
	typed := plan.program.CanProvideProgramDiagnostics()
	checkers := 0
	if typed {
		checkers = programCheckerHint(plan.program)
	}
	return estimateProgramMemoryWeight(typed, loadedProgramWeightFiles(plan.program), len(plan.files), checkers)
}

type scheduledProgramTask struct {
	index        int
	estimate     int
	maxCheckers  int
	weight       int
	pinnedWeight int
	initialWork  int64
	thinRoot     bool
	skipped      int
}

// heapController provides closed-loop runtime heap feedback using lock-free
// runtime/metrics samples cached for heapSampleInterval, with separate soft
// stop-scale-up, high GC-gated yield, and emergency yield watermarks to avoid
// sawtooth jitter or thundering-herd scale-downs. All methods require the
// caller's mutex to be held.
type heapController struct {
	limit              sysmem.MemoryLimit
	snap               runtimeHeapSnapshot
	sampledAt          time.Time
	hasSample          bool
	lastYieldGC        uint64
	hasYielded         bool
	lastEmergencyYield time.Time
}

func (h *heapController) sampleLocked() runtimeHeapSnapshot {
	now := heapClockNow()
	if h.hasSample && heapSampleInterval > 0 && now.Sub(h.sampledAt) < heapSampleInterval {
		return h.snap
	}
	h.snap = readRuntimeHeap()
	h.sampledAt = now
	h.hasSample = true
	return h.snap
}

func (h *heapController) blocksScaleUpLocked(burst bool) bool {
	snap := h.sampleLocked()
	th := computeHeapPressureThresholds(h.limit, snap.goMemLimit)
	if th.softStopBytes == 0 {
		return false
	}
	limitBytes := th.softStopBytes
	if burst {
		limitBytes = th.burstSoftStopBytes
	}
	return max(snap.liveBytes, snap.inUseBytes) >= limitBytes
}

// blocksProgramAdmissionLocked gates admitting an additional concurrent Program
// when retained live heap has reached the soft-stop watermark (70% GOMEMLIMIT /
// 55% host RAM) or active allocated footprint has reached the emergency-yield
// watermark (92% / 80%), avoiding sawtooth stalls on transient pre-GC garbage.
// Callers always admit when activeUnits == 0 so forward progress is guaranteed
// even before a GC cycle completes.
func (h *heapController) blocksProgramAdmissionLocked() bool {
	snap := h.sampleLocked()
	th := computeHeapPressureThresholds(h.limit, snap.goMemLimit)
	if th.softStopBytes == 0 {
		return false
	}
	if snap.liveBytes >= th.softStopBytes {
		return true
	}
	return th.emergencyYieldBytes > 0 && snap.inUseBytes >= th.emergencyYieldBytes
}

func (h *heapController) requestsYieldLocked(burst bool) (yield bool, emergency bool, snap runtimeHeapSnapshot) {
	snap = h.sampleLocked()
	th := computeHeapPressureThresholds(h.limit, snap.goMemLimit)
	yieldBytes := th.highYieldBytes
	if burst {
		// Burst helpers stop scaling up at burstSoftStopBytes (56%/44%) and
		// yield on sawtooth-free live heap at softStopBytes (70%/55%), keeping
		// an 11-14% hysteresis band and GC-cycle anti-stampede gating.
		yieldBytes = th.softStopBytes
	}
	if yieldBytes == 0 {
		return false, false, snap
	}
	now := heapClockNow()
	if th.emergencyYieldBytes > 0 && snap.inUseBytes >= th.emergencyYieldBytes {
		if h.lastEmergencyYield.IsZero() || now.Sub(h.lastEmergencyYield) >= emergencyYieldCooldown || (!h.hasYielded || snap.gcCycles > h.lastYieldGC) {
			return true, true, snap
		}
		return false, false, snap
	}
	if snap.liveBytes >= yieldBytes && (!h.hasYielded || snap.gcCycles > h.lastYieldGC) {
		return true, false, snap
	}
	return false, false, snap
}

func (h *heapController) commitYieldLocked(snap runtimeHeapSnapshot, emergency bool) {
	h.hasYielded = true
	h.lastYieldGC = snap.gcCycles
	if emergency {
		h.lastEmergencyYield = heapClockNow()
	}
}

// programAdmission reserves unfinished shards and resident memory weight before
// a Program can construct or create checkers. One dispatcher schedules pending
// units in LPT (heaviest-first) order with bounded non-blocking backfill;
// workers only notify it, so Program goroutines stay bounded without waiter queues.
type liveASTRefs struct {
	program  int32
	retained int32
}

type programAdmission struct {
	mu                 sync.Mutex
	upgradeCond        *sync.Cond
	changed            chan struct{}
	limit              int
	maxPrograms        int
	maxBuilding        int
	memBudget          int
	soloExtraMemBudget int
	shards             int
	programs           int
	building           int
	staticUpgradeWaits []*staticUpgradeWait
	activeUnits        int
	privateMemUsed     int
	pinnedMem          int
	activePinnedMem    int
	pinnedByPool       []int
	poolRemainingTasks []int
	poolKeepPinned     []bool
	taskPinnedWeights  []int
	pinnedASTs         [][]*ast.SourceFile
	pinnedRetainedASTs [][]*ast.SourceFile
	programASTCount    int
	retainedASTCount   int
	liveASTs           map[*ast.SourceFile]liveASTRefs
	activePrograms     []*programReservation
	pending            []scheduledProgramTask
	lastMemYieldAt     time.Time
	heap               heapController
}

type programReservation struct {
	admission             *programAdmission
	remaining             int                          // protected by admission.mu
	retained              int                          // minimum capacity until close, protected by admission.mu
	elasticShards         int                          // active on-demand elastic helper shards, protected by admission.mu
	maxWantedShards       int                          // upper bound on shards this Program can use, protected by admission.mu
	remainingWork         int64                        // live remaining syntax work for weighted fair share, protected by admission.mu
	memWeight                int                          // private Program or base plugin weight, protected by admission.mu
	staticExtraCheckerMem    int                          // static extra-checker and sibling-anchor weight included in memWeight, protected by admission.mu
	shrinkableStaticExtraMem int                          // portion of staticExtraCheckerMem reclaimable by ShrinkToAnchor, protected by admission.mu
	reservedElasticMem       int                          // pre-reserved headroom for initial elastic ramp-up, protected by admission.mu
	preChargedRetainedMem    int                          // admission-gated headroom for an already-populated primarySlot.checker, protected by admission.mu
	retainedPrimaryMem       int                          // retained primarySlot.checker resident alongside elastic partition checkers, protected by admission.mu
	elasticMem            int                          // active on-demand elastic helper memory weight, protected by admission.mu
	syntaxWeight          int                          // independent detached syntax-session AST weight, protected by admission.mu
	pluginBaseWeight      int                          // active post-native syntax-plugin floor, protected by admission.mu
	syntaxParsedASTs      int                          // detached ASTs parsed in syntaxSessionData, protected by admission.mu
	programASTs           []*ast.SourceFile            // live first-party ASTs while Program is held, protected by admission.mu
	pluginASTs            map[*ast.SourceFile]struct{} // pending plugin input ASTs, protected by admission.mu
	retainedASTs          []*ast.SourceFile            // post-native response ASTs retained until close, protected by admission.mu
	pluginASTsPooled      bool                         // whether pluginASTs are registered in liveASTs, protected by admission.mu
	syntaxSessionClosed   bool                         // protected by admission.mu
	holdsProgram          bool                         // protected by admission.mu
	building              bool                         // protected by admission.mu
	pinDeferredTyped      bool                         // protected by admission.mu
	pinReclaimedWeight    int                          // protected by admission.mu
	pinResident           bool                         // protected by admission.mu
	pinPoolID             int                          // protected by admission.mu
	pinBaseOffset         int                          // protected by admission.mu
	activePinnedWeight    int                          // protected by admission.mu
	pinResponseASTs       []*ast.SourceFile            // protected by admission.mu
	closed                bool                         // protected by admission.mu
}

func (r *programReservation) totalShardsLocked() int {
	return r.remaining + r.elasticShards
}

func (a *programAdmission) removeActiveProgramLocked(target *programReservation) {
	for i, candidate := range a.activePrograms {
		if candidate == target {
			last := len(a.activePrograms) - 1
			a.activePrograms[i] = a.activePrograms[last]
			a.activePrograms[last] = nil
			a.activePrograms = a.activePrograms[:last]
			return
		}
	}
}

func (a *programAdmission) memUsedLocked() int {
	return a.privateMemUsed + a.pinnedMem + (7*a.programASTCount)/8 + (a.retainedASTCount+1)/2
}

func (a *programAdmission) activeWorkingMemLocked() int {
	return a.privateMemUsed + a.activePinnedMem + (7*a.programASTCount)/8 + (a.retainedASTCount+1)/2
}

func (a *programAdmission) addProgramASTLocked(sf *ast.SourceFile) {
	if a.liveASTs == nil {
		a.liveASTs = make(map[*ast.SourceFile]liveASTRefs)
	}
	refs := a.liveASTs[sf]
	if refs.program == 0 {
		if refs.retained > 0 {
			a.retainedASTCount--
		}
		a.programASTCount++
	}
	refs.program++
	a.liveASTs[sf] = refs
}

func (a *programAdmission) removeProgramASTLocked(sf *ast.SourceFile) {
	refs, ok := a.liveASTs[sf]
	if !ok || refs.program <= 0 {
		return
	}
	refs.program--
	if refs.program == 0 {
		a.programASTCount--
		if refs.retained > 0 {
			a.retainedASTCount++
			a.liveASTs[sf] = refs
			return
		}
		delete(a.liveASTs, sf)
		return
	}
	a.liveASTs[sf] = refs
}

func (a *programAdmission) addRetainedASTLocked(sf *ast.SourceFile) {
	if sf == nil {
		return
	}
	if a.liveASTs == nil {
		a.liveASTs = make(map[*ast.SourceFile]liveASTRefs)
	}
	refs := a.liveASTs[sf]
	if refs.program == 0 && refs.retained == 0 {
		a.retainedASTCount++
	}
	refs.retained++
	a.liveASTs[sf] = refs
}

func (a *programAdmission) removeRetainedASTLocked(sf *ast.SourceFile) {
	if sf == nil {
		return
	}
	refs, ok := a.liveASTs[sf]
	if !ok || refs.retained <= 0 {
		return
	}
	refs.retained--
	if refs.retained == 0 && refs.program == 0 {
		a.retainedASTCount--
		delete(a.liveASTs, sf)
		return
	}
	a.liveASTs[sf] = refs
}

func newProgramAdmission(limit int, maxPrograms int, memBudget int) *programAdmission {
	a := &programAdmission{
		limit:       max(1, limit),
		maxPrograms: max(1, maxPrograms),
		memBudget:   memBudget,
		changed:     make(chan struct{}, 1),
	}
	a.upgradeCond = sync.NewCond(&a.mu)
	return a
}

func newProgramAdmissionWithBuildCap(limit int, maxPrograms int, maxBuilding int, memBudget int) *programAdmission {
	admission := newProgramAdmission(limit, maxPrograms, memBudget)
	if maxBuilding > 0 {
		admission.maxBuilding = maxBuilding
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
	a.runWithTaskPlan(estimates, weights, thinRoots, nil, run)
}

func (a *programAdmission) runWithTaskPlan(
	estimates []int,
	weights []int,
	thinRoots []bool,
	maxCheckers []int,
	run func(int, *programReservation),
) {
	a.runWithTaskPlanAndWork(estimates, weights, thinRoots, maxCheckers, nil, run)
}

func (a *programAdmission) runWithTaskPlanAndWork(
	estimates []int,
	weights []int,
	thinRoots []bool,
	maxCheckers []int,
	initialWorks []int64,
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
		est := max(0, estimate)
		wanted := est
		if index < len(maxCheckers) && maxCheckers[index] > wanted {
			wanted = maxCheckers[index]
		}
		var work int64
		if index < len(initialWorks) && initialWorks[index] > 0 {
			work = initialWorks[index]
		}
		pinnedWeight := 0
		if index < len(a.taskPinnedWeights) && a.taskPinnedWeights[index] > 0 {
			pinnedWeight = a.taskPinnedWeights[index]
		}
		pending[index] = scheduledProgramTask{
			index:        index,
			estimate:     est,
			maxCheckers:  wanted,
			weight:       weight,
			pinnedWeight: pinnedWeight,
			initialWork:  work,
			thinRoot:     thinRoot,
		}
	}
	// Schedule heaviest units first (LPT) whenever memory budgeting is active
	// so multi-thousand-file projects start immediately instead of straggling
	// at the tail; equal positive weights preserve declaration order, while
	// already-populated zero-incremental-weight tasks break ties by pinned
	// footprint (then work) so the heaviest pinned pools drain earliest, and
	// queue[1:] stays non-increasing in weight for O(log N) backfill search.
	if len(weights) > 0 && a.memBudget > 0 {
		slices.SortStableFunc(pending, func(left, right scheduledProgramTask) int {
			if c := cmp.Compare(right.weight, left.weight); c != 0 {
				return c
			}
			if left.weight == 0 {
				if c := cmp.Compare(right.pinnedWeight, left.pinnedWeight); c != 0 {
					return c
				}
				return cmp.Compare(right.initialWork, left.initialWork)
			}
			return 0
		})
	}
	a.mu.Lock()
	a.pending = pending
	a.mu.Unlock()

	var workers sync.WaitGroup
	var panics workerPanic
	for !panics.aborted.Load() {
		index, reservation, ok := a.acquireNext()
		if !ok {
			break
		}
		if panics.aborted.Load() {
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
	a.mu.Lock()
	a.pending = nil
	a.mu.Unlock()
	workers.Wait()
	a.mu.Lock()
	for i, asts := range a.pinnedASTs {
		for _, sf := range asts {
			a.removeProgramASTLocked(sf)
		}
		clear(asts)
		a.pinnedASTs[i] = nil
	}
	a.pinnedASTs = nil
	for i, asts := range a.pinnedRetainedASTs {
		for _, sf := range asts {
			a.removeRetainedASTLocked(sf)
		}
		clear(asts)
		a.pinnedRetainedASTs[i] = nil
	}
	a.pinnedRetainedASTs = nil
	a.liveASTs = nil
	a.mu.Unlock()
	panics.rethrow()
}

func (a *programAdmission) canFitLocked(estimate int, weight int, thinRoot bool, heapBlocked bool) bool {
	return a.canFitTaskLocked(scheduledProgramTask{
		estimate: estimate,
		weight:   weight,
		thinRoot: thinRoot,
	}, heapBlocked)
}

func (a *programAdmission) canFitTaskLocked(task scheduledProgramTask, heapBlocked bool) bool {
	if a.activeUnits == 0 {
		return true
	}
	if heapBlocked || len(a.staticUpgradeWaits) > 0 {
		return false
	}
	needsBuildSlot := a.maxBuilding > 0 && task.thinRoot
	fitsShards := a.shards < a.limit
	if task.estimate > 0 {
		fitsShards = a.shards+task.estimate <= a.limit
	}
	fitsMem := a.memBudget <= 0 ||
		(task.weight > 0 && a.memUsedLocked()+task.weight <= a.memBudget) ||
		(task.weight == 0 && a.activeWorkingMemLocked()+task.pinnedWeight <= a.memBudget)
	return fitsShards &&
		a.programs < a.maxPrograms &&
		(!needsBuildSlot || a.building < a.maxBuilding) &&
		a.activeUnits < a.maxPrograms+maxDetachedPluginUnits &&
		fitsMem
}

func (a *programAdmission) reserveLocked(estimate int, weight int, thinRoot bool) *programReservation {
	return a.reserveTaskLocked(estimate, estimate, weight, thinRoot)
}

func (a *programAdmission) reserveTaskLocked(estimate int, maxCheckers int, weight int, thinRoot bool) *programReservation {
	return a.reserveTaskWithWorkLocked(estimate, maxCheckers, weight, 0, thinRoot)
}

func (a *programAdmission) reserveTaskWithWorkLocked(estimate int, maxCheckers int, weight int, initialWork int64, thinRoot bool) *programReservation {
	// Always admit at least one unit when completely empty, including one
	// larger than the shard or memory budget, guaranteeing forward progress.
	tracksBuild := a.maxBuilding > 0 && thinRoot
	a.shards += estimate
	a.programs++
	if tracksBuild {
		a.building++
	}
	a.activeUnits++
	a.privateMemUsed += weight
	work := initialWork
	if work <= 0 {
		work = 1
	}
	res := &programReservation{
		admission:       a,
		remaining:       estimate,
		maxWantedShards: max(estimate, maxCheckers),
		remainingWork:   work,
		memWeight:       weight,
		holdsProgram:    true,
		building:        tracksBuild,
		pinPoolID:       -1,
	}
	a.activePrograms = append(a.activePrograms, res)
	return res
}

func (a *programAdmission) reserveScheduledTaskLocked(task scheduledProgramTask) *programReservation {
	res := a.reserveTaskWithWorkLocked(task.estimate, task.maxCheckers, task.weight, task.initialWork, task.thinRoot)
	if task.pinnedWeight > 0 {
		res.activePinnedWeight = task.pinnedWeight
		a.activePinnedMem += task.pinnedWeight
	}
	return res
}

func (a *programAdmission) selectNextLocked(pending *[]scheduledProgramTask) (int, *programReservation, bool) {
	return a.selectNextWithHeapLocked(pending, a.activeUnits > 0 && a.heap.blocksProgramAdmissionLocked())
}

func (a *programAdmission) selectNextWithHeapLocked(pending *[]scheduledProgramTask, heapBlocked bool) (int, *programReservation, bool) {
	queue := *pending
	head := queue[0]
	// When already-populated pinned memory pushes head over memBudget, drain
	// fitting pending tasks that hold pinned memory first (largest pinnedWeight
	// first) before launching head over budget, without consuming head's
	// backfill skip budget.
	if a.pinnedMem > 0 && a.memBudget > 0 && head.weight > 0 && a.memUsedLocked()+head.weight > a.memBudget {
		if a.activeUnits == 0 {
			bestFitIdx := -1
			bestLowerIdx := -1
			for j := 1; j < len(queue); j++ {
				cand := queue[j]
				if cand.pinnedWeight <= 0 {
					continue
				}
				if cand.weight == 0 || a.memUsedLocked()+cand.weight <= a.memBudget {
					if bestFitIdx < 0 || cand.pinnedWeight > queue[bestFitIdx].pinnedWeight {
						bestFitIdx = j
					}
				} else if cand.weight < head.weight {
					if bestLowerIdx < 0 ||
						cand.pinnedWeight > queue[bestLowerIdx].pinnedWeight ||
						(cand.pinnedWeight == queue[bestLowerIdx].pinnedWeight && cand.weight < queue[bestLowerIdx].weight) {
						bestLowerIdx = j
					}
				}
			}
			bestIdx := bestFitIdx
			if bestIdx < 0 {
				bestIdx = bestLowerIdx
			}
			if bestIdx >= 0 {
				chosen := queue[bestIdx]
				*pending = slices.Delete(queue, bestIdx, bestIdx+1)
				return chosen.index, a.reserveScheduledTaskLocked(chosen), true
			}
		} else if !heapBlocked &&
			len(a.staticUpgradeWaits) == 0 &&
			a.shards < a.limit &&
			a.programs < a.maxPrograms &&
			a.activeUnits < a.maxPrograms+maxDetachedPluginUnits {
			bestIdx := -1
			for j := 1; j < len(queue); j++ {
				cand := queue[j]
				if cand.pinnedWeight <= 0 {
					continue
				}
				if !a.canFitTaskLocked(cand, false) {
					continue
				}
				if bestIdx < 0 || cand.pinnedWeight > queue[bestIdx].pinnedWeight {
					bestIdx = j
				}
			}
			if bestIdx >= 0 {
				chosen := queue[bestIdx]
				*pending = slices.Delete(queue, bestIdx, bestIdx+1)
				return chosen.index, a.reserveScheduledTaskLocked(chosen), true
			}
		}
	}
	if a.canFitTaskLocked(head, heapBlocked) {
		*pending = queue[1:]
		return head.index, a.reserveScheduledTaskLocked(head), true
	}
	// Non-blocking backfill: search for a lighter unit only when shard and
	// Program slots are open and head is waiting for memory or shard headroom
	// (or when no active Program remains while an earlier oversized unit
	// finishes its detached plugin tail) within head's bounded skip limit.
	headOversized := (a.memBudget > 0 && head.weight > a.memBudget) || head.estimate > a.limit
	if !heapBlocked &&
		(!headOversized || a.programs == 0) &&
		head.skipped < min(a.maxPrograms, maxBackfillSkips) &&
		a.shards < a.limit &&
		a.programs < a.maxPrograms &&
		a.activeUnits < a.maxPrograms+maxDetachedPluginUnits &&
		a.memBudget > 0 {
		remainingBudget := max(0, a.memBudget-a.memUsedLocked())
		j := 1 + sort.Search(len(queue)-1, func(k int) bool {
			return queue[1+k].weight <= remainingBudget
		})
		for ; j < len(queue); j++ {
			if a.canFitTaskLocked(queue[j], false) {
				chosen := queue[j]
				queue[0].skipped++
				*pending = slices.Delete(queue, j, j+1)
				return chosen.index, a.reserveScheduledTaskLocked(chosen), true
			}
		}
	}
	return 0, nil, false
}

func (a *programAdmission) acquireNext() (int, *programReservation, bool) {
	for {
		a.mu.Lock()
		if len(a.pending) == 0 {
			a.mu.Unlock()
			return 0, nil, false
		}
		// Sample heap admission gate once per lock acquisition so head check,
		// backfill, and waitForHeap observe one consistent decision without
		// drift across heapSampleInterval boundaries.
		heapBlocked := a.activeUnits > 0 && a.heap.blocksProgramAdmissionLocked()
		index, res, ok := a.selectNextWithHeapLocked(&a.pending, heapBlocked)
		waitForHeap := !ok && heapBlocked &&
			a.shards < a.limit &&
			a.programs < a.maxPrograms &&
			a.activeUnits < a.maxPrograms+maxDetachedPluginUnits
		a.mu.Unlock()
		if ok {
			return index, res, true
		}
		if waitForHeap {
			timer := time.NewTimer(heapAdmissionPollInterval)
			select {
			case <-a.changed:
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
			case <-timer.C:
			}
			continue
		}
		<-a.changed
	}
}

// pendingAdmissionDemandLocked inspects queued pending units assuming
// ephemeral elastic helpers (both CPU shards and memory) can cooperatively
// yield, returning:
//   - pendingShards: CPU shards needed by immediately eligible pending units;
//   - pendingMem: memory weight needed by those pending units;
//   - pendingWorkingMem: cumulative active working memory required by eligible
//     zero-incremental-weight pre-populated pending units;
//   - totalReservedElasticMem: in-flight ramp-up pre-reserve across active units;
//   - memBlockedByElastic: true when active elastic helpers exist and yielding
//     elastic memory is required to fit pendingMem or pendingWorkingMem inside
//     a.memBudget.
func (a *programAdmission) pendingAdmissionDemandLocked() (pendingShards int, pendingMem int, pendingWorkingMem int, totalReservedElasticMem int, memBlockedByElastic bool) {
	if len(a.pending) == 0 ||
		len(a.staticUpgradeWaits) > 0 ||
		a.programs >= a.maxPrograms ||
		a.activeUnits >= a.maxPrograms+maxDetachedPluginUnits ||
		(a.activeUnits > 0 && a.heap.blocksProgramAdmissionLocked()) {
		return 0, 0, 0, 0, false
	}
	maxMore := min(
		len(a.pending),
		a.maxPrograms-a.programs,
		a.maxPrograms+maxDetachedPluginUnits-a.activeUnits,
	)
	if maxMore <= 0 {
		return 0, 0, 0, 0, false
	}
	totalElasticShards := 0
	reclaimableElasticMem := 0
	for _, p := range a.activePrograms {
		totalElasticShards += p.elasticShards
		totalReservedElasticMem += p.reservedElasticMem
		reclaimableElasticMem += p.elasticMem + p.reservedElasticMem
	}
	baseShards := a.shards - totalElasticShards
	currentMem := a.memUsedLocked()
	memUsed := max(0, currentMem-reclaimableElasticMem)
	activeWorkingMem := max(0, a.activeWorkingMemLocked()-reclaimableElasticMem)
	building := a.building
	reservedShards := 0
	reservedMem := 0
	reservedWorkingMem := 0
	fits := func(task scheduledProgramTask) bool {
		if a.maxBuilding > 0 && task.thinRoot && building >= a.maxBuilding {
			return false
		}
		if a.memBudget > 0 {
			if task.weight > 0 {
				if memUsed+task.weight > a.memBudget {
					return false
				}
			} else if activeWorkingMem+task.pinnedWeight > a.memBudget {
				return false
			}
		}
		needShards := max(1, task.estimate)
		return baseShards+reservedShards+needShards <= a.limit
	}
	head := a.pending[0]
	if fits(head) {
		count := 1
		reservedShards += max(1, head.estimate)
		reservedMem += head.weight
		memUsed += head.weight
		runningWorking := head.weight + head.pinnedWeight
		activeWorkingMem += runningWorking
		if head.weight == 0 && head.pinnedWeight > 0 {
			reservedWorkingMem = runningWorking
		}
		if a.maxBuilding > 0 && head.thinRoot {
			building++
		}
		for i := 1; i < len(a.pending) && count < maxMore; i++ {
			next := a.pending[i]
			if !fits(next) {
				break
			}
			count++
			reservedShards += max(1, next.estimate)
			reservedMem += next.weight
			memUsed += next.weight
			runningWorking += next.weight + next.pinnedWeight
			activeWorkingMem += next.weight + next.pinnedWeight
			if next.weight == 0 && next.pinnedWeight > 0 {
				reservedWorkingMem = runningWorking
			}
			if a.maxBuilding > 0 && next.thinRoot {
				building++
			}
		}
	} else {
		foundPinned := false
		if a.pinnedMem > 0 && a.memBudget > 0 && head.weight > 0 && memUsed+head.weight > a.memBudget {
			bestIdx := -1
			for j := 1; j < len(a.pending); j++ {
				cand := a.pending[j]
				if cand.pinnedWeight <= 0 || !fits(cand) {
					continue
				}
				if bestIdx < 0 || cand.pinnedWeight > a.pending[bestIdx].pinnedWeight {
					bestIdx = j
				}
			}
			if bestIdx >= 0 {
				chosen := a.pending[bestIdx]
				reservedShards = max(1, chosen.estimate)
				reservedMem = chosen.weight
				if chosen.weight == 0 && chosen.pinnedWeight > 0 {
					reservedWorkingMem = chosen.pinnedWeight
				}
				foundPinned = true
			}
		}
		headOversized := (a.memBudget > 0 && head.weight > a.memBudget) || head.estimate > a.limit
		if !foundPinned &&
			(!headOversized || a.programs == 0) &&
			head.skipped < min(a.maxPrograms, maxBackfillSkips) &&
			a.memBudget > 0 {
			remainingBudget := max(0, a.memBudget-memUsed)
			j := 1 + sort.Search(len(a.pending)-1, func(k int) bool {
				return a.pending[1+k].weight <= remainingBudget
			})
			for ; j < len(a.pending); j++ {
				if fits(a.pending[j]) {
					chosen := a.pending[j]
					reservedShards = max(1, chosen.estimate)
					reservedMem = chosen.weight
					if chosen.weight == 0 && chosen.pinnedWeight > 0 {
						reservedWorkingMem = chosen.pinnedWeight
					}
					break
				}
			}
		}
	}
	memWithoutReserve := max(0, currentMem-totalReservedElasticMem)
	workingWithoutReserve := max(0, a.activeWorkingMemLocked()-totalReservedElasticMem)
	memBlocked := totalElasticShards > 0 &&
		a.memBudget > 0 &&
		((reservedMem > 0 && memWithoutReserve+reservedMem > a.memBudget) ||
			(reservedWorkingMem > 0 && workingWithoutReserve+reservedWorkingMem > a.memBudget))
	return reservedShards, reservedMem, reservedWorkingMem, totalReservedElasticMem, memBlocked
}

// splitReservedElasticMem reclassifies up to reserved units of r.memWeight
// into r.reservedElasticMem without changing admission's total private memory,
// so initial elastic ramp-up consumes the pre-reserved headroom before
// releasing any unused portion.
func (r *programReservation) splitReservedElasticMem(reserved int) {
	r.splitElasticStartupMem(reserved, 0)
}

func (r *programReservation) splitElasticStartupMem(reserved int, preChargedRetained int) {
	if r == nil || (reserved <= 0 && preChargedRetained <= 0) {
		return
	}
	a := r.admission
	a.mu.Lock()
	defer a.mu.Unlock()
	if r.closed || !r.holdsProgram {
		return
	}
	if preChargedRetained > 0 {
		movePre := min(r.memWeight, preChargedRetained)
		r.memWeight -= movePre
		r.preChargedRetainedMem += movePre
	}
	if reserved > 0 {
		moveRes := min(r.memWeight, reserved)
		r.memWeight -= moveRes
		r.reservedElasticMem += moveRes
	}
}

// chargeRetainedChecker accounts for an already-populated primarySlot.checker
// (for example one held by a live typeservice.Session) that stays resident in
// memory alongside fresh elastic partition checkers. It absorbs admission-gated
// preChargedRetainedMem and pre-reserved elastic headroom first and returns an
// idempotent release callback.
func (r *programReservation) chargeRetainedChecker(extraWeight int) func() {
	extraWeight = max(0, extraWeight)
	if r == nil || extraWeight == 0 {
		return nil
	}
	a := r.admission
	a.mu.Lock()
	if r.closed || !r.holdsProgram {
		a.mu.Unlock()
		return nil
	}
	fromPreCharged := min(r.preChargedRetainedMem, extraWeight)
	fromReserve := min(r.reservedElasticMem, extraWeight-fromPreCharged)
	additionalMem := extraWeight - fromPreCharged - fromReserve
	r.preChargedRetainedMem -= fromPreCharged
	r.reservedElasticMem -= fromReserve
	r.retainedPrimaryMem += extraWeight
	a.privateMemUsed += additionalMem
	a.mu.Unlock()

	released := false
	return func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		if released || r.closed {
			return
		}
		released = true
		deduct := min(r.retainedPrimaryMem, extraWeight)
		if deduct > 0 {
			r.retainedPrimaryMem -= deduct
			restorePre := 0
			if r.holdsProgram && fromPreCharged > 0 {
				restorePre = min(deduct, fromPreCharged)
				r.preChargedRetainedMem += restorePre
			}
			freed := deduct - restorePre
			if freed > 0 {
				a.privateMemUsed -= freed
				a.notify()
			}
		}
	}
}

// acquireRetainedChecker gates an already-populated primarySlot.checker
// (including one populated after preparation by a concurrent typeservice.Session
// or GetChecker call) against admission's memory budget before
// RunElasticNativeLint allocates a concurrent fresh partition checker.
//
// When preChargedRetainedMem + reservedElasticMem already covers extraWeight,
// it absorbs that headroom immediately under a.mu. Otherwise it releases any
// unused elastic ramp-up reserve and excess shards above r.retained and waits
// through waitAndGrantStaticUpgradeLocked until the additional memory fits (or
// no other active unit is making progress), returning (nil, false) on context
// cancellation or reservation close. Must be called with no Program/pool locks held.
func (r *programReservation) acquireRetainedChecker(ctx context.Context, extraWeight int) (func(), bool) {
	extraWeight = max(0, extraWeight)
	if r == nil || extraWeight == 0 {
		return nil, true
	}
	a := r.admission

	if ctx != nil {
		stopCancel := context.AfterFunc(ctx, func() {
			a.mu.Lock()
			a.notify()
			a.mu.Unlock()
		})
		defer stopCancel()
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	if r.closed || !r.holdsProgram {
		return nil, false
	}
	if ctx != nil && ctx.Err() != nil {
		return nil, false
	}

	makeRelease := func(fromPreCharged int) func() {
		released := false
		return func() {
			a.mu.Lock()
			defer a.mu.Unlock()
			if released || r.closed {
				return
			}
			released = true
			deduct := min(r.retainedPrimaryMem, extraWeight)
			if deduct > 0 {
				r.retainedPrimaryMem -= deduct
				restorePre := 0
				if r.holdsProgram && fromPreCharged > 0 {
					restorePre = min(deduct, fromPreCharged)
					r.preChargedRetainedMem += restorePre
				}
				freed := deduct - restorePre
				if freed > 0 {
					a.privateMemUsed -= freed
					a.notify()
				}
			}
		}
	}

	// Fast path: preChargedRetainedMem is already admission-gated. Optional
	// reservedElasticMem may only be converted without re-gating when admission
	// is within memBudget, runtime heap is not blocking admission, and no
	// earlier static upgrade is waiting.
	fromPreCharged := min(r.preChargedRetainedMem, extraWeight)
	fromReserve := extraWeight - fromPreCharged
	canUseReserveFastPath := fromReserve == 0 ||
		(r.reservedElasticMem >= fromReserve &&
			(a.memBudget <= 0 || a.memUsedLocked() <= a.memBudget) &&
			!a.heap.blocksProgramAdmissionLocked() &&
			len(a.staticUpgradeWaits) == 0)
	if canUseReserveFastPath {
		r.preChargedRetainedMem -= fromPreCharged
		r.reservedElasticMem -= fromReserve
		r.retainedPrimaryMem += extraWeight
		return makeRelease(fromPreCharged), true
	}

	// Slow path: extraWeight exceeds already-gated headroom (for example when a
	// typeservice.Session populated primarySlot.checker after preparation or
	// thin-root expansion pushed reservedElasticMem above memBudget).
	prevTotal := a.memUsedLocked()
	woke := false
	if r.reservedElasticMem > 0 {
		a.privateMemUsed -= r.reservedElasticMem
		r.reservedElasticMem = 0
		woke = true
	}
	prevRemaining := r.remaining
	savedMaxWanted := r.maxWantedShards
	if r.remaining > r.retained {
		a.shards -= r.remaining - r.retained
		r.remaining = r.retained
		woke = true
	}
	r.maxWantedShards = r.totalShardsLocked()
	if woke || a.memUsedLocked() < prevTotal {
		a.notify()
	}

	neededNewMem := extraWeight - fromPreCharged
	targetShards := max(prevRemaining, r.retained)
	extraShards := max(0, targetShards-r.remaining)
	granted := false
	grantedPreCharged := 0
	err := r.waitAndGrantStaticUpgradeLocked(ctx, neededNewMem, extraShards, func() {
		granted = true
		grantedPreCharged = min(r.preChargedRetainedMem, extraWeight)
		r.preChargedRetainedMem -= grantedPreCharged
		r.retainedPrimaryMem += extraWeight
		a.privateMemUsed += extraWeight - grantedPreCharged
		a.shards += extraShards
		r.remaining += extraShards
		r.maxWantedShards = max(savedMaxWanted, r.totalShardsLocked())
	})
	if err != nil || !granted {
		return nil, false
	}
	return makeRelease(grantedPreCharged), true
}

// releaseReservedElasticMem refunds any pre-reserved elastic checker headroom
// that was not claimed during initial ramp-up and wakes waiting units.
func (r *programReservation) releaseReservedElasticMem() {
	if r == nil {
		return
	}
	a := r.admission
	a.mu.Lock()
	defer a.mu.Unlock()
	if r.closed || r.reservedElasticMem == 0 {
		return
	}
	a.privateMemUsed -= r.reservedElasticMem
	r.reservedElasticMem = 0
	a.notify()
}

// releaseNativeElasticMem refunds any remaining pre-reserved elastic headroom
// and pre-charged retained-checker headroom after native lint finishes.
func (r *programReservation) releaseNativeElasticMem() {
	if r == nil {
		return
	}
	a := r.admission
	a.mu.Lock()
	defer a.mu.Unlock()
	if r.closed {
		return
	}
	freed := r.reservedElasticMem + r.preChargedRetainedMem
	if freed == 0 {
		return
	}
	a.privateMemUsed -= freed
	r.reservedElasticMem = 0
	r.preChargedRetainedMem = 0
	a.notify()
}

// acquireStaticFallback reconciles and gates an elastic reservation whose
// native pass was skipped or fell back to static sharding (for example a
// concurrently initialized checker pool). When no extra memory or shard
// increase is needed (e.g. plugin-only or single-shard fallback), unused
// reserve headroom is refunded immediately without blocking; otherwise the
// full (neededExtraWeight, extraShards) increase passes through the same
// deadlock-free static-upgrade gate as acquireStaticExecution.
func (r *programReservation) acquireStaticFallback(ctx context.Context, neededExtraWeight int, neededShards int) error {
	return r.acquireStaticFallbackWithShrinkable(ctx, neededExtraWeight, neededExtraWeight, neededShards)
}

func (r *programReservation) acquireStaticFallbackWithShrinkable(
	ctx context.Context,
	neededExtraWeight int,
	shrinkableExtraWeight int,
	neededShards int,
) error {
	if r == nil {
		return nil
	}
	neededExtraWeight = max(0, neededExtraWeight)
	shrinkableExtraWeight = max(0, min(neededExtraWeight, shrinkableExtraWeight))
	needed := max(0, neededShards)
	a := r.admission

	if ctx != nil {
		stopCancel := context.AfterFunc(ctx, func() {
			a.mu.Lock()
			a.notify()
			a.mu.Unlock()
		})
		defer stopCancel()
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	if r.closed || !r.holdsProgram {
		return nil
	}

	prevTotal := a.memUsedLocked()
	woke := false
	if r.reservedElasticMem > 0 {
		a.privateMemUsed -= r.reservedElasticMem
		r.reservedElasticMem = 0
	}
	if r.preChargedRetainedMem > 0 {
		a.privateMemUsed -= r.preChargedRetainedMem
		r.preChargedRetainedMem = 0
	}
	if r.retainedPrimaryMem > 0 {
		a.privateMemUsed -= r.retainedPrimaryMem
		r.retainedPrimaryMem = 0
	}
	if ctx != nil && ctx.Err() != nil {
		if r.remaining > r.retained {
			a.shards -= r.remaining - r.retained
			r.remaining = r.retained
			woke = true
		}
		r.maxWantedShards = r.totalShardsLocked()
		if woke || a.memUsedLocked() < prevTotal {
			a.notify()
		}
		return ctx.Err()
	}
	targetShards := max(needed, r.retained)
	if neededExtraWeight == 0 && targetShards <= r.remaining {
		if targetShards != r.remaining {
			a.shards += targetShards - r.remaining
			r.remaining = targetShards
			woke = true
		}
		r.maxWantedShards = r.totalShardsLocked()
		if woke || a.memUsedLocked() < prevTotal {
			a.notify()
		}
		return nil
	}
	if r.remaining > r.retained {
		a.shards -= r.remaining - r.retained
		r.remaining = r.retained
		woke = true
	}
	r.maxWantedShards = r.totalShardsLocked()
	if woke || a.memUsedLocked() < prevTotal {
		a.notify()
	}

	extraShards := max(0, targetShards-r.remaining)
	return r.waitAndGrantStaticUpgradeLocked(ctx, neededExtraWeight, extraShards, func() {
		a.privateMemUsed += neededExtraWeight
		r.memWeight += neededExtraWeight
		r.staticExtraCheckerMem += neededExtraWeight
		r.shrinkableStaticExtraMem += shrinkableExtraWeight
		a.shards += extraShards
		r.remaining += extraShards
		r.maxWantedShards = r.totalShardsLocked()
	})
}

// acquireGroupedStaticFallback gates a concurrently statically initialized
// Program inside a grouped serial multi-Program load against the load's outer
// reservation. Extra static checker memory remains charged on r until the load
// closes (because the Program's static checkers remain resident in its pool),
// while any temporary shard increase above r's prior reservation is released by
// the returned restore callback once this Program's static shards finish.
func (r *programReservation) acquireGroupedStaticFallback(
	ctx context.Context,
	neededExtraWeight int,
	shrinkableExtraWeight int,
	neededShards int,
) (restore func(), err error) {
	if r == nil {
		return func() {}, nil
	}
	neededExtraWeight = max(0, neededExtraWeight)
	shrinkableExtraWeight = max(0, min(neededExtraWeight, shrinkableExtraWeight))
	needed := max(1, neededShards)
	a := r.admission

	if ctx != nil {
		stopCancel := context.AfterFunc(ctx, func() {
			a.mu.Lock()
			a.notify()
			a.mu.Unlock()
		})
		defer stopCancel()
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	if r.closed || !r.holdsProgram {
		return func() {}, nil
	}

	prevTotal := a.memUsedLocked()
	woke := false
	if r.reservedElasticMem > 0 {
		a.privateMemUsed -= r.reservedElasticMem
		r.reservedElasticMem = 0
	}
	if ctx != nil && ctx.Err() != nil {
		if r.remaining > r.retained {
			a.shards -= r.remaining - r.retained
			r.remaining = r.retained
			woke = true
		}
		r.maxWantedShards = r.totalShardsLocked()
		if woke || a.memUsedLocked() < prevTotal {
			a.notify()
		}
		return nil, ctx.Err()
	}
	prevRemaining := r.remaining
	targetShards := max(prevRemaining, max(needed, r.retained))
	if neededExtraWeight == 0 && targetShards <= r.remaining {
		if a.memUsedLocked() < prevTotal {
			a.notify()
		}
		return func() {}, nil
	}
	if r.remaining > r.retained {
		a.shards -= r.remaining - r.retained
		r.remaining = r.retained
		woke = true
	}
	r.maxWantedShards = r.totalShardsLocked()
	if woke || a.memUsedLocked() < prevTotal {
		a.notify()
	}

	extraShards := max(0, targetShards-r.remaining)
	if err := r.waitAndGrantStaticUpgradeLocked(ctx, neededExtraWeight, extraShards, func() {
		a.privateMemUsed += neededExtraWeight
		r.memWeight += neededExtraWeight
		r.staticExtraCheckerMem += neededExtraWeight
		r.shrinkableStaticExtraMem += shrinkableExtraWeight
		a.shards += extraShards
		r.remaining += extraShards
		r.maxWantedShards = r.totalShardsLocked()
	}); err != nil {
		return nil, err
	}

	restoreTarget := max(prevRemaining, r.retained)
	addedShards := max(0, targetShards-restoreTarget)
	if addedShards == 0 {
		return func() {}, nil
	}
	restored := false
	return func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		if restored || r.closed {
			return
		}
		restored = true
		floor := max(restoreTarget, r.retained)
		if r.remaining > floor {
			drop := min(addedShards, r.remaining-floor)
			r.remaining -= drop
			a.shards -= drop
			if r.elasticShards == 0 && r.maxWantedShards > 0 {
				r.maxWantedShards = min(r.maxWantedShards, r.totalShardsLocked())
			}
			a.notify()
		}
	}, nil
}

type fairShareSnapshot struct {
	otherReserve   int
	targetShare    int
	starvedSibling bool
	maxSibWork     int64
	maxSibShards   int
}

const maxNormalizedFairShareWork = int64(1) << 40

func normalizedFairShareWork(w int64) int64 {
	return max(int64(1), min(w, maxNormalizedFairShareWork))
}

// fairShareReserveLocked distributes available CPU shards (excluding pending
// admission reserves, detached plugin tails, and draining Programs) across
// active Programs with demand using exact highest-averages minimax allocation
// without heap allocation:
//   - forClaim == false (yield): floors each Program at its immovable base
//     or static shards (p.remaining) while treating elastic helpers as
//     redistributable across siblings.
//   - forClaim == true (claim): floors each Program at its currently occupied
//     shards (p.totalShardsLocked()) and distributes only genuinely free CPU
//     shards so immovable static Programs or mid-partition elastic helpers
//     never double-count occupied shards into an idle-core dead-zone.
func (a *programAdmission) fairShareReserveLocked(target *programReservation, pendingReserve int, forClaim bool) fairShareSnapshot {
	var stackProgs [maxAdmittedProgramsCeiling]*programReservation
	var stackShares [maxAdmittedProgramsCeiling]int
	var stackCaps [maxAdmittedProgramsCeiling]int
	active := stackProgs[:0]
	activeShards := 0
	for _, p := range a.activePrograms {
		if p.closed || !p.holdsProgram || p.maxWantedShards <= 0 {
			continue
		}
		active = append(active, p)
		activeShards += p.totalShardsLocked()
	}
	unsharedShards := max(0, a.shards-activeShards)
	avail := max(0, a.limit-pendingReserve-unsharedShards)
	n := len(active)
	if n == 0 {
		return fairShareSnapshot{targetShare: avail}
	}
	// A sibling still building its Program cannot claim elastic helper shards
	// yet; cap its fair-share demand to its current held shard so active linting
	// siblings do not leave CPU cores idle waiting on Program construction.
	effectiveCap := func(p *programReservation) int {
		if p.building {
			return max(1, p.totalShardsLocked())
		}
		return p.maxWantedShards
	}
	effectiveFloor := func(p *programReservation) int {
		if forClaim {
			return max(1, p.totalShardsLocked())
		}
		return max(1, p.remaining)
	}
	if n == 1 {
		p0 := active[0]
		floor0 := effectiveFloor(p0)
		cap0 := max(floor0, effectiveCap(p0))
		want := max(floor0, min(avail, cap0))
		if p0 == target {
			return fairShareSnapshot{targetShare: want}
		}
		cur := p0.totalShardsLocked()
		snap := fairShareSnapshot{}
		if cur < want {
			snap.otherReserve = want - cur
			snap.starvedSibling = cur <= 1
			snap.maxSibWork = normalizedFairShareWork(p0.remainingWork)
			snap.maxSibShards = max(1, cur)
		}
		return snap
	}
	var shares, caps []int
	if n <= len(stackShares) {
		shares = stackShares[:n]
		caps = stackCaps[:n]
	} else {
		shares = make([]int, n)
		caps = make([]int, n)
	}
	// Step 1: non-redistributable floor per active Program.
	used := 0
	for i, p := range active {
		f := effectiveFloor(p)
		shares[i] = f
		caps[i] = max(f, effectiveCap(p))
		used += f
	}
	// Step 2: exact highest-averages minimax allocation (max w_i / shares[i]).
	// Safe against int64 overflow: w <= 1<<40 and shares[i] <= cap <= a.limit.
	totalRoom := 0
	for i := range active {
		if room := caps[i] - shares[i]; room > 0 {
			totalRoom += room
		}
	}
	spare := min(max(0, avail-used), totalRoom)
	for spare > 0 {
		bestIdx := -1
		var bestWork int64
		for i, p := range active {
			if shares[i] >= caps[i] {
				continue
			}
			w := normalizedFairShareWork(p.remainingWork)
			if bestIdx < 0 {
				bestIdx, bestWork = i, w
				continue
			}
			lhs := w * int64(shares[bestIdx])
			rhs := bestWork * int64(shares[i])
			if lhs > rhs || (lhs == rhs && (w > bestWork || (w == bestWork && shares[i] < shares[bestIdx]))) {
				bestIdx, bestWork = i, w
			}
		}
		if bestIdx < 0 {
			break
		}
		shares[bestIdx]++
		spare--
	}

	var snap fairShareSnapshot
	for i, p := range active {
		if p == target {
			snap.targetShare = shares[i]
			continue
		}
		cur := p.totalShardsLocked()
		if cur < shares[i] {
			snap.otherReserve += shares[i] - cur
			if cur <= 1 {
				snap.starvedSibling = true
			}
			w := normalizedFairShareWork(p.remainingWork)
			s := max(1, cur)
			if snap.maxSibShards == 0 || w*int64(snap.maxSibShards) > snap.maxSibWork*int64(s) {
				snap.maxSibWork = w
				snap.maxSibShards = s
			}
		}
	}
	return snap
}

func (r *programReservation) setRemainingWork(work int64) {
	if r == nil {
		return
	}
	a := r.admission
	a.mu.Lock()
	defer a.mu.Unlock()
	if r.closed {
		return
	}
	r.remainingWork = max(int64(0), work)
}

func (r *programReservation) setMaxWantedShards(maxCheckers int) {
	if r == nil {
		return
	}
	a := r.admission
	a.mu.Lock()
	defer a.mu.Unlock()
	if r.closed || !r.holdsProgram {
		return
	}
	r.maxWantedShards = max(0, maxCheckers)
}

func (r *programReservation) markPrimaryDone() {
	if r == nil {
		return
	}
	a := r.admission
	a.mu.Lock()
	defer a.mu.Unlock()
	if r.closed {
		return
	}
	// Once primary exits, q.closing is true and this Program will never claim
	// another helper shard; zero maxWantedShards so draining helpers or plain
	// file tails do not reserve phantom fair-share shards from active siblings.
	r.maxWantedShards = 0
}

type staticUpgradeWait struct {
	extraMem    int
	extraShards int
}

func (a *programAdmission) removeStaticUpgradeWaitLocked(wait *staticUpgradeWait) {
	for i, v := range a.staticUpgradeWaits {
		if v == wait {
			last := len(a.staticUpgradeWaits) - 1
			a.staticUpgradeWaits[i] = a.staticUpgradeWaits[last]
			a.staticUpgradeWaits[last] = nil
			a.staticUpgradeWaits = a.staticUpgradeWaits[:last]
			return
		}
	}
}

func (a *programAdmission) helpersCanUnblockStaticUpgradeLocked() bool {
	if len(a.staticUpgradeWaits) == 0 {
		return false
	}
	reclaimableElasticMem, totalElasticShards := 0, 0
	for _, p := range a.activePrograms {
		reclaimableElasticMem += p.elasticMem + p.reservedElasticMem
		totalElasticShards += p.elasticShards
	}
	if totalElasticShards == 0 {
		return false
	}
	memUsed := a.memUsedLocked()
	heapBlocked := a.heap.blocksProgramAdmissionLocked()
	for _, w := range a.staticUpgradeWaits {
		memFixable := a.memBudget <= 0 || memUsed-reclaimableElasticMem+w.extraMem <= a.memBudget
		shardFixable := w.extraShards == 0 || a.shards-totalElasticShards+w.extraShards <= a.limit
		if !memFixable || !shardFixable {
			continue
		}
		memBlocked := a.memBudget > 0 && memUsed+w.extraMem > a.memBudget
		shardBlocked := w.extraShards > 0 && a.shards+w.extraShards > a.limit
		if memBlocked || shardBlocked || heapBlocked {
			return true
		}
	}
	return false
}

func (a *programAdmission) elasticClaimWouldBlockStaticUpgradeLocked(additionalMem int) bool {
	if len(a.staticUpgradeWaits) == 0 {
		return false
	}
	reclaimableElasticMem, totalElasticShards := 0, 0
	for _, p := range a.activePrograms {
		reclaimableElasticMem += p.elasticMem + p.reservedElasticMem
		totalElasticShards += p.elasticShards
	}
	memUsed := a.memUsedLocked()
	baseMem := memUsed - reclaimableElasticMem
	baseShards := a.shards - totalElasticShards
	for _, w := range a.staticUpgradeWaits {
		// If this parked static waiter cannot fit even with zero elastic helpers
		// or elastic reserves anywhere, letting active elastic siblings use spare
		// capacity finishes them sooner and frees their base memory/shards sooner.
		waiterCanFitWithoutHelpers := (a.memBudget <= 0 || baseMem+w.extraMem <= a.memBudget) &&
			(w.extraShards == 0 || baseShards+w.extraShards <= a.limit)
		if !waiterCanFitWithoutHelpers {
			continue
		}
		wouldBlockMem := a.memBudget > 0 && memUsed+additionalMem+w.extraMem > a.memBudget
		wouldBlockShards := w.extraShards > 0 && a.shards+1+w.extraShards > a.limit
		if wouldBlockMem || wouldBlockShards {
			return true
		}
	}
	return false
}

// shouldYieldOneHelperLocked reports whether one helper on r should retire
// cooperatively to relieve pending-admission CPU pressure, cross-Program
// fairness imbalance, admission memory over-budget, burst contention, or real
// runtime heap watermarks.
func (r *programReservation) shouldYieldOneHelperLocked(burst bool) (yield bool, memYield bool, heapYield bool, emergency bool, snap runtimeHeapSnapshot) {
	a := r.admission
	if a.helpersCanUnblockStaticUpgradeLocked() {
		return true, false, false, false, snap
	}
	pendingReserve, _, _, _, pendingMemBlocked := a.pendingAdmissionDemandLocked()
	if pendingMemBlocked {
		return true, false, false, false, snap
	}
	if burst && (a.activeUnits > 1 || pendingReserve > 0) {
		return true, false, false, false, snap
	}
	if a.shards+pendingReserve > a.limit {
		return true, false, false, false, snap
	}
	if a.memBudget > 0 && a.activeUnits > 1 {
		totalExtraMem := 0
		for _, p := range a.activePrograms {
			totalExtraMem += p.elasticMem + p.retainedPrimaryMem + p.preChargedRetainedMem
		}
		baseMem := a.memUsedLocked() - totalExtraMem
		yieldMemCap := a.memBudget
		if pendingReserve == 0 && baseMem <= a.memBudget && a.soloExtraMemBudget > 0 {
			yieldMemCap = a.memBudget + a.soloExtraMemBudget
		}
		if a.memUsedLocked() > (yieldMemCap*memYieldHysteresisPct)/100 {
			return true, true, false, false, snap
		}
	}
	fs := a.fairShareReserveLocked(r, pendingReserve, false)
	cur := r.totalShardsLocked()
	if a.programs > 1 && cur > fs.targetShare && a.shards+pendingReserve+fs.otherReserve > a.limit {
		// Hysteresis against warm-checker ping-pong on small work fluctuations:
		// evict a warm helper for fairness only when surplus >= 2 shards, an
		// under-share sibling is stuck at 1 shard, or sibling per-shard work is
		// at least 1.5x higher than ours after releasing one shard.
		rWork := normalizedFairShareWork(r.remainingWork)
		materialImbalance := cur > 1 && fs.maxSibShards > 0 &&
			2*fs.maxSibWork*int64(cur-1) >= 3*rWork*int64(fs.maxSibShards)
		if cur >= fs.targetShare+2 || fs.starvedSibling || materialImbalance {
			return true, false, false, false, snap
		}
	}
	if req, emerg, s := a.heap.requestsYieldLocked(burst); req {
		return true, true, true, emerg, s
	}
	return false, false, false, false, snap
}

// claimElasticChecker requests one additional CPU shard and memory headroom
// for an on-demand helper checker on this reservation. The returned claim's
// Release is idempotent, and TryYield atomically retires this single helper
// under a.mu when pressure rises so siblings never stampede.
func (r *programReservation) claimElasticChecker(extraWeight int, burst bool) (program.ElasticHelperClaim, bool) {
	if r == nil {
		return program.ElasticHelperClaim{}, false
	}
	extraWeight = max(0, extraWeight)
	a := r.admission
	a.mu.Lock()
	defer a.mu.Unlock()
	if r.closed || !r.holdsProgram {
		return program.ElasticHelperClaim{}, false
	}
	pendingReserve, pendingMem, pendingWorkingMem, totalReservedElasticMem, _ := a.pendingAdmissionDemandLocked()
	if burst && (a.activeUnits > 1 || pendingReserve > 0) {
		return program.ElasticHelperClaim{}, false
	}
	fs := a.fairShareReserveLocked(r, pendingReserve, true)
	if a.shards+1+pendingReserve+fs.otherReserve > a.limit {
		return program.ElasticHelperClaim{}, false
	}
	if a.memBudget > 0 && pendingMem > 0 && (a.memUsedLocked()-totalReservedElasticMem)+extraWeight+pendingMem > a.memBudget {
		return program.ElasticHelperClaim{}, false
	}
	if a.memBudget > 0 && pendingWorkingMem > 0 && (a.activeWorkingMemLocked()-totalReservedElasticMem)+extraWeight+pendingWorkingMem > a.memBudget {
		return program.ElasticHelperClaim{}, false
	}
	if a.heap.blocksScaleUpLocked(burst) {
		return program.ElasticHelperClaim{}, false
	}
	fromReserve := min(r.reservedElasticMem, extraWeight)
	additionalMem := extraWeight - fromReserve
	if a.elasticClaimWouldBlockStaticUpgradeLocked(additionalMem) {
		return program.ElasticHelperClaim{}, false
	}
	totalExtraMem := 0
	for _, p := range a.activePrograms {
		totalExtraMem += p.elasticMem + p.retainedPrimaryMem + p.preChargedRetainedMem
	}
	baseMem := a.memUsedLocked() - totalExtraMem
	overBudget := a.memBudget > 0 && a.memUsedLocked() > a.memBudget
	if a.memBudget > 0 && (additionalMem > 0 || overBudget) {
		inMemCooldown := a.activeUnits > 1 && !a.lastMemYieldAt.IsZero() && heapClockNow().Sub(a.lastMemYieldAt) < admissionYieldReclaimCooldown
		effectiveMemBudget := a.memBudget
		if inMemCooldown {
			effectiveMemBudget = (a.memBudget * postYieldMemHysteresisPct) / 100
		}
		fitsShared := a.memUsedLocked()+additionalMem <= effectiveMemBudget
		soloCap := a.soloExtraMemBudget
		fitsSolo := a.activeUnits == 1 && soloCap > 0 &&
			r.elasticMem+r.retainedPrimaryMem+r.preChargedRetainedMem+extraWeight <= soloCap
		// When resident base Programs fit inside memBudget and no queued Program
		// can be admitted to occupy idle CPU shards (pendingReserve == 0), allow
		// ephemeral elastic helpers across active Programs within the host's
		// soloExtraMemBudget envelope (still guarded by heapController) so CPU
		// cores never sit idle in a zero-headroom memory dead-zone.
		fitsIdleEnvelope := a.activeUnits > 1 &&
			pendingReserve == 0 &&
			!inMemCooldown &&
			soloCap > 0 &&
			baseMem <= a.memBudget &&
			totalExtraMem+extraWeight <= soloCap
		if !fitsShared && !fitsSolo && !fitsIdleEnvelope {
			return program.ElasticHelperClaim{}, false
		}
	}
	a.shards++
	r.elasticShards++
	r.reservedElasticMem -= fromReserve
	r.elasticMem += extraWeight
	a.privateMemUsed += additionalMem

	released := false
	release := func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		if released || r.closed {
			return
		}
		released = true
		a.shards--
		r.elasticShards--
		a.privateMemUsed -= extraWeight
		r.elasticMem -= extraWeight
		a.notify()
	}
	tryYield := func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		if released || r.closed {
			return true
		}
		shouldYield, memYield, heapYield, emergency, snap := r.shouldYieldOneHelperLocked(burst)
		if !shouldYield {
			return false
		}
		released = true
		a.shards--
		r.elasticShards--
		a.privateMemUsed -= extraWeight
		r.elasticMem -= extraWeight
		if memYield {
			a.lastMemYieldAt = heapClockNow()
		}
		if heapYield {
			a.heap.commitYieldLocked(snap, emergency)
		}
		a.notify()
		return true
	}
	return program.ElasticHelperClaim{
		Release:  release,
		TryYield: tryYield,
	}, true
}

// soloElasticLimiter bounds on-demand helper checkers for a single-Program run
// that bypassed multi-Program admission (reservation == nil), enforcing CPU
// count, solo/burst memory headroom, and closed-loop runtime heap pressure.
type soloElasticLimiter struct {
	mu             sync.Mutex
	activeHelpers  int
	maxHelpers     int
	memUsed        int
	extraMemBudget int
	heap           heapController
}

func newSoloElasticLimiter(limit int, extraMemBudget int, memLimit sysmem.MemoryLimit) *soloElasticLimiter {
	return &soloElasticLimiter{
		maxHelpers:     max(0, limit-1),
		extraMemBudget: extraMemBudget,
		heap:           heapController{limit: memLimit},
	}
}

func (l *soloElasticLimiter) chargeRetainedChecker(extraWeight int) func() {
	extraWeight = max(0, extraWeight)
	if l == nil || extraWeight == 0 {
		return nil
	}
	l.mu.Lock()
	l.memUsed += extraWeight
	l.mu.Unlock()

	released := false
	return func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		if released {
			return
		}
		released = true
		l.memUsed -= extraWeight
	}
}

func (l *soloElasticLimiter) tryClaim(extraWeight int, burst bool) (program.ElasticHelperClaim, bool) {
	extraWeight = max(0, extraWeight)
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.activeHelpers >= l.maxHelpers {
		return program.ElasticHelperClaim{}, false
	}
	if l.heap.blocksScaleUpLocked(burst) {
		return program.ElasticHelperClaim{}, false
	}
	budget := l.extraMemBudget
	if budget > 0 && extraWeight > 0 && l.memUsed+extraWeight > budget {
		return program.ElasticHelperClaim{}, false
	}
	l.activeHelpers++
	l.memUsed += extraWeight
	released := false
	release := func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		if released {
			return
		}
		released = true
		l.activeHelpers--
		l.memUsed -= extraWeight
	}
	tryYield := func() bool {
		l.mu.Lock()
		defer l.mu.Unlock()
		if released {
			return true
		}
		if req, emergency, snap := l.heap.requestsYieldLocked(burst); req {
			released = true
			l.activeHelpers--
			l.memUsed -= extraWeight
			l.heap.commitYieldLocked(snap, emergency)
			return true
		}
		return false
	}
	return program.ElasticHelperClaim{
		Release:  release,
		TryYield: tryYield,
	}, true
}

// notify is called with mu held. Only the dispatcher waits on changed, and a
// buffered notification makes releases before its next wait observable.
func (a *programAdmission) notify() {
	if a.upgradeCond != nil {
		a.upgradeCond.Broadcast()
	}
	select {
	case a.changed <- struct{}{}:
	default:
	}
}

// claimShards upgrades the reservation up to desired native worker shards using
// currently available CPU budget without oversubscribing sibling units that are
// already loading or linting.
func (r *programReservation) claimShards(desired int) int {
	if r == nil {
		return max(1, desired)
	}
	a := r.admission
	a.mu.Lock()
	defer a.mu.Unlock()
	desired = max(1, max(desired, r.retained))
	available := max(0, a.limit-a.shards)
	granted := max(r.remaining, min(desired, r.remaining+available))
	a.shards += granted - r.remaining
	r.remaining = granted
	a.notify()
	return max(1, granted)
}

// ready replaces the estimate once the executor knows the actual static shard
// groups, pinning maxWantedShards to the active count so finished static units
// never reserve phantom fair-share shards from elastic siblings. A nil
// reservation is the small-project and single-threaded execution path.
func (r *programReservation) ready(shards int) {
	if r == nil {
		return
	}
	a := r.admission
	a.mu.Lock()
	defer a.mu.Unlock()
	shards = max(shards, r.retained)
	a.shards += shards - r.remaining
	r.remaining = shards
	r.maxWantedShards = r.totalShardsLocked()
	a.notify()
}

// readyElastic transitions an elastic Program reservation to its single primary
// shard while preserving maxWantedShards so sibling Programs keep reserving its
// fair share during helper ramp-up.
func (r *programReservation) readyElastic() {
	if r == nil {
		return
	}
	a := r.admission
	a.mu.Lock()
	defer a.mu.Unlock()
	shards := max(1, r.retained)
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
	if r.remaining > r.retained {
		r.remaining--
		a.shards--
	}
	if r.elasticShards == 0 && r.maxWantedShards > 0 {
		r.maxWantedShards = min(r.maxWantedShards, r.totalShardsLocked())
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
	for _, sf := range r.programASTs {
		a.removeProgramASTLocked(sf)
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

// finishBuildWithASTs reconciles a typed Program's full weight while tracking
// its live first-party *ast.SourceFile pointers in admission's reference-counted
// shared AST pool ((7*N)/8 in the pool + (N+7)/8 private per reservation = N
// exact units solo, discounting only ASTs currently co-owned by another live
// Program and automatically transferring base ownership if the first closes).
func (r *programReservation) finishBuildWithASTs(actualFullWeight int, asts []*ast.SourceFile) {
	r.finishBuildWithASTsAndReserve(actualFullWeight, 0, 0, asts)
}

func (r *programReservation) finishBuildWithASTsAndReserve(
	actualFullWeight int,
	staticExtraCheckerMem int,
	reservedElasticMem int,
	asts []*ast.SourceFile,
) {
	r.finishBuildWithASTsAndDetails(actualFullWeight, staticExtraCheckerMem, staticExtraCheckerMem, reservedElasticMem, 0, -1, asts)
}

func (r *programReservation) finishBuildWithASTsAndDetails(
	actualFullWeight int,
	staticExtraCheckerMem int,
	shrinkableStaticExtraMem int,
	reservedElasticMem int,
	preChargedRetainedMem int,
	readyShards int,
	asts []*ast.SourceFile,
) {
	if r == nil {
		return
	}
	actualFullWeight = max(0, actualFullWeight)
	staticExtraCheckerMem = max(0, staticExtraCheckerMem)
	shrinkableStaticExtraMem = max(0, min(staticExtraCheckerMem, shrinkableStaticExtraMem))
	reservedElasticMem = max(0, reservedElasticMem)
	preChargedRetainedMem = max(0, preChargedRetainedMem)
	a := r.admission
	a.mu.Lock()
	defer a.mu.Unlock()
	prevTotal := a.memUsedLocked()
	woke := false
	if r.building {
		r.building = false
		a.building--
		woke = true
	}
	if r.holdsProgram {
		r.releaseProgramASTsLocked()
		poolShare := 0
		if len(asts) > 0 {
			if a.liveASTs == nil {
				a.liveASTs = make(map[*ast.SourceFile]liveASTRefs, len(asts))
			}
			for _, sf := range asts {
				a.addProgramASTLocked(sf)
			}
			r.programASTs = asts
			poolShare = (7 * len(asts)) / 8
		}
		privateWeight := max(0, actualFullWeight-poolShare)
		a.privateMemUsed += (privateWeight + reservedElasticMem + preChargedRetainedMem) - (r.memWeight + r.reservedElasticMem + r.preChargedRetainedMem)
		r.memWeight = privateWeight
		r.staticExtraCheckerMem = min(privateWeight, staticExtraCheckerMem)
		r.shrinkableStaticExtraMem = min(r.staticExtraCheckerMem, shrinkableStaticExtraMem)
		r.reservedElasticMem = reservedElasticMem
		r.preChargedRetainedMem = preChargedRetainedMem
		if a.memUsedLocked() < prevTotal {
			woke = true
		}
		if readyShards >= 0 {
			shards := max(readyShards, r.retained)
			if shards != r.remaining {
				a.shards += shards - r.remaining
				r.remaining = shards
				woke = true
			}
			if nextWanted := r.totalShardsLocked(); nextWanted != r.maxWantedShards {
				r.maxWantedShards = nextWanted
				woke = true
			}
		}
	}
	if woke {
		a.notify()
	}
}

// acquireElasticRetainedStart reconciles an elastic reservation whose reused
// primarySlot.checker is already populated at preparation time, gating the
// mandatory concurrent partition-checker weight (preChargedRetainedMem)
// through the deadlock-free static-upgrade gate before RunElasticNativeLint
// starts, while restoring any remaining optional elastic helper reserve only
// when it still fits within memBudget.
func (r *programReservation) acquireElasticRetainedStart(
	ctx context.Context,
	actualFullWeight int,
	preChargedRetainedMem int,
	reservedElasticMem int,
	asts []*ast.SourceFile,
) error {
	if r == nil {
		return nil
	}
	actualFullWeight = max(0, actualFullWeight)
	preChargedRetainedMem = max(0, preChargedRetainedMem)
	reservedElasticMem = max(0, reservedElasticMem)
	a := r.admission

	if ctx != nil {
		stopCancel := context.AfterFunc(ctx, func() {
			a.mu.Lock()
			a.notify()
			a.mu.Unlock()
		})
		defer stopCancel()
	}

	a.mu.Lock()
	defer a.mu.Unlock()

	woke := false
	if r.building {
		r.building = false
		a.building--
		woke = true
	}
	if r.closed || !r.holdsProgram {
		if woke {
			a.notify()
		}
		return nil
	}

	prevTotal := a.memUsedLocked()
	r.releaseProgramASTsLocked()
	poolShare := 0
	if len(asts) > 0 {
		if a.liveASTs == nil {
			a.liveASTs = make(map[*ast.SourceFile]liveASTRefs, len(asts))
		}
		for _, sf := range asts {
			a.addProgramASTLocked(sf)
		}
		r.programASTs = asts
		poolShare = (7 * len(asts)) / 8
	}

	basePrivate := max(0, actualFullWeight-poolShare)
	a.privateMemUsed += basePrivate - (r.memWeight + r.reservedElasticMem + r.preChargedRetainedMem)
	r.memWeight = basePrivate
	r.staticExtraCheckerMem = 0
	r.shrinkableStaticExtraMem = 0
	r.reservedElasticMem = 0
	r.preChargedRetainedMem = 0
	savedMaxWanted := r.maxWantedShards
	if r.remaining > r.retained {
		a.shards -= r.remaining - r.retained
		r.remaining = r.retained
		woke = true
	}
	r.maxWantedShards = r.totalShardsLocked()
	if woke || a.memUsedLocked() < prevTotal {
		a.notify()
	}

	targetShards := max(1, r.retained)
	extraShards := max(0, targetShards-r.remaining)
	return r.waitAndGrantStaticUpgradeLocked(ctx, preChargedRetainedMem, extraShards, func() {
		a.privateMemUsed += preChargedRetainedMem
		r.preChargedRetainedMem = preChargedRetainedMem
		if reservedElasticMem > 0 && (a.memBudget <= 0 || a.memUsedLocked()+reservedElasticMem <= a.memBudget) {
			a.privateMemUsed += reservedElasticMem
			r.reservedElasticMem = reservedElasticMem
		}
		a.shards += extraShards
		r.remaining += extraShards
		r.maxWantedShards = max(savedMaxWanted, r.totalShardsLocked())
	})
}

// acquireStaticExecution reconciles an optimistically elastic reservation
// whose post-Acquire Program requires static multi-checker execution. It first
// registers the loaded ASTs at single-checker base weight, frees build/elastic
// headroom, and defers static execution until the full static checker weight
// and shard budget fit (or no other active Program is making progress,
// guaranteeing deadlock-free progress for oversized loads or simultaneous
// upgrades).
func (r *programReservation) acquireStaticExecution(
	ctx context.Context,
	actualFullWeight int,
	staticExtraCheckerMem int,
	neededShards int,
	asts []*ast.SourceFile,
) error {
	return r.acquireStaticExecutionFull(ctx, actualFullWeight, staticExtraCheckerMem, staticExtraCheckerMem, 0, neededShards, asts)
}

func (r *programReservation) acquireStaticExecutionFull(
	ctx context.Context,
	actualFullWeight int,
	staticExtraCheckerMem int,
	shrinkableStaticExtraMem int,
	preChargedRetainedMem int,
	neededShards int,
	asts []*ast.SourceFile,
) error {
	if r == nil {
		return nil
	}
	actualFullWeight = max(0, actualFullWeight)
	staticExtraCheckerMem = max(0, staticExtraCheckerMem)
	shrinkableStaticExtraMem = max(0, min(staticExtraCheckerMem, shrinkableStaticExtraMem))
	preChargedRetainedMem = max(0, preChargedRetainedMem)
	needed := max(1, neededShards)
	a := r.admission

	if ctx != nil {
		stopCancel := context.AfterFunc(ctx, func() {
			a.mu.Lock()
			a.notify()
			a.mu.Unlock()
		})
		defer stopCancel()
	}

	a.mu.Lock()
	defer a.mu.Unlock()

	woke := false
	if r.building {
		r.building = false
		a.building--
		woke = true
	}
	if r.closed || !r.holdsProgram {
		if woke {
			a.notify()
		}
		return nil
	}

	prevTotal := a.memUsedLocked()
	r.releaseProgramASTsLocked()
	poolShare := 0
	if len(asts) > 0 {
		if a.liveASTs == nil {
			a.liveASTs = make(map[*ast.SourceFile]liveASTRefs, len(asts))
		}
		for _, sf := range asts {
			a.addProgramASTLocked(sf)
		}
		r.programASTs = asts
		poolShare = (7 * len(asts)) / 8
	}

	baseWeight := max(0, actualFullWeight-staticExtraCheckerMem)
	basePrivate := max(0, baseWeight-poolShare)
	fullPrivate := max(0, actualFullWeight-poolShare)
	chargedStaticExtra := min(fullPrivate, staticExtraCheckerMem)
	chargedShrinkableExtra := min(chargedStaticExtra, shrinkableStaticExtraMem)
	extraNeeded := max(0, fullPrivate-basePrivate) + preChargedRetainedMem

	// Transition to single-checker parked base state before checking budget so
	// unused elastic reserves and temporary shards do not inflate pressure.
	a.privateMemUsed += basePrivate - (r.memWeight + r.reservedElasticMem + r.preChargedRetainedMem)
	r.memWeight = basePrivate
	r.staticExtraCheckerMem = 0
	r.shrinkableStaticExtraMem = 0
	r.reservedElasticMem = 0
	r.preChargedRetainedMem = 0
	if r.remaining > r.retained {
		a.shards -= r.remaining - r.retained
		r.remaining = r.retained
		woke = true
	}
	r.maxWantedShards = r.totalShardsLocked()
	if woke || a.memUsedLocked() < prevTotal {
		a.notify()
	}

	targetShards := max(needed, r.retained)
	extraShards := max(0, targetShards-r.remaining)

	return r.waitAndGrantStaticUpgradeLocked(ctx, extraNeeded, extraShards, func() {
		a.privateMemUsed += extraNeeded
		r.memWeight = fullPrivate
		r.staticExtraCheckerMem = chargedStaticExtra
		r.shrinkableStaticExtraMem = chargedShrinkableExtra
		r.preChargedRetainedMem = preChargedRetainedMem
		a.shards += extraShards
		r.remaining += extraShards
		r.maxWantedShards = r.totalShardsLocked()
	})
}

func (r *programReservation) waitAndGrantStaticUpgradeLocked(
	ctx context.Context,
	extraMem int,
	extraShards int,
	grantLocked func(),
) error {
	a := r.admission
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	if extraMem == 0 && extraShards == 0 {
		grantLocked()
		return nil
	}
	checkFitLocked := func() (fitsMem bool, fitsShards bool, heapBlocked bool) {
		fitsMem = a.memBudget <= 0 || a.memUsedLocked()+extraMem <= a.memBudget
		fitsShards = extraShards == 0 || a.shards+extraShards <= a.limit
		heapBlocked = a.heap.blocksProgramAdmissionLocked()
		return fitsMem, fitsShards, heapBlocked
	}

	otherActive := (a.activeUnits - 1) - len(a.staticUpgradeWaits)
	fitsMem, fitsShards, heapBlocked := checkFitLocked()
	if (fitsMem && fitsShards && !heapBlocked) || otherActive <= 0 {
		grantLocked()
		return nil
	}

	var heapTimer *time.Timer
	defer func() {
		if heapTimer != nil {
			heapTimer.Stop()
		}
	}()

	wait := &staticUpgradeWait{
		extraMem:    extraMem,
		extraShards: extraShards,
	}
	a.staticUpgradeWaits = append(a.staticUpgradeWaits, wait)
	if a.upgradeCond == nil {
		a.upgradeCond = sync.NewCond(&a.mu)
	}
	for {
		if r.closed || !r.holdsProgram {
			a.removeStaticUpgradeWaitLocked(wait)
			a.notify()
			return nil
		}
		if ctx != nil && ctx.Err() != nil {
			a.removeStaticUpgradeWaitLocked(wait)
			a.notify()
			return ctx.Err()
		}
		// While parked, r is counted in both a.activeUnits and a.staticUpgradeWaits,
		// so a.activeUnits - len(a.staticUpgradeWaits) is the exact count of other
		// active units (running Programs or downgraded plugin sessions) still
		// making forward progress toward freeing memory/shards.
		otherActive = a.activeUnits - len(a.staticUpgradeWaits)
		fitsMem, fitsShards, heapBlocked = checkFitLocked()
		if (fitsMem && fitsShards && !heapBlocked) || otherActive <= 0 {
			a.removeStaticUpgradeWaitLocked(wait)
			grantLocked()
			if len(a.staticUpgradeWaits) == 0 {
				a.notify()
			}
			return nil
		}
		if fitsMem && fitsShards && heapBlocked {
			if heapTimer == nil {
				heapTimer = time.AfterFunc(heapAdmissionPollInterval, func() {
					a.mu.Lock()
					a.notify()
					a.mu.Unlock()
				})
			} else {
				heapTimer.Reset(heapAdmissionPollInterval)
			}
		}
		a.upgradeCond.Wait()
	}
}

// downgradeTypedAfterNative releases the active Program compute slot and excess
// native shards once pre-native diagnostics and native lint have joined, while
// keeping the typed Program's shared SourceFile ASTs registered until close,
// keeping any sibling syntax-only cache additive, and deducting only the weight
// of checker instances actually reclaimed.
func (r *programReservation) downgradeTypedAfterNative(retainedShards int, reclaimedCheckerWeight int) {
	if r == nil {
		return
	}
	a := r.admission
	a.mu.Lock()
	defer a.mu.Unlock()
	if !r.holdsProgram {
		return
	}
	if r.building {
		r.building = false
		a.building--
	}
	r.holdsProgram = false
	r.maxWantedShards = 0
	a.programs--
	a.removeActiveProgramLocked(r)
	retainedShards = max(0, min(retainedShards, r.remaining))
	a.shards -= r.remaining - retainedShards
	r.remaining = retainedShards
	r.retained = retainedShards
	if r.reservedElasticMem > 0 {
		a.privateMemUsed -= r.reservedElasticMem
		r.reservedElasticMem = 0
	}
	if r.preChargedRetainedMem > 0 {
		a.privateMemUsed -= r.preChargedRetainedMem
		r.preChargedRetainedMem = 0
	}
	if r.retainedPrimaryMem > 0 {
		a.privateMemUsed -= r.retainedPrimaryMem
		r.retainedPrimaryMem = 0
	}
	shrinkCap := min(r.staticExtraCheckerMem, r.shrinkableStaticExtraMem)
	if reclaimedCheckerWeight > 0 && shrinkCap > 0 {
		deduct := min(r.memWeight, min(reclaimedCheckerWeight, shrinkCap))
		a.privateMemUsed -= deduct
		r.memWeight -= deduct
		r.staticExtraCheckerMem -= deduct
		r.shrinkableStaticExtraMem -= deduct
	}
	a.notify()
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
	if r.building {
		r.building = false
		a.building--
	}
	r.holdsProgram = false
	r.maxWantedShards = 0
	a.programs--
	a.removeActiveProgramLocked(r)
	retainedShards = max(0, min(retainedShards, r.remaining))
	a.shards -= r.remaining - retainedShards
	r.remaining = retainedShards
	r.retained = retainedShards
	a.privateMemUsed -= r.memWeight + r.reservedElasticMem + r.preChargedRetainedMem + r.retainedPrimaryMem
	r.memWeight = 0
	r.staticExtraCheckerMem = 0
	r.shrinkableStaticExtraMem = 0
	r.reservedElasticMem = 0
	r.preChargedRetainedMem = 0
	r.retainedPrimaryMem = 0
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
	a.notify()
}

// close runs after the admitted Program work and any retained consumers join.
// It returns retained capacity, resident memory weight, and work skipped by an
// abnormal exit, and only then releases the unit and any active Program slot.
// pinDeferredTypedOnClose keeps this reservation's resident typed Program
// weight (minus safely-capped reclaimed static checkers) and first-party
// programASTs pinned inside admission when r.close() runs, so multi-load
// progressive deferred plugin tasks cannot be over-packed by subsequent loads
// while their typeservice.Session still holds the Program and anchor checker.
func (r *programReservation) pinDeferredTypedOnClose(reclaimedWeight int) {
	if r == nil {
		return
	}
	a := r.admission
	a.mu.Lock()
	defer a.mu.Unlock()
	if r.closed {
		return
	}
	r.pinDeferredTyped = true
	r.pinReclaimedWeight = max(0, reclaimedWeight)
}

// pinResponseASTsOnClose keeps the unit's retained response *ast.SourceFile
// objects counted in admission's shared liveASTs pool after r.close() until the
// admission run completes.
func (r *programReservation) pinResponseASTsOnClose(asts []*ast.SourceFile) {
	if r == nil || len(asts) == 0 {
		return
	}
	a := r.admission
	a.mu.Lock()
	defer a.mu.Unlock()
	if r.closed {
		return
	}
	r.pinResponseASTs = asts
}

// configureSingleLoadPinning configures post-close pool pinning or unpinning
// for single-load inner admission tasks. When pinResident is true, the pool's
// full resident weight (baseOffset + r.memWeight) stays pinned in admission's
// pinnedMem; otherwise, once the last task for poolID completes without any
// sibling pinning poolID, pre-seeded pool memory is released (retaining only
// responseASTs when Demand.SourceFiles keeps target ASTs alive).
func (r *programReservation) configureSingleLoadPinning(
	poolID int,
	pinResident bool,
	baseOffset int,
	responseASTs []*ast.SourceFile,
) {
	if r == nil {
		return
	}
	a := r.admission
	a.mu.Lock()
	defer a.mu.Unlock()
	if r.closed {
		return
	}
	r.pinPoolID = poolID
	r.pinResident = pinResident
	r.pinBaseOffset = max(0, baseOffset)
	if !pinResident && len(responseASTs) > 0 {
		r.pinResponseASTs = responseASTs
	}
}

func (r *programReservation) close() {
	a := r.admission
	a.mu.Lock()
	defer a.mu.Unlock()
	if r.closed {
		return
	}
	r.closed = true
	r.syntaxSessionClosed = true
	if r.pinDeferredTyped {
		deduct := 0
		shrinkCap := min(r.staticExtraCheckerMem, r.shrinkableStaticExtraMem)
		if r.pinReclaimedWeight > 0 && shrinkCap > 0 {
			deduct = min(r.memWeight, min(r.pinReclaimedWeight, shrinkCap))
		}
		if pinnedPrivate := r.memWeight - deduct; pinnedPrivate > 0 {
			a.pinnedMem += pinnedPrivate
		}
		if len(r.programASTs) > 0 {
			a.pinnedASTs = append(a.pinnedASTs, r.programASTs)
			r.programASTs = nil
		}
		r.pinDeferredTyped = false
		r.pinReclaimedWeight = 0
	}
	if r.pinPoolID >= 0 && r.pinPoolID < len(a.poolRemainingTasks) && a.poolRemainingTasks[r.pinPoolID] > 0 {
		a.poolRemainingTasks[r.pinPoolID]--
	}
	if r.pinResident {
		finalPinned := r.pinBaseOffset + r.memWeight
		if r.pinPoolID >= 0 && r.pinPoolID < len(a.poolKeepPinned) {
			a.poolKeepPinned[r.pinPoolID] = true
		}
		if finalPinned > 0 {
			delta := finalPinned
			if r.pinPoolID >= 0 && r.pinPoolID < len(a.pinnedByPool) {
				prev := a.pinnedByPool[r.pinPoolID]
				if finalPinned > prev {
					delta = finalPinned - prev
					a.pinnedByPool[r.pinPoolID] = finalPinned
				} else {
					delta = 0
				}
			}
			a.pinnedMem += delta
		}
		r.pinResident = false
	} else if r.pinPoolID >= 0 && r.pinPoolID < len(a.pinnedByPool) {
		keepPinned := r.pinPoolID < len(a.poolKeepPinned) && a.poolKeepPinned[r.pinPoolID]
		remaining := 0
		if r.pinPoolID < len(a.poolRemainingTasks) {
			remaining = a.poolRemainingTasks[r.pinPoolID]
		}
		if !keepPinned && remaining == 0 && a.pinnedByPool[r.pinPoolID] > 0 {
			a.pinnedMem -= a.pinnedByPool[r.pinPoolID]
			a.pinnedByPool[r.pinPoolID] = 0
		}
	}
	a.shards -= r.remaining + r.elasticShards
	a.privateMemUsed -= r.memWeight + r.reservedElasticMem + r.preChargedRetainedMem + r.retainedPrimaryMem + r.elasticMem + r.syntaxWeight
	if r.activePinnedWeight > 0 {
		a.activePinnedMem -= r.activePinnedWeight
		r.activePinnedWeight = 0
	}
	r.remaining = 0
	r.retained = 0
	r.elasticShards = 0
	r.maxWantedShards = 0
	r.memWeight = 0
	r.staticExtraCheckerMem = 0
	r.shrinkableStaticExtraMem = 0
	r.reservedElasticMem = 0
	r.preChargedRetainedMem = 0
	r.retainedPrimaryMem = 0
	r.elasticMem = 0
	r.syntaxWeight = 0
	r.pluginBaseWeight = 0
	r.syntaxParsedASTs = 0
	r.pinBaseOffset = 0
	r.pinPoolID = -1
	r.releasePluginASTsLocked()
	r.releaseProgramASTsLocked()
	r.releaseRetainedASTsLocked()
	if len(r.pinResponseASTs) > 0 {
		if a.liveASTs == nil {
			a.liveASTs = make(map[*ast.SourceFile]liveASTRefs, len(r.pinResponseASTs))
		}
		for _, sf := range r.pinResponseASTs {
			a.addRetainedASTLocked(sf)
		}
		a.pinnedRetainedASTs = append(a.pinnedRetainedASTs, r.pinResponseASTs)
		r.pinResponseASTs = nil
	}
	if r.building {
		r.building = false
		a.building--
	}
	if r.holdsProgram {
		r.holdsProgram = false
		a.programs--
		a.removeActiveProgramLocked(r)
	}
	a.activeUnits--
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
