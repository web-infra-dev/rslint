package no_require_imports

import (
	_ "embed"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	esregexp "github.com/web-infra-dev/rslint/internal/utils/ecmascript/regexp"
)

//go:embed no_require_imports.schema.json
var schemaJSON []byte

// getStaticStringValue extracts static string value from literal or template
func getStaticStringValue(node *ast.Node) (string, bool) {
	if node == nil {
		return "", false
	}
	switch node.Kind {
	case ast.KindStringLiteral:
		return node.AsStringLiteral().Text, true
	case ast.KindTemplateExpression:
		// Only handle simple template literals without expressions
		te := node.AsTemplateExpression()
		if te.TemplateSpans == nil || len(te.TemplateSpans.Nodes) == 0 {
			return te.Head.Text(), true
		}
	case ast.KindNoSubstitutionTemplateLiteral:
		// Handle simple template literals `string`
		return node.AsNoSubstitutionTemplateLiteral().Text, true
	}
	return "", false
}

var noRequireImportsMessage = rule.RuleMessage{
	Id:          "noRequireImports",
	Description: "A `require()` style import is forbidden.",
}

type parsedOptions struct {
	allowAsImport bool
	allowPatterns []*esregexp.RegExp
}

func (o parsedOptions) isImportPathAllowed(importPath string) bool {
	for _, pattern := range o.allowPatterns {
		if pattern.TestOrTimeout(importPath) {
			return true
		}
	}
	return false
}

func getParsedOptions(ctx rule.RuleContext, options []any) parsedOptions {
	if len(options) == 0 {
		return parsedOptions{}
	}
	return rule.CachedByOptions(ctx, options, func() parsedOptions {
		var opts parsedOptions
		optsMap, _ := options[0].(map[string]any)
		opts.allowAsImport, _ = optsMap["allowAsImport"].(bool)
		if allow, ok := optsMap["allow"].([]any); ok {
			for _, rawPattern := range allow {
				pattern, ok := rawPattern.(string)
				if !ok {
					continue
				}
				if compiled, err := esregexp.Compile(pattern, "u"); err == nil {
					opts.allowPatterns = append(opts.allowPatterns, compiled)
				}
			}
		}
		return opts
	})
}

var NoRequireImportsRule = rule.CreateRule(rule.Rule{
	Name:   "no-require-imports",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !utils.SourceFileMayHaveIdentifier(ctx.SourceFile, "require") {
			return nil
		}

		// Copy after early exit so ctx does not escape on the fast path.
		ruleCtx := ctx
		opts := getParsedOptions(ruleCtx, options)

		return rule.RuleListeners{
			ast.KindCallExpression: func(node *ast.Node) {
				callExpr := node.AsCallExpression()
				requireIdentifier := callExpr.Expression
				if !ast.IsIdentifier(requireIdentifier) || requireIdentifier.AsIdentifier().Text != "require" {
					return
				}

				// Check if first argument matches allowed patterns
				if len(opts.allowPatterns) > 0 && callExpr.Arguments != nil && len(callExpr.Arguments.Nodes) > 0 {
					if argValue, ok := getStaticStringValue(callExpr.Arguments.Nodes[0]); ok && opts.isImportPathAllowed(argValue) {
						return
					}
				}

				// Ignore user-land bindings named require. Resolve follows the
				// binder's lexical scope chain, while the declaration-in-file check
				// keeps ambient/config globals classified as the CommonJS require.
				if symbol := ruleCtx.Refs.Resolve(requireIdentifier); utils.IsValueSymbolDeclaredInFile(symbol, ruleCtx.SourceFile) {
					return
				}

				ruleCtx.ReportNode(node, noRequireImportsMessage)
			},

			ast.KindExternalModuleReference: func(node *ast.Node) {
				// Check if allowAsImport is true and parent is TSImportEqualsDeclaration
				if opts.allowAsImport && node.Parent != nil &&
					node.Parent.Kind == ast.KindImportEqualsDeclaration {
					return
				}

				// Check if expression matches allowed patterns
				if len(opts.allowPatterns) > 0 {
					extModRef := node.AsExternalModuleReference()
					if argValue, ok := getStaticStringValue(extModRef.Expression); ok && opts.isImportPathAllowed(argValue) {
						return
					}
				}

				ruleCtx.ReportNode(node, noRequireImportsMessage)
			},
		}
	},
})
