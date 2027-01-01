package program

import (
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
	skewCapPeakLoadTolerancePct      = 5
	skewCapTopK                      = 32
	checkerBaseMemoryBytes           = 32 << 20 // 32 MiB baseline per checker
	checkerMemoryBytesPerGraphUnit   = 48 << 10 // 48 KiB per graph unit (incl. GC headroom)
	checkerDefaultMemoryBytes        = 8 << 30
	checkerConstrainedMemoryBytes    = 4 << 30
)

// topFileWeights tracks the top skewCapTopK individual file weights alongside
// total weight and file count in O(1) stack space with zero heap allocations,
// enabling exact discrete Graham LPT peak-load simulation for small file sets
// and tight water-fill lower bounds for larger sets in plannedCheckerCountLazy.
type topFileWeights struct {
	top   [skewCapTopK]int64
	total int64
	count int
}

func (s *topFileWeights) add(weight int64) {
	if weight <= 0 {
		return
	}
	s.total += weight
	s.count++
	if weight <= s.top[skewCapTopK-1] {
		return
	}
	i := skewCapTopK - 1
	for i > 0 && weight > s.top[i-1] {
		s.top[i] = s.top[i-1]
		i--
	}
	s.top[i] = weight
}

// estimatedLPTPeakLoad simulates exact discrete Graham LPT across the top
// min(stats.count, skewCapTopK) files onto checkers bins, then applies the
// continuous water-fill lower bound for any tail beyond skewCapTopK:
//
//	M(c) = max(B_max(c), ceil(total / c))
//
// For projects with at most skewCapTopK files, B_max(c) equals the exact
// discrete Graham LPT peak load (preserving multi-file packing collisions).
// For larger projects, any remaining weight beyond the top skewCapTopK files
// water-fills beneath B_max(c) before raising all c bins uniformly to ceil(total / c).
func estimatedLPTPeakLoad(checkers int, stats topFileWeights) int64 {
	if checkers <= 1 {
		return stats.total
	}
	k := min(stats.count, len(stats.top))
	var bins [defaultMaxCheckers]int64
	for i := range k {
		w := stats.top[i]
		if w <= 0 {
			break
		}
		if i < checkers {
			bins[i] = w
			continue
		}
		minIdx := 0
		for j := 1; j < checkers; j++ {
			if bins[j] < bins[minIdx] {
				minIdx = j
			}
		}
		bins[minIdx] += w
	}
	peak := bins[0]
	for j := 1; j < checkers; j++ {
		if bins[j] > peak {
			peak = bins[j]
		}
	}
	if stats.count <= len(stats.top) {
		return peak
	}
	avgCeil := (stats.total + int64(checkers) - 1) / int64(checkers)
	return max(peak, avgCeil)
}

// skewCappedCheckerCount returns the smallest checker count c in [1, wanted]
// whose projected LPT peak load is within skewCapPeakLoadTolerancePct% of
// wanted checkers, preventing skewed dominant-file workloads from spawning
// idle checkers that pay extra heap for negligible (<5%) speedup.
func skewCappedCheckerCount(wanted int, stats topFileWeights) int {
	if wanted <= 1 || wanted > defaultMaxCheckers || stats.total <= 0 || stats.count <= 0 {
		return wanted
	}
	wantedPeak := estimatedLPTPeakLoad(wanted, stats)
	if wantedPeak <= 0 {
		return wanted
	}
	tolerance := (wantedPeak/100)*skewCapPeakLoadTolerancePct +
		((wantedPeak%100)*skewCapPeakLoadTolerancePct)/100
	limit := wantedPeak + tolerance
	for c := 1; c < wanted; c++ {
		if estimatedLPTPeakLoad(c, stats) <= limit {
			return c
		}
	}
	return wanted
}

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
		topFileWeights{},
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
		topFileWeights{},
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
	return plannedCheckerCountWithSkew(
		singleThreaded,
		targetCount,
		targetWeight,
		topFileWeights{},
		fileCount,
		graphWeight,
		options,
		gomaxprocs,
		memLimit,
	)
}

func plannedCheckerCountWithSkew(
	singleThreaded bool,
	targetCount int,
	targetWeight int64,
	targetStats topFileWeights,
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
		targetStats,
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
	targetStats topFileWeights,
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
	upper := skewCappedCheckerCount(min(wanted, maxWithoutMem), targetStats)
	if upper <= 1 {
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
	if memCap < upper {
		return max(1, skewCappedCheckerCount(memCap, targetStats))
	}
	return max(1, upper)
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
	var pool *reclaimableCheckerPool
	if backend, ok := p.types.(*compilerBackend); ok && backend != nil {
		if rp, ok := backend.raw.GetCheckerPool().(*reclaimableCheckerPool); ok && rp != nil {
			pool = rp
			pool.initMu.Lock()
			hasGraphWeight = pool.hasGraphWeight
			graphWeight = pool.graphWeight
			pool.initMu.Unlock()
		}
	}
	if !hasGraphWeight {
		graphWeight = sumFileSyntaxWeight(files)
		if pool != nil {
			pool.initMu.Lock()
			if !pool.hasGraphWeight {
				pool.graphWeight = graphWeight
				pool.hasGraphWeight = true
			}
			pool.initMu.Unlock()
		}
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
// one-shot lint Programs that right-sizes checker count to targetCount, target
// syntax weight, and dominant-file skew, partitions multi-checker slots across
// targetPaths via weighted FENNEL import-graph locality (reducing to
// deterministic Graham LPT when no import edges exist), lazily materializes
// per-slot checkers on first borrow, and supports post-native ShrinkToAnchor
// reclamation.
func NewReclaimableCheckerPoolFactory(targetCount int, targetPaths []string) func(*compiler.Program) compiler.CheckerPool {
	return NewRightSizedCheckerPoolFactory(targetCount, targetPaths, true)
}

// NewRightSizedCheckerPoolFactory returns a CreateCheckerPool callback that
// right-sizes checker count to targetCount, active syntax weight, and
// dominant-file skew. When allowShrink is false (for example on multi-round
// --fix builds), ShrinkToAnchor is a no-op while checker allocation still
// scales to targets and materializes each slot lazily on first access.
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
		var targetStats topFileWeights
		// Skip scanning the full source graph and resolving target weights when
		// the checker count is already predetermined (single-threaded, explicit
		// Checkers override, GOMAXPROCS<=1, or <=1 target file).
		if !raw.SingleThreaded() && (opts == nil || opts.Checkers == nil) && gomaxprocs > 1 && targetCount > 1 && len(files) > 1 {
			graphWeight = sumFileSyntaxWeight(files)
			hasGraphWeight = true
			targetWeight, targetStats = collectDirectTargetSyntaxWeight(raw, transferred, targetCount)
		}
		if memCache == nil {
			memCache = &MemoryLimitCache{}
		}
		count := plannedCheckerCountLazy(
			raw.SingleThreaded(),
			targetCount,
			targetWeight,
			targetStats,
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
// their syntax weight (subject to dominant-file skew capping when all active
// checked files are observed) so checker count scales accurately for tiny subprojects,
// giant-file projects, skewed workloads, and thin-root projects with many
// transitive checked files. Bound lint targets configured via
// ConfigureBoundTargets and remaining semantically checked or declaration-
// eligible files are partitioned via weighted FENNEL import-graph partitioning
// using separate per-phase weight vectors (lint, semantic, declaration) so each
// file only contributes load to the passes that process it while co-importing
// clusters stay on the same checker.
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
		var checkedStats topFileWeights
		hasCheckedDefaultLibs := false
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
				if raw.IsSourceFileDefaultLibrary(sf.PathKey()) {
					if !raw.SkipTypeChecking(sf, false) {
						hasCheckedDefaultLibs = true
					}
					continue
				}
				if !raw.SkipTypeChecking(sf, false) || (emitDeclarations && isDeclarationDiagnosticEligible(raw, sf)) {
					checkedFiles++
					checkedWeight += w
					checkedStats.add(w)
				}
			}
			demand = max(demand, checkedFiles)
		}
		var effectiveStats topFileWeights
		// Skip skew capping when checked default libraries participate in
		// semantic checking outside checkedFiles: checkedStats would omit
		// part of the semantic pass and could under-cap skewed source sets.
		if !hasCheckedDefaultLibs && checkedFiles >= demand && checkedStats.count > 0 {
			effectiveStats = checkedStats
		}
		if memCache == nil {
			memCache = &MemoryLimitCache{}
		}
		count := plannedCheckerCountLazy(
			raw.SingleThreaded(),
			demand,
			checkedWeight,
			effectiveStats,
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
		pool.minDemandStats = effectiveStats
		pool.graphWeight = graphWeight
		pool.hasGraphWeight = hasGraphWeight
		return pool
	}
}

type checkerSlot struct {
	checker        *checker.Checker
	retiredGlobals []*ast.Diagnostic
	retired        bool
	mu             sync.Mutex
	unlock         func()
}

type checkerPoolView struct {
	slots             []*checkerSlot
	fileAssociations  map[*ast.SourceFile]int
	retiredGlobals    []*ast.Diagnostic
	hasGlobalBaseline bool
}

// reclaimableCheckerPool is a right-sized compiler.CheckerPool with zero-alloc
// checker leases, lazy per-slot checker materialization, weighted FENNEL
// import-graph partitioning across selected lint targets and full-program
// passes, grouped program-wide diagnostic dispatch, and optional post-native
// ShrinkToAnchor / per-shard reclamation.
type reclaimableCheckerPool struct {
	program            *compiler.Program
	initMu             sync.Mutex
	configuredCount    int
	fullProgram        bool
	allowShrink        bool
	reclaimOnShardDone atomic.Bool
	minDemand          int
	minDemandWeight    int64
	minDemandStats     topFileWeights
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
	var targetWeight int64
	var targetStats topFileWeights
	if !p.program.SingleThreaded() && (opts == nil || opts.Checkers == nil) && gomaxprocs > 1 && len(files) > 1 {
		needGraphWeight := targetCount > 1 || (p.fullProgram && p.minDemand > 1)
		if needGraphWeight && !p.hasGraphWeight {
			p.graphWeight = sumFileSyntaxWeight(files)
			p.hasGraphWeight = true
		}
		if targetCount > 1 {
			targetWeight, targetStats = collectDirectTargetSyntaxWeight(p.program, targetPaths, targetCount)
		}
	}
	boundCount := plannedCheckerCountLazy(
		p.program.SingleThreaded(),
		targetCount,
		targetWeight,
		targetStats,
		len(files),
		p.graphWeight,
		opts,
		gomaxprocs,
		p.memCache.ConcurrentPrograms(),
		p.memCache.Get,
	)
	if p.fullProgram {
		fullCount := plannedCheckerCountLazy(
			p.program.SingleThreaded(),
			p.minDemand,
			p.minDemandWeight,
			p.minDemandStats,
			len(files),
			p.graphWeight,
			opts,
			gomaxprocs,
			p.memCache.ConcurrentPrograms(),
			p.memCache.Get,
		)
		boundCount = max(boundCount, fullCount)
	}
	p.configuredCount = max(1, boundCount)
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

// HasInitializedView reports whether p has initialized its checker-slot view
// and file partition without triggering initialization.
func (p *reclaimableCheckerPool) HasInitializedView() bool {
	return p != nil && p.view.Load() != nil
}

// CheckerSlotForFile returns the precomputed checker slot index for file
// without acquiring any slot mutex or lazily materializing a checker instance.
// Callers use this to group files by shard ahead of launching parallel worker
// goroutines so each active shard initializes its checker concurrently on first
// exclusive borrow while untouched shards stay cold.
func (p *reclaimableCheckerPool) CheckerSlotForFile(file *ast.SourceFile) int {
	v := p.view.Load()
	if v == nil {
		v = p.initOrLoadView()
	}
	if file != nil && len(v.slots) > 1 && v.fileAssociations != nil {
		if mapped, ok := v.fileAssociations[file]; ok && mapped >= 0 && mapped < len(v.slots) {
			return mapped
		}
	}
	return 0
}

func (p *reclaimableCheckerPool) GetChecker(_ context.Context, file *ast.SourceFile) (*checker.Checker, func()) {
	for {
		v := p.view.Load()
		if v == nil {
			v = p.initOrLoadView()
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
			if slot.checker == nil {
				// Ignore checker.NewChecker's returned internal mutex: EmitResolver
				// locks &c.mu internally during GetDeclarationDiagnostics while
				// newEmitHost holds the pool lease, so slot locks must be distinct.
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
				slot.retired = true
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
		hasGlobalSource := v.hasGlobalBaseline || len(v.retiredGlobals) > 0
		if !hasGlobalSource {
			for _, slot := range v.slots {
				if slot.checker != nil || slot.retired || len(slot.retiredGlobals) > 0 {
					hasGlobalSource = true
					break
				}
			}
		}
		if !hasGlobalSource && len(v.slots) > 0 {
			// Lazily materialize a single slot to obtain program-wide initial
			// global diagnostics without instantiating unused sibling slots.
			v.slots[0].checker, _ = checker.NewChecker(p.program, nil)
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

// PrewarmNoEmitCheckers materializes cold checker slots needed by
// GlobalDiagnostics (slot 0) and SemanticDiagnostics in parallel before
// GlobalDiagnostics runs, avoiding serialized slot-0 checker construction
// followed by slots 1..N-1 on the critical path while leaving skipped and
// declaration-only slots cold (collectGroupedFileDiagnostics initializes any
// remaining declaration-only slots in parallel if the declaration pass runs)
// and keeping standalone GetGlobalDiagnostics single-slot lazy.
func (p *reclaimableCheckerPool) PrewarmNoEmitCheckers(ctx context.Context, maxWorkers ...int) {
	limit := 0
	if len(maxWorkers) > 0 {
		limit = maxWorkers[0]
	}
	if p == nil || p.program.SingleThreaded() || limit == 1 || (ctx != nil && ctx.Err() != nil) {
		return
	}
	v := p.view.Load()
	if v == nil {
		v = p.initOrLoadView()
	}
	slotCount := len(v.slots)
	if slotCount <= 1 {
		return
	}
	active := make([]bool, slotCount)
	active[0] = true // GlobalDiagnostics always needs slot 0.
	activeCount := 1
	for _, sf := range p.program.SourceFiles() {
		if sf == nil || p.program.SkipTypeChecking(sf, false) {
			continue
		}
		idx := 0
		if v.fileAssociations != nil {
			if mapped, ok := v.fileAssociations[sf]; ok && mapped >= 0 && mapped < slotCount {
				idx = mapped
			}
		}
		if !active[idx] {
			active[idx] = true
			activeCount++
			if activeCount == slotCount {
				break
			}
		}
	}
	if activeCount <= 1 {
		return
	}
	coldSlots := make([]*checkerSlot, 0, activeCount)
	for i, needed := range active {
		if !needed {
			continue
		}
		slot := v.slots[i]
		slot.mu.Lock()
		needsInit := p.view.Load() == v && slot.checker == nil
		slot.mu.Unlock()
		if needsInit {
			coldSlots = append(coldSlots, slot)
		}
	}
	if len(coldSlots) <= 1 {
		return
	}
	wg := core.NewWorkGroup(0)
	if limit > 1 && limit < len(coldSlots) {
		var nextSlot atomic.Int32
		for range limit {
			wg.Queue(func() {
				for {
					idx := int(nextSlot.Add(1) - 1)
					if idx >= len(coldSlots) {
						return
					}
					if ctx != nil && ctx.Err() != nil {
						return
					}
					slot := coldSlots[idx]
					slot.mu.Lock()
					if p.view.Load() == v && slot.checker == nil {
						slot.checker, _ = checker.NewChecker(p.program, nil)
					}
					slot.mu.Unlock()
				}
			})
		}
	} else {
		for _, slot := range coldSlots {
			wg.Queue(func() {
				if ctx != nil && ctx.Err() != nil {
					return
				}
				slot.mu.Lock()
				if p.view.Load() == v && slot.checker == nil {
					slot.checker, _ = checker.NewChecker(p.program, nil)
				}
				slot.mu.Unlock()
			})
		}
	}
	wg.RunAndWait()
}

func (p *reclaimableCheckerPool) collectGroupedFileDiagnostics(
	ctx context.Context,
	files []*ast.SourceFile,
	skip func(*ast.SourceFile) bool,
	collect func(context.Context, *ast.SourceFile) []*ast.Diagnostic,
	maxWorkers ...int,
) []*ast.Diagnostic {
	if len(files) == 0 || (ctx != nil && ctx.Err() != nil) {
		return nil
	}
	limit := 0
	if len(maxWorkers) > 0 {
		limit = maxWorkers[0]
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
	if slotCount <= 1 || p.program.SingleThreaded() || limit == 1 {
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
	nonEmpty := make([][]indexedFile, 0, slotCount)
	for _, group := range groups {
		if len(group) > 0 {
			nonEmpty = append(nonEmpty, group)
		}
	}
	wg := core.NewWorkGroup(0)
	if limit > 1 && limit < len(nonEmpty) {
		var nextGroup atomic.Int32
		for range limit {
			wg.Queue(func() {
				for {
					idx := int(nextGroup.Add(1) - 1)
					if idx >= len(nonEmpty) {
						return
					}
					for _, item := range nonEmpty[idx] {
						if ctx != nil && ctx.Err() != nil {
							return
						}
						perFile[item.index] = collect(ctx, item.file)
					}
				}
			})
		}
	} else {
		for _, group := range nonEmpty {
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
// It returns the number of checker slots dropped and the number of already-
// materialized checker instances actually released.
func (p *reclaimableCheckerPool) ShrinkToAnchor(anchor *ast.SourceFile) (slotsDropped int, materializedDropped int) {
	if !p.allowShrink {
		return 0, 0
	}
	p.initMu.Lock()
	defer p.initMu.Unlock()

	v := p.view.Load()
	if v == nil {
		if p.configuredCount > 1 {
			slotsDropped = p.configuredCount - 1
			p.configuredCount = 1
		}
		p.targetPaths = nil
		return slotsDropped, 0
	}
	if len(v.slots) <= 1 {
		return 0, 0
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
	hasGlobalBaseline := v.hasGlobalBaseline
	slotsDropped = len(v.slots) - 1
	for i, slot := range v.slots {
		if i != anchorIdx {
			if slot.retired || len(slot.retiredGlobals) > 0 {
				hasGlobalBaseline = true
			}
			if len(slot.retiredGlobals) > 0 {
				retired = append(retired, slot.retiredGlobals...)
			}
			if slot.checker != nil {
				materializedDropped++
				hasGlobalBaseline = true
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
		slots:             []*checkerSlot{v.slots[anchorIdx]},
		retiredGlobals:    retired,
		hasGlobalBaseline: hasGlobalBaseline,
	})
	for i := len(v.slots) - 1; i >= 0; i-- {
		v.slots[i].mu.Unlock()
	}
	return slotsDropped, materializedDropped
}

func (p *reclaimableCheckerPool) initOrLoadView() *checkerPoolView {
	p.initMu.Lock()
	defer p.initMu.Unlock()

	if v := p.view.Load(); v != nil {
		return v
	}
	// Ensure all source files are bound in parallel before shard workers enter
	// lazy checker construction (a fast no-op when already bound).
	p.program.BindSourceFiles()
	files := p.program.SourceFiles()
	checkerCount := max(1, min(p.configuredCount, max(1, len(files)), maxExplicitCheckers))
	if p.program.SingleThreaded() {
		checkerCount = 1
	}
	slots := make([]*checkerSlot, checkerCount)
	for i := range checkerCount {
		slot := &checkerSlot{}
		slot.unlock = func() {
			defer slot.mu.Unlock()
			// A canceled tsgo checker is permanently tainted (subsequent
			// checkNotCanceled calls panic), so clear it before releasing;
			// the next GetChecker borrow lazily materializes a fresh checker.
			if slot.checker != nil && slot.checker.WasCanceled() {
				slot.checker = nil
			}
		}
		slots[i] = slot
	}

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
			fileAssociations = partitionFullProgramFilesWithFENNEL(
				p.program,
				files,
				checkerCount,
				targetFiles,
				func(sf *ast.SourceFile) bool {
					return sf != nil && !p.program.SkipTypeChecking(sf, false)
				},
				isDeclarationEligible,
			)
		} else {
			fileAssociations = partitionFilesWithFENNEL(p.program, files, checkerCount, targetFiles)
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

// collectDirectTargetSyntaxWeight sums syntax weight and tracks the top
// skewCapTopK weights for targetPaths using only direct SourceFile path
// lookups, avoiding canonical Realpath scans over unselected program
// dependencies during pool sizing. Non-empty topFileWeights are returned only
// when targetPaths accounts for all targetCount targets with zero unresolved
// paths so partial/symlinked lookups never under-estimate unmeasured files.
func collectDirectTargetSyntaxWeight(raw *compiler.Program, targetPaths []string, targetCount int) (int64, topFileWeights) {
	if raw == nil || len(targetPaths) == 0 {
		return 0, topFileWeights{}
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
	var stats topFileWeights
	nonEmpty := 0
	unmatched := 0
	for _, rawPath := range targetPaths {
		if rawPath == "" {
			continue
		}
		nonEmpty++
		rooted, ok := tryToRootedPath(rawPath, cwd)
		if !ok {
			unmatched++
			continue
		}
		sf := raw.GetSourceFileByPath(caseSensitivity.PathKey(rooted))
		if sf == nil {
			unmatched++
			continue
		}
		if seen != nil {
			if _, dup := seen[sf]; dup {
				continue
			}
			seen[sf] = struct{}{}
		}
		w := fileSyntaxWeight(sf)
		total += w
		stats.add(w)
	}
	if unmatched == 0 && nonEmpty >= targetCount && stats.count > 0 {
		return total, stats
	}
	return total, topFileWeights{}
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
