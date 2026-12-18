package staticeval

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
)

const maxStaticNaNWalkSteps = 256

// staticBuiltinNames matches the global built-ins recognized by static value
// evaluation in ECMAScript linters.
var staticBuiltinNames = map[string]bool{
	"Array": true, "ArrayBuffer": true, "BigInt": true, "BigInt64Array": true,
	"BigUint64Array": true, "Boolean": true, "DataView": true, "Date": true,
	"decodeURI": true, "decodeURIComponent": true, "encodeURI": true,
	"encodeURIComponent": true, "escape": true, "Float32Array": true,
	"Float64Array": true, "Function": true, "Infinity": true, "Int16Array": true,
	"Int32Array": true, "Int8Array": true, "isFinite": true, "isNaN": true,
	"isPrototypeOf": true, "JSON": true, "Map": true, "Math": true, "NaN": true,
	"Number": true, "Object": true, "parseFloat": true, "parseInt": true,
	"Promise": true, "Proxy": true, "Reflect": true, "RegExp": true, "Set": true,
	"String": true, "Symbol": true, "Uint16Array": true, "Uint32Array": true,
	"Uint8Array": true, "Uint8ClampedArray": true, "undefined": true,
	"unescape": true, "WeakMap": true, "WeakSet": true,
}

var staticDirectCallNames = map[string]bool{
	"BigInt": true, "Boolean": true, "Date": true, "decodeURI": true,
	"decodeURIComponent": true, "encodeURI": true, "encodeURIComponent": true,
	"escape": true, "isFinite": true, "isNaN": true, "isPrototypeOf": true,
	"Map": true, "Number": true, "Object": true, "parseFloat": true,
	"parseInt": true, "RegExp": true, "Set": true, "String": true, "unescape": true,
}

var staticNewAllowedNames = map[string]bool{
	"Boolean": true, "Date": true, "Map": true, "Number": true,
	"Object": true, "RegExp": true, "Set": true, "String": true,
}

var staticNonNaNDirectCallNames = map[string]bool{
	"BigInt": true, "Boolean": true, "Date": true, "decodeURI": true,
	"decodeURIComponent": true, "encodeURI": true, "encodeURIComponent": true,
	"escape": true, "isFinite": true, "isNaN": true, "isPrototypeOf": true,
	"Map": true, "Object": true, "RegExp": true, "Set": true, "String": true,
	"Symbol": true, "unescape": true,
}

var staticAllowedStaticMethods = map[string]map[string]bool{
	"Array":  {"isArray": true, "of": true},
	"Date":   {"parse": true},
	"Number": {"isFinite": true, "isNaN": true, "parseFloat": true, "parseInt": true},
	"Object": {
		"entries": true, "freeze": true, "is": true, "isExtensible": true,
		"isFrozen": true, "isSealed": true, "keys": true,
		"preventExtensions": true, "seal": true, "values": true,
	},
	"String": {"fromCharCode": true, "fromCodePoint": true, "raw": true},
	"Symbol": {"for": true, "keyFor": true},
}

var staticAllowedPrototypeMethods = map[string]bool{
	// Array.prototype
	"at": true, "concat": true, "entries": true, "every": true, "filter": true,
	"find": true, "findIndex": true, "flat": true, "includes": true,
	"indexOf": true, "join": true, "keys": true, "lastIndexOf": true,
	"slice": true, "some": true, "toString": true, "values": true,
	// Map.prototype & Set.prototype
	"get": true, "has": true,
	// Number.prototype
	"toExponential": true, "toFixed": true, "toPrecision": true,
	// Object.prototype
	"isPrototypeOf": true,
	// String.prototype
	"charAt": true, "charCodeAt": true, "codePointAt": true, "endsWith": true,
	"normalize": true, "padEnd": true, "padStart": true, "startsWith": true,
	"substr": true, "substring": true, "toLowerCase": true, "toUpperCase": true,
	"trim": true, "trimEnd": true, "trimLeft": true, "trimRight": true,
	"trimStart": true,
}

var staticNonNaNPrototypeMethods = map[string]bool{
	"concat": true, "endsWith": true, "entries": true, "every": true,
	"filter": true, "findIndex": true, "flat": true, "has": true,
	"includes": true, "indexOf": true, "isPrototypeOf": true, "join": true,
	"keys": true, "lastIndexOf": true, "normalize": true, "padEnd": true,
	"padStart": true, "slice": true, "some": true, "startsWith": true,
	"substr": true, "substring": true, "toExponential": true, "toFixed": true,
	"toLowerCase": true, "toPrecision": true, "toString": true, "toUpperCase": true,
	"trim": true, "trimEnd": true, "trimLeft": true, "trimRight": true,
	"trimStart": true, "values": true, "charAt": true,
}

type staticNaNWalkState struct {
	seen       map[*ast.Symbol]bool
	closedMemo map[*ast.Node]bool
	steps      int
	exhausted  bool
	hitCycle   bool
}

// MayBeStaticNaN reports whether node statically evaluates to NaN, or is a
// closed static expression built solely from constants and JavaScript built-ins
// whose exact value could not be folded and whose outer form does not rule out
// NaN.
func (staticEvaluator *StaticStringEvaluator) MayBeStaticNaN(node *ast.Node) bool {
	if staticEvaluator == nil || node == nil {
		return false
	}
	if value, ok := staticEvaluator.EvalValue(node); ok {
		return isStaticNaNValue(value)
	}
	var state staticNaNWalkState
	return staticEvaluator.mayBeStaticNaN(node, true, &state)
}

func isStaticNaNValue(value any) bool {
	number, isNum := value.(staticNumberValue)
	return isNum && number.IsNaN()
}

func (staticEvaluator *StaticStringEvaluator) mayBeStaticNaN(node *ast.Node, isRoot bool, state *staticNaNWalkState) bool {
	expr := utils.SkipAssertionsAndParens(node)
	if expr == nil {
		return false
	}
	if !isRoot {
		if value, ok := staticEvaluator.EvalValue(expr); ok {
			return isStaticNaNValue(value)
		}
	}
	switch expr.Kind {
	case ast.KindNumericLiteral, ast.KindStringLiteral, ast.KindNoSubstitutionTemplateLiteral,
		ast.KindTemplateExpression, ast.KindBigIntLiteral, ast.KindTrueKeyword,
		ast.KindFalseKeyword, ast.KindNullKeyword, ast.KindUndefinedKeyword,
		ast.KindRegularExpressionLiteral, ast.KindArrayLiteralExpression,
		ast.KindObjectLiteralExpression, ast.KindArrowFunction, ast.KindFunctionExpression,
		ast.KindClassExpression, ast.KindNewExpression, ast.KindTypeOfExpression,
		ast.KindVoidExpression, ast.KindTaggedTemplateExpression:
		return false
	case ast.KindIdentifier:
		if !staticEvaluator.resolveIdentifiers {
			return false
		}
		initializer, symbol, ok := staticEvaluator.resolveIdentifierInitializer(expr)
		if !ok {
			return false
		}
		if isAggregateLiteral(initializer) && staticEvaluator.hasPropertyMutation(symbol) {
			return false
		}
		if state.seen[symbol] {
			state.hitCycle = true
			return false
		}
		if state.seen == nil {
			state.seen = make(map[*ast.Symbol]bool, 4)
		}
		state.seen[symbol] = true
		defer delete(state.seen, symbol)
		return staticEvaluator.mayBeStaticNaN(initializer, false, state)
	case ast.KindPrefixUnaryExpression:
		unary := expr.AsPrefixUnaryExpression()
		if unary == nil {
			return false
		}
		switch unary.Operator {
		case ast.KindTildeToken, ast.KindExclamationToken:
			return false
		case ast.KindPlusToken, ast.KindMinusToken:
			// If the operand folded concretely yet unary +/- failed, the operation
			// throws in JavaScript (e.g. `+1n`, `+Symbol.iterator`) and never yields NaN.
			if _, ok := staticEvaluator.EvalValue(unary.Operand); ok {
				return false
			}
			return staticEvaluator.isClosedStaticExpr(unary.Operand, state)
		default:
			return false
		}
	case ast.KindBinaryExpression:
		return staticEvaluator.mayBeStaticNaNBinary(expr.AsBinaryExpression(), state)
	case ast.KindConditionalExpression:
		return staticEvaluator.mayBeStaticNaNConditional(expr.AsConditionalExpression(), state)
	case ast.KindCallExpression:
		return staticEvaluator.mayBeStaticNaNCall(expr, state)
	case ast.KindPropertyAccessExpression, ast.KindElementAccessExpression:
		if ast.IsPropertyAccessExpression(expr) && expr.Name().Kind == ast.KindPrivateIdentifier {
			return false
		}
		obj := utils.AccessExpressionObject(expr)
		if staticEvaluator.isNonNaNPropertyBase(obj) {
			return false
		}
		return staticEvaluator.isClosedStaticExpr(expr, state)
	default:
		return false
	}
}

func (staticEvaluator *StaticStringEvaluator) mayBeStaticNaNBinary(binary *ast.BinaryExpression, state *staticNaNWalkState) bool {
	if binary == nil || binary.OperatorToken == nil {
		return false
	}
	switch binary.OperatorToken.Kind {
	case ast.KindCommaToken, ast.KindEqualsToken:
		return staticEvaluator.mayBeStaticNaN(binary.Right, false, state)
	case ast.KindBarBarToken:
		if leftVal, ok := staticEvaluator.EvalValue(binary.Left); ok {
			if truthy, ok := staticValueTruthy(leftVal); ok {
				if truthy {
					return false
				}
				return staticEvaluator.mayBeStaticNaN(binary.Right, false, state)
			}
		}
		// NaN is falsy, so `a || b` can only evaluate to NaN via `b`.
		return staticEvaluator.isClosedStaticExpr(binary.Left, state) &&
			staticEvaluator.mayBeStaticNaN(binary.Right, false, state)
	case ast.KindAmpersandAmpersandToken:
		if leftVal, ok := staticEvaluator.EvalValue(binary.Left); ok {
			if truthy, ok := staticValueTruthy(leftVal); ok {
				if !truthy {
					return isStaticNaNValue(leftVal)
				}
				return staticEvaluator.mayBeStaticNaN(binary.Right, false, state)
			}
		}
		if !staticEvaluator.isClosedStaticExpr(binary.Left, state) {
			return false
		}
		return staticEvaluator.mayBeStaticNaN(binary.Left, false, state) ||
			staticEvaluator.mayBeStaticNaN(binary.Right, false, state)
	case ast.KindQuestionQuestionToken:
		if leftVal, ok := staticEvaluator.EvalValue(binary.Left); ok {
			if staticValueNullish(leftVal) {
				return staticEvaluator.mayBeStaticNaN(binary.Right, false, state)
			}
			return isStaticNaNValue(leftVal)
		}
		if !staticEvaluator.isClosedStaticExpr(binary.Left, state) {
			return false
		}
		return staticEvaluator.mayBeStaticNaN(binary.Left, false, state) ||
			staticEvaluator.mayBeStaticNaN(binary.Right, false, state)
	case ast.KindBarToken, ast.KindAmpersandToken, ast.KindCaretToken,
		ast.KindLessThanLessThanToken, ast.KindGreaterThanGreaterThanToken,
		ast.KindGreaterThanGreaterThanGreaterThanToken,
		ast.KindEqualsEqualsToken, ast.KindExclamationEqualsToken,
		ast.KindEqualsEqualsEqualsToken, ast.KindExclamationEqualsEqualsToken,
		ast.KindLessThanToken, ast.KindLessThanEqualsToken,
		ast.KindGreaterThanToken, ast.KindGreaterThanEqualsToken,
		ast.KindInKeyword, ast.KindInstanceOfKeyword:
		return false
	case ast.KindPlusToken:
		if staticEvaluator.isProvablyStringExpr(binary.Left) || staticEvaluator.isProvablyStringExpr(binary.Right) {
			return false
		}
		if _, leftOK := staticEvaluator.EvalValue(binary.Left); leftOK {
			if _, rightOK := staticEvaluator.EvalValue(binary.Right); rightOK {
				return false
			}
		}
		return staticEvaluator.isClosedStaticExpr(binary.Left, state) &&
			staticEvaluator.isClosedStaticExpr(binary.Right, state)
	case ast.KindMinusToken, ast.KindAsteriskToken, ast.KindSlashToken,
		ast.KindPercentToken, ast.KindAsteriskAsteriskToken:
		// If both operands folded concretely yet binary arithmetic failed, the
		// operation throws in JavaScript (e.g. `1n + 1`, `1n / 0n`, `Symbol + 1`)
		// or overflows BigInt bounds, and never yields NaN.
		if _, leftOK := staticEvaluator.EvalValue(binary.Left); leftOK {
			if _, rightOK := staticEvaluator.EvalValue(binary.Right); rightOK {
				return false
			}
		}
		return staticEvaluator.isClosedStaticExpr(binary.Left, state) &&
			staticEvaluator.isClosedStaticExpr(binary.Right, state)
	default:
		return false
	}
}

func (staticEvaluator *StaticStringEvaluator) mayBeStaticNaNConditional(cond *ast.ConditionalExpression, state *staticNaNWalkState) bool {
	if cond == nil {
		return false
	}
	if condVal, ok := staticEvaluator.EvalValue(cond.Condition); ok {
		if truthy, ok := staticValueTruthy(condVal); ok {
			if truthy {
				return staticEvaluator.mayBeStaticNaN(cond.WhenTrue, false, state)
			}
			return staticEvaluator.mayBeStaticNaN(cond.WhenFalse, false, state)
		}
	}
	if !staticEvaluator.isClosedStaticExpr(cond.Condition, state) {
		return false
	}
	return staticEvaluator.mayBeStaticNaN(cond.WhenTrue, false, state) ||
		staticEvaluator.mayBeStaticNaN(cond.WhenFalse, false, state)
}

func (staticEvaluator *StaticStringEvaluator) mayBeStaticNaNCall(node *ast.Node, state *staticNaNWalkState) bool {
	callee := utils.SkipAssertionsAndParens(node.AsCallExpression().Expression)
	if callee == nil {
		return false
	}
	// Object.freeze / seal / preventExtensions return their first argument verbatim.
	if method, ok := staticEvaluator.builtinMethodName(callee, "Object"); ok {
		switch method {
		case "freeze", "seal", "preventExtensions":
			args := node.Arguments()
			if len(args) == 0 {
				return false
			}
			if args[0].Kind != ast.KindSpreadElement {
				for _, extra := range args[1:] {
					if !staticEvaluator.isClosedStaticArg(extra, state) {
						return false
					}
				}
				return staticEvaluator.mayBeStaticNaN(args[0], false, state)
			}
			return staticEvaluator.isClosedStaticExpr(node, state)
		case "is", "keys", "values", "entries", "isExtensible", "isFrozen", "isSealed":
			return false
		}
	}
	if method, ok := staticEvaluator.builtinMethodName(callee, "Date"); ok && method == "parse" {
		if arguments, ok := staticEvaluator.evalCallArguments(node); ok {
			text := "undefined"
			if len(arguments) > 0 {
				text, ok = staticValueToString(arguments[0])
				if !ok || len(text) > maxStaticStringLength {
					return false
				}
			}
			return ecmascript.DateParseMayBeNaN(text)
		}
		return staticEvaluator.isClosedStaticExpr(node, state)
	}
	if staticEvaluator.isNonNaNBuiltinCall(callee, state) {
		return false
	}
	// If a modeled numeric built-in failed despite all arguments folding concretely,
	// the call throws in JavaScript (e.g. `Number(Symbol.iterator)`, `Math.floor(1n)`).
	if staticEvaluator.isModeledNumericBuiltinCallee(callee) {
		if _, ok := staticEvaluator.evalCallArguments(node); ok {
			return false
		}
	}
	return staticEvaluator.isClosedStaticExpr(node, state)
}

func (staticEvaluator *StaticStringEvaluator) isModeledNumericBuiltinCallee(callee *ast.Node) bool {
	if staticEvaluator.isBuiltinValue(callee, "Number") ||
		staticEvaluator.isBuiltinValue(callee, "parseInt") ||
		staticEvaluator.isBuiltinValue(callee, "parseFloat") {
		return true
	}
	if method, ok := staticEvaluator.builtinMethodName(callee, "Number"); ok &&
		(method == "parseInt" || method == "parseFloat") {
		return true
	}
	if method, ok := staticEvaluator.builtinMethodName(callee, "Math"); ok {
		_, isMath := ecmascript.LookupMathBuiltin(method)
		return isMath
	}
	return false
}

func (staticEvaluator *StaticStringEvaluator) isNonNaNBuiltinCall(callee *ast.Node, state *staticNaNWalkState) bool {
	if method, ok := staticEvaluator.builtinMethodName(callee, "Number"); ok && (method == "isNaN" || method == "isFinite") {
		return true
	}
	if method, ok := staticEvaluator.builtinMethodName(callee, "Math"); ok && (method == "clz32" || method == "imul") {
		return true
	}
	if method, ok := staticEvaluator.builtinMethodName(callee, "Array"); ok && (method == "isArray" || method == "of") {
		return true
	}
	if method, ok := staticEvaluator.builtinMethodName(callee, "String"); ok && (method == "fromCharCode" || method == "fromCodePoint" || method == "raw") {
		return true
	}
	if method, ok := staticEvaluator.builtinMethodName(callee, "Symbol"); ok && (method == "for" || method == "keyFor") {
		return true
	}
	if staticEvaluator.resolvesToNonNaNDirectBuiltin(callee, state) {
		return true
	}
	if ast.IsAccessExpression(callee) {
		if name, ok := staticEvaluator.evalAccessExpressionKey(callee); ok && staticNonNaNPrototypeMethods[name] {
			// Guard against plain objects like `{ toFixed: Number }` that shadow
			// a prototype method name with a NaN-producing built-in.
			if !staticEvaluator.mayBePlainObjectExpr(utils.AccessExpressionObject(callee), state) {
				return true
			}
		}
	}
	return false
}

func (staticEvaluator *StaticStringEvaluator) resolvesToNonNaNDirectBuiltin(node *ast.Node, state *staticNaNWalkState) bool {
	node = utils.SkipAssertionsAndParens(node)
	if node == nil || !ast.IsIdentifier(node) || !staticEvaluator.resolveIdentifiers {
		return false
	}
	name := node.Text()
	if staticNonNaNDirectCallNames[name] && staticEvaluator.isBuiltinIdentifier(node, name) {
		return true
	}
	initializer, symbol, ok := staticEvaluator.resolveIdentifierInitializer(node)
	if !ok || state.seen[symbol] {
		return false
	}
	if state.seen == nil {
		state.seen = make(map[*ast.Symbol]bool, 4)
	}
	state.seen[symbol] = true
	defer delete(state.seen, symbol)
	return staticEvaluator.resolvesToNonNaNDirectBuiltin(initializer, state)
}

func (staticEvaluator *StaticStringEvaluator) isNonNaNPropertyBase(node *ast.Node) bool {
	expr := utils.SkipAssertionsAndParens(node)
	if expr == nil {
		return false
	}
	if expr.Kind == ast.KindRegularExpressionLiteral {
		return true
	}
	if ast.IsIdentifier(expr) {
		name := expr.Text()
		return staticBuiltinNames[name] && staticEvaluator.isBuiltinIdentifier(expr, name)
	}
	if ast.IsAccessExpression(expr) {
		if key, ok := utils.AccessExpressionStaticName(expr); ok && key == "prototype" {
			base := utils.SkipAssertionsAndParens(utils.AccessExpressionObject(expr))
			if base != nil && ast.IsIdentifier(base) {
				name := base.Text()
				return staticBuiltinNames[name] && staticEvaluator.isBuiltinIdentifier(base, name)
			}
		}
	}
	return false
}

func (staticEvaluator *StaticStringEvaluator) isProvablyStringExpr(node *ast.Node) bool {
	expr := utils.SkipAssertionsAndParens(node)
	if expr == nil {
		return false
	}
	switch expr.Kind {
	case ast.KindStringLiteral, ast.KindNoSubstitutionTemplateLiteral, ast.KindTemplateExpression:
		return true
	}
	value, ok := staticEvaluator.EvalValue(expr)
	return ok && staticValueIsString(value)
}

func (staticEvaluator *StaticStringEvaluator) mayBePlainObjectExpr(node *ast.Node, state *staticNaNWalkState) bool {
	expr := utils.SkipAssertionsAndParens(node)
	if expr == nil {
		return true
	}
	switch expr.Kind {
	case ast.KindNumericLiteral, ast.KindStringLiteral, ast.KindNoSubstitutionTemplateLiteral,
		ast.KindTemplateExpression, ast.KindBigIntLiteral, ast.KindTrueKeyword,
		ast.KindFalseKeyword, ast.KindNullKeyword, ast.KindUndefinedKeyword,
		ast.KindRegularExpressionLiteral, ast.KindArrayLiteralExpression,
		ast.KindPrefixUnaryExpression, ast.KindTypeOfExpression, ast.KindVoidExpression:
		return false
	case ast.KindObjectLiteralExpression:
		return true
	case ast.KindBinaryExpression:
		binary := expr.AsBinaryExpression()
		if binary == nil || binary.OperatorToken == nil {
			return true
		}
		switch binary.OperatorToken.Kind {
		case ast.KindPlusToken, ast.KindMinusToken, ast.KindAsteriskToken, ast.KindSlashToken,
			ast.KindPercentToken, ast.KindAsteriskAsteriskToken, ast.KindBarToken,
			ast.KindAmpersandToken, ast.KindCaretToken, ast.KindLessThanLessThanToken,
			ast.KindGreaterThanGreaterThanToken, ast.KindGreaterThanGreaterThanGreaterThanToken,
			ast.KindEqualsEqualsToken, ast.KindExclamationEqualsToken,
			ast.KindEqualsEqualsEqualsToken, ast.KindExclamationEqualsEqualsToken,
			ast.KindLessThanToken, ast.KindLessThanEqualsToken,
			ast.KindGreaterThanToken, ast.KindGreaterThanEqualsToken,
			ast.KindInKeyword, ast.KindInstanceOfKeyword:
			return false
		}
	case ast.KindCallExpression:
		callee := utils.SkipAssertionsAndParens(expr.AsCallExpression().Expression)
		if callee == nil {
			return true
		}
		for _, name := range []string{"Number", "String", "Boolean", "BigInt", "parseInt", "parseFloat", "isNaN", "isFinite", "Date"} {
			if staticEvaluator.isBuiltinValue(callee, name) {
				return false
			}
		}
		if _, ok := staticEvaluator.builtinMethodName(callee, "Math"); ok {
			return false
		}
		if _, ok := staticEvaluator.builtinMethodName(callee, "Date"); ok {
			return false
		}
		if _, ok := staticEvaluator.builtinMethodName(callee, "Number"); ok {
			return false
		}
		if _, ok := staticEvaluator.builtinMethodName(callee, "String"); ok {
			return false
		}
		if _, ok := staticEvaluator.builtinMethodName(callee, "Array"); ok {
			return false
		}
	case ast.KindIdentifier:
		if !staticEvaluator.resolveIdentifiers {
			return true
		}
		if name := expr.Text(); staticBuiltinNames[name] && staticEvaluator.isBuiltinIdentifier(expr, name) {
			return false
		}
		initializer, symbol, ok := staticEvaluator.resolveIdentifierInitializer(expr)
		if !ok || state.seen[symbol] {
			return true
		}
		if state.seen == nil {
			state.seen = make(map[*ast.Symbol]bool, 4)
		}
		state.seen[symbol] = true
		defer delete(state.seen, symbol)
		return staticEvaluator.mayBePlainObjectExpr(initializer, state)
	}
	return true
}

func (staticEvaluator *StaticStringEvaluator) isClosedStaticExpr(node *ast.Node, state *staticNaNWalkState) (closed bool) {
	expr := utils.SkipAssertionsAndParens(node)
	if expr == nil {
		return false
	}
	if cached, ok := state.closedMemo[expr]; ok {
		return cached
	}
	if state.steps >= maxStaticNaNWalkSteps {
		state.exhausted = true
		return true
	}
	state.steps++
	prevCycle := state.hitCycle
	defer func() {
		if !state.hitCycle && !state.exhausted {
			if state.closedMemo == nil {
				state.closedMemo = make(map[*ast.Node]bool, 8)
			}
			state.closedMemo[expr] = closed
		}
		state.hitCycle = state.hitCycle || prevCycle
	}()

	switch expr.Kind {
	case ast.KindNumericLiteral, ast.KindStringLiteral, ast.KindNoSubstitutionTemplateLiteral,
		ast.KindBigIntLiteral, ast.KindTrueKeyword, ast.KindFalseKeyword,
		ast.KindNullKeyword, ast.KindUndefinedKeyword, ast.KindRegularExpressionLiteral,
		ast.KindVoidExpression:
		return true
	case ast.KindTemplateExpression:
		tpl := expr.AsTemplateExpression()
		if tpl == nil || tpl.TemplateSpans == nil {
			return true
		}
		for _, span := range tpl.TemplateSpans.Nodes {
			if !staticEvaluator.isClosedStaticExpr(span.AsTemplateSpan().Expression, state) {
				return false
			}
		}
		return true
	case ast.KindArrayLiteralExpression:
		for _, element := range expr.Elements() {
			if element.Kind == ast.KindOmittedExpression {
				continue
			}
			if !staticEvaluator.isClosedStaticArg(element, state) {
				return false
			}
		}
		return true
	case ast.KindObjectLiteralExpression:
		for _, prop := range expr.Properties() {
			switch prop.Kind {
			case ast.KindPropertyAssignment:
				assignment := prop.AsPropertyAssignment()
				if assignment == nil {
					return false
				}
				if name := assignment.Name(); name != nil && name.Kind == ast.KindComputedPropertyName {
					if !staticEvaluator.isClosedStaticExpr(name.Expression(), state) {
						return false
					}
				}
				if !staticEvaluator.isClosedStaticExpr(assignment.Initializer, state) {
					return false
				}
			case ast.KindShorthandPropertyAssignment:
				shorthand := prop.AsShorthandPropertyAssignment()
				if shorthand == nil || !staticEvaluator.isClosedStaticExpr(shorthand.Name(), state) {
					return false
				}
			case ast.KindSpreadAssignment:
				spread := prop.AsSpreadAssignment()
				if spread == nil || !staticEvaluator.isClosedStaticExpr(spread.Expression, state) {
					return false
				}
			default:
				return false
			}
		}
		return true
	case ast.KindIdentifier:
		if !staticEvaluator.resolveIdentifiers {
			return false
		}
		name := expr.Text()
		if staticBuiltinNames[name] && staticEvaluator.isBuiltinIdentifier(expr, name) {
			return true
		}
		initializer, symbol, ok := staticEvaluator.resolveIdentifierInitializer(expr)
		if !ok {
			return false
		}
		if isAggregateLiteral(initializer) && staticEvaluator.hasPropertyMutation(symbol) {
			return false
		}
		if state.seen[symbol] {
			state.hitCycle = true
			return false
		}
		if state.seen == nil {
			state.seen = make(map[*ast.Symbol]bool, 4)
		}
		state.seen[symbol] = true
		defer delete(state.seen, symbol)
		return staticEvaluator.isClosedStaticExpr(initializer, state)
	case ast.KindTypeOfExpression:
		return staticEvaluator.isClosedStaticExpr(expr.Expression(), state)
	case ast.KindPrefixUnaryExpression:
		unary := expr.AsPrefixUnaryExpression()
		if unary == nil {
			return false
		}
		switch unary.Operator {
		case ast.KindPlusToken, ast.KindMinusToken, ast.KindTildeToken, ast.KindExclamationToken:
			return staticEvaluator.isClosedStaticExpr(unary.Operand, state)
		default:
			return false
		}
	case ast.KindBinaryExpression:
		return staticEvaluator.isClosedStaticBinary(expr.AsBinaryExpression(), state)
	case ast.KindConditionalExpression:
		cond := expr.AsConditionalExpression()
		if cond == nil {
			return false
		}
		if condVal, ok := staticEvaluator.EvalValue(cond.Condition); ok {
			if truthy, ok := staticValueTruthy(condVal); ok {
				if truthy {
					return staticEvaluator.isClosedStaticExpr(cond.WhenTrue, state)
				}
				return staticEvaluator.isClosedStaticExpr(cond.WhenFalse, state)
			}
		}
		return staticEvaluator.isClosedStaticExpr(cond.Condition, state) &&
			(staticEvaluator.isClosedStaticExpr(cond.WhenTrue, state) ||
				staticEvaluator.isClosedStaticExpr(cond.WhenFalse, state))
	case ast.KindPropertyAccessExpression:
		if expr.Name().Kind == ast.KindPrivateIdentifier {
			return false
		}
		return staticEvaluator.isClosedStaticExpr(utils.AccessExpressionObject(expr), state)
	case ast.KindElementAccessExpression:
		access := expr.AsElementAccessExpression()
		if access == nil {
			return false
		}
		return staticEvaluator.isClosedStaticExpr(access.Expression, state) &&
			staticEvaluator.isClosedStaticExpr(access.ArgumentExpression, state)
	case ast.KindCallExpression:
		for _, arg := range expr.Arguments() {
			if !staticEvaluator.isClosedStaticArg(arg, state) {
				return false
			}
		}
		return staticEvaluator.isClosedStaticCallTarget(expr.AsCallExpression().Expression, state)
	case ast.KindNewExpression:
		for _, arg := range expr.Arguments() {
			if !staticEvaluator.isClosedStaticArg(arg, state) {
				return false
			}
		}
		return staticEvaluator.isClosedStaticNewTarget(expr.AsNewExpression().Expression, state)
	case ast.KindTaggedTemplateExpression:
		tagged := expr.AsTaggedTemplateExpression()
		if tagged == nil || !staticEvaluator.isBuiltinMethodValue(tagged.Tag, "String", "raw") {
			return false
		}
		if tagged.Template != nil && tagged.Template.Kind == ast.KindTemplateExpression {
			return staticEvaluator.isClosedStaticExpr(tagged.Template, state)
		}
		return true
	default:
		return false
	}
}

func (staticEvaluator *StaticStringEvaluator) isClosedStaticArg(arg *ast.Node, state *staticNaNWalkState) bool {
	if arg == nil {
		return false
	}
	if arg.Kind == ast.KindSpreadElement {
		return staticEvaluator.isClosedStaticExpr(arg.Expression(), state)
	}
	return staticEvaluator.isClosedStaticExpr(arg, state)
}

func (staticEvaluator *StaticStringEvaluator) isClosedStaticBinary(binary *ast.BinaryExpression, state *staticNaNWalkState) bool {
	if binary == nil || binary.OperatorToken == nil {
		return false
	}
	switch binary.OperatorToken.Kind {
	case ast.KindCommaToken, ast.KindEqualsToken:
		return staticEvaluator.isClosedStaticExpr(binary.Right, state)
	case ast.KindBarBarToken:
		if leftVal, ok := staticEvaluator.EvalValue(binary.Left); ok {
			if truthy, ok := staticValueTruthy(leftVal); ok {
				if truthy {
					return true
				}
				return staticEvaluator.isClosedStaticExpr(binary.Right, state)
			}
		}
		return staticEvaluator.isClosedStaticExpr(binary.Left, state)
	case ast.KindAmpersandAmpersandToken:
		if leftVal, ok := staticEvaluator.EvalValue(binary.Left); ok {
			if truthy, ok := staticValueTruthy(leftVal); ok {
				if !truthy {
					return true
				}
				return staticEvaluator.isClosedStaticExpr(binary.Right, state)
			}
		}
		return staticEvaluator.isClosedStaticExpr(binary.Left, state)
	case ast.KindQuestionQuestionToken:
		if leftVal, ok := staticEvaluator.EvalValue(binary.Left); ok {
			if !staticValueNullish(leftVal) {
				return true
			}
			return staticEvaluator.isClosedStaticExpr(binary.Right, state)
		}
		return staticEvaluator.isClosedStaticExpr(binary.Left, state)
	case ast.KindPlusToken, ast.KindMinusToken, ast.KindAsteriskToken, ast.KindSlashToken,
		ast.KindPercentToken, ast.KindAsteriskAsteriskToken, ast.KindBarToken,
		ast.KindAmpersandToken, ast.KindCaretToken, ast.KindLessThanLessThanToken,
		ast.KindGreaterThanGreaterThanToken, ast.KindGreaterThanGreaterThanGreaterThanToken,
		ast.KindEqualsEqualsToken, ast.KindExclamationEqualsToken,
		ast.KindEqualsEqualsEqualsToken, ast.KindExclamationEqualsEqualsToken,
		ast.KindLessThanToken, ast.KindLessThanEqualsToken,
		ast.KindGreaterThanToken, ast.KindGreaterThanEqualsToken:
		return staticEvaluator.isClosedStaticExpr(binary.Left, state) &&
			staticEvaluator.isClosedStaticExpr(binary.Right, state)
	default:
		return false
	}
}

func (staticEvaluator *StaticStringEvaluator) isClosedStaticCallTarget(node *ast.Node, state *staticNaNWalkState) bool {
	callee := utils.SkipAssertionsAndParens(node)
	if callee == nil {
		return false
	}
	if ast.IsAccessExpression(callee) {
		if ast.IsPropertyAccessExpression(callee) && callee.Name().Kind == ast.KindPrivateIdentifier {
			return false
		}
		obj := utils.AccessExpressionObject(callee)
		if !staticEvaluator.isClosedStaticExpr(obj, state) {
			return false
		}
		if name, ok := staticEvaluator.evalAccessExpressionKey(callee); ok {
			if namespace, isBuiltin := staticEvaluator.resolveBuiltinNamespaceName(obj, state); isBuiltin {
				if namespace == "Math" {
					_, isMath := ecmascript.LookupMathBuiltin(name)
					return isMath
				}
				return staticAllowedStaticMethods[namespace][name]
			}
			if staticAllowedPrototypeMethods[name] {
				return true
			}
			return staticEvaluator.mayBePlainObjectExpr(obj, state)
		}
		if ast.IsElementAccessExpression(callee) {
			return staticEvaluator.isClosedStaticExpr(callee.AsElementAccessExpression().ArgumentExpression, state)
		}
		return false
	}
	if ast.IsIdentifier(callee) {
		if !staticEvaluator.resolveIdentifiers {
			return false
		}
		name := callee.Text()
		if staticDirectCallNames[name] && staticEvaluator.isBuiltinIdentifier(callee, name) {
			return true
		}
		initializer, symbol, ok := staticEvaluator.resolveIdentifierInitializer(callee)
		if !ok || state.seen[symbol] {
			return false
		}
		if state.seen == nil {
			state.seen = make(map[*ast.Symbol]bool, 4)
		}
		state.seen[symbol] = true
		defer delete(state.seen, symbol)
		return staticEvaluator.isClosedStaticCallTarget(initializer, state)
	}
	return staticEvaluator.isClosedStaticExpr(callee, state)
}

func (staticEvaluator *StaticStringEvaluator) resolveBuiltinNamespaceName(node *ast.Node, state *staticNaNWalkState) (string, bool) {
	expr := utils.SkipAssertionsAndParens(node)
	if expr == nil || !ast.IsIdentifier(expr) || !staticEvaluator.resolveIdentifiers {
		return "", false
	}
	name := expr.Text()
	// NaN, Infinity, and undefined are primitive globals, not static namespaces
	// (e.g. `(NaN).toFixed(2)` invokes Number.prototype.toFixed).
	if name != "NaN" && name != "Infinity" && name != "undefined" &&
		staticBuiltinNames[name] && staticEvaluator.isBuiltinIdentifier(expr, name) {
		return name, true
	}
	initializer, symbol, ok := staticEvaluator.resolveIdentifierInitializer(expr)
	if !ok || state.seen[symbol] {
		return "", false
	}
	if state.seen == nil {
		state.seen = make(map[*ast.Symbol]bool, 4)
	}
	state.seen[symbol] = true
	defer delete(state.seen, symbol)
	return staticEvaluator.resolveBuiltinNamespaceName(initializer, state)
}

func (staticEvaluator *StaticStringEvaluator) isClosedStaticNewTarget(node *ast.Node, state *staticNaNWalkState) bool {
	callee := utils.SkipAssertionsAndParens(node)
	if callee == nil || !staticEvaluator.resolveIdentifiers {
		return false
	}
	if ast.IsIdentifier(callee) {
		name := callee.Text()
		if staticNewAllowedNames[name] && staticEvaluator.isBuiltinIdentifier(callee, name) {
			return true
		}
		initializer, symbol, ok := staticEvaluator.resolveIdentifierInitializer(callee)
		if !ok || state.seen[symbol] {
			return false
		}
		if state.seen == nil {
			state.seen = make(map[*ast.Symbol]bool, 4)
		}
		state.seen[symbol] = true
		defer delete(state.seen, symbol)
		return staticEvaluator.isClosedStaticNewTarget(initializer, state)
	}
	return staticEvaluator.isClosedStaticExpr(callee, state)
}
