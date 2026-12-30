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
	sourceFile   *ast.SourceFile
	bound        bool
	names        map[string]bool
	anchorByNode map[*ast.Node]*ast.Node
	shadowed     map[shadowCacheKey]bool
	scans        shadowScanCache
}

// shadowCacheKey identifies one scope walk: the nearest enclosing node the walk
// inspects, the name it looks for, and — only for the few scopes whose answer
// depends on which child the walk entered through — that child.
type shadowCacheKey struct {
	scope *ast.Node
	entry *ast.Node
	name  string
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
	} else if cache.names != nil && !cache.names[name] {
		return false
	}
	return cache.walk(node, name)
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

// walk answers IsShadowed once per (scope, name), path-compressing chains of
// non-scope expression/statement ancestors and delegating non-shadowing
// callbacks to their enclosing scope so deep expression chains and chained
// callbacks stay O(N).
func (cache *ShadowCache) walk(node *ast.Node, name string) bool {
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
	var result bool
	if outer := cache.callbackDelegateOuter(entry, name); outer != nil {
		result = cache.walk(outer, name)
	} else {
		// Every node between node and scope is a plain expression: the walk
		// neither inspects it nor counts it as a crossed scope, so resuming
		// from entry sees exactly what a walk from node would.
		result = isShadowedInFile(cache.sourceFile, entry, name, &cache.scans)
	}
	if cache.shadowed == nil {
		cache.shadowed = make(map[shadowCacheKey]bool, 4)
	}
	cache.shadowed[key] = result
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

// callbackDelegateOuter reports an enclosing ArrowFunction or FunctionExpression
// whose own local bindings and name cannot shadow name and whose outer parent
// does not depend on crossedScope (i.e. not a Decorator, Parameter, or
// ClassExpression), allowing the lookup to reuse the path-compressed outer
// scope cache instead of re-walking chained outer calls.
func (cache *ShadowCache) callbackDelegateOuter(entry *ast.Node, name string) *ast.Node {
	if !cache.bound || entry == nil || entry.Parent == nil {
		return nil
	}
	parent := entry.Parent
	var fn *ast.Node
	switch parent.Kind {
	case ast.KindArrowFunction, ast.KindFunctionExpression:
		fn = parent
	case ast.KindBlock:
		// Body block of an arrow or function expression: its locals live on fn
		// (unless a non-block-scoped for-loop hoists an unbraced function decl).
		if parent.Parent == nil || (parent.Parent.Kind != ast.KindArrowFunction && parent.Parent.Kind != ast.KindFunctionExpression) {
			return nil
		}
		if parent.Locals().Get(name) != nil || blockHasForLoopHoistedFunc(cache.sourceFile, parent, name) {
			return nil
		}
		fn = parent.Parent
	default:
		return nil
	}
	if fn.Kind == ast.KindFunctionExpression {
		if n := fn.Name(); n != nil && n.Kind == ast.KindIdentifier && n.AsIdentifier().Text == name {
			return nil
		}
	}
	if BoundContainerMayHaveBinding(fn, name) {
		return nil
	}
	outerAnchor := cache.enclosingAnchor(fn)
	if outerAnchor.Kind == ast.KindDecorator || outerAnchor.Parent == nil {
		return nil
	}
	outerParent := outerAnchor.Parent
	if !shadowScopeReadsEntry(outerParent) ||
		((outerParent.Kind == ast.KindArrowFunction || outerParent.Kind == ast.KindFunctionExpression) && outerAnchor.Kind != ast.KindParameter) {
		return fn
	}
	return nil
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
