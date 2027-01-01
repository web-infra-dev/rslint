// Package singleflight provides a lightweight, panic-safe single-flight
// memoization map backed by sync.Map with lock-free warm-hit reads.
package singleflight

import (
	"sync"
	"sync/atomic"
)

// Map memoizes one immutable value per key with lock-free reads on warm cache
// hits and panic-safe single-flight initialization on cache misses. Its zero
// value is ready to use.
//
// The build callback runs at most once per key for successful initialization
// even when multiple goroutines race on the same missing key, so build must
// not recursively call Get on the same Map with the same key. If build panics,
// the in-flight entry is evicted before releasing waiters so racing waiters
// and subsequent callers retry cleanly instead of observing a poisoned zero
// value.
//
// Returned values must be treated as read-only because every caller for a key
// shares the same value.
type Map[K comparable, V any] struct {
	entries sync.Map // K -> *entry[V]
}

type entry[V any] struct {
	once  sync.Once
	done  atomic.Bool
	value V
}

// Load returns the already-initialized value stored under key without
// triggering initialization or waiting for an in-flight build.
func (m *Map[K, V]) Load(key K) (V, bool) {
	if stored, ok := m.entries.Load(key); ok {
		e := stored.(*entry[V]) //nolint:forcetypeassert // Only *entry[V] values are stored in entries.
		if e.done.Load() {
			return e.value, true
		}
	}
	var zero V
	return zero, false
}

// Get returns the value stored under key, running build at most once for
// successful initialization. If build panics, the panic propagates to the
// initializing caller while the in-flight entry is evicted so racing waiters
// and future callers retry cleanly.
func (m *Map[K, V]) Get(key K, build func() V) V {
	if stored, ok := m.entries.Load(key); ok {
		e := stored.(*entry[V]) //nolint:forcetypeassert // Only *entry[V] values are stored in entries.
		if e.done.Load() {
			return e.value
		}
	}
	return m.getSlow(key, build)
}

func (m *Map[K, V]) getSlow(key K, build func() V) V {
	for {
		if stored, ok := m.entries.Load(key); ok {
			e := stored.(*entry[V]) //nolint:forcetypeassert // Only *entry[V] values are stored in entries.
			if e.done.Load() {
				return e.value
			}
			if v, ok := m.initEntry(key, e, build); ok {
				return v
			}
			continue
		}
		candidate := new(entry[V])
		actual, _ := m.entries.LoadOrStore(key, candidate)
		e := actual.(*entry[V]) //nolint:forcetypeassert // Only *entry[V] values are stored in entries.
		if v, ok := m.initEntry(key, e, build); ok {
			return v
		}
	}
}

func (m *Map[K, V]) initEntry(key K, e *entry[V], build func() V) (V, bool) {
	if !e.done.Load() {
		e.once.Do(func() {
			completed := false
			defer func() {
				if !completed {
					m.entries.CompareAndDelete(key, e)
				}
			}()
			e.value = build()
			completed = true
			e.done.Store(true)
		})
	}
	if !e.done.Load() {
		var zero V
		return zero, false
	}
	return e.value, true
}

// Range calls fn sequentially for each completed key and value present in the
// map. If fn returns false, Range stops iteration.
func (m *Map[K, V]) Range(fn func(key K, value V) bool) {
	m.entries.Range(func(rawKey, rawValue any) bool {
		e := rawValue.(*entry[V]) //nolint:forcetypeassert // Only *entry[V] values are stored in entries.
		if !e.done.Load() {
			return true
		}
		var key K
		if rawKey != nil {
			key = rawKey.(K) //nolint:forcetypeassert // Only K keys are stored in entries.
		}
		return fn(key, e.value)
	})
}
