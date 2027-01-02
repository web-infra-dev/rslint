package no_missing_require

import (
	_ "embed"
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/plugins/node/nodeutil"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils/moduleresolver"
	"github.com/web-infra-dev/rslint/internal/utils/modules"
)

//go:embed no_missing_require.schema.json
var schemaJSON []byte

// https://github.com/eslint-community/eslint-plugin-n/blob/v18.3.0/lib/rules/no-missing-require.js
var NoMissingRequireRule = rule.Rule{
	Name:   "node/no-missing-require",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !nodeutil.MayHaveRequireInContext(ctx) {
			return nil
		}
		fileName := ctx.SourceFile.FileName().AsString()
		if fileName == "<input>" {
			return nil
		}
		var opts map[string]any
		if len(options) > 0 {
			opts, _ = options[0].(map[string]any)
		}
		// Copy after early exits so ctx does not escape on the fast path.
		ruleCtx := ctx
		return rule.RuleListeners{
			rule.ListenerOnExit(ast.KindEndOfFile): func(*ast.Node) {
				allowed := nodeutil.StringListSetting("allowModules", opts, ruleCtx.Settings)
				var p *program.Program
				programChecked := false
				var resolution *moduleresolver.PreparedOptions
				resolveErrors := map[string]string{}
				for _, target := range nodeutil.CollectRequireTargets(ruleCtx) {
					if modules.IsNodeBuiltin(target.Name) {
						continue
					}
					resolveError, checked := resolveErrors[target.Name]
					if !checked {
						if len(allowed) > 0 {
							name, _ := nodeutil.ImportModuleName(target.Name)
							if name != "" && slices.Contains(allowed, name) {
								resolveErrors[target.Name] = ""
								continue
							}
						}
						if !programChecked {
							programChecked = true
							p = program.FromContext(&ruleCtx)
						}
						if p == nil {
							return
						}
						if resolution == nil {
							resolution = nodeutil.PreparedRequireResolutionOptions(ruleCtx, opts)
						}
						resolveError = nodeutil.PreparedRequireResolveError(p, target.Name, fileName, resolution)
						resolveErrors[target.Name] = resolveError
					}
					if resolveError != "" {
						ruleCtx.ReportNode(target.Node, rule.RuleMessage{
							Id: "notFound", Description: resolveError,
							Data: map[string]string{"resolveError": resolveError},
						})
					}
				}
			},
		}
	},
}
