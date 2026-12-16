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
	seen      map[aliasTrace]bool
	callees   map[*ast.Node][]*functionUse
	opaque    []possibleArgument
	functions map[*Trace]*functionUse
	mutations mutationIndex
}

type mutationIndex struct {
	targets map[*ast.Node][]mutation
	unknown map[*ast.Node]argumentRole
}

// NewForWrites resolves computed keys along the entire path to a write.
// Diagnostic walks retain eslint-utils' scope-free property lookup.
func NewForWrites(ctx rule.RuleContext) *Tracker {
	tracker := New(ctx)
	tracker.propertyEvaluator = rulectx.ForWithCallEscapes(ctx)
	tracker.writes = &writeTracker{seen: make(map[aliasTrace]bool)}
	return tracker
}

func isMemberWrite(member *ast.Node) bool {
	outer := utils.OutermostTransparentExpression(member)
	return utils.IsWriteReference(outer) || outer.Parent != nil && outer.Parent.Kind == ast.KindDeleteExpression
}

func (value *Trace) writeProperty(name string, known bool) {
	if !known {
		// An unknown key can overwrite any member of this receiver.
		value.Write()
	} else if child := value.Properties[name]; child != nil && child.Write != nil {
		child.Write()
	}
}

// Each invocation has one effective argument list regardless of which
// syntax supplied it. For an uncertain list, the nodes are possible targets
// only. Neither their positions nor the set of written keys is reliable.
type invocation struct {
	call      *ast.Node
	receiver  *ast.Node
	args      []*ast.Node
	uncertain bool
	expanded  map[*ast.Node]bool
}

type mutation struct {
	method string
	args   []*ast.Node
	result *ast.Node // Object methods return their target, Reflect methods do not.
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
	tracker.appendArguments(inv, array.AsArrayLiteralExpression().Elements.Nodes)
}

func (inv invocation) argument(index int) *ast.Node {
	if index >= len(inv.args) {
		return nil
	}
	return inv.args[index]
}

func (tracker *Tracker) unpack(call, receiver, list *ast.Node) invocation {
	actual := invocation{call: call, receiver: receiver}
	if list != nil {
		array, unchanged := tracker.propertyNames().ResolveArgumentList(list, call)
		tracker.appendArray(&actual, list, array, unchanged)
	}
	return actual
}

// The same call can unpack different lists through apply and construct.
type indirectCall struct {
	callee, call, receiver, list *ast.Node
}

// Collect function values before dispatching indirect calls. An adapter can
// itself invoke another adapter, regardless of alias declaration order.
func mutationTargets(ctx rule.RuleContext) mutationIndex {
	tracker := NewForWrites(ctx)
	tracker.callLimit = 1
	writes := tracker.writes
	writes.mutations.targets = make(map[*ast.Node][]mutation)
	var pending []indirectCall
	queued := make(map[indirectCall]bool)
	writes.callees = make(map[*ast.Node][]*functionUse)
	writes.functions = make(map[*Trace]*functionUse)
	adapter := func(index int) *Trace {
		return tracker.callable("Reflect", func(inv invocation) {
			if inv.uncertain {
				writes.addPossible(inv.args, possibleCallee)
			} else if len(inv.args) != 0 {
				next := indirectCall{callee: inv.args[0], call: inv.call, list: inv.argument(index)}
				if index == 2 {
					next.receiver = inv.argument(1)
				}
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
	stores := make(map[*ast.Node][]*ast.Node)
	tracker.TrackGlobals(map[string]*Trace{
		"Object": object, "Reflect": reflect,
		"Array": tracker.arrayStores(stores),
	})
	for len(pending) != 0 {
		next := pending[0]
		pending = pending[1:]
		actual := tracker.unpack(next.call, next.receiver, next.list)
		for _, fn := range writes.callees[next.callee] {
			fn.invoke(actual)
		}
	}
	if len(writes.opaque) != 0 {
		writes.resolvePossibleArguments(tracker.propertyNames(), stores)
	}
	return writes.mutations
}

// Borrowed array methods store values in their explicit receiver. When a
// spread or merged binding hides the receiver, any opaque list can receive
// those values. A plain unbound call has no destination.
func (tracker *Tracker) arrayStores(stores map[*ast.Node][]*ast.Node) *Trace {
	prototype := &Trace{Properties: make(map[string]*Trace)}
	for _, name := range []string{"push", "unshift", "splice", "fill"} {
		prototype.Properties[name] = tracker.callable("Array", func(inv invocation) {
			values := inv.args
			if !inv.uncertain {
				if inv.receiver == nil {
					return
				}
				values = staticeval.ArrayStoredValues(name, values)
			}
			stores[inv.receiver] = append(stores[inv.receiver], values...)
		})
	}
	return &Trace{Properties: map[string]*Trace{"prototype": prototype}}
}

// A list passed to an adapter can contain a function as well as a target.
// An ordinary mutator only needs to know possible targets.
type argumentRole uint8

const (
	possibleTarget argumentRole = iota + 1
	possibleCallee
)

type possibleArgument struct {
	node *ast.Node
	role argumentRole
}

func (writes *writeTracker) addPossible(args []*ast.Node, role argumentRole) {
	for _, arg := range args {
		if ast.IsSpreadElement(arg) {
			arg = arg.Expression()
		}
		writes.opaque = append(writes.opaque, possibleArgument{arg, role})
	}
}

// Resolve the inputs of opaque lists after dispatching positional calls.
// A function found in such a list can itself store values in another list.
func (writes *writeTracker) resolvePossibleArguments(e *staticeval.StaticStringEvaluator, stores map[*ast.Node][]*ast.Node) {
	e.VisitContainerStores(func(dest *ast.Node, values []*ast.Node) {
		stores[dest] = append(stores[dest], values...)
	})
	returns := make(map[*ast.Node][]*ast.Node)
	for target, mutations := range writes.mutations.targets {
		for _, m := range mutations {
			if m.args[0] != target {
				continue
			}
			if m.result != nil {
				// The result and target share stores in both directions.
				result := utils.OutermostTransparentExpression(m.result)
				returns[result] = append(returns[result], target)
				stores[target] = append(stores[target], result)
			}
			staticeval.VisitBuiltinTransfers(m.method, m.args, func(dest, source *ast.Node, _ bool) {
				stores[dest] = append(stores[dest], source)
			})
		}
	}
	sources := make(map[*ast.Node][]*ast.Node)
	seen := make(map[*ast.Node]argumentRole)
	writes.mutations.unknown = seen
	// Only an adapter can use a stored value as a callee.
	listRole := possibleTarget
	for _, arg := range writes.opaque {
		listRole = max(listRole, arg.role)
	}
	for {
		// Newly discovered stores can affect a list we have already seen.
		for dest, values := range stores {
			delete(stores, dest)
			if dest == nil {
				writes.addPossible(values, listRole)
				continue
			}
			e.VisitContainerReferences(dest, false, func(origin *ast.Node) {
				origin = utils.OutermostTransparentExpression(origin)
				sources[origin] = append(sources[origin], values...)
				if role := seen[origin]; role != 0 {
					writes.addPossible(values, role)
				}
			})
		}
		if len(writes.opaque) == 0 {
			return
		}
		last := len(writes.opaque) - 1
		next := writes.opaque[last]
		writes.opaque = writes.opaque[:last]
		if seen[next.node] >= next.role {
			continue
		}
		e.VisitContainerReferences(next.node, true, func(node *ast.Node) {
			node = utils.OutermostTransparentExpression(node)
			if seen[node] >= next.role {
				return
			}
			seen[node] = next.role
			writes.addPossible(sources[node], next.role)
			writes.followCall(node, next.role, returns[node])
		})
	}
}

// A bound function exposes its prefix only when invoked. Other call results
// can carry references from their inputs or receiver.
func (writes *writeTracker) followCall(node *ast.Node, role argumentRole, returned []*ast.Node) {
	if role == possibleCallee {
		for _, fn := range writes.callees[node] {
			fn.invoke(invocation{uncertain: true})
		}
	}
	if len(returned) != 0 || len(writes.callees[node]) != 0 {
		writes.addPossible(returned, role)
		return
	}
	call := utils.SkipAssertionsAndParens(node)
	if ast.IsCallExpression(call) || ast.IsNewExpression(call) {
		writes.addPossible(call.Arguments(), role)
		if callee := utils.SkipAssertionsAndParens(call.Expression()); ast.IsAccessExpression(callee) {
			writes.opaque = append(writes.opaque, possibleArgument{utils.AccessExpressionObject(callee), role})
		}
	}
}

func (tracker *Tracker) mutatorTrace(method string, returnsTarget bool) *Trace {
	return tracker.callable(method, func(inv invocation) {
		m := mutation{method: method, args: inv.args}
		if returnsTarget {
			m.result = inv.call
		}
		targets := tracker.writes.mutations.targets
		if inv.uncertain {
			tracker.writes.addPossible(inv.args, possibleTarget)
		} else if len(inv.args) != 0 {
			targets[inv.args[0]] = append(targets[inv.args[0]], m)
			if method == "set" && len(inv.args) >= 4 {
				// Reflect.set can also write through its optional receiver.
				targets[inv.args[3]] = append(targets[inv.args[3]], m)
			}
		}
	})
}

// A method shares its binding states across all partial applications.
type trackedFunction struct {
	method   string
	record   func(invocation)
	bindings map[variableKey]*functionUse
	merged   *Trace
}

type functionUse struct {
	fn     *trackedFunction
	trace  *Trace
	prefix invocation
}

func (use *functionUse) target() *ast.Node {
	if use.prefix.uncertain || len(use.prefix.args) == 0 {
		return nil
	}
	return use.prefix.args[0]
}

func (tracker *Tracker) callable(method string, record func(invocation)) *Trace {
	return tracker.functionTrace(&trackedFunction{method: method, record: record}, invocation{})
}

// Keep one precise prefix per function and binding. At a join, follow a
// single conservative state instead of enumerating possible bind histories.
func (use *functionUse) atBinding(tracker *Tracker, key variableKey) *Trace {
	fn := use.fn
	if use.trace == fn.merged {
		return use.trace
	}
	first := fn.bindings[key]
	if first == nil {
		if fn.bindings == nil {
			fn.bindings = make(map[variableKey]*functionUse)
		}
		fn.bindings[key] = use
		return use.trace
	}
	if first == use {
		return use.trace
	}
	// Additional arguments to Object.assign are independent sources.
	// When the target is unchanged we can collect their keys directly.
	if target := use.target(); fn.method == "assign" && target != nil && target == first.target() {
		fn.record(invocation{args: use.prefix.args})
		return first.trace
	}
	// A binding that may hold differently bound functions has no fixed
	// argument positions. Any captured argument may become a target.
	fn.record(invocation{args: use.prefix.args, uncertain: true})
	if fn.merged == nil {
		fn.merged = tracker.functionTrace(fn, invocation{uncertain: true})
	}
	return fn.merged
}

func (use *functionUse) combine(inv invocation) invocation {
	if use.prefix.receiver != nil {
		inv.receiver = use.prefix.receiver
	}
	if len(use.prefix.args) != 0 {
		inv.args = slices.Concat(use.prefix.args, inv.args)
	}
	inv.uncertain = inv.uncertain || use.prefix.uncertain
	return inv
}

func (use *functionUse) invoke(inv invocation) {
	use.fn.record(use.combine(inv))
}

func (tracker *Tracker) functionTrace(fn *trackedFunction, prefix invocation) *Trace {
	trace := &Trace{}
	use := &functionUse{fn: fn, trace: trace, prefix: prefix}
	tracker.writes.functions[trace] = use
	trace.Call = func(call *ast.Node) { use.invoke(tracker.arguments(call)) }
	if fn.method == "Object" {
		trace.Construct = trace.Call
	}
	trace.Properties = map[string]*Trace{
		"call": {Call: func(call *ast.Node) {
			use.invoke(tracker.arguments(call).splitReceiver())
		}},
		"apply": {Call: func(call *ast.Node) {
			inv := tracker.arguments(call)
			if !inv.uncertain {
				inv = tracker.unpack(call, inv.argument(0), inv.argument(1))
			}
			use.invoke(inv)
		}},
		"bind": {Call: func(call *ast.Node) {
			inv := tracker.arguments(call).splitReceiver()
			bound := trace
			if trace == fn.merged {
				fn.record(invocation{args: inv.args, uncertain: true})
			} else if len(inv.args) != 0 || inv.uncertain || fn.method == "Array" && inv.receiver != nil {
				bound = tracker.functionTrace(fn, use.combine(inv))
			}
			tracker.TrackExpression(call, bound)
		}},
	}
	return trace
}

func (inv invocation) splitReceiver() invocation {
	if !inv.uncertain && len(inv.args) != 0 {
		inv.receiver, inv.args = inv.args[0], inv.args[1:]
	}
	return inv
}

func (tracker *Tracker) trackArgument(node *ast.Node, value *Trace) {
	if value.Write == nil {
		return
	}
	if tracker.writes.mutations.targets == nil {
		tracker.writes.mutations = mutationTargets(tracker.ctx)
	}
	if ast.IsCallExpression(node.Parent) {
		if callee := utils.SkipAssertionsAndParens(node.Parent.Expression()); ast.IsAccessExpression(callee) {
			tracker.trackStore(utils.AccessExpressionObject(callee), value)
		}
	}
	if tracker.writes.mutations.unknown[node] != 0 {
		value.Write()
	}
	for _, m := range tracker.writes.mutations.targets[node] {
		if len(m.args) >= 2 {
			value.writeArguments(m.method, m.args, tracker.propertyNames())
		}
		if m.result != nil {
			tracker.TrackExpression(m.result, value)
		}
	}
}

// A receiver can enter an argument list after initialization, through a
// property assignment or a method on the container. Only an opaque list
// that reaches a mutator can turn such a store into an unknown write.
func (tracker *Tracker) trackStore(container *ast.Node, value *Trace) {
	if tracker.writes.mutations.targets == nil {
		tracker.writes.mutations = mutationTargets(tracker.ctx)
	}
	if unknown := tracker.writes.mutations.unknown; len(unknown) != 0 {
		tracker.propertyNames().VisitContainerReferences(container, false, func(origin *ast.Node) {
			if unknown[utils.OutermostTransparentExpression(origin)] != 0 {
				value.Write()
			}
		})
	}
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
