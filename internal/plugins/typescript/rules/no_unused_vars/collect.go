package no_unused_vars

import (
	"cmp"
	"slices"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/typescriptutil"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/scope"
)

type varKey struct {
	scope *scope.Scope
	name  string
}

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
	eslintUsed bool
}

type scopeParamBoundary struct {
	lastUsed int
	indexBy  map[*logicalVariable]int
}

type collectedVariables struct {
	allVars           []*logicalVariable
	varByKey          map[varKey]*logicalVariable
	unresolvedByName  map[string][]classifiedReference
	usedInlineGlobals map[string]bool
	paramBoundaries   map[*scope.Scope]scopeParamBoundary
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
		allVars:  make([]*logicalVariable, 0, totalVars),
		varByKey: make(map[varKey]*logicalVariable, totalVars),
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
	for _, s := range manager.Scopes {
		if s.Kind == scope.KindFunctionExprName {
			continue
		}
		for _, v := range s.Vars {
			key := varKey{scope: s, name: v.Name}
			if _, exists := collected.varByKey[key]; exists {
				continue
			}
			lv := &logicalVariable{
				scope: s,
				name:  v.Name,
				defs:  s.ByName[v.Name],
			}
			collected.varByKey[key] = lv
			collected.allVars = append(collected.allVars, lv)
		}
	}

	// Group references onto their target logical variable (or unresolved inline
	// global bucket) and classify each reference's read/write semantics once.
	for _, ref := range manager.References {
		isRead, isWrite := classifyReference(ref.Identifier, manager.PatternTargets)
		classified := classifiedReference{
			ref:     ref,
			isRead:  isRead,
			isWrite: isWrite,
		}
		if len(ref.Declarations) > 0 {
			target := ref.Declarations[0]
			if lv := collected.varByKey[varKey{scope: target.Scope, name: target.Name}]; lv != nil {
				lv.refs = append(lv.refs, classified)
			}
			continue
		}
		if ref.IsImplicitBinding() {
			continue
		}
		if collected.unresolvedByName != nil {
			name := ref.Identifier.Text()
			if _, tracked := collected.unresolvedByName[name]; tracked {
				collected.unresolvedByName[name] = append(collected.unresolvedByName[name], classified)
			}
		}
	}

	// Ensure each variable's references are in source order. The scope builder
	// visits variable declaration types/initializers before destructuring
	// patterns, so references are not strictly ordered by position.
	for _, lv := range collected.allVars {
		sortClassifiedReferences(lv.refs)
	}
	for name, refs := range collected.unresolvedByName {
		sortClassifiedReferences(refs)
		collected.unresolvedByName[name] = refs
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
	for _, lv := range collected.allVars {
		// Script-mode `/* exported name */` marks matching global bindings used.
		if !hasNonGlobalScope && lv.scope == manager.Global && ctx.Exported.Has(lv.name) {
			lv.eslintUsed = true
		}

		for _, def := range lv.defs {
			switch def.Kind {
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
			if param == nil {
				continue
			}
			if _, seen := visitedParams[param]; seen {
				continue
			}
			markIdentifiersInPattern(param, manager, collected.varByKey, &visitedParams)
		}
	}

	// Mark remaining implicit uses without an unconditional full-AST walk:
	//  - ambient declaration auto-exports (.d.ts top-level & declare namespaces)
	//  - for-in / for-of single-return exception (resolved via vars & refs)
	//  - implicit JSX factory / fragment factory usage (only when JSX and a
	//    matching candidate binding both exist)
	markAmbientDeclarations(ctx.SourceFile, manager, collected.varByKey)
	markForInOfSingleReturns(manager, collected)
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

func markVariableByNameFromScope(start *scope.Scope, name string, varByKey map[varKey]*logicalVariable) {
	for current := start; current != nil; current = current.Parent {
		if len(current.ByName[name]) == 0 {
			continue
		}
		if lv := varByKey[varKey{scope: current, name: name}]; lv != nil {
			lv.eslintUsed = true
		}
		// Stop even when current is a skipped scope (e.g. KindFunctionExprName)
		// so a shadowed name never leaks out to an outer variable.
		return
	}
}

func markResolvedValueInScope(manager *scope.Manager, node *ast.Node, name string, varByKey map[varKey]*logicalVariable) bool {
	decls := manager.ResolveValueAt(node, name)
	if len(decls) == 0 {
		return false
	}
	if lv := varByKey[varKey{scope: decls[0].Scope, name: decls[0].Name}]; lv != nil && !lv.eslintUsed {
		lv.eslintUsed = true
		return true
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
	varByKey map[varKey]*logicalVariable,
	visitedParams *map[*ast.Node]struct{},
) {
	var visit func(*ast.Node) bool
	visit = func(node *ast.Node) bool {
		if node != param && node.Kind == ast.KindParameter {
			if *visitedParams == nil {
				*visitedParams = make(map[*ast.Node]struct{})
			}
			if _, seen := (*visitedParams)[node]; seen {
				return false
			}
			(*visitedParams)[node] = struct{}{}
		}
		if ast.IsIdentifier(node) {
			markVariableByNameFromScope(manager.Acquire(node), node.Text(), varByKey)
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
func markAmbientDeclarations(sourceFile *ast.SourceFile, manager *scope.Manager, varByKey map[varKey]*logicalVariable) {
	if sourceFile == nil || sourceFile.Statements == nil {
		return
	}
	isDeclFile := sourceFile.IsDeclarationFile
	if isDeclFile && !hasOverridingExportStatement(sourceFile.Statements.Nodes) {
		markAmbientContainerStatements(sourceFile.Statements.Nodes, manager.Global, varByKey)
	}
	visitAmbientModulesInStatements(sourceFile.Statements.Nodes, isDeclFile, false, manager, varByKey)
}

func visitAmbientModulesInStatements(
	statements []*ast.Node,
	isDeclFile bool,
	insideAmbientNamespace bool,
	manager *scope.Manager,
	varByKey map[varKey]*logicalVariable,
) {
	for _, stmt := range statements {
		if stmt == nil || stmt.Kind != ast.KindModuleDeclaration {
			continue
		}
		visitAmbientModule(stmt, isDeclFile, insideAmbientNamespace, manager, varByKey)
	}
}

func visitAmbientModule(
	moduleDecl *ast.Node,
	isDeclFile bool,
	insideAmbientNamespace bool,
	manager *scope.Manager,
	varByKey map[varKey]*logicalVariable,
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
		markAmbientContainerStatements(block.Statements.Nodes, moduleScope, varByKey)
	}
	visitAmbientModulesInStatements(block.Statements.Nodes, isDeclFile, isAmbient, manager, varByKey)
}

func markAmbientContainerStatements(statements []*ast.Node, containerScope *scope.Scope, varByKey map[varKey]*logicalVariable) {
	markInContainer := func(name string) {
		if lv := varByKey[varKey{scope: containerScope, name: name}]; lv != nil {
			lv.eslintUsed = true
		}
	}
	for _, stmt := range statements {
		if stmt == nil {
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
		if stmt == nil {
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
				if expr := ast.SkipParentheses(ea.Expression); expr != nil && expr.Kind == ast.KindIdentifier {
					return true
				}
			}
		}
	}
	return false
}

// markForInOfSingleReturns mirrors UnusedVarsVisitor.visitForInForOf:
//
//	for (var key in obj) return;
//	for (key in obj) { return; }
//
// Only a direct return statement or a single-statement block whose sole
// statement is a return qualifies. Because declaration bindings live in
// collected.allVars and identifier targets live in manager.References, this
// needs no separate AST traversal.
func markForInOfSingleReturns(manager *scope.Manager, collected *collectedVariables) {
	type firstLoopBinding struct {
		pos int
		lv  *logicalVariable
	}
	var loopFirst map[*ast.Node]firstLoopBinding

	for _, lv := range collected.allVars {
		for _, def := range lv.defs {
			if def.Kind != scope.DefVariable || def.ID == nil {
				continue
			}
			forStmt := forInOfLoopOfDef(def)
			if forStmt == nil || !forInBodyIsSingleReturn(forStmt.AsForInOrOfStatement().Statement) {
				continue
			}
			if loopFirst == nil {
				loopFirst = make(map[*ast.Node]firstLoopBinding)
			}
			pos := def.ID.Pos()
			if existing, ok := loopFirst[forStmt]; !ok || pos < existing.pos {
				loopFirst[forStmt] = firstLoopBinding{pos: pos, lv: lv}
			}
		}
	}
	for _, entry := range loopFirst {
		entry.lv.eslintUsed = true
	}

	for _, ref := range manager.References {
		if ref.IsImplicitBinding() {
			continue
		}
		parent := ast.WalkUpParenthesizedExpressions(ref.Identifier.Parent)
		if parent == nil || (parent.Kind != ast.KindForInStatement && parent.Kind != ast.KindForOfStatement) {
			continue
		}
		stmt := parent.AsForInOrOfStatement()
		if stmt == nil || stmt.Initializer == nil ||
			ast.SkipParentheses(stmt.Initializer) != ref.Identifier ||
			!forInBodyIsSingleReturn(stmt.Statement) {
			continue
		}
		if len(ref.Declarations) > 0 {
			target := ref.Declarations[0]
			if lv := collected.varByKey[varKey{scope: target.Scope, name: target.Name}]; lv != nil {
				lv.eslintUsed = true
			}
			continue
		}
		if collected.unresolvedByName != nil {
			name := ref.Identifier.Text()
			if _, tracked := collected.unresolvedByName[name]; tracked {
				if collected.usedInlineGlobals == nil {
					collected.usedInlineGlobals = make(map[string]bool)
				}
				collected.usedInlineGlobals[name] = true
			}
		}
	}
}

func forInOfLoopOfDef(def *scope.Variable) *ast.Node {
	if def == nil || def.DefNode == nil {
		return nil
	}
	for current := def.DefNode; current != nil; current = current.Parent {
		switch current.Kind {
		case ast.KindVariableDeclaration:
			return isForInOfDeclaration(current)
		case ast.KindBindingElement, ast.KindObjectBindingPattern, ast.KindArrayBindingPattern:
			continue
		default:
			return nil
		}
	}
	return nil
}

func markJSXFactoryUses(ctx rule.RuleContext, manager *scope.Manager, collected *collectedVariables) {
	if ctx.SourceFile == nil || ctx.SourceFile.SubtreeFacts()&ast.SubtreeContainsJsx == 0 {
		return
	}

	factoryName, fragmentName := jsxFactoryNames(ctx)
	if fragmentName == factoryName {
		fragmentName = ""
	}
	remainingFactory := 0
	remainingFragment := 0
	for _, lv := range collected.allVars {
		if lv.eslintUsed {
			continue
		}
		if factoryName != "" && lv.name == factoryName {
			remainingFactory++
		} else if fragmentName != "" && lv.name == fragmentName {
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
		switch node.Kind {
		case ast.KindJsxOpeningElement, ast.KindJsxSelfClosingElement:
			if remainingFactory > 0 && markResolvedValueInScope(manager, node, factoryName, collected.varByKey) {
				remainingFactory--
			}
		case ast.KindJsxOpeningFragment:
			if remainingFactory > 0 && markResolvedValueInScope(manager, node, factoryName, collected.varByKey) {
				remainingFactory--
			}
			if remainingFragment > 0 && markResolvedValueInScope(manager, node, fragmentName, collected.varByKey) {
				remainingFragment--
			}
		}
		if remainingFactory == 0 && remainingFragment == 0 {
			return true
		}
		return node.ForEachChild(visit)
	}
	ctx.SourceFile.AsNode().ForEachChild(visit)
}

func jsxFactoryNames(ctx rule.RuleContext) (factory string, fragment string) {
	factory = "React"
	if ctx.Program() == nil {
		return factory, ""
	}
	opts := ctx.Program().Options()
	if opts == nil {
		return factory, ""
	}
	if opts.JsxFactory != "" {
		factory = typescriptutil.JSXFactoryRoot(opts.JsxFactory)
	}
	if opts.JsxFragmentFactory != "" {
		fragment = typescriptutil.JSXFactoryRoot(opts.JsxFragmentFactory)
	}
	return factory, fragment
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
		ast.KindImportEqualsDeclaration:
		return ast.GetCombinedModifierFlags(definition)&ast.ModifierFlagsExport != 0
	case ast.KindVariableDeclaration:
		parent := definition.Parent
		if parent != nil && parent.Kind == ast.KindVariableDeclarationList {
			parent = parent.Parent
		}
		return parent != nil && parent.Kind == ast.KindVariableStatement &&
			ast.GetCombinedModifierFlags(parent)&ast.ModifierFlagsExport != 0
	case ast.KindBindingElement:
		for current := definition.Parent; current != nil; current = current.Parent {
			switch current.Kind {
			case ast.KindVariableDeclaration:
				return isDirectlyExportedNode(current)
			case ast.KindParameter:
				return false
			}
		}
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
					unwrapped := ast.SkipParentheses(init)
					if unwrapped != nil && (unwrapped.Kind == ast.KindFunctionExpression || unwrapped.Kind == ast.KindArrowFunction) {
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
	varScope := lv.scope.VariableScope()
	var rhsNode *ast.Node

	for _, ref := range lv.refs {
		forItself := isReadForItself(ref, rhsNode)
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

func isLogicalAssignmentOperator(op ast.Kind) bool {
	return op == ast.KindBarBarEqualsToken ||
		op == ast.KindAmpersandAmpersandEqualsToken ||
		op == ast.KindQuestionQuestionEqualsToken
}

func getRhsNode(ref classifiedReference, varScope *scope.Scope, prevRhsNode *ast.Node) *ast.Node {
	id := ref.ref.Identifier
	if prevRhsNode != nil && isInsideRange(id, prevRhsNode) {
		return prevRhsNode
	}
	assignParent := ast.WalkUpParenthesizedExpressions(id.Parent)
	if assignParent == nil || assignParent.Kind != ast.KindBinaryExpression {
		return nil
	}
	bin := assignParent.AsBinaryExpression()
	if bin == nil || !ast.IsAssignmentOperator(bin.OperatorToken.Kind) || ast.SkipParentheses(bin.Left) != id {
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
	if !ref.isRead {
		return false
	}
	id := ref.ref.Identifier
	parent := ast.WalkUpParenthesizedExpressions(id.Parent)
	if parent != nil {
		switch parent.Kind {
		case ast.KindBinaryExpression:
			bin := parent.AsBinaryExpression()
			if bin != nil &&
				ast.IsCompoundAssignment(bin.OperatorToken.Kind) &&
				!isLogicalAssignmentOperator(bin.OperatorToken.Kind) &&
				ast.SkipParentheses(bin.Left) == id &&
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
// tsgo's ast.IsDeclaration also returns true for object/class expressions and
// property assignments (`{ f: function() {} }`), which are NOT declarations in
// ESTree and must continue climbing to the enclosing consumer.
func isStatementOrTopLevelDeclaration(node *ast.Node) bool {
	if ast.IsStatement(node) {
		return true
	}
	switch node.Kind {
	case ast.KindVariableDeclaration,
		ast.KindVariableDeclarationList,
		ast.KindFunctionDeclaration,
		ast.KindClassDeclaration,
		ast.KindInterfaceDeclaration,
		ast.KindTypeAliasDeclaration,
		ast.KindEnumDeclaration,
		ast.KindModuleDeclaration,
		ast.KindImportDeclaration,
		ast.KindImportEqualsDeclaration,
		ast.KindExportDeclaration,
		ast.KindExportAssignment:
		return true
	}
	return false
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
		lv := c.varByKey[varKey{scope: s, name: v.Name}]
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

func isImplicitLibName(ctx rule.RuleContext, name string) bool {
	if name == "const" {
		return false
	}
	if prog := ctx.Program(); prog != nil {
		if matched, configured := prog.DefaultLibraryTypeGlobal(name); configured {
			return matched
		}
	}
	return rule.IsDefaultTypeScriptTypeGlobal(name)
}

func isImplicitLibVariable(
	ctx rule.RuleContext,
	lv *logicalVariable,
	globalScope *scope.Scope,
	hasNonGlobalScope bool,
) bool {
	if hasNonGlobalScope || lv.scope != globalScope {
		return false
	}
	return isImplicitLibName(ctx, lv.name)
}
