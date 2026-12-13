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

func TestImplicitCallsCanReachCatch(t *testing.T) {
	for _, body := range []string{
		"return <div />;",
		"try { throw 1; } catch { return 1n / 0n; } finally {}",
		"try { throw 1; } catch { return 1n + 0; } finally {}",
		"try { throw 1; } catch { return +1n; } finally {}",
		"const { a: {} } = {};",
		"const {} = this ?? null;",
		"const {} = void 0;",
		"return { ...{ get x() { throw 1; } } };",
		"try { work(); } catch { return retry(); } finally {} return 1;",
		"try { throw null; } catch ({}) { return 1; } finally {}",
		"try { throw 1; } catch { const {} = null; return 2; } finally {}",
		"try { throw 1; } catch { [] = null; return 2; } finally {}",
		"try { throw 1; } catch { return `${{ toString() { throw 2; } }}`; } finally {}",
		"try { throw 1; } catch { [...null]; return 2; } finally {}",
		"try { return <div />; } finally {}",
		"try { <div />; } finally {} return 1;",
		"@(() => { throw 1; }) class C {} return 1;",
	} {
		source := "function render() { try { " + body + " } catch {} }"
		file := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/render.tsx", PathKey: "/render.tsx"}, source, core.ScriptKindTSX)
		if !Build(file.Statements.Nodes[0], Hooks[struct{}]{}).EndReachable {
			t.Errorf("a throwing implicit call can fall through the catch in %s", body)
		}
	}
}

func TestSafeOperationsDoNotEnterCatch(t *testing.T) {
	for _, op := range []string{
		"const {} = {};",
		"const {} = !0;",
		"const {} = this ?? {};",
		"const {} = typeof 2;",
		"({} = {});",
		"1n + 2n;",
		"1n / 2n;",
		"(1n + 2n) > 0n;",
		"(1n + 2n) + 3n;",
		`"size=" + 1n + "B";`,
		"await 0;",
		"await void 0;",
		"await (null ?? 1);",
		"await (true && 1);",
		"await typeof 1;",
		"`${1n}`;",
		"`${1n + 2n}`;",
	} {
		graph, _ := buildPathTestGraph(t, "async function f() { try { "+op+" return 1; } catch {} }")
		if graph.EndReachable {
			t.Errorf("unexpected exception from %s", op)
		}
	}
}

func TestCaughtExceptionDoesNotEscapeFinally(t *testing.T) {
	const source = "function run() { try { try { work(); } catch { return 1; } finally {} return 2; } catch {} }"
	file := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/run.ts", PathKey: "/run.ts"}, source, core.ScriptKindTS)
	if Build(file.Statements.Nodes[0], Hooks[struct{}]{}).EndReachable {
		t.Fatal("the inner catch consumes the only exception")
	}
}

func TestCatchThrowRunsEnclosingFinally(t *testing.T) {
	const source = `function run(flag) {
		if (flag) return 1;
		done: {
			try {
				try { throw 1; }
				catch { work(); for (;;) {} }
				finally {}
			} finally { break done; }
		}
	}`
	file := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/run.ts", PathKey: "/run.ts"}, source, core.ScriptKindTS)
	if !Build(file.Statements.Nodes[0], Hooks[struct{}]{}).EndReachable {
		t.Fatal("the outer break can override a throw from work")
	}
}

func TestCatchFallthroughDoesNotSwallowException(t *testing.T) {
	graph, _ := buildPathTestGraph(t, `function run(flag) {
		if (flag) return 1;
		done: {
			try {
				try { throw 1; } catch { work(); } finally {}
				for (;;) {}
			} finally { break done; }
		}
	}`)
	if !graph.EndReachable {
		t.Fatal("a throw from work must skip the loop and reach the outer finally")
	}
}

func TestImplicitExceptionsDoNotCreateFallthrough(t *testing.T) {
	for _, body := range []string{
		"try { throw [1]; } catch ([e]) { return 1; } finally {}",
		"try { throw 1; } catch { work(); return 2; } finally {}",
		"try { return { ...{ enabled: true } }; } catch {}",
	} {
		source := "function run() { " + body + " }"
		file := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/run.ts", PathKey: "/run.ts"}, source, core.ScriptKindTS)
		if Build(file.Statements.Nodes[0], Hooks[struct{}]{}).EndReachable {
			t.Errorf("unexpected fallthrough in %s", body)
		}
	}
}

func TestHookPathsThroughFinally(t *testing.T) {
	for _, tc := range []struct {
		body  string
		every bool
	}{
		{"try { load(); useHook(); return null; } finally { cleanup(); }", true},
		{"try { if (skip) throw 1; useHook(); return null; } finally {}", true},
		{"try { try { <div />; useHook(); } finally {} } catch { return null; }", false},
		{"try { try { <div />; useHook(); } finally {} } catch (e) { throw e; }", true},
		{"try { <div />; useHook(); } finally { return null; }", false},
		{"done: { try { <div />; useHook(); } finally { break done; } }", false},
		{"try { <div />; useHook(); } finally {}", true},
		{"try { throw 1; } catch { work(); } finally { useHook(); return null; }", true},
		{"try { try { throw 1; } catch { work(); } finally { useHook(); } } catch { return null; }", true},
		{"try { throw {}; } catch ({}) { useHook(); } finally {}", true},
		{"try { if (flag) { try { throw 1; } catch { work(); throw 2; } finally {} } useHook(); } finally {}", true},
		// ESLint excludes segments marked both returned and thrown.
		// An independent early return still counts as a final path.
		{"if (flag) useHook(); try { try { throw 1; } catch { return fallback(); } finally {} } finally {}", true},
		{"try { f(); } finally { try { return g(); } finally { useHook(); } }", true},
		{"if (skip) return null; try { f(); } finally { try { return g(); } finally { useHook(); } }", false},
	} {
		source := "function Component() { " + tc.body + " return null; }"
		file := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/render.tsx", PathKey: "/render.tsx"}, source, core.ScriptKindTSX)
		var hook *Block[struct{}]
		graph := Build(file.Statements.Nodes[0], Hooks[struct{}]{Read: func(b *Builder[struct{}], id *ast.Node) {
			if id.Text() == "useHook" {
				hook = b.Current()
			}
		}})
		if hook == nil || !hook.Reachable || AnalyzePaths(graph).IsOnEveryFinalPath(hook) != tc.every {
			t.Errorf("want hook on every non-throwing path = %t in %s", tc.every, tc.body)
		}
	}
}

func TestFinallyBodyHasOneLayout(t *testing.T) {
	const depth = 14
	for _, tc := range []struct{ name, prefix, suffix string }{
		{"jsx", "try { <div />; } finally {", "}"},
		{"catch", "try { <div />; } finally { try {", "} catch {} }"},
		{"binding", "try { <div />; } finally { try {", "} catch (e) {} }"},
		{"handler", "try { <div />; } finally { try {", "} catch (e) { handle(e); } }"},
		{"decorator", "try { @(() => {}) class C {} } finally { try {", "} catch {} }"},
		{"template", "try { `${this}`; } finally { try {", "} catch {} }"},
		{"loop", "try { throw {}; } catch ({}) {} finally { do {", "} while(false); }"},
		{"return", "try { if (flag) return 1; } finally { try {", "} catch (e) { throw e; } }"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := "function run() { try {" + strings.Repeat(tc.prefix, depth) +
				"value; return 1;" + strings.Repeat(tc.suffix, depth) + "} catch { return 2; } }"
			file := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/run.tsx", PathKey: "/run.tsx"}, source, core.ScriptKindTSX)
			if len(file.Diagnostics()) != 0 {
				t.Fatal("invalid fixture")
			}
			visits := 0
			var site *Block[struct{}]
			graph := Build(file.Statements.Nodes[0], Hooks[struct{}]{Read: func(b *Builder[struct{}], id *ast.Node) {
				if id.Text() == "value" {
					site = b.Current()
					visits++
				}
			}})
			if visits != 1 {
				t.Fatalf("visited the innermost read %d times, want one visit", visits)
			}
			if _, ok := AnalyzePaths(graph).ShortestPathFromStart(site); !ok {
				t.Fatal("the innermost read must stay connected")
			}
		})
	}
}

func TestBranchAnalysisVisitsNestedFinallyOnce(t *testing.T) {
	const depth = 14
	source := "function run(dec: any, flag: boolean) {" + strings.Repeat("try { @dec class C {} } finally {", depth) +
		"if (flag) return; else fallback();" + strings.Repeat("}", depth+1)
	file := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/run.ts", PathKey: "/run.ts"}, source, core.ScriptKindTS)
	visits := 0
	AnalyzeIfBranches(file.Statements.Nodes[0], BranchAnalysis{
		SafeRead:     func(*ast.Node) bool { return true },
		IfConsequent: func(*ast.Node, bool, bool) { visits++ },
	})
	if visits != 1 {
		t.Fatalf("innermost if visited %d times, want 1", visits)
	}
}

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

func TestCyclesThroughFinally(t *testing.T) {
	for _, tc := range []struct {
		name   string
		code   string
		cyclic bool
	}{
		{"cleanup already forked to handler", `function f() { while (true) {
			try { try { f(); } finally { g(); } markHook(); return; } catch {}
		} }`, false},
		{"unbarred path after switch", `function f(flag) { while (true) {
			if (flag) { switch (flag) { default: break; } } markHook();
		} }`, true},
		{"non-returning cleanup", `function f(a, b) { while (true) {
			if (a) {} else { markHook(); }
			if (b) { try { work(); } finally { for (;;) {} } }
		} }`, true},
		{"switch barrier", `function f(flag, x) { while (flag) {
			try { work(); } finally { switch (x) { default: break; } } markHook();
		} }`, false},
		{"shared loop tail", "function f(flag) { while (flag) { markHook();" +
			strings.Repeat("try { work(); } finally { if (flag) clean(); }", 48) + "} }", true},
		{"shared throw tail", "function f(flag) { markHook();" +
			strings.Repeat("try { work(); } finally { if (flag) clean(); }", 48) + "throw 1; }", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			graph, locations := buildPathTestGraph(t, tc.code)
			if got := AnalyzePaths(graph).IsCyclic(locations["markHook"][0]); got != tc.cyclic {
				t.Fatalf("cyclic = %v, want %v", got, tc.cyclic)
			}
		})
	}
}

func TestNestedLoopsRejoinAfterSwitch(t *testing.T) {
	const depth = 16
	const loop = "while (true) { if (a) { switch (a) { default: break; } } "
	for _, nested := range []string{
		strings.Repeat(loop+"if (b) {", depth) + "markHook(); continue;" + strings.Repeat("} else continue; }", depth),
		strings.Repeat(loop+"if (b) break;", depth) + "markHook();" + strings.Repeat("}", depth),
	} {
		graph, sites := buildPathTestGraph(t, "function Component(a, b) { while (true) {"+nested+"}}")
		paths := AnalyzePaths(graph)
		if !paths.IsCyclic(sites["markHook"][0]) {
			t.Fatal("the innermost loop must remain cyclic")
		}
		// Both routes into the same loop share its failed exit search.
		if paths.cyclePaths.visits > 2*len(graph.Blocks) {
			t.Fatalf("%d visits to %d blocks", paths.cyclePaths.visits, len(graph.Blocks))
		}
	}
}

func TestNestedLabeledJumps(t *testing.T) {
	const labels = "abcdefghijklmnop"
	for _, jump := range []string{"break", "continue"} {
		var code strings.Builder
		code.WriteString("function Component(x, y, z) { while (true) {")
		for i := range len(labels) {
			code.WriteString(labels[i:i+1] + ": while (x) { ")
		}
		code.WriteString("markHook();")
		for i := len(labels) - 1; i >= 0; i-- {
			code.WriteString("if (y) " + jump + "; ")
			if i > 0 {
				code.WriteString("if (z) " + jump + " " + labels[i-1:i] + "; ")
			}
			code.WriteString("}")
		}
		code.WriteString("}}")
		graph, sites := buildPathTestGraph(t, code.String())
		paths := AnalyzePaths(graph)
		if !paths.IsCyclic(sites["markHook"][0]) {
			t.Fatalf("missed loop with labeled %s", jump)
		}
		if paths.cyclePaths.visits > 2*len(graph.Blocks) {
			t.Fatalf("%s caused %d visits to %d blocks", jump, paths.cyclePaths.visits, len(graph.Blocks))
		}
	}
}

func TestReenterCycleAfterSwitch(t *testing.T) {
	graph, sites := buildPathTestGraph(t, `function f(flag) {
		while (true) { switch (flag) { default: break; } markA(); if (flag) markB(); }
	}`)
	analysis := AnalyzePaths(graph)
	analysis.IsCyclic(sites["markA"][0])
	if !analysis.IsCyclic(sites["markB"][0]) {
		t.Fatal("a query from inside the loop must walk the unbarred prefix")
	}
}

func TestSwitchRejoiningInsideFinally(t *testing.T) {
	for _, tc := range []struct {
		jump, after string
		cyclic      bool
	}{
		{"return null;", "", false},
		{"break;", "if (c) return 1; return 2;", false},
		{"break;", "throw err;", true},
	} {
		graph, sites := buildPathTestGraph(t, `function f(flag, a, b, c) {
			while (flag) {
				try { work(); } finally {
					if (a) { switch (a) { default: break; } }
					if (b) { `+tc.jump+` }
				}
				markHook();
			}
			`+tc.after+`
		}`)
		if got := AnalyzePaths(graph).IsCyclic(sites["markHook"][0]); got != tc.cyclic {
			t.Errorf("%q followed by %q: cyclic = %v, want %v", tc.jump, tc.after, got, tc.cyclic)
		}
	}
}

func TestFinallySwitchBypass(t *testing.T) {
	for _, tail := range []string{"", "if (d) throw 1;"} {
		graph, sites := buildPathTestGraph(t, `function f(flag, a, b, c, d) {
			while (flag) {
				try { work(); } finally {
					if (c) {
						if (a) { switch (a) { default: break; } }
						if (a) {} else {}
						if (b) return null;
					}
					`+tail+`
				}
				markHook();
			}
		}`)
		if !AnalyzePaths(graph).IsCyclic(sites["markHook"][0]) {
			t.Errorf("lost the path around the switch before %q", tail)
		}
	}
}

func TestReenteredLoopAfterSwitch(t *testing.T) {
	for _, code := range []string{
		`function f(a, b, c) {
			outer: while (true) {
				switch (a) { default: break; }
				while (b) { markA(); if (c) continue outer; switch (a) { default: break; } markB(); }
			}
		}`,
		`function f(a, c, d) {
			while (true) {
				switch (a) { default: break; }
				while (true) { if (c) break; markA(); if (d) break; switch (a) { default: break; } markB(); }
			}
		}`,
	} {
		graph, sites := buildPathTestGraph(t, code)
		analysis := AnalyzePaths(graph)
		if !analysis.IsCyclic(sites["markA"][0]) || analysis.IsCyclic(sites["markB"][0]) {
			t.Errorf("cycle discovery crossed the second switch in %s", code)
		}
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
		{name: "yield inside cleanup", code: `function* f() { try { work(); } finally { yield 0; } return; }`, want: false},
		{name: "two cleanup exits", code: `function f(a) { try { for (; true; work()) { break; } } finally { if (a) return 1; return 2; } }`, want: false},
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
	cp := newCyclePaths(graph, blocks, nil)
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
	// cache a permanent result because a subsequent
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

func TestSwitchReentryExcludesTheInnerHeader(t *testing.T) {
	t.Parallel()
	// The switch enters 2 through a barrier. The cycle 2 -> 3 -> 2
	// must exclude its own header until a query enters through 3.
	blocks := make([]*Block[int], 5)
	for i := range blocks {
		blocks[i] = &Block[int]{Reachable: true, index: int32(i)}
	}
	blocks[0].Successors = []*Block[int]{blocks[1]}
	blocks[1].Successors = []*Block[int]{blocks[2]}
	blocks[1].cycleBarrier = []bool{true}
	blocks[2].Successors = []*Block[int]{blocks[3], blocks[4]}
	blocks[3].Successors = []*Block[int]{blocks[4], blocks[2]}
	blocks[4].Successors = []*Block[int]{blocks[1]}

	analysis := AnalyzePaths(&Graph[int]{Blocks: blocks})
	if analysis.IsCyclic(blocks[2]) {
		t.Fatal("entering through the inner header must exclude it")
	}
	if !analysis.IsCyclic(blocks[3]) || !analysis.IsCyclic(blocks[2]) {
		t.Fatal("entering from inside must mark the inner header")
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
				// A query may mark a different block that is read much later.
				for j := range n {
					marked := want.blocks[j].flags&pathCyclic != 0
					if got.cyclePaths.marked(j) != marked {
						t.Fatalf("graph %d schedule %d after %d, block %d cyclic = %v, want %v", graphIdx, schedule, idx, j, !marked, marked)
					}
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

func TestDeadEndDiamondsAcrossLoop(t *testing.T) {
	t.Parallel()
	branches := strings.Repeat("if (x.flag) a(); else b(); ", 20)
	for _, body := range []string{
		branches + "while (x.more) work();",
		"while (x.more) {" + branches + "}",
		"while (x.more) {" + branches + "while (x.inner) work(); }",
		"while (x.more) {switch (x) { case 0: break; case 1:" + branches + "}}",
		"while (x.more) {" + strings.Repeat("switch (x) { case 0: break; case 1: a(); }", 16) + "}",
		strings.Repeat("while(x){ if(x){ switch(x){default: a();} } ", 16) + "b();" + strings.Repeat("}", 16),
	} {
		graph, marks := buildPathTestGraph(t, "function f(x){markHook(); "+body+" throw Error();}")
		analysis := AnalyzePaths(graph)
		if analysis.IsCyclic(marks["markHook"][0]) {
			t.Fatal("the hook before the loop cannot be cyclic")
		}
		if visits := analysis.cyclePaths.visits; visits > len(graph.Blocks) {
			t.Fatalf("expanded %d blocks for %d distinct blocks", visits, len(graph.Blocks))
		}
	}
}

func TestDeadEndNestedLoopReentry(t *testing.T) {
	t.Parallel()
	const depth = 18
	for _, tc := range []struct {
		before, after string
		cyclic        bool
	}{
		{"", "", true},
		{"", "switch(x){default: work();}", true},
		{"", "while(x){switch(x){default: work();}}", true},
		{"switch(x){default: work();}", "", false},
		{"switch(x){default: work();}", "switch(x){default: work();}", true},
		{"switch(x){case 0: break; case 1: work();}", "", true},
	} {
		code := "function f(x){" + strings.Repeat("do{if (x) break; "+tc.before, depth) + "markHook();" + tc.after + strings.Repeat("}while(x);", depth) + "throw Error();}"
		graph, marks := buildPathTestGraph(t, code)
		analysis := AnalyzePaths(graph)
		if got := analysis.IsCyclic(marks["markHook"][0]); got != tc.cyclic {
			t.Fatalf("switches %q / %q: cyclic=%v, want %v", tc.before, tc.after, got, tc.cyclic)
		}
		if visits := analysis.cyclePaths.visits; visits > 2*len(graph.Blocks) {
			t.Fatalf("expanded %d blocks for %d blocks across analysis and reentry", visits, len(graph.Blocks))
		}
	}
}

func TestDeadEndLoopExitSwitches(t *testing.T) {
	t.Parallel()
	const depth = 16
	for _, tail := range []string{
		strings.Repeat("switch(x){default:work();}}while(x);", depth),
		"switch(x){default:}" + strings.Repeat("while(x){}}while(x);", depth),
		"switch(x){default:}" + strings.Repeat("while(x){switch(x){default:}}}while(x);", depth),
	} {
		code := "function f(x){" + strings.Repeat("do{if (x) break;", depth) + "markHook();" + tail + "throw Error();}"
		graph, marks := buildPathTestGraph(t, code)
		analysis := AnalyzePaths(graph)
		analysis.IsCyclic(marks["markHook"][0])
		if visits := analysis.cyclePaths.visits; visits > 2*len(graph.Blocks) {
			t.Fatalf("expanded %d blocks for %d distinct blocks", visits, len(graph.Blocks))
		}
	}
}

func TestSwitchReentryMarksOnlyReachablePrefixes(t *testing.T) {
	t.Parallel()
	const arms = 16
	body := "while(x){switch(x){case 0: break;default:markHook(); if(x) continue; while(y){" + strings.Repeat("if(u) bar(); else foo();", arms) + "}}}throw Error();"
	graph, marks := buildPathTestGraph(t, "function f(x){"+body+"}")
	analysis := AnalyzePaths(graph)
	analysis.IsCyclic(marks["markHook"][0])
	// Observe all deferred effects as well as the directly queried block.
	for _, b := range graph.Blocks {
		analysis.cyclePaths.marked(b.Index())
	}
	if visits := analysis.cyclePaths.visits; visits > 2*len(graph.Blocks) {
		t.Fatalf("expanded %d blocks for %d distinct blocks", visits, len(graph.Blocks))
	}
}

func TestSwitchReentryKeepsTheReturnPathOpen(t *testing.T) {
	t.Parallel()
	branches := strings.Repeat("if(x) work();", 18)
	for _, body := range []string{
		strings.Repeat("while(y){", 16) + "markA();switch(x){default:markB();}" + strings.Repeat("if(z)break;}", 16),
		"do{if(x)break;markA();switch(x){default:markB();}}while(x);" + branches,
		"while(y){markA();switch(x){default:markB();}if(z)y();else break;" + branches + "}",
	} {
		graph, marks := buildPathTestGraph(t, "function f(x){while(x){switch(x){default:"+body+"}}throw e;}")
		analysis := AnalyzePaths(graph)
		for _, name := range []string{"markA", "markB"} {
			before := analysis.cyclePaths.visits
			if !analysis.IsCyclic(marks[name][0]) {
				t.Fatalf("%s should be cyclic", name)
			}
			if visits := analysis.cyclePaths.visits - before; visits > 2*len(graph.Blocks) {
				t.Fatalf("%s expanded %d blocks for %d distinct blocks", name, visits, len(graph.Blocks))
			}
		}
	}
}

func TestSwitchFallthroughSharesLoopSuffixes(t *testing.T) {
	t.Parallel()
	const hooks = 256
	for _, statement := range []string{
		"if(x)markHook();",
		"if(x){markHook();while(y){switch(x){default:}}}",
	} {
		body := "function f(x){while(x){switch(x){case -1:break;default:" + strings.Repeat(statement, hooks) + "}}throw e;}"
		graph, marks := buildPathTestGraph(t, body)
		if len(marks["markHook"]) != hooks {
			t.Fatalf("got %d hook blocks, want %d", len(marks["markHook"]), hooks)
		}
		analysis := AnalyzePaths(graph)
		for i, block := range marks["markHook"] {
			// The first query excludes its own header and marks the suffix.
			if got := analysis.IsCyclic(block); got != (i > 0) {
				t.Fatalf("hook %d cyclic = %v, want %v", i, got, i > 0)
			}
		}
		if visits := analysis.cyclePaths.visits; visits > 3*len(graph.Blocks) {
			t.Fatalf("expanded %d blocks for %d distinct blocks", visits, len(graph.Blocks))
		}
	}
}

func TestNestedContinuesShareCompletedHeaders(t *testing.T) {
	t.Parallel()
	const depth = 22
	code := "function C(a,b,c,z){" + strings.Repeat("while(a){if(b)continue;", depth) +
		"switch(z){default:markHook();}" + strings.Repeat("if(c)continue;}", depth) + "throw e;}"
	g, marks := buildPathTestGraph(t, code)
	paths := AnalyzePaths(g)
	if paths.IsCyclic(marks["markHook"][0]) {
		t.Fatal("the switch barrier should exclude the Hook")
	}
	if visits := paths.cyclePaths.visits; visits > 3*len(g.Blocks) {
		t.Fatalf("expanded %d blocks for %d blocks", visits, len(g.Blocks))
	}
}

func TestCatchAndNormalExitShareLoopSuffix(t *testing.T) {
	t.Parallel()
	const depth = 18
	code := "function C(x){" + strings.Repeat("while(x){try{x();", depth) +
		"switch(x){default:markHook();}" + strings.Repeat("}catch{}}", depth) + "throw e;}"
	g, marks := buildPathTestGraph(t, code)
	paths := AnalyzePaths(g)
	if paths.IsCyclic(marks["markHook"][0]) {
		t.Fatal("the switch barrier should exclude the Hook")
	}
	if visits := paths.cyclePaths.visits; visits > 3*len(g.Blocks) {
		t.Fatalf("expanded %d blocks for %d blocks", visits, len(g.Blocks))
	}
}

func TestReenterAtSoleClippedHeader(t *testing.T) {
	t.Parallel()
	const depth = 18
	code := "function C(x){while(x){" + strings.Repeat("while(x){switch(x){case 1:break;default:", depth) +
		"markHook();" + strings.Repeat("}}if(y)continue;", depth) + "}throw e;}"
	g, marks := buildPathTestGraph(t, code)
	paths := AnalyzePaths(g)
	if paths.IsCyclic(marks["markHook"][0]) {
		t.Fatal("re-entering the sole header cannot undo its switch barrier")
	}
	if visits := paths.cyclePaths.visits; visits > 2*len(g.Blocks) {
		t.Fatalf("expanded %d blocks for %d blocks", visits, len(g.Blocks))
	}
}

func TestSiblingLoopsReleaseClosedHeaders(t *testing.T) {
	t.Parallel()
	headers := activeHeaders{first: 1, last: 1}
	headers.addHeader(2)
	// Each sibling closes while both outer loops are still active.
	for depth := 3; depth <= 130; depth++ {
		headers.merge(activeHeaders{first: depth, last: depth})
		headers.popHeader()
		if headers.last != 2 || headers.size() != 2 {
			t.Fatalf("closing depth %d left headers %+v", depth, headers)
		}
	}
}

func TestJoinsShareActiveHeaderLists(t *testing.T) {
	t.Parallel()
	const depth = 128
	var outer, inner, back, alternating, jumps strings.Builder
	for i := range depth {
		fmt.Fprintf(&outer, "a%d:while(x){", i)
		fmt.Fprintf(&inner, "b%d:while(x){", i)
		fmt.Fprintf(&back, "if(y)continue b%d;", i)
		fmt.Fprintf(&alternating, "}if(z)continue a%d;", i)
		fmt.Fprintf(&jumps, "if(y)continue a%d;", i)
	}
	// The first example closes an inner header and adds an outer
	// dependency at each join. Others accumulate labels before closing.
	bodies := []string{
		inner.String() + back.String() + alternating.String(),
		strings.Repeat("while(x){if(y)continue;", depth) + jumps.String() + strings.Repeat("}", depth),
	}
	for _, prefix := range []string{"while(x){}", "if(y){}", "for(;;y){break;}"} {
		var body strings.Builder
		for i := range depth {
			fmt.Fprintf(&body, "%sif(x)continue a%d;", prefix, i)
		}
		bodies = append(bodies, body.String())
	}
	for _, body := range bodies {
		code := "function C(x){markHook();" + outer.String() + body + strings.Repeat("}", depth) + "return x;}"
		g, marks := buildPathTestGraph(t, code)
		paths := AnalyzePaths(g)
		if paths.IsCyclic(marks["markHook"][0]) {
			t.Fatal("the Hook before the loops cannot be cyclic")
		}
		// Count distinct links independently of the visit count.
		retained := make(map[*headerLink]bool)
		for _, memo := range paths.cyclePaths.dead {
			if memo.cached != nil {
				for h := memo.cached.nested; h != nil && !retained[h]; h = h.outer {
					retained[h] = true
				}
			}
		}
		if len(retained) > len(g.Blocks) {
			t.Fatalf("%d loop labels retained %d distinct header slots", depth, len(retained))
		}
	}
}

func TestReenterClippedSwitchArms(t *testing.T) {
	t.Parallel()
	const depth = 18
	for _, body := range []string{
		strings.Repeat("while(y){switch(x){default:markB();}}", 128),
		strings.Repeat("while(x){", depth) + "markA();switch(x){case 0:break;default:markB();}" + strings.Repeat("if(y)break;}", depth),
		strings.Repeat("while(x){", depth) + "markA();switch(x){default:if(y)markB();}" + strings.Repeat("if(y)break;}", depth) + "while(y){switch(x){default:markB();}}",
	} {
		g, marks := buildPathTestGraph(t, "function C(x,y){while(x){"+body+"}throw e;}")
		paths := AnalyzePaths(g)
		for _, b := range marks["markA"] {
			if !paths.IsCyclic(b) {
				t.Fatal("the switch test must remain cyclic")
			}
		}
		if len(marks["markB"]) == 0 {
			t.Fatal("missing switch arm")
		}
		for _, b := range marks["markB"] {
			if paths.IsCyclic(b) {
				t.Fatal("the entry barrier must clip the arm")
			}
		}
		if visits := paths.cyclePaths.visits; visits > 4*len(g.Blocks) {
			t.Fatalf("expanded %d blocks for %d distinct blocks", visits, len(g.Blocks))
		}
	}
}

func TestSwitchReentryCanReleaseAnInnerArm(t *testing.T) {
	t.Parallel()
	const depth = 16
	const closeLoop = "}if(y)break;}"
	for _, middle := range []string{
		"markA();" + closeLoop + "markB();",
		"markA();switch(z){default:markB();}" + closeLoop,
		"markA();switch(z){case 0:break;default:markB();}" + closeLoop,
	} {
		code := "function C(x,y){" + strings.Repeat("while(y){switch(x){default:", depth) + middle + strings.Repeat(closeLoop, depth-1) + "throw e;}"
		g, marks := buildPathTestGraph(t, code)
		paths := AnalyzePaths(g)
		paths.IsCyclic(marks["markA"][0])
		if !paths.IsCyclic(marks["markB"][0]) {
			t.Fatalf("the earlier entry should expose markB in %s", middle)
		}
		if visits := paths.cyclePaths.visits; visits > 5*len(g.Blocks) {
			t.Fatalf("%s expanded %d blocks for %d distinct blocks", middle, visits, len(g.Blocks))
		}
	}
}

func TestReenterSwitchLoopHeaders(t *testing.T) {
	t.Parallel()
	const loops = 64
	for _, tc := range []struct {
		body   string
		nested bool
	}{
		{strings.Repeat("while(markHook()){switch(x){default:work();}}", loops), false},
		{strings.Repeat("while(markHook()){switch(x){default:", loops) + "work();" + strings.Repeat("}}", loops), true},
	} {
		g, marks := buildPathTestGraph(t, "function C(x){while(x){switch(x){default:"+tc.body+"}}throw e;}")
		if len(marks["markHook"]) != loops {
			t.Fatalf("expected %d loop headers", loops)
		}
		paths := AnalyzePaths(g)
		ref := newBaselineCycleAnalyzer(g)
		for _, b := range marks["markHook"] {
			if paths.IsCyclic(b) != ref.isCyclic(b) {
				t.Fatalf("nested=%v: mismatch at block %d", tc.nested, b.Index())
			}
		}
		// The first entry covers all following siblings. Nested headers
		// can require another walk, but never a walk per switch edge.
		limit := 4 * len(g.Blocks)
		if tc.nested {
			limit = (loops + 2) * len(g.Blocks)
		}
		if visits := paths.cyclePaths.visits; visits > limit {
			t.Fatalf("nested=%v: expanded %d blocks, limit %d", tc.nested, visits, limit)
		}
	}
}

func TestSwitchCasesSharingALoopExit(t *testing.T) {
	t.Parallel()
	const arms = 200
	for _, arm := range []string{"markHook();break;", "markHook();if(y)work();break;"} {
		var body strings.Builder
		body.WriteString("switch(x){case 0:break;")
		for i := range arms {
			fmt.Fprintf(&body, "case %d:%s", i+1, arm)
		}
		body.WriteString("}")
		for _, loop := range []string{
			body.String(),
			"while(y){" + body.String() + "}",
			body.String() + "while(y){switch(z){default:work();}}",
		} {
			graph, marks := buildPathTestGraph(t, "function f(x){while(x){"+loop+"}throw Error();}")
			if len(marks["markHook"]) != arms {
				t.Fatalf("got %d hook blocks, want %d", len(marks["markHook"]), arms)
			}
			analysis := AnalyzePaths(graph)
			for _, block := range marks["markHook"] {
				if analysis.IsCyclic(block) {
					t.Fatalf("unexpected mark on switch arm %d", block.Index())
				}
			}
			// One initial traversal, one expansion of proven cycles
			// and one walk of candidates for deferred queries.
			if visits := analysis.cyclePaths.visits; visits > 3*len(graph.Blocks) {
				t.Fatalf("expanded %d blocks for %d distinct blocks", visits, len(graph.Blocks))
			}
			if loop == body.String() && len(analysis.cyclePaths.queries) != 0 {
				t.Fatal("a single loop with a shared exit needs no deferred queries")
			}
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
