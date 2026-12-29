package typescriptutil

import (
	"cmp"
	"slices"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/scope"
	"github.com/web-infra-dev/rslint/internal/utils/scopeanalysis"
)

// ClassifiedReference pairs a scope reference with its ESTree read/write
// classification (matching eslint-scope / @typescript-eslint/scope-manager).
type ClassifiedReference struct {
	Ref     *scope.Reference
	IsRead  bool
	IsWrite bool
}

// LogicalVariable groups all declarations of a single name within one lexical
// scope, mirroring @typescript-eslint/scope-manager's Variable.
type LogicalVariable struct {
	Scope         *scope.Scope
	Name          string
	Defs          []*scope.Variable
	Refs          []ClassifiedReference
	refCount      uint32
	EslintUsed    bool
	KeepJSXImport bool
}

// CollectedVariables holds per-scope merged logical variables and their
// source-ordered classified references.
type CollectedVariables struct {
	AllVars             []LogicalVariable
	varIndexByFirstDecl map[*scope.Variable]int32
}

// LookupByFirstDecl returns the logical variable whose first declaration is firstDecl.
func (c *CollectedVariables) LookupByFirstDecl(firstDecl *scope.Variable) *LogicalVariable {
	if c == nil || firstDecl == nil {
		return nil
	}
	if idx := c.varIndexByFirstDecl[firstDecl]; idx > 0 {
		return &c.AllVars[idx-1]
	}
	return nil
}

// Lookup returns the logical variable declared as name directly in scope s.
func (c *CollectedVariables) Lookup(s *scope.Scope, name string) *LogicalVariable {
	if c == nil || s == nil {
		return nil
	}
	defs := s.Declarations(name)
	if len(defs) == 0 {
		return nil
	}
	return c.LookupByFirstDecl(defs[0])
}

type unusedStatus uint8

const (
	unusedAll       unusedStatus = 1 << iota // binding is unused in both type and value spaces
	unusedValueOnly                          // merged type+value binding whose type half is exported/used, but value half is unused
)

// UnusedVariablesIndex caches read-only base unused-variable status for a
// source file, mirroring @typescript-eslint/eslint-plugin's
// util/collectUnusedVariables.ts (excluding no-unused-vars-specific ambient
// declaration auto-exports and JSX type-namespace tracking).
type UnusedVariablesIndex struct {
	Manager           *scope.Manager
	unusedByFirstDecl map[*scope.Variable]unusedStatus
}

type unusedVariablesKey struct{}

// HasNonGlobalProgramScope reports whether ctx's file introduces a module or
// CommonJS wrapper scope rather than binding top-level declarations directly
// in the global script scope.
func HasNonGlobalProgramScope(ctx rule.RuleContext) bool {
	if ctx.Refs != nil {
		return ctx.Refs.HasNonGlobalProgramScope()
	}
	sourceType := ctx.LanguageOptions.EffectiveSourceType()
	if sourceType == "module" {
		return true
	}
	if sourceType == "commonjs" && ctx.SourceFile != nil && ast.IsInJSFile(ctx.SourceFile.AsNode()) {
		return true
	}
	return sourceType != "script" && ctx.SourceFile != nil && ast.IsExternalModule(ctx.SourceFile)
}

// UnusedVariables returns the cached base unused-variable index for ctx's
// source file. The returned index is immutable and safe to share across rules
// via rule.CachedByFile.
func UnusedVariables(ctx rule.RuleContext) *UnusedVariablesIndex {
	if ctx.SourceFile == nil {
		return nil
	}
	return rule.CachedByFile(ctx, unusedVariablesKey{}, func() *UnusedVariablesIndex {
		manager := scopeanalysis.Get(ctx, scope.Options{CollectReferences: true})
		collected := CollectBaseUnusedVariables(manager, nil)
		if ctx.SourceFile.LanguageVariant == core.LanguageVariantJSX {
			if jsx := scopeanalysis.JSXRuntimeFor(ctx); !jsx.Automatic {
				markClassicJSXFactoryUses(ctx, manager, collected, jsx, true, nil, nil)
			}
		}
		isScriptScope := !HasNonGlobalProgramScope(ctx)
		var unusedByFirstDecl map[*scope.Variable]unusedStatus
		for i := range collected.AllVars {
			lv := &collected.AllVars[i]
			if len(lv.Defs) == 0 {
				continue
			}
			// Script-mode `/* exported name */` marks matching global bindings used
			// (ESLint core applies this on scopeManager.scopes[0] before rules run).
			if isScriptScope && lv.Scope == manager.Global && ctx.Exported.Has(lv.Name) {
				continue
			}
			var status unusedStatus
			if !isVariableUsed(lv, false) {
				status = unusedAll
			} else if isMergedTypeValueVariable(lv) && !isVariableUsed(lv, true) {
				status = unusedValueOnly
			}
			if status != 0 {
				if unusedByFirstDecl == nil {
					unusedByFirstDecl = make(map[*scope.Variable]unusedStatus)
				}
				unusedByFirstDecl[lv.Defs[0]] = status
			}
		}
		return &UnusedVariablesIndex{
			Manager:           manager,
			unusedByFirstDecl: unusedByFirstDecl,
		}
	})
}

// IsUnused mirrors upstream naming-convention's `isUnused(name, initialScope)`
// for type-only declarations (`interface`, `typeAlias`, `typeParameter`): walk
// outward from initialScope to the nearest variable named `name` and report
// whether it is completely unused.
func (u *UnusedVariablesIndex) IsUnused(name string, initialScope *scope.Scope) bool {
	return u.lookupUnusedStatus(name, initialScope)&unusedAll != 0
}

// IsValueUnused mirrors upstream naming-convention's `isUnused(name, initialScope)`
// for value-bearing declarations (`variable`, `function`, `class`, `enum`,
// `parameter`): also treats a merged type+value binding as unused when only its
// type half is exported or referenced in type position.
func (u *UnusedVariablesIndex) IsValueUnused(name string, initialScope *scope.Scope) bool {
	return u.lookupUnusedStatus(name, initialScope) != 0
}

func (u *UnusedVariablesIndex) lookupUnusedStatus(name string, initialScope *scope.Scope) unusedStatus {
	if u == nil || initialScope == nil {
		return 0
	}
	for cur := initialScope; cur != nil; cur = cur.Parent {
		defs := cur.Declarations(name)
		if len(defs) > 0 {
			return u.unusedByFirstDecl[defs[0]]
		}
		// Mirror @typescript-eslint/scope-manager's implicit `arguments` binding
		// in non-arrow runtime functions (marked eslintUsed by visitFunction).
		if name == "arguments" && cur.Kind == scope.KindFunction &&
			cur.Block != nil && cur.Block.Kind != ast.KindArrowFunction && cur.Block.Body() != nil {
			return 0
		}
	}
	return 0
}

// CollectBaseUnusedVariables collects logical variables, classifies their
// references, and marks base implicit uses matching upstream's
// UnusedVarsVisitor in collectUnusedVariables.ts. Callers that also track
// unresolved references (e.g., no-unused-vars inline /* global */ directives)
// can supply onUnresolved; it is invoked once per unresolved non-implicit
// reference.
func CollectBaseUnusedVariables(
	manager *scope.Manager,
	onUnresolved func(ref *scope.Reference),
) *CollectedVariables {
	totalVars := 0
	for _, s := range manager.Scopes {
		if s.Kind != scope.KindFunctionExprName {
			totalVars += len(s.Vars)
		}
	}

	collected := &CollectedVariables{
		AllVars:             make([]LogicalVariable, 0, totalVars),
		varIndexByFirstDecl: make(map[*scope.Variable]int32, totalVars),
	}

	// Build one logical variable per (scope, name) in deterministic scope
	// pre-order and declaration order, skipping named function expression
	// self-scopes just like typescript-eslint's collectUnusedVariables.
	// Pre-sizing AllVars to totalVars >= len(AllVars) keeps element addresses
	// stable for downstream lookups.
	for _, s := range manager.Scopes {
		if s.Kind == scope.KindFunctionExprName || len(s.Vars) == 0 {
			continue
		}
		for _, v := range s.Vars {
			defs := s.Declarations(v.Name)
			if len(defs) == 0 || defs[0] != v {
				continue
			}
			collected.AllVars = append(collected.AllVars, LogicalVariable{
				Scope: s,
				Name:  v.Name,
				Defs:  defs,
			})
			collected.varIndexByFirstDecl[v] = int32(len(collected.AllVars))
		}
	}

	// Resolve and count references per logical variable so all lv.Refs slices
	// share one contiguous backing slab without repeated map lookups or growth.
	// Indices are 1-based into collected.AllVars (0 = unresolved/skipped).
	var resolvedTarget []int32
	totalResolvedRefs := 0
	if len(manager.References) > 0 && len(collected.AllVars) > 0 {
		resolvedTarget = make([]int32, len(manager.References))
		for i, ref := range manager.References {
			if len(ref.Declarations) == 0 {
				continue
			}
			if idx := collected.varIndexByFirstDecl[ref.Declarations[0]]; idx > 0 {
				resolvedTarget[i] = idx
				collected.AllVars[idx-1].refCount++
				totalResolvedRefs++
			}
		}
	}
	if totalResolvedRefs > 0 {
		refSlab := make([]ClassifiedReference, totalResolvedRefs)
		offset := 0
		for i := range collected.AllVars {
			n := int(collected.AllVars[i].refCount)
			if n > 0 {
				collected.AllVars[i].Refs = refSlab[offset : offset : offset+n]
				offset += n
			}
		}
	}

	// Group references onto their target logical variable, classify each
	// reference's read/write semantics once, and mark identifier targets of
	// single-return for-in/for-of loops inline.
	var assignCache assignmentReferenceCache
	for i, ref := range manager.References {
		if resolvedTarget != nil {
			if idx := resolvedTarget[i]; idx > 0 {
				lv := &collected.AllVars[idx-1]
				isRead, isWrite := classifyReference(ref.Identifier, manager.PatternTargets, &assignCache)
				lv.Refs = append(lv.Refs, ClassifiedReference{
					Ref:     ref,
					IsRead:  isRead,
					IsWrite: isWrite,
				})
				if isWrite && !isRead && IsForInOfSingleReturnIdentifier(ref.Identifier) {
					lv.EslintUsed = true
				}
				continue
			}
		}
		if len(ref.Declarations) > 0 || ref.IsImplicitBinding() || onUnresolved == nil {
			continue
		}
		onUnresolved(ref)
	}

	// Ensure each variable's references are in source order. The scope builder
	// visits variable declaration types/initializers before destructuring
	// patterns, so references are not strictly ordered by position.
	for i := range collected.AllVars {
		SortClassifiedReferences(collected.AllVars[i].Refs)
	}

	markBaseImplicitUses(manager, collected)
	return collected
}

// MarkClassicJSXFactoryUses handles classic, preserved, and syntax-only JSX
// (any mode without an explicit automatic JSX runtime), where TypeScript or a
// downstream bundler (esbuild, Babel, SWC) can emit concrete factory/fragment
// calls at every JSX node in its own lexical scope. Optional inline-global
// callbacks allow callers (such as no-unused-vars) to also track unresolved
// `/* global */` directives without duplicating the JSX traversal.
func MarkClassicJSXFactoryUses(
	ctx rule.RuleContext,
	manager *scope.Manager,
	collected *CollectedVariables,
	jsx scopeanalysis.JSXRuntime,
	hasTrackableUnresolved func(name string) bool,
	markUnresolved func(name string),
) {
	markClassicJSXFactoryUses(ctx, manager, collected, jsx, false, hasTrackableUnresolved, markUnresolved)
}

func markClassicJSXFactoryUses(
	ctx rule.RuleContext,
	manager *scope.Manager,
	collected *CollectedVariables,
	jsx scopeanalysis.JSXRuntime,
	strictMergedTypeValue bool,
	hasTrackableUnresolved func(name string) bool,
	markUnresolved func(name string),
) {
	if !sourceFileMayContainJSX(ctx.SourceFile) {
		return
	}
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
		if lv.EslintUsed || isVariableUsed(lv, strictMergedTypeValue) {
			continue
		}
		if matchFactory {
			remainingFactory++
		} else {
			remainingFragment++
		}
	}
	if hasTrackableUnresolved != nil {
		if hasTrackableUnresolved(factoryName) {
			remainingFactory++
		}
		if hasTrackableUnresolved(fragmentName) {
			remainingFragment++
		}
	}
	if remainingFactory == 0 && remainingFragment == 0 {
		return
	}

	markInScope := func(node *ast.Node, name string) int {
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
			if IsImportedAsType(lv) && jsx.Configured && ctx.TypeChecker != nil &&
				!scopeanalysis.CompilerReadsJSXImport(ctx, node, decls[0]) {
				lv.KeepJSXImport = true
				return
			}
			wasUsed := isVariableUsed(lv, strictMergedTypeValue)
			lv.EslintUsed = true
			if !wasUsed {
				marked++
			}
		})
		if !resolved && hasTrackableUnresolved != nil && hasTrackableUnresolved(name) {
			if markUnresolved != nil {
				markUnresolved(name)
			}
			marked++
		}
		return marked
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
				remainingFactory -= markInScope(node, factoryName)
			}
		case ast.KindJsxOpeningFragment:
			if remainingFactory > 0 {
				remainingFactory -= markInScope(node, factoryName)
			}
			if remainingFragment > 0 {
				remainingFragment -= markInScope(node, fragmentName)
			}
			return remainingFactory == 0 && remainingFragment == 0
		case ast.KindJsxClosingFragment, ast.KindJsxClosingElement, ast.KindJsxText:
			return false
		}
		if remainingFactory == 0 && remainingFragment == 0 {
			return true
		}
		return node.ForEachChild(visit)
	}
	ctx.SourceFile.AsNode().ForEachChild(visit)
}

// sourceFileMayContainJSX reports whether sf can contain any JSX element or
// fragment without triggering tsgo's lazy SubtreeFacts AST walk. Every JSX
// element or fragment requires a '<' byte (including inside erasable
// TypeScript syntax), so a byte scan is both O(n) SIMD-fast and sound.
func sourceFileMayContainJSX(sf *ast.SourceFile) bool {
	return sf != nil && strings.IndexByte(sf.Text(), '<') >= 0
}

// SortClassifiedReferences orders classified references by AST position.
func SortClassifiedReferences(refs []ClassifiedReference) {
	if len(refs) < 2 {
		return
	}
	ordered := true
	for i := 1; i < len(refs); i++ {
		if refs[i].Ref.Identifier.Pos() < refs[i-1].Ref.Identifier.Pos() {
			ordered = false
			break
		}
	}
	if ordered {
		return
	}
	slices.SortStableFunc(refs, func(a, b ClassifiedReference) int {
		return cmp.Compare(a.Ref.Identifier.Pos(), b.Ref.Identifier.Pos())
	})
}

// ClassifyReference returns whether id reads and/or writes its target binding.
func ClassifyReference(id *ast.Node, patternTargets map[*ast.Node]*ast.Node) (isRead bool, isWrite bool) {
	return classifyReference(id, patternTargets, nil)
}

func classifyReference(id *ast.Node, patternTargets map[*ast.Node]*ast.Node, assignCache *assignmentReferenceCache) (isRead bool, isWrite bool) {
	if patternTargets != nil && patternTargets[id] != nil {
		return false, true
	}
	switch classifyAssignmentReference(id, assignCache) {
	case assignmentReferenceWriteOnly:
		return false, true
	case assignmentReferenceReadWrite:
		return true, true
	default:
		return true, false
	}
}

func markBaseImplicitUses(manager *scope.Manager, collected *CollectedVariables) {
	type firstLoopBinding struct {
		pos int
		lv  *LogicalVariable
	}
	var loopFirst map[*ast.Node]firstLoopBinding

	for i := range collected.AllVars {
		lv := &collected.AllVars[i]
		for _, def := range lv.Defs {
			switch def.Kind {
			case scope.DefVariable:
				// Mirror UnusedVarsVisitor.visitForInForOf:
				//   for (var key in obj) return;
				//   for (const [k] of items) { return; }
				// Only the first binding in a single-return for-in/for-of loop
				// declaration is marked used.
				if def.ID != nil {
					if forStmt := forInOfLoopOfDef(def); forStmt != nil &&
						ForInBodyIsSingleReturn(forStmt.AsForInOrOfStatement().Statement) {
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
				lv.EslintUsed = true
			case scope.DefEnumMember:
				// Mirror UnusedVarsVisitor.TSEnumDeclaration: enum members are
				// never reported as unused.
				lv.EslintUsed = true
			case scope.DefTypeParameter:
				// Mirror UnusedVarsVisitor.TSMappedType: mapped-type key
				// variables are always marked used.
				if def.DefNode != nil && def.DefNode.Parent != nil && def.DefNode.Parent.Kind == ast.KindMappedType {
					lv.EslintUsed = true
				}
			case scope.DefParameter:
				// Mirror UnusedVarsVisitor.TSParameterProperty: constructor
				// parameter properties (public/private/protected/readonly) are
				// always marked used, establishing the after-used boundary for
				// preceding parameters without inspecting `this.prop` accesses.
				if def.DefNode != nil && def.DefNode.Parent != nil &&
					ast.IsParameterPropertyDeclaration(def.DefNode, def.DefNode.Parent) {
					lv.EslintUsed = true
				}
			}
		}
	}
	for _, entry := range loopFirst {
		entry.lv.EslintUsed = true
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
			markIdentifiersInPattern(param, s, manager, collected, &visitedParams)
		}
	}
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

func markVariableByNameFromScope(start *scope.Scope, name string, collected *CollectedVariables) {
	for current := start; current != nil; current = current.Parent {
		defs := current.Declarations(name)
		if len(defs) == 0 {
			continue
		}
		if lv := collected.LookupByFirstDecl(defs[0]); lv != nil {
			lv.EslintUsed = true
		}
		// Stop even when current is a skipped scope (e.g. KindFunctionExprName)
		// so a shadowed name never leaks out to an outer variable.
		return
	}
}

// mayIntroduceScope reports whether node can own a nested scope entry in
// manager.Acquire's block index (matching every scope pushed by scope.Build).
func mayIntroduceScope(node *ast.Node) bool {
	switch node.Kind {
	case ast.KindFunctionDeclaration,
		ast.KindFunctionExpression,
		ast.KindArrowFunction,
		ast.KindMethodDeclaration,
		ast.KindConstructor,
		ast.KindGetAccessor,
		ast.KindSetAccessor,
		ast.KindFunctionType,
		ast.KindConstructorType,
		ast.KindCallSignature,
		ast.KindConstructSignature,
		ast.KindMethodSignature,
		ast.KindMappedType,
		ast.KindConditionalType,
		ast.KindClassDeclaration,
		ast.KindClassExpression,
		ast.KindPropertyDeclaration,
		ast.KindClassStaticBlockDeclaration,
		ast.KindInterfaceDeclaration,
		ast.KindTypeAliasDeclaration,
		ast.KindJSTypeAliasDeclaration,
		ast.KindEnumDeclaration,
		ast.KindModuleDeclaration,
		ast.KindBlock,
		ast.KindForStatement,
		ast.KindForInStatement,
		ast.KindForOfStatement,
		ast.KindCatchClause,
		ast.KindSwitchStatement,
		ast.KindWithStatement:
		return true
	}
	return false
}

// markIdentifiersInPattern mirrors UnusedVarsVisitor's PatternVisitor traversal
// over function type signature and setter parameters: every identifier in the
// parameter subtree marks the nearest lexical binding with that name as used.
// Nested Parameter nodes are recorded in visitedParams so nested function types
// are walked once instead of O(depth^2). Passing ownerScope avoids triggering
// manager.Acquire's lazy file-wide scope map on ordinary parameters, falling
// back to Acquire only after descending into a nested scope-creating node.
func markIdentifiersInPattern(
	param *ast.Node,
	ownerScope *scope.Scope,
	manager *scope.Manager,
	collected *CollectedVariables,
	visitedParams *map[*ast.Node]struct{},
) {
	isJS := ast.IsInJSFile(param)
	currentScope := ownerScope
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
			targetScope := currentScope
			if targetScope == nil {
				targetScope = manager.Acquire(node)
			}
			markVariableByNameFromScope(targetScope, node.Text(), collected)
			return false
		}
		prevScope := currentScope
		if currentScope != nil && mayIntroduceScope(node) {
			currentScope = nil
		}
		node.ForEachChild(visit)
		currentScope = prevScope
		return false
	}
	visit(param)
}

// IsForInOfSingleReturnIdentifier reports whether `id` is the bare identifier
// target of a single-return for-in/for-of loop (`for (key in obj) return;`).
func IsForInOfSingleReturnIdentifier(id *ast.Node) bool {
	parent := utils.ESTreeParent(id)
	if parent == nil || !ast.IsForInOrOfStatement(parent) {
		return false
	}
	stmt := parent.AsForInOrOfStatement()
	return stmt != nil && stmt.Initializer != nil &&
		utils.ESTreeRuntimeExpression(stmt.Initializer) == id &&
		ForInBodyIsSingleReturn(stmt.Statement)
}

func forInOfLoopOfDef(def *scope.Variable) *ast.Node {
	if def == nil || def.DefNode == nil {
		return nil
	}
	root := def.DefNode
	if root.Kind != ast.KindVariableDeclaration {
		root = ast.GetRootDeclaration(root)
		if root == nil || root.Kind != ast.KindVariableDeclaration {
			return nil
		}
	}
	return IsForInOfDeclaration(root)
}

// ForInBodyIsSingleReturn reports whether a for-in/for-of body consists of a
// single ReturnStatement (directly or inside a one-statement block).
func ForInBodyIsSingleReturn(body *ast.Node) bool {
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

// IsVariableUsed mirrors typescript-eslint's collectUnusedVariables.ts:
// a variable is considered used if it is marked via EslintUsed, directly
// exported (or merged with an exported declaration), or has a meaningful
// non-self-modifying, non-self-referencing, non-type-only read reference.
func IsVariableUsed(lv *LogicalVariable) bool {
	return isVariableUsed(lv, false)
}

func isVariableUsed(lv *LogicalVariable, strictMergedTypeValue bool) bool {
	if lv.EslintUsed || isDirectlyExportedVariable(lv, strictMergedTypeValue) {
		return true
	}
	return hasMeaningfulReadReference(lv, strictMergedTypeValue)
}

func isMergedTypeValueVariable(lv *LogicalVariable) bool {
	hasType := false
	hasValue := false
	for _, def := range lv.Defs {
		if def.Kind.DeclaresType() {
			hasType = true
		}
		if def.Kind.DeclaresValue() {
			hasValue = true
		}
		if hasType && hasValue {
			return true
		}
	}
	return false
}

// IsDirectlyExportedVariable reports whether any non-parameter declaration of
// lv carries an explicit `export` modifier.
func IsDirectlyExportedVariable(lv *LogicalVariable) bool {
	return isDirectlyExportedVariable(lv, false)
}

func isDirectlyExportedVariable(lv *LogicalVariable, strictMergedTypeValue bool) bool {
	if lv.Scope != nil && lv.Scope.Kind != scope.KindGlobal && lv.Scope.Kind != scope.KindModule {
		return false
	}
	mergedTypeValue := strictMergedTypeValue && isMergedTypeValueVariable(lv)
	for _, def := range lv.Defs {
		if def.Kind == scope.DefParameter || def.DefNode == nil {
			continue
		}
		// When a binding merges a value and a type alias / interface, exporting
		// only the type declaration does not export or use the value binding.
		if mergedTypeValue && (def.DefNode.Kind == ast.KindTypeAliasDeclaration || def.DefNode.Kind == ast.KindInterfaceDeclaration) {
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

// IsImportedAsType reports whether every declaration of lv is a type-only import.
func IsImportedAsType(lv *LogicalVariable) bool {
	if len(lv.Defs) == 0 {
		return false
	}
	for _, def := range lv.Defs {
		if def.Kind != scope.DefImport || !def.IsTypeOnlyImport {
			return false
		}
	}
	return true
}

func hasMeaningfulReadReference(lv *LogicalVariable, strictMergedTypeValue bool) bool {
	if len(lv.Refs) == 0 {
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
	hasVarDef := false

	for _, def := range lv.Defs {
		if def.DefNode == nil {
			continue
		}
		switch def.Kind {
		case scope.DefFunctionName, scope.DefNamespaceName, scope.DefEnumName:
			addSelfScope(def.DefNode)
		case scope.DefVariable:
			hasVarDef = true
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

	importedAsType := len(lv.Defs) > 0 && lv.Defs[0].Kind == scope.DefImport && IsImportedAsType(lv)
	var varScope *scope.Scope
	var rhsNode *ast.Node

	for _, ref := range lv.Refs {
		forItself := isReadForItself(ref, rhsNode)
		if ref.IsWrite && varScope == nil {
			varScope = lv.Scope.VariableScope()
		}
		rhsNode = getRhsNode(ref, varScope, rhsNode)

		if !ref.IsRead || forItself {
			continue
		}
		if !importedAsType && (IsTypeOnlyReference(ref.Ref.Identifier) || (strictMergedTypeValue && hasVarDef && !ref.Ref.IsValueReference())) {
			continue
		}
		if selfScopeSingle != nil && isSelfScopeReference(ref.Ref, lv.Scope, selfScopeSingle, selfScopeSet) {
			continue
		}
		if typeDeclSingle != nil {
			if typeDeclNodes == nil {
				if isInsideRange(ref.Ref.Identifier, typeDeclSingle) {
					continue
				}
			} else if isInsideAnyNode(ref.Ref.Identifier, typeDeclNodes) {
				continue
			}
		}
		return true
	}
	return false
}

// HasInlineGlobalReadUse reports whether any reference to an inline global
// performs a non-self-updating read.
func HasInlineGlobalReadUse(refs []ClassifiedReference, globalVarScope *scope.Scope) bool {
	var rhsNode *ast.Node
	for _, ref := range refs {
		forItself := isReadForItself(ref, rhsNode)
		rhsNode = getRhsNode(ref, globalVarScope, rhsNode)
		if ref.IsRead && !forItself {
			return true
		}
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

func getRhsNode(ref ClassifiedReference, varScope *scope.Scope, prevRhsNode *ast.Node) *ast.Node {
	id := ref.Ref.Identifier
	if prevRhsNode != nil && isInsideRange(id, prevRhsNode) {
		return prevRhsNode
	}
	if !ref.IsWrite {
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
	refScope := ref.Ref.From.VariableScope()
	if refScope != varScope || isInsideLoop(id) {
		return nil
	}
	return bin.Right
}

func isReadForItself(ref ClassifiedReference, rhsNode *ast.Node) bool {
	if !ref.IsRead || (!ref.IsWrite && rhsNode == nil) {
		return false
	}
	id := ref.Ref.Identifier
	if ref.IsWrite {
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

// IsTypeOnlyReference mirrors typescript-eslint's narrow type-only reference
// semantics. A value binding is ignored only when its identifier chain is the
// operand of `typeof` in a type query or names a parameter in a type predicate.
// Other expressions embedded in type declarations (notably computed property
// names) are runtime value references.
func IsTypeOnlyReference(node *ast.Node) bool {
	for node != nil && (node.Kind == ast.KindIdentifier || node.Kind == ast.KindQualifiedName) {
		node = node.Parent
	}
	return node != nil && (node.Kind == ast.KindTypeQuery || node.Kind == ast.KindTypePredicate)
}

type assignmentReferenceKind uint8

const (
	assignmentReferenceNone assignmentReferenceKind = iota
	assignmentReferenceWriteOnly
	assignmentReferenceReadWrite
)

type assignmentReferenceCache struct {
	memo map[*ast.Node]assignmentReferenceKind
}

func (c *assignmentReferenceCache) record(containers []*ast.Node, hitCache bool, result assignmentReferenceKind) assignmentReferenceKind {
	if c != nil && (len(containers) > 1 || (hitCache && len(containers) > 0)) {
		if c.memo == nil {
			c.memo = make(map[*ast.Node]assignmentReferenceKind, len(containers))
		}
		for _, container := range containers {
			c.memo[container] = result
		}
	}
	return result
}

// classifyAssignmentReference distinguishes write-only references from
// read/write updates, walking upward through transparent wrappers
// (parentheses, non-null, and type assertions) and destructuring containers
// until it reaches the enclosing assignment, update, or for-in/of target.
func classifyAssignmentReference(node *ast.Node, cache *assignmentReferenceCache) assignmentReferenceKind {
	if node == nil || node.Parent == nil {
		return assignmentReferenceNone
	}

	var containerBuf [8]*ast.Node
	containers := containerBuf[:0]
	current := node
	sawSatisfies := false
	assertionLayers := 0
	for current.Parent != nil {
		parent := current.Parent
		switch parent.Kind {
		case ast.KindParenthesizedExpression:
			current = parent
			continue

		case ast.KindNonNullExpression:
			assertionLayers++
			current = parent
			continue

		case ast.KindAsExpression:
			if parent.Expression() != current {
				return cache.record(containers, false, assignmentReferenceNone)
			}
			if !utils.IsJSDocTypeCastWrapper(parent) {
				assertionLayers++
			}
			current = parent
			continue

		case ast.KindTypeAssertionExpression:
			if parent.Expression() != current {
				return cache.record(containers, false, assignmentReferenceNone)
			}
			assertionLayers++
			current = parent
			continue

		case ast.KindSatisfiesExpression:
			if parent.Expression() != current {
				return cache.record(containers, false, assignmentReferenceNone)
			}
			if !utils.IsJSDocTypeCastWrapper(parent) {
				sawSatisfies = true
				assertionLayers++
			}
			current = parent
			continue

		case ast.KindShorthandPropertyAssignment:
			// Only the shorthand binding name itself can be an assignment
			// target; an identifier in `ObjectAssignmentInitializer`
			// (`({ a = def } = obj)`) is a read of the default expression.
			if parent.Name() != current {
				return cache.record(containers, false, assignmentReferenceNone)
			}
			sawSatisfies = false
			assertionLayers = 0
			current = parent
			continue

		case ast.KindPropertyAssignment:
			if parent.Initializer() != current {
				return cache.record(containers, false, assignmentReferenceNone)
			}
			sawSatisfies = false
			assertionLayers = 0
			current = parent
			continue

		case ast.KindArrayLiteralExpression,
			ast.KindObjectLiteralExpression:
			// Once inside an array/object literal, sawSatisfies and
			// assertionLayers reset to (false, 0), so the outcome depends
			// solely on the container node and can be memoized across sibling
			// and nested references.
			if cache != nil {
				if cache.memo != nil {
					if cached, ok := cache.memo[parent]; ok {
						return cache.record(containers, true, cached)
					}
				}
				containers = append(containers, parent)
			}
			sawSatisfies = false
			assertionLayers = 0
			current = parent
			continue

		case ast.KindSpreadElement,
			ast.KindSpreadAssignment:
			sawSatisfies = false
			assertionLayers = 0
			current = parent
			continue

		case ast.KindBinaryExpression:
			bin := parent.AsBinaryExpression()
			if bin == nil || bin.Left != current || !ast.IsAssignmentOperator(bin.OperatorToken.Kind) {
				return cache.record(containers, false, assignmentReferenceNone)
			}
			if bin.OperatorToken.Kind == ast.KindEqualsToken {
				if utils.IsDefaultValueInDestructuringAssignment(parent) {
					sawSatisfies = false
					assertionLayers = 0
					current = parent
					continue
				}
				if sawSatisfies || assertionLayers > 1 {
					return cache.record(containers, false, assignmentReferenceNone)
				}
				return cache.record(containers, false, assignmentReferenceWriteOnly)
			}
			if ast.IsCompoundAssignment(bin.OperatorToken.Kind) {
				return cache.record(containers, false, assignmentReferenceReadWrite)
			}
			return cache.record(containers, false, assignmentReferenceNone)

		case ast.KindPrefixUnaryExpression:
			op := parent.AsPrefixUnaryExpression().Operator
			if op == ast.KindPlusPlusToken || op == ast.KindMinusMinusToken {
				return cache.record(containers, false, assignmentReferenceReadWrite)
			}
			return cache.record(containers, false, assignmentReferenceNone)

		case ast.KindPostfixUnaryExpression:
			op := parent.AsPostfixUnaryExpression().Operator
			if op == ast.KindPlusPlusToken || op == ast.KindMinusMinusToken {
				return cache.record(containers, false, assignmentReferenceReadWrite)
			}
			return cache.record(containers, false, assignmentReferenceNone)

		case ast.KindForInStatement, ast.KindForOfStatement:
			if parent.Initializer() != current {
				return cache.record(containers, false, assignmentReferenceNone)
			}
			return cache.record(containers, false, assignmentReferenceWriteOnly)

		default:
			return cache.record(containers, false, assignmentReferenceNone)
		}
	}
	return cache.record(containers, false, assignmentReferenceNone)
}

// isInsideLoop checks whether node is lexically inside a loop construct (for,
// for-in, for-of, while, do-while) without crossing a function boundary first.
// Mirrors ESLint's astUtils.isInLoop.
func isInsideLoop(node *ast.Node) bool {
	for current := node; current != nil && !ast.IsFunctionLike(current); current = current.Parent {
		if ast.IsIterationStatement(current, false) {
			return true
		}
	}
	return false
}

// isUnusedExpression checks if an expression's result is not consumed.
// Walks up through parentheses and comma expressions to find the ultimate
// consumer. Returns true if the expression ends up in an ExpressionStatement
// (result discarded) or as the left operand of a comma (result discarded).
func isUnusedExpression(node *ast.Node) bool {
	current := node
	for current != nil && current.Parent != nil {
		parent := current.Parent
		if ast.IsExpressionStatement(parent) {
			return true
		}
		if parent.Kind == ast.KindParenthesizedExpression ||
			((parent.Kind == ast.KindAsExpression || parent.Kind == ast.KindSatisfiesExpression) &&
				utils.IsJSDocTypeCastWrapper(parent)) {
			current = parent
			continue
		}
		if parent.Kind == ast.KindBinaryExpression {
			bin := parent.AsBinaryExpression()
			if bin != nil && bin.OperatorToken.Kind == ast.KindCommaToken {
				if bin.Left == current {
					return true
				}
				current = parent
				continue
			}
		}
		return false
	}
	return false
}

// IsForInOfDeclaration checks if a VariableDeclaration is the initializer of a
// for-in/for-of loop (e.g., `for (var name in obj)`).
func IsForInOfDeclaration(node *ast.Node) *ast.Node {
	if node == nil || node.Parent == nil {
		return nil
	}
	declList := node.Parent
	if declList == nil || declList.Kind != ast.KindVariableDeclarationList {
		return nil
	}
	forStmt := declList.Parent
	if forStmt == nil {
		return nil
	}
	if ast.IsForInOrOfStatement(forStmt) {
		return forStmt
	}
	return nil
}
