package linter

import (
	"cmp"
	"errors"
	"runtime"
	"slices"
	"sort"
	"sync"
	"sync/atomic"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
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
		runProgram := func(index int, reservation *programReservation) {
			task := e.programs[index]
			e.programs[index] = nil
			var slot *autofixProgramSlot
			if index < len(programSlots) {
				slot = programSlots[index]
				programSlots[index] = nil
			}
			defer func() { *task = programLintPlan{} }()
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
			programResults[index] = runLintRulesInProgramWithAutofix(task, options, consumer, slot)
			if slot != nil {
				slot.finishProgram(task.program, programResults[index].executedRules)
			}
		}
		if len(e.programs) == 1 && e.options.reservation != nil {
			// Loading already acquired this reservation. Transfer its progress
			// notifications to the native shards instead of admitting twice.
			runProgram(0, e.options.reservation)
		} else {
			budget := max(1, runtime.GOMAXPROCS(0))
			var limits schedulingLimits
			var estimates, weights, checkers []int
			needsAdmission := false
			if !e.options.SingleThreaded && len(e.programs) > 1 {
				limits = effectiveSchedulingLimits(budget)
				estimates = make([]int, len(e.programs))
				weights = make([]int, len(e.programs))
				checkers = make([]int, len(e.programs))
				totalShards, totalWeight, totalCheckers := 0, 0, 0
				for index, task := range e.programs {
					if index < len(programSlots) && programSlots[index] != nil && programSlots[index].reuseProject {
						continue
					}
					preceding := e.typeCheckWork(task.program)
					estimates[index] = max(estimateProgramLintShards(task, budget), preceding)
					weights[index] = e.estimateProgramMemoryWeight(task)
					checkers[index] = e.estimateProgramCheckers(task, preceding)
					totalShards += estimates[index]
					totalWeight += weights[index]
					totalCheckers += checkers[index]
				}
				needsAdmission = len(e.programs) > limits.maxPrograms ||
					totalShards > budget ||
					totalWeight > limits.memBudget ||
					(limits.maxActiveCheckers > 0 && totalCheckers > limits.maxActiveCheckers)
			}
			if !e.options.SingleThreaded && needsAdmission {
				admission := newProgramAdmission(budget, limits.maxPrograms, limits.memBudget)
				admission.maxActiveCheckers = limits.maxActiveCheckers
				admission.runWithThinRootsAndCheckers(
					estimates,
					weights,
					checkers,
					nil,
					runProgram,
				)
			} else {
				work := newLintWorkGroup(e.options.SingleThreaded)
				for index := range e.programs {
					work.Queue(func() { runProgram(index, nil) })
				}
				work.RunAndWait()
			}
		}
		e.programs = nil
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
	shards := min(capable, max(1, programCheckerHint(plan.program)))
	if plain > 0 {
		shards++
	}
	return shards
}

// programCheckerHint reads immutable pool/option metadata without creating or
// locking a checker. Returns 0 for source-only or invalid Programs.
func programCheckerHint(source *program.Program) int {
	return source.ConfiguredCheckerCount()
}

// estimateProgramCheckers returns the checker pool size a native lint plan will
// instantiate once executed. Both tsgo's default pool and reclaimable pools
// create their full configured checker slice on the first type-checker access,
// so any plan with type-checking or at least one checker-backed file reserves
// the full hint, while checker-free plans reserve 0.
func (e *lintExecution) estimateProgramCheckers(plan *programLintPlan, preceding int) int {
	if !plan.program.CanProvideProgramDiagnostics() {
		return 0
	}
	hint := programCheckerHint(plan.program)
	if preceding > 0 {
		return hint
	}
	for _, file := range plan.files {
		if file.rules != nil && len(file.rules.native) > 0 && file.hasTypeChecker {
			return hint
		}
	}
	return 0
}

const (
	// maxAdmittedPrograms caps resident Programs actively building or running
	// native checkers at once so high-core machines saturate cores (up to 4 x 4 =
	// 16 checkers) without multiplying concurrent AST/checker heaps or GC churn.
	maxAdmittedPrograms = 4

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
	typedProgramBaseWeight  = 150 // bundled lib.d.ts, @types/*, and first checker
	maxExtraCheckerWeight   = 80  // per additional checker in a medium/large Program
	minExtraCheckerWeight   = 35  // per additional checker in a small Program
	untypedProgramMinWeight = 60  // minimum floor for checker-free AST batches
)

func extraCheckerMemoryWeight(files int) int {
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
	index    int
	estimate int
	weight   int
	checkers int
	thinRoot bool
	skipped  int
}

// programAdmission reserves unfinished shards and resident memory weight before
// a Program can construct or create checkers. One dispatcher schedules pending
// units in LPT (heaviest-first) order with bounded non-blocking backfill;
// workers only notify it, so Program goroutines stay bounded without waiter queues.
type liveASTRefs struct {
	program  int32
	retained int32
}

// checkerBucket groups LPT-ordered task ranks sharing the same (checkers,
// thinRoot) admission class so selectNextFromQueueLocked can skip ineligible
// checker/build classes and jump straight to the earliest eligible rank without
// scanning intervening incompatible tasks.
type checkerBucket struct {
	checkers int
	thinRoot bool
	ranks    []int // ascending indices into scheduledProgramQueue.tasks (non-increasing weight)
	next     []int // path-compressed next pending offset in ranks
	head     int   // smallest offset in ranks not yet passed by headPos or admitted
}

type scheduledProgramQueue struct {
	tasks     []scheduledProgramTask
	admitted  []bool
	nextRank  []int // path-compressed next pending rank in tasks
	head      int
	remaining int
	buckets   []checkerBucket // sorted by (checkers asc, thinRoot false < true); nil when checker cap disabled
}

func newScheduledProgramQueue(tasks []scheduledProgramTask, indexByCheckers bool) *scheduledProgramQueue {
	nextRank := make([]int, len(tasks))
	for i := range nextRank {
		nextRank[i] = i
	}
	q := &scheduledProgramQueue{
		tasks:     tasks,
		admitted:  make([]bool, len(tasks)),
		nextRank:  nextRank,
		remaining: len(tasks),
	}
	if !indexByCheckers || len(tasks) <= 1 {
		return q
	}
	type bucketKey struct {
		checkers int
		thinRoot bool
	}
	byKey := make(map[bucketKey]int, 8)
	for rank, task := range tasks {
		key := bucketKey{checkers: task.checkers, thinRoot: task.thinRoot}
		bi, ok := byKey[key]
		if !ok {
			bi = len(q.buckets)
			byKey[key] = bi
			q.buckets = append(q.buckets, checkerBucket{
				checkers: task.checkers,
				thinRoot: task.thinRoot,
			})
		}
		q.buckets[bi].ranks = append(q.buckets[bi].ranks, rank)
	}
	slices.SortFunc(q.buckets, func(left, right checkerBucket) int {
		if c := cmp.Compare(left.checkers, right.checkers); c != 0 {
			return c
		}
		if left.thinRoot == right.thinRoot {
			return 0
		}
		if !left.thinRoot {
			return -1
		}
		return 1
	})
	for bi := range q.buckets {
		next := make([]int, len(q.buckets[bi].ranks))
		for i := range next {
			next[i] = i
		}
		q.buckets[bi].next = next
	}
	return q
}

func (q *scheduledProgramQueue) nextLiveRank(rank int) int {
	root := rank
	for root < len(q.tasks) {
		if q.nextRank[root] != root {
			root = q.nextRank[root]
			continue
		}
		if q.admitted[root] {
			q.nextRank[root] = root + 1
			root++
			continue
		}
		break
	}
	for rank < root {
		n := q.nextRank[rank]
		q.nextRank[rank] = root
		rank = n
	}
	return root
}

func (q *scheduledProgramQueue) nextLiveBucketOffset(b *checkerBucket, offset int) int {
	root := offset
	for root < len(b.ranks) {
		if b.next[root] != root {
			root = b.next[root]
			continue
		}
		if q.admitted[b.ranks[root]] {
			b.next[root] = root + 1
			root++
			continue
		}
		break
	}
	for offset < root {
		n := b.next[offset]
		b.next[offset] = root
		offset = n
	}
	return root
}

func (q *scheduledProgramQueue) peekHead() int {
	q.head = q.nextLiveRank(q.head)
	return q.head
}

func (q *scheduledProgramQueue) markAdmitted(rank int) {
	q.admitted[rank] = true
	q.nextRank[rank] = rank + 1
	q.remaining--
}

type programAdmission struct {
	mu                sync.Mutex
	changed           chan struct{}
	limit             int
	maxPrograms       int
	maxBuilding       int
	memBudget         int
	maxActiveCheckers int
	shards            int
	programs          int
	building          int
	activeUnits       int
	activeCheckers    int
	privateMemUsed    int
	programASTCount   int
	retainedASTCount  int
	liveASTs          map[*ast.SourceFile]liveASTRefs
}

type programReservation struct {
	admission           *programAdmission
	remaining           int                          // protected by admission.mu
	retained            int                          // minimum capacity until close, protected by admission.mu
	activeCheckers      int                          // active TypeScript checker slots held by this unit, protected by admission.mu
	memWeight           int                          // private Program or base plugin weight, protected by admission.mu
	syntaxWeight        int                          // independent detached syntax-session AST weight, protected by admission.mu
	pluginBaseWeight    int                          // active post-native syntax-plugin floor, protected by admission.mu
	syntaxParsedASTs    int                          // detached ASTs parsed in syntaxSessionData, protected by admission.mu
	programASTs         []*ast.SourceFile            // live first-party ASTs while Program is held, protected by admission.mu
	pluginASTs          map[*ast.SourceFile]struct{} // pending plugin input ASTs, protected by admission.mu
	retainedASTs        []*ast.SourceFile            // post-native response ASTs retained until close, protected by admission.mu
	pluginASTsPooled    bool                         // whether pluginASTs are registered in liveASTs, protected by admission.mu
	syntaxSessionClosed bool                         // protected by admission.mu
	holdsProgram        bool                         // protected by admission.mu
	building            bool                         // protected by admission.mu
	closed              bool                         // protected by admission.mu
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
	a.runWithThinRootsAndCheckers(estimates, weights, nil, thinRoots, run)
}

func (a *programAdmission) runWithThinRootsAndCheckers(
	estimates []int,
	weights []int,
	checkers []int,
	thinRoots []bool,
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
		checkerCount := 0
		if index < len(checkers) {
			checkerCount = max(0, checkers[index])
		}
		thinRoot := index < len(thinRoots) && thinRoots[index]
		pending[index] = scheduledProgramTask{
			index:    index,
			estimate: max(0, estimate),
			weight:   weight,
			checkers: checkerCount,
			thinRoot: thinRoot,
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
	queue := newScheduledProgramQueue(pending, a.maxActiveCheckers > 0)
	var workers sync.WaitGroup
	var panics workerPanic
	for queue.remaining > 0 {
		if panics.aborted.Load() {
			break
		}
		index, reservation := a.acquireNextFromQueue(queue)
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
	workers.Wait()
	panics.rethrow()
}

func (a *programAdmission) canFitLocked(weight int, checkers int, thinRoot bool) bool {
	needsBuildSlot := a.maxBuilding > 0 && thinRoot
	return a.activeUnits == 0 || (a.shards < a.limit &&
		a.programs < a.maxPrograms &&
		(!needsBuildSlot || a.building < a.maxBuilding) &&
		a.activeUnits < a.maxPrograms+maxDetachedPluginUnits &&
		(a.maxActiveCheckers <= 0 || checkers <= 0 || a.activeCheckers+checkers <= a.maxActiveCheckers) &&
		(a.memBudget <= 0 || a.memUsedLocked()+weight <= a.memBudget))
}

func (a *programAdmission) reserveLocked(estimate int, weight int, checkers int, thinRoot bool) *programReservation {
	// Always admit at least one unit when completely empty, including one
	// larger than the shard, checker, or memory budget, guaranteeing forward progress.
	checkers = max(0, checkers)
	tracksBuild := a.maxBuilding > 0 && thinRoot
	a.shards += estimate
	a.programs++
	if tracksBuild {
		a.building++
	}
	a.activeUnits++
	a.activeCheckers += checkers
	a.privateMemUsed += weight
	return &programReservation{
		admission:      a,
		remaining:      estimate,
		activeCheckers: checkers,
		memWeight:      weight,
		holdsProgram:   true,
		building:       tracksBuild,
	}
}

func (a *programAdmission) selectNextFromQueueLocked(q *scheduledProgramQueue) (int, *programReservation, bool) {
	if q.remaining == 0 {
		return 0, nil, false
	}
	headPos := q.peekHead()
	head := &q.tasks[headPos]
	if a.canFitLocked(head.weight, head.checkers, head.thinRoot) {
		q.markAdmitted(headPos)
		return head.index, a.reserveLocked(head.estimate, head.weight, head.checkers, head.thinRoot), true
	}
	// Non-blocking backfill: search for a lighter unit only when shard and
	// Program slots are open and head is waiting for memory or checker headroom
	// (or when no active Program remains while an earlier oversized unit
	// finishes its detached plugin tail) within head's bounded skip limit.
	headOversized := (a.memBudget > 0 && head.weight > a.memBudget) ||
		(a.maxActiveCheckers > 0 && head.checkers > a.maxActiveCheckers)
	if (!headOversized || a.programs == 0) &&
		head.skipped < min(a.maxPrograms, maxBackfillSkips) &&
		a.shards < a.limit &&
		a.programs < a.maxPrograms &&
		a.activeUnits < a.maxPrograms+maxDetachedPluginUnits &&
		(a.memBudget > 0 || a.maxActiveCheckers > 0) {
		minRank := headPos + 1
		if a.memBudget > 0 && minRank < len(q.tasks) {
			remainingBudget := a.memBudget - a.memUsedLocked()
			minRank += sort.Search(len(q.tasks)-minRank, func(k int) bool {
				return q.tasks[minRank+k].weight <= remainingBudget
			})
		}
		if minRank >= len(q.tasks) {
			return 0, nil, false
		}
		if len(q.buckets) > 0 {
			remainingCheckers := a.maxActiveCheckers - a.activeCheckers
			buildFull := a.maxBuilding > 0 && a.building >= a.maxBuilding
			bestRank := len(q.tasks)
			for bi := range q.buckets {
				b := &q.buckets[bi]
				if b.checkers > 0 && b.checkers > remainingCheckers {
					break
				}
				if buildFull && b.thinRoot {
					continue
				}
				for b.head < len(b.ranks) && b.ranks[b.head] <= headPos {
					b.head++
				}
				b.head = q.nextLiveBucketOffset(b, b.head)
				if b.head >= len(b.ranks) || b.ranks[b.head] >= bestRank {
					continue
				}
				lo := b.head
				if b.ranks[lo] < minRank {
					lo += sort.Search(len(b.ranks)-lo, func(k int) bool {
						return b.ranks[lo+k] >= minRank
					})
				}
				for k := q.nextLiveBucketOffset(b, lo); k < len(b.ranks) && b.ranks[k] < bestRank; k = q.nextLiveBucketOffset(b, k+1) {
					rank := b.ranks[k]
					task := q.tasks[rank]
					if a.canFitLocked(task.weight, task.checkers, task.thinRoot) {
						bestRank = rank
						break
					}
				}
			}
			if bestRank < len(q.tasks) {
				chosen := q.tasks[bestRank]
				head.skipped++
				q.markAdmitted(bestRank)
				return chosen.index, a.reserveLocked(chosen.estimate, chosen.weight, chosen.checkers, chosen.thinRoot), true
			}
			return 0, nil, false
		}
		for rank := q.nextLiveRank(minRank); rank < len(q.tasks); rank = q.nextLiveRank(rank + 1) {
			task := q.tasks[rank]
			if a.canFitLocked(task.weight, task.checkers, task.thinRoot) {
				head.skipped++
				q.markAdmitted(rank)
				return task.index, a.reserveLocked(task.estimate, task.weight, task.checkers, task.thinRoot), true
			}
		}
	}
	return 0, nil, false
}

func (a *programAdmission) acquireNextFromQueue(q *scheduledProgramQueue) (int, *programReservation) {
	for {
		a.mu.Lock()
		index, res, ok := a.selectNextFromQueueLocked(q)
		a.mu.Unlock()
		if ok {
			return index, res
		}
		<-a.changed
	}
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

// ready replaces the estimate once the executor knows the actual shard groups.
// A nil reservation is the small-project and single-threaded execution path.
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
	r.finishBuildWithASTsAndCheckers(actualFullWeight, asts, -1)
}

// finishBuildWithASTsAndCheckers reconciles both the constructed Program's
// memory weight and its actual live checker count (when actualCheckers >= 0),
// releasing unused pre-reserved checker slots immediately without blocking.
func (r *programReservation) finishBuildWithASTsAndCheckers(
	actualFullWeight int,
	asts []*ast.SourceFile,
	actualCheckers int,
) {
	if r == nil {
		return
	}
	actualFullWeight = max(0, actualFullWeight)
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
		a.privateMemUsed += privateWeight - r.memWeight
		r.memWeight = privateWeight
		if a.memUsedLocked() < prevTotal {
			woke = true
		}
		if actualCheckers >= 0 && actualCheckers != r.activeCheckers {
			prevCheckers := r.activeCheckers
			a.activeCheckers += actualCheckers - r.activeCheckers
			r.activeCheckers = actualCheckers
			if actualCheckers < prevCheckers {
				woke = true
			}
		}
	}
	if woke {
		a.notify()
	}
}

// downgradeTypedAfterNative releases the active Program compute slot and excess
// native shards once pre-native diagnostics and native lint have joined, while
// keeping the typed Program's shared SourceFile ASTs registered until close,
// keeping any sibling syntax-only cache additive, and deducting only the count
// and weight of checker instances actually reclaimed.
func (r *programReservation) downgradeTypedAfterNative(retainedShards int, reclaimedCheckers int, reclaimedCheckerWeight int) {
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
	a.programs--
	retainedShards = max(0, min(retainedShards, r.remaining))
	a.shards -= r.remaining - retainedShards
	r.remaining = retainedShards
	r.retained = retainedShards
	if reclaimedCheckers > 0 {
		deductCheckers := min(r.activeCheckers, reclaimedCheckers)
		a.activeCheckers -= deductCheckers
		r.activeCheckers -= deductCheckers
	}
	if reclaimedCheckerWeight > 0 {
		deduct := min(r.memWeight, reclaimedCheckerWeight)
		a.privateMemUsed -= deduct
		r.memWeight -= deduct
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
	a.programs--
	if r.activeCheckers > 0 {
		a.activeCheckers -= r.activeCheckers
		r.activeCheckers = 0
	}
	retainedShards = max(0, min(retainedShards, r.remaining))
	a.shards -= r.remaining - retainedShards
	r.remaining = retainedShards
	r.retained = retainedShards
	a.privateMemUsed -= r.memWeight
	r.memWeight = 0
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
	if r == nil {
		return
	}
	a := r.admission
	a.mu.Lock()
	defer a.mu.Unlock()
	if r.closed {
		return
	}
	r.closed = true
	r.syntaxSessionClosed = true
	a.shards -= r.remaining
	r.remaining = 0
	r.retained = 0
	a.activeCheckers -= r.activeCheckers
	r.activeCheckers = 0
	a.privateMemUsed -= r.memWeight + r.syntaxWeight
	r.memWeight = 0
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
