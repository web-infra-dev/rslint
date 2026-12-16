package referencetracker

import (
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval/rulectx"
)

type writeTracker struct {
	replaced  bool
	seen      map[writeBinding]bool
	callees   map[*ast.Node][]*functionUse
	functions map[*Trace]*functionUse
	mutations mutationIndex
}

// Only a call with known argument positions can justify an edit. Bind
// captures its arguments, so its result must also be used in a known way.
type callUse uint8

const (
	resolvedCall callUse = iota + 1
	boundCall
	unknownCall
)

type mutationIndex struct {
	targets map[*ast.Node][]mutation
	calls   map[*ast.Node]callUse
	lists   map[*ast.Node]bool
	stores  map[*ast.Node][]*ast.Node
}

func (index *mutationIndex) record(call *ast.Node, use callUse) {
	index.calls[call] = max(index.calls[call], use)
}

// NewForWrites resolves computed keys along the entire path to a write.
// Diagnostic walks retain eslint-utils' scope-free property lookup.
func NewForWrites(ctx rule.RuleContext) *Tracker {
	tracker := New(ctx)
	tracker.propertyEvaluator = rulectx.ForWithCallEscapes(ctx)
	tracker.writes = &writeTracker{seen: make(map[writeBinding]bool)}
	return tracker
}

func isMemberWrite(member *ast.Node) bool {
	outer := utils.OutermostTransparentExpression(member)
	return utils.IsWriteReference(outer) || outer.Parent != nil && outer.Parent.Kind == ast.KindDeleteExpression
}

// These expressions can hand the object to a consumer outside the local
// binding walk. Ordinary string interpolation only passes a string.
func escapesReceiver(parent *ast.Node) bool {
	switch parent.Kind {
	case ast.KindTemplateSpan:
		return parent.Parent.Parent.Kind == ast.KindTaggedTemplateExpression
	case ast.KindReturnStatement, ast.KindArrowFunction, ast.KindThrowStatement,
		ast.KindYieldExpression, ast.KindAwaitExpression, ast.KindPropertyDeclaration,
		ast.KindExportAssignment, ast.KindJsxExpression:
		return true
	}
	return false
}

func (value *Trace) writeProperty(name string, known bool) {
	if !known {
		// An unknown key can overwrite any member of this receiver.
		value.Write()
	} else if child := value.Properties[name]; child != nil && child.Write != nil {
		child.Write()
	}
}

// The effective arguments include spreads and any bound prefix.
type invocation struct {
	call      *ast.Node
	args      []*ast.Node
	uncertain bool
	expanded  map[*ast.Node]bool
}

type mutation struct {
	uncertain bool
	method    string
	args      []*ast.Node
	result    *ast.Node // Object methods return their target, Reflect methods do not.
}

func (tracker *Tracker) arguments(call *ast.Node) invocation {
	inv := invocation{call: call, args: call.Arguments()}
	if slices.ContainsFunc(inv.args, ast.IsSpreadElement) {
		inv.args = nil
		tracker.appendArguments(&inv, call.Arguments())
	}
	return inv
}

func (tracker *Tracker) appendArguments(inv *invocation, args []*ast.Node) {
	for _, arg := range args {
		if ast.IsSpreadElement(arg) {
			array, unchanged := tracker.propertyNames().ResolveContainerInitializer(arg.Expression())
			tracker.appendArray(inv, arg.Expression(), array, unchanged)
		} else {
			inv.args = append(inv.args, arg)
		}
	}
}

func (tracker *Tracker) appendArray(inv *invocation, list, array *ast.Node, unchanged bool) {
	if !unchanged || !ast.IsArrayLiteralExpression(array) {
		inv.uncertain = true
		inv.args = append(inv.args, list)
		return
	}
	// Repeated spreads can represent exponentially many positions. Their
	// elements are already among the possible targets of this invocation.
	if inv.expanded[array] {
		inv.uncertain = true
		return
	}
	if inv.expanded == nil {
		inv.expanded = make(map[*ast.Node]bool)
	}
	inv.expanded[array] = true
	tracker.writes.mutations.lists[list] = true
	tracker.appendArguments(inv, array.AsArrayLiteralExpression().Elements.Nodes)
}

func (inv invocation) argument(index int) *ast.Node {
	if index >= len(inv.args) {
		return nil
	}
	return inv.args[index]
}

func (tracker *Tracker) unpack(call, list *ast.Node) invocation {
	actual := invocation{call: call}
	if list != nil {
		array, unchanged := tracker.propertyNames().ResolveArgumentList(list, call)
		tracker.appendArray(&actual, list, array, unchanged)
	}
	return actual
}

// The same call can unpack different lists through apply and construct.
type indirectCall struct {
	callee, call, list *ast.Node
}

// Collect function values before dispatching indirect calls. An adapter can
// itself invoke another adapter, regardless of alias declaration order.
func mutationTargets(ctx rule.RuleContext) mutationIndex {
	tracker := NewForWrites(ctx)
	// A possible alias is enough to invalidate an edit. A call is trusted
	// only if its callee satisfies the replacement walk's stability checks.
	tracker.stableOnly = true
	tracker.callLimit = 1
	writes := tracker.writes
	writes.mutations = mutationIndex{
		targets: make(map[*ast.Node][]mutation),
		calls:   make(map[*ast.Node]callUse),
		lists:   make(map[*ast.Node]bool),
		stores:  make(map[*ast.Node][]*ast.Node),
	}
	var pending []indirectCall
	queued := make(map[indirectCall]bool)
	writes.callees = make(map[*ast.Node][]*functionUse)
	writes.functions = make(map[*Trace]*functionUse)
	adapter := func(index int) *Trace {
		return tracker.callable("Reflect", func(inv invocation) {
			if inv.uncertain {
				writes.mutations.record(inv.call, unknownCall)
			} else if len(inv.args) != 0 {
				next := indirectCall{callee: inv.args[0], call: inv.call, list: inv.argument(index)}
				if !queued[next] {
					queued[next] = true
					pending = append(pending, next)
				}
			}
		})
	}
	object := tracker.mutatorTrace("Object", true)
	for _, name := range []string{"assign", "defineProperties", "defineProperty", "setPrototypeOf", "freeze", "seal", "preventExtensions"} {
		object.Properties[name] = tracker.mutatorTrace(name, true)
	}
	reflect := &Trace{Properties: map[string]*Trace{
		"apply": adapter(2), "construct": adapter(1),
	}}
	for _, name := range []string{"deleteProperty", "set", "defineProperty", "setPrototypeOf"} {
		reflect.Properties[name] = tracker.mutatorTrace(name, false)
	}
	tracker.TrackGlobals(map[string]*Trace{"Object": object, "Reflect": reflect})
	if writes.replaced {
		// The implementation of a tracked helper can no longer be assumed.
		return mutationIndex{targets: make(map[*ast.Node][]mutation)}
	}
	for len(pending) != 0 {
		next := pending[0]
		pending = pending[1:]
		if len(writes.callees[next.callee]) == 0 {
			writes.mutations.record(next.call, unknownCall)
			continue
		}
		actual := tracker.unpack(next.call, next.list)
		for _, fn := range writes.callees[next.callee] {
			fn.invoke(actual)
		}
	}
	return writes.mutations
}

func (tracker *Tracker) mutatorTrace(method string, returnsTarget bool) *Trace {
	return tracker.callable(method, func(inv invocation) {
		m := mutation{method: method, args: inv.args}
		if returnsTarget {
			m.result = inv.call
		}
		index := &tracker.writes.mutations
		if inv.uncertain {
			index.record(inv.call, unknownCall)
			for _, arg := range inv.args {
				index.targets[arg] = append(index.targets[arg], mutation{uncertain: true})
			}
			return
		}
		index.record(inv.call, resolvedCall)
		if len(inv.args) != 0 {
			index.targets[inv.args[0]] = append(index.targets[inv.args[0]], m)
			if method == "set" && len(inv.args) >= 4 {
				index.targets[inv.args[3]] = append(index.targets[inv.args[3]], m)
			}
			staticeval.VisitBuiltinTransfers(method, inv.args, func(dest, value *ast.Node, copied bool) {
				if !copied {
					index.stores[value] = append(index.stores[value], dest)
				}
			})
		}
	})
}

type functionUse struct {
	method string
	record func(invocation)
	prefix invocation
}

func (tracker *Tracker) callable(method string, record func(invocation)) *Trace {
	return tracker.functionTrace(functionUse{method: method, record: record})
}

// Rebinding an Object.assign with a fixed target can only append sources.
// Check those writes once without enumerating histories of partial calls.
func (tracker *Tracker) trackBoundSources(ref *ast.Node, value *Trace) bool {
	if tracker.writes == nil {
		return false
	}
	use := tracker.writes.functions[value]
	if use == nil || use.method != "assign" || use.prefix.uncertain || len(use.prefix.args) == 0 {
		return false
	}
	left := utils.OutermostTransparentExpression(ref)
	if !ast.IsBinaryExpression(left.Parent) {
		return false
	}
	assignment := left.Parent.AsBinaryExpression()
	if assignment.Left != left || assignment.OperatorToken.Kind != ast.KindEqualsToken {
		return false
	}
	call := utils.SkipAssertionsAndParens(assignment.Right)
	if !ast.IsCallExpression(call) || !utils.IsSpecificMemberAccess(call.Expression(), ref.Text(), "bind") {
		return false
	}
	inv := tracker.arguments(call).withoutThisArg()
	inv.call = nil // bind captures the new sources without returning the target.
	use.invoke(inv)
	return true
}

func (use *functionUse) combine(inv invocation) invocation {
	if len(use.prefix.args) != 0 {
		inv.args = slices.Concat(use.prefix.args, inv.args)
	}
	inv.uncertain = inv.uncertain || use.prefix.uncertain
	return inv
}

func (use *functionUse) invoke(inv invocation) {
	use.record(use.combine(inv))
}

func (tracker *Tracker) functionTrace(use functionUse) *Trace {
	trace := &Trace{}
	tracker.writes.functions[trace] = &use
	trace.Call = func(call *ast.Node) { use.invoke(tracker.arguments(call)) }
	if use.method == "Object" {
		trace.Construct = trace.Call
	}
	trace.Properties = map[string]*Trace{
		"call": {Call: func(call *ast.Node) {
			use.invoke(tracker.arguments(call).withoutThisArg())
		}},
		"apply": {Call: func(call *ast.Node) {
			inv := tracker.arguments(call)
			if !inv.uncertain {
				inv = tracker.unpack(call, inv.argument(1))
			}
			use.invoke(inv)
		}},
		"bind": {Call: func(call *ast.Node) {
			tracker.writes.mutations.record(call, boundCall)
			inv := tracker.arguments(call).withoutThisArg()
			bound := trace
			if len(inv.args) != 0 || inv.uncertain {
				next := use
				next.prefix = use.combine(inv)
				bound = tracker.functionTrace(next)
			}
			tracker.TrackExpression(call, bound)
		}},
	}
	return trace
}

func (inv invocation) withoutThisArg() invocation {
	if !inv.uncertain && len(inv.args) != 0 {
		inv.args = inv.args[1:]
	}
	return inv
}

func (tracker *Tracker) mutationIndex() *mutationIndex {
	if tracker.writes.mutations.targets == nil {
		tracker.writes.mutations = mutationTargets(tracker.ctx)
	}
	return &tracker.writes.mutations
}

func (tracker *Tracker) trackArgument(node *ast.Node, value *Trace) {
	if value.Write == nil {
		return
	}
	index := tracker.mutationIndex()
	for _, m := range index.targets[node] {
		if m.uncertain {
			value.Write()
			return
		}
		if len(m.args) >= 2 {
			value.writeArguments(m.method, m.args, tracker.propertyNames())
		}
		if m.result != nil {
			tracker.TrackExpression(m.result, value)
		}
	}
	tracker.checkUse(node, value, receiverUse)
}

type valueUse uint8

const (
	receiverUse valueUse = iota
	containerUse
	boundUse
)

type writeBinding struct {
	key   variableKey
	value *Trace
	kind  valueUse
}

// Follow each binding once per use. A local may hold both the object itself
// and a container or function that carries a reference to it.
func (tracker *Tracker) followBinding(key variableKey, identifier *ast.Node, value *Trace, kind valueUse) {
	binding := writeBinding{key, value, kind}
	if tracker.writes.seen[binding] {
		return
	}
	tracker.writes.seen[binding] = true
	for _, ref := range tracker.references(key, identifier, value) {
		if kind == receiverUse {
			tracker.TrackExpression(ref, value)
		} else {
			tracker.checkUse(ref, value, kind)
		}
	}
}

// An unchanged binding does not protect an object's properties. When a
// reference enters a container or bound function, check every use of that
// value. An unaccounted use can expose the object to arbitrary writes.
func (tracker *Tracker) checkUse(node *ast.Node, value *Trace, kind valueUse) {
	index := tracker.mutationIndex()
	node = utils.OutermostTransparentExpression(node)
	parent := node.Parent
	if parent == nil || ast.IsExpressionStatement(parent) {
		return
	}
	for _, dest := range index.stores[node] {
		tracker.trackStore(dest, value)
	}
	switch parent.Kind {
	case ast.KindVariableDeclaration:
		name := parent.Name()
		if ast.IsIdentifier(name) {
			if symbol := utils.BindingNameSymbol(name); symbol != nil {
				tracker.followBinding(variableKey{symbol: symbol}, name, value, kind)
				return
			}
		}
	case ast.KindBinaryExpression:
		binary := parent.AsBinaryExpression()
		if binary.OperatorToken.Kind == ast.KindEqualsToken && ast.IsIdentifier(binary.Left) {
			key := tracker.resolveVariableKey(binary.Left, bindingResolutionMeaning)
			if key.symbol != nil {
				tracker.followBinding(key, binary.Left, value, kind)
				tracker.checkUse(parent, value, kind)
				return
			}
		}
	case ast.KindPropertyAssignment, ast.KindShorthandPropertyAssignment:
		if kind == receiverUse {
			tracker.checkUse(parent.Parent, value, containerUse)
			return
		}
	case ast.KindArrayLiteralExpression:
		if kind != containerUse || index.lists[node] {
			tracker.checkUse(parent, value, containerUse)
			return
		}
	case ast.KindSpreadElement:
		if index.lists[node] {
			tracker.checkUse(parent, value, receiverUse)
			return
		}
		if call := parent.Parent; ast.IsCallExpression(call) {
			if dest := tracker.arrayDestination(call); dest != nil {
				tracker.trackStore(dest, value)
				return
			}
		}
	case ast.KindPropertyAccessExpression, ast.KindElementAccessExpression:
		member := utils.OutermostTransparentExpression(parent)
		if call := member.Parent; ast.IsCallExpression(call) && call.Expression() == member {
			if kind == containerUse && tracker.arrayDestination(call) != nil {
				return
			}
			if kind == boundUse {
				tracker.checkUse(member, value, kind)
				return
			}
		}
	case ast.KindCallExpression, ast.KindNewExpression:
		switch index.calls[parent] {
		case resolvedCall:
			if kind == receiverUse || index.lists[node] {
				return
			}
			// A list used as an ordinary source can expose its contents.
			// Target-returning operations preserve the container identity.
			if targets := index.targets[node]; len(targets) != 0 {
				for _, target := range targets {
					if target.result != nil {
						tracker.checkUse(target.result, value, kind)
					}
				}
				return
			}
			if kind == boundUse {
				return
			}
		case boundCall:
			if kind != containerUse || index.lists[node] {
				tracker.checkUse(parent, value, boundUse)
				return
			}
		default:
			if dest := tracker.arrayDestination(parent); dest != nil {
				tracker.trackStore(dest, value)
				return
			}
		}
	}
	value.Write()
}

func (tracker *Tracker) arrayDestination(call *ast.Node) *ast.Node {
	callee := utils.SkipAssertionsAndParens(call.Expression())
	if !ast.IsAccessExpression(callee) {
		return nil
	}
	name, _ := tracker.propertyNames().EvalAccessExpressionName(callee)
	switch name {
	case "push", "unshift":
		if tracker.propertyNames().HasModifiedArrayPrototype() {
			return nil
		}
		dest := utils.AccessExpressionObject(callee)
		if init, _ := tracker.propertyNames().ResolveContainerInitializer(dest); init != nil && ast.IsArrayLiteralExpression(init) {
			return dest
		}
	}
	return nil
}

func (tracker *Tracker) trackStore(container *ast.Node, value *Trace) {
	init, _ := tracker.propertyNames().ResolveContainerInitializer(container)
	if init == nil || !ast.IsArrayLiteralExpression(init) && !ast.IsObjectLiteralExpression(init) {
		value.Write()
		return
	}
	tracker.checkUse(init, value, containerUse)
}

func (value *Trace) writeArguments(method string, args []*ast.Node, evaluator *staticeval.StaticStringEvaluator) {
	switch method {
	case "Object", "freeze", "seal", "preventExtensions":
		return
	case "assign", "defineProperties":
		if method == "defineProperties" {
			args = args[:2]
		}
		for _, source := range args[1:] {
			source = utils.SkipAssertionsAndParens(source)
			if !ast.IsObjectLiteralExpression(source) {
				value.Write()
				return
			}
			for _, property := range source.AsObjectLiteralExpression().Properties.Nodes {
				value.writeProperty(evaluator.EvalPropertyName(property.Name()))
			}
		}
	case "setPrototypeOf":
		value.Write()
	default:
		value.writeProperty(evaluator.EvalToString(args[1]))
	}
}
