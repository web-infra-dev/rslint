package rule

import "sync"

type environmentCacheKey struct {
	environment *RuleEnvironment
	key         any
}

// CachedByEnvironment shares immutable configuration-derived values across
// files using the same environment and Program generation. Keys must include
// other construction inputs, such as cwd, and use a consumer-owned named type.
// Values must not retain a Program, RuleContext, or file-specific state.
//
// Manually assembled contexts without a bound environment call build directly,
// allowing consumers to retain their content-based compatibility cache.
func CachedByEnvironment[T any](ctx RuleContext, key any, build func() T) T {
	if ctx.fileCache == nil || ctx.fileCache.environment == nil {
		return build()
	}
	return CachedByProgram(ctx, environmentCacheKey{ctx.fileCache.environment, key}, build)
}

// OptionCache belongs to one prepared rule set. Providers can reuse the
// options backing arrays after releasing a plan, even with the same environment.
type OptionCache struct {
	entries sync.Map // optionSlot[T] or optionSpan[T] -> *optionEntry[T]
}

type optionSlot[T any] *any
type optionSpan[T any] struct {
	first  *any
	length int
}

type optionEntry[T any] struct {
	once  sync.Once
	value T
}

// CachedByOptions shares values derived solely from immutable rule options.
// The lookup is independent of the Program and its autofix dependencies.
// T must be a distinct configuration type owned by the caller.
//
// A pointer keeps the backing array live and lets the common single-option
// lookup avoid boxing a slice key. Slices with the same start may differ
// in length. Callers can handle constant defaults before this lookup.
func CachedByOptions[T any](ctx RuleContext, options []any, build func() T) T {
	if len(options) == 0 || ctx.fileCache == nil || ctx.fileCache.Options == nil {
		return build()
	}
	var key any = optionSlot[T](&options[0])
	if len(options) > 1 {
		key = optionSpan[T]{&options[0], len(options)}
	}
	cache := &ctx.fileCache.Options.entries
	stored, ok := cache.Load(key)
	if !ok {
		stored, _ = cache.LoadOrStore(key, &optionEntry[T]{})
	}
	entry := stored.(*optionEntry[T]) //nolint:forcetypeassert // Both private key types include T.
	entry.once.Do(func() { entry.value = build() })
	return entry.value
}
