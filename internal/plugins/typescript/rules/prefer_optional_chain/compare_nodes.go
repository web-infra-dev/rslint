package prefer_optional_chain

import (
	"slices"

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

// Only comparisons whose result propagates to the caller may look for a
// prefix. Keys, arguments and named property receivers require
// equality. Recursing into prefix searches there repeats the same subtrees.
func compareNodes(a, b *ast.Node) NodeComparisonResult {
	return compareExpressions(a, b, true)
}

func nodesEqual(a, b *ast.Node) bool {
	return compareExpressions(a, b, false) == NodeComparisonEqual
}

func compareExpressions(nodeA, nodeB *ast.Node, allowPrefix bool) NodeComparisonResult {
	a, b := skipDownwards(nodeA), skipDownwards(nodeB)
	if a.Kind != b.Kind {
		return comparePrefix(a, b, allowPrefix)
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

		if propA.Name().Text() == propB.Name().Text() {
			if isParenthesizedOptionalChain(propA.Expression) != isParenthesizedOptionalChain(propB.Expression) {
				return NodeComparisonInvalid
			}
			if nodesEqual(propA.Expression, propB.Expression) {
				return NodeComparisonEqual
			}
		}
		return comparePrefix(a, b, allowPrefix)

	case ast.KindAwaitExpression, ast.KindTypeOfExpression, ast.KindAsExpression:
		return compareExpressions(a.Expression(), b.Expression(), allowPrefix)

	case ast.KindElementAccessExpression, ast.KindCallExpression:
		if isParenthesizedOptionalChain(a.Expression()) != isParenthesizedOptionalChain(b.Expression()) {
			return NodeComparisonInvalid
		}
		if !sameArguments(a, b) {
			return comparePrefix(a, b, allowPrefix)
		}
		// Preserve the receiver result, including Subset, for equal
		// computed accesses and calls.
		return compareExpressions(a.Expression(), b.Expression(), allowPrefix)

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
		if !nodesEqual(refA.TypeName, refB.TypeName) || !slices.EqualFunc(a.TypeArguments(), b.TypeArguments(), nodesEqual) {
			return NodeComparisonInvalid
		}
		return NodeComparisonEqual

	case ast.KindQualifiedName:
		qualA := a.AsQualifiedName()
		qualB := b.AsQualifiedName()
		if !nodesEqual(qualA.Left, qualB.Left) {
			return NodeComparisonInvalid
		}
		return compareExpressions(qualA.Right, qualB.Right, allowPrefix)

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
		if !nodesEqual(binA.Left, binB.Left) {
			return NodeComparisonInvalid
		}
		return compareExpressions(binA.Right, binB.Right, allowPrefix)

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
			if !nodesEqual(spanA.Expression, spanB.Expression) {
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
		return compareExpressions(preA.Operand, preB.Operand, allowPrefix)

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

func sameArguments(a, b *ast.Node) bool {
	if ast.IsElementAccessExpression(a) {
		return nodesEqual(a.AsElementAccessExpression().ArgumentExpression, b.AsElementAccessExpression().ArgumentExpression)
	}
	return slices.EqualFunc(a.TypeArguments(), b.TypeArguments(), nodesEqual) &&
		slices.EqualFunc(a.Arguments(), b.Arguments(), nodesEqual)
}

// Each access or call adds exactly one link. Only the receiver at the
// prefix's depth can be equal. Align once, checking every link that the
// optional chain would cross, then compare for equality without searching
// for another prefix.
func comparePrefix(prefix, chain *ast.Node, allowPrefix bool) NodeComparisonResult {
	if !allowPrefix || !isChainLink(chain) {
		return NodeComparisonInvalid
	}
	if !canBePrefix(prefix) {
		return NodeComparisonInvalid
	}

	extra := chainDepth(chain)
	for n := prefix; isChainLink(n); n = skipDownwards(n.Expression()) {
		extra--
		if extra == 0 {
			return NodeComparisonInvalid
		}
	}
	for range extra {
		if ast.IsPropertyAccessExpression(chain) && ast.IsPrivateIdentifier(chain.Name()) {
			return NodeComparisonInvalid
		}
		receiver := chain.Expression()
		if isParenthesizedOptionalChain(receiver) {
			return NodeComparisonInvalid
		}
		chain = skipDownwards(receiver)
	}
	if nodesEqual(prefix, chain) {
		return NodeComparisonSubset
	}
	return NodeComparisonInvalid
}

func canBePrefix(n *ast.Node) bool {
	return isChainLink(n) || ast.IsIdentifier(n) || n.Kind == ast.KindMetaProperty
}

func isChainLink(n *ast.Node) bool {
	return ast.IsAccessExpression(n) || ast.IsCallExpression(n)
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
