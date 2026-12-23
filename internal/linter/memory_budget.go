package linter

import "github.com/web-infra-dev/rslint/internal/linter/sysmem"

const (
	gib = uint64(1) << 30

	constrainedProgramMemoryBudget = 1200
	constrainedMaxAdmittedPrograms = 2
	standardProgramMemoryBudget    = 2600
	midMemProgramMemoryBudget      = 3600
	highMemProgramMemoryBudget     = 6000
	maxProgramMemoryBudget         = 7200

	maxHighMemAdmittedPrograms = 6

	// Admission ceilings on active TypeScript checker slots across concurrently
	// admitted units within a single admission run (including post-native
	// typed-plugin tails until reclaimed or closed). Like maxPrograms and
	// memBudget, this bounds active admission concurrency based on pre-load
	// hints (which the standard one-shot loader computes via
	// PlannedCheckerCountUpperBound) and post-build reclaimable reconciliation:
	// for streamed 1-Program-per-load CLI lint it also bounds resident pools,
	// whereas multi-Program phased callers (such as --fix) retain their
	// preloaded Programs across phase boundaries.
	constrainedMaxActiveCheckers = 12
	standardMaxActiveCheckers    = 20
)

type schedulingLimits struct {
	memBudget         int
	maxPrograms       int
	maxActiveCheckers int
}

var hostMemoryLimit = sysmem.EffectiveMemoryLimit

func effectiveSchedulingLimits(gomaxprocs int) schedulingLimits {
	return computeSchedulingLimits(hostMemoryLimit(), gomaxprocs)
}

// computeProgramSchedulingLimits scales the resident Program memory budget and
// active Program cap from effective physical/container/GOMEMLIMIT memory and
// CPU count.
func computeProgramSchedulingLimits(limit sysmem.MemoryLimit, gomaxprocs int) (memBudget int, maxPrograms int) {
	limits := computeSchedulingLimits(limit, gomaxprocs)
	return limits.memBudget, limits.maxPrograms
}

// cpuActiveCheckersCap bounds concurrent active TypeScript checker slots by
// CPU count: low-core runners keep active checkers tight (floor 4 for a single
// default 4-checker Program; 8 on 4 cores = two 4-checker Programs for
// tail-drain overlap), scaling smoothly to standardMaxActiveCheckers (20) by 8
// cores so 8-core hosts preserve full 4-Program + typed-plugin tail overlap
// without oversubscribing low-core runners.
func cpuActiveCheckersCap(cpuCap int) int {
	if cpuCap <= 2 {
		return 4
	}
	if cpuCap >= 8 {
		return standardMaxActiveCheckers
	}
	return 3*cpuCap - 4
}

// cpuMemoryBudgetCap scales the useful resident Program working-set budget with
// CPU parallelism: <=4 cores stay within standardProgramMemoryBudget (2600),
// scaling linearly across 4..16 cores up to maxProgramMemoryBudget (7200).
func cpuMemoryBudgetCap(cpuCap int) int {
	if cpuCap <= 4 {
		return standardProgramMemoryBudget
	}
	if cpuCap >= 16 {
		return maxProgramMemoryBudget
	}
	span := maxProgramMemoryBudget - standardProgramMemoryBudget
	return standardProgramMemoryBudget + (cpuCap-4)*span/12
}

func computeSchedulingLimits(limit sysmem.MemoryLimit, gomaxprocs int) schedulingLimits {
	cpuCap := max(1, gomaxprocs)
	var memBudget, memMaxPrograms, memMaxActiveCheckers int
	switch {
	case limit.UnresolvedConstraint || (limit.Known && limit.Bytes <= 4*gib):
		memBudget = constrainedProgramMemoryBudget
		memMaxPrograms = constrainedMaxAdmittedPrograms
		memMaxActiveCheckers = constrainedMaxActiveCheckers
	case !limit.Known || limit.Bytes <= 8*gib:
		memBudget = defaultProgramMemoryBudget
		memMaxPrograms = maxAdmittedPrograms
		memMaxActiveCheckers = standardMaxActiveCheckers
	case limit.Bytes <= 16*gib:
		span := standardProgramMemoryBudget - defaultProgramMemoryBudget
		memBudget = defaultProgramMemoryBudget + int((limit.Bytes-8*gib)*uint64(span)/(8*gib))
		memMaxPrograms = maxAdmittedPrograms
		memMaxActiveCheckers = standardMaxActiveCheckers
	case limit.Bytes < 32*gib:
		span := midMemProgramMemoryBudget - standardProgramMemoryBudget
		memBudget = standardProgramMemoryBudget + int((limit.Bytes-16*gib)*uint64(span)/(16*gib))
		memMaxPrograms = maxAdmittedPrograms
		memMaxActiveCheckers = standardMaxActiveCheckers
	case limit.Bytes <= 64*gib:
		span := highMemProgramMemoryBudget - midMemProgramMemoryBudget
		memBudget = midMemProgramMemoryBudget + int((limit.Bytes-32*gib)*uint64(span)/(32*gib))
		memMaxPrograms = min(maxHighMemAdmittedPrograms, maxAdmittedPrograms+1+int((limit.Bytes-32*gib)/(16*gib)))
		memMaxActiveCheckers = standardMaxActiveCheckers
	case limit.Bytes < 96*gib:
		span := maxProgramMemoryBudget - highMemProgramMemoryBudget
		memBudget = highMemProgramMemoryBudget + int((limit.Bytes-64*gib)*uint64(span)/(32*gib))
		memMaxPrograms = maxHighMemAdmittedPrograms
		memMaxActiveCheckers = standardMaxActiveCheckers
	default:
		memBudget = maxProgramMemoryBudget
		memMaxPrograms = maxHighMemAdmittedPrograms
		memMaxActiveCheckers = standardMaxActiveCheckers
	}
	return schedulingLimits{
		memBudget:         min(memBudget, cpuMemoryBudgetCap(cpuCap)),
		maxPrograms:       min(memMaxPrograms, cpuCap),
		maxActiveCheckers: min(memMaxActiveCheckers, cpuActiveCheckersCap(cpuCap)),
	}
}
