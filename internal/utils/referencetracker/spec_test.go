package referencetracker

import (
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/utils"
)

func collectSpecEvents(ctx rule.RuleContext, tracker *Tracker) []string {
	spec := NewGlobalTraceSpec(map[string]*TraceSpec[string]{
		"api": {
			Properties: map[string]*TraceSpec[string]{
				"fn":    {Events: EventRead | EventCall, Value: "api.fn"},
				"Ctor":  {Events: EventConstruct, Value: "api.Ctor"},
				"value": {Events: EventRead, Value: "api.value"},
			},
		},
	})
	var events []string
	NewSpecTracker(tracker, func(ev Event[string]) {
		var label string
		switch ev.Kind {
		case EventRead:
			label = "read"
		case EventCall:
			label = "call"
		case EventConstruct:
			label = "new"
		}
		events = append(events, label+": "+utils.TrimmedNodeText(ctx.SourceFile, ev.Node))
	}).TrackGlobals(spec)
	return events
}

func TestSpecTrackerMatchesTraceSemantics(t *testing.T) {
	// Representative parity suite covering calls, constructors, destructuring,
	// aliases, cycles, namespaces, arguments, heritage, writes, and replacements.
	for _, test := range []struct {
		name        string
		code        string
		replacement bool
		want        []string
	}{
		{"calls and constructors", `api.fn(); new api.Ctor();`, false, []string{"read: api.fn", "call: api.fn()", "new: new api.Ctor()"}},
		{"globalThis property", `globalThis.api.fn();`, false, []string{"read: globalThis.api.fn", "call: globalThis.api.fn()"}},
		{"computed alias", `const {["f" + "n"]: run} = api; const invoke = run; invoke();`, false, []string{`read: ["f" + "n"]: run`, "call: invoke()"}},
		{"assignment default", `let run; ({fn: run = fallback} = api); run();`, false, []string{"read: fn: run = fallback", "call: run()"}},
		{"converging paths retain duplicates", `const target = flag ? api : globalThis.api; target.fn();`, false, []string{"read: target.fn", "call: target.fn()", "read: target.fn", "call: target.fn()"}},
		{"cycle reaches call from another entry", `let a = api, b = a; a = b; b = api; a.fn();`, false, []string{"read: a.fn", "call: a.fn()", "read: a.fn", "call: a.fn()"}},
		{"root write disables earlier reads", `api.fn(); api = other;`, false, nil},
		{"shadowed root", `function f(api) { api.fn(); }`, false, nil},
		{"heritage names are member reads", `interface I extends api.fn {} class C implements globalThis.api.fn {}`, false, []string{"read: api.fn", "read: globalThis.api.fn"}},
		{"JSX tag is not a property read", `const element = <api.fn />;`, false, nil},
		{"replacement stable alias", `const target = api; target.fn();`, true, []string{"read: target.fn", "call: target.fn()"}},
		{"replacement unstable reassignment", `let target = api; target = other; target.fn();`, true, nil},
		{"replacement with scope", `const target = api; with (obj) { target.fn(1); } target.fn(2);`, true, []string{"read: target.fn", "call: target.fn(2)"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := trackerContext(test.code)
			var tracker *Tracker
			if test.replacement {
				tracker = NewForReplacement(ctx)
			} else {
				tracker = New(ctx)
			}
			got := collectSpecEvents(ctx, tracker)
			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("SpecTracker events = %q, want %q", got, test.want)
			}
			// Verify exact parity with legacy Trace API.
			var legacyTracker *Tracker
			if test.replacement {
				legacyTracker = NewForReplacement(ctx)
			} else {
				legacyTracker = New(ctx)
			}
			legacy := collectEvents(ctx, legacyTracker)
			if !reflect.DeepEqual(got, legacy) {
				t.Fatalf("SpecTracker = %q, legacy Trace = %q", got, legacy)
			}
		})
	}
}

func TestSpecTrackerPathsCyclicAndTransparentAliases(t *testing.T) {
	// Mirror node_builtins' self-referential module.Module cycle and nodeutil's
	// synthetic ESM namespace "default" alias without mutating any spec node.
	createRequire := &TraceSpec[string]{Events: EventRead | EventCall, Value: "createRequire"}
	moduleClass := &TraceSpec[string]{
		Events: EventRead,
		Value:  "Module",
		Properties: map[string]*TraceSpec[string]{
			"createRequire": createRequire,
		},
	}
	moduleClass.Properties["Module"] = moduleClass // cyclic self-alias

	modSpec := &TraceSpec[string]{
		Events: EventRead,
		Value:  "module",
		Properties: map[string]*TraceSpec[string]{
			"Module":        moduleClass,
			"createRequire": createRequire,
		},
	}
	nsDefault := &TraceSpec[string]{
		Properties:  modSpec.Properties,
		Events:      modSpec.Events &^ EventRead,
		Value:       modSpec.Value,
		Transparent: true,
	}
	nsSpec := &TraceSpec[string]{
		Properties: map[string]*TraceSpec[string]{
			"Module":        moduleClass,
			"createRequire": createRequire,
			"default":       nsDefault,
		},
	}

	t.Run("cyclic self-alias records full path without infinite recursion", func(t *testing.T) {
		ctx := trackerContext(`const {Module: m} = mod; const a = m.Module; a.Module.createRequire();`)
		ctx.Globals = rule.NewGlobals(ctx.LanguageOptions, rule.GlobalsInit{}, map[string]utils.GlobalAccess{
			"mod": utils.GlobalAccessReadonly,
		}, nil, nil)
		var got []string
		st := NewSpecTracker(New(ctx), func(ev Event[string]) {
			if ev.Value == "createRequire" {
				got = append(got, fmt.Sprintf("%d:%s", ev.Kind, strings.Join(ev.Path, ".")))
			}
		})
		st.TrackGlobal("mod", modSpec)
		want := []string{
			fmt.Sprintf("%d:mod.Module.Module.Module.createRequire", EventRead),
			fmt.Sprintf("%d:mod.Module.Module.Module.createRequire", EventCall),
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("variable cycle through cyclic spec terminates", func(t *testing.T) {
		ctx := trackerContext(`let a = mod.Module; a = a.Module; a.createRequire();`)
		ctx.Globals = rule.NewGlobals(ctx.LanguageOptions, rule.GlobalsInit{}, map[string]utils.GlobalAccess{
			"mod": utils.GlobalAccessReadonly,
		}, nil, nil)
		calls := 0
		st := NewSpecTracker(New(ctx), func(ev Event[string]) {
			if ev.Kind == EventCall && ev.Value == "createRequire" {
				calls++
			}
		})
		st.TrackGlobal("mod", modSpec)
		if calls != 1 {
			t.Fatalf("calls = %d, want 1", calls)
		}
	})

	t.Run("transparent default alias omits default from path and suppresses duplicate read", func(t *testing.T) {
		ctx := trackerContext(`import * as ns from "module"; ns.default.createRequire();`)
		binding := utils.GetImportBindingNodes(ctx.SourceFile.Statements.Nodes[0])[0]
		var got []string
		st := NewSpecTracker(New(ctx), func(ev Event[string]) {
			got = append(got, fmt.Sprintf("%d:%s:%s", ev.Kind, ev.Value, strings.Join(ev.Path, ".")))
		})
		st.TrackBinding(binding, nsSpec, "module")
		want := []string{
			fmt.Sprintf("%d:createRequire:module.createRequire", EventRead),
			fmt.Sprintf("%d:createRequire:module.createRequire", EventCall),
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("re-entrant TrackExpression isolates Event.Path", func(t *testing.T) {
		ctx := trackerContext(`process.getBuiltinModule("module").createRequire();`)
		ctx.Globals = rule.NewGlobals(ctx.LanguageOptions, rule.GlobalsInit{}, map[string]utils.GlobalAccess{
			"process": utils.GlobalAccessReadonly,
		}, nil, nil)
		loaderSpec := NewGlobalTraceSpec(map[string]*TraceSpec[string]{
			"process": {
				Properties: map[string]*TraceSpec[string]{
					"getBuiltinModule": {Events: EventCall, Value: "loader"},
				},
			},
		})
		var got []string
		var st *SpecTracker[string]
		st = NewSpecTracker(New(ctx), func(ev Event[string]) {
			if ev.Value == "loader" {
				st.TrackExpression(ev.Node, modSpec, "node:module")
				return
			}
			got = append(got, fmt.Sprintf("%d:%s", ev.Kind, strings.Join(ev.Path, ".")))
		})
		st.TrackGlobals(loaderSpec)
		want := []string{
			fmt.Sprintf("%d:node:module.createRequire", EventRead),
			fmt.Sprintf("%d:node:module.createRequire", EventCall),
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got %q, want %q", got, want)
		}
	})
}

func TestSpecTrackerIgnoredCallsAndCallLimit(t *testing.T) {
	t.Run("converging aliases with ignored calls stay linear", func(t *testing.T) {
		ctx := trackerContext(`const a = api, b = flag ? a : a, c = flag ? b : b; c.fn?.();`)
		refs := &countingRefs{RefStore: ctx.Refs}
		ctx.Refs = rule.WrapRefStore(refs)
		spec := &TraceSpec[string]{
			Value: "api",
			Properties: map[string]*TraceSpec[string]{
				"fn": {Events: EventCall, Value: "api.fn"},
			},
		}
		ignoreChecks := 0
		st := NewSpecTracker(NewForReports(ctx), func(ev Event[string]) {
			t.Errorf("unexpected event: %+v", ev)
		})
		st.SetIgnoreCall(func(call *ast.Node, val string) bool {
			ignoreChecks++
			return val == "api.fn" && call.AsCallExpression().QuestionDotToken != nil
		})
		st.TrackGlobal("api", spec)
		if ignoreChecks != 1 || refs.lookups != 3 {
			t.Fatalf("ignoreChecks = %d, lookups = %d, want 1 and 3", ignoreChecks, refs.lookups)
		}
	})

	t.Run("ignoreCall is never invoked when EventCall is not subscribed", func(t *testing.T) {
		// Regression test: invoking globalThis (whose internal globals.root has
		// zero-value Value and Events == 0) or calling a construct-only spec
		// without `new` must not call ignoreCall or dereference nil *apiInfo.
		type apiInfo struct {
			name string
		}
		ctx := trackerContext(`const g = globalThis; g(); const C = api.Ctor; C(); new C(); api.fn();`)
		globals := NewGlobalTraceSpec(map[string]*TraceSpec[*apiInfo]{
			"api": {
				Properties: map[string]*TraceSpec[*apiInfo]{
					"Ctor": {Events: EventConstruct, Value: &apiInfo{name: "api.Ctor"}},
					"fn":   {Events: EventCall, Value: &apiInfo{name: "api.fn"}},
				},
			},
		})
		var ignoredChecked []string
		var emitted []string
		st := NewSpecTracker(NewForReports(ctx), func(ev Event[*apiInfo]) {
			emitted = append(emitted, fmt.Sprintf("%d:%s", ev.Kind, ev.Value.name))
		})
		st.SetIgnoreCall(func(_ *ast.Node, info *apiInfo) bool {
			// Must never be called with nil info (e.g. globals.root) or construct-only Ctor.
			ignoredChecked = append(ignoredChecked, info.name)
			return false
		})
		st.TrackGlobals(globals)
		if !reflect.DeepEqual(ignoredChecked, []string{"api.fn"}) {
			t.Fatalf("ignoreCall checked %q, want [api.fn]", ignoredChecked)
		}
		want := []string{
			fmt.Sprintf("%d:api.Ctor", EventConstruct),
			fmt.Sprintf("%d:api.fn", EventCall),
		}
		if !reflect.DeepEqual(emitted, want) {
			t.Fatalf("emitted = %q, want %q", emitted, want)
		}
	})

	t.Run("call limit bounds exponential diamond paths", func(t *testing.T) {
		var code strings.Builder
		code.WriteString("const a0 = api;")
		for i := 1; i <= 7; i++ {
			fmt.Fprintf(&code, "const a%d = flag ? a%d : a%d;", i, i-1, i-1)
		}
		code.WriteString("a7(); new a7(); a0();")
		ctx := trackerContext(code.String())
		spec := &TraceSpec[string]{Events: EventCall | EventConstruct, Value: "api"}
		got := make(map[string]int)
		NewSpecTracker(NewForReports(ctx), func(ev Event[string]) {
			got[utils.TrimmedNodeText(ctx.SourceFile, ev.Node)]++
		}).TrackGlobal("api", spec)
		want := map[string]int{"a7()": maxCallPaths, "new a7()": maxCallPaths, "a0()": 1}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("calls = %v, want %v", got, want)
		}
	})

	t.Run("shared spec leaf under distinct paths keeps call limit and alias state isolated", func(t *testing.T) {
		var code strings.Builder
		code.WriteString("const a0 = api.a;")
		for i := 1; i <= 7; i++ {
			fmt.Fprintf(&code, "const a%d = flag ? a%d : a%d;", i, i-1, i-1)
		}
		code.WriteString("const target = flag ? a7 : api.b; target();")
		ctx := trackerContext(code.String())
		sharedLeaf := &TraceSpec[string]{Events: EventCall, Value: "shared"}
		globals := NewGlobalTraceSpec(map[string]*TraceSpec[string]{
			"api": {
				Properties: map[string]*TraceSpec[string]{
					"a": sharedLeaf,
					"b": sharedLeaf,
				},
			},
		})
		counts := make(map[string]int)
		NewSpecTracker(NewForReports(ctx), func(ev Event[string]) {
			counts[strings.Join(ev.Path, ".")]++
		}).TrackGlobals(globals)
		want := map[string]int{"api.a": maxCallPaths, "api.b": 1}
		if !reflect.DeepEqual(counts, want) {
			t.Fatalf("counts = %v, want %v", counts, want)
		}
	})

	t.Run("SetIgnoreCall invalidates cached negative alias walks", func(t *testing.T) {
		ctx := trackerContext(`const f = api; f(); api();`)
		spec := &TraceSpec[string]{Events: EventCall, Value: "api"}
		var emitted []string
		st := NewSpecTracker(NewForReports(ctx), func(ev Event[string]) {
			emitted = append(emitted, utils.TrimmedNodeText(ctx.SourceFile, ev.Node))
		})
		st.SetIgnoreCall(func(*ast.Node, string) bool { return true })
		st.TrackGlobal("api", spec)
		if len(emitted) != 0 {
			t.Fatalf("expected 0 events while ignored, got %q", emitted)
		}

		// Clearing ignoreCall must invalidate f's negative alias memo so f() is reported.
		st.SetIgnoreCall(nil)
		st.TrackGlobal("api", spec)
		want := []string{"f()", "api()"}
		if !reflect.DeepEqual(emitted, want) {
			t.Fatalf("emitted after clearing ignoreCall = %q, want %q", emitted, want)
		}
	})
}

func TestSpecTrackerConcurrentReadOnlySharing(t *testing.T) {
	// Share one immutable GlobalTraceSpec (including a cyclic self-alias)
	// concurrently across goroutines to verify race freedom under -race.
	leaf := &TraceSpec[string]{Events: EventRead | EventCall, Value: "leaf"}
	cyclic := &TraceSpec[string]{
		Events: EventRead,
		Value:  "cyclic",
		Properties: map[string]*TraceSpec[string]{
			"leaf": leaf,
		},
	}
	cyclic.Properties["self"] = cyclic

	sharedGlobals := NewGlobalTraceSpec(map[string]*TraceSpec[string]{
		"api": {
			Properties: map[string]*TraceSpec[string]{
				"fn":     {Events: EventRead | EventCall, Value: "api.fn"},
				"Ctor":   {Events: EventConstruct, Value: "api.Ctor"},
				"cyclic": cyclic,
			},
		},
	})

	const workers = 16
	const iterations = 25
	var wg sync.WaitGroup
	errCh := make(chan error, workers)
	for w := range workers {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			code := fmt.Sprintf(
				`const a = api; a.fn(%d); new globalThis.api.Ctor(); api.cyclic.self.self.leaf();`,
				id,
			)
			for range iterations {
				ctx := trackerContext(code)
				var paths []string
				NewSpecTracker(New(ctx), func(ev Event[string]) {
					if ev.Kind == EventCall || ev.Kind == EventConstruct {
						paths = append(paths, strings.Join(ev.Path, "."))
					}
				}).TrackGlobals(sharedGlobals)
				want := []string{"api.fn", "api.cyclic.self.self.leaf", "api.Ctor"}
				if !reflect.DeepEqual(paths, want) {
					errCh <- fmt.Errorf("worker %d: got paths %q, want %q", id, paths, want)
					return
				}
			}
		}(w)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
}

func BenchmarkReferenceTrackerGlobalSpecVsLegacyTrace(b *testing.B) {
	// Simulate a realistic 40-global API table (like es-builtins / node-builtins)
	// evaluated repeatedly across files.
	const numGlobals = 40
	globalNames := make([]string, numGlobals)
	globalAccess := make(map[string]utils.GlobalAccess, numGlobals+len(GlobalObjectNames))
	specMap := make(map[string]*TraceSpec[string], numGlobals)
	for i := range numGlobals {
		name := fmt.Sprintf("Builtin%02d", i)
		globalNames[i] = name
		globalAccess[name] = utils.GlobalAccessReadonly
		specMap[name] = &TraceSpec[string]{
			Properties: map[string]*TraceSpec[string]{
				"methodA": {Events: EventRead | EventCall, Value: name + ".methodA"},
				"methodB": {Events: EventRead | EventCall, Value: name + ".methodB"},
				"Ctor":    {Events: EventConstruct, Value: name + ".Ctor"},
			},
		}
	}
	for _, root := range GlobalObjectNames {
		globalAccess[root] = utils.GlobalAccessReadonly
	}
	compiledSpec := NewGlobalTraceSpec(specMap)

	code := strings.Repeat("const x = foo.bar(1, 2); ", 200) +
		"Builtin00.methodA(); new Builtin10.Ctor(); globalThis.Builtin20.methodB();"
	baseCtx := trackerContext(code)
	baseCtx.Globals = rule.NewGlobals(baseCtx.LanguageOptions, rule.GlobalsInit{}, globalAccess, nil, nil)

	b.Run("LegacyTrace_RebuildPerFile", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			ctx := baseCtx.WithFileCache(rule.NewFileCache())
			hits := 0
			globals := make(map[string]*Trace, numGlobals)
			for _, name := range globalNames {
				n := name
				globals[n] = &Trace{
					Properties: map[string]*Trace{
						"methodA": {
							Read: func(*ast.Node) { hits++ },
							Call: func(*ast.Node) { hits++ },
						},
						"methodB": {
							Read: func(*ast.Node) { hits++ },
							Call: func(*ast.Node) { hits++ },
						},
						"Ctor": {
							Construct: func(*ast.Node) { hits++ },
						},
					},
				}
			}
			New(ctx).TrackGlobals(globals)
			if hits != 5 {
				b.Fatalf("hits = %d, want 5", hits)
			}
		}
	})

	b.Run("ImmutableGlobalTraceSpec_Shared", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			ctx := baseCtx.WithFileCache(rule.NewFileCache())
			hits := 0
			NewSpecTracker(New(ctx), func(Event[string]) {
				hits++
			}).TrackGlobals(compiledSpec)
			if hits != 5 {
				b.Fatalf("hits = %d, want 5", hits)
			}
		}
	})
}
