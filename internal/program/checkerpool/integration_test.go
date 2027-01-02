package checkerpool_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"
	"weak"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/diagnostics"
	"github.com/microsoft/TypeScript/tsc/shim/tsoptions"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/program/checkerpool"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs/projectfs"
	"github.com/web-infra-dev/rslint/internal/utils/sysmem"
)

func testParsedCommandLine(opts *core.CompilerOptions, fileNames []string, host compiler.CompilerHost) *tsoptions.ParsedCommandLine {
	cwd := hostfs.HostCurrentDirectory(host)
	rooted := make([]tspath.RootedFilePath, len(fileNames))
	for i, name := range fileNames {
		rooted[i] = tspath.ToRootedFilePath(name, cwd)
	}
	return tsoptions.NewParsedCommandLine(opts, rooted, nil, cwd, host.FS().CaseSensitivity())
}

func TestPlannedCheckerCountRightSizesByDemandAndGraphScale(t *testing.T) {
	const gib = uint64(1) << 30
	mem16G := sysmem.MemoryLimit{Bytes: 16 * gib, Known: true}

	explicitThree := 3
	explicitZero := 0
	explicitHuge := 999
	cases := []struct {
		name           string
		singleThreaded bool
		targets        int
		files          int
		opts           *core.CompilerOptions
		want           int
	}{
		{"single-threaded", true, 200, 5000, nil, 1},
		{"explicit-option", false, 1, 200, &core.CompilerOptions{Checkers: &explicitThree}, 3},
		{"explicit-zero-floor", false, 80, 200, &core.CompilerOptions{Checkers: &explicitZero}, 1},
		{"explicit-clamped-to-256", false, 80, 5000, &core.CompilerOptions{Checkers: &explicitHuge}, 256},
		{"zero-targets", false, 0, 500, nil, 1},
		{"up-to-one-grain", false, 16, 4000, nil, 1},
		{"two-checkers", false, 17, 500, nil, 2},
		{"two-checkers-upper", false, 32, 500, nil, 2},
		{"three-checkers", false, 33, 500, nil, 3},
		{"three-checkers-upper", false, 48, 500, nil, 3},
		{"four-checkers", false, 49, 1200, nil, 4},
		{"large-graph-single-grain", false, 64, 25000, nil, 1},
	}
	for _, tc := range cases {
		if got := checkerpool.PlannedCheckerCountForResources(tc.singleThreaded, tc.targets, tc.files, tc.opts, 8, mem16G); got != tc.want {
			t.Errorf("%s: PlannedCheckerCountForResources = %d, want %d", tc.name, got, tc.want)
		}
	}

	// Verify GOMAXPROCS=1 and GOMAXPROCS=2 cap PlannedCheckerCountForResources directly,
	// and live PlannedCheckerCount respects runtime.GOMAXPROCS(1) regardless of host RAM.
	if got := checkerpool.PlannedCheckerCountForResources(false, 200, 500, nil, 1, mem16G); got != 1 {
		t.Errorf("GOMAXPROCS=1: PlannedCheckerCountForResources = %d, want 1", got)
	}
	if got := checkerpool.PlannedCheckerCountForResources(false, 200, 500, nil, 2, mem16G); got != 2 {
		t.Errorf("GOMAXPROCS=2: PlannedCheckerCountForResources = %d, want 2", got)
	}
	if got := checkerpool.PlannedCheckerCountForResources(false, 64, 64, nil, 8, sysmem.MemoryLimit{Bytes: 256 << 20, Known: true}); got != 1 {
		t.Errorf("256MiB: PlannedCheckerCountForResources = %d, want 1", got)
	}
	previousGOMAXPROCS := runtime.GOMAXPROCS(1)
	t.Cleanup(func() { runtime.GOMAXPROCS(previousGOMAXPROCS) })
	if got := checkerpool.PlannedCheckerCount(false, 200, 500, nil); got != 1 {
		t.Errorf("live GOMAXPROCS=1: PlannedCheckerCount = %d, want 1", got)
	}
}

func TestRightSizedCheckerPoolWeightScalingExternalLibsAndNoShrink(t *testing.T) {
	previousGOMAXPROCS := runtime.GOMAXPROCS(8)
	t.Cleanup(func() { runtime.GOMAXPROCS(previousGOMAXPROCS) })
	checkerpool.SetCheckerPoolMemoryLimitForTest(t, sysmem.MemoryLimit{Bytes: 16 << 30, Known: true})
	ctx := t.Context()

	t.Run("10 giant files scale beyond 1 checker while 1 giant file stays at 1", func(t *testing.T) {
		const root = "/reclaimable-giant-files"
		var bigBody strings.Builder
		for j := range 500 {
			fmt.Fprintf(&bigBody, "export function fn_%d(x: number): number { return x + %d; }\n", j, j)
		}
		bigSrc := bigBody.String()
		entries := make(map[string]string, 10)
		names := make([]string, 0, 10)
		for i := range 10 {
			p := tspath.ResolvePath(root, fmt.Sprintf("giant_%02d.ts", i))
			entries[p] = bigSrc
			names = append(names, p)
		}
		fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), entries)
		host := hostfs.CreateCompilerHost(root, fsys)
		opts := &core.CompilerOptions{Module: core.ModuleKindESNext, NoLib: core.TSTrue}

		cfgAll := testParsedCommandLine(opts, names, host)
		rawAll, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
			false, cfgAll, host, false,
			checkerpool.NewReclaimableCheckerPoolFactory(len(names), names),
		)
		if err != nil {
			t.Fatalf("CreateProgram(10 giant): %v", err)
		}
		progAll := lintprogram.NewFromCompiler(rawAll)
		if got := progAll.ConfiguredCheckerCount(); got < 2 {
			t.Fatalf("10 giant files ConfiguredCheckerCount = %d, want >= 2", got)
		}

		cfgOne := testParsedCommandLine(opts, names, host)
		rawOne, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
			false, cfgOne, host, false,
			checkerpool.NewReclaimableCheckerPoolFactory(1, names[:1]),
		)
		if err != nil {
			t.Fatalf("CreateProgram(1 giant): %v", err)
		}
		progOne := lintprogram.NewFromCompiler(rawOne)
		if got := progOne.ConfiguredCheckerCount(); got != 1 {
			t.Fatalf("1 giant file ConfiguredCheckerCount = %d, want 1", got)
		}
	})

	t.Run("full-program factory counts external d.ts when skipLibCheck is false", func(t *testing.T) {
		const root = "/reclaimable-external-dts"
		entries := make(map[string]string, 66)
		var imports strings.Builder
		for i := range 64 {
			rel := fmt.Sprintf("node_modules/ext-pkg/m_%02d.d.ts", i)
			entries[tspath.ResolvePath(root, rel)] = fmt.Sprintf("export declare const ext%d: number;\n", i)
			fmt.Fprintf(&imports, "import { ext%d } from 'ext-pkg/m_%02d';\n", i, i)
		}
		entries[tspath.ResolvePath(root, "node_modules/ext-pkg/package.json")] = `{"name":"ext-pkg","version":"1.0.0"}`
		entryPath := tspath.ResolvePath(root, "index.ts")
		entries[entryPath] = imports.String() + "export const ok = 1;\n"

		fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), entries)
		host := hostfs.CreateCompilerHost(root, fsys)
		for _, skipLibCheck := range []bool{false, true} {
			opts := &core.CompilerOptions{
				Module:           core.ModuleKindESNext,
				ModuleResolution: core.ModuleResolutionKindBundler,
				NoLib:            core.TSTrue,
			}
			if skipLibCheck {
				opts.SkipLibCheck = core.TSTrue
			}
			cfg := testParsedCommandLine(opts, []string{entryPath}, host)
			raw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
				false, cfg, host, false,
				checkerpool.NewFullProgramReclaimableCheckerPoolFactory(1),
			)
			if err != nil {
				t.Fatalf("skipLibCheck=%v CreateProgram: %v", skipLibCheck, err)
			}
			prog := lintprogram.NewFromCompiler(raw)
			got := prog.ConfiguredCheckerCount()
			if !skipLibCheck && got < 2 {
				t.Fatalf("skipLibCheck=false ConfiguredCheckerCount = %d, want >= 2 (external .d.ts checked)", got)
			}
			if skipLibCheck && got != 1 {
				t.Fatalf("skipLibCheck=true ConfiguredCheckerCount = %d, want 1", got)
			}
		}
	})

	t.Run("non-reclaimable right-sized pool keeps ShrinkCheckersAfterNative a no-op", func(t *testing.T) {
		const root = "/right-sized-no-shrink"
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
		cfg := testParsedCommandLine(opts, names, host)
		raw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
			false, cfg, host, false,
			checkerpool.NewRightSizedCheckerPoolFactory(len(names), names, false),
		)
		if err != nil {
			t.Fatalf("CreateProgram: %v", err)
		}
		prog := lintprogram.NewFromCompiler(raw)
		if got := prog.ConfiguredCheckerCount(); got != 3 {
			t.Fatalf("initial ConfiguredCheckerCount = %d, want 3", got)
		}
		anchor := prog.GetSourceFile(names[0])
		_, release := prog.TypeCheckerForFileExclusive(ctx, anchor)
		release()
		prog.ShrinkCheckersAfterNative(anchor)
		if got := prog.ConfiguredCheckerCount(); got != 3 {
			t.Fatalf("post-ShrinkCheckersAfterNative ConfiguredCheckerCount = %d, want 3 (no-op when allowShrink=false)", got)
		}
	})
}

func TestReclaimableCheckerPoolZeroAllocDeclarationDiagnosticsAndShrink(t *testing.T) {
	const root = "/reclaimable-checker-pool-test"
	const fileCount = 64
	files := make(map[string]string, fileCount+1)
	names := make([]string, 0, fileCount+1)
	// Include a heavy declaration file first to verify non-declaration syntax
	// partitioning still spreads implementation files across all 4 slots.
	heavyDecl := tspath.ResolvePath(root, "ambient.d.ts")
	names = append(names, heavyDecl)
	files[heavyDecl] = strings.Repeat("export declare const sym: number;\n", 400)
	for i := range fileCount {
		name := tspath.ResolvePath(root, fmt.Sprintf("mod_%02d.ts", i))
		names = append(names, name)
		if i == 0 {
			files[name] = "export const seed: number = 1;\nexport function fn0(x = 1): number { return x + seed; }\n"
		} else {
			files[name] = fmt.Sprintf(
				"import { seed } from './mod_%02d';\nexport const val%d: number = seed + %d;\nexport function fn%d(a: number): number { return a + val%d; }\n",
				i-1, i, i, i, i,
			)
		}
	}
	fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files)
	host := hostfs.CreateCompilerHost(root, fsys)
	targetNames := names[1:]

	buildReclaimable := func(targets int, isolatedDecls bool) *lintprogram.Program {
		fourCheckers := 4
		opts := &core.CompilerOptions{
			Module:      core.ModuleKindESNext,
			Declaration: core.TSTrue,
			NoLib:       core.TSTrue,
			Checkers:    &fourCheckers,
		}
		if isolatedDecls {
			opts.IsolatedDeclarations = core.TSTrue
		}
		cfg := testParsedCommandLine(opts, names, host)
		raw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
			false,
			cfg,
			host,
			false,
			checkerpool.NewReclaimableCheckerPoolFactory(targets, targetNames),
		)
		if err != nil {
			t.Fatalf("CreateProgramFromParsedConfigLenientWithCheckerPool: %v", err)
		}
		return lintprogram.NewFromCompiler(raw)
	}

	// Pre-initialization shrink caps planned count at 1 without instantiating checkers.
	lazyProg := buildReclaimable(fileCount, false)
	if !lazyProg.HasReclaimableCheckerPool() {
		t.Fatal("expected HasReclaimableCheckerPool() == true")
	}
	if got := lazyProg.ConfiguredCheckerCount(); got != 4 {
		t.Fatalf("initial ConfiguredCheckerCount = %d, want 4", got)
	}
	lazyProg.ShrinkCheckersAfterNative(lazyProg.GetSourceFile(names[1]))
	if got := lazyProg.ConfiguredCheckerCount(); got != 1 {
		t.Fatalf("post-pre-init-shrink ConfiguredCheckerCount = %d, want 1", got)
	}

	// Verify zero heap allocations per TypeCheckerForFile borrow/release on warm pool.
	allocProg := buildReclaimable(fileCount, false)
	allocSF := allocProg.GetSourceFile(names[1])
	bgCtx := context.Background()
	_, warmRelease := allocProg.TypeCheckerForFile(bgCtx, allocSF)
	warmRelease()
	if allocs := testing.AllocsPerRun(100, func() {
		_, rel := allocProg.TypeCheckerForFile(bgCtx, allocSF)
		rel()
	}); allocs != 0 {
		t.Fatalf("TypeCheckerForFile allocated %.1f objects/call, want 0", allocs)
	}

	prog := buildReclaimable(fileCount, true)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	seenCheckers := make(map[*checker.Checker]weak.Pointer[checker.Checker])
	// Choose the last implementation file as anchor so anchorIdx != 0.
	anchorSF := prog.GetSourceFile(names[len(names)-1])
	var anchorChecker *checker.Checker
	for _, sf := range prog.SourceFiles() {
		if sf.IsDeclarationFile {
			continue
		}
		c, done := prog.TypeCheckerForFileExclusive(ctx, sf)
		if c == nil {
			done()
			t.Fatal("expected non-nil checker")
		}
		if sf == anchorSF {
			anchorChecker = c
		}
		seenCheckers[c] = weak.Make(c)
		done()
	}
	if len(seenCheckers) != 4 {
		t.Fatalf("expected all 4 checker slots to be used across %d implementation files, got %d", fileCount, len(seenCheckers))
	}

	// Declaration, semantic, and global diagnostics must not self-deadlock on slot locks.
	declBefore := prog.CompilerQueries().Diagnostics(ctx, lintprogram.DeclarationDiagnostics, nil)
	semBefore := prog.CompilerQueries().Diagnostics(ctx, lintprogram.SemanticDiagnostics, anchorSF)
	globBefore := prog.CompilerQueries().Diagnostics(ctx, lintprogram.GlobalDiagnostics, nil)

	nonAnchorWeak := make([]weak.Pointer[checker.Checker], 0, len(seenCheckers)-1)
	for ptr, wp := range seenCheckers {
		if ptr != anchorChecker {
			nonAnchorWeak = append(nonAnchorWeak, wp)
		}
	}
	clear(seenCheckers)

	prog.ShrinkCheckersAfterNative(anchorSF)
	if got := prog.ConfiguredCheckerCount(); got != 1 {
		t.Fatalf("ConfiguredCheckerCount after ShrinkCheckersAfterNative = %d, want 1", got)
	}
	for _, sf := range prog.SourceFiles() {
		c, done := prog.TypeCheckerForFileExclusive(ctx, sf)
		if c != anchorChecker {
			done()
			t.Fatal("expected all post-shrink borrows to route to retained anchor checker")
		}
		done()
	}

	deadline := time.Now().Add(5 * time.Second)
	for {
		alive := 0
		for _, wp := range nonAnchorWeak {
			if wp.Value() != nil {
				alive++
			}
		}
		if alive == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d non-anchor checkers remained reachable after ShrinkCheckersAfterNative + GC", alive)
		}
		runtime.GC()
		runtime.Gosched()
	}

	declAfter := prog.CompilerQueries().Diagnostics(ctx, lintprogram.DeclarationDiagnostics, nil)
	semAfter := prog.CompilerQueries().Diagnostics(ctx, lintprogram.SemanticDiagnostics, anchorSF)
	globAfter := prog.CompilerQueries().Diagnostics(ctx, lintprogram.GlobalDiagnostics, nil)
	if len(declAfter) != len(declBefore) || len(semAfter) != len(semBefore) || len(globAfter) != len(globBefore) {
		t.Fatalf("diagnostic count changed after shrink: decl %d->%d sem %d->%d glob %d->%d",
			len(declBefore), len(declAfter), len(semBefore), len(semAfter), len(globBefore), len(globAfter))
	}
}

func TestReclaimableCheckerPoolTargetPartitioningAndBoundedWholeProgramDiagnostics(t *testing.T) {
	const root = "/reclaimable-partition-and-diags"
	const totalFiles = 256
	const selectedTargets = 64
	files := make(map[string]string, totalFiles)
	names := make([]string, 0, totalFiles)
	for i := range totalFiles {
		name := tspath.ResolvePath(root, fmt.Sprintf("mod_%03d.ts", i))
		names = append(names, name)
		if i == totalFiles-1 {
			files[name] = "export const bad: number = 'type-error';\n"
		} else {
			files[name] = "export const ok: number = 1234567890;\n"
		}
	}
	fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files)
	host := hostfs.CreateCompilerHost(root, fsys)

	t.Run("balances 64 selected targets across all 4 checkers in 256-file program", func(t *testing.T) {
		targetSlice := names[:selectedTargets]
		fourCheckers := 4
		cfg := testParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue, Checkers: &fourCheckers}, names, host)
		raw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
			false,
			cfg,
			host,
			false,
			checkerpool.NewReclaimableCheckerPoolFactory(len(targetSlice), targetSlice),
		)
		if err != nil {
			t.Fatalf("CreateProgramFromParsedConfigLenientWithCheckerPool: %v", err)
		}
		prog := lintprogram.NewFromCompiler(raw)
		if got := prog.ConfiguredCheckerCount(); got != 4 {
			t.Fatalf("ConfiguredCheckerCount = %d, want 4", got)
		}
		countsByChecker := make(map[*checker.Checker]int, 4)
		ctx := t.Context()
		for _, targetName := range targetSlice {
			sf := prog.GetSourceFile(targetName)
			if sf == nil {
				t.Fatalf("missing source file %q", targetName)
			}
			c, done := prog.TypeCheckerForFileExclusive(ctx, sf)
			countsByChecker[c]++
			done()
		}
		if len(countsByChecker) != 4 {
			t.Fatalf("64 targets used %d of 4 checkers, want all 4 active", len(countsByChecker))
		}
		for _, count := range countsByChecker {
			if count != 16 {
				t.Fatalf("checker target distribution = %v, want 16 targets per checker", countsByChecker)
			}
		}
		if diags := prog.CompilerQueries().Diagnostics(ctx, lintprogram.SemanticDiagnostics, nil); len(diags) != 1 {
			t.Fatalf("4-checker whole-program SemanticDiagnostics = %d, want 1", len(diags))
		}
	})

	t.Run("whole-program SemanticDiagnostics with 1 held checker bounds waiters to caller", func(t *testing.T) {
		cfg := testParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue}, names, host)
		raw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
			false,
			cfg,
			host,
			false,
			checkerpool.NewReclaimableCheckerPoolFactory(1, names[:1]),
		)
		if err != nil {
			t.Fatalf("CreateProgramFromParsedConfigLenientWithCheckerPool: %v", err)
		}
		prog := lintprogram.NewFromCompiler(raw)
		if got := prog.ConfiguredCheckerCount(); got != 1 {
			t.Fatalf("ConfiguredCheckerCount = %d, want 1", got)
		}

		ctx := t.Context()
		_, releaseHeld := prog.TypeCheckerForFileExclusive(ctx, prog.GetSourceFile(names[0]))
		releaseOnce := sync.OnceFunc(releaseHeld)
		defer releaseOnce()

		baseGoroutines := runtime.NumGoroutine()
		started := make(chan struct{})
		diagCh := make(chan []*ast.Diagnostic, 1)
		go func() {
			close(started)
			diagCh <- prog.CompilerQueries().Diagnostics(ctx, lintprogram.SemanticDiagnostics, nil)
		}()
		<-started
		time.Sleep(25 * time.Millisecond)

		extraGoroutines := runtime.NumGoroutine() - baseGoroutines
		if extraGoroutines > 8 {
			t.Fatalf("whole-program SemanticDiagnostics spawned %d extra goroutines while sole checker was held, want bounded to caller (<= 8, not %d)", extraGoroutines, totalFiles)
		}

		releaseOnce()
		diags := <-diagCh
		if len(diags) != 1 {
			t.Fatalf("1-checker whole-program SemanticDiagnostics = %d, want 1", len(diags))
		}
	})
}

func TestReclaimableCheckerPoolConcurrentQueriesDuringShrink(t *testing.T) {
	const root = "/reclaimable-concurrent-test"
	files := make(map[string]string, 49)
	names := make([]string, 0, 49)
	for i := range 49 {
		name := tspath.ResolvePath(root, fmt.Sprintf("f_%02d.ts", i))
		names = append(names, name)
		files[name] = fmt.Sprintf("export const x%d = %d;\n", i, i)
	}
	fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files)
	host := hostfs.CreateCompilerHost(root, fsys)
	cfg := testParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue}, names, host)
	raw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
		false,
		cfg,
		host,
		false,
		checkerpool.NewReclaimableCheckerPoolFactory(49, names),
	)
	if err != nil {
		t.Fatalf("CreateProgramFromParsedConfigLenientWithCheckerPool: %v", err)
	}
	prog := lintprogram.NewFromCompiler(raw)
	ctx := t.Context()
	sources := prog.SourceFiles()

	var wg sync.WaitGroup
	for w := range 6 {
		wg.Go(func() {
			for iter := range 20 {
				sf := sources[(w*7+iter)%len(sources)]
				c, done := prog.TypeCheckerForFileExclusive(ctx, sf)
				if c != nil && len(sf.Statements.Nodes) > 0 {
					_ = c.GetTypeAtLocation(sf.Statements.Nodes[0])
				}
				done()
				_ = prog.CompilerQueries().Diagnostics(ctx, lintprogram.GlobalDiagnostics, nil)
			}
		})
	}
	wg.Go(func() {
		prog.ShrinkCheckersAfterNative(sources[0])
	})
	wg.Wait()
}

func TestReclaimableCheckerPoolSymlinkTargetsNoCheckAndPathGC(t *testing.T) {
	t.Run("symlinked source roots match realpath targetPaths across all 4 checkers", func(t *testing.T) {
		tmp := t.TempDir()
		realDir := filepath.Join(tmp, "real")
		linkDir := filepath.Join(tmp, "linked")
		if err := os.MkdirAll(realDir, 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		if err := os.Symlink(realDir, linkDir); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
		const total = 256
		const targetCount = 64
		rootNames := make([]string, 0, total)
		realTargetPaths := make([]string, 0, targetCount)
		for i := range total {
			fileName := fmt.Sprintf("f_%03d.ts", i)
			realFile := filepath.Join(realDir, fileName)
			if err := os.WriteFile(realFile, []byte("export const value = 1000000;\n"), 0o644); err != nil {
				t.Fatalf("WriteFile: %v", err)
			}
			rootNames = append(rootNames, tspath.NormalizePath(filepath.Join(linkDir, fileName)))
			if i >= total-targetCount {
				realTargetPaths = append(realTargetPaths, tspath.NormalizePath(realFile))
			}
		}
		cwd := tspath.NormalizePath(tmp)
		fsys := bundled.WrapFS(osvfs.FS())
		host := hostfs.CreateCompilerHost(cwd, fsys)
		fourCheckers := 4
		cfg := testParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue, Checkers: &fourCheckers}, rootNames, host)
		raw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
			false,
			cfg,
			host,
			false,
			checkerpool.NewReclaimableCheckerPoolFactory(targetCount, realTargetPaths),
		)
		if err != nil {
			t.Fatalf("CreateProgramFromParsedConfigLenientWithCheckerPool: %v", err)
		}
		prog := lintprogram.NewFromCompiler(raw)
		if got := prog.ConfiguredCheckerCount(); got != 4 {
			t.Fatalf("ConfiguredCheckerCount = %d, want 4", got)
		}
		ctx := t.Context()
		countsByChecker := make(map[*checker.Checker]int, 4)
		for _, rootName := range rootNames[total-targetCount:] {
			sf := prog.GetSourceFile(rootName)
			if sf == nil {
				t.Fatalf("missing source file %q", rootName)
			}
			c, done := prog.TypeCheckerForFileExclusive(ctx, sf)
			countsByChecker[c]++
			done()
		}
		if len(countsByChecker) != 4 {
			t.Fatalf("symlinked targets used %d checkers, want 4", len(countsByChecker))
		}
		for _, count := range countsByChecker {
			if count != 16 {
				t.Fatalf("checker target distribution = %v, want 16 per checker", countsByChecker)
			}
		}
	})

	t.Run("noCheck skips checker materialization on cold and pre-init shrunk pools", func(t *testing.T) {
		const root = "/reclaimable-nocheck-test"
		files := make(map[string]string, 64)
		names := make([]string, 0, 64)
		for i := range 64 {
			name := tspath.ResolvePath(root, fmt.Sprintf("f_%02d.ts", i))
			names = append(names, name)
			files[name] = fmt.Sprintf("export const bad%d: string = %d;\n", i, i)
		}
		fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files)
		host := hostfs.CreateCompilerHost(root, fsys)
		for _, shrinkFirst := range []bool{false, true} {
			cfg := testParsedCommandLine(&core.CompilerOptions{
				NoLib:   core.TSTrue,
				NoCheck: core.TSTrue,
			}, names, host)
			raw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
				false,
				cfg,
				host,
				false,
				checkerpool.NewReclaimableCheckerPoolFactory(len(names), names),
			)
			if err != nil {
				t.Fatalf("CreateProgramFromParsedConfigLenientWithCheckerPool: %v", err)
			}
			prog := lintprogram.NewFromCompiler(raw)
			if shrinkFirst {
				prog.ShrinkCheckersAfterNative(prog.GetSourceFile(names[0]))
			}
			ctx := t.Context()
			if diags := prog.CompilerQueries().Diagnostics(ctx, lintprogram.SemanticDiagnostics, nil); len(diags) != 0 {
				t.Fatalf("noCheck SemanticDiagnostics = %d, want 0", len(diags))
			}
			if checkerpool.HasInitializedReclaimableCheckersForTest(t, raw) {
				t.Fatalf("noCheck materialized checkers (shrinkFirst=%v)", shrinkFirst)
			}
			c, done := prog.TypeCheckerForFileExclusive(ctx, prog.GetSourceFile(names[0]))
			if c == nil {
				t.Fatal("expected checker on explicit TypeCheckerForFileExclusive")
			}
			done()
			if !checkerpool.HasInitializedReclaimableCheckersForTest(t, raw) {
				t.Fatal("expected HasInitializedReclaimableCheckersForTest to report true after explicit checker borrow")
			}
		}
	})

	t.Run("targetPaths backing strings become GC-eligible after partitioning while Program and factory stay live", func(t *testing.T) {
		const root = "/reclaimable-path-gc-test"
		files := make(map[string]string, 32)
		names := make([]string, 0, 32)
		for i := range 32 {
			name := tspath.ResolvePath(root, fmt.Sprintf("f_%02d.ts", i))
			names = append(names, name)
			files[name] = fmt.Sprintf("export const v%d = %d;\n", i, i)
		}
		fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files)
		host := hostfs.CreateCompilerHost(root, fsys)
		cfg := testParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue}, names, host)

		buildAndPartition := func() (*lintprogram.Program, func(*compiler.Program) compiler.CheckerPool, weak.Pointer[byte]) {
			heapTarget := strings.Clone(strings.Repeat("/", 512) + strings.TrimPrefix(names[0], "/"))
			wp := weak.Make(unsafe.StringData(heapTarget))
			factory := checkerpool.NewReclaimableCheckerPoolFactory(len(names), append([]string{heapTarget}, names[1:]...))
			heapTarget = ""
			_ = heapTarget

			raw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(false, cfg, host, false, factory)
			if err != nil {
				t.Fatalf("CreateProgramFromParsedConfigLenientWithCheckerPool: %v", err)
			}
			prog := lintprogram.NewFromCompiler(raw)
			c, done := prog.TypeCheckerForFileExclusive(t.Context(), prog.GetSourceFile(names[0]))
			if c == nil {
				t.Fatal("expected non-nil checker")
			}
			done()
			return prog, factory, wp
		}

		prog, factory, wp := buildAndPartition()
		for range 5 {
			runtime.GC()
		}
		if wp.Value() != nil {
			t.Fatal("targetPaths string backing array remained live after checker-pool partitioning")
		}
		runtime.KeepAlive(prog)
		runtime.KeepAlive(factory)
	})
}

func TestReclaimableCheckerPoolReplacesCanceledCheckerOnRelease(t *testing.T) {
	const root = "/reclaimable-pool-cancel-test"
	file := tspath.ResolvePath(root, "a.ts")
	fs := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
		file: "export const value: number = 1;\n",
	})
	host := hostfs.CreateCompilerHost(root, fs)
	cfg := tsoptions.NewParsedCommandLine(
		&core.CompilerOptions{
			Strict:       core.TSTrue,
			NoEmit:       core.TSTrue,
			SkipLibCheck: core.TSTrue,
		},
		[]tspath.RootedFilePath{tspath.RootedFilePathFromAbsolute(file)},
		nil,
		hostfs.HostCurrentDirectory(host),
		host.FS().CaseSensitivity(),
	)
	raw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
		false,
		cfg,
		host,
		false,
		checkerpool.NewReclaimableCheckerPoolFactory(1, []string{file}),
	)
	if err != nil {
		t.Fatalf("CreateProgramFromParsedConfigLenientWithCheckerPool: %v", err)
	}
	prog := lintprogram.NewFromCompiler(raw)
	sf := prog.GetSourceFile(file)
	if sf == nil {
		t.Fatal("source file missing")
	}

	c1, done1 := prog.TypeCheckerForFileExclusive(t.Context(), sf)
	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()
	// Calling GetSuggestionDiagnostics with an already-canceled context sets c1.wasCanceled = true.
	_ = c1.GetSuggestionDiagnostics(canceledCtx, sf)
	if !c1.WasCanceled() {
		done1()
		t.Fatal("expected checker to record WasCanceled after canceled diagnostics call")
	}
	done1()
	if got := checkerpool.MaterializedReclaimableCheckerCountForTest(t, raw); got != 0 {
		t.Fatalf("expected canceled checker to be lazily dropped on release, got %d materialized", got)
	}

	// Next lease MUST receive a fresh non-canceled checker and not panic on diagnostics.
	c2, done2 := prog.TypeCheckerForFileExclusive(t.Context(), sf)
	if c2 == c1 {
		done2()
		t.Fatal("expected reclaimableCheckerPool to replace canceled checker on release")
	}
	if c2.WasCanceled() {
		done2()
		t.Fatal("replacement checker unexpectedly marked WasCanceled")
	}
	_ = c2.GetSuggestionDiagnostics(t.Context(), sf)

	// Re-cancel and verify GlobalDiagnostics after release cleanly materializes
	// a fresh non-canceled checker instead of panicking or returning empty globals.
	_ = c2.GetSuggestionDiagnostics(canceledCtx, sf)
	if !c2.WasCanceled() {
		done2()
		t.Fatal("expected c2 to record WasCanceled")
	}
	done2()
	if got := checkerpool.MaterializedReclaimableCheckerCountForTest(t, raw); got != 0 {
		t.Fatalf("expected second canceled checker to be lazily dropped, got %d materialized", got)
	}
	_ = prog.CompilerQueries().Diagnostics(t.Context(), lintprogram.GlobalDiagnostics, nil)
	if got := checkerpool.MaterializedReclaimableCheckerCountForTest(t, raw); got != 1 {
		t.Fatalf("expected GlobalDiagnostics after cancel release to materialize 1 fresh checker, got %d", got)
	}
}

func TestCompilerQueriesGlobalAndDeclarationDiagnosticsReclaimableParity(t *testing.T) {
	previousGOMAXPROCS := runtime.GOMAXPROCS(8)
	t.Cleanup(func() { runtime.GOMAXPROCS(previousGOMAXPROCS) })
	checkerpool.SetCheckerPoolMemoryLimitForTest(t, sysmem.MemoryLimit{Bytes: 16 << 30, Known: true})

	const root = "/reclaimable-decl-global-parity"
	files := make(map[string]string, 66)
	names := make([]string, 0, 66)
	declOnly := tspath.ResolvePath(root, "ambient.d.ts")
	names = append(names, declOnly)
	files[declOnly] = "export declare const ambient: number;\n"
	for i := range 64 {
		name := tspath.ResolvePath(root, fmt.Sprintf("m_%02d.ts", i))
		names = append(names, name)
		if i%16 == 0 {
			// Emit a declaration error (TS4094: private property on exported anonymous class type).
			files[name] = fmt.Sprintf("export const leak%d = (() => { class Hidden%d { private secret = %d; } return new Hidden%d(); })();\n", i, i, i, i)
		} else {
			files[name] = fmt.Sprintf("export const v%d: number = %d;\n", i, i)
		}
	}
	fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files)
	host := hostfs.CreateCompilerHost(root, fsys)
	opts := &core.CompilerOptions{
		Module:      core.ModuleKindESNext,
		Declaration: core.TSTrue,
		NoLib:       core.TSTrue,
	}

	baseCfg := testParsedCommandLine(opts, names, host)
	baseRaw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(false, baseCfg, host, false, nil)
	if err != nil {
		t.Fatalf("baseline CreateProgram: %v", err)
	}
	baseProg := lintprogram.NewFromCompiler(baseRaw)

	recCfg := testParsedCommandLine(opts, names, host)
	recRaw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
		false,
		recCfg,
		host,
		false,
		checkerpool.NewFullProgramReclaimableCheckerPoolFactory(len(names)),
	)
	if err != nil {
		t.Fatalf("reclaimable CreateProgram: %v", err)
	}
	recProg := lintprogram.NewFromCompiler(recRaw)
	if got := recProg.ConfiguredCheckerCount(); got != 4 {
		t.Fatalf("full-program reclaimable ConfiguredCheckerCount = %d, want 4", got)
	}
	// Verify ConfigureReclaimableTargets on a full-program pool respects its
	// minDemand floor (never downgrades below root count) and can still upgrade
	// when bound targets exceed initial roots.
	recProg.ConfigureReclaimableTargets(1, names[1:2])
	if got := recProg.ConfiguredCheckerCount(); got != 4 {
		t.Fatalf("full-program pool downgraded ConfiguredCheckerCount to %d on 1 bound target, want 4", got)
	}
	thinCfg := testParsedCommandLine(opts, names[:2], host)
	thinRaw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
		false,
		thinCfg,
		host,
		false,
		checkerpool.NewFullProgramReclaimableCheckerPoolFactory(1),
	)
	if err != nil {
		t.Fatalf("thin full-program CreateProgram: %v", err)
	}
	thinProg := lintprogram.NewFromCompiler(thinRaw)
	if got := thinProg.ConfiguredCheckerCount(); got != 1 {
		t.Fatalf("thin full-program initial ConfiguredCheckerCount = %d, want 1", got)
	}
	thinProg.ConfigureReclaimableTargets(65, names)
	if got := thinProg.ConfiguredCheckerCount(); got != 2 {
		// 2 total files in thinRaw caps PlannedCheckerCount at len(files) = 2.
		t.Fatalf("thin full-program upgraded ConfiguredCheckerCount = %d, want 2", got)
	}

	diagSigs := func(diags []*ast.Diagnostic) []string {
		out := make([]string, len(diags))
		for i, d := range diags {
			file := ""
			if d.File() != nil {
				file = d.File().FileName().AsString()
			}
			out[i] = fmt.Sprintf("%s:%d:%d", file, d.Code(), d.Pos())
		}
		return out
	}

	ctx := t.Context()
	wantDecl := diagSigs(baseProg.CompilerQueries().Diagnostics(ctx, lintprogram.DeclarationDiagnostics, nil))
	gotDecl := diagSigs(recProg.CompilerQueries().Diagnostics(ctx, lintprogram.DeclarationDiagnostics, nil))
	if len(wantDecl) != 4 {
		t.Fatalf("expected 4 declaration diagnostics, got %v", wantDecl)
	}
	if !slices.Equal(gotDecl, wantDecl) {
		t.Fatalf("DeclarationDiagnostics mismatch:\ngot:  %v\nwant: %v", gotDecl, wantDecl)
	}

	wantGlob := diagSigs(baseProg.CompilerQueries().Diagnostics(ctx, lintprogram.GlobalDiagnostics, nil))
	gotGlob := diagSigs(recProg.CompilerQueries().Diagnostics(ctx, lintprogram.GlobalDiagnostics, nil))
	if !slices.Equal(gotGlob, wantGlob) {
		t.Fatalf("GlobalDiagnostics mismatch:\ngot:  %v\nwant: %v", gotGlob, wantGlob)
	}

	// Verify 1-checker reclaimable pool bounds DeclarationDiagnostics(nil) goroutines to caller.
	singleCfg := testParsedCommandLine(opts, names, host)
	singleRaw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
		false,
		singleCfg,
		host,
		false,
		checkerpool.NewReclaimableCheckerPoolFactory(1, names[1:2]),
	)
	if err != nil {
		t.Fatalf("single-checker CreateProgram: %v", err)
	}
	singleProg := lintprogram.NewFromCompiler(singleRaw)
	_, releaseHeld := singleProg.TypeCheckerForFileExclusive(ctx, singleProg.GetSourceFile(names[1]))
	releaseOnce := sync.OnceFunc(releaseHeld)
	defer releaseOnce()

	baseGoroutines := runtime.NumGoroutine()
	started := make(chan struct{})
	declCh := make(chan []*ast.Diagnostic, 1)
	go func() {
		close(started)
		declCh <- singleProg.CompilerQueries().Diagnostics(ctx, lintprogram.DeclarationDiagnostics, nil)
	}()
	<-started
	time.Sleep(25 * time.Millisecond)
	if extra := runtime.NumGoroutine() - baseGoroutines; extra > 8 {
		t.Fatalf("DeclarationDiagnostics(nil) spawned %d extra goroutines while sole checker was held, want <= 8", extra)
	}
	releaseOnce()
	if gotSingle := diagSigs(<-declCh); !slices.Equal(gotSingle, wantDecl) {
		t.Fatalf("1-checker DeclarationDiagnostics mismatch:\ngot:  %v\nwant: %v", gotSingle, wantDecl)
	}

	// Verify GlobalDiagnostics on an external pool (mirroring project.CheckerPool)
	// still merges both collector.GetGlobalDiagnostics() and the CheckerLifetimeAPI checker.
	var extGetCheckerCalls atomic.Int32
	extRaw, err := compiler.NewProgram(context.Background(), compiler.ProgramOptions{
		ProgramConfig: compiler.ProgramConfig{Config: baseCfg},
		ProgramHosts:  compiler.ProgramHosts{Host: host},
		ProgramFactories: compiler.ProgramFactories{
			CreateCheckerPool: func(prog *compiler.Program) compiler.CheckerPool {
				return &countingExternalGlobalPool{
					program: prog,
					calls:   &extGetCheckerCalls,
					extra: []*ast.Diagnostic{
						ast.NewDiagnostic(nil, core.NewTextRange(0, 0), diagnostics.Cannot_find_global_type_0, "ExternalPoolGlobal"),
					},
				}
			},
		},
	})
	if err != nil {
		t.Fatalf("compiler.NewProgram(external): %v", err)
	}
	extProg := lintprogram.NewFromCompiler(extRaw)
	extGlobs := extProg.CompilerQueries().Diagnostics(ctx, lintprogram.GlobalDiagnostics, nil)
	if extGetCheckerCalls.Load() != 1 {
		t.Fatalf("external pool GlobalDiagnostics called GetChecker %d times, want 1", extGetCheckerCalls.Load())
	}
	foundExtra := false
	for _, d := range extGlobs {
		if d.Code() == diagnostics.Cannot_find_global_type_0.Code() {
			foundExtra = true
			break
		}
	}
	if !foundExtra {
		t.Fatalf("external pool GlobalDiagnostics lost collector global diagnostic: %+v", extGlobs)
	}

	t.Run("full-program pool distributes mixed declaration and implementation roots across checkers", func(t *testing.T) {
		const mixedRoot = "/reclaimable-mixed-decl-roots"
		mixedFiles := make(map[string]string, 65)
		mixedNames := make([]string, 0, 65)
		for i := range 64 {
			name := tspath.ResolvePath(mixedRoot, fmt.Sprintf("d_%02d.d.ts", i))
			mixedNames = append(mixedNames, name)
			mixedFiles[name] = fmt.Sprintf("export declare const d%02d: UnknownDeclType%02d;\n", i, i)
		}
		indexName := tspath.ResolvePath(mixedRoot, "index.ts")
		mixedNames = append(mixedNames, indexName)
		mixedFiles[indexName] = "export const entry: number = 1;\n"

		mixedFS := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), mixedFiles)
		mixedHost := hostfs.CreateCompilerHost(mixedRoot, mixedFS)
		mixedOpts := &core.CompilerOptions{
			Module:              core.ModuleKindESNext,
			Lib:                 []string{"lib.es2022.d.ts"},
			SkipLibCheck:        core.TSFalse,
			SkipDefaultLibCheck: core.TSTrue,
		}
		mixedCfg := testParsedCommandLine(mixedOpts, mixedNames, mixedHost)
		mixedRaw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
			false,
			mixedCfg,
			mixedHost,
			false,
			checkerpool.NewFullProgramReclaimableCheckerPoolFactory(len(mixedNames)),
		)
		if err != nil {
			t.Fatalf("mixed CreateProgram: %v", err)
		}
		if len(mixedRaw.SourceFiles()) <= len(mixedNames) {
			t.Fatalf("fixture expected bundled default lib files in SourceFiles (got %d <= %d)", len(mixedRaw.SourceFiles()), len(mixedNames))
		}
		mixedProg := lintprogram.NewFromCompiler(mixedRaw)
		if got := mixedProg.ConfiguredCheckerCount(); got != 4 {
			t.Fatalf("mixed ConfiguredCheckerCount = %d, want 4", got)
		}

		countsByChecker := make(map[*checker.Checker]int, 4)
		for _, name := range mixedNames {
			sf := mixedProg.GetSourceFile(name)
			if sf == nil {
				t.Fatalf("missing source file %q", name)
			}
			c, done := mixedProg.TypeCheckerForFileExclusive(ctx, sf)
			countsByChecker[c]++
			done()
		}
		if len(countsByChecker) != 4 {
			t.Fatalf("65 mixed roots used %d of 4 checkers (%v), want all 4 active", len(countsByChecker), countsByChecker)
		}
		for _, count := range countsByChecker {
			if count < 14 || count > 19 {
				t.Fatalf("mixed root checker distribution = %v, want balanced (~16-17 per checker)", countsByChecker)
			}
		}

		gotSem := mixedProg.CompilerQueries().Diagnostics(ctx, lintprogram.SemanticDiagnostics, nil)
		if len(gotSem) != 64 {
			t.Fatalf("mixed SemanticDiagnostics count = %d, want 64 TS2304 diagnostics", len(gotSem))
		}
		seenDeclFiles := make(map[string]struct{}, 64)
		for i, d := range gotSem {
			if d.Code() != diagnostics.Cannot_find_name_0.Code() {
				t.Fatalf("mixed SemanticDiagnostics[%d] code = %d, want 2304", i, d.Code())
			}
			if d.File() == nil {
				t.Fatalf("mixed SemanticDiagnostics[%d] missing file", i)
			}
			seenDeclFiles[d.File().FileName().AsString()] = struct{}{}
		}
		if len(seenDeclFiles) != 64 {
			t.Fatalf("mixed SemanticDiagnostics covered %d distinct .d.ts files, want 64", len(seenDeclFiles))
		}

		// Thin-root variant: 1 implementation root referencing 64 local .d.ts files
		// with skipLibCheck: false and skipDefaultLibCheck: true must also scale to
		// 4 checkers via checkedFirstPartyFiles and balance all 65 files across slots.
		const thinDeclRoot = "/reclaimable-thin-decl-roots"
		thinDeclFiles := make(map[string]string, 65)
		var refs strings.Builder
		thinDeclChecked := make([]string, 0, 65)
		for i := range 64 {
			rel := fmt.Sprintf("t_%02d.d.ts", i)
			full := tspath.ResolvePath(thinDeclRoot, rel)
			thinDeclFiles[full] = fmt.Sprintf("declare const t%02d: MissingThinType%02d;\n", i, i)
			thinDeclChecked = append(thinDeclChecked, full)
			fmt.Fprintf(&refs, "/// <reference path=%q />\n", "./"+rel)
		}
		thinEntry := tspath.ResolvePath(thinDeclRoot, "index.ts")
		thinDeclFiles[thinEntry] = refs.String() + "export const ok: number = 1;\n"
		thinDeclChecked = append(thinDeclChecked, thinEntry)

		thinDeclFS := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), thinDeclFiles)
		thinDeclHost := hostfs.CreateCompilerHost(thinDeclRoot, thinDeclFS)
		thinDeclCfg := testParsedCommandLine(mixedOpts, []string{thinEntry}, thinDeclHost)
		thinDeclRaw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
			false,
			thinDeclCfg,
			thinDeclHost,
			false,
			checkerpool.NewFullProgramReclaimableCheckerPoolFactory(1),
		)
		if err != nil {
			t.Fatalf("thin-decl CreateProgram: %v", err)
		}
		thinDeclProg := lintprogram.NewFromCompiler(thinDeclRaw)
		if got := thinDeclProg.ConfiguredCheckerCount(); got != 4 {
			t.Fatalf("thin-decl ConfiguredCheckerCount = %d, want 4", got)
		}
		thinCounts := make(map[*checker.Checker]int, 4)
		for _, name := range thinDeclChecked {
			sf := thinDeclProg.GetSourceFile(name)
			if sf == nil {
				t.Fatalf("missing thin-decl source file %q", name)
			}
			c, done := thinDeclProg.TypeCheckerForFileExclusive(ctx, sf)
			thinCounts[c]++
			done()
		}
		if len(thinCounts) != 4 {
			t.Fatalf("thin-decl 65 checked files used %d of 4 checkers (%v), want all 4 active", len(thinCounts), thinCounts)
		}
		if thinSem := thinDeclProg.CompilerQueries().Diagnostics(ctx, lintprogram.SemanticDiagnostics, nil); len(thinSem) != 64 {
			t.Fatalf("thin-decl SemanticDiagnostics count = %d, want 64", len(thinSem))
		}

		// Tiny 1-file project with default lib checks enabled (skipLibCheck=false,
		// skipDefaultLibCheck=false) must NOT count bundled default lib files as
		// first-party demand and inflate to 4 checkers.
		const tinyDefaultLibRoot = "/reclaimable-tiny-default-lib"
		tinyEntry := tspath.ResolvePath(tinyDefaultLibRoot, "index.ts")
		tinyFS := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), map[string]string{
			tinyEntry: "export const n: number = 1;\n",
		})
		tinyHost := hostfs.CreateCompilerHost(tinyDefaultLibRoot, tinyFS)
		tinyCfg := testParsedCommandLine(&core.CompilerOptions{
			Module: core.ModuleKindESNext,
			Lib:    []string{"lib.es2022.d.ts"},
		}, []string{tinyEntry}, tinyHost)
		tinyRaw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
			false,
			tinyCfg,
			tinyHost,
			false,
			checkerpool.NewFullProgramReclaimableCheckerPoolFactory(1),
		)
		if err != nil {
			t.Fatalf("tiny default-lib CreateProgram: %v", err)
		}
		tinyProg := lintprogram.NewFromCompiler(tinyRaw)
		if got := tinyProg.ConfiguredCheckerCount(); got != 1 {
			t.Fatalf("tiny default-lib ConfiguredCheckerCount = %d, want 1", got)
		}
	})

	t.Run("full-program pool balances bound lint targets independently of checked libs and ts-nocheck", func(t *testing.T) {
		for _, tc := range []struct {
			name         string
			skipLibCheck bool
			noCheckFirst bool
			wantSemCount int
		}{
			{
				name:         "default library checks enabled",
				skipLibCheck: false,
				noCheckFirst: false,
				wantSemCount: 5,
			},
			{
				name:         "skipLibCheck with ts-nocheck on first 63 files",
				skipLibCheck: true,
				noCheckFirst: true,
				wantSemCount: 1,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				const targetRoot = "/reclaimable-full-program-bound-targets"
				targetFiles := make(map[string]string, 64)
				targetNames := make([]string, 0, 64)
				for i := range 64 {
					name := tspath.ResolvePath(targetRoot, fmt.Sprintf("mod_%02d.ts", i))
					targetNames = append(targetNames, name)
					var src string
					if i == 63 || (!tc.noCheckFirst && i%16 == 0) {
						src = fmt.Sprintf("export const value%02d: number = \"%02d\";\n", i, i)
					} else {
						src = fmt.Sprintf("export const value%02d: number = %d;\n", i, 1000+i)
					}
					if tc.noCheckFirst && i != 63 {
						src = "// @ts-nocheck\n" + src
					}
					targetFiles[name] = src
				}
				targetFS := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), targetFiles)
				targetHost := hostfs.CreateCompilerHost(targetRoot, targetFS)
				targetOpts := &core.CompilerOptions{
					Strict: core.TSTrue,
					Module: core.ModuleKindESNext,
					Target: core.ScriptTargetES2022,
				}
				if tc.skipLibCheck {
					targetOpts.SkipLibCheck = core.TSTrue
				}

				baseTargetCfg := testParsedCommandLine(targetOpts, targetNames, targetHost)
				baseTargetRaw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(false, baseTargetCfg, targetHost, false, nil)
				if err != nil {
					t.Fatalf("baseline CreateProgram: %v", err)
				}
				baseTargetProg := lintprogram.NewFromCompiler(baseTargetRaw)

				fullTargetCfg := testParsedCommandLine(targetOpts, targetNames, targetHost)
				fullTargetRaw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
					false,
					fullTargetCfg,
					targetHost,
					false,
					checkerpool.NewFullProgramReclaimableCheckerPoolFactory(len(targetNames)),
				)
				if err != nil {
					t.Fatalf("full-program CreateProgram: %v", err)
				}
				fullTargetProg := lintprogram.NewFromCompiler(fullTargetRaw)
				fullTargetProg.ConfigureReclaimableTargets(len(targetNames), targetNames)
				if got := fullTargetProg.ConfiguredCheckerCount(); got != 4 {
					t.Fatalf("ConfiguredCheckerCount = %d, want 4", got)
				}

				wantSem := diagSigs(baseTargetProg.CompilerQueries().Diagnostics(ctx, lintprogram.SemanticDiagnostics, nil))
				gotSem := diagSigs(fullTargetProg.CompilerQueries().Diagnostics(ctx, lintprogram.SemanticDiagnostics, nil))
				if len(wantSem) != tc.wantSemCount {
					t.Fatalf("baseline SemanticDiagnostics count = %d (%v), want %d", len(wantSem), wantSem, tc.wantSemCount)
				}
				if !slices.Equal(gotSem, wantSem) {
					t.Fatalf("SemanticDiagnostics mismatch:\ngot:  %v\nwant: %v", gotSem, wantSem)
				}

				targetSet := make(map[string]struct{}, len(targetNames))
				targetCounts := make(map[*checker.Checker]int, 4)
				assignedChecker := make(map[*ast.SourceFile]*checker.Checker, len(targetNames))
				for _, name := range targetNames {
					targetSet[name] = struct{}{}
					sf := fullTargetProg.GetSourceFile(name)
					if sf == nil {
						t.Fatalf("missing source file %q", name)
					}
					c, done := fullTargetProg.TypeCheckerForFileExclusive(ctx, sf)
					targetCounts[c]++
					assignedChecker[sf] = c
					done()
				}
				groups := make([]int, 0, len(targetCounts))
				for _, count := range targetCounts {
					groups = append(groups, count)
				}
				slices.Sort(groups)
				t.Logf("bound target distribution across checkers = %v", groups)
				if !slices.Equal(groups, []int{16, 16, 16, 16}) {
					t.Fatalf("bound target checker distribution = %v, want [16 16 16 16]", groups)
				}
				for sf, wantChecker := range assignedChecker {
					c, done := fullTargetProg.TypeCheckerForFileExclusive(ctx, sf)
					done()
					if c != wantChecker {
						t.Fatalf("checker assignment for %q was not stable across queries", sf.FileName())
					}
				}

				if !tc.skipLibCheck {
					libCounts := make(map[*checker.Checker]int, 4)
					libFiles := 0
					for _, sf := range fullTargetProg.SourceFiles() {
						if _, isTarget := targetSet[sf.FileName().AsString()]; isTarget {
							continue
						}
						libFiles++
						c, done := fullTargetProg.TypeCheckerForFileExclusive(ctx, sf)
						libCounts[c]++
						done()
					}
					if libFiles == 0 {
						t.Fatal("fixture expected bundled default lib files in SourceFiles")
					}
					libGroups := make([]int, 0, len(libCounts))
					for _, count := range libCounts {
						libGroups = append(libGroups, count)
					}
					slices.Sort(libGroups)
					t.Logf("default lib distribution across checkers (%d files) = %v", libFiles, libGroups)
					if len(libCounts) != 4 {
						t.Fatalf("bundled default lib files used %d of 4 checkers (%v), want all 4 active", len(libCounts), libGroups)
					}
				}
			})
		}
	})

	t.Run("full-program pool balances unbound ts-nocheck declaration checks across all checkers", func(t *testing.T) {
		const dtsRoot = "/reclaimable-unbound-decl-checks"
		dtsEntries := make(map[string]string, 64)
		dtsNames := make([]string, 0, 64)
		for i := range 64 {
			name := tspath.ResolvePath(dtsRoot, fmt.Sprintf("mod_%02d.ts", i))
			dtsNames = append(dtsNames, name)
			dtsEntries[name] = "// @ts-nocheck\nexport const leak = (() => { class Hidden { private secret = 1; } return new Hidden(); })();\n"
		}
		dtsEntries[dtsNames[63]] = "export const ok = 1;\n"

		dtsFS := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), dtsEntries)
		dtsHost := hostfs.CreateCompilerHost(dtsRoot, dtsFS)
		dtsOpts := &core.CompilerOptions{
			Strict:       core.TSTrue,
			Module:       core.ModuleKindESNext,
			Target:       core.ScriptTargetES2022,
			SkipLibCheck: core.TSTrue,
			Declaration:  core.TSTrue,
		}

		baseDtsCfg := testParsedCommandLine(dtsOpts, dtsNames, dtsHost)
		baseDtsRaw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(false, baseDtsCfg, dtsHost, false, nil)
		if err != nil {
			t.Fatalf("baseline CreateProgram: %v", err)
		}
		baseDtsProg := lintprogram.NewFromCompiler(baseDtsRaw)

		fullDtsCfg := testParsedCommandLine(dtsOpts, dtsNames, dtsHost)
		fullDtsRaw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
			false,
			fullDtsCfg,
			dtsHost,
			false,
			checkerpool.NewFullProgramReclaimableCheckerPoolFactory(len(dtsNames)),
		)
		if err != nil {
			t.Fatalf("full-program CreateProgram: %v", err)
		}
		fullDtsProg := lintprogram.NewFromCompiler(fullDtsRaw)
		if got := fullDtsProg.ConfiguredCheckerCount(); got != 4 {
			t.Fatalf("ConfiguredCheckerCount = %d, want 4", got)
		}

		wantDiags := baseDtsProg.NoEmitDiagnostics(ctx)
		gotDiags := fullDtsProg.NoEmitDiagnostics(ctx)
		if !slices.Equal(diagSigs(gotDiags), diagSigs(wantDiags)) {
			t.Fatalf("NoEmitDiagnostics mismatch:\ngot:  %v\nwant: %v", diagSigs(gotDiags), diagSigs(wantDiags))
		}
		if len(gotDiags) != 63 {
			t.Fatalf("NoEmitDiagnostics count = %d, want 63 TS4094 diagnostics", len(gotDiags))
		}

		noCheckCounts := make(map[*checker.Checker]int, 4)
		for _, d := range gotDiags {
			if d.Code() != 4094 || d.File() == nil || !fullDtsRaw.SkipTypeChecking(d.File(), false) {
				t.Fatalf("unexpected diagnostic %d on %v", d.Code(), d.File())
			}
			c, release := fullDtsProg.TypeCheckerForFile(ctx, d.File())
			noCheckCounts[c]++
			release()
		}
		noCheckGroups := make([]int, 0, len(noCheckCounts))
		for _, count := range noCheckCounts {
			noCheckGroups = append(noCheckGroups, count)
		}
		slices.Sort(noCheckGroups)
		if !slices.Equal(noCheckGroups, []int{15, 16, 16, 16}) {
			t.Fatalf("ts-nocheck TS4094 checker distribution = %v, want [15 16 16 16]", noCheckGroups)
		}

		allRootCounts := make(map[*checker.Checker]int, 4)
		for _, name := range dtsNames {
			sf := fullDtsProg.GetSourceFile(name)
			c, release := fullDtsProg.TypeCheckerForFile(ctx, sf)
			allRootCounts[c]++
			release()
		}
		allRootGroups := make([]int, 0, len(allRootCounts))
		for _, count := range allRootCounts {
			allRootGroups = append(allRootGroups, count)
		}
		slices.Sort(allRootGroups)
		if !slices.Equal(allRootGroups, []int{16, 16, 16, 16}) {
			t.Fatalf("all-root checker distribution = %v, want [16 16 16 16]", allRootGroups)
		}

		// Thin-root variant: 1 normal root importing 63 transitive // @ts-nocheck
		// files with Declaration: true must scale to 4 checkers and spread all 63
		// declaration-checked files evenly.
		const thinDtsRoot = "/reclaimable-thin-unbound-decl"
		thinEntries := make(map[string]string, 64)
		var imports strings.Builder
		for i := range 63 {
			rel := fmt.Sprintf("dep_%02d.ts", i)
			thinEntries[tspath.ResolvePath(thinDtsRoot, rel)] = "// @ts-nocheck\nexport const leak = (() => { class Hidden { private secret = 1; } return new Hidden(); })();\n"
			fmt.Fprintf(&imports, "import './dep_%02d';\n", i)
		}
		thinEntry := tspath.ResolvePath(thinDtsRoot, "index.ts")
		thinEntries[thinEntry] = imports.String() + "export const ok = 1;\n"

		thinFS := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), thinEntries)
		thinHost := hostfs.CreateCompilerHost(thinDtsRoot, thinFS)
		thinDtsCfg := testParsedCommandLine(dtsOpts, []string{thinEntry}, thinHost)
		thinDtsRaw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
			false,
			thinDtsCfg,
			thinHost,
			false,
			checkerpool.NewFullProgramReclaimableCheckerPoolFactory(1),
		)
		if err != nil {
			t.Fatalf("thin declaration CreateProgram: %v", err)
		}
		thinDtsProg := lintprogram.NewFromCompiler(thinDtsRaw)
		if got := thinDtsProg.ConfiguredCheckerCount(); got != 4 {
			t.Fatalf("thin declaration ConfiguredCheckerCount = %d, want 4", got)
		}
		thinDiags := thinDtsProg.NoEmitDiagnostics(ctx)
		if len(thinDiags) != 63 {
			t.Fatalf("thin declaration NoEmitDiagnostics count = %d, want 63", len(thinDiags))
		}
		thinNoCheckCounts := make(map[*checker.Checker]int, 4)
		for _, d := range thinDiags {
			if d.Code() != 4094 || d.File() == nil {
				t.Fatalf("unexpected thin diagnostic %d on %v", d.Code(), d.File())
			}
			c, release := thinDtsProg.TypeCheckerForFile(ctx, d.File())
			thinNoCheckCounts[c]++
			release()
		}
		thinNoCheckGroups := make([]int, 0, len(thinNoCheckCounts))
		for _, count := range thinNoCheckCounts {
			thinNoCheckGroups = append(thinNoCheckGroups, count)
		}
		slices.Sort(thinNoCheckGroups)
		// index.ts carries 63 import declarations (~6 deps of syntax weight), so
		// LPT balances combined declaration weight by placing fewer deps on
		// index.ts's slot while keeping all 4 checkers active.
		if len(thinNoCheckGroups) != 4 || thinNoCheckGroups[0] < 10 || thinNoCheckGroups[3] > 20 {
			t.Fatalf("thin ts-nocheck TS4094 checker distribution = %v, want all 4 checkers balanced (10..20)", thinNoCheckGroups)
		}
	})

	t.Run("full-program pool balances ordinary declaration checks ahead of checked default libraries", func(t *testing.T) {
		const declLibRoot = "/reclaimable-decl-checked-default-libs"
		const fileCount = 32
		entries := make(map[string]string, fileCount)
		roots := make([]string, fileCount)
		for i := range fileCount {
			name := tspath.ResolvePath(declLibRoot, fmt.Sprintf("mod_%02d.ts", i))
			roots[i] = name
			entries[name] = "export const leak = (() => { class Hidden { private secret = 1; } return new Hidden(); })();\n"
		}

		for _, tc := range []struct {
			name         string
			skipLibCheck bool
		}{
			{name: "skipLibCheck false (checked default libs)", skipLibCheck: false},
			{name: "skipLibCheck true", skipLibCheck: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), entries)
				host := hostfs.CreateCompilerHost(declLibRoot, fsys)
				opts := &core.CompilerOptions{
					Strict:      core.TSTrue,
					Module:      core.ModuleKindESNext,
					Target:      core.ScriptTargetES2022,
					Declaration: core.TSTrue,
				}
				if tc.skipLibCheck {
					opts.SkipLibCheck = core.TSTrue
				}

				baseCfg := testParsedCommandLine(opts, roots, host)
				baseRaw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(false, baseCfg, host, false, nil)
				if err != nil {
					t.Fatalf("baseline CreateProgram: %v", err)
				}
				baseProg := lintprogram.NewFromCompiler(baseRaw)

				fullCfg := testParsedCommandLine(opts, roots, host)
				fullRaw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
					false,
					fullCfg,
					host,
					false,
					checkerpool.NewFullProgramReclaimableCheckerPoolFactory(len(roots)),
				)
				if err != nil {
					t.Fatalf("full-program CreateProgram: %v", err)
				}
				fullProg := lintprogram.NewFromCompiler(fullRaw)
				if got := fullProg.ConfiguredCheckerCount(); got != 2 {
					t.Fatalf("ConfiguredCheckerCount = %d, want 2", got)
				}

				foundDOMLib := false
				for _, sf := range fullRaw.SourceFiles() {
					if strings.HasSuffix(sf.FileName().AsString(), "/lib.dom.d.ts") {
						foundDOMLib = true
						if !tc.skipLibCheck && fullRaw.SkipTypeChecking(sf, false) {
							t.Fatalf("fixture expected %q to be semantically checked when skipLibCheck is false", sf.FileName())
						}
						break
					}
				}
				if !foundDOMLib {
					t.Fatal("fixture expected bundled lib.dom.d.ts in SourceFiles")
				}

				wantDiags := baseProg.NoEmitDiagnostics(ctx)
				gotDiags := fullProg.NoEmitDiagnostics(ctx)
				if !slices.Equal(diagSigs(gotDiags), diagSigs(wantDiags)) {
					t.Fatalf("NoEmitDiagnostics mismatch:\ngot:  %v\nwant: %v", diagSigs(gotDiags), diagSigs(wantDiags))
				}
				if len(gotDiags) != fileCount {
					t.Fatalf("NoEmitDiagnostics count = %d, want %d TS4094 diagnostics", len(gotDiags), fileCount)
				}

				seenFiles := make(map[string]struct{}, fileCount)
				declCounts := make(map[*checker.Checker]int, 2)
				for _, d := range gotDiags {
					if d.Code() != 4094 || d.File() == nil || fullRaw.SkipTypeChecking(d.File(), false) {
						t.Fatalf("unexpected diagnostic %d on %v", d.Code(), d.File())
					}
					seenFiles[d.File().FileName().AsString()] = struct{}{}
					c, release := fullProg.TypeCheckerForFile(ctx, d.File())
					declCounts[c]++
					release()
				}
				if len(seenFiles) != fileCount {
					t.Fatalf("TS4094 diagnostics covered %d distinct files, want %d", len(seenFiles), fileCount)
				}

				groups := make([]int, 0, fullProg.ConfiguredCheckerCount())
				for _, count := range declCounts {
					groups = append(groups, count)
				}
				for len(groups) < fullProg.ConfiguredCheckerCount() {
					groups = append(groups, 0)
				}
				slices.Sort(groups)
				if !slices.Equal(groups, []int{16, 16}) {
					t.Fatalf("declaration pass checker distribution = %v, want [16 16]", groups)
				}
			})
		}
	})

	t.Run("full-program pool isolates semantic weights from ts-nocheck declaration-only files", func(t *testing.T) {
		const semDeclRoot = "/reclaimable-semantic-isolated-from-ts-nocheck-decl"
		const dtsCount = 31
		entries := make(map[string]string, dtsCount+1)
		roots := make([]string, 0, dtsCount+1)
		for i := range dtsCount {
			name := tspath.ResolvePath(semDeclRoot, fmt.Sprintf("d_%02d.d.ts", i))
			roots = append(roots, name)
			entries[name] = fmt.Sprintf("export declare const v: UnknownType%02d;\n", i)
		}
		var generatedSrc strings.Builder
		generatedSrc.WriteString("// @ts-nocheck\n")
		for i := range 64 {
			fmt.Fprintf(&generatedSrc, "export const v%d = %d;\n", i, i)
		}
		generatedPath := tspath.ResolvePath(semDeclRoot, "generated.ts")
		roots = append(roots, generatedPath)
		entries[generatedPath] = generatedSrc.String()

		for _, tc := range []struct {
			name        string
			declaration bool
		}{
			{name: "declaration false", declaration: false},
			{name: "declaration true", declaration: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), entries)
				host := hostfs.CreateCompilerHost(semDeclRoot, fsys)
				opts := &core.CompilerOptions{
					Strict:              core.TSTrue,
					Module:              core.ModuleKindESNext,
					Target:              core.ScriptTargetES2022,
					SkipDefaultLibCheck: core.TSTrue,
				}
				if tc.declaration {
					opts.Declaration = core.TSTrue
				}

				baseCfg := testParsedCommandLine(opts, roots, host)
				baseRaw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(false, baseCfg, host, false, nil)
				if err != nil {
					t.Fatalf("baseline CreateProgram: %v", err)
				}
				baseProg := lintprogram.NewFromCompiler(baseRaw)

				fullCfg := testParsedCommandLine(opts, roots, host)
				fullRaw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
					false,
					fullCfg,
					host,
					false,
					checkerpool.NewFullProgramReclaimableCheckerPoolFactory(len(roots)),
				)
				if err != nil {
					t.Fatalf("full-program CreateProgram: %v", err)
				}
				fullProg := lintprogram.NewFromCompiler(fullRaw)
				if got := fullProg.ConfiguredCheckerCount(); got != 2 {
					t.Fatalf("ConfiguredCheckerCount = %d, want 2", got)
				}

				generatedSF := fullProg.GetSourceFile(generatedPath)
				if generatedSF == nil || !fullRaw.SkipTypeChecking(generatedSF, false) {
					t.Fatalf("fixture expected %q to skip semantic checking", generatedPath)
				}

				wantDiags := baseProg.NoEmitDiagnostics(ctx)
				gotDiags := fullProg.NoEmitDiagnostics(ctx)
				if !slices.Equal(diagSigs(gotDiags), diagSigs(wantDiags)) {
					t.Fatalf("NoEmitDiagnostics mismatch:\ngot:  %v\nwant: %v", diagSigs(gotDiags), diagSigs(wantDiags))
				}
				if len(gotDiags) != dtsCount {
					t.Fatalf("NoEmitDiagnostics count = %d, want %d TS2304 diagnostics", len(gotDiags), dtsCount)
				}

				seenFiles := make(map[string]struct{}, dtsCount)
				for _, d := range gotDiags {
					if d.Code() != diagnostics.Cannot_find_name_0.Code() || d.File() == nil || !d.File().IsDeclarationFile {
						t.Fatalf("unexpected diagnostic %d on %v", d.Code(), d.File())
					}
					seenFiles[d.File().FileName().AsString()] = struct{}{}
				}
				if len(seenFiles) != dtsCount {
					t.Fatalf("TS2304 diagnostics covered %d distinct files, want %d", len(seenFiles), dtsCount)
				}

				semCounts := make(map[*checker.Checker]int, 2)
				checkedInputs := 0
				for _, sf := range fullProg.SourceFiles() {
					if fullRaw.SkipTypeChecking(sf, false) {
						continue
					}
					checkedInputs++
					if !sf.IsDeclarationFile {
						t.Fatalf("unexpected non-declaration semantic input %q", sf.FileName())
					}
					c, release := fullProg.TypeCheckerForFile(ctx, sf)
					semCounts[c]++
					release()
				}
				if checkedInputs != dtsCount {
					t.Fatalf("semantic inputs = %d, want %d", checkedInputs, dtsCount)
				}

				groups := make([]int, 0, fullProg.ConfiguredCheckerCount())
				for _, count := range semCounts {
					groups = append(groups, count)
				}
				for len(groups) < fullProg.ConfiguredCheckerCount() {
					groups = append(groups, 0)
				}
				slices.Sort(groups)
				if !slices.Equal(groups, []int{15, 16}) {
					t.Fatalf("semantic pass checker distribution = %v, want [15 16]", groups)
				}
			})
		}
	})

	t.Run("full-program pool separates bound large declaration file and unbound large implementation file under declaration emit", func(t *testing.T) {
		const mixedLargeRoot = "/reclaimable-bound-dts-and-large-ts"
		for _, tc := range []struct {
			name          string
			declaration   bool
			withErrors    bool
			wantDiagCount int
		}{
			{name: "clean/declaration-true", declaration: true, withErrors: false, wantDiagCount: 0},
			{name: "clean/declaration-false", declaration: false, withErrors: false, wantDiagCount: 0},
			{name: "ts2304/declaration-true", declaration: true, withErrors: true, wantDiagCount: 400},
		} {
			t.Run(tc.name, func(t *testing.T) {
				entries := make(map[string]string, 32)
				roots := make([]string, 0, 32)
				typeName := "number"
				if tc.withErrors {
					typeName = "MissingType"
				}
				var defs, impl strings.Builder
				for i := range 200 {
					fmt.Fprintf(&defs, "export declare const v%d: %s;\n", i, typeName)
					fmt.Fprintf(&impl, "export const v%d: %s = %d;\n", i, typeName, i)
				}
				typesPath := tspath.ResolvePath(mixedLargeRoot, "types.d.ts")
				largePath := tspath.ResolvePath(mixedLargeRoot, "large.ts")
				entries[typesPath] = defs.String()
				entries[largePath] = impl.String()
				roots = append(roots, typesPath, largePath)
				var small00Path string
				for i := range 30 {
					p := tspath.ResolvePath(mixedLargeRoot, fmt.Sprintf("small_%02d.ts", i))
					if i == 0 {
						small00Path = p
					}
					entries[p] = "export const s = 1;\n"
					roots = append(roots, p)
				}
				slices.Sort(roots)

				fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), entries)
				host := hostfs.CreateCompilerHost(mixedLargeRoot, fsys)
				opts := &core.CompilerOptions{
					Strict:              core.TSTrue,
					Target:              core.ScriptTargetES2022,
					Module:              core.ModuleKindESNext,
					SkipDefaultLibCheck: core.TSTrue,
				}
				if tc.declaration {
					opts.Declaration = core.TSTrue
				}

				baseCfg := testParsedCommandLine(opts, roots, host)
				baseRaw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(false, baseCfg, host, false, nil)
				if err != nil {
					t.Fatalf("baseline CreateProgram: %v", err)
				}
				baseProg := lintprogram.NewFromCompiler(baseRaw)

				fullCfg := testParsedCommandLine(opts, roots, host)
				fullRaw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
					false,
					fullCfg,
					host,
					false,
					checkerpool.NewFullProgramReclaimableCheckerPoolFactory(len(roots)),
				)
				if err != nil {
					t.Fatalf("full-program CreateProgram: %v", err)
				}
				fullProg := lintprogram.NewFromCompiler(fullRaw)
				boundTargets := []string{typesPath, small00Path}
				fullProg.ConfigureReclaimableTargets(len(boundTargets), boundTargets)
				if got := fullProg.ConfiguredCheckerCount(); got != 2 {
					t.Fatalf("ConfiguredCheckerCount = %d, want 2", got)
				}

				wantDiags := baseProg.NoEmitDiagnostics(ctx)
				gotDiags := fullProg.NoEmitDiagnostics(ctx)
				if len(gotDiags) != tc.wantDiagCount {
					t.Fatalf("NoEmitDiagnostics count = %d, want %d", len(gotDiags), tc.wantDiagCount)
				}
				if !slices.Equal(diagSigs(gotDiags), diagSigs(wantDiags)) {
					t.Fatalf("NoEmitDiagnostics mismatch:\ngot:  %v\nwant: %v", diagSigs(gotDiags), diagSigs(wantDiags))
				}

				typesSF := fullProg.GetSourceFile(typesPath)
				largeSF := fullProg.GetSourceFile(largePath)
				if typesSF == nil || largeSF == nil {
					t.Fatalf("missing source files types=%v large=%v", typesSF, largeSF)
				}
				typesChecker, releaseTypes := fullProg.TypeCheckerForFile(ctx, typesSF)
				releaseTypes()
				largeChecker, releaseLarge := fullProg.TypeCheckerForFile(ctx, largeSF)
				releaseLarge()
				if typesChecker == largeChecker {
					t.Fatal("types.d.ts and large.ts were assigned to the same checker; want distinct checkers")
				}

				semWeights := make(map[*checker.Checker]int, 2)
				checkedInputs := 0
				for _, sf := range fullProg.SourceFiles() {
					if fullRaw.SkipTypeChecking(sf, false) {
						continue
					}
					checkedInputs++
					c, release := fullProg.TypeCheckerForFile(ctx, sf)
					semWeights[c] += max(1, sf.NodeCount+len(sf.Text())/100)
					release()
				}
				if checkedInputs != 32 {
					t.Fatalf("semantically checked inputs = %d, want 32", checkedInputs)
				}
				weights := make([]int, 0, len(semWeights))
				for _, w := range semWeights {
					weights = append(weights, w)
				}
				slices.Sort(weights)
				t.Logf("semantic weights across checkers = %v", weights)
				if len(weights) != 2 || weights[1]-weights[0] > 32 {
					t.Fatalf("semantic weights across checkers = %v, want balanced split across both checkers", weights)
				}
			})
		}
	})

	t.Run("LPT balances moderately skewed file sizes identically across root orders", func(t *testing.T) {
		const skewRoot = "/reclaimable-skewed-lpt"
		skewEntries := make(map[string]string, 64)
		baseNames := make([]string, 0, 64)
		var mediumSrc strings.Builder
		for j := range 12 {
			fmt.Fprintf(&mediumSrc, "export const value%d = %d;\n", j, j)
		}
		var largeSrc strings.Builder
		for j := range 256 {
			fmt.Fprintf(&largeSrc, "export const value%d = %d;\n", j, j)
		}
		for i := range 64 {
			name := tspath.ResolvePath(skewRoot, fmt.Sprintf("mod_%02d.ts", i))
			src := mediumSrc.String()
			if i == 63 {
				src = largeSrc.String()
			}
			skewEntries[name] = src
			baseNames = append(baseNames, name)
		}
		makeOrder := func(order string) []string {
			roots := slices.Clone(baseNames)
			switch order {
			case "large-last":
				return roots
			case "large-first":
				slices.Reverse(roots)
				return roots
			case "large-middle":
				large := roots[63]
				copy(roots[33:], roots[32:63])
				roots[32] = large
				return roots
			default:
				t.Fatalf("unknown order %q", order)
				return nil
			}
		}

		for _, poolMode := range []string{"full-program", "targeted"} {
			for _, order := range []string{"large-first", "large-middle", "large-last"} {
				t.Run(poolMode+"/"+order, func(t *testing.T) {
					roots := makeOrder(order)
					skewFS := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), skewEntries)
					skewHost := hostfs.CreateCompilerHost(skewRoot, skewFS)
					skewOpts := &core.CompilerOptions{
						Strict:       core.TSTrue,
						Module:       core.ModuleKindESNext,
						Target:       core.ScriptTargetES2022,
						SkipLibCheck: core.TSTrue,
					}
					skewCfg := testParsedCommandLine(skewOpts, roots, skewHost)
					var factory func(*compiler.Program) compiler.CheckerPool
					if poolMode == "full-program" {
						factory = checkerpool.NewFullProgramReclaimableCheckerPoolFactory(len(roots))
					} else {
						factory = checkerpool.NewReclaimableCheckerPoolFactory(len(roots), roots)
					}
					skewRaw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(false, skewCfg, skewHost, false, factory)
					if err != nil {
						t.Fatalf("CreateProgram: %v", err)
					}
					skewProg := lintprogram.NewFromCompiler(skewRaw)
					if poolMode == "full-program" {
						skewProg.ConfigureReclaimableTargets(len(roots), roots)
					}
					if got := skewProg.ConfiguredCheckerCount(); got != 4 {
						t.Fatalf("ConfiguredCheckerCount = %d, want 4", got)
					}
					counts := make(map[*checker.Checker]int, 4)
					for _, name := range roots {
						sf := skewProg.GetSourceFile(name)
						c, release := skewProg.TypeCheckerForFile(ctx, sf)
						counts[c]++
						release()
					}
					groups := make([]int, 0, len(counts))
					for _, count := range counts {
						groups = append(groups, count)
					}
					slices.Sort(groups)
					if !slices.Equal(groups, []int{1, 21, 21, 21}) {
						t.Fatalf("%s %s distribution = %v, want [1 21 21 21]", poolMode, order, groups)
					}
				})
			}
		}
	})

	t.Run("Skew cap right-sizes dominant-file workloads identically across root orders", func(t *testing.T) {
		const skewRoot = "/reclaimable-skew-cap"
		skewEntries := make(map[string]string, 64)
		baseNames := make([]string, 0, 64)
		for i := range 64 {
			name := tspath.ResolvePath(skewRoot, fmt.Sprintf("mod_%02d.ts", i))
			src := "export const value = 1;\n"
			if i == 63 {
				var b strings.Builder
				for j := range 256 {
					fmt.Fprintf(&b, "export const value%d = %d;\n", j, j)
				}
				src = b.String()
			}
			skewEntries[name] = src
			baseNames = append(baseNames, name)
		}
		makeOrder := func(order string) []string {
			roots := slices.Clone(baseNames)
			switch order {
			case "large-last":
				return roots
			case "large-first":
				slices.Reverse(roots)
				return roots
			case "large-middle":
				large := roots[63]
				copy(roots[33:], roots[32:63])
				roots[32] = large
				return roots
			default:
				t.Fatalf("unknown order %q", order)
				return nil
			}
		}

		for _, poolMode := range []string{"full-program", "targeted"} {
			for _, order := range []string{"large-first", "large-middle", "large-last"} {
				t.Run(poolMode+"/"+order, func(t *testing.T) {
					roots := makeOrder(order)
					skewFS := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), skewEntries)
					skewHost := hostfs.CreateCompilerHost(skewRoot, skewFS)
					skewOpts := &core.CompilerOptions{
						Strict:       core.TSTrue,
						Module:       core.ModuleKindESNext,
						Target:       core.ScriptTargetES2022,
						SkipLibCheck: core.TSTrue,
					}
					skewCfg := testParsedCommandLine(skewOpts, roots, skewHost)
					var factory func(*compiler.Program) compiler.CheckerPool
					if poolMode == "full-program" {
						factory = checkerpool.NewFullProgramReclaimableCheckerPoolFactory(len(roots))
					} else {
						factory = checkerpool.NewReclaimableCheckerPoolFactory(len(roots), roots)
					}
					skewRaw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(false, skewCfg, skewHost, false, factory)
					if err != nil {
						t.Fatalf("CreateProgram: %v", err)
					}
					skewProg := lintprogram.NewFromCompiler(skewRaw)
					if poolMode == "full-program" {
						skewProg.ConfigureReclaimableTargets(len(roots), roots)
					}
					// Total weight <= 2 * maxFileWeight, so 2 checkers already achieve the
					// exact theoretical minimum peak load (maxFileWeight) without wasting
					// 2 extra checker heaps.
					if got := skewProg.ConfiguredCheckerCount(); got != 2 {
						t.Fatalf("ConfiguredCheckerCount = %d, want 2", got)
					}
					counts := make(map[*checker.Checker]int, 2)
					for _, name := range roots {
						sf := skewProg.GetSourceFile(name)
						c, release := skewProg.TypeCheckerForFile(ctx, sf)
						counts[c]++
						release()
					}
					groups := make([]int, 0, len(counts))
					for _, count := range counts {
						groups = append(groups, count)
					}
					slices.Sort(groups)
					if !slices.Equal(groups, []int{1, 63}) {
						t.Fatalf("%s %s distribution = %v, want [1 63]", poolMode, order, groups)
					}
				})
			}
		}

		// Explicit compilerOptions.Checkers overrides dominant-file skew capping and
		// still distributes the 63 small files evenly across the remaining 3 checkers.
		four := 4
		roots := makeOrder("large-last")
		skewFS := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), skewEntries)
		skewHost := hostfs.CreateCompilerHost(skewRoot, skewFS)
		explicitCfg := testParsedCommandLine(&core.CompilerOptions{
			Strict:       core.TSTrue,
			Module:       core.ModuleKindESNext,
			Target:       core.ScriptTargetES2022,
			SkipLibCheck: core.TSTrue,
			Checkers:     &four,
		}, roots, skewHost)
		explicitRaw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
			false,
			explicitCfg,
			skewHost,
			false,
			checkerpool.NewReclaimableCheckerPoolFactory(len(roots), roots),
		)
		if err != nil {
			t.Fatalf("CreateProgram(explicit): %v", err)
		}
		explicitProg := lintprogram.NewFromCompiler(explicitRaw)
		if got := explicitProg.ConfiguredCheckerCount(); got != 4 {
			t.Fatalf("explicit ConfiguredCheckerCount = %d, want 4", got)
		}
		counts := make(map[*checker.Checker]int, 4)
		for _, name := range roots {
			sf := explicitProg.GetSourceFile(name)
			c, release := explicitProg.TypeCheckerForFile(ctx, sf)
			counts[c]++
			release()
		}
		groups := make([]int, 0, len(counts))
		for _, count := range counts {
			groups = append(groups, count)
		}
		slices.Sort(groups)
		if !slices.Equal(groups, []int{1, 21, 21, 21}) {
			t.Fatalf("explicit 4-checker skewed distribution = %v, want [1 21 21 21]", groups)
		}
	})
}

func TestReclaimableCheckerPoolLazySlotMaterialization(t *testing.T) {
	previousGOMAXPROCS := runtime.GOMAXPROCS(8)
	t.Cleanup(func() { runtime.GOMAXPROCS(previousGOMAXPROCS) })
	checkerpool.SetCheckerPoolMemoryLimitForTest(t, sysmem.MemoryLimit{Bytes: 16 << 30, Known: true})

	const root = "/reclaimable-lazy-slots"
	const fileCount = 64
	files := make(map[string]string, fileCount)
	names := make([]string, 0, fileCount)
	for i := range fileCount {
		p := tspath.ResolvePath(root, fmt.Sprintf("f_%02d.ts", i))
		names = append(names, p)
		files[p] = fmt.Sprintf("export const v%d: number = %d;\n", i, i)
	}
	fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files)
	host := hostfs.CreateCompilerHost(root, fsys)
	four := 4
	cfg := testParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue, Checkers: &four}, names, host)
	ctx := t.Context()

	t.Run("borrowing one file materializes only one of four slots", func(t *testing.T) {
		raw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
			false, cfg, host, false,
			checkerpool.NewReclaimableCheckerPoolFactory(len(names), names),
		)
		if err != nil {
			t.Fatalf("CreateProgram: %v", err)
		}
		prog := lintprogram.NewFromCompiler(raw)
		if got := prog.ConfiguredCheckerCount(); got != 4 {
			t.Fatalf("ConfiguredCheckerCount = %d, want 4", got)
		}
		if checkerpool.HasInitializedReclaimableCheckersForTest(t, raw) {
			t.Fatal("expected cold pool view to remain uninitialized before first borrow")
		}
		if got := checkerpool.MaterializedReclaimableCheckerCountForTest(t, raw); got != 0 {
			t.Fatalf("cold MaterializedReclaimableCheckerCountForTest = %d, want 0", got)
		}

		// Borrow one file -> only its single shard checker is materialized.
		sf0 := prog.GetSourceFile(names[0])
		c0, rel0 := prog.TypeCheckerForFileExclusive(ctx, sf0)
		rel0()
		if c0 == nil {
			t.Fatal("expected non-nil checker on first borrow")
		}
		if got := checkerpool.MaterializedReclaimableCheckerCountForTest(t, raw); got != 1 {
			t.Fatalf("after 1 file borrow: materialized = %d, want 1", got)
		}
		if got := prog.ConfiguredCheckerCount(); got != 4 {
			t.Fatalf("ConfiguredCheckerCount after 1 borrow = %d, want 4", got)
		}

		// Borrow a file mapped to a distinct shard -> exactly 2 materialized.
		var secondChecker *checker.Checker
		for _, name := range names[1:] {
			sf := prog.GetSourceFile(name)
			c, rel := prog.TypeCheckerForFileExclusive(ctx, sf)
			rel()
			if c != c0 {
				secondChecker = c
				break
			}
		}
		if secondChecker == nil {
			t.Fatal("expected at least one file mapped to a different checker shard")
		}
		if got := checkerpool.MaterializedReclaimableCheckerCountForTest(t, raw); got != 2 {
			t.Fatalf("after 2 distinct shard borrows: materialized = %d, want 2", got)
		}
	})

	t.Run("cold GlobalDiagnostics materializes only one slot and stays zero after reclamation", func(t *testing.T) {
		raw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
			false, cfg, host, false,
			checkerpool.NewReclaimableCheckerPoolFactory(len(names), names),
		)
		if err != nil {
			t.Fatalf("CreateProgram: %v", err)
		}
		prog := lintprogram.NewFromCompiler(raw)
		prog.EnableNativeShardReclamation()

		countTS2318 := func(diags []*ast.Diagnostic) int {
			n := 0
			for _, d := range diags {
				if d != nil && d.Code() == 2318 {
					n++
				}
			}
			return n
		}

		before := prog.CompilerQueries().Diagnostics(ctx, lintprogram.GlobalDiagnostics, nil)
		if got := countTS2318(before); got != 10 {
			t.Fatalf("cold GlobalDiagnostics TS2318 count = %d, want 10", got)
		}
		if got := checkerpool.MaterializedReclaimableCheckerCountForTest(t, raw); got != 1 {
			t.Fatalf("cold GlobalDiagnostics materialized %d checkers, want 1", got)
		}

		// Reclaim slot 0 by finding a file assigned to slot 0 (which is the sole
		// materialized checker) and reclaiming it.
		var slot0SF *ast.SourceFile
		for _, name := range names {
			sf := prog.GetSourceFile(name)
			if prog.ReclaimNativeShardChecker(sf) {
				slot0SF = sf
				break
			}
		}
		if slot0SF == nil {
			t.Fatal("failed to reclaim the lazily materialized slot 0 checker")
		}
		if got := checkerpool.MaterializedReclaimableCheckerCountForTest(t, raw); got != 0 {
			t.Fatalf("after reclaiming sole live slot: materialized = %d, want 0", got)
		}

		// GlobalDiagnostics after reclaiming all materialized slots must return
		// retired globals without instantiating any new checker.
		after := prog.CompilerQueries().Diagnostics(ctx, lintprogram.GlobalDiagnostics, nil)
		if got := countTS2318(after); got != 10 {
			t.Fatalf("post-reclaim GlobalDiagnostics TS2318 count = %d, want 10", got)
		}
		if got := checkerpool.MaterializedReclaimableCheckerCountForTest(t, raw); got != 0 {
			t.Fatalf("post-reclaim GlobalDiagnostics unexpectedly materialized %d checkers, want 0", got)
		}
	})

	t.Run("ShrinkCheckersAfterNative on partially materialized pool retires live globals and stays lazy", func(t *testing.T) {
		raw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
			false, cfg, host, false,
			checkerpool.NewReclaimableCheckerPoolFactory(len(names), names),
		)
		if err != nil {
			t.Fatalf("CreateProgram: %v", err)
		}
		prog := lintprogram.NewFromCompiler(raw)

		// Materialize only shard of names[0].
		sf0 := prog.GetSourceFile(names[0])
		c0, rel0 := prog.TypeCheckerForFileExclusive(ctx, sf0)
		rel0()
		if got := checkerpool.MaterializedReclaimableCheckerCountForTest(t, raw); got != 1 {
			t.Fatalf("materialized before shrink = %d, want 1", got)
		}

		// Pick an anchor mapped to a DIFFERENT shard without materializing it by
		// checking names[1] (which under 4-slot balanced LPT lands on slot 1).
		anchorSF := prog.GetSourceFile(names[1])
		slotsDropped, materializedDropped := prog.ShrinkCheckersAfterNative(anchorSF)
		if slotsDropped != 3 || materializedDropped != 1 {
			t.Fatalf("ShrinkCheckersAfterNative() = (%d, %d), want (3, 1)", slotsDropped, materializedDropped)
		}
		if got := prog.ConfiguredCheckerCount(); got != 1 {
			t.Fatalf("ConfiguredCheckerCount after shrink = %d, want 1", got)
		}
		// Anchor slot (slot 1) was never materialized, while slot 0 was dropped
		// with its globals retired.
		if got := checkerpool.MaterializedReclaimableCheckerCountForTest(t, raw); got != 0 {
			t.Fatalf("materialized after shrinking to cold anchor = %d, want 0", got)
		}
		globs := prog.CompilerQueries().Diagnostics(ctx, lintprogram.GlobalDiagnostics, nil)
		ts2318 := 0
		for _, d := range globs {
			if d != nil && d.Code() == 2318 {
				ts2318++
			}
		}
		if ts2318 != 10 {
			t.Fatalf("post-shrink GlobalDiagnostics TS2318 count = %d, want 10", ts2318)
		}
		if got := checkerpool.MaterializedReclaimableCheckerCountForTest(t, raw); got != 0 {
			t.Fatalf("post-shrink GlobalDiagnostics materialized %d checkers, want 0 (globals already retired)", got)
		}

		// Borrowing on the shrunk pool lazily materializes a fresh single checker.
		cAfter, relAfter := prog.TypeCheckerForFileExclusive(ctx, sf0)
		relAfter()
		if cAfter == nil || cAfter == c0 {
			t.Fatalf("post-shrink borrow returned %p (dropped slot0=%p), want fresh anchor checker", cAfter, c0)
		}
		if got := checkerpool.MaterializedReclaimableCheckerCountForTest(t, raw); got != 1 {
			t.Fatalf("after post-shrink borrow: materialized = %d, want 1", got)
		}
	})

	t.Run("ShrinkCheckersAfterNative on uninitialized pool reports dropped slots and zero materialized", func(t *testing.T) {
		raw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
			false, cfg, host, false,
			checkerpool.NewReclaimableCheckerPoolFactory(len(names), names),
		)
		if err != nil {
			t.Fatalf("CreateProgram: %v", err)
		}
		prog := lintprogram.NewFromCompiler(raw)
		slotsDropped, materializedDropped := prog.ShrinkCheckersAfterNative(prog.GetSourceFile(names[0]))
		if slotsDropped != 3 || materializedDropped != 0 {
			t.Fatalf("uninitialized ShrinkCheckersAfterNative() = (%d, %d), want (3, 0)", slotsDropped, materializedDropped)
		}
		if got := prog.ConfiguredCheckerCount(); got != 1 {
			t.Fatalf("ConfiguredCheckerCount after uninitialized shrink = %d, want 1", got)
		}
	})

	t.Run("CheckerSlotForFile resolves all four slots without materializing checkers", func(t *testing.T) {
		raw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
			false, cfg, host, false,
			checkerpool.NewReclaimableCheckerPoolFactory(len(names), names),
		)
		if err != nil {
			t.Fatalf("CreateProgram: %v", err)
		}
		prog := lintprogram.NewFromCompiler(raw)

		seenSlots := make(map[int]int, 4)
		for _, name := range names {
			sf := prog.GetSourceFile(name)
			slotIdx, ok := prog.CheckerSlotForFile(sf)
			if !ok {
				t.Fatalf("CheckerSlotForFile(%q) ok = false, want true on reclaimable pool", name)
			}
			seenSlots[slotIdx]++
		}
		if len(seenSlots) != 4 {
			t.Fatalf("CheckerSlotForFile covered %d distinct slots (%v), want 4", len(seenSlots), seenSlots)
		}
		if got := checkerpool.MaterializedReclaimableCheckerCountForTest(t, raw); got != 0 {
			t.Fatalf("CheckerSlotForFile materialized %d checkers, want 0", got)
		}

		// Default compiler pools and source-only Programs report ok == false.
		defaultRaw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(false, cfg, host, false, nil)
		if err != nil {
			t.Fatalf("default CreateProgram: %v", err)
		}
		defaultProg := lintprogram.NewFromCompiler(defaultRaw)
		if _, ok := defaultProg.CheckerSlotForFile(defaultProg.GetSourceFile(names[0])); ok {
			t.Fatal("default compiler pool unexpectedly reported CheckerSlotForFile ok == true")
		}
		sourceOnly := lintprogram.NewSourceOnlyFromCompiler(raw)
		if _, ok := sourceOnly.CheckerSlotForFile(sourceOnly.GetSourceFile(names[0])); ok {
			t.Fatal("source-only Program unexpectedly reported CheckerSlotForFile ok == true")
		}
	})
}

func TestFullProgramSkewCapSkipsWhenDefaultLibsChecked(t *testing.T) {
	previousGOMAXPROCS := runtime.GOMAXPROCS(8)
	t.Cleanup(func() { runtime.GOMAXPROCS(previousGOMAXPROCS) })
	checkerpool.SetCheckerPoolMemoryLimitForTest(t, sysmem.MemoryLimit{Bytes: 16 << 30, Known: true})

	const root = "/full-program-skew-checked-default-libs"
	entries := make(map[string]string, 64)
	roots := make([]string, 0, 64)
	var giant strings.Builder
	for j := range 2000 {
		fmt.Fprintf(&giant, "export const g%d: number = %d;\n", j, j)
	}
	for i := range 64 {
		p := tspath.ResolvePath(root, fmt.Sprintf("f_%02d.ts", i))
		if i == 0 {
			entries[p] = giant.String()
		} else {
			entries[p] = "export const s = 1;\n"
		}
		roots = append(roots, p)
	}

	fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), entries)
	host := hostfs.CreateCompilerHost(root, fsys)

	// With skipLibCheck=false and skipDefaultLibCheck=false, bundled ES libs
	// participate in semantic checking alongside the source files, so full-program
	// skew capping must NOT under-cap to 1 checker based solely on skewed sources.
	checkedLibCfg := testParsedCommandLine(&core.CompilerOptions{
		Strict: core.TSTrue,
		Module: core.ModuleKindESNext,
		Lib:    []string{"lib.es2022.d.ts"},
	}, roots, host)
	checkedLibRaw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
		false,
		checkedLibCfg,
		host,
		false,
		checkerpool.NewFullProgramReclaimableCheckerPoolFactory(len(roots)),
	)
	if err != nil {
		t.Fatalf("CreateProgram(checked libs): %v", err)
	}
	checkedLibProg := lintprogram.NewFromCompiler(checkedLibRaw)
	if got := checkedLibProg.ConfiguredCheckerCount(); got != 4 {
		t.Fatalf("checked default libs ConfiguredCheckerCount = %d, want 4 (must not under-cap to 1)", got)
	}

	// With skipLibCheck=true, default libs are skipped and the single giant source
	// file accounts for >95% of checked syntax weight, so skew cap right-sizes to 1.
	skippedLibCfg := testParsedCommandLine(&core.CompilerOptions{
		Strict:       core.TSTrue,
		Module:       core.ModuleKindESNext,
		Lib:          []string{"lib.es2022.d.ts"},
		SkipLibCheck: core.TSTrue,
	}, roots, host)
	skippedLibRaw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
		false,
		skippedLibCfg,
		host,
		false,
		checkerpool.NewFullProgramReclaimableCheckerPoolFactory(len(roots)),
	)
	if err != nil {
		t.Fatalf("CreateProgram(skipLibCheck): %v", err)
	}
	skippedLibProg := lintprogram.NewFromCompiler(skippedLibRaw)
	if got := skippedLibProg.ConfiguredCheckerCount(); got != 1 {
		t.Fatalf("skipLibCheck ultra-skew ConfiguredCheckerCount = %d, want 1", got)
	}
}

func TestReclaimableCheckerPoolFENNELLocalityParity(t *testing.T) {
	previousGOMAXPROCS := runtime.GOMAXPROCS(8)
	t.Cleanup(func() { runtime.GOMAXPROCS(previousGOMAXPROCS) })
	checkerpool.SetCheckerPoolMemoryLimitForTest(t, sysmem.MemoryLimit{Bytes: 16 << 30, Known: true})

	const root = "/reclaimable-fennel-locality-e2e"
	const clusters = 4
	const perCluster = 16
	entries := make(map[string]string, clusters*perCluster)
	roots := make([]string, 0, clusters*perCluster)
	clusterPaths := make([][]string, clusters)
	for cl := range clusters {
		var barrel strings.Builder
		for i := range perCluster - 1 {
			p := tspath.ResolvePath(root, fmt.Sprintf("feat_%d/file_%02d.ts", cl, i))
			var body strings.Builder
			for prev := max(0, i-2); prev < i; prev++ {
				fmt.Fprintf(&body, "import { fn_%d_%02d } from './file_%02d';\n", cl, prev, prev)
			}
			for line := range 6 + (perCluster - i) {
				fmt.Fprintf(&body, "export const c%d_%02d_%d = %d;\n", cl, i, line, line)
			}
			// Inject one type error per cluster to verify diagnostic parity.
			if i == perCluster-2 {
				fmt.Fprintf(&body, "export const err_%d: string = %d;\n", cl, cl)
			}
			fmt.Fprintf(&body, "export function fn_%d_%02d(x: number): number { return x + %d", cl, i, i)
			for prev := max(0, i-2); prev < i; prev++ {
				fmt.Fprintf(&body, " + fn_%d_%02d(x)", cl, prev)
			}
			body.WriteString("; }\n")
			entries[p] = body.String()
			roots = append(roots, p)
			clusterPaths[cl] = append(clusterPaths[cl], p)
			fmt.Fprintf(&barrel, "export { fn_%d_%02d } from './file_%02d';\n", cl, i, i)
		}
		bp := tspath.ResolvePath(root, fmt.Sprintf("feat_%d/index.ts", cl))
		entries[bp] = barrel.String()
		roots = append(roots, bp)
		clusterPaths[cl] = append(clusterPaths[cl], bp)
	}

	fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), entries)
	host := hostfs.CreateCompilerHost(root, fsys)
	opts := &core.CompilerOptions{
		Strict:       core.TSTrue,
		Module:       core.ModuleKindESNext,
		Target:       core.ScriptTargetES2022,
		Declaration:  core.TSTrue,
		SkipLibCheck: core.TSTrue,
	}
	ctx := t.Context()

	baseCfg := testParsedCommandLine(opts, roots, host)
	baseRaw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(false, baseCfg, host, false, nil)
	if err != nil {
		t.Fatalf("baseline CreateProgram: %v", err)
	}
	baseProg := lintprogram.NewFromCompiler(baseRaw)
	wantDiags := baseProg.NoEmitDiagnostics(ctx)
	if len(wantDiags) != clusters {
		t.Fatalf("baseline NoEmitDiagnostics = %d, want %d", len(wantDiags), clusters)
	}

	for _, mode := range []string{"targeted", "full-program"} {
		t.Run(mode, func(t *testing.T) {
			cfg := testParsedCommandLine(opts, roots, host)
			var factory func(*compiler.Program) compiler.CheckerPool
			if mode == "full-program" {
				factory = checkerpool.NewFullProgramReclaimableCheckerPoolFactory(len(roots))
			} else {
				factory = checkerpool.NewReclaimableCheckerPoolFactory(len(roots), roots)
			}
			raw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(false, cfg, host, false, factory)
			if err != nil {
				t.Fatalf("CreateProgram(%s): %v", mode, err)
			}
			prog := lintprogram.NewFromCompiler(raw)
			if got := prog.ConfiguredCheckerCount(); got != 4 {
				t.Fatalf("ConfiguredCheckerCount = %d, want 4", got)
			}

			gotDiags := prog.NoEmitDiagnostics(ctx)
			if len(gotDiags) != len(wantDiags) {
				t.Fatalf("NoEmitDiagnostics count = %d, want %d", len(gotDiags), len(wantDiags))
			}

			// Verify all 4 checkers are active and each cluster stays predominantly
			// on a single checker (high locality + balanced load).
			byChecker := make(map[*checker.Checker]int, 4)
			sameClusterHits := 0
			totalFiles := 0
			for cl := range clusters {
				clCounts := make(map[*checker.Checker]int, 4)
				for _, p := range clusterPaths[cl] {
					sf := prog.GetSourceFile(p)
					c, rel := prog.TypeCheckerForFileExclusive(ctx, sf)
					rel()
					byChecker[c]++
					clCounts[c]++
					totalFiles++
				}
				maxInCluster := 0
				for _, cnt := range clCounts {
					if cnt > maxInCluster {
						maxInCluster = cnt
					}
				}
				sameClusterHits += maxInCluster
			}
			if len(byChecker) != 4 {
				t.Fatalf("expected 4 active checkers, got %d", len(byChecker))
			}
			if sameClusterHits*100 < totalFiles*90 {
				t.Fatalf("FENNEL cluster cohesion = %d/%d (%.1f%%), want >= 90%%",
					sameClusterHits, totalFiles, float64(sameClusterHits)*100/float64(totalFiles))
			}
		})
	}
}

type countingExternalGlobalPool struct {
	program *compiler.Program
	once    sync.Once
	checker *checker.Checker
	mu      sync.Mutex
	calls   *atomic.Int32
	extra   []*ast.Diagnostic
}

func (p *countingExternalGlobalPool) GetChecker(_ context.Context, _ *ast.SourceFile) (*checker.Checker, func()) {
	p.calls.Add(1)
	p.once.Do(func() {
		p.checker, _ = checker.NewChecker(p.program, nil)
	})
	p.mu.Lock()
	return p.checker, sync.OnceFunc(func() { p.mu.Unlock() })
}

func (p *countingExternalGlobalPool) GetGlobalDiagnostics() []*ast.Diagnostic {
	return slices.Clone(p.extra)
}

func TestReclaimableCheckerPoolNativeShardReclamationAndConcurrentRecovery(t *testing.T) {
	const root = "/native-shard-reclamation"
	files := make(map[string]string, 64)
	names := make([]string, 0, 64)
	for i := range 64 {
		p := tspath.ResolvePath(root, fmt.Sprintf("m_%02d.ts", i))
		names = append(names, p)
		files[p] = fmt.Sprintf("export const v%d: number = %d;\n", i, i)
	}
	fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files)
	host := hostfs.CreateCompilerHost(root, fsys)
	four := 4
	cfg := testParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue, Checkers: &four}, names, host)

	// allowShrink=false keeps ReclaimNativeShardChecker a strict no-op.
	noShrinkRaw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
		false, cfg, host, false,
		checkerpool.NewRightSizedCheckerPoolFactory(len(names), names, false),
	)
	if err != nil {
		t.Fatalf("CreateProgram(allowShrink=false): %v", err)
	}
	noShrinkProg := lintprogram.NewFromCompiler(noShrinkRaw)
	noShrinkProg.EnableNativeShardReclamation()
	ctx := t.Context()
	sf0 := noShrinkProg.GetSourceFile(names[0])
	cBefore, releaseBefore := noShrinkProg.TypeCheckerForFileExclusive(ctx, sf0)
	releaseBefore()
	noShrinkProg.ReclaimNativeShardChecker(sf0)
	cAfter, releaseAfter := noShrinkProg.TypeCheckerForFileExclusive(ctx, sf0)
	releaseAfter()
	if cAfter != cBefore {
		t.Fatal("allowShrink=false pool reclaimed checker despite shrinking disabled")
	}

	// allowShrink=true with EnableNativeShardReclamation reclaims only the
	// finished shard's checker while sibling shards remain live, and any
	// subsequent borrow transparently recreates a checker under -race.
	shrinkRaw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
		false, cfg, host, false,
		checkerpool.NewReclaimableCheckerPoolFactory(len(names), names),
	)
	if err != nil {
		t.Fatalf("CreateProgram(allowShrink=true): %v", err)
	}
	shrinkProg := lintprogram.NewFromCompiler(shrinkRaw)
	shrinkProg.EnableNativeShardReclamation()

	byChecker := make(map[*checker.Checker]*ast.SourceFile, 4)
	for _, name := range names {
		sf := shrinkProg.GetSourceFile(name)
		c, rel := shrinkProg.TypeCheckerForFileExclusive(ctx, sf)
		if _, exists := byChecker[c]; !exists {
			byChecker[c] = sf
		}
		rel()
		if len(byChecker) == 4 {
			break
		}
	}
	if len(byChecker) != 4 {
		t.Fatalf("expected 4 distinct checker shards, got %d", len(byChecker))
	}

	var firstSF *ast.SourceFile
	var firstWeak weak.Pointer[checker.Checker]
	siblingWeakRefs := make([]weak.Pointer[checker.Checker], 0, 3)
	for c, sf := range byChecker {
		if firstSF == nil {
			firstSF = sf
			firstWeak = weak.Make(c)
		} else {
			siblingWeakRefs = append(siblingWeakRefs, weak.Make(c))
		}
	}
	clear(byChecker)

	shrinkProg.ReclaimNativeShardChecker(firstSF)
	deadline := time.Now().Add(5 * time.Second)
	for firstWeak.Value() != nil {
		if time.Now().After(deadline) {
			t.Fatal("reclaimed shard checker remained reachable after ReclaimNativeShardChecker + GC")
		}
		runtime.GC()
		runtime.Gosched()
	}
	for i, wp := range siblingWeakRefs {
		if wp.Value() == nil {
			t.Fatalf("sibling shard %d checker was unexpectedly reclaimed", i)
		}
	}

	// Concurrent borrow + reclaim + global diagnostics under -race must stay safe.
	sources := shrinkProg.SourceFiles()
	var wg sync.WaitGroup
	for w := range 4 {
		wg.Go(func() {
			for iter := range 16 {
				sf := sources[(w*5+iter)%len(sources)]
				c, rel := shrinkProg.TypeCheckerForFileExclusive(ctx, sf)
				if c == nil {
					t.Errorf("GetChecker returned nil after reclamation")
					rel()
					return
				}
				if len(sf.Statements.Nodes) > 0 {
					_ = c.GetTypeAtLocation(sf.Statements.Nodes[0])
				}
				rel()
				if iter%4 == 0 {
					shrinkProg.ReclaimNativeShardChecker(sf)
				}
				_ = shrinkProg.CompilerQueries().Diagnostics(ctx, lintprogram.GlobalDiagnostics, nil)
			}
		})
	}
	wg.Wait()
}

func TestGlobalDiagnosticsPreservedAcrossNativeShardReclamation(t *testing.T) {
	const root = "/reclaim-global-diags"
	const fileCount = 64
	files := make(map[string]string, fileCount)
	names := make([]string, 0, fileCount)
	for i := range fileCount {
		p := tspath.ResolvePath(root, fmt.Sprintf("f_%02d.ts", i))
		files[p] = fmt.Sprintf("export const v%d = %d;\n", i, i)
		names = append(names, p)
	}
	fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files)
	host := hostfs.CreateCompilerHost(root, fsys)
	four := 4
	cfg := testParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue, Checkers: &four}, names, host)
	ctx := t.Context()

	raw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
		false, cfg, host, false,
		checkerpool.NewReclaimableCheckerPoolFactory(len(names), names),
	)
	if err != nil {
		t.Fatalf("CreateProgramFromParsedConfigLenientWithCheckerPool: %v", err)
	}
	prog := lintprogram.NewFromCompiler(raw)
	prog.EnableNativeShardReclamation()

	countTS2318 := func(diags []*ast.Diagnostic) int {
		count := 0
		for _, d := range diags {
			if d != nil && d.Code() == 2318 {
				count++
			}
		}
		return count
	}

	before := prog.CompilerQueries().Diagnostics(ctx, lintprogram.GlobalDiagnostics, nil)
	if got := countTS2318(before); got != 10 {
		t.Fatalf("before lint TS2318 count = %d, want 10 (total=%d)", got, len(before))
	}

	byChecker := make(map[*checker.Checker]*ast.SourceFile, 4)
	for _, name := range names {
		sf := prog.GetSourceFile(name)
		c, rel := prog.TypeCheckerForFileExclusive(ctx, sf)
		if _, exists := byChecker[c]; !exists {
			byChecker[c] = sf
		}
		rel()
		if len(byChecker) == 4 {
			break
		}
	}
	if len(byChecker) != 4 {
		t.Fatalf("expected 4 distinct checker shards, got %d", len(byChecker))
	}

	shardFiles := make([]*ast.SourceFile, 0, len(byChecker))
	weakRefs := make([]weak.Pointer[checker.Checker], 0, len(byChecker))
	for c, sf := range byChecker {
		shardFiles = append(shardFiles, sf)
		weakRefs = append(weakRefs, weak.Make(c))
	}
	clear(byChecker)

	for _, sf := range shardFiles {
		prog.ReclaimNativeShardChecker(sf)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		alive := 0
		for _, wp := range weakRefs {
			if wp.Value() != nil {
				alive++
			}
		}
		if alive == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d reclaimed shard checkers remained reachable after GC", alive)
		}
		runtime.GC()
		runtime.Gosched()
	}

	afterReclaim := prog.CompilerQueries().Diagnostics(ctx, lintprogram.GlobalDiagnostics, nil)
	if got := countTS2318(afterReclaim); got != 10 {
		t.Fatalf("immediately after native shard reclamation TS2318 count = %d, want 10 (total=%d)", got, len(afterReclaim))
	}

	// Another checker checkout on a reclaimed slot must still return all 10 TS2318 diagnostics.
	c, rel := prog.TypeCheckerForFileExclusive(ctx, shardFiles[0])
	if c == nil {
		rel()
		t.Fatal("expected non-nil checker on post-reclamation checkout")
	}
	rel()

	afterCheckout := prog.CompilerQueries().Diagnostics(ctx, lintprogram.GlobalDiagnostics, nil)
	if got := countTS2318(afterCheckout); got != 10 {
		t.Fatalf("after post-reclamation checkout TS2318 count = %d, want 10 (total=%d)", got, len(afterCheckout))
	}
}

func TestEstimatedCheckerMemoryBytesMemoization(t *testing.T) {
	t.Parallel()

	const root = "/estimated-checker-memory-memoization"
	files := make(map[string]string, 16)
	names := make([]string, 0, 16)
	for i := range 16 {
		p := tspath.ResolvePath(root, fmt.Sprintf("f_%02d.ts", i))
		names = append(names, p)
		files[p] = fmt.Sprintf("export const v%d: number = %d;\n", i, i)
	}
	fsys := hostfs.NewOverlayVFS(bundled.WrapFS(osvfs.FS()), files)
	host := hostfs.CreateCompilerHost(root, fsys)
	four := 4
	cfg := testParsedCommandLine(&core.CompilerOptions{NoLib: core.TSTrue, Checkers: &four}, names, host)

	raw, err := projectfs.CreateProgramFromParsedConfigLenientWithCheckerPool(
		false, cfg, host, false,
		checkerpool.NewReclaimableCheckerPoolFactory(len(names), names),
	)
	if err != nil {
		t.Fatalf("CreateProgram: %v", err)
	}
	prog := lintprogram.NewFromCompiler(raw)
	perFirst, countFirst := lintprogram.EstimatedCheckerMemoryBytes(prog)
	perSecond, countSecond := lintprogram.EstimatedCheckerMemoryBytes(prog)
	if perFirst == 0 || perFirst != perSecond || countFirst != countSecond || countFirst != 4 {
		t.Fatalf("EstimatedCheckerMemoryBytes = (%d,%d) vs (%d,%d), want identical non-zero with 4 checkers", perFirst, countFirst, perSecond, countSecond)
	}
	if checkerpool.HasInitializedReclaimableCheckersForTest(t, raw) {
		t.Fatal("EstimatedCheckerMemoryBytes unexpectedly initialized reclaimable checker pool")
	}
}
