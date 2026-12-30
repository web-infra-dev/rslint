package rule

import (
	"sync"
	"sync/atomic"
	"testing"
)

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
