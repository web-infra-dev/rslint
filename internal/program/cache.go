package program

import (
	"context"
	"runtime"
	"sync"
	"sync/atomic"
	"weak"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
)

// derivedCache belongs to one immutable source generation. Loader-assembled
// and parser-backed Programs own their caches directly. Adapters for raw
// generations reused across facade lifetimes share a cache through
// compilerCaches. Cached values must not hold a strong reference to Program,
// because that would keep a weak compiler key alive through its own value.
type derivedCache struct {
	mu             sync.Mutex
	values         map[any]*derivedValue
	universeFiles  sync.Map // universeFileCacheKey -> *derivedValue
	isolatedDeclMu sync.RWMutex

	defaultLibOnce     sync.Once
	defaultLibPaths    map[tspath.PathKey]struct{}
	nonDefaultLibCount atomic.Int32 // 0 = unset; stores count + 1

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

	cache := &derivedCache{values: make(map[any]*derivedValue)}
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

// Cached returns immutable data derived from p, building it once per key even
// when rules on different files request it concurrently. Keys should use an
// unexported named type owned by the consumer package.
//
// Cache ownership is a construction detail, independent of the rule consumer.
// Keys and values must not strongly reference p or its compiler generation.
// Source files, symbols, module edges, and indexes derived from them are safe.
func Cached[T any](p *Program, key any, build func() T) T {
	if !p.IsValid() || p.cache == nil {
		return build()
	}
	p.cache.mu.Lock()
	if p.cache.values == nil {
		p.cache.values = make(map[any]*derivedValue)
	}
	entry := p.cache.values[key]
	if entry == nil {
		entry = &derivedValue{}
		p.cache.values[key] = entry
	}
	p.cache.mu.Unlock()

	tracker := p.externalTracker
	entry.once.Do(func() {
		if tracker == nil {
			// A future tracked reader cannot infer an unobserved build's inputs.
			entry.external = true
			entry.value = build()
			return
		}
		before := tracker.externalFS.Load()
		entry.value = build()
		entry.external = tracker.externalFS.Load() != before
	})
	if entry.external {
		p.noteExternalFSRead()
	}
	value, _ := entry.value.(T)
	return value
}

// UniverseFileView exposes one source file's AST and per-file metadata to a
// CachedUniverseFile extractor. Extractors must not retain File, any AST node,
// or strings slicing File.Text() in their returned summary.
type UniverseFileView struct {
	File                    *ast.SourceFile
	PathKey                 tspath.PathKey
	Metadata                ast.SourceFileMetaData
	HasSyntacticDiagnostics bool
	ResolutionMode          func(*ast.StringLiteralLike) core.ResolutionMode
}

type universeFileCacheKey struct {
	kind    any
	pathKey tspath.PathKey
}

// CachedByUniverse shares immutable universe-scoped data derived from p.
// Cached values must not strongly reference p, its compiler generation,
// *ast.SourceFile, *ast.Node, or strings slicing SourceFile.Text().
func CachedByUniverse[T any](p *Program, key any, build func() T) T {
	return Cached(p, key, build)
}

// CachedUniverseFile returns an immutable summary extracted once per (kind,
// pathKey) for a file in p's source universe. Returns (zero, false) when p is
// invalid or pathKey is not part of the universe.
//
// Cache hits take a lock-free sync.Map read without touching p.cache.mu or
// looking up the SourceFile in the backend.
func CachedUniverseFile[T any](p *Program, kind any, pathKey tspath.PathKey, extract func(UniverseFileView) T) (T, bool) {
	var zero T
	if !p.IsValid() || pathKey == "" {
		return zero, false
	}
	cacheKey := universeFileCacheKey{kind: kind, pathKey: pathKey}
	var entry *derivedValue
	var file *ast.SourceFile
	if stored, ok := p.cache.universeFiles.Load(cacheKey); ok {
		entry, _ = stored.(*derivedValue)
		if entry.done.Load() {
			if entry.external {
				p.noteExternalFSRead()
			}
			value, _ := entry.value.(T)
			return value, true
		}
	} else {
		file = p.source.sourceFileByPath(pathKey)
		if file == nil {
			return zero, false
		}
		candidate := &derivedValue{}
		actual, _ := p.cache.universeFiles.LoadOrStore(cacheKey, candidate)
		entry, _ = actual.(*derivedValue)
		if entry.done.Load() {
			if entry.external {
				p.noteExternalFSRead()
			}
			value, _ := entry.value.(T)
			return value, true
		}
	}

	tracker := p.externalTracker
	entry.once.Do(func() {
		if file == nil {
			file = p.source.sourceFileByPath(pathKey)
		}
		view := UniverseFileView{
			File:                    file,
			PathKey:                 file.PathKey(),
			Metadata:                p.source.sourceFileMetadata(file),
			HasSyntacticDiagnostics: len(p.source.syntacticDiagnostics(context.Background(), file)) != 0,
			ResolutionMode: func(specifier *ast.StringLiteralLike) core.ResolutionMode {
				if specifier == nil || !ast.IsStringLiteralLike(specifier) {
					return core.ResolutionModeNone
				}
				return resolutionMode(p, file, specifier)
			},
		}
		if tracker == nil {
			// A future tracked reader cannot infer an unobserved build's inputs.
			entry.external = true
			entry.value = extract(view)
			entry.done.Store(true)
			return
		}
		before := tracker.externalFS.Load()
		entry.value = extract(view)
		entry.external = tracker.externalFS.Load() != before
		entry.done.Store(true)
	})
	if entry.external {
		p.noteExternalFSRead()
	}
	value, _ := entry.value.(T)
	return value, true
}
