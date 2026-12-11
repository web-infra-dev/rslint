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
	mu             sync.Mutex
	values         map[any]*derivedValue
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

	metadataGeneration atomic.Pointer[byte]
	resolutionOnce     sync.Once
	resolution         ResolutionSnapshot
}

const (
	derivedReadProgramAST uint8 = 1 << iota
	derivedReadExternalFS
)

type derivedValue struct {
	once      sync.Once
	value     any
	readFlags uint8
}

// ExternalReadTracker records whether any rule or derived cache query accessed
// in-Program cross-file ASTs or external filesystem / package / module-resolution
// state through an observed Program facade.
//
// Separating the two domains lets whole-Program autofix reuse validate the
// complete SourceFiles/RootFileNames list when a rule only enumerated project
// ASTs (for example default-library global discovery), while per-file reuse
// within a touched Program still re-runs on any cross-file AST or external read.
type ExternalReadTracker struct {
	programAST atomic.Uint32
	externalFS atomic.Uint32
}

// Observed reports whether any cross-file AST or external filesystem/module
// Program query occurred.
func (t *ExternalReadTracker) Observed() bool {
	return t.ObservedProgramAST() || t.ObservedExternalFS()
}

// ObservedProgramAST reports whether at least one in-Program AST universe query
// (SourceFiles, RootFileNames, GetSourceFile) occurred.
func (t *ExternalReadTracker) ObservedProgramAST() bool {
	return t != nil && t.programAST.Load() > 0
}

// ObservedExternalFS reports whether at least one filesystem, package, or
// module-resolution query occurred through Program.
func (t *ExternalReadTracker) ObservedExternalFS() bool {
	return t != nil && t.externalFS.Load() > 0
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

	ranBuild := false
	entry.once.Do(func() {
		ranBuild = true
		var beforeAST, beforeExt uint32
		if p.externalTracker != nil {
			beforeAST = p.externalTracker.programAST.Load()
			beforeExt = p.externalTracker.externalFS.Load()
		}
		entry.value = build()
		if p.externalTracker != nil {
			if p.externalTracker.programAST.Load() != beforeAST {
				entry.readFlags |= derivedReadProgramAST
			}
			if p.externalTracker.externalFS.Load() != beforeExt {
				entry.readFlags |= derivedReadExternalFS
			}
		}
	})
	if !ranBuild && entry.readFlags != 0 {
		if entry.readFlags&derivedReadProgramAST != 0 {
			p.noteProgramASTRead()
		}
		if entry.readFlags&derivedReadExternalFS != 0 {
			p.noteExternalFSRead()
		}
	}
	value, _ := entry.value.(T)
	return value
}
