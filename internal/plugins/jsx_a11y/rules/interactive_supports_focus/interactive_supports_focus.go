// Package interactive_supports_focus ports eslint-plugin-jsx-a11y's
// `interactive-supports-focus` rule. The rule enforces that any DOM element
// carrying a mouse / keyboard event handler AND an interactive ARIA `role`
// also be keyboard-reachable: either inherently focusable (interactive
// element / inherently non-interactive element / non-interactive role
// already covers it) or via an explicit `tabIndex`.
//
// Upstream signature:
//
//	options: { tabbable?: string[] }   (default: [])
//
// `tabbable` enumerates roles that MUST be sequentially tabbable (tabIndex
// must be `0`, not `-1`). When the offending element's role is in `tabbable`
// the diagnostic carries a single suggestion (`tabIndex={0}`); otherwise the
// diagnostic carries two suggestions (`tabIndex={0}` or `tabIndex={-1}`).
//
// Trigger sequence — each predicate is checked in order against the JSX
// opening element. Bail-outs return without reporting:
//
//  1. Type isn't an aria-query DOM element → bail (custom components).
//  2. No mouse / keyboard interactive event handler attached → bail.
//  3. Element looks disabled (HTML5 `disabled` attribute is set to anything
//     other than `undefined`, or `aria-disabled` resolves to literal true)
//     → bail.
//  4. Element is hidden from screen readers (`aria-hidden={true}` or `<input
//     type="hidden">`) → bail.
//  5. Element role resolves to `presentation` / `none` → bail.
//  6. Element role is non-interactive (first valid space-separated role is
//     in the non-interactive set), OR element is inherently non-interactive,
//     OR element is inherently interactive (already focusable), OR element
//     has any tabIndex value (upstream `!== undefined`) → bail.
//  7. Element role resolves to an interactive role → REPORT. Message and
//     suggestion shape depends on whether the role is in `tabbable`.
//
// Diagnostic text mirrors upstream:
//
//	"Elements with the '<role>' interactive role must be tabbable."   (tabbable list)
//	"Elements with the '<role>' interactive role must be focusable."  (otherwise)
//
// Suggestions insert ` tabIndex={0}` or ` tabIndex={-1}` after the JSX
// element's name node (upstream `fixer.insertTextAfter(node.name, ...)`).
package interactive_supports_focus

import (
	_ "embed"
	"fmt"
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/plugins/jsx_a11y/jsxa11yutil"
	"github.com/web-infra-dev/rslint/internal/plugins/react/reactutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

//go:embed interactive_supports_focus.schema.json
var schemaJSON []byte

const (
	// suggestionInsertTabIndexZeroDesc mirrors upstream's `tabIndex=0`
	// message verbatim.
	suggestionInsertTabIndexZeroDesc = "Add `tabIndex={0}` to make the element focusable in sequential keyboard navigation."
	// suggestionInsertTabIndexNegOneDesc mirrors upstream's `tabIndex=-1`
	// message verbatim.
	suggestionInsertTabIndexNegOneDesc = "Add `tabIndex={-1}` to make the element focusable but not reachable via sequential keyboard navigation."
)

// options captures the parsed configuration. Nil distinguishes "absent" from
// "explicit []" — both produce identical observable behavior (empty
// inclusion check), so we collapse them into a single nil-able slice.
type options struct {
	Tabbable []string
}

func parseOptions(raw []any) options {
	opts := options{}
	if len(raw) == 0 {
		return opts
	}
	m, _ := raw[0].(map[string]interface{})
	opts.Tabbable = jsxa11yutil.StringSliceOption(m["tabbable"])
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

var InteractiveSupportsFocusRule = rule.Rule{
	Name:   "jsx-a11y/interactive-supports-focus",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, rawOptions []any) rule.RuleListeners {
		if !utils.SourceFileMayHaveJSXInContext(ctx) {
			return nil
		}
		ruleCtx := ctx
		opts := getOptions(ruleCtx, rawOptions)
		elemSettings := jsxa11yutil.GetElementTypeSettings(ruleCtx)
		sourceText := ruleCtx.SourceFile.Text()

		check := func(node *ast.Node) {
			attrs := reactutil.GetJsxElementAttributes(node)
			if len(attrs) == 0 {
				return
			}
			elementType := elemSettings.ElementType(node)

			if !jsxa11yutil.IsDOMElement(elementType) {
				return
			}

			// Inherently interactive or inherently non-interactive DOM elements
			// always bail out regardless of attributes; checking these O(1)
			// schema lookups first avoids scanning attributes on buttons,
			// inputs, links, list items, paragraphs, images, etc.
			if jsxa11yutil.IsInteractiveElement(elementType, attrs) ||
				jsxa11yutil.IsNonInteractiveElement(elementType, attrs) {
				return
			}

			// The rule only reports elements carrying a literal interactive
			// `role` attribute AND a direct interactive event handler.
			roleAttr := jsxa11yutil.FindAttributeByName(attrs, "role")
			if roleAttr == nil {
				return
			}

			if !jsxa11yutil.HasAnyJsxPropStrictSet(attrs, &jsxa11yutil.InteractiveEventHandlerSet) {
				return
			}

			// Extract the literal role once for presentation, interactive,
			// non-interactive, and diagnostic-message checks. Mirrors upstream's
			// `getLiteralPropValue(getProp(attributes, 'role'))`.
			role, ok := jsxa11yutil.LiteralPropStringValue(roleAttr)
			if !ok {
				return
			}
			if role == "presentation" || role == "none" {
				return
			}
			if !jsxa11yutil.RoleIsInteractive(role) || jsxa11yutil.RoleIsNonInteractive(role) {
				return
			}

			if jsxa11yutil.IsDisabledElement(attrs) {
				return
			}

			if jsxa11yutil.IsHiddenFromScreenReaderFromTagAttrs(elementType, attrs) {
				return
			}

			if jsxa11yutil.HasUpstreamTabIndexValue(attrs, sourceText) {
				return
			}

			tagName := reactutil.GetJsxTagName(node)
			if tagName == nil {
				// Defensive: every JSX opening / self-closing element has a
				// tag-name node in legal source. Skip rather than crash.
				return
			}

			if slices.Contains(opts.Tabbable, role) {
				ruleCtx.ReportNodeWithDeferredSuggestions(node, rule.RuleMessage{
					Id:          "tabbable",
					Description: fmt.Sprintf("Elements with the '%s' interactive role must be tabbable.", role),
				}, func() []rule.RuleSuggestion {
					return []rule.RuleSuggestion{
						{
							Message: rule.RuleMessage{
								Id:          "tabIndexZero",
								Description: suggestionInsertTabIndexZeroDesc,
							},
							FixesArr: []rule.RuleFix{rule.RuleFixInsertAfter(tagName, " tabIndex={0}")},
						},
					}
				})
				return
			}

			ruleCtx.ReportNodeWithDeferredSuggestions(node, rule.RuleMessage{
				Id:          "focusable",
				Description: fmt.Sprintf("Elements with the '%s' interactive role must be focusable.", role),
			}, func() []rule.RuleSuggestion {
				return []rule.RuleSuggestion{
					{
						Message: rule.RuleMessage{
							Id:          "tabIndexZero",
							Description: suggestionInsertTabIndexZeroDesc,
						},
						FixesArr: []rule.RuleFix{rule.RuleFixInsertAfter(tagName, " tabIndex={0}")},
					},
					{
						Message: rule.RuleMessage{
							Id:          "tabIndexNegOne",
							Description: suggestionInsertTabIndexNegOneDesc,
						},
						FixesArr: []rule.RuleFix{rule.RuleFixInsertAfter(tagName, " tabIndex={-1}")},
					},
				}
			})
		}

		return rule.RuleListeners{
			ast.KindJsxOpeningElement:     check,
			ast.KindJsxSelfClosingElement: check,
		}
	},
}
