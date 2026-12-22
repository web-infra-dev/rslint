package utils

import (
	"context"
	"slices"
	"strings"
	"sync"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	rslint_utils "github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/modules"
)

// HasCommonJSNamespaceDefault recognizes CommonJS namespace defaults from the
// resolved module. An authored default in a generic declaration does not imply
// that the module's named exports are properties of that default.
func HasCommonJSNamespaceDefault(ctx rule.RuleContext, source modules.Source) bool {
	if !program.FromContext(&ctx).IsValid() || ctx.SourceFile == nil {
		return false
	}
	index := IndexFor(ctx)
	link := resolveExportLinkForLookup(program.FromContext(&ctx), ctx.SourceFile, index.settings, source)
	if !link.Resolved {
		return false
	}
	if strings.HasSuffix(link.Path, ".mjs") || strings.HasSuffix(link.Path, ".mts") {
		return false
	}
	if link.NodeDefault {
		return true
	}
	if strings.HasSuffix(link.Path, ".cjs") || strings.HasSuffix(link.Path, ".cts") || strings.HasSuffix(link.Path, ".d.cts") {
		return true
	}
	if link.Target == nil {
		return false
	}
	if link.Target.IsDeclarationFile {
		exports, available := GetExportMap(ctx, source)
		if available && exports.Get(defaultExportName) != nil {
			return false
		}
	}
	meta := program.FromContext(&ctx).SourceFileMetadata(link.Target)
	if meta.PackageJsonType == "commonjs" {
		return true
	}
	if (strings.Contains(link.Path, "/node_modules/") || strings.Contains(link.Path, "\\node_modules\\")) && meta.PackageJsonType != "module" {
		if link.Target.IsDeclarationFile {
			return isCommonJSDeclaration(program.FromContext(&ctx), link.Target)
		}
		if !hasAuthoredExternalModule(link.Target) {
			return true
		}
	}
	return false
}

// GetLocalExportNames returns names declared by the resolved module itself,
// including local export lists and namespace aliases, but not named or star
// re-exports. It reuses the module index without following export dependencies.
// Unresolved, ignored, syntactically invalid and non-ES modules return no names.
// GetLocalExportNames returns the local exports visible through one complete module request.
func GetLocalExportNames(ctx rule.RuleContext, source modules.Source) []string {
	if !program.FromContext(&ctx).IsValid() || ctx.SourceFile == nil {
		return nil
	}
	index := IndexFor(ctx)
	link := resolveExportLink(program.FromContext(&ctx), ctx.SourceFile, index.settings, source)
	if !link.Resolved {
		return nil
	}
	if link.View == moduleViewDefaultOnly {
		return []string{defaultExportName}
	}
	if link.Target == nil {
		return nil
	}
	if len(program.FromContext(&ctx).SyntacticDiagnostics(context.Background(), link.Target)) != 0 {
		return nil
	}
	var names []string
	for _, step := range index.localExportsOf(program.FromContext(&ctx), link.Target).Steps {
		switch step.Kind {
		case exportStepNames:
			names = append(names, step.Names...)
		case exportStepLocalDefault:
			names = append(names, defaultExportName)
		case exportStepNamed:
			if !step.FromModule {
				for _, spec := range step.Specs {
					names = append(names, spec.Exported)
				}
			}
		}
	}
	return names
}

// localExports is everything one file says about its own exports, with every
// module specifier resolved and none of them followed. It is a function of
// that file's syntax and Program options, which makes it safe to compute once
// per generation: what a dependency exports can change with the order
// modules are visited in, but what a file itself declares cannot.
type localExports struct {
	// Steps replay the file's export statements in source order. Applying
	// them in order reproduces what re-walking the statements would produce,
	// including a later statement overwriting an earlier one.
	Steps []exportStep
	// Imports holds resolved namespace import bindings whose local identifier
	// is directly re-exported by Steps, for module-local possibility queries.
	// The full ordered list of clause-bearing imports is resolved lazily via
	// resolvedImportsFor only when ExportMap evaluates a local re-export.
	Imports []importedModule
	// ImplicitDefault represents an `export =` assignment or CommonJS
	// declaration available to default imports. Interop does not add a
	// default to ordinary ES module exports.
	// It is not an authored name for enumeration or namespace-member checks.
	ImplicitDefault bool
	// HasUnnamedExport records a dotted or non-identifier inner namespace in an
	// `export =` / `export as namespace` block. Upstream stores it under key
	// `undefined`, which keeps ExportMap.Size non-zero without matching names.
	HasUnnamedExport bool
	DefaultDoc       *exportDocSource

	sourceFile      *ast.SourceFile
	importDecls     []*ast.ImportDeclaration
	resolvedIndices []int
	importsOnce     sync.Once
	resolvedImports []importedModule
}

type exportStepKind uint8

const (
	// exportStepNames declares names outright: an exported declaration, a
	// namespace export, or an exported namespace's members.
	exportStepNames exportStepKind = iota
	// exportStepLocalDefault is `export default <expression>`, whose meta
	// comes from a namespace import when the expression names one.
	exportStepLocalDefault
	// exportStepStar is `export * from`, which merges the dependency's map.
	exportStepStar
	// exportStepNamed is `export { … }`, with or without a module specifier.
	exportStepNamed
)

type exportStep struct {
	Kind  exportStepKind
	Names []string
	Docs  map[string]*exportDocSource
	// Local is the identifier `export default` names, empty when the
	// expression is not a plain identifier.
	Local string
	Link  exportLink
	Specs []exportSpec
	// FromModule distinguishes `export { a } from "m"` from `export { a }`.
	FromModule bool
}

// exportLink is a resolved `… from "specifier"`. Resolved is false when the
// specifier does not resolve, is covered by `import/ignore`, or names a file
// that is not an ES module — the three cases the export map treats alike.
type exportLink struct {
	Target   *ast.SourceFile
	Path     string
	Resolved bool
	// NoExportMap is true when the module resolved to a target that
	// intentionally has no ES export map (either excluded by
	// `import/extensions`/`import/parsers` or a non-module/CommonJS file).
	// Unlike a failed resolution, star exports to such targets are skipped by
	// ExportMap membership and Size checks rather than opening the map.
	NoExportMap bool
	// UnavailableContentMapper is true when the module resolved to a content
	// mapper failure stub (unable to run without --runExternalCode).
	UnavailableContentMapper bool
	View                     moduleViewKind
	// NodeDefault belongs to this import edge: native ES imports of CommonJS
	// receive module.exports as default, even without esModuleInterop.
	NodeDefault bool
}

type exportSpec struct {
	Exported string
	// Local is the name looked up in the dependency. LocalOK is false when
	// the specifier's source name is not a static name.
	Local   string
	LocalOK bool
	// LocalIdent is the source name's identifier text, empty when it is not a
	// plain identifier. Only a plain identifier can name a namespace import.
	LocalIdent string
}

// importedModule is one `import … from "specifier"` with an import clause.
type importedModule struct {
	Link exportLink
	// NamespaceName is the local name of an `import * as ns` clause, empty
	// for every other clause shape.
	NamespaceName string
}

func collectLocalExports(sourceProgram *program.Program, sourceFile *ast.SourceFile, settings *ModuleSettings) *localExports {
	local := &localExports{}
	if sourceFile == nil || sourceFile.Statements == nil {
		return local
	}

	syntaxList := exportSyntaxFor(sourceFile)
	importCount := 0
	namespaceImportCount := 0
	firstNamespaceIdx := -1
	var firstNamespaceName string
	var firstNamespaceDecl *ast.ImportDeclaration

	for _, syntax := range syntaxList {
		stmt := syntax.statement
		switch stmt.Kind {
		case ast.KindImportDeclaration:
			if decl := stmt.AsImportDeclaration(); decl != nil && decl.ImportClause != nil {
				if ns := importNamespaceName(decl); ns != "" {
					if namespaceImportCount == 0 {
						firstNamespaceIdx = importCount
						firstNamespaceName = ns
						firstNamespaceDecl = decl
					}
					namespaceImportCount++
				}
				importCount++
			}
			continue
		case ast.KindExportAssignment:
			assignment := stmt.AsExportAssignment()
			if assignment.IsExportEquals {
				first := len(local.Steps)
				local.ImplicitDefault = local.ImplicitDefault || exportAssignmentHasDefault(sourceProgram, sourceFile, assignment)
				local.appendNamespaceAssignment(sourceFile, assignment.Expression)
				local.captureTypeScriptExportDocs(sourceFile, stmt, first)
				continue
			}
		case ast.KindNamespaceExportDeclaration:
			// A UMD global alias exposes namespace members only with explicit interop.
			if explicitESModuleInterop(sourceProgram) {
				first := len(local.Steps)
				local.appendNamespaceAssignment(sourceFile, stmt.Name())
				local.captureTypeScriptExportDocs(sourceFile, stmt, first)
			}
			continue
		}
		for _, template := range syntax.steps {
			step := template
			if step.Kind == exportStepStar || step.Kind == exportStepNamed && step.FromModule {
				step.Link = resolveExportLink(sourceProgram, sourceFile, settings, modules.SourceFromSpecifier(stmt.AsExportDeclaration().ModuleSpecifier))
			}
			local.Steps = append(local.Steps, step)
		}
	}

	if importCount > 0 && local.hasLocalIdentExport() {
		local.populateImports(
			sourceProgram,
			sourceFile,
			settings,
			syntaxList,
			importCount,
			namespaceImportCount,
			firstNamespaceIdx,
			firstNamespaceName,
			firstNamespaceDecl,
		)
	}

	// CommonJS declarations can describe module.exports with named exports,
	// without declaring a default. Unlike TS implementation files, they do
	// not imply an emitted __esModule marker. Explicit ES module declarations
	// and authored default/marker exports do not receive this fallback.
	if !local.ImplicitDefault && isCommonJSDeclaration(sourceProgram, sourceFile) &&
		compilerOptionsAllowSyntheticDefaultImports(sourceProgram) {
		local.ImplicitDefault = true
		for _, step := range local.Steps {
			if step.Kind == exportStepLocalDefault || slices.Contains(step.Names, defaultExportName) || slices.Contains(step.Names, "__esModule") {
				local.ImplicitDefault = false
			}
			for _, spec := range step.Specs {
				if spec.Exported == defaultExportName || spec.Exported == "__esModule" {
					local.ImplicitDefault = false
				}
			}
		}
	}

	return local
}

func isCommonJSDeclaration(sourceProgram *program.Program, sourceFile *ast.SourceFile) bool {
	return sourceFile.IsDeclarationFile &&
		ast.GetImpliedNodeFormatForEmitWorker(sourceFile.FileName(), sourceProgram.Options().GetEmitModuleKind(), sourceProgram.SourceFileMetadata(sourceFile)) != core.ResolutionModeESM
}

// `export = namespace` exposes the namespace's declared members, including
// members without an export modifier. Synthetic defaults are tracked separately
// from these authored names.
func (local *localExports) appendNamespaceAssignment(sourceFile *ast.SourceFile, expression *ast.Node) {
	var names []string
	forEachNamespaceAssignmentMember(sourceFile, expression, func(member *ast.Node) bool {
		if memberNames := namespaceAssignmentMemberNames(member); len(memberNames) > 0 {
			names = append(names, memberNames...)
			return true
		}
		if member.Kind == ast.KindModuleDeclaration && !isSimpleNamespaceDeclaration(member) {
			local.HasUnnamedExport = true
		}
		return true
	})
	if len(names) > 0 {
		local.Steps = append(local.Steps, exportStep{Kind: exportStepNames, Names: names})
	}
}

func namespaceAssignmentHasName(sourceFile *ast.SourceFile, expression *ast.Node, exportName string) bool {
	found := false
	forEachNamespaceAssignmentMember(sourceFile, expression, func(member *ast.Node) bool {
		if slices.Contains(namespaceAssignmentMemberNames(member), exportName) {
			found = true
			return false
		}
		return true
	})
	return found
}

func forEachNamespaceAssignmentMember(sourceFile *ast.SourceFile, expression *ast.Node, visit func(*ast.Node) bool) {
	if sourceFile == nil || sourceFile.Statements == nil {
		return
	}
	name := referencedIdentifierText(expression)
	if name == "" {
		return
	}
	for _, statement := range sourceFile.Statements.Nodes {
		if statement == nil || statement.Kind != ast.KindModuleDeclaration || statement.Name() == nil ||
			statement.Name().Kind != ast.KindIdentifier || statement.Name().Text() != name ||
			ast.HasSyntacticModifier(statement, ast.ModifierFlagsExport) {
			continue
		}
		body := statement.AsModuleDeclaration().Body
		// Modern TS-ESTree represents a dotted namespace with a qualified
		// identifier, which upstream does not match to `export = identifier`.
		if body == nil || body.Kind != ast.KindModuleBlock || body.AsModuleBlock().Statements == nil {
			continue
		}
		for _, member := range body.AsModuleBlock().Statements.Nodes {
			if member != nil && !visit(member) {
				return
			}
		}
	}
}

func namespaceAssignmentMemberNames(member *ast.Node) []string {
	if member == nil {
		return nil
	}
	// Namespace assignments also expose import aliases; ordinary
	// top-level import aliases are not collected by the upstream map.
	if member.Kind == ast.KindImportEqualsDeclaration {
		if name := member.Name(); name != nil {
			return []string{name.Text()}
		}
		return nil
	}
	// Modern TS-ESTree represents a dotted namespace with a qualified
	// identifier (and string modules with a literal), which have no simple
	// `.name` in upstream's exportMap visitor.
	if member.Kind == ast.KindModuleDeclaration && !isSimpleNamespaceDeclaration(member) {
		return nil
	}
	return exportedDeclarationNames(member)
}

func isSimpleNamespaceDeclaration(stmt *ast.Node) bool {
	if stmt == nil || stmt.Kind != ast.KindModuleDeclaration {
		return false
	}
	name := stmt.Name()
	if name == nil || name.Kind != ast.KindIdentifier {
		return false
	}
	body := stmt.AsModuleDeclaration().Body
	return body == nil || body.Kind != ast.KindModuleDeclaration
}

func (local *localExports) appendExportDeclaration(exportDecl *ast.ExportDeclaration) {
	if exportDecl == nil {
		return
	}

	if exportDecl.ExportClause == nil {
		if exportDecl.ModuleSpecifier == nil {
			return
		}
		local.Steps = append(local.Steps, exportStep{
			Kind: exportStepStar,
		})
		return
	}

	switch exportDecl.ExportClause.Kind {
	case ast.KindNamedExports:
		namedExports := exportDecl.ExportClause.AsNamedExports()
		if namedExports == nil || namedExports.Elements == nil {
			return
		}
		step := exportStep{Kind: exportStepNamed, FromModule: exportDecl.ModuleSpecifier != nil}
		for _, spec := range namedExports.Elements.Nodes {
			if spec == nil || spec.Kind != ast.KindExportSpecifier {
				continue
			}
			specifier := spec.AsExportSpecifier()
			exportedName, ok := moduleExportName(specifier.Name())
			if !ok {
				continue
			}
			sourceName := specifier.PropertyName
			if sourceName == nil {
				sourceName = specifier.Name()
			}
			localName, localOK := moduleExportName(sourceName)
			step.Specs = append(step.Specs, exportSpec{
				Exported:   exportedName,
				Local:      localName,
				LocalOK:    localOK,
				LocalIdent: referencedIdentifierText(sourceName),
			})
		}
		local.Steps = append(local.Steps, step)
	case ast.KindNamespaceExport:
		namespaceExport := exportDecl.ExportClause.AsNamespaceExport()
		if namespaceExport == nil || namespaceExport.Name() == nil {
			return
		}
		name, ok := moduleExportName(namespaceExport.Name())
		if !ok {
			return
		}
		local.Steps = append(local.Steps, exportStep{Kind: exportStepNames, Names: []string{name}})
	}
}

func (local *localExports) hasLocalIdentExport() bool {
	for _, step := range local.Steps {
		switch step.Kind {
		case exportStepLocalDefault:
			if step.Local != "" {
				return true
			}
		case exportStepNamed:
			if !step.FromModule {
				for _, spec := range step.Specs {
					if spec.LocalIdent != "" {
						return true
					}
				}
			}
		}
	}
	return false
}

type namespaceImportDecl struct {
	declIdx int
	name    string
	decl    *ast.ImportDeclaration
}

func (local *localExports) populateImports(
	sourceProgram *program.Program,
	sourceFile *ast.SourceFile,
	settings *ModuleSettings,
	syntaxList []exportStatement,
	importCount int,
	namespaceImportCount int,
	firstNamespaceIdx int,
	firstNamespaceName string,
	firstNamespaceDecl *ast.ImportDeclaration,
) {
	switch namespaceImportCount {
	case 0:
		local.sourceFile = sourceFile
		local.importDecls = collectImportDecls(syntaxList, importCount)
	case 1:
		if local.exportsLocalIdent(firstNamespaceName) {
			local.Imports = []importedModule{importBinding(sourceProgram, sourceFile, settings, firstNamespaceDecl)}
			if importCount == 1 {
				local.resolvedImports = local.Imports
				return
			}
			local.resolvedIndices = []int{firstNamespaceIdx}
		} else if importCount == 1 {
			local.sourceFile = sourceFile
			local.importDecls = []*ast.ImportDeclaration{firstNamespaceDecl}
			return
		}
		local.sourceFile = sourceFile
		local.importDecls = collectImportDecls(syntaxList, importCount)
	default:
		nsDecls := make([]namespaceImportDecl, 0, namespaceImportCount)
		matchedNames := make(map[string]bool, namespaceImportCount)
		var importDecls []*ast.ImportDeclaration
		if namespaceImportCount < importCount {
			importDecls = make([]*ast.ImportDeclaration, 0, importCount)
		}
		declIdx := 0
		for _, syntax := range syntaxList {
			if syntax.statement.Kind != ast.KindImportDeclaration {
				continue
			}
			decl := syntax.statement.AsImportDeclaration()
			if decl == nil || decl.ImportClause == nil {
				continue
			}
			if importDecls != nil {
				importDecls = append(importDecls, decl)
			}
			if ns := importNamespaceName(decl); ns != "" {
				nsDecls = append(nsDecls, namespaceImportDecl{declIdx: declIdx, name: ns, decl: decl})
				matchedNames[ns] = false
			}
			declIdx++
		}
		if local.markExportedNames(matchedNames) {
			matchedSlots := 0
			for _, slot := range nsDecls {
				if matchedNames[slot.name] {
					matchedSlots++
				}
			}
			local.Imports = make([]importedModule, 0, matchedSlots)
			if matchedSlots < importCount {
				local.resolvedIndices = make([]int, 0, matchedSlots)
			}
			for _, slot := range nsDecls {
				if !matchedNames[slot.name] {
					continue
				}
				local.Imports = append(local.Imports, importBinding(sourceProgram, sourceFile, settings, slot.decl))
				if matchedSlots < importCount {
					local.resolvedIndices = append(local.resolvedIndices, slot.declIdx)
				}
			}
			if matchedSlots == importCount {
				local.resolvedImports = local.Imports
				return
			}
		}
		if importDecls == nil {
			importDecls = make([]*ast.ImportDeclaration, len(nsDecls))
			for i, slot := range nsDecls {
				importDecls[i] = slot.decl
			}
		}
		local.sourceFile = sourceFile
		local.importDecls = importDecls
	}
}

func collectImportDecls(syntaxList []exportStatement, importCount int) []*ast.ImportDeclaration {
	decls := make([]*ast.ImportDeclaration, 0, importCount)
	for _, syntax := range syntaxList {
		if syntax.statement.Kind != ast.KindImportDeclaration {
			continue
		}
		if decl := syntax.statement.AsImportDeclaration(); decl != nil && decl.ImportClause != nil {
			decls = append(decls, decl)
		}
	}
	return decls
}

func (local *localExports) exportsLocalIdent(ident string) bool {
	for _, step := range local.Steps {
		switch step.Kind {
		case exportStepLocalDefault:
			if step.Local == ident {
				return true
			}
		case exportStepNamed:
			if !step.FromModule {
				for _, spec := range step.Specs {
					if spec.LocalIdent == ident {
						return true
					}
				}
			}
		}
	}
	return false
}

func (local *localExports) markExportedNames(matchedNames map[string]bool) bool {
	remaining := len(matchedNames)
	anyMatched := false
	for _, step := range local.Steps {
		switch step.Kind {
		case exportStepLocalDefault:
			if step.Local != "" {
				if matched, ok := matchedNames[step.Local]; ok && !matched {
					matchedNames[step.Local] = true
					anyMatched = true
					remaining--
					if remaining == 0 {
						return true
					}
				}
			}
		case exportStepNamed:
			if !step.FromModule {
				for _, spec := range step.Specs {
					if spec.LocalIdent == "" {
						continue
					}
					if matched, ok := matchedNames[spec.LocalIdent]; ok && !matched {
						matchedNames[spec.LocalIdent] = true
						anyMatched = true
						remaining--
						if remaining == 0 {
							return true
						}
					}
				}
			}
		}
	}
	return anyMatched
}

// resolvedImportsFor resolves the file's clause-bearing import declarations in
// source order on first demand, reusing any re-exported namespace bindings
// already resolved during collectLocalExports. Walking them in order when
// ExportMap evaluates a local identifier export preserves upstream cyclic
// partial-map visibility.
func (local *localExports) resolvedImportsFor(sourceProgram *program.Program, settings *ModuleSettings) []importedModule {
	if local == nil {
		return nil
	}
	if len(local.importDecls) == 0 {
		return local.resolvedImports
	}
	local.importsOnce.Do(func() {
		resolved := make([]importedModule, len(local.importDecls))
		preIdx := 0
		for i, decl := range local.importDecls {
			if preIdx < len(local.resolvedIndices) && local.resolvedIndices[preIdx] == i {
				resolved[i] = local.Imports[preIdx]
				preIdx++
				continue
			}
			resolved[i] = importBinding(sourceProgram, local.sourceFile, settings, decl)
		}
		local.resolvedImports = resolved
		local.resolvedIndices = nil
	})
	return local.resolvedImports
}

func importNamespaceName(importDecl *ast.ImportDeclaration) string {
	if importDecl == nil || importDecl.ImportClause == nil {
		return ""
	}
	importClause := importDecl.ImportClause.AsImportClause()
	if importClause == nil || importClause.NamedBindings == nil || importClause.NamedBindings.Kind != ast.KindNamespaceImport {
		return ""
	}
	namespaceImport := importClause.NamedBindings.AsNamespaceImport()
	if namespaceImport != nil && namespaceImport.Name() != nil {
		return namespaceImport.Name().Text()
	}
	return ""
}

func importBinding(sourceProgram *program.Program, sourceFile *ast.SourceFile, settings *ModuleSettings, importDecl *ast.ImportDeclaration) importedModule {
	if importDecl == nil || importDecl.ImportClause == nil {
		return importedModule{}
	}
	return importedModule{
		Link:          resolveExportLink(sourceProgram, sourceFile, settings, modules.SourceFromSpecifier(importDecl.ModuleSpecifier)),
		NamespaceName: importNamespaceName(importDecl),
	}
}

func linkFileName(link exportLink) string {
	if link.Target != nil {
		return link.Target.FileName().AsString()
	}
	return link.Path
}

// hasAuthoredExternalModule reports whether file contains an authored import or
// export declaration or export assignment. File extensions (.cjs/.mjs),
// moduleDetection: "force", JSX automatic runtime, and import.meta alone can
// cause tsgo to set ExternalModuleIndicator without an authored module
// declaration, which must not turn a CommonJS or script file into an empty
// ExportMap.
func hasAuthoredExternalModule(file *ast.SourceFile) bool {
	return file != nil && file.ExternalModuleIndicator != nil && ast.IsExternalModuleIndicator(file.ExternalModuleIndicator)
}

// hasRuntimeDynamicImport reports whether file contains a runtime `import(...)`
// call expression rather than only a type-level `import(...)` type query.
func hasRuntimeDynamicImport(file *ast.SourceFile) bool {
	return file != nil &&
		file.AsNode().Flags&ast.NodeFlagsPossiblyContainsDynamicImport != 0 &&
		file.SubtreeFacts()&ast.SubtreeContainsDynamicImport != 0
}

// hasExportMapModuleSyntax reports whether upstream builds an ExportMap for
// file: either an authored static import/export (or export assignment) or a
// runtime dynamic import().
func hasExportMapModuleSyntax(file *ast.SourceFile) bool {
	return hasAuthoredExternalModule(file) || hasRuntimeDynamicImport(file)
}

// resolveExportLink answers what getExportMap would answer for one specifier,
// without building the target's map.
func resolveExportLink(sourceProgram *program.Program, sourceFile *ast.SourceFile, settings *ModuleSettings, source modules.Source) exportLink {
	if !sourceProgram.IsValid() || source.Specifier() == nil || !ast.IsStringLiteralLike(source.Specifier()) {
		return exportLink{}
	}
	link := resolveExportLinkForLookup(sourceProgram, sourceFile, settings, source)
	if !link.Resolved {
		return link
	}
	if link.View == moduleViewAuthored {
		if fileName := linkFileName(link); fileName != "" && !settings.isExportExtensionAllowed(fileName) {
			return exportLink{NoExportMap: true}
		}
		if link.Target == nil {
			return exportLink{}
		}
		if !hasExportMapModuleSyntax(link.Target) {
			return exportLink{NoExportMap: true}
		}
	}
	return link
}

func hasNodeDefault(sourceProgram *program.Program, origin *ast.SourceFile, source modules.Source, target *ast.SourceFile) bool {
	options := sourceProgram.Options()
	if options == nil || !isNodeModuleKind(options.GetEmitModuleKind()) {
		return false
	}
	// require() reads the CommonJS object itself, not Node's ES namespace.
	parent := source.Specifier().Parent
	if parent == nil || (parent.Kind != ast.KindImportDeclaration && parent.Kind != ast.KindExportDeclaration) {
		return false
	}
	return sourceProgram.GetModeForUsageLocation(origin, source.Specifier()) == core.ResolutionModeESM &&
		sourceProgram.SourceFileMetadata(target).ImpliedNodeFormat == core.ResolutionModeCommonJS
}

func exportedDeclarationNames(stmt *ast.Node) []string {
	if ast.HasSyntacticModifier(stmt, ast.ModifierFlagsDefault) {
		return []string{defaultExportName}
	}

	switch stmt.Kind {
	case ast.KindVariableStatement:
		var names []string
		collectVariableStatementNames(stmt, func(name string) {
			names = append(names, name)
		})
		return names
	case ast.KindFunctionDeclaration,
		ast.KindClassDeclaration,
		ast.KindInterfaceDeclaration,
		ast.KindTypeAliasDeclaration,
		ast.KindEnumDeclaration,
		ast.KindModuleDeclaration:
		if name := stmt.Name(); name != nil {
			return []string{name.Text()}
		}
	}
	return nil
}

// referencedIdentifierText returns the identifier an expression is, after
// parentheses, and "" for every other expression. A named function or class
// expression does not count: its name binds inside its own body, not to a
// binding of the file, so it can never reference a namespace import.
func referencedIdentifierText(expr *ast.Node) string {
	expr = ast.SkipParentheses(expr)
	if expr == nil || expr.Kind != ast.KindIdentifier {
		return ""
	}
	return expr.AsIdentifier().Text
}

func collectVariableStatementNames(stmt *ast.Node, visit func(name string)) {
	if stmt == nil || visit == nil {
		return
	}
	declList := stmt.AsVariableStatement().DeclarationList
	if declList == nil || !ast.IsVariableDeclarationList(declList) {
		return
	}
	for _, decl := range declList.AsVariableDeclarationList().Declarations.Nodes {
		if decl == nil || !ast.IsVariableDeclaration(decl) {
			continue
		}
		rslint_utils.CollectBindingNames(decl.AsVariableDeclaration().Name(), func(_ *ast.Node, bindingName string) {
			visit(bindingName)
		})
	}
}

// isExportedDeclaration reports whether stmt is a declaration exported by its
// own modifier, the statements exportedDeclarationNames reads names from.
func isExportedDeclaration(stmt *ast.Node) bool {
	if stmt == nil {
		return false
	}
	switch stmt.Kind {
	case ast.KindVariableStatement,
		ast.KindFunctionDeclaration,
		ast.KindClassDeclaration,
		ast.KindInterfaceDeclaration,
		ast.KindTypeAliasDeclaration,
		ast.KindEnumDeclaration,
		ast.KindModuleDeclaration:
		return ast.HasSyntacticModifier(stmt, ast.ModifierFlagsExport)
	}
	return false
}
