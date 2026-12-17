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

type writeTracker struct {
	computedLinks map[*Trace]*Trace
	projected     collections.Set[callSite]
	global        *Trace
	prototype     *Trace
	containers    *staticeval.StaticStringEvaluator
	members       map[member]memberUse
	inherited     collections.Set[*Trace]
	keyInputs     map[keyInput]bool
	seen          map[writeBinding]bool
	callees       map[*ast.Node][]*functionUse
	functions     map[*Trace]*functionUse
	mutations     mutationIndex
}

// Only a call with known argument positions can justify an edit. Bind
// captures its arguments, so its result must also be used in a known way.
type callUse uint8

const (
	resolvedCall callUse = iota + 1
	boundCall
	unknownCall
)

type keyInput struct {
	decl    *ast.Node
	derived bool
}

type propertyKey struct {
	name          string
	known         bool
	fromParameter bool
}

type mutationIndex struct {
	targets      map[*ast.Node][]mutation
	calls        map[*ast.Node]callUse
	lists        collections.Set[*ast.Node]
	stores       map[*ast.Node][]*ast.Node
	lookups      map[*ast.Node]propertyKey
	propertyKeys collections.Set[*ast.Node]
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
	var replaced, prototypeExposed bool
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
			if properties["prototype"] != nil {
				prototypeExposed = true
			}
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

	prototype.Properties = map[string]*Trace{"constructor": globals["Object"]}
	tracker.writes.global = &Trace{Properties: globals, Write: globalObject.Write}
	tracker.trackGlobalReceivers()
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
	// Escaping Object also exposes its prototype. An inherited accessor
	// can run on a receiver even when no modeled helper was called.
	if prototypeExposed {
		for receiver := range tracker.writes.inherited.Keys() {
			receiver.Write()
		}
	}
	if replaced && len(tracker.writes.mutations.calls) != 0 {
		globalObject.Write()
	}
}

// The receiver of a prototype read can come from any expression, including
// a call, an iterator or a nested container. Start at the read so only the
// uses of the exposed constructor or prototype need to be followed.
func (tracker *Tracker) trackGlobalReceivers() {
	global := tracker.writes.global
	globals := global.Properties
	links := make(map[string][]*Trace)
	for _, root := range globals {
		if proto := root.Properties["prototype"]; proto != nil {
			links["constructor"] = append(links["constructor"], root)
			links["__proto__"] = append(links["__proto__"], proto)
		}
	}
	var computed []*Trace
	selectLinks := func(key propertyKey) []*Trace {
		if key.known {
			return links[key.name]
		}
		// Either a caller or a mutable property can supply a prototype
		// key. Keep the write checks when the result escapes.
		if key.fromParameter || len(links[key.name]) != 0 {
			return slices.Concat(links["constructor"], links["__proto__"])
		}
		// An unknown key can select either link. Follow member uses and
		// mutation targets without treating log(rows[i]) as an escape
		// of every builtin prototype.
		if computed == nil {
			tracker.writes.computedLinks = make(map[*Trace]*Trace)
			for _, target := range slices.Concat(links["constructor"], links["__proto__"]) {
				candidate := &Trace{Properties: target.Properties}
				tracker.writes.computedLinks[candidate] = target
				computed = append(computed, candidate)
			}
		}
		return computed
	}
	read := func(node *ast.Node, key propertyKey) {
		for _, link := range selectLinks(key) {
			tracker.trackProjection(node, link)
		}
	}

	// A lookup function can expose any watched prototype if it escapes,
	// for example when used as a callback. The invocation index supplies
	// the effective key for stable aliases, including bound and applied calls.
	lookup := func(fallback propertyKey) *Trace {
		fn := &Trace{Write: global.Write, Call: func(call *ast.Node) {
			if _, indexed := tracker.mutationIndex().lookups[call]; !indexed {
				read(call, fallback)
			}
		}}
		invoke := &Trace{Write: global.Write, Call: fn.Call}
		fn.Properties = map[string]*Trace{
			"apply": invoke, "call": invoke,
			"bind": {Write: global.Write, Call: func(call *ast.Node) {
				tracker.TrackExpression(call, fn)
			}},
		}
		return fn
	}
	getPrototypeOf := lookup(propertyKey{name: "__proto__", known: true})
	globals["Object"].Properties["getPrototypeOf"] = getPrototypeOf
	globals["Reflect"].Properties["getPrototypeOf"] = getPrototypeOf
	globals["Reflect"].Properties["get"] = lookup(propertyKey{})
	tracker.trackGlobals(global)

	utils.VisitDescendants(tracker.ctx.SourceFile.AsNode(), func(node *ast.Node) bool {
		switch node.Kind {
		case ast.KindPropertyAccessExpression:
			if name, ok := utils.AccessExpressionStaticName(node); ok {
				read(node, propertyKey{name: name, known: true})
			}
		case ast.KindElementAccessExpression:
			key := tracker.prototypeKey(node.AsElementAccessExpression().ArgumentExpression)
			read(node, key)
		case ast.KindObjectBindingPattern, ast.KindObjectLiteralExpression:
			if ast.IsObjectLiteralExpression(node) && !utils.IsInDestructuringAssignment(node) {
				break
			}
			for _, element := range ast.GetElementsOfBindingOrAssignmentPattern(node) {
				if ast.GetRestIndicatorOfBindingOrAssignmentElement(element) != nil {
					continue
				}
				key := ast.TryGetPropertyNameOfBindingOrAssignmentElement(element)
				if key == nil {
					continue
				}
				var prop propertyKey
				if ast.IsComputedPropertyName(key) {
					prop = tracker.prototypeKey(key.Expression())
				} else {
					prop.name, prop.known = tracker.staticPropertyName(key)
				}
				for _, link := range selectLinks(prop) {
					tracker.TrackBinding(ast.GetTargetOfBindingOrAssignmentElement(element), link)
				}
			}
		}
		return true
	})
	for call, key := range tracker.writes.mutations.lookups {
		read(call, key)
	}
}

func (tracker *Tracker) prototypeKey(expr *ast.Node) propertyKey {
	if name, known := tracker.propertyNames().EvalToString(expr); known {
		return propertyKey{name: name, known: true}
	}
	name, _ := tracker.writes.containers.EvalAtRead(expr)
	return propertyKey{name: name, fromParameter: tracker.mayReceivePrototypeKey(expr, false)}
}

// Check the input of a computed read before the result can escape into
// a container, callback or return value. Only ordinary constant arguments
// at every use of the function can exclude the two prototype links.
func (tracker *Tracker) mayReceivePrototypeKey(expr *ast.Node, derived bool) bool {
	expr = utils.SkipAssertionsAndParens(expr)
	if !ast.IsIdentifier(expr) {
		// A partial key can become a prototype name through concatenation.
		return expr.ForEachChild(func(child *ast.Node) bool {
			return tracker.mayReceivePrototypeKey(child, true)
		})
	}
	if utils.IsNonReferenceIdentifier(expr) {
		return false
	}
	symbol := tracker.ctx.Refs.ResolveInFile(expr)
	if symbol == nil || len(symbol.Declarations()) != 1 {
		return false
	}
	decl := symbol.Declarations()[0]
	input := keyInput{decl, derived}
	keys := tracker.writes.keyInputs
	if result, ok := keys[input]; ok {
		return result
	}
	if keys == nil {
		keys = make(map[keyInput]bool)
		tracker.writes.keyInputs = keys
	}
	keys[input] = true // A cycle cannot establish a safe key.
	if param := ast.GetRootDeclaration(decl); ast.IsParameterDeclaration(param) {
		keys[input] = derived || param != decl || !tracker.hasOrdinaryKeys(param)
	} else {
		init, ok := tracker.writes.containers.ResolveIdentifierInitializer(expr)
		keys[input] = ok && tracker.mayReceivePrototypeKey(init, derived)
	}
	return keys[input]
}

func (tracker *Tracker) hasOrdinaryKeys(param *ast.Node) bool {
	fn := param.Parent
	var symbol *ast.Symbol
	switch fn.Kind {
	case ast.KindFunctionDeclaration:
		symbol = fn.Symbol()
	case ast.KindFunctionExpression, ast.KindArrowFunction:
		outer := utils.OutermostTransparentExpression(fn)
		if ast.IsVariableDeclaration(outer.Parent) {
			symbol = outer.Parent.Symbol()
		}
	}
	if symbol == nil || slices.ContainsFunc(tracker.ctx.Refs.References(param.Symbol()), utils.IsWriteReference) {
		return false
	}
	params := fn.Parameters()
	if ast.IsThisParameter(params[0]) {
		params = params[1:]
	}
	index := slices.Index(params, param)
	if index < 0 {
		return false
	}
	refs := tracker.ctx.Refs.References(symbol)
	for _, ref := range refs {
		if !utils.IsCallee(ref) {
			return false
		}
		inv := tracker.arguments(utils.OutermostTransparentExpression(ref).Parent)
		arg := inv.argument(index)
		if inv.uncertain || arg == nil {
			return false
		}
		name, known := tracker.propertyNames().EvalToString(arg)
		if !known || name == "constructor" || name == "__proto__" {
			return false
		}
	}
	return len(refs) != 0
}

func (tracker *Tracker) memberReceiver(value *Trace) *Trace {
	if tracker.writes != nil {
		if target := tracker.writes.computedLinks[value]; target != nil {
			return target
		}
	}
	return value
}

// Multiple possible keys can reach the same expression. Writes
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
	if tracker.writes != nil && value.Write != nil && (!known || value.Properties[name] == nil) {
		tracker.writes.inherited.Add(value)
	}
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
	tracker.writes.inherited.Add(value)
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
		stores:  make(map[*ast.Node][]*ast.Node),
		lookups: make(map[*ast.Node]propertyKey),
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
		writes.mutations.lookups[inv.call] = propertyKey{name: "__proto__", known: true}
		writes.mutations.record(inv.call, resolvedCall)
	})
	object.Properties["getPrototypeOf"] = getPrototypeOf
	reflect.Properties["getPrototypeOf"] = getPrototypeOf
	reflect.Properties["get"] = tracker.callable("get", func(inv invocation) {
		index := &writes.mutations
		if inv.uncertain {
			index.lookups[inv.call] = propertyKey{}
			index.record(inv.call, unknownCall)
			return
		}
		index.record(inv.call, resolvedCall)
		if key := inv.argument(1); key != nil {
			index.lookups[inv.call] = tracker.prototypeKey(key)
			index.propertyKeys.Add(key)
		}
		// A read can expose a member of the target or run a getter
		// with the supplied receiver as this.
		for _, pos := range []int{0, 2} {
			if obj := inv.argument(pos); obj != nil {
				index.targets[obj] = append(index.targets[obj], mutation{uncertain: true})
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
				if !copied {
					index.stores[value] = append(index.stores[value], dest)
				}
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
	if value.Write == nil {
		target := tracker.writes.computedLinks[value]
		if target == nil || len(tracker.mutationIndex().targets[node]) == 0 {
			return
		}
		value = target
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
	callee := utils.SkipAssertionsAndParens(call.Expression())
	if !ast.IsAccessExpression(callee) {
		return nil
	}
	name, _ := tracker.propertyNames().EvalAccessExpressionName(callee)
	switch name {
	case "push", "unshift":
		dest := utils.AccessExpressionObject(callee)
		if tracker.writes.containers.HasBuiltinArrayMethods(dest) {
			return dest
		}
	}
	return nil
}

func (tracker *Tracker) trackStore(container *ast.Node, value *Trace) {
	init, _ := tracker.writes.containers.ResolveContainerInitializer(container)
	if init == nil || !ast.IsArrayLiteralExpression(init) && !ast.IsObjectLiteralExpression(init) {
		value.Write()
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
