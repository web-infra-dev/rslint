package rule

import (
	"reflect"
	"sync"
	"sync/atomic"
	"unsafe"

	"github.com/web-infra-dev/rslint/internal/utils/singleflight"
)

// environmentCache holds immutable derived values attached directly to one
// [RuleEnvironment]. Because RuleEnvironment owns the sole reference to this
// struct, entries are garbage-collected automatically when the environment is
// dropped without global tables, weak pointers, or finalizer cleanups.
type environmentCache struct {
	entries singleflight.Map[any, any]
}

func (e *RuleEnvironment) ensureCache() *environmentCache {
	if ptr := atomic.LoadPointer(&e.cache); ptr != nil {
		return (*environmentCache)(ptr)
	}
	fresh := new(environmentCache)
	if atomic.CompareAndSwapPointer(&e.cache, nil, unsafe.Pointer(fresh)) {
		return fresh
	}
	return (*environmentCache)(atomic.LoadPointer(&e.cache))
}

// CachedByEnvironment returns the value stored for ctx's bound
// [RuleEnvironment] under key, calling build once across all files and
// goroutines sharing that environment. If build panics, the in-flight entry is
// evicted so racing waiters and subsequent callers retry cleanly instead of
// observing a poisoned zero value.
//
// Unlike [program.CachedByEnvironment], lookup never calls ProgramBinding or
// observes Program, so it preserves autofix cache purity for checker-free
// rules. Cached entries live directly on the [RuleEnvironment] and are
// reclaimed automatically when the environment is garbage-collected.
//
// A context with no bound environment calls build directly on every request.
// Callers must use an unexported comparable key type owned by their package
// and ensure values depend solely on the immutable [RuleEnvironment] (never
// on Program, RuleContext, SourceFile, or rule-specific options).
func CachedByEnvironment[T any](ctx RuleContext, key any, build func() T) T {
	env := ctx.Environment()
	if env == nil {
		return build()
	}
	cache := env.ensureCache()
	if stored, ok := cache.entries.Load(key); ok {
		value, _ := stored.(T)
		return value
	}
	stored := cache.entries.Get(key, func() any { return build() })
	value, _ := stored.(T)
	return value
}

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
	done   atomic.Bool
	value  any
}

func (c *OptionCache) entryFor(typ reflect.Type, options []any) (*sync.Map, *optionEntry, bool) {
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
		return bucket, stored.(*optionEntry), true //nolint:forcetypeassert // Only *optionEntry values are stored in bucket.
	}
	return bucket, entry, false
}

// CachedByOptions shares values derived solely from immutable rule options.
// The lookup is independent of the Program and its autofix dependencies.
// T must be a distinct configuration type owned by the caller.
//
// A pointer keeps the backing array live and lets every option slice length
// avoid boxing a slice key in the common case where one backing array is only
// used with one length. Slices sharing &options[0] with a different length
// deterministically fall back to optionSpan. Callers can handle constant
// defaults before this lookup. If build panics, the in-flight entry is evicted
// so racing waiters and subsequent callers retry cleanly.
func CachedByOptions[T any](ctx RuleContext, options []any, build func() T) T {
	if len(options) == 0 || ctx.fileCache == nil || ctx.fileCache.Options == nil {
		return build()
	}
	typ := reflect.TypeFor[T]()
	for {
		bucket, entry, usedSpan := ctx.fileCache.Options.entryFor(typ, options)
		if !entry.done.Load() {
			entry.once.Do(func() {
				completed := false
				defer func() {
					if !completed {
						if usedSpan {
							bucket.CompareAndDelete(optionSpan{first: &options[0], length: len(options)}, entry)
						} else {
							// Keep the primary slot's length pinned so secondary lengths
							// sharing &options[0] continue routing to their optionSpan entries.
							bucket.CompareAndSwap(&options[0], entry, &optionEntry{length: entry.length})
						}
					}
				}()
				entry.value = build()
				completed = true
				entry.done.Store(true)
			})
			if !entry.done.Load() {
				continue
			}
		}
		value, _ := entry.value.(T)
		return value
	}
}
