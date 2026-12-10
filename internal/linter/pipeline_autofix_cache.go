package linter

import (
	"slices"
	"weak"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
)

// autofixNativeCache carries immutable, AST-detached native rule and type-check
// observations from round r-1 into round r within one RunPipeline autofix call.
//
// Invariants:
//   - Only active on multi-target (or multi-typecheck-Program) single-unit
//     autofix generations with Timing == nil and identical (cwd, typeCheck,
//     demand). Single-target autofix (such as editor Fix All) short-circuits
//     with zero allocations.
//   - Object identity uses weak.Pointer[ast.SourceFile] so this cache retains
//     zero *ast.SourceFile or *program.Program objects across rounds and is
//     immune to pointer-reuse (ABA) hazards.
//   - Tier 1 (Untouched Program): replays native diagnostics, executedRules,
//     and NoEmitDiagnostics only when the Program's entire SourceFiles() slice,
//     CompilerOptions.Equals, loader metadata provenance, compiler/parser
//     ResolutionSnapshot (module, type-directive, package-scope, redirect, and
//     config/program resolution diagnostics), working directory, checker
//     capability, target list, rule-set identities, SourceFileMetadata,
//     projected target paths, and any observed BOM flags are 100% unchanged,
//     disjoint from round.ChangedPaths, and no rule on the Program performed
//     external Program VFS/package/module reads when files changed. Rules that
//     only enumerated the Program's owned AST/root universe remain eligible
//     once SourceFiles() and RootFileNames() match.
//   - Tier 2 (Pure-Syntax Checker-Free File): within a touched checker-free
//     Program (!CanProvideProgramDiagnostics()), replays an individual target's
//     native diagnostics only when its *ast.SourceFile pointer, rule-set
//     identity, working directory, CompilerOptions.Equals, SourceFileMetadata,
//     projected target path, and observed BOM flag are unchanged, the target is
//     absent from round.ChangedPaths, its native rule set declares neither
//     RequiresTypeInfo nor RequiresCrossFileAST, and no rule queried cross-file
//     Program ASTs or external VFS/package/module state on that file.
type autofixNativeCache struct {
	prev         *autofixObservationSnapshot
	pending      *autofixObservationRecorder
	changedPaths map[string]struct{}
}

type autofixObservationSnapshot struct {
	cwd       string
	typeCheck bool
	demand    rule.EditDemand
	programs  map[autofixProgramBucketKey][]*autofixProgramRecord
	pureFiles map[autofixPureFileKey]*autofixPureFileRecord
}

type autofixProgramBucketKey struct {
	cwd         string
	typed       bool
	targetCount int
	anchor      weak.Pointer[ast.SourceFile]
}

type autofixRuleSetKey struct {
	sourceFirst    *rule.ConfiguredRule
	effectiveLen   int
	hasTypeChecker bool
}

type autofixProgramRecord struct {
	cwd                        string
	typed                      bool
	wholeProgramSourcesChecked bool
	hasRootFileNames           bool
	hasResolutionSnapshot      bool
	anyProgramASTReadObserved  bool
	anyExternalFSReadObserved  bool
	metadataGeneration         *byte
	options                    *core.CompilerOptions
	resolution                 program.ResolutionSnapshot
	rootFileNames              []string
	sourceFiles                []weak.Pointer[ast.SourceFile]
	zeroTargetAnchor           weak.Pointer[ast.SourceFile]
	files                      []autofixFileRecord
	executedRules              map[string]struct{}
	typeDiagnostics            []collectedTypeCheckDiagnostic
}

type autofixFileRecord struct {
	file                   weak.Pointer[ast.SourceFile]
	targetPath             string
	rulesKey               autofixRuleSetKey
	metadata               ast.SourceFileMetaData
	hasTypeChecker         bool
	syntaxError            bool
	bomObserved            bool
	hadBOM                 bool
	programASTReadObserved bool
	externalFSReadObserved bool
	diagnostics            []cachedRuleDiagnostic
}

type autofixPureFileKey struct {
	file       weak.Pointer[ast.SourceFile]
	rulesKey   autofixRuleSetKey
	programCwd string
}

type autofixPureFileRecord struct {
	targetPath  string
	options     *core.CompilerOptions
	metadata    ast.SourceFileMetaData
	bomObserved bool
	hadBOM      bool
	diagnostics []cachedRuleDiagnostic
}

type cachedRuleDiagnostic struct {
	diagnostic    rule.RuleDiagnostic
	usesBoundFile bool
}

type autofixFileRunState struct {
	recorded []cachedRuleDiagnostic
	tracker  program.ExternalReadTracker
}

func beginAutofixFileRun(
	baseConsumer rule.DiagnosticConsumer,
	baseProgram *program.Program,
	boundFile *ast.SourceFile,
) (rule.DiagnosticConsumer, *program.Program, *autofixFileRunState) {
	state := &autofixFileRunState{}
	baseReport := baseConsumer.Report
	baseConsumer.Report = func(diag rule.RuleDiagnostic) {
		state.recorded = append(state.recorded, detachCachedRuleDiagnostic(diag, boundFile))
		baseReport(diag)
	}
	return baseConsumer, baseProgram.WithExternalReadTracker(&state.tracker), state
}

func finishAutofixFileRun(
	slot *autofixProgramSlot,
	fileIndex int,
	sourceBOM *rule.SourceBOM,
	state *autofixFileRunState,
) {
	rec := &slot.recordedFiles[fileIndex]
	if sourceBOM.Observed() {
		rec.bomObserved = true
		rec.hadBOM = sourceBOM.Value()
	}
	rec.programASTReadObserved = state.tracker.ObservedProgramAST()
	rec.externalFSReadObserved = state.tracker.ObservedExternalFS()
	rec.diagnostics = state.recorded
}

func detachCachedRuleDiagnostic(diag rule.RuleDiagnostic, boundFile *ast.SourceFile) cachedRuleDiagnostic {
	if boundFile != nil && diag.SourceFile == boundFile {
		diag.SourceFile = nil
		return cachedRuleDiagnostic{diagnostic: diag, usesBoundFile: true}
	}
	if diag.SourceFile != nil {
		diag.SourceFile = diagnosticTextSource(diag.SourceFile)
	}
	return cachedRuleDiagnostic{diagnostic: diag}
}

func (c cachedRuleDiagnostic) materialize(boundFile *ast.SourceFile) rule.RuleDiagnostic {
	diag := c.diagnostic
	if c.usesBoundFile {
		diag.SourceFile = boundFile
	}
	return diag
}

func detachTypeCheckDiagnostics(diags []collectedTypeCheckDiagnostic) []collectedTypeCheckDiagnostic {
	if len(diags) == 0 {
		return nil
	}
	cloned := make([]collectedTypeCheckDiagnostic, len(diags))
	for i, entry := range diags {
		entry.ruleDiagnostic.SourceFile = diagnosticTextSource(entry.ruleDiagnostic.SourceFile)
		cloned[i] = entry
	}
	return cloned
}

func cloneTypeCheckDiagnostics(diags []collectedTypeCheckDiagnostic) []collectedTypeCheckDiagnostic {
	if len(diags) == 0 {
		return nil
	}
	return slices.Clone(diags)
}

func (c *autofixNativeCache) advanceRound(changedPaths []string) {
	if c == nil {
		return
	}
	c.pending = nil
	set := make(map[string]struct{}, len(changedPaths)*2)
	for _, p := range changedPaths {
		set[p] = struct{}{}
		set[tspath.NormalizePath(p)] = struct{}{}
	}
	c.changedPaths = set
}

func (c *autofixNativeCache) isChangedPath(path string) bool {
	if c == nil || len(c.changedPaths) == 0 {
		return false
	}
	if _, ok := c.changedPaths[path]; ok {
		return true
	}
	_, ok := c.changedPaths[tspath.NormalizePath(path)]
	return ok
}

func (c *autofixNativeCache) canReuse(cwd string, typeCheck bool, demand rule.EditDemand) bool {
	return c != nil &&
		c.prev != nil &&
		c.prev.cwd == cwd &&
		c.prev.typeCheck == typeCheck &&
		c.prev.demand == demand
}

func ruleSetKeyForPlan(filePlan *lintFilePlan) autofixRuleSetKey {
	if filePlan == nil || filePlan.rules == nil || len(filePlan.rules.all) == 0 {
		return autofixRuleSetKey{hasTypeChecker: filePlan != nil && filePlan.hasTypeChecker}
	}
	first := filePlan.rules.sourceFirst
	if first == nil {
		first = &filePlan.rules.all[0]
	}
	return autofixRuleSetKey{
		sourceFirst:    first,
		effectiveLen:   len(filePlan.rules.all),
		hasTypeChecker: filePlan.hasTypeChecker,
	}
}

func hasCrossFileASTRule(rules *preparedRuleSet, memo *map[*preparedRuleSet]bool) bool {
	if rules == nil || len(rules.native) == 0 {
		return false
	}
	if *memo != nil {
		if cached, ok := (*memo)[rules]; ok {
			return cached
		}
	}
	crossFile := false
	for i := range rules.native {
		if rules.native[i].RequiresCrossFileAST {
			crossFile = true
			break
		}
	}
	if *memo == nil {
		*memo = make(map[*preparedRuleSet]bool)
	}
	(*memo)[rules] = crossFile
	return crossFile
}

func programBucketKeyForPlan(cwd string, typed bool, plan *programLintPlan) autofixProgramBucketKey {
	var anchor weak.Pointer[ast.SourceFile]
	if len(plan.files) > 0 {
		if plan.files[0].file != nil {
			anchor = weak.Make(plan.files[0].file)
		}
	} else if sfs := plan.program.SourceFiles(); len(sfs) > 0 && sfs[0] != nil {
		anchor = weak.Make(sfs[0])
	}
	return autofixProgramBucketKey{
		cwd:         cwd,
		typed:       typed,
		targetCount: len(plan.files),
		anchor:      anchor,
	}
}

func (c *autofixNativeCache) matchUntouchedProgram(
	plan *programLintPlan,
	targetPath func(string) string,
) *autofixProgramRecord {
	if plan == nil || plan.program == nil || !plan.program.IsValid() || c == nil || c.prev == nil {
		return nil
	}
	prog := plan.program
	cwd := prog.CurrentDirectory()
	typed := prog.CanProvideProgramDiagnostics()
	candidates := c.prev.programs[programBucketKeyForPlan(cwd, typed, plan)]
	if len(candidates) == 0 {
		return nil
	}
	options := prog.Options()
	metadataGen := prog.MetadataGeneration()
	hasChanges := len(c.changedPaths) > 0
	currAnyHasTypeChecker := false
	for i := range plan.files {
		if plan.files[i].hasTypeChecker {
			currAnyHasTypeChecker = true
			break
		}
	}
	currNeedsSemantic := (c.prev.typeCheck && typed) || currAnyHasTypeChecker
	var sourceFilesLoaded bool
	var sourceFiles []*ast.SourceFile
	var rootNamesLoaded bool
	var rootNames []string
	var resolutionLoaded bool
	var resolution program.ResolutionSnapshot

candidateLoop:
	for _, candidate := range candidates {
		if hasChanges && candidate.anyExternalFSReadObserved {
			continue
		}
		if candidate.metadataGeneration != metadataGen {
			continue
		}
		if len(candidate.files) != len(plan.files) || !candidate.options.Equals(options) {
			continue
		}
		if currNeedsSemantic && (!candidate.wholeProgramSourcesChecked || !candidate.hasRootFileNames || !candidate.hasResolutionSnapshot) {
			continue
		}
		if candidate.wholeProgramSourcesChecked {
			if !sourceFilesLoaded {
				sourceFiles = prog.SourceFiles()
				sourceFilesLoaded = true
			}
			if len(sourceFiles) != len(candidate.sourceFiles) {
				continue
			}
			for i, sf := range sourceFiles {
				if sf == nil || weak.Make(sf) != candidate.sourceFiles[i] {
					continue candidateLoop
				}
				if hasChanges {
					rawPath := sf.FileName().AsString()
					if c.isChangedPath(rawPath) {
						continue candidateLoop
					}
					if projected := projectTargetPath(targetPath, rawPath); projected != rawPath && c.isChangedPath(projected) {
						continue candidateLoop
					}
				}
			}
		}
		if candidate.hasRootFileNames {
			if !rootNamesLoaded {
				rootNames = prog.RootFileNames()
				rootNamesLoaded = true
			}
			if !slices.Equal(candidate.rootFileNames, rootNames) {
				continue
			}
		}
		for i := range plan.files {
			currFile := &plan.files[i]
			prevFile := &candidate.files[i]
			if currFile.file == nil ||
				weak.Make(currFile.file) != prevFile.file ||
				currFile.hasTypeChecker != prevFile.hasTypeChecker ||
				currFile.syntaxError != prevFile.syntaxError ||
				ruleSetKeyForPlan(currFile) != prevFile.rulesKey ||
				prog.SourceFileMetadata(currFile.file) != prevFile.metadata {
				continue candidateLoop
			}
			rawPath := currFile.file.FileName().AsString()
			projected := projectTargetPath(targetPath, rawPath)
			if projected != prevFile.targetPath || c.isChangedPath(projected) || c.isChangedPath(rawPath) {
				continue candidateLoop
			}
			if prevFile.bomObserved {
				if rule.NewSourceBOM(prog.FS(), rawPath).Value() != prevFile.hadBOM {
					continue candidateLoop
				}
			}
		}
		if candidate.hasResolutionSnapshot {
			if !resolutionLoaded {
				resolution = prog.ResolutionSnapshot()
				resolutionLoaded = true
			}
			if !candidate.resolution.Equals(resolution) {
				continue
			}
		}
		return candidate
	}
	return nil
}

func (c *autofixNativeCache) matchPureSyntaxFile(
	prog *program.Program,
	filePlan *lintFilePlan,
	projectedTargetPath string,
	crossFileMemo *map[*preparedRuleSet]bool,
) *autofixPureFileRecord {
	if c == nil || c.prev == nil || len(c.prev.pureFiles) == 0 || prog == nil || filePlan == nil || filePlan.file == nil {
		return nil
	}
	if filePlan.hasTypeChecker || filePlan.syntaxError || filePlan.rules == nil ||
		len(filePlan.rules.native) == 0 || hasCrossFileASTRule(filePlan.rules, crossFileMemo) {
		return nil
	}
	rawPath := filePlan.file.FileName().AsString()
	if c.isChangedPath(projectedTargetPath) || c.isChangedPath(rawPath) {
		return nil
	}
	key := autofixPureFileKey{
		file:       weak.Make(filePlan.file),
		rulesKey:   ruleSetKeyForPlan(filePlan),
		programCwd: prog.CurrentDirectory(),
	}
	entry, ok := c.prev.pureFiles[key]
	if !ok ||
		entry.targetPath != projectedTargetPath ||
		!entry.options.Equals(prog.Options()) ||
		entry.metadata != prog.SourceFileMetadata(filePlan.file) {
		return nil
	}
	if entry.bomObserved && rule.NewSourceBOM(prog.FS(), rawPath).Value() != entry.hadBOM {
		return nil
	}
	return entry
}

// autofixObservationRecorder collects one observation's per-Program and
// per-file records lock-free into pre-sized slots owned by each Program/file
// task, committing them into autofixNativeCache only after observation
// completes without error or cancellation.
type autofixObservationRecorder struct {
	cwd                   string
	typeCheck             bool
	demand                rule.EditDemand
	programs              []autofixProgramSlot
	programSlots          []*autofixProgramSlot
	typeCheckProgramSlots []int
}

type autofixProgramSlot struct {
	reused                     *autofixProgramRecord
	prog                       *program.Program
	materialized               bool
	skipWholeProgramRecord     bool
	cwd                        string
	typed                      bool
	wholeProgramSourcesChecked bool
	hasRootFileNames           bool
	hasResolutionSnapshot      bool
	anyProgramASTReadObserved  bool
	anyExternalFSReadObserved  bool
	metadataGeneration         *byte
	options                    *core.CompilerOptions
	resolution                 program.ResolutionSnapshot
	rootFileNames              []string
	sourceFiles                []weak.Pointer[ast.SourceFile]
	zeroTargetAnchor           weak.Pointer[ast.SourceFile]
	reusableFiles              []*autofixPureFileRecord
	recordedFiles              []autofixFileRecord
	pureCandidate              []bool
	executedRules              map[string]struct{}
	typeDiags                  []collectedTypeCheckDiagnostic
}

func (c *autofixNativeCache) beginObservation(
	plan *LintPlan,
	cwd string,
	typeCheck bool,
	demand rule.EditDemand,
	targetPath func(string) string,
) *autofixObservationRecorder {
	if c == nil || plan == nil {
		return nil
	}
	c.pending = nil
	totalTargets := 0
	capableTypeChecks := 0
	for progIdx := range plan.programs {
		progPlan := &plan.programs[progIdx]
		totalTargets += len(progPlan.files)
		if typeCheck && progPlan.program != nil && progPlan.program.CanProvideProgramDiagnostics() {
			capableTypeChecks++
		}
	}
	if totalTargets == 0 || (totalTargets == 1 && (!typeCheck || capableTypeChecks <= 1)) {
		return nil
	}

	canReuse := c.canReuse(cwd, typeCheck, demand)
	recorder := &autofixObservationRecorder{
		cwd:          cwd,
		typeCheck:    typeCheck,
		demand:       demand,
		programs:     make([]autofixProgramSlot, len(plan.programs)),
		programSlots: make([]*autofixProgramSlot, 0, len(plan.programs)),
	}
	var crossFileMemo map[*preparedRuleSet]bool
	for progIdx := range plan.programs {
		progPlan := &plan.programs[progIdx]
		prog := progPlan.program
		if prog == nil || !prog.IsValid() {
			continue
		}
		if canReuse {
			if reused := c.matchUntouchedProgram(progPlan, targetPath); reused != nil {
				recorder.programs[progIdx] = autofixProgramSlot{
					reused: reused,
				}
				continue
			}
		}
		slot := autofixProgramSlot{
			prog:               prog,
			cwd:                prog.CurrentDirectory(),
			typed:              prog.CanProvideProgramDiagnostics(),
			metadataGeneration: prog.MetadataGeneration(),
			options:            prog.Options(),
			recordedFiles:      make([]autofixFileRecord, len(progPlan.files)),
			pureCandidate:      make([]bool, len(progPlan.files)),
		}
		checkPureReuse := canReuse && !slot.typed
		for fileIdx := range progPlan.files {
			fp := &progPlan.files[fileIdx]
			var tPath string
			var wFile weak.Pointer[ast.SourceFile]
			var meta ast.SourceFileMetaData
			if fp.file != nil {
				wFile = weak.Make(fp.file)
				tPath = projectTargetPath(targetPath, fp.file.FileName().AsString())
				meta = prog.SourceFileMetadata(fp.file)
			}
			slot.recordedFiles[fileIdx] = autofixFileRecord{
				file:           wFile,
				targetPath:     tPath,
				rulesKey:       ruleSetKeyForPlan(fp),
				metadata:       meta,
				hasTypeChecker: fp.hasTypeChecker,
				syntaxError:    fp.syntaxError,
			}
			isPure := !slot.typed && !fp.hasTypeChecker && !fp.syntaxError &&
				fp.rules != nil && len(fp.rules.native) > 0 && !hasCrossFileASTRule(fp.rules, &crossFileMemo)
			slot.pureCandidate[fileIdx] = isPure
			if checkPureReuse && isPure {
				if matched := c.matchPureSyntaxFile(prog, fp, tPath, &crossFileMemo); matched != nil {
					if slot.reusableFiles == nil {
						slot.reusableFiles = make([]*autofixPureFileRecord, len(progPlan.files))
					}
					slot.reusableFiles[fileIdx] = matched
				}
			}
		}
		recorder.programs[progIdx] = slot
	}
	c.pending = recorder
	return recorder
}

// materializePendingPrograms captures whole-Program weak source lists, root
// names, and resolution snapshots only after an observation has actually
// produced fixable diagnostics for a subsequent autofix round, and gates each
// artifact on the semantic or cross-file consumers that actually ran on that
// Program. Clean or terminal convergence rounds skip this work completely.
func (c *autofixNativeCache) materializePendingPrograms() {
	if c == nil || c.pending == nil {
		return
	}
	r := c.pending
	for i := range r.programs {
		slot := &r.programs[i]
		if slot.reused != nil || slot.materialized {
			slot.prog = nil
			continue
		}
		prog := slot.prog
		slot.prog = nil
		if prog == nil || !prog.IsValid() {
			continue
		}
		anyHasTypeChecker := false
		anyProgramAST := false
		anyExternalFS := false
		for fileIdx := range slot.recordedFiles {
			fRec := &slot.recordedFiles[fileIdx]
			if fRec.hasTypeChecker {
				anyHasTypeChecker = true
			}
			if fRec.programASTReadObserved {
				anyProgramAST = true
			}
			if fRec.externalFSReadObserved {
				anyExternalFS = true
			}
		}
		slot.anyProgramASTReadObserved = anyProgramAST
		slot.anyExternalFSReadObserved = anyExternalFS
		if anyExternalFS {
			// Every subsequent autofix observation has at least one changed path,
			// which unconditionally disqualifies whole-Program replay when external
			// filesystem reads were observed. Skip whole-Program snapshot capture
			// while retaining eligible pure per-file records.
			slot.skipWholeProgramRecord = true
			slot.materialized = true
			continue
		}
		needsResolution := (r.typeCheck && slot.typed) || anyHasTypeChecker
		needsWholeSources := needsResolution || anyProgramAST
		if needsWholeSources {
			sourceFiles := prog.SourceFiles()
			weakSources := make([]weak.Pointer[ast.SourceFile], len(sourceFiles))
			for idx, sf := range sourceFiles {
				if sf != nil {
					weakSources[idx] = weak.Make(sf)
				}
			}
			slot.sourceFiles = weakSources
			slot.wholeProgramSourcesChecked = true
			slot.rootFileNames = prog.RootFileNames()
			slot.hasRootFileNames = true
			if len(slot.recordedFiles) == 0 && len(weakSources) > 0 {
				slot.zeroTargetAnchor = weakSources[0]
			}
		} else if len(slot.recordedFiles) == 0 {
			if sfs := prog.SourceFiles(); len(sfs) > 0 && sfs[0] != nil {
				slot.zeroTargetAnchor = weak.Make(sfs[0])
			}
		}
		if needsResolution {
			slot.resolution = prog.ResolutionSnapshot()
			slot.hasResolutionSnapshot = true
		}
		slot.materialized = true
	}
}

// releasePendingProgramRefs drops temporary *program.Program pointers before a
// generation lease closes, guaranteeing zero Program retention even on early
// exit, cancellation, or clean single-round autofix runs.
func (c *autofixNativeCache) releasePendingProgramRefs() {
	if c == nil || c.pending == nil {
		return
	}
	for i := range c.pending.programs {
		c.pending.programs[i].prog = nil
	}
}

func (c *autofixNativeCache) discardPending() {
	if c == nil {
		return
	}
	c.releasePendingProgramRefs()
	c.pending = nil
}

func (c *autofixNativeCache) commitPending() {
	if c == nil || c.pending == nil {
		return
	}
	r := c.pending
	c.pending = nil
	snapshot := &autofixObservationSnapshot{
		cwd:       r.cwd,
		typeCheck: r.typeCheck,
		demand:    r.demand,
	}
	for i := range r.programs {
		slot := &r.programs[i]
		slot.prog = nil
		var (
			record        *autofixProgramRecord
			recordedFiles []autofixFileRecord
			recordCwd     string
			recordTyped   bool
			recordOptions *core.CompilerOptions
		)
		if slot.reused != nil {
			record = slot.reused
			recordedFiles = record.files
			recordCwd = record.cwd
			recordTyped = record.typed
			recordOptions = record.options
		} else {
			if !slot.materialized {
				continue
			}
			recordedFiles = slot.recordedFiles
			recordCwd = slot.cwd
			recordTyped = slot.typed
			recordOptions = slot.options
			if !slot.skipWholeProgramRecord {
				record = &autofixProgramRecord{
					cwd:                        slot.cwd,
					typed:                      slot.typed,
					wholeProgramSourcesChecked: slot.wholeProgramSourcesChecked,
					hasRootFileNames:           slot.hasRootFileNames,
					hasResolutionSnapshot:      slot.hasResolutionSnapshot,
					anyProgramASTReadObserved:  slot.anyProgramASTReadObserved,
					anyExternalFSReadObserved:  slot.anyExternalFSReadObserved,
					metadataGeneration:         slot.metadataGeneration,
					options:                    slot.options,
					resolution:                 slot.resolution,
					rootFileNames:              slot.rootFileNames,
					sourceFiles:                slot.sourceFiles,
					zeroTargetAnchor:           slot.zeroTargetAnchor,
					files:                      slot.recordedFiles,
					executedRules:              slot.executedRules,
					typeDiagnostics:            slot.typeDiags,
				}
			}
		}
		if record != nil {
			var anchor weak.Pointer[ast.SourceFile]
			if len(record.files) > 0 {
				anchor = record.files[0].file
			} else {
				anchor = record.zeroTargetAnchor
			}
			bKey := autofixProgramBucketKey{
				cwd:         record.cwd,
				typed:       record.typed,
				targetCount: len(record.files),
				anchor:      anchor,
			}
			if snapshot.programs == nil {
				snapshot.programs = make(map[autofixProgramBucketKey][]*autofixProgramRecord, len(r.programs))
			}
			snapshot.programs[bKey] = append(snapshot.programs[bKey], record)
		}

		if !recordTyped {
			for fileIdx := range recordedFiles {
				fRec := &recordedFiles[fileIdx]
				if fRec.externalFSReadObserved || fRec.programASTReadObserved {
					continue
				}
				if slot.reused != nil {
					if fRec.hasTypeChecker || fRec.syntaxError || fRec.rulesKey.sourceFirst == nil {
						continue
					}
					if prev := c.prev; prev != nil && len(prev.pureFiles) > 0 {
						pKey := autofixPureFileKey{
							file:       fRec.file,
							rulesKey:   fRec.rulesKey,
							programCwd: recordCwd,
						}
						if existing, ok := prev.pureFiles[pKey]; ok {
							if snapshot.pureFiles == nil {
								snapshot.pureFiles = make(map[autofixPureFileKey]*autofixPureFileRecord)
							}
							snapshot.pureFiles[pKey] = existing
						}
					}
					continue
				}
				if !slot.pureCandidate[fileIdx] {
					continue
				}
				if snapshot.pureFiles == nil {
					snapshot.pureFiles = make(map[autofixPureFileKey]*autofixPureFileRecord)
				}
				pKey := autofixPureFileKey{
					file:       fRec.file,
					rulesKey:   fRec.rulesKey,
					programCwd: recordCwd,
				}
				snapshot.pureFiles[pKey] = &autofixPureFileRecord{
					targetPath:  fRec.targetPath,
					options:     recordOptions,
					metadata:    fRec.metadata,
					bomObserved: fRec.bomObserved,
					hadBOM:      fRec.hadBOM,
					diagnostics: fRec.diagnostics,
				}
			}
		}
	}
	c.prev = snapshot
}

func cloneExecutedRuleSet(src map[string]struct{}) map[string]struct{} {
	if len(src) == 0 {
		return nil
	}
	dst := make(map[string]struct{}, len(src))
	for name := range src {
		dst[name] = struct{}{}
	}
	return dst
}
