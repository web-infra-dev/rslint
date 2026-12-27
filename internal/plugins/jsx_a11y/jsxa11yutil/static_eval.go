package jsxa11yutil

// staticEval ports jsx-ast-utils' `getPropValue` semantics so that jsx-a11y
// rules can distinguish "is the empty string" from "is truthy" precisely —
// alt-text's `(altValue && !isNullValued) || altValue === ''` check makes
// this distinction load-bearing.
//
// Why not reuse tsgo's evaluator.NewEvaluator (shim/evaluator/shim.go)?
// That evaluator is built for const-enum / readonly literal-type evaluation:
// it covers numeric arithmetic, bitwise ops, `+` string concat and template
// expressions, but DELIBERATELY OMITS the operators alt-text depends on —
// `&&` / `||` / `??` short-circuits, ConditionalExpression, PrefixUnary `!`,
// boolean / null literals. It also routes through `jsnum.Number` and
// `jsnum.PseudoBigInt`, which are typescript-go-internal types not exposed
// via the shim. So a partial reuse would still need this file's logic;
// keeping a single integrated evaluator is cleaner.
//
// Helpers we DO reuse from rslint utils / tsgo shim:
//
//	utils.NormalizeNumericLiteral / NormalizeBigIntLiteral — text → value
//	utils.IsUndefinedIdentifier                            — undefined check
//	utils.GetStaticStringValue                             — used by callers
//	ast.SkipOuterExpressions(OEKParentheses|OEKAssertions) — wrapper unwrap
//	ast.IsUndefinedIdentifier (TODO if needed)             — N/A
//
// The semantics modeled here mirror jsx-ast-utils v3 — see
// https://github.com/jsx-eslint/jsx-ast-utils/tree/main/src/values for the
// extractors per node type. Verified empirically against ESLint via probe
// scripts; see /tmp/jsx-a11y-verify if you need to re-check.

import (
	"math"
	"math/big"
	"strings"
	"unicode/utf8"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/web-infra-dev/rslint/internal/plugins/react/reactutil"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
)

const (
	// maxStaticEvalDepth bounds recursion across staticEvalDepth,
	// exprStringWriter, array materialization, numeric coercion, and equality
	// checks so pathologically nested ASTs cannot stack-overflow.
	maxStaticEvalDepth = 64
	// maxExprStringBytes and maxExprStringNodes cap total work when
	// materializing lazy jvExprString / jvArray values into a single
	// strings.Builder.
	maxExprStringBytes = 4096
	maxExprStringNodes = 256
	// maxStaticBigIntBits caps BigInt arithmetic/shift results so shifts like
	// `1n << 10000000n` cannot cause unbounded memory allocation.
	maxStaticBigIntBits = 1024
)

// jsValue is a statically-evaluated JavaScript value, mirroring the shape of
// jsx-ast-utils' `getPropValue` output. Returning the actual value (instead of
// just a truthy / falsy bit) is required because alt-text and similar a11y
// rules distinguish three states: truthy, falsy, AND empty-string, and the
// `=== ”` branch alone takes precedence over truthiness.
//
// Discriminated by Kind. Only the field corresponding to Kind is meaningful.
//
//	Kind == jvString     → Str, Truncated (true when capped by exprStringWriter)
//	Kind == jvExprString → Node (lazy non-empty synthesized string for Call/Member/JSX)
//	Kind == jvArray      → Node (lazy ArrayLiteralExpression), Bool (filter top-level null per LITERAL_TYPES)
//	Kind == jvObject     → Node (lazy ObjectLiteralExpression for `in` / `instanceof`)
//	Kind == jvNumber     → Num (NaN is allowed)
//	Kind == jvBigInt     → Big
//	Kind == jvBool       → Bool
//	Kind == jvNull       → (no field)
//	Kind == jvUndef      → (no field)
//	Kind == jvFunction   → Str (optional global constructor name; truthy sentinel)
//	Kind == jvTruthy     → Str (optional string form e.g. "[object Math]" or RegExp pattern)
//	Kind == jvUnknown    → (cannot statically determine; rules should default-truthy)
type jsValue struct {
	Kind      jsKind
	Str       string
	Node      *ast.Node
	Num       float64
	Big       *big.Int
	Bool      bool
	Truncated bool
}

type jsKind int

const (
	jvUnknown jsKind = iota
	jvString
	jvExprString
	jvArray
	jvObject
	jvNumber
	jvBigInt
	jvBool
	jvNull
	jvUndef
	jvFunction
	jvTruthy
)

var (
	jsNull    = jsValue{Kind: jvNull}
	jsUndef   = jsValue{Kind: jvUndef}
	jsUnknown = jsValue{Kind: jvUnknown}
	jsFn      = jsValue{Kind: jvFunction}
	jsTruthy  = jsValue{Kind: jvTruthy}
)

// staticEval mirrors jsx-ast-utils' `getValue` (the engine behind getPropValue).
// Walks the expression tree and computes the static JS value, applying real
// JS semantics for `&&` / `||` / `??` / ternary / arithmetic so that callers
// can distinguish "altValue === ”" from "altValue is truthy" precisely.
//
// Parentheses and TS assertion wrappers are unwrapped on every recursion.
//
// Returns jsUnknown when the expression cannot be statically evaluated (rare
// in practice — see CallExpression / MemberExpression below for the
// jsx-ast-utils synthetic-string fallback that keeps unknown calls "truthy").
//
// Mirrors the relevant jsx-ast-utils Identifier reserved-word handling:
//
//	JS_RESERVED = { Array, Date, Infinity, Math, Number, Object, String, undefined }
//
// where `Infinity` evaluates to +Infinity, `undefined` to undefined, and the
// global constructor identifiers (Array / Date / Math / Number / Object /
// String) evaluate to their function values (truthy).
func staticEval(node *ast.Node) jsValue {
	return staticEvalDepth(node, 0, false)
}

// staticEvalConstant evaluates only genuinely constant expressions: runtime-
// dependent nodes (non-reserved identifiers, member accesses, calls, JSX,
// `this`, tagged templates, template substitutions, assignments, updates)
// return jsUnknown instead of jsx-ast-utils' synthesized placeholder strings.
func staticEvalConstant(node *ast.Node) jsValue {
	return staticEvalDepth(node, 0, true)
}

func staticEvalDepth(node *ast.Node, depth int, constantOnly bool) jsValue {
	if node == nil || depth > maxStaticEvalDepth {
		return jsUnknown
	}
	// Mirror jsx-ast-utils/src/values/expressions/index.js:76-104:
	// At top level (depth == 0), `extract(JSXExpressionContainer)` unwraps the
	// container and loops over `TSAsExpression` only — keeping top-level
	// `TSNonNullExpression` (`"x!"`) and `TSSatisfiesExpression` (`null`).
	// On recursive operands (depth > 0), `value.expression` is unwrapped for
	// any wrapper carrying a non-boolean `.expression` property — including
	// `TSSatisfiesExpression` (`(2 satisfies number) < 1`) and
	// `TSNonNullExpression` (`(2!) > 1`).
	if depth == 0 {
		node = ast.SkipOuterExpressions(node, skipTransparent)
	} else {
		node = ast.SkipOuterExpressions(node, skipTransparent|ast.OEKNonNullAssertions|ast.OEKSatisfies)
	}
	switch node.Kind {
	case ast.KindStringLiteral:
		// In constantOnly mode (used by no-autofocus), keep top-level JSX
		// attribute `"false"` / `"False"` coercion at depth == 0, while nested
		// JS string literals (`!!"false"`, `"false" !== false`,
		// `"FALSE" !== "false"`, `"FALSE" in { FALSE: 1 }`, `"false" && true`)
		// keep true JS string semantics instead of jsx-ast-utils' boolean
		// coercion.
		if constantOnly && depth > 0 {
			return jsValue{Kind: jvString, Str: node.AsStringLiteral().Text}
		}
		// jsx-ast-utils' Literal extractor normalizes case-insensitive
		// "true" / "false" strings to actual booleans. This is load-bearing —
		// `<img alt="false" />` upstream evaluates altValue to `false`
		// (boolean), making it falsy → altValue error. Without this
		// normalization the rule would incorrectly accept `alt="false"`.
		return jsxAstUtilsLiteralCoerce(node.AsStringLiteral().Text)
	case ast.KindNoSubstitutionTemplateLiteral:
		if constantOnly {
			// In constantOnly mode (used by no-autofocus), use the decoded JS
			// template value so comparisons like `` `\n` === "\n" `` evaluate
			// with true JS semantics rather than comparing raw `\n` escape
			// text against a newline.
			return jsValue{Kind: jvString, Str: node.AsNoSubstitutionTemplateLiteral().Text}
		}
		// `` `text` `` parses as a TemplateLiteral with no expressions in
		// ESTree, so jsx-ast-utils routes it through extractValueFromTemplateLiteral
		// — which reads `quasi.value.raw` (escape-preserving source text) and
		// does NOT apply the "true" / "false" → boolean coercion from Literal.
		// So `` `false` `` evaluates to "false" (truthy) and `` `\x31` ``
		// stays raw `\x31` (not cooked "1"). Do NOT pipe through
		// jsxAstUtilsLiteralCoerce here.
		return jsValue{Kind: jvString, Str: rawTemplateLiteralText(node)}
	case ast.KindTrueKeyword:
		return jsValue{Kind: jvBool, Bool: true}
	case ast.KindFalseKeyword:
		return jsValue{Kind: jvBool, Bool: false}
	case ast.KindNullKeyword:
		return jsNull
	case ast.KindNumericLiteral:
		return parseNumericLiteral(node)
	case ast.KindBigIntLiteral:
		text := utils.NormalizeBigIntLiteral(node.AsBigIntLiteral().Text)
		bi := new(big.Int)
		if _, ok := bi.SetString(text, 10); !ok {
			return jsUnknown
		}
		return jsValue{Kind: jvBigInt, Big: bi}
	case ast.KindIdentifier:
		name := node.AsIdentifier().Text
		switch name {
		case "undefined":
			return jsUndef
		case "Infinity":
			return jsValue{Kind: jvNumber, Num: math.Inf(1)}
		case "Math":
			// Upstream Identifier.js returns the global `Math` object
			// (`typeof Math === "object"`, `String(Math) === "[object Math]"`).
			return jsValue{Kind: jvTruthy, Str: "[object Math]"}
		case "Array", "Date", "Number", "Object", "String":
			// Upstream returns the actual global constructor functions.
			// Preserve the name in Str for instanceof checks and native
			// function stringification (`function Object() { [native code] }`).
			return jsValue{Kind: jvFunction, Str: name}
		}
		if constantOnly {
			return jsUnknown
		}
		// Other identifiers — upstream returns the bare name string. We mirror
		// that so consumers see a non-empty truthy string.
		return jsValue{Kind: jvString, Str: name}
	case ast.KindThisKeyword:
		if constantOnly {
			return jsUnknown
		}
		// Upstream's ThisExpression extractor returns the magic string "this"
		// — non-empty truthy.
		return jsValue{Kind: jvString, Str: "this"}
	case ast.KindNonNullExpression:
		// Only reachable at depth == 0 (recursive operands unwrap above).
		// Upstream jsx-ast-utils keeps a dedicated `TSNonNullExpression`
		// entry in TYPES that recurses into the inner expression and
		// APPENDS `!` to the stringified result (`{x!}` → `"x!"`,
		// `{"false"!}` → `"false!"`, `{0!}` → `"0!"`).
		if constantOnly {
			return jsUnknown
		}
		inner := node.AsNonNullExpression().Expression
		if inner == nil {
			// Defensive: malformed source. A bare `!` with no operand
			// shouldn't reach here; treat as the literal `!` string.
			return jsValue{Kind: jvString, Str: "!"}
		}
		var w exprStringWriter
		w.writeEval(inner, depth+1)
		w.writeByte('!')
		return jsValue{Kind: jvString, Str: w.sb.String(), Truncated: w.truncated}
	case ast.KindBinaryExpression:
		return staticEvalBinary(node.AsBinaryExpression(), depth+1, constantOnly)
	case ast.KindConditionalExpression:
		ce := node.AsConditionalExpression()
		test := staticEvalDepth(ce.Condition, depth+1, constantOnly)
		if constantOnly && test.Kind == jvUnknown {
			return jsUnknown
		}
		if jsTruthy_(test) {
			return staticEvalDepth(ce.WhenTrue, depth+1, constantOnly)
		}
		return staticEvalDepth(ce.WhenFalse, depth+1, constantOnly)
	case ast.KindPrefixUnaryExpression:
		return staticEvalUnary(node.AsPrefixUnaryExpression(), depth+1, constantOnly)
	case ast.KindTemplateExpression:
		if constantOnly {
			return jsUnknown
		}
		return staticEvalTemplate(node.AsTemplateExpression())
	case ast.KindArrowFunction, ast.KindFunctionExpression, ast.KindClassExpression,
		ast.KindMethodDeclaration, ast.KindGetAccessor, ast.KindSetAccessor:
		// Upstream FunctionExpression / ArrowFunctionExpression (and object
		// literal methods / getters / setters, which are ESTree Property nodes
		// whose value is a FunctionExpression): returns a function (truthy).
		// ClassExpression has no upstream extractor → null → falsy; kept as
		// truthy for safer behavior. Documented divergence.
		return jsFn
	case ast.KindCallExpression,
		ast.KindPropertyAccessExpression,
		ast.KindElementAccessExpression,
		ast.KindJsxElement,
		ast.KindJsxSelfClosingElement,
		ast.KindJsxFragment:
		if constantOnly {
			return jsUnknown
		}
		// Upstream jsx-ast-utils synthesizes a non-empty string for Call,
		// Member, JSXElement, and JSXFragment expressions. Store lazily as
		// jvExprString so non-comparing predicates (truthiness, typeof-string,
		// nullish checks) remain O(1) with zero allocations, and materialize
		// into a single bounded strings.Builder only when contents are needed.
		return jsValue{Kind: jvExprString, Node: node}
	case ast.KindNewExpression:
		if constantOnly {
			return jsUnknown
		}
		// Upstream NewExpression returns `new Object()` → empty object →
		// truthy but typeof "object". Keep as jvTruthy sentinel so it
		// classifies as truthy without tripping the typeof-string gate.
		return jsTruthy
	case ast.KindObjectLiteralExpression:
		// Upstream ObjectExpression.js returns the constructed plain object
		// (typeof "object", always truthy). Store lazily as jvObject so
		// non-inspecting predicates stay O(1) while `in` / `instanceof` can
		// inspect own keys cleanly.
		return jsValue{Kind: jvObject, Node: node}
	case ast.KindArrayLiteralExpression:
		// Upstream ArrayExpression.js returns the evaluated elements array
		// (typeof "object", always truthy). Store lazily as jvArray so
		// non-inspecting predicates stay O(1) with zero allocations, while
		// unary/binary/string/number/in/instanceof coercions apply exact
		// semantics (`+[5]` → 5, `+[]` → 0, `+[1, 2]` → NaN, `[] instanceof Array`).
		return jsValue{Kind: jvArray, Node: node}
	case ast.KindRegularExpressionLiteral:
		// Upstream's Literal extractor returns the RegExp object → typeof
		// "object". Truthy but not string. Preserve pattern text in Str so
		// stringification inside calls/arrays stays distinct.
		return jsValue{Kind: jvTruthy, Str: node.AsRegularExpressionLiteral().Text}
	case ast.KindTaggedTemplateExpression:
		if constantOnly {
			return jsUnknown
		}
		// Upstream's TaggedTemplateExpression extractor delegates to
		// TemplateLiteral on the inner quasi. Recurse into the inner
		// template to preserve the exact extracted text — including the
		// (rare) empty-tag-empty-template `` tag`` `` case which upstream
		// returns as "" and we must report.
		tt := node.AsTaggedTemplateExpression()
		if tt == nil || tt.Template == nil {
			return jsValue{Kind: jvString, Str: ""}
		}
		return staticEvalDepth(tt.Template, depth+1, false)
	case ast.KindPostfixUnaryExpression:
		if constantOnly {
			return jsUnknown
		}
		// `x++` / `x--` — UpdateExpression. Upstream computes `val++` /
		// `val--` after coercing the operand to a number; for non-numeric
		// operands (the common case `x++` where x is an identifier) the
		// result is NaN → falsy. We mirror that conservatively.
		return staticEvalUpdate(node.AsPostfixUnaryExpression().Operator,
			node.AsPostfixUnaryExpression().Operand, depth+1, false)
	case ast.KindAwaitExpression, ast.KindYieldExpression:
		if constantOnly {
			return jsUnknown
		}
		// Upstream has no extractor for these → console.error + return
		// null → falsy. Mirror the falsy classification.
		return jsNull
	case ast.KindTypeOfExpression, ast.KindVoidExpression, ast.KindSpreadElement:
		// Upstream UnaryExpression (typeof / void) and SpreadElement.js both
		// return `undefined` — importantly distinct from `null` so
		// LITERAL_TYPES.ArrayExpression's `.filter(val => val !== null)`
		// retains spread placeholders (`[...arr, 5]` → `",5"` → NaN).
		if constantOnly && node.Kind != ast.KindVoidExpression {
			return jsUnknown
		}
		return jsUndef
	case ast.KindDeleteExpression:
		if constantOnly {
			return jsUnknown
		}
		// Upstream UnaryExpression: delete → true → truthy.
		return jsValue{Kind: jvBool, Bool: true}
	}
	if constantOnly {
		return jsUnknown
	}
	// Default for anything we don't model: align with upstream's "unknown
	// type" path, which logs a console.error and returns null. A null falsy
	// fallback is safer than truthy because alt-text's `(altValue && …) ||
	// altValue === ''` check needs a definitive falsy on unrecognized kinds
	// to match upstream rejections.
	return jsNull
}

// parseNumericLiteral parses a tsgo NumericLiteral into a jvNumber via
// NormalizeNumericLiteral + ecmascript.StringToNumber, handling overflow to
// +Infinity and underflow to 0 cleanly.
func parseNumericLiteral(node *ast.Node) jsValue {
	text := utils.NormalizeNumericLiteral(node.AsNumericLiteral().Text)
	f, ok := ecmascript.StringToNumber(text)
	if !ok {
		f = math.NaN()
	}
	return jsValue{Kind: jvNumber, Num: f}
}

// exprStringWriter materializes lazy jvExprString expressions into a single
// strings.Builder while enforcing recursion depth, visited-node, and byte
// caps to prevent quadratic copying or pathological AST blowups.
type exprStringWriter struct {
	sb           strings.Builder
	nodes        int
	truncated    bool
	constantOnly bool
}

func (w *exprStringWriter) checkLimit(depth int) bool {
	if w.truncated {
		return true
	}
	if depth > maxStaticEvalDepth || w.nodes >= maxExprStringNodes || w.sb.Len() >= maxExprStringBytes {
		w.truncated = true
		return true
	}
	return false
}

func (w *exprStringWriter) writeString(s string) {
	if len(s) == 0 || w.truncated {
		return
	}
	rem := maxExprStringBytes - w.sb.Len()
	if rem <= 0 {
		w.truncated = true
		return
	}
	if len(s) > rem {
		for rem > 0 && !utf8.RuneStart(s[rem]) {
			rem--
		}
		w.sb.WriteString(s[:rem])
		w.truncated = true
		return
	}
	w.sb.WriteString(s)
}

func (w *exprStringWriter) writeByte(b byte) {
	if w.truncated {
		return
	}
	if w.sb.Len() >= maxExprStringBytes {
		w.truncated = true
		return
	}
	w.sb.WriteByte(b)
}

func materializeExprStringDepth(node *ast.Node, depth int, constantOnly bool) (string, bool) {
	w := exprStringWriter{constantOnly: constantOnly}
	w.writeExprNode(node, depth)
	return w.sb.String(), w.truncated
}

func materializeArrayString(node *ast.Node, filterNull bool) (string, bool) {
	return materializeArrayStringDepth(node, filterNull, 0, false)
}

func materializeArrayStringDepth(node *ast.Node, filterNull bool, depth int, constantOnly bool) (string, bool) {
	w := exprStringWriter{constantOnly: constantOnly}
	w.writeArray(node, filterNull, depth)
	return w.sb.String(), w.truncated
}

func (w *exprStringWriter) writeEval(node *ast.Node, depth int) {
	if node == nil || w.checkLimit(depth) {
		return
	}
	w.nodes++
	w.writeValue(staticEvalDepth(node, depth, w.constantOnly), depth)
}

func (w *exprStringWriter) writeValue(v jsValue, depth int) {
	if w.truncated {
		return
	}
	if w.constantOnly && (v.Kind == jvUnknown || v.Kind == jvObject) {
		w.truncated = true
		return
	}
	switch v.Kind {
	case jvExprString:
		w.writeExprNode(v.Node, depth)
		return
	case jvArray:
		w.writeArray(v.Node, v.Bool, depth)
		return
	}
	w.writeString(jsScalarToString(v))
	if v.Truncated {
		w.truncated = true
	}
}

// writeArrayJoinValue writes a single value using JS Array.prototype.join
// element coercion: null and undefined (and unknown) become "", everything
// else stringifies normally (with nested arrays joining via ",").
func (w *exprStringWriter) writeArrayJoinValue(v jsValue, depth int) {
	if w.truncated {
		return
	}
	if v.Kind == jvUnknown {
		if w.constantOnly {
			w.truncated = true
		}
		return
	}
	if v.Kind == jvNull || v.Kind == jvUndef {
		return
	}
	w.writeValue(v, depth)
}

// writeArray mirrors jsx-ast-utils' ArrayExpression extractor combined with
// JS `Array.prototype.join(',')`.
//
// When filterNull is true (matching LITERAL_TYPES.ArrayExpression), top-level
// elements whose TYPES evaluation is genuine `null` are dropped (`val !== null`),
// while `undefined`, sparse array holes (`[, 5]`), and unevaluated expressions
// (`jvUnknown`) are retained and stringified to `""`. Nested arrays always
// recurse with filterNull = false because upstream LITERAL_TYPES.ArrayExpression
// delegates element extraction to TYPES, applying `.filter(val => val !== null)`
// only to the outermost array.
func (w *exprStringWriter) writeArray(node *ast.Node, filterNull bool, depth int) {
	if node == nil || w.checkLimit(depth) {
		return
	}
	arr := node.AsArrayLiteralExpression()
	if arr == nil || arr.Elements == nil || len(arr.Elements.Nodes) == 0 {
		return
	}
	w.nodes++
	wrote := false
	for _, el := range arr.Elements.Nodes {
		if w.truncated {
			return
		}
		if el == nil || el.Kind == ast.KindOmittedExpression {
			if w.checkLimit(depth + 1) {
				return
			}
			w.nodes++
			// Sparse array hole (`[, 5]`) maps to `undefined` in jsx-ast-utils'
			// ArrayExpression.js — retained by `val !== null`, stringified to ""
			// by Array.prototype.join.
			if wrote {
				w.writeByte(',')
			}
			wrote = true
			continue
		}
		if filterNull && ast.SkipParentheses(el).Kind == ast.KindNullKeyword {
			// Skip bare `null` elements without charging the node budget so
			// long null-padded arrays (`["button", null×256, "invalid"]`) still
			// reach trailing elements in O(n) time.
			continue
		}
		if w.checkLimit(depth + 1) {
			return
		}
		ev := staticEvalDepth(el, depth+1, w.constantOnly)
		if ev.Kind == jvNull && filterNull {
			continue
		}
		w.nodes++
		if wrote {
			w.writeByte(',')
		}
		wrote = true
		w.writeArrayJoinValue(ev, depth+1)
	}
}

func (w *exprStringWriter) writeExprNode(node *ast.Node, depth int) {
	if node == nil || w.checkLimit(depth) {
		return
	}
	w.nodes++
	switch node.Kind {
	case ast.KindPropertyAccessExpression:
		w.writePropertyAccess(node.AsPropertyAccessExpression(), depth+1)
	case ast.KindElementAccessExpression:
		w.writeElementAccess(node.AsElementAccessExpression(), depth+1)
	case ast.KindCallExpression:
		w.writeCall(node.AsCallExpression(), depth+1)
	case ast.KindJsxElement, ast.KindJsxSelfClosingElement, ast.KindJsxFragment:
		w.writeJsx(node, depth+1)
	default:
		w.writeValue(staticEvalDepth(node, depth+1, w.constantOnly), depth+1)
	}
}

// writePropertyAccess synthesizes `${obj}.${prop}` (or `${obj}?.${prop}`
// for optional chaining), mirroring jsx-ast-utils' MemberExpression.js /
// OptionalMemberExpression.js.
func (w *exprStringWriter) writePropertyAccess(pa *ast.PropertyAccessExpression, depth int) {
	if pa == nil {
		w.writeByte('.')
		return
	}
	w.writeEval(pa.Expression, depth)
	if pa.QuestionDotToken != nil {
		w.writeString("?.")
	} else {
		w.writeByte('.')
	}
	if name := pa.Name(); name != nil {
		switch name.Kind {
		case ast.KindIdentifier:
			w.writeString(name.AsIdentifier().Text)
		case ast.KindPrivateIdentifier:
			w.writeString(name.AsPrivateIdentifier().Text)
		default:
			w.writeEval(name, depth)
		}
	}
}

// writeElementAccess synthesizes `${obj}.${key}` (or `${obj}?.${key}`),
// mirroring jsx-ast-utils' MemberExpression.js / OptionalMemberExpression.js
// which join computed and non-computed member accesses identically.
func (w *exprStringWriter) writeElementAccess(ea *ast.ElementAccessExpression, depth int) {
	if ea == nil {
		w.writeByte('.')
		return
	}
	w.writeEval(ea.Expression, depth)
	if ea.QuestionDotToken != nil {
		w.writeString("?.")
	} else {
		w.writeByte('.')
	}
	w.writeEval(ea.ArgumentExpression, depth)
}

// writeCall synthesizes `${callee}${optional ? "?." : ""}(${args})`,
// mirroring jsx-ast-utils' CallExpression.js / OptionalCallExpression.js
// (`arguments.map(getValue).join(', ')`, where SpreadElement/null/undefined
// contribute empty fields per Array.prototype.join).
func (w *exprStringWriter) writeCall(call *ast.CallExpression, depth int) {
	if call == nil {
		w.writeString("()")
		return
	}
	w.writeEval(call.Expression, depth)
	if call.QuestionDotToken != nil {
		w.writeString("?.")
	}
	w.writeByte('(')
	if call.Arguments != nil {
		for i, arg := range call.Arguments.Nodes {
			if w.truncated {
				return
			}
			if i > 0 {
				w.writeString(", ")
			}
			if arg == nil {
				continue
			}
			if w.checkLimit(depth) {
				return
			}
			w.nodes++
			w.writeArrayJoinValue(staticEvalDepth(arg, depth, w.constantOnly), depth)
		}
	}
	w.writeByte(')')
}

// writeJsx synthesizes a deterministic non-empty string representation
// for JSXElement, JSXSelfClosingElement, and JSXFragment nodes, mirroring
// jsx-ast-utils' JSXElement.js / JSXFragment.js (tag and children only —
// attributes are omitted).
func (w *exprStringWriter) writeJsx(node *ast.Node, depth int) {
	if node == nil {
		w.writeString("< />")
		return
	}
	switch node.Kind {
	case ast.KindJsxSelfClosingElement:
		tag := reactutil.GetJsxElementTypeString(node)
		w.writeByte('<')
		w.writeString(tag)
		w.writeString(" />")
	case ast.KindJsxElement:
		jsx := node.AsJsxElement()
		var tag string
		if jsx.OpeningElement != nil {
			tag = reactutil.GetJsxElementTypeString(jsx.OpeningElement)
		}
		w.writeByte('<')
		w.writeString(tag)
		w.writeByte('>')
		if jsx.Children != nil {
			w.writeJsxChildren(jsx.Children.Nodes, depth)
		}
		w.writeString("</")
		w.writeString(tag)
		w.writeByte('>')
	case ast.KindJsxFragment:
		frag := node.AsJsxFragment()
		w.writeString("<>")
		if frag.Children != nil {
			w.writeJsxChildren(frag.Children.Nodes, depth)
		}
		w.writeString("</>")
	default:
		w.writeString("< />")
	}
}

func (w *exprStringWriter) writeJsxChildren(children []*ast.Node, depth int) {
	if w.checkLimit(depth) {
		return
	}
	for _, child := range children {
		if w.truncated {
			return
		}
		if child == nil {
			continue
		}
		switch child.Kind {
		case ast.KindJsxText, ast.KindJsxTextAllWhiteSpaces:
			w.writeString(child.AsJsxText().Text)
		case ast.KindJsxExpression:
			jsxExpr := child.AsJsxExpression()
			// Mirror `[].concat(value.children).map(getValue).join('')`:
			// JSXSpreadChild and JSXEmptyExpression evaluate to null → "".
			if jsxExpr.DotDotDotToken != nil || jsxExpr.Expression == nil {
				continue
			}
			if w.checkLimit(depth + 1) {
				return
			}
			w.nodes++
			w.writeArrayJoinValue(staticEvalDepth(jsxExpr.Expression, depth+1, w.constantOnly), depth+1)
		case ast.KindJsxElement, ast.KindJsxSelfClosingElement, ast.KindJsxFragment:
			w.writeExprNode(child, depth+1)
		default:
			if w.checkLimit(depth + 1) {
				return
			}
			w.nodes++
			w.writeArrayJoinValue(staticEvalDepth(child, depth+1, w.constantOnly), depth+1)
		}
	}
}

// staticEvalUpdate handles `x++` / `++x` / `x--` / `--x` for both Postfix
// and Prefix unary nodes. Mirrors jsx-ast-utils UpdateExpression.js: coerces
// operand to a number (NaN if non-numeric), then increments / decrements.
// Returns the result; for the prefix case the new value, for postfix the
// pre-update value (NaN in both branches when operand is non-numeric).
func staticEvalUpdate(op ast.Kind, operand *ast.Node, depth int, constantOnly bool) jsValue {
	if constantOnly {
		return jsUnknown
	}
	v := staticEvalDepth(operand, depth, false)
	if v.Kind != jvNumber {
		// JS coerces operand to number for ++/--; non-numeric coerces to
		// NaN, and the result is NaN (falsy).
		return jsValue{Kind: jvNumber, Num: math.NaN()}
	}
	switch op {
	case ast.KindPlusPlusToken:
		return jsValue{Kind: jvNumber, Num: v.Num + 1}
	case ast.KindMinusMinusToken:
		return jsValue{Kind: jvNumber, Num: v.Num - 1}
	}
	return jsUndef
}

// staticEvalBinary mirrors jsx-ast-utils' BinaryExpression.js /
// LogicalExpression.js / AssignmentExpression.js / SequenceExpression.js.
// Applies JS numeric / BigInt / string / UTF-16 comparison semantics and never
// falls back to jsNull (upstream BinaryExpression.js returns primitive values
// or undefined, so LITERAL_TYPES.ArrayExpression's `val !== null` filter never
// drops binary expression elements).
func staticEvalBinary(bin *ast.BinaryExpression, depth int, constantOnly bool) jsValue {
	if bin.OperatorToken == nil {
		return jsUnknown
	}
	op := bin.OperatorToken.Kind
	left := staticEvalDepth(bin.Left, depth, constantOnly)
	switch op {
	case ast.KindBarBarToken:
		// `a || b` → a if a truthy, else b
		if constantOnly && left.Kind == jvUnknown {
			return jsUnknown
		}
		if jsTruthy_(left) {
			return left
		}
		return staticEvalDepth(bin.Right, depth, constantOnly)
	case ast.KindAmpersandAmpersandToken:
		// `a && b` → a if a falsy, else b
		if constantOnly && left.Kind == jvUnknown {
			return jsUnknown
		}
		if !jsTruthy_(left) {
			return left
		}
		return staticEvalDepth(bin.Right, depth, constantOnly)
	case ast.KindQuestionQuestionToken:
		// `a ?? b` → a if a is neither null nor undefined, else b
		if constantOnly && left.Kind == jvUnknown {
			return jsUnknown
		}
		if left.Kind == jvNull || left.Kind == jvUndef {
			return staticEvalDepth(bin.Right, depth, constantOnly)
		}
		return left
	case ast.KindCommaToken:
		if constantOnly {
			return jsUnknown
		}
		// In ESTree this becomes SequenceExpression, whose extractor
		// returns an array of all values (truthy regardless of contents).
		// Mirror that — `(a, b, false)` is upstream-truthy, not the
		// rightmost-operand falsy.
		return jsTruthy
	}
	right := staticEvalDepth(bin.Right, depth, constantOnly)
	switch op {
	case ast.KindPlusToken:
		if left.Kind == jvUnknown || right.Kind == jvUnknown {
			return jsUnknown
		}
		// JS `+` applies ToPrimitive first; if either side is a string (or
		// object/array/function whose default ToPrimitive yields a string),
		// concatenate as string while propagating truncation state.
		if isJsStringLike(left) || isJsStringLike(right) {
			w := exprStringWriter{constantOnly: constantOnly}
			w.writeValue(left, depth)
			w.writeValue(right, depth)
			if constantOnly && w.truncated {
				return jsUnknown
			}
			return jsValue{Kind: jvString, Str: w.sb.String(), Truncated: w.truncated}
		}
		if left.Kind == jvBigInt || right.Kind == jvBigInt {
			return staticEvalBigIntBinary(op, left, right)
		}
		l, r, ok := evalBinaryNumbers(left, right, depth, constantOnly)
		if !ok {
			return jsUnknown
		}
		return jsValue{Kind: jvNumber, Num: l + r}
	case ast.KindMinusToken,
		ast.KindAsteriskToken,
		ast.KindSlashToken,
		ast.KindPercentToken:
		if left.Kind == jvUnknown || right.Kind == jvUnknown {
			return jsUnknown
		}
		if left.Kind == jvBigInt || right.Kind == jvBigInt {
			return staticEvalBigIntBinary(op, left, right)
		}
		l, r, ok := evalBinaryNumbers(left, right, depth, constantOnly)
		if !ok {
			return jsUnknown
		}
		switch op {
		case ast.KindMinusToken:
			return jsValue{Kind: jvNumber, Num: l - r}
		case ast.KindAsteriskToken:
			return jsValue{Kind: jvNumber, Num: l * r}
		case ast.KindSlashToken:
			return jsValue{Kind: jvNumber, Num: l / r}
		case ast.KindPercentToken:
			return jsValue{Kind: jvNumber, Num: math.Mod(l, r)}
		}
	case ast.KindLessThanToken,
		ast.KindLessThanEqualsToken,
		ast.KindGreaterThanToken,
		ast.KindGreaterThanEqualsToken:
		return evalRelational(op, left, right, depth, constantOnly)
	case ast.KindEqualsEqualsToken:
		eq, known := jsLooseEqualsDepth(left, right, depth, constantOnly)
		if constantOnly && !known {
			return jsUnknown
		}
		return jsValue{Kind: jvBool, Bool: eq}
	case ast.KindEqualsEqualsEqualsToken:
		eq, known := jsStrictEqualsDepth(left, right, depth, constantOnly)
		if constantOnly && !known {
			return jsUnknown
		}
		return jsValue{Kind: jvBool, Bool: eq}
	case ast.KindExclamationEqualsToken:
		eq, known := jsLooseEqualsDepth(left, right, depth, constantOnly)
		if constantOnly && !known {
			return jsUnknown
		}
		return jsValue{Kind: jvBool, Bool: !eq}
	case ast.KindExclamationEqualsEqualsToken:
		eq, known := jsStrictEqualsDepth(left, right, depth, constantOnly)
		if constantOnly && !known {
			return jsUnknown
		}
		return jsValue{Kind: jvBool, Bool: !eq}
	case ast.KindBarToken,
		ast.KindAmpersandToken,
		ast.KindCaretToken,
		ast.KindLessThanLessThanToken,
		ast.KindGreaterThanGreaterThanToken,
		ast.KindGreaterThanGreaterThanGreaterThanToken:
		if left.Kind == jvUnknown || right.Kind == jvUnknown {
			return jsUnknown
		}
		if left.Kind == jvBigInt || right.Kind == jvBigInt {
			return staticEvalBigIntBinary(op, left, right)
		}
		l, r, ok := evalBinaryNumbers(left, right, depth, constantOnly)
		if !ok {
			return jsUnknown
		}
		switch op {
		case ast.KindBarToken:
			return jsValue{Kind: jvNumber, Num: float64(jsToInt32(l) | jsToInt32(r))}
		case ast.KindAmpersandToken:
			return jsValue{Kind: jvNumber, Num: float64(jsToInt32(l) & jsToInt32(r))}
		case ast.KindCaretToken:
			return jsValue{Kind: jvNumber, Num: float64(jsToInt32(l) ^ jsToInt32(r))}
		case ast.KindLessThanLessThanToken:
			return jsValue{Kind: jvNumber, Num: float64(jsToInt32(l) << (uint32(jsToInt32(r)) & 0x1F))}
		case ast.KindGreaterThanGreaterThanToken:
			return jsValue{Kind: jvNumber, Num: float64(jsToInt32(l) >> (uint32(jsToInt32(r)) & 0x1F))}
		case ast.KindGreaterThanGreaterThanGreaterThanToken:
			return jsValue{Kind: jvNumber, Num: float64(uint32(jsToInt32(l)) >> (uint32(jsToInt32(r)) & 0x1F))}
		}
	}
	// Assignment expressions (`=`, `+=`, `||=`, etc.). Upstream's
	// AssignmentExpression extractor returns `${left} ${op} ${right}` — a
	// non-empty string, so rules like iframe-has-title (`typeof === 'string'`)
	// see a valid string value.
	if opText, ok := assignmentOperatorText(op); ok {
		if constantOnly {
			return jsUnknown
		}
		var w exprStringWriter
		w.writeValue(left, depth)
		w.writeByte(' ')
		w.writeString(opText)
		w.writeByte(' ')
		w.writeValue(right, depth)
		return jsValue{Kind: jvString, Str: w.sb.String(), Truncated: w.truncated}
	}
	switch op {
	case ast.KindInKeyword:
		return evalInOperator(left, right, depth, constantOnly)
	case ast.KindInstanceOfKeyword:
		return evalInstanceofOperator(left, right, constantOnly)
	}
	if constantOnly {
		// Any binary operator not modeled above (such as `**`) cannot be
		// proven constant in constantOnly mode; returning jsUnknown prevents
		// `no-autofocus` from treating `2 ** 3 > 1` or `n ** 2 > 0` as
		// `undefined > 1` → false.
		return jsUnknown
	}
	// Upstream BinaryExpression.js default branch (including `**`, which has no
	// case in jsx-ast-utils@3.3.5) returns undefined (never null).
	return jsUndef
}

// evalBinaryNumbers converts both binary operands via JS ToNumber, returning
// ok=false when constantOnly mode encounters an indeterminate conversion.
func evalBinaryNumbers(left, right jsValue, depth int, constantOnly bool) (float64, float64, bool) {
	l, lok, leftUnknown := evalToNumberDepth(left, depth, constantOnly)
	if leftUnknown {
		return 0, 0, false
	}
	if !lok {
		l = math.NaN()
	}
	r, rok, rightUnknown := evalToNumberDepth(right, depth, constantOnly)
	if rightUnknown {
		return 0, 0, false
	}
	if !rok {
		r = math.NaN()
	}
	return l, r, true
}

// staticEvalBigIntBinary computes exact BigInt arithmetic, bitwise, and shift
// operations matching ECMA-262 semantics, returning jsUnknown on mixed
// BigInt/Number TypeErrors, division/mod by zero, unsigned right shift `>>>`,
// or results exceeding maxStaticBigIntBits.
func staticEvalBigIntBinary(op ast.Kind, left, right jsValue) jsValue {
	if left.Kind != jvBigInt || right.Kind != jvBigInt || left.Big == nil || right.Big == nil {
		return jsUnknown
	}
	l, r := left.Big, right.Big
	var res *big.Int
	switch op {
	case ast.KindPlusToken:
		res = new(big.Int).Add(l, r)
	case ast.KindMinusToken:
		res = new(big.Int).Sub(l, r)
	case ast.KindAsteriskToken:
		if l.Sign() == 0 || r.Sign() == 0 {
			return jsValue{Kind: jvBigInt, Big: big.NewInt(0)}
		}
		if l.BitLen()+r.BitLen() > maxStaticBigIntBits {
			return jsUnknown
		}
		res = new(big.Int).Mul(l, r)
	case ast.KindSlashToken:
		if r.Sign() == 0 {
			return jsUnknown
		}
		res = new(big.Int).Quo(l, r)
	case ast.KindPercentToken:
		if r.Sign() == 0 {
			return jsUnknown
		}
		res = new(big.Int).Rem(l, r)
	case ast.KindBarToken:
		res = new(big.Int).Or(l, r)
	case ast.KindAmpersandToken:
		res = new(big.Int).And(l, r)
	case ast.KindCaretToken:
		res = new(big.Int).Xor(l, r)
	case ast.KindLessThanLessThanToken:
		return evalBigIntShift(l, r)
	case ast.KindGreaterThanGreaterThanToken:
		return evalBigIntShift(l, new(big.Int).Neg(r))
	default:
		// `>>>` throws TypeError on BigInt in JS.
		return jsUnknown
	}
	if res.BitLen() > maxStaticBigIntBits {
		return jsUnknown
	}
	return jsValue{Kind: jvBigInt, Big: res}
}

// evalBigIntShift implements ECMA-262 BigInt::leftShift(l, shift), handling
// negative shifts as arithmetic right shift (`Rsh`) and capping left shifts at
// maxStaticBigIntBits.
func evalBigIntShift(l, shift *big.Int) jsValue {
	switch shift.Sign() {
	case 0:
		return jsValue{Kind: jvBigInt, Big: new(big.Int).Set(l)}
	case 1:
		if l.Sign() == 0 {
			return jsValue{Kind: jvBigInt, Big: big.NewInt(0)}
		}
		if !shift.IsInt64() {
			return jsUnknown
		}
		n := shift.Int64()
		if n > maxStaticBigIntBits || l.BitLen()+int(n) > maxStaticBigIntBits {
			return jsUnknown
		}
		return jsValue{Kind: jvBigInt, Big: new(big.Int).Lsh(l, uint(n))}
	default:
		// Negative left shift == arithmetic right shift by |shift|.
		mag := new(big.Int).Neg(shift)
		if !mag.IsInt64() || mag.Int64() > int64(l.BitLen()) {
			if l.Sign() < 0 {
				return jsValue{Kind: jvBigInt, Big: big.NewInt(-1)}
			}
			return jsValue{Kind: jvBigInt, Big: big.NewInt(0)}
		}
		return jsValue{Kind: jvBigInt, Big: new(big.Int).Rsh(l, uint(mag.Int64()))}
	}
}

// objectPrototypeKeys is the fixed ECMA-262 Object.prototype property set
// inherited by plain object literals (when `__proto__` is not overridden).
var objectPrototypeKeys = map[string]struct{}{
	"constructor":          {},
	"hasOwnProperty":       {},
	"isPrototypeOf":        {},
	"propertyIsEnumerable": {},
	"toLocaleString":       {},
	"toString":             {},
	"valueOf":              {},
	"__proto__":            {},
	"__defineGetter__":     {},
	"__defineSetter__":     {},
	"__lookupGetter__":     {},
	"__lookupSetter__":     {},
}

// arrayPrototypeKeys is the fixed ECMA-262 Array.prototype property set
// inherited by array literals (together with objectPrototypeKeys).
var arrayPrototypeKeys = map[string]struct{}{
	"at":             {},
	"concat":         {},
	"constructor":    {},
	"copyWithin":     {},
	"entries":        {},
	"every":          {},
	"fill":           {},
	"filter":         {},
	"find":           {},
	"findIndex":      {},
	"findLast":       {},
	"findLastIndex":  {},
	"flat":           {},
	"flatMap":        {},
	"forEach":        {},
	"includes":       {},
	"indexOf":        {},
	"join":           {},
	"keys":           {},
	"lastIndexOf":    {},
	"length":         {},
	"map":            {},
	"pop":            {},
	"push":           {},
	"reduce":         {},
	"reduceRight":    {},
	"reverse":        {},
	"shift":          {},
	"slice":          {},
	"some":           {},
	"sort":           {},
	"splice":         {},
	"toLocaleString": {},
	"toReversed":     {},
	"toSorted":       {},
	"toSpliced":      {},
	"toString":       {},
	"unshift":        {},
	"values":         {},
	"with":           {},
}

// functionPrototypeKeys is the fixed ECMA-262 Function.prototype property set
// inherited by built-in constructors (together with objectPrototypeKeys).
var functionPrototypeKeys = map[string]struct{}{
	"apply":       {},
	"arguments":   {},
	"bind":        {},
	"call":        {},
	"caller":      {},
	"constructor": {},
	"length":      {},
	"name":        {},
	"toString":    {},
}

// builtinConstructorKeys lists the fixed ECMA-262 own static property sets for
// the reserved global constructors modeled by staticEvalDepth.
var builtinConstructorKeys = map[string]map[string]struct{}{
	"Array": {
		"from":      {},
		"fromAsync": {},
		"isArray":   {},
		"length":    {},
		"name":      {},
		"of":        {},
		"prototype": {},
	},
	"Date": {
		"UTC":       {},
		"length":    {},
		"name":      {},
		"now":       {},
		"parse":     {},
		"prototype": {},
	},
	"Number": {
		"EPSILON":           {},
		"MAX_SAFE_INTEGER":  {},
		"MAX_VALUE":         {},
		"MIN_SAFE_INTEGER":  {},
		"MIN_VALUE":         {},
		"NEGATIVE_INFINITY": {},
		"NaN":               {},
		"POSITIVE_INFINITY": {},
		"isFinite":          {},
		"isInteger":         {},
		"isNaN":             {},
		"isSafeInteger":     {},
		"length":            {},
		"name":              {},
		"parseFloat":        {},
		"parseInt":          {},
		"prototype":         {},
	},
	"Object": {
		"assign":                    {},
		"create":                    {},
		"defineProperties":          {},
		"defineProperty":            {},
		"entries":                   {},
		"freeze":                    {},
		"fromEntries":               {},
		"getOwnPropertyDescriptor":  {},
		"getOwnPropertyDescriptors": {},
		"getOwnPropertyNames":       {},
		"getOwnPropertySymbols":     {},
		"getPrototypeOf":            {},
		"groupBy":                   {},
		"hasOwn":                    {},
		"is":                        {},
		"isExtensible":              {},
		"isFrozen":                  {},
		"isSealed":                  {},
		"keys":                      {},
		"length":                    {},
		"name":                      {},
		"preventExtensions":         {},
		"prototype":                 {},
		"seal":                      {},
		"setPrototypeOf":            {},
		"values":                    {},
	},
	"String": {
		"fromCharCode":  {},
		"fromCodePoint": {},
		"length":        {},
		"name":          {},
		"prototype":     {},
		"raw":           {},
	},
}

// mathNonBuiltinKeys holds the ECMA-262 own Math properties not covered by
// ecmascript.LookupMathBuiltin (the numeric constants plus non-deterministic
// Math.random). Deterministic methods (including ES2025 `f16round`) come from
// ecmascript.LookupMathBuiltin, and inherited keys come from objectPrototypeKeys.
var mathNonBuiltinKeys = map[string]struct{}{
	"E":       {},
	"LN10":    {},
	"LN2":     {},
	"LOG10E":  {},
	"LOG2E":   {},
	"PI":      {},
	"SQRT1_2": {},
	"SQRT2":   {},
	"random":  {},
}

// evalInOperator evaluates JS `left in right` for known static literals and
// reserved built-ins (ObjectLiteralExpression own/prototype keys,
// ArrayLiteralExpression own indices + Array.prototype/Object.prototype keys,
// built-in constructors Array/Date/Number/Object/String, Math, and in
// non-constantOnly mode NewExpression as `new Object()`), returning false for
// primitive RHS (matching upstream's try/catch TypeError → false) and
// jsUnknown when indeterminate.
func evalInOperator(left, right jsValue, depth int, constantOnly bool) jsValue {
	if left.Kind == jvUnknown || right.Kind == jvUnknown {
		return jsUnknown
	}
	if !isJsObject(right) {
		// Primitive RHS throws TypeError in JS; upstream BinaryExpression.js
		// catches and returns false.
		return jsValue{Kind: jvBool, Bool: false}
	}
	key, trunc := jsToStringCheckedDepth(left, depth+1, constantOnly)
	if trunc {
		return jsUnknown
	}
	switch right.Kind {
	case jvArray:
		return evalInArray(key, right.Node)
	case jvObject:
		return evalInObject(key, right.Node, depth+1, constantOnly)
	case jvFunction:
		if own, ok := builtinConstructorKeys[right.Str]; ok {
			_, isOwn := own[key]
			_, isFnProto := functionPrototypeKeys[key]
			_, isObjProto := objectPrototypeKeys[key]
			return jsValue{Kind: jvBool, Bool: isOwn || isFnProto || isObjProto}
		}
	case jvTruthy:
		if right.Str == "[object Math]" {
			_, isMethod := ecmascript.LookupMathBuiltin(key)
			_, isNonBuiltin := mathNonBuiltinKeys[key]
			_, isObjProto := objectPrototypeKeys[key]
			return jsValue{Kind: jvBool, Bool: isMethod || isNonBuiltin || isObjProto}
		}
		if !constantOnly && right.Str == "" {
			// Upstream NewExpression.js returns `new Object()` (empty plain object).
			_, isProto := objectPrototypeKeys[key]
			return jsValue{Kind: jvBool, Bool: isProto}
		}
	}
	return jsUnknown
}

func evalInArray(key string, node *ast.Node) jsValue {
	if key == "length" {
		return jsValue{Kind: jvBool, Bool: true}
	}
	idx, isIdx := parseCanonicalArrayIndex(key)
	if !isIdx {
		// Array literals always inherit Array.prototype → Object.prototype.
		if _, ok := arrayPrototypeKeys[key]; ok {
			return jsValue{Kind: jvBool, Bool: true}
		}
		if _, ok := objectPrototypeKeys[key]; ok {
			return jsValue{Kind: jvBool, Bool: true}
		}
		return jsValue{Kind: jvBool, Bool: false}
	}
	if node == nil {
		return jsUnknown
	}
	arr := node.AsArrayLiteralExpression()
	if arr == nil || arr.Elements == nil {
		return jsValue{Kind: jvBool, Bool: false}
	}
	for i, el := range arr.Elements.Nodes {
		if el != nil && ast.SkipParentheses(el).Kind == ast.KindSpreadElement {
			// Indices before the first spread are statically positioned; at or
			// after a spread, length and presence are indeterminate.
			if idx < i {
				break
			}
			return jsUnknown
		}
		if i == idx {
			return jsValue{Kind: jvBool, Bool: el != nil && el.Kind != ast.KindOmittedExpression}
		}
	}
	return jsValue{Kind: jvBool, Bool: false}
}

// parseCanonicalArrayIndex parses a JS canonical non-negative integer index
// string ("0", "1", "42", etc. — rejecting leading zeros like "01", signs, or
// overflow).
func parseCanonicalArrayIndex(s string) (int, bool) {
	if len(s) == 0 || (len(s) > 1 && s[0] == '0') {
		return 0, false
	}
	n := 0
	for i := range len(s) {
		c := s[i]
		if c < '0' || c > '9' {
			return 0, false
		}
		if n > (math.MaxInt-9)/10 {
			return 0, false
		}
		n = n*10 + int(c-'0')
	}
	return n, true
}

func evalInObject(key string, node *ast.Node, depth int, constantOnly bool) jsValue {
	found, hasDynamic := objectLiteralHasKey(node, key, depth, constantOnly)
	if found {
		return jsValue{Kind: jvBool, Bool: true}
	}
	if hasDynamic {
		return jsUnknown
	}
	if _, isProto := objectPrototypeKeys[key]; isProto {
		return jsValue{Kind: jvBool, Bool: true}
	}
	return jsValue{Kind: jvBool, Bool: false}
}

func objectLiteralHasKey(node *ast.Node, target string, depth int, constantOnly bool) (found bool, hasDynamic bool) {
	if node == nil || depth > maxStaticEvalDepth {
		return false, true
	}
	obj := node.AsObjectLiteralExpression()
	if obj == nil || obj.Properties == nil {
		return false, false
	}
	for _, prop := range obj.Properties.Nodes {
		if prop == nil {
			continue
		}
		if prop.Kind == ast.KindSpreadAssignment {
			spreadExpr := prop.AsSpreadAssignment().Expression
			if spreadExpr != nil {
				inner := ast.SkipParentheses(spreadExpr)
				if inner.Kind == ast.KindObjectLiteralExpression {
					subFound, subDyn := objectLiteralHasKey(inner, target, depth+1, constantOnly)
					if subFound {
						return true, false
					}
					if subDyn {
						hasDynamic = true
					}
					continue
				}
			}
			hasDynamic = true
			continue
		}
		nameNode := prop.Name()
		if nameNode == nil {
			hasDynamic = true
			continue
		}
		propKey, ok := evalObjectPropertyKey(nameNode, depth+1, constantOnly)
		if !ok {
			hasDynamic = true
			continue
		}
		// Non-computed `__proto__: ...` alters the prototype chain in JS.
		if prop.Kind == ast.KindPropertyAssignment && nameNode.Kind != ast.KindComputedPropertyName && propKey == "__proto__" {
			hasDynamic = true
			continue
		}
		if propKey == target {
			return true, false
		}
	}
	return false, hasDynamic
}

func evalObjectPropertyKey(nameNode *ast.Node, depth int, constantOnly bool) (string, bool) {
	switch nameNode.Kind {
	case ast.KindIdentifier:
		return nameNode.AsIdentifier().Text, true
	case ast.KindStringLiteral:
		return nameNode.AsStringLiteral().Text, true
	case ast.KindNumericLiteral:
		return ecmascript.NumberToString(parseNumericLiteral(nameNode).Num), true
	case ast.KindNoSubstitutionTemplateLiteral:
		return rawTemplateLiteralText(nameNode), true
	case ast.KindComputedPropertyName:
		kv := staticEvalDepth(nameNode.AsComputedPropertyName().Expression, depth, constantOnly)
		if kv.Kind == jvUnknown {
			return "", false
		}
		ks, trunc := jsToStringCheckedDepth(kv, depth, constantOnly)
		if trunc {
			return "", false
		}
		return ks, true
	}
	return "", false
}

// evalInstanceofOperator evaluates JS `left instanceof right` for known static
// object/array/primitive shapes and built-in global constructors (`Array`,
// `Object`, `Date`, `Number`, `String`), returning false when RHS is not a
// function (matching upstream BinaryExpression.js) or is a freshly evaluated
// anonymous function literal, and jsUnknown otherwise.
func evalInstanceofOperator(left, right jsValue, constantOnly bool) jsValue {
	if left.Kind == jvUnknown || right.Kind == jvUnknown {
		return jsUnknown
	}
	if right.Kind != jvFunction {
		// Upstream BinaryExpression.js: `if (typeof rightVal !== 'function') return false;`
		return jsValue{Kind: jvBool, Bool: false}
	}
	if !isJsObject(left) {
		// Primitives are never instanceof standard constructors.
		return jsValue{Kind: jvBool, Bool: false}
	}
	if right.Str == "" {
		// Freshly created anonymous function / arrow literal has no existing
		// literal or built-in value as an instance.
		return jsValue{Kind: jvBool, Bool: false}
	}
	switch right.Str {
	case "Array":
		switch left.Kind {
		case jvArray:
			return jsValue{Kind: jvBool, Bool: true}
		case jvObject, jvFunction:
			return jsValue{Kind: jvBool, Bool: false}
		case jvTruthy:
			if left.Str != "" || !constantOnly {
				// Math / RegExp literal, or upstream NewExpression (`new Object()`)
				// when !constantOnly — not an Array.
				return jsValue{Kind: jvBool, Bool: false}
			}
			return jsUnknown
		}
	case "Object":
		if left.Kind == jvObject && objectLiteralHasProtoOverride(left.Node) {
			return jsUnknown
		}
		return jsValue{Kind: jvBool, Bool: true}
	case "Date", "Number", "String":
		switch left.Kind {
		case jvArray, jvObject, jvFunction:
			return jsValue{Kind: jvBool, Bool: false}
		case jvTruthy:
			if left.Str != "" || !constantOnly {
				return jsValue{Kind: jvBool, Bool: false}
			}
			return jsUnknown
		}
	}
	return jsUnknown
}

func objectLiteralHasProtoOverride(node *ast.Node) bool {
	if node == nil {
		return false
	}
	obj := node.AsObjectLiteralExpression()
	if obj == nil || obj.Properties == nil {
		return false
	}
	for _, prop := range obj.Properties.Nodes {
		if prop == nil || prop.Kind != ast.KindPropertyAssignment {
			continue
		}
		nameNode := prop.Name()
		if nameNode == nil || nameNode.Kind == ast.KindComputedPropertyName {
			continue
		}
		if k, ok := evalObjectPropertyKey(nameNode, 0, true); ok && k == "__proto__" {
			return true
		}
	}
	return false
}

// isJsStringLike reports whether JS default ToPrimitive produces a string for v
// (strings, lazy expression strings, and object/array/function values whose
// ToPrimitive falls back to toString).
func isJsStringLike(v jsValue) bool {
	switch v.Kind {
	case jvString, jvExprString, jvArray, jvObject, jvTruthy, jvFunction:
		return true
	}
	return false
}

// evalRelational implements JS `<`, `<=`, `>`, `>=` using UTF-16 code-unit
// ordering (`ecmascript.CompareStrings`) for string-like operands, exact
// arbitrary-precision comparison for BigInt operands, and numeric coercion
// otherwise.
func evalRelational(op ast.Kind, left, right jsValue, depth int, constantOnly bool) jsValue {
	if left.Kind == jvUnknown || right.Kind == jvUnknown {
		return jsUnknown
	}
	if isJsStringLike(left) && isJsStringLike(right) {
		ls, lTrunc := jsToStringCheckedDepth(left, depth+1, constantOnly)
		rs, rTrunc := jsToStringCheckedDepth(right, depth+1, constantOnly)
		if (lTrunc && strings.HasPrefix(rs, ls)) || (rTrunc && strings.HasPrefix(ls, rs)) {
			if constantOnly {
				return jsUnknown
			}
			return jsValue{Kind: jvBool, Bool: false}
		}
		return relationalFromOrder(op, ecmascript.CompareStrings(ls, rs))
	}
	if left.Kind == jvBigInt || right.Kind == jvBigInt {
		return evalRelationalBigInt(op, left, right, depth+1, constantOnly)
	}
	l, r, ok := evalBinaryNumbers(left, right, depth+1, constantOnly)
	if !ok {
		return jsUnknown
	}
	switch op {
	case ast.KindLessThanToken:
		return jsValue{Kind: jvBool, Bool: l < r}
	case ast.KindLessThanEqualsToken:
		return jsValue{Kind: jvBool, Bool: l <= r}
	case ast.KindGreaterThanToken:
		return jsValue{Kind: jvBool, Bool: l > r}
	case ast.KindGreaterThanEqualsToken:
		return jsValue{Kind: jvBool, Bool: l >= r}
	}
	return jsUndef
}

func relationalFromOrder(op ast.Kind, cmp int) jsValue {
	switch op {
	case ast.KindLessThanToken:
		return jsValue{Kind: jvBool, Bool: cmp < 0}
	case ast.KindLessThanEqualsToken:
		return jsValue{Kind: jvBool, Bool: cmp <= 0}
	case ast.KindGreaterThanToken:
		return jsValue{Kind: jvBool, Bool: cmp > 0}
	case ast.KindGreaterThanEqualsToken:
		return jsValue{Kind: jvBool, Bool: cmp >= 0}
	}
	return jsUndef
}

// evalRelationalBigInt implements exact ECMA-262 7.2.13 IsLessThan ordering
// when at least one operand is a BigInt (BigInt↔BigInt, BigInt↔String via
// StringToBigInt, and BigInt↔Number via exact big.Rat comparison).
func evalRelationalBigInt(op ast.Kind, left, right jsValue, depth int, constantOnly bool) jsValue {
	if left.Kind == jvBigInt && right.Kind == jvBigInt {
		if left.Big == nil || right.Big == nil {
			return jsUnknown
		}
		return relationalFromOrder(op, left.Big.Cmp(right.Big))
	}
	if left.Kind == jvBigInt {
		if left.Big == nil {
			return jsUnknown
		}
		cmp, ordered, known := compareBigIntAgainstValue(left.Big, right, depth, constantOnly)
		if !known {
			return jsUnknown
		}
		if !ordered {
			return jsValue{Kind: jvBool, Bool: false}
		}
		return relationalFromOrder(op, cmp)
	}
	if right.Big == nil {
		return jsUnknown
	}
	cmp, ordered, known := compareBigIntAgainstValue(right.Big, left, depth, constantOnly)
	if !known {
		return jsUnknown
	}
	if !ordered {
		return jsValue{Kind: jvBool, Bool: false}
	}
	return relationalFromOrder(op, -cmp)
}

func compareBigIntAgainstValue(bi *big.Int, other jsValue, depth int, constantOnly bool) (order int, ordered bool, known bool) {
	if isJsStringLike(other) {
		s, trunc := jsToStringCheckedDepth(other, depth, constantOnly)
		if trunc {
			if constantOnly {
				return 0, false, false
			}
			return 0, false, true
		}
		ob, ok := ecmascript.StringToBigInt(s)
		if !ok {
			return 0, false, true
		}
		return bi.Cmp(ob), true, true
	}
	f, ok, unknown := evalToNumberDepth(other, depth, constantOnly)
	if unknown {
		return 0, false, false
	}
	if !ok || math.IsNaN(f) {
		return 0, false, true
	}
	if math.IsInf(f, 1) {
		return -1, true, true
	}
	if math.IsInf(f, -1) {
		return 1, true, true
	}
	return new(big.Rat).SetInt(bi).Cmp(new(big.Rat).SetFloat64(f)), true, true
}

// jsStrictEqualsDepth models JS `===` for the kinds we statically evaluate.
// Returns (equal, known); in constantOnly mode, callers treat known=false as
// jsUnknown rather than proven false.
func jsStrictEqualsDepth(l, r jsValue, depth int, constantOnly bool) (bool, bool) {
	if depth > maxStaticEvalDepth {
		return false, false
	}
	if l.Kind == jvUnknown || r.Kind == jvUnknown {
		return false, false
	}
	if isJsObject(l) || isJsObject(r) {
		// Reserved JS global singletons (`Math`, `Array`, `Date`, `Number`,
		// `Object`, `String`) refer to the same runtime identity on both sides;
		// freshly evaluated object/array/RegExp/function literals are distinct.
		if l.Kind == jvFunction && r.Kind == jvFunction && l.Str != "" && l.Str == r.Str {
			return true, true
		}
		if l.Kind == jvTruthy && r.Kind == jvTruthy && l.Str == "[object Math]" && r.Str == "[object Math]" {
			return true, true
		}
		return false, true
	}
	if isJsString(l) && isJsString(r) {
		if l.Kind == jvExprString && r.Kind == jvExprString && l.Node == r.Node {
			return true, true
		}
		ls, lTrunc := jsToStringCheckedDepth(l, depth+1, constantOnly)
		rs, rTrunc := jsToStringCheckedDepth(r, depth+1, constantOnly)
		if lTrunc || rTrunc {
			return false, false
		}
		return ls == rs, true
	}
	if l.Kind != r.Kind {
		return false, true
	}
	switch l.Kind {
	case jvNumber:
		// NaN !== NaN per spec.
		if math.IsNaN(l.Num) || math.IsNaN(r.Num) {
			return false, true
		}
		return l.Num == r.Num, true
	case jvBigInt:
		if l.Big == nil || r.Big == nil {
			return l.Big == r.Big, true
		}
		return l.Big.Cmp(r.Big) == 0, true
	case jvBool:
		return l.Bool == r.Bool, true
	case jvNull, jvUndef:
		return true, true
	}
	return false, true
}

func isJsString(v jsValue) bool {
	return v.Kind == jvString || v.Kind == jvExprString
}

func isJsObject(v jsValue) bool {
	return v.Kind == jvArray || v.Kind == jvObject || v.Kind == jvTruthy || v.Kind == jvFunction
}

func isJsComparablePrimitive(v jsValue) bool {
	return isJsString(v) || v.Kind == jvNumber || v.Kind == jvBigInt
}

func jsBoolToNumber(b bool) jsValue {
	if b {
		return jsValue{Kind: jvNumber, Num: 1}
	}
	return jsValue{Kind: jvNumber, Num: 0}
}

func jsBigIntEqualsNumber(bi *big.Int, f float64) bool {
	if bi == nil || math.IsNaN(f) || math.IsInf(f, 0) || f != math.Trunc(f) {
		return false
	}
	fi, acc := new(big.Float).SetFloat64(f).Int(nil)
	return acc == big.Exact && bi.Cmp(fi) == 0
}

// jsLooseEqualsDepth implements ECMA-262 7.2.14 IsLooselyEqual (`==`) for the
// statically evaluated JS value kinds, threading recursion depth throughout.
// Returns (equal, known); in constantOnly mode, callers treat known=false as
// jsUnknown rather than proven false.
func jsLooseEqualsDepth(l, r jsValue, depth int, constantOnly bool) (bool, bool) {
	if depth > maxStaticEvalDepth {
		return false, false
	}
	if l.Kind == jvUnknown || r.Kind == jvUnknown {
		return false, false
	}
	if l.Kind == r.Kind || (isJsString(l) && isJsString(r)) {
		return jsStrictEqualsDepth(l, r, depth+1, constantOnly)
	}
	if (l.Kind == jvNull && r.Kind == jvUndef) || (l.Kind == jvUndef && r.Kind == jvNull) {
		return true, true
	}
	if l.Kind == jvNull || l.Kind == jvUndef || r.Kind == jvNull || r.Kind == jvUndef {
		return false, true
	}
	if l.Kind == jvBool {
		return jsLooseEqualsDepth(jsBoolToNumber(l.Bool), r, depth+1, constantOnly)
	}
	if r.Kind == jvBool {
		return jsLooseEqualsDepth(l, jsBoolToNumber(r.Bool), depth+1, constantOnly)
	}
	if isJsObject(l) && isJsComparablePrimitive(r) {
		ls, lTrunc := jsToStringCheckedDepth(l, depth+1, constantOnly)
		if lTrunc {
			return false, false
		}
		return jsLooseEqualsDepth(jsValue{Kind: jvString, Str: ls}, r, depth+1, constantOnly)
	}
	if isJsObject(r) && isJsComparablePrimitive(l) {
		rs, rTrunc := jsToStringCheckedDepth(r, depth+1, constantOnly)
		if rTrunc {
			return false, false
		}
		return jsLooseEqualsDepth(l, jsValue{Kind: jvString, Str: rs}, depth+1, constantOnly)
	}
	if l.Kind == jvNumber && isJsString(r) {
		rf, ok, unknown := evalToNumberDepth(r, depth+1, constantOnly)
		if unknown {
			return false, false
		}
		return ok && !math.IsNaN(l.Num) && l.Num == rf, true
	}
	if isJsString(l) && r.Kind == jvNumber {
		lf, ok, unknown := evalToNumberDepth(l, depth+1, constantOnly)
		if unknown {
			return false, false
		}
		return ok && !math.IsNaN(r.Num) && lf == r.Num, true
	}
	if l.Kind == jvBigInt && isJsString(r) {
		if l.Big == nil {
			return false, true
		}
		rs, rTrunc := jsToStringCheckedDepth(r, depth+1, constantOnly)
		if rTrunc {
			return false, false
		}
		rb, ok := ecmascript.StringToBigInt(rs)
		return ok && l.Big.Cmp(rb) == 0, true
	}
	if isJsString(l) && r.Kind == jvBigInt {
		if r.Big == nil {
			return false, true
		}
		ls, lTrunc := jsToStringCheckedDepth(l, depth+1, constantOnly)
		if lTrunc {
			return false, false
		}
		lb, ok := ecmascript.StringToBigInt(ls)
		return ok && lb.Cmp(r.Big) == 0, true
	}
	if l.Kind == jvBigInt && r.Kind == jvNumber {
		return jsBigIntEqualsNumber(l.Big, r.Num), true
	}
	if l.Kind == jvNumber && r.Kind == jvBigInt {
		return jsBigIntEqualsNumber(r.Big, l.Num), true
	}
	return false, true
}

// staticEvalUnary mirrors jsx-ast-utils' UnaryExpression / UpdateExpression
// extractors for the operators that appear as PrefixUnary in tsgo:
//
//	`!x`       → !truthy(x)
//	`-x`       → -number(x)  (number-coerced)
//	`+x`       → +number(x)
//	`~x`       → ~int32(x)
//	`++x`      → ToNumber(x) + 1 (NaN if non-numeric)
//	`--x`      → ToNumber(x) - 1 (NaN if non-numeric)
//
// Note: `typeof x`, `void x`, `delete x` are NOT PrefixUnary in tsgo —
// they're separate kinds (KindTypeOfExpression / KindVoidExpression /
// KindDeleteExpression) handled in staticEval directly.
func staticEvalUnary(un *ast.PrefixUnaryExpression, depth int, constantOnly bool) jsValue {
	switch un.Operator {
	case ast.KindExclamationToken:
		v := staticEvalDepth(un.Operand, depth, constantOnly)
		if constantOnly && v.Kind == jvUnknown {
			return jsUnknown
		}
		return jsValue{Kind: jvBool, Bool: !jsTruthy_(v)}
	case ast.KindMinusToken:
		v := staticEvalDepth(un.Operand, depth, constantOnly)
		if constantOnly && v.Kind == jvUnknown {
			return jsUnknown
		}
		if v.Kind == jvBigInt && v.Big != nil {
			return jsValue{Kind: jvBigInt, Big: new(big.Int).Neg(v.Big)}
		}
		f, ok, unknown := evalToNumberDepth(v, depth, constantOnly)
		if unknown {
			return jsUnknown
		}
		if ok {
			return jsValue{Kind: jvNumber, Num: -f}
		}
		return jsValue{Kind: jvNumber, Num: math.NaN()}
	case ast.KindPlusToken:
		v := staticEvalDepth(un.Operand, depth, constantOnly)
		if constantOnly && v.Kind == jvUnknown {
			return jsUnknown
		}
		if v.Kind == jvBigInt {
			// JS `+1n` throws TypeError; stay non-crashing and yield NaN.
			return jsValue{Kind: jvNumber, Num: math.NaN()}
		}
		f, ok, unknown := evalToNumberDepth(v, depth, constantOnly)
		if unknown {
			return jsUnknown
		}
		if ok {
			return jsValue{Kind: jvNumber, Num: f}
		}
		return jsValue{Kind: jvNumber, Num: math.NaN()}
	case ast.KindTildeToken:
		v := staticEvalDepth(un.Operand, depth, constantOnly)
		if constantOnly && v.Kind == jvUnknown {
			return jsUnknown
		}
		if v.Kind == jvBigInt && v.Big != nil {
			return jsValue{Kind: jvBigInt, Big: new(big.Int).Not(v.Big)}
		}
		// JS Bitwise NOT applies ToInt32: NaN / ±Infinity coerce to 0, so ~NaN === -1.
		f, ok, unknown := evalToNumberDepth(v, depth, constantOnly)
		if unknown {
			return jsUnknown
		}
		if !ok {
			f = math.NaN()
		}
		return jsValue{Kind: jvNumber, Num: float64(^jsToInt32(f))}
	case ast.KindPlusPlusToken, ast.KindMinusMinusToken:
		return staticEvalUpdate(un.Operator, un.Operand, depth, constantOnly)
	}
	return jsNull
}

// staticEvalTemplate mirrors jsx-ast-utils' TemplateLiteral.js extractor
// byte-for-byte. The upstream logic is, per substitution node:
//
//	type === 'TemplateElement'                → raw text
//	type === 'Identifier', name === 'undefined' → "undefined" (literal)
//	type === 'Identifier'                     → "{name}" (single curly)
//	type.indexOf('Expression') > -1           → "{TypeName}" (single curly)
//	otherwise                                 → ""  (load-bearing!)
//
// The `otherwise → ""` branch is the load-bearing quirk: jsx-ast-utils does
// NOT recursively extract substitution values. Anything whose ESTree type
// name is `Literal` / `JSXElement` / `JSXFragment` / `TemplateLiteral` /
// `Super` / `SpreadElement` / `MetaProperty` / `TSTypeAssertion` etc.
// contributes the empty string. So `\`${"en"}\“ → `""` (falsy), NOT `"en"`.
//
// We previously used `${name}` / `${Expression}` (with a `$` prefix) and
// always returned a truthy non-empty string for non-Identifier substitutions.
// That diverged from upstream for templates with literal-only substitutions,
// flipping `<html lang={\`${"en"}\`} />` from REPORT to no-report. This
// implementation uses single-curly wrapping and returns `""` for the
// non-`*Expression` branch to match upstream exactly.
func staticEvalTemplate(tpl *ast.TemplateExpression) jsValue {
	var sb strings.Builder
	if tpl.Head != nil {
		sb.WriteString(rawTemplateSegmentText(tpl.Head, 1, 2))
	}
	if tpl.TemplateSpans != nil {
		for _, span := range tpl.TemplateSpans.Nodes {
			if span.Kind != ast.KindTemplateSpan {
				continue
			}
			sp := span.AsTemplateSpan()
			if sp.Expression != nil {
				// ESTree flattens parens at parse time, so a parenthesized
				// substitution `${(x)}` reaches TemplateLiteral.js with the
				// inner expression directly. Strip parens here to match.
				// TS wrappers (TSAsExpression / TSNonNullExpression /
				// TSSatisfiesExpression / TSTypeAssertion) are PRESERVED —
				// they show up in ESTree as their own nodes and upstream
				// classifies each by its `.type` name string.
				expr := ast.SkipOuterExpressions(sp.Expression, ast.OEKParentheses)
				sb.WriteString(extractTemplateSubstitutionPlaceholder(expr))
			}
			if sp.Literal != nil {
				switch sp.Literal.Kind {
				case ast.KindTemplateMiddle:
					sb.WriteString(rawTemplateSegmentText(sp.Literal, 1, 2))
				case ast.KindTemplateTail:
					sb.WriteString(rawTemplateSegmentText(sp.Literal, 1, 1))
				}
			}
		}
	}
	return jsValue{Kind: jvString, Str: sb.String()}
}

// rawTemplateLiteralText extracts the raw (escape-preserving) text between the
// backticks of a NoSubstitutionTemplateLiteral, matching jsx-ast-utils'
// `quasi.value.raw`.
func rawTemplateLiteralText(node *ast.Node) string {
	return rawTemplateSegmentText(node, 1, 1)
}

// rawTemplateSegmentText extracts raw bytes from the source for a
// NoSubstitutionTemplateLiteral / TemplateHead / TemplateMiddle / TemplateTail
// node, skipping leading trivia (whitespace and comments before the backtick
// or `}`), trimming `headTrim` / `tailTrim` delimiter bytes, and normalizing
// CR/CRLF line endings to LF per ECMA-262 TRV. Falls back to the node's cooked
// text only when no parent SourceFile is attached (e.g. synthetic AST nodes).
func rawTemplateSegmentText(node *ast.Node, headTrim, tailTrim int) string {
	if node == nil {
		return ""
	}
	sf := ast.GetSourceFileOfNode(node)
	if sf == nil {
		switch node.Kind {
		case ast.KindNoSubstitutionTemplateLiteral:
			return node.AsNoSubstitutionTemplateLiteral().Text
		case ast.KindTemplateHead:
			return node.AsTemplateHead().Text
		case ast.KindTemplateMiddle:
			return node.AsTemplateMiddle().Text
		case ast.KindTemplateTail:
			return node.AsTemplateTail().Text
		}
		return ""
	}
	sourceText := sf.Text()
	if ast.IsUnterminatedLiteral(node) {
		tailTrim = 0
	}
	rawPos := node.Pos()
	rawEnd := node.End()
	if rawPos < 0 || rawPos > len(sourceText) || rawEnd < 0 || rawEnd > len(sourceText) {
		return ""
	}
	start := scanner.SkipTrivia(sourceText, rawPos) + headTrim
	end := rawEnd - tailTrim
	if start < 0 || start >= end || end > len(sourceText) {
		return ""
	}
	raw := sourceText[start:end]
	if strings.IndexByte(raw, '\r') >= 0 {
		raw = normalizeTemplateLineEndings(raw)
	}
	return raw
}

// normalizeTemplateLineEndings implements ECMA-262 template TRV line-ending
// normalization (`\r\n` and `\r` → `\n`).
func normalizeTemplateLineEndings(s string) string {
	var sb strings.Builder
	sb.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '\r' {
			sb.WriteByte('\n')
			if i+1 < len(s) && s[i+1] == '\n' {
				i++
			}
		} else {
			sb.WriteByte(s[i])
		}
	}
	return sb.String()
}

// extractTemplateSubstitutionPlaceholder mirrors the inline substitution
// classification in jsx-ast-utils' TemplateLiteral.js. See
// staticEvalTemplate for the upstream algorithm and the load-bearing
// `otherwise → ""` quirk.
func extractTemplateSubstitutionPlaceholder(expr *ast.Node) string {
	if expr == nil {
		return ""
	}
	if expr.Kind == ast.KindIdentifier {
		name := expr.AsIdentifier().Text
		if name == "undefined" {
			// Upstream: `name === 'undefined' ? name : ...` → bare string.
			return "undefined"
		}
		return "{" + name + "}"
	}
	if t := tsgoKindToESTreeExpressionTypeName(expr.Kind); t != "" {
		return "{" + t + "}"
	}
	return ""
}

// tsgoKindToESTreeExpressionTypeName maps tsgo Kinds to their ESTree
// type-name string, but ONLY for kinds whose ESTree type name contains the
// substring "Expression" (the only branch in TemplateLiteral.js that
// produces a non-empty placeholder for non-Identifier substitutions).
//
// Returns "" for kinds whose ESTree type does NOT contain "Expression" —
// `Literal` (StringLiteral / NumericLiteral / BigIntLiteral / true / false /
// null / RegExp), `JSXElement` / `JSXFragment`, `TemplateLiteral`, `Super`,
// `MetaProperty`, `SpreadElement`, `TSTypeAssertion`, etc. Those callers
// receive `""` from extractTemplateSubstitutionPlaceholder.
func tsgoKindToESTreeExpressionTypeName(k ast.Kind) string {
	switch k {
	case ast.KindBinaryExpression:
		// Covers ESTree's BinaryExpression / LogicalExpression /
		// AssignmentExpression / SequenceExpression — all contain
		// "Expression". Upstream's TemplateLiteral.js doesn't differentiate
		// by operator; it just reads `.type`. Returning "BinaryExpression"
		// preserves the truthy-non-empty placeholder regardless of operator.
		return "BinaryExpression"
	case ast.KindCallExpression:
		return "CallExpression"
	case ast.KindNewExpression:
		return "NewExpression"
	case ast.KindConditionalExpression:
		return "ConditionalExpression"
	case ast.KindArrowFunction:
		return "ArrowFunctionExpression"
	case ast.KindFunctionExpression:
		return "FunctionExpression"
	case ast.KindClassExpression:
		return "ClassExpression"
	case ast.KindPropertyAccessExpression, ast.KindElementAccessExpression:
		return "MemberExpression"
	case ast.KindObjectLiteralExpression:
		return "ObjectExpression"
	case ast.KindArrayLiteralExpression:
		return "ArrayExpression"
	case ast.KindTaggedTemplateExpression:
		return "TaggedTemplateExpression"
	case ast.KindThisKeyword:
		return "ThisExpression"
	case ast.KindPrefixUnaryExpression,
		ast.KindTypeOfExpression,
		ast.KindVoidExpression,
		ast.KindDeleteExpression:
		return "UnaryExpression"
	case ast.KindPostfixUnaryExpression:
		return "UpdateExpression"
	case ast.KindAwaitExpression:
		return "AwaitExpression"
	case ast.KindYieldExpression:
		return "YieldExpression"
	case ast.KindAsExpression:
		return "TSAsExpression"
	case ast.KindNonNullExpression:
		return "TSNonNullExpression"
	case ast.KindSatisfiesExpression:
		return "TSSatisfiesExpression"
	}
	return ""
}

// jsTruthy_ replicates JS truthiness on a jsValue.
func jsTruthy_(v jsValue) bool {
	switch v.Kind {
	case jvString:
		return v.Str != "" || v.Truncated
	case jvExprString:
		// Call / Member / JSX synthesized strings always include non-empty
		// syntactic punctuation (`()`, `.`, `<>`), so they are always truthy.
		return true
	case jvNumber:
		return v.Num != 0 && !math.IsNaN(v.Num)
	case jvBigInt:
		return v.Big != nil && v.Big.Sign() != 0
	case jvBool:
		return v.Bool
	case jvNull, jvUndef:
		return false
	case jvFunction, jvTruthy, jvArray, jvObject:
		return true
	}
	// Unknown — default to truthy ("the developer wrote SOMETHING").
	return true
}

// jsToString approximates JS's String() coercion for the kinds we produce.
func jsToString(v jsValue) string {
	s, _ := jsToStringCheckedDepth(v, 0, false)
	return s
}

func jsToStringCheckedDepth(v jsValue, depth int, constantOnly bool) (string, bool) {
	if depth > maxStaticEvalDepth {
		return "", true
	}
	switch v.Kind {
	case jvString:
		return v.Str, v.Truncated
	case jvExprString:
		return materializeExprStringDepth(v.Node, depth, constantOnly)
	case jvArray:
		return materializeArrayStringDepth(v.Node, v.Bool, depth, constantOnly)
	case jvObject:
		if constantOnly {
			// An object literal may define custom `valueOf` / `toString` /
			// `[Symbol.toPrimitive]`; treat ToPrimitive as indeterminate in
			// constantOnly mode.
			return "", true
		}
		return "[object Object]", false
	}
	return jsScalarToString(v), false
}

func jsScalarToString(v jsValue) string {
	switch v.Kind {
	case jvString:
		return v.Str
	case jvNumber:
		return ecmascript.NumberToString(v.Num)
	case jvBigInt:
		if v.Big == nil {
			return "0"
		}
		return v.Big.String()
	case jvBool:
		if v.Bool {
			return "true"
		}
		return "false"
	case jvNull:
		return "null"
	case jvUndef:
		return "undefined"
	case jvFunction:
		if v.Str != "" {
			return "function " + v.Str + "() { [native code] }"
		}
		return "function () {}"
	case jvObject:
		return "[object Object]"
	case jvTruthy:
		if v.Str != "" {
			return v.Str
		}
		return "[object Object]"
	}
	return ""
}

// jsValueIsExactlyEmptyString reports whether the value is statically known
// to be the empty string. Used for the `altValue === ”` branch of the
// alt-text validity check.
func jsValueIsExactlyEmptyString(v jsValue) bool {
	return v.Kind == jvString && v.Str == "" && !v.Truncated
}

// literalPropValue mirrors jsx-ast-utils' `getLiteralPropValue` engine —
// LITERAL_TYPES — which is `getPropValue` minus the runtime-expression
// extractors (CallExpression, MemberExpression, etc. all become noop → null).
// Used by `<object title>` and `isPresentationRole(role)` since upstream
// reads those via `getLiteralPropValue`, not `getPropValue`.
//
// Critical differences vs staticEval:
//
//   - Identifier (non-undefined) returns jvNull instead of the name string.
//     Reason: upstream LITERAL_TYPES.Identifier returns `null` for any
//     non-undefined identifier — runtime variables aren't literal values.
//   - null literal returns the string "null" (truthy!). This is upstream's
//     special-case in LITERAL_TYPES.Literal: `extractedVal === null ?
//     'null' : extractedVal`.
//   - Most Expression kinds (Call, Member, Conditional, Logical, Binary,
//     Unary except `!`, …) are noop → jvNull → falsy. We model the few
//     that upstream does compute: TemplateLiteral, ArrayExpression filter,
//     and Literal coercion.
func literalPropValue(node *ast.Node) jsValue {
	if node == nil {
		return jsUnknown
	}
	// Only strip parentheses — TS-wrapper kinds (TSAsExpression /
	// TSNonNullExpression / TypeCastExpression / SatisfiesExpression) MUST
	// fall through to the default branch below and return jvNull, mirroring
	// jsx-ast-utils' LITERAL_TYPES which maps each of those to `noop` → null.
	// staticEval is the engine for the getPropValue path; this one is for the
	// getLiteralPropValue path, which deliberately rejects TS wrappers.
	node = ast.SkipOuterExpressions(node, ast.OEKParentheses)
	switch node.Kind {
	case ast.KindStringLiteral:
		return jsxAstUtilsLiteralCoerce(node.AsStringLiteral().Text)
	case ast.KindNoSubstitutionTemplateLiteral:
		// See the staticEval comment for the same case: jsx-ast-utils treats
		// `` `text` `` as a TemplateLiteral (`quasi.value.raw`) and does NOT
		// apply the "true"/"false" → boolean coercion that Literal uses.
		return jsValue{Kind: jvString, Str: rawTemplateLiteralText(node)}
	case ast.KindTrueKeyword:
		return jsValue{Kind: jvBool, Bool: true}
	case ast.KindFalseKeyword:
		return jsValue{Kind: jvBool, Bool: false}
	case ast.KindNullKeyword:
		// Upstream LITERAL_TYPES.Literal: null → 'null' (truthy string).
		// This is intentional and load-bearing for `<object title={null} />`
		// being valid.
		return jsValue{Kind: jvString, Str: "null"}
	case ast.KindNumericLiteral:
		return parseNumericLiteral(node)
	case ast.KindBigIntLiteral:
		text := utils.NormalizeBigIntLiteral(node.AsBigIntLiteral().Text)
		bi := new(big.Int)
		if _, ok := bi.SetString(text, 10); !ok {
			return jsUnknown
		}
		return jsValue{Kind: jvBigInt, Big: bi}
	case ast.KindIdentifier:
		// LITERAL_TYPES.Identifier: undefined → undefined; everything else → null.
		if utils.IsUndefinedIdentifier(node) {
			return jsUndef
		}
		return jsNull
	case ast.KindTemplateExpression:
		// Template literals with substitutions ARE in LITERAL_TYPES via
		// TYPES (no override). We reuse staticEvalTemplate which produces
		// a string — non-empty since at least one quasi or placeholder
		// always renders.
		return staticEvalTemplate(node.AsTemplateExpression())
	case ast.KindTaggedTemplateExpression:
		// LITERAL_TYPES.TaggedTemplateExpression is NOT overridden — it
		// inherits TYPES.TaggedTemplateExpression, which forwards to
		// TemplateLiteral on `value.quasi`. So `tag` + redundant template
		// content (e.g. `tag`photo`` ) DOES get extracted as a string and
		// the rule reports. We mirror by digging into the inner Template.
		tt := node.AsTaggedTemplateExpression()
		if tt == nil || tt.Template == nil {
			return jsNull
		}
		switch tt.Template.Kind {
		case ast.KindNoSubstitutionTemplateLiteral:
			// Upstream LITERAL_TYPES.TaggedTemplateExpression delegates to
			// TemplateLiteral verbatim (`quasi.value.raw`, no boolean coercion).
			return jsValue{Kind: jvString, Str: rawTemplateLiteralText(tt.Template)}
		case ast.KindTemplateExpression:
			return staticEvalTemplate(tt.Template.AsTemplateExpression())
		}
		return jsNull
	case ast.KindBinaryExpression:
		// LITERAL_TYPES.AssignmentExpression is NOT overridden — it inherits
		// TYPES.AssignmentExpression, which formats `${left} ${op} ${right}`
		// using TYPES (i.e. the getPropValue path) on each side. tsgo
		// collapses ESTree's AssignmentExpression into BinaryExpression with
		// an assignment operator, so we detect it here. Non-assignment
		// BinaryExpressions stay LITERAL_TYPES.BinaryExpression = noop →
		// null.
		bin := node.AsBinaryExpression()
		if bin == nil || bin.OperatorToken == nil {
			return jsNull
		}
		if opText, ok := assignmentOperatorText(bin.OperatorToken.Kind); ok {
			// Format `${getValue(left)} ${operator} ${getValue(right)}`
			// using staticEval on each side (mirrors jsx-ast-utils'
			// `require('.').default` which is the TYPES extract, NOT the
			// literal path). Identifier sides stringify to their name;
			// literals stringify to their values.
			var w exprStringWriter
			w.writeEval(bin.Left, 1)
			w.writeByte(' ')
			w.writeString(opText)
			w.writeByte(' ')
			w.writeEval(bin.Right, 1)
			return jsValue{Kind: jvString, Str: w.sb.String(), Truncated: w.truncated}
		}
		return jsNull
	case ast.KindPrefixUnaryExpression:
		// LITERAL_TYPES.UnaryExpression: same as TYPES but undefined → null.
		v := staticEvalUnary(node.AsPrefixUnaryExpression(), 1, false)
		if v.Kind == jvUndef {
			return jsNull
		}
		return v
	case ast.KindPostfixUnaryExpression:
		// LITERAL_TYPES inherits TYPES.UpdateExpression (`x++` / `x--`), matching
		// prefix `++x` / `--x` above so non-numeric operands evaluate to NaN in
		// step 1 rather than falling through to step 2.
		post := node.AsPostfixUnaryExpression()
		v := staticEvalUpdate(post.Operator, post.Operand, 1, false)
		if v.Kind == jvUndef {
			return jsNull
		}
		return v
	case ast.KindArrayLiteralExpression:
		// LITERAL_TYPES.ArrayExpression filters top-level null entries via
		// `.filter(val => val !== null)`. Store lazily as jvArray with
		// Bool: true (filterNull) so non-inspecting callers stay O(1) while
		// number/string coercions apply exact Array.prototype.join semantics.
		return jsValue{Kind: jvArray, Node: node, Bool: true}
	case ast.KindDeleteExpression:
		// LITERAL_TYPES inherits TYPES.UnaryExpression which for `delete x`
		// returns boolean true (the runtime value of the operator on a
		// deletable target). Surfacing as jvBool here lets GetTabIndexEx's
		// step-1 boolean arm short-circuit to undefined, matching upstream.
		return jsValue{Kind: jvBool, Bool: true}
	}
	// All other expressions (Call, Member, Conditional, Logical, Binary, etc.)
	// → noop → null per LITERAL_TYPES. Returning jvNull marks them as falsy
	// without claiming any specific identity.
	return jsNull
}

// assignmentOperatorText returns the textual form of an assignment-operator
// kind and true when `k` is an assignment operator. Shared by staticEvalBinary
// and literalPropValue to mirror jsx-ast-utils' `${left} ${operator} ${right}`
// AssignmentExpression synthesis.
func assignmentOperatorText(k ast.Kind) (string, bool) {
	switch k {
	case ast.KindEqualsToken:
		return "=", true
	case ast.KindPlusEqualsToken:
		return "+=", true
	case ast.KindMinusEqualsToken:
		return "-=", true
	case ast.KindAsteriskEqualsToken:
		return "*=", true
	case ast.KindSlashEqualsToken:
		return "/=", true
	case ast.KindPercentEqualsToken:
		return "%=", true
	case ast.KindAsteriskAsteriskEqualsToken:
		return "**=", true
	case ast.KindAmpersandAmpersandEqualsToken:
		return "&&=", true
	case ast.KindBarBarEqualsToken:
		return "||=", true
	case ast.KindQuestionQuestionEqualsToken:
		return "??=", true
	case ast.KindAmpersandEqualsToken:
		return "&=", true
	case ast.KindBarEqualsToken:
		return "|=", true
	case ast.KindCaretEqualsToken:
		return "^=", true
	case ast.KindLessThanLessThanEqualsToken:
		return "<<=", true
	case ast.KindGreaterThanGreaterThanEqualsToken:
		return ">>=", true
	case ast.KindGreaterThanGreaterThanGreaterThanEqualsToken:
		return ">>>=", true
	}
	return "", false
}

// jsxAstUtilsLiteralCoerce mirrors jsx-ast-utils' string-literal extractor,
// which normalizes the case-insensitive strings "true" / "false" to actual
// booleans. Any other string is returned unchanged.
//
// Why this matters: alt-text and other a11y rules read attribute values
// through this extractor. A literal `<img alt="false" />` evaluates to the
// boolean `false`, not the string "false" — making it falsy and failing the
// `(altValue && !isNullValued) || altValue === ”` check. Skipping this
// normalization would silently accept `alt="false"`.
func jsxAstUtilsLiteralCoerce(text string) jsValue {
	isASCII := true
	for i := range len(text) {
		if text[i] >= utf8.RuneSelf {
			isASCII = false
			break
		}
	}
	if isASCII {
		switch len(text) {
		case 4:
			if (text[0]|0x20) == 't' && (text[1]|0x20) == 'r' && (text[2]|0x20) == 'u' && (text[3]|0x20) == 'e' {
				return jsValue{Kind: jvBool, Bool: true}
			}
		case 5:
			if (text[0]|0x20) == 'f' && (text[1]|0x20) == 'a' && (text[2]|0x20) == 'l' && (text[3]|0x20) == 's' && (text[4]|0x20) == 'e' {
				return jsValue{Kind: jvBool, Bool: false}
			}
		}
		return jsValue{Kind: jvString, Str: text}
	}
	switch ecmascript.StringToLowerCase(text) {
	case "true":
		return jsValue{Kind: jvBool, Bool: true}
	case "false":
		return jsValue{Kind: jvBool, Bool: false}
	}
	return jsValue{Kind: jvString, Str: text}
}

// jsValueIsExactlyUndefined reports whether the value is statically known
// to be `undefined`. Used by ariaLabelHasValue.
func jsValueIsExactlyUndefined(v jsValue) bool {
	return v.Kind == jvUndef
}
