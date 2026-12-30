package test_framework

import (
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/web-infra-dev/rslint/internal/rule"
	internalUtils "github.com/web-infra-dev/rslint/internal/utils"
)

// GetMemberEntries extracts identifiers and static property names from a
// call/member chain rooted at an identifier. Any unsupported receiver or
// accessor breaks the chain and yields nil; framework parsers decide which
// identifier roots and member sequences are legal.
func GetMemberEntries(node *ast.Node) []MemberEntry {
	return getMemberEntries(node, false, nil)
}

// GetMemberEntriesThroughTransparentExpressions extracts a member chain while
// treating TypeScript's runtime-transparent expression wrappers as part of the
// chain. The ordinary helper deliberately preserves those wrappers as parsing
// boundaries for existing consumers.
func GetMemberEntriesThroughTransparentExpressions(node *ast.Node) []MemberEntry {
	return getMemberEntries(node, true, nil)
}

// GetMemberEntriesFromRoot extracts a call/member chain rooted at an expression
// recognized by matchRoot rather than a plain identifier (such as Rstest's
// `import.meta.rstest`). When matchRoot is nil, it behaves like
// GetMemberEntries / GetMemberEntriesThroughTransparentExpressions.
func GetMemberEntriesFromRoot(
	node *ast.Node,
	throughTransparentExpressions bool,
	matchRoot func(*ast.Node) (MemberEntry, bool),
) []MemberEntry {
	return getMemberEntries(node, throughTransparentExpressions, matchRoot)
}

func getMemberEntries(
	node *ast.Node,
	throughTransparentExpressions bool,
	matchRoot func(*ast.Node) (MemberEntry, bool),
) []MemberEntry {
	entries, _ := appendMemberEntries(node, throughTransparentExpressions, matchRoot, 0)
	return entries
}

// appendMemberEntries walks down a call/member chain, counting member segments
// in depth so the leaf allocates the result slice once at its exact final
// capacity, eliminating O(depth²) reallocations during recursive unwind.
// The second return reports whether any entry in the returned slice already
// carries a Call or TaggedTemplate, avoiding an O(depth) scan on tags.
func appendMemberEntries(
	node *ast.Node,
	throughTransparentExpressions bool,
	matchRoot func(*ast.Node) (MemberEntry, bool),
	depth int,
) ([]MemberEntry, bool) {
	for {
		if node == nil {
			return nil, false
		}
		node = ast.SkipParentheses(node)
		if node == nil {
			return nil, false
		}
		if throughTransparentExpressions {
			if expression, ok := internalUtils.TransparentExpression(node); ok {
				node = expression
				continue
			}
		}
		break
	}
	if matchRoot != nil {
		if entry, ok := matchRoot(node); ok {
			if entry.Name == "" || entry.Node == nil {
				return nil, false
			}
			entries := make([]MemberEntry, 1, depth+1)
			entries[0] = entry
			return entries, entry.Call != nil || entry.TaggedTemplate != nil
		}
	}
	switch node.Kind {
	case ast.KindIdentifier:
		if matchRoot != nil {
			return nil, false
		}
		text := node.AsIdentifier().Text
		if text == "" {
			return nil, false
		}
		entries := make([]MemberEntry, 1, depth+1)
		entries[0] = MemberEntry{
			Name: text,
			Node: node,
		}
		return entries, false
	case ast.KindPropertyAccessExpression:
		property := node.AsPropertyAccessExpression()
		nameNode := property.Name()
		name := propertyName(nameNode)
		if name == "" {
			return nil, false
		}
		left, hasCallOrTag := appendMemberEntries(property.Expression, throughTransparentExpressions, matchRoot, depth+1)
		if len(left) == 0 || (left[len(left)-1].TaggedTemplate != nil && left[len(left)-1].Call != nil) {
			return nil, false
		}
		return append(left, MemberEntry{
			Name: name,
			Node: nameNode,
		}), hasCallOrTag
	case ast.KindElementAccessExpression:
		element := node.AsElementAccessExpression()
		if element.ArgumentExpression == nil {
			return nil, false
		}
		var nameNode *ast.Node
		if throughTransparentExpressions {
			nameNode = internalUtils.SkipAssertionsAndParens(element.ArgumentExpression)
		} else {
			nameNode = ast.SkipParentheses(element.ArgumentExpression)
		}
		name := elementAccessName(nameNode)
		if name == "" {
			return nil, false
		}
		left, hasCallOrTag := appendMemberEntries(element.Expression, throughTransparentExpressions, matchRoot, depth+1)
		if len(left) == 0 || (left[len(left)-1].TaggedTemplate != nil && left[len(left)-1].Call != nil) {
			return nil, false
		}
		return append(left, MemberEntry{
			Name: name,
			Node: nameNode,
		}), hasCallOrTag
	case ast.KindCallExpression:
		entries, _ := appendMemberEntries(node.AsCallExpression().Expression, throughTransparentExpressions, matchRoot, depth)
		if len(entries) == 0 {
			return nil, false
		}
		last := &entries[len(entries)-1]
		if last.TaggedTemplate != nil && last.Call != nil {
			return nil, false
		}
		// Record only the first CallExpression on this segment: either its
		// direct call or the call on its tagged template (when
		// last.TaggedTemplate != nil, e.g. `it.each`table`('name', fn)`).
		// Subsequent chained calls such as `expect(x).toBe(true)(false)` or
		// `test.each(cases)('name', fn)` preserve the chain without
		// overwriting last.Call.
		if last.Call == nil {
			last.Call = node
		}
		return entries, true
	case ast.KindTaggedTemplateExpression:
		// Only a call-free, tag-free member chain may be invoked as a template
		// tag (e.g. `expect`hello`.toHaveLength(1)` or `test.each`table`(...)`).
		// Tagging the result of a prior call or tag (e.g.
		// `expect(a > b)`foo`.toBe(true)` or `it.each`a``b`(...)`) invokes an
		// opaque return value and breaks the chain.
		entries, hasCallOrTag := appendMemberEntries(node.AsTaggedTemplateExpression().Tag, throughTransparentExpressions, matchRoot, depth)
		if len(entries) == 0 || hasCallOrTag {
			return nil, false
		}
		entries[len(entries)-1].TaggedTemplate = node
		return entries, true
	default:
		return nil, false
	}
}

// AccessorPropertyAndName returns the property node and accessor name of a
// PropertyAccessExpression or ElementAccessExpression, following
// GetMemberEntries' accessor rules (computed identifier keys return their
// identifier text; callers that require static keys should also check
// IsComputedIdentifierAccessor). For an element access with an unsupported key
// (such as a numeric index or call expression), the property node is returned
// with an empty name.
func AccessorPropertyAndName(node *ast.Node) (*ast.Node, string) {
	if node == nil {
		return nil, ""
	}
	node = ast.SkipParentheses(node)
	if node == nil {
		return nil, ""
	}
	switch node.Kind {
	case ast.KindPropertyAccessExpression:
		nameNode := node.AsPropertyAccessExpression().Name()
		return nameNode, propertyName(nameNode)
	case ast.KindElementAccessExpression:
		arg := node.AsElementAccessExpression().ArgumentExpression
		if arg == nil {
			return nil, ""
		}
		nameNode := ast.SkipParentheses(arg)
		return nameNode, elementAccessName(nameNode)
	default:
		return nil, ""
	}
}

func propertyName(node *ast.Node) string {
	if node == nil {
		return ""
	}
	switch node.Kind {
	case ast.KindIdentifier:
		return node.AsIdentifier().Text
	case ast.KindPrivateIdentifier:
		return node.AsPrivateIdentifier().Text
	default:
		return ""
	}
}

func elementAccessName(node *ast.Node) string {
	if node == nil {
		return ""
	}
	node = ast.SkipParentheses(node)
	if node == nil {
		return ""
	}

	switch node.Kind {
	case ast.KindIdentifier:
		return node.AsIdentifier().Text
	case ast.KindStringLiteral:
		return node.AsStringLiteral().Text
	case ast.KindNoSubstitutionTemplateLiteral:
		return node.AsNoSubstitutionTemplateLiteral().Text
	default:
		return ""
	}
}

// IsFunction reports nodes that declare a callable body. Rules use it to find
// the function a test callback or assertion sits in.
func IsFunction(node *ast.Node) bool {
	if node == nil {
		return false
	}
	return ast.IsFunctionDeclaration(node) ||
		ast.IsFunctionExpressionOrArrowFunction(node) ||
		node.Kind == ast.KindMethodDeclaration ||
		node.Kind == ast.KindConstructor ||
		node.Kind == ast.KindGetAccessor ||
		node.Kind == ast.KindSetAccessor
}

// CalleeChainName returns a dotted name for a call callee expression,
// mirroring eslint-plugin-jest's getNodeName for CallExpression callees.
//
// Unlike GetMemberEntries, CalleeChainName returns a flattened string and peels
// NewExpression, so `new (require('x')).y` becomes `"require.y"`. Rules that
// match user-configured names against a call site (expect-expect's
// assertFunctionNames, no-standalone-expect's additionalTestBlockFunctions)
// need these semantics; rules that walk a framework call chain want
// GetMemberEntries instead.
func CalleeChainName(expr *ast.Node) string {
	if expr == nil {
		return ""
	}
	expr = ast.SkipParentheses(expr)
	if expr == nil {
		return ""
	}

	switch expr.Kind {
	case ast.KindIdentifier:
		return expr.AsIdentifier().Text
	case ast.KindPropertyAccessExpression:
		property := expr.AsPropertyAccessExpression()
		left := CalleeChainName(property.Expression)
		name := propertyName(property.Name())
		if left == "" || name == "" {
			return ""
		}
		return left + "." + name
	case ast.KindElementAccessExpression:
		element := expr.AsElementAccessExpression()
		left := CalleeChainName(element.Expression)
		key := elementAccessName(element.ArgumentExpression)
		if left == "" || key == "" {
			return ""
		}
		return left + "." + key
	case ast.KindCallExpression:
		return CalleeChainName(expr.AsCallExpression().Expression)
	case ast.KindNewExpression:
		newExpression := expr.AsNewExpression()
		if newExpression == nil {
			return ""
		}
		return CalleeChainName(newExpression.Expression)
	case ast.KindTaggedTemplateExpression:
		return CalleeChainName(expr.AsTaggedTemplateExpression().Tag)
	default:
		return ""
	}
}

func JoinMemberEntries(entries []MemberEntry) string {
	if len(entries) == 0 {
		return ""
	}

	parts := make([]string, len(entries))
	for i, entry := range entries {
		parts[i] = entry.Name
	}
	return strings.Join(parts, ".")
}

// MemberEntriesRange returns the range spanning the first through the last
// member entry. sourceFile is required because the first entry's Pos() includes
// its leading trivia; see accessor.go.
func MemberEntriesRange(sourceFile *ast.SourceFile, entries []MemberEntry) (core.TextRange, bool) {
	if len(entries) == 0 || entries[len(entries)-1].Node == nil {
		return core.TextRange{}, false
	}
	start, ok := AccessorRange(sourceFile, entries[0].Node)
	if !ok {
		return core.TextRange{}, false
	}
	return core.NewTextRange(start.Pos(), entries[len(entries)-1].Node.End()), true
}

type chainRootMode uint8

const (
	chainRootDefault chainRootMode = iota
	chainRootThroughTransparent
	chainRootMemberOnly // no comma-expression descent; matches GetMemberEntries
)

type firstIdentifierCacheKey struct{}

// FirstIdentifierCache memoizes chain-root identifier lookups per expression
// node with path compression so classifying every link in a long chained
// expression (`Promise.resolve().then(...).then(...)`) visits each link O(1)
// times instead of O(n²).
type FirstIdentifierCache struct {
	roots            map[*ast.Node]*ast.Node
	transparentRoots map[*ast.Node]*ast.Node
	memberRoots      map[*ast.Node]*ast.Node
}

// GetFirstIdentifierCache returns the file-scoped FirstIdentifierCache shared
// across rules via ctx's FileCache, or a fresh cache when ctx has no FileCache.
func GetFirstIdentifierCache(ctx rule.RuleContext) *FirstIdentifierCache {
	return rule.CachedByFile(ctx, firstIdentifierCacheKey{}, func() *FirstIdentifierCache {
		return &FirstIdentifierCache{}
	})
}

func (c *FirstIdentifierCache) mapForMode(mode chainRootMode) map[*ast.Node]*ast.Node {
	if c == nil {
		return nil
	}
	switch mode {
	case chainRootThroughTransparent:
		return c.transparentRoots
	case chainRootMemberOnly:
		return c.memberRoots
	default:
		return c.roots
	}
}

func (c *FirstIdentifierCache) setMapForMode(mode chainRootMode, m map[*ast.Node]*ast.Node) {
	switch mode {
	case chainRootThroughTransparent:
		c.transparentRoots = m
	case chainRootMemberOnly:
		c.memberRoots = m
	default:
		c.roots = m
	}
}

// Resolve walks the effective callee of a call/member chain and caches visited
// links in c with path compression.
func (c *FirstIdentifierCache) Resolve(node *ast.Node) *ast.Node {
	root, _ := resolveChainRootCounted(node, chainRootDefault, c, nil, nil)
	return root
}

// ResolveThroughTransparentExpressions resolves the first identifier through
// TypeScript's runtime-transparent expression wrappers and caches visited links.
func (c *FirstIdentifierCache) ResolveThroughTransparentExpressions(node *ast.Node) *ast.Node {
	root, _ := resolveChainRootCounted(node, chainRootThroughTransparent, c, nil, nil)
	return root
}

// ResolveMemberChainRoot walks the left spine of a call/member chain without
// descending into comma expressions (matching GetMemberEntries) and caches
// visited links in c with path compression.
func (c *FirstIdentifierCache) ResolveMemberChainRoot(node *ast.Node) *ast.Node {
	root, _ := resolveChainRootCounted(node, chainRootMemberOnly, c, nil, nil)
	return root
}

// ResolveFirstIdentifierLazy resolves the chain root like ResolveFirstIdentifier,
// lazily attaching a file-scoped FirstIdentifierCache to *slot only when a
// chained or deep expression benefits from memoization (zero allocations on
// simple short calls).
func ResolveFirstIdentifierLazy(slot **FirstIdentifierCache, ctx *rule.RuleContext, node *ast.Node) *ast.Node {
	var cache *FirstIdentifierCache
	if slot != nil {
		cache = *slot
	}
	root, _ := resolveChainRootCounted(node, chainRootDefault, cache, slot, ctx)
	return root
}

// ResolveFirstIdentifierThroughTransparentExpressionsLazy is the transparent-wrapper
// counterpart of ResolveFirstIdentifierLazy.
func ResolveFirstIdentifierThroughTransparentExpressionsLazy(slot **FirstIdentifierCache, ctx *rule.RuleContext, node *ast.Node) *ast.Node {
	var cache *FirstIdentifierCache
	if slot != nil {
		cache = *slot
	}
	root, _ := resolveChainRootCounted(node, chainRootThroughTransparent, cache, slot, ctx)
	return root
}

// ResolveMemberChainRootLazy resolves the member-chain root without comma
// descent, lazily attaching a FirstIdentifierCache to *slot on chained or deep
// expressions so simple non-chained calls allocate zero bytes.
func ResolveMemberChainRootLazy(slot **FirstIdentifierCache, ctx *rule.RuleContext, node *ast.Node) *ast.Node {
	var cache *FirstIdentifierCache
	if slot != nil {
		cache = *slot
	}
	root, _ := resolveChainRootCounted(node, chainRootMemberOnly, cache, slot, ctx)
	return root
}

// ResolveFirstIdentifier walks the effective callee of a call/member chain and
// returns its first identifier, if any. A comma expression contributes only
// its right operand because that is the value JavaScript calls.
func ResolveFirstIdentifier(node *ast.Node) *ast.Node {
	return resolveFirstIdentifier(node, false)
}

// ResolveFirstIdentifierThroughTransparentExpressions resolves the first
// identifier while treating TypeScript's runtime-transparent expression
// wrappers as part of the surrounding call/member chain.
func ResolveFirstIdentifierThroughTransparentExpressions(node *ast.Node) *ast.Node {
	return resolveFirstIdentifier(node, true)
}

func resolveFirstIdentifier(node *ast.Node, throughTransparentExpressions bool) *ast.Node {
	mode := chainRootDefault
	if throughTransparentExpressions {
		mode = chainRootThroughTransparent
	}
	root, _ := resolveChainRootCounted(node, mode, nil, nil, nil)
	return root
}

func resolveChainRootNext(node *ast.Node, mode chainRootMode) (next *ast.Node, root *ast.Node, done bool) {
	switch node.Kind {
	case ast.KindParenthesizedExpression:
		return node.AsParenthesizedExpression().Expression, nil, false
	case ast.KindIdentifier:
		if node.AsIdentifier().Text == "" {
			return nil, nil, true
		}
		return nil, node, true
	case ast.KindCallExpression:
		return node.AsCallExpression().Expression, nil, false
	case ast.KindPropertyAccessExpression:
		return node.AsPropertyAccessExpression().Expression, nil, false
	case ast.KindElementAccessExpression:
		return node.AsElementAccessExpression().Expression, nil, false
	case ast.KindTaggedTemplateExpression:
		return node.AsTaggedTemplateExpression().Tag, nil, false
	case ast.KindBinaryExpression:
		if mode != chainRootMemberOnly {
			binary := node.AsBinaryExpression()
			if binary != nil && binary.OperatorToken != nil && binary.OperatorToken.Kind == ast.KindCommaToken {
				return binary.Right, nil, false
			}
		}
		return nil, nil, true
	default:
		if mode == chainRootThroughTransparent {
			if expression, ok := internalUtils.TransparentExpression(node); ok {
				return expression, nil, false
			}
		}
		return nil, nil, true
	}
}

func resolveChainRootCounted(
	node *ast.Node,
	mode chainRootMode,
	cache *FirstIdentifierCache,
	slot **FirstIdentifierCache,
	ctx *rule.RuleContext,
) (*ast.Node, int) {
	if node == nil {
		return nil, 0
	}
	if cache == nil && slot == nil {
		steps := 0
		for cur := node; cur != nil; {
			steps++
			next, root, done := resolveChainRootNext(cur, mode)
			if done {
				return root, steps
			}
			cur = next
		}
		return nil, steps
	}
	if node.Kind == ast.KindIdentifier {
		if node.AsIdentifier().Text == "" {
			return nil, 1
		}
		return node, 1
	}

	cacheMap := cache.mapForMode(mode)
	if cacheMap != nil {
		if root, ok := cacheMap[node]; ok {
			return root, 1
		}
	}

	next, root, done := resolveChainRootNext(node, mode)
	if done {
		return root, 1
	}
	if next == nil {
		return nil, 1
	}
	if next.Kind == ast.KindIdentifier {
		if next.AsIdentifier().Text == "" {
			return nil, 2
		}
		return next, 2
	}

	var stackBuf [8]*ast.Node
	visited := append(stackBuf[:0], node)
	sawChain := node.Kind == ast.KindCallExpression || node.Kind == ast.KindTaggedTemplateExpression
	steps := 1
	cur := next
	for cur != nil {
		steps++
		if cacheMap != nil {
			if cached, ok := cacheMap[cur]; ok {
				root = cached
				break
			}
		}
		n, r, finished := resolveChainRootNext(cur, mode)
		if finished {
			root = r
			break
		}
		if cur.Kind == ast.KindCallExpression || cur.Kind == ast.KindTaggedTemplateExpression {
			sawChain = true
		}
		visited = append(visited, cur)
		cur = n
	}

	if cacheMap != nil || ((cache != nil || slot != nil) && (sawChain || len(visited) >= 4)) {
		if cache == nil && slot != nil {
			if ctx != nil {
				cache = GetFirstIdentifierCache(*ctx)
			} else {
				cache = &FirstIdentifierCache{}
			}
			*slot = cache
			cacheMap = cache.mapForMode(mode)
		}
		if cache != nil {
			if cacheMap == nil {
				cacheMap = make(map[*ast.Node]*ast.Node, len(visited))
				cache.setMapForMode(mode, cacheMap)
			}
			for _, link := range visited {
				cacheMap[link] = root
			}
		}
	}
	return root, steps
}
