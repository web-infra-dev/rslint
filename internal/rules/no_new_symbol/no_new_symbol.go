package no_new_symbol

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

// https://eslint.org/docs/latest/rules/no-new-symbol
var NoNewSymbolRule = rule.Rule{
	Name:   "no-new-symbol",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !utils.SourceFileMayHaveIdentifier(ctx.SourceFile, "Symbol") {
			return nil
		}
		ruleCtx := ctx
		return rule.RuleListeners{
			ast.KindNewExpression: func(node *ast.Node) {
				expr := node.Expression()
				if expr == nil || expr.Kind != ast.KindIdentifier || expr.Text() != "Symbol" {
					return
				}

				// Use scope-based shadowing analysis (not TypeChecker) because
				// TypeChecker resolves `new Symbol()` to the global SymbolConstructor
				// even when Symbol is locally shadowed by let/const/function/class,
				// due to declaration merging with lib.d.ts types. IsShadowed
				// correctly mirrors ESLint's scope-based behavior.
				if utils.IsShadowed(expr, "Symbol") {
					return
				}

				// A config `/* global Symbol: off */` / `languageOptions.globals`
				// entry un-declares the builtin, so `Symbol` no longer resolves to
				// a known global — ESLint's `globalScope.set.get("Symbol")` would
				// be undefined and the rule stays silent.
				if !ruleCtx.Globals.Access("Symbol").IsDeclared() {
					return
				}

				ruleCtx.ReportNode(expr, rule.RuleMessage{
					Id:          "noNewSymbol",
					Description: "`Symbol` cannot be called as a constructor.",
				})
			},
		}
	},
}
