package cfg

import (
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/utils/staticeval"
)

// The possible results of a successfully evaluated expression. A join
// unions the alternatives. Short-circuit operators can exclude nullish
// values. Symbol and object conversions may execute code or throw.
type expressionValue uint8

const (
	nullishValue expressionValue = 1 << iota
	numberOrBoolean
	stringValue
	bigIntValue
	dataObject
	dataArray
	ownAccessors
	customPrototype
	opaqueObjectOrSymbol = ownAccessors | customPrototype
	objectOrSymbol       = dataObject | dataArray | opaqueObjectOrSymbol
	numericValue         = numberOrBoolean | bigIntValue
	unknownValue         = nullishValue | numericValue | stringValue | objectOrSymbol
)

func (v expressionValue) safePrimitive() bool { return v&objectOrSymbol == 0 }

// binaryValue describes the successful result and whether the operator
// itself is safe. Operand exceptions have already been recorded.
func binaryValue(op ast.Kind, left, right expressionValue) (expressionValue, bool) {
	operands := left | right
	switch {
	case op == ast.KindInKeyword || op == ast.KindInstanceOfKeyword:
		return numberOrBoolean, false
	case op == ast.KindEqualsEqualsToken || op == ast.KindExclamationEqualsToken:
		// Loose equality with null or undefined never coerces the other operand.
		return numberOrBoolean, left == nullishValue || right == nullishValue || operands.safePrimitive()
	case ast.IsRelationalOperator(op):
		return numberOrBoolean, operands.safePrimitive()
	case op == ast.KindPlusToken && (left == stringValue || right == stringValue):
		return stringValue, operands.safePrimitive()
	case operands&(bigIntValue|objectOrSymbol) == 0:
		if op == ast.KindPlusToken && operands&stringValue != 0 {
			return stringValue | numberOrBoolean, true
		}
		return numberOrBoolean, true
	case operands == bigIntValue:
		switch op {
		case ast.KindPlusToken, ast.KindMinusToken, ast.KindAsteriskToken,
			ast.KindAmpersandToken, ast.KindBarToken, ast.KindCaretToken:
			return bigIntValue, true
		}
		return bigIntValue, false
	case op == ast.KindPlusToken:
		return numericValue | stringValue, false
	}
	return numericValue, false
}

func (b *Builder) staticResult(node *ast.Node, check func(any) bool) bool {
	if b.dataflow == nil || b.dataflow.Values == nil || b.withDepth != 0 || !b.needsThrowableFork() {
		return false
	}
	value, ok := b.dataflow.Values.EvalValue(node)
	return ok && check(value)
}

func (b *Builder) primitiveResult(node *ast.Node) bool {
	return b.lastValue.safePrimitive() || b.staticResult(node, staticeval.IsPrimitiveStaticValue)
}

func (b *Builder) safeToAwait(node *ast.Node) bool {
	return b.lastValue.safePrimitive() || b.staticResult(node, staticeval.IsNonThenableStaticValue)
}

func (b *Builder) expr(node *ast.Node) {
	b.lastValue = unknownValue
	if node == nil {
		return
	}
	if b.hooks.Expression != nil {
		b.hooks.Expression(b, node)
	}

	switch node.Kind {
	case ast.KindNumericLiteral, ast.KindTrueKeyword, ast.KindFalseKeyword:
		b.lastValue = numberOrBoolean
	case ast.KindStringLiteral, ast.KindNoSubstitutionTemplateLiteral:
		b.lastValue = stringValue
	case ast.KindNullKeyword:
		b.lastValue = nullishValue
	case ast.KindBigIntLiteral:
		b.lastValue = bigIntValue
	case ast.KindVoidExpression:
		b.expr(node.Expression())
		b.lastValue = nullishValue
	case ast.KindTypeOfExpression:
		b.expr(node.Expression())
		b.lastValue = stringValue

	case ast.KindThisKeyword:
		if b.inDerivedCtor && !b.cur.superCalled {
			// Evaluating `this` before `super()` in a derived constructor throws ReferenceError.
			b.recordThrow()
		}

	case ast.KindSuperKeyword:
		if b.inDerivedCtor && !b.cur.superCalled &&
			node.Parent != nil && node.Parent.Kind != ast.KindCallExpression {
			// `super.prop` / `super[key]` evaluates `GetThisBinding()` before the
			// property key or assignment RHS, throwing ReferenceError before `super()`.
			b.recordThrow()
		}

	case ast.KindIdentifier:
		b.read(node)
		if isThrowableIdentifier(node) && (b.needsThrowableFork() || b.needsCatchThrow()) &&
			(b.safeRead == nil || b.withDepth > 0 || !b.safeRead(node)) {
			b.recordThrow()
		}

	case ast.KindParenthesizedExpression:
		b.expr(node.AsParenthesizedExpression().Expression)

	case ast.KindAsExpression:
		asExpr := node.AsAsExpression()
		b.expr(asExpr.Expression)
		b.visitType(asExpr.Type)

	case ast.KindSatisfiesExpression:
		satExpr := node.AsSatisfiesExpression()
		b.expr(satExpr.Expression)
		b.visitType(satExpr.Type)

	case ast.KindTypeAssertionExpression:
		taExpr := node.AsTypeAssertion()
		b.visitType(taExpr.Type)
		b.expr(taExpr.Expression)

	case ast.KindNonNullExpression:
		b.expr(node.AsNonNullExpression().Expression)

	case ast.KindBinaryExpression:
		b.binaryExpression(node)

	case ast.KindConditionalExpression:
		b.conditionalExpression(node)

	case ast.KindPrefixUnaryExpression:
		unary := node.AsPrefixUnaryExpression()
		if unary.Operator == ast.KindPlusPlusToken || unary.Operator == ast.KindMinusMinusToken {
			b.updateExpression(unary.Operand)
			b.lastValue = numericValue
			return
		}
		b.expr(unary.Operand)
		operand := b.lastValue
		if unary.Operator == ast.KindExclamationToken {
			b.lastValue = numberOrBoolean
			return
		}
		if b.branches != nil {
			b.possibleExpressionThrow(node)
		} else if !operand.safePrimitive() || unary.Operator == ast.KindPlusToken && operand&bigIntValue != 0 {
			b.coercionThrow(node, unary.Operand)
		}
		switch {
		case unary.Operator == ast.KindPlusToken || operand&(bigIntValue|objectOrSymbol) == 0:
			b.lastValue = numberOrBoolean
		case operand == bigIntValue:
			b.lastValue = bigIntValue
		default:
			b.lastValue = numericValue
		}

	case ast.KindPostfixUnaryExpression:
		b.updateExpression(node.AsPostfixUnaryExpression().Operand)
		b.lastValue = numericValue

	case ast.KindPropertyAccessExpression, ast.KindElementAccessExpression,
		ast.KindCallExpression, ast.KindNewExpression, ast.KindTaggedTemplateExpression:
		b.accessOrCall(node)
		b.lastValue = unknownValue
		if node.Kind == ast.KindNewExpression {
			b.lastValue = objectOrSymbol
		}

	case ast.KindArrayLiteralExpression:
		var elements expressionValue
		for _, element := range node.Elements() {
			b.expr(element)
			switch {
			case ast.IsOmittedExpression(element):
				elements |= nullishValue
			case ast.IsSpreadElement(element):
				elements |= b.lastElements
			default:
				elements |= b.lastValue
			}
		}
		b.lastValue = dataArray
		b.lastElements = elements

	case ast.KindAwaitExpression:
		b.expr(node.Expression())
		if !b.safeToAwait(node.Expression()) {
			b.possibleExpressionThrow(node)
			// A thenable may fulfill with any value, including null.
			b.lastValue = unknownValue
		}

	case ast.KindYieldExpression:
		b.expr(node.AsYieldExpression().Expression)
		b.makeYield()
		b.lastValue = unknownValue

	case ast.KindClassExpression:
		b.classLike(node)
		b.lastValue = objectOrSymbol

	case ast.KindTemplateExpression:
		isTagged := node.Parent != nil && node.Parent.Kind == ast.KindTaggedTemplateExpression
		for _, span := range node.AsTemplateExpression().TemplateSpans.Nodes {
			b.expr(span.AsTemplateSpan().Expression)
			// Coercion can throw before the next substitution even runs.
			if !isTagged && !b.lastValue.safePrimitive() && !b.staticResult(span.AsTemplateSpan().Expression, staticeval.IsStringCoerciblePrimitive) {
				b.possibleExpressionThrow(span)
			}
		}
		b.lastValue = stringValue

	case ast.KindComputedPropertyName:
		b.expr(node.AsComputedPropertyName().Expression)
		if b.branches != nil || !b.primitiveResult(node.Expression()) {
			b.possibleExpressionThrow(node)
		}
		b.lastValue = unknownValue

	case ast.KindJsxExpression:
		child := node.AsJsxExpression()
		b.expr(child.Expression)
		if child.DotDotDotToken != nil {
			// Spreading a child consumes the iterator before the next child.
			b.possibleExpressionThrow(node)
		}
		b.lastValue = unknownValue

	case ast.KindJsxElement, ast.KindJsxSelfClosingElement, ast.KindJsxFragment:
		b.jsx(node)
		b.lastValue = unknownValue

	default:
		if ast.IsTypeNode(node) || node.Kind == ast.KindTypeParameter ||
			node.Kind == ast.KindTypeAliasDeclaration || node.Kind == ast.KindInterfaceDeclaration {
			if b.branches != nil && (!ast.IsTypeNode(node) || ast.IsPartOfTypeNode(node)) {
				return
			}
			b.typeDepth++
			node.ForEachChild(func(child *ast.Node) bool {
				b.visitUnknown(child)
				return false
			})
			b.typeDepth--
			b.lastValue = unknownValue
			return
		}
		if IsRoot(node) {
			b.nestedFunction(node)
			b.lastValue = objectOrSymbol
			return
		}
		node.ForEachChild(func(child *ast.Node) bool {
			b.visitUnknown(child)
			return false
		})
		switch node.Kind {
		case ast.KindObjectLiteralExpression:
			b.lastValue = dataObject
			for _, property := range node.Properties() {
				// Copying own properties can invoke a getter. Enumerating
				// inherited properties can also encounter a Proxy.
				if ast.IsGetAccessorDeclaration(property) {
					b.lastValue |= ownAccessors
				} else if ast.IsPropertyAssignment(property) && ast.IsProtoSetter(property.Name()) {
					b.lastValue |= customPrototype
				}
			}
			return
		case ast.KindRegularExpressionLiteral:
			b.lastValue = dataObject
			return
		case ast.KindSpreadAssignment, ast.KindJsxSpreadAttribute:
			// Only the ordinary graph models native object spread. Branch
			// and write analyses must account for downlevel assignment,
			// which can call a setter on the destination.
			if b.branches != nil || b.catchFinally != nil || b.lastValue&ownAccessors != 0 {
				b.possibleExpressionThrow(node)
			}
		case ast.KindDeleteExpression:
			target := ast.SkipOuterExpressions(node.Expression(), ast.OEKAll)
			if ast.IsIdentifier(target) || ast.IsPropertyAccessExpression(target) || ast.IsElementAccessExpression(target) {
				b.possibleExpressionThrow(node)
			}
			b.lastValue = numberOrBoolean
			return
		case ast.KindSpreadElement:
			// A spread contributes the iterator's values, not its receiver.
			if b.lastValue == stringValue {
				b.lastElements = stringValue
			} else if !ast.IsArrayLiteralExpression(ast.SkipOuterExpressions(node.Expression(), ast.OEKAll)) {
				b.lastElements = unknownValue
			}
			if b.branches != nil || b.catchFinally != nil || !b.intrinsicIterable(b.lastValue) {
				b.possibleExpressionThrow(node)
			}
		}
		b.lastValue = unknownValue
	}
}

// JSX evaluates the factory and opening tag once. A paired element's closing
// tag is syntax only, even when a child reassigns the component binding.
func (b *Builder) jsx(node *ast.Node) {
	opening := node
	var children *ast.NodeList
	switch node.Kind {
	case ast.KindJsxElement:
		opening, children = node.AsJsxElement().OpeningElement, node.Children()
	case ast.KindJsxFragment:
		opening, children = node.AsJsxFragment().OpeningFragment, node.Children()
	}
	if opening != node && b.hooks.Expression != nil {
		b.hooks.Expression(b, opening)
	}
	// Lookup happens before the props. A component in its TDZ or a
	// getter on the runtime namespace can fail before any argument runs.
	if b.branches == nil && b.needsThrowableFork() &&
		(b.withDepth > 0 || b.emit.SafeJSXLookup == nil || !b.emit.SafeJSXLookup(opening)) {
		b.recordThrow()
	}
	var key *ast.Node
	if node.Kind != ast.KindJsxFragment {
		b.expr(opening.TagName())
		b.typeArguments(opening)
		attrs := opening.Attributes()
		if b.hooks.Expression != nil {
			b.hooks.Expression(b, attrs)
		}
		props := attrs.Properties()
		if b.emit.AutomaticJSX {
			key = jsxKeyArgument(props)
		}
		for _, prop := range props {
			if prop != key {
				b.expr(prop)
			}
		}
	}
	if children != nil {
		for _, child := range children.Nodes {
			b.expr(child)
		}
	}
	if key != nil {
		b.expr(key)
	}
	if b.branches == nil {
		// Even a safely resolved factory can throw when invoked.
		b.recordThrow()
	}
}

// TypeScript emits jsx(tag, props, key) unless an explicit key follows a
// spread, in which case createElement keeps the attributes in source order.
// An inline object without further spreads is flattened into ordinary props.
func jsxKeyArgument(props []*ast.Node) *ast.Node {
	var key *ast.Node
	spread := false
	for _, prop := range props {
		if ast.IsJsxSpreadAttribute(prop) {
			value := prop.Expression()
			if !ast.IsObjectLiteralExpression(value) || slices.ContainsFunc(value.Properties(), ast.IsSpreadAssignment) {
				spread = true
			}
		} else if name := prop.Name(); name != nil && ast.IsIdentifier(name) && name.Text() == "key" {
			if spread {
				return nil
			}
			if key == nil {
				key = prop
			}
		}
	}
	return key
}

// Ordinary code paths model the native iterators of arrays and strings.
// Branch and write analyses retain possible iterator and downlevel calls.
func (b *Builder) intrinsicIterable(v expressionValue) bool {
	if v&^(dataArray|stringValue) != 0 {
		return false
	}
	// Spread, for-of and array binding all invoke the same iterator.
	if b.dataflow == nil || !b.needsThrowableFork() {
		return true
	}
	if b.dataflow.Values == nil {
		return false
	}
	array, str := b.dataflow.Values.ModifiedBuiltinIterators()
	return (v&dataArray == 0 || !array) && (v&stringValue == 0 || !str)
}

// condition evaluates node while keeping its truthy and falsy continuations
// separate. A plain expr may merge short-circuit branches because its value is
// all the consumer needs; a control-flow condition cannot merge them before it
// decides which statement executes, or impossible paths can appear across the
// join (for example, the short branch of `a || b` reaching an `else` body).
func (b *Builder) condition(node *ast.Node, whenTrue, whenFalse *Block) {
	if node == nil {
		b.link(b.cur, whenTrue)
		b.link(b.cur, whenFalse)
		return
	}

	if truthy, known := b.truthiness(node); known {
		if truthy {
			b.link(b.cur, whenTrue)
		} else {
			b.link(b.cur, whenFalse)
		}
		return
	}

	switch node.Kind {
	case ast.KindParenthesizedExpression:
		if b.hooks.Expression != nil {
			b.hooks.Expression(b, node)
		}
		b.condition(node.AsParenthesizedExpression().Expression, whenTrue, whenFalse)

	case ast.KindPrefixUnaryExpression:
		unary := node.AsPrefixUnaryExpression()
		if unary.Operator != ast.KindExclamationToken {
			b.expr(node)
			b.link(b.cur, whenTrue)
			b.link(b.cur, whenFalse)
			return
		}
		if b.hooks.Expression != nil {
			b.hooks.Expression(b, node)
		}
		b.condition(unary.Operand, whenFalse, whenTrue)

	case ast.KindBinaryExpression:
		binary := node.AsBinaryExpression()
		operator := binary.OperatorToken.Kind
		if operator != ast.KindAmpersandAmpersandToken &&
			operator != ast.KindBarBarToken &&
			operator != ast.KindQuestionQuestionToken {
			b.expr(node)
			b.link(b.cur, whenTrue)
			b.link(b.cur, whenFalse)
			return
		}
		if b.hooks.Expression != nil {
			b.hooks.Expression(b, node)
		}
		if evaluateRight, known := b.logicalRightOperand(operator, binary.Left); known {
			if evaluateRight {
				b.condition(binary.Right, whenTrue, whenFalse)
			} else {
				b.link(b.cur, whenTrue)
				b.link(b.cur, whenFalse)
			}
			return
		}
		right := b.newBlock()
		switch operator {
		case ast.KindAmpersandAmpersandToken:
			b.condition(binary.Left, right, whenFalse)
		case ast.KindBarBarToken:
			b.condition(binary.Left, whenTrue, right)
		case ast.KindQuestionQuestionToken:
			// A non-nullish left operand may itself be truthy or falsy; a
			// nullish one evaluates the right operand.
			b.expr(binary.Left)
			b.link(b.cur, whenTrue)
			b.link(b.cur, whenFalse)
			b.link(b.cur, right)
		}
		b.enter(right)
		b.condition(binary.Right, whenTrue, whenFalse)

	case ast.KindConditionalExpression:
		if b.hooks.Expression != nil {
			b.hooks.Expression(b, node)
		}
		conditional := node.AsConditionalExpression()
		trueEntry := b.newBlock()
		falseEntry := b.newBlock()
		b.condition(conditional.Condition, trueEntry, falseEntry)
		b.enter(trueEntry)
		b.condition(conditional.WhenTrue, whenTrue, whenFalse)
		b.enter(falseEntry)
		b.condition(conditional.WhenFalse, whenTrue, whenFalse)

	default:
		b.expr(node)
		b.link(b.cur, whenTrue)
		b.link(b.cur, whenFalse)
	}
}

// visitUnknown routes a child of a node the builder has no dedicated handler
// for. Statements and expressions are handled by their own walkers so control
// flow inside them is still modelled.
func (b *Builder) visitUnknown(node *ast.Node) {
	if node == nil {
		return
	}
	if ast.IsStatement(node) {
		b.statement(node)
		return
	}
	b.expr(node)
}

// Fold literal operations in the existing JavaScript evaluator. A BigInt
// can be valid, mixed with a Number or used as a zero divisor. Restrict
// folding to immediate literals and identifiers so long chains remain linear.
func (b *Builder) coercionThrow(node *ast.Node, operands ...*ast.Node) {
	if !b.needsCatchThrow() && ((b.safeRead == nil && b.openCatches == 0) || !b.needsThrowableFork()) {
		return
	}
	hasIdentifier := false
	for _, operand := range operands {
		operand = ast.SkipOuterExpressions(operand, ast.OEKAll)
		if ast.IsIdentifier(operand) {
			hasIdentifier = true
		} else if !ast.IsPrimitiveLiteralValue(operand, true) {
			b.recordThrow()
			return
		}
	}
	if b.staticResult(node, staticeval.IsPrimitiveStaticValue) {
		return
	}
	// The scope-free evaluator cannot resolve even built-in identifiers.
	if !hasIdentifier {
		if _, known := b.withoutScopeEvaluator().EvalControlFlowValue(node); known {
			return
		}
	}
	b.recordThrow()
}

func (b *Builder) binaryExpression(node *ast.Node) {
	binary := node.AsBinaryExpression()
	operator := binary.OperatorToken.Kind

	switch {
	case operator == ast.KindAmpersandAmpersandToken ||
		operator == ast.KindBarBarToken ||
		operator == ast.KindQuestionQuestionToken:
		if evaluateRight, known := b.logicalRightOperand(operator, binary.Left); known {
			if evaluateRight {
				b.expr(binary.Right)
			} else {
				b.expr(binary.Left)
			}
			return
		}
		b.expr(binary.Left)
		left := b.lastValue
		join := b.newBlock()
		b.link(b.cur, join)
		right := b.newBlock()
		b.link(b.cur, right)
		b.enter(right)
		b.expr(binary.Right)
		b.link(b.cur, join)
		b.enter(join)
		if operator == ast.KindQuestionQuestionToken || operator == ast.KindBarBarToken {
			left &^= nullishValue
		}
		b.lastValue |= left

	case ast.IsLogicalOrCoalescingAssignmentOperator(operator):
		// `a ||= b` reads a, then conditionally evaluates b and writes a.
		ref := b.readWriteTarget(binary.Left)
		join := b.newBlock()
		b.link(b.cur, join)
		right := b.newBlock()
		b.link(b.cur, right)
		b.enter(right)
		b.expr(binary.Right)
		b.patternWrites(ref)
		b.link(b.cur, join)
		b.enter(join)
		b.lastValue = unknownValue

	case operator == ast.KindEqualsToken:
		if isDestructuringTarget(binary.Left) {
			// Run-time evaluation order: the right-hand side produces the
			// value first, then the pattern binds element by element.
			b.destructure(binary.Left, binary.Right)
			b.lastValue = unknownValue
			return
		}
		ref := b.patternTarget(binary.Left, false)
		b.expr(binary.Right)
		value := b.lastValue
		b.patternWrites(ref)
		// A store can expose a fresh object to user code before the
		// assignment expression produces its result.
		if value&(dataArray|dataObject) != 0 {
			value |= opaqueObjectOrSymbol
		}
		b.lastValue = value

	case ast.IsAssignmentOperator(operator):
		// Compound assignment reads the target before writing it.
		ref := b.readWriteTarget(binary.Left)
		b.expr(binary.Right)
		b.recordThrow()
		b.patternWrites(ref)
		b.lastValue = unknownValue

	default:
		b.expr(binary.Left)
		leftValue := b.lastValue
		b.expr(binary.Right)
		rightValue := b.lastValue
		switch operator {
		case ast.KindCommaToken:
			b.lastValue = rightValue
		case ast.KindEqualsEqualsEqualsToken, ast.KindExclamationEqualsEqualsToken:
			b.lastValue = numberOrBoolean
		default:
			value, safe := binaryValue(operator, leftValue, rightValue)
			if b.branches != nil {
				b.possibleExpressionThrow(node)
			} else if !safe {
				b.coercionThrow(node, binary.Left, binary.Right)
			}
			b.lastValue = value
		}
	}
}

func (b *Builder) conditionalExpression(node *ast.Node) {
	cond := node.AsConditionalExpression()
	if truthy, known := b.truthiness(cond.Condition); known {
		if truthy {
			b.expr(cond.WhenTrue)
		} else {
			b.expr(cond.WhenFalse)
		}
		return
	}
	b.expr(cond.Condition)
	testEnd := b.cur
	join := b.newBlock()

	whenTrue := b.newBlock()
	b.link(testEnd, whenTrue)
	b.enter(whenTrue)
	b.expr(cond.WhenTrue)
	whenTrueValue := b.lastValue
	b.link(b.cur, join)

	whenFalse := b.newBlock()
	b.link(testEnd, whenFalse)
	b.enter(whenFalse)
	b.expr(cond.WhenFalse)
	whenFalseValue := b.lastValue
	b.link(b.cur, join)

	b.enter(join)
	b.lastValue = whenTrueValue | whenFalseValue
}

func (b *Builder) updateExpression(operand *ast.Node) {
	ref := b.readWriteTarget(operand)
	b.recordThrow()
	b.patternWrites(ref)
}

// accessOrCall walks a member access or call and forks around each `?.` link so
// the rest of the chain can be skipped.
func (b *Builder) accessOrCall(node *ast.Node) {
	outermost := ast.IsOptionalChain(node) && ast.IsOutermostOptionalChain(node)
	if outermost {
		b.chainJoins = append(b.chainJoins, b.newBlock())
	}

	switch node.Kind {
	case ast.KindPropertyAccessExpression, ast.KindElementAccessExpression:
		b.expr(node.Expression())
		receiver := b.lastValue
		b.forkOptionalChain(node)
		if ast.IsElementAccessExpression(node) {
			b.expr(node.AsElementAccessExpression().ArgumentExpression)
		}
		// A nullish base fails before a getter can run. A surrounding
		// catch can handle this TypeError without exposing the class.
		if b.dataflow != nil && receiver == nullishValue && !ast.IsOptionalChain(node) && b.typeDepth == 0 {
			b.makeTypeError()
			return
		}
	case ast.KindCallExpression:
		call := node.AsCallExpression()
		if b.branches != nil && b.branches.TerminalCall != nil && b.cur.Reachable &&
			!ast.IsOptionalChain(node) && b.branches.TerminalCall(node) {
			for _, arg := range node.Arguments() {
				b.expr(arg)
			}
			b.makeUnreachable()
			return
		}
		b.expr(call.Expression)
		b.forkOptionalChain(node)
		b.typeArguments(node)
		if call.Arguments != nil {
			for _, arg := range call.Arguments.Nodes {
				b.expr(arg)
			}
		}
	case ast.KindNewExpression:
		newExpr := node.AsNewExpression()
		b.expr(newExpr.Expression)
		b.typeArguments(node)
		if newExpr.Arguments != nil {
			for _, arg := range newExpr.Arguments.Nodes {
				b.expr(arg)
			}
		}
	case ast.KindTaggedTemplateExpression:
		tagged := node.AsTaggedTemplateExpression()
		b.expr(tagged.Tag)
		b.typeArguments(node)
		b.expr(tagged.Template)
	}

	b.recordThrow()

	if b.inDerivedCtor && node.Kind == ast.KindCallExpression && b.cur.Reachable {
		if expr := node.AsCallExpression().Expression; expr != nil && expr.Kind == ast.KindSuperKeyword {
			b.cur.superCalled = true
		}
	}

	if outermost {
		join := b.chainJoins[len(b.chainJoins)-1]
		b.chainJoins = b.chainJoins[:len(b.chainJoins)-1]
		b.link(b.cur, join)
		b.enter(join)
	}
}

func (b *Builder) forkOptionalChain(node *ast.Node) {
	if len(b.chainJoins) == 0 || !ast.IsOptionalChainRoot(node) {
		return
	}
	b.link(b.cur, b.chainJoins[len(b.chainJoins)-1])
	next := b.newBlock()
	b.link(b.cur, next)
	b.enter(next)
}

// typeArguments walks an explicit `<T>` argument list, so a `typeof x` inside
// it still counts as a read even though nothing in it runs.
func (b *Builder) typeArguments(node *ast.Node) {
	for _, typeArg := range node.TypeArguments() {
		b.visitType(typeArg)
	}
}

// typeParameters walks a `<T extends U = D>` declaration list, so a `typeof x`
// inside a constraint or default still counts as a read even though nothing in
// it runs.
func (b *Builder) typeParameters(node *ast.Node) {
	for _, typeParam := range node.TypeParameters() {
		param := typeParam.AsTypeParameterDeclaration()
		if param == nil {
			continue
		}
		b.visitType(param.Constraint)
		b.visitType(param.DefaultType)
	}
}

// nestedFunction keeps evaluating the parts of a nested function that belong to
// the enclosing code path — a computed member name and decorators — while its
// parameters and body form their own code path root.
func (b *Builder) nestedFunction(node *ast.Node) {
	b.decoratorExpressions(node)
	b.memberHeader(node)
}

func (b *Builder) ensureClassEmit() {
	if b.emit.ResolveClassEmit != nil {
		b.emit.AssignClassFields, b.emit.LegacyDecorators = b.emit.ResolveClassEmit()
		b.emit.ResolveClassEmit = nil
	}
}

func (b *Builder) classLike(node *ast.Node) {
	class := node.ClassLikeData()
	if class == nil {
		return
	}
	legacy := false
	if node.SubtreeFacts()&ast.SubtreeContainsDecorators != 0 {
		b.ensureClassEmit()
		legacy = b.emit.LegacyDecorators
	}
	hasDecorators := !legacy && b.decoratorExpressions(node)
	b.typeParameters(node)
	if class.HeritageClauses != nil {
		for _, clause := range class.HeritageClauses.Nodes {
			heritage := clause.AsHeritageClause()
			if heritage == nil || heritage.Types == nil {
				continue
			}
			for _, typeNode := range heritage.Types.Nodes {
				if heritage.Token == ast.KindImplementsKeyword {
					b.visitType(typeNode)
				} else {
					b.expr(typeNode)
				}
			}
			if heritage.Token == ast.KindExtendsKeyword {
				if b.branches != nil || (b.safeRead != nil && !isNullExtendsClause(heritage)) {
					b.firstThrowableFork()
				}
				if !isNullExtendsClause(heritage) {
					b.emitCatchThrow()
				}
			}
		}
	}
	if class.Members != nil {
		for _, member := range class.Members.Nodes {
			if erasedClassMember(member) {
				// A decorated legacy field evaluates its name when the
				// decorator is applied. Other signatures are erased.
				if !ast.HasDecorators(member) {
					b.visitType(member.Name())
					b.visitType(member.Type())
					continue
				}
				if legacy {
					continue
				}
			}
			if !legacy && b.decoratorExpressions(member) {
				hasDecorators = true
			}
			b.memberHeader(member)
		}
		// Standard decorators are applied after evaluating all computed
		// names and before running static initializers.
		if hasDecorators {
			b.recordThrow()
		}
		if b.branches != nil || b.inlineStatic {
			b.staticInitializers(class.Members.Nodes, hasDecorators, nil)
		} else if b.needsThrowableFork() && b.staticInitializersMayThrow(class.Members.Nodes, hasDecorators) {
			b.recordThrow()
		}
	}
	if legacy {
		b.legacyClassDecorators(node)
	} else if hasDecorators && b.catchFinally != nil {
		// Standard class decorator initializers run after static fields.
		b.recordThrow()
	}
}

// Computed names have already run. Static code has its own this binding
// and cannot jump to a loop or switch enclosing the class.
func (b *Builder) staticInitializers(members []*ast.Node, decorated bool, escape *Block) {
	derived, jumps := b.inDerivedCtor, b.jumps
	b.inDerivedCtor, b.jumps = false, nil
	mayMutate := decorated
	for _, member := range members {
		before := b.throwPoints
		switch member.Kind {
		case ast.KindClassStaticBlockDeclaration:
			b.statement(member.AsClassStaticBlockDeclaration().Body)
			if decorated && b.branches == nil {
				b.recordThrow()
			}
		case ast.KindPropertyDeclaration:
			if !ast.HasStaticModifier(member) || erasedClassMember(member) {
				continue
			}
			init := member.Initializer()
			b.expr(init)
			// Runtime analyses also observe the store after the expression.
			if (b.dataflow != nil || b.catchFinally != nil) &&
				b.staticFieldMayThrow(member, mayMutate || b.throwPoints != before) {
				b.recordThrow()
			}
		}
		if escape != nil && escape.hasIncoming {
			break
		}
		mayMutate = mayMutate || b.throwPoints != before
	}
	b.inDerivedCtor, b.jumps = derived, jumps
}

func (b *Builder) staticFieldMayThrow(member *ast.Node, mayMutate bool) bool {
	if ast.HasDecorators(member) {
		b.ensureClassEmit()
		// Standard decorators can run initializers even on private storage.
		if !b.emit.LegacyDecorators {
			return true
		}
	}
	if ast.IsPrivateIdentifierClassElementDeclaration(member) || ast.IsAutoAccessorPropertyDeclaration(member) {
		return false
	}
	if member.Initializer() == nil && !mayMutate {
		return false
	}
	if member.Initializer() != nil && mayMutate {
		return true
	}
	// Assignment emit skips uninitialized fields but can hit a setter.
	// A native definition can fail if earlier code froze the class.
	b.ensureClassEmit()
	if b.emit.AssignClassFields {
		return member.Initializer() != nil
	}
	return mayMutate
}

// Observe only exceptions escaping the static roots. Their own reads,
// writes and hooks must not be replayed in the enclosing code path.
func (b *Builder) staticInitializersMayThrow(members []*ast.Node, decorated bool) bool {
	first := slices.IndexFunc(members, isStaticClassInitializer)
	if first < 0 {
		return false
	}
	probe := newBuilder(Hooks{}, nil)
	probe.inlineStatic = true
	probe.emit = b.emit
	probe.dataflow = b.dataflow
	probe.withDepth = b.withDepth
	probe.safeRead, probe.safeWrite = b.safeRead, b.safeWrite
	probe.openCatches = 1
	handler := probe.newBlock()
	probe.tryStack = []*tryFrame{{catchEntry: handler}}
	probe.staticInitializers(members[first:], decorated, handler)
	b.emit.AssignClassFields = probe.emit.AssignClassFields
	b.emit.LegacyDecorators = probe.emit.LegacyDecorators
	b.emit.ResolveClassEmit = probe.emit.ResolveClassEmit
	return handler.hasIncoming
}

// TypeScript emits legacy decorators after static initialization, grouped
// by instance members, static members, and finally the class and constructor.
func (b *Builder) legacyClassDecorators(node *ast.Node) {
	for _, static := range []bool{false, true} {
		for _, member := range node.Members() {
			if member.Kind == ast.KindConstructor || ast.HasStaticModifier(member) != static {
				continue
			}
			if ast.IsAccessor(member) {
				// Legacy emit combines the decorated accessor and the setter's
				// parameter decorators in one call, even for a decorated getter.
				if !ast.HasDecorators(member) {
					continue
				}
				accessors := ast.GetAllAccessorDeclarations(node.Members(), member)
				b.decoratorExpressions(member)
				if member.Kind == ast.KindGetAccessor && accessors.SetAccessor != nil {
					for _, parameter := range accessors.SetAccessor.AsNode().Parameters() {
						b.decoratorExpressions(parameter)
					}
				}
				b.recordThrow()
			} else if b.decoratorExpressions(member) {
				if erasedClassMember(member) {
					b.memberHeader(member)
				}
				b.recordThrow()
			}
		}
	}
	decorated := b.decoratorExpressions(node)
	if ctor := ast.GetFirstConstructorWithBody(node); ctor != nil && b.decoratorExpressions(ctor) {
		decorated = true
	}
	if decorated {
		b.recordThrow()
	}
}

func erasedClassMember(member *ast.Node) bool {
	return member.Flags&ast.NodeFlagsAmbient != 0 ||
		ast.HasSyntacticModifier(member, ast.ModifierFlagsAbstract|ast.ModifierFlagsAmbient) ||
		(ast.IsFunctionLikeDeclaration(member) && member.Body() == nil)
}

// memberHeader evaluates the parts of a class or object member that belong to
// the enclosing code path: its computed key and its type
// annotation. A member with a body of its own — a method, accessor, or
// property initializer — forms its own code path, so its parameters and
// return type are walked there instead; an index signature has no body, so
// its parameter and return types are walked here.
func (b *Builder) memberHeader(node *ast.Node) {
	name := node.Name()
	if name != nil && name.Kind == ast.KindComputedPropertyName {
		keyExpr := name.AsComputedPropertyName().Expression
		b.expr(keyExpr)
		safeKey := b.lastValue.safePrimitive()
		if b.branches != nil {
			b.possibleExpressionThrow(name)
		} else {
			if !safeKey {
				if b.safeRead != nil {
					b.firstThrowableFork()
				}
				b.emitCatchThrow()
			} else if ast.HasStaticModifier(node) && staticKeyCanBePrototype(keyExpr) {
				// Static computed key evaluating to `"prototype"` throws TypeError.
				b.recordThrow()
			}
		}
	}
	switch node.Kind {
	case ast.KindPropertyDeclaration:
		b.visitType(node.AsPropertyDeclaration().Type)
	case ast.KindIndexSignature:
		for _, parameter := range node.Parameters() {
			b.visitType(parameter.Type())
		}
		b.visitType(node.Type())
	}
}

func staticKeyCanBePrototype(expr *ast.Node) bool {
	for expr != nil {
		switch expr.Kind {
		case ast.KindParenthesizedExpression:
			expr = expr.AsParenthesizedExpression().Expression
		case ast.KindAsExpression:
			expr = expr.AsAsExpression().Expression
		case ast.KindSatisfiesExpression:
			expr = expr.AsSatisfiesExpression().Expression
		case ast.KindTypeAssertionExpression:
			expr = expr.AsTypeAssertion().Expression
		case ast.KindNonNullExpression:
			expr = expr.AsNonNullExpression().Expression
		case ast.KindStringLiteral:
			return expr.AsStringLiteral().Text == "prototype"
		case ast.KindNoSubstitutionTemplateLiteral:
			return expr.AsNoSubstitutionTemplateLiteral().Text == "prototype"
		case ast.KindNumericLiteral, ast.KindTrueKeyword, ast.KindFalseKeyword, ast.KindNullKeyword:
			return false
		default:
			return true
		}
	}
	return false
}

// Evaluate decorator expressions in source order. The invocation itself
// belongs to the application phase selected by classLike.
func (b *Builder) decoratorExpressions(node *ast.Node) bool {
	decorators := node.Decorators()
	for _, decorator := range decorators {
		b.expr(decorator.AsDecorator().Expression)
	}
	decorated := len(decorators) != 0
	if ast.IsFunctionLikeDeclaration(node) {
		for _, parameter := range node.Parameters() {
			if b.decoratorExpressions(parameter) {
				decorated = true
			}
		}
	}
	return decorated
}

func isNullExtendsClause(heritage *ast.HeritageClause) bool {
	if heritage == nil || heritage.Types == nil || len(heritage.Types.Nodes) != 1 {
		return false
	}
	expr := ast.SkipParentheses(heritage.Types.Nodes[0].Expression())
	return expr != nil && expr.Kind == ast.KindNullKeyword
}
