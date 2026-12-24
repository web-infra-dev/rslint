package no_this_before_super

import (
	"slices"
	"sort"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

func buildNoBeforeSuper(kind string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "noBeforeSuper",
		Description: "'" + kind + "' is not allowed before 'super()'.",
	}
}

// flowState tracks reachability and whether super() is guaranteed to have been
// called along every reachable control-flow path reaching the current point.
type flowState struct {
	reachable   bool
	superCalled bool
}

var unreachableFlow = flowState{}

// mergeFlow joins two incoming control-flow paths. Unreachable paths contribute
// nothing; when both paths are reachable, super() is guaranteed only if both
// paths called it.
func mergeFlow(a, b flowState) flowState {
	if !a.reachable {
		return b
	}
	if !b.reachable {
		return a
	}
	return flowState{
		reachable:   true,
		superCalled: a.superCalled && b.superCalled,
	}
}

type jumpTarget struct {
	labels      []string
	breakable   bool
	continuable bool
	breakFlow   flowState
	contFlow    flowState
}

type pendingJump struct {
	targetIdx  int
	isContinue bool
	state      flowState
}

type finallyFrame struct {
	jumpDepth    int
	exitingJumps []pendingJump
}

type superChecker struct {
	ctx           *rule.RuleContext
	jumps         []jumpTarget
	finallyFrames []finallyFrame
	violations    []*ast.Node
	reported      map[*ast.Node]struct{}
}

// NoThisBeforeSuperRule disallows this/super before calling super() in constructors.
// https://eslint.org/docs/latest/rules/no-this-before-super
var NoThisBeforeSuperRule = rule.Rule{
	Name:   "no-this-before-super",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		return rule.RuleListeners{
			ast.KindConstructor: func(node *ast.Node) {
				classNode := ast.GetContainingClass(node)
				if classNode == nil {
					return
				}

				// Only applies to derived classes (with extends clause, not extends null/undefined/void)
				extendsElem := ast.GetClassExtendsHeritageElement(classNode)
				if extendsElem == nil {
					return
				}
				exprWithType := extendsElem.AsExpressionWithTypeArguments()
				if exprWithType == nil || isNullOrUndefinedExpr(exprWithType.Expression) {
					return
				}

				body := node.Body()
				if body == nil || body.Kind != ast.KindBlock {
					return
				}

				c := superChecker{ctx: &ctx}
				state := flowState{reachable: true, superCalled: false}

				// Check constructor parameter binding patterns and default values.
				for _, param := range node.Parameters() {
					if param == nil {
						continue
					}
					p := param.AsParameterDeclaration()
					if p == nil {
						continue
					}
					if p.Name() != nil {
						state = c.checkBindingPattern(p.Name(), state)
					}
					if p.Initializer != nil {
						defState := c.checkExpr(p.Initializer, state)
						state = mergeFlow(state, defState)
					}
				}

				c.checkStatements(body.Statements(), state)
				c.flush()
			},
		}
	},
}

// isNullOrUndefinedExpr mirrors ESLint's astUtils.isNullOrUndefined for class
// superClass expressions, unwrapping parentheses.
func isNullOrUndefinedExpr(node *ast.Node) bool {
	node = ast.SkipParentheses(node)
	if node == nil {
		return true
	}
	switch node.Kind {
	case ast.KindNullKeyword, ast.KindVoidExpression:
		return true
	case ast.KindIdentifier:
		return node.AsIdentifier().Text == "undefined"
	}
	return false
}

// isAlwaysTruthyLiteral mirrors ESLint's getBooleanValueIfSimpleConstant for
// loop conditions: only a truthy literal marks the loop as always entering /
// never exiting normally.
func isAlwaysTruthyLiteral(node *ast.Node) bool {
	node = ast.SkipParentheses(node)
	if node == nil {
		return false
	}
	switch node.Kind {
	case ast.KindTrueKeyword, ast.KindRegularExpressionLiteral:
		return true
	case ast.KindNumericLiteral:
		return utils.NormalizeNumericLiteral(node.AsNumericLiteral().Text) != "0"
	case ast.KindBigIntLiteral:
		return utils.NormalizeBigIntLiteral(node.AsBigIntLiteral().Text) != "0"
	case ast.KindStringLiteral:
		return node.AsStringLiteral().Text != ""
	}
	return false
}

func (c *superChecker) reportViolation(node *ast.Node) {
	if node == nil {
		return
	}
	if c.reported == nil {
		c.reported = make(map[*ast.Node]struct{})
	}
	if _, exists := c.reported[node]; exists {
		return
	}
	c.reported[node] = struct{}{}
	c.violations = append(c.violations, node)
}

func (c *superChecker) flush() {
	if len(c.violations) == 0 {
		return
	}
	if len(c.violations) > 1 {
		sort.Slice(c.violations, func(i, j int) bool {
			return c.violations[i].Pos() < c.violations[j].Pos()
		})
	}
	for _, n := range c.violations {
		kind := "this"
		if n.Kind == ast.KindSuperKeyword {
			kind = "super"
		}
		c.ctx.ReportNode(n, buildNoBeforeSuper(kind))
	}
}

func (c *superChecker) findJumpTarget(label string, isContinue bool) int {
	for i := len(c.jumps) - 1; i >= 0; i-- {
		target := &c.jumps[i]
		if label != "" {
			if slices.Contains(target.labels, label) {
				return i
			}
			continue
		}
		if isContinue && target.continuable {
			return i
		}
		if !isContinue && target.breakable {
			return i
		}
	}
	return -1
}

// dispatchJump routes a break/continue to the innermost enclosing finally frame
// that intercepts it, or directly to its target jumpTarget otherwise.
func (c *superChecker) dispatchJump(targetIdx int, isContinue bool, state flowState) {
	if targetIdx < 0 || !state.reachable {
		return
	}
	if len(c.finallyFrames) > 0 {
		top := &c.finallyFrames[len(c.finallyFrames)-1]
		if top.jumpDepth > targetIdx {
			top.exitingJumps = append(top.exitingJumps, pendingJump{
				targetIdx:  targetIdx,
				isContinue: isContinue,
				state:      state,
			})
			return
		}
	}
	target := &c.jumps[targetIdx]
	if isContinue {
		target.contFlow = mergeFlow(target.contFlow, state)
	} else {
		target.breakFlow = mergeFlow(target.breakFlow, state)
	}
}

func (c *superChecker) checkStatements(statements []*ast.Node, state flowState) flowState {
	for _, stmt := range statements {
		if stmt == nil || !state.reachable {
			break
		}
		state = c.checkStatement(stmt, state, nil)
	}
	return state
}

func (c *superChecker) checkStatement(stmt *ast.Node, state flowState, labels []string) flowState {
	if stmt == nil || !state.reachable {
		return state
	}

	// Collect stacked labels on a single statement (`outer: inner: stmt`).
	for stmt.Kind == ast.KindLabeledStatement {
		labeled := stmt.AsLabeledStatement()
		if labeled == nil || labeled.Statement == nil {
			return state
		}
		if labeled.Label != nil {
			labels = append(labels, labeled.Label.Text())
		}
		stmt = labeled.Statement
	}

	switch stmt.Kind {
	case ast.KindWhileStatement:
		return c.checkWhileStatement(stmt, state, labels)
	case ast.KindDoStatement:
		return c.checkDoStatement(stmt, state, labels)
	case ast.KindForStatement:
		return c.checkForStatement(stmt, state, labels)
	case ast.KindForInStatement, ast.KindForOfStatement:
		return c.checkForInOrOfStatement(stmt, state, labels)
	case ast.KindSwitchStatement:
		return c.checkSwitchStatement(stmt, state, labels)
	}

	// Non-loop/non-switch labeled statement (e.g. `outer: { if (a) break outer; super(); }`).
	if len(labels) > 0 {
		c.jumps = append(c.jumps, jumpTarget{labels: labels})
		endState := c.checkStatement(stmt, state, nil)
		target := c.jumps[len(c.jumps)-1]
		c.jumps = c.jumps[:len(c.jumps)-1]
		return mergeFlow(endState, target.breakFlow)
	}

	switch stmt.Kind {
	case ast.KindBlock:
		return c.checkStatements(stmt.Statements(), state)

	case ast.KindExpressionStatement:
		return c.checkExpr(stmt.Expression(), state)

	case ast.KindVariableStatement:
		varStmt := stmt.AsVariableStatement()
		if varStmt == nil || varStmt.DeclarationList == nil {
			return state
		}
		return c.checkVarDeclList(varStmt.DeclarationList, state)

	case ast.KindIfStatement:
		return c.checkIfStatement(stmt, state)

	case ast.KindReturnStatement:
		ret := stmt.AsReturnStatement()
		if ret != nil && ret.Expression != nil {
			c.checkExpr(ret.Expression, state)
		}
		return unreachableFlow

	case ast.KindThrowStatement:
		if expr := stmt.Expression(); expr != nil {
			c.checkExpr(expr, state)
		}
		return unreachableFlow

	case ast.KindBreakStatement:
		label := ""
		if brk := stmt.AsBreakStatement(); brk != nil && brk.Label != nil {
			label = brk.Label.Text()
		}
		c.dispatchJump(c.findJumpTarget(label, false), false, state)
		return unreachableFlow

	case ast.KindContinueStatement:
		label := ""
		if cont := stmt.AsContinueStatement(); cont != nil && cont.Label != nil {
			label = cont.Label.Text()
		}
		c.dispatchJump(c.findJumpTarget(label, true), true, state)
		return unreachableFlow

	case ast.KindTryStatement:
		return c.checkTryStatement(stmt, state)

	case ast.KindClassDeclaration:
		return c.checkClassLike(stmt, state)

	case ast.KindEnumDeclaration:
		enumDecl := stmt.AsEnumDeclaration()
		if enumDecl != nil && enumDecl.Members != nil {
			for _, member := range enumDecl.Members.Nodes {
				if member == nil || !state.reachable {
					break
				}
				if em := member.AsEnumMember(); em != nil && em.Initializer != nil {
					state = c.checkExpr(em.Initializer, state)
				}
			}
		}
		return state

	case ast.KindWithStatement:
		ws := stmt.AsWithStatement()
		if ws == nil {
			return state
		}
		exprState := c.checkExpr(ws.Expression, state)
		return c.checkStatement(ws.Statement, exprState, nil)

	case ast.KindFunctionDeclaration:
		// Scope boundary: function body does not execute synchronously.
		return state

	default:
		return state
	}
}

func (c *superChecker) checkIfStatement(stmt *ast.Node, state flowState) flowState {
	ifStmt := stmt.AsIfStatement()
	if ifStmt == nil {
		return state
	}

	thenIn, elseIn := c.checkCondition(ifStmt.Expression, state)
	thenState := c.checkStatement(ifStmt.ThenStatement, thenIn, nil)
	if ifStmt.ElseStatement != nil {
		elseState := c.checkStatement(ifStmt.ElseStatement, elseIn, nil)
		return mergeFlow(thenState, elseState)
	}
	// No else branch: skipping the then-branch continues with elseIn.
	return mergeFlow(thenState, elseIn)
}

func (c *superChecker) checkWhileStatement(stmt *ast.Node, state flowState, labels []string) flowState {
	whileStmt := stmt.AsWhileStatement()
	if whileStmt == nil {
		return state
	}

	condTrue, condFalse := c.checkCondition(whileStmt.Expression, state)

	c.jumps = append(c.jumps, jumpTarget{
		labels:      labels,
		breakable:   true,
		continuable: true,
	})
	c.checkStatement(whileStmt.Statement, condTrue, nil)
	target := c.jumps[len(c.jumps)-1]
	c.jumps = c.jumps[:len(c.jumps)-1]

	if isAlwaysTruthyLiteral(whileStmt.Expression) {
		return target.breakFlow
	}
	return mergeFlow(condFalse, target.breakFlow)
}

func (c *superChecker) checkDoStatement(stmt *ast.Node, state flowState, labels []string) flowState {
	doStmt := stmt.AsDoStatement()
	if doStmt == nil {
		return state
	}

	c.jumps = append(c.jumps, jumpTarget{
		labels:      labels,
		breakable:   true,
		continuable: true,
	})
	bodyEnd := c.checkStatement(doStmt.Statement, state, nil)
	target := c.jumps[len(c.jumps)-1]
	c.jumps = c.jumps[:len(c.jumps)-1]

	condIn := mergeFlow(bodyEnd, target.contFlow)
	condFalse := condIn
	if condIn.reachable && doStmt.Expression != nil {
		_, condFalse = c.checkCondition(doStmt.Expression, condIn)
	}

	if isAlwaysTruthyLiteral(doStmt.Expression) {
		return target.breakFlow
	}
	return mergeFlow(condFalse, target.breakFlow)
}

func (c *superChecker) checkForStatement(stmt *ast.Node, state flowState, labels []string) flowState {
	forStmt := stmt.AsForStatement()
	if forStmt == nil {
		return state
	}

	initState := state
	if forStmt.Initializer != nil {
		initState = c.checkExpr(forStmt.Initializer, state)
	}

	condTrue, condFalse := initState, initState
	if forStmt.Condition != nil {
		condTrue, condFalse = c.checkCondition(forStmt.Condition, initState)
	}

	c.jumps = append(c.jumps, jumpTarget{
		labels:      labels,
		breakable:   true,
		continuable: true,
	})
	bodyEnd := c.checkStatement(forStmt.Statement, condTrue, nil)
	target := c.jumps[len(c.jumps)-1]
	c.jumps = c.jumps[:len(c.jumps)-1]

	incrIn := mergeFlow(bodyEnd, target.contFlow)
	if forStmt.Incrementor != nil && incrIn.reachable {
		c.checkExpr(forStmt.Incrementor, incrIn)
	}

	if forStmt.Condition == nil || isAlwaysTruthyLiteral(forStmt.Condition) {
		return target.breakFlow
	}
	return mergeFlow(condFalse, target.breakFlow)
}

func (c *superChecker) checkForInOrOfStatement(stmt *ast.Node, state flowState, labels []string) flowState {
	rhsState := state
	if expr := stmt.Expression(); expr != nil {
		rhsState = c.checkExpr(expr, state)
	}

	c.jumps = append(c.jumps, jumpTarget{
		labels:      labels,
		breakable:   true,
		continuable: true,
	})
	if rhsState.reachable {
		iterState := rhsState
		if init := stmt.Initializer(); init != nil {
			iterState = c.checkExpr(init, iterState)
		}
		if body := stmt.Statement(); body != nil {
			c.checkStatement(body, iterState, nil)
		}
	}
	target := c.jumps[len(c.jumps)-1]
	c.jumps = c.jumps[:len(c.jumps)-1]

	// A for-in/for-of loop may run zero iterations.
	return mergeFlow(rhsState, target.breakFlow)
}

func (c *superChecker) checkSwitchStatement(stmt *ast.Node, state flowState, labels []string) flowState {
	testState := state
	if switchExpr := stmt.Expression(); switchExpr != nil {
		testState = c.checkExpr(switchExpr, state)
	}

	switchStmt := stmt.AsSwitchStatement()
	if switchStmt == nil || switchStmt.CaseBlock == nil {
		return testState
	}
	caseBlock := switchStmt.CaseBlock.AsCaseBlock()
	if caseBlock == nil || caseBlock.Clauses == nil || len(caseBlock.Clauses.Nodes) == 0 {
		return testState
	}

	clauses := caseBlock.Clauses.Nodes
	entryStates := make([]flowState, len(clauses))
	defaultIdx := -1

	// Pass 1: evaluate case test expressions sequentially. Every case test runs
	// until one matches, and default is entered only after all case tests fail.
	for i, clause := range clauses {
		if clause == nil {
			continue
		}
		if clause.Kind == ast.KindDefaultClause {
			defaultIdx = i
			continue
		}
		if caseClause := clause.AsCaseClause(); caseClause != nil && caseClause.Expression != nil {
			testState = c.checkExpr(caseClause.Expression, testState)
		}
		entryStates[i] = testState
	}
	if defaultIdx >= 0 {
		entryStates[defaultIdx] = testState
	}

	// Pass 2: walk each clause body exactly once, merging direct entry with
	// any reachable fallthrough from the preceding clause.
	c.jumps = append(c.jumps, jumpTarget{
		labels:      labels,
		breakable:   true,
		continuable: false,
	})
	fallthroughState := unreachableFlow
	for i, clause := range clauses {
		if clause == nil {
			continue
		}
		bodyIn := mergeFlow(entryStates[i], fallthroughState)
		fallthroughState = c.checkStatements(clause.Statements(), bodyIn)
	}
	target := c.jumps[len(c.jumps)-1]
	c.jumps = c.jumps[:len(c.jumps)-1]

	exitState := mergeFlow(target.breakFlow, fallthroughState)
	if defaultIdx < 0 {
		// Without a default clause, no case may match.
		exitState = mergeFlow(exitState, testState)
	}
	return exitState
}

func (c *superChecker) checkTryStatement(stmt *ast.Node, state flowState) flowState {
	tryStmt := stmt.AsTryStatement()
	if tryStmt == nil {
		return state
	}

	hasFinally := tryStmt.FinallyBlock != nil
	if hasFinally {
		c.finallyFrames = append(c.finallyFrames, finallyFrame{jumpDepth: len(c.jumps)})
	}

	tryEnd := state
	if tryStmt.TryBlock != nil {
		tryEnd = c.checkStatement(tryStmt.TryBlock, state, nil)
	}

	normalEnd := tryEnd
	if tryStmt.CatchClause != nil {
		catchEnd := state
		if catchClause := tryStmt.CatchClause.AsCatchClause(); catchClause != nil {
			catchState := state
			if catchClause.VariableDeclaration != nil {
				if decl := catchClause.VariableDeclaration.AsVariableDeclaration(); decl != nil && decl.Name() != nil {
					catchState = c.checkBindingPattern(decl.Name(), catchState)
				}
			}
			if catchClause.Block != nil {
				catchEnd = c.checkStatement(catchClause.Block, catchState, nil)
			}
		}
		normalEnd = mergeFlow(tryEnd, catchEnd)
	}

	if !hasFinally {
		return normalEnd
	}

	frame := c.finallyFrames[len(c.finallyFrames)-1]
	c.finallyFrames = c.finallyFrames[:len(c.finallyFrames)-1]

	// Inside finally, try/catch could have thrown before calling super(), so
	// finally sees the pre-try state merged with normal completion.
	finallyIn := mergeFlow(state, normalEnd)
	finallyOut := c.checkStatement(tryStmt.FinallyBlock, finallyIn, nil)
	if !finallyOut.reachable {
		// Abrupt completion inside finally overrides any pending completion.
		return unreachableFlow
	}

	// Propagate breaks/continues leaving try/catch through this finally.
	for _, jump := range frame.exitingJumps {
		propagated := flowState{
			reachable:   true,
			superCalled: jump.state.superCalled || finallyOut.superCalled,
		}
		c.dispatchJump(jump.targetIdx, jump.isContinue, propagated)
	}

	// Code after try/finally is only reachable if try/catch could complete
	// normally; an uncaught throw re-throws when finally ends.
	if !normalEnd.reachable {
		return unreachableFlow
	}
	return flowState{
		reachable:   true,
		superCalled: normalEnd.superCalled || finallyOut.superCalled,
	}
}

func (c *superChecker) checkVarDeclList(node *ast.Node, state flowState) flowState {
	declList := node.AsVariableDeclarationList()
	if declList == nil || declList.Declarations == nil {
		return state
	}
	for _, decl := range declList.Declarations.Nodes {
		if decl == nil || !state.reachable {
			break
		}
		varDecl := decl.AsVariableDeclaration()
		if varDecl == nil {
			continue
		}
		// Visit binding pattern before initializer, matching upstream ESLint's
		// AST traversal order (so `const { a = this.b } = super()` still reports).
		if name := varDecl.Name(); name != nil {
			state = c.checkBindingPattern(name, state)
		}
		if varDecl.Initializer != nil {
			state = c.checkExpr(varDecl.Initializer, state)
		}
	}
	return state
}

func (c *superChecker) checkBindingPattern(node *ast.Node, state flowState) flowState {
	if node == nil || !state.reachable {
		return state
	}
	if node.Kind != ast.KindObjectBindingPattern && node.Kind != ast.KindArrayBindingPattern {
		return state
	}
	bp := node.AsBindingPattern()
	if bp == nil || bp.Elements == nil {
		return state
	}
	for _, elemNode := range bp.Elements.Nodes {
		if elemNode == nil || elemNode.Kind != ast.KindBindingElement {
			continue
		}
		elem := elemNode.AsBindingElement()
		if elem == nil {
			continue
		}
		if elem.PropertyName != nil && elem.PropertyName.Kind == ast.KindComputedPropertyName {
			state = c.checkExpr(elem.PropertyName.AsComputedPropertyName().Expression, state)
		}
		if elem.Name() != nil {
			state = c.checkBindingPattern(elem.Name(), state)
		}
		if elem.Initializer != nil {
			defState := c.checkExpr(elem.Initializer, state)
			state = mergeFlow(state, defState)
		}
	}
	return state
}

// checkClassLike evaluates the parts of a nested class that execute
// synchronously in the enclosing constructor (class decorators, extends clause,
// member decorators, and computed member names), without entering member bodies,
// field initializers, or static blocks.
func (c *superChecker) checkClassLike(classNode *ast.Node, state flowState) flowState {
	if classNode == nil || !state.reachable {
		return state
	}
	for _, dec := range classNode.Decorators() {
		if dec != nil {
			state = c.checkExpr(dec.AsDecorator().Expression, state)
		}
	}
	if ext := ast.GetClassExtendsHeritageElement(classNode); ext != nil {
		if ewt := ext.AsExpressionWithTypeArguments(); ewt != nil && ewt.Expression != nil {
			state = c.checkExpr(ewt.Expression, state)
		}
	}
	for _, member := range classNode.Members() {
		if member == nil {
			continue
		}
		for _, dec := range member.Decorators() {
			if dec != nil {
				state = c.checkExpr(dec.AsDecorator().Expression, state)
			}
		}
		if name := member.Name(); name != nil && name.Kind == ast.KindComputedPropertyName {
			state = c.checkExpr(name.AsComputedPropertyName().Expression, state)
		}
	}
	return state
}

func (c *superChecker) checkExpr(expr *ast.Node, state flowState) flowState {
	if expr == nil || !state.reachable {
		return state
	}

	expr = utils.SkipAssertionsAndParens(expr)
	if expr == nil {
		return state
	}

	// Optional chain: evaluate all unparenthesized links together so
	// short-circuiting only merges at the outermost chain boundary, matching
	// ESTree's single ChainExpression wrapper.
	if ast.IsOptionalChain(expr) {
		return c.checkOptionalChain(expr, state)
	}

	// Direct super() call: evaluate arguments before marking super() called.
	if ast.IsSuperCall(expr) {
		for _, arg := range expr.Arguments() {
			if arg != nil {
				state = c.checkExpr(arg, state)
			}
		}
		if !state.reachable {
			return state
		}
		return flowState{reachable: true, superCalled: true}
	}

	switch expr.Kind {
	case ast.KindThisKeyword:
		if !state.superCalled {
			c.reportViolation(expr)
		}
		return state

	case ast.KindSuperKeyword:
		if !state.superCalled {
			c.reportViolation(expr)
		}
		return state

	case ast.KindConditionalExpression:
		cond := expr.AsConditionalExpression()
		if cond == nil {
			return state
		}
		thenIn, elseIn := c.checkCondition(cond.Condition, state)
		thenState := c.checkExpr(cond.WhenTrue, thenIn)
		elseState := c.checkExpr(cond.WhenFalse, elseIn)
		return mergeFlow(thenState, elseState)

	case ast.KindBinaryExpression:
		return c.checkBinaryExpr(expr, state)

	case ast.KindVariableDeclarationList:
		return c.checkVarDeclList(expr, state)

	case ast.KindPrefixUnaryExpression:
		return c.checkExpr(expr.AsPrefixUnaryExpression().Operand, state)

	case ast.KindPostfixUnaryExpression:
		return c.checkExpr(expr.AsPostfixUnaryExpression().Operand, state)

	case ast.KindVoidExpression, ast.KindTypeOfExpression, ast.KindDeleteExpression,
		ast.KindAwaitExpression, ast.KindSpreadElement:
		return c.checkExpr(expr.Expression(), state)

	case ast.KindYieldExpression:
		return c.checkExpr(expr.AsYieldExpression().Expression, state)

	case ast.KindCallExpression:
		calleeState := c.checkExpr(expr.Expression(), state)
		for _, arg := range expr.Arguments() {
			if arg != nil {
				calleeState = c.checkExpr(arg, calleeState)
			}
		}
		return calleeState

	case ast.KindNewExpression:
		cur := c.checkExpr(expr.Expression(), state)
		for _, arg := range expr.Arguments() {
			if arg != nil {
				cur = c.checkExpr(arg, cur)
			}
		}
		return cur

	case ast.KindPropertyAccessExpression:
		return c.checkExpr(expr.Expression(), state)

	case ast.KindElementAccessExpression:
		elem := expr.AsElementAccessExpression()
		objState := c.checkExpr(elem.Expression, state)
		return c.checkExpr(elem.ArgumentExpression, objState)

	case ast.KindArrayLiteralExpression:
		cur := state
		for _, elem := range expr.Elements() {
			if elem != nil {
				cur = c.checkExpr(elem, cur)
			}
		}
		return cur

	case ast.KindObjectLiteralExpression:
		cur := state
		for _, prop := range expr.Properties() {
			if prop == nil {
				continue
			}
			switch prop.Kind {
			case ast.KindPropertyAssignment:
				pa := prop.AsPropertyAssignment()
				if name := pa.Name(); name != nil && name.Kind == ast.KindComputedPropertyName {
					cur = c.checkExpr(name.AsComputedPropertyName().Expression, cur)
				}
				cur = c.checkExpr(pa.Initializer, cur)
			case ast.KindShorthandPropertyAssignment:
				spa := prop.AsShorthandPropertyAssignment()
				if spa.ObjectAssignmentInitializer != nil {
					defState := c.checkExpr(spa.ObjectAssignmentInitializer, cur)
					cur = mergeFlow(cur, defState)
				}
			case ast.KindSpreadAssignment:
				cur = c.checkExpr(prop.AsSpreadAssignment().Expression, cur)
			case ast.KindMethodDeclaration, ast.KindGetAccessor, ast.KindSetAccessor:
				// Method/accessor bodies create a scope boundary, but computed
				// keys are evaluated synchronously in the enclosing constructor.
				if name := prop.Name(); name != nil && name.Kind == ast.KindComputedPropertyName {
					cur = c.checkExpr(name.AsComputedPropertyName().Expression, cur)
				}
			}
		}
		return cur

	case ast.KindTemplateExpression:
		cur := state
		if tmpl := expr.AsTemplateExpression(); tmpl != nil && tmpl.TemplateSpans != nil {
			for _, span := range tmpl.TemplateSpans.Nodes {
				if span != nil && span.Kind == ast.KindTemplateSpan {
					cur = c.checkExpr(span.AsTemplateSpan().Expression, cur)
				}
			}
		}
		return cur

	case ast.KindTaggedTemplateExpression:
		tagged := expr.AsTaggedTemplateExpression()
		tagState := c.checkExpr(tagged.Tag, state)
		return c.checkExpr(tagged.Template, tagState)

	case ast.KindClassExpression:
		return c.checkClassLike(expr, state)

	case ast.KindFunctionExpression, ast.KindArrowFunction:
		// Scope boundary: function body does not execute synchronously.
		return state

	default:
		// Walk remaining expression containers (e.g. JSX elements/attributes)
		// without crossing type nodes or scope boundaries.
		if ast.IsTypeNode(expr) {
			return state
		}
		cur := state
		expr.ForEachChild(func(child *ast.Node) bool {
			if child != nil && !ast.IsTypeNode(child) {
				cur = c.checkExpr(child, cur)
			}
			return !cur.reachable
		})
		return cur
	}
}

// checkOptionalChain evaluates an entire unparenthesized optional chain from
// its base expression through every chained link. Each `?.` root captures the
// pre-link chainState into shortCircuitState, while subsequent links in the
// same chain continue receiving chainState; the short-circuit path is merged
// once at the outermost chain boundary.
func (c *superChecker) checkOptionalChain(expr *ast.Node, state flowState) flowState {
	var links []*ast.Node
	base := expr
	for base != nil && ast.IsOptionalChain(base) {
		links = append(links, base)
		switch base.Kind {
		case ast.KindPropertyAccessExpression:
			base = base.AsPropertyAccessExpression().Expression
		case ast.KindElementAccessExpression:
			base = base.AsElementAccessExpression().Expression
		case ast.KindCallExpression:
			base = base.AsCallExpression().Expression
		case ast.KindNonNullExpression:
			base = base.AsNonNullExpression().Expression
		default:
			base = nil
		}
	}

	chainState := c.checkExpr(base, state)
	shortCircuitState := unreachableFlow

	for i := len(links) - 1; i >= 0; i-- {
		link := links[i]
		if ast.IsOptionalChainRoot(link) {
			shortCircuitState = mergeFlow(shortCircuitState, chainState)
		}
		switch link.Kind {
		case ast.KindElementAccessExpression:
			chainState = c.checkExpr(link.AsElementAccessExpression().ArgumentExpression, chainState)
		case ast.KindCallExpression:
			for _, arg := range link.Arguments() {
				if arg != nil {
					chainState = c.checkExpr(arg, chainState)
				}
			}
		}
	}

	return mergeFlow(chainState, shortCircuitState)
}

// checkCondition evaluates a branching condition expression and returns the
// (trueState, falseState) flow states along its truthy and falsy outcomes.
// Mirrors ESLint's code-path test-forking semantics: parentheses are
// transparent, `&&` threads the truthy outcome into its RHS and merges falsy
// outcomes, and `||` threads the falsy outcome into its RHS and merges truthy
// outcomes.
func (c *superChecker) checkCondition(expr *ast.Node, state flowState) (flowState, flowState) {
	if expr == nil || !state.reachable {
		return state, state
	}
	expr = ast.SkipParentheses(expr)
	if expr == nil {
		return state, state
	}
	if expr.Kind == ast.KindBinaryExpression {
		if bin := expr.AsBinaryExpression(); bin != nil && bin.OperatorToken != nil {
			switch bin.OperatorToken.Kind {
			case ast.KindAmpersandAmpersandToken:
				aTrue, aFalse := c.checkCondition(bin.Left, state)
				bTrue, bFalse := c.checkCondition(bin.Right, aTrue)
				return bTrue, mergeFlow(aFalse, bFalse)
			case ast.KindBarBarToken:
				aTrue, aFalse := c.checkCondition(bin.Left, state)
				bTrue, bFalse := c.checkCondition(bin.Right, aFalse)
				return mergeFlow(aTrue, bTrue), bFalse
			}
		}
	}
	after := c.checkExpr(expr, state)
	return after, after
}

// checkNullishChain evaluates a `??` chain and returns (nonNullish, nullish) —
// the flow states when the expression short-circuits with a non-nullish value
// vs when it falls through as nullish into a subsequent `??` operand.
func (c *superChecker) checkNullishChain(expr *ast.Node, state flowState) (flowState, flowState) {
	if expr == nil || !state.reachable {
		return state, state
	}
	expr = ast.SkipParentheses(expr)
	if expr == nil {
		return state, state
	}
	if expr.Kind == ast.KindBinaryExpression {
		if bin := expr.AsBinaryExpression(); bin != nil && bin.OperatorToken != nil &&
			bin.OperatorToken.Kind == ast.KindQuestionQuestionToken {
			aNonNull, aNull := c.checkNullishChain(bin.Left, state)
			bNonNull, bNull := c.checkNullishChain(bin.Right, aNull)
			return mergeFlow(aNonNull, bNonNull), bNull
		}
	}
	after := c.checkExpr(expr, state)
	return after, after
}

func (c *superChecker) checkBinaryExpr(expr *ast.Node, state flowState) flowState {
	bin := expr.AsBinaryExpression()
	if bin == nil || bin.OperatorToken == nil {
		return state
	}

	switch bin.OperatorToken.Kind {
	case ast.KindAmpersandAmpersandToken, ast.KindBarBarToken:
		t, f := c.checkCondition(expr, state)
		return mergeFlow(t, f)

	case ast.KindQuestionQuestionToken:
		nonNull, nullish := c.checkNullishChain(expr, state)
		return mergeFlow(nonNull, nullish)

	case ast.KindAmpersandAmpersandEqualsToken, ast.KindBarBarEqualsToken, ast.KindQuestionQuestionEqualsToken:
		// Short-circuit assignment: left always evaluates; right is conditional.
		leftState := c.checkExpr(bin.Left, state)
		rightState := c.checkExpr(bin.Right, leftState)
		return mergeFlow(leftState, rightState)

	case ast.KindEqualsToken:
		leftState := c.checkExpr(bin.Left, state)
		rightState := c.checkExpr(bin.Right, leftState)
		if utils.IsDefaultValueInDestructuringAssignment(expr) {
			return mergeFlow(leftState, rightState)
		}
		return rightState

	default:
		leftState := c.checkExpr(bin.Left, state)
		return c.checkExpr(bin.Right, leftState)
	}
}
