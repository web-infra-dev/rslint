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
	elasticAdaptiveBurstMaxCheckers     = 16
	elasticMaxCheckersMidThreshold      = 12_000
	elasticLargeGraphRampStart          = 4_000
	elasticMinSpawnHalfFiles            = 10
	elasticMinSpawnHalfWeight           = 1000
	elasticLargeGraphMinSpawnHalfFiles  = largeGraphTargetsPerChecker
	elasticLargeGraphMinSpawnHalfWeight = 6400
	elasticBurstMinHalfFiles            = 32
	elasticBurstMinHalfWeight           = 24_000
	elasticBurstSharedFloorWeight       = 40_000
	elasticBurstMinSteadyFiles          = 8
	elasticProgressCalibrationFiles     = 4
	elasticProgressPriorFiles           = 16
	elasticRecentWindowSize             = 32
	elasticHelperWarmSampleFiles        = 4
	elasticDefaultNsPerWeight           = 5_000 // 5 us/syntax-weight empirical prior (preserves AST-size ranking at t=0)
	elasticDefaultWorkUsPerFile         = 5_000 // fast-path / pre-load prior (~1000 weight/file x 5 us/weight)
	elasticMaxReportedWorkUs            = int64(1) << 40
	elasticStandardMinPayoffMultiplier  = 1.25
	elasticBurstMinPayoffMultiplier     = 4
	elasticPostYieldCooldown            = 150 * time.Millisecond
	elasticMaxPostYieldCooldown         = 500 * time.Millisecond
	elasticMinActiveStealWeight         = 200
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
	// elasticAdaptiveBurstMaxCheckers) for solo large, light-dependency Programs
	// once real cold startup cost and steady throughput prove high payoff.
	AdaptiveBurstCap int

	// TryClaim requests one additional CPU shard and memory headroom for an
	// on-demand helper checker. burst is true only when expanding above the
	// standard per-Program cap after payoff verification.
	TryClaim func(burst bool) (claim ElasticHelperClaim, ok bool)

	// OnStarted is invoked once immediately after the elastic run claims the
	// uninitialized pool and installs its single primary checker slot.
	OnStarted func()

	// OnRampUpDone is invoked once after the initial t=0 helper ramp-up settles
	// (including on the fast single-checker path) so the caller can immediately
	// refund any unused pre-reserved elastic memory headroom.
	OnRampUpDone func()

	// OnPrimaryDone is invoked once after the primary worker releases its pool
	// slot and before waiting for any remaining helper checkers to join.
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
	if p == nil || p.program.SingleThreaded() || p.view.Load() != nil {
		return false
	}
	if opts := p.program.Options(); opts != nil && opts.Checkers != nil {
		return false
	}
	return true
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
		slot := p.newCheckerSlot()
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
		// A nil (early-exit before init) or canceled tsgo checker is unusable
		// (subsequent checkNotCanceled calls panic), so ensure a live checker
		// before releasing the slot lock.
		if slot.checker == nil || slot.checker.WasCanceled() {
			slot.checker, _ = checker.NewChecker(p.program, nil)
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

type elasticWorkerRange struct {
	next     int
	end      int
	orphaned bool // set while a helper yields so active workers adopt its unstarted tail whole
}

type elasticSteadySample struct {
	weight int64
	ns     int64
}

// elasticRangeQueue partitions target files into contiguous syntax-weighted
// ranges in the caller's original target order. Standard spawning
// (1..baseMaxCheckers) requires substantial remaining work per half (scaled
// smoothly with graph size and shared non-target weight, and once calibrated,
// measured savings >= 1.25x isolated cold startup cost); adaptive burst
// spawning (baseMaxCheckers..burstMaxCheckers) requires a single completed
// burst probe sample and progressive concurrency-scaled payoff
// (>= (4 + extraIndex) x effective cold/duplication cost). Already-warm workers
// adopt orphaned ranges whole in contiguous order and bisect active ranges to
// eliminate straggler tails without extra checkers.
type elasticRangeQueue struct {
	mu                   sync.Mutex
	prefixWeight         []int64
	ranges               []*elasticWorkerRange
	retiredGlobals       []*ast.Diagnostic
	activeHelpers        int
	baseMaxCheckers      int
	burstMaxCheckers     int
	minHalfFiles         int
	minHalfWeight        int64
	initialMinHalfWeight int64
	priorSampleWeight    int64
	remainingWeight      int64
	lastReportedWeight   int64
	reportStep           int64
	progressSeq          uint64
	lastReportedWanted   int
	newCheckerNs         int64
	coldStartNs          int64
	coldStartWeight      int64
	helperWarmExcessNs   float64
	helperWarmSamples    int
	burstProbeInFlight   bool
	burstProbeRecorded   bool
	steadyFiles          int
	recentSamples        [elasticRecentWindowSize]elasticSteadySample
	recentIdx            int
	recentCount          int
	recentWeight         int64
	recentNs             int64
	lastYieldAt          time.Time
	primaryDone          bool
	closing              bool
}

func (q *elasticRangeQueue) recordColdStartup(weight int64, newCheckerDur time.Duration, totalColdDur time.Duration) {
	totalNs := max(int64(1), totalColdDur.Nanoseconds())
	newNs := max(int64(0), min(totalNs, newCheckerDur.Nanoseconds()))
	w := max(int64(1), weight)
	q.mu.Lock()
	q.newCheckerNs = newNs
	q.coldStartNs = totalNs
	q.coldStartWeight = w
	q.mu.Unlock()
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

// recordHelperWarmCost captures a helper's excess early-file cost above the
// warm steady-state rate, automatically measuring real shared type-graph
// duplication even when heavy shared types live inside target files. When
// completeBurstProbe is true, it also unlocks burst expansion beyond the first
// burst probe helper.
func (q *elasticRangeQueue) recordHelperWarmCost(weight int64, d time.Duration, completeBurstProbe bool) {
	if weight <= 0 {
		return
	}
	ns := max(int64(1), d.Nanoseconds())
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.steadyFiles < elasticProgressCalibrationFiles || q.recentWeight <= 0 || q.recentNs <= 0 {
		return
	}
	expectedSteadyNs := float64(weight) * (float64(q.recentNs) / float64(q.recentWeight))
	excess := float64(ns) - expectedSteadyNs
	if excess < 0 {
		excess = 0
	}
	q.helperWarmExcessNs += excess
	q.helperWarmSamples++
	if completeBurstProbe {
		q.burstProbeRecorded = true
		q.burstProbeInFlight = false
	}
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

func (q *elasticRangeQueue) effectiveColdCostNsLocked(includeHelperDup bool) float64 {
	if q.coldStartNs <= 0 {
		return 0
	}
	isolated := float64(q.coldStartNs)
	if q.recentWeight > 0 && q.recentNs > 0 && q.coldStartWeight > 0 {
		expectedFirstSteady := float64(q.coldStartWeight) * (float64(q.recentNs) / float64(q.recentWeight))
		// Subtract the first file's steady-state cost so an unusually large
		// first file does not inflate cold startup cost, while never falling
		// below the directly measured NewChecker construction cost (or a 2ms
		// minimum floor when NewChecker is instantaneous on virtual clocks).
		floorNs := max(float64(q.newCheckerNs), min(float64(q.coldStartNs), float64(2*time.Millisecond)))
		isolated = max(floorNs, float64(q.coldStartNs)-expectedFirstSteady)
	}
	if includeHelperDup && q.helperWarmSamples > 0 {
		avgHelperDup := q.helperWarmExcessNs / float64(q.helperWarmSamples)
		isolated = max(isolated, avgHelperDup)
	}
	return isolated
}

func (q *elasticRangeQueue) payoffMetLocked(savedWeight int64, minPayoff float64, burst bool) bool {
	if savedWeight <= 0 {
		return false
	}
	if !burst {
		// Allow initial t=0 ramp-up before steady throughput is calibrated;
		// once elasticProgressCalibrationFiles complete, require exact split
		// savings >= minPayoff x isolated cold startup cost so fast tiny
		// packages stay single-checker without tail-file complexity skewing
		// standard 1..4 checker scaling.
		if q.steadyFiles < elasticProgressCalibrationFiles || q.coldStartNs <= 0 || q.recentWeight <= 0 || q.recentNs <= 0 {
			return true
		}
		savedTimeNs := float64(savedWeight) * (float64(q.recentNs) / float64(q.recentWeight))
		return savedTimeNs >= minPayoff*q.effectiveColdCostNsLocked(false)
	}
	if q.steadyFiles < elasticBurstMinSteadyFiles ||
		q.coldStartNs <= 0 ||
		q.recentWeight <= 0 ||
		q.recentNs <= 0 {
		return false
	}
	savedTimeNs := float64(savedWeight) * (float64(q.recentNs) / float64(q.recentWeight))
	return savedTimeNs >= minPayoff*q.effectiveColdCostNsLocked(true)
}

func (q *elasticRangeQueue) spawnLimitsForCurrentLocked() (minFiles int, minWeight int64, minPayoff float64, burst bool, allowed bool) {
	if !q.lastYieldAt.IsZero() {
		coldCooldown := time.Duration(min(q.coldStartNs, int64(elasticMaxPostYieldCooldown)/2)) * 2
		cooldown := min(elasticMaxPostYieldCooldown, max(elasticPostYieldCooldown, coldCooldown))
		if elasticClockNow().Sub(q.lastYieldAt) < cooldown {
			return 0, 0, 0, false, false
		}
	}
	current := q.activeHelpers + 1
	if current < q.baseMaxCheckers {
		minW := q.minHalfWeight
		if q.steadyFiles < elasticProgressCalibrationFiles {
			minW = max(minW, q.initialMinHalfWeight)
		}
		return q.minHalfFiles, minW, elasticStandardMinPayoffMultiplier, false, true
	}
	if current < q.burstMaxCheckers {
		if q.steadyFiles < elasticBurstMinSteadyFiles {
			return 0, 0, 0, true, false
		}
		// Closed-loop burst probing: spawn at most one burst probe helper
		// before that burst probe completes its four-file warm-up sample and
		// confirms the duplicated type-graph overhead still satisfies the
		// progressive burst payoff. Standard helpers cannot bypass this gate.
		if !q.burstProbeRecorded && (q.burstProbeInFlight || current > q.baseMaxCheckers) {
			return 0, 0, 0, true, false
		}
		// Compute target burst multiplier once before activeHelpers++ so pre-check
		// and splitForSpawnLocked enforce the exact same threshold (4x, 5x, 6x, 7x...).
		extraIdx := current - q.baseMaxCheckers
		return elasticBurstMinHalfFiles, elasticBurstMinHalfWeight, float64(elasticBurstMinPayoffMultiplier + extraIdx), true, true
	}
	return 0, 0, 0, false, false
}

func (q *elasticRangeQueue) heaviestSpawnCandidateLocked(minFiles int, minWeight int64, minPayoff float64, burst bool) (*elasticWorkerRange, int, bool) {
	var best *elasticWorkerRange
	var bestSaved int64
	bestMid := 0
	for _, r := range q.ranges {
		rem := r.end - r.next
		if rem < 2*minFiles {
			continue
		}
		remWeight := q.prefixWeight[r.end] - q.prefixWeight[r.next]
		if remWeight < 2*minWeight {
			continue
		}
		target := q.prefixWeight[r.next] + remWeight/2
		k := sort.Search(rem, func(i int) bool {
			return q.prefixWeight[r.next+i] >= target
		})
		mid := max(r.next+minFiles, min(r.end-minFiles, r.next+k))
		leftWeight := q.prefixWeight[mid] - q.prefixWeight[r.next]
		rightWeight := q.prefixWeight[r.end] - q.prefixWeight[mid]
		if leftWeight < minWeight || rightWeight < minWeight {
			continue
		}
		savedWeight := min(leftWeight, rightWeight)
		if !q.payoffMetLocked(savedWeight, minPayoff, burst) {
			continue
		}
		if savedWeight > bestSaved {
			best = r
			bestSaved = savedWeight
			bestMid = mid
		}
	}
	return best, bestMid, best != nil
}

func (q *elasticRangeQueue) splitForSpawnLocked(minFiles int, minWeight int64, minPayoff float64, burst bool) (lo int, hi int, ok bool) {
	best, mid, found := q.heaviestSpawnCandidateLocked(minFiles, minWeight, minPayoff, burst)
	if !found {
		return 0, 0, false
	}
	lo, hi = mid, best.end
	best.end = mid
	return lo, hi, true
}

// achievableStandardShardsLocked returns the maximum standard (non-burst)
// checker count this queue can still usefully occupy: running workers plus any
// additional standard splits remaining ranges can yield, capped at baseMaxCheckers.
// Once no unstarted work remains (remainingWeight == 0), returns 0 so active
// siblings never reserve shards for future claims that can no longer occur.
func (q *elasticRangeQueue) achievableStandardShardsLocked() int {
	if q.closing || q.primaryDone || q.remainingWeight == 0 {
		return 0
	}
	current := 1 + q.activeHelpers
	additional := 0
	for _, r := range q.ranges {
		rem := r.end - r.next
		if rem < 2*q.minHalfFiles {
			continue
		}
		remWeight := q.prefixWeight[r.end] - q.prefixWeight[r.next]
		if remWeight < 2*q.minHalfWeight {
			continue
		}
		byFiles := rem/q.minHalfFiles - 1
		byWeight := int(min(int64(q.baseMaxCheckers), remWeight/q.minHalfWeight-1))
		additional += max(0, min(byFiles, byWeight))
		if current+additional >= q.baseMaxCheckers {
			return q.baseMaxCheckers
		}
	}
	return min(q.baseMaxCheckers, current+additional)
}

func (q *elasticRangeQueue) consumeWeightLocked(w int64) (reportWeight bool, seq uint64, estWorkUs int64, reportWanted bool, wanted int) {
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
	return reportWeight, seq, estWorkUs, reportWanted, wanted
}

func (q *elasticRangeQueue) nextOrSteal(own *elasticWorkerRange, isPrimary bool) (fileIdx int, fileWeight int64, ok bool, reportProgress bool, progressSeq uint64, estWorkUs int64, reportWanted bool, wanted int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if own.next < own.end {
		pos := own.next
		own.next++
		w := q.prefixWeight[pos+1] - q.prefixWeight[pos]
		rp, seq, rem, rw, want := q.consumeWeightLocked(w)
		return pos, w, true, rp, seq, rem, rw, want
	}
	// Prefer adopting an entire orphaned range (left by a cooperatively yielded
	// helper) in contiguous source order before bisecting an active worker.
	var bestOrphan *elasticWorkerRange
	var bestOrphanWeight int64
	for _, r := range q.ranges {
		if !r.orphaned || r.next >= r.end {
			continue
		}
		w := q.prefixWeight[r.end] - q.prefixWeight[r.next]
		if w > bestOrphanWeight {
			bestOrphan = r
			bestOrphanWeight = w
		}
	}
	if bestOrphan != nil {
		lo, hi := bestOrphan.next, bestOrphan.end
		bestOrphan.end = bestOrphan.next
		bestOrphan.orphaned = false
		own.next = lo + 1
		own.end = hi
		w := q.prefixWeight[lo+1] - q.prefixWeight[lo]
		rp, seq, rem, rw, want := q.consumeWeightLocked(w)
		return lo, w, true, rp, seq, rem, rw, want
	}
	var best *elasticWorkerRange
	var bestWeight int64
	for _, r := range q.ranges {
		if r.next >= r.end {
			continue
		}
		w := q.prefixWeight[r.end] - q.prefixWeight[r.next]
		if w > bestWeight {
			best = r
			bestWeight = w
		}
	}
	if best == nil {
		if isPrimary {
			// Primary only sets primaryDone once EVERY range in q.ranges is
			// empty, guaranteeing no helper can ever orphan unstarted files
			// after primary exits.
			q.primaryDone = true
		}
		return 0, 0, false, false, 0, 0, false, 0
	}
	rem := best.end - best.next
	// For non-primary helpers, skip stealing a single tiny tail file (e.g. a
	// short barrel re-export) from its already-warm owner to avoid paying cold
	// cross-module type-cache cost for negligible work. Primary never skips.
	if !isPrimary && rem == 1 && bestWeight < elasticMinActiveStealWeight {
		return 0, 0, false, false, 0, 0, false, 0
	}
	if rem == 1 {
		pos := best.next
		best.end = best.next
		w := q.prefixWeight[pos+1] - q.prefixWeight[pos]
		rp, seq, remW, rw, want := q.consumeWeightLocked(w)
		return pos, w, true, rp, seq, remW, rw, want
	}
	target := q.prefixWeight[best.next] + bestWeight/2
	k := sort.Search(rem, func(i int) bool {
		return q.prefixWeight[best.next+i] >= target
	})
	mid := max(best.next+1, min(best.end-1, best.next+k))
	lo, hi := mid, best.end
	best.end = mid
	own.next = lo + 1
	own.end = hi
	w := q.prefixWeight[lo+1] - q.prefixWeight[lo]
	rp, seq, remW, rw, want := q.consumeWeightLocked(w)
	return lo, w, true, rp, seq, remW, rw, want
}

// runElasticNativeLint runs native lint over files starting from a single
// primary pool checker and spawning ephemeral helper checkers on demand while
// CPU and memory headroom permit. When the pool was already initialized (for
// example by an earlier --type-check pass), SingleThreaded is set, explicit
// compilerOptions.Checkers overrides the pool shape, or ctx is already
// canceled, it returns handled=false. Callers passing a cancelable context
// should check ctx.Err() before falling back to static sharding.
func (p *reclaimableCheckerPool) runElasticNativeLint(
	ctx context.Context,
	files []*ast.SourceFile,
	opts ElasticNativeLintOptions,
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
	minHalfFiles, minHalfWeight := elasticSpawnThresholds(len(sourceFiles))

	p.initMu.Lock()
	if p.view.Load() != nil {
		p.initMu.Unlock()
		return false
	}
	primarySlot := p.newCheckerSlot()
	// Lock primarySlot before publishing p.view so no concurrent GetChecker can
	// observe primarySlot until the primary worker constructs and releases it.
	primarySlot.mu.Lock()
	p.configuredCount = 1
	p.targetPaths = nil
	p.view.Store(&checkerPoolView{
		slots: []*checkerSlot{primarySlot},
	})
	p.initMu.Unlock()

	primaryUnlocked := false
	unlockPrimary := func() {
		if !primaryUnlocked {
			primaryUnlocked = true
			if opts.OnPrimaryDone != nil {
				defer opts.OnPrimaryDone()
			}
			primarySlot.unlock()
		}
	}

	// Fast path: too few files or no claim callback to ever spawn a helper.
	if len(files) < 2*minHalfFiles || max(baseMaxCheckers, opts.AdaptiveBurstCap) <= 1 || opts.TryClaim == nil {
		defer unlockPrimary()
		if opts.OnStarted != nil {
			opts.OnStarted()
		}
		if opts.OnWantedShards != nil {
			opts.OnWantedShards(1)
		}
		if opts.OnWorkProgress != nil {
			fastWorkUs := max(int64(1), min(elasticMaxReportedWorkUs, int64(len(files))*elasticDefaultWorkUsPerFile))
			opts.OnWorkProgress(fastWorkUs)
			defer opts.OnWorkProgress(0)
		}
		if opts.OnRampUpDone != nil {
			opts.OnRampUpDone()
		}
		primarySlot.checker, _ = checker.NewChecker(p.program, nil)
		lint := newWorker()
		chk := primarySlot.checker
		for i := range files {
			if ctx != nil && ctx.Err() != nil {
				break
			}
			lint(i, chk)
		}
		return true
	}

	sharedWeight := sharedGraphWeight(p.program, sourceFiles, files)
	prefixWeight := make([]int64, len(files)+1)
	for i, sf := range files {
		prefixWeight[i+1] = prefixWeight[i] + fileSyntaxWeight(sf)
	}
	totalWeight := prefixWeight[len(files)]
	// Guard pre-calibration (t=0) blind helper spawns with a gentle shared
	// declaration floor (capped at elasticLargeGraphMinSpawnHalfWeight) so tiny
	// micro-packages carrying large .d.ts graphs stay single-checker at t=0
	// without throttling ordinary medium apps; after elasticProgressCalibrationFiles,
	// real measured payoffMetLocked takes over with the standard minHalfWeight.
	initialMinHalfWeight := max(minHalfWeight, min(sharedWeight/32, elasticLargeGraphMinSpawnHalfWeight))
	burstMaxCheckers := baseMaxCheckers
	if opts.AdaptiveBurstCap > baseMaxCheckers &&
		len(files) >= 2*elasticBurstMinHalfFiles {
		// Smooth partitioned-work vs duplicated-graph burst bound: each checker
		// owns totalWeight/K partitioned target work while duplicating
		// sharedWeight (non-target declarations/imports) plus a baseline lib
		// floor; online burst probe warm-up cost further bounds burst when
		// shared generic graphs live inside target files themselves.
		capLimit := min(opts.AdaptiveBurstCap, elasticAdaptiveBurstMaxCheckers, len(files))
		denom := sharedWeight + elasticBurstSharedFloorWeight
		if denom > 0 {
			if maxUseful := totalWeight / denom; maxUseful > int64(baseMaxCheckers) {
				burstMaxCheckers = int(min(maxUseful, int64(capLimit)))
			}
		}
	}
	avgFileWeight := max(int64(1), totalWeight/int64(max(1, len(files))))
	priorSampleWeight := avgFileWeight * elasticProgressPriorFiles
	primaryRange := &elasticWorkerRange{next: 0, end: len(files)}
	q := &elasticRangeQueue{
		prefixWeight:         prefixWeight,
		ranges:               []*elasticWorkerRange{primaryRange},
		baseMaxCheckers:      baseMaxCheckers,
		burstMaxCheckers:     burstMaxCheckers,
		minHalfFiles:         minHalfFiles,
		minHalfWeight:        minHalfWeight,
		initialMinHalfWeight: initialMinHalfWeight,
		priorSampleWeight:    priorSampleWeight,
		remainingWeight:      totalWeight,
		lastReportedWeight:   totalWeight,
		reportStep:           max(int64(1), totalWeight/16),
		lastReportedWanted:   baseMaxCheckers,
	}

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

	var (
		wg        sync.WaitGroup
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
		minFiles, minWeight, minPayoff, burst, allowed := q.spawnLimitsForCurrentLocked()
		if !allowed {
			q.mu.Unlock()
			return false
		}
		if _, _, found := q.heaviestSpawnCandidateLocked(minFiles, minWeight, minPayoff, burst); !found {
			q.mu.Unlock()
			return false
		}
		isBurstProbe := burst && !q.burstProbeRecorded
		if isBurstProbe {
			q.burstProbeInFlight = true
		}
		q.activeHelpers++
		q.mu.Unlock()

		var release func()
		committed := false
		defer func() {
			if committed {
				return
			}
			q.mu.Lock()
			if isBurstProbe {
				q.burstProbeInFlight = false
			}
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
		lo, hi, splitOK := q.splitForSpawnLocked(minFiles, minWeight, minPayoff, burst)
		if !splitOK {
			q.mu.Unlock()
			return false
		}
		helperRange := &elasticWorkerRange{next: lo, end: hi}
		q.ranges = append(q.ranges, helperRange)
		// Measure helper warm-up duplication exclusively on burst helpers:
		// effectiveColdCostNsLocked only incorporates helperWarmExcessNs for
		// burst payoff checks, so excluding standard helpers prevents delayed
		// standard helpers from diluting or poisoning burst duplication cost.
		measureWarm := burst
		// wg.Add(1) runs while holding q.mu with !q.closing, strictly
		// happening-before coordinator sets q.closing = true and calls wg.Wait().
		wg.Add(1)
		committed = true
		q.mu.Unlock()

		go func(measureWarm, isBurstProbe bool) {
			// Independent LIFO defers guarantee wg.Done() and panic capture
			// still run even if helper cleanup or caller release() panics.
			defer wg.Done()
			completed := false
			defer func() {
				if r := recover(); r != nil {
					recordPanic(r)
				} else if !completed {
					recordPanic(nil)
				}
			}()
			yielded := false
			defer func() {
				if release != nil && !yielded {
					release()
				}
			}()
			defer func() {
				q.mu.Lock()
				if isBurstProbe {
					q.burstProbeInFlight = false
				}
				q.activeHelpers--
				shouldReport := false
				wanted := 0
				if q.lastReportedWanted > 0 {
					if achievable := q.achievableStandardShardsLocked(); achievable < q.lastReportedWanted {
						q.lastReportedWanted = achievable
						shouldReport = true
						wanted = achievable
					}
				}
				q.mu.Unlock()
				if shouldReport {
					reportWanted(wanted)
				}
			}()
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
			tryYieldHelper := func() bool {
				if claim.TryYield == nil {
					return false
				}
				q.mu.Lock()
				canTryYield := !q.primaryDone
				q.mu.Unlock()
				if !canTryYield {
					return false
				}
				if !claim.TryYield() {
					return false
				}
				yielded = true
				// Primary only sets primaryDone when every range in q.ranges is
				// empty (regardless of orphaned), so if helperRange still holds
				// unstarted files, primary is guaranteed still running and will
				// adopt helperRange whole once orphaned is set.
				q.mu.Lock()
				helperRange.orphaned = true
				q.lastYieldAt = elasticClockNow()
				q.mu.Unlock()
				return true
			}
			if aborted.Load() || (ctx != nil && ctx.Err() != nil) || tryYieldHelper() {
				completed = true
				return
			}
			var warmStart time.Time
			if measureWarm {
				warmStart = elasticClockNow()
			}
			helperChk, _ = checker.NewChecker(p.program, nil)
			lint := newWorker()
			helperFiles := 0
			var warmWeight int64
			for !aborted.Load() && (ctx == nil || ctx.Err() == nil) {
				if tryYieldHelper() {
					break
				}
				fileIdx, fileWeight, ok, shouldReportWork, workSeq, estWorkUs, shouldReportWanted, wanted := q.nextOrSteal(helperRange, false)
				if !ok {
					break
				}
				if shouldReportWork {
					reportProgress(workSeq, estWorkUs)
				}
				if shouldReportWanted {
					reportWanted(wanted)
				}
				helperFiles++
				if helperFiles <= elasticHelperWarmSampleFiles {
					// Exclude each fresh helper's warm-up window from recentSamples
					// so cold type-cache population never pollutes the warm
					// steady-state baseline or distorts recordHelperWarmCost.
					lint(fileIdx, helperChk)
					if measureWarm {
						warmWeight += fileWeight
						if helperFiles == elasticHelperWarmSampleFiles {
							q.recordHelperWarmCost(warmWeight, elasticClockNow().Sub(warmStart), isBurstProbe)
						}
					}
				} else {
					fileStart := elasticClockNow()
					lint(fileIdx, helperChk)
					fileDur := elasticClockNow().Sub(fileStart)
					if rp, rSeq, rEst := q.recordSteadyFile(fileWeight, fileDur); rp {
						reportProgress(rSeq, rEst)
					}
				}
				for maybeScaleUp() {
				}
			}
			completed = true
		}(measureWarm, isBurstProbe)
		return true
	}

	func() {
		// Split closing, unlockPrimary, and wg.Wait into independent LIFO
		// defers so a panic in unlockPrimary() can never bypass wg.Wait().
		defer func() {
			if r := recover(); r != nil {
				recordPanic(r)
			}
		}()
		defer wg.Wait()
		defer unlockPrimary()
		defer func() {
			q.mu.Lock()
			q.closing = true
			q.mu.Unlock()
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
		reportProgress(initSeq, initWorkUs)
		reportWanted(initialWanted)
		// Spawn immediately available standard helpers before constructing
		// primarySlot's checker so cold checker initialization overlaps in parallel.
		for maybeScaleUp() {
		}
		if opts.OnRampUpDone != nil {
			opts.OnRampUpDone()
		}
		coldStart := elasticClockNow()
		primarySlot.checker, _ = checker.NewChecker(p.program, nil)
		newCheckerDur := elasticClockNow().Sub(coldStart)
		lint := newWorker()
		chk := primarySlot.checker
		firstFile := true
		for !aborted.Load() && (ctx == nil || ctx.Err() == nil) {
			fileIdx, fileWeight, ok, shouldReportWork, workSeq, estWorkUs, shouldReportWanted, wanted := q.nextOrSteal(primaryRange, true)
			if !ok {
				break
			}
			if shouldReportWork {
				reportProgress(workSeq, estWorkUs)
			}
			if shouldReportWanted {
				reportWanted(wanted)
			}
			if firstFile {
				lint(fileIdx, chk)
				q.recordColdStartup(fileWeight, newCheckerDur, elasticClockNow().Sub(coldStart))
				firstFile = false
			} else {
				fileStart := elasticClockNow()
				lint(fileIdx, chk)
				if rp, rSeq, rEst := q.recordSteadyFile(fileWeight, elasticClockNow().Sub(fileStart)); rp {
					reportProgress(rSeq, rEst)
				}
			}
			for maybeScaleUp() {
			}
		}
		completed = true
	}()
	if len(q.retiredGlobals) > 0 {
		p.retireGlobalDiagnostics(q.retiredGlobals)
	}
	if aborted.Load() {
		panic(panicVal)
	}
	return true
}

func (p *reclaimableCheckerPool) retireGlobalDiagnostics(diags []*ast.Diagnostic) {
	if len(diags) == 0 {
		return
	}
	p.initMu.Lock()
	defer p.initMu.Unlock()
	v := p.view.Load()
	if v == nil {
		return
	}
	for _, slot := range v.slots {
		slot.mu.Lock()
	}
	merged := make([]*ast.Diagnostic, 0, len(v.retiredGlobals)+len(diags))
	merged = append(merged, v.retiredGlobals...)
	merged = append(merged, diags...)
	merged = compiler.SortAndDeduplicateDiagnostics(merged)
	p.view.Store(&checkerPoolView{
		slots:            v.slots,
		fileAssociations: v.fileAssociations,
		retiredGlobals:   merged,
	})
	for i := len(v.slots) - 1; i >= 0; i-- {
		v.slots[i].mu.Unlock()
	}
}
