package linter

import (
	"context"
	"fmt"
	"runtime"
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/linter/sysmem"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
)

const (
	// Streamed small checker-free batches (such as 192-file unbound source-only
	// batches) run under maxAdmittedPrograms=4: split each 192-file batch across
	// up to 4 workers (48 files/worker) while capping per-load shard estimates to
	// 4 so multiple batches pipeline preparation, projection, and native lint
	// concurrently across high-core machines.
	streamedSmallCheckerFreeTargetCap       = 256
	maxStreamedSmallCheckerFreeShards       = 4
	minStreamedCheckerFreeFilesPerLintShard = 48
)

func streamedSmallCheckerFreeWorkerCount(fileCount int, budget int) int {
	if fileCount <= 0 || budget <= 0 {
		return 0
	}
	capWorkers := min(maxStreamedSmallCheckerFreeShards, budget)
	return max(1, min(capWorkers, fileCount/minStreamedCheckerFreeFilesPerLintShard))
}

// executeObservation owns admission, lifetime and the result boundary for all
// integrations and rule backends. A provider publishes complete disjoint
// bindings; loading failures never trigger a second execution of rules.
func executeObservation(
	ctx context.Context,
	provider GenerationProvider,
	snapshot SourceSnapshot,
	policy ObservationPolicy,
	dispatcher EslintPluginDispatcher,
	index int,
	planChanges bool,
	stopOnTargetSyntaxErrors bool,
	autofixCache *autofixNativeCache,
) (observationExecution, error) {
	if err := ctx.Err(); err != nil {
		return observationExecution{}, err
	}
	plan, err := provider.PlanGeneration(ctx, snapshot)
	if err != nil {
		return observationExecution{}, &GenerationLoadError{Err: err}
	}
	loads := plan.Loads
	results := make([]observationUnitExecution, len(loads))
	errs := make([]error, len(loads))
	transferred := false
	defer func() {
		if !transferred {
			for _, unit := range results {
				if unit.deferredTask != nil {
					unit.deferredTask.closeTypes()
				}
			}
		}
	}()
	resources := newPluginDispatchResources()
	sourceReadLimit := runtime.GOMAXPROCS(0)
	if plan.SingleThreaded {
		sourceReadLimit = 1
	}
	sourceReads := make(pluginSourceReadSlots, sourceReadLimit)
	budget := max(1, runtime.GOMAXPROCS(0))
	var memBudget, maxPrograms, soloExtraMemBudget int
	var memLimit sysmem.MemoryLimit
	expectedElasticCap := 1
	if !plan.SingleThreaded && len(loads) > 1 {
		memBudget, maxPrograms, soloExtraMemBudget, memLimit = effectiveElasticSchedulingLimits(budget)
		expectedElasticCap = max(1, budget/max(1, maxPrograms))
	}
	estimates := make([]int, len(loads))
	maxCheckers := make([]int, len(loads))
	weights := make([]int, len(loads))
	initialWorks := make([]int64, len(loads))
	elasticReserves := make([]int, len(loads))
	staticExtraCheckerMems := make([]int, len(loads))
	shrinkableStaticExtraMems := make([]int, len(loads))
	preChargedRetainedMems := make([]int, len(loads))
	thinRoots := make([]bool, len(loads))
	retainedCheckers := make([]int, len(loads))
	checkerFreeCaps := make([]int, len(loads))
	for i, load := range loads {
		thinRoots[i] = load.ThinRoot
		retainedCheckers[i] = load.CheckerCount
		initialWorks[i] = max(int64(1), int64(max(load.TargetCount, 1))*elasticEstimatedWorkUsPerFile)
		initialCheckers := load.CheckerCount
		elasticPlan := false
		if load.CheckerCount > 0 {
			if load.ElasticCheckers && !plan.SingleThreaded {
				// Elastic one-shot loads reserve a single CPU shard up front so
				// constrained hosts run concurrent Programs on 1 checker each,
				// while pre-reserving expected concurrent checker headroom
				// (bounded by soloExtraMemBudget on constrained hosts) so large
				// graphs neither over-pack memory nor bypass solo limits.
				elasticPlan = true
				initialCheckers = min(load.CheckerCount, expectedElasticCap)
				estimates[i] = 1
				maxCheckers[i] = max(1, load.CheckerCount)
			} else {
				estimates[i] = load.CheckerCount
				maxCheckers[i] = load.CheckerCount
			}
		} else if len(loads) > 1 && load.TargetCount <= streamedSmallCheckerFreeTargetCap {
			checkerFreeCaps[i] = max(1, streamedSmallCheckerFreeWorkerCount(load.TargetCount, budget))
			// Reserve only the single loading/parsing slot up front so up to
			// min(budget, maxAdmittedPrograms) streamed batches overlap source reads
			// and AST construction; native lint claims any spare worker shards from
			// the remaining CPU budget when execution begins.
			estimates[i] = 1
			maxCheckers[i] = checkerFreeCaps[i]
		} else {
			estimates[i] = max(1, checkerFreeLintWorkerCount(load.TargetCount, budget))
			maxCheckers[i] = estimates[i]
		}
		if elasticPlan {
			extraWeight := extraCheckerMemoryWeight(max(load.RootFileCount, load.TargetCount))
			reserve := max(0, initialCheckers-1) * extraWeight
			if soloExtraMemBudget > 0 {
				reserve = min(reserve, soloExtraMemBudget)
			}
			weights[i] = estimateProgramMemoryWeight(true, load.RootFileCount, load.TargetCount, 1) + reserve
		} else {
			weights[i] = estimateProgramMemoryWeight(
				load.CheckerCount > 0,
				load.RootFileCount,
				load.TargetCount,
				initialCheckers,
			)
		}
	}
	needsScheduling := !plan.SingleThreaded && len(loads) > 1
	var singleUnitAutofixCache *autofixNativeCache
	if len(loads) == 1 {
		singleUnitAutofixCache = autofixCache
	}
	configurePrepared := func(i int, prepared *preparedObservation, reservation *programReservation, collectWeight bool) error {
		loadMeta := prepared.loadMeta
		// Evaluate elastic eligibility per Program independently of typed-plugin
		// presence or lease policy (elastic typed-plugin loads initialize a
		// 1-slot elastic-only pool via EnsureElasticPool before plugin queries),
		// so load timing, grouping, or shared-pool borrowing across native and
		// typed-plugin loads never alters partition boundaries or diagnostics.
		typeCheck := prepared.native != nil && prepared.native.execution != nil && prepared.native.execution.typeCheck
		loadAllowsElastic := loadMeta.ElasticCheckers &&
			!plan.SingleThreaded &&
			(prepared.native == nil || prepared.native.execution == nil || (!typeCheck && !prepared.native.execution.options.SingleThreaded))

		type poolAgg struct {
			seen               bool
			canRunElastic      bool
			classifiedElastic  bool
			typed              bool
			reclaimable        bool
			graphFiles         int
			checkerCount       int
			populatedCheckers  int
			hasRetainedChecker bool
			usesTypedPlugin    bool
			sharedAcrossLoads  bool
			execCount          int
		}
		distinctPoolCount := 0
		maxProgIdx := -1
		for _, info := range prepared.programInfo {
			if info.poolID+1 > distinctPoolCount {
				distinctPoolCount = info.poolID + 1
			}
			if info.progIndex > maxProgIdx {
				maxProgIdx = info.progIndex
			}
		}
		var pools []poolAgg
		if distinctPoolCount > 0 {
			pools = make([]poolAgg, distinctPoolCount)
		}
		execProgCount := 0
		var plannedElastic []bool
		var plannedTypedPlugin []bool
		var plannedSharedPool []bool
		var plannedPinnedAfterNative []bool
		var plannedPoolID []int
		if prepared.native != nil && prepared.native.execution != nil && len(prepared.native.execution.programs) > 0 {
			execProgCount = len(prepared.native.execution.programs)
			plannedElastic = make([]bool, execProgCount)
			plannedTypedPlugin = make([]bool, execProgCount)
			plannedSharedPool = make([]bool, execProgCount)
			plannedPinnedAfterNative = make([]bool, execProgCount)
			plannedPoolID = make([]int, execProgCount)
			for idx := range plannedPoolID {
				plannedPoolID[idx] = -1
			}
		}
		// Pass 1: aggregate requirements across every wrapper sharing one
		// underlying checker pool before assigning per-task execution modes so
		// wrapper order or facade splitting can never diverge elastic decisions.
		for _, info := range prepared.programInfo {
			agg := &pools[info.poolID]
			if !agg.seen {
				agg.seen = true
				agg.canRunElastic = info.canRunElastic
				agg.typed = info.typed
				agg.reclaimable = info.reclaimable
				agg.graphFiles = info.graphFiles
				agg.checkerCount = info.checkerCount
				agg.populatedCheckers = info.populatedCheckers
				agg.hasRetainedChecker = info.hasRetainedChecker
				agg.usesTypedPlugin = info.usesTypedPlugin
				agg.sharedAcrossLoads = info.sharedAcrossLoads
			} else {
				agg.canRunElastic = agg.canRunElastic && info.canRunElastic
				agg.typed = agg.typed || info.typed
				agg.reclaimable = agg.reclaimable && info.reclaimable
				agg.graphFiles = max(agg.graphFiles, info.graphFiles)
				agg.checkerCount = max(agg.checkerCount, info.checkerCount)
				agg.populatedCheckers = max(agg.populatedCheckers, info.populatedCheckers)
				agg.hasRetainedChecker = agg.hasRetainedChecker || info.hasRetainedChecker
				agg.usesTypedPlugin = agg.usesTypedPlugin || info.usesTypedPlugin
				agg.sharedAcrossLoads = agg.sharedAcrossLoads || info.sharedAcrossLoads
			}
			if info.execIndex >= 0 && info.execIndex < execProgCount {
				agg.execCount++
			}
		}
		for pIdx := range pools {
			agg := &pools[pIdx]
			if !agg.seen {
				continue
			}
			agg.classifiedElastic = loadAllowsElastic && agg.canRunElastic
		}
		prepared.distinctPoolCount = distinctPoolCount
		prepared.nonShrinkablePools = nil
		var elasticByProgIdx []bool
		var poolIDByProgIdx []int
		var shrinkableByProgIdx []bool
		if maxProgIdx >= 0 && len(prepared.plugin.types) > 0 {
			elasticByProgIdx = make([]bool, maxProgIdx+1)
			poolIDByProgIdx = make([]int, maxProgIdx+1)
			shrinkableByProgIdx = make([]bool, maxProgIdx+1)
			for idx := range poolIDByProgIdx {
				poolIDByProgIdx[idx] = -1
			}
		}
		// Pass 2: stamp finalized per-pool decisions onto every execution task.
		hasOwnerRelease := prepared.lease.hasOwnerRelease()
		for k := range prepared.programInfo {
			info := &prepared.programInfo[k]
			agg := &pools[info.poolID]
			info.classifiedElastic = agg.classifiedElastic
			if agg.sharedAcrossLoads {
				if prepared.nonShrinkablePools == nil {
					prepared.nonShrinkablePools = make([]bool, distinctPoolCount)
				}
				prepared.nonShrinkablePools[info.poolID] = true
			}
			if elasticByProgIdx != nil && info.progIndex >= 0 && info.progIndex < len(elasticByProgIdx) {
				elasticByProgIdx[info.progIndex] = agg.classifiedElastic
				poolIDByProgIdx[info.progIndex] = info.poolID
				shrinkableByProgIdx[info.progIndex] = !agg.sharedAcrossLoads
			}
			if info.execIndex >= 0 && info.execIndex < execProgCount {
				plannedPoolID[info.execIndex] = info.poolID
				if agg.classifiedElastic {
					plannedElastic[info.execIndex] = true
				}
				if agg.usesTypedPlugin {
					plannedTypedPlugin[info.execIndex] = true
				}
				if agg.sharedAcrossLoads {
					plannedSharedPool[info.execIndex] = true
				}
				if agg.usesTypedPlugin || hasOwnerRelease {
					plannedPinnedAfterNative[info.execIndex] = true
				}
			}
		}
		for _, lease := range prepared.plugin.types {
			lease.setProgramPoolMeta(elasticByProgIdx, poolIDByProgIdx, shrinkableByProgIdx)
		}

		elasticProgramCount := 0
		elasticConfiguredCheckers := 0
		activeElasticResident := 0
		hasElasticRetainedStart := false
		staticProgramCount := 0
		staticCheckerSum := 0
		activeStaticResident := 0
		maxStaticCheckerCount := 0
		shrinkableStaticExtraCheckers := 0
		hasReclaimableStatic := false
		unboundProgramCount := 0
		for pIdx := range pools {
			agg := &pools[pIdx]
			if !agg.seen {
				continue
			}
			if agg.classifiedElastic {
				elasticProgramCount++
				elasticConfiguredCheckers += agg.checkerCount
				workResident := 0
				if agg.execCount > 0 || agg.usesTypedPlugin {
					workResident = 1
				}
				activeElasticResident += max(workResident, agg.populatedCheckers)
				if agg.execCount > 1 || (agg.execCount > 0 && agg.hasRetainedChecker) {
					hasElasticRetainedStart = true
				}
			} else if agg.typed {
				staticProgramCount++
				staticCheckerSum += agg.checkerCount
				workResident := 0
				if agg.execCount > 0 || typeCheck {
					workResident = agg.checkerCount
					maxStaticCheckerCount = max(maxStaticCheckerCount, agg.checkerCount)
				} else if agg.usesTypedPlugin {
					workResident = 1
					maxStaticCheckerCount = max(maxStaticCheckerCount, 1)
				}
				populated := agg.populatedCheckers
				if !agg.reclaimable {
					// Opaque non-reclaimable pools (for example tsgo's default
					// compiler.checkerPool or LSP project pools) cannot expose
					// whether slots were already populated directly on
					// *compiler.Program; conservatively charge their clamped
					// configured pool size.
					populated = max(populated, agg.checkerCount)
				}
				resident := max(workResident, populated)
				activeStaticResident += resident
				if agg.reclaimable && agg.usesTypedPlugin && !agg.sharedAcrossLoads && resident > 1 {
					shrinkableStaticExtraCheckers += resident - 1
				}
				if agg.reclaimable {
					hasReclaimableStatic = true
				}
			} else {
				unboundProgramCount++
			}
		}
		if elasticProgramCount == 0 {
			plannedElastic = nil
		}

		canUseElastic := needsScheduling &&
			elasticProgramCount == 1 &&
			staticProgramCount == 0 &&
			unboundProgramCount == 0 &&
			execProgCount <= 1
		groupedSerial := needsScheduling &&
			!canUseElastic &&
			(elasticProgramCount > 0 || distinctPoolCount > 1 || execProgCount > 1)
		// Only override caller-provided CheckerCount for reclaimable pools,
		// elastic-configured loads, or grouped serial loads containing typed
		// Programs; single-Program non-reclaimable non-elastic loads preserve
		// their explicit GenerationLoad.CheckerCount hint.
		overrideStaticCount := loadMeta.ElasticCheckers || elasticProgramCount > 0 || hasReclaimableStatic || (groupedSerial && staticProgramCount > 0)

		// Decouple CPU concurrency (cpuShards) from resident checker memory
		// (extraResidentCheckers): serial grouped execution limits simultaneous
		// CPU shards while still charging every distinct Program whose primary
		// or static checker pool can remain resident through the load lease.
		cpuShards := loadMeta.CheckerCount
		extraResidentCheckers := max(0, loadMeta.CheckerCount-1)
		shrinkableExtraCheckers := 0
		switch {
		case canUseElastic:
			cpuShards = 1
			extraResidentCheckers = 0
		case groupedSerial && overrideStaticCount:
			if elasticProgramCount > 0 || staticProgramCount > 0 {
				cpuShards = max(1, maxStaticCheckerCount)
			} else {
				cpuShards = 0
			}
			extraResidentCheckers = max(0, activeElasticResident+activeStaticResident-1)
			shrinkableExtraCheckers = min(extraResidentCheckers, shrinkableStaticExtraCheckers)
		case overrideStaticCount:
			if activeStaticResident > 0 {
				cpuShards = max(1, maxStaticCheckerCount)
				extraResidentCheckers = max(0, activeStaticResident-1)
			} else {
				cpuShards = 0
				extraResidentCheckers = 0
			}
			shrinkableExtraCheckers = min(extraResidentCheckers, shrinkableStaticExtraCheckers)
		}

		typed := false
		if overrideStaticCount {
			typed = staticProgramCount > 0 || elasticProgramCount > 0
		} else {
			typed = loadMeta.CheckerCount > 0
		}
		if collectWeight {
			effectiveRootFiles := loadMeta.RootFileCount
			checkerGraphFiles := loadMeta.RootFileCount
			if prepared.hasLoadedPrograms {
				effectiveRootFiles = prepared.loadedWeightFiles
				if unboundProgramCount > 0 && prepared.loadedCheckerGraphFiles > 0 {
					checkerGraphFiles = prepared.loadedCheckerGraphFiles
				} else {
					checkerGraphFiles = max(prepared.loadedCheckerGraphFiles, effectiveRootFiles)
				}
			}
			reservedElasticMem := 0
			prepared.perExtraCheckerWeight = 0
			if typed {
				graphForExtra := checkerGraphFiles
				if unboundProgramCount == 0 || !prepared.hasLoadedPrograms || prepared.loadedCheckerGraphFiles == 0 {
					graphForExtra = max(checkerGraphFiles, loadMeta.TargetCount)
				}
				prepared.perExtraCheckerWeight = extraCheckerMemoryWeight(graphForExtra)
			}
			preChargedRetainedMem := 0
			if typed && hasElasticRetainedStart && (canUseElastic || groupedSerial) {
				preChargedRetainedMem = prepared.perExtraCheckerWeight
			}
			if canUseElastic {
				plannedMax := 1
				if execProgCount > 0 {
					plannedMax = max(1, max(loadMeta.CheckerCount, elasticConfiguredCheckers))
					if prepared.native != nil && prepared.native.execution != nil && len(prepared.native.execution.programs) == 1 {
						task := prepared.native.execution.programs[0]
						plannedMax = max(plannedMax, program.PlannedCheckerCount(
							plan.SingleThreaded,
							len(task.files),
							checkerGraphFiles,
							task.program.Options(),
						))
					}
					expectedCheckers := min(plannedMax, expectedElasticCap)
					reservedElasticMem = max(0, expectedCheckers-1) * prepared.perExtraCheckerWeight
					if soloExtraMemBudget > 0 {
						reservedElasticMem = min(reservedElasticMem, soloExtraMemBudget)
					}
					reservedElasticMem = max(0, reservedElasticMem-preChargedRetainedMem)
				}
				if reservation == nil {
					maxCheckers[i] = plannedMax
				} else {
					reservation.setMaxWantedShards(plannedMax)
				}
			}
			if loadMeta.TargetCount == 0 && effectiveRootFiles > 0 {
				reconciledWork := max(int64(1), int64(effectiveRootFiles)*elasticEstimatedWorkUsPerFile)
				if reservation == nil {
					initialWorks[i] = reconciledWork
				} else {
					reservation.setRemainingWork(reconciledWork)
				}
			}
			actualWeight := estimateProgramMemoryWeight(
				typed,
				effectiveRootFiles,
				loadMeta.TargetCount,
				1,
			)
			staticExtraCheckerMem := 0
			shrinkableStaticExtraMem := 0
			if typed && extraResidentCheckers > 0 {
				staticExtraCheckerMem = extraResidentCheckers * prepared.perExtraCheckerWeight
				shrinkableStaticExtraMem = shrinkableExtraCheckers * prepared.perExtraCheckerWeight
				actualWeight += staticExtraCheckerMem
			}
			var ownedASTs []*ast.SourceFile
			if typed {
				ownedASTs = prepared.loadedASTs
			}
			prepared.loadedASTs = nil
			preStaticExtraMem := max(0, loadMeta.CheckerCount-1) * prepared.perExtraCheckerWeight
			needsStaticUpgrade := !canUseElastic &&
				overrideStaticCount &&
				(loadMeta.ElasticCheckers || cpuShards > loadMeta.CheckerCount || staticExtraCheckerMem > preStaticExtraMem || preChargedRetainedMem > 0) &&
				(staticExtraCheckerMem > 0 || preChargedRetainedMem > 0 || cpuShards > 1)
			if reservation == nil {
				weights[i] = actualWeight + preChargedRetainedMem + reservedElasticMem
				elasticReserves[i] = reservedElasticMem
				staticExtraCheckerMems[i] = staticExtraCheckerMem
				shrinkableStaticExtraMems[i] = shrinkableStaticExtraMem
				preChargedRetainedMems[i] = preChargedRetainedMem
				if canUseElastic {
					estimates[i] = 1
				} else if groupedSerial {
					estimates[i] = max(1, cpuShards)
					maxCheckers[i] = estimates[i]
				} else if typed && (loadMeta.ElasticCheckers || overrideStaticCount) {
					estimates[i] = max(1, cpuShards)
					maxCheckers[i] = estimates[i]
				} else if overrideStaticCount && !typed && loadMeta.CheckerCount > 0 {
					plain := 1
					if execProgCount > 0 {
						plain = max(1, checkerFreeLintWorkerCount(max(loadMeta.TargetCount, effectiveRootFiles), budget))
					}
					estimates[i] = plain
					maxCheckers[i] = plain
				}
				prepared.loadedASTs = ownedASTs
			} else if needsStaticUpgrade {
				if err := reservation.acquireStaticExecutionFull(
					ctx,
					actualWeight,
					staticExtraCheckerMem,
					shrinkableStaticExtraMem,
					preChargedRetainedMem,
					max(1, cpuShards),
					ownedASTs,
				); err != nil {
					return err
				}
			} else if canUseElastic && preChargedRetainedMem > 0 {
				if err := reservation.acquireElasticRetainedStart(
					ctx,
					actualWeight,
					preChargedRetainedMem,
					reservedElasticMem,
					ownedASTs,
				); err != nil {
					return err
				}
			} else {
				targetReadyShards := -1
				if groupedSerial {
					targetReadyShards = max(1, cpuShards)
				} else if loadMeta.ElasticCheckers && !canUseElastic && typed {
					wanted := max(1, cpuShards)
					reservation.ensureAtLeast(wanted)
					reservation.setMaxWantedShards(wanted)
				} else if overrideStaticCount && !typed && loadMeta.CheckerCount > 0 {
					plain := 1
					if execProgCount > 0 {
						plain = max(1, checkerFreeLintWorkerCount(max(loadMeta.TargetCount, effectiveRootFiles), budget))
						checkerFreeCaps[i] = plain
					}
					reservation.setMaxWantedShards(plain)
				}
				reservation.finishBuildWithASTsAndDetails(
					actualWeight,
					staticExtraCheckerMem,
					shrinkableStaticExtraMem,
					reservedElasticMem,
					preChargedRetainedMem,
					targetReadyShards,
					ownedASTs,
				)
			}
		}
		if canUseElastic {
			retainedCheckers[i] = 1
		} else if groupedSerial {
			if typed {
				retainedCheckers[i] = max(1, cpuShards)
			} else {
				retainedCheckers[i] = 0
			}
		} else if overrideStaticCount {
			if activeStaticResident > 0 {
				retainedCheckers[i] = max(1, cpuShards)
			} else if elasticProgramCount > 0 {
				retainedCheckers[i] = 1
			} else {
				retainedCheckers[i] = 0
			}
		} else {
			retainedCheckers[i] = loadMeta.CheckerCount
		}
		if prepared.lease.hasOwnerRelease() || planChanges {
			// Owner-leased pools and fix planning hold the configured pool capacity
			// through the last native/plugin borrower. Request-owned immutable loads
			// release unused native shards on ready()/done() and downgrade post-native.
			reservation.retainUntilClose(retainedCheckers[i])
		}
		pinnedResidentMem := 0
		prepared.zeroExecPoolExtraWeight = nil
		if !needsScheduling && execProgCount > 1 {
			for pIdx := range pools {
				agg := &pools[pIdx]
				if !agg.seen || agg.execCount > 0 {
					continue
				}
				if agg.usesTypedPlugin {
					resident := max(1, agg.populatedCheckers)
					if !agg.classifiedElastic {
						resident = max(resident, agg.checkerCount)
					} else {
						if prepared.zeroExecPoolExtraWeight == nil {
							prepared.zeroExecPoolExtraWeight = make([]int, distinctPoolCount)
						}
						prepared.zeroExecPoolExtraWeight[pIdx] = extraCheckerMemoryWeight(agg.graphFiles)
					}
					pinnedResidentMem += estimateProgramMemoryWeight(agg.typed, agg.graphFiles, 0, resident)
				} else if hasOwnerRelease {
					populated := agg.populatedCheckers
					if agg.typed && !agg.reclaimable {
						populated = max(populated, agg.checkerCount)
					}
					if populated > 0 {
						pinnedResidentMem += estimateProgramMemoryWeight(agg.typed, agg.graphFiles, 0, populated)
					} else if agg.graphFiles > 0 {
						// Owner-leased zero-target Programs retain their parsed
						// SourceFile ASTs until ReleaseFunc runs, even before any
						// checker is populated.
						pinnedResidentMem += estimateProgramMemoryWeight(false, agg.graphFiles, 0, 1)
					}
				}
			}
		}
		if prepared.native != nil && prepared.native.execution != nil {
			exec := prepared.native.execution
			exec.options.elasticDecisionSet = true
			exec.options.elasticEnabled = false
			exec.options.elasticSerialOnly = false
			exec.options.perExtraCheckerWeight = 0
			exec.plannedElastic = nil
			exec.plannedTypedPlugin = plannedTypedPlugin
			exec.plannedSharedPool = plannedSharedPool
			exec.plannedPinnedAfterNative = plannedPinnedAfterNative
			exec.pinnedResidentMem = pinnedResidentMem
			exec.plannedPoolID = plannedPoolID
			exec.plannedPoolCount = distinctPoolCount
			exec.retainTargetASTs = policy.Demand.SourceFiles
			if canUseElastic {
				exec.options.elasticEnabled = true
				exec.options.perExtraCheckerWeight = prepared.perExtraCheckerWeight
				exec.plannedElastic = plannedElastic
			} else if groupedSerial {
				exec.options.elasticSerialOnly = true
				exec.options.perExtraCheckerWeight = prepared.perExtraCheckerWeight
				exec.plannedElastic = plannedElastic
			} else if !needsScheduling {
				exec.plannedElastic = plannedElastic
			}
			if checkerFreeCaps[i] > 0 {
				exec.options.checkerFreeWorkers = checkerFreeCaps[i]
			}
		}
		prepared.plugin.resources = resources
		if len(prepared.plugin.inputs) != 0 {
			// Projection and plugin queries remain active after native shards finish.
			reservation.retainUntilClose(1)
		}
		return nil
	}
	prepare := func(i int, reservation *programReservation, unitCache *autofixNativeCache, collectProgs bool) (preparedObservation, []*program.Program, error) {
		load := loads[i]
		loads[i] = GenerationLoad{}
		loadMeta := GenerationLoad{
			TargetCount:     load.TargetCount,
			RootFileCount:   load.RootFileCount,
			CheckerCount:    load.CheckerCount,
			ThinRoot:        load.ThinRoot,
			ElasticCheckers: load.ElasticCheckers,
		}
		collectWeight := needsScheduling && (reservation != nil || stopOnTargetSyntaxErrors)
		prepared, loadedProgs, err := prepareObservation(ctx, load.Acquire, snapshot, policy, dispatcher,
			planChanges, stopOnTargetSyntaxErrors, collectWeight, collectProgs, reservation, sourceReads, unitCache)
		if err != nil {
			reservation.finishBuild(0)
			return prepared, nil, err
		}
		prepared.loadMeta = loadMeta
		if err := configurePrepared(i, &prepared, reservation, collectWeight); err != nil {
			clear(prepared.programInfo)
			prepared.programInfo = nil
			prepared.native.close()
			prepared.plugin.closeTypes()
			prepared.lease.close()
			return preparedObservation{}, nil, err
		}
		return prepared, loadedProgs, nil
	}
	// Syntax-gated operations decide whether any plugin work may run only
	// after every target is prepared. Ordinary observations stream units.
	var prepared []preparedObservation
	if stopOnTargetSyntaxErrors {
		prepared = make([]preparedObservation, len(loads))
		defer func() {
			for _, work := range prepared {
				clear(work.loadedASTs)
				clear(work.programInfo)
				if work.lease != nil {
					work.native.close()
					work.plugin.closeTypes()
					work.lease.close()
				}
			}
		}()
		var loadProgs [][]*program.Program
		if len(loads) > 1 {
			loadProgs = make([][]*program.Program, len(loads))
			defer func() {
				for i := range loadProgs {
					clear(loadProgs[i])
				}
				clear(loadProgs)
			}()
		}
		blocked := false
		for i := range loads {
			var progs []*program.Program
			prepared[i], progs, err = prepare(i, nil, singleUnitAutofixCache, loadProgs != nil)
			if err != nil {
				return observationExecution{}, err
			}
			if loadProgs != nil {
				loadProgs[i] = progs
			}
			blocked = blocked || prepared[i].targetSyntaxBlocked
		}
		if blocked {
			for i := range prepared {
				prepared[i].targetSyntaxBlocked = true
				prepared[i].plugin.closeTypes()
				prepared[i].plugin = pluginTask{}
				for k := range prepared[i].programInfo {
					prepared[i].programInfo[k].usesTypedPlugin = false
				}
				_ = configurePrepared(i, &prepared[i], nil, needsScheduling)
			}
		}
		if len(loadProgs) > 1 {
			// Refresh live checker-pool state across every prepared load
			// (including idle/zero-target pools) after the last acquisition
			// completes so external queries that ran during a later Acquire
			// never leave an earlier load's weight or eligibility stale.
			for i := range prepared {
				progs := loadProgs[i]
				changed := false
				for k := range prepared[i].programInfo {
					if k >= len(progs) || progs[k] == nil {
						continue
					}
					prog := progs[k]
					info := &prepared[i].programInfo[k]
					liveCanElastic := prog.CanRunElasticNativeLint()
					liveCheckerCount := info.checkerCount
					if info.typed {
						liveCheckerCount = max(1, prog.ConfiguredCheckerCount())
					}
					livePopulated := prog.PopulatedCheckerCount()
					liveRetained := prog.HasRetainedPrimaryChecker()
					if livePopulated != info.populatedCheckers ||
						liveRetained != info.hasRetainedChecker ||
						liveCanElastic != info.canRunElastic ||
						liveCheckerCount != info.checkerCount {
						info.populatedCheckers = livePopulated
						info.hasRetainedChecker = liveRetained
						info.canRunElastic = liveCanElastic
						info.checkerCount = liveCheckerCount
						changed = true
					}
				}
				if changed {
					_ = configurePrepared(i, &prepared[i], nil, needsScheduling)
				}
			}
			// Reconcile any checker pool shared across multiple prepared loads
			// before execution starts so load ordering and GOMAXPROCS cannot
			// race static vs elastic pool initialization or omit retained
			// primary checker pre-charging. Keep loadProgs strictly local
			// and clear it immediately so no pool references outlive preparation.
			type sharedPoolState struct {
				activeLoadCount  int
				lastActiveLoad   int
				allActiveElastic bool
			}
			shared := make(map[program.CheckerPoolID]*sharedPoolState)
			for i := range prepared {
				progs := loadProgs[i]
				loadTypeCheck := prepared[i].native != nil && prepared[i].native.execution != nil && prepared[i].native.execution.typeCheck
				for k, info := range prepared[i].programInfo {
					if k >= len(progs) || progs[k] == nil {
						continue
					}
					if !info.hasTypedNative && !info.usesTypedPlugin && (!loadTypeCheck || !info.typed) {
						continue
					}
					key := progs[k].CheckerPoolIdentity()
					st := shared[key]
					if st == nil {
						st = &sharedPoolState{lastActiveLoad: -1, allActiveElastic: true}
						shared[key] = st
					}
					if st.lastActiveLoad != i {
						st.activeLoadCount++
						st.lastActiveLoad = i
					}
					if !info.classifiedElastic {
						st.allActiveElastic = false
					}
				}
			}
			for i := range prepared {
				progs := loadProgs[i]
				loadTypeCheck := prepared[i].native != nil && prepared[i].native.execution != nil && prepared[i].native.execution.typeCheck
				changed := false
				for k := range prepared[i].programInfo {
					if k >= len(progs) || progs[k] == nil {
						continue
					}
					info := &prepared[i].programInfo[k]
					if !info.hasTypedNative && !info.usesTypedPlugin && (!loadTypeCheck || !info.typed) {
						continue
					}
					st := shared[progs[k].CheckerPoolIdentity()]
					if st == nil || st.activeLoadCount < 2 {
						continue
					}
					if !info.sharedAcrossLoads {
						info.sharedAcrossLoads = true
						changed = true
					}
					if !st.allActiveElastic {
						if info.canRunElastic {
							info.canRunElastic = false
							changed = true
						}
					} else if !info.hasRetainedChecker {
						info.hasRetainedChecker = true
						changed = true
					}
				}
				if changed {
					_ = configurePrepared(i, &prepared[i], nil, needsScheduling)
				}
			}
			for i := range loadProgs {
				clear(loadProgs[i])
			}
			clear(loadProgs)
		}
	}
	runUnit := func(i int, reservation *programReservation, unitCache *autofixNativeCache) {
		var work preparedObservation
		if prepared != nil {
			work = prepared[i]
			prepared[i] = preparedObservation{}
			work.reservation = reservation
			if reservation != nil {
				reservation.finishBuildWithASTsAndDetails(
					weights[i]-elasticReserves[i]-preChargedRetainedMems[i],
					staticExtraCheckerMems[i],
					shrinkableStaticExtraMems[i],
					elasticReserves[i],
					preChargedRetainedMems[i],
					-1,
					work.loadedASTs,
				)
			} else {
				clear(work.loadedASTs)
			}
			work.loadedASTs = nil
			if work.lease.hasOwnerRelease() || planChanges {
				reservation.retainUntilClose(retainedCheckers[i])
			}
			if len(work.plugin.inputs) != 0 {
				reservation.retainUntilClose(1)
			}
			if work.native != nil && work.native.execution != nil {
				work.native.execution.options.reservation = reservation
			}
		} else {
			work, _, errs[i] = prepare(i, reservation, unitCache, false)
			if errs[i] != nil {
				return
			}
		}
		clear(work.programInfo)
		work.programInfo = nil
		results[i], errs[i] = executePreparedObservation(ctx, work, snapshot, policy, dispatcher,
			planChanges, stopOnTargetSyntaxErrors)
	}
	if plan.SingleThreaded || len(loads) <= 1 {
		for i := range loads {
			runUnit(i, nil, singleUnitAutofixCache)
		}
	} else {
		runScheduled := func(i int, reservation *programReservation) {
			runUnit(i, reservation, nil)
		}
		maxBuilding := 0
		if prepared == nil {
			maxBuilding = min(maxPrograms, maxConcurrentProgramBuilds)
		}
		admission := newProgramAdmissionWithBuildCap(
			budget,
			maxPrograms,
			maxBuilding,
			memBudget,
		)
		admission.soloExtraMemBudget = soloExtraMemBudget
		admission.heap.limit = memLimit
		admission.runWithTaskPlanAndWork(estimates, weights, thinRoots, maxCheckers, initialWorks, runScheduled)
	}
	result, err := mergeObservationUnits(results, index)
	if err != nil {
		return observationExecution{}, err
	}
	if result.observation.pluginKind == pluginObservationJoined {
		result.observation.pluginOutcome = applyPluginFailure(result.observation.pluginOutcome, policy.PluginFailure)
		result.pluginOutcome = &result.observation.pluginOutcome
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	for _, err := range errs {
		if err != nil {
			return result, err
		}
	}
	transferred = true
	return result, nil
}

func mergeObservationUnits(parts []observationUnitExecution, index int) (observationExecution, error) {
	var combined observationUnitExecution
	if len(parts) == 1 && parts[0].native.lint != nil {
		// Transfer a single binding's native/plugin slices and statistics.
		combined = parts[0]
	} else {
		combined.native.lint = &LintResult{ExecutedRules: make(map[string]struct{})}
		var plugins []EslintPluginDispatchOutcome
		for _, part := range parts {
			combined.programRootIdentities = append(combined.programRootIdentities, part.programRootIdentities...)
			native := part.native
			combined.native.syntacticDiagnostics = append(combined.native.syntacticDiagnostics, native.syntacticDiagnostics...)
			combined.native.diagnostics = append(combined.native.diagnostics, native.diagnostics...)
			combined.native.typeDiagnostics = append(combined.native.typeDiagnostics, native.typeDiagnostics...)
			combined.native.files = append(combined.native.files, native.files...)
			combined.native.hasTargetSyntaxErrors = combined.native.hasTargetSyntaxErrors || native.hasTargetSyntaxErrors
			if native.lint != nil {
				combined.native.lint.LintedFileCount += native.lint.LintedFileCount
				for name := range native.lint.ExecutedRules {
					combined.native.lint.ExecutedRules[name] = struct{}{}
				}
			}
			if part.pluginKind == pluginObservationJoined {
				combined.pluginKind = pluginObservationJoined
				plugins = append(plugins, part.pluginOutcome)
			}
			if len(part.fixTexts) != 0 && combined.fixTexts == nil {
				combined.fixTexts = make(fixTextSnapshot)
			}
			for path, text := range part.fixTexts {
				if _, duplicate := combined.fixTexts[path]; duplicate {
					return observationExecution{}, fmt.Errorf("linter pipeline: duplicate fix target %q", path)
				}
				combined.fixTexts[path] = text
			}
			if part.deferredTask != nil {
				combined.pluginKind = pluginObservationProgressive
				if combined.deferredTask == nil {
					copied := *part.deferredTask
					copied.inputs = slices.Clone(part.deferredTask.inputs)
					copied.types = slices.Clone(part.deferredTask.types)
					copied.targetPathByWire = make(map[string]string, len(part.deferredTask.targetPathByWire))
					for wire, target := range part.deferredTask.targetPathByWire {
						copied.targetPathByWire[wire] = target
					}
					combined.deferredTask = &copied
				} else {
					task := combined.deferredTask
					task.inputs = append(task.inputs, part.deferredTask.inputs...)
					task.types = append(task.types, part.deferredTask.types...)
					for wire, target := range part.deferredTask.targetPathByWire {
						task.targetPathByWire[wire] = target
					}
				}
			}
		}
		combined.pluginOutcome = mergePluginOutcomes(plugins)
	}
	if combined.deferredTask != nil {
		combined.deferredTask.resources = nil
	}
	native := combined.native
	diagnostics := native.diagnostics
	if len(native.syntacticDiagnostics) > 0 {
		diagnostics = append(native.syntacticDiagnostics, diagnostics...)
	}
	// All groups retain load/Program order and their original physical keys.
	// Construct a public result only after syntax/native/type ordering and
	// cross-load type deduplication are complete.
	emitDeduplicatedTypeCheckDiagnostics(native.typeDiagnostics, func(diagnostic rule.RuleDiagnostic) {
		diagnostics = append(diagnostics, diagnostic)
	})
	return observationExecution{
		observation: ObservationResult{
			Index: index,
			Native: NativeObservation{
				Diagnostics: diagnostics, Lint: native.lint, Files: native.files,
				HasTargetSyntaxErrors: native.hasTargetSyntaxErrors,
			},
			ProgramRootIdentities: combined.programRootIdentities,
			pluginKind:            combined.pluginKind,
			pluginOutcome:         combined.pluginOutcome,
		},
		fixTexts:     combined.fixTexts,
		deferredTask: combined.deferredTask,
	}, nil
}
