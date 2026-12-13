package loader

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tsoptions"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/web-infra-dev/rslint/internal/utils"
)

// buildContext owns the services shared by every TypeScript Program
// constructed during one CLI invocation or one API request. Its lifetime is
// deliberately shorter than an LSP session: editor projects have their own
// versioned file/config caches and must not inherit invocation snapshots.
//
// The context keeps three concerns together at the Program-construction
// boundary while leaving their implementations independent:
//   - the final request-specific VFS view;
//   - source text and AST reuse through ParseCache;
//   - successful package.json/registered-tsconfig reads and extended-config
//     parses through programMetadataFS and programExtendedConfigCache.
//
// RSLINT_DISABLE_PROGRAM_METADATA_CACHE is an undocumented diagnostic escape
// hatch. When set, the Program VFS is not wrapped by either metadata snapshots
// or concurrent-query coalescing, and tsconfig extends parsing uses the upstream
// no-cache path. ParseCache keeps its own independent escape hatch.
type buildContext struct {
	parseCache *utils.ParseCache // content-keyed ASTs survive source changes
	current    atomic.Pointer[sourceGeneration]
}

// The source reader and its filesystem are published together. Disabling
// compiler metadata caching does not change the lifetime of disk observations.
type sourceGeneration struct {
	*programSourceFS
	sources *utils.ParseCache
	read    func(string) (string, bool)
}

// Callers compose path projections and overlays before constructing a context.
func newBuildContext(fs vfs.FS) *buildContext {
	c := &buildContext{parseCache: utils.NewParseCache()}
	c.current.Store(c.newGeneration(fs, os.Getenv("RSLINT_DISABLE_PROGRAM_METADATA_CACHE") == ""))
	return c
}

func (c *buildContext) newGeneration(base vfs.FS, cacheMetadata bool) *sourceGeneration {
	g := &sourceGeneration{
		programSourceFS: &programSourceFS{FS: base, current: &c.current},
		sources:         utils.NewParseCache(),
	}
	if cacheMetadata {
		g.metadata = newMetadataView(g.programSourceFS)
	}
	g.read = g.sources.SnapshotReader(g.fs())
	return g
}

func (g *sourceGeneration) fs() vfs.FS {
	if g.metadata != nil {
		return g.metadata
	}
	// Managed disk views still need cross-generation write notifications
	// when the compiler metadata cache is disabled.
	if _, managed := g.FS.(utils.SourceView); managed {
		return g.programSourceFS
	}
	return g.FS
}

func (g *sourceGeneration) compilerFS() vfs.FS {
	if g.metadata != nil {
		if parallel := g.metadata.parallelFS.Load(); parallel != nil {
			return parallel
		}
	}
	return g.fs()
}

func (c *buildContext) FS() vfs.FS {
	return c.current.Load().fs()
}

func (c *buildContext) enableConcurrentProgramQueries() {
	if view := c.current.Load().metadata; view != nil {
		view.enableParallel()
	}
}

func (c *buildContext) compilerFS() vfs.FS {
	return c.current.Load().compilerFS()
}

func (c *buildContext) newCompilerHostWithCache(cwd string) compiler.CompilerHost {
	host, sources := c.compilerHost(cwd)
	return utils.WithCompilerCaches(host, c.parseCache, sources)
}

func (c *buildContext) newTransientCompilerHost(cwd string) compiler.CompilerHost {
	host, sources := c.compilerHost(cwd)
	return utils.WithSourceSnapshots(host, sources)
}

func (c *buildContext) newCompilerHost(cwd string) compiler.CompilerHost {
	host, _ := c.compilerHost(cwd)
	return host
}

func (c *buildContext) compilerHost(cwd string) (compiler.CompilerHost, *utils.ParseCache) {
	g := c.current.Load()
	view := g.metadata
	if view == nil {
		host := compiler.NewCompilerHost(g.fs(), bundled.LibPath(), nil, nil, nil)
		return utils.WithCurrentDirectory(host, cwd), g.sources
	}
	host := compiler.NewCompilerHost(g.compilerFS(), bundled.LibPath(), &view.extended, nil, nil)
	return &programBuildCompilerHost{CompilerHost: utils.WithCurrentDirectory(host, cwd), view: view}, g.sources
}

// createProjectProgram creates a tsconfig-backed Program and preserves the
// lenient syntactic-error behavior used by the CLI and API.
func (c *buildContext) createProjectProgram(singleThreaded bool, cwd string, tsconfigPath string) (*compiler.Program, error) {
	config, err := c.parseConfig(cwd, tsconfigPath)
	if err != nil {
		return nil, err
	}
	return utils.CreateProgramFromParsedConfigLenient(singleThreaded, config, c.newCompilerHostWithCache(cwd))
}

// parseConfig reads metadata without binding the source cache to a filesystem.
// Program construction chooses its serial or parallel view before doing that.
func (c *buildContext) parseConfig(cwd string, tsconfigPath string) (*tsoptions.ParsedCommandLine, error) {
	resolvedConfigPath := tspath.ResolvePath(cwd, tsconfigPath)
	rootedConfigPath, ok := tspath.TryRootedFilePathFromAbsolute(resolvedConfigPath)
	if !ok || !c.compilerFS().FileExists(rootedConfigPath) {
		return nil, fmt.Errorf("couldn't read tsconfig at %v", resolvedConfigPath)
	}
	c.registerTSConfig(resolvedConfigPath)

	config, _ := tsoptions.GetParsedCommandLineOfConfigFile(
		rootedConfigPath,
		&core.CompilerOptions{},
		nil,
		tsoptions.NewDefaultParseConfigHost(c.compilerFS()),
		c.extendedConfigCacheInterface(),
	)
	return config, nil
}

// createCompatibilityProgram creates a source-only compiler Program using the
// same source/metadata view as configured projects. The loader adapts it to the
// same rslint Program facade before returning a result.
func (c *buildContext) createCompatibilityProgram(
	singleThreaded bool,
	cwd string,
	compilerOptions *core.CompilerOptions,
	rootFileNames []string,
) (*compiler.Program, error) {
	return utils.CreateProgramFromOptionsLenient(
		singleThreaded,
		compilerOptions,
		rootFileNames,
		c.newCompilerHostWithCache(cwd),
	)
}

// retainOnlySourceFiles bounds the append-mostly parsed-AST cache to SourceFile
// objects still retained by the supplied Programs.
func (c *buildContext) retainOnlySourceFiles(programs []*compiler.Program) {
	c.parseCache.RetainOnly(programs)
}

func (c *buildContext) setWeakASTs(weakASTs bool) {
	c.parseCache.SetWeakASTs(weakASTs)
}

// Publish one complete generation. Previously returned Programs retain their
// own filesystem and config reads. Source text is released after the swap.
func (c *buildContext) invalidateSourceSnapshots() {
	previous := c.current.Load()
	next := c.newGeneration(utils.NextSourceFS(previous.FS), previous.metadata != nil)
	if previous.metadata != nil && previous.metadata.parallelFS.Load() != nil {
		next.metadata.enableParallel()
	}
	c.current.Store(next)
	previous.sources.InvalidateSourceSnapshots()
}

func (c *buildContext) registerTSConfig(fileName string) {
	if view := c.current.Load().metadata; view != nil {
		view.registerTSConfig(fileName)
	}
}

func (c *buildContext) extendedConfigCacheInterface() tsoptions.ExtendedConfigCache {
	if view := c.current.Load().metadata; view != nil {
		return &view.extended
	}
	return nil
}

// programBuildCompilerHost only adds project-reference registration to the
// upstream compiler host. All other CompilerHost behavior remains delegated.
type programBuildCompilerHost struct {
	compiler.CompilerHost
	view *programMetadataFS
}

func (h *programBuildCompilerHost) GetCurrentDirectory() tspath.RootedDirectoryPath {
	return utils.HostCurrentDirectory(h.CompilerHost)
}

func (h *programBuildCompilerHost) GetResolvedProjectReference(fileName tspath.RootedFilePath, path tspath.PathKey) *tsoptions.ParsedCommandLine {
	h.view.registerTSConfig(fileName.AsString())
	commandLine, _ := tsoptions.GetParsedCommandLineOfConfigFilePath(
		fileName,
		path,
		nil,
		nil,
		tsoptions.NewDefaultParseConfigHost(h.FS()),
		&h.view.extended,
	)
	return commandLine
}

// programExtendedConfigCache is request-local and append-only. Parsing happens
// outside sync.Map so recursively extended configs never hold one entry lock
// while requesting another (which can deadlock under adversarial cross-cycles).
// Concurrent misses may duplicate parsing, but LoadOrStore makes every caller
// use one immutable winning result. Raw config reads remain single-flight in
// programMetadataFS even in that rare case.
type programExtendedConfigCache struct {
	metadataFS *programMetadataFS
}

type programExtendedConfigGeneration struct {
	entries sync.Map // exact fileName -> *tsoptions.ExtendedConfigCacheEntry
}

var _ tsoptions.ExtendedConfigCache = (*programExtendedConfigCache)(nil)

func (c *programExtendedConfigCache) GetExtendedConfig(
	fileName tspath.RootedFilePath,
	path tspath.PathKey,
	resolutionStack []tspath.PathKey,
	fs vfs.FS,
) *tsoptions.ExtendedConfigCacheEntry {
	key := fileName.AsString()
	c.metadataFS.registerTSConfig(key)
	generation := c.metadataFS.extendedConfigGeneration.Load()
	if cached, ok := generation.entries.Load(key); ok {
		return mustExtendedConfigCacheEntry(cached)
	}

	candidate := tsoptions.ParseExtendedConfig(fileName, path, resolutionStack, fs, c)
	actual, _ := generation.entries.LoadOrStore(key, candidate)
	return mustExtendedConfigCacheEntry(actual)
}

func mustExtendedConfigCacheEntry(value any) *tsoptions.ExtendedConfigCacheEntry {
	entry, ok := value.(*tsoptions.ExtendedConfigCacheEntry)
	if !ok {
		panic("program extended config cache contains an unexpected value")
	}
	return entry
}

// programMetadataFS snapshots only successful reads of package.json and
// explicitly registered tsconfig files. Source files, .gitignore files, rslint
// configs, and arbitrary JSON remain delegated to the underlying VFS.
//
// Cache keys are the exact path strings received by ReadFile. Detection may
// inspect a cross-platform basename, but it never cleans, case-folds, resolves,
// or resolves the key to a real path; lexical, symlink, case, and overlay
// aliases therefore cannot be merged accidentally.
type programMetadataFS struct {
	*programSourceFS
	parallelFS               atomic.Pointer[parallelProgramFS]
	extended                 programExtendedConfigCache
	configPaths              sync.Map // exact fileName -> struct{}
	generation               atomic.Pointer[programMetadataGeneration]
	extendedConfigGeneration atomic.Pointer[programExtendedConfigGeneration]
}

type programMetadataGeneration struct {
	entries sync.Map // exact fileName -> string or *programMetadataRead
}

type programMetadataRead struct {
	ready     chan struct{}
	content   string
	ok        bool
	completed bool
}

var _ vfs.FS = (*programMetadataFS)(nil)

func newMetadataView(base *programSourceFS) *programMetadataFS {
	f := &programMetadataFS{programSourceFS: base}
	f.extended.metadataFS = f
	f.generation.Store(&programMetadataGeneration{})
	f.extendedConfigGeneration.Store(&programExtendedConfigGeneration{})
	return f
}

func (f *programMetadataFS) registerTSConfig(fileName string) {
	f.configPaths.Store(fileName, struct{}{})
}

func (f *programMetadataFS) shouldCache(fileName string) bool {
	if isPackageJSONPath(fileName) {
		return true
	}
	_, registered := f.configPaths.Load(fileName)
	return registered
}

func isPackageJSONPath(fileName string) bool {
	if separator := strings.LastIndexAny(fileName, `/\`); separator >= 0 {
		fileName = fileName[separator+1:]
	}
	return fileName == "package.json"
}

func (f *programMetadataFS) ReadFile(fileName tspath.RootedFilePath) (string, bool) {
	key := fileName.AsString()
	if !f.shouldCache(key) {
		return f.FS.ReadFile(fileName)
	}

	generation := f.generation.Load()
	for {
		actual, ok := generation.entries.Load(key)
		if !ok {
			candidate := &programMetadataRead{ready: make(chan struct{})}
			var loaded bool
			actual, loaded = generation.entries.LoadOrStore(key, candidate)
			if !loaded {
				return f.readAndPublish(generation, fileName, candidate)
			}
		}
		if content, completed := completedProgramMetadataRead(actual); completed {
			return content, true
		}
		read := mustProgramMetadataRead(actual)
		<-read.ready
		if read.completed {
			return read.content, read.ok
		}
	}
}

// ReadSourceBOM forwards to the wrapped VFS. Embedding vfs.FS promotes only
// that interface's methods, so this layer has to pass [BOMSource] through by
// hand or every overlay identity below it becomes invisible.
func (f *programSourceFS) ReadSourceBOM(path string) (bool, error) {
	return utils.ReadSourceBOM(f.FS, path)
}

func completedProgramMetadataRead(value any) (string, bool) {
	content, ok := value.(string)
	return content, ok
}

func mustProgramMetadataRead(value any) *programMetadataRead {
	read, ok := value.(*programMetadataRead)
	if !ok {
		panic("program metadata cache contains an unexpected value")
	}
	return read
}

func (f *programMetadataFS) readAndPublish(
	generation *programMetadataGeneration,
	fileName tspath.RootedFilePath,
	read *programMetadataRead,
) (content string, ok bool) {
	key := fileName.AsString()
	completed := false
	defer func() {
		if !completed {
			// A panicking underlying VFS must not strand concurrent waiters.
			generation.entries.CompareAndDelete(key, read)
			close(read.ready)
		}
	}()

	content, ok = f.FS.ReadFile(fileName)
	read.content = content
	read.ok = ok
	read.completed = true
	if ok {
		generation.entries.CompareAndSwap(key, read, content)
	} else {
		// Failures are observations, not snapshots. A later call may recover
		// after an overlay or transient filesystem condition changes.
		generation.entries.CompareAndDelete(key, read)
	}
	close(read.ready)
	completed = true
	return content, ok
}

// programSourceFS forwards mutations to the active disk view even when
// compiler metadata caching is disabled. It holds no source text.
type programSourceFS struct {
	vfs.FS
	current  *atomic.Pointer[sourceGeneration]
	metadata *programMetadataFS
}

// An older Program can still write through its own FS. The writer's VFS
// observes the mutation directly. Notify the active view as well, without
// modifying disk or compiler caches belonging to other published Programs.
func (f *programSourceFS) afterWrite(timestampsOnly bool) {
	f.metadata.invalidate(timestampsOnly)
	if active := f.current.Load(); active.programSourceFS != f {
		utils.InvalidateSourceFS(active.FS, timestampsOnly)
		active.metadata.invalidate(timestampsOnly)
	}
}

func (f *programMetadataFS) resetMetadata() {
	if parallel := f.parallelFS.Load(); parallel != nil {
		parallel.resetMetadata()
	}
}

func (f *programMetadataFS) invalidate(timestampsOnly bool) {
	if f == nil {
		return
	}
	if timestampsOnly {
		f.resetMetadata()
		return
	}
	// Retire the parsed-config cache last. An in-flight parse using an old
	// file or existence observation may only populate the old config cache.
	f.generation.Store(&programMetadataGeneration{})
	if parallel := f.parallelFS.Load(); parallel != nil {
		parallel.invalidate()
	}
	f.extendedConfigGeneration.Store(&programExtendedConfigGeneration{})
}

func (f *programSourceFS) WriteFile(path tspath.RootedFilePath, data string) error {
	defer f.afterWrite(false)
	return f.FS.WriteFile(path, data)
}

func (f *programSourceFS) AppendFile(path tspath.RootedFilePath, data string) error {
	defer f.afterWrite(false)
	return f.FS.AppendFile(path, data)
}

func (f *programSourceFS) Remove(path tspath.RootedPath) error {
	defer f.afterWrite(false)
	return f.FS.Remove(path)
}

// Timestamp changes leave source text, config reads and resolved paths intact.
func (f *programSourceFS) Chtimes(path tspath.RootedPath, aTime time.Time, mTime time.Time) error {
	defer f.afterWrite(true)
	return f.FS.Chtimes(path, aTime, mTime)
}
