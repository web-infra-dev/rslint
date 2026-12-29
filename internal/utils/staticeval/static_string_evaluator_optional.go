package staticeval

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/utils"
)

func (state *staticEvaluationState) optionalChainShortCircuits(node *ast.Node, staticEvaluator *StaticStringEvaluator) bool {
	if node == nil || !ast.IsOptionalChain(node) {
		return false
	}
	if result, found := state.optionalShortCircuits[node]; found {
		return result
	}
	result := state.computeOptionalChainShortCircuit(node, staticEvaluator)
	if state.optionalShortCircuits == nil {
		state.optionalShortCircuits = make(map[*ast.Node]bool)
	}
	state.optionalShortCircuits[node] = result
	return result
}

func (state *staticEvaluationState) computeOptionalChainShortCircuit(node *ast.Node, staticEvaluator *StaticStringEvaluator) bool {
	var input *ast.Node
	switch node.Kind {
	case ast.KindPropertyAccessExpression:
		if staticEvaluator.primitiveConstantsOnly {
			if name := node.AsPropertyAccessExpression().Name(); name != nil && name.Kind == ast.KindPrivateIdentifier {
				return false
			}
		}
		input = utils.AccessExpressionObject(node)
	case ast.KindElementAccessExpression:
		if staticEvaluator.requirePureEvaluation &&
			!staticEvaluator.evalCoercionOperand(node.AsElementAccessExpression().ArgumentExpression).ok {
			return false
		}
		input = utils.AccessExpressionObject(node)
	case ast.KindCallExpression:
		if staticEvaluator.primitiveConstantsOnly {
			return false
		}
		input = node.AsCallExpression().Expression
	case ast.KindNonNullExpression:
		input = node.AsNonNullExpression().Expression
	default:
		return false
	}
	if state.optionalChainShortCircuits(input, staticEvaluator) {
		return true
	}
	if !ast.IsOptionalChainRoot(node) {
		return false
	}
	value := staticEvaluator.evalValue(input)
	return value.ok && staticValueNullish(value.value)
}
