package staticeval

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/utils"
)

const staticCallEscapeFlags = staticReferencePropertyMutation | staticReferenceNestedMutation | staticReferenceCallEscape

// Share expression results only while the mutation facts remain unchanged.
// This avoids repeatedly evaluating long call chains during the reference scan,
// without letting its partial facts or values escape into ordinary evaluation.
func (staticEvaluator *StaticStringEvaluator) invalidateMutationValues() {
	if staticEvaluator.evaluation != nil {
		staticEvaluator.evaluation.values = make(map[*ast.Node]staticEvalResult)
		staticEvaluator.evaluation.optionalShortCircuits = make(map[*ast.Node]bool)
	}
}

func isEscapeSite(node *ast.Node) bool {
	return ast.IsCallOrNewExpression(node) || ast.IsTaggedTemplateExpression(node) ||
		ast.IsInstanceOfExpression(node) || ast.IsWithStatement(node) ||
		node.Flags&ast.NodeFlagsInWithStatement != 0 && (ast.IsAssignmentExpression(node, false) ||
			node.Kind == ast.KindForOfStatement ||
			ast.IsVariableDeclaration(node) && node.Initializer() != nil && node.Parent.Flags&ast.NodeFlagsBlockScoped == 0)
}

// markForOfWithTargetEscapes walks a non-declaring `for...of` target bottom-up,
// marking each enclosing default initializer at most once when any target leaf
// inside it crosses a `with` scope.
func (staticEvaluator *StaticStringEvaluator) markForOfWithTargetEscapes(target *ast.Node) bool {
	target = utils.SkipAssertionsAndParens(target)
	if target == nil {
		return false
	}
	switch target.Kind {
	case ast.KindIdentifier:
		return utils.CrossesWithScope(target, staticEvaluator.referenceSymbol(target))
	case ast.KindPropertyAccessExpression, ast.KindElementAccessExpression:
		root := utils.AccessExpressionObject(target)
		for root != nil {
			root = utils.SkipAssertionsAndParens(root)
			if root == nil || !ast.IsAccessExpression(root) {
				break
			}
			root = utils.AccessExpressionObject(root)
		}
		return root != nil && ast.IsIdentifier(root) &&
			utils.CrossesWithScope(root, staticEvaluator.referenceSymbol(root))
	case ast.KindBinaryExpression:
		binary := target.AsBinaryExpression()
		if binary != nil && binary.OperatorToken != nil && binary.OperatorToken.Kind == ast.KindEqualsToken {
			if staticEvaluator.markForOfWithTargetEscapes(binary.Left) {
				staticEvaluator.markReference(binary.Right, staticCallEscapeFlags)
				return true
			}
		}
	case ast.KindShorthandPropertyAssignment:
		shorthand := target.AsShorthandPropertyAssignment()
		if shorthand != nil && shorthand.Name() != nil &&
			utils.CrossesWithScope(shorthand.Name(), staticEvaluator.referenceSymbol(shorthand.Name())) {
			staticEvaluator.markReference(shorthand.ObjectAssignmentInitializer, staticCallEscapeFlags)
			return true
		}
	case ast.KindPropertyAssignment:
		if pa := target.AsPropertyAssignment(); pa != nil {
			return staticEvaluator.markForOfWithTargetEscapes(pa.Initializer)
		}
	case ast.KindArrayLiteralExpression:
		if arr := target.AsArrayLiteralExpression(); arr != nil && arr.Elements != nil {
			crossed := false
			for _, elem := range arr.Elements.Nodes {
				if elem.Kind == ast.KindSpreadElement {
					elem = elem.Expression()
				}
				if staticEvaluator.markForOfWithTargetEscapes(elem) {
					crossed = true
				}
			}
			return crossed
		}
	case ast.KindObjectLiteralExpression:
		if obj := target.AsObjectLiteralExpression(); obj != nil && obj.Properties != nil {
			crossed := false
			for _, prop := range obj.Properties.Nodes {
				if prop.Kind == ast.KindSpreadAssignment {
					prop = prop.Expression()
				}
				if staticEvaluator.markForOfWithTargetEscapes(prop) {
					crossed = true
				}
			}
			return crossed
		}
	}
	return false
}

// markForOfWithBindingEscapes walks a `var` `for...of` binding pattern
// bottom-up so each `BindingElement` default is marked at most once.
func (staticEvaluator *StaticStringEvaluator) markForOfWithBindingEscapes(node *ast.Node) bool {
	if node == nil {
		return false
	}
	switch node.Kind {
	case ast.KindIdentifier:
		return utils.CrossesWithScope(node, staticEvaluator.bindingNameSymbol(node))
	case ast.KindBindingElement:
		element := node.AsBindingElement()
		if staticEvaluator.markForOfWithBindingEscapes(element.Name()) {
			if element.Initializer != nil {
				staticEvaluator.markReference(element.Initializer, staticCallEscapeFlags)
			}
			return true
		}
	case ast.KindObjectBindingPattern, ast.KindArrayBindingPattern:
		crossed := false
		for _, elem := range node.Elements() {
			if staticEvaluator.markForOfWithBindingEscapes(elem) {
				crossed = true
			}
		}
		return crossed
	}
	return false
}

// Unknown calls may retain and mutate the receiver and every reference passed
// to them. No function-body execution is needed: invalidate reachable values
// while retaining primitive bindings and operations already proven static.
func (staticEvaluator *StaticStringEvaluator) markCallEscapes(node *ast.Node) {
	switch node.Kind {
	case ast.KindWithStatement:
		staticEvaluator.markReference(node.AsWithStatement().Expression, staticCallEscapeFlags)
		return
	case ast.KindForOfStatement:
		forOf := node.AsForInOrOfStatement()
		if forOf == nil || forOf.Initializer == nil || forOf.Expression == nil {
			return
		}
		crossed := false
		if forOf.Initializer.Kind == ast.KindVariableDeclarationList {
			if forOf.Initializer.Flags&ast.NodeFlagsBlockScoped == 0 {
				if declList := forOf.Initializer.AsVariableDeclarationList(); declList != nil && declList.Declarations != nil {
					for _, decl := range declList.Declarations.Nodes {
						if staticEvaluator.markForOfWithBindingEscapes(decl.Name()) {
							crossed = true
						}
					}
				}
			}
		} else {
			crossed = staticEvaluator.markForOfWithTargetEscapes(forOf.Initializer)
		}
		if crossed {
			staticEvaluator.markIterableReferences(forOf.Expression, staticCallEscapeFlags)
		}
		return
	case ast.KindVariableDeclaration:
		// A var initializer assigns by name and can invoke a with setter.
		utils.CollectBindingNames(node.Name(), func(id *ast.Node, _ string) {
			if utils.CrossesWithScope(id, utils.BindingNameSymbol(id)) {
				staticEvaluator.markReference(node.Initializer(), staticCallEscapeFlags)
			}
		})
		return
	case ast.KindBinaryExpression:
		binary := node.AsBinaryExpression()
		if ast.IsInstanceOfExpression(node) {
			// right[Symbol.hasInstance](left) can modify either operand.
			staticEvaluator.markReference(binary.Left, staticCallEscapeFlags)
			staticEvaluator.markReference(binary.Right, staticCallEscapeFlags|staticReferenceCallReceiver)
			return
		}
		checkSetter := func(id *ast.Node) {
			if utils.CrossesWithScope(id, staticEvaluator.referenceSymbol(id)) {
				staticEvaluator.markReference(binary.Right, staticCallEscapeFlags)
			}
		}
		if ast.IsDestructuringAssignment(node) {
			utils.VisitDestructuringIdentifiers(binary.Left, checkSetter)
		} else if id := utils.SkipAssertionsAndParens(binary.Left); ast.IsIdentifier(id) {
			checkSetter(id)
		}
		return
	}
	if result := staticEvaluator.evalValue(node); result.ok {
		if node.Kind == ast.KindCallExpression {
			if _, isRegExp := result.value.(*staticRegExpNode); isRegExp {
				if builtin, name := staticEvaluator.objectMethod(node.Expression()); builtin == "Object" && name == "freeze" {
					staticEvaluator.markMutationArgument(node.Arguments(), 0)
				}
			}
		}
		return
	}
	if node.Kind == ast.KindTaggedTemplateExpression {
		tagged := node.AsTaggedTemplateExpression()
		staticEvaluator.markCallReceiver(tagged.Tag, staticCallEscapeFlags|staticReferenceCallReceiver)
		if tagged.Template.Kind == ast.KindTemplateExpression {
			for _, span := range tagged.Template.AsTemplateExpression().TemplateSpans.Nodes {
				staticEvaluator.markReference(span.AsTemplateSpan().Expression, staticCallEscapeFlags)
			}
		}
		return
	}
	callee := utils.SkipAssertionsAndParens(node.Expression())
	if node.Kind == ast.KindCallExpression && (staticEvaluator.isKnownObjectOperation(node, callee) ||
		staticEvaluator.isStaticArraySlice(node, callee) ||
		staticEvaluator.isEmptyFunctionCall(callee, make(map[*ast.Symbol]bool))) {
		return
	}
	if node.Kind == ast.KindNewExpression && staticEvaluator.isSafeRegExpConstructorCall(node) {
		return
	}
	staticEvaluator.markCallReceiver(callee, staticCallEscapeFlags|staticReferenceCallReceiver)
	for _, argument := range node.Arguments() {
		if ast.IsSpreadElement(argument) {
			staticEvaluator.markCopiedReferences(argument.Expression(), staticCallEscapeFlags)
		} else {
			staticEvaluator.markReference(argument, staticCallEscapeFlags)
		}
	}
}

func (staticEvaluator *StaticStringEvaluator) markCallReceiver(callee *ast.Node, flag staticReferenceFlags) {
	callee = utils.SkipAssertionsAndParens(callee)
	if ast.IsAccessExpression(callee) {
		staticEvaluator.markReference(utils.AccessExpressionObject(callee), flag)
	} else {
		staticEvaluator.markReference(callee, flag)
	}
}

func (staticEvaluator *StaticStringEvaluator) isSafeRegExpConstructorCall(node *ast.Node) bool {
	if !staticEvaluator.isBuiltinIdentifier(utils.ESTreeCallCallee(node.Expression()), "RegExp") {
		return false
	}
	for index, argument := range node.Arguments() {
		if ast.IsSpreadElement(argument) {
			return false
		}
		value := staticEvaluator.evalValue(argument)
		_, isRegExp := value.value.(*staticRegExpNode)
		if !value.ok || (!IsPrimitiveStaticValue(value.value) && (index != 0 || !isRegExp)) {
			return false
		}
	}
	return true
}

func (staticEvaluator *StaticStringEvaluator) isStaticArraySlice(call, callee *ast.Node) bool {
	if !ast.IsAccessExpression(callee) {
		return false
	}
	name, known := staticEvaluator.evalAccessExpressionKey(callee)
	if !known || name != "slice" || staticEvaluator.arrayPrototypeMutated {
		return false
	}
	value := staticEvaluator.evalValue(utils.AccessExpressionObject(callee))
	if _, array := value.value.(*staticArrayValue); !value.ok || !array {
		return false
	}
	for _, argument := range call.Arguments() {
		value := staticEvaluator.evalValue(argument)
		if ast.IsSpreadElement(argument) || !value.ok || !IsPrimitiveStaticValue(value.value) {
			return false
		}
	}
	return true
}

// Resolve aliases to the actual built-in before recording a store or
// restricting a call's mutations to its target.
func (staticEvaluator *StaticStringEvaluator) objectMethod(callee *ast.Node) (builtin, name string) {
	callee = ast.SkipOuterExpressions(callee, ast.OEKParentheses|ast.OEKAssertions|ast.OEKExpressionsWithTypeArguments)
	for _, builtin := range []string{"Object", "Reflect"} {
		if name, ok := staticEvaluator.builtinMethodName(callee, builtin); ok {
			return builtin, name
		}
	}
	return "", ""
}

func isBuiltinTransferOperation(builtin, name string) bool {
	switch name {
	case "defineProperty", "setPrototypeOf":
		return builtin == "Object" || builtin == "Reflect"
	case "defineProperties", "assign":
		return builtin == "Object"
	case "set":
		return builtin == "Reflect"
	}
	return false
}

func (staticEvaluator *StaticStringEvaluator) recordBuiltinTransfers(call *ast.Node) {
	args := call.Arguments()
	if len(args) < 2 || ast.IsSpreadElement(args[0]) {
		return
	}
	builtin, name := staticEvaluator.objectMethod(call.Expression())
	if !isBuiltinTransferOperation(builtin, name) {
		return
	}
	VisitBuiltinTransfers(name, args, func(target, value *ast.Node, copied bool) {
		staticEvaluator.recordStoredReferences(target, value, call, copied)
	})
}

// Retain the existing target-only mutation policy for these known operations.
// Aliases must resolve to the actual built-in, not just a matching method name.
func (staticEvaluator *StaticStringEvaluator) isKnownObjectOperation(call, callee *ast.Node) bool {
	builtin, name := staticEvaluator.objectMethod(callee)
	if builtin == "" {
		return false
	}
	if builtin == "Object" && objectPassThroughMethods[name] {
		if name == "freeze" && len(call.Arguments()) > 0 {
			arg := call.Arguments()[0]
			if ast.IsSpreadElement(arg) || !staticEvaluator.isNonRegExpFreezeTarget(arg) {
				staticEvaluator.markMutationArgument(call.Arguments(), 0)
			}
		}
		return true
	}
	if !isBuiltinTransferOperation(builtin, name) && (builtin != "Reflect" || name != "deleteProperty") {
		return false
	}
	staticEvaluator.markMutationArgument(call.Arguments(), 0)
	if builtin == "Reflect" && name == "set" {
		staticEvaluator.markMutationArgument(call.Arguments(), 3)
	}
	return true
}

// Preserve the existing empty-function case without assuming a method is pure
// merely because its name or TypeScript signature resembles a built-in.
func (staticEvaluator *StaticStringEvaluator) isEmptyFunctionCall(node *ast.Node, visiting map[*ast.Symbol]bool) bool {
	node = utils.SkipAssertionsAndParens(node)
	if node == nil {
		return false
	}
	if ast.IsIdentifier(node) {
		symbol := staticEvaluator.readSymbol(node)
		if symbol == nil || visiting[symbol] || len(symbol.Declarations()) != 1 || staticEvaluator.hasWrites(symbol) {
			return false
		}
		decl := symbol.Declarations()[0]
		if isMutableNamespaceDeclaration(decl) ||
			staticEvaluator.isShadowedByExternalNamespace(node, decl, symbol) ||
			staticEvaluator.isShadowedByDirectEval(node, decl) {
			return false
		}
		visiting[symbol] = true
		defer delete(visiting, symbol)
		if decl.Kind == ast.KindVariableDeclaration {
			return staticEvaluator.isEmptyFunctionCall(decl.AsVariableDeclaration().Initializer, visiting)
		}
		node = decl
	}
	if ast.IsAccessExpression(node) {
		name, known := staticEvaluator.evalAccessExpressionKey(node)
		object := utils.SkipAssertionsAndParens(utils.AccessExpressionObject(node))
		if !known {
			return false
		}
		for ast.IsIdentifier(object) {
			initializer, symbol, known := staticEvaluator.resolveIdentifierInitializer(object)
			if !known || visiting[symbol] || staticEvaluator.hasPropertyMutation(symbol) ||
				isMutableNamespaceDeclaration(symbol.Declarations()[0]) {
				return false
			}
			visiting[symbol] = true
			object = utils.SkipAssertionsAndParens(initializer)
		}
		if object == nil || object.Kind != ast.KindObjectLiteralExpression {
			return false
		}
		// Duplicate keys and spreads can replace the method at runtime.
		var method *ast.Node
		for _, property := range object.AsObjectLiteralExpression().Properties.Nodes {
			key, known := staticEvaluator.EvalPropertyName(property.Name())
			if !known || property.Kind == ast.KindSpreadAssignment {
				return false
			}
			if key == name {
				if method != nil {
					return false
				}
				method = property
				if property.Kind == ast.KindPropertyAssignment {
					method = utils.SkipAssertionsAndParens(property.AsPropertyAssignment().Initializer)
				}
			}
		}
		return staticEvaluator.isEmptyFunctionCall(method, visiting)
	}
	switch node.Kind {
	case ast.KindFunctionDeclaration, ast.KindFunctionExpression, ast.KindArrowFunction, ast.KindMethodDeclaration:
		body := node.Body()
		if body == nil || body.Kind != ast.KindBlock || len(body.AsBlock().Statements.Nodes) != 0 {
			return false
		}
		for _, parameter := range node.Parameters() {
			p := parameter.AsParameterDeclaration()
			if !ast.IsIdentifier(p.Name()) || p.Initializer != nil || len(parameter.Decorators()) != 0 {
				return false
			}
		}
		return true
	}
	return false
}

func (staticEvaluator *StaticStringEvaluator) isNonRegExpFreezeTarget(node *ast.Node) bool {
	var seen map[*ast.Symbol]bool
	for {
		node = utils.SkipAssertionsAndParens(node)
		if node == nil {
			return false
		}
		switch node.Kind {
		case ast.KindObjectLiteralExpression, ast.KindArrayLiteralExpression:
			return true
		}
		if value := staticEvaluator.evalValue(node); value.ok {
			_, isRegExp := value.value.(*staticRegExpNode)
			return !isRegExp
		}
		if !ast.IsIdentifier(node) {
			return false
		}
		init, symbol, ok := staticEvaluator.resolveIdentifierInitializer(node)
		if !ok || seen[symbol] {
			return false
		}
		if seen == nil {
			seen = make(map[*ast.Symbol]bool)
		}
		seen[symbol] = true
		node = init
	}
}

// markDirectEvalEscapes propagates mutations from direct eval() calls to values
// stored in or bound to declarations reachable from each eval site. It runs
// before call-escape classification so eval-mutated containers cannot be
// mistaken for immutable objects or empty-function holders.
func (staticEvaluator *StaticStringEvaluator) markDirectEvalEscapes() {
	var decls []*ast.Node
	var collect func(*ast.Node)
	collect = func(node *ast.Node) {
		if node == nil {
			return
		}
		switch node.Kind {
		case ast.KindVariableDeclaration:
			if node.Initializer() != nil || ast.IsBindingPattern(node.Name()) || forOfExpressionForDeclaration(node) != nil {
				decls = append(decls, node)
			}
		case ast.KindFunctionDeclaration, ast.KindClassDeclaration:
			decls = append(decls, node)
		}
		node.ForEachChild(func(child *ast.Node) bool { collect(child); return false })
	}
	collect(&staticEvaluator.sourceFile.Node)

	for _, evalNode := range staticEvaluator.escapeFacts.directEvalCalls {
		staticEvaluator.escapeFacts.call = evalNode
		staticEvaluator.escapeFacts.visited = make(map[*ast.Symbol]staticReferenceFlags)
		staticEvaluator.markedReferences = nil

		for symbol, transfers := range staticEvaluator.storedReferences {
			if !evalCanReachSymbol(evalNode, symbol, staticEvaluator.sourceFile) {
				continue
			}
			for _, transfer := range transfers {
				flags := staticCallEscapeFlags
				if transfer.nested || transfer.binding && ast.IsDestructuringAssignment(transfer.site) {
					flags |= staticReferenceNestedMutation
				}
				switch {
				case transfer.iterable:
					staticEvaluator.markIterableReferences(transfer.value, flags)
					staticEvaluator.markForOfAncestorDefaults(transfer.site, staticCallEscapeFlags)
				case transfer.copied:
					staticEvaluator.markCopiedReferences(transfer.value, flags)
				default:
					staticEvaluator.markReference(transfer.value, flags)
				}
			}
		}

		var seenBindings map[*ast.Node]bool
		for _, decl := range decls {
			if decl.Kind == ast.KindVariableDeclaration {
				forOfExpr := forOfExpressionForDeclaration(decl)
				init := decl.AsVariableDeclaration().Initializer
				utils.CollectBindingNames(decl.Name(), func(id *ast.Node, _ string) {
					sym := staticEvaluator.bindingNameSymbol(id)
					if sym == nil || !evalCanReachSymbol(evalNode, sym, staticEvaluator.sourceFile) {
						return
					}
					if forOfExpr != nil {
						staticEvaluator.markIterableReferences(forOfExpr, staticCallEscapeFlags)
					} else if init != nil {
						staticEvaluator.markReference(init, staticCallEscapeFlags)
					}
					for binding := id.Parent; binding != nil && binding.Kind == ast.KindBindingElement; {
						if seenBindings[binding] {
							break
						}
						if seenBindings == nil {
							seenBindings = make(map[*ast.Node]bool)
						}
						seenBindings[binding] = true
						if def := binding.AsBindingElement().Initializer; def != nil {
							staticEvaluator.markReference(def, staticCallEscapeFlags)
						}
						if binding.Parent == nil {
							break
						}
						binding = binding.Parent.Parent
					}
				})
				continue
			}
			if name := decl.Name(); name != nil && ast.IsIdentifier(name) {
				if sym := staticEvaluator.bindingNameSymbol(name); sym != nil && evalCanReachSymbol(evalNode, sym, staticEvaluator.sourceFile) {
					staticEvaluator.markReturnedReferences(decl, staticCallEscapeFlags)
				}
			}
		}
	}
}

// Shallow copies retain nested references, but never the source container or
// its primitive elements. This also keeps primitive spread arguments stable.
func (staticEvaluator *StaticStringEvaluator) hasOnlyPrimitiveChildren(node *ast.Node) bool {
	value := staticEvaluator.evalValue(node)
	if !value.ok {
		return false
	}
	switch value := value.value.(type) {
	case *staticArrayValue:
		for i := range value.length {
			if element := value.element(i); element != nil && !IsPrimitiveStaticValue(element) {
				return false
			}
		}
		return true
	case *staticObjectValue:
		if value.propertyCount > 0 && !IsPrimitiveStaticValue(value.property.value) {
			return false
		}
		for _, property := range value.extraProperties {
			if !IsPrimitiveStaticValue(property.value) {
				return false
			}
		}
		return true
	}
	return IsPrimitiveStaticValue(value.value)
}

func (staticEvaluator *StaticStringEvaluator) markCopiedReferences(node *ast.Node, flag staticReferenceFlags) {
	if flag&staticReferenceCallEscape != 0 && staticEvaluator.hasOnlyPrimitiveChildren(node) {
		return
	}
	staticEvaluator.markReference(node, flag)
}

// markIterableReferences skips marking a call-escaped `for...of` iterable only
// when iteration can yield nothing but primitives: a string primitive with an
// unmodified String.prototype, or a literal array of own primitives with an
// unmodified Array.prototype (and Object.prototype when holes are present).
// Objects are never skipped because iteration traverses prototype chains.
func (staticEvaluator *StaticStringEvaluator) markIterableReferences(node *ast.Node, flag staticReferenceFlags) {
	if flag&staticReferenceCallEscape != 0 && staticEvaluator.hasOnlyPrimitiveIterableElements(node) {
		return
	}
	staticEvaluator.markReference(node, flag)
}

func (staticEvaluator *StaticStringEvaluator) hasOnlyPrimitiveIterableElements(node *ast.Node) bool {
	value := staticEvaluator.evalValue(node)
	if !value.ok {
		return false
	}
	if staticValueIsString(value.value) {
		return !staticEvaluator.stringPrototypeMutated && !staticEvaluator.objectPrototypeMutated
	}
	array, ok := value.value.(*staticArrayValue)
	if !ok || staticEvaluator.arrayPrototypeMutated || staticEvaluator.objectPrototypeMutated {
		return false
	}
	for i := range array.length {
		if element, own := array.ownElement(i); own && !IsPrimitiveStaticValue(element) {
			return false
		}
	}
	return true
}

// Escaped callbacks and function results can expose references held in their
// closure. Follow return values, not unrelated reads or nested function bodies.
func (staticEvaluator *StaticStringEvaluator) markReturnedReferences(node *ast.Node, flag staticReferenceFlags) {
	if node == nil {
		return
	}
	flag &^= staticReferenceCallReceiver
	switch node.Kind {
	case ast.KindClassDeclaration, ast.KindClassExpression:
		for _, member := range node.Members() {
			if member.Kind == ast.KindPropertyDeclaration {
				staticEvaluator.markReference(member.AsPropertyDeclaration().Initializer, flag)
			} else {
				staticEvaluator.markReturnedReferences(member, flag)
			}
		}
		return
	case ast.KindFunctionDeclaration, ast.KindFunctionExpression, ast.KindArrowFunction, ast.KindMethodDeclaration, ast.KindGetAccessor, ast.KindConstructor:
	default:
		return
	}
	body := node.Body()
	if body == nil {
		return
	}
	if body.Kind != ast.KindBlock {
		staticEvaluator.markReference(body, flag)
		return
	}
	var visit func(*ast.Node)
	visit = func(child *ast.Node) {
		if child.Kind == ast.KindReturnStatement || child.Kind == ast.KindThrowStatement || child.Kind == ast.KindYieldExpression {
			staticEvaluator.markReference(child.Expression(), flag)
			return
		}
		if child.Kind == ast.KindBinaryExpression {
			binary := child.AsBinaryExpression()
			if ast.IsAccessExpression(utils.SkipAssertionsAndParens(binary.Left)) && ast.IsAssignmentOperator(binary.OperatorToken.Kind) {
				staticEvaluator.markReference(binary.Right, flag)
			}
		}
		if child != body && child.Body() != nil {
			return
		}
		child.ForEachChild(func(next *ast.Node) bool { visit(next); return false })
	}
	visit(body)
}

// Index references stored after an object's initializer, including writes made
// through aliases. The index is built once with the other reference facts.
func (staticEvaluator *StaticStringEvaluator) recordStoredReferences(target, value, site *ast.Node, copied bool) {
	staticEvaluator.recordStoredTransfer(target, value, site, copied, false, false)
}

func (staticEvaluator *StaticStringEvaluator) recordStoredTransfer(target, value, site *ast.Node, copied, iterable, nestedValue bool) {
	visited := make(map[*ast.Symbol]bool)
	var seenDefaults map[*ast.Node]uint8
	var visit func(*ast.Node, bool)
	visitForOfDefaults := func(leafSite *ast.Node, baseNested bool) {
		if leafSite == nil {
			return
		}
		curNested := baseNested
		prev := leafSite
		for cur := leafSite.Parent; cur != nil && cur.Kind != ast.KindForOfStatement; cur = cur.Parent {
			bit := uint8(1)
			if curNested {
				bit = 2
			}
			switch cur.Kind {
			case ast.KindBinaryExpression:
				binary := cur.AsBinaryExpression()
				if binary != nil && binary.OperatorToken != nil && binary.OperatorToken.Kind == ast.KindEqualsToken && prev == binary.Left {
					if seenDefaults[cur]&bit != 0 {
						return
					}
					if seenDefaults == nil {
						seenDefaults = make(map[*ast.Node]uint8)
					}
					seenDefaults[cur] |= bit
					visit(binary.Right, curNested)
				}
			case ast.KindBindingElement:
				if prev == cur.Name() {
					if init := cur.AsBindingElement().Initializer; init != nil {
						if seenDefaults[cur]&bit != 0 {
							return
						}
						if seenDefaults == nil {
							seenDefaults = make(map[*ast.Node]uint8)
						}
						seenDefaults[cur] |= bit
						visit(init, curNested)
					}
					curNested = true
				}
			case ast.KindArrayLiteralExpression, ast.KindObjectLiteralExpression, ast.KindPropertyAssignment,
				ast.KindArrayBindingPattern, ast.KindObjectBindingPattern:
				curNested = true
			}
			prev = cur
		}
	}
	visit = func(node *ast.Node, nested bool) {
		node = utils.SkipAssertionsAndParens(node)
		if node == nil {
			return
		}
		if ast.IsIdentifier(node) {
			symbol := staticEvaluator.referenceSymbol(node)
			if symbol == nil || visited[symbol] {
				return
			}
			visited[symbol] = true
			if staticEvaluator.storedReferences == nil {
				staticEvaluator.storedReferences = make(map[*ast.Symbol][]staticReferenceTransfer)
			}
			staticEvaluator.storedReferences[symbol] = append(staticEvaluator.storedReferences[symbol], staticReferenceTransfer{
				value:    value,
				site:     site,
				copied:   copied,
				nested:   nestedValue,
				iterable: iterable,
			})
			latest := staticEvaluator.latestBindingAt(symbol, site)
			for _, transfer := range staticEvaluator.storedReferences[symbol] {
				if transfer.binding && transferAvailableAt(transfer, site) && (latest == nil || transfer.site.End() >= latest.End()) {
					visit(transfer.value, nested || transfer.nested || ast.IsDestructuringAssignment(transfer.site))
					if transfer.iterable {
						visitForOfDefaults(transfer.site, nested)
					}
				}
			}
			if latest != nil {
				return
			}
			if len(symbol.Declarations()) == 1 {
				declaration := symbol.Declarations()[0]
				switch declaration.Kind {
				case ast.KindVariableDeclaration:
					if forOfExpr := forOfExpressionForDeclaration(declaration); forOfExpr != nil {
						visit(forOfExpr, true)
					} else {
						visit(declaration.AsVariableDeclaration().Initializer, nested)
					}
				case ast.KindBindingElement:
					for binding := declaration; binding.Kind == ast.KindBindingElement; binding = binding.Parent.Parent {
						element := binding.AsBindingElement()
						if element.DotDotDotToken != nil && !nested {
							return
						}
						visit(element.Initializer, nested)
						nested = true
					}
					if root := utils.EnclosingVariableDeclarationOfBindingElement(declaration); root != nil {
						if forOfExpr := forOfExpressionForDeclaration(root); forOfExpr != nil {
							visit(forOfExpr, true)
						} else {
							visit(root.AsVariableDeclaration().Initializer, true)
						}
					}
				}
			}
			return
		}
		switch node.Kind {
		case ast.KindPropertyAccessExpression, ast.KindElementAccessExpression:
			visit(utils.AccessExpressionObject(node), true)
		case ast.KindConditionalExpression:
			visit(node.AsConditionalExpression().WhenTrue, nested)
			visit(node.AsConditionalExpression().WhenFalse, nested)
		case ast.KindBinaryExpression:
			binary := node.AsBinaryExpression()
			switch binary.OperatorToken.Kind {
			case ast.KindCommaToken, ast.KindEqualsToken:
				visit(binary.Right, nested)
			case ast.KindAmpersandAmpersandToken, ast.KindBarBarToken, ast.KindQuestionQuestionToken:
				visit(binary.Left, nested)
				visit(binary.Right, nested)
			}
		case ast.KindObjectLiteralExpression:
			if nested {
				for _, property := range node.AsObjectLiteralExpression().Properties.Nodes {
					switch property.Kind {
					case ast.KindPropertyAssignment:
						visit(property.AsPropertyAssignment().Initializer, true)
					case ast.KindShorthandPropertyAssignment:
						visit(property.Name(), true)
					}
				}
			}
		case ast.KindArrayLiteralExpression:
			if nested {
				for _, element := range node.AsArrayLiteralExpression().Elements.Nodes {
					visit(element, true)
				}
			}
		}
	}
	visit(target, false)
}
