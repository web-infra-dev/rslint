package nodeutil

import (
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/iovfs"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule/ruleruntime"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
	"github.com/web-infra-dev/rslint/internal/utils/npmsemver"
	"github.com/web-infra-dev/rslint/internal/utils/packagejson"
	"github.com/web-infra-dev/rslint/internal/utils/referencetracker"
)

func TestConfiguredNodeVersion(t *testing.T) {
	for _, test := range []struct {
		name, metadata, expected string
		options, settings        map[string]any
	}{
		{name: "fallback", metadata: `{}`, expected: ">=16.0.0"},
		{name: "extreme option keeps precedence", metadata: `{"engines":{"node":"^20"}}`, options: map[string]any{"version": "<=4294967296"}, settings: map[string]any{"node": map[string]any{"version": "^20"}}, expected: "<=4294967296"},
		{name: "extreme setting keeps precedence", metadata: `{"engines":{"node":"^20"}}`, settings: map[string]any{"node": map[string]any{"version": "~12.4294967295.0"}}, expected: "~12.4294967295.0"},
		{name: "extreme engine keeps precedence", metadata: `{"engines":{"node":"<=4294967296"},"devEngines":{"runtime":{"name":"node","version":"^20"}}}`, expected: "<=4294967296"},
		{name: "extreme dev engine keeps precedence", metadata: `{"devEngines":{"runtime":{"name":"node","version":"^0.0.4294967295"}}}`, expected: "^0.0.4294967295"},
		{name: "engines", metadata: `{"engines":{"node":"^12.20.0"}}`, expected: "^12.20.0"},
		{name: "empty engine range", metadata: `{"engines":{"node":""}}`, expected: ""},
		{name: "dev engine", metadata: `{"devEngines":{"runtime":{"name":"node","version":"^14.18.0"}}}`, expected: "^14.18.0"},
		{name: "dev engine array", metadata: `{"devEngines":{"runtime":[null,42,{"name":"bun","version":"1"},{"name":"node"},{"name":"node","version":"^20"}]}}`, expected: "^20"},
		{name: "engine precedence", metadata: `{"engines":{"node":"^12.20.0"},"devEngines":{"runtime":{"name":"node","version":"^20"}}}`, expected: "^12.20.0"},
		{name: "invalid engine", metadata: `{"engines":{"node":"invalid"},"devEngines":{"runtime":{"name":"node","version":"^20"}}}`, expected: "^20"},
		{name: "non-string engine", metadata: `{"engines":{"node":12},"devEngines":{"runtime":{"name":"node","version":"^20"}}}`, expected: "^20"},
		{name: "first node runtime", metadata: `{"devEngines":{"runtime":[{"name":"node","version":"invalid"},{"name":"node","version":"^12"}]}}`, expected: ">=16.0.0"},
		{name: "invalid metadata shapes", metadata: `{"engines":12,"devEngines":[]}`, expected: ">=16.0.0"},
		{name: "non-node runtime", metadata: `{"devEngines":{"runtime":{"name":"bun","version":"1"}}}`, expected: ">=16.0.0"},
		{name: "rule option", metadata: `{"engines":{"node":"^12"}}`, options: map[string]any{"version": "^20"}, settings: map[string]any{"node": map[string]any{"version": "^14"}}, expected: "^20"},
		{name: "node setting", metadata: `{"engines":{"node":"^12"}}`, settings: map[string]any{"node": map[string]any{"version": "^20"}}, expected: "^20"},
		{name: "n setting precedence", metadata: `{}`, settings: map[string]any{"n": map[string]any{"version": "^12"}, "node": map[string]any{"version": "^20"}}, expected: "^12"},
		{name: "invalid settings fall through", metadata: `{"engines":{"node":"^12"}}`, options: map[string]any{"version": "invalid"}, settings: map[string]any{"n": map[string]any{"version": "invalid"}, "node": map[string]any{"version": ""}}, expected: "^12"},
		{name: "numeric setting", metadata: `{}`, settings: map[string]any{"node": map[string]any{"version": float64(12)}}, expected: "12"},
		{name: "falsy setting", metadata: `{"engines":{"node":"^12"}}`, settings: map[string]any{"n": map[string]any{"version": false}, "node": map[string]any{"version": float64(0)}}, expected: "^12"},
		{name: "array setting", metadata: `{}`, settings: map[string]any{"node": map[string]any{"version": []any{}}}, expected: ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := packageRoot(t)
			root.FS = hostfs.NewOverlayVFS(root.FS, map[string]string{
				tspath.ResolvePath(root.Dir, "package.json"): test.metadata,
			})
			program, file, err := rule_tester.NewProgramHelper(root).CreateTestProgram(`import "fs";`, "nested/input.js", "tsconfig.json")
			if err != nil {
				t.Fatal(err)
			}
			ctx := lintprogram.BindContext(rule.RuleContext{SourceFile: file, Settings: test.settings}, lintprogram.NewFromCompiler(program))
			got := ConfiguredNodeVersion(ctx, test.options)
			want, ok := npmsemver.Parse(test.expected)
			if !ok {
				t.Fatal("invalid expected range")
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("configured range differs from %q", test.expected)
			}
		})
	}
}

func TestConfiguredNodeVersionPrecedenceLazinessAndGenerationIsolation(t *testing.T) {
	t.Run("options and settings skip Program and package.json reads", func(t *testing.T) {
		root := packageRoot(t)
		root.FS = hostfs.NewOverlayVFS(root.FS, map[string]string{
			tspath.ResolvePath(root.Dir, "package.json"): `{"engines":{"node":"^14.0.0"}}`,
		})
		raw, file, err := rule_tester.NewProgramHelper(root).CreateTestProgram(`export const x = 1;`, "src/input.js", "tsconfig.json")
		if err != nil {
			t.Fatal(err)
		}
		p := lintprogram.NewFromCompiler(raw)

		for _, tc := range []struct {
			name     string
			options  map[string]any
			settings map[string]any
			expected string
		}{
			{name: "option string", options: map[string]any{"version": "^20.0.0"}, expected: "^20.0.0"},
			{name: "option default range", options: map[string]any{"version": ">=16.0.0"}, expected: ">=16.0.0"},
			{name: "option empty array", options: map[string]any{"version": []any{}}, expected: ""},
			{name: "settings.n string", settings: map[string]any{"n": map[string]any{"version": "^18.0.0"}}, expected: "^18.0.0"},
			{name: "settings.n empty array", settings: map[string]any{"n": map[string]any{"version": []any{}}}, expected: ""},
			{name: "settings.node string", settings: map[string]any{"node": map[string]any{"version": "^22.0.0"}}, expected: "^22.0.0"},
			{name: "settings.node empty array", settings: map[string]any{"node": map[string]any{"version": []any{}}}, expected: ""},
			{name: "option overrides settings.n and settings.node", options: map[string]any{"version": "18"}, settings: map[string]any{"n": map[string]any{"version": "14"}, "node": map[string]any{"version": "12"}}, expected: "18"},
			{name: "settings.n overrides settings.node", settings: map[string]any{"n": map[string]any{"version": "14"}, "node": map[string]any{"version": "20"}}, expected: "14"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var reads lintprogram.ExternalReadTracker
				tracked := p.WithExternalReadTracker(&reads)
				ctx := lintprogram.BindContext(rule.RuleContext{SourceFile: file, Settings: tc.settings}, tracked)
				got := ConfiguredNodeVersion(ctx, tc.options)
				want, ok := npmsemver.Parse(tc.expected)
				if !ok {
					t.Fatalf("invalid expected range %q", tc.expected)
				}
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("got %q, want %q", got.Raw(), want.Raw())
				}
				if reads.ObservedProgram() || reads.ObservedExternalFS() {
					t.Fatalf("expected Program/package.json not to be touched, observedProgram=%v observedFS=%v", reads.ObservedProgram(), reads.ObservedExternalFS())
				}
			})
		}
	})

	t.Run("program.Cached isolates package.json across generations", func(t *testing.T) {
		buildGen := func(metadata string) (*lintprogram.Program, rule.RuleContext) {
			root := packageRoot(t)
			root.FS = hostfs.NewOverlayVFS(root.FS, map[string]string{
				tspath.ResolvePath(root.Dir, "package.json"): metadata,
			})
			raw, file, err := rule_tester.NewProgramHelper(root).CreateTestProgram(`export const x = 1;`, "src/a.js", "tsconfig.json")
			if err != nil {
				t.Fatal(err)
			}
			p := lintprogram.NewFromCompiler(raw)
			return p, lintprogram.BindContext(rule.RuleContext{SourceFile: file}, p)
		}

		for _, tc := range []struct {
			name, metadata, expected string
		}{
			{"gen1 engines.node", `{"engines":{"node":"^14.0.0"}}`, "^14.0.0"},
			{"gen2 updated engines.node at same dir", `{"engines":{"node":">=20.11.0"}}`, ">=20.11.0"},
			{"gen3 devEngines.runtime at same dir", `{"devEngines":{"runtime":[{"name":"bun","version":"1"},{"name":"node","version":"^18.12.0"}]}}`, "^18.12.0"},
			{"gen4 fallback default at same dir", `{}`, ">=16.0.0"},
		} {
			_, ctx := buildGen(tc.metadata)
			got := ConfiguredNodeVersion(ctx, nil)
			want, ok := npmsemver.Parse(tc.expected)
			if !ok {
				t.Fatalf("invalid expected range %q", tc.expected)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("%s: got %q, want %q", tc.name, got.Raw(), want.Raw())
			}
		}
	})

	t.Run("concurrent ConfiguredNodeVersion calls are race-free", func(t *testing.T) {
		root := packageRoot(t)
		root.FS = hostfs.NewOverlayVFS(root.FS, map[string]string{
			tspath.ResolvePath(root.Dir, "package.json"): `{"engines":{"node":"^18.19.0"}}`,
		})
		raw, file, err := rule_tester.NewProgramHelper(root).CreateTestProgram(`export const x = 1;`, "src/a.js", "tsconfig.json")
		if err != nil {
			t.Fatal(err)
		}
		p := lintprogram.NewFromCompiler(raw)

		var wg sync.WaitGroup
		errCh := make(chan error, 64)
		for i := range 16 {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				for iter := range 20 {
					var opts, settings map[string]any
					var wantText string
					switch (id + iter) % 5 {
					case 0:
						wantText = "^18.19.0"
					case 1:
						opts = map[string]any{"version": ">=20.0.0"}
						wantText = ">=20.0.0"
					case 2:
						settings = map[string]any{"n": map[string]any{"version": "^12.20.0"}}
						wantText = "^12.20.0"
					case 3:
						settings = map[string]any{"node": map[string]any{"version": []any{}}}
						wantText = ""
					case 4:
						opts = map[string]any{"version": ">=16.0.0"}
						wantText = ">=16.0.0"
					}
					ctx := lintprogram.BindContext(rule.RuleContext{SourceFile: file, Settings: settings}, p)
					got := ConfiguredNodeVersion(ctx, opts)
					if got.Raw() != wantText {
						errCh <- fmt.Errorf("worker %d iter %d: got %q, want %q", id, iter, got.Raw(), wantText)
						return
					}
				}
			}(i)
		}
		wg.Wait()
		close(errCh)
		for err := range errCh {
			t.Fatal(err)
		}
	})
}

func TestModuleTraceSpecParityAndConcurrency(t *testing.T) {
	// Build an immutable cyclic ModuleTraceSpec (mirroring node_builtins'
	// module.Module cycle and ESM namespace default alias) and share it across
	// concurrent goroutines.
	createRequire := &referencetracker.TraceSpec[string]{Events: referencetracker.EventRead | referencetracker.EventCall, Value: "createRequire"}
	moduleClass := &referencetracker.TraceSpec[string]{
		Events: referencetracker.EventRead,
		Value:  "Module",
		Properties: map[string]*referencetracker.TraceSpec[string]{
			"createRequire": createRequire,
		},
	}
	moduleClass.Properties["Module"] = moduleClass

	modSpec := NewModuleTraceSpec(map[string]*referencetracker.TraceSpec[string]{
		"module": {
			Properties: map[string]*referencetracker.TraceSpec[string]{
				"Module":        moduleClass,
				"createRequire": createRequire,
			},
		},
	})
	exactSpec := NewExactModuleTraceSpec(map[string]*referencetracker.TraceSpec[string]{
		"constants": {Events: referencetracker.EventRead, Value: "constants"},
	})

	root := packageRoot(t)
	code := `
import * as m from "node:module";
m.default.Module.Module.createRequire();
const r = require("module");
r.Module.createRequire();
let p = require;
p = p("module");
p.createRequire();
require("node:constants");
`
	raw, file, err := rule_tester.NewProgramHelper(root).CreateTestProgram(code, "src/mod.js", "tsconfig.json")
	if err != nil {
		t.Fatal(err)
	}
	p := lintprogram.NewFromCompiler(raw)
	globalsInit, refsInit, lang := ruleruntime.ResolveLanguageDefaults(file.FileName().AsString(), rule.LanguageOptions{SourceType: "module"})
	globals := rule.NewGlobals(lang, globalsInit, map[string]utils.GlobalAccess{
		"require":    utils.GlobalAccessReadonly,
		"process":    utils.GlobalAccessReadonly,
		"globalThis": utils.GlobalAccessReadonly,
	}, nil, nil)

	want := []string{
		"read:module.Module:Module",
		"read:module.Module.createRequire:createRequire",
		"call:module.Module.createRequire:createRequire",
		"read:module.Module:Module",
		"read:module.Module.Module:Module",
		"read:module.Module.Module.createRequire:createRequire",
		"call:module.Module.Module.createRequire:createRequire",
	}

	var wg sync.WaitGroup
	errCh := make(chan error, 16)
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx := lintprogram.BindContext(rule.RuleContext{
				SourceFile:      file,
				LanguageOptions: lang,
				Globals:         globals,
				Refs:            ruleruntime.NewRefStore(file, &core.CompilerOptions{}, nil, refsInit),
			}, p).WithFileCache(rule.NewFileCache())
			var got []string
			TrackModuleSpecs(ctx, nil, modSpec, func(ev referencetracker.Event[string]) {
				kind := "read"
				if ev.Kind == referencetracker.EventCall {
					kind = "call"
				}
				got = append(got, kind+":"+strings.Join(ev.Path, ".")+":"+ev.Value)
			})
			if !reflect.DeepEqual(got, want) {
				errCh <- fmt.Errorf("got %q, want %q", got, want)
				return
			}
			var exactHits int
			TrackModuleSpecs(ctx, nil, exactSpec, func(referencetracker.Event[string]) {
				exactHits++
			})
			if exactHits != 0 {
				errCh <- fmt.Errorf("exact spec unexpectedly matched node:constants (%d hits)", exactHits)
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
}

type countingInlineGlobalsLoader struct {
	calls     int
	overrides map[string]rule.GlobalAccess
}

func (l *countingInlineGlobalsLoader) LoadInlineGlobals() (map[string]rule.GlobalAccess, []rule.InlineGlobal) {
	l.calls++
	return l.overrides, nil
}

func TestMayHaveAnyDeclaredGlobalSkipsLazyInlineGlobals(t *testing.T) {
	plain := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/plain.ts",
		PathKey:  "/plain.ts",
	}, "/* license header */\nexport const value = 1 + 2;\n", core.ScriptKindTS)
	loader := &countingInlineGlobalsLoader{}
	ctx := rule.RuleContext{
		SourceFile: plain,
		Globals:    rule.NewLazyGlobals(rule.LanguageOptions{}, rule.GlobalsInit{}, nil, loader),
	}
	if MayHaveAnyDeclaredGlobal(ctx, moduleLoaderGlobalNames) {
		t.Fatal("MayHaveAnyDeclaredGlobal unexpectedly matched plain file")
	}
	if loader.calls != 0 {
		t.Fatalf("LoadInlineGlobals called %d times on non-matching file, want 0", loader.calls)
	}

	// Larger candidate lists (>10 names) also stay on SourceTextIndex without
	// waking lazy inline globals on non-matching files.
	largeNames := []string{
		"AbortController", "AbortSignal", "Blob", "BroadcastChannel", "Buffer",
		"DOMException", "Event", "EventTarget", "FormData", "Headers",
		"MessageChannel", "Request", "Response", "TextDecoder", "TextEncoder",
	}
	if MayHaveAnyDeclaredGlobal(ctx, largeNames) {
		t.Fatal("MayHaveAnyDeclaredGlobal unexpectedly matched plain file for large candidate list")
	}
	if loader.calls != 0 {
		t.Fatalf("LoadInlineGlobals called %d times on non-matching large candidate list, want 0", loader.calls)
	}

	// File containing a candidate identifier must consult lazy globals and respect inline `:off`.
	withRequire := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/with-require.ts",
		PathKey:  "/with-require.ts",
	}, "/* header */\nrequire('fs');\n", core.ScriptKindTS)
	offLoader := &countingInlineGlobalsLoader{
		overrides: map[string]rule.GlobalAccess{"require": rule.GlobalAccessOff},
	}
	offCtx := rule.RuleContext{
		SourceFile: withRequire,
		Globals:    rule.NewLazyGlobals(rule.LanguageOptions{}, rule.CommonJSGlobalsInit(), nil, offLoader),
	}
	if MayHaveAnyDeclaredGlobal(offCtx, moduleLoaderGlobalNames) {
		t.Fatal("MayHaveAnyDeclaredGlobal matched when inline global disabled require")
	}
	if offLoader.calls != 1 {
		t.Fatalf("LoadInlineGlobals called %d times on matching file, want 1", offLoader.calls)
	}

	// Declared candidate returns true.
	declaredLoader := &countingInlineGlobalsLoader{}
	declaredCtx := rule.RuleContext{
		SourceFile: withRequire,
		Globals:    rule.NewLazyGlobals(rule.LanguageOptions{}, rule.CommonJSGlobalsInit(), nil, declaredLoader),
	}
	if !MayHaveAnyDeclaredGlobal(declaredCtx, moduleLoaderGlobalNames) {
		t.Fatal("MayHaveAnyDeclaredGlobal missed declared require")
	}
	if declaredLoader.calls != 1 {
		t.Fatalf("LoadInlineGlobals called %d times for declared require, want 1", declaredLoader.calls)
	}
}

func TestMayHaveAnyDeclaredGlobalDenseFileBoundsScans(t *testing.T) {
	var sb strings.Builder
	for i := range 4096 {
		fmt.Fprintf(&sb, "fn%d();\n", i)
	}
	dense := parser.ParseSourceFile(ast.SourceFileParseOptions{
		FileName: "/dense.ts",
		PathKey:  "/dense.ts",
	}, sb.String(), core.ScriptKindTS)

	largeAbsentGlobals := []string{
		"AbortController", "AbortSignal", "AggregateError", "Blob", "BroadcastChannel",
		"DOMException", "Event", "EventTarget", "FinalizationRegistry", "FormData",
		"Headers", "MessageChannel", "Request", "Response", "WeakRef",
	}
	declaredMap := make(map[string]rule.GlobalAccess, len(largeAbsentGlobals))
	disabledMap := make(map[string]rule.GlobalAccess, len(largeAbsentGlobals))
	for _, name := range largeAbsentGlobals {
		declaredMap[name] = rule.GlobalAccessReadonly
		disabledMap[name] = rule.GlobalAccessOff
	}

	cache := rule.NewFileCache()
	declaredCtx := (rule.RuleContext{
		SourceFile: dense,
		Globals:    rule.NewGlobals(rule.LanguageOptions{}, rule.GlobalsInit{}, declaredMap, nil, nil),
	}).WithFileCache(cache)

	// On a dense 4096-identifier file with a saturated Bloom filter and >10
	// declared absent globals, MayHaveAnyDeclaredGlobal short-circuits
	// conservatively without performing O(len(names)) full-file verbatim scans.
	if !MayHaveAnyDeclaredGlobal(declaredCtx, largeAbsentGlobals) {
		t.Fatal("expected conservative true on dense file with >10 declared globals")
	}

	// Warm lookups on the dense file must allocate 0 bytes and stay O(1).
	if allocs := testing.AllocsPerRun(50, func() {
		if !MayHaveAnyDeclaredGlobal(declaredCtx, largeAbsentGlobals) {
			t.Fatal("expected conservative true on warm dense file")
		}
	}); allocs != 0 {
		t.Fatalf("warm dense MayHaveAnyDeclaredGlobal allocated %.1f times, want 0", allocs)
	}

	// Small candidate sets (<= 10) still confirm verbatim on dense files without
	// waking lazy inline globals.
	loader := &countingInlineGlobalsLoader{}
	smallCtx := (rule.RuleContext{
		SourceFile: dense,
		Globals:    rule.NewLazyGlobals(rule.LanguageOptions{}, rule.CommonJSGlobalsInit(), nil, loader),
	}).WithFileCache(cache)
	if MayHaveAnyDeclaredGlobal(smallCtx, moduleLoaderGlobalNames) {
		t.Fatal("small candidate set unexpectedly matched absent globals on dense file")
	}
	if loader.calls != 0 {
		t.Fatalf("LoadInlineGlobals called %d times for absent small set on dense file, want 0", loader.calls)
	}

	// When all >10 candidates are undeclared/off, still returns false.
	disabledCtx := (rule.RuleContext{
		SourceFile: dense,
		Globals:    rule.NewGlobals(rule.LanguageOptions{}, rule.GlobalsInit{}, disabledMap, nil, nil),
	}).WithFileCache(cache)
	if MayHaveAnyDeclaredGlobal(disabledCtx, largeAbsentGlobals) {
		t.Fatal("MayHaveAnyDeclaredGlobal returned true when all >10 globals are off")
	}
}

func TestPerFileModuleLoaderAndRequireTargetCaches(t *testing.T) {
	t.Parallel()

	root := packageRoot(t)
	code := `
const buf = require("buffer");
const resolved = require.resolve("loader!./local");
const m = process.getBuiltinModule("node:fs");
let p = require;
p = p("module");
p.createRequire();
buf.Buffer;
m.readFile;
`
	raw, file, err := rule_tester.NewProgramHelper(root).CreateTestProgram(code, "src/cache.js", "tsconfig.json")
	if err != nil {
		t.Fatal(err)
	}
	p := lintprogram.NewFromCompiler(raw)
	globalsInit, refsInit, lang := ruleruntime.ResolveLanguageDefaults(file.FileName().AsString(), rule.LanguageOptions{SourceType: "script"})
	cjsGlobals := rule.NewGlobals(lang, globalsInit, map[string]utils.GlobalAccess{
		"require":    utils.GlobalAccessReadonly,
		"process":    utils.GlobalAccessReadonly,
		"globalThis": utils.GlobalAccessReadonly,
	}, nil, nil)
	offGlobals := rule.NewGlobals(lang, globalsInit, map[string]utils.GlobalAccess{
		"require":    utils.GlobalAccessOff,
		"process":    utils.GlobalAccessOff,
		"global":     utils.GlobalAccessOff,
		"globalThis": utils.GlobalAccessOff,
		"self":       utils.GlobalAccessOff,
		"window":     utils.GlobalAccessOff,
	}, nil, nil)

	fc := rule.NewFileCache()
	refs := ruleruntime.NewRefStore(file, &core.CompilerOptions{}, nil, refsInit)
	ctx := lintprogram.BindContext(rule.RuleContext{
		SourceFile:      file,
		LanguageOptions: lang,
		Globals:         cjsGlobals,
		Refs:            refs,
	}, p).WithFileCache(fc)

	// 1. Module loader calls are cached per (FileCache, Globals) and reused across specs.
	firstCalls := collectModuleLoaderCalls(ctx)
	secondCalls := collectModuleLoaderCalls(ctx)
	if firstCalls == nil || firstCalls != secondCalls {
		t.Fatalf("expected cached *cachedModuleLoaderCalls reuse, got %p vs %p", firstCalls, secondCalls)
	}
	if len(firstCalls.calls) != 3 {
		t.Fatalf("expected 3 cached module loader calls, got %d", len(firstCalls.calls))
	}

	// Non-matching spec produces zero events and does not mis-trigger.
	dnsSpec := NewModuleTraceSpec(map[string]*referencetracker.TraceSpec[string]{
		"dns": {Events: referencetracker.EventRead, Value: "dns"},
	})
	var dnsEvents int
	TrackModuleSpecs(ctx, nil, dnsSpec, func(referencetracker.Event[string]) {
		dnsEvents++
	})
	if dnsEvents != 0 {
		t.Fatalf("non-matching dns spec emitted %d events, want 0", dnsEvents)
	}

	// Matching specs (including node: alias and cycle-guarded alias reassignment) match exact parity.
	mixedSpec := NewModuleTraceSpec(map[string]*referencetracker.TraceSpec[string]{
		"buffer": {
			Properties: map[string]*referencetracker.TraceSpec[string]{
				"Buffer": {Events: referencetracker.EventRead, Value: "Buffer"},
			},
		},
		"fs": {
			Properties: map[string]*referencetracker.TraceSpec[string]{
				"readFile": {Events: referencetracker.EventRead, Value: "readFile"},
			},
		},
		"module": {
			Properties: map[string]*referencetracker.TraceSpec[string]{
				"createRequire": {Events: referencetracker.EventRead | referencetracker.EventCall, Value: "createRequire"},
			},
		},
	})
	var gotEvents []string
	TrackModuleSpecs(ctx, nil, mixedSpec, func(ev referencetracker.Event[string]) {
		gotEvents = append(gotEvents, strings.Join(ev.Path, ".")+":"+ev.Value)
	})
	wantEvents := []string{"fs.readFile:readFile", "buffer.Buffer:Buffer"}
	if !reflect.DeepEqual(gotEvents, wantEvents) {
		t.Fatalf("TrackModuleSpecs events = %q, want %q", gotEvents, wantEvents)
	}

	// Distinct Globals view on the same FileCache does not inherit the cached calls.
	offCtx := ctx
	offCtx.Globals = offGlobals
	if offCalls := collectModuleLoaderCalls(offCtx); offCalls != nil {
		t.Fatalf("expected nil loader calls when globals are disabled, got %+v", offCalls)
	}

	// 2. CollectRequireTargets is cached per (FileCache, Globals) and matches uncached output.
	targets1 := CollectRequireTargets(ctx)
	targets2 := CollectRequireTargets(ctx)
	if len(targets1) != 3 || len(targets2) != 3 {
		t.Fatalf("expected 3 require targets, got %d and %d", len(targets1), len(targets2))
	}
	if &targets1[0] != &targets2[0] {
		t.Fatal("expected CollectRequireTargets to reuse cached slice on FileCache hit")
	}
	wantNames := []string{"buffer", "loader", "module"}
	for i, wantName := range wantNames {
		if targets1[i].Name != wantName {
			t.Fatalf("target[%d].Name = %q, want %q", i, targets1[i].Name, wantName)
		}
	}
	if offTargets := CollectRequireTargets(offCtx); len(offTargets) != 0 {
		t.Fatalf("expected 0 require targets when globals are disabled, got %d", len(offTargets))
	}

	// Nil FileCache computes identical results without caching.
	uncachedCtx := lintprogram.BindContext(rule.RuleContext{
		SourceFile:      file,
		LanguageOptions: lang,
		Globals:         cjsGlobals,
		Refs:            refs,
	}, p)
	uncachedTargets := CollectRequireTargets(uncachedCtx)
	if !reflect.DeepEqual(uncachedTargets, targets1) {
		t.Fatalf("nil-FileCache CollectRequireTargets mismatch: got %+v, want %+v", uncachedTargets, targets1)
	}
}

func TestNodeUtilPureFSCachesSharedAcrossPrograms(t *testing.T) {
	t.Parallel()

	const rootDir = "/ws-shared"
	const pkgDir = rootDir + "/packages/app"
	const filePath = pkgDir + "/src/index.js"
	files := map[string]string{
		rootDir + "/package.json": `{"name":"monorepo","workspaces":["packages/*"],"devDependencies":{"ws-dep":"^1.0.0"}}`,
		pkgDir + "/package.json":  `{"name":"app","dependencies":{"local-dep":"^1.0.0"},"engines":{"node":"^20.10.0"}}`,
		filePath:                  "export {};\n",
	}
	fs := &countingPublicationFS{
		FS:    hostfs.NewOverlayVFS(iovfs.From(fstest.MapFS{}, tspath.CaseSensitive), files),
		files: files,
	}

	newProg := func(cwd string) *lintprogram.Program {
		p, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
			Host:            hostfs.CreateCompilerHost(cwd, fs),
			CompilerOptions: &core.CompilerOptions{NoLib: core.TSTrue},
			RootFileNames:   []string{filePath},
			SingleThreaded:  true,
		})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}

	sharedFS := lintprogram.NewSharedFSCache()
	var t1, t2, vT1, vT2 lintprogram.ExternalReadTracker
	p1 := newProg(pkgDir).WithSharedFSCache(sharedFS).WithExternalReadTracker(&t1)
	p2 := newProg("/other-cwd").WithSharedFSCache(sharedFS).WithExternalReadTracker(&t2)
	vp1 := newProg(pkgDir).WithSharedFSCache(sharedFS).WithExternalReadTracker(&vT1)
	vp2 := newProg("/another-cwd").WithSharedFSCache(sharedFS).WithExternalReadTracker(&vT2)

	// 1. AllowsDependency (dependenciesKey): workspace traversal + manifest deps shared across Programs.
	pkg1 := packagejson.Read(p1, pkgDir)
	if pkg1 == nil {
		t.Fatal("p1 missing package.json")
	}
	if !AllowsDependency(p1, pkg1, "local-dep") || !AllowsDependency(p1, pkg1, "ws-dep") || AllowsDependency(p1, pkg1, "unknown") {
		t.Fatal("p1 AllowsDependency returned unexpected results")
	}
	if !t1.ObservedExternalFS() {
		t.Fatal("p1 AllowsDependency did not record external FS read")
	}
	rootReadsAfterP1 := fs.readCount(rootDir + "/package.json")
	appReadsAfterP1 := fs.readCount(pkgDir + "/package.json")

	pkg2 := packagejson.Read(p2, pkgDir)
	if pkg2 == nil {
		t.Fatal("p2 missing package.json")
	}
	if !AllowsDependency(p2, pkg2, "local-dep") || !AllowsDependency(p2, pkg2, "ws-dep") || AllowsDependency(p2, pkg2, "unknown") {
		t.Fatal("p2 AllowsDependency returned unexpected results")
	}
	if !t2.ObservedExternalFS() {
		t.Fatal("p2 warm AllowsDependency hit did not propagate ObservedExternalFS")
	}
	if got := fs.readCount(rootDir + "/package.json"); got != rootReadsAfterP1 {
		t.Fatalf("p2 AllowsDependency re-read root workspace package.json: %d -> %d", rootReadsAfterP1, got)
	}
	if got := fs.readCount(pkgDir + "/package.json"); got != appReadsAfterP1 {
		t.Fatalf("p2 re-read app package.json: %d -> %d", appReadsAfterP1, got)
	}

	// 2. ConfiguredNodeVersion (packageNodeVersionKey): shared across Programs with different CWDs.
	wantVersion, ok := npmsemver.Parse("^20.10.0")
	if !ok {
		t.Fatal("failed to parse expected version")
	}
	ctx1 := lintprogram.BindContext(rule.RuleContext{SourceFile: vp1.GetSourceFile(filePath)}, vp1)
	if got := ConfiguredNodeVersion(ctx1, nil); !reflect.DeepEqual(got, wantVersion) {
		t.Fatalf("vp1 ConfiguredNodeVersion = %+v, want %+v", got, wantVersion)
	}
	if !vT1.ObservedExternalFS() {
		t.Fatal("vp1 ConfiguredNodeVersion did not record external FS read")
	}
	readsAfterVP1 := fs.readCount(pkgDir + "/package.json")

	ctx2 := lintprogram.BindContext(rule.RuleContext{SourceFile: vp2.GetSourceFile(filePath)}, vp2)
	if got := ConfiguredNodeVersion(ctx2, nil); !reflect.DeepEqual(got, wantVersion) {
		t.Fatalf("vp2 ConfiguredNodeVersion = %+v, want %+v", got, wantVersion)
	}
	if !vT2.ObservedExternalFS() {
		t.Fatal("vp2 warm ConfiguredNodeVersion hit did not propagate ObservedExternalFS")
	}
	if got := fs.readCount(pkgDir + "/package.json"); got != readsAfterVP1 {
		t.Fatalf("vp2 ConfiguredNodeVersion re-read package.json: %d -> %d", readsAfterVP1, got)
	}
}
