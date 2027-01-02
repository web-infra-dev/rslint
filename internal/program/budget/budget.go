package budget

import (
	"math"

	"github.com/web-infra-dev/rslint/internal/utils/sysmem"
)

const (
	DefaultMaxConcurrentPrograms     = 4
	ConstrainedMaxConcurrentPrograms = 2
	DefaultMemoryBytes               = 8 << 30
	ConstrainedMemoryBytes           = 4 << 30
)

// EffectiveMemoryBytes normalizes limit into the effective memory ceiling used
// by checker-pool and multi-Program admission formulas.
func EffectiveMemoryBytes(limit sysmem.MemoryLimit) uint64 {
	switch {
	case limit.UnresolvedConstraint:
		memBytes := uint64(ConstrainedMemoryBytes)
		if limit.Known && limit.Bytes > 0 && limit.Bytes < memBytes {
			memBytes = limit.Bytes
		}
		return memBytes
	case limit.Known && limit.Bytes > 0:
		return limit.Bytes
	case limit.Known:
		return ConstrainedMemoryBytes
	default:
		return DefaultMemoryBytes
	}
}

// MaxConcurrentProgramsForResources returns the maximum number of resident
// typed TypeScript Programs admitted concurrently for the given memory and CPU
// limits. Constrained containers (<= 4 GiB or unresolved cgroup limits) stay at
// 2, standard 8 GiB / unknown hosts stay at 4, and higher-RAM hosts grow
// smoothly as 4 * (M / 8 GiB)^(1/4) bounded by gomaxprocs with no hardcoded
// upper tier—expanding concurrency on large multi-core servers without piling
// redundant small Program ASTs in memory.
func MaxConcurrentProgramsForResources(limit sysmem.MemoryLimit, gomaxprocs int) int {
	cpuCap := max(1, gomaxprocs)
	if limit.UnresolvedConstraint || (limit.Known && limit.Bytes <= ConstrainedMemoryBytes) {
		return min(cpuCap, ConstrainedMaxConcurrentPrograms)
	}
	if !limit.Known || limit.Bytes <= DefaultMemoryBytes {
		return min(cpuCap, DefaultMaxConcurrentPrograms)
	}
	scale := math.Sqrt(math.Sqrt(float64(limit.Bytes) / float64(DefaultMemoryBytes)))
	slots := int(float64(DefaultMaxConcurrentPrograms) * scale)
	return min(cpuCap, max(DefaultMaxConcurrentPrograms, slots))
}

// CheckerMemoryBudgetBytes returns the concurrent process working-set budget
// used for checker admission and Program scheduling.
//
// At or below 8 GiB (including constrained containers and unknown-memory hosts),
// the budget is strictly 25% of effective memory (memBytes/4). Above 8 GiB, it
// grows smoothly and concavely as 2 GiB * cbrt(memBytes / 8 GiB) with no
// hardcoded upper cliff—keeping workstation peak RSS bounded while still
// scaling cleanly on large build servers.
//
// Admission controllers apply this budget to concurrently executing
// checker-using work; callers that retain prepared Programs across phases
// (such as phased autofix rounds) keep those retained pools outside the
// completed phase's active reservation.
func CheckerMemoryBudgetBytes(limit sysmem.MemoryLimit) uint64 {
	memBytes := EffectiveMemoryBytes(limit)
	if memBytes <= DefaultMemoryBytes {
		return memBytes / 4
	}
	const anchorBudget = float64(DefaultMemoryBytes / 4)
	scale := math.Cbrt(float64(memBytes) / float64(DefaultMemoryBytes))
	return uint64(anchorBudget * scale)
}
