package utils

import "github.com/microsoft/TypeScript/tsc/shim/ast"

// maxPureSubtreeNodes bounds the AST walk used to verify that an expression's
// operands contain no context-sensitive syntax (functions/classes/methods).
// Larger subtrees conservatively fall back to the TypeChecker.
const maxPureSubtreeNodes = 64

// IsGuaranteedSafePrimitiveExpression reports whether evaluating node via
// Checker.GetTypeAtLocation is syntactically guaranteed to:
//  1. yield a primitive type, a union of primitive types, or `never` — never
//     `any` (TypeFlagsAny, including errorType), `any[]`, a TypeReference
//     (ObjectFlagsReference), or an object/thenable, even when
//     strictNullChecks or noImplicitAny is disabled;
//  2. perform no contextual-typing side effects observable by subsequent
//     GetTypeAtLocation queries on inner nodes.
//
// Parentheses and `as const` / `<const>` assertions are unwrapped only while
// every wrapper and inner node is free of NodeFlagsInWithStatement and
// NodeFlagsJSDoc. TemplateExpression is excluded because const/contextual
// template literal types can overflow cross-product limits (TS2590) and yield
// errorType; use IsGuaranteedSafePlainTemplate where no contextual or const
// context can exist.
func IsGuaranteedSafePrimitiveExpression(node *ast.Node) bool {
	return isGuaranteedSafeExpression(node, false)
}

// IsGuaranteedSafeNonGenericExpression reports whether evaluating node via
// Checker.GetTypeAtLocation is syntactically guaranteed to yield neither `any`
// (TypeFlagsAny, including errorType), `any[]`, nor a generic TypeReference
// with type arguments (so IsUnsafeAssignment can never report on it), with no
// observable contextual-typing side effects.
//
// In addition to IsGuaranteedSafePrimitiveExpression, this accepts
// RegularExpressionLiteral: `Checker.globalRegExpType` is resolved via
// `getGlobalType("RegExp", 0)` and therefore has zero type arguments even when
// TypeScript sets ObjectFlagsReference for its implicit `this` type parameter,
// and has no child expressions. Callers that care about thenable types (such as
// async return checks) should prefer IsGuaranteedSafePrimitiveExpression in
// case global `RegExp` is augmented with a `.then` method.
func IsGuaranteedSafeNonGenericExpression(node *ast.Node) bool {
	return isGuaranteedSafeExpression(node, true)
}

// IsGuaranteedSafeRegExpLiteral reports whether node (possibly wrapped in
// parentheses or `as const` / `<const>`) is a RegularExpressionLiteral in
// expression context outside `with` statements and JSDoc casts.
func IsGuaranteedSafeRegExpLiteral(node *ast.Node) bool {
	node = unwrapSafeParensAndConstAssertions(node)
	return node != nil &&
		node.Kind == ast.KindRegularExpressionLiteral &&
		ast.IsInExpressionContext(node)
}

// IsGuaranteedSafePlainTemplate reports whether node (possibly wrapped in
// parentheses, never `as const`) is an untagged TemplateExpression in
// expression context whose substitutions contain no context-sensitive syntax.
//
// Callers MUST only use this in positions syntactically guaranteed to have no
// contextual type and no enclosing const context (e.g. an unannotated
// non-destructuring non-JS VariableDeclaration or non-static
// PropertyDeclaration initializer, or a return expression in an unannotated
// non-contextual non-JS function). Under that precondition, TypeScript's
// checkTemplateExpression cannot enter getTemplateLiteralType and is guaranteed
// to yield `string` or a string literal type.
func IsGuaranteedSafePlainTemplate(node *ast.Node) bool {
	outer := node
	for node != nil {
		if node.Parent == nil || node.Flags&(ast.NodeFlagsInWithStatement|ast.NodeFlagsJSDoc) != 0 {
			return false
		}
		if node.Kind == ast.KindParenthesizedExpression {
			node = node.Expression()
			continue
		}
		break
	}
	if node == nil || node.Kind != ast.KindTemplateExpression || !ast.IsInExpressionContext(node) {
		return false
	}
	// Defensively reject tagged templates, const assertions, and element-access
	// template literal contexts even if a caller passed an inner node directly.
	for cur := outer; cur != nil && cur.Parent != nil; cur = cur.Parent {
		parent := cur.Parent
		if parent.Kind == ast.KindParenthesizedExpression {
			continue
		}
		if ast.IsConstAssertion(parent) {
			return false
		}
		if ast.IsTaggedTemplateExpression(parent) && parent.AsTaggedTemplateExpression().Template == cur {
			return false
		}
		if ast.IsElementAccessExpression(parent) && parent.AsElementAccessExpression().ArgumentExpression == cur {
			return false
		}
		break
	}
	spans := node.AsTemplateExpression().TemplateSpans
	if spans == nil {
		return true
	}
	remaining := maxPureSubtreeNodes
	for _, span := range spans.Nodes {
		if !isPureSubtree(span.Expression(), &remaining) {
			return false
		}
	}
	return true
}

func unwrapSafeParensAndConstAssertions(node *ast.Node) *ast.Node {
	for node != nil {
		if node.Parent == nil || node.Flags&(ast.NodeFlagsInWithStatement|ast.NodeFlagsJSDoc) != 0 {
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

func isGuaranteedSafeExpression(node *ast.Node, allowRegExp bool) bool {
	node = unwrapSafeParensAndConstAssertions(node)
	if node == nil {
		return false
	}
	if IsGuaranteedSafeLiteral(node) {
		return true
	}
	if !ast.IsInExpressionContext(node) {
		return false
	}
	switch node.Kind {
	case ast.KindRegularExpressionLiteral:
		return allowRegExp
	case ast.KindVoidExpression:
		// checkVoidExpression defers checking its operand and returns
		// undefinedWideningType without inspecting inner expressions.
		return true
	case ast.KindTypeOfExpression, ast.KindDeleteExpression:
		// checkTypeOfExpression always returns typeofType (union of string
		// literals); checkDeleteExpression always returns booleanType.
		return hasNoContextSensitiveChildExpr(node.Expression())
	case ast.KindPrefixUnaryExpression:
		prefix := node.AsPrefixUnaryExpression()
		switch prefix.Operator {
		case ast.KindExclamationToken,
			ast.KindPlusToken,
			ast.KindMinusToken,
			ast.KindTildeToken,
			ast.KindPlusPlusToken,
			ast.KindMinusMinusToken:
			// `!` always yields boolean/never; `+` always yields number/never;
			// `-`, `~`, `++`, `--` always yield number, bigint, number|bigint,
			// or never (even on `any` or error operands).
			return hasNoContextSensitiveChildExpr(prefix.Operand)
		}
	case ast.KindPostfixUnaryExpression:
		postfix := node.AsPostfixUnaryExpression()
		switch postfix.Operator {
		case ast.KindPlusPlusToken, ast.KindMinusMinusToken:
			// Postfix `++`/`--` always yield number, bigint, number|bigint, or never.
			return hasNoContextSensitiveChildExpr(postfix.Operand)
		}
	case ast.KindBinaryExpression:
		binary := node.AsBinaryExpression()
		if binary.OperatorToken == nil {
			return false
		}
		switch binary.OperatorToken.Kind {
		case ast.KindEqualsEqualsEqualsToken,
			ast.KindExclamationEqualsEqualsToken,
			ast.KindEqualsEqualsToken,
			ast.KindExclamationEqualsToken,
			ast.KindLessThanToken,
			ast.KindLessThanEqualsToken,
			ast.KindGreaterThanToken,
			ast.KindGreaterThanEqualsToken,
			ast.KindInstanceOfKeyword,
			ast.KindInKeyword:
			// Comparisons, relational operators, `instanceof`, and `in` always
			// yield boolean (or silentNeverType for `instanceof`/`in`).
			// Arithmetic operators (`+`, `-`, `*`, etc.) are intentionally
			// excluded because they can yield `any` or errorType (e.g. `any + any`,
			// `1n - 1`).
			remaining := maxPureSubtreeNodes
			return isPureSubtree(binary.Left, &remaining) && isPureSubtree(binary.Right, &remaining)
		}
	}
	return false
}

func hasNoContextSensitiveChildExpr(node *ast.Node) bool {
	remaining := maxPureSubtreeNodes
	return isPureSubtree(node, &remaining)
}

// isPureSubtree reports whether node contains no function-like or class nodes
// whose checking could perform contextual parameter/binding-element typing
// observable by later GetTypeAtLocation queries.
func isPureSubtree(node *ast.Node, remaining *int) bool {
	if node == nil {
		return true
	}
	if *remaining <= 0 {
		return false
	}
	*remaining--

	switch node.Kind {
	case ast.KindVoidExpression:
		// checkVoidExpression does not check its operand during GetTypeAtLocation.
		return true
	case ast.KindArrowFunction,
		ast.KindFunctionExpression,
		ast.KindFunctionDeclaration,
		ast.KindMethodDeclaration,
		ast.KindGetAccessor,
		ast.KindSetAccessor,
		ast.KindClassExpression,
		ast.KindClassDeclaration:
		return false
	}

	ok := true
	node.ForEachChild(func(child *ast.Node) bool {
		if !isPureSubtree(child, remaining) {
			ok = false
			return true
		}
		return false
	})
	return ok
}
