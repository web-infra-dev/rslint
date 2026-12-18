package program

import (
	"context"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"time"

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

	elasticDefaultMaxCheckers           = defaultMaxCheckers
	elasticDeterministicBurstPartitions = 8
	elasticMaxCheckersMidThreshold      = 12_000
	elasticLargeGraphRampStart          = 4_000
	elasticMinSpawnHalfFiles            = 10
	elasticMinSpawnHalfWeight           = 1000
	elasticLargeGraphMinSpawnHalfFiles  = largeGraphTargetsPerChecker
	elasticLargeGraphMinSpawnHalfWeight = 6400
	elasticSharedWeightDivisor          = 32
	elasticBurstMinFiles                = 512
	elasticBurstMinPartitionWeight      = 32_000
	elasticBurstSharedFloorWeight       = 40_000
	elasticProgressCalibrationFiles     = 4
	elasticProgressPriorFiles           = 16
	elasticRecentWindowSize             = 32
	elasticWarmSkipFiles                = 4
	elasticDefaultNsPerWeight           = 5_000 // 5 us/syntax-weight empirical prior (preserves AST-size ranking at t=0)
	elasticDefaultWorkUsPerFile         = 5_000 // fast-path / pre-load prior (~1000 weight/file x 5 us/weight)
	elasticMaxReportedWorkUs            = int64(1) << 40
	elasticPostYieldCooldown            = 150 * time.Millisecond
)

var elasticClockNow = time.Now

// ElasticHelperClaim represents one granted on-demand helper checker lease.
type ElasticHelperClaim struct {
	// Release refunds the helper's CPU shard and memory headroom when the
	// helper exits. Must be safe to invoke multiple times.
	Release func()

	// TryYield optionally checks whether admission pressure, sibling fairness,
	// or runtime heap watermarks require this helper to cooperatively retire
	// early. When TryYield returns true, the lease is atomically released so
	// sibling helpers observe the reduced pressure without stampeding.
	TryYield func() bool
}

// ElasticNativeLintOptions configures demand-driven checker scaling during
// native linting of a one-shot Program whose checker pool has not been
// initialized by an earlier type-check pass.
type ElasticNativeLintOptions struct {
	// MaxCheckers optionally caps standard concurrent checkers (primary + helpers).
	// When <= 0, defaults to elasticMaxCheckers(len(sourceFiles), options).
	MaxCheckers int

	// AdaptiveBurstCap optionally raises the ceiling above MaxCheckers (up to
	// elasticDeterministicBurstPartitions) for solo large, light-dependency
	// Programs with precomputed deterministic burst partitions.
	AdaptiveBurstCap int

	// TryClaim requests one additional CPU shard and memory headroom for an
	// on-demand helper checker. burst is true only when expanding above the
	// standard per-Program cap across deterministic burst partitions.
	TryClaim func(burst bool) (claim ElasticHelperClaim, ok bool)

	// OnRetainedChecker is invoked once while holding the pool's primary slot
	// lock whenever an existing non-canceled primarySlot.checker remains
	// resident alongside the elastic run's fresh partition checkers (when
	// AcquireRetainedChecker is nil). The returned release callback runs after
	// all partition workers join and before the primary slot lock is released.
	OnRetainedChecker func() (release func())

	// AcquireRetainedChecker is optionally invoked with no pool or
	// isolatedDeclarations locks held whenever an existing non-canceled
	// primarySlot.checker remains resident alongside the elastic run's fresh
	// partition checkers. When set, it supersedes OnRetainedChecker so callers
	// can gate mandatory extra checker memory through blocking admission before
	// runElasticNativeLint re-acquires locks and re-checks the primary slot.
	// Returning ok=false aborts elastic execution cleanly (handled=false).
	AcquireRetainedChecker func(ctx context.Context) (release func(), ok bool)

	// OnStarted is invoked once immediately after the elastic run acquires the
	// pool's primary checker slot (initializing a fresh pool or re-entering an
	// elastic-only pool) and before any worker or helper begins.
	OnStarted func()

	// OnRampUpDone is invoked once after the initial t=0 helper ramp-up settles
	// (including on the fast single-checker path) so the caller can immediately
	// refund any unused pre-reserved elastic memory headroom.
	OnRampUpDone func()

	// OnPrimaryDone is invoked once after the primary worker finishes its
	// partitions and before waiting for any remaining helper checkers to join,
	// so the caller can immediately release the primary CPU shard. The pool's
	// primary slot lock remains held until all helpers join and retired global
	// diagnostics are published, so callbacks must not synchronously call
	// pool checker or global diagnostic methods.
	OnPrimaryDone func()

	// OnWorkProgress optionally reports estimated remaining CPU work (in
	// microseconds, starting from a syntax-weight prior and self-calibrating
	// online from measured steady-state throughput) so multi-Program admission
	// weights fair-share CPU allocation toward the true time-critical path.
	// Invoked in sequence order outside queue locks.
	OnWorkProgress func(remainingWorkUs int64)

	// OnWantedShards optionally reports when this Program's maximum achievable
	// standard checker demand shrinks (for example on the single-checker fast
	// path or while draining below spawn thresholds), preventing phantom
	// fair-share reservations. Invoked monotonically outside queue locks.
	OnWantedShards func(wanted int)
}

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

type checkerSlot struct {
	checker    *checker.Checker
	hasChecker atomic.Bool
	mu         sync.Mutex
	unlock     func()
}

func (s *checkerSlot) setChecker(chk *checker.Checker) {
	s.checker = chk
	s.hasChecker.Store(chk != nil)
}

type checkerPoolView struct {
	slots            []*checkerSlot
	fileAssociations map[*ast.SourceFile]int
	retiredGlobals   []*ast.Diagnostic
	elasticOnly      bool
}

// reclaimableCheckerPool is a one-shot compiler.CheckerPool with zero-alloc
// checker leases, O(N) locality-preserving syntax-weight partitioning across
// selected lint targets, grouped program-wide diagnostic dispatch, and
// post-native ShrinkToAnchor reclamation.
type reclaimableCheckerPool struct {
	program         *compiler.Program
	initMu          sync.Mutex
	configuredCount int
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
	p.configuredCount = max(1, PlannedCheckerCount(
		p.program.SingleThreaded(),
		targetCount,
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

func (p *reclaimableCheckerPool) canRunElasticNativeLint() bool {
	if p == nil || p.program.SingleThreaded() {
		return false
	}
	if opts := p.program.Options(); opts != nil && opts.Checkers != nil {
		return false
	}
	v := p.view.Load()
	return v == nil || v.elasticOnly
}

func (p *reclaimableCheckerPool) hasRetainedPrimaryChecker() bool {
	if p == nil {
		return false
	}
	v := p.view.Load()
	if v == nil || !v.elasticOnly || len(v.slots) != 1 {
		return false
	}
	return v.slots[0].hasChecker.Load()
}

func (p *reclaimableCheckerPool) populatedCheckerCount() int {
	if p == nil {
		return 0
	}
	v := p.view.Load()
	if v == nil {
		return 0
	}
	n := 0
	for _, slot := range v.slots {
		if slot.hasChecker.Load() {
			n++
		}
	}
	return n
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
			if slot.checker == nil || slot.checker.WasCanceled() {
				chk, _ := checker.NewChecker(p.program, nil)
				slot.setChecker(chk)
			}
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
			if slot.checker != nil {
				perChecker[i+1] = slot.checker.GetGlobalDiagnostics()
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

// EnsureElasticPool initializes an uninitialized reclaimable checker pool as a
// single-slot elastic-only pool without eagerly instantiating a checker. This
// guarantees elastic typed-plugin loads create at most one checker and keep the
// pool eligible for concurrent or subsequent RunElasticNativeLint passes.
// Returns the number of extra static checker slots (len(slots)-1) if the pool
// was already initialized statically before this call, or 0 otherwise.
func (p *reclaimableCheckerPool) EnsureElasticPool() int {
	if p.program.SingleThreaded() {
		return 0
	}
	if progOpts := p.program.Options(); progOpts != nil && progOpts.Checkers != nil {
		return 0
	}
	p.initMu.Lock()
	defer p.initMu.Unlock()
	if v := p.view.Load(); v != nil {
		if v.elasticOnly {
			return 0
		}
		return max(0, len(v.slots)-1)
	}
	p.configuredCount = 1
	p.targetPaths = nil
	p.view.Store(&checkerPoolView{
		slots:       []*checkerSlot{p.newCheckerSlot()},
		elasticOnly: true,
	})
	return 0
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
		if i != anchorIdx && slot.checker != nil {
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
		slot := p.newCheckerSlot()
		slots[i] = slot
		wg.Queue(func() {
			// Ignore checker.NewChecker's returned internal mutex: EmitResolver
			// locks &c.mu internally during GetDeclarationDiagnostics while
			// newEmitHost holds the pool lease, so slot locks must be distinct.
			chk, _ := checker.NewChecker(p.program, nil)
			slot.setChecker(chk)
		})
	}
	wg.RunAndWait()

	var fileAssociations map[*ast.SourceFile]int
	if checkerCount > 1 && len(files) > 0 {
		var isTarget func(*ast.SourceFile) bool
		if len(p.targetPaths) > 0 {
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
			if len(targetFiles) > 0 {
				isTarget = func(sf *ast.SourceFile) bool {
					_, ok := targetFiles[sf]
					return ok
				}
			}
		}
		fileAssociations = partitionFilesBySyntaxWeight(files, checkerCount, isTarget)
	}
	p.targetPaths = nil
	v := &checkerPoolView{
		slots:            slots,
		fileAssociations: fileAssociations,
	}
	p.view.Store(v)
	return v
}

func fileSyntaxWeight(file *ast.SourceFile) int64 {
	if file == nil {
		return 1
	}
	return int64(max(1, file.NodeCount+len(file.Text())/syntaxTextWeightDivisor))
}

func partitionFilesBySyntaxWeight(
	files []*ast.SourceFile,
	checkerCount int,
	isTarget func(*ast.SourceFile) bool,
) map[*ast.SourceFile]int {
	var targetWeight, nonDeclWeight, totalWeight int64
	for _, file := range files {
		w := fileSyntaxWeight(file)
		totalWeight += w
		if !file.IsDeclarationFile {
			nonDeclWeight += w
		}
		if isTarget != nil && isTarget(file) {
			targetWeight += w
		}
	}
	useTargets := targetWeight > 0
	useNonDecl := !useTargets && nonDeclWeight > 0
	switch {
	case useTargets:
		totalWeight = targetWeight
	case useNonDecl:
		totalWeight = nonDeclWeight
	}
	associations := make(map[*ast.SourceFile]int, len(files))
	slot := 0
	var slotWeight int64
	for _, file := range files {
		associations[file] = slot
		if (useTargets && !isTarget(file)) || (useNonDecl && file.IsDeclarationFile) {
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

func (p *reclaimableCheckerPool) newCheckerSlot() *checkerSlot {
	slot := &checkerSlot{}
	slot.unlock = func() {
		defer slot.mu.Unlock()
		// A canceled tsgo checker is unusable (subsequent checkNotCanceled calls
		// panic); drop it here so GetChecker lazily constructs a clean replacement
		// only if another caller actually borrows the slot.
		if slot.checker != nil && slot.checker.WasCanceled() {
			slot.setChecker(nil)
		}
	}
	return slot
}

func elasticMaxCheckers(fileCount int, options *core.CompilerOptions) int {
	effectiveFiles := max(1, fileCount)
	if options != nil && options.Checkers != nil {
		return max(1, min(*options.Checkers, effectiveFiles, maxExplicitCheckers))
	}
	capCount := elasticDefaultMaxCheckers
	switch {
	case effectiveFiles >= largeGraphFileThreshold:
		capCount = largeGraphMaxCheckers
	case effectiveFiles >= elasticMaxCheckersMidThreshold:
		capCount = max(largeGraphMaxCheckers, elasticDefaultMaxCheckers-1)
	}
	return max(1, min(capCount, effectiveFiles))
}

func elasticSpawnThresholds(sourceFileCount int) (minHalfFiles int, minHalfWeight int64) {
	if sourceFileCount <= elasticLargeGraphRampStart {
		return elasticMinSpawnHalfFiles, elasticMinSpawnHalfWeight
	}
	if sourceFileCount >= largeGraphFileThreshold {
		return elasticLargeGraphMinSpawnHalfFiles, elasticLargeGraphMinSpawnHalfWeight
	}
	span := largeGraphFileThreshold - elasticLargeGraphRampStart
	pos := sourceFileCount - elasticLargeGraphRampStart
	halfFiles := elasticMinSpawnHalfFiles + (pos*(elasticLargeGraphMinSpawnHalfFiles-elasticMinSpawnHalfFiles))/span
	halfWeight := elasticMinSpawnHalfWeight + (int64(pos)*(elasticLargeGraphMinSpawnHalfWeight-elasticMinSpawnHalfWeight))/int64(span)
	return halfFiles, halfWeight
}

// sharedGraphWeight sums the syntax weight of non-target, non-default-library
// source files (shared declarations and imported dependencies whose types every
// checker must independently resolve) while preserving the caller's exact
// target file query order.
func sharedGraphWeight(prog *compiler.Program, sourceFiles []*ast.SourceFile, files []*ast.SourceFile) int64 {
	if len(files) == 0 || len(sourceFiles) == 0 {
		return 0
	}
	targets := make(map[*ast.SourceFile]struct{}, len(files))
	for _, sf := range files {
		if sf != nil {
			targets[sf] = struct{}{}
		}
	}
	var sharedWeight int64
	for _, sf := range sourceFiles {
		if sf == nil {
			continue
		}
		if _, isTarget := targets[sf]; isTarget {
			continue
		}
		if prog == nil || !prog.IsSourceFileDefaultLibrary(sf.PathKey()) {
			sharedWeight += fileSyntaxWeight(sf)
		}
	}
	return sharedWeight
}

type elasticPartition struct {
	start  int
	end    int
	weight int64
}

// buildElasticPartitions deterministically partitions target files into fixed,
// contiguous, syntax-weight-balanced shards in the caller's original target
// order. Partition boundaries depend exclusively on immutable Program inputs
// (files, sourceFileCount, sharedWeight, options) — never on GOMAXPROCS,
// worker timing, heap pressure, or concurrent claims — so every partition runs
// whole on its own clean checker state and produces schedule-invariant results
// across identical runs.
func buildElasticPartitions(
	fileCount int,
	prefixWeight []int64,
	sharedWeight int64,
	sourceFileCount int,
	options *core.CompilerOptions,
) []elasticPartition {
	if fileCount <= 0 {
		return nil
	}
	totalWeight := prefixWeight[fileCount]
	standardMax := elasticMaxCheckers(sourceFileCount, options)
	minHalfFiles, minHalfWeight := elasticSpawnThresholds(sourceFileCount)
	minPartitionWeight := max(minHalfWeight, sharedWeight/elasticSharedWeightDivisor)

	partCount := 1
	if standardMax > 1 && fileCount >= 2*minHalfFiles && totalWeight >= 2*minPartitionWeight {
		byFiles := fileCount / minHalfFiles
		byWeight := int(min(int64(standardMax), totalWeight/minPartitionWeight))
		partCount = max(1, min(standardMax, byFiles, byWeight))
	}

	// Massive light-dependency monoliths deterministically jump straight from
	// standardMax (4) to power-of-two elasticDeterministicBurstPartitions (8),
	// avoiding 5/6/7 wave-2 tail stragglers on 2-core and 4-core hosts while
	// enabling 8-way parallel execution on high-core, high-RAM hosts.
	if partCount == standardMax &&
		standardMax == elasticDefaultMaxCheckers &&
		fileCount >= elasticBurstMinFiles &&
		totalWeight >= int64(elasticDeterministicBurstPartitions)*elasticBurstMinPartitionWeight &&
		totalWeight >= int64(elasticDeterministicBurstPartitions)*(sharedWeight+elasticBurstSharedFloorWeight) {
		partCount = elasticDeterministicBurstPartitions
	}

	if partCount <= 1 {
		return []elasticPartition{{start: 0, end: fileCount, weight: totalWeight}}
	}

	partitions := make([]elasticPartition, 0, partCount)
	remainingWeight := totalWeight
	start := 0
	for p := range partCount {
		remainingParts := partCount - p
		if remainingParts == 1 {
			partitions = append(partitions, elasticPartition{
				start:  start,
				end:    fileCount,
				weight: prefixWeight[fileCount] - prefixWeight[start],
			})
			break
		}
		maxEnd := fileCount - (remainingParts - 1)
		target := prefixWeight[start] + remainingWeight/int64(remainingParts)
		offset := sort.Search(maxEnd-start, func(i int) bool {
			return prefixWeight[start+1+i] >= target
		})
		end := min(maxEnd, start+1+offset)
		w := prefixWeight[end] - prefixWeight[start]
		partitions = append(partitions, elasticPartition{
			start:  start,
			end:    end,
			weight: w,
		})
		remainingWeight -= w
		start = end
	}
	return partitions
}

type elasticSteadySample struct {
	weight int64
	ns     int64
}

// elasticRangeQueue schedules fixed, deterministic contiguous target partitions
// across 1..burstMaxCheckers elastic workers. Each partition runs whole, in
// ascending original target order, on its own fresh checker instance — never
// split or stolen mid-execution — guaranteeing schedule-invariant diagnostics
// while still scaling worker concurrency elastically with CPU, memory, and
// runtime heap headroom.
type elasticRangeQueue struct {
	mu                 sync.Mutex
	cond               *sync.Cond
	prefixWeight       []int64
	partitions         []elasticPartition
	unstarted          []int
	retiredGlobals     []*ast.Diagnostic
	activeHelpers      int
	pendingClaims      int
	yieldingHelpers    int
	baseMaxCheckers    int
	burstMaxCheckers   int
	priorSampleWeight  int64
	remainingWeight    int64
	lastReportedWeight int64
	reportStep         int64
	progressSeq        uint64
	lastReportedWanted int
	steadyFiles        int
	recentSamples      [elasticRecentWindowSize]elasticSteadySample
	recentIdx          int
	recentCount        int
	recentWeight       int64
	recentNs           int64
	lastYieldAt        time.Time
	primaryDone        bool
	closing            bool
}

// recordSteadyFile updates the zero-alloc rolling steady throughput window and
// returns a calibrated time-aware remaining-work progress update at calibration
// checkpoints so critical-path fair share adapts within the first few files.
func (q *elasticRangeQueue) recordSteadyFile(weight int64, d time.Duration) (shouldReport bool, seq uint64, estWorkUs int64) {
	ns := max(int64(1), d.Nanoseconds())
	w := max(int64(1), weight)
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.recentCount == elasticRecentWindowSize {
		old := q.recentSamples[q.recentIdx]
		q.recentWeight -= old.weight
		q.recentNs -= old.ns
	} else {
		q.recentCount++
	}
	q.recentSamples[q.recentIdx] = elasticSteadySample{weight: w, ns: ns}
	q.recentIdx = (q.recentIdx + 1) % elasticRecentWindowSize
	q.recentWeight += w
	q.recentNs += ns
	q.steadyFiles++
	if q.remainingWeight > 0 &&
		(q.steadyFiles == elasticProgressCalibrationFiles || q.steadyFiles%elasticRecentWindowSize == 0) {
		q.progressSeq++
		return true, q.progressSeq, q.estimatedRemainingWorkUsLocked()
	}
	return false, 0, 0
}

// estimatedRemainingWorkUsLocked computes an Empirical Bayes estimate of
// remaining CPU microseconds by blending the constant per-syntax-weight prior
// (elasticDefaultNsPerWeight over elasticProgressPriorFiles prior files) with
// measured steady-state samples from the rolling window. Preserving constant
// per-weight scaling at t=0 keeps AST-weighted ranking accurate immediately,
// prevents 4 cheap early files from collapsing a critical-path Program's fair
// share, and still revises rapidly upward on heavy type-checking.
func (q *elasticRangeQueue) estimatedRemainingWorkUsLocked() int64 {
	if q.remainingWeight <= 0 {
		return 0
	}
	priorRate := float64(elasticDefaultNsPerWeight)
	priorW := float64(q.priorSampleWeight)
	var rateNsPerWeight float64
	if q.steadyFiles >= elasticProgressCalibrationFiles && q.recentWeight > 0 && q.recentNs > 0 {
		if priorW > 0 {
			rateNsPerWeight = (priorW*priorRate + float64(q.recentNs)) / (priorW + float64(q.recentWeight))
		} else {
			rateNsPerWeight = float64(q.recentNs) / float64(q.recentWeight)
		}
	} else {
		rateNsPerWeight = priorRate
	}
	estUs := float64(q.remainingWeight) * rateNsPerWeight / 1000.0
	if estUs < 1 {
		return 1
	}
	if estUs > float64(elasticMaxReportedWorkUs) {
		return elasticMaxReportedWorkUs
	}
	return int64(estUs)
}

func (q *elasticRangeQueue) spawnLimitsForCurrentLocked() (burst bool, allowed bool) {
	if len(q.unstarted) <= q.pendingClaims {
		return false, false
	}
	if !q.lastYieldAt.IsZero() && elasticClockNow().Sub(q.lastYieldAt) < elasticPostYieldCooldown {
		return false, false
	}
	current := q.activeHelpers + 1
	if current < q.baseMaxCheckers {
		return false, true
	}
	if current < q.burstMaxCheckers {
		return true, true
	}
	return false, false
}

func (q *elasticRangeQueue) heaviestUnstartedPosLocked() int {
	if len(q.unstarted) == 0 {
		return -1
	}
	bestPos := 0
	bestWeight := q.partitions[q.unstarted[0]].weight
	for i := 1; i < len(q.unstarted); i++ {
		if w := q.partitions[q.unstarted[i]].weight; w > bestWeight {
			bestWeight = w
			bestPos = i
		}
	}
	return bestPos
}

func (q *elasticRangeQueue) popHeaviestUnstartedLocked() (int, bool) {
	pos := q.heaviestUnstartedPosLocked()
	if pos < 0 {
		return -1, false
	}
	partIdx := q.unstarted[pos]
	q.unstarted = append(q.unstarted[:pos], q.unstarted[pos+1:]...)
	return partIdx, true
}

func (q *elasticRangeQueue) popUnstartedHelper() (int, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.popHeaviestUnstartedLocked()
}

func (q *elasticRangeQueue) popUnstartedPrimary() (int, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for {
		if partIdx, ok := q.popHeaviestUnstartedLocked(); ok {
			return partIdx, true
		}
		// Wait for any helper currently inside claim.TryYield() to either
		// return its unstarted partition to q.unstarted or commit to running it,
		// so primary never exits and drops a yielded partition.
		if q.yieldingHelpers > 0 {
			q.cond.Wait()
			continue
		}
		q.primaryDone = true
		return -1, false
	}
}

// achievableStandardShardsLocked returns the maximum standard (non-burst)
// checker count this queue can still usefully occupy: running workers plus any
// unstarted partitions (deducting in-flight pendingClaims counted in activeHelpers),
// capped at baseMaxCheckers. Once no unstarted work remains (remainingWeight == 0),
// returns 0 so active siblings never reserve shards for future claims that can
// no longer occur.
func (q *elasticRangeQueue) achievableStandardShardsLocked() int {
	if q.closing || q.primaryDone || q.remainingWeight == 0 {
		return 0
	}
	return min(q.baseMaxCheckers, 1+q.activeHelpers+len(q.unstarted)-q.pendingClaims)
}

func (q *elasticRangeQueue) consumeFile(pos int) (fileWeight int64, reportWeight bool, seq uint64, estWorkUs int64, reportWanted bool, wanted int) {
	w := q.prefixWeight[pos+1] - q.prefixWeight[pos]
	q.mu.Lock()
	defer q.mu.Unlock()
	q.remainingWeight = max(int64(0), q.remainingWeight-w)
	if q.remainingWeight == 0 || q.lastReportedWeight-q.remainingWeight >= q.reportStep {
		q.lastReportedWeight = q.remainingWeight
		q.progressSeq++
		reportWeight = true
		seq = q.progressSeq
		estWorkUs = q.estimatedRemainingWorkUsLocked()
	}
	if q.lastReportedWanted > 0 {
		if achievable := q.achievableStandardShardsLocked(); achievable < q.lastReportedWanted {
			q.lastReportedWanted = achievable
			reportWanted = true
			wanted = achievable
		}
	}
	return w, reportWeight, seq, estWorkUs, reportWanted, wanted
}

// runElasticNativeLint runs native lint over files using deterministic fixed
// partitions, spawning ephemeral helper checkers on demand while CPU and memory
// headroom permit. Pools initialized exclusively by runElasticNativeLint remain
// eligible across repeated observations on the same Program, preserving
// identical checker partition boundaries on reuse. When the pool was statically
// initialized (for example by an earlier --type-check pass or GetChecker before
// any elastic run), SingleThreaded is set, explicit compilerOptions.Checkers
// overrides the pool shape, or ctx is already canceled, it returns
// handled=false. Callers passing a cancelable context should check ctx.Err()
// before falling back to static sharding.
func (p *reclaimableCheckerPool) runElasticNativeLint(
	ctx context.Context,
	files []*ast.SourceFile,
	opts ElasticNativeLintOptions,
	lockIsolatedDecl func() func(),
	newWorker func() func(fileIndex int, chk *checker.Checker),
) (handled bool) {
	if len(files) == 0 || p.program.SingleThreaded() || newWorker == nil {
		return false
	}
	if ctx != nil && ctx.Err() != nil {
		return false
	}
	if progOpts := p.program.Options(); progOpts != nil && progOpts.Checkers != nil {
		return false
	}

	sourceFiles := p.program.SourceFiles()
	baseMaxCheckers := elasticMaxCheckers(len(sourceFiles), p.program.Options())
	if opts.MaxCheckers > 0 {
		baseMaxCheckers = min(baseMaxCheckers, opts.MaxCheckers)
	}
	sharedWeight := sharedGraphWeight(p.program, sourceFiles, files)
	prefixWeight := make([]int64, len(files)+1)
	for i, sf := range files {
		prefixWeight[i+1] = prefixWeight[i] + fileSyntaxWeight(sf)
	}
	totalWeight := prefixWeight[len(files)]
	partitions := buildElasticPartitions(len(files), prefixWeight, sharedWeight, len(sourceFiles), p.program.Options())

	var (
		primarySlot        *checkerSlot
		primaryHeld        bool
		unlockIsolatedDecl func()
		releaseRetained    func()
		retainedCharged    bool
	)
	releaseEarlyRetained := func() {
		if rel := releaseRetained; rel != nil {
			releaseRetained = nil
			retainedCharged = false
			rel()
		}
	}
	unlockPrimarySlot := func() {
		if primaryHeld {
			primaryHeld = false
			primarySlot.unlock()
		}
	}
	releaseIsolatedDecl := func() {
		if unlock := unlockIsolatedDecl; unlock != nil {
			unlockIsolatedDecl = nil
			unlock()
		}
	}
	// Guarantee LIFO release order (retained accounting -> primarySlot.mu ->
	// isolatedDeclarations read lock) on any early return or panic during the
	// acquisition loop, including a panic inside releaseEarlyRetained().
	defer releaseIsolatedDecl()
	defer unlockPrimarySlot()
	defer releaseEarlyRetained()

	for {
		if lockIsolatedDecl != nil {
			unlockIsolatedDecl = lockIsolatedDecl()
		}
		p.initMu.Lock()
		v := p.view.Load()
		if v == nil {
			if ctx != nil && ctx.Err() != nil {
				p.initMu.Unlock()
				releaseIsolatedDecl()
				releaseEarlyRetained()
				return false
			}
			primarySlot = p.newCheckerSlot()
			// Lock primarySlot before publishing p.view so no concurrent GetChecker or
			// GetGlobalDiagnostics can observe an incomplete view until this run finishes
			// and publishes all retired global diagnostics.
			primarySlot.mu.Lock()
			primaryHeld = true
			p.configuredCount = 1
			p.targetPaths = nil
			p.view.Store(&checkerPoolView{
				slots:       []*checkerSlot{primarySlot},
				elasticOnly: true,
			})
			p.initMu.Unlock()
		} else if v.elasticOnly && len(v.slots) == 1 {
			primarySlot = v.slots[0]
			p.initMu.Unlock()
			// Acquire primarySlot.mu outside p.initMu to preserve lock ordering
			// with GetChecker, GetGlobalDiagnostics, and ShrinkToAnchor.
			primarySlot.mu.Lock()
			primaryHeld = true
			cur := p.view.Load()
			if cur == nil || !cur.elasticOnly || len(cur.slots) != 1 || cur.slots[0] != primarySlot {
				unlockPrimarySlot()
				releaseIsolatedDecl()
				releaseEarlyRetained()
				return false
			}
			if ctx != nil && ctx.Err() != nil {
				unlockPrimarySlot()
				releaseIsolatedDecl()
				releaseEarlyRetained()
				return false
			}
		} else {
			p.initMu.Unlock()
			releaseIsolatedDecl()
			releaseEarlyRetained()
			return false
		}

		if primarySlot.checker != nil && primarySlot.checker.WasCanceled() {
			primarySlot.setChecker(nil)
		}
		if primarySlot.checker == nil {
			// Primary slot is empty (or cleared while waiting outside locks);
			// release any pre-acquired retained-checker charge before running.
			releaseEarlyRetained()
			break
		}
		if retainedCharged {
			break
		}
		if opts.AcquireRetainedChecker != nil {
			// Drop primarySlot.mu and isolatedDeclMu.RLock() before blocking in
			// admission, then re-acquire and re-check the pool/slot state.
			unlockPrimarySlot()
			releaseIsolatedDecl()
			rel, ok := opts.AcquireRetainedChecker(ctx)
			if !ok {
				return false
			}
			releaseRetained = rel
			retainedCharged = true
			continue
		}
		break
	}

	primaryDoneNotified := false
	notifyPrimaryDone := func() {
		if !primaryDoneNotified {
			primaryDoneNotified = true
			if opts.OnPrimaryDone != nil {
				opts.OnPrimaryDone()
			}
		}
	}
	releasePrimarySlot := func() {
		defer unlockPrimarySlot()
		releaseEarlyRetained()
	}
	// Guarantee retained-checker accounting and primarySlot.mu are always
	// released in order on any panic or early exit, including panics inside
	// OnRetainedChecker or its returned release callback (strictly before
	// releaseIsolatedDecl runs via outer LIFO defer).
	defer releasePrimarySlot()

	if primarySlot.checker != nil && !retainedCharged && opts.OnRetainedChecker != nil {
		releaseRetained = opts.OnRetainedChecker()
		retainedCharged = true
	}

	prevRetiredGlobals := p.view.Load().retiredGlobals
	publishRetiredGlobals := func(diags []*ast.Diagnostic) {
		if len(diags) == 0 {
			return
		}
		merged := diags
		if len(prevRetiredGlobals) > 0 {
			merged = make([]*ast.Diagnostic, 0, len(prevRetiredGlobals)+len(diags))
			merged = append(merged, prevRetiredGlobals...)
			merged = append(merged, diags...)
		}
		p.view.Store(&checkerPoolView{
			slots:          []*checkerSlot{primarySlot},
			retiredGlobals: compiler.SortAndDeduplicateDiagnostics(merged),
			elasticOnly:    true,
		})
	}

	// Share one first-panic capture across both serial and parallel paths so
	// panics or runtime.Goexit in cleanup callbacks (OnWorkProgress(0),
	// OnWantedShards(0), OnPrimaryDone, claim.Release, releasePrimarySlot)
	// never clobber the original worker panic, immediately abort sibling
	// helpers, and always release locks cleanly.
	var (
		panicOnce sync.Once
		aborted   atomic.Bool
		panicVal  any
	)
	recordPanic := func(v any) {
		if v == nil {
			v = "program: elastic native lint worker exited without completing"
		}
		panicOnce.Do(func() {
			panicVal = v
			aborted.Store(true)
		})
	}
	runProtected := func(fn func()) {
		if fn == nil {
			return
		}
		done := false
		defer func() {
			if r := recover(); r != nil {
				recordPanic(r)
			} else if !done {
				recordPanic(nil)
			}
		}()
		fn()
		done = true
	}

	// Serial fast path: single partition, or no helper concurrency permitted.
	// Still executes each fixed partition on its own clean checker instance so
	// diagnostics stay bit-for-bit identical to parallel execution. Never clear
	// or overwrite an existing non-nil primarySlot.checker so live callers
	// (e.g. typeservice.Session or concurrent NoEmitDiagnostics) keep stable
	// checker pointer identity across elastic reuse.
	if len(partitions) <= 1 || max(baseMaxCheckers, opts.AdaptiveBurstCap) <= 1 || opts.TryClaim == nil {
		var retiredGlobals []*ast.Diagnostic
		func() {
			defer runProtected(releasePrimarySlot)
			defer runProtected(func() {
				publishRetiredGlobals(retiredGlobals)
			})
			defer runProtected(notifyPrimaryDone)
			workProgressStarted := false
			defer func() {
				if workProgressStarted {
					runProtected(func() {
						opts.OnWorkProgress(0)
					})
				}
			}()
			completed := false
			defer func() {
				if r := recover(); r != nil {
					recordPanic(r)
				} else if !completed {
					recordPanic(nil)
				}
			}()
			if opts.OnStarted != nil {
				opts.OnStarted()
			}
			if opts.OnWantedShards != nil {
				opts.OnWantedShards(1)
			}
			if opts.OnWorkProgress != nil {
				fastWorkUs := max(int64(1), min(elasticMaxReportedWorkUs, int64(len(files))*elasticDefaultWorkUsPerFile))
				opts.OnWorkProgress(fastWorkUs)
				workProgressStarted = true
			}
			if opts.OnRampUpDone != nil {
				opts.OnRampUpDone()
			}
			if ctx != nil && ctx.Err() != nil {
				completed = true
				return
			}
			lint := newWorker()
			if len(partitions) == 1 && (primarySlot.checker == nil || primarySlot.checker.WasCanceled()) {
				if ctx != nil && ctx.Err() != nil {
					completed = true
					return
				}
				chk, _ := checker.NewChecker(p.program, nil)
				primarySlot.setChecker(chk)
				part := partitions[0]
				for pos := part.start; pos < part.end; pos++ {
					if ctx != nil && ctx.Err() != nil {
						break
					}
					lint(pos, chk)
				}
				completed = true
				return
			}
			for _, part := range partitions {
				if ctx != nil && ctx.Err() != nil {
					break
				}
				func() {
					var partChk *checker.Checker
					defer func() {
						if partChk != nil && !partChk.WasCanceled() {
							if diags := partChk.GetGlobalDiagnostics(); len(diags) > 0 {
								retiredGlobals = append(retiredGlobals, diags...)
							}
						}
						partChk = nil
					}()
					partChk, _ = checker.NewChecker(p.program, nil)
					for pos := part.start; pos < part.end; pos++ {
						if ctx != nil && ctx.Err() != nil {
							return
						}
						lint(pos, partChk)
					}
				}()
			}
			completed = true
		}()
		if aborted.Load() {
			panic(panicVal)
		}
		return true
	}

	effectiveBaseMax := min(baseMaxCheckers, len(partitions))
	burstMaxCheckers := effectiveBaseMax
	if opts.AdaptiveBurstCap > effectiveBaseMax && len(partitions) > effectiveBaseMax {
		burstMaxCheckers = min(opts.AdaptiveBurstCap, len(partitions))
	}
	avgFileWeight := max(int64(1), totalWeight/int64(max(1, len(files))))
	priorSampleWeight := avgFileWeight * elasticProgressPriorFiles
	unstarted := make([]int, len(partitions)-1)
	for i := range unstarted {
		unstarted[i] = i + 1
	}
	q := &elasticRangeQueue{
		prefixWeight:       prefixWeight,
		partitions:         partitions,
		unstarted:          unstarted,
		baseMaxCheckers:    effectiveBaseMax,
		burstMaxCheckers:   burstMaxCheckers,
		priorSampleWeight:  priorSampleWeight,
		remainingWeight:    totalWeight,
		lastReportedWeight: totalWeight,
		reportStep:         max(int64(1), totalWeight/16),
		lastReportedWanted: effectiveBaseMax,
	}
	q.cond = sync.NewCond(&q.mu)

	// Serialize progress and wanted-shard callbacks strictly outside q.mu:
	// progress uses sequence ordering so upward calibration revisions are
	// preserved while stale out-of-order reports are discarded; wanted shards
	// remain strictly monotonic non-increasing.
	var (
		progressMu   sync.Mutex
		lastWorkSeq  uint64
		minWantedSet bool
		minWanted    int
	)
	reportProgress := func(seq uint64, estWorkUs int64) {
		if opts.OnWorkProgress == nil {
			return
		}
		progressMu.Lock()
		defer progressMu.Unlock()
		if seq > lastWorkSeq {
			lastWorkSeq = seq
			opts.OnWorkProgress(estWorkUs)
		}
	}
	reportWanted := func(wanted int) {
		if opts.OnWantedShards == nil {
			return
		}
		progressMu.Lock()
		defer progressMu.Unlock()
		if !minWantedSet || wanted < minWanted {
			minWantedSet = true
			minWanted = wanted
			opts.OnWantedShards(wanted)
		}
	}

	var wg sync.WaitGroup

	var maybeScaleUp func() bool
	maybeScaleUp = func() bool {
		if aborted.Load() || (ctx != nil && ctx.Err() != nil) {
			return false
		}
		q.mu.Lock()
		if q.closing {
			q.mu.Unlock()
			return false
		}
		burst, allowed := q.spawnLimitsForCurrentLocked()
		if !allowed {
			q.mu.Unlock()
			return false
		}
		q.activeHelpers++
		q.pendingClaims++
		q.mu.Unlock()

		var release func()
		committed := false
		defer func() {
			if committed {
				return
			}
			q.mu.Lock()
			q.pendingClaims--
			q.activeHelpers--
			q.mu.Unlock()
			if release != nil {
				release()
			}
		}()

		claim, ok := opts.TryClaim(burst)
		if !ok {
			return false
		}
		if claim.Release != nil {
			release = sync.OnceFunc(claim.Release)
		}
		if aborted.Load() || (ctx != nil && ctx.Err() != nil) {
			return false
		}

		q.mu.Lock()
		if q.closing || aborted.Load() || (ctx != nil && ctx.Err() != nil) {
			q.mu.Unlock()
			return false
		}
		partIdx, popped := q.popHeaviestUnstartedLocked()
		if !popped {
			q.mu.Unlock()
			return false
		}
		q.pendingClaims--
		// wg.Add(1) runs while holding q.mu with !q.closing, strictly
		// happening-before coordinator sets q.closing = true and calls wg.Wait().
		wg.Add(1)
		committed = true
		q.mu.Unlock()

		go func(initialPart int) {
			// Independent LIFO defers guarantee first-panic/Goexit capture
			// runs before cleanup callbacks, cleanup panics/Goexit never
			// overwrite an earlier worker panic or go unobserved, claim
			// release still executes if reportWanted panics, and wg.Done()
			// always fires.
			defer wg.Done()
			yielded := false
			defer func() {
				if release != nil && !yielded {
					runProtected(release)
				}
			}()
			defer func() {
				q.mu.Lock()
				q.activeHelpers--
				shouldReport := false
				wanted := 0
				if !q.closing && q.lastReportedWanted > 0 {
					if achievable := q.achievableStandardShardsLocked(); achievable < q.lastReportedWanted {
						q.lastReportedWanted = achievable
						shouldReport = true
						wanted = achievable
					}
				}
				q.mu.Unlock()
				if shouldReport {
					runProtected(func() { reportWanted(wanted) })
				}
			}()
			completed := false
			defer func() {
				if r := recover(); r != nil {
					recordPanic(r)
				} else if !completed {
					recordPanic(nil)
				}
			}()
			tryYieldHelper := func(unstartedPart int) bool {
				if claim.TryYield == nil {
					return false
				}
				q.mu.Lock()
				if q.primaryDone {
					q.mu.Unlock()
					return false
				}
				q.yieldingHelpers++
				q.mu.Unlock()
				didYield := false
				defer func() {
					q.mu.Lock()
					if didYield {
						if unstartedPart >= 0 {
							q.unstarted = append(q.unstarted, unstartedPart)
						}
						q.lastYieldAt = elasticClockNow()
					}
					q.yieldingHelpers--
					if didYield || q.yieldingHelpers == 0 {
						q.cond.Broadcast()
					}
					q.mu.Unlock()
				}()
				if !claim.TryYield() {
					return false
				}
				yielded = true
				didYield = true
				return true
			}

			partIdx := initialPart
			if aborted.Load() || (ctx != nil && ctx.Err() != nil) {
				completed = true
				return
			}
			// Pre-NewChecker yield before constructing either worker state or checker.
			if tryYieldHelper(partIdx) {
				completed = true
				return
			}
			var lint func(int, *checker.Checker)
			for partIdx >= 0 && !aborted.Load() && (ctx == nil || ctx.Err() == nil) {
				part := q.partitions[partIdx]
				func() {
					var helperChk *checker.Checker
					defer func() {
						if helperChk != nil && !helperChk.WasCanceled() {
							if diags := helperChk.GetGlobalDiagnostics(); len(diags) > 0 {
								q.mu.Lock()
								q.retiredGlobals = append(q.retiredGlobals, diags...)
								q.mu.Unlock()
							}
						}
						helperChk = nil
					}()
					helperChk, _ = checker.NewChecker(p.program, nil)
					if lint == nil {
						lint = newWorker()
					}
					helperFiles := 0
					for pos := part.start; pos < part.end; pos++ {
						if aborted.Load() || (ctx != nil && ctx.Err() != nil) {
							return
						}
						fileWeight, shouldReportWork, workSeq, estWorkUs, shouldReportWanted, wanted := q.consumeFile(pos)
						if shouldReportWork {
							reportProgress(workSeq, estWorkUs)
						}
						if shouldReportWanted {
							reportWanted(wanted)
						}
						helperFiles++
						if helperFiles <= elasticWarmSkipFiles {
							// Exclude each fresh checker's warm-up window from recentSamples
							// so cold type-cache population never pollutes steady throughput.
							lint(pos, helperChk)
						} else {
							fileStart := elasticClockNow()
							lint(pos, helperChk)
							if rp, rSeq, rEst := q.recordSteadyFile(fileWeight, elasticClockNow().Sub(fileStart)); rp {
								reportProgress(rSeq, rEst)
							}
						}
						for maybeScaleUp() {
						}
					}
				}()
				if aborted.Load() || (ctx != nil && ctx.Err() != nil) {
					break
				}
				nextPart, hasNext := q.popUnstartedHelper()
				if !hasNext {
					break
				}
				partIdx = nextPart
				if tryYieldHelper(partIdx) {
					break
				}
			}
			completed = true
		}(partIdx)
		return true
	}

	func() {
		// Independent LIFO defers guarantee exact ordering even on panic/Goexit:
		//   1. inner worker panic/Goexit capture (sets aborted=true immediately)
		//   2. set q.closing = true, pin lastReportedWanted = 0, reportWanted(0)
		//      (blocks delayed helper reportWanted(>0) before notifyPrimaryDone)
		//   3. notifyPrimaryDone() (releases primary CPU shard; protected so a
		//      panic immediately sets aborted=true before wg.Wait())
		//   4. wg.Wait() (joins all helpers before flushing progress or globals)
		//   5. flush reportProgress(finalSeq, 0) on early cancel/panic
		//   6. publishRetiredGlobals(q.retiredGlobals) (atomic view update)
		//   7. releasePrimarySlot() (releases retained-checker accounting, then unlocks primarySlot.mu)
		defer runProtected(releasePrimarySlot)
		defer runProtected(func() {
			publishRetiredGlobals(q.retiredGlobals)
		})
		workProgressStarted := false
		defer func() {
			if !workProgressStarted {
				return
			}
			q.mu.Lock()
			needsZero := q.remainingWeight > 0
			var finalSeq uint64
			if needsZero {
				q.remainingWeight = 0
				q.lastReportedWeight = 0
				q.progressSeq++
				finalSeq = q.progressSeq
			}
			q.mu.Unlock()
			if needsZero {
				runProtected(func() { reportProgress(finalSeq, 0) })
			}
		}()
		defer wg.Wait()
		defer runProtected(notifyPrimaryDone)
		defer func() {
			q.mu.Lock()
			q.closing = true
			q.lastReportedWanted = 0
			q.mu.Unlock()
			runProtected(func() { reportWanted(0) })
		}()
		completed := false
		defer func() {
			if r := recover(); r != nil {
				recordPanic(r)
			} else if !completed {
				recordPanic(nil)
			}
		}()
		if opts.OnStarted != nil {
			opts.OnStarted()
		}
		q.mu.Lock()
		q.progressSeq++
		initSeq := q.progressSeq
		initWorkUs := q.estimatedRemainingWorkUsLocked()
		initialWanted := q.achievableStandardShardsLocked()
		q.lastReportedWanted = initialWanted
		q.mu.Unlock()
		if opts.OnWorkProgress != nil {
			reportProgress(initSeq, initWorkUs)
			workProgressStarted = true
		}
		reportWanted(initialWanted)
		// Spawn immediately available helpers before constructing primary's
		// partition checker so cold checker initialization overlaps in parallel.
		for maybeScaleUp() {
		}
		if opts.OnRampUpDone != nil {
			opts.OnRampUpDone()
		}
		var lint func(int, *checker.Checker)
		partIdx := 0
		for partIdx >= 0 && !aborted.Load() && (ctx == nil || ctx.Err() == nil) {
			part := q.partitions[partIdx]
			func() {
				var partChk *checker.Checker
				defer func() {
					if partChk != nil && !partChk.WasCanceled() {
						if diags := partChk.GetGlobalDiagnostics(); len(diags) > 0 {
							q.mu.Lock()
							q.retiredGlobals = append(q.retiredGlobals, diags...)
							q.mu.Unlock()
						}
					}
					partChk = nil
				}()
				partChk, _ = checker.NewChecker(p.program, nil)
				if lint == nil {
					lint = newWorker()
				}
				partFiles := 0
				for pos := part.start; pos < part.end; pos++ {
					if aborted.Load() || (ctx != nil && ctx.Err() != nil) {
						return
					}
					fileWeight, shouldReportWork, workSeq, estWorkUs, shouldReportWanted, wanted := q.consumeFile(pos)
					if shouldReportWork {
						reportProgress(workSeq, estWorkUs)
					}
					if shouldReportWanted {
						reportWanted(wanted)
					}
					partFiles++
					if partFiles <= elasticWarmSkipFiles {
						lint(pos, partChk)
					} else {
						fileStart := elasticClockNow()
						lint(pos, partChk)
						if rp, rSeq, rEst := q.recordSteadyFile(fileWeight, elasticClockNow().Sub(fileStart)); rp {
							reportProgress(rSeq, rEst)
						}
					}
					for maybeScaleUp() {
					}
				}
			}()
			if aborted.Load() || (ctx != nil && ctx.Err() != nil) {
				break
			}
			nextPart, hasNext := q.popUnstartedPrimary()
			if !hasNext {
				break
			}
			partIdx = nextPart
		}
		completed = true
	}()
	if aborted.Load() {
		panic(panicVal)
	}
	return true
}
