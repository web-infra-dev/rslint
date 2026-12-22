package utils

import (
	"context"
	"slices"
	"sync/atomic"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	rslint_utils "github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/modules"
)

// This file provides name lookups, including the re-export path needed when a
// declared name does not resolve. ExportMap separately enumerates declared names
// and namespace metadata, even for broken re-exports.

// ExportLookup holds the pre-resolved target of one authored module request so
// multiple imported or re-exported names can be checked without repeating
// module resolution and target-file validation.
type ExportLookup struct {
	builder     exportBuilder
	link        exportLink
	rootLocal   *localExports
	skipExports bool
}

// ResolveExportLookup resolves source from ctx.SourceFile once for repeated
// Find queries. It is equivalent to calling FindExport for each name.
func ResolveExportLookup(ctx rule.RuleContext, source modules.Source) ExportLookup {
	if !program.FromContext(&ctx).IsValid() || ctx.SourceFile == nil {
		return ExportLookup{}
	}
	return IndexFor(ctx).ResolveExportLookup(ctx, source)
}

// ResolveExportLookup resolves source using an existing ModuleIndex for ctx.
func (index *ModuleIndex) ResolveExportLookup(ctx rule.RuleContext, source modules.Source) ExportLookup {
	sourceProgram := program.FromContext(&ctx)
	if index == nil || !sourceProgram.IsValid() || ctx.SourceFile == nil {
		return ExportLookup{}
	}
	link := resolveExportLink(sourceProgram, ctx.SourceFile, index.settings, source)
	if !link.Resolved {
		return ExportLookup{}
	}
	if link.View == moduleViewDefaultOnly {
		return ExportLookup{link: link}
	}
	file := link.Target
	// Dynamic import() alone builds an ExportMap with an ambiguous parse goal;
	// upstream import/named skips ambiguous modules instead of reporting missing names.
	if !hasAuthoredExternalModule(file) {
		return ExportLookup{link: link, skipExports: true}
	}
	// As with other import rules, dependency parser errors are not translated
	// into ESLint parser messages. Do not diagnose exports from a partial AST.
	if len(sourceProgram.SyntacticDiagnostics(context.Background(), file)) != 0 {
		return ExportLookup{link: link, skipExports: true}
	}
	return ExportLookup{
		builder: exportBuilder{index: index, sourceProgram: sourceProgram},
		link:    link,
	}
}

// Find follows name through explicit and star re-exports of the pre-resolved
// module request, returning the same (found, path) result as FindExport.
func (lookup *ExportLookup) Find(name string) (bool, []string) {
	if !lookup.link.Resolved {
		return false, nil
	}
	if lookup.link.View == moduleViewDefaultOnly {
		return name == defaultExportName, []string{lookup.link.Path}
	}
	if lookup.skipExports {
		return true, nil
	}
	if name == defaultExportName && lookup.link.NodeDefault {
		return true, []string{lookup.link.Path}
	}
	if lookup.rootLocal == nil {
		lookup.rootLocal = lookup.builder.index.localExportsOf(lookup.builder.program(), lookup.link.Target)
	}
	clear(lookup.builder.seen)
	return lookup.builder.findExportInResolvedFile(lookup.link, lookup.rootLocal, name)
}

// FindExport follows a name through explicit and star re-exports. The path
// contains resolved filenames, starting with the imported module; a nil path
// means that module cannot be inspected. Missing explicit re-exports preserve
// their failure path, while an unsuccessful star search reports the barrel.
// Resolution and local export collection reuse the Program's import index.
// FindExport follows an export through the effective module view of
// one authored request, including its import attributes.
func FindExport(ctx rule.RuleContext, source modules.Source, name string) (bool, []string) {
	lookup := ResolveExportLookup(ctx, source)
	return lookup.Find(name)
}

func (builder *exportBuilder) findExport(link exportLink, name string) (bool, []string) {
	if link.View == moduleViewDefaultOnly {
		return name == defaultExportName, []string{link.Path}
	}
	file := link.Target
	if !hasAuthoredExternalModule(file) {
		return true, nil
	}
	// As with other import rules, dependency parser errors are not translated
	// into ESLint parser messages. Do not diagnose exports from a partial AST.
	if len(builder.program().SyntacticDiagnostics(context.Background(), file)) != 0 {
		return true, nil
	}
	return builder.findExportInResolvedFile(link, nil, name)
}

func (builder *exportBuilder) findExportInResolvedFile(link exportLink, local *localExports, name string) (bool, []string) {
	path := []string{link.Path}
	if name == defaultExportName && link.NodeDefault {
		return true, path
	}
	file := link.Target
	key := exportKey{file: file, name: name}
	if builder.seen[key] {
		return false, path
	}
	if builder.seen != nil {
		builder.seen[key] = true
	}
	// Keep visited pairs for this entire lookup. An unsuccessful star branch
	// cannot reveal a new export when reached again through another barrel.
	// This bounds traversal of shared dependencies as well as cycles.

	if local == nil {
		local = builder.index.localExportsOf(builder.program(), file)
	}
	if name == defaultExportName && local.ImplicitDefault {
		return true, path
	}
	// Upstream prioritizes local names over explicit re-exports, and explicit
	// re-exports over stars, independently of statement order.
	var reexport *exportStep
	var importedName string
	for i := range local.Steps {
		step := &local.Steps[i]
		switch step.Kind {
		case exportStepNames:
			if slices.Contains(step.Names, name) {
				return true, path
			}
		case exportStepLocalDefault:
			if name == defaultExportName {
				return true, path
			}
		case exportStepNamed:
			for _, spec := range step.Specs {
				if spec.Exported != name {
					continue
				}
				if !step.FromModule {
					return true, path
				}
				reexport, importedName = step, spec.Local
			}
		}
	}
	markSeen := func() {
		if builder.seen == nil {
			builder.seen = make(map[exportKey]bool)
		}
		builder.seen[key] = true
	}
	if reexport != nil {
		if !reexport.Link.Resolved {
			return true, path
		}
		if reexport.Link.Target == file && importedName == name {
			return false, path
		}
		markSeen()
		found, dependencyPath := builder.findExport(reexport.Link, importedName)
		return found, append(path, dependencyPath...)
	}
	if name != defaultExportName {
		for _, step := range local.Steps {
			if step.Kind != exportStepStar {
				continue
			}
			if !step.Link.Resolved {
				return true, path
			}
			markSeen()
			if found, dependencyPath := builder.findExport(step.Link, name); found {
				return true, append(path, dependencyPath...)
			}
		}
	}
	return false, path
}

// HasDefaultExport resolves moduleSpecifier from ctx.SourceFile and reports
// whether eslint-plugin-import exposes a default for this import, including
// the fallback from an explicitly enabled esModuleInterop option. The
// second result is false when no export map is available, matching
// eslint-plugin-import's "imports == null" branch.
// HasDefaultExport checks the effective view of an authored import.
func HasDefaultExport(ctx rule.RuleContext, source modules.Source) (bool, bool) {
	if !program.FromContext(&ctx).IsValid() || ctx.SourceFile == nil || source.Specifier() == nil || !ast.IsStringLiteralLike(source.Specifier()) {
		return false, false
	}
	builder := newExportBuilder(IndexFor(ctx), program.FromContext(&ctx))
	builder.defaultImport = true
	found, state := hasExport(ctx.SourceFile, source, defaultExportName, builder)
	return found, state == exportLookupInspected
}

// HasExport resolves moduleSpecifier from ctx.SourceFile and reports whether
// the resolved module statically exports exportName. The second result is false
// when the target is unresolved or is not an ES module.
// HasExport checks an export against the request's effective view.
func HasExport(ctx rule.RuleContext, source modules.Source, exportName string) (bool, bool) {
	if !program.FromContext(&ctx).IsValid() || ctx.SourceFile == nil || source.Specifier() == nil || !ast.IsStringLiteralLike(source.Specifier()) {
		return false, false
	}
	found, state := hasExport(ctx.SourceFile, source, exportName, newExportBuilder(IndexFor(ctx), program.FromContext(&ctx)))
	return found, state == exportLookupInspected
}

// exportKey identifies one (file, name) lookup, so a re-export chain that
// reaches the same question again is answered "not found" instead of recursing
// forever.
type exportKey struct {
	file *ast.SourceFile
	name string
}

type exportLookupState uint8

const (
	exportLookupUnavailable exportLookupState = iota
	exportLookupNoExportMap
	exportLookupInspected
)

func hasExport(origin *ast.SourceFile, source modules.Source, exportName string, builder *exportBuilder) (bool, exportLookupState) {
	link := resolveExportLinkForLookup(builder.program(), origin, builder.index.settings, source)
	if !link.Resolved {
		return false, exportLookupUnavailable
	}
	if link.View == moduleViewDefaultOnly {
		return exportName == defaultExportName, exportLookupInspected
	}
	if fileName := linkFileName(link); fileName != "" && !builder.index.settings.isExportExtensionAllowed(fileName) {
		return false, exportLookupNoExportMap
	}
	if link.Target == nil {
		return false, exportLookupUnavailable
	}
	if exportName == defaultExportName && link.NodeDefault && !builder.defaultImport {
		return true, exportLookupInspected
	}
	found, ok := sourceFileHasExport(link.Target, exportName, builder)
	if !ok {
		return false, exportLookupNoExportMap
	}
	return found, exportLookupInspected
}

var resolveModuleObserver atomic.Pointer[func(*program.Program, *ast.SourceFile, modules.Source)]

// resolveExportLinkForLookup is the name-lookup counterpart of
// resolveExportLink: it stops before the is-an-ES-module test, which
// sourceFileHasExport applies itself.
func resolveExportLinkForLookup(sourceProgram *program.Program, origin *ast.SourceFile, settings *ModuleSettings, source modules.Source) exportLink {
	view := moduleViewFor(source.Attributes())
	if view == moduleViewUnknown {
		return exportLink{}
	}
	if observe := resolveModuleObserver.Load(); observe != nil {
		(*observe)(sourceProgram, origin, source)
	}
	path, sourceFile, ok := sourceProgram.ResolveModule(origin, source)
	if !ok {
		return exportLink{}
	}
	if path != "" && settings.IsIgnoredPath(path) || sourceFile != nil && settings.IsIgnoredPath(sourceFile.FileName().AsString()) {
		return exportLink{}
	}
	if sourceFile != nil && sourceFile.IsContentMapperFailureStub() {
		return exportLink{UnavailableContentMapper: true}
	}
	return exportLink{
		Target: sourceFile, Path: path, Resolved: true, View: view,
		NodeDefault: sourceFile != nil && hasNodeDefault(sourceProgram, origin, source, sourceFile),
	}
}

func sourceFileHasExport(sourceFile *ast.SourceFile, exportName string, builder *exportBuilder) (bool, bool) {
	if sourceFile == nil {
		return false, false
	}
	if builder.defaultImport {
		info := builder.index.defaultImportInfoOf(builder.program(), sourceFile)
		if !info.available {
			return false, false
		}
		if exportName == defaultExportName && info.syntheticDefault {
			return true, true
		}
	}
	// Upstream builds export maps for authored module declarations or runtime
	// dynamic imports. A compiler-forced module marker or import.meta alone
	// does not make CommonJS exports statically visible.
	if !hasExportMapModuleSyntax(sourceFile) {
		return false, false
	}
	if !builder.defaultImport && exportName == defaultExportName && sourceFile.IsDeclarationFile && builder.index.localExportsOf(builder.program(), sourceFile).ImplicitDefault {
		return true, true
	}

	key := exportKey{file: sourceFile, name: exportName}
	if builder.seen[key] {
		return false, true
	}
	if builder.seen == nil {
		builder.seen = make(map[exportKey]bool)
	}
	builder.seen[key] = true
	// Keep visited pairs for this entire query. Re-walking a failed star or
	// named re-export branch through another barrel cannot reveal exportName.

	statements := sourceFile.Statements
	if statements == nil {
		return false, true
	}

	// Prioritize local exports over explicit re-exports, and explicit
	// re-exports over star re-exports, independently of statement order.
	var reexportModule *ast.Node
	var reexportSourceName *ast.Node
	hasStar := false
	for _, stmt := range statements.Nodes {
		if stmt == nil {
			continue
		}

		if exportedDeclarationHasName(stmt, exportName) {
			return true, true
		}

		switch stmt.Kind {
		case ast.KindExportAssignment:
			assignment := stmt.AsExportAssignment()
			if exportName == defaultExportName &&
				exportAssignmentHasDefaultWithSyntheticDefault(sourceFile, assignment, compilerOptionsAllowSyntheticDefaultImports(builder.program())) {
				return true, true
			}
			if assignment.IsExportEquals && namespaceAssignmentHasName(sourceFile, assignment.Expression, exportName) {
				return true, true
			}
		case ast.KindNamespaceExportDeclaration:
			if explicitESModuleInterop(builder.program()) && namespaceAssignmentHasName(sourceFile, stmt.Name(), exportName) {
				return true, true
			}
		case ast.KindExportDeclaration:
			exportDecl := stmt.AsExportDeclaration()
			if exportDecl == nil {
				continue
			}
			if exportDecl.ExportClause == nil {
				if exportDecl.ModuleSpecifier != nil {
					hasStar = true
				}
				continue
			}
			switch exportDecl.ExportClause.Kind {
			case ast.KindNamedExports:
				namedExports := exportDecl.ExportClause.AsNamedExports()
				if namedExports.Elements == nil {
					continue
				}
				for _, spec := range namedExports.Elements.Nodes {
					if spec == nil || spec.Kind != ast.KindExportSpecifier {
						continue
					}
					exportSpec := spec.AsExportSpecifier()
					if !moduleExportNameMatches(exportSpec.Name(), exportName) {
						continue
					}
					if exportDecl.ModuleSpecifier == nil {
						return true, true
					}
					sourceName := exportSpec.PropertyName
					if sourceName == nil {
						sourceName = exportSpec.Name()
					}
					reexportModule = exportDecl.ModuleSpecifier
					reexportSourceName = sourceName
				}
			case ast.KindNamespaceExport:
				namespaceExport := exportDecl.ExportClause.AsNamespaceExport()
				if moduleExportNameMatches(namespaceExport.Name(), exportName) {
					return true, true
				}
			}
		}
	}

	if reexportModule != nil {
		localName, ok := moduleExportName(reexportSourceName)
		if !ok {
			return false, true
		}
		hasName, state := hasExport(sourceFile, modules.SourceFromSpecifier(reexportModule), localName, builder)
		if state != exportLookupInspected {
			return true, true
		}
		return hasName, true
	}

	if hasStar && exportName != defaultExportName {
		for _, stmt := range statements.Nodes {
			if stmt == nil || stmt.Kind != ast.KindExportDeclaration {
				continue
			}
			exportDecl := stmt.AsExportDeclaration()
			if exportDecl == nil || exportDecl.ExportClause != nil || exportDecl.ModuleSpecifier == nil {
				continue
			}
			found, state := hasExport(sourceFile, modules.SourceFromSpecifier(exportDecl.ModuleSpecifier), exportName, builder)
			if state == exportLookupNoExportMap {
				continue
			}
			if state == exportLookupUnavailable || found {
				return true, true
			}
		}
	}

	return false, true
}

func exportedDeclarationHasName(stmt *ast.Node, exportName string) bool {
	if !ast.HasSyntacticModifier(stmt, ast.ModifierFlagsExport) {
		return false
	}

	if ast.HasSyntacticModifier(stmt, ast.ModifierFlagsDefault) {
		return exportName == defaultExportName
	}

	switch stmt.Kind {
	case ast.KindVariableStatement:
		return variableStatementDeclaresName(stmt, exportName)
	case ast.KindFunctionDeclaration,
		ast.KindClassDeclaration,
		ast.KindInterfaceDeclaration,
		ast.KindTypeAliasDeclaration,
		ast.KindEnumDeclaration,
		ast.KindModuleDeclaration:
		name := stmt.Name()
		return name != nil && moduleExportNameMatches(name, exportName)
	}

	return false
}

func exportAssignmentHasDefault(sourceProgram *program.Program, sourceFile *ast.SourceFile, exportAssignment *ast.ExportAssignment) bool {
	syntheticDefault := compilerOptionsAllowSyntheticDefaultImports(sourceProgram)
	return exportAssignmentHasDefaultWithSyntheticDefault(sourceFile, exportAssignment, syntheticDefault)
}

func exportAssignmentHasDefaultWithSyntheticDefault(sourceFile *ast.SourceFile, exportAssignment *ast.ExportAssignment, syntheticDefault bool) bool {
	if exportAssignment == nil {
		return false
	}
	if !exportAssignment.IsExportEquals {
		return true
	}

	// Follow TypeScript's synthetic-default option for `export = namespace`.
	// Other declarations and re-export-like expressions retain the upstream
	// export-assignment visitor's default visibility.
	name, ok := exportAssignmentReferencedIdentifier(exportAssignment.Expression)
	if !ok {
		return true
	}
	kind, ok := sourceFileExportAssignmentLocalDeclarationKind(sourceFile, name)
	if !ok {
		return true
	}
	if kind != exportAssignmentLocalDeclarationModule {
		return true
	}
	return syntheticDefault
}

// exportAssignmentReferencedIdentifier returns the identifier an expression
// names, after parentheses. A named function or class expression names
// itself.
func exportAssignmentReferencedIdentifier(expr *ast.Node) (string, bool) {
	expr = ast.SkipParentheses(expr)
	if expr == nil {
		return "", false
	}
	switch expr.Kind {
	case ast.KindIdentifier:
		return expr.AsIdentifier().Text, true
	case ast.KindFunctionExpression, ast.KindClassExpression:
		if name := expr.Name(); name != nil {
			return name.Text(), true
		}
	}
	return "", false
}

// The tsgo shim exposes the legacy option fields but no longer computes their
// defaults. In particular, its resolver now defaults to bundler for older
// module modes too, which must not implicitly enable legacy synthetic defaults.
// Synthetic defaults use effective interop, including Node16/NodeNext defaults.
// import/default's separate fallback for ordinary ES modules still requires
// explicitly enabled interop.
//
//nolint:staticcheck // Honor explicit legacy options for import/export compatibility.
func compilerOptionsAllowSyntheticDefaultImports(sourceProgram *program.Program) bool {
	if !sourceProgram.IsValid() || sourceProgram.Options() == nil {
		return false
	}
	options := sourceProgram.Options()
	if options.AllowSyntheticDefaultImports != core.TSUnknown {
		return options.AllowSyntheticDefaultImports == core.TSTrue
	}
	resolution := options.ModuleResolution
	if resolution == core.ModuleResolutionKindUnknown && options.Module == core.ModuleKindPreserve {
		resolution = core.ModuleResolutionKindBundler
	}
	return compilerOptionsESModuleInterop(sourceProgram) || options.Module == core.ModuleKindSystem || resolution == core.ModuleResolutionKindBundler
}

func isNodeModuleKind(moduleKind core.ModuleKind) bool {
	return core.ModuleKindNode16 <= moduleKind && moduleKind <= core.ModuleKindNodeNext
}

// The tsgo shim exposes CompilerOptions fields but not GetESModuleInterop.
//
//nolint:staticcheck // esModuleInterop still needs to be inspected for import/export compatibility.
func compilerOptionsESModuleInterop(sourceProgram *program.Program) bool {
	if !sourceProgram.IsValid() || sourceProgram.Options() == nil {
		return false
	}
	options := sourceProgram.Options()
	if options.ESModuleInterop != core.TSUnknown {
		return options.ESModuleInterop == core.TSTrue
	}
	return isNodeModuleKind(options.Module) || options.Module == core.ModuleKindPreserve
}

type exportAssignmentLocalDeclarationKind int

const (
	exportAssignmentLocalDeclarationOther exportAssignmentLocalDeclarationKind = iota
	exportAssignmentLocalDeclarationModule
)

func sourceFileExportAssignmentLocalDeclarationKind(sourceFile *ast.SourceFile, name string) (exportAssignmentLocalDeclarationKind, bool) {
	if sourceFile == nil || sourceFile.Statements == nil {
		return exportAssignmentLocalDeclarationOther, false
	}
	// A namespace can merge with a later value declaration. Only classify
	// the export as namespace-only after checking every matching declaration.
	hasNamespace := false
	for _, stmt := range sourceFile.Statements.Nodes {
		if stmt == nil {
			continue
		}

		switch stmt.Kind {
		case ast.KindVariableStatement:
			if variableStatementDeclaresName(stmt, name) {
				return exportAssignmentLocalDeclarationOther, true
			}
		case ast.KindFunctionDeclaration:
			// Upstream only includes TSDeclareFunction (bodyless declarations
			// such as ambient declarations and overload signatures), not
			// runtime function implementations.
			if stmt.Body() == nil && declarationHasName(stmt, name) {
				return exportAssignmentLocalDeclarationOther, true
			}
		case ast.KindClassDeclaration,
			ast.KindInterfaceDeclaration,
			ast.KindTypeAliasDeclaration,
			ast.KindEnumDeclaration:
			if declarationHasName(stmt, name) {
				return exportAssignmentLocalDeclarationOther, true
			}
		case ast.KindModuleDeclaration:
			if declarationHasName(stmt, name) {
				hasNamespace = true
			}
		}
	}
	if hasNamespace {
		return exportAssignmentLocalDeclarationModule, true
	}
	return exportAssignmentLocalDeclarationOther, false
}

func declarationHasName(stmt *ast.Node, name string) bool {
	declName := stmt.Name()
	return declName != nil && moduleExportNameMatches(declName, name)
}

func variableStatementDeclaresName(stmt *ast.Node, name string) bool {
	declList := stmt.AsVariableStatement().DeclarationList
	if declList == nil || !ast.IsVariableDeclarationList(declList) {
		return false
	}
	for _, decl := range declList.AsVariableDeclarationList().Declarations.Nodes {
		if decl == nil || !ast.IsVariableDeclaration(decl) {
			continue
		}
		matched := false
		rslint_utils.CollectBindingNames(decl.AsVariableDeclaration().Name(), func(_ *ast.Node, bindingName string) {
			if bindingName == name {
				matched = true
			}
		})
		if matched {
			return true
		}
	}
	return false
}

func moduleExportNameMatches(node *ast.Node, exportName string) bool {
	if node == nil {
		return false
	}
	if exportName == defaultExportName {
		return ast.ModuleExportNameIsDefault(node)
	}
	name, ok := moduleExportName(node)
	return ok && name == exportName
}
