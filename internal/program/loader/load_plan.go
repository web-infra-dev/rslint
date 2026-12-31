package loader

import (
	"errors"
	"fmt"
	"runtime"
	"slices"
	"sort"
	"sync"
	"sync/atomic"

	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tsoptions"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	rslintconfig "github.com/web-infra-dev/rslint/internal/config"
	"github.com/web-infra-dev/rslint/internal/config/target"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

// unboundRootBatchSize bounds each streamed source-only Program, keeping peak
// AST/binder memory O(batchSize) instead of O(totalUnboundFiles) while sharing
// one immutable RootUniverse across batches for cross-file summaries and module
// resolution.
const unboundRootBatchSize = 192

// ProgramLoad constructs and binds a complete Program, never a subset of
// its roots or dependency graph. Options and counts are metadata only; the
// caller decides when to load. Load must be called once, and different loads
// may run concurrently. Returned Programs belong solely to the caller.
type ProgramLoad struct {
	TargetCount   int
	RootFileCount int
	CheckerCount  int
	ThinRoot      bool
	Options       *core.CompilerOptions
	Load          func() (LoadResult, error)
}

// PlanLoads separates target ownership from source construction. A nil plan
// keeps the whole-binding acquisition. Discovery-only targets contribute
// configured Programs and service source validation. Compiler-only roots
// preserve consumers that require the compiler AST representation; otherwise
// the parser/binder facade handles supported project-external roots.
//
// Call on a fresh Session, or after any prior build on the Session has
// completed and released its construction cache via ReleaseBuildCache
// (including automatically when every ProgramLoad from an earlier PlanLoads
// has finished); never overlap an active build or unfinished ProgramLoads.
// Config validation and root identity ranking are shared with BuildProjects.
// By default, planned units reuse and populate immutable metadata and source
// snapshots across the Session's source generation without retaining completed
// Programs or ASTs. When request.OneShot is true, once no configured projects
// remain pending (immediately on purely source-only plans, or after the final
// configured project and any overlapping snapshot-using unbound loads finish on
// mixed plans), raw source-text snapshots in the Session's ParseCache are
// released and subsequent streamed batches without RequiresCrossFileAST rules
// read directly from the compiler filesystem view so each batch releases both
// ASTs and raw source text upon completion, while streamed batches with
// RequiresCrossFileAST rules release parsed+bound ASTs between batches and
// share one RootUniverse raw-text snapshot that is released once the final
// batch completes. AST construction caches and shared pure-FS cache
// coordination references are released once the final planned unit finishes
// loading.
func (s *Session) PlanLoads(request ProjectBuildRequest, cwd string, compilerRoots bool) ([]ProgramLoad, error) {
	s.refreshSnapshots()
	if s != nil {
		s.plannedFallback = nil
	}
	plan, err := s.prepareProjectPlan(request)
	if err != nil {
		return nil, err
	}
	canConsiderUnboundStream := !compilerRoots && !request.SkipLintBinding &&
		mayHaveUnboundRootBatches(request.Targets.Files, request.Policies)
	if len(plan.specs) < 2 && !canConsiderUnboundStream {
		s.storePlannedFallback(request, plan, nil, false, nil, nil, nil)
		return nil, nil
	}
	execution := newTargetedProjectExecution(s, plan, request.SingleThreaded)
	if len(plan.specs) > 0 && (request.Scope == ActiveOwners || request.Scope == AllDeclared) {
		if err := execution.validateActiveConfigs(); err != nil {
			return nil, err
		}
	}
	if plan.terminalErr != nil {
		return nil, plan.terminalErr
	}
	filesByProject, hasOwners, groups, owners, allDeclaredDirectOwners, err := execution.loadTargetsByProject(request)
	if err != nil {
		return nil, err
	}
	projectCount := len(filesByProject)
	if _, hasRoots := filesByProject[-1]; hasRoots {
		projectCount--
	}
	if request.Scope == AllDeclared {
		projectCount = len(plan.specs)
	}
	cs := hostfs.VFSCaseSensitivity(s.FS())
	var unboundBatches [][]target.File
	var unboundAllSorted []target.File
	if !compilerRoots && !request.SkipLintBinding {
		unboundBatches, unboundAllSorted = partitionUnboundRootBatches(
			filesByProject[-1],
			request.Policies,
			cwd,
			cs,
		)
	}
	if projectCount < 2 && len(unboundBatches) < 2 {
		s.storePlannedFallback(request, plan, execution, hasOwners, groups, owners, allDeclaredDirectOwners)
		return nil, nil
	}
	// Ordinary roots can require ordered source-membership fallback across
	// projects (for example a listed .js root without allowJs). Resolve that
	// coherent binding before exposing any executable units, not by retrying
	// an observation after some native or plugin rules have already run.
	// Preserve the materialized binding's declaration order, with unmatched
	// roots last, independently of target enumeration and completion timing.
	order := make([]int, 0, len(filesByProject))
	for owner := range plan.specs {
		if request.Scope == AllDeclared || len(filesByProject[owner]) > 0 {
			order = append(order, owner)
		}
	}
	if len(filesByProject[-1]) > 0 {
		order = append(order, -1)
	}
	// Resolve metadata eligibility before reading source or publishing loads.
	independent := make([]bool, len(order))
	errs := make([]error, len(order))
	work := core.NewWorkGroup(core.WorkGroupConcurrency(request.SingleThreaded))
	for i, owner := range order {
		work.Queue(func() {
			if owner < 0 {
				independent[i] = true
				return
			}
			slot, err := execution.parse(owner)
			errs[i] = err
			if err == nil {
				independent[i] = s.hasIndependentRoots(slot.config, filesByProject[owner], plan.specs[owner].sourceReferences)
			}
		})
	}
	work.RunAndWait()
	for i := range order {
		if errs[i] != nil {
			return nil, errs[i]
		}
		if !independent[i] {
			s.storePlannedFallback(request, plan, execution, hasOwners, groups, owners, allDeclaredDirectOwners)
			return nil, nil
		}
	}
	if !request.SingleThreaded {
		s.context.enableConcurrentProgramQueries()
	}
	// Preflight and Program construction consume one source snapshot. Spread
	// these independent reads across files, including roots in a large project.
	// A failed read retains the complete binding's authoritative error path.
	var roots []string
	for _, owner := range order {
		if owner >= 0 {
			for _, file := range filesByProject[owner] {
				roots = append(roots, file.Path)
			}
		}
	}
	if len(roots) > 0 {
		workers := min(runtime.GOMAXPROCS(0), len(roots))
		if request.SingleThreaded {
			workers = 1
		}
		readable := make([]bool, workers)
		reads := core.NewWorkGroup(core.WorkGroupConcurrency(request.SingleThreaded))
		readSource := s.SnapshotReader()
		for worker := range workers {
			reads.Queue(func() {
				for i := worker; i < len(roots); i += workers {
					if _, ok := readSource(roots[i]); !ok {
						return
					}
				}
				readable[worker] = true
			})
		}
		reads.RunAndWait()
		for _, ok := range readable {
			if !ok {
				s.storePlannedFallback(request, plan, execution, hasOwners, groups, owners, allDeclaredDirectOwners)
				return nil, nil
			}
		}
	}
	s.context.setWeakASTs(true)
	s.context.retainOnlySourceFiles(nil)
	var rootIdentities *ProgramRootIdentityProjector
	if request.IncludeProgramRootIdentities {
		rootIdentities, err = s.NewProgramRootIdentityProjector(request.Targets.Files, request.SingleThreaded)
		if err != nil {
			return nil, err
		}
	}
	loadsCap := len(order)
	if len(unboundBatches) >= 2 {
		loadsCap += len(unboundBatches) - 1
	}
	loads := make([]ProgramLoad, 0, loadsCap)
	var remainingLoads atomic.Int32
	sharedFSCaches := &sharedFSCacheState{}
	releaseWhenComplete := func() {
		if remainingLoads.Add(-1) == 0 {
			sharedFSCaches.release()
			s.ReleaseBuildCache()
		}
	}
	snapshots := newOneShotSnapshotTracker(request.OneShot, s, cwd)
	configuredLoads := 0
	var specIndexByConfigPath map[tspath.PathKey]int
	var memCache lintprogram.MemoryLimitCache
	if !request.SingleThreaded && projectCount > 1 {
		memCache.SetConcurrentPrograms(projectCount)
	}
	for _, owner := range order {
		files := filesByProject[owner]
		if owner < 0 {
			if len(unboundBatches) >= 2 {
				hasCrossFilePolicy := slices.ContainsFunc(unboundAllSorted, func(file target.File) bool {
					return request.Policies[file].RequiresCrossFileAST
				})
				var (
					knownUnboundPaths map[tspath.PathKey]string
					sharedResolvers   *batchResolverCache
					universeOnce      sync.Once
					universePtr       atomic.Pointer[lintprogram.RootUniverse]
					universeErr       error
					remainingUnbound  atomic.Int32
				)
				remainingUnbound.Store(int32(len(unboundBatches)))
				var allRootNames []string
				universeSlotIdx := -1
				if hasCrossFilePolicy {
					allRootNames = make([]string, len(unboundAllSorted))
					for i, file := range unboundAllSorted {
						allRootNames[i] = file.Path
					}
					universeSlotIdx = snapshots.registerUnboundSlot(unboundAllSorted)
				} else {
					knownUnboundPaths = buildKnownRootPaths(unboundAllSorted, cwd, cs)
					if !hasCaseCollidingAncestorDirs(unboundAllSorted, cwd, cs) &&
						!s.refreshSnapshots().hasCaseInsensitiveOverlayManifest(cs) {
						sharedResolvers = &batchResolverCache{}
					}
				}
				for _, batch := range unboundBatches {
					batchSlotIdx := -1
					if !hasCrossFilePolicy {
						batchSlotIdx = snapshots.registerUnboundSlot(batch)
					}
					batchLazyModuleResolution := request.LazyModuleResolution ||
						(!hasCrossFilePolicy && allTargetsSatisfyForGroup(batch, nil, request.LazyModuleResolutionForTarget))
					batchSkipBinding := !hasCrossFilePolicy && allTargetsSatisfyForGroup(batch, nil, request.SkipSourceBinding)
					var released atomic.Bool
					loads = append(loads, ProgramLoad{
						TargetCount:   len(batch),
						RootFileCount: len(batch),
						Load: func() (LoadResult, error) {
							var snapshotMode unboundSnapshotMode
							if !hasCrossFilePolicy {
								snapshotMode = snapshots.beginUnbound()
							}
							defer func() {
								if !released.Swap(true) {
									if remainingUnbound.Add(-1) == 0 {
										if hasCrossFilePolicy {
											universePtr.Store(nil)
										} else {
											sharedResolvers.release()
										}
									}
									releaseWhenComplete()
								}
							}()
							if !hasCrossFilePolicy {
								defer snapshots.endUnbound(batchSlotIdx, snapshotMode)
							}
							binding := LoadResult{
								LintTargetBySourcePath: make(map[string]target.File, len(batch)*2),
							}
							for _, file := range batch {
								storeSourceTargetMapping(binding.LintTargetBySourcePath, file.Path, file.CanonicalPath, file)
							}
							var universe *lintprogram.RootUniverse
							if hasCrossFilePolicy {
								universeOnce.Do(func() {
									uMode := snapshots.beginUnbound()
									defer snapshots.endUnbound(universeSlotIdx, uMode)
									g := s.refreshSnapshots()
									universeHost := s.context.compilerHostForGeneration(g, cwd)
									switch uMode {
									case unboundSnapshotsReadWrite:
										universeHost = hostfs.WithSourceSnapshots(universeHost, g.sources)
									case unboundSnapshotsReadOnly:
										universeHost = hostfs.WithReadOnlySourceSnapshots(universeHost, g.sources)
									}
									var built *lintprogram.RootUniverse
									built, universeErr = lintprogram.NewRootUniverse(lintprogram.RootUniverseOptions{
										RootFileNames:    allRootNames,
										Host:             universeHost,
										CurrentDirectory: cwd,
										CompilerOptions:  lintprogram.SourceOnlyCompilerOptions(),
										SingleThreaded:   request.SingleThreaded,
									})
									universePtr.Store(built)
								})
								if universeErr != nil {
									return binding, universeErr
								}
								universe = universePtr.Load()
								if universe == nil {
									return binding, errors.New("loader: shared root universe is no longer available")
								}
							}
							err := s.appendSortedRootGroup(
								&binding,
								batch,
								universe,
								sharedResolvers,
								sharedFSCaches,
								knownUnboundPaths,
								cwd,
								request.SingleThreaded,
								snapshotMode,
								batchLazyModuleResolution,
								batchSkipBinding,
							)
							finalizeResult(&binding)
							return binding, err
						},
					})
				}
				continue
			}
			// Keep all unmatched roots together when compiler-backed API roots
			// or case-collision partitions apply.
			singleSlotIdx := snapshots.registerUnboundSlot(files)
			singleLazyModuleResolution := !compilerRoots && (request.LazyModuleResolution || allTargetsSatisfyForGroup(files, nil, request.LazyModuleResolutionForTarget))
			var singleSkipBindingFn func(target.File) bool
			if !compilerRoots && allTargetsSatisfyForGroup(files, nil, request.SkipSourceBinding) {
				singleSkipBindingFn = alwaysAllowTarget
			}
			var released atomic.Bool
			loads = append(loads, ProgramLoad{
				TargetCount:   len(files),
				RootFileCount: len(files),
				Load: func() (LoadResult, error) {
					snapshotMode := snapshots.beginUnbound()
					defer func() {
						if !released.Swap(true) {
							releaseWhenComplete()
						}
					}()
					defer snapshots.endUnbound(singleSlotIdx, snapshotMode)
					var err error
					binding := LoadResult{LintTargetBySourcePath: make(map[string]target.File)}
					for _, file := range files {
						storeSourceTargetMapping(binding.LintTargetBySourcePath, file.Path, file.CanonicalPath, file)
					}
					cs := hostfs.VFSCaseSensitivity(s.FS())
					groups := groupUnboundTargets(files, cwd, cs)
					if !compilerRoots && allRootsSupportedByParser(files, cs) {
						err = s.appendRootProgramsWithOptions(
							&binding,
							groups,
							cwd,
							request.SingleThreaded,
							snapshotMode,
							singleLazyModuleResolution,
							nil,
							singleSkipBindingFn,
							sharedFSCaches,
						)
					} else {
						err = s.appendCompatibilityProgramsWithOptions(&binding, groups, cwd, request.SingleThreaded, snapshotMode, sharedFSCaches)
					}
					finalizeResult(&binding)
					return binding, err
				},
			})
			continue
		}
		spec := plan.specs[owner]
		var validationFiles []target.File
		if request.SkipLintBinding {
			validationFiles, files = files, nil
		}
		slot, err := execution.parse(owner)
		if err != nil {
			return nil, err
		}
		parsed := slot.config
		directRoots := len(parsed.FileNames())
		thinRoot := len(parsed.WildcardDirectories()) == 0 ||
			len(parsed.ProjectReferences()) > 0 ||
			directRoots <= thinRootMaxDirectRoots
		rootFileCount := directRoots
		if len(parsed.ProjectReferences()) > 0 {
			if specIndexByConfigPath == nil {
				specIndexByConfigPath = make(map[tspath.PathKey]int, len(plan.specs))
				for idx, candidate := range plan.specs {
					specIndexByConfigPath[hostfs.PathKey(candidate.tsconfigPath, "", cs)] = idx
				}
			}
			rootFileCount = estimatedConfiguredRootCount(owner, parsed, execution.slots, specIndexByConfigPath, cs)
		}
		var plannedCheckers int
		var poolFactory func(*compiler.Program) compiler.CheckerPool
		if request.usesRightSizedCheckerPools() {
			demand := len(files)
			if request.Scope == AllDeclared {
				// Full-program --type-check / --type-check-only checks the whole
				// project graph, not only the selected lint targets. Keep
				// rootFileCount strictly for pre-load scheduling so referenced
				// project roots do not inflate the pool's minimum demand; the
				// factory counts actual checked files in raw.SourceFiles().
				demand = max(demand, directRoots)
				poolFactory = lintprogram.NewFullProgramRightSizedCheckerPoolFactoryWithMemoryCache(demand, request.allowCheckerPoolShrink(), &memCache)
			} else {
				poolFactory = lintprogram.NewRightSizedCheckerPoolFactoryWithMemoryCache(demand, reclaimableTargetPaths(files), request.allowCheckerPoolShrink(), &memCache)
			}
			plannedCheckers = lintprogram.PlannedCheckerCountWithMemoryCache(
				request.SingleThreaded,
				demand,
				rootFileCount,
				parsed.CompilerOptions(),
				&memCache,
			)
		}
		var released atomic.Bool
		configuredLoads++
		loads = append(loads, ProgramLoad{
			TargetCount:   len(files),
			RootFileCount: rootFileCount,
			CheckerCount:  plannedCheckers,
			ThinRoot:      thinRoot,
			Options:       parsed.CompilerOptions(),
			Load: func() (LoadResult, error) {
				defer func() {
					if !released.Swap(true) {
						snapshots.endConfigured()
						releaseWhenComplete()
					}
				}()
				genBefore := s.refreshSnapshots()
				versionBefore := genBefore.resolverVersion()
				tracksWrites := genBefore.tracksWrites()
				var sharedFS *lintprogram.SharedFSCache
				if tracksWrites {
					if versionBefore.writeInFlight() {
						sharedFSCaches.evict(nil, versionBefore)
					} else {
						sharedFS = sharedFSCaches.get(genBefore.compilerFS(), versionBefore)
					}
				}
				cp, err := s.context.createProjectProgramFromParsedConfigWithPool(
					request.SingleThreaded,
					spec.programCwd,
					parsed,
					spec.sourceReferences,
					poolFactory,
				)
				if sharedFS != nil {
					afterGen := s.refreshSnapshots()
					afterVersion := afterGen.resolverVersion()
					fsMismatch := cp != nil && (cp.Host() == nil || !sameComparableFS(cp.Host().FS(), genBefore.compilerFS()))
					if afterGen != genBefore || afterVersion != versionBefore || fsMismatch {
						sharedFSCaches.evict(sharedFS, afterVersion)
						sharedFS = nil
					}
				}
				if err != nil {
					return LoadResult{}, fmt.Errorf("create TypeScript Program from %q: %w", spec.tsconfigPath, err)
				}
				compilerPrograms := []*compiler.Program{cp}
				programs := s.wrapCompilerPrograms(compilerPrograms)
				if sharedFS != nil {
					for i, prog := range programs {
						programs[i] = prog.WithSharedFSCache(sharedFS)
					}
				}
				binding := LoadResult{Programs: programs}
				if request.SkipLintBinding {
					for _, file := range validationFiles {
						if err := validateProjectSource(cp, s.FS(), file); err != nil {
							return LoadResult{}, err
						}
					}
				} else {
					set := ProjectSet{
						compilerPrograms: compilerPrograms,
						programs:         binding.Programs,
						configOrders:     []configOrders{spec.configOrders},
						targetBinding:    &projectTargetBinding{targets: files, owners: make([]int, len(files))},
						targetProjects:   make(map[target.File][]int, len(files)),
					}
					for _, file := range files {
						set.targetProjects[file] = []int{0}
					}
					var unbound []target.File
					binding, unbound = s.bindTargetsToProjects(set, target.Plan{Files: files}, request.SingleThreaded)
					if len(unbound) > 0 {
						return LoadResult{}, fmt.Errorf("project root %q from %q was absent from its TypeScript Program", unbound[0].Path, spec.tsconfigPath)
					}
					finalizeResult(&binding)
				}
				if rootIdentities != nil {
					binding.ProgramRootIdentities = rootIdentities.Freeze(binding.Programs)
				}
				return binding, nil
			},
		})
	}
	snapshots.setConfiguredLoads(configuredLoads)
	remainingLoads.Store(int32(len(loads)))
	return loads, nil
}

type unboundSnapshotSlot struct {
	files        []target.File
	done         bool
	retainedKeys []string
}

// oneShotSnapshotTracker coordinates raw source-text snapshot lifetimes across
// configured projects and unbound loads in a single OneShot PlanLoads call:
//   - While any configured project remains pending, unbound loads use
//     read-write snapshots so transitive imports across configured and unbound
//     loads stay coherent.
//   - Once all configured projects (and any overlapping read-write unbound
//     loads) finish, pruneLocked runs once in O(N), retaining only already-
//     captured snapshots needed by still-pending unbound slots and recording
//     each slot's deduplicated slice of retained keys plus per-key consumer
//     reference counts.
//   - As each subsequent unbound slot completes, endUnbound decrements only
//     that slot's retained keys and deletes each exhausted key in O(1) without
//     rescanning remaining batches or rebuilding the snapshot generation.
type oneShotSnapshotTracker struct {
	enabled    bool
	session    *Session
	initialGen *sourceGeneration
	cwd        string
	cwdDir     tspath.RootedDirectoryPath

	mu                     sync.Mutex
	remainingConfigured    int
	activeReadWriteUnbound int
	pruned                 bool
	prunedGen              *sourceGeneration
	retainedConsumers      map[string]int
	slots                  []unboundSnapshotSlot
	pruneCalls             int
	slotKeyDeletes         int
}

func newOneShotSnapshotTracker(enabled bool, s *Session, cwd string) *oneShotSnapshotTracker {
	t := &oneShotSnapshotTracker{
		enabled: enabled,
		session: s,
		cwd:     cwd,
	}
	if enabled {
		if s != nil && s.context != nil {
			t.initialGen = s.context.current.Load()
		}
		if rootedCwd, ok := tspath.TryRootedPathFromAbsolute(cwd); ok {
			t.cwdDir = tspath.RootedDirectoryPathFromPath(rootedCwd)
		}
	}
	return t
}

func (t *oneShotSnapshotTracker) registerUnboundSlot(files []target.File) int {
	if !t.enabled {
		return -1
	}
	idx := len(t.slots)
	t.slots = append(t.slots, unboundSnapshotSlot{files: files})
	return idx
}

func (t *oneShotSnapshotTracker) setConfiguredLoads(count int) {
	if !t.enabled {
		return
	}
	t.remainingConfigured = count
	t.pruned = count == 0
	if count == 0 {
		t.initialGen = nil
		for i := range t.slots {
			t.slots[i].files = nil
		}
	}
}

func (t *oneShotSnapshotTracker) normalizePath(path string) string {
	if t.cwdDir != "" {
		return tspath.GetNormalizedAbsolutePath(path, t.cwdDir)
	}
	return tspath.ResolvePath(t.cwd, path)
}

func (t *oneShotSnapshotTracker) beginUnbound() unboundSnapshotMode {
	if !t.enabled {
		return unboundSnapshotsReadWrite
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.remainingConfigured > 0 {
		t.activeReadWriteUnbound++
		return unboundSnapshotsReadWrite
	}
	if !t.pruned || len(t.retainedConsumers) > 0 {
		return unboundSnapshotsReadOnly
	}
	return unboundSnapshotsNone
}

func (t *oneShotSnapshotTracker) endConfigured() {
	if !t.enabled {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.remainingConfigured--
	if t.remainingConfigured == 0 && t.activeReadWriteUnbound == 0 && !t.pruned {
		t.pruneLocked()
	}
}

func (t *oneShotSnapshotTracker) endUnbound(slotIdx int, mode unboundSnapshotMode) {
	if !t.enabled {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	alreadyDone := false
	if slotIdx >= 0 && slotIdx < len(t.slots) {
		alreadyDone = t.slots[slotIdx].done
		t.slots[slotIdx].done = true
	}
	if mode == unboundSnapshotsReadWrite {
		t.activeReadWriteUnbound--
	}
	if t.remainingConfigured > 0 || t.activeReadWriteUnbound > 0 {
		return
	}
	if !t.pruned {
		t.pruneLocked()
		return
	}
	if alreadyDone || slotIdx < 0 || slotIdx >= len(t.slots) {
		return
	}
	slot := &t.slots[slotIdx]
	if len(slot.retainedKeys) == 0 {
		return
	}
	for _, key := range slot.retainedKeys {
		remaining := t.retainedConsumers[key] - 1
		if remaining <= 0 {
			delete(t.retainedConsumers, key)
			t.prunedGen.deleteSourceSnapshot(key)
			t.slotKeyDeletes++
		} else {
			t.retainedConsumers[key] = remaining
		}
	}
	slot.retainedKeys = nil
	if len(t.retainedConsumers) == 0 {
		t.prunedGen.releaseSourceSnapshots()
		t.prunedGen = nil
		t.retainedConsumers = nil
	}
}

func (t *oneShotSnapshotTracker) pruneLocked() {
	t.pruneCalls++
	pendingFiles := 0
	for i := range t.slots {
		if !t.slots[i].done {
			pendingFiles += len(t.slots[i].files)
		}
	}
	var keep map[string]struct{}
	if pendingFiles > 0 {
		keep = make(map[string]struct{}, pendingFiles)
		for i := range t.slots {
			if t.slots[i].done {
				continue
			}
			for _, file := range t.slots[i].files {
				normPath := t.normalizePath(file.Path)
				keep[normPath] = struct{}{}
				if file.CanonicalPath != "" && file.CanonicalPath != file.Path {
					keep[t.normalizePath(file.CanonicalPath)] = struct{}{}
				}
			}
		}
	}
	var cur *sourceGeneration
	if t.session != nil && t.session.context != nil {
		cur = t.session.context.current.Load()
	}
	if t.initialGen != nil && t.initialGen != cur {
		t.initialGen.releaseSourceSnapshots()
	}
	t.initialGen = nil
	retained := cur.retainOnlySourceSnapshots(keep)
	t.pruned = true
	if len(retained) == 0 {
		for i := range t.slots {
			t.slots[i].files = nil
		}
		return
	}
	t.prunedGen = cur
	t.retainedConsumers = make(map[string]int, len(retained))
	for i := range t.slots {
		if t.slots[i].done {
			t.slots[i].files = nil
			continue
		}
		var slotSeen map[string]struct{}
		addKey := func(path string) {
			if _, ok := retained[path]; !ok {
				return
			}
			if slotSeen != nil {
				if _, dup := slotSeen[path]; dup {
					return
				}
			} else if len(t.slots[i].retainedKeys) == 1 {
				if t.slots[i].retainedKeys[0] == path {
					return
				}
				slotSeen = map[string]struct{}{t.slots[i].retainedKeys[0]: {}}
			}
			if slotSeen != nil {
				slotSeen[path] = struct{}{}
			}
			t.slots[i].retainedKeys = append(t.slots[i].retainedKeys, path)
			t.retainedConsumers[path]++
		}
		for _, file := range t.slots[i].files {
			normPath := t.normalizePath(file.Path)
			addKey(normPath)
			if file.CanonicalPath != "" && file.CanonicalPath != file.Path {
				if normCanon := t.normalizePath(file.CanonicalPath); normCanon != normPath {
					addKey(normCanon)
				}
			}
		}
		t.slots[i].files = nil
	}
}

type plannedTargetPolicy struct {
	present bool
	policy  rslintconfig.ProjectPolicy
}

// plannedProjectFallback preserves the project plan, parsed tsconfigs, and
// computed direct root ownership when PlanLoads declines independent streaming
// so a subsequent BuildProjects call on the same Session does not repeat VFS
// directory listings or root-ownership scans.
type plannedProjectFallback struct {
	scope            ProjectScope
	singleThreaded   bool
	skipLintBinding  bool
	declaredProjects rslintconfig.DeclaredProjectsSnapshot
	targets          []target.File
	policies         []plannedTargetPolicy

	plan projectPlan
	configInputs
	sourceProbe             *overlayProbe
	execution               *targetedProjectExecution
	hasOwners               bool
	groups                  []projectTargetGroup
	rootOwners              []int
	allDeclaredDirectOwners []int
}

func equalProjectPolicy(
	left, right rslintconfig.ProjectPolicy,
	verifiedDecls *map[[2]*rslintconfig.ProjectDeclaration]struct{},
) bool {
	if left.ServiceRootDirectory != right.ServiceRootDirectory ||
		left.ProjectDisabled != right.ProjectDisabled ||
		left.DefaultProjectDisabled != right.DefaultProjectDisabled ||
		left.TSConfigRootDirOverride != right.TSConfigRootDirOverride {
		return false
	}
	if (left.ExplicitProject == nil) != (right.ExplicitProject == nil) {
		return false
	}
	if left.ExplicitProject != nil {
		pair := [2]*rslintconfig.ProjectDeclaration{left.ExplicitProject, right.ExplicitProject}
		if verifiedDecls != nil && *verifiedDecls != nil {
			if _, ok := (*verifiedDecls)[pair]; ok {
				return true
			}
		}
		if left.ExplicitProject.BaseDirectory != right.ExplicitProject.BaseDirectory ||
			!slices.Equal(left.ExplicitProject.Patterns, right.ExplicitProject.Patterns) {
			return false
		}
		if verifiedDecls != nil {
			if *verifiedDecls == nil {
				*verifiedDecls = make(map[[2]*rslintconfig.ProjectDeclaration]struct{})
			}
			(*verifiedDecls)[pair] = struct{}{}
		}
	}
	return true
}

func (f *plannedProjectFallback) matches(request ProjectBuildRequest) bool {
	if f.scope != request.Scope ||
		f.singleThreaded != request.SingleThreaded ||
		f.skipLintBinding != request.SkipLintBinding {
		return false
	}
	if request.Scope == AllDeclared && !f.declaredProjects.Equal(request.Configs) {
		return false
	}
	if !slices.Equal(f.targets, request.Targets.Files) {
		return false
	}
	var verifiedDecls map[[2]*rslintconfig.ProjectDeclaration]struct{}
	for i, file := range request.Targets.Files {
		policy, ok := request.Policies[file]
		if ok != f.policies[i].present || (ok && !equalProjectPolicy(policy, f.policies[i].policy, &verifiedDecls)) {
			return false
		}
	}
	return true
}

func (s *Session) buildPlannedFallback(
	request ProjectBuildRequest,
	plan projectPlan,
	execution *targetedProjectExecution,
	hasOwners bool,
	groups []projectTargetGroup,
	rootOwners []int,
	allDeclaredDirectOwners []int,
) *plannedProjectFallback {
	if execution != nil {
		specs := slices.Clone(plan.specs)
		for i := range specs {
			if specs[i].parsed == nil && execution.slots[i].parseErr == nil && execution.slots[i].config != nil {
				specs[i].parsed = execution.slots[i].config
			}
		}
		plan.specs = specs
		execution.plan = plan
	}
	var clonedDecls map[*rslintconfig.ProjectDeclaration]*rslintconfig.ProjectDeclaration
	policies := make([]plannedTargetPolicy, len(request.Targets.Files))
	for i, file := range request.Targets.Files {
		policy, ok := request.Policies[file]
		if ok && policy.ExplicitProject != nil {
			if clonedDecls == nil {
				clonedDecls = make(map[*rslintconfig.ProjectDeclaration]*rslintconfig.ProjectDeclaration)
			}
			cloned, exists := clonedDecls[policy.ExplicitProject]
			if !exists {
				cloned = &rslintconfig.ProjectDeclaration{
					BaseDirectory: policy.ExplicitProject.BaseDirectory,
					Patterns:      slices.Clone(policy.ExplicitProject.Patterns),
				}
				clonedDecls[policy.ExplicitProject] = cloned
			}
			policy.ExplicitProject = cloned
		}
		policies[i] = plannedTargetPolicy{present: ok, policy: policy}
	}
	var declaredProjects rslintconfig.DeclaredProjectsSnapshot
	if request.Scope == AllDeclared {
		declaredProjects = rslintconfig.SnapshotDeclaredProjects(request.Configs)
	}
	return &plannedProjectFallback{
		scope:                   request.Scope,
		singleThreaded:          request.SingleThreaded,
		skipLintBinding:         request.SkipLintBinding,
		declaredProjects:        declaredProjects,
		targets:                 slices.Clone(request.Targets.Files),
		policies:                policies,
		plan:                    plan,
		execution:               execution,
		hasOwners:               hasOwners,
		groups:                  groups,
		rootOwners:              rootOwners,
		allDeclaredDirectOwners: allDeclaredDirectOwners,
	}
}

// Freeze the dependency list after all config parsers have joined. Retain
// neither the mutable set nor the parsing filesystem in the reusable plan.
func (plan *projectPlan) freezeConfigInputs() configInputs {
	deps := plan.configDeps
	plan.configDeps = nil
	if deps == nil {
		deps = &configDependencies{}
	}
	for _, spec := range plan.specs {
		deps.record(spec.tsconfigPath)
		if parsed := spec.parsed; parsed != nil {
			deps.record(parsed.ConfigName().AsString(), parsed.ConfigFileName().AsString())
			for _, ext := range parsed.ExtendedSourceFiles() {
				deps.record(ext.AsString())
			}
			for _, ref := range parsed.ResolvedProjectReferencePaths() {
				deps.record(ref.AsString())
			}
		}
	}
	return deps.configInputs
}

func (s *Session) storePlannedFallback(
	request ProjectBuildRequest,
	plan projectPlan,
	execution *targetedProjectExecution,
	hasOwners bool,
	groups []projectTargetGroup,
	rootOwners []int,
	allDeclaredDirectOwners []int,
) {
	if s == nil {
		return
	}
	s.plannedFallback = s.buildPlannedFallback(
		request,
		plan,
		execution,
		hasOwners,
		groups,
		rootOwners,
		allDeclaredDirectOwners,
	)
}

func (f *plannedProjectFallback) validFor(probe *overlayProbe) bool {
	return !f.invalidatedByProbe(probe) && (f.sourceProbe == probe || !f.invalidatedByProbe(f.sourceProbe))
}

func (s *Session) storeReusableProjectPlan(
	request ProjectBuildRequest,
	plan projectPlan,
	hasOwners bool,
	groups []projectTargetGroup,
	rootOwners []int,
	allDeclaredDirectOwners []int,
) {
	if s == nil || s.reuseState == nil {
		return
	}
	// TypeScript may return a partial command line after an unreadable
	// extends file. Retry parsing it on the next generation.
	if plan.configDeps != nil && plan.configDeps.readFailed.Load() {
		return
	}
	// Never retain *targetedProjectExecution across generations: execution slots
	// hold built *compiler.Program references and session-specific VFS pointers.
	fallback := s.buildPlannedFallback(
		request,
		plan,
		nil,
		hasOwners,
		groups,
		rootOwners,
		allDeclaredDirectOwners,
	)
	fallback.configInputs = fallback.plan.freezeConfigInputs()
	if s.context != nil {
		fallback.sourceProbe = s.context.current.Load().probe
	}
	s.reuseState.projectPlan = fallback
	s.validatedPlan = fallback
}

func (s *Session) takePlannedFallback(request ProjectBuildRequest) *plannedProjectFallback {
	if s == nil {
		return nil
	}
	if s.plannedFallback != nil {
		fallback := s.plannedFallback
		s.plannedFallback = nil
		if fallback.matches(request) {
			return fallback
		}
	}
	if s.reuseState != nil && s.reuseState.projectPlan != nil {
		candidate := s.reuseState.projectPlan
		if s.validatedPlan != candidate {
			var probe *overlayProbe
			if s.context != nil {
				probe = s.context.current.Load().probe
			}
			if !candidate.validFor(probe) {
				return nil
			}
			s.validatedPlan = candidate
		}
		if candidate.matches(request) {
			return candidate
		}
	}
	return nil
}

func mayHaveUnboundRootBatches(
	files []target.File,
	policies map[target.File]rslintconfig.ProjectPolicy,
) bool {
	if len(files) <= unboundRootBatchSize || policies == nil {
		return false
	}
	eligible := 0
	for _, file := range files {
		if _, ok := policies[file]; !ok {
			continue
		}
		eligible++
	}
	return eligible > unboundRootBatchSize
}

func partitionUnboundRootBatches(
	files []target.File,
	policies map[target.File]rslintconfig.ProjectPolicy,
	cwd string,
	cs tspath.CaseSensitivity,
) ([][]target.File, []target.File) {
	if len(files) <= unboundRootBatchSize || policies == nil {
		return nil, nil
	}
	for _, file := range files {
		if _, ok := policies[file]; !ok {
			return nil, nil
		}
	}
	if !allRootsSupportedByParser(files, cs) {
		return nil, nil
	}
	groups := groupUnboundTargets(files, cwd, cs)
	if len(groups) != 1 {
		return nil, nil
	}
	sorted := slices.Clone(groups[0])
	sort.Slice(sorted, func(left, right int) bool {
		return sorted[left].Path < sorted[right].Path
	})
	// Isolate roots with distinct exact-case spellings of any shared
	// case-folded ancestor directory into contiguous runs before balanced
	// batching so a single batch resolver's case-folded package.json cache
	// never merges conflicting overlay manifests while preserving exact sorted
	// target and first-error order vs LoadCLI. Normal repos with no
	// ancestor-case collisions take the single balanced-split fast path unchanged.
	collisionFreeRuns := splitContiguousCaseCollidingAncestorRuns(sorted, cwd, cs)
	batches := make([][]target.File, 0, len(collisionFreeRuns))
	for _, run := range collisionFreeRuns {
		batchCount := (len(run) + unboundRootBatchSize - 1) / unboundRootBatchSize
		baseSize := len(run) / batchCount
		remainder := len(run) % batchCount
		start := 0
		for i := range batchCount {
			size := baseSize
			if i < remainder {
				size++
			}
			end := start + size
			batches = append(batches, run[start:end:end])
			start = end
		}
	}
	return batches, sorted
}

func splitContiguousCaseCollidingAncestorRuns(
	sorted []target.File,
	cwd string,
	cs tspath.CaseSensitivity,
) [][]target.File {
	if cs.IsCaseSensitive() || len(sorted) < 2 {
		return [][]target.File{sorted}
	}
	var cwdDir tspath.RootedDirectoryPath
	if rootedCwd, ok := tspath.TryRootedPathFromAbsolute(cwd); ok {
		cwdDir = tspath.RootedDirectoryPathFromPath(rootedCwd)
	}
	normalizePath := func(path string) string {
		if cwdDir != "" {
			return tspath.GetNormalizedAbsolutePath(path, cwdDir)
		}
		return tspath.ResolvePath(cwd, path)
	}
	seen := make(map[tspath.PathKey]string)
	var collidingKeys map[tspath.PathKey]struct{}
	for _, file := range sorted {
		dir := tspath.GetDirectoryPath(normalizePath(file.Path))
		for dir != "" {
			key := hostfs.PathKey(dir, cwd, cs)
			if prev, exists := seen[key]; exists {
				if prev != dir {
					if collidingKeys == nil {
						collidingKeys = make(map[tspath.PathKey]struct{})
					}
					collidingKeys[key] = struct{}{}
				} else {
					break
				}
			} else {
				seen[key] = dir
			}
			parent := tspath.GetDirectoryPath(dir)
			if parent == "" || parent == dir {
				break
			}
			dir = parent
		}
	}
	if len(collidingKeys) == 0 {
		return [][]target.File{sorted}
	}
	type ancestorConstraint struct {
		key      tspath.PathKey
		spelling string
	}
	var runs [][]target.File
	runStart := 0
	runSpellings := make(map[tspath.PathKey]string, len(collidingKeys))
	var constraints []ancestorConstraint
	for i, file := range sorted {
		constraints = constraints[:0]
		dir := tspath.GetDirectoryPath(normalizePath(file.Path))
		for dir != "" {
			key := hostfs.PathKey(dir, cwd, cs)
			if _, collides := collidingKeys[key]; collides {
				constraints = append(constraints, ancestorConstraint{key: key, spelling: dir})
			}
			parent := tspath.GetDirectoryPath(dir)
			if parent == "" || parent == dir {
				break
			}
			dir = parent
		}
		conflicts := false
		for _, c := range constraints {
			if existing, ok := runSpellings[c.key]; ok && existing != c.spelling {
				conflicts = true
				break
			}
		}
		if conflicts {
			runs = append(runs, sorted[runStart:i:i])
			runStart = i
			clear(runSpellings)
		}
		for _, c := range constraints {
			runSpellings[c.key] = c.spelling
		}
	}
	runs = append(runs, sorted[runStart:len(sorted):len(sorted)])
	return runs
}

func buildKnownRootPaths(sorted []target.File, cwd string, cs tspath.CaseSensitivity) map[tspath.PathKey]string {
	var cwdDir tspath.RootedDirectoryPath
	if rootedCwd, ok := tspath.TryRootedPathFromAbsolute(cwd); ok {
		cwdDir = tspath.RootedDirectoryPathFromPath(rootedCwd)
	}
	knownPaths := make(map[tspath.PathKey]string, len(sorted))
	for _, file := range sorted {
		var normalized string
		if cwdDir != "" {
			normalized = tspath.GetNormalizedAbsolutePath(file.Path, cwdDir)
		} else {
			normalized = tspath.ResolvePath(cwd, file.Path)
		}
		knownPaths[hostfs.PathKey(normalized, cwd, cs)] = normalized
	}
	return knownPaths
}

// hasCaseCollidingAncestorDirs reports whether two roots in sorted share a
// case-folded ancestor directory key under distinct raw spellings (for example
// src/Pkg/a.ts and src/pkg/b.ts on a case-insensitive filesystem). Because
// packagejson.InfoCache keys manifests by case-folded directory, sharing a
// batch resolver across such roots would make batch load order decide which
// overlay manifest wins; callers fall back to per-batch resolvers instead.
func hasCaseCollidingAncestorDirs(sorted []target.File, cwd string, cs tspath.CaseSensitivity) bool {
	if cs.IsCaseSensitive() || len(sorted) < 2 {
		return false
	}
	var cwdDir tspath.RootedDirectoryPath
	if rootedCwd, ok := tspath.TryRootedPathFromAbsolute(cwd); ok {
		cwdDir = tspath.RootedDirectoryPathFromPath(rootedCwd)
	}
	seen := make(map[tspath.PathKey]string)
	for _, file := range sorted {
		var normalized string
		if cwdDir != "" {
			normalized = tspath.GetNormalizedAbsolutePath(file.Path, cwdDir)
		} else {
			normalized = tspath.ResolvePath(cwd, file.Path)
		}
		dir := tspath.GetDirectoryPath(normalized)
		for dir != "" {
			key := hostfs.PathKey(dir, cwd, cs)
			if prev, exists := seen[key]; exists {
				if prev != dir {
					return true
				}
				break
			}
			seen[key] = dir
			parent := tspath.GetDirectoryPath(dir)
			if parent == "" || parent == dir {
				break
			}
			dir = parent
		}
	}
	return false
}

// hasCaseInsensitiveOverlayManifest reports whether fs wraps any *hostfs.OverlayVFS
// containing a virtual package.json on a case-insensitive filesystem. Because
// OverlayVFS matches VirtualFiles by exact key casing while packagejson.InfoCache
// keys manifests by case-folded directory, sharing a batch resolver across
// sibling batches would let batch load order decide whether an overlaid manifest
// or a differently-cased lookup wins even when the manifest directory contains
// no lint roots.
func hasCaseInsensitiveOverlayManifest(fs vfs.FS, cs tspath.CaseSensitivity) bool {
	if cs.IsCaseSensitive() {
		return false
	}
	return hostfs.HasOverlayPackageJSON(fs)
}

func (execution *targetedProjectExecution) loadTargetsByProject(
	request ProjectBuildRequest,
) (map[int][]target.File, bool, []projectTargetGroup, []int, []int, error) {
	plan := execution.plan
	files := request.Targets.Files
	filesByProject := make(map[int][]target.File)
	if request.SkipLintBinding {
		// Discovery has already selected the service owners. The complete
		// Program set only needs to validate their selected sources.
		for _, file := range files {
			indexes := plan.targetProjects[file]
			if request.Policies[file].ServiceRootDirectory != "" && len(indexes) > 0 {
				owner := indexes[0]
				filesByProject[owner] = append(filesByProject[owner], file)
			}
		}
		return filesByProject, false, nil, nil, nil, nil
	}
	if len(plan.specs) == 0 {
		if len(files) > 0 {
			filesByProject[-1] = slices.Clone(files)
		}
		return filesByProject, false, nil, nil, nil, nil
	}
	groups := groupTargetsByProjects(files, plan.targetProjects, func(owner string) []int {
		return orderedProjectIndexesForConfig(plan, owner)
	})
	var owners []int
	var allDeclaredDirectOwners []int
	hasDirectOwners := false
	if request.Scope == AllDeclared {
		// Use the complete build's batch identity ranking and preserve
		// authoritative service selections, including missing sources.
		owners, allDeclaredDirectOwners = execution.activeRootOwners(files, groups)
	} else {
		var err error
		owners, err = execution.selectRootOwners(files, request.Scope, groups, nil)
		if err != nil {
			return nil, false, nil, nil, nil, err
		}
		hasDirectOwners = true
	}
	for index, file := range files {
		owner := owners[index]
		filesByProject[owner] = append(filesByProject[owner], file)
	}
	return filesByProject, hasDirectOwners, groups, owners, allDeclaredDirectOwners, nil
}

// Metadata suffices only for direct roots accepted by the compiler's
// extension policy. Aliases and content mappers retain the complete binding
// path, whose lookup can resolve their source identity across projects.
func (s *Session) hasIndependentRoots(parsed *tsoptions.ParsedCommandLine, files []target.File, sourceReferences bool) bool {
	if len(files) == 0 {
		// With no sources to bind or validate, the Program can be constructed
		// independently with its complete roots, references and options.
		return true
	}
	if len(parsed.ContentMapperExtensions()) != 0 {
		return false
	}
	options := parsed.CompilerOptions()
	supported := tsoptions.GetSupportedExtensionsWithJsonIfResolveJsonModule(options, tsoptions.GetSupportedExtensions(options, nil))
	cs := hostfs.VFSCaseSensitivity(s.FS())
	roots := make(map[string]struct{}, len(parsed.FileNames()))
	identities := make(map[tspath.PathKey]string, len(parsed.FileNames()))
	for _, name := range parsed.FileNames() {
		nameStr := name.AsString()
		identity := cs.PathKey(name.AsPath())
		if previous, exists := identities[identity]; exists && previous != nameStr {
			return false
		}
		identities[identity] = nameStr
		roots[nameStr] = struct{}{}
	}
	for _, file := range files {
		if _, direct := roots[file.Path]; !direct {
			return false
		}
		if !sourceReferences && !options.AllowNonTsExtensions.IsTrue() {
			accepted := false
			name := cs.Canonicalize(file.Path)
			for _, extensions := range supported {
				accepted = accepted || tspath.FileExtensionIsOneOf(name, extensions)
			}
			if !accepted {
				return false
			}
		}
	}
	if !sourceReferences && len(parsed.ProjectReferences()) != 0 {
		return s.referencesLeaveRootsUnchanged(parsed, files)
	}
	return true
}

// Ordinary project references can redirect a listed source root to a .d.ts
// output. Their presence alone does not couple unrelated lint bindings: only
// roots present in the recursive reference metadata can be redirected. This
// conservative membership check never constructs a Program or changes its
// reference mode. Unknown metadata retains the complete binding path and its
// authoritative validation/error order.
func (s *Session) referencesLeaveRootsUnchanged(parsed *tsoptions.ParsedCommandLine, files []target.File) bool {
	cs := hostfs.VFSCaseSensitivity(s.FS())
	selected := make(map[tspath.PathKey]struct{}, len(files))
	for _, file := range files {
		selected[hostfs.PathKey(file.Path, "", cs)] = struct{}{}
	}
	root := cs.PathKey(parsed.ConfigName().AsPath())
	seen := make(map[tspath.PathKey]struct{})
	var visit func(*tsoptions.ParsedCommandLine) bool
	visit = func(parent *tsoptions.ParsedCommandLine) bool {
		for _, name := range parent.ResolvedProjectReferencePaths() {
			path := cs.PathKey(name.AsPath())
			// Ordinary construction can reparse a cycle's root with a distinct
			// config identity, unlike the service's special root host.
			if path == root {
				return false
			}
			if _, visited := seen[path]; visited {
				continue
			}
			seen[path] = struct{}{}
			nameStr := name.AsString()
			child, err := s.context.parseConfig(tspath.GetDirectoryPath(nameStr), nameStr)
			if err != nil || child == nil || len(child.ContentMapperExtensions()) != 0 {
				return false
			}
			if filePaths := child.FilePaths(); filePaths != nil {
				for path := range filePaths.Keys() {
					if _, overlaps := selected[path]; overlaps {
						return false
					}
				}
			}
			if !visit(child) {
				return false
			}
		}
		return true
	}
	return visit(parsed)
}

const (
	thinRootMaxDirectRoots       = 32
	maxPreLoadReferenceRootBoost = 250
)

// estimatedConfiguredRootCount computes a non-allocating-I/O static lower bound
// on a project's source file count for LPT scheduling by summing root files of
// referenced projects already parsed in slots (capped at
// maxPreLoadReferenceRootBoost so shared composite references do not serialize
// independent subprojects before post-Acquire reconciliation).
func estimatedConfiguredRootCount(
	owner int,
	parsed *tsoptions.ParsedCommandLine,
	slots []targetedProjectSlot,
	specIndexByConfigPath map[tspath.PathKey]int,
	cs tspath.CaseSensitivity,
) int {
	directRoots := len(parsed.FileNames())
	if len(parsed.ProjectReferences()) == 0 || len(slots) == 0 {
		return directRoots
	}
	visited := make([]bool, len(slots))
	if owner >= 0 && owner < len(visited) {
		visited[owner] = true
	}
	refRoots := 0
	var walk func(*tsoptions.ParsedCommandLine)
	walk = func(current *tsoptions.ParsedCommandLine) {
		for _, refPath := range current.ResolvedProjectReferencePaths() {
			if refRoots >= maxPreLoadReferenceRootBoost {
				return
			}
			idx, ok := specIndexByConfigPath[cs.PathKey(refPath.AsPath())]
			if !ok || idx < 0 || idx >= len(slots) || visited[idx] {
				continue
			}
			visited[idx] = true
			refConfig := slots[idx].config
			if refConfig == nil || slots[idx].parseErr != nil {
				continue
			}
			refRoots += len(refConfig.FileNames())
			if len(refConfig.ProjectReferences()) > 0 && refRoots < maxPreLoadReferenceRootBoost {
				walk(refConfig)
			}
		}
	}
	walk(parsed)
	return directRoots + min(maxPreLoadReferenceRootBoost, refRoots)
}
