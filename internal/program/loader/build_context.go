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
// Session.WithOverlay, and plannedProjectFallback within one transition so each
// overlaid file's base existence and each watched config's Realpath is probed
// at most once.
type overlayProbe struct {
	overlay              *utils.OverlayVFS
	checkedNewOrPkg      bool
	addsNewOrPackageJSON bool
	touchedPaths         map[string]bool
}

func newOverlayProbe(overlay *utils.OverlayVFS) overlayProbe {
	return overlayProbe{overlay: overlay}
}

func (p *overlayProbe) hasEntries() bool {
	return p != nil && p.overlay != nil && len(p.overlay.VirtualFiles) > 0
}

func (p *overlayProbe) addsNewFileOrPackageJSON() bool {
	if !p.hasEntries() {
		return false
	}
	if !p.checkedNewOrPkg {
		p.checkedNewOrPkg = true
		p.addsNewOrPackageJSON = overlayAddsNewFileOrPackageJSON(p.overlay)
	}
	return p.addsNewOrPackageJSON
}

func (p *overlayProbe) hasVirtualFile(path string) bool {
	if !p.hasEntries() || path == "" {
		return false
	}
	if hit, ok := p.touchedPaths[path]; ok {
		return hit
	}
	hit := p.overlay.HasVirtualFile(path)
	if p.touchedPaths == nil {
		p.touchedPaths = make(map[string]bool)
	}
	p.touchedPaths[path] = hit
	return hit
}

func (c *buildContext) canShareMetadataWithProbes(childProbe, parentProbe *overlayProbe) bool {
	if c == nil || c.metadataFS == nil {
		return false
	}
	if childProbe.addsNewFileOrPackageJSON() || parentProbe.addsNewFileOrPackageJSON() {
		return false
	}
	return !c.metadataFS.invalidatedByProbe(childProbe) && !c.metadataFS.invalidatedByProbe(parentProbe)
}

func newOverlayBuildContext(fs vfs.FS, overlay *utils.OverlayVFS, parent *buildContext) *buildContext {
	childProbe := newOverlayProbe(overlay)
	var parentOverlay *utils.OverlayVFS
	if parent != nil {
		parentOverlay = parent.overlay
	}
	parentProbe := newOverlayProbe(parentOverlay)
	ctx, _ := newOverlayBuildContextWithProbes(fs, overlay, parent, &childProbe, &parentProbe)
	return ctx
}

func newOverlayBuildContextWithProbes(
	fs vfs.FS,
	overlay *utils.OverlayVFS,
	parent *buildContext,
	childProbe *overlayProbe,
	parentProbe *overlayProbe,
) (*buildContext, bool) {
	var parseCache *utils.ParseCache
	if parent != nil {
		parseCache = parent.parseCache
	} else {
		parseCache = utils.NewParseCache()
	}
	context := &buildContext{
		fs:          fs,
		parseCache:  parseCache,
		overlay:     overlay,
		overlayView: parseCache.NewOverlayView(overlay),
	}
	if os.Getenv("RSLINT_DISABLE_PROGRAM_METADATA_CACHE") != "" {
		return context, false
	}

	var metadataFS *programMetadataFS
	metadataShared := false
	if parent != nil && parent.canShareMetadataWithProbes(childProbe, parentProbe) {
		metadataFS = newSharedProgramMetadataFS(fs, parent.metadataFS.state)
		metadataShared = true
	} else {
		metadataFS = newProgramMetadataFS(fs)
	}
	context.fs = metadataFS
	context.metadataFS = metadataFS
	context.extendedConfigCache = &programExtendedConfigCache{
		metadataFS: metadataFS,
	}
	return context, metadataShared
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
	generation := c.metadataFS.currentExtendedConfigGeneration()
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
	vfs.FS
	state *programMetadataState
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
	return &programMetadataFS{FS: fs, state: newProgramMetadataState()}
}

func newSharedProgramMetadataFS(fs vfs.FS, state *programMetadataState) *programMetadataFS {
	if state == nil {
		return newProgramMetadataFS(fs)
	}
	return &programMetadataFS{FS: fs, state: state}
}

func (f *programMetadataFS) SourceSnapshotFS() vfs.FS {
	return f.FS
}

func (f *programMetadataFS) invalidatedByProbe(probe *overlayProbe) bool {
	if f == nil || f.state == nil || !probe.hasEntries() {
		return false
	}
	invalidated := false
	checkMap := func(m *sync.Map) bool {
		m.Range(func(key, _ any) bool {
			if path, ok := key.(string); ok && probe.hasVirtualFile(path) {
				invalidated = true
				return false
			}
			return true
		})
		return invalidated
	}
	if checkMap(&f.state.configPaths) {
		return true
	}
	if gen := f.state.generation.Load(); gen != nil && checkMap(&gen.entries) {
		return true
	}
	if extGen := f.state.extendedConfigGeneration.Load(); extGen != nil && checkMap(&extGen.entries) {
		return true
	}
	return false
}

func (f *programMetadataFS) registerTSConfig(fileName string) {
	f.state.configPaths.Store(fileName, struct{}{})
}

func (f *programMetadataFS) shouldCache(fileName string) bool {
	if isPackageJSONPath(fileName) {
		return true
	}
	_, registered := f.state.configPaths.Load(fileName)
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

	generation := f.currentGeneration()
	candidate := &programMetadataRead{ready: make(chan struct{})}
	actual, loaded := generation.entries.LoadOrStore(key, candidate)
	if loaded {
		read := mustProgramMetadataRead(actual)
		<-read.ready
		return read.content, read.ok
	}

	return f.readAndPublish(generation, fileName, candidate)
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
	for {
		if generation := f.state.generation.Load(); generation != nil {
			return generation
		}
		generation := &programMetadataGeneration{}
		if f.state.generation.CompareAndSwap(nil, generation) {
			return generation
		}
	}
}

func (f *programMetadataFS) currentExtendedConfigGeneration() *programExtendedConfigGeneration {
	for {
		if generation := f.state.extendedConfigGeneration.Load(); generation != nil {
			return generation
		}
		generation := &programExtendedConfigGeneration{}
		if f.state.extendedConfigGeneration.CompareAndSwap(nil, generation) {
			return generation
		}
	}
}

func (f *programMetadataFS) invalidate() {
	// Publish the raw-read generation first. A concurrent config parse that
	// captures the old parsed-config generation can observe either raw
	// generation, but its result is discarded when the parsed generation is
	// replaced below. Publishing in the opposite order could let an old raw
	// read populate the new parsed generation.
	f.state.generation.Store(&programMetadataGeneration{})
	f.state.extendedConfigGeneration.Store(&programExtendedConfigGeneration{})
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
