package jsxa11yutil

import (
	"math"
	"math/big"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
)

// LiteralPropToNumber mirrors upstream's `Number(getLiteralPropValue(prop))`
// pipeline — the exact pattern used by jsx-a11y/tabindex-no-positive's
// `Number(getLiteralPropValue(attribute))` extraction before the `> 0`
// gate. Returns (value, true) for a JS-Number-coerced result, or
// (0, false) when the coercion produces NaN (in which case upstream's
// `if (isNaN(value) || value <= 0) return;` short-circuits silently).
//
// Behavior table (validated against upstream eslint-plugin-jsx-a11y
// v6 via /tmp/tnp-verify):
//
//	Boolean form `<X tabIndex />`              → (1, true)   [extractValue null-attr → true → Number(true)=1]
//	`tabIndex={true}` / `tabIndex="true"`       → (1, true)   [jsxAstUtilsLiteralCoerce → bool]
//	`tabIndex={false}` / `tabIndex="false"`     → (0, true)
//	`tabIndex="5"` / `tabIndex="0x10"`          → ToNumber per JS StringToNumber
//	`tabIndex="abc"` / `tabIndex="-0x10"`       → (0, false)  [NaN]
//	`tabIndex=""` / `tabIndex="  "` / `{""}`    → (0, true)   [Number("")=0]
//	`tabIndex={1.589}` (non-integer)            → (1.589, true)  — NOT filtered, unlike no-noninteractive-tabindex
//	`tabIndex={undefined}`                      → (0, false)  [Number(undefined)=NaN]
//	`tabIndex={null}`                           → (0, false)  [LITERAL_TYPES.Literal: null→"null" → NaN]
//	`tabIndex={someVar}` (non-undefined Ident)  → (0, true)   [LITERAL_TYPES.Identifier=()=>null → Number(null)=0]
//	`tabIndex={[]}`                             → (0, true)   [empty array.join=""]
//	`tabIndex={[5]}` / `{[Infinity]}`           → 5 / +Inf — element extracted via TYPES path
//	`tabIndex={[5,6]}` / `{[null]}`             → (0, false) / (0, true)
//	`tabIndex={+true}` / `{!0}` / `{~-2}`       → unary applied per JS ToNumber semantics on operand
//	`tabIndex={delete a.b}`                     → (1, true)   [delete returns boolean true]
//	Other complex (Call / Member / Binary /
//	  Conditional / Logical / New / ...)         → (0, true)   [LITERAL_TYPES noop → null → Number(null)=0]
//
// Divergences vs jsxa11yutil.GetTabIndex (used by no-noninteractive-tabindex):
//
//   - boolean form here yields 1 (a positive number) so `tabIndex={true}`
//     reports; GetTabIndex returns "undefined" for the same shape so
//     no-noninteractive-tabindex skips it.
//   - non-integer numerics here pass through unfiltered (so `tabIndex={1.589}`
//     reports under tabindex-no-positive but is skipped by GetTabIndex's
//     `Number.isInteger` filter in step 1).
//   - this function does NOT have a `getPropValue` fallback path — upstream
//     tabindex-no-positive calls only `getLiteralPropValue`, so e.g.
//     `tabIndex={cond ? 1 : 2}` here yields 0 (LITERAL_TYPES.Conditional is
//     noop) and the rule skips; GetTabIndex's step 2 would resolve to 1 and
//     trigger no-noninteractive-tabindex's report.
func LiteralPropToNumber(attr *ast.Node, sourceText string) (float64, bool) {
	if attr == nil {
		return 0, false
	}
	if AttributeIsBooleanForm(attr) {
		// `<div tabIndex />` — extractValue null-attribute-value path returns
		// JS boolean true, then `Number(true) = 1`.
		return 1, true
	}
	// JsxAttribute with a *direct* StringLiteral initializer (the
	// `tabIndex="..."` shape, NOT `tabIndex={"..."}` which wraps in a
	// JsxExpression) is an HTML-style attribute string. babel's JSX parser
	// decodes HTML entities (`&#49;` → "1", `&nbsp;` → U+00A0, etc.) before
	// surfacing the value to lint rules. tsgo does NOT decode in its
	// StringLiteral.Text, so directAttributeStringValue applies
	// jsxtransforms.DecodeEntities to realign with upstream
	// `getLiteralPropValue` output for this shape. Only the direct-
	// StringLiteral path needs this — `tabIndex={"&#49;"}` stays opaque
	// (the inner StringLiteral is a JS expression, where entities are
	// not decoded).
	if decoded, ok := directAttributeStringValue(attr); ok {
		return jsValueToNumber(jsxAstUtilsLiteralCoerce(decoded))
	}
	inner := attributeInnerExpression(attr)
	if inner == nil {
		// `<div tabIndex={} />` — empty JsxExpression (only emitted for
		// malformed source). Upstream's getLiteralPropValue would route
		// through "type not in LITERAL_TYPES" → null → Number(null) = 0,
		// but the JSXEmptyExpression path produces undefined in some
		// builds. Treat as NaN to skip — the rule is permissive on
		// malformed input.
		return 0, false
	}
	return jsValueToNumber(literalPropValue(inner))
}

// jsValueToNumber implements JS ToNumber on the kinds produced by
// literalPropValue / staticEval.
//
// Returns (0, false) when the result would be NaN (the rule's `isNaN(value)`
// guard skips, so we surface NaN via ok=false rather than returning a
// sentinel NaN value).
func jsValueToNumber(v jsValue) (float64, bool) {
	f, ok, _ := evalToNumberDepth(v, 0, false)
	return f, ok
}

// evalToNumberDepth implements JS ToNumber while threading recursion depth and
// tracking indeterminate results for constantOnly callers.
func evalToNumberDepth(v jsValue, depth int, constantOnly bool) (num float64, ok bool, indeterminate bool) {
	if depth > maxStaticEvalDepth {
		return 0, false, constantOnly
	}
	switch v.Kind {
	case jvNumber:
		if math.IsNaN(v.Num) {
			return 0, false, false
		}
		return v.Num, true, false
	case jvString:
		if v.Truncated {
			return 0, false, constantOnly
		}
		f, valid := ecmascript.StringToNumber(v.Str)
		return f, valid, false
	case jvExprString:
		s, trunc := materializeExprStringDepth(v.Node, depth+1, constantOnly)
		if trunc {
			return 0, false, constantOnly
		}
		f, valid := ecmascript.StringToNumber(s)
		return f, valid, false
	case jvArray:
		return evalArrayToNumber(v.Node, v.Bool, depth+1, constantOnly)
	case jvBool:
		if v.Bool {
			return 1, true, false
		}
		return 0, true, false
	case jvBigInt:
		if v.Big == nil {
			return 0, true, false
		}
		// JS spec: `>` / `<` / `>=` / `<=` between a BigInt and a Number
		// coerces both via mathematical comparison without ToNumber (so
		// `2n > 0` is true), and `Number(bigint)` itself raises TypeError.
		// But upstream eslint-plugin-jsx-a11y calls JS `Number(...)` then
		// compares with `<= 0`, which for BigInt yields the float64 cast
		// (`Number(2n) === 2`). Mirror that — beyond-Float64-range BigInts
		// become ±Inf, which JS reports the same way (`Infinity > 0`).
		f, _ := new(big.Float).SetInt(v.Big).Float64()
		if math.IsNaN(f) {
			return 0, false, false
		}
		return f, true, false
	case jvNull:
		// jsx-ast-utils LITERAL_TYPES.Identifier (non-undefined) yields JS
		// null → Number(null) = 0. Note that the *null literal* `tabIndex={null}`
		// is routed through literalPropValue's KindNullKeyword arm, which
		// returns jvString "null" (LITERAL_TYPES.Literal special-case) and
		// lands on the jvString arm above with Number("null") = NaN.
		return 0, true, false
	case jvUndef:
		// Number(undefined) = NaN
		return 0, false, false
	case jvObject:
		if constantOnly {
			// Object literals may define custom `valueOf` / `[Symbol.toPrimitive]`.
			return 0, false, true
		}
		return 0, false, false
	case jvUnknown:
		return 0, false, constantOnly
	}
	// jvFunction / jvTruthy — upstream returns objects / functions
	// here, all of which ToPrimitive→ToNumber to NaN.
	return 0, false, false
}

// evalArrayToNumber implements JS `Number(arr)` (ECMA-262 ToPrimitive →
// Array.prototype.toString() → StringToNumber) in a single pass so every array
// element is evaluated at most once.
//
//   - 0 surviving elements (`[]`, or `[null]` under LITERAL_TYPES filterNull)
//     join to `""` → `0`.
//   - 2 or more surviving elements always join with `","`, which is never a
//     valid StringNumericLiteral → `NaN` (in constantOnly mode, indeterminate
//     when any element is a spread or unknown).
//   - 1 surviving element converts its already-evaluated jsValue directly,
//     preserving >4KB string literals returned by expressions (e.g.
//     `[true ? longStr : "0"]`, `[true && longStr]`) without copying through
//     exprStringWriter, while keeping the 4KB cap for synthesized strings
//     (`jvExprString` / `Truncated`) and exact JS Array.prototype.toString
//     semantics (`[true]` → `"true"` → NaN, `[null]` / `[undefined]` → `""` → 0).
func evalArrayToNumber(node *ast.Node, filterNull bool, depth int, constantOnly bool) (num float64, ok bool, indeterminate bool) {
	if node == nil || depth > maxStaticEvalDepth {
		return 0, false, constantOnly
	}
	arr := node.AsArrayLiteralExpression()
	if arr == nil || arr.Elements == nil || len(arr.Elements.Nodes) == 0 {
		return 0, true, false
	}
	if !filterNull && !constantOnly && len(arr.Elements.Nodes) >= 2 {
		return 0, false, false
	}
	var sole jsValue
	hasSole := false
	multi := false
	evaluated := 0
	for _, el := range arr.Elements.Nodes {
		if el == nil || el.Kind == ast.KindOmittedExpression {
			if hasSole {
				if !constantOnly {
					return 0, false, false
				}
				multi = true
			} else {
				sole = jsUndef
				hasSole = true
			}
			continue
		}
		if constantOnly && ast.SkipParentheses(el).Kind == ast.KindSpreadElement {
			return 0, false, true
		}
		if filterNull && ast.SkipParentheses(el).Kind == ast.KindNullKeyword {
			continue
		}
		evaluated++
		if evaluated > maxExprStringNodes {
			return 0, false, constantOnly
		}
		ev := staticEvalDepth(el, depth+1, constantOnly)
		if constantOnly && ev.Kind == jvUnknown {
			return 0, false, true
		}
		if filterNull && ev.Kind == jvNull {
			continue
		}
		if hasSole {
			if !constantOnly {
				return 0, false, false
			}
			multi = true
			continue
		}
		sole = ev
		hasSole = true
	}
	if multi {
		return 0, false, false
	}
	if !hasSole {
		return 0, true, false
	}
	switch sole.Kind {
	case jvString:
		if sole.Truncated {
			return 0, false, constantOnly
		}
		f, valid := ecmascript.StringToNumber(sole.Str)
		return f, valid, false
	case jvArray:
		return evalArrayToNumber(sole.Node, sole.Bool, depth+1, constantOnly)
	case jvExprString:
		s, trunc := materializeExprStringDepth(sole.Node, depth+1, constantOnly)
		if trunc {
			return 0, false, constantOnly
		}
		f, valid := ecmascript.StringToNumber(s)
		return f, valid, false
	case jvNumber:
		if math.IsNaN(sole.Num) {
			return 0, false, false
		}
		if sole.Num == 0 {
			return 0, true, false
		}
		return sole.Num, true, false
	case jvBigInt:
		if sole.Big == nil {
			return 0, true, false
		}
		f, _ := new(big.Float).SetInt(sole.Big).Float64()
		if math.IsNaN(f) {
			return 0, false, false
		}
		return f, true, false
	case jvNull, jvUndef:
		// `[null].toString() === ""`, `[undefined].toString() === ""` → Number("") === 0.
		return 0, true, false
	case jvObject:
		if constantOnly {
			return 0, false, true
		}
		return 0, false, false
	case jvUnknown:
		if constantOnly {
			return 0, false, true
		}
		return 0, true, false
	default:
		// jvBool (`"true"` / `"false"`), jvFunction, jvTruthy → all coerce to NaN.
		return 0, false, false
	}
}

// jsToInt32 implements ECMA-262 7.1.6 ToInt32: ToNumber → truncate → mod 2^32
// → wrap into signed-int32 range. NaN / ±Infinity all yield 0 per spec.
// Used by the `~` operator's pre-bitwise coercion.
func jsToInt32(f float64) int32 {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0
	}
	n := math.Mod(math.Trunc(f), 4294967296.0)
	if n >= 2147483648.0 {
		n -= 4294967296.0
	} else if n < -2147483648.0 {
		n += 4294967296.0
	}
	return int32(n)
}
