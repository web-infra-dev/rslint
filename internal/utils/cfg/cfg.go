// Package cfg builds a control-flow graph for one code path root — a source
// file, a function, a class static block, or a class field initializer.
//
// The graph mirrors the shape ESLint's code path analysis produces, because the
// observable behaviour of the rules built on it depends on it:
//
//   - the end of a `try` block flows into its `catch` block as well as past the
//     statement;
//   - the first node inside a `try` block (or inside the `catch` block of a
//     `try` that has a `finally`) that could throw forks to the handler, so an
//     assignment later in the block is bypassed on the throwing path;
//   - a `finally` block has one body. Normal and abrupt callers resume at
//     distinct destinations if that body falls through. ESLint's path view
//     observes the abrupt segment when both callers are present;
//   - `&&`, `||`, `??`, `?:`, optional chains, and destructuring defaults fork
//     around the operand they may skip;
//   - the code after a `return`, `throw`, `break`, or `continue` is laid out in
//     blocks nothing reaches rather than dropped, keeping the edge that leads
//     into it.
//
// The graph carries no meaning of its own beyond that shape. A consumer names
// an event type and supplies Hooks; the builder calls them where a reference is
// read and where one is written, in evaluation order, and the consumer records
// whatever it needs into the current block. Dataflow consumers follow Graph.Blocks
// and the shared bodies in Graph.Finalizers.
package cfg

import (
	"iter"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval"
)

// Block is one basic block: the events its consumer recorded, in evaluation
// order, and the blocks led to from it.
//
// Successors includes unreachable blocks. At a call to a shared finalizer it
// lists where that caller resumes after the body completes normally. See
// Graph.Finalizers for the body and its call sites.
type Block[E any] struct {
	Events     []E
	Successors []*Block[E]

	// Reachable reports whether control can arrive here. The code after an
	// abrupt exit is laid out in unreachable blocks rather than dropped, and a
	// consumer's hooks run in them, so a rule can ask what would have run had
	// the exit not been there.
	//
	// It is settled when the block is entered, from the edges that lead into
	// it by then. Every block is entered after the edges that could make it
	// reachable exist: a block only ever gains an edge afterwards from code
	// laid out inside it, which is unreachable whenever the block itself is.
	Reachable bool

	index        int32
	hasIncoming  bool
	final        bool
	thrown       bool
	superCalled  bool
	forkedTo     *Block[E]
	cycleBarrier []bool
	successors   [2]*Block[E]
}

const blockChunkSize = 8

type blockChunk[E any] [blockChunkSize]Block[E]

// Index reports the block's position in Graph.Blocks, so a consumer can hold
// per-block analysis state in a slice rather than a map.
func (blk *Block[E]) Index() int {
	return int(blk.index)
}

// Graph is the control-flow graph of one code path root, unreachable blocks
// included. Blocks[0] is the entry block; the rest are in construction order,
// which no analysis should depend on.
//
// FinalBlocks are the reachable blocks where the root completes normally,
// returns, or is suspended by a yield. ThrownBlocks are the reachable blocks
// where an uncaught throw leaves the root. A block can be in both sets when a
// yield gives the caller both ways to terminate the generator. Keeping the two
// sets separate lets consumers mirror analyses, such as ESLint code paths,
// that deliberately exclude thrown exits. AnalyzePaths can also group
// return and throw segments in the ESLint view of a finally clause.
//
// EndReachable reports whether control can run off the end of the root — the
// question ESLint answers with `isAnySegmentReachable(codePath.currentSegments)`
// at the root's `:exit`. It is false when every path out of the root returns,
// throws, or loops forever.
type Graph[E any] struct {
	Blocks       []*Block[E]
	FinalBlocks  []*Block[E]
	ThrownBlocks []*Block[E]
	EndReachable bool
	// Finalizers contains shared bodies, innermost first. Single-caller
	// finalizers are inline and need no extra representation.
	Finalizers []Finalizer[E]
}

// Finalizer associates the call sites of a cleanup with its shared body.
// A return, throw or jump inside the body bypasses End and overrides the
// pending completion.
type Finalizer[E any] struct {
	Entry, End                         *Block[E]
	normal, returned, thrown, implicit *Block[E]
	jumps                              []pendingJump[E]
	limit                              int
}

// Callers returns the sites that invoke this body. Each site's successors
// describe its own continuation when the body reaches End.
func (f Finalizer[E]) Callers() iter.Seq[*Block[E]] {
	return func(yield func(*Block[E]) bool) {
		for _, site := range [...]*Block[E]{f.normal, f.returned, f.thrown, f.implicit} {
			if site != nil && !yield(site) {
				return
			}
		}
		for _, jump := range f.jumps {
			if !yield(jump.site) {
				return
			}
		}
	}
}

// Contains reports whether a block belongs to this body or one nested in it.
func (f Finalizer[E]) Contains(block *Block[E]) bool {
	return f.Entry.Index() <= block.Index() && block.Index() < f.limit
}

// Hooks are the points where a consumer turns a position in the walk into an
// event. Every hook may be nil, and every one is called from every position the
// walk reaches, whether or not control can arrive there — a consumer that has
// no use for unreachable code checks Builder.Current for it.
//
// Expression runs before each expression is evaluated. Read runs where an
// identifier is evaluated as a read, Write where its value is stored; a target
// that is read before it is written — a compound assignment, an update
// expression, a destructuring element — sees both, in that order.
//
// Statement runs as each statement is reached, before it is laid out. Loop runs
// where control flows back into a loop for another iteration of it.
type Hooks[E any] struct {
	Expression func(b *Builder[E], node *ast.Node)
	Read       func(b *Builder[E], node *ast.Node)
	Write      func(b *Builder[E], node *ast.Node)
	Statement  func(b *Builder[E], node *ast.Node)
	Loop       func(b *Builder[E], loop *ast.Node)
}

// tryPosition is where in a `try` statement construction currently is.
type tryPosition uint8

const (
	posTry tryPosition = iota
	posCatch
)

// tryFrame tracks one enclosing `try` statement while its blocks are built.
type tryFrame[E any] struct {
	position     tryPosition
	hasFinally   bool
	catchEntry   *Block[E]
	finallyEntry *Block[E]
	returnEntry  *Block[E]
	thrownForked bool
	thrownAny    bool
	catchBinding staticeval.BindingFacts
	catchName    *ast.Node
	implicit     *Block[E]
	pendingJumps []pendingJump[E]
	finallyID    int
	callers      []int

	// The enclosing frames are stable while this frame is on the stack.
	// Reuse their continuations across sibling try statements.
	throwCached  bool
	throwCallID  int
	throwDest    *Block[E]
	returnCached bool
	returnCallID int
}

// jumpTarget is one `break`/`continue` destination. continueTo is nil for
// targets that only `break` can reach (switch statements, labelled blocks).
// breakable mirrors ESLint's BreakContext#breakable: it is true for loops and
// switch statements, and false for a labelled statement that wraps neither, so
// an unlabelled `break` skips past it to the enclosing loop/switch. labels
// holds every label the target answers to — a loop wrapped as
// `outer: inner: while (…)` accepts both names. loop names the loop a
// `continue` starts another iteration of, and is nil where continuing does not
// re-enter the loop's first node: a `do`…`while` continues into its test, which
// may still end the loop.
type jumpTarget[E any] struct {
	labels             []string
	breakTo            *Block[E]
	continueTo         *Block[E]
	loop               *ast.Node
	breakable          bool
	broken             bool
	tryDepth           int
	breakUsingDepth    int
	continueUsingDepth int
}

type pendingJump[E any] struct {
	site        *Block[E]
	destination *Block[E]
	tryDepth    int
}

type finallyCall[E any] struct {
	finallyID  int
	nextCallID int
	dest       *Block[E]
}

// finallyRegion records the single CFG layout of one `try...finally`
// statement's `finally` block and its enclosing `finally` region ID so
// variable liveness can summarize each `finally` block bottom-up and mark
// writes top-down in O(N * words) without duplicating layouts.
type finallyRegion[E any] struct {
	parentID int
	entry    *Block[E]
	endBlock *Block[E]
}

// A call ID uniquely identifies a finally region and its continuation.
// Intersect the facts from callers that will resume at the same destination.
type finallyCallState struct {
	used        bool
	superCalled bool
}

type catchFinallyTracker[E any] struct {
	onCall         func(b *Builder[E], callID int)
	regions        []finallyRegion[E]
	calls          []finallyCall[E]
	callState      []finallyCallState
	callIndex      map[finallyCall[E]]int
	blockOwner     []int
	frameByID      []*tryFrame[E]
	currentFinally int
	activeFrame    *tryFrame[E]
}

// Builder lays out a graph. Consumers only see it through their Hooks, where
// Current and Emit are the operations that matter.
type Builder[E any] struct {
	dataflow            *DataflowOptions
	withoutScope        *staticeval.StaticStringEvaluator
	safeRead, safeWrite func(*ast.Node) bool
	hooks               Hooks[E]
	branches            *BranchAnalysis
	catchFinally        *catchFinallyTracker[E]
	inlineStatic        bool
	emit                EmitOptions
	inDerivedCtor       bool
	asyncGenerator      bool
	lastValue           expressionValue
	lastElements        expressionValue // Valid immediately after evaluating an array literal.
	skippedDefaults     map[*ast.Node]bool
	withDepth           int
	typeDepth           int
	throwPoints         int
	usingTryDepths      []int

	blocks      []*Block[E]
	blockCount  int
	cur         *Block[E]
	finals      []*Block[E]
	thrown      []*Block[E]
	blockChunks []*blockChunk[E]

	jumps       []jumpTarget[E]
	tryStack    []*tryFrame[E]
	openCatches int
	chainJoins  []*Block[E]
	finalizers  []Finalizer[E]
}

// Build lays out the control-flow graph of one code path root.
func Build[E any](root *ast.Node, hooks Hooks[E]) *Graph[E] {
	return newBuilder(hooks, nil).build(root)
}

// EmitOptions describes the emitted operations shared by runtime analyses.
// A nil SafeJSXLookup keeps the possible throw before the JSX arguments.
type EmitOptions struct {
	AssignClassFields bool
	LegacyDecorators  bool
	AutomaticJSX      bool
	SafeJSXLookup     func(opening *ast.Node) bool
}

// DataflowOptions supplies runtime settings and facts about local accesses.
// Reading a binding safely does not imply that coercing its value is safe.
type DataflowOptions struct {
	Emit                          EmitOptions
	SafeGlobalRead                func(*ast.Node) bool
	SafeCatchRead, SafeCatchWrite func(*ast.Node) bool
	Values                        *staticeval.StaticStringEvaluator
}

// DataflowGraph keeps separate continuations for all exits through a
// finally, including jumps, which ESLint segments route directly.
type DataflowGraph[E any] struct {
	Blocks     []*Block[E]
	Finalizers []Finalizer[E]
}

// BuildDataflow builds an event graph for forward flow analysis. Use
// Build for ESLint code-path queries.
func BuildDataflow[E any](root *ast.Node, hooks Hooks[E], options DataflowOptions) DataflowGraph[E] {
	b := newBuilder(hooks, nil)
	b.dataflow = &options
	b.emit = options.Emit
	graph := b.build(root)
	return DataflowGraph[E]{Blocks: graph.Blocks, Finalizers: graph.Finalizers}
}

func (b *Builder[E]) withoutScopeEvaluator() *staticeval.StaticStringEvaluator {
	if b.withoutScope == nil {
		b.withoutScope = staticeval.NewStaticStringEvaluatorWithoutScope()
	}
	return b.withoutScope
}

func (b *Builder[E]) build(root *ast.Node) *Graph[E] {
	if b.catchFinally != nil {
		b.inDerivedCtor = inDerivedConstructor(root)
		for len(b.catchFinally.blockOwner) < len(b.blocks) {
			b.catchFinally.blockOwner = append(b.catchFinally.blockOwner, -1)
		}
	}
	b.visitRoot(root)
	endReachable := b.cur.Reachable
	if endReachable {
		b.markFinal(b.cur)
	}
	return &Graph[E]{
		Blocks:       b.blocks,
		FinalBlocks:  b.finals,
		ThrownBlocks: b.thrown,
		EndReachable: endReachable,
		Finalizers:   b.finalizers,
	}
}

func newBuilder[E any](hooks Hooks[E], branches *BranchAnalysis) *Builder[E] {
	b := &Builder[E]{hooks: hooks, branches: branches}
	if branches != nil {
		b.safeRead = branches.SafeRead
	}
	b.cur = b.newBlock()
	b.cur.hasIncoming = true
	b.cur.Reachable = true
	return b
}

func (b *Builder[E]) visitRoot(root *ast.Node) {
	switch root.Kind {
	case ast.KindSourceFile:
		b.statements(root.AsSourceFile().Statements)

	case ast.KindClassStaticBlockDeclaration:
		b.statement(root.AsClassStaticBlockDeclaration().Body)

	case ast.KindPropertyDeclaration:
		b.expr(root.AsPropertyDeclaration().Initializer)

	default:
		b.asyncGenerator = ast.GetFunctionFlags(root) == ast.FunctionFlagsAsyncGenerator
		for _, parameter := range root.Parameters() {
			b.parameter(parameter)
		}
		// A `typeof x` inside the signature's type annotations references the
		// variable even though nothing in them runs.
		b.visitType(root.Type())
		if body := root.Body(); body != nil {
			if body.Kind == ast.KindBlock {
				b.statement(body)
			} else {
				b.expr(body)
			}
		}
	}
}

// visitType walks an erased TypeScript type annotation or declaration so
// `typeof x` still counts as a read without synthesizing run-time throws.
func (b *Builder[E]) visitType(node *ast.Node) {
	if node == nil || b.branches != nil {
		return
	}
	value, elements := b.lastValue, b.lastElements
	b.typeDepth++
	b.expr(node)
	b.typeDepth--
	b.lastValue, b.lastElements = value, elements
}

// parameter models a parameter binding: its default value is skipped when an
// argument was passed.
func (b *Builder[E]) parameter(node *ast.Node) {
	parameter := node.AsParameterDeclaration()
	if parameter == nil {
		return
	}
	b.visitType(parameter.Type)
	b.bindWithDefault(parameter.Name(), parameter.Initializer)
}

// ---------------------------------------------------------------------------
// blocks
// ---------------------------------------------------------------------------

// Current returns the block being filled. Its Reachable field says whether the
// position control is at is one control can arrive at.
func (b *Builder[E]) Current() *Block[E] {
	return b.cur
}

// Emit records one event in the current block and returns where it landed, so a
// consumer can refer back to it.
func (b *Builder[E]) Emit(e E) (*Block[E], int) {
	index := len(b.cur.Events)
	b.cur.Events = append(b.cur.Events, e)
	return b.cur, index
}

func (b *Builder[E]) newBlock() *Block[E] {
	index := b.blockCount
	b.blockCount++
	chunkIndex := index / blockChunkSize
	if chunkIndex == len(b.blockChunks) {
		b.blockChunks = append(b.blockChunks, new(blockChunk[E]))
	}
	blk := &b.blockChunks[chunkIndex][index%blockChunkSize]
	blk.index = int32(index)
	if b.branches == nil {
		b.blocks = append(b.blocks, blk)
		if b.catchFinally != nil {
			b.catchFinally.blockOwner = append(b.catchFinally.blockOwner, b.catchFinally.currentFinally)
		}
	}
	return blk
}

func (b *Builder[E]) markFinal(blk *Block[E]) {
	if b.branches != nil || blk == nil || !blk.Reachable || blk.final {
		return
	}
	blk.final = true
	b.finals = append(b.finals, blk)
}

func (b *Builder[E]) markThrown(blk *Block[E]) {
	if b.branches != nil || blk == nil || !blk.Reachable || blk.thrown {
		return
	}
	blk.thrown = true
	b.thrown = append(b.thrown, blk)
}

func (b *Builder[E]) link(from, to *Block[E]) {
	b.linkWithCycleBarrier(from, to, false)
}

func (b *Builder[E]) linkWithCycleBarrier(from, to *Block[E], barrier bool) int {
	if from == nil || to == nil {
		return -1
	}
	if from.Reachable {
		b.markBlockReachable(to, from.forkedTo, from.superCalled)
	}
	if b.branches != nil {
		// Branch analysis reads reachability while laying out the graph and
		// never walks its successors or inspects cycle barriers afterwards.
		return -1
	}
	index := len(from.Successors)
	b.appendSuccessor(from, to)
	b.setCycleBarrier(from, index, barrier)
	return index
}

func (b *Builder[E]) appendSuccessor(from, to *Block[E]) {
	index := len(from.Successors)
	if index < len(from.successors) {
		from.successors[index] = to
		from.Successors = from.successors[:index+1]
		return
	}
	from.Successors = append(from.Successors, to)
}

func (b *Builder[E]) setCycleBarrier(from *Block[E], index int, barrier bool) {
	if from == nil || index < 0 {
		return
	}
	if from.cycleBarrier == nil {
		if !barrier {
			return
		}
		from.cycleBarrier = make([]bool, len(from.Successors))
	} else {
		for len(from.cycleBarrier) < len(from.Successors) {
			from.cycleBarrier = append(from.cycleBarrier, false)
		}
	}
	from.cycleBarrier[index] = barrier
}

// enter makes blk the current block and settles its reachability, so every edge
// that could make it reachable has to be linked before it is entered.
func (b *Builder[E]) enter(blk *Block[E]) {
	blk.Reachable = blk.hasIncoming
	b.cur = blk
}

// makeUnreachable ends the path at the current block and carries the walk on in
// a fresh block nothing reaches. The edge into it is recorded, but — unlike
// every other edge — it does not make its target something control arrives at,
// which is what leaving through it meant in the first place. That is why the
// block is never entered: its reachability is settled here, as false.
func (b *Builder[E]) makeUnreachable() {
	next := b.newBlock()
	if b.branches == nil {
		b.appendSuccessor(b.cur, next)
		if b.cur.cycleBarrier != nil {
			b.cur.cycleBarrier = append(b.cur.cycleBarrier, false)
		}
	}
	b.cur = next
}

// enterDisconnected makes blk current when the position the walk stands at is
// one control arrives at, rather than when an edge into blk already is. It is
// how a block whose only edge in is laid out later still gets laid out here,
// which is the order ESLint traverses one in.
func (b *Builder[E]) enterDisconnected(blk *Block[E]) {
	if b.cur.Reachable {
		b.markBlockReachable(blk, b.cur.forkedTo, b.cur.superCalled)
	}
	b.enter(blk)
}

func (b *Builder[E]) read(node *ast.Node) {
	if b.hooks.Read != nil {
		b.hooks.Read(b, node)
	}
}

func (b *Builder[E]) write(node *ast.Node) {
	if b.hooks.Write != nil {
		b.hooks.Write(b, node)
	}
}

func (b *Builder[E]) reachedStatement(node *ast.Node) {
	if b.hooks.Statement != nil {
		b.hooks.Statement(b, node)
	}
}

func (b *Builder[E]) loop(node *ast.Node) {
	if b.hooks.Loop != nil && node != nil {
		b.hooks.Loop(b, node)
	}
}

// ---------------------------------------------------------------------------
// throw / return routing
// ---------------------------------------------------------------------------

// throwFrame returns the innermost `try` frame an exception raised at the
// current position lands in, or -1 when it leaves the code path entirely.
func (b *Builder[E]) throwFrame() int {
	for i := len(b.tryStack) - 1; i >= 0; i-- {
		f := b.tryStack[i]
		if f.position == posTry || (f.hasFinally && f.position == posCatch) {
			return i
		}
	}
	return -1
}

func throwTarget[E any](f *tryFrame[E]) *Block[E] {
	if f.position == posTry && f.catchEntry != nil {
		return f.catchEntry
	}
	return f.finallyEntry
}

// returnFrame returns the innermost `try` frame whose `finally` block runs
// before a `return` leaves the code path, or -1 when none does.
func (b *Builder[E]) returnFrame() int {
	for i := len(b.tryStack) - 1; i >= 0; i-- {
		if b.tryStack[i].hasFinally {
			return i
		}
	}
	return -1
}

// Track the handler already reached by an implicit throw on this path.
// At a join, a fork can only be skipped if all predecessors reached the
// same handler. Handler identity is independent of try nesting depth.
func (b *Builder[E]) needsThrowableFork() bool {
	if !b.cur.Reachable || b.typeDepth > 0 {
		return false
	}
	i := b.throwFrame()
	if i < 0 {
		return false
	}
	f := b.tryStack[i]
	if b.catchFinally != nil && (f.position != posTry || f.catchEntry == nil) {
		return true
	}
	if f.position == posCatch && b.branches == nil {
		return f.implicit == nil
	}
	return b.cur.forkedTo != throwTarget(f)
}

func (b *Builder[E]) firstThrowableFork() {
	if !b.cur.Reachable || b.typeDepth > 0 {
		return
	}
	i := b.throwFrame()
	if i < 0 {
		return
	}
	b.throwPoints++
	f := b.tryStack[i]
	if b.catchFinally != nil && (f.position != posTry || f.catchEntry == nil) {
		b.emitCatchThrow()
		return
	}
	if f.position == posCatch && b.branches == nil {
		// Defer routing until we know whether the catch can fall
		// through into the ordinary cleanup segment.
		if f.implicit == nil {
			f.implicit = b.cur
			next := b.newBlock()
			b.link(b.cur, next)
			b.enter(next)
		}
		return
	}
	target := throwTarget(f)
	if b.cur.forkedTo == target {
		return
	}
	f.thrownAny = true
	f.catchBinding = staticeval.BindingFacts{}
	b.link(b.cur, target)
	next := b.newBlock()
	b.link(b.cur, next)
	b.enter(next)
	next.forkedTo = target
}

func (b *Builder[E]) needsCatchThrow() bool {
	return b.catchFinally != nil && b.catchFinally.activeFrame != nil && b.cur.Reachable && b.typeDepth == 0
}

func (b *Builder[E]) emitCatchThrow() {
	if !b.needsCatchThrow() {
		return
	}
	b.throwPoints++
	if callID, _ := b.throwCallAt(len(b.tryStack)); callID >= 0 {
		b.emitCall(callID)
	}
}

func (b *Builder[E]) markBlockReachable(to, forkedTo *Block[E], superCalled bool) {
	if to == nil {
		return
	}
	if !to.hasIncoming {
		to.forkedTo = forkedTo
		to.superCalled = superCalled
	} else {
		if to.forkedTo != forkedTo {
			to.forkedTo = nil
		}
		to.superCalled = to.superCalled && superCalled
	}
	to.hasIncoming = true
}

func (b *Builder[E]) internCall(finallyID, nextCallID int, dest *Block[E]) int {
	cf := b.catchFinally
	key := finallyCall[E]{finallyID: finallyID, nextCallID: nextCallID, dest: dest}
	if cf.callIndex != nil {
		if id, ok := cf.callIndex[key]; ok {
			return id
		}
	} else {
		cf.callIndex = make(map[finallyCall[E]]int)
	}
	id := len(cf.calls)
	cf.calls = append(cf.calls, key)
	cf.callState = append(cf.callState, finallyCallState{})
	cf.callIndex[key] = id
	return id
}

func (b *Builder[E]) recordCaller(callID int, superCalled bool) {
	cf := b.catchFinally
	state := &cf.callState[callID]
	if state.used {
		state.superCalled = state.superCalled && superCalled
		return
	}
	state.used, state.superCalled = true, superCalled
	frame := cf.frameByID[cf.calls[callID].finallyID]
	frame.callers = append(frame.callers, callID)
}

func (b *Builder[E]) emitCall(callID int) {
	cf := b.catchFinally
	if cf == nil || callID < 0 || !b.cur.Reachable {
		return
	}
	b.recordCaller(callID, b.cur.superCalled)
	cf.onCall(b, callID)
}

// throwCallAt returns either a finally chain or a direct catch destination.
// A try's own handler takes precedence until we enter the catch clause.
// Only the route out of the frame is cached, so switching clauses cannot
// leave a stale catch destination.
func (b *Builder[E]) throwCallAt(depth int) (int, *Block[E]) {
	if depth == 0 {
		return -1, nil
	}
	f := b.tryStack[depth-1]
	if f.position == posTry && f.catchEntry != nil {
		return -1, f.catchEntry
	}
	if !f.throwCached {
		id, dest := b.throwCallAt(depth - 1)
		if f.hasFinally {
			id, dest = b.internCall(f.finallyID, id, dest), nil
		}
		f.throwCallID, f.throwDest, f.throwCached = id, dest, true
	}
	return f.throwCallID, f.throwDest
}

func (b *Builder[E]) returnCallAt(depth int) int {
	if depth == 0 {
		return -1
	}
	f := b.tryStack[depth-1]
	if !f.returnCached {
		id := b.returnCallAt(depth - 1)
		if f.hasFinally {
			id = b.internCall(f.finallyID, id, nil)
		}
		f.returnCallID, f.returnCached = id, true
	}
	return f.returnCallID
}

func (b *Builder[E]) recordThrow() {
	if b.typeDepth > 0 {
		return
	}
	if b.catchFinally != nil {
		if i := b.throwFrame(); i >= 0 {
			f := b.tryStack[i]
			if f.position == posTry && f.catchEntry != nil {
				b.firstThrowableFork()
				return
			}
		}
		b.emitCatchThrow()
		return
	}
	b.firstThrowableFork()
}

func inDerivedConstructor(root *ast.Node) bool {
	for n := root; n != nil; n = n.Parent {
		switch n.Kind {
		case ast.KindArrowFunction:
			// Arrow functions inherit lexical `this`, so `this` inside an arrow
			// nested in a derived constructor can still throw ReferenceError.
			continue
		case ast.KindConstructor:
			if n.Parent == nil {
				return false
			}
			class := n.Parent.ClassLikeData()
			if class == nil || class.HeritageClauses == nil {
				return false
			}
			for _, clause := range class.HeritageClauses.Nodes {
				if h := clause.AsHeritageClause(); h != nil && h.Token == ast.KindExtendsKeyword {
					return true
				}
			}
			return false
		default:
			if IsRoot(n) {
				return false
			}
		}
	}
	return false
}
