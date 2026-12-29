package no_template_curly_in_string

import (
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
)

var unexpectedTemplateExpressionMessage = rule.RuleMessage{
	Id:          "unexpectedTemplateExpression",
	Description: "Unexpected template string expression.",
}

// containsTemplateCurly reports whether text matches `\$\{[^}]+\}` linearly
// without allocations. Callers must pass the decoded StringLiteral.Text rather
// than raw source text so escapes like `"\u0024{a}"` are still matched.
func containsTemplateCurly(text string) bool {
	for {
		start := strings.Index(text, "${")
		if start < 0 {
			return false
		}
		rest := text[start+2:]
		closeIdx := strings.IndexByte(rest, '}')
		if closeIdx < 0 {
			return false
		}
		if closeIdx > 0 {
			return true
		}
		text = rest[1:]
	}
}

// https://eslint.org/docs/latest/rules/no-template-curly-in-string
var NoTemplateCurlyInStringRule = rule.Rule{
	Name:   "no-template-curly-in-string",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		return rule.RuleListeners{
			ast.KindStringLiteral: func(node *ast.Node) {
				expr := node.AsStringLiteral()
				if containsTemplateCurly(expr.Text) {
					ctx.ReportNode(node, unexpectedTemplateExpressionMessage)
				}
			},
		}
	},
}
