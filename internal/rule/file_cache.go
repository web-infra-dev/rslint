package rule

import "github.com/microsoft/TypeScript/tsc/shim/ast"

// FileCache holds file-pass shared values for the duration of one source
// file's lint. Rules on one file run serially, so the cache intentionally does
// not synchronize access.
type FileCache struct {
	values                  map[any]any
	processCurrentDirectory string
	environment             *RuleEnvironment

	// Options is shared by files using the same prepared rule set.
	Options *OptionCache

	// sourceIndex stores the per-file lexical pre-index (owned by
	// internal/utils/sourceindex) directly on FileCache so multi-rule
	// pre-filters avoid allocating or hashing the generic values map.
	// sourceIndexProbes counts direct lexical probes before index promotion so
	// single-rule runs stay zero-allocation while multi-rule runs promote to
	// SourceTextIndex once past the break-even probe threshold.
	// jsxMayHave memoizes SourceFileMayHaveJSXInContext (0=unset, 1=false, 2=true).
	sourceIndex       any
	sourceIndexProbes uint16
	jsxMayHave        uint8

	// verifiedOwnerFile and verifiedNodes memoize deep parent-chain walks for
	// RuleContext.ReportNode* so deeply nested ASTs stay O(N) overall across
	// repeated reports. Keyed to verifiedOwnerFile so a mismatched FileCache
	// can never validate a foreign SourceFile.
	verifiedOwnerFile *ast.SourceFile
	verifiedNodes     map[*ast.Node]struct{}
}

// NewFileCache creates the cache that the linter shares with every rule on one
// file. Rules should consume it through CachedByFile rather than retaining it.
func NewFileCache() *FileCache {
	return &FileCache{}
}

// NewFileCacheWithProcessCurrentDirectory creates the per-file shared state
// used by the linter and records the process working directory once per file
// instead of copying its string into every rule context.
func NewFileCacheWithProcessCurrentDirectory(currentDirectory string) *FileCache {
	return &FileCache{processCurrentDirectory: currentDirectory}
}

// NewFileCacheWithEnvironment binds the immutable configuration shared by file
// plans to this file pass. Settings in contexts using this cache must come from
// environment and remain unchanged throughout the prepared lint plan.
func NewFileCacheWithEnvironment(currentDirectory string, environment *RuleEnvironment) *FileCache {
	return &FileCache{processCurrentDirectory: currentDirectory, environment: environment}
}

// WithFileCache returns a context attached to cache. This is a linter assembly
// hook; rules should use CachedByFile to cache values derived from SourceFile.
func (ctx RuleContext) WithFileCache(cache *FileCache) RuleContext {
	ctx.fileCache = cache
	return ctx
}

// FileScoped returns a copy of ctx retaining only file-scoped analysis state:
// SourceFile, LanguageOptions, fileCache, Globals, Exported, Comments, Refs,
// BOM, program, TypeChecker, checkerCache, and TypeServicesEnabled. Rule-specific
// reporting state (reporter), Settings, and DisableManager are cleared so
// per-file cached analyzers can retain this context without pinning any single
// rule's diagnostic callback.
//
// Keep this field list in sync with RuleContext when adding file-scoped fields.
func (ctx RuleContext) FileScoped() RuleContext {
	return RuleContext{
		SourceFile:          ctx.SourceFile,
		LanguageOptions:     ctx.LanguageOptions,
		fileCache:           ctx.fileCache,
		Globals:             ctx.Globals,
		Exported:            ctx.Exported,
		Comments:            ctx.Comments,
		Refs:                ctx.Refs,
		BOM:                 ctx.BOM,
		program:             ctx.program,
		TypeChecker:         ctx.TypeChecker,
		checkerCache:        ctx.checkerCache,
		TypeServicesEnabled: ctx.TypeServicesEnabled,
	}
}

// Environment returns the immutable rule environment attached to this context's
// FileCache, or nil when the context has no bound environment.
func (ctx RuleContext) Environment() *RuleEnvironment {
	if ctx.fileCache == nil {
		return nil
	}
	return ctx.fileCache.environment
}

// FileCache returns the per-file cache attached to ctx, or nil when ctx was
// constructed without one.
func (ctx RuleContext) FileCache() *FileCache {
	return ctx.fileCache
}

// SourceIndex returns the cached per-file lexical pre-index stored directly on
// FileCache, or nil when none has been built yet.
func (c *FileCache) SourceIndex() any {
	if c == nil {
		return nil
	}
	return c.sourceIndex
}

// SetSourceIndex stores the per-file lexical pre-index directly on FileCache.
func (c *FileCache) SetSourceIndex(index any) {
	if c == nil {
		return
	}
	c.sourceIndex = index
}

// BumpSourceIndexProbes increments the direct lexical probe counter by delta
// (saturating at math.MaxUint16) and returns the updated count.
func (c *FileCache) BumpSourceIndexProbes(delta int) uint16 {
	if c == nil {
		return 0
	}
	if delta <= 0 {
		return c.sourceIndexProbes
	}
	const maxProbes = ^uint16(0)
	if delta >= int(maxProbes-c.sourceIndexProbes) {
		c.sourceIndexProbes = maxProbes
	} else {
		c.sourceIndexProbes += uint16(delta)
	}
	return c.sourceIndexProbes
}

// JSXMayHave returns the memoized JSX pre-filter result stored on FileCache,
// with ok=false when it has not been computed yet.
func (c *FileCache) JSXMayHave() (mayHave bool, ok bool) {
	if c == nil || c.jsxMayHave == 0 {
		return false, false
	}
	return c.jsxMayHave == 2, true
}

// SetJSXMayHave memoizes the JSX pre-filter result directly on FileCache.
func (c *FileCache) SetJSXMayHave(mayHave bool) {
	if c == nil {
		return
	}
	if mayHave {
		c.jsxMayHave = 2
	} else {
		c.jsxMayHave = 1
	}
}

// CachedByFile returns the value stored for the current file under key,
// calling build on the first request. A manually constructed RuleContext with
// no file cache calls build every time, preserving direct rule-test behavior.
//
// Callers must use an unexported comparable key type so keys from different
// packages cannot collide. Cached values must be derived from the current
// file, must not retain rule-specific settings or reporting state, and may
// rely on the linter's guarantee that listeners for one file run serially.
func CachedByFile[T any](ctx RuleContext, key any, build func() T) T {
	cache := ctx.fileCache
	if cache == nil {
		return build()
	}
	if value, ok := cache.values[key]; ok {
		result, _ := value.(T)
		return result
	}
	value := build()
	if cache.values == nil {
		cache.values = make(map[any]any)
	}
	cache.values[key] = value
	return value
}
