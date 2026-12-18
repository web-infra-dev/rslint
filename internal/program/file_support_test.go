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

func TestElasticSmoothRampAndHelperWarmDuplicationCost(t *testing.T) {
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

	// 2) Isolated cold-start subtraction + newCheckerNs physical floor +
	//    helper warm-up duplication feedback + burst probe gating + rolling
	//    32-file window adaptation.
	q := &elasticRangeQueue{
		baseMaxCheckers:  4,
		burstMaxCheckers: 16,
		remainingWeight:  100_000,
	}
	// Huge first file (weight=10,000) took 10ms NewChecker + 200ms file0 = 210ms;
	// steady files take 20us/weight -> expectedFirstSteady = 200ms -> isolated = 10ms.
	q.recordColdStartup(10_000, 10*time.Millisecond, 210*time.Millisecond)
	for range 8 {
		q.recordSteadyFile(100, 2*time.Millisecond) // 20us/weight
	}
	q.mu.Lock()
	isolated := q.effectiveColdCostNsLocked(false)
	// Before any burst probe finishes warm-up (helperWarmSamples == 0), the
	// first burst probe (current == 4 -> 5) is allowed, but current == 5 -> 6
	// must be gated until probe #1 records real helper duplication cost.
	q.activeHelpers = 3 // current = 4 == baseMaxCheckers
	_, _, _, burstProbe, allowProbe := q.spawnLimitsForCurrentLocked()
	q.activeHelpers = 4 // current = 5 > baseMaxCheckers (probe in flight)
	_, _, _, burstSecond, allowSecond := q.spawnLimitsForCurrentLocked()
	q.mu.Unlock()
	if isolated < float64(9*time.Millisecond) || isolated > float64(11*time.Millisecond) {
		t.Fatalf("isolated primary cold cost = %.2fms, want ~10ms (subtracting 200ms steady cost of huge first file)", isolated/1e6)
	}
	if !burstProbe || !allowProbe {
		t.Fatalf("first burst probe (current == baseMax) = (burst=%v, allowed=%v), want (true, true)", burstProbe, allowProbe)
	}
	if !burstSecond || allowSecond {
		t.Fatalf("second burst helper before probe warm-up completes = (burst=%v, allowed=%v), want (true, false)", burstSecond, allowSecond)
	}

	// Cheap first file0 (weight=500) took 180ms NewChecker + 2ms lint,
	// while slower downstream files take 400us/weight (expectedFirstSteady = 200ms > 182ms):
	// newCheckerNs must act as a hard physical floor so cold cost cannot collapse to 2ms.
	qLeaf := &elasticRangeQueue{remainingWeight: 100_000}
	qLeaf.recordColdStartup(500, 180*time.Millisecond, 182*time.Millisecond)
	for range 8 {
		qLeaf.recordSteadyFile(100, 40*time.Millisecond) // 400us/weight
	}
	qLeaf.mu.Lock()
	leafCold := qLeaf.effectiveColdCostNsLocked(false)
	qLeaf.mu.Unlock()
	if leafCold < float64(179*time.Millisecond) {
		t.Fatalf("cheap leaf file0 collapsed effectiveColdCostNs to %.2fms, want >= 180ms (newCheckerNs floor)", leafCold/1e6)
	}

	// Helper pays heavy internal type-graph duplication (400ms across 400 weight
	// while steady predicts 8ms -> excess = 392ms). A non-probe warm sample
	// (completeBurstProbe=false) must NOT unlock burstProbeRecorded, and an
	// in-flight burst probe must block a second burst claim even if current
	// drops back to baseMaxCheckers. Only the completed burst probe sample
	// (completeBurstProbe=true) unlocks burstProbeRecorded while still rejecting
	// low-payoff burst even when sharedWeight == 0, without distorting standard
	// (non-burst) cold startup cost.
	q.recordHelperWarmCost(400, 400*time.Millisecond, false)
	q.mu.Lock()
	_, _, _, _, allowAfterStdHelper := q.spawnLimitsForCurrentLocked()
	q.activeHelpers = 3 // current == baseMaxCheckers
	q.burstProbeInFlight = true
	_, _, _, _, allowWhileProbeInFlight := q.spawnLimitsForCurrentLocked()
	q.activeHelpers = 4 // current == 5 > baseMaxCheckers
	q.mu.Unlock()
	if allowAfterStdHelper {
		t.Fatal("standard helper warm sample must NOT bypass burst probe gate")
	}
	if allowWhileProbeInFlight {
		t.Fatal("in-flight burst probe must block second burst claim even when current == baseMaxCheckers")
	}
	q.recordHelperWarmCost(400, 400*time.Millisecond, true)
	q.mu.Lock()
	withDup := q.effectiveColdCostNsLocked(true)
	standardCold := q.effectiveColdCostNsLocked(false)
	_, _, _, _, allowAfterProbe := q.spawnLimitsForCurrentLocked()
	// 50,000 saved weight * 20us = 1000ms < 4 * 392ms (1568ms) -> burst rejected!
	burstAllowed := q.payoffMetLocked(50_000, 4, true)
	q.mu.Unlock()
	if !allowAfterProbe {
		t.Fatal("expected burst probe gate to unlock once burst probe completes")
	}
	if withDup < float64(380*time.Millisecond) {
		t.Fatalf("effectiveColdCostNs(burst=true) after helper warm duplication = %.2fms, want >= 380ms", withDup/1e6)
	}
	if standardCold > float64(11*time.Millisecond) {
		t.Fatalf("effectiveColdCostNs(burst=false) should remain isolated ~10ms, got %.2fms", standardCold/1e6)
	}
	if burstAllowed {
		t.Fatal("expected burst payoff to be rejected after helper warm duplication raised effectiveColdCostNs")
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

	// 3) Empirical Bayes shrinkage: 4 ultra-cheap early files (0.1ms)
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
