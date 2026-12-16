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
	applied   map[*ast.Node][]invocation
	functions map[*Trace]*functionUse
	targets   map[*ast.Node][]mutation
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
			tracker.appendArray(inv, arg.Expression())
		} else {
			inv.args = append(inv.args, arg)
		}
	}
}

// For a reassigned list the declaration still identifies the binding even
// when no single initializer describes its contents.
func (tracker *Tracker) container(node *ast.Node) (*ast.Node, bool) {
	node = utils.SkipAssertionsAndParens(node)
	if !ast.IsIdentifier(node) {
		return node, ast.IsArrayLiteralExpression(node)
	}
	if init, unchanged := tracker.propertyNames().ResolveContainerInitializer(node); init != nil {
		return init, unchanged
	}
	if symbol := tracker.resolveVariableKey(node, bindingResolutionMeaning).symbol; symbol != nil && symbol.ValueDeclaration() != nil {
		return symbol.ValueDeclaration(), false
	}
	return node, false
}

func (tracker *Tracker) appendArray(inv *invocation, list *ast.Node) {
	// A stable binding may still point to a modified array. Retain its
	// identity for stores into the array, without relying on its old slots.
	list, unchanged := tracker.container(list)
	if !unchanged || !ast.IsArrayLiteralExpression(list) {
		inv.uncertain = true
		inv.args = append(inv.args, list)
		return
	}
	// Repeated spreads can represent exponentially many positions. Their
	// elements are already among the possible targets of this invocation.
	if inv.expanded[list] {
		inv.uncertain = true
		return
	}
	if inv.expanded == nil {
		inv.expanded = make(map[*ast.Node]bool)
	}
	inv.expanded[list] = true
	tracker.appendArguments(inv, list.AsArrayLiteralExpression().Elements.Nodes)
}

func (tracker *Tracker) apply(inv invocation, index int) invocation {
	if inv.uncertain {
		return inv
	}
	actual := invocation{call: inv.call}
	if len(inv.args) > index {
		tracker.appendArray(&actual, inv.args[index])
	}
	return actual
}

// Resolve Reflect.apply through the same binding and property traversal as
// the methods it invokes. Index it first so source and traversal order do not
// matter when the callee and the adapter are both aliased.
func mutationTargets(ctx rule.RuleContext) map[*ast.Node][]mutation {
	tracker := NewForWrites(ctx)
	tracker.callLimit = 1
	tracker.writes.targets = make(map[*ast.Node][]mutation)
	tracker.writes.applied = make(map[*ast.Node][]invocation)
	tracker.writes.functions = make(map[*Trace]*functionUse)
	adapter := func(index int) *Trace {
		return tracker.callable("Reflect", func(inv invocation) {
			if inv.uncertain {
				tracker.unknownTargets(inv.args)
			} else if len(inv.args) != 0 && inv.call != nil {
				fn := inv.args[0]
				tracker.writes.applied[fn] = append(tracker.writes.applied[fn], tracker.apply(inv, index))
			}
		})
	}
	tracker.TrackGlobals(map[string]*Trace{"Reflect": {Properties: map[string]*Trace{
		"apply": adapter(2), "construct": adapter(1),
	}}})
	object := tracker.mutatorTrace("Object", true)
	for _, name := range []string{"assign", "defineProperties", "defineProperty", "setPrototypeOf", "freeze", "seal", "preventExtensions"} {
		object.Properties[name] = tracker.mutatorTrace(name, true)
	}
	reflect := &Trace{Properties: make(map[string]*Trace)}
	for _, name := range []string{"deleteProperty", "set", "defineProperty", "setPrototypeOf"} {
		reflect.Properties[name] = tracker.mutatorTrace(name, false)
	}
	tracker.TrackGlobals(map[string]*Trace{"Object": object, "Reflect": reflect})
	return tracker.writes.targets
}

func (tracker *Tracker) unknownTargets(args []*ast.Node) {
	for _, target := range args {
		tracker.writes.targets[target] = append(tracker.writes.targets[target], mutation{})
	}
}

func (tracker *Tracker) mutatorTrace(method string, returnsTarget bool) *Trace {
	return tracker.callable(method, func(inv invocation) {
		m := mutation{method: method, args: inv.args}
		if returnsTarget {
			m.result = inv.call
		}
		targets := tracker.writes.targets
		if inv.uncertain {
			tracker.unknownTargets(inv.args)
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
			use.invoke(tracker.arguments(call).withoutReceiver())
		}},
		"apply": {Call: func(call *ast.Node) {
			use.invoke(tracker.apply(tracker.arguments(call), 1))
		}},
		"bind": {Call: func(call *ast.Node) {
			inv := tracker.arguments(call).withoutReceiver()
			bound := trace
			if trace == fn.merged {
				fn.record(invocation{args: inv.args, uncertain: true})
			} else if len(inv.args) != 0 || inv.uncertain {
				bound = tracker.functionTrace(fn, use.combine(inv))
			}
			tracker.TrackExpression(call, bound)
		}},
	}
	return trace
}

func (inv invocation) withoutReceiver() invocation {
	if !inv.uncertain && len(inv.args) != 0 {
		inv.args = inv.args[1:]
	}
	return inv
}

func (tracker *Tracker) trackArgument(node *ast.Node, value *Trace) {
	if value.Write == nil {
		if fn := tracker.writes.functions[value]; fn != nil {
			for _, inv := range tracker.writes.applied[node] {
				fn.invoke(inv)
			}
		}
		return
	}
	if tracker.writes.targets == nil {
		tracker.writes.targets = mutationTargets(tracker.ctx)
	}
	if ast.IsArrayLiteralExpression(node.Parent) {
		tracker.trackStore(node.Parent, value)
	} else if callee := utils.SkipAssertionsAndParens(node.Parent.Expression()); ast.IsAccessExpression(callee) {
		tracker.trackStore(utils.AccessExpressionObject(callee), value)
	}
	for _, m := range tracker.writes.targets[node] {
		if m.args == nil {
			value.Write()
			continue
		}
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
	if tracker.writes.targets == nil {
		tracker.writes.targets = mutationTargets(tracker.ctx)
	}
	for container != nil {
		origin, _ := tracker.container(container)
		for _, m := range tracker.writes.targets[origin] {
			if m.args == nil {
				value.Write()
				return
			}
		}
		parent := container.Parent
		if parent == nil {
			return
		}
		switch {
		case referenceValuePassesThrough(container, parent), ast.IsArrayLiteralExpression(parent),
			ast.IsVariableDeclaration(parent) && parent.Initializer() == container:
			container = parent
		case ast.IsBinaryExpression(parent) && parent.AsBinaryExpression().Right == container &&
			ast.IsAssignmentOperator(parent.AsBinaryExpression().OperatorToken.Kind):
			container = parent.AsBinaryExpression().Left
		default:
			return
		}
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
