package config

// cspell:ignore noinline

import (
	"sync"

	"github.com/microsoft/TypeScript/tsc/shim/collections"
)

// publishOnceCache publishes only completely initialized values. Every lookup,
// including a losing LoadOrStore path, invokes the stored sync.OnceValue and
// therefore waits for the winning initializer instead of observing its slot.
type publishOnceCache[K comparable, V any] struct {
	entries collections.SyncMap[K, *publishOnceEntry[V]]
}

type publishOnceEntry[V any] struct {
	value func() V
}

func (cache *publishOnceCache[K, V]) load(key K) (V, bool) {
	if actual, ok := cache.entries.Load(key); ok {
		// A stored entry may still be initializing; OnceValue waits for its
		// published result and preserves panic replay semantics.
		return actual.value(), true
	}
	var zero V
	return zero, false
}

func (cache *publishOnceCache[K, V]) getOrInit(key K, init func() V) V {
	if actual, ok := cache.entries.Load(key); ok {
		return actual.value()
	}
	return cache.getOrInitSlow(key, init)
}

//go:noinline
func (cache *publishOnceCache[K, V]) getOrInitSlow(key K, init func() V) V {
	candidate := &publishOnceEntry[V]{value: sync.OnceValue(init)}
	actual, _ := cache.entries.LoadOrStore(key, candidate)
	return actual.value()
}
