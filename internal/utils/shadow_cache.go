package utils

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
)

// ShadowCache reuses name, anchor-path, and declaration scans within one
// source file. Prefer RuleContext.Refs.Resolve paired with
// utils.IsValueSymbolDeclaredInFile (or Refs.ResolveInFile) for new or updated
// rules; ShadowCache is an older syntactic fallback for callers without
// binder-backed reference resolution.
type ShadowCache struct {
	sourceFile         *ast.SourceFile
	bound              bool
	names              map[string]bool
	anchorByNode       map[*ast.Node]*ast.Node
	varContainerByNode map[*ast.Node]*ast.Node
	shadowed           map[shadowCacheKey]bool
	scans              shadowScanCache
}

// shadowCacheKey identifies one scope-walk state: the scope node being
// checked, the name it looks for, whether an inner function/class scope has
// already been crossed (relevant for decorator escape semantics), and — only
// for the few scopes whose answer depends on which child the walk entered
// through — that child.
type shadowCacheKey struct {
	scope        *ast.Node
	entry        *ast.Node
	name         string
	crossedScope bool
}

// NewShadowCache returns a cache for one source file.
func NewShadowCache(sourceFile *ast.SourceFile) *ShadowCache {
	return &ShadowCache{
		sourceFile: sourceFile,
		bound:      sourceFile != nil && sourceFile.IsBound() && len(sourceFile.Diagnostics()) == 0,
	}
}

// IsShadowed answers utils.IsShadowed(node, name), reusing work across calls on
// the same file. The answer is identical to calling IsShadowed directly.
func (cache *ShadowCache) IsShadowed(node *ast.Node, name string) bool {
	if node == nil {
		return false
	}
	// On unbound or parse-error files (and whenever DeclaresName has already
	// indexed the file), a miss in the declaration index rules the walk out in
	// O(1). Bound error-free files already resolve each enclosing container in
	// O(1) via Locals/Exports without paying for a file-wide AST walk upfront.
	if !cache.bound {
		if !cache.declaresName(name) {
			return false
		}
		return cache.walkUnbound(node, name)
	}
	if cache.names != nil && !cache.names[name] {
		return false
	}
	return cache.walkBound(node, name)
}

// DeclaresName reports whether the file binds name anywhere, from a single
// indexing pass. It is the fast-fail IsShadowed applies, exposed for callers
// that want to skip other work as well.
func (cache *ShadowCache) DeclaresName(name string) bool {
	return cache.declaresName(name)
}

func (cache *ShadowCache) declaresName(name string) bool {
	if cache.names == nil {
		cache.names = map[string]bool{}
		if cache.sourceFile != nil {
			var visit func(*ast.Node) bool
			visit = func(node *ast.Node) bool {
				if node.Kind == ast.KindIdentifier && ast.IsDeclarationName(node) && bindsDeclaredName(node) {
					cache.names[node.Text()] = true
				}
				node.ForEachChild(visit)
				return false
			}
			visit(cache.sourceFile.AsNode())
		}
	}
	return cache.names[name]
}

// bindsDeclaredName reports whether an identifier in declaration-name position
// introduces a binding a scope walk can find. Member names — object literal and
// class members, enum members, type parameters, JSX attributes — name a
// property, so an unrelated `const helper = { Promise() {} }` must not put
// `Promise` in the index and send every `Promise.resolve(…)` down the walk.
func bindsDeclaredName(name *ast.Node) bool {
	if name.Parent == nil {
		return false
	}
	switch name.Parent.Kind {
	case ast.KindPropertyAssignment, ast.KindShorthandPropertyAssignment,
		ast.KindPropertyDeclaration, ast.KindPropertySignature,
		ast.KindMethodDeclaration, ast.KindMethodSignature,
		ast.KindGetAccessor, ast.KindSetAccessor,
		ast.KindEnumMember, ast.KindTypeParameter, ast.KindJsxAttribute:
		return false
	}
	return true
}

// walkUnbound answers IsShadowed once per (scope, name) on unbound or
// parse-error files, path-compressing non-scope ancestor chains and reusing
// per-container declaration scans.
func (cache *ShadowCache) walkUnbound(node *ast.Node, name string) bool {
	entry := cache.enclosingAnchor(node)
	scope := entry.Parent
	if scope == nil {
		return isShadowedInFile(cache.sourceFile, node, name, &cache.scans)
	}
	key := shadowCacheKey{scope: scope, name: name}
	if shadowScopeReadsEntry(scope) {
		key.entry = entry
	}
	if result, cached := cache.shadowed[key]; cached {
		return result
	}
	// Every node between node and scope is a plain expression: the walk
	// neither inspects it nor counts it as a crossed scope, so resuming
	// from entry sees exactly what a walk from node would.
	result := isShadowedInFile(cache.sourceFile, entry, name, &cache.scans)
	if cache.shadowed == nil {
		cache.shadowed = make(map[shadowCacheKey]bool, 4)
	}
	cache.shadowed[key] = result
	return result
}

// walkBound performs path-memoized upward scope resolution on clean bound
// files. Non-scope ancestor chains are path-compressed via enclosingAnchor and
// every cacheable scope visited along the walk is back-filled into shadowed,
// keeping deep expression chains, nested blocks inside chained callbacks, and
// deeply nested scopes strictly O(N).
func (cache *ShadowCache) walkBound(node *ast.Node, name string) bool {
	st := shadowWalkState{
		sf:    cache.sourceFile,
		bound: true,
		scans: &cache.scans,
		cache: cache,
	}
	var pathBuf [8]shadowCacheKey
	path := pathBuf[:0]

	prevChild := cache.enclosingAnchor(node)
	inParameterDecorator := false
	crossedScope := false
	result := false

	for current := prevChild.Parent; current != nil; current = prevChild.Parent {
		if current.Kind == ast.KindParameter {
			inParameterDecorator = prevChild.Kind == ast.KindDecorator
		}
		var key shadowCacheKey
		cacheable := false
		if !shadowScopeReadsEntry(current) {
			// SourceFile is the root with no enclosing scope, so crossedScope
			// cannot affect its result and top-level/nested lookups share one entry.
			key = shadowCacheKey{
				scope:        current,
				name:         name,
				crossedScope: crossedScope && current.Kind != ast.KindSourceFile,
			}
			cacheable = true
		} else if !inParameterDecorator {
			key = shadowCacheKey{
				scope:        current,
				entry:        prevChild,
				name:         name,
				crossedScope: crossedScope,
			}
			cacheable = true
		}
		if cacheable && cache.shadowed != nil {
			if cached, ok := cache.shadowed[key]; ok {
				result = cached
				break
			}
		}
		shadowed, stop := st.checkScope(current, prevChild, name, inParameterDecorator, crossedScope)
		if cacheable {
			path = append(path, key)
		}
		if stop {
			result = shadowed
			break
		}
		if current.Kind != ast.KindParameter {
			inParameterDecorator = false
		}
		if ast.IsFunctionLikeDeclaration(current) || ast.IsClassLike(current) {
			crossedScope = true
		}
		prevChild = cache.enclosingAnchor(current)
	}

	if len(path) > 0 {
		if cache.shadowed == nil {
			cache.shadowed = make(map[shadowCacheKey]bool, max(4, len(path)))
		}
		for _, k := range path {
			cache.shadowed[k] = result
		}
	}
	return result
}

// enclosingAnchor climbs non-scope ancestors of node to the direct child of
// the nearest enclosing scope node, path-compressing visited nodes in
// anchorByNode so deep expression and call chains stay O(N).
func (cache *ShadowCache) enclosingAnchor(node *ast.Node) *ast.Node {
	var pathBuf [8]*ast.Node
	path := pathBuf[:0]
	cur := node
	for cur.Parent != nil && !isShadowScope(cur.Parent) {
		if cache.anchorByNode != nil {
			if cached, ok := cache.anchorByNode[cur]; ok {
				cur = cached
				break
			}
		}
		path = append(path, cur)
		cur = cur.Parent
	}
	if len(path) > 0 {
		if cache.anchorByNode == nil {
			cache.anchorByNode = make(map[*ast.Node]*ast.Node, max(8, len(path)))
		}
		for _, visited := range path {
			cache.anchorByNode[visited] = cur
		}
	}
	return cur
}

// varContainerOf returns enclosingVarContainer(node), path-compressing every
// intermediate non-container node in varContainerByNode so long `else if`
// chains and deeply nested blocks resolve their enclosing variable container
// in O(1) amortized time.
func (cache *ShadowCache) varContainerOf(node *ast.Node) *ast.Node {
	if node == nil {
		return nil
	}
	if cache.varContainerByNode != nil {
		if cached, ok := cache.varContainerByNode[node]; ok {
			return cached
		}
	}
	var pathBuf [8]*ast.Node
	path := append(pathBuf[:0], node)
	var result *ast.Node
	for cur := node.Parent; cur != nil; cur = cur.Parent {
		if container, done := classifyVarContainer(cur); done {
			result = container
			break
		}
		if cache.varContainerByNode != nil {
			if cached, ok := cache.varContainerByNode[cur]; ok {
				result = cached
				break
			}
		}
		path = append(path, cur)
	}
	if cache.varContainerByNode == nil {
		cache.varContainerByNode = make(map[*ast.Node]*ast.Node, max(8, len(path)))
	}
	for _, visited := range path {
		cache.varContainerByNode[visited] = result
	}
	return result
}

type shadowScanKind uint8

const (
	shadowScanFile shadowScanKind = iota
	shadowScanBlock
	shadowScanCaseBlock
	shadowScanModuleBlock
	shadowScanHoistedVar
	shadowScanParameters
)

type shadowScanKey struct {
	node *ast.Node
	name string
	kind shadowScanKind
}

type shadowScanCache map[shadowScanKey]bool

// Only local declaration scans are cached; entry-dependent scope decisions stay in the walk.
func (cache *shadowScanCache) check(node *ast.Node, name string, kind shadowScanKind) bool {
	if kind == shadowScanParameters && len(node.Parameters()) == 0 {
		return false
	}
	if kind == shadowScanHoistedVar && node.Kind != ast.KindBlock {
		return HasHoistedVarDeclaration(node, name)
	}
	key := shadowScanKey{node: node, name: name, kind: kind}
	if cache != nil {
		if result, ok := (*cache)[key]; ok {
			return result
		}
	}
	result := scanShadowDeclarations(node, name, kind)
	if cache != nil {
		if *cache == nil {
			*cache = make(shadowScanCache)
		}
		(*cache)[key] = result
	}
	return result
}

func scanShadowDeclarations(node *ast.Node, name string, kind shadowScanKind) bool {
	switch kind {
	case shadowScanFile:
		return sourceFileShadows(node, name)
	case shadowScanBlock:
		return HasShadowingDeclaration(node, name) || hasHoistedFunctionDeclaration(node, name)
	case shadowScanCaseBlock:
		return HasShadowingDeclarationInCaseBlock(node, name) || hasHoistedFunctionDeclaration(node, name)
	case shadowScanModuleBlock:
		block := node.AsModuleBlock()
		return (block != nil && block.Statements != nil && HasLocalDeclarationInStatements(block.Statements.Nodes, name)) ||
			HasHoistedVarDeclaration(node, name) || hasHoistedFunctionDeclaration(node, name)
	case shadowScanHoistedVar:
		return HasHoistedVarDeclaration(node, name)
	case shadowScanParameters:
		return HasShadowingParameter(node, name)
	default:
		panic("unknown shadow scan kind")
	}
}

// isShadowScope lists every node kind IsShadowed acts on, so that two nodes
// sharing a scope share its answer.
func isShadowScope(node *ast.Node) bool {
	switch node.Kind {
	case ast.KindSourceFile, ast.KindBlock, ast.KindModuleBlock, ast.KindCaseBlock,
		ast.KindCatchClause, ast.KindClassStaticBlockDeclaration, ast.KindEnumDeclaration,
		ast.KindForStatement, ast.KindForInStatement, ast.KindForOfStatement,
		ast.KindParameter:
		return true
	}
	return ast.IsFunctionLikeDeclaration(node) || ast.IsClassLike(node)
}

// shadowScopeReadsEntry reports whether a scope's answer depends on the child
// the walk arrives through: a parameter decorator, a class expression's own
// name, and a function's parameter environment are all outside the scope that
// encloses the rest of the construct.
func shadowScopeReadsEntry(scope *ast.Node) bool {
	return scope.Kind == ast.KindParameter || scope.Kind == ast.KindClassExpression ||
		ast.IsFunctionLikeDeclaration(scope)
}
