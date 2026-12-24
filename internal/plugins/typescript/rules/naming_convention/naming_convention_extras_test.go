package naming_convention

import (
	"fmt"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/linter"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func TestNamingConventionOptionsSliceCacheZeroAlloc(t *testing.T) {
	ctx := (rule.RuleContext{}).WithFileCache(&rule.FileCache{Options: &rule.OptionCache{}})
	singleOpts := []any{
		map[string]any{
			"selector": "variable",
			"format":   []any{"camelCase"},
			"custom": map[string]any{
				"regex": "^(?!legacy_).*$",
				"match": true,
			},
		},
	}
	multiOpts := []any{
		map[string]any{
			"selector": "default",
			"format":   []any{"camelCase"},
		},
		map[string]any{
			"selector": "variable",
			"format":   []any{"camelCase", "UPPER_CASE"},
		},
		map[string]any{
			"selector": "typeLike",
			"format":   []any{"PascalCase"},
		},
	}

	first := getParsedNamingOptions(ctx, singleOpts)
	second := getParsedNamingOptions(ctx, singleOpts)
	if first == nil || first != second {
		t.Fatal("same immutable option slice should reuse parsedNamingOptions")
	}
	otherCtx := (rule.RuleContext{}).WithFileCache(&rule.FileCache{Options: &rule.OptionCache{}})
	if getParsedNamingOptions(otherCtx, singleOpts) == first {
		t.Fatal("different OptionCaches must not share parsedNamingOptions")
	}
	if allocs := testing.AllocsPerRun(100, func() {
		if getParsedNamingOptions(ctx, singleOpts) != first {
			t.Fatal("expected cached parsedNamingOptions")
		}
	}); allocs != 0 {
		t.Fatalf("expected 0 B / 0 allocs on warm single-option naming-convention lookup, got %v", allocs)
	}

	multiFirst := getParsedNamingOptions(ctx, multiOpts)
	if multiFirst == nil || getParsedNamingOptions(ctx, multiOpts) != multiFirst {
		t.Fatal("variadic option slice should reuse parsedNamingOptions")
	}
	if allocs := testing.AllocsPerRun(100, func() {
		if getParsedNamingOptions(ctx, multiOpts) != multiFirst {
			t.Fatal("expected cached multi-option parsedNamingOptions")
		}
	}); allocs != 0 {
		t.Fatalf("expected 0 B / 0 allocs on warm multi-option naming-convention lookup, got %v", allocs)
	}

	defaultFirst := getParsedNamingOptions(ctx, nil)
	if allocs := testing.AllocsPerRun(100, func() {
		if getParsedNamingOptions(ctx, nil) != defaultFirst {
			t.Fatal("expected singleton default parsedNamingOptions")
		}
	}); allocs != 0 {
		t.Fatalf("expected 0 B / 0 allocs on default naming-convention lookup, got %v", allocs)
	}
}

func BenchmarkNamingConventionOptionsReuse(b *testing.B) {
	ctx := (rule.RuleContext{}).WithFileCache(&rule.FileCache{Options: &rule.OptionCache{}})
	singleOpts := []any{
		map[string]any{
			"selector": "variable",
			"format":   []any{"camelCase"},
			"filter": map[string]any{
				"regex": "^[a-zA-Z0-9]+$",
				"match": true,
			},
			"custom": map[string]any{
				"regex": "^(?!deprecated).*$",
				"match": true,
			},
		},
	}
	multiOpts := []any{
		map[string]any{
			"selector": "default",
			"format":   []any{"camelCase"},
		},
		map[string]any{
			"selector": "variable",
			"format":   []any{"camelCase", "UPPER_CASE"},
		},
		map[string]any{
			"selector": "typeLike",
			"format":   []any{"PascalCase"},
		},
	}
	_ = getParsedNamingOptions(ctx, singleOpts)
	_ = getParsedNamingOptions(ctx, multiOpts)

	b.Run("one", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if getParsedNamingOptions(ctx, singleOpts) == nil {
				b.Fatal("nil options")
			}
		}
	})

	b.Run("multi", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if getParsedNamingOptions(ctx, multiOpts) == nil {
				b.Fatal("nil options")
			}
		}
	})

	b.Run("parallel", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				if getParsedNamingOptions(ctx, multiOpts) == nil {
					b.Fatal("nil options")
				}
			}
		})
	})
}

func prepareNamingConventionLintPlan(tb testing.TB, fileName string, code string, options []any) *linter.LintPlan {
	tb.Helper()
	root := fixtures.GetRootDir()
	filePath := tspath.ResolvePath(root.Dir, fileName)
	fs := hostfs.NewOverlayVFS(root.FS, map[string]string{filePath: code})
	host := hostfs.CreateCompilerHost(root.Dir, fs)
	program, err := hostfs.CreateProgram(true, fs, root.Dir, "tsconfig.json", host)
	if err != nil {
		tb.Fatal(err)
	}
	sourceFile := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
	if sourceFile == nil {
		tb.Fatalf("source file %q not loaded", filePath)
	}
	programs := []*lintprogram.Program{lintprogram.NewFromCompiler(program)}
	lintPlan, err := linter.PrepareLintPlan(linter.PrepareLintPlanOptions{
		Programs:         programs,
		TargetsByProgram: [][]string{{sourceFile.FileName().AsString()}},
		SingleThreaded:   true,
		GetRulesForFile: func(_ *ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:     NamingConventionRule.Name,
				Severity: rule.SeverityError,
				Run: func(ctx rule.RuleContext) rule.RuleListeners {
					return NamingConventionRule.Run(ctx, options)
				},
			}}
		},
	})
	if err != nil {
		tb.Fatal(err)
	}
	return lintPlan
}

func buildNamingConventionBenchFixture(blocks int) string {
	var sb strings.Builder
	for i := range blocks {
		fmt.Fprintf(&sb, `export interface ServiceConfig%d {
  endpointUrl: string;
  retryCount: number;
  isEnabled: boolean;
  onComplete: () => void;
  fetchData(requestId: string): void;
}
export type ResponsePayload%d<TData> = {
  statusCode: number;
  responseBody: TData;
};
export enum StatusCode%d {
  ok = 200,
  notFound = 404,
}
export class DataService%d {
  private readonly _serviceName = "svc";
  public static maxRetries = 3;
  public currentCount = 0;
  get activeState(): boolean { return true; }
  public loadItems(batchSize: number, filterKey: string) {
    const maxItems = batchSize * 2;
    const localResult = { itemName: filterKey, totalCount: maxItems, formatValue() { return maxItems; } };
    let cursorIndex = 0;
    for (const entryValue of [localResult]) {
      cursorIndex += entryValue.totalCount;
    }
    return cursorIndex;
  }
}
export function processBatch%d(inputValues: number[], fallbackValue: number): number {
  const N = inputValues.length;
  const computedSum = N + fallbackValue;
  return computedSum;
}
`, i, i, i, i, i)
	}
	return sb.String()
}

func buildNamingConventionTypesBenchFixture(blocks int) string {
	var sb strings.Builder
	for i := range blocks {
		fmt.Fprintf(&sb, `export function handleTyped%d(bool_ready: boolean, str_label: string, num_count: number, arr_items: number[], fn_done: () => void) {
  const bool_flag: boolean | null = bool_ready;
  const str_title: string | undefined = str_label;
  const num_total: number | null = num_count;
  const arr_values: readonly number[] | undefined = arr_items;
  const fn_callback: (() => void) | null = fn_done;
  let fn_mutable: () => void = fn_done;
  const maybeNull = null;
  const maybeUndef = undefined;
  return [bool_flag, str_title, num_total, arr_values, fn_callback, fn_mutable, maybeNull, maybeUndef];
}
`, i)
	}
	return sb.String()
}

func runNamingConventionBenchmark(b *testing.B, fileName string, code string, options []any, wantDiagnostics int) {
	b.Helper()
	lintPlan := prepareNamingConventionLintPlan(b, fileName, code, options)
	gotDiagnostics := 0
	if _, err := linter.RunLinter(linter.RunLinterOptions{
		SingleThreaded: true,
		LintPlan:       lintPlan,
		Consumer: rule.DiagnosticConsumer{
			Demand: rule.EditDemandNone,
			Report: func(_ rule.RuleDiagnostic) { gotDiagnostics++ },
		},
	}); err != nil {
		b.Fatal(err)
	}
	if gotDiagnostics != wantDiagnostics {
		b.Fatalf("warmup reported %d diagnostics, want %d", gotDiagnostics, wantDiagnostics)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := linter.RunLinter(linter.RunLinterOptions{
			SingleThreaded: true,
			LintPlan:       lintPlan,
			Consumer: rule.DiagnosticConsumer{
				Demand: rule.EditDemandNone,
				Report: func(_ rule.RuleDiagnostic) {},
			},
		}); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkNamingConventionRule(b *testing.B) {
	code := buildNamingConventionBenchFixture(40)

	b.Run("DefaultConfig", func(b *testing.B) {
		runNamingConventionBenchmark(b, "bench_default.ts", code, nil, 0)
	})

	richOptions := []any{
		map[string]any{"selector": "default", "format": []any{"strictCamelCase"}, "leadingUnderscore": "allow", "trailingUnderscore": "allow"},
		map[string]any{"selector": "import", "format": []any{"camelCase", "PascalCase"}},
		map[string]any{"selector": "variable", "format": []any{"strictCamelCase", "UPPER_CASE"}},
		map[string]any{"selector": "variable", "modifiers": []any{"const"}, "format": []any{"strictCamelCase", "UPPER_CASE"}},
		map[string]any{"selector": "variable", "modifiers": []any{"const", "global"}, "format": []any{"UPPER_CASE", "strictCamelCase"}},
		map[string]any{"selector": "function", "format": []any{"strictCamelCase"}},
		map[string]any{"selector": "parameter", "format": []any{"strictCamelCase"}, "leadingUnderscore": "allow"},
		map[string]any{"selector": "classProperty", "format": []any{"strictCamelCase"}},
		map[string]any{"selector": "classProperty", "modifiers": []any{"private"}, "leadingUnderscore": "require", "format": []any{"strictCamelCase"}},
		map[string]any{"selector": "classProperty", "modifiers": []any{"static"}, "format": []any{"UPPER_CASE", "strictCamelCase"}},
		map[string]any{"selector": "objectLiteralProperty", "format": []any{"strictCamelCase"}},
		map[string]any{"selector": "typeProperty", "format": []any{"strictCamelCase"}},
		map[string]any{"selector": "classMethod", "format": []any{"strictCamelCase"}},
		map[string]any{"selector": "objectLiteralMethod", "format": []any{"strictCamelCase"}},
		map[string]any{"selector": "typeMethod", "format": []any{"strictCamelCase"}},
		map[string]any{"selector": "accessor", "format": []any{"strictCamelCase"}},
		map[string]any{"selector": "enumMember", "format": []any{"strictCamelCase", "UPPER_CASE"}},
		map[string]any{"selector": "typeLike", "format": []any{"StrictPascalCase"}},
		map[string]any{"selector": "interface", "format": []any{"StrictPascalCase"}},
		map[string]any{"selector": "typeParameter", "format": []any{"StrictPascalCase"}, "prefix": []any{"T"}},
		map[string]any{"selector": []any{"function", "variable"}, "filter": map[string]any{"regex": "^N$", "match": true}, "format": nil},
	}
	b.Run("RichMultiSelectorConfig", func(b *testing.B) {
		runNamingConventionBenchmark(b, "bench_rich.ts", code, richOptions, 0)
	})

	narrowOptions := []any{
		map[string]any{"selector": []any{"variable", "function"}, "format": []any{"camelCase"}},
		map[string]any{"selector": []any{"function", "variable"}, "filter": map[string]any{"regex": "^N$", "match": true}, "format": nil},
	}
	b.Run("NarrowSelectorConfig", func(b *testing.B) {
		runNamingConventionBenchmark(b, "bench_narrow.ts", code, narrowOptions, 0)
	})

	typedCode := buildNamingConventionTypesBenchFixture(40)
	typedOptions := []any{
		map[string]any{"selector": []any{"variable", "parameter"}, "types": []any{"boolean"}, "prefix": []any{"bool_"}, "format": []any{"snake_case"}},
		map[string]any{"selector": []any{"variable", "parameter"}, "types": []any{"string"}, "prefix": []any{"str_"}, "format": []any{"snake_case"}},
		map[string]any{"selector": []any{"variable", "parameter"}, "types": []any{"number"}, "prefix": []any{"num_"}, "format": []any{"snake_case"}},
		map[string]any{"selector": []any{"variable", "parameter"}, "modifiers": []any{"const"}, "types": []any{"function"}, "prefix": []any{"fn_"}, "format": []any{"snake_case"}},
		map[string]any{"selector": []any{"variable", "parameter"}, "types": []any{"function"}, "prefix": []any{"fn_"}, "format": []any{"snake_case"}},
		map[string]any{"selector": []any{"variable", "parameter"}, "types": []any{"array"}, "prefix": []any{"arr_"}, "format": []any{"snake_case"}},
		map[string]any{"selector": []any{"variable", "parameter"}, "format": []any{"camelCase"}},
	}
	b.Run("TypesMultiSelectorConfig", func(b *testing.B) {
		runNamingConventionBenchmark(b, "bench_typed.ts", typedCode, typedOptions, 0)
	})
}

func BenchmarkCheckFormat(b *testing.B) {
	names := []string{
		"camelCaseName", "strictCamelCaseIdentifier", "PascalCaseType",
		"StrictPascalCaseService", "snake_case_name", "UPPER_CASE_CONST",
		"myID", "N", "_leading", "bad__snake",
	}
	formats := []struct {
		name        string
		f           predefinedFormat
		wantMatches int
	}{
		{"camelCase", formatCamelCase, 3},
		{"strictCamelCase", formatStrictCamelCase, 2},
		{"PascalCase", formatPascalCase, 3},
		{"StrictPascalCase", formatStrictPascalCase, 3},
		{"snake_case", formatSnakeCase, 1},
		{"UPPER_CASE", formatUpperCase, 2},
	}
	for _, tc := range formats {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				matches := 0
				for _, n := range names {
					if checkFormat(n, tc.f) {
						matches++
					}
				}
				if matches != tc.wantMatches {
					b.Fatalf("got %d matches, want %d", matches, tc.wantMatches)
				}
			}
		})
	}
}

func TestNamingConventionSelectorOrderingRegressions(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NamingConventionRule, []rule_tester.ValidTestCase{
		// Issue #2784: filter option beats plain option even when selectors are
		// listed in different orders across array options.
		{
			Code: `export function count(items: number[]): number { const N = items.length; return N; }`,
			Options: []any{
				map[string]any{"selector": []any{"variable", "function"}, "format": []any{"camelCase"}},
				map[string]any{"selector": []any{"function", "variable"}, "filter": map[string]any{"regex": "^N$", "match": true}, "format": nil},
			},
		},
		{
			Code: `export function N() {} const N2 = 1;`,
			Options: []any{
				map[string]any{"selector": []any{"variable", "function"}, "format": []any{"camelCase"}},
				map[string]any{"selector": []any{"function", "variable"}, "filter": map[string]any{"regex": "^N2?$", "match": true}, "format": nil},
			},
		},
		// Separate individual selector between plain and modifier-weighted options.
		{
			Code: `const MY_CONST = 1; let myVar = 2; function myFn() {}`,
			Options: []any{
				map[string]any{"selector": "variable", "format": []any{"camelCase"}},
				map[string]any{"selector": "function", "format": []any{"camelCase"}},
				map[string]any{"selector": "variable", "modifiers": []any{"const"}, "format": []any{"UPPER_CASE"}},
			},
		},
		// Multi-modifier weight beats single-modifier option across intervening selector.
		{
			Code: `export const MAX_SIZE = 10; const localVal = 1; function helperFn() {}`,
			Options: []any{
				map[string]any{"selector": "variable", "modifiers": []any{"const"}, "format": []any{"camelCase"}},
				map[string]any{"selector": "function", "format": []any{"camelCase"}},
				map[string]any{"selector": "variable", "modifiers": []any{"const", "exported"}, "format": []any{"UPPER_CASE"}},
			},
		},
		// Types-weighted option beats plain option across intervening selector.
		{
			Code: `const isReady = true; const myVal = 1; function myFn() {}`,
			Options: []any{
				map[string]any{"selector": "variable", "format": []any{"camelCase"}},
				map[string]any{"selector": "function", "format": []any{"camelCase"}},
				map[string]any{"selector": "variable", "types": []any{"boolean"}, "format": []any{"PascalCase"}, "prefix": []any{"is"}},
			},
		},
		// Interleaved method and property meta selectors with filter.
		{
			Code: `class C { N() {} myMethod() {} } const obj = { N: 1, myProp: 2 };`,
			Options: []any{
				map[string]any{"selector": []any{"method", "property"}, "format": []any{"camelCase"}},
				map[string]any{"selector": []any{"property", "method"}, "filter": map[string]any{"regex": "^N$", "match": true}, "format": nil},
			},
		},
		// Stability: equal selector and equal modifierWeight preserves original option order.
		{
			Code: `const Foo = 1; function myFn() {}`,
			Options: []any{
				map[string]any{"selector": "variable", "format": []any{"PascalCase"}},
				map[string]any{"selector": "function", "format": []any{"camelCase"}},
				map[string]any{"selector": "variable", "format": []any{"camelCase"}},
			},
		},
		// Multi-selector with types: modifierWeight includes types for all expanded
		// selectors, while runtime type checks are skipped on selectors that do not
		// support types (matching upstream normalizeOption + isCorrectType).
		{
			Code: `const IsActive = true; const myCount = 1; function MyFn() {}`,
			Options: []any{
				map[string]any{"selector": "variable", "format": []any{"camelCase"}},
				map[string]any{"selector": "function", "format": []any{"camelCase"}},
				map[string]any{"selector": []any{"variable", "function"}, "types": []any{"boolean"}, "format": []any{"PascalCase"}},
			},
		},
		{
			Code: `class Service { Flag: boolean = true; count: number = 1; DoWork() {} }`,
			Options: []any{
				map[string]any{"selector": "memberLike", "format": []any{"camelCase"}},
				map[string]any{"selector": []any{"memberLike", "variable"}, "types": []any{"boolean"}, "format": []any{"PascalCase"}},
			},
		},
		// Multi-selector with empty `types: []`: skipped for type-supporting `variable`
		// (falling through to camelCase), while applied to non-type-supporting `function`.
		{
			Code: `const value = true; function MyFn() {}`,
			Options: []any{
				map[string]any{"selector": []any{"variable", "function"}, "types": []any{}, "format": []any{"PascalCase"}},
				map[string]any{"selector": []any{"variable", "function"}, "format": []any{"camelCase"}},
			},
		},
		// Documented difference from upstream: accessor takes precedence over memberLike
		// regardless of config order.
		{
			Code: `class Box { get MyVal() { return 1; } accessor MyAuto = 1; myProp = 1; }`,
			Options: []any{
				map[string]any{"selector": "memberLike", "format": []any{"camelCase"}},
				map[string]any{"selector": "accessor", "format": []any{"PascalCase"}},
			},
		},
		{
			Code: `class Box { get MyVal() { return 1; } accessor MyAuto = 1; myProp = 1; }`,
			Options: []any{
				map[string]any{"selector": "accessor", "format": []any{"PascalCase"}},
				map[string]any{"selector": "memberLike", "format": []any{"camelCase"}},
			},
		},
		// Object rest bindings are not destructured shorthand properties.
		{
			Code: `const { BAD_SHORTHAND, ...goodRest } = { BAD_SHORTHAND: 1, x: 2 }; function fn({ ALSO_SHORTHAND, ...paramRest }: { ALSO_SHORTHAND: number; y: number }) { return [ALSO_SHORTHAND, paramRest]; }`,
			Options: []any{
				map[string]any{"selector": []any{"variable", "parameter", "function"}, "format": []any{"camelCase"}},
				map[string]any{"selector": []any{"variable", "parameter"}, "modifiers": []any{"destructured"}, "format": nil},
			},
		},
		// Enum members do not receive implicit `public` (only `requiresQuotes`), and
		// unsupported modifiers on other selectors (e.g. `readonly` on typeMethod,
		// `exported` on parameters/members) never falsely match.
		{
			Code: `enum Status { ready }`,
			Options: []any{
				map[string]any{"selector": []any{"memberLike", "variable"}, "modifiers": []any{"public"}, "types": []any{"boolean"}, "format": []any{"PascalCase"}},
			},
		},
		{
			Code: `interface I { readonly myMethod: () => void; }`,
			Options: []any{
				map[string]any{"selector": "memberLike", "modifiers": []any{"readonly"}, "format": []any{"UPPER_CASE"}},
			},
		},
		{
			Code: `const shared = 1; export { shared }; function fn(shared: number) { const obj = { shared: 1 }; return [shared, obj]; }`,
			Options: []any{
				map[string]any{"selector": "default", "modifiers": []any{"exported"}, "format": []any{"camelCase"}},
				map[string]any{"selector": []any{"parameter", "objectLiteralProperty"}, "modifiers": []any{"exported"}, "format": []any{"UPPER_CASE"}},
			},
		},
		// Top-level `export { ... }` applies to hoisted `var` and scope-less
		// control-flow `function` declarations.
		{
			Code: `if (true) var HOISTED = 1; if (true) function HOISTED_FN() {} export { HOISTED, HOISTED_FN };`,
			Options: []any{
				map[string]any{"selector": []any{"variable", "function"}, "format": []any{"camelCase"}},
				map[string]any{"selector": []any{"variable", "function"}, "modifiers": []any{"exported"}, "format": []any{"UPPER_CASE"}},
			},
		},
		// Named class expression inside a function, block, namespace, or
		// `for (const ...)` loop does not inherit `exported` from a top-level
		// re-export of the same name; named function expressions never inherit
		// `exported` via re-export either (FunctionExpressionNameScope).
		{
			Code: `const widget = 1; export { widget }; function f() { return class widget {}; } { const a = class widget {}; void a; } namespace N { const b = class widget {}; void b; } for (const x of [1]) { void (class widget {}); }`,
			Options: []any{
				map[string]any{"selector": "class", "modifiers": []any{"exported"}, "format": []any{"PascalCase"}},
			},
		},
		{
			Code: `const fn = function fn() {}; export { fn };`,
			Options: []any{
				map[string]any{"selector": "function", "modifiers": []any{"exported"}, "format": []any{"PascalCase"}},
			},
		},
		{
			Code: `export const widget = class widget {};`,
			Options: []any{
				map[string]any{"selector": "class", "modifiers": []any{"exported"}, "format": []any{"PascalCase"}},
			},
		},
		// Named class expression without a matching outer binding must not
		// inherit `exported`, and type-only exports (`export type { ... }` /
		// `export { type ... }`) must not mark value-only declarations `exported`.
		{
			Code: `const other = class widget {}; export { widget };`,
			Options: []any{
				map[string]any{"selector": "class", "modifiers": []any{"exported"}, "format": []any{"PascalCase"}},
			},
		},
		{
			Code: `const other = class widget {}; export default widget;`,
			Options: []any{
				map[string]any{"selector": "class", "modifiers": []any{"exported"}, "format": []any{"PascalCase"}},
			},
		},
		{
			Code: `const foo = 1; export type { foo };`,
			Options: []any{
				map[string]any{"selector": "variable", "modifiers": []any{"exported"}, "format": []any{"PascalCase"}},
			},
		},
		{
			Code: `const foo = 1; export { type foo };`,
			Options: []any{
				map[string]any{"selector": "variable", "modifiers": []any{"exported"}, "format": []any{"PascalCase"}},
			},
		},
		{
			Code: `function foo() {} export type { foo };`,
			Options: []any{
				map[string]any{"selector": "function", "modifiers": []any{"exported"}, "format": []any{"PascalCase"}},
			},
		},
		{
			Code: `const widget = class widget {}; export type { widget };`,
			Options: []any{
				map[string]any{"selector": "class", "modifiers": []any{"exported"}, "format": []any{"PascalCase"}},
			},
		},
		// Named function expressions are never marked `unused` (upstream skips
		// FunctionExpressionNameScope), and named class expressions resolve
		// `unused` against the nearest enclosing binding independently of `exported`.
		{
			Code: `const render = function render() {}; export { render };`,
			Options: []any{
				map[string]any{"selector": []any{"class", "function"}, "modifiers": []any{"unused"}, "leadingUnderscore": "require", "format": nil},
			},
		},
		{
			Code: `const render = function render() {}; export { render as renderFn };`,
			Options: []any{
				map[string]any{"selector": []any{"class", "function"}, "modifiers": []any{"unused"}, "leadingUnderscore": "require", "format": nil},
			},
		},
		{
			Code: `const render = function render() {};`,
			Options: []any{
				map[string]any{"selector": []any{"class", "function"}, "modifiers": []any{"unused"}, "leadingUnderscore": "require", "format": nil},
			},
		},
		{
			Code: `const widget = 1; export { widget }; export function make() { return class widget {}; }`,
			Options: []any{
				map[string]any{"selector": []any{"class", "function"}, "modifiers": []any{"unused"}, "leadingUnderscore": "require", "format": nil},
			},
		},
		{
			Code: `const widget = 1; void widget; export default (class widget {});`,
			Options: []any{
				map[string]any{"selector": []any{"class", "function"}, "modifiers": []any{"unused"}, "leadingUnderscore": "require", "format": nil},
			},
		},
		{
			Code: `export const widget = class widget {};`,
			Options: []any{
				map[string]any{"selector": []any{"class", "function"}, "modifiers": []any{"unused"}, "leadingUnderscore": "require", "format": nil},
			},
		},
		{
			Code: `export const other = class widget {};`,
			Options: []any{
				map[string]any{"selector": []any{"class", "function"}, "modifiers": []any{"unused"}, "leadingUnderscore": "require", "format": nil},
			},
		},
		{
			Code: `export const { widget } = { widget: 1 }; export function make() { return class widget {}; }`,
			Options: []any{
				map[string]any{"selector": []any{"class", "function"}, "modifiers": []any{"unused"}, "leadingUnderscore": "require", "format": nil},
			},
		},
		{
			Code: `export class widget { f = class widget {}; }`,
			Options: []any{
				map[string]any{"selector": []any{"class", "function"}, "modifiers": []any{"unused"}, "leadingUnderscore": "require", "format": nil},
			},
		},
		{
			Code: `export const fn = function widget() { return class widget {}; };`,
			Options: []any{
				map[string]any{"selector": []any{"class", "function"}, "modifiers": []any{"unused"}, "leadingUnderscore": "require", "format": nil},
			},
		},
		{
			Code: `export const obj = { set prop(widget: number) { const c = class widget {}; void c; } };`,
			Options: []any{
				map[string]any{"selector": []any{"class", "function"}, "modifiers": []any{"unused"}, "leadingUnderscore": "require", "format": nil},
			},
		},
		// Runtime reads clear `unused` on type-query / assignment-target controls,
		// and single-return `for...of` / `for...in` loops mark their loop binding used.
		{
			Code: `const Widget = class Widget {}; export type T = typeof Widget; new Widget();`,
			Options: []any{
				map[string]any{"selector": "class", "modifiers": []any{"unused"}, "leadingUnderscore": "require", "format": nil},
			},
		},
		{
			Code: `let Widget; Widget = class Widget {}; new Widget(); export {};`,
			Options: []any{
				map[string]any{"selector": "class", "modifiers": []any{"unused"}, "leadingUnderscore": "require", "format": nil},
			},
		},
		{
			Code: `export function make(xs: string[]) { for (const Widget of xs) return class Widget { static self = Widget; }; }`,
			Options: []any{
				map[string]any{"selector": "class", "modifiers": []any{"unused"}, "leadingUnderscore": "require", "format": nil},
			},
		},
		{
			Code: `export function make(xs: Record<string, number>) { for (const Widget in xs) return class Widget { static self = Widget; }; }`,
			Options: []any{
				map[string]any{"selector": "class", "modifiers": []any{"unused"}, "leadingUnderscore": "require", "format": nil},
			},
		},
		{
			Code: `export function make(xs: Record<string, number>) { let Widget; for (Widget in xs) return class Widget { static self = Widget; }; }`,
			Options: []any{
				map[string]any{"selector": "class", "modifiers": []any{"unused"}, "leadingUnderscore": "require", "format": nil},
			},
		},
		{
			Code: `export function make(xs: string[]) { for (const item of xs) return 1; }`,
			Options: []any{
				map[string]any{"selector": "variable", "modifiers": []any{"unused"}, "leadingUnderscore": "require", "format": nil},
			},
		},
		{
			Code: `var arguments: any; export function f() { return class arguments {}; }`,
			Options: []any{
				map[string]any{"selector": "class", "modifiers": []any{"unused"}, "leadingUnderscore": "require", "format": nil},
			},
		},
		{
			Code:            "/* exported scriptGlobal */\nconst scriptGlobal = 1;",
			LanguageOptions: rule.LanguageOptions{SourceType: "script"},
			Options: []any{
				map[string]any{"selector": "variable", "modifiers": []any{"unused"}, "leadingUnderscore": "require", "format": nil},
			},
		},
		// Classic JSX implicitly reads its factory and fragment factory bindings
		// (even when the only explicit reference is a type query or assignment).
		{
			FileName: "jsx-classic-typeof.tsx",
			TSConfig: "tsconfig.react.json",
			Code:     "const React = { createElement() {} };\nexport type Factory = typeof React.createElement;\nfunction View() { return null; }\nexport const el = <View />;",
			Options: []any{
				map[string]any{"selector": "variable", "modifiers": []any{"unused"}, "leadingUnderscore": "require", "format": nil},
			},
		},
		{
			FileName: "jsx-classic-assign.tsx",
			TSConfig: "tsconfig.react.json",
			Code:     "let React;\nReact = { createElement() {} };\nfunction View() { return null; }\nexport const el = <View />;",
			Options: []any{
				map[string]any{"selector": "variable", "modifiers": []any{"unused"}, "leadingUnderscore": "require", "format": nil},
			},
		},
		{
			FileName: "jsx-classic-pragma.tsx",
			TSConfig: "tsconfig.react.json",
			Code:     "/** @jsx h */\n/** @jsxFrag Frag */\nconst h = () => {};\nconst Frag = () => {};\nexport const el = <><div /></>;",
			Options: []any{
				map[string]any{"selector": "variable", "modifiers": []any{"unused"}, "leadingUnderscore": "require", "format": nil},
			},
		},
		{
			FileName: "jsx-classic-merged-type.tsx",
			TSConfig: "tsconfig.react.json",
			Code:     "interface React {}\nconst React = { createElement() {} };\nexport type T = React;\nexport const el = <div />;",
			Options: []any{
				map[string]any{"selector": "variable", "modifiers": []any{"unused"}, "leadingUnderscore": "require", "format": nil},
			},
		},
		// Merged type+value controls: exporting or reading the value clears `unused`,
		// and a standalone class declaration used as a type remains used.
		{
			Code: `export type Token = string; const Token = Symbol(); void Token;`,
			Options: []any{
				map[string]any{"selector": "variable", "modifiers": []any{"unused"}, "leadingUnderscore": "require", "format": nil},
			},
		},
		{
			Code: `export type Token = string; export const Token = Symbol();`,
			Options: []any{
				map[string]any{"selector": "variable", "modifiers": []any{"unused"}, "leadingUnderscore": "require", "format": nil},
			},
		},
		{
			Code: `interface Widget {} const Widget = class Widget {}; export type Public = Widget; new Widget();`,
			Options: []any{
				map[string]any{"selector": "class", "modifiers": []any{"unused"}, "leadingUnderscore": "require", "format": nil},
			},
		},
		{
			Code: `class Widget {} export type Public = Widget;`,
			Options: []any{
				map[string]any{"selector": "class", "modifiers": []any{"unused"}, "leadingUnderscore": "require", "format": nil},
			},
		},
		// On merged type+value bindings, the exported or referenced type half
		// itself must not be flagged as `unused` when only the value half is unused.
		{
			Code: `export type Token = string; const Token = Symbol();`,
			Options: []any{
				map[string]any{"selector": "typeAlias", "modifiers": []any{"unused"}, "leadingUnderscore": "require", "format": nil},
			},
		},
		{
			Code: `export interface Token {} const Token = Symbol();`,
			Options: []any{
				map[string]any{"selector": "interface", "modifiers": []any{"unused"}, "leadingUnderscore": "require", "format": nil},
			},
		},
		{
			Code: `interface Widget {} const Widget = class Widget {}; export type Public = Widget;`,
			Options: []any{
				map[string]any{"selector": "interface", "modifiers": []any{"unused"}, "leadingUnderscore": "require", "format": nil},
			},
		},
		{
			Code: `type Token = string; const Token = Symbol(); export type { Token };`,
			Options: []any{
				map[string]any{"selector": "typeAlias", "modifiers": []any{"unused"}, "leadingUnderscore": "require", "format": nil},
			},
		},
		// Multi-type types arrays combining primitive + non-primitive selectors
		// reuse cached per-category type matches across selectors on one identifier.
		{
			Code: `const prim_flag = true; const prim_str = "hi"; const fn_num = 1; const fn_cb = () => {}; const arr_list = [1]; const plainObj = {};`,
			Options: []any{
				map[string]any{"selector": "variable", "types": []any{"boolean", "string"}, "prefix": []any{"prim_"}, "format": []any{"snake_case"}},
				map[string]any{"selector": "variable", "types": []any{"number", "function"}, "prefix": []any{"fn_"}, "format": []any{"snake_case"}},
				map[string]any{"selector": "variable", "types": []any{"array"}, "prefix": []any{"arr_"}, "format": []any{"snake_case"}},
				map[string]any{"selector": "variable", "format": []any{"camelCase"}},
			},
		},
	}, []rule_tester.InvalidTestCase{
		// Issue #2784: non-matching names still hit the plain option.
		{
			Code: `export function Count(items: number[]): number { const M = items.length; return M; }`,
			Options: []any{
				map[string]any{"selector": []any{"variable", "function"}, "format": []any{"camelCase"}},
				map[string]any{"selector": []any{"function", "variable"}, "filter": map[string]any{"regex": "^N$", "match": true}, "format": nil},
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "doesNotMatchFormat", Line: 1, Column: 17},
				{MessageId: "doesNotMatchFormat", Line: 1, Column: 56},
			},
		},
		// Modifier-weighted option beats plain option across intervening selector.
		{
			Code: `const badConst = 1; let BAD_VAR = 2;`,
			Options: []any{
				map[string]any{"selector": "variable", "format": []any{"camelCase"}},
				map[string]any{"selector": "function", "format": []any{"camelCase"}},
				map[string]any{"selector": "variable", "modifiers": []any{"const"}, "format": []any{"UPPER_CASE"}},
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "doesNotMatchFormat", Line: 1, Column: 7},
				{MessageId: "doesNotMatchFormat", Line: 1, Column: 25},
			},
		},
		// Interleaved method and property meta selectors: non-matching names still fail.
		{
			Code: `class C { BadMethod() {} } const obj = { BadProp: 1 };`,
			Options: []any{
				map[string]any{"selector": []any{"method", "property"}, "format": []any{"camelCase"}},
				map[string]any{"selector": []any{"property", "method"}, "filter": map[string]any{"regex": "^N$", "match": true}, "format": nil},
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "doesNotMatchFormat", Line: 1, Column: 11},
				{MessageId: "doesNotMatchFormat", Line: 1, Column: 42},
			},
		},
		// Stability: first equal-weight option wins even with intervening selector.
		{
			Code: `const Foo = 1;`,
			Options: []any{
				map[string]any{"selector": "variable", "format": []any{"camelCase"}},
				map[string]any{"selector": "function", "format": []any{"camelCase"}},
				map[string]any{"selector": "variable", "format": []any{"PascalCase"}},
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "doesNotMatchFormat", Line: 1, Column: 7},
			},
		},
		// Multi-selector with types on memberLike: classMethod skips types check and
		// matches the higher-weight PascalCase rule.
		{
			Code: `class Service { doWork() {} }`,
			Options: []any{
				map[string]any{"selector": "memberLike", "format": []any{"camelCase"}},
				map[string]any{"selector": []any{"memberLike", "variable"}, "types": []any{"boolean"}, "format": []any{"PascalCase"}},
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "doesNotMatchFormat", Line: 1, Column: 17},
			},
		},
		// Documented difference: accessor beats memberLike in both orders.
		{
			Code: `class Box { get myVal() { return 1; } accessor myAuto = 1; }`,
			Options: []any{
				map[string]any{"selector": "memberLike", "format": []any{"camelCase"}},
				map[string]any{"selector": "accessor", "format": []any{"PascalCase"}},
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "doesNotMatchFormat", Line: 1, Column: 17},
				{MessageId: "doesNotMatchFormat", Line: 1, Column: 48},
			},
		},
		// Object rest binding in variables and parameters is not exempted by `destructured`.
		{
			Code: `const { id, ...BAD_REST } = { id: 1, x: 2 };`,
			Options: []any{
				map[string]any{"selector": []any{"variable", "function"}, "format": []any{"camelCase"}},
				map[string]any{"selector": "variable", "modifiers": []any{"destructured"}, "format": nil},
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "doesNotMatchFormat", Line: 1, Column: 16},
			},
		},
		{
			Code: `function fn({ id, ...BAD_REST }: { id: number; x: number }) { return [id, BAD_REST]; }`,
			Options: []any{
				map[string]any{"selector": "parameter", "format": []any{"camelCase"}},
				map[string]any{"selector": "parameter", "modifiers": []any{"destructured"}, "format": nil},
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "doesNotMatchFormat", Line: 1, Column: 22},
			},
		},
		// Enum member still supports `requiresQuotes` even without implicit `public`.
		{
			Code: `enum Status { "bad-name" = 1 }`,
			Options: []any{
				map[string]any{"selector": "enumMember", "modifiers": []any{"requiresQuotes"}, "format": []any{"camelCase"}},
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "doesNotMatchFormat", Line: 1, Column: 15},
			},
		},
		// Shadowed names inside a namespace or top-level `for (const ...)` loop
		// must not inherit `exported` from a top-level `export { ... }`.
		{
			Code: `const SHARED = 1; export { SHARED }; namespace N { const SHARED = 2; void SHARED; } for (const SHARED of [1, 2]) { void SHARED; }`,
			Options: []any{
				map[string]any{"selector": "variable", "format": []any{"camelCase"}},
				map[string]any{"selector": "variable", "modifiers": []any{"exported"}, "format": []any{"UPPER_CASE"}},
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "doesNotMatchFormat", Line: 1, Column: 58},
				{MessageId: "doesNotMatchFormat", Line: 1, Column: 96},
			},
		},
		// Named class expression in module scope matches `exported` when its
		// name is re-exported (plain, aliased, or via `export default`), and
		// directly wrapped `export default (class ...)` / `export default (function ...)`
		// match `exported` as well.
		{
			Code: `const widget = class widget {}; export { widget };`,
			Options: []any{
				map[string]any{"selector": "class", "modifiers": []any{"exported"}, "format": []any{"PascalCase"}},
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "doesNotMatchFormat", Line: 1, Column: 22},
			},
		},
		{
			Code: `const widget = class widget {}; export { widget as Widget };`,
			Options: []any{
				map[string]any{"selector": "class", "modifiers": []any{"exported"}, "format": []any{"PascalCase"}},
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "doesNotMatchFormat", Line: 1, Column: 22},
			},
		},
		{
			Code: `const widget = class widget {}; export default widget;`,
			Options: []any{
				map[string]any{"selector": "class", "modifiers": []any{"exported"}, "format": []any{"PascalCase"}},
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "doesNotMatchFormat", Line: 1, Column: 22},
			},
		},
		{
			Code: `export default (class widget {});`,
			Options: []any{
				map[string]any{"selector": "class", "modifiers": []any{"exported"}, "format": []any{"PascalCase"}},
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "doesNotMatchFormat", Line: 1, Column: 23},
			},
		},
		{
			Code: `export default (function badFn() {});`,
			Options: []any{
				map[string]any{"selector": "function", "modifiers": []any{"exported"}, "format": []any{"PascalCase"}},
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "doesNotMatchFormat", Line: 1, Column: 26},
			},
		},
		{
			Code: `const widget = 1; export default widget;`,
			Options: []any{
				map[string]any{"selector": "variable", "modifiers": []any{"exported"}, "format": []any{"PascalCase"}},
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "doesNotMatchFormat", Line: 1, Column: 7},
			},
		},
		// Type-only exports do not mark value-only variables as used or exported,
		// while type-declaring bindings (class, interface, merged value+type) are exported.
		{
			Code: `const foo = 1; export type { foo };`,
			Options: []any{
				map[string]any{"selector": "variable", "modifiers": []any{"unused"}, "format": []any{"PascalCase"}},
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "doesNotMatchFormat", Line: 1, Column: 7},
			},
		},
		{
			Code: `const foo = 1; export { type foo };`,
			Options: []any{
				map[string]any{"selector": "variable", "modifiers": []any{"unused"}, "format": []any{"PascalCase"}},
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "doesNotMatchFormat", Line: 1, Column: 7},
			},
		},
		{
			Code: `class foo {} export type { foo };`,
			Options: []any{
				map[string]any{"selector": "class", "modifiers": []any{"exported"}, "format": []any{"PascalCase"}},
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "doesNotMatchFormat", Line: 1, Column: 7},
			},
		},
		{
			Code: `interface foo {} export type { foo };`,
			Options: []any{
				map[string]any{"selector": "interface", "modifiers": []any{"exported"}, "format": []any{"PascalCase"}},
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "doesNotMatchFormat", Line: 1, Column: 11},
			},
		},
		{
			Code: `const foo = 1; type foo = number; export type { foo };`,
			Options: []any{
				map[string]any{"selector": "variable", "modifiers": []any{"exported"}, "format": []any{"PascalCase"}},
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "doesNotMatchFormat", Line: 1, Column: 7},
			},
		},
		// Documented difference: re-exported generic interfaces and type aliases
		// resolve against their enclosing lexical scope and match `exported`.
		{
			Code: `interface foo<T> { value: T } export { foo };`,
			Options: []any{
				map[string]any{"selector": "interface", "modifiers": []any{"exported"}, "format": []any{"PascalCase"}},
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "doesNotMatchFormat", Line: 1, Column: 11},
			},
		},
		{
			Code: `type foo<T> = T; export { foo };`,
			Options: []any{
				map[string]any{"selector": "typeAlias", "modifiers": []any{"exported"}, "format": []any{"PascalCase"}},
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "doesNotMatchFormat", Line: 1, Column: 6},
			},
		},
		// Ambient module re-exports respect lexical scoping and shadowing.
		{
			Code: `declare module "m" { const foo = 1; export { foo }; } const foo = 2;`,
			Options: []any{
				map[string]any{"selector": "variable", "modifiers": []any{"exported"}, "format": []any{"PascalCase"}},
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "doesNotMatchFormat", Line: 1, Column: 28},
			},
		},
		{
			Code: `const foo = 1; declare module "m" { export { foo }; }`,
			Options: []any{
				map[string]any{"selector": "variable", "modifiers": []any{"exported"}, "format": []any{"PascalCase"}},
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "doesNotMatchFormat", Line: 1, Column: 7},
			},
		},
		{
			Code: `const foo = 1; declare module "m" { const foo = 2; export { foo }; }`,
			Options: []any{
				map[string]any{"selector": "variable", "modifiers": []any{"exported"}, "format": []any{"PascalCase"}},
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "doesNotMatchFormat", Line: 1, Column: 43},
			},
		},
		// JS JSDoc cast wrappers around `export default` remain transparent like ESTree.
		{
			FileName: "jsdoc-export-class.js",
			TSConfig: "tsconfig.allowJs.json",
			Code:     `export default /** @type {any} */ (class widget {});`,
			Options: []any{
				map[string]any{"selector": "class", "modifiers": []any{"exported"}, "format": []any{"PascalCase"}},
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "doesNotMatchFormat", Line: 1, Column: 42},
			},
		},
		{
			FileName: "jsdoc-export-ident.js",
			TSConfig: "tsconfig.allowJs.json",
			Code:     `const widget = 1; export default /** @type {any} */ (widget);`,
			Options: []any{
				map[string]any{"selector": "variable", "modifiers": []any{"exported"}, "format": []any{"PascalCase"}},
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "doesNotMatchFormat", Line: 1, Column: 7},
			},
		},
		// Class expressions resolve `unused` against the nearest enclosing binding
		// independently of `exported`.
		{
			Code: `const widget = 1; export default (class widget {});`,
			Options: []any{
				map[string]any{"selector": []any{"class", "function"}, "modifiers": []any{"unused"}, "leadingUnderscore": "require", "format": nil},
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "missingUnderscore", Line: 1, Column: 41},
			},
		},
		{
			Code: `const widget = 1; export default (class widget {});`,
			Options: []any{
				map[string]any{"selector": "class", "modifiers": []any{"exported", "unused"}, "leadingUnderscore": "require", "format": nil},
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "missingUnderscore", Line: 1, Column: 41},
			},
		},
		{
			Code: `const widget = 1; export default (class widget { static self = widget; });`,
			Options: []any{
				map[string]any{"selector": "class", "modifiers": []any{"unused"}, "leadingUnderscore": "require", "format": nil},
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "missingUnderscore", Line: 1, Column: 41},
			},
		},
		{
			Code: `const widget = class widget {};`,
			Options: []any{
				map[string]any{"selector": "class", "modifiers": []any{"unused"}, "leadingUnderscore": "require", "format": nil},
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "missingUnderscore", Line: 1, Column: 22},
			},
		},
		{
			Code: `export function make() { const widget = 1; return class widget {}; }`,
			Options: []any{
				map[string]any{"selector": "class", "modifiers": []any{"unused"}, "leadingUnderscore": "require", "format": nil},
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "missingUnderscore", Line: 1, Column: 57},
			},
		},
		{
			Code: `const widget = 1; export type { widget }; export default (class widget {});`,
			Options: []any{
				map[string]any{"selector": "class", "modifiers": []any{"unused"}, "leadingUnderscore": "require", "format": nil},
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "missingUnderscore", Line: 1, Column: 65},
			},
		},
		// Type queries (`typeof`), write-only assignments, and multi-statement
		// `for...of` / `for...in` loops do not mark the outer binding used.
		{
			Code: `const Widget = class Widget {}; export type T = typeof Widget;`,
			Options: []any{
				map[string]any{"selector": "class", "modifiers": []any{"unused"}, "leadingUnderscore": "require", "format": nil},
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "missingUnderscore", Line: 1, Column: 22},
			},
		},
		{
			Code: `let Widget; Widget = class Widget {}; export {};`,
			Options: []any{
				map[string]any{"selector": "class", "modifiers": []any{"unused"}, "leadingUnderscore": "require", "format": nil},
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "missingUnderscore", Line: 1, Column: 28},
			},
		},
		{
			Code: `export function make(xs: string[]) { for (const Widget of xs) { void xs; return class Widget { static self = Widget; }; } }`,
			Options: []any{
				map[string]any{"selector": "class", "modifiers": []any{"unused"}, "leadingUnderscore": "require", "format": nil},
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "missingUnderscore", Line: 1, Column: 87},
			},
		},
		{
			Code: `export function make(xs: Record<string, number>) { for (const Widget in xs) { void xs; return class Widget { static self = Widget; }; } }`,
			Options: []any{
				map[string]any{"selector": "class", "modifiers": []any{"unused"}, "leadingUnderscore": "require", "format": nil},
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "missingUnderscore", Line: 1, Column: 101},
			},
		},
		// Same upstream unused-variable semantics apply consistently across
		// variables, functions, and type aliases (type queries, write-only, self-recursion).
		{
			Code: `const foo = 1; export type T = typeof foo;`,
			Options: []any{
				map[string]any{"selector": "variable", "modifiers": []any{"unused"}, "leadingUnderscore": "require", "format": nil},
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "missingUnderscore", Line: 1, Column: 7},
			},
		},
		{
			Code: `let foo; foo = 1; export {};`,
			Options: []any{
				map[string]any{"selector": "variable", "modifiers": []any{"unused"}, "leadingUnderscore": "require", "format": nil},
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "missingUnderscore", Line: 1, Column: 5},
			},
		},
		{
			Code: `function foo() { foo(); } type Bar = Bar[];`,
			Options: []any{
				map[string]any{"selector": []any{"function", "typeAlias"}, "modifiers": []any{"unused"}, "leadingUnderscore": "require", "format": nil},
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "missingUnderscore", Line: 1, Column: 10},
				{MessageId: "missingUnderscore", Line: 1, Column: 32},
			},
		},
		// Classic JSX factory controls without JSX, under automatic JSX runtime,
		// or when shadowed in a nested scope still flag the unused binding.
		{
			FileName: "jsx-no-jsx-typeof.tsx",
			TSConfig: "tsconfig.react.json",
			Code:     "const React = { createElement() {} };\nexport type Factory = typeof React.createElement;",
			Options: []any{
				map[string]any{"selector": "variable", "modifiers": []any{"unused"}, "leadingUnderscore": "require", "format": nil},
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "missingUnderscore", Line: 1, Column: 7},
			},
		},
		{
			FileName: "jsx-no-jsx-assign.tsx",
			TSConfig: "tsconfig.react.json",
			Code:     "let React;\nReact = { createElement() {} };\nexport {};",
			Options: []any{
				map[string]any{"selector": "variable", "modifiers": []any{"unused"}, "leadingUnderscore": "require", "format": nil},
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "missingUnderscore", Line: 1, Column: 5},
			},
		},
		{
			FileName: "jsx-automatic-runtime.tsx",
			TSConfig: "tsconfig.react-jsx.json",
			Code:     "const React = { createElement() {} };\nexport type Factory = typeof React.createElement;\nfunction View() { return null; }\nexport const el = <View />;",
			Options: []any{
				map[string]any{"selector": "variable", "modifiers": []any{"unused"}, "leadingUnderscore": "require", "format": nil},
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "missingUnderscore", Line: 1, Column: 7},
			},
		},
		{
			FileName: "jsx-classic-shadowed.tsx",
			TSConfig: "tsconfig.react.json",
			Code:     "const React = { createElement() {} };\nexport function make() { const React = { createElement() {} }; return <div />; }",
			Options: []any{
				map[string]any{"selector": "variable", "modifiers": []any{"unused"}, "leadingUnderscore": "require", "format": nil},
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "missingUnderscore", Line: 1, Column: 7},
			},
		},
		// Merged type+value bindings: exporting only the type alias / interface or
		// referencing only the type does not mark the local runtime value as used.
		{
			Code: `export type Token = string; const Token = Symbol();`,
			Options: []any{
				map[string]any{"selector": "variable", "modifiers": []any{"unused"}, "leadingUnderscore": "require", "format": nil},
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "missingUnderscore", Line: 1, Column: 35},
			},
		},
		{
			Code: `export interface Token {} const Token = Symbol();`,
			Options: []any{
				map[string]any{"selector": "variable", "modifiers": []any{"unused"}, "leadingUnderscore": "require", "format": nil},
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "missingUnderscore", Line: 1, Column: 33},
			},
		},
		{
			Code: `interface Widget {} const Widget = class Widget {}; export type Public = Widget;`,
			Options: []any{
				map[string]any{"selector": "class", "modifiers": []any{"unused"}, "leadingUnderscore": "require", "format": nil},
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "missingUnderscore", Line: 1, Column: 42},
			},
		},
		{
			Code: `type Token = string; const Token = Symbol(); export type { Token };`,
			Options: []any{
				map[string]any{"selector": "variable", "modifiers": []any{"unused"}, "leadingUnderscore": "require", "format": nil},
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "missingUnderscore", Line: 1, Column: 28},
			},
		},
		{
			Code: `export type Token = string; const Token = Symbol();`,
			Options: []any{
				map[string]any{"selector": "default", "modifiers": []any{"unused"}, "leadingUnderscore": "require", "format": nil},
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "missingUnderscore", Line: 1, Column: 35},
			},
		},
		{
			Code: `interface Widget {} const Widget = class Widget {}; export type Public = Widget;`,
			Options: []any{
				map[string]any{"selector": "default", "modifiers": []any{"unused"}, "leadingUnderscore": "require", "format": nil},
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "missingUnderscore", Line: 1, Column: 27},
				{MessageId: "missingUnderscore", Line: 1, Column: 42},
			},
		},
	})
}

func TestNamingConventionCheckFormatUnicodeAndZeroAlloc(t *testing.T) {
	cases := []struct {
		name        string
		camel       bool
		strictCamel bool
		pascal      bool
		strictPas   bool
		snake       bool
		upper       bool
	}{
		{"", true, true, true, true, true, true},
		{"a", true, true, false, false, true, false},
		{"A", false, false, true, true, false, true},
		{"$", true, true, true, true, true, true},
		{"123", true, true, true, true, true, true},
		{"_", false, false, false, false, false, false},
		{"_a", false, false, false, false, false, false},
		{"a_", false, false, false, false, false, false},
		{"a__b", false, false, false, false, false, false},
		{"a_b", false, false, false, false, true, false},
		{"A_B", false, false, false, false, false, true},
		{"myVar", true, true, false, false, false, false},
		{"myID", true, false, false, false, false, false},
		{"MyClass", false, false, true, true, false, false},
		{"MyID", false, false, true, false, false, false},
		{"$fooBar", true, true, true, true, false, false},
		{"$FooBar", true, true, true, false, false, false},
		{"ß", true, true, false, false, true, false},
		{"ﬁ", true, true, false, false, true, false},
		{"İ", false, false, true, true, false, true},
		{"Σ", false, false, true, true, false, true},
		{"ΑΣ", false, false, true, false, false, true},
		{"αβ", true, true, false, false, true, false},
		{"Αβ", false, false, true, true, false, false},
		{"α_β", false, false, false, false, true, false},
		{"α__β", false, false, false, false, false, false},
		{"_α", false, false, false, false, false, false},
		{"α_", false, false, false, false, false, false},
		{"\u212A", false, false, true, true, false, true},
		{"\u0131", true, true, false, false, true, false},
		{"\U00010D50", true, true, true, true, false, true},
		{"\U00010D70", true, true, true, true, true, false},
		{"\U00010D50A", true, true, true, true, false, true},
		{"\U00010400Foo", true, true, true, true, false, false},
		{"A\U00010D50A", false, false, true, true, false, true},
	}

	for _, tc := range cases {
		if got := checkCamelCase(tc.name); got != tc.camel {
			t.Errorf("checkCamelCase(%q) = %v, want %v", tc.name, got, tc.camel)
		}
		if got := checkStrictCamelCase(tc.name); got != tc.strictCamel {
			t.Errorf("checkStrictCamelCase(%q) = %v, want %v", tc.name, got, tc.strictCamel)
		}
		if got := checkPascalCase(tc.name); got != tc.pascal {
			t.Errorf("checkPascalCase(%q) = %v, want %v", tc.name, got, tc.pascal)
		}
		if got := checkStrictPascalCase(tc.name); got != tc.strictPas {
			t.Errorf("checkStrictPascalCase(%q) = %v, want %v", tc.name, got, tc.strictPas)
		}
		if got := checkSnakeCase(tc.name); got != tc.snake {
			t.Errorf("checkSnakeCase(%q) = %v, want %v", tc.name, got, tc.snake)
		}
		if got := checkUpperCase(tc.name); got != tc.upper {
			t.Errorf("checkUpperCase(%q) = %v, want %v", tc.name, got, tc.upper)
		}
	}

	asciiNames := []string{"myVar", "MyClass", "myID", "MY_CONST", "my_snake", "bad__snake", "_lead", "trail_"}
	allFormats := []predefinedFormat{
		formatCamelCase, formatStrictCamelCase,
		formatPascalCase, formatStrictPascalCase,
		formatSnakeCase, formatUpperCase,
	}
	if allocs := testing.AllocsPerRun(100, func() {
		for _, n := range asciiNames {
			for _, f := range allFormats {
				_ = checkFormat(n, f)
			}
		}
	}); allocs != 0 {
		t.Fatalf("expected 0 allocs for ASCII checkFormat calls, got %v", allocs)
	}
}

func TestNamingConventionSelectiveListeners(t *testing.T) {
	if listeners := run(rule.RuleContext{}, []any{
		map[string]any{"selector": "nonExistentSelector", "format": []any{"camelCase"}},
	}); listeners != nil {
		t.Fatalf("expected nil listeners for unrecognized selector, got %d listeners", len(listeners))
	}

	varOnly := run(rule.RuleContext{}, []any{
		map[string]any{"selector": "variable", "format": []any{"camelCase"}},
	})
	if len(varOnly) != 4 {
		t.Fatalf("expected 4 listeners for variable-only config, got %d", len(varOnly))
	}
	for _, kind := range []ast.Kind{
		ast.KindVariableStatement,
		ast.KindForOfStatement,
		ast.KindForInStatement,
		ast.KindForStatement,
	} {
		if varOnly[kind] == nil {
			t.Errorf("expected listener for %v in variable-only config", kind)
		}
	}

	// Verify dead shadowed selectors behind an unconditional override do not
	// pollute neededModifiers / allModifiers.
	parsed := buildParsedNamingOptions([]any{
		map[string]any{"selector": "default", "modifiers": []any{"unused", "exported"}, "format": []any{"UPPER_CASE"}},
		map[string]any{"selector": "variable", "format": []any{"camelCase"}},
	})
	if got := parsed.neededModifiers[0]; got != 0 {
		t.Fatalf("expected variable neededModifiers == 0 when shadowed default is truncated, got %v", got)
	}
	if len(parsed.selectorsByKind[0]) != 1 {
		t.Fatalf("expected variable bucket to be truncated to 1 reachable selector, got %d", len(parsed.selectorsByKind[0]))
	}

	// Verify secondary selectors on multi-selector AST nodes still register their listeners.
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NamingConventionRule, nil, []rule_tester.InvalidTestCase{
		{
			Code: `interface I { BadTypeMethod: () => void; }`,
			Options: []any{
				map[string]any{"selector": "typeMethod", "format": []any{"camelCase"}},
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "doesNotMatchFormat", Line: 1, Column: 15},
			},
		},
		{
			Code: `class C { BadArrowMethod = () => {}; }`,
			Options: []any{
				map[string]any{"selector": "classMethod", "format": []any{"camelCase"}},
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "doesNotMatchFormat", Line: 1, Column: 11},
			},
		},
		{
			Code: `class C { accessor BadAuto = 1; }`,
			Options: []any{
				map[string]any{"selector": "autoAccessor", "format": []any{"camelCase"}},
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "doesNotMatchFormat", Line: 1, Column: 20},
			},
		},
		{
			Code: `const o = { BadObjMethod: () => {} };`,
			Options: []any{
				map[string]any{"selector": "objectLiteralMethod", "format": []any{"camelCase"}},
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "doesNotMatchFormat", Line: 1, Column: 13},
			},
		},
		{
			Code: `class C { constructor(public BadParamProp: number) {} }`,
			Options: []any{
				map[string]any{"selector": "parameterProperty", "format": []any{"camelCase"}},
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "doesNotMatchFormat", Line: 1, Column: 30},
			},
		},
	})
}
