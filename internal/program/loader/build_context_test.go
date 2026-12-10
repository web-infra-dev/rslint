package loader

// cspell:ignore synctest

import (
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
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
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	rslintconfig "github.com/web-infra-dev/rslint/internal/config"
	"github.com/web-infra-dev/rslint/internal/config/target"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/utils"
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
			program, err := utils.CreateProgramFromParsedConfigLenient(true, parsed, context.newCompilerHostWithCache(root))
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
	overlay := utils.NewOverlayVFS(osvfs.FS(), map[string]string{
		fileName: "let a = 1;\n",
	})
	metadata := newProgramMetadataFS(overlay)
	parallel := metadata.enableParallel()

	for name, fsys := range map[string]utils.BOMSource{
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
	cache := utils.NewParseCache()
	hostA := utils.WithParseCache(compiler.NewCompilerHost(metadata, bundled.LibPath(), nil, nil, nil), cache)
	hostB := utils.WithParseCache(compiler.NewCompilerHost(parallel, bundled.LibPath(), nil, nil, nil), cache)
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
			cachedDisk := utils.NewCachedDiskFS()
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
			session, published := buildTwoProjectSessionForMutationTest(t, root, utils.CachedFS(disk))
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
			disk := utils.NewCachedDiskFS()
			path := tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(root, "linked/dep.ts"))
			first := disk.Realpath(path.AsPath())
			const buffer = "export const value = 1;"
			session := NewSession(utils.NewOverlayVFS(disk, map[string]string{first.AsString(): utils.BOM + buffer}))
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
				bom, err := utils.ReadSourceBOM(view, path.AsString())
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
	writeProgramBuildFixture(t, root, map[string]string{"file.ts": utils.BOM + "export {};"})
	path := tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(root, "file.ts"))
	frozen, err := WithFrozenIO(utils.NewCachedDiskFS(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	session := NewSession(utils.NewOverlayVFS(frozen, nil))
	writer := session.FS()
	session.InvalidateSourceSnapshots()
	active := session.FS()
	if _, ok := active.ReadFile(path); !ok {
		t.Fatal("failed to load source")
	}
	if has, err := utils.ReadSourceBOM(active, path.AsString()); err != nil || !has {
		t.Fatalf("expected BOM before write, got %v, %v", has, err)
	}
	if err := writer.WriteFile(path, "export {};"); err != nil {
		t.Fatal(err)
	}
	if has, err := utils.ReadSourceBOM(active, path.AsString()); err != nil || has {
		t.Fatalf("active BOM was stale after retained Program wrote, got %v, %v", has, err)
	}
}

func TestSessionChtimesPreservesPublishedRealpath(t *testing.T) {
	t.Run("uncached", func(t *testing.T) {
		verifyChtimesPreservesPublishedRealpath(t, bundled.WrapFS(osvfs.FS()))
	})
	t.Run("default-cached-disk", func(t *testing.T) {
		verifyChtimesPreservesPublishedRealpath(t, utils.NewCachedDiskFS())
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
		{name: "default-cached-disk", newFS: utils.NewCachedDiskFS},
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
	overlay := utils.NewTypedOverlayVFS(baseFS, map[string]string{
		aPath: "export const a = 2;\n",
	})
	roundSession := session.WithOverlay(overlay, overlay)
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
	overlay1 := utils.NewTypedOverlayVFS(baseFS, map[string]string{
		aPath: "import { keep } from './unchanged';\nexport const a = keep + 1;\n",
	})
	round1 := session.WithOverlay(overlay1, overlay1)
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

func TestOverlaySessionInvalidateSourceSnapshotsRotatesOverlayAndBaseGenerations(t *testing.T) {
	t.Run("mutable overlay map entry", func(t *testing.T) {
		root := tspath.NormalizePath(t.TempDir())
		filePath := tspath.ResolvePath(root, "virtual.ts")
		baseFS := bundled.WrapFS(cachedvfs.From(osvfs.FS()))
		virtualFiles := map[string]string{filePath: "one"}
		overlay := utils.NewTypedOverlayVFS(baseFS, virtualFiles)

		session := NewOverlaySession(overlay, overlay)
		if got, ok := session.ReadSnapshotFile(filePath); !ok || got != "one" {
			t.Fatalf("initial ReadSnapshotFile = (%q, %v), want one", got, ok)
		}
		virtualFiles[filePath] = "two"
		session.InvalidateSourceSnapshots()
		if got, ok := session.ReadSnapshotFile(filePath); !ok || got != "two" {
			t.Fatalf("post-invalidation ReadSnapshotFile = (%q, %v), want two", got, ok)
		}

		// Parent invalidation must also rotate child WithOverlay snapshot views.
		parent := NewSession(baseFS)
		child := parent.WithOverlay(overlay, overlay)
		if got, ok := child.ReadSnapshotFile(filePath); !ok || got != "two" {
			t.Fatalf("child initial ReadSnapshotFile = (%q, %v), want two", got, ok)
		}
		virtualFiles[filePath] = "three"
		parent.InvalidateSourceSnapshots()
		if got, ok := child.ReadSnapshotFile(filePath); !ok || got != "three" {
			t.Fatalf("child ReadSnapshotFile after parent invalidation = (%q, %v), want three", got, ok)
		}
	})

	t.Run("empty overlay over value-backed filesystem", func(t *testing.T) {
		root := tspath.NormalizePath(t.TempDir())
		diskPath := tspath.ResolvePath(root, "disk.ts")
		if err := os.WriteFile(diskPath, []byte("one"), 0o644); err != nil {
			t.Fatal(err)
		}
		valBase := valueBackedTestFS{FS: bundled.WrapFS(osvfs.FS())}
		overlay := utils.NewTypedOverlayVFS(valBase, nil)
		session := NewOverlaySession(overlay, overlay)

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
			overlayProject := utils.NewTypedOverlayVFS(baseFS, map[string]string{
				checksPath: "{\n  \"extends\": \"./base.jsonc\",\n  \"compilerOptions\": { \"noLib\": true, \"strict\": true },\n  \"files\": [\"a.ts\"]\n}\n",
			})
			reusedProject := session.WithOverlay(overlayProject, overlayProject)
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
			overlayExt := utils.NewTypedOverlayVFS(baseFS, map[string]string{
				basePath: "{\n  \"compilerOptions\": { \"noImplicitAny\": true }\n}\n",
			})
			reusedExt := session.WithOverlay(overlayExt, overlayExt)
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
	set0, err := session.BuildProjects(req)
	if err != nil || set0.Len() != 1 {
		t.Fatalf("round 0 BuildProjects: len=%d err=%v", set0.Len(), err)
	}
	metaGen0 := set0.Programs()[0].MetadataGeneration()
	if metaGen0 == nil {
		t.Fatal("expected non-nil MetadataGeneration on reusable loader Program")
	}

	countingFS.resetCounts()
	overlay := utils.NewTypedOverlayVFS(countingFS, map[string]string{
		appPath: "export const app = 2;\n",
	})
	round1 := session.WithOverlay(overlay, overlay)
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

	// Rebuilding on another fresh overlay child must preserve MetadataGeneration
	// for app.ts edits while rotating MetadataGeneration when symlinked manifest.js
	// modifies package.json.
	round1Build := session.WithOverlay(overlay, overlay)
	set1, err := round1Build.BuildProjects(req)
	if err != nil || set1.Len() != 1 {
		t.Fatalf("round 1 BuildProjects: len=%d err=%v", set1.Len(), err)
	}
	if set1.Programs()[0].MetadataGeneration() != metaGen0 {
		t.Fatal("MetadataGeneration changed unexpectedly for pure source edit")
	}

	manifestOverlay := utils.NewTypedOverlayVFS(countingFS, map[string]string{
		manifestPath: `{"name":"probe-count-fixture","type":"module"}`,
	})
	round2 := session.WithOverlay(manifestOverlay, manifestOverlay)
	set2, err := round2.BuildProjects(req)
	if err != nil || set2.Len() != 1 {
		t.Fatalf("round 2 BuildProjects: len=%d err=%v", set2.Len(), err)
	}
	if set2.Programs()[0].MetadataGeneration() == metaGen0 {
		t.Fatal("MetadataGeneration did not rotate after symlinked package.json target changed")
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

			overlayB := utils.NewTypedOverlayVFS(baseFS, map[string]string{
				tsconfigB: `{"compilerOptions":{"noLib":true,"strict":true},"files":["b.ts"]}`,
			})
			child := parent.WithOverlay(overlayB, overlayB)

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
					overlay := utils.NewTypedOverlayVFS(baseFS, map[string]string{
						aliasEditPath:    updatedManifest,
						manifestDataPath: updatedManifest,
					})
					round1 := session.WithOverlay(overlay, overlay)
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

			overlay := utils.NewTypedOverlayVFS(baseFS, map[string]string{
				leafPath: `{"compilerOptions":{"strictNullChecks":true}}`,
			})
			round1 := session.WithOverlay(overlay, overlay)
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
		overlay := utils.NewTypedOverlayVFS(base, map[string]string{
			appPath: "export const app = 2;\n",
		})
		child := parent.WithOverlay(overlay, overlay)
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
