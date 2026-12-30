package jsx_boolean_value

import (
	_ "embed"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/web-infra-dev/rslint/internal/plugins/react/reactutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

//go:embed jsx_boolean_value.schema.json
var schemaJSON []byte

type booleanValueOptions struct {
	mode                   string
	exceptions             map[string]bool
	assumeUndefinedIsFalse bool
}

var defaultBooleanValueOptions = booleanValueOptions{
	mode: "never",
}

func getBooleanValueOptions(ctx rule.RuleContext, options []any) booleanValueOptions {
	if len(options) == 0 {
		return defaultBooleanValueOptions
	}
	return rule.CachedByOptions(ctx, options, func() booleanValueOptions {
		opts := defaultBooleanValueOptions
		// Parse options: first element is mode string, second is options object
		if m, ok := options[0].(string); ok {
			opts.mode = m
		}
		if len(options) > 1 {
			if optsObj, ok := options[1].(map[string]interface{}); ok {
				// ESLint schema: when mode is "always", exceptions are in "never" key and vice versa
				exKey := "always"
				if opts.mode == "always" {
					exKey = "never"
				}
				if exList, ok := optsObj[exKey]; ok {
					if exArr, ok := exList.([]interface{}); ok {
						opts.exceptions = make(map[string]bool, len(exArr))
						for _, item := range exArr {
							if name, ok := item.(string); ok {
								opts.exceptions[name] = true
							}
						}
					}
				}
				opts.assumeUndefinedIsFalse, _ = optsObj["assumeUndefinedIsFalse"].(bool)
			}
		}
		return opts
	})
}

var JsxBooleanValueRule = rule.Rule{
	Name:   "react/jsx-boolean-value",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !reactutil.SourceFileMayHaveJSX(ctx.SourceFile) {
			return nil
		}
		ruleCtx := ctx
		opts := getBooleanValueOptions(ruleCtx, options)
		mode := opts.mode
		exceptions := opts.exceptions
		assumeUndefinedIsFalse := opts.assumeUndefinedIsFalse

		return rule.RuleListeners{
			ast.KindJsxAttribute: func(node *ast.Node) {
				attr := node.AsJsxAttribute()
				nameNode := attr.Name()
				if nameNode == nil {
					return
				}

				propName := ""
				if nameNode.Kind == ast.KindIdentifier {
					propName = nameNode.AsIdentifier().Text
				} else {
					trimmed := utils.TrimNodeTextRange(ruleCtx.SourceFile, nameNode)
					propName = ruleCtx.SourceFile.Text()[trimmed.Pos():trimmed.End()]
				}

				// Determine effective mode for this prop (considering exceptions)
				effectiveMode := mode
				if exceptions != nil && exceptions[propName] {
					if mode == "always" {
						effectiveMode = "never"
					} else {
						effectiveMode = "always"
					}
				}

				initializer := attr.Initializer

				if effectiveMode == "never" {
					// In "never" mode: attribute should NOT have ={true}
					if initializer != nil && isExpressionTrue(initializer) {
						ruleCtx.ReportNodeWithDeferredFixes(node, rule.RuleMessage{
							Id:          "omitBoolean",
							Description: "Value must be omitted for boolean attribute `" + propName + "`",
						}, func() []rule.RuleFix {
							// Fix: remove the ={true} part
							// The initializer starts at `=` and ends after `}`
							return []rule.RuleFix{
								{
									Text:  "",
									Range: core.NewTextRange(nameNode.End(), initializer.End()),
								},
							}
						})
					}

					// In "never" mode with assumeUndefinedIsFalse: if ={false}, suggest removing the entire prop
					if assumeUndefinedIsFalse && initializer != nil && isExpressionFalse(initializer) {
						ruleCtx.ReportNodeWithDeferredFixes(node, rule.RuleMessage{
							Id:          "omitPropAndBoolean",
							Description: "Value must be omitted for `false` attribute: `" + propName + "`",
						}, func() []rule.RuleFix {
							trimmed := utils.TrimNodeTextRange(ruleCtx.SourceFile, node)

							// Also remove any leading whitespace before the attribute
							text := ruleCtx.SourceFile.Text()
							start := trimmed.Pos()
							for start > 0 && (text[start-1] == ' ' || text[start-1] == '\t') {
								start--
							}
							return []rule.RuleFix{
								{
									Text:  "",
									Range: core.NewTextRange(start, trimmed.End()),
								},
							}
						})
					}
				} else {
					// In "always" mode: attribute should have ={true}
					if initializer == nil {
						ruleCtx.ReportNodeWithDeferredFixes(node, rule.RuleMessage{
							Id:          "setBoolean",
							Description: "Value must be set for boolean attribute `" + propName + "`",
						}, func() []rule.RuleFix {
							// Fix: add ={true} after the attribute name
							nameEnd := nameNode.End()
							return []rule.RuleFix{
								{
									Text:  "={true}",
									Range: core.NewTextRange(nameEnd, nameEnd),
								},
							}
						})
					}
				}
			},
		}
	},
}

// isExpressionTrue checks if the initializer is `={true}`.
func isExpressionTrue(initializer *ast.Node) bool {
	if initializer.Kind != ast.KindJsxExpression {
		return false
	}
	expr := initializer.AsJsxExpression().Expression
	if expr == nil {
		return false
	}
	return expr.Kind == ast.KindTrueKeyword
}

// isExpressionFalse checks if the initializer is `={false}`.
func isExpressionFalse(initializer *ast.Node) bool {
	if initializer.Kind != ast.KindJsxExpression {
		return false
	}
	expr := initializer.AsJsxExpression().Expression
	if expr == nil {
		return false
	}
	return expr.Kind == ast.KindFalseKeyword
}
