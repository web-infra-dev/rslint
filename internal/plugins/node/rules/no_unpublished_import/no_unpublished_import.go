package no_unpublished_import

import (
	_ "embed"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/plugins/node/nodeutil"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils/moduleresolver"
	"github.com/web-infra-dev/rslint/internal/utils/modules"
)

//go:embed no_unpublished_import.schema.json
var schemaJSON []byte

// https://github.com/eslint-community/eslint-plugin-n/blob/v18.3.0/lib/rules/no-unpublished-import.js
var NoUnpublishedImportRule = rule.Rule{
	Name:   "node/no-unpublished-import",
	Schema: rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		fileName := ctx.SourceFile.FileName().AsString()
		if fileName == "<input>" || len(modules.Collect(ctx.SourceFile, modules.ESModuleReferences)) == 0 {
			return nil
		}
		// Copy after early exits so ctx does not escape on the fast path.
		ruleCtx := ctx
		var opts map[string]any
		if len(options) > 0 {
			opts, _ = options[0].(map[string]any)
		}
		ignoreTypeImport, _ := opts["ignoreTypeImport"].(bool)
		var publication *nodeutil.PublicationCheck
		var p *program.Program
		publicationChecked := false
		var resolutionOptions [2]*moduleresolver.PreparedOptions
		var unpublished [2]map[string]bool
		return nodeutil.VisitImports(ruleCtx, nodeutil.ImportVisitorOptions{IgnoreTypeImport: ignoreTypeImport}, func(source *ast.Node, specifier string, typeOnly bool) {
			if !publicationChecked {
				publicationChecked = true
				publication = nodeutil.NewPublicationCheck(ruleCtx, options)
				if publication != nil {
					p = program.FromContext(&ruleCtx)
				}
			}
			if publication == nil {
				return
			}
			name, resource := nodeutil.ImportModuleName(specifier)
			if name != "" {
				if !publication.IsUnpublishedDependency(name) {
					return
				}
			} else {
				index := 0
				if typeOnly {
					index = 1
				}
				ignored, checked := unpublished[index][resource]
				if !checked {
					if resolutionOptions[index] == nil {
						resolutionOptions[index] = nodeutil.PreparedImportResolutionOptions(ruleCtx, typeOnly, opts)
						unpublished[index] = map[string]bool{}
					}
					target := nodeutil.PreparedImportFilePath(p, resource, fileName, typeOnly, resolutionOptions[index])
					ignored = publication.IsUnpublishedFile(target)
					// Options and package metadata stay fixed within this file.
					// Type imports can resolve differently; each occurrence still reports.
					unpublished[index][resource] = ignored
				}
				if !ignored {
					return
				}
				name = specifier
			}
			ruleCtx.ReportNode(source, rule.RuleMessage{
				Id: "notPublished", Description: `"` + name + `" is not published.`,
				Data: map[string]string{"name": name},
			})
		})
	},
}
