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
	if staticEvaluator.isBuiltinValue(unwrapped, "Boolean") {
		arguments, ok := staticEvaluator.evalCallArguments(node)
		if !ok {
			return staticEvalResult{}
		}
		return staticBooleanCall(arguments)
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

func staticBooleanCall(arguments []any) staticEvalResult {
	if len(arguments) == 0 {
		return staticEvalResult{value: false, ok: true}
	}
	truthy, ok := staticValueTruthy(arguments[0])
	if !ok {
		return staticEvalResult{}
	}
	return staticEvalResult{value: truthy, ok: true}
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
		return staticEvalResult{}
	}
	return staticEvalResult{value: staticNumberValue(number), ok: true}
}
