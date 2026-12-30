package graph

import (
	"math"
	"testing"
)

func TestEpochVisitedZeroValueAndNonPositiveReset(t *testing.T) {
	t.Parallel()

	var v EpochVisited
	for _, id := range []int32{math.MinInt32, -1, 0, 1, math.MaxInt32} {
		if v.Has(id) {
			t.Fatalf("zero-value Has(%d) = true, want false", id)
		}
		if v.Mark(id) {
			t.Fatalf("zero-value Mark(%d) = true, want false", id)
		}
	}

	v.Reset(8)
	if !v.Mark(3) || !v.Has(3) {
		t.Fatal("failed to mark node 3 in dense mode")
	}

	for _, count := range []int{0, -1, -100} {
		v.Reset(count)
		if v.useSparse {
			t.Fatalf("Reset(%d) entered sparse mode", count)
		}
		for _, id := range []int32{-1, 0, 3, 7} {
			if v.Has(id) || v.Mark(id) {
				t.Fatalf("Reset(%d): id %d unexpectedly active", count, id)
			}
		}
	}

	// Re-enabling after non-positive Reset must not resurrect prior marks.
	v.Reset(8)
	if v.Has(3) {
		t.Fatal("node 3 remained marked after Reset(0) + Reset(8)")
	}
	if !v.Mark(3) {
		t.Fatal("node 3 could not be marked after Reset(8)")
	}
}

func TestEpochVisitedDenseModeAndBounds(t *testing.T) {
	t.Parallel()

	var v EpochVisited
	v.Reset(DefaultDenseThreshold)
	if v.useSparse {
		t.Fatalf("Reset(%d) switched to sparse mode, want dense", DefaultDenseThreshold)
	}

	// Out-of-range IDs are safely rejected without panicking.
	for _, id := range []int32{math.MinInt32, -1, DefaultDenseThreshold, DefaultDenseThreshold + 1, math.MaxInt32} {
		if v.Has(id) {
			t.Fatalf("dense Has(%d) = true, want false", id)
		}
		if v.Mark(id) {
			t.Fatalf("dense Mark(%d) = true, want false", id)
		}
	}

	// In-range boundaries: first and last valid IDs.
	for _, id := range []int32{0, 42, DefaultDenseThreshold - 1} {
		if v.Has(id) {
			t.Fatalf("dense Has(%d) = true before Mark", id)
		}
		if !v.Mark(id) {
			t.Fatalf("dense first Mark(%d) = false, want true", id)
		}
		if v.Mark(id) {
			t.Fatalf("dense duplicate Mark(%d) = true, want false", id)
		}
		if !v.Has(id) {
			t.Fatalf("dense Has(%d) = false after Mark", id)
		}
	}

	// Subsequent Reset invalidates all prior marks in O(1).
	v.Reset(DefaultDenseThreshold)
	for _, id := range []int32{0, 42, DefaultDenseThreshold - 1} {
		if v.Has(id) {
			t.Fatalf("dense Has(%d) = true after Reset", id)
		}
		if !v.Mark(id) {
			t.Fatalf("dense Mark(%d) = false after Reset", id)
		}
	}
}

func TestEpochVisitedSparseModeAndBounds(t *testing.T) {
	t.Parallel()

	const nodeCount = DefaultDenseThreshold + 100
	var v EpochVisited
	v.Reset(nodeCount)
	if !v.useSparse {
		t.Fatalf("Reset(%d) stayed in dense mode, want sparse", nodeCount)
	}
	if v.sparse != nil {
		t.Fatal("sparse map should remain nil until first Mark")
	}

	// Has before any Mark must not allocate the sparse map.
	if v.Has(0) || v.Has(DefaultDenseThreshold) {
		t.Fatal("sparse Has returned true before any Mark")
	}
	if v.sparse != nil {
		t.Fatal("sparse Has allocated map")
	}

	// Out-of-range IDs are rejected and never inserted into sparse map.
	for _, id := range []int32{math.MinInt32, -1, nodeCount, nodeCount + 1, math.MaxInt32} {
		if v.Has(id) {
			t.Fatalf("sparse Has(%d) = true, want false", id)
		}
		if v.Mark(id) {
			t.Fatalf("sparse Mark(%d) = true, want false", id)
		}
	}
	if v.sparse != nil {
		t.Fatal("out-of-range Mark allocated sparse map")
	}

	ids := []int32{0, 123, DefaultDenseThreshold, nodeCount - 1}
	for _, id := range ids {
		if !v.Mark(id) {
			t.Fatalf("sparse first Mark(%d) = false, want true", id)
		}
		if v.Mark(id) {
			t.Fatalf("sparse duplicate Mark(%d) = true, want false", id)
		}
		if !v.Has(id) {
			t.Fatalf("sparse Has(%d) = false after Mark", id)
		}
	}

	// Reset invalidates marks without clearing small sparse maps.
	v.Reset(nodeCount)
	for _, id := range ids {
		if v.Has(id) {
			t.Fatalf("sparse Has(%d) = true after Reset", id)
		}
		if !v.Mark(id) {
			t.Fatalf("sparse Mark(%d) = false after Reset", id)
		}
	}
}

func TestEpochVisitedGrowthAndModeTransitions(t *testing.T) {
	t.Parallel()

	var v EpochVisited
	sizes := []int{1, 4, 16, 100, 1000, DefaultDenseThreshold, DefaultDenseThreshold + 1, 500, DefaultDenseThreshold + 50, 32}
	for _, size := range sizes {
		v.Reset(size)
		wantSparse := size > DefaultDenseThreshold
		if v.useSparse != wantSparse {
			t.Fatalf("Reset(%d): useSparse = %v, want %v", size, v.useSparse, wantSparse)
		}
		if !wantSparse && cap(v.stamps) > DefaultDenseThreshold {
			t.Fatalf("cap(stamps) = %d exceeded DefaultDenseThreshold (%d)", cap(v.stamps), DefaultDenseThreshold)
		}
		first := int32(0)
		last := int32(size - 1)
		if v.Has(first) || v.Has(last) {
			t.Fatalf("Reset(%d): stale marks observed before Mark", size)
		}
		if !v.Mark(first) || (last != first && !v.Mark(last)) {
			t.Fatalf("Reset(%d): failed to mark boundary IDs", size)
		}
		if v.Mark(int32(size)) {
			t.Fatalf("Reset(%d): out-of-range id %d was accepted", size, size)
		}
	}
}

func TestEpochVisitedEpochWrapAround(t *testing.T) {
	t.Parallel()

	t.Run("dense wrap clears tail beyond shrunk len", func(t *testing.T) {
		t.Parallel()

		var v EpochVisited
		// Stamp node 75 with epoch 1 while len == 100.
		v.Reset(100)
		if v.epoch != 1 {
			t.Fatalf("initial epoch = %d, want 1", v.epoch)
		}
		if !v.Mark(75) {
			t.Fatal("failed to mark node 75 at epoch 1")
		}

		// Shrink to len == 10 and fast-forward to math.MaxUint32.
		v.Reset(10)
		v.epoch = math.MaxUint32
		if !v.Mark(3) {
			t.Fatal("failed to mark node 3 at MaxUint32")
		}

		// Wrap around while shrunk: epoch becomes 1, and the entire backing
		// array (including index 75 past len 10) must be cleared.
		v.Reset(10)
		if v.epoch != 1 {
			t.Fatalf("wrapped epoch = %d, want 1", v.epoch)
		}
		if v.Has(3) {
			t.Fatal("node 3 remained marked after wrap-around")
		}

		// Now directly verify index 75 in the backing slice was cleared so
		// growing back to 100 at epoch 1 (or any future epoch) cannot collide.
		if v.stamps[:cap(v.stamps)][75] != 0 {
			t.Fatalf("stale tail stamp at index 75 = %d, want 0", v.stamps[:cap(v.stamps)][75])
		}
		v.Reset(100)
		if v.Has(75) {
			t.Fatal("node 75 collided after shrink/wrap/grow")
		}
		// Simulate wrapping directly into Reset(100) at epoch 1 as well.
		v.Reset(100)
		v.stamps[75] = 1
		v.Reset(10)
		v.epoch = math.MaxUint32
		v.Reset(100)
		if v.epoch != 1 {
			t.Fatalf("wrapped epoch = %d, want 1", v.epoch)
		}
		if v.Has(75) {
			t.Fatal("node 75 collided on direct wrap into grown Reset(100)")
		}
	})

	t.Run("sparse wrap clears stale epoch 1 entries", func(t *testing.T) {
		t.Parallel()

		const nodeCount = DefaultDenseThreshold + 50
		var v EpochVisited
		v.Reset(nodeCount)
		if !v.Mark(DefaultDenseThreshold + 10) {
			t.Fatal("failed to mark sparse node at epoch 1")
		}

		v.epoch = math.MaxUint32
		if !v.Mark(5) {
			t.Fatal("failed to mark sparse node at MaxUint32")
		}

		v.Reset(nodeCount)
		if v.epoch != 1 {
			t.Fatalf("wrapped epoch = %d, want 1", v.epoch)
		}
		if v.Has(DefaultDenseThreshold + 10) {
			t.Fatal("sparse epoch-1 entry leaked across wrap-around")
		}
		if v.Has(5) {
			t.Fatal("sparse MaxUint32 entry leaked across wrap-around")
		}
		if !v.Mark(DefaultDenseThreshold + 10) {
			t.Fatal("could not re-mark sparse node after wrap-around")
		}
	})

	t.Run("wrap in sparse mode also clears retained dense backing array", func(t *testing.T) {
		t.Parallel()

		var v EpochVisited
		v.Reset(64)
		if !v.Mark(40) {
			t.Fatal("failed to mark node 40 at epoch 1")
		}
		// Switch to sparse, then wrap to epoch 1 while in sparse mode.
		v.Reset(DefaultDenseThreshold + 10)
		v.epoch = math.MaxUint32
		v.Reset(DefaultDenseThreshold + 10)
		if v.epoch != 1 {
			t.Fatalf("wrapped epoch = %d, want 1", v.epoch)
		}
		// Backing slice must have been cleared on wrap.
		if v.stamps[:cap(v.stamps)][40] != 0 {
			t.Fatalf("retained dense backing stamp[40] = %d, want 0", v.stamps[:cap(v.stamps)][40])
		}
		// Even switching straight back to dense on a wrap clears it.
		v.Reset(64)
		v.stamps[40] = 1
		v.Reset(DefaultDenseThreshold + 10)
		v.epoch = math.MaxUint32
		v.Reset(64)
		if v.Has(40) {
			t.Fatal("node 40 collided after sparse-to-dense wrap-around")
		}
	})

	t.Run("Reset(0) at MaxUint32 still wraps on next positive Reset", func(t *testing.T) {
		t.Parallel()

		var v EpochVisited
		v.Reset(16)
		v.Mark(7) // epoch 1
		v.epoch = math.MaxUint32
		v.Reset(0)
		v.Reset(16)
		if v.epoch != 1 {
			t.Fatalf("epoch = %d, want 1", v.epoch)
		}
		if v.Has(7) {
			t.Fatal("node 7 leaked across Reset(0) + wrap-around")
		}
	})
}

func TestEpochVisitedDropsOversizedSparseMap(t *testing.T) {
	t.Parallel()

	const nodeCount = DefaultDenseThreshold + maxSparseEntries + 100
	var v EpochVisited
	v.Reset(nodeCount)
	for i := range maxSparseEntries + 1 {
		if !v.Mark(int32(i)) {
			t.Fatalf("Mark(%d) = false", i)
		}
	}
	if len(v.sparse) != maxSparseEntries+1 {
		t.Fatalf("len(sparse) = %d, want %d", len(v.sparse), maxSparseEntries+1)
	}

	// Reset(0) (used on pool release) drops oversized sparse map immediately.
	v.Reset(0)
	if v.sparse != nil {
		t.Fatalf("oversized sparse map was not released on Reset(0): len=%d", len(v.sparse))
	}

	// Positive Reset also drops oversized sparse map.
	v.Reset(nodeCount)
	for i := range maxSparseEntries + 1 {
		v.Mark(int32(i))
	}
	v.Reset(nodeCount)
	if v.sparse != nil {
		t.Fatalf("oversized sparse map was not released on positive Reset: len=%d", len(v.sparse))
	}
}

func TestEpochVisitedZeroAllocsAfterWarmup(t *testing.T) {
	t.Run("dense", func(t *testing.T) {
		var v EpochVisited
		v.Reset(1024)
		allocs := testing.AllocsPerRun(1000, func() {
			v.Reset(1024)
			for i := range int32(32) {
				_ = v.Mark(i * 17)
				_ = v.Has(i * 17)
			}
		})
		if allocs != 0 {
			t.Fatalf("dense Reset/Mark/Has allocated %v allocs/op, want 0", allocs)
		}
	})

	t.Run("sparse", func(t *testing.T) {
		const nodeCount = DefaultDenseThreshold + 1000
		var v EpochVisited
		v.Reset(nodeCount)
		for i := range int32(32) {
			_ = v.Mark(DefaultDenseThreshold + i)
		}
		allocs := testing.AllocsPerRun(1000, func() {
			v.Reset(nodeCount)
			for i := range int32(32) {
				_ = v.Mark(DefaultDenseThreshold + i)
				_ = v.Has(DefaultDenseThreshold + i)
			}
		})
		if allocs != 0 {
			t.Fatalf("sparse Reset/Mark/Has allocated %v allocs/op, want 0", allocs)
		}
	})
}

func BenchmarkEpochVisitedDense(b *testing.B) {
	var v EpochVisited
	v.Reset(4096)
	b.ReportAllocs()
	for range b.N {
		v.Reset(4096)
		for i := range int32(64) {
			_ = v.Mark(i * 31)
		}
	}
}

func BenchmarkEpochVisitedSparse(b *testing.B) {
	const nodeCount = DefaultDenseThreshold + 1000
	var v EpochVisited
	v.Reset(nodeCount)
	b.ReportAllocs()
	for range b.N {
		v.Reset(nodeCount)
		for i := range int32(64) {
			_ = v.Mark(DefaultDenseThreshold + i)
		}
	}
}
