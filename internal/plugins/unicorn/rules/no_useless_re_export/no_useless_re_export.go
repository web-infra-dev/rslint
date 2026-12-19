// Ported from eslint-plugin-unicorn v81.0.2; see LICENSE.
package no_useless_re_export

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils/modules"
)

const messageID = "no-useless-re-export"

var redundantExportMessage = rule.RuleMessage{
	Id:          messageID,
	Description: "This export is redundant because the same module is already exported with `export *`.",
}

type moduleRequest struct {
	specifier  string
	attributes string
}

var NoUselessReExportRule = rule.Rule{
	Name:   "unicorn/no-useless-re-export",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, _ []any) rule.RuleListeners {
		if ctx.SourceFile.Statements == nil {
			return nil
		}
		checkStatements(ctx, ctx.SourceFile.Statements.Nodes, isTypeScriptSourceFile(ctx.SourceFile))
		return nil
	},
}

func isTypeScriptSourceFile(file *ast.SourceFile) bool {
	kind := file.ScriptKind
	if kind == core.ScriptKindUnknown {
		kind = core.GetScriptKindFromFileName(file.FileName())
	}
	return kind == core.ScriptKindTS || kind == core.ScriptKindTSX
}

func staticModuleRequest(moduleSpecifier, attributes *ast.Node) (moduleRequest, bool) {
	if moduleSpecifier == nil || !ast.IsStringLiteral(moduleSpecifier) {
		return moduleRequest{}, false
	}
	request := moduleRequest{specifier: moduleSpecifier.Text()}
	if attributes != nil {
		request.attributes = modules.SourceFromSpecifier(moduleSpecifier).Attributes().Key()
	}
	return request, true
}

func matchesModuleRequest(moduleSpecifier, attributes *ast.Node, target moduleRequest) bool {
	if moduleSpecifier == nil || !ast.IsStringLiteral(moduleSpecifier) || moduleSpecifier.Text() != target.specifier {
		return false
	}
	if attributes == nil {
		return target.attributes == ""
	}
	return modules.SourceFromSpecifier(moduleSpecifier).Attributes().Key() == target.attributes
}

func checkModuleDeclaration(ctx rule.RuleContext, node *ast.Node, isTypeScript bool) {
	body := node.AsModuleDeclaration().Body
	for body != nil && body.Kind == ast.KindModuleDeclaration {
		body = body.AsModuleDeclaration().Body
	}
	if body != nil && body.Kind == ast.KindModuleBlock && body.AsModuleBlock().Statements != nil {
		checkStatements(ctx, body.AsModuleBlock().Statements.Nodes, isTypeScript)
	}
}

func checkStatements(ctx rule.RuleContext, statements []*ast.Node, isTypeScript bool) {
	var (
		hasWildcard       bool
		distinctWildcards bool
		hasValueWildcard  bool
		hasNamedReExport  bool
		hasModuleDecl     bool
		wildcardRequest   moduleRequest
	)

	for _, stmt := range statements {
		if stmt == nil {
			continue
		}
		switch stmt.Kind {
		case ast.KindModuleDeclaration:
			hasModuleDecl = true
		case ast.KindExportDeclaration:
			if distinctWildcards {
				continue
			}
			decl := stmt.AsExportDeclaration()
			if decl.ExportClause == nil {
				if !hasWildcard {
					req, ok := staticModuleRequest(decl.ModuleSpecifier, decl.Attributes)
					if !ok {
						continue
					}
					hasWildcard = true
					wildcardRequest = req
				} else if decl.ModuleSpecifier == nil || !ast.IsStringLiteral(decl.ModuleSpecifier) {
					continue
				} else if !matchesModuleRequest(decl.ModuleSpecifier, decl.Attributes, wildcardRequest) {
					distinctWildcards = true
					continue
				}
				if !decl.IsTypeOnly {
					hasValueWildcard = true
				}
			} else if decl.ExportClause.Kind == ast.KindNamedExports &&
				decl.ModuleSpecifier != nil &&
				ast.IsStringLiteral(decl.ModuleSpecifier) &&
				len(decl.ExportClause.Elements()) > 0 {
				hasNamedReExport = true
			}
		}
	}

	canReport := hasWildcard && !distinctWildcards && hasNamedReExport
	if !canReport && !hasModuleDecl {
		return
	}

	// TypeScript may erase imports or expose exports before or after the wildcard in CommonJS.
	needsAdjacentWildcard := canReport && hasValueWildcard && isTypeScript
	var orderSensitiveExport *ast.Node
	if canReport && hasValueWildcard && !needsAdjacentWildcard {
		orderSensitiveExport = findOrderSensitiveExport(statements, wildcardRequest)
	}

	for i, stmt := range statements {
		if stmt == nil {
			continue
		}
		switch stmt.Kind {
		case ast.KindModuleDeclaration:
			checkModuleDeclaration(ctx, stmt, isTypeScript)
		case ast.KindExportDeclaration:
			if !canReport || stmt == orderSensitiveExport {
				continue
			}
			decl := stmt.AsExportDeclaration()
			if decl.ExportClause == nil || decl.ExportClause.Kind != ast.KindNamedExports {
				continue
			}
			elements := decl.ExportClause.Elements()
			if len(elements) == 0 {
				continue
			}
			if !matchesModuleRequest(decl.ModuleSpecifier, decl.Attributes, wildcardRequest) {
				continue
			}
			// Check adjacent value re-exports only when emit may change which declaration loads the dependency or exposes the binding.
			if needsAdjacentWildcard && !decl.IsTypeOnly &&
				!isValueWildcardAt(statements, i-1) &&
				!isValueWildcardAt(statements, i+1) {
				continue
			}
			for _, specNode := range elements {
				spec := specNode.AsExportSpecifier()
				if spec.PropertyName != nil {
					continue
				}
				name := spec.Name()
				if name == nil || ast.NodeIsMissing(name) || name.Text() == "default" {
					continue
				}
				if hasValueWildcard || decl.IsTypeOnly || spec.IsTypeOnly {
					ctx.ReportNode(specNode, redundantExportMessage)
				}
			}
		}
	}
}

func isValueWildcardAt(statements []*ast.Node, index int) bool {
	if index < 0 || index >= len(statements) {
		return false
	}
	stmt := statements[index]
	if stmt == nil || stmt.Kind != ast.KindExportDeclaration {
		return false
	}
	decl := stmt.AsExportDeclaration()
	return !decl.IsTypeOnly && decl.ExportClause == nil && decl.ModuleSpecifier != nil && ast.IsStringLiteral(decl.ModuleSpecifier)
}

func findOrderSensitiveExport(statements []*ast.Node, wildcard moduleRequest) *ast.Node {
	var firstNamedExport *ast.Node
	for _, stmt := range statements {
		if stmt == nil {
			continue
		}
		switch stmt.Kind {
		case ast.KindImportDeclaration:
			decl := stmt.AsImportDeclaration()
			if decl.ImportClause != nil && decl.ImportClause.AsImportClause().PhaseModifier != ast.KindUnknown {
				continue
			}
			if decl.ModuleSpecifier == nil || !ast.IsStringLiteral(decl.ModuleSpecifier) {
				continue
			}
			if matchesModuleRequest(decl.ModuleSpecifier, decl.Attributes, wildcard) {
				return nil
			}
			if firstNamedExport != nil {
				return firstNamedExport
			}
		case ast.KindExportDeclaration:
			decl := stmt.AsExportDeclaration()
			if decl.IsTypeOnly || decl.ModuleSpecifier == nil || !ast.IsStringLiteral(decl.ModuleSpecifier) {
				continue
			}
			if matchesModuleRequest(decl.ModuleSpecifier, decl.Attributes, wildcard) {
				if decl.ExportClause == nil ||
					decl.ExportClause.Kind != ast.KindNamedExports ||
					len(decl.ExportClause.Elements()) == 0 {
					return nil
				}
				if firstNamedExport == nil {
					firstNamedExport = stmt
				}
			} else if firstNamedExport != nil {
				// Keep the first request before other dependencies even if all later named re-exports are removed.
				return firstNamedExport
			}
		}
	}
	return nil
}
