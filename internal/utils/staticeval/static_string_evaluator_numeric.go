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
			case "isNaN", "isFinite":
				if staticEvaluator.checkingStaticNaN &&
					staticEvaluator.isBuiltinValue(utils.AccessExpressionObject(unwrapped), "Number") {
					arguments, ok := staticEvaluator.evalCallArguments(node)
					if !ok {
						return staticEvalResult{}
					}
					return evalUnknownNumberPredicate(name, true, arguments)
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
			return staticEvaluator.evalMathBuiltinArguments(node, name, builtin)
		}
	}
	if staticEvaluator.checkingStaticNaN {
		if staticEvaluator.isBuiltinValue(unwrapped, "isNaN") {
			arguments, ok := staticEvaluator.evalCallArguments(node)
			if !ok {
				return staticEvalResult{}
			}
			return evalUnknownNumberPredicate("isNaN", false, arguments)
		}
		if staticEvaluator.isBuiltinValue(unwrapped, "isFinite") {
			arguments, ok := staticEvaluator.evalCallArguments(node)
			if !ok {
				return staticEvalResult{}
			}
			return evalUnknownNumberPredicate("isFinite", false, arguments)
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
	return staticEvaluator.evalMathBuiltinArguments(node, method, builtin)
}

func (staticEvaluator *StaticStringEvaluator) evalMathBuiltinArguments(node *ast.Node, method string, builtin ecmascript.MathBuiltin) staticEvalResult {
	arguments, ok := staticEvaluator.evalCallArguments(node)
	if !ok {
		return staticEvalResult{}
	}
	count := builtin.Arity
	if count < 0 {
		count = len(arguments)
	}
	hasUnknown := false
	for index := range count {
		if index < len(arguments) {
			if _, isUnk := arguments[index].(staticUnknownNumber); isUnk {
				hasUnknown = true
				break
			}
		}
	}
	if hasUnknown {
		return evalUnknownMathBuiltin(method, arguments, count)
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
	if len(arguments) > 0 {
		if unknown, ok := arguments[0].(staticUnknownNumber); ok {
			if len(arguments) > 1 {
				if _, isUnk := arguments[1].(staticUnknownNumber); isUnk {
					return staticEvalResult{value: staticUnknownMaybeNaNNumber, ok: true}
				}
				number, ok := staticValueToNumber(arguments[1])
				if !ok {
					return staticEvalResult{}
				}
				radix := toInt32(number)
				if radix != 0 && (radix < 2 || radix > 36) {
					return staticEvalResult{value: staticNumberValue(math.NaN()), ok: true}
				}
			}
			return staticEvalResult{value: unknown, ok: true}
		}
	}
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
		if _, isUnk := arguments[1].(staticUnknownNumber); isUnk {
			return staticEvalResult{value: staticUnknownMaybeNaNNumber, ok: true}
		}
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
	if unknown, ok := arguments[0].(staticUnknownNumber); ok {
		return staticEvalResult{value: unknown, ok: true}
	}
	if _, ok := arguments[0].(staticUnknownBool); ok {
		return staticEvalResult{value: staticUnknownFiniteNumber, ok: true}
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
	if len(arguments) > 0 {
		if unknown, ok := arguments[0].(staticUnknownNumber); ok {
			return staticEvalResult{value: unknown, ok: true}
		}
	}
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
		if staticEvaluator.abstractDateParseNumbers {
			if ecmascript.DateParseMayBeNaN(text) {
				return staticEvalResult{value: staticUnknownMaybeNaNNumber, ok: true}
			}
			return staticEvalResult{value: staticUnknownFiniteNumber, ok: true}
		}
		staticEvaluator.sawUnfoldedDateParse = true
		return staticEvalResult{}
	}
	return staticEvalResult{value: staticNumberValue(number), ok: true}
}

// staticUnknownNumber and staticUnknownBool are internal abstract values used
// exclusively during MayBeStaticNaN's second pass to propagate unknown finite
// or possibly-NaN Date.parse results through arithmetic, Math, and branches.
type staticUnknownNumber uint8

const (
	staticUnknownFiniteNumber staticUnknownNumber = 1
	staticUnknownMaybeNaNNumber staticUnknownNumber = 2
)

type staticUnknownBool struct{}

func isStaticUnknownConditionValue(value any) bool {
	switch value.(type) {
	case staticUnknownNumber, staticUnknownBool:
		return true
	}
	return false
}

func isStaticNaNOrMaybeNaN(value any) bool {
	if number, ok := value.(staticNumberValue); ok {
		return number.IsNaN()
	}
	unknown, ok := value.(staticUnknownNumber)
	return ok && unknown == staticUnknownMaybeNaNNumber
}

func isStaticNumericValue(value any) bool {
	switch value.(type) {
	case staticNumberValue, staticUnknownNumber:
		return true
	}
	return false
}

func joinUnknownBranchValues(a, b staticEvalResult) staticEvalResult {
	if (a.ok && isStaticNaNOrMaybeNaN(a.value)) || (b.ok && isStaticNaNOrMaybeNaN(b.value)) {
		return staticEvalResult{value: staticUnknownMaybeNaNNumber, ok: true}
	}
	if a.ok && b.ok && isStaticNumericValue(a.value) && isStaticNumericValue(b.value) {
		return staticEvalResult{value: staticUnknownFiniteNumber, ok: true}
	}
	return staticEvalResult{}
}

func toUnknownNumberOperand(value any) (concrete float64, isConcrete bool, unknown staticUnknownNumber, ok bool) {
	if u, isUnk := value.(staticUnknownNumber); isUnk {
		return 0, false, u, true
	}
	if _, isBool := value.(staticUnknownBool); isBool {
		return 0, false, staticUnknownFiniteNumber, true
	}
	number, valid := staticValueToNumber(value)
	if !valid {
		return 0, false, 0, false
	}
	return number, true, 0, true
}

func evalUnknownNumberBinary(operator ast.Kind, left, right any) staticEvalResult {
	switch operator {
	case ast.KindLessThanToken, ast.KindLessThanEqualsToken,
		ast.KindGreaterThanToken, ast.KindGreaterThanEqualsToken:
		return staticEvalResult{value: staticUnknownBool{}, ok: true}
	}
	lVal, lConcrete, lUnk, lOK := toUnknownNumberOperand(left)
	rVal, rConcrete, rUnk, rOK := toUnknownNumberOperand(right)
	if !lOK || !rOK {
		return staticEvalResult{}
	}
	switch operator {
	case ast.KindBarToken, ast.KindAmpersandToken, ast.KindCaretToken,
		ast.KindLessThanLessThanToken, ast.KindGreaterThanGreaterThanToken,
		ast.KindGreaterThanGreaterThanGreaterThanToken:
		return staticEvalResult{value: staticUnknownFiniteNumber, ok: true}
	case ast.KindAsteriskAsteriskToken:
		if rConcrete && rVal == 0 {
			return staticEvalResult{value: staticNumberValue(1), ok: true}
		}
		if (lConcrete && math.IsNaN(lVal)) || (rConcrete && math.IsNaN(rVal)) {
			if rConcrete && rVal != 0 {
				return staticEvalResult{value: staticNumberValue(math.NaN()), ok: true}
			}
			return staticEvalResult{value: staticUnknownMaybeNaNNumber, ok: true}
		}
		if (!lConcrete && lUnk == staticUnknownMaybeNaNNumber) || (!rConcrete && rUnk == staticUnknownMaybeNaNNumber) {
			return staticEvalResult{value: staticUnknownMaybeNaNNumber, ok: true}
		}
		if rConcrete && math.Trunc(rVal) == rVal && !math.IsInf(rVal, 0) {
			return staticEvalResult{value: staticUnknownFiniteNumber, ok: true}
		}
		return staticEvalResult{value: staticUnknownMaybeNaNNumber, ok: true}
	case ast.KindPlusToken, ast.KindMinusToken, ast.KindAsteriskToken:
		if (lConcrete && math.IsNaN(lVal)) || (rConcrete && math.IsNaN(rVal)) {
			return staticEvalResult{value: staticNumberValue(math.NaN()), ok: true}
		}
		if (!lConcrete && lUnk == staticUnknownMaybeNaNNumber) || (!rConcrete && rUnk == staticUnknownMaybeNaNNumber) {
			return staticEvalResult{value: staticUnknownMaybeNaNNumber, ok: true}
		}
		if (lConcrete && math.IsInf(lVal, 0)) || (rConcrete && math.IsInf(rVal, 0)) {
			if operator == ast.KindAsteriskToken {
				return staticEvalResult{value: staticUnknownMaybeNaNNumber, ok: true}
			}
		}
		return staticEvalResult{value: staticUnknownFiniteNumber, ok: true}
	case ast.KindSlashToken, ast.KindPercentToken:
		if (lConcrete && math.IsNaN(lVal)) || (rConcrete && math.IsNaN(rVal)) {
			return staticEvalResult{value: staticNumberValue(math.NaN()), ok: true}
		}
		if (!lConcrete && lUnk == staticUnknownMaybeNaNNumber) || (!rConcrete && rUnk == staticUnknownMaybeNaNNumber) {
			return staticEvalResult{value: staticUnknownMaybeNaNNumber, ok: true}
		}
		if rConcrete && rVal != 0 && !math.IsInf(rVal, 0) && (!lConcrete || !math.IsInf(lVal, 0)) {
			return staticEvalResult{value: staticUnknownFiniteNumber, ok: true}
		}
		return staticEvalResult{value: staticUnknownMaybeNaNNumber, ok: true}
	}
	return staticEvalResult{}
}

func evalUnknownMathBuiltin(method string, arguments []any, count int) staticEvalResult {
	hasNaN := false
	hasMaybeNaN := false
	hasInf := false
	for index := range count {
		arg := any(staticUndefinedValue{})
		if index < len(arguments) {
			arg = arguments[index]
		}
		val, concrete, unk, ok := toUnknownNumberOperand(arg)
		if !ok {
			return staticEvalResult{}
		}
		if concrete {
			if math.IsNaN(val) {
				hasNaN = true
			} else if math.IsInf(val, 0) {
				hasInf = true
			}
		} else if unk == staticUnknownMaybeNaNNumber {
			hasMaybeNaN = true
		}
	}
	switch method {
	case "clz32", "imul":
		return staticEvalResult{value: staticUnknownFiniteNumber, ok: true}
	case "hypot":
		if hasInf {
			return staticEvalResult{value: staticNumberValue(math.Inf(1)), ok: true}
		}
		if hasNaN {
			return staticEvalResult{value: staticNumberValue(math.NaN()), ok: true}
		}
		if hasMaybeNaN {
			return staticEvalResult{value: staticUnknownMaybeNaNNumber, ok: true}
		}
		return staticEvalResult{value: staticUnknownFiniteNumber, ok: true}
	case "pow":
		if count >= 2 && len(arguments) >= 2 {
			if exp, ok := staticValueToNumber(arguments[1]); ok && exp == 0 {
				return staticEvalResult{value: staticNumberValue(1), ok: true}
			}
		}
		return staticEvalResult{value: staticUnknownMaybeNaNNumber, ok: true}
	case "sqrt", "log", "log2", "log10", "log1p", "acos", "asin", "acosh", "atanh":
		return staticEvalResult{value: staticUnknownMaybeNaNNumber, ok: true}
	default:
		if hasNaN {
			return staticEvalResult{value: staticNumberValue(math.NaN()), ok: true}
		}
		if hasMaybeNaN {
			return staticEvalResult{value: staticUnknownMaybeNaNNumber, ok: true}
		}
		return staticEvalResult{value: staticUnknownFiniteNumber, ok: true}
	}
}

func evalUnknownNumberPredicate(method string, strictNumber bool, arguments []any) staticEvalResult {
	if len(arguments) == 0 {
		if strictNumber {
			return staticEvalResult{value: false, ok: true}
		}
		return staticEvalResult{value: method == "isNaN", ok: true}
	}
	val, concrete, unk, ok := toUnknownNumberOperand(arguments[0])
	if !ok {
		return staticEvalResult{}
	}
	if strictNumber {
		if !isStaticNumericValue(arguments[0]) {
			return staticEvalResult{value: false, ok: true}
		}
	}
	if !concrete {
		if unk == staticUnknownFiniteNumber {
			return staticEvalResult{value: method == "isFinite", ok: true}
		}
		return staticEvalResult{value: staticUnknownBool{}, ok: true}
	}
	if method == "isNaN" {
		return staticEvalResult{value: math.IsNaN(val), ok: true}
	}
	return staticEvalResult{value: !math.IsNaN(val) && !math.IsInf(val, 0), ok: true}
}

// MayBeStaticNaN reports whether node statically evaluates to NaN, or could
// evaluate to NaN when unknown constant Date.parse(...) timestamps flow
// through arithmetic, Math calls, or branches.
func (staticEvaluator *StaticStringEvaluator) MayBeStaticNaN(node *ast.Node) bool {
	if staticEvaluator == nil || node == nil {
		return false
	}
	staticEvaluator.checkingStaticNaN = true
	staticEvaluator.sawUnfoldedDateParse = false
	defer func() {
		staticEvaluator.checkingStaticNaN = false
		staticEvaluator.abstractDateParseNumbers = false
		staticEvaluator.sawUnfoldedDateParse = false
	}()
	if value, ok := staticEvaluator.EvalValue(node); ok {
		number, isNum := value.(staticNumberValue)
		return isNum && number.IsNaN()
	}
	if !staticEvaluator.sawUnfoldedDateParse {
		return false
	}
	staticEvaluator.abstractDateParseNumbers = true
	value, ok := staticEvaluator.EvalValue(node)
	return ok && isStaticNaNOrMaybeNaN(value)
}
