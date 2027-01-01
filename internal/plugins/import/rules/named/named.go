package named

import (
	_ "embed"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	import_utils "github.com/web-infra-dev/rslint/internal/plugins/import/utils"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/modules"
)

//go:embed named.schema.json
var optionsSchema []byte

// https://github.com/import-js/eslint-plugin-import/blob/v2.32.0/src/rules/named.js
var NamedRule = rule.Rule{
	Name:                     "import/named",
	RequiresCrossFileAST:     true,
	RequiresModuleResolution: true,
	Schema:                   rule.NewSchema(optionsSchema),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		commonjs := false
		if len(options) > 0 {
			if option, ok := options[0].(map[string]any); ok {
				commonjs, _ = option["commonjs"].(bool)
			}
		}
		var index *import_utils.ModuleIndex
		lookupFor := func(source *ast.Node) import_utils.ExportLookup {
			if !program.FromContext(&ctx).IsValid() || ctx.SourceFile == nil {
				return import_utils.ExportLookup{}
			}
			if index == nil {
				index = import_utils.IndexFor(ctx)
			}
			return index.ResolveExportLookup(ctx, modules.SourceFromSpecifier(source))
		}
		check := func(lookup *import_utils.ExportLookup, source, name *ast.Node) {
			found, path := lookup.Find(name.Text())
			if found || len(path) == 0 {
				return
			}
			message := fmt.Sprintf("%s not found in '%s'", name.Text(), source.Text())
			if len(path) > 1 {
				relPath := make([]string, len(path))
				baseDir := filepath.Dir(ctx.SourceFile.FileName().AsString())
				for i, file := range path {
					if relative, err := filepath.Rel(baseDir, file); err == nil {
						relPath[i] = relative
					} else {
						relPath[i] = file
					}
				}
				message = fmt.Sprintf("%s not found via %s", name.Text(), strings.Join(relPath, " -> "))
			}
			// Upstream uses literal messages and has no message IDs.
			ctx.ReportNode(name, rule.RuleMessage{Description: message})
		}
		checkImport := func(node *ast.Node) {
			decl := node.AsImportDeclaration()
			if decl.ImportClause == nil {
				return
			}
			clause := decl.ImportClause.AsImportClause()
			if clause.IsTypeOnly() || clause.NamedBindings == nil || clause.NamedBindings.Kind != ast.KindNamedImports {
				return
			}
			var lookup import_utils.ExportLookup
			resolved := false
			for _, node := range clause.NamedBindings.AsNamedImports().Elements.Nodes {
				if !node.AsImportSpecifier().IsTypeOnly {
					if !resolved {
						lookup = lookupFor(decl.ModuleSpecifier)
						resolved = true
					}
					check(&lookup, decl.ModuleSpecifier, node.PropertyNameOrName())
				}
			}
		}
		listeners := rule.RuleListeners{
			ast.KindImportDeclaration:   checkImport,
			ast.KindJSImportDeclaration: checkImport,
			ast.KindExportDeclaration: func(node *ast.Node) {
				decl := node.AsExportDeclaration()
				if decl.IsTypeOnly || decl.ModuleSpecifier == nil || decl.ExportClause == nil || decl.ExportClause.Kind != ast.KindNamedExports {
					return
				}
				elements := decl.ExportClause.AsNamedExports().Elements.Nodes
				if len(elements) == 0 {
					return
				}
				lookup := lookupFor(decl.ModuleSpecifier)
				for _, specifier := range elements {
					// Upstream skips declaration-level type exports, but still
					// checks inline `export { type Name } from` specifiers.
					check(&lookup, decl.ModuleSpecifier, specifier.PropertyNameOrName())
				}
			},
		}
		if commonjs {
			listeners[ast.KindVariableDeclaration] = func(node *ast.Node) {
				decl := node.AsVariableDeclaration()
				if decl.Name().Kind != ast.KindObjectBindingPattern {
					return
				}
				init := utils.ESTreeRuntimeExpression(decl.Initializer)
				if init == nil || init.Kind != ast.KindCallExpression || init.Flags&ast.NodeFlagsOptionalChain != 0 {
					return
				}
				source := import_utils.CommonJSRequireSource(init.AsCallExpression())
				if source == nil {
					return
				}
				var lookup import_utils.ExportLookup
				resolved := false
				for _, node := range decl.Name().AsBindingPattern().Elements.Nodes {
					binding := node.AsBindingElement()
					if binding.DotDotDotToken != nil {
						continue
					}
					key := node.PropertyNameOrName()
					if key.Kind == ast.KindComputedPropertyName {
						key = utils.ESTreeRuntimeExpression(key.AsComputedPropertyName().Expression)
					}
					if key.Kind == ast.KindIdentifier {
						if !resolved {
							lookup = lookupFor(source)
							resolved = true
						}
						check(&lookup, source, key)
					}
				}
			}
		}
		return listeners
	},
}
