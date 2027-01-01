package hostfs

import (
	"os"
	"reflect"
	"runtime"
	"sync"
	"sync/atomic"
	"weak"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/binder"
	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/project"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	"github.com/zeebo/xxh3"
)

// ParseCache owns two run/request-scoped cache layers shared across compiler
// hosts: a source snapshot generation keyed by the host's exact normalized file
// name, and an append-mostly parsed SourceFile cache keyed by every parse input.
// Multiple tsconfigs can therefore reuse both layers; transient standalone
// hosts share only immutable source bytes/hashes and parse inputs, then bind
// their selected ASTs within their own rslint Program generation.
//
// The AST key reuses the upstream project.ParseCacheKey — SourceFileParseOptions
// (FileName + Path + ExternalModuleIndicatorOptions) + ScriptKind + an xxh3
// hash of the file content. This is exactly the condition under which tsgo's
// own LSP shares SourceFile objects across projects (see
// typescript-go/tsc/internal/project/parsecache.go), so a cache hit is by
// construction equivalent to an independent parse of the same inputs.
//
// Sharing is an optimization, never a correctness requirement: two Programs
// holding two distinct objects for the same file is the no-cache baseline.
// That is what makes RetainOnly's deletion-only eviction safe (see I8 below).
//
// Invariants (enforced here, relied on by callers):
//
//	I1: within one source generation, the first successful read of an exact
//	    FileName is authoritative. Lexical/canonical/symlink/case aliases are
//	    never merged. Failed reads are not stored.
//	I2: a source snapshot publishes immutable text and its xxh3 hash as one
//	    value. The exact same text/hash pair is used to key and build the AST.
//	I3: file.Hash is never written. The --api EncodeAST header encodes
//	    sourceFile.Hash (bytes 4-19) and is all-zero today; writing it
//	    would change encoded output bytes.
//	I4: concurrent source and AST misses are single-flight. Every caller within
//	    a generation observes one winning snapshot/AST per key, without
//	    duplicating successful cold reads, content hashes, or parses. Failed
//	    reads are retried, and a panic never leaves waiters blocked.
//	I5: the source layer owned by one cache binds to one exact pointer-identity
//	    FS across its generations. Hosts backed by another or a non-pointer FS
//	    bypass only the source layer and still use the content-keyed AST cache.
//	I6: ScriptKind is derived exactly like the default compiler host.
//	I7: source invalidation atomically swaps in a fresh generation. It never
//	    clears a live map, so a pre-invalidation miss can only publish into its
//	    captured old generation. Invalidation is not a reader barrier.
//	I8: AST eviction deletes entries (RetainOnly), or weak references expire
//	    when their last Program owner disappears. An expired entry is simply
//	    re-parsed on next request; selective rewriting of entries is
//	    forbidden — deletion can cost a parse, never a stale result.
//	I9: cache ownership is explicit: one CLI run/API request or the LSP
//	    resident Program set (pruned with RetainOnly);
//	    no package-level singleton may extend source/AST lifetime implicitly.
type ParseCache struct {
	m        sync.Map // project.ParseCacheKey -> *ast.SourceFile or weak.Pointer[ast.SourceFile]
	weakASTs atomic.Bool
	inflight sync.Map // project.ParseCacheKey -> *parseCacheFlight

	sourceGeneration atomic.Pointer[sourceSnapshotGeneration]
	sourceFSMu       sync.Mutex
	sourceFS         vfs.FS
}

// SourceSnapshotFSProvider unwraps pure query-coalescing VFS views (such as
// parallel Realpath wrappers) whose ReadFile behavior delegates unchanged to
// an underlying request-scoped VFS instance.
type SourceSnapshotFSProvider interface {
	SourceSnapshotFS() vfs.FS
}

type sourceSnapshotGeneration struct {
	overlay      *OverlayVFS
	base         *sourceSnapshotGeneration
	entries      sync.Map // exact opts.FileName -> sourceSnapshot
	inflight     sync.Map // exact opts.FileName -> *sourceSnapshotFlight
	pinMu        sync.Mutex
	readerPinned bool
}

func (g *sourceSnapshotGeneration) pin() {
	for cur := g; cur != nil; cur = cur.base {
		cur.pinMu.Lock()
		cur.readerPinned = true
		cur.pinMu.Unlock()
	}
}

type sourceSnapshot struct {
	text string
	hash xxh3.Uint128
}

type sourceSnapshotFlight struct {
	ready     chan struct{}
	snapshot  sourceSnapshot
	ok        bool
	completed bool
}

type parseCacheFlight struct {
	ready      chan struct{}
	sourceFile *ast.SourceFile
	completed  bool
}

// NewParseCache returns a fresh cache, or nil (disabling caching entirely via
// the WithParseCache nil-passthrough) when RSLINT_DISABLE_PARSE_CACHE is set.
// The escape hatch is undocumented — it exists for bisecting user issues and
// A/B verification, not as a user-facing knob.
func NewParseCache() *ParseCache {
	return newParseCache(false)
}

// NewWeakParseCache shares ASTs while Programs still own them, without keeping
// completed Programs' sources alive during an overlapping load/execute pass.
// Bundled default-library ASTs stay strongly referenced until RetainOnly evicts
// them so multi-project runs do not re-parse and re-bind lib.*.d.ts across
// sequential project loads. Source text snapshots remain strong and immutable
// until explicitly invalidated.
func NewWeakParseCache() *ParseCache {
	return newParseCache(true)
}

func newParseCache(weakASTs bool) *ParseCache {
	if os.Getenv("RSLINT_DISABLE_PARSE_CACHE") != "" {
		return nil
	}
	cache := &ParseCache{}
	cache.weakASTs.Store(weakASTs)
	cache.sourceGeneration.Store(&sourceSnapshotGeneration{})
	return cache
}

// SetWeakASTs switches future AST cache publications between weak references
// (used during independent load plans so completed Programs' ASTs reclaim) and
// strong references (used during whole-binding construction windows).
func (c *ParseCache) SetWeakASTs(weakASTs bool) {
	if c != nil {
		c.weakASTs.Store(weakASTs)
	}
}

// acquire returns the shared SourceFile for (opts, text), parsing on miss.
func (c *ParseCache) acquire(opts ast.SourceFileParseOptions, text string) *ast.SourceFile {
	return c.acquireSnapshot(opts, sourceSnapshot{
		text: text,
		hash: xxh3.HashString128(text),
	})
}

// acquireSnapshot returns the shared SourceFile for (opts, snapshot), parsing
// on miss. snapshot.hash must be the hash of snapshot.text; keeping them in one
// immutable value prevents callers from accidentally tearing the pair.
func (c *ParseCache) acquireSnapshot(opts ast.SourceFileParseOptions, snapshot sourceSnapshot) *ast.SourceFile {
	// I6: derive ScriptKind exactly like the default host
	// (typescript-go/tsc/internal/compiler/host.go) so the key always matches
	// what the parse below actually uses, including non-TS extensions.
	scriptKind := core.EnsureScriptKindFromFileName(opts.FileName)
	key := project.NewParseCacheKey(opts, snapshot.hash, scriptKind)
	if value, ok := c.m.Load(key); ok {
		if sourceFile := cachedSourceFile(value); sourceFile != nil {
			return sourceFile
		}
	}
	return c.acquireParseMiss(key, func() *ast.SourceFile {
		// Bind before publishing (matching tsgo's project.ParseCache) so
		// concurrent Programs reading node.Flags during NewProgram never race
		// with another Program's BindSourceFiles pass.
		file := parser.ParseSourceFile(opts, snapshot.text, scriptKind) // I2/I3: same text, Hash left zero
		if file != nil {
			binder.BindSourceFile(file)
		}
		return file
	})
}

func (c *ParseCache) acquireParseMiss(
	key project.ParseCacheKey,
	parse func() *ast.SourceFile,
) *ast.SourceFile {
	for {
		candidate := &parseCacheFlight{ready: make(chan struct{})}
		actual, loaded := c.inflight.LoadOrStore(key, candidate)
		if loaded {
			flight := mustParseCacheFlight(actual)
			<-flight.ready
			if flight.completed {
				return flight.sourceFile
			}
			continue
		}

		// A previous owner can publish the final entry and remove its flight
		// between acquireSnapshot's fast-path miss and our LoadOrStore above.
		if value, ok := c.m.Load(key); ok {
			if sourceFile := cachedSourceFile(value); sourceFile != nil {
				candidate.sourceFile = sourceFile
				candidate.completed = true
				c.completeParseFlight(key, candidate)
				return sourceFile
			}
		}
		return c.parseAndPublish(key, candidate, parse)
	}
}

type weakParseCacheCleanup struct {
	cache weak.Pointer[ParseCache]
	key   project.ParseCacheKey
	entry weak.Pointer[ast.SourceFile]
}

func cleanupWeakParseCacheEntry(arg weakParseCacheCleanup) {
	if cache := arg.cache.Value(); cache != nil {
		cache.m.CompareAndDelete(arg.key, arg.entry)
	}
}

func (c *ParseCache) parseAndPublish(
	key project.ParseCacheKey,
	flight *parseCacheFlight,
	parse func() *ast.SourceFile,
) *ast.SourceFile {
	completed := false
	defer func() {
		if !completed {
			// Preserve the panic while allowing a waiting caller to retry.
			c.completeParseFlight(key, flight)
		}
	}()

	sourceFile := parse()
	if sourceFile != nil && c.weakASTs.Load() && !bundled.IsBundled(key.FileName.AsString()) {
		// The single-flight owner is the only publisher for this key. A dead
		// weak entry can be replaced; its parse inputs and snapshot are equal.
		// Bundled default libraries stay strongly cached until RetainOnly
		// evicts them, avoiding repeated lib.*.d.ts re-parses across projects.
		wp := weak.Make(sourceFile)
		c.m.Store(key, wp)
		runtime.AddCleanup(sourceFile, cleanupWeakParseCacheEntry, weakParseCacheCleanup{
			cache: weak.Make(c),
			key:   key,
			entry: wp,
		})
	} else if sourceFile != nil {
		actual, _ := c.m.LoadOrStore(key, sourceFile)
		if winner, ok := actual.(*ast.SourceFile); ok {
			sourceFile = winner
		}
		if winner, ok := actual.(weak.Pointer[ast.SourceFile]); ok {
			if live := winner.Value(); live != nil {
				sourceFile = live
			} else {
				c.m.Store(key, sourceFile)
			}
		}
	}
	flight.sourceFile = sourceFile
	flight.completed = true
	completed = true
	c.completeParseFlight(key, flight)
	return sourceFile
}

func cachedSourceFile(value any) *ast.SourceFile {
	switch value := value.(type) {
	case *ast.SourceFile:
		return value
	case weak.Pointer[ast.SourceFile]:
		return value.Value()
	default:
		return nil
	}
}

func (c *ParseCache) completeParseFlight(key project.ParseCacheKey, flight *parseCacheFlight) {
	c.inflight.CompareAndDelete(key, flight)
	close(flight.ready)
}

func mustParseCacheFlight(value any) *parseCacheFlight {
	flight, ok := value.(*parseCacheFlight)
	if !ok {
		panic("parse cache in-flight map contains an unexpected value")
	}
	return flight
}

// RetainOnly evicts every entry whose SourceFile is not referenced by any of
// the given programs (live set = union of all GetSourceFiles() pointers,
// including gap-fallback programs). One sweep reclaims both --fix
// intermediate versions (old-hash objects absent from rebuilt programs).
// Deletion-only per I8: an evicted entry that is requested again is re-parsed
// into a fresh object, which is the no-cache baseline behavior. Source
// snapshots have a separate generation lifetime and are not pruned here.
func (c *ParseCache) RetainOnly(programs []*compiler.Program) {
	if c == nil {
		return
	}
	live := make(map[*ast.SourceFile]struct{})
	for _, p := range programs {
		if p == nil {
			continue
		}
		for _, sf := range p.GetSourceFiles() {
			live[sf] = struct{}{}
		}
	}
	c.retainLiveSet(live, false)
}

// RetainOnlyKeepingBundled evicts every non-bundled entry whose SourceFile is
// absent from programs while keeping immutable bundled default-library ASTs
// (lib.*.d.ts) warm across LSP Program invalidations and evictions.
func (c *ParseCache) RetainOnlyKeepingBundled(programs []*compiler.Program) {
	if c == nil {
		return
	}
	live := make(map[*ast.SourceFile]struct{})
	for _, p := range programs {
		if p == nil {
			continue
		}
		for _, sf := range p.GetSourceFiles() {
			live[sf] = struct{}{}
		}
	}
	c.retainLiveSet(live, true)
}

// RetainOnlyFileGroups evicts every entry whose SourceFile is absent from all
// supplied file slices (covering both compiler-backed and source-only root
// Programs without requiring callers to retain *compiler.Program instances).
func (c *ParseCache) RetainOnlyFileGroups(groups [][]*ast.SourceFile) {
	if c == nil {
		return
	}
	// Projects share libraries and dependencies. Size the set for a single
	// group and let it grow only as new source identities arrive.
	largest := 0
	for _, group := range groups {
		largest = max(largest, len(group))
	}
	live := make(map[*ast.SourceFile]struct{}, largest)
	for _, group := range groups {
		for _, sf := range group {
			if sf != nil {
				live[sf] = struct{}{}
			}
		}
	}
	c.retainLiveSet(live, false)
}

func (c *ParseCache) retainLiveSet(live map[*ast.SourceFile]struct{}, keepBundled bool) {
	c.m.Range(func(k, v any) bool {
		sourceFile := cachedSourceFile(v)
		if keepBundled && sourceFile != nil && bundled.IsBundled(sourceFile.FileName().AsString()) {
			return true
		}
		if _, ok := live[sourceFile]; !ok {
			c.m.CompareAndDelete(k, v)
		}
		return true
	})
}

// InvalidateSourceSnapshots atomically installs an empty source generation.
// Lookups that already captured the previous generation may finish against it;
// subsequent lookups use the new generation. The AST cache is intentionally
// retained because unchanged content can still reuse its parsed SourceFile.
func (c *ParseCache) InvalidateSourceSnapshots() {
	if c == nil {
		return
	}
	c.sourceGeneration.Store(&sourceSnapshotGeneration{})
}

// RetainOnlySourceSnapshots atomically installs a fresh source generation
// carrying over only already-captured snapshots whose exact path is present in
// keep, returning the subset of paths that were actually retained. When keep
// is empty, this clears all source snapshots like InvalidateSourceSnapshots.
// Because the new generation holds no base-chain pointer, non-retained entries
// (including base entries on overlay views) become immediately eligible for GC
// without mutating any parent ParseCache.
func (c *ParseCache) RetainOnlySourceSnapshots(keep map[string]struct{}) map[string]struct{} {
	if c == nil {
		return nil
	}
	if len(keep) == 0 {
		c.InvalidateSourceSnapshots()
		return nil
	}
	old := c.sourceGeneration.Load()
	next := &sourceSnapshotGeneration{}
	var retained map[string]struct{}
	if old != nil {
		for path := range keep {
			if snapshot, ok := old.lookup(path); ok {
				next.entries.Store(path, snapshot)
				if retained == nil {
					retained = make(map[string]struct{})
				}
				retained[path] = struct{}{}
			}
		}
	}
	c.sourceGeneration.Store(next)
	return retained
}

// DeleteSourceSnapshot removes a single exact-path snapshot from the current
// source generation's local entries in O(1) without allocating a new
// generation or mutating any chained parent base generation. If any
// SnapshotReader or OverlaySources view has pinned the current generation,
// DeleteSourceSnapshot leaves entries intact so retained readers keep an
// immutable first-read view.
func (c *ParseCache) DeleteSourceSnapshot(path string) {
	if c == nil || path == "" {
		return
	}
	if gen := c.sourceGeneration.Load(); gen != nil {
		gen.pinMu.Lock()
		if !gen.readerPinned {
			gen.entries.Delete(path)
		}
		gen.pinMu.Unlock()
	}
}

func (c *ParseCache) currentSourceGeneration() *sourceSnapshotGeneration {
	for {
		if generation := c.sourceGeneration.Load(); generation != nil {
			return generation
		}
		generation := &sourceSnapshotGeneration{}
		if c.sourceGeneration.CompareAndSwap(nil, generation) {
			return generation
		}
	}
}

// SourceSnapshotIdentity unwraps transparent views to the innermost
// pointer that owns the bytes. A wrapper over a value filesystem can keep
// its own snapshots but cannot identify other wrappers as the same view.
func SourceSnapshotIdentity(fs vfs.FS) vfs.FS {
	var owner vfs.FS
	for fs != nil {
		if reflect.TypeOf(fs).Kind() == reflect.Pointer {
			if reflect.ValueOf(fs).IsNil() {
				return nil
			}
			owner = fs
		}
		provider, ok := fs.(SourceSnapshotFSProvider)
		if !ok {
			return owner
		}
		fs = provider.SourceSnapshotFS()
	}
	return nil
}

// Bind once per compiler host, never on the GetSourceFile hot path.
func (c *ParseCache) bindSourceSnapshotFS(fs vfs.FS) bool {
	fs = SourceSnapshotIdentity(fs)
	if fs == nil {
		return false
	}
	c.sourceFSMu.Lock()
	defer c.sourceFSMu.Unlock()
	if c.sourceFS == nil {
		c.sourceFS = fs
	}
	return c.sourceFS == fs
}

// cachingCompilerHost overrides GetSourceFile and forwards GetCurrentDirectory;
// the remaining CompilerHost methods (FS, DefaultLibraryPath, Trace,
// GetResolvedProjectReference) are delegated through interface embedding.
type cachingCompilerHost struct {
	compiler.CompilerHost
	readThrough     *ParseCache
	asts            *ParseCache
	sources         *ParseCache
	readOnlySources bool
}

func (h *cachingCompilerHost) GetCurrentDirectory() tspath.RootedDirectoryPath {
	return HostCurrentDirectory(h.CompilerHost)
}

// ReadSourceText reads raw source text for path through the host's bound
// source snapshot generation when present, falling back to FS().ReadFile.
// It does not parse or retain an AST.
func (h *cachingCompilerHost) ReadSourceText(path tspath.RootedFilePath) (string, bool) {
	if h.sources != nil {
		generation := h.sources.currentSourceGeneration()
		if h.readOnlySources {
			if snapshot, ok := generation.lookup(path.AsString()); ok {
				return snapshot.text, true
			}
			return h.FS().ReadFile(path)
		}
		snapshot, ok := h.sources.acquireSourceSnapshot(h.FS(), generation, path)
		return snapshot.text, ok
	}
	return h.FS().ReadFile(path)
}

// WithParseCache wraps host with the shared parse cache. A nil cache returns
// the host unchanged, so callers need no branches. The cache must be created
// at the pipeline entry and passed down explicitly (I9) — never stored in a
// package-level singleton, which would silently leak sharing into unrelated
// paths (rule_tester, --api getAstInfo) and grow without bound in
// long-running processes.
func WithParseCache(host compiler.CompilerHost, cache *ParseCache) compiler.CompilerHost {
	return WithCompilerCaches(host, cache, cache)
}

// WithCompilerCaches allows a request to reuse content-keyed ASTs across
// distinct source views. The source cache binds to exactly one filesystem.
func WithCompilerCaches(host compiler.CompilerHost, asts, sources *ParseCache) compiler.CompilerHost {
	return withCompilerCaches(host, nil, asts, sources, false)
}

// WithReadOnlyCompilerCaches wraps host with asts and a read-only view of
// sources: already-captured source snapshots are returned without reading from
// disk, while misses fall back to host.FS() without inserting new entries into
// sources.
func WithReadOnlyCompilerCaches(host compiler.CompilerHost, asts, sources *ParseCache) compiler.CompilerHost {
	return withCompilerCaches(host, nil, asts, sources, true)
}

// WithReadThroughCompilerCaches wraps host so GetSourceFile checks shared
// (read-only) before falling back to local (optional, read-write) or parsing
// directly, while capturing and reusing immutable source snapshots in sources.
// shared is never mutated, so speculative or transient edits cannot leak into a
// long-lived resident cache.
func WithReadThroughCompilerCaches(host compiler.CompilerHost, shared, local, sources *ParseCache) compiler.CompilerHost {
	return withCompilerCaches(host, shared, local, sources, false)
}

// WithReadOnlyReadThroughCompilerCaches wraps host like
// [WithReadThroughCompilerCaches], except sources is accessed read-only:
// already-captured source snapshots are returned without reading from disk,
// while misses fall back to host.FS() without inserting new entries into
// sources.
func WithReadOnlyReadThroughCompilerCaches(host compiler.CompilerHost, shared, local, sources *ParseCache) compiler.CompilerHost {
	return withCompilerCaches(host, shared, local, sources, true)
}

func withCompilerCaches(host compiler.CompilerHost, readThrough, asts, sources *ParseCache, readOnlySources bool) compiler.CompilerHost {
	if readThrough == asts {
		readThrough = nil
	}
	if readThrough == nil && asts == nil && sources == nil {
		return host
	}
	if sources != nil && !sources.bindSourceSnapshotFS(host.FS()) {
		sources = nil
	}
	if readThrough == nil && asts == nil && sources == nil {
		return host
	}
	return &cachingCompilerHost{
		CompilerHost:    host,
		readThrough:     readThrough,
		asts:            asts,
		sources:         sources,
		readOnlySources: readOnlySources,
	}
}

// WithASTCache shares parsed sources while reading every version from the
// host's current filesystem. Editor hosts update their overlays between
// requests; their owner prunes this cache to the resident Programs with RetainOnly.
func WithASTCache(host compiler.CompilerHost, cache *ParseCache) compiler.CompilerHost {
	return WithCompilerCaches(host, cache, nil)
}

// WithReadThroughASTCache wraps host so GetSourceFile checks shared (read-only)
// before falling back to local (optional, read-write) or parsing directly.
// shared is never mutated, so speculative or transient edits cannot leak into a
// long-lived resident cache.
func WithReadThroughASTCache(host compiler.CompilerHost, shared, local *ParseCache) compiler.CompilerHost {
	return WithReadThroughCompilerCaches(host, shared, local, nil)
}

// WithSourceSnapshots reuses the invocation's immutable source bytes without
// retaining parsed standalone ASTs in the Program-owned cache.
func WithSourceSnapshots(host compiler.CompilerHost, cache *ParseCache) compiler.CompilerHost {
	return WithCompilerCaches(host, nil, cache)
}

// WithReadOnlySourceSnapshots serves already-captured source snapshots from
// cache without retaining parsed ASTs or inserting misses into cache.
func WithReadOnlySourceSnapshots(host compiler.CompilerHost, cache *ParseCache) compiler.CompilerHost {
	return WithReadOnlyCompilerCaches(host, nil, cache)
}

// ReadSourceText lets construction preflight share the same immutable bytes
// later consumed by compiler hosts. It does not parse or retain an AST.
func (c *ParseCache) ReadSourceText(fsys vfs.FS, fileName string) (string, bool) {
	rooted, ok := tspath.TryRootedFilePathFromAbsolute(fileName)
	if !ok {
		return "", false
	}
	if c == nil || !c.bindSourceSnapshotFS(fsys) {
		return fsys.ReadFile(rooted)
	}
	snapshot, ok := c.acquireSourceSnapshot(fsys, c.currentSourceGeneration(), rooted)
	return snapshot.text, ok
}

// SnapshotReader binds a batch of reads to a single source generation.
// Retained readers keep that generation alive and immutable when the cache
// moves on or deletes unpinned per-path snapshots.
func (c *ParseCache) SnapshotReader(fsys vfs.FS) func(string) (string, bool) {
	var generation *sourceSnapshotGeneration
	if c != nil && c.bindSourceSnapshotFS(fsys) {
		generation = c.currentSourceGeneration()
		generation.pin()
	}
	return func(fileName string) (string, bool) {
		rooted, ok := tspath.TryRootedFilePathFromAbsolute(fileName)
		if !ok {
			return "", false
		}
		if generation == nil {
			return fsys.ReadFile(rooted)
		}
		snapshot, ok := c.acquireSourceSnapshot(fsys, generation, rooted)
		return snapshot.text, ok
	}
}

// OverlaySources binds to the same immutable overlay as the reader and
// compiler host. Only unchanged files share the captured base generation.
func (c *ParseCache) OverlaySources(overlay *OverlayVFS) *ParseCache {
	if c == nil || overlay == nil {
		return c
	}
	view := &ParseCache{sourceFS: overlay}
	if c.bindSourceSnapshotFS(overlay.BaseFS()) {
		base := c.currentSourceGeneration()
		base.pin()
		view.sourceGeneration.Store(&sourceSnapshotGeneration{base: base, overlay: overlay})
	}
	return view
}

func (g *sourceSnapshotGeneration) lookup(fileName string) (sourceSnapshot, bool) {
	if g == nil {
		return sourceSnapshot{}, false
	}
	for g.base != nil && !g.overlay.HasVirtualFile(fileName) {
		g = g.base
	}
	if value, ok := g.entries.Load(fileName); ok {
		if snapshot, ok := value.(sourceSnapshot); ok {
			return snapshot, true
		}
	}
	return sourceSnapshot{}, false
}

func (h *cachingCompilerHost) sourceFileFromSnapshot(opts ast.SourceFileParseOptions, snapshot sourceSnapshot) *ast.SourceFile {
	scriptKind := core.EnsureScriptKindFromFileName(opts.FileName)
	if h.readThrough != nil {
		key := project.NewParseCacheKey(opts, snapshot.hash, scriptKind)
		if value, ok := h.readThrough.m.Load(key); ok {
			if sourceFile := cachedSourceFile(value); sourceFile != nil {
				return sourceFile
			}
		}
	}
	if h.asts != nil {
		return h.asts.acquireSnapshot(opts, snapshot)
	}
	return parser.ParseSourceFile(opts, snapshot.text, scriptKind)
}

func (h *cachingCompilerHost) GetSourceFile(opts ast.SourceFileParseOptions) *ast.SourceFile {
	if h.sources != nil {
		generation := h.sources.currentSourceGeneration() // I7: capture exactly one generation
		if h.readOnlySources {
			if snapshot, ok := generation.lookup(opts.FileName.AsString()); ok {
				return h.sourceFileFromSnapshot(opts, snapshot)
			}
		} else {
			snapshot, ok := h.sources.acquireSourceSnapshot(h.FS(), generation, opts.FileName)
			if !ok {
				return nil // I1: failed reads are never published
			}
			return h.sourceFileFromSnapshot(opts, snapshot)
		}
	}

	text, ok := h.FS().ReadFile(opts.FileName)
	if !ok {
		return nil // same as the default host, and never cached
	}
	if h.readThrough != nil || h.asts != nil {
		return h.sourceFileFromSnapshot(opts, sourceSnapshot{
			text: text,
			hash: xxh3.HashString128(text),
		})
	}
	return parser.ParseSourceFile(opts, text, core.EnsureScriptKindFromFileName(opts.FileName))
}

func (c *ParseCache) acquireSourceSnapshot(
	fsys vfs.FS,
	generation *sourceSnapshotGeneration,
	path tspath.RootedFilePath,
) (sourceSnapshot, bool) {
	fileName := path.AsString()
	for generation.base != nil && !generation.overlay.HasVirtualFile(fileName) {
		generation = generation.base
	}
	for {
		if value, ok := generation.entries.Load(fileName); ok {
			if snapshot, ok := value.(sourceSnapshot); ok {
				return snapshot, true
			}
		}

		candidate := &sourceSnapshotFlight{ready: make(chan struct{})}
		actual, loaded := generation.inflight.LoadOrStore(fileName, candidate)
		if loaded {
			flight := mustSourceSnapshotFlight(actual)
			<-flight.ready
			if flight.completed {
				return flight.snapshot, flight.ok
			}
			// The owner panicked. Retry rather than leaving this caller blocked.
			continue
		}

		// As with the AST layer, close the small race between the initial
		// cache lookup and becoming the single-flight owner.
		if value, ok := generation.entries.Load(fileName); ok {
			if snapshot, ok := value.(sourceSnapshot); ok {
				candidate.snapshot = snapshot
				candidate.ok = true
				candidate.completed = true
				completeSourceSnapshotFlight(generation, fileName, candidate)
				return snapshot, true
			}
		}
		return c.readAndPublishSourceSnapshot(fsys, generation, path, candidate)
	}
}

func (c *ParseCache) readAndPublishSourceSnapshot(
	fsys vfs.FS,
	generation *sourceSnapshotGeneration,
	path tspath.RootedFilePath,
	flight *sourceSnapshotFlight,
) (sourceSnapshot, bool) {
	fileName := path.AsString()
	completed := false
	defer func() {
		if !completed {
			// A panicking VFS must not strand Programs waiting on the same file.
			completeSourceSnapshotFlight(generation, fileName, flight)
		}
	}()

	text, ok := fsys.ReadFile(path)
	if !ok {
		flight.completed = true
		completed = true
		completeSourceSnapshotFlight(generation, fileName, flight)
		return sourceSnapshot{}, false
	}

	snapshot := sourceSnapshot{text: text, hash: xxh3.HashString128(text)}
	actual, _ := generation.entries.LoadOrStore(fileName, snapshot)
	flight.snapshot = snapshot
	if winner, ok := actual.(sourceSnapshot); ok {
		flight.snapshot = winner
	}
	flight.ok = true
	flight.completed = true
	completed = true
	completeSourceSnapshotFlight(generation, fileName, flight)
	return flight.snapshot, true
}

func completeSourceSnapshotFlight(
	generation *sourceSnapshotGeneration,
	fileName string,
	flight *sourceSnapshotFlight,
) {
	generation.inflight.CompareAndDelete(fileName, flight)
	close(flight.ready)
}

func mustSourceSnapshotFlight(value any) *sourceSnapshotFlight {
	flight, ok := value.(*sourceSnapshotFlight)
	if !ok {
		panic("source snapshot in-flight map contains an unexpected value")
	}
	return flight
}
