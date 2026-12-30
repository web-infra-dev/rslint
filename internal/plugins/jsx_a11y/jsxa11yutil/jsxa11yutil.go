// cspell:ignore utton idden

// Package jsxa11yutil contains shared helpers for eslint-plugin-jsx-a11y rule
// ports. The functions here mirror jsx-ast-utils / jsx-a11y/util semantics that
// are common across many a11y rules: case-insensitive attribute lookup,
// "is the literal value extractable" predicates, polymorphic / componentMap
// element-type resolution, and presentation-role / accessible-child checks.
package jsxa11yutil

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	jsxtx "github.com/microsoft/TypeScript/tsc/shim/transformers/jsxtransforms"
	"github.com/web-infra-dev/rslint/internal/plugins/react/reactutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
)

// directAttributeStringValue extracts the JSX attribute's string value with
// HTML entity decoding for the direct `<attr="…">` form. Returns ("", false)
// when the attribute isn't a JsxAttribute whose initializer is a bare
// StringLiteral (i.e. caller should fall back to the JsxExpression /
// spread-resolved path that reads the cooked JS string).
//
// Rationale: @typescript-eslint / @babel JSX parsers decode HTML entities
// (`&#98;` → "b", `&amp;` → "&", `&nbsp;` → U+00A0) at parse time and
// expose the decoded text via the AST's `value` field; jsx-ast-utils
// consumes that decoded text. tsgo, by contrast, preserves the raw `&…;`
// source on `StringLiteral.Text` for JSX attributes. To realign, callers
// reading literal string values from JSX attributes must apply
// `jsxtransforms.DecodeEntities` on the direct-StringLiteral branch.
// `{…}` JsxExpression-wrapped strings carry JS string literals (not JSX
// attribute text), so they MUST NOT be decoded — JS parsers leave entity
// notation alone.
func directAttributeStringValue(attr *ast.Node) (string, bool) {
	if attr == nil || attr.Kind != ast.KindJsxAttribute {
		return "", false
	}
	init := attr.AsJsxAttribute().Initializer
	if init == nil || init.Kind != ast.KindStringLiteral {
		return "", false
	}
	return jsxtx.DecodeEntities(init.AsStringLiteral().Text), true
}

// evalAttributePropValue evaluates a JSX attribute's value using upstream
// jsx-ast-utils' `getPropValue` (TYPES) pipeline, applying HTML entity decoding
// on direct `attr="…"` string literals in one shared place so extractors
// cannot drift.
func evalAttributePropValue(attr *ast.Node) jsValue {
	if attr == nil {
		return jsUndef
	}
	if AttributeIsBooleanForm(attr) {
		return jsValue{Kind: jvBool, Bool: true}
	}
	if decoded, ok := directAttributeStringValue(attr); ok {
		return jsxAstUtilsLiteralCoerce(decoded)
	}
	inner := attributeInnerExpression(attr)
	if inner == nil {
		// Empty `{}` JsxExpression — upstream's "type not in TYPES" → null.
		return jsNull
	}
	return staticEval(inner)
}

// evalAttributePropValueConstant evaluates a JSX attribute's value in constant-
// only mode (runtime-dependent expressions yield jsUnknown instead of
// synthesized strings).
func evalAttributePropValueConstant(attr *ast.Node) jsValue {
	if attr == nil {
		return jsUndef
	}
	if AttributeIsBooleanForm(attr) {
		return jsValue{Kind: jvBool, Bool: true}
	}
	if decoded, ok := directAttributeStringValue(attr); ok {
		return jsxAstUtilsLiteralCoerce(decoded)
	}
	inner := attributeInnerExpression(attr)
	if inner == nil {
		return jsNull
	}
	return staticEvalConstant(inner)
}

// PropIsStaticallyDisabled reports whether the JSX attribute's value is a
// statically constant boolean `false` (including case-insensitive `"false"`
// string literals and constant expressions like `1 > 2` or `!("x")`) or the
// exact constant string `"false"` (e.g. a no-substitution template literal).
// Unlike [PropStaticBoolValue] / [PropStaticStringValue], runtime-dependent
// expressions (identifiers, member accesses, calls, JSX, etc.) evaluate to
// unknown rather than synthesized strings so dynamic comparisons like
// `items.length > 0` or `row.id === selected.id` never falsely return `false`.
func PropIsStaticallyDisabled(attr *ast.Node) bool {
	v := evalAttributePropValueConstant(attr)
	return (v.Kind == jvBool && !v.Bool) || (v.Kind == jvString && !v.Truncated && v.Str == "false")
}

// evalAttributeLiteralValue evaluates a JSX attribute's value using upstream
// jsx-ast-utils' `getLiteralPropValue` (LITERAL_TYPES) pipeline, applying HTML
// entity decoding on direct `attr="…"` string literals in one shared place so
// extractors cannot drift.
func evalAttributeLiteralValue(attr *ast.Node) jsValue {
	if attr == nil {
		return jsUndef
	}
	if AttributeIsBooleanForm(attr) {
		return jsValue{Kind: jvBool, Bool: true}
	}
	if decoded, ok := directAttributeStringValue(attr); ok {
		return jsxAstUtilsLiteralCoerce(decoded)
	}
	inner := attributeInnerExpression(attr)
	if inner == nil {
		// Empty `{}` JsxExpression — upstream's "type not in LITERAL_TYPES" → null.
		return jsNull
	}
	return literalPropValue(inner)
}

// skipTransparent is the wrapper mask used by `staticEval` (the
// `getPropValue` / TYPES path). Strips parentheses and type assertions
// (`as` / `<T>x` / `TypeCastExpression`), mirroring upstream
// jsx-ast-utils:
//
//   - Parens are flattened by ESTree's parser; tsgo preserves them, so
//     stripping is needed for parity.
//   - `TSAsExpression` is unwrapped via the `while (type ===
//     'TSAsExpression')` loop in `extractValueFromExpression`.
//
// `OEKNonNullAssertions` is INTENTIONALLY EXCLUDED. Upstream has a
// dedicated `TSNonNullExpression` entry in `TYPES` that recurses into
// `.expression` and APPENDS the `!` token to the stringified inner
// result — so `{x!}` resolves to the string `"x!"`, `{true!}` to
// `"true!"`, `{0!}` to `"0!"` (never the bare inner literal). The
// presence of `!` makes upstream's `=== true` / `=== null` /
// `Number(...) is integer` comparisons fail for these inputs while
// truthiness / non-empty-after-trim checks still pass. Stripping `!`
// here would silently convert `aria-hidden={true!}` to bool true (and
// `tabIndex={0!}` to 0), diverging from upstream. The corresponding
// `case ast.KindNonNullExpression` in `staticEval` produces the
// stringified-with-`!` value upstream emits.
//
// `OEKSatisfies` is also INTENTIONALLY EXCLUDED. Upstream's `TYPES`
// table has no entry for `TSSatisfiesExpression`, so it falls to the
// `TYPES[type] === undefined → return null` branch. Keeping satisfies
// opaque here makes it land on `staticEval`'s default `jsNull` arm,
// matching upstream's null exactly. Used only by `staticEval`; the
// `getLiteralPropValue` (`literalPropValue`) and `getProp` paths strip
// parens only — see those callers.
const skipTransparent = ast.OEKParentheses | ast.OEKTypeAssertions

// StringSliceOption coerces a JSON-decoded option value into `[]string`,
// silently dropping any non-string entries. It is the standard helper for
// the `components: string[]` / `elements: string[]` / `specialLink:
// string[]` / `<element>: string[]` shapes that appear across jsx-a11y
// rule options (anchor-has-content, anchor-is-valid, alt-text, …).
//
// Returns:
//   - `nil` when `v` is not a `[]interface{}` (absent option, wrong type).
//     Callers should treat `nil` the same as upstream's `||` fallback —
//     i.e. apply the rule's default. An EXPLICIT empty array is a
//     deliberate "disable all" signal and is returned as a non-nil
//     zero-length slice; this matters for rules whose semantics differ
//     between "absent" and "explicit []".
//   - a freshly-allocated `[]string` containing only the string entries
//     of `v`, in order. Non-string entries (numbers, nested arrays,
//     objects) are dropped — upstream's options validate via JSON schema
//     so we only see well-typed values in practice; the filter is purely
//     defensive.
//
// Single source of truth for this pattern; do NOT inline-loop a fresh copy
// in a new rule.
func StringSliceOption(v interface{}) []string {
	arr, ok := v.([]interface{})
	if !ok {
		return nil
	}
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// FindAttributeByName returns the first JsxAttribute whose name matches `name`
// case-insensitively, mirroring jsx-ast-utils' `getProp` with its default
// `{ ignoreCase: true }`.
//
// JsxSpreadAttribute handling: when the spread argument is an ObjectLiteral,
// the property inside the literal is matched (matches upstream behavior for
// `{...{ alt: "x" }}`). Both PropertyAssignment (`alt: "x"`) and
// ShorthandPropertyAssignment (`alt`) shapes are supported — upstream's
// `property.type === 'Property'` covers both because ESTree unifies them
// under a single Property type with a `shorthand` flag.
//
// Spread of a non-literal (`{...this.props}`) is opaque — upstream returns
// undefined for these and we follow suit.
//
// Like upstream, the "key" prop is excluded from spread expansion.
//
// Returned node:
//   - For a regular JsxAttribute → the JsxAttribute node
//   - For a literal-spread match → the inner property/shorthand node
//
// Callers should branch on `.Kind` if they need to access the initializer; use
// AttributeInitializer below to abstract that.
// spreadObjectLiteral returns the ObjectLiteralExpression inside a
// JsxSpreadAttribute after stripping parentheses only — mirroring jsx-ast-utils'
// strict `attribute.argument.type === 'ObjectExpression'` check (TS wrappers
// like `as`, `!`, `satisfies` stay opaque). Returns nil for non-literal spreads.
func spreadObjectLiteral(attr *ast.Node) *ast.ObjectLiteralExpression {
	spread := attr.AsJsxSpreadAttribute()
	if spread.Expression == nil {
		return nil
	}
	expr := ast.SkipOuterExpressions(spread.Expression, ast.OEKParentheses)
	if expr.Kind != ast.KindObjectLiteralExpression {
		return nil
	}
	return expr.AsObjectLiteralExpression()
}

// spreadObjectLiteralPropName returns the matchable identifier key name for a
// property inside a literal spread ObjectLiteralExpression, mirroring
// jsx-ast-utils' `getProp` property matching:
//   - PropertyAssignment, ShorthandPropertyAssignment, MethodDeclaration,
//     GetAccessor, SetAccessor participate (SpreadAssignment is skipped).
//   - Computed keys whose inner expression (after stripping parentheses only)
//     is a bare Identifier participate; all other key shapes are skipped.
func spreadObjectLiteralPropName(prop *ast.Node) (string, bool) {
	var keyNode *ast.Node
	switch prop.Kind {
	case ast.KindPropertyAssignment:
		keyNode = prop.AsPropertyAssignment().Name()
	case ast.KindShorthandPropertyAssignment:
		keyNode = prop.AsShorthandPropertyAssignment().Name()
	case ast.KindMethodDeclaration:
		keyNode = prop.AsMethodDeclaration().Name()
	case ast.KindGetAccessor:
		keyNode = prop.AsGetAccessorDeclaration().Name()
	case ast.KindSetAccessor:
		keyNode = prop.AsSetAccessorDeclaration().Name()
	default:
		return "", false
	}
	if keyNode != nil && keyNode.Kind == ast.KindComputedPropertyName {
		keyNode = keyNode.AsComputedPropertyName().Expression
		if keyNode != nil {
			keyNode = ast.SkipParentheses(keyNode)
		}
	}
	if keyNode == nil || keyNode.Kind != ast.KindIdentifier {
		return "", false
	}
	return keyNode.AsIdentifier().Text, true
}

func FindAttributeByName(attrs []*ast.Node, name string) *ast.Node {
	for _, attr := range attrs {
		switch attr.Kind {
		case ast.KindJsxAttribute:
			if ecmascript.EqualsWhenUppercased(reactutil.GetJsxPropName(attr), name) {
				return attr
			}
		case ast.KindJsxSpreadAttribute:
			if ecmascript.EqualsWhenUppercased(name, "key") {
				continue
			}
			obj := spreadObjectLiteral(attr)
			if obj == nil || obj.Properties == nil {
				continue
			}
			for _, prop := range obj.Properties.Nodes {
				propName, ok := spreadObjectLiteralPropName(prop)
				if !ok {
					continue
				}
				if ecmascript.EqualsWhenUppercased(propName, name) {
					return prop
				}
			}
		}
	}
	return nil
}

// HasAnyJsxPropStrict mirrors jsx-ast-utils' `hasAnyProp` with default
// options (`spreadStrict: true`, `ignoreCase: true`). Returns true iff any
// of the given names is present as a DIRECT JsxAttribute (case-insensitive).
//
// Spread attributes — even literal ObjectLiteral spreads — are opaque under
// the strict default, so `<a {...{title: 'x'}} />` returns false here. This
// is the upstream-correct semantic for rules that explicitly use `hasProp`
// / `hasAnyProp` (e.g. anchor-has-content, hasAccessibleChild's fallback
// `dangerouslySetInnerHTML`/`children` lookup).
//
// Use this helper when porting upstream code that calls `hasProp` /
// `hasAnyProp`. Use FindAttributeByName instead when porting `getProp` /
// `getPropValue` / `getLiteralPropValue` call sites — those walk literal
// spreads.
func HasAnyJsxPropStrict(attrs []*ast.Node, names ...string) bool {
	for _, attr := range attrs {
		if attr.Kind != ast.KindJsxAttribute {
			// JsxSpreadAttribute is opaque under the strict default,
			// regardless of whether the spread argument is a literal
			// ObjectLiteralExpression.
			continue
		}
		propName := reactutil.GetJsxPropName(attr)
		for _, name := range names {
			if ecmascript.EqualsWhenUppercased(propName, name) {
				return true
			}
		}
	}
	return false
}

// AttributeInitializer returns the value-bearing child of an attribute-like
// node returned by FindAttributeByName. For a JsxAttribute this is its
// `Initializer` (StringLiteral or JsxExpression). For a PropertyAssignment
// inside a spread-object, it's the property's initializer. For a
// ShorthandPropertyAssignment (`{...{alt}}`), the value is the same Identifier
// node as the key — we return it so downstream extractors see "an identifier
// named alt", matching upstream's `propertyToJSXAttribute` synthesis where the
// shorthand value is the bound identifier. Returns nil for the boolean
// attribute form (`<img alt />`) where there is no initializer.
func AttributeInitializer(attr *ast.Node) *ast.Node {
	if attr == nil {
		return nil
	}
	switch attr.Kind {
	case ast.KindJsxAttribute:
		return attr.AsJsxAttribute().Initializer
	case ast.KindPropertyAssignment:
		return attr.AsPropertyAssignment().Initializer
	case ast.KindShorthandPropertyAssignment:
		return attr.AsShorthandPropertyAssignment().Name()
	case ast.KindMethodDeclaration, ast.KindGetAccessor, ast.KindSetAccessor:
		// In ESTree, object literal methods, getters, and setters are Property
		// nodes whose `.value` is a FunctionExpression. Returning the node
		// itself preserves non-nil initializer identity, and staticEval maps
		// these three kinds to jsFn (while literalPropValue maps them to jsNull).
		return attr
	}
	return nil
}

// AttributeIsBooleanForm reports the `<img alt />` form — a JsxAttribute with
// no initializer at all. PropertyAssignment shapes (from a spread-object
// match) always carry an initializer in legal source, so this returns false.
func AttributeIsBooleanForm(attr *ast.Node) bool {
	if attr == nil {
		return false
	}
	if attr.Kind != ast.KindJsxAttribute {
		return false
	}
	return attr.AsJsxAttribute().Initializer == nil
}

// LiteralStringValue returns the literal string value carried by an attribute
// initializer:
//
//   - direct StringLiteral (`attr="x"`)
//   - JsxExpression containing a StringLiteral (`attr={"x"}`)
//   - JsxExpression containing a NoSubstitutionTemplateLiteral (`attr={`x`}`)
//   - direct NoSubstitutionTemplateLiteral inside a property assignment
//   - PropertyAssignment / ShorthandPropertyAssignment from a literal-spread
//     match (the value is the bare expression — not wrapped in JsxExpression)
//
// Parentheses and TS assertion wrappers (`as`, `!`, `<T>`, `satisfies`) are
// transparently unwrapped on every layer — `attr={("x" as string)}` extracts
// "x", matching jsx-ast-utils' `extract`/`extractLiteral` walk past
// `TSAsExpression` / `TSNonNullExpression`.
//
// Returns ("", false) for every other shape — including JsxExpression with
// Identifier (`{undefined}`, `{someVar}`), TemplateExpression with
// substitutions, etc. This mirrors jsx-ast-utils' `getLiteralPropValue` for
// the string-typed cases the alt-text / role / type / title checks rely on.
func LiteralStringValue(attr *ast.Node) (string, bool) {
	// Direct attribute form `<attr="…">` — the underlying StringLiteral.Text
	// holds the raw `&…;`-encoded source. Decode via jsxtransforms so callers
	// see the same value @typescript-eslint / @babel's JSX parser would expose.
	if v, ok := directAttributeStringValue(attr); ok {
		return v, true
	}
	inner := attributeInnerExpression(attr)
	if inner == nil {
		return "", false
	}
	switch inner.Kind {
	case ast.KindStringLiteral:
		return inner.AsStringLiteral().Text, true
	case ast.KindNoSubstitutionTemplateLiteral:
		return rawTemplateLiteralText(inner), true
	}
	return "", false
}

// attributeInnerExpression returns the unwrapped value expression of an
// attribute, normalizing across:
//   - JsxAttribute with direct StringLiteral / Template (returns the literal)
//   - JsxAttribute with `{ … }` JsxExpression (returns the inner expression)
//   - PropertyAssignment from spread (returns the initializer expression)
//   - ShorthandPropertyAssignment from spread (returns the bound identifier)
//
// Only parentheses are stripped — TS assertion wrappers (`as`, `!`, `<T>`,
// `satisfies`) are LEFT IN PLACE so downstream extractors can decide whether
// to unwrap them. This matters because jsx-ast-utils' two extractors disagree
// on TS-wrapper handling:
//
//   - `extract()` / getPropValue: while-loops past TSAsExpression, returns
//     the inner value (so `{"x" as string}` → "x").
//   - `extractLiteral()` / getLiteralPropValue: maps TSAsExpression /
//     TSNonNullExpression / TypeCastExpression to noop → null (so
//     `{"x" as string}` → null).
//
// staticEval mirrors getPropValue and re-strips TS wrappers internally;
// literalPropValue mirrors getLiteralPropValue and DOES NOT.
//
// Returns nil for the boolean attribute form (`<img alt />`) and for
// `{ /* empty */ }` JsxExpression containers.
func attributeInnerExpression(attr *ast.Node) *ast.Node {
	init := AttributeInitializer(attr)
	if init == nil {
		return nil
	}
	if init.Kind == ast.KindJsxExpression {
		expr := init.AsJsxExpression().Expression
		if expr == nil {
			return nil
		}
		return ast.SkipOuterExpressions(expr, ast.OEKParentheses)
	}
	return ast.SkipOuterExpressions(init, ast.OEKParentheses)
}

// AttributeIsExplicitUndefined reports whether the attribute value is an
// explicit `undefined` reference — including TS type-assertion wrappers like
// `{undefined as any}` and `{<any>undefined}`, and literal-spread forms
// `{...{alt: undefined}}` where the initializer isn't wrapped in a
// JsxExpression. TS non-null assertions (`{undefined!}`) are intentionally NOT
// unwrapped because upstream jsx-ast-utils' `TSNonNullExpression` extractor
// stringifies them to `"undefined!"`. Mirrors jsx-ast-utils' Identifier
// extractor combined with its TSAsExpression unwrap loop.
func AttributeIsExplicitUndefined(attr *ast.Node) bool {
	inner := attributeInnerExpression(attr)
	if inner == nil {
		return false
	}
	// Strip parentheses and TS type assertions (`as` / `<T>`), matching
	// jsx-ast-utils' extract while-loop (while keeping TSNonNullExpression
	// opaque because upstream appends `!` to form `"undefined!"`).
	return utils.IsUndefinedIdentifier(ast.SkipOuterExpressions(inner, skipTransparent))
}

// AltAttributeIsValid encodes the alt-text validity rule for a present `alt`
// (or area / input alt) attribute:
//
//	(altValue && !isNullValued) || altValue === ""
//
// where `isNullValued` is the boolean-attribute form (`<img alt />`).
//
// Because alt-text never inspects the alt value beyond the truthy / empty
// distinction, we don't need a full jsx-ast-utils value extractor here — the
// AST shape alone is enough:
//
//   - boolean form (`<img alt />`)                       → invalid
//   - empty string literal (the empty-string forms)      → valid (decorative)
//   - string literal non-empty                           → valid
//   - JsxExpression with Identifier `undefined`           → invalid
//   - JsxExpression with a literal `false` / `null`       → invalid
//   - JsxExpression with `false || false`-style constant-falsy LogicalExpression → invalid
//   - any other JsxExpression (Identifier, CallExpression, MemberExpression,
//     ArrowFunction, TemplateExpression with substitutions, ConditionalExpression,
//     non-zero NumericLiteral, BigIntLiteral, …) → valid (potentially truthy)
//
// "Valid" here means the rule should NOT report `altValueError`. A nil
// attribute is considered invalid because the caller is supposed to check
// "altProp === undefined" before calling this.
//
// Implementation: the upstream check is literally
//
//	(altValue && !isNullValued) || altValue === ''
//
// where altValue is jsx-ast-utils' `getPropValue(altProp)`. Three things
// follow:
//
//  1. The boolean attribute form (`<img alt />`) has altValue === true and
//     isNullValued === true, so the LHS is false and the RHS is `true === ”`
//     (false) → invalid.
//  2. An empty-string altValue is valid via the RHS regardless of how it's
//     produced — `alt=""`, `alt={""}`, `alt={"" && x}`, `alt={x && ""}` all
//     reach `=== ”` and pass. truthy/falsy heuristics are NOT enough; we
//     must compute the actual static value via [staticEval].
//  3. Anything else uses the LHS — truthy after JS coercion.
func AltAttributeIsValid(attr *ast.Node) bool {
	if attr == nil || AttributeIsBooleanForm(attr) {
		return false
	}
	v := evalAttributePropValue(attr)
	if jsValueIsExactlyEmptyString(v) {
		return true // matches the `altValue === ''` branch
	}
	return jsTruthy_(v)
}

// PropStaticStringValue mirrors `getPropValue(prop)` for callers that need
// to compare against a specific string. Returns ("", false) if the prop's
// static value isn't a string (e.g. boolean, undefined, unknown, function).
//
// Use this for upstream call sites that pass `getPropValue(...) === "x"` —
// e.g. `input[type="image"]`'s type check, where upstream applies real JS
// `===` semantics (case-sensitive, against the coerced static value).
//
// Differs from LiteralStringValue: this one runs the full staticEval, so
// `type={"image" + ""}` (BinaryExpression) and `type={cond ? "image" :
// "text"}` (ConditionalExpression) get statically resolved when possible.
func PropStaticStringValue(attr *ast.Node) (string, bool) {
	v := evalAttributePropValue(attr)
	if isJsString(v) {
		return jsToString(v), true
	}
	return "", false
}

// PropStaticBoolValue mirrors `getPropValue(prop)` for callers that need to
// compare against a JS boolean. Returns (value, true) when the prop's static
// value is a JS boolean — including string literals "true" / "false" that
// jsxAstUtilsLiteralCoerce normalizes to booleans, and the boolean attribute
// form (`<div autoFocus />` → upstream's null-attribute-value path → true).
// Returns (false, false) for every other shape (undefined, null, numbers,
// non-coerced strings, identifiers, calls, etc.).
//
// Use this for upstream call sites that pass `getPropValue(...) === false`
// or `=== true` — e.g. `no-autofocus`'s `getPropValue(attribute) !== false`
// gate, where upstream applies real JS `===` semantics against the coerced
// static value.
//
// Differs from PropValueIsTruthy: that one returns the JS-truthiness of the
// extracted value (so `null`, `0`, `""` all return false). This one
// distinguishes "exactly the boolean false" from "a different falsy value"
// — required when the upstream check uses `===` rather than `!`.
func PropStaticBoolValue(attr *ast.Node) (bool, bool) {
	v := evalAttributePropValue(attr)
	if v.Kind == jvBool {
		return v.Bool, true
	}
	return false, false
}

// LiteralPropStringValue mirrors `getLiteralPropValue(prop)` filtered to the
// string-typed result. Returns ("", false) when the prop's literal-typed
// value isn't a string under jsx-ast-utils' LITERAL_TYPES rules:
//
//   - Boolean attribute form (`<input autocomplete />`, `<img alt />`) →
//     upstream returns boolean true, not a string → ("", false).
//   - Identifier (`<input autocomplete={x} />`, `<img alt={someAlt} />`) →
//     noop in LITERAL_TYPES → null → ("", false).
//   - LogicalExpression / ConditionalExpression / CallExpression /
//     MemberExpression / BinaryExpression — all noop in LITERAL_TYPES → null
//     → ("", false).
//   - String literals "true" / "false" coerce to booleans (NOT strings) →
//     ("", false).
//   - null literal returns the magic string "null" — upstream
//     LITERAL_TYPES.Literal special-case.
//   - TemplateExpression with substitutions becomes "head{Identifier}tail"
//     style placeholder strings — non-empty and matches upstream's
//     extractValueFromTemplateLiteral output exactly.
//
// Differs from LiteralStringValue (which only handles direct StringLiteral
// / NoSubstitutionTemplateLiteral) in two ways:
//  1. Routes through literalPropValue, which special-cases the `null`
//     literal to the string `"null"` (LITERAL_TYPES.Literal override).
//  2. Synthesizes a placeholder string for TemplateExpression with
//     substitutions (matches jsx-ast-utils' TemplateLiteral extractor).
//
// Used by rules whose upstream implementation calls `getLiteralPropValue` and
// gates on `typeof === 'string'` (autocomplete-valid, img-redundant-alt) —
// anything other than a literal-typed string makes the rule return early.
func LiteralPropStringValue(attr *ast.Node) (string, bool) {
	v := evalAttributeLiteralValue(attr)
	if v.Kind == jvString {
		return v.Str, true
	}
	return "", false
}

// LiteralPropExtractState classifies the result of jsx-ast-utils'
// `getLiteralPropValue(attr)` into four mutually exclusive buckets for rules
// that need to dispatch on the *kind* of value returned, not just its
// stringified form. Used by jsx-a11y/lang to distinguish:
//
//   - upstream `value === null`                  → ExtractUnresolvable → skip
//   - upstream `value === undefined`             → ExtractUndefined    → report
//   - upstream `typeof value === 'string'`        → ExtractString      → validate
//   - upstream value is neither null/undef/str   → ExtractOther        → report
//
// The Other bucket exists because language-tags' `tags.check(value)` THROWS
// when `value` is not a string (boolean, number, BigInt, etc.). Upstream
// jsx-a11y/lang relies on every non-null literal being a string, so a
// boolean / numeric `lang` crashes the lint run. We surface those as a
// normal report instead of crashing.
type LiteralPropExtractState int

const (
	// ExtractUnresolvable: upstream returns `null`. Examples:
	//   - Identifier non-undefined (`<x lang={foo} />`)
	//   - CallExpression / MemberExpression / OptionalCallExpression /
	//     ConditionalExpression / non-assignment BinaryExpression /
	//     LogicalExpression (LITERAL_TYPES has no entry → noop → null)
	//   - TSAsExpression / TSNonNullExpression / SatisfiesExpression /
	//     TypeAssertion (no LITERAL_TYPES entry; upstream and we both null)
	//   - Spread-only attribute whose spread argument is not an ObjectLiteral
	//   - Empty `{}` JsxExpression (tsgo synthesizes for malformed source;
	//     upstream's "type not in TYPES" path → null)
	ExtractUnresolvable LiteralPropExtractState = iota

	// ExtractUndefined: upstream returns the JavaScript value `undefined`.
	// Reachable only via the Identifier whose name is exactly `undefined`
	// (`<x lang={undefined} />`). Note that TS-wrapped variants like
	// `{undefined as any}` land in ExtractUnresolvable because LITERAL_TYPES
	// has no `TSAsExpression` entry.
	ExtractUndefined

	// ExtractString: upstream returns a string value. The string is in the
	// returned `str` argument. Includes:
	//   - StringLiteral whose value is NOT the case-insensitive "true" /
	//     "false" (those coerce to booleans via jsxAstUtilsLiteralCoerce)
	//   - NoSubstitutionTemplateLiteral (no case-coercion)
	//   - TemplateExpression — upstream synthesizes a placeholder string
	//     ("head{name}tail" / "head{TypeName}tail")
	//   - NullKeyword — upstream LITERAL_TYPES.Literal special-cases `null`
	//     to the string "null" (truthy in JS, but invalid as a BCP-47 tag)
	//   - BinaryExpression with an assignment operator — upstream's
	//     AssignmentExpression extractor synthesizes `${left} ${op} ${right}`
	ExtractString

	// ExtractOther: upstream returns a value that is neither null, undefined,
	// nor a string. Examples:
	//   - TrueKeyword / FalseKeyword (`<x lang={true} />`)
	//   - StringLiteral coerced to boolean (`<x lang="true" />`,
	//     `<x lang="FALSE" />` — jsxAstUtilsLiteralCoerce maps these to bools)
	//   - NumericLiteral, BigIntLiteral (`<x lang={1} />`, `<x lang={1n} />`)
	//   - Boolean attribute form (`<x lang />`) — upstream's extract
	//     null-attribute-value path returns boolean `true`
	//   - ArrayLiteralExpression — LITERAL_TYPES.ArrayExpression returns a
	//     filtered array (typeof "object", not string)
	//   - DeleteExpression — runtime boolean true
	ExtractOther
)

// LiteralPropExtract runs jsx-ast-utils' `getLiteralPropValue` (LITERAL_TYPES
// path) on the attribute value and returns the result plus a state tag — see
// LiteralPropExtractState for the four classifications.
//
// This is the FULL-classification companion of LiteralPropStringValue:
//   - LiteralPropStringValue collapses all non-string results into ("", false),
//     which is convenient for "validate when string, otherwise ignore" but
//     loses the distinction between "we don't know" (skip) and "we know it's
//     not a string" (often report).
//   - LiteralPropExtract preserves the four-way distinction so rules can
//     branch on each case explicitly.
//
// Returns ("", ExtractUnresolvable) when `attr` is nil — the caller is
// expected to test the attribute's existence first.
func LiteralPropExtract(attr *ast.Node) (string, LiteralPropExtractState) {
	if attr == nil {
		return "", ExtractUnresolvable
	}
	return classifyJsValueForExtract(evalAttributeLiteralValue(attr))
}

func classifyJsValueForExtract(v jsValue) (string, LiteralPropExtractState) {
	switch v.Kind {
	case jvString:
		return v.Str, ExtractString
	case jvUndef:
		return "", ExtractUndefined
	case jvNull, jvUnknown:
		return "", ExtractUnresolvable
	}
	return "", ExtractOther
}

// LiteralPropJSNumber mirrors `Number(getLiteralPropValue(prop))` — the
// literal-typed extraction routed through JS's ToNumber coercion. Used by
// rules whose upstream form is `getLiteralPropValue(prop) > N` /
// `getLiteralPropValue(prop) < N` (e.g. select's `size > 1` listbox
// heuristic, where `<select size="0x10" />` resolves to 16, not NaN).
//
// Behavior table (mirrors jsx-ast-utils' getLiteralPropValue then JS Number):
//
//	<X size />            → boolean-form → true → 1     → (1,  true)
//	<X size="" />         → ""  → Number("") = 0       → (0,  true)
//	<X size="3" />        → "3" → 3                    → (3,  true)
//	<X size=" 3 " />      → trim → "3" → 3             → (3,  true)
//	<X size="0x10" />     → 16  → Number("0x10") = 16  → (16, true)
//	<X size="0o10" />     → 8   → Number("0o10") = 8   → (8,  true)
//	<X size="0b10" />     → 2   → Number("0b10") = 2   → (2,  true)
//	<X size="1.5" />      → 1.5 → Number("1.5") = 1.5  → (1.5,true)
//	<X size="null" />     → NaN → Number("null") = NaN → (0,  false)
//	<X size={3} />        → 3                          → (3,  true)
//	<X size={1.5} />      → 1.5                        → (1.5,true)
//	<X size={null} />     → upstream literal "null"    → (0,  false)
//	<X size={undefined} />→ undef → Number(undef) NaN  → (0,  false)
//	<X size={true} />     → true → 1                   → (1,  true)
//	<X size={false} />    → false → 0                  → (0,  true)
//	<X size={someVar} />  → null → Number(null)=0 …    → (0,  false)*
//
// *Note: upstream actually returns `null` from LITERAL_TYPES.Identifier for
// non-`undefined` identifiers, and `Number(null) = 0`. But the upstream
// downstream `> N` comparison treats this null result as falsy via the
// preceding `size && getLiteralPropValue(size)` short-circuit — so the
// caller never reaches the `> N` for Identifier inputs. Returning
// (0, false) here matches the effective semantics (downstream "skip"
// branch) and avoids accidentally classifying `<select size={x} />` as
// listbox.
//
// Returns (0, false) for:
//   - nil attr
//   - empty `{}` JsxExpression
//   - any literal value that isn't directly numeric, boolean, a
//     number-coercible string, or a number-coercible array (Identifier
//     non-undefined, CallExpression, MemberExpression, Conditional, Logical,
//     Binary, ObjectLiteral, etc.)
func LiteralPropJSNumber(attr *ast.Node) (float64, bool) {
	if attr == nil {
		return 0, false
	}
	// Reuse the tabindex package-internal ToNumber engine — same JS
	// semantics (trim, hex/oct/bin, empty→0) without the integer-only
	// filter that step-1 `parseLiteralTabIndex*` would impose.
	return staticEvalToTabIndex(evalAttributeLiteralValue(attr))
}

// PropValueIsNullish mirrors the upstream `getPropValue(prop) == null` check
// (loose equality with `null`, true for both `null` and `undefined`). Used by
// rules that distinguish "no usable href" (absent prop, `prop={null}`,
// `prop={undefined}`) from "href provided" (anything else, including boolean
// `<a href />`, `prop={true}`, `prop={"foo"}`, `prop={someVar}`, calls,
// member access, etc.).
//
// Returns true when:
//   - `attr` is nil — `getProp` would have returned a missing prop, and
//     `getPropValue(undefined)` evaluates to `undefined`.
//   - the prop's value is an empty JsxExpression (`prop={}`) — tsgo accepts
//     this for error-recovery, but jsx-ast-utils' expressions extractor has
//     no entry for `JSXEmptyExpression` and falls through to its
//     `TYPES[type] === undefined → return null` path, which is `== null`.
//   - the prop's value statically resolves to `null` or `undefined`. This
//     covers `prop={null}`, `prop={undefined}`, and the `as`-wrapped
//     variant `prop={null as any}` (skipTransparent unwraps parens +
//     TSAsExpression per jsx-ast-utils' extract while-loop). Note that
//     the `!`-wrapped variant `prop={undefined!}` is NOT nullish — upstream's
//     `TSNonNullExpression` extractor stringifies it to `"undefined!"`
//     (a non-empty string, `!= null`), and staticEval mirrors that. See
//     the `case ast.KindNonNullExpression` arm.
//   - staticEval cannot resolve the expression at all (`jvUnknown`). This
//     mirrors jsx-ast-utils returning `null` for unrecognized expression
//     types via the same fallback path. Producing this state is rare in
//     practice (most "I don't know" arms in staticEval fall through to
//     jsNull explicitly); kept here for defensive parity.
//
// Returns false for:
//   - boolean form `<a prop />` — upstream maps the null-attribute-value to
//     boolean `true`, which is `!= null`.
//   - any non-nullish static value (string, number, boolean, function,
//     truthy synthesized strings for member access / calls, etc.).
func PropValueIsNullish(attr *ast.Node) bool {
	v := evalAttributePropValue(attr)
	return v.Kind == jvNull || v.Kind == jvUndef || v.Kind == jvUnknown
}

// PropValueIsTruthy mirrors `!!getPropValue(prop)` — the truthy classification
// of upstream's full TYPES extractor. Used by rules whose upstream form is
// `if (prop && getPropValue(prop)) ...` (e.g. no-access-key).
//
// Differs from LiteralPropTruthy (which uses the LITERAL_TYPES path):
//
//   - Identifier (other than `undefined`) here returns the identifier name as
//     a non-empty string → truthy. Under LiteralPropTruthy non-undefined
//     identifiers map to null → falsy.
//   - CallExpression / MemberExpression / Conditional / Logical / Binary
//     resolve via staticEval (truthy synthesis or genuine evaluation) here;
//     all noop → null (falsy) under LiteralPropTruthy.
//   - String literals "true" / "false" coerce to booleans on both paths;
//     `<div accessKey="false" />` is therefore falsy → not reported.
//
// Boolean attribute form (`<div accessKey />`) maps to upstream's
// null-attribute-value path → boolean `true` → truthy, matching
// jsx-ast-utils' getPropValue(`<div accessKey />`).
//
// Returns false when `attr` is nil — callers are expected to test for the
// attribute's existence first; a nil attr has no value to coerce.
func PropValueIsTruthy(attr *ast.Node) bool {
	return jsTruthy_(evalAttributePropValue(attr))
}

// PropValueIsTruthyString mirrors the upstream check
// `getPropValue(prop) && typeof getPropValue(prop) === 'string'`.
// Used by iframe-has-title — `if (title && typeof title === 'string') return;`
// — and by any future rule whose upstream form requires a non-empty string
// value (not merely truthy).
//
// Returns true iff the static value is a non-empty string. False for:
//   - nil attr
//   - boolean-attribute form (`<iframe title />` → upstream returns boolean
//     true → typeof "boolean")
//   - empty `{}` JsxExpression (upstream's "type not in TYPES" → null)
//   - explicitly empty string (`title=""`, `title={""}`, `title={“}`)
//   - non-string truthy shapes: Object / Array / New / RegExp / function
//     (Arrow / Function / Class) / Number / BigInt / Boolean / null /
//     undefined / typeof / void / delete / SequenceExpression
//
// Returns true for the upstream-string shapes — string-coerced via
// staticEval (Call / Member / JsxElement / JsxFragment / TaggedTemplate
// kinds are modeled as jvString so they classify as string here, matching
// upstream's synthesized-string output).
func PropValueIsTruthyString(attr *ast.Node) bool {
	v := evalAttributePropValue(attr)
	return v.Kind == jvExprString || (v.Kind == jvString && (v.Str != "" || v.Truncated))
}

// LiteralPropIsExactlyTrue mirrors upstream's `getLiteralPropValue(prop) === true`
// — strict boolean-true equality on the LITERAL_TYPES extraction. Differs from
// LiteralPropTruthy: only the actual boolean `true` matches, not the magic
// "null"/"undefined" strings or non-empty strings that LITERAL_TYPES happens
// to synthesize. Used by media-has-caption's `muted={true}` exemption check,
// where upstream gates on `mutedPropVal === true` and any other literal value
// (including `false`, `"true"`-coerced-from-string when not strict, `null`,
// numbers, identifiers) must NOT skip the rule.
//
// Behavior table (mirrors jsx-ast-utils' getLiteralPropValue then `=== true`):
//
//   - Boolean form `<X muted />`         → true (extractValue null-attr → true)
//   - `<X muted={true}>`                 → true
//   - `<X muted="true">`                 → true (jsxAstUtilsLiteralCoerce → bool)
//   - `<X muted={false}>`                → false
//   - `<X muted="false">`                → false (coerced to bool false)
//   - `<X muted="anything">`             → false (string ≠ bool true)
//   - `<X muted={null}>`                 → false ("null" string ≠ bool true)
//   - `<X muted={undefined}>`            → false (jvUndef)
//   - `<X muted={someVar}>`              → false (Identifier → null)
//   - `<X muted={1}>`                    → false (number ≠ bool true)
//   - `<X muted={cond ? true : false}>`  → false (Conditional noop → null)
//
// Returns false when `attr` is nil — callers should test for the attribute's
// existence first; a nil attr has no literal value to compare.
func LiteralPropIsExactlyTrue(attr *ast.Node) bool {
	v := evalAttributeLiteralValue(attr)
	return v.Kind == jvBool && v.Bool
}

// LiteralPropTruthy mirrors `!!getLiteralPropValue(prop)`. Returns true when
// the attribute's value is a JS-truthy *literal*. Crucial differences from
// PropStaticStringValue / staticEval-based truthiness:
//
//   - Identifier (other than `undefined`) → null → falsy. Upstream
//     LITERAL_TYPES.Identifier maps non-undefined identifiers to null
//     intentionally — runtime variables aren't statically literal.
//   - null literal → "null" string → truthy (special upstream behavior!).
//   - Most expression kinds (Call, Member, Conditional, Logical, Binary,
//     Unary, etc.) → null → falsy under LITERAL_TYPES noop.
//   - String literal goes through the same `"true"`/`"false"` boolean
//     coercion as PropValue.
//
// Used for `<object>` title and `isPresentationRole` role checks where
// upstream uses `getLiteralPropValue`.
func LiteralPropTruthy(attr *ast.Node) bool {
	return jsTruthy_(evalAttributeLiteralValue(attr))
}

// AriaLabelHasValue mirrors upstream's `ariaLabelHasValue`:
//
//	const value = getPropValue(prop);
//	if (value === undefined) return false;
//	if (typeof value === 'string' && value.length === 0) return false;
//	return true;
//
// Note that this is NOT a simple "truthy" check — `null`, `false`, `0` all
// return true here even though they are falsy in JS, because they are
// neither `undefined` nor empty string. This matters: e.g. `aria-label={null}`
// counts as "has value" per upstream.
//
// Returns false when `attr` is nil — callers should test for the attribute's
// existence first; a nil attr is "no value" by definition.
func AriaLabelHasValue(attr *ast.Node) bool {
	if attr == nil {
		return false
	}
	if !AttributeIsBooleanForm(attr) && attributeInnerExpression(attr) == nil {
		// `<img aria-label={} />` — empty JsxExpression. tsgo synthesizes
		// this only for malformed source; treat as no-value.
		return false
	}
	v := evalAttributePropValue(attr)
	if jsValueIsExactlyUndefined(v) {
		return false
	}
	if jsValueIsExactlyEmptyString(v) {
		return false
	}
	// jvUnknown defaults to "has value" because we don't know — same as
	// jsx-ast-utils returning a non-empty Identifier name string.
	return true
}

// ElementTypeSettings holds the `settings["jsx-a11y"]` fields consulted by
// [GetElementType]. The zero value represents no configured overrides, allowing
// [ElementTypeSettings.ElementType] to return the raw JSX tag name directly.
//
// `components` borrows the immutable map directly from `ctx.Settings` instead
// of copying it per file, so configured component maps incur zero per-file
// allocation even on non-JSX files.
type ElementTypeSettings struct {
	polymorphicPropName  string
	hasAllowList         bool
	polymorphicAllowList map[string]struct{}
	components           map[string]interface{}
}

type polymorphicAllowListKey struct{}

func buildPolymorphicAllowList(allowList []interface{}) map[string]struct{} {
	set := make(map[string]struct{}, len(allowList))
	for _, v := range allowList {
		if s, ok := v.(string); ok {
			set[s] = struct{}{}
		}
	}
	return set
}

// GetElementTypeSettings returns the `settings["jsx-a11y"]` element-type
// configuration for ctx. `components` is referenced directly without copying,
// so absent/component-only/no-allowList settings allocate 0 bytes and do not
// touch [rule.FileCache]. Only a non-empty `polymorphicAllowList` (when
// `polymorphicPropName` is set) is indexed into a lookup set and cached once
// per [rule.RuleEnvironment] via [rule.CachedByEnvironment] without observing
// Program.
func GetElementTypeSettings(ctx rule.RuleContext) ElementTypeSettings {
	a11y := getJsxA11ySettings(ctx.Settings)
	if len(a11y) == 0 {
		return ElementTypeSettings{}
	}
	polymorphicPropName, _ := a11y["polymorphicPropName"].(string)
	components, _ := a11y["components"].(map[string]interface{})
	if polymorphicPropName == "" && len(components) == 0 {
		return ElementTypeSettings{}
	}
	var hasAllowList bool
	var polymorphicAllowList map[string]struct{}
	if polymorphicPropName != "" {
		if allowList, ok := a11y["polymorphicAllowList"].([]interface{}); ok {
			hasAllowList = true
			if len(allowList) > 0 {
				if env := ctx.Environment(); env != nil && env.Settings != nil {
					polymorphicAllowList = rule.CachedByEnvironment(ctx, polymorphicAllowListKey{}, func() map[string]struct{} {
						if envA11y := getJsxA11ySettings(env.Settings); len(envA11y) > 0 {
							if envAllowList, ok := envA11y["polymorphicAllowList"].([]interface{}); ok && len(envAllowList) > 0 {
								return buildPolymorphicAllowList(envAllowList)
							}
						}
						return nil
					})
				} else {
					polymorphicAllowList = buildPolymorphicAllowList(allowList)
				}
			}
		}
	}
	return ElementTypeSettings{
		polymorphicPropName:  polymorphicPropName,
		hasAllowList:         hasAllowList,
		polymorphicAllowList: polymorphicAllowList,
		components:           components,
	}
}

// ElementType resolves the effective HTML element name for a JSX opening
// element using the pre-parsed settings, mirroring [GetElementType].
func (s ElementTypeSettings) ElementType(node *ast.Node) string {
	rawType := reactutil.GetJsxElementTypeString(node)
	if s.polymorphicPropName == "" && len(s.components) == 0 {
		return rawType
	}
	if s.polymorphicPropName != "" {
		allowed := !s.hasAllowList
		if s.hasAllowList {
			_, allowed = s.polymorphicAllowList[rawType]
		}
		if allowed {
			attrs := reactutil.GetJsxElementAttributes(node)
			propAttr := FindAttributeByName(attrs, s.polymorphicPropName)
			if polyValue, ok := polymorphicPropValue(propAttr); ok {
				rawType = polyValue
			}
		}
	}
	if len(s.components) > 0 {
		if mapped, ok := s.components[rawType].(string); ok {
			rawType = mapped
		}
	}
	return rawType
}

// GetElementType resolves the effective HTML element name for a JSX opening
// element, mirroring eslint-plugin-jsx-a11y's `getElementType(context)(node)`.
//
// Steps, in order:
//  1. Take the raw JSX tag-name string (`<Foo>` → "Foo", `<svg:path>` →
//     "svg:path", `<Foo.Bar>` → "Foo.Bar").
//  2. If `settings['jsx-a11y'].polymorphicPropName` is set, extract the
//     polymorphic prop's value via `getLiteralPropValue` semantics. Replace
//     rawType only when the value is truthy AND (no allow-list OR rawType
//     is in the allow-list). Non-string truthy values (number / boolean /
//     `null` literal which upstream maps to the "null" string) are
//     stringified — they typically won't match any element in
//     typesToValidate, mirroring upstream's behavior of replacing rawType
//     with a non-string then failing the Set.has() check.
//  3. If `settings['jsx-a11y'].components` is configured AND has rawType as
//     a key, replace rawType with the mapped value.
//
// Returns "" when the tag has no resolvable string form (e.g. computed
// member expressions, which aren't legal JSX anyway).
func GetElementType(node *ast.Node, settings map[string]interface{}) string {
	a11y := getJsxA11ySettings(settings)
	rawType := reactutil.GetJsxElementTypeString(node)
	polymorphicPropName, _ := a11y["polymorphicPropName"].(string)
	if polymorphicPropName != "" {
		attrs := reactutil.GetJsxElementAttributes(node)
		propAttr := FindAttributeByName(attrs, polymorphicPropName)
		if polyValue, ok := polymorphicPropValue(propAttr); ok {
			if allowList, ok := a11y["polymorphicAllowList"].([]interface{}); ok {
				for _, v := range allowList {
					if s, ok := v.(string); ok && s == rawType {
						rawType = polyValue
						break
					}
				}
			} else {
				rawType = polyValue
			}
		}
	}
	if components, ok := a11y["components"].(map[string]interface{}); ok {
		if mapped, ok := components[rawType].(string); ok {
			rawType = mapped
		}
	}
	return rawType
}

// polymorphicPropValue extracts the polymorphic-prop value via upstream's
// `getLiteralPropValue` semantics. Returns the truthy stringified value and
// `true` when the prop is set and resolves to a truthy literal; `("", false)`
// otherwise. For non-string truthy literals (number, bool, null), returns
// their JS String() coercion — these stringified forms ("123", "true",
// "null") generally aren't valid HTML element names and won't match
// typesToValidate, mirroring upstream's behavior where rawType becomes a
// non-string and the Set.has() check fails.
func polymorphicPropValue(propAttr *ast.Node) (string, bool) {
	if propAttr == nil {
		return "", false
	}
	v := evalAttributeLiteralValue(propAttr)
	if !jsTruthy_(v) {
		return "", false
	}
	if v.Kind == jvString {
		return v.Str, true
	}
	if v.Kind == jvArray {
		// Upstream `getElementType` replaces rawType with the JS Array object
		// (typeof "object", never matching any HTML tag name or components key).
		// Avoid materializing via jsToString, which would turn `["img"]` into
		// `"img"` and trigger false positives in rules like alt-text.
		return "[object Array]", true
	}
	return jsToString(v), true
}

// IsPresentationRole mirrors upstream `isPresentationRole`:
//
//	const role = getLiteralPropValue(getProp(attributes, 'role'));
//	return ['presentation', 'none'].indexOf(role) > -1;
//
// Routes through LiteralPropStringValue (= getLiteralPropValue / LITERAL_TYPES),
// not LiteralStringValue, so that TemplateExpression with substitutions whose
// quasis + extracted substitution values concatenate to the literal strings
// "presentation" / "none" are recognized — e.g. “role={`presentation${”}`}“.
// Non-literal `role` expressions (Identifier, CallExpression, …) and absent
// `role` attributes return false.
func IsPresentationRole(attrs []*ast.Node) bool {
	roleAttr := FindAttributeByName(attrs, "role")
	if roleAttr == nil {
		return false
	}
	value, ok := LiteralPropStringValue(roleAttr)
	if !ok {
		return false
	}
	return value == "presentation" || value == "none"
}

// JsxAccessibleChildRoot returns the JSX root node to feed into
// HasAccessibleChild, mirroring upstream's `node.parent` access on a
// JSXOpeningElement.
//
// In ESTree, every JSXOpeningElement (paired or self-closing) is wrapped
// in a JSXElement that owns the children list, so upstream rules write
// `hasAccessibleChild(node.parent, …)` regardless of form. tsgo splits
// the two forms: paired `<a>x</a>` produces a KindJsxElement that
// contains a KindJsxOpeningElement, while self-closing `<a />` is a
// top-level KindJsxSelfClosingElement with no wrapper. To present the
// same "children + opening attributes" surface to HasAccessibleChild
// regardless of form, we return:
//
//   - the parent KindJsxElement when the listener fired on a
//     KindJsxOpeningElement (paired form)
//   - the node itself otherwise (self-closing form, where the node is a
//     KindJsxSelfClosingElement and HasAccessibleChild handles it via
//     its dedicated arm)
//
// Use this exactly once per listener invocation, before calling
// HasAccessibleChild. Without this normalization, a listener that fires
// on KindJsxOpeningElement would pass the opening element directly,
// which HasAccessibleChild's switch handles by falling to default-false
// — silently misreporting paired forms.
func JsxAccessibleChildRoot(node *ast.Node) *ast.Node {
	if node.Kind == ast.KindJsxOpeningElement && node.Parent != nil &&
		node.Parent.Kind == ast.KindJsxElement {
		return node.Parent
	}
	return node
}

// HasAccessibleChild reports whether a JSX element provides a text
// alternative for assistive technology via children or the
// `dangerouslySetInnerHTML` / `children` attribute fallback. Mirrors
// upstream's `hasAccessibleChild(node.parent, elementType)`.
//
// `node` is the JSX element root — either a JsxElement (which carries both
// children and an opening element) or a JsxSelfClosingElement (which has
// only attributes). For other shapes (or nil), returns false.
//
// The check returns true when ANY of these hold:
//   - a non-empty JsxText / JsxTextAllWhiteSpaces child (`<object>Foo</object>`)
//   - a string-literal child (matches upstream's `case 'Literal'`)
//   - a JsxElement / JsxSelfClosingElement child whose tag is not hidden from
//     screen readers (`aria-hidden`, `<input type="hidden">`)
//   - a JsxExpression child whose payload is anything other than `{undefined}`
//   - the opening element declares a `dangerouslySetInnerHTML` or `children`
//     attribute (matches upstream's `hasAnyProp` fallback)
//
// JsxFragment children are NOT counted as accessible — upstream's switch has
// no `case 'JSXFragment'`, so they fall to the `default: return false`
// branch. `<object><>x</></object>` is therefore reported invalid even
// though the fragment contains text, matching upstream.
//
// `getElementType` is the per-context resolver — pass a closure that calls
// GetElementType with `ctx.Settings` already bound. Mirrors upstream's
// `hasAccessibleChild(node, elementType)` curry shape.
func HasAccessibleChild(node *ast.Node, getElementType func(*ast.Node) string) bool {
	if node == nil {
		return false
	}
	var children []*ast.Node
	var openingAttrs []*ast.Node
	switch node.Kind {
	case ast.KindJsxElement:
		jsx := node.AsJsxElement()
		if jsx.Children != nil {
			children = jsx.Children.Nodes
		}
		openingAttrs = reactutil.GetJsxElementAttributes(jsx.OpeningElement)
	case ast.KindJsxSelfClosingElement:
		// No children possible; the opening attributes are on the node
		// itself. Upstream's hasAccessibleChild walks `JSXElement.children`
		// (empty for self-closing) then falls back to
		// `node.openingElement.attributes` — same effect.
		openingAttrs = reactutil.GetJsxElementAttributes(node)
	default:
		return false
	}
	for _, child := range children {
		switch child.Kind {
		case ast.KindJsxText, ast.KindJsxTextAllWhiteSpaces:
			// Upstream's hasAccessibleChild uses `!!child.value` — any
			// non-empty text counts. tsgo splits JsxText into two kinds
			// (regular vs whitespace-only); both carry the raw text on
			// `.Text` and we check both for parity.
			if child.AsJsxText().Text != "" {
				return true
			}
		case ast.KindStringLiteral:
			// Bare string literals as children are uncommon, but mirror
			// upstream's `case 'Literal'`.
			if child.AsStringLiteral().Text != "" {
				return true
			}
		case ast.KindJsxElement:
			// Inspect the OPENING element of the paired JsxElement — that's
			// where the tag name and `aria-hidden` / `type="hidden"` live.
			// Matches upstream's `elementType(child.openingElement)` and
			// `child.openingElement.attributes`.
			opening := child.AsJsxElement().OpeningElement
			if opening != nil && !IsHiddenFromScreenReader(opening, getElementType) {
				return true
			}
		case ast.KindJsxSelfClosingElement:
			if !IsHiddenFromScreenReader(child, getElementType) {
				return true
			}
		case ast.KindJsxExpression:
			jsxExpr := child.AsJsxExpression()
			if jsxExpr.DotDotDotToken != nil {
				// JSXSpreadChild (`{...children}`) — upstream's switch only
				// handles JSXExpressionContainer, so JSXSpreadChild falls
				// through to `default: return false`.
				continue
			}
			expr := jsxExpr.Expression
			if expr == nil {
				// `{}` and `{/* comment */}` — tsgo emits a JsxExpression
				// with no Expression. ESTree, by contrast, emits a
				// `JSXExpressionContainer` whose `expression` is a
				// `JSXEmptyExpression` node. Upstream's switch only
				// special-cases `child.expression.type === 'Identifier'`;
				// `JSXEmptyExpression` is NOT an Identifier, so it falls
				// through to the `return true` arm. Mirror that —
				// empty-container children count as accessible content.
				return true
			}
			// Upstream's switch checks `child.expression.type === 'Identifier'`
			// DIRECTLY without unwrapping. In typescript-eslint's AST, TS
			// wrappers (`as` / `!` / `satisfies` / `<T>x`) are exposed as
			// their own AST nodes whose `.type` is not 'Identifier' — so
			// they fall through to `return true` (= accessible). Parens are
			// auto-flattened by ESTree's parser, so `<a>{(undefined)}</a>`
			// is reported but `<a>{undefined as any}</a>` is not. Mirror
			// that by stripping parens only (NOT TS assertion wrappers).
			inner := ast.SkipParentheses(expr)
			if utils.IsUndefinedIdentifier(inner) {
				continue
			}
			return true
		}
	}
	// Fallback: opening element declares dangerouslySetInnerHTML or children.
	// Upstream calls `hasAnyProp(attrs, ['dangerouslySetInnerHTML', 'children'])`
	// — `hasAnyProp`'s default `spreadStrict: true` makes every spread
	// (literal or not) opaque, so we use HasAnyJsxPropStrict here. Walking
	// literal spreads via FindAttributeByName would diverge from upstream
	// for `<a {...{children: 'x'}} />`-style synthetic shapes.
	if HasAnyJsxPropStrict(openingAttrs, "dangerouslySetInnerHTML", "children") {
		return true
	}
	return false
}

// IsHiddenFromScreenReader mirrors upstream's `isHiddenFromScreenReader`:
//
//	if (type.toUpperCase() === 'INPUT') {
//	  const hidden = getLiteralPropValue(getProp(attrs, 'type'));
//	  if (hidden && hidden.toUpperCase() === 'HIDDEN') return true;
//	}
//	const ariaHidden = getPropValue(getProp(attrs, 'aria-hidden'));
//	return ariaHidden === true;
//
// Note the asymmetry: `type` uses getLiteralPropValue (literal-only),
// `aria-hidden` uses getPropValue (full static eval) and compares with
// JS `===` to boolean true. We mirror both — staticEval/literalPropValue
// handle the wrapper unwrapping and "true"/"false" string normalization
// transparently, so e.g. `aria-hidden="true"` and `aria-hidden={cond ? true : false}`
// both classify correctly.
//
// `child` is the JsxOpeningElement / JsxSelfClosingElement to inspect;
// `getElementType` is the per-context resolver (use a closure that calls
// GetElementType with `ctx.Settings` already bound). This is a thin
// convenience wrapper around [IsHiddenFromScreenReaderFromTagAttrs] —
// callers that already have the element type and attribute list resolved
// (e.g. rules that apply a filter/mask to attributes before classification
// and need downstream helpers to observe the same filtered list) should
// use the attrs variant directly.
func IsHiddenFromScreenReader(child *ast.Node, getElementType func(*ast.Node) string) bool {
	return IsHiddenFromScreenReaderFromTagAttrs(
		getElementType(child),
		reactutil.GetJsxElementAttributes(child),
	)
}

// IsHiddenFromScreenReaderFromTagAttrs is the attrs-based variant of
// [IsHiddenFromScreenReader]. Semantics are identical — see that function's
// doc for the upstream mapping. Use this when the caller has already
// computed the effective element type (via [GetElementType]) AND when the
// caller's attribute list may have been filtered/masked relative to the
// node's raw attributes (e.g. the per-element allow-list in
// `no-noninteractive-element-interactions`'s `config[type]` filter).
// Upstream's `isHiddenFromScreenReader(type, attributes)` takes both
// arguments by value, so passing the filtered list mirrors upstream
// byte-for-byte.
func IsHiddenFromScreenReaderFromTagAttrs(elementType string, attrs []*ast.Node) bool {
	if ecmascript.EqualsWhenUppercased(elementType, "input") {
		if typeAttr := FindAttributeByName(attrs, "type"); typeAttr != nil {
			v := evalAttributeLiteralValue(typeAttr)
			if v.Kind == jvString && ecmascript.EqualsWhenUppercased(v.Str, "hidden") {
				return true
			}
		}
	}
	return IsAriaHiddenTrue(attrs)
}

// IsAriaHiddenTrue mirrors upstream's
//
//	getPropValue(getProp(attrs, 'aria-hidden')) === true
//
// — the bare aria-hidden truthiness check shared by `isHiddenFromScreenReader`
// and `no-aria-hidden-on-focusable`. Returns true iff the JSX attribute
// `aria-hidden` resolves to JS boolean true via jsx-ast-utils' extractValue.
//
// The five matching shapes:
//   - boolean form (`<div aria-hidden />`) — extractValue's null-attribute-value
//     path → true
//   - direct StringLiteral "true" / "True" / etc. — case-insensitive
//     jsxAstUtilsLiteralCoerce coerces to boolean true (entity-decoded first
//     so `<div aria-hidden="&#116;rue">` matches)
//   - JsxExpression with literal `true` (`<div aria-hidden={true} />`)
//   - JsxExpression with string literal "true" — same case-insensitive coerce
//   - Any expression that staticEval resolves to boolean true (e.g.
//     `<div aria-hidden={cond ? true : false} />` when `cond` is statically
//     truthy)
//
// Every other shape — `aria-hidden="false"`, `aria-hidden={someVar}`, numeric
// / null / undefined values, expressions staticEval cannot resolve — returns
// false. This is upstream's `=== true` (strict) check, not a truthy test.
func IsAriaHiddenTrue(attrs []*ast.Node) bool {
	ariaHidden := FindAttributeByName(attrs, "aria-hidden")
	b, ok := PropStaticBoolValue(ariaHidden)
	return ok && b
}

func getJsxA11ySettings(settings map[string]interface{}) map[string]interface{} {
	if settings == nil {
		return nil
	}
	m, _ := settings["jsx-a11y"].(map[string]interface{})
	return m
}
