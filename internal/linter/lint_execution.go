package linter

import (
	"cmp"
	"errors"
	"runtime"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/web-infra-dev/rslint/internal/linter/sysmem"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
)

// lintExecution owns private, consumable task slots. The immutable plan and
// producer slices are borrowed only during preparation, never during execution.
// Closing a task drops our references without modifying its Program or ASTs.
type lintExecution struct {
	programs                []*programLintPlan
	typeCheckPrograms       []*program.Program
	autofixRecorder         *autofixObservationRecorder
	options                 programRunOptions
	completePrograms        bool
	typeCheck               bool
	projectTypeCheckSources bool
}

func prepareLintExecution(opts RunLinterOptions, mode ProgramExecution, projectTypeCheckSources bool) (*lintExecution, error) {
	return prepareLintExecutionWithAutofix(opts, mode, projectTypeCheckSources, nil, nil)
}

func prepareLintExecutionWithAutofix(
	opts RunLinterOptions,
	mode ProgramExecution,
	projectTypeCheckSources bool,
	autofixCache *autofixNativeCache,
	targetPath func(string) string,
) (*lintExecution, error) {
	if !opts.Consumer.Demand.IsValid() {
		return nil, errors.New("linter: invalid native edit demand")
	}
	if opts.LintPlan != nil && opts.TypeCheckOnlyPrograms != nil {
		return nil, errTypeCheckOnlyProgramsWithPlan
	}
	execution := &lintExecution{
		completePrograms:        mode == ProgramComplete,
		typeCheck:               opts.TypeCheck,
		projectTypeCheckSources: projectTypeCheckSources,
		options: programRunOptions{
			Cwd:                  opts.Cwd,
			CollectExecutedRules: true,
			SingleThreaded:       opts.SingleThreaded,
			Timing:               opts.Timing,
		},
	}
	if opts.LintPlan != nil {
		if err := validateProgramsInPlan(opts.LintPlan); err != nil {
			return nil, err
		}
		if autofixCache != nil && opts.Timing == nil && !execution.completePrograms {
			execution.autofixRecorder = autofixCache.beginObservation(
				opts.LintPlan,
				opts.Cwd,
				opts.TypeCheck,
				opts.Consumer.Demand,
				targetPath,
			)
		}
		recorder := execution.autofixRecorder
		execution.programs = make([]*programLintPlan, 0, len(opts.LintPlan.programs))
		for progIdx, plan := range opts.LintPlan.programs {
			var slot *autofixProgramSlot
			if recorder != nil && recorder.programs[progIdx].record != nil {
				slot = &recorder.programs[progIdx]
			}
			if opts.TypeCheck && !execution.completePrograms && plan.program.CanProvideProgramDiagnostics() {
				if slot != nil && slot.reuseProject {
					execution.typeCheckPrograms = append(execution.typeCheckPrograms, nil)
				} else {
					execution.typeCheckPrograms = append(execution.typeCheckPrograms, plan.program)
				}
				if recorder != nil {
					recorder.typeCheckProgramSlots = append(recorder.typeCheckProgramSlots, slot)
				}
			}
			// Zero-target Programs need a native task slot only in ProgramComplete
			// when that slot also owns their program diagnostics. Skipping them
			// otherwise lets phased type-check release zero-target Programs early.
			if len(plan.files) == 0 && execution.typeCheckWork(plan.program) == 0 {
				continue
			}
			// Only the task container is private. Its files and rules remain
			// immutable shared content, including when a caller reuses the plan.
			task := plan
			execution.programs = append(execution.programs, &task)
			if recorder != nil {
				recorder.programSlots = append(recorder.programSlots, slot)
			}
		}
	} else if opts.TypeCheck {
		if err := validatePrograms(opts.TypeCheckOnlyPrograms); err != nil {
			return nil, err
		}
		for _, sourceProgram := range opts.TypeCheckOnlyPrograms {
			if sourceProgram.CanProvideProgramDiagnostics() {
				execution.typeCheckPrograms = append(execution.typeCheckPrograms, sourceProgram)
			}
		}
	}
	return execution, nil
}

func validateProgramsInPlan(plan *LintPlan) error {
	for _, task := range plan.programs {
		if err := validateProgram(task.program); err != nil {
			return err
		}
	}
	return nil
}

func (e *lintExecution) close() {
	clear(e.programs)
	e.programs = nil
	clear(e.typeCheckPrograms)
	e.typeCheckPrograms = nil
	if e.autofixRecorder != nil {
		clear(e.autofixRecorder.programSlots)
		e.autofixRecorder.programSlots = nil
		e.autofixRecorder.typeCheckProgramSlots = nil
		e.autofixRecorder = nil
	}
}

func (e *lintExecution) typeCheckWork(source *program.Program) int {
	if e.completePrograms && e.typeCheck && source.CanProvideProgramDiagnostics() {
		return programCheckerHint(source)
	}
	return 0
}

func (e *lintExecution) run(consumer rule.DiagnosticConsumer) (*LintResult, [][]collectedTypeCheckDiagnostic) {
	defer e.close()
	defer e.options.reservation.releaseReservedElasticMem()
	result := &LintResult{ExecutedRules: make(map[string]struct{})}
	programResults := make([]programLintResult, len(e.programs))
	var typeResults [][]collectedTypeCheckDiagnostic
	// Phased execution collects program-wide TypeScript diagnostics before
	// native lint rules so shared checker caches observe source-order checks
	// first (matching --type-check-only / tsc). Type-check-only also uses this
	// path without imposing native scheduling on its independent work.
	programs := e.typeCheckPrograms
	recorder := e.autofixRecorder
	var typeCheckSlots []*autofixProgramSlot
	var programSlots []*autofixProgramSlot
	if recorder != nil {
		typeCheckSlots = recorder.typeCheckProgramSlots
		programSlots = recorder.programSlots
		recorder.typeCheckProgramSlots = nil
		recorder.programSlots = nil
	}
	e.typeCheckPrograms = nil
	if len(programs) > 0 {
		hasActiveTypeCheck := false
		for _, prog := range programs {
			if prog != nil {
				hasActiveTypeCheck = true
				break
			}
		}
		if hasActiveTypeCheck {
			typeResults = runTypeCheckAcrossPrograms(typeCheckRequest{
				Programs:       programs,
				SingleThreaded: e.options.SingleThreaded,
				ProjectSources: e.projectTypeCheckSources,
			})
		} else {
			clear(programs)
			typeResults = make([][]collectedTypeCheckDiagnostic, len(programs))
		}

	}
	if len(e.programs) > 0 {
		if e.completePrograms && e.typeCheck {
			typeResults = make([][]collectedTypeCheckDiagnostic, len(e.programs))
		}
		runProgram := func(index int, reservation *programReservation, elasticMode bool, perExtraCheckerWeight int) {
			task := e.programs[index]
			e.programs[index] = nil
			var slot *autofixProgramSlot
			if index < len(programSlots) {
				slot = programSlots[index]
				programSlots[index] = nil
			}
			defer func() { *task = programLintPlan{} }()
			defer reservation.releaseReservedElasticMem()
			if slot != nil && slot.reuseProject {
				reservation.ready(0)
				for fileIdx := range task.files {
					currFile := task.files[fileIdx].file
					for _, cached := range slot.record.files[fileIdx].diagnostics {
						consumer.Report(cached.materialize(currFile))
					}
				}
				programResults[index] = programLintResult{
					lintedFileCount: int32(len(task.files)),
					executedRules:   cloneExecutedRuleSet(slot.record.executedRules),
				}
				return
			}
			// Collect program diagnostics before native lint rules acquire
			// checkers so rule-driven out-of-order type queries cannot shift or
			// suppress TypeScript diagnostics on the shared checker.
			if preceding := e.typeCheckWork(task.program); preceding > 0 {
				reservation.ensureAtLeast(preceding)
				typeResults[index] = runTypeCheckForProgram(task.program, e.projectTypeCheckSources)
			}
			options := e.options
			options.reservation = reservation
			if e.options.reservation == nil {
				options.elasticEnabled = elasticMode
				options.perExtraCheckerWeight = perExtraCheckerWeight
			}
			programResults[index] = runLintRulesInProgramWithAutofix(task, options, consumer, slot)
			if slot != nil {
				slot.finishProgram(task.program, programResults[index].executedRules)
			}
		}
		if len(e.programs) == 1 && e.options.reservation != nil {
			// Loading already acquired this reservation. Transfer its progress
			// notifications to the native shards instead of admitting twice.
			runProgram(0, e.options.reservation, e.options.elasticEnabled, e.options.perExtraCheckerWeight)
		} else {
			budget := max(1, runtime.GOMAXPROCS(0))
			var memBudget, maxPrograms, soloExtraMemBudget int
			var memLimit sysmem.MemoryLimit
			var estimates, weights, elasticReserves, elasticExtraWeights, maxCheckers []int
			var elasticPrograms []bool
			var initialWorks []int64
			needsAdmission := false
			hasElasticProgram := false
			if !e.options.SingleThreaded && len(e.programs) > 1 {
				memBudget, maxPrograms, soloExtraMemBudget, memLimit = effectiveElasticSchedulingLimits(budget)
				estimates = make([]int, len(e.programs))
				weights = make([]int, len(e.programs))
				elasticReserves = make([]int, len(e.programs))
				elasticExtraWeights = make([]int, len(e.programs))
				elasticPrograms = make([]bool, len(e.programs))
				maxCheckers = make([]int, len(e.programs))
				initialWorks = make([]int64, len(e.programs))
				expectedCap := max(1, budget/max(1, maxPrograms))
				totalShards, totalWeight := 0, 0
				for index, task := range e.programs {
					if index < len(programSlots) && programSlots[index] != nil && programSlots[index].reuseProject {
						continue
					}
					preceding := e.typeCheckWork(task.program)
					elastic := e.options.reservation == nil &&
						preceding == 0 &&
						isElasticProgram(task.program, e.options.SingleThreaded, e.typeCheck)
					initialWorks[index] = max(int64(1), int64(max(len(task.files), 1))*elasticEstimatedWorkUsPerFile)
					if elastic {
						hasElasticProgram = true
						elasticPrograms[index] = true
						weightFiles := loadedProgramWeightFiles(task.program)
						hintCheckers := programCheckerHint(task.program)
						expectedCheckers := min(hintCheckers, expectedCap)
						extraWeight := extraCheckerMemoryWeight(max(weightFiles, len(task.files)))
						reserve := max(0, expectedCheckers-1) * extraWeight
						if soloExtraMemBudget > 0 {
							reserve = min(reserve, soloExtraMemBudget)
						}
						estimates[index] = estimateElasticProgramLintShards(task, budget)
						maxCheckers[index] = max(estimates[index], hintCheckers)
						weights[index] = estimateProgramMemoryWeight(true, weightFiles, len(task.files), 1) + reserve
						elasticReserves[index] = reserve
						elasticExtraWeights[index] = extraWeight
					} else {
						estimates[index] = max(estimateProgramLintShards(task, budget), preceding)
						maxCheckers[index] = estimates[index]
						weights[index] = e.estimateProgramMemoryWeight(task)
					}
					totalShards += estimates[index]
					totalWeight += weights[index]
				}
				needsAdmission = len(e.programs) > maxPrograms ||
					totalShards > budget ||
					totalWeight > memBudget ||
					hasElasticProgram
			}
			if !e.options.SingleThreaded && needsAdmission {
				admission := newProgramAdmission(budget, maxPrograms, memBudget)
				admission.soloExtraMemBudget = soloExtraMemBudget
				admission.heap.limit = memLimit
				admission.runWithTaskPlanAndWork(estimates, weights, nil, maxCheckers, initialWorks, func(index int, reservation *programReservation) {
					if elasticReserves[index] > 0 {
						reservation.splitReservedElasticMem(elasticReserves[index])
					}
					runProgram(index, reservation, elasticPrograms[index], elasticExtraWeights[index])
				})
			} else {
				work := newLintWorkGroup(e.options.SingleThreaded)
				for index := range e.programs {
					elasticMode := isElasticProgram(e.programs[index].program, e.options.SingleThreaded, e.typeCheck)
					work.Queue(func() { runProgram(index, nil, elasticMode, 0) })
				}
				work.RunAndWait()
			}
		}
		e.programs = nil
	} else if e.options.reservation != nil {
		// No native programs to run (e.g. plugin-only load with nil RulesForFile):
		// release phantom wanted-shard demand immediately before any plugin IPC.
		e.options.reservation.ready(0)
	}
	// Delay detaching type diagnostics until native work has established
	// whether each project can actually be replayed.
	if recorder != nil && len(typeCheckSlots) == len(typeResults) {
		for tcIdx, slot := range typeCheckSlots {
			if slot == nil || slot.record == nil {
				continue
			}
			if slot.reuseProject {
				typeResults[tcIdx] = cloneTypeCheckDiagnostics(slot.record.typeDiagnostics)
			} else {
				slot.record.typeDiagnostics = detachTypeCheckDiagnostics(typeResults[tcIdx])
			}
		}
	}
	for _, programResult := range programResults {
		result.LintedFileCount += programResult.lintedFileCount
		for name := range programResult.executedRules {
			result.ExecutedRules[name] = struct{}{}
		}
	}
	// The caller publishes type diagnostics after every native report and
	// chooses dedupe survivors in this original Program order.
	return result, typeResults
}

func isElasticProgram(source *program.Program, singleThreaded bool, typeCheck bool) bool {
	if singleThreaded || typeCheck || source == nil {
		return false
	}
	return source.CanRunElasticNativeLint()
}

func estimateElasticProgramLintShards(plan *programLintPlan, maxWorkers int) int {
	capable, plain := 0, 0
	for _, file := range plan.files {
		if file.rules == nil || len(file.rules.native) == 0 {
			continue
		}
		if file.hasTypeChecker {
			capable++
		} else {
			plain++
		}
	}
	if capable == 0 {
		return max(1, checkerFreeLintWorkerCount(plain, maxWorkers))
	}
	return 1
}

// estimateProgramLintShards reads only the frozen native file projection. It
// must not acquire a checker: admission precedes binding/checker creation.
// The executor corrects this hint after discovering the actual associations.
func estimateProgramLintShards(plan *programLintPlan, maxWorkers int) int {
	capable, plain := 0, 0
	for _, file := range plan.files {
		if file.rules == nil || len(file.rules.native) == 0 {
			continue
		}
		if file.hasTypeChecker {
			capable++
		} else {
			plain++
		}
	}
	if capable == 0 {
		return max(1, checkerFreeLintWorkerCount(plain, maxWorkers))
	}
	shards := min(capable, programCheckerHint(plan.program))
	if plain > 0 {
		shards++
	}
	return shards
}

// programCheckerHint reads immutable options without creating or locking a
// checker. The pool's default shape is a scheduling hint, not a contract.
func programCheckerHint(source *program.Program) int {
	if source.HasReclaimableCheckerPool() {
		if hint := source.ConfiguredCheckerCount(); hint > 0 {
			return hint
		}
	}
	checkers := 4
	if configured := source.Options().Checkers; configured != nil {
		checkers = max(1, *configured)
	}
	return checkers
}

const (
	// maxAdmittedPrograms is the baseline concurrent Program cap up to 19 cores
	// (4 x 4 = 16 checkers); maxAdmittedProgramsCeiling bounds smooth scaling on
	// 20-64+ core high-RAM servers without unbounded resident AST/checker heaps.
	maxAdmittedPrograms        = 4
	maxAdmittedProgramsCeiling = 16

	// maxConcurrentProgramBuilds bounds simultaneous pending Acquire() calls on
	// thin-root units (GenerationLoad.ThinRoot) so post-Acquire weight
	// reconciliation observes real transitive module graphs before later thin-root
	// units are admitted, without throttling normal root-enumerated subprojects.
	maxConcurrentProgramBuilds = 3
	maxBackfillSkips           = 4

	// maxDetachedPluginUnits bounds how many post-native downgraded units
	// (syntax-only AST frames or single-anchor typed-plugin tails) may stay queued
	// behind slower JS plugin IPC on top of maxPrograms, keeping Node's 6-worker
	// / 7-window dispatch pipeline saturated while memory stays within memBudget.
	maxDetachedPluginUnits = 3

	// defaultProgramMemoryBudget bounds the sum of resident Program memory
	// weights (expressed in file-equivalent units) so small subprojects run
	// 4-way natively (plus up to 3 post-native plugin tails within budget),
	// ~800-file apps pair with lightweight packages, and >=1,300-file projects
	// run solo at the front of the LPT schedule.
	defaultProgramMemoryBudget = 1650

	// Weight model constants in file-equivalent units (~1 MiB per unit on
	// typical TypeScript graphs):
	typedProgramBaseWeight        = 150 // bundled lib.d.ts, @types/*, and first checker
	maxExtraCheckerWeight         = 80  // per additional checker in a medium/large Program (<= 8k files)
	minExtraCheckerWeight         = 35  // per additional checker in a small Program
	largeExtraCheckerSlopeStart   = 8_000
	largeExtraCheckerSlopeDiv     = 100
	hugeExtraCheckerWeight        = 240  // smooth upper bound per additional checker on >=24k-file graphs
	untypedProgramMinWeight       = 60   // minimum floor for checker-free AST batches
	elasticEstimatedWorkUsPerFile = 5000 // ~5ms/file prior matching OnWorkProgress microsecond units
)

func extraCheckerMemoryWeight(files int) int {
	if files > largeExtraCheckerSlopeStart {
		return min(hugeExtraCheckerWeight, maxExtraCheckerWeight+(files-largeExtraCheckerSlopeStart)/largeExtraCheckerSlopeDiv)
	}
	return min(maxExtraCheckerWeight, max(minExtraCheckerWeight, files/2))
}

// estimateProgramMemoryWeight estimates a Program's relative resident heap cost
// from its root/target counts and active checker pool. Extra checker caches
// scale with project size so micro-packages are not penalized with large-project
// checker relation-table overhead.
func estimateProgramMemoryWeight(typed bool, rootFileCount, targetCount, checkerCount int) int {
	files := max(rootFileCount, targetCount)
	if !typed {
		return max(untypedProgramMinWeight, (files+1)/2)
	}
	extraCheckers := max(0, checkerCount-1)
	return typedProgramBaseWeight + files + extraCheckers*extraCheckerMemoryWeight(files)
}

// loadedProgramWeightFiles counts non-default-library SourceFiles in an already
// constructed Program so transitive imports and external @types/* packages are
// priced accurately without double-counting bundled lib.*.d.ts on top of
// typedProgramBaseWeight.
func loadedProgramWeightFiles(prog *program.Program) int {
	return prog.NonDefaultLibrarySourceFileCount()
}

func (e *lintExecution) estimateProgramMemoryWeight(plan *programLintPlan) int {
	typed := plan.program.CanProvideProgramDiagnostics()
	checkers := 0
	if typed {
		checkers = programCheckerHint(plan.program)
	}
	return estimateProgramMemoryWeight(typed, loadedProgramWeightFiles(plan.program), len(plan.files), checkers)
}

type scheduledProgramTask struct {
	index       int
	estimate    int
	maxCheckers int
	weight      int
	initialWork int64
	thinRoot    bool
	skipped     int
}

// heapController provides closed-loop runtime heap feedback using lock-free
// runtime/metrics samples cached for heapSampleInterval, with separate soft
// stop-scale-up, high GC-gated yield, and emergency yield watermarks to avoid
// sawtooth jitter or thundering-herd scale-downs. All methods require the
// caller's mutex to be held.
type heapController struct {
	limit              sysmem.MemoryLimit
	snap               runtimeHeapSnapshot
	sampledAt          time.Time
	hasSample          bool
	lastYieldGC        uint64
	hasYielded         bool
	lastEmergencyYield time.Time
}

func (h *heapController) sampleLocked() runtimeHeapSnapshot {
	now := heapClockNow()
	if h.hasSample && heapSampleInterval > 0 && now.Sub(h.sampledAt) < heapSampleInterval {
		return h.snap
	}
	h.snap = readRuntimeHeap()
	h.sampledAt = now
	h.hasSample = true
	return h.snap
}

func (h *heapController) blocksScaleUpLocked(burst bool) bool {
	snap := h.sampleLocked()
	th := computeHeapPressureThresholds(h.limit, snap.goMemLimit)
	if th.softStopBytes == 0 {
		return false
	}
	limitBytes := th.softStopBytes
	if burst {
		limitBytes = th.burstSoftStopBytes
	}
	return max(snap.liveBytes, snap.inUseBytes) >= limitBytes
}

// blocksProgramAdmissionLocked gates admitting an additional concurrent Program
// when retained live heap has reached the soft-stop watermark (70% GOMEMLIMIT /
// 55% host RAM) or active allocated footprint has reached the emergency-yield
// watermark (92% / 80%), avoiding sawtooth stalls on transient pre-GC garbage.
// Callers always admit when activeUnits == 0 so forward progress is guaranteed
// even before a GC cycle completes.
func (h *heapController) blocksProgramAdmissionLocked() bool {
	snap := h.sampleLocked()
	th := computeHeapPressureThresholds(h.limit, snap.goMemLimit)
	if th.softStopBytes == 0 {
		return false
	}
	if snap.liveBytes >= th.softStopBytes {
		return true
	}
	return th.emergencyYieldBytes > 0 && snap.inUseBytes >= th.emergencyYieldBytes
}

func (h *heapController) requestsYieldLocked(burst bool) (yield bool, emergency bool, snap runtimeHeapSnapshot) {
	snap = h.sampleLocked()
	th := computeHeapPressureThresholds(h.limit, snap.goMemLimit)
	yieldBytes := th.highYieldBytes
	if burst {
		// Burst helpers stop scaling up at burstSoftStopBytes (56%/44%) and
		// yield on sawtooth-free live heap at softStopBytes (70%/55%), keeping
		// an 11-14% hysteresis band and GC-cycle anti-stampede gating.
		yieldBytes = th.softStopBytes
	}
	if yieldBytes == 0 {
		return false, false, snap
	}
	now := heapClockNow()
	if th.emergencyYieldBytes > 0 && snap.inUseBytes >= th.emergencyYieldBytes {
		if h.lastEmergencyYield.IsZero() || now.Sub(h.lastEmergencyYield) >= emergencyYieldCooldown || (!h.hasYielded || snap.gcCycles > h.lastYieldGC) {
			return true, true, snap
		}
		return false, false, snap
	}
	if snap.liveBytes >= yieldBytes && (!h.hasYielded || snap.gcCycles > h.lastYieldGC) {
		return true, false, snap
	}
	return false, false, snap
}

func (h *heapController) commitYieldLocked(snap runtimeHeapSnapshot, emergency bool) {
	h.hasYielded = true
	h.lastYieldGC = snap.gcCycles
	if emergency {
		h.lastEmergencyYield = heapClockNow()
	}
}

// programAdmission reserves unfinished shards and resident memory weight before
// a Program can construct or create checkers. One dispatcher schedules pending
// units in LPT (heaviest-first) order with bounded non-blocking backfill;
// workers only notify it, so Program goroutines stay bounded without waiter queues.
type liveASTRefs struct {
	program  int32
	retained int32
}

type programAdmission struct {
	mu                 sync.Mutex
	changed            chan struct{}
	limit              int
	maxPrograms        int
	maxBuilding        int
	memBudget          int
	soloExtraMemBudget int
	shards             int
	programs           int
	building           int
	activeUnits        int
	privateMemUsed     int
	programASTCount    int
	retainedASTCount   int
	liveASTs           map[*ast.SourceFile]liveASTRefs
	activePrograms     []*programReservation
	pending            []scheduledProgramTask
	lastMemYieldAt     time.Time
	heap               heapController
}

type programReservation struct {
	admission             *programAdmission
	remaining             int                          // protected by admission.mu
	retained              int                          // minimum capacity until close, protected by admission.mu
	elasticShards         int                          // active on-demand elastic helper shards, protected by admission.mu
	maxWantedShards       int                          // upper bound on shards this Program can use, protected by admission.mu
	remainingWork         int64                        // live remaining syntax work for weighted fair share, protected by admission.mu
	memWeight             int                          // private Program or base plugin weight, protected by admission.mu
	staticExtraCheckerMem int                          // static extra-checker weight included in memWeight, protected by admission.mu
	reservedElasticMem    int                          // pre-reserved headroom for initial elastic ramp-up, protected by admission.mu
	elasticMem            int                          // active on-demand elastic helper memory weight, protected by admission.mu
	syntaxWeight          int                          // independent detached syntax-session AST weight, protected by admission.mu
	pluginBaseWeight      int                          // active post-native syntax-plugin floor, protected by admission.mu
	syntaxParsedASTs      int                          // detached ASTs parsed in syntaxSessionData, protected by admission.mu
	programASTs           []*ast.SourceFile            // live first-party ASTs while Program is held, protected by admission.mu
	pluginASTs            map[*ast.SourceFile]struct{} // pending plugin input ASTs, protected by admission.mu
	retainedASTs          []*ast.SourceFile            // post-native response ASTs retained until close, protected by admission.mu
	pluginASTsPooled      bool                         // whether pluginASTs are registered in liveASTs, protected by admission.mu
	syntaxSessionClosed   bool                         // protected by admission.mu
	holdsProgram          bool                         // protected by admission.mu
	building              bool                         // protected by admission.mu
	closed                bool                         // protected by admission.mu
}

func (r *programReservation) totalShardsLocked() int {
	return r.remaining + r.elasticShards
}

func (a *programAdmission) removeActiveProgramLocked(target *programReservation) {
	for i, candidate := range a.activePrograms {
		if candidate == target {
			last := len(a.activePrograms) - 1
			a.activePrograms[i] = a.activePrograms[last]
			a.activePrograms[last] = nil
			a.activePrograms = a.activePrograms[:last]
			return
		}
	}
}

func (a *programAdmission) memUsedLocked() int {
	return a.privateMemUsed + (7*a.programASTCount)/8 + (a.retainedASTCount+1)/2
}

func (a *programAdmission) addProgramASTLocked(sf *ast.SourceFile) {
	if a.liveASTs == nil {
		a.liveASTs = make(map[*ast.SourceFile]liveASTRefs)
	}
	refs := a.liveASTs[sf]
	if refs.program == 0 {
		if refs.retained > 0 {
			a.retainedASTCount--
		}
		a.programASTCount++
	}
	refs.program++
	a.liveASTs[sf] = refs
}

func (a *programAdmission) removeProgramASTLocked(sf *ast.SourceFile) {
	refs, ok := a.liveASTs[sf]
	if !ok || refs.program <= 0 {
		return
	}
	refs.program--
	if refs.program == 0 {
		a.programASTCount--
		if refs.retained > 0 {
			a.retainedASTCount++
			a.liveASTs[sf] = refs
			return
		}
		delete(a.liveASTs, sf)
		return
	}
	a.liveASTs[sf] = refs
}

func (a *programAdmission) addRetainedASTLocked(sf *ast.SourceFile) {
	if sf == nil {
		return
	}
	if a.liveASTs == nil {
		a.liveASTs = make(map[*ast.SourceFile]liveASTRefs)
	}
	refs := a.liveASTs[sf]
	if refs.program == 0 && refs.retained == 0 {
		a.retainedASTCount++
	}
	refs.retained++
	a.liveASTs[sf] = refs
}

func (a *programAdmission) removeRetainedASTLocked(sf *ast.SourceFile) {
	if sf == nil {
		return
	}
	refs, ok := a.liveASTs[sf]
	if !ok || refs.retained <= 0 {
		return
	}
	refs.retained--
	if refs.retained == 0 && refs.program == 0 {
		a.retainedASTCount--
		delete(a.liveASTs, sf)
		return
	}
	a.liveASTs[sf] = refs
}

func newProgramAdmission(limit int, maxPrograms int, memBudget int) *programAdmission {
	return &programAdmission{
		limit:       max(1, limit),
		maxPrograms: max(1, maxPrograms),
		memBudget:   memBudget,
		changed:     make(chan struct{}, 1),
	}
}

func newProgramAdmissionWithBuildCap(limit int, maxPrograms int, maxBuilding int, memBudget int) *programAdmission {
	admission := newProgramAdmission(limit, maxPrograms, memBudget)
	if maxBuilding > 0 {
		admission.maxBuilding = maxBuilding
	}
	return admission
}

func runWithWeightedProgramAdmission(
	estimates []int,
	weights []int,
	limit int,
	maxPrograms int,
	memBudget int,
	run func(int, *programReservation),
) {
	if len(estimates) == 0 {
		return
	}
	newProgramAdmission(limit, maxPrograms, memBudget).run(estimates, weights, run)
}

func (a *programAdmission) run(
	estimates []int,
	weights []int,
	run func(int, *programReservation),
) {
	a.runWithThinRoots(estimates, weights, nil, run)
}

func (a *programAdmission) runWithThinRoots(
	estimates []int,
	weights []int,
	thinRoots []bool,
	run func(int, *programReservation),
) {
	a.runWithTaskPlan(estimates, weights, thinRoots, nil, run)
}

func (a *programAdmission) runWithTaskPlan(
	estimates []int,
	weights []int,
	thinRoots []bool,
	maxCheckers []int,
	run func(int, *programReservation),
) {
	a.runWithTaskPlanAndWork(estimates, weights, thinRoots, maxCheckers, nil, run)
}

func (a *programAdmission) runWithTaskPlanAndWork(
	estimates []int,
	weights []int,
	thinRoots []bool,
	maxCheckers []int,
	initialWorks []int64,
	run func(int, *programReservation),
) {
	if len(estimates) == 0 {
		return
	}
	pending := make([]scheduledProgramTask, len(estimates))
	for index, estimate := range estimates {
		weight := 0
		if index < len(weights) {
			weight = max(0, weights[index])
		}
		thinRoot := index < len(thinRoots) && thinRoots[index]
		est := max(0, estimate)
		wanted := est
		if index < len(maxCheckers) && maxCheckers[index] > wanted {
			wanted = maxCheckers[index]
		}
		var work int64
		if index < len(initialWorks) && initialWorks[index] > 0 {
			work = initialWorks[index]
		}
		pending[index] = scheduledProgramTask{
			index:       index,
			estimate:    est,
			maxCheckers: wanted,
			weight:      weight,
			initialWork: work,
			thinRoot:    thinRoot,
		}
	}
	// Schedule heaviest units first (LPT) whenever memory budgeting is active
	// so multi-thousand-file projects start immediately instead of straggling
	// at the tail; equal weights preserve declaration order, and queue[1:] is
	// guaranteed non-increasing in weight for O(log N) backfill search.
	if len(weights) > 0 && a.memBudget > 0 {
		slices.SortStableFunc(pending, func(left, right scheduledProgramTask) int {
			return cmp.Compare(right.weight, left.weight)
		})
	}
	a.mu.Lock()
	a.pending = pending
	a.mu.Unlock()

	var workers sync.WaitGroup
	var panics workerPanic
	for !panics.aborted.Load() {
		index, reservation, ok := a.acquireNext()
		if !ok {
			break
		}
		if panics.aborted.Load() {
			reservation.close()
			break
		}
		workers.Add(1)
		go func() {
			defer workers.Done()
			defer reservation.close()
			panics.run(func() { run(index, reservation) })
		}()
	}
	a.mu.Lock()
	a.pending = nil
	a.mu.Unlock()
	workers.Wait()
	panics.rethrow()
}

func (a *programAdmission) canFitLocked(weight int, thinRoot bool, heapBlocked bool) bool {
	if a.activeUnits == 0 {
		return true
	}
	if heapBlocked {
		return false
	}
	needsBuildSlot := a.maxBuilding > 0 && thinRoot
	return a.shards < a.limit &&
		a.programs < a.maxPrograms &&
		(!needsBuildSlot || a.building < a.maxBuilding) &&
		a.activeUnits < a.maxPrograms+maxDetachedPluginUnits &&
		(a.memBudget <= 0 || a.memUsedLocked()+weight <= a.memBudget)
}

func (a *programAdmission) reserveLocked(estimate int, weight int, thinRoot bool) *programReservation {
	return a.reserveTaskLocked(estimate, estimate, weight, thinRoot)
}

func (a *programAdmission) reserveTaskLocked(estimate int, maxCheckers int, weight int, thinRoot bool) *programReservation {
	return a.reserveTaskWithWorkLocked(estimate, maxCheckers, weight, 0, thinRoot)
}

func (a *programAdmission) reserveTaskWithWorkLocked(estimate int, maxCheckers int, weight int, initialWork int64, thinRoot bool) *programReservation {
	// Always admit at least one unit when completely empty, including one
	// larger than the shard or memory budget, guaranteeing forward progress.
	tracksBuild := a.maxBuilding > 0 && thinRoot
	a.shards += estimate
	a.programs++
	if tracksBuild {
		a.building++
	}
	a.activeUnits++
	a.privateMemUsed += weight
	work := initialWork
	if work <= 0 {
		work = 1
	}
	res := &programReservation{
		admission:       a,
		remaining:       estimate,
		maxWantedShards: max(estimate, maxCheckers),
		remainingWork:   work,
		memWeight:       weight,
		holdsProgram:    true,
		building:        tracksBuild,
	}
	a.activePrograms = append(a.activePrograms, res)
	return res
}

func (a *programAdmission) selectNextLocked(pending *[]scheduledProgramTask) (int, *programReservation, bool) {
	return a.selectNextWithHeapLocked(pending, a.activeUnits > 0 && a.heap.blocksProgramAdmissionLocked())
}

func (a *programAdmission) selectNextWithHeapLocked(pending *[]scheduledProgramTask, heapBlocked bool) (int, *programReservation, bool) {
	queue := *pending
	head := queue[0]
	if a.canFitLocked(head.weight, head.thinRoot, heapBlocked) {
		*pending = queue[1:]
		return head.index, a.reserveTaskWithWorkLocked(head.estimate, head.maxCheckers, head.weight, head.initialWork, head.thinRoot), true
	}
	// Non-blocking backfill: search for a lighter unit only when shard and
	// Program slots are open and head is waiting for memory headroom (or when no
	// active Program remains while an earlier oversized unit finishes its
	// detached plugin tail) within head's bounded skip limit.
	headOversized := a.memBudget > 0 && head.weight > a.memBudget
	if !heapBlocked &&
		(!headOversized || a.programs == 0) &&
		head.skipped < min(a.maxPrograms, maxBackfillSkips) &&
		a.shards < a.limit &&
		a.programs < a.maxPrograms &&
		a.activeUnits < a.maxPrograms+maxDetachedPluginUnits &&
		a.memBudget > 0 {
		remainingBudget := a.memBudget - a.memUsedLocked()
		j := 1 + sort.Search(len(queue)-1, func(k int) bool {
			return queue[1+k].weight <= remainingBudget
		})
		for ; j < len(queue); j++ {
			if a.canFitLocked(queue[j].weight, queue[j].thinRoot, false) {
				chosen := queue[j]
				queue[0].skipped++
				*pending = slices.Delete(queue, j, j+1)
				return chosen.index, a.reserveTaskWithWorkLocked(chosen.estimate, chosen.maxCheckers, chosen.weight, chosen.initialWork, chosen.thinRoot), true
			}
		}
	}
	return 0, nil, false
}

func (a *programAdmission) acquireNext() (int, *programReservation, bool) {
	for {
		a.mu.Lock()
		if len(a.pending) == 0 {
			a.mu.Unlock()
			return 0, nil, false
		}
		// Sample heap admission gate once per lock acquisition so head check,
		// backfill, and waitForHeap observe one consistent decision without
		// drift across heapSampleInterval boundaries.
		heapBlocked := a.activeUnits > 0 && a.heap.blocksProgramAdmissionLocked()
		index, res, ok := a.selectNextWithHeapLocked(&a.pending, heapBlocked)
		waitForHeap := !ok && heapBlocked &&
			a.shards < a.limit &&
			a.programs < a.maxPrograms &&
			a.activeUnits < a.maxPrograms+maxDetachedPluginUnits
		a.mu.Unlock()
		if ok {
			return index, res, true
		}
		if waitForHeap {
			timer := time.NewTimer(heapAdmissionPollInterval)
			select {
			case <-a.changed:
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
			case <-timer.C:
			}
			continue
		}
		<-a.changed
	}
}

// pendingShardReserveLocked counts how many currently queued units could be
// admitted immediately (bounded by remaining maxPrograms slots and memory/build
// limits), so elastic helper expansion leaves enough CPU shards open for
// pending Program builds instead of stalling the admission pipeline.
func (a *programAdmission) pendingShardReserveLocked() int {
	if len(a.pending) == 0 ||
		a.programs >= a.maxPrograms ||
		a.activeUnits >= a.maxPrograms+maxDetachedPluginUnits ||
		(a.activeUnits > 0 && a.heap.blocksProgramAdmissionLocked()) {
		return 0
	}
	maxMore := min(
		len(a.pending),
		a.maxPrograms-a.programs,
		a.maxPrograms+maxDetachedPluginUnits-a.activeUnits,
	)
	if maxMore <= 0 {
		return 0
	}
	memUsed := a.memUsedLocked()
	building := a.building
	fits := func(task scheduledProgramTask) bool {
		if a.maxBuilding > 0 && task.thinRoot && building >= a.maxBuilding {
			return false
		}
		if a.memBudget > 0 && memUsed+task.weight > a.memBudget {
			return false
		}
		return true
	}
	head := a.pending[0]
	if fits(head) {
		reserved := 1
		memUsed += head.weight
		if a.maxBuilding > 0 && head.thinRoot {
			building++
		}
		for i := 1; i < len(a.pending) && reserved < maxMore; i++ {
			next := a.pending[i]
			if !fits(next) {
				break
			}
			reserved++
			memUsed += next.weight
			if a.maxBuilding > 0 && next.thinRoot {
				building++
			}
		}
		return reserved
	}
	headOversized := a.memBudget > 0 && head.weight > a.memBudget
	if (!headOversized || a.programs == 0) &&
		head.skipped < min(a.maxPrograms, maxBackfillSkips) &&
		a.memBudget > 0 {
		remainingBudget := a.memBudget - memUsed
		j := 1 + sort.Search(len(a.pending)-1, func(k int) bool {
			return a.pending[1+k].weight <= remainingBudget
		})
		for ; j < len(a.pending); j++ {
			if fits(a.pending[j]) {
				return 1
			}
		}
	}
	return 0
}

// splitReservedElasticMem reclassifies up to reserved units of r.memWeight
// into r.reservedElasticMem without changing admission's total private memory,
// so initial elastic ramp-up consumes the pre-reserved headroom before
// releasing any unused portion.
func (r *programReservation) splitReservedElasticMem(reserved int) {
	if r == nil || reserved <= 0 {
		return
	}
	a := r.admission
	a.mu.Lock()
	defer a.mu.Unlock()
	if r.closed || !r.holdsProgram {
		return
	}
	move := min(r.memWeight, reserved)
	r.memWeight -= move
	r.reservedElasticMem += move
}

// releaseReservedElasticMem refunds any pre-reserved elastic checker headroom
// that was not claimed during initial ramp-up and wakes waiting units.
func (r *programReservation) releaseReservedElasticMem() {
	if r == nil {
		return
	}
	a := r.admission
	a.mu.Lock()
	defer a.mu.Unlock()
	if r.closed || r.reservedElasticMem == 0 {
		return
	}
	a.privateMemUsed -= r.reservedElasticMem
	r.reservedElasticMem = 0
	a.notify()
}

// commitStaticFallbackCheckers reconciles memory accounting when an elastic
// reservation skips elastic execution or falls back to static multi-checker
// sharding. It charges neededExtraWeight into r.memWeight and
// r.staticExtraCheckerMem (absorbing r.reservedElasticMem first and adding any
// deficit so active static checkers are never unbudgeted) and refunds only
// surplus reservedElasticMem above neededExtraWeight.
func (r *programReservation) commitStaticFallbackCheckers(neededExtraWeight int) {
	if r == nil {
		return
	}
	neededExtraWeight = max(0, neededExtraWeight)
	a := r.admission
	a.mu.Lock()
	defer a.mu.Unlock()
	if r.closed || !r.holdsProgram {
		return
	}
	prevTotal := a.memUsedLocked()
	delta := neededExtraWeight - r.reservedElasticMem
	a.privateMemUsed += delta
	r.memWeight += neededExtraWeight
	r.staticExtraCheckerMem += neededExtraWeight
	r.reservedElasticMem = 0
	if a.memUsedLocked() < prevTotal {
		a.notify()
	}
}

type fairShareSnapshot struct {
	otherReserve   int
	targetShare    int
	starvedSibling bool
	maxSibWork     int64
	maxSibShards   int
}

const maxNormalizedFairShareWork = int64(1) << 40

func normalizedFairShareWork(w int64) int64 {
	return max(int64(1), min(w, maxNormalizedFairShareWork))
}

// fairShareReserveLocked distributes available CPU shards (excluding pending
// admission reserves, detached plugin tails, and draining Programs) across
// active Programs with demand using exact highest-averages minimax allocation:
// every active Program receives a starvation-free 1-shard floor when avail >= n
// (or top-avail by remainingWork when avail < n), and each spare shard goes to
// the uncapped Program maximizing remainingWork / shares[i], provably
// minimizing max_i (remainingWork_i / shares_i) without heap allocation.
func (a *programAdmission) fairShareReserveLocked(target *programReservation, pendingReserve int) fairShareSnapshot {
	var stackProgs [maxAdmittedProgramsCeiling]*programReservation
	var stackShares [maxAdmittedProgramsCeiling]int
	active := stackProgs[:0]
	activeShards := 0
	for _, p := range a.activePrograms {
		if p.closed || !p.holdsProgram || p.maxWantedShards <= 0 {
			continue
		}
		active = append(active, p)
		activeShards += p.totalShardsLocked()
	}
	unsharedShards := max(0, a.shards-activeShards)
	avail := max(1, a.limit-pendingReserve-unsharedShards)
	n := len(active)
	if n == 0 {
		return fairShareSnapshot{targetShare: avail}
	}
	if n == 1 {
		if active[0] == target {
			return fairShareSnapshot{targetShare: min(avail, active[0].maxWantedShards)}
		}
		want := min(avail, active[0].maxWantedShards)
		cur := active[0].totalShardsLocked()
		snap := fairShareSnapshot{}
		if cur < want {
			snap.otherReserve = want - cur
			snap.starvedSibling = cur <= 1
			snap.maxSibWork = normalizedFairShareWork(active[0].remainingWork)
			snap.maxSibShards = max(1, cur)
		}
		return snap
	}
	var shares []int
	if n <= len(stackShares) {
		shares = stackShares[:n]
	} else {
		shares = make([]int, n)
	}
	// Step 1: starvation-free floor of 1 shard per active Program (or top-avail
	// by remainingWork if a caller configured avail < n).
	used := 0
	if avail >= n {
		for i := range active {
			shares[i] = 1
		}
		used = n
	} else {
		for used < avail {
			bestIdx := -1
			var bestWork int64
			for i, p := range active {
				if shares[i] > 0 {
					continue
				}
				w := normalizedFairShareWork(p.remainingWork)
				if bestIdx < 0 || w > bestWork {
					bestIdx = i
					bestWork = w
				}
			}
			if bestIdx < 0 {
				break
			}
			shares[bestIdx] = 1
			used++
		}
	}
	// Step 2: exact highest-averages minimax allocation (max w_i / shares[i]).
	// Safe against int64 overflow: w <= 1<<40 and shares[i] <= cap <= a.limit.
	totalRoom := 0
	for i, p := range active {
		if room := p.maxWantedShards - shares[i]; room > 0 {
			totalRoom += room
		}
	}
	spare := min(avail-used, totalRoom)
	for spare > 0 {
		bestIdx := -1
		var bestWork int64
		for i, p := range active {
			if shares[i] >= p.maxWantedShards {
				continue
			}
			w := normalizedFairShareWork(p.remainingWork)
			if bestIdx < 0 {
				bestIdx, bestWork = i, w
				continue
			}
			lhs := w * int64(shares[bestIdx])
			rhs := bestWork * int64(shares[i])
			if lhs > rhs || (lhs == rhs && (w > bestWork || (w == bestWork && shares[i] < shares[bestIdx]))) {
				bestIdx, bestWork = i, w
			}
		}
		if bestIdx < 0 {
			break
		}
		shares[bestIdx]++
		spare--
	}

	var snap fairShareSnapshot
	for i, p := range active {
		if p == target {
			snap.targetShare = shares[i]
			continue
		}
		cur := p.totalShardsLocked()
		if cur < shares[i] {
			snap.otherReserve += shares[i] - cur
			if cur <= 1 {
				snap.starvedSibling = true
			}
			w := normalizedFairShareWork(p.remainingWork)
			s := max(1, cur)
			if snap.maxSibShards == 0 || w*int64(snap.maxSibShards) > snap.maxSibWork*int64(s) {
				snap.maxSibWork = w
				snap.maxSibShards = s
			}
		}
	}
	return snap
}

func (r *programReservation) setRemainingWork(work int64) {
	if r == nil {
		return
	}
	a := r.admission
	a.mu.Lock()
	defer a.mu.Unlock()
	if r.closed {
		return
	}
	r.remainingWork = max(int64(0), work)
}

func (r *programReservation) setMaxWantedShards(maxCheckers int) {
	if r == nil {
		return
	}
	a := r.admission
	a.mu.Lock()
	defer a.mu.Unlock()
	if r.closed || !r.holdsProgram {
		return
	}
	r.maxWantedShards = max(0, maxCheckers)
}

func (r *programReservation) markPrimaryDone() {
	if r == nil {
		return
	}
	a := r.admission
	a.mu.Lock()
	defer a.mu.Unlock()
	if r.closed {
		return
	}
	// Once primary exits, q.closing is true and this Program will never claim
	// another helper shard; zero maxWantedShards so draining helpers or plain
	// file tails do not reserve phantom fair-share shards from active siblings.
	r.maxWantedShards = 0
}

// shouldYieldOneHelperLocked reports whether one helper on r should retire
// cooperatively to relieve pending-admission CPU pressure, cross-Program
// fairness imbalance, admission memory over-budget, burst contention, or real
// runtime heap watermarks.
func (r *programReservation) shouldYieldOneHelperLocked(burst bool) (yield bool, memYield bool, heapYield bool, emergency bool, snap runtimeHeapSnapshot) {
	a := r.admission
	pendingReserve := a.pendingShardReserveLocked()
	if burst && (a.activeUnits > 1 || pendingReserve > 0) {
		return true, false, false, false, snap
	}
	if a.shards+pendingReserve > a.limit {
		return true, false, false, false, snap
	}
	if a.memBudget > 0 && a.activeUnits > 1 && a.memUsedLocked() > (a.memBudget*memYieldHysteresisPct)/100 {
		return true, true, false, false, snap
	}
	fs := a.fairShareReserveLocked(r, pendingReserve)
	cur := r.totalShardsLocked()
	if a.programs > 1 && cur > fs.targetShare && a.shards+pendingReserve+fs.otherReserve > a.limit {
		// Hysteresis against warm-checker ping-pong on small work fluctuations:
		// evict a warm helper for fairness only when surplus >= 2 shards, an
		// under-share sibling is stuck at 1 shard, or sibling per-shard work is
		// at least 1.5x higher than ours after releasing one shard.
		rWork := normalizedFairShareWork(r.remainingWork)
		materialImbalance := cur > 1 && fs.maxSibShards > 0 &&
			2*fs.maxSibWork*int64(cur-1) >= 3*rWork*int64(fs.maxSibShards)
		if cur >= fs.targetShare+2 || fs.starvedSibling || materialImbalance {
			return true, false, false, false, snap
		}
	}
	if req, emerg, s := a.heap.requestsYieldLocked(burst); req {
		return true, true, true, emerg, s
	}
	return false, false, false, false, snap
}

// claimElasticChecker requests one additional CPU shard and memory headroom
// for an on-demand helper checker on this reservation. The returned claim's
// Release is idempotent, and TryYield atomically retires this single helper
// under a.mu when pressure rises so siblings never stampede.
func (r *programReservation) claimElasticChecker(extraWeight int, burst bool) (program.ElasticHelperClaim, bool) {
	if r == nil {
		return program.ElasticHelperClaim{}, false
	}
	extraWeight = max(0, extraWeight)
	a := r.admission
	a.mu.Lock()
	defer a.mu.Unlock()
	if r.closed || !r.holdsProgram {
		return program.ElasticHelperClaim{}, false
	}
	pendingReserve := a.pendingShardReserveLocked()
	if burst && (a.activeUnits > 1 || pendingReserve > 0) {
		return program.ElasticHelperClaim{}, false
	}
	fs := a.fairShareReserveLocked(r, pendingReserve)
	if a.shards+1+pendingReserve+fs.otherReserve > a.limit {
		return program.ElasticHelperClaim{}, false
	}
	if a.heap.blocksScaleUpLocked(burst) {
		return program.ElasticHelperClaim{}, false
	}
	fromReserve := min(r.reservedElasticMem, extraWeight)
	additionalMem := extraWeight - fromReserve
	overBudget := a.memBudget > 0 && a.memUsedLocked() > a.memBudget
	if a.memBudget > 0 && (additionalMem > 0 || overBudget) {
		effectiveMemBudget := a.memBudget
		if a.activeUnits > 1 && !a.lastMemYieldAt.IsZero() && heapClockNow().Sub(a.lastMemYieldAt) < admissionYieldReclaimCooldown {
			effectiveMemBudget = (a.memBudget * postYieldMemHysteresisPct) / 100
		}
		fitsShared := a.memUsedLocked()+additionalMem <= effectiveMemBudget
		soloCap := a.soloExtraMemBudget
		fitsSolo := a.activeUnits == 1 && soloCap > 0 &&
			r.elasticMem+extraWeight <= soloCap
		if !fitsShared && !fitsSolo {
			return program.ElasticHelperClaim{}, false
		}
	}
	a.shards++
	r.elasticShards++
	r.reservedElasticMem -= fromReserve
	r.elasticMem += extraWeight
	a.privateMemUsed += additionalMem

	released := false
	release := func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		if released || r.closed {
			return
		}
		released = true
		a.shards--
		r.elasticShards--
		a.privateMemUsed -= extraWeight
		r.elasticMem -= extraWeight
		a.notify()
	}
	tryYield := func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		if released || r.closed {
			return true
		}
		shouldYield, memYield, heapYield, emergency, snap := r.shouldYieldOneHelperLocked(burst)
		if !shouldYield {
			return false
		}
		released = true
		a.shards--
		r.elasticShards--
		a.privateMemUsed -= extraWeight
		r.elasticMem -= extraWeight
		if memYield {
			a.lastMemYieldAt = heapClockNow()
		}
		if heapYield {
			a.heap.commitYieldLocked(snap, emergency)
		}
		a.notify()
		return true
	}
	return program.ElasticHelperClaim{
		Release:  release,
		TryYield: tryYield,
	}, true
}

// soloElasticLimiter bounds on-demand helper checkers for a single-Program run
// that bypassed multi-Program admission (reservation == nil), enforcing CPU
// count, solo/burst memory headroom, and closed-loop runtime heap pressure.
type soloElasticLimiter struct {
	mu             sync.Mutex
	activeHelpers  int
	maxHelpers     int
	memUsed        int
	extraMemBudget int
	heap           heapController
}

func newSoloElasticLimiter(limit int, extraMemBudget int, memLimit sysmem.MemoryLimit) *soloElasticLimiter {
	return &soloElasticLimiter{
		maxHelpers:     max(0, limit-1),
		extraMemBudget: extraMemBudget,
		heap:           heapController{limit: memLimit},
	}
}

func (l *soloElasticLimiter) tryClaim(extraWeight int, burst bool) (program.ElasticHelperClaim, bool) {
	extraWeight = max(0, extraWeight)
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.activeHelpers >= l.maxHelpers {
		return program.ElasticHelperClaim{}, false
	}
	if l.heap.blocksScaleUpLocked(burst) {
		return program.ElasticHelperClaim{}, false
	}
	budget := l.extraMemBudget
	if budget > 0 && extraWeight > 0 && l.memUsed+extraWeight > budget {
		return program.ElasticHelperClaim{}, false
	}
	l.activeHelpers++
	l.memUsed += extraWeight
	released := false
	release := func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		if released {
			return
		}
		released = true
		l.activeHelpers--
		l.memUsed -= extraWeight
	}
	tryYield := func() bool {
		l.mu.Lock()
		defer l.mu.Unlock()
		if released {
			return true
		}
		if req, emergency, snap := l.heap.requestsYieldLocked(burst); req {
			released = true
			l.activeHelpers--
			l.memUsed -= extraWeight
			l.heap.commitYieldLocked(snap, emergency)
			return true
		}
		return false
	}
	return program.ElasticHelperClaim{
		Release:  release,
		TryYield: tryYield,
	}, true
}

// notify is called with mu held. Only the dispatcher waits on changed, and a
// buffered notification makes releases before its next wait observable.
func (a *programAdmission) notify() {
	select {
	case a.changed <- struct{}{}:
	default:
	}
}

// claimShards upgrades the reservation up to desired native worker shards using
// currently available CPU budget without oversubscribing sibling units that are
// already loading or linting.
func (r *programReservation) claimShards(desired int) int {
	if r == nil {
		return max(1, desired)
	}
	a := r.admission
	a.mu.Lock()
	defer a.mu.Unlock()
	desired = max(1, max(desired, r.retained))
	available := max(0, a.limit-a.shards)
	granted := max(r.remaining, min(desired, r.remaining+available))
	a.shards += granted - r.remaining
	r.remaining = granted
	a.notify()
	return max(1, granted)
}

// ready replaces the estimate once the executor knows the actual static shard
// groups, pinning maxWantedShards to the active count so finished static units
// never reserve phantom fair-share shards from elastic siblings. A nil
// reservation is the small-project and single-threaded execution path.
func (r *programReservation) ready(shards int) {
	if r == nil {
		return
	}
	a := r.admission
	a.mu.Lock()
	defer a.mu.Unlock()
	shards = max(shards, r.retained)
	a.shards += shards - r.remaining
	r.remaining = shards
	r.maxWantedShards = r.totalShardsLocked()
	a.notify()
}

// readyElastic transitions an elastic Program reservation to its single primary
// shard while preserving maxWantedShards so sibling Programs keep reserving its
// fair share during helper ramp-up.
func (r *programReservation) readyElastic() {
	if r == nil {
		return
	}
	a := r.admission
	a.mu.Lock()
	defer a.mu.Unlock()
	shards := max(1, r.retained)
	a.shards += shards - r.remaining
	r.remaining = shards
	a.notify()
}

func (r *programReservation) done() {
	if r == nil {
		return
	}
	a := r.admission
	a.mu.Lock()
	defer a.mu.Unlock()
	if r.remaining > r.retained {
		r.remaining--
		a.shards--
	}
	if r.elasticShards == 0 && r.maxWantedShards > 0 {
		r.maxWantedShards = min(r.maxWantedShards, r.totalShardsLocked())
	}
	a.notify()
}

// ensureAtLeast raises the active reservation before pre-native work when a
// streaming caller's initial hint was smaller than the work about to run,
// without raising retained so native ready()/done() still replenish capacity.
func (r *programReservation) ensureAtLeast(work int) {
	if r == nil || work <= 0 {
		return
	}
	a := r.admission
	a.mu.Lock()
	defer a.mu.Unlock()
	if r.remaining < work {
		a.shards += work - r.remaining
		r.remaining = work
	}
}

// retainUntilClose preserves capacity for work following the native shards.
// The initial estimate includes this hint before admission; native progress
// returns only capacity above it. A nil reservation keeps direct execution.
func (r *programReservation) retainUntilClose(work int) {
	if r == nil || work <= 0 {
		return
	}
	a := r.admission
	a.mu.Lock()
	defer a.mu.Unlock()
	r.retained = max(r.retained, work)
	if r.remaining < r.retained {
		a.shards += r.retained - r.remaining
		r.remaining = r.retained
	}
}

func (r *programReservation) releaseProgramASTsLocked() {
	if len(r.programASTs) == 0 {
		return
	}
	a := r.admission
	for _, sf := range r.programASTs {
		a.removeProgramASTLocked(sf)
	}
	clear(r.programASTs)
	r.programASTs = nil
}

func (r *programReservation) releasePluginASTsLocked() {
	if len(r.pluginASTs) == 0 {
		return
	}
	if r.pluginASTsPooled {
		a := r.admission
		for sf := range r.pluginASTs {
			a.removeRetainedASTLocked(sf)
		}
	}
	clear(r.pluginASTs)
	r.pluginASTs = nil
	r.pluginASTsPooled = false
}

func (r *programReservation) releaseRetainedASTsLocked() {
	if len(r.retainedASTs) == 0 {
		return
	}
	a := r.admission
	for _, sf := range r.retainedASTs {
		a.removeRetainedASTLocked(sf)
	}
	clear(r.retainedASTs)
	r.retainedASTs = nil
}

func (r *programReservation) reconcilePluginPrivateLocked() {
	a := r.admission
	privateRetained := max(0, r.pluginBaseWeight-r.syntaxWeight)
	a.privateMemUsed += privateRetained - r.memWeight
	r.memWeight = privateRetained
}

// beginPluginInputs records the unique syntax-only plugin inputs whose
// SourceFile borrows remain live until each frame is projected (or cancelled).
// References enter liveASTs only when the reservation downgrades after native
// lint, and each projected window drops its pointers immediately so accounting
// never extends processed AST lifetimes through the final plugin reply.
func (r *programReservation) beginPluginInputs(inputs []EslintPluginFileInput) {
	if r == nil || len(inputs) == 0 {
		return
	}
	a := r.admission
	a.mu.Lock()
	defer a.mu.Unlock()
	r.releasePluginASTsLocked()
	set := make(map[*ast.SourceFile]struct{}, len(inputs))
	for i := range inputs {
		if sf := inputs[i].SourceFile; sf != nil {
			set[sf] = struct{}{}
		}
	}
	if len(set) > 0 {
		r.pluginASTs = set
	}
}

func (r *programReservation) releasePluginInputASTs(released []*ast.SourceFile) {
	if r == nil || len(released) == 0 {
		return
	}
	a := r.admission
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(r.pluginASTs) == 0 {
		return
	}
	prevUsed := a.memUsedLocked()
	for _, sf := range released {
		if sf == nil {
			continue
		}
		if _, ok := r.pluginASTs[sf]; !ok {
			continue
		}
		delete(r.pluginASTs, sf)
		if r.pluginASTsPooled {
			a.removeRetainedASTLocked(sf)
		}
	}
	if len(r.pluginASTs) == 0 {
		r.pluginASTs = nil
	}
	if a.memUsedLocked() < prevUsed {
		a.notify()
	}
}

// recordSyntaxSessionParse accounts for each detached SourceFile parsed on
// demand and cached inside a syntax-only typeservice.Session until close,
// both while native lint is still running and after post-native downgrade.
func (r *programReservation) recordSyntaxSessionParse() {
	if r == nil {
		return
	}
	a := r.admission
	a.mu.Lock()
	defer a.mu.Unlock()
	if r.syntaxSessionClosed {
		return
	}
	r.syntaxParsedASTs++
	nextSyntax := (r.syntaxParsedASTs + 1) / 2
	a.privateMemUsed += nextSyntax - r.syntaxWeight
	r.syntaxWeight = nextSyntax
	if !r.holdsProgram && r.pluginBaseWeight > 0 {
		r.reconcilePluginPrivateLocked()
	}
}

func (r *programReservation) releaseSyntaxSession() {
	if r == nil {
		return
	}
	a := r.admission
	a.mu.Lock()
	defer a.mu.Unlock()
	r.syntaxSessionClosed = true
	if r.syntaxWeight == 0 && r.syntaxParsedASTs == 0 {
		return
	}
	prevUsed := a.memUsedLocked()
	a.privateMemUsed -= r.syntaxWeight
	r.syntaxWeight = 0
	r.syntaxParsedASTs = 0
	if !r.holdsProgram && r.pluginBaseWeight > 0 {
		r.reconcilePluginPrivateLocked()
	}
	if a.memUsedLocked() < prevUsed {
		a.notify()
	}
}

// finishBuild releases the reservation's in-flight Acquire build slot and
// reconciles memWeight in either direction once the constructed Program's
// actual loaded source graph is known, waking pending tasks whenever build
// slots or memory headroom open up.
func (r *programReservation) finishBuild(actualWeight int) {
	r.finishBuildWithASTs(actualWeight, nil)
}

// finishBuildWithASTs reconciles a typed Program's full weight while tracking
// its live first-party *ast.SourceFile pointers in admission's reference-counted
// shared AST pool ((7*N)/8 in the pool + (N+7)/8 private per reservation = N
// exact units solo, discounting only ASTs currently co-owned by another live
// Program and automatically transferring base ownership if the first closes).
func (r *programReservation) finishBuildWithASTs(actualFullWeight int, asts []*ast.SourceFile) {
	r.finishBuildWithASTsAndReserve(actualFullWeight, 0, 0, asts)
}

func (r *programReservation) finishBuildWithASTsAndReserve(
	actualFullWeight int,
	staticExtraCheckerMem int,
	reservedElasticMem int,
	asts []*ast.SourceFile,
) {
	if r == nil {
		return
	}
	actualFullWeight = max(0, actualFullWeight)
	staticExtraCheckerMem = max(0, staticExtraCheckerMem)
	reservedElasticMem = max(0, reservedElasticMem)
	a := r.admission
	a.mu.Lock()
	defer a.mu.Unlock()
	prevTotal := a.memUsedLocked()
	woke := false
	if r.building {
		r.building = false
		a.building--
		woke = true
	}
	if r.holdsProgram {
		r.releaseProgramASTsLocked()
		poolShare := 0
		if len(asts) > 0 {
			if a.liveASTs == nil {
				a.liveASTs = make(map[*ast.SourceFile]liveASTRefs, len(asts))
			}
			for _, sf := range asts {
				a.addProgramASTLocked(sf)
			}
			r.programASTs = asts
			poolShare = (7 * len(asts)) / 8
		}
		privateWeight := max(0, actualFullWeight-poolShare)
		a.privateMemUsed += (privateWeight + reservedElasticMem) - (r.memWeight + r.reservedElasticMem)
		r.memWeight = privateWeight
		r.staticExtraCheckerMem = min(privateWeight, staticExtraCheckerMem)
		r.reservedElasticMem = reservedElasticMem
		if a.memUsedLocked() < prevTotal {
			woke = true
		}
	}
	if woke {
		a.notify()
	}
}

// downgradeTypedAfterNative releases the active Program compute slot and excess
// native shards once pre-native diagnostics and native lint have joined, while
// keeping the typed Program's shared SourceFile ASTs registered until close,
// keeping any sibling syntax-only cache additive, and deducting only the weight
// of checker instances actually reclaimed.
func (r *programReservation) downgradeTypedAfterNative(retainedShards int, reclaimedCheckerWeight int) {
	if r == nil {
		return
	}
	a := r.admission
	a.mu.Lock()
	defer a.mu.Unlock()
	if !r.holdsProgram {
		return
	}
	if r.building {
		r.building = false
		a.building--
	}
	r.holdsProgram = false
	r.maxWantedShards = 0
	a.programs--
	a.removeActiveProgramLocked(r)
	retainedShards = max(0, min(retainedShards, r.remaining))
	a.shards -= r.remaining - retainedShards
	r.remaining = retainedShards
	r.retained = retainedShards
	if r.reservedElasticMem > 0 {
		a.privateMemUsed -= r.reservedElasticMem
		r.reservedElasticMem = 0
	}
	if reclaimedCheckerWeight > 0 && r.staticExtraCheckerMem > 0 {
		deduct := min(r.memWeight, min(reclaimedCheckerWeight, r.staticExtraCheckerMem))
		a.privateMemUsed -= deduct
		r.memWeight -= deduct
		r.staticExtraCheckerMem -= deduct
	}
	a.notify()
}

// downgradeAfterNative releases the active Program compute slot and excess
// checker shards/memory once pre-native diagnostics and native lint have joined,
// leaving only syntax-only plugin dispatch in flight under activeUnits and
// memBudget bounds.
func (r *programReservation) downgradeAfterNative(retainedShards int, retainedWeight int) {
	r.downgradeAfterNativeWithRetainedASTs(retainedShards, retainedWeight, nil)
}

func (r *programReservation) downgradeAfterNativeWithRetainedASTs(
	retainedShards int,
	privateWeight int,
	retainedASTs []*ast.SourceFile,
) {
	if r == nil {
		return
	}
	a := r.admission
	a.mu.Lock()
	defer a.mu.Unlock()
	if !r.holdsProgram {
		return
	}
	if r.building {
		r.building = false
		a.building--
	}
	r.holdsProgram = false
	r.maxWantedShards = 0
	a.programs--
	a.removeActiveProgramLocked(r)
	retainedShards = max(0, min(retainedShards, r.remaining))
	a.shards -= r.remaining - retainedShards
	r.remaining = retainedShards
	r.retained = retainedShards
	a.privateMemUsed -= r.memWeight + r.reservedElasticMem
	r.memWeight = 0
	r.staticExtraCheckerMem = 0
	r.reservedElasticMem = 0
	r.releaseRetainedASTsLocked()
	r.releaseProgramASTsLocked()
	sizeHint := max(len(r.pluginASTs), len(retainedASTs))
	if a.liveASTs == nil && sizeHint > 0 {
		a.liveASTs = make(map[*ast.SourceFile]liveASTRefs, sizeHint)
	}
	if !r.pluginASTsPooled {
		r.pluginASTsPooled = true
		for sf := range r.pluginASTs {
			a.addRetainedASTLocked(sf)
		}
	}
	if len(retainedASTs) > 0 {
		for _, sf := range retainedASTs {
			a.addRetainedASTLocked(sf)
		}
		r.retainedASTs = retainedASTs
	}
	// Keep the active-plugin base floor independent of shared-pool AST
	// ownership so admission never depends on whether co-resident Programs
	// load shared trees before or after this unit finishes native lint.
	r.pluginBaseWeight = max(0, privateWeight)
	r.reconcilePluginPrivateLocked()
	a.notify()
}

// close runs after the admitted Program work and any retained consumers join.
// It returns retained capacity, resident memory weight, and work skipped by an
// abnormal exit, and only then releases the unit and any active Program slot.
func (r *programReservation) close() {
	a := r.admission
	a.mu.Lock()
	defer a.mu.Unlock()
	r.closed = true
	r.syntaxSessionClosed = true
	a.shards -= r.remaining + r.elasticShards
	a.privateMemUsed -= r.memWeight + r.reservedElasticMem + r.elasticMem + r.syntaxWeight
	r.remaining = 0
	r.retained = 0
	r.elasticShards = 0
	r.maxWantedShards = 0
	r.memWeight = 0
	r.staticExtraCheckerMem = 0
	r.reservedElasticMem = 0
	r.elasticMem = 0
	r.syntaxWeight = 0
	r.pluginBaseWeight = 0
	r.syntaxParsedASTs = 0
	r.releasePluginASTsLocked()
	r.releaseProgramASTsLocked()
	r.releaseRetainedASTsLocked()
	if r.building {
		r.building = false
		a.building--
	}
	if r.holdsProgram {
		r.holdsProgram = false
		a.programs--
		a.removeActiveProgramLocked(r)
	}
	a.activeUnits--
	a.notify()
}

// lintWorkGroup joins every admitted native borrower before re-raising an
// abnormal worker exit. Nested checker shards use the same barrier, so a
// project task cannot end while one of its file workers still uses it.
type lintWorkGroup struct {
	work   core.WorkGroup
	panics workerPanic
}

// workerPanic preserves the original panic until all sibling borrowers join.
type workerPanic struct {
	panicOnce  sync.Once
	aborted    atomic.Bool
	panicValue any
}

func newLintWorkGroup(singleThreaded bool) *lintWorkGroup {
	return &lintWorkGroup{work: core.NewWorkGroup(core.WorkGroupConcurrency(singleThreaded))}
}

func (w *lintWorkGroup) Queue(run func()) {
	w.work.Queue(func() {
		w.panics.run(run)
	})
}

func (w *lintWorkGroup) RunAndWait() {
	w.work.RunAndWait()
	w.panics.rethrow()
}

func (p *workerPanic) run(run func()) {
	if p.aborted.Load() {
		return
	}
	completed := false
	defer func() {
		if completed {
			return
		}
		value := recover()
		if value == nil {
			value = errors.New("linter: worker exited without completing")
		}
		p.panicOnce.Do(func() {
			p.panicValue = value
			p.aborted.Store(true)
		})
	}()
	run()
	completed = true
}

func (p *workerPanic) rethrow() {
	if p.aborted.Load() {
		panic(p.panicValue)
	}
}
