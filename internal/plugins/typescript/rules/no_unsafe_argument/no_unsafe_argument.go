package no_unsafe_argument

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

func describeType(typeChecker *checker.Checker, t *checker.Type) string {
	if utils.IsIntrinsicErrorType(t) {
		return "error typed"
	}

	return "`" + typeChecker.TypeToString(t) + "`"
}

func describeTypeForSpread(typeChecker *checker.Checker, t *checker.Type) string {
	if checker.Checker_isArrayType(typeChecker, t) && utils.IsIntrinsicErrorType(checker.Checker_getTypeArguments(typeChecker, t)[0]) {
		return "error"
	}

	return describeType(typeChecker, t)
}

func describeTypeForTuple(typeChecker *checker.Checker, t *checker.Type) string {
	if utils.IsIntrinsicErrorType(t) {
		return "error typed"
	}

	return "of type `" + typeChecker.TypeToString(t) + "`"
}

func buildUnsafeArgumentMessage(typeChecker *checker.Checker, sender *checker.Type, receiver *checker.Type) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "unsafeArgument",
		Description: "Unsafe argument of type " + describeType(typeChecker, sender) + " assigned to a parameter of type " + describeType(typeChecker, receiver) + ".",
	}
}
func buildUnsafeArraySpreadMessage(typeChecker *checker.Checker, sender *checker.Type) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "unsafeArraySpread",
		Description: "Unsafe spread of an " + describeTypeForSpread(typeChecker, sender) + " array type.",
	}
}
func buildUnsafeSpreadMessage(typeChecker *checker.Checker, sender *checker.Type) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "unsafeSpread",
		Description: "Unsafe spread of an " + describeType(typeChecker, sender) + " type.",
	}
}
func buildUnsafeTupleSpreadMessage(typeChecker *checker.Checker, sender *checker.Type, receiver *checker.Type) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "unsafeTupleSpread",
		Description: "Unsafe spread of a tuple type. The argument is " + describeTypeForTuple(typeChecker, sender) + " and is assigned to a parameter of type " + describeType(typeChecker, receiver) + ".",
	}
}

func skipParensAndConstAssertions(node *ast.Node) *ast.Node {
	for node != nil {
		if node.Flags&(ast.NodeFlagsInWithStatement|ast.NodeFlagsJSDoc) != 0 {
			return nil
		}
		if node.Kind == ast.KindParenthesizedExpression || ast.IsConstAssertion(node) {
			node = node.Expression()
			continue
		}
		return node
	}
	return nil
}

func hasSpreadAssignment(obj *ast.Node) bool {
	props := obj.AsObjectLiteralExpression().Properties
	if props == nil {
		return false
	}
	for _, prop := range props.Nodes {
		if prop.Kind == ast.KindSpreadAssignment {
			return true
		}
	}
	return false
}

// isContextSensitiveFunction reports whether a function-like node may receive
// contextual typing side effects (parameter/binding-element assignment,
// contextual `this`, generator yield typing, or context-sensitive/call-like
// return expressions) when checked inside an enclosing call or assertion.
func isContextSensitiveFunction(node *ast.Node, depth int) bool {
	if node == nil || depth > maxSafeExprDepth || node.Flags&(ast.NodeFlagsInWithStatement|ast.NodeFlagsJSDoc) != 0 {
		return true
	}
	if ast.IsInJSFile(node) && node.FunctionLikeData().FullSignature != nil {
		return true
	}
	if ast.HasContextSensitiveParameters(node) {
		return true
	}
	for _, param := range node.Parameters() {
		if !ast.IsIdentifier(param.Name()) || param.Type() == nil || param.Initializer() != nil {
			return true
		}
	}
	if ast.GetFunctionFlags(node)&ast.FunctionFlagsGenerator != 0 {
		return true
	}
	// Checker.contextuallyCheckFunctionExpressionOrObjectLiteralMethod calls
	// getReturnTypeFromBody whenever the function has no return type annotation,
	// even if it has type parameters.
	if node.Type() == nil {
		body := node.Body()
		if body != nil {
			if !ast.IsBlock(body) {
				return !hasPureNonContextSensitiveTree(body, depth+1) || hasContextualCallLikeSpine(body, depth+1)
			}
			if ast.ForEachReturnStatement(body, func(stmt *ast.Node) bool {
				expr := stmt.Expression()
				return expr != nil && (!hasPureNonContextSensitiveTree(expr, depth+1) || hasContextualCallLikeSpine(expr, depth+1))
			}) {
				return true
			}
		}
	}
	return false
}

// isContextSensitiveExpr conservatively mirrors Checker.isContextSensitive so
// fast paths never skip expressions that rely on contextual typing from an
// enclosing call or assertion.
func isContextSensitiveExpr(node *ast.Node, depth int) bool {
	for node != nil {
		if depth > maxSafeExprDepth || node.Flags&(ast.NodeFlagsInWithStatement|ast.NodeFlagsJSDoc) != 0 {
			return true
		}
		switch node.Kind {
		case ast.KindParenthesizedExpression,
			ast.KindNonNullExpression,
			ast.KindAwaitExpression,
			ast.KindYieldExpression,
			ast.KindSpreadAssignment:
			node = node.Expression()
			depth++
			continue
		case ast.KindPropertyAssignment:
			node = node.Initializer()
			depth++
			continue
		case ast.KindFunctionExpression,
			ast.KindArrowFunction,
			ast.KindMethodDeclaration,
			ast.KindFunctionDeclaration:
			return isContextSensitiveFunction(node, depth+1)
		case ast.KindGetAccessor,
			ast.KindSetAccessor,
			ast.KindClassExpression,
			ast.KindJsxElement,
			ast.KindJsxSelfClosingElement,
			ast.KindJsxFragment:
			return true
		case ast.KindObjectLiteralExpression:
			for _, prop := range node.Properties() {
				if isContextSensitiveExpr(prop, depth+1) {
					return true
				}
			}
			return false
		case ast.KindArrayLiteralExpression:
			for _, elem := range node.Elements() {
				if isContextSensitiveExpr(elem, depth+1) {
					return true
				}
			}
			return false
		case ast.KindConditionalExpression:
			cond := node.AsConditionalExpression()
			return isContextSensitiveExpr(cond.WhenTrue, depth+1) || isContextSensitiveExpr(cond.WhenFalse, depth+1)
		case ast.KindBinaryExpression:
			binary := node.AsBinaryExpression()
			switch binary.OperatorToken.Kind {
			case ast.KindBarBarToken, ast.KindQuestionQuestionToken:
				return isContextSensitiveExpr(binary.Left, depth+1) || isContextSensitiveExpr(binary.Right, depth+1)
			case ast.KindAmpersandAmpersandToken, ast.KindCommaToken:
				node = binary.Right
				depth++
				continue
			}
			return false
		case ast.KindAsExpression, ast.KindTypeAssertionExpression:
			if ast.IsConstAssertion(node) {
				node = node.Expression()
				depth++
				continue
			}
			return false
		}
		return false
	}
	return false
}

// hasQuickAssertionContextSensitiveInner reports whether node (or a nested
// container expression) contains a non-const assertion whose operand is not
// guaranteed pure/context-insensitive. Checker.getQuickTypeOfExpression returns
// an assertion's target type without checking its operand, so we must resolve
// the enclosing call signature before visiting the inner expression.
func hasQuickAssertionContextSensitiveInner(node *ast.Node, depth int) bool {
	for node != nil {
		if depth > maxSafeExprDepth {
			return true
		}
		switch node.Kind {
		case ast.KindParenthesizedExpression,
			ast.KindAwaitExpression,
			ast.KindNonNullExpression,
			ast.KindSatisfiesExpression,
			ast.KindSpreadAssignment,
			ast.KindSpreadElement:
			node = node.Expression()
			depth++
			continue
		case ast.KindPropertyAssignment:
			node = node.Initializer()
			depth++
			continue
		case ast.KindAsExpression, ast.KindTypeAssertionExpression:
			if !ast.IsConstAssertion(node) {
				return !hasPureNonContextSensitiveTree(node.Expression(), depth+1)
			}
			node = node.Expression()
			depth++
			continue
		case ast.KindObjectLiteralExpression:
			for _, prop := range node.Properties() {
				if hasQuickAssertionContextSensitiveInner(prop, depth+1) {
					return true
				}
			}
			return false
		case ast.KindArrayLiteralExpression:
			for _, elem := range node.Elements() {
				if hasQuickAssertionContextSensitiveInner(elem, depth+1) {
					return true
				}
			}
			return false
		case ast.KindConditionalExpression:
			cond := node.AsConditionalExpression()
			return hasQuickAssertionContextSensitiveInner(cond.WhenTrue, depth+1) ||
				hasQuickAssertionContextSensitiveInner(cond.WhenFalse, depth+1)
		case ast.KindBinaryExpression:
			binary := node.AsBinaryExpression()
			switch binary.OperatorToken.Kind {
			case ast.KindBarBarToken, ast.KindQuestionQuestionToken, ast.KindAmpersandAmpersandToken, ast.KindCommaToken:
				return hasQuickAssertionContextSensitiveInner(binary.Left, depth+1) ||
					hasQuickAssertionContextSensitiveInner(binary.Right, depth+1)
			}
			return false
		}
		return false
	}
	return false
}

// hasContextualCallLikeSpine reports whether a call-like expression (or JSX
// element) is reachable along the contextual-type-propagating spine from an
// enclosing call argument. Querying GetTypeAtLocation on such an argument
// before resolving the enclosing call's signature would let the inner call's
// inferTypeArguments -> getContextualType -> getResolvedSignature(outerCall)
// re-enter resolveCall(innerCall) with recursiveResolution=true
// (InferenceFlagsNoConstraintChecks), skipping generic constraint checks and
// caching the poisoned signature.
func hasContextualCallLikeSpine(node *ast.Node, depth int) bool {
	for node != nil {
		if depth > maxSafeExprDepth {
			return true
		}
		switch node.Kind {
		case ast.KindCallExpression,
			ast.KindNewExpression,
			ast.KindTaggedTemplateExpression,
			ast.KindJsxElement,
			ast.KindJsxSelfClosingElement,
			ast.KindJsxFragment,
			ast.KindClassExpression,
			ast.KindGetAccessor,
			ast.KindSetAccessor:
			return true
		case ast.KindParenthesizedExpression,
			ast.KindNonNullExpression,
			ast.KindAwaitExpression,
			ast.KindYieldExpression,
			ast.KindSpreadAssignment,
			ast.KindSpreadElement:
			node = node.Expression()
			depth++
			continue
		case ast.KindAsExpression, ast.KindTypeAssertionExpression:
			if ast.IsConstAssertion(node) {
				node = node.Expression()
				depth++
				continue
			}
			return false
		case ast.KindPropertyAssignment:
			node = node.Initializer()
			depth++
			continue
		case ast.KindShorthandPropertyAssignment:
			init := node.AsShorthandPropertyAssignment().ObjectAssignmentInitializer
			if init != nil {
				node = init
				depth++
				continue
			}
			return false
		case ast.KindObjectLiteralExpression:
			for _, prop := range node.Properties() {
				if hasContextualCallLikeSpine(prop, depth+1) {
					return true
				}
			}
			return false
		case ast.KindArrayLiteralExpression:
			for _, elem := range node.Elements() {
				if hasContextualCallLikeSpine(elem, depth+1) {
					return true
				}
			}
			return false
		case ast.KindConditionalExpression:
			cond := node.AsConditionalExpression()
			return hasContextualCallLikeSpine(cond.WhenTrue, depth+1) ||
				hasContextualCallLikeSpine(cond.WhenFalse, depth+1)
		case ast.KindBinaryExpression:
			binary := node.AsBinaryExpression()
			switch binary.OperatorToken.Kind {
			case ast.KindBarBarToken, ast.KindQuestionQuestionToken:
				return hasContextualCallLikeSpine(binary.Left, depth+1) ||
					hasContextualCallLikeSpine(binary.Right, depth+1)
			case ast.KindAmpersandAmpersandToken, ast.KindCommaToken:
				node = binary.Right
				depth++
				continue
			}
			return false
		case ast.KindArrowFunction, ast.KindFunctionExpression, ast.KindMethodDeclaration:
			for _, param := range node.Parameters() {
				if !ast.IsIdentifier(param.Name()) {
					return true
				}
				if param.Initializer() != nil && hasContextualCallLikeSpine(param.Initializer(), depth+1) {
					return true
				}
			}
			if ast.GetFunctionFlags(node)&ast.FunctionFlagsGenerator != 0 {
				return true
			}
			if node.Type() != nil {
				return false
			}
			body := node.Body()
			if body == nil {
				return false
			}
			if !ast.IsBlock(body) {
				node = body
				depth++
				continue
			}
			return ast.ForEachReturnStatement(body, func(stmt *ast.Node) bool {
				expr := stmt.Expression()
				return expr != nil && hasContextualCallLikeSpine(expr, depth+1)
			})
		}
		return false
	}
	return false
}

const maxSafeExprDepth = 16

// hasPureNonContextSensitiveTree reports whether node contains no unvisited
// context-sensitive functions, object-literal methods/accessors, assignments,
// classes, or JSX whose contextual typing side effects could be missed if the
// enclosing expression is skipped without checking it.
func hasPureNonContextSensitiveTree(node *ast.Node, depth int) bool {
	if node == nil || depth > maxSafeExprDepth {
		return false
	}
	if node.Flags&(ast.NodeFlagsInWithStatement|ast.NodeFlagsJSDoc) != 0 {
		return false
	}
	if utils.IsGuaranteedSafeLiteral(node) {
		return true
	}
	switch node.Kind {
	case ast.KindIdentifier,
		ast.KindThisKeyword,
		ast.KindSuperKeyword,
		ast.KindRegularExpressionLiteral:
		return true
	case ast.KindParenthesizedExpression,
		ast.KindNonNullExpression,
		ast.KindVoidExpression,
		ast.KindTypeOfExpression,
		ast.KindDeleteExpression,
		ast.KindAwaitExpression,
		ast.KindPropertyAccessExpression,
		ast.KindExpressionWithTypeArguments,
		ast.KindAsExpression,
		ast.KindTypeAssertionExpression,
		ast.KindSatisfiesExpression:
		return hasPureNonContextSensitiveTree(node.Expression(), depth+1)
	case ast.KindPrefixUnaryExpression:
		return hasPureNonContextSensitiveTree(node.AsPrefixUnaryExpression().Operand, depth+1)
	case ast.KindPostfixUnaryExpression:
		return hasPureNonContextSensitiveTree(node.AsPostfixUnaryExpression().Operand, depth+1)
	case ast.KindElementAccessExpression:
		elem := node.AsElementAccessExpression()
		return hasPureNonContextSensitiveTree(elem.Expression, depth+1) &&
			hasPureNonContextSensitiveTree(elem.ArgumentExpression, depth+1)
	case ast.KindBinaryExpression:
		binary := node.AsBinaryExpression()
		if ast.IsAssignmentOperator(binary.OperatorToken.Kind) {
			return false
		}
		return hasPureNonContextSensitiveTree(binary.Left, depth+1) &&
			hasPureNonContextSensitiveTree(binary.Right, depth+1)
	case ast.KindConditionalExpression:
		cond := node.AsConditionalExpression()
		return hasPureNonContextSensitiveTree(cond.Condition, depth+1) &&
			hasPureNonContextSensitiveTree(cond.WhenTrue, depth+1) &&
			hasPureNonContextSensitiveTree(cond.WhenFalse, depth+1)
	case ast.KindTemplateExpression:
		for _, span := range node.AsTemplateExpression().TemplateSpans.Nodes {
			if !hasPureNonContextSensitiveTree(span.Expression(), depth+1) {
				return false
			}
		}
		return true
	case ast.KindCallExpression, ast.KindNewExpression:
		if !hasPureNonContextSensitiveTree(node.Expression(), depth+1) {
			return false
		}
		for _, arg := range node.Arguments() {
			if arg.Kind == ast.KindSpreadElement {
				if !hasPureNonContextSensitiveTree(arg.Expression(), depth+1) {
					return false
				}
			} else if !hasPureNonContextSensitiveTree(arg, depth+1) {
				return false
			}
		}
		return true
	case ast.KindTaggedTemplateExpression:
		tagged := node.AsTaggedTemplateExpression()
		if !hasPureNonContextSensitiveTree(tagged.Tag, depth+1) {
			return false
		}
		if ast.IsTemplateExpression(tagged.Template) {
			for _, span := range tagged.Template.AsTemplateExpression().TemplateSpans.Nodes {
				if !hasPureNonContextSensitiveTree(span.Expression(), depth+1) {
					return false
				}
			}
		}
		return true
	case ast.KindObjectLiteralExpression:
		return hasPureObjectProperties(node, depth+1)
	case ast.KindArrayLiteralExpression:
		for _, elem := range node.Elements() {
			if elem.Kind == ast.KindOmittedExpression {
				continue
			}
			if elem.Kind == ast.KindSpreadElement {
				if !hasPureNonContextSensitiveTree(elem.Expression(), depth+1) {
					return false
				}
			} else if !hasPureNonContextSensitiveTree(elem, depth+1) {
				return false
			}
		}
		return true
	case ast.KindArrowFunction, ast.KindFunctionExpression:
		return !isContextSensitiveFunction(node, depth+1)
	}
	return false
}

func hasPureObjectProperties(obj *ast.Node, depth int) bool {
	if depth > maxSafeExprDepth || obj.Flags&(ast.NodeFlagsInWithStatement|ast.NodeFlagsJSDoc) != 0 {
		return false
	}
	for _, prop := range obj.Properties() {
		if prop.Flags&(ast.NodeFlagsInWithStatement|ast.NodeFlagsJSDoc) != 0 {
			return false
		}
		if name := prop.Name(); name != nil && name.Kind == ast.KindComputedPropertyName {
			if !hasPureNonContextSensitiveTree(name.Expression(), depth+1) {
				return false
			}
		}
		switch prop.Kind {
		case ast.KindPropertyAssignment:
			if !hasPureNonContextSensitiveTree(prop.Initializer(), depth+1) {
				return false
			}
		case ast.KindShorthandPropertyAssignment:
			if prop.AsShorthandPropertyAssignment().ObjectAssignmentInitializer != nil {
				return false
			}
		case ast.KindMethodDeclaration:
			if isContextSensitiveFunction(prop, depth+1) {
				return false
			}
		case ast.KindSpreadAssignment:
			if !hasPureNonContextSensitiveTree(prop.Expression(), depth+1) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func isGuaranteedStringExpr(node *ast.Node, depth int) bool {
	if depth > maxSafeExprDepth {
		return false
	}
	inner := skipParensAndConstAssertions(node)
	if inner == nil {
		return false
	}
	switch inner.Kind {
	case ast.KindStringLiteral:
		return inner.Parent != nil && ast.IsInExpressionContext(inner)
	case ast.KindNoSubstitutionTemplateLiteral:
		return utils.IsGuaranteedSafeLiteral(inner)
	case ast.KindBinaryExpression:
		binary := inner.AsBinaryExpression()
		if binary.OperatorToken.Kind == ast.KindPlusToken {
			return isGuaranteedStringExpr(binary.Left, depth+1) ||
				isGuaranteedStringExpr(binary.Right, depth+1)
		}
	}
	return false
}

// isGuaranteedSafeNonSpreadArg reports whether a non-spread argument expression
// is syntactically guaranteed to:
//  1. evaluate to neither `any` (including `errorType`) nor a `TypeReference`,
//     even with `strictNullChecks: false`;
//  2. carry no contextual typing side effects observable by later queries.
func isGuaranteedSafeNonSpreadArg(node *ast.Node) bool {
	inner := skipParensAndConstAssertions(node)
	if inner == nil {
		return false
	}
	if utils.IsGuaranteedSafeLiteral(inner) {
		return true
	}
	switch inner.Kind {
	case ast.KindVoidExpression:
		return inner.Parent != nil && ast.IsInExpressionContext(inner)
	case ast.KindTypeOfExpression, ast.KindDeleteExpression:
		return hasPureNonContextSensitiveTree(inner.Expression(), 0)
	case ast.KindPrefixUnaryExpression:
		prefix := inner.AsPrefixUnaryExpression()
		switch prefix.Operator {
		case ast.KindPlusToken,
			ast.KindMinusToken,
			ast.KindTildeToken,
			ast.KindExclamationToken,
			ast.KindPlusPlusToken,
			ast.KindMinusMinusToken:
			return hasPureNonContextSensitiveTree(prefix.Operand, 0)
		}
	case ast.KindPostfixUnaryExpression:
		postfix := inner.AsPostfixUnaryExpression()
		switch postfix.Operator {
		case ast.KindPlusPlusToken, ast.KindMinusMinusToken:
			return hasPureNonContextSensitiveTree(postfix.Operand, 0)
		}
	case ast.KindBinaryExpression:
		binary := inner.AsBinaryExpression()
		switch binary.OperatorToken.Kind {
		case ast.KindEqualsEqualsToken,
			ast.KindExclamationEqualsToken,
			ast.KindEqualsEqualsEqualsToken,
			ast.KindExclamationEqualsEqualsToken,
			ast.KindLessThanToken,
			ast.KindLessThanEqualsToken,
			ast.KindGreaterThanToken,
			ast.KindGreaterThanEqualsToken,
			ast.KindInstanceOfKeyword,
			ast.KindInKeyword:
			return hasPureNonContextSensitiveTree(binary.Left, 0) &&
				hasPureNonContextSensitiveTree(binary.Right, 0)
		case ast.KindPlusToken:
			if isGuaranteedStringExpr(binary.Left, 0) || isGuaranteedStringExpr(binary.Right, 0) {
				return hasPureNonContextSensitiveTree(binary.Left, 0) &&
					hasPureNonContextSensitiveTree(binary.Right, 0)
			}
		}
	case ast.KindObjectLiteralExpression:
		return !hasSpreadAssignment(inner) &&
			hasPureObjectProperties(inner, 0) &&
			!hasContextualCallLikeSpine(inner, 0)
	case ast.KindArrowFunction, ast.KindFunctionExpression:
		return !isContextSensitiveFunction(inner, 0)
	}
	return false
}

func isSafeTemplateSpanPart(t *checker.Type) bool {
	if t == nil {
		return false
	}
	flags := checker.Type_flags(t)
	if flags&(checker.TypeFlagsAny|
		checker.TypeFlagsNever|
		checker.TypeFlagsUnion|
		checker.TypeFlagsBigIntLiteral|
		checker.TypeFlagsTemplateLiteral|
		checker.TypeFlagsStringMapping|
		checker.TypeFlagsInstantiable) != 0 {
		return false
	}
	if flags&checker.TypeFlagsStringLiteral != 0 {
		s, ok := t.AsLiteralType().Value().(string)
		return ok && len(s) <= 4096
	}
	return true
}

func isSafeTemplateSpanType(t *checker.Type, unionProduct *int) bool {
	if utils.IsUnionType(t) {
		parts := t.Types()
		if len(parts) == 0 || len(parts) > 32 || *unionProduct*len(parts) >= 1024 {
			return false
		}
		for _, part := range parts {
			if !isSafeTemplateSpanPart(part) {
				return false
			}
		}
		*unionProduct *= len(parts)
		return true
	}
	return isSafeTemplateSpanPart(t)
}

// isSafeTemplateExpressionArg avoids calling Checker.checkTemplateExpression on
// ordinary untagged template literals (which queries contextual type and forces
// getResolvedSignature on the enclosing call) when all spans are bounded and
// cannot overflow TypeScript's template literal union/length limits.
func isSafeTemplateExpressionArg(typeChecker *checker.Checker, node *ast.Node) bool {
	inner := skipParensAndConstAssertions(node)
	if inner == nil || inner.Kind != ast.KindTemplateExpression {
		return false
	}
	spans := inner.AsTemplateExpression().TemplateSpans.Nodes
	if len(spans) > 16 || inner.End()-inner.Pos() > 16384 {
		return false
	}
	unionProduct := 1
	for _, span := range spans {
		expr := span.Expression()
		if !hasPureNonContextSensitiveTree(expr, 0) {
			return false
		}
		if lit := skipParensAndConstAssertions(expr); utils.IsGuaranteedSafeLiteral(lit) {
			continue
		}
		if !isSafeTemplateSpanType(typeChecker.GetTypeAtLocation(expr), &unionProduct) {
			return false
		}
	}
	return true
}

// isSafeArrayLiteralArg avoids calling Checker.checkArrayLiteral (which queries
// contextual type and forces getResolvedSignature on the enclosing call) for
// non-spread array literals whose elements are all non-context-sensitive and
// cannot produce `any` or a potentially unsafe `TypeReference`.
func isSafeArrayLiteralArg(typeChecker *checker.Checker, node *ast.Node, depth int) bool {
	if depth >= 4 {
		return false
	}
	inner := skipParensAndConstAssertions(node)
	if inner == nil || inner.Kind != ast.KindArrayLiteralExpression {
		return false
	}
	for _, elem := range inner.Elements() {
		if elem.Kind == ast.KindSpreadElement || elem.Kind == ast.KindOmittedExpression {
			return false
		}
		if isGuaranteedSafeNonSpreadArg(elem) {
			continue
		}
		if isContextSensitiveExpr(elem, 0) ||
			hasQuickAssertionContextSensitiveInner(elem, 0) ||
			hasContextualCallLikeSpine(elem, 0) {
			return false
		}
		elemNode := ast.SkipParentheses(elem)
		if isSafeTemplateExpressionArg(typeChecker, elemNode) || isSafeArrayLiteralArg(typeChecker, elemNode, depth+1) {
			continue
		}
		if isPotentiallyUnsafeType(typeChecker, typeChecker.GetTypeAtLocation(elemNode)) {
			return false
		}
	}
	return true
}

// isPotentiallyUnsafeType reports whether t can ever trigger a diagnostic in
// utils.IsUnsafeAssignment against some receiver type. Non-`any`, non-reference
// types and non-deferred TypeReferences whose type arguments recursively
// contain no `any` or deferred TypeReference can never be unsafe.
func isPotentiallyUnsafeType(typeChecker *checker.Checker, t *checker.Type) bool {
	if utils.IsTypeAnyType(t) {
		return true
	}
	if !utils.IsTypeReference(t) {
		return false
	}
	return typeRefMayContainAny(typeChecker, t, 0)
}

func typeRefMayContainAny(typeChecker *checker.Checker, t *checker.Type, depth int) bool {
	if depth >= 8 || !checker.IsNonDeferredTypeReference(t) {
		return true
	}
	typeArguments := checker.Checker_getTypeArguments(typeChecker, t)
	for _, arg := range typeArguments {
		if utils.IsTypeAnyType(arg) {
			return true
		}
		if utils.IsTypeReference(arg) && typeRefMayContainAny(typeChecker, arg, depth+1) {
			return true
		}
	}
	return false
}

type restTypeKind uint32

const (
	restTypeKindArray restTypeKind = iota
	restTypeKindTuple
	restTypeKindOther
)

type restType struct {
	Kind          restTypeKind
	Type          *checker.Type
	TypeArguments []*checker.Type
}

type functionSignature struct {
	parameters   []*ast.Symbol
	restIndex    int
	restType     restType
	restResolved bool
	loaded       bool
}

func (s *functionSignature) ensureLoaded(typeChecker *checker.Checker, node *ast.Node) {
	if s.loaded {
		return
	}
	signature := checker.Checker_getResolvedSignature(typeChecker, node, nil, checker.CheckModeNormal)
	if signature == nil {
		panic("Expected to a signature resolved")
	}

	parameters := checker.Signature_parameters(signature)
	restIndex := -1
	for i, param := range parameters {
		decl := param.ValueDeclaration()
		if decl == nil && len(param.Declarations()) != 0 {
			decl = param.Declarations()[0]
		}
		if decl != nil && utils.IsRestParameterDeclaration(decl) {
			restIndex = i
			break
		}
	}

	s.parameters = parameters
	s.restIndex = restIndex
	s.loaded = true
}

func (s *functionSignature) resolveRestType(typeChecker *checker.Checker, node *ast.Node) {
	if s.restResolved {
		return
	}
	s.restResolved = true

	param := s.parameters[s.restIndex]
	t := typeChecker.GetTypeOfSymbolAtLocation(param, node)
	constrainedType := checker.Checker_getBaseConstraintOfType(typeChecker, t)
	if constrainedType == nil {
		constrainedType = t
	}

	if checker.IsTupleType(constrainedType) {
		s.restType = restType{
			Kind:          restTypeKindTuple,
			TypeArguments: checker.Checker_getTypeArguments(typeChecker, constrainedType),
		}
	} else if elementType := utils.GetNumberIndexType(typeChecker, constrainedType); elementType != nil {
		s.restType = restType{
			Type: elementType,
			Kind: restTypeKindArray,
		}
	} else {
		s.restType = restType{
			Type: constrainedType,
			Kind: restTypeKindOther,
		}
	}
}

func (s *functionSignature) getParameterType(
	typeChecker *checker.Checker,
	node *ast.Node,
	index int,
	hasConsumedArguments bool,
) *checker.Type {
	s.ensureLoaded(typeChecker, node)

	regularCount := len(s.parameters)
	if s.restIndex >= 0 {
		regularCount = s.restIndex
	}

	if index >= regularCount || hasConsumedArguments {
		if s.restIndex < 0 {
			return nil
		}
		s.resolveRestType(typeChecker, node)

		switch s.restType.Kind {
		case restTypeKindTuple:
			typeArguments := s.restType.TypeArguments
			if len(typeArguments) == 0 {
				return nil
			}
			if hasConsumedArguments {
				// all types consumed by a rest - just assume it's the last type
				// there is one edge case where this is wrong, but we ignore it because
				// it's rare and really complicated to handle
				// eg: function foo(...a: [number, ...string[], number])
				return typeArguments[len(typeArguments)-1]
			}

			typeIndex := index - s.restIndex
			if typeIndex >= len(typeArguments) {
				return typeArguments[len(typeArguments)-1]
			}

			return typeArguments[typeIndex]
		case restTypeKindArray, restTypeKindOther:
			return s.restType.Type
		}
		return nil
	}

	return typeChecker.GetTypeOfSymbolAtLocation(s.parameters[index], node)
}

func checkUnsafeArgumentsInJsxFunction(
	ctx rule.RuleContext,
	args []*ast.Node,
	callee *ast.Expression,
	node *ast.Node,
) {
	firstCheckable := -1
	for i, argument := range args {
		if argument.Kind == ast.KindSpreadElement || !utils.IsGuaranteedSafeLiteral(ast.SkipParentheses(argument)) {
			firstCheckable = i
			break
		}
	}
	if firstCheckable < 0 {
		return
	}

	typeChecker := ctx.TypeChecker
	if utils.IsTypeAnyType(typeChecker.GetTypeAtLocation(callee)) {
		return
	}

	var signature functionSignature
	argIndex := firstCheckable
	hasConsumedArguments := false
	if ast.IsTaggedTemplateExpression(node) {
		argIndex += 1
	}

	for _, argument := range args[firstCheckable:] {
		switch argument.Kind {
		case ast.KindSpreadElement:
			spreadArgType := typeChecker.GetTypeAtLocation(argument.Expression())
			if utils.IsTypeAnyType(spreadArgType) {
				ctx.ReportNode(argument, buildUnsafeSpreadMessage(typeChecker, spreadArgType))
			} else if utils.IsTypeAnyArrayType(spreadArgType, typeChecker) {
				ctx.ReportNode(argument, buildUnsafeArraySpreadMessage(typeChecker, spreadArgType))
			} else if checker.IsTupleType(spreadArgType) {
				spreadTypeArguments := checker.Checker_getTypeArguments(typeChecker, spreadArgType)
				for _, tupleType := range spreadTypeArguments {
					index := argIndex
					argIndex += 1
					parameterType := signature.getParameterType(typeChecker, node, index, hasConsumedArguments)
					if parameterType == nil || utils.IsTypeFlagSet(parameterType, checker.TypeFlagsAny|checker.TypeFlagsUnknown) {
						continue
					}
					if !utils.IsTypeAnyType(tupleType) && (!utils.IsTypeReference(tupleType) || !utils.IsTypeReference(parameterType) || tupleType.Target() != parameterType.Target()) {
						continue
					}
					_, _, unsafe := utils.IsUnsafeAssignment(
						tupleType,
						parameterType,
						typeChecker,
						nil,
					)
					if unsafe {
						ctx.ReportNode(argument, buildUnsafeTupleSpreadMessage(typeChecker, tupleType, parameterType))
					}
				}
				if checker.TupleType_combinedFlags(spreadArgType.Target().AsTupleType())&checker.ElementFlagsVariable != 0 {
					hasConsumedArguments = true
				}
			}

		default:
			index := argIndex
			argIndex += 1

			reportNode := ast.SkipParentheses(argument)
			if utils.IsGuaranteedSafeLiteral(reportNode) {
				continue
			}
			parameterType := signature.getParameterType(typeChecker, node, index, hasConsumedArguments)
			if parameterType == nil || utils.IsTypeFlagSet(parameterType, checker.TypeFlagsAny|checker.TypeFlagsUnknown) {
				continue
			}
			argumentType := typeChecker.GetTypeAtLocation(reportNode)
			if !utils.IsTypeAnyType(argumentType) && (!utils.IsTypeReference(argumentType) || !utils.IsTypeReference(parameterType) || argumentType.Target() != parameterType.Target()) {
				continue
			}

			_, _, unsafe := utils.IsUnsafeAssignment(
				argumentType,
				parameterType,
				typeChecker,
				reportNode,
			)
			if unsafe {
				ctx.ReportNode(reportNode, buildUnsafeArgumentMessage(typeChecker, argumentType, parameterType))
			}
		}
	}
}

func checkUnsafeArguments(
	ctx rule.RuleContext,
	args []*ast.Node,
	callee *ast.Expression,
	node *ast.Node,
	inJsxFunction bool,
) {
	if len(args) == 0 {
		return
	}

	// Inside callbacks nested under JsxElement / JsxSelfClosingElement, tsgo
	// defers checking the enclosing JSX element. Preserve the signature-before-
	// argument query order so GetTypeAtLocation(arg) never caches a stale
	// first-pass errorType in checker.flowTypeCache.
	if inJsxFunction {
		checkUnsafeArgumentsInJsxFunction(ctx, args, callee, node)
		return
	}

	typeChecker := ctx.TypeChecker
	calleeChecked := false
	var signature functionSignature

	// Preserve contextual typing side effects for any non-pure callee expression
	// (bare IIFEs, asserted/satisfied/assigned/comma-wrapped callbacks, object
	// literals with context-sensitive methods, etc.) before skipping safe args.
	if !hasPureNonContextSensitiveTree(callee, 0) {
		calleeChecked = true
		if utils.IsTypeAnyType(typeChecker.GetTypeAtLocation(callee)) {
			return
		}
		signature.ensureLoaded(typeChecker, node)
	}

	argIndex := 0
	hasConsumedArguments := false
	if ast.IsTaggedTemplateExpression(node) {
		// Consumes the first parameter (TemplateStringsArray) of the function called with TaggedTemplateExpression.
		argIndex = 1
	}

	for _, argument := range args {
		switch argument.Kind {
		// spreads consume
		case ast.KindSpreadElement:
			spreadExpr := argument.Expression()
			if hasQuickAssertionContextSensitiveInner(spreadExpr, 0) || hasContextualCallLikeSpine(spreadExpr, 0) {
				if !calleeChecked {
					calleeChecked = true
					if utils.IsTypeAnyType(typeChecker.GetTypeAtLocation(callee)) {
						return
					}
				}
				signature.ensureLoaded(typeChecker, node)
			}
			spreadArgType := typeChecker.GetTypeAtLocation(spreadExpr)

			// Match upstream: check any, any[] and concrete tuples only. Other
			// iterable spreads are ignored without advancing the parameter cursor.
			if utils.IsTypeAnyType(spreadArgType) {
				if !calleeChecked {
					calleeChecked = true
					if utils.IsTypeAnyType(typeChecker.GetTypeAtLocation(callee)) {
						return
					}
				}
				// foo(...any)
				ctx.ReportNode(argument, buildUnsafeSpreadMessage(typeChecker, spreadArgType))
			} else if utils.IsTypeAnyArrayType(spreadArgType, typeChecker) {
				if !calleeChecked {
					calleeChecked = true
					if utils.IsTypeAnyType(typeChecker.GetTypeAtLocation(callee)) {
						return
					}
				}
				// foo(...any[])

				// TODO - we could break down the spread and compare the array type against each argument
				ctx.ReportNode(argument, buildUnsafeArraySpreadMessage(typeChecker, spreadArgType))
			} else if checker.IsTupleType(spreadArgType) {
				// foo(...[tuple1, tuple2])
				spreadTypeArguments := checker.Checker_getTypeArguments(typeChecker, spreadArgType)
				for _, tupleType := range spreadTypeArguments {
					index := argIndex
					argIndex += 1
					if !isPotentiallyUnsafeType(typeChecker, tupleType) {
						continue
					}
					if !calleeChecked {
						calleeChecked = true
						if utils.IsTypeAnyType(typeChecker.GetTypeAtLocation(callee)) {
							return
						}
					}
					parameterType := signature.getParameterType(typeChecker, node, index, hasConsumedArguments)
					if parameterType == nil || utils.IsTypeFlagSet(parameterType, checker.TypeFlagsAny|checker.TypeFlagsUnknown) {
						continue
					}
					if !utils.IsTypeAnyType(tupleType) && (!utils.IsTypeReference(tupleType) || !utils.IsTypeReference(parameterType) || tupleType.Target() != parameterType.Target()) {
						continue
					}
					_, _, unsafe := utils.IsUnsafeAssignment(
						tupleType,
						parameterType,
						typeChecker,
						// we can't pass the individual tuple members in here as this will most likely be a spread variable
						// not a spread array
						nil,
					)
					if unsafe {
						ctx.ReportNode(argument, buildUnsafeTupleSpreadMessage(typeChecker, tupleType, parameterType))
					}
				}
				if checker.TupleType_combinedFlags(spreadArgType.Target().AsTupleType())&checker.ElementFlagsVariable != 0 {
					// the last element was a rest - so all remaining defined arguments can be considered "consumed"
					// all remaining arguments should be compared against the rest type (if one exists)
					hasConsumedArguments = true
				}
			}

		default:
			index := argIndex
			argIndex += 1

			if isGuaranteedSafeNonSpreadArg(argument) {
				continue
			}

			if signature.loaded && signature.restIndex < 0 && (hasConsumedArguments || index >= len(signature.parameters)) {
				continue
			}

			reportNode := ast.SkipParentheses(argument)
			if isSafeTemplateExpressionArg(typeChecker, reportNode) || isSafeArrayLiteralArg(typeChecker, reportNode, 0) {
				continue
			}

			// Resolve the enclosing call signature before querying GetTypeAtLocation(reportNode) when:
			//  1. reportNode contains a quick-typed assertion wrapping a non-pure expression
			//     (Checker.getQuickTypeOfExpression returns the asserted type without checking the operand);
			//  2. a call-like expression is reachable along the contextual-type-propagating spine
			//     (querying an inner generic call first can cause inferTypeArguments -> getContextualType ->
			//     getResolvedSignature(node) to re-enter resolveCall(innerCall) with
			//     InferenceFlagsNoConstraintChecks, skipping generic constraint checks).
			if hasQuickAssertionContextSensitiveInner(reportNode, 0) || hasContextualCallLikeSpine(reportNode, 0) {
				if !calleeChecked {
					calleeChecked = true
					if utils.IsTypeAnyType(typeChecker.GetTypeAtLocation(callee)) {
						return
					}
				}
				parameterType := signature.getParameterType(typeChecker, node, index, hasConsumedArguments)
				if parameterType == nil || utils.IsTypeFlagSet(parameterType, checker.TypeFlagsAny|checker.TypeFlagsUnknown) {
					continue
				}
				argumentType := typeChecker.GetTypeAtLocation(reportNode)
				if !utils.IsTypeAnyType(argumentType) && (!utils.IsTypeReference(argumentType) || !utils.IsTypeReference(parameterType) || argumentType.Target() != parameterType.Target()) {
					continue
				}
				_, _, unsafe := utils.IsUnsafeAssignment(argumentType, parameterType, typeChecker, reportNode)
				if unsafe {
					ctx.ReportNode(reportNode, buildUnsafeArgumentMessage(typeChecker, argumentType, parameterType))
				}
				continue
			}

			argumentType := typeChecker.GetTypeAtLocation(reportNode)
			if !isPotentiallyUnsafeType(typeChecker, argumentType) {
				continue
			}

			// ignore any-typed calls as these are caught by no-unsafe-call
			if !calleeChecked {
				calleeChecked = true
				if utils.IsTypeAnyType(typeChecker.GetTypeAtLocation(callee)) {
					return
				}
			}

			parameterType := signature.getParameterType(typeChecker, node, index, hasConsumedArguments)
			if parameterType == nil || utils.IsTypeFlagSet(parameterType, checker.TypeFlagsAny|checker.TypeFlagsUnknown) {
				continue
			}

			if !utils.IsTypeAnyType(argumentType) && (!utils.IsTypeReference(argumentType) || !utils.IsTypeReference(parameterType) || argumentType.Target() != parameterType.Target()) {
				continue
			}

			_, _, unsafe := utils.IsUnsafeAssignment(
				argumentType,
				parameterType,
				typeChecker,
				reportNode,
			)
			if unsafe {
				ctx.ReportNode(reportNode, buildUnsafeArgumentMessage(typeChecker, argumentType, parameterType))
			}
		}
	}
}

var NoUnsafeArgumentRule = rule.CreateRule(rule.Rule{
	Name:             "no-unsafe-argument",
	Schema:           rule.EmptyArraySchema,
	RequiresTypeInfo: true,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		isJSX := ctx.SourceFile != nil && ctx.SourceFile.LanguageVariant == core.LanguageVariantJSX
		jsxDepth := 0
		jsxFuncDepth := 0

		listeners := rule.RuleListeners{
			ast.KindCallExpression: func(node *ast.Node) {
				checkUnsafeArguments(ctx, node.Arguments(), node.Expression(), node, jsxFuncDepth > 0)
			},
			ast.KindNewExpression: func(node *ast.Node) {
				checkUnsafeArguments(ctx, node.Arguments(), node.Expression(), node, jsxFuncDepth > 0)
			},
			ast.KindTaggedTemplateExpression: func(node *ast.Node) {
				expr := node.AsTaggedTemplateExpression()
				template := expr.Template
				if ast.IsTemplateExpression(template) {
					spans := template.AsTemplateExpression().TemplateSpans.Nodes
					if len(spans) == 0 {
						return
					}
					var argBuf [8]*ast.Node
					var args []*ast.Node
					if len(spans) <= len(argBuf) {
						args = argBuf[:len(spans)]
					} else {
						args = make([]*ast.Node, len(spans))
					}
					for i, span := range spans {
						args[i] = span.Expression()
					}
					checkUnsafeArguments(ctx, args, expr.Tag, node, jsxFuncDepth > 0)
				}
			},
		}

		if isJSX {
			var jsxFuncStack []bool
			enterJsx := func(*ast.Node) {
				jsxDepth++
			}
			exitJsx := func(*ast.Node) {
				jsxDepth--
			}
			enterFunc := func(*ast.Node) {
				inJsx := jsxDepth > 0
				jsxFuncStack = append(jsxFuncStack, inJsx)
				if inJsx {
					jsxFuncDepth++
				}
			}
			exitFunc := func(*ast.Node) {
				last := len(jsxFuncStack) - 1
				if jsxFuncStack[last] {
					jsxFuncDepth--
				}
				jsxFuncStack = jsxFuncStack[:last]
			}

			listeners[ast.KindJsxElement] = enterJsx
			listeners[rule.ListenerOnExit(ast.KindJsxElement)] = exitJsx
			listeners[ast.KindJsxSelfClosingElement] = enterJsx
			listeners[rule.ListenerOnExit(ast.KindJsxSelfClosingElement)] = exitJsx
			for _, kind := range [...]ast.Kind{
				ast.KindArrowFunction,
				ast.KindFunctionExpression,
				ast.KindMethodDeclaration,
				ast.KindGetAccessor,
				ast.KindSetAccessor,
			} {
				listeners[kind] = enterFunc
				listeners[rule.ListenerOnExit(kind)] = exitFunc
			}
		}

		return listeners
	},
})
