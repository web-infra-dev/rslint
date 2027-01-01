// Package no_static_element_interactions ports eslint-plugin-jsx-a11y's
// `no-static-element-interactions` rule. The rule flags HTML elements that
// carry an interactive event handler (default: focus + keyboard + mouse
// handlers) but lack an interactive ARIA role — visible static elements
// dispatching to mouse / keyboard listeners without a role are invisible
// to assistive technology.
//
// Upstream signature:
//
//	options: {
//	  handlers?:              string[]  (default: focus + keyboard + mouse handlers)
//	  allowExpressionValues?: boolean   (default: undefined / false-ish)
//	}
//
// Trigger sequence — each predicate is checked in order against the JSX
// opening element. Bail-outs return without reporting:
//
//  1. Type isn't an aria-query DOM element → bail (custom components).
//  2. No interactive event handler attached with a non-null value (mirrors
//     `hasProp(attrs, h) && getPropValue(getProp(attrs, h)) != null` for the
//     `handlers` list) → bail.
//  3. Element is hidden from screen readers (`aria-hidden={true}` or
//     `<input type="hidden">`) → bail.
//  4. Element role resolves to `presentation` / `none` → bail.
//  5. Element is inherently interactive, OR carries an interactive role,
//     OR is inherently non-interactive, OR carries a non-interactive role,
//     OR carries an abstract role → bail.
//  6. `allowExpressionValues` is true AND `role` is non-literal → bail.
//     Upstream's "special case for ternary with literals on both side"
//     inside the same if-block returns regardless of which arm matches,
//     so the observable behavior collapses to "any non-literal role under
//     allowExpressionValues=true is exempt"; we mirror only the observable.
//  7. Otherwise → REPORT on the JSX opening element node.
//
// Diagnostic text mirrors upstream verbatim:
//
//	"Avoid non-native interactive elements. If using native HTML is not
//	possible, add an appropriate role and support for tabbing, mouse,
//	keyboard, and touch inputs to an interactive content element."
package no_static_element_interactions

import (
	_ "embed"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/plugins/jsx_a11y/jsxa11yutil"
	"github.com/web-infra-dev/rslint/internal/plugins/react/reactutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

//go:embed no_static_element_interactions.schema.json
var schemaJSON []byte

// errorMessage mirrors upstream's `errorMessage` string verbatim.
const errorMessage = "Avoid non-native interactive elements. If using native HTML is not possible, add an appropriate role and support for tabbing, mouse, keyboard, and touch inputs to an interactive content element."

// options holds the parsed configuration. `HandlersProvided` is false iff the
// user did not provide `handlers` at all — the listener then falls back to
// [jsxa11yutil.DefaultStaticInteractionHandlerSet]. An explicit empty array
// (`handlers: []`) sets `HandlersProvided = true` with an empty `HandlerSet`
// so the listener mirrors upstream's `[].some(...)` → false short-circuit (no
// handler matches → never reports).
type options struct {
	HandlerSet            jsxa11yutil.PropNameSet
	HandlersProvided      bool
	AllowExpressionValues bool
}

func parseOptions(raw []any) options {
	opts := options{}
	if len(raw) == 0 {
		return opts
	}
	m, _ := raw[0].(map[string]interface{})
	if v, ok := m["handlers"]; ok {
		opts.HandlersProvided = true
		// StringSliceOption returns nil for non-array shapes; NewPropNameSet(nil)
		// yields an empty set while HandlersProvided stays true so the fallback
		// to the default list does not silently kick back in.
		opts.HandlerSet = jsxa11yutil.NewPropNameSet(jsxa11yutil.StringSliceOption(v))
	}
	if v, ok := m["allowExpressionValues"].(bool); ok {
		opts.AllowExpressionValues = v
	}
	return opts
}

var defaultOptions options

func getOptions(ctx rule.RuleContext, rawOptions []any) options {
	if len(rawOptions) == 0 {
		return defaultOptions
	}
	return rule.CachedByOptions(ctx, rawOptions, func() options {
		return parseOptions(rawOptions)
	})
}

var NoStaticElementInteractionsRule = rule.Rule{
	Name:   "jsx-a11y/no-static-element-interactions",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, rawOptions []any) rule.RuleListeners {
		if !utils.SourceFileMayHaveJSXInContext(ctx) {
			return nil
		}
		parsed := getOptions(ctx, rawOptions)
		if parsed.HandlersProvided && parsed.HandlerSet.Len() == 0 {
			return nil
		}
		opts := parsed
		handlerSet := &jsxa11yutil.DefaultStaticInteractionHandlerSet
		if opts.HandlersProvided {
			handlerSet = &opts.HandlerSet
		}
		ruleCtx := ctx
		elemSettings := jsxa11yutil.GetElementTypeSettings(ruleCtx)

		check := func(node *ast.Node) {
			attrs := reactutil.GetJsxElementAttributes(node)
			if len(attrs) == 0 {
				return
			}
			elementType := elemSettings.ElementType(node)

			// Step 1: type must be a known HTML element (aria-query's `dom`).
			if !jsxa11yutil.IsDOMElement(elementType) {
				return
			}

			// Inherently interactive or non-interactive DOM elements are
			// always exempt; checking these O(1) schema lookups before
			// scanning handlers avoids inspecting props on buttons, inputs,
			// links, list items, paragraphs, images, etc.
			if jsxa11yutil.IsInteractiveElement(elementType, attrs) ||
				jsxa11yutil.IsNonInteractiveElement(elementType, attrs) {
				return
			}

			// Step 2: at least one configured handler must be attached with
			// a non-null value (spreadStrict=true, single-pass O(attrs)).
			if !jsxa11yutil.HasNonNullInteractiveHandler(attrs, handlerSet, false) {
				return
			}

			if jsxa11yutil.IsHiddenFromScreenReaderFromTagAttrs(elementType, attrs) {
				return
			}

			if jsxa11yutil.IsPresentationRole(attrs) {
				return
			}

			// Step 3: any explicit interactive, non-interactive, or abstract
			// role exempts the element.
			if jsxa11yutil.IsInteractiveRole(elementType, attrs) ||
				jsxa11yutil.IsNonInteractiveRole(elementType, attrs) ||
				jsxa11yutil.IsAbstractRole(elementType, attrs) {
				return
			}

			// Step 4: allowExpressionValues + non-literal `role` → skip.
			// Upstream's inner "ConditionalExpression with two Literal arms"
			// branch returns regardless of which arm matches, so the
			// surrounding if-block reduces to an unconditional skip
			// whenever `IsNonLiteralProperty` matches. Mirror the
			// observable behavior; the inner check is dead.
			if opts.AllowExpressionValues && jsxa11yutil.IsNonLiteralProperty(attrs, "role") {
				return
			}

			ruleCtx.ReportNode(node, rule.RuleMessage{
				Id:          "noStaticElementInteractions",
				Description: errorMessage,
			})
		}

		return rule.RuleListeners{
			ast.KindJsxOpeningElement:     check,
			ast.KindJsxSelfClosingElement: check,
		}
	},
}
