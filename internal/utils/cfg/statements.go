package cfg

import (
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval"
)

func (b *Builder[E]) statements(list *ast.NodeList) {
	if list == nil {
		return
	}
	for _, stmt := range list.Nodes {
		b.statement(stmt)
	}
}

func (b *Builder[E]) statement(node *ast.Node) {
	if node == nil {
		return
	}
	b.reachedStatement(node)

	switch node.Kind {
	case ast.KindBlock:
		savedUsing := len(b.usingTryDepths)
		b.statements(node.AsBlock().Statements)
		if len(b.usingTryDepths) > savedUsing {
			b.emitCatchThrow()
			b.usingTryDepths = b.usingTryDepths[:savedUsing]
		}

	case ast.KindVariableStatement:
		b.variableDeclarationList(node.AsVariableStatement().DeclarationList)

	case ast.KindExpressionStatement:
		b.expr(node.AsExpressionStatement().Expression)

	case ast.KindIfStatement:
		b.ifStatement(node)

	case ast.KindWhileStatement:
		b.whileStatement(node)

	case ast.KindDoStatement:
		b.doStatement(node)

	case ast.KindForStatement:
		b.forStatement(node)

	case ast.KindForInStatement, ast.KindForOfStatement:
		b.forInOfStatement(node)

	case ast.KindSwitchStatement:
		b.switchStatement(node)

	case ast.KindTryStatement:
		b.tryStatement(node)

	case ast.KindLabeledStatement:
		b.labeledStatement(node)

	case ast.KindReturnStatement:
		value := node.AsReturnStatement().Expression
		b.expr(value)
		// Async generators await a return value before leaving this
		// statement, so rejection can still enter the current catch.
		if b.asyncGenerator && value != nil && !b.safeToAwait(value) {
			b.possibleExpressionThrow(value)
		}
		b.makeReturn()

	case ast.KindThrowStatement:
		source := node.AsThrowStatement().Expression
		b.expr(source)
		b.makeThrow(source)

	case ast.KindBreakStatement:
		b.makeBreak(node.AsBreakStatement().Label)

	case ast.KindContinueStatement:
		b.makeContinue(node.AsContinueStatement().Label)

	case ast.KindWithStatement:
		with := node.AsWithStatement()
		b.expr(with.Expression)
		if b.branches == nil {
			// `with (x)` calls `ToObject(x)`, which throws on `null`/`undefined`.
			if b.safeRead != nil && (b.dataflow == nil || b.lastValue&nullishValue != 0) {
				b.firstThrowableFork()
			}
			b.emitCatchThrow()
		}
		b.withDepth++
		b.statement(with.Statement)
		b.withDepth--

	case ast.KindEmptyStatement, ast.KindDebuggerStatement,
		ast.KindImportDeclaration, ast.KindImportEqualsDeclaration,
		ast.KindFunctionDeclaration:
		// Nothing executes here in the enclosing code path. A function
		// declaration's parameters and body are its own code path root.

	case ast.KindClassDeclaration:
		b.classLike(node)

	case ast.KindTypeAliasDeclaration, ast.KindInterfaceDeclaration:
		b.visitType(node)

	case ast.KindExportAssignment:
		b.expr(node.AsExportAssignment().Expression)

	case ast.KindExportDeclaration:
		// Export bindings are resolved statically; nothing is evaluated.

	default:
		node.ForEachChild(func(child *ast.Node) bool {
			b.visitUnknown(child)
			return false
		})
	}
}

func (b *Builder[E]) variableDeclarationList(list *ast.Node) {
	if list == nil {
		return
	}
	declList := list.AsVariableDeclarationList()
	if declList == nil || declList.Declarations == nil {
		return
	}
	isUsing := list.Flags&ast.NodeFlagsBlockScoped != 0 &&
		(ast.IsVarUsing(list) || ast.IsVarAwaitUsing(list))
	for _, decl := range declList.Declarations.Nodes {
		b.variableDeclaration(decl)
		if isUsing {
			if b.branches != nil || b.safeRead != nil {
				b.firstThrowableFork()
			}
			b.emitCatchThrow()
			if b.cur.Reachable {
				b.usingTryDepths = append(b.usingTryDepths, len(b.tryStack))
			}
		}
	}
}

func (b *Builder[E]) variableDeclaration(node *ast.Node) {
	if node == nil {
		return
	}
	decl := node.AsVariableDeclaration()
	if decl == nil {
		return
	}
	// A `typeof x` inside the annotation references the variable, so the
	// annotation is walked even though nothing in it runs.
	b.visitType(decl.Type)
	name := decl.Name()
	if name != nil && (name.Kind == ast.KindObjectBindingPattern || name.Kind == ast.KindArrayBindingPattern) {
		// Run-time evaluation order: the initializer produces the value
		// first, then the pattern binds element by element.
		b.destructure(name, decl.Initializer)
		return
	}
	if decl.Initializer == nil {
		// `let x;` stores no value.
		b.patternTarget(name, true)
		return
	}
	ref := b.patternTarget(name, true)
	b.expr(decl.Initializer)
	if name != nil && name.Kind == ast.KindIdentifier {
		if decl.Parent != nil && decl.Parent.Flags&ast.NodeFlagsBlockScoped == 0 {
			// `var x = init` inside `with (obj)` or at top level of a non-module
			// script can invoke a setter or fail on a non-writable global property.
			if b.needsCatchThrow() && (b.withDepth > 0 || b.safeWrite == nil || !b.safeWrite(name)) {
				b.emitCatchThrow()
			}
		}
		b.write(name)
		return
	}
	b.patternWrites(ref)
}

func (b *Builder[E]) ifStatement(node *ast.Node) {
	stmt := node.AsIfStatement()
	visitConsequent := b.branches != nil && b.branches.IfConsequent != nil && b.cur.Reachable
	after := b.newBlock()
	thenEntry := b.newBlock()
	elseEntry := after
	if stmt.ElseStatement != nil {
		elseEntry = b.newBlock()
	}
	b.condition(stmt.Expression, thenEntry, elseEntry)

	b.enter(thenEntry)
	b.statement(stmt.ThenStatement)
	if visitConsequent {
		b.branches.IfConsequent(node, thenEntry.Reachable, b.cur.Reachable)
	}
	b.link(b.cur, after)

	if stmt.ElseStatement != nil {
		b.enter(elseEntry)
		b.statement(stmt.ElseStatement)
		b.link(b.cur, after)
	}

	b.enter(after)
}

func (b *Builder[E]) whileStatement(node *ast.Node) {
	stmt := node.AsWhileStatement()
	test := b.newBlock()
	b.link(b.cur, test)
	b.enter(test)
	after := b.newBlock()
	body := b.newBlock()
	falseEntry := after
	if isAlwaysTruthyTest(stmt.Expression) {
		falseEntry = nil
	}
	b.condition(stmt.Expression, body, falseEntry)

	b.pushJump(node, after, test, node)
	b.enter(body)
	b.statement(stmt.Statement)
	b.loop(node)
	b.link(b.cur, test)
	b.popJump()

	b.enter(after)
}

func (b *Builder[E]) doStatement(node *ast.Node) {
	stmt := node.AsDoStatement()
	body := b.newBlock()
	b.link(b.cur, body)
	test := b.newBlock()
	after := b.newBlock()

	// A `continue` restarts a `do`…`while` at its test, not at its body, so it
	// is not what starts another iteration — the test passing is.
	b.pushJump(node, after, test, nil)
	b.enter(body)
	b.statement(stmt.Statement)
	b.link(b.cur, test)
	b.popJump()

	b.enter(test)
	if b.branches != nil || b.dataflow != nil {
		b.condition(stmt.Expression, body, after)
		b.enter(after)
		return
	}
	b.expr(stmt.Expression)
	b.loop(node)
	b.link(b.cur, body)
	if !isAlwaysTruthyTest(stmt.Expression) {
		b.link(b.cur, after)
	}

	b.enter(after)
}

func (b *Builder[E]) forStatement(node *ast.Node) {
	stmt := node.AsForStatement()
	savedUsing := len(b.usingTryDepths)
	if stmt.Initializer != nil {
		if stmt.Initializer.Kind == ast.KindVariableDeclarationList {
			b.variableDeclarationList(stmt.Initializer)
		} else {
			b.expr(stmt.Initializer)
		}
	}
	if stmt.Condition == nil && stmt.Incrementor == nil {
		// ESLint keeps the body of `for (;;) { ... }` on the loop-header
		// segment itself. Model that shape as one self-looping block: events at
		// the top of the body stay on the repeated header, while a branch in the
		// body still creates later blocks that cycle analysis can identify.
		body := b.newBlock()
		b.link(b.cur, body)
		after := b.newBlock()
		b.pushJumpWithUsing(node, after, body, node, savedUsing, len(b.usingTryDepths))
		b.enter(body)
		b.statement(stmt.Statement)
		b.loop(node)
		b.link(b.cur, body)
		b.popJump()
		b.enter(after)
		if len(b.usingTryDepths) > savedUsing {
			b.emitCatchThrow()
			b.usingTryDepths = b.usingTryDepths[:savedUsing]
		}
		return
	}

	test := b.newBlock()
	b.link(b.cur, test)
	b.enter(test)
	after := b.newBlock()
	body := b.newBlock()
	falseEntry := after
	if stmt.Condition == nil || isAlwaysTruthyTest(stmt.Condition) {
		falseEntry = nil
	}
	b.condition(stmt.Condition, body, falseEntry)

	update := test
	if stmt.Incrementor != nil {
		update = b.newBlock()
		// ESLint's syntax traversal visits the update before the body.
		if b.catchFinally == nil {
			b.enterDisconnected(update)
			b.expr(stmt.Incrementor)
			b.link(b.cur, test)
		}
	}

	b.pushJumpWithUsing(node, after, update, node, savedUsing, len(b.usingTryDepths))
	b.enter(body)
	b.statement(stmt.Statement)
	b.loop(node)
	b.link(b.cur, update)
	b.popJump()

	// Liveness needs the actual incoming edges, including continues that a
	// finally block may have replaced with a different completion.
	if stmt.Incrementor != nil && b.catchFinally != nil {
		b.enter(update)
		b.expr(stmt.Incrementor)
		b.link(b.cur, test)
	}
	b.enter(after)
	if len(b.usingTryDepths) > savedUsing {
		b.emitCatchThrow()
		b.usingTryDepths = b.usingTryDepths[:savedUsing]
	}
}

func (b *Builder[E]) forInOfStatement(node *ast.Node) {
	stmt := node.AsForInOrOfStatement()
	b.expr(stmt.Expression)
	element := unknownValue
	if node.Kind == ast.KindForInStatement || b.lastValue == stringValue {
		element = stringValue
	} else if ast.IsArrayLiteralExpression(ast.SkipOuterExpressions(stmt.Expression, ast.OEKAll)) {
		element = b.lastElements
	}
	if b.branches != nil {
		if node.Kind == ast.KindForOfStatement {
			b.firstThrowableFork()
		}
	} else if b.safeRead != nil {
		// for-in enumerates keys, while for-of calls an iterator.
		// Safe identifier lookup says nothing about either operation.
		mayThrow := b.lastValue&customPrototype != 0
		if node.Kind == ast.KindForOfStatement {
			mayThrow = !b.intrinsicIterable(b.lastValue) || stmt.AwaitModifier != nil && !element.safePrimitive()
		}
		if b.catchFinally != nil || mayThrow {
			b.firstThrowableFork()
		}
	}
	b.emitCatchThrow()

	head := b.newBlock()
	b.link(b.cur, head)
	b.enter(head)
	// Each iteration step (`iterator.next()` / `ownKeys`) can throw on entry,
	// normal back-edge, or `continue`.
	b.emitCatchThrow()

	after := b.newBlock()
	b.link(head, after)
	body := b.newBlock()
	b.link(head, body)

	b.pushJump(node, after, head, node)
	b.enter(body)
	savedBodyUsing := len(b.usingTryDepths)
	bindIteration := func(target *ast.Node) {
		if b.safeRead != nil && b.catchFinally == nil && b.branches == nil &&
			(ast.IsBindingPattern(target) || isDestructuringTarget(target)) {
			var source *ast.Node
			if node.Kind == ast.KindForOfStatement {
				source = stmt.Expression
			}
			b.bindDestructured(target, b.bindingFacts(target, element, source, true))
		} else {
			b.patternBind(target)
		}
	}
	if stmt.Initializer != nil {
		// The loop variable takes its value from the iteration, so it binds
		// with no expression of its own; its computed keys and destructuring
		// defaults evaluate once per iteration.
		if stmt.Initializer.Kind == ast.KindVariableDeclarationList {
			declList := stmt.Initializer.AsVariableDeclarationList()
			isUsing := stmt.Initializer.Flags&ast.NodeFlagsBlockScoped != 0 &&
				(ast.IsVarUsing(stmt.Initializer) || ast.IsVarAwaitUsing(stmt.Initializer))
			if declList != nil && declList.Declarations != nil {
				for _, decl := range declList.Declarations.Nodes {
					bindIteration(decl.Name())
					if isUsing {
						if b.branches != nil || b.safeRead != nil {
							b.firstThrowableFork()
						}
						b.emitCatchThrow()
						if b.cur.Reachable {
							b.usingTryDepths = append(b.usingTryDepths, len(b.tryStack))
						}
					}
				}
			}
		} else {
			bindIteration(stmt.Initializer)
		}
	}
	b.statement(stmt.Statement)
	if len(b.usingTryDepths) > savedBodyUsing {
		b.emitCatchThrow()
		b.usingTryDepths = b.usingTryDepths[:savedBodyUsing]
	}
	b.loop(node)
	b.link(b.cur, head)
	b.popJump()

	b.enter(after)
}

func (b *Builder[E]) switchStatement(node *ast.Node) {
	stmt := node.AsSwitchStatement()
	b.expr(stmt.Expression)

	after := b.newBlock()
	var clauses []*ast.Node
	if stmt.CaseBlock != nil {
		if caseBlock := stmt.CaseBlock.AsCaseBlock(); caseBlock != nil && caseBlock.Clauses != nil {
			clauses = caseBlock.Clauses.Nodes
		}
	}
	if len(clauses) == 0 {
		b.link(b.cur, after)
		b.enter(after)
		return
	}

	bodies := make([]*Block[E], len(clauses))
	dispatchFrom := make([]*Block[E], len(clauses))
	dispatchEdge := make([]int, len(clauses))
	for i := range dispatchEdge {
		dispatchEdge[i] = -1
	}
	for i := range clauses {
		bodies[i] = b.newBlock()
	}

	defaultIndex := -1
	firstCaseIndex := -1
	testCur := b.cur
	for i, clause := range clauses {
		if clause.Kind == ast.KindDefaultClause {
			defaultIndex = i
			if b.branches != nil {
				// ESLint's branch-exit check keeps a possible default path
				// when a subsequent case test itself ends execution.
				dispatchFrom[i] = testCur
				dispatchEdge[i] = b.linkWithCycleBarrier(testCur, bodies[i], false)
			}
			continue
		}
		if firstCaseIndex == -1 {
			firstCaseIndex = i
		}
		b.cur = testCur
		b.expr(clause.AsCaseClause().Expression)
		dispatchFrom[i] = b.cur
		dispatchEdge[i] = b.linkWithCycleBarrier(b.cur, bodies[i], false)
		nextTest := b.newBlock()
		b.link(b.cur, nextTest)
		b.enter(nextTest)
		testCur = b.cur
	}
	if defaultIndex >= 0 {
		if b.branches == nil {
			dispatchFrom[defaultIndex] = testCur
			dispatchEdge[defaultIndex] = b.linkWithCycleBarrier(testCur, bodies[defaultIndex], false)
		}
	} else {
		b.link(testCur, after)
	}

	savedUsing := len(b.usingTryDepths)
	b.pushJump(node, after, nil, nil)
	switchJump := len(b.jumps) - 1
	hadSwitchBreak := false
	var fallthroughFrom *Block[E]
	for i, clause := range clauses {
		beforeFirstCase := firstCaseIndex == -1 || clause.Kind == ast.KindDefaultClause && i < firstCaseIndex
		barrier := hadSwitchBreak || beforeFirstCase
		if from := dispatchFrom[i]; from != nil && dispatchEdge[i] >= 0 {
			b.setCycleBarrier(from, dispatchEdge[i], barrier)
		}
		if fallthroughFrom == nil || !fallthroughFrom.Reachable {
			// A clause that cannot be fallen into does not inherit `using`
			// bindings declared in an earlier clause.
			b.usingTryDepths = b.usingTryDepths[:savedUsing]
		}
		b.linkWithCycleBarrier(fallthroughFrom, bodies[i], barrier)
		b.enter(bodies[i])
		b.statements(clause.CaseOrDefaultClauseData().Statements)
		fallthroughFrom = b.cur
		if i >= firstCaseIndex && firstCaseIndex != -1 {
			hadSwitchBreak = b.jumps[switchJump].broken
		}
	}
	if len(b.usingTryDepths) > savedUsing {
		b.emitCatchThrow()
	}
	b.usingTryDepths = b.usingTryDepths[:savedUsing]
	b.link(fallthroughFrom, after)
	b.popJump()

	b.enter(after)
}

func (b *Builder[E]) tryStatement(node *ast.Node) {
	stmt := node.AsTryStatement()
	hasCatch := stmt.CatchClause != nil
	hasFinally := stmt.FinallyBlock != nil

	// A nested handler shadows the outer fork only within this try.
	// Every path leaving it still passed through the original fork.
	inherited := b.cur.forkedTo
	frame := &tryFrame[E]{position: posTry, hasFinally: hasFinally, finallyID: -1}
	var prevCatchFrame *tryFrame[E]
	if b.catchFinally != nil {
		cf := b.catchFinally
		prevCatchFrame = cf.activeFrame
		if hasFinally {
			frame.finallyID = len(cf.regions)
			cf.regions = append(cf.regions, finallyRegion[E]{parentID: cf.currentFinally})
			cf.frameByID = append(cf.frameByID, frame)
		}
		// Inside TryBlock, exceptions target this try's catch (if any), or
		// directly this try's finally (when there is no catch clause).
		if hasCatch {
			cf.activeFrame = nil
		} else if hasFinally {
			cf.activeFrame = frame
		}
	}
	if hasCatch {
		b.openCatches++
		frame.catchEntry = b.newBlock()
		if decl := stmt.CatchClause.AsCatchClause().VariableDeclaration; decl != nil {
			frame.catchName = decl.Name()
		}
	}
	if hasFinally && b.catchFinally == nil {
		frame.finallyEntry = b.newBlock()
		frame.returnEntry = b.newBlock()
	}
	b.tryStack = append(b.tryStack, frame)

	// The try block has its own throw target. In the catch body
	// a new finally handles implicit throws, or the enclosing
	// handler takes over again. The cleanup itself runs outside it.
	previousRead, previousWrite := b.safeRead, b.safeWrite
	if b.dataflow != nil {
		// A safe lookup can still feed a throwing operation. Keep the
		// operand checks active while using only global facts in a try.
		b.safeRead, b.safeWrite = b.dataflow.SafeGlobalRead, nil
	}
	b.statement(stmt.TryBlock)

	// The normal completion of a `try` statement carries on from the end of its
	// `try` block and from the end of its `catch` block, whether or not either
	// of them is somewhere control arrives.
	var normalEnds []*Block[E]
	if hasCatch {
		// ESLint routes the end of a `try` block into the `catch` block as well
		// as past the statement.
		b.link(b.cur, frame.catchEntry)
		normalEnds = append(normalEnds, b.cur)
		b.openCatches--
		frame.position = posCatch
		// Exceptions that entered this handler have been consumed. Only
		// exceptions raised by the handler itself can leave through finally.
		frame.thrownAny = false
		frame.thrownForked = false
		if b.catchFinally != nil {
			if hasFinally {
				b.catchFinally.activeFrame = frame
			} else {
				b.catchFinally.activeFrame = prevCatchFrame
			}
		}
		b.enter(frame.catchEntry)
		frame.catchEntry.forkedTo = inherited
		if hasFinally && b.dataflow != nil {
			b.safeRead, b.safeWrite = b.dataflow.SafeCatchRead, b.dataflow.SafeCatchWrite
		} else {
			b.safeRead, b.safeWrite = previousRead, previousWrite
		}
		if name := frame.catchName; name != nil {
			if ast.IsBindingPattern(name) {
				b.bindDestructured(name, frame.catchBinding)
			} else {
				b.patternBind(name)
			}
		}
		b.statement(stmt.CatchClause.AsCatchClause().Block)
	}
	b.safeRead, b.safeWrite = previousRead, previousWrite
	normalEnds = append(normalEnds, b.cur)

	b.tryStack = b.tryStack[:len(b.tryStack)-1]
	if b.catchFinally != nil {
		b.catchFinally.activeFrame = prevCatchFrame
	}

	after := b.newBlock()
	if !hasFinally {
		for _, end := range normalEnds {
			b.link(end, after)
		}
		b.enter(after)
		if inherited != nil {
			after.forkedTo = inherited
		}
		return
	}

	if b.catchFinally != nil {
		b.buildFinallyCalls(stmt.FinallyBlock, frame, normalEnds, after)
	} else {
		b.buildFinally(stmt.FinallyBlock, frame, normalEnds, after, inherited)
	}
	b.enter(after)
}

// Write liveness records the continuation at the exact event that invokes
// a cleanup, including throws in the middle of a basic block.
func (b *Builder[E]) buildFinallyCalls(body *ast.Node, frame *tryFrame[E], normalEnds []*Block[E], after *Block[E]) {
	cf := b.catchFinally
	normalCallID := b.internCall(frame.finallyID, -1, after)
	for _, end := range normalEnds {
		if end.Reachable {
			b.cur = end
			b.emitCall(normalCallID)
		}
	}

	prevFinally := cf.currentFinally
	cf.currentFinally = frame.finallyID
	finallyEntry := b.newBlock()
	for _, id := range frame.callers {
		b.markBlockReachable(finallyEntry, nil, cf.callState[id].superCalled)
	}
	b.enter(finallyEntry)
	b.statement(body)
	finallyEnd := b.cur
	cf.currentFinally = prevFinally

	cf.regions[frame.finallyID].entry = finallyEntry
	cf.regions[frame.finallyID].endBlock = finallyEnd

	if finallyEnd.Reachable {
		for _, id := range frame.callers {
			call := cf.calls[id]
			// A successful super() is permanent. Keep each continuation's
			// incoming fact, even if another caller threw before super().
			initialized := cf.callState[id].superCalled || finallyEnd.superCalled
			if call.nextCallID >= 0 {
				b.recordCaller(call.nextCallID, initialized)
			} else if call.dest != nil {
				b.markBlockReachable(call.dest, finallyEnd.forkedTo, initialized)
			}
		}
	}
}

// Ordinary graphs represent each completion by a call site. Reachability
// analysis can use the same traversal without retaining the call sites.
func (b *Builder[E]) buildFinally(body *ast.Node, frame *tryFrame[E], normalEnds []*Block[E], after, inherited *Block[E]) {
	normalEntry := b.newBlock()
	for _, end := range normalEnds {
		b.link(end, normalEntry)
	}
	// A throw from the catch can enter an outer handler before the
	// remaining assignments run. Keep its input distinct even when
	// ESLint observes the same segment for this and normal completion.
	var f Finalizer[E]
	if b.dataflow != nil {
		f.jumps = frame.pendingJumps
	}
	if normalEntry.hasIncoming {
		f.normal = normalEntry
	}
	if frame.implicit != nil {
		switch {
		case f.normal == nil:
			frame.thrownAny = true
			b.link(frame.implicit, frame.finallyEntry)
		case b.dataflow != nil || b.throwFrame() >= 0:
			f.implicit = b.newBlock()
			b.link(frame.implicit, f.implicit)
		default:
			b.link(frame.implicit, normalEntry)
		}
	}
	if frame.returnEntry.hasIncoming {
		f.returned = frame.returnEntry
	}
	if frame.finallyEntry.hasIncoming {
		f.thrown = frame.finallyEntry
	}
	// Preserve the path a removed return would have taken.
	if f.normal == nil && (f.thrown != nil || f.returned != nil) {
		b.link(normalEntry, after)
	}

	// A single caller runs inline. Branch analysis only needs reachability
	// during construction, so it uses the incoming block directly.
	var entry *Block[E]
	shared := false
	for caller := range f.Callers() {
		caller.Reachable = true
		if entry == nil {
			entry = caller
			continue
		}
		if !shared && b.branches == nil {
			first := entry
			entry = b.newBlock()
			b.markBlockReachable(entry, first.forkedTo, first.superCalled)
			shared = true
		}
		b.markBlockReachable(entry, caller.forkedTo, caller.superCalled)
	}
	if entry == nil {
		entry = normalEntry
	}
	entry.forkedTo = inherited
	b.enter(entry)
	b.statement(body)
	end := b.cur
	if shared {
		f.Entry, f.End, f.limit = entry, end, b.blockCount
		b.finalizers = append(b.finalizers, f)
	}
	if !entry.Reachable {
		b.link(end, after)
		return
	}
	if !end.Reachable {
		return
	}

	for caller := range f.Callers() {
		if shared {
			caller.forkedTo = end.forkedTo
			caller.superCalled = caller.superCalled || end.superCalled
			b.cur = caller
		} else {
			b.cur = end
		}
		switch caller {
		case f.normal:
			b.link(b.cur, after)
		case f.returned:
			b.routeReturn()
		case f.implicit, f.thrown:
			if caller == f.implicit || frame.thrownAny {
				b.routeThrow(unknownValue, nil)
			}
		}
	}
	for _, jump := range frame.pendingJumps {
		if shared {
			b.cur = jump.site
		}
		b.reachJump(jump.destination, jump.tryDepth)
	}
}

func (b *Builder[E]) labeledStatement(node *ast.Node) {
	stmt := node.AsLabeledStatement()
	if isBreakableStatement(stmt.Statement) {
		// The label belongs to the loop or switch itself; pushJump reads it
		// back off the parent chain.
		b.statement(stmt.Statement)
		return
	}
	after := b.newBlock()
	b.jumps = append(b.jumps, jumpTarget[E]{
		labels:             []string{stmt.Label.Text()},
		breakTo:            after,
		tryDepth:           len(b.tryStack),
		breakUsingDepth:    len(b.usingTryDepths),
		continueUsingDepth: len(b.usingTryDepths),
	})
	b.statement(stmt.Statement)
	b.popJump()
	b.link(b.cur, after)
	b.enter(after)
}

func (b *Builder[E]) pushJump(node *ast.Node, breakTo, continueTo *Block[E], loop *ast.Node) {
	b.pushJumpWithUsing(node, breakTo, continueTo, loop, len(b.usingTryDepths), len(b.usingTryDepths))
}

func (b *Builder[E]) pushJumpWithUsing(node *ast.Node, breakTo, continueTo *Block[E], loop *ast.Node, breakUsingDepth, continueUsingDepth int) {
	b.jumps = append(b.jumps, jumpTarget[E]{
		labels:             labelsOf(node),
		breakTo:            breakTo,
		continueTo:         continueTo,
		loop:               loop,
		breakable:          true,
		tryDepth:           len(b.tryStack),
		breakUsingDepth:    breakUsingDepth,
		continueUsingDepth: continueUsingDepth,
	})
}

func (b *Builder[E]) popJump() {
	b.jumps = b.jumps[:len(b.jumps)-1]
}

// emitJumpUnwind records disposal throws for any `for..of` (`IteratorClose`)
// or `using` (`[Symbol.dispose]`) scopes exited by a `break`/`continue` in the
// exact try-stack scope where each disposal runs, and emits one composed
// `finallyCall` for intervening `try...finally` blocks. Returns true when at
// least one `finally` was crossed (so callers must not add a direct bypass edge
// to `dest`).
func (b *Builder[E]) emitJumpUnwind(matchIndex int, isContinue bool) bool {
	if b.catchFinally == nil || !b.cur.Reachable {
		return false
	}
	target := b.jumps[matchIndex]
	dest := target.breakTo
	if isContinue {
		dest = target.continueTo
	}
	recordDisposal := func(td int) {
		// Disposal at tryDepth `td` runs after all `finally` blocks at depth >= td.
		callID, catchDest := b.throwCallAt(td)
		for i := td; i < len(b.tryStack); i++ {
			if f := b.tryStack[i]; f.hasFinally {
				if callID < 0 {
					callID = b.internCall(f.finallyID, -1, catchDest)
				} else {
					callID = b.internCall(f.finallyID, callID, nil)
				}
			}
		}
		if callID >= 0 {
			b.emitCall(callID)
		} else if catchDest != nil {
			b.link(b.cur, catchDest)
		}
	}
	stop := matchIndex
	if isContinue {
		stop = matchIndex + 1
	}
	for j := len(b.jumps) - 1; j >= stop; j-- {
		if loop := b.jumps[j].loop; loop != nil && loop.Kind == ast.KindForOfStatement {
			recordDisposal(b.jumps[j].tryDepth)
		}
	}
	usingStart := target.breakUsingDepth
	if isContinue {
		usingStart = target.continueUsingDepth
	}
	for _, td := range b.usingTryDepths[usingStart:] {
		recordDisposal(td)
	}
	callID := -1
	for i := target.tryDepth; i < len(b.tryStack); i++ {
		if f := b.tryStack[i]; f.hasFinally {
			if callID < 0 {
				callID = b.internCall(f.finallyID, -1, dest)
			} else {
				callID = b.internCall(f.finallyID, callID, nil)
			}
		}
	}
	if callID >= 0 {
		b.emitCall(callID)
		return true
	}
	return false
}

func (b *Builder[E]) makeBreak(label *ast.Node) {
	if !b.cur.Reachable {
		return
	}
	name := ""
	if label != nil {
		name = label.Text()
	}
	for i := len(b.jumps) - 1; i >= 0; i-- {
		target := b.jumps[i]
		if name == "" {
			if !target.breakable {
				continue
			}
		} else if !slices.Contains(target.labels, name) {
			continue
		}
		b.jumps[i].broken = true
		if b.catchFinally != nil {
			if !b.emitJumpUnwind(i, false) {
				b.link(b.cur, target.breakTo)
			}
		} else if b.branches != nil || b.dataflow != nil {
			b.reachJump(target.breakTo, target.tryDepth)
		} else {
			b.link(b.cur, target.breakTo)
		}
		b.makeUnreachable()
		return
	}
	if b.branches != nil {
		b.reachJump(nil, 0)
	}
	b.makeUnreachable()
}

func (b *Builder[E]) makeContinue(label *ast.Node) {
	if !b.cur.Reachable {
		return
	}
	name := ""
	if label != nil {
		name = label.Text()
	}
	for i := len(b.jumps) - 1; i >= 0; i-- {
		target := b.jumps[i]
		if target.continueTo == nil {
			continue
		}
		if name == "" || slices.Contains(target.labels, name) {
			b.loop(target.loop)
			if b.catchFinally != nil {
				if !b.emitJumpUnwind(i, true) {
					b.link(b.cur, target.continueTo)
				}
			} else if b.branches != nil || b.dataflow != nil {
				b.reachJump(target.continueTo, target.tryDepth)
			} else {
				b.link(b.cur, target.continueTo)
			}
			b.makeUnreachable()
			return
		}
	}
	if b.branches != nil {
		// This jump leaves the isolated statement being analyzed.
		b.reachJump(nil, 0)
	}
	b.makeUnreachable()
}

func (b *Builder[E]) makeReturn() {
	if !b.cur.Reachable {
		return
	}
	if b.catchFinally != nil {
		if callID := b.returnCallAt(len(b.tryStack)); callID >= 0 {
			b.emitCall(callID)
		} else {
			b.markFinal(b.cur)
		}
		b.makeUnreachable()
		return
	}
	b.routeReturn()
	b.makeUnreachable()
}

func (b *Builder[E]) routeReturn() {
	if i := b.returnFrame(); i >= 0 {
		frame := b.tryStack[i]
		b.link(b.cur, frame.returnEntry)
	} else {
		b.markFinal(b.cur)
	}
}

func (b *Builder[E]) makeTypeError() {
	b.lastValue = opaqueObjectOrSymbol
	b.makeThrow(nil)
}

func (b *Builder[E]) makeThrow(source *ast.Node) {
	if !b.cur.Reachable {
		return
	}
	if b.catchFinally != nil {
		callID, catchDest := b.throwCallAt(len(b.tryStack))
		if callID >= 0 {
			b.emitCall(callID)
		} else if catchDest != nil {
			b.link(b.cur, catchDest)
		} else {
			b.markThrown(b.cur)
		}
		b.makeUnreachable()
		return
	}
	b.routeThrow(b.lastValue, source)
	b.makeUnreachable()
}

func (b *Builder[E]) routeThrow(value expressionValue, source *ast.Node) {
	if i := b.throwFrame(); i >= 0 {
		frame := b.tryStack[i]
		// Check the binding before joining throws. Different literals
		// can have the same value category but different nested elements.
		if frame.position == posTry && frame.catchName != nil && ast.IsBindingPattern(frame.catchName) {
			if !frame.thrownAny {
				frame.catchBinding = b.bindingFacts(frame.catchName, value, source, false)
			} else if frame.catchBinding.Safe {
				next := b.bindingFacts(frame.catchName, value, source, false)
				frame.catchBinding.Safe = next.Safe
				for init, skipped := range frame.catchBinding.SkippedDefaults {
					frame.catchBinding.SkippedDefaults[init] = skipped && next.SkippedDefaults[init]
				}
			}
		}
		frame.thrownAny = true
		b.link(b.cur, throwTarget(frame))
	} else {
		b.markThrown(b.cur)
	}
}

// makeYield mirrors ESLint's handling of a suspended generator: the caller may
// resume it with `.return()` or `.throw()`, so both leaving paths are recorded
// before the normal continuation resumes in a fresh block.
func (b *Builder[E]) makeYield() {
	if !b.cur.Reachable {
		return
	}
	if b.catchFinally != nil {
		if callID := b.returnCallAt(len(b.tryStack)); callID >= 0 {
			b.emitCall(callID)
		} else {
			b.markFinal(b.cur)
		}
		callID, catchDest := b.throwCallAt(len(b.tryStack))
		if callID >= 0 {
			b.emitCall(callID)
		} else if catchDest != nil {
			b.link(b.cur, catchDest)
		} else {
			b.markThrown(b.cur)
		}
		next := b.newBlock()
		b.link(b.cur, next)
		b.enter(next)
		return
	}
	if i := b.returnFrame(); i >= 0 {
		frame := b.tryStack[i]
		b.link(b.cur, frame.returnEntry)
	} else {
		b.markFinal(b.cur)
	}
	if i := b.throwFrame(); i >= 0 {
		frame := b.tryStack[i]
		frame.thrownAny = true
		frame.catchBinding = staticeval.BindingFacts{}
		b.link(b.cur, throwTarget(frame))
	} else {
		b.markThrown(b.cur)
	}
	next := b.newBlock()
	b.link(b.cur, next)
	b.enter(next)
}
