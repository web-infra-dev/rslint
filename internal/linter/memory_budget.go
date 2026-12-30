package linter

import (
	"math"

	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/utils/sysmem"
)

const (
	gib = uint64(1) << 30

	// constrainedProgramMemoryBudget bounds resident file-equivalent units on
	// constrained containers (<= 4 GiB or unresolved cgroup limits).
	constrainedProgramMemoryBudget = 1200
)

var hostMemoryLimit = sysmem.EffectiveMemoryLimit

func effectiveSchedulingLimits(gomaxprocs int) (memBudget int, maxPrograms int) {
	return computeProgramSchedulingLimits(hostMemoryLimit(), gomaxprocs)
}

func effectiveSchedulingLimitsWithCheckerBudget(gomaxprocs int) (memBudget int, maxPrograms int, checkerMemBudget uint64) {
	limit := hostMemoryLimit()
	memBudget, maxPrograms = computeProgramSchedulingLimits(limit, gomaxprocs)
	return memBudget, maxPrograms, program.CheckerMemoryBudgetBytes(limit)
}

// computeProgramSchedulingLimits scales the resident Program memory budget and
// active typed-Program cap from effective physical/container memory and CPU
// count. Constrained containers (<= 4 GiB or unresolved cgroup constraints)
// keep the 1,200-unit floor, standard 8 GiB / unknown hosts keep 1,650, and
// higher-RAM hosts grow smoothly and concavely as 1,650 * sqrt(M / 8 GiB)
// with no hardcoded upper tier.
func computeProgramSchedulingLimits(limit sysmem.MemoryLimit, gomaxprocs int) (memBudget int, maxPrograms int) {
	maxProgs := program.MaxConcurrentProgramsForResources(limit, gomaxprocs)
	switch {
	case limit.UnresolvedConstraint || (limit.Known && limit.Bytes <= 4*gib):
		return constrainedProgramMemoryBudget, maxProgs
	case !limit.Known || limit.Bytes <= 8*gib:
		return defaultProgramMemoryBudget, maxProgs
	default:
		scale := math.Sqrt(float64(limit.Bytes) / float64(8*gib))
		return int(float64(defaultProgramMemoryBudget) * scale), maxProgs
	}
}
