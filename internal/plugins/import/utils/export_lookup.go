package utils

import (
	"slices"
	"sync/atomic"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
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
	link, rec := resolveExportLinkWithRecord(sourceProgram, ctx.SourceFile, index.settings, source)
	if !link.Resolved {
		return ExportLookup{}
	}
	if link.View == moduleViewDefaultOnly {
		return ExportLookup{link: link}
	}
	if rec == nil {
		return ExportLookup{}
	}
	// Dynamic import() alone builds an ExportMap with an ambiguous parse goal;
	// upstream import/named skips ambiguous modules instead of reporting missing names.
	if !rec.syntax.hasAuthoredExternalModule {
		return ExportLookup{link: link, skipExports: true}
	}
	// As with other import rules, dependency parser errors are not translated
	// into ESLint parser messages. Do not diagnose exports from a partial AST.
	if rec.hasSyntacticDiagnostics {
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
		lookup.rootLocal = lookup.builder.index.localExportsOf(lookup.builder.program(), lookup.link.TargetPathKey)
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
	rec := fileExportRecordFor(builder.program(), link.TargetPathKey)
	if rec == nil {
		return true, nil
	}
	if !rec.syntax.hasAuthoredExternalModule {
		return true, nil
	}
	// As with other import rules, dependency parser errors are not translated
	// into ESLint parser messages. Do not diagnose exports from a partial AST.
	if rec.hasSyntacticDiagnostics {
		return true, nil
	}
	return builder.findExportInResolvedFile(link, nil, name)
}

func (builder *exportBuilder) findExportInResolvedFile(link exportLink, local *localExports, name string) (bool, []string) {
	path := []string{link.Path}
	if name == defaultExportName && link.NodeDefault {
		return true, path
	}
	pathKey := link.TargetPathKey
	key := exportKey{pathKey: pathKey, name: name}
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
		local = builder.index.localExportsOf(builder.program(), pathKey)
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
		if reexport.Link.TargetPathKey == pathKey && importedName == name {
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
	pathKey tspath.PathKey
	name    string
}

type exportLookupState uint8

const (
	exportLookupUnavailable exportLookupState = iota
	exportLookupNoExportMap
	exportLookupInspected
)

func hasExport(origin *ast.SourceFile, source modules.Source, exportName string, builder *exportBuilder) (bool, exportLookupState) {
	link := resolveExportLinkForLookup(builder.program(), origin, builder.index.settings, source)
	return hasExportForLink(link, exportName, builder)
}

func hasExportFromRecord(origin *fileExportRecord, reexportIdx int32, exportName string, builder *exportBuilder) (bool, exportLookupState) {
	if origin == nil || origin.syntax == nil || reexportIdx < 0 || int(reexportIdx) >= len(origin.syntax.reexports) {
		return false, exportLookupUnavailable
	}
	link := resolveExportLinkForLookupFromRecord(
		builder.program(),
		origin,
		builder.index.settings,
		origin.syntax.reexports[reexportIdx],
		origin.reexportMode(reexportIdx),
	)
	return hasExportForLink(link, exportName, builder)
}

func hasExportForLink(link exportLink, exportName string, builder *exportBuilder) (bool, exportLookupState) {
	if !link.Resolved {
		return false, exportLookupUnavailable
	}
	if link.View == moduleViewDefaultOnly {
		return exportName == defaultExportName, exportLookupInspected
	}
	if fileName := linkFileName(link); fileName != "" && !builder.index.settings.isExportExtensionAllowed(fileName) {
		return false, exportLookupNoExportMap
	}
	if !link.TargetInUniverse {
		return false, exportLookupUnavailable
	}
	if exportName == defaultExportName && link.NodeDefault && !builder.defaultImport {
		return true, exportLookupInspected
	}
	found, ok := sourceFileHasExport(link.TargetPathKey, exportName, builder)
	if !ok {
		return false, exportLookupNoExportMap
	}
	return found, exportLookupInspected
}

var resolveModuleObserver atomic.Pointer[func(*program.Program, tspath.PathKey, string)]

// resolveExportLinkForLookup is the name-lookup counterpart of
// resolveExportLink: it stops before the is-an-ES-module test, which
// sourceFileHasExport applies itself.
func resolveExportLinkForLookup(sourceProgram *program.Program, origin *ast.SourceFile, settings *ModuleSettings, source modules.Source) exportLink {
	view := moduleViewFor(source.Attributes())
	if view == moduleViewUnknown {
		return exportLink{}
	}
	if observe := resolveModuleObserver.Load(); observe != nil {
		specText := ""
		if spec := source.Specifier(); spec != nil {
			specText = spec.Text()
		}
		var originPath tspath.PathKey
		if origin != nil {
			originPath = origin.PathKey()
		}
		(*observe)(sourceProgram, originPath, specText)
	}
	target := sourceProgram.ResolveModuleTarget(origin, source)
	if !target.Resolved {
		return exportLink{}
	}
	if target.ResolvedPath != "" && settings.IsIgnoredPath(target.ResolvedPath) ||
		target.TargetFileName != "" && settings.IsIgnoredPath(target.TargetFileName) {
		return exportLink{}
	}
	if target.ContentMapperStub {
		return exportLink{UnavailableContentMapper: true}
	}
	return exportLink{
		TargetPathKey:    target.TargetPathKey,
		TargetFileName:   target.TargetFileName,
		TargetMetadata:   target.TargetMetadata,
		TargetInUniverse: target.InUniverse,
		Path:             target.ResolvedPath,
		Resolved:         true,
		View:             view,
		NodeDefault:      target.InUniverse && hasNodeDefault(sourceProgram, origin, source, target.TargetMetadata),
	}
}

func resolveExportLinkForLookupFromRecord(
	sourceProgram *program.Program,
	origin *fileExportRecord,
	settings *ModuleSettings,
	ref syntaxModuleRef,
	mode core.ResolutionMode,
) exportLink {
	if !sourceProgram.IsValid() || origin == nil || !ref.hasStringLiteral {
		return exportLink{}
	}
	view := moduleViewFor(ref.attributes)
	if view == moduleViewUnknown {
		return exportLink{}
	}
	if observe := resolveModuleObserver.Load(); observe != nil {
		(*observe)(sourceProgram, origin.pathKey, ref.specifier)
	}
	target := sourceProgram.ResolveModuleFromPath(origin.pathKey, origin.fileName, ref.specifier, mode)
	if !target.Resolved {
		return exportLink{}
	}
	if target.ResolvedPath != "" && settings.IsIgnoredPath(target.ResolvedPath) ||
		target.TargetFileName != "" && settings.IsIgnoredPath(target.TargetFileName) {
		return exportLink{}
	}
	if target.ContentMapperStub {
		return exportLink{UnavailableContentMapper: true}
	}
	return exportLink{
		TargetPathKey:    target.TargetPathKey,
		TargetFileName:   target.TargetFileName,
		TargetMetadata:   target.TargetMetadata,
		TargetInUniverse: target.InUniverse,
		Path:             target.ResolvedPath,
		Resolved:         true,
		View:             view,
		NodeDefault:      target.InUniverse && hasNodeDefaultFromMode(sourceProgram, mode, target.TargetMetadata),
	}
}

func sourceFileHasExport(pathKey tspath.PathKey, exportName string, builder *exportBuilder) (bool, bool) {
	if pathKey == "" {
		return false, false
	}
	sourceProgram := builder.program()
	rec := fileExportRecordFor(sourceProgram, pathKey)
	if rec == nil || rec.syntax == nil {
		return false, false
	}
	if builder.defaultImport {
		info := builder.index.defaultImportInfoOf(sourceProgram, pathKey)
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
	if !rec.syntax.hasExportMapModuleSyntax() {
		return false, false
	}
	if !builder.defaultImport && exportName == defaultExportName && rec.syntax.isDeclarationFile && builder.index.localExportsOf(sourceProgram, pathKey).ImplicitDefault {
		return true, true
	}

	key := exportKey{pathKey: pathKey, name: exportName}
	if builder.seen[key] {
		return false, true
	}
	if builder.seen == nil {
		builder.seen = make(map[exportKey]bool)
	}
	builder.seen[key] = true
	// Keep visited pairs for this entire query. Re-walking a failed star or
	// named re-export branch through another barrel cannot reveal exportName.

	syntheticDefault := compilerOptionsAllowSyntheticDefaultImports(sourceProgram)
	interop := explicitESModuleInterop(sourceProgram)

	// Prioritize local exports over explicit re-exports, and explicit
	// re-exports over star re-exports, independently of statement order.
	reexportIdx := int32(-1)
	var reexportLocal string
	reexportLocalOK := false
	hasStar := false

	for i := range rec.syntax.steps {
		step := &rec.syntax.steps[i]
		switch step.kind {
		case syntaxStepNames:
			if slices.Contains(step.names, exportName) {
				return true, true
			}
		case syntaxStepLocalDefault:
			if exportName == defaultExportName {
				return true, true
			}
		case syntaxStepExportEquals:
			if exportName == defaultExportName && (!step.isNamespaceOnly || syntheticDefault) {
				return true, true
			}
			if slices.Contains(step.names, exportName) {
				return true, true
			}
		case syntaxStepNamespaceExportDecl:
			if interop && slices.Contains(step.names, exportName) {
				return true, true
			}
		case syntaxStepStar:
			hasStar = true
		case syntaxStepNamed:
			for _, spec := range step.specs {
				if spec.Exported != exportName {
					continue
				}
				if !step.fromModule {
					return true, true
				}
				reexportIdx = step.reexportIdx
				reexportLocal = spec.Local
				reexportLocalOK = spec.LocalOK
			}
		}
	}

	if reexportIdx >= 0 {
		if !reexportLocalOK {
			return false, true
		}
		hasName, state := hasExportFromRecord(rec, reexportIdx, reexportLocal, builder)
		if state != exportLookupInspected {
			return true, true
		}
		return hasName, true
	}

	if hasStar && exportName != defaultExportName {
		for i := range rec.syntax.steps {
			step := &rec.syntax.steps[i]
			if step.kind != syntaxStepStar {
				continue
			}
			found, state := hasExportFromRecord(rec, step.reexportIdx, exportName, builder)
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
