package program

import (
	"runtime"
	"sync"
	"sync/atomic"
	"weak"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/binder"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
)

type derivedValueCache struct {
	values sync.Map // any -> *derivedValue
}

// derivedCache belongs to one immutable source generation. Loader-assembled
// and parser-backed Programs own their caches directly. Adapters for raw
// generations reused across facade lifetimes share a cache through
// compilerCaches. Cached values must not hold a strong reference to Program,
// because that would keep a weak compiler key alive through its own value.
type derivedCache struct {
	values         derivedValueCache
	universeFiles  sync.Map // universeFileCacheKey -> *derivedValue
	isolatedDeclMu sync.RWMutex

	defaultLibOnce     sync.Once
	defaultLibPaths    map[tspath.PathKey]struct{}
	nonDefaultLibCount atomic.Int32 // 0 = unset; stores count + 1

	pkgNamesMu         sync.Mutex
	pkgNamesByFileDone atomic.Bool
	pkgNamesByFile     map[tspath.PathKey][]string
	pkgNamesOrderDone  atomic.Bool
	pkgNamesOrder      []PackageNameEntry

	// resolvedModuleFiles lazily caches individual GetSourceFileForResolvedModule
	// spellings that miss the compiler's canonical tspath.PathKey lookup (such as
	// mixed-case paths on case-insensitive filesystems, project-reference
	// redirects, or unloaded targets) without building a whole-program filename
	// index on first lookup. Keys are path strings and values are *ast.SourceFile
	// (possibly typed nil), so nothing retains a strong reference to Program.
	resolvedModuleFiles sync.Map

	// noEmitDiags caches the first complete (non-canceled) NoEmitDiagnostics
	// result for this immutable generation. *ast.Diagnostic references only
	// source files and message data, never Program or Checker.
	noEmitMu     sync.Mutex
	noEmitReady  atomic.Bool
	noEmitActive chan struct{}
	noEmitDiags  []*ast.Diagnostic

	projectKey ProjectKey
}

type derivedValue struct {
	once     sync.Once
	done     atomic.Bool
	value    any
	external bool
	missing  bool
}

// ExternalReadTracker covers one file pass. Obtaining the Program makes a
// result project-dependent. External queries also prevent project replay.
// Count those queries so nested derived-cache builds can record their own
// dependencies even after an earlier rule read the filesystem.
type ExternalReadTracker struct {
	program    atomic.Bool
	externalFS atomic.Uint64
}

func (t *ExternalReadTracker) ObservedProgram() bool {
	return t != nil && t.program.Load()
}

func (t *ExternalReadTracker) ObservedExternalFS() bool {
	return t != nil && t.externalFS.Load() != 0
}

var compilerCaches sync.Map // weak.Pointer[compiler.Program] -> *derivedCache

func cacheForCompiler(raw *compiler.Program) *derivedCache {
	key := weak.Make(raw)
	if stored, ok := compilerCaches.Load(key); ok {
		if cache, ok := stored.(*derivedCache); ok {
			return cache
		}
	}

	cache := &derivedCache{}
	if stored, loaded := compilerCaches.LoadOrStore(key, cache); loaded {
		if existing, ok := stored.(*derivedCache); ok {
			return existing
		}
		return cache
	}
	runtime.AddCleanup(raw, func(dead weak.Pointer[compiler.Program]) {
		compilerCaches.Delete(dead)
	}, key)
	return cache
}

func (p *Program) universeDerivedCache() *derivedCache {
	if p.universeCache != nil {
		return p.universeCache
	}
	return p.cache
}

func (p *Program) fsDerivedCache() *derivedValueCache {
	if p.fsCache != nil {
		return p.fsCache
	}
	return &p.universeDerivedCache().values
}

// Cached returns immutable data derived from p, building it once per key even
// when rules on different files request it concurrently. Keys should use an
// unexported named type owned by the consumer package.
//
// Cache ownership is a construction detail, independent of the rule consumer.
// Keys and values must not strongly reference p or its compiler generation.
// Source files, symbols, module edges, and indexes derived from them are safe.
func Cached[T any](p *Program, key any, build func() T) T {
	if !p.IsValid() {
		return build()
	}
	return cachedIn(p, &p.cache.values, key, build)
}

func (cache *derivedValueCache) getOrCreate(key any) *derivedValue {
	if stored, ok := cache.values.Load(key); ok {
		entry, _ := stored.(*derivedValue)
		return entry
	}
	candidate := &derivedValue{}
	actual, _ := cache.values.LoadOrStore(key, candidate)
	entry, _ := actual.(*derivedValue)
	return entry
}

func (p *Program) buildDerivedEntry(entry *derivedValue, build func() any) {
	tracker := p.externalTracker
	entry.once.Do(func() {
		if tracker == nil {
			// A future tracked reader cannot infer an unobserved build's inputs.
			entry.external = true
			entry.value = build()
		} else {
			before := tracker.externalFS.Load()
			entry.value = build()
			entry.external = tracker.externalFS.Load() != before
		}
		entry.done.Store(true)
	})
}

func cachedIn[T any](p *Program, cache *derivedValueCache, key any, build func() T) T {
	if !p.IsValid() || cache == nil {
		return build()
	}
	entry := cache.getOrCreate(key)
	if !entry.done.Load() {
		p.buildDerivedEntry(entry, func() any { return build() })
	}
	if entry.external {
		p.noteExternalFSRead()
	}
	value, _ := entry.value.(T)
	return value
}

// UniverseFileView exposes one source file's AST and per-file metadata to a
// CachedUniverseFile extractor. Extractors must not retain File, any AST node,
// or strings slicing File.Text() in their returned summary.
//
// For in-batch and compiler-backed files, File.IsBound() is already true. For
// out-of-batch transient views in a streamed RootUniverse, File is parsed on
// demand without eagerly running the binder; extractors that inspect binder
// symbols or scopes must call EnsureBound before querying them.
type UniverseFileView struct {
	File                    *ast.SourceFile
	PathKey                 tspath.PathKey
	Metadata                ast.SourceFileMetaData
	HasSyntacticDiagnostics bool
	ResolutionMode          func(*ast.StringLiteralLike) core.ResolutionMode
}

// EnsureBound binds v.File if it has not been bound yet.
func (v UniverseFileView) EnsureBound() {
	if v.File != nil && !v.File.IsBound() {
		binder.BindSourceFile(v.File)
	}
}

type universeFileCacheKey struct {
	kind    any
	pathKey tspath.PathKey
}

// CachedByUniverse shares immutable universe-scoped data derived from p.
// Cached values must not strongly reference p, its compiler generation,
// *ast.SourceFile, *ast.Node, or strings slicing SourceFile.Text().
func CachedByUniverse[T any](p *Program, key any, build func() T) T {
	if !p.IsValid() {
		return build()
	}
	return cachedIn(p, &p.universeDerivedCache().values, key, build)
}

// CachedByFS shares immutable data derived purely from (p's VFS generation,
// key) across sibling Programs sharing that immutable filesystem generation
// (such as multi-tsconfig Programs returned by NewOwnedFromProjectPlan /
// NewOwnedFromCompilers, streamed RootUniverse batches, or facades attached to
// the same SharedFSCache via WithSharedFSCache).
//
// Callers must only use CachedByFS when the result depends strictly on the
// immutable VFS contents and key, never on p.Options(), compiler state,
// source-file membership, or CurrentDirectory (keys must already normalize
// relative paths against CurrentDirectory and detach from AST buffers). Cached
// values must not strongly reference p, its compiler generation,
// *ast.SourceFile, *ast.Node, or strings slicing SourceFile.Text().
func CachedByFS[T any](p *Program, key any, build func() T) T {
	if !p.IsValid() {
		return build()
	}
	return cachedIn(p, p.fsDerivedCache(), key, build)
}

func (p *Program) lookupUniverseFileEntry(kind any, pathKey tspath.PathKey) (*derivedValue, *ast.SourceFile, bool) {
	cache := p.universeDerivedCache()
	cacheKey := universeFileCacheKey{kind: kind, pathKey: pathKey}
	if stored, ok := cache.universeFiles.Load(cacheKey); ok {
		entry, _ := stored.(*derivedValue)
		return entry, nil, true
	}
	file := p.source.sourceFileByPath(pathKey)
	if file == nil && !p.source.hasUniverseFile(pathKey) {
		return nil, nil, false
	}
	candidate := &derivedValue{}
	actual, _ := cache.universeFiles.LoadOrStore(cacheKey, candidate)
	entry, _ := actual.(*derivedValue)
	return entry, file, true
}

func (p *Program) buildUniverseFileEntry(
	entry *derivedValue,
	pathKey tspath.PathKey,
	file *ast.SourceFile,
	extract func(UniverseFileView) any,
) {
	tracker := p.externalTracker
	entry.once.Do(func() {
		view, ok := p.source.universeFileView(p, pathKey, file)
		if !ok {
			entry.missing = true
			entry.done.Store(true)
			return
		}
		if tracker == nil {
			// A future tracked reader cannot infer an unobserved build's inputs.
			entry.external = true
			entry.value = extract(view)
		} else {
			before := tracker.externalFS.Load()
			entry.value = extract(view)
			entry.external = tracker.externalFS.Load() != before
		}
		entry.done.Store(true)
	})
}

// CachedUniverseFile returns an immutable summary extracted once per (kind,
// pathKey) for a file in p's source universe. Returns (zero, false) when p is
// invalid or pathKey is not part of the universe.
//
// Cache hits take a lock-free sync.Map read without looking up the SourceFile
// in the backend. For streamed batches sharing a RootUniverse, an out-of-batch
// cache miss transiently parses pathKey from the universe's immutable raw-text
// snapshot, extracts the detached summary, and drops the transient AST
// immediately.
func CachedUniverseFile[T any](p *Program, kind any, pathKey tspath.PathKey, extract func(UniverseFileView) T) (T, bool) {
	var zero T
	if !p.IsValid() || pathKey == "" {
		return zero, false
	}
	entry, file, ok := p.lookupUniverseFileEntry(kind, pathKey)
	if !ok {
		return zero, false
	}
	if !entry.done.Load() {
		p.buildUniverseFileEntry(entry, pathKey, file, func(view UniverseFileView) any { return extract(view) })
	}
	if entry.missing {
		return zero, false
	}
	if entry.external {
		p.noteExternalFSRead()
	}
	value, _ := entry.value.(T)
	return value, true
}
