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

const (
	entryPending uint32 = iota
	entryCached
	entryUncached
)

type entry[V any] struct {
	once  sync.Once
	state atomic.Uint32
	value V
}

// Load returns the already-cached value stored under key without triggering
// initialization or waiting for an in-flight build. Entries that are still
// pending or finished without caching via [Map.GetIf] are never returned.
func (m *Map[K, V]) Load(key K) (V, bool) {
	if stored, ok := m.entries.Load(key); ok {
		e := stored.(*entry[V]) //nolint:forcetypeassert // Only *entry[V] values are stored in entries.
		if e.state.Load() == entryCached {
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
	var existing *entry[V]
	if stored, ok := m.entries.Load(key); ok {
		e := stored.(*entry[V]) //nolint:forcetypeassert // Only *entry[V] values are stored in entries.
		if e.state.Load() == entryCached {
			return e.value
		}
		existing = e
	}
	return m.getSlow(key, existing, build)
}

// GetIf returns the cached value stored under key, or runs build in
// single-flight mode to compute (value, keep). If keep is true, value is
// committed to the map and returned with ok=true. If keep is false, the
// in-flight entry is evicted before releasing waiters: concurrent callers
// coalesced onto the same build receive (value, false) without re-running
// build, while [Map.Load], [Map.Range], and subsequent callers never observe
// the uncached entry and will retry build. If build panics, the in-flight
// entry is evicted and waking waiters retry cleanly.
func (m *Map[K, V]) GetIf(key K, build func() (value V, keep bool)) (V, bool) {
	var existing *entry[V]
	if stored, ok := m.entries.Load(key); ok {
		e := stored.(*entry[V]) //nolint:forcetypeassert // Only *entry[V] values are stored in entries.
		if e.state.Load() == entryCached {
			return e.value, true
		}
		existing = e
	}
	return m.getIfSlow(key, existing, build)
}

func (m *Map[K, V]) getSlow(key K, existing *entry[V], build func() V) V {
	e := existing
	for {
		if e == nil {
			candidate := new(entry[V])
			actual, _ := m.entries.LoadOrStore(key, candidate)
			e = actual.(*entry[V]) //nolint:forcetypeassert // Only *entry[V] values are stored in entries.
		}
		if v, ok := m.initEntry(key, e, build); ok {
			return v
		}
		if stored, ok := m.entries.Load(key); ok {
			e = stored.(*entry[V]) //nolint:forcetypeassert // Only *entry[V] values are stored in entries.
			if e.state.Load() == entryCached {
				return e.value
			}
		} else {
			e = nil
		}
	}
}

func (m *Map[K, V]) initEntry(key K, e *entry[V], build func() V) (V, bool) {
	if e.state.Load() == entryPending {
		e.once.Do(func() {
			defer func() {
				if e.state.Load() == entryPending {
					m.entries.CompareAndDelete(key, e)
				}
			}()
			e.value = build()
			e.state.Store(entryCached)
		})
	}
	if e.state.Load() != entryCached {
		var zero V
		return zero, false
	}
	return e.value, true
}

func (m *Map[K, V]) getIfSlow(key K, existing *entry[V], build func() (value V, keep bool)) (V, bool) {
	e := existing
	for {
		if e == nil {
			candidate := new(entry[V])
			actual, _ := m.entries.LoadOrStore(key, candidate)
			e = actual.(*entry[V]) //nolint:forcetypeassert // Only *entry[V] values are stored in entries.
		}
		if v, kept, done := m.initEntryIf(key, e, build); done {
			return v, kept
		}
		if stored, ok := m.entries.Load(key); ok {
			e = stored.(*entry[V]) //nolint:forcetypeassert // Only *entry[V] values are stored in entries.
		} else {
			e = nil
		}
	}
}

func (m *Map[K, V]) initEntryIf(key K, e *entry[V], build func() (value V, keep bool)) (v V, kept bool, done bool) {
	state := e.state.Load()
	if state == entryPending {
		e.once.Do(func() {
			defer func() {
				if e.state.Load() == entryPending {
					m.entries.CompareAndDelete(key, e)
				}
			}()
			val, keep := build()
			e.value = val
			if keep {
				e.state.Store(entryCached)
			} else {
				m.entries.CompareAndDelete(key, e)
				e.state.Store(entryUncached)
			}
		})
		state = e.state.Load()
	}
	switch state {
	case entryCached:
		return e.value, true, true
	case entryUncached:
		return e.value, false, true
	default:
		var zero V
		return zero, false, false
	}
}

// Range calls fn sequentially for each cached key and value present in the
// map. Pending entries and uncached [Map.GetIf] entries are skipped. If fn
// returns false, Range stops iteration.
func (m *Map[K, V]) Range(fn func(key K, value V) bool) {
	m.entries.Range(func(rawKey, rawValue any) bool {
		e := rawValue.(*entry[V]) //nolint:forcetypeassert // Only *entry[V] values are stored in entries.
		if e.state.Load() != entryCached {
			return true
		}
		var key K
		if rawKey != nil {
			key = rawKey.(K) //nolint:forcetypeassert // Only K keys are stored in entries.
		}
		return fn(key, e.value)
	})
}
