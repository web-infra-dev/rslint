package staticeval

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/utils"
)

// HasStaticAccessExpressionKey reports whether a member has a statically known
// JavaScript property key. String/number keys use the evaluator's ordinary
// ToPropertyKey path; Symbol keys remain first-class static values so aliases,
// conditionals, and allowed Symbol calls compose through the same evaluator.
func (staticEvaluator *StaticStringEvaluator) HasStaticAccessExpressionKey(node *ast.Node) bool {
	if staticEvaluator == nil || node == nil {
		return false
	}
	if node.Kind != ast.KindElementAccessExpression {
		_, known := utils.AccessExpressionStaticName(node)
		return known
	}
	expression := node.AsElementAccessExpression().ArgumentExpression
	return staticEvaluator.hasStaticPropertyKeyExpression(expression)
}

// HasStaticComputedPropertyKey reports whether a ComputedPropertyName has a
// statically known JavaScript property key (a string-convertible primitive or
// a known static Symbol value).
func (staticEvaluator *StaticStringEvaluator) HasStaticComputedPropertyKey(node *ast.Node) bool {
	if staticEvaluator == nil || node == nil || node.Kind != ast.KindComputedPropertyName {
		return false
	}
	return staticEvaluator.hasStaticPropertyKeyExpression(node.AsComputedPropertyName().Expression)
}

func (staticEvaluator *StaticStringEvaluator) hasStaticPropertyKeyExpression(expression *ast.Node) bool {
	if value := staticEvaluator.evalValue(expression); value.ok {
		if _, isSymbol := value.value.(staticSymbolValue); isSymbol {
			return true
		}
		_, known := staticValueToString(value.value)
		return known
	}
	return false
}
