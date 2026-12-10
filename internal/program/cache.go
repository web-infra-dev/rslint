package program

import (
	"runtime"
	"sync"
	"sync/atomic"
	"weak"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
)

// derivedCache belongs to one immutable source generation. Loader-assembled
// and parser-backed Programs own their caches directly. Adapters for raw
// generations reused across facade lifetimes share a cache through
// compilerCaches. Cached values must not hold a strong reference to Program,
// because that would keep a weak compiler key alive through its own value.
type derivedCache struct {
	mu             sync.RWMutex
	values         map[any]*derivedValue
	scopedValues   map[any]map[any]*derivedValue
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
	p.cache.mu.RLock()
	entry := p.cache.values[key]
	p.cache.mu.RUnlock()
	if entry == nil {
		p.cache.mu.Lock()
		if p.cache.values == nil {
			p.cache.values = make(map[any]*derivedValue)
		}
		entry = p.cache.values[key]
		if entry == nil {
			entry = &derivedValue{}
			p.cache.values[key] = entry
		}
		p.cache.mu.Unlock()
	}

	entry.once.Do(func() { entry.value = build() })
	value, _ := entry.value.(T)
	return value
}

// CachedScoped returns immutable data derived from p and scoped to owner (such
// as an immutable *rule.RuleEnvironment). Keeping owner and key separate lets
// pointer-shaped owners and keys hit the warm RLock path with zero interface
// boxing allocations.
func CachedScoped[T any](p *Program, owner any, key any, build func() T) T {
	if !p.IsValid() || p.cache == nil {
		return build()
	}
	p.cache.mu.RLock()
	var entry *derivedValue
	if byOwner := p.cache.scopedValues[owner]; byOwner != nil {
		entry = byOwner[key]
	}
	p.cache.mu.RUnlock()
	if entry == nil {
		p.cache.mu.Lock()
		if p.cache.scopedValues == nil {
			p.cache.scopedValues = make(map[any]map[any]*derivedValue)
		}
		byOwner := p.cache.scopedValues[owner]
		if byOwner == nil {
			byOwner = make(map[any]*derivedValue)
			p.cache.scopedValues[owner] = byOwner
		}
		entry = byOwner[key]
		if entry == nil {
			entry = &derivedValue{}
			byOwner[key] = entry
		}
		p.cache.mu.Unlock()
	}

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
