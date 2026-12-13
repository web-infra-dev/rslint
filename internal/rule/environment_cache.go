package rule

import "sync"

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
