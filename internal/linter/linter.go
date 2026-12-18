package linter

import (
	"context"
	"errors"
	"fmt"
	"math/bits"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule/ruleruntime"
	"github.com/web-infra-dev/rslint/internal/utils"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
)

var (
	errNilProgram                    = errors.New("linter: Program must not be nil")
	errInvalidProgram                = errors.New("linter: Program must be created by internal/program")
	errTypeCheckOnlyProgramsWithPlan = errors.New("linter: TypeCheckOnlyPrograms must be nil when LintPlan is provided")
)

func validateProgram(sourceProgram *program.Program) error {
	if sourceProgram == nil {
		return errNilProgram
	}
	if !sourceProgram.IsValid() {
		return errInvalidProgram
	}
	return nil
}

func validatePrograms(sourcePrograms []*program.Program) error {
	for _, sourceProgram := range sourcePrograms {
		if err := validateProgram(sourceProgram); err != nil {
			return err
		}
	}
	return nil
}

// programRunOptions contains the run-scoped sinks and scheduling knobs that do
// not change a prepared plan's meaning.
type programRunOptions struct {
	Cwd                        string
	CollectExecutedRules       bool
	SingleThreaded             bool
	Timing                     *TimingCollector
	reservation                *programReservation
	retainedCheckerReservation *programReservation
	checkerFreeWorkers         int
	elasticDecisionSet         bool
	elasticEnabled             bool
	elasticSerialOnly          bool
	usesTypedPlugin            bool
	sharedPool                 bool
	perExtraCheckerWeight      int
	poolID                     int
	fallbackChargedPools       []bool
}

// Keep checker-free lint shards large enough to amortize their goroutine,
// listener-registry, and shared-consumer overhead. Checker-capable Programs
// retain their checker-defined shards and do not use this heuristic.
const minCheckerFreeFilesPerLintWorker = 128

func checkerFreeLintWorkerCount(fileCount int, maxWorkers int) int {
	if fileCount <= 0 || maxWorkers <= 0 {
		return 0
	}
	return max(1, min(maxWorkers, fileCount/minCheckerFreeFilesPerLintWorker))
}

type lintShard struct {
	checker *checker.Checker
	files   []int
}

type programLintResult struct {
	lintedFileCount int32
	executedRules   map[string]struct{}
}

const (
	listenerSlotCount = rule.ListenerSlotCount
	listenerMaskWords = (listenerSlotCount + 63) / 64

	// 16 slice headers per page = 384 B on 64-bit platforms, landing on an exact
	// Go <=512 B no-malloc-header size class while keeping the top-level page
	// directory compact enough (~2 KiB total struct) for stack allocation.
	listenerPageShift = 4
	listenerPageSize  = 1 << listenerPageShift
	listenerPageMask  = listenerPageSize - 1
	listenerPageCount = (listenerSlotCount + listenerPageSize - 1) >> listenerPageShift
)

type listenerPage [listenerPageSize][]func(node *ast.Node)

type listenerRegistry struct {
	mask           [listenerMaskWords]uint64
	pages          [listenerPageCount]*listenerPage
	overflow       map[ast.Kind][]func(node *ast.Node)
	overflowKinds  []ast.Kind
	activeWordsLen int
	activeWords    [listenerMaskWords]uint8
}

func newListenerRegistry() *listenerRegistry {
	return &listenerRegistry{}
}

func (r *listenerRegistry) add(kind ast.Kind, listener func(node *ast.Node)) {
	idx := uint(kind)
	if idx < listenerSlotCount {
		pageIdx := idx >> listenerPageShift
		page := r.pages[pageIdx]
		if page == nil {
			page = new(listenerPage)
			r.pages[pageIdx] = page
		}
		word := idx >> 6
		old := r.mask[word]
		if old == 0 {
			r.activeWords[r.activeWordsLen] = uint8(word)
			r.activeWordsLen++
		}
		r.mask[word] = old | (uint64(1) << (idx & 63))
		slot := idx & listenerPageMask
		page[slot] = append(page[slot], listener)
		return
	}
	r.addOverflow(kind, listener)
}

func (r *listenerRegistry) addOverflow(kind ast.Kind, listener func(node *ast.Node)) {
	if r.overflow == nil {
		r.overflow = make(map[ast.Kind][]func(node *ast.Node))
	}
	listeners := r.overflow[kind]
	if len(listeners) == 0 {
		r.overflowKinds = append(r.overflowKinds, kind)
	}
	r.overflow[kind] = append(listeners, listener)
}

func (r *listenerRegistry) listeners(kind ast.Kind) []func(node *ast.Node) {
	idx := uint(kind)
	if idx < listenerSlotCount {
		if r.mask[idx>>6]&(uint64(1)<<(idx&63)) == 0 {
			return nil
		}
		return r.pages[idx>>listenerPageShift][idx&listenerPageMask]
	}
	if r.overflow == nil {
		return nil
	}
	return r.overflow[kind]
}

func (r *listenerRegistry) run(kind ast.Kind, node *ast.Node) {
	idx := uint(kind)
	if idx < listenerSlotCount {
		if r.mask[idx>>6]&(uint64(1)<<(idx&63)) == 0 {
			return
		}
		for _, listener := range r.pages[idx>>listenerPageShift][idx&listenerPageMask] {
			listener(node)
		}
		return
	}
	if r.overflow != nil {
		for _, listener := range r.overflow[kind] {
			listener(node)
		}
	}
}

// reset releases every listener closure from the completed file while
// retaining allocated pages and slice capacities for the next file in the same
// checker-shard task.
func (r *listenerRegistry) reset() {
	for _, word := range r.activeWords[:r.activeWordsLen] {
		active := r.mask[word]
		r.mask[word] = 0
		baseIdx := uint(word) << 6
		for active != 0 {
			idx := baseIdx + uint(bits.TrailingZeros64(active)&63)
			if idx < listenerSlotCount {
				page := r.pages[idx>>listenerPageShift]
				slot := idx & listenerPageMask
				listeners := page[slot]
				clear(listeners)
				page[slot] = listeners[:0]
			}
			active &= active - 1
		}
	}
	r.activeWordsLen = 0
	if len(r.overflowKinds) != 0 {
		for _, kind := range r.overflowKinds {
			listeners := r.overflow[kind]
			clear(listeners)
			r.overflow[kind] = listeners[:0]
		}
		r.overflowKinds = r.overflowKinds[:0]
	}
}

// runLintRulesInProgram executes the files and rules already frozen for one
// Program. It does not perform target discovery, filtering, or rule resolution.
//
// Unless SingleThreaded is set, files are linted in parallel shards — one
// task per pool checker, each task owning its checker exclusively and
// processing the files associated to it (see the sharding comment in the
// function body for the invariants this preserves).
//
// This project executor is shared by lintExecution and LintSingleFile.
// Program-wide type checking is a separate phase coordinated by lintExecution.
// consumer is passed separately because edit demand belongs to the reporting
// pass, not to the immutable plan or the Program itself.
func runLintRulesInProgram(plan *programLintPlan, opts programRunOptions, consumer rule.DiagnosticConsumer) programLintResult {
	return runLintRulesInProgramWithAutofix(context.Background(), plan, opts, consumer, nil)
}

func runLintRulesInProgramWithAutofix(
	ctx context.Context,
	plan *programLintPlan,
	opts programRunOptions,
	consumer rule.DiagnosticConsumer,
	slot *autofixProgramSlot,
) programLintResult {
	if plan == nil || !plan.program.IsValid() {
		return programLintResult{}
	}
	filesToLint := plan.files
	sourceProgram := plan.program

	result := programLintResult{lintedFileCount: int32(len(filesToLint))}

	// Early-out: if this Program has no selected lint targets, do not pay the
	// cost of acquiring a TypeChecker (which forces program binding and is
	// non-trivial when the checker hasn't been created yet).
	if result.lintedFileCount == 0 {
		return result
	}

	// lintFile lints one file with its already-resolved rules and checker. Its
	// comments, DisableManager, and rule contexts are per-file. The listener
	// registry belongs to the calling checker-shard task and is empty on entry;
	// reset clears all captured per-file state before the next serial file.
	lintFile := func(fileIndex int, chk *checker.Checker, registeredListeners *listenerRegistry) {
		filePlan := &filesToLint[fileIndex]
		file := filePlan.file
		rules := filePlan.rules.native
		fileConsumer := consumer
		fileProgram := sourceProgram
		var tracker *program.ExternalReadTracker
		if slot.shouldRecord(fileIndex) {
			fileConsumer, fileProgram, tracker = slot.record.files[fileIndex].begin(consumer, sourceProgram, file)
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

		// One lazy store is shared by directives, inline globals, and every
		// comment-aware rule in this file. Most files never materialize it.
		comments := ruleruntime.NewCommentStore(file)

		// Directive parsing is itself lazy and only runs when a rule reports.
		disableManager := ruleruntime.NewDisableManager(file, comments)

		// A cheap source-text check inside each parser avoids asking the store
		// for all comments unless that inline directive is possible.
		inlineGlobals, inlineGlobalDeclarations := ruleruntime.ParseInlineGlobals(file, comments)
		inlineExported, inlineExportedDeclarations := ruleruntime.ParseInlineExported(file, comments)
		var environment rule.RuleEnvironment
		if filePlan.rules.environment != nil {
			environment = *filePlan.rules.environment
		}

		// Resolve immutable language initialization once per file. Globals and
		// RefStore receive their own concrete data and never inspect the current
		// selection input (the file extension) themselves.
		globalsInit, refsInit, languageOptions := ruleruntime.ResolveLanguageDefaults(file.FileName().AsString(), environment.LanguageOptions)

		fileChecker := chk

		// One lazy reference index shared by every rule in this file; most
		// files never materialize it. fileChecker is passed as a fallback for
		// identifiers the binder scope walk can't resolve (declared outside
		// this file); nil there just disables the fallback.
		refs := ruleruntime.NewRefStore(file, sourceProgram.Options(), fileChecker, refsInit)

		// One lazy byte-order-mark answer shared by every rule in this file.
		// The mark is gone from the text by the time the file is parsed, so
		// answering means going back to whatever produced that text; a file no
		// rule asks about never does.
		sourceBOM := ruleruntime.NewSourceBOM(sourceProgram.FS(), file.FileName().AsString())
		fileCache := rule.NewFileCacheWithEnvironment(opts.Cwd, filePlan.rules.environment)
		fileCache.Options = &filePlan.rules.options
		baseContext := program.BindContext(rule.RuleContext{
			SourceFile:          file,
			Settings:            environment.Settings,
			LanguageOptions:     languageOptions,
			Globals:             rule.NewGlobals(languageOptions, globalsInit, environment.Globals, inlineGlobals, inlineGlobalDeclarations),
			Exported:            rule.NewExported(inlineExported, inlineExportedDeclarations),
			Comments:            comments,
			Refs:                refs,
			BOM:                 sourceBOM,
			TypeChecker:         fileChecker,
			DisableManager:      disableManager,
			TypeServicesEnabled: environment.TypeServicesEnabled && filePlan.hasTypeChecker,
		}, fileProgram).WithFileCache(fileCache)

		for ruleIndex, r := range rules {
			ctx := baseContext
			ctx = ctx.WithDiagnosticConsumer(
				r.Name,
				r.Severity,
				fileConsumer,
			)

			var runStart time.Time
			if ruleDurations != nil {
				runStart = time.Now()
			}
			ruleListeners := r.Run(ctx)
			if ruleDurations != nil {
				ruleDurations[ruleIndex] += time.Since(runStart)
			}

			for kind, listener := range ruleListeners {
				if ruleDurations != nil {
					inner := listener
					listener = func(node *ast.Node) {
						start := time.Now()
						inner(node)
						ruleDurations[ruleIndex] += time.Since(start)
					}
				}
				registeredListeners.add(kind, listener)
			}
		}

		/* convert.ts -> allowPattern:
		catch name
		variabledeclaration name
		forinstatement initializer
		forofstatement initializer
		(propagation) allowPattern > arrayliteralexpression elements
		(propagation) allowPattern > objectliteralexpression properties
		(propagation) allowPattern > spreadassignment,spreadelement expression
		(propagation) allowPattern > propertyassignment value
		arraybindingpattern elements
		objectbindingpattern elements
		(init) binaryexpression(with '=' operator') left
		*/

		var childVisitor ast.Visitor
		var patternVisitor func(node *ast.Node)
		patternVisitor = func(node *ast.Node) {
			if expression := utils.JSDocTypeCastExpression(node); expression != nil {
				patternVisitor(expression)
				return
			}
			if utils.IsJSDocSyntaxNode(node) {
				return
			}
			registeredListeners.run(node.Kind, node)
			kind := rule.ListenerOnAllowPattern(node.Kind)
			registeredListeners.run(kind, node)

			switch node.Kind {
			case ast.KindArrayLiteralExpression:
				for _, element := range node.AsArrayLiteralExpression().Elements.Nodes {
					patternVisitor(element)
				}
			case ast.KindObjectLiteralExpression:
				for _, property := range node.AsObjectLiteralExpression().Properties.Nodes {
					patternVisitor(property)
				}
			case ast.KindSpreadElement, ast.KindSpreadAssignment:
				patternVisitor(node.Expression())
			case ast.KindPropertyAssignment:
				// Only the value of a pattern property is an assignment
				// target; its key stays an ordinary expression (a computed one
				// is even evaluated as such). ESTree visits that key like any
				// other child, so visit it through the normal path before
				// propagating pattern context to the initializer.
				if name := node.Name(); name != nil {
					childVisitor(name)
				}
				patternVisitor(node.Initializer())
			default:
				node.ForEachChild(childVisitor)
			}

			registeredListeners.run(rule.ListenerOnExit(kind), node)
			registeredListeners.run(rule.ListenerOnExit(node.Kind), node)
		}
		childVisitor = func(node *ast.Node) bool {
			if expression := utils.JSDocTypeCastExpression(node); expression != nil {
				childVisitor(expression)
				return false
			}
			if utils.IsJSDocSyntaxNode(node) {
				return false
			}
			registeredListeners.run(node.Kind, node)

			switch node.Kind {
			case ast.KindArrayLiteralExpression, ast.KindObjectLiteralExpression:
				kind := rule.ListenerOnNotAllowPattern(node.Kind)
				registeredListeners.run(kind, node)
				node.ForEachChild(childVisitor)
				registeredListeners.run(rule.ListenerOnExit(kind), node)
			default:
				if ast.IsAssignmentExpression(node, true) {
					expr := node.AsBinaryExpression()
					patternVisitor(expr.Left)
					childVisitor(expr.OperatorToken)
					childVisitor(expr.Right)
				} else {
					node.ForEachChild(childVisitor)
				}
			}

			registeredListeners.run(rule.ListenerOnExit(node.Kind), node)

			return false
		}
		file.Node.ForEachChild(childVisitor)
		if tracker != nil {
			slot.finishFile(fileIndex, sourceBOM, tracker)
		}
		if opts.Timing != nil {
			opts.Timing.addFile(file.FileName().AsString(), rules, ruleDurations)
		}
		registeredListeners.reset()
	}

	// Phase 1 parallelism is per-file within the program: files are grouped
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
	// The LSP project pool builds its file association dynamically on first
	// GetChecker instead of precomputing index%N — with this loop's
	// acquire/release probing, a fresh project pool associates every file
	// to the first checker, so the grouping collapses to a single group
	// (no intra-program parallelism on that path; today it is only reached
	// via LintSingleFile, where one file means one group anyway).
	// Correctness never depends on the grouping: each task only uses the
	// checker it acquired exclusively for its own shard.
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		opts.reservation.ready(0)
		return result
	}
	var plainIndices []int
	var typedIndices []int
	checkerFreeGeneration := true
	for fileIndex := range filesToLint {
		filePlan := &filesToLint[fileIndex]
		file := filePlan.file
		if filePlan.hasTypeChecker {
			checkerFreeGeneration = false
		}
		if filePlan.rules == nil {
			continue
		}
		rules := filePlan.rules
		if opts.CollectExecutedRules {
			if result.executedRules == nil {
				result.executedRules = make(map[string]struct{}, len(rules.all))
			}
			for _, configuredRule := range rules.all {
				result.executedRules[configuredRule.Name] = struct{}{}
			}
		}
		if len(rules.native) == 0 {
			continue
		}
		if slot != nil && fileIndex < len(slot.reusableFiles) {
			if reusable := slot.reusableFiles[fileIndex]; reusable != nil {
				for _, cached := range reusable.diagnostics {
					consumer.Report(cached.materialize(file))
				}
				rec := &slot.record.files[fileIndex]
				rec.bomObserved = reusable.bomObserved
				rec.hadBOM = reusable.hadBOM
				rec.diagnostics = reusable.diagnostics
				continue
			}
		}
		if !filePlan.hasTypeChecker {
			plainIndices = append(plainIndices, fileIndex)
			continue
		}
		typedIndices = append(typedIndices, fileIndex)
	}

	if opts.elasticEnabled &&
		!opts.SingleThreaded &&
		len(typedIndices) > 0 &&
		sourceProgram.HasReclaimableCheckerPool() {
		typedFiles := make([]*ast.SourceFile, len(typedIndices))
		for pos, fileIndex := range typedIndices {
			typedFiles[pos] = filesToLint[fileIndex].file
		}
		extraWeight := opts.perExtraCheckerWeight
		if extraWeight <= 0 {
			extraWeight = extraCheckerMemoryWeight(max(loadedProgramWeightFiles(sourceProgram), len(filesToLint)))
		}
		var tryClaim func(burst bool) (program.ElasticHelperClaim, bool)
		var onRetainedChecker func() func()
		var acquireRetainedChecker func(context.Context) (func(), bool)
		soloBudget := 0
		maxCheckers := 0
		maxWorkers := max(1, runtime.GOMAXPROCS(0))
		canSpawnHelpers := !opts.elasticSerialOnly && maxWorkers > 1 && (opts.reservation == nil || opts.reservation.admission.limit > 1)
		retainedRes := opts.reservation
		if retainedRes == nil {
			retainedRes = opts.retainedCheckerReservation
		}
		if retainedRes != nil {
			acquireRetainedChecker = func(waitCtx context.Context) (func(), bool) {
				return retainedRes.acquireRetainedChecker(waitCtx, extraWeight)
			}
		}
		if !canSpawnHelpers {
			maxCheckers = 1
		} else if opts.reservation != nil {
			tryClaim = func(burst bool) (program.ElasticHelperClaim, bool) {
				return opts.reservation.claimElasticChecker(extraWeight, burst)
			}
			soloBudget = opts.reservation.admission.soloExtraMemBudget
		} else {
			memLimit := hostMemoryLimit()
			soloBudget = soloExtraCheckerMemoryBudget(memLimit)
			soloLimiter := newSoloElasticLimiter(
				maxWorkers,
				soloBudget,
				memLimit,
			)
			tryClaim = func(burst bool) (program.ElasticHelperClaim, bool) {
				return soloLimiter.tryClaim(extraWeight, burst)
			}
			if acquireRetainedChecker == nil {
				onRetainedChecker = func() func() {
					return soloLimiter.chargeRetainedChecker(extraWeight)
				}
			}
		}
		burstCap := 0
		if canSpawnHelpers {
			burstCap = burstCapForHost(maxWorkers, soloBudget)
		}
		started := false
		releasePrimary := sync.OnceFunc(func() {
			opts.reservation.done()
		})
		onPrimaryDone := func() {
			opts.reservation.markPrimaryDone()
			if len(plainIndices) == 0 {
				releasePrimary()
			}
		}
		handled := func() bool {
			defer func() {
				if started {
					releasePrimary()
				}
			}()
			if !sourceProgram.RunElasticNativeLint(
				ctx,
				typedFiles,
				program.ElasticNativeLintOptions{
					MaxCheckers:            maxCheckers,
					AdaptiveBurstCap:       burstCap,
					TryClaim:               tryClaim,
					OnRetainedChecker:      onRetainedChecker,
					AcquireRetainedChecker: acquireRetainedChecker,
					OnStarted: func() {
						started = true
						opts.reservation.readyElastic()
					},
					OnRampUpDone:   opts.reservation.releaseReservedElasticMem,
					OnPrimaryDone:  onPrimaryDone,
					OnWorkProgress: opts.reservation.setRemainingWork,
					OnWantedShards: opts.reservation.setMaxWantedShards,
				},
				func() func(pos int, chk *checker.Checker) {
					registeredListeners := newListenerRegistry()
					return func(pos int, chk *checker.Checker) {
						lintFile(typedIndices[pos], chk, registeredListeners)
					}
				},
			) {
				return false
			}
			// Lint any plain (checker-free) files after RunElasticNativeLint
			// releases primarySlot.mu and isolatedDeclMu.RLock(), avoiding AB-BA
			// deadlocks on program.Cached UMD default-lib lookups. When many
			// plain files remain on a multi-core host, fan them out across
			// available CPU shards without leaking or double-releasing primary.
			if len(plainIndices) > 0 && (ctx == nil || ctx.Err() == nil) {
				workerCount := 1
				extra := 0
				var releasedExtra atomic.Int32
				if !opts.SingleThreaded && !opts.elasticSerialOnly && len(plainIndices) > 1 {
					desired := checkerFreeLintWorkerCount(len(plainIndices), runtime.GOMAXPROCS(0))
					if desired > 1 {
						if opts.reservation != nil {
							workerCount = min(len(plainIndices), opts.reservation.claimShards(min(len(plainIndices), desired)))
							if workerCount > 1 {
								extra = workerCount - 1
								defer func() {
									for rem := extra - int(releasedExtra.Load()); rem > 0; rem-- {
										opts.reservation.done()
									}
								}()
							}
						} else {
							workerCount = min(len(plainIndices), desired)
						}
					}
				}
				if workerCount <= 1 {
					registeredListeners := newListenerRegistry()
					for _, fileIndex := range plainIndices {
						if ctx.Err() != nil {
							break
						}
						lintFile(fileIndex, nil, registeredListeners)
					}
				} else {
					plainWG := newLintWorkGroup(false)
					for w := range workerCount {
						start := (w * len(plainIndices)) / workerCount
						end := ((w + 1) * len(plainIndices)) / workerCount
						if start >= end {
							continue
						}
						chunk := plainIndices[start:end]
						releaseShard := w > 0 && extra > 0
						plainWG.Queue(func() {
							if releaseShard {
								defer func() {
									releasedExtra.Add(1)
									opts.reservation.done()
								}()
							}
							registeredListeners := newListenerRegistry()
							for _, fileIndex := range chunk {
								if ctx.Err() != nil {
									break
								}
								lintFile(fileIndex, nil, registeredListeners)
							}
						})
					}
					plainWG.RunAndWait()
				}
			}
			return true
		}()
		if handled {
			return result
		}
		if ctx.Err() != nil {
			opts.reservation.ready(0)
			return result
		}
	}
	checkerGroups := make(map[*checker.Checker][]int)
	if len(plainIndices) > 0 {
		checkerGroups[nil] = plainIndices
	}
	for _, fileIndex := range typedIndices {
		if ctx.Err() != nil {
			opts.reservation.ready(0)
			return result
		}
		chk, release := sourceProgram.TypeCheckerForFile(ctx, filesToLint[fileIndex].file)
		release()
		if ctx.Err() != nil {
			opts.reservation.ready(0)
			return result
		}
		checkerGroups[chk] = append(checkerGroups[chk], fileIndex)
	}

	shards := make([]lintShard, 0, len(checkerGroups))
	for chk, tasks := range checkerGroups {
		// A source generation with no checker capability has no checker-owned
		// shard topology. Its files are independent, so split the nil-checker
		// group.
		if chk == nil && checkerFreeGeneration && !opts.SingleThreaded && !opts.elasticSerialOnly && len(tasks) > 1 {
			workerCount := checkerFreeLintWorkerCount(len(tasks), runtime.GOMAXPROCS(0))
			if opts.checkerFreeWorkers > 0 {
				workerCount = opts.reservation.claimShards(min(len(tasks), opts.checkerFreeWorkers))
			}
			if workerCount < 2 {
				shards = append(shards, lintShard{files: tasks})
				continue
			}
			chunkSize := (len(tasks) + workerCount - 1) / workerCount
			for worker := range workerCount {
				start := worker * chunkSize
				end := min(start+chunkSize, len(tasks))
				if start < end {
					shards = append(shards, lintShard{files: tasks[start:end]})
				}
			}
			continue
		}
		shards = append(shards, lintShard{checker: chk, files: tasks})
	}
	if opts.elasticEnabled && (opts.reservation != nil || opts.retainedCheckerReservation != nil) {
		// Elastic mode was skipped (for example plugin-only or plain-only loads)
		// or fell back to static sharding (for example a concurrently
		// initialized checker pool). Gate the static checker memory and shard
		// increase against the admission budget before launching static shards.
		typedCheckers := len(checkerGroups)
		if _, hasPlain := checkerGroups[nil]; hasPlain {
			typedCheckers--
		}
		liveCheckers := typedCheckers
		if sourceProgram.HasReclaimableCheckerPool() && !sourceProgram.CanRunElasticNativeLint() {
			liveCheckers = max(liveCheckers, sourceProgram.ConfiguredCheckerCount())
		}
		// Every active elastic Program (both single-Program and grouped serial
		// loads) already accounts for its 1 primary checker slot in admission;
		// falling back to liveCheckers static checkers adds liveCheckers - 1
		// (charged at most once per distinct Program pool within a grouped load).
		neededExtraWeight := 0
		alreadyChargedFallback := false
		if opts.poolID >= 0 && opts.poolID < len(opts.fallbackChargedPools) {
			alreadyChargedFallback = opts.fallbackChargedPools[opts.poolID]
		}
		if liveCheckers > 1 && !alreadyChargedFallback {
			extraWeight := opts.perExtraCheckerWeight
			if extraWeight <= 0 {
				extraWeight = extraCheckerMemoryWeight(max(loadedProgramWeightFiles(sourceProgram), len(filesToLint)))
			}
			neededExtraWeight = (liveCheckers - 1) * extraWeight
		}
		shrinkableExtra := 0
		if neededExtraWeight > 0 && sourceProgram.HasReclaimableCheckerPool() && !opts.sharedPool && (!opts.elasticDecisionSet || opts.usesTypedPlugin) {
			shrinkableExtra = neededExtraWeight
		}
		if opts.reservation != nil {
			if err := opts.reservation.acquireStaticFallbackWithShrinkable(ctx, neededExtraWeight, shrinkableExtra, len(shards)); err != nil {
				return result
			}
		} else {
			restoreShards, err := opts.retainedCheckerReservation.acquireGroupedStaticFallback(ctx, neededExtraWeight, shrinkableExtra, len(shards))
			if err != nil {
				return result
			}
			if neededExtraWeight > 0 && opts.poolID >= 0 && opts.poolID < len(opts.fallbackChargedPools) {
				opts.fallbackChargedPools[opts.poolID] = true
			}
			defer restoreShards()
		}
	} else {
		opts.reservation.ready(len(shards))
	}
	wg := newLintWorkGroup(opts.SingleThreaded)
	for _, shard := range shards {
		wg.Queue(func() {
			defer opts.reservation.done()
			if ctx.Err() != nil {
				return
			}
			registeredListeners := newListenerRegistry()
			chk := shard.checker
			if chk != nil {
				var done func()
				chk, done = sourceProgram.TypeCheckerForFileExclusive(ctx, filesToLint[shard.files[0]].file)
				defer done()
				if chk == nil || ctx.Err() != nil {
					return
				}
			}
			for _, fileIndex := range shard.files {
				if ctx.Err() != nil {
					return
				}
				lintFile(fileIndex, chk, registeredListeners)
			}
		})
	}
	wg.RunAndWait()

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

// LintSingleFile runs lint rules against one already selected file in one
// Program. The caller owns target selection and syntactic diagnostics; this
// pass does not apply path exclusions or run type-check. A non-empty request
// whose File is absent from Program violates the exact-file contract and
// panics.
func LintSingleFile(opts LintSingleFileOptions) {
	if !opts.Consumer.Demand.IsValid() {
		panic("linter: invalid native edit demand")
	}
	consumer := normalizeDiagnosticConsumer(opts.Consumer)
	getRulesForFile := opts.GetRulesForFile
	if getRulesForFile == nil {
		return
	}
	if err := validateProgram(opts.Program); err != nil {
		panic(err)
	}
	file := opts.Program.GetSourceFile(opts.File)
	if file == nil {
		panic(fmt.Errorf("%w: %q", errTargetNotInProgram, opts.File))
	}
	if !opts.HasTypeInfo {
		base := getRulesForFile
		getRulesForFile = func(file *ast.SourceFile) []rule.ConfiguredRule {
			return rule.FilterNonTypeAwareRules(base(file))
		}
	}
	plan, err := prepareProgramLintPlanForFiles(programRulePlanOptions{
		Program:         opts.Program,
		SkipSyntaxCheck: true,
		GetRulesForFile: getRulesForFile,
	}, []*ast.SourceFile{file})
	if err != nil {
		panic(err)
	}
	runLintRulesInProgram(&plan, programRunOptions{
		Cwd: opts.Cwd,
		// A single file is a single shard — run it on the calling goroutine
		// instead of scheduling a background task.
		SingleThreaded: true,
	}, consumer)
}

func normalizeDiagnosticConsumer(consumer rule.DiagnosticConsumer) rule.DiagnosticConsumer {
	if consumer.Report == nil {
		consumer.Demand = rule.EditDemandNone
		consumer.Report = discardDiagnostic
	}
	return consumer
}

func discardDiagnostic(rule.RuleDiagnostic) {}
