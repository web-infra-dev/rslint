package rule

import "github.com/microsoft/TypeScript/tsc/shim/checker"

// CheckerCacheMaxEntries caps per-map entries inside a shard-owned
// [CheckerCache] and rule-specific sub-tables stored in it. When a table
// reaches this limit before inserting a new key, it is cleared so giant shards
// never accumulate unbounded memory.
const CheckerCacheMaxEntries = 16_384

// Type flag bitmasks for [CheckerCache.TypeFlags] and
// [CheckerCache.SetTypeFlags]. Each predicate claims a Known bit and a Value
// bit so callers can distinguish cached false from uncached (0) in one lookup.
//
// CRITICAL TYPE-SAFETY INVARIANT: Every bit must represent a pure,
// location-independent, option-independent predicate of
// (*checker.Checker, *checker.Type). Never store flow-narrowed or
// AST-position-dependent results here.
const (
	// TypeFlagRefMayContainAny caches utils.TypeReferenceMayContainAny(tc, t).
	TypeFlagRefMayContainAnyKnown uint16 = 1 << iota
	TypeFlagRefMayContainAnyValue

	// TypeFlagNoThen caches Checker_getPropertyOfType(tc, t, "then") == nil.
	TypeFlagNoThenKnown
	TypeFlagNoThenValue

	// TypeFlagPromiseLike caches typeutil.IsPromiseLike(prog, tc, t).
	TypeFlagPromiseLikeKnown
	TypeFlagPromiseLikeValue

	// TypeFlagVoidFn caches whether t has >=1 call signature and all return void.
	TypeFlagVoidFnKnown
	TypeFlagVoidFnValue

	// TypeFlagAssertContainsAny caches no-unnecessary-type-assertion's
	// assertionTypeContainsAny(tc, t).
	TypeFlagAssertContainsAnyKnown
	TypeFlagAssertContainsAnyValue

	// TypeFlagAssertContainsTypeVar caches no-unnecessary-type-assertion's
	// assertionTypeContainsTypeVariable(tc, t).
	TypeFlagAssertContainsTypeVarKnown
	TypeFlagAssertContainsTypeVarValue

	// TypeFlagHasOwnToString caches no-base-to-string's
	// hasOwnToStringOrPrimitiveMethod(prog, tc, t).
	TypeFlagHasOwnToStringKnown
	TypeFlagHasOwnToStringValue
)

// CheckerCache holds strictly shard-owned, lock-free memoization tables for
// the lifetime of one exclusive *checker.Checker lease on a single goroutine.
//
// Ownership contract:
//   - Allocated by the linter shard right after acquiring its exclusive checker.
//   - Used serially across the files processed by that shard (never shared
//     across goroutines).
//   - Discarded in the shard's defer before ReclaimNativeShardChecker so
//     retired checkers and their types are never retained.
//
// Soundness contract:
//   - Only cache pure, location-independent facts of
//     (*checker.Checker, *checker.Type | *checker.Signature | *ast.Symbol,
//     immutable option key).
//   - NEVER cache flow-narrowed or AST-position-dependent results.
type CheckerCache struct {
	checker   *checker.Checker
	values    map[any]any
	typeFlags map[*checker.Type]uint16
}

// NewCheckerCache creates a lock-free cache bound to tc for one exclusive
// shard lease. Returns nil when tc is nil.
func NewCheckerCache(tc *checker.Checker) *CheckerCache {
	if tc == nil {
		return nil
	}
	return &CheckerCache{checker: tc}
}

// WithCheckerCache returns a copy of ctx attached to cache. Panics if cache
// is non-nil and bound to a different TypeChecker than ctx.TypeChecker.
func (ctx RuleContext) WithCheckerCache(cache *CheckerCache) RuleContext {
	if cache != nil && ctx.TypeChecker != nil && cache.checker != ctx.TypeChecker {
		panic("rule: cannot bind CheckerCache from a different TypeChecker")
	}
	ctx.checkerCache = cache
	return ctx
}

// CheckerCache returns the shard-owned checker cache bound to ctx, or nil when
// ctx has no cache, no TypeChecker, or a mismatched TypeChecker.
func (ctx RuleContext) CheckerCache() *CheckerCache {
	if ctx.checkerCache == nil || ctx.TypeChecker == nil || ctx.checkerCache.checker != ctx.TypeChecker {
		return nil
	}
	return ctx.checkerCache
}

// TypeFlags returns the cached bitmask for t, or 0 when t has no cached flags
// or c is nil.
func (c *CheckerCache) TypeFlags(t *checker.Type) uint16 {
	if c == nil || t == nil || c.typeFlags == nil {
		return 0
	}
	return c.typeFlags[t]
}

// SetTypeFlags updates the bits selected by mask to (val & mask) for t.
// Clears the table before inserting a new key past [CheckerCacheMaxEntries] so
// memory stays bounded on large shards.
func (c *CheckerCache) SetTypeFlags(t *checker.Type, mask, val uint16) {
	if c == nil || t == nil {
		return
	}
	if c.typeFlags == nil {
		c.typeFlags = make(map[*checker.Type]uint16, 64)
	} else if len(c.typeFlags) >= CheckerCacheMaxEntries {
		if _, exists := c.typeFlags[t]; !exists {
			clear(c.typeFlags)
		}
	}
	c.typeFlags[t] = (c.typeFlags[t] &^ mask) | (val & mask)
}

func (c *CheckerCache) get(key any) (any, bool) {
	if c.values == nil {
		return nil, false
	}
	value, ok := c.values[key]
	return value, ok
}

func (c *CheckerCache) set(key, value any) {
	if c.values == nil {
		c.values = make(map[any]any, 16)
	} else if len(c.values) >= CheckerCacheMaxEntries {
		if _, exists := c.values[key]; !exists {
			clear(c.values)
		}
	}
	c.values[key] = value
}

// CachedByChecker returns the value stored under key in ctx's shard-owned
// [CheckerCache], calling build on the first request. When ctx has no bound
// CheckerCache (such as direct rule unit tests), calls build directly.
//
// Callers must use an unexported comparable key type owned by their package
// (including any relevant immutable option bits) and must only cache pure,
// location-independent facts of ctx.TypeChecker.
func CachedByChecker[T any](ctx RuleContext, key any, build func() T) T {
	cache := ctx.CheckerCache()
	if cache == nil {
		return build()
	}
	if value, ok := cache.get(key); ok {
		result, _ := value.(T)
		return result
	}
	value := build()
	cache.set(key, value)
	return value
}
