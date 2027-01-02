package loader

// cspell:ignore synctest

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"testing/synctest"
	"time"
	"weak"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tsoptions"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/cachedvfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/iovfs"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	rslintconfig "github.com/web-infra-dev/rslint/internal/config"
	"github.com/web-infra-dev/rslint/internal/config/target"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/testutil/txtarfs"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs/projectfs"
	"github.com/web-infra-dev/rslint/internal/utils/sourcebom"
)

type programMetadataTestFS struct {
	vfs.FS
	mu       sync.Mutex
	contents map[string]string
	reads    map[string]int
}

func newProgramMetadataTestFS(contents map[string]string) *programMetadataTestFS {
	return &programMetadataTestFS{
		FS:       bundled.WrapFS(osvfs.FS()),
		contents: contents,
		reads:    make(map[string]int),
	}
}

func (f *programMetadataTestFS) ReadFile(path tspath.RootedFilePath) (string, bool) {
	key := path.AsString()
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads[key]++
	content, ok := f.contents[key]
	return content, ok
}

func (f *programMetadataTestFS) WriteFile(path tspath.RootedFilePath, content string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.contents[path.AsString()] = content
	return nil
}

func (f *programMetadataTestFS) set(path string, content string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.contents[path] = content
}

func (f *programMetadataTestFS) readCount(path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reads[path]
}

func newProgramMetadataFS(base vfs.FS) *programMetadataFS {
	c := &buildContext{}
	g := c.newGeneration(base, true, nil, nil)
	c.current.Store(g)
	return g.metadata
}

func TestProgramMetadataFSSelectiveExactPathCaching(t *testing.T) {
	const (
		pkg          = "/repo/package.json"
		pkgAlias     = "/repo/./package.json"
		upperPkg     = "/repo/PACKAGE.JSON"
		windowsPkg   = `C:\repo\package.json`
		source       = "/repo/source.ts"
		customConfig = "/repo/config.shared.json"
	)
	base := newProgramMetadataTestFS(map[string]string{
		pkg:          "",
		pkgAlias:     `{"alias":true}`,
		upperPkg:     `{"upper":true}`,
		windowsPkg:   `{"windows":true}`,
		source:       "export const value = 1",
		customConfig: `{"compilerOptions":{}}`,
	})
	fsys := newProgramMetadataFS(base)

	for range 2 {
		if content, ok := fsys.ReadFile(pkg); !ok || content != "" {
			t.Fatalf("empty package.json is a successful cached read: content=%q ok=%v", content, ok)
		}
		if _, ok := fsys.ReadFile(pkgAlias); !ok {
			t.Fatal("expected lexical package.json alias")
		}
		if _, ok := fsys.ReadFile(windowsPkg); !ok {
			t.Fatal("expected Windows-style package.json path")
		}
		if _, ok := fsys.ReadFile(upperPkg); !ok {
			t.Fatal("expected upper-case JSON fixture")
		}
		if _, ok := fsys.ReadFile(source); !ok {
			t.Fatal("expected source fixture")
		}
		if _, ok := fsys.ReadFile(customConfig); !ok {
			t.Fatal("expected unregistered JSON fixture")
		}
	}

	if got := base.readCount(pkg); got != 1 {
		t.Fatalf("package.json read count = %d, want 1", got)
	}
	if got := base.readCount(pkgAlias); got != 1 {
		t.Fatalf("lexical alias must have its own cache key; reads = %d, want 1", got)
	}
	if got := base.readCount(windowsPkg); got != 1 {
		t.Fatalf("Windows package.json read count = %d, want 1", got)
	}
	if got := base.readCount(upperPkg); got != 2 {
		t.Fatalf("non-exact PACKAGE.JSON must bypass cache; reads = %d, want 2", got)
	}
	if got := base.readCount(source); got != 2 {
		t.Fatalf("source reads must bypass metadata cache; reads = %d, want 2", got)
	}
	if got := base.readCount(customConfig); got != 2 {
		t.Fatalf("unregistered JSON reads = %d, want 2", got)
	}

	fsys.registerTSConfig(customConfig)
	for range 2 {
		if _, ok := fsys.ReadFile(customConfig); !ok {
			t.Fatal("expected registered config fixture")
		}
	}
	if got := base.readCount(customConfig); got != 3 {
		t.Fatalf("registered config should snapshot its next successful read; reads = %d, want 3", got)
	}
}

func TestProgramMetadataFSFailureRetryAndWriteInvalidation(t *testing.T) {
	const path = "/repo/package.json"
	base := newProgramMetadataTestFS(map[string]string{})
	fsys := newProgramMetadataFS(base)

	if _, ok := fsys.ReadFile(path); ok {
		t.Fatal("missing package.json unexpectedly succeeded")
	}
	base.set(path, `{"version":1}`)
	if content, ok := fsys.ReadFile(path); !ok || content != `{"version":1}` {
		t.Fatalf("failed read was cached: content=%q ok=%v", content, ok)
	}
	if got := base.readCount(path); got != 2 {
		t.Fatalf("failed reads must be retried; reads = %d, want 2", got)
	}

	if err := fsys.WriteFile(path, `{"version":2}`); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if content, ok := fsys.ReadFile(path); !ok || content != `{"version":2}` {
		t.Fatalf("write did not replace metadata generation: content=%q ok=%v", content, ok)
	}
	if got := base.readCount(path); got != 3 {
		t.Fatalf("post-write read count = %d, want 3", got)
	}
}

type blockingProgramMetadataFS struct {
	vfs.FS
	mu      sync.Mutex
	content string
	reads   int
	entered chan struct{}
	release chan struct{}
}

func (f *blockingProgramMetadataFS) ReadFile(tspath.RootedFilePath) (string, bool) {
	f.mu.Lock()
	f.reads++
	readNumber := f.reads
	content := f.content
	f.mu.Unlock()
	if readNumber == 1 {
		close(f.entered)
		<-f.release
	}
	return content, true
}

func (f *blockingProgramMetadataFS) set(content string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.content = content
}

func (f *blockingProgramMetadataFS) readCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reads
}

func TestProgramMetadataFSConcurrentSingleFlightAndGenerationIsolation(t *testing.T) {
	const path = "/repo/package.json"
	base := &blockingProgramMetadataFS{
		FS:      bundled.WrapFS(osvfs.FS()),
		content: "old",
		entered: make(chan struct{}),
		release: make(chan struct{}),
	}
	fsys := newProgramMetadataFS(base)

	type result struct {
		content string
		ok      bool
	}
	first := make(chan result, 1)
	go func() {
		content, ok := fsys.ReadFile(path)
		first <- result{content: content, ok: ok}
	}()
	<-base.entered

	const waiters = 24
	waiterResults := make(chan result, waiters)
	for range waiters {
		go func() {
			content, ok := fsys.ReadFile(path)
			waiterResults <- result{content: content, ok: ok}
		}()
	}

	// An invalidation does not mutate the captured old generation. A new read
	// can complete against new bytes while the old single-flight is in flight.
	base.set("new")
	fsys.invalidate(false)
	if content, ok := fsys.ReadFile(path); !ok || content != "new" {
		t.Fatalf("new generation read: content=%q ok=%v", content, ok)
	}
	close(base.release)

	if got := <-first; !got.ok || got.content != "old" {
		t.Fatalf("in-flight old generation = %+v, want old successful snapshot", got)
	}
	for range waiters {
		if got := <-waiterResults; !got.ok || (got.content != "old" && got.content != "new") {
			t.Fatalf("concurrent result = %+v", got)
		}
	}
	if got := base.readCount(); got != 2 {
		t.Fatalf("one underlying read per generation = %d, want 2", got)
	}
	if content, _ := fsys.ReadFile(path); content != "new" {
		t.Fatalf("current generation regressed to %q", content)
	}
}

type panickingProgramMetadataFS struct {
	vfs.FS
}

func (f *panickingProgramMetadataFS) ReadFile(tspath.RootedFilePath) (string, bool) {
	panic("metadata read panic")
}

func TestProgramMetadataFSPanicReleasesEntry(t *testing.T) {
	const path = "/repo/package.json"
	fsys := newProgramMetadataFS(&panickingProgramMetadataFS{FS: bundled.WrapFS(osvfs.FS())})
	generation := fsys.generation.Load()
	read := &programMetadataRead{ready: make(chan struct{})}
	generation.entries.Store(path, read)

	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("expected underlying VFS panic")
			}
		}()
		_, _ = fsys.readAndPublish(generation, path, read)
	}()

	select {
	case <-read.ready:
	default:
		t.Fatal("panic stranded concurrent metadata readers")
	}
	if _, loaded := generation.entries.Load(path); loaded {
		t.Fatal("panicking read remained cached")
	}
}

type programReadCountingFS struct {
	vfs.FS
	mu    sync.Mutex
	reads map[string]int
}

func (f *programReadCountingFS) ReadFile(path tspath.RootedFilePath) (string, bool) {
	f.mu.Lock()
	f.reads[path.AsString()]++
	f.mu.Unlock()
	return f.FS.ReadFile(path)
}

func (f *programReadCountingFS) readCount(path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reads[path]
}

func writeProgramBuildFixture(t testing.TB, root string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("MkdirAll(%s): %v", path, err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatalf("WriteFile(%s): %v", path, err)
		}
	}
}

func TestBuildContextMetadataDiscoveryPreservesParallelSourceReuse(t *testing.T) {
	root := tspath.NormalizePath(t.TempDir())
	const config = `{"compilerOptions":{"noLib":true,"noResolve":true},"files":["shared.ts"]}`
	writeProgramBuildFixture(t, root, map[string]string{
		"first.json":  config,
		"second.json": config,
		"shared.ts":   "export const shared = 1;\n",
	})
	baseFS := &programReadCountingFS{
		FS:    bundled.WrapFS(cachedvfs.From(osvfs.FS())),
		reads: make(map[string]int),
	}
	context := newBuildContext(baseFS)
	var configs []*tsoptions.ParsedCommandLine
	for _, name := range []string{"first.json", "second.json"} {
		parsed, err := context.parseConfig(root, tspath.ResolvePath(root, name))
		if err != nil {
			t.Fatalf("parse config %s: %v", name, err)
		}
		if parsed == nil || len(parsed.Errors) != 0 {
			t.Fatalf("metadata discovery did not parse valid config %s", name)
		}
		configs = append(configs, parsed)
	}
	fileName := tspath.ResolvePath(root, "shared.ts")
	if got := baseFS.readCount(fileName); got != 0 {
		t.Fatalf("metadata discovery read source %d times, want 0", got)
	}

	context.enableConcurrentProgramQueries()
	type buildResult struct {
		program *compiler.Program
		err     error
	}
	results := make(chan buildResult, len(configs))
	for _, parsed := range configs {
		go func() {
			program, err := projectfs.CreateProgramFromParsedConfigLenient(true, parsed, context.newCompilerHostWithCache(root))
			results <- buildResult{program: program, err: err}
		}()
	}
	first, second := <-results, <-results
	if first.err != nil || second.err != nil {
		t.Fatalf("build programs: first=%v second=%v", first.err, second.err)
	}
	firstSource, secondSource := first.program.GetSourceFile(tspath.RootedFilePathFromAbsolute(fileName)), second.program.GetSourceFile(tspath.RootedFilePathFromAbsolute(fileName))
	if firstSource == nil || secondSource == nil {
		t.Fatal("shared source must be present in both Programs")
	}
	if firstSource != secondSource {
		t.Fatal("identical sources and parse options must reuse the AST across Programs")
	}
	if got := baseFS.readCount(fileName); got != 1 {
		t.Fatalf("source reads after metadata discovery and parallel construction = %d, want 1", got)
	}
}

func TestBuildContextSharesExtendedConfigWithoutFreezingConfigDir(t *testing.T) {
	root := t.TempDir()
	writeProgramBuildFixture(t, root, map[string]string{
		"tsconfig.base.json": `{
			"compilerOptions": {
				"paths": { "@pkg/*": ["${configDir}/src/*"] }
			},
			"excludes": ["generated"]
		}`,
		"packages/a/tsconfig.json": `{"extends":"../../tsconfig.base.json","files":[]}`,
		"packages/b/tsconfig.json": `{"extends":"../../tsconfig.base.json","files":[]}`,
	})

	baseFS := &programReadCountingFS{
		FS:    bundled.WrapFS(cachedvfs.From(osvfs.FS())),
		reads: make(map[string]int),
	}
	context := newBuildContext(baseFS)
	configA, err := context.parseConfig(root, filepath.Join(root, "packages/a/tsconfig.json"))
	if err != nil {
		t.Fatalf("parse config A: %v", err)
	}
	configB, err := context.parseConfig(root, filepath.Join(root, "packages/b/tsconfig.json"))
	if err != nil {
		t.Fatalf("parse config B: %v", err)
	}

	basePath := tspath.NormalizePath(filepath.Join(root, "tsconfig.base.json"))
	if got := baseFS.readCount(basePath); got != 1 {
		t.Fatalf("shared extended config reads = %d, want 1", got)
	}
	if len(configA.Errors) == 0 || len(configB.Errors) == 0 {
		t.Fatalf("extended-config diagnostics must survive cache hits: A=%d B=%d", len(configA.Errors), len(configB.Errors))
	}
	wantA := tspath.NormalizePath(filepath.Join(root, "packages/a/src/*"))
	wantB := tspath.NormalizePath(filepath.Join(root, "packages/b/src/*"))
	if got := configA.CompilerOptions().Paths.GetOrZero("@pkg/*"); len(got) != 1 || got[0] != wantA {
		t.Fatalf("config A ${configDir} paths = %v, want [%s]", got, wantA)
	}
	if got := configB.CompilerOptions().Paths.GetOrZero("@pkg/*"); len(got) != 1 || got[0] != wantB {
		t.Fatalf("config B ${configDir} paths = %v, want [%s]", got, wantB)
	}
}

func TestBuildContextExtendedConfigCrossCycleDoesNotDeadlock(t *testing.T) {
	root := t.TempDir()
	writeProgramBuildFixture(t, root, map[string]string{
		"root-a.json": `{"extends":"./a.json","files":[]}`,
		"root-b.json": `{"extends":"./b.json","files":[]}`,
		"a.json":      `{"extends":"./b.json"}`,
		"b.json":      `{"extends":"./a.json"}`,
	})

	context := newBuildContext(bundled.WrapFS(cachedvfs.From(osvfs.FS())))
	parse := func(name string, done chan<- struct{}) {
		host := context.newCompilerHostWithCache(root)
		context.registerTSConfig(filepath.Join(root, name))
		_, _ = tsoptions.GetParsedCommandLineOfConfigFile(
			tspath.RootedFilePathFromAbsolute(tspath.NormalizePath(filepath.Join(root, name))),
			nil,
			nil,
			tsoptions.NewDefaultParseConfigHost(host.FS()),
			context.extendedConfigCacheInterface(),
		)
		done <- struct{}{}
	}

	done := make(chan struct{}, 2)
	go parse("root-a.json", done)
	go parse("root-b.json", done)
	for range 2 {
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("concurrent cross-cycle config parsing deadlocked")
		}
	}
}

func TestBuildContextRegistersAndSharesProjectReferenceReads(t *testing.T) {
	root := t.TempDir()
	writeProgramBuildFixture(t, root, map[string]string{
		"root-a.json": `{
			"files":["a.ts"],
			"references":[{"path":"./shared"}]
		}`,
		"root-b.json": `{
			"files":["b.ts"],
			"references":[{"path":"./shared"}]
		}`,
		"a.ts":                 "export const a = 1",
		"b.ts":                 "export const b = 1",
		"shared/tsconfig.json": `{"compilerOptions":{"composite":true},"files":["index.ts"]}`,
		"shared/index.ts":      "export const shared = 1",
	})

	baseFS := &programReadCountingFS{
		FS:    bundled.WrapFS(cachedvfs.From(osvfs.FS())),
		reads: make(map[string]int),
	}
	context := newBuildContext(baseFS)
	if _, err := context.createProjectProgram(true, root, filepath.Join(root, "root-a.json")); err != nil {
		t.Fatalf("create root A Program: %v", err)
	}
	if _, err := context.createProjectProgram(true, root, filepath.Join(root, "root-b.json")); err != nil {
		t.Fatalf("create root B Program: %v", err)
	}

	referencePath := tspath.NormalizePath(filepath.Join(root, "shared/tsconfig.json"))
	if got := baseFS.readCount(referencePath); got != 1 {
		t.Fatalf("shared project-reference config reads = %d, want 1", got)
	}
}

func TestBuildContextWriteInvalidatesExtendedConfigGeneration(t *testing.T) {
	root := t.TempDir()
	writeProgramBuildFixture(t, root, map[string]string{
		"base.json": `{"compilerOptions":{"strict":true}}`,
		"a.json":    `{"extends":"./base.json","files":[]}`,
		"b.json":    `{"extends":"./base.json","files":[]}`,
	})

	context := newBuildContext(bundled.WrapFS(cachedvfs.From(osvfs.FS())))
	before, err := context.parseConfig(root, filepath.Join(root, "a.json"))
	if err != nil {
		t.Fatalf("parse config before write: %v", err)
	}
	if got := before.CompilerOptions().Strict; got != core.TSTrue {
		t.Fatalf("strict before write = %v, want true", got)
	}

	basePath := tspath.NormalizePath(filepath.Join(root, "base.json"))
	if err := context.FS().WriteFile(tspath.RootedFilePathFromAbsolute(basePath), `{"compilerOptions":{"strict":false}}`); err != nil {
		t.Fatalf("write extended config: %v", err)
	}
	after, err := context.parseConfig(root, filepath.Join(root, "b.json"))
	if err != nil {
		t.Fatalf("parse config after write: %v", err)
	}
	if got := after.CompilerOptions().Strict; got != core.TSFalse {
		t.Fatalf("strict after write = %v, want false", got)
	}
}

func TestBuildContextRequestIsolationAndEscapeHatch(t *testing.T) {
	t.Setenv("RSLINT_DISABLE_PROGRAM_METADATA_CACHE", "")
	const path = "/repo/package.json"
	base := newProgramMetadataTestFS(map[string]string{path: "first"})
	first := newBuildContext(base)
	if content, _ := first.FS().ReadFile(path); content != "first" {
		t.Fatalf("first request read %q", content)
	}
	base.set(path, "second")
	second := newBuildContext(base)
	if content, _ := second.FS().ReadFile(path); content != "second" {
		t.Fatalf("second request inherited stale metadata %q", content)
	}
	if content, _ := first.FS().ReadFile(path); content != "first" {
		t.Fatalf("first request snapshot changed to %q", content)
	}

	t.Setenv("RSLINT_DISABLE_PROGRAM_METADATA_CACHE", "1")
	disabled := newBuildContext(base)
	if disabled.FS() != vfs.FS(base) {
		t.Fatal("escape hatch must preserve the exact caller VFS")
	}
	if disabled.current.Load().metadata != nil || disabled.extendedConfigCacheInterface() != nil {
		t.Fatal("escape hatch left metadata caches enabled")
	}
	disabled.enableConcurrentProgramQueries()
	if hostFS := disabled.newCompilerHostWithCache("/").FS(); hostFS != disabled.FS() {
		t.Fatal("escape hatch enabled the parallel Program VFS")
	}

	root := t.TempDir()
	writeProgramBuildFixture(t, root, map[string]string{
		"base.json":     `{"compilerOptions":{"strict":true}}`,
		"tsconfig.json": `{"extends":"./base.json","files":[]}`,
	})
	disabled = newBuildContext(bundled.WrapFS(cachedvfs.From(osvfs.FS())))
	if _, err := disabled.createProjectProgram(true, root, filepath.Join(root, "tsconfig.json")); err != nil {
		t.Fatalf("escape hatch must preserve upstream extends parsing: %v", err)
	}
}

func TestBuildContextScopesParallelFSToCompilerHosts(t *testing.T) {
	base := bundled.WrapFS(cachedvfs.From(osvfs.FS()))

	serial := newBuildContext(base)
	if hostFS := serial.newCompilerHostWithCache("/").FS(); hostFS != serial.FS() {
		t.Fatal("serial compiler host did not retain the context VFS")
	}

	parallel := newBuildContext(base)
	logicalFS := parallel.FS()
	parallel.enableConcurrentProgramQueries()
	firstHostFS := parallel.newCompilerHostWithCache("/").FS()
	parallel.enableConcurrentProgramQueries()
	secondHostFS := parallel.newCompilerHostWithCache("/").FS()
	if parallel.FS() != logicalFS {
		t.Fatal("parallel activation changed the context's non-Program VFS")
	}
	if firstHostFS != secondHostFS {
		t.Fatal("parallel compiler hosts did not share one stable VFS view")
	}
	programFS, ok := firstHostFS.(*parallelProgramFS)
	if !ok {
		t.Fatalf("parallel compiler host FS has type %T", firstHostFS)
	}
	if programFS.programMetadataFS != logicalFS {
		t.Fatal("parallel compiler VFS does not delegate to the context VFS")
	}
}

func TestBuildContextPreservesBOMSourceThroughVFSWrappers(t *testing.T) {
	t.Parallel()

	directory := t.TempDir()
	fileName := tspath.NormalizePath(filepath.Join(directory, "marked.ts"))
	if err := os.WriteFile(fileName, []byte("\uFEFFlet a = 1;\n"), 0o644); err != nil {
		t.Fatalf("write marked source: %v", err)
	}
	overlay := hostfs.NewOverlayVFS(osvfs.FS(), map[string]string{
		fileName: "let a = 1;\n",
	})
	metadata := newProgramMetadataFS(overlay)
	parallel := metadata.enableParallel()

	for name, fsys := range map[string]sourcebom.BOMSource{
		"programMetadataFS": metadata,
		"parallelProgramFS": parallel,
	} {
		if has, err := fsys.ReadSourceBOM(fileName); has || err != nil {
			t.Errorf("%s returned (%t, %v) for unmarked overlay content", name, has, err)
		}
	}
	if parallel.SourceSnapshotFS() != metadata {
		t.Fatal("parallelProgramFS.SourceSnapshotFS did not unwrap to the metadata VFS")
	}
	cache := projectfs.NewParseCache()
	hostA := projectfs.WithParseCache(compiler.NewCompilerHost(metadata, bundled.LibPath(), nil, nil, nil), cache)
	hostB := projectfs.WithParseCache(compiler.NewCompilerHost(parallel, bundled.LibPath(), nil, nil, nil), cache)
	if hostA == nil || hostB == nil {
		t.Fatal("expected caching compiler hosts")
	}
	text, ok := cache.ReadSourceText(parallel, fileName)
	if !ok || text != "let a = 1;\n" {
		t.Fatalf("ParseCache.ReadSourceText through parallelProgramFS = (%q, %v)", text, ok)
	}
}

func TestProgramMetadataFSWarmHitZeroAllocsAndPanicRetry(t *testing.T) {
	const (
		pkgPath      = tspath.RootedFilePath("/repo/package.json")
		emptyPkgPath = tspath.RootedFilePath("/repo/empty/package.json")
		configPath   = tspath.RootedFilePath("/repo/tsconfig.base.json")
	)
	base := newProgramMetadataTestFS(map[string]string{
		pkgPath.AsString():      `{"name":"pkg"}`,
		emptyPkgPath.AsString(): "",
		configPath.AsString():   `{"compilerOptions":{"strict":true}}`,
	})
	fsys := newProgramMetadataFS(base)
	fsys.registerTSConfig(configPath.AsString())

	for _, p := range []tspath.RootedFilePath{pkgPath, emptyPkgPath, configPath} {
		if _, ok := fsys.ReadFile(p); !ok {
			t.Fatalf("cold ReadFile(%q) failed", p)
		}
	}
	generation := fsys.generation.Load()
	for _, p := range []tspath.RootedFilePath{pkgPath, emptyPkgPath, configPath} {
		entry, ok := generation.entries.Load(p.AsString())
		if !ok {
			t.Fatalf("missing cached entry for %q", p)
		}
		if _, isString := entry.(string); !isString {
			t.Fatalf("completed metadata entry for %q has type %T, want string", p, entry)
		}
	}

	if allocs := testing.AllocsPerRun(100, func() {
		if content, ok := fsys.ReadFile(pkgPath); !ok || content != `{"name":"pkg"}` {
			t.Fatalf("warm ReadFile(%q) = (%q, %v)", pkgPath, content, ok)
		}
		if content, ok := fsys.ReadFile(emptyPkgPath); !ok || content != "" {
			t.Fatalf("warm ReadFile(%q) = (%q, %v)", emptyPkgPath, content, ok)
		}
		if content, ok := fsys.ReadFile(configPath); !ok || content == "" {
			t.Fatalf("warm ReadFile(%q) = (%q, %v)", configPath, content, ok)
		}
	}); allocs != 0 {
		t.Fatalf("warm programMetadataFS.ReadFile allocated %.0f times, want 0", allocs)
	}

	// Verify a concurrent waiter retries cleanly when an in-flight owner panics.
	synctest.Test(t, func(t *testing.T) {
		var (
			mu       sync.Mutex
			attempts int
			entered  = make(chan struct{})
			panicNow = make(chan struct{})
		)
		flaky := &parallelProgramTestFS{
			FS: bundled.WrapFS(osvfs.FS()),
			readFile: func(tspath.RootedFilePath) (string, bool) {
				mu.Lock()
				attempts++
				n := attempts
				mu.Unlock()
				if n == 1 {
					close(entered)
					<-panicNow
					panic("injected read panic")
				}
				return `{"recovered":true}`, true
			},
		}
		retryFS := newProgramMetadataFS(flaky)
		ownerDone := make(chan any, 1)
		go func() {
			defer func() { ownerDone <- recover() }()
			_, _ = retryFS.ReadFile(pkgPath)
		}()
		<-entered

		waiterRes := make(chan string, 1)
		go func() {
			content, ok := retryFS.ReadFile(pkgPath)
			if ok {
				waiterRes <- content
			} else {
				waiterRes <- ""
			}
		}()
		synctest.Wait()
		close(panicNow)
		if got := <-ownerDone; got != "injected read panic" {
			t.Fatalf("owner panic = %v", got)
		}
		if got := <-waiterRes; got != `{"recovered":true}` {
			t.Fatalf("waiter retry result = %q, want recovered JSON", got)
		}
	})
}

func TestSessionPreservesParallelFSCacheOnReleaseAndRotatesOnInvalidate(t *testing.T) {
	dir := tspath.NormalizePath(t.TempDir())
	fileA := tspath.ResolvePath(dir, "a.ts")
	probe := tspath.ResolvePath(dir, "probe.ts")
	writeProgramBuildFixture(t, dir, map[string]string{
		"a.json": `{"compilerOptions":{"noLib":true},"files":["a.ts"]}`,
		"b.json": `{"compilerOptions":{"noLib":true},"files":["b.ts"]}`,
		"a.ts":   "export const a = 1;\n",
		"b.ts":   "export const b = 2;\n",
	})

	var (
		fileExistsCalls int
		realpathCalls   int
		mu              sync.Mutex
	)
	counting := &parallelProgramTestFS{
		FS: bundled.WrapFS(osvfs.FS()),
		fileExists: func(p tspath.RootedFilePath) bool {
			if p.AsString() == probe {
				mu.Lock()
				fileExistsCalls++
				mu.Unlock()
			}
			return osvfs.FS().FileExists(p)
		},
		realpath: func(p tspath.RootedPath) tspath.RootedPath {
			if p.AsString() == probe {
				mu.Lock()
				realpathCalls++
				mu.Unlock()
			}
			return osvfs.FS().Realpath(p)
		},
	}

	session := NewSession(counting)
	session.context.enableConcurrentProgramQueries()
	hostFSBefore := session.context.compilerFS()
	rootedProbeFile := tspath.RootedFilePathFromAbsolute(probe)
	rootedProbePath := tspath.RootedPathFromAbsolute(probe)

	if hostFSBefore.FileExists(rootedProbeFile) {
		t.Fatal("probe unexpectedly existed before creation")
	}
	if hostFSBefore.FileExists(rootedProbeFile) {
		t.Fatal("cached probe unexpectedly existed")
	}
	initialProbeRealpath := hostFSBefore.Realpath(rootedProbePath)
	if got := hostFSBefore.Realpath(rootedProbePath); got != initialProbeRealpath {
		t.Fatalf("warm Realpath = %q, want %q", got, initialProbeRealpath)
	}

	mu.Lock()
	if fileExistsCalls != 1 || realpathCalls != 1 {
		mu.Unlock()
		t.Fatalf("warm parallelFS did not coalesce/cache probe: fileExists=%d realpath=%d", fileExistsCalls, realpathCalls)
	}
	mu.Unlock()

	if err := os.WriteFile(probe, []byte("export const probe = 1;\n"), 0o644); err != nil {
		t.Fatalf("create probe: %v", err)
	}
	if text, ok := session.ReadSnapshotFile(fileA); !ok || text != "export const a = 1;\n" {
		t.Fatalf("ReadSnapshotFile(a.ts) = (%q, %v)", text, ok)
	}
	if err := os.WriteFile(fileA, []byte("export const a = 99;\n"), 0o644); err != nil {
		t.Fatalf("update a.ts: %v", err)
	}

	// ReleaseBuildCache drops only AST construction references; published
	// Programs and rules continue observing the active source generation's
	// frozen source text, existence, and Realpath snapshots.
	session.ReleaseBuildCache()
	hostFSAfterRelease := session.context.compilerFS()
	if hostFSAfterRelease != hostFSBefore {
		t.Fatal("ReleaseBuildCache changed compilerFS pointer identity")
	}
	if hostFSAfterRelease.FileExists(rootedProbeFile) {
		t.Fatal("ReleaseBuildCache rotated parallelFS existence cache within the same source generation")
	}
	if got := hostFSAfterRelease.Realpath(rootedProbePath); got != initialProbeRealpath {
		t.Fatalf("ReleaseBuildCache rotated parallelFS realpathCache within the same source generation: got %q, want %q", got, initialProbeRealpath)
	}
	mu.Lock()
	if fileExistsCalls != 1 || realpathCalls != 1 {
		mu.Unlock()
		t.Fatalf("ReleaseBuildCache triggered fresh underlying queries: fileExists=%d realpath=%d", fileExistsCalls, realpathCalls)
	}
	mu.Unlock()
	if text, ok := session.ReadSnapshotFile(fileA); !ok || text != "export const a = 1;\n" {
		t.Fatalf("ReleaseBuildCache invalidated frozen source snapshot: (%q, %v)", text, ok)
	}

	// InvalidateSourceSnapshots keeps the already-published parallelProgramFS
	// snapshot immutable for existing Programs while giving future compiler
	// hosts on the Session a fresh parallelProgramFS instance.
	session.InvalidateSourceSnapshots()
	if hostFSBefore.FileExists(rootedProbeFile) {
		t.Fatal("InvalidateSourceSnapshots mutated an already-published parallelFS existence snapshot")
	}
	if got := hostFSBefore.Realpath(rootedProbePath); got != initialProbeRealpath {
		t.Fatalf("InvalidateSourceSnapshots mutated an already-published parallelFS realpath snapshot: got %q, want %q", got, initialProbeRealpath)
	}

	hostFSAfterInvalidate := session.context.compilerFS()
	if hostFSAfterInvalidate == hostFSBefore {
		t.Fatal("InvalidateSourceSnapshots did not install a fresh parallelFS instance for future builds")
	}
	if !hostFSAfterInvalidate.FileExists(rootedProbeFile) {
		t.Fatal("InvalidateSourceSnapshots did not expose disk updates on the new parallelFS instance")
	}
	_ = hostFSAfterInvalidate.Realpath(rootedProbePath)
	mu.Lock()
	if fileExistsCalls != 2 || realpathCalls != 2 {
		mu.Unlock()
		t.Fatalf("InvalidateSourceSnapshots did not re-query underlying FS on new parallelFS: fileExists=%d realpath=%d", fileExistsCalls, realpathCalls)
	}
	mu.Unlock()
	if text, ok := session.ReadSnapshotFile(fileA); !ok || text != "export const a = 99;\n" {
		t.Fatalf("InvalidateSourceSnapshots did not refresh source snapshot: (%q, %v)", text, ok)
	}
}

func TestSessionSnapshotWithValueFilesystem(t *testing.T) {
	root := tspath.NormalizePath(t.TempDir())
	path := tspath.ResolvePath(root, "file.ts")
	writeProgramBuildFixture(t, root, map[string]string{"file.ts": "one"})
	session := NewSession(struct{ vfs.FS }{osvfs.FS()})
	check := func(want string) {
		t.Helper()
		if text, ok := session.ReadSnapshotFile(path); !ok || text != want {
			t.Fatalf("ReadSnapshotFile = (%q, %v), want %q", text, ok, want)
		}
	}
	check("one")
	readOriginal := session.SnapshotReader()
	writeProgramBuildFixture(t, root, map[string]string{"file.ts": "two"})
	check("one")
	session.InvalidateSourceSnapshots()
	check("two")
	if text, ok := readOriginal(path); !ok || text != "one" {
		t.Fatalf("original snapshot read (%q, %v) after advancing the Session", text, ok)
	}
}

func TestSessionMutationsInvalidateCompilerParallelFSAndRefreshExtends(t *testing.T) {
	previousGOMAXPROCS := runtime.GOMAXPROCS(max(2, runtime.GOMAXPROCS(0)))
	t.Cleanup(func() {
		runtime.GOMAXPROCS(previousGOMAXPROCS)
	})

	root := tspath.NormalizePath(t.TempDir())
	writeProgramBuildFixture(t, root, map[string]string{
		"a.json": `{"extends":"./shared","compilerOptions":{"noLib":true},"files":["a.ts"]}`,
		"b.json": `{"compilerOptions":{"noLib":true},"files":["b.ts"]}`,
		"a.ts":   "export const a = 1;\n",
		"b.ts":   "export const b = 1;\n",
	})
	session := NewSession(bundled.WrapFS(osvfs.FS()))
	request := ProjectBuildRequest{
		Configs: map[string]rslintconfig.RslintConfig{root: projectConfig("./a.json", "./b.json")},
		Scope:   AllDeclared,
	}
	initial, err := session.BuildProjects(request)
	if err != nil {
		t.Fatal(err)
	}
	if initial.Len() != 2 || initial.Programs()[0].Options().Strict == core.TSTrue {
		t.Fatal("expected two projects with strict absent from the first project")
	}

	shared := tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(root, "shared.json"))
	sharedPath := tspath.RootedPathFromAbsolute(tspath.ResolvePath(root, "shared.json"))
	if err := session.FS().WriteFile(shared, `{"compilerOptions":{"strict":true}}`); err != nil {
		t.Fatal(err)
	}
	if !session.FS().FileExists(shared) {
		t.Fatal("session write did not create shared.json")
	}
	rebuilt, err := session.BuildProjects(request)
	if err != nil {
		t.Fatal(err)
	}
	compilerFS := rebuilt.Programs()[0].FS()
	if rebuilt.Programs()[0].Options().Strict != core.TSTrue {
		t.Fatalf("rebuilt a.json ignored strict=true in shared.json; compiler FileExists = %t", compilerFS.FileExists(shared))
	}

	// Verify AppendFile, Chtimes, and Remove through Session.FS() also rotate parallelFS.
	initialStat := compilerFS.Stat(sharedPath)
	if initialStat == nil {
		t.Fatal("expected Stat on shared.json")
	}
	updatedMtime := initialStat.ModTime().Add(2 * time.Hour).Truncate(time.Second)
	if err := session.FS().Chtimes(sharedPath, updatedMtime, updatedMtime); err != nil {
		t.Fatalf("Session.FS().Chtimes: %v", err)
	}
	if got := compilerFS.Stat(sharedPath); got == nil || !got.ModTime().Equal(updatedMtime) {
		t.Fatalf("Session.FS().Chtimes did not refresh compiler Stat ModTime: got %v, want %v", got, updatedMtime)
	}

	note := tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(root, "note.txt"))
	if compilerFS.FileExists(note) {
		t.Fatal("note.txt unexpectedly existed before AppendFile")
	}
	if err := session.FS().AppendFile(note, "hello"); err != nil {
		t.Fatalf("Session.FS().AppendFile: %v", err)
	}
	if !compilerFS.FileExists(note) {
		t.Fatal("Session.FS().AppendFile did not invalidate compiler negative FileExists cache")
	}
	if err := session.FS().Remove(tspath.RootedPathFromAbsolute(tspath.ResolvePath(root, "note.txt"))); err != nil {
		t.Fatalf("Session.FS().Remove: %v", err)
	}
	if compilerFS.FileExists(note) {
		t.Fatal("Session.FS().Remove did not invalidate compiler positive FileExists cache")
	}
}

func TestSessionChtimesPreservesMetadataAndExtendedConfigSnapshots(t *testing.T) {
	for _, tc := range []struct {
		name         string
		externalEdit bool
	}{
		{name: "unchanged", externalEdit: false},
		{name: "external-edit", externalEdit: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := tspath.NormalizePath(t.TempDir())
			writeProgramBuildFixture(t, root, map[string]string{
				"a.json":      `{"extends":"./shared.json","compilerOptions":{"noLib":true},"files":["a.ts"]}`,
				"shared.json": `{"compilerOptions":{"strict":false}}`,
				"a.ts":        "export const a = 1;\n",
				"marker":      "",
			})
			sharedConfig := tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(root, "shared.json"))
			var sharedReads atomic.Int32
			cachedDisk := projectfs.NewCachedDiskFS()
			base := &parallelProgramTestFS{
				FS: cachedDisk,
				readFile: func(p tspath.RootedFilePath) (string, bool) {
					if p == sharedConfig {
						sharedReads.Add(1)
					}
					return cachedDisk.ReadFile(p)
				},
			}
			session := NewSession(base)
			request := ProjectBuildRequest{
				Configs:        map[string]rslintconfig.RslintConfig{root: projectConfig("./a.json")},
				Scope:          AllDeclared,
				SingleThreaded: true,
			}
			build := func() core.Tristate {
				t.Helper()
				set, err := session.BuildProjects(request)
				if err != nil || set.Len() != 1 {
					t.Fatalf("expected one project: got %d, err %v", set.Len(), err)
				}
				return set.Programs()[0].Options().Strict
			}

			if got := build(); got != core.TSFalse {
				t.Fatalf("initial strict = %v, want false", got)
			}
			before := sharedReads.Load()
			if before != 1 {
				t.Fatalf("initial shared.json reads = %d, want 1", before)
			}
			if tc.externalEdit {
				if err := os.WriteFile(filepath.FromSlash(sharedConfig.AsString()), []byte(`{"compilerOptions":{"strict":true}}`), 0o644); err != nil {
					t.Fatal(err)
				}
				if got := build(); got != core.TSFalse || sharedReads.Load() != before {
					t.Fatalf("config snapshot changed before Chtimes: strict=%v reads=%d", got, sharedReads.Load())
				}
			}

			now := time.Now().Truncate(time.Second)
			marker := tspath.RootedPathFromAbsolute(tspath.ResolvePath(root, "marker"))
			if err := session.FS().Chtimes(marker, now, now); err != nil {
				t.Fatalf("Session.FS().Chtimes: %v", err)
			}
			if got := build(); got != core.TSFalse || sharedReads.Load() != before {
				t.Fatalf("Chtimes reloaded shared.json: reads=%d (want %d), strict=%v (want false)", sharedReads.Load(), before, got)
			}
		})
	}
}

func buildTwoProjectSessionForMutationTest(t *testing.T, root string, base vfs.FS) (*Session, *lintprogram.Program) {
	t.Helper()
	previous := runtime.GOMAXPROCS(max(2, runtime.GOMAXPROCS(0)))
	t.Cleanup(func() {
		runtime.GOMAXPROCS(previous)
	})
	writeProgramBuildFixture(t, root, map[string]string{
		"a.json": `{"compilerOptions":{"noLib":true},"files":["a.ts"]}`,
		"b.json": `{"compilerOptions":{"noLib":true},"files":["b.ts"]}`,
		"b.ts":   "export const b = 1;\n",
	})
	session := NewSession(base)
	set, err := session.BuildProjects(ProjectBuildRequest{
		Configs: map[string]rslintconfig.RslintConfig{root: projectConfig("a.json", "b.json")},
		Scope:   AllDeclared,
	})
	if err != nil || set.Len() != 2 {
		t.Fatalf("BuildProjects returned %d Programs, err %v", set.Len(), err)
	}
	entry := tspath.ResolvePath(root, "a.ts")
	for _, p := range set.Programs() {
		if p.GetSourceFile(entry) != nil {
			return session, p
		}
	}
	t.Fatalf("no Program contains %s", entry)
	return nil, nil
}

func TestProgramFSWriteAcrossSnapshotRotation(t *testing.T) {
	t.Run("retained overlay writes to the active base", func(t *testing.T) {
		root := tspath.NormalizePath(t.TempDir())
		path := tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(root, "created.ts"))
		disk := projectfs.NewCachedDiskFS()
		parent := NewSession(disk)
		writer := parent.WithOverlay(hostfs.NewTypedOverlayVFS(disk, nil)).FS()
		parent.InvalidateSourceSnapshots()
		if parent.FS().FileExists(path) {
			t.Fatal("file already exists")
		}
		if err := writer.WriteFile(path, "export {};"); err != nil {
			t.Fatal(err)
		}
		if !parent.FS().FileExists(path) {
			t.Fatal("active base retained a missing file after an overlay write")
		}
	})

	for _, rotateAt := range []string{"before-write", "during-write"} {
		t.Run(rotateAt, func(t *testing.T) {
			root := tspath.NormalizePath(t.TempDir())
			writeProgramBuildFixture(t, root, map[string]string{"a.ts": "export const a = 1;\n"})
			file := tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(root, "created.ts"))
			entered := make(chan struct{})
			release := make(chan struct{})
			wrappedOS := bundled.WrapFS(osvfs.FS())
			disk := &parallelProgramTestFS{
				FS: wrappedOS,
				writeFile: func(path tspath.RootedFilePath, content string) error {
					if path == file {
						close(entered)
						<-release
					}
					return wrappedOS.WriteFile(path, content)
				},
			}
			session, published := buildTwoProjectSessionForMutationTest(t, root, projectfs.CachedFS(disk))
			session.EnableASTReuse()
			writer := published.FS()
			if rotateAt == "before-write" {
				session.InvalidateSourceSnapshots()
			}
			done := make(chan error, 1)
			go func() {
				done <- writer.WriteFile(file, "export const created = 1;\n")
			}()
			<-entered
			if rotateAt == "during-write" {
				session.InvalidateSourceSnapshots()
			}
			existedBefore := writer.FileExists(file) || session.context.compilerFS().FileExists(file)
			close(release)
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if existedBefore || !session.FS().FileExists(file) || !session.context.compilerFS().FileExists(file) {
				t.Fatalf("expected created.ts to appear after write: existedBefore=%t session=%t activeCompiler=%t",
					existedBefore, session.FS().FileExists(file), session.context.compilerFS().FileExists(file))
			}
			text, ok := writer.ReadFile(file)
			if !ok || text != "export const created = 1;\n" {
				t.Fatalf("reading back the write returned (%q, %t)", text, ok)
			}
			if !writer.FileExists(file) {
				t.Fatalf("writing Program filesystem read back %q but FileExists still returned false", text)
			}
		})
	}
}

func TestChtimesPreservesOverlayByResolvedPath(t *testing.T) {
	previous := runtime.GOMAXPROCS(max(2, runtime.GOMAXPROCS(0)))
	t.Cleanup(func() { runtime.GOMAXPROCS(previous) })
	for _, mode := range []string{"serial", "parallel"} {
		t.Run(mode, func(t *testing.T) {
			root := tspath.NormalizePath(t.TempDir())
			writeProgramBuildFixture(t, root, map[string]string{
				"a.json":    `{"compilerOptions":{"noLib":true},"files":["a.ts"]}`,
				"b.json":    `{"compilerOptions":{"noLib":true},"files":["b.ts"]}`,
				"a.ts":      `export {value} from "./linked/dep";`,
				"b.ts":      "export {};",
				"v1/dep.ts": "export const value = 0;",
				"v2/dep.ts": "export const value = 2;",
				"marker":    "",
			})
			link := filepath.FromSlash(tspath.ResolvePath(root, "linked"))
			if err := os.Symlink("v1", link); err != nil {
				t.Skipf("symlink unavailable: %v", err)
			}
			disk := projectfs.NewCachedDiskFS()
			path := tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(root, "linked/dep.ts"))
			first := disk.Realpath(path.AsPath())
			const buffer = "export const value = 1;"
			session := NewSession(hostfs.NewOverlayVFS(disk, map[string]string{first.AsString(): sourcebom.BOM + buffer}))
			markerFile := tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(root, "marker"))
			touchOther := func() {
				t.Helper()
				if err := session.FS().WriteFile(markerFile, "changed"); err != nil {
					t.Fatal(err)
				}
			}
			// A write before or after this generation must not disable its path cache.
			touchOther()
			session.InvalidateSourceSnapshots()
			req := ProjectBuildRequest{
				Configs: map[string]rslintconfig.RslintConfig{root: projectConfig("a.json", "b.json")},
				Scope:   AllDeclared, SingleThreaded: mode == "serial",
			}
			projects, err := session.BuildProjects(req)
			if err != nil || projects.Len() != 2 {
				t.Fatalf("expected two projects, err %v", err)
			}
			view := projects.Programs()[0].FS()
			check := func() {
				t.Helper()
				text, ok := view.ReadFile(path)
				bom, err := sourcebom.ReadSourceBOM(view, path.AsString())
				if got := view.Realpath(path.AsPath()); got != first || !ok || text != buffer || !bom || err != nil {
					t.Fatalf("overlay path=%s text=%q BOM=%v err=%v", got, text, bom, err)
				}
			}
			check()
			if err := os.Remove(link); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("v2", link); err != nil {
				t.Fatal(err)
			}
			now := time.Now()
			if err := session.FS().Chtimes(markerFile.AsPath(), now, now); err != nil {
				t.Fatal(err)
			}
			check()
			session.InvalidateSourceSnapshots()
			if text, ok := session.ReadSnapshotFile(path.AsString()); !ok || text != "export const value = 2;" {
				t.Fatalf("next generation read (%q,%v) through the previous alias", text, ok)
			}
			check()
			touchOther()
			check()
		})
	}
}

func TestRetainedProgramWriteInvalidatesActiveBOM(t *testing.T) {
	for _, disabled := range []string{"", "1"} {
		t.Run("disableMetadata="+disabled, func(t *testing.T) {
			t.Setenv("RSLINT_DISABLE_PROGRAM_METADATA_CACHE", disabled)
			verifyRetainedProgramWriteInvalidatesActiveBOM(t)
		})
	}
}

func verifyRetainedProgramWriteInvalidatesActiveBOM(t *testing.T) {
	root := tspath.NormalizePath(t.TempDir())
	writeProgramBuildFixture(t, root, map[string]string{"file.ts": sourcebom.BOM + "export {};"})
	path := tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(root, "file.ts"))
	frozen, err := WithFrozenIO(projectfs.NewCachedDiskFS(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	session := NewSession(hostfs.NewOverlayVFS(frozen, nil))
	writer := session.FS()
	session.InvalidateSourceSnapshots()
	active := session.FS()
	if _, ok := active.ReadFile(path); !ok {
		t.Fatal("failed to load source")
	}
	if has, err := sourcebom.ReadSourceBOM(active, path.AsString()); err != nil || !has {
		t.Fatalf("expected BOM before write, got %v, %v", has, err)
	}
	if err := writer.WriteFile(path, "export {};"); err != nil {
		t.Fatal(err)
	}
	if has, err := sourcebom.ReadSourceBOM(active, path.AsString()); err != nil || has {
		t.Fatalf("active BOM was stale after retained Program wrote, got %v, %v", has, err)
	}
}

func TestSessionChtimesPreservesPublishedRealpath(t *testing.T) {
	t.Run("uncached", func(t *testing.T) {
		verifyChtimesPreservesPublishedRealpath(t, bundled.WrapFS(osvfs.FS()))
	})
	t.Run("default-cached-disk", func(t *testing.T) {
		verifyChtimesPreservesPublishedRealpath(t, projectfs.NewCachedDiskFS())
	})
}

func verifyChtimesPreservesPublishedRealpath(t *testing.T, disk vfs.FS) {
	t.Helper()

	root := tspath.NormalizePath(t.TempDir())
	writeProgramBuildFixture(t, root, map[string]string{
		"a.ts":      `import { value } from "./linked/dep"; export { value };`,
		"v1/dep.ts": "export const value = 1;",
		"v2/dep.ts": "export const value = 2;",
		"marker":    "",
	})
	linked := filepath.FromSlash(tspath.ResolvePath(root, "linked"))
	v1Dir := filepath.FromSlash(tspath.ResolvePath(root, "v1"))
	v2Dir := filepath.FromSlash(tspath.ResolvePath(root, "v2"))
	if err := os.Symlink(v1Dir, linked); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	session, published := buildTwoProjectSessionForMutationTest(t, root, disk)
	dep := tspath.RootedPathFromAbsolute(tspath.ResolvePath(root, "linked/dep.ts"))
	marker := tspath.RootedPathFromAbsolute(tspath.ResolvePath(root, "marker"))
	source := published.GetSourceFile(dep.AsString())
	if source == nil || source.Text() != "export const value = 1;" {
		t.Fatal("published Program did not load v1")
	}
	v1 := published.FS().Realpath(dep)
	if v1 != disk.Realpath(tspath.RootedPathFromAbsolute(tspath.ResolvePath(root, "v1/dep.ts"))) {
		t.Fatalf("unexpected initial dependency path %s", v1)
	}
	initialMarkerStat := published.FS().Stat(marker)
	if initialMarkerStat == nil {
		t.Fatal("expected initial Stat on marker")
	}

	if err := os.Remove(linked); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(v2Dir, linked); err != nil {
		t.Fatal(err)
	}
	if got := published.FS().Realpath(dep); got != v1 {
		t.Fatalf("dependency path changed before Chtimes: %s", got)
	}

	updatedTime := initialMarkerStat.ModTime().Add(2 * time.Hour).Truncate(time.Second)
	if err := session.FS().Chtimes(marker, updatedTime, updatedTime); err != nil {
		t.Fatal(err)
	}
	gotStat := published.FS().Stat(marker)
	wantStat := disk.Stat(marker)
	if gotStat == nil || wantStat == nil || !gotStat.ModTime().Equal(wantStat.ModTime()) {
		t.Fatalf("published Program Stat(marker) ModTime = %v, want disk parity %v", gotStat, wantStat)
	}
	if !gotStat.ModTime().Equal(updatedTime) {
		t.Fatalf("published Program Stat(marker) ModTime = %v, want %v", gotStat.ModTime(), updatedTime)
	}
	source = published.GetSourceFile(dep.AsString())
	if source == nil || source.Text() != "export const value = 1;" {
		t.Fatal("published Program lost its v1 dependency after Chtimes")
	}
	if got := published.FS().Realpath(dep); got != v1 {
		t.Fatalf("touching marker moved published dependency from %s to %s while AST still contains %q", v1, got, source.Text())
	}
}

func TestChtimesKeepsUntouchedDependencyMetadataConsistent(t *testing.T) {
	previous := runtime.GOMAXPROCS(max(2, runtime.GOMAXPROCS(0)))
	t.Cleanup(func() {
		runtime.GOMAXPROCS(previous)
	})

	backings := []struct {
		name  string
		newFS func() vfs.FS
	}{
		{name: "uncached", newFS: func() vfs.FS { return bundled.WrapFS(osvfs.FS()) }},
		{name: "default-cached-disk", newFS: projectfs.NewCachedDiskFS},
	}
	for _, backing := range backings {
		for _, view := range []string{"active-session", "retained-program"} {
			t.Run(backing.name+"/"+view, func(t *testing.T) {
				root := tspath.NormalizePath(t.TempDir())
				writeProgramBuildFixture(t, root, map[string]string{
					"a.json": `{"compilerOptions":{"noLib":true},"files":["a.ts"]}`,
					"b.json": `{"compilerOptions":{"noLib":true},"files":["b.ts"]}`,
					"a.ts":   `export { dep } from "./dep";`,
					"b.ts":   "export const b = 0;",
					"dep.ts": "export const dep = 1;",
					"marker": "",
				})
				disk := backing.newFS()
				session := NewSession(disk)
				set, err := session.BuildProjects(ProjectBuildRequest{
					Configs: map[string]rslintconfig.RslintConfig{root: projectConfig("a.json", "b.json")},
					Scope:   AllDeclared,
				})
				if err != nil || set.Len() != 2 {
					t.Fatalf("BuildProjects returned %d Programs, err %v", set.Len(), err)
				}
				dep := tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(root, "dep.ts"))
				marker := tspath.RootedPathFromAbsolute(tspath.ResolvePath(root, "marker"))
				var published *lintprogram.Program
				for _, prog := range set.Programs() {
					if prog.GetSourceFile(dep.AsString()) != nil {
						published = prog
						break
					}
				}
				if published == nil {
					t.Fatal("expected a Program containing dep.ts")
				}
				programFS := published.FS()
				if !programFS.FileExists(dep) || programFS.Stat(dep.AsPath()) == nil {
					t.Fatal("expected the Program to load and see dep.ts")
				}

				remover, toucher := NewSession(disk).FS(), session.FS()
				if view == "retained-program" {
					session.InvalidateSourceSnapshots()
					remover, toucher = session.FS(), programFS
				}
				if err := remover.Remove(dep.AsPath()); err != nil {
					t.Fatal(err)
				}
				if osvfs.FS().FileExists(dep) {
					t.Fatal("dep.ts still exists on disk")
				}
				beforeExists := programFS.FileExists(dep)
				beforeStat := programFS.Stat(dep.AsPath()) != nil
				if beforeExists != beforeStat {
					t.Fatalf("before Chtimes: FileExists=%t, Stat found file=%t", beforeExists, beforeStat)
				}

				now := time.Now()
				if err := toucher.Chtimes(marker, now, now); err != nil {
					t.Fatal(err)
				}
				afterExists := programFS.FileExists(dep)
				afterStat := programFS.Stat(dep.AsPath()) != nil
				if afterExists != afterStat {
					t.Fatalf("touching marker split metadata for dep.ts: FileExists=%t, Stat found file=%t (before %t, %t)",
						afterExists, afterStat, beforeExists, beforeStat)
				}
			})
		}
	}
}

func TestSessionRejectsNilFilesystemBeforeLoading(t *testing.T) {
	var typedNil *programMetadataFS
	tests := []struct {
		name string
		fs   vfs.FS
	}{
		{name: "nil"},
		{name: "typed nil", fs: typedNil},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			session := NewSession(test.fs)
			if session.FS() != nil {
				t.Fatal("invalid session unexpectedly exposed a filesystem")
			}
			read := session.SnapshotReader()
			if _, ok := read("/a.ts"); ok {
				t.Fatal("invalid session unexpectedly exposed a source snapshot")
			}
			if _, err := session.BuildProjects(ProjectBuildRequest{Configs: nil, Scope: AllDeclared, SingleThreaded: true}); err == nil {
				t.Fatal("BuildProjects accepted an invalid session")
			}
			if _, err := session.LoadCLI(ProjectSet{}, target.Plan{}, "/repo", true); err == nil {
				t.Fatal("LoadCLI accepted an invalid session")
			}
			if _, err := session.LoadAPI(ProjectSet{}, target.Plan{}, "/repo", true); err == nil {
				t.Fatal("LoadAPI accepted an invalid session")
			}
		})
	}
}

func TestSessionRetainDoesNotPinSupersededCompilerPrograms(t *testing.T) {
	root := tspath.NormalizePath(t.TempDir())
	writeProgramBuildFixture(t, root, map[string]string{
		"tsconfig.json": `{"compilerOptions":{"noLib":true},"files":["a.ts"]}`,
		"a.ts":          "export const a = 1;\n",
	})
	baseFS := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	session := NewSession(baseFS)
	session.EnableASTReuse()

	firstProg, err := session.context.createProjectProgram(true, root, filepath.Join(root, "tsconfig.json"))
	if err != nil {
		t.Fatalf("create first Program: %v", err)
	}
	session.retainCompilerPrograms([]*compiler.Program{firstProg})

	aPath := tspath.ResolvePath(root, "a.ts")
	overlay := hostfs.NewTypedOverlayVFS(baseFS, map[string]string{
		aPath: "export const a = 2;\n",
	})
	roundSession := session.WithOverlay(overlay)
	secondProg, err := roundSession.context.createProjectProgram(true, root, filepath.Join(root, "tsconfig.json"))
	if err != nil {
		t.Fatalf("create second Program: %v", err)
	}
	roundSession.retainCompilerPrograms([]*compiler.Program{secondProg})

	// Drop firstProg and verify Session does not pin superseded *compiler.Program
	// instances or their old ASTs across autofix rounds.
	firstSource := firstProg.GetSourceFile(tspath.RootedFilePathFromAbsolute(aPath))
	if firstSource == nil || secondProg.GetSourceFile(tspath.RootedFilePathFromAbsolute(aPath)) == firstSource {
		t.Fatal("expected distinct AST after overlay update")
	}
	session.retainCompilerPrograms(nil)
}

func TestSessionWithOverlay_ReusesASTsSnapshotsAndProjectPlanAcrossAutofixRounds(t *testing.T) {
	root := tspath.NormalizePath(t.TempDir())
	writeProgramBuildFixture(t, root, map[string]string{
		"package.json":        `{"name":"fixture","type":"module"}`,
		"pkg-a/tsconfig.json": `{"compilerOptions":{"noLib":true,"strict":true},"files":["a.ts","unchanged.ts"]}`,
		"pkg-a/a.ts":          "import { keep } from './unchanged';\nexport let a = keep;\n",
		"pkg-a/unchanged.ts":  "export const keep = 1;\n",
		"pkg-b/tsconfig.json": `{"compilerOptions":{"noLib":true,"strict":true},"files":["b.ts"]}`,
		"pkg-b/b.ts":          "export const b = 2;\n",
		"scripts/untyped.js":  "export const untyped = 3;\n",
	})

	aPath := tspath.ResolvePath(root, "pkg-a/a.ts")
	unchangedPath := tspath.ResolvePath(root, "pkg-a/unchanged.ts")
	bPath := tspath.ResolvePath(root, "pkg-b/b.ts")
	untypedPath := tspath.ResolvePath(root, "scripts/untyped.js")
	tsconfigA := tspath.ResolvePath(root, "pkg-a/tsconfig.json")
	tsconfigB := tspath.ResolvePath(root, "pkg-b/tsconfig.json")

	rawFS := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
	aTarget := testLintTarget(rawFS, root, aPath)
	unchangedTarget := testLintTarget(rawFS, root, unchangedPath)
	bTarget := testLintTarget(rawFS, root, bPath)
	untypedTarget := testLintTarget(rawFS, root, untypedPath)
	targetPlan := target.Plan{
		Files: []target.File{aTarget, unchangedTarget, bTarget, untypedTarget},
	}
	declaration := &rslintconfig.ProjectDeclaration{
		Patterns:      rslintconfig.ProjectPaths{"./pkg-a/tsconfig.json", "./pkg-b/tsconfig.json"},
		BaseDirectory: root,
	}
	cfg := rslintconfig.RslintConfig{{
		Files: []string{"pkg-a/**/*.ts", "pkg-b/**/*.ts"},
		LanguageOptions: &rslintconfig.LanguageOptions{
			ParserOptions: &rslintconfig.ParserOptions{
				Project: rslintconfig.ProjectPaths{"./pkg-a/tsconfig.json", "./pkg-b/tsconfig.json"},
			},
		},
	}, {
		Files: []string{"scripts/**/*.js"},
	}}
	req := ProjectBuildRequest{
		Configs: map[string]rslintconfig.RslintConfig{root: cfg},
		Targets: targetPlan,
		Policies: map[target.File]rslintconfig.ProjectPolicy{
			aTarget:         {ExplicitProject: declaration},
			unchangedTarget: {ExplicitProject: declaration},
			bTarget:         {ExplicitProject: declaration},
			untypedTarget:   {DefaultProjectDisabled: true},
		},
		Scope:          ActiveOwners,
		SingleThreaded: true,
	}

	baseFS := &programReadCountingFS{
		FS:    rawFS,
		reads: make(map[string]int),
	}
	session := NewSession(baseFS)
	session.EnableASTReuse()

	var weakProg0 weak.Pointer[compiler.Program]
	var weakA0 weak.Pointer[ast.SourceFile]
	var unchanged0, b0, untyped0 *ast.SourceFile
	func() {
		projects0, err := session.BuildProjects(req)
		if err != nil {
			t.Fatalf("round 0 BuildProjects: %v", err)
		}
		weakProg0 = weak.Make(projects0.compilerPrograms[0])
		binding0, err := session.LoadCLI(projects0, targetPlan, root, true)
		if err != nil {
			t.Fatalf("round 0 LoadCLI: %v", err)
		}
		findSource := func(path string) *ast.SourceFile {
			for _, prog := range binding0.Programs {
				if sf := prog.GetSourceFile(path); sf != nil {
					return sf
				}
			}
			t.Fatalf("source %s missing from round 0 binding", path)
			return nil
		}
		weakA0 = weak.Make(findSource(aPath))
		unchanged0 = findSource(unchangedPath)
		b0 = findSource(bPath)
		untyped0 = findSource(untypedPath)
	}()

	readsAfterRound0 := map[string]int{
		unchangedPath: baseFS.readCount(unchangedPath),
		bPath:         baseFS.readCount(bPath),
		untypedPath:   baseFS.readCount(untypedPath),
		tsconfigA:     baseFS.readCount(tsconfigA),
		tsconfigB:     baseFS.readCount(tsconfigB),
	}
	for path, count := range readsAfterRound0 {
		if count != 1 {
			t.Fatalf("round 0 read count for %s = %d, want 1", path, count)
		}
	}

	// Round 1 modifies only pkg-a/a.ts in memory.
	overlay1 := hostfs.NewTypedOverlayVFS(baseFS, map[string]string{
		aPath: "import { keep } from './unchanged';\nexport const a = keep + 1;\n",
	})
	round1 := session.WithOverlay(overlay1)
	projects1, err := round1.BuildProjects(req)
	if err != nil {
		t.Fatalf("round 1 BuildProjects: %v", err)
	}
	binding1, err := round1.LoadCLI(projects1, targetPlan, root, true)
	if err != nil {
		t.Fatalf("round 1 LoadCLI: %v", err)
	}
	findSource1 := func(path string) *ast.SourceFile {
		for _, prog := range binding1.Programs {
			if sf := prog.GetSourceFile(path); sf != nil {
				return sf
			}
		}
		t.Fatalf("source %s missing from round 1 binding", path)
		return nil
	}
	if findSource1(unchangedPath) != unchanged0 {
		t.Fatal("unchanged.ts AST was reparsed instead of reused in round 1")
	}
	if findSource1(bPath) != b0 {
		t.Fatal("pkg-b/b.ts AST was reparsed instead of reused in round 1")
	}
	if findSource1(untypedPath) != untyped0 {
		t.Fatal("untyped.js AST was reparsed instead of reused in round 1")
	}
	for path, want := range readsAfterRound0 {
		if got := baseFS.readCount(path); got != want {
			t.Fatalf("round 1 performed extra disk read on %s: got %d, want %d", path, got, want)
		}
	}

	// Superseded Round 0 *compiler.Program and modified pkg-a/a.ts AST must be
	// garbage-collectible immediately without waiting for ReleaseBuildCache().
	deadline := time.Now().Add(5 * time.Second)
	for weakProg0.Value() != nil || weakA0.Value() != nil {
		if time.Now().After(deadline) {
			t.Fatalf("round 0 resources retained across rounds: prog=%v ast=%v", weakProg0.Value() != nil, weakA0.Value() != nil)
		}
		runtime.GC()
		runtime.Gosched()
	}

	session.ReleaseBuildCache()
	session.InvalidateSourceSnapshots()
}

type valueBackedTestFS struct {
	vfs.FS
}

func TestSessionWithOverlaySharesColdMetadataThroughParentFS(t *testing.T) {
	const path = "/repo/package.json"
	base := newProgramMetadataTestFS(map[string]string{path: "{}"})
	parent := NewSession(base)
	parent.EnableASTReuse()
	view := hostfs.NewTypedOverlayVFS(parent.FS(), nil)
	child := parent.WithOverlay(view)
	// The child owns the first read. Calling the parent's metadata wrapper
	// from inside that read would wait on the same in-flight entry.
	synctest.Test(t, func(t *testing.T) {
		for _, session := range []*Session{child, parent} {
			if text, ok := session.FS().ReadFile(path); !ok || text != "{}" {
				t.Fatalf("read manifest = (%q, %v)", text, ok)
			}
		}
	})
	if got := base.readCount(path); got != 1 {
		t.Fatalf("base reads = %d, want 1", got)
	}
}

func BenchmarkProgramMetadataFSReadFileHit(b *testing.B) {
	const (
		pkgPath    = tspath.RootedFilePath("/repo/packages/app/package.json")
		configPath = tspath.RootedFilePath("/repo/tsconfig.base.json")
	)
	base := newProgramMetadataTestFS(map[string]string{
		pkgPath.AsString():    `{"name":"@repo/app","type":"module"}`,
		configPath.AsString(): `{"compilerOptions":{"strict":true,"module":"ESNext"}}`,
	})
	fsys := newProgramMetadataFS(base)
	fsys.registerTSConfig(configPath.AsString())
	if _, ok := fsys.ReadFile(pkgPath); !ok {
		b.Fatal("failed to warm package.json")
	}
	if _, ok := fsys.ReadFile(configPath); !ok {
		b.Fatal("failed to warm registered tsconfig")
	}

	b.Run("package.json", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			content, ok := fsys.ReadFile(pkgPath)
			if !ok || content == "" {
				b.Fatal("unexpected metadata miss")
			}
		}
	})
	b.Run("registered-tsconfig", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			content, ok := fsys.ReadFile(configPath)
			if !ok || content == "" {
				b.Fatal("unexpected metadata miss")
			}
		}
	})
	b.Run("parallel", func(b *testing.B) {
		b.ReportAllocs()
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				if content, ok := fsys.ReadFile(pkgPath); !ok || content == "" {
					b.Fatal("unexpected parallel package.json miss")
				}
				if content, ok := fsys.ReadFile(configPath); !ok || content == "" {
					b.Fatal("unexpected parallel tsconfig miss")
				}
			}
		})
	})
}

func TestSessionWithOverlayRechecksProjectMembership(t *testing.T) {
	const root, entry = "/p", "/p/main.ts"
	base := newBindingIndexTestFS([]string{entry, "/p/app.TS", "/p/app.ts"}, nil)
	base.caseSensitive = false
	// Two lookup names represent one disk entry. Only the lower-case name
	// matches the include pattern when it appears in the overlay.
	base.files["/p/tsconfig.json"] = `{"include":["*.ts"],"compilerOptions":{"noLib":true}}`
	base.entries["/"] = vfs.Entries{Directories: []string{"p"}}
	base.entries[root] = vfs.Entries{Files: []string{"app.TS", "main.ts", "tsconfig.json"}, Directories: []string{"app"}}
	base.FS = hostfs.NewTypedOverlayVFS(base.FS, base.files)
	fs := bundled.WrapFS(base)
	file := testLintTarget(fs, root, entry)
	req := ProjectBuildRequest{
		Targets: target.Plan{Files: []target.File{file}},
		Policies: map[target.File]rslintconfig.ProjectPolicy{file: {ExplicitProject: &rslintconfig.ProjectDeclaration{
			Patterns: rslintconfig.ProjectPaths{"./tsconfig.json"}, BaseDirectory: root,
		}}},
		Scope: ActiveOwners, SingleThreaded: true,
	}
	roots := func(s *Session) []string {
		t.Helper()
		set, err := s.BuildProjects(req)
		if err != nil || set.Len() != 1 {
			t.Fatalf("BuildProjects returned %d projects, err=%v", set.Len(), err)
		}
		return set.Programs()[0].RootFileNames()
	}
	t.Run("case alias", func(t *testing.T) {
		session := NewSession(fs)
		session.EnableASTReuse()
		before := roots(session)
		overlay := hostfs.NewTypedOverlayVFS(fs, map[string]string{"/p/app.ts": "export const app = 1;"})
		want := roots(NewSession(overlay))
		if got := roots(session.WithOverlay(overlay)); slices.Equal(before, want) || !slices.Equal(got, want) {
			t.Fatalf("initial roots %v, reused %v, fresh %v", before, got, want)
		}
	})
	for _, tc := range []struct {
		name, dir, file string
		caseSensitive   bool
	}{
		{"alternate drive spelling", "C:/p", "c:/p/app.ts", false},
		{"lookup succeeds but directory listing omits file", "/p", "/p/app.ts", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fsys := newBindingIndexTestFS([]string{tc.file}, nil)
			fsys.caseSensitive = tc.caseSensitive
			// A frozen target can be readable even when a directory now
			// occupies its original name. That is not a matching file.
			fsys.entries[tc.dir] = vfs.Entries{Files: []string{"app.TS"}, Directories: []string{"app.ts"}}
			overlay := hostfs.NewTypedOverlayVFS(fsys, map[string]string{tc.file: "export const app = 1;"})
			tracker := &configDepTrackingFS{FS: fsys, lookup: fsys, configDependencies: &configDependencies{}}
			_ = hostfs.VFSGetAccessibleEntries(tracker, tc.dir)
			if !slices.Contains(hostfs.VFSGetAccessibleEntries(overlay, tc.dir).Files, "app.ts") ||
				!tracker.invalidatedByProbe(newOverlayProbe(overlay)) {
				t.Fatal("new directory entry must invalidate glob results")
			}
		})
	}
	t.Run("owner ranking without config globs", func(t *testing.T) {
		// Ranking consults directory spelling for batched roots. The
		// additional spelling forces it to resolve the physical alias.
		disk := newBindingIndexTestFS([]string{entry, "/p/app.ts", "/p/APP.ts", "/p/link.ts"},
			map[string]string{"/p/link.ts": "/p/APP.ts"})
		disk.caseSensitive = false
		disk.files["/p/tsconfig.json"] = `{"compilerOptions":{"noLib":true},"files":["app.ts","main.ts"]}`
		disk.entries[root] = vfs.Entries{
			Files:    []string{"app.ts", "link.ts", "main.ts", "tsconfig.json"},
			Symlinks: map[string]struct{}{"link.ts": {}},
		}
		disk.FS = hostfs.NewTypedOverlayVFS(disk.FS, disk.files)
		link := testLintTarget(disk, root, "/p/link.ts")
		frozen, err := WithFrozenIO(disk, nil, []target.File{link})
		if err != nil {
			t.Fatal(err)
		}
		request := req
		request.Targets = target.Plan{Files: []target.File{link}}
		request.Policies = map[target.File]rslintconfig.ProjectPolicy{link: req.Policies[file]}
		count := func(s *Session) int {
			t.Helper()
			set, err := s.BuildProjects(request)
			if err != nil {
				t.Fatal(err)
			}
			return set.Len()
		}
		session := NewSession(frozen)
		session.EnableASTReuse()
		before := count(session)
		overlay := hostfs.NewTypedOverlayVFS(frozen, map[string]string{link.Path: "export {};", link.CanonicalPath: "export {};"})
		got, fresh := count(session.WithOverlay(overlay)), count(NewSession(overlay))
		if before != 0 || fresh != 1 || got != fresh {
			t.Fatalf("project count before %d, reused %d, fresh %d", before, got, fresh)
		}
	})
	t.Run("directory alias", func(t *testing.T) {
		base.entries["/p/APP"] = vfs.Entries{Files: []string{"main.ts"}}
		base.files["/p/APP/main.ts"] = "export {};"
		overlay := hostfs.NewTypedOverlayVFS(fs, map[string]string{"/p/APP/main.ts": "export const x = 1;"})
		tracker := &configDepTrackingFS{FS: fs, lookup: fs, configDependencies: &configDependencies{}}
		probe := newOverlayProbe(overlay)
		if tracker.invalidatedByProbe(probe) {
			t.Fatal("an unread directory cannot affect this plan")
		}
		_ = hostfs.VFSGetAccessibleEntries(tracker, root)
		if !tracker.invalidatedByProbe(probe) {
			t.Fatal("overlay adds a directory spelling visible to project globs")
		}
	})
	for _, name := range []string{"invalidate child", "invalidate parent", "invalidate parent without parse cache"} {
		t.Run(name, func(t *testing.T) {
			if name == "invalidate parent without parse cache" {
				t.Setenv("RSLINT_DISABLE_PARSE_CACHE", "1")
			}
			parent := NewSession(fs)
			parent.EnableASTReuse()
			edits := map[string]string{entry: "export const x = 1;"}
			overlay := hostfs.NewTypedOverlayVFS(fs, edits)
			child := parent.WithOverlay(overlay)
			before := roots(child)
			edits["/p/new.ts"] = "export const added = 1;"
			if name != "invalidate child" {
				parent.InvalidateSourceSnapshots()
			} else {
				child.InvalidateSourceSnapshots()
			}
			if after := roots(child); !slices.Contains(after, "/p/new.ts") {
				t.Fatalf("missing new root in %v", after)
			}
			clean := hostfs.NewTypedOverlayVFS(fs, map[string]string{entry: "export const x = 2;"})
			if got := roots(child.WithOverlay(clean)); !slices.Equal(got, before) {
				t.Fatalf("new root leaked into next overlay: got %v, want %v", got, before)
			}
		})
	}
}

func TestSessionWithOverlayChangesLookup(t *testing.T) {
	for _, mode := range []struct {
		name     string
		parallel bool
	}{{"serial", false}, {"parallel", true}} {
		t.Run(mode.name, func(t *testing.T) {
			testSessionWithOverlayChangesLookup(t, mode.parallel)
		})
	}
}
func testSessionWithOverlayChangesLookup(t *testing.T, parallel bool) {
	const root, config = "/p", "/p/tsconfig.json"
	for _, tc := range []struct {
		name, app, alias, physical, options, source, content string
		recoveredFile                                        string
		before, after                                        []int
	}{
		{
			"extended config", "/p/main.ts", "/p/base.json", "/p/physical.json",
			`{"extends":"./base","files":["main.ts"],"compilerOptions":{"strict":false}}`,
			"export const x: number = null;", `{"compilerOptions":{"strictNullChecks":true}}`, "", nil, []int{2322},
		},
		{
			"untyped module", "/p/main.ts", "/p/dep.js", "/p/physical.js",
			`{"files":["main.ts"],"compilerOptions":{"strict":true,"moduleResolution":"bundler","module":"esnext","allowJs":false}}`,
			"import {x} from './dep'; export const a = x;", "export const x = 1;", "", []int{2307}, []int{7016},
		},
		{
			"checker extension suggestion", "/p/main.mts", "/p/dep.mts", "/p/physical.mts",
			`{"files":["main.mts"],"compilerOptions":{"strict":true,"moduleResolution":"nodenext","module":"nodenext"}}`,
			"import {x} from './dep'; export const a = x;", "export const x = 1;", "", []int{2834}, []int{2835},
		},
		{
			"hidden directory", "/p/main.ts", "", "/p/ghost/fix.ts",
			`{"files":["ghost/helper.ts","main.ts"],"compilerOptions":{"strict":true,"moduleResolution":"bundler","module":"esnext"}}`,
			"import {x} from './ghost/helper'; export const a = x;", "export {};", "", []int{2307}, nil,
		},
		{
			"module directory recovers", "/p/main.ts", "", "/p/edit.ts",
			`{"files":["ghost/helper.ts","main.ts"],"compilerOptions":{"strict":true,"moduleResolution":"bundler","module":"esnext"}}`,
			"import {x} from './ghost/helper'; export const a = x;", "export const x = 1;", "/p/ghost/helper.ts", []int{2307}, nil,
		},
		{
			"extends directory recovers", "/p/main.ts", "", "/p/edit.ts",
			`{"extends":"policy/base","files":["main.ts"],"compilerOptions":{"strict":false}}`,
			"export const x: number = null;", `{"compilerOptions":{"strictNullChecks":true}}`, "/p/node_modules/policy/base.json", nil, []int{2322},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := tc.app
			base := newBindingIndexTestFS([]string{app, tc.physical, config}, nil)
			base.files[app], base.files[config], base.files[tc.physical] = tc.source, tc.options, tc.content
			// A virtual file can be readable even if its parent directory or
			// an alias for the file is missing from the original view.
			if tc.recoveredFile != "" {
				base.files[tc.recoveredFile] = tc.content
				base.files[tc.physical] = "export {};"
			} else if tc.alias != "" {
				base.realPaths = map[string]string{tc.alias: tc.physical}
			} else {
				base.files["/p/ghost/helper.ts"] = "export const x = 1;"
			}
			base.FS = hostfs.NewTypedOverlayVFS(base.FS, map[string]string{app: tc.source, config: tc.options})
			fs := bundled.WrapFS(base)
			file := testLintTarget(fs, root, app)
			req := ProjectBuildRequest{
				Targets:  target.Plan{Files: []target.File{file}},
				Policies: map[target.File]rslintconfig.ProjectPolicy{file: {ExplicitProject: &rslintconfig.ProjectDeclaration{BaseDirectory: root, Patterns: rslintconfig.ProjectPaths{"./tsconfig.json"}}}},
				Scope:    ActiveOwners, SingleThreaded: true,
			}
			build := func(s *Session) (*lintprogram.Program, []int) {
				t.Helper()
				// A single project normally skips the parallel query cache.
				if parallel {
					s.context.enableConcurrentProgramQueries()
				}
				set, err := s.BuildProjects(req)
				if err != nil || set.Len() != 1 {
					t.Fatalf("BuildProjects: len=%d err=%v", set.Len(), err)
				}
				p := set.Programs()[0]
				var codes []int
				for _, d := range p.NoEmitDiagnostics(t.Context()) {
					codes = append(codes, int(d.Code()))
				}
				return p, codes
			}
			s := NewSession(fs)
			s.EnableASTReuse()
			first, before := build(s)
			if tc.recoveredFile != "" {
				// Only the directory lookup recovers. All files were readable
				// from the start, and the edit is outside the missing directory.
				base.FS = hostfs.NewTypedOverlayVFS(base.FS, base.files)
			}
			overlay := hostfs.NewTypedOverlayVFS(fs, map[string]string{tc.physical: base.files[tc.physical]})
			second, after := build(s.WithOverlay(overlay))
			_, fresh := build(NewSession(overlay))
			if !slices.Equal(before, tc.before) || !slices.Equal(fresh, tc.after) || !slices.Equal(after, fresh) {
				t.Fatalf("diagnostics before %v, after %v, fresh %v", before, after, fresh)
			}
			if !slices.Equal(first.SourceFiles(), second.SourceFiles()) || first.ProjectKey() == (lintprogram.ProjectKey{}) || first.ProjectKey() == second.ProjectKey() {
				t.Fatal("resolution changed with stable ASTs and must invalidate the project key")
			}
		})
	}
}

func TestSessionWithOverlayCompilerInputs(t *testing.T) {
	fixtures := txtarfs.MustParseFile(t, "testdata/autofix.txtar")
	for _, tc := range []struct {
		name, fixture, path, replacement string
		initial, edited                  []int
		restore                          bool
	}{
		// Only declaration diagnostics need the outer manifest.
		{"late manifest edit", "declaration", "manifest.js", `{"exports":{}}`, nil, []int{2883}, false},
		{"late manifest restore", "declaration", "manifest.js", `{"exports":{}}`, nil, []int{2883}, true},
		// Reentering a cycle through a different config must change where
		// resolution stops without losing the inherited strictNullChecks.
		{"cycle entry", "cycle", "tsconfig.json", `{"extends":"./b.json","compilerOptions":{"strict":false},"files":["main.ts"]}`, []int{2322}, []int{2322}, false},
		// The duplicate package file is omitted from SourceFiles, but its
		// reference makes victim a first-party file missing from the root list.
		{"duplicate source", "duplicate", "node_modules/other/node_modules/pkg/index.ts",
			`/// <reference path="../../../victim/index.ts" />
export {};`, nil, []int{6307}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, err := filepath.EvalSymlinks(fixtures.Materialize(t, tc.fixture))
			if err != nil {
				t.Fatal(err)
			}
			root := tspath.NormalizePath(dir)
			path := tspath.ResolvePath(root, tc.path)
			if tc.fixture == "declaration" {
				if err := os.Symlink(path, tspath.ResolvePath(root, "node_modules/pkg/package.json")); err != nil {
					t.Skipf("symlink unavailable: %v", err)
				}
			}
			disk := bundled.WrapFS(osvfs.FS())
			file := testLintTarget(disk, root, tspath.ResolvePath(root, "main.ts"))
			req := ProjectBuildRequest{
				Targets:  target.Plan{Files: []target.File{file}},
				Policies: map[target.File]rslintconfig.ProjectPolicy{file: {ServiceRootDirectory: root}},
				Scope:    ActiveOwners, SingleThreaded: true,
			}
			load := func(s *Session, want []int) *lintprogram.Program {
				t.Helper()
				set, err := s.BuildProjects(req)
				if err != nil || set.Len() != 1 {
					t.Fatalf("BuildProjects: len=%d err=%v", set.Len(), err)
				}
				p := set.Programs()[0]
				var codes []int
				for _, d := range p.NoEmitDiagnostics(t.Context()) {
					codes = append(codes, int(d.Code()))
				}
				if !slices.Equal(codes, want) {
					t.Fatalf("diagnostics %v, want %v", codes, want)
				}
				return p
			}
			s := NewSession(disk)
			after := hostfs.NewTypedOverlayVFS(disk, map[string]string{path: tc.replacement})
			initial, edited := tc.initial, tc.edited
			if tc.restore {
				s = NewOverlaySession(after)
				after = hostfs.NewTypedOverlayVFS(disk, nil)
				initial, edited = edited, initial
			}
			s.EnableASTReuse()
			p := load(s, initial)
			q := load(s.WithOverlay(after), edited)
			load(NewSession(after), edited)
			if !slices.Equal(p.SourceFiles(), q.SourceFiles()) {
				t.Fatal("expected unchanged source identities")
			}
			if tc.fixture == "duplicate" {
				if p.ProjectKey() != (lintprogram.ProjectKey{}) || q.ProjectKey() != (lintprogram.ProjectKey{}) {
					t.Fatal("duplicate package inputs cannot be certified by SourceFiles")
				}
			} else if p.ProjectKey() == (lintprogram.ProjectKey{}) || p.ProjectKey() == q.ProjectKey() {
				t.Fatal("changed configuration or metadata must invalidate the project key")
			}
		})
	}
}

func TestSessionSnapshotNormalizesBeforeOverlaySelection(t *testing.T) {
	root := tspath.NormalizePath(t.TempDir())
	physical := tspath.ResolvePath(root, "source.ts")
	link := tspath.ResolvePath(root, "link.ts")
	if err := os.WriteFile(physical, []byte("disk"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(physical, link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	disk := bundled.WrapFS(osvfs.FS())
	overlay := hostfs.NewTypedOverlayVFS(disk, map[string]string{link: "edit"})
	for _, baseFirst := range []bool{false, true} {
		s := NewSession(disk)
		child := s.WithOverlay(overlay)
		// Leave the dot segment intact until the snapshot API receives it.
		path := root + "/./link.ts"
		if baseFirst {
			s.ReadSnapshotFile(path)
		}
		edited, _ := child.ReadSnapshotFile(path)
		base, _ := s.ReadSnapshotFile(path)
		if edited != "edit" || base != "disk" {
			t.Fatalf("base first %t, overlay %q, disk %q", baseFirst, edited, base)
		}
	}
}

func TestSessionWithOverlaySnapshotIsolation(t *testing.T) {
	root := tspath.NormalizePath(t.TempDir())
	path := tspath.ResolvePath(root, "entry.ts")
	disk := bundled.WrapFS(osvfs.FS())
	base := hostfs.NewTypedOverlayVFS(disk, map[string]string{path: "base"})
	view := hostfs.NewTypedOverlayVFS(base, nil)
	nested := hostfs.NewTypedOverlayVFS(view, map[string]string{path: "nested"})
	parent := NewOverlaySession(base)
	parent.EnableASTReuse()
	child := parent.WithOverlay(nested)
	var readers sync.WaitGroup
	for session, want := range map[*Session]string{parent: "base", child: "nested"} {
		readers.Go(func() {
			for range 32 {
				if got, ok := session.ReadSnapshotFile(path); !ok || got != want {
					t.Errorf("ReadSnapshotFile = (%q, %v), want %q", got, ok, want)
					return
				}
			}
		})
	}
	for range 32 {
		child.InvalidateSourceSnapshots()
		parent.InvalidateSourceSnapshots()
	}
	readers.Wait()
}

func TestSessionWithOverlayUsesSuppliedBase(t *testing.T) {
	root := tspath.NormalizePath(t.TempDir())
	entry := tspath.ResolvePath(root, "entry.ts")
	config := tspath.ResolvePath(root, "tsconfig.json")
	writeProgramBuildFixture(t, root, map[string]string{
		"entry.ts":      "export const result: number = 0;",
		"tsconfig.json": `{"compilerOptions":{"strictNullChecks":false},"files":["entry.ts"]}`,
	})
	disk := bundled.WrapFS(osvfs.FS())
	file := testLintTarget(disk, root, entry)
	request := ProjectBuildRequest{
		Targets:  target.Plan{Files: []target.File{file}},
		Policies: map[target.File]rslintconfig.ProjectPolicy{file: {ServiceRootDirectory: root}},
		Scope:    ActiveOwners, SingleThreaded: true,
	}
	strict := hostfs.NewTypedOverlayVFS(disk, map[string]string{
		config: `{"compilerOptions":{"strictNullChecks":true},"files":["entry.ts"]}`,
	})
	for _, name := range []string{"nested", "parent session view", "different base"} {
		t.Run(name, func(t *testing.T) {
			parent := NewOverlaySession(strict)
			if name == "different base" {
				parent = NewSession(disk)
			}
			parent.EnableASTReuse()
			if _, err := parent.BuildProjects(request); err != nil {
				t.Fatal(err)
			}
			var base vfs.FS = strict
			if name == "parent session view" {
				base = parent.FS()
			}
			view := hostfs.NewTypedOverlayVFS(base, map[string]string{entry: "export const result: number = null;"})
			child := parent.WithOverlay(view)
			projects, err := child.BuildProjects(request)
			if err != nil || projects.Len() != 1 {
				t.Fatalf("BuildProjects = (%d, %v)", projects.Len(), err)
			}
			for _, d := range projects.Programs()[0].NoEmitDiagnostics(t.Context()) {
				if d.Code() == 2322 {
					return
				}
			}
			t.Fatal("missing TS2322 from strictNullChecks supplied by the overlay base")
		})
	}
}

func TestSessionValueBackedFilesystemDoesNotSpin(t *testing.T) {
	root := tspath.NormalizePath(t.TempDir())
	aPath := tspath.ResolvePath(root, "a.ts")
	writeProgramBuildFixture(t, root, map[string]string{
		"tsconfig.json": `{"compilerOptions":{"noLib":true},"files":["a.ts"]}`,
		"a.ts":          "export const a = 1;\n",
	})

	valFS := valueBackedTestFS{FS: bundled.WrapFS(osvfs.FS())}
	session := NewSession(valFS)
	text, ok := session.ReadSnapshotFile(aPath)
	if !ok || text != "export const a = 1;\n" {
		t.Fatalf("ReadSnapshotFile on value-backed FS = (%q, %v)", text, ok)
	}
	aTarget := testLintTarget(valFS, root, aPath)
	declaration := &rslintconfig.ProjectDeclaration{
		Patterns:      rslintconfig.ProjectPaths{"./tsconfig.json"},
		BaseDirectory: root,
	}
	projects, err := session.BuildProjects(ProjectBuildRequest{
		Targets: target.Plan{Files: []target.File{aTarget}},
		Policies: map[target.File]rslintconfig.ProjectPolicy{
			aTarget: {ExplicitProject: declaration},
		},
		Scope:          ActiveOwners,
		SingleThreaded: true,
	})
	if err != nil || projects.Len() != 1 {
		t.Fatalf("BuildProjects on value-backed FS = (%d, %v)", projects.Len(), err)
	}
}

func TestOverlaySessionInvalidateSourceSnapshotsRotatesOverlayAndBaseGenerations(t *testing.T) {
	t.Run("mutable overlay map entry", func(t *testing.T) {
		root := tspath.NormalizePath(t.TempDir())
		filePath := tspath.ResolvePath(root, "virtual.ts")
		baseFS := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
		virtualFiles := map[string]string{filePath: "one"}
		overlay := hostfs.NewTypedOverlayVFS(baseFS, virtualFiles)

		session := NewOverlaySession(overlay)
		if got, ok := session.ReadSnapshotFile(filePath); !ok || got != "one" {
			t.Fatalf("initial ReadSnapshotFile = (%q, %v), want one", got, ok)
		}
		virtualFiles[filePath] = "two"
		session.InvalidateSourceSnapshots()
		if got, ok := session.ReadSnapshotFile(filePath); !ok || got != "two" {
			t.Fatalf("post-invalidation ReadSnapshotFile = (%q, %v), want two", got, ok)
		}

		// A package manifest is cached by both the metadata and source views.
		manifest := tspath.ResolvePath(root, "package.json")
		virtualFiles[manifest] = "{}"
		// Parent invalidation must also rotate child WithOverlay snapshot views.
		parent := NewSession(baseFS)
		child := parent.WithOverlay(overlay)
		if got, ok := child.ReadSnapshotFile(filePath); !ok || got != "two" {
			t.Fatalf("child initial ReadSnapshotFile = (%q, %v), want two", got, ok)
		}
		if got, ok := child.ReadSnapshotFile(manifest); !ok || got != "{}" {
			t.Fatalf("initial manifest = %q", got)
		}
		const updated = `{"type":"module"}`
		virtualFiles[manifest] = updated
		virtualFiles[filePath] = "three"
		parent.InvalidateSourceSnapshots()
		var readers sync.WaitGroup
		for range 8 {
			readers.Go(func() {
				if got, ok := child.ReadSnapshotFile(manifest); !ok || got != updated {
					t.Errorf("manifest after invalidation = %q", got)
				}
			})
		}
		readers.Wait()
		if got, ok := child.ReadSnapshotFile(filePath); !ok || got != "three" {
			t.Fatalf("child ReadSnapshotFile after parent invalidation = (%q, %v), want three", got, ok)
		}
	})

	t.Run("first read after overlay changes", func(t *testing.T) {
		const added, removed = "/repo/added.ts", "/repo/removed.ts"
		base := newProgramMetadataTestFS(map[string]string{added: "disk", removed: "disk"})
		files := map[string]string{removed: "original"}
		parent := NewSession(base)
		child := parent.WithOverlay(hostfs.NewTypedOverlayVFS(base, files))
		oldBase, oldChild := parent.SnapshotReader(), child.SnapshotReader()

		files[added] = "new"
		delete(files, removed)
		parent.InvalidateSourceSnapshots()
		for _, check := range []struct {
			read func(string) (string, bool)
			path string
			want string
		}{
			{oldChild, added, "disk"},
			{oldBase, added, "disk"},
			{oldChild, removed, "original"},
			{child.SnapshotReader(), added, "new"},
			{child.SnapshotReader(), removed, "disk"},
		} {
			if got, ok := check.read(check.path); !ok || got != check.want {
				t.Errorf("read(%q) = %q, %v, want %q", check.path, got, ok, check.want)
			}
		}
	})

	t.Run("disk metadata through a parent session and retained reader", func(t *testing.T) {
		root := tspath.NormalizePath(t.TempDir())
		manifest := tspath.ResolvePath(root, "package.json")
		writeProgramBuildFixture(t, root, map[string]string{"package.json": "{}"})
		base := projectfs.NewCachedDiskFS()
		parent := NewSession(base)
		child := parent.WithOverlay(hostfs.NewTypedOverlayVFS(parent.FS(), nil))
		read := child.SnapshotReader()
		if text, ok := read(manifest); !ok || text != "{}" {
			t.Fatalf("initial = %q, %v", text, ok)
		}
		const updated = `{"type":"module"}`
		writeProgramBuildFixture(t, root, map[string]string{"package.json": updated})
		parent.InvalidateSourceSnapshots()
		if text, ok := child.ReadSnapshotFile(manifest); !ok || text != updated {
			t.Fatalf("rotated = %q, %v", text, ok)
		}
		if text, ok := read(manifest); !ok || text != "{}" {
			t.Fatalf("retained = %q, %v", text, ok)
		}
	})

	t.Run("empty overlay over value-backed filesystem", func(t *testing.T) {
		root := tspath.NormalizePath(t.TempDir())
		diskPath := tspath.ResolvePath(root, "disk.ts")
		if err := os.WriteFile(diskPath, []byte("one"), 0o644); err != nil {
			t.Fatal(err)
		}
		valBase := valueBackedTestFS{FS: bundled.WrapFS(osvfs.FS())}
		overlay := hostfs.NewTypedOverlayVFS(valBase, nil)
		session := NewOverlaySession(overlay)

		if got, ok := session.ReadSnapshotFile(diskPath); !ok || got != "one" {
			t.Fatalf("initial ReadSnapshotFile = (%q, %v), want one", got, ok)
		}
		if err := os.WriteFile(diskPath, []byte("two"), 0o644); err != nil {
			t.Fatal(err)
		}
		session.InvalidateSourceSnapshots()
		if got, ok := session.ReadSnapshotFile(diskPath); !ok || got != "two" {
			t.Fatalf("post-invalidation ReadSnapshotFile = (%q, %v), want two", got, ok)
		}
	})
}

func TestSessionWithOverlay_InvalidatesJsoncProjectAndExtendedConfigs(t *testing.T) {
	for _, disableMetadataCache := range []bool{false, true} {
		name := "metadata_cache_enabled"
		if disableMetadataCache {
			name = "metadata_cache_disabled"
		}
		t.Run(name, func(t *testing.T) {
			if disableMetadataCache {
				t.Setenv("RSLINT_DISABLE_PROGRAM_METADATA_CACHE", "1")
			}
			root := tspath.NormalizePath(t.TempDir())
			writeProgramBuildFixture(t, root, map[string]string{
				"base.jsonc":   "// extended jsonc\n{\n  \"compilerOptions\": { \"noImplicitAny\": false }\n}\n",
				"checks.jsonc": "// custom project config\n{\n  \"extends\": \"./base.jsonc\",\n  \"compilerOptions\": { \"noLib\": true, \"strict\": false },\n  \"files\": [\"a.ts\"]\n}\n",
				"a.ts":         "export function f(x) { return x; }\n",
			})

			aPath := tspath.ResolvePath(root, "a.ts")
			checksPath := tspath.ResolvePath(root, "checks.jsonc")
			basePath := tspath.ResolvePath(root, "base.jsonc")
			baseFS := bundled.WrapFS(cachedvfs.From(osvfs.FS()))

			aTarget := testLintTarget(baseFS, root, aPath)
			declaration := &rslintconfig.ProjectDeclaration{
				Patterns:      rslintconfig.ProjectPaths{"./checks.jsonc"},
				BaseDirectory: root,
			}
			req := ProjectBuildRequest{
				Targets: target.Plan{Files: []target.File{aTarget}},
				Policies: map[target.File]rslintconfig.ProjectPolicy{
					aTarget: {ExplicitProject: declaration},
				},
				Scope:          ActiveOwners,
				SingleThreaded: true,
			}

			session := NewSession(baseFS)
			session.EnableASTReuse()
			initialSet, err := session.BuildProjects(req)
			if err != nil || initialSet.Len() != 1 {
				t.Fatalf("initial BuildProjects: len=%d err=%v", initialSet.Len(), err)
			}
			if got := initialSet.Programs()[0].Options().Strict; got != core.TSFalse {
				t.Fatalf("initial Strict = %v, want false", got)
			}

			// Overlay modifies checks.jsonc (strict: false -> true).
			overlayProject := hostfs.NewTypedOverlayVFS(baseFS, map[string]string{
				checksPath: "{\n  \"extends\": \"./base.jsonc\",\n  \"compilerOptions\": { \"noLib\": true, \"strict\": true },\n  \"files\": [\"a.ts\"]\n}\n",
			})
			reusedProject := session.WithOverlay(overlayProject)
			projectSet, err := reusedProject.BuildProjects(req)
			if err != nil || projectSet.Len() != 1 {
				t.Fatalf("reused BuildProjects after checks.jsonc update: len=%d err=%v", projectSet.Len(), err)
			}
			freshProject, err := NewSession(overlayProject).BuildProjects(req)
			if err != nil || freshProject.Len() != 1 {
				t.Fatalf("fresh BuildProjects: len=%d err=%v", freshProject.Len(), err)
			}
			if got, want := projectSet.Programs()[0].Options().Strict, freshProject.Programs()[0].Options().Strict; got != core.TSTrue || got != want {
				t.Fatalf("reused Strict after checks.jsonc overlay = %v, fresh = %v, want true", got, want)
			}

			// Overlay modifies extended base.jsonc (noImplicitAny: false -> true).
			overlayExt := hostfs.NewTypedOverlayVFS(baseFS, map[string]string{
				basePath: "{\n  \"compilerOptions\": { \"noImplicitAny\": true }\n}\n",
			})
			reusedExt := session.WithOverlay(overlayExt)
			extSet, err := reusedExt.BuildProjects(req)
			if err != nil || extSet.Len() != 1 {
				t.Fatalf("reused BuildProjects after base.jsonc update: len=%d err=%v", extSet.Len(), err)
			}
			if got := extSet.Programs()[0].Options().NoImplicitAny; got != core.TSTrue {
				t.Fatalf("reused NoImplicitAny after base.jsonc overlay = %v, want true", got)
			}
		})
	}
}

type overlayProbeCountingFS struct {
	vfs.FS
	mu         sync.Mutex
	fileExists map[string]int
	realPaths  map[string]int
}

func (f *overlayProbeCountingFS) resetCounts() {
	f.mu.Lock()
	defer f.mu.Unlock()
	clear(f.fileExists)
	clear(f.realPaths)
}

func (f *overlayProbeCountingFS) FileExists(path tspath.RootedFilePath) bool {
	norm := tspath.NormalizePath(path.AsString())
	f.mu.Lock()
	f.fileExists[norm]++
	f.mu.Unlock()
	return f.FS.FileExists(path)
}

func (f *overlayProbeCountingFS) Realpath(path tspath.RootedPath) tspath.RootedPath {
	norm := tspath.NormalizePath(path.AsString())
	f.mu.Lock()
	f.realPaths[norm]++
	f.mu.Unlock()
	return f.FS.Realpath(path)
}

func (f *overlayProbeCountingFS) fileExistsCount(path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.fileExists[tspath.NormalizePath(path)]
}

func (f *overlayProbeCountingFS) realPathCount(path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.realPaths[tspath.NormalizePath(path)]
}

func TestSessionWithOverlayMissingFileProbes(t *testing.T) {
	const app = "/p/app.ts"
	for _, wrapped := range []bool{false, true} {
		base := &overlayProbeCountingFS{
			FS:         newBindingIndexTestFS([]string{app}, nil),
			fileExists: make(map[string]int), realPaths: make(map[string]int),
		}
		var fs vfs.FS = hostfs.NewTypedOverlayVFS(base, map[string]string{app: "export {};"})
		if wrapped {
			fs = newProgramMetadataFS(fs)
		}
		session := NewOverlaySession(fs)
		session.EnableASTReuse()
		missing := tspath.RootedFilePathFromAbsolute("/p/missing.ts")
		if session.FS().FileExists(missing) || base.fileExistsCount(missing.AsString()) != 1 {
			t.Errorf("wrapped=%v: expected a miss and exactly one base lookup", wrapped)
		}
	}
}

func TestSessionWithOverlayServiceProbes(t *testing.T) {
	const root, app = "/p", "/p/src/app.ts"
	base := newBindingIndexTestFS([]string{app, "/p/tsconfig.json"}, nil)
	base.files[app] = "export const app = 1;"
	base.files["/p/tsconfig.json"] = `{"compilerOptions":{"noLib":true},"files":["src/app.ts"]}`
	base.FS = hostfs.NewTypedOverlayVFS(base.FS, base.files)
	fs := &overlayProbeCountingFS{FS: bundled.WrapFS(base), fileExists: make(map[string]int), realPaths: make(map[string]int)}
	file := testLintTarget(fs, root, app)
	req := ProjectBuildRequest{
		Targets:  target.Plan{Files: []target.File{file}},
		Policies: map[target.File]rslintconfig.ProjectPolicy{file: {ServiceRootDirectory: root}},
		Scope:    ActiveOwners, SingleThreaded: true,
	}
	load := func(s *Session) {
		t.Helper()
		set, err := s.BuildProjects(req)
		if err != nil || set.Len() != 1 {
			t.Fatalf("projects=%d err=%v", set.Len(), err)
		}
	}
	s := NewSession(fs)
	s.EnableASTReuse()
	load(s)
	fs.resetCounts()
	load(s.WithOverlay(hostfs.NewTypedOverlayVFS(fs, map[string]string{app: "export const app = 2;"})))
	for _, path := range []string{"/p/src/tsconfig.json", "/p/src/jsconfig.json"} {
		if probes, realPaths := fs.fileExistsCount(path), fs.realPathCount(path); probes != 1 || realPaths != 1 {
			t.Errorf("%s: FileExists=%d, Realpath=%d, want one of each", path, probes, realPaths)
		}
	}
}

func TestSessionWithOverlay_DeduplicatesOverlayInvalidationProbes(t *testing.T) {
	realDir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := tspath.NormalizePath(realDir)
	writeProgramBuildFixture(t, root, map[string]string{
		"tsconfig.json": `{"compilerOptions":{"noLib":true,"strict":true},"files":["app.ts"]}`,
		"app.ts":        "export const app = 1;\n",
		"manifest.js":   `{"name":"probe-count-fixture"}`,
	})
	manifestPath := tspath.ResolvePath(root, "manifest.js")
	pkgLinkPath := tspath.ResolvePath(root, "package.json")
	if err := os.Symlink(manifestPath, pkgLinkPath); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	appPath := tspath.ResolvePath(root, "app.ts")
	tsconfigPath := tspath.ResolvePath(root, "tsconfig.json")

	rawFS := bundled.WrapFS(osvfs.FS())
	countingFS := &overlayProbeCountingFS{
		FS:         rawFS,
		fileExists: make(map[string]int),
		realPaths:  make(map[string]int),
	}
	appTarget := testLintTarget(rawFS, root, appPath)
	decl := &rslintconfig.ProjectDeclaration{
		Patterns:      rslintconfig.ProjectPaths{"./tsconfig.json"},
		BaseDirectory: root,
	}
	req := ProjectBuildRequest{
		Configs: map[string]rslintconfig.RslintConfig{
			root: {{
				Files: []string{"**/*.ts"},
				LanguageOptions: &rslintconfig.LanguageOptions{
					ParserOptions: &rslintconfig.ParserOptions{
						Project: rslintconfig.ProjectPaths{"./tsconfig.json"},
					},
				},
			}},
		},
		Targets: target.Plan{Files: []target.File{appTarget}},
		Policies: map[target.File]rslintconfig.ProjectPolicy{
			appTarget: {ExplicitProject: decl},
		},
		Scope:          ActiveOwners,
		SingleThreaded: true,
	}

	session := NewSession(countingFS)
	session.EnableASTReuse()
	missing := tspath.ResolvePath(root, "absent.ts")
	repeated := tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(root, "repeated.ts"))
	if session.FS().FileExists(tspath.RootedFilePathFromAbsolute(missing)) || session.FS().FileExists(repeated) {
		t.Fatal("unexpected file")
	}
	set0, err := session.BuildProjects(req)
	if err != nil || set0.Len() != 1 {
		t.Fatalf("round 0 BuildProjects: len=%d err=%v", set0.Len(), err)
	}
	if got := countingFS.fileExistsCount(missing); got != 1 {
		t.Fatalf("first publication made %d lookups for absent.ts, want 1", got)
	}
	metaGen0 := set0.Programs()[0].ProjectKey()
	if metaGen0 == (lintprogram.ProjectKey{}) {
		t.Fatal("expected nonzero ProjectKey on reusable loader Program")
	}

	countingFS.resetCounts()
	overlay := hostfs.NewTypedOverlayVFS(countingFS, map[string]string{
		appPath: "export const app = 2;\n",
	})
	round1 := session.WithOverlay(overlay)
	before := countingFS.fileExistsCount(manifestPath)
	if !round1.FS().FileExists(tspath.RootedFilePathFromAbsolute(manifestPath)) || countingFS.fileExistsCount(manifestPath) != before+1 {
		t.Fatal("an unchanged dependency should require exactly one base existence check")
	}
	fallback := round1.takePlannedFallback(req)
	if fallback == nil {
		t.Fatal("expected cached project plan to be returned for existing app.ts edit")
	}
	if got := countingFS.fileExistsCount(appPath); got != 1 {
		t.Fatalf("FileExists(app.ts) count before returning cached plan = %d, want 1", got)
	}
	if got := countingFS.realPathCount(tsconfigPath); got != 1 {
		t.Fatalf("Realpath(tsconfig.json) count before returning cached plan = %d, want 1", got)
	}

	// Rebuilding on another fresh overlay child must preserve ProjectKey
	// for app.ts edits while rotating ProjectKey when symlinked manifest.js
	// modifies package.json.
	round1Build := session.WithOverlay(overlay)
	if round1Build.FS().FileExists(repeated) {
		t.Fatal("unexpected file after overlay")
	}
	set1, err := round1Build.BuildProjects(req)
	if err != nil || set1.Len() != 1 {
		t.Fatalf("round 1 BuildProjects: len=%d err=%v", set1.Len(), err)
	}
	if got := countingFS.fileExistsCount(repeated.AsString()); got != 1 {
		t.Fatalf("an already confirmed miss was probed %d times, want 1", got)
	}
	if got := countingFS.fileExistsCount(missing); got != 1 {
		t.Fatalf("next publication made %d lookups for absent.ts, want 1", got)
	}
	if set1.Programs()[0].ProjectKey() != metaGen0 {
		t.Fatal("ProjectKey changed unexpectedly for pure source edit")
	}

	manifestOverlay := hostfs.NewTypedOverlayVFS(countingFS, map[string]string{
		manifestPath: `{"name":"probe-count-fixture","type":"module"}`,
	})
	round2 := session.WithOverlay(manifestOverlay)
	set2, err := round2.BuildProjects(req)
	if err != nil || set2.Len() != 1 {
		t.Fatalf("round 2 BuildProjects: len=%d err=%v", set2.Len(), err)
	}
	if set2.Programs()[0].ProjectKey() == metaGen0 {
		t.Fatal("ProjectKey did not rotate after symlinked package.json target changed")
	}
}

func TestSessionWithOverlay_RevalidatesReplacedProjectPlan(t *testing.T) {
	for _, disableMetadataCache := range []bool{false, true} {
		name := "metadata_cache_enabled"
		if disableMetadataCache {
			name = "metadata_cache_disabled"
		}
		t.Run(name, func(t *testing.T) {
			if disableMetadataCache {
				t.Setenv("RSLINT_DISABLE_PROGRAM_METADATA_CACHE", "1")
			}
			root := tspath.NormalizePath(t.TempDir())
			writeProgramBuildFixture(t, root, map[string]string{
				"proj-a/tsconfig.json": `{"compilerOptions":{"noLib":true,"strict":false},"files":["a.ts"]}`,
				"proj-a/a.ts":          "export const a = 1;\n",
				"proj-b/tsconfig.json": `{"compilerOptions":{"noLib":true,"strict":false},"files":["b.ts"]}`,
				"proj-b/b.ts":          "export const b = 2;\n",
			})
			aPath := tspath.ResolvePath(root, "proj-a/a.ts")
			bPath := tspath.ResolvePath(root, "proj-b/b.ts")
			tsconfigB := tspath.ResolvePath(root, "proj-b/tsconfig.json")

			baseFS := bundled.WrapFS(osvfs.FS())
			aTarget := testLintTarget(baseFS, root, aPath)
			bTarget := testLintTarget(baseFS, root, bPath)
			declA := &rslintconfig.ProjectDeclaration{
				Patterns:      rslintconfig.ProjectPaths{"./proj-a/tsconfig.json"},
				BaseDirectory: root,
			}
			declB := &rslintconfig.ProjectDeclaration{
				Patterns:      rslintconfig.ProjectPaths{"./proj-b/tsconfig.json"},
				BaseDirectory: root,
			}
			reqA := ProjectBuildRequest{
				Configs: map[string]rslintconfig.RslintConfig{
					root: {{
						Files: []string{"proj-a/**/*.ts"},
						LanguageOptions: &rslintconfig.LanguageOptions{
							ParserOptions: &rslintconfig.ParserOptions{Project: declA.Patterns},
						},
					}},
				},
				Targets:        target.Plan{Files: []target.File{aTarget}},
				Policies:       map[target.File]rslintconfig.ProjectPolicy{aTarget: {ExplicitProject: declA}},
				Scope:          ActiveOwners,
				SingleThreaded: true,
			}
			reqB := ProjectBuildRequest{
				Configs: map[string]rslintconfig.RslintConfig{
					root: {{
						Files: []string{"proj-b/**/*.ts"},
						LanguageOptions: &rslintconfig.LanguageOptions{
							ParserOptions: &rslintconfig.ParserOptions{Project: declB.Patterns},
						},
					}},
				},
				Targets:        target.Plan{Files: []target.File{bTarget}},
				Policies:       map[target.File]rslintconfig.ProjectPolicy{bTarget: {ExplicitProject: declB}},
				Scope:          ActiveOwners,
				SingleThreaded: true,
			}

			parent := NewSession(baseFS)
			parent.EnableASTReuse()
			if setA, err := parent.BuildProjects(reqA); err != nil || setA.Len() != 1 {
				t.Fatalf("parent BuildProjects(A): len=%d err=%v", setA.Len(), err)
			}

			overlayB := hostfs.NewTypedOverlayVFS(baseFS, map[string]string{
				tsconfigB: `{"compilerOptions":{"noLib":true,"strict":true},"files":["b.ts"]}`,
			})
			child := parent.WithOverlay(overlayB)

			parent.ReleaseBuildCache()
			parentSetB, err := parent.BuildProjects(reqB)
			if err != nil || parentSetB.Len() != 1 {
				t.Fatalf("parent BuildProjects(B): len=%d err=%v", parentSetB.Len(), err)
			}
			if got := parentSetB.Programs()[0].Options().Strict; got != core.TSFalse {
				t.Fatalf("parent Strict on disk = %v, want false", got)
			}

			childSetB, err := child.BuildProjects(reqB)
			if err != nil || childSetB.Len() != 1 {
				t.Fatalf("child BuildProjects(B): len=%d err=%v", childSetB.Len(), err)
			}
			freshSetB, err := NewSession(overlayB).BuildProjects(reqB)
			if err != nil || freshSetB.Len() != 1 {
				t.Fatalf("fresh BuildProjects(B): len=%d err=%v", freshSetB.Len(), err)
			}
			if got, want := childSetB.Programs()[0].Options().Strict, freshSetB.Programs()[0].Options().Strict; got != core.TSTrue || got != want {
				t.Fatalf("child Strict after parent replaced plan = %v, fresh = %v, want true", got, want)
			}
		})
	}
}

func TestSessionWithOverlay_InvalidatesProjectPlanWhenPackageExtendsManifestChanges(t *testing.T) {
	for _, disableMetadataCache := range []bool{false, true} {
		name := "metadata_cache_enabled"
		if disableMetadataCache {
			name = "metadata_cache_disabled"
		}
		t.Run(name, func(t *testing.T) {
			if disableMetadataCache {
				t.Setenv("RSLINT_DISABLE_PROGRAM_METADATA_CACHE", "1")
			}
			realDir, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			root := tspath.NormalizePath(realDir)
			writeProgramBuildFixture(t, root, map[string]string{
				"manifest-data.json":             `{"name":"policy","tsconfig":"./loose.json"}`,
				"node_modules/policy/loose.json": `{"compilerOptions":{"strictNullChecks":false}}`,
				"node_modules/policy/tight.json": `{"compilerOptions":{"strictNullChecks":true}}`,
				"tsconfig.json":                  `{"extends":"policy","compilerOptions":{"noLib":true},"files":["app.ts"]}`,
				"app.ts":                         "export const result: string = null;\n",
			})
			manifestDataPath := tspath.ResolvePath(root, "manifest-data.json")
			policyPkgPath := tspath.ResolvePath(root, "node_modules/policy/package.json")
			aliasEditPath := tspath.ResolvePath(root, "policy-manifest.js")
			if err := os.Symlink(manifestDataPath, policyPkgPath); err != nil {
				t.Skipf("symlink unavailable: %v", err)
			}
			if err := os.Symlink(manifestDataPath, aliasEditPath); err != nil {
				t.Skipf("symlink unavailable: %v", err)
			}

			appPath := tspath.ResolvePath(root, "app.ts")
			baseFS := bundled.WrapFS(osvfs.FS())
			appTarget := testLintTarget(baseFS, root, appPath)
			decl := &rslintconfig.ProjectDeclaration{
				Patterns:      rslintconfig.ProjectPaths{"./tsconfig.json"},
				BaseDirectory: root,
			}

			for _, scope := range []struct {
				name   string
				scope  ProjectScope
				policy rslintconfig.ProjectPolicy
			}{
				{
					name:   "all_declared",
					scope:  AllDeclared,
					policy: rslintconfig.ProjectPolicy{ExplicitProject: decl},
				},
				{
					name:   "active_owners",
					scope:  ActiveOwners,
					policy: rslintconfig.ProjectPolicy{ExplicitProject: decl},
				},
				{
					name:   "project_service",
					scope:  ActiveOwners,
					policy: rslintconfig.ProjectPolicy{ServiceRootDirectory: root, DefaultProjectDisabled: true},
				},
			} {
				t.Run(scope.name, func(t *testing.T) {
					req := ProjectBuildRequest{
						Configs: map[string]rslintconfig.RslintConfig{
							root: {{
								Files: []string{"**/*.ts"},
								LanguageOptions: &rslintconfig.LanguageOptions{
									ParserOptions: &rslintconfig.ParserOptions{Project: decl.Patterns},
								},
							}},
						},
						Targets:        target.Plan{Files: []target.File{appTarget}},
						Policies:       map[target.File]rslintconfig.ProjectPolicy{appTarget: scope.policy},
						Scope:          scope.scope,
						SingleThreaded: true,
					}

					session := NewSession(baseFS)
					session.EnableASTReuse()
					initialSet, err := session.BuildProjects(req)
					if err != nil || initialSet.Len() != 1 {
						t.Fatalf("initial BuildProjects: len=%d err=%v", initialSet.Len(), err)
					}
					if got := initialSet.Programs()[0].Options().StrictNullChecks; got != core.TSFalse {
						t.Fatalf("initial StrictNullChecks = %v, want false", got)
					}

					updatedManifest := `{"name":"policy","tsconfig":"./tight.json"}`
					overlay := hostfs.NewTypedOverlayVFS(baseFS, map[string]string{
						aliasEditPath:    updatedManifest,
						manifestDataPath: updatedManifest,
					})
					round1 := session.WithOverlay(overlay)
					reusedSet, err := round1.BuildProjects(req)
					if err != nil || reusedSet.Len() != 1 {
						t.Fatalf("reused BuildProjects: len=%d err=%v", reusedSet.Len(), err)
					}
					freshSet, err := NewSession(overlay).BuildProjects(req)
					if err != nil || freshSet.Len() != 1 {
						t.Fatalf("fresh BuildProjects: len=%d err=%v", freshSet.Len(), err)
					}
					if got, want := reusedSet.Programs()[0].Options().StrictNullChecks, freshSet.Programs()[0].Options().StrictNullChecks; got != core.TSTrue || got != want {
						t.Fatalf("reused StrictNullChecks = %v, fresh = %v, want true", got, want)
					}
				})
			}
		})
	}
}

func TestSessionWithOverlay_PropagatesNestedCachedExtendsDependencies(t *testing.T) {
	for _, clearPlanOnly := range []bool{false, true} {
		mode := "with_project_plan"
		if clearPlanOnly {
			mode = "cleared_project_plan"
		}
		t.Run(mode, func(t *testing.T) {
			root := tspath.NormalizePath(t.TempDir())
			writeProgramBuildFixture(t, root, map[string]string{
				"leaf.json":     `{"compilerOptions":{"strictNullChecks":false}}`,
				"middle.json":   `{"extends":"./leaf.json","compilerOptions":{}}`,
				"top.json":      `{"extends":"./middle.json","compilerOptions":{}}`,
				"tsconfig.json": `{"extends":["./middle.json","./top.json"],"compilerOptions":{"noLib":true},"files":["app.ts"]}`,
				"app.ts":        "export const result: string = null;\n",
			})
			appPath := tspath.ResolvePath(root, "app.ts")
			leafPath := tspath.ResolvePath(root, "leaf.json")

			baseFS := bundled.WrapFS(osvfs.FS())
			appTarget := testLintTarget(baseFS, root, appPath)
			decl := &rslintconfig.ProjectDeclaration{
				Patterns:      rslintconfig.ProjectPaths{"./tsconfig.json"},
				BaseDirectory: root,
			}
			req := ProjectBuildRequest{
				Configs: map[string]rslintconfig.RslintConfig{
					root: {{
						Files: []string{"**/*.ts"},
						LanguageOptions: &rslintconfig.LanguageOptions{
							ParserOptions: &rslintconfig.ParserOptions{Project: decl.Patterns},
						},
					}},
				},
				Targets:        target.Plan{Files: []target.File{appTarget}},
				Policies:       map[target.File]rslintconfig.ProjectPolicy{appTarget: {ExplicitProject: decl}},
				Scope:          ActiveOwners,
				SingleThreaded: true,
			}

			session := NewSession(baseFS)
			session.EnableASTReuse()
			initialSet, err := session.BuildProjects(req)
			if err != nil || initialSet.Len() != 1 {
				t.Fatalf("initial BuildProjects: len=%d err=%v", initialSet.Len(), err)
			}
			if got := initialSet.Programs()[0].Options().StrictNullChecks; got != core.TSFalse {
				t.Fatalf("initial StrictNullChecks = %v, want false", got)
			}
			if clearPlanOnly {
				session.reuseState.projectPlan = nil
			}

			overlay := hostfs.NewTypedOverlayVFS(baseFS, map[string]string{
				leafPath: `{"compilerOptions":{"strictNullChecks":true}}`,
			})
			round1 := session.WithOverlay(overlay)
			reusedSet, err := round1.BuildProjects(req)
			if err != nil || reusedSet.Len() != 1 {
				t.Fatalf("reused BuildProjects: len=%d err=%v", reusedSet.Len(), err)
			}
			freshSet, err := NewSession(overlay).BuildProjects(req)
			if err != nil || freshSet.Len() != 1 {
				t.Fatalf("fresh BuildProjects: len=%d err=%v", freshSet.Len(), err)
			}
			if got, want := reusedSet.Programs()[0].Options().StrictNullChecks, freshSet.Programs()[0].Options().StrictNullChecks; got != core.TSTrue || got != want {
				t.Fatalf("reused StrictNullChecks = %v, fresh = %v, want true", got, want)
			}
		})
	}
}

func TestProgramMetadataFSOverlayCoalescesConcurrentManifestRealpathAndRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const (
			pkgPath = "/repo/package.json"
			appPath = "/repo/app.ts"
			pkgJSON = `{"name":"coalesce-fixture"}`
		)
		var (
			realpathCalls atomic.Int32
			readCalls     atomic.Int32
			releaseGate   = make(chan struct{})
			releaseOnce   sync.Once
		)
		releaseAll := func() {
			releaseOnce.Do(func() { close(releaseGate) })
		}
		defer releaseAll()

		base := &parallelProgramTestFS{
			FS: newBindingIndexTestFS(nil, nil),
			directoryExists: func(path tspath.RootedDirectoryPath) bool {
				return path == "/repo" || path == "/"
			},
			fileExists: func(path tspath.RootedFilePath) bool {
				p := path.AsString()
				return p == pkgPath || p == appPath
			},
			readFile: func(path tspath.RootedFilePath) (string, bool) {
				if path.AsString() == pkgPath {
					readCalls.Add(1)
					return pkgJSON, true
				}
				return "", false
			},
			realpath: func(path tspath.RootedPath) tspath.RootedPath {
				if path.AsString() == pkgPath {
					realpathCalls.Add(1)
					<-releaseGate
				}
				return path
			},
		}

		parent := NewSession(base)
		parent.EnableASTReuse()
		overlay := hostfs.NewTypedOverlayVFS(base, map[string]string{
			appPath: "export const app = 2;\n",
		})
		child := parent.WithOverlay(overlay)
		fsys := child.FS()

		const readers = 16
		start := make(chan struct{})
		var ready sync.WaitGroup
		ready.Add(readers)
		type readOutcome struct {
			content string
			ok      bool
		}
		results := make(chan readOutcome, readers)
		for range readers {
			go func() {
				ready.Done()
				<-start
				content, ok := fsys.ReadFile(pkgPath)
				results <- readOutcome{content: content, ok: ok}
			}()
		}
		ready.Wait()
		close(start)

		synctest.Wait()
		if got := realpathCalls.Load(); got != 1 {
			t.Fatalf("underlying Realpath(package.json) calls while first lookup held open = %d, want 1", got)
		}
		releaseAll()

		for range readers {
			got := <-results
			if !got.ok || got.content != pkgJSON {
				t.Fatalf("concurrent ReadFile(package.json) = (%q, %v), want (%q, true)", got.content, got.ok, pkgJSON)
			}
		}
		if got := realpathCalls.Load(); got != 1 {
			t.Fatalf("total Realpath(package.json) calls across %d readers = %d, want 1", readers, got)
		}
		if got := readCalls.Load(); got != 1 {
			t.Fatalf("total ReadFile(package.json) calls across %d readers = %d, want 1", readers, got)
		}
	})
}

func TestDiscoverServiceProjectsParallelParity(t *testing.T) {
	assertPlanParity := func(t *testing.T, seqPlan, parPlan projectPlan, files []target.File) {
		t.Helper()
		if len(seqPlan.specs) != len(parPlan.specs) {
			t.Fatalf("spec count mismatch: parallel=%d, singleThreaded=%d", len(parPlan.specs), len(seqPlan.specs))
		}
		for i := range seqPlan.specs {
			if seqPlan.specs[i].tsconfigPath != parPlan.specs[i].tsconfigPath ||
				seqPlan.specs[i].programCwd != parPlan.specs[i].programCwd ||
				seqPlan.specs[i].sourceReferences != parPlan.specs[i].sourceReferences {
				t.Fatalf("spec[%d] mismatch:\n parallel=%+v\n sequential=%+v", i, parPlan.specs[i], seqPlan.specs[i])
			}
		}
		for _, f := range files {
			got := parPlan.targetProjects[f]
			want := seqPlan.targetProjects[f]
			if !slices.Equal(got, want) {
				t.Fatalf("targetProjects[%q]: parallel=%v, singleThreaded=%v", f.Path, got, want)
			}
		}
	}

	t.Run("multi-package-56-tsconfigs", func(t *testing.T) {
		root := tspath.NormalizePath(t.TempDir())
		const numPackages = 56
		fixture := map[string]string{
			"tsconfig.base.json": `{"compilerOptions":{"noLib":true,"strict":true}}`,
			"tsconfig.json":      `{"extends":"./tsconfig.base.json","include":["fallback/**/*.ts"]}`,
			"fallback/orphan.ts": "export const orphan: number = 'bad';\n",
			"unowned/gap.ts":     "export const gap = 1;\n",
		}
		targetPaths := make([]string, 0, numPackages*2+4)
		for i := range numPackages {
			dir := fmt.Sprintf("packages/pkg%02d", i)
			f1 := dir + "/src/index.ts"
			f2 := dir + "/src/util.ts"
			fixture[f1] = fmt.Sprintf("export const pkg%02d: number = %d;\n", i, i)
			fixture[f2] = fmt.Sprintf("export const util%02d = %d;\n", i, i)
			targetPaths = append(targetPaths, tspath.ResolvePath(root, f1), tspath.ResolvePath(root, f2))
			switch i % 10 {
			case 0:
				// Directory with both tsconfig.json (partial) and jsconfig.json (rest)
				fixture[dir+"/tsconfig.json"] = `{"extends":"../../tsconfig.base.json","files":["src/index.ts"]}`
				fixture[dir+"/jsconfig.json"] = `{"extends":"../../tsconfig.base.json","files":["src/util.ts"]}`
			case 1:
				// jsconfig.json only
				fixture[dir+"/jsconfig.json"] = `{"extends":"../../tsconfig.base.json","include":["src/**/*.ts"]}`
			case 2:
				// disableSolutionSearching stops fallthrough for excluded sibling
				fixture[dir+"/tsconfig.json"] = `{"extends":"../../tsconfig.base.json","compilerOptions":{"disableSolutionSearching":true},"files":["src/index.ts"]}`
			default:
				fixture[dir+"/tsconfig.json"] = `{"extends":"../../tsconfig.base.json","include":["src/**/*.ts"]}`
			}
		}
		targetPaths = append(targetPaths,
			tspath.ResolvePath(root, "fallback/orphan.ts"),
			tspath.ResolvePath(root, "unowned/gap.ts"),
		)
		writeProgramBuildFixture(t, root, fixture)

		disk := bundled.WrapFS(osvfs.FS())
		files := make([]target.File, len(targetPaths))
		policies := make(map[target.File]rslintconfig.ProjectPolicy, len(targetPaths))
		for i, p := range targetPaths {
			files[i] = testLintTarget(disk, root, p)
			policies[files[i]] = rslintconfig.ProjectPolicy{ServiceRootDirectory: root}
		}

		for _, reuseASTs := range []bool{false, true} {
			seqSession := NewSession(disk)
			parSession := NewSession(disk)
			if reuseASTs {
				seqSession.EnableASTReuse()
				parSession.EnableASTReuse()
			}
			seqReq := ProjectBuildRequest{
				Targets: target.Plan{Files: files}, Policies: policies,
				Scope: ActiveOwners, SingleThreaded: true,
			}
			parReq := ProjectBuildRequest{
				Targets: target.Plan{Files: files}, Policies: policies,
				Scope: ActiveOwners, SingleThreaded: false,
			}

			seqPlan, err := seqSession.prepareProjectPlan(seqReq)
			if err != nil {
				t.Fatalf("reuseASTs=%v sequential prepareProjectPlan: %v", reuseASTs, err)
			}
			parPlan, err := parSession.prepareProjectPlan(parReq)
			if err != nil {
				t.Fatalf("reuseASTs=%v parallel prepareProjectPlan: %v", reuseASTs, err)
			}
			assertPlanParity(t, seqPlan, parPlan, files)
			if len(parPlan.specs) < numPackages {
				t.Fatalf("expected >= %d discovered projects, got %d", numPackages, len(parPlan.specs))
			}

			// Verify full BuildProjects parity including diagnostic output on fallback/orphan.ts.
			seqSet, err := seqSession.BuildProjects(seqReq)
			if err != nil {
				t.Fatalf("reuseASTs=%v sequential BuildProjects: %v", reuseASTs, err)
			}
			parSet, err := parSession.BuildProjects(parReq)
			if err != nil {
				t.Fatalf("reuseASTs=%v parallel BuildProjects: %v", reuseASTs, err)
			}
			if seqSet.Len() != parSet.Len() {
				t.Fatalf("reuseASTs=%v BuildProjects len: parallel=%d, sequential=%d", reuseASTs, parSet.Len(), seqSet.Len())
			}
			orphanPath := tspath.ResolvePath(root, "fallback/orphan.ts")
			diagCodes := func(set ProjectSet) []int {
				for _, p := range set.Programs() {
					if sf := p.GetSourceFile(orphanPath); sf != nil {
						var codes []int
						for _, d := range p.NoEmitDiagnostics(t.Context()) {
							codes = append(codes, int(d.Code()))
						}
						slices.Sort(codes)
						return codes
					}
				}
				return nil
			}
			if got, want := diagCodes(parSet), diagCodes(seqSet); !slices.Equal(got, want) || len(got) == 0 {
				t.Fatalf("reuseASTs=%v orphan diagnostics: parallel=%v, sequential=%v", reuseASTs, got, want)
			}
		}
	})

	t.Run("shadowed-broken-ancestor-tsconfig", func(t *testing.T) {
		root := tspath.NormalizePath(t.TempDir())
		const numPackages = 16
		fixture := map[string]string{
			"tsconfig.json":     `{"compilerOptions":{"noLib":true}}`,
			"unshadowed/err.ts": "export const e = 1;\n",
		}
		shadowedPaths := make([]string, 0, numPackages)
		for i := range numPackages {
			dir := fmt.Sprintf("pkg%02d", i)
			fixture[dir+"/tsconfig.json"] = `{"compilerOptions":{"noLib":true},"files":["index.ts"]}`
			fixture[dir+"/index.ts"] = fmt.Sprintf("export const v = %d;\n", i)
			shadowedPaths = append(shadowedPaths, tspath.ResolvePath(root, dir+"/index.ts"))
		}
		writeProgramBuildFixture(t, root, fixture)

		brokenRootCfg := tspath.ResolvePath(root, "tsconfig.json")
		var brokenReads atomic.Int32
		rawDisk := bundled.WrapFS(osvfs.FS())
		fsys := &parallelProgramTestFS{
			FS: rawDisk,
			readFile: func(path tspath.RootedFilePath) (string, bool) {
				if path.AsString() == brokenRootCfg {
					brokenReads.Add(1)
					return "", false
				}
				return rawDisk.ReadFile(path)
			},
		}

		shadowedFiles := make([]target.File, len(shadowedPaths))
		shadowedPolicies := make(map[target.File]rslintconfig.ProjectPolicy, len(shadowedPaths))
		for i, p := range shadowedPaths {
			shadowedFiles[i] = testLintTarget(rawDisk, root, p)
			shadowedPolicies[shadowedFiles[i]] = rslintconfig.ProjectPolicy{ServiceRootDirectory: root}
		}

		// When all targets are owned by nearer valid tsconfigs, the broken ancestor
		// must never be read or surface an error in either serial or parallel mode.
		for _, singleThreaded := range []bool{true, false} {
			brokenReads.Store(0)
			s := NewSession(fsys)
			s.EnableASTReuse()
			req := ProjectBuildRequest{
				Targets: target.Plan{Files: shadowedFiles}, Policies: shadowedPolicies,
				Scope: ActiveOwners, SingleThreaded: singleThreaded,
			}
			set, err := s.BuildProjects(req)
			if err != nil {
				t.Fatalf("singleThreaded=%v shadowed broken ancestor unexpectedly failed: %v", singleThreaded, err)
			}
			if set.Len() != numPackages {
				t.Fatalf("singleThreaded=%v got %d projects, want %d", singleThreaded, set.Len(), numPackages)
			}
			if got := brokenReads.Load(); got != 0 {
				t.Fatalf("singleThreaded=%v broken shadowed ancestor ReadFile calls = %d, want 0", singleThreaded, got)
			}
		}

		// When a target genuinely falls through to the broken ancestor, both modes fail identically.
		unshadowedFile := testLintTarget(rawDisk, root, tspath.ResolvePath(root, "unshadowed/err.ts"))
		withFallback := append(slices.Clone(shadowedFiles), unshadowedFile)
		withFallbackPolicies := maps.Clone(shadowedPolicies)
		withFallbackPolicies[unshadowedFile] = rslintconfig.ProjectPolicy{ServiceRootDirectory: root}
		seqErr := func() error {
			_, err := NewSession(fsys).prepareProjectPlan(ProjectBuildRequest{
				Targets: target.Plan{Files: withFallback}, Policies: withFallbackPolicies,
				Scope: ActiveOwners, SingleThreaded: true,
			})
			return err
		}()
		parErr := func() error {
			_, err := NewSession(fsys).prepareProjectPlan(ProjectBuildRequest{
				Targets: target.Plan{Files: withFallback}, Policies: withFallbackPolicies,
				Scope: ActiveOwners, SingleThreaded: false,
			})
			return err
		}()
		if seqErr == nil || parErr == nil || seqErr.Error() != parErr.Error() {
			t.Fatalf("unshadowed broken ancestor errors differ:\n parallel=%v\n sequential=%v", parErr, seqErr)
		}

		// When two distinct packages have unreadable tsconfigs, parallel mode must
		// deterministically report the first broken config in target order.
		brokenA := tspath.ResolvePath(root, "pkg03/tsconfig.json")
		brokenB := tspath.ResolvePath(root, "pkg12/tsconfig.json")
		twoBrokenFS := &parallelProgramTestFS{
			FS: rawDisk,
			readFile: func(path tspath.RootedFilePath) (string, bool) {
				if p := path.AsString(); p == brokenA || p == brokenB {
					return "", false
				}
				return rawDisk.ReadFile(path)
			},
		}
		_, seqTwoErr := NewSession(twoBrokenFS).prepareProjectPlan(ProjectBuildRequest{
			Targets: target.Plan{Files: shadowedFiles}, Policies: shadowedPolicies,
			Scope: ActiveOwners, SingleThreaded: true,
		})
		for attempt := range 5 {
			_, parTwoErr := NewSession(twoBrokenFS).prepareProjectPlan(ProjectBuildRequest{
				Targets: target.Plan{Files: shadowedFiles}, Policies: shadowedPolicies,
				Scope: ActiveOwners, SingleThreaded: false,
			})
			if seqTwoErr == nil || parTwoErr == nil || parTwoErr.Error() != seqTwoErr.Error() {
				t.Fatalf("attempt %d deterministic error order mismatch:\n parallel=%v\n sequential=%v", attempt, parTwoErr, seqTwoErr)
			}
			if !strings.Contains(parTwoErr.Error(), "pkg03/tsconfig.json") {
				t.Fatalf("attempt %d expected first broken config pkg03, got %v", attempt, parTwoErr)
			}
		}
	})

	t.Run("solution-105-refs-nested-flags-and-cycles", func(t *testing.T) {
		root := tspath.NormalizePath(t.TempDir())
		const numFlatRefs = 100
		const numNestedRefs = 5
		fixture := map[string]string{
			"tsconfig.base.json":         `{"compilerOptions":{"noLib":true,"composite":true}}`,
			"shared/overlap-leaf.ts":     "export const a = 1;\n",
			"shared/overlap-redirect.ts": "export const b = 2;\n",
			"shared/no-redirect.ts":      "export const c = 3;\n",
			"shared/no-ref-load.ts":      "export const d = 4;\n",
			"shared/cycle.ts":            "export const cy = 5;\n",
			"shared/unowned.ts":          "export const u = 6;\n",
		}
		rootRefs := make([]string, 0, numFlatRefs+1)
		targetPaths := make([]string, 0, numFlatRefs+numNestedRefs+8)
		for i := range numFlatRefs {
			dir := fmt.Sprintf("packages/p%03d", i)
			cfgRel := dir + "/tsconfig.app.json"
			rootRefs = append(rootRefs, fmt.Sprintf(`{"path":"./%s"}`, cfgRel))
			fileRel := dir + "/src/index.ts"
			fixture[fileRel] = fmt.Sprintf("export const v = %d;\n", i)
			targetPaths = append(targetPaths, tspath.ResolvePath(root, fileRel))

			cfgFiles := []string{`"src/index.ts"`}
			var subRefs []string
			var extraOpts string
			switch i {
			case 12, 85:
				cfgFiles = append(cfgFiles, `"../../shared/overlap-leaf.ts"`)
			case 20:
				cfgFiles = append(cfgFiles, `"../../shared/overlap-redirect.ts"`)
				subRefs = append(subRefs, `{"path":"./sub-redirect.json"}`)
				fixture[dir+"/sub-redirect.json"] = `{"extends":"../../tsconfig.base.json","files":["../../shared/overlap-redirect.ts"]}`
			case 55:
				cfgFiles = append(cfgFiles, `"../../shared/overlap-redirect.ts"`)
			case 30:
				cfgFiles = append(cfgFiles, `"../../shared/no-redirect.ts"`)
				subRefs = append(subRefs, `{"path":"../p031/tsconfig.app.json"}`)
				extraOpts = `,"disableSourceOfProjectReferenceRedirect":true`
			case 31, 65:
				cfgFiles = append(cfgFiles, `"../../shared/no-redirect.ts"`)
			case 40:
				subRefs = append(subRefs, `{"path":"./sub.json"}`)
				extraOpts = `,"disableReferencedProjectLoad":true`
				fixture[dir+"/sub.json"] = `{"extends":"../../tsconfig.base.json","files":["../../shared/no-ref-load.ts"]}`
			case 90:
				cfgFiles = append(cfgFiles, `"../../shared/cycle.ts"`)
				subRefs = append(subRefs, `{"path":"../p091/tsconfig.app.json"}`)
			case 91:
				cfgFiles = append(cfgFiles, `"../../shared/cycle.ts"`)
				subRefs = append(subRefs, `{"path":"../p090/tsconfig.app.json"}`)
			}
			body := fmt.Sprintf(`{"extends":"../../tsconfig.base.json","compilerOptions":{"noLib":true%s},"files":[%s]`, extraOpts, strings.Join(cfgFiles, ","))
			if len(subRefs) > 0 {
				body += fmt.Sprintf(`,"references":[%s]`, strings.Join(subRefs, ","))
			}
			body += "}"
			fixture[cfgRel] = body
		}
		// Nested solution tsconfig (nested reference expansion).
		nestedRefs := make([]string, 0, numNestedRefs)
		for i := range numNestedRefs {
			dir := fmt.Sprintf("nested/n%02d", i)
			cfgRel := dir + "/tsconfig.app.json"
			nestedRefs = append(nestedRefs, fmt.Sprintf(`{"path":"./n%02d/tsconfig.app.json"}`, i))
			fileRel := dir + "/index.ts"
			fixture[fileRel] = fmt.Sprintf("export const n = %d;\n", i)
			fixture[cfgRel] = `{"extends":"../../tsconfig.base.json","files":["index.ts"]}`
			targetPaths = append(targetPaths, tspath.ResolvePath(root, fileRel))
		}
		fixture["nested/tsconfig.solution.json"] = fmt.Sprintf(`{"files":[],"references":[%s]}`, strings.Join(nestedRefs, ","))
		rootRefs = append(rootRefs, `{"path":"./nested/tsconfig.solution.json"}`)
		fixture["tsconfig.json"] = fmt.Sprintf(`{"files":[],"references":[%s]}`, strings.Join(rootRefs, ","))
		targetPaths = append(targetPaths,
			tspath.ResolvePath(root, "shared/overlap-leaf.ts"),
			tspath.ResolvePath(root, "shared/overlap-redirect.ts"),
			tspath.ResolvePath(root, "shared/no-redirect.ts"),
			tspath.ResolvePath(root, "shared/no-ref-load.ts"),
			tspath.ResolvePath(root, "shared/cycle.ts"),
			tspath.ResolvePath(root, "shared/unowned.ts"),
		)
		writeProgramBuildFixture(t, root, fixture)

		disk := bundled.WrapFS(osvfs.FS())
		files := make([]target.File, len(targetPaths))
		policies := make(map[target.File]rslintconfig.ProjectPolicy, len(targetPaths))
		for i, p := range targetPaths {
			files[i] = testLintTarget(disk, root, p)
			policies[files[i]] = rslintconfig.ProjectPolicy{ServiceRootDirectory: root}
		}

		seqPlan, err := NewSession(disk).prepareProjectPlan(ProjectBuildRequest{
			Targets: target.Plan{Files: files}, Policies: policies,
			Scope: ActiveOwners, SingleThreaded: true,
		})
		if err != nil {
			t.Fatalf("sequential prepareProjectPlan: %v", err)
		}
		parPlan, err := NewSession(disk).prepareProjectPlan(ProjectBuildRequest{
			Targets: target.Plan{Files: files}, Policies: policies,
			Scope: ActiveOwners, SingleThreaded: false,
		})
		if err != nil {
			t.Fatalf("parallel prepareProjectPlan: %v", err)
		}
		assertPlanParity(t, seqPlan, parPlan, files)
		if len(parPlan.specs) != numFlatRefs+numNestedRefs {
			t.Fatalf("discovered %d projects, want %d", len(parPlan.specs), numFlatRefs+numNestedRefs)
		}
	})

	t.Run("symlink-boundary-and-overlay-reuse-parity", func(t *testing.T) {
		root := tspath.NormalizePath(t.TempDir())
		writeProgramBuildFixture(t, root, map[string]string{
			"tsconfig.json":       `{"compilerOptions":{"noLib":true},"include":["**/*.ts"]}`,
			"pkg/a/tsconfig.json": `{"compilerOptions":{"noLib":true},"files":["src/a.ts"]}`,
			"pkg/a/src/a.ts":      "export const a = 1;\n",
			"pkg/b/tsconfig.json": `{"compilerOptions":{"noLib":true},"files":["src/b.ts"]}`,
			"pkg/b/src/b.ts":      "export const b = 2;\n",
			"pkg/b/src/extra.ts":  "export const extra = 3;\n",
		})
		pkgDir := tspath.ResolvePath(root, "pkg")
		aliasDir := tspath.ResolvePath(root, "alias")
		if err := os.Symlink(pkgDir, aliasDir); err != nil {
			t.Skipf("directory symlink unavailable: %v", err)
		}
		disk := bundled.WrapFS(osvfs.FS())
		aFile := testLintTarget(disk, pkgDir, tspath.ResolvePath(aliasDir, "a/src/a.ts"))
		bFile := testLintTarget(disk, pkgDir, tspath.ResolvePath(aliasDir, "b/src/b.ts"))
		extraFile := testLintTarget(disk, pkgDir, tspath.ResolvePath(aliasDir, "b/src/extra.ts"))
		files := []target.File{aFile, bFile, extraFile}
		policies := map[target.File]rslintconfig.ProjectPolicy{
			aFile:     {ServiceRootDirectory: pkgDir},
			bFile:     {ServiceRootDirectory: pkgDir},
			extraFile: {ServiceRootDirectory: pkgDir},
		}

		seqSession := NewSession(disk)
		parSession := NewSession(disk)
		seqSession.EnableASTReuse()
		parSession.EnableASTReuse()

		seqReq := ProjectBuildRequest{
			Targets: target.Plan{Files: files}, Policies: policies,
			Scope: ActiveOwners, SingleThreaded: true,
		}
		parReq := ProjectBuildRequest{
			Targets: target.Plan{Files: files}, Policies: policies,
			Scope: ActiveOwners, SingleThreaded: false,
		}

		seqPlan, err := seqSession.prepareProjectPlan(seqReq)
		if err != nil {
			t.Fatalf("sequential prepareProjectPlan: %v", err)
		}
		parPlan, err := parSession.prepareProjectPlan(parReq)
		if err != nil {
			t.Fatalf("parallel prepareProjectPlan: %v", err)
		}
		assertPlanParity(t, seqPlan, parPlan, files)
		if len(parPlan.specs) != 2 {
			t.Fatalf("symlink boundary leaked outer tsconfig: specs=%d, want 2", len(parPlan.specs))
		}
		if len(parPlan.targetProjects[extraFile]) != 0 {
			t.Fatalf("extraFile escaped symlink boundary: owners=%v", parPlan.targetProjects[extraFile])
		}

		// Verify BuildProjects + WithOverlay reuse works cleanly in parallel mode under -race.
		firstSet, err := parSession.BuildProjects(parReq)
		if err != nil || firstSet.Len() != 2 {
			t.Fatalf("first parallel BuildProjects = (%d, %v), want (2, nil)", firstSet.Len(), err)
		}
		overlay := hostfs.NewTypedOverlayVFS(disk, map[string]string{
			aFile.Path: "export const a = 42;\n",
		})
		secondSet, err := parSession.WithOverlay(overlay).BuildProjects(parReq)
		if err != nil || secondSet.Len() != 2 {
			t.Fatalf("overlay parallel BuildProjects = (%d, %v), want (2, nil)", secondSet.Len(), err)
		}
	})

	t.Run("case-insensitive-path-spelling-parity", func(t *testing.T) {
		const root = "/repo"
		lowerMap := fstest.MapFS{
			"repo/a/tsconfig.json":   &fstest.MapFile{Data: []byte(`{"compilerOptions":{"noLib":true},"files":[],"references":[{"path":"../PKG/tsconfig.json"}]}`)},
			"repo/a/src/a.ts":        &fstest.MapFile{Data: []byte("export const a = 1;\n")},
			"repo/pkg/tsconfig.json": &fstest.MapFile{Data: []byte(`{"compilerOptions":{"noLib":true,"composite":true},"files":["../a/src/a.ts","src/b.ts"]}`)},
			"repo/pkg/src/b.ts":      &fstest.MapFile{Data: []byte("export const b = 2;\n")},
		}
		backing := bundled.WrapFS(iovfs.From(lowerMap, tspath.CaseInsensitive))
		toLowerFile := func(p tspath.RootedFilePath) tspath.RootedFilePath {
			return tspath.RootedFilePathFromAbsolute(strings.ToLower(p.AsString()))
		}
		toLowerDir := func(p tspath.RootedDirectoryPath) tspath.RootedDirectoryPath {
			return tspath.RootedDirectoryPathFromAbsolute(strings.ToLower(p.AsString()))
		}
		ciFS := &parallelProgramTestFS{
			FS: backing,
			fileExists: func(p tspath.RootedFilePath) bool {
				return backing.FileExists(toLowerFile(p))
			},
			directoryExists: func(p tspath.RootedDirectoryPath) bool {
				return backing.DirectoryExists(toLowerDir(p))
			},
			readFile: func(p tspath.RootedFilePath) (string, bool) {
				return backing.ReadFile(toLowerFile(p))
			},
			realpath: func(p tspath.RootedPath) tspath.RootedPath {
				return p
			},
		}
		fileA := testLintTarget(ciFS, root, "/repo/a/src/a.ts")
		fileB := testLintTarget(ciFS, root, "/repo/pkg/src/b.ts")
		files := []target.File{fileA, fileB}
		policies := map[target.File]rslintconfig.ProjectPolicy{
			fileA: {ServiceRootDirectory: root},
			fileB: {ServiceRootDirectory: root},
		}

		seqPlan, err := NewSession(ciFS).prepareProjectPlan(ProjectBuildRequest{
			Targets: target.Plan{Files: files}, Policies: policies,
			Scope: ActiveOwners, SingleThreaded: true,
		})
		if err != nil {
			t.Fatalf("sequential prepareProjectPlan: %v", err)
		}
		parPlan, err := NewSession(ciFS).prepareProjectPlan(ProjectBuildRequest{
			Targets: target.Plan{Files: files}, Policies: policies,
			Scope: ActiveOwners, SingleThreaded: false,
		})
		if err != nil {
			t.Fatalf("parallel prepareProjectPlan: %v", err)
		}
		assertPlanParity(t, seqPlan, parPlan, files)
		if len(parPlan.specs) != 1 || parPlan.specs[0].tsconfigPath != "/repo/PKG/tsconfig.json" || parPlan.specs[0].programCwd != "/repo/PKG" {
			t.Fatalf("case-insensitive spelling mismatch: got specs=%+v, want /repo/PKG/tsconfig.json", parPlan.specs)
		}
		if !slices.Equal(parPlan.specs[0].parsed.FileNames(), seqPlan.specs[0].parsed.FileNames()) {
			t.Fatalf("FileNames mismatch:\n parallel=%v\n sequential=%v",
				parPlan.specs[0].parsed.FileNames(), seqPlan.specs[0].parsed.FileNames())
		}

		// When the referenced config is unreadable, parallel mode must also report
		// the exact uppercase spelling from target 0's reference path.
		failingFS := &parallelProgramTestFS{
			FS: ciFS,
			readFile: func(path tspath.RootedFilePath) (string, bool) {
				if strings.EqualFold(path.AsString(), "/repo/pkg/tsconfig.json") {
					return "", false
				}
				return ciFS.ReadFile(path)
			},
		}
		_, seqErr := NewSession(failingFS).prepareProjectPlan(ProjectBuildRequest{
			Targets: target.Plan{Files: files}, Policies: policies,
			Scope: ActiveOwners, SingleThreaded: true,
		})
		_, parErr := NewSession(failingFS).prepareProjectPlan(ProjectBuildRequest{
			Targets: target.Plan{Files: files}, Policies: policies,
			Scope: ActiveOwners, SingleThreaded: false,
		})
		if seqErr == nil || parErr == nil || parErr.Error() != seqErr.Error() {
			t.Fatalf("case-insensitive error mismatch:\n parallel=%v\n sequential=%v", parErr, seqErr)
		}
		if !strings.Contains(parErr.Error(), "/repo/PKG/tsconfig.json") {
			t.Fatalf("expected uppercase /repo/PKG/tsconfig.json in error, got %v", parErr)
		}
	})

	t.Run("ast-reuse-isolates-unreached-unreadable-and-overlaid-refs", func(t *testing.T) {
		root := tspath.NormalizePath(t.TempDir())
		writeProgramBuildFixture(t, root, map[string]string{
			"tsconfig.json":                `{"files":[],"references":[{"path":"./good/tsconfig.app.json"},{"path":"./unreadable/tsconfig.app.json"},{"path":"./overlaid/tsconfig.app.json"},{"path":"./missing/tsconfig.app.json"}]}`,
			"good/tsconfig.app.json":       `{"compilerOptions":{"noLib":true,"composite":true},"files":["../shared/target.ts","../shared/target2.ts"]}`,
			"unreadable/tsconfig.app.json": `{"compilerOptions":{"noLib":true,"composite":true},"files":[]}`,
			"overlaid/tsconfig.app.json":   `{"compilerOptions":{"noLib":true,"composite":true},"files":[]}`,
			"shared/target.ts":             "export const target: number = 1;\n",
			"shared/target2.ts":            "export const target2: number = 2;\n",
		})
		unreadableCfg := tspath.ResolvePath(root, "unreadable/tsconfig.app.json")
		overlaidCfg := tspath.ResolvePath(root, "overlaid/tsconfig.app.json")
		missingCfg := tspath.ResolvePath(root, "missing/tsconfig.app.json")
		targetPath := tspath.ResolvePath(root, "shared/target.ts")
		target2Path := tspath.ResolvePath(root, "shared/target2.ts")

		rawDisk := bundled.WrapFS(osvfs.FS())
		var unreadableAttempts atomic.Int32
		baseFS := &parallelProgramTestFS{
			FS: rawDisk,
			readFile: func(path tspath.RootedFilePath) (string, bool) {
				if path.AsString() == unreadableCfg {
					unreadableAttempts.Add(1)
					return "", false
				}
				return rawDisk.ReadFile(path)
			},
		}
		// Overlay an unreached solution reference so any speculative leak into
		// programMetadataFS.inputs would mark inputs.unstable or record it in metadata.
		initialOverlay := hostfs.NewTypedOverlayVFS(baseFS, map[string]string{
			overlaidCfg: `{"compilerOptions":{"noLib":true,"composite":true,"strict":true},"files":[]}`,
		})
		// Use two targets outside all referenced directories so parallel mode
		// exercises speculative fallback reference parsing while sequential Find
		// still stops at good/tsconfig.app.json.
		targetFile := testLintTarget(rawDisk, root, targetPath)
		target2File := testLintTarget(rawDisk, root, target2Path)
		files := []target.File{targetFile, target2File}
		policies := map[target.File]rslintconfig.ProjectPolicy{
			targetFile:  {ServiceRootDirectory: root},
			target2File: {ServiceRootDirectory: root},
		}

		runCase := func(t *testing.T, singleThreaded bool) (round1Key, round2Key lintprogram.ProjectKey, reusedPlan bool) {
			t.Helper()
			unreadableAttempts.Store(0)
			req := ProjectBuildRequest{
				Targets: target.Plan{Files: files}, Policies: policies,
				Scope: ActiveOwners, SingleThreaded: singleThreaded,
			}
			s := NewOverlaySession(initialOverlay)
			s.EnableASTReuse()
			set1, err := s.BuildProjects(req)
			if err != nil || set1.Len() != 1 {
				t.Fatalf("singleThreaded=%v round1 BuildProjects = (%d, %v), want (1, nil)", singleThreaded, set1.Len(), err)
			}
			if !singleThreaded && runtime.GOMAXPROCS(0) > 1 && unreadableAttempts.Load() == 0 {
				t.Fatal("parallel multi-target case did not exercise speculative reference parsing")
			}
			if s.reuseState == nil || s.reuseState.projectPlan == nil {
				t.Fatalf("singleThreaded=%v expected reusable projectPlan to be stored", singleThreaded)
			}
			view := s.context.current.Load().metadata
			if view == nil || !view.validateProjectInputs() {
				t.Fatalf("singleThreaded=%v validateProjectInputs() = false, want true", singleThreaded)
			}
			if view.inputs == nil || view.inputs.unstable.Load() {
				t.Fatalf("singleThreaded=%v metadata inputs marked unstable by unreached ref", singleThreaded)
			}
			inputs := s.reuseState.projectPlan.configInputs
			for _, p := range inputs.paths {
				if p == unreadableCfg || p == overlaidCfg || p == missingCfg {
					t.Fatalf("singleThreaded=%v unreached ref %q polluted configInputs.paths", singleThreaded, p)
				}
			}
			if inputs.missingFiles.Has(tspath.RootedFilePathFromAbsolute(missingCfg)) {
				t.Fatalf("singleThreaded=%v unreached missing ref %q polluted configInputs.missingFiles", singleThreaded, missingCfg)
			}

			// Round 2 edits only the owned target file (without touching the
			// unreached overlaid config); both serial and parallel sessions must
			// reuse the cached project plan and keep identical project keys.
			round2Overlay := hostfs.NewTypedOverlayVFS(baseFS, map[string]string{
				targetPath: "export const target: number = 2;\n",
			})
			child := s.WithOverlay(round2Overlay)
			reusedPlan = child.validatedPlan != nil
			set2, err := child.BuildProjects(req)
			if err != nil || set2.Len() != 1 {
				t.Fatalf("singleThreaded=%v round2 BuildProjects = (%d, %v), want (1, nil)", singleThreaded, set2.Len(), err)
			}
			return set1.Programs()[0].ProjectKey(), set2.Programs()[0].ProjectKey(), reusedPlan
		}

		seqKey1, seqKey2, seqReused := runCase(t, true)
		parKey1, parKey2, parReused := runCase(t, false)
		if !seqReused || !parReused {
			t.Fatalf("expected round2 plan reuse: parallel=%v, sequential=%v", parReused, seqReused)
		}
		if seqKey1 == (lintprogram.ProjectKey{}) || parKey1 == (lintprogram.ProjectKey{}) {
			t.Fatalf("expected non-zero certified ProjectKey: parallel=%v, sequential=%v", parKey1, seqKey1)
		}
		if (seqKey1 == seqKey2) != (parKey1 == parKey2) || (parKey2 == (lintprogram.ProjectKey{})) != (seqKey2 == (lintprogram.ProjectKey{})) {
			t.Fatalf("round2 ProjectKey reuse parity mismatch: parallel=(%v -> %v), sequential=(%v -> %v)", parKey1, parKey2, seqKey1, seqKey2)
		}
	})

	t.Run("case-insensitive-virtual-overlay-tsconfig-parity", func(t *testing.T) {
		const (
			aConfigBody   = `{"files":[],"references":[{"path":"../PKG/tsconfig.json"}]}`
			aSourceBody   = "export const x: number = 'wrong';\n"
			bSourceBody   = "export const y = 1;\n"
			pkgConfigBody = `{"compilerOptions":{"rootDir":"..","composite":true,"skipLibCheck":true,"strict":true},"files":["../a/a.ts","../pkg/b.ts"]}`
		)

		type observed struct {
			projects    int
			typedCount  int
			ts2322Count int
		}
		runVariant := func(t *testing.T, baseFS vfs.FS, root string, extraOverlay map[string]string, reverseOrder bool, reuseASTs bool) {
			t.Helper()
			fileA := testLintTarget(baseFS, root, tspath.ResolvePath(root, "a/a.ts"))
			fileB := testLintTarget(baseFS, root, tspath.ResolvePath(root, "pkg/b.ts"))
			files := []target.File{fileA, fileB}
			if reverseOrder {
				files = []target.File{fileB, fileA}
			}
			targetPlan := target.Plan{Files: files}
			policies := map[target.File]rslintconfig.ProjectPolicy{
				fileA: {ServiceRootDirectory: root},
				fileB: {ServiceRootDirectory: root},
			}
			frozenFS, err := WithFrozenIO(baseFS, targetPlan.PathSpaces(), targetPlan.Files)
			if err != nil {
				t.Fatalf("WithFrozenIO: %v", err)
			}
			virtualFiles := map[string]string{
				tspath.ResolvePath(root, "PKG/tsconfig.json"): pkgConfigBody,
			}
			maps.Copy(virtualFiles, extraOverlay)
			overlayFS := hostfs.NewTypedOverlayVFS(frozenFS, virtualFiles)

			execute := func(singleThreaded bool) (projectPlan, observed, *Session) {
				s := NewOverlaySession(overlayFS)
				if reuseASTs {
					s.EnableASTReuse()
				}
				req := ProjectBuildRequest{
					Targets: targetPlan, Policies: policies,
					Scope: ActiveOwners, SingleThreaded: singleThreaded,
				}
				plan, err := s.prepareProjectPlan(req)
				if err != nil {
					t.Fatalf("singleThreaded=%v prepareProjectPlan: %v", singleThreaded, err)
				}
				set, err := s.BuildProjects(req)
				if err != nil {
					t.Fatalf("singleThreaded=%v BuildProjects: %v", singleThreaded, err)
				}
				binding, err := s.LoadAPI(set, targetPlan, root, singleThreaded)
				if err != nil {
					t.Fatalf("singleThreaded=%v LoadAPI: %v", singleThreaded, err)
				}
				var obs observed
				obs.projects = set.Len()
				for i, prog := range binding.Programs {
					for _, targetPath := range binding.TargetsByProgram[i] {
						if sf := prog.GetSourceFile(targetPath); sf != nil && prog.CanProvideTypeChecker(sf) {
							obs.typedCount++
						}
					}
				}
				for _, prog := range set.Programs() {
					for _, d := range prog.NoEmitDiagnostics(t.Context()) {
						if d.Code() == 2322 {
							obs.ts2322Count++
						}
					}
				}
				return plan, obs, s
			}

			seqPlan, seqObs, seqSession := execute(true)
			parPlan, parObs, parSession := execute(false)
			assertPlanParity(t, seqPlan, parPlan, files)
			if parObs != seqObs {
				t.Fatalf("parallel vs sequential mismatch:\n parallel=%+v\n sequential=%+v", parObs, seqObs)
			}
			if !reverseOrder {
				wantObs := observed{projects: 1, typedCount: 2, ts2322Count: 1}
				if parObs != wantObs {
					t.Fatalf("got %+v, want %+v", parObs, wantObs)
				}
				wantCfg := tspath.ResolvePath(root, "PKG/tsconfig.json")
				if parPlan.specs[0].tsconfigPath != wantCfg {
					t.Fatalf("selected tsconfig = %q, want %q", parPlan.specs[0].tsconfigPath, wantCfg)
				}
			} else if parObs.projects != 0 {
				t.Fatalf("reversed order expected 0 selected projects, got %+v", parObs)
			}
			if reuseASTs && !reverseOrder && len(extraOverlay) > 0 {
				seqView := seqSession.context.current.Load().metadata
				parView := parSession.context.current.Load().metadata
				if seqView == nil || parView == nil || seqView.inputs == nil || parView.inputs == nil {
					t.Fatal("expected metadata inputs when AST reuse is enabled")
				}
				if parView.inputs.unstable.Load() != seqView.inputs.unstable.Load() {
					t.Fatalf("metadata inputs.unstable mismatch: parallel=%v, sequential=%v",
						parView.inputs.unstable.Load(), seqView.inputs.unstable.Load())
				}
				rootCfg := tspath.ResolvePath(root, "tsconfig.json")
				pkgCfg := tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(root, "pkg/tsconfig.json"))
				if parPlan.configDeps == nil || seqPlan.configDeps == nil {
					t.Fatal("expected configDeps when AST reuse is enabled")
				}
				for _, p := range parPlan.configDeps.paths {
					if p == rootCfg {
						t.Fatalf("unreached root tsconfig %q polluted configDeps.paths", p)
					}
				}
				if !slices.Equal(parPlan.configDeps.paths, seqPlan.configDeps.paths) {
					t.Fatalf("configDeps.paths mismatch:\n parallel=%v\n sequential=%v",
						parPlan.configDeps.paths, seqPlan.configDeps.paths)
				}
				if parPlan.configDeps.missingFiles.Has(pkgCfg) {
					t.Fatalf("speculative probe for %q polluted configDeps.missingFiles", pkgCfg)
				}
				if parPlan.configDeps.readFailed.Load() != seqPlan.configDeps.readFailed.Load() {
					t.Fatalf("configDeps.readFailed mismatch: parallel=%v, sequential=%v",
						parPlan.configDeps.readFailed.Load(), seqPlan.configDeps.readFailed.Load())
				}
			}
		}

		t.Run("in-memory-case-insensitive", func(t *testing.T) {
			const root = "/repo"
			baseMap := fstest.MapFS{
				"repo/a/tsconfig.json": &fstest.MapFile{Data: []byte(aConfigBody)},
				"repo/a/a.ts":          &fstest.MapFile{Data: []byte(aSourceBody)},
				"repo/pkg/b.ts":        &fstest.MapFile{Data: []byte(bSourceBody)},
			}
			baseFS := bundled.WrapFS(iovfs.From(baseMap, tspath.CaseInsensitive))
			runVariant(t, baseFS, root, nil, false, false)
			runVariant(t, baseFS, root, nil, true, false)
			// Also verify an unreached overlaid root tsconfig does not pollute AST reuse inputs.
			runVariant(t, baseFS, root, map[string]string{
				root + "/tsconfig.json": `{"compilerOptions":{"strict":true},"files":[]}`,
			}, false, true)
		})

		t.Run("disk-with-frozen-io-and-overlay", func(t *testing.T) {
			root := tspath.NormalizePath(t.TempDir())
			writeProgramBuildFixture(t, root, map[string]string{
				"a/tsconfig.json": aConfigBody,
				"a/a.ts":          aSourceBody,
				"pkg/b.ts":        bSourceBody,
			})
			baseFS := bundled.WrapFS(osvfs.FS())
			if baseFS.CaseSensitivity().IsCaseSensitive() {
				baseFS = &frozenCaseFlagFS{FS: baseFS, caseSensitive: false}
			}
			runVariant(t, baseFS, root, nil, false, false)
			runVariant(t, baseFS, root, nil, true, false)
			runVariant(t, baseFS, root, map[string]string{
				tspath.ResolvePath(root, "tsconfig.json"): `{"compilerOptions":{"strict":true},"files":[]}`,
			}, false, true)
		})
	})

	t.Run("single-target-early-match-stays-lazy", func(t *testing.T) {
		const numRefs = 120
		countJSONReads := func(t *testing.T, rawFS vfs.FS, root string, files []target.File, singleThreaded bool) (projectPlan, int) {
			t.Helper()
			var jsonReads atomic.Int32
			countingFS := &parallelProgramTestFS{
				FS: rawFS,
				readFile: func(path tspath.RootedFilePath) (string, bool) {
					if strings.HasSuffix(path.AsString(), ".json") {
						jsonReads.Add(1)
					}
					return rawFS.ReadFile(path)
				},
			}
			policies := make(map[target.File]rslintconfig.ProjectPolicy, len(files))
			for _, f := range files {
				policies[f] = rslintconfig.ProjectPolicy{ServiceRootDirectory: root}
			}
			plan, err := NewSession(countingFS).prepareProjectPlan(ProjectBuildRequest{
				Targets: target.Plan{Files: files}, Policies: policies,
				Scope: ActiveOwners, SingleThreaded: singleThreaded,
			})
			if err != nil {
				t.Fatalf("singleThreaded=%v prepareProjectPlan: %v", singleThreaded, err)
			}
			return plan, int(jsonReads.Load())
		}

		t.Run("target-outside-referenced-dirs", func(t *testing.T) {
			root := tspath.NormalizePath(t.TempDir())
			fixture := map[string]string{
				"src/a.ts":            "export const a = 1;\n",
				"other/tsconfig.json": `{"compilerOptions":{"noLib":true},"files":["x.ts"]}`,
				"other/x.ts":          "export const x = 2;\n",
			}
			refs := make([]string, 0, numRefs)
			for i := range numRefs {
				dir := fmt.Sprintf("packages/p%03d", i)
				cfgRel := dir + "/tsconfig.json"
				refs = append(refs, fmt.Sprintf(`{"path":"./%s"}`, cfgRel))
				if i == 0 {
					fixture[cfgRel] = `{"compilerOptions":{"noLib":true,"composite":true},"files":["../../src/a.ts"]}`
				} else {
					fixture[cfgRel] = `{"compilerOptions":{"noLib":true,"composite":true},"files":[]}`
				}
			}
			fixture["tsconfig.json"] = fmt.Sprintf(`{"files":[],"references":[%s]}`, strings.Join(refs, ","))
			writeProgramBuildFixture(t, root, fixture)

			disk := bundled.WrapFS(osvfs.FS())
			targetA := testLintTarget(disk, root, tspath.ResolvePath(root, "src/a.ts"))
			singleFiles := []target.File{targetA}
			seqPlan, seqReads := countJSONReads(t, disk, root, singleFiles, true)
			parPlan, parReads := countJSONReads(t, disk, root, singleFiles, false)
			assertPlanParity(t, seqPlan, parPlan, singleFiles)
			if len(parPlan.specs) != 1 || parPlan.specs[0].tsconfigPath != tspath.ResolvePath(root, "packages/p000/tsconfig.json") {
				t.Fatalf("unexpected selected specs: %+v", parPlan.specs)
			}
			if seqReads > 2 || parReads > 2 {
				t.Fatalf("early single-target match read too many configs: parallel=%d, sequential=%d, want <= 2", parReads, seqReads)
			}

			// Multi-target request where only one target queries the 120-ref solution
			// must also keep that solution's reference lookup lazy.
			targetOther := testLintTarget(disk, root, tspath.ResolvePath(root, "other/x.ts"))
			mixedFiles := []target.File{targetOther, targetA}
			seqMixed, seqMixedReads := countJSONReads(t, disk, root, mixedFiles, true)
			parMixed, parMixedReads := countJSONReads(t, disk, root, mixedFiles, false)
			assertPlanParity(t, seqMixed, parMixed, mixedFiles)
			if parMixedReads > 3 || parMixedReads != seqMixedReads {
				t.Fatalf("single-target solution in multi-target request read too many configs: parallel=%d, sequential=%d, want <= 3", parMixedReads, seqMixedReads)
			}
		})

		t.Run("all-configs-beside-solution", func(t *testing.T) {
			root := tspath.NormalizePath(t.TempDir())
			fixture := map[string]string{
				"src/a.ts": "export const a = 1;\n",
			}
			refs := make([]string, 0, numRefs)
			for i := range numRefs {
				cfgRel := fmt.Sprintf("tsconfig.p%03d.json", i)
				refs = append(refs, fmt.Sprintf(`{"path":"./%s"}`, cfgRel))
				if i == 0 {
					fixture[cfgRel] = `{"compilerOptions":{"noLib":true,"composite":true},"files":["src/a.ts"]}`
				} else {
					fixture[cfgRel] = `{"compilerOptions":{"noLib":true,"composite":true},"files":[]}`
				}
			}
			fixture["tsconfig.json"] = fmt.Sprintf(`{"files":[],"references":[%s]}`, strings.Join(refs, ","))
			writeProgramBuildFixture(t, root, fixture)

			disk := bundled.WrapFS(osvfs.FS())
			targetA := testLintTarget(disk, root, tspath.ResolvePath(root, "src/a.ts"))
			files := []target.File{targetA}
			seqPlan, seqReads := countJSONReads(t, disk, root, files, true)
			parPlan, parReads := countJSONReads(t, disk, root, files, false)
			assertPlanParity(t, seqPlan, parPlan, files)
			if len(parPlan.specs) != 1 || parPlan.specs[0].tsconfigPath != tspath.ResolvePath(root, "tsconfig.p000.json") {
				t.Fatalf("unexpected selected specs: %+v", parPlan.specs)
			}
			if seqReads > 2 || parReads > 2 {
				t.Fatalf("shared-dir early single-target match read too many configs: parallel=%d, sequential=%d, want <= 2", parReads, seqReads)
			}
		})

		t.Run("two-sibling-solutions", func(t *testing.T) {
			root := tspath.NormalizePath(t.TempDir())
			fixture := map[string]string{
				"tsconfig.json":   `{"files":[],"references":[{"path":"./a/solution.json"},{"path":"./b/solution.json"}]}`,
				"a/solution.json": `{"files":[],"references":[{"path":"./one.json"}]}`,
				"a/one.json":      `{"compilerOptions":{"noLib":true,"composite":true},"files":["index.ts"]}`,
				"a/index.ts":      "export const a = 1;\n",
				"b/index.ts":      "export const b = 2;\n",
			}
			bRefs := make([]string, 0, numRefs)
			for i := range numRefs {
				cfgName := fmt.Sprintf("tsconfig.%03d.json", i)
				bRefs = append(bRefs, fmt.Sprintf(`{"path":"./%s"}`, cfgName))
				if i == 0 {
					fixture["b/"+cfgName] = `{"compilerOptions":{"noLib":true,"composite":true},"files":["index.ts"]}`
				} else {
					fixture["b/"+cfgName] = `{"compilerOptions":{"noLib":true,"composite":true},"files":[]}`
				}
			}
			fixture["b/solution.json"] = fmt.Sprintf(`{"files":[],"references":[%s]}`, strings.Join(bRefs, ","))
			writeProgramBuildFixture(t, root, fixture)

			disk := bundled.WrapFS(osvfs.FS())
			files := []target.File{
				testLintTarget(disk, root, tspath.ResolvePath(root, "a/index.ts")),
				testLintTarget(disk, root, tspath.ResolvePath(root, "b/index.ts")),
			}
			policies := make(map[target.File]rslintconfig.ProjectPolicy, len(files))
			for _, f := range files {
				policies[f] = rslintconfig.ProjectPolicy{ServiceRootDirectory: root}
			}
			rootCfgPath := tspath.ResolvePath(root, "tsconfig.json")
			bLeafPrefix := tspath.ResolvePath(root, "b/tsconfig.")
			runPlan := func(singleThreaded bool) (projectPlan, int, int, int) {
				var totalReads, rootReads, bLeafReads atomic.Int32
				countingFS := &parallelProgramTestFS{
					FS: disk,
					readFile: func(path tspath.RootedFilePath) (string, bool) {
						p := path.AsString()
						if strings.HasSuffix(p, ".json") {
							totalReads.Add(1)
							if p == rootCfgPath {
								rootReads.Add(1)
							}
							if strings.HasPrefix(p, bLeafPrefix) {
								bLeafReads.Add(1)
							}
						}
						return disk.ReadFile(path)
					},
				}
				plan, err := NewSession(countingFS).prepareProjectPlan(ProjectBuildRequest{
					Targets: target.Plan{Files: files}, Policies: policies,
					Scope: ActiveOwners, SingleThreaded: singleThreaded,
				})
				if err != nil {
					t.Fatalf("singleThreaded=%v prepareProjectPlan: %v", singleThreaded, err)
				}
				return plan, int(totalReads.Load()), int(rootReads.Load()), int(bLeafReads.Load())
			}

			seqPlan, seqTotal, seqRoot, seqBLeaves := runPlan(true)
			parPlan, parTotal, parRoot, parBLeaves := runPlan(false)
			assertPlanParity(t, seqPlan, parPlan, files)
			wantA := tspath.ResolvePath(root, "a/one.json")
			wantB := tspath.ResolvePath(root, "b/tsconfig.000.json")
			if len(parPlan.specs) != 2 || parPlan.specs[0].tsconfigPath != wantA || parPlan.specs[1].tsconfigPath != wantB {
				t.Fatalf("unexpected selected specs: %+v", parPlan.specs)
			}
			if seqRoot < 1 || parRoot < 1 {
				t.Fatalf("expected root config to be read: parallel=%d, sequential=%d", parRoot, seqRoot)
			}
			if seqTotal > 5 || parTotal > 5 || parTotal != seqTotal {
				t.Fatalf("two sibling solutions read too many configs: parallel=%d, sequential=%d, want <= 5", parTotal, seqTotal)
			}
			if seqBLeaves != 1 || parBLeaves != 1 {
				t.Fatalf("leaf reads under b/ mismatch: parallel=%d, sequential=%d, want 1", parBLeaves, seqBLeaves)
			}
		})
	})

	t.Run("mixed-solution-120-leaves-and-nested-solution", func(t *testing.T) {
		const numLeaves = 120
		const numNested = 12
		root := tspath.NormalizePath(t.TempDir())
		fixture := make(map[string]string, (numLeaves+numNested)*2+4)
		rootRefs := make([]string, 0, numLeaves+1)
		leafTargets := make([]string, 0, numLeaves)
		for i := range numLeaves {
			dir := fmt.Sprintf("leaves/l%03d", i)
			cfgRel := dir + "/tsconfig.app.json"
			fileRel := dir + "/index.ts"
			rootRefs = append(rootRefs, fmt.Sprintf(`{"path":"./%s"}`, cfgRel))
			fixture[cfgRel] = `{"compilerOptions":{"noLib":true,"composite":true},"files":["index.ts"]}`
			fixture[fileRel] = fmt.Sprintf("export const leaf = %d;\n", i)
			leafTargets = append(leafTargets, tspath.ResolvePath(root, fileRel))
		}
		nestedRefs := make([]string, 0, numNested)
		nestedTargets := make([]string, 0, numNested)
		for i := range numNested {
			cfgName := fmt.Sprintf("tsconfig.n%02d.json", i)
			cfgRel := "nested/" + cfgName
			fileRel := fmt.Sprintf("nested/n%02d/index.ts", i)
			nestedRefs = append(nestedRefs, fmt.Sprintf(`{"path":"./%s"}`, cfgName))
			fixture[cfgRel] = fmt.Sprintf(`{"compilerOptions":{"noLib":true,"composite":true},"files":["n%02d/index.ts"]}`, i)
			fixture[fileRel] = fmt.Sprintf("export const nested = %d;\n", i)
			nestedTargets = append(nestedTargets, tspath.ResolvePath(root, fileRel))
		}
		fixture["nested/tsconfig.solution.json"] = fmt.Sprintf(`{"files":[],"references":[%s]}`, strings.Join(nestedRefs, ","))
		rootRefs = append(rootRefs, `{"path":"./nested/tsconfig.solution.json"}`)
		fixture["tsconfig.json"] = fmt.Sprintf(`{"files":[],"references":[%s]}`, strings.Join(rootRefs, ","))
		writeProgramBuildFixture(t, root, fixture)

		disk := bundled.WrapFS(osvfs.FS())
		rootCfgPath := tspath.ResolvePath(root, "tsconfig.json")
		nestedLeafPrefix := tspath.ResolvePath(root, "nested/tsconfig.n")
		for _, tc := range []struct {
			name        string
			nestedCount int
		}{
			{name: "single-nested-target", nestedCount: 1},
			{name: "multi-nested-targets", nestedCount: 4},
		} {
			t.Run(tc.name, func(t *testing.T) {
				targetPaths := append(slices.Clone(leafTargets), nestedTargets[:tc.nestedCount]...)
				files := make([]target.File, len(targetPaths))
				policies := make(map[target.File]rslintconfig.ProjectPolicy, len(targetPaths))
				for i, p := range targetPaths {
					files[i] = testLintTarget(disk, root, p)
					policies[files[i]] = rslintconfig.ProjectPolicy{ServiceRootDirectory: root}
				}
				type readCounters struct {
					total      atomic.Int32
					root       atomic.Int32
					nestedLeaf atomic.Int32
				}
				var seqCounts, parCounts readCounters
				makeFS := func(counts *readCounters) vfs.FS {
					return &parallelProgramTestFS{
						FS: disk,
						readFile: func(path tspath.RootedFilePath) (string, bool) {
							p := path.AsString()
							if strings.HasSuffix(p, ".json") {
								counts.total.Add(1)
								if p == rootCfgPath {
									counts.root.Add(1)
								}
								if strings.HasPrefix(p, nestedLeafPrefix) {
									counts.nestedLeaf.Add(1)
								}
							}
							return disk.ReadFile(path)
						},
					}
				}
				seqPlan, err := NewSession(makeFS(&seqCounts)).prepareProjectPlan(ProjectBuildRequest{
					Targets: target.Plan{Files: files}, Policies: policies,
					Scope: ActiveOwners, SingleThreaded: true,
				})
				if err != nil {
					t.Fatalf("sequential prepareProjectPlan: %v", err)
				}
				parPlan, err := NewSession(makeFS(&parCounts)).prepareProjectPlan(ProjectBuildRequest{
					Targets: target.Plan{Files: files}, Policies: policies,
					Scope: ActiveOwners, SingleThreaded: false,
				})
				if err != nil {
					t.Fatalf("parallel prepareProjectPlan: %v", err)
				}
				assertPlanParity(t, seqPlan, parPlan, files)
				wantProjects := numLeaves + tc.nestedCount
				if len(parPlan.specs) != wantProjects {
					t.Fatalf("discovered %d projects, want %d", len(parPlan.specs), wantProjects)
				}
				if seqCounts.root.Load() < 1 || parCounts.root.Load() < 1 {
					t.Fatalf("expected root config to be read: parallel=%d, sequential=%d", parCounts.root.Load(), seqCounts.root.Load())
				}
				// Single nested target matching nested/tsconfig.n00.json must stay lazy
				// and not read nested/tsconfig.n01.json..nested/tsconfig.n11.json.
				if tc.nestedCount == 1 {
					if seqCounts.nestedLeaf.Load() != 1 || parCounts.nestedLeaf.Load() != 1 {
						t.Fatalf("single nested target read too many nested leaves: parallel=%d, sequential=%d, want 1",
							parCounts.nestedLeaf.Load(), seqCounts.nestedLeaf.Load())
					}
					if parCounts.total.Load() != seqCounts.total.Load() {
						t.Fatalf("single nested target read count mismatch: parallel=%d, sequential=%d",
							parCounts.total.Load(), seqCounts.total.Load())
					}
				}
			})
		}
	})
}

func TestFilterUnresolvedTargets(t *testing.T) {
	const root = "/workspace"
	baseMap := fstest.MapFS{
		"workspace/tsconfig.json": &fstest.MapFile{Data: []byte(`{"compilerOptions":{"noLib":true},"files":[]}`)},
	}
	memFS := bundled.WrapFS(iovfs.From(baseMap, tspath.CaseSensitive))
	baseParsed, _ := tsoptions.GetParsedCommandLineOfConfigFile(
		tspath.RootedFilePathFromAbsolute(root+"/tsconfig.json"),
		&core.CompilerOptions{},
		nil,
		tsoptions.NewDefaultParseConfigHost(memFS),
		nil,
	)
	if baseParsed == nil {
		t.Fatal("failed to parse base config")
	}
	makeOwner := func(paths ...string) *tsoptions.ParsedCommandLine {
		rooted := make([]tspath.RootedFilePath, len(paths))
		for i, p := range paths {
			rooted[i] = tspath.RootedFilePathFromAbsolute(p)
		}
		cfg := baseParsed.WithFileNames(rooted)
		_ = cfg.FilePaths()
		return cfg
	}
	makeTarget := func(p string) serviceTargetEntry {
		return serviceTargetEntry{
			normPath: p,
			fileKey:  hostfs.PathKey(p, "", tspath.CaseSensitive),
		}
	}

	t.Run("many-small-owners-preserves-order-and-duplicates", func(t *testing.T) {
		const numOwners = 120
		owners := make([]*tsoptions.ParsedCommandLine, numOwners)
		var serviceTargets []serviceTargetEntry
		var groupTargets []int

		// Interleave unresolved targets at start, middle, and end (including a duplicate).
		unresolvedPaths := []string{
			root + "/nested/first.ts",
			root + "/nested/middle.ts",
			root + "/nested/last.ts",
			root + "/nested/middle.ts",
		}
		addTarget := func(p string) int {
			idx := len(serviceTargets)
			serviceTargets = append(serviceTargets, makeTarget(p))
			groupTargets = append(groupTargets, idx)
			return idx
		}

		u0 := addTarget(unresolvedPaths[0])
		var u1, u2, u3 int
		for i := range numOwners {
			p := fmt.Sprintf("%s/leaf%03d/index.ts", root, i)
			owners[i] = makeOwner(p)
			addTarget(p)
			if i == numOwners/2 {
				u1 = addTarget(unresolvedPaths[1])
			}
		}
		u2 = addTarget(unresolvedPaths[2])
		u3 = addTarget(unresolvedPaths[3])

		got := filterUnresolvedTargets(groupTargets, serviceTargets, owners)
		want := []int{u0, u1, u2, u3}
		if !slices.Equal(got, want) {
			t.Fatalf("filterUnresolvedTargets = %v, want %v", got, want)
		}
	})

	t.Run("large-owner-small-unresolved-set", func(t *testing.T) {
		bigFiles := make([]string, 2000)
		for i := range bigFiles {
			bigFiles[i] = fmt.Sprintf("%s/big/f%04d.ts", root, i)
		}
		bigOwner := makeOwner(bigFiles...)
		serviceTargets := []serviceTargetEntry{
			makeTarget(root + "/nested/a.ts"),
			makeTarget(bigFiles[42]),
			makeTarget(root + "/nested/b.ts"),
			makeTarget(bigFiles[1999]),
		}
		got := filterUnresolvedTargets([]int{0, 1, 2, 3}, serviceTargets, []*tsoptions.ParsedCommandLine{bigOwner})
		want := []int{0, 2}
		if !slices.Equal(got, want) {
			t.Fatalf("large-owner filterUnresolvedTargets = %v, want %v", got, want)
		}
	})

	t.Run("all-resolved-returns-nil", func(t *testing.T) {
		p0 := root + "/a.ts"
		p1 := root + "/b.ts"
		serviceTargets := []serviceTargetEntry{makeTarget(p0), makeTarget(p1)}
		owners := []*tsoptions.ParsedCommandLine{makeOwner(p0), makeOwner(p1)}
		if got := filterUnresolvedTargets([]int{0, 1}, serviceTargets, owners); got != nil {
			t.Fatalf("all-resolved filterUnresolvedTargets = %v, want nil", got)
		}
	})
}

func TestPredictNestedSolutionMaxPositions(t *testing.T) {
	const root = "/workspace"
	parseSolution := func(t *testing.T, cs tspath.CaseSensitivity, relPath string, refs ...string) *tsoptions.ParsedCommandLine {
		t.Helper()
		refEntries := make([]string, len(refs))
		for i, r := range refs {
			refEntries[i] = fmt.Sprintf(`{"path":%q}`, r)
		}
		body := fmt.Sprintf(`{"files":[],"references":[%s]}`, strings.Join(refEntries, ","))
		memFS := bundled.WrapFS(iovfs.From(fstest.MapFS{
			"workspace/" + relPath: &fstest.MapFile{Data: []byte(body)},
		}, cs))
		parsed, _ := tsoptions.GetParsedCommandLineOfConfigFile(
			tspath.RootedFilePathFromAbsolute(root+"/"+relPath),
			&core.CompilerOptions{},
			nil,
			tsoptions.NewDefaultParseConfigHost(memFS),
			nil,
		)
		if parsed == nil {
			t.Fatalf("failed to parse solution %s", relPath)
		}
		return parsed
	}
	makeTarget := func(cs tspath.CaseSensitivity, p string) serviceTargetEntry {
		return serviceTargetEntry{
			normPath: p,
			fileKey:  hostfs.PathKey(p, "", cs),
		}
	}

	solA := parseSolution(t, tspath.CaseSensitive, "a/solution.json", "./one.json")
	bRefs := make([]string, 120)
	for i := range bRefs {
		bRefs[i] = fmt.Sprintf("./tsconfig.%03d.json", i)
	}
	solB := parseSolution(t, tspath.CaseSensitive, "b/solution.json", bRefs...)
	solutions := []*tsoptions.ParsedCommandLine{solA, solB}

	t.Run("one-target-per-sibling-stays-lazy", func(t *testing.T) {
		targets := []serviceTargetEntry{
			makeTarget(tspath.CaseSensitive, root+"/a/index.ts"),
			makeTarget(tspath.CaseSensitive, root+"/b/index.ts"),
		}
		got := predictNestedSolutionMaxPositions(solutions, targets, []int{0, 1}, tspath.CaseSensitive)
		if !slices.Equal(got, []int{-1, -1}) {
			t.Fatalf("predictNestedSolutionMaxPositions = %v, want [-1 -1]", got)
		}
	})

	t.Run("two-distinct-targets-in-same-sibling-dir-pre-parse-only-that-solution", func(t *testing.T) {
		targets := []serviceTargetEntry{
			makeTarget(tspath.CaseSensitive, root+"/a/index.ts"),
			makeTarget(tspath.CaseSensitive, root+"/b/first.ts"),
			makeTarget(tspath.CaseSensitive, root+"/b/second.ts"),
		}
		got := predictNestedSolutionMaxPositions(solutions, targets, []int{0, 1, 2}, tspath.CaseSensitive)
		if !slices.Equal(got, []int{-1, 119}) {
			t.Fatalf("predictNestedSolutionMaxPositions = %v, want [-1 119]", got)
		}
	})

	t.Run("duplicate-target-in-sibling-still-counts-as-one", func(t *testing.T) {
		targets := []serviceTargetEntry{
			makeTarget(tspath.CaseSensitive, root+"/a/index.ts"),
			makeTarget(tspath.CaseSensitive, root+"/b/index.ts"),
			makeTarget(tspath.CaseSensitive, root+"/b/index.ts"),
		}
		got := predictNestedSolutionMaxPositions(solutions, targets, []int{0, 1, 2}, tspath.CaseSensitive)
		if !slices.Equal(got, []int{-1, -1}) {
			t.Fatalf("predictNestedSolutionMaxPositions = %v, want [-1 -1]", got)
		}
	})

	t.Run("unmatched-outside-target-does-not-inflate-sibling-count", func(t *testing.T) {
		targets := []serviceTargetEntry{
			makeTarget(tspath.CaseSensitive, root+"/outside/orphan.ts"),
			makeTarget(tspath.CaseSensitive, root+"/b/index.ts"),
		}
		got := predictNestedSolutionMaxPositions(solutions, targets, []int{0, 1}, tspath.CaseSensitive)
		if !slices.Equal(got, []int{-1, -1}) {
			t.Fatalf("predictNestedSolutionMaxPositions = %v, want [-1 -1]", got)
		}
	})

	t.Run("nearest-ancestor-routes-child-to-child-solution-not-root-solution", func(t *testing.T) {
		solRootB := parseSolution(t, tspath.CaseSensitive, "b/solution.json", "../tsconfig.000.json", "../tsconfig.001.json")
		targets := []serviceTargetEntry{
			makeTarget(tspath.CaseSensitive, root+"/a/index.ts"),
			makeTarget(tspath.CaseSensitive, root+"/b/index.ts"),
		}
		got := predictNestedSolutionMaxPositions(
			[]*tsoptions.ParsedCommandLine{solA, solRootB},
			targets,
			[]int{0, 1},
			tspath.CaseSensitive,
		)
		if !slices.Equal(got, []int{-1, -1}) {
			t.Fatalf("predictNestedSolutionMaxPositions = %v, want [-1 -1]", got)
		}
	})

	t.Run("case-insensitive-matching", func(t *testing.T) {
		solACI := parseSolution(t, tspath.CaseInsensitive, "a/solution.json", "./one.json")
		solBCI := parseSolution(t, tspath.CaseInsensitive, "b/solution.json", "./tsconfig.000.json", "./tsconfig.001.json")
		targets := []serviceTargetEntry{
			makeTarget(tspath.CaseInsensitive, root+"/A/index.ts"),
			makeTarget(tspath.CaseInsensitive, root+"/B/first.ts"),
			makeTarget(tspath.CaseInsensitive, root+"/b/second.ts"),
		}
		got := predictNestedSolutionMaxPositions(
			[]*tsoptions.ParsedCommandLine{solACI, solBCI},
			targets,
			[]int{0, 1, 2},
			tspath.CaseInsensitive,
		)
		if !slices.Equal(got, []int{-1, 1}) {
			t.Fatalf("predictNestedSolutionMaxPositions(CI) = %v, want [-1 1]", got)
		}
	})

	t.Run("shared-directory-across-120-package-solutions", func(t *testing.T) {
		const numPackages = 120
		const numSharedFiles = 120

		pkgFiles := make(fstest.MapFS, numPackages)
		for i := range numPackages {
			relPath := fmt.Sprintf("pkg%03d/solution.json", i)
			pkgFiles["workspace/"+relPath] = &fstest.MapFile{
				Data: []byte(`{"files":[],"references":[{"path":"../shared/tsconfig.lib.json"},{"path":"./tsconfig.app.json"}]}`),
			}
		}
		host := tsoptions.NewDefaultParseConfigHost(bundled.WrapFS(iovfs.From(pkgFiles, tspath.CaseSensitive)))
		pkgSolutions := make([]*tsoptions.ParsedCommandLine, numPackages)
		for i := range numPackages {
			relPath := fmt.Sprintf("pkg%03d/solution.json", i)
			parsed, _ := tsoptions.GetParsedCommandLineOfConfigFile(
				tspath.RootedFilePathFromAbsolute(root+"/"+relPath),
				&core.CompilerOptions{},
				nil,
				host,
				nil,
			)
			if parsed == nil {
				t.Fatalf("failed to parse solution %s", relPath)
			}
			pkgSolutions[i] = parsed
		}

		sharedTargets := make([]serviceTargetEntry, numSharedFiles)
		targetIndexes := make([]int, numSharedFiles)
		for i := range numSharedFiles {
			sharedTargets[i] = makeTarget(tspath.CaseSensitive, fmt.Sprintf("%s/shared/file%03d.ts", root, i))
			targetIndexes[i] = i
		}

		got := predictNestedSolutionMaxPositions(pkgSolutions, sharedTargets, targetIndexes, tspath.CaseSensitive)
		want := make([]int, numPackages)
		if !slices.Equal(got, want) {
			t.Fatalf("predictNestedSolutionMaxPositions(120 shared) mismatch: got[0]=%d got[119]=%d, want all 0", got[0], got[numPackages-1])
		}

		// When one package also receives a target in its own directory (pos 1)
		// after shared already reached >=2 targets (pos 0), maxPos must still
		// advance to 1 for that package while all other packages remain at 0.
		withAppTarget := append(slices.Clone(sharedTargets), makeTarget(tspath.CaseSensitive, root+"/pkg042/app.ts"))
		withAppIndexes := append(slices.Clone(targetIndexes), numSharedFiles)
		gotWithApp := predictNestedSolutionMaxPositions(pkgSolutions, withAppTarget, withAppIndexes, tspath.CaseSensitive)
		wantWithApp := make([]int, numPackages)
		wantWithApp[42] = 1
		if !slices.Equal(gotWithApp, wantWithApp) {
			t.Fatalf("predictNestedSolutionMaxPositions(120 shared + pkg042 app) got[0]=%d got[42]=%d, want 0 and 1", gotWithApp[0], gotWithApp[42])
		}
	})

	t.Run("distinct-reference-directories-accumulate-count-and-max-position", func(t *testing.T) {
		solMulti := parseSolution(
			t,
			tspath.CaseSensitive,
			"multi/solution.json",
			"./dirA/tsconfig.json",
			"./dir1/tsconfig.json",
			"./dir2/tsconfig.json",
			"./dir3/tsconfig.json",
			"./dir4/tsconfig.json",
			"./dirB/tsconfig.json",
		)
		multiSolutions := []*tsoptions.ParsedCommandLine{solMulti}

		// 1 file in dirA (pos 0) + 1 file in dirB (pos 5) => total 2 matches, maxPos = 5.
		oneEach := []serviceTargetEntry{
			makeTarget(tspath.CaseSensitive, root+"/multi/dirA/a.ts"),
			makeTarget(tspath.CaseSensitive, root+"/multi/dirB/b.ts"),
		}
		if got := predictNestedSolutionMaxPositions(multiSolutions, oneEach, []int{0, 1}, tspath.CaseSensitive); !slices.Equal(got, []int{5}) {
			t.Fatalf("predictNestedSolutionMaxPositions(1 in dirA + 1 in dirB) = %v, want [5]", got)
		}

		// 3 files in dirA (pos 0, capped at 2) + 1 file in dirB (pos 5) => maxPos still updates to 5.
		manyInAAndOneInB := []serviceTargetEntry{
			makeTarget(tspath.CaseSensitive, root+"/multi/dirA/a1.ts"),
			makeTarget(tspath.CaseSensitive, root+"/multi/dirA/a2.ts"),
			makeTarget(tspath.CaseSensitive, root+"/multi/dirA/sub/a3.ts"),
			makeTarget(tspath.CaseSensitive, root+"/multi/dirB/b.ts"),
		}
		if got := predictNestedSolutionMaxPositions(multiSolutions, manyInAAndOneInB, []int{0, 1, 2, 3}, tspath.CaseSensitive); !slices.Equal(got, []int{5}) {
			t.Fatalf("predictNestedSolutionMaxPositions(3 in dirA + 1 in dirB) = %v, want [5]", got)
		}

		// 2 files in different subdirectories under dirA share the same matched ref directory => count 2, maxPos = 0.
		nestedSubdirectories := []serviceTargetEntry{
			makeTarget(tspath.CaseSensitive, root+"/multi/dirA/sub1/a.ts"),
			makeTarget(tspath.CaseSensitive, root+"/multi/dirA/sub2/b.ts"),
		}
		if got := predictNestedSolutionMaxPositions(multiSolutions, nestedSubdirectories, []int{0, 1}, tspath.CaseSensitive); !slices.Equal(got, []int{0}) {
			t.Fatalf("predictNestedSolutionMaxPositions(2 subdirectories under dirA) = %v, want [0]", got)
		}
	})
}

func TestConfigDepTrackingFSHasOverlayPackageJSON(t *testing.T) {
	t.Parallel()

	pkgOverlay := hostfs.NewTypedOverlayVFS(osvfs.FS(), map[string]string{
		"/repo/pkg/package.json": `{"name":"pkg"}`,
	})
	plainOverlay := hostfs.NewTypedOverlayVFS(osvfs.FS(), map[string]string{
		"/repo/src/index.ts": "export {};",
	})

	var (
		nilTracker     *configDepTrackingFS
		nilSpeculative *speculativeConfigFS
	)
	for _, candidate := range []vfs.FS{
		nilTracker,
		nilSpeculative,
		&speculativeConfigFS{},
		&configDepTrackingFS{FS: plainOverlay, lookup: plainOverlay, configDependencies: &configDependencies{}},
		&speculativeConfigFS{
			configDepTrackingFS: &configDepTrackingFS{FS: plainOverlay, lookup: plainOverlay, configDependencies: &configDependencies{}},
		},
	} {
		if hostfs.HasOverlayPackageJSON(candidate) {
			t.Fatalf("HasOverlayPackageJSON(%T) = true, want false", candidate)
		}
	}

	for _, tc := range []struct {
		name string
		fs   vfs.FS
	}{
		{
			name: "configDepTrackingFS_in_FS",
			fs:   &configDepTrackingFS{FS: pkgOverlay, lookup: plainOverlay, configDependencies: &configDependencies{}},
		},
		{
			name: "configDepTrackingFS_in_lookup",
			fs:   &configDepTrackingFS{FS: plainOverlay, lookup: pkgOverlay, configDependencies: &configDependencies{}},
		},
		{
			name: "speculativeConfigFS_via_embedded",
			fs: &speculativeConfigFS{
				configDepTrackingFS: &configDepTrackingFS{FS: pkgOverlay.Snapshot(), lookup: plainOverlay, configDependencies: &configDependencies{}},
			},
		},
	} {
		if !hostfs.HasOverlayPackageJSON(tc.fs) {
			t.Fatalf("%s: HasOverlayPackageJSON = false, want true", tc.name)
		}
	}

	// Stacking 6 configDepTrackingFS layers over cachedvfs.From(overlay) where
	// FS and lookup share the same child must visit each wrapper once instead
	// of 2^6 times and still detect an overlay package.json in the outer lookup.
	var stacked vfs.FS = cachedvfs.From(plainOverlay)
	for range 6 {
		stacked = &configDepTrackingFS{
			FS:                 stacked,
			lookup:             stacked,
			configDependencies: &configDependencies{},
		}
	}
	outerWithPkgLookup := &configDepTrackingFS{
		FS:                 stacked,
		lookup:             pkgOverlay,
		configDependencies: &configDependencies{},
	}
	if !hostfs.HasOverlayPackageJSON(outerWithPkgLookup) {
		t.Fatal("stacked configDepTrackingFS DAG must not exhaust step budget before reaching outer lookup")
	}

	for _, tc := range []struct {
		name string
		fs   vfs.FS
	}{
		{
			name: "configDepTrackingFS_plain_overlay",
			fs:   &configDepTrackingFS{FS: plainOverlay, lookup: osvfs.FS(), configDependencies: &configDependencies{}},
		},
		{
			name: "configDepTrackingFS_plain_overlay_in_lookup",
			fs:   &configDepTrackingFS{FS: osvfs.FS(), lookup: plainOverlay, configDependencies: &configDependencies{}},
		},
		{
			name: "speculativeConfigFS_plain_overlay",
			fs: &speculativeConfigFS{
				configDepTrackingFS: &configDepTrackingFS{FS: plainOverlay, lookup: osvfs.FS(), configDependencies: &configDependencies{}},
			},
		},
	} {
		if !hostfs.HasVirtualOverlayEntries(tc.fs) {
			t.Fatalf("%s: HasVirtualOverlayEntries = false, want true", tc.name)
		}
	}
	if hostfs.HasVirtualOverlayEntries(&configDepTrackingFS{FS: osvfs.FS(), lookup: osvfs.FS(), configDependencies: &configDependencies{}}) {
		t.Fatal("configDepTrackingFS over plain disk must report false for HasVirtualOverlayEntries")
	}

	// Self-cyclic multi-child configDepTrackingFS must stay bounded by both
	// depth and total step count.
	cyclicDep := &configDepTrackingFS{configDependencies: &configDependencies{}}
	cyclicDep.FS = cyclicDep
	cyclicDep.lookup = cyclicDep
	if hostfs.HasOverlayPackageJSON(cyclicDep) {
		t.Fatal("cyclic configDepTrackingFS must return false")
	}
	if hostfs.HasVirtualOverlayEntries(cyclicDep) {
		t.Fatal("cyclic configDepTrackingFS must return false for HasVirtualOverlayEntries")
	}
}

func TestProjectKeyClearedOnMidBuildSnapshotRotation(t *testing.T) {
	for _, sc := range []struct {
		name  string
		scope ProjectScope
	}{
		{name: "AllDeclared", scope: AllDeclared},
		{name: "ActiveOwners", scope: ActiveOwners},
	} {
		t.Run(sc.name, func(t *testing.T) {
			root := tspath.NormalizePath(t.TempDir())
			app := tspath.ResolvePath(root, "app.ts")
			pkg := tspath.ResolvePath(root, "package.json")
			writeProgramBuildFixture(t, root, map[string]string{
				"tsconfig.json": `{"compilerOptions":{"module":"esnext","moduleResolution":"bundler","strict":true,"types":[]},"files":["str.ts","num.ts","app.ts"]}`,
				"str.ts":        "export const v = 'ok';",
				"num.ts":        "export const v = 42;",
				"app.ts":        "import { v } from '#value'; export const s: string = v;",
				"package.json":  `{"name":"remap-test","imports":{"#value":"./str.ts"}}`,
			})
			disk := bundled.WrapFS(osvfs.FS())
			fs := &parallelProgramTestFS{FS: disk}
			parent := NewSession(fs)
			parent.EnableASTReuse()
			child := parent.WithOverlay(hostfs.NewTypedOverlayVFS(fs, nil))
			file := testLintTarget(fs, root, app)
			req := ProjectBuildRequest{
				Configs:  map[string]rslintconfig.RslintConfig{root: projectConfig("./tsconfig.json")},
				Targets:  target.Plan{Files: []target.File{file}},
				Policies: map[target.File]rslintconfig.ProjectPolicy{file: {ExplicitProject: &rslintconfig.ProjectDeclaration{BaseDirectory: root, Patterns: rslintconfig.ProjectPaths{"./tsconfig.json"}}}},
				Scope:    sc.scope, SingleThreaded: true,
			}
			sawApp, sawManifest, rotated := false, false, false
			fs.readFile = func(path tspath.RootedFilePath) (string, bool) {
				txt, ok := disk.ReadFile(path)
				if path.AsString() == app {
					sawApp = true
				}
				if path.AsString() == pkg {
					sawManifest = true
				}
				if sawApp && sawManifest && !rotated {
					rotated = true
					if err := os.WriteFile(filepath.FromSlash(pkg), []byte(`{"name":"remap-test","imports":{"#value":"./num.ts"}}`), 0o600); err != nil {
						t.Fatal(err)
					}
					parent.InvalidateSourceSnapshots()
				}
				return txt, ok
			}

			beforeSet, err := child.BuildProjects(req)
			if err != nil || beforeSet.Len() != 1 {
				t.Fatalf("first BuildProjects: len=%d err=%v", beforeSet.Len(), err)
			}
			if !rotated {
				t.Fatal("mid-build snapshot rotation did not trigger")
			}
			before := beforeSet.Programs()[0]
			if beforeSet.fsCache != nil {
				t.Fatal("expected SharedFSCache to be rejected after mid-build snapshot rotation")
			}
			if before.ProjectKey() != (lintprogram.ProjectKey{}) {
				t.Fatalf("stale program unexpectedly received ProjectKey %v after mid-build snapshot rotation", before.ProjectKey())
			}

			afterSet, err := child.BuildProjects(req)
			if err != nil || afterSet.Len() != 1 {
				t.Fatalf("second BuildProjects: len=%d err=%v", afterSet.Len(), err)
			}
			after := afterSet.Programs()[0]
			if before.ProjectKey() == after.ProjectKey() && before.ProjectKey() != (lintprogram.ProjectKey{}) {
				t.Fatal("rotated builds shared a nonzero ProjectKey")
			}
			var codes []int
			for _, d := range after.NoEmitDiagnostics(t.Context()) {
				codes = append(codes, int(d.Code()))
			}
			if !slices.Contains(codes, 2322) {
				t.Fatalf("second build diagnostics = %v, want TS2322", codes)
			}
		})
	}
}

func TestPlanLoadsProjectKeyClearedOnMidBuildSnapshotRotation(t *testing.T) {
	for _, sc := range []struct {
		name  string
		scope ProjectScope
	}{
		{name: "AllDeclared", scope: AllDeclared},
		{name: "ActiveOwners", scope: ActiveOwners},
	} {
		t.Run(sc.name, func(t *testing.T) {
			root := tspath.NormalizePath(t.TempDir())
			app := tspath.ResolvePath(root, "pkg-a/app.ts")
			pkg := tspath.ResolvePath(root, "pkg-a/package.json")
			sibling := tspath.ResolvePath(root, "pkg-b/b.ts")
			writeProgramBuildFixture(t, root, map[string]string{
				"pkg-a/tsconfig.json": `{"compilerOptions":{"module":"esnext","moduleResolution":"bundler","strict":true,"types":[]},"files":["str.ts","num.ts","app.ts"]}`,
				"pkg-a/str.ts":        "export const v = 'ok';",
				"pkg-a/num.ts":        "export const v = 42;",
				"pkg-a/app.ts":        "import { v } from '#value'; export const s: string = v;",
				"pkg-a/package.json":  `{"name":"remap-test","imports":{"#value":"./str.ts"}}`,
				"pkg-b/tsconfig.json": `{"compilerOptions":{"module":"esnext","moduleResolution":"bundler","strict":true,"types":[]},"files":["b.ts"]}`,
				"pkg-b/b.ts":          "export const b = 1;",
			})
			disk := bundled.WrapFS(osvfs.FS())
			fs := &parallelProgramTestFS{FS: disk}
			parent := NewSession(fs)
			parent.EnableASTReuse()
			child := parent.WithOverlay(hostfs.NewTypedOverlayVFS(fs, nil))
			fileA := testLintTarget(fs, root, app)
			fileB := testLintTarget(fs, root, sibling)
			decl := &rslintconfig.ProjectDeclaration{
				BaseDirectory: root,
				Patterns:      rslintconfig.ProjectPaths{"./pkg-a/tsconfig.json", "./pkg-b/tsconfig.json"},
			}
			req := ProjectBuildRequest{
				Configs: map[string]rslintconfig.RslintConfig{
					root: projectConfig("./pkg-a/tsconfig.json", "./pkg-b/tsconfig.json"),
				},
				Targets: target.Plan{Files: []target.File{fileA, fileB}},
				Policies: map[target.File]rslintconfig.ProjectPolicy{
					fileA: {ExplicitProject: decl},
					fileB: {ExplicitProject: decl},
				},
				Scope:          sc.scope,
				SingleThreaded: true,
			}

			armed, rotated := false, false
			fs.readFile = func(path tspath.RootedFilePath) (string, bool) {
				txt, ok := disk.ReadFile(path)
				if armed && path.AsString() == pkg && !rotated {
					rotated = true
					if err := os.WriteFile(filepath.FromSlash(pkg), []byte(`{"name":"remap-test","imports":{"#value":"./num.ts"}}`), 0o600); err != nil {
						t.Fatal(err)
					}
					parent.InvalidateSourceSnapshots()
				}
				return txt, ok
			}

			firstLoads, err := child.PlanLoads(req, root, false)
			if err != nil || len(firstLoads) != 2 {
				t.Fatalf("first PlanLoads: len=%d err=%v", len(firstLoads), err)
			}
			armed = true
			resA, err := firstLoads[0].Load()
			armed = false
			if err != nil || len(resA.Programs) != 1 {
				t.Fatalf("firstLoads[0].Load(): len=%d err=%v", len(resA.Programs), err)
			}
			if !rotated {
				t.Fatal("mid-build snapshot rotation did not trigger during PlanLoads configured Load()")
			}
			before := resA.Programs[0]
			if before.ProjectKey() != (lintprogram.ProjectKey{}) {
				t.Fatalf("stale PlanLoads program unexpectedly received ProjectKey %v after mid-build snapshot rotation", before.ProjectKey())
			}

			resB, err := firstLoads[1].Load()
			if err != nil || len(resB.Programs) != 1 {
				t.Fatalf("firstLoads[1].Load(): len=%d err=%v", len(resB.Programs), err)
			}
			type fsCacheProbeKey struct{}
			if got := lintprogram.CachedByFS(before, fsCacheProbeKey{}, func() string { return "stale" }); got != "stale" {
				t.Fatalf("CachedByFS(before) = %q, want stale", got)
			}
			if got := lintprogram.CachedByFS(resB.Programs[0], fsCacheProbeKey{}, func() string { return "fresh" }); got != "fresh" {
				t.Fatalf("sibling PlanLoads program reused evicted SharedFSCache: got %q, want fresh", got)
			}

			secondLoads, err := child.PlanLoads(req, root, false)
			if err != nil || len(secondLoads) != 2 {
				t.Fatalf("second PlanLoads: len=%d err=%v", len(secondLoads), err)
			}
			afterResA, err := secondLoads[0].Load()
			if err != nil || len(afterResA.Programs) != 1 {
				t.Fatalf("secondLoads[0].Load(): len=%d err=%v", len(afterResA.Programs), err)
			}
			if _, err := secondLoads[1].Load(); err != nil {
				t.Fatalf("secondLoads[1].Load(): %v", err)
			}
			after := afterResA.Programs[0]
			if after.ProjectKey() == (lintprogram.ProjectKey{}) {
				t.Fatal("stable PlanLoads build did not receive a ProjectKey")
			}
			var codes []int
			for _, d := range after.NoEmitDiagnostics(t.Context()) {
				codes = append(codes, int(d.Code()))
			}
			if !slices.Contains(codes, 2322) {
				t.Fatalf("second PlanLoads build diagnostics = %v, want TS2322", codes)
			}
		})
	}
}

func TestSessionNewReadThroughASTSessionReusesWithoutMutatingParent(t *testing.T) {
	t.Parallel()

	root := "/read-through"
	baseFS := hostfs.NewOverlayVFS(osvfs.FS(), map[string]string{
		root + "/tsconfig.json": `{"compilerOptions":{"noLib":true},"include":["a.ts","shared.ts"]}`,
		root + "/shared.ts":     `export const shared = 1;`,
		root + "/a.ts":          `import { shared } from "./shared"; export const a = shared;`,
	})
	parent := NewSession(baseFS)
	defer parent.ReleaseBuildCache()

	parentProg, err := parent.context.createProjectProgram(true, root, "tsconfig.json")
	if err != nil {
		t.Fatalf("parent createProjectProgram: %v", err)
	}
	parentShared := parentProg.GetSourceFile(tspath.RootedFilePathFromAbsolute(root + "/shared.ts"))
	parentA := parentProg.GetSourceFile(tspath.RootedFilePathFromAbsolute(root + "/a.ts"))
	if parentShared == nil || parentA == nil {
		t.Fatal("parent program missing expected source files")
	}

	localFS := hostfs.NewOverlayVFS(baseFS, map[string]string{
		root + "/a.ts": `import { shared } from "./shared"; export const a = shared + 1;`,
	})
	local := parent.NewReadThroughASTSession(localFS)
	localProg, err := local.context.createProjectProgram(true, root, "tsconfig.json")
	if err != nil {
		t.Fatalf("local createProjectProgram: %v", err)
	}
	localShared := localProg.GetSourceFile(tspath.RootedFilePathFromAbsolute(root + "/shared.ts"))
	localA := localProg.GetSourceFile(tspath.RootedFilePathFromAbsolute(root + "/a.ts"))
	if localShared != parentShared {
		t.Fatal("read-through session did not reuse unchanged shared.ts AST from parent ParseCache")
	}
	if localA == nil || localA == parentA || !strings.Contains(localA.Text(), "shared + 1") {
		t.Fatal("read-through session did not parse locally overridden a.ts")
	}

	// Releasing local's build cache must not evict or mutate parent's ParseCache.
	local.ReleaseBuildCache()
	local.InvalidateSourceSnapshots()

	parentProg2, err := parent.context.createProjectProgram(true, root, "tsconfig.json")
	if err != nil {
		t.Fatalf("second parent createProjectProgram: %v", err)
	}
	if got := parentProg2.GetSourceFile(tspath.RootedFilePathFromAbsolute(root + "/shared.ts")); got != parentShared {
		t.Fatal("local.ReleaseBuildCache() evicted parent ParseCache entry for shared.ts")
	}
	if got := parentProg2.GetSourceFile(tspath.RootedFilePathFromAbsolute(root + "/a.ts")); got != parentA {
		t.Fatal("local.ReleaseBuildCache() evicted or mutated parent ParseCache entry for a.ts")
	}
}

func TestSessionNewReadThroughASTSessionPreservesSourceSnapshotsAndSnapshotModes(t *testing.T) {
	t.Parallel()

	root := tspath.NormalizePath(t.TempDir())
	sharedPath := tspath.ResolvePath(root, "shared.ts")
	editedPath := tspath.ResolvePath(root, "edited.ts")
	coldPath := tspath.ResolvePath(root, "cold.ts")
	writeProgramBuildFixture(t, root, map[string]string{
		"tsconfig.json": `{"compilerOptions":{"noLib":true},"files":["shared.ts","edited.ts"]}`,
		"shared.ts":     "export const shared = 1;\n",
		"edited.ts":     "export const edited = 1;\n",
		"cold.ts":       "export const cold = 1;\n",
	})

	parentFS := bundled.WrapFS(osvfs.FS())
	parent := NewSession(parentFS)
	defer parent.ReleaseBuildCache()

	parentProg, err := parent.context.createProjectProgram(true, root, "tsconfig.json")
	if err != nil {
		t.Fatalf("parent createProjectProgram: %v", err)
	}
	parentShared := parentProg.GetSourceFile(tspath.RootedFilePathFromAbsolute(sharedPath))
	if parentShared == nil {
		t.Fatal("parent program missing shared.ts")
	}

	localFS := bundled.WrapFS(osvfs.FS())
	local := parent.NewReadThroughASTSession(localFS)
	defer local.ReleaseBuildCache()

	// Build a configured project in local so g.sources captures point-in-time
	// snapshots of shared.ts and edited.ts while reusing shared.ts AST from parent.
	localProg1, err := local.context.createProjectProgram(true, root, "tsconfig.json")
	if err != nil {
		t.Fatalf("local createProjectProgram #1: %v", err)
	}
	if got := localProg1.GetSourceFile(tspath.RootedFilePathFromAbsolute(sharedPath)); got != parentShared {
		t.Fatal("read-through session did not reuse unchanged shared.ts AST from parent")
	}
	localEdited1 := localProg1.GetSourceFile(tspath.RootedFilePathFromAbsolute(editedPath))
	if localEdited1 == nil || !strings.Contains(localEdited1.Text(), "edited = 1") {
		t.Fatalf("local edited.ts v1 = %v", localEdited1)
	}

	// Mutate all three files on disk after local has captured shared.ts and edited.ts.
	writeProgramBuildFixture(t, root, map[string]string{
		"shared.ts": "export const shared = 2;\n",
		"edited.ts": "export const edited = 2;\n",
		"cold.ts":   "export const cold = 2;\n",
	})

	// 1. Configured project host must keep serving the captured g.sources snapshots
	//    and still reuse parentShared AST without observing the disk mutation.
	localProg2, err := local.context.createProjectProgram(true, root, "tsconfig.json")
	if err != nil {
		t.Fatalf("local createProjectProgram #2: %v", err)
	}
	if got := localProg2.GetSourceFile(tspath.RootedFilePathFromAbsolute(sharedPath)); got != parentShared {
		t.Fatal("read-through session lost g.sources snapshot for shared.ts across disk mutation")
	}
	if got := localProg2.GetSourceFile(tspath.RootedFilePathFromAbsolute(editedPath)); got != localEdited1 {
		t.Fatal("read-through session lost g.sources snapshot for edited.ts across disk mutation")
	}

	// 2. rootBatchCompilerHost must expose ReadSourceText backed by g.sources and
	//    honor unboundSnapshotsReadWrite vs unboundSnapshotsReadOnly vs unboundSnapshotsNone.
	_, rwHost, _, _ := local.rootBatchCompilerHost(root, unboundSnapshotsReadWrite, false)
	rwReader, ok := rwHost.(interface {
		ReadSourceText(path tspath.RootedFilePath) (string, bool)
	})
	if !ok {
		t.Fatal("read-through rootBatchCompilerHost (ReadWrite) does not implement ReadSourceText")
	}
	if text, ok := rwReader.ReadSourceText(tspath.RootedFilePathFromAbsolute(editedPath)); !ok || !strings.Contains(text, "edited = 1") {
		t.Fatalf("rootBatchCompilerHost ReadSourceText(edited.ts) = (%q, %v), want v1 snapshot", text, ok)
	}

	_, roHost, _, _ := local.rootBatchCompilerHost(root, unboundSnapshotsReadOnly, false)
	roReader, ok := roHost.(interface {
		ReadSourceText(path tspath.RootedFilePath) (string, bool)
	})
	if !ok {
		t.Fatal("read-through rootBatchCompilerHost (ReadOnly) does not implement ReadSourceText")
	}
	if text, ok := roReader.ReadSourceText(tspath.RootedFilePathFromAbsolute(editedPath)); !ok || !strings.Contains(text, "edited = 1") {
		t.Fatalf("ReadOnly ReadSourceText(edited.ts) = (%q, %v), want v1 snapshot", text, ok)
	}
	if text, ok := roReader.ReadSourceText(tspath.RootedFilePathFromAbsolute(coldPath)); !ok || !strings.Contains(text, "cold = 2") {
		t.Fatalf("ReadOnly ReadSourceText(cold.ts) = (%q, %v), want live v2", text, ok)
	}

	// Mutate cold.ts again; because ReadOnly must NOT have inserted cold.ts into
	// g.sources, a ReadOnly compatibility program must observe cold = 3 while
	// still preserving edited = 1 from g.sources.
	writeProgramBuildFixture(t, root, map[string]string{
		"cold.ts": "export const cold = 3;\n",
	})
	compatRO, err := local.context.createCompatibilityProgramWithSnapshots(
		true,
		root,
		&core.CompilerOptions{NoLib: core.TSTrue},
		[]string{sharedPath, editedPath, coldPath},
		unboundSnapshotsReadOnly,
	)
	if err != nil {
		t.Fatalf("createCompatibilityProgramWithSnapshots(ReadOnly): %v", err)
	}
	if got := compatRO.GetSourceFile(tspath.RootedFilePathFromAbsolute(sharedPath)); got != parentShared {
		t.Fatal("ReadOnly compatibility program did not reuse parentShared AST via g.sources snapshot")
	}
	if got := compatRO.GetSourceFile(tspath.RootedFilePathFromAbsolute(editedPath)); got == nil || !strings.Contains(got.Text(), "edited = 1") {
		t.Fatalf("ReadOnly compatibility program edited.ts = %v, want v1 snapshot", got)
	}
	if got := compatRO.GetSourceFile(tspath.RootedFilePathFromAbsolute(coldPath)); got == nil || !strings.Contains(got.Text(), "cold = 3") {
		t.Fatalf("ReadOnly compatibility program cold.ts = %v, want live v3 (not cached by prior ReadOnly read)", got)
	}

	// 3. unboundSnapshotsNone bypasses g.sources and observes live edited = 2.
	compatNone, err := local.context.createCompatibilityProgramWithSnapshots(
		true,
		root,
		&core.CompilerOptions{NoLib: core.TSTrue},
		[]string{editedPath},
		unboundSnapshotsNone,
	)
	if err != nil {
		t.Fatalf("createCompatibilityProgramWithSnapshots(None): %v", err)
	}
	if got := compatNone.GetSourceFile(tspath.RootedFilePathFromAbsolute(editedPath)); got == nil || !strings.Contains(got.Text(), "edited = 2") {
		t.Fatalf("unboundSnapshotsNone compatibility program edited.ts = %v, want live v2", got)
	}
}
