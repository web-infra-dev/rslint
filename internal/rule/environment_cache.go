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
	length int
	once   sync.Once
	value  T
}

// CachedByOptions shares values derived solely from immutable rule options.
// The lookup is independent of the Program and its autofix dependencies.
// T must be a distinct configuration type owned by the caller.
//
// A pointer keeps the backing array live and lets every option slice length
// avoid boxing a slice key in the common case where one backing array is only
// used with one length. Slices sharing &options[0] with a different length
// deterministically fall back to optionSpan. Callers can handle constant
// defaults before this lookup.
func CachedByOptions[T any](ctx RuleContext, options []any, build func() T) T {
	if len(options) == 0 || ctx.fileCache == nil || ctx.fileCache.Options == nil {
		return build()
	}
	cache := &ctx.fileCache.Options.entries
	slot := optionSlot[T](&options[0])
	stored, ok := cache.Load(slot)
	if !ok {
		stored, _ = cache.LoadOrStore(slot, &optionEntry[T]{length: len(options)})
	}
	entry := stored.(*optionEntry[T]) //nolint:forcetypeassert // Both private key types include T.
	if entry.length != len(options) {
		span := optionSpan[T]{first: &options[0], length: len(options)}
		stored, ok = cache.Load(span)
		if !ok {
			stored, _ = cache.LoadOrStore(span, &optionEntry[T]{length: len(options)})
		}
		entry = stored.(*optionEntry[T]) //nolint:forcetypeassert // Both private key types include T.
	}
	entry.once.Do(func() { entry.value = build() })
	return entry.value
}
