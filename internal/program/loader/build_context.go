package loader

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/collections"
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
	parseCache *utils.ParseCache
	current    atomic.Pointer[sourceGeneration]
	request    *requestSources
}

// Sessions sharing disk snapshots also share invalidation. Source reads and
// compiler hosts retain the generation they acquired before a rotation.
type requestSources struct {
	mu    sync.Mutex
	epoch uint64
}

type sourceGeneration struct {
	*programSourceFS
	baseSources *utils.ParseCache
	sources     *utils.ParseCache
	read        func(string) (string, bool)
	probe       *overlayProbe
	epoch       uint64
}

func newBuildContext(fs vfs.FS) *buildContext {
	return newOverlayBuildContext(fs, nil, nil)
}

func overlayAddsNewFileOrPackageJSON(overlay *utils.OverlayVFS) bool {
	if overlay == nil || len(overlay.VirtualFiles) == 0 {
		return false
	}
	baseFS := overlay.BaseFS()
	if baseFS == nil {
		return true
	}
	// A virtual name can resolve to an existing file even when one of its
	// parent directories is missing. OverlayVFS exposes all those parents to
	// module and config lookup. Check each directory at most once per view.
	var checked collections.Set[tspath.RootedDirectoryPath]
	checkParent := func(dir tspath.RootedDirectoryPath) (missing, stop bool) {
		if !checked.AddIfAbsent(dir) {
			return false, true
		}
		missing = !baseFS.DirectoryExists(dir)
		return missing, missing
	}
	for virtualPath := range overlay.VirtualFiles {
		if isPackageJSONPath(virtualPath) {
			return true
		}
		rooted, ok := tspath.TryRootedFilePathFromAbsolute(tspath.NormalizePath(virtualPath))
		if !ok || !baseFS.FileExists(rooted) {
			return true
		}
		if missing, _ := rooted.Directory().ForEachAncestorDirectory(checkParent); missing {
			return true
		}
	}
	return false
}

// overlayProbe memoizes per-overlay invalidation queries across buildContext,
// Session.WithOverlay, plannedProjectFallback, and programMetadataFS so each
// overlaid file's base existence and each queried config/manifest path's
// Realpath is probed at most once across serial and parallel callers.
type overlayProbe struct {
	overlay              *utils.OverlayVFS
	newOrPkgMu           sync.Mutex
	checkedNewOrPkg      bool
	addsNewOrPackageJSON bool
	touchedPaths         sync.Map // exact path string -> bool or pending path query
}

func newOverlayProbe(overlay *utils.OverlayVFS) *overlayProbe {
	if overlay == nil {
		return nil
	}
	return &overlayProbe{overlay: overlay}
}

func (p *overlayProbe) hasEntries() bool {
	return p != nil && p.overlay != nil && len(p.overlay.VirtualFiles) > 0
}

func (p *overlayProbe) addsNewFileOrPackageJSON() bool {
	if !p.hasEntries() {
		return false
	}
	p.newOrPkgMu.Lock()
	defer p.newOrPkgMu.Unlock()
	if !p.checkedNewOrPkg {
		adds := overlayAddsNewFileOrPackageJSON(p.overlay)
		p.addsNewOrPackageJSON = adds
		p.checkedNewOrPkg = true
	}
	return p.addsNewOrPackageJSON
}

func (p *overlayProbe) hasVirtualFile(path string) bool {
	if !p.hasEntries() || path == "" {
		return false
	}
	return cachedPathQuery(&p.touchedPaths, path, p.overlay.HasVirtualFile)
}

func (g *sourceGeneration) overlay() *utils.OverlayVFS {
	if g.probe != nil {
		return g.probe.overlay
	}
	return nil
}
func (g *sourceGeneration) baseFS() vfs.FS {
	if g.probe != nil {
		return g.probe.overlay.BaseFS()
	}
	return g.FS
}

func newOverlayBuildContext(fs vfs.FS, overlay *utils.OverlayVFS, parent *buildContext) *buildContext {
	c := &buildContext{}
	var previous *sourceGeneration
	if parent == nil {
		c.parseCache = utils.NewParseCache()
		c.request = &requestSources{}
	} else {
		c.parseCache = parent.parseCache
		c.request = parent.request
		previous = parent.current.Load()
	}
	c.current.Store(c.newGeneration(fs, os.Getenv("RSLINT_DISABLE_PROGRAM_METADATA_CACHE") == "", overlay, previous))
	return c
}

func (c *buildContext) newGeneration(fs vfs.FS, cacheMetadata bool, overlay *utils.OverlayVFS, parent *sourceGeneration) *sourceGeneration {
	g := &sourceGeneration{
		programSourceFS: &programSourceFS{FS: fs, current: &c.current},
		probe:           newOverlayProbe(overlay),
	}
	if parent == nil {
		g.baseSources = utils.NewParseCache()
	} else {
		g.baseSources = parent.baseSources
		g.epoch = parent.epoch
	}
	g.sources = g.baseSources.OverlaySources(overlay)
	if cacheMetadata {
		var base *programMetadataState
		if parent != nil && parent.metadata != nil {
			base = parent.metadata.baseState
		} else {
			base = newProgramMetadataState(g.baseFS())
		}
		g.metadata = newMetadataView(g.programSourceFS, base, g.probe)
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
	config, _, err := c.parseConfigWithDeps(cwd, tsconfigPath)
	return config, err
}

// parseConfigWithDeps parses tsconfigPath and returns every existing config and
// package manifest path read or probed while resolving the configuration and
// its transitive extends graph.
func (c *buildContext) parseConfigWithDeps(cwd string, tsconfigPath string) (*tsoptions.ParsedCommandLine, []string, error) {
	resolvedConfigPath := tspath.ResolvePath(cwd, tsconfigPath)
	rootedConfigPath, ok := tspath.TryRootedFilePathFromAbsolute(resolvedConfigPath)
	tracker := &configDepTrackingFS{FS: c.compilerFS()}
	if !ok || !tracker.FileExists(rootedConfigPath) {
		return nil, nil, fmt.Errorf("couldn't read tsconfig at %v", resolvedConfigPath)
	}
	c.registerTSConfig(resolvedConfigPath)

	var extCache tsoptions.ExtendedConfigCache
	if metadata := c.current.Load().metadata; metadata != nil {
		extCache = &configDepCollector{
			inner:   &metadata.extended,
			tracker: tracker,
		}
	}
	config, _ := tsoptions.GetParsedCommandLineOfConfigFile(
		rootedConfigPath,
		&core.CompilerOptions{},
		nil,
		tsoptions.NewDefaultParseConfigHost(tracker),
		extCache,
	)
	return config, tracker.deps, nil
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

func (c *buildContext) retainOnlyFileGroups(groups [][]*ast.SourceFile) {
	c.parseCache.RetainOnlyFileGroups(groups)
}

func (c *buildContext) setWeakASTs(weakASTs bool) {
	c.parseCache.SetWeakASTs(weakASTs)
}

// Callers hold the request lock. Rebuild the filesystem and metadata together
// so a previous compiler never observes a later generation's config cache.
func (c *buildContext) rotateSources() {
	previous := c.current.Load()
	fs := utils.NextSourceFS(previous.FS)
	var overlay *utils.OverlayVFS
	if previous.probe != nil {
		overlay, _ = utils.SourceSnapshotIdentity(fs).(*utils.OverlayVFS)
	}
	next := c.newGeneration(fs, previous.metadata != nil, overlay, nil)
	next.epoch = c.request.epoch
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
	entries sync.Map // exact fileName -> *cachedExtendedConfigEntry
}

type cachedExtendedConfigEntry struct {
	entry *tsoptions.ExtendedConfigCacheEntry
	deps  []string
}

type configDepTrackingFS struct {
	vfs.FS
	mu   sync.Mutex
	seen map[string]struct{}
	deps []string
}

func unwrapConfigDepTrackingFS(fs vfs.FS) vfs.FS {
	for {
		tracker, ok := fs.(*configDepTrackingFS)
		if !ok {
			return fs
		}
		fs = tracker.FS
	}
}

func (d *configDepTrackingFS) SourceSnapshotFS() vfs.FS {
	return d.FS
}

func (d *configDepTrackingFS) ReadSourceBOM(path string) (bool, error) {
	return utils.ReadSourceBOM(d.FS, path)
}

func (d *configDepTrackingFS) record(path string) {
	if path == "" {
		return
	}
	d.mu.Lock()
	if _, exists := d.seen[path]; !exists {
		if d.seen == nil {
			d.seen = make(map[string]struct{})
		}
		d.seen[path] = struct{}{}
		d.deps = append(d.deps, path)
	}
	d.mu.Unlock()
}

func (d *configDepTrackingFS) recordAll(paths []string) {
	if len(paths) == 0 {
		return
	}
	d.mu.Lock()
	for _, path := range paths {
		if path == "" {
			continue
		}
		if _, exists := d.seen[path]; !exists {
			if d.seen == nil {
				d.seen = make(map[string]struct{}, len(paths))
			}
			d.seen[path] = struct{}{}
			d.deps = append(d.deps, path)
		}
	}
	d.mu.Unlock()
}

func (d *configDepTrackingFS) ReadFile(path tspath.RootedFilePath) (string, bool) {
	content, ok := d.FS.ReadFile(path)
	if ok {
		d.record(path.AsString())
	}
	return content, ok
}

func (d *configDepTrackingFS) FileExists(path tspath.RootedFilePath) bool {
	exists := d.FS.FileExists(path)
	if exists {
		d.record(path.AsString())
	}
	return exists
}

type configDepCollector struct {
	inner   *programExtendedConfigCache
	tracker *configDepTrackingFS
}

func (c *configDepCollector) GetExtendedConfig(
	fileName tspath.RootedFilePath,
	path tspath.PathKey,
	resolutionStack []tspath.PathKey,
	fs vfs.FS,
) *tsoptions.ExtendedConfigCacheEntry {
	c.tracker.record(fileName.AsString())
	if c.inner == nil {
		return tsoptions.ParseExtendedConfig(fileName, path, resolutionStack, c.tracker, c)
	}
	cached := c.inner.getExtendedConfigWithDeps(fileName, path, resolutionStack, c.tracker)
	c.tracker.recordAll(cached.deps)
	return cached.entry
}

var _ tsoptions.ExtendedConfigCache = (*programExtendedConfigCache)(nil)

func (c *programExtendedConfigCache) GetExtendedConfig(
	fileName tspath.RootedFilePath,
	path tspath.PathKey,
	resolutionStack []tspath.PathKey,
	fs vfs.FS,
) *tsoptions.ExtendedConfigCacheEntry {
	cached := c.getExtendedConfigWithDeps(fileName, path, resolutionStack, fs)
	if tracker, ok := fs.(*configDepTrackingFS); ok {
		tracker.recordAll(cached.deps)
	}
	return cached.entry
}

func (c *programExtendedConfigCache) getExtendedConfigWithDeps(
	fileName tspath.RootedFilePath,
	path tspath.PathKey,
	resolutionStack []tspath.PathKey,
	fs vfs.FS,
) *cachedExtendedConfigEntry {
	key := fileName.AsString()
	f := c.metadataFS
	f.registerTSConfig(key)
	underlyingFS := unwrapConfigDepTrackingFS(fs)

	if !f.probe.hasEntries() {
		generation := f.extendedConfigGeneration.Load()
		if cached, ok := generation.entries.Load(key); ok {
			return mustCachedExtendedConfigEntry(cached)
		}
		tracker := &configDepTrackingFS{FS: underlyingFS}
		tracker.record(key)
		collector := &configDepCollector{inner: c, tracker: tracker}
		candidate := tsoptions.ParseExtendedConfig(fileName, path, resolutionStack, tracker, collector)
		wrapped := &cachedExtendedConfigEntry{entry: candidate, deps: tracker.deps}
		actual, _ := generation.entries.LoadOrStore(key, wrapped)
		return mustCachedExtendedConfigEntry(actual)
	}

	// Overlay sessions keep parsed extended configs isolated from baseState so
	// overlay-supplied options (including through transitive extends or symlinked
	// package.json resolution) can never leak into later generations.
	localGen := f.extendedConfigGeneration.Load()
	if cached, ok := localGen.entries.Load(key); ok {
		return mustCachedExtendedConfigEntry(cached)
	}
	if f.baseState != nil && !f.probe.addsNewFileOrPackageJSON() && !f.isOverlaid(key) {
		if baseGen := f.baseState.extendedConfigGeneration.Load(); baseGen != nil {
			if cached, ok := baseGen.entries.Load(key); ok {
				baseEntry := mustCachedExtendedConfigEntry(cached)
				clean := true
				for _, dep := range baseEntry.deps {
					if f.isOverlaid(dep) {
						clean = false
						break
					}
				}
				if clean {
					return baseEntry
				}
				f.usedLocalOverlayMetadata.Store(true)
			}
		}
	}
	if f.isOverlaid(key) {
		f.usedLocalOverlayMetadata.Store(true)
	}
	tracker := &configDepTrackingFS{FS: underlyingFS}
	tracker.record(key)
	collector := &configDepCollector{inner: c, tracker: tracker}
	candidate := tsoptions.ParseExtendedConfig(fileName, path, resolutionStack, tracker, collector)
	for _, dep := range tracker.deps {
		if f.isOverlaid(dep) {
			f.usedLocalOverlayMetadata.Store(true)
			break
		}
	}
	wrapped := &cachedExtendedConfigEntry{entry: candidate, deps: tracker.deps}
	actual, _ := localGen.entries.LoadOrStore(key, wrapped)
	return mustCachedExtendedConfigEntry(actual)
}

func mustCachedExtendedConfigEntry(value any) *cachedExtendedConfigEntry {
	entry, ok := value.(*cachedExtendedConfigEntry)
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
//
// The shared state owns its original reader. A child may be layered over
// the parent's metadata wrapper, which would otherwise reenter the same read.
// Any metadata read that resolves to an overlay entry (directly or via symlink
// Realpath) is isolated inside the generation-local state so intermediate
// autofix rounds can never leak overlay bytes into shared metadata caches.
type programMetadataFS struct {
	usedLocalOverlayMetadata atomic.Bool
	*programSourceFS
	*programMetadataState
	baseState  *programMetadataState
	parallelFS atomic.Pointer[parallelProgramFS]
	extended   programExtendedConfigCache
	probe      *overlayProbe
}

type programMetadataState struct {
	source                   vfs.FS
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

func newProgramMetadataState(source vfs.FS) *programMetadataState {
	state := &programMetadataState{source: source}
	state.generation.Store(&programMetadataGeneration{})
	state.extendedConfigGeneration.Store(&programExtendedConfigGeneration{})
	return state
}

func newMetadataView(source *programSourceFS, base *programMetadataState, probe *overlayProbe) *programMetadataFS {
	f := &programMetadataFS{programSourceFS: source, programMetadataState: base, baseState: base, probe: probe}
	if probe != nil {
		f.programMetadataState = newProgramMetadataState(source.FS)
	}
	f.extended.metadataFS = f
	return f
}

func (f *programSourceFS) SourceSnapshotFS() vfs.FS {
	return f.FS
}

func (f *programMetadataFS) isOverlaid(fileName string) bool {
	return f.probe.hasVirtualFile(fileName)
}

func (f *programMetadataFS) registerTSConfig(fileName string) {
	f.programMetadataState.configPaths.Store(fileName, struct{}{})
	if f.baseState != f.programMetadataState && !f.isOverlaid(fileName) {
		f.baseState.configPaths.Store(fileName, struct{}{})
	}
}

func (f *programMetadataFS) shouldCache(fileName string) bool {
	if isPackageJSONPath(fileName) {
		return true
	}
	if _, registered := f.programMetadataState.configPaths.Load(fileName); registered {
		return true
	}
	if f.baseState != f.programMetadataState {
		_, registered := f.baseState.configPaths.Load(fileName)
		return registered
	}
	return false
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

	overlaid := f.isOverlaid(key)
	state := f.baseState
	if overlaid {
		f.usedLocalOverlayMetadata.Store(true)
		state = f.programMetadataState
	}
	return state.read(fileName)
}

func (f *programMetadataState) read(fileName tspath.RootedFilePath) (string, bool) {
	key := fileName.AsString()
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

func (f *programMetadataState) readAndPublish(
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

	content, ok = f.source.ReadFile(fileName)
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
	if f.probe != nil {
		f.probe.touchedPaths.Clear()
		f.baseState.generation.Store(&programMetadataGeneration{})
		f.baseState.extendedConfigGeneration.Store(&programExtendedConfigGeneration{})
	}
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
