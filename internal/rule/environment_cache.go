package rule

import (
	"reflect"
	"sync"
	"sync/atomic"
	"unsafe"
)

// environmentCache holds immutable derived values attached directly to one
// [RuleEnvironment]. Because RuleEnvironment owns the sole reference to this
// struct, entries are garbage-collected automatically when the environment is
// dropped without global tables, weak pointers, or finalizer cleanups.
type environmentCache struct {
	entries sync.Map // key -> *environmentEntry
}

type environmentEntry struct {
	done  atomic.Bool
	once  sync.Once
	value any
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

func (c *environmentCache) getOrCreate(key any) *environmentEntry {
	if stored, ok := c.entries.Load(key); ok {
		return stored.(*environmentEntry) //nolint:forcetypeassert // Only *environmentEntry values are stored in entries.
	}
	stored, _ := c.entries.LoadOrStore(key, new(environmentEntry))
	return stored.(*environmentEntry) //nolint:forcetypeassert // Only *environmentEntry values are stored in entries.
}

func (e *environmentEntry) build(fn func() any) {
	e.once.Do(func() {
		e.value = fn()
		e.done.Store(true)
	})
}

// CachedByEnvironment returns the value stored for ctx's bound
// [RuleEnvironment] under key, calling build once across all files and
// goroutines sharing that environment.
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
	entry := env.ensureCache().getOrCreate(key)
	if !entry.done.Load() {
		entry.build(func() any { return build() })
	}
	value, _ := entry.value.(T)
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
