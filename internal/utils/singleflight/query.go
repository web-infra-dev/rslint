package singleflight

import "sync"

type singleFlightPending struct {
	wg sync.WaitGroup
}

// Query coalesces concurrent lookups for the same key in cache.
// In-flight entries are stored as an unexported pending flight marker so
// concurrent callers wait until the owner publishes the final value without
// colliding with any caller result type (including *sync.WaitGroup), and a
// panicking query cleans up its flight so waiting callers retry instead of
// hanging. When cloneKey is non-nil, keys are cloned before storing to avoid
// pinning caller buffers.
func Query[K comparable, V any](cache *sync.Map, key K, cloneKey func(K) K, query func(K) V) V {
	for {
		if entry, ok := cache.Load(key); ok {
			if pending, ok := entry.(*singleFlightPending); ok {
				pending.wg.Wait()
				continue
			}
			if entry == nil {
				var zero V
				return zero
			}
			return entry.(V) //nolint:forcetypeassert // Each private map holds only pending flights and its query result type.
		}
		clonedKey := key
		if cloneKey != nil {
			clonedKey = cloneKey(key)
		}
		pending := &singleFlightPending{}
		pending.wg.Add(1)
		if _, loaded := cache.LoadOrStore(clonedKey, pending); loaded {
			continue
		}
		completed := false
		defer func() {
			if !completed {
				cache.CompareAndDelete(clonedKey, pending)
			}
			pending.wg.Done()
		}()
		value := query(clonedKey)
		cache.CompareAndSwap(clonedKey, pending, value)
		completed = true
		return value
	}
}
