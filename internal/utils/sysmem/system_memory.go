// cspell:ignore cgroup fstype gomemlimit hier mountinfo mountpoint pathnames procfs readlink tmpfs

package sysmem

import (
	"errors"
	"io/fs"
	"math"
	"math/bits"
	"os"
	"path"
	"runtime/debug"
	"runtime/metrics"
	"strconv"
	"strings"
	"sync"
)

// unlimitedCgroupBytesThreshold treats Linux cgroup v1 PAGE_COUNTER_MAX
// (~0x7ffffffffffff000) and larger values (>= 1 EiB) as unbounded.
const unlimitedCgroupBytesThreshold uint64 = 1 << 60

const (
	windowsJobLimitProcessMemory = 0x00000100
	windowsJobLimitJobMemory     = 0x00000200
)

// MemoryLimit describes the process's effective memory ceiling probed from host
// physical RAM, container/job quotas, and Go's soft memory limit.
type MemoryLimit struct {
	Bytes uint64
	Known bool
	// UnresolvedConstraint reports that the OS indicates an active container
	// memory hierarchy whose own limit could not be resolved from visible mounts,
	// so host physical RAM alone cannot be trusted as the upper bound.
	UnresolvedConstraint bool
}

var (
	physicalMemoryOnce    sync.Once
	physicalMemoryBytes   uint64
	physicalMemoryKnown   bool
	goMemLimitMu          sync.Mutex
	autoAppliedGoMemLimit int64
)

func cachedHostPhysicalMemoryBytes() (uint64, bool) {
	physicalMemoryOnce.Do(func() {
		physicalMemoryBytes, physicalMemoryKnown = hostPhysicalMemoryBytes()
	})
	return physicalMemoryBytes, physicalMemoryKnown
}

// ContainerMemoryLimit returns the active dynamic container or job memory quota
// (Linux cgroup v1/v2 or Windows Job Object / stricter commit limit), without
// including host physical RAM or Go's soft memory limit (GOMEMLIMIT), along
// with whether an active container memory hierarchy could not be resolved.
func ContainerMemoryLimit() (uint64, bool, bool) {
	return platformContainerMemoryLimit()
}

// ApplyContainerGoMemoryLimit sets Go's soft memory limit
// (debug.SetMemoryLimit) only when an active container or job memory quota is
// detected, leaving headroom for non-heap memory, OS overhead, and sibling
// processes sharing the quota.
//
// It is a no-op when GOMEMLIMIT is set in the environment (including
// GOMEMLIMIT=off), when a Go soft memory limit is already active, when no
// container/job quota is detected (such as macOS or non-containerized
// workstations), or when the detected quota is at or below floor.
//
// The auto-applied target is tracked so EffectiveMemoryLimit ignores it and
// avoids double-discounting the container quota in scheduler memory tiers.
// The marker is cleared when a subsequent EffectiveMemoryLimit or runtime-limit
// read observes a disabled (math.MaxInt64) or different limit value; because
// Go's /gc/gomemlimit:bytes metric only exposes the current numeric value (with
// no generation counter), consecutive raw debug.SetMemoryLimit calls that
// disable and immediately re-apply the exact same byte value without an
// intervening read remain indistinguishable from the auto-applied limit.
func ApplyContainerGoMemoryLimit(fraction float64, minReserve, maxReserve, floor uint64) (applied int64, ok bool) {
	return applyContainerGoMemoryLimit(
		os.LookupEnv,
		platformContainerMemoryLimit,
		debug.SetMemoryLimit,
		fraction,
		minReserve,
		maxReserve,
		floor,
	)
}

func computeContainerGoMemoryLimit(
	limit uint64,
	fraction float64,
	minReserve, maxReserve, floor uint64,
) (int64, bool) {
	if math.IsNaN(fraction) || math.IsInf(fraction, 0) || fraction <= 0 || fraction >= 1 {
		return 0, false
	}
	if maxReserve < minReserve {
		return 0, false
	}
	if limit == 0 || limit <= floor || limit >= math.MaxInt64 {
		return 0, false
	}

	reserve := uint64(float64(limit) * (1 - fraction))
	if reserve < minReserve {
		reserve = minReserve
	}
	if reserve > maxReserve {
		reserve = maxReserve
	}

	var target uint64
	if limit > reserve {
		target = limit - reserve
	}
	if target < floor {
		target = floor
	}
	if target == 0 || target >= limit || target >= math.MaxInt64 {
		return 0, false
	}
	return int64(target), true
}

func applyContainerGoMemoryLimit(
	lookupEnv func(string) (string, bool),
	containerLimit func() (uint64, bool, bool),
	setMemoryLimit func(int64) int64,
	fraction float64,
	minReserve, maxReserve, floor uint64,
) (int64, bool) {
	// Strict guard 1a: respect any explicit GOMEMLIMIT environment variable
	// (including GOMEMLIMIT=off).
	if _, set := lookupEnv("GOMEMLIMIT"); set {
		return 0, false
	}

	goMemLimitMu.Lock()
	defer goMemLimitMu.Unlock()

	// Strict guard 1b: respect any soft memory limit already active in the Go
	// runtime (via GOMEMLIMIT at startup or an earlier debug.SetMemoryLimit).
	if setMemoryLimit(-1) < math.MaxInt64 {
		return 0, false
	}
	autoAppliedGoMemLimit = 0

	// Strict guard 2: activate only when a dynamic container or job memory
	// quota is active (no-op on macOS and non-containerized workstations).
	limit, ok, _ := containerLimit()
	if !ok || limit == 0 {
		return 0, false
	}

	target, ok := computeContainerGoMemoryLimit(limit, fraction, minReserve, maxReserve, floor)
	if !ok {
		return 0, false
	}

	// Update the runtime limit and auto-applied marker while holding
	// goMemLimitMu so concurrent EffectiveMemoryLimit reads cannot observe the
	// new limit before the marker is recorded or clear the marker mid-apply.
	prev := setMemoryLimit(target)
	if prev < math.MaxInt64 {
		setMemoryLimit(prev)
		return 0, false
	}
	autoAppliedGoMemLimit = target
	return target, true
}

// EffectiveMemoryLimit returns the process's effective physical, container, or
// job memory ceiling intersected with any active explicit Go soft memory limit
// (GOMEMLIMIT via runtime/metrics), along with whether an active container
// memory hierarchy could not be resolved.
func EffectiveMemoryLimit() MemoryLimit {
	return resolveEffectiveMemoryLimit(
		cachedHostPhysicalMemoryBytes,
		platformDynamicMemoryLimit,
		currentGoMemoryLimit,
	)
}

func currentGoMemoryLimit() (uint64, bool) {
	goMemLimitMu.Lock()
	defer goMemLimitMu.Unlock()

	var samples [1]metrics.Sample
	samples[0].Name = "/gc/gomemlimit:bytes"
	metrics.Read(samples[:])
	if samples[0].Value.Kind() != metrics.KindUint64 {
		return 0, false
	}
	limit := samples[0].Value.Uint64()
	// Go's /gc/gomemlimit:bytes metric exposes only the current numeric limit
	// (no generation counter), so autoAppliedGoMemLimit is cleared when a read
	// observes a disabled (math.MaxInt64) or different value.
	if limit >= math.MaxInt64 {
		autoAppliedGoMemLimit = 0
		return 0, false
	}
	if autoAppliedGoMemLimit > 0 {
		if limit == uint64(autoAppliedGoMemLimit) {
			return 0, false
		}
		autoAppliedGoMemLimit = 0
	}
	return limit, true
}

func resolveEffectiveMemoryLimit(
	physical func() (uint64, bool),
	dynamic func() (uint64, bool, bool),
	goSoftLimit func() (uint64, bool),
) MemoryLimit {
	var result MemoryLimit
	merge := func(candidate uint64, ok bool) {
		if !ok {
			return
		}
		if !result.Known || candidate < result.Bytes {
			result.Bytes = candidate
			result.Known = true
		}
	}
	if total, ok := physical(); ok && total > 0 {
		merge(total, true)
	}
	if quota, ok, unresolved := dynamic(); ok || unresolved {
		merge(quota, ok)
		result.UnresolvedConstraint = unresolved
	}
	if softLimit, ok := goSoftLimit(); ok {
		merge(softLimit, true)
	}
	return result
}

func parseWindowsJobMemoryLimit(limitFlags uint32, processLimit, jobLimit uint64) (uint64, bool) {
	var limit uint64
	found := false
	if limitFlags&windowsJobLimitProcessMemory != 0 && processLimit > 0 {
		limit = processLimit
		found = true
	}
	if limitFlags&windowsJobLimitJobMemory != 0 && jobLimit > 0 && (!found || jobLimit < limit) {
		limit = jobLimit
		found = true
	}
	return limit, found
}

func windowsSystemCommitLimitBytes(commitLimitPages, pageSize uint64) (uint64, bool) {
	if commitLimitPages == 0 || pageSize == 0 {
		return 0, false
	}
	hi, lo := bits.Mul64(commitLimitPages, pageSize)
	if hi != 0 {
		return 0, false
	}
	return lo, true
}

func resolveWindowsContainerMemoryLimit(
	processCommitLimit uint64,
	systemCommitLimit uint64,
	jobLimit uint64,
	hasJobLimit bool,
) (uint64, bool) {
	// On Windows, GlobalMemoryStatusEx().ullTotalPageFile reports the smaller
	// of the system-wide commit limit and any enclosing Job Object commit limit
	// (including outer nested Jobs that QueryInformationJobObject cannot
	// inspect). Comparing against GetPerformanceInfo().CommitLimit * PageSize
	// distinguishes genuine Job constraints from standalone workstations with
	// paging files disabled.
	hasOuterJobCommitLimit := systemCommitLimit > 0 &&
		processCommitLimit > 0 &&
		processCommitLimit < systemCommitLimit

	if hasJobLimit && jobLimit > 0 {
		if hasOuterJobCommitLimit && processCommitLimit < jobLimit {
			return processCommitLimit, true
		}
		return jobLimit, true
	}
	if hasOuterJobCommitLimit {
		return processCommitLimit, true
	}
	return 0, false
}

type cgroupMountKind uint8

const (
	cgroupMountExcluded cgroupMountKind = iota
	cgroupMountInNamespace
	cgroupMountAncestor
)

type cgroupMount struct {
	id            int
	parentID      int
	root          string
	ancestorDepth int
	mountPoint    string
	kind          cgroupMountKind
}

type mountNode struct {
	id         int
	parentID   int
	dev        string
	root       string
	mountPoint string
	fstype     string
}

type parsedMountTable struct {
	v2               []cgroupMount
	v1Memory         []cgroupMount
	allMounts        []mountNode
	mountByID        map[int]mountNode
	childrenByParent map[int][]mountNode
}

const virtualMountRootID = -1

type v2ConstraintState struct {
	maxNeeded   bool
	maxSettled  bool
	highNeeded  bool
	highSettled bool
	dirVerified bool
}

func isNumericProcPID(s string) bool {
	if s == "" || s[0] < '1' || s[0] > '9' {
		return false
	}
	for i := 1; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func procPathMatches(
	mounts parsedMountTable,
	procMount mountNode,
	targetPath string,
	wantInternal string,
) bool {
	sid := servingMountID(targetPath, mounts.childrenByParent)
	m, ok := mounts.mountByID[sid]
	if !ok || m.fstype != "proc" || m.dev != procMount.dev {
		return false
	}
	cleanedTarget := cleanRootedPath(targetPath)
	var suffix string
	if m.mountPoint == "/" {
		suffix = cleanedTarget
	} else if cleanedTarget == m.mountPoint {
		suffix = "/"
	} else if strings.HasPrefix(cleanedTarget, m.mountPoint+"/") {
		suffix = cleanedTarget[len(m.mountPoint):]
	} else {
		return false
	}
	gotInternal := cleanRootedPath(joinCgroupMountDir(m.root, suffix))
	return gotInternal == cleanRootedPath(wantInternal)
}

func verifyProcSelfMountTree(
	procRoot string,
	pidTarget string,
	mounts parsedMountTable,
	hasCgroupFile bool,
) bool {
	if len(mounts.allMounts) == 0 {
		return false
	}
	procMountID := servingMountID(procRoot, mounts.childrenByParent)
	procMount, ok := mounts.mountByID[procMountID]
	if !ok || procMount.fstype != "proc" || procMount.mountPoint != procRoot || procMount.root != "/" {
		return false
	}
	procDir := path.Join(procRoot, pidTarget)
	wantDir := "/" + pidTarget
	if !procPathMatches(mounts, procMount, path.Join(procRoot, "self"), "/self") {
		return false
	}
	if !procPathMatches(mounts, procMount, procDir, wantDir) {
		return false
	}
	if !procPathMatches(mounts, procMount, path.Join(procDir, "mountinfo"), wantDir+"/mountinfo") {
		return false
	}
	if hasCgroupFile && !procPathMatches(mounts, procMount, path.Join(procDir, "cgroup"), wantDir+"/cgroup") {
		return false
	}
	return true
}

func probeLinuxCgroupMemoryLimit(
	readFile func(string) ([]byte, error),
	evalSymlinks func(string) (string, error),
	readlink func(string) (string, error),
	isProcPath func(string) bool,
	isCgroupV2Dir func(string) bool,
) (uint64, bool, bool) {
	procRoot := "/proc"
	procRootValid := true
	if evalSymlinks != nil {
		resolvedRoot, errEval := evalSymlinks("/proc")
		if errEval != nil || resolvedRoot == "" {
			procRootValid = false
		} else {
			procRoot = cleanRootedPath(resolvedRoot)
		}
	}
	pidTarget, errLink := readlink(path.Join(procRoot, "self"))
	procValid := procRootValid && errLink == nil && isNumericProcPID(pidTarget)
	procDir := path.Join(procRoot, "self")
	if procValid {
		procDir = path.Join(procRoot, pidTarget)
	}

	mountinfoPath := path.Join(procDir, "mountinfo")
	cgroupPath := path.Join(procDir, "cgroup")
	mountinfoBytes, errMount := readFile(mountinfoPath)
	procCgroupBytes, errCgroup := readFile(cgroupPath)

	mounts := parseMountTable(string(mountinfoBytes))
	limit, found, unresolved := parseCgroupMemoryLimitFromMounts(mounts, string(procCgroupBytes), readFile, isCgroupV2Dir)
	if !procValid || errMount != nil || (errCgroup != nil && !errors.Is(errCgroup, fs.ErrNotExist)) {
		return limit, found, true
	}
	if isProcPath != nil {
		if !isProcPath(mountinfoPath) || (errCgroup == nil && !isProcPath(cgroupPath)) {
			return limit, found, true
		}
	}
	if !verifyProcSelfMountTree(procRoot, pidTarget, mounts, errCgroup == nil) {
		return limit, found, true
	}
	return limit, found, unresolved
}

// parseCgroupMemoryLimit inspects the active Linux memory cgroup hierarchy
// (cgroup v1 when a "memory" controller entry exists in /proc/self/cgroup, else
// unified cgroup v2) resolved via /proc/self/mountinfo's parent-ID mount tree,
// combining readable control files across mounts while retaining unresolved
// status when any applicable constraint remains hidden or covered.
func parseCgroupMemoryLimit(
	mountinfo string,
	procSelfCgroup string,
	readFile func(string) ([]byte, error),
	isCgroupV2Dir func(string) bool,
) (uint64, bool, bool) {
	return parseCgroupMemoryLimitFromMounts(parseMountTable(mountinfo), procSelfCgroup, readFile, isCgroupV2Dir)
}

func parseCgroupMemoryLimitFromMounts(
	mounts parsedMountTable,
	procSelfCgroup string,
	readFile func(string) ([]byte, error),
	isCgroupV2Dir func(string) bool,
) (uint64, bool, bool) {
	v2Mounts := mounts.v2
	v1Mounts := mounts.v1Memory
	childrenByParent := mounts.childrenByParent
	hasMountinfo := len(mounts.allMounts) > 0

	var minLimit uint64
	found := false
	record := func(candidate uint64, ok bool) {
		if ok && (!found || candidate < minLimit) {
			minLimit = candidate
			found = true
		}
	}

	var checkedV2Dirs map[string]bool
	checkV2Dir := func(dir string) bool {
		if isCgroupV2Dir == nil {
			return false
		}
		if res, ok := checkedV2Dirs[dir]; ok {
			return res
		}
		if checkedV2Dirs == nil {
			checkedV2Dirs = make(map[string]bool)
		}
		res := isCgroupV2Dir(dir)
		checkedV2Dirs[dir] = res
		return res
	}

	seenV1Entry := false
	v1RelPath := ""
	v1RelInNS := false
	seenV2Entry := false
	v2RelPath := ""
	v2RelInNS := false
	for line := range strings.SplitSeq(procSelfCgroup, "\n") {
		line = strings.Trim(line, " \t\r\n")
		if line == "" {
			continue
		}
		firstColon := strings.IndexByte(line, ':')
		if firstColon < 0 {
			continue
		}
		rest := line[firstColon+1:]
		secondColon := strings.IndexByte(rest, ':')
		if secondColon < 0 {
			continue
		}
		controllers := rest[:secondColon]
		relPath, _, relKind := classifyCgroupMountRoot(rest[secondColon+1:])
		if controllers == "" {
			seenV2Entry = true
			if relKind == cgroupMountInNamespace {
				v2RelPath = relPath
				v2RelInNS = true
			}
		} else if hasMemoryController(controllers) {
			seenV1Entry = true
			if relKind == cgroupMountInNamespace {
				v1RelPath = relPath
				v1RelInNS = true
			}
		}
	}

	if !hasMountinfo {
		hidden := false
		probeV2FallbackDir := func(dir string) {
			rMax := readCgroupLimitFile(path.Join(dir, "memory.max"), readFile)
			rHigh := readCgroupLimitFile(path.Join(dir, "memory.high"), readFile)
			record(rMax.value, rMax.hasLimit)
			record(rHigh.value, rHigh.hasLimit)
			if (!rMax.readable && !rMax.notExist) || (!rHigh.readable && !rHigh.notExist) {
				hidden = true
			}
		}
		probeV1FallbackDir := func(dir string) {
			rLim := readCgroupLimitFile(path.Join(dir, "memory.limit_in_bytes"), readFile)
			rStat := readCgroupV1HierarchicalStat(path.Join(dir, "memory.stat"), readFile)
			record(rLim.value, rLim.hasLimit)
			record(rStat.value, rStat.hasLimit)
			if (!rLim.readable && !rLim.notExist) || (!rStat.readable && !rStat.notExist) {
				hidden = true
			}
		}
		if seenV1Entry {
			probeV1FallbackDir("/sys/fs/cgroup/memory")
			if v1RelInNS && v1RelPath != "/" {
				probeV1FallbackDir(joinCgroupMountDir("/sys/fs/cgroup/memory", v1RelPath))
			}
			return minLimit, found, true
		}
		if seenV2Entry {
			probeV2FallbackDir("/sys/fs/cgroup")
			if v2RelInNS && v2RelPath != "/" {
				probeV2FallbackDir(joinCgroupMountDir("/sys/fs/cgroup", v2RelPath))
			}
			return minLimit, found, true
		}
		probeV2FallbackDir("/sys/fs/cgroup")
		probeV1FallbackDir("/sys/fs/cgroup/memory")
		return minLimit, found, hidden
	}

	if (len(v1Mounts) > 0 && !seenV1Entry) || (len(v2Mounts) > 0 && !seenV2Entry && !seenV1Entry) {
		return 0, false, true
	}

	isServed := func(targetPath string, mountID int) bool {
		return servingMountID(targetPath, childrenByParent) == mountID
	}

	// Linux attaches the memory controller to at most one hierarchy: if a v1
	// memory entry is present in /proc/self/cgroup, v1 owns memory accounting.
	if seenV1Entry {
		if !v1RelInNS {
			return 0, false, true
		}
		nodes := cgroupNodesToLeaf(v1RelPath)
		maxAncestorDepth := 0
		for _, m := range v1Mounts {
			if m.kind == cgroupMountAncestor {
				maxAncestorDepth = max(maxAncestorDepth, m.ancestorDepth)
			}
		}

		type v1MountTarget struct {
			mount        cgroupMount
			dir          string
			statNotExist bool
		}
		levels := make([][]v1MountTarget, 0, len(nodes)+maxAncestorDepth)
		for i := len(nodes) - 1; i >= 0; i-- {
			node := nodes[i]
			var targets []v1MountTarget
			for _, m := range v1Mounts {
				if subRel, ok := resolveCgroupRelativePath(m, node); ok {
					targets = append(targets, v1MountTarget{
						mount: m,
						dir:   joinCgroupMountDir(m.mountPoint, subRel),
					})
				}
			}
			levels = append(levels, targets)
		}
		for d := 1; d <= maxAncestorDepth; d++ {
			var targets []v1MountTarget
			for _, m := range v1Mounts {
				if m.kind == cgroupMountAncestor && m.ancestorDepth == d {
					targets = append(targets, v1MountTarget{
						mount: m,
						dir:   m.mountPoint,
					})
				}
			}
			levels = append(levels, targets)
		}

		// Kernel hierarchical_memory_limit satisfies hier(c_0) = min(local(c_0), ..., local(c_{k-1}), hier(c_k)).
		// Try the leaf's memory.stat first and walk upward only when unavailable.
		chainUnbroken := true
		anyStatUnresolved := false
		anyLimUnresolved := false
		for _, targets := range levels {
			hierReadable := false
			statNeeded := false
			for ti := range targets {
				t := &targets[ti]
				if !isServed(t.dir, t.mount.id) {
					statNeeded = true
					continue
				}
				statPath := path.Join(t.dir, "memory.stat")
				if !isServed(statPath, t.mount.id) {
					statNeeded = true
					continue
				}
				rStat := readCgroupV1HierarchicalStat(statPath, readFile)
				record(rStat.value, rStat.hasLimit)
				if rStat.readable {
					hierReadable = true
					break
				}
				if rStat.notExist {
					t.statNotExist = true
				} else {
					statNeeded = true
				}
			}
			if hierReadable {
				if chainUnbroken {
					return minLimit, found, false
				}
				continue
			}

			limReadable := false
			statSettledAbsent := false
			for ti := range targets {
				t := &targets[ti]
				if !isServed(t.dir, t.mount.id) {
					continue
				}
				limPath := path.Join(t.dir, "memory.limit_in_bytes")
				if !isServed(limPath, t.mount.id) {
					continue
				}
				rLim := readCgroupLimitFile(limPath, readFile)
				record(rLim.value, rLim.hasLimit)
				if rLim.readable {
					limReadable = true
					if t.statNotExist {
						statSettledAbsent = true
					}
					if !statNeeded || statSettledAbsent {
						break
					}
				}
			}
			if statNeeded && !statSettledAbsent {
				anyStatUnresolved = true
			}
			if !limReadable {
				chainUnbroken = false
				anyLimUnresolved = true
			}
		}
		return minLimit, found, anyStatUnresolved || anyLimUnresolved
	}

	if seenV2Entry {
		if !v2RelInNS {
			return 0, false, true
		}
		nodes := cgroupNodesToLeaf(v2RelPath)
		constraints := make(map[string]*v2ConstraintState, len(nodes))
		ensureV2 := func(cid string) *v2ConstraintState {
			st := constraints[cid]
			if st == nil {
				st = &v2ConstraintState{}
				constraints[cid] = st
			}
			return st
		}
		for _, node := range nodes {
			ensureV2("node:" + node)
		}
		maxAncestorDepth := 0
		for _, m := range v2Mounts {
			if m.kind == cgroupMountAncestor {
				maxAncestorDepth = max(maxAncestorDepth, m.ancestorDepth)
			}
		}
		for d := 1; d <= maxAncestorDepth; d++ {
			ensureV2("anc:" + strconv.Itoa(d))
		}

		evalV2 := func(m cgroupMount, dir, cid string) {
			st := ensureV2(cid)
			if !isServed(dir, m.id) {
				st.maxNeeded = true
				st.highNeeded = true
				return
			}
			maxPath := path.Join(dir, "memory.max")
			maxServed := isServed(maxPath, m.id)
			var rMax cgroupReadResult
			if !maxServed {
				st.maxNeeded = true
			} else {
				rMax = readCgroupLimitFile(maxPath, readFile)
				record(rMax.value, rMax.hasLimit)
				if rMax.readable {
					st.maxSettled = true
				} else if !rMax.notExist {
					st.maxNeeded = true
				}
			}

			highPath := path.Join(dir, "memory.high")
			highServed := isServed(highPath, m.id)
			var rHigh cgroupReadResult
			if !highServed {
				st.highNeeded = true
			} else {
				rHigh = readCgroupLimitFile(highPath, readFile)
				record(rHigh.value, rHigh.hasLimit)
				if rHigh.readable {
					st.highSettled = true
				} else if !rHigh.notExist {
					st.highNeeded = true
				}
			}

			if rMax.readable || rHigh.readable {
				st.dirVerified = true
				if maxServed && rMax.notExist {
					st.maxSettled = true
				}
				if highServed && rHigh.notExist {
					st.highSettled = true
				}
			} else if maxServed && highServed && rMax.notExist && rHigh.notExist && checkV2Dir(dir) {
				st.dirVerified = true
				st.maxSettled = true
				st.highSettled = true
			}
		}

		for _, m := range v2Mounts {
			switch m.kind {
			case cgroupMountAncestor:
				evalV2(m, m.mountPoint, "anc:"+strconv.Itoa(m.ancestorDepth))
			case cgroupMountInNamespace:
				for _, node := range nodes {
					subRel, ok := resolveCgroupRelativePath(m, node)
					if !ok {
						continue
					}
					dir := joinCgroupMountDir(m.mountPoint, subRel)
					evalV2(m, dir, "node:"+node)
				}
			}
		}

		unresolved := false
		for _, st := range constraints {
			if (st.maxNeeded && !st.maxSettled) || (st.highNeeded && !st.highSettled) || !st.dirVerified {
				unresolved = true
				break
			}
		}
		return minLimit, found, unresolved
	}

	return minLimit, found, false
}

func hasMemoryController(controllers string) bool {
	for ctrl := range strings.SplitSeq(controllers, ",") {
		if ctrl == "memory" {
			return true
		}
	}
	return false
}

func parseMountTable(mountinfo string) parsedMountTable {
	var out parsedMountTable
	for line := range strings.SplitSeq(mountinfo, "\n") {
		line = strings.Trim(line, " \t\r\n")
		sep := strings.Index(line, " - ")
		if sep < 0 {
			continue
		}
		pre := strings.Fields(line[:sep])
		post := strings.Fields(line[sep+3:])
		if len(pre) < 5 || len(post) < 3 {
			continue
		}
		id, errID := strconv.Atoi(pre[0])
		parentID, errParent := strconv.Atoi(pre[1])
		if errID != nil || errParent != nil || id < 0 {
			continue
		}
		rawRoot := unescapeMountinfoPath(pre[3])
		mp := cleanRootedPath(unescapeMountinfoPath(pre[4]))
		fstype := post[0]
		node := mountNode{
			id:         id,
			parentID:   parentID,
			dev:        pre[2],
			root:       cleanRootedPath(rawRoot),
			mountPoint: mp,
			fstype:     fstype,
		}
		if out.mountByID == nil {
			out.mountByID = make(map[int]mountNode)
		}
		out.mountByID[id] = node
		out.allMounts = append(out.allMounts, node)

		if fstype != "cgroup2" && fstype != "cgroup" {
			continue
		}
		root, depth, kind := classifyCgroupMountRoot(rawRoot)
		if kind == cgroupMountExcluded {
			continue
		}
		mount := cgroupMount{
			id:            id,
			parentID:      parentID,
			root:          root,
			ancestorDepth: depth,
			mountPoint:    mp,
			kind:          kind,
		}
		if fstype == "cgroup2" {
			out.v2 = append(out.v2, mount)
			continue
		}
		if hasMemoryController(post[2]) {
			out.v1Memory = append(out.v1Memory, mount)
		}
	}
	if len(out.allMounts) > 0 {
		out.childrenByParent = make(map[int][]mountNode, len(out.allMounts))
		for _, m := range out.allMounts {
			parent := m.parentID
			if _, exists := out.mountByID[parent]; parent == m.id || !exists {
				parent = virtualMountRootID
			}
			out.childrenByParent[parent] = append(out.childrenByParent[parent], m)
		}
	}
	return out
}

// servingMountID walks the mount tree from root through each prefix of
// targetPath, following stacked mounts at each mountpoint just as the Linux VFS
// resolves pathnames, returning the mount ID that actually serves targetPath.
func servingMountID(targetPath string, childrenByParent map[int][]mountNode) int {
	if len(childrenByParent) == 0 {
		return virtualMountRootID
	}
	cur := virtualMountRootID
	visited := make(map[int]bool)
	advanceAt := func(prefix string) {
		for {
			advanced := false
			children := childrenByParent[cur]
			for idx := len(children) - 1; idx >= 0; idx-- {
				child := children[idx]
				if child.mountPoint == prefix && !visited[child.id] {
					visited[child.id] = true
					cur = child.id
					advanced = true
					break
				}
			}
			if !advanced {
				return
			}
		}
	}
	advanceAt("/")
	cleaned := cleanRootedPath(targetPath)
	if cleaned == "/" {
		return cur
	}
	for i := 1; i <= len(cleaned); i++ {
		if i == len(cleaned) || cleaned[i] == '/' {
			advanceAt(cleaned[:i])
		}
	}
	return cur
}

func unescapeMountinfoPath(raw string) string {
	if strings.IndexByte(raw, '\\') < 0 {
		return raw
	}
	var b strings.Builder
	b.Grow(len(raw))
	for i := 0; i < len(raw); i++ {
		if raw[i] == '\\' && i+3 < len(raw) &&
			raw[i+1] >= '0' && raw[i+1] <= '3' &&
			raw[i+2] >= '0' && raw[i+2] <= '7' &&
			raw[i+3] >= '0' && raw[i+3] <= '7' {
			b.WriteByte((raw[i+1]-'0')<<6 | (raw[i+2]-'0')<<3 | (raw[i+3] - '0'))
			i += 3
			continue
		}
		b.WriteByte(raw[i])
	}
	return b.String()
}

// classifyCgroupMountRoot distinguishes in-namespace roots ("/", "/sub"),
// pure parent roots made solely of ".." segments ("/..", "/../.."), and
// sibling/mixed paths containing ".." alongside named components ("/../peer").
func classifyCgroupMountRoot(raw string) (string, int, cgroupMountKind) {
	parentCount := 0
	hasNamed := false
	for seg := range strings.SplitSeq(raw, "/") {
		if seg == "" || seg == "." {
			continue
		}
		if seg == ".." {
			parentCount++
			continue
		}
		hasNamed = true
	}
	if parentCount > 0 {
		if hasNamed {
			return "", 0, cgroupMountExcluded
		}
		return "", parentCount, cgroupMountAncestor
	}
	return cleanRootedPath(raw), 0, cgroupMountInNamespace
}

func cleanRootedPath(p string) string {
	return path.Clean("/" + strings.TrimPrefix(p, "/"))
}

func joinCgroupMountDir(mountPoint, subRel string) string {
	cleaned := cleanRootedPath(subRel)
	if cleaned == "/" || cleaned == "." {
		return mountPoint
	}
	return path.Join(mountPoint, strings.TrimPrefix(cleaned, "/"))
}

func cgroupNodesToLeaf(relPath string) []string {
	cleaned := cleanRootedPath(relPath)
	if cleaned == "/" || cleaned == "." {
		return []string{"/"}
	}
	var reversed []string
	for cur := cleaned; cur != "/" && cur != "."; cur = path.Dir(cur) {
		reversed = append(reversed, cur)
	}
	nodes := make([]string, 1, len(reversed)+1)
	nodes[0] = "/"
	for i := len(reversed) - 1; i >= 0; i-- {
		nodes = append(nodes, reversed[i])
	}
	return nodes
}

func resolveCgroupRelativePath(mount cgroupMount, cgroupRelPath string) (string, bool) {
	if mount.kind != cgroupMountInNamespace {
		return "", false
	}
	if mount.root == "/" {
		return cgroupRelPath, true
	}
	if cgroupRelPath == mount.root {
		return "/", true
	}
	if strings.HasPrefix(cgroupRelPath, mount.root+"/") {
		return cgroupRelPath[len(mount.root):], true
	}
	return "", false
}

type cgroupReadResult struct {
	value    uint64
	hasLimit bool
	readable bool
	notExist bool
}

func readCgroupLimitFile(filePath string, readFile func(string) ([]byte, error)) cgroupReadResult {
	data, err := readFile(filePath)
	if err != nil {
		return cgroupReadResult{notExist: errors.Is(err, fs.ErrNotExist)}
	}
	raw := strings.Trim(string(data), " \t\r\n")
	if raw == "" {
		// Real cgroup limit files are never empty ("max\n" or "<uint>\n"); an
		// empty read (e.g. /dev/null bind-mounted over memory.max) is hidden.
		return cgroupReadResult{}
	}
	if raw == "max" {
		return cgroupReadResult{readable: true}
	}
	val, parseErr := strconv.ParseUint(raw, 10, 64)
	if parseErr != nil {
		return cgroupReadResult{}
	}
	if val >= unlimitedCgroupBytesThreshold {
		return cgroupReadResult{readable: true}
	}
	return cgroupReadResult{value: val, hasLimit: true, readable: true}
}

func readCgroupV1HierarchicalStat(statPath string, readFile func(string) ([]byte, error)) cgroupReadResult {
	data, err := readFile(statPath)
	if err != nil {
		return cgroupReadResult{notExist: errors.Is(err, fs.ErrNotExist)}
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		line = strings.Trim(line, " \t\r\n")
		if rest, ok := strings.CutPrefix(line, "hierarchical_memory_limit"); ok {
			raw := strings.Trim(rest, " \t")
			if raw == "" {
				return cgroupReadResult{}
			}
			val, parseErr := strconv.ParseUint(raw, 10, 64)
			if parseErr != nil {
				return cgroupReadResult{}
			}
			if val >= unlimitedCgroupBytesThreshold {
				return cgroupReadResult{readable: true}
			}
			return cgroupReadResult{value: val, hasLimit: true, readable: true}
		}
	}
	return cgroupReadResult{}
}
