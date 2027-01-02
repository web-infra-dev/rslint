package loader

import (
	"errors"
	"fmt"
	"runtime"
	"sort"
	"sync"

	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/tsoptions"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/config/target"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/program/checkerpool"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs/programresolver"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs/projectfs"
)

type projectTargetBinding struct {
	targets []target.File
	owners  []int
}

func reclaimableTargetPaths(raw *compiler.Program, files []target.File) []string {
	if len(files) == 0 {
		return nil
	}
	var cwd string
	cs := tspath.CaseSensitive
	if raw != nil {
		cwd = raw.GetCurrentDirectory().AsString()
		if host := raw.Host(); host != nil && !hostfs.IsNilFS(host.FS()) {
			cs = hostfs.VFSCaseSensitivity(host.FS())
		}
	}
	resolveExact := func(p string) string {
		if raw == nil || p == "" {
			return ""
		}
		if sf := raw.GetSourceFileByPath(hostfs.PathKey(p, cwd, cs)); sf != nil {
			return sf.FileName().AsString()
		}
		return ""
	}
	paths := make([]string, 0, len(files))
	for _, f := range files {
		if exact := resolveExact(f.Path); exact != "" {
			paths = append(paths, exact)
			continue
		}
		if f.CanonicalPath != "" && f.CanonicalPath != f.Path {
			if exact := resolveExact(f.CanonicalPath); exact != "" {
				paths = append(paths, exact)
				continue
			}
		}
		if f.Path != "" {
			paths = append(paths, f.Path)
		} else if f.CanonicalPath != "" {
			paths = append(paths, f.CanonicalPath)
		}
	}
	return paths
}

type targetedProjectSlot struct {
	parseOnce sync.Once
	config    *tsoptions.ParsedCommandLine
	parseErr  error

	rootFilesOnce sync.Once
	rootFiles     *lintprogram.RootFileIndex

	buildOnce sync.Once
	program   *compiler.Program
	buildErr  error

	lookupOnce sync.Once
	lookupMu   sync.Mutex
	lookup     *projectfs.ProgramSourceLookup
}

type targetedProjectExecution struct {
	session            *Session
	plan               projectPlan
	singleThreaded     bool
	useRightSizedPools bool
	allowPoolShrink    bool
	memCache           *checkerpool.MemoryLimitCache
	slots              []targetedProjectSlot
}

type targetedProjectBuildQueue struct {
	execution *targetedProjectExecution
	parallel  bool
	workersN  int
	jobs      chan int
	closed    bool
	workers   sync.WaitGroup
	mu        sync.Mutex
	enqueued  []bool
	errs      []error
}

func newTargetedProjectBuildQueue(execution *targetedProjectExecution) *targetedProjectBuildQueue {
	queue := &targetedProjectBuildQueue{
		execution: execution,
		enqueued:  make([]bool, len(execution.plan.specs)),
		errs:      make([]error, len(execution.plan.specs)),
	}
	workerCount := maxConcurrentProjectProgramBuilds(execution.singleThreaded, len(execution.plan.specs), execution.memCache)
	queue.parallel = !execution.singleThreaded && workerCount > 1
	queue.workersN = workerCount
	return queue
}

func (queue *targetedProjectBuildQueue) enqueue(index int) error {
	shouldBuildSerial := func() bool {
		queue.mu.Lock()
		defer queue.mu.Unlock()
		if queue.closed || queue.enqueued[index] {
			return false
		}
		queue.enqueued[index] = true
		if !queue.parallel {
			return true
		}
		if queue.jobs == nil {
			queue.execution.session.context.enableConcurrentProgramQueries()
			jobs := make(chan int, len(queue.enqueued))
			queue.jobs = jobs
			queue.workers.Add(queue.workersN)
			for range queue.workersN {
				go func() {
					defer queue.workers.Done()
					for jobIndex := range jobs {
						queue.errs[jobIndex] = queue.execution.build(jobIndex)
					}
				}()
			}
		}
		// jobs is buffered to len(queue.enqueued) and each index is enqueued
		// at most once, so sending under queue.mu never blocks and cannot race
		// with wait() closing the channel.
		queue.jobs <- index
		return false
	}()
	if shouldBuildSerial {
		queue.errs[index] = queue.execution.build(index)
	}
	return nil
}

func (queue *targetedProjectBuildQueue) wait() {
	queue.mu.Lock()
	jobs := queue.jobs
	queue.jobs = nil
	queue.closed = true
	queue.mu.Unlock()
	if jobs != nil {
		close(jobs)
	}
	queue.workers.Wait()
}

func newTargetedProjectExecution(
	session *Session,
	plan projectPlan,
	singleThreaded bool,
) *targetedProjectExecution {
	return &targetedProjectExecution{
		session:        session,
		plan:           plan,
		singleThreaded: singleThreaded,
		slots:          make([]targetedProjectSlot, len(plan.specs)),
	}
}

func (c *buildContext) createProjectProgramFromParsedConfigWithPool(
	singleThreaded bool,
	cwd string,
	config *tsoptions.ParsedCommandLine,
	sourceReferences bool,
	createCheckerPool func(*compiler.Program) compiler.CheckerPool,
) (*compiler.Program, error) {
	return projectfs.CreateProgramFromParsedConfigLenientWithFactories(
		singleThreaded,
		config,
		c.newCompilerHostWithCache(cwd),
		sourceReferences,
		compiler.ProgramFactories{
			CreateCheckerPool:    createCheckerPool,
			CreateModuleResolver: programresolver.NewProgramModuleResolver,
		},
	)
}

func (execution *targetedProjectExecution) parse(index int) (*targetedProjectSlot, error) {
	slot := &execution.slots[index]
	spec := execution.plan.specs[index]
	slot.parseOnce.Do(func() {
		slot.config = spec.parsed
		if slot.config == nil {
			slot.config, slot.parseErr = execution.session.context.parsePlanConfig(
				spec.programCwd,
				spec.tsconfigPath,
				execution.plan.configDeps,
			)
		}
		if slot.parseErr == nil && slot.config == nil {
			slot.parseErr = errors.New("no parsed config returned")
		}
	})
	if slot.parseErr != nil {
		return nil, fmt.Errorf("parse TypeScript config %q: %w", spec.tsconfigPath, slot.parseErr)
	}
	return slot, nil
}

// rootFileIndex constructs membership indexes only when queried. Config
// validation and program construction do not need this derived lookup.
func (execution *targetedProjectExecution) rootFileIndex(index int) (*lintprogram.RootFileIndex, error) {
	slot, err := execution.parse(index)
	if err != nil {
		return nil, err
	}
	slot.rootFilesOnce.Do(func() {
		slot.rootFiles = lintprogram.NewRootFileIndex(rootedFilePathsToStrings(slot.config.FileNames()), execution.session.FS())
	})
	return slot.rootFiles, nil
}

func (execution *targetedProjectExecution) build(index int) error {
	slot := &execution.slots[index]
	spec := execution.plan.specs[index]
	slot.buildOnce.Do(func() {
		parsed, err := execution.parse(index)
		if err != nil {
			slot.buildErr = err
			return
		}
		var poolFactory func(*compiler.Program) compiler.CheckerPool
		if execution.useRightSizedPools {
			poolFactory = checkerpool.NewRightSizedCheckerPoolFactoryWithMemoryCache(0, nil, execution.allowPoolShrink, execution.memCache)
		}
		slot.program, slot.buildErr = execution.session.context.createProjectProgramFromParsedConfigWithPool(
			execution.singleThreaded,
			spec.programCwd,
			parsed.config,
			spec.sourceReferences,
			poolFactory,
		)
	})
	if slot.buildErr != nil {
		return fmt.Errorf("create TypeScript Program from %q: %w", spec.tsconfigPath, slot.buildErr)
	}
	return nil
}

func (execution *targetedProjectExecution) containsTarget(
	index int,
	target target.File,
) bool {
	slot := &execution.slots[index]
	if slot.program == nil {
		return false
	}
	slot.lookupOnce.Do(func() {
		slot.lookup = projectfs.NewProgramSourceLookup(slot.program, execution.session.FS())
	})
	slot.lookupMu.Lock()
	defer slot.lookupMu.Unlock()
	return slot.lookup.SourceFileForTarget(target.Path, target.CanonicalPath) != nil
}

func (execution *targetedProjectExecution) parseConcurrent(indexes []int) {
	if len(indexes) == 0 {
		return
	}
	workerCount := min(runtime.GOMAXPROCS(0), len(indexes))
	if execution.singleThreaded || workerCount <= 1 {
		for _, index := range indexes {
			_, _ = execution.parse(index)
		}
		return
	}

	execution.session.context.enableConcurrentProgramQueries()
	jobs := make(chan int, workerCount)
	var workers sync.WaitGroup
	workers.Add(workerCount)
	for range workerCount {
		go func() {
			defer workers.Done()
			for index := range jobs {
				// Speculation must not make an otherwise unreachable malformed
				// config observable. The ordered consumer below reports an error
				// only if ownership resolution actually reaches this slot.
				_, _ = execution.parse(index)
			}
		}()
	}
	for _, index := range indexes {
		jobs <- index
	}
	close(jobs)
	workers.Wait()
}

func (execution *targetedProjectExecution) predictedProjectPosition(
	orderedProjectIndexes []int,
	target target.File,
) int {
	cs := hostfs.VFSCaseSensitivity(execution.session.FS())
	bestPosition := -1
	bestDirectoryLength := -1
	for position, projectIndex := range orderedProjectIndexes {
		directory := execution.plan.specs[projectIndex].programCwd
		if !tspath.ContainsPath(directory, target.Path, cs) {
			continue
		}
		if len(directory) > bestDirectoryLength {
			bestPosition = position
			bestDirectoryLength = len(directory)
		}
	}
	return bestPosition
}

func runTargetProjectTasks(
	groups []projectTargetGroup,
	singleThreaded bool,
	task func(group projectTargetGroup) error,
) error {
	if len(groups) == 0 {
		return nil
	}
	workerCount := min(runtime.GOMAXPROCS(0), len(groups))
	if singleThreaded || workerCount <= 1 {
		for _, group := range groups {
			if err := task(group); err != nil {
				return err
			}
		}
		return nil
	}

	errs := make([]error, len(groups))
	jobs := make(chan int, workerCount)
	var workers sync.WaitGroup
	workers.Add(workerCount)
	for range workerCount {
		go func() {
			defer workers.Done()
			for index := range jobs {
				errs[index] = task(groups[index])
			}
		}()
	}
	for index := range groups {
		jobs <- index
	}
	close(jobs)
	workers.Wait()
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

func (execution *targetedProjectExecution) projectSet(
	keep []bool,
	directProjectByTarget []int,
	targets []target.File,
	genBefore *sourceGeneration,
	versionBefore batchResolverVersion,
	tracksWrites bool,
) ProjectSet {
	binding := &projectTargetBinding{
		targets: append([]target.File(nil), targets...),
		owners:  make([]int, len(targets)),
	}
	set := ProjectSet{
		targetBinding: binding,
	}
	for index := range binding.owners {
		binding.owners[index] = -1
	}
	projectSetIndexByPlanIndex := make([]int, len(execution.plan.specs))
	for index := range projectSetIndexByPlanIndex {
		projectSetIndexByPlanIndex[index] = -1
	}
	for index := range execution.plan.specs {
		if index >= len(keep) || !keep[index] {
			continue
		}
		slot := &execution.slots[index]
		if slot.program == nil {
			continue
		}
		set.compilerPrograms = append(set.compilerPrograms, slot.program)
		set.configOrders = append(set.configOrders, execution.plan.specs[index].configOrders)
		projectSetIndexByPlanIndex[index] = len(set.compilerPrograms) - 1
	}
	fsCache, targetFS, fsCacheVersion := execution.session.resolveProjectSetFSCache(set.compilerPrograms, genBefore, versionBefore, tracksWrites)
	set.programs = execution.session.wrapCompilerProgramsWithSharedFSCache(set.compilerPrograms, genBefore, fsCache)
	set.fsCache = fsCache
	set.fsCacheFS = targetFS
	set.fsCacheVersion = fsCacheVersion
	for targetIndex, projectIndex := range directProjectByTarget {
		if projectIndex < 0 || targetIndex >= len(targets) {
			continue
		}
		setIndex := projectSetIndexByPlanIndex[projectIndex]
		if setIndex < 0 {
			continue
		}
		binding.owners[targetIndex] = setIndex
	}
	if execution.plan.targetProjects != nil {
		set.targetProjects = make(map[target.File][]int, len(execution.plan.targetProjects))
		remapped := make(map[projectIndexListID][]int)
		for file, candidates := range execution.plan.targetProjects {
			key := projectIndexListIdentity(candidates)
			indexes, exists := remapped[key]
			if !exists {
				for _, index := range candidates {
					if retained := projectSetIndexByPlanIndex[index]; retained >= 0 {
						indexes = append(indexes, retained)
					}
				}
				remapped[key] = indexes
			}
			set.targetProjects[file] = indexes
		}
	}
	return set
}

func orderedProjectIndexesForConfig(plan projectPlan, configDir string) []int {
	configDirID := exactPathID(configDir)
	indexes := make([]int, 0, len(plan.specs))
	for index := range plan.specs {
		if _, ok := plan.specs[index].configOrders[configDirID]; ok {
			indexes = append(indexes, index)
		}
	}
	sort.SliceStable(indexes, func(left, right int) bool {
		leftOrder := plan.specs[indexes[left]].configOrders[configDirID]
		rightOrder := plan.specs[indexes[right]].configOrders[configDirID]
		if leftOrder != rightOrder {
			return leftOrder < rightOrder
		}
		return indexes[left] < indexes[right]
	})
	return indexes
}

// executeTargetProjectPlan selects parsed roots over each target's ordered
// candidates. Unmatched targets never construct projects to probe imports.
// All contexts share one execution and one slot per declared tsconfig.
func (s *Session) executeTargetProjectPlan(
	plan projectPlan,
	request ProjectBuildRequest,
) (ProjectSet, error) {
	return s.executeTargetProjectPlanWithFallback(plan, request, nil)
}

func (s *Session) executeTargetProjectPlanWithFallback(
	plan projectPlan,
	request ProjectBuildRequest,
	fallback *plannedProjectFallback,
) (ProjectSet, error) {
	targetPlan := request.Targets
	singleThreaded := request.SingleThreaded
	var execution *targetedProjectExecution
	var groups []projectTargetGroup
	var directProjectByTarget []int
	if fallback != nil && fallback.execution != nil {
		execution = fallback.execution
	} else {
		execution = newTargetedProjectExecution(s, plan, singleThreaded)
		if request.Scope == ActiveOwners {
			if err := execution.validateActiveConfigs(); err != nil {
				return ProjectSet{}, err
			}
		}
		if plan.terminalErr != nil {
			return ProjectSet{}, plan.terminalErr
		}
	}
	if len(plan.specs) == 0 {
		return ProjectSet{targetProjects: plan.targetProjects}, nil
	}
	genBefore := s.refreshSnapshots()
	versionBefore := genBefore.resolverVersion()
	tracksWrites := genBefore.tracksWrites()

	useRightSizedPools := request.usesRightSizedCheckerPools()
	execution.useRightSizedPools = useRightSizedPools
	execution.allowPoolShrink = request.allowCheckerPoolShrink()
	if useRightSizedPools || (!singleThreaded && len(plan.specs) > 1) {
		execution.memCache = &checkerpool.MemoryLimitCache{}
	}
	hasCachedOwners := fallback != nil && fallback.hasOwners
	if hasCachedOwners {
		groups = fallback.groups
		directProjectByTarget = fallback.rootOwners
	} else {
		groups = groupTargetsByProjects(targetPlan.Files, plan.targetProjects, func(owner string) []int {
			return orderedProjectIndexesForConfig(plan, owner)
		})
	}

	directBuilds := newTargetedProjectBuildQueue(execution)
	defer directBuilds.wait()
	enqueueDirect := directBuilds.enqueue

	if hasCachedOwners {
		for _, projectIndex := range directProjectByTarget {
			if projectIndex >= 0 {
				if err := enqueueDirect(projectIndex); err != nil {
					return ProjectSet{}, err
				}
			}
		}
		directBuilds.wait()
	} else {
		var err error
		directProjectByTarget, err = execution.selectRootOwners(targetPlan.Files, request.Scope, groups, enqueueDirect)
		directBuilds.wait()
		if err != nil {
			return ProjectSet{}, err
		}
	}
	validatedDirectBuilds := make(map[int]struct{})
	for _, projectIndex := range directProjectByTarget {
		if projectIndex < 0 {
			continue
		}
		if _, validated := validatedDirectBuilds[projectIndex]; validated {
			continue
		}
		if err := execution.build(projectIndex); err != nil {
			return ProjectSet{}, err
		}
		validatedDirectBuilds[projectIndex] = struct{}{}
	}

	var rejectedRoots map[int]bool
	for targetIndex, projectIndex := range directProjectByTarget {
		if projectIndex >= 0 && !execution.containsTarget(projectIndex, targetPlan.Files[targetIndex]) {
			if request.Scope == ActiveOwners && !plan.specs[projectIndex].sourceReferences {
				// A listed root rejected by the compiler keeps the broad mode's
				// compatibility fallback. Retain its root owner so binding can
				// distinguish this case from a genuinely unmatched target.
				if rejectedRoots == nil {
					rejectedRoots = make(map[int]bool)
				}
				rejectedRoots[targetIndex] = true
				continue
			}
			return ProjectSet{}, fmt.Errorf(
				"project root %q from %q was absent from its TypeScript Program",
				targetPlan.Files[targetIndex].Path,
				plan.specs[projectIndex].tsconfigPath,
			)
		}
	}
	keep := make([]bool, len(plan.specs))
	for _, projectIndex := range directProjectByTarget {
		if projectIndex >= 0 {
			keep[projectIndex] = true
		}
	}
	if len(rejectedRoots) > 0 {
		// Only matched-but-rejected roots retain ordered source compatibility.
		// Unmatched targets do not expand this construction range.
		fallbackBuilds := newTargetedProjectBuildQueue(execution)
		defer fallbackBuilds.wait()
		for _, group := range groups {
			for _, targetIndex := range group.targetIndexes {
				if !rejectedRoots[targetIndex] {
					continue
				}
				for _, projectIndex := range group.projectIndexes {
					if err := fallbackBuilds.enqueue(projectIndex); err != nil {
						return ProjectSet{}, err
					}
				}
				break
			}
		}
		fallbackBuilds.wait()
		for index := range execution.slots {
			if err := execution.slots[index].buildErr; err != nil {
				return ProjectSet{}, fmt.Errorf("create TypeScript Program from %q: %w", plan.specs[index].tsconfigPath, err)
			}
			keep[index] = execution.slots[index].program != nil
		}
	}

	set := execution.projectSet(keep, directProjectByTarget, targetPlan.Files, genBefore, versionBefore, tracksWrites)
	if useRightSizedPools && len(set.programs) > 0 {
		if !singleThreaded && len(set.programs) > 1 && execution.memCache != nil {
			execution.memCache.SetConcurrentPrograms(len(set.programs))
		}
		execution.configureReclaimablePools(&set, groups, keep, directProjectByTarget, rejectedRoots, targetPlan.Files)
	}
	if fallback == nil && s != nil && s.reuseState != nil &&
		s.reuseState.projectPlan == nil && s.context != nil {
		reusablePlan := plan
		if len(plan.specs) > 0 {
			specs := make([]projectSpec, len(plan.specs))
			copy(specs, plan.specs)
			for i := range specs {
				if specs[i].parsed == nil && execution.slots[i].parseErr == nil && execution.slots[i].config != nil {
					specs[i].parsed = execution.slots[i].config
				}
			}
			reusablePlan.specs = specs
		}
		s.storeReusableProjectPlan(
			request,
			reusablePlan,
			true,
			groups,
			append([]int(nil), directProjectByTarget...),
			nil,
		)
	}
	return set, nil
}

func (execution *targetedProjectExecution) configureReclaimablePools(
	set *ProjectSet,
	groups []projectTargetGroup,
	keep []bool,
	directProjectByTarget []int,
	rejectedRoots map[int]bool,
	targets []target.File,
) {
	boundByProject := make([][]target.File, len(execution.plan.specs))
	for _, group := range groups {
		for _, targetIndex := range group.targetIndexes {
			if targetIndex < 0 || targetIndex >= len(targets) {
				continue
			}
			file := targets[targetIndex]
			assigned := -1
			if owner := directProjectByTarget[targetIndex]; owner >= 0 && !rejectedRoots[targetIndex] {
				if owner < len(keep) && keep[owner] {
					assigned = owner
				}
			} else if rejectedRoots[targetIndex] {
				for _, candidate := range group.projectIndexes {
					if candidate >= 0 && candidate < len(keep) && keep[candidate] && execution.containsTarget(candidate, file) {
						assigned = candidate
						break
					}
				}
			}
			if assigned >= 0 {
				boundByProject[assigned] = append(boundByProject[assigned], file)
			}
		}
	}
	setIndex := 0
	for projectIndex := range execution.plan.specs {
		if projectIndex >= len(keep) || !keep[projectIndex] || execution.slots[projectIndex].program == nil {
			continue
		}
		if setIndex < len(set.programs) && set.programs[setIndex] != nil {
			matched := boundByProject[projectIndex]
			set.programs[setIndex].ConfigureReclaimableTargets(len(matched), reclaimableTargetPaths(execution.slots[projectIndex].program, matched))
		}
		setIndex++
	}
}

// validateActiveConfigs preserves broad lint's declaration-order errors without
// constructing sources. Focused requests deliberately keep their lazy prefix.
func (execution *targetedProjectExecution) validateActiveConfigs() error {
	indexes := make([]int, len(execution.plan.specs))
	for index := range indexes {
		indexes[index] = index
	}
	execution.parseConcurrent(indexes)
	for index := range indexes {
		if err := execution.slots[index].parseErr; err != nil {
			return fmt.Errorf("create TypeScript Program from %q: %w", execution.plan.specs[index].tsconfigPath, err)
		}
	}
	return nil
}

func (execution *targetedProjectExecution) activeRootOwners(files []target.File, groups []projectTargetGroup) ([]int, []int) {
	roots := make([][]string, len(execution.slots))
	for index := range roots {
		roots[index] = rootedFilePathsToStrings(execution.slots[index].config.FileNames())
	}
	// Ranking filters its groups, so retain the caller's complete projection.
	fs := execution.session.context.configFS(execution.plan.configDeps)
	rawOwners := directRootOwners(roots, files, execution.plan.targetProjects,
		append([]projectTargetGroup(nil), groups...), fs, execution.singleThreaded)
	owners := rawOwners
	cloned := false
	for _, group := range groups {
		if len(group.projectIndexes) == 1 && execution.plan.specs[group.projectIndexes[0]].sourceReferences {
			if !cloned {
				owners = append([]int(nil), rawOwners...)
				cloned = true
			}
			for _, index := range group.targetIndexes {
				owners[index] = group.projectIndexes[0]
			}
		}
	}
	return owners, rawOwners
}

// selectRootOwners is the shared metadata authority for materialized and
// deferred loading. An optional callback overlaps confirmed/speculative builds
// with metadata discovery; it never changes ownership or error ordering.
func (execution *targetedProjectExecution) selectRootOwners(
	files []target.File, scope ProjectScope, groups []projectTargetGroup, onOwner func(int) error,
) ([]int, error) {
	enqueue := func(index int) error {
		if onOwner != nil {
			return onOwner(index)
		}
		return nil
	}
	directProjectByTarget := make([]int, len(files))
	for index := range directProjectByTarget {
		directProjectByTarget[index] = -1
	}
	if scope == ActiveOwners {
		directProjectByTarget, _ = execution.activeRootOwners(files, groups)
	}

	err := runTargetProjectTasks(groups, execution.singleThreaded, func(group projectTargetGroup) error {
		// Service discovery already selected one owner from parsed roots.
		// Reuse that result in every construction scope instead of making a
		// second ownership decision with the ordinary batch identity policy.
		if len(group.projectIndexes) == 1 && execution.plan.specs[group.projectIndexes[0]].sourceReferences {
			projectIndex := group.projectIndexes[0]
			for _, targetIndex := range group.targetIndexes {
				directProjectByTarget[targetIndex] = projectIndex
			}
			return enqueue(projectIndex)
		}
		if scope == ActiveOwners {
			for _, targetIndex := range group.targetIndexes {
				if index := directProjectByTarget[targetIndex]; index >= 0 {
					if err := enqueue(index); err != nil {
						return err
					}
				}
			}
			return nil
		}
		targetIndexes := group.targetIndexes
		unresolved := len(targetIndexes)
		orderedProjectIndexes := group.projectIndexes
		scanProject := func(projectIndex int) error {
			rootFiles, err := execution.rootFileIndex(projectIndex)
			if err != nil {
				return err
			}
			selected := false
			for _, targetIndex := range targetIndexes {
				if directProjectByTarget[targetIndex] >= 0 {
					continue
				}
				target := files[targetIndex]
				if rootFiles.Contains(target.Path, target.CanonicalPath) {
					directProjectByTarget[targetIndex] = projectIndex
					unresolved--
					selected = true
				}
			}
			if selected {
				if err := enqueue(projectIndex); err != nil {
					return err
				}
			}
			return nil
		}

		nextPosition := 0
		if !execution.singleThreaded {
			predictedTargetsByProject := make(map[int][]int)
			maxPredictedPosition := -1
			for _, targetIndex := range targetIndexes {
				position := execution.predictedProjectPosition(
					orderedProjectIndexes,
					files[targetIndex],
				)
				if position < 0 {
					continue
				}
				projectIndex := orderedProjectIndexes[position]
				predictedTargetsByProject[projectIndex] = append(
					predictedTargetsByProject[projectIndex],
					targetIndex,
				)
				maxPredictedPosition = max(maxPredictedPosition, position)
			}

			if maxPredictedPosition >= 0 {
				predictedProjects := make([]int, 0, len(predictedTargetsByProject))
				for _, projectIndex := range orderedProjectIndexes[:maxPredictedPosition+1] {
					if _, predicted := predictedTargetsByProject[projectIndex]; predicted {
						predictedProjects = append(predictedProjects, projectIndex)
					}
				}
				execution.parseConcurrent(predictedProjects)
				for _, projectIndex := range predictedProjects {
					rootFiles, parseErr := execution.rootFileIndex(projectIndex)
					if parseErr != nil {
						continue
					}
					for _, targetIndex := range predictedTargetsByProject[projectIndex] {
						target := files[targetIndex]
						if rootFiles.Contains(target.Path, target.CanonicalPath) {
							if err := enqueue(projectIndex); err != nil {
								return err
							}
							break
						}
					}
				}

				// The nearest containing tsconfig is only a latency hint. Parsing
				// its declaration-order prefix concurrently proves whether an
				// earlier config owns the target; results are still committed in
				// order and no speculative Program can win by finishing first.
				execution.parseConcurrent(orderedProjectIndexes[:maxPredictedPosition+1])
				for nextPosition <= maxPredictedPosition && unresolved > 0 {
					if err := scanProject(orderedProjectIndexes[nextPosition]); err != nil {
						return err
					}
					nextPosition++
				}
			}
		}

		for nextPosition < len(orderedProjectIndexes) && unresolved > 0 {
			if err := scanProject(orderedProjectIndexes[nextPosition]); err != nil {
				return err
			}
			nextPosition++
		}
		return nil
	})
	return directProjectByTarget, err
}
