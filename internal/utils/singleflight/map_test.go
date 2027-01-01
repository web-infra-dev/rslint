package singleflight

import (
	"sync"
	"sync/atomic"
	"testing"
)

func TestMapSingleFlightAndZeroValues(t *testing.T) {
	t.Parallel()

	var m Map[string, *int]
	if got, ok := m.Load("missing"); ok || got != nil {
		t.Fatalf("Load(missing) = (%v, %v), want (nil, false)", got, ok)
	}

	var calls atomic.Int32
	const workers = 32
	results := make([]*int, workers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range workers {
		wg.Go(func() {
			<-start
			results[i] = m.Get("shared", func() *int {
				n := int(calls.Add(1))
				return &n
			})
		})
	}
	close(start)
	wg.Wait()

	if got := calls.Load(); got != 1 {
		t.Fatalf("build ran %d times under racing callers, want 1", got)
	}
	for i := 1; i < workers; i++ {
		if results[i] != results[0] {
			t.Fatalf("worker %d observed distinct pointer", i)
		}
	}
	if loaded, ok := m.Load("shared"); !ok || loaded != results[0] {
		t.Fatalf("Load(shared) = (%v, %v), want (%v, true)", loaded, ok, results[0])
	}

	// Nil/zero values returned cleanly must still be cached (build runs once).
	var nilCalls int
	for range 3 {
		if got := m.Get("nil", func() *int {
			nilCalls++
			return nil
		}); got != nil {
			t.Fatalf("Get(nil) = %v, want nil", got)
		}
	}
	if nilCalls != 1 {
		t.Fatalf("nil value build ran %d times, want 1", nilCalls)
	}

	visited := map[string]bool{}
	m.Range(func(k string, _ *int) bool {
		visited[k] = true
		return true
	})
	if !visited["shared"] || !visited["nil"] || len(visited) != 2 {
		t.Fatalf("Range visited %v, want shared and nil", visited)
	}
}

func TestMapPanicEvictsAndRetriesWithoutPoisoning(t *testing.T) {
	t.Parallel()

	t.Run("sequential retry after panic", func(t *testing.T) {
		t.Parallel()
		var m Map[string, int]
		var calls int
		var recovered any
		func() {
			defer func() { recovered = recover() }()
			_ = m.Get("k", func() int {
				calls++
				panic("transient boom")
			})
		}()
		if recovered != "transient boom" {
			t.Fatalf("recovered = %#v, want transient boom", recovered)
		}
		if got, ok := m.Load("k"); ok || got != 0 {
			t.Fatalf("panicked entry must be evicted: Load = (%d, %v)", got, ok)
		}
		got := m.Get("k", func() int {
			calls++
			return 42
		})
		if got != 42 || calls != 2 {
			t.Fatalf("retry after panic got (%d, calls=%d), want (42, calls=2)", got, calls)
		}
		if cached := m.Get("k", func() int {
			calls++
			return -1
		}); cached != 42 || calls != 2 {
			t.Fatalf("warm hit got (%d, calls=%d), want (42, calls=2)", cached, calls)
		}
	})

	t.Run("panic(nil) evicts cleanly", func(t *testing.T) {
		t.Parallel()
		var m Map[string, int]
		triggerPanic := func(v any) int { panic(v) }
		var recovered any
		func() {
			defer func() { recovered = recover() }()
			_ = m.Get("k", func() int { return triggerPanic(nil) })
		}()
		if recovered == nil {
			t.Fatal("expected non-nil PanicNilError recovery")
		}
		if got := m.Get("k", func() int { return 7 }); got != 7 {
			t.Fatalf("retry after panic(nil) = %d, want 7", got)
		}
	})

	t.Run("concurrent waiters retry cleanly after winner panics", func(t *testing.T) {
		t.Parallel()
		var m Map[string, int]
		started := make(chan struct{})
		release := make(chan struct{})
		var panics atomic.Int32
		var successes atomic.Int32

		const waiters = 16
		results := make([]int, waiters)
		var wg sync.WaitGroup

		wg.Go(func() {
			defer func() {
				if r := recover(); r != nil {
					panics.Add(1)
				}
			}()
			_ = m.Get("race", func() int {
				close(started)
				<-release
				panic("winner boom")
			})
		})
		<-started

		// Launch waiters while the winner is still inside once.Do.
		waitersReady := make(chan struct{})
		var entered atomic.Int32
		for i := range waiters {
			wg.Go(func() {
				if entered.Add(1) == waiters {
					close(waitersReady)
				}
				results[i] = m.Get("race", func() int {
					successes.Add(1)
					return 99
				})
			})
		}
		<-waitersReady
		close(release)
		wg.Wait()

		if got := panics.Load(); got != 1 {
			t.Fatalf("panics = %d, want 1", got)
		}
		if got := successes.Load(); got != 1 {
			t.Fatalf("successful fallback builds = %d, want 1", got)
		}
		for i, v := range results {
			if v != 99 {
				t.Fatalf("waiter %d observed %d, want 99 (no zero-value poisoning)", i, v)
			}
		}
	})
}

func TestMapWarmHitZeroAllocs(t *testing.T) {
	t.Run("string key", func(t *testing.T) {
		var m Map[string, *int]
		want := new(42)
		key := string([]byte("/repo/src/index.ts"))
		if got := m.Get(key, func() *int { return want }); got != want {
			t.Fatalf("init Get = %v, want %v", got, want)
		}
		if allocs := testing.AllocsPerRun(100, func() {
			if got := m.Get(key, func() *int { return nil }); got != want {
				t.Fatal("warm Get mismatch")
			}
		}); allocs != 0 {
			t.Fatalf("warm Map[string, *int].Get allocated %v times/op, want 0", allocs)
		}
		if allocs := testing.AllocsPerRun(100, func() {
			if got, ok := m.GetIf(key, func() (*int, bool) { return nil, false }); !ok || got != want {
				t.Fatal("warm GetIf mismatch")
			}
		}); allocs != 0 {
			t.Fatalf("warm Map[string, *int].GetIf allocated %v times/op, want 0", allocs)
		}
		if allocs := testing.AllocsPerRun(100, func() {
			if got, ok := m.Load(key); !ok || got != want {
				t.Fatal("warm Load mismatch")
			}
		}); allocs != 0 {
			t.Fatalf("warm Map[string, *int].Load allocated %v times/op, want 0", allocs)
		}
	})

	t.Run("named string key", func(t *testing.T) {
		type pathKey string
		var m Map[pathKey, *int]
		want := new(42)
		key := pathKey(string([]byte("/repo/packages/example/src/index.ts")))
		if got := m.Get(key, func() *int { return want }); got != want {
			t.Fatalf("init Get = %v, want %v", got, want)
		}
		if allocs := testing.AllocsPerRun(100, func() {
			if got := m.Get(key, func() *int { return nil }); got != want {
				t.Fatal("warm Get mismatch")
			}
		}); allocs != 0 {
			t.Fatalf("warm Map[pathKey, *int].Get allocated %v times/op, want 0", allocs)
		}
	})

	t.Run("struct key", func(t *testing.T) {
		type structKey struct {
			path, cond string
			a, b       bool
		}
		var m Map[structKey, *int]
		want := new(99)
		key := structKey{
			path: string([]byte("/repo/node_modules/dep/package.json")),
			cond: `["node","import"]`,
			a:    true,
			b:    false,
		}
		if got, ok := m.GetIf(key, func() (*int, bool) { return want, true }); !ok || got != want {
			t.Fatalf("init GetIf = (%v, %v), want (%v, true)", got, ok, want)
		}
		if allocs := testing.AllocsPerRun(100, func() {
			if got := m.Get(key, func() *int { return nil }); got != want {
				t.Fatal("warm Get mismatch")
			}
		}); allocs != 0 {
			t.Fatalf("warm Map[structKey, *int].Get allocated %v times/op, want 0", allocs)
		}
		if allocs := testing.AllocsPerRun(100, func() {
			if got, ok := m.GetIf(key, func() (*int, bool) { return nil, false }); !ok || got != want {
				t.Fatal("warm GetIf mismatch")
			}
		}); allocs != 0 {
			t.Fatalf("warm Map[structKey, *int].GetIf allocated %v times/op, want 0", allocs)
		}
		if allocs := testing.AllocsPerRun(100, func() {
			if got, ok := m.Load(key); !ok || got != want {
				t.Fatal("warm Load mismatch")
			}
		}); allocs != 0 {
			t.Fatalf("warm Map[structKey, *int].Load allocated %v times/op, want 0", allocs)
		}
	})

	t.Run("empty struct key via any", func(t *testing.T) {
		type k struct{}
		var m Map[any, any]
		want := new(7)
		if got := m.Get(k{}, func() any { return want }); got != want {
			t.Fatalf("init Get = %v, want %v", got, want)
		}
		if allocs := testing.AllocsPerRun(100, func() {
			if got, ok := m.Load(k{}); !ok || got != want {
				t.Fatal("warm Load mismatch")
			}
		}); allocs != 0 {
			t.Fatalf("warm Map[any, any].Load allocated %v times/op, want 0", allocs)
		}
	})
}

func TestMapGetIfCachedAndUncachedCoalescing(t *testing.T) {
	t.Parallel()

	var m Map[string, int]

	// 1. Concurrent !keep callers coalesce onto a single build and all observe
	// (val, false), while the map remains empty for subsequent retries.
	const workers = 32
	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	var wg sync.WaitGroup
	vals := make([]int, workers)
	kept := make([]bool, workers)

	wg.Go(func() {
		vals[0], kept[0] = m.GetIf("transient", func() (int, bool) {
			calls.Add(1)
			close(started)
			<-release
			return -1, false
		})
	})
	<-started

	var entered atomic.Int32
	ready := make(chan struct{})
	for i := 1; i < workers; i++ {
		wg.Go(func() {
			stored, ok := m.entries.Load("transient")
			if entered.Add(1) == workers-1 {
				close(ready)
			}
			if !ok {
				t.Errorf("worker %d did not observe pending entry", i)
				return
			}
			existing := stored.(*entry[int])
			vals[i], kept[i] = m.getIfSlow("transient", existing, func() (int, bool) {
				calls.Add(1)
				return -2, false
			})
		})
	}
	<-ready
	close(release)
	wg.Wait()

	if got := calls.Load(); got != 1 {
		t.Fatalf("coalesced !keep build ran %d times, want 1", got)
	}
	for i := range workers {
		if vals[i] != -1 || kept[i] {
			t.Fatalf("worker %d got (%d, %v), want (-1, false)", i, vals[i], kept[i])
		}
	}
	if v, ok := m.Load("transient"); ok || v != 0 {
		t.Fatalf("Load after !keep = (%d, %v), want (0, false)", v, ok)
	}
	m.Range(func(k string, v int) bool {
		t.Fatalf("Range unexpectedly visited (%q, %d) after !keep", k, v)
		return false
	})

	// 2. Subsequent GetIf retries and commits when keep=true.
	if v, ok := m.GetIf("transient", func() (int, bool) {
		calls.Add(1)
		return 77, true
	}); !ok || v != 77 {
		t.Fatalf("retry GetIf = (%d, %v), want (77, true)", v, ok)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("calls after retry = %d, want 2", got)
	}
	// Warm hit returns cached value without invoking build.
	if v, ok := m.GetIf("transient", func() (int, bool) {
		t.Fatal("warm GetIf unexpectedly invoked build")
		return -99, false
	}); !ok || v != 77 {
		t.Fatalf("warm GetIf = (%d, %v), want (77, true)", v, ok)
	}
	if v, ok := m.Load("transient"); !ok || v != 77 {
		t.Fatalf("Load after commit = (%d, %v), want (77, true)", v, ok)
	}
}

func TestMapGetIfConcurrentLoadAndRangeNeverObserveUncached(t *testing.T) {
	t.Parallel()

	var m Map[string, int]
	var stop atomic.Bool
	var wg sync.WaitGroup

	// Concurrent Load and Range readers must never observe an uncached !keep entry.
	for range 4 {
		wg.Go(func() {
			for !stop.Load() {
				if v, ok := m.Load("ephemeral"); ok {
					t.Errorf("Load observed uncached !keep value: %d", v)
					return
				}
				m.Range(func(k string, v int) bool {
					if k == "ephemeral" {
						t.Errorf("Range observed uncached !keep value: %d", v)
						return false
					}
					return true
				})
			}
		})
	}

	// Concurrent GetIf writers repeatedly racing with !keep.
	var writers sync.WaitGroup
	for range 4 {
		writers.Go(func() {
			for range 200 {
				v, ok := m.GetIf("ephemeral", func() (int, bool) {
					return -999, false
				})
				if ok || v != -999 {
					t.Errorf("GetIf(!keep) = (%d, %v), want (-999, false)", v, ok)
					return
				}
			}
		})
	}
	writers.Wait()
	stop.Store(true)
	wg.Wait()

	// Final commit becomes visible cleanly.
	if v, ok := m.GetIf("ephemeral", func() (int, bool) { return 42, true }); !ok || v != 42 {
		t.Fatalf("final commit GetIf = (%d, %v), want (42, true)", v, ok)
	}
	if v, ok := m.Load("ephemeral"); !ok || v != 42 {
		t.Fatalf("Load after final commit = (%d, %v), want (42, true)", v, ok)
	}
}

func TestMapGetIfPanicEvictsAndWaitersRetry(t *testing.T) {
	t.Parallel()

	t.Run("sequential retry and panic(nil)", func(t *testing.T) {
		t.Parallel()
		var m Map[string, int]
		triggerPanic := func(v any) (int, bool) { panic(v) }
		var recovered any
		func() {
			defer func() { recovered = recover() }()
			_, _ = m.GetIf("k", func() (int, bool) { return triggerPanic(nil) })
		}()
		if recovered == nil {
			t.Fatal("expected non-nil PanicNilError recovery")
		}
		if v, ok := m.Load("k"); ok || v != 0 {
			t.Fatalf("panicked entry must be evicted: Load = (%d, %v)", v, ok)
		}
		if v, ok := m.GetIf("k", func() (int, bool) { return 5, false }); ok || v != 5 {
			t.Fatalf("retry !keep = (%d, %v), want (5, false)", v, ok)
		}
		if v, ok := m.GetIf("k", func() (int, bool) { return 9, true }); !ok || v != 9 {
			t.Fatalf("retry keep = (%d, %v), want (9, true)", v, ok)
		}
	})

	t.Run("concurrent waiters retry cleanly after winner panics", func(t *testing.T) {
		t.Parallel()
		var m Map[string, int]
		started := make(chan struct{})
		release := make(chan struct{})
		var panics atomic.Int32
		var successes atomic.Int32

		const waiters = 16
		vals := make([]int, waiters)
		kept := make([]bool, waiters)
		var wg sync.WaitGroup

		wg.Go(func() {
			defer func() {
				if r := recover(); r != nil {
					panics.Add(1)
				}
			}()
			_, _ = m.GetIf("race", func() (int, bool) {
				close(started)
				<-release
				panic("GetIf winner boom")
			})
		})
		<-started

		var entered atomic.Int32
		ready := make(chan struct{})
		for i := range waiters {
			wg.Go(func() {
				if entered.Add(1) == waiters {
					close(ready)
				}
				vals[i], kept[i] = m.GetIf("race", func() (int, bool) {
					successes.Add(1)
					return 99, true
				})
			})
		}
		<-ready
		close(release)
		wg.Wait()

		if got := panics.Load(); got != 1 {
			t.Fatalf("panics = %d, want 1", got)
		}
		if got := successes.Load(); got != 1 {
			t.Fatalf("fallback builds = %d, want 1", got)
		}
		for i := range waiters {
			if vals[i] != 99 || !kept[i] {
				t.Fatalf("waiter %d got (%d, %v), want (99, true)", i, vals[i], kept[i])
			}
		}
	})
}

func TestMapGetIfNilInterfaceKey(t *testing.T) {
	t.Parallel()

	var m Map[any, int]
	if v, ok := m.GetIf(nil, func() (int, bool) { return 11, false }); ok || v != 11 {
		t.Fatalf("GetIf(nil, !keep) = (%d, %v), want (11, false)", v, ok)
	}
	if v, ok := m.Load(nil); ok || v != 0 {
		t.Fatalf("Load(nil) after !keep = (%d, %v), want (0, false)", v, ok)
	}
	m.Range(func(k any, v int) bool {
		t.Fatalf("Range visited (%v, %d) after !keep", k, v)
		return false
	})

	if v, ok := m.GetIf(nil, func() (int, bool) { return 42, true }); !ok || v != 42 {
		t.Fatalf("GetIf(nil, keep) = (%d, %v), want (42, true)", v, ok)
	}
	if v, ok := m.Load(nil); !ok || v != 42 {
		t.Fatalf("Load(nil) after keep = (%d, %v), want (42, true)", v, ok)
	}
	var seenNil bool
	var seenVal int
	m.Range(func(k any, v int) bool {
		if k == nil {
			seenNil = true
			seenVal = v
		}
		return true
	})
	if !seenNil || seenVal != 42 {
		t.Fatalf("Range saw nil=%v val=%d, want true and 42", seenNil, seenVal)
	}
}

func TestMapGetRetriesAfterRacingGetIfUncached(t *testing.T) {
	t.Parallel()

	var m Map[string, int]
	started := make(chan struct{})
	release := make(chan struct{})

	var wg sync.WaitGroup
	var getIfVal int
	var getIfOK bool
	wg.Go(func() {
		getIfVal, getIfOK = m.GetIf("k", func() (int, bool) {
			close(started)
			<-release
			return -1, false
		})
	})
	<-started

	var getVal int
	getReady := make(chan struct{})
	wg.Go(func() {
		close(getReady)
		getVal = m.Get("k", func() int { return 88 })
	})
	<-getReady
	close(release)
	wg.Wait()

	if getIfVal != -1 || getIfOK {
		t.Fatalf("GetIf got (%d, %v), want (-1, false)", getIfVal, getIfOK)
	}
	if getVal != 88 {
		t.Fatalf("Get got %d, want 88", getVal)
	}
	if v, ok := m.Load("k"); !ok || v != 88 {
		t.Fatalf("Load after Get = (%d, %v), want (88, true)", v, ok)
	}
}

func TestMapRangeNilInterfaceKey(t *testing.T) {
	t.Parallel()

	var m Map[any, int]
	if got := m.Get(nil, func() int { return 42 }); got != 42 {
		t.Fatalf("Get(nil) = %d, want 42", got)
	}
	if got, ok := m.Load(nil); !ok || got != 42 {
		t.Fatalf("Load(nil) = (%d, %v), want (42, true)", got, ok)
	}
	var seenNil bool
	var seenVal int
	m.Range(func(k any, v int) bool {
		if k == nil {
			seenNil = true
			seenVal = v
		}
		return true
	})
	if !seenNil || seenVal != 42 {
		t.Fatalf("Range saw nil=%v val=%d, want true and 42", seenNil, seenVal)
	}
}

func BenchmarkMapWarmHit(b *testing.B) {
	var m Map[string, *int]
	want := new(42)
	const key = "/repo/packages/app/src/index.ts"
	_ = m.Get(key, func() *int { return want })

	b.Run("Get", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if m.Get(key, func() *int { return nil }) != want {
				b.Fatal("mismatch")
			}
		}
	})
	b.Run("Load", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if got, ok := m.Load(key); !ok || got != want {
				b.Fatal("mismatch")
			}
		}
	})
	b.Run("Get_Parallel", func(b *testing.B) {
		b.ReportAllocs()
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				if m.Get(key, func() *int { return nil }) != want {
					b.Fatal("mismatch")
				}
			}
		})
	})
}
