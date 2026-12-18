package referencetracker

import (
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/collections"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval"
)

var objectMutators = []string{"assign", "defineProperties", "defineProperty", "setPrototypeOf", "freeze", "seal", "preventExtensions"}
var reflectMutators = []string{"deleteProperty", "set", "defineProperty", "setPrototypeOf"}

// Only a call with known argument positions can justify an edit. Bind
// captures its arguments, so its result must also be used in a known way.
type callUse uint8

const (
	resolvedCall callUse = iota + 1
	boundCall
	unknownCall
)

// The index describes what each effective argument can reach, including
// through bind, apply and spread. Keep writes to named properties separate
// from values exposed to user code and references stored in containers.
type mutationIndex struct {
	usesSpread   bool
	targets      map[*ast.Node][]mutation
	exposed      collections.Set[*ast.Node]
	calls        map[*ast.Node]callUse
	lists        collections.Set[*ast.Node]
	stores       map[*ast.Node][]store
	lookups      map[*ast.Node]prototypeLinks
	propertyKeys collections.Set[*ast.Node]
}

func (index *mutationIndex) record(call *ast.Node, use callUse) {
	index.calls[call] = max(index.calls[call], use)
}

// The effective arguments include spreads and any bound prefix.
type invocation struct {
	call      *ast.Node
	args      []*ast.Node
	uncertain bool
	expanded  collections.Set[*ast.Node]
}

type mutation struct {
	method string
	args   []*ast.Node
	result *ast.Node // Object methods return their target, Reflect methods do not.
	setter bool      // A setter can access references stored inside the target.
}

type store struct {
	target *ast.Node
	copied bool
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
			array, unchanged := tracker.writes.containers.ResolveContainerInitializer(arg.Expression())
			modified, _ := tracker.writes.containers.ModifiedBuiltinIterators()
			tracker.appendArray(inv, arg.Expression(), array, unchanged && !modified)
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
	if !inv.expanded.AddIfAbsent(array) {
		inv.uncertain = true
		return
	}
	// Only spread syntax consults the iterator. apply and construct
	// read the list by index.
	index := tracker.mutationIndex()
	index.lists.Add(list)
	if ast.IsSpreadElement(list.Parent) {
		index.usesSpread = true
	}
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
		array, unchanged := tracker.writes.containers.ResolveCallArgument(list, call)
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
	// A possible alias is enough to invalidate an edit. A call is trusted
	// only if its callee satisfies the replacement walk's stability checks.
	tracker := NewForReplacement(ctx)
	tracker.initWrites()
	tracker.callLimit = 1
	writes := tracker.writes
	writes.mutations = mutationIndex{
		targets: make(map[*ast.Node][]mutation),
		calls:   make(map[*ast.Node]callUse),
		stores:  make(map[*ast.Node][]store),
		lookups: make(map[*ast.Node]prototypeLinks),
	}
	var pending []indirectCall
	var queued collections.Set[indirectCall]
	writes.callees = make(map[*ast.Node][]*functionUse)
	writes.functions = make(map[*Trace]*functionUse)
	adapter := func(index int) *Trace {
		return tracker.callable("Reflect", func(inv invocation) {
			if inv.uncertain {
				writes.mutations.record(inv.call, unknownCall)
			} else if len(inv.args) != 0 {
				next := indirectCall{callee: inv.args[0], call: inv.call, list: inv.argument(index)}
				if queued.AddIfAbsent(next) {
					pending = append(pending, next)
				}
			}
		})
	}
	object := tracker.mutatorTrace("Object", true)
	for _, name := range objectMutators {
		object.Properties[name] = tracker.mutatorTrace(name, true)
	}
	reflect := &Trace{Properties: map[string]*Trace{
		"apply": adapter(2), "construct": adapter(1),
	}}
	for _, name := range reflectMutators {
		reflect.Properties[name] = tracker.mutatorTrace(name, false)
	}
	getPrototypeOf := tracker.callable("getPrototypeOf", func(inv invocation) {
		writes.mutations.lookups[inv.call] |= protoLink
		writes.mutations.record(inv.call, resolvedCall)
	})
	object.Properties["getPrototypeOf"] = getPrototypeOf
	reflect.Properties["getPrototypeOf"] = getPrototypeOf
	reflect.Properties["get"] = tracker.callable("get", func(inv invocation) {
		index := &writes.mutations
		if inv.uncertain {
			index.lookups[inv.call] = bothLinks
			index.record(inv.call, unknownCall)
			return
		}
		index.record(inv.call, resolvedCall)
		if key := inv.argument(1); key != nil {
			index.lookups[inv.call] |= tracker.prototypeKey(key)
			index.propertyKeys.Add(key)
		}
		// A read can expose a member of the target or run a getter
		// with the supplied receiver as this.
		for _, pos := range []int{0, 2} {
			if obj := inv.argument(pos); obj != nil {
				index.exposed.Add(obj)
			}
		}
	})
	tracker.TrackGlobals(map[string]*Trace{"Object": object, "Reflect": reflect})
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
		index := &tracker.writes.mutations
		if inv.uncertain {
			index.record(inv.call, unknownCall)
			for _, arg := range inv.args {
				index.exposed.Add(arg)
			}
			return
		}
		index.record(inv.call, resolvedCall)
		if len(inv.args) == 0 {
			return
		}
		// These builtins apply ToPropertyKey to their second argument,
		// even if the target is unrelated to any watched receiver.
		switch method {
		case "set", "deleteProperty", "defineProperty":
			if key := inv.argument(1); key != nil {
				index.propertyKeys.Add(key)
			}
		}
		m := mutation{method: method, args: inv.args}
		if returnsTarget {
			m.result = inv.call
		}
		// Both operations use [[Set]]. Keep the direct write key-specific.
		// A setter can also access the target's contents and its arguments.
		if len(inv.args) >= 2 && (method == "set" || method == "assign") {
			m.setter = !tracker.hasPlainSetTarget(method, inv)
		}
		target := inv.args[0]
		index.targets[target] = append(index.targets[target], m)
		if receiver := inv.argument(3); method == "set" && receiver != nil {
			if m.setter {
				index.exposed.Add(receiver)
			} else {
				index.targets[receiver] = append(index.targets[receiver], m)
			}
		}
		staticeval.VisitBuiltinTransfers(method, inv.args, func(dest, value *ast.Node, copied bool) {
			if m.setter {
				index.exposed.Add(value)
			} else if !copied || method == "assign" {
				index.stores[value] = append(index.stores[value], store{dest, copied})
			}
		})
	})
}

func (tracker *Tracker) hasPlainSetTarget(method string, inv invocation) bool {
	if inv.call == nil {
		return false // A bound target may change before invocation.
	}
	target, unchanged := tracker.writes.containers.ResolveCallArgument(inv.args[0], inv.call)
	if !unchanged {
		return false
	}
	// ArraySetLength coerces the value, even when the array is supplied
	// separately as the receiver of a write to an ordinary object.
	if method == "set" && (ast.IsArrayLiteralExpression(target) || len(inv.args) >= 4) {
		key, known := tracker.propertyNames().EvalToString(inv.args[1])
		if !known || key == "length" {
			return false
		}
		if ast.IsArrayLiteralExpression(target) {
			return staticeval.HasOwnArrayProperty(target, key)
		}
	}
	if !ast.IsObjectLiteralExpression(target) {
		return false
	}
	for _, property := range target.AsObjectLiteralExpression().Properties.Nodes {
		if ast.IsAccessor(property) || ast.IsPropertyAssignment(property) && ast.IsProtoSetter(property.Name()) {
			return false
		}
	}
	if method == "assign" {
		// Assign uses [[Set]] in source order. A computed __proto__ key
		// can install a setter before a later source is copied. Apart from
		// the object we are following, require known, ordinary keys.
		unknownSource := false
		for _, arg := range inv.args[1:] {
			source := utils.SkipAssertionsAndParens(arg)
			if !ast.IsObjectLiteralExpression(source) {
				if unknownSource {
					return false
				}
				unknownSource = true
				continue
			}
			for _, property := range source.AsObjectLiteralExpression().Properties.Nodes {
				// A literal __proto__: value sets the source's prototype.
				// Only own enumerable properties are copied.
				if ast.IsPropertyAssignment(property) && ast.IsProtoSetter(property.Name()) {
					continue
				}
				if name, ok := tracker.propertyNames().EvalPropertyName(property.Name()); !ok || name == "__proto__" {
					return false
				}
			}
		}
	}
	return true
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
