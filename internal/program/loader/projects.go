package loader

import (
	"fmt"
	"runtime"
	"sort"
	"sync"

	"github.com/microsoft/TypeScript/tsc/shim/compiler"
	"github.com/microsoft/TypeScript/tsc/shim/tsoptions"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs"
	rslintconfig "github.com/web-infra-dev/rslint/internal/config"
	"github.com/web-infra-dev/rslint/internal/config/target"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/program/budget"
	"github.com/web-infra-dev/rslint/internal/program/checkerpool"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs/projectfs"
	"github.com/web-infra-dev/rslint/internal/utils/sysmem"
)

const (
	// maxOuterProjectProgramBuilds caps outer concurrent compiler.NewProgram
	// fan-out so nested parse/bind work groups do not cause O(GOMAXPROCS^2)
	// goroutine contention and peak AST heap spikes on high-core machines.
	maxOuterProjectProgramBuilds = 4
)

func maxConcurrentProjectProgramBuilds(singleThreaded bool, projectCount int, memCache *checkerpool.MemoryLimitCache) int {
	if singleThreaded || projectCount <= 1 {
		return 1
	}
	gomaxprocs := runtime.GOMAXPROCS(0)
	if gomaxprocs <= 1 {
		return 1
	}
	return maxConcurrentProjectProgramBuildsForResources(singleThreaded, projectCount, memCache.Get(), gomaxprocs)
}

func maxConcurrentProjectProgramBuildsForResources(singleThreaded bool, projectCount int, limit sysmem.MemoryLimit, gomaxprocs int) int {
	if singleThreaded || projectCount <= 1 || gomaxprocs <= 1 {
		return 1
	}
	return min(projectCount, maxOuterProjectProgramBuilds, budget.MaxConcurrentProgramsForResources(limit, gomaxprocs))
}

type configOrders map[string]int

// ProjectScope preserves the validation and checking ranges of CLI/API callers.
// Plain lint uses selected targets to guide project construction.
type ProjectScope uint8

const (
	AllDeclared ProjectScope = iota
	ActiveOwners
	Targeted
)

type ProjectBuildRequest struct {
	// Configs retains the program-wide declaration range for AllDeclared.
	// Ordinary lint candidates come exclusively from Policies.
	Configs        map[string]rslintconfig.RslintConfig
	Targets        target.Plan
	Policies       map[target.File]rslintconfig.ProjectPolicy
	Scope          ProjectScope
	SingleThreaded bool
	// SkipLintBinding keeps the selected targets of an AllDeclared request
	// for project discovery and service source validation only.
	SkipLintBinding bool
	// IncludeProgramRootIdentities freezes physical roots of diagnostic-capable
	// Programs into the returned metadata without retaining their ASTs.
	IncludeProgramRootIdentities bool
	// OneShot opts into ephemeral per-batch source handling and post-native
	// ShrinkToAnchor checker reclamation when the Session will not be reused for
	// later builds. On purely source-only streamed plans (zero configured
	// projects), without RequiresCrossFileAST rules completed batches release
	// both ASTs and raw source text between batches; with RequiresCrossFileAST
	// rules completed batches release parsed+bound ASTs between batches while
	// sharing a RootUniverse raw-text snapshot that is released once the final
	// batch completes. On mixed plans with configured projects, source snapshots
	// stay coherent across configured projects and any overlapping unbound loads
	// while configured projects remain pending, and are released once all
	// configured projects (and any in-flight snapshot-caching unbound loads)
	// finish so subsequent unbound batches stop pinning raw source text. Implies
	// RightSizeCheckerPools. Leave false (the default) for reusable Sessions so
	// every file count populates the Session's source-snapshot generation until
	// InvalidateSourceSnapshots.
	OneShot bool
	// RightSizeCheckerPools creates right-sized checker pools scaled to target
	// or full-program demand independently of OneShot (for example, so callers
	// that reuse built Programs still right-size checkers to active targets
	// while keeping ShrinkToAnchor gated on OneShot / ReclaimCheckers).
	RightSizeCheckerPools bool
	// ReclaimCheckers enables post-native ShrinkToAnchor and per-shard checker
	// reclamation independently of OneShot when built Programs are not shared
	// across owners or reused after their round finishes (for example on
	// multi-round --fix runs where each round constructs fresh compiler
	// Programs and reuses ASTs via ParseCache, never checkers). Implies
	// RightSizeCheckerPools. Leave false (the default) when built Programs may
	// be reused across multiple runs.
	ReclaimCheckers bool
	// RetainBuildCache keeps the Session's AST ParseCache populated after the
	// final planned load completes (instead of calling ReleaseBuildCache inside
	// PlanLoads) so callers that post-process loaded bindings—such as API alias
	// reconciliation via NewReadThroughASTSession—can reuse unchanged ASTs on
	// the final load before releasing the build cache explicitly.
	RetainBuildCache bool
	// LazyModuleResolution defers per-file direct import and string-literal
	// module-augmentation resolution in source-only root Programs until first
	// query. Callers must only enable this when the supplied filesystem view is
	// immutable for the lifetime of the published Programs (matching
	// lintprogram.RootOptions.LazyModuleResolution). Leave false (the default)
	// to freeze module resolutions eagerly during Load().
	LazyModuleResolution bool
	// LazyModuleResolutionForTarget, when non-nil, reports whether a target
	// permits deferring per-file direct import and module-augmentation
	// resolution in source-only root Programs (for example, targets with zero
	// enabled Go rules declaring RequiresModuleResolution). A source-only root
	// Program defers direct module resolution when LazyModuleResolution is true
	// or when no cross-file RootUniverse is active and
	// LazyModuleResolutionForTarget returns true for every target in that batch
	// (including any mapped target at its exact source path). Leave nil (the
	// default) to rely solely on LazyModuleResolution.
	LazyModuleResolutionForTarget func(target.File) bool
	// SkipSourceBinding, when non-nil, reports whether a target requires no
	// TypeScript binder pass (for example, source-only targets with zero native
	// Go rules and no type checking). A source-only root Program skips
	// binder.BindSourceFile only when SkipSourceBinding returns true for every
	// target in that batch and no cross-file RootUniverse is active. Leave nil
	// (the default) to bind every source-only root Program.
	SkipSourceBinding func(target.File) bool
}

func (r ProjectBuildRequest) usesRightSizedCheckerPools() bool {
	return r.OneShot || r.RightSizeCheckerPools || r.ReclaimCheckers
}

func (r ProjectBuildRequest) allowCheckerPoolShrink() bool {
	return r.OneShot || r.ReclaimCheckers
}

// ProjectSet is the stable, deduplicated set of configured project generations
// built for one load pass. Its compiler backing and config associations are
// private assembly details; consumers use Programs after loading or binding.
type ProjectSet struct {
	compilerPrograms      []*compiler.Program
	programs              []*lintprogram.Program
	configOrders          []configOrders
	programRootIdentities []string
	targetBinding         *projectTargetBinding
	// Missing entries use ordinary owner declarations. Present entries are an
	// ordered candidate list; an empty list explicitly leaves a target unbound.
	targetProjects                map[target.File][]int
	lazyModuleResolution          bool
	lazyModuleResolutionForTarget func(target.File) bool
	skipSourceBinding             func(target.File) bool
	fsCache                       *lintprogram.SharedFSCache
	fsCacheFS                     vfs.FS
	fsCacheVersion                batchResolverVersion
}

// Programs returns the configured rslint Programs in stable project-plan order.
// The slice is read-only and remains owned by the ProjectSet.
func (projects ProjectSet) Programs() []*lintprogram.Program {
	return projects.programs
}

// ProgramRootIdentities returns the optional frozen physical root projection.
// The read-only slice contains no Program or source-file references.
func (projects ProjectSet) ProgramRootIdentities() []string {
	return projects.programRootIdentities
}

func (projects ProjectSet) Len() int {
	return len(projects.programs)
}

type projectSpec struct {
	tsconfigPath string
	programCwd   string
	configOrders configOrders
	// Discovery can supply parsed roots before construction. Service projects
	// use source references; ordinary declarations keep their existing mode.
	parsed           *tsoptions.ParsedCommandLine
	sourceReferences bool
}

type projectPlan struct {
	specs       []projectSpec
	configDeps  *configDependencies
	terminalErr error
	// These indexes refer to specs until execution compacts the retained set.
	targetProjects map[target.File][]int
}

func exactPathID(filePath string) string {
	return rslintconfig.ExactPathID(filePath)
}

type projectPolicyID struct {
	options       rslintconfig.ProjectPolicy
	baseDirectory string
	firstPattern  *string
	patternCount  int
}

func projectPolicyIdentity(policy rslintconfig.ProjectPolicy) projectPolicyID {
	key := projectPolicyID{options: policy}
	key.options.ExplicitProject = nil
	key.options.RequiresCrossFileAST = false
	if declaration := policy.ExplicitProject; declaration != nil {
		key.baseDirectory = declaration.BaseDirectory
		key.patternCount = len(declaration.Patterns)
		if key.patternCount > 0 {
			key.firstPattern = &declaration.Patterns[0]
		}
	}
	return key
}

func buildProjectPlan(request ProjectBuildRequest, fsys vfs.FS) projectPlan {
	plan := projectPlan{}
	if request.Scope == AllDeclared {
		plan = buildDeclaredProjectPlan(request, fsys)
		if plan.terminalErr != nil {
			return plan
		}
	}
	if len(request.Targets.Files) == 0 {
		return plan
	}
	// The complete type-check set and a lint target's candidates are distinct.
	// Reuse an existing explicit project when present, but always publish an
	// override (including empty) so unrelated targets cannot borrow its types.
	programByTsconfig := make(map[string]int, len(plan.specs))
	for index, spec := range plan.specs {
		programByTsconfig[exactPathID(spec.tsconfigPath)] = index
	}
	plan.targetProjects = make(map[target.File][]int, len(request.Targets.Files))
	// Different rule matches can wrap the same immutable authored project
	// patterns in separate declarations. Reuse their expansion and candidate
	// slice within this request, while retaining every path/policy context.
	indexesByPolicy := make(map[projectPolicyID][]int)
	for _, file := range request.Targets.Files {
		policy, resolved := request.Policies[file]
		if !resolved {
			plan.terminalErr = fmt.Errorf("missing effective project policy for %q", file.Path)
			return plan
		}
		key := projectPolicyIdentity(policy)
		indexes, cached := indexesByPolicy[key]
		if !cached {
			paths, err := rslintconfig.ResolveProjectPaths(policy, fsys)
			if err != nil {
				plan.terminalErr = fmt.Errorf("resolve tsconfigs for %q: %w", file.Path, err)
				return plan
			}
			for _, path := range paths {
				pathID := exactPathID(path)
				index, exists := programByTsconfig[pathID]
				if !exists {
					index = len(plan.specs)
					programByTsconfig[pathID] = index
					plan.specs = append(plan.specs, projectSpec{
						tsconfigPath: path, programCwd: tspath.GetDirectoryPath(path),
					})
				}
				indexes = append(indexes, index)
			}
			indexesByPolicy[key] = indexes
		}
		plan.targetProjects[file] = indexes
	}
	return plan
}

// buildDeclaredProjectPlan preserves the program-wide checking range. Raw
// declarations and its historical default project are intentionally independent
// of the effective per-file candidates added by buildProjectPlan.
func buildDeclaredProjectPlan(request ProjectBuildRequest, fsys vfs.FS) projectPlan {
	configMap := request.Configs
	if len(configMap) == 0 {
		return projectPlan{}
	}

	configDirs := make([]string, 0, len(configMap))
	for configDir := range configMap {
		configDirs = append(configDirs, configDir)
	}
	sort.Strings(configDirs)

	plan := projectPlan{}
	programByTsconfig := make(map[string]int)
	addPaths := func(owner string, paths []string) {
		ownerID := exactPathID(owner)
		for order, path := range paths {
			pathID := exactPathID(path)
			index, exists := programByTsconfig[pathID]
			if !exists {
				index = len(plan.specs)
				programByTsconfig[pathID] = index
				plan.specs = append(plan.specs, projectSpec{
					tsconfigPath: path, programCwd: tspath.GetDirectoryPath(path), configOrders: configOrders{},
				})
			}
			if _, associated := plan.specs[index].configOrders[ownerID]; !associated {
				plan.specs[index].configOrders[ownerID] = order
			}
		}
	}
	type pathContext struct {
		root            string
		defaultDisabled bool
	}
	targetsByOwner := make(map[string][]target.File)
	for _, file := range request.Targets.Files {
		targetsByOwner[file.ConfigDirectory] = append(targetsByOwner[file.ConfigDirectory], file)
	}
	for _, configDir := range configDirs {
		contexts := make(map[pathContext]struct{})
		for _, file := range targetsByOwner[configDir] {
			policy := request.Policies[file]
			key := pathContext{root: policy.TSConfigRootDirOverride, defaultDisabled: policy.DefaultProjectDisabled}
			if policy.ServiceRootDirectory != "" || policy.ProjectDisabled {
				// Type checking retains raw explicit declarations at this target's
				// root, but a service/clear target never requests an implicit project.
				key.defaultDisabled = true
			}
			contexts[key] = struct{}{}
		}
		if len(contexts) == 0 {
			contexts[pathContext{}] = struct{}{}
		}
		keys := make([]pathContext, 0, len(contexts))
		for key := range contexts {
			keys = append(keys, key)
		}
		sort.Slice(keys, func(left, right int) bool {
			if keys[left].root != keys[right].root {
				return keys[left].root < keys[right].root
			}
			return !keys[left].defaultDisabled && keys[right].defaultDisabled
		})
		for _, key := range keys {
			paths, err := rslintconfig.ResolveTsConfigPathsWithPolicy(configMap[configDir], configDir, fsys, rslintconfig.ProjectPolicy{
				TSConfigRootDirOverride: key.root, DefaultProjectDisabled: key.defaultDisabled,
			})
			if err != nil {
				plan.terminalErr = fmt.Errorf("resolve tsconfigs for %q: %w", configDir, err)
				return plan
			}
			addPaths(configDir, paths)
		}
	}
	return plan
}

func (s *Session) executeProjectPlan(plan projectPlan, singleThreaded bool) (ProjectSet, error) {
	return s.executeProjectPlanWithCache(&plan, singleThreaded, false, false, false)
}

func (s *Session) executeProjectPlanWithCache(plan *projectPlan, singleThreaded bool, rightSizePools bool, allowShrink bool, recordParsed bool) (ProjectSet, error) {
	if err := s.validate(); err != nil {
		return ProjectSet{}, err
	}
	if len(plan.specs) == 0 {
		if plan.terminalErr != nil {
			return ProjectSet{}, plan.terminalErr
		}
		return ProjectSet{targetProjects: plan.targetProjects}, nil
	}
	genBefore := s.refreshSnapshots()
	versionBefore := genBefore.resolverVersion()
	tracksWrites := genBefore.tracksWrites()
	compilerPrograms := make([]*compiler.Program, len(plan.specs))
	var parsedConfigs []*tsoptions.ParsedCommandLine
	if recordParsed {
		parsedConfigs = make([]*tsoptions.ParsedCommandLine, len(plan.specs))
	}
	errs := make([]error, len(plan.specs))
	var memCache checkerpool.MemoryLimitCache
	workerCount := maxConcurrentProjectProgramBuilds(singleThreaded, len(plan.specs), &memCache)
	parallel := !singleThreaded && workerCount > 1
	if parallel {
		s.context.enableConcurrentProgramQueries()
	}
	if !singleThreaded && len(plan.specs) > 1 {
		memCache.SetConcurrentPrograms(len(plan.specs))
	}
	poolFactoryForConfig := func(parsed *tsoptions.ParsedCommandLine) func(*compiler.Program) compiler.CheckerPool {
		if !rightSizePools {
			return nil
		}
		rootCount := 0
		if parsed != nil {
			rootCount = len(parsed.FileNames())
		}
		return checkerpool.NewFullProgramRightSizedCheckerPoolFactoryWithMemoryCache(rootCount, allowShrink, &memCache)
	}
	build := func(index int) {
		spec := plan.specs[index]
		if spec.parsed != nil {
			if parsedConfigs != nil {
				parsedConfigs[index] = spec.parsed
			}
			compilerPrograms[index], errs[index] = s.context.createProjectProgramFromParsedConfigWithPool(
				singleThreaded, spec.programCwd, spec.parsed, spec.sourceReferences, poolFactoryForConfig(spec.parsed),
			)
			return
		}
		if parsedConfigs != nil || rightSizePools {
			parsed, err := s.context.parsePlanConfig(spec.programCwd, spec.tsconfigPath, plan.configDeps)
			if err != nil {
				errs[index] = err
				return
			}
			if parsedConfigs != nil {
				parsedConfigs[index] = parsed
			}
			compilerPrograms[index], errs[index] = s.context.createProjectProgramFromParsedConfigWithPool(
				singleThreaded, spec.programCwd, parsed, spec.sourceReferences, poolFactoryForConfig(parsed),
			)
			return
		}
		compilerPrograms[index], errs[index] = s.context.createProjectProgram(
			singleThreaded,
			spec.programCwd,
			spec.tsconfigPath,
		)
	}

	if !parallel {
		for index := range plan.specs {
			build(index)
			if errs[index] != nil {
				break
			}
		}
	} else {
		jobs := make(chan int, workerCount)
		var workers sync.WaitGroup
		workers.Add(workerCount)
		for range workerCount {
			go func() {
				defer workers.Done()
				for index := range jobs {
					build(index)
				}
			}()
		}
		for index := range plan.specs {
			jobs <- index
		}
		close(jobs)
		workers.Wait()
	}

	for index, err := range errs {
		if err != nil {
			return ProjectSet{}, fmt.Errorf(
				"create TypeScript Program from %q: %w",
				plan.specs[index].tsconfigPath,
				err,
			)
		}
	}
	if plan.terminalErr != nil {
		return ProjectSet{}, plan.terminalErr
	}

	orders := make([]configOrders, len(plan.specs))
	for index := range plan.specs {
		orders[index] = plan.specs[index].configOrders
	}
	if parsedConfigs != nil {
		specs := make([]projectSpec, len(plan.specs))
		copy(specs, plan.specs)
		for index, parsed := range parsedConfigs {
			if specs[index].parsed == nil {
				specs[index].parsed = parsed
			}
		}
		plan.specs = specs
	}
	fsCache, targetFS, fsCacheVersion := s.resolveProjectSetFSCache(compilerPrograms, genBefore, versionBefore, tracksWrites)
	set := ProjectSet{
		compilerPrograms: compilerPrograms,
		programs:         s.wrapCompilerProgramsWithSharedFSCache(compilerPrograms, genBefore, fsCache),
		configOrders:     orders,
		targetProjects:   plan.targetProjects,
		fsCache:          fsCache,
		fsCacheFS:        targetFS,
		fsCacheVersion:   fsCacheVersion,
	}
	return set, nil
}

// resolveProjectSetFSCache creates one generation-guarded SharedFSCache when
// all configured compilerPrograms were built on a single write-tracked,
// unchanged filesystem generation, allowing LoadCLI / LoadAPI to attach it
// directly during wrapping and share pure-FS CachedByFS tables with sibling
// unbound Programs on that generation.
func (s *Session) resolveProjectSetFSCache(
	compilerPrograms []*compiler.Program,
	genBefore *sourceGeneration,
	versionBefore batchResolverVersion,
	tracksWrites bool,
) (*lintprogram.SharedFSCache, vfs.FS, batchResolverVersion) {
	if len(compilerPrograms) == 0 || genBefore == nil || !tracksWrites || versionBefore.writeInFlight() {
		return nil, nil, batchResolverVersion{}
	}
	afterGen := s.refreshSnapshots()
	afterVersion := afterGen.resolverVersion()
	if afterGen != genBefore || afterVersion != versionBefore {
		return nil, nil, batchResolverVersion{}
	}
	targetFS := afterGen.compilerFS()
	if hostfs.IsNilFS(targetFS) || !hostfs.IsComparableFS(targetFS) {
		return nil, nil, batchResolverVersion{}
	}
	for _, cp := range compilerPrograms {
		if cp == nil {
			continue
		}
		host := cp.Host()
		if host == nil || !hostfs.SameComparableFS(host.FS(), targetFS) {
			return nil, nil, batchResolverVersion{}
		}
	}
	return lintprogram.NewSharedFSCache(), targetFS, versionBefore
}

// BuildProjects prepares explicit and discovered configs in one project plan,
// then applies the caller's existing construction scope. LoadCLI/LoadAPI bind
// targets to that plan once; discovery never creates a separate Program set.
func (s *Session) BuildProjects(request ProjectBuildRequest) (ProjectSet, error) {
	s.refreshSnapshots()
	if s != nil && s.context != nil {
		s.context.setWeakASTs(false)
	}
	fallback := s.takePlannedFallback(request)
	var plan projectPlan
	var err error
	if fallback != nil {
		if err := s.validate(); err != nil {
			return ProjectSet{}, err
		}
		plan = fallback.plan
	} else {
		plan, err = s.prepareProjectPlan(request)
		if err != nil {
			return ProjectSet{}, err
		}
	}
	canRecordReusable := fallback == nil && s != nil && s.reuseState != nil &&
		s.reuseState.projectPlan == nil && s.context != nil
	var set ProjectSet
	if request.Scope == AllDeclared {
		set, err = s.executeProjectPlanWithCache(&plan, request.SingleThreaded, request.usesRightSizedCheckerPools(), request.allowCheckerPoolShrink(), canRecordReusable)
		if err == nil && fallback != nil && fallback.allDeclaredDirectOwners != nil {
			set.targetBinding = &projectTargetBinding{
				targets: append([]target.File(nil), request.Targets.Files...),
				owners:  fallback.allDeclaredDirectOwners,
			}
		}
	} else {
		set, err = s.executeTargetProjectPlanWithFallback(plan, request, fallback)
	}
	if err != nil {
		return ProjectSet{}, err
	}
	// Discovery also has a reusable negative result when no service project
	// owns a target. The rejected configs are still inputs to that decision.
	if canRecordReusable && (request.Scope == AllDeclared || (len(plan.specs) == 0 && len(plan.targetProjects) != 0)) {
		s.storeReusableProjectPlan(request, plan, false, nil, nil, nil)
	}
	if request.Scope == AllDeclared {
		// Target-driven execution validates every selected direct root. The
		// complete type-check build also validates service selections, even
		// when type-check-only will never enter the lint binding phase.
		for _, file := range request.Targets.Files {
			if request.Policies[file].ServiceRootDirectory == "" {
				continue
			}
			indexes := set.targetProjects[file]
			if len(indexes) == 0 {
				continue
			}
			if err := validateProjectSource(set.compilerPrograms[indexes[0]], s.FS(), file); err != nil {
				return ProjectSet{}, err
			}
		}
	}
	if request.IncludeProgramRootIdentities {
		set.programRootIdentities, err = s.FreezeProgramRootIdentities(set.programs, request.Targets.Files, request.SingleThreaded)
		if err != nil {
			return ProjectSet{}, err
		}
	}
	set.lazyModuleResolution = request.LazyModuleResolution
	set.lazyModuleResolutionForTarget = request.LazyModuleResolutionForTarget
	set.skipSourceBinding = request.SkipSourceBinding
	return set, nil
}

func validateProjectSource(program *compiler.Program, fsys vfs.FS, file target.File) error {
	if projectfs.NewProgramSourceLookup(program, fsys).SourceFileForTarget(file.Path, file.CanonicalPath) == nil {
		return fmt.Errorf("project root %q from %q was absent from its TypeScript Program", file.Path, program.CommandLine().ConfigName())
	}
	return nil
}

// prepareProjectPlan resolves declarations and service metadata without loading
// source Programs. Both materialized and admitted CLI loads use this authority.
func (s *Session) prepareProjectPlan(request ProjectBuildRequest) (projectPlan, error) {
	if err := s.validate(); err != nil {
		return projectPlan{}, err
	}
	var deps *configDependencies
	if s.reuseASTsEnabled() {
		deps = &configDependencies{}
	}
	fsys := s.context.configFS(deps)
	plan := buildProjectPlan(request, fsys)
	plan.configDeps = deps
	if plan.terminalErr == nil {
		if err := s.discoverServiceProjects(&plan, fsys, request.Targets, request.Policies, request.SingleThreaded); err != nil {
			return projectPlan{}, err
		}
	}
	return plan, nil
}
