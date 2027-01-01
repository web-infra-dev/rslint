package jsx_no_duplicate_props

import (
	_ "embed"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/plugins/react/reactutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
)

//go:embed jsx_no_duplicate_props.schema.json
var schemaJSON []byte

var JsxNoDuplicatePropsRule = rule.Rule{
	Name:   "react/jsx-no-duplicate-props",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !utils.SourceFileMayHaveJSXInContext(ctx) {
			return nil
		}
		ruleCtx := ctx
		ignoreCase := false
		if len(options) > 0 {
			optsMap, _ := options[0].(map[string]interface{})
			ignoreCase, _ = optsMap["ignoreCase"].(bool)
		}

		check := func(node *ast.Node) {
			attrs := reactutil.GetJsxElementAttributes(node)
			if len(attrs) == 0 {
				return
			}

			seen := map[string]struct{}{}
			for _, attr := range attrs {
				// Spread attributes ({...x}) are filtered here; duplicate tracking
				// across a spread continues to flag names seen before the spread,
				// matching upstream eslint-plugin-react.
				if !ast.IsJsxAttribute(attr) {
					continue
				}
				nameNode := attr.AsJsxAttribute().Name()
				if nameNode == nil {
					continue
				}
				// Upstream: `if (typeof decl.name.name !== 'string') return;` —
				// JSXNamespacedName's `.name` is a JSXIdentifier node, not a
				// string, so namespaced attributes (e.g. `a:b`) are skipped
				// entirely and do not participate in duplicate tracking.
				if nameNode.Kind != ast.KindIdentifier {
					continue
				}
				name := nameNode.AsIdentifier().Text
				if ignoreCase {
					name = ecmascript.StringToLowerCase(name)
				}
				if _, dup := seen[name]; dup {
					ruleCtx.ReportNode(attr, rule.RuleMessage{
						Id:          "noDuplicateProps",
						Description: "No duplicate props allowed",
					})
					continue
				}
				seen[name] = struct{}{}
			}
		}

		return rule.RuleListeners{
			ast.KindJsxOpeningElement:     check,
			ast.KindJsxSelfClosingElement: check,
		}
	},
}
