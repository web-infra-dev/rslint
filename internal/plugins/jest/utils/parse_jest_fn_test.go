package utils

import (
	"reflect"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/binder"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule/ruleruntime"
)

func buildBoundJestFixture(source string) (*ast.SourceFile, *rule.RefStore) {
	sf := parser.ParseSourceFile(
		ast.SourceFileParseOptions{
			FileName: "/parse-jest-fn-bench.ts",
			PathKey:  "/parse-jest-fn-bench.ts",
		},
		source,
		core.ScriptKindTS,
	)
	binder.BindSourceFile(sf)
	refs := ruleruntime.NewRefStore(sf, &core.CompilerOptions{}, nil, ruleruntime.RefStoreInit{})
	return sf, refs
}

func TestParseJestFnCallFastRejectSemantics(t *testing.T) {
	t.Run("aliased globals", func(t *testing.T) {
		source := `
context("suite", () => {
	spec("case", () => {
		check(1).toBe(1);
		check(2);
		check(3).not;
		check(4).not.not.each();
		helper(5);
	});
});
`
		sf, refs := buildBoundJestFixture(source)
		settings := map[string]interface{}{
			"jest": map[string]interface{}{
				"globalAliases": map[string]interface{}{
					"describe": []interface{}{"context"},
					"test":     []interface{}{"spec"},
					"expect":   []interface{}{"check"},
				},
			},
		}
		analysis := GetJestCallAnalysis(rule.RuleContext{
			SourceFile: sf,
			Settings:   settings,
			Refs:       refs,
		}.WithFileCache(rule.NewFileCache()))

		calls := jestAnalysisCalls(sf)
		type outcome struct {
			name   string
			kind   JestFnType
			mode   JestImportMode
			reason string
		}
		got := make([]outcome, 0, len(calls))
		for _, c := range calls {
			parsed, reason := analysis.ParseExpectCallWithReason(c)
			if parsed != nil {
				got = append(got, outcome{name: parsed.Name, kind: parsed.Kind, mode: parsed.Head.Type})
				continue
			}
			if fn := analysis.ParseFnCall(c); fn != nil {
				got = append(got, outcome{name: fn.Name, kind: fn.Kind, mode: fn.Head.Type})
				continue
			}
			got = append(got, outcome{reason: reason})
		}

		want := []outcome{
			{name: "describe", kind: JestFnTypeDescribe, mode: JEST_GLOBAL_MODE}, // context(...)
			{name: "test", kind: JestFnTypeTest, mode: JEST_GLOBAL_MODE},         // spec(...)
			{name: "expect", kind: JestFnTypeExpect, mode: JEST_GLOBAL_MODE},     // check(1).toBe(1)
			{}, // inner check(1)
			{reason: ExpectParseReasonMatcherNotFound},  // check(2)
			{reason: ExpectParseReasonMatcherNotCalled}, // check(3).not
			{reason: ExpectParseReasonModifierUnknown},  // check(4).not.not.each()
			{}, // inner check(4)
			{}, // helper(5)
		}
		if len(got) != len(want) {
			t.Fatalf("got %d calls (%+v), want %d (%+v)", len(got), got, len(want), want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Errorf("call %d = %+v, want %+v", i, got[i], want[i])
			}
		}
	})

	t.Run("@jest/globals imports and aliases", func(t *testing.T) {
		cases := []struct {
			name   string
			source string
			want   []struct {
				name string
				kind JestFnType
				mode JestImportMode
			}
		}{
			{
				name:   "direct and renamed ESM imports",
				source: `import { test as spec, expect as check, 'afterEach' as cleanup } from '@jest/globals'; cleanup(() => {}); spec("a", () => { check(1).toBe(1); helper(); });`,
				want: []struct {
					name string
					kind JestFnType
					mode JestImportMode
				}{
					{name: "afterEach", kind: JestFnTypeHook, mode: JEST_IMPORT_MODE},
					{name: "test", kind: JestFnTypeTest, mode: JEST_IMPORT_MODE},
					{name: "expect", kind: JestFnTypeExpect, mode: JEST_IMPORT_MODE},
					{},
					{},
				},
			},
			{
				name:   "escaped @jest/globals specifier",
				source: `import { test as spec } from '\x40jest/globals'; spec("a", () => {});`,
				want: []struct {
					name string
					kind JestFnType
					mode JestImportMode
				}{
					{name: "test", kind: JestFnTypeTest, mode: JEST_IMPORT_MODE},
				},
			},
			{
				name:   "destructured CommonJS require",
				source: `const { describe: suite, expect: check, ['it']: run } = require('@jest/globals'); suite("s", () => { run("t", () => { check(1).toBe(1); other(); }); });`,
				want: []struct {
					name string
					kind JestFnType
					mode JestImportMode
				}{
					{}, // require('@jest/globals')
					{name: "describe", kind: JestFnTypeDescribe, mode: JEST_IMPORT_MODE},
					{name: "it", kind: JestFnTypeTest, mode: JEST_IMPORT_MODE},
					{name: "expect", kind: JestFnTypeExpect, mode: JEST_IMPORT_MODE},
					{},
					{},
				},
			},
			{
				name:   "escaped require specifier",
				source: `const { expect: check } = require('\u0040jest/globals'); check(1).toBe(1);`,
				want: []struct {
					name string
					kind JestFnType
					mode JestImportMode
				}{
					{}, // require('\u0040jest/globals')
					{name: "expect", kind: JestFnTypeExpect, mode: JEST_IMPORT_MODE},
					{},
				},
			},
			{
				name:   "local shadow of imported alias",
				source: `import { expect as check } from '@jest/globals'; function f() { const check = (x: any) => ({ toBe(_: any) {} }); check(1).toBe(1); }`,
				want: []struct {
					name string
					kind JestFnType
					mode JestImportMode
				}{
					{},
					{},
				},
			},
			{
				name:   "globalThis.expect default vs imported alias",
				source: `globalThis.expect(1).toBe(1);`,
				want: []struct {
					name string
					kind JestFnType
					mode JestImportMode
				}{
					{},
					{},
				},
			},
			{
				name:   "type-only @jest/globals import does not bind runtime alias",
				source: `import type { expect as check } from '@jest/globals'; check(1).toBe(1);`,
				want: []struct {
					name string
					kind JestFnType
					mode JestImportMode
				}{
					{},
					{},
				},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				sf, refs := buildBoundJestFixture(tc.source)
				analysis := GetJestCallAnalysis(rule.RuleContext{
					SourceFile: sf,
					Refs:       refs,
				}.WithFileCache(rule.NewFileCache()))
				calls := jestAnalysisCalls(sf)
				if len(calls) != len(tc.want) {
					t.Fatalf("got %d calls, want %d", len(calls), len(tc.want))
				}
				for i, call := range calls {
					parsed := analysis.ParseFnCall(call)
					var gotName string
					var gotKind JestFnType
					var gotMode JestImportMode
					if parsed != nil {
						gotName = parsed.Name
						gotKind = parsed.Kind
						gotMode = parsed.Head.Type
					}
					if gotName != tc.want[i].name || gotKind != tc.want[i].kind || gotMode != tc.want[i].mode {
						t.Errorf("call %d = (%q, %q, %q), want (%q, %q, %q)",
							i, gotName, gotKind, gotMode, tc.want[i].name, tc.want[i].kind, tc.want[i].mode)
					}
				}
			})
		}
	})

	t.Run("cold non-Jest calls allocate zero bytes under default settings", func(t *testing.T) {
		sf, refs := buildBoundJestFixture(`helper(1); console.log(obj.nested.method(2)); globalThis.expect(3); /a/.test("a");`)
		calls := jestAnalysisCalls(sf)
		cold := [2]*JestCallAnalysis{
			GetJestCallAnalysis(rule.RuleContext{SourceFile: sf, Refs: refs}),
			GetJestCallAnalysis(rule.RuleContext{SourceFile: sf, Refs: refs}),
		}
		idx := 0
		allocs := testing.AllocsPerRun(1, func() {
			analysis := cold[idx]
			idx++
			for _, call := range calls {
				res := analysis.parseJestFnCallWithReason(call)
				if res.parsed != nil || res.reason != "" {
					t.Fatal("unexpected Jest parse")
				}
			}
		})
		if allocs != 0 {
			t.Fatalf("cold parseJestFnCallWithReason allocated %.0f times on non-Jest calls, want 0", allocs)
		}
	})
}

func TestMayContainJestCallAndBlock(t *testing.T) {
	parse := func(code string) *ast.SourceFile {
		return parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/candidate.ts",
			PathKey:  "/candidate.ts",
		}, code, core.ScriptKindTS)
	}

	aliasSettings := map[string]interface{}{
		"jest": map[string]interface{}{
			"globalAliases": map[string]interface{}{
				"describe": []interface{}{"context"},
				"expect":   []interface{}{"check"},
			},
		},
	}

	cases := []struct {
		name      string
		sf        *ast.SourceFile
		settings  map[string]interface{}
		wantCall  bool
		wantBlock bool
	}{
		{name: "nil source file", sf: nil, wantCall: true, wantBlock: true},
		{name: "plain non-test module", sf: parse(`export const add = (a: number, b: number) => a + b;`), wantCall: false, wantBlock: false},
		{name: "only expect global", sf: parse(`export const ok = () => expect(1).toBe(1);`), wantCall: true, wantBlock: false},
		{name: "test global", sf: parse(`test("works", () => {});`), wantCall: true, wantBlock: true},
		{name: "describe global", sf: parse(`describe("suite", () => {});`), wantCall: true, wantBlock: true},
		{name: "block alias configured", sf: parse(`context("suite", () => {});`), settings: aliasSettings, wantCall: true, wantBlock: true},
		{name: "expect alias configured only", sf: parse(`check(1).toBe(1);`), settings: aliasSettings, wantCall: true, wantBlock: false},
		{name: "alias unconfigured", sf: parse(`context("suite", () => {});`), wantCall: false, wantBlock: false},
		{name: "@jest/globals specifier", sf: parse(`import { test as spec } from '@jest/globals'; spec("a", () => {});`), wantCall: true, wantBlock: true},
		{name: "escaped @jest/globals specifier", sf: parse(`const g = require('\x40jest/globals');`), wantCall: true, wantBlock: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := rule.RuleContext{SourceFile: tc.sf, Settings: tc.settings}.WithFileCache(rule.NewFileCache())
			if got := MayContainJestCall(ctx); got != tc.wantCall {
				t.Errorf("MayContainJestCall = %v, want %v", got, tc.wantCall)
			}
			if got := MayContainJestBlock(ctx); got != tc.wantBlock {
				t.Errorf("MayContainJestBlock = %v, want %v", got, tc.wantBlock)
			}
		})
	}

	t.Run("separate RuleEnvironment instances isolate cached globalAliases", func(t *testing.T) {
		sfContext := parse(`context("group", () => {});`)
		sfSuite := parse(`suite("group", () => {});`)
		envWithContext := &rule.RuleEnvironment{Settings: aliasSettings}
		envWithSuite := &rule.RuleEnvironment{
			Settings: map[string]interface{}{
				"jest": map[string]interface{}{
					"globalAliases": map[string]interface{}{
						"describe": []interface{}{"suite"},
					},
				},
			},
		}

		ctxContext := rule.RuleContext{
			SourceFile: sfContext,
			Settings:   envWithContext.Settings,
		}.WithFileCache(rule.NewFileCacheWithEnvironment("/", envWithContext))
		ctxSuiteOnContextFile := rule.RuleContext{
			SourceFile: sfContext,
			Settings:   envWithSuite.Settings,
		}.WithFileCache(rule.NewFileCacheWithEnvironment("/", envWithSuite))
		ctxSuiteOnSuiteFile := rule.RuleContext{
			SourceFile: sfSuite,
			Settings:   envWithSuite.Settings,
		}.WithFileCache(rule.NewFileCacheWithEnvironment("/", envWithSuite))

		if !MayContainJestCall(ctxContext) || !MayContainJestBlock(ctxContext) {
			t.Fatal("expected envWithContext to detect `context` alias")
		}
		if MayContainJestCall(ctxSuiteOnContextFile) || MayContainJestBlock(ctxSuiteOnContextFile) {
			t.Fatal("expected envWithSuite not to match `context` alias")
		}
		if !MayContainJestCall(ctxSuiteOnSuiteFile) || !MayContainJestBlock(ctxSuiteOnSuiteFile) {
			t.Fatal("expected envWithSuite to detect `suite` alias")
		}
		// Repeat lookup with the same environment reuses the cached index.
		if !MayContainJestCall(ctxContext) || !MayContainJestBlock(ctxContext) {
			t.Fatal("expected cached envWithContext lookup to keep detecting `context` alias")
		}
	})
}

// GlobalJestAliasIndexMapPointerForTest returns the map pointer of the
// alias-to-canonical map resolved for ctx.
func GlobalJestAliasIndexMapPointerForTest(ctx rule.RuleContext) uintptr {
	return reflect.ValueOf(globalJestAliasIndexForContext(ctx).aliasToCanon).Pointer()
}

// JestCallAnalysisFastRejectStateForTest returns analysis's globalAliases map
// pointer and whether the lazy @jest/globals module check has run.
func JestCallAnalysisFastRejectStateForTest(analysis *JestCallAnalysis) (globalAliasesPtr uintptr, fastRejectOK bool) {
	return reflect.ValueOf(analysis.globalAliases).Pointer(), analysis.fastRejectOK
}

func TestJestCallAnalysisReusesCachedGlobalAliasIndex(t *testing.T) {
	settings := map[string]interface{}{
		"jest": map[string]interface{}{
			"globalAliases": map[string]interface{}{
				"describe": []interface{}{"context"},
			},
		},
	}

	t.Run("MayContainJestBlock then GetJestCallAnalysis and ParseFnCall share cached map", func(t *testing.T) {
		sf, refs := buildBoundJestFixture(`export const n = 1; context("a", () => {});`)
		env := &rule.RuleEnvironment{Settings: settings}
		ctx := rule.RuleContext{
			SourceFile: sf,
			Settings:   env.Settings,
			Refs:       refs,
		}.WithFileCache(rule.NewFileCacheWithEnvironment("/", env))

		if !MayContainJestBlock(ctx) {
			t.Fatal("expected MayContainJestBlock to detect configured alias `context`")
		}
		cachedPtr := reflect.ValueOf(globalJestAliasIndexForContext(ctx).aliasToCanon).Pointer()
		if cachedPtr == 0 {
			t.Fatal("expected non-nil cached alias map")
		}

		analysis := GetJestCallAnalysis(ctx)
		if analysis.fastRejectOK {
			t.Fatal("expected @jest/globals fast-reject check to remain lazy after GetJestCallAnalysis")
		}
		if got := reflect.ValueOf(analysis.globalAliases).Pointer(); got != cachedPtr {
			t.Fatalf("GetJestCallAnalysis alias map pointer = %#x, want cached %#x", got, cachedPtr)
		}

		call := jestAnalysisCallWithEntries(t, sf, "context")
		parsed := analysis.ParseFnCall(call)
		if parsed == nil || parsed.Kind != JestFnTypeDescribe || parsed.Name != "describe" {
			t.Fatalf("ParseFnCall(context) = %#v, want describe", parsed)
		}
		if !analysis.fastRejectOK {
			t.Fatal("expected fastRejectOK to be true after ParseFnCall")
		}
		if analysis.hasJestGlobals {
			t.Fatal("expected hasJestGlobals to be false without @jest/globals")
		}
		if got := reflect.ValueOf(analysis.globalAliases).Pointer(); got != cachedPtr {
			t.Fatalf("post-ParseFnCall alias map pointer = %#x, want cached %#x", got, cachedPtr)
		}
	})

	t.Run("GetJestCallAnalysis populates cache reused by MayContainJestBlock", func(t *testing.T) {
		sf, refs := buildBoundJestFixture(`export const n = 1; context("a", () => {});`)
		env := &rule.RuleEnvironment{Settings: settings}
		ctx := rule.RuleContext{
			SourceFile: sf,
			Settings:   env.Settings,
			Refs:       refs,
		}.WithFileCache(rule.NewFileCacheWithEnvironment("/", env))

		analysis := GetJestCallAnalysis(ctx)
		analysisPtr := reflect.ValueOf(analysis.globalAliases).Pointer()
		if analysisPtr == 0 {
			t.Fatal("expected non-nil globalAliases map on analysis")
		}
		if !MayContainJestBlock(ctx) {
			t.Fatal("expected MayContainJestBlock to detect configured alias `context`")
		}
		if cachedPtr := reflect.ValueOf(globalJestAliasIndexForContext(ctx).aliasToCanon).Pointer(); cachedPtr != analysisPtr {
			t.Fatalf("MayContainJestBlock alias map pointer = %#x, want analysis %#x", cachedPtr, analysisPtr)
		}
	})

	t.Run("cold non-Jest calls with globalAliases do not rebuild alias index in ensureFastRejectState", func(t *testing.T) {
		sf, refs := buildBoundJestFixture(`helper(1); console.log(obj.nested.method(2));`)
		calls := jestAnalysisCalls(sf)
		env := &rule.RuleEnvironment{Settings: settings}
		var cold [2]*JestCallAnalysis
		var cachedPtrs [2]uintptr
		for i := range cold {
			ctx := rule.RuleContext{
				SourceFile: sf,
				Settings:   env.Settings,
				Refs:       refs,
			}.WithFileCache(rule.NewFileCacheWithEnvironment("/", env))
			if MayContainJestBlock(ctx) {
				t.Fatal("expected MayContainJestBlock to be false for non-Jest file")
			}
			cachedPtrs[i] = reflect.ValueOf(globalJestAliasIndexForContext(ctx).aliasToCanon).Pointer()
			if cachedPtrs[i] == 0 {
				t.Fatal("expected non-nil cached alias map")
			}
			cold[i] = GetJestCallAnalysis(ctx)
			if cold[i].fastRejectOK {
				t.Fatal("expected fastRejectOK to be false before first parse")
			}
			if got := reflect.ValueOf(cold[i].globalAliases).Pointer(); got != cachedPtrs[i] {
				t.Fatalf("GetJestCallAnalysis[%d] alias map pointer = %#x, want cached %#x", i, got, cachedPtrs[i])
			}
		}

		// testing.AllocsPerRun(1, fn) runs one warmup iteration plus one measured
		// iteration; using a fresh cold analysis per iteration ensures the
		// measured run executes ensureFastRejectState on a cold analysis.
		idx := 0
		allocs := testing.AllocsPerRun(1, func() {
			analysis := cold[idx]
			idx++
			for _, call := range calls {
				res := analysis.parseJestFnCallWithReason(call)
				if res.parsed != nil || res.reason != "" {
					t.Fatal("unexpected Jest parse")
				}
			}
		})
		if allocs != 0 {
			t.Fatalf("cold parseJestFnCallWithReason with configured globalAliases allocated %.0f times, want 0", allocs)
		}
		for i, analysis := range cold {
			if !analysis.fastRejectOK {
				t.Fatalf("cold[%d].fastRejectOK = false, want true", i)
			}
			if got := reflect.ValueOf(analysis.globalAliases).Pointer(); got != cachedPtrs[i] {
				t.Fatalf("cold[%d] post-fast-reject alias map pointer = %#x, want cached %#x", i, got, cachedPtrs[i])
			}
		}
	})
}
