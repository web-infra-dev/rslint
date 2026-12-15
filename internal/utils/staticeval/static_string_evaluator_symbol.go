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
	if !staticEvaluator.isBuiltinSymbolValue(object, nil) {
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
	method, ok := staticEvaluator.builtinMethodName(callee, "Symbol", nil)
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
func (staticEvaluator *StaticStringEvaluator) isBuiltinSymbolValue(
	node *ast.Node,
	resolvingAliases map[*ast.Symbol]bool,
) bool {
	return staticEvaluator.isBuiltinValue(node, "Symbol", resolvingAliases)
}

func (staticEvaluator *StaticStringEvaluator) builtinMethodName(
	node *ast.Node,
	objectName string,
	resolvingAliases map[*ast.Symbol]bool,
) (string, bool) {
	node = utils.SkipAssertionsAndParens(node)
	if node == nil {
		return "", false
	}
	if ast.IsAccessExpression(node) {
		name, ok := staticEvaluator.evalAccessExpressionKey(node)
		if !ok || !staticEvaluator.isBuiltinValue(
			utils.AccessExpressionObject(node),
			objectName,
			resolvingAliases,
		) {
			return "", false
		}
		return name, true
	}
	initializer, symbol, isConst, ok := staticEvaluator.resolveIdentifierInitializerUnchecked(node)
	if !ok || resolvingAliases[symbol] {
		return "", false
	}
	unwrappedInit := utils.SkipAssertionsAndParens(initializer)
	if unwrappedInit == nil || (unwrappedInit.Kind != ast.KindIdentifier && !ast.IsAccessExpression(unwrappedInit)) {
		return "", false
	}
	if resolvingAliases == nil {
		resolvingAliases = make(map[*ast.Symbol]bool)
	}
	resolvingAliases[symbol] = true
	defer delete(resolvingAliases, symbol)
	name, ok := staticEvaluator.builtinMethodName(
		unwrappedInit,
		objectName,
		resolvingAliases,
	)
	if !ok || (!isConst && staticEvaluator.hasWrites(symbol)) {
		return "", false
	}
	return name, true
}

func (staticEvaluator *StaticStringEvaluator) isBuiltinMethodValue(
	node *ast.Node,
	objectName string,
	methodName string,
	resolvingAliases map[*ast.Symbol]bool,
) bool {
	unwrapped := utils.SkipAssertionsAndParens(node)
	if unwrapped == nil {
		return false
	}
	if ast.IsAccessExpression(unwrapped) {
		if name, ok := utils.AccessExpressionStaticName(unwrapped); ok && name != methodName {
			return false
		}
	}
	name, ok := staticEvaluator.builtinMethodName(
		node,
		objectName,
		resolvingAliases,
	)
	return ok && name == methodName
}
