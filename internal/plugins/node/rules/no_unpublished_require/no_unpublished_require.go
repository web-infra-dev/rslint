package no_unpublished_require

import (
	_ "embed"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/plugins/node/nodeutil"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils/moduleresolver"
	"github.com/web-infra-dev/rslint/internal/utils/modules"
)

//go:embed no_unpublished_require.schema.json
var schemaJSON []byte

// https://github.com/eslint-community/eslint-plugin-n/blob/v18.3.0/lib/rules/no-unpublished-require.js
var NoUnpublishedRequireRule = rule.Rule{
	Name:   "node/no-unpublished-require",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if !nodeutil.MayHaveRequireInContext(ctx) || ctx.SourceFile.FileName().AsString() == "<input>" {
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
				var publication *nodeutil.PublicationCheck
				publicationChecked := false
				var resolution *moduleresolver.PreparedOptions
				messages := map[string]*rule.RuleMessage{}
				for _, target := range nodeutil.CollectRequireTargets(ruleCtx) {
					if modules.IsNodeBuiltin(target.Name) {
						continue
					}
					if !publicationChecked {
						publicationChecked = true
						publication = nodeutil.NewPublicationCheck(ruleCtx, options)
					}
					if publication == nil {
						return
					}
					message, checked := messages[target.Name]
					if !checked {
						name, resource := nodeutil.ImportModuleName(target.Name)
						var ignored bool
						if name != "" {
							ignored = publication.IsUnpublishedDependency(name)
						} else {
							if resolution == nil {
								resolution = nodeutil.PreparedRequireResolutionOptions(ruleCtx, opts)
							}
							filePath := nodeutil.PreparedRequireFilePath(program.FromContext(&ruleCtx), resource, ruleCtx.SourceFile.FileName().AsString(), resolution)
							ignored = publication.IsUnpublishedFile(filePath)
						}
						if ignored {
							if name == "" {
								name = target.Name
							}
							message = &rule.RuleMessage{
								Id: "notPublished", Description: `"` + name + `" is not published.`,
								Data: map[string]string{"name": name},
							}
						}
						messages[target.Name] = message
					}
					if message != nil {
						ruleCtx.ReportNode(target.Node, *message)
					}
				}
			},
		}
	},
}
