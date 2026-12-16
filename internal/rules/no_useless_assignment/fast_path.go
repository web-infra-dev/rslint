package no_useless_assignment

import (
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"

	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/cfg"
	"github.com/web-infra-dev/rslint/internal/utils/scope"
)

// rootSymbolState tracks one symbol with at least one synchronous write in root.
// Single-write symbols store their sole write in firstWrite without allocating a
// slice; extraWrites is populated only when a symbol has two or more writes.
type rootSymbolState struct {
	sym         *ast.Symbol
	root        *ast.Node
	firstWrite  *ast.Node
	extraWrites []*ast.Node
	reads       []*ast.Node
	resolved    bool // proved live (single-write) or skipped (all-in-try / captured)
	captured    bool // read from a non-synchronous nested root -> untracked
}

func (s *rootSymbolState) isSingleWrite() bool {
	return len(s.extraWrites) == 0
}

func (s *rootSymbolState) allWritesInTryBlock(root *ast.Node) bool {
	if !inTryBlockOfRoot(s.firstWrite, root) {
		return false
	}
	for _, w := range s.extraWrites {
		if !inTryBlockOfRoot(w, root) {
			return false
		}
	}
	return true
}

type rootWork struct {
	root    *ast.Node
	symbols []rootSymbolState
}

// closurePeekBudget bounds the AST nodes inspected inside nested closures per
// root during Phase 1 so deeply nested functions remain strictly linear.
const closurePeekBudget = 128

// smallLookupLimit is the threshold below which linear scans over flat slices
// outperform Go hash maps (and avoid map allocations/hashing completely).
const smallLookupLimit = 8

type writeEntry struct {
	node *ast.Node
	idx  int
}

type activeSlot struct {
	name string
	idx  int
}

// fastLivenessWalker implements a sound, single-pass forward liveness proof for
// single-write variables in one code path root, avoiding both RefStore index
// builds and CFG construction in the common case.
//
// Soundness invariant:
// Whenever a single-write variable v (sole write W in root) is active at a
// program point P during the walk, IF W is reachable in cfg.DeadWrites(root),
// THEN P is guaranteed reachable from immediately after W along a CFG path that
// never re-executes W. Finding any synchronous read R of v at P therefore proves
// W live (and if W itself is unreachable, cfg.DeadWrites never reports W either).
// Finding any non-synchronous read R of v (in a nested closure) proves v
// untracked regardless of reachability or write count.
//
// One walker instance is reused across all roots of a file to minimize
// allocations.
type fastLivenessWalker struct {
	ctx          *rule.RuleContext
	automaticJSX bool
	root         *ast.Node
	symbols      []rootSymbolState

	// Single-write node lookup: flat slice when <= smallLookupLimit, map above.
	writeSlice     []writeEntry
	writeIndex     map[*ast.Node]int
	useWriteMap    bool
	writePositions []int

	// Active single-write lookup: flat activeSlots slice when small, intrusive
	// linked list via activeHead/activeNext when activeCount exceeds threshold.
	activeSlots  []activeSlot
	activeHead   map[string]int
	activeNext   []int
	useActiveMap bool
	activeFlag   []bool
	activeOrder  []int
	activeCount  int

	// Direct lexical scope tracking: TypeScript's binder allocates a Locals()
	// table only on ContainerFlagsHasLocals scope containers (function/static-
	// block roots, Blocks with lexical declarations, For*/CaseBlock/CatchClause).
	// Blocks with Locals() == nil are no-ops in binder.NameResolver.Resolve.
	// When currentScope equals directScope[idx] (a non-SourceFile container
	// whose Locals() directly binds symbols[idx].sym) and no intervening scope
	// container with Locals() != nil or ClassLike was entered, any value
	// reference identifier matching name is guaranteed to resolve directly to
	// symbols[idx].sym without calling binder.NameResolver.Resolve.
	currentScope *ast.Node
	directScope  []*ast.Node

	// Lazily populated pending name lookup for peekClosure.
	pendingBuilt bool
	pendingSlots []activeSlot
	pendingHead  map[string]int
	pendingNext  []int
	usePendMap   bool

	unresolvedSingle int
	allUnresolved    int
	closureBudget    int
}

func (w *fastLivenessWalker) run(ctx *rule.RuleContext, root *ast.Node, symbols []rootSymbolState, automaticJSX bool) {
	body := rootStatementBody(root)
	if body == nil {
		return
	}

	w.ctx = ctx
	w.automaticJSX = automaticJSX
	w.root = root
	w.symbols = symbols
	w.currentScope = nil
	w.activeCount = 0
	w.unresolvedSingle = 0
	w.allUnresolved = 0
	w.closureBudget = closurePeekBudget
	w.useWriteMap = false
	w.useActiveMap = false
	w.pendingBuilt = false
	w.usePendMap = false

	w.writeSlice = w.writeSlice[:0]
	w.writePositions = w.writePositions[:0]
	w.activeSlots = w.activeSlots[:0]
	w.activeOrder = w.activeOrder[:0]
	w.pendingSlots = w.pendingSlots[:0]

	if cap(w.activeNext) < len(symbols) {
		w.activeNext = make([]int, len(symbols))
		w.activeFlag = make([]bool, len(symbols))
		w.directScope = make([]*ast.Node, len(symbols))
		w.pendingNext = make([]int, len(symbols))
	} else {
		w.activeNext = w.activeNext[:len(symbols)]
		w.activeFlag = w.activeFlag[:len(symbols)]
		w.directScope = w.directScope[:len(symbols)]
		w.pendingNext = w.pendingNext[:len(symbols)]
		clear(w.activeFlag)
		clear(w.directScope)
	}

	for i := range symbols {
		s := &symbols[i]
		if s.resolved {
			continue
		}
		w.allUnresolved++
		if !s.isSingleWrite() {
			continue
		}
		w.writeSlice = append(w.writeSlice, writeEntry{node: s.firstWrite, idx: i})
		w.writePositions = append(w.writePositions, s.firstWrite.Pos())
		w.unresolvedSingle++
	}
	if w.unresolvedSingle == 0 {
		return
	}
	if len(w.writeSlice) > smallLookupLimit {
		w.useWriteMap = true
		if w.writeIndex == nil {
			w.writeIndex = make(map[*ast.Node]int, len(w.writeSlice))
		} else {
			clear(w.writeIndex)
		}
		for _, e := range w.writeSlice {
			w.writeIndex[e.node] = e.idx
		}
	}
	if len(w.writePositions) > 1 && !slices.IsSorted(w.writePositions) {
		slices.Sort(w.writePositions)
	}

	if body.Kind == ast.KindSourceFile {
		w.walkStatementList(body.AsSourceFile().Statements)
	} else {
		if root.Kind != ast.KindSourceFile && root.Locals() != nil {
			w.currentScope = root
		}
		w.walkStmt(body)
	}
}

func (w *fastLivenessWalker) lookupWrite(node *ast.Node) (int, bool) {
	if w.useWriteMap {
		idx, ok := w.writeIndex[node]
		return idx, ok
	}
	for _, e := range w.writeSlice {
		if e.node == node {
			return e.idx, true
		}
	}
	return -1, false
}

func rootStatementBody(root *ast.Node) *ast.Node {
	switch root.Kind {
	case ast.KindSourceFile:
		return root
	case ast.KindClassStaticBlockDeclaration:
		return root.AsClassStaticBlockDeclaration().Body
	case ast.KindPropertyDeclaration:
		return nil
	default:
		body := root.Body()
		if body != nil && body.Kind == ast.KindBlock {
			return body
		}
		return nil
	}
}

func (w *fastLivenessWalker) ensurePendingIndex() {
	if w.pendingBuilt {
		return
	}
	w.pendingBuilt = true
	if w.allUnresolved > smallLookupLimit {
		w.usePendMap = true
		if w.pendingHead == nil {
			w.pendingHead = make(map[string]int, w.allUnresolved)
		} else {
			clear(w.pendingHead)
		}
		for i := range w.symbols {
			if w.symbols[i].resolved {
				continue
			}
			name := w.symbols[i].firstWrite.Text()
			if head, ok := w.pendingHead[name]; ok {
				w.pendingNext[i] = head
			} else {
				w.pendingNext[i] = -1
			}
			w.pendingHead[name] = i
		}
		return
	}
	for i := range w.symbols {
		if w.symbols[i].resolved {
			continue
		}
		w.pendingSlots = append(w.pendingSlots, activeSlot{
			name: w.symbols[i].firstWrite.Text(),
			idx:  i,
		})
	}
}

func (w *fastLivenessWalker) promoteActiveToMap() {
	w.useActiveMap = true
	if w.activeHead == nil {
		w.activeHead = make(map[string]int, len(w.activeSlots)*2)
	} else {
		clear(w.activeHead)
	}
	for _, slot := range w.activeSlots {
		if head, ok := w.activeHead[slot.name]; ok {
			w.activeNext[slot.idx] = head
		} else {
			w.activeNext[slot.idx] = -1
		}
		w.activeHead[slot.name] = slot.idx
	}
	w.activeSlots = w.activeSlots[:0]
}

// computeDirectScope returns w.currentScope when it is a non-SourceFile
// ContainerFlagsHasLocals scope container (function/static-block root, Block,
// ForStatement, ForInStatement, ForOfStatement, CaseBlock, or CatchClause)
// whose Locals() table directly binds name to sym. Because we never enter type
// nodes, decorators, `with` bodies, or nested functions during synchronous
// walks, and ClassLike clears currentScope, binder.NameResolver.Resolve is
// guaranteed to resolve any value reference of name in w.currentScope directly
// to sym (for a function root, every walked node sits under root.Body(), so
// NameResolver's parameter-list restriction never triggers).
func (w *fastLivenessWalker) computeDirectScope(name string, sym *ast.Symbol) *ast.Node {
	s := w.currentScope
	if s == nil || s.Kind == ast.KindSourceFile {
		return nil
	}
	if locals := s.Locals(); locals != nil && locals.Get(name) == sym {
		return s
	}
	return nil
}

func (w *fastLivenessWalker) insertActive(name string, idx int) {
	w.activeFlag[idx] = true
	w.activeCount++
	if !w.useActiveMap {
		if len(w.activeSlots) < smallLookupLimit {
			w.activeSlots = append(w.activeSlots, activeSlot{name: name, idx: idx})
			return
		}
		w.promoteActiveToMap()
	}
	if head, ok := w.activeHead[name]; ok {
		w.activeNext[idx] = head
	} else {
		w.activeNext[idx] = -1
	}
	w.activeHead[name] = idx
}

func (w *fastLivenessWalker) activate(idx int, recordDirectScope bool) {
	if w.symbols[idx].resolved || w.activeFlag[idx] {
		return
	}
	name := w.symbols[idx].firstWrite.Text()
	if recordDirectScope {
		w.directScope[idx] = w.computeDirectScope(name, w.symbols[idx].sym)
	}
	w.activeOrder = append(w.activeOrder, idx)
	w.insertActive(name, idx)
}

func (w *fastLivenessWalker) reactivateInPlace(idx int) {
	if w.symbols[idx].resolved || w.activeFlag[idx] {
		return
	}
	w.insertActive(w.symbols[idx].firstWrite.Text(), idx)
}

// walkIsolated walks a block (such as catch or finally when try did not fall
// through) with all outer active variables hidden so reads inside node cannot
// mark outer writes live, while still proving writes declared inside node
// itself. It preserves w.activeOrder's prefix length so marks held by enclosing
// statements remain valid.
func (w *fastLivenessWalker) walkIsolated(node *ast.Node) {
	savedOrderLen := len(w.activeOrder)
	var hidden []int
	for _, idx := range w.activeOrder {
		if w.activeFlag[idx] {
			hidden = append(hidden, idx)
			w.deactivate(idx)
		}
	}
	w.walkStmt(node)
	w.popSince(savedOrderLen)
	for _, idx := range hidden {
		w.reactivateInPlace(idx)
	}
}

func (w *fastLivenessWalker) deactivate(idx int) {
	if !w.activeFlag[idx] {
		return
	}
	w.activeFlag[idx] = false
	w.activeCount--
	if !w.useActiveMap {
		for i, slot := range w.activeSlots {
			if slot.idx == idx {
				last := len(w.activeSlots) - 1
				w.activeSlots[i] = w.activeSlots[last]
				w.activeSlots = w.activeSlots[:last]
				return
			}
		}
		return
	}
	name := w.symbols[idx].firstWrite.Text()
	head, ok := w.activeHead[name]
	if !ok {
		return
	}
	if head == idx {
		if next := w.activeNext[idx]; next >= 0 {
			w.activeHead[name] = next
		} else {
			delete(w.activeHead, name)
		}
		w.activeNext[idx] = -1
		return
	}
	prev := head
	for cur := w.activeNext[head]; cur >= 0; cur = w.activeNext[cur] {
		if cur == idx {
			w.activeNext[prev] = w.activeNext[cur]
			w.activeNext[cur] = -1
			return
		}
		prev = cur
	}
}

func (w *fastLivenessWalker) popSince(mark int) {
	for i := len(w.activeOrder) - 1; i >= mark; i-- {
		w.deactivate(w.activeOrder[i])
	}
	w.activeOrder = w.activeOrder[:mark]
}

// popAndSaveSince deactivates every symbol activated at or after mark and
// returns those that were still active so a caller (such as if/else) can
// restore them after walking a sibling branch.
func (w *fastLivenessWalker) popAndSaveSince(mark int) []int {
	var saved []int
	for i := mark; i < len(w.activeOrder); i++ {
		idx := w.activeOrder[i]
		if w.activeFlag[idx] {
			saved = append(saved, idx)
		}
	}
	w.popSince(mark)
	return saved
}

func (w *fastLivenessWalker) markResolved(idx int) {
	if w.symbols[idx].resolved {
		return
	}
	w.symbols[idx].resolved = true
	w.allUnresolved--
	if w.symbols[idx].isSingleWrite() {
		w.unresolvedSingle--
	}
	w.deactivate(idx)
}

func (w *fastLivenessWalker) hasPendingWriteIn(node *ast.Node) bool {
	if w.unresolvedSingle == 0 || len(w.writePositions) == 0 {
		return false
	}
	pos, end := node.Pos(), node.End()
	if end <= w.writePositions[0] || pos > w.writePositions[len(w.writePositions)-1] {
		return false
	}
	i, _ := slices.BinarySearch(w.writePositions, pos)
	return i < len(w.writePositions) && w.writePositions[i] < end
}

func (w *fastLivenessWalker) walkStatementList(list *ast.NodeList) bool {
	if list == nil {
		return true
	}
	for _, stmt := range list.Nodes {
		if w.unresolvedSingle == 0 {
			return true
		}
		// Early-skip invariant: when activeCount == 0, no prior write can be
		// affected by stmt returning/throwing/breaking. If stmt contains no
		// pending single-write either, skipping it preserves soundness even if
		// stmt terminates abruptly, because any subsequent write in this list
		// would also be unreachable in cfg.DeadWrites (which never reports
		// unreachable writes).
		if w.activeCount == 0 && !w.hasPendingWriteIn(stmt) {
			continue
		}
		if !w.walkStmt(stmt) {
			return false
		}
	}
	return true
}

func (w *fastLivenessWalker) walkStmt(node *ast.Node) bool {
	if node == nil || w.unresolvedSingle == 0 {
		return true
	}
	switch node.Kind {
	case ast.KindBlock:
		if node.Locals() != nil {
			prev := w.currentScope
			w.currentScope = node
			falls := w.walkStatementList(node.AsBlock().Statements)
			w.currentScope = prev
			return falls
		}
		return w.walkStatementList(node.AsBlock().Statements)

	case ast.KindVariableStatement:
		return w.walkVariableDeclarationList(node.AsVariableStatement().DeclarationList)

	case ast.KindExpressionStatement:
		expr := node.AsExpressionStatement().Expression
		unwrapped := ast.SkipParentheses(expr)
		if unwrapped != nil && unwrapped.Kind == ast.KindBinaryExpression {
			binary := unwrapped.AsBinaryExpression()
			if binary.OperatorToken.Kind == ast.KindEqualsToken {
				target := ast.SkipParentheses(binary.Left)
				if target != nil && target.Kind == ast.KindIdentifier {
					if idx, ok := w.lookupWrite(target); ok {
						if !w.walkExpr(binary.Right) {
							return false
						}
						w.activate(idx, true)
						return true
					}
				}
			}
		}
		return w.walkExpr(expr)

	case ast.KindReturnStatement:
		w.walkExpr(node.AsReturnStatement().Expression)
		return false

	case ast.KindThrowStatement:
		w.walkExpr(node.AsThrowStatement().Expression)
		return false

	case ast.KindBreakStatement, ast.KindContinueStatement:
		return false

	case ast.KindIfStatement:
		stmt := node.AsIfStatement()
		if !w.walkExpr(stmt.Expression) {
			return false
		}
		mark := len(w.activeOrder)
		thenFalls := w.walkStmt(stmt.ThenStatement)
		if stmt.ElseStatement == nil {
			if !thenFalls {
				w.popSince(mark)
			}
			// No else branch means the condition-false edge always reaches after.
			return true
		}
		var thenAdded []int
		if thenFalls {
			thenAdded = w.popAndSaveSince(mark)
		} else {
			w.popSince(mark)
		}
		elseMark := len(w.activeOrder)
		elseFalls := w.walkStmt(stmt.ElseStatement)
		if !elseFalls {
			w.popSince(elseMark)
		}
		for _, idx := range thenAdded {
			w.activate(idx, false)
		}
		return thenFalls || elseFalls

	case ast.KindWhileStatement:
		stmt := node.AsWhileStatement()
		if !w.walkExpr(stmt.Expression) {
			return false
		}
		mark := len(w.activeOrder)
		w.walkStmt(stmt.Statement)
		w.popSince(mark)
		return !isAlwaysTruthyTest(stmt.Expression)

	case ast.KindDoStatement:
		stmt := node.AsDoStatement()
		mark := len(w.activeOrder)
		bodyFalls := w.walkStmt(stmt.Statement)
		if !bodyFalls {
			w.popSince(mark)
			return false
		}
		if !w.walkExpr(stmt.Expression) || isAlwaysTruthyTest(stmt.Expression) {
			w.popSince(mark)
			return false
		}
		return true

	case ast.KindForStatement:
		stmt := node.AsForStatement()
		prevScope := w.currentScope
		if node.Locals() != nil {
			w.currentScope = node
		}
		mark := len(w.activeOrder)
		if stmt.Initializer != nil {
			if stmt.Initializer.Kind == ast.KindVariableDeclarationList {
				if !w.walkVariableDeclarationList(stmt.Initializer) {
					w.popSince(mark)
					w.currentScope = prevScope
					return false
				}
			} else if !w.walkExpr(stmt.Initializer) {
				w.popSince(mark)
				w.currentScope = prevScope
				return false
			}
		}
		afterInitMark := len(w.activeOrder)
		if stmt.Condition != nil && !w.walkExpr(stmt.Condition) {
			w.popSince(mark)
			w.currentScope = prevScope
			return false
		}
		bodyFalls := w.walkStmt(stmt.Statement)
		if bodyFalls && stmt.Incrementor != nil {
			w.walkExpr(stmt.Incrementor)
		}
		w.popSince(afterInitMark)
		w.currentScope = prevScope
		if stmt.Condition == nil || isAlwaysTruthyTest(stmt.Condition) {
			w.popSince(mark)
			return false
		}
		return true

	case ast.KindForInStatement, ast.KindForOfStatement:
		stmt := node.AsForInOrOfStatement()
		prevScope := w.currentScope
		if node.Locals() != nil {
			w.currentScope = node
		}
		if !w.walkExpr(stmt.Expression) {
			w.currentScope = prevScope
			return false
		}
		mark := len(w.activeOrder)
		if stmt.Initializer != nil {
			if stmt.Initializer.Kind == ast.KindVariableDeclarationList {
				if declList := stmt.Initializer.AsVariableDeclarationList(); declList != nil && declList.Declarations != nil {
					for _, decl := range declList.Declarations.Nodes {
						if !w.walkBindingPatternReads(decl.Name()) {
							w.popSince(mark)
							w.currentScope = prevScope
							return true
						}
					}
				}
			} else {
				if !w.walkExpr(stmt.Initializer) {
					w.popSince(mark)
					w.currentScope = prevScope
					return true
				}
			}
		}
		w.walkStmt(stmt.Statement)
		w.popSince(mark)
		w.currentScope = prevScope
		// for-in / for-of always link the loop header to after (0-iteration path).
		return true

	case ast.KindSwitchStatement:
		stmt := node.AsSwitchStatement()
		if !w.walkExpr(stmt.Expression) {
			return false
		}
		var clauses []*ast.Node
		if stmt.CaseBlock != nil {
			if cb := stmt.CaseBlock.AsCaseBlock(); cb != nil && cb.Clauses != nil {
				clauses = cb.Clauses.Nodes
			}
		}
		if len(clauses) == 0 {
			return true
		}
		prevScope := w.currentScope
		if stmt.CaseBlock != nil && stmt.CaseBlock.Locals() != nil {
			w.currentScope = stmt.CaseBlock
		}
		hasDefault := false
		for _, clause := range clauses {
			if clause.Kind == ast.KindDefaultClause {
				hasDefault = true
				continue
			}
			if !w.walkExpr(clause.AsCaseClause().Expression) {
				w.currentScope = prevScope
				return false
			}
		}
		baseMark := len(w.activeOrder)
		lastFalls := false
		for _, clause := range clauses {
			if !lastFalls {
				w.popSince(baseMark)
			}
			lastFalls = w.walkStatementList(clause.CaseOrDefaultClauseData().Statements)
		}
		w.popSince(baseMark)
		w.currentScope = prevScope
		return !hasDefault || lastFalls

	case ast.KindTryStatement:
		stmt := node.AsTryStatement()
		mark := len(w.activeOrder)
		tryFalls := w.walkStmt(stmt.TryBlock)
		var tryAdded []int
		if tryFalls {
			tryAdded = w.popAndSaveSince(mark)
		} else {
			w.popSince(mark)
		}
		catchFalls := false
		if stmt.CatchClause != nil {
			catchClause := stmt.CatchClause
			catchBlock := catchClause.AsCatchClause().Block
			prevScope := w.currentScope
			if catchClause.Locals() != nil {
				w.currentScope = catchClause
			}
			if tryFalls {
				// Normal completion of try always flows into catch in ESLint/CFG.
				for _, idx := range tryAdded {
					w.activate(idx, false)
				}
				catchMark := len(w.activeOrder)
				catchHeaderOk := true
				if decl := catchClause.AsCatchClause().VariableDeclaration; decl != nil {
					catchHeaderOk = w.walkBindingPatternReads(decl.Name())
				}
				if catchHeaderOk {
					catchFalls = w.walkStmt(catchBlock)
				} else if w.hasPendingWriteIn(catchBlock) {
					w.walkIsolated(catchBlock)
				}
				w.popSince(catchMark)
				w.popSince(mark)
			} else if w.hasPendingWriteIn(catchBlock) {
				// try did not fall through, so catch might be unreachable for outer
				// variables; hide outer active variables while still proving writes
				// declared inside catch itself.
				w.walkIsolated(catchBlock)
			}
			w.currentScope = prevScope
		}
		if stmt.FinallyBlock != nil {
			if tryFalls || catchFalls {
				finallyMark := len(w.activeOrder)
				finallyFalls := w.walkStmt(stmt.FinallyBlock)
				w.popSince(finallyMark)
				return finallyFalls
			}
			if w.hasPendingWriteIn(stmt.FinallyBlock) {
				w.walkIsolated(stmt.FinallyBlock)
			}
			return false
		}
		return tryFalls

	case ast.KindLabeledStatement:
		stmt := node.AsLabeledStatement()
		return w.walkStmt(stmt.Statement)

	case ast.KindWithStatement:
		// Read the with-object expression, then bail out conservatively on the body.
		w.walkExpr(node.AsWithStatement().Expression)
		return false

	case ast.KindClassDeclaration:
		return w.walkClass(node)

	case ast.KindExportAssignment:
		return w.walkExpr(node.AsExportAssignment().Expression)

	case ast.KindFunctionDeclaration:
		if w.closureBudget > 0 && w.allUnresolved > 0 {
			w.peekClosure(node)
		}
		return true

	case ast.KindEmptyStatement, ast.KindDebuggerStatement,
		ast.KindImportDeclaration, ast.KindImportEqualsDeclaration,
		ast.KindExportDeclaration, ast.KindTypeAliasDeclaration, ast.KindInterfaceDeclaration:
		return true

	default:
		// Unknown / uncommon statement (e.g. namespace, enum): fall back conservatively.
		return false
	}
}

func (w *fastLivenessWalker) walkVariableDeclarationList(list *ast.Node) bool {
	if list == nil {
		return true
	}
	declList := list.AsVariableDeclarationList()
	if declList == nil || declList.Declarations == nil {
		return true
	}
	for _, declNode := range declList.Declarations.Nodes {
		decl := declNode.AsVariableDeclaration()
		if decl == nil {
			continue
		}
		if decl.Initializer != nil && !w.walkExpr(decl.Initializer) {
			return false
		}
		if decl.Initializer == nil {
			continue
		}
		name := decl.Name()
		if name == nil {
			continue
		}
		if name.Kind == ast.KindIdentifier {
			if idx, ok := w.lookupWrite(name); ok {
				w.activate(idx, true)
			}
			continue
		}
		if !w.walkBindingPatternBind(name) {
			return false
		}
	}
	return true
}

// walkBindingPatternBind follows cfg/patterns.go runtime order for a
// destructuring declaration: computed key -> default initializer (forked around)
// -> bind target.
func (w *fastLivenessWalker) walkBindingPatternBind(node *ast.Node) bool {
	if node == nil {
		return true
	}
	switch node.Kind {
	case ast.KindIdentifier:
		if idx, ok := w.lookupWrite(node); ok {
			w.activate(idx, true)
		}
		return true
	case ast.KindObjectBindingPattern, ast.KindArrayBindingPattern:
		pattern := node.AsBindingPattern()
		if pattern.Elements == nil {
			return true
		}
		for _, elem := range pattern.Elements.Nodes {
			binding := elem.AsBindingElement()
			if binding == nil {
				continue
			}
			if binding.PropertyName != nil && binding.PropertyName.Kind == ast.KindComputedPropertyName {
				if !w.walkExpr(binding.PropertyName) {
					return false
				}
			}
			if binding.Initializer != nil {
				// Default values are forked around in CFG, so even an abortive
				// default does not stop fallthrough of the enclosing pattern.
				w.walkExpr(binding.Initializer)
			}
			if !w.walkBindingPatternBind(binding.Name()) {
				return false
			}
		}
	}
	return true
}

// walkBindingPatternReads walks only computed keys and defaults of a binding
// pattern that does not activate any tracked writes (for-of/for-in/catch).
func (w *fastLivenessWalker) walkBindingPatternReads(node *ast.Node) bool {
	if node == nil || w.activeCount == 0 {
		return true
	}
	if node.Kind != ast.KindObjectBindingPattern && node.Kind != ast.KindArrayBindingPattern {
		return true
	}
	pattern := node.AsBindingPattern()
	if pattern.Elements == nil {
		return true
	}
	for _, elem := range pattern.Elements.Nodes {
		binding := elem.AsBindingElement()
		if binding == nil {
			continue
		}
		if binding.PropertyName != nil && binding.PropertyName.Kind == ast.KindComputedPropertyName {
			if !w.walkExpr(binding.PropertyName) {
				return false
			}
		}
		if binding.Initializer != nil {
			w.walkExpr(binding.Initializer)
		}
		if !w.walkBindingPatternReads(binding.Name()) {
			return false
		}
	}
	return true
}

func (w *fastLivenessWalker) walkExpr(node *ast.Node) bool {
	// Early-skip invariant: walkExpr never activates writes (only statement-
	// level VariableDeclaration and plain Assignment statements do). When
	// activeCount == 0, no active variable can read from node or depend on
	// whether node falls through; if node aborts via a static block, any later
	// write is unreachable in cfg.DeadWrites and is never reported anyway.
	if node == nil || w.activeCount == 0 {
		return true
	}
	switch node.Kind {
	case ast.KindIdentifier:
		w.checkSyncRead(node)
		return true

	case ast.KindNumericLiteral, ast.KindStringLiteral, ast.KindNoSubstitutionTemplateLiteral,
		ast.KindBigIntLiteral, ast.KindRegularExpressionLiteral,
		ast.KindTrueKeyword, ast.KindFalseKeyword, ast.KindNullKeyword,
		ast.KindThisKeyword, ast.KindSuperKeyword, ast.KindOmittedExpression,
		ast.KindPrivateIdentifier, ast.KindJsxText, ast.KindJsxClosingElement,
		ast.KindJsxClosingFragment, ast.KindEmptyStatement:
		return true

	case ast.KindTypeAliasDeclaration, ast.KindInterfaceDeclaration,
		ast.KindTypeParameter:
		return true

	case ast.KindDecorator:
		// Decorators can execute arbitrary expressions (including aborting
		// class static blocks) in reordered phases; bail out conservatively.
		return false

	case ast.KindParenthesizedExpression:
		return w.walkExpr(node.AsParenthesizedExpression().Expression)
	case ast.KindAsExpression:
		return w.walkExpr(node.AsAsExpression().Expression)
	case ast.KindSatisfiesExpression:
		return w.walkExpr(node.AsSatisfiesExpression().Expression)
	case ast.KindTypeAssertionExpression:
		return w.walkExpr(node.AsTypeAssertion().Expression)
	case ast.KindNonNullExpression:
		return w.walkExpr(node.AsNonNullExpression().Expression)

	case ast.KindPropertyAccessExpression:
		return w.walkExpr(node.AsPropertyAccessExpression().Expression)

	case ast.KindElementAccessExpression:
		ea := node.AsElementAccessExpression()
		if !w.walkExpr(ea.Expression) {
			return false
		}
		return w.walkExpr(ea.ArgumentExpression)

	case ast.KindCallExpression:
		call := node.AsCallExpression()
		if !w.walkExpr(call.Expression) {
			return false
		}
		if call.Arguments != nil {
			for _, arg := range call.Arguments.Nodes {
				if !w.walkExpr(arg) {
					return false
				}
			}
		}
		return true

	case ast.KindNewExpression:
		ne := node.AsNewExpression()
		if !w.walkExpr(ne.Expression) {
			return false
		}
		if ne.Arguments != nil {
			for _, arg := range ne.Arguments.Nodes {
				if !w.walkExpr(arg) {
					return false
				}
			}
		}
		return true

	case ast.KindPrefixUnaryExpression:
		return w.walkExpr(node.AsPrefixUnaryExpression().Operand)

	case ast.KindPostfixUnaryExpression:
		return w.walkExpr(node.AsPostfixUnaryExpression().Operand)

	case ast.KindAwaitExpression:
		return w.walkExpr(node.AsAwaitExpression().Expression)

	case ast.KindVoidExpression:
		return w.walkExpr(node.AsVoidExpression().Expression)

	case ast.KindTypeOfExpression:
		return w.walkExpr(node.AsTypeOfExpression().Expression)

	case ast.KindObjectLiteralExpression:
		if props := node.AsObjectLiteralExpression().Properties; props != nil {
			for _, prop := range props.Nodes {
				if !w.walkExpr(prop) {
					return false
				}
			}
		}
		return true

	case ast.KindArrayLiteralExpression:
		if elems := node.AsArrayLiteralExpression().Elements; elems != nil {
			for _, elem := range elems.Nodes {
				if !w.walkExpr(elem) {
					return false
				}
			}
		}
		return true

	case ast.KindBinaryExpression:
		binary := node.AsBinaryExpression()
		if binary.OperatorToken.Kind == ast.KindEqualsToken {
			left := ast.SkipParentheses(binary.Left)
			if left != nil && (left.Kind == ast.KindObjectLiteralExpression || left.Kind == ast.KindArrayLiteralExpression) {
				// Destructuring assignment evaluates RHS before LHS pattern.
				if !w.walkExpr(binary.Right) {
					return false
				}
				return w.walkExpr(binary.Left)
			}
		}
		if !w.walkExpr(binary.Left) {
			return false
		}
		return w.walkExpr(binary.Right)

	case ast.KindConditionalExpression:
		cond := node.AsConditionalExpression()
		if !w.walkExpr(cond.Condition) {
			return false
		}
		tOk := w.walkExpr(cond.WhenTrue)
		fOk := w.walkExpr(cond.WhenFalse)
		return tOk || fOk

	case ast.KindJsxElement:
		el := node.AsJsxElement()
		return w.walkJsx(el.OpeningElement, el.Children)

	case ast.KindJsxSelfClosingElement:
		return w.walkJsx(node, nil)

	case ast.KindJsxFragment:
		frag := node.AsJsxFragment()
		if frag.Children != nil {
			for _, child := range frag.Children.Nodes {
				if !w.walkExpr(child) {
					return false
				}
			}
		}
		return true

	case ast.KindJsxExpression:
		return w.walkExpr(node.AsJsxExpression().Expression)

	case ast.KindJsxAttribute:
		return w.walkExpr(node.AsJsxAttribute().Initializer)

	case ast.KindPropertyAssignment:
		pa := node.AsPropertyAssignment()
		if pa.Name() != nil && pa.Name().Kind == ast.KindComputedPropertyName {
			if !w.walkExpr(pa.Name()) {
				return false
			}
		}
		return w.walkExpr(pa.Initializer)

	case ast.KindShorthandPropertyAssignment:
		sp := node.AsShorthandPropertyAssignment()
		w.checkSyncRead(sp.Name())
		return w.walkExpr(sp.ObjectAssignmentInitializer)

	case ast.KindClassExpression, ast.KindClassDeclaration:
		return w.walkClass(node)

	case ast.KindFunctionExpression, ast.KindArrowFunction, ast.KindFunctionDeclaration,
		ast.KindMethodDeclaration, ast.KindConstructor, ast.KindGetAccessor, ast.KindSetAccessor:
		// Parameter or member decorators evaluate synchronously in the
		// enclosing code path and may abort; bail out conservatively to CFG.
		if hasAnyDecorator(node) {
			return false
		}
		if name := node.Name(); name != nil && name.Kind == ast.KindComputedPropertyName {
			if !w.walkExpr(name) {
				return false
			}
		}
		if w.closureBudget > 0 && w.allUnresolved > 0 {
			w.peekClosure(node)
		}
		return true
	}

	if ast.IsTypeNode(node) {
		return true
	}

	ok := true
	node.ForEachChild(func(child *ast.Node) bool {
		if w.activeCount == 0 {
			return true
		}
		if !w.walkExpr(child) {
			ok = false
			return true
		}
		return false
	})
	return ok
}

func hasAnyDecorator(node *ast.Node) bool {
	if ast.HasDecorators(node) {
		return true
	}
	if ast.IsFunctionLikeDeclaration(node) {
		for _, param := range node.Parameters() {
			if ast.HasDecorators(param) {
				return true
			}
		}
	}
	return false
}

func (w *fastLivenessWalker) walkJsx(opening *ast.Node, children *ast.NodeList) bool {
	if !w.walkExpr(opening.TagName()) {
		return false
	}
	var deferredKey *ast.Node
	var props []*ast.Node
	if attrs := opening.Attributes(); attrs != nil {
		props = attrs.Properties()
	}
	if w.automaticJSX && len(props) > 0 {
		hasSpread := false
		keyCount := 0
		for _, prop := range props {
			if ast.IsJsxSpreadAttribute(prop) {
				hasSpread = true
			} else if name := prop.Name(); name != nil && ast.IsIdentifier(name) && name.Text() == "key" {
				keyCount++
				deferredKey = prop
			}
		}
		// Automatic JSX reorders a unique `key` after props/children unless a
		// spread or duplicate `key` changes emit lowering. Bail out
		// conservatively to CFG whenever spreads and `key` coexist or multiple
		// `key` attributes appear.
		if keyCount > 1 || (hasSpread && keyCount > 0) {
			return false
		}
	}
	for _, prop := range props {
		if prop == deferredKey {
			continue
		}
		if !w.walkExpr(prop) {
			return false
		}
	}
	if children != nil {
		for _, child := range children.Nodes {
			if !w.walkExpr(child) {
				return false
			}
		}
	}
	if deferredKey != nil {
		if !w.walkExpr(deferredKey) {
			return false
		}
	}
	return true
}

func (w *fastLivenessWalker) walkClass(node *ast.Node) bool {
	class := node.ClassLikeData()
	if class == nil {
		return true
	}
	if ast.HasDecorators(node) {
		return false
	}
	var members []*ast.Node
	if class.Members != nil {
		members = class.Members.Nodes
		for _, member := range members {
			if member.Kind == ast.KindClassStaticBlockDeclaration || hasAnyDecorator(member) {
				return false
			}
		}
	}
	// Inside a class expression, the class's own name or type parameters can
	// introduce bindings; disable directScope shortcut conservatively.
	prevScope := w.currentScope
	w.currentScope = nil
	defer func() { w.currentScope = prevScope }()

	if class.HeritageClauses != nil {
		for _, clause := range class.HeritageClauses.Nodes {
			heritage := clause.AsHeritageClause()
			if heritage == nil || heritage.Token != ast.KindExtendsKeyword || heritage.Types == nil {
				continue
			}
			for _, t := range heritage.Types.Nodes {
				if !w.walkExpr(t.Expression()) {
					return false
				}
			}
		}
	}
	for _, member := range members {
		if name := member.Name(); name != nil && name.Kind == ast.KindComputedPropertyName {
			if !w.walkExpr(name) {
				return false
			}
		}
	}
	for _, member := range members {
		if member.Kind == ast.KindPropertyDeclaration && ast.HasStaticModifier(member) &&
			member.Flags&ast.NodeFlagsAmbient == 0 &&
			!ast.HasSyntacticModifier(member, ast.ModifierFlagsAbstract|ast.ModifierFlagsAmbient) {
			if !w.walkExpr(member.Initializer()) {
				return false
			}
		}
	}
	if w.closureBudget > 0 && w.allUnresolved > 0 {
		for _, member := range members {
			if member.Kind == ast.KindPropertyDeclaration && ast.HasStaticModifier(member) {
				continue
			}
			w.peekClosure(member)
			if w.closureBudget <= 0 || w.allUnresolved == 0 {
				break
			}
		}
	}
	return true
}

func (w *fastLivenessWalker) checkSyncRead(id *ast.Node) {
	if id == nil || id.Kind != ast.KindIdentifier || w.activeCount == 0 {
		return
	}
	name := id.Text()
	// Locate matching active candidate(s); uniqueIdx >= 0 iff exactly one
	// active symbol currently has this name.
	uniqueIdx := -1
	head := -1
	if !w.useActiveMap {
		matchCount := 0
		for _, slot := range w.activeSlots {
			if slot.name == name {
				uniqueIdx = slot.idx
				matchCount++
			}
		}
		if matchCount == 0 {
			return
		}
		if matchCount > 1 {
			uniqueIdx = -1
		}
	} else {
		var ok bool
		head, ok = w.activeHead[name]
		if !ok {
			return
		}
		if w.activeNext[head] < 0 {
			uniqueIdx = head
		}
	}

	if !scope.IsReferenceIdentifier(id) || (utils.IsWriteReference(id) && !isReadWriteReference(id)) {
		return
	}
	if uniqueIdx >= 0 && w.currentScope != nil && w.directScope[uniqueIdx] == w.currentScope {
		w.markResolved(uniqueIdx)
		return
	}
	resolved := w.ctx.Refs.ResolveInFile(id)
	if resolved == nil {
		return
	}
	if !w.useActiveMap {
		for _, slot := range w.activeSlots {
			if slot.name == name && w.symbols[slot.idx].sym == resolved {
				w.markResolved(slot.idx)
				return
			}
		}
		return
	}
	for idx := head; idx >= 0; idx = w.activeNext[idx] {
		if w.symbols[idx].sym == resolved {
			w.markResolved(idx)
			return
		}
	}
}

// peekClosure inspects up to closureBudget AST nodes inside a nested non-sync
// function or class member to catch closure-captured variables early.
func (w *fastLivenessWalker) peekClosure(node *ast.Node) {
	w.ensurePendingIndex()
	var visit func(*ast.Node) bool
	visit = func(n *ast.Node) bool {
		if w.closureBudget <= 0 || w.allUnresolved == 0 {
			return true
		}
		w.closureBudget--
		if n.Kind != ast.KindIdentifier {
			return n.ForEachChild(visit)
		}
		name := n.Text()
		head := -1
		if !w.usePendMap {
			matched := false
			for _, slot := range w.pendingSlots {
				if !w.symbols[slot.idx].resolved && slot.name == name {
					matched = true
					break
				}
			}
			if !matched {
				return false
			}
		} else {
			var ok bool
			head, ok = w.pendingHead[name]
			if !ok {
				return false
			}
		}
		if !scope.IsReferenceIdentifier(n) || (utils.IsWriteReference(n) && !isReadWriteReference(n)) {
			return false
		}
		resolved := w.ctx.Refs.ResolveInFile(n)
		if resolved == nil {
			return false
		}
		matchIdx := -1
		if !w.usePendMap {
			for _, slot := range w.pendingSlots {
				if !w.symbols[slot.idx].resolved && slot.name == name && w.symbols[slot.idx].sym == resolved {
					matchIdx = slot.idx
					break
				}
			}
		} else {
			for idx := head; idx >= 0; idx = w.pendingNext[idx] {
				if !w.symbols[idx].resolved && w.symbols[idx].sym == resolved {
					matchIdx = idx
					break
				}
			}
		}
		if matchIdx >= 0 && !cfg.RunsSynchronouslyIn(n, w.root) {
			w.symbols[matchIdx].captured = true
			w.markResolved(matchIdx)
		}
		return false
	}
	node.ForEachChild(visit)
}

// isAlwaysTruthyTest mirrors internal/utils/cfg/helpers.go.
func isAlwaysTruthyTest(node *ast.Node) bool {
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

// collectRemainingReads populates reads (and captured flags) for every
// unresolved symbol across all roots without triggering RefStore's whole-file
// candidate index build. Global-script top-level symbols and ambient symbols
// fall back to ctx.Refs.References to preserve TypeChecker symbol merging.
func collectRemainingReads(
	ctx *rule.RuleContext,
	roots []rootWork,
	isGlobalScript bool,
) {
	sourceFileNode := ctx.SourceFile.AsNode()

	// Partition unresolved symbols into local-walkable vs RefStore-fallback.
	var localEntries []*rootSymbolState
	var localRoots map[*ast.Node]struct{}
	var singleLocalRoot *ast.Node
	localRootCount := 0
	hasSourceFileRoot := false
	var fallbackScratch []*ast.Node

	for ri := range roots {
		rw := &roots[ri]
		isGlobalTopLevel := isGlobalScript && rw.root == sourceFileNode
		addedRoot := false
		for si := range rw.symbols {
			s := &rw.symbols[si]
			if s.resolved {
				continue
			}
			if isGlobalTopLevel || hasAmbientDeclaration(s.sym) {
				fallbackScratch = appendReadReferences(fallbackScratch[:0], ctx, s.sym)
				for _, read := range fallbackScratch {
					if !cfg.RunsSynchronouslyIn(read, rw.root) {
						s.captured = true
						s.resolved = true
						s.reads = nil
						break
					}
					s.reads = append(s.reads, read)
				}
				continue
			}
			localEntries = append(localEntries, s)
			if !addedRoot {
				addedRoot = true
				if rw.root == sourceFileNode {
					hasSourceFileRoot = true
				} else {
					if localRootCount == 0 {
						singleLocalRoot = rw.root
					} else {
						if localRoots == nil {
							localRoots = make(map[*ast.Node]struct{}, len(roots))
							localRoots[singleLocalRoot] = struct{}{}
						}
						localRoots[rw.root] = struct{}{}
					}
					localRootCount++
				}
			}
		}
	}

	if len(localEntries) == 0 {
		return
	}

	// Fast case: all remaining entries live under one single outermost root
	// (either SourceFile or a single unresolved function).
	if hasSourceFileRoot || localRootCount == 1 {
		outer := sourceFileNode
		if !hasSourceFileRoot {
			outer = singleLocalRoot
		}
		scanSubtreeReads(ctx, outer, localEntries)
		return
	}

	// Multiple unresolved non-SourceFile roots: group each entry under its
	// outermost unresolved ancestor root so no AST node is visited twice.
	outerOf := make(map[*ast.Node]*ast.Node, localRootCount)
	grouped := make(map[*ast.Node][]*rootSymbolState, localRootCount)
	outerOrder := make([]*ast.Node, 0, localRootCount)
	for _, entry := range localEntries {
		outer, ok := outerOf[entry.root]
		if !ok {
			outer = entry.root
			for p := entry.root.Parent; p != nil && p != sourceFileNode; p = p.Parent {
				if _, exists := localRoots[p]; exists {
					outer = p
				}
			}
			outerOf[entry.root] = outer
		}
		if _, seen := grouped[outer]; !seen {
			outerOrder = append(outerOrder, outer)
		}
		grouped[outer] = append(grouped[outer], entry)
	}
	for _, outer := range outerOrder {
		scanSubtreeReads(ctx, outer, grouped[outer])
	}
}

type namedEntry struct {
	name  string
	entry *rootSymbolState
}

func scanSubtreeReads(ctx *rule.RuleContext, outer *ast.Node, entries []*rootSymbolState) {
	active := len(entries)
	useMap := len(entries) > smallLookupLimit

	var namedBuf [smallLookupLimit]namedEntry
	named := namedBuf[:0]
	var byName map[string][]*rootSymbolState
	if useMap {
		byName = make(map[string][]*rootSymbolState, len(entries))
	}
	addName := func(name string, entry *rootSymbolState) {
		if useMap {
			list := byName[name]
			if !slices.Contains(list, entry) {
				byName[name] = append(list, entry)
			}
			return
		}
		for _, item := range named {
			if item.name == name && item.entry == entry {
				return
			}
		}
		named = append(named, namedEntry{name: name, entry: entry})
	}
	for _, entry := range entries {
		addName(entry.sym.Name(), entry)
		addName(entry.firstWrite.Text(), entry)
		for _, decl := range entry.sym.Declarations() {
			if name := decl.Name(); name != nil && name.Kind == ast.KindIdentifier {
				addName(name.Text(), entry)
			}
		}
	}

	var visit func(*ast.Node) bool
	visit = func(n *ast.Node) bool {
		if active == 0 {
			return true
		}
		if n.Kind != ast.KindIdentifier {
			return n.ForEachChild(visit)
		}
		text := n.Text()
		var candidates []*rootSymbolState
		if useMap {
			candidates = byName[text]
			if len(candidates) == 0 {
				return false
			}
		} else {
			matched := false
			for _, item := range named {
				if !item.entry.resolved && item.name == text {
					matched = true
					break
				}
			}
			if !matched {
				return false
			}
		}
		if !scope.IsReferenceIdentifier(n) || (utils.IsWriteReference(n) && !isReadWriteReference(n)) {
			return false
		}
		resolved := ctx.Refs.ResolveInFile(n)
		if resolved == nil {
			return false
		}
		var target *rootSymbolState
		if useMap {
			for _, entry := range candidates {
				if !entry.resolved && entry.sym == resolved {
					target = entry
					break
				}
			}
		} else {
			for _, item := range named {
				if item.name == text && !item.entry.resolved && item.entry.sym == resolved {
					target = item.entry
					break
				}
			}
		}
		if target != nil {
			if !cfg.RunsSynchronouslyIn(n, target.root) {
				target.captured = true
				target.resolved = true
				target.reads = nil
				active--
			} else {
				target.reads = append(target.reads, n)
			}
		}
		return active == 0
	}
	outer.ForEachChild(visit)
}

func hasAmbientDeclaration(sym *ast.Symbol) bool {
	for _, decl := range sym.Declarations() {
		if decl.Flags&ast.NodeFlagsAmbient != 0 {
			return true
		}
		if rootDecl := ast.GetRootDeclaration(decl); rootDecl != nil {
			if rootDecl.Flags&ast.NodeFlagsAmbient != 0 || ast.HasSyntacticModifier(rootDecl, ast.ModifierFlagsAmbient) {
				return true
			}
		}
	}
	return false
}
