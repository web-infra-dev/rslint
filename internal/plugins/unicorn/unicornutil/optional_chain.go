package unicornutil

import "github.com/microsoft/TypeScript/tsc/shim/ast"

// HasOptionalChainElement reports whether node's callee/object path contains
// an optional-chain link. Its transparent-node list is deliberately closed:
// tsgo's ParenthesizedExpression plus the four TypeScript assertion wrappers
// (as, satisfies, non-null, and angle-bracket assertions).
// Call arguments and element-access keys are deliberately outside the path.
func HasOptionalChainElement(node *ast.Node) bool {
	return hasOptionalChainElement(node, true, false)
}

// HasUnparenthesizedOptionalChainElement reports whether node's callee/object
// path contains an optional-chain link that is not isolated by parentheses.
// TypeScript assertion wrappers without surrounding parentheses remain
// transparent, matching Unicorn's hasUnparenthesizedOptionalChainElement helper.
func HasUnparenthesizedOptionalChainElement(node *ast.Node) bool {
	return hasOptionalChainElement(node, false, false)
}

// HasOptionalChainElementThroughInstantiation also follows TypeScript
// instantiation expressions such as f<T>.
func HasOptionalChainElementThroughInstantiation(node *ast.Node) bool {
	return hasOptionalChainElement(node, true, true)
}

func hasOptionalChainElement(node *ast.Node, skipParentheses bool, throughInstantiation bool) bool {
	for node != nil {
		switch node.Kind {
		case ast.KindParenthesizedExpression:
			if !skipParentheses {
				return false
			}
			node = node.Expression()
		case ast.KindAsExpression,
			ast.KindSatisfiesExpression,
			ast.KindNonNullExpression,
			ast.KindTypeAssertionExpression:
			node = node.Expression()
		case ast.KindExpressionWithTypeArguments:
			if !throughInstantiation {
				return false
			}
			node = node.Expression()
		case ast.KindCallExpression:
			if ast.IsOptionalChain(node) {
				return true
			}
			node = node.AsCallExpression().Expression
		case ast.KindPropertyAccessExpression:
			if ast.IsOptionalChain(node) {
				return true
			}
			node = node.AsPropertyAccessExpression().Expression
		case ast.KindElementAccessExpression:
			if ast.IsOptionalChain(node) {
				return true
			}
			node = node.AsElementAccessExpression().Expression
		default:
			return false
		}
	}
	return false
}
