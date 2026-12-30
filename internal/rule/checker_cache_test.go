package rule

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/checker"
)

func TestCheckerCacheLifecycleAndIsolation(t *testing.T) {
	if NewCheckerCache(nil) != nil {
		t.Fatal("NewCheckerCache(nil) must return nil")
	}

	tcA := new(checker.Checker)
	tcB := new(checker.Checker)
	cacheA := NewCheckerCache(tcA)
	cacheB := NewCheckerCache(tcB)

	type optKey struct{ flag bool }
	type shardTable struct{ label string }

	// Multi-file reuse on the same shard cache.
	ctxFile1 := RuleContext{TypeChecker: tcA}.WithCheckerCache(cacheA)
	ctxFile2 := RuleContext{TypeChecker: tcA}.WithCheckerCache(cacheA)

	builds := 0
	t1 := CachedByChecker(ctxFile1, optKey{flag: false}, func() *shardTable {
		builds++
		return &shardTable{label: "A-false"}
	})
	t2 := CachedByChecker(ctxFile2, optKey{flag: false}, func() *shardTable {
		builds++
		return &shardTable{label: "unexpected"}
	})
	if t1 != t2 || t1.label != "A-false" || builds != 1 {
		t.Fatalf("multi-file shard cache missed: t1=%v t2=%v builds=%d", t1, t2, builds)
	}

	// Option-key isolation within the same shard cache.
	tTrue := CachedByChecker(ctxFile1, optKey{flag: true}, func() *shardTable {
		builds++
		return &shardTable{label: "A-true"}
	})
	if tTrue == t1 || tTrue.label != "A-true" || builds != 2 {
		t.Fatalf("option key collided: tTrue=%v builds=%d", tTrue, builds)
	}

	// Zero cross-checker leakage between separate CheckerCaches.
	ctxB := RuleContext{TypeChecker: tcB}.WithCheckerCache(cacheB)
	tB := CachedByChecker(ctxB, optKey{flag: false}, func() *shardTable {
		return &shardTable{label: "B-false"}
	})
	if tB == t1 || tB.label != "B-false" {
		t.Fatalf("separate checker caches collided: tB=%v", tB)
	}

	// Swapping TypeChecker invalidates CheckerCache lookup cleanly.
	swapped := ctxFile1
	swapped.TypeChecker = tcB
	if swapped.CheckerCache() != nil {
		t.Fatal("CheckerCache() must return nil when TypeChecker was swapped")
	}
	swappedVal := CachedByChecker(swapped, optKey{flag: false}, func() *shardTable {
		return &shardTable{label: "fallback"}
	})
	if swappedVal == t1 || swappedVal.label != "fallback" {
		t.Fatalf("mismatched TypeChecker leaked cached entry: %v", swappedVal)
	}

	// Context with nil CheckerCache falls back cleanly.
	unbound := RuleContext{TypeChecker: tcA}
	u1 := CachedByChecker(unbound, optKey{flag: false}, func() *shardTable { return &shardTable{label: "u1"} })
	u2 := CachedByChecker(unbound, optKey{flag: false}, func() *shardTable { return &shardTable{label: "u2"} })
	if u1 == u2 {
		t.Fatal("nil CheckerCache unexpectedly cached values")
	}

	// Binding mismatched CheckerCache panics immediately.
	didPanic := false
	func() {
		defer func() {
			if recover() != nil {
				didPanic = true
			}
		}()
		_ = RuleContext{TypeChecker: tcA}.WithCheckerCache(cacheB)
	}()
	if !didPanic {
		t.Fatal("WithCheckerCache with mismatched TypeChecker did not panic")
	}
}

func TestCheckerCacheTypeFlagsAndBoundedReset(t *testing.T) {
	tc := new(checker.Checker)
	cc := NewCheckerCache(tc)

	// Nil receiver / nil type safety.
	var nilCC *CheckerCache
	if nilCC.TypeFlags(nil) != 0 {
		t.Fatal("nil CheckerCache returned non-zero flags")
	}
	nilCC.SetTypeFlags(new(checker.Type), TypeFlagRefMayContainAnyKnown, TypeFlagRefMayContainAnyKnown)
	cc.SetTypeFlags(nil, TypeFlagRefMayContainAnyKnown, TypeFlagRefMayContainAnyKnown)

	t1 := new(checker.Type)
	if cc.TypeFlags(t1) != 0 {
		t.Fatal("fresh type returned non-zero flags")
	}

	// Independent bit pairs compose without clobbering each other.
	cc.SetTypeFlags(t1, TypeFlagRefMayContainAnyKnown|TypeFlagRefMayContainAnyValue, TypeFlagRefMayContainAnyKnown|TypeFlagRefMayContainAnyValue)
	cc.SetTypeFlags(t1, TypeFlagPromiseLikeKnown|TypeFlagPromiseLikeValue, TypeFlagPromiseLikeKnown)
	got := cc.TypeFlags(t1)
	if got&TypeFlagRefMayContainAnyKnown == 0 || got&TypeFlagRefMayContainAnyValue == 0 {
		t.Fatalf("RefMayContainAny bits lost: %#x", got)
	}
	if got&TypeFlagPromiseLikeKnown == 0 || got&TypeFlagPromiseLikeValue != 0 {
		t.Fatalf("PromiseLike bits wrong: %#x", got)
	}

	// Updating an existing key at exact cap must not clear the table.
	types := make([]*checker.Type, CheckerCacheMaxEntries)
	types[0] = t1
	for i := 1; i < CheckerCacheMaxEntries; i++ {
		types[i] = new(checker.Type)
		cc.SetTypeFlags(types[i], TypeFlagVoidFnKnown, TypeFlagVoidFnKnown)
	}
	if len(cc.typeFlags) != CheckerCacheMaxEntries {
		t.Fatalf("len(typeFlags) = %d, want %d", len(cc.typeFlags), CheckerCacheMaxEntries)
	}
	cc.SetTypeFlags(t1, TypeFlagVoidFnKnown|TypeFlagVoidFnValue, TypeFlagVoidFnKnown|TypeFlagVoidFnValue)
	if len(cc.typeFlags) != CheckerCacheMaxEntries {
		t.Fatalf("updating existing entry at cap cleared table: len=%d", len(cc.typeFlags))
	}

	// Inserting one more distinct type resets the table so memory stays bounded.
	extra := new(checker.Type)
	cc.SetTypeFlags(extra, TypeFlagNoThenKnown|TypeFlagNoThenValue, TypeFlagNoThenKnown|TypeFlagNoThenValue)
	if len(cc.typeFlags) != 1 {
		t.Fatalf("len(typeFlags) after cap overflow = %d, want 1", len(cc.typeFlags))
	}
	if cc.TypeFlags(extra) != (TypeFlagNoThenKnown | TypeFlagNoThenValue) {
		t.Fatalf("newly inserted entry after reset lost flags: %#x", cc.TypeFlags(extra))
	}
	if cc.TypeFlags(t1) != 0 {
		t.Fatal("stale entry survived cap reset")
	}

	// Verify CachedByChecker values map also resets at CheckerCacheMaxEntries.
	ctx := RuleContext{TypeChecker: tc}.WithCheckerCache(cc)
	type intKey int
	for i := range CheckerCacheMaxEntries {
		CachedByChecker(ctx, intKey(i), func() int { return i })
	}
	if len(cc.values) != CheckerCacheMaxEntries {
		t.Fatalf("len(values) = %d, want %d", len(cc.values), CheckerCacheMaxEntries)
	}
	CachedByChecker(ctx, intKey(CheckerCacheMaxEntries), func() int { return CheckerCacheMaxEntries })
	if len(cc.values) != 1 {
		t.Fatalf("len(values) after cap overflow = %d, want 1", len(cc.values))
	}

	// Nil interface values are cached cleanly without rebuilding, and warm hits allocate 0 times.
	type nilIfaceKey struct{}
	type matcher interface{ match() bool }
	nilCalls := 0
	for range 2 {
		if got := CachedByChecker(ctx, nilIfaceKey{}, func() matcher {
			nilCalls++
			return nil
		}); got != nil {
			t.Fatalf("got %v, want nil", got)
		}
	}
	if nilCalls != 1 {
		t.Fatalf("build ran %d times for nil interface value, want 1", nilCalls)
	}

	type warmKey struct{}
	type payload struct{ n int }
	want := &payload{n: 9}
	_ = CachedByChecker(ctx, warmKey{}, func() *payload { return want })
	if allocs := testing.AllocsPerRun(100, func() {
		if got := CachedByChecker(ctx, warmKey{}, func() *payload { return nil }); got != want {
			t.Fatal("warm CheckerCache miss")
		}
	}); allocs != 0 {
		t.Fatalf("warm CachedByChecker allocated %v times, want 0", allocs)
	}
}
