package program

import (
	"cmp"
	"context"
	"math"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/utils/sysmem"
)

const (
	defaultMaxCheckers               = 4
	defaultMaxConcurrentPrograms     = 4
	constrainedMaxConcurrentPrograms = 2
	minTargetsPerChecker             = 16
	largeGraphTargetsPerChecker      = 64
	checkerGrainRampStartFiles       = 4_000
	checkerGrainRampEndFiles         = 20_000
	maxExplicitCheckers              = 256
	syntaxTextWeightDivisor          = 100
	checkerSyntaxWeightPerFileUnit   = 2_000
	checkerBaseMemoryBytes           = 32 << 20 // 32 MiB baseline per checker
	checkerMemoryBytesPerGraphUnit   = 48 << 10 // 48 KiB per graph unit (incl. GC headroom)
	checkerDefaultMemoryBytes     = 8 << 30
	checkerConstrainedMemoryBytes = 4 << 30
)

var checkerPoolMemoryLimit = sysmem.EffectiveMemoryLimit

// MaxConcurrentProgramsForResources returns the maximum number of resident
// typed TypeScript Programs admitted concurrently for the given memory and CPU
// limits. Constrained containers (<= 4 GiB or unresolved cgroup limits) stay at
// 2, standard 8 GiB / unknown hosts stay at 4, and higher-RAM hosts grow
// smoothly as 4 * (M / 8 GiB)^(1/4) bounded by gomaxprocs with no hardcoded
// upper tier—expanding concurrency on large multi-core servers without piling
// redundant small Program ASTs in memory.
func MaxConcurrentProgramsForResources(limit sysmem.MemoryLimit, gomaxprocs int) int {
	cpuCap := max(1, gomaxprocs)
	if limit.UnresolvedConstraint || (limit.Known && limit.Bytes <= checkerConstrainedMemoryBytes) {
		return min(cpuCap, constrainedMaxConcurrentPrograms)
	}
	if !limit.Known || limit.Bytes <= checkerDefaultMemoryBytes {
		return min(cpuCap, defaultMaxConcurrentPrograms)
	}
	scale := math.Sqrt(math.Sqrt(float64(limit.Bytes) / float64(checkerDefaultMemoryBytes)))
	slots := int(float64(defaultMaxConcurrentPrograms) * scale)
	return min(cpuCap, max(defaultMaxConcurrentPrograms, slots))
}

// MemoryLimitCache lazily probes sysmem.EffectiveMemoryLimit at most once
// across multiple checker-pool sizing decisions in the same load or build,
// and optionally shares the planned concurrent-Program count so N concurrent
// Programs divide the process checker budget instead of each assuming the full
// solo ceiling.
type MemoryLimitCache struct {
	once               sync.Once
	limit              sysmem.MemoryLimit
	concurrentPrograms atomic.Int32
}

// Get returns the cached effective memory limit, probing at most once.
func (c *MemoryLimitCache) Get() sysmem.MemoryLimit {
	if c == nil {
		return checkerPoolMemoryLimit()
	}
	c.once.Do(func() {
		c.limit = checkerPoolMemoryLimit()
	})
	return c.limit
}

// SetConcurrentPrograms records how many configured Programs may execute
// concurrently under this cache so maxCheckersForMemory divides the process
// checker budget across up to min(count, MaxConcurrentProgramsForResources).
func (c *MemoryLimitCache) SetConcurrentPrograms(count int) {
	if c == nil {
		return
	}
	c.concurrentPrograms.Store(int32(max(1, count)))
}

// ConcurrentPrograms returns the recorded concurrent-Program hint (>= 1).
func (c *MemoryLimitCache) ConcurrentPrograms() int {
	if c == nil {
		return 1
	}
	return max(1, int(c.concurrentPrograms.Load()))
}

// PlannedCheckerCount returns the checker-pool size for a TypeScript Program,
// right-sizing by active target demand, CPU budget (GOMAXPROCS), and effective
// memory ceiling (sysmem.EffectiveMemoryLimit) so constrained containers never
// over-allocate checkers while large workstations can scale smoothly across
// large module graphs. Explicit compilerOptions overrides are honored within
// [1, min(fileCount, 256)].
func PlannedCheckerCount(
	singleThreaded bool,
	targetCount int,
	fileCount int,
	options *core.CompilerOptions,
) int {
	return PlannedCheckerCountWithMemoryCache(singleThreaded, targetCount, fileCount, options, nil)
}

// PlannedCheckerCountWithMemoryCache is like PlannedCheckerCount, reusing cache
// so a multi-project load probes sysmem.EffectiveMemoryLimit at most once (and
// zero times when the checker count is predetermined).
func PlannedCheckerCountWithMemoryCache(
	singleThreaded bool,
	targetCount int,
	fileCount int,
	options *core.CompilerOptions,
	cache *MemoryLimitCache,
) int {
	return plannedCheckerCountLazy(
		singleThreaded,
		targetCount,
		0,
		fileCount,
		0,
		options,
		runtime.GOMAXPROCS(0),
		cache.ConcurrentPrograms(),
		cache.Get,
	)
}

// PlannedCheckerCountForResources returns the checker-pool size using the
// caller-supplied CPU and memory ceilings without probing host globals.
func PlannedCheckerCountForResources(
	singleThreaded bool,
	targetCount int,
	fileCount int,
	options *core.CompilerOptions,
	gomaxprocs int,
	memLimit sysmem.MemoryLimit,
) int {
	return PlannedCheckerCountForResourcesWithConcurrency(
		singleThreaded,
		targetCount,
		fileCount,
		options,
		gomaxprocs,
		memLimit,
		1,
	)
}

// PlannedCheckerCountForResourcesWithConcurrency returns the checker-pool size
// using caller-supplied CPU, memory, and concurrent-Program ceilings without
// probing host globals.
func PlannedCheckerCountForResourcesWithConcurrency(
	singleThreaded bool,
	targetCount int,
	fileCount int,
	options *core.CompilerOptions,
	gomaxprocs int,
	memLimit sysmem.MemoryLimit,
	concurrentPrograms int,
) int {
	return plannedCheckerCountLazy(
		singleThreaded,
		targetCount,
		0,
		fileCount,
		0,
		options,
		gomaxprocs,
		concurrentPrograms,
		func() sysmem.MemoryLimit { return memLimit },
	)
}

func plannedCheckerCount(
	singleThreaded bool,
	targetCount int,
	targetWeight int64,
	fileCount int,
	graphWeight int64,
	options *core.CompilerOptions,
	gomaxprocs int,
	memLimit sysmem.MemoryLimit,
) int {
	return plannedCheckerCountLazy(
		singleThreaded,
		targetCount,
		targetWeight,
		fileCount,
		graphWeight,
		options,
		gomaxprocs,
		1,
		func() sysmem.MemoryLimit { return memLimit },
	)
}

func plannedCheckerCountLazy(
	singleThreaded bool,
	targetCount int,
	targetWeight int64,
	fileCount int,
	graphWeight int64,
	options *core.CompilerOptions,
	gomaxprocs int,
	concurrentPrograms int,
	resolveMemLimit func() sysmem.MemoryLimit,
) int {
	if singleThreaded {
		return 1
	}
	effectiveFiles := max(1, fileCount)
	if options != nil && options.Checkers != nil {
		return max(1, min(*options.Checkers, effectiveFiles, maxExplicitCheckers))
	}
	cpuCap := max(1, gomaxprocs)
	if cpuCap <= 1 || effectiveFiles <= 1 || targetCount == 1 {
		return 1
	}
	effectiveGraphUnits := int64(effectiveFiles)
	if graphWeight > 0 {
		effectiveGraphUnits = max(effectiveGraphUnits, graphWeight/checkerSyntaxWeightPerFileUnit)
	}
	grain := checkerTargetGrain(effectiveGraphUnits)

	effectiveDemand := max(1, targetCount)
	if targetWeight > 0 {
		if weightedTargets := int(targetWeight / checkerSyntaxWeightPerFileUnit); weightedTargets > effectiveDemand {
			effectiveDemand = weightedTargets
		}
	}
	maxWithoutMem := min(defaultMaxCheckers, cpuCap, effectiveFiles)
	if targetCount > 0 {
		maxWithoutMem = min(maxWithoutMem, targetCount)
	}
	wanted := (effectiveDemand + grain - 1) / grain
	if wanted <= 1 || maxWithoutMem <= 1 {
		return 1
	}
	var memLimit sysmem.MemoryLimit
	if resolveMemLimit != nil {
		memLimit = resolveMemLimit()
	} else {
		memLimit = checkerPoolMemoryLimit()
	}
	activePrograms := 1
	if concurrentPrograms > 1 {
		activePrograms = min(concurrentPrograms, MaxConcurrentProgramsForResources(memLimit, cpuCap))
	}
	memCap := maxCheckersForMemory(memLimit, effectiveGraphUnits, activePrograms)
	return max(1, min(wanted, maxWithoutMem, memCap))
}

func checkerEffectiveMemoryBytes(limit sysmem.MemoryLimit) uint64 {
	switch {
	case limit.UnresolvedConstraint:
		memBytes := uint64(checkerConstrainedMemoryBytes)
		if limit.Known && limit.Bytes > 0 && limit.Bytes < memBytes {
			memBytes = limit.Bytes
		}
		return memBytes
	case limit.Known && limit.Bytes > 0:
		return limit.Bytes
	case limit.Known:
		return checkerConstrainedMemoryBytes
	default:
		return checkerDefaultMemoryBytes
	}
}

func estimatedPerCheckerBytes(effectiveGraphUnits int64) uint64 {
	units := uint64(max(int64(1), effectiveGraphUnits))
	return uint64(checkerBaseMemoryBytes) + units*uint64(checkerMemoryBytesPerGraphUnit)
}

// CheckerMemoryBudgetBytes returns the concurrent process working-set budget
// used for checker admission and Program scheduling.
//
// At or below 8 GiB (including constrained containers and unknown-memory hosts),
// the budget is strictly 25% of effective memory (memBytes/4). Above 8 GiB, it
// grows smoothly and concavely as 2 GiB * cbrt(memBytes / 8 GiB) with no
// hardcoded upper cliff—keeping workstation peak RSS bounded while still
// scaling cleanly on large build servers.
//
// Admission controllers apply this budget to concurrently executing
// checker-using work; callers that retain prepared Programs across phases
// (such as phased autofix rounds) keep those retained pools outside the
// completed phase's active reservation.
func CheckerMemoryBudgetBytes(limit sysmem.MemoryLimit) uint64 {
	memBytes := checkerEffectiveMemoryBytes(limit)
	if memBytes <= checkerDefaultMemoryBytes {
		return memBytes / 4
	}
	const anchorBudget = float64(checkerDefaultMemoryBytes / 4)
	scale := math.Cbrt(float64(memBytes) / float64(checkerDefaultMemoryBytes))
	return uint64(anchorBudget * scale)
}

// EstimatedCheckerMemoryBytes returns the estimated per-checker memory cost
// and planned checker count for p using the same graph-unit cost model as
// maxCheckersForMemory, without instantiating checkers. Returns (0, 0) when p
// cannot provide type checkers.
func EstimatedCheckerMemoryBytes(p *Program) (perCheckerBytes uint64, checkerCount int) {
	if !p.IsValid() || !p.CanProvideProgramDiagnostics() {
		return 0, 0
	}
	files := p.SourceFiles()
	effectiveFiles := max(1, len(files))
	checkerCount = p.ConfiguredCheckerCount()
	if checkerCount <= 0 {
		checkerCount = defaultMaxCheckers
	}
	checkerCount = max(1, min(checkerCount, effectiveFiles, maxExplicitCheckers))
	effectiveGraphUnits := int64(effectiveFiles)
	hasGraphWeight := false
	var graphWeight int64
	if backend, ok := p.types.(*compilerBackend); ok && backend != nil {
		if pool, ok := backend.raw.GetCheckerPool().(*reclaimableCheckerPool); ok && pool != nil {
			pool.initMu.Lock()
			hasGraphWeight = pool.hasGraphWeight
			graphWeight = pool.graphWeight
			pool.initMu.Unlock()
		}
	}
	if !hasGraphWeight {
		graphWeight = sumFileSyntaxWeight(files)
	}
	if graphWeight > 0 {
		effectiveGraphUnits = max(effectiveGraphUnits, graphWeight/checkerSyntaxWeightPerFileUnit)
	}
	return estimatedPerCheckerBytes(effectiveGraphUnits), checkerCount
}

func maxCheckersForMemory(limit sysmem.MemoryLimit, effectiveGraphUnits int64, concurrentPrograms int) int {
	perCheckerBytes := estimatedPerCheckerBytes(effectiveGraphUnits)
	// Divide the linear 25% host memory share across active concurrent Programs
	// (capped at CheckerMemoryBudgetBytes so a single pool never exceeds the
	// concurrent process budget). On <= 8 GiB containers this equals
	// CheckerMemoryBudgetBytes/activePrograms; on high-RAM workstations it
	// avoids double-penalizing large critical-path projects in mixed monorepos
	// while programAdmission.acquireCheckerMemory still enforces the unified
	// concurrent CheckerMemoryBudgetBytes at runtime.
	linearShare := (checkerEffectiveMemoryBytes(limit) / 4) / uint64(max(1, concurrentPrograms))
	checkerBudget := min(CheckerMemoryBudgetBytes(limit), linearShare)
	return max(1, int(min(uint64(defaultMaxCheckers), checkerBudget/perCheckerBytes)))
}

func checkerTargetGrain(effectiveGraphUnits int64) int {
	if effectiveGraphUnits <= checkerGrainRampStartFiles {
		return minTargetsPerChecker
	}
	if effectiveGraphUnits >= checkerGrainRampEndFiles {
		return largeGraphTargetsPerChecker
	}
	span := int64(largeGraphTargetsPerChecker - minTargetsPerChecker)
	rangeFiles := int64(checkerGrainRampEndFiles - checkerGrainRampStartFiles)
	return minTargetsPerChecker + int((effectiveGraphUnits-checkerGrainRampStartFiles)*span/rangeFiles)
}

// NewReclaimableCheckerPoolFactory returns a CreateCheckerPool callback for
// one-shot lint Programs that right-sizes checker count to targetCount and
// target syntax weight, balances multi-checker slots across targetPaths via
// deterministic Graham LPT, and supports post-native ShrinkToAnchor reclamation.
func NewReclaimableCheckerPoolFactory(targetCount int, targetPaths []string) func(*compiler.Program) compiler.CheckerPool {
	return NewRightSizedCheckerPoolFactory(targetCount, targetPaths, true)
}

// NewRightSizedCheckerPoolFactory returns a CreateCheckerPool callback that
// right-sizes checker count to targetCount and active syntax weight.
// When allowShrink is false (for example on multi-round --fix builds),
// ShrinkToAnchor is a no-op while checker allocation still scales to targets.
func NewRightSizedCheckerPoolFactory(targetCount int, targetPaths []string, allowShrink bool) func(*compiler.Program) compiler.CheckerPool {
	return NewRightSizedCheckerPoolFactoryWithMemoryCache(targetCount, targetPaths, allowShrink, nil)
}

// NewRightSizedCheckerPoolFactoryWithMemoryCache is like
// NewRightSizedCheckerPoolFactory, sharing memCache across programs in the same
// load or build.
func NewRightSizedCheckerPoolFactoryWithMemoryCache(
	targetCount int,
	targetPaths []string,
	allowShrink bool,
	memCache *MemoryLimitCache,
) func(*compiler.Program) compiler.CheckerPool {
	copiedPaths := slices.Clone(targetPaths)
	return func(raw *compiler.Program) compiler.CheckerPool {
		transferred := copiedPaths
		copiedPaths = nil
		files := raw.SourceFiles()
		opts := raw.Options()
		gomaxprocs := runtime.GOMAXPROCS(0)
		var graphWeight int64
		hasGraphWeight := false
		var targetWeight int64
		// Skip scanning the full source graph and resolving target weights when
		// the checker count is already predetermined (single-threaded, explicit
		// Checkers override, GOMAXPROCS<=1, or <=1 target file).
		if !raw.SingleThreaded() && (opts == nil || opts.Checkers == nil) && gomaxprocs > 1 && targetCount > 1 && len(files) > 1 {
			graphWeight = sumFileSyntaxWeight(files)
			hasGraphWeight = true
			targetWeight = sumDirectTargetSyntaxWeight(raw, transferred)
		}
		if memCache == nil {
			memCache = &MemoryLimitCache{}
		}
		count := plannedCheckerCountLazy(
			raw.SingleThreaded(),
			targetCount,
			targetWeight,
			len(files),
			graphWeight,
			opts,
			gomaxprocs,
			memCache.ConcurrentPrograms(),
			memCache.Get,
		)
		pool := newReclaimableCheckerPool(raw, count, transferred, allowShrink, memCache)
		pool.graphWeight = graphWeight
		pool.hasGraphWeight = hasGraphWeight
		return pool
	}
}

// NewFullProgramReclaimableCheckerPoolFactory returns a CreateCheckerPool
// callback for one-shot full-program checking (--type-check / --type-check-only).
func NewFullProgramReclaimableCheckerPoolFactory(minDemand int) func(*compiler.Program) compiler.CheckerPool {
	return NewFullProgramRightSizedCheckerPoolFactoryWithMemoryCache(minDemand, true, nil)
}

// NewFullProgramRightSizedCheckerPoolFactoryWithMemoryCache returns a
// CreateCheckerPool callback for full-program checking (--type-check /
// --type-check-only), sharing memCache across programs in the same load or
// build. Demand is floored at max(minDemand, directRoots, checkedFiles) and
// their syntax weight so checker count scales accurately for tiny subprojects,
// giant-file projects, and thin-root projects with many transitive checked
// files. Bound lint targets configured via ConfigureBoundTargets and remaining
// semantically checked or declaration-eligible files are partitioned via
// deterministic Graham LPT using separate per-phase weight vectors (lint,
// semantic, declaration) so each file only contributes load to the passes that
// process it.
func NewFullProgramRightSizedCheckerPoolFactoryWithMemoryCache(
	minDemand int,
	allowShrink bool,
	memCache *MemoryLimitCache,
) func(*compiler.Program) compiler.CheckerPool {
	return func(raw *compiler.Program) compiler.CheckerPool {
		demand := max(0, minDemand)
		if cmd := raw.CommandLine(); cmd != nil {
			demand = max(demand, len(cmd.FileNames()))
		}
		opts := raw.Options()
		emitDeclarations := opts != nil && opts.GetEmitDeclarations()
		files := raw.SourceFiles()
		gomaxprocs := runtime.GOMAXPROCS(0)
		checkedFiles := 0
		var checkedWeight int64
		var graphWeight int64
		hasGraphWeight := false
		if !raw.SingleThreaded() && (opts == nil || opts.Checkers == nil) && gomaxprocs > 1 && len(files) > 1 {
			hasGraphWeight = true
			for _, sf := range files {
				if sf == nil {
					continue
				}
				w := fileSyntaxWeight(sf)
				graphWeight += w
				if !raw.IsSourceFileDefaultLibrary(sf.PathKey()) &&
					(!raw.SkipTypeChecking(sf, false) || (emitDeclarations && isDeclarationDiagnosticEligible(raw, sf))) {
					checkedFiles++
					checkedWeight += w
				}
			}
			demand = max(demand, checkedFiles)
		}
		if memCache == nil {
			memCache = &MemoryLimitCache{}
		}
		count := plannedCheckerCountLazy(
			raw.SingleThreaded(),
			demand,
			checkedWeight,
			len(files),
			graphWeight,
			opts,
			gomaxprocs,
			memCache.ConcurrentPrograms(),
			memCache.Get,
		)
		pool := newReclaimableCheckerPool(raw, count, nil, allowShrink, memCache)
		pool.fullProgram = true
		pool.minDemand = demand
		pool.minDemandWeight = checkedWeight
		pool.graphWeight = graphWeight
		pool.hasGraphWeight = hasGraphWeight
		return pool
	}
}

type checkerSlot struct {
	checker        *checker.Checker
	retiredGlobals []*ast.Diagnostic
	mu             sync.Mutex
	unlock         func()
}

type checkerPoolView struct {
	slots            []*checkerSlot
	fileAssociations map[*ast.SourceFile]int
	retiredGlobals   []*ast.Diagnostic
}

// reclaimableCheckerPool is a right-sized compiler.CheckerPool with zero-alloc
// checker leases, deterministic Graham LPT syntax-weight partitioning across
// selected lint targets, grouped program-wide diagnostic dispatch, and optional
// post-native ShrinkToAnchor reclamation.
type reclaimableCheckerPool struct {
	program            *compiler.Program
	initMu             sync.Mutex
	configuredCount    int
	fullProgram        bool
	allowShrink        bool
	reclaimOnShardDone atomic.Bool
	minDemand          int
	minDemandWeight    int64
	graphWeight        int64
	hasGraphWeight     bool
	memCache           *MemoryLimitCache
	targetPaths        []string
	view               atomic.Pointer[checkerPoolView]
}

var _ compiler.CheckerPool = (*reclaimableCheckerPool)(nil)

func newReclaimableCheckerPool(
	raw *compiler.Program,
	count int,
	targetPaths []string,
	allowShrink bool,
	memCache *MemoryLimitCache,
) *reclaimableCheckerPool {
	if memCache == nil {
		memCache = &MemoryLimitCache{}
	}
	return &reclaimableCheckerPool{
		program:         raw,
		configuredCount: max(1, count),
		allowShrink:     allowShrink,
		memCache:        memCache,
		targetPaths:     targetPaths,
	}
}

func (p *reclaimableCheckerPool) ConfigureBoundTargets(targetCount int, targetPaths []string) {
	p.initMu.Lock()
	defer p.initMu.Unlock()
	if p.view.Load() != nil {
		return
	}
	files := p.program.SourceFiles()
	opts := p.program.Options()
	gomaxprocs := runtime.GOMAXPROCS(0)
	demand := targetCount
	if p.fullProgram {
		demand = max(demand, p.minDemand)
	}
	var targetWeight int64
	if !p.program.SingleThreaded() && (opts == nil || opts.Checkers == nil) && gomaxprocs > 1 && demand > 1 && len(files) > 1 {
		if !p.hasGraphWeight {
			p.graphWeight = sumFileSyntaxWeight(files)
			p.hasGraphWeight = true
		}
		targetWeight = sumDirectTargetSyntaxWeight(p.program, targetPaths)
		if p.fullProgram {
			targetWeight = max(targetWeight, p.minDemandWeight)
		}
	} else if p.fullProgram {
		targetWeight = p.minDemandWeight
	}
	p.configuredCount = max(1, plannedCheckerCountLazy(
		p.program.SingleThreaded(),
		demand,
		targetWeight,
		len(files),
		p.graphWeight,
		opts,
		gomaxprocs,
		p.memCache.ConcurrentPrograms(),
		p.memCache.Get,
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
			if slot.checker == nil {
				slot.checker, _ = checker.NewChecker(p.program, nil)
			}
			return slot.checker, slot.unlock
		}
		slot.mu.Unlock()
	}
}

// EnableNativeShardReclamation opts a reclaimable pool (allowShrink == true)
// into releasing each completed native lint shard's checker as soon as that
// shard finishes its final file on pure-native one-shot runs.
func (p *reclaimableCheckerPool) EnableNativeShardReclamation() {
	if p.allowShrink {
		p.reclaimOnShardDone.Store(true)
	}
}

// ReclaimShardChecker drops the checker associated with file when native shard
// reclamation is enabled, retiring its global diagnostics so completed shard
// checker heaps become immediately GC-eligible while slower shards or sibling
// Programs still run. It reports whether a live checker instance was actually
// reclaimed. Any later GetChecker borrow on the same slot transparently
// materializes a fresh checker under slot.mu.
func (p *reclaimableCheckerPool) ReclaimShardChecker(file *ast.SourceFile) bool {
	if !p.allowShrink || !p.reclaimOnShardDone.Load() {
		return false
	}
	for {
		v := p.view.Load()
		if v == nil || len(v.slots) == 0 {
			return false
		}
		idx := 0
		if file != nil && len(v.slots) > 1 && v.fileAssociations != nil {
			if mapped, ok := v.fileAssociations[file]; ok && mapped >= 0 && mapped < len(v.slots) {
				idx = mapped
			}
		}
		slot := v.slots[idx]
		slot.mu.Lock()
		if p.view.Load() == v {
			reclaimed := false
			if slot.checker != nil {
				if globals := slot.checker.GetGlobalDiagnostics(); len(globals) > 0 {
					slot.retiredGlobals = compiler.SortAndDeduplicateDiagnostics(
						append(slot.retiredGlobals, globals...),
					)
				}
				slot.checker = nil
				reclaimed = true
			}
			slot.mu.Unlock()
			return reclaimed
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
		perChecker := make([][]*ast.Diagnostic, 0, len(v.slots)*2+1)
		if len(v.retiredGlobals) > 0 {
			perChecker = append(perChecker, v.retiredGlobals)
		}
		for _, slot := range v.slots {
			if len(slot.retiredGlobals) > 0 {
				perChecker = append(perChecker, slot.retiredGlobals)
			}
			if slot.checker != nil {
				if globals := slot.checker.GetGlobalDiagnostics(); len(globals) > 0 {
					perChecker = append(perChecker, globals)
				}
			}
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

// ShrinkToAnchor retains only anchor's checker slot when shrinking is enabled,
// retiring global diagnostics from dropped checkers so non-anchor checkers and
// fileAssociations become immediately GC-eligible before JS plugin execution.
func (p *reclaimableCheckerPool) ShrinkToAnchor(anchor *ast.SourceFile) {
	if !p.allowShrink {
		return
	}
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
			if len(slot.retiredGlobals) > 0 {
				retired = append(retired, slot.retiredGlobals...)
			}
			if slot.checker != nil {
				retired = append(retired, slot.checker.GetGlobalDiagnostics()...)
			}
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
		targetFiles := resolveTargetSourceFiles(p.program, files, p.targetPaths)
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

func resolveTargetSourceFiles(raw *compiler.Program, files []*ast.SourceFile, targetPaths []string) map[*ast.SourceFile]struct{} {
	if len(targetPaths) == 0 {
		return nil
	}
	cwd := raw.GetCurrentDirectory()
	fsys := raw.Host().FS()
	caseSensitivity := tspath.CaseSensitive
	if fsys != nil {
		caseSensitivity = fsys.CaseSensitivity()
	}
	targetFiles := make(map[*ast.SourceFile]struct{}, len(targetPaths))
	var unmatched []string
	for _, rawPath := range targetPaths {
		if rawPath == "" {
			continue
		}
		rooted, ok := tryToRootedPath(rawPath, cwd)
		if !ok {
			unmatched = append(unmatched, tspath.GetNormalizedAbsolutePath(rawPath, cwd))
			continue
		}
		if sf := raw.GetSourceFileByPath(caseSensitivity.PathKey(rooted)); sf != nil {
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

func sumFileSyntaxWeight(files []*ast.SourceFile) int64 {
	var total int64
	for _, sf := range files {
		if sf != nil {
			total += fileSyntaxWeight(sf)
		}
	}
	return total
}

// sumDirectTargetSyntaxWeight sums syntax weight for targetPaths using only
// direct SourceFile path lookups, avoiding canonical Realpath scans over
// unselected program dependencies during pool sizing.
func sumDirectTargetSyntaxWeight(raw *compiler.Program, targetPaths []string) int64 {
	if raw == nil || len(targetPaths) == 0 {
		return 0
	}
	cwd := raw.GetCurrentDirectory()
	fsys := raw.Host().FS()
	caseSensitivity := tspath.CaseSensitive
	if fsys != nil {
		caseSensitivity = fsys.CaseSensitivity()
	}
	var seen map[*ast.SourceFile]struct{}
	if len(targetPaths) > 1 {
		seen = make(map[*ast.SourceFile]struct{}, len(targetPaths))
	}
	var total int64
	for _, rawPath := range targetPaths {
		if rawPath == "" {
			continue
		}
		rooted, ok := tryToRootedPath(rawPath, cwd)
		if !ok {
			continue
		}
		sf := raw.GetSourceFileByPath(caseSensitivity.PathKey(rooted))
		if sf == nil {
			continue
		}
		if seen != nil {
			if _, dup := seen[sf]; dup {
				continue
			}
			seen[sf] = struct{}{}
		}
		total += fileSyntaxWeight(sf)
	}
	return total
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
// checker slots via deterministic Graham LPT using separate per-phase weight
// vectors (lint, semantic, declaration) so each file only counts toward the
// passes that actually process it:
//  1. bound lint targets (targetBucket) -> min lint weight, updating lint plus
//     semantic and/or declaration weights if the file participates in those passes
//  2. semantically checked declaration-eligible files (checkedDeclBucket) ->
//     min projected combined two-pass peak load (max semantic + max declaration,
//     tie-breaking on projected slot peak, then declaration and semantic weights),
//     updating both
//  3. semantically checked non-declaration files (checkedOtherBucket) ->
//     min semantic weight, updating semantic weight only
//  4. remaining declaration-eligible files that skip semantic checks, such as
//     // @ts-nocheck sources (declarationBucket) -> min declaration weight,
//     updating declaration weight only
//
// Keeping semantic and declaration weights orthogonal ensures heavy checked
// libraries (bucket 3) cannot serialize declaration checks (buckets 2/4), and
// unchecked declaration-only files (bucket 4) cannot serialize semantic checks
// (bucket 3). When declaration emission is disabled (isDeclarationEligible == nil),
// buckets 2 and 4 are empty and all remaining checked files balance in bucket 3.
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
		checkedOtherBucket []*ast.SourceFile
		declarationBucket  []*ast.SourceFile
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
		case checked:
			checkedOtherBucket = append(checkedOtherBucket, file)
		case declEligible:
			declarationBucket = append(declarationBucket, file)
		}
	}
	totalAssigned := len(targetBucket) + len(checkedDeclBucket) + len(checkedOtherBucket) + len(declarationBucket)
	if totalAssigned == 0 {
		return partitionFilesBySyntaxWeight(files, checkerCount, nil)
	}
	associations := make(map[*ast.SourceFile]int, totalAssigned)
	lintWeights := make([]int64, checkerCount)
	semanticWeights := make([]int64, checkerCount)
	declWeights := make([]int64, checkerCount)

	for _, item := range sortFilesBySyntaxWeight(targetBucket) {
		checked := isChecked != nil && isChecked(item.file)
		declEligible := isDeclarationEligible != nil && isDeclarationEligible(item.file)
		var tieBreak []int64
		switch {
		case checked:
			tieBreak = semanticWeights
		case declEligible:
			tieBreak = declWeights
		}
		slot := minWeightSlot(lintWeights, tieBreak)
		associations[item.file] = slot
		lintWeights[slot] += item.weight
		if checked {
			semanticWeights[slot] += item.weight
		}
		if declEligible {
			declWeights[slot] += item.weight
		}
	}
	for _, item := range sortFilesBySyntaxWeight(checkedDeclBucket) {
		slot := minCombinedPeakSlot(semanticWeights, declWeights, item.weight)
		associations[item.file] = slot
		semanticWeights[slot] += item.weight
		declWeights[slot] += item.weight
	}
	assignWeightedBucket(associations, semanticWeights, checkedOtherBucket)
	assignWeightedBucket(associations, declWeights, declarationBucket)
	return associations
}

func sortFilesBySyntaxWeight(files []*ast.SourceFile) []weightedSourceFile {
	if len(files) == 0 {
		return nil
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
	return items
}

func minWeightSlot(primary, secondary []int64) int {
	bestSlot := 0
	for slot := 1; slot < len(primary); slot++ {
		if primary[slot] < primary[bestSlot] ||
			(primary[slot] == primary[bestSlot] && secondary != nil && secondary[slot] < secondary[bestSlot]) {
			bestSlot = slot
		}
	}
	return bestSlot
}

// minCombinedPeakSlot chooses the slot minimizing the exact projected
// sequential two-pass peak load (max_i semanticWeights[i] + max_i declWeights[i])
// after placing a file of weight that participates in both the semantic and
// declaration passes. Ties break on the candidate slot's projected peak load
// max(semanticWeights[s]+weight, declWeights[s]+weight), then current
// declaration weight, then current semantic weight, then lowest slot index.
func minCombinedPeakSlot(semanticWeights, declWeights []int64, weight int64) int {
	if len(semanticWeights) <= 1 || len(declWeights) != len(semanticWeights) {
		return 0
	}
	curSemPeak := slices.Max(semanticWeights)
	curDeclPeak := slices.Max(declWeights)

	bestSlot := 0
	bestCombinedPeak := max(curSemPeak, semanticWeights[0]+weight) + max(curDeclPeak, declWeights[0]+weight)
	bestSlotPeak := max(semanticWeights[0]+weight, declWeights[0]+weight)
	for slot := 1; slot < len(semanticWeights); slot++ {
		nextSem := semanticWeights[slot] + weight
		nextDecl := declWeights[slot] + weight
		combinedPeak := max(curSemPeak, nextSem) + max(curDeclPeak, nextDecl)
		slotPeak := max(nextSem, nextDecl)
		if cmp.Or(
			cmp.Compare(combinedPeak, bestCombinedPeak),
			cmp.Compare(slotPeak, bestSlotPeak),
			cmp.Compare(declWeights[slot], declWeights[bestSlot]),
			cmp.Compare(semanticWeights[slot], semanticWeights[bestSlot]),
		) < 0 {
			bestSlot = slot
			bestCombinedPeak = combinedPeak
			bestSlotPeak = slotPeak
		}
	}
	return bestSlot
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
	for _, item := range sortFilesBySyntaxWeight(files) {
		slot := minWeightSlot(slotWeights, nil)
		associations[item.file] = slot
		slotWeights[slot] += item.weight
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
