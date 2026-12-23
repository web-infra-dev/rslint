package linter

import (
	"context"
	"fmt"
	"runtime"
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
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

func reconcileActiveCheckers(effective int, prepared preparedObservation) int {
	if prepared.actualCheckerCount == 0 && !prepared.lease.hasOwnerRelease() &&
		prepared.observedCheckerCount > 0 && prepared.observedCheckerCount < effective {
		return prepared.observedCheckerCount
	}
	return effective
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
	estimates := make([]int, len(loads))
	weights := make([]int, len(loads))
	thinRoots := make([]bool, len(loads))
	retainedCheckers := make([]int, len(loads))
	checkerFreeCaps := make([]int, len(loads))
	for i, load := range loads {
		thinRoots[i] = load.ThinRoot
		retainedCheckers[i] = max(0, load.CheckerCount)
		if load.CheckerCount > 0 {
			estimates[i] = load.CheckerCount
		} else if len(loads) > 1 && load.TargetCount <= streamedSmallCheckerFreeTargetCap {
			checkerFreeCaps[i] = max(1, streamedSmallCheckerFreeWorkerCount(load.TargetCount, budget))
			// Reserve only the single loading/parsing slot up front so up to
			// min(budget, maxAdmittedPrograms) streamed batches overlap source reads
			// and AST construction; native lint claims any spare worker shards from
			// the remaining CPU budget when execution begins.
			estimates[i] = 1
		} else {
			estimates[i] = max(1, checkerFreeLintWorkerCount(load.TargetCount, budget))
		}
		weights[i] = estimateProgramMemoryWeight(
			load.CheckerCount > 0,
			load.RootFileCount,
			load.TargetCount,
			load.CheckerCount,
		)
	}
	needsScheduling := !plan.SingleThreaded && len(loads) > 1
	var singleUnitAutofixCache *autofixNativeCache
	if len(loads) == 1 {
		singleUnitAutofixCache = autofixCache
	}
	prepare := func(i int, reservation *programReservation, unitCache *autofixNativeCache) (preparedObservation, error) {
		load := loads[i]
		loads[i] = GenerationLoad{}
		collectWeight := needsScheduling && (reservation != nil || stopOnTargetSyntaxErrors)
		prepared, err := prepareObservation(ctx, load.Acquire, snapshot, policy, dispatcher,
			planChanges, stopOnTargetSyntaxErrors, collectWeight, reservation, sourceReads, unitCache)
		if err != nil {
			reservation.finishBuild(0)
			return prepared, err
		}
		if collectWeight {
			effectiveRootFiles := load.RootFileCount
			if prepared.hasLoadedPrograms {
				effectiveRootFiles = prepared.loadedWeightFiles
			}
			effectiveCheckers := max(0, load.CheckerCount)
			if prepared.actualCheckerCount > 0 {
				effectiveCheckers = prepared.actualCheckerCount
			}
			reconciledCheckers := reconcileActiveCheckers(effectiveCheckers, prepared)
			typed := load.CheckerCount > 0 || effectiveCheckers > 0
			if typed {
				prepared.perExtraCheckerWeight = extraCheckerMemoryWeight(max(effectiveRootFiles, load.TargetCount))
			}
			actualWeight := estimateProgramMemoryWeight(
				typed,
				effectiveRootFiles,
				load.TargetCount,
				effectiveCheckers,
			)
			var ownedASTs []*ast.SourceFile
			if typed {
				ownedASTs = prepared.loadedASTs
			}
			prepared.loadedASTs = nil
			if reservation == nil {
				weights[i] = actualWeight
				prepared.loadedASTs = ownedASTs
			} else {
				reservation.finishBuildWithASTsAndCheckers(actualWeight, ownedASTs, reconciledCheckers)
			}
		}
		if prepared.actualCheckerCount > 0 {
			retainedCheckers[i] = prepared.actualCheckerCount
		}
		if prepared.lease.hasOwnerRelease() || planChanges {
			// Owner-leased pools and fix planning hold the configured pool capacity
			// through the last native/plugin borrower. Request-owned immutable loads
			// release unused native shards on ready()/done() and downgrade post-native.
			reservation.retainUntilClose(retainedCheckers[i])
		}
		if prepared.native != nil && prepared.native.execution != nil && checkerFreeCaps[i] > 0 {
			prepared.native.execution.options.checkerFreeWorkers = checkerFreeCaps[i]
		}
		prepared.plugin.resources = resources
		if len(prepared.plugin.inputs) != 0 {
			// Projection and plugin queries remain active after native shards finish.
			reservation.retainUntilClose(1)
		}
		return prepared, nil
	}
	// Syntax-gated operations decide whether any plugin work may run only
	// after every target is prepared. Ordinary observations stream units.
	var prepared []preparedObservation
	if stopOnTargetSyntaxErrors {
		prepared = make([]preparedObservation, len(loads))
		defer func() {
			for _, work := range prepared {
				clear(work.loadedASTs)
				if work.lease != nil {
					work.native.close()
					work.plugin.closeTypes()
					work.lease.close()
				}
			}
		}()
		blocked := false
		for i := range loads {
			prepared[i], err = prepare(i, nil, singleUnitAutofixCache)
			if err != nil {
				return observationExecution{}, err
			}
			blocked = blocked || prepared[i].targetSyntaxBlocked
		}
		if blocked {
			for i := range prepared {
				prepared[i].targetSyntaxBlocked = true
				prepared[i].plugin.closeTypes()
				prepared[i].plugin = pluginTask{}
			}
		}
	}
	runUnit := func(i int, reservation *programReservation, unitCache *autofixNativeCache) {
		var work preparedObservation
		if prepared != nil {
			work = prepared[i]
			prepared[i] = preparedObservation{}
			work.reservation = reservation
			if reservation != nil {
				reservation.finishBuildWithASTsAndCheckers(weights[i], work.loadedASTs, reconcileActiveCheckers(retainedCheckers[i], work))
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
			work, errs[i] = prepare(i, reservation, unitCache)
			if errs[i] != nil {
				return
			}
		}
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
		limits := effectiveSchedulingLimits(budget)
		maxBuilding := 0
		if prepared == nil {
			maxBuilding = min(limits.maxPrograms, maxConcurrentProgramBuilds)
		}
		admission := newProgramAdmissionWithBuildCap(
			budget,
			limits.maxPrograms,
			maxBuilding,
			limits.memBudget,
		)
		admission.maxActiveCheckers = limits.maxActiveCheckers
		admission.runWithThinRootsAndCheckers(estimates, weights, retainedCheckers, thinRoots, runScheduled)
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
