package referencetracker

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/binder"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule/ruleruntime"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/scopeanalysis"
)

func trackerContext(code string) rule.RuleContext {
	source := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/tracker.tsx", PathKey: "/tracker.tsx",
	}, code, core.ScriptKindTSX)
	binder.BindSourceFile(source)
	globals, refs, language := ruleruntime.ResolveLanguageDefaults(source.FileName().AsString(), rule.LanguageOptions{SourceType: "module"})
	return rule.RuleContext{
		SourceFile:      source,
		LanguageOptions: language,
		Globals: rule.NewGlobals(language, globals, map[string]utils.GlobalAccess{
			"api": utils.GlobalAccessReadonly,
		}, nil, nil),
		Refs: ruleruntime.NewRefStore(source, &core.CompilerOptions{}, nil, refs),
	}.WithFileCache(rule.NewFileCache())
}

func collectEvents(ctx rule.RuleContext, tracker *Tracker) []string {
	var events []string
	collect := func(kind string) func(*ast.Node) {
		return func(node *ast.Node) {
			events = append(events, kind+": "+utils.TrimmedNodeText(ctx.SourceFile, node))
		}
	}
	tracker.TrackGlobals(map[string]*Trace{"api": {Properties: map[string]*Trace{
		"fn":    {Read: collect("read"), Call: collect("call")},
		"Ctor":  {Construct: collect("new")},
		"value": {Read: collect("read")},
	}}})
	return events
}

func TestGlobalReferences(t *testing.T) {
	tests := []struct {
		name string
		code string
		want []string
	}{
		{"calls and constructors", `api.fn(); new api.Ctor();`, []string{"read: api.fn", "call: api.fn()", "new: new api.Ctor()"}},
		{"terminal read through aliases", `const value = api.value; const alias = value; consume(alias);`, []string{"read: api.value"}},
		{"terminal read before destructuring", `const {x} = api.value; consume(x);`, []string{"read: api.value"}},
		{"computed alias", `const {["f" + "n"]: run} = api; const invoke = run; invoke();`, []string{`read: ["f" + "n"]: run`, "call: invoke()"}},
		{"template binding key", "const {[`fn`]: run} = api; run();", []string{"read: [`fn`]: run", "call: run()"}},
		{"assignment default", `let run; ({fn: run = fallback} = api); run();`, []string{"read: fn: run = fallback", "call: run()"}},
		{"parameter default", `function f(target = api) { target.fn(); }`, []string{"read: target.fn", "call: target.fn()"}},
		{"parameter property default", `class C { constructor(private target = api) { target.fn(); this.target.fn(); } }`, []string{"read: target.fn", "call: target.fn()"}},
		{"chained parameter property defaults", `class C { constructor(public a = api, private b = a) { b.fn(); } }`, []string{"read: b.fn", "call: b.fn()"}},
		{"parameter property shadows global", `class C { constructor(private api: any) { api.fn(); } }`, nil},
		{"non-instantiated namespace assignment tracks aliases", `namespace foo {} foo = api; foo.fn();`, []string{"read: foo.fn", "call: foo.fn()"}},
		{"non-instantiated namespace cycle terminates", `namespace foo {} foo = api; foo = foo; foo.fn();`, []string{"read: foo.fn", "call: foo.fn()"}},
		{"non-instantiated namespace respects inner shadow", `namespace foo {} foo = api; function f() { const foo = { fn() {} }; foo.fn(); } foo.fn();`, []string{"read: foo.fn", "call: foo.fn()"}},
		{"block-nested non-instantiated namespace stays scoped to block", `{ namespace foo {} foo = api; foo.fn(); } foo.fn();`, []string{"read: foo.fn", "call: foo.fn()"}},
		{"inner non-instantiated namespace assignment does not leak to outer let", `let foo: any; function f() { namespace foo {} foo = api; } foo.fn();`, nil},
		{"outer value alias does not leak past inner non-instantiated namespace", `const foo = api; function f() { namespace foo {} foo.fn(); }`, nil},
		{"sibling block-nested namespaces stay isolated", `{ namespace foo {} foo = api; } { namespace foo {} foo.fn(); }`, nil},
		{"sibling block-nested instantiated namespaces stay isolated", `{ namespace foo { export const x = 1; } foo = api; } { namespace foo { export const y = 1; } foo.fn(); }`, nil},
		{"nested block-nested namespace shadows outer block namespace", `{ namespace foo {} foo = api; { namespace foo {} foo.fn(); } foo.fn(); }`, []string{"read: foo.fn", "call: foo.fn()"}},
		{"container let merged with block-nested namespace stays isolated", `let foo = api; { namespace foo {} foo.fn(); } foo.fn();`, []string{"read: foo.fn", "call: foo.fn()"}},
		{"container let with detached instantiated block-nested namespace stays isolated", `let foo = api; { namespace foo { export const x = 1; } foo.fn(); } foo.fn();`, []string{"read: foo.fn", "call: foo.fn()"}},
		{"detached instantiated block-nested namespace assignment stays inside block", `let foo: any; { namespace foo { export const x = 1; } foo = api; foo.fn(); } foo.fn();`, []string{"read: foo.fn", "call: foo.fn()"}},
		{"distinct block-nested namespaces in the same block do not collide", `{ namespace foo {} namespace bar {} foo = api; bar.fn(); foo.fn(); }`, []string{"read: foo.fn", "call: foo.fn()"}},
		{"block-nested namespace shadows outer block const", `{ const foo = api; { namespace foo {} foo.fn(); } foo.fn(); }`, []string{"read: foo.fn", "call: foo.fn()"}},
		{"block-nested instantiated namespace inside outer block let tracks inner only", `{ let foo: any; { namespace foo { export const x = 1; } foo = api; foo.fn(); } foo.fn(); }`, []string{"read: foo.fn", "call: foo.fn()"}},
		{"block-nested namespace does not shadow outer global", `{ namespace api {} api.fn(); } api.fn();`, []string{"read: api.fn", "call: api.fn()"}},
		{"namespace exported alias", `namespace ns { export const target = api; target.fn(); }`, []string{"read: target.fn", "call: target.fn()"}},
		{"exported alias merged with a type-only namespace", `export const target = api; namespace target { export type T = string; } target.fn();`, []string{"read: target.fn", "call: target.fn()"}},
		{"sibling type-only namespace leaves the outer alias visible", `const target = api; namespace N { export namespace target {} } namespace N { target.fn(); }`, []string{"read: target.fn", "call: target.fn()"}},
		{"implicit arguments belong to the enclosing function", `function f() { arguments = api; (() => arguments.fn(1))(); function nested() { arguments.fn(2); } } function g() { arguments.fn(3); }`, []string{"read: arguments.fn", "call: arguments.fn(1)"}},
		{"explicit arguments parameter has its own symbol", `function f(arguments = api) { function g() { arguments.fn(); } arguments.fn(); }`, []string{"read: arguments.fn", "call: arguments.fn()"}},
		{"enum initializers inherit arguments", `function f() { arguments = api; enum E { A = arguments.fn() } }`, []string{"read: arguments.fn", "call: arguments.fn()"}},
		{"computed method names use outer arguments", `function f() { arguments = api; const o = { [arguments.fn(1)]() { arguments.fn(2); } }; }`, []string{"read: arguments.fn", "call: arguments.fn(1)"}},
		{"shorthand destructuring assignment does not duplicate", `let fn: any; ({fn} = api); fn();`, []string{"read: fn", "call: fn()"}},
		{"converging paths retain duplicates", `const target = flag ? api : globalThis.api; target.fn();`, []string{"read: target.fn", "call: target.fn()", "read: target.fn", "call: target.fn()"}},
		{"converging aliases retain duplicates", `const a = api; const b = flag ? a : a; b.fn();`, []string{"read: b.fn", "call: b.fn()", "read: b.fn", "call: b.fn()"}},
		{"a cycle can reach a call from another entry", `let a = api, b = a; a = b; b = api; a.fn();`, []string{"read: a.fn", "call: a.fn()", "read: a.fn", "call: a.fn()"}},
		{"cycle guard follows variable identity", `let target = api; let run = target.fn; target = run; target();`, []string{"read: target.fn"}},
		{"type parameter hides the outer assignment target", `let r = api; function reset<r>(x: r) { r = api; } r.fn();`, []string{"read: r.fn", "call: r.fn()"}},
		{"inner value wins over the type parameter", `function f<r>() { let r; r = api; r.fn(); }`, []string{"read: r.fn", "call: r.fn()"}},
		{"aliases are flow insensitive", `let run = api.fn; run = other; run();`, []string{"read: api.fn", "call: run()"}},
		{"transparent receiver", `const target = api as object; target!.fn();`, []string{"read: target!.fn", "call: target!.fn()"}},
		{"optional member", `api?.fn();`, []string{"read: api?.fn", "call: api?.fn()"}},
		{"root write disables earlier reads", `api.fn(); api = other;`, nil},
		{"shadowed root", `function f(api) { api.fn(); }`, nil},
		{"write to shadowed root", `function f(api) { api = other; } api.fn();`, []string{"read: api.fn", "call: api.fn()"}},
		{"no scope for keys", `const key = "fn"; api[key]();`, nil},
		{"rest is not an alias", `const {...rest} = api; rest.fn();`, nil},
		{"array patterns are not aliases", `const [run] = api; run();`, nil},
		{"comma keeps final value", `const target = (api, other); target.fn();`, nil},
		{"JSX tag is not a property read", `const element = <api.fn />;`, nil},
		{"heritage names are member reads", `interface I extends api.fn {} class C implements globalThis.api.fn {}`,
			[]string{"read: api.fn", "read: globalThis.api.fn"}},
		{"ordinary type names are not member reads", `type T = api.fn; type U = typeof api.fn; interface I extends Other<api.fn> {}`, nil},
		{"type-only export specifier is not a read", `export type { api }; export { type api };`, nil},
		{"destructuring default before initializer preserves source order", `const { [api.value]: x = api.fn() } = api;`, []string{"read: api.value", "read: api.fn", "call: api.fn()"}},
	}
	for _, test := range tests {
		for _, withScope := range []bool{false, true} {
			name := test.name
			if withScope {
				name += "/cached_scope"
			}
			t.Run(name, func(t *testing.T) {
				ctx := trackerContext(test.code)
				if withScope {
					_ = scopeanalysis.References(ctx, nil)
				}
				if got := collectEvents(ctx, New(ctx)); !reflect.DeepEqual(got, test.want) {
					t.Fatalf("events = %q, want %q", got, test.want)
				}
			})
		}
	}
}

func TestASTScanAndCachedScopeParity(t *testing.T) {
	tests := []struct {
		name  string
		code  string
		want  []string
		names []string
	}{
		{
			name: "destructuring assignment property type annotation skipped",
			code: "declare const rows: any[];\nlet row: unknown;\n[row as { ref: WeakRef<object> }] = rows;",
			want: nil,
		},
		{
			name: "destructuring assignment property type annotation with runtime control",
			code: "declare const rows: any[];\nlet row: unknown;\n[row as { ref: WeakRef<object> }] = rows;\nnew WeakRef({});",
			want: []string{"WeakRef@91"},
		},
		{
			name: "for-of destructuring assignment property type annotation skipped",
			code: "declare const rows: any[];\nlet row: unknown;\nfor ([row as { ref: WeakRef<object> }] of rows) {}",
			want: nil,
		},
		{
			name: "for-of bare assignment assertion property type annotation skipped",
			code: "declare const rows: any[];\nlet row: unknown;\nfor (row as { ref: WeakRef<object> } of rows) {}",
			want: nil,
		},
		{
			name: "destructuring default target assertion property type annotation skipped",
			code: "declare const rows: any[];\nlet row: unknown;\n[(row as { ref: WeakRef<object> }) = fallback] = rows;",
			want: nil,
		},
		{
			name: "object destructuring assignment property type annotation skipped",
			code: "declare const obj: any;\nlet row: unknown;\n({ a: row as { ref: WeakRef<object> } } = obj);",
			want: nil,
		},
		{
			name: "function and signature annotations inside assignment pattern skipped",
			code: "declare const rows: any[];\nlet row: unknown;\n[row as (x: WeakRef<object>) => WeakRef<object>] = rows;\n[row as { (): WeakRef<object>; new (): WeakRef<object>; m(x: WeakRef<object>): WeakRef<object>; [k: string]: WeakRef<object> }] = rows;\n[row as (x: unknown) => x is WeakRef<object>] = rows;",
			want: nil,
		},
		{
			name: "angle-bracket and satisfies assertions inside assignment pattern skipped",
			code: "declare const rows: any[];\nlet row: unknown;\n[<({ ref: WeakRef<object> })>row] = rows;\n[row satisfies { ref: WeakRef<object> }] = rows;",
			want: nil,
		},
		{
			name: "computed key inside assignment pattern type still indexed",
			code: "declare const rows: any[];\nlet row: unknown;\n[row as { [WeakRef]: number }] = rows;",
			want: []string{"WeakRef@56"},
		},
		{
			name: "direct type reference inside assignment pattern preserved in both paths",
			code: "declare const rows: any[];\nlet row: unknown;\n[row as WeakRef<object>] = rows;",
			want: []string{"WeakRef@53"},
		},
		{
			name: "top-level non-destructuring assignment assertion preserved in both paths",
			code: "let row: unknown;\n(row as { ref: WeakRef<object> }) = other;",
			want: []string{"WeakRef@33"},
		},
		{
			name: "destructuring default rhs assertion preserved in both paths",
			code: "declare const rows: any[];\nlet row: unknown;\n[row = other as { ref: WeakRef<object> }] = rows;",
			want: []string{"WeakRef@68"},
		},
		{
			name:  "import type skips qualifier and retains type arguments",
			code:  `type T = import("m").WeakRef<Promise<void>>;`,
			names: []string{"WeakRef", "Promise"},
			want:  []string{"Promise@29"},
		},
		{
			name: "nested parens non-null and mixed assertions inside assignment pattern skipped",
			code: "declare const rows: any[];\nlet row: unknown;\n[((<({ a: WeakRef<object> })>(row! as { b: WeakRef<object> })) satisfies { c: WeakRef<object> })] = rows;",
			want: nil,
		},
		{
			name: "mixed prefix and postfix assertion chain preserves exact source order",
			code: "const x = <WeakRef<object>>((WeakRef as WeakRef<object>) satisfies WeakRef<object>);",
			want: []string{"WeakRef@11", "WeakRef@29", "WeakRef@40", "WeakRef@67"},
		},
		{
			name: "chained assertions inside assignment pattern stay linear and match cached scope",
			code: "declare const rows: any[];\nlet row: unknown;\n[row" + strings.Repeat(" as { ref: WeakRef<object> }", 256) + "] = rows;",
			want: nil,
		},
		{
			name: "deeply chained non-matching assertions outside assignment pattern stay linear",
			code: "const result = 0" + strings.Repeat(" as number", 2048) + ";",
			want: nil,
		},
	}

	collectReads := func(code string, names []string, withScope bool, mode string) []string {
		source := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/parity.ts", PathKey: "/parity.ts",
		}, code, core.ScriptKindTS)
		binder.BindSourceFile(source)
		globalsInit, refs, language := ruleruntime.ResolveLanguageDefaults(source.FileName().AsString(), rule.LanguageOptions{SourceType: "module"})
		globals := make(map[string]utils.GlobalAccess, len(names)+1)
		globals["globalThis"] = utils.GlobalAccessReadonly
		specMap := make(map[string]*TraceSpec[string], len(names))
		for _, n := range names {
			globals[n] = utils.GlobalAccessReadonly
			specMap[n] = &TraceSpec[string]{Events: EventRead, Value: n}
		}
		ctx := rule.RuleContext{
			SourceFile:      source,
			LanguageOptions: language,
			Globals:         rule.NewGlobals(language, globalsInit, globals, nil, nil),
			Refs:            ruleruntime.NewRefStore(source, &core.CompilerOptions{}, nil, refs),
		}.WithFileCache(rule.NewFileCache())
		if withScope {
			_ = scopeanalysis.References(ctx, nil)
		}
		tracker := New(ctx)
		switch mode {
		case "single":
			// Exercise ensureNames single-name AST/scope scan directly.
			var got []string
			for _, n := range names {
				tracker.TrackGlobal(n, &Trace{Read: func(node *ast.Node) {
					got = append(got, fmt.Sprintf("%s@%d", n, utils.TrimNodeTextRange(ctx.SourceFile, node).Pos()))
				}})
			}
			return got
		case "filtered_set":
			var got []string
			NewSpecTracker(tracker, func(ev Event[string]) {
				got = append(got, fmt.Sprintf("%s@%d", ev.Value, utils.TrimNodeTextRange(ctx.SourceFile, ev.Node).Pos()))
			}).TrackGlobals(NewGlobalTraceSpec(specMap))
			return got
		case "all_remaining":
			// Exceed maxSelectiveNameScans so indexAllRemaining runs.
			tracker.PreloadGlobals("UnrelatedScanA")
			tracker.PreloadGlobals("UnrelatedScanB")
			var got []string
			NewSpecTracker(tracker, func(ev Event[string]) {
				got = append(got, fmt.Sprintf("%s@%d", ev.Value, utils.TrimNodeTextRange(ctx.SourceFile, ev.Node).Pos()))
			}).TrackGlobals(NewGlobalTraceSpec(specMap))
			return got
		default:
			t.Fatalf("unknown mode %q", mode)
			return nil
		}
	}

	for _, test := range tests {
		names := test.names
		if len(names) == 0 {
			names = []string{"WeakRef"}
		}
		for _, mode := range []string{"single", "filtered_set", "all_remaining"} {
			t.Run(test.name+"/"+mode, func(t *testing.T) {
				gotAST := collectReads(test.code, names, false, mode)
				gotScope := collectReads(test.code, names, true, mode)
				if !reflect.DeepEqual(gotAST, test.want) {
					t.Fatalf("AST scan = %q, want %q", gotAST, test.want)
				}
				if !reflect.DeepEqual(gotScope, test.want) {
					t.Fatalf("cached scope = %q, want %q", gotScope, test.want)
				}
			})
		}
	}
}

type countingRefs struct {
	*rule.RefStore
	lookups int
}

func (r *countingRefs) References(symbol *ast.Symbol) []*ast.Node {
	r.lookups++
	return r.RefStore.References(symbol)
}

func TestConvergingAliasesWithoutEvents(t *testing.T) {
	ctx := trackerContext(`const a = api; const b = flag ? a : a; const c = flag ? b : b; const d = flag ? c : c; d.other();`)
	refs := &countingRefs{RefStore: ctx.Refs}
	ctx.Refs = rule.WrapRefStore(refs)
	tracker := New(ctx)
	if got := collectEvents(ctx, tracker); len(got) != 0 {
		t.Fatalf("unexpected events: %q", got)
	}
	if refs.lookups > 4 {
		t.Errorf("looked up four aliases %d times", refs.lookups)
	}
	// The same binding can lead to a match with a different trace.
	calls := 0
	tracker.TrackGlobal("api", &Trace{Properties: map[string]*Trace{
		"other": {Call: func(*ast.Node) { calls++ }},
	}})
	if calls != 8 {
		t.Errorf("calls = %d, want 8", calls)
	}
}

func TestConvergingAliasesWithWritesAndIgnoredCalls(t *testing.T) {
	ctx := trackerContext(`const a = api, b = flag ? a : a, c = flag ? b : b;
		c.fn = other; c.fn?.();`)
	refs := &countingRefs{RefStore: ctx.Refs}
	ctx.Refs = rule.WrapRefStore(refs)
	written := false
	NewForReports(ctx).TrackGlobal("api", &Trace{
		Write: func() { t.Error("unexpected write to api") },
		Properties: map[string]*Trace{"fn": {
			Write:      func() { written = true },
			IgnoreCall: func(call *ast.Node) bool { return call.AsCallExpression().QuestionDotToken != nil },
			Call:       func(*ast.Node) { t.Error("optional call was not ignored") },
		}},
	})
	if !written || refs.lookups != 3 {
		t.Fatalf("written = %v, lookups = %d, want true and 3", written, refs.lookups)
	}
}

func TestGlobalReceiverIdentity(t *testing.T) {
	// Each unknown key can refer to the global object by several names.
	// Follow that receiver once per step, even through a cyclic alias.
	ctx := trackerContext("let g = globalThis; g = g.globalThis; g" + strings.Repeat("[key]", 5) + ".api = replacement;")
	writes := 0
	New(ctx).TrackGlobalWrites(&Trace{
		Write: func() { t.Error("unexpected write to the entire global object") },
		Properties: map[string]*Trace{
			"api": {Write: func() { writes++ }},
		},
	})
	if writes != 1 {
		t.Fatalf("got %d writes to api, want one", writes)
	}
}

func TestPrototypeThroughCyclicContainer(t *testing.T) {
	// Repeated computed accesses can reach the same prototype through
	// many paths. Only the final write and invocation matter.
	ctx := trackerContext("let box = [{}]; box = [box]; box" + strings.Repeat("[key]", 32) +
		".constructor.prototype.install = fn; globalThis.install();")
	writes := 0
	New(ctx).TrackGlobalWrites(&Trace{
		Write:      func() { writes++ },
		Properties: map[string]*Trace{"api": {}},
	})
	if writes != 1 {
		t.Fatalf("got %d writes through the inherited method, want one", writes)
	}
}

func TestRepeatedParameterKey(t *testing.T) {
	ctx := trackerContext("function show(this: void, rows: any[], i: number) {" +
		strings.Repeat("log(rows[i]);", 32) + "} show([1], 0);")
	refs := &countingRefs{RefStore: ctx.Refs}
	ctx.Refs = rule.WrapRefStore(refs)
	New(ctx).TrackGlobalWrites(&Trace{
		Write:      func() { t.Error("unexpected write through numeric key") },
		Properties: map[string]*Trace{"api": {}},
	})
	if refs.lookups > 4 {
		t.Fatalf("repeated key caused %d reference lookups", refs.lookups)
	}
}

func TestRepeatedMutatorBinding(t *testing.T) {
	var code strings.Builder
	code.WriteString("const g = globalThis; let patch = Object.assign.bind(null, g);")
	for i := range 6 {
		fmt.Fprintf(&code, "if (flags[%d]) patch = patch.bind(null, {opt%d: true});", i, i)
	}
	code.WriteString("patch({active: true});")
	ctx := trackerContext(code.String())
	refs := &countingRefs{RefStore: ctx.Refs}
	ctx.Refs = rule.WrapRefStore(refs)
	written := false
	New(ctx).TrackGlobalWrites(&Trace{
		Write: func() { t.Error("unexpected unknown write") },
		Properties: map[string]*Trace{
			"active": {Write: func() { written = true }},
			"Array":  {Write: func() { t.Error("unexpected write to Array") }},
		},
	})
	if !written || refs.lookups > 4 {
		t.Errorf("active written = %v, reference lookups for g and patch = %d", written, refs.lookups)
	}

	// The variable can also hold the original, unbound method. Binding it
	// back to itself must not create a new traversal per argument prefix.
	for _, captured := range []bool{true, false} {
		code.Reset()
		// Use the global as a source so only a captured target can be written.
		code.WriteString("let f = Object.assign; Object.assign({}, globalThis);")
		if captured {
			code.WriteString("f = f.bind(null, globalThis);")
		}
		for i := range 6 {
			fmt.Fprintf(&code, "f = f.bind(null, a%d);", i)
		}
		code.WriteString("f({Array: fn});")
		ctx := trackerContext(code.String())
		refs := &countingRefs{RefStore: ctx.Refs}
		ctx.Refs = rule.WrapRefStore(refs)
		written := false
		write := func() { written = true }
		New(ctx).TrackGlobalWrites(&Trace{
			Write: write, Properties: map[string]*Trace{"Array": {Write: write}},
		})
		if written != captured || refs.lookups > 2 {
			t.Errorf("captured = %v, Array written = %v, lookups = %d, want at most two states for f", captured, written, refs.lookups)
		}
	}
}

func TestGlobalCallCountsBoundRepeatedReports(t *testing.T) {
	var code strings.Builder
	code.WriteString("const a0 = api;")
	var ordered string
	for i := 1; i <= 64; i++ {
		fmt.Fprintf(&code, "const a%d = flag ? a%d : a%d;", i, i-1, i-1)
		if i == 7 {
			ordered = code.String() + "a7(); new a7(); a0();"
		}
	}
	code.WriteString("a64(); new (flag ? a64 : a64)(); a0();")
	ctx := trackerContext(code.String())
	got := make(map[string]int)
	for node, count := range GlobalCallCounts(ctx, "api") {
		got[utils.TrimmedNodeText(ctx.SourceFile, node)] = count
	}
	want := map[string]int{"a64()": 64, "new (flag ? a64 : a64)()": 64, "a0()": 1}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("calls = %v, want %v", got, want)
	}

	// Seven layers exceed the report limit without requiring the ordered
	// walker to enumerate 2^64 paths if the limit regresses.
	ctx = trackerContext(ordered)
	got = make(map[string]int)
	want = map[string]int{"a7()": 64, "new a7()": 64, "a0()": 1}
	record := func(node *ast.Node) { got[utils.TrimmedNodeText(ctx.SourceFile, node)]++ }
	NewForReports(ctx).TrackGlobal("api", &Trace{Call: record, Construct: record})
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ordered calls = %v, want %v", got, want)
	}
}

func TestConsecutiveAliasCycles(t *testing.T) {
	var code strings.Builder
	code.WriteString("let a0 = api, b0 = fallback;")
	for i := 1; i <= 10; i++ {
		fmt.Fprintf(&code, "let a%[1]d = a%[2]d, b%[1]d = b%[2]d; if (flag) a%[1]d = b%[1]d; else b%[1]d = a%[1]d;", i, i-1)
	}
	for _, suffix := range []string{"", "a3(); b3(); a10();"} {
		ctx := trackerContext(code.String() + suffix)
		refs := &countingRefs{RefStore: ctx.Refs}
		ctx.Refs = rule.WrapRefStore(refs)
		got := make(map[string]int)
		for call, count := range GlobalCallCounts(ctx, "api") {
			got[utils.TrimmedNodeText(ctx.SourceFile, call)] = count
		}
		want := map[string]int{}
		if suffix != "" {
			want = map[string]int{"a3()": 4, "b3()": 4, "a10()": 64}
		}
		if !reflect.DeepEqual(got, want) || refs.lookups > 21 {
			t.Errorf("calls = %v, want %v, lookups = %d for 21 reachable bindings", got, want, refs.lookups)
		}
	}

	// Caching the reference list alone can hide repeated visits to a
	// suffix that cannot produce any events.
	visits := 0
	NewForReports(trackerContext(code.String()+"a10();")).TrackGlobal("api", &Trace{
		Call: func(*ast.Node) { t.Fatal("reported an ignored call") },
		IgnoreCall: func(*ast.Node) bool {
			visits++
			return true
		},
	})
	if visits != 1 {
		t.Errorf("visited the ignored call %d times, want once", visits)
	}
}

func TestGlobalCallCounts(t *testing.T) {
	const crossed = `const a = api, b = api;
		const c = flag ? a : b, d = flag ? a : b;
		const e = flag ? c : d, f = flag ? c : d;
		let x = flag ? e : f; const y = x; x = y;`
	const nested = `let g = api; const a = g, b = g;
		const c = flag ? a : b, d = flag ? a : b;
		let x = flag ? c : d; const y = x;`
	for _, test := range []struct {
		name    string
		code    string
		want    map[string]int
		lookups int
	}{
		{"shared suffix", `const a = api; const b = flag ? a : a; const c = flag ? b : b; const d = flag ? c : c; d(); new d();`,
			map[string]int{"d()": 8, "new d()": 8}, 4},
		{"diamond", `const a = api; const b = a, c = a; const d = flag ? b : c; a(); b(); new d();`,
			map[string]int{"a()": 1, "b()": 1, "new d()": 2}, 4},
		{"cycle without calls", `let a = api; const b = flag ? a : a; const c = flag ? b : b; const d = flag ? c : c; a = d;`,
			map[string]int{}, 4},
		{"diamond with a back edge", `let a = api; const b = a, c = a; const d = flag ? b : c; a = d; d();`,
			map[string]int{"d()": 2}, 4},
		{"shared suffix with a local cycle", `const a = api; const b = flag ? a : a; let c = flag ? b : b; const d = c; c = d; d();`,
			map[string]int{"d()": 4}, 4},
		// The two incoming edges can each visit the local cycle. The six
		// bindings above it should each need a single reference lookup.
		{"crossed branches ending in a cycle", crossed, map[string]int{}, 10},
		{"crossed branches reaching a call in a cycle", crossed + " y();", map[string]int{"y()": 8}, 10},
		{"inner then outer back edge", nested + " x = y; g = y; y();", map[string]int{"y()": 4}, 9},
		{"outer then inner back edge", nested + " g = y; x = y;", map[string]int{}, 9},
		{"overlapping cycles with two entries", `let a = api, b = a, c = b; b = c; a = c; c = api; a(); b(); c();`,
			map[string]int{"a()": 2, "b()": 3, "c()": 2}, 7},
		{"middle back edge visited last", `let a = api, b = a, c = b, d = c; a = d; c = d; b = d; d = api; a(); b(); c(); d();`,
			map[string]int{"a()": 2, "b()": 3, "c()": 4, "d()": 2}, 8},
		{"two cycle entries", `let a = api, b = a; a = b; b = api; a(); new b();`,
			map[string]int{"a()": 2, "new b()": 2}, 4},
		{"cycle through a global property", `let a = api, b = a; b = globalThis; a = b.api; new b();`,
			map[string]int{"new b()": 1}, 4},
		{"overlapping receiver and direct cycles", `let a, b, c; b = globalThis; c = globalThis; a = c; a = b;
			c = a.api; b = a.api; c = api; c = b; a(); b(); c();`,
			map[string]int{"a()": 1, "b()": 1, "c()": 2}, 6},
		{"type parameter", `let r = api; function reset<r>(x: r) { r = api; } new r("x");`,
			map[string]int{`new r("x")`: 1}, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := trackerContext(test.code)
			refs := &countingRefs{RefStore: ctx.Refs}
			ctx.Refs = rule.WrapRefStore(refs)
			got := make(map[string]int)
			for node, count := range GlobalCallCounts(ctx, "api") {
				got[utils.TrimmedNodeText(ctx.SourceFile, node)] = count
			}
			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("calls = %v, want %v", got, test.want)
			}
			GlobalCallCounts(ctx, "api")
			if refs.lookups > test.lookups {
				t.Errorf("got %d lookups, want at most %d", refs.lookups, test.lookups)
			}
		})
	}
}

func TestSharedIndexKeepsRuleAndFileStateSeparate(t *testing.T) {
	ctx := trackerContext(`const target = api; target.fn();`)
	first, second := New(ctx), New(ctx)
	if first.names != second.names {
		t.Fatal("trackers for the same file did not share the name index")
	}
	if first.names == New(trackerContext(`api.fn();`)).names {
		t.Fatal("different files shared a name index")
	}
	want := []string{"read: target.fn", "call: target.fn()"}
	for _, tracker := range []*Tracker{first, second, first} {
		if got := collectEvents(ctx, tracker); !reflect.DeepEqual(got, want) {
			t.Fatalf("events = %q, want %q; traversal state leaked", got, want)
		}
	}
	direct := trackerContext("api();")
	if len(GlobalCallCounts(direct, "api")) != 1 {
		t.Fatal("missing direct api call")
	}
	ctx.Globals = rule.NewGlobals(ctx.LanguageOptions, rule.GlobalsInit{}, map[string]utils.GlobalAccess{
		"api": utils.GlobalAccessOff,
	}, nil, nil)
	if got := collectEvents(ctx, New(ctx)); len(got) != 0 {
		t.Fatalf("shared index retained another rule's globals: %q", got)
	}
	direct.Globals = ctx.Globals
	if len(GlobalCallCounts(direct, "api")) != 0 {
		t.Fatal("call counts retained another rule's globals")
	}
}

func TestGlobalAssignmentAliases(t *testing.T) {
	ctx := trackerContext(`({api} = globalThis); api.fn();`)
	tracker := New(ctx)
	want := []string{"read: api.fn", "call: api.fn()"}
	if got := collectEvents(ctx, tracker); !reflect.DeepEqual(got, want) {
		t.Fatalf("events = %q, want %q", got, want)
	}
}

func TestContextWithoutReferences(t *testing.T) {
	ctx := trackerContext(`api.fn(); function f(api) { api.fn(); }`)
	ctx.Refs = nil
	want := []string{"read: api.fn", "call: api.fn()"}
	if got := collectEvents(ctx, New(ctx)); !reflect.DeepEqual(got, want) {
		t.Fatalf("events = %q, want %q", got, want)
	}
}

func TestSourceMayUseGlobal(t *testing.T) {
	for _, test := range []struct {
		name string
		code string
		want bool
	}{
		{"absent root", `const x = other();`, false},
		{"direct root", `api.fn();`, true},
		{"escaped root", `\u0061pi.fn();`, true},
		{"global object root", `globalThis["api"].fn();`, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := SourceMayUseGlobal(trackerContext(test.code), "api"); got != test.want {
				t.Fatalf("SourceMayUseGlobal() = %v, want %v", got, test.want)
			}
		})
	}

	t.Run("does not wake lazy inline globals when candidate is absent", func(t *testing.T) {
		ctx := trackerContext(`const value = helper(1, 2, 3);`)
		loads := 0
		ctx.Globals = rule.NewLazyGlobals(ctx.LanguageOptions, rule.GlobalsInit{}, nil, testInlineGlobalsLoader(func() (map[string]rule.GlobalAccess, []rule.InlineGlobal) {
			loads++
			return nil, nil
		}))
		if SourceMayUseGlobal(ctx, "RegExp") {
			t.Fatal("expected false when neither RegExp nor global objects appear")
		}
		if loads != 0 {
			t.Fatalf("inline globals loader invoked %d times, want 0", loads)
		}
		if SourceMayUseGlobal(ctx, "") {
			t.Fatal("expected false for empty global name when no global objects appear")
		}
		if loads != 0 {
			t.Fatalf("empty name woke inline globals loader %d times, want 0", loads)
		}
	})

	t.Run("wakes lazy inline globals when candidate or escape appears", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			code   string
			inline map[string]rule.GlobalAccess
			want   bool
		}{
			{"enabled inline global", `customApi();`, map[string]rule.GlobalAccess{"customApi": utils.GlobalAccessReadonly}, true},
			{"disabled inline global", `RegExp();`, map[string]rule.GlobalAccess{"RegExp": utils.GlobalAccessOff}, false},
			{"unicode escaped candidate", `\u0052egExp();`, nil, true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				ctx := trackerContext(tc.code)
				loads := 0
				ctx.Globals = rule.NewLazyGlobals(ctx.LanguageOptions, rule.GlobalsInit{}, nil, testInlineGlobalsLoader(func() (map[string]rule.GlobalAccess, []rule.InlineGlobal) {
					loads++
					return tc.inline, nil
				}))
				target := "RegExp"
				if tc.inline["customApi"] != 0 {
					target = "customApi"
				}
				if got := SourceMayUseGlobal(ctx, target); got != tc.want {
					t.Fatalf("SourceMayUseGlobal(%q) = %v, want %v", target, got, tc.want)
				}
				if loads != 1 {
					t.Fatalf("inline globals loader invoked %d times, want 1", loads)
				}
			})
		}
	})
}

type testInlineGlobalsLoader func() (map[string]rule.GlobalAccess, []rule.InlineGlobal)

func (f testInlineGlobalsLoader) LoadInlineGlobals() (map[string]rule.GlobalAccess, []rule.InlineGlobal) {
	return f()
}

func TestPreloadGlobalsSinglePassAndPreservesLazyGlobals(t *testing.T) {
	const largeBatchSize = 32
	largeBatch := make([]string, 0, largeBatchSize)
	for i := range largeBatchSize - 2 {
		largeBatch = append(largeBatch, fmt.Sprintf("Builtin%d", i))
	}
	largeBatch = append(largeBatch, "Array", "globalThis")
	largeSet := NewNameSet(largeBatch...)

	t.Run("large batch with zero present builtins indexes only target names without unrelated locals or lazy globals", func(t *testing.T) {
		ctx := trackerContext(`const big = "` + strings.Repeat("x", 1<<16) + `"; const y = helper(big);`)
		loads := 0
		ctx.Globals = rule.NewLazyGlobals(ctx.LanguageOptions, rule.GlobalsInit{}, nil, testInlineGlobalsLoader(func() (map[string]rule.GlobalAccess, []rule.InlineGlobal) {
			loads++
			return nil, nil
		}))
		tracker := New(ctx)
		tracker.PreloadGlobals(largeBatch...)
		if tracker.names.allIndexed || tracker.names.scans != 1 {
			t.Fatalf("allIndexed = %v, scans = %d; want false, 1 (single filtered AST pass)", tracker.names.allIndexed, tracker.names.scans)
		}
		for _, unrelated := range []string{"big", "y", "helper"} {
			if _, leaked := tracker.names.refsByName[unrelated]; leaked {
				t.Fatalf("filtered preload indexed unrelated local identifier %q", unrelated)
			}
		}
		for _, name := range largeBatch {
			if tracker.HasGlobalReferenceCandidates(name) {
				t.Fatalf("unexpected candidate for %q", name)
			}
		}
		if loads != 0 {
			t.Fatalf("inline globals loader invoked %d times, want 0", loads)
		}
	})

	t.Run("PreloadGlobalSet avoids map allocation on empty matches and skips unrelated locals", func(t *testing.T) {
		ctx := trackerContext(`const alpha = 1; const beta = helper(alpha);`)
		tracker := New(ctx)
		tracker.PreloadGlobalSet(largeSet)
		if tracker.names.allIndexed || tracker.names.scans != 1 {
			t.Fatalf("allIndexed = %v, scans = %d; want false, 1", tracker.names.allIndexed, tracker.names.scans)
		}
		if tracker.HasAnyIndexedCandidates() {
			t.Fatal("expected zero indexed candidates when no target name appears")
		}
		if len(tracker.names.refsByName) != 0 {
			t.Fatalf("refsByName len = %d, want 0", len(tracker.names.refsByName))
		}
		// Repeated PreloadGlobalSet with the same NameSet is a no-op.
		tracker.PreloadGlobalSet(largeSet)
		if tracker.names.scans != 1 {
			t.Fatalf("repeated PreloadGlobalSet scans = %d, want 1", tracker.names.scans)
		}
		// Does not materialize scope.Manager when none was cached.
		if scopeanalysis.CachedCompleteReferences(ctx) != nil {
			t.Fatal("referencetracker must not materialize scope.Manager")
		}
	})

	t.Run("PreloadGlobalSet with cached scope.Manager indexes only target names", func(t *testing.T) {
		ctx := trackerContext(`const localVar = 1; const out = Array(localVar);`)
		_ = scopeanalysis.References(ctx, nil)
		tracker := New(ctx)
		tracker.PreloadGlobalSet(largeSet)
		if !tracker.HasAnyIndexedCandidates() {
			t.Fatal("expected indexed candidate for Array")
		}
		if !tracker.HasGlobalReferenceCandidates("Array") {
			t.Fatal("expected Array reference candidate")
		}
		if _, leaked := tracker.names.refsByName["localVar"]; leaked {
			t.Fatal("cached scope bridge indexed unrelated localVar")
		}
		if tracker.HasGlobalReferenceCandidates("Builtin0") {
			t.Fatal("unexpected candidate for absent Builtin0")
		}
	})

	t.Run("small batch caches misses in one selective AST pass without waking lazy globals", func(t *testing.T) {
		ctx := trackerContext(`const x = 1; const y = helper(x);`)
		loads := 0
		ctx.Globals = rule.NewLazyGlobals(ctx.LanguageOptions, rule.GlobalsInit{}, nil, testInlineGlobalsLoader(func() (map[string]rule.GlobalAccess, []rule.InlineGlobal) {
			loads++
			return nil, nil
		}))
		tracker := New(ctx)
		tracker.PreloadGlobals("Array", "Map", "Set")
		if tracker.names.allIndexed || tracker.names.scans != 1 {
			t.Fatalf("allIndexed = %v, scans = %d; want false, 1", tracker.names.allIndexed, tracker.names.scans)
		}
		for _, name := range []string{"Array", "Map", "Set"} {
			if tracker.HasGlobalReferenceCandidates(name) {
				t.Fatalf("unexpected candidate for %q", name)
			}
		}
		if loads != 0 {
			t.Fatalf("inline globals loader invoked %d times, want 0", loads)
		}
	})

	t.Run("single present builtin in large batch only wakes lazy globals for found name", func(t *testing.T) {
		ctx := trackerContext(`const big = "` + strings.Repeat("a", 1<<16) + `"; const arr = Array(1, 2);`)
		loads := 0
		ctx.Globals = rule.NewLazyGlobals(ctx.LanguageOptions, rule.GlobalsInit{}, nil, testInlineGlobalsLoader(func() (map[string]rule.GlobalAccess, []rule.InlineGlobal) {
			loads++
			return nil, nil
		}))
		tracker := New(ctx)
		tracker.PreloadGlobals(largeBatch...)
		if loads != 0 {
			t.Fatalf("PreloadGlobals woke inline globals loader %d times, want 0", loads)
		}
		if tracker.HasGlobalReferenceCandidates("Builtin0") {
			t.Fatal("unexpected Builtin0 reference candidate")
		}
		if loads != 0 {
			t.Fatalf("absent candidate lookup woke inline globals loader %d times, want 0", loads)
		}
		if !tracker.HasGlobalReferenceCandidates("Array") {
			t.Fatal("expected Array reference candidate")
		}
		if loads != 1 {
			t.Fatalf("present candidate lookup invoked inline globals loader %d times, want 1", loads)
		}
	})

	t.Run("unicode escaped builtin in large batch is still found", func(t *testing.T) {
		ctx := trackerContext(`\u0041\u0072\u0072\u0061\u0079(1, 2);`)
		tracker := New(ctx)
		tracker.PreloadGlobals(largeBatch...)
		if !tracker.HasGlobalReferenceCandidates("Array") {
			t.Fatal("expected escaped Array reference candidate")
		}
	})

	t.Run("first TrackGlobal indexes name in a single selective pass", func(t *testing.T) {
		ctx := trackerContext(`const a = 1; api.fn(); api.fn();`)
		tracker := New(ctx)
		var calls int
		tracker.TrackGlobal("api", &Trace{
			Properties: map[string]*Trace{
				"fn": {Call: func(*ast.Node) { calls++ }},
			},
		})
		if calls != 2 {
			t.Fatalf("calls = %d, want 2", calls)
		}
		if tracker.names.scans != 1 || tracker.names.allIndexed {
			t.Fatalf("scans = %d, allIndexed = %v; want 1, false", tracker.names.scans, tracker.names.allIndexed)
		}
		if len(tracker.names.refsByName["api"]) != 2 {
			t.Fatalf("cached api refs = %d, want 2", len(tracker.names.refsByName["api"]))
		}
	})
}

func TestGlobalThisDirectAndGlobalObject(t *testing.T) {
	ctx := trackerContext(`globalThis(); globalThis.globalThis(); globalThis.globalThis.fn();`)
	var calls []string
	record := func(label string) func(*ast.Node) {
		return func(node *ast.Node) {
			calls = append(calls, label+": "+utils.TrimmedNodeText(ctx.SourceFile, node))
		}
	}
	New(ctx).TrackGlobals(map[string]*Trace{
		"globalThis": {Call: record("globalThis")},
		"fn":         {Call: record("fn")},
	})
	want := []string{
		"globalThis: globalThis()",
		"globalThis: globalThis.globalThis()",
	}
	if !reflect.DeepEqual(calls, want) {
		t.Fatalf("calls = %q, want %q", calls, want)
	}
}

func TestSelectiveGlobalIndexAndPreload(t *testing.T) {
	t.Run("selective scan indexes only queried names and caches misses", func(t *testing.T) {
		ctx := trackerContext(`const a = 1; const b = "api"; const c = other.api; window.location;`)
		ctx.Globals = rule.NewGlobals(ctx.LanguageOptions, rule.GlobalsInit{}, map[string]utils.GlobalAccess{
			"api":    utils.GlobalAccessReadonly,
			"window": utils.GlobalAccessReadonly,
		}, nil, nil)
		tracker := New(ctx)
		tracker.PreloadGlobals("api", "window")
		if tracker.names.scans != 1 {
			t.Fatalf("PreloadGlobals scans = %d, want 1", tracker.names.scans)
		}
		if tracker.HasGlobalReferenceCandidates("api") {
			t.Fatal("string literal and property access must not yield reference candidates for api")
		}
		if tracker.names.scans != 1 {
			t.Fatalf("cached miss triggered extra scan: scans = %d", tracker.names.scans)
		}
		if !tracker.HasGlobalReferenceCandidates("window") {
			t.Fatal("window.location should have a reference candidate for window")
		}
		if tracker.HasGlobalObjectCandidate("window", map[string]bool{"api": true}) {
			t.Fatal("window.location should not count as a global-object candidate for watched property api")
		}
		if !tracker.HasGlobalObjectCandidate("window", map[string]bool{"location": true}) {
			t.Fatal("window.location should count as a global-object candidate when location is watched")
		}
	})

	t.Run("exceeding selective scan threshold falls back to one full index pass", func(t *testing.T) {
		ctx := trackerContext(`g0(); g1(); g2(); g3(); g4(); g5(); g6(); g7(); g8(); g9();`)
		globals := map[string]utils.GlobalAccess{}
		for i := range 10 {
			globals["g"+string(rune('0'+i))] = utils.GlobalAccessReadonly
		}
		ctx.Globals = rule.NewGlobals(ctx.LanguageOptions, rule.GlobalsInit{}, globals, nil, nil)
		tracker := New(ctx)
		var calls []string
		for i := range 10 {
			name := "g" + string(rune('0'+i))
			tracker.TrackGlobal(name, &Trace{
				Call: func(node *ast.Node) {
					calls = append(calls, utils.TrimmedNodeText(ctx.SourceFile, node))
				},
			})
		}
		if !tracker.names.allIndexed {
			t.Fatal("expected fallback to full index after exceeding selective scan limit")
		}
		if tracker.names.scans != maxSelectiveNameScans {
			t.Fatalf("selective scans = %d, want %d", tracker.names.scans, maxSelectiveNameScans)
		}
		want := []string{"g0()", "g1()", "g2()", "g3()", "g4()", "g5()", "g6()", "g7()", "g8()", "g9()"}
		if !reflect.DeepEqual(calls, want) {
			t.Fatalf("calls = %q, want %q", calls, want)
		}
	})

	t.Run("large batch indexes only requested names in one filtered pass", func(t *testing.T) {
		const batchCount = 24
		var code strings.Builder
		code.WriteString("const unrelatedLocal = otherFn(); ")
		globals := make(map[string]utils.GlobalAccess, batchCount)
		names := make([]string, 0, batchCount)
		for i := range batchCount {
			name := fmt.Sprintf("b%d", i)
			globals[name] = utils.GlobalAccessReadonly
			names = append(names, name)
			fmt.Fprintf(&code, "%s(); ", name)
		}
		ctx := trackerContext(code.String())
		ctx.Globals = rule.NewGlobals(ctx.LanguageOptions, rule.GlobalsInit{}, globals, nil, nil)
		tracker := New(ctx)
		tracker.PreloadGlobals(names...)
		if tracker.names.allIndexed {
			t.Fatal("expected large batch PreloadGlobals to stay filtered instead of indexing all locals")
		}
		if tracker.names.scans != 1 {
			t.Fatalf("selective scans = %d, want 1", tracker.names.scans)
		}
		for _, unrelated := range []string{"unrelatedLocal", "otherFn"} {
			if _, leaked := tracker.names.refsByName[unrelated]; leaked {
				t.Fatalf("large batch preload indexed unrelated identifier %q", unrelated)
			}
		}
		for _, name := range names {
			if !tracker.HasGlobalReferenceCandidates(name) {
				t.Fatalf("missing indexed candidate for %s", name)
			}
		}
	})

	t.Run("heritage qualified name is not ignored when parent has no Read callback", func(t *testing.T) {
		ctx := trackerContext(`interface I extends api.fn {}`)
		var reads []string
		New(ctx).TrackGlobal("api", &Trace{
			Properties: map[string]*Trace{
				"fn": {Read: func(node *ast.Node) {
					reads = append(reads, utils.TrimmedNodeText(ctx.SourceFile, node))
				}},
			},
		})
		if !reflect.DeepEqual(reads, []string{"api.fn"}) {
			t.Fatalf("reads = %q, want [api.fn]", reads)
		}
	})
}

func TestReplacementIgnoresDetachedIdentifier(t *testing.T) {
	ctx := trackerContext("target; target();")
	id := ctx.SourceFile.Statements.Nodes[0].Expression()
	id.Parent = nil
	NewForReplacement(ctx).TrackBinding(id, &Trace{Call: func(*ast.Node) {
		t.Error("a detached identifier does not declare a replacement binding")
	}})
}

func TestReplacementReferences(t *testing.T) {
	for _, test := range []struct {
		code string
		want []string
	}{
		{
			"const target = api; target.fn();",
			[]string{"read: target.fn", "call: target.fn()"},
		},
		{
			"const {api: target} = globalThis; target.fn();",
			[]string{"read: target.fn", "call: target.fn()"},
		},
		{"let target = api; target = other; target.fn();", nil},
		{"const target = flag ? api : other; target.fn();", nil},
		{"function f(target = api) { target.fn(); }", nil},
		{"const {api: target = other} = globalThis; target.fn();", nil},
		{"(sideEffect(), api).fn();", nil},
		{"(target = api).fn();", nil},
		{"const target = api; type target = string; target.fn();", []string{"read: target.fn", "call: target.fn()"}},
		{"const target = api; namespace target { export type T = 1; } target.fn();", []string{"read: target.fn", "call: target.fn()"}},
		{"let target = api; { namespace target {} target = other; } target.fn();", []string{"read: target.fn", "call: target.fn()"}},
		{"let target = api; interface target {} target = other; target.fn();", nil},
		{"if (ok) var target = api; target.fn();", nil},
		{"{ var target = api; } target.fn();", []string{"read: target.fn", "call: target.fn()"}},
		{"early(); var target = api; function early() { target.fn(1); } target.fn(2);", []string{"read: target.fn", "call: target.fn(2)"}},
		{"var target = api; function late() { target.fn(); } late();", []string{"read: target.fn", "call: target.fn()"}},
		{"function late() { target.fn(); } var target = api; late();", []string{"read: target.fn", "call: target.fn()"}},
		{"switch (x) { case 0: function read() { target.fn(); } const target = api; break; case 1: read(); }", nil},
		{"switch (x) { case 0: var target = api; function read() { target.fn(); } read(); break; default: run(read); }", nil},
		{"switch (x) { default: function read() { target.fn(); } const target = api; if (ok) run(read); }", []string{"read: target.fn", "call: target.fn()"}},
		{"switch (x) { case 0: const read = () => target.fn(); const target = api; run(read); }", []string{"read: target.fn", "call: target.fn()"}},
		{"const read = function () { target.fn(); }; const target = api; run(read);", []string{"read: target.fn", "call: target.fn()"}},
		{"const read = () => target.fn(); run(read); const target = api; run(read);", nil},
		{"typeof target; var target = api; target.fn();", []string{"read: target.fn", "call: target.fn()"}},
		{"early(); var target = api; function early() { (() => target.fn())(); }", nil},
		{"const target = api; with (obj) { target.fn(1); } target.fn(2);", []string{"read: target.fn", "call: target.fn(2)"}},
		{"with (obj) { const target = api; function f() { target.fn(); } }", nil},
		{"with (api.fn()) {}", []string{"read: api.fn", "call: api.fn()"}},
		{"const target = api; const f = () => target.fn();", []string{"read: target.fn", "call: target.fn()"}},
		{`api["fn".slice(0)]();`, nil},
		{`api["f" + "n"]();`, []string{`read: api["f" + "n"]`, `call: api["f" + "n"]()`}},
		{"if (ok) { var target = api; target.fn(1); } target.fn(2);", []string{"read: target.fn", "call: target.fn(1)"}},
		{"if (ok) { var {api: target} = globalThis; } target.fn();", nil},
	} {
		t.Run(test.code, func(t *testing.T) {
			ctx := trackerContext(test.code)
			if got := collectEvents(ctx, NewForReplacement(ctx)); !reflect.DeepEqual(got, test.want) {
				t.Fatalf("events = %q, want %q", got, test.want)
			}
		})
	}
}
