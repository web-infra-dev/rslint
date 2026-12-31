package linter

import (
	"context"
	"errors"
	"fmt"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
)

// observationExecution is the pipeline-private result of one immutable source
// generation observation.
type observationExecution struct {
	observation   ObservationResult
	fixTexts      fixTextSnapshot
	pluginOutcome *EslintPluginDispatchOutcome
	deferredTask  *pluginTask
}

// observationUnitExecution owns one load's private output. Only the merge
// boundary can assemble its diagnostic groups into an ObservationResult.
type observationUnitExecution struct {
	native                nativeObservationUnit
	pluginKind            pluginObservationKind
	pluginOutcome         EslintPluginDispatchOutcome
	fixTexts              fixTextSnapshot
	deferredTask          *pluginTask
	programRootIdentities []string
}

// preparedObservation is the ownership handoff between whole-generation
// validation and execution. Only actual fix planning retains a source reader;
// the executor retains neither the producer Generation nor its LintPlan.
type preparedObservation struct {
	native                     *nativeObservationWork
	plugin                     pluginTask
	lease                      *releaseLease
	reservation                *programReservation
	readFixText                sourceTextReader
	targetSyntaxBlocked        bool
	hasLoadedPrograms          bool
	loadedWeightFiles          int
	actualCheckerCount         int
	perExtraCheckerWeight      int
	typedPluginCheckerBytes    uint64
	typedPluginPerCheckerBytes uint64
	loadedASTs                 []*ast.SourceFile
	programRootIdentities      []string
}

func prepareObservation(
	ctx context.Context,
	acquire func(context.Context) (Generation, ReleaseFunc, error),
	snapshot SourceSnapshot,
	policy ObservationPolicy,
	dispatcher EslintPluginDispatcher,
	planChanges bool,
	stopOnTargetSyntaxErrors bool,
	collectWeight bool,
	reservation *programReservation,
	sourceReads pluginSourceReadSlots,
	autofixCache *autofixNativeCache,
) (preparedObservation, error) {
	if err := ctx.Err(); err != nil {
		return preparedObservation{}, err
	}
	generation, release, err := acquire(ctx)
	if err != nil {
		return preparedObservation{}, &GenerationLoadError{Err: err}
	}
	lease := &releaseLease{release: release, hasOwner: release != nil}
	if generation.Plugin != nil && policy.Plugin == pluginProgressiveAfterNative {
		lease.releaseOnOwner = generation.Plugin.ReleaseOnOwner
	}
	pluginWork := pluginTask{failure: policy.PluginFailure}
	transferred := false
	defer func() {
		if !transferred {
			pluginWork.closeTypes()
			lease.close()
		}
	}()
	if err := ctx.Err(); err != nil {
		return preparedObservation{}, err
	}

	var plan *LintPlan
	if generation.Native.RulesForFile != nil {
		plan, err = PrepareLintPlanContext(ctx, PrepareLintPlanOptions{
			Programs:                 generation.Native.Programs,
			TargetsByProgram:         generation.Native.TargetsByProgram,
			SingleThreaded:           generation.Native.SingleThreaded,
			GetRulesForFile:          generation.Native.RulesForFile,
			collectSkippedErrorRules: policy.Demand.IncompleteRuleResults,
		})
		if err != nil {
			return preparedObservation{}, fmt.Errorf("linter pipeline: prepare lint plan: %w", err)
		}
	}
	lintedFiles, err := projectGenerationTargets(
		ctx,
		generation,
		plan,
		snapshot,
		policy.Demand,
	)
	if err != nil {
		return preparedObservation{}, err
	}
	detachedPlugin := policy.Plugin != PluginConcurrentJoined
	targetSyntaxBlocked := stopOnTargetSyntaxErrors && plan != nil && plan.HasSyntacticDiagnostics()
	if !targetSyntaxBlocked {
		pluginWork, err = materializePluginTask(ctx, plan, generation, snapshot, policy, detachedPlugin, planChanges, sourceReads)
		if err != nil {
			return preparedObservation{}, err
		}
	}
	if detachedPlugin {
		for _, types := range pluginWork.types {
			// File-scoped syntax reads own their frozen source pointers.
			if len(types.ids) != 0 {
				types.release = lease.retain()
			}
		}
	}
	if len(pluginWork.inputs) > 0 && policy.Plugin != pluginProgressiveAfterNative && dispatcher == nil {
		return preparedObservation{}, errors.New("linter pipeline: joined plugin work requires a dispatcher")
	}
	// Typed plugins query the checker after the native pass. Replaying
	// diagnostics would leave the new checker in a different state for them.
	if autofixCache != nil && pluginWork.usesTypeCheckers() {
		autofixCache = nil
	}
	nativeWork, err := prepareNativeObservation(
		generation,
		plan,
		policy.Demand.Native,
		lintedFiles,
		planChanges,
		policy.ProgramExecution,
		autofixCache,
	)
	if err != nil {
		return preparedObservation{}, err
	}
	nativeWork.execution.options.reservation = reservation
	nativeWork.execution.retainProgramsForPlugins = pluginWork.usesTypeCheckers()
	for index := range pluginWork.inputs {
		input := &pluginWork.inputs[index]
		if input.SourceFile != nil {
			input.DiagnosticSource = input.SourceFile
			if !planChanges {
				input.DiagnosticSource = diagnosticTextSource(input.SourceFile)
			}
		}
	}
	loadedWeightFiles := 0
	hasLoadedPrograms := false
	var loadedASTs []*ast.SourceFile
	if collectWeight {
		hasLoadedPrograms, loadedWeightFiles, loadedASTs = collectProgramWeightASTs(generation.Native.Programs)
	}
	// On observations without an owner lease or post-native typed plugin
	// dependency (including --fix and --fix --type-check rounds, where each
	// round constructs fresh Programs and completes any Phase-1 type-checking
	// before Phase-2 native lint), allow reclaimable checker pools to release
	// each completed checker shard immediately once its final file finishes
	// linting. Pools constructed with allowShrink == false remain no-ops, and
	// duplicate Program pointers in the same generation stay un-reclaimed
	// until close so sibling tasks never contend.
	if !lease.hasOwnerRelease() && !pluginWork.usesTypeCheckers() &&
		policy.Plugin != pluginProgressiveAfterNative {
		switch len(generation.Native.Programs) {
		case 0:
		case 1:
			if prog := generation.Native.Programs[0]; prog != nil {
				prog.EnableNativeShardReclamation()
			}
		default:
			counts := make(map[*program.Program]int, len(generation.Native.Programs))
			for _, prog := range generation.Native.Programs {
				if prog != nil {
					counts[prog]++
				}
			}
			for prog, n := range counts {
				if n == 1 {
					prog.EnableNativeShardReclamation()
				}
			}
		}
	}
	actualCheckerCount := 0
	allReclaimable := false
	for _, prog := range generation.Native.Programs {
		if prog == nil {
			continue
		}
		if !prog.HasReclaimableCheckerPool() {
			allReclaimable = false
			actualCheckerCount = 0
			break
		}
		allReclaimable = true
		actualCheckerCount += prog.ConfiguredCheckerCount()
	}
	if !allReclaimable {
		actualCheckerCount = 0
	}
	var typedPluginCheckerBytes uint64
	var typedPluginPerCheckerBytes uint64
	if pluginWork.usesTypeCheckers() {
		var seen map[*program.Program]struct{}
		if len(generation.Native.Programs) > 1 {
			seen = make(map[*program.Program]struct{}, len(generation.Native.Programs))
		}
		uniqueTypedCount := 0
		for _, prog := range generation.Native.Programs {
			if prog == nil {
				continue
			}
			if seen != nil {
				if _, dup := seen[prog]; dup {
					continue
				}
				seen[prog] = struct{}{}
			}
			if perChecker, _ := program.EstimatedCheckerMemoryBytes(prog); perChecker > 0 {
				typedPluginCheckerBytes += perChecker
				uniqueTypedCount++
				if uniqueTypedCount == 1 {
					typedPluginPerCheckerBytes = perChecker
				} else {
					typedPluginPerCheckerBytes = 0
				}
			}
		}
	}
	prepared := preparedObservation{
		native:                     nativeWork,
		plugin:                     pluginWork,
		lease:                      lease,
		reservation:                reservation,
		targetSyntaxBlocked:        targetSyntaxBlocked,
		hasLoadedPrograms:          hasLoadedPrograms,
		loadedWeightFiles:          loadedWeightFiles,
		actualCheckerCount:         actualCheckerCount,
		typedPluginCheckerBytes:    typedPluginCheckerBytes,
		typedPluginPerCheckerBytes: typedPluginPerCheckerBytes,
		loadedASTs:                 loadedASTs,
		programRootIdentities:      generation.ProgramRootIdentities,
	}
	if planChanges {
		prepared.readFixText = generation.Target.ReadText
	}
	transferred = true
	return prepared, nil
}

func executePreparedObservation(
	ctx context.Context,
	prepared preparedObservation,
	snapshot SourceSnapshot,
	policy ObservationPolicy,
	dispatcher EslintPluginDispatcher,
	planChanges bool,
	stopOnTargetSyntaxErrors bool,
) (observationUnitExecution, error) {
	var err error
	lease := prepared.lease
	defer lease.close()
	nativeWork := prepared.native
	defer nativeWork.close()
	if nativeWork != nil && nativeWork.execution != nil {
		nativeWork.execution.ctx = ctx
	}
	pluginWork := prepared.plugin
	typesTransferred := false
	defer func() {
		if !typesTransferred {
			pluginWork.closeTypes()
		}
	}()
	prepared.plugin = pluginTask{}
	targetSyntaxBlocked := prepared.targetSyntaxBlocked
	execution := observationUnitExecution{
		programRootIdentities: prepared.programRootIdentities,
	}
	switch policy.Plugin {
	case PluginConcurrentJoined:
		canDowngradeAfterNative := !planChanges && !lease.hasOwnerRelease()
		canShrinkTypedCheckers := !lease.hasOwnerRelease()
		execution, runErr := executeConcurrentObservation(
			ctx,
			nativeWork,
			pluginWork,
			dispatcher,
			prepared.reservation,
			canDowngradeAfterNative,
			canShrinkTypedCheckers,
			prepared.perExtraCheckerWeight,
			prepared.typedPluginCheckerBytes,
			prepared.typedPluginPerCheckerBytes,
			policy.Demand.SourceFiles,
			execution,
		)
		if runErr == nil && planChanges && !targetSyntaxBlocked {
			diagnostics := execution.fixableDiagnostics(policy.PluginFailure)
			execution.fixTexts, runErr = freezeFixTextsForDiagnostics(
				ctx,
				prepared.readFixText,
				snapshot,
				diagnostics,
			)
		}
		execution.detachDiagnosticSources()
		pluginWork.closeTypes()
		lease.close()
		return execution, joinContextError(runErr, ctx)
	case PluginAfterNativeJoined:
		native, nativeErr := runNativeObservation(ctx, nativeWork)
		execution.native = native
		if nativeErr != nil {
			execution.detachDiagnosticSources()
			pluginWork.closeTypes()
			lease.close()
			return execution, nativeErr
		}
		if stopOnTargetSyntaxErrors && native.hasTargetSyntaxErrors {
			pluginWork.fixCandidates = nil
			execution.detachDiagnosticSources()
			pluginWork.closeTypes()
			lease.close()
			execution.pluginKind = pluginObservationNone
			return execution, ctx.Err()
		}
		if planChanges {
			candidateSources, sourceErr := fixSourcesFromDiagnostics(native.diagnostics)
			if sourceErr != nil {
				return execution, sourceErr
			}
			if pluginWork.collectFixes {
				for _, candidate := range pluginWork.fixCandidates {
					if candidate.path == "" {
						return execution, errors.New("linter pipeline: plugin fix target path must not be empty")
					}
					if previous, duplicate := candidateSources[candidate.path]; duplicate && previous != candidate.source {
						return execution, fmt.Errorf("linter pipeline: duplicate fix target %q", candidate.path)
					}
					candidateSources[candidate.path] = candidate.source
				}
			}
			execution.fixTexts, err = freezeFixTexts(ctx, prepared.readFixText, snapshot, candidateSources)
			if err != nil {
				return execution, err
			}
		}
		pluginWork.fixCandidates = nil
		prepared.readFixText = nil
		execution.detachDiagnosticSources()
		// Detached plugin inputs and frozen fix text no longer reference generation
		// state, so watcher/Program resources are released before a reverse request
		// can block.
		lease.close()
		if !pluginWork.usesTypeCheckers() {
			prepared.reservation.releaseAllCheckerMemory()
		}
		if err := ctx.Err(); err != nil {
			return execution, err
		}
		if len(pluginWork.inputs) == 0 {
			execution.pluginKind = pluginObservationNone
			return execution, nil
		}
		if pluginWork.usesTypeCheckers() && prepared.reservation != nil && prepared.typedPluginCheckerBytes > 0 {
			if err := prepared.reservation.acquireCheckerMemory(ctx, prepared.typedPluginCheckerBytes, prepared.typedPluginPerCheckerBytes); err != nil {
				return execution, joinContextError(err, ctx)
			}
		}
		outcome := pluginWork.runRaw(ctx, dispatcher)
		execution.pluginKind = pluginObservationJoined
		execution.pluginOutcome = outcome
		if err := ctx.Err(); err != nil {
			return execution, err
		}
		if planChanges {
			diagnostics := execution.fixableDiagnostics(policy.PluginFailure)
			execution.fixTexts, err = retainFixTextsForDiagnostics(
				execution.fixTexts,
				diagnostics,
			)
			if err != nil {
				return execution, err
			}
		}
		return execution, nil
	case pluginProgressiveAfterNative:
		native, nativeErr := runNativeObservation(ctx, nativeWork)
		execution.native = native
		execution.detachDiagnosticSources()
		if nativeErr != nil {
			pluginWork.closeTypes()
			lease.close()
			return execution, nativeErr
		}
		if err := ctx.Err(); err != nil {
			pluginWork.closeTypes()
			lease.close()
			return execution, err
		}
		if stopOnTargetSyntaxErrors && native.hasTargetSyntaxErrors {
			pluginWork.closeTypes()
			lease.close()
			execution.pluginKind = pluginObservationNone
			return execution, nil
		}
		if len(pluginWork.inputs) == 0 {
			pluginWork.closeTypes()
			lease.close()
			execution.pluginKind = pluginObservationNone
			return execution, nil
		}
		lease.close()
		if !pluginWork.usesTypeCheckers() {
			prepared.reservation.releaseAllCheckerMemory()
		}
		execution.pluginKind = pluginObservationProgressive
		typesTransferred = true
		execution.deferredTask = &pluginWork
		return execution, nil
	default:
		return execution, errors.New("linter pipeline: plugin execution policy is invalid")
	}
}

func executeConcurrentObservation(
	ctx context.Context,
	nativeWork *nativeObservationWork,
	pluginTask pluginTask,
	dispatcher EslintPluginDispatcher,
	reservation *programReservation,
	canDowngradeAfterNative bool,
	canShrinkTypedCheckers bool,
	perExtraCheckerWeight int,
	typedPluginCheckerBytes uint64,
	typedPluginPerCheckerBytes uint64,
	retainResultASTs bool,
	execution observationUnitExecution,
) (observationUnitExecution, error) {
	var (
		pluginCh     <-chan EslintPluginDispatchOutcome
		cancelPlugin context.CancelFunc
		pluginJoined bool
	)
	var pluginPanic workerPanic
	// Typed plugin sessions acquire an exclusive checker checkout on the
	// Program's anchor shard and may also read declaration diagnostics.
	// Keep typed plugin dispatch ordered after native lint on this binding
	// so it never contends with native checker shards or non-exclusive emit
	// resolvers; source-only plugins still overlap native work.
	pluginAfterNative := pluginTask.usesTypeCheckers()
	if len(pluginTask.inputs) > 0 && reservation != nil {
		for _, lease := range pluginTask.types {
			lease.setSyntaxSessionHooks(
				reservation.recordSyntaxSessionParse,
				reservation.releaseSyntaxSession,
			)
		}
	}
	if len(pluginTask.inputs) > 0 && !pluginAfterNative {
		if reservation != nil && canDowngradeAfterNative {
			reservation.beginPluginInputs(pluginTask.inputs)
			pluginTask.onSourcesReleased = reservation.releasePluginInputASTs
		}
		pluginCtx, cancel := context.WithCancel(ctx)
		cancelPlugin = cancel
		ch := make(chan EslintPluginDispatchOutcome, 1)
		pluginCh = ch
		go func() {
			var outcome EslintPluginDispatchOutcome
			defer func() { ch <- outcome }()
			pluginPanic.run(func() { outcome = pluginTask.runRaw(pluginCtx, dispatcher) })
		}()
	}
	// This defer runs before executeObservation's lease defer, so panic,
	// cancellation, and native errors cancel and join plugin work before release.
	defer func() {
		if cancelPlugin != nil {
			cancelPlugin()
		}
		if pluginCh != nil && !pluginJoined {
			<-pluginCh
		}
	}()

	native, nativeErr := runNativeObservation(ctx, nativeWork)
	nativeWork.close()
	execution.native = native
	if nativeErr != nil && cancelPlugin != nil {
		cancelPlugin()
	}
	var responseASTs []*ast.SourceFile
	if retainResultASTs && reservation != nil && nativeErr == nil && len(execution.native.files) > 0 {
		responseASTs = collectUniqueLintedSourceFiles(execution.native.files)
	}
	registeredResponseASTs := false
	if pluginCh != nil {
		if nativeErr == nil && reservation != nil && canDowngradeAfterNative {
			registeredResponseASTs = len(responseASTs) > 0
			// Keep the active plugin floor for outstanding IPC requests and the live
			// syntax session until plugin dispatch finishes, independently of how
			// many original input ASTs have already been projected and released.
			reservation.downgradeAfterNativeWithRetainedASTs(
				1,
				untypedProgramMinWeight,
				responseASTs,
			)
		}
		outcome := <-pluginCh
		pluginJoined = true
		execution.pluginKind = pluginObservationJoined
		execution.pluginOutcome = outcome
	} else if pluginAfterNative && nativeErr == nil && ctx.Err() == nil {
		if canShrinkTypedCheckers {
			// Native checker shards and program-wide diagnostics have joined;
			// shrink reclaimable pools to the single typeservice anchor
			// checker so non-anchor checkers are garbage-collected before Node IPC,
			// deducting only the weight of checkers actually released while keeping
			// shared Program ASTs and sibling syntax caches accurately accounted.
			reclaimedCheckers := pluginTask.shrinkCheckersAfterNative()
			if reservation != nil {
				minRetainedCheckerBytes := uint64(0)
				if reclaimedCheckers > 0 {
					minRetainedCheckerBytes = typedPluginCheckerBytes
				}
				if canDowngradeAfterNative {
					reservation.downgradeTypedAfterNativeWithReclaimed(
						1,
						reclaimedCheckers*perExtraCheckerWeight,
						reclaimedCheckers,
						minRetainedCheckerBytes,
					)
				} else if reclaimedCheckers > 0 {
					reservation.releaseReclaimedCheckersRetaining(reclaimedCheckers, minRetainedCheckerBytes)
				}
			}
		}
		if reservation != nil && typedPluginCheckerBytes > 0 {
			if err := reservation.acquireCheckerMemory(ctx, typedPluginCheckerBytes, typedPluginPerCheckerBytes); err != nil {
				return execution, joinContextError(err, ctx)
			}
		}
		execution.pluginKind = pluginObservationJoined
		execution.pluginOutcome = pluginTask.runRaw(ctx, dispatcher)
	} else {
		execution.pluginKind = pluginObservationNone
	}
	if len(responseASTs) > 0 && !registeredResponseASTs && ctx.Err() == nil {
		reservation.retainResponseASTs(responseASTs)
	}
	if cancelPlugin != nil {
		cancelPlugin()
	}
	pluginPanic.rethrow()
	return execution, joinContextError(nativeErr, ctx)
}

func collectUniqueLintedSourceFiles(files []LintedFile) []*ast.SourceFile {
	if len(files) == 1 {
		if sf := files[0].SourceFile; sf != nil {
			return []*ast.SourceFile{sf}
		}
		return nil
	}
	seen := make(map[*ast.SourceFile]struct{}, len(files))
	out := make([]*ast.SourceFile, 0, len(files))
	for i := range files {
		if sf := files[i].SourceFile; sf != nil {
			if _, dup := seen[sf]; !dup {
				seen[sf] = struct{}{}
				out = append(out, sf)
			}
		}
	}
	return out
}

func joinContextError(err error, ctx context.Context) error {
	contextErr := ctx.Err()
	if contextErr == nil || errors.Is(err, contextErr) {
		return err
	}
	return errors.Join(err, contextErr)
}

// Fix validation needs only native/plugin reports that carry edits, not the
// unit's still-unmerged syntax/type groups or a complete observation result.
func (execution observationUnitExecution) fixableDiagnostics(failure PluginFailurePolicy) []rule.RuleDiagnostic {
	plugin := applyPluginFailure(execution.pluginOutcome, failure)
	var diagnostics []rule.RuleDiagnostic
	for _, group := range [][]rule.RuleDiagnostic{execution.native.diagnostics, plugin.Diagnostics} {
		for _, diagnostic := range group {
			if len(diagnostic.Fixes()) > 0 {
				diagnostics = append(diagnostics, diagnostic)
			}
		}
	}
	return diagnostics
}

// detachDiagnosticSources ends diagnostic ownership of compiler ASTs before
// releasing a unit's lease. Reuse one text projection per source object;
// distinct generations can share a path.
func (execution *observationUnitExecution) detachDiagnosticSources() {
	for _, diagnostics := range [][]rule.RuleDiagnostic{
		execution.native.syntacticDiagnostics, execution.native.diagnostics, execution.pluginOutcome.Diagnostics,
	} {
		for index := range diagnostics {
			diagnostic := &diagnostics[index]
			diagnostic.SourceFile = diagnosticTextSource(diagnostic.SourceFile)
		}
	}
	for _, diagnostics := range execution.native.typeDiagnostics {
		for index := range diagnostics {
			diagnostic := &diagnostics[index].ruleDiagnostic
			diagnostic.SourceFile = diagnosticTextSource(diagnostic.SourceFile)
		}
	}
}
