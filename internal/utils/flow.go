package utils

import (
	"slices"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
)

// FunctionReturnAnalysis holds the result of analyzing return behavior of a function.
type FunctionReturnAnalysis struct {
	EndReachable       bool // Whether the function's end is reachable (can fall through without return/throw)
	HasReturnWithValue bool // Whether any return statement returns a value
	HasEmptyReturn     bool // Whether any return statement is empty (return;)
}

// AnalyzeFunctionReturns analyzes a function node's return behavior using
// the binder's control flow graph and ForEachReturnStatement.
// The node must be a function-like node (FunctionDeclaration, FunctionExpression,
// ArrowFunction, Constructor, MethodDeclaration, GetAccessor, SetAccessor).
//
// The binder sets EndFlowNode on function bodies only when the function end is
// reachable (i.e., some code path falls through without returning or throwing).
// If EndFlowNode is nil and the body is present, all paths return or throw.
func AnalyzeFunctionReturns(node *ast.Node) FunctionReturnAnalysis {
	result := FunctionReturnAnalysis{
		EndReachable: true,
	}

	if node == nil {
		return result
	}

	body := node.Body()
	if body == nil {
		return result
	}

	// The binder sets NodeFlagsHasImplicitReturn when the function end is reachable.
	// This flag is set at the same time as EndFlowNode, but is simpler to check.
	result.EndReachable = node.Flags&ast.NodeFlagsHasImplicitReturn != 0

	// Scan return statements (ForEachReturnStatement skips nested functions)
	ast.ForEachReturnStatement(body, func(stmt *ast.Node) bool {
		if stmt.Expression() != nil {
			result.HasReturnWithValue = true
		} else {
			result.HasEmptyReturn = true
		}
		return false
	})

	return result
}

// IsFunctionEndReachable checks if a function's end is reachable (can fall through
// without a return or throw statement). Uses the binder's NodeFlagsHasImplicitReturn flag.
func IsFunctionEndReachable(node *ast.Node) bool {
	if node == nil {
		return true
	}
	return node.Flags&ast.NodeFlagsHasImplicitReturn != 0
}

// blockThrowOutcome classifies a block's throwing and termination behavior for
// catch-clause reachability analysis.
type blockThrowOutcome uint8

const (
	// blockFallsThroughCleanly means the block cannot throw and can fall
	// through normally to subsequent statements (e.g. `{}`, `{ ; }`).
	blockFallsThroughCleanly blockThrowOutcome = iota
	// blockTerminatesCleanly means the block always exits via a non-throwing
	// terminal (break, continue, bare return, or a nested construct that does
	// the same) without throwing, making following statements and any enclosing
	// catch clause unreachable.
	blockTerminatesCleanly
	// blockMayThrow means a reachable statement in the block may raise an
	// exception before reaching a guaranteed non-throwing terminal.
	blockMayThrow
)

// BlockThrowCache memoizes per-block completion and throw-outcome results
// across repeated CanBlockThrow queries within the same source file so nested
// try/catch/finally blocks are analyzed in O(N) total time.
type BlockThrowCache struct {
	blocks     map[*ast.Node]completionSummary
	listVisits int
}

// CanBlockThrow reports whether block can throw before reaching a non-throwing
// terminal, reusing cached results for block and every nested block visited
// during prior queries on this cache.
func (c *BlockThrowCache) CanBlockThrow(block *ast.Node) bool {
	if block == nil {
		return false
	}
	if c.blocks == nil {
		c.blocks = make(map[*ast.Node]completionSummary)
	}
	a := flowAnalyzer{treatProcessExit: false, blockCache: c.blocks}
	res := a.analyzeBlock(block)
	c.listVisits += a.listVisits
	return res.throwOutcome != blockTerminatesCleanly
}

// CanBlockThrow checks if a block can throw before reaching a non-throwing
// terminal. Used to determine if a catch clause is reachable.
//
// Returns false only when the block is guaranteed to exit via a non-throwing
// terminal (break, continue, or return of an expression that cannot throw)
// without any reachable statement capable of throwing beforehand. Empty /
// fallthrough-only blocks return true, matching ESLint's code-path analysis
// where `try {} catch (e) {}` enters `catch` from the reachable end of `try`
// (`code-path-state.js` makeCatchBlock).
func CanBlockThrow(block *ast.Node) bool {
	if block == nil {
		return false
	}
	a := flowAnalyzer{treatProcessExit: false}
	return a.analyzeBlock(block).throwOutcome != blockTerminatesCleanly
}

// BlockEndsWithTerminal checks if a block's last statement is a control flow
// terminal (break/return/throw/continue), possibly nested in inner blocks.
func BlockEndsWithTerminal(block *ast.Node) bool {
	nodes := block.Statements()
	if len(nodes) == 0 {
		return false
	}
	last := nodes[len(nodes)-1]
	switch last.Kind {
	case ast.KindBreakStatement, ast.KindContinueStatement,
		ast.KindReturnStatement, ast.KindThrowStatement:
		return true
	case ast.KindBlock:
		return BlockEndsWithTerminal(last)
	}
	return false
}

// skipOEKParentheses strips only parentheses when walking outer expressions.
const skipOEKParentheses = ast.OEKParentheses

// IsFunctionLikeContainer reports whether node introduces a new function scope.
// Covers function declarations/expressions, arrow functions, methods, getters,
// setters, and constructors. Use this to stop traversals at function boundaries.
func IsFunctionLikeContainer(node *ast.Node) bool {
	if node == nil {
		return false
	}
	switch node.Kind {
	case ast.KindFunctionDeclaration, ast.KindFunctionExpression, ast.KindArrowFunction,
		ast.KindMethodDeclaration, ast.KindGetAccessor, ast.KindSetAccessor, ast.KindConstructor:
		return true
	}
	return false
}

// Completion represents the control-flow completion kind of a statement.
type Completion int

const (
	CompletionFallsThrough Completion = iota // execution continues normally to the next statement
	CompletionTerminates                     // return / throw / process.exit terminates the function
	CompletionStops                          // break / continue exits the current loop or switch arm
)

// completionSummary captures both the exact set of reachable control-flow exits
// and the catch-reachability throw outcome of a statement or statement list in
// a single O(AST size) bottom-up pass. Every statement list and AST node is
// visited at most once, avoiding exponential re-traversal on nested `try` blocks.
// Label slices remain nil for unlabeled code so the common path allocates nothing.
//
// `exemptedExit` and `splitsSegment` track the `process.exit()` / `process.abort()`
// exemption separately from jump reachability, matching eslint-plugin-promise's
// per-segment `good` flag in ESLint's code-path graph: a `process.exit()` call
// does not hide subsequent `break`/`continue` jumps or survive across control-flow
// merge segments created by enclosing `if`/`switch`/`try`/loop/labeled-break joins.
type completionSummary struct {
	fallsThrough      bool
	exemptedExit      bool
	splitsSegment     bool
	terminates        bool
	breakUnlabeled    bool
	continueUnlabeled bool
	breakLabels       []string
	continueLabels    []string
	throwOutcome      blockThrowOutcome
}

type flowAnalyzer struct {
	treatProcessExit bool
	blockCache       map[*ast.Node]completionSummary
	listVisits       int
	exprVisits       int
}

func (s completionSummary) cloneLabels() completionSummary {
	if len(s.breakLabels) > 0 {
		s.breakLabels = slices.Clone(s.breakLabels)
	}
	if len(s.continueLabels) > 0 {
		s.continueLabels = slices.Clone(s.continueLabels)
	}
	return s
}

func (a *flowAnalyzer) analyzeBlock(block *ast.Node) completionSummary {
	if block == nil {
		return completionSummary{fallsThrough: true, throwOutcome: blockFallsThroughCleanly}
	}
	if a.blockCache != nil {
		if cached, ok := a.blockCache[block]; ok {
			return cached.cloneLabels()
		}
	}
	res := a.analyzeStatementList(block.Statements())
	if a.blockCache != nil {
		a.blockCache[block] = res.cloneLabels()
	}
	return res
}

func (s completionSummary) hasOpenJump() bool {
	return s.breakUnlabeled || s.continueUnlabeled || len(s.breakLabels) > 0 || len(s.continueLabels) > 0
}

func (s completionSummary) toCompletion() Completion {
	if s.fallsThrough {
		if s.exemptedExit && !s.hasOpenJump() {
			return CompletionTerminates
		}
		return CompletionFallsThrough
	}
	if s.hasOpenJump() {
		return CompletionStops
	}
	if s.terminates {
		return CompletionTerminates
	}
	return CompletionFallsThrough
}

func (s *completionSummary) mergeExits(other completionSummary) {
	if other.terminates {
		s.terminates = true
	}
	if other.breakUnlabeled {
		s.breakUnlabeled = true
	}
	if other.continueUnlabeled {
		s.continueUnlabeled = true
	}
	for _, label := range other.breakLabels {
		if !slices.Contains(s.breakLabels, label) {
			s.breakLabels = append(s.breakLabels, label)
		}
	}
	for _, label := range other.continueLabels {
		if !slices.Contains(s.continueLabels, label) {
			s.continueLabels = append(s.continueLabels, label)
		}
	}
}

func (s *completionSummary) mergeAll(other completionSummary) {
	if other.fallsThrough {
		s.fallsThrough = true
	}
	s.mergeExits(other)
}

func (s *completionSummary) removeBreakLabel(label string) bool {
	idx := slices.Index(s.breakLabels, label)
	if idx < 0 {
		return false
	}
	s.breakLabels = slices.Delete(s.breakLabels, idx, idx+1)
	return true
}

func (s *completionSummary) removeContinueLabel(label string) bool {
	idx := slices.Index(s.continueLabels, label)
	if idx < 0 {
		return false
	}
	s.continueLabels = slices.Delete(s.continueLabels, idx, idx+1)
	return true
}

// StatementListCompletion returns the completion of executing a sequence of
// statements in order in a single linear pass.
func StatementListCompletion(statements []*ast.Node) Completion {
	a := flowAnalyzer{treatProcessExit: true}
	return a.analyzeStatementList(statements).toCompletion()
}

// StatementCompletion returns the control-flow completion of a single statement,
// recursively analyzing compound statements (if/try/switch/loops/labels) in a
// single linear pass. process.exit() and process.abort() are treated as
// CompletionTerminates.
func StatementCompletion(stmt *ast.Node) Completion {
	a := flowAnalyzer{treatProcessExit: true}
	return a.analyzeStatement(stmt).toCompletion()
}

func (a *flowAnalyzer) analyzeStatementList(statements []*ast.Node) completionSummary {
	a.listVisits++
	acc := completionSummary{fallsThrough: true, throwOutcome: blockFallsThroughCleanly}
	for _, stmt := range statements {
		if !acc.fallsThrough {
			break
		}
		cur := a.analyzeStatement(stmt)
		acc.mergeExits(cur)
		if acc.throwOutcome == blockFallsThroughCleanly {
			acc.throwOutcome = cur.throwOutcome
		}
		if cur.fallsThrough {
			if cur.splitsSegment {
				acc.splitsSegment = true
				acc.exemptedExit = cur.exemptedExit
			} else if cur.exemptedExit {
				acc.exemptedExit = true
			}
		} else {
			acc.fallsThrough = false
			acc.exemptedExit = false
		}
	}
	return acc
}

func (a *flowAnalyzer) analyzeStatement(stmt *ast.Node) completionSummary {
	if stmt == nil {
		return completionSummary{fallsThrough: true, throwOutcome: blockFallsThroughCleanly}
	}
	switch stmt.Kind {
	case ast.KindReturnStatement:
		rs := stmt.AsReturnStatement()
		outcome := blockTerminatesCleanly
		if rs != nil && rs.Expression != nil && !a.analyzeExpressionThrow(rs.Expression).cannotThrow {
			outcome = blockMayThrow
		}
		return completionSummary{terminates: true, throwOutcome: outcome}

	case ast.KindThrowStatement:
		return completionSummary{terminates: true, throwOutcome: blockMayThrow}

	case ast.KindBreakStatement:
		bs := stmt.AsBreakStatement()
		if bs != nil && bs.Label != nil {
			return completionSummary{breakLabels: []string{bs.Label.Text()}, throwOutcome: blockTerminatesCleanly}
		}
		return completionSummary{breakUnlabeled: true, throwOutcome: blockTerminatesCleanly}

	case ast.KindContinueStatement:
		cs := stmt.AsContinueStatement()
		if cs != nil && cs.Label != nil {
			return completionSummary{continueLabels: []string{cs.Label.Text()}, throwOutcome: blockTerminatesCleanly}
		}
		return completionSummary{continueUnlabeled: true, throwOutcome: blockTerminatesCleanly}

	case ast.KindEmptyStatement, ast.KindFunctionDeclaration,
		ast.KindTypeAliasDeclaration, ast.KindInterfaceDeclaration:
		return completionSummary{fallsThrough: true, throwOutcome: blockFallsThroughCleanly}

	case ast.KindExpressionStatement:
		if a.treatProcessExit && isProcessExitOrAbortCall(stmt.AsExpressionStatement().Expression) {
			return completionSummary{fallsThrough: true, exemptedExit: true, throwOutcome: blockMayThrow}
		}
		outcome := blockMayThrow
		if a.statementCannotThrow(stmt) {
			outcome = blockFallsThroughCleanly
		}
		return completionSummary{fallsThrough: true, throwOutcome: outcome}

	case ast.KindVariableStatement:
		outcome := blockMayThrow
		if a.statementCannotThrow(stmt) {
			outcome = blockFallsThroughCleanly
		}
		return completionSummary{fallsThrough: true, throwOutcome: outcome}

	case ast.KindBlock:
		return a.analyzeBlock(stmt)

	case ast.KindIfStatement:
		ifStmt := stmt.AsIfStatement()
		if ifStmt == nil {
			return completionSummary{fallsThrough: true, throwOutcome: blockMayThrow}
		}
		res := a.analyzeStatement(ifStmt.ThenStatement)
		if ifStmt.ElseStatement == nil {
			res.fallsThrough = true
		} else {
			res.mergeAll(a.analyzeStatement(ifStmt.ElseStatement))
		}
		if res.fallsThrough {
			res.splitsSegment = true
			res.exemptedExit = false
		}
		res.throwOutcome = blockMayThrow
		return res

	case ast.KindTryStatement:
		return a.analyzeTryStatementCompletion(stmt.AsTryStatement())

	case ast.KindSwitchStatement:
		res := a.analyzeSwitchStatementCompletion(stmt.AsSwitchStatement())
		res.throwOutcome = blockMayThrow
		return res

	case ast.KindWhileStatement:
		whileStmt := stmt.AsWhileStatement()
		if whileStmt == nil {
			return completionSummary{fallsThrough: true, throwOutcome: blockMayThrow}
		}
		res := a.analyzePreTestLoopCompletion(stmt, whileStmt.Statement, isTruthyLiteral(whileStmt.Expression))
		res.throwOutcome = blockMayThrow
		return res

	case ast.KindForStatement:
		forStmt := stmt.AsForStatement()
		if forStmt == nil {
			return completionSummary{fallsThrough: true, throwOutcome: blockMayThrow}
		}
		isInfinite := forStmt.Condition == nil || isTruthyLiteral(forStmt.Condition)
		res := a.analyzePreTestLoopCompletion(stmt, forStmt.Statement, isInfinite)
		res.throwOutcome = blockMayThrow
		return res

	case ast.KindForInStatement, ast.KindForOfStatement:
		forInOrOf := stmt.AsForInOrOfStatement()
		if forInOrOf == nil {
			return completionSummary{fallsThrough: true, throwOutcome: blockMayThrow}
		}
		s := a.analyzeStatement(forInOrOf.Statement)
		consumeLoopContinues(&s, stmt)
		s.breakUnlabeled = false
		s.fallsThrough = true
		s.splitsSegment = true
		s.exemptedExit = false
		s.throwOutcome = blockMayThrow
		return s

	case ast.KindDoStatement:
		doStmt := stmt.AsDoStatement()
		if doStmt == nil {
			return completionSummary{fallsThrough: true, throwOutcome: blockMayThrow}
		}
		s := a.analyzeStatement(doStmt.Statement)
		bodyCanLoop := s.fallsThrough
		if consumeLoopContinues(&s, stmt) {
			bodyCanLoop = true
		}
		brokeOut := s.breakUnlabeled
		s.breakUnlabeled = false
		if isTruthyLiteral(doStmt.Expression) {
			s.fallsThrough = brokeOut
			if bodyCanLoop {
				s.terminates = true
			}
		} else {
			s.fallsThrough = brokeOut || bodyCanLoop
		}
		if s.fallsThrough {
			s.splitsSegment = true
			s.exemptedExit = false
		}
		s.throwOutcome = blockMayThrow
		return s

	case ast.KindLabeledStatement:
		labeledStmt := stmt.AsLabeledStatement()
		if labeledStmt == nil || labeledStmt.Statement == nil {
			return completionSummary{fallsThrough: true, throwOutcome: blockMayThrow}
		}
		s := a.analyzeStatement(labeledStmt.Statement)
		if labeledStmt.Label != nil {
			label := labeledStmt.Label.Text()
			if s.removeBreakLabel(label) {
				s.fallsThrough = true
				s.splitsSegment = true
				s.exemptedExit = false
			}
			s.removeContinueLabel(label)
		}
		s.throwOutcome = blockMayThrow
		return s

	case ast.KindWithStatement:
		withStmt := stmt.AsWithStatement()
		if withStmt == nil {
			return completionSummary{fallsThrough: true, throwOutcome: blockMayThrow}
		}
		s := a.analyzeStatement(withStmt.Statement)
		s.throwOutcome = blockMayThrow
		return s

	default:
		return completionSummary{fallsThrough: true, throwOutcome: blockMayThrow}
	}
}

func (a *flowAnalyzer) analyzePreTestLoopCompletion(loop *ast.Node, body *ast.Node, alwaysEnters bool) completionSummary {
	s := a.analyzeStatement(body)
	bodyCanLoop := s.fallsThrough
	if consumeLoopContinues(&s, loop) {
		bodyCanLoop = true
	}
	brokeOut := s.breakUnlabeled
	s.breakUnlabeled = false
	if alwaysEnters {
		s.fallsThrough = brokeOut
		if bodyCanLoop {
			s.terminates = true
		}
	} else {
		s.fallsThrough = true
	}
	if s.fallsThrough {
		s.splitsSegment = true
		s.exemptedExit = false
	}
	return s
}

func consumeLoopContinues(s *completionSummary, loop *ast.Node) bool {
	consumed := s.continueUnlabeled
	s.continueUnlabeled = false
	for p := loop.Parent; p != nil && p.Kind == ast.KindLabeledStatement; p = p.Parent {
		if lbl := p.AsLabeledStatement(); lbl != nil && lbl.Label != nil {
			if s.removeContinueLabel(lbl.Label.Text()) {
				consumed = true
			}
		}
	}
	return consumed
}

func (a *flowAnalyzer) analyzeTryStatementCompletion(tryStmt *ast.TryStatement) completionSummary {
	if tryStmt == nil {
		return completionSummary{fallsThrough: true, throwOutcome: blockMayThrow}
	}
	var tryS completionSummary
	if tryStmt.TryBlock == nil {
		tryS = completionSummary{fallsThrough: true, throwOutcome: blockFallsThroughCleanly}
	} else {
		tryS = a.analyzeBlock(tryStmt.TryBlock)
	}

	tcS := tryS
	hasCatch := tryStmt.CatchClause != nil
	catchThrow := blockFallsThroughCleanly
	if hasCatch && tryS.throwOutcome != blockTerminatesCleanly {
		cc := tryStmt.CatchClause.AsCatchClause()
		var cS completionSummary
		if cc == nil || cc.Block == nil {
			cS = completionSummary{fallsThrough: true, throwOutcome: blockMayThrow}
		} else {
			cS = a.analyzeBlock(cc.Block)
			if cc.VariableDeclaration != nil {
				if vd := cc.VariableDeclaration.AsVariableDeclaration(); vd != nil && vd.Name() != nil && !ast.IsIdentifier(vd.Name()) {
					// Destructuring a caught value can itself throw.
					cS.throwOutcome = blockMayThrow
				}
			}
		}
		tcS.mergeAll(cS)
		catchThrow = cS.throwOutcome
	}

	var tcThrow blockThrowOutcome
	switch {
	case tryS.throwOutcome == blockTerminatesCleanly:
		tcThrow = blockTerminatesCleanly
	case !hasCatch:
		tcThrow = tryS.throwOutcome
	case catchThrow == blockMayThrow:
		tcThrow = blockMayThrow
	case tryS.throwOutcome == blockMayThrow && catchThrow == blockTerminatesCleanly && !tryS.fallsThrough:
		tcThrow = blockTerminatesCleanly
	default:
		tcThrow = blockFallsThroughCleanly
	}
	tcS.throwOutcome = tcThrow

	if tryStmt.FinallyBlock == nil {
		if tcS.fallsThrough {
			tcS.splitsSegment = true
			tcS.exemptedExit = false
		}
		return tcS
	}

	fS := a.analyzeBlock(tryStmt.FinallyBlock)
	var finalThrow blockThrowOutcome
	switch fS.throwOutcome {
	case blockMayThrow:
		finalThrow = blockMayThrow
	case blockTerminatesCleanly:
		// A non-throwing terminal in finally overrides any exception from
		// try/catch and exits the enclosing block cleanly.
		finalThrow = blockTerminatesCleanly
	default:
		finalThrow = tcThrow
	}

	if !fS.fallsThrough {
		// Finally never completes normally, completely overriding try/catch.
		fS.throwOutcome = finalThrow
		return fS
	}
	tcS.mergeExits(fS)
	tcS.throwOutcome = finalThrow
	if tcS.fallsThrough {
		tcS.splitsSegment = true
		tcS.exemptedExit = false
	}
	return tcS
}

func (a *flowAnalyzer) analyzeSwitchStatementCompletion(switchStmt *ast.SwitchStatement) completionSummary {
	if switchStmt == nil || switchStmt.CaseBlock == nil {
		return completionSummary{fallsThrough: true}
	}
	caseBlock := switchStmt.CaseBlock.AsCaseBlock()
	if caseBlock == nil || caseBlock.Clauses == nil || len(caseBlock.Clauses.Nodes) == 0 {
		return completionSummary{fallsThrough: true}
	}
	clauses := caseBlock.Clauses.Nodes
	hasDefault := false
	hasCase := false
	for _, clause := range clauses {
		if clause == nil {
			continue
		}
		switch clause.Kind {
		case ast.KindDefaultClause:
			hasDefault = true
		case ast.KindCaseClause:
			hasCase = true
		}
	}

	sw := completionSummary{fallsThrough: !hasDefault}
	next := completionSummary{fallsThrough: true}
	for i := len(clauses) - 1; i >= 0; i-- {
		clause := clauses[i]
		var c completionSummary
		if clause == nil {
			c = completionSummary{fallsThrough: true}
		} else if clauseData := clause.CaseOrDefaultClauseData(); clauseData == nil || clauseData.Statements == nil {
			c = completionSummary{fallsThrough: true}
		} else {
			c = a.analyzeStatementList(clauseData.Statements.Nodes)
		}
		if c.fallsThrough {
			c.mergeExits(next)
			c.fallsThrough = next.fallsThrough
		}
		next = c
		sw.mergeAll(c)
	}
	brokeOut := sw.breakUnlabeled
	if brokeOut {
		sw.breakUnlabeled = false
		sw.fallsThrough = true
	}
	if sw.fallsThrough {
		// ESLint only keeps the single default clause's own segment as final
		// when there are no `case` forks and no `break` joins.
		if !hasCase && !brokeOut && hasDefault && len(clauses) == 1 && next.exemptedExit {
			sw.exemptedExit = true
			sw.splitsSegment = next.splitsSegment
		} else {
			sw.splitsSegment = true
			sw.exemptedExit = false
		}
	}
	return sw
}

func isTruthyLiteral(expr *ast.Node) bool {
	if expr == nil {
		return false
	}
	expr = ast.SkipOuterExpressions(expr, skipOEKParentheses)
	if expr == nil {
		return false
	}
	switch expr.Kind {
	case ast.KindTrueKeyword:
		return true
	case ast.KindNumericLiteral:
		return NormalizeNumericLiteral(expr.AsNumericLiteral().Text) != "0"
	case ast.KindStringLiteral:
		return expr.AsStringLiteral().Text != ""
	case ast.KindNoSubstitutionTemplateLiteral:
		return expr.AsNoSubstitutionTemplateLiteral().Text != ""
	default:
		return false
	}
}

func isProcessExitOrAbortCall(expr *ast.Node) bool {
	if expr == nil {
		return false
	}
	expr = ast.SkipOuterExpressions(expr, skipOEKParentheses)
	if expr == nil || !ast.IsCallExpression(expr) {
		return false
	}
	callExpr := expr.AsCallExpression().Expression
	if callExpr == nil {
		return false
	}
	callee := ast.SkipOuterExpressions(callExpr, skipOEKParentheses)
	if callee == nil || !ast.IsPropertyAccessExpression(callee) {
		return false
	}
	prop := callee.AsPropertyAccessExpression()
	name := prop.Name()
	if name == nil || !ast.IsIdentifier(name) || (name.AsIdentifier().Text != "exit" && name.AsIdentifier().Text != "abort") {
		return false
	}
	if prop.Expression == nil {
		return false
	}
	object := ast.SkipOuterExpressions(prop.Expression, skipOEKParentheses)
	return object != nil && ast.IsIdentifier(object) && object.AsIdentifier().Text == "process"
}

// exprValueKind is a bitmask tracking the possible runtime value categories of
// an expression known not to throw, used in a single bottom-up pass to detect
// operator-induced exceptions (BigInt domain/mixing errors, unary `+` on
// BigInt, `in` on non-objects, `await` on thenables/objects, and ToPrimitive
// calls on objects).
type exprValueKind uint8

const (
	exprKindString exprValueKind = 1 << iota
	exprKindNumber
	exprKindBoolean
	exprKindNull
	exprKindUndefined
	exprKindBigInt
	exprKindObject

	exprKindNullish            = exprKindNull | exprKindUndefined
	exprKindNonBigIntPrimitive = exprKindString | exprKindNumber | exprKindBoolean | exprKindNullish
	exprKindPrimitive          = exprKindNonBigIntPrimitive | exprKindBigInt
	exprKindAny                = exprKindPrimitive | exprKindObject
)

func (k exprValueKind) isPrimitive() bool {
	return k != 0 && k&^exprKindPrimitive == 0
}

func (k exprValueKind) isNonBigIntPrimitive() bool {
	return k != 0 && k&^exprKindNonBigIntPrimitive == 0
}

func (k exprValueKind) isNullishOnly() bool {
	return k != 0 && k&^exprKindNullish == 0
}

func (k exprValueKind) isBigIntOnly() bool {
	return k == exprKindBigInt
}

func (k exprValueKind) isStringOnly() bool {
	return k == exprKindString
}

func (k exprValueKind) isObjectOnly() bool {
	return k == exprKindObject
}

type exprThrowInfo struct {
	cannotThrow   bool
	kind          exprValueKind
	nonZeroBigInt bool // true only when kind == exprKindBigInt and value is known != 0n
	nonNegBigInt  bool // true only when kind == exprKindBigInt and value is known >= 0n
}

// statementCannotThrow reports whether a non-terminating statement preceding a
// terminal in a try/finally block cannot throw. Only simple side-effect-free
// forms qualify; anything else is treated conservatively as possibly throwing.
func (a *flowAnalyzer) statementCannotThrow(stmt *ast.Node) bool {
	switch stmt.Kind {
	case ast.KindEmptyStatement, ast.KindFunctionDeclaration,
		ast.KindTypeAliasDeclaration, ast.KindInterfaceDeclaration:
		return true
	case ast.KindExpressionStatement:
		return a.analyzeExpressionThrow(stmt.AsExpressionStatement().Expression).cannotThrow
	case ast.KindVariableStatement:
		list := stmt.AsVariableStatement().DeclarationList
		if list == nil || ast.IsVarUsing(list) || ast.IsVarAwaitUsing(list) {
			// `using` / `await using` invokes AddDisposableResource and may throw TypeError.
			return false
		}
		for _, d := range list.AsVariableDeclarationList().Declarations.Nodes {
			if d == nil {
				return false
			}
			decl := d.AsVariableDeclaration()
			if name := decl.Name(); name == nil || !ast.IsIdentifier(name) {
				return false
			}
			if decl.Initializer != nil && !a.analyzeExpressionThrow(decl.Initializer).cannotThrow {
				return false
			}
		}
		return true
	default:
		return false
	}
}

func (a *flowAnalyzer) memberNameCannotThrow(name *ast.Node) bool {
	if name == nil || !ast.IsComputedPropertyName(name) {
		return true
	}
	// Computed property names invoke ToPropertyKey -> ToPrimitive on objects.
	info := a.analyzeExpressionThrow(name.AsComputedPropertyName().Expression)
	return info.cannotThrow && info.kind.isPrimitive()
}

func hasDecoratorModifier(node *ast.Node) bool {
	if node == nil {
		return false
	}
	mods := node.Modifiers()
	if mods == nil {
		return false
	}
	for _, mod := range mods.Nodes {
		if mod != nil && mod.Kind == ast.KindDecorator {
			return true
		}
	}
	return false
}

func staticMemberNameMayBePrototype(name *ast.Node) bool {
	if name == nil {
		return false
	}
	switch name.Kind {
	case ast.KindIdentifier:
		return name.AsIdentifier().Text == "prototype"
	case ast.KindStringLiteral:
		return name.AsStringLiteral().Text == "prototype"
	case ast.KindNumericLiteral, ast.KindBigIntLiteral, ast.KindPrivateIdentifier:
		return false
	case ast.KindComputedPropertyName:
		expr := name.AsComputedPropertyName().Expression
		if expr == nil {
			return true
		}
		expr = ast.SkipOuterExpressions(expr, ast.OEKParentheses|ast.OEKAssertions)
		if expr == nil {
			return true
		}
		switch expr.Kind {
		case ast.KindStringLiteral:
			return expr.AsStringLiteral().Text == "prototype"
		case ast.KindNoSubstitutionTemplateLiteral:
			return expr.AsNoSubstitutionTemplateLiteral().Text == "prototype"
		case ast.KindNumericLiteral, ast.KindBigIntLiteral,
			ast.KindTrueKeyword, ast.KindFalseKeyword, ast.KindNullKeyword:
			return false
		default:
			// Dynamic computed keys like `'proto' + 'type'` may evaluate to "prototype".
			return true
		}
	default:
		return false
	}
}

// inDerivedConstructor reports whether node's lexical `this` binding belongs to
// a derived class constructor (where reading `this` before `super()` throws
// ReferenceError). Arrow functions inherit `this` lexically, and computed
// member names, decorators, and class `extends` clauses evaluate in the
// enclosing scope rather than the member/class body; all other function,
// method/accessor/field initializer, and static-block boundaries establish
// their own `this`.
func inDerivedConstructor(node *ast.Node) bool {
	inParamDecorator := false
	for prev, cur := node, node.Parent; cur != nil; prev, cur = cur, cur.Parent {
		switch cur.Kind {
		case ast.KindParameter:
			inParamDecorator = prev.Kind == ast.KindDecorator
		case ast.KindConstructor:
			if inParamDecorator {
				inParamDecorator = false
				continue
			}
			parent := cur.Parent
			return parent != nil &&
				(parent.Kind == ast.KindClassDeclaration || parent.Kind == ast.KindClassExpression) &&
				ast.GetClassExtendsHeritageElement(parent) != nil
		case ast.KindMethodDeclaration, ast.KindGetAccessor, ast.KindSetAccessor,
			ast.KindPropertyDeclaration:
			if inParamDecorator || prev == cur.Name() || prev.Kind == ast.KindDecorator {
				inParamDecorator = false
				continue
			}
			return false
		case ast.KindArrowFunction:
			inParamDecorator = false
			continue
		case ast.KindFunctionDeclaration, ast.KindFunctionExpression,
			ast.KindClassStaticBlockDeclaration, ast.KindSourceFile:
			return false
		default:
			inParamDecorator = false
		}
	}
	return false
}

func isNonZeroBigIntLiteralText(text string) bool {
	text = strings.TrimSuffix(text, "n")
	if len(text) >= 2 && text[0] == '0' {
		switch text[1] {
		case 'x', 'X', 'b', 'B', 'o', 'O':
			text = text[2:]
		}
	}
	for i := range len(text) {
		if text[i] != '0' && text[i] != '_' {
			return true
		}
	}
	return false
}

// analyzeExpressionThrow classifies whether evaluating expr cannot throw and
// computes its runtime value kind in a single bottom-up O(N) pass. It mirrors
// ESLint's code-path-analyzer whitelist while accounting for runtime throwing
// operations (class static blocks / throwing static initializers, object spread
// invoking getters, awaiting thenables/objects, `in` on non-objects,
// `instanceof`, ToPrimitive on objects, and BigInt domain/mixing errors).
func (a *flowAnalyzer) analyzeExpressionThrow(expr *ast.Node) exprThrowInfo {
	if expr == nil {
		return exprThrowInfo{}
	}
	expr = ast.SkipOuterExpressions(expr, ast.OEKParentheses|ast.OEKAssertions)
	if expr == nil {
		return exprThrowInfo{}
	}
	a.exprVisits++
	switch expr.Kind {
	case ast.KindNumericLiteral:
		return exprThrowInfo{cannotThrow: true, kind: exprKindNumber}
	case ast.KindStringLiteral, ast.KindNoSubstitutionTemplateLiteral:
		return exprThrowInfo{cannotThrow: true, kind: exprKindString}
	case ast.KindBigIntLiteral:
		return exprThrowInfo{
			cannotThrow:   true,
			kind:          exprKindBigInt,
			nonZeroBigInt: isNonZeroBigIntLiteralText(expr.AsBigIntLiteral().Text),
			nonNegBigInt:  true,
		}
	case ast.KindTrueKeyword, ast.KindFalseKeyword:
		return exprThrowInfo{cannotThrow: true, kind: exprKindBoolean}
	case ast.KindNullKeyword:
		return exprThrowInfo{cannotThrow: true, kind: exprKindNull}
	case ast.KindOmittedExpression:
		return exprThrowInfo{cannotThrow: true, kind: exprKindUndefined}
	case ast.KindRegularExpressionLiteral, ast.KindArrowFunction, ast.KindFunctionExpression:
		return exprThrowInfo{cannotThrow: true, kind: exprKindObject}
	case ast.KindThisKeyword:
		if inDerivedConstructor(expr) {
			// GetThisBinding before super() in a derived constructor throws ReferenceError.
			return exprThrowInfo{}
		}
		return exprThrowInfo{cannotThrow: true, kind: exprKindAny}

	case ast.KindPrefixUnaryExpression:
		unary := expr.AsPrefixUnaryExpression()
		operand := a.analyzeExpressionThrow(unary.Operand)
		if !operand.cannotThrow {
			return exprThrowInfo{}
		}
		switch unary.Operator {
		case ast.KindExclamationToken:
			return exprThrowInfo{cannotThrow: true, kind: exprKindBoolean}
		case ast.KindPlusToken:
			// Unary `+` throws TypeError on BigInt and calls ToNumber on objects.
			if !operand.kind.isNonBigIntPrimitive() {
				return exprThrowInfo{}
			}
			return exprThrowInfo{cannotThrow: true, kind: exprKindNumber}
		case ast.KindMinusToken:
			if !operand.kind.isPrimitive() {
				return exprThrowInfo{}
			}
			if operand.kind.isBigIntOnly() {
				return exprThrowInfo{
					cannotThrow:   true,
					kind:          exprKindBigInt,
					nonZeroBigInt: operand.nonZeroBigInt,
					nonNegBigInt:  false,
				}
			}
			if operand.kind.isNonBigIntPrimitive() {
				return exprThrowInfo{cannotThrow: true, kind: exprKindNumber}
			}
			return exprThrowInfo{cannotThrow: true, kind: exprKindBigInt | exprKindNumber}
		case ast.KindTildeToken:
			if !operand.kind.isPrimitive() {
				return exprThrowInfo{}
			}
			if operand.kind.isBigIntOnly() {
				return exprThrowInfo{cannotThrow: true, kind: exprKindBigInt}
			}
			if operand.kind.isNonBigIntPrimitive() {
				return exprThrowInfo{cannotThrow: true, kind: exprKindNumber}
			}
			return exprThrowInfo{cannotThrow: true, kind: exprKindBigInt | exprKindNumber}
		default:
			return exprThrowInfo{}
		}

	case ast.KindVoidExpression:
		if !a.analyzeExpressionThrow(expr.AsVoidExpression().Expression).cannotThrow {
			return exprThrowInfo{}
		}
		return exprThrowInfo{cannotThrow: true, kind: exprKindUndefined}

	case ast.KindTypeOfExpression:
		if !a.analyzeExpressionThrow(expr.AsTypeOfExpression().Expression).cannotThrow {
			return exprThrowInfo{}
		}
		return exprThrowInfo{cannotThrow: true, kind: exprKindString}

	case ast.KindDeleteExpression:
		if !a.analyzeExpressionThrow(expr.AsDeleteExpression().Expression).cannotThrow {
			return exprThrowInfo{}
		}
		return exprThrowInfo{cannotThrow: true, kind: exprKindBoolean}

	case ast.KindAwaitExpression:
		// Awaiting an object/thenable resolves its `.then` method and may reject.
		// Only proven primitives resolve synchronously without accessing `.then`.
		awaited := a.analyzeExpressionThrow(expr.AsAwaitExpression().Expression)
		if !awaited.cannotThrow || !awaited.kind.isPrimitive() {
			return exprThrowInfo{}
		}
		return awaited

	case ast.KindBinaryExpression:
		return a.analyzeBinaryExpressionThrow(expr.AsBinaryExpression())

	case ast.KindConditionalExpression:
		cond := expr.AsConditionalExpression()
		if !a.analyzeExpressionThrow(cond.Condition).cannotThrow {
			return exprThrowInfo{}
		}
		whenTrue := a.analyzeExpressionThrow(cond.WhenTrue)
		if !whenTrue.cannotThrow {
			return exprThrowInfo{}
		}
		whenFalse := a.analyzeExpressionThrow(cond.WhenFalse)
		if !whenFalse.cannotThrow {
			return exprThrowInfo{}
		}
		return exprThrowInfo{
			cannotThrow:   true,
			kind:          whenTrue.kind | whenFalse.kind,
			nonZeroBigInt: whenTrue.nonZeroBigInt && whenFalse.nonZeroBigInt,
			nonNegBigInt:  whenTrue.nonNegBigInt && whenFalse.nonNegBigInt,
		}

	case ast.KindObjectLiteralExpression:
		for _, prop := range expr.AsObjectLiteralExpression().Properties.Nodes {
			if prop == nil {
				return exprThrowInfo{}
			}
			switch prop.Kind {
			case ast.KindPropertyAssignment:
				pa := prop.AsPropertyAssignment()
				if !a.memberNameCannotThrow(pa.Name()) || !a.analyzeExpressionThrow(pa.Initializer).cannotThrow {
					return exprThrowInfo{}
				}
			case ast.KindMethodDeclaration, ast.KindGetAccessor, ast.KindSetAccessor:
				if !a.memberNameCannotThrow(prop.Name()) {
					return exprThrowInfo{}
				}
			default:
				// SpreadAssignment invokes getters via CopyDataProperties and
				// ShorthandPropertyAssignment reads a binding; both can throw.
				return exprThrowInfo{}
			}
		}
		return exprThrowInfo{cannotThrow: true, kind: exprKindObject}

	case ast.KindClassExpression:
		ce := expr.AsClassExpression()
		if ce == nil || hasDecoratorModifier(expr) {
			return exprThrowInfo{}
		}
		if ce.HeritageClauses != nil && len(ce.HeritageClauses.Nodes) > 0 {
			return exprThrowInfo{}
		}
		if ce.Members != nil {
			for _, member := range ce.Members.Nodes {
				if member == nil || hasDecoratorModifier(member) || !a.memberNameCannotThrow(member.Name()) {
					return exprThrowInfo{}
				}
				if member.Kind != ast.KindClassStaticBlockDeclaration && ast.HasStaticModifier(member) && staticMemberNameMayBePrototype(member.Name()) {
					// Defining a static member named "prototype" throws TypeError
					// because the constructor's own .prototype property is non-configurable.
					return exprThrowInfo{}
				}
				switch member.Kind {
				case ast.KindClassStaticBlockDeclaration:
					// Static blocks execute synchronously during ClassDefinitionEvaluation.
					return exprThrowInfo{}
				case ast.KindPropertyDeclaration:
					if ast.IsStatic(member) {
						if pd := member.AsPropertyDeclaration(); pd != nil && pd.Initializer != nil && !a.analyzeExpressionThrow(pd.Initializer).cannotThrow {
							return exprThrowInfo{}
						}
					}
				}
			}
		}
		return exprThrowInfo{cannotThrow: true, kind: exprKindObject}

	case ast.KindArrayLiteralExpression:
		for _, el := range expr.AsArrayLiteralExpression().Elements.Nodes {
			if el == nil || el.Kind == ast.KindSpreadElement || !a.analyzeExpressionThrow(el).cannotThrow {
				return exprThrowInfo{}
			}
		}
		return exprThrowInfo{cannotThrow: true, kind: exprKindObject}

	case ast.KindTemplateExpression:
		for _, span := range expr.AsTemplateExpression().TemplateSpans.Nodes {
			if span == nil {
				return exprThrowInfo{}
			}
			// Template interpolation calls ToString, which invokes ToPrimitive on objects.
			info := a.analyzeExpressionThrow(span.AsTemplateSpan().Expression)
			if !info.cannotThrow || !info.kind.isPrimitive() {
				return exprThrowInfo{}
			}
		}
		return exprThrowInfo{cannotThrow: true, kind: exprKindString}

	default:
		return exprThrowInfo{}
	}
}

func (a *flowAnalyzer) analyzeBinaryExpressionThrow(bin *ast.BinaryExpression) exprThrowInfo {
	if bin == nil || bin.OperatorToken == nil {
		return exprThrowInfo{}
	}
	if bin.OperatorToken.Kind == ast.KindInstanceOfKeyword {
		// `instanceof` throws TypeError on non-callable RHS and can invoke Symbol.hasInstance.
		return exprThrowInfo{}
	}
	left := a.analyzeExpressionThrow(bin.Left)
	if !left.cannotThrow {
		return exprThrowInfo{}
	}
	right := a.analyzeExpressionThrow(bin.Right)
	if !right.cannotThrow {
		return exprThrowInfo{}
	}
	switch bin.OperatorToken.Kind {
	case ast.KindCommaToken:
		return right

	case ast.KindAmpersandAmpersandToken, ast.KindBarBarToken, ast.KindQuestionQuestionToken:
		return exprThrowInfo{
			cannotThrow:   true,
			kind:          left.kind | right.kind,
			nonZeroBigInt: left.nonZeroBigInt && right.nonZeroBigInt,
			nonNegBigInt:  left.nonNegBigInt && right.nonNegBigInt,
		}

	case ast.KindEqualsEqualsEqualsToken, ast.KindExclamationEqualsEqualsToken:
		return exprThrowInfo{cannotThrow: true, kind: exprKindBoolean}

	case ast.KindEqualsEqualsToken, ast.KindExclamationEqualsToken:
		if (left.kind.isPrimitive() && right.kind.isPrimitive()) ||
			(left.kind.isObjectOnly() && (right.kind.isObjectOnly() || right.kind.isNullishOnly())) ||
			(right.kind.isObjectOnly() && left.kind.isNullishOnly()) {
			return exprThrowInfo{cannotThrow: true, kind: exprKindBoolean}
		}
		return exprThrowInfo{}

	case ast.KindLessThanToken, ast.KindLessThanEqualsToken,
		ast.KindGreaterThanToken, ast.KindGreaterThanEqualsToken:
		if left.kind.isPrimitive() && right.kind.isPrimitive() {
			return exprThrowInfo{cannotThrow: true, kind: exprKindBoolean}
		}
		return exprThrowInfo{}

	case ast.KindInKeyword:
		if left.kind.isPrimitive() && right.kind.isObjectOnly() {
			return exprThrowInfo{cannotThrow: true, kind: exprKindBoolean}
		}
		return exprThrowInfo{}

	case ast.KindPlusToken:
		if !left.kind.isPrimitive() || !right.kind.isPrimitive() {
			return exprThrowInfo{}
		}
		if left.kind.isStringOnly() || right.kind.isStringOnly() {
			return exprThrowInfo{cannotThrow: true, kind: exprKindString}
		}
		if left.kind.isBigIntOnly() && right.kind.isBigIntOnly() {
			return exprThrowInfo{cannotThrow: true, kind: exprKindBigInt}
		}
		if left.kind.isNonBigIntPrimitive() && right.kind.isNonBigIntPrimitive() {
			resultKind := exprKindNumber
			if (left.kind|right.kind)&exprKindString != 0 {
				resultKind |= exprKindString
			}
			return exprThrowInfo{cannotThrow: true, kind: resultKind}
		}
		// Mixing BigInt with non-BigInt non-String throws TypeError.
		return exprThrowInfo{}

	case ast.KindMinusToken, ast.KindAsteriskToken,
		ast.KindAmpersandToken, ast.KindBarToken, ast.KindCaretToken,
		ast.KindLessThanLessThanToken, ast.KindGreaterThanGreaterThanToken:
		if left.kind.isNonBigIntPrimitive() && right.kind.isNonBigIntPrimitive() {
			return exprThrowInfo{cannotThrow: true, kind: exprKindNumber}
		}
		if left.kind.isBigIntOnly() && right.kind.isBigIntOnly() {
			return exprThrowInfo{cannotThrow: true, kind: exprKindBigInt}
		}
		return exprThrowInfo{}

	case ast.KindGreaterThanGreaterThanGreaterThanToken:
		// BigInt does not support unsigned right shift (`>>>` throws TypeError).
		if left.kind.isNonBigIntPrimitive() && right.kind.isNonBigIntPrimitive() {
			return exprThrowInfo{cannotThrow: true, kind: exprKindNumber}
		}
		return exprThrowInfo{}

	case ast.KindSlashToken, ast.KindPercentToken:
		if left.kind.isNonBigIntPrimitive() && right.kind.isNonBigIntPrimitive() {
			return exprThrowInfo{cannotThrow: true, kind: exprKindNumber}
		}
		if left.kind.isBigIntOnly() && right.kind.isBigIntOnly() && right.nonZeroBigInt {
			return exprThrowInfo{cannotThrow: true, kind: exprKindBigInt}
		}
		return exprThrowInfo{}

	case ast.KindAsteriskAsteriskToken:
		if left.kind.isNonBigIntPrimitive() && right.kind.isNonBigIntPrimitive() {
			return exprThrowInfo{cannotThrow: true, kind: exprKindNumber}
		}
		if left.kind.isBigIntOnly() && right.kind.isBigIntOnly() && right.nonNegBigInt {
			return exprThrowInfo{cannotThrow: true, kind: exprKindBigInt}
		}
		return exprThrowInfo{}

	default:
		return exprThrowInfo{}
	}
}
