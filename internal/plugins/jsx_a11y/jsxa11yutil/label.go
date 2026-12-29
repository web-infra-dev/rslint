package jsxa11yutil

import (
	"unicode/utf8"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	jsxtx "github.com/microsoft/TypeScript/tsc/shim/transformers/jsxtransforms"
	"github.com/web-infra-dev/rslint/internal/plugins/react/reactutil"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
	"github.com/web-infra-dev/rslint/internal/utils/minimatch3"
)

// OpeningElementOf returns the focal "opening element" used for label-prop
// inspection and reporting, plus that element's attribute list.
//
// In ESTree, every paired JSXElement and every self-closing JSXElement
// (`<X />`) exposes a `node.openingElement`. tsgo splits these into two
// distinct kinds:
//
//   - KindJsxElement carries a nested KindJsxOpeningElement that owns the
//     tag name and attributes; `node` itself owns the children list.
//   - KindJsxSelfClosingElement carries the tag name and attributes
//     directly on the node — there is no nested opening element.
//
// To present the same "opening element + attributes" surface regardless
// of form, this helper returns:
//
//   - For KindJsxElement: the inner KindJsxOpeningElement and its
//     attribute list.
//   - For KindJsxSelfClosingElement: the node itself (it plays both
//     roles) and its attribute list.
//   - For any other kind (or nil): (nil, nil).
//
// Callers that report diagnostics on the opening element should use the
// first return value as `ReportNode` target; callers that inspect props
// should use the second.
func OpeningElementOf(node *ast.Node) (*ast.Node, []*ast.Node) {
	if node == nil {
		return nil, nil
	}
	switch node.Kind {
	case ast.KindJsxElement:
		opening := node.AsJsxElement().OpeningElement
		if opening == nil {
			return nil, nil
		}
		return opening, reactutil.GetJsxElementAttributes(opening)
	case ast.KindJsxSelfClosingElement:
		return node, reactutil.GetJsxElementAttributes(node)
	}
	return nil, nil
}

// JsxElementHasNoChildren reports whether a JSX-element-like node has zero
// children. Self-closing elements always satisfy this; paired elements
// inspect their Children list.
//
// Mirrors upstream's `node.children.length === 0` check used inside
// `mayHaveAccessibleLabel`'s empty-React-component fallback. Self-closing
// elements (`<Foo />`) match this branch upstream because ESTree models
// them as JSXElement with `selfClosing: true` and empty `children`.
func JsxElementHasNoChildren(node *ast.Node) bool {
	if node == nil {
		return false
	}
	switch node.Kind {
	case ast.KindJsxElement:
		j := node.AsJsxElement()
		return j.Children == nil || len(j.Children.Nodes) == 0
	case ast.KindJsxSelfClosingElement:
		return true
	}
	return false
}

// IsReactComponentName mirrors upstream's
//
//	name.length > 0 && name[0] === name[0].toUpperCase()
//
// so the comparison runs through the port of String.prototype.toUpperCase
// rather than Go's single-character mapping. The two part company on a
// character whose uppercase runs to several characters — `ß` uppercases to
// `SS`, which is not `ß`, so a tag named `ßar` is not a component — and on the
// characters Node knows a case for and Go's tables do not.
//
//   - Uppercase letters, digits, `$`, `_` and other symbols are their own
//     uppercase → React component (matches JS).
//   - Lowercase letters are not, `é` and `à` among them → not a React
//     component (matches JS's `'é'.toUpperCase() === 'É'`).
//   - Characters with no case at all, CJK and emoji among them, are their own
//     uppercase → React component (matches JS).
//
// The first character is read as a rune rather than a byte: a byte-level check
// would wrongly classify `é` as a component, since the leading UTF-8 byte
// (0xC3) is outside `'a'..'z'`.
//
// Locale-sensitive Turkish dotted I (`'İ'` ↔ `'i'`): the port and JS's default
// toUpperCase both use the locale-independent mapping, so behavior aligns.
func IsReactComponentName(name string) bool {
	if name == "" {
		return false
	}
	r, size := utf8.DecodeRuneInString(name)
	if r > 0xFFFF {
		// Upstream reads one UTF-16 code unit, and a lone surrogate is its own
		// uppercase, so a character outside the BMP passes.
		return true
	}
	first := name[:size]
	return ecmascript.StringToUpperCase(first) == first
}

// CompileMinimatchPatterns compiles component-name patterns once for a rule,
// bounding cached state via minimatch3.CompileGlob.
func CompileMinimatchPatterns(patterns []string) []minimatch3.CompiledGlob {
	matchers := make([]minimatch3.CompiledGlob, 0, len(patterns))
	for _, pattern := range patterns {
		matchers = append(matchers, minimatch3.CompileGlob(pattern, minimatch3.Options{}))
	}
	return matchers
}

// AnyMinimatch mirrors patterns.some((p) => minimatch(name, p)).
func AnyMinimatch(name string, patterns []minimatch3.CompiledGlob, cache *minimatch3.GlobMatcherCache) bool {
	for _, pattern := range patterns {
		if cache.Match(pattern, name) {
			return true
		}
	}
	return false
}

// HasLabellingProp mirrors upstream's `hasLabellingProp(openingElement,
// additionalLabellingProps)`:
//
//	const labellingProps = ['alt', 'aria-label', 'aria-labelledby',
//	                       ...additionalLabellingProps];
//	return openingElement.attributes.some((attribute) => {
//	  if (attribute.type !== 'JSXAttribute') return true;  // spread → opaque
//	  if (labellingProps.includes(propName(attribute))
//	      && !!tryTrim(getPropValue(attribute))) return true;
//	  return false;
//	});
//
// Key semantics preserved:
//
//   - Spread attributes (`{...props}` and literal-resolvable variants like
//     `{...{title: 'x'}}`) ALWAYS count as labelling, regardless of
//     content. Upstream's first conditional short-circuits the entire
//     `some()` to true when any attribute isn't a JSXAttribute.
//   - The prop-name match is CASE-SENSITIVE — `includes()` uses `===`. So
//     `<X ALT="x" />` does not match `alt`. Upstream's `propName(attribute)`
//     returns the attribute's name verbatim (no casing).
//   - The value check is `tryTrim(getPropValue(attribute))` truthy — for
//     string values this is "non-empty after trim"; for non-string values
//     (boolean true from the boolean attribute form, numeric, synthesized
//     non-empty strings from Identifier / Call / Member) it's the raw
//     truthy check.
//
// Used by `control-has-associated-label`, `label-has-associated-control`,
// and any future a11y rule whose upstream form calls `hasLabellingProp`.
func HasLabellingProp(openingAttrs []*ast.Node, additionalLabellingProps []string) bool {
	for _, attr := range openingAttrs {
		// Spread (JsxSpreadAttribute) — upstream's "type !== 'JSXAttribute'"
		// arm returns true unconditionally. Even literal-resolvable spreads
		// (`{...{title: 'x'}}`) count, because upstream's `hasLabellingProp`
		// short-circuits before inspecting the spread's contents.
		if attr.Kind == ast.KindJsxSpreadAttribute {
			return true
		}
		if attr.Kind != ast.KindJsxAttribute {
			continue
		}
		name := reactutil.GetJsxPropName(attr)
		if !isLabellingPropName(name, additionalLabellingProps) {
			continue
		}
		if labellingValueIsPresent(attr) {
			return true
		}
	}
	return false
}

// isLabellingPropName performs the case-sensitive `===` check against the
// labelling-prop names. The base set is the upstream-fixed
// `['alt', 'aria-label', 'aria-labelledby']`; `additional` carries the
// user-configured `labelAttributes`.
func isLabellingPropName(name string, additional []string) bool {
	if name == "alt" || name == "aria-label" || name == "aria-labelledby" {
		return true
	}
	for _, n := range additional {
		if name == n {
			return true
		}
	}
	return false
}

// labellingValueIsPresent mirrors upstream's `!!tryTrim(getPropValue(attr))`.
//
// `tryTrim` only trims strings — non-string values pass through unchanged,
// so the final `!!` applies the JS truthiness rule. We split the
// implementation into two paths:
//
//  1. Boolean-attribute form (`<X aria-label />`) — upstream's `extractValue`
//     null-attribute-value path returns boolean `true`; `tryTrim(true)` is
//     `true`; `!!true` → true.
//  2. JsxExpression / direct-string-literal value — attempt to extract as a
//     string via `PropStaticStringValue`. When that succeeds the value
//     IS a string, and we apply the trim. When it fails (the value is a
//     non-string: boolean false/true, number, null, undefined, etc.), fall
//     back to `PropValueIsTruthy` which encodes upstream's full `getPropValue`
//     truthiness.
//
// Examples covered:
//   - `aria-label="Save"`     → "Save"  → trim → "Save"  → truthy → true
//   - `aria-label=""`         → ""      → trim → ""       → falsy  → false
//   - `aria-label="  "`       → "  "    → trim → ""       → falsy  → false
//   - `aria-label={"x"}`      → "x"     → truthy → true
//   - `aria-label={"  "}`     → "  "    → trim → ""       → falsy  → false
//   - `aria-label`            → boolean true (boolean form)          → true
//   - `aria-label={someVar}`  → Identifier → staticEval → "someVar"  → true
//   - `aria-label={true}`     → boolean true                         → true
//   - `aria-label={false}`    → boolean false → falsy                → false
//   - `aria-label={null}`     → null → falsy                         → false
//   - `aria-label={undefined}`→ undefined → falsy                    → false
func labellingValueIsPresent(attr *ast.Node) bool {
	if AttributeIsBooleanForm(attr) {
		return true
	}
	v := evalAttributePropValue(attr)
	if v.Kind == jvExprString {
		// Synthesized expression strings (`obj.prop`, `fn()`, `<X />`) always
		// contain non-whitespace syntax tokens, so tryTrim is non-empty.
		return true
	}
	if v.Kind == jvString {
		if ecmascript.StringTrim(v.Str) != "" {
			return true
		}
		if v.Truncated {
			return exprHasNonWhitespaceText(attributeInnerExpression(attr), 0, false)
		}
		return false
	}
	return jsTruthy_(v)
}

// exprHasNonWhitespaceText lazily inspects an expression whose staticEval
// stringified output was truncated with a whitespace-only prefix (e.g.
// `" ".repeat(4096) + "Save"`), avoiding unbounded string allocation while
// distinguishing trailing visible text from whitespace-only strings.
// When inStringConcat is true, non-string scalars (`0`, `false`, `null`,
// `undefined`) stringify to non-whitespace strings (`"0"`, `"false"`, etc.).
func exprHasNonWhitespaceText(node *ast.Node, depth int, inStringConcat bool) bool {
	if node == nil || depth > maxStaticEvalDepth {
		return true
	}
	if depth == 0 {
		node = ast.SkipOuterExpressions(node, skipTransparent)
	} else {
		node = ast.SkipOuterExpressions(node, skipTransparent|ast.OEKNonNullAssertions|ast.OEKSatisfies)
	}
	switch node.Kind {
	case ast.KindStringLiteral:
		return ecmascript.StringTrim(node.AsStringLiteral().Text) != ""
	case ast.KindNoSubstitutionTemplateLiteral:
		return ecmascript.StringTrim(rawTemplateLiteralText(node)) != ""
	case ast.KindTemplateExpression:
		return ecmascript.StringTrim(staticEvalTemplate(node.AsTemplateExpression()).Str) != ""
	case ast.KindTaggedTemplateExpression:
		tt := node.AsTaggedTemplateExpression()
		if tt == nil || tt.Template == nil {
			return false
		}
		return exprHasNonWhitespaceText(tt.Template, depth+1, inStringConcat)
	case ast.KindNonNullExpression:
		// At depth == 0, TSNonNullExpression always appends `!` (non-whitespace).
		return true
	case ast.KindCallExpression,
		ast.KindPropertyAccessExpression,
		ast.KindElementAccessExpression,
		ast.KindJsxElement,
		ast.KindJsxSelfClosingElement,
		ast.KindJsxFragment:
		return true
	case ast.KindConditionalExpression:
		ce := node.AsConditionalExpression()
		if jsTruthy_(staticEvalDepth(ce.Condition, depth+1, false)) {
			return exprHasNonWhitespaceText(ce.WhenTrue, depth+1, inStringConcat)
		}
		return exprHasNonWhitespaceText(ce.WhenFalse, depth+1, inStringConcat)
	case ast.KindBinaryExpression:
		bin := node.AsBinaryExpression()
		if bin == nil || bin.OperatorToken == nil {
			return true
		}
		op := bin.OperatorToken.Kind
		switch op {
		case ast.KindBarBarToken:
			left := staticEvalDepth(bin.Left, depth+1, false)
			if jsTruthy_(left) {
				return exprHasNonWhitespaceText(bin.Left, depth+1, inStringConcat)
			}
			return exprHasNonWhitespaceText(bin.Right, depth+1, inStringConcat)
		case ast.KindAmpersandAmpersandToken:
			left := staticEvalDepth(bin.Left, depth+1, false)
			if !jsTruthy_(left) {
				return exprHasNonWhitespaceText(bin.Left, depth+1, inStringConcat)
			}
			return exprHasNonWhitespaceText(bin.Right, depth+1, inStringConcat)
		case ast.KindQuestionQuestionToken:
			left := staticEvalDepth(bin.Left, depth+1, false)
			if left.Kind == jvNull || left.Kind == jvUndef {
				return exprHasNonWhitespaceText(bin.Right, depth+1, inStringConcat)
			}
			return exprHasNonWhitespaceText(bin.Left, depth+1, inStringConcat)
		case ast.KindPlusToken:
			return exprHasNonWhitespaceText(bin.Left, depth+1, true) || exprHasNonWhitespaceText(bin.Right, depth+1, true)
		}
		if _, isAssign := assignmentOperatorText(op); isAssign {
			return true
		}
	case ast.KindArrayLiteralExpression:
		arr := node.AsArrayLiteralExpression()
		if arr == nil || arr.Elements == nil || len(arr.Elements.Nodes) == 0 {
			return false
		}
		if len(arr.Elements.Nodes) > 1 {
			// Multi-element array joins with `,` (non-whitespace).
			return true
		}
		el := arr.Elements.Nodes[0]
		if el == nil || el.Kind == ast.KindOmittedExpression {
			return false
		}
		ev := staticEvalDepth(el, depth+1, false)
		if ev.Kind == jvNull || ev.Kind == jvUndef {
			return false
		}
		return exprHasNonWhitespaceText(el, depth+1, true)
	}
	v := staticEvalDepth(node, depth, false)
	if v.Kind == jvString {
		return ecmascript.StringTrim(v.Str) != ""
	}
	if v.Kind == jvExprString {
		return true
	}
	if inStringConcat {
		// Non-string scalars stringify to non-whitespace ("0", "false", "null", "undefined", etc.).
		return ecmascript.StringTrim(jsScalarToString(v)) != ""
	}
	return jsTruthy_(v)
}

// MayHaveAccessibleLabel mirrors upstream's
//
//	mayHaveAccessibleLabel(root, maxDepth, additionalLabellingProps,
//	                      getElementType, controlComponents)
//
// — a DFS that returns true if any of the following conditions hold within
// `maxDepth` levels of descent:
//
//   - The node is a JSX text / string literal whose trimmed value is non-empty.
//   - The node is a JsxExpression (`{expr}`) — assumed to render a label.
//   - The node has an opening element that declares a labelling prop with a
//     non-empty trimmed value (`alt`, `aria-label`, `aria-labelledby`, plus
//     any `labelAttributes` configured by the user). Spread attributes are
//     opaque and count as labelling.
//   - The node is a JSX element with no children whose tag name starts with
//     uppercase (= React component) AND is not in the `controlComponents`
//     minimatch list. This codifies "an opaque React component might render
//     a label".
//
// On every recursion the function fires before any of the above checks. The
// caller passes `depth=0` for the root. Children of a JsxFragment are
// recursed into transparently — upstream's switch has no JSXFragment case
// for the label-text branches, but the children loop walks fragments.
func MayHaveAccessibleLabel(node *ast.Node, depth, maxDepth int, labelAttributes []string, controlComponents []minimatch3.CompiledGlob, getElementType func(*ast.Node) string, globCache *minimatch3.GlobMatcherCache) bool {
	if node == nil {
		return false
	}
	// Bail when maxDepth is exceeded. Upstream uses `depth > maxDepth`, so a
	// node at exactly `maxDepth` still gets inspected.
	if depth > maxDepth {
		return false
	}

	switch node.Kind {
	// JSXText — upstream's `node.type === 'JSXText' && !!tryTrim(node.value)`.
	// tsgo splits text into two kinds and preserves raw HTML entities on `.Text`,
	// so decode entities first (`&nbsp;` → U+00A0, which trims to empty).
	case ast.KindJsxText, ast.KindJsxTextAllWhiteSpaces:
		return ecmascript.StringTrim(jsxtx.DecodeEntities(node.AsJsxText().Text)) != ""
	// Literal text — upstream's `node.type === 'Literal' && !!tryTrim(node.value)`.
	// tsgo splits the ESTree `Literal` across several `Kind*Literal` kinds.
	// Only string-shaped literals can carry a textual label; other literal
	// kinds (NumericLiteral, etc.) are conceivable as JSX children only in
	// edge cases and fall to the no-recursion default.
	case ast.KindStringLiteral:
		return ecmascript.StringTrim(node.AsStringLiteral().Text) != ""
	case ast.KindNoSubstitutionTemplateLiteral:
		return ecmascript.StringTrim(node.AsNoSubstitutionTemplateLiteral().Text) != ""
	// JSXExpressionContainer — upstream returns true unconditionally, even
	// for `{undefined}`. JSXSpreadChild (`{...children}`) shares
	// KindJsxExpression in tsgo with DotDotDotToken != nil and does NOT match
	// upstream's JSXExpressionContainer case.
	case ast.KindJsxExpression:
		return node.AsJsxExpression().DotDotDotToken == nil
	}

	// Labelling-prop check on the opening element. Upstream's `node.openingElement
	// && hasLabellingProp(...)` only applies to nodes that have an opening
	// element (JSXElement / JSXFragment-with-opening — but ESTree fragments
	// don't carry one). In tsgo, only JsxElement / JsxSelfClosingElement
	// expose an opening element.
	opening, openingAttrs := OpeningElementOf(node)
	if opening != nil && HasLabellingProp(openingAttrs, labelAttributes) {
		return true
	}

	// Empty-children React-component fallback. Upstream:
	//
	//   if (node.type === 'JSXElement' && node.children.length === 0 && node.openingElement) {
	//     const name = getElementType(node.openingElement);
	//     const isReactComponent = name.length > 0 && name[0] === name[0].toUpperCase();
	//     if (isReactComponent && !controlComponents.some((c) => minimatch(name, c))) {
	//       return true;
	//     }
	//   }
	//
	// NOTE: `controlComponents` here is matched via `minimatch` — glob
	// patterns are supported. This is intentionally asymmetric with the
	// `control-has-associated-label` top-level trigger which uses exact
	// `indexOf`. Mirror both there.
	if opening != nil && JsxElementHasNoChildren(node) {
		name := getElementType(opening)
		if IsReactComponentName(name) && !AnyMinimatch(name, controlComponents, globCache) {
			return true
		}
	}

	// Recurse into children. `reactutil.GetJsxChildren` covers both
	// JsxElement and JsxFragment (upstream treats fragments transparently
	// here — the switch in `checkElement` has no case for them, but the
	// `node.children` loop still walks them).
	for _, child := range reactutil.GetJsxChildren(node) {
		if MayHaveAccessibleLabel(child, depth+1, maxDepth, labelAttributes, controlComponents, getElementType, globCache) {
			return true
		}
	}
	return false
}

// MayContainChildComponent mirrors upstream's
//
//	mayContainChildComponent(root, componentName, maxDepth = 1,
//	                         elementType = rawElementType)
//
// — a DFS that returns true if any descendant within `maxDepth` levels is:
//
//   - A JsxExpression (`{expr}`) — assumed to render the target component.
//     This is upstream's "best we can do" given expression containers are
//     opaque to static analysis.
//   - A JsxElement / JsxSelfClosingElement whose resolved `elementType`
//     matches `componentName` per minimatch (so glob patterns like
//     `Custom*` work).
//
// The traversal starts at `root` with depth=1 (matching upstream's
// `traverseChildren(root, 1)` seed), so children of `root` are visited at
// depth 1, grandchildren at depth 2, etc. Upstream bails when
// `depth > maxDepth`, so a node at exactly `maxDepth` is still inspected.
//
// JsxFragment children are walked transparently — upstream's `node.children`
// loop has no fragment special-casing. JsxText / StringLiteral / other
// non-element children that aren't JsxExpression and don't match the
// component check fall through to the recursion (which finds nothing).
//
// Used by `label-has-associated-control` to detect a nested form control
// (`input`, `meter`, `output`, `progress`, `select`, `textarea`, plus any
// user-configured `controlComponents`) inside a `<label>`.
func MayContainChildComponent(root *ast.Node, componentName minimatch3.CompiledGlob, maxDepth int, getElementType func(*ast.Node) string, globCache *minimatch3.GlobMatcherCache) bool {
	return mayContainChildComponentWalk(root, componentName, 1, maxDepth, getElementType, globCache)
}

func mayContainChildComponentWalk(node *ast.Node, componentName minimatch3.CompiledGlob, depth, maxDepth int, getElementType func(*ast.Node) string, globCache *minimatch3.GlobMatcherCache) bool {
	if node == nil {
		return false
	}
	// Upstream's bail: `if (depth > maxDepth) return false;` — checked
	// before any child inspection at this level.
	if depth > maxDepth {
		return false
	}
	for _, child := range reactutil.GetJsxChildren(node) {
		// JsxExpression — upstream's `child.type === 'JSXExpressionContainer'`
		// short-circuits to true. Even `{undefined}` counts; static analysis
		// can't disprove the child renders the target component. Exclude
		// JSXSpreadChild (`{...children}`, DotDotDotToken != nil), which is a
		// distinct AST type in ESTree and does not match.
		if child.Kind == ast.KindJsxExpression {
			if child.AsJsxExpression().DotDotDotToken == nil {
				return true
			}
			continue
		}
		// JSXElement match. Upstream gates on
		// `child.type === 'JSXElement' && child.openingElement &&
		// minimatch(elementType(child.openingElement), componentName)`.
		// tsgo splits the form: paired KindJsxElement carries
		// `OpeningElement`, self-closing KindJsxSelfClosingElement plays
		// both roles. Both are "JSXElement with an opening element" under
		// upstream's model, so we check both.
		switch child.Kind {
		case ast.KindJsxElement:
			opening := child.AsJsxElement().OpeningElement
			if opening != nil && globCache.Match(componentName, getElementType(opening)) {
				return true
			}
		case ast.KindJsxSelfClosingElement:
			if globCache.Match(componentName, getElementType(child)) {
				return true
			}
		}
		if mayContainChildComponentWalk(child, componentName, depth+1, maxDepth, getElementType, globCache) {
			return true
		}
	}
	return false
}
