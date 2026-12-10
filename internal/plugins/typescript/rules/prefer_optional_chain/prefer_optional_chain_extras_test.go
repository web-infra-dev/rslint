package prefer_optional_chain

import (
	"context"
	"fmt"
	"math/rand/v2"
	"strconv"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule"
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
	warm := &nodeComparator{
		memoActive: true,
		memo:       make(map[[2]*ast.Node]memoComparisonEntry, 256),
	}
	var reused nodeComparator

	for i, a := range nodes {
		for j, b := range nodes {
			want := baselineCompareNodes(a, b)
			var cold nodeComparator
			if gotCold := cold.compareNodes(a, b); gotCold != want {
				t.Fatalf("cold compareNodes(%q, %q) = %v, want %v", exprs[i], exprs[j], gotCold, want)
			}
			if gotWarm := warm.compareSubNodes(a, b); gotWarm != want {
				t.Fatalf("warm compareSubNodes(%q, %q) = %v, want %v", exprs[i], exprs[j], gotWarm, want)
			}
			reused.resetChain()
			if gotReused := reused.compareNodes(a, b); gotReused != want {
				t.Fatalf("reused compareNodes(%q, %q) = %v, want %v", exprs[i], exprs[j], gotReused, want)
			}
		}
	}
}

func TestCompareNodesAsymmetricDepthAndMemoScope(t *testing.T) {
	// 1. Asymmetric D vs 2D chains (`left.next...(D) && right.next...(2D)`) must
	// traverse right's spine linearly (2D alignment steps total, not D*(D+1)).
	for _, d := range []int{64, 128, 256} {
		nodes := parseExpressionList(t, []string{
			"left" + strings.Repeat(".next", d),
			"right" + strings.Repeat(".next", 2*d),
		})
		var comp nodeComparator
		comp.resetChain()
		if got := comp.compareNodes(nodes[0], nodes[1]); got != NodeComparisonInvalid {
			t.Fatalf("depth %d/%d: compareNodes = %v, want Invalid", d, 2*d, got)
		}
		if comp.alignmentSteps > 2*d {
			t.Fatalf("depth %d/%d: alignmentSteps = %d, want <= %d (strictly O(D))", d, 2*d, comp.alignmentSteps, 2*d)
		}
	}

	// 2. One deep chain at the top of a file must not leave memoization active
	// for subsequent independent shallow chains after resetChain().
	deepNodes := parseExpressionList(t, []string{
		"left" + strings.Repeat(".next", 16),
		"right" + strings.Repeat(".next", 32),
	})
	shallowNodes := parseExpressionList(t, []string{"user0", "user0.name", "user1", "user1.name"})

	var comp nodeComparator
	comp.resetChain()
	if comp.compareNodes(deepNodes[0], deepNodes[1]) != NodeComparisonInvalid {
		t.Fatal("expected Invalid on deep 16/32 comparison")
	}
	if !comp.memoActive || len(comp.memo) == 0 {
		t.Fatal("expected deep 16/32 comparison to activate memo")
	}
	deepMemoEntries := len(comp.memo)

	for i := 0; i < len(shallowNodes); i += 2 {
		comp.resetChain()
		if comp.compareNodes(shallowNodes[i], shallowNodes[i+1]) != NodeComparisonSubset {
			t.Fatal("expected Subset on shallow comparison")
		}
		if comp.memoActive {
			t.Fatal("expected shallow comparison after resetChain() to keep memoActive == false")
		}
		if len(comp.memo) != deepMemoEntries {
			t.Fatalf("shallow comparison wrote to memo: len = %d, want %d", len(comp.memo), deepMemoEntries)
		}
	}

	// 3. Ordinary optional-chain prefixes on a fresh comparator must allocate 0 B
	// (0 spine index slots and 0 memo entries).
	for _, exprPair := range [][2]string{
		{"user", "user.profile.name"},
		{"user", "user.profile.name.first"},
		{"user", "user.profile.account.contact.name.first"},
		{"user.profile.account.contact.name", "user.profile.account.contact.name.first"},
	} {
		pairNodes := parseExpressionList(t, []string{exprPair[0], exprPair[1]})
		var fresh nodeComparator
		if fresh.compareNodes(pairNodes[0], pairNodes[1]) != NodeComparisonSubset {
			t.Fatalf("compareNodes(%q, %q) != Subset", exprPair[0], exprPair[1])
		}
		if cap(fresh.spineNodes) != 0 || fresh.memoActive || fresh.memo != nil {
			t.Fatalf("ordinary prefix (%q, %q) allocated spine/memo state (spineCap=%d memoActive=%v memo=%v)",
				exprPair[0], exprPair[1], cap(fresh.spineNodes), fresh.memoActive, fresh.memo != nil)
		}
		if allocs := testing.AllocsPerRun(100, func() {
			var c nodeComparator
			if c.compareNodes(pairNodes[0], pairNodes[1]) != NodeComparisonSubset {
				t.Fatal("expected Subset")
			}
		}); allocs != 0 {
			t.Fatalf("ordinary prefix (%q, %q) allocated %v allocs/op on fresh comparator, want 0",
				exprPair[0], exprPair[1], allocs)
		}
	}

	// 4. Successive prefix ladders (`user && user.p1 && user.p1.p2 && ...`)
	// compare disjoint operand subtrees and must keep memoization inactive with
	// zero cache writes and zero comparator allocations across 4..24 operands.
	for _, count := range []int{4, 6, 8, 12, 24} {
		exprs := buildOperandLadderExprs(count)
		ladderNodes := parseExpressionList(t, exprs)
		if allocs := testing.AllocsPerRun(50, func() {
			var ladderComp nodeComparator
			ladderComp.resetChain()
			for i := range len(ladderNodes) - 1 {
				if ladderComp.compareNodes(ladderNodes[i], ladderNodes[i+1]) != NodeComparisonSubset {
					t.Fatalf("count=%d step=%d: expected Subset", count, i)
				}
			}
			if ladderComp.memoActive || ladderComp.memo != nil || ladderComp.memoWrites != 0 || ladderComp.memoHits != 0 {
				t.Fatalf("count=%d: unexpected memo state (active=%v writes=%d hits=%d)",
					count, ladderComp.memoActive, ladderComp.memoWrites, ladderComp.memoHits)
			}
		}); allocs != 0 {
			t.Fatalf("count=%d operand ladder allocated %v allocs/op, want 0", count, allocs)
		}

		code, _ := buildTypedOperandLadderSource(count)
		rawProg, sf, err := rule_tester.NewProgramHelper(fixtures.GetRootDir()).CreateTestProgram(code, "file.ts", "tsconfig.json")
		if err != nil {
			t.Fatalf("count=%d CreateTestProgram: %v", count, err)
		}
		tc, done := rawProg.GetTypeChecker(context.Background())
		var topBinary *ast.Node
		var findTopBinary func(*ast.Node) bool
		findTopBinary = func(n *ast.Node) bool {
			if n.Kind == ast.KindBinaryExpression && n.AsBinaryExpression().OperatorToken.Kind == ast.KindAmpersandAmpersandToken {
				topBinary = n
				return true
			}
			return n.ForEachChild(findTopBinary)
		}
		sf.AsNode().ForEachChild(findTopBinary)
		if topBinary == nil {
			done()
			t.Fatalf("count=%d: failed to locate logical chain", count)
		}
		reports := 0
		ctx := (rule.RuleContext{
			SourceFile:  sf,
			TypeChecker: tc,
		}).WithReporter("prefer-optional-chain", rule.SeverityWarning, func(rule.RuleDiagnostic) {
			reports++
		})
		opts := parseOptions(nil)
		opAnalyzer := NewOperandAnalyzer(ctx, opts)
		chainAnalyzer := NewChainAnalyzer(ctx, opts)
		operands, chainOp := opAnalyzer.GatherLogicalOperands(topBinary)
		chainAnalyzer.AnalyzeChain(operands, chainOp, topBinary)
		done()
		if reports != 1 {
			t.Fatalf("count=%d typed AnalyzeChain reports = %d, want 1", count, reports)
		}
		if chainAnalyzer.comparator.memoWrites != 0 || chainAnalyzer.comparator.memoHits != 0 || chainAnalyzer.comparator.memo != nil {
			t.Fatalf("count=%d typed AnalyzeChain memoWrites=%d memoHits=%d, want 0/0",
				count, chainAnalyzer.comparator.memoWrites, chainAnalyzer.comparator.memoHits)
		}
	}
}

func buildOperandLadderExprs(count int) []string {
	exprs := make([]string, count)
	cur := "user"
	exprs[0] = cur
	for i := 1; i < count; i++ {
		cur += ".p" + strconv.Itoa(i)
		exprs[i] = cur
	}
	return exprs
}

func buildTypedOperandLadderSource(count int) (string, string) {
	var typeOpen, typeClose, outChain strings.Builder
	for i := 1; i < count; i++ {
		fmt.Fprintf(&typeOpen, "{ p%d?: ", i)
		typeClose.WriteString(" }")
		fmt.Fprintf(&outChain, "?.p%d", i)
	}
	header := "declare const user: " + typeOpen.String() + "number" + typeClose.String() + " | undefined;\n"
	exprs := buildOperandLadderExprs(count)
	code := header + "const value = " + strings.Join(exprs, " && ") + ";\n"
	output := header + "const value = user" + outChain.String() + ";\n"
	return code, output
}

func TestPreferOptionalChainOperandLadders(t *testing.T) {
	code8, out8 := buildTypedOperandLadderSource(8)
	code12, out12 := buildTypedOperandLadderSource(12)
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&PreferOptionalChainRule,
		[]rule_tester.ValidTestCase{
			{Code: out8},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code:   code8,
				Output: []string{out8},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferOptionalChain"}},
			},
			{
				Code:   code12,
				Output: []string{out12},
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferOptionalChain"}},
			},
		},
	)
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

func BenchmarkCompareNodesRealPrefixes(b *testing.B) {
	cases := []struct {
		name  string
		left  string
		right string
	}{
		{name: "root_2", left: "user", right: "user.profile.name"},
		{name: "root_3", left: "user", right: "user.profile.name.first"},
		{name: "root_5", left: "user", right: "user.profile.account.contact.name.first"},
		{name: "nearby_4_5", left: "user.profile.account.contact.name", right: "user.profile.account.contact.name.first"},
	}
	for _, tc := range cases {
		nodes := parseExpressionList(b, []string{tc.left, tc.right})
		left, right := nodes[0], nodes[1]
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				var fresh nodeComparator
				if fresh.compareNodes(left, right) != NodeComparisonSubset {
					b.Fatal("expected Subset")
				}
			}
		})
	}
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

func BenchmarkCompareNodesAsymmetricDepth(b *testing.B) {
	for _, d := range []int{64, 128, 256} {
		b.Run(strconv.Itoa(d)+"_"+strconv.Itoa(2*d), func(b *testing.B) {
			nodes := parseExpressionList(b, []string{
				"left" + strings.Repeat(".next", d),
				"right" + strings.Repeat(".next", 2*d),
			})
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

func BenchmarkCompareNodesMemoOrder(b *testing.B) {
	deep := parseExpressionList(b, []string{
		"left" + strings.Repeat(".next", 16),
		"right" + strings.Repeat(".next", 32),
	})
	shallowExprs := make([]string, 0, 512)
	for i := range 256 {
		name := "user" + strconv.Itoa(i)
		shallowExprs = append(shallowExprs, name, name+".name")
	}
	shallow := parseExpressionList(b, shallowExprs)

	for _, deepFirst := range []bool{false, true} {
		label := "deep_last"
		if deepFirst {
			label = "deep_first"
		}
		b.Run(label, func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				var comp nodeComparator
				if deepFirst {
					comp.resetChain()
					if comp.compareNodes(deep[0], deep[1]) != NodeComparisonInvalid {
						b.Fatal("unexpected deep comparison result")
					}
				}
				for i := 0; i < len(shallow); i += 2 {
					comp.resetChain()
					if comp.compareNodes(shallow[i], shallow[i+1]) != NodeComparisonSubset {
						b.Fatal("unexpected shallow comparison result")
					}
				}
				if !deepFirst {
					comp.resetChain()
					if comp.compareNodes(deep[0], deep[1]) != NodeComparisonInvalid {
						b.Fatal("unexpected deep comparison result")
					}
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

func BenchmarkCompareNodesOperandLadder12(b *testing.B) {
	nodes := parseExpressionList(b, buildOperandLadderExprs(12))
	var comp nodeComparator
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		comp.resetChain()
		for i := range len(nodes) - 1 {
			if comp.compareNodes(nodes[i], nodes[i+1]) != NodeComparisonSubset {
				b.Fatal("expected Subset")
			}
		}
	}
}
