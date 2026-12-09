package prefer_optional_chain

import (
	"github.com/microsoft/TypeScript/tsc/shim/ast"
)

type NodeComparisonResult int

const (
	NodeComparisonInvalid NodeComparisonResult = iota
	NodeComparisonEqual
	NodeComparisonSubset
)

// skipDownwards unwraps NonNullExpression and ParenthesizedExpression wrappers.
// Reuses tsgo's SkipOuterExpressions for consistency with the compiler's semantics.
func skipDownwards(node *ast.Node) *ast.Node {
	return ast.SkipOuterExpressions(node, ast.OEKParentheses|ast.OEKNonNullAssertions)
}

// compareMemoThreshold defers map allocation until a single logical chain
// performs enough structural node comparisons to amortize it, keeping shallow
// chains like `a && a.b` at zero extra heap allocations.
const compareMemoThreshold = 16

type nodeComparator struct {
	calls int
	memo  map[[2]*ast.Node]NodeComparisonResult
}

func (c *nodeComparator) resetChain() {
	c.calls = 0
	if len(c.memo) > 512 {
		clear(c.memo)
	}
}

func (c *nodeComparator) compareNodes(nodeA *ast.Node, nodeB *ast.Node) NodeComparisonResult {
	a := skipDownwards(nodeA)
	b := skipDownwards(nodeB)

	key := [2]*ast.Node{a, b}
	if c.memo != nil {
		if cached, ok := c.memo[key]; ok {
			return cached
		}
	}

	c.calls++
	useMemo := c.memo != nil
	if !useMemo && c.calls > compareMemoThreshold {
		c.memo = make(map[[2]*ast.Node]NodeComparisonResult, 64)
		useMemo = true
	}

	res := c.compareNodesNormalized(a, b)
	if useMemo {
		c.memo[key] = res
	}
	return res
}

// chainSpineDepth counts PropertyAccess, ElementAccess, and CallExpression
// steps along node's left spine (unwrapping parentheses and non-null
// assertions via skipDownwards). Any pair (x, y) for which compareNodes returns
// NodeComparisonEqual has chainSpineDepth(x) == chainSpineDepth(y).
func chainSpineDepth(node *ast.Node) int {
	n := skipDownwards(node)
	depth := 0
	for {
		switch n.Kind {
		case ast.KindPropertyAccessExpression:
			depth++
			n = skipDownwards(n.AsPropertyAccessExpression().Expression)
		case ast.KindElementAccessExpression:
			depth++
			n = skipDownwards(n.AsElementAccessExpression().Expression)
		case ast.KindCallExpression:
			depth++
			n = skipDownwards(n.AsCallExpression().Expression)
		default:
			return depth
		}
	}
}

func (c *nodeComparator) compareNodesNormalized(a *ast.Node, b *ast.Node) NodeComparisonResult {
	if a.Kind != b.Kind {
		// Check if a is a prefix/subset of b's chain
		if c.isChainPrefix(a, b) {
			return NodeComparisonSubset
		}
		return NodeComparisonInvalid
	}

	switch a.Kind {
	case ast.KindIdentifier:
		if a.Text() == b.Text() {
			return NodeComparisonEqual
		}
		return NodeComparisonInvalid

	case ast.KindThisKeyword, ast.KindSuperKeyword,
		// Type keyword nodes used in type arguments (e.g., foo<string>()).
		// Two nodes of the same keyword kind are always structurally equal.
		ast.KindStringKeyword, ast.KindNumberKeyword, ast.KindBooleanKeyword,
		ast.KindAnyKeyword, ast.KindUnknownKeyword, ast.KindVoidKeyword,
		ast.KindNeverKeyword, ast.KindObjectKeyword, ast.KindUndefinedKeyword,
		ast.KindNullKeyword, ast.KindBigIntKeyword, ast.KindSymbolKeyword:
		return NodeComparisonEqual

	case ast.KindPropertyAccessExpression:
		propA := a.AsPropertyAccessExpression()
		propB := b.AsPropertyAccessExpression()

		// `b` is the node a `?.` would be written into, and TypeScript has no
		// syntax for optionally accessing a private member.
		if ast.IsPrivateIdentifier(propB.Name()) {
			return NodeComparisonInvalid
		}

		if propA.Name().Text() != propB.Name().Text() {
			// Names differ - but a might still be a prefix of b
			if c.isChainPrefix(a, b) {
				return NodeComparisonSubset
			}
			return NodeComparisonInvalid
		}

		// Parenthesized optional chains like (foo?.a).b have different semantics
		// from foo?.a.b because the parens break the optional chain propagation.
		if isParenthesizedOptionalChain(propA.Expression) != isParenthesizedOptionalChain(propB.Expression) {
			return NodeComparisonInvalid
		}

		exprResult := c.compareNodes(propA.Expression, propB.Expression)
		if exprResult != NodeComparisonEqual {
			// Names match but expressions differ (e.g., foo.x vs foo.y.x).
			// Don't propagate Subset — matching terminal names doesn't mean
			// one is a prefix of the other. Use isChainPrefix for a proper check.
			if c.isChainPrefix(a, b) {
				return NodeComparisonSubset
			}
			return NodeComparisonInvalid
		}
		return NodeComparisonEqual

	case ast.KindAwaitExpression:
		return c.compareNodes(a.AsAwaitExpression().Expression, b.AsAwaitExpression().Expression)

	case ast.KindElementAccessExpression:
		elemA := a.AsElementAccessExpression()
		elemB := b.AsElementAccessExpression()

		if isParenthesizedOptionalChain(elemA.Expression) != isParenthesizedOptionalChain(elemB.Expression) {
			return NodeComparisonInvalid
		}

		// Check if a is a prefix of b first (different arguments)
		argResult := c.compareNodes(elemA.ArgumentExpression, elemB.ArgumentExpression)
		if argResult != NodeComparisonEqual {
			if c.isChainPrefix(a, b) {
				return NodeComparisonSubset
			}
			return NodeComparisonInvalid
		}

		exprResult := c.compareNodes(elemA.Expression, elemB.Expression)
		if exprResult != NodeComparisonEqual {
			return exprResult
		}
		return NodeComparisonEqual

	case ast.KindCallExpression:
		callA := a.AsCallExpression()
		callB := b.AsCallExpression()

		if isParenthesizedOptionalChain(callA.Expression) != isParenthesizedOptionalChain(callB.Expression) {
			return NodeComparisonInvalid
		}

		// Compare type arguments (e.g., foo<a>() vs foo<a, b>())
		var typeArgsA, typeArgsB []*ast.Node
		if callA.TypeArguments != nil {
			typeArgsA = callA.TypeArguments.Nodes
		}
		if callB.TypeArguments != nil {
			typeArgsB = callB.TypeArguments.Nodes
		}
		if len(typeArgsA) != len(typeArgsB) {
			if c.isChainPrefix(a, b) {
				return NodeComparisonSubset
			}
			return NodeComparisonInvalid
		}
		for i := range typeArgsA {
			taResult := c.compareNodes(typeArgsA[i], typeArgsB[i])
			if taResult != NodeComparisonEqual {
				if c.isChainPrefix(a, b) {
					return NodeComparisonSubset
				}
				return NodeComparisonInvalid
			}
		}

		var argsA, argsB []*ast.Node
		if callA.Arguments != nil {
			argsA = callA.Arguments.Nodes
		}
		if callB.Arguments != nil {
			argsB = callB.Arguments.Nodes
		}
		if len(argsA) != len(argsB) {
			if c.isChainPrefix(a, b) {
				return NodeComparisonSubset
			}
			return NodeComparisonInvalid
		}

		for i := range argsA {
			argResult := c.compareNodes(argsA[i], argsB[i])
			if argResult != NodeComparisonEqual {
				if c.isChainPrefix(a, b) {
					return NodeComparisonSubset
				}
				return NodeComparisonInvalid
			}
		}

		exprResult := c.compareNodes(callA.Expression, callB.Expression)
		if exprResult != NodeComparisonEqual {
			return exprResult
		}
		return NodeComparisonEqual

	case ast.KindMetaProperty:
		// MetaProperty: new.target, import.meta
		metaA := a.AsMetaProperty()
		metaB := b.AsMetaProperty()
		if metaA.KeywordToken == metaB.KeywordToken &&
			metaA.Name().Text() == metaB.Name().Text() {
			return NodeComparisonEqual
		}
		return NodeComparisonInvalid

	case ast.KindTypeReference:
		refA := a.AsTypeReferenceNode()
		refB := b.AsTypeReferenceNode()
		nameResult := c.compareNodes(refA.TypeName, refB.TypeName)
		if nameResult != NodeComparisonEqual {
			return NodeComparisonInvalid
		}
		var typeArgsA, typeArgsB []*ast.Node
		if refA.TypeArguments != nil {
			typeArgsA = refA.TypeArguments.Nodes
		}
		if refB.TypeArguments != nil {
			typeArgsB = refB.TypeArguments.Nodes
		}
		if len(typeArgsA) != len(typeArgsB) {
			return NodeComparisonInvalid
		}
		for i := range typeArgsA {
			if c.compareNodes(typeArgsA[i], typeArgsB[i]) != NodeComparisonEqual {
				return NodeComparisonInvalid
			}
		}
		return NodeComparisonEqual

	case ast.KindQualifiedName:
		qualA := a.AsQualifiedName()
		qualB := b.AsQualifiedName()
		leftResult := c.compareNodes(qualA.Left, qualB.Left)
		if leftResult != NodeComparisonEqual {
			return NodeComparisonInvalid
		}
		return c.compareNodes(qualA.Right, qualB.Right)

	case ast.KindStringLiteral, ast.KindNumericLiteral, ast.KindNoSubstitutionTemplateLiteral:
		if a.Text() == b.Text() {
			return NodeComparisonEqual
		}
		return NodeComparisonInvalid

	case ast.KindBinaryExpression:
		binA := a.AsBinaryExpression()
		binB := b.AsBinaryExpression()
		if binA.OperatorToken.Kind != binB.OperatorToken.Kind {
			return NodeComparisonInvalid
		}
		if c.compareNodes(binA.Left, binB.Left) != NodeComparisonEqual {
			return NodeComparisonInvalid
		}
		return c.compareNodes(binA.Right, binB.Right)

	case ast.KindTypeOfExpression:
		return c.compareNodes(a.AsTypeOfExpression().Expression, b.AsTypeOfExpression().Expression)

	case ast.KindAsExpression:
		// Compare only the expression, ignore the type annotation
		return c.compareNodes(a.Expression(), b.Expression())

	case ast.KindTemplateExpression:
		teA := a.AsTemplateExpression()
		teB := b.AsTemplateExpression()
		// Compare template heads
		if teA.Head.Text() != teB.Head.Text() {
			return NodeComparisonInvalid
		}
		// Compare template spans
		var spansA, spansB []*ast.Node
		if teA.TemplateSpans != nil {
			spansA = teA.TemplateSpans.Nodes
		}
		if teB.TemplateSpans != nil {
			spansB = teB.TemplateSpans.Nodes
		}
		if len(spansA) != len(spansB) {
			return NodeComparisonInvalid
		}
		for i := range spansA {
			spanA := spansA[i].AsTemplateSpan()
			spanB := spansB[i].AsTemplateSpan()
			if c.compareNodes(spanA.Expression, spanB.Expression) != NodeComparisonEqual {
				return NodeComparisonInvalid
			}
			if spanA.Literal.Text() != spanB.Literal.Text() {
				return NodeComparisonInvalid
			}
		}
		return NodeComparisonEqual

	case ast.KindPrefixUnaryExpression:
		preA := a.AsPrefixUnaryExpression()
		preB := b.AsPrefixUnaryExpression()
		if preA.Operator != preB.Operator {
			return NodeComparisonInvalid
		}
		return c.compareNodes(preA.Operand, preB.Operand)

	case ast.KindNewExpression,
		ast.KindObjectLiteralExpression,
		ast.KindArrayLiteralExpression,
		ast.KindArrowFunction,
		ast.KindFunctionExpression,
		ast.KindYieldExpression:
		return NodeComparisonInvalid
	}

	return NodeComparisonInvalid
}

func (c *nodeComparator) isChainPrefix(prefix *ast.Node, chain *ast.Node) bool {
	p := skipDownwards(prefix)
	cur := skipDownwards(chain)

	// Only an expression that can itself head a chain can be a prefix of one,
	// so `this && this.foo` is left alone while `this.a && this.a.b` folds.
	switch p.Kind {
	case ast.KindIdentifier, ast.KindPropertyAccessExpression,
		ast.KindElementAccessExpression, ast.KindCallExpression, ast.KindMetaProperty:
	default:
		return false
	}

	prefixDepth := chainSpineDepth(p)
	candDepth := chainSpineDepth(cur)
	if candDepth <= prefixDepth {
		return false
	}

	// compareNodes(p, expr) == NodeComparisonEqual requires
	// chainSpineDepth(p) == chainSpineDepth(expr). Because each step down cur's
	// left spine decreases chainSpineDepth by 1, only the step at
	// steps == candDepth - prefixDepth can possibly match; earlier steps still
	// enforce the private-identifier and parenthesized-optional-chain guards.
	steps := candDepth - prefixDepth
	for step := 1; step <= steps; step++ {
		var expr *ast.Node
		switch cur.Kind {
		case ast.KindPropertyAccessExpression:
			prop := cur.AsPropertyAccessExpression()
			// A private member cannot take `?.`, so no prefix of it can be
			// folded into a chain that would have to pass through it.
			if ast.IsPrivateIdentifier(prop.Name()) || isParenthesizedOptionalChain(prop.Expression) {
				return false
			}
			expr = prop.Expression

		case ast.KindElementAccessExpression:
			elem := cur.AsElementAccessExpression()
			if isParenthesizedOptionalChain(elem.Expression) {
				return false
			}
			expr = elem.Expression

		case ast.KindCallExpression:
			call := cur.AsCallExpression()
			if isParenthesizedOptionalChain(call.Expression) {
				return false
			}
			expr = call.Expression

		default:
			return false
		}
		if step == steps {
			return c.compareNodes(p, expr) == NodeComparisonEqual
		}
		cur = skipDownwards(expr)
	}
	return false
}

// isParenthesizedOptionalChain checks if a node is a ParenthesizedExpression
// wrapping an optional chain access (e.g., `(foo?.bar)`). Parentheses break
// optional chain propagation, so `(foo?.a).b` has different semantics from
// `foo?.a.b` and they should not be compared as equal.
func isParenthesizedOptionalChain(node *ast.Node) bool {
	if !ast.IsParenthesizedExpression(node) {
		return false
	}
	inner := ast.SkipParentheses(node)
	return ast.IsOptionalChain(inner) && ast.IsOutermostOptionalChain(inner)
}
