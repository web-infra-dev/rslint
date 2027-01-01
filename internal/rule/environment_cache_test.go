package rule

import (
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"weak"
)

func TestCachedByEnvironmentReuseIsolationAndPurity(t *testing.T) {
	type keyA struct{}
	type keyB struct{}
	type payload struct{ tag string }

	prog := &stubProgramBinding{valid: true}
	env1 := &RuleEnvironment{Settings: map[string]any{"env": 1}}
	env2 := &RuleEnvironment{Settings: map[string]any{"env": 2}}

	ctx1a := RuleContext{Settings: env1.Settings}.WithProgramBinding(prog).WithFileCache(NewFileCacheWithEnvironment("/", env1))
	ctx1b := RuleContext{Settings: env1.Settings}.WithProgramBinding(prog).WithFileCache(NewFileCacheWithEnvironment("/", env1))
	ctx2 := RuleContext{Settings: env2.Settings}.WithProgramBinding(prog).WithFileCache(NewFileCacheWithEnvironment("/", env2))

	var builds atomic.Int32
	v1a := CachedByEnvironment(ctx1a, keyA{}, func() *payload {
		builds.Add(1)
		return &payload{tag: "env1-a"}
	})
	v1b := CachedByEnvironment(ctx1b, keyA{}, func() *payload {
		builds.Add(1)
		return &payload{tag: "unexpected"}
	})
	if v1a != v1b || v1a.tag != "env1-a" || builds.Load() != 1 {
		t.Fatalf("same environment did not reuse entry: v1a=%v v1b=%v builds=%d", v1a, v1b, builds.Load())
	}

	// Distinct key on same environment is isolated.
	v1KeyB := CachedByEnvironment(ctx1a, keyB{}, func() *payload {
		return &payload{tag: "env1-b"}
	})
	if v1KeyB == v1a || v1KeyB.tag != "env1-b" {
		t.Fatalf("distinct key collided: got %v", v1KeyB)
	}

	// Distinct environment is isolated.
	v2 := CachedByEnvironment(ctx2, keyA{}, func() *payload {
		return &payload{tag: "env2-a"}
	})
	if v2 == v1a || v2.tag != "env2-a" {
		t.Fatalf("distinct environments collided: got %v", v2)
	}

	// Autofix purity: CachedByEnvironment must never observe ProgramBinding.
	if prog.observed != 0 {
		t.Fatalf("CachedByEnvironment observed ProgramBinding %d times, want 0", prog.observed)
	}

	// Fallback when FileCache or Environment is nil calls build every time.
	for _, unbound := range []RuleContext{
		{},
		RuleContext{}.WithFileCache(NewFileCache()),
		RuleContext{}.WithFileCache(NewFileCacheWithEnvironment("/", nil)),
	} {
		var calls int
		first := CachedByEnvironment(unbound, keyA{}, func() *payload {
			calls++
			return &payload{tag: "unbound"}
		})
		second := CachedByEnvironment(unbound, keyA{}, func() *payload {
			calls++
			return &payload{tag: "unbound"}
		})
		if first == second || calls != 2 {
			t.Fatalf("unbound context unexpectedly cached: calls=%d", calls)
		}
	}
}

func TestCachedByEnvironmentConcurrentAndValueCopySafe(t *testing.T) {
	type sharedKey struct{}
	type payload struct{ id int }

	for round := range 32 {
		env := &RuleEnvironment{Settings: map[string]any{"round": round}}
		var builds atomic.Int32
		start := make(chan struct{})
		results := make([]*payload, 24)
		var wg sync.WaitGroup
		for i := range results {
			wg.Go(func() {
				<-start
				ctx := RuleContext{Settings: env.Settings}.WithFileCache(NewFileCacheWithEnvironment("/", env))
				results[i] = CachedByEnvironment(ctx, sharedKey{}, func() *payload {
					builds.Add(1)
					return &payload{id: round}
				})
			})
		}
		close(start)
		wg.Wait()
		if builds.Load() != 1 {
			t.Fatalf("round %d: build ran %d times, want 1", round, builds.Load())
		}
		for i := 1; i < len(results); i++ {
			if results[i] != results[0] {
				t.Fatalf("round %d: worker %d saw distinct pointer", round, i)
			}
		}
	}

	// Eager InitCache followed by concurrent value copies (*env) and
	// CachedByEnvironment reads must be race-free.
	env := &RuleEnvironment{Settings: map[string]any{"k": "v"}, TypeServicesEnabled: true}
	env.InitCache()
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range 16 {
		wg.Go(func() {
			<-start
			if i%2 == 0 {
				copied := *env
				if !copied.TypeServicesEnabled || copied.Settings["k"] != "v" {
					t.Errorf("copied environment corrupted")
				}
			} else {
				ctx := RuleContext{Settings: env.Settings}.WithFileCache(NewFileCacheWithEnvironment("/", env))
				got := CachedByEnvironment(ctx, sharedKey{}, func() *payload { return &payload{id: 42} })
				if got.id != 42 {
					t.Errorf("got id %d, want 42", got.id)
				}
			}
		})
	}
	close(start)
	wg.Wait()
}

func TestCachedByEnvironmentGarbageCollectedWithEnvironment(t *testing.T) {
	type gcKey struct{}
	type bigPayload struct{ buf [4096]byte }

	weakEnv, weakPayload := func() (weak.Pointer[RuleEnvironment], weak.Pointer[bigPayload]) {
		env := &RuleEnvironment{Settings: map[string]any{"gc": true}}
		ctx := RuleContext{Settings: env.Settings}.WithFileCache(NewFileCacheWithEnvironment("/", env))
		val := CachedByEnvironment(ctx, gcKey{}, func() *bigPayload {
			p := &bigPayload{}
			p.buf[0] = 1
			return p
		})
		if val.buf[0] != 1 {
			t.Fatal("unexpected payload contents")
		}
		return weak.Make(env), weak.Make(val)
	}()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		runtime.GC()
		runtime.Gosched()
		if weakEnv.Value() == nil && weakPayload.Value() == nil {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("RuleEnvironment cache retained objects after drop: envAlive=%v payloadAlive=%v",
		weakEnv.Value() != nil, weakPayload.Value() != nil)
}

func TestCachedByEnvironmentZeroAlloc(t *testing.T) {
	type zeroAllocKey struct{}
	type parsed struct{ n int }

	env := &RuleEnvironment{Settings: map[string]any{"a": 1}}
	ctx := RuleContext{Settings: env.Settings}.WithFileCache(NewFileCacheWithEnvironment("/", env))
	want := &parsed{n: 7}
	if got := CachedByEnvironment(ctx, zeroAllocKey{}, func() *parsed { return want }); got != want {
		t.Fatalf("warm-up got %v, want %v", got, want)
	}
	if allocs := testing.AllocsPerRun(100, func() {
		if got := CachedByEnvironment(ctx, zeroAllocKey{}, func() *parsed { return nil }); got != want {
			t.Fatal("cache miss")
		}
	}); allocs != 0 {
		t.Fatalf("warm CachedByEnvironment allocated %v times, want 0", allocs)
	}
}

func TestCachedByEnvironmentNilInterfaceValue(t *testing.T) {
	type nilKey struct{}
	type matcher interface{ match() bool }

	env := &RuleEnvironment{Settings: map[string]any{"k": "v"}}
	ctx := RuleContext{Settings: env.Settings}.WithFileCache(NewFileCacheWithEnvironment("/", env))
	calls := 0
	for range 2 {
		got := CachedByEnvironment(ctx, nilKey{}, func() matcher {
			calls++
			return nil
		})
		if got != nil {
			t.Fatalf("got %v, want nil", got)
		}
	}
	if calls != 1 {
		t.Fatalf("build ran %d times for nil interface value, want 1", calls)
	}
}

func TestCachedByOptionsIdentity(t *testing.T) {
	ctx := (RuleContext{}).WithFileCache(&FileCache{Options: new(OptionCache)})
	type one int
	type two int
	options := []any{"first", "second", "third"}
	if CachedByOptions(ctx, options[:1], func() one { return 1 }) != 1 ||
		CachedByOptions(ctx, options[:1], func() two { return 2 }) != 2 ||
		CachedByOptions(ctx, options[:2], func() one { return 3 }) != 3 ||
		CachedByOptions(ctx, options, func() one { return 4 }) != 4 ||
		CachedByOptions(ctx, options[:2], func() two { return 5 }) != 5 ||
		CachedByOptions(ctx, options[:1], func() one { return 6 }) != 1 {
		t.Fatal("rule type, option identity or slice length was lost")
	}
}

func TestCachedByOptionsNilInterfaceValue(t *testing.T) {
	ctx := (RuleContext{}).WithFileCache(&FileCache{Options: new(OptionCache)})
	type matcher interface{ match() bool }
	options := []any{"none"}
	calls := 0
	for range 2 {
		got := CachedByOptions(ctx, options, func() matcher {
			calls++
			return nil
		})
		if got != nil {
			t.Fatalf("got %v, want nil", got)
		}
	}
	if calls != 1 {
		t.Fatalf("build ran %d times for nil interface value, want 1", calls)
	}
}

func TestCachedByOptionsConcurrentSharedBackingArray(t *testing.T) {
	type parsed int
	for round := range 32 {
		ctx := (RuleContext{}).WithFileCache(&FileCache{Options: new(OptionCache)})
		options := []any{"first", "second", "third"}
		var builds [4]atomic.Int32
		start := make(chan struct{})
		var wg sync.WaitGroup
		for worker := range 24 {
			length := (worker+round)%3 + 1
			slice := options[:length]
			wg.Go(func() {
				<-start
				got := CachedByOptions(ctx, slice, func() parsed {
					builds[length].Add(1)
					return parsed(length * 100)
				})
				if got != parsed(length*100) {
					t.Errorf("round %d len %d: got %d, want %d", round, length, got, length*100)
				}
			})
		}
		close(start)
		wg.Wait()
		for length := 1; length <= 3; length++ {
			if n := builds[length].Load(); n != 1 {
				t.Fatalf("round %d len %d: build ran %d times, want 1", round, length, n)
			}
			// Warm repeat must keep returning each length's exact entry.
			if got := CachedByOptions(ctx, options[:length], func() parsed { return -1 }); got != parsed(length*100) {
				t.Fatalf("round %d warm len %d: got %d, want %d", round, length, got, length*100)
			}
		}
	}
}

func TestCachedByOptionsZeroAlloc(t *testing.T) {
	type parsed struct{ n int }
	ctx := (RuleContext{}).WithFileCache(&FileCache{Options: new(OptionCache)})
	single := []any{"one"}
	multi := []any{"one", "two", "three"}

	wantSingle := &parsed{n: 1}
	wantMulti := &parsed{n: 3}
	if got := CachedByOptions(ctx, single, func() *parsed { return wantSingle }); got != wantSingle {
		t.Fatalf("single warm-up got %v, want %v", got, wantSingle)
	}
	if got := CachedByOptions(ctx, multi, func() *parsed { return wantMulti }); got != wantMulti {
		t.Fatalf("multi warm-up got %v, want %v", got, wantMulti)
	}

	if allocs := testing.AllocsPerRun(100, func() {
		if got := CachedByOptions(ctx, single, func() *parsed { return nil }); got != wantSingle {
			t.Fatal("single cache miss")
		}
	}); allocs != 0 {
		t.Fatalf("len(options)==1 warm lookup allocated %v times, want 0", allocs)
	}
	if allocs := testing.AllocsPerRun(100, func() {
		if got := CachedByOptions(ctx, multi, func() *parsed { return nil }); got != wantMulti {
			t.Fatal("multi cache miss")
		}
	}); allocs != 0 {
		t.Fatalf("len(options)>1 warm lookup allocated %v times, want 0", allocs)
	}
}

func TestCachedByEnvironmentAndOptionsPanicDoesNotPoison(t *testing.T) {
	t.Run("CachedByEnvironment", func(t *testing.T) {
		type panicKey struct{}
		env := &RuleEnvironment{Settings: map[string]any{"k": "v"}}
		ctx := RuleContext{Settings: env.Settings}.WithFileCache(NewFileCacheWithEnvironment("/", env))

		var recovered any
		func() {
			defer func() { recovered = recover() }()
			_ = CachedByEnvironment(ctx, panicKey{}, func() int { panic("env boom") })
		}()
		if recovered != "env boom" {
			t.Fatalf("recovered = %#v, want env boom", recovered)
		}
		if got := CachedByEnvironment(ctx, panicKey{}, func() int { return 42 }); got != 42 {
			t.Fatalf("retry after panic = %d, want 42", got)
		}
	})

	t.Run("CachedByOptions primary and span keys", func(t *testing.T) {
		type optVal int
		ctx := (RuleContext{}).WithFileCache(&FileCache{Options: new(OptionCache)})
		options := []any{"first", "second", "third"}

		// Panic on primary (&options[0]) slot.
		var recovered any
		func() {
			defer func() { recovered = recover() }()
			_ = CachedByOptions(ctx, options[:1], func() optVal { panic("opt1 boom") })
		}()
		if recovered != "opt1 boom" {
			t.Fatalf("recovered = %#v, want opt1 boom", recovered)
		}
		if got := CachedByOptions(ctx, options[:1], func() optVal { return 11 }); got != 11 {
			t.Fatalf("primary retry = %d, want 11", got)
		}

		// Panic on secondary optionSpan slot (same backing array, different length).
		recovered = nil
		func() {
			defer func() { recovered = recover() }()
			_ = CachedByOptions(ctx, options[:2], func() optVal { panic("opt2 boom") })
		}()
		if recovered != "opt2 boom" {
			t.Fatalf("recovered = %#v, want opt2 boom", recovered)
		}
		if got := CachedByOptions(ctx, options[:2], func() optVal { return 22 }); got != 22 {
			t.Fatalf("span retry = %d, want 22", got)
		}
		if got := CachedByOptions(ctx, options[:1], func() optVal { return -1 }); got != 11 {
			t.Fatalf("primary entry corrupted = %d, want 11", got)
		}
	})

	t.Run("CachedByOptions concurrent waiters retry after panic", func(t *testing.T) {
		type raceOpt int
		ctx := (RuleContext{}).WithFileCache(&FileCache{Options: new(OptionCache)})
		options := []any{"x"}
		started := make(chan struct{})
		release := make(chan struct{})

		const waiters = 8
		results := make([]raceOpt, waiters)
		var wg sync.WaitGroup
		wg.Go(func() {
			defer func() { _ = recover() }()
			_ = CachedByOptions(ctx, options, func() raceOpt {
				close(started)
				<-release
				panic("race boom")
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
				results[i] = CachedByOptions(ctx, options, func() raceOpt { return 77 })
			})
		}
		<-ready
		close(release)
		wg.Wait()

		for i, got := range results {
			if got != 77 {
				t.Fatalf("waiter %d got %d, want 77", i, got)
			}
		}
	})

	t.Run("CachedByOptionsPrimaryPanicPreservesSecondarySpanEntry", func(t *testing.T) {
		type parsed struct{ n int }
		ctx := (RuleContext{}).WithFileCache(&FileCache{Options: new(OptionCache)})
		options := []any{"a", "b"}
		started := make(chan struct{})
		release := make(chan struct{})
		done := make(chan any, 1)

		go func() {
			defer func() { done <- recover() }()
			_ = CachedByOptions(ctx, options[:1], func() *parsed {
				close(started)
				<-release
				panic("primary boom")
			})
		}()
		<-started

		var len2Calls int
		firstLen2 := CachedByOptions(ctx, options[:2], func() *parsed {
			len2Calls++
			return &parsed{n: 2}
		})
		close(release)
		if recovered := <-done; recovered != "primary boom" {
			t.Fatalf("recovered = %#v, want primary boom", recovered)
		}

		secondLen2 := CachedByOptions(ctx, options[:2], func() *parsed {
			len2Calls++
			return &parsed{n: 22}
		})
		if len2Calls != 1 || secondLen2 != firstLen2 {
			t.Fatalf("secondary span rebuilt after primary panic: calls=%d first=%p second=%p", len2Calls, firstLen2, secondLen2)
		}

		retriedLen1 := CachedByOptions(ctx, options[:1], func() *parsed {
			return &parsed{n: 1}
		})
		if retriedLen1 == nil || retriedLen1.n != 1 {
			t.Fatalf("primary retry got %+v, want {n:1}", retriedLen1)
		}
	})
}

func BenchmarkCachedByOptions(b *testing.B) {
	type parsed struct{ n int }
	ctx := (RuleContext{}).WithFileCache(&FileCache{Options: new(OptionCache)})
	single := []any{"one"}
	multi := []any{"one", "two", "three"}
	wantSingle := &parsed{n: 1}
	wantMulti := &parsed{n: 3}
	_ = CachedByOptions(ctx, single, func() *parsed { return wantSingle })
	_ = CachedByOptions(ctx, multi, func() *parsed { return wantMulti })

	b.Run("len1", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if CachedByOptions(ctx, single, func() *parsed { return nil }) != wantSingle {
				b.Fatal("unexpected value")
			}
		}
	})
	b.Run("len3", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if CachedByOptions(ctx, multi, func() *parsed { return nil }) != wantMulti {
				b.Fatal("unexpected value")
			}
		}
	})
	b.Run("len3_parallel", func(b *testing.B) {
		b.ReportAllocs()
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				if CachedByOptions(ctx, multi, func() *parsed { return nil }) != wantMulti {
					b.Fatal("unexpected value")
				}
			}
		})
	})
}
