package cfg

import (
	"maps"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/binder"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/scope"
)

// Compare the dataflow with an independent forward search from each write.
// Random graphs include back edges, self loops, disconnected blocks, and
// repeated sites of the same assignment, as emitted for finally clauses.
func TestVariableLivenessPaths(t *testing.T) {
	random := rand.New(rand.NewPCG(42, 123))
	for _, variables := range []int{1, 2, 63, 64, 65, 127, 128, 129} {
		t.Run(strconv.Itoa(variables), func(t *testing.T) {
			for trial := range 100 {
				source := strings.Repeat("if (c) {}\n", trial%9)
				sf := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/graph.ts", PathKey: "/graph.ts"}, source, core.ScriptKindTS)
				// Use the builder to create blocks with their proper graph indices,
				// then replace the edges and events for this dataflow-only test.
				graph := Build(sf.AsNode(), Hooks{})
				var events BlockEvents[variableEvent]
				byVariable := make([][]*bool, variables)
				want := map[*bool]bool{new(bool): false} // no reachable site
				for _, blk := range graph.Blocks {
					blk.Reachable = random.IntN(5) != 0
					blk.Successors = nil
					for edge := random.IntN(4); edge > 0; edge-- {
						blk.Successors = append(blk.Successors, graph.Blocks[random.IntN(len(graph.Blocks))])
					}
					if !blk.Reachable {
						continue
					}
					for count := random.IntN(12); count > 0; count-- {
						variable := random.IntN(variables)
						e := variableEvent{variable: variable}
						if random.IntN(2) == 0 {
							previous := byVariable[variable]
							if len(previous) > 0 && random.IntN(3) == 0 {
								e.write = previous[random.IntN(len(previous))]
							} else {
								e.write = new(bool)
								byVariable[variable] = append(previous, e.write)
							}
							want[e.write] = true
							*e.write = true
						}
						events.Emit(blk, e)
					}
				}
				for _, blk := range graph.Blocks {
					for index, e := range events.At(blk) {
						if e.write != nil && assignmentReachesRead(&events, blk, index+1, e.variable) {
							want[e.write] = false
						}
					}
				}
				solveWriteLiveness(graph, &events, variables, nil)
				for node, wantDead := range want {
					if *node != wantDead {
						t.Fatalf("trial %d: dead=%v, want=%v", trial, *node, wantDead)
					}
				}
			}
		})
	}
}

func assignmentReachesRead(events *BlockEvents[variableEvent], start *Block, nextEvent int, variable int) bool {
	visited := make(map[*Block]bool)
	var search func(*Block, int) bool
	search = func(blk *Block, index int) bool {
		for _, e := range events.At(blk)[index:] {
			if e.variable == variable {
				return e.write == nil
			}
		}
		for _, successor := range blk.Successors {
			if successor.Reachable && !visited[successor] {
				visited[successor] = true
				if search(successor, 0) {
					return true
				}
			}
		}
		return false
	}
	return search(start, nextEvent)
}

func TestBinderVariableLiveness(t *testing.T) {
	for _, tc := range []struct {
		name, source string
		supported    bool
	}{
		{"straight line", `function f(g){let v=1;v=2;g(v);}`, true},
		{"branch", `function f(c,g){let v=0;if(c){v=1;}else{v=2;}g(v);v=3;}`, true},
		{"loop", `function f(c,g){let v=0;while(c()){g(v);v=1;}g(v);v=2;}`, true},
		{"compound rhs", `function f(g){let v=0;v+=(v=1);g(v);}`, true},
		{"logical rhs", `function f(g){let v=0;v||=(v=1);g(v);}`, false},
		{"conditional rhs", `function f(c,g){let v=0;v=c?v:(v=1);g(v);}`, true},
		{"optional call", `function f(g,o){let v=0;o?.m(v=1);g(v);}`, false},
		{"optional key", `function f(g,o){let v=0;o?.[v=1];g(v);}`, false},
		{"unreachable", `function f(g){let v=0;g(v);return;v=1;g(v);}`, true},
		{"typed write", `function f(g){let v=0;(v as number)=1;g(v);}`, false},
		{"typed reads", `function f(g){let v:number=0;g(v as number);v=1;g(v!);}`, true},
		{"unread", `function f(){let v=0;v=1;}`, true},
		{"parameter binding", `function f(v,g){g(v);v=1;}`, false},
		{"uninitialized binding", `function f(g){let v;g(v);v=1;}`, true},
		{"destructuring", `function f(o,g){let {a:v,b=v}=o;g(b);}`, false},
		{"destructuring rhs", `function f(o,g){let v=0;g(v);({[v=1]:x}=(v=2,o));g(v);}`, false},
		{"boolean condition", `function f(g){let v=0;if(true)v=1;g(v);}`, false},
		{"try", `function f(g){let v=0;try{v=1;}catch{}g(v);}`, false},
		{"finally", `function f(c,g){let v=0;g(v);try{if(c)return;}finally{v=1;}g(v);}`, false},
		{"type query", `function f(g){let v=0;g(v);v=1;type T=typeof v;}`, false},
		{"for increment after return", `function f(g){let v=0;for(v=1;(v=1);v++){return v;}g(v);}`, false},
		{"optional condition", `function f(c,g,o){let v=0;if(o?.m(v=1)){throw v;}else{for(v=1;c();v++){}}g(v);}`, false},
		{"logical loop condition", `function f(c,g){let v=0;do{v=(g(v),1);}while(c()&&(v=1));for(v=1;c()&&(v=1);v++){v||=(v=1);if(c())break;}g(v);}`, false},
		{"for of", `function f(g,xs){let v=0;for(v of xs)g(v);}`, false},
		{"switch", `function f(c,g){let v=0;switch(c){case 1:v=1;break;}g(v);}`, false},
		{"label", `function f(c,g){let v=0;outer:while(c){g(v);v=1;continue outer;}}`, false},
		{"nested function", `function f(g){let v=0;function nested(){}g(v);}`, false},
		{"class static", `function f(g){let v=0;class C{static x=g(v);}v=1;}`, false},
		{"generator", `function* f(g){let v=0;yield v;v=1;g(v);}`, false},
		{"async", `async function f(g){let v=0;await g(v);v=1;}`, false},
		{"arrow", `const f=g=>{let v=0;g(v);v=1;};`, true},
		{"arrow async", `const f=async g=>{let v=0;await g(v);v=1;};`, false},
		{"arrow iife", `(()=>{let v=0;g(v);v=1;})();`, false},
		{"arrow parenthesized iife", `((()=>{let v=0;g(v);v=1;}))();`, false},
		{"arrow optional iife", `(()=>{let v=0;g(v);v=1;})?.();`, false},
		{"arrow in unreachable code", `function outer(){return;const f=g=>{let v=0;v=1;g(v);};}`, true},
		{"arrow block branch", `const f=(g,c)=>{let v=0;if(c){v=1;}g(v);v=2;};`, true},
		{"function expression", `const f=function(g){let v=0;v=1;g(v);};`, true},
		{"named function expression", `const f=function named(g){let v=0;v=1;g(v);};`, true},
		{"generator function expression", `const f=function*(g){let v=0;yield v;v=1;g(v);};`, false},
		{"async function expression", `const f=async function(g){let v=0;await g(v);v=1;};`, false},
		{"function expression iife", `(function(g){let v=0;v=1;g(v);})(h);`, false},
		{"class method", `class C{m(g){let v=0;v=1;g(v);}}`, true},
		{"static method", `class C{static m(g){let v=0;v=1;g(v);}}`, true},
		{"private method", `class C{#m(g){let v=0;v=1;g(v);}}`, true},
		{"object literal method", `const o={m(g){let v=0;v=1;g(v);}};`, true},
		{"class expression method", `const C=class{m(g){let v=0;v=1;g(v);}};`, true},
		{"generator method", `class C{*m(g){let v=0;yield v;v=1;g(v);}}`, false},
		{"async method", `class C{async m(g){let v=0;await g(v);v=1;}}`, false},
		{"computed name method", `class C{[k()](g){let v=0;v=1;g(v);}}`, false},
		{"decorated method", `class C{@dec m(g){let v=0;v=1;g(v);}}`, false},
		{"decorated method param", `class C{m(@dec g){let v=0;v=1;g(v);}}`, false},
		{"source", `let v=0;g(v);v=1;`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, reads, writes := variableQueryFixture(t, tc.source)
			checkVariableQuery(t, root, reads, writes, tc.supported, tc.source)
		})
	}
}

func TestBinderVariableLivenessArrowExpressionBody(t *testing.T) {
	const source = `const f = (x: number) => (x = 1, x = 2, x);`
	sf := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/arrow_expr.ts", PathKey: "/arrow_expr.ts"}, source, core.ScriptKindTS)
	binder.BindSourceFile(sf)

	var arrow *ast.Node
	var writes []VariableWrite
	reads := make(map[*ast.Node]int)
	var walk func(*ast.Node)
	walk = func(n *ast.Node) {
		switch n.Kind {
		case ast.KindArrowFunction:
			arrow = n
		case ast.KindIdentifier:
			if n.Text() == "x" && n.Parent.Kind != ast.KindParameter {
				if n.Parent.Kind == ast.KindBinaryExpression && n.Parent.AsBinaryExpression().Left == n {
					writes = append(writes, VariableWrite{Node: n, Variable: 0})
				} else {
					reads[n] = 0
				}
			}
		}
		n.ForEachChild(func(c *ast.Node) bool { walk(c); return false })
	}
	walk(sf.AsNode())
	if arrow == nil || len(writes) != 2 || len(reads) != 1 {
		t.Fatalf("unexpected fixture shape: arrow=%v writes=%d reads=%d", arrow != nil, len(writes), len(reads))
	}
	checkVariableQuery(t, arrow, reads, writes, true, source)
}

func TestBinderVariableLivenessMissingFlow(t *testing.T) {
	const source = `function f(g){let v=0;v=1;g(v);}`
	for _, tc := range []struct {
		name string
		flow *ast.FlowNode
	}{
		{"unbound read", nil},
		{"unsupported flow", &ast.FlowNode{Flags: ast.FlowFlagsReduceLabel}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, reads, writes := variableQueryFixture(t, source)
			for read := range reads {
				read.AsIdentifier().FlowNode = tc.flow
			}
			checkVariableQuery(t, root, reads, writes, false, source)
		})
	}
}

func TestVariableLivenessRepeatedWrites(t *testing.T) {
	for _, tc := range []struct {
		source    string
		supported bool
	}{
		{`function f(g){let v=0;v=1;g(v);}`, true},
		{`function f(g){let v=0;try{}finally{v=1;}g(v);}`, false},
	} {
		root, reads, writes := variableQueryFixture(t, tc.source)
		writes = append(writes, writes...)
		originalReads, originalWrites := maps.Clone(reads), slices.Clone(writes)
		checkVariableQuery(t, root, reads, writes, tc.supported, tc.source)
		if !maps.Equal(reads, originalReads) || !slices.Equal(writes, originalWrites) {
			t.Fatal("query changed its caller's references")
		}
	}
}

// The CFG remains the reference for binder reuse, independently of the rule's
// symbol-selection and reporting policy. Generated programs cover intertwined
// assignments, nested conditions, loop back edges and abrupt exits.
func TestBinderVariableLivenessGenerated(t *testing.T) {
	random := rand.New(rand.NewPCG(73, 19))

	conditions := []string{"c()", "v > 0", "c() ? v : (v=2)", "(v=1)", "!v"}
	statements := []string{"v=1;", "g(v);", "v=(v+1);", "v+=(v=1);", "v=c()?v:(v=1);", "g(v++);", "v=(g(v),1);", "return v;", "throw v;"}
	var program func(int) string
	program = func(depth int) string {
		if depth == 0 {
			return statements[random.IntN(len(statements))]
		}
		condition := conditions[random.IntN(len(conditions))]
		switch random.IntN(6) {
		case 0:
			return program(depth-1) + program(depth-1)
		case 1:
			return "if(" + condition + "){" + program(depth-1) + "}else{" + program(depth-1) + "}"
		case 2:
			return "while(" + condition + "){" + program(depth-1) + "if(c())break;}"
		case 3:
			return "{v=1;while(" + condition + "){" + program(depth-1) + "v++;if(c())continue;if(c())break;}}"
		case 4:
			return "do{" + program(depth-1) + "}while(" + condition + ");"
		default:
			return statements[random.IntN(len(statements))]
		}
	}
	wrappers := []struct {
		name           string
		prefix, suffix string
	}{
		{"fn", "function f(c,g,o){let v=0;", "g(v);v=3;}"},
		{"arrow", "const f=(c,g,o)=>{let v=0;", "g(v);v=3;};"},
		{"fn-expr", "const f=function(c,g,o){let v=0;", "g(v);v=3;};"},
		{"method", "class C{m(c,g,o){let v=0;", "g(v);v=3;}}"},
	}
	for trial := range 1200 {
		w := wrappers[trial%len(wrappers)]
		source := w.prefix + program(3) + w.suffix
		root, reads, writes := variableQueryFixture(t, source)
		t.Run(w.name+"/"+strconv.Itoa(trial), func(t *testing.T) { checkVariableQuery(t, root, reads, writes, true, source) })
	}
}

func checkVariableQuery(t *testing.T, root *ast.Node, reads map[*ast.Node]int, writes []VariableWrite, supported bool, source string) {
	t.Helper()
	want := make(map[*ast.Node]bool)
	for _, node := range deadWritesFromCFG(root, reads, writes, 1, false, nil) {
		want[node] = true
	}
	fromBinder, gotSupport := deadWritesFromBinder(root, reads, writes)
	dead := make(map[*ast.Node]bool)
	for _, node := range fromBinder {
		dead[node] = true
	}
	if gotSupport != supported {
		t.Fatalf("binder supported=%v, want=%v\n%s", gotSupport, supported, source)
	}
	if gotSupport && !maps.Equal(dead, want) {
		t.Fatalf("binder dead positions=%v, CFG=%v\n%s", writePositions(dead), writePositions(want), source)
	}
	if !gotSupport && len(dead) != 0 {
		t.Fatal("failed binder query left partial results")
	}
	got := make(map[*ast.Node]bool)
	for _, node := range DeadWrites(root, reads, writes, 1, nil) {
		if got[node] {
			t.Fatal("duplicate dead write")
		}
		got[node] = true
	}
	if !maps.Equal(got, want) {
		t.Fatalf("DeadWrites positions=%v, CFG=%v\n%s", writePositions(got), writePositions(want), source)
	}
}

func writePositions(nodes map[*ast.Node]bool) []int {
	positions := make([]int, 0, len(nodes))
	for node := range nodes {
		positions = append(positions, node.Pos())
	}
	return positions
}

// Resolve a single fixture variable with the same binder and shared reference
// predicates used by consumers. Read/write selection is outside DeadWrites.
func variableQueryFixture(t *testing.T, source string) (*ast.Node, map[*ast.Node]int, []VariableWrite) {
	t.Helper()
	sf := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/variable.ts", PathKey: "/variable.ts"}, source, core.ScriptKindTS)
	binder.BindSourceFile(sf)
	var nodes []*ast.Node
	var walk func(*ast.Node)
	walk = func(n *ast.Node) {
		nodes = append(nodes, n)
		n.ForEachChild(func(c *ast.Node) bool { walk(c); return false })
	}
	walk(sf.AsNode())
	var symbol *ast.Symbol
	var root *ast.Node
	for _, n := range nodes {
		if (n.Kind == ast.KindVariableDeclaration || n.Kind == ast.KindParameter || n.Kind == ast.KindBindingElement) && n.Name().Kind == ast.KindIdentifier && n.Name().Text() == "v" {
			symbol = n.Symbol()
			root = RootOf(n.Name())
			break
		}
	}
	if symbol == nil || root == nil {
		t.Fatal("fixture has no declared variable v")
	}
	resolver := binder.NameResolver{CompilerOptions: &core.CompilerOptions{}, Globals: sf.Locals}
	reads := make(map[*ast.Node]int)
	for _, n := range nodes {
		if n.Kind != ast.KindIdentifier || !scope.IsReferenceIdentifier(n) || RootOf(n) != root || resolver.Resolve(n, n.Text(), ast.SymbolFlagsValue, nil, false, false) != symbol {
			continue
		}
		read := !utils.IsWriteReference(n)
		current := n
		for current.Parent != nil && ast.IsOuterExpression(current.Parent, ast.OEKParentheses|ast.OEKAssertions) {
			current = current.Parent
		}
		parent := current.Parent
		if parent != nil {
			if parent.Kind == ast.KindBinaryExpression {
				binary := parent.AsBinaryExpression()
				read = read || (binary.Left == current && binary.OperatorToken.Kind != ast.KindEqualsToken && ast.IsAssignmentOperator(binary.OperatorToken.Kind))
			}
			if parent.Kind == ast.KindPostfixUnaryExpression {
				read = true
			}
			if parent.Kind == ast.KindPrefixUnaryExpression {
				op := parent.AsPrefixUnaryExpression().Operator
				read = read || op == ast.KindPlusPlusToken || op == ast.KindMinusMinusToken
			}
		}
		if read {
			reads[n] = 0
		}
	}
	writes := make(map[*ast.Node]int)
	Build(root, Hooks{Write: func(_ *Builder, n *ast.Node) {
		if _, seen := writes[n]; seen || n.Kind != ast.KindIdentifier || n.Text() != "v" {
			return
		}
		var target *ast.Symbol
		if n.Parent.Name() == n && (n.Parent.Kind == ast.KindVariableDeclaration || n.Parent.Kind == ast.KindBindingElement || n.Parent.Kind == ast.KindParameter) {
			target = n.Parent.Symbol()
		} else {
			target = resolver.Resolve(n, n.Text(), ast.SymbolFlagsValue, nil, false, false)
		}
		if target == symbol {
			writes[n] = 0
		}
	}})
	if len(writes) == 0 {
		t.Fatalf("fixture has no writes: %s", source)
	}
	var assignments []VariableWrite
	for node, variable := range writes {
		assignments = append(assignments, VariableWrite{Node: node, Variable: variable})
	}
	return root, reads, assignments
}

func TestDeadWritesExpressionReadOrder(t *testing.T) {
	// A non-identifier read on a JSX expression fires before its attributes and
	// children, mirroring classic `h("div", { prop: h = make2() })`.
	const source = `function f(make1, make2) {
  let h = make1();
  const el = <div prop={(h = make2())} />;
  return el;
}`
	sf := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/jsx.tsx", PathKey: "/jsx.tsx"}, source, core.ScriptKindTSX)
	binder.BindSourceFile(sf)

	var fnRoot, jsxSelfClosing, initID, propAssignID *ast.Node
	var walk func(*ast.Node)
	walk = func(n *ast.Node) {
		switch n.Kind {
		case ast.KindFunctionDeclaration:
			fnRoot = n
		case ast.KindJsxSelfClosingElement:
			jsxSelfClosing = n
		case ast.KindIdentifier:
			if n.Text() == "h" {
				switch n.Parent.Kind {
				case ast.KindVariableDeclaration:
					initID = n
				case ast.KindBinaryExpression:
					propAssignID = n
				}
			}
		}
		n.ForEachChild(func(c *ast.Node) bool { walk(c); return false })
	}
	walk(sf.AsNode())
	if fnRoot == nil || jsxSelfClosing == nil || initID == nil || propAssignID == nil {
		t.Fatalf("failed to locate fixture nodes")
	}

	reads := map[*ast.Node]int{jsxSelfClosing: 0}
	writes := []VariableWrite{
		{Node: initID, Variable: 0},
		{Node: propAssignID, Variable: 0},
	}
	// Binder flow must reject non-identifier reads without panicking.
	if _, ok := deadWritesFromBinder(fnRoot, reads, writes); ok {
		t.Fatal("expected deadWritesFromBinder to fall back on non-identifier read")
	}
	dead := DeadWrites(fnRoot, reads, writes, 1, nil)
	if len(dead) != 1 || dead[0] != propAssignID {
		t.Fatalf("DeadWrites = %v, want only propAssignID (%v)", dead, propAssignID)
	}
}

func TestDeadWritesJSXOpeningFragmentAndMixedReads(t *testing.T) {
	// Pin CFG visitation of JsxOpeningElement, JsxFragment, JsxOpeningFragment,
	// mixed Identifier + non-Identifier reads, loop back-edges, finally copies,
	// and unreachable expression reads.
	t.Run("fragment factory and fragment opening plus opening element", func(t *testing.T) {
		const source = `function f(m1, m2, f1, f2, cond) {
  let h = m1();
  let Frag = f1();
  while (cond()) {
    const a = <div prop={(h = m2())}><span>ok</span></div>;
    const b = <><div prop={(Frag = f2())} /></>;
    if (a && b) break;
  }
}`
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/frag.tsx", PathKey: "/frag.tsx"}, source, core.ScriptKindTSX)
		binder.BindSourceFile(sf)

		var fnRoot *ast.Node
		reads := make(map[*ast.Node]int)
		var writes []VariableWrite
		var hInit, fragInit *ast.Node
		var walk func(*ast.Node)
		walk = func(n *ast.Node) {
			switch n.Kind {
			case ast.KindFunctionDeclaration:
				fnRoot = n
			case ast.KindJsxOpeningElement, ast.KindJsxSelfClosingElement:
				reads[n] = 0
			case ast.KindJsxFragment:
				reads[n] = 0
				reads[n.AsJsxFragment().OpeningFragment] = 1
			case ast.KindIdentifier:
				switch n.Text() {
				case "h":
					switch n.Parent.Kind {
					case ast.KindVariableDeclaration:
						hInit = n
						writes = append(writes, VariableWrite{Node: n, Variable: 0})
					case ast.KindBinaryExpression:
						writes = append(writes, VariableWrite{Node: n, Variable: 0})
					}
				case "Frag":
					switch n.Parent.Kind {
					case ast.KindVariableDeclaration:
						fragInit = n
						writes = append(writes, VariableWrite{Node: n, Variable: 1})
					case ast.KindBinaryExpression:
						writes = append(writes, VariableWrite{Node: n, Variable: 1})
					}
				}
			}
			n.ForEachChild(func(c *ast.Node) bool { walk(c); return false })
		}
		walk(sf.AsNode())
		if fnRoot == nil || hInit == nil || fragInit == nil {
			t.Fatal("failed to locate fixture nodes")
		}
		// Both `h = m2()` (read by inner `<span>` and `<></>`) and `Frag = f2()`
		// (read on loop back-edge by `<></>`) are live.
		if dead := DeadWrites(fnRoot, reads, writes, 2, nil); len(dead) != 0 {
			t.Fatalf("DeadWrites = %v, want empty", dead)
		}
	})

	t.Run("mixed identifier and expression reads plus unreachable and finally copies", func(t *testing.T) {
		const source = `function f(m1, m2, cond) {
  let H = m1();
  try {
    if (cond) {
      H = m2();
      return <H />;
    }
    return 0;
  } finally {
    const el = <div />;
    void el;
  }
}`
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/mixed.tsx", PathKey: "/mixed.tsx"}, source, core.ScriptKindTSX)
		binder.BindSourceFile(sf)

		var fnRoot *ast.Node
		reads := make(map[*ast.Node]int)
		var writes []VariableWrite
		var walk func(*ast.Node)
		walk = func(n *ast.Node) {
			switch n.Kind {
			case ast.KindFunctionDeclaration:
				fnRoot = n
			case ast.KindJsxSelfClosingElement:
				reads[n] = 0
			case ast.KindIdentifier:
				if n.Text() == "H" {
					switch n.Parent.Kind {
					case ast.KindVariableDeclaration, ast.KindBinaryExpression:
						writes = append(writes, VariableWrite{Node: n, Variable: 0})
					case ast.KindJsxSelfClosingElement:
						reads[n] = 0
					}
				}
			}
			n.ForEachChild(func(c *ast.Node) bool { walk(c); return false })
		}
		walk(sf.AsNode())
		// Both writes to H are live (H = m1() read in finally on cond=false path;
		// H = m2() read by <H /> and finally on cond=true path).
		if dead := DeadWrites(fnRoot, reads, writes, 1, nil); len(dead) != 0 {
			t.Fatalf("DeadWrites = %v, want empty", dead)
		}
	})

	t.Run("unreachable expression read does not keep write live", func(t *testing.T) {
		const source = `function f(m1) {
  let h = m1();
  return 0;
  return <div />;
}`
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/unreachable.tsx", PathKey: "/unreachable.tsx"}, source, core.ScriptKindTSX)
		binder.BindSourceFile(sf)

		var fnRoot, jsxNode, initID *ast.Node
		var walk func(*ast.Node)
		walk = func(n *ast.Node) {
			switch n.Kind {
			case ast.KindFunctionDeclaration:
				fnRoot = n
			case ast.KindJsxSelfClosingElement:
				jsxNode = n
			case ast.KindIdentifier:
				if n.Text() == "h" && n.Parent.Kind == ast.KindVariableDeclaration {
					initID = n
				}
			}
			n.ForEachChild(func(c *ast.Node) bool { walk(c); return false })
		}
		walk(sf.AsNode())
		dead := DeadWrites(fnRoot, map[*ast.Node]int{jsxNode: 0}, []VariableWrite{{Node: initID, Variable: 0}}, 1, nil)
		if len(dead) != 1 || dead[0] != initID {
			t.Fatalf("DeadWrites = %v, want [initID]", dead)
		}
	})

	t.Run("JSX inside try forks to catch keeping fragment read live", func(t *testing.T) {
		const source = `function f(fallbackTag) {
  const Frag = fallbackTag;
  try {
    return <div />;
  } catch {
    return <></>;
  }
}`
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/try-jsx.tsx", PathKey: "/try-jsx.tsx"}, source, core.ScriptKindTSX)
		binder.BindSourceFile(sf)

		var fnRoot, openingFrag, initID *ast.Node
		var walk func(*ast.Node)
		walk = func(n *ast.Node) {
			switch n.Kind {
			case ast.KindFunctionDeclaration:
				fnRoot = n
			case ast.KindJsxOpeningFragment:
				openingFrag = n
			case ast.KindIdentifier:
				if n.Text() == "Frag" && n.Parent.Kind == ast.KindVariableDeclaration {
					initID = n
				}
			}
			n.ForEachChild(func(c *ast.Node) bool { walk(c); return false })
		}
		walk(sf.AsNode())
		if fnRoot == nil || openingFrag == nil || initID == nil {
			t.Fatalf("missing nodes: fn=%v frag=%v init=%v", fnRoot != nil, openingFrag != nil, initID != nil)
		}
		if dead := DeadWrites(fnRoot, map[*ast.Node]int{openingFrag: 0}, []VariableWrite{{Node: initID, Variable: 0}}, 1, nil); len(dead) != 0 {
			t.Fatalf("DeadWrites = %v, want empty (catch must be reachable after JSX)", dead)
		}
	})

	t.Run("JSX in one branch does not mask sibling branch throw inside try", func(t *testing.T) {
		const source = `export function render(fail) {
  var saved = 1;
  try {
    if (this) {
      var saved = 2;
      return <div />;
    }
    return fail();
  } catch {
    return saved;
  }
}`
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/try-branch-jsx.tsx", PathKey: "/try-branch-jsx.tsx"}, source, core.ScriptKindTSX)
		binder.BindSourceFile(sf)

		var fnRoot *ast.Node
		reads := make(map[*ast.Node]int)
		var writes []VariableWrite
		var walk func(*ast.Node)
		walk = func(n *ast.Node) {
			switch n.Kind {
			case ast.KindFunctionDeclaration:
				fnRoot = n
			case ast.KindIdentifier:
				if n.Text() == "saved" {
					if n.Parent.Kind == ast.KindVariableDeclaration {
						writes = append(writes, VariableWrite{Node: n, Variable: 0})
					} else {
						reads[n] = 0
					}
				}
			}
			n.ForEachChild(func(c *ast.Node) bool { walk(c); return false })
		}
		walk(sf.AsNode())
		if fnRoot == nil || len(writes) != 2 || len(reads) != 1 {
			t.Fatalf("unexpected nodes: fn=%v writes=%d reads=%d", fnRoot != nil, len(writes), len(reads))
		}
		if dead := DeadWrites(fnRoot, reads, writes, 1, nil); len(dead) != 0 {
			t.Fatalf("DeadWrites = %v, want empty (both saved = 1 and saved = 2 can reach catch)", dead)
		}
	})
}

func TestDeadWritesTryStraightLineBlockCount(t *testing.T) {
	// Straight-line assignments inside a single try block must fork once (O(1)
	// blocks) rather than creating one block per write and growing liveness
	// bit sets quadratically.
	const count = 500
	var sb strings.Builder
	sb.WriteString("function f(next) {\n")
	for i := range count {
		sb.WriteString("  let v")
		sb.WriteString(strconv.Itoa(i))
		sb.WriteString(" = 0;\n")
	}
	sb.WriteString("  try {\n")
	for i := range count {
		sb.WriteString("    v")
		sb.WriteString(strconv.Itoa(i))
		sb.WriteString(" = next();\n")
	}
	sb.WriteString("  } catch {}\n  return [")
	for i := range count {
		if i > 0 {
			sb.WriteString(", ")
		}
		sb.WriteString("v")
		sb.WriteString(strconv.Itoa(i))
	}
	sb.WriteString("];\n}\n")

	sf := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/try-straight.ts", PathKey: "/try-straight.ts"}, sb.String(), core.ScriptKindTS)
	binder.BindSourceFile(sf)

	var fnRoot *ast.Node
	sf.AsNode().ForEachChild(func(n *ast.Node) bool {
		if n.Kind == ast.KindFunctionDeclaration {
			fnRoot = n
			return true
		}
		return false
	})
	if fnRoot == nil {
		t.Fatal("missing function root")
	}
	var events BlockEvents[variableEvent]
	graph := Build(fnRoot, Hooks{
		Write: func(b *Builder, _ *ast.Node) {
			events.Emit(b.Current(), variableEvent{variable: 0})
		},
	})
	if len(graph.Blocks) > 10 {
		t.Fatalf("straight-line try with %d writes created %d blocks, want O(1) (<= 10)", count, len(graph.Blocks))
	}
}

func TestDeadWritesSafeReadAndStaticInitializers(t *testing.T) {
	t.Run("safeRead suppresses spurious catch edge on initialized local read", func(t *testing.T) {
		const source = `export function run(fail) {
  var saved = 1;
  try {
    if (this) {
      var saved = 2;
      return fail();
    }
    const value = 42;
    return value;
  } catch {
    return saved;
  }
}`
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/safe-read.ts", PathKey: "/safe-read.ts"}, source, core.ScriptKindTS)
		binder.BindSourceFile(sf)

		var fnRoot, firstWrite, valueRead *ast.Node
		reads := make(map[*ast.Node]int)
		var writes []VariableWrite
		var walk func(*ast.Node)
		walk = func(n *ast.Node) {
			switch n.Kind {
			case ast.KindFunctionDeclaration:
				fnRoot = n
			case ast.KindIdentifier:
				switch n.Text() {
				case "saved":
					if n.Parent.Kind == ast.KindVariableDeclaration {
						if firstWrite == nil {
							firstWrite = n
						}
						writes = append(writes, VariableWrite{Node: n, Variable: 0})
					} else {
						reads[n] = 0
					}
				case "value":
					if n.Parent.Kind == ast.KindReturnStatement {
						valueRead = n
					}
				}
			}
			n.ForEachChild(func(c *ast.Node) bool { walk(c); return false })
		}
		walk(sf.AsNode())
		if fnRoot == nil || firstWrite == nil || valueRead == nil {
			t.Fatal("missing fixture nodes")
		}
		dead := DeadWrites(fnRoot, reads, writes, 1, &DeadWriteOptions{Read: func(n *ast.Node) bool { return n == valueRead }})
		if len(dead) != 1 || dead[0] != firstWrite {
			t.Fatalf("DeadWrites = %v, want [firstWrite]", dead)
		}
	})

	t.Run("SyncRootOf and DeadWrites inline static initializers but not instance fields or closures", func(t *testing.T) {
		const source = `function render(first, next) {
  let h = first;
  class View {
    static view = <div />;
    static fn = () => <span />;
    inst = <p />;
  }
  h = next;
  return View;
}`
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/static-jsx.tsx", PathKey: "/static-jsx.tsx"}, source, core.ScriptKindTSX)
		binder.BindSourceFile(sf)

		var fnRoot, initWrite, secondWrite, staticJSX, arrowJSX, instJSX *ast.Node
		var walk func(*ast.Node)
		walk = func(n *ast.Node) {
			switch n.Kind {
			case ast.KindFunctionDeclaration:
				fnRoot = n
			case ast.KindJsxSelfClosingElement:
				tag := n.AsJsxSelfClosingElement().TagName.Text()
				switch tag {
				case "div":
					staticJSX = n
				case "span":
					arrowJSX = n
				case "p":
					instJSX = n
				}
			case ast.KindIdentifier:
				if n.Text() == "h" {
					switch n.Parent.Kind {
					case ast.KindVariableDeclaration:
						initWrite = n
					case ast.KindBinaryExpression:
						secondWrite = n
					}
				}
			}
			n.ForEachChild(func(c *ast.Node) bool { walk(c); return false })
		}
		walk(sf.AsNode())
		if fnRoot == nil || initWrite == nil || secondWrite == nil || staticJSX == nil || arrowJSX == nil || instJSX == nil {
			t.Fatal("missing fixture nodes")
		}
		if !RunsSynchronouslyIn(staticJSX, fnRoot) {
			t.Fatal("RunsSynchronouslyIn(staticJSX, fnRoot) = false, want true")
		}
		if RunsSynchronouslyIn(arrowJSX, fnRoot) {
			t.Fatal("RunsSynchronouslyIn(arrowJSX, fnRoot) must be false")
		}
		if RunsSynchronouslyIn(instJSX, fnRoot) {
			t.Fatal("RunsSynchronouslyIn(instJSX, fnRoot) must be false")
		}
		dead := DeadWrites(
			fnRoot,
			map[*ast.Node]int{staticJSX: 0},
			[]VariableWrite{{Node: initWrite, Variable: 0}, {Node: secondWrite, Variable: 0}},
			1,
			nil,
		)
		if len(dead) != 1 || dead[0] != secondWrite {
			t.Fatalf("DeadWrites = %v, want [secondWrite]", dead)
		}
	})

	t.Run("catch-finally inline throw barriers preserve overwritten write without splitting blocks", func(t *testing.T) {
		const source = `function run(work, prepare, finish, record) {
  let phase = 0;
  try { work(); }
  catch {
    prepare();
    class View { static { phase = 1; } }
    finish();
    phase = 2;
  } finally { record(phase); }
}`
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/catch-finally.ts", PathKey: "/catch-finally.ts"}, source, core.ScriptKindTS)
		binder.BindSourceFile(sf)

		var fnRoot *ast.Node
		reads := make(map[*ast.Node]int)
		var writes []VariableWrite
		var walk func(*ast.Node)
		walk = func(n *ast.Node) {
			switch n.Kind {
			case ast.KindFunctionDeclaration:
				fnRoot = n
			case ast.KindIdentifier:
				if n.Text() == "phase" {
					switch n.Parent.Kind {
					case ast.KindVariableDeclaration, ast.KindBinaryExpression:
						writes = append(writes, VariableWrite{Node: n, Variable: 0})
					default:
						reads[n] = 0
					}
				}
			}
			n.ForEachChild(func(c *ast.Node) bool { walk(c); return false })
		}
		walk(sf.AsNode())
		if fnRoot == nil || len(writes) != 3 || len(reads) != 1 {
			t.Fatalf("unexpected fixture nodes: writes=%d reads=%d", len(writes), len(reads))
		}
		if dead := DeadWrites(fnRoot, reads, writes, 1, nil); len(dead) != 0 {
			t.Fatalf("DeadWrites = %v, want empty (phase = 1 reaches finally via finish())", dead)
		}
	})

	t.Run("long literal addition chain in try visits each expression once", func(t *testing.T) {
		var sb strings.Builder
		sb.WriteString("function run(fail) {\n  var saved = 1;\n  try {\n    if (this) { var saved = 2; return fail(); }\n    return 1")
		for range 1000 {
			sb.WriteString(" + 1")
		}
		sb.WriteString(";\n  } catch {\n    return saved;\n  }\n}\n")
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/sum.ts", PathKey: "/sum.ts"}, sb.String(), core.ScriptKindTS)
		binder.BindSourceFile(sf)

		var fnRoot, firstWrite *ast.Node
		reads := make(map[*ast.Node]int)
		var writes []VariableWrite
		var walk func(*ast.Node)
		walk = func(n *ast.Node) {
			switch n.Kind {
			case ast.KindFunctionDeclaration:
				fnRoot = n
			case ast.KindIdentifier:
				if n.Text() == "saved" {
					if n.Parent.Kind == ast.KindVariableDeclaration {
						if firstWrite == nil {
							firstWrite = n
						}
						writes = append(writes, VariableWrite{Node: n, Variable: 0})
					} else {
						reads[n] = 0
					}
				}
			}
			n.ForEachChild(func(c *ast.Node) bool { walk(c); return false })
		}
		walk(sf.AsNode())
		dead := DeadWrites(fnRoot, reads, writes, 1, &DeadWriteOptions{Read: func(*ast.Node) bool { return true }})
		if len(dead) != 1 || dead[0] != firstWrite {
			t.Fatalf("DeadWrites = %v, want [firstWrite]", dead)
		}
	})

	t.Run("nested try-catch-finally without abrupt exits visits innermost finally once", func(t *testing.T) {
		const depth = 8
		var sb strings.Builder
		sb.WriteString("function run(f) {\n  let x = 0;\n")
		for range depth {
			sb.WriteString("  try { f(); } catch { f(); f(); } finally {\n")
		}
		sb.WriteString("  x = 1;\n")
		for range depth {
			sb.WriteString("  }\n")
		}
		sb.WriteString("  return x;\n}\n")
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/nested-finally.ts", PathKey: "/nested-finally.ts"}, sb.String(), core.ScriptKindTS)
		binder.BindSourceFile(sf)

		var fnRoot, innerWrite *ast.Node
		var walk func(*ast.Node)
		walk = func(n *ast.Node) {
			switch n.Kind {
			case ast.KindFunctionDeclaration:
				fnRoot = n
			case ast.KindIdentifier:
				if n.Text() == "x" && n.Parent.Kind == ast.KindBinaryExpression {
					innerWrite = n
				}
			}
			n.ForEachChild(func(c *ast.Node) bool { walk(c); return false })
		}
		walk(sf.AsNode())
		if fnRoot == nil || innerWrite == nil {
			t.Fatal("missing fixture nodes")
		}
		visits := 0
		b := newBuilder(Hooks{
			Write: func(_ *Builder, n *ast.Node) {
				if n == innerWrite {
					visits++
				}
			},
		}, nil)
		b.inlineStatic = true
		b.build(fnRoot)
		if visits != 1 {
			t.Fatalf("innermost write visited %d times across %d nested finally blocks, want 1", visits, depth)
		}
	})

	t.Run("long addition chain in try stops querying safeRead after first throw fork", func(t *testing.T) {
		var sb strings.Builder
		sb.WriteString("function run(x, fail) {\n  var saved = 1;\n  try {\n    if (this) { var saved = 2; return fail(); }\n    return x")
		for range 1000 {
			sb.WriteString(" + x")
		}
		sb.WriteString(";\n  } catch {\n    return saved;\n  }\n}\n")
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/x-sum.ts", PathKey: "/x-sum.ts"}, sb.String(), core.ScriptKindTS)
		binder.BindSourceFile(sf)

		var fnRoot *ast.Node
		reads := make(map[*ast.Node]int)
		var writes []VariableWrite
		var walk func(*ast.Node)
		walk = func(n *ast.Node) {
			switch n.Kind {
			case ast.KindFunctionDeclaration:
				fnRoot = n
			case ast.KindIdentifier:
				if n.Text() == "saved" {
					if n.Parent.Kind == ast.KindVariableDeclaration {
						writes = append(writes, VariableWrite{Node: n, Variable: 0})
					} else {
						reads[n] = 0
					}
				}
			}
			n.ForEachChild(func(c *ast.Node) bool { walk(c); return false })
		}
		walk(sf.AsNode())
		calls := 0
		if dead := DeadWrites(fnRoot, reads, writes, 1, &DeadWriteOptions{Read: func(*ast.Node) bool {
			calls++
			return true
		}}); len(dead) != 0 {
			t.Fatalf("DeadWrites = %v, want empty", dead)
		}
		if calls > 10 {
			t.Fatalf("safeRead called %d times on 1000-term sum in try, want <= 10", calls)
		}
	})

	t.Run("consecutive writes in catch without throwing ops are reported dead linearly", func(t *testing.T) {
		const count = 1000
		var sb strings.Builder
		sb.WriteString("function run(work, cleanup, use) {\n  let phase = 0;\n  try { work(); }\n  catch {\n")
		for i := 1; i <= count; i++ {
			sb.WriteString("    phase = ")
			sb.WriteString(strconv.Itoa(i))
			sb.WriteString(";\n")
		}
		sb.WriteString("  } finally { cleanup(); }\n")
		for range count {
			sb.WriteString("  use(phase);\n")
		}
		sb.WriteString("}\n")

		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/catch-many.ts", PathKey: "/catch-many.ts"}, sb.String(), core.ScriptKindTS)
		binder.BindSourceFile(sf)

		var fnRoot *ast.Node
		reads := make(map[*ast.Node]int)
		var writes []VariableWrite
		var walk func(*ast.Node)
		walk = func(n *ast.Node) {
			switch n.Kind {
			case ast.KindFunctionDeclaration:
				fnRoot = n
			case ast.KindIdentifier:
				if n.Text() == "phase" {
					switch n.Parent.Kind {
					case ast.KindVariableDeclaration, ast.KindBinaryExpression:
						writes = append(writes, VariableWrite{Node: n, Variable: 0})
					default:
						reads[n] = 0
					}
				}
			}
			n.ForEachChild(func(c *ast.Node) bool { walk(c); return false })
		}
		walk(sf.AsNode())
		if fnRoot == nil || len(writes) != count+1 || len(reads) != count {
			t.Fatalf("unexpected fixture nodes: writes=%d reads=%d", len(writes), len(reads))
		}
		dead := DeadWrites(fnRoot, reads, writes, 1, &DeadWriteOptions{
			Read:  func(n *ast.Node) bool { return n.Text() == "phase" },
			Write: func(n *ast.Node) bool { return n.Text() == "phase" },
		})
		// `let phase = 0` is live (work() may succeed) and `phase = 1000` is live;
		// the preceding 999 consecutive overwrites in catch are all dead.
		if len(dead) != count-1 {
			t.Fatalf("DeadWrites count = %d, want %d", len(dead), count-1)
		}
	})

	t.Run("many switch arms in catch with finally stay linear without throw predecessor scans", func(t *testing.T) {
		const arms = 1000
		var sb strings.Builder
		sb.WriteString("function run(work, record, k) {\n  let phase = 0;\n  try { work(); }\n  catch {\n    switch (k) {\n")
		for i := range arms {
			sb.WriteString("      case ")
			sb.WriteString(strconv.Itoa(i))
			sb.WriteString(": phase = ")
			sb.WriteString(strconv.Itoa(i + 1))
			sb.WriteString("; work(); phase = 0; break;\n")
		}
		sb.WriteString("    }\n  } finally { record(phase); }\n}\n")

		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/catch-switch.ts", PathKey: "/catch-switch.ts"}, sb.String(), core.ScriptKindTS)
		binder.BindSourceFile(sf)

		var fnRoot *ast.Node
		reads := make(map[*ast.Node]int)
		var writes []VariableWrite
		var walk func(*ast.Node)
		walk = func(n *ast.Node) {
			switch n.Kind {
			case ast.KindFunctionDeclaration:
				fnRoot = n
			case ast.KindIdentifier:
				if n.Text() == "phase" {
					switch n.Parent.Kind {
					case ast.KindVariableDeclaration, ast.KindBinaryExpression:
						writes = append(writes, VariableWrite{Node: n, Variable: 0})
					default:
						reads[n] = 0
					}
				}
			}
			n.ForEachChild(func(c *ast.Node) bool { walk(c); return false })
		}
		walk(sf.AsNode())
		dead := DeadWrites(fnRoot, reads, writes, 1, &DeadWriteOptions{
			Read:  func(n *ast.Node) bool { return n.Text() == "phase" || n.Text() == "k" },
			Write: func(n *ast.Node) bool { return n.Text() == "phase" },
		})
		if len(dead) != 0 {
			t.Fatalf("DeadWrites count = %d, want 0 (every switch arm can throw via work() before phase = 0)", len(dead))
		}
	})

	t.Run("deeply nested try-catch-finally with break stays linear without exponential finally duplication", func(t *testing.T) {
		const depth = 25
		var sb strings.Builder
		sb.WriteString("function run(c, f, use) {\n  let x = 0;\n  L: {\n")
		for i := range depth {
			sb.WriteString("  try { if (c) break L; f(); } catch { x = ")
			sb.WriteString(strconv.Itoa(i + 1))
			sb.WriteString("; f(); } finally {\n")
		}
		sb.WriteString("  x = 99;\n")
		for range depth {
			sb.WriteString("  }\n")
		}
		sb.WriteString("  }\n  use(x);\n}\n")

		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/nested-break-finally.ts", PathKey: "/nested-break-finally.ts"}, sb.String(), core.ScriptKindTS)
		binder.BindSourceFile(sf)

		var fnRoot *ast.Node
		reads := make(map[*ast.Node]int)
		var writes []VariableWrite
		var walk func(*ast.Node)
		walk = func(n *ast.Node) {
			switch n.Kind {
			case ast.KindFunctionDeclaration:
				fnRoot = n
			case ast.KindIdentifier:
				if n.Text() == "x" {
					switch n.Parent.Kind {
					case ast.KindVariableDeclaration, ast.KindBinaryExpression:
						writes = append(writes, VariableWrite{Node: n, Variable: 0})
					default:
						reads[n] = 0
					}
				}
			}
			n.ForEachChild(func(c *ast.Node) bool { walk(c); return false })
		}
		walk(sf.AsNode())
		// Must finish in milliseconds (O(depth), not 2^25) and not panic.
		_ = DeadWrites(fnRoot, reads, writes, 1, &DeadWriteOptions{
			Read:  func(n *ast.Node) bool { return n.Text() == "x" || n.Text() == "c" },
			Write: func(n *ast.Node) bool { return n.Text() == "x" },
		})
	})

	t.Run("deeply nested try-catch-finally pyramid stays linear", func(t *testing.T) {
		const depth = 200
		var sb strings.Builder
		sb.WriteString("function run(a, use) {\n  let x = 0;\n")
		for i := range depth {
			sb.WriteString("  try { a(); } catch { x = ")
			sb.WriteString(strconv.Itoa(i + 1))
			sb.WriteString("; a(); x = 0; } finally {\n")
		}
		for range depth {
			sb.WriteString("  }\n")
		}
		sb.WriteString("  use(x);\n}\n")

		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/nested-pyramid.ts", PathKey: "/nested-pyramid.ts"}, sb.String(), core.ScriptKindTS)
		binder.BindSourceFile(sf)

		var fnRoot *ast.Node
		reads := make(map[*ast.Node]int)
		var writes []VariableWrite
		var walk func(*ast.Node)
		walk = func(n *ast.Node) {
			switch n.Kind {
			case ast.KindFunctionDeclaration:
				fnRoot = n
			case ast.KindIdentifier:
				if n.Text() == "x" {
					switch n.Parent.Kind {
					case ast.KindVariableDeclaration, ast.KindBinaryExpression:
						writes = append(writes, VariableWrite{Node: n, Variable: 0})
					default:
						reads[n] = 0
					}
				}
			}
			n.ForEachChild(func(c *ast.Node) bool { walk(c); return false })
		}
		walk(sf.AsNode())
		dead := DeadWrites(fnRoot, reads, writes, 1, &DeadWriteOptions{
			Read:  func(n *ast.Node) bool { return n.Text() == "x" },
			Write: func(n *ast.Node) bool { return n.Text() == "x" },
		})
		// Every `x = i+1` inside each catch is overwritten by `x = 0` and none of
		// the nested finally blocks read `x`, so all `depth` writes are dead.
		if len(dead) != depth {
			t.Fatalf("DeadWrites count = %d, want %d", len(dead), depth)
		}
	})

	t.Run("nested try-catch-finally pyramids with reads and outer finally stay linear", func(t *testing.T) {
		// Covers both Round 2 Bug 4 pyramids:
		// (a) reads inside innermost finally + read after outermost try
		// (b) nested pyramid inside outer catch...finally reading x.
		const depth = 250
		for _, tc := range []struct {
			name    string
			build   func() string
			wantMin int
		}{
			{
				name: "reads inside innermost finally and after outermost try",
				build: func() string {
					var sb strings.Builder
					sb.WriteString("function run(a, use) {\n  let x = 0;\n")
					for i := range depth {
						sb.WriteString("  try { a(); } catch { x = ")
						sb.WriteString(strconv.Itoa(i + 1))
						sb.WriteString("; a(); } finally {\n")
					}
					sb.WriteString("  use(x);\n")
					for range depth {
						sb.WriteString("  }\n")
					}
					sb.WriteString("  use(x);\n}\n")
					return sb.String()
				},
				wantMin: 0,
			},
			{
				name: "nested pyramid inside outer catch-finally",
				build: func() string {
					var sb strings.Builder
					sb.WriteString("function run(a, use) {\n  let x = 0;\n  try { a(); } catch {\n")
					for i := range depth {
						sb.WriteString("    try { a(); } catch { x = ")
						sb.WriteString(strconv.Itoa(i + 1))
						sb.WriteString("; a(); } finally {\n")
					}
					for range depth {
						sb.WriteString("    }\n")
					}
					sb.WriteString("  } finally { use(x); }\n}\n")
					return sb.String()
				},
				wantMin: 0,
			},
			{
				name: "nested pyramid with escaping break to outer label",
				build: func() string {
					var sb strings.Builder
					sb.WriteString("function run(a, cond, use) {\n  let x = 0;\n  L: {\n")
					for i := range depth {
						sb.WriteString("    try { a(); } catch { x = ")
						sb.WriteString(strconv.Itoa(i + 1))
						sb.WriteString("; a(); } finally {\n")
					}
					sb.WriteString("    if (cond) break L;\n")
					for range depth {
						sb.WriteString("    }\n")
					}
					sb.WriteString("  }\n  use(x);\n}\n")
					return sb.String()
				},
				wantMin: 0,
			},
			{
				name: "nested pyramid with escaping break to label inside outer finally",
				build: func() string {
					var sb strings.Builder
					sb.WriteString("function run(a, cond, use) {\n  let x = 0;\n  try { a(); } finally {\n    L0: {\n")
					for i := range depth {
						sb.WriteString("      try { a(); } catch { x = ")
						sb.WriteString(strconv.Itoa(i + 1))
						sb.WriteString("; a(); } finally {\n")
					}
					sb.WriteString("      if (cond) break L0;\n")
					for range depth {
						sb.WriteString("      }\n")
					}
					sb.WriteString("    }\n    use(x);\n  }\n}\n")
					return sb.String()
				},
				wantMin: 0,
			},
			{
				name: "deep multi-stage catch-finally break chain converges linearly",
				build: func() string {
					const stages = 150
					var sb strings.Builder
					sb.WriteString("function run(a, b, c, d, cond, use) {\n  let x = 0;\n  try { a(); } catch {\n")
					for i := range stages {
						sb.WriteString("    try { b(); } catch { c(); } finally {\n      L")
						sb.WriteString(strconv.Itoa(i))
						sb.WriteString(": {\n        try { d(); } catch {\n")
					}
					sb.WriteString("          x = 1;\n          d();\n          x = 2;\n")
					for i := stages - 1; i >= 0; i-- {
						sb.WriteString("          x = 9;\n        } finally {\n          if (cond) { break L")
						sb.WriteString(strconv.Itoa(i))
						sb.WriteString("; } else { x = 8; }\n        }\n      }\n    }\n")
					}
					sb.WriteString("    x = 3;\n  } finally {\n    use(x);\n  }\n}\n")
					return sb.String()
				},
				wantMin: 1, // only `x = 2` is immediately overwritten by `x = 9`
			},
			{
				name: "deep labeled-finally break staircase stays linear",
				build: func() string {
					var sb strings.Builder
					sb.WriteString("function run(a, cond, use) {\n  let x = 0;\n")
					for i := range depth {
						sb.WriteString("  L")
						sb.WriteString(strconv.Itoa(i))
						sb.WriteString(": { try { a(); } catch { x = ")
						sb.WriteString(strconv.Itoa(i + 1))
						sb.WriteString("; a(); } finally { if (cond) break L")
						sb.WriteString(strconv.Itoa(i))
						sb.WriteString(";\n")
					}
					sb.WriteString("  use(x);\n")
					for range depth {
						sb.WriteString("  } }\n")
					}
					sb.WriteString("  use(x);\n}\n")
					return sb.String()
				},
				wantMin: 0,
			},
			{
				name: "many parallel switch arms with nested catch-finally stay linear",
				build: func() string {
					const arms = 200
					var sb strings.Builder
					sb.WriteString("function run(a, b, c, d, c2, d2, pre2, g2, k, cond2, cond3, use) {\n  let x = 0;\n  try { a(); } catch {\n    try { b(); } catch { c(); } finally {\n      switch (k) {\n")
					for i := range arms {
						sb.WriteString("        case ")
						sb.WriteString(strconv.Itoa(i))
						sb.WriteString(": try { d(); x = 9; } catch { c2(); x = 9; } finally { L")
						sb.WriteString(strconv.Itoa(i))
						sb.WriteString(": { try { d2(); x = 9; } catch { if (cond3) { x = 7; pre2(); } else { g2(); x = 5; } x = 5; } finally { if (cond2) break L")
						sb.WriteString(strconv.Itoa(i))
						sb.WriteString("; else x = 6; } } } break;\n")
					}
					sb.WriteString("      }\n    }\n    x = 3;\n  } finally { use(x); }\n}\n")
					return sb.String()
				},
				wantMin: 200, // one `x = 5` before `x = 5` per arm
			},
			{
				name: "64 nested try-finally blocks with 64 inner calls reuse cached throw chain",
				build: func() string {
					const nest = 64
					var sb strings.Builder
					sb.WriteString("function run(a, use) {\n  let x = 0;\n")
					for range nest {
						sb.WriteString("  try {\n")
					}
					for i := range nest {
						sb.WriteString("    x = ")
						sb.WriteString(strconv.Itoa(i + 1))
						sb.WriteString("; a();\n")
					}
					for range nest {
						sb.WriteString("  } finally { use(x); }\n")
					}
					sb.WriteString("}\n")
					return sb.String()
				},
				wantMin: 1, // only `let x = 0` is overwritten before the first `a()` call
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				sf := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/pyramid.ts", PathKey: "/pyramid.ts"}, tc.build(), core.ScriptKindTS)
				binder.BindSourceFile(sf)

				var fnRoot *ast.Node
				reads := make(map[*ast.Node]int)
				var writes []VariableWrite
				var walk func(*ast.Node)
				walk = func(n *ast.Node) {
					switch n.Kind {
					case ast.KindFunctionDeclaration:
						fnRoot = n
					case ast.KindIdentifier:
						if n.Text() == "x" {
							switch n.Parent.Kind {
							case ast.KindVariableDeclaration, ast.KindBinaryExpression:
								writes = append(writes, VariableWrite{Node: n, Variable: 0})
							default:
								reads[n] = 0
							}
						}
					}
					n.ForEachChild(func(c *ast.Node) bool { walk(c); return false })
				}
				walk(sf.AsNode())
				dead := DeadWrites(fnRoot, reads, writes, 1, &DeadWriteOptions{
					Read:  func(n *ast.Node) bool { return n.Text() == "x" },
					Write: func(n *ast.Node) bool { return n.Text() == "x" },
				})
				if len(dead) != tc.wantMin {
					t.Fatalf("DeadWrites count = %d, want %d", len(dead), tc.wantMin)
				}
			})
		}
	})
}

func TestDeadWritesBinderAlwaysTruthyLoopParity(t *testing.T) {
	cases := []struct {
		name string
		code string
	}{
		{
			name: "while numeric truthy literal",
			code: `function f() { let x = 1; while (1) {} console.log(x); }`,
		},
		{
			name: "while string truthy literal",
			code: `function f() { let x = 1; while ("x") {} console.log(x); }`,
		},
		{
			name: "while regex truthy literal",
			code: `function f() { let x = 1; while (/a/) {} console.log(x); }`,
		},
		{
			name: "while bigint truthy literal",
			code: `function f() { let x = 1; while (1n) {} console.log(x); }`,
		},
		{
			name: "do-while numeric truthy literal",
			code: `function f() { let x = 1; do {} while (1); console.log(x); }`,
		},
		{
			name: "multi-write before while numeric truthy literal",
			code: `function f() { let x = 0; x = 1; while (1) {} console.log(x); }`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sf := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/truthy_loop.ts", PathKey: "/truthy_loop.ts"}, tc.code, core.ScriptKindTS)
			binder.BindSourceFile(sf)

			var fnRoot *ast.Node
			reads := make(map[*ast.Node]int)
			var writes []VariableWrite
			var walk func(*ast.Node)
			walk = func(n *ast.Node) {
				switch n.Kind {
				case ast.KindFunctionDeclaration:
					fnRoot = n
				case ast.KindIdentifier:
					if n.Text() == "x" {
						switch n.Parent.Kind {
						case ast.KindVariableDeclaration, ast.KindBinaryExpression:
							writes = append(writes, VariableWrite{Node: n, Variable: 0})
						default:
							reads[n] = 0
						}
					}
				}
				n.ForEachChild(func(c *ast.Node) bool { walk(c); return false })
			}
			walk(sf.AsNode())

			dead := DeadWrites(fnRoot, reads, writes, 1, nil)
			cfgDead := deadWritesFromCFG(fnRoot, reads, writes, 1, false, nil)
			if len(dead) != len(writes) || len(dead) != len(cfgDead) {
				t.Fatalf("DeadWrites count = %d, CFG count = %d, want %d", len(dead), len(cfgDead), len(writes))
			}
		})
	}
}

func TestBuilderReusesWithoutScopeEvaluator(t *testing.T) {
	// Exercise both coercionThrow (expressions.go: BigInt division requires
	// folding) and bindingFacts (patterns.go: object destructuring requires
	// EvalBinding) within one Builder so lazy withoutScope reuse is covered.
	const source = `function f(use: (v: unknown) => void) {
  let x = 0;
  try {
    const a = 4n / 2n;
    const { c } = { c: 1 };
    x = Number(a) + c;
  } catch {
    use(x);
  }
}`
	sf := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/without_scope.ts", PathKey: "/without_scope.ts"}, source, core.ScriptKindTS)
	binder.BindSourceFile(sf)
	fn := sf.Statements.Nodes[0]

	b := newBuilder(Hooks{}, nil)
	b.safeRead = func(*ast.Node) bool { return true }
	b.build(fn)
	if b.withoutScope == nil {
		t.Fatal("expected lazy withoutScope evaluator to be initialized during try coercion/binding analysis")
	}
}

func TestDeadWritesFromBinderPreconditionFastFail(t *testing.T) {
	t.Run("parameter write fails precondition before AST walk", func(t *testing.T) {
		const source = `function f(x: number) { x = 1; return x; }`
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/param.ts", PathKey: "/param.ts"}, source, core.ScriptKindTS)
		binder.BindSourceFile(sf)
		fn := sf.Statements.Nodes[0]
		paramID := fn.ParameterList().Nodes[0].Name()
		var assignID, readID *ast.Node
		var walk func(*ast.Node)
		walk = func(n *ast.Node) {
			if n.Kind == ast.KindIdentifier && n.Text() == "x" && n != paramID {
				if n.Parent.Kind == ast.KindBinaryExpression {
					assignID = n
				} else {
					readID = n
				}
			}
			n.ForEachChild(func(c *ast.Node) bool { walk(c); return false })
		}
		walk(fn)
		writes := []VariableWrite{{Node: paramID, Variable: 0}, {Node: assignID, Variable: 0}}
		reads := map[*ast.Node]int{readID: 0}
		if dead, ok := deadWritesFromBinder(fn, reads, writes); ok || len(dead) != 0 {
			t.Fatalf("deadWritesFromBinder = (%v, %v), want (nil, false)", dead, ok)
		}
		dead := DeadWrites(fn, reads, writes, 1, nil)
		if len(dead) != 1 || dead[0] != paramID {
			t.Fatalf("DeadWrites = %v, want only parameter write", dead)
		}
	})

	t.Run("type assertion write target and nil FlowNode fail precondition", func(t *testing.T) {
		const source = `function f() { let x: any = 1; (x as any) = 2; return x; }`
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/assert.ts", PathKey: "/assert.ts"}, source, core.ScriptKindTS)
		binder.BindSourceFile(sf)
		fn := sf.Statements.Nodes[0]
		var declID, assertID, readID *ast.Node
		var walk func(*ast.Node)
		walk = func(n *ast.Node) {
			if n.Kind == ast.KindIdentifier && n.Text() == "x" {
				switch n.Parent.Kind {
				case ast.KindVariableDeclaration:
					declID = n
				case ast.KindAsExpression:
					assertID = n
				default:
					readID = n
				}
			}
			n.ForEachChild(func(c *ast.Node) bool { walk(c); return false })
		}
		walk(fn)
		writes := []VariableWrite{{Node: declID, Variable: 0}, {Node: assertID, Variable: 0}}
		reads := map[*ast.Node]int{readID: 0}
		if dead, ok := deadWritesFromBinder(fn, reads, writes); ok || len(dead) != 0 {
			t.Fatalf("deadWritesFromBinder = (%v, %v), want (nil, false)", dead, ok)
		}
		// Unbound identifier read has nil FlowNode and must fast-fail without panic.
		sfUnbound := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/unbound.ts", PathKey: "/unbound.ts"}, `function g() { let y = 1; return y; }`, core.ScriptKindTS)
		gFn := sfUnbound.Statements.Nodes[0]
		var gDecl, gRead *ast.Node
		var walkG func(*ast.Node)
		walkG = func(n *ast.Node) {
			if n.Kind == ast.KindIdentifier && n.Text() == "y" {
				if n.Parent.Kind == ast.KindVariableDeclaration {
					gDecl = n
				} else {
					gRead = n
				}
			}
			n.ForEachChild(func(c *ast.Node) bool { walkG(c); return false })
		}
		walkG(gFn)
		if dead, ok := deadWritesFromBinder(gFn, map[*ast.Node]int{gRead: 0}, []VariableWrite{{Node: gDecl, Variable: 0}}); ok || len(dead) != 0 {
			t.Fatalf("unbound deadWritesFromBinder = (%v, %v), want (nil, false)", dead, ok)
		}
	})
}

func TestEmitOptionsResolveClassEmitLazy(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		source    string
		wantCalls int
	}{
		{
			name:      "plain class and uninitialized static field",
			source:    `class C { static x: number; run() { let v = 1; v = 2; return v; } }`,
			wantCalls: 0,
		},
		{
			name:      "decorated class resolves once",
			source:    `declare function dec(v: any): any; @dec class C { static a = 1; static b = 2; }`,
			wantCalls: 1,
		},
		{
			name:      "static field initializer resolves once across classes",
			source:    `try { class C { static a = 1; } class D { static b = 2; } } catch {}`,
			wantCalls: 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sf := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/lazy_emit.ts", PathKey: "/lazy_emit.ts"}, tc.source, core.ScriptKindTS)
			binder.BindSourceFile(sf)
			calls := 0
			BuildDataflow(sf.AsNode(), Hooks{}, DataflowOptions{
				Emit: EmitOptions{
					ResolveClassEmit: func() (bool, bool) {
						calls++
						return true, false
					},
				},
			})
			if calls != tc.wantCalls {
				t.Fatalf("ResolveClassEmit calls = %d, want %d", calls, tc.wantCalls)
			}
		})
	}
}

func BenchmarkDeadWritesFromBinderFastFail(b *testing.B) {
	var sb strings.Builder
	sb.WriteString("function large(x: number) {\n")
	for i := range 200 {
		sb.WriteString("  const v")
		sb.WriteString(strconv.Itoa(i))
		sb.WriteString(" = x + ")
		sb.WriteString(strconv.Itoa(i))
		sb.WriteString(";\n")
	}
	sb.WriteString("  x = 1;\n  return x;\n}\n")
	sf := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/bench_fast_fail.ts", PathKey: "/bench_fast_fail.ts"}, sb.String(), core.ScriptKindTS)
	binder.BindSourceFile(sf)
	fn := sf.Statements.Nodes[0]
	paramID := fn.ParameterList().Nodes[0].Name()
	var assignID, readID *ast.Node
	var walk func(*ast.Node)
	walk = func(n *ast.Node) {
		if n.Kind == ast.KindIdentifier && n.Text() == "x" && n != paramID {
			if n.Parent.Kind == ast.KindBinaryExpression && n.Parent.AsBinaryExpression().Left == n {
				assignID = n
			} else if n.Parent.Kind == ast.KindReturnStatement {
				readID = n
			}
		}
		n.ForEachChild(func(c *ast.Node) bool { walk(c); return false })
	}
	walk(fn)
	writes := []VariableWrite{{Node: paramID, Variable: 0}, {Node: assignID, Variable: 0}}
	reads := map[*ast.Node]int{readID: 0}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, ok := deadWritesFromBinder(fn, reads, writes); ok {
			b.Fatal("expected parameter write to reject binder flow")
		}
	}
}
