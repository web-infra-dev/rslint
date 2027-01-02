package singleflight

import (
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestSingleFlightQueryNilInterfaceAndWaitGroupResult(t *testing.T) {
	t.Parallel()

	t.Run("nil error interface first cached and concurrent", func(t *testing.T) {
		t.Parallel()

		var cache sync.Map
		var calls atomic.Int32
		entered := make(chan struct{})
		release := make(chan struct{})

		query := func(k string) error {
			if calls.Add(1) == 1 {
				close(entered)
				<-release
			}
			return nil
		}

		const workers = 8
		errs := make([]error, workers)
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[0] = Query(&cache, "nil-err", strings.Clone, query)
		}()
		<-entered

		for i := 1; i < workers; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				errs[idx] = Query(&cache, "nil-err", strings.Clone, query)
			}(i)
		}
		close(release)
		wg.Wait()

		for i, err := range errs {
			if err != nil {
				t.Fatalf("concurrent worker %d got %v, want nil", i, err)
			}
		}
		// Cached fast-path hit returning nil interface must not panic.
		if err := Query(&cache, "nil-err", strings.Clone, query); err != nil {
			t.Fatalf("cached nil error lookup got %v, want nil", err)
		}
		if got := calls.Load(); got != 1 {
			t.Fatalf("nil error query calls = %d, want 1", got)
		}

		// Non-nil interface value also round-trips cleanly.
		sentinel := errors.New("sentinel")
		var errCalls atomic.Int32
		for range 2 {
			got := Query(&cache, "non-nil-err", strings.Clone, func(string) error {
				errCalls.Add(1)
				return sentinel
			})
			if !errors.Is(got, sentinel) {
				t.Fatalf("non-nil error lookup = %v, want %v", got, sentinel)
			}
		}
		if got := errCalls.Load(); got != 1 {
			t.Fatalf("non-nil error query calls = %d, want 1", got)
		}
	})

	t.Run("*sync.WaitGroup result does not collide with pending flight", func(t *testing.T) {
		t.Parallel()

		var cache sync.Map
		var calls atomic.Int32
		// Keep count > 0 on the returned WaitGroup so mistaking it for an
		// in-flight marker and calling Wait() would deadlock immediately.
		returnedWG := new(sync.WaitGroup)
		returnedWG.Add(1)
		defer returnedWG.Done()

		first := Query(&cache, "wg-key", strings.Clone, func(string) *sync.WaitGroup {
			calls.Add(1)
			return returnedWG
		})
		if first != returnedWG {
			t.Fatalf("first *sync.WaitGroup lookup = %p, want %p", first, returnedWG)
		}
		second := Query(&cache, "wg-key", strings.Clone, func(string) *sync.WaitGroup {
			calls.Add(1)
			return new(sync.WaitGroup)
		})
		if second != returnedWG {
			t.Fatalf("cached *sync.WaitGroup lookup = %p, want %p", second, returnedWG)
		}
		if got := calls.Load(); got != 1 {
			t.Fatalf("*sync.WaitGroup query calls = %d, want 1", got)
		}

		// Typed-nil *sync.WaitGroup also caches without panicking or colliding.
		var nilWGCalls atomic.Int32
		for range 2 {
			got := Query(&cache, "nil-wg-key", strings.Clone, func(string) *sync.WaitGroup {
				nilWGCalls.Add(1)
				return nil
			})
			if got != nil {
				t.Fatalf("nil *sync.WaitGroup lookup = %p, want nil", got)
			}
		}
		if got := nilWGCalls.Load(); got != 1 {
			t.Fatalf("nil *sync.WaitGroup query calls = %d, want 1", got)
		}
	})
}
