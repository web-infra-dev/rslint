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
			case "parseInt", "parseFloat":
				if staticEvaluator.isBuiltinValue(utils.AccessExpressionObject(unwrapped), "Number") {
					arguments, ok := staticEvaluator.evalCallArguments(node)
					if !ok {
						return staticEvalResult{}
					}
					if name == "parseInt" {
						return staticParseInt(arguments)
					}
					return staticParseFloat(arguments)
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
		if ecmascript.DateParseMayBeNaN(text) {
			if staticEvaluator.assumeAmbiguousDateParseNaN {
				return staticEvalResult{value: staticNumberValue(math.NaN()), ok: true}
			}
			staticEvaluator.sawAmbiguousDateParse = true
		}
		return staticEvalResult{}
	}
	return staticEvalResult{value: staticNumberValue(number), ok: true}
}

// MayBeStaticNaN reports whether node statically evaluates to NaN, or could
// evaluate to NaN because an unclassifiable constant Date.parse(...) call
// flows into a NaN-preserving expression (such as arithmetic or Math.floor).
func (staticEvaluator *StaticStringEvaluator) MayBeStaticNaN(node *ast.Node) bool {
	if staticEvaluator == nil || node == nil {
		return false
	}
	staticEvaluator.sawAmbiguousDateParse = false
	if value, ok := staticEvaluator.EvalValue(node); ok {
		number, isNum := value.(staticNumberValue)
		return isNum && number.IsNaN()
	}
	if !staticEvaluator.sawAmbiguousDateParse {
		return false
	}
	staticEvaluator.assumeAmbiguousDateParseNaN = true
	defer func() {
		staticEvaluator.assumeAmbiguousDateParseNaN = false
		staticEvaluator.sawAmbiguousDateParse = false
	}()
	value, ok := staticEvaluator.EvalValue(node)
	if !ok {
		return false
	}
	number, isNum := value.(staticNumberValue)
	return isNum && number.IsNaN()
}
