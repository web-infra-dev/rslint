package linter

import (
	"math"

	"github.com/web-infra-dev/rslint/internal/program/budget"
	"github.com/web-infra-dev/rslint/internal/utils/sysmem"
)

const (
	// constrainedProgramMemoryBudget bounds resident file-equivalent units on
	// constrained containers (<= 4 GiB or unresolved cgroup limits).
	constrainedProgramMemoryBudget = 1200
)

var hostMemoryLimit = sysmem.EffectiveMemoryLimit

func effectiveSchedulingLimitsWithCheckerBudget(gomaxprocs int) (memBudget int, maxPrograms int, checkerMemBudget uint64) {
	limit := hostMemoryLimit()
	memBudget, maxPrograms = computeProgramSchedulingLimits(limit, gomaxprocs)
	return memBudget, maxPrograms, budget.CheckerMemoryBudgetBytes(limit)
}

// computeProgramSchedulingLimits scales the resident Program memory budget and
// active typed-Program cap from effective physical/container memory and CPU
// count. Constrained containers (<= 4 GiB or unresolved cgroup constraints)
// keep the 1,200-unit floor, standard 8 GiB / unknown hosts keep 1,650, and
// higher-RAM hosts grow smoothly and concavely as 1,650 * sqrt(M / 8 GiB)
// with no hardcoded upper tier.
func computeProgramSchedulingLimits(limit sysmem.MemoryLimit, gomaxprocs int) (memBudget int, maxPrograms int) {
	maxProgs := budget.MaxConcurrentProgramsForResources(limit, gomaxprocs)
	memBytes := budget.EffectiveMemoryBytes(limit)
	switch {
	case memBytes <= budget.ConstrainedMemoryBytes:
		return constrainedProgramMemoryBudget, maxProgs
	case memBytes <= budget.DefaultMemoryBytes:
		return defaultProgramMemoryBudget, maxProgs
	default:
		scale := math.Sqrt(float64(memBytes) / float64(budget.DefaultMemoryBytes))
		return int(float64(defaultProgramMemoryBudget) * scale), maxProgs
	}
}
