package cfg

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
)

func TestPathAnalysis(t *testing.T) {
	t.Parallel()
	for _, testCase := range []struct {
		name          string
		code          string
		event         string
		wantReachable bool
		wantCyclic    bool
		wantEvery     bool
		wantEarly     bool
	}{
		{
			name:          "unconditional after branch",
			code:          `function f(x) { if (x) consume(); markHook(); }`,
			event:         "markHook",
			wantReachable: true,
			wantEvery:     true,
		},
		{
			name:          "conditional branch",
			code:          `function f(x) { if (x) markHook(); }`,
			event:         "markHook",
			wantReachable: true,
			wantEvery:     false,
		},
		{
			name:          "short circuit before early return",
			code:          `function f(x, y) { if (!x || y) return; markHook(); }`,
			event:         "markHook",
			wantReachable: true,
			wantEvery:     false,
			wantEarly:     true,
		},
		{
			name:          "loop condition",
			code:          `function f() { for (; markHook(); ) {} }`,
			event:         "markHook",
			wantReachable: true,
			wantCyclic:    false,
			wantEvery:     true,
		},
		{
			name:          "short circuit inside loop condition",
			code:          `function f(x) { for (; x && markHook(); ) {} }`,
			event:         "markHook",
			wantReachable: true,
			wantCyclic:    true,
			wantEvery:     false,
		},
		{
			name:          "empty for loop header",
			code:          `function f() { for (;;) { markHook(); } }`,
			event:         "markHook",
			wantReachable: true,
			wantCyclic:    false,
			wantEvery:     true,
		},
		{
			name:          "branch inside empty for loop",
			code:          `function f(x) { for (;;) { if (x) markHook(); } }`,
			event:         "markHook",
			wantReachable: true,
			wantCyclic:    true,
			wantEvery:     true,
		},
		{
			name:          "loop body",
			code:          `function f(x) { for (; x; ) { markHook(); } }`,
			event:         "markHook",
			wantReachable: true,
			wantCyclic:    true,
			wantEvery:     false,
		},
		{
			name: "switch break stops outer cycle",
			code: `function f(xs) {
				for (const x of xs) switch (x) {
					case 0: break;
					case 1: markHook(); break;
				}
			}`,
			event:         "markHook",
			wantReachable: true,
			wantCyclic:    false,
			wantEvery:     false,
			wantEarly:     true,
		},
		{
			name: "switch return keeps outer cycle",
			code: `function f(xs) {
				for (const x of xs) switch (x) {
					case 0: return;
					case 1: markHook(); break;
				}
			}`,
			event:         "markHook",
			wantReachable: true,
			wantCyclic:    true,
			wantEvery:     false,
			wantEarly:     true,
		},
		{
			name:          "uncaught throw is not a final path",
			code:          `function f(x) { if (x) throw x; markHook(); }`,
			event:         "markHook",
			wantReachable: true,
			wantEvery:     true,
		},
		{
			name:          "unreachable",
			code:          `function f() { return; markHook(); }`,
			event:         "markHook",
			wantReachable: false,
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			graph, locations := buildPathTestGraph(t, testCase.code)
			analysis := AnalyzePaths(graph)
			blocks := locations[testCase.event]
			if len(blocks) != 1 {
				t.Fatalf("event %q was laid out in %d blocks, want 1", testCase.event, len(blocks))
			}
			block := blocks[0]
			if got := block.Reachable; got != testCase.wantReachable {
				t.Fatalf("reachable = %v, want %v", got, testCase.wantReachable)
			}
			if !block.Reachable {
				return
			}
			if got := analysis.IsCyclic(block); got != testCase.wantCyclic {
				t.Errorf("cyclic = %v, want %v", got, testCase.wantCyclic)
			}
			if got := analysis.IsOnEveryFinalPath(block); got != testCase.wantEvery {
				t.Errorf("on every final path = %v, want %v", got, testCase.wantEvery)
			}
			shortestFinal, hasFinal := analysis.ShortestExitPathFromStart()
			shortestEvent, reachable := analysis.ShortestPathFromStart(block)
			gotEarly := hasFinal && reachable && shortestFinal < shortestEvent
			if analysis.IsExit(block) {
				gotEarly = hasFinal && reachable && shortestFinal <= shortestEvent
			}
			gotEarly = gotEarly && !analysis.IsOnEveryFinalPath(block)
			if gotEarly != testCase.wantEarly {
				t.Errorf("early final = %v (final=%d, event=%d), want %v", gotEarly, shortestFinal, shortestEvent, testCase.wantEarly)
			}
		})
	}
}

func TestPossibleThrowThroughFinallyIsExcluded(t *testing.T) {
	t.Parallel()
	graph, locations := buildPathTestGraph(t, `
		function f() {
			try {
				mayThrow();
				markInside();
			} finally {
				cleanup();
			}
			markAfter();
		}
	`)
	analysis := AnalyzePaths(graph)
	if !analysis.IsOnEveryFinalPath(locations["markInside"][0]) {
		t.Fatal("the thrown path that bypasses markInside should not count as a final path")
	}
	if !analysis.IsOnEveryFinalPath(locations["markAfter"][0]) {
		t.Fatal("a possible throw through finally should rejoin before markAfter")
	}
}

func TestYieldDoesNotHideLoopBackEdge(t *testing.T) {
	t.Parallel()
	graph, locations := buildPathTestGraph(t, `
		function* f(condition) {
			while (condition) {
				markHook();
				yield condition;
			}
		}
	`)
	block := locations["markHook"][0]
	if analysis := AnalyzePaths(graph); !analysis.IsCyclic(block) {
		t.Fatal("a resumable yield must not hide the loop back edge")
	}
}

func TestFinalPathCountSaturates(t *testing.T) {
	t.Parallel()
	for _, testCase := range []struct {
		name string
		code string
		want bool
	}{
		{name: "return", code: `function f() { return; }`, want: true},
		{name: "throw", code: `function f() { throw value; }`, want: false},
		{name: "continue plus loop exit", code: `function f(x) { while (x) { continue; } }`, want: true},
		{name: "break plus loop exit", code: `function f(x) { while (x) { break; } }`, want: false},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			graph, _ := buildPathTestGraph(t, testCase.code)
			if got := AnalyzePaths(graph).HasSingleFinalPath(); got != testCase.want {
				t.Fatalf("single final path = %v, want %v", got, testCase.want)
			}
		})
	}
}

func TestPathAnalysisRejectsProvisionallyReachableLayout(t *testing.T) {
	t.Parallel()
	graph, locations := buildPathTestGraph(t, `
		function f(condition) {
			for (; condition; markHook()) {
				return;
			}
		}
	`)
	block := locations["markHook"][0]
	if !block.Reachable {
		t.Fatal("the incrementor should be provisionally reachable while it is laid out")
	}
	if _, reachable := AnalyzePaths(graph).ShortestPathFromStart(block); reachable {
		t.Fatal("the incrementor should have no actual path from the graph entry")
	}
}

func buildPathTestGraph(t *testing.T, code string) (*Graph[string], map[string][]*Block[string]) {
	t.Helper()
	source := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/test.ts",
		PathKey:  "/test.ts",
	}, code, core.ScriptKindTS)
	var root *ast.Node
	source.AsNode().ForEachChild(func(node *ast.Node) bool {
		if ast.IsFunctionLike(node) {
			root = node
			return true
		}
		return false
	})
	if root == nil {
		t.Fatal("test source has no function root")
	}

	graph := Build(root, Hooks[string]{
		Expression: func(builder *Builder[string], node *ast.Node) {
			if node.Kind != ast.KindCallExpression {
				return
			}
			callee := node.AsCallExpression().Expression
			if callee != nil && callee.Kind == ast.KindIdentifier {
				name := callee.AsIdentifier().Text
				if len(name) >= 4 && name[:4] == "mark" {
					builder.Emit(name)
				}
			}
		},
	})
	locations := make(map[string][]*Block[string])
	for _, block := range graph.Blocks {
		for _, event := range block.Events {
			locations[event] = append(locations[event], block)
		}
	}
	return graph, locations
}

type baselineCycleAnalyzer[E any] struct {
	graph  *Graph[E]
	blocks []pathBlockState
	state  []cycleBlockState
	path   []int
}

func newBaselineCycleAnalyzer[E any](graph *Graph[E]) *baselineCycleAnalyzer[E] {
	blockCount := len(graph.Blocks)
	blocks := make([]pathBlockState, blockCount)
	for _, block := range graph.ThrownBlocks {
		if block != nil && block.Reachable {
			blocks[block.Index()].flags |= pathThrown | pathExit
		}
	}
	for _, block := range graph.FinalBlocks {
		if block != nil && block.Reachable {
			blocks[block.Index()].flags |= pathExit
			if blocks[block.Index()].flags&pathThrown != 0 {
				continue
			}
			blocks[block.Index()].flags |= pathFinal
		}
	}
	cp := newCyclePaths(graph, blocks)
	b := &baselineCycleAnalyzer[E]{
		graph:  graph,
		blocks: blocks,
		state:  cp.state,
		path:   cp.path,
	}
	b.countToEnd(0)
	return b
}

func (b *baselineCycleAnalyzer[E]) countToEnd(index int) bool {
	return b.count(index, -1)
}

func (b *baselineCycleAnalyzer[E]) isCyclic(block *Block[E]) bool {
	b.countToEnd(block.Index())
	return b.blocks[block.Index()].flags&pathCyclic != 0
}

func (b *baselineCycleAnalyzer[E]) count(index int, barrierStart int) bool {
	if active := b.state[index].activeAt; active >= 0 {
		cycleStart := int(active) + 1
		cycleEnd := len(b.path)
		if barrierStart > int(active) {
			cycleEnd = barrierStart
		}
		for _, member := range b.path[cycleStart:cycleEnd] {
			b.blocks[member].flags |= pathCyclic
		}
		return false
	}
	if b.state[index].flags&cycleToKnown != 0 {
		return b.state[index].flags&cycleToEnd != 0
	}

	b.state[index].activeAt = int32(len(b.path))
	b.path = append(b.path, index)
	hasPath := false
	block := b.graph.Blocks[index]
	traverse := b.state[index].flags&cycleThrown == 0
	if !traverse {
		for _, successor := range block.Successors {
			if successor != nil && successor.Reachable {
				traverse = true
				break
			}
		}
	}
	if traverse {
		hasPath = b.blocks[index].flags&pathFinal != 0
		hasSuccessor := false
		for successorIndex, successor := range block.Successors {
			if successor == nil || !successor.Reachable {
				continue
			}
			hasSuccessor = true
			nextBarrier := barrierStart
			if successorIndex < len(block.cycleBarrier) && block.cycleBarrier[successorIndex] {
				nextBarrier = len(b.path)
			}
			if b.count(successor.Index(), nextBarrier) {
				hasPath = true
			}
		}
		if !hasSuccessor && b.state[index].flags&cycleThrown == 0 {
			hasPath = true
		}
	}
	b.path = b.path[:len(b.path)-1]
	b.state[index].activeAt = -1

	if hasPath || !b.graph.Blocks[index].Reachable {
		b.state[index].flags |= cycleToKnown
		if hasPath {
			b.state[index].flags |= cycleToEnd
		} else {
			b.state[index].flags &^= cycleToEnd
		}
	} else {
		b.state[index].flags &^= cycleToKnown
	}
	return hasPath
}

func TestCycleEntryHeadDeadEndIsMarkedFromInsideCycle(t *testing.T) {
	t.Parallel()
	// 0 -> 1 <-> 2 -> 3 (thrown dead-end).
	// During AnalyzePaths (countToEnd(0)), block 1 is the cycle entry head so
	// cycleStart = active(1)+1 marks only block 2 as cyclic. Block 1 MUST NOT
	// cache cycleToKnown (minActiveReached == 1 != math.MaxInt) so a subsequent
	// IsCyclic(block 1) after IsCyclic(block 2) marks block 1 as cyclic.
	blocks := make([]*Block[int], 4)
	for i := range blocks {
		blocks[i] = &Block[int]{Reachable: true, index: int32(i)}
	}
	blocks[0].Successors = []*Block[int]{blocks[1]}
	blocks[1].Successors = []*Block[int]{blocks[2]}
	blocks[2].Successors = []*Block[int]{blocks[1], blocks[3]}
	graph := &Graph[int]{
		Blocks:       blocks,
		ThrownBlocks: []*Block[int]{blocks[3]},
	}

	got := AnalyzePaths(graph)
	want := newBaselineCycleAnalyzer(graph)
	for _, idx := range []int{2, 1, 0, 3} {
		if gotC, wantC := got.IsCyclic(blocks[idx]), want.isCyclic(blocks[idx]); gotC != wantC {
			t.Fatalf("block %d IsCyclic = %v, want %v", idx, gotC, wantC)
		}
	}
	if !got.IsCyclic(blocks[1]) {
		t.Fatal("cycle entry head leading only to throw should be cyclic once queried from inside cycle")
	}
}

func TestCyclePathsDifferentialFuzz(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(0x5eed1234, 0x99887766))

	for graphIdx := range 1000 {
		// Keep n <= 12 so the un-memoized exponential baseline reference finishes quickly.
		n := 2 + rng.IntN(11)
		blocks := make([]*Block[int], n)
		for i := range n {
			reachable := i == 0 || rng.IntN(8) != 0
			blocks[i] = &Block[int]{
				Reachable: reachable,
				index:     int32(i),
			}
		}

		var finals, thrownBlocks []*Block[int]
		for i := range n {
			deg := rng.IntN(4)
			if deg > 0 {
				successors := make([]*Block[int], 0, deg)
				var barriers []bool
				for s := range deg {
					target := blocks[rng.IntN(n)]
					successors = append(successors, target)
					if rng.IntN(6) == 0 {
						if barriers == nil {
							barriers = make([]bool, deg)
						}
						barriers[s] = true
					}
				}
				blocks[i].Successors = successors
				blocks[i].cycleBarrier = barriers
			}
			if rng.IntN(5) == 0 {
				thrownBlocks = append(thrownBlocks, blocks[i])
			}
			if rng.IntN(5) == 0 {
				finals = append(finals, blocks[i])
			}
		}

		graph := &Graph[int]{
			Blocks:       blocks,
			FinalBlocks:  finals,
			ThrownBlocks: thrownBlocks,
		}

		// Check three distinct query schedules (forward, reverse, random permutation)
		// because cyclePaths memoization order is intentionally order-sensitive.
		for schedule := range 3 {
			got := AnalyzePaths(graph)
			want := newBaselineCycleAnalyzer(graph)

			for i := range n {
				gotHas := got.cyclePaths.state[i].flags&cycleToEnd != 0
				wantHas := want.state[i].flags&cycleToEnd != 0
				if gotHas != wantHas {
					t.Fatalf("graph %d schedule %d initial block %d cycleToEnd = %v, want %v", graphIdx, schedule, i, gotHas, wantHas)
				}
				gotFlag := got.blocks[i].flags&pathCyclic != 0
				wantFlag := want.blocks[i].flags&pathCyclic != 0
				if gotFlag != wantFlag {
					t.Fatalf("graph %d schedule %d initial block %d pathCyclic = %v, want %v", graphIdx, schedule, i, gotFlag, wantFlag)
				}
			}

			order := make([]int, n)
			for i := range n {
				switch schedule {
				case 0:
					order[i] = i
				case 1:
					order[i] = n - 1 - i
				default:
					order[i] = i
				}
			}
			if schedule == 2 {
				rng.Shuffle(n, func(i, j int) { order[i], order[j] = order[j], order[i] })
			}

			for _, idx := range order {
				gotEnd := got.cyclePaths.countToEnd(idx)
				wantEnd := want.countToEnd(idx)
				if gotEnd != wantEnd {
					t.Fatalf("graph %d schedule %d countToEnd(%d) = %v, want %v", graphIdx, schedule, idx, gotEnd, wantEnd)
				}
				gotC := got.IsCyclic(blocks[idx])
				wantC := want.isCyclic(blocks[idx])
				if gotC != wantC {
					t.Fatalf("graph %d schedule %d IsCyclic(%d) = %v, want %v", graphIdx, schedule, idx, gotC, wantC)
				}
			}
		}
	}
}

func buildDiamondThrowGraph(b testing.TB, diamonds int, endWithThrow bool) *Graph[string] {
	b.Helper()
	var sb strings.Builder
	sb.WriteString("function f(x) {\n")
	for i := range diamonds {
		fmt.Fprintf(&sb, "  if (x[%d]) step(%d); else other(%d);\n", i, i, i)
	}
	if endWithThrow {
		sb.WriteString("  throw new Error('boom');\n}\n")
	} else {
		sb.WriteString("  return x;\n}\n")
	}
	source := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/bench.ts",
		PathKey:  "/bench.ts",
	}, sb.String(), core.ScriptKindTS)
	var root *ast.Node
	source.AsNode().ForEachChild(func(node *ast.Node) bool {
		if ast.IsFunctionLike(node) {
			root = node
			return true
		}
		return false
	})
	if root == nil {
		b.Fatal("benchmark source has no function root")
	}
	return Build(root, Hooks[string]{})
}

func TestAnalyzePaths22DiamondThrow(t *testing.T) {
	t.Parallel()
	graph := buildDiamondThrowGraph(t, 22, true)
	analysis := AnalyzePaths(graph)
	for _, blk := range graph.Blocks {
		if analysis.IsCyclic(blk) {
			t.Fatalf("acyclic diamond-throw block %d reported cyclic", blk.Index())
		}
	}
}

func BenchmarkAnalyzePathsNormal4Diamonds(b *testing.B) {
	graph := buildDiamondThrowGraph(b, 4, false)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		analysis := AnalyzePaths(graph)
		for _, blk := range graph.Blocks {
			_ = analysis.IsCyclic(blk)
		}
	}
}

func BenchmarkAnalyzePaths22DiamondThrow(b *testing.B) {
	graph := buildDiamondThrowGraph(b, 22, true)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		analysis := AnalyzePaths(graph)
		for _, blk := range graph.Blocks {
			_ = analysis.IsCyclic(blk)
		}
	}
}
