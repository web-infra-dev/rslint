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

// spineDepthInfo records either the exact left-spine depth of a node
// (exact == true) or a proven lower bound (exact == false, trueDepth >= min).
type spineDepthInfo struct {
	min   int
	exact bool
}

type memoComparisonEntry struct {
	res    NodeComparisonResult
	infoA  spineDepthInfo
	depthB int
}

// compareMemoThreshold defers map allocation until a single top-level
// comparison performs multiple aligned prefix checks (alignedCalls >= 2) and
// enough recursive comparisons that sub-expression pairs can overlap, keeping
// ordinary 2-operand prefixes and N-operand prefix ladders (`a && a.b && a.b.c ...`)
// on the direct zero-allocation path.
const compareMemoThreshold = 16

type nodeComparator struct {
	calls               int
	alignedCalls        int
	spineStackDepth     int
	alignmentSteps      int
	memoWrites          int
	memoHits            int
	memoActive          bool
	memo                map[[2]*ast.Node]memoComparisonEntry
	spineNodes          []*ast.Node
	spineNearestInvalid []int
}

func (c *nodeComparator) resetComparison() {
	c.calls = 0
	c.alignedCalls = 0
	c.spineStackDepth = 0
	c.memoActive = false
	c.spineNodes = c.spineNodes[:0]
	c.spineNearestInvalid = c.spineNearestInvalid[:0]
}

func (c *nodeComparator) resetChain() {
	c.resetComparison()
	c.alignmentSteps = 0
	c.memoWrites = 0
	c.memoHits = 0
}

func (c *nodeComparator) shouldActivateMemo() bool {
	return c.alignedCalls >= 2 && c.calls > compareMemoThreshold
}

func (c *nodeComparator) activateMemo() {
	if c.memoActive {
		return
	}
	c.memoActive = true
	if c.memo == nil {
		c.memo = make(map[[2]*ast.Node]memoComparisonEntry)
	} else {
		clear(c.memo)
	}
}

func isChainSpineNode(n *ast.Node) bool {
	switch n.Kind {
	case ast.KindPropertyAccessExpression,
		ast.KindElementAccessExpression,
		ast.KindCallExpression:
		return true
	default:
		return false
	}
}

func (c *nodeComparator) compareNodes(nodeA *ast.Node, nodeB *ast.Node) NodeComparisonResult {
	c.resetComparison()
	res, _, _ := c.compareNodesInternal(nodeA, nodeB, spineDepthInfo{}, -1)
	return res
}

func (c *nodeComparator) compareSubNodes(nodeA *ast.Node, nodeB *ast.Node) NodeComparisonResult {
	res, _, _ := c.compareNodesInternal(nodeA, nodeB, spineDepthInfo{}, -1)
	return res
}

func (c *nodeComparator) compareSpineReceivers(
	exprA *ast.Node,
	exprB *ast.Node,
	infoA *spineDepthInfo,
	depthB *int,
) NodeComparisonResult {
	var childHintA spineDepthInfo
	if infoA.min > 0 {
		childHintA = spineDepthInfo{min: infoA.min - 1, exact: infoA.exact}
	}
	childHintB := -1
	if *depthB > 0 {
		childHintB = *depthB - 1
	}
	c.spineStackDepth++
	res, gotChildA, gotChildB := c.compareNodesInternal(exprA, exprB, childHintA, childHintB)
	c.spineStackDepth--
	*infoA = spineDepthInfo{min: gotChildA.min + 1, exact: gotChildA.exact}
	if gotChildB >= 0 {
		*depthB = gotChildB + 1
	}
	return res
}

func (c *nodeComparator) compareNodesInternal(
	nodeA *ast.Node,
	nodeB *ast.Node,
	infoA spineDepthInfo,
	depthB int,
) (NodeComparisonResult, spineDepthInfo, int) {
	a := skipDownwards(nodeA)
	b := skipDownwards(nodeB)

	if !isChainSpineNode(a) {
		infoA = spineDepthInfo{min: 0, exact: true}
	} else if infoA.min < 1 {
		infoA = spineDepthInfo{min: 1, exact: false}
	}
	if !isChainSpineNode(b) {
		depthB = 0
	}

	key := [2]*ast.Node{a, b}
	if c.memoActive {
		if cached, ok := c.memo[key]; ok {
			c.memoHits++
			outA := cached.infoA
			if infoA.exact || infoA.min > outA.min {
				outA = infoA
			}
			outB := cached.depthB
			if depthB >= 0 {
				outB = depthB
			}
			return cached.res, outA, outB
		}
	}

	c.calls++
	if !c.memoActive && c.shouldActivateMemo() {
		c.activateMemo()
	}

	res := c.compareNodesNormalized(a, b, &infoA, &depthB)
	if c.memoActive {
		c.memoWrites++
		c.memo[key] = memoComparisonEntry{
			res:    res,
			infoA:  infoA,
			depthB: depthB,
		}
	}
	return res, infoA, depthB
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

// chainSpineDepthUpTo walks at most limit + 1 steps along node's left spine.
// When node's spine exceeds limit, it stops immediately and returns
// {min: limit + 1, exact: false}.
func chainSpineDepthUpTo(node *ast.Node, limit int) spineDepthInfo {
	n := skipDownwards(node)
	depth := 0
	for {
		switch n.Kind {
		case ast.KindPropertyAccessExpression:
			depth++
			if depth > limit {
				return spineDepthInfo{min: depth, exact: false}
			}
			n = skipDownwards(n.AsPropertyAccessExpression().Expression)
		case ast.KindElementAccessExpression:
			depth++
			if depth > limit {
				return spineDepthInfo{min: depth, exact: false}
			}
			n = skipDownwards(n.AsElementAccessExpression().Expression)
		case ast.KindCallExpression:
			depth++
			if depth > limit {
				return spineDepthInfo{min: depth, exact: false}
			}
			n = skipDownwards(n.AsCallExpression().Expression)
		default:
			return spineDepthInfo{min: depth, exact: true}
		}
	}
}

func (c *nodeComparator) compareNodesNormalized(
	a *ast.Node,
	b *ast.Node,
	infoA *spineDepthInfo,
	depthB *int,
) NodeComparisonResult {
	if a.Kind != b.Kind {
		// Check if a is a prefix/subset of b's chain
		if c.isChainPrefixWithDepth(a, b, infoA, depthB) {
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
			if c.isChainPrefixWithDepth(a, b, infoA, depthB) {
				return NodeComparisonSubset
			}
			return NodeComparisonInvalid
		}

		// Parenthesized optional chains like (foo?.a).b have different semantics
		// from foo?.a.b because the parens break the optional chain propagation.
		if isParenthesizedOptionalChain(propA.Expression) != isParenthesizedOptionalChain(propB.Expression) {
			return NodeComparisonInvalid
		}

		exprResult := c.compareSpineReceivers(propA.Expression, propB.Expression, infoA, depthB)
		if exprResult != NodeComparisonEqual {
			// Names match but expressions differ (e.g., foo.x vs foo.y.x).
			// Don't propagate Subset — matching terminal names doesn't mean
			// one is a prefix of the other. Use isChainPrefixWithDepth for a proper check.
			if c.isChainPrefixWithDepth(a, b, infoA, depthB) {
				return NodeComparisonSubset
			}
			return NodeComparisonInvalid
		}
		return NodeComparisonEqual

	case ast.KindAwaitExpression:
		return c.compareSubNodes(a.AsAwaitExpression().Expression, b.AsAwaitExpression().Expression)

	case ast.KindElementAccessExpression:
		elemA := a.AsElementAccessExpression()
		elemB := b.AsElementAccessExpression()

		if isParenthesizedOptionalChain(elemA.Expression) != isParenthesizedOptionalChain(elemB.Expression) {
			return NodeComparisonInvalid
		}

		// Check if a is a prefix of b first (different arguments)
		argResult := c.compareSubNodes(elemA.ArgumentExpression, elemB.ArgumentExpression)
		if argResult != NodeComparisonEqual {
			if c.isChainPrefixWithDepth(a, b, infoA, depthB) {
				return NodeComparisonSubset
			}
			return NodeComparisonInvalid
		}

		exprResult := c.compareSpineReceivers(elemA.Expression, elemB.Expression, infoA, depthB)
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
			if c.isChainPrefixWithDepth(a, b, infoA, depthB) {
				return NodeComparisonSubset
			}
			return NodeComparisonInvalid
		}
		for i := range typeArgsA {
			taResult := c.compareSubNodes(typeArgsA[i], typeArgsB[i])
			if taResult != NodeComparisonEqual {
				if c.isChainPrefixWithDepth(a, b, infoA, depthB) {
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
			if c.isChainPrefixWithDepth(a, b, infoA, depthB) {
				return NodeComparisonSubset
			}
			return NodeComparisonInvalid
		}

		for i := range argsA {
			argResult := c.compareSubNodes(argsA[i], argsB[i])
			if argResult != NodeComparisonEqual {
				if c.isChainPrefixWithDepth(a, b, infoA, depthB) {
					return NodeComparisonSubset
				}
				return NodeComparisonInvalid
			}
		}

		exprResult := c.compareSpineReceivers(callA.Expression, callB.Expression, infoA, depthB)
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
		nameResult := c.compareSubNodes(refA.TypeName, refB.TypeName)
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
			if c.compareSubNodes(typeArgsA[i], typeArgsB[i]) != NodeComparisonEqual {
				return NodeComparisonInvalid
			}
		}
		return NodeComparisonEqual

	case ast.KindQualifiedName:
		qualA := a.AsQualifiedName()
		qualB := b.AsQualifiedName()
		leftResult := c.compareSubNodes(qualA.Left, qualB.Left)
		if leftResult != NodeComparisonEqual {
			return NodeComparisonInvalid
		}
		return c.compareSubNodes(qualA.Right, qualB.Right)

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
		if c.compareSubNodes(binA.Left, binB.Left) != NodeComparisonEqual {
			return NodeComparisonInvalid
		}
		return c.compareSubNodes(binA.Right, binB.Right)

	case ast.KindTypeOfExpression:
		return c.compareSubNodes(a.AsTypeOfExpression().Expression, b.AsTypeOfExpression().Expression)

	case ast.KindAsExpression:
		// Compare only the expression, ignore the type annotation
		return c.compareSubNodes(a.Expression(), b.Expression())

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
			if c.compareSubNodes(spanA.Expression, spanB.Expression) != NodeComparisonEqual {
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
		return c.compareSubNodes(preA.Operand, preB.Operand)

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

// spineStepReceiver inspects one chain-spine link and reports its receiver
// expression and whether folding `?.` across this link is syntactically and
// semantically valid (no private member access and no parenthesized outermost
// optional chain).
func spineStepReceiver(cur *ast.Node) (*ast.Node, bool) {
	switch cur.Kind {
	case ast.KindPropertyAccessExpression:
		prop := cur.AsPropertyAccessExpression()
		if ast.IsPrivateIdentifier(prop.Name()) || isParenthesizedOptionalChain(prop.Expression) {
			return prop.Expression, false
		}
		return prop.Expression, true
	case ast.KindElementAccessExpression:
		elem := cur.AsElementAccessExpression()
		if isParenthesizedOptionalChain(elem.Expression) {
			return elem.Expression, false
		}
		return elem.Expression, true
	case ast.KindCallExpression:
		call := cur.AsCallExpression()
		if isParenthesizedOptionalChain(call.Expression) {
			return call.Expression, false
		}
		return call.Expression, true
	default:
		return nil, false
	}
}

// ensureRightSpineIndexed materializes or extends cur's left spine [0..depthB]
// in O(1) amortized time per link when unwinding up the same right-hand chain,
// recording the deepest invalid link <= d in spineNearestInvalid[d] so each
// subsequent alignment query answers both guard validity and aligned-node
// lookup in O(1) without re-walking depthB - depthA links.
func (c *nodeComparator) ensureRightSpineIndexed(cur *ast.Node, depthB int) {
	if len(c.spineNodes) > depthB && c.spineNodes[depthB] == cur {
		return
	}
	if len(c.spineNodes) == depthB && depthB > 0 {
		expr, valid := spineStepReceiver(cur)
		if expr != nil && skipDownwards(expr) == c.spineNodes[depthB-1] {
			c.alignmentSteps++
			inv := c.spineNearestInvalid[depthB-1]
			if !valid {
				inv = depthB
			}
			c.spineNodes = append(c.spineNodes, cur)
			c.spineNearestInvalid = append(c.spineNearestInvalid, inv)
			return
		}
	}

	needed := depthB + 1
	if cap(c.spineNodes) < needed {
		allocCap := max(2*needed, 32)
		c.spineNodes = make([]*ast.Node, needed, allocCap)
		c.spineNearestInvalid = make([]int, needed, allocCap)
	} else {
		c.spineNodes = c.spineNodes[:needed]
		c.spineNearestInvalid = c.spineNearestInvalid[:needed]
	}

	n := cur
	for d := depthB; d >= 1; d-- {
		c.alignmentSteps++
		c.spineNodes[d] = n
		expr, valid := spineStepReceiver(n)
		if valid {
			c.spineNearestInvalid[d] = 0
		} else {
			c.spineNearestInvalid[d] = d
		}
		n = skipDownwards(expr)
	}
	c.spineNodes[0] = n
	c.spineNearestInvalid[0] = 0
	for d := 1; d <= depthB; d++ {
		if c.spineNearestInvalid[d] < c.spineNearestInvalid[d-1] {
			c.spineNearestInvalid[d] = c.spineNearestInvalid[d-1]
		}
	}
}

// isChainPrefixWithDepth checks whether unwrapped node p is a strict chain
// prefix of unwrapped node cur, checking cur's spine kind/depth first and
// reusing/updating (*infoA, *depthB) and the indexed right spine so neither
// deep-left vs shallow-right, equal-depth, nor asymmetric D vs 2D chains
// re-walk spine links quadratically.
func (c *nodeComparator) isChainPrefixWithDepth(
	p *ast.Node,
	cur *ast.Node,
	infoA *spineDepthInfo,
	depthB *int,
) bool {
	// Only an expression that can itself head a chain can be a prefix of one,
	// so `this && this.foo` is left alone while `this.a && this.a.b` folds.
	switch p.Kind {
	case ast.KindIdentifier, ast.KindPropertyAccessExpression,
		ast.KindElementAccessExpression, ast.KindCallExpression, ast.KindMetaProperty:
	default:
		return false
	}

	// Check the right operand first: a non-chain node (depth 0, e.g. bare
	// identifier `enabled` in `source.next... && enabled`) has no receiver and
	// can never have p as a strict prefix.
	if *depthB == 0 || !isChainSpineNode(cur) {
		*depthB = 0
		return false
	}
	if *depthB < 0 {
		*depthB = chainSpineDepth(cur)
	}
	if infoA.min >= *depthB {
		return false
	}
	if !infoA.exact {
		*infoA = chainSpineDepthUpTo(p, *depthB-1)
		if infoA.min >= *depthB {
			return false
		}
	}

	// compareNodes(p, expr) == NodeComparisonEqual requires
	// chainSpineDepth(p) == chainSpineDepth(expr). Because each step down cur's
	// left spine decreases chainSpineDepth by 1, only the node at depth
	// infoA.min can possibly match.
	//
	// When spineStackDepth == 0 (no enclosing compareSpineReceivers frame on the
	// call stack, e.g. `user && user.a.b.c.d.e` or `a.b && a.b.c.d.e`), no
	// caller will unwind onto cur's ancestors, so walking `steps` directly is
	// strictly cheaper and avoids allocating a spine index slice.
	steps := *depthB - infoA.min
	if (steps <= 2 || (c.spineStackDepth == 0 && len(c.spineNodes) == 0)) &&
		(len(c.spineNodes) <= *depthB || c.spineNodes[*depthB] != cur) {
		for step := 1; step <= steps; step++ {
			c.alignmentSteps++
			expr, valid := spineStepReceiver(cur)
			if !valid {
				return false
			}
			if step == steps {
				c.alignedCalls++
				if !c.memoActive && c.shouldActivateMemo() {
					c.activateMemo()
				}
				res, _, _ := c.compareNodesInternal(p, expr, *infoA, infoA.min)
				return res == NodeComparisonEqual
			}
			cur = skipDownwards(expr)
		}
		return false
	}

	c.ensureRightSpineIndexed(cur, *depthB)
	if c.spineNearestInvalid[*depthB] > infoA.min {
		return false
	}
	aligned := c.spineNodes[infoA.min]
	c.alignedCalls++
	if !c.memoActive && c.shouldActivateMemo() {
		c.activateMemo()
	}
	res, _, _ := c.compareNodesInternal(p, aligned, *infoA, infoA.min)
	return res == NodeComparisonEqual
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
