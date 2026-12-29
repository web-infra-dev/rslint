package config

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestPublishOnceCacheWaitsForPublishedInitializer(t *testing.T) {
	var cache publishOnceCache[string, int]
	var calls atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})
	firstResult := make(chan int, 1)
	secondResult := make(chan int, 1)

	go func() {
		firstResult <- cache.getOrInit("same", func() int {
			calls.Add(1)
			close(started)
			<-release
			return 42
		})
	}()
	<-started

	go func() {
		secondResult <- cache.getOrInit("same", func() int {
			calls.Add(1)
			return -1
		})
	}()

	select {
	case value := <-secondResult:
		t.Fatalf("reader returned %d before the published initializer completed", value)
	case <-time.After(20 * time.Millisecond):
	}

	close(release)
	if got := <-firstResult; got != 42 {
		t.Fatalf("first result = %d, want 42", got)
	}
	if got := <-secondResult; got != 42 {
		t.Fatalf("second result = %d, want the published value 42", got)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("initializer calls = %d, want 1", got)
	}
}

func TestPublishOnceCacheReplaysInitializerPanic(t *testing.T) {
	var cache publishOnceCache[string, int]
	var calls atomic.Int32
	panicValue := &struct{}{}

	for attempt := range 2 {
		var recovered any
		func() {
			defer func() {
				recovered = recover()
			}()
			cache.getOrInit("same", func() int {
				calls.Add(1)
				panic(panicValue)
			})
		}()
		if recovered != panicValue {
			t.Fatalf("attempt %d recovered %#v, want the original panic value", attempt, recovered)
		}
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("initializer calls = %d, want 1", got)
	}
}

func TestPublishOnceCacheLoadWaitsAndReplaysPanic(t *testing.T) {
	t.Run("load waits for in-flight getOrInit", func(t *testing.T) {
		var cache publishOnceCache[configTargetIdentity, int]
		key := configTargetIdentity{
			path:               "/repo/src/app.ts",
			canonicalMatchPath: "/repo/src/app.ts",
			gitPath:            "/repo/src/app.ts",
		}
		if got, ok := cache.load(key); ok || got != 0 {
			t.Fatalf("cold load = (%d, %v), want (0, false)", got, ok)
		}

		started := make(chan struct{})
		release := make(chan struct{})
		initDone := make(chan int, 1)
		loadDone := make(chan int, 1)

		go func() {
			initDone <- cache.getOrInit(key, func() int {
				close(started)
				<-release
				return 99
			})
		}()
		<-started

		go func() {
			v, ok := cache.load(key)
			if !ok {
				loadDone <- -1
				return
			}
			loadDone <- v
		}()

		select {
		case value := <-loadDone:
			t.Fatalf("load returned %d before initializer completed", value)
		case <-time.After(20 * time.Millisecond):
		}

		close(release)
		if got := <-initDone; got != 99 {
			t.Fatalf("getOrInit = %d, want 99", got)
		}
		if got := <-loadDone; got != 99 {
			t.Fatalf("load = %d, want 99", got)
		}
	})

	t.Run("load replays initializer panic", func(t *testing.T) {
		var cache publishOnceCache[configTargetIdentity, int]
		key := configTargetIdentity{path: "/repo/panic"}
		panicValue := &struct{}{}
		func() {
			defer func() { _ = recover() }()
			cache.getOrInit(key, func() int { panic(panicValue) })
		}()

		var recovered any
		func() {
			defer func() { recovered = recover() }()
			_, _ = cache.load(key)
		}()
		if recovered != panicValue {
			t.Fatalf("load recovered %#v, want original panic value", recovered)
		}
	})
}

func TestPublishOnceCacheConcurrentStructKeysAndZeroAllocLoad(t *testing.T) {
	const (
		keyCount   = 64
		goroutines = 16
	)
	var cache publishOnceCache[configTargetIdentity, int]
	keys := make([]configTargetIdentity, keyCount)
	initCalls := make([]atomic.Int32, keyCount)
	for i := range keys {
		p := fmt.Sprintf("/repo/packages/pkg-%02d/src", i)
		keys[i] = configTargetIdentity{
			path:               p,
			canonicalMatchPath: p,
			gitPath:            "",
		}
	}

	var wg sync.WaitGroup
	for g := range goroutines {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for round := range 4 {
				for i := range keyCount {
					idx := (i + worker*7 + round*3) % keyCount
					if v, ok := cache.load(keys[idx]); ok {
						if v != idx+1 {
							t.Errorf("load(%d) = %d, want %d", idx, v, idx+1)
							return
						}
						continue
					}
					v := cache.getOrInit(keys[idx], func() int {
						initCalls[idx].Add(1)
						return idx + 1
					})
					if v != idx+1 {
						t.Errorf("getOrInit(%d) = %d, want %d", idx, v, idx+1)
						return
					}
				}
			}
		}(g)
	}
	wg.Wait()

	for i := range keyCount {
		if got := initCalls[i].Load(); got != 1 {
			t.Fatalf("key %d initializer calls = %d, want 1", i, got)
		}
	}

	hitKey := keys[0]
	missKey := configTargetIdentity{path: "/repo/missing", canonicalMatchPath: "/repo/missing"}
	if allocs := testing.AllocsPerRun(100, func() {
		v, ok := cache.load(hitKey)
		if !ok || v != 1 {
			t.Fatalf("load hit = (%d, %v), want (1, true)", v, ok)
		}
	}); allocs != 0 {
		t.Fatalf("publishOnceCache.load hit allocated %v times per run, want 0", allocs)
	}
	if allocs := testing.AllocsPerRun(100, func() {
		v, ok := cache.load(missKey)
		if ok || v != 0 {
			t.Fatalf("load miss = (%d, %v), want (0, false)", v, ok)
		}
	}); allocs != 0 {
		t.Fatalf("publishOnceCache.load miss allocated %v times per run, want 0", allocs)
	}
}
