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

type collectedVariables struct {
	allVars          []*logicalVariable
	varByKey         map[varKey]*logicalVariable
	unresolvedByName map[string][]classifiedReference
	funcParams       map[*ast.Node][]*logicalVariable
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
			if param != nil {
				markIdentifiersInPattern(param, manager, collected.varByKey)
			}
		}
	}

	// Walk statement/expression constructs for:
	//  - ambient declaration auto-exports (.d.ts top-level & declare namespaces)
	//  - for-in / for-of single-return exception
	//  - implicit JSX factory / fragment factory usage
	markAmbientDeclarations(ctx.SourceFile, manager, collected.varByKey)
	markForInOfAndJSX(ctx, manager, collected.varByKey)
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
		if lv := varByKey[varKey{scope: current, name: name}]; lv != nil {
			lv.eslintUsed = true
			return
		}
	}
}

func markVariableByNameInValueSpace(start *scope.Scope, name string, varByKey map[varKey]*logicalVariable) {
	for current := start; current != nil; current = current.Parent {
		lv := varByKey[varKey{scope: current, name: name}]
		if lv == nil {
			continue
		}
		for _, def := range lv.defs {
			if def.Kind != scope.DefType && def.Kind != scope.DefTypeParameter {
				lv.eslintUsed = true
				return
			}
		}
	}
}

// markIdentifiersInPattern mirrors UnusedVarsVisitor's PatternVisitor traversal
// over function type signature and setter parameters: every identifier in the
// parameter subtree (including binding names, type references, infer bindings,
// property signature keys, and named tuple labels) marks the nearest lexical
// binding with that name as used.
func markIdentifiersInPattern(param *ast.Node, manager *scope.Manager, varByKey map[varKey]*logicalVariable) {
	var visit func(*ast.Node) bool
	visit = func(node *ast.Node) bool {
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
			if ea.Expression != nil && ast.SkipParentheses(ea.Expression).Kind == ast.KindIdentifier {
				return true
			}
		}
	}
	return false
}

func markForInOfAndJSX(ctx rule.RuleContext, manager *scope.Manager, varByKey map[varKey]*logicalVariable) {
	if ctx.SourceFile == nil {
		return
	}

	hasJsx := ctx.SourceFile.SubtreeFacts()&ast.SubtreeContainsJsx != 0
	factoryName, fragmentName := "", ""
	if hasJsx {
		factoryName, fragmentName = jsxFactoryNames(ctx)
	}

	var visit func(*ast.Node) bool
	visit = func(node *ast.Node) bool {
		switch node.Kind {
		case ast.KindForInStatement, ast.KindForOfStatement:
			markForInOfSingleReturn(node, manager, varByKey)
		case ast.KindJsxOpeningElement, ast.KindJsxSelfClosingElement:
			if factoryName != "" {
				markVariableByNameInValueSpace(manager.Acquire(node), factoryName, varByKey)
			}
		case ast.KindJsxOpeningFragment:
			if factoryName != "" {
				markVariableByNameInValueSpace(manager.Acquire(node), factoryName, varByKey)
			}
			if fragmentName != "" && fragmentName != factoryName {
				markVariableByNameInValueSpace(manager.Acquire(node), fragmentName, varByKey)
			}
		}
		node.ForEachChild(visit)
		return false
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

// markForInOfSingleReturn mirrors UnusedVarsVisitor.visitForInForOf:
//
//	for (var key in obj) return;
//	for (key in obj) { return; }
//
// Only a direct return statement or a single-statement block whose sole
// statement is a return qualifies.
func markForInOfSingleReturn(loop *ast.Node, manager *scope.Manager, varByKey map[varKey]*logicalVariable) {
	stmt := loop.AsForInOrOfStatement()
	if stmt == nil || stmt.Initializer == nil || !forInBodyIsSingleReturn(stmt.Statement) {
		return
	}
	init := ast.SkipParentheses(stmt.Initializer)
	if init == nil {
		return
	}
	if init.Kind == ast.KindIdentifier {
		markVariableByNameFromScope(manager.Acquire(init), init.Text(), varByKey)
		return
	}
	if init.Kind == ast.KindVariableDeclarationList {
		// Mirror getDeclaredVariables(node.left).at(0): mark the first binding
		// declared by the loop initializer.
		marked := false
		utils.ForEachVariableDeclarationBinding(init, func(_ *ast.Node, id *ast.Node, name string) {
			if marked {
				return
			}
			marked = true
			markVariableByNameFromScope(manager.Acquire(id), name, varByKey)
		})
	}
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

	var funcNodes map[*ast.Node]bool
	var typeDeclNodes []*ast.Node
	var moduleDeclNodes map[*ast.Node]bool
	var enumDeclNodes map[*ast.Node]bool

	for _, def := range lv.defs {
		if def.DefNode == nil {
			continue
		}
		switch def.Kind {
		case scope.DefFunctionName:
			if funcNodes == nil {
				funcNodes = make(map[*ast.Node]bool)
			}
			funcNodes[def.DefNode] = true
		case scope.DefVariable:
			if varDecl := variableDeclarationOfDef(def); varDecl != nil {
				if init := varDecl.AsVariableDeclaration().Initializer; init != nil {
					unwrapped := ast.SkipParentheses(init)
					if unwrapped != nil && (unwrapped.Kind == ast.KindFunctionExpression || unwrapped.Kind == ast.KindArrowFunction) {
						if funcNodes == nil {
							funcNodes = make(map[*ast.Node]bool)
						}
						funcNodes[unwrapped] = true
					}
				}
			}
		case scope.DefType:
			typeDeclNodes = append(typeDeclNodes, def.DefNode)
		case scope.DefNamespaceName:
			if moduleDeclNodes == nil {
				moduleDeclNodes = make(map[*ast.Node]bool)
			}
			moduleDeclNodes[def.DefNode] = true
		case scope.DefEnumName:
			if enumDeclNodes == nil {
				enumDeclNodes = make(map[*ast.Node]bool)
			}
			enumDeclNodes[def.DefNode] = true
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
		if len(funcNodes) > 0 && isSelfScopeReference(ref.ref, funcNodes) {
			continue
		}
		if len(typeDeclNodes) > 0 && isInsideAnyNode(ref.ref.Identifier, typeDeclNodes) {
			continue
		}
		if len(moduleDeclNodes) > 0 && isSelfScopeReference(ref.ref, moduleDeclNodes) {
			continue
		}
		if len(enumDeclNodes) > 0 && isSelfScopeReference(ref.ref, enumDeclNodes) {
			continue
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

func isSelfScopeReference(ref *scope.Reference, nodes map[*ast.Node]bool) bool {
	for current := ref.From; current != nil; current = current.Parent {
		if nodes[current.Block] {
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
	for current := id; current != nil; current = current.Parent {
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

func (c *collectedVariables) parametersForFunction(funcNode *ast.Node) []*logicalVariable {
	if funcNode == nil {
		return nil
	}
	if c.funcParams == nil {
		c.funcParams = make(map[*ast.Node][]*logicalVariable)
		for _, lv := range c.allVars {
			for _, def := range lv.defs {
				if def.Kind == scope.DefParameter && def.DefNode != nil && def.DefNode.Parent != nil {
					owner := def.DefNode.Parent
					c.funcParams[owner] = append(c.funcParams[owner], lv)
					break
				}
			}
		}
	}
	return c.funcParams[funcNode]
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
	if len(lv.defs) == 0 || lv.defs[0].DefNode == nil {
		return true
	}
	params := collected.parametersForFunction(lv.defs[0].DefNode.Parent)
	found := false
	for _, p := range params {
		if !found {
			if p == lv {
				found = true
			}
			continue
		}
		if hasReferenceOrInitWrite(p) {
			return false
		}
	}
	return true
}

func isImplicitLibVariable(lv *logicalVariable, globalScope *scope.Scope, hasNonGlobalScope bool) bool {
	if hasNonGlobalScope || lv.scope != globalScope {
		return false
	}
	return lv.name != "const" && rule.IsDefaultTypeScriptTypeGlobal(lv.name)
}
