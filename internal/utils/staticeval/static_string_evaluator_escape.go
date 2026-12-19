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
		node.Kind == ast.KindThrowStatement ||
		node.Flags&ast.NodeFlagsInWithStatement != 0 && (ast.IsAssignmentExpression(node, false) ||
			node.Kind == ast.KindForOfStatement ||
			ast.IsVariableDeclaration(node) && node.Initializer() != nil && node.Parent.Flags&ast.NodeFlagsBlockScoped == 0)
}

func visitDestructuringTargetIdentifiers(target *ast.Node, fn func(*ast.Node)) {
	target = utils.SkipAssertionsAndParens(target)
	if target == nil {
		return
	}
	switch target.Kind {
	case ast.KindIdentifier:
		fn(target)
	case ast.KindBinaryExpression:
		if binary := target.AsBinaryExpression(); binary != nil && binary.OperatorToken.Kind == ast.KindEqualsToken {
			visitDestructuringTargetIdentifiers(binary.Left, fn)
		}
	case ast.KindShorthandPropertyAssignment:
		if shorthand := target.AsShorthandPropertyAssignment(); shorthand != nil && shorthand.Name() != nil {
			fn(shorthand.Name())
		}
	case ast.KindPropertyAssignment:
		if pa := target.AsPropertyAssignment(); pa != nil {
			visitDestructuringTargetIdentifiers(pa.Initializer, fn)
		}
	case ast.KindArrayLiteralExpression:
		for _, elem := range target.AsArrayLiteralExpression().Elements.Nodes {
			if elem.Kind == ast.KindSpreadElement {
				visitDestructuringTargetIdentifiers(elem.Expression(), fn)
			} else {
				visitDestructuringTargetIdentifiers(elem, fn)
			}
		}
	case ast.KindObjectLiteralExpression:
		for _, prop := range target.AsObjectLiteralExpression().Properties.Nodes {
			if prop.Kind == ast.KindSpreadAssignment {
				visitDestructuringTargetIdentifiers(prop.Expression(), fn)
			} else {
				visitDestructuringTargetIdentifiers(prop, fn)
			}
		}
	}
}

// Unknown calls may retain and mutate the receiver and every reference passed
// to them. No function-body execution is needed: invalidate reachable values
// while retaining primitive bindings and operations already proven static.
func (staticEvaluator *StaticStringEvaluator) markCallEscapes(node *ast.Node) {
	switch node.Kind {
	case ast.KindWithStatement:
		staticEvaluator.markReference(node.AsWithStatement().Expression, staticCallEscapeFlags)
		return
	case ast.KindThrowStatement:
		staticEvaluator.markReference(node.Expression(), staticCallEscapeFlags)
		return
	case ast.KindForOfStatement:
		forOf := node.AsForInOrOfStatement()
		if forOf == nil || forOf.Initializer == nil || forOf.Expression == nil {
			return
		}
		escaped := false
		check := func(id *ast.Node, sym *ast.Symbol) {
			if !escaped && utils.CrossesWithScope(id, sym) {
				escaped = true
				staticEvaluator.markReference(forOf.Expression, staticCallEscapeFlags)
			}
		}
		if forOf.Initializer.Kind == ast.KindVariableDeclarationList {
			if forOf.Initializer.Flags&ast.NodeFlagsBlockScoped == 0 {
				for _, decl := range forOf.Initializer.AsVariableDeclarationList().Declarations.Nodes {
					utils.CollectBindingNames(decl.Name(), func(id *ast.Node, _ string) {
						check(id, utils.BindingNameSymbol(id))
					})
				}
			}
		} else {
			visitDestructuringTargetIdentifiers(forOf.Initializer, func(id *ast.Node) {
				check(id, staticEvaluator.referenceSymbol(id))
			})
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
	if staticEvaluator.evalValue(node).ok {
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
	if node.Kind == ast.KindCallExpression && (staticEvaluator.isKnownObjectOperation(node, callee) || staticEvaluator.isStaticArraySlice(node, callee) ||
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
	for _, argument := range node.Arguments() {
		if ast.IsSpreadElement(argument) {
			return false
		}
		value := staticEvaluator.evalValue(argument)
		_, isRegExp := value.value.(*staticRegExpNode)
		if !value.ok || (!IsPrimitiveStaticValue(value.value) && !isRegExp) {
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
		if isMutableNamespaceDeclaration(decl) || staticEvaluator.isShadowedByExternalNamespace(node, decl, symbol) {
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
			if !known || visiting[symbol] || staticEvaluator.hasPropertyMutation(symbol) {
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
	visited := make(map[staticVisitedKey]bool)
	var visit func(*ast.Node, bool)
	visit = func(node *ast.Node, nested bool) {
		node = utils.SkipAssertionsAndParens(node)
		if node == nil {
			return
		}
		if ast.IsIdentifier(node) {
			symbol := staticEvaluator.referenceSymbol(node)
			if symbol == nil {
				return
			}
			latest := staticEvaluator.latestBindingAt(symbol, node)
			key := staticVisitedKey{symbol: symbol, binding: latest}
			if visited[key] {
				return
			}
			visited[key] = true
			if staticEvaluator.storedReferences == nil {
				staticEvaluator.storedReferences = make(map[*ast.Symbol][]staticReferenceTransfer)
			}
			staticEvaluator.storedReferences[symbol] = append(staticEvaluator.storedReferences[symbol], staticReferenceTransfer{value: value, site: site, copied: copied})
			readPoint := bindingReadPoint(node, site)
			for _, transfer := range staticEvaluator.storedReferences[symbol] {
				if transfer.binding && transferAvailableAt(transfer, readPoint) && (latest == nil || transfer.site.End() > latest.Pos()) {
					visit(transfer.value, nested || transfer.nested || ast.IsDestructuringAssignment(transfer.site))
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
