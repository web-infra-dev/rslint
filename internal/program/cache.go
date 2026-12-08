package program

import (
	"runtime"
	"sync"
	"sync/atomic"
	"weak"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
)

// derivedCache belongs to one immutable source generation. Loader-assembled
// and parser-backed Programs own their caches directly. Adapters for raw
// generations reused across facade lifetimes share a cache through
// compilerCaches. Cached values must not hold a strong reference to Program,
// because that would keep a weak compiler key alive through its own value.
type derivedCache struct {
	mu             sync.Mutex
	values         map[any]*derivedValue
	isolatedDeclMu sync.RWMutex

	defaultLibOnce     sync.Once
	defaultLibPaths    map[tspath.Path]struct{}
	nonDefaultLibCount atomic.Int32 // 0 = unset; stores count + 1

	// resolvedModuleFiles lazily caches individual GetSourceFileForResolvedModule
	// spellings that miss the compiler's canonical tspath.Path lookup (such as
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

	// wildcardTypeNames caches resolved automatic type directive order for
	// wildcard-`types` programs. Programs constructed through internal/utils
	// attach a frozen in-memory typeRoots snapshot keyed by *compiler.Program
	// so this is computed lazily from memory with zero extra filesystem calls;
	// directly constructed compiler.Programs snapshot at adapter creation time.
	wildcardTypeNamesOnce sync.Once
	wildcardTypeNames     []string
}

type derivedValue struct {
	once  sync.Once
	value any
}

var (
	compilerCaches            sync.Map // weak.Pointer[compiler.Program] -> *derivedCache
	wildcardTypeRootSnapshots sync.Map // weak.Pointer[compiler.Program] -> vfs.FS
)

// AttachWildcardTypeRootsFS associates a frozen, purely in-memory typeRoots
// snapshot captured during compiler.NewProgram with raw. The snapshot must not
// hold any strong reference to raw or the live filesystem.
func AttachWildcardTypeRootsFS(raw *compiler.Program, fs vfs.FS) {
	if raw == nil || fs == nil {
		return
	}
	key := weak.Make(raw)
	if _, loaded := wildcardTypeRootSnapshots.LoadOrStore(key, fs); !loaded {
		runtime.AddCleanup(raw, func(dead weak.Pointer[compiler.Program]) {
			wildcardTypeRootSnapshots.Delete(dead)
		}, key)
	}
}

// CopyWildcardTypeRootsFS propagates src's frozen typeRoots snapshot to dst
// when Program.UpdateProgram reuses src's source graph without rebuilding.
func CopyWildcardTypeRootsFS(src, dst *compiler.Program) {
	if src == nil || dst == nil {
		return
	}
	if fs := wildcardTypeRootsSnapshot(src); fs != nil {
		AttachWildcardTypeRootsFS(dst, fs)
	}
}

func wildcardTypeRootsSnapshot(raw *compiler.Program) vfs.FS {
	if raw == nil {
		return nil
	}
	if stored, ok := wildcardTypeRootSnapshots.Load(weak.Make(raw)); ok {
		if fs, ok := stored.(vfs.FS); ok {
			return fs
		}
	}
	return nil
}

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

	entry.once.Do(func() { entry.value = build() })
	value, _ := entry.value.(T)
	return value
}
