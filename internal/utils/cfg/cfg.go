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
//   - a `finally` block is laid out twice, once for normal completion and once
//     for the path that leaves the `try` statement through `return`, `throw`,
//     or a suspended `yield`; `break` and `continue` do not take that path;
//   - `&&`, `||`, `??`, `?:`, optional chains, and destructuring defaults fork
//     around the operand they may skip;
//   - the code after a `return`, `throw`, `break`, or `continue` is laid out in
//     blocks nothing reaches rather than dropped, keeping the edge that leads
//     into it.
//
// The graph carries no meaning of its own beyond that shape. A consumer names
// an event type and supplies Hooks; the builder calls them where a reference is
// read and where one is written, in evaluation order, and the consumer records
// whatever it needs into the current block. Analysis is then a plain dataflow
// over Graph.Blocks.
package cfg

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
)

// Block is one basic block: the events its consumer recorded, in evaluation
// order, and the blocks led to from it.
//
// Successors spans the whole graph, unreachable blocks included, so a walk that
// only wants the code that runs skips the blocks whose Reachable is false.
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
	thrownMask   uint64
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
// that deliberately exclude thrown exits. Different abrupt completions can
// also share one block after a finally clause, placing that block in both sets.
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
	position       tryPosition
	hasFinally     bool
	catchEntry     *Block[E]
	finallyEntry   *Block[E]
	thrownForked   bool
	thrownAny      bool
	implicit       []*Block[E]
	returnedAny    bool
	pendingJumps   []pendingJump[E]
	finallyID      int
	hasCaller               bool
	pendingContinuations    []finallyContinuation[E]
	pendingContinuationSeen map[finallyContinuation[E]]struct{}
}

type finallyContinuation[E any] struct {
	nextCallID int
	dest       *Block[E]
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

type catchFinallyTracker[E any] struct {
	safeWrite        func(*ast.Node) bool
	onCall           func(b *Builder[E], callID int)
	regions          []finallyRegion[E]
	calls            []finallyCall[E]
	callUsed         []bool
	callIndex        map[finallyCall[E]]int
	blockOwner       []int
	frameByID        []*tryFrame[E]
	currentFinally   int
	activeFrame      *tryFrame[E]
	throwCallCached  bool
	throwCallID      int
	throwCatchDest   *Block[E]
	returnCallCached bool
	returnCallID     int
}

func (cf *catchFinallyTracker[E]) invalidateTryStackCache() {
	cf.throwCallCached = false
	cf.returnCallCached = false
}

// Builder lays out a graph. Consumers only see it through their Hooks, where
// Current and Emit are the operations that matter.
type Builder[E any] struct {
	hooks             Hooks[E]
	branches          *BranchAnalysis
	safeRead          func(*ast.Node) bool
	catchFinally      *catchFinallyTracker[E]
	inlineStatic      bool
	inDerivedCtor     bool
	lastSafePrimitive bool
	withDepth         int
	typeDepth         int
	throwPoints       int
	usingTryDepths    []int

	blocks      []*Block[E]
	blockCount  int
	cur         *Block[E]
	finals      []*Block[E]
	thrown      []*Block[E]
	blockChunks []*blockChunk[E]

	jumps      []jumpTarget[E]
	tryStack   []*tryFrame[E]
	chainJoins []*Block[E]
}

// Build lays out the control-flow graph of one code path root.
func Build[E any](root *ast.Node, hooks Hooks[E]) *Graph[E] {
	return newBuilder(hooks, nil).build(root)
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
	b.typeDepth++
	b.expr(node)
	b.typeDepth--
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
		if !to.hasIncoming {
			to.thrownMask = from.thrownMask
			to.superCalled = from.superCalled
		} else {
			to.thrownMask &= from.thrownMask
			to.superCalled = to.superCalled && from.superCalled
		}
		to.hasIncoming = true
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
		if !blk.hasIncoming {
			blk.thrownMask = b.cur.thrownMask
			blk.superCalled = b.cur.superCalled
		} else {
			blk.thrownMask &= b.cur.thrownMask
			blk.superCalled = blk.superCalled && b.cur.superCalled
		}
		blk.hasIncoming = true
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

// firstThrowableFork forks to the enclosing handler the first time a node that
// could throw completes on the current path inside a `try` block (or inside the
// `catch` block of a `try` that has a `finally`). Per-block `thrownMask` bits
// propagate by intersection across CFG edges so straight-line code forks once
// (O(1) blocks) while sibling branches that have not yet thrown each get their
// own exception edge to the handler.
func (b *Builder[E]) needsThrowableFork() bool {
	if !b.cur.Reachable || b.typeDepth > 0 {
		return false
	}
	i := b.throwFrame()
	if i < 0 {
		return false
	}
	f := b.tryStack[i]
	if b.catchFinally != nil {
		if f.position == posTry && f.catchEntry != nil {
			if i < 64 {
				return b.cur.thrownMask&(uint64(1)<<i) == 0
			}
			return !f.thrownForked
		}
		return true
	}
	if f.position == posCatch && f.hasFinally && b.branches == nil {
		return !f.thrownForked
	}
	if i < 64 {
		return b.cur.thrownMask&(uint64(1)<<i) == 0
	}
	return !f.thrownForked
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
	if b.catchFinally == nil && f.position == posCatch && f.hasFinally && b.branches == nil {
		if f.thrownForked {
			return
		}
		// ESLint merges an implicit exception from a catch body into the
		// catch's ordinary finally continuation once per catch clause.
		f.thrownForked = true
		f.implicit = append(f.implicit, b.cur)
		next := b.newBlock()
		b.link(b.cur, next)
		b.enter(next)
		return
	}
	if i < 64 {
		if b.cur.thrownMask&(uint64(1)<<i) != 0 {
			return
		}
	} else if f.thrownForked {
		return
	}
	f.thrownAny = true
	target := throwTarget(f)
	b.link(b.cur, target)
	next := b.newBlock()
	b.link(b.cur, next)
	b.enter(next)
	if i < 64 {
		next.thrownMask |= uint64(1) << i
	} else {
		f.thrownForked = true
	}
}

func (b *Builder[E]) needsCatchThrow() bool {
	return b.catchFinally != nil && b.catchFinally.activeFrame != nil && b.cur.Reachable && b.typeDepth == 0
}

func (b *Builder[E]) emitCatchThrow() {
	if !b.needsCatchThrow() {
		return
	}
	b.throwPoints++
	if callID, _ := b.currentThrowCall(); callID >= 0 {
		b.emitCall(callID)
	}
}

func (f *tryFrame[E]) addPendingContinuation(nextCallID int, dest *Block[E]) {
	key := finallyContinuation[E]{nextCallID: nextCallID, dest: dest}
	if f.pendingContinuationSeen != nil {
		if _, seen := f.pendingContinuationSeen[key]; seen {
			return
		}
		f.pendingContinuationSeen[key] = struct{}{}
	} else {
		for _, existing := range f.pendingContinuations {
			if existing == key {
				return
			}
		}
		if len(f.pendingContinuations) >= 8 {
			f.pendingContinuationSeen = make(map[finallyContinuation[E]]struct{}, len(f.pendingContinuations)+1)
			for _, existing := range f.pendingContinuations {
				f.pendingContinuationSeen[existing] = struct{}{}
			}
			f.pendingContinuationSeen[key] = struct{}{}
		}
	}
	f.pendingContinuations = append(f.pendingContinuations, key)
}

func (b *Builder[E]) markBlockReachable(to *Block[E], thrownMask uint64, superCalled bool) {
	if to == nil {
		return
	}
	if !to.hasIncoming {
		to.thrownMask = thrownMask
		to.superCalled = superCalled
	} else {
		to.thrownMask &= thrownMask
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
	cf.callUsed = append(cf.callUsed, false)
	cf.callIndex[key] = id
	return id
}

func (b *Builder[E]) recordCallCaller(callID int) {
	cf := b.catchFinally
	if cf == nil || callID < 0 || cf.callUsed[callID] {
		return
	}
	cf.callUsed[callID] = true
	c := cf.calls[callID]
	f := cf.frameByID[c.finallyID]
	f.hasCaller = true
	if c.nextCallID >= 0 || c.dest != nil {
		f.addPendingContinuation(c.nextCallID, c.dest)
	}
}

func (b *Builder[E]) emitCall(callID int) {
	cf := b.catchFinally
	if cf == nil || callID < 0 || !b.cur.Reachable {
		return
	}
	b.recordCallCaller(callID)
	cf.onCall(b, callID)
}

// buildThrowCallAt constructs the composed `finally` call chain for an
// exception raised at try-stack depth `depth`, stopping at the first enclosing
// `try` with a `catch` clause (`catchDest`) or the function root (`nil`).
func (b *Builder[E]) buildThrowCallAt(depth int) (int, *Block[E]) {
	if depth > len(b.tryStack) {
		depth = len(b.tryStack)
	}
	var catchDest *Block[E]
	var crossed []int
	for i := depth - 1; i >= 0; i-- {
		f := b.tryStack[i]
		if f.position == posTry {
			if f.catchEntry != nil {
				catchDest = f.catchEntry
				break
			}
			if f.hasFinally {
				crossed = append(crossed, f.finallyID)
			}
		} else if f.position == posCatch && f.hasFinally {
			crossed = append(crossed, f.finallyID)
		}
	}
	callID := -1
	for k := len(crossed) - 1; k >= 0; k-- {
		if callID < 0 {
			callID = b.internCall(crossed[k], -1, catchDest)
		} else {
			callID = b.internCall(crossed[k], callID, nil)
		}
	}
	return callID, catchDest
}

func (b *Builder[E]) currentThrowCall() (int, *Block[E]) {
	cf := b.catchFinally
	if cf.throwCallCached {
		return cf.throwCallID, cf.throwCatchDest
	}
	callID, catchDest := b.buildThrowCallAt(len(b.tryStack))
	cf.throwCallCached = true
	cf.throwCallID = callID
	cf.throwCatchDest = catchDest
	return callID, catchDest
}

func (b *Builder[E]) currentReturnCall() int {
	cf := b.catchFinally
	if cf.returnCallCached {
		return cf.returnCallID
	}
	callID := -1
	for _, f := range b.tryStack {
		if f.hasFinally {
			callID = b.internCall(f.finallyID, callID, nil)
		}
	}
	cf.returnCallCached = true
	cf.returnCallID = callID
	return callID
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
