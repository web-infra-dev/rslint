package program

import (
	"context"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
)

const (
	DefaultMaxCheckers             = 4
	MaxExplicitCheckers            = 256
	SyntaxTextWeightDivisor        = 100
	CheckerSyntaxWeightPerFileUnit = 2_000
	checkerBaseMemoryBytes         = 32 << 20 // 32 MiB baseline per checker
	checkerMemoryBytesPerGraphUnit = 48 << 10 // 48 KiB per graph unit (incl. GC headroom)
)

// ReclaimableCheckerPool is the optional compiler.CheckerPool capability
// implemented by internal/program/checkerpool. Program interacts with it
// through this interface so the core program facade stays decoupled from
// checker-pool sizing, FENNEL partitioning, and sysmem probing.
type ReclaimableCheckerPool interface {
	compiler.CheckerPool
	ConfigureBoundTargets(targetCount int, targetPaths []string)
	CheckerCount() int
	HasInitializedView() bool
	CheckerSlotForFile(file *ast.SourceFile) int
	GetGlobalDiagnostics() []*ast.Diagnostic
	PrewarmNoEmitCheckers(ctx context.Context, maxWorkers ...int)
	CollectGroupedFileDiagnostics(
		ctx context.Context,
		files []*ast.SourceFile,
		skip func(file *ast.SourceFile) bool,
		collect func(ctx context.Context, file *ast.SourceFile) []*ast.Diagnostic,
		maxWorkers ...int,
	) []*ast.Diagnostic
	ShrinkToAnchor(anchor *ast.SourceFile) (slotsDropped int, materializedDropped int)
	EnableNativeShardReclamation()
	ReclaimShardChecker(file *ast.SourceFile) bool
	CachedGraphWeight(compute func() int64) int64
}

// FileSyntaxWeight returns the syntax-weight units used by checker-pool sizing
// and FENNEL partitioning for file.
func FileSyntaxWeight(file *ast.SourceFile) int64 {
	return int64(max(1, file.NodeCount+len(file.Text())/SyntaxTextWeightDivisor))
}

// SumFileSyntaxWeight sums FileSyntaxWeight across all non-nil files.
func SumFileSyntaxWeight(files []*ast.SourceFile) int64 {
	var total int64
	for _, sf := range files {
		if sf != nil {
			total += FileSyntaxWeight(sf)
		}
	}
	return total
}

// EstimatedPerCheckerBytes returns the estimated memory cost of a single
// TypeScript checker instance for a program of effectiveGraphUnits size.
func EstimatedPerCheckerBytes(effectiveGraphUnits int64) uint64 {
	units := uint64(max(int64(1), effectiveGraphUnits))
	return uint64(checkerBaseMemoryBytes) + units*uint64(checkerMemoryBytesPerGraphUnit)
}

// EstimatedCheckerMemoryBytes returns the estimated per-checker memory cost
// and planned checker count for p using the same graph-unit cost model as
// checkerpool's memory sizing, without instantiating checkers. Returns (0, 0)
// when p cannot provide type checkers.
func EstimatedCheckerMemoryBytes(p *Program) (perCheckerBytes uint64, checkerCount int) {
	if !p.IsValid() || !p.CanProvideProgramDiagnostics() {
		return 0, 0
	}
	files := p.SourceFiles()
	effectiveFiles := max(1, len(files))
	checkerCount = p.ConfiguredCheckerCount()
	if checkerCount <= 0 {
		checkerCount = DefaultMaxCheckers
	}
	checkerCount = max(1, min(checkerCount, effectiveFiles, MaxExplicitCheckers))
	effectiveGraphUnits := int64(effectiveFiles)
	var graphWeight int64
	if backend, ok := p.types.(*compilerBackend); ok && backend != nil {
		if rp, ok := backend.raw.GetCheckerPool().(ReclaimableCheckerPool); ok {
			graphWeight = rp.CachedGraphWeight(func() int64 {
				return SumFileSyntaxWeight(files)
			})
		} else {
			graphWeight = SumFileSyntaxWeight(files)
		}
	} else {
		graphWeight = SumFileSyntaxWeight(files)
	}
	if graphWeight > 0 {
		effectiveGraphUnits = max(effectiveGraphUnits, graphWeight/CheckerSyntaxWeightPerFileUnit)
	}
	return EstimatedPerCheckerBytes(effectiveGraphUnits), checkerCount
}
