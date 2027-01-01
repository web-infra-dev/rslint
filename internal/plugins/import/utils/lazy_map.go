package utils

import "github.com/web-infra-dev/rslint/internal/utils/singleflight"

// LazyMap memoizes one immutable value per key with lock-free reads on cache
// hits and panic-safe single-flight initialization on cache misses. Its zero
// value is ready to use.
//
// The build callback runs at most once per key for successful initialization
// even when multiple goroutines race on the same missing key, so build must
// not recursively call Get on the same map with the same key. If build panics,
// the in-flight entry is evicted so racing waiters and subsequent callers retry
// cleanly instead of observing a poisoned zero value. Returned values must be
// treated as read-only because every caller for a key shares the same value.
type LazyMap[K comparable, V any] struct {
	entries singleflight.Map[K, V]
}

// Get returns the value stored under key, running build at most once for
// successful initialization.
func (m *LazyMap[K, V]) Get(key K, build func() V) V {
	return m.entries.Get(key, build)
}
