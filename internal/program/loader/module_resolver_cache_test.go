package loader

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"

	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/module"
	packageJSON "github.com/microsoft/TypeScript/tsc/shim/packagejson"
	"github.com/microsoft/TypeScript/tsc/shim/tsoptions"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/iovfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
	moduleRefs "github.com/web-infra-dev/rslint/internal/utils/modules"
)

type moduleResCountingFS struct {
	vfs.FS
	mu         sync.Mutex
	fileExists map[string]int
	dirExists  map[string]int
	readFiles  map[string]int
}

func newModuleResCountingFS(files map[string]string) *moduleResCountingFS {
	base := iovfs.From(fstest.MapFS{}, tspath.CaseSensitive)
	return &moduleResCountingFS{
		FS:         hostfs.NewOverlayVFS(base, files),
		fileExists: make(map[string]int),
		dirExists:  make(map[string]int),
		readFiles:  make(map[string]int),
	}
}

func (f *moduleResCountingFS) resetCounts() {
	f.mu.Lock()
	clear(f.fileExists)
	clear(f.dirExists)
	clear(f.readFiles)
	f.mu.Unlock()
}

func (f *moduleResCountingFS) FileExists(p tspath.RootedFilePath) bool {
	f.mu.Lock()
	f.fileExists[p.AsString()]++
	f.mu.Unlock()
	return f.FS.FileExists(p)
}

func (f *moduleResCountingFS) DirectoryExists(p tspath.RootedDirectoryPath) bool {
	f.mu.Lock()
	f.dirExists[p.AsString()]++
	f.mu.Unlock()
	return f.FS.DirectoryExists(p)
}

func (f *moduleResCountingFS) ReadFile(p tspath.RootedFilePath) (string, bool) {
	f.mu.Lock()
	f.readFiles[p.AsString()]++
	f.mu.Unlock()
	return f.FS.ReadFile(p)
}

func (f *moduleResCountingFS) readCount(path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.readFiles[path]
}

func (f *moduleResCountingFS) fileExistsCount(path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.fileExists[path]
}

type failOnceReadFS struct {
	*moduleResCountingFS
	failTarget string
	remaining  atomic.Int32
}

func (f *failOnceReadFS) ReadFile(p tspath.RootedFilePath) (string, bool) {
	f.mu.Lock()
	f.readFiles[p.AsString()]++
	f.mu.Unlock()
	if p.AsString() == f.failTarget && f.remaining.Add(-1) >= 0 {
		return "", false
	}
	return f.FS.ReadFile(p)
}

type blockingFailOnceReadFS struct {
	*failOnceReadFS
	onReadFile   func(path string)
	onFileExists func(path string)
	onDirExists  func(path string)
}

func (f *blockingFailOnceReadFS) ReadFile(p tspath.RootedFilePath) (string, bool) {
	if f.onReadFile != nil {
		f.onReadFile(p.AsString())
	}
	return f.failOnceReadFS.ReadFile(p)
}

func (f *blockingFailOnceReadFS) FileExists(p tspath.RootedFilePath) bool {
	if f.onFileExists != nil {
		f.onFileExists(p.AsString())
	}
	return f.failOnceReadFS.FileExists(p)
}

func (f *blockingFailOnceReadFS) DirectoryExists(p tspath.RootedDirectoryPath) bool {
	if f.onDirExists != nil {
		f.onDirExists(p.AsString())
	}
	return f.failOnceReadFS.DirectoryExists(p)
}

type testResolutionHost struct {
	fs  vfs.FS
	cwd tspath.RootedDirectoryPath
}

func (h *testResolutionHost) FS() vfs.FS                                      { return h.fs }
func (h *testResolutionHost) GetCurrentDirectory() tspath.RootedDirectoryPath { return h.cwd }

func TestModuleResolverEffectiveDirBoundariesAndParity(t *testing.T) {
	t.Parallel()

	const root = "/eff-dir-parity"
	files := map[string]string{
		root + "/package.json":                                    `{"name":"root-pkg","exports":{".":"./src/root-export.ts"},"imports":{"#tag":"./src/root-tag.ts"}}`,
		root + "/src/root-export.ts":                              `export const who = "root";`,
		root + "/src/root-tag.ts":                                 `export const tag = "root";`,
		root + "/node_modules/dep/package.json":                   `{"name":"dep","types":"./index.d.ts"}`,
		root + "/node_modules/dep/index.d.ts":                     `export declare const dep: "root";`,
		root + "/packages/nested/package.json":                    `{"name":"nested-pkg","exports":{".":"./entry.ts"},"imports":{"#tag":"./nested-tag.ts"}}`,
		root + "/packages/nested/entry.ts":                        `export const who = "nested";`,
		root + "/packages/nested/nested-tag.ts":                   `export const tag = "nested";`,
		root + "/packages/nested/src/deep/file.ts":                `export {};`,
		root + "/packages/shadowed/node_modules/dep/package.json": `{"name":"dep","types":"./index.d.ts"}`,
		root + "/packages/shadowed/node_modules/dep/index.d.ts":   `export declare const dep: "shadowed";`,
		root + "/packages/shadowed/src/deep/file.ts":              `export {};`,
		root + "/node_modules/js-self/package.json":               `{"name":"js-self","exports":{".":{"types":"./dist/index.d.ts","default":"./src/index.js"}}}`,
		root + "/node_modules/js-self/dist/index.d.ts":            `export declare const fromDts: true;`,
		root + "/node_modules/js-self/src/index.js":               `export const fromJs = true;`,
		root + "/node_modules/js-self/src/sub/deep/importer.js":   `export {};`,
		root + "/self-js/package.json":                            `{"name":"self-js","exports":{".":{"default":"./dist/index.js"}}}`,
		root + "/self-js/src/index.js":                            `export const fromSrc = true;`,
		root + "/self-js/dist/index.js":                           `export const fromDist = true;`,
		root + "/self-js/dist/index.d.ts":                         `export declare const fromDts: true;`,
		root + "/self-js/src/nested/deep/importer.js":             `export {};`,
		root + "/global-typings/package.json":                     `{"name":"typings-pkg","imports":{"#tag":"./typings-tag.ts"}}`,
		root + "/global-typings/typings-tag.ts":                   `export const tag = "typings";`,
		root + "/global-typings/sub/a/file.ts":                    `export {};`,
		root + "/src/a/b/c/f1.ts":                                 `export {};`,
		root + "/src/x/y/z/f2.ts":                                 `export {};`,
	}

	fs := newModuleResCountingFS(files)
	opts := module.ResolverOptions{
		Host: &testResolutionHost{fs: fs, cwd: tspath.RootedDirectoryPathFromAbsolute(root)},
		CompilerOptions: &core.CompilerOptions{
			ModuleResolution: core.ModuleResolutionKindBundler,
			AllowJs:          core.TSTrue,
			OutDir:           tspath.RootedDirectoryPathFromAbsolute(root + "/self-js/dist"),
			RootDir:          tspath.RootedDirectoryPathFromAbsolute(root + "/self-js/src"),
		},
		TypingsLocation: tspath.RootedDirectoryPathFromAbsolute(root + "/global-typings"),
	}
	accel := newProgramModuleResolver(opts)
	plain := module.NewResolver(opts)

	cases := []struct {
		name string
		spec string
		from string
		mode core.ResolutionMode
	}{
		{"deep sibling 1 dep", "dep", root + "/src/a/b/c/f1.ts", core.ResolutionModeESM},
		{"deep sibling 2 dep", "dep", root + "/src/x/y/z/f2.ts", core.ResolutionModeESM},
		{"nested package.json self-name", "nested-pkg", root + "/packages/nested/src/deep/file.ts", core.ResolutionModeESM},
		{"root self-name from nested fails to root", "root-pkg", root + "/packages/nested/src/deep/file.ts", core.ResolutionModeESM},
		{"root #imports", "#tag", root + "/src/a/b/c/f1.ts", core.ResolutionModeESM},
		{"nested package.json #imports", "#tag", root + "/packages/nested/src/deep/file.ts", core.ResolutionModeESM},
		{"nested node_modules shadows root dep", "dep", root + "/packages/shadowed/src/deep/file.ts", core.ResolutionModeESM},
		{"node_modules self-name with AllowJs preserves /node_modules/ check", "js-self", root + "/node_modules/js-self/src/sub/deep/importer.js", core.ResolutionModeESM},
		{"outside node_modules self-name with AllowJs+OutDir", "self-js", root + "/self-js/src/nested/deep/importer.js", core.ResolutionModeESM},
		{"typingsLocation boundary for #imports", "#tag", root + "/global-typings/sub/a/file.ts", core.ResolutionModeESM},
		{"relative import bypass", "./root-tag.ts", root + "/src/root-export.ts", core.ResolutionModeESM},
		{"empty specifier bypass", "", root + "/src/a/b/c/f1.ts", core.ResolutionModeESM},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			from := tspath.RootedFilePathFromAbsolute(tc.from)
			got, gotTrace, gotErr := accel.ResolveModuleName(tc.spec, from, tc.mode, nil)
			want, wantTrace, wantErr := plain.ResolveModuleName(tc.spec, from, tc.mode, nil)
			if (gotErr != nil) != (wantErr != nil) {
				t.Fatalf("err mismatch: got %v, want %v", gotErr, wantErr)
			}
			if len(gotTrace) != len(wantTrace) {
				t.Fatalf("trace len mismatch: got %d, want %d", len(gotTrace), len(wantTrace))
			}
			if got.ResolvedFileName != want.ResolvedFileName ||
				got.IsExternalLibraryImport != want.IsExternalLibraryImport ||
				got.PackageId.Name != want.PackageId.Name ||
				got.Extension != want.Extension {
				t.Fatalf("resolved mismatch:\n  got =%+v\n  want=%+v", got, want)
			}
		})
	}
}

func TestModuleResolverDeepDirectoryDeduplication(t *testing.T) {
	t.Parallel()

	const root = "/deep-dedup"
	files := map[string]string{
		root + "/package.json":                  `{"name":"app"}`,
		root + "/node_modules/dep/package.json": `{"name":"dep","types":"./index.d.ts"}`,
		root + "/node_modules/dep/index.d.ts":   `export declare const x: number;`,
	}
	const dirCount = 32
	importers := make([]tspath.RootedFilePath, dirCount)
	for i := range dirCount {
		p := fmt.Sprintf("%s/src/mod%d/sub/index.ts", root, i)
		files[p] = `import { x } from "dep"; export const y = x;`
		importers[i] = tspath.RootedFilePathFromAbsolute(p)
	}

	fs := newModuleResCountingFS(files)
	resolver := newProgramModuleResolver(module.ResolverOptions{
		Host:            &testResolutionHost{fs: fs, cwd: tspath.RootedDirectoryPathFromAbsolute(root)},
		CompilerOptions: &core.CompilerOptions{ModuleResolution: core.ModuleResolutionKindBundler},
	})
	fs.resetCounts()

	wantFile := tspath.RootedFilePathFromAbsolute(root + "/node_modules/dep/index.d.ts")
	for _, imp := range importers {
		res, _, err := resolver.ResolveModuleName("dep", imp, core.ResolutionModeESM, nil)
		if err != nil {
			t.Fatalf("ResolveModuleName(%s): %v", imp, err)
		}
		if res.ResolvedFileName != wantFile {
			t.Fatalf("ResolveModuleName(%s) = %q, want %q", imp, res.ResolvedFileName, wantFile)
		}
	}

	if probes := fs.fileExistsCount(wantFile.AsString()); probes != 1 {
		t.Fatalf("dep/index.d.ts FileExists count across %d directories = %d, want 1", dirCount, probes)
	}
	if reads := fs.readCount(root + "/node_modules/dep/package.json"); reads != 1 {
		t.Fatalf("dep/package.json ReadFile count across %d directories = %d, want 1", dirCount, reads)
	}
}

func TestModuleResolverBypassTraceClassicRedirectAndDynamic(t *testing.T) {
	t.Parallel()

	const root = "/bypass-checks"
	files := map[string]string{
		root + "/package.json":                  `{"name":"app"}`,
		root + "/node_modules/dep/package.json": `{"name":"dep","types":"./index.d.ts"}`,
		root + "/node_modules/dep/index.d.ts":   `export declare const x: number;`,
		root + "/src/a/f1.ts":                   `import { x } from "dep"; export const a = x;`,
		root + "/src/b/f2.ts":                   `import { x } from "dep"; export const b = x;`,
	}

	t.Run("TraceResolution bypass preserves exact containingFile in traces", func(t *testing.T) {
		t.Parallel()
		fs := newModuleResCountingFS(files)
		traceResolver := newProgramModuleResolver(module.ResolverOptions{
			Host: &testResolutionHost{fs: fs, cwd: tspath.RootedDirectoryPathFromAbsolute(root)},
			CompilerOptions: &core.CompilerOptions{
				ModuleResolution: core.ModuleResolutionKindBundler,
				TraceResolution:  core.TSTrue,
			},
		})
		if _, wrapped := traceResolver.(*acceleratingModuleResolver); wrapped {
			t.Fatal("TraceResolution=true must bypass acceleratingModuleResolver")
		}
		f1 := tspath.RootedFilePathFromAbsolute(root + "/src/a/f1.ts")
		_, traces, _ := traceResolver.ResolveModuleName("dep", f1, core.ResolutionModeESM, nil)
		if len(traces) == 0 {
			t.Fatal("expected non-empty traces when TraceResolution=true")
		}
		foundContaining := false
		for _, tr := range traces {
			for _, arg := range tr.Args {
				if s, ok := arg.(string); ok && s == f1.AsString() {
					foundContaining = true
				}
			}
		}
		if !foundContaining {
			t.Fatalf("expected trace to embed original containingFile %q, got traces %+v", f1, traces)
		}
	})

	t.Run("ModuleResolutionKindClassic bypass", func(t *testing.T) {
		t.Parallel()
		fs := newModuleResCountingFS(files)
		classicResolver := newProgramModuleResolver(module.ResolverOptions{
			Host: &testResolutionHost{fs: fs, cwd: tspath.RootedDirectoryPathFromAbsolute(root)},
			CompilerOptions: &core.CompilerOptions{
				ModuleResolution: core.ModuleResolutionKindClassic,
			},
		})
		if _, wrapped := classicResolver.(*acceleratingModuleResolver); wrapped {
			t.Fatal("ModuleResolutionKindClassic must bypass acceleratingModuleResolver")
		}
	})

	t.Run("typed-nil ParsedCommandLine does not disable canonicalization", func(t *testing.T) {
		t.Parallel()
		var nilPCL *tsoptions.ParsedCommandLine
		var ref module.ResolvedProjectReference = nilPCL
		if hasRedirectedReference(ref) {
			t.Fatal("typed-nil *tsoptions.ParsedCommandLine should not count as an active redirect")
		}
		if hasRedirectedReference(nil) {
			t.Fatal("nil interface should not count as an active redirect")
		}
	})

	t.Run("encoded dynamic file paths bypass canonicalization", func(t *testing.T) {
		t.Parallel()
		fs := newModuleResCountingFS(files)
		resolver := newProgramModuleResolver(module.ResolverOptions{
			Host:            &testResolutionHost{fs: fs, cwd: tspath.RootedDirectoryPathFromAbsolute(root)},
			CompilerOptions: &core.CompilerOptions{ModuleResolution: core.ModuleResolutionKindBundler},
		})
		dynFile := tspath.RootedFilePathFromAbsolute("^/untitled/src/f1.ts")
		if _, _, err := resolver.ResolveModuleName("dep", dynFile, core.ResolutionModeESM, nil); err != nil {
			t.Fatalf("ResolveModuleName(dynamic): %v", err)
		}
		dynDir := tspath.RootedDirectoryPathFromAbsolute("^/untitled/src")
		if _, _, err := resolver.ResolveModuleNameFromDirectory("dep", dynDir, core.ResolutionModeESM); err != nil {
			t.Fatalf("ResolveModuleNameFromDirectory(dynamic): %v", err)
		}
	})
}

func TestModuleResolverSingleFlightDeduplicationUnderConcurrency(t *testing.T) {
	t.Parallel()

	const root = "/single-flight"
	files := map[string]string{
		root + "/package.json":                  `{"name":"app"}`,
		root + "/node_modules/dep/package.json": `{"name":"dep","types":"./index.d.ts"}`,
		root + "/node_modules/dep/index.d.ts":   `export declare const dep: number;`,
	}
	const workers = 16
	for i := range workers {
		files[fmt.Sprintf("%s/src/dir%d/index.ts", root, i)] = `import { dep } from "dep"; export const x = dep;`
	}

	fs := newModuleResCountingFS(files)
	resolver := newProgramModuleResolver(module.ResolverOptions{
		Host:            &testResolutionHost{fs: fs, cwd: tspath.RootedDirectoryPathFromAbsolute(root)},
		CompilerOptions: &core.CompilerOptions{ModuleResolution: core.ModuleResolutionKindBundler},
	})

	start := make(chan struct{})
	var wg sync.WaitGroup
	var resolvedCount atomic.Int32
	for i := range workers {
		file := tspath.RootedFilePathFromAbsolute(fmt.Sprintf("%s/src/dir%d/index.ts", root, i))
		wg.Go(func() {
			<-start
			res, _, err := resolver.ResolveModuleName("dep", file, core.ResolutionModeESM, nil)
			if err != nil {
				t.Errorf("unexpected error: %v", err)
				return
			}
			if res.ResolvedFileName != tspath.RootedFilePathFromAbsolute(root+"/node_modules/dep/index.d.ts") {
				t.Errorf("got %q, want dep/index.d.ts", res.ResolvedFileName)
				return
			}
			resolvedCount.Add(1)
		})
	}
	close(start)
	wg.Wait()

	if resolvedCount.Load() != workers {
		t.Fatalf("resolvedCount = %d, want %d", resolvedCount.Load(), workers)
	}
	if probes := fs.fileExistsCount(root + "/node_modules/dep/index.d.ts"); probes != 1 {
		t.Fatalf("dep/index.d.ts FileExists count under %d concurrent workers = %d, want 1", workers, probes)
	}
}

func TestSingleFlightCachePropagatesErrorsAndRetriesAfterFailure(t *testing.T) {
	t.Parallel()

	var cache singleFlightCache[string, int]
	boom := errors.New("transient resolution failure")

	const workers = 8
	leaderEntered := make(chan struct{})
	releaseLeader := make(chan struct{})
	var calls atomic.Int32
	var wg sync.WaitGroup
	errs := make([]error, workers)
	wg.Go(func() {
		_, err := cache.getOrCompute("k", nil, func() (int, error) {
			if calls.Add(1) == 1 {
				close(leaderEntered)
				<-releaseLeader
			}
			return 0, boom
		})
		errs[0] = err
	})
	<-leaderEntered
	followersStarted := make(chan struct{}, workers-1)
	for i := 1; i < workers; i++ {
		idx := i
		wg.Go(func() {
			followersStarted <- struct{}{}
			_, err := cache.getOrCompute("k", nil, func() (int, error) {
				calls.Add(1)
				return 0, boom
			})
			errs[idx] = err
		})
	}
	for range workers - 1 {
		<-followersStarted
	}
	close(releaseLeader)
	wg.Wait()

	for i, err := range errs {
		if !errors.Is(err, boom) {
			t.Fatalf("worker %d err = %v, want %v", i, err, boom)
		}
	}

	val, err := cache.getOrCompute("k", nil, func() (int, error) {
		return 42, nil
	})
	if err != nil || val != 42 {
		t.Fatalf("retry after failure = (%d, %v), want (42, nil)", val, err)
	}
	cachedVal, cachedErr := cache.getOrCompute("k", nil, func() (int, error) {
		t.Fatal("cache hit unexpectedly re-ran compute")
		return 0, nil
	})
	if cachedErr != nil || cachedVal != 42 {
		t.Fatalf("cached lookup = (%d, %v), want (42, nil)", cachedVal, cachedErr)
	}
}

func TestModuleResolverWriteAndOverlayIsolationBetweenPrograms(t *testing.T) {
	t.Parallel()

	t.Run("direct Session WriteFile invalidates next Program", func(t *testing.T) {
		t.Parallel()

		tmpDir := t.TempDir()
		if resolved, err := filepath.EvalSymlinks(tmpDir); err == nil {
			tmpDir = resolved
		}
		root := tspath.NormalizePath(tmpDir)
		writeFile := func(rel, content string) {
			full := filepath.Join(tmpDir, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		writeFile("package.json", `{"name":"app"}`)
		writeFile("tsconfig.json", `{"compilerOptions":{"moduleResolution":"bundler","noLib":true},"files":["src/index.ts"]}`)
		writeFile("src/index.ts", `import { v } from "dep"; export const x = v;`)
		writeFile("node_modules/dep/package.json", `{"name":"dep","types":"./v1.d.ts"}`)
		writeFile("node_modules/dep/v1.d.ts", `export declare const v: 1;`)
		writeFile("node_modules/dep/v2.d.ts", `export declare const v: 2;`)

		session := NewSession(osvfs.FS())
		prog1, err := session.context.createProjectProgram(true, root, root+"/tsconfig.json")
		if err != nil {
			t.Fatalf("prog1: %v", err)
		}
		if prog1.GetSourceFile(tspath.RootedFilePathFromAbsolute(root+"/node_modules/dep/v1.d.ts")) == nil {
			t.Fatal("prog1 did not resolve v1.d.ts")
		}

		if err := session.FS().WriteFile(
			tspath.RootedFilePathFromAbsolute(root+"/node_modules/dep/package.json"),
			`{"name":"dep","types":"./v2.d.ts"}`,
		); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}

		prog2, err := session.context.createProjectProgram(true, root, root+"/tsconfig.json")
		if err != nil {
			t.Fatalf("prog2: %v", err)
		}
		if prog2.GetSourceFile(tspath.RootedFilePathFromAbsolute(root+"/node_modules/dep/v2.d.ts")) == nil {
			t.Fatal("prog2 did not observe v2.d.ts after WriteFile")
		}
	})

	for _, enableParallel := range []bool{false, true} {
		mode := "serial"
		if enableParallel {
			mode = "parallel"
		}
		t.Run("parent WriteFile updates child overlay "+mode, func(t *testing.T) {
			t.Parallel()

			tmpDir := t.TempDir()
			if resolved, err := filepath.EvalSymlinks(tmpDir); err == nil {
				tmpDir = resolved
			}
			root := tspath.NormalizePath(tmpDir)
			writeFile := func(rel, content string) {
				full := filepath.Join(tmpDir, filepath.FromSlash(rel))
				if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			writeFile("package.json", `{"name":"app"}`)
			writeFile("tsconfig.json", `{"compilerOptions":{"moduleResolution":"bundler","noLib":true},"files":["src/index.ts","src/unrelated.ts"]}`)
			writeFile("src/index.ts", `import { v } from "dep"; export const x = v;`)
			writeFile("src/unrelated.ts", `export const u = 1;`)
			writeFile("node_modules/dep/package.json", `{"name":"dep","types":"./v1.d.ts"}`)
			writeFile("node_modules/dep/v1.d.ts", `export declare const v: 1;`)
			writeFile("node_modules/dep/v2.d.ts", `export declare const v: 2;`)

			parent := NewSession(osvfs.FS())
			overlay := hostfs.NewTypedOverlayVFS(osvfs.FS(), map[string]string{
				root + "/src/unrelated.ts": `export const u = 2;`,
			})
			child := parent.WithOverlay(overlay)
			if enableParallel {
				child.context.enableConcurrentProgramQueries()
			}

			v1Path := tspath.RootedFilePathFromAbsolute(root + "/node_modules/dep/v1.d.ts")
			v2Path := tspath.RootedFilePathFromAbsolute(root + "/node_modules/dep/v2.d.ts")
			prog1, err := child.context.createProjectProgram(true, root, root+"/tsconfig.json")
			if err != nil {
				t.Fatalf("prog1: %v", err)
			}
			if prog1.GetSourceFile(v1Path) == nil || prog1.GetSourceFile(v2Path) != nil {
				t.Fatal("prog1 did not resolve exclusively to v1.d.ts")
			}

			if err := parent.FS().WriteFile(
				tspath.RootedFilePathFromAbsolute(root+"/node_modules/dep/package.json"),
				`{"name":"dep","types":"./v2.d.ts"}`,
			); err != nil {
				t.Fatalf("parent.FS().WriteFile: %v", err)
			}

			prog2, err := child.context.createProjectProgram(true, root, root+"/tsconfig.json")
			if err != nil {
				t.Fatalf("prog2: %v", err)
			}
			if prog2.GetSourceFile(v2Path) == nil || prog2.GetSourceFile(v1Path) != nil {
				t.Fatal("overlay child observed stale resolution after parent WriteFile; want v2.d.ts")
			}
		})
	}
}

func TestModuleResolverProjectReferenceDtsFakingHostIsolation(t *testing.T) {
	t.Parallel()

	const root = "/proj-ref-isolation"
	files := map[string]string{
		root + "/packages/lib/tsconfig.json": `{
			"compilerOptions": {
				"composite": true,
				"declaration": true,
				"outDir": "./dist",
				"rootDir": "./src",
				"moduleResolution": "bundler",
				"noLib": true
			},
			"include": ["src/**/*"]
		}`,
		root + "/packages/lib/package.json":         `{"name":"@ws/lib","types":"./dist/index.d.ts"}`,
		root + "/packages/lib/src/index.ts":         `export const libVal: number = 42;`,
		root + "/node_modules/@ws/lib/package.json": `{"name":"@ws/lib","types":"../../../packages/lib/dist/index.d.ts"}`,
		root + "/packages/app/tsconfig.json": `{
			"compilerOptions": {
				"moduleResolution": "bundler",
				"noLib": true
			},
			"references": [{"path": "../lib"}],
			"files": ["src/index.ts"]
		}`,
		root + "/packages/app/src/index.ts": `import { libVal } from "@ws/lib"; export const appVal = libVal;`,
		root + "/packages/plain/tsconfig.json": `{
			"compilerOptions": {
				"moduleResolution": "bundler",
				"noLib": true
			},
			"files": ["src/index.ts"]
		}`,
		root + "/packages/plain/src/index.ts": `import { libVal } from "@ws/lib"; export const plainVal = libVal;`,
	}

	fs := newModuleResCountingFS(files)
	ctx := newBuildContext(fs)

	appCfg, err := ctx.parseConfig(root+"/packages/app", root+"/packages/app/tsconfig.json")
	if err != nil {
		t.Fatalf("parseConfig(app): %v", err)
	}
	appProg, err := ctx.createProjectProgramFromParsedConfigWithPool(true, root+"/packages/app", appCfg, true, nil)
	if err != nil {
		t.Fatalf("create app program: %v", err)
	}
	if appProg.GetSourceFile(tspath.RootedFilePathFromAbsolute(root+"/packages/lib/src/index.ts")) == nil {
		t.Fatal("appProg with projectReferenceDtsFakingHost should resolve @ws/lib to lib/src/index.ts")
	}

	plainCfg, err := ctx.parseConfig(root+"/packages/plain", root+"/packages/plain/tsconfig.json")
	if err != nil {
		t.Fatalf("parseConfig(plain): %v", err)
	}
	plainProg, err := ctx.createProjectProgramFromParsedConfigWithPool(true, root+"/packages/plain", plainCfg, false, nil)
	if err != nil {
		t.Fatalf("create plain program: %v", err)
	}
	if plainProg.GetSourceFile(tspath.RootedFilePathFromAbsolute(root+"/packages/lib/src/index.ts")) != nil ||
		plainProg.GetSourceFile(tspath.RootedFilePathFromAbsolute(root+"/packages/lib/dist/index.d.ts")) != nil {
		t.Fatal("plainProg observed leaked projectReferenceDtsFakingHost resolution")
	}
}

func TestModuleResolverTransientManifestReadFailureIsolation(t *testing.T) {
	t.Parallel()

	t.Run("parallel targeted queue Bundler A and NodeNext B", func(t *testing.T) {
		t.Parallel()

		const root = "/parallel-transient-manifest"
		depPkg := root + "/node_modules/dep/package.json"
		actualPath := tspath.RootedFilePathFromAbsolute(root + "/node_modules/dep/actual.d.ts")
		indexPath := tspath.RootedFilePathFromAbsolute(root + "/node_modules/dep/index.d.ts")
		fileAStr := root + "/src/a.ts"
		fileBStr := root + "/src/b.ts"
		fileB := tspath.RootedFilePathFromAbsolute(fileBStr)

		bBlocked := make(chan struct{})
		releaseB := make(chan struct{})
		var releaseBOnce sync.Once
		unblockB := func() { releaseBOnce.Do(func() { close(releaseB) }) }

		var bBlockedOnce sync.Once
		aStarted := make(chan struct{})
		var aStartedOnce sync.Once

		baseFS := &failOnceReadFS{
			moduleResCountingFS: newModuleResCountingFS(map[string]string{
				root + "/package.json":                 `{"name":"app"}`,
				root + "/tsconfig.a.json":              `{"compilerOptions":{"moduleResolution":"bundler","noLib":true},"files":["src/a.ts"]}`,
				root + "/tsconfig.b.json":              `{"compilerOptions":{"module":"nodenext","moduleResolution":"nodenext","noLib":true},"files":["src/b.ts"]}`,
				fileAStr:                               `import { v } from "dep"; export const out = v;`,
				fileBStr:                               `import { v } from "dep"; export const out = v; export const checkNumber: number = v;`,
				depPkg:                                 `{"name":"dep","types":"./actual.d.ts"}`,
				root + "/node_modules/dep/actual.d.ts": `export declare const v: number;`,
				root + "/node_modules/dep/index.d.ts":  `export declare const v: string;`,
			}),
			failTarget: depPkg,
		}
		baseFS.remaining.Store(1)

		fs := &blockingFailOnceReadFS{
			failOnceReadFS: baseFS,
			onReadFile: func(path string) {
				switch path {
				case fileBStr:
					bBlockedOnce.Do(func() { close(bBlocked) })
					<-releaseB
				case fileAStr:
					aStartedOnce.Do(func() { close(aStarted) })
				}
			},
		}

		session := NewSession(fs)
		plan := projectPlan{
			specs: []projectSpec{
				{tsconfigPath: root + "/tsconfig.b.json", programCwd: root},
				{tsconfigPath: root + "/tsconfig.a.json", programCwd: root},
			},
		}
		execution := newTargetedProjectExecution(session, plan, false)
		queue := newTargetedProjectBuildQueue(execution)
		queue.parallel = true
		queue.workersN = 2
		var waitQueueOnce sync.Once
		waitQueue := func() { waitQueueOnce.Do(queue.wait) }
		defer func() {
			unblockB()
			waitQueue()
		}()

		if err := queue.enqueue(0); err != nil {
			t.Fatalf("enqueue B: %v", err)
		}
		<-bBlocked

		if err := queue.enqueue(1); err != nil {
			t.Fatalf("enqueue A: %v", err)
		}
		<-aStarted
		if err := execution.build(1); err != nil {
			t.Fatalf("build A: %v", err)
		}

		progA := execution.slots[1].program
		if progA.GetSourceFile(indexPath) == nil || progA.GetSourceFile(actualPath) != nil {
			t.Fatal("project A should fall back to index.d.ts on transient manifest read failure")
		}
		if reads := fs.readCount(depPkg); reads != 1 {
			t.Fatalf("after A finished: manifest read count = %d, want 1", reads)
		}

		unblockB()
		waitQueue()
		for i, err := range queue.errs {
			if err != nil {
				t.Fatalf("queue.errs[%d] = %v", i, err)
			}
		}

		progB := execution.slots[0].program
		if reads := fs.readCount(depPkg); reads != 2 {
			t.Fatalf("after B finished: manifest read count = %d, want 2", reads)
		}
		if progB.GetSourceFile(actualPath) == nil || progB.GetSourceFile(indexPath) != nil {
			t.Fatal("project B must load exclusively actual.d.ts")
		}
		sfB := progB.GetSourceFile(fileB)
		if sfB == nil {
			t.Fatal("project B missing src/b.ts")
		}
		if diags := progB.GetSemanticDiagnostics(t.Context(), sfB); len(diags) != 0 {
			t.Fatalf("project B semantic diagnostics = %v, want 0", diags)
		}
	})

	t.Run("paused package scope walk selects import condition", func(t *testing.T) {
		t.Parallel()

		const root = "/isolated-package-scope"
		const rootPkg = root + "/package.json"
		const esm = root + "/node_modules/dual/esm.d.ts"
		const cjs = root + "/node_modules/dual/cjs.d.ts"
		const fileB = root + "/b/main.ts"

		base := &failOnceReadFS{
			moduleResCountingFS: newModuleResCountingFS(map[string]string{
				rootPkg:                                  `{"name":"app","type":"module"}`,
				root + "/tsconfig.a.json":                `{"compilerOptions":{"moduleResolution":"nodenext","module":"nodenext","noLib":true},"files":["a/main.ts"]}`,
				root + "/tsconfig.b.json":                `{"compilerOptions":{"moduleResolution":"nodenext","module":"nodenext","noLib":true},"files":["b/main.ts"]}`,
				root + "/a/main.ts":                      `export const ok = true;`,
				fileB:                                    `import { v } from "dual"; export const val: number = v;`,
				root + "/node_modules/dual/package.json": `{"name":"dual","version":"1.0.0","exports":{"import":"./esm.d.ts","require":"./cjs.d.ts"}}`,
				esm:                                      `export declare const v: number;`,
				cjs:                                      `export declare const v: string;`,
			}),
			failTarget: rootPkg,
		}
		base.remaining.Store(1)

		blocked, resume := make(chan struct{}), make(chan struct{})
		var blockOnce, resumeOnce sync.Once
		unblock := func() { resumeOnce.Do(func() { close(resume) }) }
		defer unblock()

		fs := &blockingFailOnceReadFS{
			failOnceReadFS: base,
			onFileExists: func(path string) {
				if path == root+"/b/package.json" {
					blockOnce.Do(func() {
						close(blocked)
						<-resume
					})
				}
			},
		}

		c := NewSession(fs).context
		var progB *compiler.Program
		var errB error
		doneB := make(chan struct{})
		go func() {
			defer close(doneB)
			progB, errB = c.createProjectProgram(true, root, root+"/tsconfig.b.json")
		}()

		select {
		case <-blocked:
		case <-doneB:
			t.Fatalf("project B did not pause at b/package.json; err=%v", errB)
		}
		if _, err := c.createProjectProgram(true, root, root+"/tsconfig.a.json"); err != nil {
			t.Fatalf("build A: %v", err)
		}
		unblock()
		<-doneB
		if errB != nil {
			t.Fatalf("build B: %v", errB)
		}

		sfB := progB.GetSourceFile(tspath.RootedFilePathFromAbsolute(fileB))
		if sfB == nil {
			t.Fatal("project B missing b/main.ts")
		}
		if got := progB.GetSourceFileMetaData(sfB.PathKey()).PackageJsonType; got != "module" {
			t.Fatalf("project B PackageJsonType = %q, want %q", got, "module")
		}
		if progB.GetSourceFile(tspath.RootedFilePathFromAbsolute(esm)) == nil ||
			progB.GetSourceFile(tspath.RootedFilePathFromAbsolute(cjs)) != nil {
			t.Fatal("project B must load esm.d.ts exclusively")
		}
		if reads := base.readCount(rootPkg); reads != 2 {
			t.Fatalf("total root package.json reads = %d, want 2", reads)
		}
	})

	for _, lateA := range []bool{false, true} {
		t.Run(fmt.Sprintf("post-construction require lookup lateA=%t", lateA), func(t *testing.T) {
			t.Parallel()

			const root = "/isolated-post-construction"
			const dep = root + "/node_modules/dep/package.json"
			const actual = root + "/node_modules/dep/actual.d.ts"
			const fallback = root + "/node_modules/dep/index.d.ts"
			srcA := `import { v } from "dep"; export const a = v;`
			if lateA {
				srcA = `const a = require("dep");`
			}

			fs := &failOnceReadFS{
				moduleResCountingFS: newModuleResCountingFS(map[string]string{
					root + "/package.json":    `{"name":"app"}`,
					root + "/tsconfig.a.json": `{"compilerOptions":{"moduleResolution":"bundler","noLib":true},"files":["src/a.ts"]}`,
					root + "/tsconfig.b.json": `{"compilerOptions":{"module":"nodenext","moduleResolution":"nodenext","noLib":true},"files":["src/b.ts"]}`,
					root + "/src/a.ts":        srcA,
					root + "/src/b.ts":        `const b = require("dep");`,
					dep:                       `{"name":"dep","types":"./actual.d.ts"}`,
					actual:                    `export declare const v: number;`,
					fallback:                  `export declare const v: string;`,
				}),
				failTarget: dep,
			}
			fs.remaining.Store(1)

			c := NewSession(fs).context
			progB, err := c.createProjectProgram(true, root, root+"/tsconfig.b.json")
			if err != nil {
				t.Fatalf("build B: %v", err)
			}
			progA, err := c.createProjectProgram(true, root, root+"/tsconfig.a.json")
			if err != nil {
				t.Fatalf("build A: %v", err)
			}

			resolveRequire := func(p *compiler.Program, id string) string {
				t.Helper()
				lp := program.NewFromCompiler(p)
				sf := p.GetSourceFile(tspath.RootedFilePathFromAbsolute(root + "/src/" + id + ".ts"))
				specs := moduleRefs.Collect(sf, moduleRefs.CommonJSReferences)
				got, _, ok := lp.ResolveModule(sf, specs[0])
				if !ok {
					t.Fatalf("failed to resolve require in %s", id)
				}
				return got
			}

			if lateA {
				if got := resolveRequire(progA, "a"); got != fallback {
					t.Fatalf("A resolve = %q, want fallback %q", got, fallback)
				}
			} else if progA.GetSourceFile(tspath.RootedFilePathFromAbsolute(fallback)) == nil {
				t.Fatal("A did not load fallback index.d.ts")
			}

			if got := resolveRequire(progB, "b"); got != actual {
				t.Fatalf("B post-construction require resolve = %q, want %q", got, actual)
			}
			if reads := fs.readCount(dep); reads != 2 {
				t.Fatalf("total manifest reads = %d, want 2", reads)
			}
		})
	}
}

func TestModuleResolverPackageIdentityIsolationAcrossPrograms(t *testing.T) {
	t.Parallel()

	t.Run("foreign typeRoot build order isolation", func(t *testing.T) {
		t.Parallel()

		const root = "/foreign-type-root"
		const target = root + "/node_modules/sdk/index.d.ts"
		files := map[string]string{
			root + "/package.json":                  `{"name":"app"}`,
			root + "/tsconfig.a.json":               `{"compilerOptions":{"moduleResolution":"bundler","noLib":true,"typeRoots":["./types"],"types":["sdk"]},"files":["a.ts"]}`,
			root + "/tsconfig.b.json":               `{"compilerOptions":{"moduleResolution":"bundler","noLib":true,"typeRoots":["./types"],"types":[]},"files":["b.ts"]}`,
			root + "/a.ts":                          `import { v } from "sdk"; export const a = v;`,
			root + "/b.ts":                          `import { v } from "sdk"; export const val = v;`,
			root + "/types/sdk/package.json":        `{"name":"shim-sdk","version":"1.0.0","types":"../../node_modules/sdk/index.d.ts"}`,
			root + "/node_modules/sdk/package.json": `{"name":"sdk","types":"index.d.ts"}`,
			target:                                  `export declare const v: number;`,
		}
		for _, order := range []string{"b", "ba", "ab"} {
			t.Run(order, func(t *testing.T) {
				t.Parallel()
				var plan projectPlan
				for _, id := range order {
					plan.specs = append(plan.specs, projectSpec{
						programCwd:   root,
						tsconfigPath: fmt.Sprintf("%s/tsconfig.%c.json", root, id),
					})
				}
				s := NewSession(newModuleResCountingFS(files))
				set, err := s.executeProjectPlan(plan, true)
				if err != nil {
					t.Fatalf("executeProjectPlan(%s): %v", order, err)
				}
				i := strings.Index(order, "b")
				b := set.compilerPrograms[i]
				sf := b.GetSourceFile(tspath.RootedFilePathFromAbsolute(target))
				if sf == nil {
					t.Fatal("B did not load target")
				}
				hasForeign := false
				b.PackageJsonCacheEntries(func(key tspath.PathKey, entry *packageJSON.InfoCacheEntry) bool {
					if string(key) == root+"/types/sdk" && entry.Exists() {
						hasForeign = true
					}
					return true
				})
				if hasForeign {
					t.Fatal("B inherited foreign /types/sdk manifest from project A")
				}
				lp := set.Programs()[i]
				if names := lp.PackageNamesForSourceFile(sf); len(names) != 0 {
					t.Fatalf("PackageNamesForSourceFile(sdk) = %v, want []", names)
				}
			})
		}
	})

	t.Run("indirect paths manifest transfer isolation", func(t *testing.T) {
		t.Parallel()

		const root = "/indirect-manifest"
		const target = root + "/node_modules/sdk/index.d.ts"
		const shim = root + "/types/sdk"
		for _, tc := range []struct {
			name   string
			paths  string
			helper string
		}{
			{"unused_mapping", `["./client.ts","./types/sdk"]`, root + "/client.ts"},
			{"ancestor", `["./types/sdk/nested/client.ts"]`, root + "/types/sdk/nested/client.ts"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				cfg := `{"compilerOptions":{"moduleResolution":"bundler","noLib":true,"types":[],"typeRoots":["./types"],"paths":{"client":` + tc.paths + `}},"files":["%s.ts"]}`
				files := map[string]string{
					root + "/package.json":                  `{"name":"app"}`,
					root + "/tsconfig.a.json":               fmt.Sprintf(cfg, "a"),
					root + "/tsconfig.b.json":               fmt.Sprintf(cfg, "b"),
					root + "/a.ts":                          `import "./types/sdk"; import { x } from "client"; export const a = x;`,
					root + "/b.ts":                          `import { x } from "client"; import { v } from "sdk"; export const b = x + v;`,
					tc.helper:                               `export const x = 1;`,
					shim + "/nested/package.json":           `{"name":"inner","version":"1.0.0"}`,
					shim + "/package.json":                  `{"name":"shim-sdk","version":"1.0.0","types":"../../node_modules/sdk/index.d.ts"}`,
					root + "/node_modules/sdk/package.json": `{"name":"sdk","types":"index.d.ts"}`,
					target:                                  `export declare const v: number;`,
				}
				for _, order := range []string{"b", "ba", "ab"} {
					t.Run(order, func(t *testing.T) {
						t.Parallel()
						var plan projectPlan
						for _, id := range order {
							plan.specs = append(plan.specs, projectSpec{
								programCwd:   root,
								tsconfigPath: fmt.Sprintf("%s/tsconfig.%c.json", root, id),
							})
						}
						s := NewSession(newModuleResCountingFS(files))
						set, err := s.executeProjectPlan(plan, true)
						if err != nil {
							t.Fatalf("executeProjectPlan(%s): %v", order, err)
						}
						i := strings.Index(order, "b")
						sf := set.compilerPrograms[i].GetSourceFile(tspath.RootedFilePathFromAbsolute(target))
						if sf == nil {
							t.Fatal("B missing sdk/index.d.ts")
						}
						if names := set.Programs()[i].PackageNamesForSourceFile(sf); len(names) != 0 {
							t.Fatalf("PackageNamesForSourceFile(sdk) = %v, want []", names)
						}
					})
				}
			})
		}
	})

	t.Run("vendor subpath preserves root manifest for PackageId recovery", func(t *testing.T) {
		t.Parallel()

		const root = "/vendor-package-id-recovery"
		const provider = root + "/node_modules/@vendor/sdk"
		const types = provider + "/dist/index.d.ts"
		const tool = provider + "/dist/tool.d.ts"
		const cfg = `{"compilerOptions":{"noLib":true,"module":"esnext","moduleResolution":"bundler","types":[],"typeRoots":["./node_modules/@vendor"]},"files":["%s.ts"]}`
		files := map[string]string{
			root + "/package.json":                  `{"name":"app"}`,
			root + "/tsconfig.a.json":               fmt.Sprintf(cfg, "a"),
			root + "/tsconfig.b.json":               fmt.Sprintf(cfg, "b"),
			root + "/a.ts":                          `import { tool } from "@vendor/sdk/tool"; export const a = tool;`,
			root + "/b.ts":                          `import { tool } from "@vendor/sdk/tool"; import { val } from "sdk"; export const b = tool + val;`,
			provider + "/package.json":              `{"name":"@vendor/sdk","version":"1.0.0","types":"./dist/index.d.ts","exports":{"./tool":"./dist/tool.d.ts",".":"./dist/index.d.ts"}}`,
			provider + "/dist/package.json":         `{"type":"module"}`,
			tool:                                    `export declare const tool: number;`,
			types:                                   `export declare const val: number;`,
			root + "/node_modules/sdk/package.json": `{"name":"sdk","types":"../@vendor/sdk/dist/index.d.ts"}`,
		}

		for _, order := range []string{"b", "ba", "ab"} {
			t.Run(order, func(t *testing.T) {
				t.Parallel()
				var plan projectPlan
				for _, id := range order {
					plan.specs = append(plan.specs, projectSpec{
						programCwd:   root,
						tsconfigPath: fmt.Sprintf("%s/tsconfig.%c.json", root, id),
					})
				}
				s := NewSession(newModuleResCountingFS(files))
				set, err := s.executeProjectPlan(plan, true)
				if err != nil {
					t.Fatalf("executeProjectPlan(%s): %v", order, err)
				}
				i := strings.Index(order, "b")
				b := set.compilerPrograms[i]
				sf := b.GetSourceFile(tspath.RootedFilePathFromAbsolute(types))
				if sf == nil || b.GetSourceFile(tspath.RootedFilePathFromAbsolute(tool)) == nil {
					t.Fatal("B missing dist/index.d.ts or dist/tool.d.ts")
				}
				names := set.Programs()[i].PackageNamesForSourceFile(sf)
				if len(names) != 1 || names[0] != "@vendor/sdk/dist/index.d.ts" {
					t.Fatalf("PackageNamesForSourceFile(dist/index.d.ts) = %v, want [@vendor/sdk/dist/index.d.ts]", names)
				}
			})
		}
	})
}

func TestModuleResolverRetainedPackageJsonEntriesStayLinear(t *testing.T) {
	t.Parallel()

	const n = 128
	files := make(map[string]string, n*3)
	plan := projectPlan{specs: make([]projectSpec, n)}
	for i := range n {
		dir := fmt.Sprintf("/linear-retained/p%d", i)
		files[dir+"/package.json"] = fmt.Sprintf(`{"name":"p%d","version":"1.0.0"}`, i)
		files[dir+"/tsconfig.json"] = `{"compilerOptions":{"moduleResolution":"bundler","noLib":true},"files":["index.ts"]}`
		files[dir+"/index.ts"] = "export const n = 1;"
		plan.specs[i] = projectSpec{programCwd: dir, tsconfigPath: dir + "/tsconfig.json"}
	}

	s := NewSession(newModuleResCountingFS(files))
	set, err := s.executeProjectPlan(plan, true)
	if err != nil {
		t.Fatalf("executeProjectPlan: %v", err)
	}

	total, unrelated := 0, 0
	for i, p := range set.compilerPrograms {
		own := plan.specs[i].programCwd
		count := 0
		hasOwn := false
		p.PackageJsonCacheEntries(func(key tspath.PathKey, entry *packageJSON.InfoCacheEntry) bool {
			if entry.Exists() {
				count++
				total++
				if string(key) != own {
					unrelated++
				} else {
					hasOwn = true
				}
			}
			return true
		})
		if !hasOwn {
			t.Fatalf("p%d missing its own manifest entry", i)
		}
		if count != 1 {
			t.Fatalf("p%d retained %d manifest entries, want 1", i, count)
		}
		if i == 31 || i == 63 || i == 127 {
			want := i + 1
			if total != want || unrelated != 0 {
				t.Fatalf("after %d programs: total=%d unrelated=%d, want total=%d unrelated=0", want, total, unrelated, want)
			}
		}
	}
}

func BenchmarkProgramModuleResolverMultiSubdir(b *testing.B) {
	const dirCount = 64
	const depsPerFile = 8

	tmpDir := b.TempDir()
	if resolved, err := filepath.EvalSymlinks(tmpDir); err == nil {
		tmpDir = resolved
	}
	root := tspath.NormalizePath(tmpDir)
	writeFile := func(rel, content string) {
		full := filepath.Join(tmpDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			b.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			b.Fatal(err)
		}
	}
	writeFile("package.json", `{"name":"app"}`)
	for d := range depsPerFile {
		writeFile(fmt.Sprintf("node_modules/dep-%d/package.json", d), fmt.Sprintf(`{"name":"dep-%d","version":"1.0.0","exports":{".":{"types":"./index.d.ts"}}}`, d))
		writeFile(fmt.Sprintf("node_modules/dep-%d/index.d.ts", d), fmt.Sprintf(`export declare const v%d: number;`, d))
	}
	var imports strings.Builder
	for d := range depsPerFile {
		fmt.Fprintf(&imports, "import { v%d } from \"dep-%d\";\n", d, d)
	}
	imports.WriteString("export const sum = 0")
	for d := range depsPerFile {
		fmt.Fprintf(&imports, " + v%d", d)
	}
	imports.WriteString(";\n")
	srcContent := imports.String()

	filePaths := make([]tspath.RootedFilePath, 0, dirCount)
	fileNames := make([]string, 0, dirCount)
	for d := range dirCount {
		rel := fmt.Sprintf("src/feature%d/sub/index.ts", d)
		writeFile(rel, srcContent)
		filePaths = append(filePaths, tspath.RootedFilePathFromAbsolute(root+"/"+rel))
		fileNames = append(fileNames, fmt.Sprintf("%q", rel))
	}
	writeFile("tsconfig.json", fmt.Sprintf(`{"compilerOptions":{"moduleResolution":"bundler","noLib":true},"files":[%s]}`, strings.Join(fileNames, ",")))

	diskFS := osvfs.FS()
	b.Run("direct-resolve/accelerated", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			r := newProgramModuleResolver(module.ResolverOptions{
				Host:            &testResolutionHost{fs: diskFS, cwd: tspath.RootedDirectoryPathFromAbsolute(root)},
				CompilerOptions: &core.CompilerOptions{ModuleResolution: core.ModuleResolutionKindBundler},
			})
			for _, f := range filePaths {
				for d := range depsPerFile {
					if res, _, err := r.ResolveModuleName(fmt.Sprintf("dep-%d", d), f, core.ResolutionModeESM, nil); err != nil || !res.IsResolved() {
						b.Fatalf("resolve failed: %v %+v", err, res)
					}
				}
			}
		}
	})

	b.Run("direct-resolve/baseline", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			r := module.NewResolver(module.ResolverOptions{
				Host:            &testResolutionHost{fs: diskFS, cwd: tspath.RootedDirectoryPathFromAbsolute(root)},
				CompilerOptions: &core.CompilerOptions{ModuleResolution: core.ModuleResolutionKindBundler},
			})
			for _, f := range filePaths {
				for d := range depsPerFile {
					if res, _, err := r.ResolveModuleName(fmt.Sprintf("dep-%d", d), f, core.ResolutionModeESM, nil); err != nil || !res.IsResolved() {
						b.Fatalf("resolve failed: %v %+v", err, res)
					}
				}
			}
		}
	})
}
