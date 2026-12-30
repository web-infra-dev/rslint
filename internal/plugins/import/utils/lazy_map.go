package utils

import (
	"sync"
	"sync/atomic"
)

// LazyMap memoizes one immutable value per key with lock-free reads on cache
// hits and single-flight initialization on cache misses. Its zero value is
// ready to use.
//
// The build callback runs at most once per key even when multiple goroutines
// race on the same missing key, so build must not recursively call Get on the
// same map with the same key. Returned values must be treated as read-only
// because every caller for a key shares the same value.
type LazyMap[K comparable, V any] struct {
	values sync.Map // K -> *lazyEntry
}

type lazyEntry struct {
	once  sync.Once
	done  atomic.Bool
	value any
}

func getOrCreateLazyEntry[K comparable](values *sync.Map, key K) *lazyEntry {
	if stored, ok := values.Load(key); ok {
		entry, _ := stored.(*lazyEntry)
		return entry
	}
	candidate := &lazyEntry{}
	actual, _ := values.LoadOrStore(key, candidate)
	entry, _ := actual.(*lazyEntry)
	return entry
}

func buildLazyEntry(entry *lazyEntry, build func() any) {
	entry.once.Do(func() {
		entry.value = build()
		entry.done.Store(true)
	})
}

// Get returns the value stored under key, running build at most once for the
// first caller to ask for it.
func (m *LazyMap[K, V]) Get(key K, build func() V) V {
	entry := getOrCreateLazyEntry(&m.values, key)
	if !entry.done.Load() {
		buildLazyEntry(entry, func() any { return build() })
	}
	value, _ := entry.value.(V)
	return value
}
