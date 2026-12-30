// Package graph provides reusable graph traversal data structures.
package graph

const (
	// DefaultDenseThreshold is the maximum node count backed by a dense
	// generation-stamped slice before switching to a sparse map.
	DefaultDenseThreshold = 65536

	// maxSparseEntries bounds the retained sparse map size across resets so
	// pooled instances do not pin large maps after a giant traversal.
	maxSparseEntries = 4096
)

// EpochVisited is a reusable visited set for dense non-negative node IDs in
// [0, nodeCount).
//
// Reset is O(1) and allocation-free after warm-up: instead of clearing the
// visited array between searches, each Reset advances a 32-bit generation
// counter (epoch). Backing storage is cleared only on uint32 wrap-around.
//
// Graphs up to DefaultDenseThreshold nodes use a dense []uint32 slice for O(1)
// direct lookups. Larger graphs automatically switch to a sparse
// map[int32]uint32 so memory scales with visited nodes rather than total graph
// size.
//
// The zero value is ready to use; call Reset(nodeCount) before each search.
// EpochVisited is not safe for concurrent use without external synchronization.
type EpochVisited struct {
	stamps    []uint32
	sparse    map[int32]uint32
	epoch     uint32
	limit     int
	useSparse bool
}

// Reset prepares the visited set for a new traversal over node IDs in
// [0, nodeCount). Non-positive nodeCount produces an empty set where every
// Mark and Has call returns false.
func (v *EpochVisited) Reset(nodeCount int) {
	if nodeCount <= 0 {
		v.limit = 0
		v.useSparse = false
		v.stamps = v.stamps[:0]
		if len(v.sparse) > maxSparseEntries {
			v.sparse = nil
		}
		return
	}

	v.epoch++
	if v.epoch == 0 {
		v.epoch = 1
		// Clear the full backing capacity so shrinking before wrap-around and
		// growing back afterward can never expose a stale stamp equal to 1.
		if cap(v.stamps) > 0 {
			clear(v.stamps[:cap(v.stamps)])
		}
		if len(v.sparse) > maxSparseEntries {
			v.sparse = nil
		} else if len(v.sparse) > 0 {
			clear(v.sparse)
		}
	} else if len(v.sparse) > maxSparseEntries {
		v.sparse = nil
	}

	v.limit = nodeCount
	if nodeCount > DefaultDenseThreshold {
		v.useSparse = true
		v.stamps = v.stamps[:0]
		return
	}

	v.useSparse = false
	if cap(v.stamps) < nodeCount {
		newCap := min(max(nodeCount, cap(v.stamps)*2), DefaultDenseThreshold)
		v.stamps = make([]uint32, nodeCount, newCap)
	} else {
		v.stamps = v.stamps[:nodeCount]
	}
}

// Mark records id as visited for the current epoch and reports whether it was
// newly marked (true on the first Mark for id since Reset, false if already
// marked or out of range).
func (v *EpochVisited) Mark(id int32) bool {
	if !v.useSparse {
		if id < 0 || int(id) >= len(v.stamps) {
			return false
		}
		if v.stamps[id] == v.epoch {
			return false
		}
		v.stamps[id] = v.epoch
		return true
	}
	if id < 0 || int(id) >= v.limit {
		return false
	}
	if v.sparse == nil {
		v.sparse = make(map[int32]uint32, 16)
	}
	if v.sparse[id] == v.epoch {
		return false
	}
	v.sparse[id] = v.epoch
	return true
}

// Has reports whether id has been marked since the most recent Reset.
// Out-of-range IDs (id < 0 or id >= nodeCount) always return false.
func (v *EpochVisited) Has(id int32) bool {
	if !v.useSparse {
		if id < 0 || int(id) >= len(v.stamps) {
			return false
		}
		return v.stamps[id] == v.epoch
	}
	if id < 0 || int(id) >= v.limit {
		return false
	}
	return v.sparse[id] == v.epoch
}
