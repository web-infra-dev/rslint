package utils_test

import (
	"sync"
	"sync/atomic"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/plugins/import/utils"
)

// TestLazyMapBuildsOncePerKey locks in the point of the map: the first caller
// to ask for a key pays for it and every later caller gets what it built.
func TestLazyMapBuildsOncePerKey(t *testing.T) {
	t.Parallel()

	var lazy utils.LazyMap[string, *int]
	builds := 0
	build := func(value int) func() *int {
		return func() *int {
			builds++
			return &value
		}
	}

	first := lazy.Get("a", build(1))
	second := lazy.Get("a", build(2))
	other := lazy.Get("b", build(3))

	if builds != 2 {
		t.Fatalf("build ran %d times, want 2", builds)
	}
	if first != second {
		t.Fatal("the second call for one key returned a different value")
	}
	if *first != 1 || *other != 3 {
		t.Fatalf("got %d and %d, want 1 and 3", *first, *other)
	}
}

// TestLazyMapSharesOneValueUnderRacingBuilds locks in single-flight
// initialization: concurrent callers for the same missing key run build at most
// once and all receive the exact same published value.
func TestLazyMapSharesOneValueUnderRacingBuilds(t *testing.T) {
	t.Parallel()

	var lazy utils.LazyMap[int, *int]
	var counter atomic.Int64

	const callers = 64
	values := make([]*int, callers)
	start := make(chan struct{})
	var group sync.WaitGroup
	for i := range callers {
		group.Add(1)
		go func() {
			defer group.Done()
			<-start
			values[i] = lazy.Get(0, func() *int {
				value := int(counter.Add(1))
				return &value
			})
		}()
	}
	close(start)
	group.Wait()

	if got := counter.Load(); got != 1 {
		t.Fatalf("build ran %d times under racing callers, want 1", got)
	}
	for i, value := range values {
		if value != values[0] {
			t.Fatalf("caller %d got a different value than caller 0", i)
		}
	}
}

func TestLazyMapConcurrentMultiKeyLockFreeReads(t *testing.T) {
	t.Parallel()

	const (
		keys    = 32
		workers = 32
	)
	var lazy utils.LazyMap[int, *int]
	var builds [keys]atomic.Int32
	first := make([]*int, keys)

	start := make(chan struct{})
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			<-start
			for round := range 4 {
				for k := range keys {
					got := lazy.Get(k, func() *int {
						builds[k].Add(1)
						v := k*10 + 1
						return &v
					})
					if got == nil || *got != k*10+1 {
						t.Errorf("round %d key %d = %v, want %d", round, k, got, k*10+1)
					}
				}
			}
		})
	}
	close(start)
	wg.Wait()

	for k := range keys {
		if got := builds[k].Load(); got != 1 {
			t.Fatalf("builds[%d] = %d, want 1", k, got)
		}
		first[k] = lazy.Get(k, func() *int {
			t.Errorf("key %d rebuilt on warm hit", k)
			return nil
		})
		if *first[k] != k*10+1 {
			t.Fatalf("warm hit key %d = %d, want %d", k, *first[k], k*10+1)
		}
	}
}

func TestLazyMapWarmPathKeyHitZeroAllocs(t *testing.T) {
	var lazy utils.LazyMap[tspath.PathKey, *int]
	want := new(42)
	key := tspath.PathKey(string([]byte("/repo/packages/example/src/index.ts")))
	if got := lazy.Get(key, func() *int { return want }); got != want {
		t.Fatalf("initial Get = %v, want %v", got, want)
	}

	build := func() *int {
		t.Fatal("warm LazyMap.Get unexpectedly invoked build")
		return nil
	}
	allocs := testing.AllocsPerRun(1000, func() {
		if got := lazy.Get(key, build); got != want {
			t.Fatalf("warm Get = %v, want %v", got, want)
		}
	})
	if allocs != 0 {
		t.Fatalf("warm LazyMap[PathKey].Get allocated %.1f times/op, want 0", allocs)
	}
}

func TestLazyMapPanicDoesNotPoison(t *testing.T) {
	t.Parallel()

	var lazy utils.LazyMap[string, int]
	var recovered any
	func() {
		defer func() { recovered = recover() }()
		_ = lazy.Get("k", func() int { panic("lazy boom") })
	}()
	if recovered != "lazy boom" {
		t.Fatalf("recovered = %#v, want lazy boom", recovered)
	}
	if got := lazy.Get("k", func() int { return 123 }); got != 123 {
		t.Fatalf("retry after panic = %d, want 123", got)
	}
}
