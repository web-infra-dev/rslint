package utils

import "github.com/microsoft/TypeScript/tsc/shim/ast"

// TypeQueryThisRoot returns the root `this` node of a TypeQuery expression
// (`typeof this`, `typeof this.foo`, `typeof this.foo.bar`), or nil if
// typeQuery is not a `typeof this...` query.
//
// In tsgo's AST, `typeof this` represents its root operand as either a
// KindThisType or a KindIdentifier with text "this", optionally nested under
// the left/receiver side of QualifiedName or PropertyAccessExpression chains.
func TypeQueryThisRoot(typeQuery *ast.Node) *ast.Node {
	if typeQuery == nil || typeQuery.Kind != ast.KindTypeQuery {
		return nil
	}
	tq := typeQuery.AsTypeQueryNode()
	if tq == nil {
		return nil
	}
	cur := tq.ExprName
	for cur != nil {
		switch cur.Kind {
		case ast.KindQualifiedName:
			qn := cur.AsQualifiedName()
			if qn == nil {
				return nil
			}
			cur = qn.Left
		case ast.KindPropertyAccessExpression:
			pa := cur.AsPropertyAccessExpression()
			if pa == nil {
				return nil
			}
			cur = pa.Expression
		case ast.KindThisType:
			return cur
		case ast.KindIdentifier:
			if cur.AsIdentifier().Text == "this" {
				return cur
			}
			return nil
		default:
			return nil
		}
	}
	return nil
}
