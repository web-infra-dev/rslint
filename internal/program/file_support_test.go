package program

import (
	"testing"
	"time"

	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/core"
)

func TestCompilerOptionsSupportFileName(t *testing.T) {
	tests := []struct {
		name     string
		options  *core.CompilerOptions
		fileName string
		want     bool
	}{
		{name: "nil options", fileName: "index.ts", want: false},
		{name: "TypeScript", options: &core.CompilerOptions{}, fileName: "index.ts", want: true},
		{name: "JavaScript disabled", options: &core.CompilerOptions{}, fileName: "index.js", want: false},
		{name: "JavaScript enabled", options: &core.CompilerOptions{AllowJs: core.TSTrue}, fileName: "index.js", want: true},
		{name: "JSON disabled", options: &core.CompilerOptions{ResolveJsonModule: core.TSFalse}, fileName: "data.json", want: false},
		{name: "JSON enabled", options: &core.CompilerOptions{ResolveJsonModule: core.TSTrue}, fileName: "data.json", want: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := CompilerOptionsSupportFileName(test.options, test.fileName); got != test.want {
				t.Fatalf("CompilerOptionsSupportFileName(%q) = %t, want %t", test.fileName, got, test.want)
			}
		})
	}
}

func HasInitializedReclaimableCheckersForTest(t *testing.T, raw *compiler.Program) bool {
	t.Helper()
	if raw == nil {
		t.Fatal("expected non-nil *compiler.Program")
	}
	pool, ok := raw.GetCheckerPool().(*reclaimableCheckerPool)
	if !ok || pool == nil {
		t.Fatalf("expected *reclaimableCheckerPool, got %T", raw.GetCheckerPool())
	}
	return pool.view.Load() != nil
}

func HasCachedResolvedModuleFileForTest(p *Program, fileName string) bool {
	if !p.IsValid() {
		return false
	}
	_, ok := p.cache.resolvedModuleFiles.Load(fileName)
	return ok
}

func SetElasticClockForTest(t *testing.T, fn func() time.Time) {
	t.Helper()
	prev := elasticClockNow
	elasticClockNow = fn
	t.Cleanup(func() { elasticClockNow = prev })
}

func TestElasticSmoothRampAndDeterministicPartitions(t *testing.T) {
	// 1) Smooth spawn-threshold ramp across 4k..20k files (zero step cliffs)
	//    and smooth elasticMaxCheckers step-down (4 -> 3 -> 2).
	prevF, prevW := elasticSpawnThresholds(1000)
	if prevF != elasticMinSpawnHalfFiles || prevW != elasticMinSpawnHalfWeight {
		t.Fatalf("elasticSpawnThresholds(1000) = (%d, %d), want (%d, %d)",
			prevF, prevW, elasticMinSpawnHalfFiles, elasticMinSpawnHalfWeight)
	}
	for _, n := range []int{4000, 8000, 12000, 16000, 20000, 40000} {
		f, w := elasticSpawnThresholds(n)
		if f < prevF || w < prevW {
			t.Fatalf("non-monotonic ramp at %d: (%d,%d) < (%d,%d)", n, f, w, prevF, prevW)
		}
		prevF, prevW = f, w
	}
	if fMid, wMid := elasticSpawnThresholds(12000); fMid != 37 || wMid != 3700 {
		t.Fatalf("elasticSpawnThresholds(12000) = (%d, %d), want (37, 3700)", fMid, wMid)
	}
	if fTop, wTop := elasticSpawnThresholds(20000); fTop != 64 || wTop != 6400 {
		t.Fatalf("elasticSpawnThresholds(20000) = (%d, %d), want (64, 6400)", fTop, wTop)
	}
	if got := elasticMaxCheckers(11999, nil); got != 4 {
		t.Fatalf("elasticMaxCheckers(11999) = %d, want 4", got)
	}
	if got := elasticMaxCheckers(12000, nil); got != 3 {
		t.Fatalf("elasticMaxCheckers(12000) = %d, want 3", got)
	}
	if got := elasticMaxCheckers(20000, nil); got != 2 {
		t.Fatalf("elasticMaxCheckers(20000) = %d, want 2", got)
	}

	// 2) Deterministic partition sizing:
	//    - .d.ts-heavy small package stays 1 partition
	//    - .d.ts-heavy large app scales to 4 standard partitions
	//    - medium light-dep monolith stays at 4 (never 5/6/7 wave-2 stragglers)
	//    - massive light-dep monolith jumps directly to power-of-two 8 partitions
	makePrefix := func(n int, w int64) []int64 {
		p := make([]int64, n+1)
		for i := range n {
			p[i+1] = p[i] + w
		}
		return p
	}
	if parts := buildElasticPartitions(30, makePrefix(30, 400), 1_000_000, 1000, nil); len(parts) != 1 {
		t.Fatalf(".d.ts-heavy small package partitions = %d, want 1", len(parts))
	}
	if parts := buildElasticPartitions(250, makePrefix(250, 1600), 1_000_000, 1000, nil); len(parts) != 4 {
		t.Fatalf(".d.ts-heavy large app partitions = %d, want 4", len(parts))
	}
	if parts := buildElasticPartitions(400, makePrefix(400, 400), 0, 400, nil); len(parts) != 4 {
		t.Fatalf("400-file monolith partitions = %d, want 4 (no 5/6/7 wave-2 straggler)", len(parts))
	}
	if parts := buildElasticPartitions(1200, makePrefix(1200, 354), 0, 1200, nil); len(parts) != 8 {
		t.Fatalf("1200-file light-dep monolith partitions = %d, want 8", len(parts))
	}
	if parts := buildElasticPartitions(1200, makePrefix(1200, 354), 500_000, 2000, nil); len(parts) != 4 {
		t.Fatalf("1200-file heavy-shared-dep app partitions = %d, want 4 (no 8-way burst)", len(parts))
	}

	// 3) Pending claim gating + achievableStandardShards invariant + rolling window adaptation.
	q := &elasticRangeQueue{
		baseMaxCheckers:  4,
		burstMaxCheckers: 8,
		unstarted:        []int{1},
		remainingWeight:  100_000,
	}
	q.mu.Lock()
	if burst, allow := q.spawnLimitsForCurrentLocked(); burst || !allow {
		t.Fatalf("spawnLimits with 1 unstarted, 0 pending = (%v, %v), want (false, true)", burst, allow)
	}
	q.activeHelpers = 1
	q.pendingClaims = 1
	if _, allow := q.spawnLimitsForCurrentLocked(); allow {
		t.Fatal("spawnLimits must reject duplicate speculative claim while pendingClaims == len(unstarted)")
	}
	if got := q.achievableStandardShardsLocked(); got != 2 {
		t.Fatalf("achievableStandardShards with 1 active + 1 unstarted - 1 pending = %d, want 2", got)
	}
	q.mu.Unlock()

	for range 8 {
		q.recordSteadyFile(100, 2*time.Millisecond) // 20us/weight
	}
	// Shift steady cost 10x lower across elasticRecentWindowSize new files: rolling
	// window must adapt completely (discarding old 20us/weight samples).
	for range elasticRecentWindowSize {
		q.recordSteadyFile(100, 200*time.Microsecond) // 2us/weight
	}
	q.mu.Lock()
	adaptedUs := q.estimatedRemainingWorkUsLocked()
	q.mu.Unlock()
	// 100,000 weight * 2us/weight = 200,000us (old rate would have reported 2,000,000us).
	if adaptedUs < 190_000 || adaptedUs > 210_000 {
		t.Fatalf("rolling window adapted estimatedRemainingWorkUs = %d, want ~200000", adaptedUs)
	}

	// 4) Empirical Bayes shrinkage: 4 ultra-cheap early files (0.1ms)
	//    must NOT collapse remaining work by >25% (preventing fair-share eviction
	//    on critical-path Programs), while 4 heavy files (100ms) revise >4x upward.
	qFastLeaves := &elasticRangeQueue{
		remainingWeight:   100_000,
		priorSampleWeight: 16_000, // 16 files x 1000 weight at 5us/weight -> prior = 500,000us
	}
	qFastLeaves.mu.Lock()
	priorEst := qFastLeaves.estimatedRemainingWorkUsLocked()
	qFastLeaves.mu.Unlock()
	for range elasticProgressCalibrationFiles {
		qFastLeaves.recordSteadyFile(1000, 100*time.Microsecond) // 50x faster leaf files
	}
	qFastLeaves.mu.Lock()
	afterLeaves := qFastLeaves.estimatedRemainingWorkUsLocked()
	qFastLeaves.mu.Unlock()
	if afterLeaves < (priorEst*75)/100 {
		t.Fatalf("4 cheap leaf files collapsed Empirical Bayes estimate to %d (< 75%% of prior %d)", afterLeaves, priorEst)
	}
	qHeavy := &elasticRangeQueue{
		remainingWeight:   100_000,
		priorSampleWeight: 16_000,
	}
	for range elasticProgressCalibrationFiles {
		qHeavy.recordSteadyFile(1000, 100*time.Millisecond) // 20x heavier files
	}
	qHeavy.mu.Lock()
	afterHeavy := qHeavy.estimatedRemainingWorkUsLocked()
	qHeavy.mu.Unlock()
	if afterHeavy < priorEst*4 {
		t.Fatalf("4 heavy files should revise Empirical Bayes estimate >= 4x upward above prior %d, got %d", priorEst, afterHeavy)
	}
}
