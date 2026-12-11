package loader

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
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
	fs                  vfs.FS
	parseCache          *utils.ParseCache
	overlay             *utils.OverlayVFS
	overlayProbe        *overlayProbe
	overlayView         *utils.OverlaySnapshotView
	metadataFS          *programMetadataFS
	extendedConfigCache *programExtendedConfigCache
	parallelFSOnce      sync.Once
	parallelFS          atomic.Pointer[parallelProgramFS]
}

// newBuildContext creates a context for exactly one final VFS view.
// Callers must apply overlays and canonical-path wrappers before constructing
// the context so cached bytes can never bypass request-local file contents.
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
	for virtualPath := range overlay.VirtualFiles {
		if isPackageJSONPath(virtualPath) {
			return true
		}
		rooted, ok := tspath.TryRootedFilePathFromAbsolute(tspath.NormalizePath(virtualPath))
		if !ok || !baseFS.FileExists(rooted) {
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
	touchedPaths         sync.Map // exact path string -> bool or *overlayProbeFlight
}

type overlayProbeFlight struct {
	ready     sync.WaitGroup
	value     bool
	completed bool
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
	for {
		if cached, ok := p.touchedPaths.Load(path); ok {
			if hit, completed := cached.(bool); completed {
				return hit
			}
			flight := mustOverlayProbeFlight(cached)
			flight.ready.Wait()
			if flight.completed {
				return flight.value
			}
			// A panicking owner removes its entry and releases waiters without
			// publishing a value. Retry so one waiter can become the next owner.
			continue
		}

		candidate := &overlayProbeFlight{}
		candidate.ready.Add(1)
		actual, loaded := p.touchedPaths.LoadOrStore(path, candidate)
		if !loaded {
			return p.queryAndPublishVirtualFile(path, candidate)
		}
		if hit, completed := actual.(bool); completed {
			return hit
		}
		flight := mustOverlayProbeFlight(actual)
		flight.ready.Wait()
		if flight.completed {
			return flight.value
		}
	}
}

func (p *overlayProbe) queryAndPublishVirtualFile(path string, flight *overlayProbeFlight) bool {
	completed := false
	defer func() {
		if !completed {
			p.touchedPaths.CompareAndDelete(path, flight)
			flight.ready.Done()
		}
	}()

	hit := p.overlay.HasVirtualFile(path)
	flight.value = hit
	flight.completed = true
	p.touchedPaths.Store(path, hit)
	completed = true
	flight.ready.Done()
	return hit
}

func mustOverlayProbeFlight(value any) *overlayProbeFlight {
	flight, ok := value.(*overlayProbeFlight)
	if !ok {
		panic("overlay probe cache contains an unexpected value")
	}
	return flight
}

func newOverlayBuildContext(fs vfs.FS, overlay *utils.OverlayVFS, parent *buildContext) *buildContext {
	return newOverlayBuildContextWithProbe(fs, overlay, parent, newOverlayProbe(overlay))
}

func newOverlayBuildContextWithProbe(
	fs vfs.FS,
	overlay *utils.OverlayVFS,
	parent *buildContext,
	probe *overlayProbe,
) *buildContext {
	var parseCache *utils.ParseCache
	if parent != nil {
		parseCache = parent.parseCache
	} else {
		parseCache = utils.NewParseCache()
	}
	if probe == nil && overlay != nil {
		probe = newOverlayProbe(overlay)
	}
	context := &buildContext{
		fs:           fs,
		parseCache:   parseCache,
		overlay:      overlay,
		overlayProbe: probe,
		overlayView:  parseCache.NewOverlayView(overlay),
	}
	if os.Getenv("RSLINT_DISABLE_PROGRAM_METADATA_CACHE") != "" {
		return context
	}

	var baseFS vfs.FS
	var baseState *programMetadataState
	if parent != nil && parent.metadataFS != nil && parent.metadataFS.baseState != nil && parent.metadataFS.baseFS != nil {
		baseFS = parent.metadataFS.baseFS
		baseState = parent.metadataFS.baseState
	} else if overlay == nil {
		baseFS = fs
		baseState = newProgramMetadataState()
	} else if overlay.BaseFS() != nil {
		baseFS = overlay.BaseFS()
		baseState = newProgramMetadataState()
	}

	var metadataFS *programMetadataFS
	if overlay == nil {
		metadataFS = newBaseProgramMetadataFS(fs, baseFS, baseState)
	} else {
		metadataFS = newOverlayProgramMetadataFS(fs, baseFS, baseState, probe)
	}
	context.fs = metadataFS
	context.metadataFS = metadataFS
	context.extendedConfigCache = &programExtendedConfigCache{
		metadataFS: metadataFS,
	}
	return context
}

// FS returns the logical VFS view used by non-compiler consumers for this
// invocation/request. Compiler hosts may use a context-owned derived view that
// delegates to this one without changing its path or content semantics.
func (c *buildContext) FS() vfs.FS {
	return c.fs
}

// enableConcurrentProgramQueries switches future compiler hosts in this
// context to one shared VFS view that coalesces their same-path Realpath
// queries. It must be called only after choosing a genuinely parallel Program
// build; FS and every non-Program consumer retain the original view.
func (c *buildContext) enableConcurrentProgramQueries() {
	if c.metadataFS == nil {
		return
	}
	c.parallelFSOnce.Do(func() {
		c.parallelFS.Store(newParallelProgramFS(c.fs))
	})
}

func (c *buildContext) compilerFS() vfs.FS {
	if fs := c.parallelFS.Load(); fs != nil {
		return fs
	}
	return c.fs
}

// newCompilerHostWithCache returns a host wired to every cache owned by the context.
// Project-reference configs are registered before ts-go reads them; extended
// configs are registered by programExtendedConfigCache.
func (c *buildContext) newCompilerHostWithCache(cwd string) compiler.CompilerHost {
	host := c.newCompilerHost(cwd)
	if c.overlayView != nil {
		return utils.WithOverlayParseCache(host, c.overlayView, true)
	}
	return utils.WithParseCache(host, c.parseCache)
}

// newTransientCompilerHost shares source snapshots with Program construction
// without publishing its bound ASTs into the project-owned parse cache.
func (c *buildContext) newTransientCompilerHost(cwd string) compiler.CompilerHost {
	host := c.newCompilerHost(cwd)
	if c.overlayView != nil {
		return utils.WithOverlayParseCache(host, c.overlayView, false)
	}
	return utils.WithSourceSnapshots(host, c.parseCache)
}

func (c *buildContext) readSnapshotFile(path string) (string, bool) {
	if c.overlayView != nil {
		return c.overlayView.ReadSourceText(c.compilerFS(), path)
	}
	return c.parseCache.ReadSourceText(c.compilerFS(), path)
}

func (c *buildContext) newCompilerHost(cwd string) compiler.CompilerHost {
	host := compiler.NewCompilerHost(c.compilerFS(), bundled.LibPath(), c.extendedConfigCacheInterface(), nil, nil)
	host = utils.WithCurrentDirectory(host, cwd)
	if c.metadataFS != nil {
		host = &programBuildCompilerHost{
			CompilerHost: host,
			context:      c,
		}
	}
	return host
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
	if c.extendedConfigCache != nil {
		extCache = &configDepCollector{
			inner:   c.extendedConfigCache,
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

// invalidateSourceSnapshots begins a fresh source generation before Programs
// are rebuilt after a fix write. Metadata generations are independent because
// CLI fixes never target package.json or tsconfig files.
func (c *buildContext) invalidateSourceSnapshots() {
	c.parseCache.InvalidateSourceSnapshots()
	if c.overlayView != nil {
		c.overlayView.Invalidate()
	}
}

func (c *buildContext) registerTSConfig(fileName string) {
	if c.metadataFS != nil {
		c.metadataFS.registerTSConfig(fileName)
	}
}

// extendedConfigCacheInterface avoids converting a nil concrete pointer into a
// non-nil interface when the diagnostic escape hatch disables metadata caches.
func (c *buildContext) extendedConfigCacheInterface() tsoptions.ExtendedConfigCache {
	if c.extendedConfigCache == nil {
		return nil
	}
	return c.extendedConfigCache
}

// programBuildCompilerHost only adds project-reference registration to the
// upstream compiler host. All other CompilerHost behavior remains delegated.
type programBuildCompilerHost struct {
	compiler.CompilerHost
	context *buildContext
}

func (h *programBuildCompilerHost) GetCurrentDirectory() tspath.RootedDirectoryPath {
	return utils.HostCurrentDirectory(h.CompilerHost)
}

func (h *programBuildCompilerHost) GetResolvedProjectReference(fileName tspath.RootedFilePath, path tspath.PathKey) *tsoptions.ParsedCommandLine {
	h.context.registerTSConfig(fileName.AsString())
	commandLine, _ := tsoptions.GetParsedCommandLineOfConfigFilePath(
		fileName,
		path,
		nil,
		nil,
		tsoptions.NewDefaultParseConfigHost(h.FS()),
		h.context.extendedConfigCacheInterface(),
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
		generation := f.state.currentExtendedConfigGeneration()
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
	localGen := f.state.currentExtendedConfigGeneration()
	if cached, ok := localGen.entries.Load(key); ok {
		return mustCachedExtendedConfigEntry(cached)
	}
	if f.baseState != nil && !f.probe.addsNewFileOrPackageJSON() && !f.isOverlaid(key) {
		if baseGen := f.baseState.currentExtendedConfigGeneration(); baseGen != nil {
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
// Common baseState entries are populated strictly from the non-overlay baseFS.
// Any metadata read that resolves to an overlay entry (directly or via symlink
// Realpath) is isolated inside the generation-local state so intermediate
// autofix rounds can never leak overlay bytes into shared metadata caches.
type programMetadataFS struct {
	vfs.FS
	baseFS                   vfs.FS
	baseState                *programMetadataState
	state                    *programMetadataState
	probe                    *overlayProbe
	usedLocalOverlayMetadata atomic.Bool
}

type programMetadataState struct {
	configPaths              sync.Map // exact fileName -> struct{}
	generation               atomic.Pointer[programMetadataGeneration]
	extendedConfigGeneration atomic.Pointer[programExtendedConfigGeneration]
}

type programMetadataGeneration struct {
	entries sync.Map // exact fileName -> *programMetadataRead
}

type programMetadataRead struct {
	ready   chan struct{}
	content string
	ok      bool
}

var _ vfs.FS = (*programMetadataFS)(nil)

func newProgramMetadataState() *programMetadataState {
	state := &programMetadataState{}
	state.generation.Store(&programMetadataGeneration{})
	state.extendedConfigGeneration.Store(&programExtendedConfigGeneration{})
	return state
}

func newProgramMetadataFS(fs vfs.FS) *programMetadataFS {
	return newBaseProgramMetadataFS(fs, fs, nil)
}

func newBaseProgramMetadataFS(fs vfs.FS, baseFS vfs.FS, baseState *programMetadataState) *programMetadataFS {
	if baseState == nil {
		baseState = newProgramMetadataState()
	}
	if baseFS == nil {
		baseFS = fs
	}
	return &programMetadataFS{
		FS:        fs,
		baseFS:    baseFS,
		baseState: baseState,
		state:     baseState,
	}
}

func newOverlayProgramMetadataFS(
	fs vfs.FS,
	baseFS vfs.FS,
	baseState *programMetadataState,
	probe *overlayProbe,
) *programMetadataFS {
	return &programMetadataFS{
		FS:        fs,
		baseFS:    baseFS,
		baseState: baseState,
		state:     newProgramMetadataState(),
		probe:     probe,
	}
}

func (f *programMetadataFS) SourceSnapshotFS() vfs.FS {
	return f.FS
}

func (f *programMetadataFS) isOverlaid(fileName string) bool {
	return f.probe.hasVirtualFile(fileName)
}

func (f *programMetadataFS) registerTSConfig(fileName string) {
	f.state.configPaths.Store(fileName, struct{}{})
	if f.baseState != nil && f.baseState != f.state && !f.isOverlaid(fileName) {
		f.baseState.configPaths.Store(fileName, struct{}{})
	}
}

func (f *programMetadataFS) shouldCache(fileName string) bool {
	if isPackageJSONPath(fileName) {
		return true
	}
	if _, registered := f.state.configPaths.Load(fileName); registered {
		return true
	}
	if f.baseState != nil && f.baseState != f.state {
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

	if f.isOverlaid(key) || f.baseState == nil || f.baseFS == nil {
		if f.probe.hasEntries() {
			f.usedLocalOverlayMetadata.Store(true)
		}
		return readAndCacheProgramMetadata(f.state.currentGeneration(), f.FS, fileName)
	}

	return readAndCacheProgramMetadata(f.baseState.currentGeneration(), f.baseFS, fileName)
}

func readAndCacheProgramMetadata(
	generation *programMetadataGeneration,
	sourceFS vfs.FS,
	fileName tspath.RootedFilePath,
) (string, bool) {
	key := fileName.AsString()
	candidate := &programMetadataRead{ready: make(chan struct{})}
	actual, loaded := generation.entries.LoadOrStore(key, candidate)
	if loaded {
		read := mustProgramMetadataRead(actual)
		<-read.ready
		return read.content, read.ok
	}

	return readAndPublishFromFS(generation, sourceFS, fileName, candidate)
}

func readAndPublishFromFS(
	generation *programMetadataGeneration,
	sourceFS vfs.FS,
	fileName tspath.RootedFilePath,
	read *programMetadataRead,
) (string, bool) {
	key := fileName.AsString()
	completed := false
	defer func() {
		if !completed {
			// A panicking underlying VFS must not strand concurrent waiters.
			generation.entries.CompareAndDelete(key, read)
			close(read.ready)
		}
	}()

	content, ok := sourceFS.ReadFile(fileName)
	read.content = content
	read.ok = ok
	if !ok {
		// Failures are observations, not snapshots. A later call may recover
		// after an overlay or transient filesystem condition changes.
		generation.entries.CompareAndDelete(key, read)
	}
	close(read.ready)
	completed = true
	return content, ok
}

func (f *programMetadataFS) currentGeneration() *programMetadataGeneration {
	return f.state.currentGeneration()
}

func (f *programMetadataFS) readAndPublish(
	generation *programMetadataGeneration,
	fileName tspath.RootedFilePath,
	read *programMetadataRead,
) (string, bool) {
	return readAndPublishFromFS(generation, f.FS, fileName, read)
}

// ReadSourceBOM forwards to the wrapped VFS. Embedding vfs.FS promotes only
// that interface's methods, so this layer has to pass [BOMSource] through by
// hand or every overlay identity below it becomes invisible.
func (f *programMetadataFS) ReadSourceBOM(path string) (bool, error) {
	return utils.ReadSourceBOM(f.FS, path)
}

func mustProgramMetadataRead(value any) *programMetadataRead {
	read, ok := value.(*programMetadataRead)
	if !ok {
		panic("program metadata cache contains an unexpected value")
	}
	return read
}

func (s *programMetadataState) currentGeneration() *programMetadataGeneration {
	for {
		if generation := s.generation.Load(); generation != nil {
			return generation
		}
		generation := &programMetadataGeneration{}
		if s.generation.CompareAndSwap(nil, generation) {
			return generation
		}
	}
}

func (s *programMetadataState) currentExtendedConfigGeneration() *programExtendedConfigGeneration {
	for {
		if generation := s.extendedConfigGeneration.Load(); generation != nil {
			return generation
		}
		generation := &programExtendedConfigGeneration{}
		if s.extendedConfigGeneration.CompareAndSwap(nil, generation) {
			return generation
		}
	}
}

func (s *programMetadataState) resetGenerations() {
	// Publish the raw-read generation first. A concurrent config parse that
	// captures the old parsed-config generation can observe either raw
	// generation, but its result is discarded when the parsed generation is
	// replaced below. Publishing in the opposite order could let an old raw
	// read populate the new parsed generation.
	s.generation.Store(&programMetadataGeneration{})
	s.extendedConfigGeneration.Store(&programExtendedConfigGeneration{})
}

func (f *programMetadataFS) invalidate() {
	f.state.resetGenerations()
	if f.baseState != nil && f.baseState != f.state {
		f.baseState.resetGenerations()
	}
}

// Writes are not used by the current CLI/API Program pipeline, but delegating
// them without invalidation would make this VFS abstraction unsafe for future
// callers. Swap generations both before and after the mutation: an in-flight
// old read may complete, while every read begun after the write returns does
// so against a fresh generation.
func (f *programMetadataFS) WriteFile(path tspath.RootedFilePath, data string) error {
	f.invalidate()
	defer f.invalidate()
	return f.FS.WriteFile(path, data)
}

func (f *programMetadataFS) AppendFile(path tspath.RootedFilePath, data string) error {
	f.invalidate()
	defer f.invalidate()
	return f.FS.AppendFile(path, data)
}

func (f *programMetadataFS) Remove(path tspath.RootedPath) error {
	f.invalidate()
	defer f.invalidate()
	return f.FS.Remove(path)
}
