package cfg

import (
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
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
		b.expr(node.AsReturnStatement().Expression)
		b.makeReturn()

	case ast.KindThrowStatement:
		b.expr(node.AsThrowStatement().Expression)
		b.makeThrow()

	case ast.KindBreakStatement:
		b.makeBreak(node.AsBreakStatement().Label)

	case ast.KindContinueStatement:
		b.makeContinue(node.AsContinueStatement().Label)

	case ast.KindWithStatement:
		with := node.AsWithStatement()
		b.expr(with.Expression)
		if b.branches == nil {
			// `with (x)` calls `ToObject(x)`, which throws on `null`/`undefined`.
			if b.safeRead != nil {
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
		b.expr(decl.Initializer)
		if b.branches != nil || b.safeRead != nil {
			b.firstThrowableFork()
		}
		b.emitCatchThrow()
		b.patternBind(name)
		return
	}
	if decl.Initializer == nil {
		// `let x;` stores no value.
		b.patternReads(name)
		return
	}
	b.patternReads(name)
	b.expr(decl.Initializer)
	if name != nil && name.Kind == ast.KindIdentifier {
		if decl.Parent != nil && decl.Parent.Flags&ast.NodeFlagsBlockScoped == 0 {
			// `var x = init` inside `with (obj)` or at top level of a non-module
			// script can invoke a setter or fail on a non-writable global property.
			if b.needsCatchThrow() && (b.withDepth > 0 || b.catchFinally.safeWrite == nil || !b.catchFinally.safeWrite(name)) {
				b.emitCatchThrow()
			}
		}
		b.write(name)
		return
	}
	b.patternWrites(name)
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
	if b.branches != nil {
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

	// The incrementor runs after the body and is laid out before it, so a body
	// that always leaves abruptly does not make it unreachable and lose the
	// fork a throwable node in it makes.
	update := test
	if stmt.Incrementor != nil {
		update = b.newBlock()
		b.enterDisconnected(update)
		b.expr(stmt.Incrementor)
		b.link(b.cur, test)
	}

	b.pushJumpWithUsing(node, after, update, node, savedUsing, len(b.usingTryDepths))
	b.enter(body)
	b.statement(stmt.Statement)
	b.loop(node)
	b.link(b.cur, update)
	b.popJump()

	b.enter(after)
	if len(b.usingTryDepths) > savedUsing {
		b.emitCatchThrow()
		b.usingTryDepths = b.usingTryDepths[:savedUsing]
	}
}

func (b *Builder[E]) forInOfStatement(node *ast.Node) {
	stmt := node.AsForInOrOfStatement()
	b.expr(stmt.Expression)
	if (b.branches != nil && node.Kind == ast.KindForOfStatement) ||
		(b.safeRead != nil && b.branches == nil) {
		// `for..of` invokes `[Symbol.iterator]` and `for..in` enumerates keys
		// (which can invoke a Proxy's `ownKeys` / descriptor traps).
		b.firstThrowableFork()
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
					b.patternBind(decl.Name())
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
			b.patternBind(stmt.Initializer)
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
		frame.catchEntry = b.newBlock()
	}
	if hasFinally && b.catchFinally == nil {
		frame.finallyEntry = b.newBlock()
	}
	preTrySuperCalled := b.cur.superCalled
	depth := len(b.tryStack)
	b.tryStack = append(b.tryStack, frame)
	if b.catchFinally != nil {
		b.catchFinally.invalidateTryStackCache()
	}
	if depth < 64 {
		b.cur.thrownMask &^= uint64(1) << depth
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
		frame.position = posCatch
		frame.thrownForked = false
		if depth < 64 {
			frame.catchEntry.thrownMask &^= uint64(1) << depth
		}
		if b.catchFinally != nil {
			b.catchFinally.invalidateTryStackCache()
			if hasFinally {
				b.catchFinally.activeFrame = frame
			} else {
				b.catchFinally.activeFrame = prevCatchFrame
			}
		}
		b.enter(frame.catchEntry)
		catchClause := stmt.CatchClause.AsCatchClause()
		if catchClause.VariableDeclaration != nil {
			catchName := catchClause.VariableDeclaration.Name()
			if b.branches == nil && catchName != nil &&
				(catchName.Kind == ast.KindObjectBindingPattern || catchName.Kind == ast.KindArrayBindingPattern) {
				if b.safeRead != nil {
					b.firstThrowableFork()
				}
				b.emitCatchThrow()
			}
			b.patternBind(catchName)
		}
		b.statement(catchClause.Block)
	}
	normalEnds = append(normalEnds, b.cur)

	b.tryStack = b.tryStack[:len(b.tryStack)-1]
	if b.catchFinally != nil {
		b.catchFinally.activeFrame = prevCatchFrame
		b.catchFinally.invalidateTryStackCache()
	}

	after := b.newBlock()
	if !hasFinally {
		for _, end := range normalEnds {
			b.link(end, after)
		}
		b.enter(after)
		return
	}

	if b.catchFinally != nil {
		cf := b.catchFinally
		normalCallID := b.internCall(frame.finallyID, -1, after)
		for _, end := range normalEnds {
			if end.Reachable {
				b.cur = end
				b.emitCall(normalCallID)
			}
		}

		// Single layout for `stmt.FinallyBlock`: all callers (normal, throw,
		// return, break, continue, yield) invoke this region via `finallyCall`
		// events rather than duplicating the CFG.
		prevFinally := cf.currentFinally
		cf.currentFinally = frame.finallyID
		finallyEntry := b.newBlock()
		finallyEntry.superCalled = preTrySuperCalled
		if frame.hasCaller {
			finallyEntry.hasIncoming = true
		}
		b.enter(finallyEntry)
		b.statement(stmt.FinallyBlock)
		finallyEnd := b.cur
		cf.currentFinally = prevFinally

		cf.regions[frame.finallyID].entry = finallyEntry
		cf.regions[frame.finallyID].endBlock = finallyEnd

		if finallyEnd.Reachable {
			for _, cont := range frame.pendingContinuations {
				if cont.nextCallID >= 0 {
					b.recordCallCaller(cont.nextCallID)
				} else if cont.dest != nil {
					b.markBlockReachable(cont.dest, finallyEnd.thrownMask, finallyEnd.superCalled)
				}
			}
		}
		b.enter(after)
		return
	}

	normalEntry := b.newBlock()
	for _, end := range normalEnds {
		b.link(end, normalEntry)
	}
	for _, source := range frame.implicit {
		b.link(source, normalEntry)
	}
	b.enter(normalEntry)
	b.statement(stmt.FinallyBlock)
	b.link(b.cur, after)

	if frame.finallyEntry.hasIncoming {
		// The `finally` block also runs on the path that leaves the statement
		// abruptly, so it is laid out a second time.
		b.enter(frame.finallyEntry)
		b.statement(stmt.FinallyBlock)
		if b.cur.Reachable {
			for _, jump := range frame.pendingJumps {
				b.reachJump(jump.destination, jump.tryDepth)
			}
			// A `return` inside this `try`/`catch` still needs to run every
			// enclosing `finally` on its way out, not just this one — so this
			// second copy's own abrupt exit must keep propagating outward.
			if frame.returnedAny {
				if i := b.returnFrame(); i >= 0 {
					outer := b.tryStack[i]
					outer.returnedAny = true
					b.link(b.cur, outer.finallyEntry)
				} else {
					b.markFinal(b.cur)
				}
			}
			if frame.thrownAny {
				if i := b.throwFrame(); i >= 0 {
					outer := b.tryStack[i]
					outer.thrownAny = true
					b.link(b.cur, throwTarget(outer))
				} else {
					b.markThrown(b.cur)
				}
			}
		}
	}

	b.enter(after)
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
		callID, catchDest := b.buildThrowCallAt(td)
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
		} else if b.branches != nil {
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
			} else if b.branches != nil {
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
		if callID := b.currentReturnCall(); callID >= 0 {
			b.emitCall(callID)
		} else {
			b.markFinal(b.cur)
		}
		b.makeUnreachable()
		return
	}
	if i := b.returnFrame(); i >= 0 {
		frame := b.tryStack[i]
		frame.returnedAny = true
		b.link(b.cur, frame.finallyEntry)
	} else {
		b.markFinal(b.cur)
	}
	b.makeUnreachable()
}

func (b *Builder[E]) makeThrow() {
	if !b.cur.Reachable {
		return
	}
	if b.catchFinally != nil {
		callID, catchDest := b.currentThrowCall()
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
	if i := b.throwFrame(); i >= 0 {
		frame := b.tryStack[i]
		frame.thrownAny = true
		b.link(b.cur, throwTarget(frame))
	} else {
		b.markThrown(b.cur)
	}
	b.makeUnreachable()
}

// makeYield mirrors ESLint's handling of a suspended generator: the caller may
// resume it with `.return()` or `.throw()`, so both leaving paths are recorded
// before the normal continuation resumes in a fresh block.
func (b *Builder[E]) makeYield() {
	if !b.cur.Reachable {
		return
	}
	if b.catchFinally != nil {
		if callID := b.currentReturnCall(); callID >= 0 {
			b.emitCall(callID)
		} else {
			b.markFinal(b.cur)
		}
		callID, catchDest := b.currentThrowCall()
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
		frame.returnedAny = true
		b.link(b.cur, frame.finallyEntry)
	} else {
		b.markFinal(b.cur)
	}
	if i := b.throwFrame(); i >= 0 {
		frame := b.tryStack[i]
		frame.thrownAny = true
		b.link(b.cur, throwTarget(frame))
	} else {
		b.markThrown(b.cur)
	}
	next := b.newBlock()
	b.link(b.cur, next)
	b.enter(next)
}
