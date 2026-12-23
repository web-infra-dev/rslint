package promiseutil

import "github.com/microsoft/TypeScript/tsc/shim/ast"

const skipTransparent = ast.OEKParentheses

// IsMemberCall reports whether node is a call expression whose callee is a
// non-computed dotted member with the given name, mirroring the simple
// MemberExpression checks in eslint-plugin-promise.
func IsMemberCall(node *ast.Node, memberName string) bool {
	if node == nil || !ast.IsCallExpression(node) {
		return false
	}
	callee := ast.SkipOuterExpressions(node.AsCallExpression().Expression, skipTransparent)
	if callee == nil || !ast.IsPropertyAccessExpression(callee) {
		return false
	}
	name := callee.AsPropertyAccessExpression().Name()
	return name != nil && ast.IsIdentifier(name) && name.AsIdentifier().Text == memberName
}

// memberAccessParts returns the receiver object and property node for a
// PropertyAccessExpression or ElementAccessExpression, mirroring ESTree's
// unified MemberExpression (both dotted and bracket access).
func memberAccessParts(node *ast.Node) (object *ast.Node, property *ast.Node, ok bool) {
	if node == nil {
		return nil, nil, false
	}
	switch node.Kind {
	case ast.KindPropertyAccessExpression:
		prop := node.AsPropertyAccessExpression()
		return prop.Expression, prop.Name(), true
	case ast.KindElementAccessExpression:
		elem := node.AsElementAccessExpression()
		return elem.Expression, ast.SkipOuterExpressions(elem.ArgumentExpression, skipTransparent), true
	default:
		return nil, nil, false
	}
}

// IsPromiseLikeCall mirrors eslint-plugin-promise's lib/is-promise helper.
// It recognizes .then/.catch/.finally chains, chained calls on a promise
// (including computed element-access calls), and Promise static calls, except
// Promise.withResolvers, which upstream intentionally excludes.
func IsPromiseLikeCall(node *ast.Node) bool {
	if node == nil || !ast.IsCallExpression(node) {
		return false
	}
	callee := ast.SkipOuterExpressions(node.AsCallExpression().Expression, skipTransparent)
	rawObj, propNode, ok := memberAccessParts(callee)
	if !ok {
		return false
	}
	name := ""
	if propNode != nil && ast.IsIdentifier(propNode) {
		name = propNode.AsIdentifier().Text
	}
	if name == "then" || name == "catch" || name == "finally" {
		return true
	}
	object := ast.SkipOuterExpressions(rawObj, skipTransparent)
	if IsPromiseLikeCall(object) {
		return true
	}
	return object != nil && ast.IsIdentifier(object) && object.AsIdentifier().Text == "Promise" && IsPromiseStatic(name)
}

func IsPromiseStatic(name string) bool {
	switch name {
	case "all", "allSettled", "any", "race", "reject", "resolve":
		return true
	default:
		return false
	}
}

// IsMemberCallWithObjectName mirrors eslint-plugin-promise's lib/is-member-call-with-object-name.
// It reports whether node is a call expression whose callee's root object is an identifier
// named objectName, following both dotted and computed member chains recursively.
func IsMemberCallWithObjectName(objectName string, node *ast.Node) bool {
	if node == nil || !ast.IsCallExpression(node) {
		return false
	}
	callee := ast.SkipOuterExpressions(node.AsCallExpression().Expression, skipTransparent)
	rawObj, _, ok := memberAccessParts(callee)
	if !ok {
		return false
	}
	obj := ast.SkipOuterExpressions(rawObj, skipTransparent)
	if obj == nil {
		return false
	}
	if ast.IsIdentifier(obj) && obj.AsIdentifier().Text == objectName {
		return true
	}
	return IsMemberCallWithObjectName(objectName, obj)
}
