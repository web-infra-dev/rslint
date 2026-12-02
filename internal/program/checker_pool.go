package program

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/core"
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
	fullProgramCheck bool,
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
	if fullProgramCheck {
		demand = max(demand, effectiveFiles)
	}
	grain, capCount := minTargetsPerChecker, defaultMaxCheckers
	if !fullProgramCheck && effectiveFiles >= largeGraphFileThreshold {
		grain, capCount = largeGraphTargetsPerChecker, largeGraphMaxCheckers
	}
	return max(1, min((max(1, demand)+grain-1)/grain, capCount, effectiveFiles))
}

// NewReclaimableCheckerPoolFactory returns a CreateCheckerPool callback for
// one-shot lint Programs that right-sizes checker count to targetCount and
// supports post-native checker reclamation.
func NewReclaimableCheckerPoolFactory(targetCount int) func(*compiler.Program) compiler.CheckerPool {
	return func(raw *compiler.Program) compiler.CheckerPool {
		count := PlannedCheckerCount(
			raw.SingleThreaded(),
			false,
			targetCount,
			len(raw.SourceFiles()),
			raw.Options(),
		)
		return newReclaimableCheckerPool(raw, count)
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
// checker leases, O(N) locality-preserving syntax-weight partitioning, and
// post-native ShrinkToAnchor / DisposeCheckers reclamation.
type reclaimableCheckerPool struct {
	program         *compiler.Program
	initMu          sync.Mutex
	configuredCount int
	view            atomic.Pointer[checkerPoolView]
}

var _ compiler.CheckerPool = (*reclaimableCheckerPool)(nil)

func newReclaimableCheckerPool(raw *compiler.Program, count int) *reclaimableCheckerPool {
	return &reclaimableCheckerPool{
		program:         raw,
		configuredCount: max(1, count),
	}
}

func noopCheckerRelease() {}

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
		if len(v.slots) == 0 {
			return nil, noopCheckerRelease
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
		if len(v.slots) == 0 {
			if len(v.retiredGlobals) == 0 {
				return nil
			}
			return compiler.SortAndDeduplicateDiagnostics(slices.Clone(v.retiredGlobals))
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
	p.view.Store(&checkerPoolView{
		slots:          []*checkerSlot{v.slots[anchorIdx]},
		retiredGlobals: retired,
	})
	for i := len(v.slots) - 1; i >= 0; i-- {
		v.slots[i].mu.Unlock()
	}
}

// DisposeCheckers releases all checker slots and fileAssociations once native
// lint and program-wide diagnostics have completed without a typed plugin session.
func (p *reclaimableCheckerPool) DisposeCheckers() {
	p.initMu.Lock()
	defer p.initMu.Unlock()

	v := p.view.Load()
	if v == nil {
		p.configuredCount = 0
		p.view.Store(&checkerPoolView{})
		return
	}
	if len(v.slots) == 0 {
		return
	}
	for _, slot := range v.slots {
		slot.mu.Lock()
	}
	p.configuredCount = 0
	p.view.Store(&checkerPoolView{})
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
	wg := core.NewWorkGroup(p.program.SingleThreaded() || checkerCount == 1)
	for i := range checkerCount {
		slot := &checkerSlot{}
		slot.unlock = slot.mu.Unlock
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
		fileAssociations = partitionFilesBySyntaxWeight(files, checkerCount)
	}
	v := &checkerPoolView{
		slots:            slots,
		fileAssociations: fileAssociations,
	}
	p.view.Store(v)
	return v
}

func fileSyntaxWeight(file *ast.SourceFile) int64 {
	return int64(max(1, file.NodeCount+len(file.Text())/syntaxTextWeightDivisor))
}

func partitionFilesBySyntaxWeight(files []*ast.SourceFile, checkerCount int) map[*ast.SourceFile]int {
	var nonDeclWeight, totalWeight int64
	for _, file := range files {
		w := fileSyntaxWeight(file)
		totalWeight += w
		if !file.IsDeclarationFile {
			nonDeclWeight += w
		}
	}
	useNonDecl := nonDeclWeight > 0
	if useNonDecl {
		totalWeight = nonDeclWeight
	}
	associations := make(map[*ast.SourceFile]int, len(files))
	slot := 0
	var slotWeight int64
	for _, file := range files {
		associations[file] = slot
		if useNonDecl && file.IsDeclarationFile {
			continue
		}
		slotWeight += fileSyntaxWeight(file)
		remainingSlots := int64(checkerCount - slot)
		if remainingSlots > 1 && slotWeight*remainingSlots >= totalWeight {
			totalWeight -= slotWeight
			slotWeight = 0
			slot++
		}
	}
	return associations
}
