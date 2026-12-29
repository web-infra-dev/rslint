package utils

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/binder"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
)

// CrossesWithScope reports whether a with object can intercept the lookup
// of an identifier before it reaches its lexical binding. The object expression
// runs outside that with environment, and inner lexical bindings take priority.
func CrossesWithScope(identifier *ast.Node, binding *ast.Symbol) bool {
	if identifier.Flags&ast.NodeFlagsInWithStatement == 0 {
		return false
	}
	for child := identifier; child.Parent != nil; child = child.Parent {
		scope := child.Parent
		if ast.IsWithStatement(scope) && scope.AsWithStatement().Statement == child {
			return true
		}
		if binding != nil && scope.Locals() != nil && scope.Locals().Get(identifier.Text()) == binding {
			return false
		}
	}
	return false
}

// IsNameShadowedBetween walks from `node` up to (but not including) `boundary`,
// returning true if any intermediate scope introduces a binding for `name`.
//
// Scopes examined:
//   - Function-like parameter lists (covers all 7 function-like kinds).
//   - Function expression names and hoisted `var` declarations in nested function bodies.
//   - Class static blocks and namespace/module blocks (including hoisted `var`).
//   - Block-scoped declarations (let/const/using/await using/function/class/enum/namespace inside a Block or CaseBlock).
//   - Catch-clause variable bindings (including destructured patterns).
//   - For-statement `let`/`const`/`using`/`await using` init (scoped to the loop).
//   - For-in / for-of `let`/`const`/`using`/`await using` init (scoped to the loop).
//   - Class declaration/expression names (scoped to the class body).
//   - Enum declaration names.
//
// Hoisted `var` declarations inside blocks, switch cases, or loop initializers
// belong to the enclosing function/static-block/module/file variable environment
// rather than to the block itself, so they do not shadow a binding at `boundary`
// unless a nested variable environment sits between `node` and `boundary`.
//
// Use this when a rule tracks a specific declaration (e.g. a parameter, class,
// or function name) and needs to ignore references that were shadowed before
// they reached the declaration site. For scope walks that should also examine
// the SourceFile or module boundary, use `IsShadowed` instead.
func IsNameShadowedBetween(node *ast.Node, boundary *ast.Node, name string) bool {
	if node == nil {
		return false
	}
	prevChild := node
	inParameterDecorator := false
	crossedScope := false
	for current := node.Parent; current != nil && current != boundary; current = current.Parent {
		if current.Kind == ast.KindParameter {
			inParameterDecorator = prevChild.Kind == ast.KindDecorator
		}
		if ast.IsFunctionLikeDeclaration(current) {
			if !escapesFunctionScope(current, prevChild, inParameterDecorator, crossedScope) {
				if !isDirectTypeParameterOf(current, prevChild) && HasShadowingParameter(current, name) {
					return true
				}
				if current.Kind == ast.KindFunctionDeclaration || current.Kind == ast.KindFunctionExpression {
					if n := current.Name(); n != nil && n.Kind == ast.KindIdentifier && n.Text() == name {
						return true
					}
				}
				// Body-level `var` declarations are scoped to the function body
				// alone — not to parameters, return type annotations, or type
				// parameter constraints/defaults.
				if body := current.Body(); body != nil && prevChild == body && HasHoistedVarDeclaration(body, name) {
					return true
				}
			}
		}
		switch current.Kind {
		case ast.KindBlock:
			if hasBlockScopedShadowingDeclaration(current, name) {
				return true
			}
		case ast.KindModuleBlock:
			if block := current.AsModuleBlock(); block != nil && block.Statements != nil &&
				HasLocalDeclarationInStatements(block.Statements.Nodes, name) {
				return true
			}
			if HasHoistedVarDeclaration(current, name) || hasHoistedFunctionDeclaration(current, name) {
				return true
			}
		case ast.KindClassStaticBlockDeclaration:
			if body := current.AsClassStaticBlockDeclaration().Body; body != nil && HasHoistedVarDeclaration(body, name) {
				return true
			}
		case ast.KindCaseBlock:
			if hasBlockScopedShadowingDeclarationInCaseBlock(current, name) {
				return true
			}
		case ast.KindCatchClause:
			cc := current.AsCatchClause()
			if cc != nil && cc.VariableDeclaration != nil {
				vd := cc.VariableDeclaration.AsVariableDeclaration()
				if vd != nil && vd.Name() != nil && HasNameInBindingPattern(vd.Name(), name) {
					return true
				}
			}
		case ast.KindForStatement:
			forStmt := current.AsForStatement()
			if forStmt != nil && isBlockScopedForInitializer(forStmt.Initializer) &&
				HasVarDeclListWithName(forStmt.Initializer, name) {
				return true
			}
		case ast.KindForInStatement, ast.KindForOfStatement:
			stmt := current.AsForInOrOfStatement()
			if stmt != nil && isBlockScopedForInitializer(stmt.Initializer) &&
				HasVarDeclListWithName(stmt.Initializer, name) {
				return true
			}
		case ast.KindClassDeclaration, ast.KindClassExpression, ast.KindEnumDeclaration:
			if current.Kind == ast.KindClassExpression && escapesClassScope(prevChild, crossedScope) {
				break
			}
			if n := current.Name(); n != nil && n.Kind == ast.KindIdentifier && n.Text() == name {
				return true
			}
		}
		if ast.IsFunctionLikeDeclaration(current) || ast.IsClassLike(current) {
			crossedScope = true
		}
		prevChild = current
	}
	return false
}

// GetReferenceSymbol returns the variable symbol for the given identifier.
// When the identifier is a shorthand property name or a local export specifier
// name, it returns the local value-binding symbol rather than the property or
// export symbol that `GetSymbolAtLocation` would otherwise produce.
func GetReferenceSymbol(node *ast.Node, typeChecker *checker.Checker) *ast.Symbol {
	if node == nil || typeChecker == nil {
		return nil
	}
	parent := node.Parent
	if parent != nil && parent.Kind == ast.KindShorthandPropertyAssignment {
		shorthand := parent.AsShorthandPropertyAssignment()
		if shorthand != nil && shorthand.Name() == node {
			// GetSymbolAtLocation on a shorthand name always returns the
			// property symbol, even when the value binding ({x} referencing
			// an undeclared x) doesn't exist, so it cannot substitute here.
			return typeChecker.GetShorthandAssignmentValueSymbol(parent)
		}
	}
	if parent != nil && parent.Kind == ast.KindExportSpecifier &&
		!ast.IsTypeOnlyImportOrExportDeclaration(parent) &&
		!IsReExportSpecifier(parent) {
		spec := parent.AsExportSpecifier()
		isLocalName := spec != nil &&
			((spec.PropertyName != nil && spec.PropertyName == node) ||
				(spec.PropertyName == nil && spec.Name() == node))
		if isLocalName {
			if symbol := typeChecker.GetExportSpecifierLocalTargetSymbol(parent); symbol != nil {
				return symbol
			}
		}
	}
	return typeChecker.GetSymbolAtLocation(node)
}

// GetConstVariableInitializer returns the initializer of the single const
// variable declaration referenced by node. Destructured bindings resolve to
// their enclosing VariableDeclaration, matching ESLint scope definitions.
// Parentheses around the reference are transparent; TS assertion wrappers are
// intentionally not. When typeChecker is nil, binder-owned Locals tables are
// used as a best-effort lexical fallback for already-bound source files.
// References with no symbol, multiple declarations, non-variable
// declarations, or let/var declarations return nil.
func GetConstVariableInitializer(node *ast.Node, typeChecker *checker.Checker) *ast.Node {
	node = ast.SkipParentheses(node)
	if node == nil || !ast.IsIdentifier(node) {
		return nil
	}

	var symbol *ast.Symbol
	if typeChecker != nil {
		symbol = GetReferenceSymbol(node, typeChecker)
	} else {
		name := node.AsIdentifier().Text
		for current := node.Parent; current != nil; current = current.Parent {
			if current.Kind == ast.KindFunctionExpression ||
				current.Kind == ast.KindClassExpression {
				if expressionName := current.Name(); expressionName != nil &&
					ast.IsIdentifier(expressionName) &&
					expressionName.AsIdentifier().Text == name {
					// Named function/class expressions bind their name only
					// inside the expression. The binder stores that binding
					// separately from the ordinary Locals table, so stop
					// before an outer declaration with the same name wins.
					return nil
				}
			}
			if !ast.IsLocalsContainer(current) {
				continue
			}
			if local := ast.GetLocals(current).Get(name); local != nil {
				symbol = local
				break
			}
		}
	}
	if symbol == nil || len(symbol.Declarations()) != 1 {
		return nil
	}

	declaration := symbol.Declarations()[0]
	if ast.IsBindingElement(declaration) {
		declaration = EnclosingVariableDeclarationOfBindingElement(declaration)
	}
	if declaration == nil || !ast.IsVariableDeclaration(declaration) ||
		!ast.IsVarConst(declaration) {
		return nil
	}
	return declaration.AsVariableDeclaration().Initializer
}

// isDirectParameterOf reports whether child is one of fn's own Parameter
// nodes (not merely nested somewhere inside the parameter list).
func isDirectParameterOf(fn *ast.Node, child *ast.Node) bool {
	for _, param := range fn.Parameters() {
		if param == child {
			return true
		}
	}
	return false
}

// isDirectTypeParameterOf reports whether child is one of fn's own
// TypeParameter nodes (e.g. `<T extends typeof x>`), where fn's runtime
// parameters and body declarations are not in scope.
func isDirectTypeParameterOf(fn *ast.Node, child *ast.Node) bool {
	for _, tp := range fn.TypeParameters() {
		if tp == child {
			return true
		}
	}
	return false
}

type scopeManagerShadowKey struct {
	node *ast.Node
	name string
}

// ScopeManagerShadowCache reuses declaration-set answers while a rule models
// typescript-eslint scope-manager boundaries for many references in one file.
// The zero value is ready to use.
type ScopeManagerShadowCache struct {
	typeParameters   map[scopeManagerShadowKey]bool
	parameters       map[scopeManagerShadowKey]bool
	bodyDeclarations map[scopeManagerShadowKey]bool
}

func cachedScopeManagerAnswer(cache *map[scopeManagerShadowKey]bool, key scopeManagerShadowKey, compute func() bool) bool {
	if *cache == nil {
		*cache = make(map[scopeManagerShadowKey]bool)
	} else if result, ok := (*cache)[key]; ok {
		return result
	}
	result := compute()
	(*cache)[key] = result
	return result
}

func (cache *ScopeManagerShadowCache) hasTypeParameter(scope *ast.Node, name string) bool {
	if cache == nil {
		return hasScopeManagerTypeParameter(scope, name)
	}
	return cachedScopeManagerAnswer(&cache.typeParameters, scopeManagerShadowKey{node: scope, name: name}, func() bool {
		return hasScopeManagerTypeParameter(scope, name)
	})
}

func hasScopeManagerTypeParameter(scope *ast.Node, name string) bool {
	for _, typeParameter := range scope.TypeParameters() {
		// TypeScript creates synthetic type parameters from JSDoc @template
		// tags and attaches them to the host declaration. They remain comments
		// rather than scope variables in ESTree and scope-manager.
		if typeParameter != nil && typeParameter.Flags&ast.NodeFlagsReparsed == 0 &&
			typeParameter.Name() != nil && typeParameter.Name().Text() == name {
			return true
		}
	}
	return false
}

func (cache *ScopeManagerShadowCache) hasParameter(fn *ast.Node, name string) bool {
	if cache == nil {
		return hasScopeManagerParameter(fn, name)
	}
	return cachedScopeManagerAnswer(&cache.parameters, scopeManagerShadowKey{node: fn, name: name}, func() bool {
		return hasScopeManagerParameter(fn, name)
	})
}

func hasScopeManagerParameter(fn *ast.Node, name string) bool {
	for _, parameter := range fn.Parameters() {
		if parameter != nil && parameter.Name() != nil && HasNameInBindingPattern(parameter.Name(), name) {
			return true
		}
	}
	return false
}

func (cache *ScopeManagerShadowCache) hasBodyDeclaration(body *ast.Node, name string) bool {
	if cache == nil {
		return hasFunctionScopeDeclaration(body, name) || HasHoistedVarDeclaration(body, name)
	}
	return cachedScopeManagerAnswer(&cache.bodyDeclarations, scopeManagerShadowKey{node: body, name: name}, func() bool {
		return hasFunctionScopeDeclaration(body, name) || HasHoistedVarDeclaration(body, name)
	})
}

// HasEnclosingTypeParameter reports whether any enclosing function-like or
// class declaration declares a type parameter called name. scope-manager keeps
// class type parameters in the lexical scope chain of static members, while
// TypeScript's own resolver deliberately hides them there, so rules that model
// scope-manager variables need this on top of a resolver-based lookup.
func HasEnclosingTypeParameter(node *ast.Node, name string) bool {
	// A one-shot package lookup cannot reuse a cache, so keep this path free of
	// cache-map allocations. Rules with repeated queries should own a cache.
	return (*ScopeManagerShadowCache)(nil).HasEnclosingTypeParameter(node, name)
}

// HasEnclosingTypeParameter is the cached form of the package-level helper.
func (cache *ScopeManagerShadowCache) HasEnclosingTypeParameter(node *ast.Node, name string) bool {
	prevChild := node
	inParameterDecorator := false
	crossedScope := false
	for current := node.Parent; current != nil; current = current.Parent {
		if current.Kind == ast.KindParameter {
			inParameterDecorator = prevChild.Kind == ast.KindDecorator
		}
		isFunctionLike := ast.IsFunctionLikeDeclaration(current)
		isClassLike := ast.IsClassLike(current)
		entersFunctionScope := isFunctionLike &&
			!escapesFunctionScope(current, prevChild, inParameterDecorator, crossedScope)
		entersClassScope := isClassLike && !escapesClassScope(prevChild, crossedScope)
		if (entersFunctionScope || entersClassScope) && cache.hasTypeParameter(current, name) {
			return true
		}
		if entersFunctionScope || entersClassScope {
			crossedScope = true
		}
		prevChild = current
	}
	return false
}

// HasEnclosingParameter reports whether scope-manager exposes an enclosing
// function-like declaration's parameter called name at node. This is needed
// in addition to binder-backed resolution for references directly inside a
// parameter decorator: scope-manager gives the decorator the decorated
// function's scope, while TypeScript resolves the decorator in the enclosing
// class scope. A scope created inside the decorator drops the function scope
// from the chain, just as it does for type parameters and body declarations.
func HasEnclosingParameter(node *ast.Node, name string) bool {
	// A one-shot package lookup cannot reuse a cache, so keep this path free of
	// cache-map allocations. Rules with repeated queries should own a cache.
	return (*ScopeManagerShadowCache)(nil).HasEnclosingParameter(node, name)
}

// HasEnclosingParameter is the cached form of the package-level helper.
func (cache *ScopeManagerShadowCache) HasEnclosingParameter(node *ast.Node, name string) bool {
	prevChild := node
	inParameterDecorator := false
	crossedScope := false
	for current := node.Parent; current != nil; current = current.Parent {
		if current.Kind == ast.KindParameter {
			inParameterDecorator = prevChild.Kind == ast.KindDecorator
		}
		isFunctionLike := ast.IsFunctionLikeDeclaration(current)
		isClassLike := ast.IsClassLike(current)
		entersFunctionScope := isFunctionLike &&
			!escapesFunctionScope(current, prevChild, inParameterDecorator, crossedScope)
		entersClassScope := isClassLike && !escapesClassScope(prevChild, crossedScope)
		if entersFunctionScope && inParameterDecorator && isDirectParameterOf(current, prevChild) && cache.hasParameter(current, name) {
			return true
		}
		if entersFunctionScope || entersClassScope {
			crossedScope = true
		}
		prevChild = current
	}
	return false
}

// HasEnclosingClassExpressionName reports whether scope-manager exposes an
// enclosing class expression's own name at node. A reference sitting directly
// in the class's decorator acquires the class scope, while a scope created
// inside that decorator is parented outside the class and cannot see the name.
func HasEnclosingClassExpressionName(node *ast.Node, name string) bool {
	prevChild := node
	crossedScope := false
	for current := node.Parent; current != nil; current = current.Parent {
		isFunctionLike := ast.IsFunctionLikeDeclaration(current)
		isClassLike := ast.IsClassLike(current)
		entersFunctionScope := isFunctionLike &&
			!escapesFunctionScope(current, prevChild, false, crossedScope)
		entersClassScope := isClassLike && !escapesClassScope(prevChild, crossedScope)
		if current.Kind == ast.KindClassExpression && entersClassScope {
			if className := current.Name(); className != nil && className.Kind == ast.KindIdentifier && className.Text() == name {
				return true
			}
		}
		if entersFunctionScope || entersClassScope {
			crossedScope = true
		}
		prevChild = current
	}
	return false
}

// escapesFunctionScope reports whether a reference that reached fn through
// prevChild is out of fn's own scope, so none of fn's bindings — parameters,
// type parameters, function name, body declarations — reach it.
//
// Two member positions do that. A decorator or a computed property name of fn
// belongs to the enclosing class or object literal: ESTree keeps both on the
// member rather than on the function expression that carries the type
// parameters, the parameters, and the body, so scope-manager evaluates them in
// the enclosing scope. And a function or class nested inside one of fn's
// parameter decorators gets its scope attached to the enclosing class rather
// than to the decorated function; a reference sitting directly in the
// decorator, with no scope in between, still acquires fn's scope.
func escapesFunctionScope(fn *ast.Node, prevChild *ast.Node, inParameterDecorator bool, crossedScope bool) bool {
	if prevChild == nil || !ast.IsFunctionLikeDeclaration(fn) {
		return false
	}
	if prevChild.Kind == ast.KindDecorator || prevChild == fn.Name() {
		return true
	}
	return inParameterDecorator && crossedScope && isDirectParameterOf(fn, prevChild)
}

// escapesClassScope reports whether a reference that reached a class through
// prevChild is out of the class's own scope, so neither its type parameters
// nor a class expression's own name reach it.
//
// A class's decorators are evaluated in the scope holding the class. ESTree
// keeps them on the class node, so a reference sitting directly in one, with
// no scope in between, still acquires the class scope, but scope-manager
// parents a scope created inside a decorator to the scope holding the class,
// leaving the class itself out of the chain.
func escapesClassScope(prevChild *ast.Node, crossedScope bool) bool {
	return prevChild != nil && prevChild.Kind == ast.KindDecorator && crossedScope
}

// IsShadowedFromParameterInitializer reports whether name is declared by the
// body of a function whose parameter list lexically contains node.
//
// It exists because IsShadowed answers with runtime lexical semantics, where
// the parameter environment is a *parent* of the body's variable environment,
// so a body declaration doesn't shadow a default value. scope-manager instead
// keeps parameter initializers and body declarations in one function scope, so
// `getVariableByName` finds the body's binding from a default value. Rules that
// model scope-manager variables need this on top of IsShadowed.
//
// Only the declarations scope-manager puts in that function scope count: vars
// hoisted from any depth, lexical declarations at the top level of the body,
// and function declarations with no block to hold them. A `let` in a nested
// block stays in that block's scope.
//
// A parameter decorator counts the same way while the reference sits directly
// in it, but scope-manager attaches any scope created *inside* a parameter
// decorator to the enclosing class rather than to the decorated function, so
// once an arrow, function, or class body intervenes the decorated function's
// scope is out of the chain entirely.
func IsShadowedFromParameterInitializer(node *ast.Node, name string) bool {
	// A one-shot package lookup cannot reuse a cache, so keep this path free of
	// cache-map allocations. Rules with repeated queries should own a cache.
	return (*ScopeManagerShadowCache)(nil).IsShadowedFromParameterInitializer(node, name)
}

// IsShadowedFromParameterInitializer is the cached form of the package-level
// helper.
func (cache *ScopeManagerShadowCache) IsShadowedFromParameterInitializer(node *ast.Node, name string) bool {
	prevChild := node
	inParameterDecorator := false
	crossedScope := false
	for current := node.Parent; current != nil; current = current.Parent {
		if current.Kind == ast.KindParameter {
			inParameterDecorator = prevChild.Kind == ast.KindDecorator
		}
		isFunctionLike := ast.IsFunctionLikeDeclaration(current)
		isClassLike := ast.IsClassLike(current)
		entersFunctionScope := isFunctionLike &&
			!escapesFunctionScope(current, prevChild, inParameterDecorator, crossedScope)
		entersClassScope := isClassLike && !escapesClassScope(prevChild, crossedScope)
		if entersFunctionScope && isDirectParameterOf(current, prevChild) {
			if body := current.Body(); body != nil && cache.hasBodyDeclaration(body, name) {
				return true
			}
		}
		if entersFunctionScope || entersClassScope {
			crossedScope = true
		}
		prevChild = current
	}
	return false
}

// hasHoistedFunctionDeclaration reports whether container — a source file,
// function body, block, namespace body, or switch case block — declares a
// function named name in its own scope, including through a construct that
// creates no scope to hold it: the branch of an `if`, the body of a label, or
// the unbraced body of a loop. The declaration is defined in the innermost
// scope that already exists at its position, which is container's. A `for`
// with a `let`/`const` initializer does create a scope of its own, and a
// brace-delimited body keeps the declaration to itself.
func hasHoistedFunctionDeclaration(container *ast.Node, name string) bool {
	if container == nil {
		return false
	}
	switch container.Kind {
	case ast.KindSourceFile:
		sourceFile := container.AsSourceFile()
		return sourceFile != nil && sourceFile.Statements != nil &&
			hasHoistedFunctionDeclarationInStatements(sourceFile.Statements.Nodes, name)

	case ast.KindBlock:
		block := container.AsBlock()
		return block != nil && block.Statements != nil &&
			hasHoistedFunctionDeclarationInStatements(block.Statements.Nodes, name)

	case ast.KindModuleBlock:
		moduleBlock := container.AsModuleBlock()
		return moduleBlock != nil && moduleBlock.Statements != nil &&
			hasHoistedFunctionDeclarationInStatements(moduleBlock.Statements.Nodes, name)

	case ast.KindCaseBlock:
		caseBlock := container.AsCaseBlock()
		if caseBlock == nil || caseBlock.Clauses == nil {
			return false
		}
		for _, clause := range caseBlock.Clauses.Nodes {
			if clause == nil {
				continue
			}
			clauseData := clause.CaseOrDefaultClauseData()
			if clauseData == nil || clauseData.Statements == nil {
				continue
			}
			if hasHoistedFunctionDeclarationInStatements(clauseData.Statements.Nodes, name) {
				return true
			}
		}
	}
	return false
}

func hasHoistedFunctionDeclarationInStatements(statements []*ast.Node, name string) bool {
	for _, stmt := range statements {
		if hasHoistedFunctionDeclarationInStatement(stmt, name) {
			return true
		}
	}
	return false
}

func hasHoistedFunctionDeclarationInStatement(stmt *ast.Node, name string) bool {
	if stmt == nil {
		return false
	}
	switch stmt.Kind {
	case ast.KindFunctionDeclaration:
		if n := stmt.Name(); n != nil && n.Kind == ast.KindIdentifier && n.Text() == name {
			return true
		}

	case ast.KindIfStatement:
		ifStmt := stmt.AsIfStatement()
		if ifStmt == nil {
			return false
		}
		return hasHoistedFunctionDeclarationInStatement(ifStmt.ThenStatement, name) ||
			hasHoistedFunctionDeclarationInStatement(ifStmt.ElseStatement, name)

	case ast.KindLabeledStatement:
		labeled := stmt.AsLabeledStatement()
		return labeled != nil && hasHoistedFunctionDeclarationInStatement(labeled.Statement, name)

	case ast.KindWhileStatement:
		while := stmt.AsWhileStatement()
		return while != nil && hasHoistedFunctionDeclarationInStatement(while.Statement, name)

	case ast.KindDoStatement:
		do := stmt.AsDoStatement()
		return do != nil && hasHoistedFunctionDeclarationInStatement(do.Statement, name)

	case ast.KindForStatement:
		forStmt := stmt.AsForStatement()
		if forStmt == nil || isBlockScopedForInitializer(forStmt.Initializer) {
			return false
		}
		return hasHoistedFunctionDeclarationInStatement(forStmt.Statement, name)

	case ast.KindForInStatement, ast.KindForOfStatement:
		forInOrOf := stmt.AsForInOrOfStatement()
		if forInOrOf == nil || isBlockScopedForInitializer(forInOrOf.Initializer) {
			return false
		}
		return hasHoistedFunctionDeclarationInStatement(forInOrOf.Statement, name)
	}
	return false
}

// isBlockScopedForInitializer reports whether a loop initializer declares
// `let`/`const`, which gives the loop a scope of its own.
func isBlockScopedForInitializer(initializer *ast.Node) bool {
	return initializer != nil && initializer.Kind == ast.KindVariableDeclarationList &&
		!IsVarKeyword(initializer)
}

// hasFunctionScopeDeclaration reports whether a function body declares name in
// any space scope-manager gives a function-scope variable: every value
// declaration HasLocalDeclarationInStatements recognizes at the top level, the
// function declarations hasHoistedFunctionDeclaration reaches through
// scope-less constructs, plus the TypeScript type-space declarations that
// exist as variables only in scope-manager's model.
func hasFunctionScopeDeclaration(body *ast.Node, name string) bool {
	if body == nil || body.Kind != ast.KindBlock {
		return false
	}
	block := body.AsBlock()
	if block == nil || block.Statements == nil {
		return false
	}
	if HasLocalDeclarationInStatements(block.Statements.Nodes, name) ||
		hasHoistedFunctionDeclarationInStatements(block.Statements.Nodes, name) {
		return true
	}
	for _, stmt := range block.Statements.Nodes {
		if stmt == nil {
			continue
		}
		switch stmt.Kind {
		case ast.KindTypeAliasDeclaration, ast.KindInterfaceDeclaration:
			if n := stmt.Name(); n != nil && n.Kind == ast.KindIdentifier && n.Text() == name {
				return true
			}
		}
	}
	return false
}

// IsShadowed checks whether the given identifier name is shadowed by a local
// declaration at the usage site. It walks from node up to the SourceFile,
// checking every scope boundary for variable/function/class/enum/import
// declarations, namespace bodies, function parameters, catch variables, and
// hoisted var and function declarations.
func IsShadowed(node *ast.Node, name string) bool {
	return isShadowed(node, name, nil)
}

// BoundContainerMayHaveBinding reports whether a bound binder container
// (SourceFile, ModuleDeclaration, FunctionLike, ClassStaticBlockDeclaration,
// Block, CaseBlock, etc.) has a symbol table entry that could correspond to a
// local declaration named name.
//
// Callers may use a false return to skip an AST scan only when the enclosing
// SourceFile is bound with no parse diagnostics. On any hit (or nil container),
// callers must fall back to the exact AST scan so JSDoc-synthesized symbols,
// type-only declarations, re-exports, or merged namespaces do not alter results.
func BoundContainerMayHaveBinding(container *ast.Node, name string) bool {
	if container == nil {
		return true
	}
	if locals := container.Locals(); locals != nil {
		if locals.Get(name) != nil {
			return true
		}
		if name == "global" && locals.Get(ast.InternalSymbolNameGlobal) != nil {
			return true
		}
	}
	if container.Kind == ast.KindSourceFile || container.Kind == ast.KindModuleDeclaration {
		if sym := container.Symbol(); sym != nil {
			if exports := sym.Exports(); exports != nil {
				if exports.Get(name) != nil {
					return true
				}
				if defSym := exports.Get(ast.InternalSymbolNameDefault); defSym != nil {
					if local := binder.GetLocalSymbolForExportDefault(defSym); local != nil && local.Name() == name {
						return true
					}
				}
			}
		}
	}
	return false
}

// SourceFileMayHaveShadowingBinding conservatively reports whether any scope
// anywhere in sf may introduce a local shadowing binding for name.
//
// When it returns false, utils.IsShadowed(node, name) is guaranteed to be false
// for every node in sf, allowing callers with repeated references in deep
// expression trees to avoid redundant parent climbs. On parse diagnostics,
// unbound files, or any candidate container/expression binding, it returns true
// so callers fall back to exact utils.IsShadowed(node, name).
func SourceFileMayHaveShadowingBinding(sf *ast.SourceFile, name string) bool {
	if sf == nil || !sf.IsBound() || len(sf.Diagnostics()) != 0 {
		return true
	}
	for container := sf.AsNode(); container != nil; {
		data := container.LocalsContainerData()
		if data == nil {
			return true
		}
		if BoundContainerMayHaveBinding(container, name) {
			return true
		}
		if container.Kind == ast.KindFunctionExpression {
			if n := container.Name(); n != nil && n.Kind == ast.KindIdentifier && n.AsIdentifier().Text == name {
				return true
			}
		}
		container = data.NextContainer
	}
	if classExprs := getNamedClassExprNames(sf); classExprs != nil {
		if _, ok := classExprs[name]; ok {
			return true
		}
	}
	return false
}

type namedClassExprNames map[string]struct{}

var namedClassExprNamesKey = ast.NewSourceFileDataKey[namedClassExprNames]()

func getNamedClassExprNames(sf *ast.SourceFile) namedClassExprNames {
	if sf == nil {
		return nil
	}
	return sf.GetOrComputeData(namedClassExprNamesKey, computeNamedClassExprNames)
}

func computeNamedClassExprNames(sf *ast.SourceFile) namedClassExprNames {
	if sf == nil || !SourceFileMayHaveIdentifier(sf, "class") {
		return nil
	}
	var names namedClassExprNames
	var walk ast.Visitor
	walk = func(node *ast.Node) bool {
		if node.Kind == ast.KindClassExpression {
			if n := node.Name(); n != nil && n.Kind == ast.KindIdentifier {
				if names == nil {
					names = make(namedClassExprNames, 1)
				}
				names[n.AsIdentifier().Text] = struct{}{}
			}
		}
		node.ForEachChild(walk)
		return false
	}
	walk(sf.AsNode())
	return names
}

// enclosingVarContainer returns the nearest enclosing binder variable-environment
// container (FunctionLike, ClassStaticBlockDeclaration, ModuleDeclaration, or
// SourceFile) for node, or nil if a non-locals container intervenes.
func enclosingVarContainer(node *ast.Node) *ast.Node {
	for cur := node.Parent; cur != nil; cur = cur.Parent {
		switch cur.Kind {
		case ast.KindSourceFile, ast.KindModuleDeclaration, ast.KindClassStaticBlockDeclaration:
			return cur
		case ast.KindClassDeclaration, ast.KindClassExpression, ast.KindEnumDeclaration,
			ast.KindInterfaceDeclaration, ast.KindObjectLiteralExpression, ast.KindTypeLiteral,
			ast.KindJsxAttributes:
			return nil
		default:
			if ast.IsFunctionLike(cur) {
				return cur
			}
		}
	}
	return nil
}

// forLoopHoistedFuncs records the sole binder/hoisting divergence once per
// bound SourceFile: when a non-block-scoped for/for-in/for-of loop wraps an
// unbraced FunctionDeclaration (directly or through if/label/while/do/for),
// tsgo binds that function into the loop's Locals table rather than the
// enclosing container's Locals table. For the overwhelming majority of files
// with no such construct, the cached entry is nil so every IsShadowed miss
// stays O(1) without rescanning statements.
type forLoopHoistedFuncs map[*ast.Node]map[string]struct{}

var forLoopHoistedFuncsKey = ast.NewSourceFileDataKey[forLoopHoistedFuncs]()

func getForLoopHoistedFuncs(sf *ast.SourceFile) forLoopHoistedFuncs {
	if sf == nil {
		return nil
	}
	return sf.GetOrComputeData(forLoopHoistedFuncsKey, computeForLoopHoistedFuncs)
}

func (idx forLoopHoistedFuncs) has(container *ast.Node, name string) bool {
	if idx == nil {
		return false
	}
	names := idx[container]
	if names == nil {
		return false
	}
	_, ok := names[name]
	return ok
}

func computeForLoopHoistedFuncs(sf *ast.SourceFile) forLoopHoistedFuncs {
	if sf == nil || sf.Statements == nil {
		return nil
	}
	if !SourceFileMayHaveIdentifier(sf, "for") || !SourceFileMayHaveIdentifier(sf, "function") {
		return nil
	}

	var index forLoopHoistedFuncs
	record := func(container *ast.Node, name string) {
		if index == nil {
			index = make(forLoopHoistedFuncs)
		}
		names := index[container]
		if names == nil {
			names = make(map[string]struct{})
			index[container] = names
		}
		names[name] = struct{}{}
	}

	var collectFromStatement func(container *ast.Node, stmt *ast.Node, inForLoop bool)
	collectFromStatement = func(container *ast.Node, stmt *ast.Node, inForLoop bool) {
		if stmt == nil {
			return
		}
		switch stmt.Kind {
		case ast.KindFunctionDeclaration:
			if inForLoop {
				if n := stmt.Name(); n != nil && n.Kind == ast.KindIdentifier {
					record(container, n.AsIdentifier().Text)
				}
			}
		case ast.KindForStatement:
			forStmt := stmt.AsForStatement()
			if forStmt == nil || forStmt.Statement == nil || forStmt.Statement.Kind == ast.KindBlock ||
				isBlockScopedForInitializer(forStmt.Initializer) {
				return
			}
			collectFromStatement(container, forStmt.Statement, true)
		case ast.KindForInStatement, ast.KindForOfStatement:
			forInOrOf := stmt.AsForInOrOfStatement()
			if forInOrOf == nil || forInOrOf.Statement == nil || forInOrOf.Statement.Kind == ast.KindBlock ||
				isBlockScopedForInitializer(forInOrOf.Initializer) {
				return
			}
			collectFromStatement(container, forInOrOf.Statement, true)
		case ast.KindIfStatement:
			ifStmt := stmt.AsIfStatement()
			if ifStmt == nil {
				return
			}
			if ifStmt.ThenStatement != nil && ifStmt.ThenStatement.Kind != ast.KindBlock {
				collectFromStatement(container, ifStmt.ThenStatement, inForLoop)
			}
			if ifStmt.ElseStatement != nil && ifStmt.ElseStatement.Kind != ast.KindBlock {
				collectFromStatement(container, ifStmt.ElseStatement, inForLoop)
			}
		case ast.KindLabeledStatement:
			labeled := stmt.AsLabeledStatement()
			if labeled != nil && labeled.Statement != nil && labeled.Statement.Kind != ast.KindBlock {
				collectFromStatement(container, labeled.Statement, inForLoop)
			}
		case ast.KindWhileStatement:
			whileStmt := stmt.AsWhileStatement()
			if whileStmt != nil && whileStmt.Statement != nil && whileStmt.Statement.Kind != ast.KindBlock {
				collectFromStatement(container, whileStmt.Statement, inForLoop)
			}
		case ast.KindDoStatement:
			doStmt := stmt.AsDoStatement()
			if doStmt != nil && doStmt.Statement != nil && doStmt.Statement.Kind != ast.KindBlock {
				collectFromStatement(container, doStmt.Statement, inForLoop)
			}
		}
	}

	collectStatements := func(container *ast.Node, statements []*ast.Node) {
		for _, stmt := range statements {
			if stmt == nil {
				continue
			}
			switch stmt.Kind {
			case ast.KindForStatement, ast.KindForInStatement, ast.KindForOfStatement,
				ast.KindIfStatement, ast.KindLabeledStatement, ast.KindWhileStatement, ast.KindDoStatement:
				collectFromStatement(container, stmt, false)
			}
		}
	}

	var walk ast.Visitor
	walk = func(node *ast.Node) bool {
		switch node.Kind {
		case ast.KindSourceFile:
			if s := node.AsSourceFile(); s != nil && s.Statements != nil {
				collectStatements(node, s.Statements.Nodes)
			}
		case ast.KindBlock:
			if b := node.AsBlock(); b != nil && b.Statements != nil {
				collectStatements(node, b.Statements.Nodes)
			}
		case ast.KindModuleBlock:
			if mb := node.AsModuleBlock(); mb != nil && mb.Statements != nil {
				collectStatements(node, mb.Statements.Nodes)
			}
		case ast.KindCaseBlock:
			if cb := node.AsCaseBlock(); cb != nil && cb.Clauses != nil {
				for _, clause := range cb.Clauses.Nodes {
					if clause == nil {
						continue
					}
					if cd := clause.CaseOrDefaultClauseData(); cd != nil && cd.Statements != nil {
						collectStatements(node, cd.Statements.Nodes)
					}
				}
			}
		}
		node.ForEachChild(walk)
		return false
	}
	walk(sf.AsNode())
	return index
}

// Local scans can be shared across siblings without caching entry-dependent traversal state.
func isShadowed(node *ast.Node, name string, scans *shadowScanCache) bool {
	if node == nil {
		return false
	}
	sf := ast.GetSourceFileOfNode(node)
	bound := sf != nil && sf.IsBound() && len(sf.Diagnostics()) == 0
	var varContainer *ast.Node
	var varContainerChecked bool
	var varContainerMayBind bool
	var forLoopFuncs forLoopHoistedFuncs
	var forLoopFuncsLoaded bool

	prevChild := node
	inParameterDecorator := false
	crossedScope := false
	current := node.Parent
	for current != nil {
		if current.Kind == ast.KindParameter {
			inParameterDecorator = prevChild.Kind == ast.KindDecorator
		}
		switch current.Kind {
		case ast.KindSourceFile:
			if bound {
				mayBind := varContainerMayBind
				if !varContainerChecked || varContainer != current {
					mayBind = BoundContainerMayHaveBinding(current, name)
				}
				if !mayBind {
					if !forLoopFuncsLoaded {
						forLoopFuncs = getForLoopHoistedFuncs(sf)
					}
					return forLoopFuncs.has(current, name)
				}
			}
			return scans.check(current, name, shadowScanFile)

		case ast.KindBlock:
			if bound && current.Locals().Get(name) == nil {
				if !varContainerChecked {
					varContainer = enclosingVarContainer(current)
					varContainerMayBind = BoundContainerMayHaveBinding(varContainer, name)
					varContainerChecked = true
				}
				if !varContainerMayBind {
					if !forLoopFuncsLoaded {
						forLoopFuncs = getForLoopHoistedFuncs(sf)
						forLoopFuncsLoaded = true
					}
					if forLoopFuncs.has(current, name) {
						return true
					}
					break
				}
			}
			if scans.check(current, name, shadowScanBlock) {
				return true
			}

		// A `namespace X {}` / `module X {}` body is a scope of its own: its
		// declarations — including `import X = ...` and `var`, which hoist to
		// the module block rather than out of it — shadow the outer binding
		// for the whole block, while the block itself still nests lexically
		// inside its parent scope.
		case ast.KindModuleBlock:
			if bound && current.Parent != nil && current.Parent.Kind == ast.KindModuleDeclaration {
				mayBind := varContainerMayBind
				if !varContainerChecked || varContainer != current.Parent {
					mayBind = BoundContainerMayHaveBinding(current.Parent, name)
				}
				if !mayBind {
					if !forLoopFuncsLoaded {
						forLoopFuncs = getForLoopHoistedFuncs(sf)
						forLoopFuncsLoaded = true
					}
					if forLoopFuncs.has(current, name) {
						return true
					}
					break
				}
			}
			if scans.check(current, name, shadowScanModuleBlock) {
				return true
			}

		// A class static block is a variable environment of its own: a `var`
		// inside it hoists to the block rather than out of it, so it shadows
		// the outer binding for the whole block. The static block is not a
		// function-like declaration, so the arm below never reaches its body.
		case ast.KindClassStaticBlockDeclaration:
			if bound {
				mayBind := varContainerMayBind
				if !varContainerChecked || varContainer != current {
					mayBind = BoundContainerMayHaveBinding(current, name)
				}
				if !mayBind {
					break
				}
			}
			if body := current.AsClassStaticBlockDeclaration().Body; body != nil &&
				scans.check(body, name, shadowScanHoistedVar) {
				return true
			}

		case ast.KindCaseBlock:
			if bound && current.Locals().Get(name) == nil {
				if !varContainerChecked {
					varContainer = enclosingVarContainer(current)
					varContainerMayBind = BoundContainerMayHaveBinding(varContainer, name)
					varContainerChecked = true
				}
				if !varContainerMayBind {
					if !forLoopFuncsLoaded {
						forLoopFuncs = getForLoopHoistedFuncs(sf)
						forLoopFuncsLoaded = true
					}
					if forLoopFuncs.has(current, name) {
						return true
					}
					break
				}
			}
			if scans.check(current, name, shadowScanCaseBlock) {
				return true
			}

		case ast.KindCatchClause:
			catchClause := current.AsCatchClause()
			if catchClause != nil && catchClause.VariableDeclaration != nil {
				varDecl := catchClause.VariableDeclaration.AsVariableDeclaration()
				if varDecl != nil && varDecl.Name() != nil {
					if HasNameInBindingPattern(varDecl.Name(), name) {
						return true
					}
				}
			}

		// A class declaration's name is declared in the scope holding the
		// class, so it shadows the call from anywhere the class does; a class
		// expression's name is declared in the class scope alone, which a
		// scope created inside the class's own decorator sits outside of.
		case ast.KindClassDeclaration, ast.KindClassExpression:
			if current.Kind == ast.KindClassExpression && escapesClassScope(prevChild, crossedScope) {
				break
			}
			if n := current.Name(); n != nil && n.Kind == ast.KindIdentifier && n.Text() == name {
				return true
			}

		case ast.KindEnumDeclaration:
			if n := current.Name(); n != nil && n.Kind == ast.KindIdentifier && n.Text() == name {
				return true
			}

		case ast.KindForStatement:
			forStmt := current.AsForStatement()
			if forStmt != nil && forStmt.Initializer != nil &&
				forStmt.Initializer.Kind == ast.KindVariableDeclarationList &&
				HasVarDeclListWithName(forStmt.Initializer, name) {
				return true
			}

		case ast.KindForInStatement, ast.KindForOfStatement:
			stmt := current.AsForInOrOfStatement()
			if stmt != nil && stmt.Initializer != nil &&
				stmt.Initializer.Kind == ast.KindVariableDeclarationList &&
				HasVarDeclListWithName(stmt.Initializer, name) {
				return true
			}

		default:
			if ast.IsFunctionLikeDeclaration(current) {
				if escapesFunctionScope(current, prevChild, inParameterDecorator, crossedScope) {
					break
				}
				hasLocal := !bound
				if bound {
					if varContainerChecked && varContainer == current {
						hasLocal = varContainerMayBind
					} else {
						hasLocal = BoundContainerMayHaveBinding(current, name)
					}
				}
				if hasLocal && !isDirectTypeParameterOf(current, prevChild) &&
					scans.check(current, name, shadowScanParameters) {
					return true
				}
				// Function declarations and expressions can shadow via their own name.
				if current.Kind == ast.KindFunctionDeclaration || current.Kind == ast.KindFunctionExpression {
					if n := current.Name(); n != nil && n.Kind == ast.KindIdentifier && n.Text() == name {
						return true
					}
				}
				// Body-level `var` declarations are scoped to the function body
				// alone — not to parameters, return type annotations, or type
				// parameter constraints/defaults.
				if hasLocal {
					if body := current.Body(); body != nil && prevChild == body &&
						scans.check(body, name, shadowScanHoistedVar) {
						return true
					}
				}
			}
		}
		if varContainerChecked && current == varContainer {
			varContainer = nil
			varContainerChecked = false
		}
		if ast.IsFunctionLikeDeclaration(current) || ast.IsClassLike(current) {
			crossedScope = true
		}
		prevChild = current
		current = current.Parent
	}
	return false
}

func sourceFileShadows(sourceFile *ast.Node, name string) bool {
	result := false
	if sf := sourceFile.AsSourceFile(); sf != nil && sf.Statements != nil {
		result = HasLocalDeclarationInStatements(sf.Statements.Nodes, name)
	}
	if !result {
		result = HasHoistedVarDeclaration(sourceFile, name) ||
			hasHoistedFunctionDeclaration(sourceFile, name)
	}
	return result
}

// IsQualifiedNamespaceSegment reports whether a module declaration is one
// segment of a dotted namespace name (`namespace A.B {}`). The parser nests
// one declaration per segment, and ESLint's scope manager creates a variable
// only for a namespace named by a plain identifier, so neither segment of a
// dotted name declares one.
func IsQualifiedNamespaceSegment(declaration *ast.Node) bool {
	if declaration == nil || declaration.Kind != ast.KindModuleDeclaration {
		return false
	}
	if declaration.Parent != nil && declaration.Parent.Kind == ast.KindModuleDeclaration {
		return true
	}
	body := declaration.AsModuleDeclaration().Body
	return body != nil && body.Kind == ast.KindModuleDeclaration
}

// LexicalBlockOfNamespace returns the innermost lexical scope node confining a
// block-nested ModuleDeclaration, or nil if the namespace binds directly in its
// enclosing binder container (SourceFile, function, class static block, or
// outer namespace). TypeScript's binder attaches all ModuleDeclarations to the
// enclosing container's Locals table, whereas ESLint's scope manager keeps a
// block-nested namespace confined to its lexical block.
func LexicalBlockOfNamespace(decl *ast.Node) *ast.Node {
	if decl == nil || decl.Kind != ast.KindModuleDeclaration {
		return nil
	}
	for current := decl.Parent; current != nil; current = current.Parent {
		switch current.Kind {
		case ast.KindSourceFile, ast.KindModuleDeclaration, ast.KindModuleBlock:
			return nil
		case ast.KindBlock:
			if isFunctionOrStaticBlockBody(current) {
				return nil
			}
			return current
		case ast.KindCaseBlock:
			return current
		case ast.KindWithStatement:
			return current.AsWithStatement().Statement
		case ast.KindForStatement, ast.KindForInStatement, ast.KindForOfStatement:
			init := current.Initializer()
			if init != nil && init.Kind == ast.KindVariableDeclarationList && init.Flags&ast.NodeFlagsBlockScoped != 0 {
				return current
			}
		default:
			if ast.IsFunctionLikeOrClassStaticBlockDeclaration(current) {
				return nil
			}
		}
	}
	return nil
}

func isFunctionOrStaticBlockBody(block *ast.Node) bool {
	if block == nil || block.Kind != ast.KindBlock || block.Parent == nil {
		return false
	}
	parent := block.Parent
	if parent.Kind == ast.KindClassStaticBlockDeclaration {
		return parent.AsClassStaticBlockDeclaration().Body == block
	}
	return ast.IsFunctionLike(parent) && parent.Body() == block
}

// HasShadowingParameter checks if a function-like node has a parameter
// whose binding name matches the given name (supports destructuring patterns).
func HasShadowingParameter(node *ast.Node, name string) bool {
	for _, param := range node.Parameters() {
		if param == nil {
			continue
		}
		nameNode := param.Name()
		if nameNode == nil {
			continue
		}
		found := false
		CollectBindingNames(nameNode, func(_ *ast.Node, n string) {
			if n == name {
				found = true
			}
		})
		if found {
			return true
		}
	}
	return false
}

// HasShadowingDeclaration checks if a block contains a variable (including
// `var`), function, class, enum, or namespace declaration whose name matches
// the given name.
func HasShadowingDeclaration(node *ast.Node, name string) bool {
	if node == nil || node.Kind != ast.KindBlock {
		return false
	}

	block := node.AsBlock()
	if block == nil || block.Statements == nil {
		return false
	}

	return hasShadowingDeclarationInStatements(block.Statements.Nodes, name, true)
}

// HasShadowingDeclarationInCaseBlock checks whether any case/default clause
// of a switch statement's CaseBlock declares name. All clauses of a switch
// share a single lexical scope (the CaseBlock), so a declaration in one clause
// shadows references to that name in every other clause of the same switch,
// regardless of clause order.
func HasShadowingDeclarationInCaseBlock(node *ast.Node, name string) bool {
	return hasShadowingDeclarationInCaseBlock(node, name, true)
}

func hasBlockScopedShadowingDeclaration(node *ast.Node, name string) bool {
	if node == nil || node.Kind != ast.KindBlock {
		return false
	}
	block := node.AsBlock()
	if block == nil || block.Statements == nil {
		return false
	}
	return hasShadowingDeclarationInStatements(block.Statements.Nodes, name, false) ||
		hasHoistedFunctionDeclaration(node, name)
}

func hasBlockScopedShadowingDeclarationInCaseBlock(node *ast.Node, name string) bool {
	return hasShadowingDeclarationInCaseBlock(node, name, false) ||
		hasHoistedFunctionDeclaration(node, name)
}

func hasShadowingDeclarationInCaseBlock(node *ast.Node, name string, includeVar bool) bool {
	if node == nil || node.Kind != ast.KindCaseBlock {
		return false
	}

	caseBlock := node.AsCaseBlock()
	if caseBlock == nil || caseBlock.Clauses == nil {
		return false
	}

	for _, clause := range caseBlock.Clauses.Nodes {
		if clause == nil {
			continue
		}
		clauseData := clause.CaseOrDefaultClauseData()
		if clauseData == nil || clauseData.Statements == nil {
			continue
		}
		if hasShadowingDeclarationInStatements(clauseData.Statements.Nodes, name, includeVar) {
			return true
		}
	}
	return false
}

// hasShadowingDeclarationInStatements checks if a list of statements
// (typically a Block's or switch clause's body) contains a variable,
// function, class, enum, or namespace declaration whose name matches name.
// When includeVar is false, hoisted `var` statements are skipped.
func hasShadowingDeclarationInStatements(statements []*ast.Node, name string, includeVar bool) bool {
	for _, stmt := range statements {
		if stmt == nil {
			continue
		}
		switch stmt.Kind {
		case ast.KindVariableStatement:
			varStmt := stmt.AsVariableStatement()
			if varStmt == nil || varStmt.DeclarationList == nil {
				continue
			}
			if !includeVar && IsVarKeyword(varStmt.DeclarationList) {
				continue
			}
			if HasVarDeclListWithName(varStmt.DeclarationList, name) {
				return true
			}
		case ast.KindFunctionDeclaration:
			if n := stmt.Name(); n != nil && n.Kind == ast.KindIdentifier && n.Text() == name {
				return true
			}
		case ast.KindClassDeclaration:
			if n := stmt.Name(); n != nil && n.Kind == ast.KindIdentifier && n.Text() == name {
				return true
			}
		case ast.KindEnumDeclaration:
			if n := stmt.Name(); n != nil && n.Kind == ast.KindIdentifier && n.Text() == name {
				return true
			}
		case ast.KindModuleDeclaration:
			// `namespace X {}` / `module X {}` introduce a value binding when
			// named by an identifier. Skip ambient modules (`declare module "x"`),
			// global-scope augmentations (`declare global { ... }`), and dotted
			// names, none of which bind a local variable.
			modDecl := stmt.AsModuleDeclaration()
			if modDecl != nil && modDecl.Name() != nil && !ast.IsGlobalScopeAugmentation(stmt) && !IsQualifiedNamespaceSegment(stmt) &&
				modDecl.Name().Kind == ast.KindIdentifier && modDecl.Name().Text() == name {
				return true
			}
		}
	}

	return false
}

// HasLocalDeclarationInStatements checks if a list of top-level statements
// (typically from a SourceFile) contains a variable, function, class, enum,
// module, or import declaration with the given name.
func HasLocalDeclarationInStatements(statements []*ast.Node, name string) bool {
	for _, stmt := range statements {
		if stmt == nil {
			continue
		}
		switch stmt.Kind {
		case ast.KindVariableStatement:
			varStmt := stmt.AsVariableStatement()
			if varStmt != nil && varStmt.DeclarationList != nil {
				declList := varStmt.DeclarationList.AsVariableDeclarationList()
				if declList != nil && declList.Declarations != nil {
					for _, decl := range declList.Declarations.Nodes {
						if decl != nil && decl.Kind == ast.KindVariableDeclaration {
							varDecl := decl.AsVariableDeclaration()
							if varDecl != nil && varDecl.Name() != nil {
								if HasNameInBindingPattern(varDecl.Name(), name) {
									return true
								}
							}
						}
					}
				}
			}

		case ast.KindFunctionDeclaration:
			if n := stmt.Name(); n != nil && n.Text() == name {
				return true
			}

		case ast.KindClassDeclaration:
			if n := stmt.Name(); n != nil && n.Text() == name {
				return true
			}

		case ast.KindEnumDeclaration:
			if n := stmt.Name(); n != nil && n.Text() == name {
				return true
			}

		case ast.KindModuleDeclaration:
			// Ambient module (`declare module "x"`), global-scope augmentation
			// (`declare global { ... }`), and dotted names do not bind a local
			// variable — only identifier-named namespaces do.
			modDecl := stmt.AsModuleDeclaration()
			if modDecl != nil && modDecl.Name() != nil && !ast.IsGlobalScopeAugmentation(stmt) && !IsQualifiedNamespaceSegment(stmt) &&
				modDecl.Name().Kind == ast.KindIdentifier && modDecl.Name().Text() == name {
				return true
			}

		case ast.KindImportEqualsDeclaration:
			importEquals := stmt.AsImportEqualsDeclaration()
			if importEquals != nil && importEquals.Name() != nil && importEquals.Name().Text() == name {
				return true
			}

		case ast.KindImportDeclaration:
			importDecl := stmt.AsImportDeclaration()
			if importDecl != nil && importDecl.ImportClause != nil {
				importClause := importDecl.ImportClause.AsImportClause()
				if importClause != nil {
					// Default import: import X from 'mod'
					if importClause.Name() != nil && importClause.Name().Text() == name {
						return true
					}
					// Named/namespace imports
					if importClause.NamedBindings != nil {
						switch importClause.NamedBindings.Kind {
						case ast.KindNamespaceImport:
							nsImport := importClause.NamedBindings.AsNamespaceImport()
							if nsImport != nil && nsImport.Name() != nil && nsImport.Name().Text() == name {
								return true
							}
						case ast.KindNamedImports:
							namedImports := importClause.NamedBindings.AsNamedImports()
							if namedImports != nil && namedImports.Elements != nil {
								for _, elem := range namedImports.Elements.Nodes {
									if elem != nil {
										importSpec := elem.AsImportSpecifier()
										if importSpec != nil && importSpec.Name() != nil && importSpec.Name().Text() == name {
											return true
										}
									}
								}
							}
						}
					}
				}
			}
		}
	}
	return false
}

// HasNameInBindingPattern checks if a binding pattern (including nested
// destructuring) contains a binding with the given name.
func HasNameInBindingPattern(pattern *ast.Node, name string) bool {
	found := false
	CollectBindingNames(pattern, func(_ *ast.Node, n string) {
		if n == name {
			found = true
		}
	})
	return found
}

// HasVarDeclListWithName checks if a VariableDeclarationList contains a
// declaration with the given name (supports destructuring).
func HasVarDeclListWithName(node *ast.Node, name string) bool {
	declList := node.AsVariableDeclarationList()
	if declList == nil || declList.Declarations == nil {
		return false
	}
	for _, decl := range declList.Declarations.Nodes {
		if decl != nil && decl.Kind == ast.KindVariableDeclaration {
			varDecl := decl.AsVariableDeclaration()
			if varDecl != nil && varDecl.Name() != nil && HasNameInBindingPattern(varDecl.Name(), name) {
				return true
			}
		}
	}
	return false
}

// IsVarKeyword returns true if a VariableDeclarationList uses `var`
// (not `let`/`const`/`using`/`await using`).
func IsVarKeyword(node *ast.Node) bool {
	return node.Flags&ast.NodeFlagsBlockScoped == 0
}

// HasHoistedVarDeclaration recursively scans a subtree for `var` declarations
// with the given name. Without crossing a function-like, class static block, or
// module declaration boundary (none of which `var` hoists past), a hoisted
// `var` can only reside in statement-bearing containers, so expression,
// declaration, and type subtrees are pruned directly.
func HasHoistedVarDeclaration(node *ast.Node, name string) bool {
	if node == nil {
		return false
	}

	switch node.Kind {
	case ast.KindVariableStatement:
		varStmt := node.AsVariableStatement()
		return varStmt != nil && varStmt.DeclarationList != nil &&
			IsVarKeyword(varStmt.DeclarationList) &&
			HasVarDeclListWithName(varStmt.DeclarationList, name)

	case ast.KindSourceFile:
		sf := node.AsSourceFile()
		return sf != nil && hasHoistedVarDeclarationInNodeList(sf.Statements, name)

	case ast.KindBlock:
		block := node.AsBlock()
		return block != nil && hasHoistedVarDeclarationInNodeList(block.Statements, name)

	case ast.KindModuleBlock:
		block := node.AsModuleBlock()
		return block != nil && hasHoistedVarDeclarationInNodeList(block.Statements, name)

	case ast.KindCaseBlock:
		caseBlock := node.AsCaseBlock()
		return caseBlock != nil && hasHoistedVarDeclarationInNodeList(caseBlock.Clauses, name)

	case ast.KindCaseClause, ast.KindDefaultClause:
		clause := node.CaseOrDefaultClauseData()
		return clause != nil && hasHoistedVarDeclarationInNodeList(clause.Statements, name)

	case ast.KindIfStatement:
		ifStmt := node.AsIfStatement()
		return ifStmt != nil &&
			(HasHoistedVarDeclaration(ifStmt.ThenStatement, name) ||
				HasHoistedVarDeclaration(ifStmt.ElseStatement, name))

	case ast.KindDoStatement:
		doStmt := node.AsDoStatement()
		return doStmt != nil && HasHoistedVarDeclaration(doStmt.Statement, name)

	case ast.KindWhileStatement:
		whileStmt := node.AsWhileStatement()
		return whileStmt != nil && HasHoistedVarDeclaration(whileStmt.Statement, name)

	case ast.KindWithStatement:
		withStmt := node.AsWithStatement()
		return withStmt != nil && HasHoistedVarDeclaration(withStmt.Statement, name)

	case ast.KindLabeledStatement:
		labeledStmt := node.AsLabeledStatement()
		return labeledStmt != nil && HasHoistedVarDeclaration(labeledStmt.Statement, name)

	case ast.KindForStatement:
		forStmt := node.AsForStatement()
		if forStmt == nil {
			return false
		}
		if forStmt.Initializer != nil &&
			forStmt.Initializer.Kind == ast.KindVariableDeclarationList &&
			IsVarKeyword(forStmt.Initializer) &&
			HasVarDeclListWithName(forStmt.Initializer, name) {
			return true
		}
		return HasHoistedVarDeclaration(forStmt.Statement, name)

	case ast.KindForInStatement, ast.KindForOfStatement:
		stmt := node.AsForInOrOfStatement()
		if stmt == nil {
			return false
		}
		if stmt.Initializer != nil &&
			stmt.Initializer.Kind == ast.KindVariableDeclarationList &&
			IsVarKeyword(stmt.Initializer) &&
			HasVarDeclListWithName(stmt.Initializer, name) {
			return true
		}
		return HasHoistedVarDeclaration(stmt.Statement, name)

	case ast.KindSwitchStatement:
		switchStmt := node.AsSwitchStatement()
		return switchStmt != nil && HasHoistedVarDeclaration(switchStmt.CaseBlock, name)

	case ast.KindTryStatement:
		tryStmt := node.AsTryStatement()
		return tryStmt != nil &&
			(HasHoistedVarDeclaration(tryStmt.TryBlock, name) ||
				HasHoistedVarDeclaration(tryStmt.CatchClause, name) ||
				HasHoistedVarDeclaration(tryStmt.FinallyBlock, name))

	case ast.KindCatchClause:
		catchClause := node.AsCatchClause()
		return catchClause != nil && HasHoistedVarDeclaration(catchClause.Block, name)
	}

	return false
}

func hasHoistedVarDeclarationInNodeList(list *ast.NodeList, name string) bool {
	if list == nil {
		return false
	}
	for _, child := range list.Nodes {
		if HasHoistedVarDeclaration(child, name) {
			return true
		}
	}
	return false
}
