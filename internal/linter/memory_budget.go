package linter

import (
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/utils/sysmem"
)

const (
	gib = uint64(1) << 30

	constrainedProgramMemoryBudget = 1200
	standardProgramMemoryBudget    = 2600
	maxProgramMemoryBudget         = 8192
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
// active Program cap from effective physical/container memory and CPU count.
//
// Constrained containers (<= 4 GiB or unresolved cgroup constraints) keep the
// conservative 1,200-unit budget and 2-Program cap; standard 8 GiB / unknown
// hosts keep 1,650 / 4; higher-RAM hosts ramp smoothly up to 8,192 units (~12.5%
// of 64 GiB RAM in ~1 MiB units) and up to 12 concurrent Programs so multi-project
// monorepos saturate high core counts without artificial serialization.
func computeProgramSchedulingLimits(limit sysmem.MemoryLimit, gomaxprocs int) (memBudget int, maxPrograms int) {
	maxProgs := program.MaxConcurrentProgramsForResources(limit, gomaxprocs)
	switch {
	case limit.UnresolvedConstraint || (limit.Known && limit.Bytes <= 4*gib):
		return constrainedProgramMemoryBudget, maxProgs
	case !limit.Known:
		return defaultProgramMemoryBudget, maxProgs
	case limit.Bytes <= 8*gib:
		return defaultProgramMemoryBudget, maxProgs
	case limit.Bytes <= 16*gib:
		span := standardProgramMemoryBudget - defaultProgramMemoryBudget
		return defaultProgramMemoryBudget + int((limit.Bytes-8*gib)*uint64(span)/(8*gib)), maxProgs
	case limit.Bytes < 64*gib:
		span := maxProgramMemoryBudget - standardProgramMemoryBudget
		return standardProgramMemoryBudget + int((limit.Bytes-16*gib)*uint64(span)/(48*gib)), maxProgs
	default:
		return maxProgramMemoryBudget, maxProgs
	}
}
