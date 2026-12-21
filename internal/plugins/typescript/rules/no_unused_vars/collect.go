package no_unused_vars

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/typescriptutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/scope"
	"github.com/web-infra-dev/rslint/internal/utils/scopeanalysis"
)

type classifiedReference = typescriptutil.ClassifiedReference
type logicalVariable = typescriptutil.LogicalVariable

type scopeParamBoundary struct {
	lastUsed int
	indexBy  map[*logicalVariable]int
}

type collectedVariables struct {
	*typescriptutil.CollectedVariables
	unresolvedByName  map[string][]classifiedReference
	usedInlineGlobals map[string]bool
	paramBoundaries   map[*scope.Scope]scopeParamBoundary
	// compilerJSX caches TypeScript's own compiler JSX runtime lazily so
	// import autofix removal never deletes a binding that tsc may still need
	// without triggering SubtreeFacts() on files with no unused imports.
	compilerJSX           scopeanalysis.JSXRuntime
	compilerJSXChecked    bool
	hasJSX                bool
	hasJSXFragmentChecked bool
	hasJSXFragment        bool
}

func (c *collectedVariables) mayBeCompilerJSXBinding(ctx rule.RuleContext, name string) bool {
	file := ctx.SourceFile
	if file == nil || file.LanguageVariant != core.LanguageVariantJSX {
		return false
	}
	if !c.compilerJSXChecked {
		c.compilerJSXChecked = true
		c.compilerJSX = scopeanalysis.CompilerJSXRuntimeFor(ctx)
		if !c.compilerJSX.Automatic {
			c.hasJSX = file.SubtreeFacts()&ast.SubtreeContainsJsx != 0
		}
	}
	if !c.hasJSX || c.compilerJSX.Automatic {
		return false
	}
	// Scan for fragments only if their presence could change the result.
	if c.compilerJSX.MayRequireBinding(name, false) {
		return true
	}
	if !c.compilerJSX.MayRequireBinding(name, true) {
		return false
	}
	if !c.hasJSXFragmentChecked {
		c.hasJSXFragmentChecked = true
		c.hasJSXFragment = scopeanalysis.ContainsJSXFragment(file)
	}
	return c.hasJSXFragment
}

func collectFileVariables(
	ctx rule.RuleContext,
	manager *scope.Manager,
	hasNonGlobalScope bool,
	inlineGlobals []rule.InlineGlobal,
	trackInlineGlobals bool,
) *collectedVariables {
	collected := &collectedVariables{}

	if trackInlineGlobals {
		for _, inlineGlobal := range inlineGlobals {
			if !inlineGlobal.Access.IsDeclared() || len(inlineGlobal.NameRanges) == 0 {
				continue
			}
			if collected.unresolvedByName == nil {
				collected.unresolvedByName = make(map[string][]classifiedReference, len(inlineGlobals))
			}
			collected.unresolvedByName[inlineGlobal.Name] = nil
		}
	}

	var onUnresolved func(ref *scope.Reference)
	if collected.unresolvedByName != nil {
		onUnresolved = func(ref *scope.Reference) {
			name := ref.Identifier.Text()
			if _, tracked := collected.unresolvedByName[name]; !tracked {
				return
			}
			isRead, isWrite := typescriptutil.ClassifyReference(ref.Identifier, manager.PatternTargets)
			collected.unresolvedByName[name] = append(collected.unresolvedByName[name], classifiedReference{
				Ref:     ref,
				IsRead:  isRead,
				IsWrite: isWrite,
			})
			if isWrite && !isRead && typescriptutil.IsForInOfSingleReturnIdentifier(ref.Identifier) {
				if collected.usedInlineGlobals == nil {
					collected.usedInlineGlobals = make(map[string]bool)
				}
				collected.usedInlineGlobals[name] = true
			}
		}
	}

	collected.CollectedVariables = typescriptutil.CollectBaseUnusedVariables(manager, onUnresolved)

	for _, refs := range collected.unresolvedByName {
		typescriptutil.SortClassifiedReferences(refs)
	}

	markRuleImplicitUses(ctx, manager, collected, hasNonGlobalScope)
	return collected
}

// markRuleImplicitUses layers no-unused-vars-specific implicit uses onto the
// shared base collector: script-mode `/* exported */` directives, ambient
// declaration auto-exports, and JSX pragma references.
func markRuleImplicitUses(
	ctx rule.RuleContext,
	manager *scope.Manager,
	collected *collectedVariables,
	hasNonGlobalScope bool,
) {
	if !hasNonGlobalScope {
		for i := range collected.AllVars {
			lv := &collected.AllVars[i]
			// Script-mode `/* exported name */` marks matching global bindings used.
			if lv.Scope == manager.Global && ctx.Exported.Has(lv.Name) {
				lv.EslintUsed = true
			}
		}
	}

	// Mark remaining implicit uses without an unconditional full-AST walk:
	//  - ambient declaration auto-exports (.d.ts top-level & declare namespaces)
	//  - implicit JSX factory / fragment factory usage (only when JSX and a
	//    matching candidate binding both exist)
	markAmbientDeclarations(ctx.SourceFile, manager, collected)
	markJSXFactoryUses(ctx, manager, collected, hasNonGlobalScope)
}

// markClassicJSXFactoryInScope resolves classic JSX factory `name` at `node`,
// marking the nearest ambient (`declare`) declaration as well as the
// runtime-emitted lexical binding (or an unshadowed `/* global */` declaration)
// as used. It returns the number of newly-marked bindings so the caller's
// remaining counter stays exact.
func markClassicJSXFactoryInScope(
	ctx rule.RuleContext,
	manager *scope.Manager,
	node *ast.Node,
	name string,
	collected *collectedVariables,
	jsx scopeanalysis.JSXRuntime,
	hasNonGlobalScope bool,
) int {
	marked := 0
	resolved := scopeanalysis.WalkJSXFactoryBindings(manager, node, name, jsx.PreserveConstEnums, func(decls []*scope.Variable, _ bool) {
		if len(decls) == 0 {
			return
		}
		lv := collected.LookupByFirstDecl(decls[0])
		if lv == nil || lv.EslintUsed {
			return
		}
		// A lint-only factory name cannot turn a type-only import into
		// a value read. Its module may still supply global JSX declarations.
		if typescriptutil.IsImportedAsType(lv) && jsx.Configured && ctx.TypeChecker != nil &&
			!scopeanalysis.CompilerReadsJSXImport(ctx, node, decls[0]) {
			lv.KeepJSXImport = true
			return
		}
		wasUsed := typescriptutil.IsVariableUsed(lv)
		lv.EslintUsed = true
		if !wasUsed {
			marked++
		}
	})
	if !resolved && hasTrackableUnusedInlineGlobal(manager, collected, name, hasNonGlobalScope) {
		if collected.usedInlineGlobals == nil {
			collected.usedInlineGlobals = make(map[string]bool)
		}
		collected.usedInlineGlobals[name] = true
		marked++
	}
	return marked
}

// hasTrackableUnusedInlineGlobal reports whether `name` has an unmarked inline
// `/* global */` declaration that is not shadowed by a script-mode global
// declaration in the file (matching the reporting filter in analyzeSourceFile).
func hasTrackableUnusedInlineGlobal(
	manager *scope.Manager,
	collected *collectedVariables,
	name string,
	hasNonGlobalScope bool,
) bool {
	if collected.unresolvedByName == nil || name == "" {
		return false
	}
	if !hasNonGlobalScope && manager.Global.ByName[name] != nil {
		return false
	}
	_, tracked := collected.unresolvedByName[name]
	return tracked && !collected.usedInlineGlobals[name]
}

// markAmbientDeclarations mirrors typescript-eslint's four ambient declaration
// selectors:
//  1. Top-level declarations in a `.d.ts` file
//  2. Direct children of `declare namespace` / `declare module` / `declare global`
//  3. Direct children of namespaces nested inside an ambient namespace
//  4. Direct children of any namespace inside a `.d.ts` file
//
// Each container's auto-export behavior is disabled when the container contains
// an overriding export statement (`export {}`, `export { ... }`, `export *`,
// `export =`, or `export default <Identifier>`).
func markAmbientDeclarations(sourceFile *ast.SourceFile, manager *scope.Manager, collected *collectedVariables) {
	if sourceFile == nil || sourceFile.Statements == nil {
		return
	}
	isDeclFile := sourceFile.IsDeclarationFile
	if isDeclFile && !hasOverridingExportStatement(sourceFile.Statements.Nodes) {
		markAmbientContainerStatements(sourceFile.Statements.Nodes, manager.Global, collected)
	}
	visitAmbientModulesInStatements(sourceFile.Statements.Nodes, isDeclFile, false, manager, collected)
}

func visitAmbientModulesInStatements(
	statements []*ast.Node,
	isDeclFile bool,
	insideAmbientNamespace bool,
	manager *scope.Manager,
	collected *collectedVariables,
) {
	for _, stmt := range statements {
		if stmt == nil || stmt.Kind != ast.KindModuleDeclaration || utils.IsJSDocCommentSyntax(stmt) {
			continue
		}
		visitAmbientModule(stmt, isDeclFile, insideAmbientNamespace, manager, collected)
	}
}

func visitAmbientModule(
	moduleDecl *ast.Node,
	isDeclFile bool,
	insideAmbientNamespace bool,
	manager *scope.Manager,
	collected *collectedVariables,
) {
	isAmbient := insideAmbientNamespace ||
		ast.IsGlobalScopeAugmentation(moduleDecl) ||
		ast.GetCombinedModifierFlags(moduleDecl)&ast.ModifierFlagsAmbient != 0

	// Unwrap dotted namespace chains (`namespace A.B { ... }`) to the inner block.
	body := moduleDecl.Body()
	for body != nil && body.Kind == ast.KindModuleDeclaration {
		if ast.GetCombinedModifierFlags(body)&ast.ModifierFlagsAmbient != 0 {
			isAmbient = true
		}
		body = body.Body()
	}
	if body == nil || body.Kind != ast.KindModuleBlock {
		return
	}
	block := body.AsModuleBlock()
	if block == nil || block.Statements == nil {
		return
	}

	if (isAmbient || isDeclFile) && !hasOverridingExportStatement(block.Statements.Nodes) {
		moduleScope := manager.Acquire(moduleDecl)
		markAmbientContainerStatements(block.Statements.Nodes, moduleScope, collected)
	}
	visitAmbientModulesInStatements(block.Statements.Nodes, isDeclFile, isAmbient, manager, collected)
}

func markAmbientContainerStatements(statements []*ast.Node, containerScope *scope.Scope, collected *collectedVariables) {
	markInContainer := func(name string) {
		if lv := collected.Lookup(containerScope, name); lv != nil {
			lv.EslintUsed = true
		}
	}
	for _, stmt := range statements {
		if stmt == nil || utils.IsJSDocCommentSyntax(stmt) {
			continue
		}
		switch stmt.Kind {
		case ast.KindInterfaceDeclaration,
			ast.KindTypeAliasDeclaration,
			ast.KindClassDeclaration,
			ast.KindEnumDeclaration:
			if name := stmt.Name(); name != nil && ast.IsIdentifier(name) {
				markInContainer(name.Text())
			}
		case ast.KindFunctionDeclaration:
			if stmt.Body() == nil {
				if name := stmt.Name(); name != nil && ast.IsIdentifier(name) {
					markInContainer(name.Text())
				}
			}
		case ast.KindModuleDeclaration:
			if !ast.IsGlobalScopeAugmentation(stmt) && !utils.IsQualifiedNamespaceSegment(stmt) {
				if name := stmt.Name(); name != nil && ast.IsIdentifier(name) {
					markInContainer(name.Text())
				}
			}
		case ast.KindVariableStatement:
			if vs := stmt.AsVariableStatement(); vs != nil && vs.DeclarationList != nil {
				utils.ForEachVariableDeclarationBinding(vs.DeclarationList, func(_ *ast.Node, _ *ast.Node, name string) {
					markInContainer(name)
				})
			}
		}
	}
}

func hasOverridingExportStatement(statements []*ast.Node) bool {
	for _, stmt := range statements {
		if stmt == nil || utils.IsJSDocCommentSyntax(stmt) {
			continue
		}
		switch stmt.Kind {
		case ast.KindExportDeclaration:
			return true
		case ast.KindExportAssignment:
			ea := stmt.AsExportAssignment()
			if ea == nil {
				continue
			}
			if ea.IsExportEquals {
				return true
			}
			if ea.Expression != nil {
				if expr := utils.ESTreeRuntimeExpression(ea.Expression); expr != nil && expr.Kind == ast.KindIdentifier {
					return true
				}
			}
		}
	}
	return false
}

func markJSXFactoryUses(ctx rule.RuleContext, manager *scope.Manager, collected *collectedVariables, hasNonGlobalScope bool) {
	if ctx.SourceFile == nil || ctx.SourceFile.LanguageVariant != core.LanguageVariantJSX {
		return
	}

	jsx := scopeanalysis.JSXRuntimeFor(ctx)
	if !jsx.Automatic {
		markClassicJSXFactoryUses(ctx, manager, collected, jsx, hasNonGlobalScope)
	}
	if typeNS := scopeanalysis.JSXTypeNamespaceFor(ctx); typeNS != "" {
		markJSXTypeNamespaceUses(ctx, collected, typeNS)
	}
}

// markJSXTypeNamespaceUses preserves local bindings that supply TypeScript's
// `JSX` type namespace (for example `React.JSX` under `jsx: "preserve"` when
// `settings.react` selects automatic runtime or a custom pragma), so removing
// them cannot cause `TS7026`.
func markJSXTypeNamespaceUses(ctx rule.RuleContext, collected *collectedVariables, typeNS string) {
	var idToVar map[*ast.Node]*logicalVariable
	remaining := 0
	for i := range collected.AllVars {
		lv := &collected.AllVars[i]
		if lv.Name != typeNS || lv.EslintUsed || typescriptutil.IsVariableUsed(lv) {
			continue
		}
		if idToVar == nil {
			idToVar = make(map[*ast.Node]*logicalVariable)
		}
		remaining++
		for _, def := range lv.Defs {
			if def.ID != nil {
				idToVar[def.ID] = lv
			}
		}
	}
	if remaining == 0 || ctx.SourceFile.SubtreeFacts()&ast.SubtreeContainsJsx == 0 {
		return
	}

	var visit func(*ast.Node) bool
	visit = func(node *ast.Node) bool {
		if remaining == 0 {
			return true
		}
		if utils.IsJSDocCommentSyntax(node) {
			return false
		}
		switch node.Kind {
		case ast.KindJsxOpeningElement, ast.KindJsxSelfClosingElement, ast.KindJsxFragment:
			if sym := scopeanalysis.ResolveJSXTypeNamespaceBinding(ctx.TypeChecker, node, typeNS); sym != nil {
				for _, decl := range sym.Declarations() {
					if name := decl.Name(); name != nil {
						if lv := idToVar[name]; lv != nil && !lv.EslintUsed {
							lv.EslintUsed = true
							remaining--
							break
						}
					}
				}
			}
		}
		if remaining == 0 {
			return true
		}
		if node.SubtreeFacts()&ast.SubtreeContainsJsx != 0 {
			return node.ForEachChild(visit)
		}
		return false
	}
	ctx.SourceFile.AsNode().ForEachChild(visit)
}

// markClassicJSXFactoryUses handles classic, preserved, and syntax-only JSX
// (any mode without an explicit automatic JSX runtime), where TypeScript or a
// downstream bundler (esbuild, Babel, SWC) can emit concrete factory/fragment
// calls at every JSX node in its own lexical scope. Checking every JSX scope
// preserves hoisted imports and prevents import autofix removal from deleting
// a runtime-required factory import.
func markClassicJSXFactoryUses(
	ctx rule.RuleContext,
	manager *scope.Manager,
	collected *collectedVariables,
	jsx scopeanalysis.JSXRuntime,
	hasNonGlobalScope bool,
) {
	factoryName, fragmentName := jsx.Factory, jsx.Fragment
	if fragmentName == factoryName {
		fragmentName = ""
	}
	remainingFactory := 0
	remainingFragment := 0
	for i := range collected.AllVars {
		lv := &collected.AllVars[i]
		matchFactory := factoryName != "" && lv.Name == factoryName
		matchFragment := fragmentName != "" && lv.Name == fragmentName
		if !matchFactory && !matchFragment {
			continue
		}
		if lv.EslintUsed || typescriptutil.IsVariableUsed(lv) {
			continue
		}
		if matchFactory {
			remainingFactory++
		} else {
			remainingFragment++
		}
	}
	if hasTrackableUnusedInlineGlobal(manager, collected, factoryName, hasNonGlobalScope) {
		remainingFactory++
	}
	if hasTrackableUnusedInlineGlobal(manager, collected, fragmentName, hasNonGlobalScope) {
		remainingFragment++
	}
	if remainingFactory == 0 && remainingFragment == 0 {
		return
	}

	var visit func(*ast.Node) bool
	visit = func(node *ast.Node) bool {
		if remainingFactory == 0 && remainingFragment == 0 {
			return true
		}
		if utils.IsJSDocCommentSyntax(node) {
			return false
		}
		switch node.Kind {
		case ast.KindJsxOpeningElement, ast.KindJsxSelfClosingElement:
			if remainingFactory > 0 {
				remainingFactory -= markClassicJSXFactoryInScope(ctx, manager, node, factoryName, collected, jsx, hasNonGlobalScope)
			}
		case ast.KindJsxOpeningFragment:
			if remainingFactory > 0 {
				remainingFactory -= markClassicJSXFactoryInScope(ctx, manager, node, factoryName, collected, jsx, hasNonGlobalScope)
			}
			if remainingFragment > 0 {
				remainingFragment -= markClassicJSXFactoryInScope(ctx, manager, node, fragmentName, collected, jsx, hasNonGlobalScope)
			}
		}
		if remainingFactory == 0 && remainingFragment == 0 {
			return true
		}
		return node.ForEachChild(visit)
	}
	ctx.SourceFile.AsNode().ForEachChild(visit)
}

func (c *collectedVariables) paramBoundaryForScope(s *scope.Scope, owner *ast.Node) scopeParamBoundary {
	if boundary, ok := c.paramBoundaries[s]; ok {
		return boundary
	}
	if c.paramBoundaries == nil {
		c.paramBoundaries = make(map[*scope.Scope]scopeParamBoundary)
	}
	boundary := scopeParamBoundary{
		lastUsed: -1,
		indexBy:  make(map[*logicalVariable]int),
	}
	idx := 0
	for _, v := range s.Vars {
		if v.Kind != scope.DefParameter || v.DefNode == nil || v.DefNode.Parent != owner {
			continue
		}
		lv := c.Lookup(s, v.Name)
		if lv == nil {
			continue
		}
		if _, seen := boundary.indexBy[lv]; seen {
			continue
		}
		boundary.indexBy[lv] = idx
		if hasReferenceOrInitWrite(lv) {
			boundary.lastUsed = idx
		}
		idx++
	}
	c.paramBoundaries[s] = boundary
	return boundary
}

func hasInitializerWrite(def *scope.Variable) bool {
	if def == nil || def.ID == nil {
		return false
	}
	switch def.Kind {
	case scope.DefVariable:
		for current := def.ID.Parent; current != nil; current = current.Parent {
			switch current.Kind {
			case ast.KindBindingElement:
				if elem := current.AsBindingElement(); elem != nil && elem.Initializer != nil {
					return true
				}
			case ast.KindVariableDeclaration:
				if vd := current.AsVariableDeclaration(); vd != nil && vd.Initializer != nil {
					return true
				}
				return typescriptutil.IsForInOfDeclaration(current) != nil
			}
		}
	case scope.DefParameter:
		for current := def.ID.Parent; current != nil; current = current.Parent {
			switch current.Kind {
			case ast.KindBindingElement:
				if elem := current.AsBindingElement(); elem != nil && elem.Initializer != nil {
					return true
				}
			case ast.KindParameter:
				param := current.AsParameterDeclaration()
				return param != nil && param.Initializer != nil
			}
		}
	case scope.DefCatch:
		for current := def.ID.Parent; current != nil; current = current.Parent {
			switch current.Kind {
			case ast.KindBindingElement:
				if elem := current.AsBindingElement(); elem != nil && elem.Initializer != nil {
					return true
				}
			case ast.KindCatchClause:
				return false
			}
		}
	}
	return false
}

func hasAnyWrite(lv *logicalVariable) bool {
	for _, def := range lv.Defs {
		if hasInitializerWrite(def) {
			return true
		}
	}
	for _, ref := range lv.Refs {
		if ref.IsWrite {
			return true
		}
	}
	return false
}

func hasReferenceOrInitWrite(lv *logicalVariable) bool {
	if len(lv.Refs) > 0 || lv.EslintUsed {
		return true
	}
	for _, def := range lv.Defs {
		if hasInitializerWrite(def) {
			return true
		}
	}
	return false
}

func isDirectFunctionParameter(def *scope.Variable) bool {
	if def == nil || def.Kind != scope.DefParameter || def.ID == nil || def.DefNode == nil {
		return false
	}
	if def.ID.Parent != def.DefNode {
		return false
	}
	param := def.DefNode.AsParameterDeclaration()
	return param != nil && param.Initializer == nil && param.DotDotDotToken == nil
}

func isAfterLastUsedArg(lv *logicalVariable, collected *collectedVariables) bool {
	if len(lv.Defs) == 0 || lv.Defs[0].DefNode == nil || lv.Defs[0].DefNode.Parent == nil {
		return true
	}
	boundary := collected.paramBoundaryForScope(lv.Scope, lv.Defs[0].DefNode.Parent)
	idx, ok := boundary.indexBy[lv]
	if !ok {
		return true
	}
	return idx >= boundary.lastUsed
}
