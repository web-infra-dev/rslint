package no_new_wrappers

import (
	"fmt"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

// https://eslint.org/docs/latest/rules/no-new-wrappers
var wrapperObjects = map[string]bool{
	"String":  true,
	"Number":  true,
	"Boolean": true,
}

var NoNewWrappersRule = rule.Rule{
	Name:   "no-new-wrappers",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !utils.SourceFileMayHaveAnyIdentifier(ctx.SourceFile, "String", "Number", "Boolean") {
			return nil
		}
		ruleCtx := ctx
		return rule.RuleListeners{
			ast.KindNewExpression: func(node *ast.Node) {
				newExpr := node.AsNewExpression()
				if newExpr == nil {
					return
				}

				callee := newExpr.Expression
				if callee == nil || callee.Kind != ast.KindIdentifier {
					return
				}

				name := callee.Text()
				if !wrapperObjects[name] {
					return
				}

				// If the name is shadowed by a local declaration, it's not the
				// global built-in — skip reporting.
				if utils.IsShadowed(callee, name) {
					return
				}

				// A config `/* global String: off */` / `languageOptions.globals`
				// entry un-declares the builtin, so it no longer resolves to a
				// known global — ESLint's `getVariableByName` would return
				// undefined and the rule stays silent.
				if !ruleCtx.Globals.Access(name).IsDeclared() {
					return
				}

				ruleCtx.ReportNode(node, rule.RuleMessage{
					Id:          "noConstructor",
					Description: fmt.Sprintf("Do not use %s as a constructor.", name),
				})
			},
		}
	},
}
