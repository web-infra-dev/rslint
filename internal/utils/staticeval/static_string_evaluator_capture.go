package staticeval

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/utils"
)

type staticReferenceTransfer struct {
	value, site *ast.Node
	copied      bool
	binding     bool
}

type staticEscapeFacts struct {
	call        *ast.Node
	stores      map[*ast.Node][]*ast.Node
	collecting  bool
	explicit    map[*ast.Symbol]bool
	sites       map[*ast.Symbol]map[*ast.Node]struct{}
	visited     map[*ast.Symbol]staticReferenceFlags
	captures    map[*ast.Symbol]staticEvalResult
	capturing   map[*ast.Symbol]bool
	ownCaptures map[*ast.Symbol]*staticObjectValue
}

func newStaticEscapeFacts() *staticEscapeFacts {
	return &staticEscapeFacts{explicit: make(map[*ast.Symbol]bool), sites: make(map[*ast.Symbol]map[*ast.Node]struct{}), visited: make(map[*ast.Symbol]staticReferenceFlags), captures: make(map[*ast.Symbol]staticEvalResult), capturing: make(map[*ast.Symbol]bool)}
}

func executionRoot(node *ast.Node) *ast.Node {
	for node != nil {
		switch node.Kind {
		case ast.KindSourceFile, ast.KindFunctionDeclaration, ast.KindFunctionExpression, ast.KindArrowFunction, ast.KindMethodDeclaration, ast.KindConstructor, ast.KindGetAccessor, ast.KindSetAccessor:
			return node
		}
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
	value, ok = e.Eval(node)
	e.probing = false
	deferred = e.needsReferenceScan
	e.needsReferenceScan = false
	return value, ok, deferred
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
	for parent := node; parent != root; parent = parent.Parent {
		// A later call can precede the next iteration or instance.
		if ast.IsIterationStatement(parent, false) || ast.IsPropertyDeclaration(parent) && !ast.IsStatic(parent) {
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
	return nil, nil
}

func evaluatedBy(site, point *ast.Node) bool {
	before := site.End() <= point.End()
	left, right := site, point
	if !before {
		left, right = point, site
	}
	for part := left; part.Parent != nil && part.End() < right.End(); part = part.Parent {
		pattern, source := destructuringParts(part.Parent)
		if part == pattern && source != nil && ast.IsNodeDescendantOf(right, source) {
			return !before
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
	view := NewStaticStringEvaluatorWithReferenceResolver(e.typeChecker, e.sourceFile, e.referenceResolver)
	view.GlobalAccess = e.GlobalAccess
	view.resolveIdentifiers = e.resolveIdentifiers
	view.trackCallEscapes = true
	view.useReferenceFacts(e)
	view.capturePoint = initializer
	view.resolving[symbol] = true
	result := view.evalValue(initializer)
	literal := utils.SkipAssertionsAndParens(initializer)
	freshContainer := literal.Kind == ast.KindObjectLiteralExpression || literal.Kind == ast.KindArrayLiteralExpression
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

func (e *StaticStringEvaluator) recordBindingTransfer(target, value, site *ast.Node) {
	target = utils.SkipAssertionsAndParens(target)
	if target == nil {
		return
	}
	// A destructured binding can retain a reference from the source even
	// when its precise property or index is unknown.
	if ast.IsAssignmentPattern(target) {
		for _, element := range ast.GetElementsOfBindingOrAssignmentPattern(target) {
			binding := ast.GetTargetOfBindingOrAssignmentElement(element)
			e.recordBindingTransfer(binding, value, site)
			if ast.IsShorthandPropertyAssignment(element) {
				if fallback := element.AsShorthandPropertyAssignment().ObjectAssignmentInitializer; fallback != nil {
					e.recordBindingTransfer(binding, fallback, site)
				}
			}
		}
		return
	}
	if ast.IsAccessExpression(target) {
		e.recordStoredReferences(utils.AccessExpressionObject(target), value, site, false)
		return
	}
	if !ast.IsIdentifier(target) {
		return
	}
	symbol := e.referenceSymbol(target)
	if symbol == nil {
		return
	}
	if e.storedReferences == nil {
		e.storedReferences = make(map[*ast.Symbol][]staticReferenceTransfer)
	}
	e.storedReferences[symbol] = append(e.storedReferences[symbol], staticReferenceTransfer{value: value, site: site, binding: true})
}

// ArrayStoredValues returns the arguments that can become array elements.
// A spread can shift all later arguments into different positions.
func ArrayStoredValues(name string, args []*ast.Node) []*ast.Node {
	switch name {
	case "push", "unshift":
		return args
	case "splice":
		for range 2 {
			if len(args) == 0 || ast.IsSpreadElement(args[0]) {
				break
			}
			args = args[1:]
		}
		return args
	case "fill":
		if len(args) > 0 && !ast.IsSpreadElement(args[0]) {
			return args[:1]
		}
		return args
	}
	return nil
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
	var latest *ast.Node
	for _, transfer := range e.storedReferences[symbol] {
		node := transfer.site
		if transfer.binding && transferAvailableAt(transfer, point) && node.Kind == ast.KindBinaryExpression &&
			node.AsBinaryExpression().OperatorToken.Kind == ast.KindEqualsToken && node.Parent.Kind == ast.KindExpressionStatement &&
			node.Parent.Parent == statementContainer(point) && (latest == nil || latest.End() < node.End()) {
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
	switch point.Kind {
	case ast.KindCallExpression, ast.KindNewExpression, ast.KindTaggedTemplateExpression:
		// Callee and argument evaluation finish before the invocation itself.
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
