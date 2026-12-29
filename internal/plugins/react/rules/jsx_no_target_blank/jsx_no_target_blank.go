package jsx_no_target_blank

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/transformers/jsxtransforms"
	"github.com/web-infra-dev/rslint/internal/plugins/react/reactutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
)

//go:embed jsx_no_target_blank.schema.json
var schemaJSON []byte

const (
	msgNoreferrer = `Using target="_blank" without rel="noreferrer" (which implies rel="noopener") is a security risk in older browsers: see https://mathiasbynens.github.io/rel-noopener/#recommendations`
	msgNoopener   = `Using target="_blank" without rel="noreferrer" or rel="noopener" (the former implies the latter and is preferred due to wider support) is a security risk: see https://mathiasbynens.github.io/rel-noopener/#recommendations`
)

// externalLinkRe mirrors upstream's `/^(?:\w+:|\/\/)/` — matches absolute URLs
// (`http://`, `mailto:`, …) and protocol-relative URLs (`//example.com`).
var externalLinkRe = regexp.MustCompile(`^(?:\w+:|//)`)

type options struct {
	allowReferrer          bool
	enforceDynamicLinks    string // "always" | "never"
	warnOnSpreadAttributes bool
	links                  bool
	forms                  bool
}

var defaultOptions = options{
	allowReferrer:          false,
	enforceDynamicLinks:    "always",
	warnOnSpreadAttributes: false,
	links:                  true,
	forms:                  false,
}

func parseOptions(raw []any) options {
	opts := defaultOptions
	if len(raw) == 0 {
		return opts
	}
	m, _ := raw[0].(map[string]interface{})
	opts.allowReferrer, _ = m["allowReferrer"].(bool)
	if v, ok := m["enforceDynamicLinks"].(string); ok && (v == "always" || v == "never") {
		opts.enforceDynamicLinks = v
	}
	opts.warnOnSpreadAttributes, _ = m["warnOnSpreadAttributes"].(bool)
	if v, ok := m["links"].(bool); ok {
		opts.links = v
	}
	opts.forms, _ = m["forms"].(bool)
	return opts
}

func getOptions(ctx rule.RuleContext, raw []any) options {
	if len(raw) == 0 {
		return defaultOptions
	}
	return rule.CachedByOptions(ctx, raw, func() options {
		return parseOptions(raw)
	})
}

// jsxExpressionInner unwraps a JsxExpression container and transparently
// skips ParenthesizedExpression wrappers on its payload. tsgo preserves
// parentheses as explicit nodes where ESTree flattens them; every downstream
// `.Kind` / `.As*()` access in this rule goes through this helper so that
// shapes like `{(…)}` and `{( (…) )}` are handled identically to `{…}`.
//
// Returns nil when the container is empty (`{}`) or not a JsxExpression.
func jsxExpressionInner(node *ast.Node) *ast.Node {
	if node == nil || node.Kind != ast.KindJsxExpression {
		return nil
	}
	expr := node.AsJsxExpression().Expression
	if expr == nil {
		return nil
	}
	return ast.SkipParentheses(expr)
}

// stringLiteralText returns the text of a StringLiteral node (the direct
// attribute-value form for `attr="x"`). Parentheses are skipped; every other
// node kind — including NoSubstitutionTemplateLiteral — returns "", false,
// matching upstream's `value.type === 'Literal' && typeof value.value ===
// 'string'` guard for the `target` attribute.
func stringLiteralText(node *ast.Node) (string, bool) {
	if node == nil {
		return "", false
	}
	n := ast.SkipParentheses(node)
	if n.Kind == ast.KindStringLiteral {
		return n.AsStringLiteral().Text, true
	}
	return "", false
}

func jsxAttributeStringValue(sf *ast.SourceFile, node *ast.Node) (string, bool) {
	if node == nil || node.Kind != ast.KindStringLiteral || ast.IsUnterminatedLiteral(node) {
		return "", false
	}
	raw := utils.TrimmedNodeText(sf, node)
	if len(raw) < 2 || (raw[0] != '"' && raw[0] != '\'') || raw[len(raw)-1] != raw[0] {
		return "", false
	}
	// Read the raw interior rather than `literal.Text`: a comment between `=`
	// and the quote makes tsgo fall back to JS string scanning (interpreting
	// `\r`, `\uXXXX`, etc.), which is invalid for JSX attributes. Use the JSX
	// transform's code-point semantics, not Espree's uint16 truncation.
	return jsxtransforms.DecodeEntities(raw[1 : len(raw)-1]), true
}

// templateOrStringText extends stringLiteralText by also accepting a
// NoSubstitutionTemplateLiteral — this mirrors upstream's `getStringFromValue`
// branch that reads `TemplateLiteral.quasis[0].value.cooked` for the `rel`
// attribute. Parentheses are skipped.
//
// For templates with substitutions, return only complete static space-delimited
// tokens. Unlike upstream's first-quasi shortcut, an interpolation must not be
// allowed to extend a supposedly secure token (`noreferrer${suffix}`).
func templateOrStringText(node *ast.Node) (string, bool) {
	if node == nil {
		return "", false
	}
	n := ast.SkipParentheses(node)
	switch n.Kind {
	case ast.KindStringLiteral:
		return n.AsStringLiteral().Text, true
	case ast.KindNoSubstitutionTemplateLiteral:
		return n.AsNoSubstitutionTemplateLiteral().Text, true
	case ast.KindTemplateExpression:
		template := n.AsTemplateExpression()
		// A quasi's first/last token may touch an unknown substitution. Drop
		// those tokens, retaining only tokens bounded by literal spaces or
		// the beginning/end of the entire template. Keep upstream's literal
		// space separator rather than broadening its whitespace semantics.
		completeTokens := func(text string, first, last bool) string {
			tokens := strings.Split(text, " ")
			if !first {
				tokens = tokens[1:]
			}
			if !last && len(tokens) > 0 {
				tokens = tokens[:len(tokens)-1]
			}
			return strings.Join(tokens, " ")
		}
		parts := []string{completeTokens(template.Head.Text(), true, false)}
		for _, span := range template.TemplateSpans.Nodes {
			literal := span.AsTemplateSpan().Literal
			parts = append(parts, completeTokens(literal.Text(), false, literal.Kind == ast.KindTemplateTail))
		}
		return strings.Join(parts, " "), true
	}
	return "", false
}

// attributeValuePossiblyBlank reports whether a `target` attribute could
// evaluate to "_blank" (case-insensitive). Matches upstream:
//
//   - StringLiteral directly (`target="_blank"`) → check the text
//   - JsxExpression containing StringLiteral (`target={"_blank"}`) → check
//   - JsxExpression containing ConditionalExpression → either branch is a
//     StringLiteral equal to "_blank"
//
// Parentheses are transparently skipped everywhere a child node kind is
// examined. NoSubstitutionTemplateLiteral is deliberately excluded for strict
// upstream parity (upstream's check is `expr.type === 'Literal'`, which
// excludes templates).
func attributeValuePossiblyBlank(sf *ast.SourceFile, attr *ast.Node) bool {
	if attr == nil {
		return false
	}
	init := attr.AsJsxAttribute().Initializer
	if init == nil {
		return false
	}
	// Direct `attr="_blank"` form.
	if s, ok := jsxAttributeStringValue(sf, init); ok {
		return ecmascript.EqualsWhenLowercased(s, "_blank")
	}
	// `attr={…}` form — unwrap the JsxExpression and any paren wrappers.
	expr := jsxExpressionInner(init)
	if expr == nil {
		return false
	}
	if s, ok := stringLiteralText(expr); ok {
		return ecmascript.EqualsWhenLowercased(s, "_blank")
	}
	if expr.Kind == ast.KindConditionalExpression {
		cond := expr.AsConditionalExpression()
		if s, ok := stringLiteralText(cond.WhenTrue); ok && ecmascript.EqualsWhenLowercased(s, "_blank") {
			return true
		}
		if s, ok := stringLiteralText(cond.WhenFalse); ok && ecmascript.EqualsWhenLowercased(s, "_blank") {
			return true
		}
	}
	return false
}

// findLastIndex returns the largest i for which pred(attrs[i]) is true, or -1.
func findLastIndex(attrs []*ast.Node, pred func(*ast.Node) bool) int {
	for i := len(attrs) - 1; i >= 0; i-- {
		if pred(attrs[i]) {
			return i
		}
	}
	return -1
}

// attrHasName reports whether an attribute is a JsxAttribute whose name
// display string equals `name`. reactutil.GetJsxPropName returns "spread" for
// JsxSpreadAttribute and "ns:local" for JsxNamespacedName, neither of which
// overlaps with the `target` / `rel` / `href` names we compare against —
// matching upstream's `attr.name && attr.name.name === 'target'` guard which
// implicitly skips spreads and namespaced attributes.
func attrHasName(attr *ast.Node, name string) bool {
	if attr == nil || attr.Kind != ast.KindJsxAttribute {
		return false
	}
	return reactutil.GetJsxPropName(attr) == name
}

func attrNameIsOneOf(attr *ast.Node, names []string) bool {
	if attr == nil || attr.Kind != ast.KindJsxAttribute {
		return false
	}
	return slices.Contains(names, reactutil.GetJsxPropName(attr))
}

// isExternalURL reports whether a string literal value looks like an external
// URL under upstream's `/^(?:\w+:|\/\/)/` regex (absolute `proto:` or
// protocol-relative `//`).
func isExternalURL(s string) bool {
	return externalLinkRe.MatchString(s)
}

func hasExternalLink(sf *ast.SourceFile, attrs []*ast.Node, linkAttrs []string, warnOnSpread bool, spreadIdx int) bool {
	linkIdx := findLastIndex(attrs, func(a *ast.Node) bool {
		return attrNameIsOneOf(a, linkAttrs)
	})
	if linkIdx != -1 {
		init := attrs[linkIdx].AsJsxAttribute().Initializer
		// Upstream guard: `attr.value.type === 'Literal' && typeof value ===
		// 'string' && regex.test(value)`. In tsgo this corresponds to a
		// StringLiteral directly under the attribute (not inside `{…}`).
		if s, ok := jsxAttributeStringValue(sf, init); ok && isExternalURL(s) {
			return true
		}
	}
	return warnOnSpread && linkIdx < spreadIdx
}

func hasDynamicLink(attrs []*ast.Node, linkAttrs []string) bool {
	return findLastIndex(attrs, func(a *ast.Node) bool {
		if !attrNameIsOneOf(a, linkAttrs) {
			return false
		}
		init := a.AsJsxAttribute().Initializer
		return init != nil && init.Kind == ast.KindJsxExpression
	}) != -1
}

// relStrings extracts the candidate string values the rel attribute could
// evaluate to. Mirrors upstream's `getStringFromValue` including the
// "matched-test-condition" shortcut: when both `target` and `rel` are
// JsxExpressions wrapping a ConditionalExpression sharing the same test
// identifier, only the rel branch aligned with the `_blank` target branch is
// returned. Otherwise all literal branches of the conditional are returned.
//
// A returned `nil` entry represents a non-string branch — callers treat it as
// "this branch is not a secure rel".
func relStrings(sf *ast.SourceFile, relInit, targetInit *ast.Node) []*string {
	if relInit == nil {
		return nil
	}
	// Direct `rel="…"` form.
	if s, ok := jsxAttributeStringValue(sf, relInit); ok {
		sCopy := s
		return []*string{&sCopy}
	}
	expr := jsxExpressionInner(relInit)
	if expr == nil {
		return nil
	}
	// `rel={"…"}` / `rel={\`…\`}` form.
	if s, ok := templateOrStringText(expr); ok {
		sCopy := s
		return []*string{&sCopy}
	}
	if expr.Kind == ast.KindConditionalExpression {
		cond := expr.AsConditionalExpression()
		consequent := stringOrNil(cond.WhenTrue)
		alternate := stringOrNil(cond.WhenFalse)
		// Matched-test shortcut: when both target and rel branch on the same
		// identifier, only the rel branch aligned with the `_blank` target
		// branch matters — the other side is unreachable when target !==
		// "_blank", so rel's value there can't make this usage insecure.
		if targetExpr := jsxExpressionInner(targetInit); targetExpr != nil && targetExpr.Kind == ast.KindConditionalExpression {
			targetCond := targetExpr.AsConditionalExpression()
			if relCondName := identifierName(cond.Condition); relCondName != "" && relCondName == identifierName(targetCond.Condition) {
				matched := make([]*string, 0, 2)
				if value, ok := stringLiteralText(targetCond.WhenTrue); ok && ecmascript.EqualsWhenLowercased(value, "_blank") {
					matched = append(matched, consequent)
				}
				if value, ok := stringLiteralText(targetCond.WhenFalse); ok && ecmascript.EqualsWhenLowercased(value, "_blank") {
					matched = append(matched, alternate)
				}
				if len(matched) != 0 {
					return matched
				}
			}
		}
		return []*string{consequent, alternate}
	}
	// Non-literal rel expression (`rel={getRel()}`, etc.) — caller should
	// treat as non-secure.
	return []*string{nil}
}

// stringOrNil returns a pointer to the string value of a literal-like node
// (after skipping parentheses), or nil when the node carries a non-string
// value (number, boolean, null, identifier, …).
func stringOrNil(node *ast.Node) *string {
	if s, ok := templateOrStringText(node); ok {
		return &s
	}
	return nil
}

func identifierName(node *ast.Node) string {
	if node == nil {
		return ""
	}
	n := ast.SkipParentheses(node)
	if n.Kind == ast.KindIdentifier {
		return n.AsIdentifier().Text
	}
	return ""
}

func hasSecureRel(sf *ast.SourceFile, attrs []*ast.Node, allowReferrer, warnOnSpread bool, spreadIdx int) bool {
	relIdx := findLastIndex(attrs, func(a *ast.Node) bool { return attrHasName(a, "rel") })
	targetIdx := findLastIndex(attrs, func(a *ast.Node) bool { return attrHasName(a, "target") })
	if relIdx == -1 || (warnOnSpread && relIdx < spreadIdx) {
		return false
	}
	relInit := attrs[relIdx].AsJsxAttribute().Initializer
	var targetInit *ast.Node
	if targetIdx != -1 {
		targetInit = attrs[targetIdx].AsJsxAttribute().Initializer
	}
	values := relStrings(sf, relInit, targetInit)
	if len(values) == 0 {
		return false
	}
	for _, v := range values {
		if v == nil {
			return false
		}
		tags := strings.Split(ecmascript.StringToLowerCase(*v), " ")
		if slices.Contains(tags, "noreferrer") {
			continue
		}
		if allowReferrer && slices.Contains(tags, "noopener") {
			continue
		}
		return false
	}
	return true
}

// buildRelFix returns the fix that adds / normalizes the rel attribute so the
// element becomes secure. Mirrors upstream's fixer logic. Returns nil when no
// fix should be emitted (target trailing a spread, or non-string / non-literal
// rel expression the fixer cannot rewrite safely).
func buildRelFix(sf *ast.SourceFile, attrs []*ast.Node, targetIdx, spreadIdx int, relValue string) *rule.RuleFix {
	relIdx := findLastIndex(attrs, func(a *ast.Node) bool { return attrHasName(a, "rel") })
	if targetIdx < spreadIdx || (spreadIdx >= 0 && relIdx == -1) {
		return nil
	}
	if relIdx == -1 {
		// Insert ` rel="…"` after the last attribute.
		lastAttr := attrs[len(attrs)-1]
		fix := rule.RuleFixInsertAfter(lastAttr, ` rel="`+relValue+`"`)
		return &fix
	}
	init := attrs[relIdx].AsJsxAttribute().Initializer
	if init == nil {
		// Boolean shorthand `rel` → insert `="…"` after the attribute.
		fix := rule.RuleFixInsertAfter(attrs[relIdx], `="`+relValue+`"`)
		return &fix
	}
	// `rel="…"` — split on the target token, re-join preserving others.
	if s, ok := jsxAttributeStringValue(sf, init); ok {
		if !utf8.ValidString(s) {
			return nil
		}
		parts := splitNonEmpty(s, relValue)
		// Re-escape decoded JSX text so quotes cannot terminate the attribute
		// and an encoded ampersand cannot turn into a new character reference.
		text := strings.Join(append(parts, relValue), " ")
		text = strings.NewReplacer("&", "&amp;", `"`, "&quot;").Replace(text)
		fix := rule.RuleFixReplace(sf, init, `"`+text+`"`)
		return &fix
	}
	// `rel={…}` form.
	expr := jsxExpressionInner(init)
	if expr == nil {
		return nil
	}
	// `rel={"…"}` → rewrite just the inner string literal, preserving the
	// curly braces the user wrote. Mirrors upstream's `replaceText(value.
	// expression, …)`.
	if s, ok := stringLiteralText(expr); ok {
		// JSON would replace lone-surrogate WTF-8 with U+FFFD instead of preserving it.
		if !utf8.ValidString(s) {
			return nil
		}
		parts := splitNonEmpty(s, relValue)
		var text bytes.Buffer
		encoder := json.NewEncoder(&text)
		encoder.SetEscapeHTML(false)
		if err := encoder.Encode(strings.Join(append(parts, relValue), " ")); err != nil {
			return nil
		}
		fix := rule.RuleFixReplace(sf, expr, strings.TrimSuffix(text.String(), "\n"))
		return &fix
	}
	// `rel={true}` / `{null}` / `{3}` / `{false}` —
	// non-string primitive; upstream collapses the whole `{…}` down to a
	// plain string attribute. We only rewrite shapes we can reason about;
	// arbitrary expressions (identifier, call) are left alone, matching the
	// upstream "return null" branch.
	switch expr.Kind {
	case ast.KindNumericLiteral, ast.KindBigIntLiteral, ast.KindTrueKeyword,
		ast.KindFalseKeyword, ast.KindNullKeyword:
		fix := rule.RuleFixReplace(sf, init, `"`+relValue+`"`)
		return &fix
	}
	return nil
}

// splitNonEmpty splits `s` by `sep` and drops empty segments — matching
// upstream's `value.split(sep).filter(Boolean)`. Used to sanitize rel values
// like "noopenernoreferrer" → ["noopener"] so the fix can re-append the token
// cleanly without duplicating it.
func splitNonEmpty(s, sep string) []string {
	raw := strings.Split(s, sep)
	out := raw[:0]
	for _, p := range raw {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func reportWithOptionalFix(ctx rule.RuleContext, node *ast.Node, messageId, description string, fix *rule.RuleFix) {
	msg := rule.RuleMessage{Id: messageId, Description: description}
	if fix != nil {
		ctx.ReportNodeWithFixes(node, msg, *fix)
		return
	}
	ctx.ReportNode(node, msg)
}

var JsxNoTargetBlankRule = rule.Rule{
	Name:   "react/jsx-no-target-blank",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !reactutil.SourceFileMayHaveJSX(ctx.SourceFile) {
			return nil
		}
		opts := getOptions(ctx, options)
		if !opts.links && !opts.forms {
			return nil
		}
		// Under default options (warnOnSpreadAttributes=false), a report
		// requires a JSX `target` attribute. When warnOnSpreadAttributes=true,
		// a JSX spread (`...`) can also trigger checking without `target`.
		if !utils.SourceFileMayHaveIdentifier(ctx.SourceFile, "target") &&
			(!opts.warnOnSpreadAttributes || !strings.Contains(ctx.SourceFile.Text(), "...")) {
			return nil
		}
		// Copy after early exits so ctx does not escape on the fast path.
		ruleCtx := ctx
		linkComponents := reactutil.ReadComponentsFromSettings(ruleCtx.Settings, "linkComponents", "linkAttribute", "href", reactutil.DefaultLinkComponents())
		formComponents := reactutil.ReadComponentsFromSettings(ruleCtx.Settings, "formComponents", "formAttribute", "action", reactutil.DefaultFormComponents())

		messageId := "noTargetBlankWithoutNoreferrer"
		description := msgNoreferrer
		relValue := "noreferrer"
		if opts.allowReferrer {
			messageId = "noTargetBlankWithoutNoopener"
			description = msgNoopener
			relValue = "noopener"
		}

		check := func(node *ast.Node) {
			// Upstream keys on `node.name.name`, which is only a string for an
			// Identifier tag. PropertyAccessExpression (`<Foo.Bar>`),
			// JsxNamespacedName (`<ns:a>`) and ThisKeyword tags all hash to
			// non-string and fall through — same as our empty-name guard.
			tagName := reactutil.GetJsxTagName(node)
			if tagName == nil || tagName.Kind != ast.KindIdentifier {
				return
			}
			name := tagName.AsIdentifier().Text
			isLink := opts.links && linkComponents[name] != nil
			isForm := opts.forms && formComponents[name] != nil
			if !isLink && !isForm {
				return
			}
			attrs := reactutil.GetJsxElementAttributes(node)
			if len(attrs) == 0 {
				return
			}

			targetIdx := findLastIndex(attrs, func(a *ast.Node) bool { return attrHasName(a, "target") })
			spreadIdx := findLastIndex(attrs, func(a *ast.Node) bool { return a.Kind == ast.KindJsxSpreadAttribute })

			// shouldProceed encodes upstream's entry gate: check the element
			// when target could be "_blank", OR when a spread might inject
			// one and `warnOnSpreadAttributes` is enabled. Upstream's gate is
			// literally equivalent to this condition once the branches of its
			// nested if/else-if are unrolled.
			shouldProceed := func() bool {
				var targetAttr *ast.Node
				if targetIdx != -1 {
					targetAttr = attrs[targetIdx]
				}
				if attributeValuePossiblyBlank(ruleCtx.SourceFile, targetAttr) {
					return true
				}
				return opts.warnOnSpreadAttributes && spreadIdx >= 0
			}

			if isLink {
				if shouldProceed() {
					componentAttrs := linkComponents[name]
					dangerous := hasExternalLink(ruleCtx.SourceFile, attrs, componentAttrs, opts.warnOnSpreadAttributes, spreadIdx) ||
						(opts.enforceDynamicLinks == "always" && hasDynamicLink(attrs, componentAttrs))
					if dangerous && !hasSecureRel(ruleCtx.SourceFile, attrs, opts.allowReferrer, opts.warnOnSpreadAttributes, spreadIdx) {
						reportWithOptionalFix(ruleCtx, node, messageId, description,
							buildRelFix(ruleCtx.SourceFile, attrs, targetIdx, spreadIdx, relValue))
						return
					}
				}
			}
			if isForm {
				// Form branch mirrors upstream: forms never autofix, and the
				// inner `hasSecureRel` / `hasExternalLink` calls are invoked
				// with undefined trailing arguments — equivalent to
				// `(attrs, false, false, -1)` / `(attrs, formAttrs, false, -1)`
				// on our side. Upstream also passes no `allowReferrer` there,
				// so forms with only `rel="noopener"` still report even when
				// the rule-level option is on.
				if !shouldProceed() {
					return
				}
				if hasSecureRel(ruleCtx.SourceFile, attrs, false, false, -1) {
					return
				}
				formAttrs := formComponents[name]
				if hasExternalLink(ruleCtx.SourceFile, attrs, formAttrs, false, -1) ||
					(opts.enforceDynamicLinks == "always" && hasDynamicLink(attrs, formAttrs)) {
					reportWithOptionalFix(ruleCtx, node, messageId, description, nil)
				}
			}
		}

		return rule.RuleListeners{
			ast.KindJsxOpeningElement:     check,
			ast.KindJsxSelfClosingElement: check,
		}
	},
}
