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
	projected  collections.Set[callSite]
	global     *Trace
	prototype  *Trace
	containers *staticeval.StaticStringEvaluator
	members    map[member]memberUse
	keyLinks   map[*ast.Node]prototypeLinks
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

// An unresolved property can expose either link. Only a known unrelated
// key rules out both, including when the result leaves the current scope.
type prototypeLinks uint8

const (
	constructorLink prototypeLinks = 1 << iota
	protoLink
	bothLinks = constructorLink | protoLink
)

func linksForKey(value any, known bool) prototypeLinks {
	// Objects can supply arbitrary property names during ToPropertyKey.
	if !known || !staticeval.IsPrimitiveStaticValue(value) {
		return bothLinks
	}
	switch value {
	case "constructor":
		return constructorLink
	case "__proto__":
		return protoLink
	}
	return 0
}

type mutationIndex struct {
	usesSpread   bool
	targets      map[*ast.Node][]mutation
	calls        map[*ast.Node]callUse
	lists        collections.Set[*ast.Node]
	stores       map[*ast.Node][]*ast.Node
	lookups      map[*ast.Node]prototypeLinks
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
// same walk that checks their targets, including the methods on Object and
// Reflect and the iterator used by array spreads.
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
			// Replacing a constructor can also replace its methods. An
			// escaped constructor exposes its prototype independently.
			if len(names) != 0 {
				replaced = true
			}
			if proto := properties["prototype"]; proto != nil {
				proto.Write()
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

	// Even a literal spread depends on Array.prototype. Follow the same
	// aliases and escapes as other prototypes, including a returned prototype.
	iteratorChanged := false
	arrayPrototype := &Trace{Write: func() { iteratorChanged = true }}
	protect("Array", map[string]*Trace{"prototype": arrayPrototype}, nil)
	arrayPrototype.Properties = map[string]*Trace{"constructor": globals["Array"]}
	prototype.Properties = map[string]*Trace{"constructor": globals["Object"]}
	tracker.writes.global = &Trace{Properties: globals, Write: globalObject.Write}
	// A spread also calls %ArrayIteratorPrototype%.next. Unlike
	// Array.prototype, that prototype has no global constructor binding.
	iteratorPrototype := &Trace{Write: arrayPrototype.Write, Properties: map[string]*Trace{
		"next": {Write: arrayPrototype.Write},
	}}
	tracker.trackGlobalReceivers(iteratorPrototype)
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
	index := &tracker.writes.mutations
	if replaced && len(index.calls) != 0 || iteratorChanged && index.usesSpread {
		globalObject.Write()
	}
}

// The receiver of a prototype read can come from any expression, including
// a call, an iterator or a nested container. Start at the read so only the
// uses of the exposed constructor or prototype need to be followed.
func (tracker *Tracker) trackGlobalReceivers(iteratorPrototype *Trace) {
	global := tracker.writes.global
	globals := global.Properties
	links := map[prototypeLinks][]*Trace{protoLink: {iteratorPrototype}}
	for _, root := range globals {
		if proto := root.Properties["prototype"]; proto != nil {
			links[constructorLink] = append(links[constructorLink], root)
			links[protoLink] = append(links[protoLink], proto)
		}
	}
	links[bothLinks] = slices.Concat(links[constructorLink], links[protoLink])
	read := func(node *ast.Node, key prototypeLinks) {
		for _, link := range links[key] {
			tracker.trackProjection(node, link)
		}
	}

	// A lookup function can expose any watched prototype if it escapes,
	// for example when used as a callback. The invocation index supplies
	// the effective key for stable aliases, including bound and applied calls.
	lookup := func(fallback prototypeLinks) *Trace {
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
	getPrototypeOf := lookup(protoLink)
	globals["Object"].Properties["getPrototypeOf"] = getPrototypeOf
	globals["Reflect"].Properties["getPrototypeOf"] = getPrototypeOf
	globals["Reflect"].Properties["get"] = lookup(bothLinks)
	tracker.trackGlobals(global)
	sourceType := tracker.ctx.LanguageOptions.EffectiveSourceType()
	script := sourceType == "script"
	if script {
		tracker.trackScriptVars(global)
	}

	utils.VisitDescendants(tracker.ctx.SourceFile.AsNode(), func(node *ast.Node) bool {
		switch node.Kind {
		case ast.KindFunctionDeclaration:
			// Annex B also gives block functions in a non-strict script a
			// var binding in the surrounding variable environment.
			if script && node.Name() != nil && node.Body() != nil &&
				(ast.IsSourceFile(node.Parent) || ast.GetContainingFunction(node) == nil &&
					!utils.IsInStrictModeWithSourceType(node, tracker.ctx.SourceFile, sourceType)) {
				tracker.recordMember(global, node.Name().Text(), true, memberWritten)
			}
		case ast.KindThisKeyword:
			if sourceType != "module" && tracker.mayBeGlobalThis(node, sourceType) {
				tracker.TrackExpression(node, global)
			}
		case ast.KindPropertyAccessExpression:
			if name, ok := utils.AccessExpressionStaticName(node); ok {
				read(node, linksForKey(name, true))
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
				var prop prototypeLinks
				if ast.IsComputedPropertyName(key) {
					prop = tracker.prototypeKey(key.Expression())
				} else {
					prop = linksForKey(tracker.staticPropertyName(key))
				}
				for _, link := range links[prop] {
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

// File locals include hoisted var bindings and exclude function locals.
func (tracker *Tracker) trackScriptVars(global *Trace) {
	for name, symbol := range tracker.ctx.SourceFile.Locals.All() {
		if symbol.Flags()&ast.SymbolFlagsFunctionScopedVariable == 0 {
			continue
		}
		for _, declaration := range symbol.Declarations() {
			decl := ast.GetRootDeclaration(declaration)
			if ast.IsVariableDeclaration(decl) && (decl.Initializer() != nil || ast.IsForInOrOfStatement(decl.Parent.Parent)) {
				tracker.recordMember(global, name, true, memberWritten)
				break
			}
		}
		// A bare var declaration preserves the existing value. Its reads and
		// assignments resolve to the binding and bypass TrackGlobal.
		if value := tracker.memberTrace(global, name, true); value != nil {
			for _, ref := range tracker.ctx.Refs.References(symbol) {
				if utils.IsWriteReference(ref) {
					tracker.recordMember(global, name, true, memberWritten)
				} else {
					tracker.TrackExpression(ref, value)
				}
			}
		}
	}
}

func (tracker *Tracker) isScriptProperty(symbol *ast.Symbol) bool {
	return tracker.ctx.LanguageOptions.EffectiveSourceType() == "script" && symbol != nil &&
		symbol.Flags()&(ast.SymbolFlagsFunctionScopedVariable|ast.SymbolFlagsFunction) != 0 &&
		tracker.ctx.IsGlobalScopeBinding(symbol, symbol.Name())
}

// In a non-strict function with simple parameters, assigning to a parameter
// can also expose the value through arguments[index].
func (tracker *Tracker) isMappedParameter(symbol *ast.Symbol) bool {
	if symbol == nil {
		return false
	}
	decl := symbol.ValueDeclaration()
	if decl == nil || !ast.IsParameterDeclaration(decl) {
		return false
	}
	fn := decl.Parent
	return !ast.IsArrowFunction(fn) &&
		!utils.IsInStrictModeWithSourceType(decl, tracker.ctx.SourceFile, tracker.ctx.LanguageOptions.EffectiveSourceType()) &&
		utils.IsSimpleParameterList(fn.Parameters())
}

// Top-level this in a script is global even under "use strict". Arrows
// inherit their surrounding receiver. An unbound call to a non-strict
// function also supplies the global object, even for a detached method.
func (tracker *Tracker) mayBeGlobalThis(node *ast.Node, sourceType string) bool {
	fn := ast.GetThisContainer(node, false, false)
	if ast.IsSourceFile(fn) {
		return sourceType == "script"
	}
	if !ast.IsFunctionLikeDeclaration(fn) || fn.Body() == nil ||
		utils.IsInStrictModeWithSourceType(fn.Body(), tracker.ctx.SourceFile, sourceType) {
		return false
	}
	object := utils.OutermostTransparentExpression(fn).Parent
	if ast.IsPropertyAssignment(object) {
		object = object.Parent
	}
	return !ast.IsObjectLiteralExpression(object) || !tracker.onlyUsedAsReceiver(object)
}

// A method called directly on its object keeps that receiver. Extracting a
// method or passing the object elsewhere loses this guarantee.
func (tracker *Tracker) onlyUsedAsReceiver(object *ast.Node) bool {
	direct := func(node *ast.Node) bool {
		node = utils.OutermostTransparentExpression(node)
		base, _ := utils.MemberExpressionParts(node.Parent)
		return base == node && isMethodCall(node.Parent)
	}
	decl := utils.OutermostTransparentExpression(object).Parent
	if !ast.IsVariableDeclaration(decl) || !ast.IsIdentifier(decl.Name()) {
		return direct(object)
	}
	if tracker.isScriptProperty(decl.Symbol()) {
		return false
	}
	for _, ref := range tracker.ctx.Refs.References(decl.Symbol()) {
		if !direct(ref) {
			return false
		}
	}
	return true
}

func (tracker *Tracker) prototypeKey(expr *ast.Node) prototypeLinks {
	if value, known := tracker.propertyNames().EvalValue(expr); known {
		return linksForKey(value, true)
	}

	// A parameter or its stable alias can still be a known index at every
	// call. Unresolved bindings retain both links, even across escapes.
	expr = utils.SkipAssertionsAndParens(expr)
	if !ast.IsIdentifier(expr) {
		return bothLinks
	}
	symbol := tracker.ctx.Refs.ResolveInFile(expr)
	if symbol == nil || len(symbol.Declarations()) != 1 || utils.CrossesWithScope(expr, symbol) {
		return bothLinks
	}
	decl := symbol.Declarations()[0]
	keys := tracker.writes.keyLinks
	if result, ok := keys[decl]; ok {
		return result
	}
	if keys == nil {
		keys = make(map[*ast.Node]prototypeLinks)
		tracker.writes.keyLinks = keys
	}
	keys[decl] = bothLinks // A cycle cannot prove a key safe.
	if ast.IsParameterDeclaration(decl) {
		keys[decl] = tracker.parameterLinks(decl)
	} else if init, ok := tracker.writes.containers.ResolveIdentifierInitializer(expr); ok {
		keys[decl] = tracker.prototypeKey(init)
	}
	return keys[decl]
}

// Only reason about arguments and discarded results when every reference
// to the function is a direct call. Global and exported bindings can also
// be reached as properties, and non-strict functions can use arguments
// to change a parameter or call themselves.
func (tracker *Tracker) everyLocalCall(fn *ast.Node, check func(*ast.Node) bool) bool {
	decl := fn
	if ast.IsFunctionExpression(fn) || ast.IsArrowFunction(fn) {
		decl = utils.OutermostTransparentExpression(fn).Parent
		if !ast.IsVariableDeclaration(decl) || !ast.IsIdentifier(decl.Name()) {
			return false
		}
	} else if !ast.IsFunctionDeclaration(fn) {
		return false
	}
	ctx := tracker.ctx
	if decl.Name() == nil || ast.GetCombinedModifierFlags(decl)&ast.ModifierFlagsExport != 0 ||
		!ctx.Refs.HasNonGlobalProgramScope() && ctx.SourceFile.Locals.Get(decl.Name().Text()) == decl.Symbol() {
		return false
	}
	if fn.Body() == nil || !ast.IsArrowFunction(fn) && !utils.IsInStrictModeWithSourceType(fn.Body(), ctx.SourceFile, ctx.LanguageOptions.EffectiveSourceType()) {
		return false
	}
	refs := ctx.Refs.References(decl.Symbol())
	// A named expression can call itself through a separate inner binding.
	if ast.IsFunctionExpression(fn) && fn.Name() != nil {
		refs = slices.Concat(refs, ctx.Refs.References(fn.Symbol()))
	}
	for _, ref := range refs {
		if !utils.IsCallee(ref) || !check(utils.OutermostTransparentExpression(ref).Parent) {
			return false
		}
	}
	return len(refs) != 0
}

func (tracker *Tracker) parameterLinks(param *ast.Node) prototypeLinks {
	if utils.IsRestParameterDeclaration(param) || slices.ContainsFunc(tracker.ctx.Refs.References(param.Symbol()), utils.IsWriteReference) {
		return bothLinks
	}
	params := param.Parent.Parameters()
	if ast.IsThisParameter(params[0]) {
		params = params[1:]
	}
	index := slices.Index(params, param)
	if index < 0 {
		return bothLinks
	}
	var links prototypeLinks
	if !tracker.everyLocalCall(param.Parent, func(call *ast.Node) bool {
		inv := tracker.arguments(call)
		if inv.uncertain {
			return false
		}
		links |= tracker.argumentLinks(inv.argument(index), param.Initializer())
		return links != bothLinks
	}) {
		return bothLinks
	}
	return links
}

// Defaults apply to missing arguments and to the value undefined, before
// JavaScript converts a key to a string. The string "undefined" is distinct.
func (tracker *Tracker) argumentLinks(arg, fallback *ast.Node) prototypeLinks {
	value := staticeval.StaticUndefinedValue()
	if arg != nil {
		var ok bool
		value, ok = tracker.propertyNames().EvalValue(arg)
		if !ok {
			return bothLinks
		}
	}
	if value == staticeval.StaticUndefinedValue() && fallback != nil {
		return linksForKey(tracker.propertyNames().EvalValue(fallback))
	}
	return linksForKey(value, true)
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
func (tracker *Tracker) escapesReceiver(node *ast.Node, value *Trace) bool {
	parent := node.Parent
	switch parent.Kind {
	case ast.KindBinaryExpression:
		// The right operand's Symbol.hasInstance receives the left operand.
		return ast.IsInstanceOfExpression(parent) && parent.AsBinaryExpression().Left == node
	case ast.KindWithStatement:
		// Bare identifiers in the body can read and write this object's properties.
		return parent.AsWithStatement().Expression == node
	case ast.KindTemplateSpan:
		return parent.Parent.Parent.Kind == ast.KindTaggedTemplateExpression
	case ast.KindReturnStatement, ast.KindArrowFunction:
		fn := utils.GetParentFunctionNode(node)
		if fn == nil || ast.GetFunctionFlags(fn)&(ast.FunctionFlagsAsync|ast.FunctionFlagsGenerator) != 0 {
			return true
		}
		// All returns of this value have the same set of consumers.
		if !tracker.writes.projected.AddIfAbsent(callSite{fn, value}) {
			return false
		}
		return !tracker.everyLocalCall(fn, func(call *ast.Node) bool {
			return ast.IsExpressionStatement(utils.OutermostTransparentExpression(call).Parent)
		})
	case ast.KindThrowStatement,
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

func (tracker *Tracker) recordMethodCall(value *Trace, name string, known bool, member *ast.Node) {
	tracker.recordMember(value, name, known, memberCalled)
	// Object.prototype.valueOf returns its receiver. Only a direct method
	// call keeps that receiver when the function is read through a member.
	if known && name == "valueOf" {
		tracker.trackProjection(utils.OutermostTransparentExpression(member).Parent, value)
	}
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
		stores:  make(map[*ast.Node][]*ast.Node),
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
			if method == "set" && len(inv.args) >= 3 {
				// A setter on the target receives the value as its argument
				// and the optional receiver as this. It can mutate either.
				m.uncertain = !tracker.hasPlainSetTarget(inv)
				if m.uncertain {
					index.targets[inv.args[2]] = append(index.targets[inv.args[2]], m)
				}
				if receiver := inv.argument(3); receiver != nil {
					index.targets[receiver] = append(index.targets[receiver], m)
				}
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
	if !unchanged {
		return false
	}
	// ArraySetLength coerces the value, even when the array is supplied
	// separately as the receiver of a write to an ordinary object.
	if ast.IsArrayLiteralExpression(target) || len(inv.args) >= 4 {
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
	// An unresolved assignment can create or update a global property.
	// A with setter can receive the value even for a previously seen binding.
	if key == (variableKey{}) || utils.CrossesWithScope(identifier, key.symbol) {
		if value.Write != nil {
			value.Write()
		}
		return
	}
	binding := writeBinding{key, value, kind}
	if tracker.writes.seen[binding] {
		return
	}
	tracker.writes.seen[binding] = true
	// Property reads through the global object or arguments are absent
	// from the binding's reference list.
	if value.Write != nil && (tracker.isScriptProperty(key.symbol) || tracker.isMappedParameter(key.symbol)) {
		value.Write()
		return
	}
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
					if target.uncertain {
						value.Write()
						return
					}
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
