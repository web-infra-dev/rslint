// Ported from eslint-plugin-unicorn v81.0.2; see LICENSE.
package no_useless_re_export

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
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

type wildcardState struct {
	hasWildcard       bool
	distinctWildcards bool
	hasValueWildcard  bool
	hasNamedReExport  bool
	request           moduleRequest
}

func (s *wildcardState) canReport() bool {
	return s.hasWildcard && !s.distinctWildcards && s.hasNamedReExport
}

func (s *wildcardState) visitExportDeclaration(decl *ast.ExportDeclaration) {
	if decl.ExportClause == nil {
		if s.distinctWildcards {
			return
		}
		if decl.ModuleSpecifier == nil || !ast.IsStringLiteral(decl.ModuleSpecifier) {
			s.distinctWildcards = true
			return
		}
		if !s.hasWildcard {
			s.hasWildcard = true
			s.request = staticModuleRequest(decl.ModuleSpecifier, decl.Attributes)
		} else if !matchesModuleRequest(decl.ModuleSpecifier, decl.Attributes, s.request) {
			s.distinctWildcards = true
			return
		}
		if !decl.IsTypeOnly {
			s.hasValueWildcard = true
		}
		return
	}
	if !s.hasNamedReExport &&
		decl.ModuleSpecifier != nil &&
		ast.IsStringLiteral(decl.ModuleSpecifier) &&
		decl.ExportClause.Kind == ast.KindNamedExports &&
		len(decl.ExportClause.Elements()) > 0 {
		s.hasNamedReExport = true
	}
}

func (s *wildcardState) scan(statements []*ast.Node) {
	for _, stmt := range statements {
		if stmt != nil && stmt.Kind == ast.KindExportDeclaration {
			s.visitExportDeclaration(stmt.AsExportDeclaration())
		}
	}
}

var NoUselessReExportRule = rule.Rule{
	Name:   "unicorn/no-useless-re-export",
	Schema: rule.EmptyArraySchema,
	Run: func(ctx rule.RuleContext, _ []any) rule.RuleListeners {
		if ctx.SourceFile.Statements == nil {
			return nil
		}
		statements := ctx.SourceFile.Statements.Nodes
		isTypeScript := isTypeScriptSourceFile(ctx.SourceFile)

		var topLevel wildcardState
		ambientCount := 0
		for _, stmt := range statements {
			if stmt == nil {
				continue
			}
			switch stmt.Kind {
			case ast.KindModuleDeclaration:
				if _, _, ok := ambientModuleBlock(stmt); ok {
					ambientCount++
				}
			case ast.KindExportDeclaration:
				topLevel.visitExportDeclaration(stmt.AsExportDeclaration())
			}
		}

		if !topLevel.canReport() && ambientCount == 0 {
			return nil
		}

		// Merged `declare module 'name'` blocks share exports in TypeScript, so
		// combine their wildcard state by module name before reporting.
		var ambientStates map[string]*wildcardState
		if ambientCount > 1 {
			ambientStates = make(map[string]*wildcardState, ambientCount)
			for _, stmt := range statements {
				name, blockStmts, ok := ambientModuleBlock(stmt)
				if !ok {
					continue
				}
				state := ambientStates[name]
				if state == nil {
					state = &wildcardState{}
					ambientStates[name] = state
				}
				state.scan(blockStmts)
			}
		}

		if !topLevel.canReport() {
			for _, stmt := range statements {
				if name, blockStmts, ok := ambientModuleBlock(stmt); ok {
					reportAmbientModule(ctx, blockStmts, ambientStates, name, isTypeScript)
				}
			}
			return nil
		}

		// TypeScript may erase imports or expose exports before or after the wildcard in CommonJS.
		needsAdjacentWildcard := topLevel.hasValueWildcard && isTypeScript
		var orderSensitiveExport *ast.Node
		if topLevel.hasValueWildcard && !needsAdjacentWildcard {
			orderSensitiveExport = findOrderSensitiveExport(statements, topLevel.request)
		}

		for i, stmt := range statements {
			if stmt == nil {
				continue
			}
			switch stmt.Kind {
			case ast.KindModuleDeclaration:
				if name, blockStmts, ok := ambientModuleBlock(stmt); ok {
					reportAmbientModule(ctx, blockStmts, ambientStates, name, isTypeScript)
				}
			case ast.KindExportDeclaration:
				reportExportDeclaration(ctx, statements, i, stmt, topLevel, needsAdjacentWildcard, orderSensitiveExport)
			}
		}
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

// staticModuleRequest requires a non-nil StringLiteral moduleSpecifier.
func staticModuleRequest(moduleSpecifier, attributes *ast.Node) moduleRequest {
	request := moduleRequest{specifier: ecmascript.CombineSurrogatePairs(moduleSpecifier.Text())}
	if attributes != nil {
		request.attributes = modules.SourceFromSpecifier(moduleSpecifier).Attributes().Key()
	}
	return request
}

// matchesModuleRequest requires a non-nil StringLiteral moduleSpecifier.
func matchesModuleRequest(moduleSpecifier, attributes *ast.Node, target moduleRequest) bool {
	if ecmascript.CombineSurrogatePairs(moduleSpecifier.Text()) != target.specifier {
		return false
	}
	if attributes == nil {
		return target.attributes == ""
	}
	return modules.SourceFromSpecifier(moduleSpecifier).Attributes().Key() == target.attributes
}

func ambientModuleBlock(stmt *ast.Node) (string, []*ast.Node, bool) {
	if stmt == nil || stmt.Kind != ast.KindModuleDeclaration {
		return "", nil, false
	}
	decl := stmt.AsModuleDeclaration()
	name := decl.Name()
	if name == nil || !ast.IsStringLiteral(name) || decl.Body == nil || decl.Body.Kind != ast.KindModuleBlock {
		return "", nil, false
	}
	block := decl.Body.AsModuleBlock()
	if block.Statements == nil {
		return "", nil, false
	}
	return ecmascript.CombineSurrogatePairs(name.Text()), block.Statements.Nodes, true
}

func reportAmbientModule(ctx rule.RuleContext, blockStmts []*ast.Node, ambientStates map[string]*wildcardState, name string, isTypeScript bool) {
	var state wildcardState
	if ambientStates != nil {
		state = *ambientStates[name]
	} else {
		state.scan(blockStmts)
	}
	if !state.canReport() {
		return
	}
	needsAdjacentWildcard := state.hasValueWildcard && isTypeScript
	var orderSensitiveExport *ast.Node
	if state.hasValueWildcard && !needsAdjacentWildcard {
		orderSensitiveExport = findOrderSensitiveExport(blockStmts, state.request)
	}
	for i, stmt := range blockStmts {
		if stmt != nil && stmt.Kind == ast.KindExportDeclaration {
			reportExportDeclaration(ctx, blockStmts, i, stmt, state, needsAdjacentWildcard, orderSensitiveExport)
		}
	}
}

func reportExportDeclaration(
	ctx rule.RuleContext,
	statements []*ast.Node,
	index int,
	stmt *ast.Node,
	state wildcardState,
	needsAdjacentWildcard bool,
	orderSensitiveExport *ast.Node,
) {
	if stmt == orderSensitiveExport {
		return
	}
	decl := stmt.AsExportDeclaration()
	if decl.ModuleSpecifier == nil || !ast.IsStringLiteral(decl.ModuleSpecifier) {
		return
	}
	if decl.ExportClause == nil || decl.ExportClause.Kind != ast.KindNamedExports {
		return
	}
	elements := decl.ExportClause.Elements()
	if len(elements) == 0 || !matchesModuleRequest(decl.ModuleSpecifier, decl.Attributes, state.request) {
		return
	}
	// Check adjacent value re-exports only when emit may change which declaration loads the dependency or exposes the binding.
	if needsAdjacentWildcard && !decl.IsTypeOnly &&
		!isValueWildcardAt(statements, index-1) &&
		!isValueWildcardAt(statements, index+1) {
		return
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
		if state.hasValueWildcard || decl.IsTypeOnly || spec.IsTypeOnly {
			ctx.ReportNode(specNode, redundantExportMessage)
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
