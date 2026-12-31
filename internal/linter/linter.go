package linter

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math/bits"
	"runtime"
	"slices"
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
	Cwd                  string
	CollectExecutedRules bool
	SingleThreaded       bool
	Timing               *TimingCollector
	reservation          *programReservation
	checkerFreeWorkers   int
	diagnosticCollector  *diagnosticCollector
}

// Keep checker-free lint shards large enough to amortize their goroutine,
// listener-registry, and shared-consumer overhead, scaling by BOTH file count
// and total AST syntax weight so a handful of large JS/TS files are not
// serialized onto a single core. Checker-capable Programs retain their
// checker-defined shards and do not use this heuristic.
const (
	minCheckerFreeFilesPerLintWorker  = 32
	minCheckerFreeWeightPerLintWorker = 16_000
	checkerFreeTextWeightDivisor      = 100
)

func checkerFreeFileSyntaxWeight(file *ast.SourceFile) int64 {
	if file == nil {
		return 1
	}
	return int64(max(1, file.NodeCount+len(file.Text())/checkerFreeTextWeightDivisor))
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

// astWalker holds pre-bound specialized traversal visitors for non-pattern AST
// walks, avoiding both per-file closure allocations and per-node JS/TS or
// exit-listener branches.
type astWalker struct {
	tsEnter    ast.Visitor
	jsEnter    ast.Visitor
	tsWithExit ast.Visitor
	jsWithExit ast.Visitor
}

func (w *astWalker) init(listeners *listenerRegistry) {
	w.tsEnter = listeners.visitTS
	w.jsEnter = listeners.visitJS
	w.tsWithExit = listeners.visitTSWithExit
	w.jsWithExit = listeners.visitJSWithExit
}

func (w *astWalker) walkSimple(file *ast.SourceFile, isJSFile bool, hasExitListeners bool) {
	var visitor ast.Visitor
	switch {
	case !isJSFile && !hasExitListeners:
		visitor = w.tsEnter
	case isJSFile && !hasExitListeners:
		visitor = w.jsEnter
	case !isJSFile:
		visitor = w.tsWithExit
	default:
		visitor = w.jsWithExit
	}
	file.Node.ForEachChild(visitor)
}

func (r *listenerRegistry) visitTS(node *ast.Node) bool {
	if utils.IsJSDocSyntaxNode(node) {
		return false
	}
	r.run(node.Kind, node)
	node.ForEachChild(r.walker.tsEnter)
	return false
}

func (r *listenerRegistry) visitJS(node *ast.Node) bool {
	switch node.Kind {
	case ast.KindParenthesizedExpression, ast.KindAsExpression, ast.KindSatisfiesExpression:
		if expression := utils.JSDocTypeCastExpression(node); expression != nil {
			return r.visitJS(expression)
		}
	}
	if utils.IsJSDocSyntaxNode(node) {
		return false
	}
	r.run(node.Kind, node)
	node.ForEachChild(r.walker.jsEnter)
	return false
}

func (r *listenerRegistry) visitTSWithExit(node *ast.Node) bool {
	if utils.IsJSDocSyntaxNode(node) {
		return false
	}
	r.run(node.Kind, node)
	node.ForEachChild(r.walker.tsWithExit)
	r.run(rule.ListenerOnExit(node.Kind), node)
	return false
}

func (r *listenerRegistry) visitJSWithExit(node *ast.Node) bool {
	switch node.Kind {
	case ast.KindParenthesizedExpression, ast.KindAsExpression, ast.KindSatisfiesExpression:
		if expression := utils.JSDocTypeCastExpression(node); expression != nil {
			return r.visitJSWithExit(expression)
		}
	}
	if utils.IsJSDocSyntaxNode(node) {
		return false
	}
	r.run(node.Kind, node)
	node.ForEachChild(r.walker.jsWithExit)
	r.run(rule.ListenerOnExit(node.Kind), node)
	return false
}

type listenerRegistry struct {
	mask                [listenerMaskWords]uint64
	pages               [listenerPageCount]*listenerPage
	overflow            map[ast.Kind][]func(node *ast.Node)
	overflowKinds       []ast.Kind
	walker              astWalker
	activeWords         [listenerMaskWords]uint8
	activeWordsLen      uint16
	hasPatternListeners bool
	hasExitListeners    bool
}

func newListenerRegistry() *listenerRegistry {
	r := &listenerRegistry{}
	r.walker.init(r)
	return r
}

func (r *listenerRegistry) isEmpty() bool {
	return r.activeWordsLen == 0 && len(r.overflowKinds) == 0
}

func (r *listenerRegistry) add(kind ast.Kind, listener func(node *ast.Node)) {
	idx := uint(kind)
	if idx < listenerSlotCount {
		phase := idx / uint(rule.ListenerPhaseStride)
		if phase >= 2 {
			r.hasPatternListeners = true
		}
		if phase&1 != 0 && kind != rule.ListenerOnExit(ast.KindEndOfFile) {
			r.hasExitListeners = true
		}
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
	r.hasPatternListeners = true
	r.hasExitListeners = true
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
	r.hasPatternListeners = false
	r.hasExitListeners = false
	if len(r.overflowKinds) != 0 {
		for _, kind := range r.overflowKinds {
			listeners := r.overflow[kind]
			clear(listeners)
			r.overflow[kind] = listeners[:0]
		}
		r.overflowKinds = r.overflowKinds[:0]
	}
}

// isAssignmentPatternBinary reports whether expr is a plain `=` assignment
// whose left operand (unwrapping parentheses and TS assertion/non-null
// wrappers) is a left-hand-side expression. Compound assignments (`+=`, etc.)
// and non-assignment binary operators short-circuit on the first check.
func isAssignmentPatternBinary(expr *ast.BinaryExpression) bool {
	if expr.OperatorToken == nil || expr.OperatorToken.Kind != ast.KindEqualsToken {
		return false
	}
	left := expr.Left
	for left != nil {
		switch left.Kind {
		case ast.KindParenthesizedExpression, ast.KindNonNullExpression,
			ast.KindAsExpression, ast.KindSatisfiesExpression, ast.KindTypeAssertionExpression:
			left = left.Expression()
		default:
			return ast.IsLeftHandSideExpression(left)
		}
	}
	return false
}

// wrapTimedListener attributes one listener's wall time to *duration. Keeping
// closure creation out of the rule-registration loop avoids Go 1.22+ per-iteration
// loop-variable heap allocation when timing is disabled.
func wrapTimedListener(listener func(node *ast.Node), duration *time.Duration) func(node *ast.Node) {
	return func(node *ast.Node) {
		start := time.Now()
		listener(node)
		*duration += time.Since(start)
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
	return runLintRulesInProgramWithAutofix(plan, opts, consumer, nil)
}

func runLintRulesInProgramWithAutofix(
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
	lintFile := func(
		fileIndex int,
		chk *checker.Checker,
		checkerCache *rule.CheckerCache,
		registeredListeners *listenerRegistry,
		shardConsumer rule.DiagnosticConsumer,
	) {
		filePlan := &filesToLint[fileIndex]
		file := filePlan.file
		rules := filePlan.rules.native
		fileConsumer := shardConsumer
		fileProgram := sourceProgram
		var tracker *program.ExternalReadTracker
		if slot.shouldRecord(fileIndex) {
			fileConsumer, fileProgram, tracker = slot.record.files[fileIndex].begin(shardConsumer, sourceProgram, file)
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

		// Bundle all per-file lazy runtime stores (comments, disable directives,
		// inline directives, reference index, BOM, file cache, globals, exported)
		// into one allocation. Most files never materialize any of them.
		var envSettings map[string]interface{}
		var envTypeServicesEnabled bool
		if env := filePlan.rules.environment; env != nil {
			envSettings = env.Settings
			envTypeServicesEnabled = env.TypeServicesEnabled
		}
		fileRuntime, languageOptions, globals, exported := ruleruntime.NewFileRuntime(
			file,
			sourceProgram.FS(),
			sourceProgram.Options(),
			chk,
			opts.Cwd,
			filePlan.rules.environment,
			&filePlan.rules.options,
		)
		sourceBOM := fileRuntime.BOM()
		baseContext := program.BindContext(rule.RuleContext{
			SourceFile:          file,
			Settings:            envSettings,
			LanguageOptions:     languageOptions,
			Globals:             globals,
			Exported:            exported,
			Comments:            fileRuntime.Comments(),
			Refs:                fileRuntime.Refs(),
			BOM:                 sourceBOM,
			TypeChecker:         chk,
			DisableManager:      fileRuntime.DisableManager(),
			TypeServicesEnabled: envTypeServicesEnabled && filePlan.hasTypeChecker,
		}, fileProgram).WithFileCache(fileRuntime.FileCache()).WithCheckerCache(checkerCache)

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
					listener = wrapTimedListener(listener, &ruleDurations[ruleIndex])
				}
				registeredListeners.add(kind, listener)
			}
		}

		/* convert.ts -> allowPattern:
		catch name
		variabledeclaration name
		forinstatement initializer (non-VariableDeclarationList)
		forofstatement initializer (non-VariableDeclarationList)
		(propagation) allowPattern > arrayliteralexpression elements
		(propagation) allowPattern > objectliteralexpression properties
		(propagation) allowPattern > spreadassignment,spreadelement expression
		(propagation) allowPattern > propertyassignment value (key stays normal)
		(propagation) allowPattern > ShorthandPropertyAssignment name (default initializer stays normal)
		(propagation) allowPattern > binaryexpression(with '=' operator) left (operator & right stay normal)
		rslint extension beyond typescript-estree convert.ts: propagate pattern
		context through ParenthesizedExpression, NonNullExpression, AsExpression,
		SatisfiesExpression, and TypeAssertionExpression (keeping type annotations
		on childVisitor) for leniently-parsed wrapped destructuring targets, while
		wrapped member/call targets still fall back to childVisitor via default.
		arraybindingpattern elements
		objectbindingpattern elements
		(init) binaryexpression(with '=' operator) left
		*/

		if !registeredListeners.isEmpty() {
			isJSFile := ast.IsSourceFileJS(file)
			hasExitListeners := registeredListeners.hasExitListeners
			if !registeredListeners.hasPatternListeners {
				registeredListeners.walker.walkSimple(file, isJSFile, hasExitListeners)
			} else {
				var childVisitor ast.Visitor
				var patternVisitor func(node *ast.Node)
				patternVisitor = func(node *ast.Node) {
					if node == nil {
						return
					}
					if isJSFile {
						switch node.Kind {
						case ast.KindParenthesizedExpression, ast.KindAsExpression, ast.KindSatisfiesExpression:
							if expression := utils.JSDocTypeCastExpression(node); expression != nil {
								patternVisitor(expression)
								return
							}
						}
					}
					if utils.IsJSDocSyntaxNode(node) {
						return
					}
					registeredListeners.run(node.Kind, node)
					kind := rule.ListenerOnAllowPattern(node.Kind)
					registeredListeners.run(kind, node)

					switch node.Kind {
					case ast.KindArrayLiteralExpression:
						if elements := node.AsArrayLiteralExpression().Elements; elements != nil {
							for _, element := range elements.Nodes {
								patternVisitor(element)
							}
						}
					case ast.KindObjectLiteralExpression:
						if properties := node.AsObjectLiteralExpression().Properties; properties != nil {
							for _, property := range properties.Nodes {
								patternVisitor(property)
							}
						}
					case ast.KindSpreadElement, ast.KindSpreadAssignment,
						ast.KindParenthesizedExpression, ast.KindNonNullExpression:
						patternVisitor(node.Expression())
					case ast.KindAsExpression:
						asExpr := node.AsAsExpression()
						patternVisitor(asExpr.Expression)
						if asExpr.Type != nil {
							childVisitor(asExpr.Type)
						}
					case ast.KindSatisfiesExpression:
						satExpr := node.AsSatisfiesExpression()
						patternVisitor(satExpr.Expression)
						if satExpr.Type != nil {
							childVisitor(satExpr.Type)
						}
					case ast.KindTypeAssertionExpression:
						typeAssertion := node.AsTypeAssertion()
						if typeAssertion.Type != nil {
							childVisitor(typeAssertion.Type)
						}
						patternVisitor(typeAssertion.Expression)
					case ast.KindPropertyAssignment:
						// Only the value of a pattern property is an assignment
						// target; its key and any syntax-recovery tokens stay on the
						// ordinary child path in ForEachChild order.
						initializer := node.AsPropertyAssignment().Initializer
						node.ForEachChild(func(child *ast.Node) bool {
							if child == initializer {
								patternVisitor(child)
								return false
							}
							return childVisitor(child)
						})
					case ast.KindShorthandPropertyAssignment:
						// The identifier is the assignment target, while any default
						// initializer (`{ a = expr } = x`) and syntax-recovery tokens
						// stay on the ordinary child path in ForEachChild order.
						name := node.AsShorthandPropertyAssignment().Name()
						node.ForEachChild(func(child *ast.Node) bool {
							if child == name {
								patternVisitor(child)
								return false
							}
							return childVisitor(child)
						})
					case ast.KindBinaryExpression:
						if expr := node.AsBinaryExpression(); isAssignmentPatternBinary(expr) {
							patternVisitor(expr.Left)
							childVisitor(expr.OperatorToken)
							if expr.Right != nil {
								childVisitor(expr.Right)
							}
						} else {
							node.ForEachChild(childVisitor)
						}
					default:
						node.ForEachChild(childVisitor)
					}

					if hasExitListeners {
						registeredListeners.run(rule.ListenerOnExit(kind), node)
						registeredListeners.run(rule.ListenerOnExit(node.Kind), node)
					}
				}
				childVisitor = func(node *ast.Node) bool {
					if isJSFile {
						switch node.Kind {
						case ast.KindParenthesizedExpression, ast.KindAsExpression, ast.KindSatisfiesExpression:
							if expression := utils.JSDocTypeCastExpression(node); expression != nil {
								childVisitor(expression)
								return false
							}
						}
					}
					if utils.IsJSDocSyntaxNode(node) {
						return false
					}
					registeredListeners.run(node.Kind, node)

					switch node.Kind {
					case ast.KindArrayLiteralExpression, ast.KindObjectLiteralExpression,
						ast.KindSpreadElement, ast.KindSpreadAssignment:
						kind := rule.ListenerOnNotAllowPattern(node.Kind)
						registeredListeners.run(kind, node)
						node.ForEachChild(childVisitor)
						if hasExitListeners {
							registeredListeners.run(rule.ListenerOnExit(kind), node)
						}
					case ast.KindBinaryExpression:
						if expr := node.AsBinaryExpression(); isAssignmentPatternBinary(expr) {
							patternVisitor(expr.Left)
							childVisitor(expr.OperatorToken)
							if expr.Right != nil {
								childVisitor(expr.Right)
							}
						} else {
							node.ForEachChild(childVisitor)
						}
					case ast.KindForInStatement, ast.KindForOfStatement:
						stmt := node.AsForInOrOfStatement()
						if stmt.AwaitModifier != nil {
							childVisitor(stmt.AwaitModifier)
						}
						if stmt.Initializer != nil {
							if stmt.Initializer.Kind == ast.KindVariableDeclarationList {
								childVisitor(stmt.Initializer)
							} else {
								patternVisitor(stmt.Initializer)
							}
						}
						if stmt.Expression != nil {
							childVisitor(stmt.Expression)
						}
						if stmt.Statement != nil {
							childVisitor(stmt.Statement)
						}
					default:
						node.ForEachChild(childVisitor)
					}

					if hasExitListeners {
						registeredListeners.run(rule.ListenerOnExit(node.Kind), node)
					}

					return false
				}
				file.Node.ForEachChild(childVisitor)
			}
			// Root-level EndOfFile exit listeners do not set hasExitListeners so
			// enter-only AST traversal stays on the fast path; dispatch them once
			// after ForEachChild (matching the exact order of full exit traversal,
			// since EndOfFileToken is always the final leaf child of SourceFile).
			if !hasExitListeners && file.EndOfFileToken != nil {
				registeredListeners.run(rule.ListenerOnExit(ast.KindEndOfFile), file.EndOfFileToken)
			}
		}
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
		file := filePlan.file
		if filePlan.hasTypeChecker {
			checkerFreeGeneration = false
		}
		if filePlan.rules == nil {
			continue
		}
		rules := filePlan.rules
		if rules.environment != nil && rules.environment != lastInitEnv {
			rules.environment.InitCache()
			lastInitEnv = rules.environment
		}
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
		if !filePlan.hasTypeChecker {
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
				w := checkerFreeFileSyntaxWeight(filesToLint[fileIndex].file)
				ordered[origPos] = weightedLintTask{fileIndex: fileIndex, origPos: origPos, weight: w}
				totalWeight += w
			}
			workerCount := checkerFreeLintWorkerCountByWeight(len(plainTasks), totalWeight, runtime.GOMAXPROCS(0))
			if opts.checkerFreeWorkers > 0 {
				desired := min(workerCount, opts.checkerFreeWorkers)
				workerCount = opts.reservation.claimShards(min(len(plainTasks), desired))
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
	opts.reservation.ready(len(shards))
	wg := newLintWorkGroup(opts.SingleThreaded)
	for i := range shards {
		shard := shards[i]
		hasChecker := shard.hasChecker
		shards[i] = lintShard{}
		wg.Queue(func() {
			defer opts.reservation.done()
			registeredListeners := newListenerRegistry()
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
						lintFile(item.fileIndex, nil, nil, registeredListeners, shardConsumer)
						if end := len(shardBuf.batch); end > start {
							pool.perTask[item.origPos] = shardBuf.batch[start:end:end]
						}
					} else {
						lintFile(item.fileIndex, nil, nil, registeredListeners, shardConsumer)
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
			if hasChecker {
				shardFile := filesToLint[shard.files[0]].file
				var done func()
				chk, done = sourceProgram.TypeCheckerForFileExclusive(ctx, shardFile)
				checkerCache = rule.NewCheckerCache(chk)
				defer func() {
					checkerCache = nil
					chk = nil
					done()
					if sourceProgram.ReclaimNativeShardChecker(shardFile) {
						opts.reservation.releaseReclaimedChecker()
					}
				}()
			}
			for _, fileIndex := range shard.files {
				lintFile(fileIndex, chk, checkerCache, registeredListeners, shardConsumer)
			}
		})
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
