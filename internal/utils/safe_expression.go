package utils

import "github.com/microsoft/TypeScript/tsc/shim/ast"

// maxPureSubtreeNodes bounds the AST walk used to verify that an expression is
// a self-contained pure constant/literal tree. Larger trees conservatively fall
// back to the TypeChecker.
const maxPureSubtreeNodes = 64

// SkipSafeParensAndConstAssertions unwraps ParenthesizedExpression and
// `as const` / `<const>` assertions while every visited wrapper and inner node
// has a non-nil parent and is free of NodeFlagsInWithStatement and
// NodeFlagsJSDoc.
//
// In JS files, JSDoc `@type` and `@satisfies` casts are parsed by tsgo as
// reparsed AsExpression and SatisfiesExpression nodes rather than
// ParenthesizedExpression nodes, so they are naturally not unwrapped here.
// NodeFlagsJSDoc additionally guards nodes parsed inside JSDoc comments.
func SkipSafeParensAndConstAssertions(node *ast.Node) *ast.Node {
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

// IsGuaranteedSafePrimitiveExpression reports whether evaluating node via
// Checker.GetTypeAtLocation is syntactically guaranteed to:
//  1. yield a primitive type, a union of primitive types, or `never` — never
//     `any` (TypeFlagsAny, including errorType), `any[]`, a TypeReference
//     (ObjectFlagsReference), or an object/thenable, even when
//     strictNullChecks or noImplicitAny is disabled;
//  2. perform no checker side effects observable by subsequent
//     GetTypeAtLocation queries. Operands are restricted to strictly
//     self-contained pure constant/literal expression trees (no identifiers,
//     calls, property/element accesses, object/array literals, functions,
//     classes, or JSX); `void` is exempt because Checker.checkVoidExpression
//     defers its operand without checking it during GetTypeAtLocation.
//
// TemplateExpression is excluded because const/contextual template literal
// types can overflow cross-product limits (TS2590) and yield errorType; use
// IsGuaranteedSafePlainTemplate where no contextual or const context can exist.
func IsGuaranteedSafePrimitiveExpression(node *ast.Node) bool {
	return isGuaranteedSafeExpression(node, false)
}

// IsGuaranteedSafeNonGenericExpression reports whether evaluating node via
// Checker.GetTypeAtLocation is syntactically guaranteed to yield neither `any`
// (TypeFlagsAny, including errorType), `any[]`, nor a generic TypeReference
// with type arguments (so IsUnsafeAssignment can never report on it), with no
// observable checker side effects.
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

// IsGuaranteedSafePlainTemplate reports whether node (possibly wrapped in
// parentheses, never `as const`) is an untagged TemplateExpression in
// expression context whose substitutions are strictly self-contained pure
// constant/literal expression trees.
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
	// Mirror Checker.isConstContext and Checker.isTemplateLiteralContext upward
	// walks so tagged templates, enclosing `as const` containers, and
	// element-access template contexts are rejected even when called on an inner
	// node directly.
	for cur := outer; cur != nil && cur.Parent != nil; {
		parent := cur.Parent
		if ast.IsConstAssertion(parent) {
			return false
		}
		if ast.IsTaggedTemplateExpression(parent) && parent.AsTaggedTemplateExpression().Template == cur {
			return false
		}
		if ast.IsElementAccessExpression(parent) && parent.AsElementAccessExpression().ArgumentExpression == cur {
			return false
		}
		switch parent.Kind {
		case ast.KindParenthesizedExpression,
			ast.KindArrayLiteralExpression,
			ast.KindSpreadElement:
			cur = parent
			continue
		case ast.KindPropertyAssignment,
			ast.KindShorthandPropertyAssignment,
			ast.KindTemplateSpan:
			cur = parent.Parent
			continue
		}
		break
	}
	spans := node.AsTemplateExpression().TemplateSpans
	if spans == nil {
		return true
	}
	remaining := maxPureSubtreeNodes
	for _, span := range spans.Nodes {
		if !isPureConstantSubtree(span.Expression(), &remaining) {
			return false
		}
	}
	return true
}

func isGuaranteedSafeExpression(node *ast.Node, allowRegExp bool) bool {
	node = SkipSafeParensAndConstAssertions(node)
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
		remaining := maxPureSubtreeNodes
		return isPureConstantSubtree(node.Expression(), &remaining)
	case ast.KindPrefixUnaryExpression:
		prefix := node.AsPrefixUnaryExpression()
		switch prefix.Operator {
		case ast.KindExclamationToken,
			ast.KindPlusToken,
			ast.KindMinusToken,
			ast.KindTildeToken:
			// `!` always yields boolean/never; `+` always yields number/never;
			// `-` and `~` always yield number, bigint, number|bigint, or never.
			remaining := maxPureSubtreeNodes
			return isPureConstantSubtree(prefix.Operand, &remaining)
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
			return isPureConstantSubtree(binary.Left, &remaining) &&
				isPureConstantSubtree(binary.Right, &remaining)
		}
	}
	return false
}

// isPureConstantSubtree reports whether node is a strictly self-contained pure
// constant/literal expression tree whose checking cannot trigger symbol
// lookups, call resolution, forward-reference evaluation, or contextual typing
// side effects.
//
// Identifiers, calls, `new`, property/element accesses, tagged templates,
// object/array literals, functions, classes, and JSX are all rejected.
func isPureConstantSubtree(node *ast.Node, remaining *int) bool {
	if node == nil || *remaining <= 0 {
		return false
	}
	if node.Flags&(ast.NodeFlagsInWithStatement|ast.NodeFlagsJSDoc) != 0 {
		return false
	}
	*remaining--

	switch node.Kind {
	case ast.KindNumericLiteral,
		ast.KindStringLiteral,
		ast.KindNoSubstitutionTemplateLiteral,
		ast.KindBigIntLiteral,
		ast.KindTrueKeyword,
		ast.KindFalseKeyword,
		ast.KindNullKeyword,
		ast.KindRegularExpressionLiteral:
		return true
	case ast.KindVoidExpression:
		// checkVoidExpression does not check its operand during GetTypeAtLocation.
		return true
	case ast.KindParenthesizedExpression:
		return isPureConstantSubtree(node.Expression(), remaining)
	case ast.KindAsExpression, ast.KindTypeAssertionExpression:
		if !ast.IsConstAssertion(node) {
			return false
		}
		return isPureConstantSubtree(node.Expression(), remaining)
	case ast.KindTypeOfExpression, ast.KindDeleteExpression:
		return isPureConstantSubtree(node.Expression(), remaining)
	case ast.KindPrefixUnaryExpression:
		prefix := node.AsPrefixUnaryExpression()
		switch prefix.Operator {
		case ast.KindExclamationToken,
			ast.KindPlusToken,
			ast.KindMinusToken,
			ast.KindTildeToken:
			return isPureConstantSubtree(prefix.Operand, remaining)
		}
		return false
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
			return isPureConstantSubtree(binary.Left, remaining) &&
				isPureConstantSubtree(binary.Right, remaining)
		}
		return false
	case ast.KindTemplateExpression:
		spans := node.AsTemplateExpression().TemplateSpans
		if spans == nil {
			return true
		}
		for _, span := range spans.Nodes {
			if !isPureConstantSubtree(span.Expression(), remaining) {
				return false
			}
		}
		return true
	}
	return false
}
