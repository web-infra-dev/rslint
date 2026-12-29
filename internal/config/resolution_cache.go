package config

// cspell:ignore noinline

import (
	"sync"
	"sync/atomic"

	"github.com/microsoft/TypeScript/tsc/shim/collections"
)

// publishOnceCache publishes only completely initialized values. Every lookup,
// including a losing LoadOrStore path, invokes the stored entry's get method
// and therefore waits for the winning initializer instead of observing its slot.
type publishOnceCache[K comparable, V any] struct {
	entries collections.SyncMap[K, *publishOnceEntry[V]]
}

type publishOnceEntry[V any] struct {
	once       sync.Once
	done       atomic.Bool
	value      V
	panicValue any
	panicked   bool
	init       func() V
}

func (e *publishOnceEntry[V]) get() V {
	if !e.done.Load() {
		e.run()
	}
	if e.panicked {
		panic(e.panicValue)
	}
	return e.value
}

//go:noinline
func (e *publishOnceEntry[V]) run() {
	e.once.Do(func() {
		init := e.init
		e.init = nil
		completed := false
		defer func() {
			if !completed {
				e.panicValue = recover()
				e.panicked = true
			}
			e.done.Store(true)
		}()
		e.value = init()
		completed = true
	})
}

func (cache *publishOnceCache[K, V]) load(key K) (V, bool) {
	if actual, ok := cache.entries.Load(key); ok {
		// A stored entry may still be initializing; get waits for its
		// published result and preserves panic replay semantics.
		return actual.get(), true
	}
	var zero V
	return zero, false
}

func (cache *publishOnceCache[K, V]) getOrInit(key K, init func() V) V {
	if actual, ok := cache.entries.Load(key); ok {
		return actual.get()
	}
	return cache.getOrInitSlow(key, init)
}

//go:noinline
func (cache *publishOnceCache[K, V]) getOrInitSlow(key K, init func() V) V {
	candidate := &publishOnceEntry[V]{init: init}
	actual, _ := cache.entries.LoadOrStore(key, candidate)
	return actual.get()
}
