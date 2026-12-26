package utils

import (
	"slices"
	"strings"
	"sync"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	rslint_utils "github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/modules"
)

// HasCommonJSNamespaceDefault recognizes CommonJS namespace defaults from the
// resolved module. An authored default in a generic declaration does not imply
// that the module's named exports are properties of that default.
func HasCommonJSNamespaceDefault(ctx rule.RuleContext, source modules.Source) bool {
	sourceProgram := program.FromContext(&ctx)
	if !sourceProgram.IsValid() || ctx.SourceFile == nil {
		return false
	}
	index := IndexFor(ctx)
	link := resolveExportLinkForLookup(sourceProgram, ctx.SourceFile, index.settings, source)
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
	if !link.TargetInUniverse {
		return false
	}
	rec := fileExportRecordFor(sourceProgram, link.TargetPathKey)
	if rec == nil {
		return false
	}
	if rec.syntax.isDeclarationFile {
		exports, available := GetExportMap(ctx, source)
		if available && exports.Get(defaultExportName) != nil {
			return false
		}
	}
	meta := link.TargetMetadata
	if meta.PackageJsonType == "commonjs" {
		return true
	}
	if (strings.Contains(link.Path, "/node_modules/") || strings.Contains(link.Path, "\\node_modules\\")) && meta.PackageJsonType != "module" {
		if rec.syntax.isDeclarationFile {
			return isCommonJSDeclarationRecord(sourceProgram, rec)
		}
		if !rec.syntax.hasAuthoredExternalModule {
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
	sourceProgram := program.FromContext(&ctx)
	if !sourceProgram.IsValid() || ctx.SourceFile == nil {
		return nil
	}
	index := IndexFor(ctx)
	link, rec := resolveExportLinkWithRecord(sourceProgram, ctx.SourceFile, index.settings, source)
	if !link.Resolved {
		return nil
	}
	if link.View == moduleViewDefaultOnly {
		return []string{defaultExportName}
	}
	if rec == nil || rec.hasSyntacticDiagnostics {
		return nil
	}
	var names []string
	for _, step := range index.localExportsOf(sourceProgram, link.TargetPathKey).Steps {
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
	DefaultDoc       exportDocRef

	pathKey tspath.PathKey

	record          *fileExportRecord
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
	Kind       exportStepKind
	Names      []string
	DocStmtIdx int32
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
	TargetPathKey    tspath.PathKey
	TargetFileName   string
	TargetMetadata   ast.SourceFileMetaData
	TargetInUniverse bool
	Path             string
	Resolved         bool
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

func collectLocalExports(sourceProgram *program.Program, rec *fileExportRecord, settings *ModuleSettings) *localExports {
	local := &localExports{}
	if rec == nil || rec.syntax == nil {
		return local
	}

	syntax := rec.syntax
	local.pathKey = rec.pathKey

	syntheticDefault := compilerOptionsAllowSyntheticDefaultImports(sourceProgram)
	interop := explicitESModuleInterop(sourceProgram)

	if len(syntax.steps) > 0 {
		local.Steps = make([]exportStep, 0, len(syntax.steps))
	}
	for i := range syntax.steps {
		step := &syntax.steps[i]
		switch step.kind {
		case syntaxStepNames:
			local.Steps = append(local.Steps, exportStep{
				Kind:       exportStepNames,
				Names:      step.names,
				DocStmtIdx: step.docStmtIdx,
			})
		case syntaxStepLocalDefault:
			local.Steps = append(local.Steps, exportStep{
				Kind:       exportStepLocalDefault,
				Local:      step.local,
				DocStmtIdx: step.docStmtIdx,
			})
		case syntaxStepStar:
			link := resolveExportLinkFromRecord(
				sourceProgram,
				rec,
				settings,
				syntax.reexports[step.reexportIdx],
				rec.reexportMode(step.reexportIdx),
			)
			local.Steps = append(local.Steps, exportStep{
				Kind:       exportStepStar,
				DocStmtIdx: -1,
				Link:       link,
				FromModule: true,
			})
		case syntaxStepNamed:
			var link exportLink
			if step.fromModule {
				link = resolveExportLinkFromRecord(
					sourceProgram,
					rec,
					settings,
					syntax.reexports[step.reexportIdx],
					rec.reexportMode(step.reexportIdx),
				)
			}
			local.Steps = append(local.Steps, exportStep{
				Kind:       exportStepNamed,
				DocStmtIdx: -1,
				Specs:      step.specs,
				Link:       link,
				FromModule: step.fromModule,
			})
		case syntaxStepExportEquals:
			local.ImplicitDefault = local.ImplicitDefault || !step.isNamespaceOnly || syntheticDefault
			if len(step.names) > 0 {
				local.Steps = append(local.Steps, exportStep{
					Kind:       exportStepNames,
					Names:      step.names,
					DocStmtIdx: step.docStmtIdx,
				})
			}
			if step.hasUnnamedExport {
				local.HasUnnamedExport = true
			}
			if step.setsDefaultDoc {
				local.DefaultDoc = exportDocRef{
					pathKey:   rec.pathKey,
					stmtIdx:   step.docStmtIdx,
					isDefault: true,
				}
			}
		case syntaxStepNamespaceExportDecl:
			// A UMD global alias exposes namespace members only with explicit interop.
			if interop {
				if len(step.names) > 0 {
					local.Steps = append(local.Steps, exportStep{
						Kind:       exportStepNames,
						Names:      step.names,
						DocStmtIdx: step.docStmtIdx,
					})
				}
				if step.hasUnnamedExport {
					local.HasUnnamedExport = true
				}
				if step.setsDefaultDoc {
					local.DefaultDoc = exportDocRef{
						pathKey:   rec.pathKey,
						stmtIdx:   step.docStmtIdx,
						isDefault: true,
					}
				}
			}
		}
	}

	if len(syntax.imports) > 0 && local.hasLocalIdentExport() {
		local.populateImports(sourceProgram, rec, settings)
	}

	// CommonJS declarations can describe module.exports with named exports,
	// without declaring a default. Unlike TS implementation files, they do
	// not imply an emitted __esModule marker. Explicit ES module declarations
	// and authored default/marker exports do not receive this fallback.
	if !local.ImplicitDefault && isCommonJSDeclarationRecord(sourceProgram, rec) && syntheticDefault {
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

func isCommonJSDeclarationRecord(sourceProgram *program.Program, rec *fileExportRecord) bool {
	return rec != nil && rec.syntax != nil && rec.syntax.isDeclarationFile &&
		ast.GetImpliedNodeFormatForEmitWorker(rec.rootedFileName, sourceProgram.Options().GetEmitModuleKind(), rec.metadata) != core.ResolutionModeESM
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

func (local *localExports) populateImports(
	sourceProgram *program.Program,
	rec *fileExportRecord,
	settings *ModuleSettings,
) {
	imports := rec.syntax.imports
	importCount := len(imports)
	namespaceImportCount := 0
	firstNamespaceIdx := -1
	var firstNamespaceName string
	for i := range imports {
		if imports[i].namespaceName != "" {
			if namespaceImportCount == 0 {
				firstNamespaceIdx = i
				firstNamespaceName = imports[i].namespaceName
			}
			namespaceImportCount++
		}
	}

	switch namespaceImportCount {
	case 0:
		local.record = rec
	case 1:
		if local.exportsLocalIdent(firstNamespaceName) {
			local.Imports = []importedModule{importBindingFromRecord(sourceProgram, rec, firstNamespaceIdx, settings)}
			if importCount == 1 {
				local.resolvedImports = local.Imports
				return
			}
			local.resolvedIndices = []int{firstNamespaceIdx}
		}
		local.record = rec
	default:
		matchedNames := make(map[string]bool, namespaceImportCount)
		for i := range imports {
			if imports[i].namespaceName != "" {
				matchedNames[imports[i].namespaceName] = false
			}
		}
		if local.markExportedNames(matchedNames) {
			matchedSlots := 0
			for i := range imports {
				if imports[i].namespaceName != "" && matchedNames[imports[i].namespaceName] {
					matchedSlots++
				}
			}
			local.Imports = make([]importedModule, 0, matchedSlots)
			if matchedSlots < importCount {
				local.resolvedIndices = make([]int, 0, matchedSlots)
			}
			for i := range imports {
				if imports[i].namespaceName == "" || !matchedNames[imports[i].namespaceName] {
					continue
				}
				local.Imports = append(local.Imports, importBindingFromRecord(sourceProgram, rec, i, settings))
				if matchedSlots < importCount {
					local.resolvedIndices = append(local.resolvedIndices, i)
				}
			}
			if matchedSlots == importCount {
				local.resolvedImports = local.Imports
				return
			}
		}
		local.record = rec
	}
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
	if local.record == nil {
		return local.resolvedImports
	}
	local.importsOnce.Do(func() {
		imports := local.record.syntax.imports
		resolved := make([]importedModule, len(imports))
		preIdx := 0
		for i := range imports {
			if preIdx < len(local.resolvedIndices) && local.resolvedIndices[preIdx] == i {
				resolved[i] = local.Imports[preIdx]
				preIdx++
				continue
			}
			resolved[i] = importBindingFromRecord(sourceProgram, local.record, i, settings)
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

func importBindingFromRecord(sourceProgram *program.Program, rec *fileExportRecord, idx int, settings *ModuleSettings) importedModule {
	imp := rec.syntax.imports[idx]
	return importedModule{
		Link:          resolveExportLinkFromRecord(sourceProgram, rec, settings, imp.ref, rec.importMode(idx)),
		NamespaceName: imp.namespaceName,
	}
}

func linkFileName(link exportLink) string {
	if link.TargetFileName != "" {
		return link.TargetFileName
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

// resolveExportLink answers what getExportMap would answer for one specifier,
// without building the target's map.
func resolveExportLink(sourceProgram *program.Program, sourceFile *ast.SourceFile, settings *ModuleSettings, source modules.Source) exportLink {
	link, _ := resolveExportLinkWithRecord(sourceProgram, sourceFile, settings, source)
	return link
}

func resolveExportLinkWithRecord(sourceProgram *program.Program, sourceFile *ast.SourceFile, settings *ModuleSettings, source modules.Source) (exportLink, *fileExportRecord) {
	if !sourceProgram.IsValid() || source.Specifier() == nil || !ast.IsStringLiteralLike(source.Specifier()) {
		return exportLink{}, nil
	}
	link := resolveExportLinkForLookup(sourceProgram, sourceFile, settings, source)
	return finalizeExportLinkWithRecord(sourceProgram, settings, link)
}

func resolveExportLinkFromRecord(
	sourceProgram *program.Program,
	origin *fileExportRecord,
	settings *ModuleSettings,
	ref syntaxModuleRef,
	mode core.ResolutionMode,
) exportLink {
	link := resolveExportLinkForLookupFromRecord(sourceProgram, origin, settings, ref, mode)
	finalized, _ := finalizeExportLinkWithRecord(sourceProgram, settings, link)
	return finalized
}

func finalizeExportLinkWithRecord(sourceProgram *program.Program, settings *ModuleSettings, link exportLink) (exportLink, *fileExportRecord) {
	if !link.Resolved {
		return link, nil
	}
	if link.View == moduleViewAuthored {
		if fileName := linkFileName(link); fileName != "" && !settings.isExportExtensionAllowed(fileName) {
			return exportLink{NoExportMap: true}, nil
		}
		if !link.TargetInUniverse {
			return exportLink{}, nil
		}
		rec := fileExportRecordFor(sourceProgram, link.TargetPathKey)
		if rec == nil {
			return exportLink{}, nil
		}
		if !rec.syntax.hasExportMapModuleSyntax() {
			return exportLink{NoExportMap: true}, nil
		}
		return link, rec
	}
	return link, nil
}

func hasNodeDefault(sourceProgram *program.Program, origin *ast.SourceFile, source modules.Source, targetMeta ast.SourceFileMetaData) bool {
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
		targetMeta.ImpliedNodeFormat == core.ResolutionModeCommonJS
}

func hasNodeDefaultFromMode(sourceProgram *program.Program, mode core.ResolutionMode, targetMeta ast.SourceFileMetaData) bool {
	options := sourceProgram.Options()
	if options == nil || !isNodeModuleKind(options.GetEmitModuleKind()) {
		return false
	}
	return mode == core.ResolutionModeESM && targetMeta.ImpliedNodeFormat == core.ResolutionModeCommonJS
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
