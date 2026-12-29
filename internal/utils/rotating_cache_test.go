package utils

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"unsafe"
)

func TestRotatingCacheRotationPromotionAndEviction(t *testing.T) {
	cache := NewRotatingCache[string, int](3)

	// Fill generation 1: {a, b, c} in current.
	cache.Put("a", 1)
	cache.Put("b", 2)
	cache.Put("c", 3)
	if got := cache.Len(); got != 3 {
		t.Fatalf("Len after filling gen1 = %d, want 3", got)
	}

	// Inserting "d" rotates {a, b, c} -> previous and places "d" in current.
	cache.Put("d", 4)
	if got := cache.Len(); got != 4 {
		t.Fatalf("Len after first rotation = %d, want 4", got)
	}

	// Promote "a" from previous into current via Get.
	if got, ok := cache.Get("a"); !ok || got != 1 {
		t.Fatalf("Get(a) = (%d, %v), want (1, true)", got, ok)
	}
	// Promoting must keep current and previous disjoint (no double counting).
	if got := cache.Len(); got != 4 {
		t.Fatalf("Len after promoting a = %d, want 4", got)
	}

	// Fill current to maxPerGen (d, a, e), then insert f to trigger rotation #2.
	// Old previous ({b, c}) is dropped; {d, a, e} becomes previous; {f} is current.
	cache.Put("e", 5)
	cache.Put("f", 6)
	if got := cache.Len(); got != 4 {
		t.Fatalf("Len after second rotation = %d, want 4", got)
	}

	// Cold entries b and c were evicted; hot entry a survived rotation.
	if _, ok := cache.Peek("b"); ok {
		t.Fatal("cold key b was not evicted after two generations")
	}
	if _, ok := cache.Peek("c"); ok {
		t.Fatal("cold key c was not evicted after two generations")
	}
	for key, want := range map[string]int{"a": 1, "d": 4, "e": 5, "f": 6} {
		if got, ok := cache.Peek(key); !ok || got != want {
			t.Fatalf("Peek(%q) = (%d, %v), want (%d, true)", key, got, ok, want)
		}
	}

	// Promoting from previous when current is full must rotate before inserting
	// so neither generation exceeds maxPerGen.
	cache.Put("g", 7)
	cache.Put("h", 8) // current = {f, g, h} (full), previous = {d, a, e}
	if got, ok := cache.Get("a"); !ok || got != 1 {
		t.Fatalf("Get(a) with full current = (%d, %v), want (1, true)", got, ok)
	}
	if got := cache.Len(); got != 4 {
		t.Fatalf("Len after promotion-triggered rotation = %d, want 4", got)
	}
	if _, ok := cache.Peek("d"); ok {
		t.Fatal("cold key d was not evicted on promotion-triggered rotation")
	}
	if _, ok := cache.Peek("e"); ok {
		t.Fatal("cold key e was not evicted on promotion-triggered rotation")
	}
	for key, want := range map[string]int{"a": 1, "f": 6, "g": 7, "h": 8} {
		if got, ok := cache.Peek(key); !ok || got != want {
			t.Fatalf("after promotion-triggered rotation Peek(%q) = (%d, %v), want (%d, true)", key, got, ok, want)
		}
	}
}

func TestRotatingCachePutUpdatesInPlaceAndNeverFreezes(t *testing.T) {
	cache := NewRotatingCache[int, int](4)

	// Updating an existing key in current does not grow or trigger rotation.
	cache.Put(1, 10)
	cache.Put(1, 20)
	if got := cache.Len(); got != 1 {
		t.Fatalf("Len after in-place update = %d, want 1", got)
	}
	if got, ok := cache.Get(1); !ok || got != 20 {
		t.Fatalf("Get(1) = (%d, %v), want (20, true)", got, ok)
	}

	// Inserting far past capacity never freezes: newly inserted keys are cached
	// and total retained size stays strictly <= 2*maxPerGen.
	for i := range 200 {
		cache.Put(i, i*10)
		if n := cache.Len(); n > 8 {
			t.Fatalf("Len = %d at i=%d, exceeds 2*maxPerGen (8)", n, i)
		}
	}
	if got, ok := cache.Peek(199); !ok || got != 1990 {
		t.Fatalf("newest key 199 not retained: got (%d, %v)", got, ok)
	}
	if _, ok := cache.Peek(0); ok {
		t.Fatal("oldest cold key 0 should have been evicted")
	}
}

func TestRotatingCacheLoadOrStorePreservesWinnerAndPromotes(t *testing.T) {
	cache := NewRotatingCache[string, *int](2)

	v1 := new(int)
	*v1 = 1
	v2 := new(int)
	*v2 = 2

	actual, loaded := cache.LoadOrStore("k1", v1)
	if loaded || actual != v1 {
		t.Fatalf("first LoadOrStore = (%p, %v), want (%p, false)", actual, loaded, v1)
	}
	actual, loaded = cache.LoadOrStore("k1", v2)
	if !loaded || actual != v1 {
		t.Fatalf("duplicate LoadOrStore in current = (%p, %v), want (%p, true)", actual, loaded, v1)
	}

	// Rotate k1 into previous.
	cache.Put("k2", v2)
	cache.Put("k3", v2) // previous = {k1, k2}, current = {k3}

	// LoadOrStore on previous-generation key returns existing pointer and promotes it.
	v3 := new(int)
	*v3 = 3
	actual, loaded = cache.LoadOrStore("k1", v3)
	if !loaded || actual != v1 {
		t.Fatalf("LoadOrStore in previous = (%p, %v), want (%p, true)", actual, loaded, v1)
	}
	// Trigger another rotation: promoted k1 must survive while cold k2 is evicted.
	cache.Put("k4", v3) // previous = {k3, k1}, current = {k4}
	if got, ok := cache.Peek("k1"); !ok || got != v1 {
		t.Fatalf("promoted k1 did not survive rotation: got (%p, %v)", got, ok)
	}
	if _, ok := cache.Peek("k2"); ok {
		t.Fatal("cold k2 was not evicted after rotation")
	}
}

func TestRotatingCacheZeroValueAndInvalidCapacity(t *testing.T) {
	var zero RotatingCache[string, int]
	zero.Put("a", 1)
	if got, ok := zero.Get("a"); ok || got != 0 {
		t.Fatalf("zero-value Get = (%d, %v), want (0, false)", got, ok)
	}
	if got, loaded := zero.LoadOrStore("a", 42); loaded || got != 42 {
		t.Fatalf("zero-value LoadOrStore = (%d, %v), want (42, false)", got, loaded)
	}
	if zero.Len() != 0 {
		t.Fatalf("zero-value Len = %d, want 0", zero.Len())
	}

	for _, bad := range []int{0, -1, -100} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("NewRotatingCache(%d) did not panic", bad)
				}
			}()
			_ = NewRotatingCache[string, int](bad)
		}()
	}
}

func TestRotatingCacheConcurrentRaceSafety(t *testing.T) {
	const maxPerGen = 32
	cache := NewRotatingCache[string, string](maxPerGen)

	var wg sync.WaitGroup
	for worker := range 8 {
		wg.Go(func() {
			for iter := range 400 {
				hotKey := fmt.Sprintf("hot-%d", iter%8)
				coldKey := fmt.Sprintf("cold-%d-%d", worker, iter)

				if got, ok := cache.Get(hotKey); ok && got != hotKey {
					t.Errorf("Get(%q) = %q, want %q", hotKey, got, hotKey)
				}
				actual, _ := cache.LoadOrStore(hotKey, hotKey)
				if actual != hotKey {
					t.Errorf("LoadOrStore(%q) = %q, want %q", hotKey, actual, hotKey)
				}
				cache.Put(coldKey, coldKey)
				if got, ok := cache.Peek(hotKey); ok && got != hotKey {
					t.Errorf("Peek(%q) = %q, want %q", hotKey, got, hotKey)
				}
				if n := cache.Len(); n > 2*maxPerGen {
					t.Errorf("Len = %d, exceeds 2*maxPerGen (%d)", n, 2*maxPerGen)
				}
			}
		})
	}
	wg.Wait()
}

func TestRotatingCachePromotionRetainsOriginalKeyBacking(t *testing.T) {
	t.Run("Get promotion", func(t *testing.T) {
		cache := NewRotatingCache[string, int](2)
		origKey := strings.Clone("hot-pattern")
		origPtr := unsafe.StringData(origKey)

		cache.Put(origKey, 1)
		cache.Put("b", 2)
		cache.Put("c", 3) // rotates {origKey, b} -> previous

		bigBuf := make([]byte, 1<<20)
		copy(bigBuf, "hot-pattern")
		lookupKey := unsafe.String(&bigBuf[0], len("hot-pattern"))
		lookupPtr := unsafe.StringData(lookupKey)
		if lookupPtr == origPtr {
			t.Fatal("test setup failed: lookup and original keys share backing array")
		}

		got, ok := cache.Get(lookupKey)
		if !ok || got != 1 {
			t.Fatalf("Get(lookupKey) = (%d, %v), want (1, true)", got, ok)
		}
		var storedMapKey string
		for k := range cache.current {
			if k == "hot-pattern" {
				storedMapKey = k
				break
			}
		}
		if unsafe.StringData(storedMapKey) != origPtr {
			t.Fatal("Get promotion replaced original stored map key with caller lookup key")
		}
		if unsafe.StringData(cache.current[lookupKey].key) != origPtr {
			t.Fatal("Get promotion replaced stored entry key with caller lookup key")
		}
		if unsafe.StringData(storedMapKey) == lookupPtr {
			t.Fatal("Get promotion retained 1 MiB lookup buffer")
		}
	})

	t.Run("LoadOrStore promotion", func(t *testing.T) {
		cache := NewRotatingCache[string, int](2)
		origKey := strings.Clone("hot-pattern")
		origPtr := unsafe.StringData(origKey)

		cache.Put(origKey, 7)
		cache.Put("b", 2)
		cache.Put("c", 3) // rotates {origKey, b} -> previous

		bigBuf := make([]byte, 1<<20)
		copy(bigBuf, "hot-pattern")
		lookupKey := unsafe.String(&bigBuf[0], len("hot-pattern"))

		actual, loaded := cache.LoadOrStore(lookupKey, 99)
		if !loaded || actual != 7 {
			t.Fatalf("LoadOrStore(lookupKey) = (%d, %v), want (7, true)", actual, loaded)
		}
		var storedMapKey string
		for k := range cache.current {
			if k == "hot-pattern" {
				storedMapKey = k
				break
			}
		}
		if unsafe.StringData(storedMapKey) != origPtr {
			t.Fatal("LoadOrStore promotion replaced original stored map key with caller lookup key")
		}
	})
}
