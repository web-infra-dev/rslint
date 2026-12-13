package linter

import "github.com/web-infra-dev/rslint/internal/linter/sysmem"

const (
	gib = uint64(1) << 30

	constrainedProgramMemoryBudget = 1200
	constrainedMaxAdmittedPrograms = 2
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
	cpuCap := max(1, gomaxprocs)
	maxProgs := min(cpuCap, maxAdmittedPrograms)
	switch {
	case limit.UnresolvedConstraint || (limit.Known && limit.Bytes <= 4*gib):
		return constrainedProgramMemoryBudget, min(cpuCap, constrainedMaxAdmittedPrograms)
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
