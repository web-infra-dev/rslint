package cfg

import (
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
