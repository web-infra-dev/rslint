package linter

import (
	"context"
	"errors"
	"fmt"
	"math"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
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
	native                *nativeObservationWork
	plugin                pluginTask
	lease                 *releaseLease
	reservation           *programReservation
	readFixText           sourceTextReader
	targetSyntaxBlocked   bool
	hasLoadedPrograms     bool
	loadedWeightFiles     int
	loadedASTs            []*ast.SourceFile
	programRootIdentities []string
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
	nativeWork, err := prepareNativeObservation(generation, plan, policy.Demand.Native, lintedFiles, planChanges, policy.ProgramExecution)
	if err != nil {
		return preparedObservation{}, err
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
	hasLoadedPrograms := false
	var loadedASTs []*ast.SourceFile
	if collectWeight {
		var seenASTs map[*ast.SourceFile]struct{}
		if len(generation.Native.Programs) > 1 {
			seenASTs = make(map[*ast.SourceFile]struct{})
		}
		for _, prog := range generation.Native.Programs {
			if prog == nil {
				continue
			}
			hasLoadedPrograms = true
			files := prog.FirstPartySourceFiles()
			if seenASTs == nil {
				loadedASTs = files
				break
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
	prepared := preparedObservation{
		native:                nativeWork,
		plugin:                pluginWork,
		lease:                 lease,
		reservation:           reservation,
		targetSyntaxBlocked:   targetSyntaxBlocked,
		hasLoadedPrograms:     hasLoadedPrograms,
		loadedWeightFiles:     loadedWeightFiles,
		loadedASTs:            loadedASTs,
		programRootIdentities: generation.ProgramRootIdentities,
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
		execution, runErr := executeConcurrentObservation(
			ctx,
			nativeWork,
			pluginWork,
			dispatcher,
			prepared.reservation,
			canDowngradeAfterNative,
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
		if err := ctx.Err(); err != nil {
			return execution, err
		}
		if len(pluginWork.inputs) == 0 {
			execution.pluginKind = pluginObservationNone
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
	retainResultASTs bool,
	execution observationUnitExecution,
) (observationUnitExecution, error) {
	var (
		pluginCh         <-chan EslintPluginDispatchOutcome
		cancelPlugin     context.CancelFunc
		pluginJoined     bool
		retainedFiles    []*ast.SourceFile
		pluginInputCount int
		pluginASTCount   int
	)
	var pluginPanic workerPanic
	// Typed plugin sessions acquire an exclusive checker checkout on the
	// Program's anchor shard and may also read declaration diagnostics.
	// Keep typed plugin dispatch ordered after native lint on this binding
	// so it never contends with native checker shards or non-exclusive emit
	// resolvers; source-only plugins still overlap native work.
	pluginAfterNative := false
	for _, types := range pluginTask.types {
		if len(types.ids) != 0 {
			pluginAfterNative = true
			break
		}
	}
	if len(pluginTask.inputs) > 0 && !pluginAfterNative {
		if reservation != nil && canDowngradeAfterNative {
			// Capture plugin input ASTs before runRaw clears pluginTask.inputs,
			// and append any extra response-owned SourceFiles only when scheduled.
			pluginInputCount = len(pluginTask.inputs)
			extraCap := 0
			if retainResultASTs && nativeWork != nil {
				extraCap = len(nativeWork.files)
			}
			if extraCap == 0 && pluginInputCount == 1 {
				if sf := pluginTask.inputs[0].SourceFile; sf != nil {
					retainedFiles = []*ast.SourceFile{sf}
					pluginASTCount = 1
				}
			} else {
				capHint := max(pluginInputCount, extraCap)
				seen := make(map[*ast.SourceFile]struct{}, capHint)
				retainedFiles = make([]*ast.SourceFile, 0, capHint)
				for i := range pluginTask.inputs {
					if sf := pluginTask.inputs[i].SourceFile; sf != nil {
						if _, dup := seen[sf]; !dup {
							seen[sf] = struct{}{}
							retainedFiles = append(retainedFiles, sf)
						}
					}
				}
				pluginASTCount = len(retainedFiles)
				if extraCap > 0 {
					for i := range nativeWork.files {
						if sf := nativeWork.files[i].SourceFile; sf != nil {
							if _, dup := seen[sf]; !dup {
								seen[sf] = struct{}{}
								retainedFiles = append(retainedFiles, sf)
							}
						}
					}
				}
			}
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
			pluginWeight := estimateProgramMemoryWeight(false, 0, pluginInputCount, 0)
			privatePluginWeight := max(0, pluginWeight-(pluginASTCount+1)/2)
			reservation.downgradeAfterNativeWithRetainedASTs(
				1,
				privatePluginWeight,
				retainedFiles,
			)
		}
		outcome := <-pluginCh
		pluginJoined = true
		execution.pluginKind = pluginObservationJoined
		execution.pluginOutcome = outcome
	} else if pluginAfterNative && nativeErr == nil && ctx.Err() == nil {
		if reservation != nil && canDowngradeAfterNative {
			// Native checker shards and program-wide diagnostics have joined;
			// release the active Program compute slot and excess CPU shards while
			// preserving full reconciled multi-checker memory weight because
			// typeservice.Session retains compiler.Program and its checkerPool
			// until pluginTask.runRaw finishes.
			reservation.downgradeAfterNative(1, math.MaxInt)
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
