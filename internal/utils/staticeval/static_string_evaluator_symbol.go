// cspell:ignore unscopables

package staticeval

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/utils"
)

type staticSymbolKind uint8

const (
	staticSymbolWellKnown staticSymbolKind = iota
	staticSymbolRegistry
)

type staticSymbolValue struct {
	kind staticSymbolKind
	key  string
}

var staticWellKnownSymbolNames = map[string]struct{}{
	"asyncIterator": {}, "hasInstance": {}, "isConcatSpreadable": {},
	"iterator": {}, "match": {}, "matchAll": {}, "replace": {},
	"search": {}, "species": {}, "split": {}, "toPrimitive": {},
	"toStringTag": {}, "unscopables": {}, "dispose": {}, "asyncDispose": {},
}

func (staticEvaluator *StaticStringEvaluator) evalWellKnownSymbolMember(node *ast.Node) staticEvalResult {
	if name, ok := utils.AccessExpressionStaticName(node); ok {
		if _, wellKnown := staticWellKnownSymbolNames[name]; !wellKnown {
			return staticEvalResult{}
		}
	}
	object := utils.SkipAssertionsAndParens(utils.AccessExpressionObject(node))
	if !staticEvaluator.isBuiltinValue(object, "Symbol") {
		return staticEvalResult{}
	}
	name, ok := staticEvaluator.evalAccessExpressionKey(node)
	if !ok {
		return staticEvalResult{}
	}
	if _, ok := staticWellKnownSymbolNames[name]; !ok {
		return staticEvalResult{}
	}
	return staticEvalResult{
		value: staticSymbolValue{kind: staticSymbolWellKnown, key: name},
		ok:    true,
	}
}

func (staticEvaluator *StaticStringEvaluator) evalSymbolCall(node *ast.Node) staticEvalResult {
	callee := utils.SkipAssertionsAndParens(node.AsCallExpression().Expression)
	if callee == nil {
		return staticEvalResult{}
	}
	if ast.IsAccessExpression(callee) {
		if name, ok := utils.AccessExpressionStaticName(callee); ok && name != "for" && name != "keyFor" {
			return staticEvalResult{}
		}
	}
	method, ok := staticEvaluator.builtinMethodName(callee, "Symbol")
	if !ok {
		return staticEvalResult{}
	}
	switch method {
	case "for":
		arguments, ok := staticEvaluator.evalCallArguments(node)
		if !ok {
			return staticEvalResult{}
		}
		key := "undefined"
		if len(arguments) > 0 {
			key, ok = staticValueToString(arguments[0])
			if !ok {
				return staticEvalResult{}
			}
		}
		return staticEvalResult{
			value: staticSymbolValue{kind: staticSymbolRegistry, key: key},
			ok:    true,
		}
	case "keyFor":
		arguments, ok := staticEvaluator.evalCallArguments(node)
		if !ok || len(arguments) == 0 {
			return staticEvalResult{}
		}
		symbol, ok := arguments[0].(staticSymbolValue)
		if !ok {
			return staticEvalResult{}
		}
		if symbol.kind == staticSymbolRegistry {
			return staticEvalResult{value: symbol.key, ok: true}
		}
		return staticEvalResult{value: staticUndefinedValue{}, ok: true}
	}
	return staticEvalResult{}
}

func (staticEvaluator *StaticStringEvaluator) builtinMethodName(node *ast.Node, objectName string) (string, bool) {
	return staticEvaluator.builtinMethodNameWith(node, objectName, false)
}

func (staticEvaluator *StaticStringEvaluator) builtinMethodNameWith(node *ast.Node, objectName string, allowExternalShadow bool) (string, bool) {
	node = utils.SkipAssertionsAndParens(node)
	if node == nil {
		return "", false
	}
	if ast.IsAccessExpression(node) {
		if !staticEvaluator.isBuiltinValueWith(utils.AccessExpressionObject(node), objectName, allowExternalShadow) {
			return "", false
		}
		return staticEvaluator.evalAccessExpressionKey(node)
	}

	initializer, symbol, isConst, ok := staticEvaluator.resolveIdentifierInitializerUnchecked(node)
	if !ok || staticEvaluator.resolving[symbol] || (!allowExternalShadow && isMutableNamespaceDeclaration(symbol.Declarations()[0])) {
		return "", false
	}
	// A computed method key can call the very alias we're resolving. Keep
	// the symbol on the same stack as ordinary identifier evaluation.
	staticEvaluator.resolving[symbol] = true
	defer delete(staticEvaluator.resolving, symbol)
	name, ok := staticEvaluator.builtinMethodNameWith(initializer, objectName, allowExternalShadow)
	if !ok || (!isConst && staticEvaluator.hasWrites(symbol)) {
		return "", false
	}
	return name, true
}

func (staticEvaluator *StaticStringEvaluator) isBuiltinMethodValue(node *ast.Node, objectName, methodName string) bool {
	return staticEvaluator.isBuiltinMethodValueWith(node, objectName, methodName, false)
}

func (staticEvaluator *StaticStringEvaluator) isBuiltinMethodValueWith(node *ast.Node, objectName, methodName string, allowExternalShadow bool) bool {
	node = utils.SkipAssertionsAndParens(node)
	if node == nil {
		return false
	}
	if name, ok := utils.AccessExpressionStaticName(node); ok && name != methodName {
		return false
	}
	name, ok := staticEvaluator.builtinMethodNameWith(node, objectName, allowExternalShadow)
	return ok && name == methodName
}
