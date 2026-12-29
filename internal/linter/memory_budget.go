package linter

import (
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/utils/sysmem"
)

const (
	gib = uint64(1) << 30

	constrainedProgramMemoryBudget = 1200
	standardProgramMemoryBudget    = 2600
	maxProgramMemoryBudget         = 3600
)

var hostMemoryLimit = sysmem.EffectiveMemoryLimit

func effectiveSchedulingLimits(gomaxprocs int) (memBudget int, maxPrograms int) {
	return computeProgramSchedulingLimits(hostMemoryLimit(), gomaxprocs)
}

// computeProgramSchedulingLimits scales the resident Program memory budget and
// active Program cap from effective physical/container memory and CPU count.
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
	case limit.Bytes < 48*gib:
		span := maxProgramMemoryBudget - standardProgramMemoryBudget
		return standardProgramMemoryBudget + int((limit.Bytes-16*gib)*uint64(span)/(32*gib)), maxProgs
	default:
		return maxProgramMemoryBudget, maxProgs
	}
}
