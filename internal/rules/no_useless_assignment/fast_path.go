package no_useless_assignment

import (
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

// A write is live if a read follows it on a straight-line path before the next write.
// Scan each statement list independently. Single-write bindings (len(extraWrites) == 0)
// cannot be overwritten by another write in the root, so reads inside guaranteed-reachable
// structured child statements (with block/loop shadowing tracked on the shadow stack) also
// prove them live without invoking the full CFG. Leave all multi-write joins and complex
// syntax (try, switch bodies, loop fallthrough) to cfg.DeadWrites.
type fastLivenessWalker struct {
	bySymbol     map[*ast.Symbol]*assignedSymbol
	locals       ast.SymbolTable
	shadow0      ast.SymbolTable
	shadowed     []ast.SymbolTable
	segment      *ast.Node
	active       int
	singleActive int
	singleOnly   bool
	exprReads    []*assignedSymbol
}

func (w *fastLivenessWalker) pushShadow(locals ast.SymbolTable) bool {
	if locals == nil {
		return false
	}
	if w.shadow0 == nil {
		w.shadow0 = locals
		return true
	}
	w.shadowed = append(w.shadowed, locals)
	return true
}

func (w *fastLivenessWalker) popShadow(pushed bool) {
	if !pushed {
		return
	}
	if len(w.shadowed) > 0 {
		w.shadowed = w.shadowed[:len(w.shadowed)-1]
		return
	}
	w.shadow0 = nil
}

func (w *fastLivenessWalker) isShadowed(name string) bool {
	if w.shadow0 == nil {
		return false
	}
	if w.shadow0.Get(name) != nil {
		return true
	}
	for _, table := range w.shadowed {
		if table.Get(name) != nil {
			return true
		}
	}
	return false
}

func (w *fastLivenessWalker) run(block *ast.Node) {
	statements := block.Statements()
	// A case test can contain a write even when the clause has no body.
	if len(statements) == 0 {
		return
	}
	w.locals = ast.GetEnclosingBlockScopeContainer(statements[0]).Locals()
	if w.locals == nil {
		return
	}
	w.shadow0 = nil
	w.shadowed = w.shadowed[:0]
	w.active = 0
	w.singleActive = 0
	for _, stmt := range statements {
		if !w.walkStmt(stmt, 0) {
			w.active = 0
			w.singleActive = 0
		}
	}
}

func (w *fastLivenessWalker) activate(id *ast.Node) {
	s := w.bySymbol[w.locals.Get(id.Text())]
	if s == nil || s.nextWrite() != id {
		return
	}
	// The first write identifies this run of statements. A barrier starts
	// a new run without clearing or restoring any other binding's state.
	if w.active == 0 {
		w.segment = id
	}
	s.segment = w.segment
	w.active++
	if len(s.extraWrites) == 0 {
		w.singleActive++
	}
}

func (w *fastLivenessWalker) evalExpr(node *ast.Node, nested bool) bool {
	if nested {
		return w.walkExprSingle(node)
	}
	return w.walkExpr(node)
}

// walkStmt walks a statement at nesting depth (0 = current block, >0 = child
// statement whose entry is guaranteed reachable in cfg.DeadWrites) and returns
// whether active writes can reach the statement immediately following stmt.
// Nested walks (depth > 0) only prove single-write bindings and never activate
// new writes.
func (w *fastLivenessWalker) walkStmt(stmt *ast.Node, depth int) bool {
	if stmt == nil {
		return true
	}
	nested := depth > 0
	if nested && (w.singleActive == 0 || depth > maxChildScanDepth) {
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
		// A compound assignment reads its target before it writes it.
		if !w.evalExpr(expr, nested) {
			return false
		}
		if !nested && ast.IsAssignmentExpression(expr, false) && !ast.IsLogicalOrCoalescingAssignmentExpression(expr) {
			if target := ast.SkipParentheses(expr.AsBinaryExpression().Left); ast.IsIdentifier(target) {
				w.activate(target)
			}
		}
		return true
	case ast.KindReturnStatement, ast.KindThrowStatement:
		w.evalExpr(stmt.Expression(), nested)
		return false
	case ast.KindBlock:
		if w.singleActive == 0 {
			return false
		}
		pushed := w.pushShadow(stmt.Locals())
		falls := true
		if blk := stmt.AsBlock(); blk != nil && blk.Statements != nil {
			for _, child := range blk.Statements.Nodes {
				if !w.walkStmt(child, depth+1) {
					falls = false
					break
				}
			}
		}
		w.popShadow(pushed)
		if !nested {
			return w.active == w.singleActive && falls
		}
		return falls
	case ast.KindIfStatement:
		branch := stmt.AsIfStatement()
		if !w.evalExpr(branch.Expression, nested) {
			return false
		}
		if w.singleActive > 0 {
			thenFalls := w.walkStmt(branch.ThenStatement, depth+1)
			if branch.ElseStatement == nil {
				return !nested || w.singleActive > 0
			}
			elseFalls := w.walkStmt(branch.ElseStatement, depth+1)
			if !nested {
				return w.active == w.singleActive && (thenFalls || elseFalls)
			}
			return thenFalls || elseFalls
		}
		// The false edge reaches the next statement without entering the body.
		return !nested && branch.ElseStatement == nil
	case ast.KindWhileStatement:
		ws := stmt.AsWhileStatement()
		if w.evalExpr(ws.Expression, nested) && w.singleActive > 0 {
			w.walkStmt(ws.Statement, depth+1)
		}
		return false
	case ast.KindSwitchStatement:
		w.evalExpr(stmt.AsSwitchStatement().Expression, nested)
		return false
	case ast.KindForInStatement, ast.KindForOfStatement:
		if w.active != 0 {
			fs := stmt.AsForInOrOfStatement()
			pushed := w.pushShadow(stmt.Locals())
			ok := w.evalExpr(fs.Expression, nested)
			if ok && w.singleActive > 0 && isSafeBlockScopedForInOfInit(fs.Initializer) {
				w.walkStmt(fs.Statement, depth+1)
			}
			w.popShadow(pushed)
		}
		return false
	case ast.KindForStatement:
		if w.active != 0 {
			forStmt := stmt.AsForStatement()
			pushed := w.pushShadow(stmt.Locals())
			ok := w.walkForInit(forStmt.Initializer, nested) && w.evalExpr(forStmt.Condition, nested)
			if ok && w.singleActive > 0 {
				if w.walkStmt(forStmt.Statement, depth+1) && w.singleActive > 0 && forStmt.Incrementor != nil {
					w.walkExprSingle(forStmt.Incrementor)
				}
			}
			w.popShadow(pushed)
		}
		return false
	case ast.KindExportAssignment:
		return w.evalExpr(stmt.Expression(), nested)
	case ast.KindFunctionDeclaration, ast.KindEmptyStatement, ast.KindDebuggerStatement,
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
	if node == nil || w.active == 0 {
		return true
	}
	return w.walkExprWithMode(node, false)
}

func (w *fastLivenessWalker) walkExprSingle(node *ast.Node) bool {
	if node == nil {
		return true
	}
	if w.singleActive == 0 {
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
	for _, s := range w.exprReads {
		if s.segment == nil {
			continue // Another read of the same write in this expression.
		}
		s.segment = nil
		w.active--
		if len(s.extraWrites) == 0 {
			w.singleActive--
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
		// Only prove a use when the nearest block's own locals bind the
		// identifier. Leave all outer-scope lookup to reference collection.
		name := node.Text()
		if w.isShadowed(name) {
			return false
		}
		s := w.bySymbol[w.locals.Get(name)]
		if s != nil && s.segment == w.segment && (!w.singleOnly || len(s.extraWrites) == 0) &&
			scope.IsReferenceIdentifier(node) && isRead(node) {
			w.exprReads = append(w.exprReads, s)
		}
		return false
	case ast.KindFunctionExpression, ast.KindArrowFunction:
		// Own and parameter decorators evaluate synchronously in the enclosing path.
		return hasOwnOrParamDecorators(node)
	case ast.KindMethodDeclaration, ast.KindGetAccessor, ast.KindSetAccessor:
		// Plain object-literal methods/accessors evaluate nothing in the enclosing
		// path; computed names and own/parameter decorators evaluate synchronously.
		name := node.Name()
		return (name != nil && ast.IsComputedPropertyName(name)) || hasOwnOrParamDecorators(node)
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
	}
	if ast.IsTypeNode(node) {
		return false
	}
	return node.ForEachChild(w.visitExpr)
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

// Scan each outermost unresolved root once. Names filter candidates, while
// the binder symbol distinguishes shadowed bindings and same-named locals.
func (c *assignments) collectRemainingReads(ctx *rule.RuleContext) {
	file := ctx.SourceFile.AsNode()
	globalScript := ast.IsGlobalSourceFile(file)
	scanFile := false
	names := make(map[string]bool)
	for sym, s := range c.bySymbol {
		if (globalScript && s.root == file) || hasAmbientDeclaration(sym) {
			c.collectIndexedReads(ctx)
			return
		}
		scanFile = scanFile || s.root == file
		names[sym.Name()] = true
		// A reference can spell the declaration name instead of the
		// symbol's exported name, as in a named default export.
		for _, decl := range sym.Declarations() {
			if name := decl.Name(); name != nil && ast.IsIdentifier(name) {
				names[name.Text()] = true
			}
		}
	}

	var visit func(*ast.Node) bool
	visit = func(n *ast.Node) bool {
		if !ast.IsIdentifier(n) {
			return n.ForEachChild(visit)
		}
		if !names[n.Text()] || !isRead(n) {
			return false
		}
		if s := c.bySymbol[ctx.Refs.ResolveInFile(n)]; s != nil {
			c.addRead(s, n)
		}
		return len(c.bySymbol) == 0
	}
	if scanFile {
		file.ForEachChild(visit)
		return
	}
	roots := make(map[*ast.Node]bool)
	for _, s := range c.bySymbol {
		roots[s.root] = true
	}
	for root := range roots {
		if ast.FindAncestor(root.Parent, func(parent *ast.Node) bool { return roots[parent] }) == nil {
			root.ForEachChild(visit)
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
