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

// preparedProgramInfo captures immutable per-Program scheduling metadata
// without retaining *program.Program pointers past preparation.
type preparedProgramInfo struct {
	poolID             int
	progIndex          int
	execIndex          int
	graphFiles         int
	hasTypedNative     bool
	canRunElastic      bool
	classifiedElastic  bool
	reclaimable        bool
	typed              bool
	checkerCount       int
	populatedCheckers  int
	hasRetainedChecker bool
	usesTypedPlugin    bool
	sharedAcrossLoads  bool
}

// preparedObservation is the ownership handoff between whole-generation
// validation and execution. Only actual fix planning retains a source reader;
// the executor retains neither the producer Generation nor its LintPlan.
type preparedObservation struct {
	native                  *nativeObservationWork
	plugin                  pluginTask
	lease                   *releaseLease
	reservation             *programReservation
	readFixText             sourceTextReader
	loadMeta                GenerationLoad
	targetSyntaxBlocked     bool
	hasLoadedPrograms       bool
	loadedWeightFiles       int
	loadedCheckerGraphFiles int
	perExtraCheckerWeight   int
	distinctPoolCount       int
	nonShrinkablePools      []bool
	zeroExecPoolExtraWeight []int
	programInfo             []preparedProgramInfo
	loadedASTs              []*ast.SourceFile
	programRootIdentities   []string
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
	collectProgs bool,
	reservation *programReservation,
	sourceReads pluginSourceReadSlots,
	autofixCache *autofixNativeCache,
) (preparedObservation, []*program.Program, error) {
	if err := ctx.Err(); err != nil {
		return preparedObservation{}, nil, err
	}
	generation, release, err := acquire(ctx)
	if err != nil {
		return preparedObservation{}, nil, &GenerationLoadError{Err: err}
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
		return preparedObservation{}, nil, err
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
			return preparedObservation{}, nil, fmt.Errorf("linter pipeline: prepare lint plan: %w", err)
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
		return preparedObservation{}, nil, err
	}
	detachedPlugin := policy.Plugin != PluginConcurrentJoined
	targetSyntaxBlocked := stopOnTargetSyntaxErrors && plan != nil && plan.HasSyntacticDiagnostics()
	if !targetSyntaxBlocked {
		pluginWork, err = materializePluginTask(ctx, plan, generation, snapshot, policy, detachedPlugin, planChanges, sourceReads)
		if err != nil {
			return preparedObservation{}, nil, err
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
		return preparedObservation{}, nil, errors.New("linter pipeline: joined plugin work requires a dispatcher")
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
		return preparedObservation{}, nil, err
	}
	nativeWork.execution.options.reservation = reservation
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
	loadedCheckerGraphFiles := 0
	hasLoadedPrograms := false
	var loadedASTs []*ast.SourceFile
	if collectWeight {
		var seenASTs map[*ast.SourceFile]struct{}
		var graphFilesByPool map[program.CheckerPoolID]int
		var seenProgs map[*program.Program]struct{}
		if len(generation.Native.Programs) > 1 {
			seenASTs = make(map[*ast.SourceFile]struct{})
			graphFilesByPool = make(map[program.CheckerPoolID]int, len(generation.Native.Programs))
			seenProgs = make(map[*program.Program]struct{}, len(generation.Native.Programs))
		}
		for _, prog := range generation.Native.Programs {
			if prog == nil {
				continue
			}
			hasLoadedPrograms = true
			if prog.HasReclaimableCheckerPool() || prog.CanProvideProgramDiagnostics() {
				w := loadedProgramWeightFiles(prog)
				if graphFilesByPool == nil {
					loadedCheckerGraphFiles += w
				} else {
					poolKey := prog.CheckerPoolIdentity()
					if prev := graphFilesByPool[poolKey]; w > prev {
						loadedCheckerGraphFiles += w - prev
						graphFilesByPool[poolKey] = w
					}
				}
			}
			if seenProgs != nil {
				if _, dup := seenProgs[prog]; dup {
					continue
				}
				seenProgs[prog] = struct{}{}
			}
			files := prog.FirstPartySourceFiles()
			if seenASTs == nil {
				loadedASTs = files
				continue
			}
			for _, sf := range files {
				if _, dup := seenASTs[sf]; !dup {
					seenASTs[sf] = struct{}{}
					loadedASTs = append(loadedASTs, sf)
				}
			}
		}
		loadedWeightFiles = len(loadedASTs)
	}
	var typedPluginPools map[program.CheckerPoolID]struct{}
	if pluginWork.usesTypeCheckers() && plan != nil && len(pluginWork.inputs) > 0 {
		cursor := 0
		for _, p := range plan.programs {
			for _, file := range p.files {
				if file.rules == nil || len(file.rules.plugins) == 0 {
					continue
				}
				if cursor >= len(pluginWork.inputs) {
					break
				}
				input := &pluginWork.inputs[cursor]
				cursor++
				if input.TypeServices != nil && !input.TypeServices.SyntaxOnly {
					if typedPluginPools == nil {
						typedPluginPools = make(map[program.CheckerPoolID]struct{}, 1)
					}
					typedPluginPools[p.program.CheckerPoolIdentity()] = struct{}{}
				}
			}
		}
	}
	var execIndexByPlan []int
	if nativeWork != nil && nativeWork.execution != nil {
		execIndexByPlan = nativeWork.execution.execIndexByPlan
		nativeWork.execution.execIndexByPlan = nil
	}
	var programInfo []preparedProgramInfo
	var loadedProgs []*program.Program
	if len(generation.Native.Programs) > 0 {
		programInfo = make([]preparedProgramInfo, 0, len(generation.Native.Programs))
		if collectProgs {
			loadedProgs = make([]*program.Program, 0, len(generation.Native.Programs))
		}
	}
	var poolIDByKey map[program.CheckerPoolID]int
	if len(generation.Native.Programs) > 1 {
		poolIDByKey = make(map[program.CheckerPoolID]int, len(generation.Native.Programs))
	}
	nextPoolID := 0
	for progIdx, prog := range generation.Native.Programs {
		if prog == nil {
			continue
		}
		poolKey := prog.CheckerPoolIdentity()
		poolID := nextPoolID
		if poolIDByKey != nil {
			if existing, ok := poolIDByKey[poolKey]; ok {
				poolID = existing
			} else {
				poolIDByKey[poolKey] = poolID
				nextPoolID++
			}
		} else {
			nextPoolID++
		}
		execIdx := -1
		if progIdx < len(execIndexByPlan) {
			execIdx = execIndexByPlan[progIdx]
		}
		hasTypedNative := false
		if plan != nil && progIdx < len(plan.programs) {
			for _, f := range plan.programs[progIdx].files {
				if f.hasTypeChecker && f.rules != nil && len(f.rules.native) > 0 {
					hasTypedNative = true
					break
				}
			}
		}
		reclaimable := prog.HasReclaimableCheckerPool()
		typed := reclaimable || prog.CanProvideProgramDiagnostics()
		checkerCount := 0
		graphFiles := 0
		if typed {
			checkerCount = max(1, prog.ConfiguredCheckerCount())
			if len(generation.Native.Programs) > 1 {
				graphFiles = loadedProgramWeightFiles(prog)
			}
		} else if len(generation.Native.Programs) > 1 {
			graphFiles = len(prog.FirstPartySourceFiles())
		}
		_, usesTypedPlugin := typedPluginPools[poolKey]
		programInfo = append(programInfo, preparedProgramInfo{
			poolID:             poolID,
			progIndex:          progIdx,
			execIndex:          execIdx,
			graphFiles:         graphFiles,
			hasTypedNative:     hasTypedNative,
			canRunElastic:      prog.CanRunElasticNativeLint(),
			reclaimable:        reclaimable,
			typed:              typed,
			checkerCount:       checkerCount,
			populatedCheckers:  prog.PopulatedCheckerCount(),
			hasRetainedChecker: prog.HasRetainedPrimaryChecker(),
			usesTypedPlugin:    usesTypedPlugin,
		})
		if collectProgs {
			loadedProgs = append(loadedProgs, prog)
		}
	}
	prepared := preparedObservation{
		native:                  nativeWork,
		plugin:                  pluginWork,
		lease:                   lease,
		reservation:             reservation,
		targetSyntaxBlocked:     targetSyntaxBlocked,
		hasLoadedPrograms:       hasLoadedPrograms,
		loadedWeightFiles:       loadedWeightFiles,
		loadedCheckerGraphFiles: loadedCheckerGraphFiles,
		programInfo:             programInfo,
		loadedASTs:              loadedASTs,
		programRootIdentities:   generation.ProgramRootIdentities,
	}
	if planChanges {
		prepared.readFixText = generation.Target.ReadText
	}
	transferred = true
	return prepared, loadedProgs, nil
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
	if !targetSyntaxBlocked && ctx.Err() == nil && len(pluginWork.types) > 0 {
		if staticExtra, extraByPool := pluginWork.ensureElasticPools(prepared.distinctPoolCount); staticExtra > 0 {
			if prepared.reservation != nil && prepared.perExtraCheckerWeight > 0 {
				extraMem := staticExtra * prepared.perExtraCheckerWeight
				shrinkable := 0
				if (policy.Plugin == PluginConcurrentJoined && !planChanges && !lease.hasOwnerRelease()) ||
					(policy.Plugin == pluginProgressiveAfterNative && !lease.hasOwnerRelease()) {
					if len(prepared.nonShrinkablePools) == 0 {
						shrinkable = extraMem
					} else {
						for poolID, extra := range extraByPool {
							if extra > 0 && (poolID >= len(prepared.nonShrinkablePools) || !prepared.nonShrinkablePools[poolID]) {
								shrinkable += extra * prepared.perExtraCheckerWeight
							}
						}
					}
				}
				restoreShards, fallbackErr := prepared.reservation.acquireGroupedStaticFallback(ctx, extraMem, shrinkable, 1)
				if fallbackErr != nil {
					return execution, fallbackErr
				}
				defer restoreShards()
				if nativeWork != nil && nativeWork.execution != nil && len(extraByPool) > 0 {
					preChargedPools := make([]bool, len(extraByPool))
					for poolID, extra := range extraByPool {
						preChargedPools[poolID] = extra > 0
					}
					nativeWork.execution.preChargedFallbackPools = preChargedPools
				}
			} else if prepared.reservation == nil && nativeWork != nil && nativeWork.execution != nil {
				for poolID, extra := range extraByPool {
					if extra > 0 && poolID < len(prepared.zeroExecPoolExtraWeight) && prepared.zeroExecPoolExtraWeight[poolID] > 0 {
						nativeWork.execution.pinnedResidentMem += extra * prepared.zeroExecPoolExtraWeight[poolID]
					}
				}
			}
		}
	}
	pinResponseASTsIfRetained := func(files []LintedFile) {
		if !policy.Demand.SourceFiles || prepared.reservation == nil || len(files) == 0 {
			return
		}
		if responseASTs := collectUniqueLintedSourceFiles(files); len(responseASTs) > 0 {
			prepared.reservation.pinResponseASTsOnClose(responseASTs)
		}
	}
	switch policy.Plugin {
	case PluginConcurrentJoined:
		canDowngradeAfterNative := !planChanges && !lease.hasOwnerRelease()
		execution, runErr := executeConcurrentObservation(
			ctx,
			nativeWork,
			pluginWork,
			dispatcher,
			prepared.reservation,
			canDowngradeAfterNative,
			prepared.perExtraCheckerWeight,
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
		if runErr == nil && ctx.Err() == nil {
			pinResponseASTsIfRetained(execution.native.files)
		}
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
			if ctx.Err() == nil {
				pinResponseASTsIfRetained(execution.native.files)
			}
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
		if err := ctx.Err(); err != nil {
			return execution, err
		}
		if len(pluginWork.inputs) == 0 {
			execution.pluginKind = pluginObservationNone
			pinResponseASTsIfRetained(execution.native.files)
			return execution, nil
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
		pinResponseASTsIfRetained(execution.native.files)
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
			pinResponseASTsIfRetained(execution.native.files)
			return execution, nil
		}
		if len(pluginWork.inputs) == 0 {
			pluginWork.closeTypes()
			lease.close()
			execution.pluginKind = pluginObservationNone
			pinResponseASTsIfRetained(execution.native.files)
			return execution, nil
		}
		if pluginWork.usesTypeCheckers() {
			reclaimedCheckers := 0
			if !lease.hasOwnerRelease() {
				reclaimedCheckers = pluginWork.shrinkCheckersAfterNative()
			}
			if prepared.reservation != nil {
				prepared.reservation.pinDeferredTypedOnClose(reclaimedCheckers * prepared.perExtraCheckerWeight)
			}
		}
		lease.close()
		pinResponseASTsIfRetained(execution.native.files)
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
	perExtraCheckerWeight int,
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
	if pluginCh != nil {
		if nativeErr == nil && reservation != nil && canDowngradeAfterNative {
			var responseASTs []*ast.SourceFile
			if retainResultASTs && len(execution.native.files) > 0 {
				responseASTs = collectUniqueLintedSourceFiles(execution.native.files)
			}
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
		if canDowngradeAfterNative {
			// Native checker shards and program-wide diagnostics have joined;
			// shrink reclaimable one-shot pools to the single typeservice anchor
			// checker so non-anchor checkers are garbage-collected before Node IPC,
			// deducting only the weight of checkers actually released while keeping
			// shared Program ASTs and sibling syntax caches accurately accounted.
			reclaimedCheckers := pluginTask.shrinkCheckersAfterNative()
			if reservation != nil {
				reservation.downgradeTypedAfterNative(1, reclaimedCheckers*perExtraCheckerWeight)
			}
		}
		execution.pluginKind = pluginObservationJoined
		execution.pluginOutcome = pluginTask.runRaw(ctx, dispatcher)
	} else {
		execution.pluginKind = pluginObservationNone
	}
	if cancelPlugin != nil {
		cancelPlugin()
	}
	pluginPanic.rethrow()
	return execution, joinContextError(nativeErr, ctx)
}

func collectUniqueLintedSourceFiles(files []LintedFile) []*ast.SourceFile {
	if len(files) == 0 {
		return nil
	}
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
