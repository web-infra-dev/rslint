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
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs/extendedconfig"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs/programresolver"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs/projectfs"
	"github.com/web-infra-dev/rslint/internal/utils/singleflight"
	"github.com/web-infra-dev/rslint/internal/utils/sourcebom"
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
	parseCache       *projectfs.ParseCache
	sharedParseCache *projectfs.ParseCache
	current          atomic.Pointer[sourceGeneration]
	request          *requestSources
}

// Sessions sharing disk snapshots also share invalidation. Source reads and
// compiler hosts retain the generation they acquired before a rotation.
type requestSources struct {
	mu               sync.Mutex
	epoch            atomic.Uint64
	root             *atomic.Pointer[sourceGeneration]
	writeStarts      atomic.Uint64
	writeCompletions atomic.Uint64
}

type sourceGeneration struct {
	*programSourceFS
	input               vfs.FS
	baseSources         *projectfs.ParseCache
	sources             *projectfs.ParseCache
	readMu              sync.Mutex
	read                atomic.Pointer[func(string) (string, bool)]
	probe               *overlayProbe
	epoch               uint64
	overlayManifestOnce sync.Once
	overlayHasManifest  bool
}

func newBuildContext(fs vfs.FS) *buildContext {
	return newOverlayBuildContext(fs, nil, nil)
}

func overlayAddsNewFileOrPackageJSON(overlay *hostfs.OverlayVFS) bool {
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

// FileExists can succeed even when a glob cannot see that exact entry.
// Only listings read by this plan can affect project membership. Walking
// unrelated ancestor directories also makes cost depend on their size.
func (inputs configInputs) hasNewEntries(overlay *hostfs.OverlayVFS) bool {
	if len(inputs.directories) == 0 {
		return false
	}
	// A frozen file can still resolve after a directory replaces its
	// original name on disk. Globs distinguish the two kinds of entries.
	type entry struct {
		name      string
		directory bool
	}
	additions := make(map[string]*collections.Set[entry])
	for file := range overlay.VirtualFiles {
		path := hostfs.ExactPathID(file)
		for directory := false; ; directory = true {
			parent := tspath.GetDirectoryPath(path)
			if path == parent {
				break
			}
			dir, watched := inputs.directories[parent]
			if !watched {
				path = parent
				continue
			}
			names := additions[dir]
			if names == nil {
				names = &collections.Set[entry]{}
				additions[dir] = names
			}
			if !names.AddIfAbsent(entry{tspath.GetBaseFileName(path), directory}) {
				break
			}
			path = parent
		}
	}
	// Scan each directory at most once, even for a batch of sibling edits.
	for dir, names := range additions {
		entries := hostfs.VFSGetAccessibleEntries(overlay.BaseFS(), dir)
		for _, name := range entries.Files {
			names.Delete(entry{name, false})
		}
		for _, name := range entries.Directories {
			names.Delete(entry{name, true})
		}
		if names.Len() > 0 {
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
	overlay              *hostfs.OverlayVFS
	newOrPkgMu           sync.Mutex
	checkedNewOrPkg      bool
	addsNewOrPackageJSON bool
	touchedPaths         sync.Map // exact path string -> bool or pending path query
}

func newOverlayProbe(overlay *hostfs.OverlayVFS) *overlayProbe {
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
	return singleflight.Query(&p.touchedPaths, path, strings.Clone, p.overlay.HasVirtualFile)
}

func (p *overlayProbe) reset() {
	if p == nil {
		return
	}
	p.newOrPkgMu.Lock()
	p.checkedNewOrPkg = false
	p.addsNewOrPackageJSON = false
	p.newOrPkgMu.Unlock()
	p.touchedPaths.Clear()
}

func (g *sourceGeneration) baseFS() vfs.FS {
	if g.probe != nil {
		return g.probe.overlay.BaseFS()
	}
	return g.FS
}

func newReadThroughBuildContext(fs vfs.FS, sharedParseCache *projectfs.ParseCache) *buildContext {
	c := newBuildContext(fs)
	c.sharedParseCache = sharedParseCache
	return c
}

func newOverlayBuildContext(fs vfs.FS, overlay *hostfs.OverlayVFS, parent *buildContext) *buildContext {
	c := &buildContext{}
	var previous *sourceGeneration
	if parent == nil {
		c.parseCache = projectfs.NewParseCache()
		c.request = &requestSources{root: &c.current}
	} else {
		c.parseCache = parent.parseCache
		c.sharedParseCache = parent.sharedParseCache
		c.request = parent.request
		previous = parent.current.Load()
	}
	c.current.Store(c.newGeneration(fs, os.Getenv("RSLINT_DISABLE_PROGRAM_METADATA_CACHE") == "", overlay, previous))
	return c
}

func (c *buildContext) newGeneration(fs vfs.FS, cacheMetadata bool, overlay *hostfs.OverlayVFS, parent *sourceGeneration) *sourceGeneration {
	// Capture both lookup and read semantics before constructing any cache.
	// Keep the caller's map for the next generation only. Transparent wrappers
	// own their immutable view and any read observers attached to it.
	input := fs
	if overlay != nil && fs == overlay {
		overlay = overlay.Snapshot()
		fs = overlay
	}
	g := &sourceGeneration{
		input: input,
		programSourceFS: &programSourceFS{
			FS:      fs,
			current: &c.current,
			request: c.request,
		},
		probe: newOverlayProbe(overlay),
	}
	if parent == nil {
		g.baseSources = projectfs.NewParseCache()
	} else {
		g.root = c.request.root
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
	return g
}

func (g *sourceGeneration) snapshotReader() func(string) (string, bool) {
	if reader := g.read.Load(); reader != nil {
		return *reader
	}
	g.readMu.Lock()
	defer g.readMu.Unlock()
	if reader := g.read.Load(); reader != nil {
		return *reader
	}
	reader := g.sources.SnapshotReader(g.fs())
	g.read.Store(&reader)
	return reader
}

// releaseSourceSnapshots drops all raw source-text snapshots pinned by this
// generation's ParseCache and cached SnapshotReader without rotating
// programMetadataFS, parallelFS, or the Session's generation epoch.
func (g *sourceGeneration) releaseSourceSnapshots() {
	g.retainOnlySourceSnapshots(nil)
}

// retainOnlySourceSnapshots drops all raw source-text snapshots pinned by this
// generation except paths in keep, returning the subset of paths that were
// actually retained. It does not rotate programMetadataFS, parallelFS, or the
// Session's generation epoch.
func (g *sourceGeneration) retainOnlySourceSnapshots(keep map[string]struct{}) map[string]struct{} {
	if g == nil {
		return nil
	}
	g.readMu.Lock()
	defer g.readMu.Unlock()
	g.read.Store(nil)
	retained := g.sources.RetainOnlySourceSnapshots(keep)
	if g.root == nil && g.baseSources != nil && g.baseSources != g.sources {
		g.baseSources.InvalidateSourceSnapshots()
	}
	return retained
}

// deleteSourceSnapshot removes a single exact-path snapshot from this
// generation's ParseCache in O(1) without allocating a new snapshot
// generation or rotating programMetadataFS / parallelFS.
func (g *sourceGeneration) deleteSourceSnapshot(path string) {
	if g == nil {
		return
	}
	g.sources.DeleteSourceSnapshot(path)
}

func (g *sourceGeneration) fs() vfs.FS {
	if g.metadata != nil {
		return g.metadata
	}
	// Managed disk views still need cross-generation write notifications
	// when the compiler metadata cache is disabled.
	if _, managed := g.FS.(hostfs.SourceView); managed {
		return g.programSourceFS
	}
	return g.FS
}

// hasCaseInsensitiveOverlayManifest memoizes whether this immutable generation
// wraps any *hostfs.OverlayVFS containing a virtual package.json on a
// case-insensitive filesystem, caching both true and false results once per
// generation.
func (g *sourceGeneration) hasCaseInsensitiveOverlayManifest(cs tspath.CaseSensitivity) bool {
	if g == nil || cs.IsCaseSensitive() {
		return false
	}
	g.overlayManifestOnce.Do(func() {
		g.overlayHasManifest = hasCaseInsensitiveOverlayManifest(g.fs(), cs)
	})
	return g.overlayHasManifest
}

// tracksWrites reports whether writes through Session.FS() pass through
// programSourceFS so shared batch resolvers observe write invalidations and
// evict on overlapping writes.
func (g *sourceGeneration) tracksWrites() bool {
	if g.metadata != nil {
		return true
	}
	_, managed := g.FS.(hostfs.SourceView)
	return managed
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
	return projectfs.WithReadThroughCompilerCaches(host, c.sharedParseCache, c.parseCache, sources)
}

func (c *buildContext) compilerHost(cwd string) (compiler.CompilerHost, *projectfs.ParseCache) {
	g := c.current.Load()
	return c.compilerHostForGeneration(g, cwd), g.sources
}

func (c *buildContext) compilerHostForGeneration(g *sourceGeneration, cwd string) compiler.CompilerHost {
	view := g.metadata
	if view == nil {
		host := compiler.NewCompilerHost(g.fs(), bundled.LibPath(), nil, nil, nil)
		return hostfs.WithCurrentDirectory(host, cwd)
	}
	host := compiler.NewCompilerHost(g.compilerFS(), bundled.LibPath(), &view.extended, nil, nil)
	return &programBuildCompilerHost{CompilerHost: hostfs.WithCurrentDirectory(host, cwd), view: view}
}

type batchResolverVersion struct {
	epoch            uint64
	writeStarts      uint64
	writeCompletions uint64
	writeEpoch       uint64
	metaEpoch        uint64
	baseMetaEpoch    uint64
}

func (v batchResolverVersion) writeInFlight() bool {
	return v.writeStarts != v.writeCompletions
}

func (v batchResolverVersion) olderThan(other batchResolverVersion) bool {
	if v.epoch != other.epoch {
		return v.epoch < other.epoch
	}
	return v.writeStarts < other.writeStarts ||
		v.writeCompletions < other.writeCompletions ||
		v.writeEpoch < other.writeEpoch ||
		v.metaEpoch < other.metaEpoch ||
		v.baseMetaEpoch < other.baseMetaEpoch
}

func (v batchResolverVersion) mergeMax(other batchResolverVersion) batchResolverVersion {
	if other.epoch > v.epoch {
		return other
	}
	if other.epoch < v.epoch {
		return v
	}
	return batchResolverVersion{
		epoch:            v.epoch,
		writeStarts:      max(v.writeStarts, other.writeStarts),
		writeCompletions: max(v.writeCompletions, other.writeCompletions),
		writeEpoch:       max(v.writeEpoch, other.writeEpoch),
		metaEpoch:        max(v.metaEpoch, other.metaEpoch),
		baseMetaEpoch:    max(v.baseMetaEpoch, other.baseMetaEpoch),
	}
}

func (g *sourceGeneration) resolverVersion() batchResolverVersion {
	var writeCompletions uint64
	if g.request != nil {
		// Read writeCompletions before epoch counters and writeStarts so
		// writeCompletions == writeStarts == N guarantees all N writes have
		// finished afterWrite(false) and write N+1 has not entered
		// beginWrite() yet.
		writeCompletions = g.request.writeCompletions.Load()
	}
	v := batchResolverVersion{
		epoch:            g.epoch,
		writeCompletions: writeCompletions,
		writeEpoch:       g.writeInvalidations.Load(),
	}
	if g.metadata != nil {
		v.metaEpoch = g.metadata.metadataInvalidations.Load()
		if g.metadata.baseState != nil {
			v.baseMetaEpoch = g.metadata.baseState.metadataInvalidations.Load()
		}
	}
	if g.request != nil {
		v.writeStarts = g.request.writeStarts.Load()
	}
	return v
}

// createProjectProgram creates a tsconfig-backed Program and preserves the
// lenient syntactic-error behavior used by the CLI and API.
func (c *buildContext) createProjectProgram(singleThreaded bool, cwd string, tsconfigPath string) (*compiler.Program, error) {
	config, err := c.parseConfig(cwd, tsconfigPath)
	if err != nil {
		return nil, err
	}
	return projectfs.CreateProgramFromParsedConfigLenientWithFactories(
		singleThreaded,
		config,
		c.newCompilerHostWithCache(cwd),
		false,
		compiler.ProgramFactories{
			CreateModuleResolver: programresolver.NewProgramModuleResolver,
		},
	)
}

// parseConfig reads metadata without binding the source cache to a filesystem.
// Program construction chooses its serial or parallel view before doing that.
func (c *buildContext) parseConfig(cwd string, tsconfigPath string) (*tsoptions.ParsedCommandLine, error) {
	return c.parsePlanConfig(cwd, tsconfigPath, nil)
}

func (c *buildContext) rawLookupFS() vfs.FS {
	g := c.current.Load()
	if g.metadata != nil {
		return g.metadata.FS
	}
	return g.fs()
}

func (c *buildContext) hasMetadataInputs() bool {
	if view := c.current.Load().metadata; view != nil {
		return view.inputs != nil
	}
	return false
}

// speculativeParseRecord captures config-dependency and compiler-input
// observations made during a speculative config parse so an unreached config
// never pollutes plan.configDeps or programMetadataFS.inputs. Observations are
// merged only if sequential discovery actually consumes the pre-parsed config.
type speculativeParseRecord struct {
	deps           *configDependencies
	inputsUnstable bool
	metadataReads  []string
}

type speculativeConfigFS struct {
	*configDepTrackingFS
	metadataFS *programMetadataFS
	record     *speculativeParseRecord
}

func (f *speculativeConfigFS) ReadFile(path tspath.RootedFilePath) (string, bool) {
	key := path.AsString()
	f.record.deps.record(key)
	var (
		text     string
		ok       bool
		cached   bool
		overlaid bool
	)
	if f.metadataFS != nil {
		text, ok, cached, overlaid = f.metadataFS.readMetadata(path)
		if cached && f.metadataFS.inputs != nil {
			if !ok || overlaid {
				f.record.inputsUnstable = true
			} else {
				f.record.metadataReads = append(f.record.metadataReads, key)
			}
		}
	} else {
		text, ok = f.FS.ReadFile(path)
	}
	if !ok {
		f.record.deps.readFailed.Store(true)
	}
	return text, ok
}

func (c *buildContext) parseSpeculativePlanConfig(cwd, tsconfigPath string) (*tsoptions.ParsedCommandLine, *speculativeParseRecord, error) {
	resolvedConfigPath := tspath.ResolvePath(cwd, tsconfigPath)
	rootedConfigPath, ok := tspath.TryRootedFilePathFromAbsolute(resolvedConfigPath)
	g := c.current.Load()
	record := &speculativeParseRecord{
		deps: &configDependencies{},
	}
	baseFS := g.compilerFS()
	lookup := baseFS
	if g.metadata != nil {
		lookup = g.metadata.FS
	}
	fs := &speculativeConfigFS{
		configDepTrackingFS: &configDepTrackingFS{
			FS:                 baseFS,
			lookup:             lookup,
			configDependencies: record.deps,
		},
		metadataFS: g.metadata,
		record:     record,
	}
	if !ok || !fs.FileExists(rootedConfigPath) {
		return nil, record, fmt.Errorf("couldn't read tsconfig at %v", resolvedConfigPath)
	}
	c.registerTSConfig(resolvedConfigPath)

	config, _ := tsoptions.GetParsedCommandLineOfConfigFile(
		rootedConfigPath,
		&core.CompilerOptions{},
		nil,
		tsoptions.NewDefaultParseConfigHost(fs),
		c.extendedConfigCacheInterface(),
	)
	return config, record, nil
}

func (c *buildContext) commitSpeculativeParse(record *speculativeParseRecord, deps *configDependencies) {
	if record == nil {
		return
	}
	deps.merge(record.deps)
	if view := c.current.Load().metadata; view != nil && view.inputs != nil {
		if record.inputsUnstable {
			view.inputs.unstable.Store(true)
		}
		for _, key := range record.metadataReads {
			view.inputs.metadata.Add(key)
		}
	}
}

func (c *buildContext) parsePlanConfig(cwd, tsconfigPath string, deps *configDependencies) (*tsoptions.ParsedCommandLine, error) {
	resolvedConfigPath := tspath.ResolvePath(cwd, tsconfigPath)
	rootedConfigPath, ok := tspath.TryRootedFilePathFromAbsolute(resolvedConfigPath)
	fs := c.configFS(deps)
	if !ok || !fs.FileExists(rootedConfigPath) {
		return nil, fmt.Errorf("couldn't read tsconfig at %v", resolvedConfigPath)
	}
	c.registerTSConfig(resolvedConfigPath)

	config, _ := tsoptions.GetParsedCommandLineOfConfigFile(
		rootedConfigPath,
		&core.CompilerOptions{},
		nil,
		tsoptions.NewDefaultParseConfigHost(fs),
		c.extendedConfigCacheInterface(),
	)
	return config, nil
}

type unboundSnapshotMode uint8

const (
	unboundSnapshotsNone unboundSnapshotMode = iota
	unboundSnapshotsReadWrite
	unboundSnapshotsReadOnly
)

// createCompatibilityProgramWithSnapshots creates a source-only compiler Program
// using the same source/metadata view as configured projects. The loader adapts
// it to the same rslint Program facade before returning a result.
func (c *buildContext) createCompatibilityProgramWithSnapshots(
	singleThreaded bool,
	cwd string,
	compilerOptions *core.CompilerOptions,
	rootFileNames []string,
	snapshotMode unboundSnapshotMode,
) (*compiler.Program, error) {
	host, sources := c.compilerHost(cwd)
	switch snapshotMode {
	case unboundSnapshotsReadWrite:
		host = projectfs.WithReadThroughCompilerCaches(host, c.sharedParseCache, c.parseCache, sources)
	case unboundSnapshotsReadOnly:
		host = projectfs.WithReadOnlyReadThroughCompilerCaches(host, c.sharedParseCache, c.parseCache, sources)
	default:
		host = projectfs.WithReadThroughASTCache(host, c.sharedParseCache, c.parseCache)
	}
	return projectfs.CreateProgramFromOptionsLenientWithFactories(
		singleThreaded,
		compilerOptions,
		rootFileNames,
		host,
		compiler.ProgramFactories{
			CreateModuleResolver: programresolver.NewProgramModuleResolver,
		},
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
func (c *buildContext) nextGeneration(previous *sourceGeneration) *sourceGeneration {
	fs := hostfs.NextSourceFS(previous.input)
	var overlay *hostfs.OverlayVFS
	if previous.probe != nil {
		overlay, _ = hostfs.SourceSnapshotIdentity(fs).(*hostfs.OverlayVFS)
	}
	next := c.newGeneration(fs, previous.metadata != nil, overlay, nil)
	next.root = previous.root
	next.epoch = c.request.epoch.Load()
	if previous.metadata != nil && previous.metadata.parallelFS.Load() != nil {
		next.metadata.enableParallel()
	}
	return next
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
	return hostfs.HostCurrentDirectory(h.CompilerHost)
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

type programExtendedConfigGeneration = sync.Map

type configDepTrackingFS struct {
	vfs.FS
	lookup vfs.FS
	*configDependencies
}

var (
	_ hostfs.AccessibleDirectoryEntriesFS = (*configDepTrackingFS)(nil)
	_ hostfs.OverlayProbeFS               = (*configDepTrackingFS)(nil)
	_ hostfs.OverlayProbeFS               = (*speculativeConfigFS)(nil)
)

func (d *configDepTrackingFS) ProbeOverlay(probe hostfs.OverlayProbe) bool {
	return d != nil && (probe.Has(d.FS) || probe.Has(d.lookup))
}

type configInputs struct {
	missingFiles collections.Set[tspath.RootedFilePath]
	missingDirs  collections.Set[tspath.RootedDirectoryPath]
	paths        []string
	directories  map[string]string // exact path identity -> spelling used for VFS queries
}

func (inputs configInputs) invalidatedByProbe(probe *overlayProbe) bool {
	if probe == nil {
		return false
	}
	for dir := range inputs.missingDirs.Keys() {
		if probe.overlay.DirectoryExists(dir) {
			return true
		}
	}
	for path := range inputs.missingFiles.Keys() {
		if probe.overlay.FileExists(path) {
			return true
		}
	}
	if !probe.hasEntries() {
		return false
	}
	if probe.addsNewFileOrPackageJSON() {
		return true
	}
	for _, path := range inputs.paths {
		if probe.hasVirtualFile(path) {
			return true
		}
	}
	return inputs.hasNewEntries(probe.overlay)
}

type configDependencies struct {
	readFailed atomic.Bool
	mu         sync.Mutex
	seen       map[string]struct{}
	extended   programExtendedConfigGeneration
	configInputs
}

// Discovery, config parsing and direct-root ranking all contribute to the
// same ownership decision. Only reusable plans need to record those reads.
func (c *buildContext) configFS(deps *configDependencies) vfs.FS {
	fs := c.compilerFS()
	if deps == nil {
		return fs
	}
	// Existence probes belong to the plan. Avoid registering them again
	// as compiler lookups. Reads still share the metadata snapshot.
	lookup := fs
	if view := c.current.Load().metadata; view != nil {
		lookup = view.FS
	}
	return &configDepTrackingFS{FS: fs, lookup: lookup, configDependencies: deps}
}

func (d *configDependencies) recordDirectory(path string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.directories == nil {
		d.directories = make(map[string]string)
	}
	d.directories[hostfs.ExactPathID(path)] = path
}

func (d *configDepTrackingFS) GetAccessibleEntries(path tspath.RootedDirectoryPath) vfs.Entries {
	d.recordDirectory(path.AsString())
	return d.FS.GetAccessibleEntries(path)
}

func (d *configDepTrackingFS) GetAccessibleEntriesWithCompleteness(path tspath.RootedDirectoryPath) hostfs.AccessibleDirectoryEntries {
	d.recordDirectory(path.AsString())
	return hostfs.GetAccessibleEntriesWithCompleteness(d.FS, path)
}

func (d *configDependencies) record(paths ...string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, path := range paths {
		if path == "" {
			continue
		}
		if _, exists := d.seen[path]; !exists {
			if d.seen == nil {
				d.seen = make(map[string]struct{}, len(paths))
			}
			d.seen[path] = struct{}{}
			d.paths = append(d.paths, path)
		}
	}
}

// An overlay can satisfy a missing spelling through Realpath even when
// its direct key already exists. Misses are inputs to discovery and extends.
func (d *configDepTrackingFS) ReadFile(path tspath.RootedFilePath) (string, bool) {
	d.record(path.AsString())
	text, ok := d.FS.ReadFile(path)
	if !ok {
		d.readFailed.Store(true)
	}
	return text, ok
}

func (d *configDepTrackingFS) FileExists(path tspath.RootedFilePath) bool {
	exists := d.lookup.FileExists(path)
	if exists {
		d.record(path.AsString())
	} else {
		d.mu.Lock()
		d.missingFiles.Add(path)
		d.mu.Unlock()
	}
	return exists
}

// A missing parent directory stops package resolution before any file
// probes. Its absence is therefore an independent input to extends.
func (d *configDepTrackingFS) DirectoryExists(path tspath.RootedDirectoryPath) bool {
	exists := d.lookup.DirectoryExists(path)
	if !exists {
		d.mu.Lock()
		d.missingDirs.Add(path)
		d.mu.Unlock()
	}
	return exists
}

type extendedConfigTrackingFS interface {
	extendedConfigEntries() *programExtendedConfigGeneration
}

func (d *configDepTrackingFS) extendedConfigEntries() *programExtendedConfigGeneration {
	return &d.extended
}

func (d *configDependencies) merge(other *configDependencies) {
	if d == nil || other == nil {
		return
	}
	if other.readFailed.Load() {
		d.readFailed.Store(true)
	}
	other.mu.Lock()
	defer other.mu.Unlock()
	d.mu.Lock()
	defer d.mu.Unlock()
	for path := range other.missingFiles.Keys() {
		d.missingFiles.Add(path)
	}
	for dir := range other.missingDirs.Keys() {
		d.missingDirs.Add(dir)
	}
	for _, path := range other.paths {
		if _, exists := d.seen[path]; !exists {
			if d.seen == nil {
				d.seen = make(map[string]struct{}, len(other.paths))
			}
			d.seen[path] = struct{}{}
			d.paths = append(d.paths, path)
		}
	}
	if len(other.directories) > 0 {
		if d.directories == nil {
			d.directories = make(map[string]string, len(other.directories))
		}
		for id, dir := range other.directories {
			if _, exists := d.directories[id]; !exists {
				d.directories[id] = dir
			}
		}
	}
	other.extended.Range(func(key, entry any) bool {
		d.extended.LoadOrStore(key, entry)
		return true
	})
}

var _ tsoptions.ExtendedConfigCache = (*programExtendedConfigCache)(nil)

func (c *programExtendedConfigCache) GetExtendedConfig(
	fileName tspath.RootedFilePath,
	path tspath.PathKey,
	resolutionStack []tspath.PathKey,
	fs vfs.FS,
) *tsoptions.ExtendedConfigCacheEntry {
	// A plan tracks all reads through the same filesystem, including recursive
	// extends. Share parsed entries only within that plan so a cache hit never
	// hides dependencies from another plan. The base still shares file bytes.
	entries := c.metadataFS.extendedConfigGeneration.Load()
	if tracker, ok := fs.(extendedConfigTrackingFS); ok {
		entries = tracker.extendedConfigEntries()
	}
	c.metadataFS.registerTSConfig(fileName.AsString())
	return extendedconfig.GetExtendedConfig(entries, fileName, path, resolutionStack, fs, c)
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
	*programSourceFS
	*programMetadataState
	baseState  *programMetadataState
	parallelFS atomic.Pointer[parallelProgramFS]
	extended   programExtendedConfigCache
	probe      *overlayProbe
	inputs     *compilerInputs
	viewID     *byte
}

type programMetadataState struct {
	source                   vfs.FS
	configPaths              sync.Map // exact fileName -> struct{}
	generation               atomic.Pointer[programMetadataGeneration]
	extendedConfigGeneration atomic.Pointer[programExtendedConfigGeneration]
	metadataInvalidations    atomic.Uint64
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

func (f *programSourceFS) GetAccessibleEntriesWithCompleteness(path tspath.RootedDirectoryPath) hostfs.AccessibleDirectoryEntries {
	return hostfs.GetAccessibleEntriesWithCompleteness(f.FS, path)
}

func (f *programMetadataFS) isOverlaid(fileName string) bool {
	return f.probe.hasVirtualFile(fileName)
}

func (f *programMetadataFS) registerTSConfig(fileName string) {
	f.configPaths.Store(fileName, struct{}{})
	if f.baseState != f.programMetadataState && !f.isOverlaid(fileName) {
		f.baseState.configPaths.Store(fileName, struct{}{})
	}
}

func (f *programMetadataFS) shouldCache(fileName string) bool {
	if isPackageJSONPath(fileName) {
		return true
	}
	if _, registered := f.configPaths.Load(fileName); registered {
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

// A project can depend on a missing lookup even when every source tree is
// unchanged. Keep watching after construction because declaration diagnostics
// can consult additional manifests. Only autofix sessions collect these inputs.
type compilerInputs struct {
	unstable    atomic.Bool
	files       lookupMisses[tspath.RootedFilePath]
	directories lookupMisses[tspath.RootedDirectoryPath]
	metadata    collections.SyncSet[string]
}

// Keep only the identity of the last view that confirmed a miss. Holding the
// view itself would also retain its buffers. A hit after a miss makes earlier
// observations unsafe even if the compiler never asks for that path again.
type lookupMisses[P comparable] struct {
	last collections.SyncMap[P, *byte]
}

func (m *lookupMisses[P]) recovered(path P, exists bool, view *byte) bool {
	if exists {
		_, missing := m.last.Load(path)
		return missing
	}
	m.last.Store(path, view)
	return false
}

func (m *lookupMisses[P]) unchanged(view *byte, exists func(P) bool) bool {
	valid := true
	m.last.Range(func(path P, last *byte) bool {
		valid = last == view || !exists(path)
		return valid
	})
	return valid
}

func (f *programMetadataFS) validateProjectInputs() bool {
	if f.inputs == nil || f.inputs.unstable.Load() ||
		!f.inputs.directories.unchanged(f.viewID, f.FS.DirectoryExists) ||
		!f.inputs.files.unchanged(f.viewID, f.FS.FileExists) {
		return false
	}
	valid := true
	f.inputs.metadata.Range(func(path string) bool {
		valid = !f.isOverlaid(path)
		return valid
	})
	return valid
}

func (f *programMetadataFS) FileExists(path tspath.RootedFilePath) bool {
	inputs := f.inputs
	if inputs == nil || inputs.unstable.Load() {
		return f.FS.FileExists(path)
	}
	var exists bool
	if f.probe.hasEntries() {
		// A direct overlay can only add files. A newly visible alias
		// changes resolution even if both possible targets were loaded.
		var baseExists bool
		if f.FS == f.probe.overlay {
			baseExists = f.baseState.source.FileExists(path)
			// Record misses below. Caching every failed module candidate in
			// the overlay probe would retain a second entry for the same path.
			exists = baseExists || f.probe.overlay.HasVirtualFile(path.AsString())
		} else {
			// A wrapper owns its lookup semantics. Only a hit needs to be
			// checked against the base for a newly visible file.
			exists = f.FS.FileExists(path)
			baseExists = exists && f.baseState.source.FileExists(path)
		}
		if exists && !baseExists {
			inputs.unstable.Store(true)
		}
	} else {
		exists = f.FS.FileExists(path)
	}
	if inputs.files.recovered(path, exists, f.viewID) {
		inputs.unstable.Store(true)
	}
	return exists
}

func (f *programMetadataFS) DirectoryExists(path tspath.RootedDirectoryPath) bool {
	exists := f.FS.DirectoryExists(path)
	if inputs := f.inputs; inputs != nil && !inputs.unstable.Load() && inputs.directories.recovered(path, exists, f.viewID) {
		inputs.unstable.Store(true)
	}
	return exists
}

func (f *programMetadataFS) readMetadata(fileName tspath.RootedFilePath) (text string, ok bool, cached bool, overlaid bool) {
	key := fileName.AsString()
	if !f.shouldCache(key) {
		text, ok = f.FS.ReadFile(fileName)
		return text, ok, false, false
	}
	overlaid = f.isOverlaid(key)
	state := f.baseState
	if overlaid {
		state = f.programMetadataState
	}
	text, ok = state.read(fileName)
	return text, ok, true, overlaid
}

func (f *programMetadataFS) ReadFile(fileName tspath.RootedFilePath) (string, bool) {
	text, ok, cached, overlaid := f.readMetadata(fileName)
	if cached {
		if inputs := f.inputs; inputs != nil {
			// Failed reads can recover. They cannot certify a replay, even
			// when the filesystem reports the same file names next round.
			if !ok || overlaid {
				inputs.unstable.Store(true)
			} else {
				inputs.metadata.Add(fileName.AsString())
			}
		}
	}
	return text, ok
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
// that interface's methods, so this layer has to pass [sourcebom.BOMSource] through by
// hand or every overlay identity below it becomes invisible.
func (f *programSourceFS) ReadSourceBOM(path string) (bool, error) {
	return sourcebom.ReadSourceBOM(f.FS, path)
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
	current            *atomic.Pointer[sourceGeneration]
	root               *atomic.Pointer[sourceGeneration] // original Session, for derived overlay views
	request            *requestSources
	metadata           *programMetadataFS
	writeInvalidations atomic.Uint64
}

func (f *programSourceFS) beginWrite() {
	if f.request != nil {
		f.request.writeStarts.Add(1)
	}
}

func (f *programSourceFS) endWrite(timestampsOnly bool) {
	f.afterWrite(timestampsOnly)
	if !timestampsOnly && f.request != nil {
		f.request.writeCompletions.Add(1)
	}
}

// An overlay may have been created on top of Session.FS(). Retire that
// generation's metadata wrapper when renewing the underlying filesystem.
func (f *programSourceFS) NextSourceFS() vfs.FS {
	return hostfs.NextSourceFS(f.FS)
}

func (f *programSourceFS) InvalidateSourceFS(timestampsOnly bool) {
	hostfs.InvalidateSourceFS(f.FS, timestampsOnly)
	f.metadata.invalidate(timestampsOnly)
	if !timestampsOnly {
		f.writeInvalidations.Add(1)
	}
}

// A published Program can outlive its own generation and the base Session
// from which its overlay was derived. Notify both active readers of writes.
func (f *programSourceFS) afterWrite(timestampsOnly bool) {
	f.metadata.invalidate(timestampsOnly)
	if !timestampsOnly {
		f.writeInvalidations.Add(1)
	}
	if active := f.current.Load(); active.programSourceFS != f {
		active.InvalidateSourceFS(timestampsOnly)
	}
	if f.root != nil {
		f.root.Load().InvalidateSourceFS(timestampsOnly)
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
	if f.inputs != nil {
		f.inputs.unstable.Store(true)
	}
	if f.probe != nil {
		f.probe.reset()
		f.baseState.generation.Store(&programMetadataGeneration{})
		f.baseState.extendedConfigGeneration.Store(&programExtendedConfigGeneration{})
		f.baseState.metadataInvalidations.Add(1)
	}
	f.generation.Store(&programMetadataGeneration{})
	if parallel := f.parallelFS.Load(); parallel != nil {
		parallel.invalidate()
	}
	f.extendedConfigGeneration.Store(&programExtendedConfigGeneration{})
	f.metadataInvalidations.Add(1)
}

func (f *programSourceFS) WriteFile(path tspath.RootedFilePath, data string) error {
	f.beginWrite()
	defer f.endWrite(false)
	return f.FS.WriteFile(path, data)
}

func (f *programSourceFS) AppendFile(path tspath.RootedFilePath, data string) error {
	f.beginWrite()
	defer f.endWrite(false)
	return f.FS.AppendFile(path, data)
}

func (f *programSourceFS) Remove(path tspath.RootedPath) error {
	f.beginWrite()
	defer f.endWrite(false)
	return f.FS.Remove(path)
}

// Timestamp changes leave source text, config reads and resolved paths intact.
func (f *programSourceFS) Chtimes(path tspath.RootedPath, aTime time.Time, mTime time.Time) error {
	defer f.afterWrite(true)
	return f.FS.Chtimes(path, aTime, mTime)
}
