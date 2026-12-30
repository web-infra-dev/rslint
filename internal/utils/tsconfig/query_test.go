package tsconfig

import (
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"unsafe"

	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/iovfs"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

type dirScanCountingFS struct {
	vfs.FS
	dirScans atomic.Int64
	reads    atomic.Int64
}

func (f *dirScanCountingFS) GetAccessibleEntries(path tspath.RootedDirectoryPath) vfs.Entries {
	f.dirScans.Add(1)
	return f.FS.GetAccessibleEntries(path)
}

func (f *dirScanCountingFS) ReadFile(path tspath.RootedFilePath) (string, bool) {
	f.reads.Add(1)
	return f.FS.ReadFile(path)
}

func configProgram(t testing.TB, files map[string]string, fileName string) *program.Program {
	t.Helper()
	fs := hostfs.NewOverlayVFS(iovfs.From(fstest.MapFS{}, tspath.CaseSensitive), files)
	p, err := program.NewFromRoots(program.RootOptions{Host: hostfs.CreateCompilerHost(tspath.GetDirectoryPath(fileName), fs), CompilerOptions: &core.CompilerOptions{NoLib: core.TSTrue}})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestNearestCompilerOptionsGeneration(t *testing.T) {
	files := map[string]string{
		"/nearest-config/input.ts":      "import 'pkg';",
		"/nearest-config/base.json":     `{"compilerOptions":{"allowImportingTsExtensions":true,"paths":{"alias/*":["src/*"]}}}`,
		"/nearest-config/tsconfig.json": `{"extends":"./base.json","files":["input.ts"]}`,
	}
	p := configProgram(t, files, "/nearest-config/input.ts")
	options := FindNearest(p, "/nearest-config/deep/input.ts")
	if options == nil || options.AllowImportingTsExtensions != core.TSTrue || options.Paths == nil || options.Paths.Size() != 1 {
		t.Fatalf("inherited options were not parsed: %#v", options)
	}
	if FindNearest(p, "/nearest-config/deep/input.ts") != options {
		t.Error("nearest config was not cached")
	}
	files["/nearest-config/tsconfig.json"] = `{"compilerOptions":{"allowImportingTsExtensions":false},"files":["input.ts"]}`
	updated := configProgram(t, files, "/nearest-config/input.ts")
	if got := FindNearest(updated, "/nearest-config/deep/input.ts"); got == nil || got.AllowImportingTsExtensions != core.TSFalse {
		t.Fatalf("config leaked between generations: %#v", got)
	}
	if FindNearest(nil, "/input.ts") != nil {
		t.Fatal("invalid Program returned options")
	}
}

func TestExplicitAndNearestConfig(t *testing.T) {
	p := configProgram(t, map[string]string{
		"/config-query/tsconfig.json":        `{"compilerOptions":{"jsx":"react"}}`,
		"/config-query/base.json":            `{"compilerOptions":{"jsx":"preserve"}}`,
		"/config-query/nested/tsconfig.json": `{"extends":"../base.json"}`,
	}, "/config-query/input.ts")
	nearest := FindNearest(p, "/config-query/nested/input.ts")
	if nearest == nil || nearest.Jsx != core.JsxEmitPreserve {
		t.Fatal("nearest config did not honor extends")
	}
	if FindNearest(p, "nested/input.ts") != nearest {
		t.Fatal("relative source filename did not resolve from the Program directory")
	}
	if Read(p, "nested/tsconfig.json") != nearest {
		t.Fatal("explicit and nearest queries did not share parsing")
	}
	if root := Read(p, "tsconfig.json"); root == nil || root.Jsx != core.JsxEmitReact {
		t.Fatal("explicit query used the wrong config")
	}
	if Read(nil, "/tsconfig.json") != nil {
		t.Fatal("invalid Program returned a config")
	}
}

func TestReadSkipsDirectoryScanAndPreservesOptions(t *testing.T) {
	t.Parallel()

	files := map[string]string{
		"/repo/node_modules/@acme/tsconfig/package.json":  `{"name":"@acme/tsconfig"}`,
		"/repo/node_modules/@acme/tsconfig/tsconfig.json": `{"compilerOptions":{"strict":true,"moduleResolution":"bundler"}}`,
		"/repo/base.json": `{"compilerOptions":{"baseUrl":".","paths":{"@base/*":["shared/*"]}}}`,
		"/repo/tsconfig.json": `{
			"extends": ["@acme/tsconfig/tsconfig.json", "./base.json"],
			"compilerOptions": {
				"jsx": "react-jsx",
				"outDir": "${configDir}/dist",
				"paths": {"@app/*": ["${configDir}/src/*"]}
			}
		}`,
		"/repo/include-only/tsconfig.json": `{
			"include": ["src/**/*", "extra/**/*"],
			"compilerOptions": {"allowJs": true}
		}`,
		"/repo/malformed/tsconfig.json": `{"compilerOptions":{"jsx":"preserve",`,
		"/repo/src/a.ts":                "export const a = 1;\n",
		"/repo/src/nested/b.ts":         "export const b = 2;\n",
		"/repo/include-only/src/c.ts":   "export const c = 3;\n",
		"/repo/include-only/extra/d.ts": "export const d = 4;\n",
	}
	base := hostfs.NewOverlayVFS(iovfs.From(fstest.MapFS{}, tspath.CaseSensitive), files)
	counting := &dirScanCountingFS{FS: base}
	p, err := program.NewFromRoots(program.RootOptions{
		Host:            hostfs.CreateCompilerHost("/repo", counting),
		CompilerOptions: &core.CompilerOptions{NoLib: core.TSTrue},
		SingleThreaded:  true,
	})
	if err != nil {
		t.Fatal(err)
	}
	counting.dirScans.Store(0)

	opts := Read(p, "/repo/tsconfig.json")
	if opts == nil {
		t.Fatal("Read(/repo/tsconfig.json) returned nil")
	}
	if opts.Strict != core.TSTrue {
		t.Fatalf("Strict = %v, want TSTrue (from package extends)", opts.Strict)
	}
	if opts.ModuleResolution != core.ModuleResolutionKindBundler {
		t.Fatalf("ModuleResolution = %v, want Bundler (from package extends)", opts.ModuleResolution)
	}
	if opts.BaseUrl != "/repo" { //nolint:staticcheck // Verify baseUrl parsing compatibility.
		t.Fatalf("BaseUrl = %q, want /repo (from relative extends)", opts.BaseUrl) //nolint:staticcheck // Verify baseUrl parsing compatibility.
	}
	if opts.Jsx != core.JsxEmitReactJSX {
		t.Fatalf("Jsx = %v, want ReactJSX", opts.Jsx)
	}
	if opts.OutDir != "/repo/dist" {
		t.Fatalf("OutDir = %q, want /repo/dist (${configDir} substitution)", opts.OutDir)
	}
	if opts.Paths == nil || opts.Paths.Size() != 1 {
		t.Fatalf("Paths = %#v, want @app/* entry", opts.Paths)
	}
	if got := opts.Paths.GetOrZero("@app/*"); len(got) != 1 || got[0] != "/repo/src/*" {
		t.Fatalf("Paths[@app/*] = %#v, want [/repo/src/*]", got)
	}

	incOpts := FindNearest(p, "/repo/include-only/src/c.ts")
	if incOpts == nil || incOpts.AllowJs != core.TSTrue {
		t.Fatalf("include-only FindNearest = %#v, want AllowJs=true", incOpts)
	}

	if missing := Read(p, "/repo/does-not-exist/tsconfig.json"); missing != nil {
		t.Fatalf("missing tsconfig = %#v, want nil", missing)
	}
	if malformed := Read(p, "/repo/malformed/tsconfig.json"); malformed == nil || malformed.Jsx != core.JsxEmitPreserve {
		t.Fatalf("malformed tsconfig = %#v, want partial options with Jsx=preserve", malformed)
	}

	if scans := counting.dirScans.Load(); scans != 0 {
		t.Fatalf("tsconfig.Read/FindNearest triggered %d GetAccessibleEntries directory scans, want 0", scans)
	}
}

func TestTsconfigCachedByFSAcrossSiblingProgramsAndRootUniverse(t *testing.T) {
	t.Parallel()

	files := map[string]string{
		"/mono/tsconfig.base.json":       `{"compilerOptions":{"paths":{"@shared/*":["shared/*"]}}}`,
		"/mono/tsconfig.json":            `{"extends":"./tsconfig.base.json","compilerOptions":{"jsx":"react"}}`,
		"/mono/packages/a/tsconfig.json": `{"compilerOptions":{"noLib":true,"strict":true},"files":["a.ts"]}`,
		"/mono/packages/a/a.ts":          "export const a = 1;\n",
		"/mono/packages/b/tsconfig.json": `{"compilerOptions":{"noLib":true,"strict":false},"files":["b.ts"]}`,
		"/mono/packages/b/b.ts":          "export const b = 2;\n",
	}
	base := hostfs.NewOverlayVFS(iovfs.From(fstest.MapFS{}, tspath.CaseSensitive), files)
	counting := &dirScanCountingFS{FS: base}

	rawA, err := hostfs.CreateProgramLenient(true, counting, "/mono/packages/a", "tsconfig.json", hostfs.CreateCompilerHost("/mono/packages/a", counting))
	if err != nil {
		t.Fatalf("rawA: %v", err)
	}
	rawB, err := hostfs.CreateProgramLenient(true, counting, "/mono/packages/b", "tsconfig.json", hostfs.CreateCompilerHost("/mono/packages/b", counting))
	if err != nil {
		t.Fatalf("rawB: %v", err)
	}

	otherFiles := map[string]string{
		"/mono/tsconfig.json":            `{"compilerOptions":{"jsx":"preserve"}}`,
		"/mono/packages/c/tsconfig.json": `{"compilerOptions":{"noLib":true},"files":["c.ts"]}`,
		"/mono/packages/c/c.ts":          "export const c = 3;\n",
	}
	otherFS := hostfs.NewOverlayVFS(iovfs.From(fstest.MapFS{}, tspath.CaseSensitive), otherFiles)
	rawOther, err := hostfs.CreateProgramLenient(true, otherFS, "/mono/packages/c", "tsconfig.json", hostfs.CreateCompilerHost("/mono/packages/c", otherFS))
	if err != nil {
		t.Fatalf("rawOther: %v", err)
	}

	programs := program.NewOwnedFromProjectPlan([]*compiler.Program{rawA, rawB, rawOther}, new(byte))
	progA, progB, progOther := programs[0], programs[1], programs[2]
	counting.reads.Store(0)
	counting.dirScans.Store(0)

	var tA, tB program.ExternalReadTracker
	optsA := Read(progA.WithExternalReadTracker(&tA), "/mono/tsconfig.json")
	if optsA == nil || optsA.Jsx != core.JsxEmitReact || !tA.ObservedExternalFS() || tA.ObservedProgram() {
		t.Fatalf("progA Read = %#v ext=%v prog=%v", optsA, tA.ObservedExternalFS(), tA.ObservedProgram())
	}
	readsAfterFirst := counting.reads.Load()
	if readsAfterFirst != 2 {
		t.Fatalf("reads after first Read (tsconfig + base) = %d, want 2", readsAfterFirst)
	}

	// Sibling program with different CurrentDirectory and compiler options reuses
	// the exact cached *CompilerOptions without rereading or directory scanning.
	optsB := Read(progB.WithExternalReadTracker(&tB), "../../tsconfig.json")
	if optsB != optsA {
		t.Fatal("sibling program did not share CachedByFS tsconfig.Read entry")
	}
	if !tB.ObservedExternalFS() || tB.ObservedProgram() {
		t.Fatalf("progB cache hit tracker: ext=%v prog=%v", tB.ObservedExternalFS(), tB.ObservedProgram())
	}
	if got := counting.reads.Load(); got != readsAfterFirst {
		t.Fatalf("sibling Read performed extra file reads: %d, want %d", got, readsAfterFirst)
	}

	// Distinct VFS program must not share cached tsconfig options.
	if optsOther := Read(progOther, "/mono/tsconfig.json"); optsOther == nil || optsOther == optsA || optsOther.Jsx != core.JsxEmitPreserve {
		t.Fatalf("distinct VFS program observed leaked tsconfig: %#v", optsOther)
	}

	// Concurrent FindNearest/Read across sibling programs stays race-free and
	// never performs directory scans.
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if got := FindNearest(progA, "/mono/sub/file.ts"); got != optsA {
				t.Errorf("concurrent progA FindNearest != optsA")
			}
			if got := FindNearest(progB, "/mono/sub/file.ts"); got != optsA {
				t.Errorf("concurrent progB FindNearest != optsA")
			}
		})
	}
	wg.Wait()
	if got := counting.reads.Load(); got != readsAfterFirst {
		t.Fatalf("concurrent FindNearest performed extra file reads: %d, want %d", got, readsAfterFirst)
	}
	if scans := counting.dirScans.Load(); scans != 0 {
		t.Fatalf("sibling tsconfig queries performed %d directory scans, want 0", scans)
	}

	// Streamed RootUniverse batches also share tsconfig.Read and FindNearest.
	universeFS := &dirScanCountingFS{FS: hostfs.NewOverlayVFS(iovfs.From(fstest.MapFS{}, tspath.CaseSensitive), files)}
	universe, err := program.NewRootUniverse(program.RootUniverseOptions{
		RootFileNames:    []string{"/mono/packages/a/a.ts", "/mono/packages/b/b.ts"},
		Host:             hostfs.CreateCompilerHost("/mono", universeFS),
		CurrentDirectory: "/mono",
		CompilerOptions:  program.SourceOnlyCompilerOptions(),
		SingleThreaded:   true,
	})
	if err != nil {
		t.Fatalf("NewRootUniverse: %v", err)
	}
	batch1, err := program.NewFromRoots(program.RootOptions{
		RootFileNames:  []string{"/mono/packages/a/a.ts"},
		Universe:       universe,
		SingleThreaded: true,
	})
	if err != nil {
		t.Fatalf("batch1: %v", err)
	}
	batch2, err := program.NewFromRoots(program.RootOptions{
		RootFileNames:  []string{"/mono/packages/b/b.ts"},
		Universe:       universe,
		SingleThreaded: true,
	})
	if err != nil {
		t.Fatalf("batch2: %v", err)
	}
	universeFS.reads.Store(0)
	universeFS.dirScans.Store(0)

	uOpts1 := FindNearest(batch1, "/mono/sub/x.ts")
	if uOpts1 == nil || uOpts1.Jsx != core.JsxEmitReact {
		t.Fatalf("batch1 FindNearest = %#v", uOpts1)
	}
	uReads := universeFS.reads.Load()
	uOpts2 := FindNearest(batch2, "/mono/sub/y.ts")
	if uOpts2 != uOpts1 {
		t.Fatal("RootUniverse batch2 did not share tsconfig with batch1")
	}
	if universeFS.reads.Load() != uReads {
		t.Fatalf("RootUniverse batch2 reread tsconfig: %d vs %d", universeFS.reads.Load(), uReads)
	}
	if universeFS.dirScans.Load() != 0 {
		t.Fatalf("RootUniverse tsconfig queries scanned directories %d times, want 0", universeFS.dirScans.Load())
	}
}

func TestResolvePathMatchesTSPath(t *testing.T) {
	t.Parallel()

	dirs := []string{"", "/", "/repo", "/repo/sub", "C:/work", "D:/other"}
	inputs := []string{
		"",
		"/",
		"//server/share/tsconfig.json",
		"/repo/tsconfig.json",
		"/repo/.hidden/tsconfig.json",
		"/repo/..hidden/tsconfig.json",
		"/repo/./tsconfig.json",
		"/repo/../tsconfig.json",
		"/repo/.",
		"/repo/..",
		"/repo//tsconfig.json",
		"/repo/dir/",
		`/repo\tsconfig.json`,
		"tsconfig.json",
		"./tsconfig.json",
		"../tsconfig.json",
		"C:/",
		"C:/repo/tsconfig.json",
		"C://repo/tsconfig.json",
		"C:/repo/./tsconfig.json",
		"C:/repo/dir/",
		`C:\repo\tsconfig.json`,
	}
	for _, cwd := range dirs {
		for _, in := range inputs {
			got := resolvePath(cwd, in)
			want := tspath.ResolvePath(cwd, in)
			if got != want {
				t.Fatalf("resolvePath(%q, %q) = %q, want %q", cwd, in, got, want)
			}
		}
	}
}

func TestReadAndFindNearestWarmHitNoPathCopyAllocs(t *testing.T) {
	const (
		configPath = "/repo/packages/example/src/tsconfig.json"
		sourcePath = "/repo/packages/example/src/index.ts"
	)
	p := configProgram(t, map[string]string{
		configPath: `{"compilerOptions":{"jsx":"react"}}`,
		sourcePath: "export const x = 1;\n",
	}, sourcePath)

	// Prime both caches.
	want := Read(p, configPath)
	if want == nil || want.Jsx != core.JsxEmitReact {
		t.Fatalf("warm Read = %#v", want)
	}
	if got := FindNearest(p, sourcePath); got != want {
		t.Fatalf("warm FindNearest = %#v, want %#v", got, want)
	}

	// Pass non-constant runtime strings so allocations are never hidden by constant folding.
	runtimeConfigPath := string([]byte(configPath))
	runtimeSourcePath := string([]byte(sourcePath))

	readAllocs := testing.AllocsPerRun(1000, func() {
		if got := Read(p, runtimeConfigPath); got != want {
			t.Fatalf("Read hit = %#v, want %#v", got, want)
		}
	})
	findAllocs := testing.AllocsPerRun(1000, func() {
		if got := FindNearest(p, runtimeSourcePath); got != want {
			t.Fatalf("FindNearest hit = %#v, want %#v", got, want)
		}
	})
	if readAllocs != 0 {
		t.Fatalf("warm Read allocated %.1f times/op, want 0", readAllocs)
	}
	if findAllocs != 0 {
		t.Fatalf("warm FindNearest allocated %.1f times/op, want 0", findAllocs)
	}
}

func TestReadDetachesCachedConfigFilePathFromBorrowedBuffer(t *testing.T) {
	t.Parallel()

	const (
		configPath = "/borrowed/packages/app/tsconfig.json"
		sourcePath = "/borrowed/packages/app/src/index.ts"
	)
	p := configProgram(t, map[string]string{
		configPath: `{"compilerOptions":{"jsx":"react","paths":{"@app/*":["src/*"]}}}`,
		sourcePath: "export const x = 1;\n",
	}, sourcePath)

	buf := configPath + strings.Repeat("x", 1<<20)
	borrowedConfig := buf[:len(configPath)]

	opts := Read(p, borrowedConfig)
	if opts == nil || opts.ConfigFilePath.AsString() != configPath {
		t.Fatalf("Read(borrowed) = %#v, want ConfigFilePath %q", opts, configPath)
	}

	bufStart := uintptr(unsafe.Pointer(unsafe.StringData(buf)))
	bufEnd := bufStart + uintptr(len(buf))
	assertDetached := func(label, s string) {
		t.Helper()
		if s == "" {
			return
		}
		ptr := uintptr(unsafe.Pointer(unsafe.StringData(s)))
		if ptr >= bufStart && ptr < bufEnd {
			t.Fatalf("%s (%q) aliases borrowed 1 MiB buffer", label, s)
		}
	}
	assertDetached("ConfigFilePath", opts.ConfigFilePath.AsString())
	assertDetached("PathsBasePath", opts.PathsBasePath.AsString())

	// Also verify FindNearest with a borrowed source path never aliases the buffer.
	srcBuf := sourcePath + strings.Repeat("y", 1<<20)
	borrowedSource := srcBuf[:len(sourcePath)]
	nearest := FindNearest(p, borrowedSource)
	if nearest != opts {
		t.Fatalf("FindNearest(borrowed) = %#v, want %#v", nearest, opts)
	}
	srcStart := uintptr(unsafe.Pointer(unsafe.StringData(srcBuf)))
	srcEnd := srcStart + uintptr(len(srcBuf))
	if ptr := uintptr(unsafe.Pointer(unsafe.StringData(nearest.ConfigFilePath.AsString()))); ptr >= srcStart && ptr < srcEnd {
		t.Fatalf("FindNearest ConfigFilePath aliases borrowed source buffer")
	}
}

func TestReadSharesExtendedConfigCacheAcrossSubpackages(t *testing.T) {
	t.Parallel()

	files := map[string]string{
		"/mono/node_modules/@acme/tsconfig/package.json": `{"name":"@acme/tsconfig"}`,
		"/mono/node_modules/@acme/tsconfig/base.json":    `{"compilerOptions":{"strict":true,"moduleResolution":"bundler"}}`,
		"/mono/tsconfig.root.json":                       `{"extends":"@acme/tsconfig/base.json","compilerOptions":{"jsx":"react-jsx"}}`,
		"/mono/tsconfig.base.json": `{
			"extends": "./tsconfig.root.json",
			"compilerOptions": {
				"outDir": "${configDir}/dist",
				"paths": {"@local/*": ["${configDir}/src/*"]}
			}
		}`,
		"/mono/packages/a/tsconfig.json": `{"extends":"../../tsconfig.base.json","compilerOptions":{"target":"es2022"}}`,
		"/mono/packages/a/src/a.ts":      "export const a = 1;\n",
		"/mono/packages/b/tsconfig.json": `{"extends":"../../tsconfig.base.json","compilerOptions":{"target":"es2020"}}`,
		"/mono/packages/b/src/b.ts":      "export const b = 2;\n",
		"/mono/packages/c/tsconfig.json": `{"extends":"../../tsconfig.base.json","compilerOptions":{"allowJs":true}}`,
		"/mono/packages/c/src/c.ts":      "export const c = 3;\n",
	}
	base := hostfs.NewOverlayVFS(iovfs.From(fstest.MapFS{}, tspath.CaseSensitive), files)
	counting := &dirScanCountingFS{FS: base}

	shared := program.NewSharedFSCache()
	progA, err := program.NewFromRoots(program.RootOptions{
		RootFileNames:   []string{"/mono/packages/a/src/a.ts"},
		Host:            hostfs.CreateCompilerHost("/mono/packages/a", counting),
		CompilerOptions: &core.CompilerOptions{NoLib: core.TSTrue},
		SingleThreaded:  true,
	})
	if err != nil {
		t.Fatalf("progA: %v", err)
	}
	progB, err := program.NewFromRoots(program.RootOptions{
		RootFileNames:   []string{"/mono/packages/b/src/b.ts"},
		Host:            hostfs.CreateCompilerHost("/mono/packages/b", counting),
		CompilerOptions: &core.CompilerOptions{NoLib: core.TSTrue},
		SingleThreaded:  true,
	})
	if err != nil {
		t.Fatalf("progB: %v", err)
	}
	progA = progA.WithSharedFSCache(shared)
	progB = progB.WithSharedFSCache(shared)

	counting.reads.Store(0)
	counting.dirScans.Store(0)

	// First subpackage reads: packages/a/tsconfig.json + tsconfig.base.json + tsconfig.root.json + @acme/tsconfig/base.json (+ package.json if probed).
	optsA := Read(progA, "/mono/packages/a/tsconfig.json")
	if optsA == nil {
		t.Fatal("Read(packages/a) returned nil")
	}
	readsAfterA := counting.reads.Load()
	if readsAfterA < 4 {
		t.Fatalf("readsAfterA = %d, want at least 4 (child + 3 extended bases)", readsAfterA)
	}
	if optsA.Strict != core.TSTrue || optsA.Jsx != core.JsxEmitReactJSX || optsA.OutDir != "/mono/packages/a/dist" {
		t.Fatalf("optsA = %+v, want strict+react-jsx+outDir=/mono/packages/a/dist", optsA)
	}
	if got := optsA.Paths.GetOrZero("@local/*"); len(got) != 1 || got[0] != "/mono/packages/a/src/*" {
		t.Fatalf("optsA Paths[@local/*] = %v, want [/mono/packages/a/src/*]", got)
	}

	// Second subpackage on sibling Program sharing SharedFSCache must read ONLY
	// packages/b/tsconfig.json (1 file read) while still substituting ${configDir}
	// relative to packages/b!
	optsB := Read(progB, "/mono/packages/b/tsconfig.json")
	if optsB == nil {
		t.Fatal("Read(packages/b) returned nil")
	}
	if delta := counting.reads.Load() - readsAfterA; delta != 1 {
		t.Fatalf("Read(packages/b) performed %d file reads, want 1 (extended bases should hit cache)", delta)
	}
	if optsB.Strict != core.TSTrue || optsB.Jsx != core.JsxEmitReactJSX || optsB.OutDir != "/mono/packages/b/dist" {
		t.Fatalf("optsB = %+v, want strict+react-jsx+outDir=/mono/packages/b/dist", optsB)
	}
	if got := optsB.Paths.GetOrZero("@local/*"); len(got) != 1 || got[0] != "/mono/packages/b/src/*" {
		t.Fatalf("optsB Paths[@local/*] = %v, want [/mono/packages/b/src/*]", got)
	}

	// Third subpackage also reads only 1 file.
	readsAfterB := counting.reads.Load()
	optsC := FindNearest(progB, "/mono/packages/c/src/c.ts")
	if optsC == nil || optsC.AllowJs != core.TSTrue || optsC.OutDir != "/mono/packages/c/dist" {
		t.Fatalf("optsC = %+v, want allowJs+outDir=/mono/packages/c/dist", optsC)
	}
	if delta := counting.reads.Load() - readsAfterB; delta != 1 {
		t.Fatalf("FindNearest(packages/c) performed %d file reads, want 1", delta)
	}
	if scans := counting.dirScans.Load(); scans != 0 {
		t.Fatalf("extended config queries performed %d directory scans, want 0", scans)
	}

	// Concurrent reads across many subpackages sharing one extendedConfigCache stay race-free.
	concFiles := map[string]string{
		"/conc/tsconfig.base.json": `{"compilerOptions":{"strict":true,"outDir":"${configDir}/out"}}`,
		"/conc/root.ts":            "export const r = 0;\n",
	}
	const subCount = 16
	for i := range subCount {
		dir := "/conc/pkg_" + string(rune('a'+i))
		concFiles[dir+"/tsconfig.json"] = `{"extends":"../tsconfig.base.json"}`
	}
	concProg := configProgram(t, concFiles, "/conc/root.ts")
	var wg sync.WaitGroup
	for i := range subCount {
		dir := "/conc/pkg_" + string(rune('a'+i))
		wg.Go(func() {
			got := Read(concProg, dir+"/tsconfig.json")
			if got == nil || got.Strict != core.TSTrue || got.OutDir.AsString() != dir+"/out" {
				t.Errorf("concurrent Read(%s) = %#v", dir, got)
			}
		})
	}
	wg.Wait()
}

func TestReadExtendedConfigCacheHandlesCyclesWithoutDeadlockOrLeak(t *testing.T) {
	t.Parallel()

	files := map[string]string{
		"/cycle/a.json":   `{"extends":"./b.json","compilerOptions":{"jsx":"react"}}`,
		"/cycle/b.json":   `{"extends":"./a.json","compilerOptions":{"jsx":"preserve","strict":true}}`,
		"/cycle/c.json":   `{"extends":"./b.json","compilerOptions":{"allowJs":true}}`,
		"/cycle/index.ts": "export const x = 1;\n",
	}

	// Verify order independence: querying c -> b -> a -> b first must not poison
	// a's own jsx="react" override when a -> b -> a is queried afterwards.
	p1 := configProgram(t, files, "/cycle/index.ts")
	optsC := Read(p1, "/cycle/c.json")
	if optsC == nil || optsC.AllowJs != core.TSTrue || optsC.Strict != core.TSTrue || optsC.Jsx != core.JsxEmitPreserve {
		t.Fatalf("optsC = %+v, want allowJs+strict+jsx=preserve", optsC)
	}
	optsA := Read(p1, "/cycle/a.json")
	if optsA == nil || optsA.Strict != core.TSTrue || optsA.Jsx != core.JsxEmitReact {
		t.Fatalf("optsA after c = %+v, want strict+jsx=react", optsA)
	}

	// Reverse order: querying a -> b -> a first must not cache a cycle-truncated b
	// that hides a's options from b or c.
	p2 := configProgram(t, files, "/cycle/index.ts")
	optsA2 := Read(p2, "/cycle/a.json")
	if optsA2 == nil || optsA2.Strict != core.TSTrue || optsA2.Jsx != core.JsxEmitReact {
		t.Fatalf("optsA2 = %+v, want strict+jsx=react", optsA2)
	}
	optsC2 := Read(p2, "/cycle/c.json")
	if optsC2 == nil || optsC2.AllowJs != core.TSTrue || optsC2.Strict != core.TSTrue || optsC2.Jsx != core.JsxEmitPreserve {
		t.Fatalf("optsC2 after a = %+v, want allowJs+strict+jsx=preserve", optsC2)
	}

	// Concurrent cross-cycle queries must never deadlock under -race.
	p3 := configProgram(t, files, "/cycle/index.ts")
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if got := Read(p3, "/cycle/a.json"); got == nil || got.Jsx != core.JsxEmitReact {
				t.Errorf("concurrent cycle Read(a) = %#v", got)
			}
		})
		wg.Go(func() {
			if got := Read(p3, "/cycle/b.json"); got == nil || got.Jsx != core.JsxEmitPreserve {
				t.Errorf("concurrent cycle Read(b) = %#v", got)
			}
		})
		wg.Go(func() {
			if got := Read(p3, "/cycle/c.json"); got == nil || got.AllowJs != core.TSTrue {
				t.Errorf("concurrent cycle Read(c) = %#v", got)
			}
		})
	}
	wg.Wait()
}
