package staticeval

import (
	"math"
	"math/big"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
)

func (staticEvaluator *StaticStringEvaluator) evalNumericBuiltinCall(node *ast.Node) staticEvalResult {
	callee := node.AsCallExpression().Expression
	unwrapped := utils.SkipAssertionsAndParens(callee)
	if unwrapped == nil {
		return staticEvalResult{}
	}
	if ast.IsAccessExpression(unwrapped) {
		if name, ok := utils.AccessExpressionStaticName(unwrapped); ok {
			switch name {
			case "parseInt", "parseFloat", "isNaN", "isFinite":
				if staticEvaluator.isBuiltinValue(utils.AccessExpressionObject(unwrapped), "Number") {
					arguments, ok := staticEvaluator.evalCallArguments(node)
					if !ok {
						return staticEvalResult{}
					}
					switch name {
					case "parseInt":
						return staticParseInt(arguments)
					case "parseFloat":
						return staticParseFloat(arguments)
					case "isNaN":
						return staticNumberPredicate(true, true, arguments)
					case "isFinite":
						return staticNumberPredicate(false, true, arguments)
					}
				}
				return staticEvalResult{}
			case "parse":
				if staticEvaluator.isBuiltinValue(utils.AccessExpressionObject(unwrapped), "Date") {
					arguments, ok := staticEvaluator.evalCallArguments(node)
					if !ok {
						return staticEvalResult{}
					}
					return staticEvaluator.evalDateParse(arguments)
				}
				return staticEvalResult{}
			}
			builtin, ok := ecmascript.LookupMathBuiltin(name)
			if !ok {
				return staticEvalResult{}
			}
			if !staticEvaluator.isBuiltinValue(utils.AccessExpressionObject(unwrapped), "Math") {
				return staticEvalResult{}
			}
			return staticEvaluator.evalMathBuiltinArguments(node, builtin)
		}
	}
	if staticEvaluator.isBuiltinValue(unwrapped, "Number") {
		arguments, ok := staticEvaluator.evalCallArguments(node)
		if !ok {
			return staticEvalResult{}
		}
		return staticNumberCall(arguments)
	}
	if staticEvaluator.isBuiltinValue(unwrapped, "parseInt") {
		arguments, ok := staticEvaluator.evalCallArguments(node)
		if !ok {
			return staticEvalResult{}
		}
		return staticParseInt(arguments)
	}
	if staticEvaluator.isBuiltinValue(unwrapped, "parseFloat") {
		arguments, ok := staticEvaluator.evalCallArguments(node)
		if !ok {
			return staticEvalResult{}
		}
		return staticParseFloat(arguments)
	}
	if staticEvaluator.isBuiltinValue(unwrapped, "isNaN") {
		arguments, ok := staticEvaluator.evalCallArguments(node)
		if !ok {
			return staticEvalResult{}
		}
		return staticNumberPredicate(true, false, arguments)
	}
	if staticEvaluator.isBuiltinValue(unwrapped, "isFinite") {
		arguments, ok := staticEvaluator.evalCallArguments(node)
		if !ok {
			return staticEvalResult{}
		}
		return staticNumberPredicate(false, false, arguments)
	}
	if method, ok := staticEvaluator.builtinMethodName(unwrapped, "Number"); ok {
		switch method {
		case "parseInt":
			arguments, ok := staticEvaluator.evalCallArguments(node)
			if !ok {
				return staticEvalResult{}
			}
			return staticParseInt(arguments)
		case "parseFloat":
			arguments, ok := staticEvaluator.evalCallArguments(node)
			if !ok {
				return staticEvalResult{}
			}
			return staticParseFloat(arguments)
		case "isNaN":
			arguments, ok := staticEvaluator.evalCallArguments(node)
			if !ok {
				return staticEvalResult{}
			}
			return staticNumberPredicate(true, true, arguments)
		case "isFinite":
			arguments, ok := staticEvaluator.evalCallArguments(node)
			if !ok {
				return staticEvalResult{}
			}
			return staticNumberPredicate(false, true, arguments)
		}
		return staticEvalResult{}
	}
	if method, ok := staticEvaluator.builtinMethodName(unwrapped, "Date"); ok {
		if method == "parse" {
			arguments, ok := staticEvaluator.evalCallArguments(node)
			if !ok {
				return staticEvalResult{}
			}
			return staticEvaluator.evalDateParse(arguments)
		}
		return staticEvalResult{}
	}
	method, ok := staticEvaluator.builtinMethodName(unwrapped, "Math")
	if !ok {
		return staticEvalResult{}
	}
	builtin, ok := ecmascript.LookupMathBuiltin(method)
	if !ok {
		return staticEvalResult{}
	}
	return staticEvaluator.evalMathBuiltinArguments(node, builtin)
}

func (staticEvaluator *StaticStringEvaluator) evalMathBuiltinArguments(node *ast.Node, builtin ecmascript.MathBuiltin) staticEvalResult {
	arguments, ok := staticEvaluator.evalCallArguments(node)
	if !ok {
		return staticEvalResult{}
	}
	count := builtin.Arity
	if count < 0 {
		count = len(arguments)
	}
	numbers := make([]float64, count)
	for index := range count {
		argument := any(staticUndefinedValue{})
		if index < len(arguments) {
			argument = arguments[index]
		}
		number, ok := staticValueToNumber(argument)
		if !ok {
			return staticEvalResult{}
		}
		numbers[index] = number
	}
	return staticEvalResult{value: staticNumberValue(builtin.Evaluate(numbers)), ok: true}
}

func staticParseInt(arguments []any) staticEvalResult {
	text := "undefined"
	if len(arguments) > 0 {
		var ok bool
		text, ok = staticValueToString(arguments[0])
		if !ok || len(text) > maxStaticStringLength {
			return staticEvalResult{}
		}
	}
	var radix int32
	if len(arguments) > 1 {
		number, ok := staticValueToNumber(arguments[1])
		if !ok {
			return staticEvalResult{}
		}
		radix = toInt32(number)
	}
	return staticEvalResult{value: staticNumberValue(ecmascript.NumberParseInt(text, radix)), ok: true}
}

func staticNumberCall(arguments []any) staticEvalResult {
	if len(arguments) == 0 {
		return staticEvalResult{value: staticNumberValue(0), ok: true}
	}
	if bigInt, ok := arguments[0].(*big.Int); ok {
		number, _ := new(big.Float).SetInt(bigInt).Float64()
		return staticEvalResult{value: staticNumberValue(number), ok: true}
	}
	number, ok := staticValueToNumber(arguments[0])
	if !ok {
		return staticEvalResult{}
	}
	return staticEvalResult{value: staticNumberValue(number), ok: true}
}

func staticParseFloat(arguments []any) staticEvalResult {
	text := "undefined"
	if len(arguments) > 0 {
		var ok bool
		text, ok = staticValueToString(arguments[0])
		if !ok || len(text) > maxStaticStringLength {
			return staticEvalResult{}
		}
	}
	return staticEvalResult{value: staticNumberValue(ecmascript.NumberParseFloat(text)), ok: true}
}

func staticNumberPredicate(checkNaN, strictNumber bool, arguments []any) staticEvalResult {
	if len(arguments) == 0 {
		if strictNumber {
			return staticEvalResult{value: false, ok: true}
		}
		return staticEvalResult{value: checkNaN, ok: true}
	}
	var number float64
	if strictNumber {
		value, ok := arguments[0].(staticNumberValue)
		if !ok {
			return staticEvalResult{value: false, ok: true}
		}
		number = float64(value)
	} else {
		var ok bool
		number, ok = staticValueToNumber(arguments[0])
		if !ok {
			return staticEvalResult{}
		}
	}
	if checkNaN {
		return staticEvalResult{value: math.IsNaN(number), ok: true}
	}
	return staticEvalResult{value: !math.IsNaN(number) && !math.IsInf(number, 0), ok: true}
}

func (staticEvaluator *StaticStringEvaluator) evalDateParse(arguments []any) staticEvalResult {
	text := "undefined"
	if len(arguments) > 0 {
		var ok bool
		text, ok = staticValueToString(arguments[0])
		if !ok || len(text) > maxStaticStringLength {
			return staticEvalResult{}
		}
	}
	number, ok := ecmascript.DateParse(text)
	if !ok {
		staticEvaluator.sawUnfoldedDateParse = true
		return staticEvalResult{}
	}
	return staticEvalResult{value: staticNumberValue(number), ok: true}
}

// MayBeStaticNaN reports whether node statically evaluates to NaN, or fails
// closed when static folding stopped at a timezone-dependent or non-ISO
// constant Date.parse(...) call unless the outer expression structurally
// guarantees a non-NaN result.
func (staticEvaluator *StaticStringEvaluator) MayBeStaticNaN(node *ast.Node) bool {
	if staticEvaluator == nil || node == nil {
		return false
	}
	staticEvaluator.sawUnfoldedDateParse = false
	if value, ok := staticEvaluator.EvalValue(node); ok {
		number, isNum := value.(staticNumberValue)
		return isNum && number.IsNaN()
	}
	if !staticEvaluator.sawUnfoldedDateParse {
		return false
	}
	staticEvaluator.sawUnfoldedDateParse = false
	return !staticEvaluator.isProvablyNonNaNExpr(node, true, nil)
}

func (staticEvaluator *StaticStringEvaluator) isProvablyNonNaNExpr(node *ast.Node, isRoot bool, seen map[*ast.Symbol]bool) bool {
	expr := utils.SkipAssertionsAndParens(node)
	if expr == nil {
		return false
	}
	if !isRoot {
		if value, ok := staticEvaluator.EvalValue(expr); ok {
			number, isNum := value.(staticNumberValue)
			return !isNum || !number.IsNaN()
		}
	}
	switch expr.Kind {
	case ast.KindIdentifier:
		if !staticEvaluator.resolveIdentifiers {
			return false
		}
		initializer, symbol, ok := staticEvaluator.resolveIdentifierInitializer(expr)
		if !ok || seen[symbol] {
			return false
		}
		if seen == nil {
			seen = make(map[*ast.Symbol]bool, 4)
		}
		seen[symbol] = true
		return staticEvaluator.isProvablyNonNaNExpr(initializer, false, seen)
	case ast.KindTypeOfExpression, ast.KindVoidExpression:
		return true
	case ast.KindPrefixUnaryExpression:
		unary := expr.AsPrefixUnaryExpression()
		return unary != nil && (unary.Operator == ast.KindTildeToken || unary.Operator == ast.KindExclamationToken)
	case ast.KindBinaryExpression:
		binary := expr.AsBinaryExpression()
		if binary == nil || binary.OperatorToken == nil {
			return false
		}
		switch binary.OperatorToken.Kind {
		case ast.KindCommaToken, ast.KindBarBarToken:
			// Comma evaluates to Right; `||` can return NaN only if Right can (since NaN is falsy).
			return staticEvaluator.isProvablyNonNaNExpr(binary.Right, false, seen)
		case ast.KindBarToken, ast.KindAmpersandToken, ast.KindCaretToken,
			ast.KindLessThanLessThanToken, ast.KindGreaterThanGreaterThanToken,
			ast.KindGreaterThanGreaterThanGreaterThanToken,
			ast.KindEqualsEqualsToken, ast.KindExclamationEqualsToken,
			ast.KindEqualsEqualsEqualsToken, ast.KindExclamationEqualsEqualsToken,
			ast.KindLessThanToken, ast.KindLessThanEqualsToken,
			ast.KindGreaterThanToken, ast.KindGreaterThanEqualsToken,
			ast.KindInKeyword, ast.KindInstanceOfKeyword:
			return true
		}
	case ast.KindCallExpression:
		callee := utils.SkipAssertionsAndParens(expr.AsCallExpression().Expression)
		if callee == nil {
			return false
		}
		if staticEvaluator.isBuiltinValue(callee, "isNaN") || staticEvaluator.isBuiltinValue(callee, "isFinite") {
			return true
		}
		if method, ok := staticEvaluator.builtinMethodName(callee, "Number"); ok && (method == "isNaN" || method == "isFinite") {
			return true
		}
		if method, ok := staticEvaluator.builtinMethodName(callee, "Math"); ok && (method == "clz32" || method == "imul") {
			return true
		}
		if method, ok := staticEvaluator.builtinMethodName(callee, "Date"); ok && method == "parse" {
			arguments, ok := staticEvaluator.evalCallArguments(expr)
			if !ok {
				return false
			}
			text := "undefined"
			if len(arguments) > 0 {
				text, ok = staticValueToString(arguments[0])
				if !ok || len(text) > maxStaticStringLength {
					return false
				}
			}
			return !ecmascript.DateParseMayBeNaN(text)
		}
	}
	return false
}
