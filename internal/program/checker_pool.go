package program

import (
	"cmp"
	"context"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
)

const (
	defaultMaxCheckers          = 4
	minTargetsPerChecker        = 16
	largeGraphFileThreshold     = 20_000
	largeGraphTargetsPerChecker = 64
	largeGraphMaxCheckers       = 2
	maxExplicitCheckers         = 256
	syntaxTextWeightDivisor     = 100
)

// PlannedCheckerCount returns the checker-pool size for a TypeScript Program,
// amortizing per-checker symbol/type cache overhead across active target files
// and tightening on large (>=20k-file) module graphs. Explicit compilerOptions
// overrides are honored within [1, min(fileCount, 256)].
func PlannedCheckerCount(
	singleThreaded bool,
	targetCount int,
	fileCount int,
	options *core.CompilerOptions,
) int {
	if singleThreaded {
		return 1
	}
	effectiveFiles := max(1, fileCount)
	if options != nil && options.Checkers != nil {
		return max(1, min(*options.Checkers, effectiveFiles, maxExplicitCheckers))
	}
	demand := max(0, targetCount)
	grain, capCount := minTargetsPerChecker, defaultMaxCheckers
	if effectiveFiles >= largeGraphFileThreshold {
		grain, capCount = largeGraphTargetsPerChecker, largeGraphMaxCheckers
	}
	return max(1, min((max(1, demand)+grain-1)/grain, capCount, effectiveFiles))
}

// NewReclaimableCheckerPoolFactory returns a CreateCheckerPool callback for
// one-shot lint Programs that right-sizes checker count to targetCount,
// balances multi-checker slots across targetPaths, and supports post-native
// ShrinkToAnchor reclamation.
func NewReclaimableCheckerPoolFactory(targetCount int, targetPaths []string) func(*compiler.Program) compiler.CheckerPool {
	copiedPaths := slices.Clone(targetPaths)
	return func(raw *compiler.Program) compiler.CheckerPool {
		transferred := copiedPaths
		copiedPaths = nil
		count := PlannedCheckerCount(
			raw.SingleThreaded(),
			targetCount,
			len(raw.SourceFiles()),
			raw.Options(),
		)
		return newReclaimableCheckerPool(raw, count, transferred)
	}
}

// NewFullProgramReclaimableCheckerPoolFactory returns a CreateCheckerPool
// callback for one-shot full-program checking (--type-check / --type-check-only).
// Demand is floored at max(minDemand, directRoots, checkedFirstPartyFiles)
// so checker count scales accurately for both tiny subprojects and thin-root
// projects with many transitive implementation, checked declaration, or
// declaration-checked files. Bound lint targets configured via
// ConfigureBoundTargets are partitioned via deterministic Graham LPT across all
// checker slots; when declaration emission is enabled, remaining
// declaration-eligible files (semantically checked first, then unchecked) are
// balanced before non-declaration checked files (such as libraries) so heavy
// library files do not serialize declaration diagnostics, and otherwise
// remaining semantically checked files are balanced together.
func NewFullProgramReclaimableCheckerPoolFactory(minDemand int) func(*compiler.Program) compiler.CheckerPool {
	return func(raw *compiler.Program) compiler.CheckerPool {
		demand := max(0, minDemand)
		if cmd := raw.CommandLine(); cmd != nil {
			demand = max(demand, len(cmd.FileNames()))
		}
		emitDeclarations := false
		if opts := raw.Options(); opts != nil {
			emitDeclarations = opts.GetEmitDeclarations()
		}
		files := raw.SourceFiles()
		checkedFiles := 0
		for _, sf := range files {
			if sf != nil && !raw.IsSourceFileDefaultLibrary(sf.PathKey()) && !raw.IsSourceFileFromExternalLibrary(sf) &&
				(!raw.SkipTypeChecking(sf, false) || (emitDeclarations && isDeclarationDiagnosticEligible(raw, sf))) {
				checkedFiles++
			}
		}
		demand = max(demand, checkedFiles)
		count := PlannedCheckerCount(
			raw.SingleThreaded(),
			demand,
			len(files),
			raw.Options(),
		)
		pool := newReclaimableCheckerPool(raw, count, nil)
		pool.fullProgram = true
		pool.minDemand = demand
		return pool
	}
}

type checkerSlot struct {
	checker *checker.Checker
	mu      sync.Mutex
	unlock  func()
}

type checkerPoolView struct {
	slots            []*checkerSlot
	fileAssociations map[*ast.SourceFile]int
	retiredGlobals   []*ast.Diagnostic
}

// reclaimableCheckerPool is a one-shot compiler.CheckerPool with zero-alloc
// checker leases, deterministic Graham LPT syntax-weight partitioning across
// selected lint targets, grouped program-wide diagnostic dispatch, and
// post-native ShrinkToAnchor reclamation.
type reclaimableCheckerPool struct {
	program         *compiler.Program
	initMu          sync.Mutex
	configuredCount int
	fullProgram     bool
	minDemand       int
	targetPaths     []string
	view            atomic.Pointer[checkerPoolView]
}

var _ compiler.CheckerPool = (*reclaimableCheckerPool)(nil)

func newReclaimableCheckerPool(raw *compiler.Program, count int, targetPaths []string) *reclaimableCheckerPool {
	return &reclaimableCheckerPool{
		program:         raw,
		configuredCount: max(1, count),
		targetPaths:     targetPaths,
	}
}

func (p *reclaimableCheckerPool) ConfigureBoundTargets(targetCount int, targetPaths []string) {
	p.initMu.Lock()
	defer p.initMu.Unlock()
	if p.view.Load() != nil {
		return
	}
	demand := targetCount
	if p.fullProgram {
		demand = max(demand, p.minDemand)
	}
	p.configuredCount = max(1, PlannedCheckerCount(
		p.program.SingleThreaded(),
		demand,
		len(p.program.SourceFiles()),
		p.program.Options(),
	))
	p.targetPaths = slices.Clone(targetPaths)
}

func (p *reclaimableCheckerPool) CheckerCount() int {
	if v := p.view.Load(); v != nil {
		return len(v.slots)
	}
	p.initMu.Lock()
	defer p.initMu.Unlock()
	if v := p.view.Load(); v != nil {
		return len(v.slots)
	}
	return p.configuredCount
}

func (p *reclaimableCheckerPool) GetChecker(_ context.Context, file *ast.SourceFile) (*checker.Checker, func()) {
	for {
		v := p.view.Load()
		if v == nil {
			v = p.initOrLoadView()
		}
		idx := 0
		if file != nil && len(v.slots) > 1 && v.fileAssociations != nil {
			if mapped, ok := v.fileAssociations[file]; ok {
				idx = mapped
			}
		}
		slot := v.slots[idx]
		slot.mu.Lock()
		if p.view.Load() == v {
			return slot.checker, slot.unlock
		}
		slot.mu.Unlock()
	}
}

func (p *reclaimableCheckerPool) GetGlobalDiagnostics() []*ast.Diagnostic {
	for {
		v := p.view.Load()
		if v == nil {
			v = p.initOrLoadView()
		}
		for _, slot := range v.slots {
			slot.mu.Lock()
		}
		if p.view.Load() != v {
			for i := len(v.slots) - 1; i >= 0; i-- {
				v.slots[i].mu.Unlock()
			}
			continue
		}
		perChecker := make([][]*ast.Diagnostic, len(v.slots)+1)
		perChecker[0] = v.retiredGlobals
		for i, slot := range v.slots {
			perChecker[i+1] = slot.checker.GetGlobalDiagnostics()
		}
		for i := len(v.slots) - 1; i >= 0; i-- {
			v.slots[i].mu.Unlock()
		}
		return compiler.SortAndDeduplicateDiagnostics(slices.Concat(perChecker...))
	}
}

func (p *reclaimableCheckerPool) collectGroupedFileDiagnostics(
	ctx context.Context,
	files []*ast.SourceFile,
	skip func(*ast.SourceFile) bool,
	collect func(context.Context, *ast.SourceFile) []*ast.Diagnostic,
) []*ast.Diagnostic {
	if len(files) == 0 || (ctx != nil && ctx.Err() != nil) {
		return nil
	}
	hasEligible := false
	for _, sf := range files {
		if skip == nil || !skip(sf) {
			hasEligible = true
			break
		}
	}
	if !hasEligible {
		return nil
	}
	v := p.view.Load()
	if v == nil {
		v = p.initOrLoadView()
	}
	slotCount := max(1, len(v.slots))
	if slotCount <= 1 || p.program.SingleThreaded() {
		var perFile [][]*ast.Diagnostic
		for _, sf := range files {
			if ctx != nil && ctx.Err() != nil {
				return nil
			}
			if skip != nil && skip(sf) {
				continue
			}
			if diags := collect(ctx, sf); len(diags) > 0 {
				perFile = append(perFile, diags)
			}
		}
		return compiler.SortAndDeduplicateDiagnostics(slices.Concat(perFile...))
	}
	perFile := make([][]*ast.Diagnostic, len(files))
	type indexedFile struct {
		index int
		file  *ast.SourceFile
	}
	groups := make([][]indexedFile, slotCount)
	for i, sf := range files {
		if skip != nil && skip(sf) {
			continue
		}
		idx := 0
		if v.fileAssociations != nil {
			if mapped, ok := v.fileAssociations[sf]; ok && mapped >= 0 && mapped < slotCount {
				idx = mapped
			}
		}
		groups[idx] = append(groups[idx], indexedFile{index: i, file: sf})
	}
	wg := core.NewWorkGroup(0)
	for _, group := range groups {
		if len(group) == 0 {
			continue
		}
		bucket := group
		wg.Queue(func() {
			for _, item := range bucket {
				if ctx != nil && ctx.Err() != nil {
					return
				}
				perFile[item.index] = collect(ctx, item.file)
			}
		})
	}
	wg.RunAndWait()
	if ctx != nil && ctx.Err() != nil {
		return nil
	}
	return compiler.SortAndDeduplicateDiagnostics(slices.Concat(perFile...))
}

// ShrinkToAnchor retains only anchor's checker slot, retiring global
// diagnostics from dropped checkers so non-anchor checkers and fileAssociations
// become immediately GC-eligible before JS plugin execution.
func (p *reclaimableCheckerPool) ShrinkToAnchor(anchor *ast.SourceFile) {
	p.initMu.Lock()
	defer p.initMu.Unlock()

	v := p.view.Load()
	if v == nil {
		if p.configuredCount > 1 {
			p.configuredCount = 1
		}
		p.targetPaths = nil
		return
	}
	if len(v.slots) <= 1 {
		return
	}

	for _, slot := range v.slots {
		slot.mu.Lock()
	}
	anchorIdx := 0
	if anchor != nil && v.fileAssociations != nil {
		if mapped, ok := v.fileAssociations[anchor]; ok && mapped >= 0 && mapped < len(v.slots) {
			anchorIdx = mapped
		}
	}
	retired := slices.Clone(v.retiredGlobals)
	for i, slot := range v.slots {
		if i != anchorIdx {
			retired = append(retired, slot.checker.GetGlobalDiagnostics()...)
		}
	}
	if len(retired) > 0 {
		retired = compiler.SortAndDeduplicateDiagnostics(retired)
	}
	p.configuredCount = 1
	p.targetPaths = nil
	p.view.Store(&checkerPoolView{
		slots:          []*checkerSlot{v.slots[anchorIdx]},
		retiredGlobals: retired,
	})
	for i := len(v.slots) - 1; i >= 0; i-- {
		v.slots[i].mu.Unlock()
	}
}

func (p *reclaimableCheckerPool) initOrLoadView() *checkerPoolView {
	p.initMu.Lock()
	defer p.initMu.Unlock()

	if v := p.view.Load(); v != nil {
		return v
	}
	files := p.program.SourceFiles()
	checkerCount := max(1, min(p.configuredCount, max(1, len(files)), maxExplicitCheckers))
	if p.program.SingleThreaded() {
		checkerCount = 1
	}
	slots := make([]*checkerSlot, checkerCount)
	wg := core.NewWorkGroup(core.WorkGroupConcurrency(p.program.SingleThreaded() || checkerCount == 1))
	for i := range checkerCount {
		slot := &checkerSlot{}
		slot.unlock = func() {
			defer slot.mu.Unlock()
			// A canceled tsgo checker is permanently tainted (subsequent
			// checkNotCanceled calls panic), so replace it before releasing.
			if slot.checker != nil && slot.checker.WasCanceled() {
				slot.checker, _ = checker.NewChecker(p.program, nil)
			}
		}
		slots[i] = slot
		wg.Queue(func() {
			// Ignore checker.NewChecker's returned internal mutex: EmitResolver
			// locks &c.mu internally during GetDeclarationDiagnostics while
			// newEmitHost holds the pool lease, so slot locks must be distinct.
			slot.checker, _ = checker.NewChecker(p.program, nil)
		})
	}
	wg.RunAndWait()

	var fileAssociations map[*ast.SourceFile]int
	if checkerCount > 1 && len(files) > 0 {
		targetFiles := p.resolveTargetSourceFiles(files)
		if p.fullProgram {
			var isDeclarationEligible func(*ast.SourceFile) bool
			if opts := p.program.Options(); opts != nil && opts.GetEmitDeclarations() {
				isDeclarationEligible = func(sf *ast.SourceFile) bool {
					return isDeclarationDiagnosticEligible(p.program, sf)
				}
			}
			fileAssociations = partitionFullProgramFilesBySyntaxWeight(
				files,
				checkerCount,
				targetFiles,
				func(sf *ast.SourceFile) bool {
					return sf != nil && !p.program.SkipTypeChecking(sf, false)
				},
				isDeclarationEligible,
			)
		} else {
			var isTarget func(*ast.SourceFile) bool
			if len(targetFiles) > 0 {
				isTarget = func(sf *ast.SourceFile) bool {
					_, ok := targetFiles[sf]
					return ok
				}
			}
			fileAssociations = partitionFilesBySyntaxWeight(files, checkerCount, isTarget)
		}
	}
	p.targetPaths = nil
	v := &checkerPoolView{
		slots:            slots,
		fileAssociations: fileAssociations,
	}
	p.view.Store(v)
	return v
}

func (p *reclaimableCheckerPool) resolveTargetSourceFiles(files []*ast.SourceFile) map[*ast.SourceFile]struct{} {
	if len(p.targetPaths) == 0 {
		return nil
	}
	cwd := p.program.GetCurrentDirectory()
	fsys := p.program.Host().FS()
	caseSensitivity := tspath.CaseSensitive
	if fsys != nil {
		caseSensitivity = fsys.CaseSensitivity()
	}
	targetFiles := make(map[*ast.SourceFile]struct{}, len(p.targetPaths))
	var unmatched []string
	for _, rawPath := range p.targetPaths {
		if rawPath == "" {
			continue
		}
		rooted, ok := tryToRootedPath(rawPath, cwd)
		if !ok {
			unmatched = append(unmatched, tspath.GetNormalizedAbsolutePath(rawPath, cwd))
			continue
		}
		if sf := p.program.GetSourceFileByPath(caseSensitivity.PathKey(rooted)); sf != nil {
			targetFiles[sf] = struct{}{}
		} else {
			unmatched = append(unmatched, rooted.AsString())
		}
	}
	if len(unmatched) > 0 && fsys != nil {
		sourceByCanonical := make(map[string]*ast.SourceFile, len(files))
		for _, sf := range files {
			cid := rootFileCanonicalPathID(sf.FileName().AsString(), fsys, caseSensitivity)
			if existing := sourceByCanonical[cid]; existing == nil || sf.FileName() < existing.FileName() {
				sourceByCanonical[cid] = sf
			}
		}
		for _, normalized := range unmatched {
			if sf := sourceByCanonical[rootFileCanonicalPathID(normalized, fsys, caseSensitivity)]; sf != nil {
				targetFiles[sf] = struct{}{}
			}
		}
	}
	return targetFiles
}

func fileSyntaxWeight(file *ast.SourceFile) int64 {
	return int64(max(1, file.NodeCount+len(file.Text())/syntaxTextWeightDivisor))
}

// isDeclarationDiagnosticEligible matches TypeScript's getDeclarationDiagnostics
// eligibility (sourceFileMayBeEmitted && !ast.IsJsonSourceFile when
// GetEmitDeclarations is enabled), including // @ts-nocheck implementation files
// that skip semantic checking but still undergo declaration checking.
func isDeclarationDiagnosticEligible(raw *compiler.Program, file *ast.SourceFile) bool {
	if raw == nil || file == nil || file.IsDeclarationFile || ast.IsJsonSourceFile(file) {
		return false
	}
	opts := raw.Options()
	if opts == nil || !opts.GetEmitDeclarations() {
		return false
	}
	if opts.NoEmitForJsFiles.IsTrue() && ast.IsSourceFileJS(file) {
		return false
	}
	if raw.IsSourceFileFromExternalLibrary(file) {
		return false
	}
	sourcePath := file.PathKey()
	if canonical := file.CanonicalSourceFile(); canonical != nil {
		sourcePath = canonical.PathKey()
	}
	return raw.GetProjectReferenceFromSource(sourcePath) == nil
}

type weightedSourceFile struct {
	file          *ast.SourceFile
	weight        int64
	originalIndex int
}

// partitionFullProgramFilesBySyntaxWeight assigns full-program files across
// checker slots via cumulative Graham LPT in phase-priority order:
//  1. bound lint targets (targetBucket)
//  2. semantically checked declaration-eligible files (checkedDeclBucket)
//  3. remaining declaration-eligible files that skip semantic checks, such as
//     // @ts-nocheck sources (declarationBucket)
//  4. remaining semantically checked non-declaration files, such as checked
//     .d.ts and default libraries (checkedOtherBucket)
//
// When declaration emission is disabled (isDeclarationEligible == nil), buckets
// 2 and 3 are empty and all remaining checked files balance together in bucket 4.
func partitionFullProgramFilesBySyntaxWeight(
	files []*ast.SourceFile,
	checkerCount int,
	targetFiles map[*ast.SourceFile]struct{},
	isChecked func(*ast.SourceFile) bool,
	isDeclarationEligible func(*ast.SourceFile) bool,
) map[*ast.SourceFile]int {
	var (
		targetBucket       []*ast.SourceFile
		checkedDeclBucket  []*ast.SourceFile
		declarationBucket  []*ast.SourceFile
		checkedOtherBucket []*ast.SourceFile
	)
	if len(targetFiles) > 0 {
		targetBucket = make([]*ast.SourceFile, 0, len(targetFiles))
	}
	for _, file := range files {
		if file == nil {
			continue
		}
		if len(targetFiles) > 0 {
			if _, ok := targetFiles[file]; ok {
				targetBucket = append(targetBucket, file)
				continue
			}
		}
		checked := isChecked != nil && isChecked(file)
		declEligible := isDeclarationEligible != nil && isDeclarationEligible(file)
		switch {
		case checked && declEligible:
			checkedDeclBucket = append(checkedDeclBucket, file)
		case declEligible:
			declarationBucket = append(declarationBucket, file)
		case checked:
			checkedOtherBucket = append(checkedOtherBucket, file)
		}
	}
	totalAssigned := len(targetBucket) + len(checkedDeclBucket) + len(declarationBucket) + len(checkedOtherBucket)
	if totalAssigned == 0 {
		return partitionFilesBySyntaxWeight(files, checkerCount, nil)
	}
	associations := make(map[*ast.SourceFile]int, totalAssigned)
	slotWeights := make([]int64, checkerCount)
	assignWeightedBucket(associations, slotWeights, targetBucket)
	assignWeightedBucket(associations, slotWeights, checkedDeclBucket)
	assignWeightedBucket(associations, slotWeights, declarationBucket)
	assignWeightedBucket(associations, slotWeights, checkedOtherBucket)
	return associations
}

// assignWeightedBucket assigns files to checker slots using deterministic
// Longest Processing Time first (Graham LPT) greedy min-load scheduling,
// accumulating assigned weights into slotWeights so subsequent buckets balance
// combined load across all checkers.
func assignWeightedBucket(
	associations map[*ast.SourceFile]int,
	slotWeights []int64,
	files []*ast.SourceFile,
) {
	if len(files) == 0 || len(slotWeights) == 0 {
		return
	}
	items := make([]weightedSourceFile, len(files))
	for i, file := range files {
		items[i] = weightedSourceFile{
			file:          file,
			weight:        fileSyntaxWeight(file),
			originalIndex: i,
		}
	}
	slices.SortFunc(items, func(a, b weightedSourceFile) int {
		if c := cmp.Compare(b.weight, a.weight); c != 0 {
			return c
		}
		return cmp.Compare(a.originalIndex, b.originalIndex)
	})
	for _, item := range items {
		bestSlot := 0
		bestWeight := slotWeights[0]
		for slot := 1; slot < len(slotWeights); slot++ {
			if slotWeights[slot] < bestWeight {
				bestWeight = slotWeights[slot]
				bestSlot = slot
			}
		}
		associations[item.file] = bestSlot
		slotWeights[bestSlot] += item.weight
	}
}

func partitionFilesBySyntaxWeight(
	files []*ast.SourceFile,
	checkerCount int,
	isTarget func(*ast.SourceFile) bool,
) map[*ast.SourceFile]int {
	var (
		primaryBucket []*ast.SourceFile
		restBucket    []*ast.SourceFile
	)
	if isTarget != nil {
		for _, file := range files {
			if file == nil {
				continue
			}
			if isTarget(file) {
				primaryBucket = append(primaryBucket, file)
			} else {
				restBucket = append(restBucket, file)
			}
		}
	}
	if len(primaryBucket) == 0 {
		restBucket = restBucket[:0]
		for _, file := range files {
			if file == nil {
				continue
			}
			if !file.IsDeclarationFile {
				primaryBucket = append(primaryBucket, file)
			} else {
				restBucket = append(restBucket, file)
			}
		}
		if len(primaryBucket) == 0 {
			primaryBucket = restBucket
			restBucket = nil
		}
	}
	associations := make(map[*ast.SourceFile]int, len(primaryBucket)+len(restBucket))
	slotWeights := make([]int64, checkerCount)
	assignWeightedBucket(associations, slotWeights, primaryBucket)
	assignWeightedBucket(associations, slotWeights, restBucket)
	return associations
}
