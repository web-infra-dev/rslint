package no_duplicates

import (
	_ "embed"
	"slices"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/module"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	rslintUtils "github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/ecmascript"
	"github.com/web-infra-dev/rslint/internal/utils/moduleresolver"
	"github.com/web-infra-dev/rslint/internal/utils/modules"
)

//go:embed no_duplicates.schema.json
var schemaJSON []byte

type ruleOptions struct {
	considerQueryString bool
	preferInline        bool
}

func parseOptions(options []any) ruleOptions {
	opts := ruleOptions{}
	if len(options) == 0 {
		return opts
	}
	optsMap, _ := options[0].(map[string]interface{})
	opts.considerQueryString, _ = optsMap["considerQueryString"].(bool)
	opts.preferInline, _ = optsMap["prefer-inline"].(bool)
	return opts
}

// See: https://github.com/import-js/eslint-plugin-import/blob/main/docs/rules/no-duplicates.md
var NoDuplicatesRule = rule.Rule{
	Name:                     "import/no-duplicates",
	RequiresModuleResolution: true,
	Schema:                   rule.NewSchema(schemaJSON),
	Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		opts := parseOptions(options)

		sourceFile := ctx.SourceFile
		if sourceFile == nil || sourceFile.Statements == nil {
			return nil
		}

		sourceText := sourceFile.Text()
		resolver := importResolver{
			ctx:        ctx,
			opts:       opts,
			sourceText: sourceText,
		}

		// ESLint groups imports by parent scope (n.parent), so imports inside
		// `declare module` blocks are checked independently from top-level imports.
		// processScope recursively handles those independent statement lists.
		processScope(&resolver, sourceFile.Statements.Nodes)

		return nil
	},
}

type importCategory uint8

const (
	valueImport importCategory = iota
	namespaceImport
	defaultTypeImport
	namedTypeImport
	importCategoryCount
)

type importMap struct {
	entries map[string]importEntry
	groups  []duplicateGroup
}

type importEntry struct {
	first      *ast.Node
	groupIndex int // one-based index into importMap.groups; zero means unique
}

type duplicateGroup struct {
	module string
	first  *ast.Node
	rest   []*ast.Node
}

// processScope collects and checks duplicate imports within a single scope (statement list).
func processScope(resolver *importResolver, statements []*ast.Node) {
	// Bucket imports by ESLint's four categories first so categories with fewer
	// than two declarations skip module resolution and map allocation entirely.
	var categoryBacking [importCategoryCount][8]*ast.Node
	var categoryStmts [importCategoryCount][]*ast.Node
	for i := range categoryStmts {
		categoryStmts[i] = categoryBacking[i][:0]
	}
	var moduleDeclBacking [4]*ast.Node
	moduleDeclarations := moduleDeclBacking[:0]

	for _, stmt := range statements {
		if stmt.Kind == ast.KindModuleDeclaration {
			moduleDeclarations = append(moduleDeclarations, stmt)
			continue
		}
		if stmt.Kind != ast.KindImportDeclaration {
			continue
		}

		importDecl := stmt.AsImportDeclaration()
		if importDecl.ModuleSpecifier == nil || !ast.IsStringLiteralLike(importDecl.ModuleSpecifier) {
			continue
		}

		category := getImportCategory(importDecl, resolver.opts)
		categoryStmts[category] = append(categoryStmts[category], stmt)
	}

	for category := range categoryStmts {
		stmts := categoryStmts[category]
		if len(stmts) < 2 {
			continue
		}

		imports := importMap{
			entries: make(map[string]importEntry, len(stmts)),
		}
		for _, stmt := range stmts {
			importDecl := stmt.AsImportDeclaration()
			resolved := resolver.resolve(importDecl)
			if resolved.path == "" {
				continue
			}

			attributes := modules.SourceFromSpecifier(importDecl.ModuleSpecifier).Attributes()
			identity := resolved.path + "\x00" + resolved.resourceSuffix + "\x00" + resolved.typePath + "\x00" + attributes.Key()
			entry, exists := imports.entries[identity]
			if !exists {
				imports.entries[identity] = importEntry{first: stmt}
				continue
			}
			if entry.groupIndex == 0 {
				imports.groups = append(imports.groups, duplicateGroup{
					module: resolved.path,
					first:  entry.first,
					rest:   []*ast.Node{stmt},
				})
				entry.groupIndex = len(imports.groups)
				imports.entries[identity] = entry
				continue
			}
			group := &imports.groups[entry.groupIndex-1]
			group.rest = append(group.rest, stmt)
		}

		if len(imports.groups) > 0 {
			checkImports(resolver, imports)
		}
	}

	for _, declaration := range moduleDeclarations {
		processModuleDeclaration(resolver, declaration)
	}
}

// processModuleDeclaration follows dotted namespace declarations until their
// module block, then processes that block as its own import scope.
func processModuleDeclaration(resolver *importResolver, declaration *ast.Node) {
	body := declaration.AsModuleDeclaration().Body
	if body == nil {
		return
	}
	switch body.Kind {
	case ast.KindModuleBlock:
		blockStatements := body.AsModuleBlock().Statements
		if blockStatements != nil && len(blockStatements.Nodes) > 0 {
			processScope(resolver, blockStatements.Nodes)
		}
	case ast.KindModuleDeclaration:
		// `declare module A.B { ... }` nests as ModuleDeclaration → ModuleDeclaration → ModuleBlock.
		processModuleDeclaration(resolver, body)
	}
}

// getModuleSpecifierText returns the string content of a module specifier node.
// Falls back to extracting text from source when the AST field is empty
// (can happen when the module specifier resolves to an empty filename).
func getModuleSpecifierText(moduleSpecifier *ast.Node, sourceText string) string {
	if moduleSpecifier == nil {
		return ""
	}
	// Use the standard utility to get the string literal value.
	if text := rslintUtils.GetStaticStringValue(moduleSpecifier); text != "" {
		return text
	}
	// Fallback: extract text directly from source, stripping quotes.
	pos := scanner.SkipTrivia(sourceText, moduleSpecifier.Pos())
	end := moduleSpecifier.End()
	if pos >= end || pos >= len(sourceText) || end > len(sourceText) {
		return ""
	}
	raw := sourceText[pos:end]
	if len(raw) >= 2 {
		first := raw[0]
		last := raw[len(raw)-1]
		if (first == '\'' && last == '\'') || (first == '"' && last == '"') || (first == '`' && last == '`') {
			return raw[1 : len(raw)-1]
		}
	}
	return raw
}

type moduleIdentity struct {
	path           string
	typePath       string
	resourceSuffix string
}

// commentNodeFactory is shared across comment-range scans. tsgo's scanner only
// calls NewCommentRange, which is stateless.
var commentNodeFactory = &ast.NodeFactory{}

type importResolver struct {
	ctx                 rule.RuleContext
	opts                ruleOptions
	sourceText          string
	normalMode          core.ResolutionMode
	hasNormalMode       bool
	commentsKnown       bool
	hasComments         bool
	importerFile        string
	importerDir         string
	importerDirMismatch bool
	importerResolved    bool
	existsCache         map[string]bool
	canonicalCache      map[string]string
}

func (r *importResolver) importerIdentity() (fileName, dir string, dirMismatch bool) {
	if !r.importerResolved {
		rawFileName := r.ctx.SourceFile.FileName().AsString()
		fileName = r.physicalPath(rawFileName)
		dir = tspath.GetDirectoryPath(fileName)
		dirMismatch = dir != r.physicalPath(tspath.GetDirectoryPath(rawFileName))
		r.importerFile = fileName
		r.importerDir = dir
		r.importerDirMismatch = dirMismatch
		r.importerResolved = true
		return fileName, dir, dirMismatch
	}
	return r.importerFile, r.importerDir, r.importerDirMismatch
}

type runtimeOptionsKey struct{ mode core.ResolutionMode }

func runtimeResolutionOptions(p *program.Program, mode core.ResolutionMode) *moduleresolver.PreparedOptions {
	return program.CachedByUniverse(p, runtimeOptionsKey{mode}, func() *moduleresolver.PreparedOptions {
		options := p.Options().Clone()
		options.NoDtsResolution = core.TSTrue
		runtimeOptions := moduleresolver.Options{
			Conditions: module.GetConditions(options, mode), NodeExports: true,
			PreserveSymlinks: options.PreserveSymlinks == core.TSTrue,
		}
		if mode == core.ResolutionModeCommonJS {
			// require's extensionless lookup accepts .js, .json and .node;
			// .mjs and .cjs need an explicit extension.
			runtimeOptions.Extensions = []string{".js", ".json", ".node"}
			runtimeOptions.LiteralPaths = true
		}
		return moduleresolver.PrepareOptions(runtimeOptions)
	})
}

// resolve groups imports by their runtime path and any distinct type target.
func (r *importResolver) resolve(importDecl *ast.ImportDeclaration) moduleIdentity {
	moduleSpecifier := importDecl.ModuleSpecifier
	if moduleSpecifier == nil || !ast.IsStringLiteralLike(moduleSpecifier) {
		return moduleIdentity{}
	}

	sourcePath, query, hasQuery := strings.Cut(getModuleSpecifierText(moduleSpecifier, r.sourceText), "?")
	identity := moduleIdentity{path: sourcePath}
	// On POSIX a backslash can name a different file. TypeScript's separator
	// normalization cannot prove equivalence for these authored requests.
	posixBackslash := strings.ContainsRune(sourcePath, '\\') && tspath.GetRootLength(program.FromContext(&r.ctx).CurrentDirectory()) == 1
	if !posixBackslash {
		resolvedPath, mode := r.compilerTarget(importDecl, sourcePath)
		resolvedIsSameAsType := false
		if rawFilePath, resolved, ok := r.resolveExistingFile(sourcePath, resolvedPath); ok {
			identity.path = resolved
			resolvedIsSameAsType = rawFilePath == resolvedPath
		} else if resolved, usedResolvedPath, ok := r.resolveModule(importDecl, sourcePath, resolvedPath, mode); ok {
			identity = resolved
			resolvedIsSameAsType = usedResolvedPath
		}
		// Equal runtime targets can expose different type targets, including
		// through local symlinks. Both must agree before imports can be merged.
		if resolvedPath != "" && !resolvedIsSameAsType {
			typePath := r.canonicalPath(resolvedPath)
			if typePath != identity.path {
				identity.typePath = typePath
			}
		}
	}
	if r.opts.considerQueryString && hasQuery {
		identity.path += "?" + query
	}
	return identity
}

func (r *importResolver) fileExists(filePath string) bool {
	if exists, ok := r.existsCache[filePath]; ok {
		return exists
	}
	exists := program.FromContext(&r.ctx).FileExists(filePath)
	if r.existsCache == nil {
		r.existsCache = make(map[string]bool)
	}
	r.existsCache[filePath] = exists
	return exists
}

// TypeScript substitutes .ts for .js even when both files exist. An existing
// file named by the import is a stronger identity than its type-checking target.
func (r *importResolver) resolveExistingFile(sourcePath, resolvedPath string) (string, string, bool) {
	if !program.FromContext(&r.ctx).IsValid() || !tspath.IsExternalModuleNameRelative(sourcePath) {
		return "", "", false
	}
	_, importerDir, _ := r.importerIdentity()
	filePath := tspath.ResolvePath(importerDir, sourcePath)
	if (tspath.IsDeclarationFileName(filePath) || filePath != resolvedPath) && !r.fileExists(filePath) {
		return "", "", false
	}
	return filePath, r.canonicalPath(filePath), true
}

func (r *importResolver) canonicalPath(filePath string) string {
	if canonical, ok := r.canonicalCache[filePath]; ok {
		return canonical
	}
	canonical := program.FromContext(&r.ctx).FS().CaseSensitivity().Canonicalize(r.physicalPath(filePath))
	if r.canonicalCache == nil {
		r.canonicalCache = make(map[string]string)
	}
	r.canonicalCache[filePath] = canonical
	return canonical
}

func (r *importResolver) physicalPath(filePath string) string {
	p := program.FromContext(&r.ctx)
	if p.Options().PreserveSymlinks != core.TSTrue {
		if rooted, ok := tspath.TryRootedPathFromAbsolute(filePath); ok {
			if realPath := p.FS().Realpath(rooted); realPath != "" {
				filePath = realPath.AsString()
			}
		}
	}
	return filePath
}

// A compiler-only alias can also select the .ts side of a .js/.ts pair. In
// that case its resolved path does not prove runtime equivalence: retain the
// authored request instead of merging it into an explicit file import.
func (r *importResolver) hasRuntimeSibling(resolvedPath string) bool {
	extension := tspath.TryGetExtensionFromPath(resolvedPath)
	var runtimeExtensions []string
	switch extension {
	case tspath.ExtensionTs, tspath.ExtensionTsx, tspath.ExtensionDts:
		runtimeExtensions = []string{tspath.ExtensionJs, tspath.ExtensionJsx}
	case tspath.ExtensionMts, tspath.ExtensionDmts:
		runtimeExtensions = []string{tspath.ExtensionMjs}
	case tspath.ExtensionCts, tspath.ExtensionDcts:
		runtimeExtensions = []string{tspath.ExtensionCjs}
	default:
		return false
	}
	stem := strings.TrimSuffix(resolvedPath, extension)
	for _, runtimeExtension := range runtimeExtensions {
		if r.fileExists(stem + runtimeExtension) {
			return true
		}
	}
	return false
}

func (r *importResolver) hasPathAlias(importDecl *ast.ImportDeclaration, sourcePath string) bool {
	return moduleresolver.HasPathAliasAt(program.FromContext(&r.ctx), r.ctx.SourceFile, sourcePath, modules.SourceFromSpecifier(importDecl.ModuleSpecifier))
}

func (r *importResolver) compilerTarget(importDecl *ast.ImportDeclaration, sourcePath string) (string, core.ResolutionMode) {
	p := program.FromContext(&r.ctx)
	if !p.IsValid() {
		return "", core.ModuleKindNone
	}
	moduleSpecifier := importDecl.ModuleSpecifier

	// Ordinary imports share a mode; type-only declarations can override it.
	mode := r.normalMode
	hasOverride := false
	if importDecl.ImportClause != nil && importDecl.ImportClause.AsImportClause().IsTypeOnly() && importDecl.Attributes != nil {
		mode, hasOverride = importDecl.Attributes.GetResolutionModeOverride(nil)
	}
	if !hasOverride && !r.hasNormalMode {
		mode = p.GetModeForUsageLocation(r.ctx.SourceFile, moduleSpecifier)
		r.normalMode = mode
		r.hasNormalMode = true
	}

	source := modules.SourceFromSpecifier(moduleSpecifier)
	resolvedPath := p.GetResolvedModulePath(r.ctx.SourceFile, source, mode)
	if sourcePath != moduleSpecifier.Text() {
		// Query handling belongs to the grouping key, including when another
		// request without the query already has a cached type target.
		if resolved, _, ok := p.ResolveModuleNameAt(r.ctx.SourceFile, sourcePath, source); ok {
			resolvedPath = resolved
		}
	}
	return resolvedPath, mode
}

func (r *importResolver) resolveModule(importDecl *ast.ImportDeclaration, sourcePath, resolvedPath string, mode core.ResolutionMode) (moduleIdentity, bool, bool) {
	p := program.FromContext(&r.ctx)
	if !p.IsValid() {
		return moduleIdentity{}, false, false
	}
	fileName, _, dirMismatch := r.importerIdentity()
	relative := tspath.IsExternalModuleNameRelative(sourcePath)
	if !relative && !r.hasPathAlias(importDecl, sourcePath) || relative && mode == core.ResolutionModeCommonJS {
		// Package entry points can share declarations while loading distinct
		// runtime files. Use the existing resolver without the automatic types
		// condition, retaining the request's import/require and custom conditions.
		resolved := runtimeResolutionOptions(p, mode).Resolve(p, sourcePath, fileName)
		if resolved.Path != "" {
			// runtimeResolutionOptions already enforces PreserveSymlinks via
			// moduleresolver, so resolved.Path needs canonicalization only.
			identity := moduleIdentity{path: p.FS().CaseSensitivity().Canonicalize(resolved.Path)}
			if mode != core.ResolutionModeCommonJS {
				// Export-target URL suffixes select ESM instances independently of
				// considerQueryString, which controls the authored request only.
				identity.resourceSuffix = resolved.ResourceSuffix
			}
			return identity, resolved.Path == resolvedPath, true
		}
	}

	// A symlinked importer can run from a different directory than the one
	// used by the compiler cache. That cache cannot prove runtime identity.
	if dirMismatch {
		return moduleIdentity{}, false, false
	}

	if resolvedPath == "" {
		return moduleIdentity{}, false, false
	}
	// A declaration alone does not identify the file a value import loads.
	if tspath.IsDeclarationFileName(resolvedPath) && !modules.SourceFromSpecifier(importDecl.ModuleSpecifier).TypeOnly() {
		return moduleIdentity{}, false, false
	}
	if r.hasRuntimeSibling(resolvedPath) {
		return moduleIdentity{}, false, false
	}
	return moduleIdentity{path: r.canonicalPath(resolvedPath)}, true, true
}

func (r *importResolver) hasProblematicComments(node *ast.Node) bool {
	if !r.commentsKnown {
		r.commentsKnown = true
		r.hasComments = strings.Contains(r.sourceText, "//") || strings.Contains(r.sourceText, "/*")
	}
	if !r.hasComments {
		return false
	}
	return hasProblematicComments(node, r.sourceText, r.ctx.SourceFile, commentNodeFactory)
}

// getImportCategory mirrors the ESLint rule's `getImportMap` routing.
func getImportCategory(importDecl *ast.ImportDeclaration, opts ruleOptions) importCategory {
	clause := importDecl.ImportClause
	if clause == nil {
		// Side-effect-only import: `import './foo'`
		return valueImport
	}

	importClause := clause.AsImportClause()

	if !opts.preferInline && importClause.IsTypeOnly() {
		// `import type X from ...` → defaultTypesImported
		// `import type {X} from ...` → namedTypesImported
		if importClause.Name() != nil && importClause.NamedBindings == nil {
			return defaultTypeImport
		}
		return namedTypeImport
	}

	// `import { type x } from './foo'` → namedTypesImported (when not prefer-inline)
	if !opts.preferInline && hasInlineTypeSpecifiers(importClause) {
		return namedTypeImport
	}

	if importClause.NamedBindings != nil && ast.IsNamespaceImport(importClause.NamedBindings) {
		return namespaceImport
	}

	return valueImport
}

// hasInlineTypeSpecifiers checks if any import specifier has the inline `type` modifier
// (e.g., `import { type x } from './foo'`).
func hasInlineTypeSpecifiers(clause *ast.ImportClause) bool {
	if clause.NamedBindings == nil || clause.NamedBindings.Kind != ast.KindNamedImports {
		return false
	}
	namedImports := clause.NamedBindings.AsNamedImports()
	if namedImports.Elements == nil {
		return false
	}
	for _, elem := range namedImports.Elements.Nodes {
		spec := elem.AsImportSpecifier()
		if spec != nil && spec.IsTypeOnly {
			return true
		}
	}
	return false
}

// hasValueSpecifier checks if any named specifier lacks the inline `type` modifier.
func hasValueSpecifier(clause *ast.ImportClause) bool {
	if clause.NamedBindings == nil || clause.NamedBindings.Kind != ast.KindNamedImports {
		return false
	}
	namedImports := clause.NamedBindings.AsNamedImports()
	if namedImports.Elements == nil {
		return false
	}
	for _, elem := range namedImports.Elements.Nodes {
		if spec := elem.AsImportSpecifier(); spec != nil && !spec.IsTypeOnly {
			return true
		}
	}
	return false
}

// hasValueBinding returns true if an import that is not `import type` binds a
// default or a named specifier without the inline `type` modifier.
func hasValueBinding(node *ast.Node) bool {
	importDecl := node.AsImportDeclaration()
	if importDecl.ImportClause == nil {
		return false
	}
	clause := importDecl.ImportClause.AsImportClause()
	return clause.Name() != nil || hasValueSpecifier(clause)
}

// hasNamedSpecifiers returns true if the import has non-default, non-namespace specifiers
// (i.e., `import { x, y }` or `import { type z }`).
func hasNamedSpecifiers(node *ast.Node) bool {
	importDecl := node.AsImportDeclaration()
	if importDecl.ImportClause == nil {
		return false
	}
	clause := importDecl.ImportClause.AsImportClause()
	if clause.NamedBindings == nil || clause.NamedBindings.Kind != ast.KindNamedImports {
		return false
	}
	namedImports := clause.NamedBindings.AsNamedImports()
	return namedImports.Elements != nil && len(namedImports.Elements.Nodes) > 0
}

// getDefaultImportName returns the default import identifier name, or empty string.
func getDefaultImportName(node *ast.Node) string {
	importDecl := node.AsImportDeclaration()
	if importDecl.ImportClause == nil {
		return ""
	}
	nameNode := importDecl.ImportClause.AsImportClause().Name()
	if nameNode != nil {
		return nameNode.AsIdentifier().Text
	}
	return ""
}

// hasNamespaceImport returns true if the import uses `* as ns` binding.
func hasNamespaceImport(node *ast.Node) bool {
	importDecl := node.AsImportDeclaration()
	if importDecl.ImportClause == nil {
		return false
	}
	nb := importDecl.ImportClause.AsImportClause().NamedBindings
	return nb != nil && ast.IsNamespaceImport(nb)
}

// isTypeOnlyImport returns true for `import type ...` declarations.
func isTypeOnlyImport(node *ast.Node) bool {
	importDecl := node.AsImportDeclaration()
	if importDecl.ImportClause == nil {
		return false
	}
	return importDecl.ImportClause.AsImportClause().IsTypeOnly()
}

func makeMessage(module string) rule.RuleMessage {
	return rule.RuleMessage{
		Id:          "noDuplicates",
		Description: "'" + module + "' imported multiple times.",
	}
}

// checkImports reports errors for every module that has more than one import.
// The autofix (if applicable) is attached to the first import; all others get plain reports.
// Groups are reported in document order (by position of first import in each group).
func checkImports(resolver *importResolver, imports importMap) {
	// Sort by position of the first import to ensure deterministic, document-order output.
	slices.SortFunc(imports.groups, func(a, b duplicateGroup) int {
		return a.first.Pos() - b.first.Pos()
	})

	for _, g := range imports.groups {
		msg := makeMessage(g.module)

		firstSource := g.first.AsImportDeclaration().ModuleSpecifier
		resolver.ctx.ReportNodeWithDeferredFixes(firstSource, msg, func() []rule.RuleFix {
			return getFix(resolver, g.first, g.rest)
		})

		for _, node := range g.rest {
			resolver.ctx.ReportNode(node.AsImportDeclaration().ModuleSpecifier, msg)
		}
	}
}

type specifierInfo struct {
	importNode    *ast.Node
	elements      []*ast.Node // named specifiers; empty for `import {} from ...`
	openBrace     int
	closeBrace    int
	trailingComma bool
}

// specifierKey describes what a named specifier binds. Two specifiers with the
// same local name are merged only when their keys are equal.
type specifierKey struct {
	imported string
	typeOnly bool
}

func newSpecifierKey(spec *ast.ImportSpecifier, importTypeOnly bool) specifierKey {
	imported := spec.Name()
	if spec.PropertyName != nil {
		imported = spec.PropertyName
	}
	return specifierKey{imported: imported.Text(), typeOnly: importTypeOnly || spec.IsTypeOnly}
}

// getFix builds autofix operations to merge duplicate imports into the first one.
// Returns nil when autofix is not possible (comments, namespace imports, conflicting defaults).
func getFix(resolver *importResolver, first *ast.Node, rest []*ast.Node) []rule.RuleFix {
	text := resolver.sourceText
	opts := resolver.opts

	// Bail: first import has comments or is a namespace import.
	if hasNamespaceImport(first) || resolver.hasProblematicComments(first) {
		return nil
	}

	// Bail: multiple different default import names (user must choose which to keep).
	firstDefaultName := getDefaultImportName(first)
	defaultImportName := firstDefaultName
	addedDefaultIsValue := false
	for _, node := range rest {
		if name := getDefaultImportName(node); name != "" {
			if defaultImportName != "" && name != defaultImportName {
				return nil
			}
			defaultImportName = name
			if !isTypeOnlyImport(node) {
				addedDefaultIsValue = true
			}
		}
	}

	// Collect named specifiers and removable side-effect/default imports in one
	// pass. Imports with comments or namespace bindings stay untouched.
	var specifiers []specifierInfo
	var unnecessaryImports []*ast.Node
	var sideEffectImports []*ast.Node
	mergesNonTypeOnly := false
	mergesValueBinding := false
	for _, node := range rest {
		if hasNamespaceImport(node) || resolver.hasProblematicComments(node) {
			continue
		}

		importDecl := node.AsImportDeclaration()
		if importDecl.ImportClause == nil {
			sideEffectImports = append(sideEffectImports, node)
			continue
		}
		clause := importDecl.ImportClause.AsImportClause()
		if clause.NamedBindings == nil || clause.NamedBindings.Kind != ast.KindNamedImports {
			unnecessaryImports = append(unnecessaryImports, node)
			continue
		}

		openBrace, closeBrace := findBraces(node, text)
		if openBrace < 0 || closeBrace < 0 {
			namedImports := clause.NamedBindings.AsNamedImports()
			if namedImports.Elements == nil || len(namedImports.Elements.Nodes) == 0 {
				unnecessaryImports = append(unnecessaryImports, node)
			}
			continue
		}

		namedImports := clause.NamedBindings.AsNamedImports()
		if !clause.IsTypeOnly() {
			mergesNonTypeOnly = true
			mergesValueBinding = mergesValueBinding || hasValueSpecifier(clause)
		}
		info := specifierInfo{importNode: node, openBrace: openBrace, closeBrace: closeBrace}
		if namedImports.Elements != nil {
			info.elements = namedImports.Elements.Nodes
			info.trailingComma = namedImports.Elements.HasTrailingComma()
		}
		specifiers = append(specifiers, info)
	}

	shouldAddDefault := firstDefaultName == "" && defaultImportName != ""
	if shouldAddDefault {
		// A type-only default cannot share a statement with other bindings
		// without rewriting it to `type default as X`.
		if !addedDefaultIsValue {
			return nil
		}
		mergesNonTypeOnly = true
		mergesValueBinding = true
	}

	firstTypeOnly := isTypeOnlyImport(first)
	if firstTypeOnly && firstDefaultName != "" && (len(specifiers) > 0 || mergesNonTypeOnly) {
		return nil
	}

	// `import type` erases every binding, so merged imports that are not
	// type-only need the inline form, with `type` on each type-only specifier.
	convertFirst := firstTypeOnly && (opts.preferInline && len(specifiers) > 0 || mergesNonTypeOnly)
	targetInline := !firstTypeOnly || convertFirst

	// A bare import is the only form TypeScript always keeps for its side
	// effects. Without a value binding the merged import can be elided, so
	// a bare import is neither removed nor turned into a named import.
	firstIsBare := first.AsImportDeclaration().ImportClause == nil
	targetHasValue := mergesValueBinding || !firstTypeOnly && hasValueBinding(first)
	if !targetHasValue {
		if firstIsBare {
			specifiers = nil
		} else {
			sideEffectImports = nil
		}
	}
	unnecessaryImports = append(unnecessaryImports, sideEffectImports...)

	shouldAddSpecifiers := len(specifiers) > 0
	shouldRemoveUnnecessary := len(unnecessaryImports) > 0

	if !shouldAddDefault && !shouldAddSpecifiers && !shouldRemoveUnnecessary {
		return nil
	}

	// --- Build merged specifier text, deduplicating by local name ---

	firstOpenBrace, firstCloseBrace := findBraces(first, text)
	firstHasTrailingComma := false
	firstIsEmpty := !hasNamedSpecifiers(first)

	seen := make(map[string]specifierKey)
	if !firstIsEmpty {
		elements := first.AsImportDeclaration().ImportClause.AsImportClause().NamedBindings.AsNamedImports().Elements
		firstHasTrailingComma = elements.HasTrailingComma()
		for _, elem := range elements.Nodes {
			spec := elem.AsImportSpecifier()
			seen[spec.Name().Text()] = newSpecifierKey(spec, firstTypeOnly)
		}
	}

	// Build specifiersText following ESLint's reduce pattern:
	// `needsComma` tracks whether the next segment needs a leading comma.
	var specBuf strings.Builder
	needsComma := !firstHasTrailingComma && !firstIsEmpty

	for _, info := range specifiers {
		typeOnly := isTypeOnlyImport(info.importNode)

		// Copy each specifier's source text up to the comma that follows it, so
		// comments, string-literal names and layout survive the merge.
		for i, elem := range info.elements {
			spec := elem.AsImportSpecifier()
			key := newSpecifierKey(spec, typeOnly)
			localName := spec.Name().Text()
			if existing, ok := seen[localName]; ok {
				if existing != key {
					// One local name bound to different imports does not compile.
					return nil
				}
				continue
			}
			seen[localName] = key

			start := elem.Pos()
			end := info.closeBrace
			tail := ""
			if i+1 < len(info.elements) {
				end = info.elements[i+1].Pos() - 1
			} else if info.trailingComma {
				// Drop the trailing comma but keep the comments after it.
				end = scanner.SkipTrivia(text, elem.End())
				tail = text[end+1 : info.closeBrace]
			}

			if needsComma {
				specBuf.WriteByte(',')
			}
			specStart := scanner.SkipTrivia(text, start)
			specBuf.WriteString(text[start:specStart])
			if targetInline && typeOnly {
				specBuf.WriteString("type ")
			}
			specBuf.WriteString(text[specStart:end])
			specBuf.WriteString(tail)
			needsComma = true
		}

		if len(info.elements) == 0 {
			if inner := text[info.openBrace+1 : info.closeBrace]; ecmascript.StringTrim(inner) != "" {
				// Keep comments from empty braces, as upstream does for `import {/*c*/}`.
				specBuf.WriteString(inner)
			}
		}
	}

	specifiersText := specBuf.String()

	// --- Build fix operations ---

	firstDecl := first.AsImportDeclaration()
	fixCapacity := len(specifiers) + len(unnecessaryImports) + 2
	if convertFirst && firstDecl.ImportClause != nil {
		bindings := firstDecl.ImportClause.AsImportClause().NamedBindings
		if bindings != nil && bindings.Kind == ast.KindNamedImports && bindings.AsNamedImports().Elements != nil {
			fixCapacity += len(bindings.AsNamedImports().Elements.Nodes)
		}
	}
	fixes := make([]rule.RuleFix, 0, fixCapacity)
	firstTrimmedPos := scanner.SkipTrivia(text, first.Pos())
	importKeywordEnd := firstTrimmedPos + len("import")

	// Convert `import type {a}` → `import {type a}`.
	if convertFirst {
		// Remove the `type` keyword after `import`.
		if typeRange := findTypeKeyword(first, text); typeRange.Pos() >= 0 {
			fixes = append(fixes, rule.RuleFix{Range: typeRange, Text: ""})
		}
		// Prefix each existing specifier in the first import with `type`,
		// before its property name when it is aliased (`type a as b`).
		if firstOpenBrace >= 0 && firstCloseBrace >= 0 {
			clause := firstDecl.ImportClause.AsImportClause()
			if clause.NamedBindings != nil && clause.NamedBindings.Kind == ast.KindNamedImports {
				for _, elem := range clause.NamedBindings.AsNamedImports().Elements.Nodes {
					if spec := elem.AsImportSpecifier(); spec != nil && !spec.IsTypeOnly {
						specPos := scanner.SkipTrivia(text, elem.Pos())
						fixes = append(fixes, rule.RuleFix{
							Range: core.NewTextRange(specPos, specPos),
							Text:  "type ",
						})
					}
				}
			}
		}
	}

	// Insert specifiers / default import into the first import.
	switch {
	case shouldAddDefault && firstOpenBrace < 0 && shouldAddSpecifiers:
		// `import './foo'` → `import def, {...} from './foo'`
		fixes = append(fixes, rule.RuleFix{
			Range: core.NewTextRange(importKeywordEnd, importKeywordEnd),
			Text:  " " + defaultImportName + ", {" + specifiersText + "} from",
		})
	case shouldAddDefault && firstOpenBrace < 0 && !shouldAddSpecifiers:
		// `import './foo'` → `import def from './foo'`
		fixes = append(fixes, rule.RuleFix{
			Range: core.NewTextRange(importKeywordEnd, importKeywordEnd),
			Text:  " " + defaultImportName + " from",
		})
	case shouldAddDefault && firstOpenBrace >= 0:
		// `import {...} from './foo'` → `import def, {...} from './foo'`
		fixes = append(fixes, rule.RuleFix{
			Range: core.NewTextRange(importKeywordEnd, importKeywordEnd),
			Text:  " " + defaultImportName + ",",
		})
		if shouldAddSpecifiers {
			fixes = append(fixes, rule.RuleFix{
				Range: core.NewTextRange(firstCloseBrace, firstCloseBrace),
				Text:  specifiersText,
			})
		}
	case !shouldAddDefault && firstOpenBrace < 0 && shouldAddSpecifiers:
		if firstDecl.ImportClause != nil && firstDecl.ImportClause.AsImportClause().Name() != nil {
			// `import def from './foo'` → `import def, {...} from './foo'`
			defName := firstDecl.ImportClause.AsImportClause().Name()
			fixes = append(fixes, rule.RuleFix{
				Range: core.NewTextRange(defName.End(), defName.End()),
				Text:  ", {" + specifiersText + "}",
			})
		} else {
			// `import './foo'` → `import {...} from './foo'`
			fixes = append(fixes, rule.RuleFix{
				Range: core.NewTextRange(importKeywordEnd, importKeywordEnd),
				Text:  " {" + specifiersText + "} from",
			})
		}
	case !shouldAddDefault && firstOpenBrace >= 0 && shouldAddSpecifiers:
		// `import {...} from './foo'` → `import {..., ...} from './foo'`
		fixes = append(fixes, rule.RuleFix{
			Range: core.NewTextRange(firstCloseBrace, firstCloseBrace),
			Text:  specifiersText,
		})
	}

	// Remove merged and unnecessary imports.
	for _, spec := range specifiers {
		fixes = append(fixes, rule.RuleFix{
			Range: getRemoveRange(spec.importNode, text),
			Text:  "",
		})
	}
	for _, node := range unnecessaryImports {
		fixes = append(fixes, rule.RuleFix{
			Range: getRemoveRange(node, text),
			Text:  "",
		})
	}

	if len(fixes) == 0 {
		return nil
	}
	return fixes
}

// getRemoveRange returns the text range to delete an import node,
// including the trailing newline if present.
func getRemoveRange(node *ast.Node, text string) core.TextRange {
	trimmedPos := scanner.SkipTrivia(text, node.Pos())
	end := node.End()
	if end < len(text) && text[end] == '\n' {
		end++
	}
	return core.NewTextRange(trimmedPos, end)
}

// findBraces returns the source positions of `{` and `}` in an import's named bindings.
// Returns (-1, -1) when the import has no named bindings.
func findBraces(node *ast.Node, text string) (openBrace int, closeBrace int) {
	importDecl := node.AsImportDeclaration()
	if importDecl.ImportClause == nil {
		return -1, -1
	}
	clause := importDecl.ImportClause.AsImportClause()
	if clause.NamedBindings == nil || clause.NamedBindings.Kind != ast.KindNamedImports {
		return -1, -1
	}

	namedImports := clause.NamedBindings.AsNamedImports()
	pos := namedImports.Pos()
	end := namedImports.End()

	openBrace = -1
	for i := pos; i < end; i++ {
		if text[i] == '{' {
			openBrace = i
			break
		}
	}

	closeBrace = -1
	for i := end - 1; i > pos; i-- {
		if text[i] == '}' {
			closeBrace = i
			break
		}
	}
	return
}

// findTypeKeyword locates the `type` keyword in `import type {...}` and returns
// its range including the trailing space, so removing it converts to `import {...}`.
func findTypeKeyword(node *ast.Node, text string) core.TextRange {
	trimmedPos := scanner.SkipTrivia(text, node.Pos())
	searchStart := trimmedPos + len("import")
	importDecl := node.AsImportDeclaration()
	if importDecl.ImportClause == nil {
		return core.NewTextRange(-1, -1)
	}

	searchEnd := importDecl.ImportClause.End()
	if searchEnd > len(text) {
		searchEnd = len(text)
	}

	idx := strings.Index(text[searchStart:searchEnd], "type")
	if idx < 0 {
		return core.NewTextRange(-1, -1)
	}

	typeStart := searchStart + idx
	typeEnd := typeStart + len("type")
	// Include trailing space so `import type {` becomes `import {`.
	if typeEnd < len(text) && text[typeEnd] == ' ' {
		typeEnd++
	}
	return core.NewTextRange(typeStart, typeEnd)
}

// ---------------------------------------------------------------------------
// Comment detection — autofix bails when comments make merging ambiguous.
// ---------------------------------------------------------------------------

// hasProblematicComments returns true when comments near the import make autofix risky.
// This mirrors ESLint's hasProblematicComments: it checks before, after, and inside
// the import (but outside the `{ ... }` specifier list).
func hasProblematicComments(node *ast.Node, text string, sourceFile *ast.SourceFile, factory *ast.NodeFactory) bool {
	return hasCommentBefore(node, text, sourceFile, factory) ||
		hasCommentAfter(node, text, sourceFile, factory) ||
		hasCommentInsideNonSpecifiers(node, text, sourceFile)
}

// hasCommentBefore returns true if a leading comment ends on the line before or
// the same line as the import starts.
func hasCommentBefore(node *ast.Node, text string, sourceFile *ast.SourceFile, factory *ast.NodeFactory) bool {
	lineStarts := sourceFile.ECMALineMap()
	trimmedPos := scanner.SkipTrivia(text, node.Pos())
	nodeLine := scanner.ComputeLineOfPosition(lineStarts, trimmedPos)

	for commentRange := range scanner.GetLeadingCommentRanges(factory, text, node.Pos()) {
		if scanner.ComputeLineOfPosition(lineStarts, commentRange.End()) >= nodeLine-1 {
			return true
		}
	}
	return false
}

// hasCommentAfter returns true if a trailing comment starts on the same line
// as the import ends.
func hasCommentAfter(node *ast.Node, text string, sourceFile *ast.SourceFile, factory *ast.NodeFactory) bool {
	lineStarts := sourceFile.ECMALineMap()
	nodeEndLine := scanner.ComputeLineOfPosition(lineStarts, node.End())

	for commentRange := range scanner.GetTrailingCommentRanges(factory, text, node.End()) {
		if scanner.ComputeLineOfPosition(lineStarts, commentRange.Pos()) == nodeEndLine {
			return true
		}
	}
	return false
}

// hasCommentInsideNonSpecifiers returns true if there's a comment inside the import
// statement but outside the `{ ... }` specifier list — e.g., `import/* c */{x} from './foo'`
// or `import{y}from/* c */'./foo'`.
// Uses direct text scanning because scanner-based APIs (GetLeadingCommentRanges,
// GetTrailingCommentRanges) only detect comments adjacent to line boundaries,
// missing inline comments between tokens on the same line.
func hasCommentInsideNonSpecifiers(node *ast.Node, text string, sourceFile *ast.SourceFile) bool {
	importDecl := node.AsImportDeclaration()
	if importDecl == nil || importDecl.ModuleSpecifier == nil {
		return false
	}

	trimmedPos := scanner.SkipTrivia(text, node.Pos())
	importEnd := trimmedPos + len("import")
	specStart := scanner.SkipTrivia(text, importDecl.ModuleSpecifier.Pos())

	openBrace, closeBrace := findBraces(node, text)

	// Region 1: between `import` keyword and `{` (or module specifier if no braces).
	region1End := specStart
	if openBrace >= 0 {
		region1End = openBrace + 1
	}
	if hasCommentInRegion(text, importEnd, region1End) {
		return true
	}

	// Region 2: between `}` and module specifier (only when braces exist).
	if closeBrace >= 0 && hasCommentInRegion(text, closeBrace, specStart) {
		return true
	}
	return false
}

// hasCommentInRegion checks for `//` or `/*` comment tokens in a text range.
func hasCommentInRegion(text string, start, end int) bool {
	if start < 0 || end < 0 || start >= end || start >= len(text) {
		return false
	}
	if end > len(text) {
		end = len(text)
	}
	region := text[start:end]
	return strings.Contains(region, "/*") || strings.Contains(region, "//")
}
