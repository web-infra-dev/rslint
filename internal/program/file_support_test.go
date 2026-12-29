package program

import (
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
	reclaimable := newReclaimableCheckerPool(defaultProgram, 1, nil, true)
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
