package program

import (
	"fmt"
	"runtime"
	"sync/atomic"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
	"github.com/web-infra-dev/rslint/internal/utils/sysmem"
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

// SetCheckerPoolMemoryLimitForTest pins checkerPoolMemoryLimit for the duration
// of t so program_test cases exercising auto-sizing or multi-checker LPT
// partitioning stay deterministic under constrained GOMEMLIMIT environments.
func SetCheckerPoolMemoryLimitForTest(t *testing.T, limit sysmem.MemoryLimit) {
	t.Helper()
	prev := checkerPoolMemoryLimit
	checkerPoolMemoryLimit = func() sysmem.MemoryLimit { return limit }
	t.Cleanup(func() { checkerPoolMemoryLimit = prev })
}

func TestIsDefaultCompilerCheckerPool(t *testing.T) {
	const root = "/default-checker-pool-fixture"
	entry := tspath.ResolvePath(root, "index.ts")
	fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
		entry: "export const value: number = 1;\n",
	})
	defaultProgram, err := hostfs.CreateProgramFromOptions(
		false,
		&core.CompilerOptions{NoLib: core.TSTrue},
		[]string{entry},
		hostfs.CreateCompilerHost(root, fsys),
	)
	if err != nil {
		t.Fatalf("CreateProgramFromOptions: %v", err)
	}
	if !isDefaultCompilerCheckerPool(defaultProgram.GetCheckerPool()) {
		t.Fatalf("isDefaultCompilerCheckerPool(defaultProgram.GetCheckerPool()) = false (type %T), want true", defaultProgram.GetCheckerPool())
	}
	reclaimable := newReclaimableCheckerPool(defaultProgram, 1, nil, true, nil)
	if isDefaultCompilerCheckerPool(reclaimable) {
		t.Fatal("isDefaultCompilerCheckerPool(reclaimableCheckerPool) = true, want false")
	}
	if isDefaultCompilerCheckerPool(nil) {
		t.Fatal("isDefaultCompilerCheckerPool(nil) = true, want false")
	}
}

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

	// MaxConcurrentProgramsForResources mirrors pipeline admission caps.
	if got := MaxConcurrentProgramsForResources(sysmem.MemoryLimit{Bytes: 4 * gib, Known: true}, 8); got != 2 {
		t.Fatalf("4GiB/8CPU MaxConcurrentProgramsForResources = %d, want 2", got)
	}
	if got := MaxConcurrentProgramsForResources(sysmem.MemoryLimit{Bytes: 64 * gib, Known: true, UnresolvedConstraint: true}, 8); got != 2 {
		t.Fatalf("unresolved-constraint MaxConcurrentProgramsForResources = %d, want 2", got)
	}
	if got := MaxConcurrentProgramsForResources(sysmem.MemoryLimit{Bytes: 8 * gib, Known: true}, 8); got != 4 {
		t.Fatalf("8GiB/8CPU MaxConcurrentProgramsForResources = %d, want 4", got)
	}
	if got := MaxConcurrentProgramsForResources(sysmem.MemoryLimit{Bytes: 16 * gib, Known: true}, 2); got != 2 {
		t.Fatalf("16GiB/2CPU MaxConcurrentProgramsForResources = %d, want 2", got)
	}

	// On 8 GiB with 5,000 graph units (272 MiB/checker):
	// - Solo (concurrentPrograms=1): 2 GiB / 272 MiB -> 4 checkers.
	// - 4 concurrent Programs: (2 GiB / 4 = 512 MiB) / 272 MiB -> 1 checker.
	mem8G := sysmem.MemoryLimit{Bytes: 8 * gib, Known: true}
	if got := PlannedCheckerCountForResourcesWithConcurrency(false, 400, 5000, nil, 8, mem8G, 1); got != 4 {
		t.Fatalf("8GiB solo 5000 files = %d, want 4", got)
	}
	if got := PlannedCheckerCountForResourcesWithConcurrency(false, 400, 5000, nil, 8, mem8G, 4); got != 1 {
		t.Fatalf("8GiB 4-concurrent 5000 files = %d, want 1", got)
	}

	// On constrained 4 GiB with 8 requested projects, active divisor clamps to 2
	// (MaxConcurrentProgramsForResources), so 2,000 files (128 MiB/checker) get
	// (1 GiB / 2 = 512 MiB) / 128 MiB = 4 checkers rather than over-dividing by 8.
	mem4G := sysmem.MemoryLimit{Bytes: 4 * gib, Known: true}
	if got := PlannedCheckerCountForResourcesWithConcurrency(false, 400, 2000, nil, 8, mem4G, 8); got != 4 {
		t.Fatalf("4GiB 8-project clamped to 2 active (2000 files) = %d, want 4", got)
	}
	// With 5,000 files (272 MiB/checker) on 4 GiB and 2 concurrent Programs:
	// (1 GiB / 2 = 512 MiB) / 272 MiB = 1 checker (vs solo 1 GiB / 272 MiB = 3).
	if got := PlannedCheckerCountForResourcesWithConcurrency(false, 400, 5000, nil, 8, mem4G, 1); got != 3 {
		t.Fatalf("4GiB solo 5000 files = %d, want 3", got)
	}
	if got := PlannedCheckerCountForResourcesWithConcurrency(false, 400, 5000, nil, 8, mem4G, 2); got != 1 {
		t.Fatalf("4GiB 2-concurrent 5000 files = %d, want 1", got)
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
