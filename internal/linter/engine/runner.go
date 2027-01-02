package engine

import (
	"context"
	"fmt"
	"math/bits"
	"time"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule/ruleruntime"
	"github.com/web-infra-dev/rslint/internal/utils"
)

const (
	listenerSlotCount = rule.ListenerSlotCount
	listenerMaskWords = (listenerSlotCount + 63) / 64

	// 16 slice headers per page = 384 B on 64-bit platforms, landing on an exact
	// Go <=512 B no-malloc-header size class while keeping the top-level page
	// directory compact (<1 KiB total struct) for L1-cache locality.
	listenerPageShift = 4
	listenerPageSize  = 1 << listenerPageShift
	listenerPageMask  = listenerPageSize - 1
	listenerPageCount = (listenerSlotCount + listenerPageSize - 1) >> listenerPageShift
)

type listenerPage [listenerPageSize][]func(node *ast.Node)

// astWalker holds pre-bound specialized traversal visitors for AST walks,
// avoiding both per-file closure allocations and per-node JS/TS or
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

func (w *astWalker) walk(file *ast.SourceFile, isJSFile bool, hasExitListeners bool) {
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
	if idx := uint(node.Kind); idx < listenerSlotCount {
		if r.mask[idx>>6]&(uint64(1)<<(idx&63)) != 0 {
			for _, listener := range r.pages[idx>>listenerPageShift][idx&listenerPageMask] {
				listener(node)
			}
		}
	} else if r.overflow != nil {
		r.run(node.Kind, node)
	}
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
	if idx := uint(node.Kind); idx < listenerSlotCount {
		if r.mask[idx>>6]&(uint64(1)<<(idx&63)) != 0 {
			for _, listener := range r.pages[idx>>listenerPageShift][idx&listenerPageMask] {
				listener(node)
			}
		}
	} else if r.overflow != nil {
		r.run(node.Kind, node)
	}
	node.ForEachChild(r.walker.jsEnter)
	return false
}

func (r *listenerRegistry) visitTSWithExit(node *ast.Node) bool {
	if utils.IsJSDocSyntaxNode(node) {
		return false
	}
	if idx := uint(node.Kind); idx < listenerSlotCount {
		if r.mask[idx>>6]&(uint64(1)<<(idx&63)) != 0 {
			for _, listener := range r.pages[idx>>listenerPageShift][idx&listenerPageMask] {
				listener(node)
			}
		}
	} else if r.overflow != nil {
		r.run(node.Kind, node)
	}
	node.ForEachChild(r.walker.tsWithExit)
	exitKind := rule.ListenerOnExit(node.Kind)
	if idx := uint(exitKind); idx < listenerSlotCount {
		if r.mask[idx>>6]&(uint64(1)<<(idx&63)) != 0 {
			for _, listener := range r.pages[idx>>listenerPageShift][idx&listenerPageMask] {
				listener(node)
			}
		}
	} else if r.overflow != nil {
		r.run(exitKind, node)
	}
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
	if idx := uint(node.Kind); idx < listenerSlotCount {
		if r.mask[idx>>6]&(uint64(1)<<(idx&63)) != 0 {
			for _, listener := range r.pages[idx>>listenerPageShift][idx&listenerPageMask] {
				listener(node)
			}
		}
	} else if r.overflow != nil {
		r.run(node.Kind, node)
	}
	node.ForEachChild(r.walker.jsWithExit)
	exitKind := rule.ListenerOnExit(node.Kind)
	if idx := uint(exitKind); idx < listenerSlotCount {
		if r.mask[idx>>6]&(uint64(1)<<(idx&63)) != 0 {
			for _, listener := range r.pages[idx>>listenerPageShift][idx&listenerPageMask] {
				listener(node)
			}
		}
	} else if r.overflow != nil {
		r.run(exitKind, node)
	}
	return false
}

type listenerRegistry struct {
	mask             [listenerMaskWords]uint64
	pages            [listenerPageCount]*listenerPage
	overflow         map[ast.Kind][]func(node *ast.Node)
	overflowKinds    []ast.Kind
	walker           astWalker
	activeWords      [listenerMaskWords]uint8
	activeWordsLen   uint16
	hasExitListeners bool
}

var (
	eofEnterKind = ast.KindEndOfFile
	eofEnterWord = uint8(uint(eofEnterKind) >> 6)
	eofEnterBit  = uint64(1) << (uint(eofEnterKind) & 63)
	eofExitKind  = rule.ListenerOnExit(ast.KindEndOfFile)
	eofExitWord  = uint8(uint(eofExitKind) >> 6)
	eofExitBit   = uint64(1) << (uint(eofExitKind) & 63)
)

func (r *listenerRegistry) isEmpty() bool {
	return r.activeWordsLen == 0 && len(r.overflowKinds) == 0
}

func (r *listenerRegistry) isOnlyEOF() bool {
	if r.activeWordsLen == 0 || r.activeWordsLen > 2 || len(r.overflowKinds) != 0 {
		return false
	}
	for _, word := range r.activeWords[:r.activeWordsLen] {
		var allowed uint64
		if word == eofEnterWord {
			allowed |= eofEnterBit
		}
		if word == eofExitWord {
			allowed |= eofExitBit
		}
		if r.mask[word]&^allowed != 0 {
			return false
		}
	}
	return true
}

func (r *listenerRegistry) add(kind ast.Kind, listener func(node *ast.Node)) {
	idx := uint(kind)
	if idx < listenerSlotCount {
		if idx >= uint(rule.ListenerPhaseStride) && kind != eofExitKind {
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

// noCopy may be added to structs which must not be copied after first use
// (caught statically by go vet's lock-copy analyzer).
type noCopy struct{}

func (*noCopy) Lock()   {}
func (*noCopy) Unlock() {}

// FileRunner executes native Go lint rules against one file at a time,
// reusing its internal paged listener registry across sequential files in the
// same worker or shard. The zero value is ready for use; FileRunner is not
// safe for concurrent use and must not be copied by value after first use.
type FileRunner struct {
	noCopy    noCopy
	listeners listenerRegistry
}

// NewFileRunner allocates a reusable single-goroutine FileRunner.
func NewFileRunner() *FileRunner {
	r := &FileRunner{}
	r.listeners.walker.init(&r.listeners)
	return r
}

// LintFile runs all native rules in opts.Rules against opts.SourceFile in a
// single AST DFS pass, resets r before returning (including on panic), and
// returns the file's lazy SourceBOM handle (or nil when opts.SourceFile is nil
// or opts.Rules has no native rules) so callers can inspect whether any rule
// observed the BOM.
//
// Panics with ErrInvalidEditDemand when opts.Consumer.Demand is invalid, or
// with a descriptive error if opts.RuleDurations is non-nil with a length
// different from len(opts.Rules.Native) when native rules execute.
func (r *FileRunner) LintFile(opts LintFileOptions) *rule.SourceBOM {
	if !opts.Consumer.Demand.IsValid() {
		panic(ErrInvalidEditDemand)
	}
	if opts.SourceFile == nil || opts.Rules == nil || len(opts.Rules.Native) == 0 {
		return nil
	}
	rules := opts.Rules.Native
	if opts.RuleDurations != nil && len(opts.RuleDurations) != len(rules) {
		panic(fmt.Errorf("linter: RuleDurations length %d does not match native rule count %d", len(opts.RuleDurations), len(rules)))
	}
	if r.listeners.walker.tsEnter == nil {
		r.listeners.walker.init(&r.listeners)
	}
	defer r.listeners.reset()

	consumer := normalizeDiagnosticConsumer(opts.Consumer)
	boundProgram := opts.Program
	if opts.ExternalReadTracker != nil {
		boundProgram = opts.Program.WithExternalReadTracker(opts.ExternalReadTracker)
	}

	// Bundle all per-file lazy runtime stores (comments, disable directives,
	// inline directives, reference index, BOM, file cache, globals, exported)
	// into one allocation. Most files never materialize any of them.
	var envSettings map[string]interface{}
	var envTypeServicesEnabled bool
	if env := opts.Rules.Environment; env != nil {
		envSettings = env.Settings
		envTypeServicesEnabled = env.TypeServicesEnabled
	}
	// Read FS() and Options() from opts.Program (untracked) rather than
	// boundProgram so creating the lazy BOM store does not trip external-FS
	// tracking before any rule actually observes the filesystem.
	fileRuntime, languageOptions, globals, exported := ruleruntime.NewFileRuntime(
		opts.SourceFile,
		opts.Program.FS(),
		opts.Program.Options(),
		opts.TypeChecker,
		opts.Cwd,
		opts.Rules.Environment,
		opts.Rules.optionCache(),
	)
	sourceBOM := fileRuntime.BOM()
	baseContext := program.BindContext(rule.RuleContext{
		SourceFile:          opts.SourceFile,
		Settings:            envSettings,
		LanguageOptions:     languageOptions,
		Globals:             globals,
		Exported:            exported,
		Comments:            fileRuntime.Comments(),
		Refs:                fileRuntime.Refs(),
		BOM:                 sourceBOM,
		TypeChecker:         opts.TypeChecker,
		DisableManager:      fileRuntime.DisableManager(),
		TypeServicesEnabled: envTypeServicesEnabled && opts.HasTypeChecker,
	}, boundProgram).WithFileCache(fileRuntime.FileCache()).WithCheckerCache(opts.CheckerCache)

	ruleDurations := opts.RuleDurations
	for ruleIndex, rRule := range rules {
		ctx := baseContext
		ctx = ctx.WithDiagnosticConsumer(
			rRule.Name,
			rRule.Severity,
			consumer,
		)

		var runStart time.Time
		if ruleDurations != nil {
			runStart = time.Now()
		}
		ruleListeners := rRule.Run(ctx)
		if ruleDurations != nil {
			ruleDurations[ruleIndex] += time.Since(runStart)
		}

		if len(ruleListeners) > 0 {
			for kind, listener := range ruleListeners {
				if ruleDurations != nil {
					listener = wrapTimedListener(listener, &ruleDurations[ruleIndex])
				}
				r.listeners.add(kind, listener)
			}
		}
	}

	if !r.listeners.isEmpty() {
		if r.listeners.isOnlyEOF() {
			if opts.SourceFile.EndOfFileToken != nil {
				r.listeners.run(eofEnterKind, opts.SourceFile.EndOfFileToken)
				r.listeners.run(eofExitKind, opts.SourceFile.EndOfFileToken)
			}
		} else {
			isJSFile := ast.IsSourceFileJS(opts.SourceFile)
			hasExitListeners := r.listeners.hasExitListeners
			r.listeners.walker.walk(opts.SourceFile, isJSFile, hasExitListeners)
			// Root-level EndOfFile exit listeners do not set hasExitListeners so
			// enter-only AST traversal stays on the fast path; dispatch them once
			// after ForEachChild (matching the exact order of full exit traversal,
			// since EndOfFileToken is always the final leaf child of SourceFile).
			if !hasExitListeners && opts.SourceFile.EndOfFileToken != nil {
				r.listeners.run(eofExitKind, opts.SourceFile.EndOfFileToken)
			}
		}
	}
	return sourceBOM
}

// LintSingleFile runs lint rules against one already selected file in one
// Program. The caller owns target selection and syntactic diagnostics; this
// pass does not apply path exclusions or run type-check.
//
// Panics with ErrInvalidEditDemand if opts.Consumer.Demand is invalid (even
// when opts.GetRulesForFile is nil), with ErrNilProgram or ErrInvalidProgram
// if opts.Program is invalid, or with a wrapped ErrTargetNotInProgram if
// opts.File is absent from opts.Program.
func LintSingleFile(opts LintSingleFileOptions) {
	if !opts.Consumer.Demand.IsValid() {
		panic(ErrInvalidEditDemand)
	}
	consumer := normalizeDiagnosticConsumer(opts.Consumer)
	if opts.GetRulesForFile == nil {
		return
	}
	if err := ValidateProgram(opts.Program); err != nil {
		panic(err)
	}
	file := opts.Program.GetSourceFile(opts.File)
	if file == nil {
		panic(fmt.Errorf("%w: %q", ErrTargetNotInProgram, opts.File))
	}
	// Program capability remains the checker gate even when HasTypeInfo is
	// false; HasTypeInfo=false only filters out RequiresTypeInfo rules while
	// allowing non-type-aware rules to use the Program's checker.
	hasTypeChecker := opts.Program.CanProvideTypeChecker(file)
	rules := opts.GetRulesForFile(file)
	if !opts.HasTypeInfo && hasTypeChecker {
		rules = rule.FilterNonTypeAwareRules(rules)
	}
	prepared := PrepareRuleSet(rules, hasTypeChecker)
	if prepared == nil {
		return
	}
	if prepared.Environment != nil {
		prepared.Environment.InitCache()
	}
	if len(prepared.Native) == 0 {
		return
	}

	var chk *checker.Checker
	var checkerCache *rule.CheckerCache
	if hasTypeChecker {
		var done func()
		chk, done = opts.Program.TypeCheckerForFileExclusive(context.Background(), file)
		reclaim := chk != nil
		checkerCache = rule.NewCheckerCache(chk)
		defer func() {
			checkerCache = nil
			chk = nil
			done()
			if reclaim {
				opts.Program.ReclaimNativeShardChecker(file)
			}
		}()
	}

	NewFileRunner().LintFile(LintFileOptions{
		Program:        opts.Program,
		SourceFile:     file,
		Rules:          prepared,
		HasTypeChecker: hasTypeChecker,
		TypeChecker:    chk,
		CheckerCache:   checkerCache,
		Cwd:            opts.Cwd,
		Consumer:       consumer,
	})
}

// RunPlan executes all native rules in plan serially on the calling goroutine,
// grouping typed files by checker slot to preserve exclusive checker access,
// CheckerCache reuse, and shard reclamation.
//
// Validates opts.Consumer.Demand (returning ErrInvalidEditDemand even when
// plan is nil) and every Program in plan (returning ErrNilProgram or
// ErrInvalidProgram) upfront before executing any rule. A nil plan returns a
// non-nil LintResult with an initialized ExecutedRules map and nil error.
// Callers own syntactic diagnostics via plan.SyntacticDiagnostics; RunPlan does
// not emit them. ExecutedRules records every non-syntax-error configured rule
// name in rules.All (including non-native entries) even though RunPlan only
// executes native rules.
func RunPlan(plan *LintPlan, opts RunPlanOptions) (*LintResult, error) {
	if !opts.Consumer.Demand.IsValid() {
		return nil, ErrInvalidEditDemand
	}
	result := &LintResult{ExecutedRules: make(map[string]struct{})}
	if plan == nil {
		return result, nil
	}
	for i := range plan.programs {
		if err := ValidateProgram(plan.programs[i].Program); err != nil {
			return nil, err
		}
	}
	consumer := normalizeDiagnosticConsumer(opts.Consumer)
	var runner *FileRunner
	for i := range plan.programs {
		progResult := runProgramPlan(&plan.programs[i], opts.Cwd, consumer, &runner)
		result.LintedFileCount += progResult.LintedFileCount
		for name := range progResult.ExecutedRules {
			result.ExecutedRules[name] = struct{}{}
		}
	}
	return result, nil
}

func runProgramPlan(
	plan *ProgramPlan,
	cwd string,
	consumer rule.DiagnosticConsumer,
	runnerPtr **FileRunner,
) LintResult {
	if plan == nil || plan.Program == nil || !plan.Program.IsValid() {
		return LintResult{}
	}
	filesToLint := plan.Files
	sourceProgram := plan.Program

	result := LintResult{LintedFileCount: int32(len(filesToLint))}
	if result.LintedFileCount == 0 {
		return result
	}

	var (
		plainTasks []int
		typedTasks []int
	)
	var lastInitEnv *rule.RuleEnvironment
	for fileIndex := range filesToLint {
		filePlan := &filesToLint[fileIndex]
		rules := filePlan.Rules
		if rules == nil {
			continue
		}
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
		if !filePlan.HasTypeChecker {
			plainTasks = append(plainTasks, fileIndex)
		} else {
			typedTasks = append(typedTasks, fileIndex)
		}
	}
	if len(plainTasks) == 0 && len(typedTasks) == 0 {
		return result
	}

	runner := *runnerPtr
	if runner == nil {
		runner = NewFileRunner()
		*runnerPtr = runner
	}

	for _, fileIndex := range plainTasks {
		filePlan := &filesToLint[fileIndex]
		runner.LintFile(LintFileOptions{
			Program:        sourceProgram,
			SourceFile:     filePlan.File,
			Rules:          filePlan.Rules,
			HasTypeChecker: false,
			Cwd:            cwd,
			Consumer:       consumer,
		})
	}
	if len(typedTasks) == 0 {
		return result
	}

	ctx := context.Background()
	runTypedShard := func(indices []int, hasChecker bool) {
		var chk *checker.Checker
		var checkerCache *rule.CheckerCache
		if hasChecker {
			shardFile := filesToLint[indices[0]].File
			var done func()
			chk, done = sourceProgram.TypeCheckerForFileExclusive(ctx, shardFile)
			reclaim := chk != nil
			checkerCache = rule.NewCheckerCache(chk)
			defer func() {
				checkerCache = nil
				chk = nil
				done()
				if reclaim {
					sourceProgram.ReclaimNativeShardChecker(shardFile)
				}
			}()
		}
		for _, fileIndex := range indices {
			filePlan := &filesToLint[fileIndex]
			runner.LintFile(LintFileOptions{
				Program:        sourceProgram,
				SourceFile:     filePlan.File,
				Rules:          filePlan.Rules,
				HasTypeChecker: filePlan.HasTypeChecker,
				TypeChecker:    chk,
				CheckerCache:   checkerCache,
				Cwd:            cwd,
				Consumer:       consumer,
			})
		}
	}

	// Single-file fast path (RuleTester and single-file benchmarks): skip
	// checker-slot grouping probes and acquire the exclusive checker directly.
	if len(typedTasks) == 1 {
		runTypedShard(typedTasks, true)
		return result
	}

	type checkerGroup struct {
		hasChecker bool
		files      []int
	}
	var (
		slotGroups    [][]int
		checkerGroups map[*checker.Checker]int
		dynamicGroups []checkerGroup
	)
	for _, fileIndex := range typedTasks {
		file := filesToLint[fileIndex].File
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
			checkerGroups = make(map[*checker.Checker]int)
		}
		if groupIdx, ok := checkerGroups[chk]; ok {
			dynamicGroups[groupIdx].files = append(dynamicGroups[groupIdx].files, fileIndex)
		} else {
			checkerGroups[chk] = len(dynamicGroups)
			dynamicGroups = append(dynamicGroups, checkerGroup{
				hasChecker: chk != nil,
				files:      []int{fileIndex},
			})
		}
	}
	// Drop all *checker.Checker map keys before running shards so checker
	// reclamation cannot be pinned by this grouping table.
	clear(checkerGroups)

	for _, tasks := range slotGroups {
		if len(tasks) > 0 {
			runTypedShard(tasks, true)
		}
	}
	for _, group := range dynamicGroups {
		runTypedShard(group.files, group.hasChecker)
	}

	return result
}
