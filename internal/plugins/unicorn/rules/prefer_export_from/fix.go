package prefer_export_from

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/unicornutil"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/modules"
	"github.com/web-infra-dev/rslint/internal/utils/scopeanalysis"
)

func reexportFixes(ctx rule.RuleContext, match reexport, requests *moduleRequests, exportedText string, getJSDocRefs func() *scopeanalysis.JSDocBindingIndex) []rule.RuleFix {
	file := ctx.SourceFile
	importDecl := match.imported.DefNode.AsImportDeclaration()
	exportStmt := match.statement()
	// Moving a declaration to the end of the file must not move it out of a
	// TypeScript module block or turn a deferred import into an eager export.
	if importDecl.Parent != file.AsNode() || exportStmt.Parent != file.AsNode() ||
		importDecl.ImportClause.AsImportClause().PhaseModifier == ast.KindDeferKeyword {
		return nil
	}
	comments := ctx.Comments.All()
	for _, node := range []*ast.Node{importDecl.AsNode(), exportStmt} {
		span := utils.TrimNodeTextRange(file, node)
		if utils.HasCommentInSpan(comments, span.Pos(), span.End()) {
			return nil
		}
	}
	// Removing a JSDoc-typed `export default` drops its `@type` / `@satisfies`
	// annotation (or re-attaches it to a following statement) and can leave an
	// import referenced only by that tag unused (`TS6133`).
	if exportStmt.Kind == ast.KindExportAssignment {
		if ea := exportStmt.AsExportAssignment(); ea != nil &&
			(ea.Type != nil || utils.IsJSDocTypeCastWrapper(ea.Expression)) {
			return nil
		}
	}
	// Preserve local bindings still referenced by JavaScript JSDoc comments:
	// - Rewriting `export const alias = Foo` always removes local `alias`.
	// - When an import is otherwise only kept alive by JSDoc, deleting it
	//   breaks `checkJs` / doc links, while retaining it alongside
	//   `export ... from` can introduce `TS6133` under `noUnusedLocals` or
	//   duplicate the module specifier under `checkUsedVariables: false`.
	// Report the diagnostic without an automatic edit in both cases.
	if match.node.Kind == ast.KindVariableStatement && getJSDocRefs().Has(match.name) {
		return nil
	}
	if match.removeImport && getJSDocRefs().Has(match.imported.ID) {
		return nil
	}

	sourceStart := utils.TrimNodeTextRange(file, importDecl.ModuleSpecifier).Pos()
	from, ok := utils.TokenBeforePosition(file, sourceStart)
	if !ok || from.Kind != ast.KindFromKeyword {
		return nil
	}
	typeOnly := match.typeOnly || match.imported.IsTypeOnlyImport
	opts := program.FromContext(&ctx).Options()
	verbatim := opts != nil && opts.VerbatimModuleSyntax.IsTrue()
	// Under verbatimModuleSyntax, a lone inline type import still loads the
	// module. A type-only re-export can omit that request entirely.
	if match.removeImport && match.importCount == 1 && match.imported.IsTypeOnlyImport && !importDecl.ImportClause.IsTypeOnly() {
		if verbatim {
			match.removeImport = false
		}
	}
	var target *ast.ExportDeclaration
	var prefix, specifierText string
	specifier := match.imported.ID.Parent
	if specifier.Kind == ast.KindNamespaceImport {
		prefix = "export * as "
		if typeOnly {
			prefix = "export type * as "
		}
		prefix += exportedText
	} else {
		var importedName *ast.Node
		if specifier.Kind == ast.KindImportSpecifier {
			importedName = specifier.PropertyNameOrName()
		}
		specifierText = exportedText
		if !sameModuleName(importedName, match.name) {
			specifierText = nameText(file, importedName) + " as " + exportedText
		}
		target = reusableExport(importDecl, requests.directExports, typeOnly)
		// With verbatim emit, a standalone inline type specifier emits
		// an empty runtime export from a potentially type-only module.
		if typeOnly && target == nil && verbatim {
			prefix = "export type {" + specifierText + "}"
		} else {
			if typeOnly && (target == nil || !target.IsTypeOnly) {
				specifierText = "type " + specifierText
			}
			prefix = "export {" + specifierText + "}"
		}
	}

	// TypeScript can erase an earlier export or a retained import. CommonJS
	// also installs export getters at the point where it loads the dependency.
	// Preserve that position when crossing another module request.
	inPlace := false
	if !typeOnly {
		wholeImport := match.removeImport && match.importCount == 1
		earlier := target != nil && target.Pos() < importDecl.Pos()
		mayElide := !verbatim && !ast.IsInJSFile(file.AsNode()) && (earlier || match.mayElideImport)
		if (wholeImport || mayElide || requests.commonJS) && requests.crosses(file, importDecl, match.node, target) {
			// In CommonJS a named export is bound at the import. An
			// default expression or variable initializer runs at its own statement.
			if !wholeImport || requests.commonJS && match.node.Kind != ast.KindExportSpecifier {
				return nil
			}
			inPlace = true
		}
	}
	var insertion rule.RuleFix
	switch {
	case inPlace:
		insertion = rule.RuleFixReplace(file, importDecl.AsNode(), prefix+" "+file.Text()[from.Start:importDecl.End()])
	case target == nil:
		insertion = appendExport(file, importDecl, from.Start, prefix)
	default:
		clause := target.ExportClause
		elements := clause.Elements()
		if len(elements) != 0 {
			insertion = rule.RuleFixInsertAfter(elements[len(elements)-1], ", "+specifierText)
		} else {
			brace := utils.TrimNodeTextRange(file, clause).Pos()
			insertion = rule.RuleFixReplaceRange(core.NewTextRange(brace+1, brace+1), specifierText)
		}
	}
	fixes := []rule.RuleFix{insertion}
	if match.removeImport && !inPlace {
		if match.importCount == 1 {
			fixes = append(fixes, removeDeclaration(file, importDecl.AsNode()))
		} else if specifier.Kind == ast.KindNamespaceImport || specifier.Kind == ast.KindImportSpecifier &&
			len(specifier.Parent.Elements()) == 1 {
			// Removing the last named or namespace specifier leaves the default
			// binding, so remove its separating comma along with the group.
			defaultName := importDecl.ImportClause.Name()
			if defaultName == nil {
				return nil
			}
			comma, ok := utils.TokenAtOrAfter(file, defaultName.End())
			if !ok || comma.Kind != ast.KindCommaToken {
				return nil
			}
			space := ""
			if defaultName.End() == comma.Start {
				space = " "
			}
			fixes = append(fixes, rule.RuleFixReplaceRange(core.NewTextRange(comma.Start, from.Start), space))
		} else {
			if specifier.Kind == ast.KindImportClause {
				specifier = match.imported.ID
			}
			fixes = removeSpecifier(file, fixes, specifier)
		}
	}
	if match.node.Kind == ast.KindExportSpecifier && len(match.node.Parent.Elements()) > 1 {
		return removeSpecifier(file, fixes, match.node)
	}
	return append(fixes, removeDeclaration(file, exportStmt))
}

type moduleRequests struct {
	commonJS      bool
	directExports []*ast.ExportDeclaration
	requires      []*ast.Node
}

func (m *moduleRequests) crosses(file *ast.SourceFile, imported *ast.ImportDeclaration, exported *ast.Node, target *ast.ExportDeclaration) bool {
	destination := len(file.Text())
	if target != nil {
		destination = target.Pos()
	}
	start, end := min(imported.Pos(), destination), max(imported.Pos(), destination)
	if m.commonJS {
		// An assignment can be on the other side of a dependency from
		// both the import and the proposed direct export.
		if exported.Kind != ast.KindExportSpecifier {
			start, end = min(start, exported.Pos()), max(end, exported.Pos())
		}
		for _, load := range m.requires {
			if start < load.Pos() && load.Pos() < end {
				return true
			}
		}
	}
	attributes := modules.SourceFromSpecifier(imported.ModuleSpecifier).Attributes()
	for _, source := range modules.Collect(file, modules.ESModuleReferences) {
		decl := source.Declaration()
		if decl.Parent != imported.Parent || decl.Pos() <= start || decl.Pos() >= end ||
			source.Kind() == modules.ModuleReferenceDynamicImport || ast.IsExclusivelyTypeOnlyImportOrExport(decl) {
			continue
		}
		if !ast.IsStringLiteral(source.Specifier()) || source.Specifier().Text() != imported.ModuleSpecifier.Text() || source.Attributes().Key() != attributes.Key() {
			return true
		}
	}
	return false
}

func sameModuleName(imported, exported *ast.Node) bool {
	if isDefaultName(imported) {
		return isDefaultName(exported)
	}
	return exported != nil && imported.Kind == exported.Kind && imported.Text() == exported.Text()
}

func reusableExport(importDecl *ast.ImportDeclaration, directExports []*ast.ExportDeclaration, typeOnly bool) *ast.ExportDeclaration {
	attributes := modules.SourceFromSpecifier(importDecl.ModuleSpecifier).Attributes()
	if attributes.State == modules.AttributesInvalid {
		return nil
	}
	var valueExport *ast.ExportDeclaration
	for _, target := range directExports {
		if target.Parent != importDecl.Parent || target.ModuleSpecifier.Text() != importDecl.ModuleSpecifier.Text() ||
			target.IsTypeOnly && !typeOnly {
			continue
		}
		// The source string alone does not identify a module request when the
		// import or export has attributes. Retain each request's attributes.
		other := modules.SourceFromSpecifier(target.ModuleSpecifier).Attributes()
		if other.State == modules.AttributesInvalid || other.Key() != attributes.Key() {
			continue
		}
		if target.IsTypeOnly || !typeOnly {
			return target
		}
		if valueExport == nil {
			valueExport = target
		}
	}
	return valueExport
}

func appendExport(file *ast.SourceFile, importDecl *ast.ImportDeclaration, from int, prefix string) rule.RuleFix {
	text := file.Text()
	linebreak := "\n"
	if lines := file.ECMALineMap(); len(lines) > 1 {
		next := int(lines[1])
		linebreak = text[utils.LineContentEnd(text, next):next]
	}
	return rule.RuleFixReplaceRange(core.NewTextRange(len(text), len(text)), linebreak+prefix+" "+text[from:importDecl.End()])
}

func removeSpecifier(file *ast.SourceFile, fixes []rule.RuleFix, specifier *ast.Node) []rule.RuleFix {
	fixes = append(fixes, rule.RuleFixRemove(file, specifier))
	if comma, ok := utils.TokenAtOrAfter(file, specifier.End()); ok && comma.Kind == ast.KindCommaToken {
		fixes = append(fixes, rule.RuleFixRemoveRange(comma.Range()))
	}
	return fixes
}

func removeDeclaration(file *ast.SourceFile, node *ast.Node) rule.RuleFix {
	span := utils.TrimNodeTextRange(file, node)
	replacement := ""
	// The adjacent declaration may also be removed. Protect the preceding
	// statement against any statement-starting continuation token (including
	// binary/regex/less-than after postfix ++/-- or `as { ... }`).
	if previous, ok := utils.TokenBeforePosition(file, span.Pos()); ok && unicornutil.NeedsSemicolonAfter(file, previous, "+", false) {
		replacement = ";"
	}
	return rule.RuleFixReplaceRange(span, replacement)
}
