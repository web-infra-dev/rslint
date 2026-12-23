package no_empty_pattern

import (
	_ "embed"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

//go:embed no_empty_pattern.schema.json
var schemaJSON []byte

// https://eslint.org/docs/latest/rules/no-empty-pattern
var NoEmptyPatternRule = rule.Rule{
	Name:   "no-empty-pattern",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		opts := parseOptions(options)

		return rule.RuleListeners{
			ast.KindObjectBindingPattern: func(node *ast.Node) {
				bp := node.AsBindingPattern()
				if bp == nil {
					return
				}

				// Check if it has any elements
				if bp.Elements != nil && len(bp.Elements.Nodes) > 0 {
					return
				}

				// Allow empty object patterns as parameters if option is set
				if opts.allowObjectPatternsAsParameters && isParameterWithEmptyDefault(node) {
					return
				}

				ctx.ReportNode(node, rule.RuleMessage{
					Id:          "unexpected",
					Description: "Unexpected empty object pattern.",
				})
			},

			ast.KindArrayBindingPattern: func(node *ast.Node) {
				bp := node.AsBindingPattern()
				if bp == nil {
					return
				}

				// Check if it has any elements
				if bp.Elements != nil && len(bp.Elements.Nodes) > 0 {
					return
				}

				ctx.ReportNode(node, rule.RuleMessage{
					Id:          "unexpected",
					Description: "Unexpected empty array pattern.",
				})
			},

			ast.KindObjectLiteralExpression: func(node *ast.Node) {
				objLit := node.AsObjectLiteralExpression()
				if objLit == nil || (objLit.Properties != nil && len(objLit.Properties.Nodes) > 0) {
					return
				}
				if !utils.IsInDestructuringAssignment(node) {
					return
				}
				ctx.ReportNode(node, rule.RuleMessage{
					Id:          "unexpected",
					Description: "Unexpected empty object pattern.",
				})
			},

			ast.KindArrayLiteralExpression: func(node *ast.Node) {
				arrLit := node.AsArrayLiteralExpression()
				if arrLit == nil || (arrLit.Elements != nil && len(arrLit.Elements.Nodes) > 0) {
					return
				}
				if !utils.IsInDestructuringAssignment(node) {
					return
				}
				ctx.ReportNode(node, rule.RuleMessage{
					Id:          "unexpected",
					Description: "Unexpected empty array pattern.",
				})
			},
		}
	},
}

// isParameterWithEmptyDefault checks if the binding pattern is a function parameter,
// either directly (function foo({}) {}) or with an empty object default (function foo({} = {}) {}).
// Matches ESLint's behavior: only allows when the default value is specifically {}.
func isParameterWithEmptyDefault(node *ast.Node) bool {
	parent := node.Parent
	if parent == nil {
		return false
	}

	// Direct parameter without default: function foo({}) {}
	if parent.Kind == ast.KindParameter {
		param := parent.AsParameterDeclaration()
		// No initializer — direct empty pattern as parameter
		if param.Initializer == nil {
			return true
		}
		// Has initializer — only allow if it's an empty object literal {}
		return isEmptyObjectLiteral(param.Initializer)
	}

	return false
}

// isEmptyObjectLiteral checks if a node is an empty object literal expression {}.
func isEmptyObjectLiteral(node *ast.Node) bool {
	if node == nil || node.Kind != ast.KindObjectLiteralExpression {
		return false
	}
	objLit := node.AsObjectLiteralExpression()
	return objLit.Properties == nil || len(objLit.Properties.Nodes) == 0
}

type emptyPatternOptions struct {
	allowObjectPatternsAsParameters bool
}

func parseOptions(options []any) emptyPatternOptions {
	result := emptyPatternOptions{
		allowObjectPatternsAsParameters: false,
	}
	if len(options) == 0 {
		return result
	}

	optsMap, _ := options[0].(map[string]any)
	if allow, ok := optsMap["allowObjectPatternsAsParameters"].(bool); ok {
		result.allowObjectPatternsAsParameters = allow
	}

	return result
}
