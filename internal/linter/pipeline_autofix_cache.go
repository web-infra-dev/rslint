package linter

import (
	"reflect"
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
//   - Only active on single-unit autofix generations with Timing == nil and
//     identical (cwd, typeCheck, demand) and zero JSON file modifications.
//   - Object identity uses weak.Pointer[ast.SourceFile] so this cache retains
//     zero *ast.SourceFile or *program.Program objects across rounds and is
//     immune to pointer-reuse (ABA) hazards.
//   - Tier 1 (Untouched Program): replays native diagnostics, executedRules,
//     and NoEmitDiagnostics only when the Program's entire SourceFiles() slice,
//     options, working directory, checker capability, target list, ruleSetKeys,
//     projected target paths, and any observed BOM flags are 100% unchanged and
//     disjoint from round.ChangedPaths.
//   - Tier 2 (Pure-Syntax Checker-Free File): within a touched checker-free
//     Program (!CanProvideProgramDiagnostics()), replays an individual target's
//     native diagnostics only when its *ast.SourceFile pointer, ruleSetKey,
//     working directory, compiler options, projected target path, and observed
//     BOM flag are unchanged, the target is absent from round.ChangedPaths, and
//     its native rule set declares neither RequiresTypeInfo (!hasTypeChecker)
//     nor RequiresCrossFileAST (!hasCrossFileAST). Typed Programs never skip
//     individual files when any file in the Program changed because even rules
//     with RequiresTypeInfo == false receive a non-nil TypeChecker and RefStore
//     checker fallback when hasTypeChecker == true.
type autofixNativeCache struct {
	prev          *autofixObservationSnapshot
	changedPaths  map[string]struct{}
	hasJSONChange bool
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
	sourceCount int
	firstSource weak.Pointer[ast.SourceFile]
}

type autofixProgramRecord struct {
	cwd             string
	typed           bool
	options         *core.CompilerOptions
	sourceFiles     []weak.Pointer[ast.SourceFile]
	files           []autofixFileRecord
	executedRules   map[string]struct{}
	typeDiagnostics []collectedTypeCheckDiagnostic
}

type autofixFileRecord struct {
	file           weak.Pointer[ast.SourceFile]
	targetPath     string
	rulesKey       ruleSetKey
	hasTypeChecker bool
	syntaxError    bool
	bomObserved    bool
	hadBOM         bool
	diagnostics    []cachedRuleDiagnostic
}

type autofixPureFileKey struct {
	file       weak.Pointer[ast.SourceFile]
	rulesKey   ruleSetKey
	programCwd string
}

type autofixPureFileRecord struct {
	targetPath  string
	options     *core.CompilerOptions
	bomObserved bool
	hadBOM      bool
	diagnostics []cachedRuleDiagnostic
}

type cachedRuleDiagnostic struct {
	diagnostic    rule.RuleDiagnostic
	usesBoundFile bool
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

func newAutofixNativeCache() *autofixNativeCache {
	return &autofixNativeCache{}
}

func (c *autofixNativeCache) advanceRound(changedPaths []string) {
	if c == nil {
		return
	}
	set := make(map[string]struct{}, len(changedPaths)*2)
	hasJSON := false
	for _, p := range changedPaths {
		set[p] = struct{}{}
		norm := tspath.NormalizePath(p)
		set[norm] = struct{}{}
		if tspath.HasJSONFileExtension(norm) {
			hasJSON = true
		}
	}
	c.changedPaths = set
	c.hasJSONChange = hasJSON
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
		!c.hasJSONChange &&
		c.prev.cwd == cwd &&
		c.prev.typeCheck == typeCheck &&
		c.prev.demand == demand
}

func ruleSetKeyForPlan(filePlan *lintFilePlan) ruleSetKey {
	if filePlan == nil || filePlan.rules == nil {
		return ruleSetKey{hasTypeChecker: filePlan != nil && filePlan.hasTypeChecker}
	}
	if filePlan.rules.sourceKey.first != nil {
		return filePlan.rules.sourceKey
	}
	if len(filePlan.rules.all) == 0 {
		return ruleSetKey{hasTypeChecker: filePlan.hasTypeChecker}
	}
	return ruleSetKey{
		first:          &filePlan.rules.all[0],
		length:         len(filePlan.rules.all),
		hasTypeChecker: filePlan.hasTypeChecker,
	}
}

func sameCompilerOptions(left, right *core.CompilerOptions) bool {
	if left == right {
		return true
	}
	if left == nil || right == nil {
		return false
	}
	return reflect.DeepEqual(left, right)
}

func programBucketKey(cwd string, typed bool, sourceFiles []*ast.SourceFile) autofixProgramBucketKey {
	var first weak.Pointer[ast.SourceFile]
	if len(sourceFiles) > 0 && sourceFiles[0] != nil {
		first = weak.Make(sourceFiles[0])
	}
	return autofixProgramBucketKey{
		cwd:         cwd,
		typed:       typed,
		sourceCount: len(sourceFiles),
		firstSource: first,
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
	sourceFiles := prog.SourceFiles()
	cwd := prog.CurrentDirectory()
	typed := prog.CanProvideProgramDiagnostics()
	candidates := c.prev.programs[programBucketKey(cwd, typed, sourceFiles)]
	if len(candidates) == 0 {
		return nil
	}
	options := prog.Options()

candidateLoop:
	for _, candidate := range candidates {
		if len(candidate.files) != len(plan.files) || !sameCompilerOptions(candidate.options, options) {
			continue
		}
		for i, sf := range sourceFiles {
			if sf == nil || weak.Make(sf) != candidate.sourceFiles[i] {
				continue candidateLoop
			}
			if len(c.changedPaths) > 0 {
				rawPath := sf.FileName().AsString()
				if c.isChangedPath(rawPath) {
					continue candidateLoop
				}
				if projected := projectTargetPath(targetPath, rawPath); projected != rawPath && c.isChangedPath(projected) {
					continue candidateLoop
				}
			}
		}
		for i := range plan.files {
			currFile := &plan.files[i]
			prevFile := &candidate.files[i]
			if currFile.file == nil ||
				weak.Make(currFile.file) != prevFile.file ||
				currFile.hasTypeChecker != prevFile.hasTypeChecker ||
				currFile.syntaxError != prevFile.syntaxError ||
				ruleSetKeyForPlan(currFile) != prevFile.rulesKey {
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
		return candidate
	}
	return nil
}

func (c *autofixNativeCache) matchPureSyntaxFile(
	prog *program.Program,
	filePlan *lintFilePlan,
	projectedTargetPath string,
) *autofixPureFileRecord {
	if c == nil || c.prev == nil || len(c.prev.pureFiles) == 0 || prog == nil || filePlan == nil || filePlan.file == nil {
		return nil
	}
	if filePlan.hasTypeChecker || filePlan.syntaxError || filePlan.rules == nil ||
		len(filePlan.rules.native) == 0 || filePlan.rules.hasCrossFileAST {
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
	if !ok || entry.targetPath != projectedTargetPath || !sameCompilerOptions(entry.options, prog.Options()) {
		return nil
	}
	if entry.bomObserved && rule.NewSourceBOM(prog.FS(), rawPath).Value() != entry.hadBOM {
		return nil
	}
	return entry
}

// autofixObservationRecorder collects one observation's per-Program and
// per-file records lock-free into pre-sized slots owned by each Program/file
// task, committing them into autofixNativeCache only after native observation
// completes without error or cancellation.
type autofixObservationRecorder struct {
	cache     *autofixNativeCache
	cwd       string
	typeCheck bool
	demand    rule.EditDemand
	programs  []autofixProgramSlot
}

type autofixProgramSlot struct {
	reused        *autofixProgramRecord
	cwd           string
	typed         bool
	options       *core.CompilerOptions
	sourceFiles   []weak.Pointer[ast.SourceFile]
	reusableFiles []*autofixPureFileRecord
	recordedFiles []autofixFileRecord
	pureCandidate []bool
	executedRules map[string]struct{}
	typeDiags     []collectedTypeCheckDiagnostic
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
	canReuse := c.canReuse(cwd, typeCheck, demand)
	recorder := &autofixObservationRecorder{
		cache:     c,
		cwd:       cwd,
		typeCheck: typeCheck,
		demand:    demand,
		programs:  make([]autofixProgramSlot, len(plan.programs)),
	}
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
		sourceFiles := prog.SourceFiles()
		weakSources := make([]weak.Pointer[ast.SourceFile], len(sourceFiles))
		for i, sf := range sourceFiles {
			if sf != nil {
				weakSources[i] = weak.Make(sf)
			}
		}
		slot := autofixProgramSlot{
			cwd:           prog.CurrentDirectory(),
			typed:         prog.CanProvideProgramDiagnostics(),
			options:       prog.Options(),
			sourceFiles:   weakSources,
			recordedFiles: make([]autofixFileRecord, len(progPlan.files)),
			pureCandidate: make([]bool, len(progPlan.files)),
		}
		checkPureReuse := canReuse && !slot.typed
		for fileIdx := range progPlan.files {
			fp := &progPlan.files[fileIdx]
			var tPath string
			var wFile weak.Pointer[ast.SourceFile]
			if fp.file != nil {
				wFile = weak.Make(fp.file)
				tPath = projectTargetPath(targetPath, fp.file.FileName().AsString())
			}
			slot.recordedFiles[fileIdx] = autofixFileRecord{
				file:           wFile,
				targetPath:     tPath,
				rulesKey:       ruleSetKeyForPlan(fp),
				hasTypeChecker: fp.hasTypeChecker,
				syntaxError:    fp.syntaxError,
			}
			isPure := !slot.typed && !fp.hasTypeChecker && !fp.syntaxError &&
				fp.rules != nil && len(fp.rules.native) > 0 && !fp.rules.hasCrossFileAST
			slot.pureCandidate[fileIdx] = isPure
			if checkPureReuse && isPure {
				if matched := c.matchPureSyntaxFile(prog, fp, tPath); matched != nil {
					if slot.reusableFiles == nil {
						slot.reusableFiles = make([]*autofixPureFileRecord, len(progPlan.files))
					}
					slot.reusableFiles[fileIdx] = matched
				}
			}
		}
		recorder.programs[progIdx] = slot
	}
	return recorder
}

func (r *autofixObservationRecorder) commit() {
	if r == nil || r.cache == nil {
		return
	}
	snapshot := &autofixObservationSnapshot{
		cwd:       r.cwd,
		typeCheck: r.typeCheck,
		demand:    r.demand,
		programs:  make(map[autofixProgramBucketKey][]*autofixProgramRecord, len(r.programs)),
	}
	for i := range r.programs {
		slot := &r.programs[i]
		var record *autofixProgramRecord
		if slot.reused != nil {
			record = slot.reused
		} else {
			record = &autofixProgramRecord{
				cwd:             slot.cwd,
				typed:           slot.typed,
				options:         slot.options,
				sourceFiles:     slot.sourceFiles,
				files:           slot.recordedFiles,
				executedRules:   slot.executedRules,
				typeDiagnostics: slot.typeDiags,
			}
		}
		var first weak.Pointer[ast.SourceFile]
		if len(record.sourceFiles) > 0 {
			first = record.sourceFiles[0]
		}
		bKey := autofixProgramBucketKey{
			cwd:         record.cwd,
			typed:       record.typed,
			sourceCount: len(record.sourceFiles),
			firstSource: first,
		}
		snapshot.programs[bKey] = append(snapshot.programs[bKey], record)

		if !record.typed {
			for fileIdx := range record.files {
				fRec := &record.files[fileIdx]
				// Retain pure-file entries both from freshly recorded slots and
				// from untouched checker-free Programs carried forward via slot.reused.
				if slot.reused != nil {
					if fRec.hasTypeChecker || fRec.syntaxError || fRec.rulesKey.first == nil {
						continue
					}
					// Check hasCrossFileAST from the immutableConfiguredRule slice
					// is unnecessary when we inspect the rules slice directly if needed,
					// or check pureCandidate when !reused; for reused untouched
					// checker-free Programs, carry existing pureFiles entries forward.
					if prev := r.cache.prev; prev != nil && len(prev.pureFiles) > 0 {
						pKey := autofixPureFileKey{
							file:       fRec.file,
							rulesKey:   fRec.rulesKey,
							programCwd: record.cwd,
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
					programCwd: record.cwd,
				}
				snapshot.pureFiles[pKey] = &autofixPureFileRecord{
					targetPath:  fRec.targetPath,
					options:     record.options,
					bomObserved: fRec.bomObserved,
					hadBOM:      fRec.hadBOM,
					diagnostics: fRec.diagnostics,
				}
			}
		}
	}
	r.cache.prev = snapshot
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
