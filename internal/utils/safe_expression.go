package utils

import "github.com/microsoft/TypeScript/tsc/shim/ast"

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
		switch node.Kind {
		case ast.KindParenthesizedExpression:
			node = node.Expression()
			continue
		case ast.KindAsExpression, ast.KindTypeAssertionExpression:
			if ast.IsConstAssertion(node) {
				node = node.Expression()
				continue
			}
		}
		return node
	}
	return nil
}

// IsGuaranteedSafePrimitiveExpression reports whether evaluating node via
// Checker.GetTypeAtLocation is syntactically guaranteed to:
//  1. yield a primitive type or `never` — never `any` (TypeFlagsAny, including
//     errorType), `any[]`, a TypeReference (ObjectFlagsReference), or an
//     object/thenable, even when strictNullChecks or noImplicitAny is disabled;
//  2. perform no checker side effects observable by subsequent
//     GetTypeAtLocation queries.
//
// Accepts guaranteed-safe primitive literals, `void` expressions (whose operand
// Checker.checkVoidExpression defers without checking), and `!`/`+`/`-`/`~`
// prefix unary chains terminating in a safe literal, RegExp literal, or `void`
// expression, all optionally wrapped in parentheses or `as const` / `<const>`
// assertions.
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

func isGuaranteedSafeExpression(node *ast.Node, allowRegExp bool) bool {
	outer := node
	insideUnaryOp := false
	for node != nil {
		if node.Parent == nil || node.Flags&(ast.NodeFlagsInWithStatement|ast.NodeFlagsJSDoc) != 0 {
			return false
		}
		switch node.Kind {
		case ast.KindNumericLiteral,
			ast.KindStringLiteral,
			ast.KindBigIntLiteral,
			ast.KindTrueKeyword,
			ast.KindFalseKeyword,
			ast.KindNullKeyword:
			return ast.IsInExpressionContext(outer)
		case ast.KindNoSubstitutionTemplateLiteral:
			return (node.Parent.Kind != ast.KindTaggedTemplateExpression ||
				node.Parent.AsTaggedTemplateExpression().Template != node) &&
				ast.IsInExpressionContext(outer)
		case ast.KindRegularExpressionLiteral:
			return (allowRegExp || insideUnaryOp) && ast.IsInExpressionContext(outer)
		case ast.KindVoidExpression:
			// checkVoidExpression defers checking its operand and returns
			// undefinedWideningType without inspecting inner expressions.
			return ast.IsInExpressionContext(outer)
		case ast.KindParenthesizedExpression:
			node = node.Expression()
			continue
		case ast.KindAsExpression, ast.KindTypeAssertionExpression:
			if !ast.IsConstAssertion(node) {
				return false
			}
			node = node.Expression()
			continue
		case ast.KindPrefixUnaryExpression:
			prefix := node.AsPrefixUnaryExpression()
			switch prefix.Operator {
			case ast.KindExclamationToken,
				ast.KindPlusToken,
				ast.KindMinusToken,
				ast.KindTildeToken:
				// `!` always yields boolean; `+`, `-`, `~` on literals/void/RegExp
				// always yield number or bigint (never a union or `any`).
				insideUnaryOp = true
				node = prefix.Operand
				continue
			}
			return false
		default:
			return false
		}
	}
	return false
}
