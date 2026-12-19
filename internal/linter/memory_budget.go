package linter

import (
	"math"
	"runtime/metrics"
	"time"

	"github.com/web-infra-dev/rslint/internal/linter/sysmem"
)

const (
	gib = uint64(1) << 30

	constrainedProgramMemoryBudget = 1200
	constrainedMaxAdmittedPrograms = 2
	standardProgramMemoryBudget    = 2600
	maxProgramMemoryBudget         = 3600
	maxScaledProgramMemoryBudget   = 9600

	// Solo extra-checker headroom (in file-equivalent units) allowed for a
	// single active elastic Program beyond its primary checker even when its own
	// base source graph exceeds the multi-Program admission budget. Scales
	// smoothly with effective RAM so high-RAM workstations neither clip large
	// 8k-24k monoliths below 4 checkers nor invert concurrency at graph cliffs.
	constrainedSoloExtraCheckerBudget = 160  // <= 4 GiB or unresolved constraint
	standardSoloExtraCheckerBudget    = 240  // unknown or <= 8 GiB (up to 4 checkers on <=8k graphs)
	midSoloExtraCheckerBudget         = 480  // 16 GiB (up to 7 checkers on <=8k, 4 on 16k monoliths)
	maxSoloExtraCheckerBudget         = 1200 // >= 48 GiB (full burst up to 16 checkers on high-core monoliths)

	maxHostBurstCheckers = 16

	// Runtime heap pressure watermarks (percent of effective ceiling).
	// Wider headroom is kept below physical/container RAM (for GC 2x + Node
	// plugin workers + OS) than below an explicit GOMEMLIMIT.
	goMemLimitSoftStopPct       = 70
	goMemLimitHighYieldPct      = 82
	goMemLimitEmergencyYieldPct = 92

	hostLimitSoftStopPct       = 55
	hostLimitHighYieldPct      = 68
	hostLimitEmergencyYieldPct = 80

	emergencyYieldCooldown        = 50 * time.Millisecond
	heapAdmissionPollInterval     = 25 * time.Millisecond
	admissionYieldReclaimCooldown = 150 * time.Millisecond
	postYieldMemHysteresisPct     = 90
	memYieldHysteresisPct         = 110
)

type runtimeHeapSnapshot struct {
	liveBytes  uint64 // /gc/heap/live:bytes (post-mark live heap, zero sawtooth)
	inUseBytes uint64 // max(heap/objects, active non-free Go memory classes)
	goMemLimit uint64 // /gc/gomemlimit:bytes (0 when unset / MaxInt64)
	gcCycles   uint64 // /gc/cycles/total:gc-cycles
}

type heapPressureThresholds struct {
	softStopBytes       uint64
	burstSoftStopBytes  uint64
	highYieldBytes      uint64
	emergencyYieldBytes uint64
}

var (
	hostMemoryLimit    = sysmem.EffectiveMemoryLimit
	readRuntimeHeap    = defaultReadRuntimeHeap
	heapSampleInterval = 15 * time.Millisecond
	heapClockNow       = time.Now
)

func defaultReadRuntimeHeap() runtimeHeapSnapshot {
	samples := [7]metrics.Sample{
		{Name: "/gc/heap/live:bytes"},
		{Name: "/memory/classes/heap/objects:bytes"},
		{Name: "/gc/gomemlimit:bytes"},
		{Name: "/gc/cycles/total:gc-cycles"},
		{Name: "/memory/classes/total:bytes"},
		{Name: "/memory/classes/heap/released:bytes"},
		{Name: "/memory/classes/heap/free:bytes"},
	}
	metrics.Read(samples[:])
	var snap runtimeHeapSnapshot
	if samples[0].Value.Kind() == metrics.KindUint64 {
		snap.liveBytes = samples[0].Value.Uint64()
	}
	var heapObjects, totalBytes, releasedBytes, freeBytes uint64
	if samples[1].Value.Kind() == metrics.KindUint64 {
		heapObjects = samples[1].Value.Uint64()
	}
	if samples[2].Value.Kind() == metrics.KindUint64 {
		if v := samples[2].Value.Uint64(); v > 0 && v < math.MaxInt64 {
			snap.goMemLimit = v
		}
	}
	if samples[3].Value.Kind() == metrics.KindUint64 {
		snap.gcCycles = samples[3].Value.Uint64()
	}
	if samples[4].Value.Kind() == metrics.KindUint64 {
		totalBytes = samples[4].Value.Uint64()
	}
	if samples[5].Value.Kind() == metrics.KindUint64 {
		releasedBytes = samples[5].Value.Uint64()
	}
	if samples[6].Value.Kind() == metrics.KindUint64 {
		freeBytes = samples[6].Value.Uint64()
	}
	reclaimable := releasedBytes + freeBytes
	if reclaimable < releasedBytes {
		reclaimable = math.MaxUint64
	}
	var activeFootprint uint64
	if totalBytes > reclaimable {
		activeFootprint = totalBytes - reclaimable
	}
	snap.inUseBytes = max(heapObjects, activeFootprint)
	return snap
}

func pctOf(v uint64, pct uint64) uint64 {
	return (v/100)*pct + (v%100)*pct/100
}

func computeHeapPressureThresholds(limit sysmem.MemoryLimit, goMemLimit uint64) heapPressureThresholds {
	var hostBytes uint64
	switch {
	case limit.UnresolvedConstraint:
		hostBytes = 4 * gib
		if limit.Known && limit.Bytes > 0 && limit.Bytes < hostBytes {
			hostBytes = limit.Bytes
		}
	case limit.Known && limit.Bytes > 0:
		hostBytes = limit.Bytes
	}
	// Apply tighter GOMEMLIMIT watermarks only when GOMEMLIMIT is the binding
	// ceiling; if container/host RAM is tighter than an inherited GOMEMLIMIT,
	// keep wider host headroom below hostBytes to avoid OOM kills.
	if goMemLimit > 0 && (hostBytes == 0 || goMemLimit <= hostBytes) {
		soft := pctOf(goMemLimit, goMemLimitSoftStopPct)
		return heapPressureThresholds{
			softStopBytes:       soft,
			burstSoftStopBytes:  pctOf(soft, 80),
			highYieldBytes:      pctOf(goMemLimit, goMemLimitHighYieldPct),
			emergencyYieldBytes: pctOf(goMemLimit, goMemLimitEmergencyYieldPct),
		}
	}
	if hostBytes == 0 {
		return heapPressureThresholds{}
	}
	soft := pctOf(hostBytes, hostLimitSoftStopPct)
	return heapPressureThresholds{
		softStopBytes:       soft,
		burstSoftStopBytes:  pctOf(soft, 80),
		highYieldBytes:      pctOf(hostBytes, hostLimitHighYieldPct),
		emergencyYieldBytes: pctOf(hostBytes, hostLimitEmergencyYieldPct),
	}
}

func effectiveSchedulingLimits(gomaxprocs int) (memBudget int, maxPrograms int) {
	return computeProgramSchedulingLimits(hostMemoryLimit(), gomaxprocs)
}

func effectiveElasticSchedulingLimits(gomaxprocs int) (memBudget int, maxPrograms int, soloExtraMemBudget int, limit sysmem.MemoryLimit) {
	limit = hostMemoryLimit()
	memBudget, maxPrograms = computeProgramSchedulingLimits(limit, gomaxprocs)
	return memBudget, maxPrograms, soloExtraCheckerMemoryBudget(limit), limit
}

func soloExtraCheckerMemoryBudget(limit sysmem.MemoryLimit) int {
	switch {
	case limit.UnresolvedConstraint || (limit.Known && limit.Bytes <= 4*gib):
		return constrainedSoloExtraCheckerBudget
	case !limit.Known || limit.Bytes <= 8*gib:
		return standardSoloExtraCheckerBudget
	case limit.Bytes <= 16*gib:
		span := midSoloExtraCheckerBudget - standardSoloExtraCheckerBudget
		return standardSoloExtraCheckerBudget + int((limit.Bytes-8*gib)*uint64(span)/(8*gib))
	case limit.Bytes < 48*gib:
		span := maxSoloExtraCheckerBudget - midSoloExtraCheckerBudget
		return midSoloExtraCheckerBudget + int((limit.Bytes-16*gib)*uint64(span)/(32*gib))
	default:
		return maxSoloExtraCheckerBudget
	}
}

const burstScaleAbove8MinSoloBudget = 840 // ~32 GiB on the 16..48 GiB solo budget ramp

func burstCapForHost(maxWorkers int, soloBudget int) int {
	if maxWorkers <= 1 || soloBudget <= standardSoloExtraCheckerBudget {
		return 0
	}
	if soloBudget < burstScaleAbove8MinSoloBudget {
		return min(maxWorkers, 8)
	}
	// On high-RAM, high-core servers (>= 32 GiB, >= 20c), smoothly ramp solo
	// light-dep burst from 8 (at 32 GiB) up to 16 (at >= 48 GiB), bounded by
	// min(maxWorkers, max(8, maxWorkers/2)).
	ramCap := 8
	if span := maxSoloExtraCheckerBudget - burstScaleAbove8MinSoloBudget; span > 0 {
		extra := min(soloBudget-burstScaleAbove8MinSoloBudget, span)
		ramCap = 8 + (extra*(maxHostBurstCheckers-8))/span
	}
	cpuCap := max(8, min(maxHostBurstCheckers, maxWorkers/2))
	return min(maxWorkers, min(ramCap, cpuCap))
}

// computeProgramSchedulingLimits scales the resident Program memory budget and
// active Program cap from effective physical/container memory and CPU count.
// Up to 19 cores or 16 GiB RAM, active Programs stay bounded at
// maxAdmittedPrograms (4); on >= 20-core, > 16 GiB build servers, active
// Programs scale smoothly via min(floor(ram/4 GiB), floor(gomaxprocs/4)) up to
// maxAdmittedProgramsCeiling (16) alongside a proportional memory budget so
// 32-64 core machines saturate multi-package repos without RAM cliffs.
func computeProgramSchedulingLimits(limit sysmem.MemoryLimit, gomaxprocs int) (memBudget int, maxPrograms int) {
	cpuCap := max(1, gomaxprocs)
	baseProgs := min(cpuCap, maxAdmittedPrograms)
	var baseBudget int
	switch {
	case limit.UnresolvedConstraint || (limit.Known && limit.Bytes <= 4*gib):
		return constrainedProgramMemoryBudget, min(cpuCap, constrainedMaxAdmittedPrograms)
	case !limit.Known || limit.Bytes <= 8*gib:
		baseBudget = defaultProgramMemoryBudget
	case limit.Bytes <= 16*gib:
		span := standardProgramMemoryBudget - defaultProgramMemoryBudget
		baseBudget = defaultProgramMemoryBudget + int((limit.Bytes-8*gib)*uint64(span)/(8*gib))
	case limit.Bytes < 48*gib:
		span := maxProgramMemoryBudget - standardProgramMemoryBudget
		baseBudget = standardProgramMemoryBudget + int((limit.Bytes-16*gib)*uint64(span)/(32*gib))
	default:
		baseBudget = maxProgramMemoryBudget
	}
	ramMaxProgs := maxAdmittedPrograms
	if limit.Known && limit.Bytes > 16*gib {
		ramMaxProgs = max(maxAdmittedPrograms, int(min(uint64(maxAdmittedProgramsCeiling), limit.Bytes/(4*gib))))
	}
	maxProgs := baseProgs
	if ramMaxProgs > maxAdmittedPrograms && cpuCap/4 > maxAdmittedPrograms {
		maxProgs = min(cpuCap, min(ramMaxProgs, cpuCap/4))
	}
	memBudget = baseBudget
	if maxProgs > maxAdmittedPrograms {
		memBudget = min(maxScaledProgramMemoryBudget, (baseBudget*maxProgs)/maxAdmittedPrograms)
	}
	return memBudget, maxProgs
}
