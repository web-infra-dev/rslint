package no_console

import (
	_ "embed"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

//go:embed no_console.schema.json
var schemaJSON []byte

// https://eslint.org/docs/latest/rules/no-console
var NoConsoleRule = rule.Rule{
	Name:   "no-console",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !utils.SourceFileMayHaveIdentifier(ctx.SourceFile, "console") {
			return nil
		}
		ruleCtx := ctx
		opts := parseOptions(ruleCtx, options)

		reportIfConsole := func(node *ast.Node, consoleIdent *ast.Node, propertyName string) {
			// Check if this property is allowed
			if opts.isAllowed(propertyName) {
				return
			}

			// Check if console is shadowed by a local declaration.
			// TypeChecker is expected to always be available at runtime.
			if ruleCtx.TypeChecker != nil {
				symbol := ruleCtx.TypeChecker.GetSymbolAtLocation(consoleIdent)
				if symbol != nil {
					for _, declaration := range symbol.Declarations() {
						declarationSourceFile := ast.GetSourceFileOfNode(declaration)
						if declarationSourceFile != nil && declarationSourceFile == ruleCtx.SourceFile {
							return
						}
					}
				}
			}

			ruleCtx.ReportNode(node, rule.RuleMessage{
				Id:          "unexpected",
				Description: "Unexpected console statement.",
			})
		}

		checkDottedAccess := func(node *ast.Node) {
			object, property := utils.MemberExpressionParts(node)
			if object == nil || property == nil || object.Kind != ast.KindIdentifier || object.Text() != "console" {
				return
			}
			reportIfConsole(node, object, property.Text())
		}

		return rule.RuleListeners{
			// Handle console.log, console.warn, etc.
			ast.KindPropertyAccessExpression: checkDottedAccess,
			ast.KindQualifiedName:            checkDottedAccess,

			// Handle console["log"], console[foo], etc.
			ast.KindElementAccessExpression: func(node *ast.Node) {
				elemAccess := node.AsElementAccessExpression()
				if elemAccess == nil {
					return
				}

				if elemAccess.Expression.Kind != ast.KindIdentifier {
					return
				}

				objectName := elemAccess.Expression.AsIdentifier().Text
				if objectName != "console" {
					return
				}

				// Try to get static property name for allow-list check.
				// Dynamic access (e.g., console[foo]) is always reported since
				// we can't prove it's in the allow list.
				var propertyName string
				if elemAccess.ArgumentExpression != nil {
					switch elemAccess.ArgumentExpression.Kind {
					case ast.KindStringLiteral:
						propertyName = elemAccess.ArgumentExpression.AsStringLiteral().Text
					case ast.KindNoSubstitutionTemplateLiteral:
						propertyName = elemAccess.ArgumentExpression.AsNoSubstitutionTemplateLiteral().Text
					}
				}

				reportIfConsole(node, elemAccess.Expression, propertyName)
			},
		}
	},
}

type consoleOptions struct {
	allow map[string]bool
}

func (o consoleOptions) isAllowed(method string) bool {
	return o.allow[method]
}

func parseOptions(ctx rule.RuleContext, options []any) consoleOptions {
	if len(options) == 0 {
		return consoleOptions{}
	}
	return rule.CachedByOptions(ctx, options, func() consoleOptions {
		var result consoleOptions
		optsMap, _ := options[0].(map[string]any)
		if allowArr, ok := optsMap["allow"].([]any); ok && len(allowArr) > 0 {
			result.allow = make(map[string]bool, len(allowArr))
			for _, item := range allowArr {
				if str, ok := item.(string); ok {
					result.allow[str] = true
				}
			}
		}
		return result
	})
}
