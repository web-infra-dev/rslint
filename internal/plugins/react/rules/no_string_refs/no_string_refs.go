package no_string_refs

import (
	_ "embed"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/plugins/react/reactutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

//go:embed no_string_refs.schema.json
var schemaJSON []byte

var NoStringRefsRule = rule.Rule{
	Name:   "react/no-string-refs",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		detectTemplateLiterals := false
		if len(options) > 0 {
			optsMap, _ := options[0].(map[string]interface{})
			detectTemplateLiterals, _ = optsMap["noTemplateLiterals"].(bool)
		}

		settings := reactutil.GetReactSettings(ctx)
		// `this.refs` is writable in React 18.3.0 and later, so only check on versions < 18.3.0.
		// When `react.version` is absent, `react.defaultVersion` is used before
		// falling back to "latest" (999.999.999), which disables the check.
		checkRefsUsage := settings.VersionLessThan(18, 3, 0)
		hasRef := utils.SourceFileMayHaveJSXInContext(ctx) && utils.SourceFileMayHaveIdentifierInContext(ctx, "ref")
		hasRefs := checkRefsUsage && utils.SourceFileMayHaveIdentifierInContext(ctx, "refs")
		if !hasRef && !hasRefs {
			return nil
		}
		// Copy after early exit so ctx does not escape on the fast path.
		ruleCtx := ctx

		listeners := make(rule.RuleListeners, 2)
		if hasRefs {
			pragma := settings.EffectivePragma(ruleCtx)
			createClass := settings.CreateClass
			listeners[ast.KindPropertyAccessExpression] = func(node *ast.Node) {
				prop := node.AsPropertyAccessExpression()
				if ast.SkipParentheses(prop.Expression).Kind != ast.KindThisKeyword {
					return
				}
				name := prop.Name()
				if name == nil || name.Kind != ast.KindIdentifier || name.AsIdentifier().Text != "refs" {
					return
				}
				if !reactutil.IsInsideReactComponent(node, pragma, createClass) {
					return
				}
				ruleCtx.ReportNode(node, rule.RuleMessage{
					Id:          "thisRefsDeprecated",
					Description: "Using this.refs is deprecated.",
				})
			}
		}

		if hasRef {
			reportStringRef := func(node *ast.Node) {
				ruleCtx.ReportNode(node, rule.RuleMessage{
					Id:          "stringInRefDeprecated",
					Description: "Using string literals in ref attributes is deprecated.",
				})
			}
			listeners[ast.KindJsxAttribute] = func(node *ast.Node) {
				attr := node.AsJsxAttribute()
				name := attr.Name()
				if name == nil || name.Kind != ast.KindIdentifier || name.AsIdentifier().Text != "ref" {
					return
				}
				init := attr.Initializer
				if init == nil {
					return
				}
				switch init.Kind {
				case ast.KindStringLiteral:
					reportStringRef(node)
				case ast.KindJsxExpression:
					expr := init.AsJsxExpression().Expression
					if expr == nil {
						return
					}
					// Unwrap parens so `ref={('x')}` reports (ESTree flattens
					// parens; tsgo preserves them). We deliberately do NOT
					// unwrap TypeScript wrappers such as AsExpression /
					// NonNullExpression / SatisfiesExpression: eslint-plugin-react
					// (under @typescript-eslint/parser) only matches when
					// `expression.type === 'Literal'`, and those wrappers make
					// the outer type something else, so upstream does not report
					// `ref={'x' as string}` / `ref={'x'!}`. We align with that.
					expr = ast.SkipParentheses(expr)
					switch expr.Kind {
					case ast.KindStringLiteral:
						reportStringRef(node)
					case ast.KindNoSubstitutionTemplateLiteral, ast.KindTemplateExpression:
						if detectTemplateLiterals {
							reportStringRef(node)
						}
					}
				}
			}
		}

		return listeners
	},
}
