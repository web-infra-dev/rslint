package linter

import (
	"slices"
	"sync/atomic"
	"weak"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/linter/engine"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule/ruleruntime"
)

// autofixNativeCache carries immutable, AST-detached native rule and type-check
// observations from round r-1 into round r within one RunPipeline autofix call.
//
// Each snapshot holds detached results and weak source identities. A typed
// project replays as a unit. Checker-free targets with only local reads can
// also survive an edit to a sibling in the same Program.
type autofixNativeCache struct {
	prev         *autofixObservationSnapshot
	pending      *autofixObservationRecorder
	changedPaths map[string]struct{}
}

type autofixObservationSnapshot struct {
	cwd       string
	typeCheck bool
	demand    rule.EditDemand
	programs  map[program.ProjectKey]*autofixProgramRecord
	pureFiles map[autofixPureFileKey]*autofixPureFileRecord
}

type autofixProgramRecord struct {
	project         program.ProjectKey
	cwd             string
	options         *core.CompilerOptions
	sourceFiles     []weak.Pointer[ast.SourceFile]
	files           []autofixFileRecord
	executedRules   map[string]struct{}
	typeDiagnostics []collectedTypeCheckDiagnostic
}

type autofixFileRecord struct {
	file          weak.Pointer[ast.SourceFile]
	targetPath    string
	rulesKey      engine.RuleSetKey
	metadata      ast.SourceFileMetaData
	syntaxError   bool
	bomObserved   bool
	hadBOM        bool
	pureCandidate bool
	diagnostics   []cachedRuleDiagnostic
}

type autofixPureFileKey struct {
	file       weak.Pointer[ast.SourceFile]
	rulesKey   engine.RuleSetKey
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

// File tasks own separate records. Stop copying diagnostics as soon as a
// read rules out replay. A late read also invalidates earlier diagnostics.
func (rec *autofixFileRecord) canReplay(tracker *program.ExternalReadTracker) bool {
	return !tracker.ObservedExternalFS() && (!rec.pureCandidate || !tracker.ObservedProgram())
}

func (rec *autofixFileRecord) begin(
	consumer rule.DiagnosticConsumer,
	file *ast.SourceFile,
) (rule.DiagnosticConsumer, *program.ExternalReadTracker) {
	tracker := &program.ExternalReadTracker{}
	report := consumer.Report
	consumer.Report = func(diag rule.RuleDiagnostic) {
		if rec.canReplay(tracker) {
			rec.diagnostics = append(rec.diagnostics, detachCachedRuleDiagnostic(diag, file))
		}
		report(diag)
	}
	return consumer, tracker
}

func (rec *autofixFileRecord) finish(sourceBOM *rule.SourceBOM, tracker *program.ExternalReadTracker) bool {
	if !rec.canReplay(tracker) {
		rec.diagnostics = nil
		rec.pureCandidate = false
		return false
	}
	if sourceBOM.Observed() {
		rec.bomObserved = true
		rec.hadBOM = sourceBOM.Value()
	}
	return true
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
	// Only an applied edit advances the cache. A round without a recorder
	// must also retire the previous snapshot.
	c.prev = c.pending.snapshot()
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

// ProjectKey covers the parsed config, host and metadata. Also require the
// same ordered sources, targets and rules. A native miss must run type checks
// first on the new checker, since query order can affect circular inference.
func (c *autofixNativeCache) matchProject(
	project program.ProjectKey, plan *engine.ProgramPlan, targetPath func(string) string,
) *autofixProgramRecord {
	prev := c.prev.programs[project]
	if prev == nil || prev.cwd != plan.Program.CurrentDirectory() {
		return nil
	}
	sources := plan.Program.SourceFiles()
	if len(sources) != len(prev.sourceFiles) {
		return nil
	}
	for i, sf := range sources {
		if sf == nil || weak.Make(sf) != prev.sourceFiles[i] {
			return nil
		}
		path := sf.FileName().AsString()
		if c.isChangedPath(path) {
			return nil
		}
	}
	if len(prev.files) != len(plan.Files) {
		return nil
	}
	for i := range plan.Files {
		fp, cached := &plan.Files[i], &prev.files[i]
		if fp.File == nil || weak.Make(fp.File) != cached.file ||
			fp.SyntaxError != cached.syntaxError ||
			fp.Rules.Key() != cached.rulesKey {
			return nil
		}
		path := fp.File.FileName().AsString()
		if projectTargetPath(targetPath, path) != cached.targetPath || c.isChangedPath(cached.targetPath) ||
			(cached.bomObserved && ruleruntime.NewSourceBOMForFile(plan.Program.FS(), fp.File).Value() != cached.hadBOM) {
			return nil
		}
	}
	return prev
}

func (c *autofixNativeCache) matchPureSyntaxFile(
	prog *program.Program,
	file *autofixFileRecord,
	sourceFile *ast.SourceFile,
	rawPath string,
) *autofixPureFileRecord {
	if len(c.prev.pureFiles) == 0 || c.isChangedPath(file.targetPath) || c.isChangedPath(rawPath) {
		return nil
	}
	key := autofixPureFileKey{
		file:       file.file,
		rulesKey:   file.rulesKey,
		programCwd: prog.CurrentDirectory(),
	}
	entry, ok := c.prev.pureFiles[key]
	if !ok ||
		entry.targetPath != file.targetPath ||
		!entry.options.Equals(prog.Options()) ||
		entry.metadata != file.metadata {
		return nil
	}
	if entry.bomObserved && ruleruntime.NewSourceBOMForFile(prog.FS(), sourceFile).Value() != entry.hadBOM {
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
	typeCheckProgramSlots []*autofixProgramSlot
}

// Slots never retain a Program. A worker may release its compiler as soon as
// it finishes, even if another worker or a plugin is still running.
type autofixProgramSlot struct {
	discard       atomic.Bool
	record        *autofixProgramRecord
	reuseProject  bool
	reusableFiles []*autofixPureFileRecord
}

// A single external read rules out the entire typed project. Shards already
// in flight may finish recording, but later files need no tracking facade.
func (slot *autofixProgramSlot) shouldRecord(index int) bool {
	return slot != nil && !slot.discard.Load() && (slot.record.project != (program.ProjectKey{}) || slot.record.files[index].pureCandidate)
}

func (slot *autofixProgramSlot) finishFile(index int, bom *rule.SourceBOM, tracker *program.ExternalReadTracker) {
	if !slot.record.files[index].finish(bom, tracker) && slot.record.project != (program.ProjectKey{}) {
		slot.discard.Store(true)
	}
}

// Called after all file shards join, before releasing the compiler.
func (slot *autofixProgramSlot) finishProgram(prog *program.Program, rules map[string]struct{}) {
	if slot.discard.Load() {
		slot.record = nil
	} else if slot.record.project != (program.ProjectKey{}) {
		slot.record.executedRules = cloneExecutedRuleSet(rules)
		slot.record.captureSources(prog)
	}
}

// Source-only targets have no project key and can only replay local rules.
func canRecordNativeFile(fp engine.FilePlan, typed bool) bool {
	return fp.File != nil && !fp.SyntaxError && fp.Rules != nil && len(fp.Rules.Native) != 0 &&
		(typed || !fp.Rules.RequiresCrossFileAST)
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
	planPrograms := plan.Programs()
	totalTargets := 0
	capableTypeChecks := 0
	for progIdx := range planPrograms {
		progPlan := &planPrograms[progIdx]
		totalTargets += len(progPlan.Files)
		if typeCheck && progPlan.Program != nil && progPlan.Program.CanProvideProgramDiagnostics() {
			capableTypeChecks++
		}
	}
	if totalTargets == 0 || (totalTargets == 1 && (!typeCheck || capableTypeChecks <= 1)) {
		return nil
	}

	// In a single compiler project every native edit invalidates the only
	// project-wide entry. There is no file-local fallback for a typed target.
	if len(planPrograms) == 1 && planPrograms[0].Program.CanProvideProgramDiagnostics() {
		return nil
	}
	canReuse := c.canReuse(cwd, typeCheck, demand)
	recorder := &autofixObservationRecorder{
		cwd:          cwd,
		typeCheck:    typeCheck,
		demand:       demand,
		programs:     make([]autofixProgramSlot, len(planPrograms)),
		programSlots: make([]*autofixProgramSlot, 0, len(planPrograms)),
	}
	for progIdx := range planPrograms {
		progPlan := &planPrograms[progIdx]
		prog := progPlan.Program
		if prog == nil || !prog.IsValid() {
			continue
		}
		project := prog.ProjectKey()
		typed := prog.CanProvideProgramDiagnostics()
		if typed && project == (program.ProjectKey{}) {
			// Unversioned compilers can change resolution even with precisely
			// the same roots, source identities and effective options.
			continue
		}
		if (!typed || !typeCheck) && !slices.ContainsFunc(progPlan.Files, func(fp engine.FilePlan) bool {
			return canRecordNativeFile(fp, typed)
		}) {
			continue
		}
		slot := &recorder.programs[progIdx]
		record := &autofixProgramRecord{project: project, cwd: prog.CurrentDirectory(), options: prog.Options()}
		slot.record = record
		if typed && canReuse {
			if previous := c.matchProject(project, progPlan, targetPath); previous != nil {
				slot.reuseProject = true
				slot.record = previous
				continue
			}
		}
		if typed && typeCheck && len(progPlan.Files) == 0 {
			record.captureSources(prog)
		}
		record.files = make([]autofixFileRecord, len(progPlan.Files))
		for fileIdx := range progPlan.Files {
			fp := &progPlan.Files[fileIdx]
			if !typed && !canRecordNativeFile(*fp, false) {
				continue
			}
			file := &record.files[fileIdx]
			file.rulesKey = fp.Rules.Key()
			file.syntaxError = fp.SyntaxError
			if fp.File == nil {
				continue
			}
			path := fp.File.FileName().AsString()
			file.file = weak.Make(fp.File)
			file.targetPath = projectTargetPath(targetPath, path)
			if typed {
				continue
			}
			file.pureCandidate = true
			file.metadata = prog.SourceFileMetadata(fp.File)
			if canReuse {
				if matched := c.matchPureSyntaxFile(prog, file, fp.File, path); matched != nil {
					if slot.reusableFiles == nil {
						slot.reusableFiles = make([]*autofixPureFileRecord, len(progPlan.Files))
					}
					slot.reusableFiles[fileIdx] = matched
				}
			}
		}
	}
	c.pending = recorder
	return recorder
}

// Type-only projects can be released before native work. Record their
// inputs during preparation. For projects with native work wait until rules
// complete so an external read can avoid the source walk altogether.
func (r *autofixProgramRecord) captureSources(prog *program.Program) {
	sources := prog.SourceFiles()
	r.sourceFiles = make([]weak.Pointer[ast.SourceFile], len(sources))
	for i, sf := range sources {
		r.sourceFiles[i] = weak.Make(sf)
	}
}

func (r *autofixObservationRecorder) snapshot() *autofixObservationSnapshot {
	if r == nil {
		return nil
	}
	snapshot := &autofixObservationSnapshot{
		cwd:       r.cwd,
		typeCheck: r.typeCheck,
		demand:    r.demand,
	}
	for i := range r.programs {
		slot := &r.programs[i]
		record := slot.record
		if record == nil {
			continue
		}
		if record.project != (program.ProjectKey{}) {
			if record.sourceFiles == nil {
				continue
			}
			if snapshot.programs == nil {
				snapshot.programs = make(map[program.ProjectKey]*autofixProgramRecord, len(r.programs))
			}
			snapshot.programs[record.project] = record
			continue
		}
		for j := range record.files {
			file := &record.files[j]
			if !file.pureCandidate {
				continue
			}
			if snapshot.pureFiles == nil {
				snapshot.pureFiles = make(map[autofixPureFileKey]*autofixPureFileRecord)
			}
			key := autofixPureFileKey{file: file.file, rulesKey: file.rulesKey, programCwd: record.cwd}
			snapshot.pureFiles[key] = &autofixPureFileRecord{
				targetPath:  file.targetPath,
				options:     record.options,
				metadata:    file.metadata,
				bomObserved: file.bomObserved,
				hadBOM:      file.hadBOM,
				diagnostics: file.diagnostics,
			}
		}
	}
	return snapshot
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
