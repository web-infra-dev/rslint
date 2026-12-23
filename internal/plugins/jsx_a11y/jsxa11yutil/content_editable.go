package jsxa11yutil

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
)

// IsContentEditable mirrors upstream `isContentEditable(_, attributes)`
// (eslint-plugin-jsx-a11y/src/util/isContentEditable.js) verbatim:
//
//	const prop = getProp(attributes, 'contentEditable');
//	return prop?.value?.raw === '"true"';
//
// The upstream check is deliberately restrictive: it gates on the RAW
// source text of the value (including surrounding double quotes), so ONLY the
// bare double-quoted `contentEditable="true"` (or literal-object spread
// `{...{ contentEditable: "true" }}` whose ESTree `Literal` keeps
// `raw === '"true"'` through jsx-ast-utils' `propertyToJSXAttribute`) matches.
// Specifically:
//
//   - `<X contentEditable />`               — no `.value` → no match
//   - `<X contentEditable="true" />`        — raw `"true"` → MATCH
//   - `<X contentEditable='true' />`        — raw `'true'` (single-quoted) → no match
//   - `<X contentEditable="false" />`       — raw `"false"` → no match
//   - `<X contentEditable={true} />`        — value is JSXExpressionContainer → no match
//   - `<X contentEditable={"true"} />`      — value is JSXExpressionContainer → no match
//   - `<X contentEditable="&#116;rue" />`   — raw `"&#116;rue"` (entity-encoded) → no match
//   - `<X {...{ contentEditable: "true" }} />`  — spread Literal raw `"true"` → MATCH
//   - `<X {...{ contentEditable: "tru\e" }} />` — raw `"tru\e"` (escape) → no match
//   - `<X {...{ contentEditable: "false" }} contentEditable="true" />` — first match is spread `"false"` → no match
//
// Entity decoding is intentionally NOT applied — upstream's raw comparison
// rejects entity-encoded forms, single-quoted forms, and JS escape sequences.
func IsContentEditable(attrs []*ast.Node) bool {
	prop := FindAttributeByName(attrs, "contentEditable")
	if prop == nil {
		return false
	}
	var init *ast.Node
	switch prop.Kind {
	case ast.KindJsxAttribute:
		init = prop.AsJsxAttribute().Initializer
	case ast.KindPropertyAssignment:
		// Upstream propertyToJSXAttribute passes Literal values through
		// adjustRangeOfNode (preserving `.raw`). ESTree flattens parentheses,
		// so strip parens on PropertyAssignment initializers only (NOT TS
		// wrappers, which are non-Literal nodes wrapped in JSXExpressionContainer).
		if rawInit := prop.AsPropertyAssignment().Initializer; rawInit != nil {
			init = ast.SkipParentheses(rawInit)
		}
	default:
		return false
	}
	if init == nil || init.Kind != ast.KindStringLiteral {
		return false
	}
	if sf := ast.GetSourceFileOfNode(init); sf != nil {
		sourceText := sf.Text()
		rawPos, rawEnd := init.Pos(), init.End()
		if rawPos < 0 || rawPos > len(sourceText) || rawEnd < 0 || rawEnd > len(sourceText) {
			return false
		}
		start := scanner.SkipTrivia(sourceText, rawPos)
		if start < 0 || start > rawEnd {
			return false
		}
		return sourceText[start:rawEnd] == `"true"`
	}
	lit := init.AsStringLiteral()
	return lit.TokenFlags&ast.TokenFlagsStringLiteralFlags == 0 && lit.Text == "true"
}
