package checkerpool

import (
	"context"
	"fmt"
	"maps"
	"math"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tsoptions"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs/projectfs"
	"github.com/web-infra-dev/rslint/internal/utils/sysmem"
)

func TestPlannedCheckerCountResourceAwareScaling(t *testing.T) {
	const gib = uint64(1) << 30
	explicitThree := 3
	explicitZero := 0
	explicitHuge := 999

	cases := []struct {
		name           string
		singleThreaded bool
		targets        int
		targetWeight   int64
		files          int
		graphWeight    int64
		opts           *core.CompilerOptions
		gomaxprocs     int
		mem            sysmem.MemoryLimit
		want           int
	}{
		{"single-threaded", true, 200, 0, 5000, 0, nil, 16, sysmem.MemoryLimit{Bytes: 64 * gib, Known: true}, 1},
		{"explicit-option", false, 1, 0, 200, 0, &core.CompilerOptions{Checkers: &explicitThree}, 1, sysmem.MemoryLimit{Bytes: 2 * gib, Known: true}, 3},
		{"explicit-zero-floor", false, 80, 0, 200, 0, &core.CompilerOptions{Checkers: &explicitZero}, 8, sysmem.MemoryLimit{Bytes: 16 * gib, Known: true}, 1},
		{"explicit-clamped-to-256", false, 80, 0, 5000, 0, &core.CompilerOptions{Checkers: &explicitHuge}, 8, sysmem.MemoryLimit{Bytes: 16 * gib, Known: true}, 256},
		{"gomaxprocs-1-cap", false, 200, 0, 500, 0, nil, 1, sysmem.MemoryLimit{Bytes: 64 * gib, Known: true}, 1},
		{"gomaxprocs-2-cap", false, 200, 0, 500, 0, nil, 2, sysmem.MemoryLimit{Bytes: 64 * gib, Known: true}, 2},
		{"zero-targets", false, 0, 0, 500, 0, nil, 8, sysmem.MemoryLimit{Bytes: 16 * gib, Known: true}, 1},
		{"up-to-one-grain", false, 16, 0, 4000, 0, nil, 8, sysmem.MemoryLimit{Bytes: 16 * gib, Known: true}, 1},
		{"two-checkers", false, 17, 0, 500, 0, nil, 8, sysmem.MemoryLimit{Bytes: 16 * gib, Known: true}, 2},
		{"three-checkers", false, 33, 0, 500, 0, nil, 8, sysmem.MemoryLimit{Bytes: 16 * gib, Known: true}, 3},
		{"four-checkers", false, 49, 0, 1200, 0, nil, 8, sysmem.MemoryLimit{Bytes: 16 * gib, Known: true}, 4},
		{"10-giant-files-scale-on-8-cores", false, 10, 180_000, 500, 200_000, nil, 8, sysmem.MemoryLimit{Bytes: 16 * gib, Known: true}, 4},
		{"1-giant-file-never-exceeds-1-checker", false, 1, 200_000, 500, 200_000, nil, 8, sysmem.MemoryLimit{Bytes: 64 * gib, Known: true}, 1},
		{"256MiB-caps-64-targets-to-1", false, 64, 0, 64, 0, nil, 8, sysmem.MemoryLimit{Bytes: 256 << 20, Known: true}, 1},
		{"512MiB-caps-64-targets-to-3", false, 64, 0, 64, 0, nil, 8, sysmem.MemoryLimit{Bytes: 512 << 20, Known: true}, 3},
		{"19999-files-on-4GiB-container-capped-at-1", false, 19999, 0, 19999, 0, nil, 8, sysmem.MemoryLimit{Bytes: 4 * gib, Known: true}, 1},
		{"unresolved-cgroup-constraint-caps-large-graph", false, 19999, 0, 19999, 0, nil, 8, sysmem.MemoryLimit{Bytes: 64 * gib, Known: true, UnresolvedConstraint: true}, 1},
		{"20000-files-on-8GiB-smooth-cap-2", false, 400, 0, 20000, 0, nil, 8, sysmem.MemoryLimit{Bytes: 8 * gib, Known: true}, 2},
		{"20000-files-on-64GiB-16-core-scales-to-4", false, 400, 0, 20000, 0, nil, 16, sysmem.MemoryLimit{Bytes: 64 * gib, Known: true}, 4},
		{"smooth-grain-at-12000-files", false, 41, 0, 12000, 0, nil, 8, sysmem.MemoryLimit{Bytes: 64 * gib, Known: true}, 2},
		{"smooth-grain-at-20000-files-single-grain", false, 64, 0, 20000, 0, nil, 16, sysmem.MemoryLimit{Bytes: 64 * gib, Known: true}, 1},
		{"smooth-grain-at-20000-files-two-grains", false, 65, 0, 20000, 0, nil, 16, sysmem.MemoryLimit{Bytes: 64 * gib, Known: true}, 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := plannedCheckerCount(
				tc.singleThreaded,
				tc.targets,
				tc.targetWeight,
				tc.files,
				tc.graphWeight,
				tc.opts,
				tc.gomaxprocs,
				tc.mem,
			)
			if got != tc.want {
				t.Fatalf("plannedCheckerCount = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestCheckerPoolMemoryProbeAvoidanceAndGraphWeightCaching(t *testing.T) {
	previousGOMAXPROCS := runtime.GOMAXPROCS(8)
	t.Cleanup(func() { runtime.GOMAXPROCS(previousGOMAXPROCS) })

	const gib = uint64(1) << 30
	var probes atomic.Int64
	prevLimit := checkerPoolMemoryLimit
	checkerPoolMemoryLimit = func() sysmem.MemoryLimit {
		probes.Add(1)
		return sysmem.MemoryLimit{Bytes: 16 * gib, Known: true}
	}
	t.Cleanup(func() { checkerPoolMemoryLimit = prevLimit })

	// Predetermined cases must not probe sysmem.EffectiveMemoryLimit at all.
	explicitThree := 3
	if got := PlannedCheckerCount(true, 200, 5000, nil); got != 1 {
		t.Fatalf("single-threaded = %d, want 1", got)
	}
	if got := PlannedCheckerCount(false, 200, 5000, &core.CompilerOptions{Checkers: &explicitThree}); got != 3 {
		t.Fatalf("explicit checkers = %d, want 3", got)
	}
	if got := PlannedCheckerCount(false, 1, 5000, nil); got != 1 {
		t.Fatalf("single target = %d, want 1", got)
	}
	if got := PlannedCheckerCount(false, 16, 4000, nil); got != 1 {
		t.Fatalf("within one grain = %d, want 1", got)
	}
	if got := probes.Load(); got != 0 {
		t.Fatalf("predetermined PlannedCheckerCount calls probed memory %d times, want 0", got)
	}

	// Build a 40-file program and verify single-target pool creation + binding
	// never probes memory or scans graphWeight, while multi-target sizing with
	// a shared MemoryLimitCache probes at most once and caches graphWeight.
	const root = "/pool-probe-cache"
	entries := make(map[string]string, 40)
	names := make([]string, 0, 40)
	for i := range 40 {
		p := tspath.ResolvePath(root, fmt.Sprintf("f_%02d.ts", i))
		entries[p] = fmt.Sprintf("export const v%d = %d;\n", i, i)
		names = append(names, p)
	}
	fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), entries)
	host := hostfs.CreateCompilerHost(root, fsys)
	opts := &core.CompilerOptions{Module: core.ModuleKindESNext, NoLib: core.TSTrue}
	raw, err := hostfs.CreateProgramFromOptionsLenient(false, opts, names, host)
	if err != nil {
		t.Fatalf("CreateProgram: %v", err)
	}

	var sharedCache MemoryLimitCache
	singlePool := NewRightSizedCheckerPoolFactoryWithMemoryCache(1, names[:1], true, &sharedCache)(raw).(*reclaimableCheckerPool)
	if singlePool.CheckerCount() != 1 || singlePool.hasGraphWeight {
		t.Fatalf("single-target pool count=%d hasGraphWeight=%v, want 1/false", singlePool.CheckerCount(), singlePool.hasGraphWeight)
	}
	singlePool.ConfigureBoundTargets(1, names[:1])
	if got := probes.Load(); got != 0 {
		t.Fatalf("single-target pool probed memory %d times, want 0", got)
	}

	// Multi-target pool + second pool sharing sharedCache + repeated
	// ConfigureBoundTargets must probe EffectiveMemoryLimit exactly once total
	// and reuse the cached graphWeight.
	poolA := NewRightSizedCheckerPoolFactoryWithMemoryCache(len(names), names, true, &sharedCache)(raw).(*reclaimableCheckerPool)
	if !poolA.hasGraphWeight || poolA.graphWeight <= 0 {
		t.Fatalf("expected poolA to cache positive graphWeight, got has=%v weight=%d", poolA.hasGraphWeight, poolA.graphWeight)
	}
	savedWeight := poolA.graphWeight
	if got := poolA.CachedGraphWeight(); got != savedWeight {
		t.Fatalf("poolA.CachedGraphWeight() = %d, want %d", got, savedWeight)
	}
	if got := (*reclaimableCheckerPool)(nil).CachedGraphWeight(); got != 0 {
		t.Fatalf("nil pool CachedGraphWeight() = %d, want 0", got)
	}
	if got := (&reclaimableCheckerPool{}).CachedGraphWeight(); got != 0 {
		t.Fatalf("zero pool CachedGraphWeight() = %d, want 0", got)
	}
	poolA.ConfigureBoundTargets(len(names), names)
	if poolA.graphWeight != savedWeight {
		t.Fatalf("ConfigureBoundTargets changed cached graphWeight from %d to %d", savedWeight, poolA.graphWeight)
	}
	poolB := NewFullProgramRightSizedCheckerPoolFactoryWithMemoryCache(len(names), true, &sharedCache)(raw).(*reclaimableCheckerPool)
	poolB.ConfigureBoundTargets(len(names), names)
	if got := PlannedCheckerCountWithMemoryCache(false, 64, 500, nil, &sharedCache); got != 4 {
		t.Fatalf("PlannedCheckerCountWithMemoryCache = %d, want 4", got)
	}
	if got := probes.Load(); got != 1 {
		t.Fatalf("shared MemoryLimitCache across pools/planning probed memory %d times, want 1", got)
	}
}

func TestPlannedCheckerCountConcurrentProgramMemoryBudget(t *testing.T) {
	const gib = uint64(1) << 30

	// On 8 GiB / 8 CPU with 5,000 graph units (272 MiB/checker, 2 GiB budget = 7 checkers):
	// - Solo (concurrentPrograms=1): 4 <= 7 -> 4 checkers.
	// - 4 concurrent Programs: min(4*k, 8) > 7 for k>=2 -> 1 checker.
	mem8G := sysmem.MemoryLimit{Bytes: 8 * gib, Known: true}
	if got := PlannedCheckerCountForResourcesWithConcurrency(false, 400, 5000, nil, 8, mem8G, 1); got != 4 {
		t.Fatalf("8GiB solo 5000 files = %d, want 4", got)
	}
	if got := PlannedCheckerCountForResourcesWithConcurrency(false, 400, 5000, nil, 8, mem8G, 4); got != 1 {
		t.Fatalf("8GiB 4-concurrent 5000 files = %d, want 1", got)
	}

	// On constrained 4 GiB with 8 requested projects, active divisor clamps to 2
	// (MaxConcurrentProgramsForResources), so 2,000 files (128 MiB/checker) get
	// 2 * 4 = 8 <= (1 GiB / 128 MiB = 8) -> 4 checkers rather than over-dividing by 8.
	mem4G := sysmem.MemoryLimit{Bytes: 4 * gib, Known: true}
	if got := PlannedCheckerCountForResourcesWithConcurrency(false, 400, 2000, nil, 8, mem4G, 8); got != 4 {
		t.Fatalf("4GiB 8-project clamped to 2 active (2000 files) = %d, want 4", got)
	}
	// With 5,000 files (272 MiB/checker) on 4 GiB and 2 concurrent Programs:
	// 1 GiB / 272 MiB = 3 total checkers -> solo gets 3, 2-concurrent gets 1.
	if got := PlannedCheckerCountForResourcesWithConcurrency(false, 400, 5000, nil, 8, mem4G, 1); got != 3 {
		t.Fatalf("4GiB solo 5000 files = %d, want 3", got)
	}
	if got := PlannedCheckerCountForResourcesWithConcurrency(false, 400, 5000, nil, 8, mem4G, 2); got != 1 {
		t.Fatalf("4GiB 2-concurrent 5000 files = %d, want 1", got)
	}

	// Under 2 GiB with 2 concurrent Programs (512 MiB / 2 = 256 MiB per-project share):
	// - Equal 1,024-file projects (80 MiB/checker) at 6 CPU: 256 / 80 = 3 checkers each (480 <= 512 MiB).
	// - Heterogeneous projects at 3 CPU: 2,048 files (128 MiB) -> 2, 1,472 files (101 MiB) -> 2 (458 <= 512 MiB).
	// - Post-admission syntax-weight growth at 4 CPU: 832 files (71 MiB) -> 3 checkers each (426 <= 512 MiB).
	mem2G := sysmem.MemoryLimit{Bytes: 2 * gib, Known: true}
	if got := PlannedCheckerCountForResourcesWithConcurrency(false, 64, 1024, nil, 6, mem2G, 2); got != 3 {
		t.Fatalf("2GiB/6CPU 2-concurrent 1024 files = %d, want 3", got)
	}
	if got := PlannedCheckerCountForResourcesWithConcurrency(false, 32, 2048, nil, 3, mem2G, 2); got != 2 {
		t.Fatalf("2GiB/3CPU 2-concurrent 2048 files = %d, want 2", got)
	}
	if got := PlannedCheckerCountForResourcesWithConcurrency(false, 48, 1472, nil, 3, mem2G, 2); got != 2 {
		t.Fatalf("2GiB/3CPU 2-concurrent 1472 files = %d, want 2", got)
	}
	if got := PlannedCheckerCountForResourcesWithConcurrency(false, 64, 832, nil, 4, mem2G, 2); got != 3 {
		t.Fatalf("2GiB/4CPU 2-concurrent 832 files = %d, want 3", got)
	}

	// Higher-RAM multi-core hosts use min(CheckerMemoryBudgetBytes, (M/4)/activePrograms)
	// so large critical-path projects in mixed monorepos are not double-penalized:
	// - 16 GiB / 12 CPU (4 active -> 1,024 MiB/project): 2,500 files (152 MiB) -> 4; 5,000 files (272 MiB) -> 3.
	// - 32 GiB / 16 CPU (5 active -> 1,638 MiB/project): 3,600 files (204 MiB) -> 4; 5,000 files (272 MiB) -> 4.
	// - 64 GiB / 18 CPU (6 active -> 2,730 MiB/project): 6,400 files (332 MiB) -> 4; 8,000 files (416 MiB) -> 4; 15,000 files (735 MiB) -> 3; 25,000 files (1,203 MiB) -> 2.
	mem16G := sysmem.MemoryLimit{Bytes: 16 * gib, Known: true}
	if got := PlannedCheckerCountForResourcesWithConcurrency(false, 400, 2500, nil, 12, mem16G, 20); got != 4 {
		t.Fatalf("16GiB/12CPU 20-project 2500 files = %d, want 4", got)
	}
	if got := PlannedCheckerCountForResourcesWithConcurrency(false, 400, 5000, nil, 12, mem16G, 20); got != 3 {
		t.Fatalf("16GiB/12CPU 20-project 5000 files = %d, want 3", got)
	}
	mem32G := sysmem.MemoryLimit{Bytes: 32 * gib, Known: true}
	if got := PlannedCheckerCountForResourcesWithConcurrency(false, 400, 3600, nil, 16, mem32G, 20); got != 4 {
		t.Fatalf("32GiB/16CPU 20-project 3600 files = %d, want 4", got)
	}
	if got := PlannedCheckerCountForResourcesWithConcurrency(false, 400, 5000, nil, 16, mem32G, 20); got != 4 {
		t.Fatalf("32GiB/16CPU 20-project 5000 files = %d, want 4", got)
	}
	mem64G := sysmem.MemoryLimit{Bytes: 64 * gib, Known: true}
	if got := PlannedCheckerCountForResourcesWithConcurrency(false, 400, 6400, nil, 18, mem64G, 50); got != 4 {
		t.Fatalf("64GiB/18CPU 50-project 6400 files = %d, want 4", got)
	}
	if got := PlannedCheckerCountForResourcesWithConcurrency(false, 400, 8000, nil, 18, mem64G, 50); got != 4 {
		t.Fatalf("64GiB/18CPU 50-project 8000 files = %d, want 4", got)
	}
	if got := PlannedCheckerCountForResourcesWithConcurrency(false, 400, 15000, nil, 18, mem64G, 50); got != 3 {
		t.Fatalf("64GiB/18CPU 50-project 15000 files = %d, want 3", got)
	}
	if got := PlannedCheckerCountForResourcesWithConcurrency(false, 400, 25000, nil, 18, mem64G, 50); got != 2 {
		t.Fatalf("64GiB/18CPU 50-project 25000 files = %d, want 2", got)
	}

	// MemoryLimitCache.SetConcurrentPrograms propagates into PlannedCheckerCountWithMemoryCache.
	prevGOMAXPROCS := runtime.GOMAXPROCS(8)
	t.Cleanup(func() { runtime.GOMAXPROCS(prevGOMAXPROCS) })
	prevLimit := checkerPoolMemoryLimit
	checkerPoolMemoryLimit = func() sysmem.MemoryLimit { return mem8G }
	t.Cleanup(func() { checkerPoolMemoryLimit = prevLimit })

	var soloCache, multiCache MemoryLimitCache
	multiCache.SetConcurrentPrograms(4)
	if got := PlannedCheckerCountWithMemoryCache(false, 400, 5000, nil, &soloCache); got != 4 {
		t.Fatalf("soloCache 5000 files = %d, want 4", got)
	}
	if got := PlannedCheckerCountWithMemoryCache(false, 400, 5000, nil, &multiCache); got != 1 {
		t.Fatalf("multiCache(4) 5000 files = %d, want 1", got)
	}
}

func TestPlannedCheckerCountSkewCap(t *testing.T) {
	const gib = uint64(1) << 30
	mem16G := sysmem.MemoryLimit{Bytes: 16 * gib, Known: true}
	explicitFour := 4

	makeStats := func(weights ...int64) topFileWeights {
		var s topFileWeights
		for _, w := range weights {
			s.add(w)
		}
		return s
	}
	makeRepeatedStats := func(head []int64, tailCount int, tailWeight int64) topFileWeights {
		var s topFileWeights
		for _, w := range head {
			s.add(w)
		}
		for range tailCount {
			s.add(tailWeight)
		}
		return s
	}

	cases := []struct {
		name       string
		targets    int
		stats      topFileWeights
		files      int
		opts       *core.CompilerOptions
		gomaxprocs int
		mem        sysmem.MemoryLimit
		want       int
	}{
		{
			name:       "balanced-64-files-keep-4",
			targets:    64,
			stats:      makeRepeatedStats(nil, 64, 100),
			files:      64,
			gomaxprocs: 8,
			mem:        mem16G,
			want:       4,
		},
		{
			name:       "1-giant-and-63-tiny-caps-at-2",
			targets:    64,
			stats:      makeRepeatedStats([]int64{2000}, 63, 10),
			files:      64,
			gomaxprocs: 8,
			mem:        mem16G,
			want:       2,
		},
		{
			name:       "1-ultra-giant-over-95pct-caps-at-1",
			targets:    64,
			stats:      makeRepeatedStats([]int64{10000}, 63, 5),
			files:      64,
			gomaxprocs: 8,
			mem:        mem16G,
			want:       1,
		},
		{
			name:       "1-giant-with-63-medium-keeps-4",
			targets:    64,
			stats:      makeRepeatedStats([]int64{1000}, 63, 40),
			files:      64,
			gomaxprocs: 8,
			mem:        mem16G,
			want:       4,
		},
		{
			name:       "1-giant-with-63-small-caps-at-3",
			targets:    64,
			stats:      makeRepeatedStats([]int64{1000}, 63, 20),
			files:      64,
			gomaxprocs: 8,
			mem:        mem16G,
			want:       3,
		},
		{
			name:       "2-giants-and-62-tiny-caps-at-3",
			targets:    64,
			stats:      makeRepeatedStats([]int64{1000, 1000}, 62, 10),
			files:      64,
			gomaxprocs: 8,
			mem:        mem16G,
			want:       3,
		},
		{
			name:       "2-giants-fitting-remainder-in-gap-caps-at-2",
			targets:    64,
			stats:      makeRepeatedStats([]int64{1000, 900}, 62, 1),
			files:      64,
			gomaxprocs: 8,
			mem:        mem16G,
			want:       2,
		},
		{
			name:       "3-giants-and-61-medium-keeps-4",
			targets:    64,
			stats:      makeRepeatedStats([]int64{1000, 1000, 1000}, 61, 10),
			files:      64,
			gomaxprocs: 8,
			mem:        mem16G,
			want:       4,
		},
		{
			name:       "3-giants-and-61-tiny-within-tolerance-caps-at-3",
			targets:    64,
			stats:      makeRepeatedStats([]int64{1000, 1000, 1000}, 61, 1),
			files:      64,
			gomaxprocs: 8,
			mem:        mem16G,
			want:       3,
		},
		{
			name:       "10-equal-giants-keep-4",
			targets:    10,
			stats:      makeRepeatedStats(nil, 10, 18000),
			files:      500,
			gomaxprocs: 8,
			mem:        mem16G,
			want:       4,
		},
		{
			name:       "1-giant-and-9-tiny-caps-at-1",
			targets:    10,
			stats:      makeRepeatedStats([]int64{180000}, 9, 10),
			files:      500,
			gomaxprocs: 8,
			mem:        mem16G,
			want:       1,
		},
		{
			name:       "2-giants-and-8-tiny-caps-at-2",
			targets:    10,
			stats:      makeRepeatedStats([]int64{90000, 90000}, 8, 10),
			files:      500,
			gomaxprocs: 8,
			mem:        mem16G,
			want:       2,
		},
		{
			name:       "small-set-discrete-packing-1-large-5-medium-keeps-4",
			targets:    6,
			stats:      makeStats(36729, 15414, 15414, 15414, 15414, 15414),
			files:      64,
			gomaxprocs: 8,
			mem:        mem16G,
			want:       4,
		},
		{
			name:       "small-set-5-equal-giants-caps-at-3",
			targets:    5,
			stats:      makeStats(30000, 30000, 30000, 30000, 30000),
			files:      64,
			gomaxprocs: 8,
			mem:        mem16G,
			want:       3,
		},
		{
			name:       "4-giants-mem-capped-to-3-reduces-to-2",
			targets:    64,
			stats:      makeRepeatedStats([]int64{1000, 1000, 1000, 1000}, 60, 1),
			files:      64,
			gomaxprocs: 8,
			mem:        sysmem.MemoryLimit{Bytes: 512 << 20, Known: true}, // memCap=3 -> M(3)=2000 vs M(2)=2030 (1.5% <= 5%) -> 2
			want:       2,
		},
		{
			name:       "explicit-checkers-ignores-skew",
			targets:    64,
			stats:      makeRepeatedStats([]int64{10000}, 63, 5),
			files:      64,
			opts:       &core.CompilerOptions{Checkers: &explicitFour},
			gomaxprocs: 8,
			mem:        mem16G,
			want:       4,
		},
		{
			name:       "empty-stats-no-skew-cap",
			targets:    64,
			stats:      topFileWeights{},
			files:      64,
			gomaxprocs: 8,
			mem:        mem16G,
			want:       4,
		},
		{
			name:       "large-weights-overflow-safe",
			targets:    64,
			stats:      makeStats(math.MaxInt64/4, 100, 100, 100),
			files:      64,
			gomaxprocs: 8,
			mem:        mem16G,
			want:       1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := plannedCheckerCountWithSkew(
				false,
				tc.targets,
				tc.stats.total,
				tc.stats,
				tc.files,
				tc.stats.total,
				tc.opts,
				tc.gomaxprocs,
				tc.mem,
			)
			if got != tc.want {
				t.Fatalf("plannedCheckerCountWithSkew = %d, want %d (stats=%+v)", got, tc.want, tc.stats)
			}
		})
	}

	// When dominant-file skew caps upper down to 1, plannedCheckerCountLazy must
	// return immediately without probing sysmem.EffectiveMemoryLimit.
	var probes atomic.Int32
	ultraSkew := makeRepeatedStats([]int64{10000}, 63, 5)
	got := plannedCheckerCountLazy(
		false,
		64,
		ultraSkew.total,
		ultraSkew,
		64,
		ultraSkew.total,
		nil,
		8,
		1,
		func() sysmem.MemoryLimit {
			probes.Add(1)
			return mem16G
		},
	)
	if got != 1 || probes.Load() != 0 {
		t.Fatalf("ultra-skew plannedCheckerCountLazy = %d (probes=%d), want 1 (probes=0)", got, probes.Load())
	}
}

func materializedReclaimableSlotSetForTest(t *testing.T, pool *reclaimableCheckerPool) map[int]bool {
	t.Helper()
	v := pool.view.Load()
	if v == nil {
		return map[int]bool{}
	}
	res := make(map[int]bool, len(v.slots))
	for i, slot := range v.slots {
		slot.mu.Lock()
		if slot.checker != nil {
			res[i] = true
		}
		slot.mu.Unlock()
	}
	return res
}

func TestPrewarmNoEmitCheckers(t *testing.T) {
	prevGOMAXPROCS := runtime.GOMAXPROCS(4)
	t.Cleanup(func() { runtime.GOMAXPROCS(prevGOMAXPROCS) })
	SetCheckerPoolMemoryLimitForTest(t, sysmem.MemoryLimit{Bytes: 16 << 30, Known: true})

	four := 4
	one := 1

	newParsedConfig := func(opts *core.CompilerOptions, names []string, host compiler.CompilerHost) *tsoptions.ParsedCommandLine {
		cwd := hostfs.HostCurrentDirectory(host)
		rooted := make([]tspath.RootedFilePath, len(names))
		for i, name := range names {
			rooted[i] = tspath.ToRootedFilePath(name, cwd)
		}
		return tsoptions.NewParsedCommandLine(opts, rooted, nil, cwd, host.FS().CaseSensitivity())
	}

	buildReclaimable := func(
		t *testing.T,
		root string,
		singleThreaded bool,
		opts *core.CompilerOptions,
		files map[string]string,
		names []string,
	) (*compiler.Program, *reclaimableCheckerPool) {
		t.Helper()
		fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files)
		host := hostfs.CreateCompilerHost(root, fsys)
		cfg := newParsedConfig(opts, names, host)
		raw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
			singleThreaded,
			cfg,
			host,
			false,
			NewReclaimableCheckerPoolFactory(len(names), names),
		)
		if err != nil {
			t.Fatalf("CreateProgram: %v", err)
		}
		pool, ok := raw.GetCheckerPool().(*reclaimableCheckerPool)
		if !ok || pool == nil {
			t.Fatalf("expected *reclaimableCheckerPool, got %T", raw.GetCheckerPool())
		}
		return raw, pool
	}

	t.Run("materializes only semantic slots and keeps standalone GetGlobalDiagnostics single-slot lazy", func(t *testing.T) {
		// 2 checked .ts files + 2 skipped .d.ts files (SkipLibCheck: true) across
		// 4 slots -> 1 file per slot, so at least one .d.ts-only non-zero slot
		// must remain cold after PrewarmNoEmitCheckers.
		const root = "/prewarm-partial-dts"
		aPath := tspath.ResolvePath(root, "a.ts")
		bPath := tspath.ResolvePath(root, "b.ts")
		d0Path := tspath.ResolvePath(root, "d0.d.ts")
		d1Path := tspath.ResolvePath(root, "d1.d.ts")
		names := []string{aPath, bPath, d0Path, d1Path}
		files := map[string]string{
			aPath:  "export const a: number = 1;\n",
			bPath:  "export const b: number = 2;\n",
			d0Path: "export declare const d0: number;\n",
			d1Path: "export declare const d1: number;\n",
		}
		opts := &core.CompilerOptions{
			NoLib:        core.TSTrue,
			SkipLibCheck: core.TSTrue,
			Checkers:     &four,
		}
		raw, pool := buildReclaimable(t, root, false, opts, files, names)

		slotA := pool.CheckerSlotForFile(raw.GetSourceFile(tspath.RootedFilePathFromAbsolute(aPath)))
		slotB := pool.CheckerSlotForFile(raw.GetSourceFile(tspath.RootedFilePathFromAbsolute(bPath)))
		if got := MaterializedReclaimableCheckerCountForTest(t, raw); got != 0 {
			t.Fatalf("CheckerSlotForFile materialized %d checkers, want 0", got)
		}
		wantSlots := map[int]bool{0: true, slotA: true, slotB: true}
		if len(wantSlots) >= 4 {
			t.Fatalf("expected at least one skipped-only slot, got wantSlots=%v", wantSlots)
		}

		pool.PrewarmNoEmitCheckers(t.Context())

		gotSlots := materializedReclaimableSlotSetForTest(t, pool)
		if !maps.Equal(gotSlots, wantSlots) {
			t.Fatalf("materialized slots after PrewarmNoEmitCheckers = %v, want %v", gotSlots, wantSlots)
		}

		// With declaration:true and skipLibCheck:true, 1 checked file (heaviest ->
		// slot 0) with a real TS2322 semantic error + 3 // @ts-nocheck files:
		// PrewarmNoEmitCheckers must NOT prewarm declaration-only slots, and
		// collectNoEmitDiagnostics stops after the semantic error leaving the 3
		// skipped declaration slots cold (nil).
		const declSkipRoot = "/prewarm-decl-skip-on-semantic-error"
		errPath := tspath.ResolvePath(declSkipRoot, "bad.ts")
		nc1Path := tspath.ResolvePath(declSkipRoot, "nc1.ts")
		nc2Path := tspath.ResolvePath(declSkipRoot, "nc2.ts")
		nc3Path := tspath.ResolvePath(declSkipRoot, "nc3.ts")
		declSkipNames := []string{errPath, nc1Path, nc2Path, nc3Path}
		declSkipFiles := map[string]string{
			errPath: "export const padA = 1;\nexport const padB = 2;\nexport const padC = 3;\nexport const bad: number = \"err\";\n",
			nc1Path: "// @ts-nocheck\nexport const n1 = 1;\n",
			nc2Path: "// @ts-nocheck\nexport const n2 = 2;\n",
			nc3Path: "// @ts-nocheck\nexport const n3 = 3;\n",
		}
		declOpts := &core.CompilerOptions{
			SkipLibCheck: core.TSTrue,
			Declaration:  core.TSTrue,
			Checkers:     &four,
		}
		declErrRaw, declErrPool := buildReclaimable(t, declSkipRoot, false, declOpts, declSkipFiles, declSkipNames)
		if slot := declErrPool.CheckerSlotForFile(declErrRaw.GetSourceFile(tspath.RootedFilePathFromAbsolute(errPath))); slot != 0 {
			t.Fatalf("expected heaviest bad.ts in slot 0, got slot %d", slot)
		}
		declErrDiags := program.NewFromCompiler(declErrRaw).NoEmitDiagnostics(t.Context())
		if len(declErrDiags) != 1 || declErrDiags[0].Code() != 2322 {
			t.Fatalf("collectNoEmitDiagnostics(bad.ts) = %d diags (first=%v), want 1 TS2322 error", len(declErrDiags), declErrDiags)
		}
		if got := materializedReclaimableSlotSetForTest(t, declErrPool); !maps.Equal(got, map[int]bool{0: true}) {
			t.Fatalf("declaration:true with semantic error materialized slots = %v, want only {0:true} (declaration-only slots must stay cold)", got)
		}

		// When semantic checks succeed on the same 4-slot declaration:true layout,
		// PrewarmNoEmitCheckers leaves declaration-only slots cold while the
		// declaration pass still runs and matches the default compiler pool.
		const declOkRoot = "/prewarm-decl-pass-parity"
		okPath := tspath.ResolvePath(declOkRoot, "ok.ts")
		dnc1Path := tspath.ResolvePath(declOkRoot, "dnc1.ts")
		dnc2Path := tspath.ResolvePath(declOkRoot, "dnc2.ts")
		dnc3Path := tspath.ResolvePath(declOkRoot, "dnc3.ts")
		declOkNames := []string{okPath, dnc1Path, dnc2Path, dnc3Path}
		declOkFiles := map[string]string{
			okPath:   "export const padA = 1;\nexport const padB = 2;\nexport const padC = 3;\nexport const padD = 4;\nexport const padE = 5;\nexport const ok: number = 1;\n",
			dnc1Path: "// @ts-nocheck\nexport const leak1 = (() => { class Hidden { private secret = 1; } return new Hidden(); })();\n",
			dnc2Path: "// @ts-nocheck\nexport const leak2 = (() => { class Hidden { private secret = 2; } return new Hidden(); })();\n",
			dnc3Path: "// @ts-nocheck\nexport const leak3 = (() => { class Hidden { private secret = 3; } return new Hidden(); })();\n",
		}
		declOkFsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), declOkFiles)
		declOkHost := hostfs.CreateCompilerHost(declOkRoot, declOkFsys)
		declOkCfg := newParsedConfig(declOpts, declOkNames, declOkHost)
		declOkDefault, err := projectfs.CreateProgramFromParsedConfigLenient(false, declOkCfg, declOkHost)
		if err != nil {
			t.Fatalf("default decl CreateProgram: %v", err)
		}
		declOkRec, declOkPool := buildReclaimable(t, declOkRoot, false, declOpts, declOkFiles, declOkNames)
		declOkPool.PrewarmNoEmitCheckers(t.Context())
		if got := MaterializedReclaimableCheckerCountForTest(t, declOkRec); got != 0 {
			t.Fatalf("PrewarmNoEmitCheckers materialized %d checkers for single semantic slot + 3 declaration-only slots, want 0", got)
		}
		wantDeclDiags := program.NewFromCompiler(declOkDefault).NoEmitDiagnostics(t.Context())
		gotDeclDiags := program.NewFromCompiler(declOkRec).NoEmitDiagnostics(t.Context())
		if len(wantDeclDiags) != 3 {
			t.Fatalf("wantDeclDiags count = %d, want 3 declaration diagnostics", len(wantDeclDiags))
		}
		if len(gotDeclDiags) != len(wantDeclDiags) {
			t.Fatalf("declaration parity count = %d, want %d", len(gotDeclDiags), len(wantDeclDiags))
		}
		for i := range wantDeclDiags {
			if gotDeclDiags[i].Code() == 2318 {
				t.Fatalf("unexpected TS2318 global error in declaration parity test: %v", gotDeclDiags[i])
			}
			if gotDeclDiags[i].Code() != wantDeclDiags[i].Code() ||
				gotDeclDiags[i].File().FileName() != wantDeclDiags[i].File().FileName() ||
				gotDeclDiags[i].Pos() != wantDeclDiags[i].Pos() {
				t.Fatalf("declaration diag[%d] mismatch: got (%s:%d:%d) want (%s:%d:%d)",
					i,
					gotDeclDiags[i].File().FileName(), gotDeclDiags[i].Code(), gotDeclDiags[i].Pos(),
					wantDeclDiags[i].File().FileName(), wantDeclDiags[i].Code(), wantDeclDiags[i].Pos(),
				)
			}
		}

		// All-skipped program (only slot 0 active): PrewarmNoEmitCheckers stays
		// lazy (0 materialized) and standalone GetGlobalDiagnostics materializes
		// only slot 0.
		const allSkippedRoot = "/prewarm-all-skipped"
		skipNames := make([]string, 4)
		skipFiles := make(map[string]string, 4)
		for i := range 4 {
			p := tspath.ResolvePath(allSkippedRoot, fmt.Sprintf("s%d.d.ts", i))
			skipNames[i] = p
			skipFiles[p] = fmt.Sprintf("export declare const s%d: number;\n", i)
		}
		skipRaw, skipPool := buildReclaimable(t, allSkippedRoot, false, opts, skipFiles, skipNames)
		skipPool.PrewarmNoEmitCheckers(t.Context())
		if got := MaterializedReclaimableCheckerCountForTest(t, skipRaw); got != 0 {
			t.Fatalf("all-skipped PrewarmNoEmitCheckers materialized %d checkers, want 0", got)
		}
		_ = skipPool.GetGlobalDiagnostics()
		if got := materializedReclaimableSlotSetForTest(t, skipPool); !maps.Equal(got, map[int]bool{0: true}) {
			t.Fatalf("standalone GetGlobalDiagnostics materialized slots = %v, want {0:true}", got)
		}

		// Standalone GetGlobalDiagnostics on a fully checked 4-slot program
		// also stays strictly single-slot lazy.
		const fullRoot = "/prewarm-standalone-globals"
		fullNames := make([]string, 4)
		fullFiles := make(map[string]string, 4)
		for i := range 4 {
			p := tspath.ResolvePath(fullRoot, fmt.Sprintf("m%d.ts", i))
			fullNames[i] = p
			fullFiles[p] = fmt.Sprintf("export const m%d: number = %d;\n", i, i)
		}
		fullOpts := &core.CompilerOptions{SkipLibCheck: core.TSTrue, Checkers: &four}
		_, fullPool := buildReclaimable(t, fullRoot, false, fullOpts, fullFiles, fullNames)
		_ = fullPool.GetGlobalDiagnostics()
		if got := materializedReclaimableSlotSetForTest(t, fullPool); !maps.Equal(got, map[int]bool{0: true}) {
			t.Fatalf("standalone GetGlobalDiagnostics on full 4-slot pool = %v, want {0:true}", got)
		}
	})

	t.Run("collectNoEmitDiagnostics parity and canceled context safety", func(t *testing.T) {
		const root = "/prewarm-noemit-parity"
		names := make([]string, 8)
		files := make(map[string]string, 8)
		for i := range 8 {
			p := tspath.ResolvePath(root, fmt.Sprintf("mod_%d.ts", i))
			names[i] = p
			if i%2 == 0 {
				files[p] = fmt.Sprintf("export const bad%d: number = %q;\n", i, "err")
			} else {
				files[p] = fmt.Sprintf("export const ok%d: number = %d;\n", i, i)
			}
		}
		opts := &core.CompilerOptions{
			SkipLibCheck: core.TSTrue,
			Declaration:  core.TSTrue,
			Checkers:     &four,
		}
		fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files)
		host := hostfs.CreateCompilerHost(root, fsys)
		cfg := newParsedConfig(opts, names, host)

		defaultRaw, err := projectfs.CreateProgramFromParsedConfigLenient(false, cfg, host)
		if err != nil {
			t.Fatalf("default CreateProgram: %v", err)
		}
		recRaw, _ := buildReclaimable(t, root, false, opts, files, names)

		diagSigs := func(diags []*ast.Diagnostic) []string {
			out := make([]string, len(diags))
			for i, d := range diags {
				fileName := ""
				if d.File() != nil {
					fileName = d.File().FileName().AsString()
				}
				out[i] = fmt.Sprintf("%s:%d:%d:%d", fileName, d.Code(), d.Pos(), d.Len())
			}
			return out
		}

		wantDiags := program.NewFromCompiler(defaultRaw).NoEmitDiagnostics(t.Context())
		gotDiags := program.NewFromCompiler(recRaw).NoEmitDiagnostics(t.Context())
		want := diagSigs(wantDiags)
		got := diagSigs(gotDiags)
		if !slices.Equal(got, want) {
			t.Fatalf("collectNoEmitDiagnostics mismatch:\ngot:  %v\nwant: %v", got, want)
		}
		wantFiles := []string{names[0], names[2], names[4], names[6]}
		if len(gotDiags) != len(wantFiles) {
			t.Fatalf("collectNoEmitDiagnostics count = %d (%v), want exactly %d TS2322 diagnostics", len(gotDiags), got, len(wantFiles))
		}
		gotFiles := make([]string, len(gotDiags))
		for i, d := range gotDiags {
			if d.Code() != 2322 {
				t.Fatalf("diag[%d] code = %d (%s), want TS2322 (no TS2318 global errors)", i, d.Code(), got[i])
			}
			if d.File() == nil {
				t.Fatalf("diag[%d] missing source file", i)
			}
			gotFiles[i] = d.File().FileName().AsString()
		}
		slices.Sort(gotFiles)
		slices.Sort(wantFiles)
		if !slices.Equal(gotFiles, wantFiles) {
			t.Fatalf("TS2322 diagnostic files = %v, want %v", gotFiles, wantFiles)
		}
		if count := MaterializedReclaimableCheckerCountForTest(t, recRaw); count != 4 {
			t.Fatalf("reclaimable materialized checkers after collectNoEmitDiagnostics = %d, want 4", count)
		}

		// Already-canceled context must skip view initialization and checker construction.
		canceledRaw, canceledPool := buildReclaimable(t, root, false, opts, files, names)
		canceledCtx, cancel := context.WithCancel(t.Context())
		cancel()
		canceledPool.PrewarmNoEmitCheckers(canceledCtx)
		if HasInitializedReclaimableCheckersForTest(t, canceledRaw) || MaterializedReclaimableCheckerCountForTest(t, canceledRaw) != 0 {
			t.Fatalf("canceled PrewarmNoEmitCheckers initialized view=%v materialized=%d, want false/0",
				HasInitializedReclaimableCheckersForTest(t, canceledRaw),
				MaterializedReclaimableCheckerCountForTest(t, canceledRaw),
			)
		}
	})

	t.Run("single-threaded and 1-slot pools do not materialize extra checkers", func(t *testing.T) {
		const root = "/prewarm-single"
		names := make([]string, 4)
		files := make(map[string]string, 4)
		for i := range 4 {
			p := tspath.ResolvePath(root, fmt.Sprintf("f%d.ts", i))
			names[i] = p
			files[p] = fmt.Sprintf("export const v%d: number = %d;\n", i, i)
		}
		opts4 := &core.CompilerOptions{NoLib: core.TSTrue, Checkers: &four}
		stRaw, stPool := buildReclaimable(t, root, true, opts4, files, names)
		stPool.PrewarmNoEmitCheckers(t.Context())
		if HasInitializedReclaimableCheckersForTest(t, stRaw) || MaterializedReclaimableCheckerCountForTest(t, stRaw) != 0 {
			t.Fatalf("single-threaded PrewarmNoEmitCheckers initialized view=%v materialized=%d, want false/0",
				HasInitializedReclaimableCheckersForTest(t, stRaw),
				MaterializedReclaimableCheckerCountForTest(t, stRaw),
			)
		}

		opts1 := &core.CompilerOptions{NoLib: core.TSTrue, Checkers: &one}
		oneRaw, onePool := buildReclaimable(t, root, false, opts1, files, names)
		onePool.PrewarmNoEmitCheckers(t.Context())
		if got := MaterializedReclaimableCheckerCountForTest(t, oneRaw); got != 0 {
			t.Fatalf("1-slot PrewarmNoEmitCheckers materialized %d checkers, want 0", got)
		}
	})

	t.Run("maxWorkers caps prewarm and grouped diagnostic concurrency", func(t *testing.T) {
		const root = "/prewarm-max-workers"
		names := make([]string, 4)
		files := make(map[string]string, 4)
		for i := range 4 {
			p := tspath.ResolvePath(root, fmt.Sprintf("f%d.ts", i))
			names[i] = p
			files[p] = fmt.Sprintf("export const v%d: number = %q;\n", i, fmt.Sprintf("bad-%d", i))
		}
		opts4 := &core.CompilerOptions{SkipLibCheck: core.TSTrue, Checkers: &four}

		// maxWorkers == 1 skips parallel prewarming completely.
		lim1Raw, lim1Pool := buildReclaimable(t, root, false, opts4, files, names)
		lim1Pool.PrewarmNoEmitCheckers(t.Context(), 1)
		if HasInitializedReclaimableCheckersForTest(t, lim1Raw) || MaterializedReclaimableCheckerCountForTest(t, lim1Raw) != 0 {
			t.Fatalf("PrewarmNoEmitCheckers(limit=1) initialized view=%v materialized=%d, want false/0",
				HasInitializedReclaimableCheckersForTest(t, lim1Raw),
				MaterializedReclaimableCheckerCountForTest(t, lim1Raw),
			)
		}
		countFileDiags := func(ds []*ast.Diagnostic) int {
			n := 0
			for _, d := range ds {
				if d.File() != nil {
					n++
				}
			}
			return n
		}
		diags1 := program.NewFromCompiler(lim1Raw).NoEmitDiagnosticsWithWorkers(t.Context(), 1)
		if got := countFileDiags(diags1); got != 4 {
			t.Fatalf("NoEmitDiagnosticsWithWorkers(1) file diags = %d (total=%d), want 4", got, len(diags1))
		}

		// maxWorkers == 2 on a 4-checker pool caps concurrent prewarm workers to 2
		// while still materializing all 4 checker slots.
		// PrewarmNoEmitCheckers calls ctx.Err() once on entry and once per cold
		// slot inside the bounded work group, so counting calls after the entry
		// check directly observes worker concurrency without matching compiler
		// closure names.
		lim2Raw, lim2Pool := buildReclaimable(t, root, false, opts4, files, names)
		var calls, observed, active, peak atomic.Int32
		probeCtx := &prewarmWorkerProbeContext{
			Context: t.Context(),
			onErr: func() {
				if calls.Add(1) == 1 {
					return
				}
				observed.Add(1)
				cur := active.Add(1)
				defer active.Add(-1)
				for {
					prev := peak.Load()
					if cur <= prev || peak.CompareAndSwap(prev, cur) {
						break
					}
				}
				time.Sleep(10 * time.Millisecond)
			},
		}
		lim2Pool.PrewarmNoEmitCheckers(probeCtx, 2)
		if gotObserved := observed.Load(); gotObserved != 4 {
			t.Fatalf("PrewarmNoEmitCheckers(limit=2) worker probe invocations = %d, want 4", gotObserved)
		}
		if gotPeak := peak.Load(); gotPeak < 1 || gotPeak > 2 {
			t.Fatalf("PrewarmNoEmitCheckers(limit=2) peak workers = %d, want in [1, 2]", gotPeak)
		}
		if gotMat := MaterializedReclaimableCheckerCountForTest(t, lim2Raw); gotMat != 4 {
			t.Fatalf("PrewarmNoEmitCheckers(limit=2) materialized %d checkers, want 4", gotMat)
		}
		diags2 := program.NewFromCompiler(lim2Raw).NoEmitDiagnosticsWithWorkers(t.Context(), 2)
		if got := countFileDiags(diags2); got != 4 {
			t.Fatalf("NoEmitDiagnosticsWithWorkers(2) file diags = %d (total=%d), want 4", got, len(diags2))
		}
	})
}

type prewarmWorkerProbeContext struct {
	context.Context
	onErr func()
}

func (c *prewarmWorkerProbeContext) Err() error {
	c.onErr()
	return c.Context.Err()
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

func TestReclaimableCheckerPoolPanicSafety(t *testing.T) {
	newPool := func(t *testing.T, root string, checkerCount int, allowShrink bool) (*compiler.Program, *reclaimableCheckerPool, []*ast.SourceFile) {
		t.Helper()
		files := make(map[string]string, checkerCount)
		names := make([]string, checkerCount)
		for i := range checkerCount {
			p := tspath.ResolvePath(root, fmt.Sprintf("f%d.ts", i))
			names[i] = p
			files[p] = fmt.Sprintf("export const v%d: number = %d;\n", i, i)
		}
		fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files)
		host := hostfs.CreateCompilerHost(root, fsys)
		opts := &core.CompilerOptions{NoLib: core.TSTrue, Checkers: &checkerCount}
		cwd := hostfs.HostCurrentDirectory(host)
		rooted := make([]tspath.RootedFilePath, len(names))
		for i, name := range names {
			rooted[i] = tspath.ToRootedFilePath(name, cwd)
		}
		cfg := tsoptions.NewParsedCommandLine(opts, rooted, nil, cwd, host.FS().CaseSensitivity())
		raw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
			false,
			cfg,
			host,
			false,
			NewRightSizedCheckerPoolFactoryWithMemoryCache(checkerCount, names, allowShrink, &MemoryLimitCache{}),
		)
		if err != nil {
			t.Fatalf("CreateProgram(%s): %v", root, err)
		}
		pool, ok := raw.GetCheckerPool().(*reclaimableCheckerPool)
		if !ok {
			t.Fatalf("expected *reclaimableCheckerPool, got %T", raw.GetCheckerPool())
		}
		sfs := make([]*ast.SourceFile, 0, checkerCount)
		for _, name := range names {
			sf := raw.GetSourceFile(tspath.RootedFilePathFromAbsolute(name))
			if sf == nil {
				t.Fatalf("missing source file %q", name)
			}
			sfs = append(sfs, sf)
		}
		return raw, pool, sfs
	}

	catchPanic := func(fn func()) (recovered any) {
		defer func() { recovered = recover() }()
		fn()
		return nil
	}

	t.Run("GetChecker unlocks slot mutex on constructor panic", func(t *testing.T) {
		orig, pool, sfs := newPool(t, "/panic-get-checker", 2, true)
		pool.initOrLoadView()
		pool.program = nil

		if got := catchPanic(func() {
			_, done := pool.GetChecker(t.Context(), sfs[0])
			done()
		}); got == nil {
			t.Fatal("expected GetChecker to panic with nil program")
		}

		// Restore program; subsequent GetChecker on the same slot must not deadlock.
		pool.program = orig
		chk, done := pool.GetChecker(t.Context(), sfs[0])
		if chk == nil {
			t.Fatal("expected non-nil checker after recovery")
		}
		done()
	})

	assertUnlocked := func(t *testing.T, pool *reclaimableCheckerPool, view *checkerPoolView) {
		t.Helper()
		if !pool.initMu.TryLock() {
			t.Fatal("initMu still locked after panic")
		}
		pool.initMu.Unlock()
		for i, slot := range view.slots {
			if !slot.mu.TryLock() {
				t.Fatalf("slot %d still locked after panic", i)
			}
			slot.mu.Unlock()
		}
	}

	t.Run("GetGlobalDiagnostics releases slots on constructor panic", func(t *testing.T) {
		_, pool, _ := newPool(t, "/panic-global-init", 2, true)
		view := pool.initOrLoadView()
		pool.program = nil
		if catchPanic(func() { pool.GetGlobalDiagnostics() }) == nil {
			t.Fatal("expected lazy checker construction to panic")
		}
		assertUnlocked(t, pool, view)
	})

	for _, op := range []string{"ReclaimShardChecker", "GetGlobalDiagnostics", "ShrinkToAnchor"} {
		t.Run(op+" releases slots on diagnostic panic", func(t *testing.T) {
			raw, pool, files := newPool(t, "/panic-globals", 2, true)
			view := pool.initOrLoadView()
			idx := pool.CheckerSlotForFile(files[1])
			if idx == pool.CheckerSlotForFile(files[0]) {
				t.Fatal("expected separate anchor and victim slots")
			}

			// Seed a canceled checker directly. Normal lease release discards it.
			// Its next GetGlobalDiagnostics call panics while the pool holds the locks.
			c, _ := checker.NewChecker(raw, nil)
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			c.GetSuggestionDiagnostics(ctx, files[1])
			if !c.WasCanceled() {
				t.Fatal("expected a canceled checker")
			}
			view.slots[idx].checker = c
			pool.EnableNativeShardReclamation()
			got := catchPanic(func() {
				switch op {
				case "ReclaimShardChecker":
					pool.ReclaimShardChecker(files[1])
				case "GetGlobalDiagnostics":
					pool.GetGlobalDiagnostics()
				case "ShrinkToAnchor":
					pool.ShrinkToAnchor(files[0])
				}
			})
			if got == nil {
				t.Fatal("expected global diagnostics to panic")
			}
			assertUnlocked(t, pool, view)
		})
	}

	t.Run("PrewarmNoEmitCheckers releases slots on constructor panic", func(t *testing.T) {
		_, pool, _ := newPool(t, "/panic-prewarm-init", 2, true)
		view := pool.initOrLoadView()
		var calls atomic.Int32
		// The first Err call is on entry. All workers cross the same Once
		// before calling NewChecker under their individual slot locks.
		invalidate := sync.OnceFunc(func() { pool.program = nil })
		ctx := &prewarmWorkerProbeContext{
			Context: t.Context(),
			onErr: func() {
				if calls.Add(1) > 1 {
					invalidate()
				}
			},
		}
		if catchPanic(func() { pool.PrewarmNoEmitCheckers(ctx, 2) }) == nil {
			t.Fatal("expected prewarm checker construction to panic")
		}
		assertUnlocked(t, pool, view)
	})

	t.Run("PrewarmNoEmitCheckers joins sibling workers and rethrows", func(t *testing.T) {
		_, pool, sfs := newPool(t, "/panic-prewarm", 4, true)
		siblingStarted := make(chan struct{})
		var siblingOnce sync.Once
		var calls, active, siblingFinished atomic.Int32
		probeCtx := &prewarmWorkerProbeContext{
			Context: t.Context(),
			onErr: func() {
				switch calls.Add(1) {
				case 1:
					// Entry check before WorkGroup fan-out.
				case 2:
					active.Add(1)
					defer func() {
						siblingFinished.Add(1)
						active.Add(-1)
					}()
					siblingOnce.Do(func() { close(siblingStarted) })
					time.Sleep(25 * time.Millisecond)
				case 3:
					<-siblingStarted
					panic("boom-prewarm")
				}
			},
		}

		if got := catchPanic(func() {
			pool.PrewarmNoEmitCheckers(probeCtx, 4)
		}); got != "boom-prewarm" {
			t.Fatalf("PrewarmNoEmitCheckers panic = %v, want boom-prewarm", got)
		}
		if gotActive := active.Load(); gotActive != 0 {
			t.Fatalf("sibling prewarm worker still active (%d) when panic propagated", gotActive)
		}
		if siblingFinished.Load() != 1 {
			t.Fatalf("expected sibling worker to finish before rethrow, got %d", siblingFinished.Load())
		}

		// Every slot mutex must be unlocked so subsequent GetChecker calls succeed.
		for _, sf := range sfs {
			chk, done := pool.GetChecker(t.Context(), sf)
			if chk == nil {
				t.Fatalf("expected checker for %s after prewarm panic", sf.FileName().AsString())
			}
			done()
		}
	})

	t.Run("CollectGroupedFileDiagnostics joins sibling workers and rethrows", func(t *testing.T) {
		_, pool, sfs := newPool(t, "/panic-collect-grouped", 4, true)
		siblingStarted := make(chan struct{})
		var siblingOnce sync.Once
		var calls, active, siblingFinished atomic.Int32
		collect := func(_ context.Context, _ *ast.SourceFile) []*ast.Diagnostic {
			n := calls.Add(1)
			if n == 1 {
				active.Add(1)
				defer func() {
					siblingFinished.Add(1)
					active.Add(-1)
				}()
				siblingOnce.Do(func() { close(siblingStarted) })
				time.Sleep(25 * time.Millisecond)
				return nil
			}
			if n == 2 {
				<-siblingStarted
				panic("boom-collect-grouped")
			}
			return nil
		}

		if got := catchPanic(func() {
			pool.CollectGroupedFileDiagnostics(t.Context(), sfs, nil, collect, 4)
		}); got != "boom-collect-grouped" {
			t.Fatalf("CollectGroupedFileDiagnostics panic = %v, want boom-collect-grouped", got)
		}
		if gotActive := active.Load(); gotActive != 0 {
			t.Fatalf("sibling collect worker still active (%d) when panic propagated", gotActive)
		}
		if siblingFinished.Load() != 1 {
			t.Fatalf("expected sibling collect worker to finish before rethrow, got %d", siblingFinished.Load())
		}
	})
}
