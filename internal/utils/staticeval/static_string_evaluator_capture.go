package staticeval

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/utils"
)

type staticReferenceTransfer struct {
	value, site *ast.Node
	copied      bool
	binding     bool
	nested      bool
	iterable    bool
}

type staticEscapeFacts struct {
	call       *ast.Node
	collecting bool
	explicit   map[*ast.Symbol]staticReferenceFlags
	// A false entry only exposes elements through a spread. The elements
	// may change, but the call does not receive the array itself.
	sites           map[*ast.Symbol]map[*ast.Node]bool
	visited         map[*ast.Symbol]staticReferenceFlags
	captures        map[*ast.Symbol]staticEvalResult
	capturing       map[*ast.Symbol]bool
	ownCaptures     map[*ast.Symbol]*staticObjectValue
	directEvalCalls []*ast.Node
}

func newStaticEscapeFacts() *staticEscapeFacts {
	return &staticEscapeFacts{
		explicit:  make(map[*ast.Symbol]staticReferenceFlags),
		sites:     make(map[*ast.Symbol]map[*ast.Node]bool),
		visited:   make(map[*ast.Symbol]staticReferenceFlags),
		captures:  make(map[*ast.Symbol]staticEvalResult),
		capturing: make(map[*ast.Symbol]bool),
	}
}

func executionRoot(node *ast.Node) *ast.Node {
	var prev *ast.Node
	for node != nil {
		switch node.Kind {
		case ast.KindSourceFile,
			ast.KindFunctionDeclaration,
			ast.KindFunctionExpression,
			ast.KindArrowFunction,
			ast.KindConstructor,
			ast.KindDecorator:
			return node
		case ast.KindMethodDeclaration,
			ast.KindGetAccessor,
			ast.KindSetAccessor:
			// Computed property names evaluate synchronously when the
			// enclosing object or class is defined, not when invoked.
			if prev == nil || prev != node.Name() {
				return node
			}
		case ast.KindPropertyDeclaration:
			// Static field initializers and static blocks run in source order
			// within the enclosing execution root (after computed member names).
			// Only instance field and auto-accessor initializers wait for
			// construction and can run per instance.
			if !ast.IsStatic(node) && prev != nil && prev == node.Initializer() {
				return node
			}
		}
		prev = node
		node = node.Parent
	}
	return nil
}

// TryEvalAtRead avoids starting a file-wide reference scan. A string returned
// with deferred=true is a candidate only. It can rule out a match, but must
// be checked with EvalAtRead before reporting one.
func (e *StaticStringEvaluator) TryEvalAtRead(node *ast.Node) (value string, ok, deferred bool) {
	if e.referenceFlagsComputed {
		value, ok = e.EvalAtRead(node)
		return value, ok, false
	}
	e.probing = true
	e.needsReferenceScan = false
	defer func() {
		e.probing = false
		e.needsReferenceScan = false
	}()
	value, ok = e.Eval(node)
	return value, ok, e.needsReferenceScan
}

// EvalAtRead evaluates a string at the point its expression is read. With
// call-escape tracking, a later invocation cannot change an already read value.
func (e *StaticStringEvaluator) EvalAtRead(node *ast.Node) (string, bool) {
	if !canCaptureAt(node) {
		return e.Eval(node)
	}
	previous := e.capturePoint
	e.capturePoint = node
	defer func() { e.capturePoint = previous }()
	return e.Eval(node)
}

func canCaptureAt(node *ast.Node) bool {
	root := executionRoot(node)
	if root != nil && ast.IsPropertyDeclaration(root) {
		return false
	}
	for parent := node; parent != root; parent = parent.Parent {
		// A later call can precede the next iteration or instance.
		if ast.IsIterationStatement(parent, false) {
			return false
		}
	}
	return true
}

// Destructuring evaluates its source before the pattern, including computed
// keys and default values. Siblings within a pattern still run left to right.
func destructuringParts(node *ast.Node) (pattern, source *ast.Node) {
	// An omitted array element, as in [, x], has no binding name.
	if ast.IsDeclarationBindingElement(node) && node.Name() != nil && ast.IsBindingPattern(node.Name()) {
		return node.Name(), node.Initializer()
	}
	if ast.IsDestructuringAssignment(node) {
		assignment := node.AsBinaryExpression()
		return assignment.Left, assignment.Right
	}
	if node.Kind == ast.KindForOfStatement {
		forOf := node.AsForInOrOfStatement()
		if forOf != nil && forOf.Initializer != nil && forOf.Expression != nil {
			return forOf.Initializer, forOf.Expression
		}
	}
	return nil, nil
}

func forOfExpressionForDeclaration(declaration *ast.Node) *ast.Node {
	if declaration == nil || declaration.Kind != ast.KindVariableDeclaration ||
		declaration.Parent == nil || declaration.Parent.Kind != ast.KindVariableDeclarationList ||
		declaration.Parent.Parent == nil || declaration.Parent.Parent.Kind != ast.KindForOfStatement {
		return nil
	}
	forOf := declaration.Parent.Parent.AsForInOrOfStatement()
	if forOf == nil || forOf.Initializer != declaration.Parent {
		return nil
	}
	return forOf.Expression
}

func evaluatedBy(site, point *ast.Node) bool {
	before := site.End() <= point.End()
	left, right := site, point
	if !before {
		left, right = point, site
	}
	for part := left; part.Parent != nil && part.End() < right.End(); part = part.Parent {
		parent := part.Parent
		pattern, source := destructuringParts(parent)
		if part == pattern && source != nil && ast.IsNodeDescendantOf(right, source) {
			return !before
		}
		// All computed member names of a class evaluate before its static
		// field initializers and static blocks.
		if ast.IsClassStaticBlockDeclaration(parent) ||
			ast.IsPropertyDeclaration(parent) && ast.IsStatic(parent) && part == parent.Initializer() {
			class := parent.Parent
			for n := right; n != nil && n.End() < class.End(); n = n.Parent {
				if ast.IsComputedPropertyName(n) && n.Parent.Parent == class {
					return !before
				}
			}
		}
	}
	return before
}

// Capture immutable values at initialization, including primitive elements
// copied into a fresh literal container. Containers retaining object references
// use ordinary evaluation. Capture views share facts without another file scan.
func (e *StaticStringEvaluator) capturedInitializer(initializer *ast.Node, symbol *ast.Symbol) staticEvalResult {
	if e.escapeFacts == nil || e.escapeFacts.collecting || e.capturePoint != nil && initializer.End() > e.capturePoint.Pos() {
		return staticEvalResult{}
	}
	if result, found := e.escapeFacts.captures[symbol]; found {
		return result
	}
	if e.escapeFacts.capturing[symbol] || !canCaptureAt(initializer) || e.HasSideEffect(initializer, false) {
		return staticEvalResult{}
	}
	e.escapeFacts.capturing[symbol] = true
	defer delete(e.escapeFacts.capturing, symbol)
	view := e.fresh()
	view.trackCallEscapes = true
	view.useReferenceFacts(e)
	view.capturePoint = initializer
	view.resolving[symbol] = true
	result := view.evalValue(initializer)
	literal := utils.SkipAssertionsAndParens(initializer)
	freshContainer := literal != nil && (literal.Kind == ast.KindObjectLiteralExpression || literal.Kind == ast.KindArrayLiteralExpression)
	if !result.ok || !IsPrimitiveStaticValue(result.value) && (!freshContainer || !view.hasOnlyPrimitiveChildren(initializer)) {
		result = staticEvalResult{}
	} else if object, ok := result.value.(*staticObjectValue); ok && object.prototypeSet && object.prototype != nil {
		// The own primitive properties were copied at initialization. Retain
		// them separately, without making a snapshot of the live prototype
		// available to whole-object or inherited-property evaluation.
		own := *object
		own.prototype, own.prototypeSet = nil, false
		if e.escapeFacts.ownCaptures == nil {
			e.escapeFacts.ownCaptures = make(map[*ast.Symbol]*staticObjectValue)
		}
		e.escapeFacts.ownCaptures[symbol] = &own
		result = staticEvalResult{}
	}
	e.escapeFacts.captures[symbol] = result
	return result
}

func (e *StaticStringEvaluator) capturedOwnMember(node *ast.Node, key string) staticEvalResult {
	initializer, symbol, ok := e.resolveIdentifierInitializer(node)
	if !ok || e.resolving[symbol] || e.hasPropertyMutation(symbol) ||
		e.capturePoint != nil && initializer.End() > e.capturePoint.Pos() {
		return staticEvalResult{}
	}
	e.resolving[symbol] = true
	defer delete(e.resolving, symbol)
	e.capturedInitializer(initializer, symbol)
	if e.escapeFacts != nil {
		if own := e.escapeFacts.ownCaptures[symbol]; own != nil {
			if value, found := staticObjectOwnProperty(own, key); found {
				return staticEvalResult{value: value, ok: true}
			}
		}
	}
	return e.capturedOwnMember(initializer, key)
}

// Keep every completed reference fact together when constructing an evaluation
// view. Expression caches and recursion stacks remain local to the view.
func (e *StaticStringEvaluator) useReferenceFacts(source *StaticStringEvaluator) {
	e.referenceFlags = source.referenceFlags
	e.storedReferences = source.storedReferences
	e.escapeFacts = source.escapeFacts
	e.arrayPrototypeMutated = source.arrayPrototypeMutated
	e.stringPrototypeMutated = source.stringPrototypeMutated
	e.objectPrototypeMutated = source.objectPrototypeMutated
	e.referenceFlagsComputed = true
}

func (e *StaticStringEvaluator) recordBindingTransfer(target, value, site *ast.Node, nested, copied, iterable bool) {
	symbol := e.referenceSymbol(utils.SkipAssertionsAndParens(target))
	e.recordSymbolBindingTransfer(symbol, value, site, nested, copied, iterable)
}

func (e *StaticStringEvaluator) recordSymbolBindingTransfer(symbol *ast.Symbol, value, site *ast.Node, nested, copied, iterable bool) {
	if symbol == nil {
		return
	}
	if e.storedReferences == nil {
		e.storedReferences = make(map[*ast.Symbol][]staticReferenceTransfer)
	}
	e.storedReferences[symbol] = append(e.storedReferences[symbol], staticReferenceTransfer{
		value:    value,
		site:     site,
		copied:   copied,
		binding:  true,
		nested:   nested,
		iterable: iterable,
	})
}

func (e *StaticStringEvaluator) bindingNameSymbol(id *ast.Node) *ast.Symbol {
	if e.referenceResolver == nil && e.typeChecker != nil {
		if id.Flags&ast.NodeFlagsInWithStatement != 0 {
			return e.typeChecker.ResolveName(id.Text(), id, ast.SymbolFlagsValue|ast.SymbolFlagsAlias, false)
		}
		return e.typeChecker.GetSymbolAtLocation(id)
	}
	return utils.BindingNameSymbol(id)
}

func isDirectEvalCall(node *ast.Node) bool {
	if !ast.IsCallExpression(node) || node.AsCallExpression().QuestionDotToken != nil {
		return false
	}
	callee := ast.SkipOuterExpressions(node.Expression(), ast.OEKAll)
	return ast.IsIdentifier(callee) && callee.Text() == "eval"
}

func isVariableScopeNode(node *ast.Node) bool {
	if node == nil {
		return false
	}
	switch node.Kind {
	case ast.KindSourceFile, ast.KindModuleBlock, ast.KindClassStaticBlockDeclaration:
		return true
	default:
		return ast.IsFunctionLikeDeclaration(node)
	}
}

func evalVariableScope(evalNode *ast.Node) *ast.Node {
	prev := evalNode
	for cur := evalNode.Parent; cur != nil; cur = cur.Parent {
		if cur.Kind == ast.KindPropertyDeclaration && prev == cur.Initializer() {
			return cur
		}
		if ast.IsFunctionLikeDeclaration(cur) {
			if prev == cur.Name() || ast.IsDecorator(prev) || isInParameterDecorator(evalNode, cur) {
				prev = cur
				continue
			}
			return cur
		}
		if cur.Kind == ast.KindSourceFile || cur.Kind == ast.KindModuleBlock || cur.Kind == ast.KindClassStaticBlockDeclaration {
			return cur
		}
		prev = cur
	}
	return nil
}

func isInParameterDecorator(node, fn *ast.Node) bool {
	for cur := node; cur != nil && cur != fn; cur = cur.Parent {
		if ast.IsDecorator(cur) && cur.Parent != nil && cur.Parent.Kind == ast.KindParameter && cur.Parent.Parent == fn {
			return true
		}
	}
	return false
}

// isShadowedByDirectEval reports whether a direct eval in an enclosing
// variable scope of expr can inject a sloppy-mode `var` binding that shadows
// an outer declaration (or a global builtin when decl == nil).
func (e *StaticStringEvaluator) isShadowedByDirectEval(expr, decl *ast.Node) bool {
	if !e.trackCallEscapes || e.sourceFile == nil || !utils.SourceFileMayHaveIdentifier(e.sourceFile, "eval") {
		return false
	}
	if !e.ensureReferenceFlags() || e.escapeFacts == nil || len(e.escapeFacts.directEvalCalls) == 0 {
		return false
	}
	for cur := expr.Parent; cur != nil; cur = cur.Parent {
		if decl != nil && ast.IsNodeDescendantOf(decl, cur) {
			return false
		}
		if isVariableScopeNode(cur) {
			for _, evalNode := range e.escapeFacts.directEvalCalls {
				if evalVariableScope(evalNode) == cur {
					return true
				}
			}
		}
	}
	return false
}

func evalCanReachSymbol(evalNode *ast.Node, symbol *ast.Symbol, file *ast.SourceFile) bool {
	if evalNode == nil || symbol == nil {
		return false
	}
	if len(symbol.Declarations()) == 0 {
		return true
	}
	for _, decl := range symbol.Declarations() {
		if decl == nil {
			continue
		}
		if file != nil && ast.GetSourceFileOfNode(decl) != file {
			return true
		}
		if scope := declarationScope(decl, isMutableNamespaceDeclaration(decl)); scope != nil && ast.IsNodeDescendantOf(evalNode, scope) {
			return true
		}
	}
	return false
}

func declarationScope(decl *ast.Node, skipModuleBlock bool) *ast.Node {
	if decl == nil {
		return nil
	}
	blockScoped := false
	if decl.Kind == ast.KindVariableDeclaration && decl.Parent != nil && decl.Parent.Kind == ast.KindVariableDeclarationList {
		blockScoped = decl.Parent.Flags&ast.NodeFlagsBlockScoped != 0
	} else if decl.Kind == ast.KindBindingElement {
		if root := utils.EnclosingVariableDeclarationOfBindingElement(decl); root != nil && root.Parent != nil {
			blockScoped = root.Parent.Flags&ast.NodeFlagsBlockScoped != 0
		}
	}
	for cur := decl.Parent; cur != nil; cur = cur.Parent {
		switch cur.Kind {
		case ast.KindSourceFile, ast.KindClassStaticBlockDeclaration:
			return cur
		case ast.KindModuleBlock:
			if !skipModuleBlock {
				return cur
			}
		case ast.KindBlock, ast.KindCaseBlock, ast.KindForStatement, ast.KindForInStatement, ast.KindForOfStatement:
			if blockScoped {
				return cur
			}
		default:
			if ast.IsFunctionLikeDeclaration(cur) {
				return cur
			}
		}
	}
	return nil
}

func (e *StaticStringEvaluator) recordForOfVarDeclarations(forOf *ast.ForInOrOfStatement) {
	declList := forOf.Initializer.AsVariableDeclarationList()
	if declList == nil || declList.Declarations == nil {
		return
	}
	for _, decl := range declList.Declarations.Nodes {
		utils.CollectBindingNames(decl.Name(), func(id *ast.Node, _ string) {
			sym := e.bindingNameSymbol(id)
			if sym == nil || (len(sym.Declarations()) <= 1 && forOf.Initializer.Flags&ast.NodeFlagsBlockScoped != 0) {
				return
			}
			e.recordSymbolBindingTransfer(sym, forOf.Expression, id, true, false, true)
		})
	}
}

// visitForOfTarget walks a non-declaring `for...of` target once in left-to-right
// runtime order, visiting subexpressions (computed keys, defaults, member
// objects) and recording one transfer per leaf. Ancestor `=` defaults are
// resolved lazily with memoization when a leaf is followed, keeping both
// recording and propagation linear in pattern size.
func (e *StaticStringEvaluator) visitForOfTarget(
	target, value *ast.Node,
	nested, iterable bool,
	visit func(*ast.Node),
	explicitWrites *[]*ast.Node,
) {
	raw := target
	target = utils.SkipAssertionsAndParens(target)
	if target == nil {
		return
	}
	switch target.Kind {
	case ast.KindIdentifier:
		e.markReference(target, staticReferenceWrite)
		e.recordBindingTransfer(target, value, target, nested, false, iterable)
	case ast.KindPropertyAccessExpression, ast.KindElementAccessExpression:
		object := utils.AccessExpressionObject(target)
		visit(object)
		if target.Kind == ast.KindElementAccessExpression {
			visit(target.AsElementAccessExpression().ArgumentExpression)
		}
		*explicitWrites = append(*explicitWrites, object)
		e.recordStoredTransfer(object, value, target, false, iterable, nested)
	case ast.KindBinaryExpression:
		binary := target.AsBinaryExpression()
		if binary != nil && binary.OperatorToken != nil && binary.OperatorToken.Kind == ast.KindEqualsToken {
			left := utils.SkipAssertionsAndParens(binary.Left)
			if left != nil && (left.Kind == ast.KindArrayLiteralExpression || left.Kind == ast.KindObjectLiteralExpression) {
				visit(binary.Right)
				e.visitForOfTarget(binary.Left, value, nested, iterable, visit, explicitWrites)
			} else {
				e.visitForOfTarget(binary.Left, value, nested, iterable, visit, explicitWrites)
				visit(binary.Right)
			}
			return
		}
		visit(raw)
	case ast.KindShorthandPropertyAssignment:
		shorthand := target.AsShorthandPropertyAssignment()
		if shorthand != nil && shorthand.Name() != nil {
			if shorthand.ObjectAssignmentInitializer != nil {
				visit(shorthand.ObjectAssignmentInitializer)
			}
			e.markReference(shorthand.Name(), staticReferenceWrite)
			e.recordBindingTransfer(shorthand.Name(), value, target, nested, false, iterable)
			if shorthand.ObjectAssignmentInitializer != nil {
				e.recordBindingTransfer(shorthand.Name(), shorthand.ObjectAssignmentInitializer, target, false, false, false)
			}
		}
	case ast.KindPropertyAssignment:
		if pa := target.AsPropertyAssignment(); pa != nil {
			visit(pa.Name())
			e.visitForOfTarget(pa.Initializer, value, true, iterable, visit, explicitWrites)
		}
	case ast.KindArrayLiteralExpression:
		if arr := target.AsArrayLiteralExpression(); arr != nil && arr.Elements != nil {
			for _, elem := range arr.Elements.Nodes {
				if elem.Kind == ast.KindSpreadElement {
					e.visitForOfTarget(elem.Expression(), value, true, iterable, visit, explicitWrites)
				} else {
					e.visitForOfTarget(elem, value, true, iterable, visit, explicitWrites)
				}
			}
		}
	case ast.KindObjectLiteralExpression:
		if obj := target.AsObjectLiteralExpression(); obj != nil && obj.Properties != nil {
			for _, prop := range obj.Properties.Nodes {
				if prop.Kind == ast.KindSpreadAssignment {
					e.visitForOfTarget(prop.Expression(), value, true, iterable, visit, explicitWrites)
				} else {
					e.visitForOfTarget(prop, value, true, iterable, visit, explicitWrites)
				}
			}
		}
	default:
		visit(raw)
	}
}

// markForOfAncestorDefaults walks enclosing `=` / `BindingElement` default
// initializers of a `for...of` target leaf and marks them once per flag set.
func (e *StaticStringEvaluator) markForOfAncestorDefaults(site *ast.Node, flag staticReferenceFlags) {
	if site == nil {
		return
	}
	nested := false
	prev := site
	for cur := site.Parent; cur != nil && cur.Kind != ast.KindForOfStatement; cur = cur.Parent {
		switch cur.Kind {
		case ast.KindBinaryExpression:
			binary := cur.AsBinaryExpression()
			if binary != nil && binary.OperatorToken != nil && binary.OperatorToken.Kind == ast.KindEqualsToken && prev == binary.Left {
				defFlag := flag
				if nested {
					defFlag |= staticReferenceNestedMutation
				}
				if e.markedReferences[cur]&defFlag == defFlag {
					return
				}
				if e.markedReferences == nil {
					e.markedReferences = make(map[*ast.Node]staticReferenceFlags)
				}
				e.markedReferences[cur] |= defFlag
				e.markReference(binary.Right, defFlag)
			}
		case ast.KindBindingElement:
			if prev == cur.Name() {
				if init := cur.AsBindingElement().Initializer; init != nil {
					defFlag := flag
					if nested {
						defFlag |= staticReferenceNestedMutation
					}
					if e.markedReferences[cur]&defFlag == defFlag {
						return
					}
					if e.markedReferences == nil {
						e.markedReferences = make(map[*ast.Node]staticReferenceFlags)
					}
					e.markedReferences[cur] |= defFlag
					e.markReference(init, defFlag)
				}
				nested = true
			}
		case ast.KindArrayLiteralExpression, ast.KindObjectLiteralExpression, ast.KindPropertyAssignment,
			ast.KindArrayBindingPattern, ast.KindObjectBindingPattern:
			nested = true
		}
		prev = cur
	}
}

func statementContainer(node *ast.Node) *ast.Node {
	for node != nil && node.Parent != nil {
		if node.Parent.Kind == ast.KindBlock || node.Parent.Kind == ast.KindSourceFile {
			return node.Parent
		}
		node = node.Parent
	}
	return nil
}

// A straight-line reassignment replaces the old binding. Conditional writes
// remain possible origins, and transfers after the call cannot affect it.
func (e *StaticStringEvaluator) latestBindingTransfer(symbol *ast.Symbol) *ast.Node {
	if e.escapeFacts == nil || e.escapeFacts.call == nil {
		return nil
	}
	return e.latestBindingAt(symbol, e.escapeFacts.call)
}

func (e *StaticStringEvaluator) latestBindingAt(symbol *ast.Symbol, point *ast.Node) *ast.Node {
	root := executionRoot(point)
	container := statementContainer(point)
	var latest *ast.Node
	for _, transfer := range e.storedReferences[symbol] {
		node := transfer.site
		if transfer.binding && executionRoot(node) == root && transferAvailableAt(transfer, point) && node.Kind == ast.KindBinaryExpression &&
			node.AsBinaryExpression().OperatorToken.Kind == ast.KindEqualsToken && node.Parent.Kind == ast.KindExpressionStatement &&
			node.Parent.Parent == container && (latest == nil || latest.End() < node.End()) {
			latest = node
		}
	}
	return latest
}

func (e *StaticStringEvaluator) transferAvailable(transfer staticReferenceTransfer) bool {
	return transferAvailableAt(transfer, e.escapeFacts.call)
}

func transferAvailableAt(transfer staticReferenceTransfer, point *ast.Node) bool {
	if point == nil || executionRoot(point) != executionRoot(transfer.site) {
		return true
	}
	if isEscapeSite(point) {
		// Operands finish evaluating before a call or setter runs.
		// Do not include the invocation's own stores as earlier transfers.
		return transfer.site != point && evaluatedBy(transfer.site, point)
	}
	return !ast.IsNodeDescendantOf(transfer.site, point) && evaluatedBy(transfer.site, point)
}

// VisitBuiltinTransfers reports references stored by an Object or Reflect
// mutator. Callers that resolve indirect calls pass the effective arguments.
func VisitBuiltinTransfers(name string, args []*ast.Node, store func(target, value *ast.Node, copied bool)) {
	if len(args) < 2 || ast.IsSpreadElement(args[0]) {
		return
	}
	switch name {
	case "assign":
		for _, source := range args[1:] {
			if ast.IsSpreadElement(source) {
				source = source.Expression()
			}
			store(args[0], source, true)
		}
	case "setPrototypeOf":
		store(args[0], args[1], false)
	case "defineProperty":
		if len(args) >= 3 {
			store(args[0], args[2], true)
		}
	case "defineProperties":
		store(args[0], args[1], true)
	case "set":
		if len(args) >= 3 {
			store(args[0], args[2], false)
			if len(args) >= 4 {
				store(args[3], args[2], false)
			}
		}
	}
}
