// cspell:ignore jsxfrag
package no_unused_vars

import (
	"cmp"
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/scope"
)

type classifiedReference struct {
	ref     *scope.Reference
	isRead  bool
	isWrite bool
}

// logicalVariable groups all declarations of a single name within one lexical
// scope, mirroring @typescript-eslint/scope-manager's Variable.
type logicalVariable struct {
	scope      *scope.Scope
	name       string
	defs       []*scope.Variable
	refs       []classifiedReference
	refCount   uint32
	eslintUsed bool
}

type scopeParamBoundary struct {
	lastUsed int
	indexBy  map[*logicalVariable]int
}

type collectedVariables struct {
	allVars             []logicalVariable
	varIndexByFirstDecl map[*scope.Variable]int32
	unresolvedByName    map[string][]classifiedReference
	usedInlineGlobals   map[string]bool
	paramBoundaries     map[*scope.Scope]scopeParamBoundary
	// jsxFactoryUnknown reports that the file's JSX may call a factory or
	// fragment named only by an unseen tsconfig, so any unused value import
	// might still be required at runtime.
	jsxFactoryUnknown bool
}

func (c *collectedVariables) lookupByFirstDecl(firstDecl *scope.Variable) *logicalVariable {
	if idx := c.varIndexByFirstDecl[firstDecl]; idx > 0 {
		return &c.allVars[idx-1]
	}
	return nil
}

func (c *collectedVariables) lookup(s *scope.Scope, name string) *logicalVariable {
	if s == nil {
		return nil
	}
	defs := s.ByName[name]
	if len(defs) == 0 {
		return nil
	}
	return c.lookupByFirstDecl(defs[0])
}

func collectFileVariables(
	ctx rule.RuleContext,
	manager *scope.Manager,
	hasNonGlobalScope bool,
	inlineGlobals []rule.InlineGlobal,
	trackInlineGlobals bool,
) *collectedVariables {
	totalVars := 0
	for _, s := range manager.Scopes {
		if s.Kind != scope.KindFunctionExprName {
			totalVars += len(s.Vars)
		}
	}

	collected := &collectedVariables{
		allVars:             make([]logicalVariable, 0, totalVars),
		varIndexByFirstDecl: make(map[*scope.Variable]int32, totalVars),
	}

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

	// Build one logical variable per (scope, name) in deterministic scope
	// pre-order and declaration order, skipping named function expression
	// self-scopes just like typescript-eslint's collectUnusedVariables.
	// Pre-sizing allVars to totalVars >= len(allVars) keeps element addresses
	// stable for downstream lookups.
	for _, s := range manager.Scopes {
		if s.Kind == scope.KindFunctionExprName || len(s.Vars) == 0 {
			continue
		}
		for _, v := range s.Vars {
			defs := s.ByName[v.Name]
			if len(defs) == 0 || defs[0] != v {
				continue
			}
			collected.allVars = append(collected.allVars, logicalVariable{
				scope: s,
				name:  v.Name,
				defs:  defs,
			})
			collected.varIndexByFirstDecl[v] = int32(len(collected.allVars))
		}
	}

	// Resolve and count references per logical variable so all lv.refs slices
	// share one contiguous backing slab without repeated map lookups or growth.
	// Indices are 1-based into collected.allVars (0 = unresolved/skipped).
	var resolvedTarget []int32
	totalResolvedRefs := 0
	if len(manager.References) > 0 && len(collected.allVars) > 0 {
		resolvedTarget = make([]int32, len(manager.References))
		for i, ref := range manager.References {
			if len(ref.Declarations) == 0 {
				continue
			}
			if idx := collected.varIndexByFirstDecl[ref.Declarations[0]]; idx > 0 {
				resolvedTarget[i] = idx
				collected.allVars[idx-1].refCount++
				totalResolvedRefs++
			}
		}
	}
	if totalResolvedRefs > 0 {
		refSlab := make([]classifiedReference, totalResolvedRefs)
		offset := 0
		for i := range collected.allVars {
			n := int(collected.allVars[i].refCount)
			if n > 0 {
				collected.allVars[i].refs = refSlab[offset : offset : offset+n]
				offset += n
			}
		}
	}

	// Group references onto their target logical variable (or unresolved inline
	// global bucket), classify each reference's read/write semantics once, and
	// mark identifier targets of single-return for-in/for-of loops inline.
	for i, ref := range manager.References {
		if resolvedTarget != nil {
			if idx := resolvedTarget[i]; idx > 0 {
				lv := &collected.allVars[idx-1]
				isRead, isWrite := classifyReference(ref.Identifier, manager.PatternTargets)
				lv.refs = append(lv.refs, classifiedReference{
					ref:     ref,
					isRead:  isRead,
					isWrite: isWrite,
				})
				if isWrite && !isRead && isForInOfSingleReturnIdentifier(ref.Identifier) {
					lv.eslintUsed = true
				}
				continue
			}
		}
		if len(ref.Declarations) > 0 || ref.IsImplicitBinding() || collected.unresolvedByName == nil {
			continue
		}
		name := ref.Identifier.Text()
		if _, tracked := collected.unresolvedByName[name]; !tracked {
			continue
		}
		isRead, isWrite := classifyReference(ref.Identifier, manager.PatternTargets)
		collected.unresolvedByName[name] = append(collected.unresolvedByName[name], classifiedReference{
			ref:     ref,
			isRead:  isRead,
			isWrite: isWrite,
		})
		if isWrite && !isRead && isForInOfSingleReturnIdentifier(ref.Identifier) {
			if collected.usedInlineGlobals == nil {
				collected.usedInlineGlobals = make(map[string]bool)
			}
			collected.usedInlineGlobals[name] = true
		}
	}

	// Ensure each variable's references are in source order. The scope builder
	// visits variable declaration types/initializers before destructuring
	// patterns, so references are not strictly ordered by position.
	for i := range collected.allVars {
		sortClassifiedReferences(collected.allVars[i].refs)
	}
	for _, refs := range collected.unresolvedByName {
		sortClassifiedReferences(refs)
	}

	markImplicitUses(ctx, manager, collected, hasNonGlobalScope)
	return collected
}

func sortClassifiedReferences(refs []classifiedReference) {
	if len(refs) < 2 {
		return
	}
	ordered := true
	for i := 1; i < len(refs); i++ {
		if refs[i].ref.Identifier.Pos() < refs[i-1].ref.Identifier.Pos() {
			ordered = false
			break
		}
	}
	if ordered {
		return
	}
	slices.SortStableFunc(refs, func(a, b classifiedReference) int {
		return cmp.Compare(a.ref.Identifier.Pos(), b.ref.Identifier.Pos())
	})
}

func classifyReference(id *ast.Node, patternTargets map[*ast.Node]*ast.Node) (isRead bool, isWrite bool) {
	if patternTargets != nil && patternTargets[id] != nil {
		return false, true
	}
	switch classifyAssignmentReference(id) {
	case assignmentReferenceWriteOnly:
		return false, true
	case assignmentReferenceReadWrite:
		return true, true
	default:
		return true, false
	}
}

// markImplicitUses mirrors typescript-eslint's UnusedVarsVisitor plus the rule's
// ambient declaration selectors, `/* exported */` directives, and JSX pragma
// references.
func markImplicitUses(
	ctx rule.RuleContext,
	manager *scope.Manager,
	collected *collectedVariables,
	hasNonGlobalScope bool,
) {
	type firstLoopBinding struct {
		pos int
		lv  *logicalVariable
	}
	var loopFirst map[*ast.Node]firstLoopBinding

	for i := range collected.allVars {
		lv := &collected.allVars[i]
		// Script-mode `/* exported name */` marks matching global bindings used.
		if !hasNonGlobalScope && lv.scope == manager.Global && ctx.Exported.Has(lv.name) {
			lv.eslintUsed = true
		}

		for _, def := range lv.defs {
			switch def.Kind {
			case scope.DefVariable:
				// Mirror UnusedVarsVisitor.visitForInForOf:
				//   for (var key in obj) return;
				//   for (const [k] of items) { return; }
				// Only the first binding in a single-return for-in/for-of loop
				// declaration is marked used.
				if def.ID != nil {
					if forStmt := forInOfLoopOfDef(def); forStmt != nil &&
						forInBodyIsSingleReturn(forStmt.AsForInOrOfStatement().Statement) {
						if loopFirst == nil {
							loopFirst = make(map[*ast.Node]firstLoopBinding)
						}
						pos := def.ID.Pos()
						if existing, ok := loopFirst[forStmt]; !ok || pos < existing.pos {
							loopFirst[forStmt] = firstLoopBinding{pos: pos, lv: lv}
						}
					}
				}
			case scope.DefClassInnerName:
				// Mirror UnusedVarsVisitor.visitClass: the class's inner self
				// binding is marked used so only the outer ClassDeclaration
				// binding tracks external usage.
				lv.eslintUsed = true
			case scope.DefEnumMember:
				// Mirror UnusedVarsVisitor.TSEnumDeclaration: enum members are
				// never reported as unused.
				lv.eslintUsed = true
			case scope.DefTypeParameter:
				// Mirror UnusedVarsVisitor.TSMappedType: mapped-type key
				// variables are always marked used.
				if def.DefNode != nil && def.DefNode.Parent != nil && def.DefNode.Parent.Kind == ast.KindMappedType {
					lv.eslintUsed = true
				}
			case scope.DefParameter:
				// Mirror UnusedVarsVisitor.TSParameterProperty: constructor
				// parameter properties (public/private/protected/readonly) are
				// always marked used, establishing the after-used boundary for
				// preceding parameters without inspecting `this.prop` accesses.
				if def.DefNode != nil && def.DefNode.Parent != nil &&
					ast.IsParameterPropertyDeclaration(def.DefNode, def.DefNode.Parent) {
					lv.eslintUsed = true
				}
			}
		}
	}
	for _, entry := range loopFirst {
		entry.lv.eslintUsed = true
	}

	// Mirror UnusedVarsVisitor.visitFunctionTypeSignature and visitSetter:
	// traverse all identifiers inside parameters of function/constructor types,
	// call/construct/method signatures, bodyless functions/methods/constructors,
	// and setters, marking the nearest lexical binding of each identifier name.
	var visitedParams map[*ast.Node]struct{}
	for _, s := range manager.Scopes {
		if s.Block == nil {
			continue
		}
		markParams := false
		switch s.Kind {
		case scope.KindFunctionType:
			markParams = true
		case scope.KindFunction:
			markParams = s.Block.Kind == ast.KindSetAccessor || isBodylessFunctionLike(s.Block)
		}
		if !markParams {
			continue
		}
		for _, param := range s.Block.Parameters() {
			if param == nil || utils.IsJSDocCommentSyntax(param) {
				continue
			}
			if _, seen := visitedParams[param]; seen {
				continue
			}
			markIdentifiersInPattern(param, manager, collected, &visitedParams)
		}
	}

	// Mark remaining implicit uses without an unconditional full-AST walk:
	//  - ambient declaration auto-exports (.d.ts top-level & declare namespaces)
	//  - implicit JSX factory / fragment factory usage (only when JSX and a
	//    matching candidate binding both exist)
	markAmbientDeclarations(ctx.SourceFile, manager, collected)
	markJSXFactoryUses(ctx, manager, collected)
}

func isBodylessFunctionLike(node *ast.Node) bool {
	if node == nil {
		return false
	}
	switch node.Kind {
	case ast.KindFunctionDeclaration,
		ast.KindFunctionExpression,
		ast.KindMethodDeclaration,
		ast.KindConstructor:
		return node.Body() == nil
	default:
		return false
	}
}

func markVariableByNameFromScope(start *scope.Scope, name string, collected *collectedVariables) {
	for current := start; current != nil; current = current.Parent {
		defs := current.ByName[name]
		if len(defs) == 0 {
			continue
		}
		if lv := collected.lookupByFirstDecl(defs[0]); lv != nil {
			lv.eslintUsed = true
		}
		// Stop even when current is a skipped scope (e.g. KindFunctionExprName)
		// so a shadowed name never leaks out to an outer variable.
		return
	}
}

// markClassicJSXFactoryInScope resolves the runtime-emitted value binding of
// `name` at `node` for classic JSX emit, skipping non-instantiated (type-only)
// namespaces that TypeScript erases at emit time.
func markClassicJSXFactoryInScope(
	manager *scope.Manager,
	node *ast.Node,
	name string,
	collected *collectedVariables,
	preserveConstEnums bool,
) bool {
	pos := node.Pos()
	for current := manager.EvaluationScope(node); current != nil; current = current.Parent {
		decls := current.ByName[name]
		if hasEmittedValueBindingAt(current, pos, decls, preserveConstEnums) {
			lv := collected.lookupByFirstDecl(decls[0])
			if lv == nil || lv.eslintUsed {
				return false
			}
			wasUsed := isVariableUsed(lv)
			lv.eslintUsed = true
			return !wasUsed
		}
		if name == "arguments" && current.Kind == scope.KindFunction && current.Block != nil &&
			current.Block.Kind != ast.KindArrowFunction && current.Block.Body() != nil {
			return false
		}
	}
	return false
}

func functionHeaderBodyPos(s *scope.Scope, pos int) int {
	if s.Kind == scope.KindFunction && s.Block != nil {
		if body := s.Block.Body(); body != nil && pos < body.Pos() {
			return body.Pos()
		}
	}
	return -1
}

func hasEmittedValueBindingAt(s *scope.Scope, pos int, decls []*scope.Variable, preserveConstEnums bool) bool {
	if len(decls) == 0 {
		return false
	}
	bodyPos := functionHeaderBodyPos(s, pos)
	for _, decl := range decls {
		if bodyPos >= 0 && (decl.ID == nil || decl.ID.Pos() >= bodyPos) {
			continue
		}
		if !decl.Kind.DeclaresValue() {
			continue
		}
		if decl.Kind == scope.DefNamespaceName &&
			decl.DefNode != nil && decl.DefNode.Kind == ast.KindModuleDeclaration &&
			!ast.IsInstantiatedModule(decl.DefNode, preserveConstEnums) {
			continue
		}
		return true
	}
	return false
}

// markJSXPragmaInScope mirrors @typescript-eslint/scope-manager's
// Referencer.referenceInSomeUpperScope: find the innermost enclosing scope
// that already has a declaration of `name` at or before `node.Pos()`, then
// resolve a value reference starting from that scope. Because Referencer visits
// statements top-to-bottom (and visits function parameters before function type
// parameters), bindings declared after `node` or function type parameters
// during parameter defaults are not yet visible, and an enclosing type-only
// binding declared before `node` still consumes the per-file lookup (while
// delegating value resolution upward if that scope holds no visible value).
func markJSXPragmaInScope(manager *scope.Manager, node *ast.Node, name string, collected *collectedVariables) bool {
	pos := node.Pos()
	for current := manager.EvaluationScope(node); current != nil; current = current.Parent {
		decls := current.ByName[name]
		bodyPos := functionHeaderBodyPos(current, pos)
		if !hasPragmaBindingAtOrBefore(decls, pos, bodyPos >= 0) {
			continue
		}
		hasValueInCurrent := false
		hasValueAtOrBefore := false
		for _, decl := range decls {
			if bodyPos >= 0 && (decl.ID == nil || decl.ID.Pos() >= bodyPos) {
				continue
			}
			if decl.Kind.DeclaresValue() {
				hasValueInCurrent = true
				if decl.ID != nil && decl.ID.Pos() <= pos {
					hasValueAtOrBefore = true
					break
				}
			}
		}
		var resolved []*scope.Variable
		if hasValueAtOrBefore {
			resolved = decls
		} else if !hasValueInCurrent {
			resolved = manager.ResolveValueFromScope(current.Parent, pos, name)
		}
		if len(resolved) > 0 {
			if lv := collected.lookupByFirstDecl(resolved[0]); lv != nil {
				lv.eslintUsed = true
			}
		}
		return true
	}
	return false
}

func hasPragmaBindingAtOrBefore(decls []*scope.Variable, pos int, inFunctionHeader bool) bool {
	for _, decl := range decls {
		if inFunctionHeader && decl.Kind == scope.DefTypeParameter {
			continue
		}
		if decl.ID != nil && decl.ID.Pos() <= pos {
			return true
		}
	}
	return false
}

// markIdentifiersInPattern mirrors UnusedVarsVisitor's PatternVisitor traversal
// over function type signature and setter parameters: every identifier in the
// parameter subtree marks the nearest lexical binding with that name as used.
// Nested Parameter nodes are recorded in visitedParams so nested function types
// are walked once instead of O(depth^2).
func markIdentifiersInPattern(
	param *ast.Node,
	manager *scope.Manager,
	collected *collectedVariables,
	visitedParams *map[*ast.Node]struct{},
) {
	isJS := ast.IsInJSFile(param)
	var visit func(*ast.Node) bool
	visit = func(node *ast.Node) bool {
		if isJS {
			for node.Kind == ast.KindParenthesizedExpression ||
				node.Kind == ast.KindAsExpression ||
				node.Kind == ast.KindSatisfiesExpression {
				unwrapped := utils.JSDocTypeCastExpression(node)
				if unwrapped == nil {
					break
				}
				node = unwrapped
			}
		}
		if utils.IsJSDocCommentSyntax(node) {
			return false
		}
		if node != param && node.Kind == ast.KindParameter {
			if *visitedParams == nil {
				*visitedParams = make(map[*ast.Node]struct{})
			}
			(*visitedParams)[node] = struct{}{}
		}
		if ast.IsIdentifier(node) {
			markVariableByNameFromScope(manager.Acquire(node), node.Text(), collected)
		}
		node.ForEachChild(visit)
		return false
	}
	visit(param)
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
		if lv := collected.lookup(containerScope, name); lv != nil {
			lv.eslintUsed = true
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

// isForInOfSingleReturnIdentifier reports whether `id` is the bare identifier
// target of a single-return for-in/for-of loop (`for (key in obj) return;`).
func isForInOfSingleReturnIdentifier(id *ast.Node) bool {
	parent := utils.ESTreeParent(id)
	if parent == nil || !ast.IsForInOrOfStatement(parent) {
		return false
	}
	stmt := parent.AsForInOrOfStatement()
	return stmt != nil && stmt.Initializer != nil &&
		utils.ESTreeRuntimeExpression(stmt.Initializer) == id &&
		forInBodyIsSingleReturn(stmt.Statement)
}

func forInOfLoopOfDef(def *scope.Variable) *ast.Node {
	if def == nil || def.DefNode == nil {
		return nil
	}
	root := ast.GetRootDeclaration(def.DefNode)
	if root == nil || root.Kind != ast.KindVariableDeclaration {
		return nil
	}
	return isForInOfDeclaration(root)
}

func markJSXFactoryUses(ctx rule.RuleContext, manager *scope.Manager, collected *collectedVariables) {
	if ctx.SourceFile == nil || ctx.SourceFile.LanguageVariant != core.LanguageVariantJSX {
		return
	}

	jsx := jsxRuntimeConfig(ctx)
	if !jsx.automaticRuntime {
		collected.jsxFactoryUnknown = jsx.requiresUnknownName(ctx.SourceFile)
		markClassicJSXFactoryUses(ctx.SourceFile, manager, collected, jsx.factory, jsx.fragment, jsx.preserveConstEnums)
		return
	}
	markPragmaJSXFactoryUses(ctx.SourceFile, manager, collected, jsx.factory, jsx.fragment)
}

// markClassicJSXFactoryUses handles classic, preserved, and syntax-only JSX
// (any mode without an explicit automatic JSX runtime), where TypeScript or a
// downstream bundler (esbuild, Babel, SWC) can emit concrete factory/fragment
// calls at every JSX node in its own lexical scope. Checking every JSX scope
// preserves hoisted imports and prevents import autofix removal from deleting
// a runtime-required factory import.
func markClassicJSXFactoryUses(
	sourceFile *ast.SourceFile,
	manager *scope.Manager,
	collected *collectedVariables,
	factoryName string,
	fragmentName string,
	preserveConstEnums bool,
) {
	if fragmentName == factoryName {
		fragmentName = ""
	}
	remainingFactory := 0
	remainingFragment := 0
	for i := range collected.allVars {
		lv := &collected.allVars[i]
		matchFactory := factoryName != "" && lv.name == factoryName
		matchFragment := fragmentName != "" && lv.name == fragmentName
		if !matchFactory && !matchFragment {
			continue
		}
		if lv.eslintUsed || isVariableUsed(lv) {
			continue
		}
		if matchFactory {
			remainingFactory++
		} else {
			remainingFragment++
		}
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
			if remainingFactory > 0 && markClassicJSXFactoryInScope(manager, node, factoryName, collected, preserveConstEnums) {
				remainingFactory--
			}
		case ast.KindJsxOpeningFragment:
			if remainingFactory > 0 && markClassicJSXFactoryInScope(manager, node, factoryName, collected, preserveConstEnums) {
				remainingFactory--
			}
			if remainingFragment > 0 && markClassicJSXFactoryInScope(manager, node, fragmentName, collected, preserveConstEnums) {
				remainingFragment--
			}
		}
		if remainingFactory == 0 && remainingFragment == 0 {
			return true
		}
		return node.ForEachChild(visit)
	}
	sourceFile.AsNode().ForEachChild(visit)
}

// markPragmaJSXFactoryUses mirrors @typescript-eslint/scope-manager's
// Referencer for explicit automatic JSX runtimes (`react-jsx`, `react-jsxdev`,
// `@jsxRuntime automatic`, `@jsxImportSource`): track factory and fragment
// lookups independently, account for declaration order, and stop crediting
// each one after the first JSX node resolves a prior binding in an enclosing
// scope.
func markPragmaJSXFactoryUses(
	sourceFile *ast.SourceFile,
	manager *scope.Manager,
	collected *collectedVariables,
	factoryName string,
	fragmentName string,
) {
	needFactory := false
	needFragment := false
	for i := range collected.allVars {
		lv := &collected.allVars[i]
		matchFactory := !needFactory && factoryName != "" && lv.name == factoryName
		matchFragment := !needFragment && fragmentName != "" && lv.name == fragmentName
		if !matchFactory && !matchFragment {
			continue
		}
		if lv.eslintUsed || isVariableUsed(lv) {
			continue
		}
		if matchFactory {
			needFactory = true
		}
		if matchFragment {
			needFragment = true
		}
		if (factoryName == "" || needFactory) && (fragmentName == "" || needFragment) {
			break
		}
	}
	if !needFactory && !needFragment {
		return
	}

	var visit func(*ast.Node) bool
	visit = func(node *ast.Node) bool {
		if !needFactory && !needFragment {
			return true
		}
		if utils.IsJSDocCommentSyntax(node) {
			return false
		}
		switch node.Kind {
		case ast.KindJsxOpeningElement, ast.KindJsxSelfClosingElement:
			if needFactory && markJSXPragmaInScope(manager, node, factoryName, collected) {
				needFactory = false
			}
		case ast.KindJsxOpeningFragment:
			if needFactory && markJSXPragmaInScope(manager, node, factoryName, collected) {
				needFactory = false
			}
			if needFragment && markJSXPragmaInScope(manager, node, fragmentName, collected) {
				needFragment = false
			}
		}
		if !needFactory && !needFragment {
			return true
		}
		return node.ForEachChild(visit)
	}
	sourceFile.AsNode().ForEachChild(visit)
}

// jsxConfig holds the root identifiers of a file's JSX factory and fragment
// factory, resolved as TypeScript's checker and JSX emit do.
type jsxConfig struct {
	factory            string
	fragment           string
	automaticRuntime   bool
	preserveConstEnums bool
	// factoryKnown / fragmentKnown report whether the name comes from a
	// parsed `@jsx` / `@jsxFrag` pragma or a loaded tsconfig. Without either,
	// the name is a default that the project's unseen tsconfig may override.
	factoryKnown  bool
	fragmentKnown bool
}

func jsxRuntimeConfig(ctx rule.RuleContext) jsxConfig {
	opts := &core.CompilerOptions{}
	if ctx.Program() != nil && ctx.Program().Options() != nil {
		opts = ctx.Program().Options()
	}
	file := ctx.SourceFile
	configured := opts.ConfigFilePath != ""
	config := jsxConfig{
		// Reuse tsgo's exact runtime resolver: returns non-empty only for
		// explicit automatic runtimes (`react-jsx`, `react-jsxdev`,
		// `jsxImportSource`, `@jsxImportSource`, `@jsxRuntime automatic`), and
		// `""` when overridden by `@jsxRuntime classic` or under `react` /
		// `preserve` / `react-native` / syntax-only runs.
		automaticRuntime:   ast.GetJSXImplicitImportBase(opts, file) != "",
		preserveConstEnums: opts.ShouldPreserveConstEnums(),
		factoryKnown:       configured,
		fragmentKnown:      configured,
	}

	rootName := func(raw string) string {
		if raw == "" {
			return ""
		}
		if entity := parser.ParseIsolatedEntityName(raw); entity != nil {
			return ast.GetFirstIdentifier(entity).Text()
		}
		return ""
	}

	namespace := rootName(opts.ReactNamespace)
	if namespace == "" {
		namespace = "React"
	}

	if !config.automaticRuntime {
		// In classic/preserved/syntax-only modes, per-file `@jsx` and `@jsxFrag`
		// directives override compiler options (checker getJsxNamespace and
		// getJsxFragmentFactoryEntity). An unparseable `@jsx` falls back to
		// `jsxFactory`; any `@jsxFrag` suppresses `jsxFragmentFactory`.
		config.factory = rootName(ast.GetPragmaArgument(ast.GetPragmaFromSourceFile(file, "jsx"), "factory"))
		if fragPragma := ast.GetPragmaFromSourceFile(file, "jsxfrag"); fragPragma != nil {
			config.fragment = rootName(ast.GetPragmaArgument(fragPragma, "factory"))
		} else {
			config.fragment = rootName(opts.JsxFragmentFactory)
		}
		config.factoryKnown = config.factoryKnown || config.factory != ""
		config.fragmentKnown = config.fragmentKnown || config.fragment != ""
	} else {
		config.fragment = rootName(opts.JsxFragmentFactory)
	}
	if config.factory == "" {
		config.factory = rootName(opts.JsxFactory)
	}
	if config.factory == "" {
		config.factory = namespace
	}
	if config.fragment == "" && !config.automaticRuntime && config.factory != namespace {
		// Under classic emit without a fragment factory, TypeScript emits
		// `factory(<namespace>.Fragment, null)`.
		config.fragment = namespace
	}
	return config
}

// requiresUnknownName reports whether classic JSX in file calls a factory or
// fragment factory whose name only an unseen tsconfig determines (linting
// with `parserOptions.project: false` or an unmatched file). The rule still
// assumes the default names, as typescript-eslint's `jsxPragma` does, but must
// not autofix away an import that the real factory could be.
func (c jsxConfig) requiresUnknownName(file *ast.SourceFile) bool {
	if c.factoryKnown && c.fragmentKnown {
		return false
	}
	if file.AsNode().SubtreeFacts()&ast.SubtreeContainsJsx == 0 {
		return false
	}
	// Every classic JSX element and fragment calls the factory; only
	// fragments also need the fragment factory.
	return !c.factoryKnown || containsJSXFragment(file.AsNode())
}

func containsJSXFragment(root *ast.Node) bool {
	var visit func(*ast.Node) bool
	visit = func(node *ast.Node) bool {
		if node.Kind == ast.KindJsxFragment {
			return true
		}
		return node.SubtreeFacts()&ast.SubtreeContainsJsx != 0 && node.ForEachChild(visit)
	}
	return root.ForEachChild(visit)
}

func forInBodyIsSingleReturn(body *ast.Node) bool {
	if body == nil {
		return false
	}
	if body.Kind == ast.KindReturnStatement {
		return true
	}
	if body.Kind == ast.KindBlock {
		block := body.AsBlock()
		return block != nil && block.Statements != nil &&
			len(block.Statements.Nodes) == 1 &&
			block.Statements.Nodes[0].Kind == ast.KindReturnStatement
	}
	return false
}

// isVariableUsed mirrors typescript-eslint's collectUnusedVariables.ts:
// a variable is considered used if it is marked via eslintUsed, directly
// exported (or merged with an exported declaration), or has a meaningful
// non-self-modifying, non-self-referencing, non-type-only read reference.
func isVariableUsed(lv *logicalVariable) bool {
	if lv.eslintUsed || isDirectlyExportedVariable(lv) {
		return true
	}
	return hasMeaningfulReadReference(lv)
}

func isDirectlyExportedVariable(lv *logicalVariable) bool {
	for _, def := range lv.defs {
		if def.Kind == scope.DefParameter || def.DefNode == nil {
			continue
		}
		if isDirectlyExportedNode(def.DefNode) {
			return true
		}
	}
	return false
}

func isDirectlyExportedNode(definition *ast.Node) bool {
	if definition == nil {
		return false
	}
	switch definition.Kind {
	case ast.KindFunctionDeclaration,
		ast.KindClassDeclaration,
		ast.KindInterfaceDeclaration,
		ast.KindTypeAliasDeclaration,
		ast.KindEnumDeclaration,
		ast.KindModuleDeclaration,
		ast.KindImportEqualsDeclaration,
		ast.KindVariableDeclaration,
		ast.KindBindingElement:
		return ast.GetCombinedModifierFlags(definition)&ast.ModifierFlagsExport != 0
	}
	return false
}

func isImportedAsType(lv *logicalVariable) bool {
	if len(lv.defs) == 0 {
		return false
	}
	for _, def := range lv.defs {
		if def.Kind != scope.DefImport || !def.IsTypeOnlyImport {
			return false
		}
	}
	return true
}

func hasMeaningfulReadReference(lv *logicalVariable) bool {
	if len(lv.refs) == 0 {
		return false
	}

	var selfScopeSingle *ast.Node
	var selfScopeSet map[*ast.Node]struct{}
	addSelfScope := func(node *ast.Node) {
		if selfScopeSingle == nil {
			selfScopeSingle = node
			return
		}
		if selfScopeSingle == node {
			return
		}
		if selfScopeSet == nil {
			selfScopeSet = map[*ast.Node]struct{}{selfScopeSingle: {}}
		}
		selfScopeSet[node] = struct{}{}
	}

	var typeDeclSingle *ast.Node
	var typeDeclNodes []*ast.Node

	for _, def := range lv.defs {
		if def.DefNode == nil {
			continue
		}
		switch def.Kind {
		case scope.DefFunctionName, scope.DefNamespaceName, scope.DefEnumName:
			addSelfScope(def.DefNode)
		case scope.DefVariable:
			if varDecl := variableDeclarationOfDef(def); varDecl != nil {
				if init := varDecl.AsVariableDeclaration().Initializer; init != nil {
					unwrapped := utils.ESTreeRuntimeExpression(init)
					if unwrapped != nil && ast.IsFunctionExpressionOrArrowFunction(unwrapped) {
						addSelfScope(unwrapped)
					}
				}
			}
		case scope.DefType:
			if typeDeclSingle == nil {
				typeDeclSingle = def.DefNode
			} else {
				if typeDeclNodes == nil {
					typeDeclNodes = []*ast.Node{typeDeclSingle}
				}
				typeDeclNodes = append(typeDeclNodes, def.DefNode)
			}
		}
	}

	importedAsType := isImportedAsType(lv)
	var varScope *scope.Scope
	var rhsNode *ast.Node

	for _, ref := range lv.refs {
		forItself := isReadForItself(ref, rhsNode)
		if ref.isWrite && varScope == nil {
			varScope = lv.scope.VariableScope()
		}
		rhsNode = getRhsNode(ref, varScope, rhsNode)

		if !ref.isRead || forItself {
			continue
		}
		if !importedAsType && isTypeOnlyReference(ref.ref.Identifier) {
			continue
		}
		if selfScopeSingle != nil && isSelfScopeReference(ref.ref, lv.scope, selfScopeSingle, selfScopeSet) {
			continue
		}
		if typeDeclSingle != nil {
			if typeDeclNodes == nil {
				if isInsideRange(ref.ref.Identifier, typeDeclSingle) {
					continue
				}
			} else if isInsideAnyNode(ref.ref.Identifier, typeDeclNodes) {
				continue
			}
		}
		return true
	}
	return false
}

func variableDeclarationOfDef(def *scope.Variable) *ast.Node {
	if def == nil || def.DefNode == nil {
		return nil
	}
	if def.DefNode.Kind == ast.KindVariableDeclaration {
		return def.DefNode
	}
	return nil
}

func isSelfScopeReference(ref *scope.Reference, declScope *scope.Scope, single *ast.Node, set map[*ast.Node]struct{}) bool {
	for current := ref.From; current != nil && current != declScope; current = current.Parent {
		if set == nil {
			if current.Block == single {
				return true
			}
		} else if _, ok := set[current.Block]; ok {
			return true
		}
	}
	return false
}

func isInsideAnyNode(node *ast.Node, containers []*ast.Node) bool {
	for _, container := range containers {
		if isInsideRange(node, container) {
			return true
		}
	}
	return false
}

func isInsideRange(inner, outer *ast.Node) bool {
	return inner != nil && outer != nil && inner.Pos() >= outer.Pos() && inner.End() <= outer.End()
}

func getRhsNode(ref classifiedReference, varScope *scope.Scope, prevRhsNode *ast.Node) *ast.Node {
	id := ref.ref.Identifier
	if prevRhsNode != nil && isInsideRange(id, prevRhsNode) {
		return prevRhsNode
	}
	if !ref.isWrite {
		return nil
	}
	assignParent := utils.ESTreeParent(id)
	if assignParent == nil || assignParent.Kind != ast.KindBinaryExpression {
		return nil
	}
	bin := assignParent.AsBinaryExpression()
	if bin == nil || !ast.IsAssignmentOperator(bin.OperatorToken.Kind) || utils.ESTreeRuntimeExpression(bin.Left) != id {
		return nil
	}
	if !isUnusedExpression(assignParent) {
		return nil
	}
	refScope := ref.ref.From.VariableScope()
	if refScope != varScope || isInsideLoop(id) {
		return nil
	}
	return bin.Right
}

func isReadForItself(ref classifiedReference, rhsNode *ast.Node) bool {
	if !ref.isRead || (!ref.isWrite && rhsNode == nil) {
		return false
	}
	id := ref.ref.Identifier
	if ref.isWrite {
		parent := utils.ESTreeParent(id)
		if parent != nil {
			switch parent.Kind {
			case ast.KindBinaryExpression:
				bin := parent.AsBinaryExpression()
				if bin != nil &&
					ast.IsCompoundAssignment(bin.OperatorToken.Kind) &&
					!ast.IsLogicalOrCoalescingAssignmentOperator(bin.OperatorToken.Kind) &&
					utils.ESTreeRuntimeExpression(bin.Left) == id &&
					isUnusedExpression(parent) {
					return true
				}
			case ast.KindPrefixUnaryExpression:
				op := parent.AsPrefixUnaryExpression().Operator
				if (op == ast.KindPlusPlusToken || op == ast.KindMinusMinusToken) && isUnusedExpression(parent) {
					return true
				}
			case ast.KindPostfixUnaryExpression:
				op := parent.AsPostfixUnaryExpression().Operator
				if (op == ast.KindPlusPlusToken || op == ast.KindMinusMinusToken) && isUnusedExpression(parent) {
					return true
				}
			}
		}
	}
	return rhsNode != nil && isInsideRange(id, rhsNode) && !isInsideOfStorableFunction(id, rhsNode)
}

func isInsideOfStorableFunction(id, rhsNode *ast.Node) bool {
	var funcNode *ast.Node
	for current := id; current != nil && current != rhsNode; current = current.Parent {
		if ast.IsFunctionLike(current) {
			funcNode = current
			break
		}
	}
	if funcNode == nil || !isInsideRange(funcNode, rhsNode) {
		return false
	}
	return isStorableFunction(funcNode, rhsNode)
}

func isStorableFunction(funcNode, rhsNode *ast.Node) bool {
	node := funcNode
	parent := funcNode.Parent
	for parent != nil && isInsideRange(parent, rhsNode) {
		switch parent.Kind {
		case ast.KindParenthesizedExpression:
			// Transparent in ESTree; keep climbing.
		case ast.KindBinaryExpression:
			bin := parent.AsBinaryExpression()
			if bin != nil {
				if bin.OperatorToken.Kind == ast.KindCommaToken {
					if bin.Right != node {
						return false
					}
					break
				}
				if ast.IsAssignmentOperator(bin.OperatorToken.Kind) {
					return true
				}
			}
		case ast.KindCallExpression:
			return parent.AsCallExpression().Expression != node
		case ast.KindNewExpression:
			return parent.AsNewExpression().Expression != node
		case ast.KindTaggedTemplateExpression, ast.KindYieldExpression:
			return true
		default:
			if isStatementOrTopLevelDeclaration(parent) {
				return true
			}
		}
		node = parent
		parent = parent.Parent
	}
	return false
}

// isStatementOrTopLevelDeclaration matches ESTree's
// `parent.type.endsWith('Statement') || parent.type.endsWith('Declaration')`.
// tsgo's ast.IsStatement covers all declaration statements but excludes
// function/try/catch KindBlock bodies (which are BlockStatements in ESTree) as
// well as VariableDeclaration / VariableDeclarationList; tsgo's
// ast.IsDeclaration would also match object/class expressions and property
// assignments, which are NOT declarations in ESTree.
func isStatementOrTopLevelDeclaration(node *ast.Node) bool {
	return ast.IsStatement(node) ||
		node.Kind == ast.KindBlock ||
		node.Kind == ast.KindVariableDeclaration ||
		node.Kind == ast.KindVariableDeclarationList
}

func hasInlineGlobalReadUse(refs []classifiedReference, globalVarScope *scope.Scope) bool {
	var rhsNode *ast.Node
	for _, ref := range refs {
		forItself := isReadForItself(ref, rhsNode)
		rhsNode = getRhsNode(ref, globalVarScope, rhsNode)
		if ref.isRead && !forItself {
			return true
		}
	}
	return false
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
		lv := c.lookup(s, v.Name)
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
				return isForInOfDeclaration(current) != nil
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
	for _, def := range lv.defs {
		if hasInitializerWrite(def) {
			return true
		}
	}
	for _, ref := range lv.refs {
		if ref.isWrite {
			return true
		}
	}
	return false
}

func hasReferenceOrInitWrite(lv *logicalVariable) bool {
	if len(lv.refs) > 0 || lv.eslintUsed {
		return true
	}
	for _, def := range lv.defs {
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
	if len(lv.defs) == 0 || lv.defs[0].DefNode == nil || lv.defs[0].DefNode.Parent == nil {
		return true
	}
	boundary := collected.paramBoundaryForScope(lv.scope, lv.defs[0].DefNode.Parent)
	idx, ok := boundary.indexBy[lv]
	if !ok {
		return true
	}
	return idx >= boundary.lastUsed
}
