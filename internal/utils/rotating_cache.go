package utils

import "sync"

type rotatingEntry[K comparable, V any] struct {
	key   K
	value V
}

// RotatingCache is a bounded, lock-safe, two-generation rotating cache.
//
// Entries are stored in two disjoint maps: current and previous. Lookups hit
// current under a shared read lock; hits in previous are promoted into current
// using the originally stored key so hot entries survive generation turnover
// without retaining a caller's lookup key buffer. When current reaches
// maxPerGen entries, previous is discarded, current becomes previous, and a
// fresh current map starts — keeping total retention bounded at <= 2*maxPerGen
// in O(1) amortized time without freezing or suffering FIFO thrashing.
type RotatingCache[K comparable, V any] struct {
	mu        sync.RWMutex
	maxPerGen int
	current   map[K]rotatingEntry[K, V]
	previous  map[K]rotatingEntry[K, V]
}

// NewRotatingCache returns a RotatingCache whose active generation rotates
// once it holds maxPerGen entries (retaining at most 2*maxPerGen entries
// across current and previous generations).
func NewRotatingCache[K comparable, V any](maxPerGen int) *RotatingCache[K, V] {
	if maxPerGen <= 0 {
		panic("utils.NewRotatingCache: maxPerGen must be positive")
	}
	return &RotatingCache[K, V]{maxPerGen: maxPerGen}
}

// Get looks up key, promoting a previous-generation hit into the current
// generation so frequently accessed keys are retained across rotations.
func (c *RotatingCache[K, V]) Get(key K) (V, bool) {
	c.mu.RLock()
	if entry, ok := c.current[key]; ok {
		c.mu.RUnlock()
		return entry.value, true
	}
	_, inPrev := c.previous[key]
	c.mu.RUnlock()
	if !inPrev {
		var zero V
		return zero, false
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if entry, ok := c.current[key]; ok {
		return entry.value, true
	}
	entry, ok := c.previous[key]
	if !ok {
		var zero V
		return zero, false
	}
	// Promote using entry.key (the originally stored key) rather than the
	// caller's lookup key so a substring view into a large buffer cannot
	// replace a cloned key in map storage.
	c.insertLocked(entry.key, entry.value)
	return entry.value, true
}

// Put stores val for key in the current generation, rotating generations if
// the current generation is already at capacity.
func (c *RotatingCache[K, V]) Put(key K, val V) {
	if c.maxPerGen <= 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if entry, exists := c.current[key]; exists {
		c.current[entry.key] = rotatingEntry[K, V]{key: entry.key, value: val}
		return
	}
	c.insertLocked(key, val)
}

// LoadOrStore returns the existing value for key if present in either
// generation (promoting a previous-generation hit into current); otherwise it
// stores val in current and returns (val, false).
func (c *RotatingCache[K, V]) LoadOrStore(key K, val V) (actual V, loaded bool) {
	if c.maxPerGen <= 0 {
		return val, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if existing, ok := c.current[key]; ok {
		return existing.value, true
	}
	if existing, ok := c.previous[key]; ok {
		c.insertLocked(existing.key, existing.value)
		return existing.value, true
	}
	c.insertLocked(key, val)
	return val, false
}

// Peek returns the cached value for key without promoting or mutating cache
// generations.
func (c *RotatingCache[K, V]) Peek(key K) (V, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if entry, ok := c.current[key]; ok {
		return entry.value, true
	}
	if entry, ok := c.previous[key]; ok {
		return entry.value, true
	}
	var zero V
	return zero, false
}

// Len returns the exact number of unique entries retained across both
// generations.
func (c *RotatingCache[K, V]) Len() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return len(c.current) + len(c.previous)
}

// insertLocked inserts key -> val into current, preserving the invariant that
// current and previous are disjoint and each holds at most maxPerGen entries.
// Callers must hold c.mu.Lock and must have verified key is absent from current.
func (c *RotatingCache[K, V]) insertLocked(key K, val V) {
	if len(c.current) >= c.maxPerGen {
		c.previous = c.current
		c.current = make(map[K]rotatingEntry[K, V])
	} else if c.previous != nil {
		delete(c.previous, key)
	}
	if c.current == nil {
		c.current = make(map[K]rotatingEntry[K, V])
	}
	c.current[key] = rotatingEntry[K, V]{key: key, value: val}
}
