package no_extraneous_require

import (
	_ "embed"
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/plugins/node/nodeutil"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils/moduleresolver"
	"github.com/web-infra-dev/rslint/internal/utils/packagejson"
)

//go:embed no_extraneous_require.schema.json
var schemaJSON []byte

// https://github.com/eslint-community/eslint-plugin-n/blob/v18.3.0/lib/rules/no-extraneous-require.js
var NoExtraneousRequireRule = rule.Rule{
	Name:   "node/no-extraneous-require",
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
				var p *program.Program
				var pkg *packagejson.Package
				var allowed []string
				pkgChecked := false
				var resolution *moduleresolver.PreparedOptions
				targets := map[string]string{}
				for _, target := range nodeutil.CollectRequireTargets(ruleCtx) {
					specifier := target.Name
					name, found := targets[specifier]
					if !found {
						var resource string
						name, resource = nodeutil.ImportModuleName(specifier)
						if name != "" {
							if !pkgChecked {
								pkgChecked = true
								p = program.FromContext(&ruleCtx)
								if p != nil {
									pkg = packagejson.FindNearestValid(p, fileName)
								}
								if pkg != nil {
									allowed = nodeutil.StringListSetting("allowModules", opts, ruleCtx.Settings)
								}
							}
							if p == nil || pkg == nil {
								return
							}
							if nodeutil.AllowsDependency(p, pkg, name) || slices.Contains(allowed, name) || nodeutil.HasTypeScriptAlias(p, fileName, resource) {
								name = ""
							}
						}
						if name != "" {
							if resolution == nil {
								resolution = nodeutil.PreparedRequireResolutionOptions(ruleCtx, opts)
							}
							if resolution.Resolve(p, resource, fileName).Path == "" {
								name = ""
							}
						}
						targets[specifier] = name
					}
					if name != "" {
						ruleCtx.ReportNode(target.Node, rule.RuleMessage{
							Id: "extraneous", Description: `"` + name + `" is extraneous.`,
							Data: map[string]string{"moduleName": name},
						})
					}
				}
			},
		}
	},
}
