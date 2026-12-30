package rule

import (
	"reflect"
	"sync"
)

// OptionCache belongs to one prepared rule set. Providers can reuse the
// options backing arrays after releasing a plan, even with the same environment.
type OptionCache struct {
	byType sync.Map // reflect.Type -> *sync.Map (*any or optionSpan -> *optionEntry)
}

type optionSpan struct {
	first  *any
	length int
}

type optionEntry struct {
	length int
	once   sync.Once
	value  any
}

func (c *OptionCache) entryFor(typ reflect.Type, options []any) *optionEntry {
	bucketVal, ok := c.byType.Load(typ)
	if !ok {
		bucketVal, _ = c.byType.LoadOrStore(typ, new(sync.Map))
	}
	bucket := bucketVal.(*sync.Map) //nolint:forcetypeassert // Only *sync.Map values are stored in byType.
	slot := &options[0]
	stored, ok := bucket.Load(slot)
	if !ok {
		stored, _ = bucket.LoadOrStore(slot, &optionEntry{length: len(options)})
	}
	entry := stored.(*optionEntry) //nolint:forcetypeassert // Only *optionEntry values are stored in bucket.
	if entry.length != len(options) {
		span := optionSpan{first: slot, length: len(options)}
		stored, ok = bucket.Load(span)
		if !ok {
			stored, _ = bucket.LoadOrStore(span, &optionEntry{length: len(options)})
		}
		entry = stored.(*optionEntry) //nolint:forcetypeassert // Only *optionEntry values are stored in bucket.
	}
	return entry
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
	entry := ctx.fileCache.Options.entryFor(reflect.TypeFor[T](), options)
	entry.once.Do(func() { entry.value = build() })
	value, _ := entry.value.(T)
	return value
}
