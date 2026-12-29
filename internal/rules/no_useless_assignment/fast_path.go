package no_useless_assignment

import (
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"

	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/cfg"
	"github.com/web-infra-dev/rslint/internal/utils/scope"
)

// assignedSymbol tracks one symbol with at least one synchronous write in root.
// Keep the common single write inline, allocating a slice only for later writes.
type assignedSymbol struct {
	sym         *ast.Symbol
	root        *ast.Node
	block       *ast.Node
	nextInBlock *assignedSymbol
	firstWrite  *ast.Node
	extraWrites []*ast.Node
	reads       []*ast.Node
	proven      int       // number of consecutive writes already proved live
	segment     *ast.Node // first write of the current straight-line segment
	captured    bool      // a nested closure may observe any write
}

// Only start tracking the next write after proving the previous one live.
// A skipped or nested write keeps the entire binding in the CFG analysis.
func (s *assignedSymbol) nextWrite() *ast.Node {
	if s.proven == 0 {
		return s.firstWrite
	}
	return s.extraWrites[s.proven-1]
}

func (s *assignedSymbol) allWritesInTryBlock() bool {
	if !inTryBlockOfRoot(s.firstWrite, s.root) {
		return false
	}
	for _, w := range s.extraWrites {
		if !inTryBlockOfRoot(w, s.root) {
			return false
		}
	}
	return true
}

const maxChildScanDepth = 4

type livenessFrame struct {
	locals       ast.SymbolTable
	segment      *ast.Node
	active       int
	singleActive int
	depth        int // 0 when walking this frame's own statement list; >0 inside child statements
}

type exprRead struct {
	frameIdx int
	sym      *assignedSymbol
}

// A write is live if a read follows it on a straight-line path before the next write.
// Walk outermost pending blocks top-down once using a lexical frame stack so nested
// blocks are never re-walked. Single-write bindings (len(extraWrites) == 0) cannot
// be overwritten by another write in the root, so reads inside guaranteed-reachable
// structured child statements (including try bodies and do-while loops, with inner
// frames providing exact shadowing) also prove them live without invoking the full
// CFG. Deferred closure capture checks clear captured bindings within non-file blocks.
// Leave all multi-write joins and complex syntax (catch/finally, switch bodies, loop
// fallthrough) to cfg.DeadWrites.
type fastLivenessWalker struct {
	ctx                  *rule.RuleContext
	file                 *ast.Node
	globalScript         bool
	bySymbol             map[*ast.Symbol]*assignedSymbol
	pendingBlocks        map[*ast.Node]*assignedSymbol
	frames               []livenessFrame
	minActiveFrame       int
	singleOnly           bool
	skipDeferredClosures bool
	exprReads            []exprRead
	runSymbols           []*assignedSymbol
	deferredClosures     []*ast.Node
	scannedClosures      map[*ast.Node]bool
	captureNames         map[string]struct{}
	captureSymbols       map[*ast.Symbol]*assignedSymbol
}

func runFastLiveness(ctx *rule.RuleContext, collector *assignments) {
	pendingBlocks := make(map[*ast.Node]*assignedSymbol)
	blockOrder := make([]*ast.Node, 0, min(len(collector.bySymbol), 16))
	for _, s := range collector.order {
		if collector.bySymbol[s.sym] == nil || s.block == nil {
			continue
		}
		head := pendingBlocks[s.block]
		if head == nil {
			blockOrder = append(blockOrder, s.block)
		}
		s.nextInBlock = head
		pendingBlocks[s.block] = s
	}
	if len(blockOrder) == 0 {
		return
	}
	// Sort outermost blocks before any nested descendant blocks so each block
	// in pendingBlocks is entered at most once in top-down order.
	if len(blockOrder) > 1 {
		slices.SortFunc(blockOrder, func(a, b *ast.Node) int {
			if diff := a.Pos() - b.Pos(); diff != 0 {
				return diff
			}
			return b.End() - a.End()
		})
	}
	file := ctx.SourceFile.AsNode()
	var framesBuf [8]livenessFrame
	var exprReadsBuf [8]exprRead
	walker := fastLivenessWalker{
		ctx:           ctx,
		file:          file,
		globalScript:  ast.IsGlobalSourceFile(file),
		bySymbol:      collector.bySymbol,
		pendingBlocks: pendingBlocks,
		frames:        framesBuf[:0],
		exprReads:     exprReadsBuf[:0],
	}
	for _, block := range blockOrder {
		head, ok := walker.pendingBlocks[block]
		if !ok {
			continue
		}
		walker.run(block, head)
	}
}

func (w *fastLivenessWalker) run(block *ast.Node, head *assignedSymbol) {
	delete(w.pendingBlocks, block)
	statements := block.Statements()
	// A case test can contain a write even when the clause has no body.
	if len(statements) == 0 {
		return
	}
	locals := ast.GetEnclosingBlockScopeContainer(statements[0]).Locals()
	if locals == nil {
		return
	}
	w.frames = append(w.frames[:0], livenessFrame{
		locals: locals,
	})
	w.minActiveFrame = 0
	// File-level remaining bindings are scanned once by collectRemainingReads
	// with early stop when fileRootRemaining hits 0; avoid scanning top-level
	// closures twice when an uncaptured file-level binding remains dead.
	w.skipDeferredClosures = block == w.file
	w.runSymbols = w.runSymbols[:0]
	for s := head; s != nil; s = s.nextInBlock {
		w.runSymbols = append(w.runSymbols, s)
	}
	w.deferredClosures = w.deferredClosures[:0]
	for _, stmt := range statements {
		if !w.walkStmt(stmt) {
			w.frames[0].active = 0
			w.frames[0].singleActive = 0
		}
	}
	if !w.skipDeferredClosures && len(w.deferredClosures) != 0 {
		w.checkDeferredClosures()
	}
}

func (w *fastLivenessWalker) hasSingleActive() bool {
	for i := len(w.frames) - 1; i >= w.minActiveFrame; i-- {
		if w.frames[i].singleActive > 0 {
			return true
		}
	}
	return false
}

func (w *fastLivenessWalker) hasAnyActive() bool {
	for i := len(w.frames) - 1; i >= w.minActiveFrame; i-- {
		f := &w.frames[i]
		if f.singleActive > 0 || (f.depth == 0 && f.active > 0) {
			return true
		}
	}
	return false
}

func (w *fastLivenessWalker) enterChild() int {
	savedMin := w.minActiveFrame
	for i := savedMin; i < len(w.frames); i++ {
		w.frames[i].depth++
	}
	for w.minActiveFrame < len(w.frames) && w.frames[w.minActiveFrame].depth > maxChildScanDepth {
		// Once an outer frame exceeds maxChildScanDepth, we stop checking whether
		// deeper statements can complete normally on its behalf (for example, a
		// throwing class static block in a nested block). Clear the frame so it
		// falls back to CFG analysis instead of resuming past an unchecked subtree.
		w.frames[w.minActiveFrame].active = 0
		w.frames[w.minActiveFrame].singleActive = 0
		w.minActiveFrame++
	}
	return savedMin
}

func (w *fastLivenessWalker) exitChild(savedMin int) {
	w.minActiveFrame = savedMin
	for i := savedMin; i < len(w.frames); i++ {
		w.frames[i].depth--
	}
}

func (w *fastLivenessWalker) pushShadowFrame(locals ast.SymbolTable) bool {
	if locals == nil {
		return false
	}
	w.frames = append(w.frames, livenessFrame{locals: locals, depth: 1})
	return true
}

func (w *fastLivenessWalker) popShadowFrame(pushed bool) {
	if pushed {
		w.frames = w.frames[:len(w.frames)-1]
	}
}

func (w *fastLivenessWalker) activate(id *ast.Node) {
	f := &w.frames[len(w.frames)-1]
	s := w.bySymbol[f.locals.Get(id.Text())]
	if s == nil || s.nextWrite() != id {
		return
	}
	// The first write identifies this run of statements. A barrier starts
	// a new run without clearing or restoring any other binding's state.
	if f.active == 0 {
		f.segment = id
	}
	s.segment = f.segment
	f.active++
	if len(s.extraWrites) == 0 {
		f.singleActive++
	}
}

func (w *fastLivenessWalker) evalExpr(node *ast.Node, nested bool) bool {
	if nested {
		return w.walkExprSingle(node)
	}
	return w.walkExpr(node)
}

func simpleWriteTarget(expr *ast.Node) *ast.Node {
	if ast.IsAssignmentExpression(expr, false) && !ast.IsLogicalOrCoalescingAssignmentExpression(expr) {
		if target := ast.SkipParentheses(expr.AsBinaryExpression().Left); ast.IsIdentifier(target) {
			return target
		}
		return nil
	}
	switch expr.Kind {
	case ast.KindPrefixUnaryExpression:
		u := expr.AsPrefixUnaryExpression()
		if u.Operator == ast.KindPlusPlusToken || u.Operator == ast.KindMinusMinusToken {
			if target := ast.SkipParentheses(u.Operand); ast.IsIdentifier(target) {
				return target
			}
		}
	case ast.KindPostfixUnaryExpression:
		u := expr.AsPostfixUnaryExpression()
		if u.Operator == ast.KindPlusPlusToken || u.Operator == ast.KindMinusMinusToken {
			if target := ast.SkipParentheses(u.Operand); ast.IsIdentifier(target) {
				return target
			}
		}
	}
	return nil
}

// walkStmt walks a statement at the current lexical frame depth (depth == 0 on
// the innermost frame's own statement list; depth > 0 inside a child statement
// whose entry is guaranteed reachable in cfg.DeadWrites) and returns whether
// active writes can reach the statement immediately following stmt.
// Nested walks only prove single-write bindings and never activate new writes,
// except when entering a child Block that is itself in pendingBlocks.
func (w *fastLivenessWalker) walkStmt(stmt *ast.Node) bool {
	if stmt == nil {
		return true
	}
	nested := w.frames[len(w.frames)-1].depth > 0
	if nested && !w.hasSingleActive() {
		return false
	}
	switch stmt.Kind {
	case ast.KindVariableStatement:
		list := stmt.AsVariableStatement().DeclarationList.AsVariableDeclarationList()
		for _, decl := range list.Declarations.Nodes {
			if decl.Initializer() == nil {
				if decl.Name() == nil || !ast.IsIdentifier(decl.Name()) {
					return false
				}
				continue
			}
			if !w.evalExpr(decl.Initializer(), nested) {
				return false
			}
			if !nested {
				if !walkTargetIdentifiers(decl.Name(), plainBinding, w.activate) {
					return false
				}
			} else if !walkTargetIdentifiers(decl.Name(), plainBinding, nil) {
				return false
			}
		}
		return true
	case ast.KindExpressionStatement:
		expr := ast.SkipParentheses(stmt.Expression())
		// A compound assignment or update expression reads its target before writing it.
		if !w.evalExpr(expr, nested) {
			return false
		}
		if !nested {
			if target := simpleWriteTarget(expr); target != nil {
				w.activate(target)
			}
		}
		return true
	case ast.KindReturnStatement, ast.KindThrowStatement:
		w.evalExpr(stmt.Expression(), nested)
		return false
	case ast.KindBlock:
		if !w.hasSingleActive() {
			return false
		}
		head, isPending := w.pendingBlocks[stmt]
		locals := stmt.Locals()
		falls := true
		if isPending && locals != nil {
			delete(w.pendingBlocks, stmt)
			for s := head; s != nil; s = s.nextInBlock {
				w.runSymbols = append(w.runSymbols, s)
			}
			savedMin := w.enterChild()
			myIdx := len(w.frames)
			w.frames = append(w.frames, livenessFrame{
				locals: locals,
			})
			if blk := stmt.AsBlock(); blk != nil && blk.Statements != nil {
				for _, child := range blk.Statements.Nodes {
					if !w.walkStmt(child) {
						falls = false
						w.frames[myIdx].active = 0
						w.frames[myIdx].singleActive = 0
						if w.minActiveFrame < myIdx {
							w.minActiveFrame = myIdx
						}
					}
				}
			}
			w.frames = w.frames[:myIdx]
			w.exitChild(savedMin)
		} else {
			if isPending {
				delete(w.pendingBlocks, stmt)
			}
			savedMin := w.enterChild()
			pushed := w.pushShadowFrame(locals)
			if blk := stmt.AsBlock(); blk != nil && blk.Statements != nil {
				for _, child := range blk.Statements.Nodes {
					if !w.walkStmt(child) {
						falls = false
						break
					}
				}
			}
			w.popShadowFrame(pushed)
			w.exitChild(savedMin)
		}
		if !nested {
			cur := &w.frames[len(w.frames)-1]
			return cur.active == cur.singleActive && falls
		}
		return falls
	case ast.KindIfStatement:
		branch := stmt.AsIfStatement()
		if !w.evalExpr(branch.Expression, nested) {
			return false
		}
		if w.hasSingleActive() {
			savedMin := w.enterChild()
			thenFalls := w.walkStmt(branch.ThenStatement)
			w.exitChild(savedMin)
			if branch.ElseStatement == nil {
				return !nested || w.hasSingleActive()
			}
			savedMin = w.enterChild()
			elseFalls := w.walkStmt(branch.ElseStatement)
			w.exitChild(savedMin)
			if !nested {
				cur := &w.frames[len(w.frames)-1]
				return cur.active == cur.singleActive && (thenFalls || elseFalls)
			}
			return thenFalls || elseFalls
		}
		// The false edge reaches the next statement without entering the body.
		return !nested && branch.ElseStatement == nil
	case ast.KindWhileStatement:
		ws := stmt.AsWhileStatement()
		if w.evalExpr(ws.Expression, nested) && w.hasSingleActive() {
			savedMin := w.enterChild()
			w.walkStmt(ws.Statement)
			w.exitChild(savedMin)
		}
		return false
	case ast.KindDoStatement:
		// Body always executes at least once before the loop condition.
		if w.hasSingleActive() {
			ds := stmt.AsDoStatement()
			savedMin := w.enterChild()
			bodyFalls := w.walkStmt(ds.Statement)
			w.exitChild(savedMin)
			if bodyFalls && w.hasSingleActive() {
				w.walkExprSingle(ds.Expression)
			}
		}
		return false
	case ast.KindTryStatement:
		// TryBlock entry is always reachable; liveness is existential and
		// walkStmt stops on throw/return/barriers inside TryBlock.
		if w.hasSingleActive() {
			savedMin := w.enterChild()
			w.walkStmt(stmt.AsTryStatement().TryBlock)
			w.exitChild(savedMin)
		}
		return false
	case ast.KindSwitchStatement:
		w.evalExpr(stmt.AsSwitchStatement().Expression, nested)
		return false
	case ast.KindForInStatement, ast.KindForOfStatement:
		if w.hasAnyActive() {
			fs := stmt.AsForInOrOfStatement()
			pushed := w.pushShadowFrame(stmt.Locals())
			ok := w.evalExpr(fs.Expression, nested)
			if ok && w.hasSingleActive() && isSafeBlockScopedForInOfInit(fs.Initializer) {
				savedMin := w.enterChild()
				w.walkStmt(fs.Statement)
				w.exitChild(savedMin)
			}
			w.popShadowFrame(pushed)
		}
		return false
	case ast.KindForStatement:
		if w.hasAnyActive() {
			forStmt := stmt.AsForStatement()
			pushed := w.pushShadowFrame(stmt.Locals())
			ok := w.walkForInit(forStmt.Initializer, nested) && w.evalExpr(forStmt.Condition, nested)
			if ok && w.hasSingleActive() {
				savedMin := w.enterChild()
				bodyFalls := w.walkStmt(forStmt.Statement)
				w.exitChild(savedMin)
				if bodyFalls && w.hasSingleActive() && forStmt.Incrementor != nil {
					w.walkExprSingle(forStmt.Incrementor)
				}
			}
			w.popShadowFrame(pushed)
		}
		return false
	case ast.KindEnumDeclaration:
		if ast.HasDecorators(stmt) {
			return false
		}
		var exports ast.SymbolTable
		if sym := stmt.Symbol(); sym != nil {
			exports = sym.Exports()
		}
		pushed := w.pushShadowFrame(exports)
		ok := true
		if members := stmt.AsEnumDeclaration().Members; members != nil {
			for _, member := range members.Nodes {
				m := member.AsEnumMember()
				if m.Name() != nil && ast.IsComputedPropertyName(m.Name()) {
					ok = false
					break
				}
				if m.Initializer != nil && !w.evalExpr(m.Initializer, nested) {
					ok = false
					break
				}
			}
		}
		w.popShadowFrame(pushed)
		return ok
	case ast.KindExportAssignment:
		return w.evalExpr(stmt.Expression(), nested)
	case ast.KindFunctionDeclaration:
		if !w.skipDeferredClosures && !hasOwnOrParamDecorators(stmt) {
			w.deferredClosures = append(w.deferredClosures, stmt)
		}
		return true
	case ast.KindEmptyStatement, ast.KindDebuggerStatement,
		ast.KindImportDeclaration, ast.KindImportEqualsDeclaration, ast.KindExportDeclaration,
		ast.KindTypeAliasDeclaration, ast.KindInterfaceDeclaration:
		return true
	default:
		return false
	}
}

func (w *fastLivenessWalker) walkForInit(init *ast.Node, nested bool) bool {
	if init == nil {
		return true
	}
	if init.Kind == ast.KindVariableDeclarationList {
		list := init.AsVariableDeclarationList()
		if list == nil || list.Declarations == nil {
			return true
		}
		for _, decl := range list.Declarations.Nodes {
			if decl.Initializer() != nil && !w.evalExpr(decl.Initializer(), nested) {
				return false
			}
			if !walkTargetIdentifiers(decl.Name(), plainBinding, nil) {
				return false
			}
		}
		return true
	}
	return w.evalExpr(init, nested)
}

func isSafeBlockScopedForInOfInit(init *ast.Node) bool {
	if init == nil || init.Kind != ast.KindVariableDeclarationList || init.Flags&ast.NodeFlagsBlockScoped == 0 {
		return false
	}
	list := init.AsVariableDeclarationList()
	if list == nil || list.Declarations == nil {
		return false
	}
	for _, decl := range list.Declarations.Nodes {
		if !walkTargetIdentifiers(decl.Name(), plainBinding, nil) {
			return false
		}
	}
	return true
}

// A computed key or non-literal default can execute code between writes even in
// the first declaration of a block. Leave that ordering to cfg.DeadWrites.
func plainBinding(element *ast.Node) bool {
	if element == nil || element.Kind != ast.KindBindingElement {
		return false
	}
	binding := element.AsBindingElement()
	return (binding.Initializer == nil || isPureLiteral(binding.Initializer)) &&
		(binding.PropertyName == nil || !ast.IsComputedPropertyName(binding.PropertyName))
}

func isPureLiteral(node *ast.Node) bool {
	switch node.Kind {
	case ast.KindTrueKeyword, ast.KindFalseKeyword, ast.KindNullKeyword,
		ast.KindNumericLiteral, ast.KindStringLiteral, ast.KindBigIntLiteral,
		ast.KindNoSubstitutionTemplateLiteral:
		return true
	}
	return false
}

// Expressions never activate writes. Each operand of a short-circuit or
// conditional expression has some path from the entry. A class static block
// can instead terminate the expression, and JSX or destructuring may reorder
// operands. Commit reads only after checking the entire expression.
func (w *fastLivenessWalker) walkExpr(node *ast.Node) bool {
	if node == nil || !w.hasAnyActive() {
		return true
	}
	return w.walkExprWithMode(node, false)
}

func (w *fastLivenessWalker) walkExprSingle(node *ast.Node) bool {
	if node == nil {
		return true
	}
	if !w.hasSingleActive() {
		return false
	}
	return w.walkExprWithMode(node, true)
}

func (w *fastLivenessWalker) walkExprWithMode(node *ast.Node, singleOnly bool) bool {
	w.exprReads = w.exprReads[:0]
	w.singleOnly = singleOnly
	if w.visitExpr(node) {
		return false
	}
	for _, r := range w.exprReads {
		s := r.sym
		if s.segment == nil {
			continue // Another read of the same write in this expression.
		}
		s.segment = nil
		f := &w.frames[r.frameIdx]
		f.active--
		if len(s.extraWrites) == 0 {
			f.singleActive--
		}
		s.proven++
		if s.proven == 1+len(s.extraWrites) {
			delete(w.bySymbol, s.sym)
		}
	}
	return true
}

func (w *fastLivenessWalker) visitExpr(node *ast.Node) bool {
	switch node.Kind {
	case ast.KindIdentifier:
		// Check lexical frames innermost-to-outermost so inner locals shadow
		// outer bindings with exact lexical parity.
		name := node.Text()
		for i := len(w.frames) - 1; i >= w.minActiveFrame; i-- {
			f := &w.frames[i]
			if f.locals == nil {
				continue
			}
			sym := f.locals.Get(name)
			if sym == nil {
				continue
			}
			if f.active > 0 {
				if s := w.bySymbol[sym]; s != nil && s.segment == f.segment &&
					((f.depth == 0 && !w.singleOnly) || len(s.extraWrites) == 0) &&
					scope.IsReferenceIdentifier(node) && isRead(node) {
					w.exprReads = append(w.exprReads, exprRead{frameIdx: i, sym: s})
				}
			}
			break
		}
		return false
	case ast.KindFunctionExpression, ast.KindArrowFunction:
		// Own and parameter decorators evaluate synchronously in the enclosing path.
		if hasOwnOrParamDecorators(node) {
			return true
		}
		if !w.skipDeferredClosures {
			w.deferredClosures = append(w.deferredClosures, node)
		}
		return false
	case ast.KindMethodDeclaration, ast.KindGetAccessor, ast.KindSetAccessor:
		// Plain object-literal methods/accessors evaluate nothing in the enclosing
		// path; computed names and own/parameter decorators evaluate synchronously.
		name := node.Name()
		if (name != nil && ast.IsComputedPropertyName(name)) || hasOwnOrParamDecorators(node) {
			return true
		}
		if !w.skipDeferredClosures {
			w.deferredClosures = append(w.deferredClosures, node)
		}
		return false
	case ast.KindJsxClosingElement, ast.KindJsxClosingFragment:
		return false
	case ast.KindBinaryExpression:
		// The RHS runs before any reads or writes in the target pattern,
		// matching cfg's isDestructuringTarget (which unwraps parentheses).
		binary := node.AsBinaryExpression()
		if binary.OperatorToken != nil && binary.OperatorToken.Kind == ast.KindEqualsToken && binary.Left != nil {
			if left := ast.SkipParentheses(binary.Left); left != nil &&
				(left.Kind == ast.KindObjectLiteralExpression || left.Kind == ast.KindArrayLiteralExpression) {
				return true
			}
		}
	case ast.KindClassExpression, ast.KindDecorator:
		// Computed names, decorators and static initializers run in the
		// enclosing path. Let the shared CFG handle their evaluation order.
		return true
	case ast.KindPropertyAccessExpression:
		return w.visitExpr(node.Expression())
	case ast.KindPropertyAssignment:
		pa := node.AsPropertyAssignment()
		if pa.Modifiers() != nil || pa.Type != nil {
			return node.ForEachChild(w.visitExpr)
		}
		if name := pa.Name(); name != nil && name.Kind == ast.KindComputedPropertyName {
			if w.visitExpr(name) {
				return true
			}
		}
		if pa.Initializer != nil {
			return w.visitExpr(pa.Initializer)
		}
		return false
	case ast.KindJsxAttribute:
		if init := node.AsJsxAttribute().Initializer; init != nil {
			return w.visitExpr(init)
		}
		return false
	}
	if node.Kind <= ast.KindLastToken || ast.IsTypeNode(node) {
		return false
	}
	return node.ForEachChild(w.visitExpr)
}

func (w *fastLivenessWalker) checkDeferredClosures() {
	remaining := 0
	for _, s := range w.runSymbols {
		if w.bySymbol[s.sym] != nil &&
			(!w.globalScript || s.root != w.file) &&
			!hasAmbientDeclaration(s.sym) {
			w.runSymbols[remaining] = s
			remaining++
		}
	}
	if remaining == 0 {
		return
	}
	if w.captureNames == nil {
		w.captureNames = make(map[string]struct{}, remaining)
		w.captureSymbols = make(map[*ast.Symbol]*assignedSymbol, remaining)
	} else {
		clear(w.captureNames)
		clear(w.captureSymbols)
	}
	if w.scannedClosures == nil {
		w.scannedClosures = make(map[*ast.Node]bool)
	}
	for _, s := range w.runSymbols[:remaining] {
		w.captureSymbols[s.sym] = s
		w.captureNames[s.sym.Name()] = struct{}{}
		for _, decl := range s.sym.Declarations() {
			if name := decl.Name(); name != nil && ast.IsIdentifier(name) {
				w.captureNames[name.Text()] = struct{}{}
			}
		}
	}
	var visit func(*ast.Node) bool
	visit = func(n *ast.Node) bool {
		if n.Kind == ast.KindIdentifier {
			if _, ok := w.captureNames[n.Text()]; ok && isRead(n) {
				if sym := w.ctx.Refs.ResolveInFile(n); sym != nil {
					if s := w.captureSymbols[sym]; s != nil && !cfg.RunsSynchronouslyIn(n, s.root) {
						s.captured = true
						delete(w.bySymbol, sym)
						delete(w.captureSymbols, sym)
						remaining--
						return remaining == 0
					}
				}
			}
			return false
		}
		// Never re-enter a nested closure root already scanned by an outer
		// block's checkDeferredClosures so deeply nested functions stay O(N);
		// any remaining captures are resolved in one shared pass by
		// collectRemainingReads.
		if cfg.IsRoot(n) {
			if w.scannedClosures[n] {
				return false
			}
			w.scannedClosures[n] = true
		}
		return visitPrunedChildren(n, visit)
	}
	for _, fn := range w.deferredClosures {
		if w.scannedClosures[fn] {
			continue
		}
		w.scannedClosures[fn] = true
		fnName := fn.Name()
		fn.ForEachChild(func(child *ast.Node) bool {
			if child == fnName {
				return false
			}
			return visit(child)
		})
		if remaining == 0 {
			return
		}
	}
}

func hasOwnOrParamDecorators(node *ast.Node) bool {
	if ast.HasDecorators(node) {
		return true
	}
	if params := node.ParameterList(); params != nil {
		for _, param := range params.Nodes {
			if ast.HasDecorators(param) {
				return true
			}
		}
	}
	return false
}

func isRead(id *ast.Node) bool {
	return !utils.IsWriteReference(id) || isReadWriteReference(id)
}

// visitPrunedChildren traverses only child subtrees of n that can contain
// reference-position identifiers, skipping leaf tokens, JSDoc, imports,
// break/continue labels, and non-computed property/attribute names.
func visitPrunedChildren(n *ast.Node, visit func(*ast.Node) bool) bool {
	if n.Kind <= ast.KindLastToken || ast.IsJSDocNode(n) || n.Flags&ast.NodeFlagsJSDoc != 0 {
		return false
	}
	switch n.Kind {
	case ast.KindPropertyAccessExpression:
		if expr := n.AsPropertyAccessExpression().Expression; expr != nil {
			return visit(expr)
		}
		return false
	case ast.KindPropertyAssignment:
		pa := n.AsPropertyAssignment()
		if pa.Modifiers() != nil || pa.Type != nil {
			return n.ForEachChild(visit)
		}
		if name := pa.Name(); name != nil && name.Kind == ast.KindComputedPropertyName {
			if visit(name) {
				return true
			}
		}
		if pa.Initializer != nil {
			return visit(pa.Initializer)
		}
		return false
	case ast.KindQualifiedName:
		if left := n.AsQualifiedName().Left; left != nil {
			return visit(left)
		}
		return false
	case ast.KindJsxAttribute:
		if init := n.AsJsxAttribute().Initializer; init != nil {
			return visit(init)
		}
		return false
	case ast.KindImportDeclaration, ast.KindBreakStatement, ast.KindContinueStatement:
		return false
	}
	return n.ForEachChild(visit)
}

// Scan each outermost unresolved root once. Pending names are partitioned by
// owning root so unrelated functions never trigger ResolveInFile for names
// scoped elsewhere, and a file-level scan stops as soon as all file-root
// bindings have been resolved/captured, jumping directly to remaining roots.
func (c *assignments) collectRemainingReads(ctx *rule.RuleContext) {
	if len(c.bySymbol) == 0 {
		return
	}
	file := ctx.SourceFile.AsNode()
	globalScript := ast.IsGlobalSourceFile(file)
	namesByRoot := make(map[*ast.Node]map[string]bool)
	fileRootRemaining := 0
	for sym, s := range c.bySymbol {
		if (globalScript && s.root == file) || hasAmbientDeclaration(sym) {
			c.collectIndexedReads(ctx)
			return
		}
		if s.root == file {
			fileRootRemaining++
		}
		names := namesByRoot[s.root]
		if names == nil {
			names = make(map[string]bool)
			namesByRoot[s.root] = names
		}
		names[sym.Name()] = true
		// A reference can spell the declaration name instead of the
		// symbol's exported name, as in a named default export.
		for _, decl := range sym.Declarations() {
			if name := decl.Name(); name != nil && ast.IsIdentifier(name) {
				names[name.Text()] = true
			}
		}
	}

	visitedRoots := make(map[*ast.Node]bool, len(namesByRoot))
	activeNameCounts := make(map[string]int, len(c.bySymbol))
	pushNames := func(names map[string]bool) {
		for name := range names {
			activeNameCounts[name]++
		}
	}
	popNames := func(names map[string]bool) {
		for name := range names {
			if count := activeNameCounts[name] - 1; count > 0 {
				activeNameCounts[name] = count
			} else {
				delete(activeNameCounts, name)
			}
		}
	}
	fileNames := namesByRoot[file]
	fileNamesActive := false
	inFileScan := false
	activeDepth := 0

	var visit func(*ast.Node) bool
	visit = func(n *ast.Node) bool {
		if n.Kind == ast.KindIdentifier {
			if activeNameCounts[n.Text()] == 0 || !isRead(n) {
				return false
			}
			if s := c.bySymbol[ctx.Refs.ResolveInFile(n)]; s != nil {
				if !c.addRead(s, n) && s.root == file {
					fileRootRemaining--
					if fileRootRemaining == 0 && fileNamesActive {
						popNames(fileNames)
						fileNamesActive = false
					}
				}
			}
			if len(c.bySymbol) == 0 {
				return true
			}
			return inFileScan && fileRootRemaining == 0 && activeDepth == 1
		}
		if subNames := namesByRoot[n]; subNames != nil && !visitedRoots[n] {
			visitedRoots[n] = true
			pushNames(subNames)
			activeDepth++
			stopped := visitPrunedChildren(n, visit)
			activeDepth--
			popNames(subNames)
			if stopped || len(c.bySymbol) == 0 {
				return true
			}
			return inFileScan && fileRootRemaining == 0 && activeDepth == 1
		}
		return visitPrunedChildren(n, visit)
	}

	if fileNames != nil {
		visitedRoots[file] = true
		inFileScan = true
		fileNamesActive = true
		activeDepth = 1
		pushNames(fileNames)
		file.ForEachChild(visit)
		if fileNamesActive {
			popNames(fileNames)
			fileNamesActive = false
		}
		activeDepth = 0
		inFileScan = false
		if len(c.bySymbol) == 0 {
			return
		}
	}

	for root, rootNames := range namesByRoot {
		if visitedRoots[root] {
			continue
		}
		if ast.FindAncestor(root.Parent, func(parent *ast.Node) bool {
			return namesByRoot[parent] != nil && !visitedRoots[parent]
		}) != nil {
			continue
		}
		visitedRoots[root] = true
		pushNames(rootNames)
		activeDepth = 1
		root.ForEachChild(visit)
		activeDepth = 0
		popNames(rootNames)
		if len(c.bySymbol) == 0 {
			return
		}
	}
}

// Checker-merged globals and ambient symbols need the full reference index.
// Once built, reuse it for every remaining binding in this file.
func (c *assignments) collectIndexedReads(ctx *rule.RuleContext) {
	for sym, s := range c.bySymbol {
		for _, ref := range ctx.Refs.References(sym) {
			if isRead(ref) && !c.addRead(s, ref) {
				break
			}
		}
	}
}

// Group bindings on their first read so CFG analysis follows traversal
// order. Unread bindings are handled by no-unused-vars. A closure can
// observe any write, so stop tracking a binding as soon as it escapes.
func (c *assignments) addRead(s *assignedSymbol, id *ast.Node) bool {
	if s.captured || !cfg.RunsSynchronouslyIn(id, s.root) {
		s.captured = true
		delete(c.bySymbol, s.sym)
		return false
	}
	if len(s.reads) == 0 {
		c.byRoot.Set(s.root, append(c.byRoot.GetOrZero(s.root), s))
	}
	s.reads = append(s.reads, id)
	return true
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
