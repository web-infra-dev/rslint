package utils

import "github.com/microsoft/TypeScript/tsc/shim/ast"

// VisitReferenceChildren traverses only child subtrees of node that can contain
// reference-position identifiers, skipping leaf tokens, JSDoc comment syntax,
// empty/debugger/import/break/continue statements, and non-computed
// property/qualified/JSX-attribute names.
//
// Like node.ForEachChild, it never passes a nil child to visit and stops
// immediately, returning true, as soon as visit returns true.
func VisitReferenceChildren(node *ast.Node, visit func(*ast.Node) bool) bool {
	if node == nil || node.Kind <= ast.KindLastToken ||
		node.Kind == ast.KindJSDoc || node.Flags&ast.NodeFlagsJSDoc != 0 {
		return false
	}
	switch node.Kind {
	case ast.KindEmptyStatement,
		ast.KindDebuggerStatement,
		ast.KindImportDeclaration,
		ast.KindBreakStatement,
		ast.KindContinueStatement:
		return false
	case ast.KindPropertyAccessExpression:
		if pa := node.AsPropertyAccessExpression(); pa != nil && pa.Expression != nil {
			return visit(pa.Expression)
		}
		return false
	case ast.KindPropertyAssignment:
		if pa := node.AsPropertyAssignment(); pa != nil {
			if mods := pa.Modifiers(); mods != nil {
				for _, mod := range mods.Nodes {
					if visit(mod) {
						return true
					}
				}
			}
			if name := pa.Name(); name != nil && name.Kind == ast.KindComputedPropertyName {
				if visit(name) {
					return true
				}
			}
			if pa.Type != nil && visit(pa.Type) {
				return true
			}
			if pa.Initializer != nil {
				return visit(pa.Initializer)
			}
		}
		return false
	case ast.KindQualifiedName:
		if qn := node.AsQualifiedName(); qn != nil && qn.Left != nil {
			return visit(qn.Left)
		}
		return false
	case ast.KindJsxAttribute:
		if attr := node.AsJsxAttribute(); attr != nil && attr.Initializer != nil {
			return visit(attr.Initializer)
		}
		return false
	}
	return node.ForEachChild(visit)
}
