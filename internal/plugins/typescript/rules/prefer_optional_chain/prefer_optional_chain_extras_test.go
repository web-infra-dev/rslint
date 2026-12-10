package prefer_optional_chain

import (
	"fmt"
	"math/rand/v2"
	"strconv"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func baselineCompareNodes(nodeA *ast.Node, nodeB *ast.Node) NodeComparisonResult {
	a := skipDownwards(nodeA)
	b := skipDownwards(nodeB)

	if a.Kind != b.Kind {
		if baselineIsChainPrefix(a, b) {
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
		ast.KindStringKeyword, ast.KindNumberKeyword, ast.KindBooleanKeyword,
		ast.KindAnyKeyword, ast.KindUnknownKeyword, ast.KindVoidKeyword,
		ast.KindNeverKeyword, ast.KindObjectKeyword, ast.KindUndefinedKeyword,
		ast.KindNullKeyword, ast.KindBigIntKeyword, ast.KindSymbolKeyword:
		return NodeComparisonEqual

	case ast.KindPropertyAccessExpression:
		propA := a.AsPropertyAccessExpression()
		propB := b.AsPropertyAccessExpression()
		if ast.IsPrivateIdentifier(propB.Name()) {
			return NodeComparisonInvalid
		}
		if propA.Name().Text() != propB.Name().Text() {
			if baselineIsChainPrefix(a, b) {
				return NodeComparisonSubset
			}
			return NodeComparisonInvalid
		}
		if isParenthesizedOptionalChain(propA.Expression) != isParenthesizedOptionalChain(propB.Expression) {
			return NodeComparisonInvalid
		}
		exprResult := baselineCompareNodes(propA.Expression, propB.Expression)
		if exprResult != NodeComparisonEqual {
			if baselineIsChainPrefix(a, b) {
				return NodeComparisonSubset
			}
			return NodeComparisonInvalid
		}
		return NodeComparisonEqual

	case ast.KindAwaitExpression:
		return baselineCompareNodes(a.AsAwaitExpression().Expression, b.AsAwaitExpression().Expression)

	case ast.KindElementAccessExpression:
		elemA := a.AsElementAccessExpression()
		elemB := b.AsElementAccessExpression()
		if isParenthesizedOptionalChain(elemA.Expression) != isParenthesizedOptionalChain(elemB.Expression) {
			return NodeComparisonInvalid
		}
		argResult := baselineCompareNodes(elemA.ArgumentExpression, elemB.ArgumentExpression)
		if argResult != NodeComparisonEqual {
			if baselineIsChainPrefix(a, b) {
				return NodeComparisonSubset
			}
			return NodeComparisonInvalid
		}
		exprResult := baselineCompareNodes(elemA.Expression, elemB.Expression)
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
		var typeArgsA, typeArgsB []*ast.Node
		if callA.TypeArguments != nil {
			typeArgsA = callA.TypeArguments.Nodes
		}
		if callB.TypeArguments != nil {
			typeArgsB = callB.TypeArguments.Nodes
		}
		if len(typeArgsA) != len(typeArgsB) {
			if baselineIsChainPrefix(a, b) {
				return NodeComparisonSubset
			}
			return NodeComparisonInvalid
		}
		for i := range typeArgsA {
			if baselineCompareNodes(typeArgsA[i], typeArgsB[i]) != NodeComparisonEqual {
				if baselineIsChainPrefix(a, b) {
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
			if baselineIsChainPrefix(a, b) {
				return NodeComparisonSubset
			}
			return NodeComparisonInvalid
		}
		for i := range argsA {
			if baselineCompareNodes(argsA[i], argsB[i]) != NodeComparisonEqual {
				if baselineIsChainPrefix(a, b) {
					return NodeComparisonSubset
				}
				return NodeComparisonInvalid
			}
		}
		exprResult := baselineCompareNodes(callA.Expression, callB.Expression)
		if exprResult != NodeComparisonEqual {
			return exprResult
		}
		return NodeComparisonEqual

	case ast.KindMetaProperty:
		metaA := a.AsMetaProperty()
		metaB := b.AsMetaProperty()
		if metaA.KeywordToken == metaB.KeywordToken && metaA.Name().Text() == metaB.Name().Text() {
			return NodeComparisonEqual
		}
		return NodeComparisonInvalid

	case ast.KindTypeReference:
		refA := a.AsTypeReferenceNode()
		refB := b.AsTypeReferenceNode()
		if baselineCompareNodes(refA.TypeName, refB.TypeName) != NodeComparisonEqual {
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
			if baselineCompareNodes(typeArgsA[i], typeArgsB[i]) != NodeComparisonEqual {
				return NodeComparisonInvalid
			}
		}
		return NodeComparisonEqual

	case ast.KindQualifiedName:
		qualA := a.AsQualifiedName()
		qualB := b.AsQualifiedName()
		if baselineCompareNodes(qualA.Left, qualB.Left) != NodeComparisonEqual {
			return NodeComparisonInvalid
		}
		return baselineCompareNodes(qualA.Right, qualB.Right)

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
		if baselineCompareNodes(binA.Left, binB.Left) != NodeComparisonEqual {
			return NodeComparisonInvalid
		}
		return baselineCompareNodes(binA.Right, binB.Right)

	case ast.KindTypeOfExpression:
		return baselineCompareNodes(a.AsTypeOfExpression().Expression, b.AsTypeOfExpression().Expression)

	case ast.KindAsExpression:
		return baselineCompareNodes(a.Expression(), b.Expression())

	case ast.KindTemplateExpression:
		teA := a.AsTemplateExpression()
		teB := b.AsTemplateExpression()
		if teA.Head.Text() != teB.Head.Text() {
			return NodeComparisonInvalid
		}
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
			if baselineCompareNodes(spanA.Expression, spanB.Expression) != NodeComparisonEqual {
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
		return baselineCompareNodes(preA.Operand, preB.Operand)
	}
	return NodeComparisonInvalid
}

func baselineIsChainPrefix(prefix *ast.Node, chain *ast.Node) bool {
	p := skipDownwards(prefix)
	c := skipDownwards(chain)
	switch p.Kind {
	case ast.KindIdentifier, ast.KindPropertyAccessExpression,
		ast.KindElementAccessExpression, ast.KindCallExpression, ast.KindMetaProperty:
	default:
		return false
	}
	for {
		switch c.Kind {
		case ast.KindPropertyAccessExpression:
			prop := c.AsPropertyAccessExpression()
			if ast.IsPrivateIdentifier(prop.Name()) || isParenthesizedOptionalChain(prop.Expression) {
				return false
			}
			if baselineCompareNodes(p, prop.Expression) == NodeComparisonEqual {
				return true
			}
			c = skipDownwards(prop.Expression)
			continue
		case ast.KindElementAccessExpression:
			elem := c.AsElementAccessExpression()
			if isParenthesizedOptionalChain(elem.Expression) {
				return false
			}
			if baselineCompareNodes(p, elem.Expression) == NodeComparisonEqual {
				return true
			}
			c = skipDownwards(elem.Expression)
			continue
		case ast.KindCallExpression:
			call := c.AsCallExpression()
			if isParenthesizedOptionalChain(call.Expression) {
				return false
			}
			if baselineCompareNodes(p, call.Expression) == NodeComparisonEqual {
				return true
			}
			c = skipDownwards(call.Expression)
			continue
		}
		break
	}
	return false
}

func generateRandomChainExpr(rng *rand.Rand, depth int) string {
	roots := []string{"foo", "bar", "this", "this.a", "import.meta", "(foo?.a)", "(foo as T)", "new Cls()"}
	expr := roots[rng.IntN(len(roots))]
	steps := rng.IntN(depth + 1)
	props := []string{"a", "b", "where", "#priv"}
	args := []string{"0", "1", "k", "foo.a", "a + 1", "`tpl${k}`", "!x", "typeof y"}
	for range steps {
		switch rng.IntN(5) {
		case 0:
			expr = expr + "." + props[rng.IntN(len(props))]
		case 1:
			expr = expr + "[" + args[rng.IntN(len(args))] + "]"
		case 2:
			if rng.IntN(3) == 0 {
				expr = expr + "<string, Box<N.T>>(" + args[rng.IntN(len(args))] + ")"
			} else {
				expr = expr + "(" + args[rng.IntN(len(args))] + ")"
			}
		case 3:
			expr = "(" + expr + ")!"
		case 4:
			if rng.IntN(2) == 0 {
				expr = "(" + expr + "?.a)"
			} else {
				expr = "(" + expr + " as AnyT)"
			}
		}
	}
	return expr
}

func parseExpressionList(tb testing.TB, exprs []string) []*ast.Node {
	tb.Helper()
	var sb strings.Builder
	sb.WriteString("class Host { #priv: any; async m() {\n")
	for _, e := range exprs {
		sb.WriteString("  void (")
		sb.WriteString(e)
		sb.WriteString(");\n")
	}
	sb.WriteString("} }\n")
	sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/diff.ts",
		PathKey:  "/diff.ts",
	}, sb.String(), core.ScriptKindTS)

	var nodes []*ast.Node
	var walk func(n *ast.Node) bool
	walk = func(n *ast.Node) bool {
		if n.Kind == ast.KindVoidExpression {
			nodes = append(nodes, ast.SkipParentheses(n.Expression()))
			return true
		}
		n.ForEachChild(walk)
		return false
	}
	sf.AsNode().ForEachChild(walk)
	if len(nodes) != len(exprs) {
		tb.Fatalf("parsed %d expressions, want %d", len(nodes), len(exprs))
	}
	return nodes
}

func TestCompareNodesDifferentialFuzz(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(0x1234abcd, 0x5678ef01))
	exprs := []string{
		"foo",
		"foo.a",
		"foo.a.b",
		"(foo?.a).b",
		"(foo?.a).b.b",
		"foo?.a.b",
		"foo.#priv",
		"foo.#priv.b",
		"foo.a.#priv.b",
		"foo!.a!()[0]!",
		"(foo as T).a",
		"(foo.a as T)",
		"(foo.a as U)",
		"this",
		"this.a",
		"this.a.b",
		"await foo.a",
		"q.where(x)",
		"q.where(x).where(x)",
		"q.where(x).where(y)",
	}
	for range 70 {
		exprs = append(exprs, generateRandomChainExpr(rng, 5))
	}

	nodes := parseExpressionList(t, exprs)
	warm := &nodeComparator{memo: make(map[[2]*ast.Node]memoComparisonEntry, 256)}

	for i, a := range nodes {
		for j, b := range nodes {
			want := baselineCompareNodes(a, b)
			var cold nodeComparator
			if gotCold := cold.compareNodes(a, b); gotCold != want {
				t.Fatalf("cold compareNodes(%q, %q) = %v, want %v", exprs[i], exprs[j], gotCold, want)
			}
			if gotWarm := warm.compareNodes(a, b); gotWarm != want {
				t.Fatalf("warm compareNodes(%q, %q) = %v, want %v", exprs[i], exprs[j], gotWarm, want)
			}
		}
	}
}

func TestPreferOptionalChainDeepBuilderWhere12(t *testing.T) {
	var validChain, foldChain, foldOut strings.Builder
	validChain.WriteString("declare const q1: any, q2: any;\n")
	foldChain.WriteString("declare const q: any;\n")
	foldOut.WriteString("declare const q: any;\n")

	var cur1, cur2, curFold strings.Builder
	cur1.WriteString("q1")
	cur2.WriteString("q2")
	curFold.WriteString("q")
	foldOut.WriteString("q")

	var validParts, foldParts []string
	for i := range 12 {
		if i%2 == 0 {
			fmt.Fprintf(&cur1, ".where(x%d)", i)
			validParts = append(validParts, cur1.String())
		} else {
			fmt.Fprintf(&cur2, ".where(x%d)", i)
			validParts = append(validParts, cur2.String())
		}
		foldParts = append(foldParts, curFold.String())
		fmt.Fprintf(&curFold, ".where(%d)", i)
		fmt.Fprintf(&foldOut, "?.where(%d)", i)
	}
	foldParts = append(foldParts, curFold.String())

	for i := range 12 {
		fmt.Fprintf(&validChain, "declare const x%d: any;\n", i)
	}
	validChain.WriteString(strings.Join(validParts, " && ") + ";")
	foldChain.WriteString(strings.Join(foldParts, " && ") + ";")
	foldOut.WriteString(";")

	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&PreferOptionalChainRule,
		[]rule_tester.ValidTestCase{
			{Code: validChain.String()},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code:   foldChain.String(),
				Output: []string{foldOut.String()},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "preferOptionalChain"},
				},
			},
		},
	)
}

func BenchmarkCompareNodesShallow(b *testing.B) {
	nodes := parseExpressionList(b, []string{"a", "a.b"})
	a, ab := nodes[0], nodes[1]
	var comp nodeComparator
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		comp.resetChain()
		if comp.compareNodes(a, ab) != NodeComparisonSubset {
			b.Fatal("unexpected comparison result")
		}
	}
}

func BenchmarkCompareNodesDeepLeftVsBareRight(b *testing.B) {
	deep := "source" + strings.Repeat(".next", 128)
	nodes := parseExpressionList(b, []string{deep, "enabled"})
	left, right := nodes[0], nodes[1]
	var comp nodeComparator
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		comp.resetChain()
		if comp.compareNodes(left, right) != NodeComparisonInvalid {
			b.Fatal("unexpected comparison result")
		}
	}
}

func BenchmarkCompareNodesEqualDepthMismatchedRoots(b *testing.B) {
	for _, depth := range []int{128, 256} {
		b.Run(strconv.Itoa(depth), func(b *testing.B) {
			suffix := strings.Repeat(".next", depth)
			nodes := parseExpressionList(b, []string{"left" + suffix, "right" + suffix})
			left, right := nodes[0], nodes[1]
			var comp nodeComparator
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				comp.resetChain()
				if comp.compareNodes(left, right) != NodeComparisonInvalid {
					b.Fatal("unexpected comparison result")
				}
			}
		})
	}
}

func BenchmarkCompareNodesDeepWhere12(b *testing.B) {
	var e1, e2 strings.Builder
	e1.WriteString("q1")
	e2.WriteString("q2")
	for i := range 12 {
		fmt.Fprintf(&e1, ".where(f.arg%d(x + %d))", i, i)
		fmt.Fprintf(&e2, ".where(f.arg%d(x + %d))", i, i)
	}
	e2.WriteString(".where(f.last(x))")
	nodes := parseExpressionList(b, []string{e1.String(), e2.String()})
	n1, n2 := nodes[0], nodes[1]

	var comp nodeComparator
	b.Run("cold_per_file", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			var cold nodeComparator
			if cold.compareNodes(n1, n2) != NodeComparisonInvalid {
				b.Fatal("unexpected comparison result")
			}
		}
	})
	b.Run("warm_same_file", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			comp.resetChain()
			if comp.compareNodes(n1, n2) != NodeComparisonInvalid {
				b.Fatal("unexpected comparison result")
			}
		}
	})
}
