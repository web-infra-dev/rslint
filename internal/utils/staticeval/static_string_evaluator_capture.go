package staticeval

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/utils"
)

type staticReferenceTransfer struct {
	value, site, target *ast.Node
	copied              bool
	binding             bool
	nested              bool
}

type staticVisitedKey struct {
	symbol *ast.Symbol
	point  *ast.Node
}

type staticEscapeFacts struct {
	call       *ast.Node
	collecting bool
	explicit   map[*ast.Symbol]bool
	// A false entry only exposes elements through a spread. The elements
	// may change, but the call does not receive the array itself.
	sites       map[*ast.Symbol]map[*ast.Node]bool
	visited     map[staticVisitedKey]staticReferenceFlags
	captures    map[*ast.Symbol]staticEvalResult
	capturing   map[*ast.Symbol]bool
	ownCaptures map[*ast.Symbol]*staticObjectValue
}

func newStaticEscapeFacts() *staticEscapeFacts {
	return &staticEscapeFacts{explicit: make(map[*ast.Symbol]bool), sites: make(map[*ast.Symbol]map[*ast.Node]bool), visited: make(map[staticVisitedKey]staticReferenceFlags), captures: make(map[*ast.Symbol]staticEvalResult), capturing: make(map[*ast.Symbol]bool)}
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

func forOfExpressionForDeclaration(decl *ast.Node) *ast.Node {
	if decl == nil || decl.Kind != ast.KindVariableDeclaration || decl.AsVariableDeclaration().Initializer != nil {
		return nil
	}
	declList := decl.Parent
	if declList == nil || declList.Kind != ast.KindVariableDeclarationList || declList.Parent == nil ||
		declList.Parent.Kind != ast.KindForOfStatement {
		return nil
	}
	forOf := declList.Parent.AsForInOrOfStatement()
	if forOf == nil || forOf.Initializer != declList {
		return nil
	}
	return forOf.Expression
}

func enclosingBindingRoot(binding *ast.Node) *ast.Node {
	for node := binding; node != nil; node = node.Parent {
		if node.Kind == ast.KindVariableDeclaration || node.Kind == ast.KindParameter {
			return node
		}
	}
	return nil
}

func evaluatedBy(site, point *ast.Node) bool {
	if site == point || ast.IsNodeDescendantOf(point, site) {
		return false
	}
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
	e.regExpPrototypeMutated = source.regExpPrototypeMutated
	e.objectConstructorMutated = source.objectConstructorMutated
	e.globalObjectMutated = source.globalObjectMutated
	e.referenceFlagsComputed = true
}

func (e *StaticStringEvaluator) recordBindingTransfer(target, value, site *ast.Node, nested, copied bool) {
	unwrapped := utils.SkipAssertionsAndParens(target)
	e.recordSymbolBindingTransfer(e.referenceSymbol(unwrapped), unwrapped, value, site, nested, copied)
}

func (e *StaticStringEvaluator) recordSymbolBindingTransfer(symbol *ast.Symbol, target, value, site *ast.Node, nested, copied bool) {
	if symbol == nil {
		return
	}
	if e.storedReferences == nil {
		e.storedReferences = make(map[*ast.Symbol][]staticReferenceTransfer)
	}
	e.storedReferences[symbol] = append(e.storedReferences[symbol], staticReferenceTransfer{value: value, site: site, target: target, binding: true, nested: nested, copied: copied})
}

func (e *StaticStringEvaluator) recordDestructuringTargets(target, source, site *ast.Node, nested, copied bool, store func(target, value, site *ast.Node, copied bool)) {
	target = utils.SkipAssertionsAndParens(target)
	if target == nil {
		return
	}
	switch target.Kind {
	case ast.KindIdentifier:
		e.recordBindingTransfer(target, source, site, nested, copied)
	case ast.KindPropertyAccessExpression, ast.KindElementAccessExpression:
		store(utils.AccessExpressionObject(target), source, site, copied)
	case ast.KindBinaryExpression:
		binary := target.AsBinaryExpression()
		if binary != nil && binary.OperatorToken.Kind == ast.KindEqualsToken {
			e.recordDestructuringTargets(binary.Left, source, site, nested, copied, store)
		}
	case ast.KindShorthandPropertyAssignment:
		shorthand := target.AsShorthandPropertyAssignment()
		if shorthand != nil && shorthand.Name() != nil {
			e.recordBindingTransfer(shorthand.Name(), source, site, true, copied)
			if shorthand.ObjectAssignmentInitializer != nil {
				e.recordBindingTransfer(shorthand.Name(), shorthand.ObjectAssignmentInitializer, shorthand.ObjectAssignmentInitializer, false, false)
			}
		}
	case ast.KindPropertyAssignment:
		if pa := target.AsPropertyAssignment(); pa != nil {
			e.recordDestructuringTargets(pa.Initializer, source, site, true, copied, store)
		}
	case ast.KindArrayLiteralExpression:
		for _, elem := range target.AsArrayLiteralExpression().Elements.Nodes {
			if elem.Kind == ast.KindSpreadElement {
				e.recordDestructuringTargets(elem.Expression(), source, site, true, true, store)
			} else {
				e.recordDestructuringTargets(elem, source, site, true, copied, store)
			}
		}
	case ast.KindObjectLiteralExpression:
		for _, prop := range target.AsObjectLiteralExpression().Properties.Nodes {
			if prop.Kind == ast.KindSpreadAssignment {
				e.recordDestructuringTargets(prop.Expression(), source, site, true, true, store)
			} else {
				e.recordDestructuringTargets(prop, source, site, true, copied, store)
			}
		}
	}
}

// A straight-line reassignment replaces the old binding at later reads.
// Resolve at point (where the alias is actually read), not the outer call site.
func (e *StaticStringEvaluator) latestBindingTransfer(symbol *ast.Symbol, point *ast.Node) *ast.Node {
	if e.escapeFacts == nil || e.escapeFacts.call == nil {
		return nil
	}
	return e.latestBindingAt(symbol, point)
}

func (e *StaticStringEvaluator) latestBindingAt(symbol *ast.Symbol, point *ast.Node) *ast.Node {
	if point == nil {
		return nil
	}
	root := executionRoot(point)
	var latest *ast.Node
	for _, transfer := range e.storedReferences[symbol] {
		node := transfer.site
		// Only a straight-line overwrite in an enclosing block that definitely
		// runs before point kills earlier bindings. Transfers inside `with` or
		// reachable only from a previous loop iteration remain possible origins.
		if !transfer.binding || node == nil || node.Flags&ast.NodeFlagsInWithStatement != 0 ||
			executionRoot(node) != root || node == point ||
			ast.IsNodeDescendantOf(node, point) || ast.IsNodeDescendantOf(point, node) ||
			!evaluatedBy(node, point) {
			continue
		}
		if node.Kind != ast.KindBinaryExpression || node.AsBinaryExpression().OperatorToken.Kind != ast.KindEqualsToken ||
			node.Parent == nil || node.Parent.Kind != ast.KindExpressionStatement || node.Parent.Parent == nil {
			continue
		}
		block := node.Parent.Parent
		if (block.Kind == ast.KindBlock || block.Kind == ast.KindSourceFile) && ast.IsNodeDescendantOf(point, block) &&
			(latest == nil || latest.End() < node.End()) {
			latest = node
		}
	}
	return latest
}

func killedByBinding(transfer staticReferenceTransfer, latest, readPoint *ast.Node) bool {
	if latest == nil {
		return false
	}
	root := executionRoot(latest)
	if executionRoot(transfer.site) != root {
		return false
	}
	if transfer.site.End() <= latest.Pos() {
		return true
	}
	// A transfer after readPoint in the same execution root can only reach
	// readPoint via a loop back-edge that does not re-execute `latest`.
	if readPoint != nil && executionRoot(readPoint) == root && !evaluatedBy(transfer.site, readPoint) {
		if transfer.target != nil && ast.IsDestructuringAssignment(transfer.site) && ast.IsNodeDescendantOf(readPoint, transfer.site) {
			return false
		}
		return !sharesIterationWithout(transfer.site, readPoint, root, latest)
	}
	return false
}

// A straight-line overwrite `latest` before `readPoint` kills a declaration
// initializer unless that declaration can execute between `latest` and
// `readPoint` without `latest` running again (e.g. a hoisted `var` or
// `for (var ... of ...)` header after `latest` in the same execution root).
func declarationSkippedByBinding(declSite, latest, readPoint *ast.Node) bool {
	if latest == nil {
		return false
	}
	if declSite == nil || readPoint == nil {
		return true
	}
	root := executionRoot(readPoint)
	if executionRoot(declSite) != root {
		// An enclosing scope's declaration cannot run between `latest` and
		// `readPoint` in a synchronous function; only async/generator functions
		// can suspend while the enclosing scope advances to a hoisted `var`.
		return root == nil || !ast.IsFunctionLike(root) ||
			ast.GetFunctionFlags(root)&(ast.FunctionFlagsAsync|ast.FunctionFlagsGenerator) == 0
	}
	if declSite.End() <= latest.Pos() {
		return true
	}
	return !evaluatedBy(declSite, readPoint) && !sharesIterationWithout(declSite, readPoint, root, latest)
}

func (e *StaticStringEvaluator) transferAvailable(transfer staticReferenceTransfer) bool {
	return transferAvailableAt(transfer, e.escapeFacts.call)
}

func bindingReadPoint(node, site *ast.Node) *ast.Node {
	if site != nil && isEscapeSite(site) && ast.IsNodeDescendantOf(node, site) {
		return site
	}
	return node
}

func sharesIteration(site, point, root *ast.Node) bool {
	return sharesIterationWithout(site, point, root, nil)
}

// sharesIterationWithout reports whether site and point share an enclosing
// iteration statement within root that does not also contain barrier.
func sharesIterationWithout(site, point, root, barrier *ast.Node) bool {
	for parent := site.Parent; parent != nil && parent != root; parent = parent.Parent {
		if !ast.IsIterationStatement(parent, false) || !ast.IsNodeDescendantOf(point, parent) {
			continue
		}
		if barrier != nil && ast.IsNodeDescendantOf(barrier, parent) {
			continue
		}
		if (parent.Kind == ast.KindForOfStatement || parent.Kind == ast.KindForInStatement) &&
			ast.IsNodeDescendantOf(site, parent.AsForInOrOfStatement().Expression) {
			continue
		}
		if parent.Kind == ast.KindForStatement && parent.AsForStatement().Initializer != nil &&
			ast.IsNodeDescendantOf(site, parent.AsForStatement().Initializer) {
			continue
		}
		return true
	}
	return false
}

func transferAvailableAt(transfer staticReferenceTransfer, point *ast.Node) bool {
	if point == nil {
		return true
	}
	root := executionRoot(point)
	if root != executionRoot(transfer.site) {
		return true
	}
	// A destructuring target assigned earlier in the same LHS pattern is visible
	// to later defaults and computed keys within that pattern.
	if transfer.target != nil && transfer.site != nil && ast.IsDestructuringAssignment(transfer.site) && ast.IsNodeDescendantOf(point, transfer.site) {
		pattern, _ := destructuringParts(transfer.site)
		if pattern != nil && ast.IsNodeDescendantOf(point, pattern) && evaluatedBy(transfer.target, point) {
			return true
		}
	}
	if isEscapeSite(point) {
		// Operands finish evaluating before a call or setter runs.
		// Do not include the invocation's own stores as earlier transfers.
		return transfer.site != point && (evaluatedBy(transfer.site, point) || sharesIteration(transfer.site, point, root))
	}
	return !ast.IsNodeDescendantOf(transfer.site, point) && (evaluatedBy(transfer.site, point) || sharesIteration(transfer.site, point, root))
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
