package no_restricted_require

import (
	_ "embed"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/plugins/node/nodeutil"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils/moduleresolver"
)

//go:embed no_restricted_require.schema.json
var schemaJSON []byte

// https://github.com/eslint-community/eslint-plugin-n/blob/v18.3.0/lib/rules/no-restricted-require.js
var NoRestrictedRequireRule = rule.Rule{
	Name:   "node/no-restricted-require",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if len(options) == 0 || !nodeutil.MayHaveRequire(ctx.SourceFile) {
			return nil
		}
		restrictions := nodeutil.ParseRestrictions(ctx, options)
		if len(restrictions) == 0 {
			return nil
		}
		// Copy after early exits so ctx does not escape on the fast path.
		ruleCtx := ctx
		return rule.RuleListeners{
			rule.ListenerOnExit(ast.KindEndOfFile): func(*ast.Node) {
				var resolution *moduleresolver.Options
				for _, target := range nodeutil.CollectRequireTargets(ruleCtx) {
					message := restrictions.Match(target.Name, func() string {
						if program.FromContext(&ruleCtx) == nil {
							return ""
						}
						if resolution == nil {
							options := nodeutil.RequireResolutionOptions(ruleCtx, nil)
							resolution = &options
						}
						return nodeutil.RequireFilePath(program.FromContext(&ruleCtx), target.Name, ruleCtx.SourceFile.FileName().AsString(), *resolution)
					})
					if message != nil {
						ruleCtx.ReportNode(target.Node, *message)
					}
				}
			},
		}
	},
}
