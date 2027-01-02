package linter

import (
	"cmp"
	"context"
	"errors"
	"runtime"
	"slices"
	"sync/atomic"
	"time"

	"github.com/web-infra-dev/rslint/internal/linter/engine"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
)

var errTypeCheckOnlyProgramsWithPlan = errors.New("linter: TypeCheckOnlyPrograms must be nil when LintPlan is provided")

// programRunOptions contains the run-scoped sinks and scheduling knobs that do
// not change a prepared plan's meaning.
type programRunOptions struct {
	Cwd                 string
	SingleThreaded      bool
	Timing              *TimingCollector
	reservation         *programReservation
	checkerFreeWorkers  int
	diagnosticCollector *diagnosticCollector
}

// Keep checker-free lint shards large enough to amortize their goroutine,
// listener-registry, and shared-consumer overhead, scaling by BOTH file count
// and total AST syntax weight so a handful of large JS/TS files are not
// serialized onto a single core. Checker-capable Programs retain their
// checker-defined shards and do not use this heuristic.
const (
	minCheckerFreeFilesPerLintWorker  = 32
	minCheckerFreeWeightPerLintWorker = 16_000
)

func checkerFreeFileSyntaxWeight(file *ast.SourceFile) int64 {
	if file == nil {
		return 1
	}
	return int64(max(1, file.NodeCount+len(file.Text())/program.SyntaxTextWeightDivisor))
}

func checkerFreeLintWorkerCount(fileCount int, maxWorkers int) int {
	return checkerFreeLintWorkerCountByWeight(fileCount, 0, maxWorkers)
}

func checkerFreeLintWorkerCountByWeight(fileCount int, totalWeight int64, maxWorkers int) int {
	if fileCount <= 0 || maxWorkers <= 0 {
		return 0
	}
	byFiles := fileCount / minCheckerFreeFilesPerLintWorker
	byWeight := int(totalWeight / minCheckerFreeWeightPerLintWorker)
	return max(1, min(maxWorkers, fileCount, max(byFiles, byWeight)))
}

type weightedLintTask struct {
	fileIndex int
	origPos   int
	weight    int64
}

type checkerFreeStealPool struct {
	ordered []weightedLintTask
	next    atomic.Int64
	perTask [][]rule.RuleDiagnostic
	collect bool
}

type lintShard struct {
	hasChecker bool
	files      []int
	stealPool  *checkerFreeStealPool
}

// runLintRulesInProgramWithAutofix executes the files and rules already frozen
// for one Program. It does not perform target discovery, filtering, or rule
// resolution.
//
// Unless SingleThreaded is set, files are linted in parallel shards — one
// task per pool checker, each task owning its checker exclusively and
// processing the files associated to it (see the sharding comment in the
// function body for the invariants this preserves).
//
// Program-wide type checking is a separate phase coordinated by lintExecution.
// consumer is passed separately because edit demand belongs to the reporting
// pass, not to the immutable plan or the Program itself.
func runLintRulesInProgramWithAutofix(
	plan *engine.ProgramPlan,
	opts programRunOptions,
	consumer rule.DiagnosticConsumer,
	slot *autofixProgramSlot,
) engine.LintResult {
	if plan == nil || plan.Program == nil || !plan.Program.IsValid() {
		return engine.LintResult{}
	}
	filesToLint := plan.Files
	sourceProgram := plan.Program

	result := engine.LintResult{LintedFileCount: int32(len(filesToLint))}

	// Early-out: if this Program has no selected lint targets, do not pay the
	// cost of acquiring a TypeChecker (which forces program binding and is
	// non-trivial when the checker hasn't been created yet).
	if result.LintedFileCount == 0 {
		opts.reservation.ready(0)
		return result
	}

	// lintFile lints one file with its already-resolved rules and checker. Its
	// comments, DisableManager, and rule contexts are per-file. The runner
	// belongs to the calling checker-shard task and resets its listener
	// registry before returning.
	lintFile := func(
		fileIndex int,
		chk *checker.Checker,
		checkerCache *rule.CheckerCache,
		runner *engine.FileRunner,
		shardConsumer rule.DiagnosticConsumer,
	) {
		filePlan := &filesToLint[fileIndex]
		file := filePlan.File
		rules := filePlan.Rules.Native
		fileConsumer := shardConsumer
		var tracker *program.ExternalReadTracker
		if slot.shouldRecord(fileIndex) {
			fileConsumer, tracker = slot.record.files[fileIndex].begin(shardConsumer, file)
		}

		// Per-rule durations for this file, parallel to rules. Listeners are
		// wrapped at registration time, so when timing is off the traversal
		// hot path pays nothing. All rules share one AST traversal; timing
		// each listener invocation is what attributes traversal time to the
		// rule that registered the listener.
		var ruleDurations []time.Duration
		if opts.Timing != nil {
			ruleDurations = make([]time.Duration, len(rules))
		}

		sourceBOM := runner.LintFile(engine.LintFileOptions{
			Program:             sourceProgram,
			ExternalReadTracker: tracker,
			SourceFile:          file,
			Rules:               filePlan.Rules,
			HasTypeChecker:      filePlan.HasTypeChecker,
			TypeChecker:         chk,
			CheckerCache:        checkerCache,
			Cwd:                 opts.Cwd,
			Consumer:            fileConsumer,
			RuleDurations:       ruleDurations,
		})
		if tracker != nil {
			slot.finishFile(fileIndex, sourceBOM, tracker)
		}
		if opts.Timing != nil {
			opts.Timing.addFile(file.FileName().AsString(), rules, ruleDurations)
		}
	}

	// Native lint parallelism is per-file within the program: files are grouped
	// by the checker the pool associated to them (for the compiler pool this
	// is the stable index%N mapping built in checkerpool.go), and each group
	// is linted serially by one checker-shard task holding that checker
	// exclusively.
	// This keeps three invariants:
	//   - a checker is never used by two goroutines at once (pool contract:
	//     checkers must not be accessed concurrently);
	//   - every file's diagnostics are emitted by a single task, so the
	//     file-internal diagnostic order stays deterministic — the fixer's
	//     tie-breaking and reporters rely on this;
	//   - native lint visits files through the same checker association as
	//     program-wide type checking, reusing the type caches warmed when
	//     type-check runs first.
	// Correctness never depends on the grouping: each task only uses the
	// checker it acquired exclusively for its own shard.
	ctx := context.Background()
	var (
		slotGroups    [][]int
		checkerGroups map[*checker.Checker][]int
		plainTasks    []int
	)
	checkerFreeGeneration := true
	reusedBuf := shardDiagnosticBuffer{collector: opts.diagnosticCollector}
	var lastInitEnv *rule.RuleEnvironment
	for fileIndex := range filesToLint {
		filePlan := &filesToLint[fileIndex]
		file := filePlan.File
		if filePlan.HasTypeChecker {
			checkerFreeGeneration = false
		}
		if filePlan.Rules == nil {
			continue
		}
		rules := filePlan.Rules
		if rules.Environment != nil && rules.Environment != lastInitEnv {
			rules.Environment.InitCache()
			lastInitEnv = rules.Environment
		}
		if result.ExecutedRules == nil {
			result.ExecutedRules = make(map[string]struct{}, len(rules.All))
		}
		for _, configuredRule := range rules.All {
			result.ExecutedRules[configuredRule.Name] = struct{}{}
		}
		if len(rules.Native) == 0 {
			continue
		}
		if slot != nil && fileIndex < len(slot.reusableFiles) {
			if reusable := slot.reusableFiles[fileIndex]; reusable != nil {
				if reusedBuf.collector != nil {
					for _, cached := range reusable.diagnostics {
						reusedBuf.add(cached.materialize(file))
					}
				} else {
					for _, cached := range reusable.diagnostics {
						consumer.Report(cached.materialize(file))
					}
				}
				rec := &slot.record.files[fileIndex]
				rec.bomObserved = reusable.bomObserved
				rec.hadBOM = reusable.hadBOM
				rec.diagnostics = reusable.diagnostics
				continue
			}
		}
		if !filePlan.HasTypeChecker {
			plainTasks = append(plainTasks, fileIndex)
			continue
		}
		// Prefer lock-free slot lookup so lazy reclaimable checker pools do not
		// materialize checker instances serially on the grouping goroutine;
		// active shards materialize their checkers concurrently inside workers
		// while untouched slots remain cold.
		if slotIdx, ok := sourceProgram.CheckerSlotForFile(file); ok {
			if slotIdx >= len(slotGroups) {
				grown := make([][]int, slotIdx+1)
				copy(grown, slotGroups)
				slotGroups = grown
			}
			slotGroups[slotIdx] = append(slotGroups[slotIdx], fileIndex)
			continue
		}
		chk, release := sourceProgram.TypeCheckerForFile(ctx, file)
		release()
		if checkerGroups == nil {
			checkerGroups = make(map[*checker.Checker][]int)
		}
		checkerGroups[chk] = append(checkerGroups[chk], fileIndex)
	}
	reusedBuf.flush()

	shards := make([]lintShard, 0, len(slotGroups)+len(checkerGroups)+1)
	var stealPools []*checkerFreeStealPool
	if len(plainTasks) > 0 {
		// A source generation with no checker capability has no checker-owned
		// shard topology. Its files are independent, so sort by descending AST
		// syntax weight and steal dynamically via atomic.Int64 to eliminate
		// stragglers on skewed repos while preserving deterministic output order.
		if checkerFreeGeneration && !opts.SingleThreaded && len(plainTasks) > 1 {
			ordered := make([]weightedLintTask, len(plainTasks))
			var totalWeight int64
			for origPos, fileIndex := range plainTasks {
				w := checkerFreeFileSyntaxWeight(filesToLint[fileIndex].File)
				ordered[origPos] = weightedLintTask{fileIndex: fileIndex, origPos: origPos, weight: w}
				totalWeight += w
			}
			workerCount := checkerFreeLintWorkerCountByWeight(len(plainTasks), totalWeight, runtime.GOMAXPROCS(0))
			if opts.checkerFreeWorkers > 0 {
				desired := min(len(plainTasks), min(workerCount, opts.checkerFreeWorkers))
				workerCount = min(desired, opts.reservation.claimShards(desired))
			} else if opts.reservation != nil {
				desired := min(len(plainTasks), workerCount)
				workerCount = min(desired, opts.reservation.claimShards(desired))
			}
			if workerCount < 2 {
				shards = append(shards, lintShard{files: plainTasks})
			} else {
				slices.SortFunc(ordered, func(a, b weightedLintTask) int {
					if c := cmp.Compare(b.weight, a.weight); c != 0 {
						return c
					}
					return cmp.Compare(a.origPos, b.origPos)
				})
				pool := &checkerFreeStealPool{
					ordered: ordered,
					collect: opts.diagnosticCollector != nil,
				}
				if pool.collect {
					pool.perTask = make([][]rule.RuleDiagnostic, len(plainTasks))
				}
				stealPools = append(stealPools, pool)
				for range workerCount {
					shards = append(shards, lintShard{stealPool: pool})
				}
			}
		} else {
			shards = append(shards, lintShard{files: plainTasks})
		}
	}
	for _, tasks := range slotGroups {
		if len(tasks) > 0 {
			shards = append(shards, lintShard{hasChecker: true, files: tasks})
		}
	}
	for chk, tasks := range checkerGroups {
		shards = append(shards, lintShard{hasChecker: chk != nil, files: tasks})
	}
	clear(checkerGroups)
	if len(shards) == 0 {
		opts.reservation.ready(0)
		return result
	}
	workerCount := len(shards)
	if opts.SingleThreaded {
		workerCount = 1
		if opts.reservation != nil {
			opts.reservation.claimShards(1)
		}
	} else if opts.reservation != nil {
		workerCount = min(len(shards), opts.reservation.claimShards(len(shards)))
	}
	wg := newLintWorkGroup(opts.SingleThreaded)
	runShard := func(shard lintShard, runner *engine.FileRunner) {
		if pool := shard.stealPool; pool != nil {
			shardConsumer := consumer
			var shardBuf shardDiagnosticBuffer
			if pool.collect {
				shardBuf.collector = opts.diagnosticCollector
				shardConsumer = shardBuf.consumer(consumer.Demand)
			}
			for !wg.panics.aborted.Load() {
				idx := int(pool.next.Add(1) - 1)
				if idx >= len(pool.ordered) {
					break
				}
				item := pool.ordered[idx]
				if pool.collect {
					start := len(shardBuf.batch)
					lintFile(item.fileIndex, nil, nil, runner, shardConsumer)
					if end := len(shardBuf.batch); end > start {
						pool.perTask[item.origPos] = shardBuf.batch[start:end:end]
					}
				} else {
					lintFile(item.fileIndex, nil, nil, runner, shardConsumer)
				}
			}
			return
		}
		shardConsumer := consumer
		var shardBuf shardDiagnosticBuffer
		if opts.diagnosticCollector != nil {
			shardBuf.collector = opts.diagnosticCollector
			shardConsumer = shardBuf.consumer(consumer.Demand)
			defer shardBuf.flush()
		}
		var chk *checker.Checker
		var checkerCache *rule.CheckerCache
		if shard.hasChecker {
			shardFile := filesToLint[shard.files[0]].File
			var done func()
			chk, done = sourceProgram.TypeCheckerForFileExclusive(ctx, shardFile)
			checkerCache = rule.NewCheckerCache(chk)
			reclaim := chk != nil
			defer func() {
				checkerCache = nil
				chk = nil
				done()
				if reclaim && sourceProgram.ReclaimNativeShardChecker(shardFile) {
					opts.reservation.releaseReclaimedChecker()
				}
			}()
		}
		for _, fileIndex := range shard.files {
			lintFile(fileIndex, chk, checkerCache, runner, shardConsumer)
		}
	}
	if workerCount < len(shards) {
		var nextShard atomic.Int32
		for range workerCount {
			wg.Queue(func() {
				defer opts.reservation.done()
				runner := engine.NewFileRunner()
				for !wg.panics.aborted.Load() {
					idx := int(nextShard.Add(1) - 1)
					if idx >= len(shards) {
						break
					}
					shard := shards[idx]
					shards[idx] = lintShard{}
					runShard(shard, runner)
				}
			})
		}
	} else {
		for i := range shards {
			shard := shards[i]
			shards[i] = lintShard{}
			wg.Queue(func() {
				defer opts.reservation.done()
				runShard(shard, engine.NewFileRunner())
			})
		}
	}
	wg.RunAndWait()
	for _, pool := range stealPools {
		if !pool.collect {
			continue
		}
		totalDiags := 0
		for _, diags := range pool.perTask {
			totalDiags += len(diags)
		}
		if totalDiags == 0 {
			continue
		}
		merged := make([]rule.RuleDiagnostic, 0, totalDiags)
		for _, diags := range pool.perTask {
			merged = append(merged, diags...)
		}
		opts.diagnosticCollector.appendBatch(merged)
	}

	return result
}

// RunLinter optionally collects program-level type-check diagnostics aligned
// with `tsc --noEmit` semantics and runs all configured lint rules across the
// given programs in parallel.
//
// Type-check phase (skipped when opts.TypeCheck is false): runs before native
// lint rules acquire checkers on the same Program so rule-driven out-of-order
// type queries cannot shift or suppress TypeScript diagnostics. The linter
// asks each Program whether it can supply program-wide diagnostics and
// schedules only that capability. Capable Programs aggregate diagnostics
// through collectNoEmitDiagnostics, a helper that mirrors
// compiler.GetDiagnosticsOfAnyProgram(file=nil) while enforcing `tsc --noEmit`
// semantics regardless of whether the user's tsconfig sets noEmit. Type-check
// is not constrained by the lint plan; it covers the full Program just like
// tsc. Type-check diagnostics are buffered and published after native reports
// in stable Program input order.
//
// Native lint phase: each Program is processed through the exact immutable
// file/rule projection in opts.LintPlan. Within a program, files are linted in
// parallel shards (one per pool checker); diagnostics therefore arrive in
// nondeterministic cross-file order and callers that print them should impose
// an explicit order. When opts.LintPlan is nil, native lint is skipped
// entirely — no work group is created and no per-Program goroutines are
// spawned. This is how callers run a pure type-check pass (--type-check-only)
// without paying lint-side setup cost.
//
// See RunLinterOptions for each field's zero-value semantics.
func RunLinter(opts RunLinterOptions) (*LintResult, error) {
	execution, err := prepareLintExecution(opts, ProgramPhases, false)
	if err != nil {
		return nil, err
	}
	consumer := normalizeDiagnosticConsumer(opts.Consumer)
	result, typeDiagnostics := execution.run(consumer)
	emitDeduplicatedTypeCheckDiagnostics(typeDiagnostics, consumer.Report)
	return result, nil
}

func normalizeDiagnosticConsumer(consumer rule.DiagnosticConsumer) rule.DiagnosticConsumer {
	if consumer.Report == nil {
		consumer.Demand = rule.EditDemandNone
		consumer.Report = discardDiagnostic
	}
	return consumer
}

func discardDiagnostic(rule.RuleDiagnostic) {}
