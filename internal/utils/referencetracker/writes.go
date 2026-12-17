package referencetracker

import (
	"maps"
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/collections"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval/rulectx"
)

// A projection from a container can yield the instance or a nested
// container. Reusing both traces bounds cycles such as box = [box].
type instanceFlow struct {
	value, container Trace
}

type writeTracker struct {
	instances  map[*Trace]*instanceFlow
	projected  collections.Set[callSite]
	global     *Trace
	prototype  *Trace
	containers *staticeval.StaticStringEvaluator
	members    map[member]memberUse
	seen       map[writeBinding]bool
	callees    map[*ast.Node][]*functionUse
	functions  map[*Trace]*functionUse
	mutations  mutationIndex
}

// Only a call with known argument positions can justify an edit. Bind
// captures its arguments, so its result must also be used in a known way.
type callUse uint8

const (
	resolvedCall callUse = iota + 1
	boundCall
	unknownCall
)

type store struct {
	target *ast.Node
	copied bool
}

type mutationIndex struct {
	targets        map[*ast.Node][]mutation
	calls          map[*ast.Node]callUse
	lists          collections.Set[*ast.Node]
	stores         map[*ast.Node][]store
	prototypeCalls collections.Set[*ast.Node]
	propertyKeys   collections.Set[*ast.Node]
}

func (index *mutationIndex) record(call *ast.Node, use callUse) {
	index.calls[call] = max(index.calls[call], use)
}

// Only trust primitive constants as computed keys. A mutable
// property can change through an alias even when its binding is constant.
// Argument lists need the separate evaluator that tracks container identity.
func (tracker *Tracker) initWrites() {
	ctx := tracker.ctx
	tracker.propertyEvaluator = staticeval.NewStaticStringEvaluatorWithPrimitiveConstants(ctx.SourceFile, ctx.Refs)
	tracker.propertyEvaluator.GlobalAccess = ctx.Globals.Access
	tracker.writes = &writeTracker{
		containers: rulectx.ForWithCallEscapes(ctx),
		seen:       make(map[writeBinding]bool),
	}
}

var objectMutators = []string{"assign", "defineProperties", "defineProperty", "setPrototypeOf", "freeze", "seal", "preventExtensions"}
var reflectMutators = []string{"deleteProperty", "set", "defineProperty", "setPrototypeOf"}

// TrackGlobalWrites checks the assumptions behind modeled calls during the
// same walk that checks their targets. The target can be Object or Reflect
// itself, including through aliases or another modeled call.
func (tracker *Tracker) TrackGlobalWrites(globalObject *Trace) {
	tracker.initWrites()
	globals := maps.Clone(globalObject.Properties)
	replaced := false
	changed := func() { replaced = true }
	adapter := &Trace{Write: changed}
	methods := map[string]*Trace{"bind": adapter, "apply": adapter, "call": adapter}
	method := &Trace{Write: changed, Properties: methods}
	protect := func(name string, properties map[string]*Trace, names []string) {
		for _, key := range names {
			properties[key] = method
		}
		root := globals[name]
		globals[name] = &Trace{Properties: properties, Write: func() {
			replaced = true
			if root != nil && root.Write != nil {
				root.Write()
			}
		}}
	}
	// An inherited accessor runs with the object being read or written
	// as its receiver. Installing one can affect any watched global.
	prototype := &Trace{Write: globalObject.Write}
	tracker.writes.prototype = prototype
	object := maps.Clone(methods)
	object["prototype"] = prototype
	protect("Object", object, objectMutators)
	protect("Reflect", map[string]*Trace{"apply": method, "construct": method}, reflectMutators)

	prototypes, plain := tracker.linkPrototypes(globals)
	// A lookup can return a watched prototype even without a tracked
	// argument. Follow the result, so an unrelated property stays harmless.
	trackPrototype := func(call *ast.Node) {
		for _, proto := range prototypes {
			tracker.TrackExpression(call, proto)
		}
	}
	// The invocation index trusts only stable callees. Even a possible
	// alias can return the prototype, regardless of the argument list.
	getPrototypeOf := &Trace{
		Write: changed,
		Call: func(call *ast.Node) {
			if !tracker.mutationIndex().prototypeCalls.Has(call) {
				trackPrototype(call)
			}
		},
	}
	// Binding changes the arguments but preserves the return value.
	invoke := &Trace{Write: changed, Call: getPrototypeOf.Call}
	getPrototypeOf.Properties = map[string]*Trace{
		"apply": invoke, "call": invoke,
		"bind": {Write: changed, Call: func(call *ast.Node) {
			tracker.TrackExpression(call, getPrototypeOf)
		}},
	}
	globals["Object"].Properties["getPrototypeOf"] = getPrototypeOf
	globals["Reflect"].Properties["getPrototypeOf"] = getPrototypeOf
	tracker.writes.global = &Trace{Properties: globals, Write: globalObject.Write}
	tracker.trackGlobals(tracker.writes.global)
	// An object literal inherits from the intrinsic Object.prototype,
	// including in scopes that shadow the name Object.
	utils.VisitDescendants(tracker.ctx.SourceFile.AsNode(), func(node *ast.Node) bool {
		if ast.IsObjectLiteralExpression(node) {
			tracker.TrackExpression(node, plain)
		}
		return true
	})
	for call := range tracker.writes.mutations.prototypeCalls.Keys() {
		trackPrototype(call)
	}
	// A method installed on the receiver or its prototype can write
	// through this. Calls and installations can arrive in either order.
	for key, use := range tracker.writes.members {
		if use&memberCalled == 0 {
			continue
		}
		inherited := tracker.writes.members[member{prototype, key.name}]
		if (use|inherited)&memberWritten != 0 {
			key.receiver.Write()
		}
	}
	if replaced && len(tracker.writes.mutations.calls) != 0 {
		globalObject.Write()
	}
}

// Reuse the same traces around each constructor/prototype cycle, including
// aliases obtained from instances. Keep the links local to the write pass.
func (tracker *Tracker) linkPrototypes(globals map[string]*Trace) (prototypes []*Trace, plain *Trace) {
	tracker.writes.instances = make(map[*Trace]*instanceFlow)
	for name, root := range globals {
		proto := root.Properties["prototype"]
		if proto == nil {
			continue
		}
		// Object is created by this pass. Other roots belong to the caller.
		if proto != tracker.writes.prototype {
			root = &Trace{Write: root.Write, Properties: maps.Clone(root.Properties)}
			globals[name] = root
			proto = &Trace{Write: proto.Write, Properties: maps.Clone(proto.Properties)}
			root.Properties["prototype"] = proto
		}
		if proto.Properties == nil {
			proto.Properties = make(map[string]*Trace)
		}
		proto.Properties["constructor"] = root
		flow := &instanceFlow{}
		flow.value.Properties = map[string]*Trace{"constructor": root, "__proto__": proto}
		tracker.writes.instances[&flow.value] = flow
		tracker.writes.instances[&flow.container] = flow
		root.Construct = func(call *ast.Node) { tracker.TrackExpression(call, &flow.value) }
		if proto == tracker.writes.prototype {
			plain = &flow.value
			root.Call = root.Construct
		}
		// A bound constructor creates instances with the same prototype.
		root.Properties["bind"] = &Trace{Write: root.Write, Call: func(call *ast.Node) {
			tracker.TrackExpression(call, root)
		}}
		prototypes = append(prototypes, proto)
	}
	return prototypes, plain
}

func (tracker *Tracker) containedInstance(value *Trace) *Trace {
	if tracker.writes != nil {
		if flow := tracker.writes.instances[value]; flow != nil && value == &flow.container {
			return &flow.value
		}
	}
	return nil
}

// Possible aliases matter to write checks, including links on an instance
// that has no write callback. A trusted callee still requires a known key.
func (tracker *Tracker) followsUnknownKeys(value *Trace) bool {
	return value.Write != nil || tracker.writes != nil && !tracker.stableOnly
}

// Multiple possible keys or stores can reach the same expression. Writes
// are idempotent, so only expand a particular result once.
func (tracker *Tracker) trackProjection(node *ast.Node, value *Trace) {
	if tracker.writes == nil || tracker.writes.projected.AddIfAbsent(callSite{node, value}) {
		tracker.TrackExpression(node, value)
	}
}

// Only the write pass treats host aliases as possible references back to
// the global object. Keep them out of Properties so an unknown key follows
// this receiver once, regardless of how many names can refer to it.
func (tracker *Tracker) memberTrace(value *Trace, name string, known bool) *Trace {
	if writes := tracker.writes; writes != nil && value == writes.global && (!known || slices.Contains(GlobalObjectNames[:], name)) {
		return value
	}
	if !known {
		return nil
	}
	if tracker.writes != nil && name == "__proto__" && value.Properties[name] == nil {
		return tracker.writes.prototype
	}
	return value.Properties[name]
}

func isMemberWrite(member *ast.Node) bool {
	outer := utils.OutermostTransparentExpression(member)
	return utils.IsWriteReference(outer) || outer.Parent != nil && outer.Parent.Kind == ast.KindDeleteExpression
}

// OrdinaryToPrimitive can try both hooks, in hint-dependent order.
func (tracker *Tracker) recordConversion(value *Trace) {
	tracker.recordMember(value, "valueOf", true, memberCalled)
	tracker.recordMember(value, "toString", true, memberCalled)
}

// ToPropertyKey and arithmetic can invoke user code without an explicit
// method call. Boolean tests and strict comparisons do not coerce objects.
func coercesReceiver(node, parent *ast.Node) bool {
	switch parent.Kind {
	case ast.KindComputedPropertyName, ast.KindPostfixUnaryExpression:
		return true
	case ast.KindElementAccessExpression:
		return parent.AsElementAccessExpression().ArgumentExpression == node
	case ast.KindTemplateSpan:
		return parent.Parent.Parent.Kind != ast.KindTaggedTemplateExpression
	case ast.KindPrefixUnaryExpression:
		return parent.AsPrefixUnaryExpression().Operator != ast.KindExclamationToken
	case ast.KindBinaryExpression:
		binary := parent.AsBinaryExpression()
		op := binary.OperatorToken.Kind
		switch op {
		case ast.KindEqualsEqualsEqualsToken, ast.KindExclamationEqualsEqualsToken, ast.KindInstanceOfKeyword:
			return false
		case ast.KindInKeyword:
			return binary.Left == node
		case ast.KindEqualsEqualsToken, ast.KindExclamationEqualsToken:
			other := binary.Left
			if other == node {
				other = binary.Right
			}
			other = utils.SkipAssertionsAndParens(other)
			return other.Kind != ast.KindNullKeyword && !ast.IsVoidExpression(other)
		}
		return ast.IsBitwiseOperatorOrHigher(op) ||
			ast.IsCompoundAssignmentOperator(op) && !ast.IsLogicalOrCoalescingAssignmentOperator(op)
	}
	return false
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

func isMethodCall(node *ast.Node) bool {
	member := utils.OutermostTransparentExpression(node)
	parent := member.Parent
	return ast.IsCallExpression(parent) && parent.Expression() == member ||
		ast.IsTaggedTemplateExpression(parent) && parent.AsTaggedTemplateExpression().Tag == member
}

type member struct {
	receiver *Trace
	name     string
}

type memberUse uint8

const (
	memberCalled memberUse = 1 << iota
	memberWritten
)

func (tracker *Tracker) recordMember(value *Trace, name string, known bool, use memberUse) {
	// Object.prototype's legacy installers define accessors on this.
	if !known || use == memberCalled && (name == "__defineGetter__" || name == "__defineSetter__") {
		value.Write()
		return
	}
	if use == memberWritten {
		if child := tracker.memberTrace(value, name, known); child != nil && child.Write != nil {
			child.Write()
		}
	}
	if writes := tracker.writes; writes != nil {
		if writes.members == nil {
			writes.members = make(map[member]memberUse)
		}
		writes.members[member{value, name}] |= use
	}
}

// The effective arguments include spreads and any bound prefix.
type invocation struct {
	call      *ast.Node
	args      []*ast.Node
	uncertain bool
	expanded  collections.Set[*ast.Node]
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
			array, unchanged := tracker.writes.containers.ResolveContainerInitializer(arg.Expression())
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
	if !inv.expanded.AddIfAbsent(array) {
		inv.uncertain = true
		return
	}
	tracker.writes.mutations.lists.Add(list)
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
	tracker := New(ctx)
	tracker.initWrites()
	// A possible alias is enough to invalidate an edit. A call is trusted
	// only if its callee satisfies the replacement walk's stability checks.
	tracker.stableOnly = true
	tracker.callLimit = 1
	writes := tracker.writes
	writes.mutations = mutationIndex{
		targets: make(map[*ast.Node][]mutation),
		calls:   make(map[*ast.Node]callUse),
		stores:  make(map[*ast.Node][]store),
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
		writes.mutations.prototypeCalls.Add(inv.call)
		writes.mutations.record(inv.call, resolvedCall)
	})
	object.Properties["getPrototypeOf"] = getPrototypeOf
	reflect.Properties["getPrototypeOf"] = getPrototypeOf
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
		// These builtins apply ToPropertyKey to their second argument,
		// even if the target is unrelated to any watched receiver.
		switch method {
		case "set", "deleteProperty", "defineProperty":
			if key := inv.argument(1); key != nil {
				index.propertyKeys.Add(key)
			}
		}
		if len(inv.args) != 0 {
			index.targets[inv.args[0]] = append(index.targets[inv.args[0]], m)
			if method == "set" && len(inv.args) >= 4 {
				// Reflect.set looks up the setter on the target but calls it
				// with the receiver as this. Only a plain data target limits
				// the effect on that receiver to the supplied key.
				receiver := m
				receiver.uncertain = !tracker.hasPlainSetTarget(inv)
				index.targets[inv.args[3]] = append(index.targets[inv.args[3]], receiver)
			}
			staticeval.VisitBuiltinTransfers(method, inv.args, func(dest, value *ast.Node, copied bool) {
				index.stores[value] = append(index.stores[value], store{dest, copied})
			})
		}
	})
}

func (tracker *Tracker) hasPlainSetTarget(inv invocation) bool {
	target, unchanged := tracker.writes.containers.ResolveCallArgument(inv.args[0], inv.call)
	if !unchanged || !ast.IsObjectLiteralExpression(target) {
		return false
	}
	for _, property := range target.AsObjectLiteralExpression().Properties.Nodes {
		if property.Kind == ast.KindSetAccessor || ast.IsPropertyAssignment(property) && ast.IsProtoSetter(property.Name()) {
			return false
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

func (tracker *Tracker) trackArgument(node *ast.Node, value *Trace) {
	if flow := tracker.writes.instances[value]; flow != nil {
		parent := node.Parent
		switch parent.Kind {
		case ast.KindPropertyAssignment, ast.KindShorthandPropertyAssignment, ast.KindSpreadAssignment:
			tracker.trackProjection(parent.Parent, &flow.container)
		case ast.KindArrayLiteralExpression:
			tracker.trackProjection(parent, &flow.container)
		case ast.KindSpreadElement:
			if ast.IsArrayLiteralExpression(parent.Parent) {
				tracker.trackProjection(parent.Parent, &flow.container)
			}
		case ast.KindCallExpression, ast.KindNewExpression:
			index := tracker.mutationIndex()
			for _, transfer := range index.stores[node] {
				if !transfer.copied || value == &flow.container {
					tracker.trackStore(transfer.target, value)
				}
			}
			for _, target := range index.targets[node] {
				if target.result != nil {
					tracker.trackProjection(target.result, value)
				}
			}
			if dest := tracker.possibleArrayDestination(parent); dest != nil {
				tracker.trackStore(dest, value)
			}
		}
		return
	}
	if value.Write == nil {
		return
	}
	index := tracker.mutationIndex()
	if index.propertyKeys.Has(node) {
		tracker.recordConversion(value)
	}
	for _, m := range index.targets[node] {
		if m.uncertain {
			value.Write()
			return
		}
		if len(m.args) >= 2 {
			tracker.writeArguments(value, m.method, m.args)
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
	for _, transfer := range index.stores[node] {
		if !transfer.copied {
			tracker.trackStore(transfer.target, value)
		}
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
		if kind != containerUse || index.lists.Has(node) {
			tracker.checkUse(parent, value, containerUse)
			return
		}
	case ast.KindSpreadElement:
		if index.lists.Has(node) {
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
			if kind == receiverUse || index.lists.Has(node) {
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
			if kind != containerUse || index.lists.Has(node) {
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
	if dest := tracker.possibleArrayDestination(call); dest != nil && tracker.writes.containers.HasBuiltinArrayMethods(dest) {
		return dest
	}
	return nil
}

// A possible store is enough to follow a prototype link. Only a known
// builtin method can establish that the argument did not otherwise escape.
func (tracker *Tracker) possibleArrayDestination(call *ast.Node) *ast.Node {
	callee := utils.SkipAssertionsAndParens(call.Expression())
	if !ast.IsAccessExpression(callee) {
		return nil
	}
	name, _ := tracker.propertyNames().EvalAccessExpressionName(callee)
	switch name {
	case "push", "unshift":
		return utils.AccessExpressionObject(callee)
	}
	return nil
}

func (tracker *Tracker) trackStore(container *ast.Node, value *Trace) {
	init, _ := tracker.writes.containers.ResolveContainerInitializer(container)
	if init == nil || !ast.IsArrayLiteralExpression(init) && !ast.IsObjectLiteralExpression(init) {
		if value.Write != nil {
			value.Write()
		}
		return
	}
	if flow := tracker.writes.instances[value]; flow != nil {
		tracker.trackProjection(init, &flow.container)
		return
	}
	tracker.checkUse(init, value, containerUse)
}

// A successful definition with a value or writable field must be a data
// property. Otherwise even a later read or assignment could run arbitrary
// code with the target as its receiver.
func (tracker *Tracker) isDataDescriptor(node *ast.Node) bool {
	node = utils.SkipAssertionsAndParens(node)
	if !ast.IsObjectLiteralExpression(node) {
		return false
	}
	for _, property := range node.AsObjectLiteralExpression().Properties.Nodes {
		if name, ok := tracker.propertyNames().EvalPropertyName(property.Name()); ok && (name == "value" || name == "writable") {
			return true
		}
	}
	return false
}

func (tracker *Tracker) writeArguments(value *Trace, method string, args []*ast.Node) {
	evaluator := tracker.propertyNames()
	write := func(name string, known bool) { tracker.recordMember(value, name, known, memberWritten) }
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
				if method == "defineProperties" && (!ast.IsPropertyAssignment(property) || !tracker.isDataDescriptor(property.AsPropertyAssignment().Initializer)) {
					value.Write()
					return
				}
				write(evaluator.EvalPropertyName(property.Name()))
			}
		}
	case "setPrototypeOf":
		value.Write()
	default:
		if method == "defineProperty" && (len(args) < 3 || !tracker.isDataDescriptor(args[2])) {
			value.Write()
			return
		}
		write(evaluator.EvalToString(args[1]))
	}
}
