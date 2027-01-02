package typescriptutil

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/binder"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/cachedvfs"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule/ruleruntime"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
	"github.com/web-infra-dev/rslint/internal/utils/jsxruntime"
	"github.com/web-infra-dev/rslint/internal/utils/scope"
	"github.com/web-infra-dev/rslint/internal/utils/scopeanalysis"
)

func compileTSUtilProgram(
	t *testing.T,
	files map[string]string,
	entryFile string,
	compilerOpts map[string]any,
) (*ast.SourceFile, *checker.Checker, *program.Program, *core.CompilerOptions, func()) {
	t.Helper()
	rootDir := fixtures.GetRootDir()
	overlay := make(map[string]string, len(files)+1)
	fileNames := make([]string, 0, len(files))
	for name, content := range files {
		overlay[tspath.ResolvePath(rootDir.Dir, name)] = content
		fileNames = append(fileNames, name)
	}
	slices.Sort(fileNames)
	opts := map[string]any{
		"allowJs": true,
		"jsx":     "react",
		"target":  "esnext",
		"module":  "esnext",
		"strict":  true,
		"lib":     []string{"esnext"},
		"types":   []string{},
	}
	for k, v := range compilerOpts {
		opts[k] = v
	}
	tsconfigBytes, err := json.Marshal(map[string]any{
		"compilerOptions": opts,
		"files":           fileNames,
	})
	if err != nil {
		t.Fatalf("marshal tsconfig: %v", err)
	}
	overlay[tspath.ResolvePath(rootDir.Dir, "tsconfig.json")] = string(tsconfigBytes)
	fs := hostfs.NewOverlayVFS(cachedvfs.From(rootDir.FS), overlay)
	compilerProgram, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
	if err != nil {
		t.Fatalf("CreateProgram: %v", err)
	}
	entryPath := tspath.ResolvePath(rootDir.Dir, entryFile)
	sf := compilerProgram.GetSourceFile(tspath.RootedFilePathFromAbsolute(entryPath))
	if sf == nil {
		t.Fatalf("GetSourceFile(%q) returned nil", entryPath)
	}
	lintProgram := program.NewFromCompiler(compilerProgram)
	tc, release := compilerProgram.GetTypeCheckerForFile(t.Context(), sf)
	return sf, tc, lintProgram, compilerProgram.Options(), release
}

func TestMarkClassicJSXFactoryUses(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name             string
		fileName         string
		code             string
		compilerOpts     map[string]any
		wantReactUsed    bool
		wantFragmentUsed bool
		hasFragment      bool
	}{
		{
			name:          "tsx file without JSX skips walk and leaves React unused",
			fileName:      "app.tsx",
			code:          `import React from 'react'; export const count: number = 1 + 2;`,
			wantReactUsed: false,
		},
		{
			name:          "jsx file without JSX skips walk and leaves React unused",
			fileName:      "app.jsx",
			code:          `import React from 'react'; export const count = 1 + 2;`,
			wantReactUsed: false,
		},
		{
			name:          "tsx file with element marks React used",
			fileName:      "app.tsx",
			code:          `import React from 'react'; export const el = <div />;`,
			wantReactUsed: true,
		},
		{
			name:             "tsx file with fragment marks React and Fragment used",
			fileName:         "app.tsx",
			code:             `import React, { Fragment } from 'react'; export const el = <></>;`,
			compilerOpts:     map[string]any{"jsx": "react", "jsxFactory": "React.createElement", "jsxFragmentFactory": "Fragment"},
			wantReactUsed:    true,
			wantFragmentUsed: true,
			hasFragment:      true,
		},
		{
			name:          "tsx file with JSX inside interface computed property still marks React used",
			fileName:      "app.tsx",
			code:          `import React from 'react'; declare function k(x: unknown): symbol; export interface I { [k(<div />)]: number; }`,
			wantReactUsed: true,
		},
		{
			name:             "tsx file with fragment inside JSX type argument marks both used",
			fileName:         "app.tsx",
			code:             `import React, { Fragment } from 'react'; declare function k(x: unknown): symbol; declare function Comp<T>(): null; export const el = <Comp<{ [k(<></>)]: number }> />;`,
			compilerOpts:     map[string]any{"jsx": "react", "jsxFactory": "React.createElement", "jsxFragmentFactory": "Fragment"},
			wantReactUsed:    true,
			wantFragmentUsed: true,
			hasFragment:      true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sf, typeChecker, lintProgram, opts, release := compileTSUtilProgram(
				t,
				map[string]string{tc.fileName: tc.code},
				tc.fileName,
				tc.compilerOpts,
			)
			defer release()

			ctx := rule.RuleContext{
				SourceFile:  sf,
				TypeChecker: typeChecker,
				Refs:        ruleruntime.NewRefStore(sf, opts, typeChecker, ruleruntime.RefStoreInit{}),
			}.WithFileCache(rule.NewFileCache()).WithProgramBinding(lintProgram)

			manager := scopeanalysis.Get(ctx, scope.Options{CollectReferences: true})
			collected := CollectBaseUnusedVariables(manager, nil)
			jsx := jsxruntime.JSXRuntimeFor(ctx)
			MarkClassicJSXFactoryUses(ctx, manager, collected, jsx, nil, nil)

			reactLV := collected.Lookup(manager.Global, "React")
			if reactLV == nil {
				t.Fatal("expected React binding in global scope")
			}
			if got := IsVariableUsed(reactLV); got != tc.wantReactUsed {
				t.Errorf("React IsVariableUsed = %v, want %v", got, tc.wantReactUsed)
			}
			if tc.hasFragment {
				fragLV := collected.Lookup(manager.Global, "Fragment")
				if fragLV == nil {
					t.Fatal("expected Fragment binding in global scope")
				}
				if got := IsVariableUsed(fragLV); got != tc.wantFragmentUsed {
					t.Errorf("Fragment IsVariableUsed = %v, want %v", got, tc.wantFragmentUsed)
				}
			}

			// Verify cached UnusedVariables index agrees.
			unusedIdx := UnusedVariables(ctx)
			if got := !unusedIdx.IsValueUnused("React", manager.Global); got != tc.wantReactUsed {
				t.Errorf("UnusedVariables React used = %v, want %v", got, tc.wantReactUsed)
			}
		})
	}

	t.Run("automatic JSX runtime skips classic factory marking in UnusedVariables", func(t *testing.T) {
		t.Parallel()
		sf, typeChecker, lintProgram, opts, release := compileTSUtilProgram(
			t,
			map[string]string{"app.tsx": `import React from 'react'; export const el = <div />;`},
			"app.tsx",
			map[string]any{"jsx": "react-jsx"},
		)
		defer release()

		ctx := rule.RuleContext{
			SourceFile:  sf,
			TypeChecker: typeChecker,
			Refs:        ruleruntime.NewRefStore(sf, opts, typeChecker, ruleruntime.RefStoreInit{}),
		}.WithFileCache(rule.NewFileCache()).WithProgramBinding(lintProgram)

		unusedIdx := UnusedVariables(ctx)
		if !unusedIdx.IsValueUnused("React", unusedIdx.Manager.Global) {
			t.Fatal("automatic JSX runtime must leave unused React import marked unused")
		}
	})
}

func collectCallExpressions(sf *ast.SourceFile) []*ast.CallExpression {
	var calls []*ast.CallExpression
	var visit func(n *ast.Node) bool
	visit = func(n *ast.Node) bool {
		if n == nil {
			return false
		}
		if ast.IsCallExpression(n) {
			calls = append(calls, n.AsCallExpression())
		}
		n.ForEachChild(visit)
		return false
	}
	sf.ForEachChild(visit)
	return calls
}

func TestCallPredicateArgumentAndFindTruthinessAssertedArgument(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name               string
		fileName           string
		code               string
		compilerOpts       map[string]any
		wantPredArgText    string
		wantPredKind       checker.TypePredicateKind
		wantPredHasType    bool
		wantTruthinessText string
	}{
		{
			name: "zero-argument call returns nil",
			code: `declare function f(x?: unknown): asserts x; f();`,
		},
		{
			name: "dynamic import returns nil",
			code: `import('./mod');`,
		},
		{
			name: "spread at index 0 returns nil",
			code: `declare function assert(x: unknown): asserts x; declare const args: [unknown]; assert(...args);`,
		},
		{
			name: "spread before predicate parameter index returns nil",
			code: `declare function assertSecond(a: number, b: unknown): asserts b; declare const args: [number, unknown]; assertSecond(...args);`,
		},
		{
			name:               "spread after predicate parameter index matches",
			code:               `declare function assertFirst(a: unknown, ...rest: number[]): asserts a; declare const v: unknown; declare const rest: number[]; assertFirst(v, ...rest);`,
			wantPredArgText:    "v",
			wantPredKind:       checker.TypePredicateKindAssertsIdentifier,
			wantTruthinessText: "v",
		},
		{
			name:               "function declaration truthiness assertion",
			code:               `declare function assert(x: unknown): asserts x; declare const v: string | null; assert(v);`,
			wantPredArgText:    "v",
			wantPredKind:       checker.TypePredicateKindAssertsIdentifier,
			wantTruthinessText: "v",
		},
		{
			name:               "function type truthiness assertion",
			code:               `declare const assertFn: (x: unknown) => asserts x; declare const v: unknown; assertFn(v);`,
			wantPredArgText:    "v",
			wantPredKind:       checker.TypePredicateKindAssertsIdentifier,
			wantTruthinessText: "v",
		},
		{
			name:               "generic truthiness assertion",
			code:               `declare function assertGen<T>(x: T): asserts x; declare const v: number | null; assertGen(v);`,
			wantPredArgText:    "v",
			wantPredKind:       checker.TypePredicateKindAssertsIdentifier,
			wantTruthinessText: "v",
		},
		{
			name:               "optional call to nullable truthiness assertion",
			code:               `declare const optAssert: ((x: unknown) => asserts x) | undefined; declare const v: unknown; optAssert?.(v);`,
			wantPredArgText:    "v",
			wantPredKind:       checker.TypePredicateKindAssertsIdentifier,
			wantTruthinessText: "v",
		},
		{
			name:               "generic constrained nullable truthiness assertion",
			code:               `function run<F extends ((x: unknown) => asserts x) | undefined>(f: F, v: unknown) { f?.(v); }`,
			wantPredArgText:    "v",
			wantPredKind:       checker.TypePredicateKindAssertsIdentifier,
			wantTruthinessText: "v",
		},
		{
			name: "overloaded assertion picks non-assertion overload",
			code: `
declare function check(x: string): void;
declare function check(x: number): asserts x;
check('ok');
`,
		},
		{
			name: "overloaded assertion picks assertion overload",
			code: `
declare function check(x: string): void;
declare function check(x: number): asserts x;
declare const n: number;
check(n);
`,
			wantPredArgText:    "n",
			wantPredKind:       checker.TypePredicateKindAssertsIdentifier,
			wantTruthinessText: "n",
		},
		{
			name:            "typed assertion asserts x is T is not truthiness assertion",
			code:            `declare function assertStr(x: unknown): asserts x is string; declare const v: unknown; assertStr(v);`,
			wantPredArgText: "v",
			wantPredKind:    checker.TypePredicateKindAssertsIdentifier,
			wantPredHasType: true,
		},
		{
			name: "asserts this returns nil",
			code: `interface Box { assertValid(x: unknown): asserts this; } declare const b: Box; b.assertValid(1);`,
		},
		{
			name:            "TS 5.5 inferred type predicate",
			code:            `const isNonNull = (x: string | null) => x !== null; declare const v: string | null; isNonNull(v);`,
			wantPredArgText: "v",
			wantPredKind:    checker.TypePredicateKindIdentifier,
			wantPredHasType: true,
		},
		{
			name:            "generic type guard resolves instantiated type",
			code:            `declare function isDefined<T>(x: T | undefined): x is T; declare const v: number | undefined; isDefined(v);`,
			wantPredArgText: "v",
			wantPredKind:    checker.TypePredicateKindIdentifier,
			wantPredHasType: true,
		},
		{
			name:            "union of type guard and false-returning function",
			code:            `declare const guard: ((x: unknown) => x is string) | (() => false); declare const v: unknown; guard(v);`,
			wantPredArgText: "v",
			wantPredKind:    checker.TypePredicateKindIdentifier,
			wantPredHasType: true,
		},
		{
			name: "union of assertion and non-assertion produces no predicate",
			code: `declare const fn: ((x: unknown) => asserts x) | ((x: unknown) => void); declare const v: unknown; fn(v);`,
		},
		{
			name:               "intersection with assertion overload matches",
			code:               `declare const fn: ((x: string) => void) & ((x: number) => asserts x); declare const n: number; fn(n);`,
			wantPredArgText:    "n",
			wantPredKind:       checker.TypePredicateKindAssertsIdentifier,
			wantTruthinessText: "n",
		},
		{
			name: "any and unknown callees return nil",
			code: `declare const a: any; a(1);`,
		},
		{
			name:               "strictNullChecks false still finds truthiness assertion",
			code:               `declare const assertFn: ((x: unknown) => asserts x) | undefined; declare const v: unknown; assertFn?.(v);`,
			compilerOpts:       map[string]any{"strict": false, "strictNullChecks": false},
			wantPredArgText:    "v",
			wantPredKind:       checker.TypePredicateKindAssertsIdentifier,
			wantTruthinessText: "v",
		},
		// Bug 1 regressions: JS JSDoc FullSignature assertion functions (@type, @typedef, @callback).
		{
			name:               "JS JSDoc @type assertion function",
			fileName:           "test.js",
			code:               "/** @type {(x: unknown) => asserts x} */\nfunction assertVal(x) { if (!x) throw new Error(); }\n/** @type {unknown} */\nlet v;\nassertVal(v);",
			compilerOpts:       map[string]any{"allowJs": true, "checkJs": true},
			wantPredArgText:    "v",
			wantPredKind:       checker.TypePredicateKindAssertsIdentifier,
			wantTruthinessText: "v",
		},
		{
			name:               "JS JSDoc @typedef assertion function",
			fileName:           "test.js",
			code:               "/** @typedef {(x: unknown) => asserts x} AssertFn */\n/** @type {AssertFn} */\nfunction assertVal(x) { if (!x) throw new Error(); }\n/** @type {unknown} */\nlet v;\nassertVal(v);",
			compilerOpts:       map[string]any{"allowJs": true, "checkJs": true},
			wantPredArgText:    "v",
			wantPredKind:       checker.TypePredicateKindAssertsIdentifier,
			wantTruthinessText: "v",
		},
		{
			name:               "JS JSDoc @callback assertion function",
			fileName:           "test.js",
			code:               "/** @callback AssertCb\n * @param {unknown} x\n * @returns {asserts x}\n */\n/** @type {AssertCb} */\nfunction assertVal(x) { if (!x) throw new Error(); }\n/** @type {unknown} */\nlet v;\nassertVal(v);",
			compilerOpts:       map[string]any{"allowJs": true, "checkJs": true},
			wantPredArgText:    "v",
			wantPredKind:       checker.TypePredicateKindAssertsIdentifier,
			wantTruthinessText: "v",
		},
		{
			name:               "JS JSDoc @returns assertion function",
			fileName:           "test.js",
			code:               "/** @param {unknown} x\n * @returns {asserts x}\n */\nfunction assertVal(x) { if (!x) throw new Error(); }\n/** @type {unknown} */\nlet v;\nassertVal(v);",
			compilerOpts:       map[string]any{"allowJs": true, "checkJs": true},
			wantPredArgText:    "v",
			wantPredKind:       checker.TypePredicateKindAssertsIdentifier,
			wantTruthinessText: "v",
		},
		{
			name:     "JS assertion function called inside with statement",
			fileName: "test.js",
			code: `/** @param {unknown} x
 * @returns {asserts x}
 */
function assertVal(x) {}
function check(record) {
  with (record) {
    assertVal(value);
  }
}`,
			compilerOpts:       map[string]any{"allowJs": true, "checkJs": false, "strict": false, "strictNullChecks": true, "moduleDetection": "legacy"},
			wantPredArgText:    "value",
			wantPredKind:       checker.TypePredicateKindAssertsIdentifier,
			wantTruthinessText: "value",
		},
		// Bug 2 regressions: conditional, indexed-access, and intersection nullable callees.
		{
			name: "conditional nullable assertion callee",
			code: `
type AssertFn = (x: unknown) => asserts x;
function run<T extends string>(
  fn: [T] extends [string] ? AssertFn | null : never,
  v: unknown,
) {
  fn?.(v);
}
`,
			wantPredArgText:    "v",
			wantPredKind:       checker.TypePredicateKindAssertsIdentifier,
			wantTruthinessText: "v",
		},
		{
			name: "conditional nullable type-guard callee",
			code: `
type GuardFn = (x: unknown) => x is string;
function run<T extends string>(
  fn: [T] extends [string] ? GuardFn | undefined : never,
  v: unknown,
) {
  fn?.(v);
}
`,
			wantPredArgText: "v",
			wantPredKind:    checker.TypePredicateKindIdentifier,
			wantPredHasType: true,
		},
		{
			name: "indexed-access nullable assertion callee",
			code: `
interface Handlers {
  check?: (x: unknown) => asserts x;
}
function run<T extends Handlers, K extends 'check'>(fn: T[K], v: unknown) {
  fn?.(v);
}
`,
			wantPredArgText:    "v",
			wantPredKind:       checker.TypePredicateKindAssertsIdentifier,
			wantTruthinessText: "v",
		},
		{
			name: "indexed-access nullable type-guard callee",
			code: `
interface Handlers {
  guard?: (x: unknown) => x is number;
}
function run<T extends Handlers, K extends 'guard'>(fn: T[K], v: unknown) {
  fn?.(v);
}
`,
			wantPredArgText: "v",
			wantPredKind:    checker.TypePredicateKindIdentifier,
			wantPredHasType: true,
		},
		{
			name: "intersection with nullable assertion callee",
			code: `
type AssertFn = (x: unknown) => asserts x;
function run<A extends AssertFn | null, B extends AssertFn | undefined>(
  fn: A & B,
  v: unknown,
) {
  fn?.(v);
}
`,
			wantPredArgText:    "v",
			wantPredKind:       checker.TypePredicateKindAssertsIdentifier,
			wantTruthinessText: "v",
		},
		{
			name: "intersection with nullable type-guard callee",
			code: `
type GuardFn = (x: unknown) => x is string;
function run<A extends GuardFn | null, B extends GuardFn | undefined>(
  fn: A & B,
  v: unknown,
) {
  fn?.(v);
}
`,
			wantPredArgText: "v",
			wantPredKind:    checker.TypePredicateKindIdentifier,
			wantPredHasType: true,
		},
		{
			name: "composite union signature with false-returning left branch and type-guard right branch",
			code: `
declare const fn: ((x: string | number) => false) | ((x: string | number) => x is string);
declare const v: string | number;
fn(v);
`,
			wantPredArgText: "v",
			wantPredKind:    checker.TypePredicateKindIdentifier,
			wantPredHasType: true,
		},
		{
			name: "inferred body type predicate without explicit return type annotation",
			code: `
function isStr(x: string | number) {
  return typeof x === 'string';
}
declare const v: string | number;
isStr(v);
`,
			wantPredArgText: "v",
			wantPredKind:    checker.TypePredicateKindIdentifier,
			wantPredHasType: true,
		},
		{
			name: "explicitly annotated non-predicate function",
			code: `
function isStr(x: string | number): boolean {
  return typeof x === 'string';
}
declare const v: string | number;
isStr(v);
`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fileName := tc.fileName
			if fileName == "" {
				fileName = "test.ts"
			}
			sf, typeChecker, _, _, release := compileTSUtilProgram(
				t,
				map[string]string{fileName: tc.code},
				fileName,
				tc.compilerOpts,
			)
			defer release()

			calls := collectCallExpressions(sf)
			if len(calls) != 1 {
				t.Fatalf("expected 1 CallExpression, got %d", len(calls))
			}
			call := calls[0]

			arg, pred := CallPredicateArgument(typeChecker, call)
			if tc.wantPredArgText == "" {
				if arg != nil || pred != nil {
					t.Errorf("CallPredicateArgument = (%v, %v), want (nil, nil)", arg, pred)
				}
			} else {
				if arg == nil || pred == nil {
					t.Fatalf("CallPredicateArgument = (%v, %v), want non-nil", arg, pred)
				}
				if got := strings.TrimSpace(sf.Text()[arg.Pos():arg.End()]); got != tc.wantPredArgText {
					t.Errorf("CallPredicateArgument arg = %q, want %q", got, tc.wantPredArgText)
				}
				if pred.Kind() != tc.wantPredKind {
					t.Errorf("pred.Kind() = %v, want %v", pred.Kind(), tc.wantPredKind)
				}
				if (pred.Type() != nil) != tc.wantPredHasType {
					t.Errorf("pred.Type() != nil is %v, want %v", pred.Type() != nil, tc.wantPredHasType)
				}
			}

			truthArg := FindTruthinessAssertedArgument(typeChecker, call)
			if tc.wantTruthinessText == "" {
				if truthArg != nil {
					t.Errorf("FindTruthinessAssertedArgument = %v, want nil", truthArg)
				}
			} else {
				if truthArg == nil {
					t.Fatalf("FindTruthinessAssertedArgument = nil, want %q", tc.wantTruthinessText)
				}
				if got := strings.TrimSpace(sf.Text()[truthArg.Pos():truthArg.End()]); got != tc.wantTruthinessText {
					t.Errorf("FindTruthinessAssertedArgument arg = %q, want %q", got, tc.wantTruthinessText)
				}
			}
		})
	}
}

func BenchmarkCallPredicateHelpers(b *testing.B) {
	var sb strings.Builder
	sb.WriteString(`
function id<T>(x: T, y: number): T { return x; }
function inferBool(x: number | null) { return x !== null && x > 0; }
declare function overloaded(a: number, b: number): number;
declare function overloaded(a: string, b: string): string;
declare function overloaded(a: boolean, b: boolean): boolean;
declare function noop(): void;
export function run(n: number, s: string, flag: boolean) {
`)
	for i := range 80 {
		fmt.Fprintf(&sb, "  noop();\n")
		fmt.Fprintf(&sb, "  id({ a: %d, b: s }, %d);\n", i, i)
		fmt.Fprintf(&sb, "  overloaded(%d, n);\n", i)
		fmt.Fprintf(&sb, "  inferBool(n);\n")
	}
	sb.WriteString("}\n")

	rootDir := fixtures.GetRootDir()
	entryPath := tspath.ResolvePath(rootDir.Dir, "bench_pred.ts")
	fs := hostfs.NewOverlayVFS(cachedvfs.From(rootDir.FS), map[string]string{
		entryPath: sb.String(),
		tspath.ResolvePath(rootDir.Dir, "tsconfig.json"): `{"compilerOptions":{"target":"esnext","module":"esnext","strict":true,"lib":["esnext"],"types":[]},"files":["bench_pred.ts"]}`,
	})

	b.Run("FindTruthinessAssertedArgument_Cold", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			b.StopTimer()
			p, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
			if err != nil {
				b.Fatal(err)
			}
			file := p.GetSourceFile(tspath.RootedFilePathFromAbsolute(entryPath))
			fileCalls := collectCallExpressions(file)
			tc, release := p.GetTypeCheckerForFile(b.Context(), file)
			b.StartTimer()
			for _, c := range fileCalls {
				_ = FindTruthinessAssertedArgument(tc, c)
			}
			b.StopTimer()
			release()
		}
	})

	b.Run("CallPredicateArgument_Warm", func(b *testing.B) {
		p, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
		if err != nil {
			b.Fatal(err)
		}
		file := p.GetSourceFile(tspath.RootedFilePathFromAbsolute(entryPath))
		fileCalls := collectCallExpressions(file)
		tc, release := p.GetTypeCheckerForFile(b.Context(), file)
		defer release()
		// Warm resolved signatures, mirroring multi-rule lint passes where
		// earlier type-checked rules have already populated signatureLinks.
		for _, c := range fileCalls {
			_, _ = CallPredicateArgument(tc, c)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			for _, c := range fileCalls {
				_, _ = CallPredicateArgument(tc, c)
			}
		}
	})
}

func TestIsUndefinedLiteral(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		code string
		want bool
	}{
		{
			name: "global undefined",
			code: `declare function f(x: any): void; f(undefined);`,
			want: true,
		},
		{
			name: "parenthesized global undefined",
			code: `declare function f(x: any): void; f(((undefined)));`,
			want: true,
		},
		{
			name: "shadowed parameter undefined",
			code: `declare function f(x: any): void; function g(undefined: string) { f(undefined); }`,
			want: false,
		},
		{
			name: "shadowed local const undefined",
			code: `declare function f(x: any): void; function g() { const undefined = "x"; f(undefined); }`,
			want: false,
		},
		{
			name: "other identifier",
			code: `declare function f(x: any): void; const x = 1; f(x);`,
			want: false,
		},
		{
			name: "string literal undefined",
			code: `declare function f(x: any): void; f("undefined");`,
			want: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sf, tcChecker, lintProgram, _, release := compileTSUtilProgram(
				t,
				map[string]string{"is_undef.ts": tc.code},
				"is_undef.ts",
				nil,
			)
			defer release()
			calls := collectCallExpressions(sf)
			if len(calls) != 1 || calls[0].Arguments == nil || len(calls[0].Arguments.Nodes) != 1 {
				t.Fatalf("expected 1 call with 1 arg, got %d calls", len(calls))
			}
			arg := calls[0].Arguments.Nodes[0]
			ctx := rule.RuleContext{
				SourceFile:  sf,
				TypeChecker: tcChecker,
			}.WithProgramBinding(lintProgram)
			if got := IsUndefinedLiteral(ctx, arg); got != tc.want {
				t.Errorf("IsUndefinedLiteral(%q) = %v, want %v", tc.code, got, tc.want)
			}
			if IsUndefinedLiteral(ctx, nil) {
				t.Error("IsUndefinedLiteral(nil) = true, want false")
			}
		})
	}
}

func TestHasLocalTypeOrValueDeclarationBoundMatchesUnbound(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		code    string
		target  string
		wantLoc bool
	}{
		{
			name:    "top-level type alias shadows global",
			code:    `type Number = 0 | 1; type Ref = Number;`,
			target:  "Number",
			wantLoc: true,
		},
		{
			name:    "top-level exported interface shadows global",
			code:    `export interface Function { custom: true } type Ref = Function;`,
			target:  "Function",
			wantLoc: true,
		},
		{
			name:    "export default interface shadows global",
			code:    `export default interface Object { custom: true } type Ref = Object;`,
			target:  "Object",
			wantLoc: true,
		},
		{
			name:    "function body direct type alias lives on parent FunctionLike locals",
			code:    `function run() { type Number = 1; type Ref = Number; }`,
			target:  "Number",
			wantLoc: true,
		},
		{
			name:    "function body direct interface lives on parent FunctionLike locals",
			code:    `function run() { interface String {} type Ref = String; }`,
			target:  "String",
			wantLoc: true,
		},
		{
			name:    "class static block direct type alias lives on parent static block locals",
			code:    `class C { static { type Boolean = 1; type Ref = Boolean; } }`,
			target:  "Boolean",
			wantLoc: true,
		},
		{
			name:    "nested block type alias",
			code:    `function run() { { type Number = 1; type Ref = Number; } }`,
			target:  "Number",
			wantLoc: true,
		},
		{
			name:    "namespace exported and local interface",
			code:    `namespace N { export interface Number {} type Ref = Number; }`,
			target:  "Number",
			wantLoc: true,
		},
		{
			name:    "unshadowed global type returns false",
			code:    `export const x = 1; function run() { { type Other = string; type Ref = Number; } }`,
			target:  "Number",
			wantLoc: false,
		},
		{
			name:    "sibling block type alias does not shadow outer reference",
			code:    `function run() { { type Number = 1; } type Ref = Number; }`,
			target:  "Number",
			wantLoc: false,
		},
		{
			name:    "merged namespace second block without type does not shadow",
			code:    `namespace N { export interface Number {} } namespace N { type Ref = Number; }`,
			target:  "Number",
			wantLoc: false,
		},
	}

	findTypeRefIdent := func(sf *ast.SourceFile, target string) *ast.Node {
		var found *ast.Node
		var visit func(*ast.Node) bool
		visit = func(n *ast.Node) bool {
			if found != nil {
				return true
			}
			if n.Kind == ast.KindTypeReference {
				tn := n.AsTypeReferenceNode().TypeName
				if tn != nil && tn.Kind == ast.KindIdentifier && tn.AsIdentifier().Text == target {
					found = tn
					return true
				}
			}
			n.ForEachChild(visit)
			return false
		}
		sf.ForEachChild(visit)
		return found
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			unboundSF := parser.ParseSourceFile(ast.SourceFileParseOptions{
				FileName: "/type_shadow.ts",
				PathKey:  "/type_shadow.ts",
			}, tc.code, core.ScriptKindTS)
			boundSF := parser.ParseSourceFile(ast.SourceFileParseOptions{
				FileName: "/type_shadow.ts",
				PathKey:  "/type_shadow.ts",
			}, tc.code, core.ScriptKindTS)
			binder.BindSourceFile(boundSF)

			unboundIdent := findTypeRefIdent(unboundSF, tc.target)
			boundIdent := findTypeRefIdent(boundSF, tc.target)
			if unboundIdent == nil || boundIdent == nil {
				t.Fatalf("missing TypeReference %q", tc.target)
			}

			gotUnbound := hasLocalTypeOrValueDeclaration(unboundIdent, tc.target)
			gotBound := hasLocalTypeOrValueDeclaration(boundIdent, tc.target)
			if gotUnbound != tc.wantLoc || gotBound != tc.wantLoc {
				t.Fatalf("hasLocalTypeOrValueDeclaration(%q): unbound=%v bound=%v want=%v",
					tc.target, gotUnbound, gotBound, tc.wantLoc)
			}
			// Verify IsReferenceToGlobalIdentifier without TypeChecker agrees.
			if got := IsReferenceToGlobalIdentifier(rule.RuleContext{SourceFile: boundSF}, boundIdent); got != !tc.wantLoc {
				t.Fatalf("IsReferenceToGlobalIdentifier(%q) = %v, want %v", tc.target, got, !tc.wantLoc)
			}
		})
	}
}

func TestUnusedVariablesOptimizationsParity(t *testing.T) {
	t.Parallel()

	t.Run("memoized nested container assignment classification matches uncached ClassifyReference", func(t *testing.T) {
		t.Parallel()
		source := `
let a = 1, b = 2, c = 3, d = 4, e = 5, f = 6, g = 7, h = 8;
const nestedRead = { x: { y: { z: [a, b, { k: c }] } } };
({ x: { y: { z: [d, e = a, { k: f }] } } } = nestedRead as any);
const badSatisfies = [{ m: { n: g } } satisfies unknown];
let i = 9, j = 10;
([({ p: { q: i } } as any) as any] = [{ p: { q: j } }]);
void [badSatisfies, h];
`
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/nested_assign.ts",
			PathKey:  "/nested_assign.ts",
		}, source, core.ScriptKindTS)
		manager := scope.Build(sf, scope.Options{CollectReferences: true})
		collected := CollectBaseUnusedVariables(manager, nil)

		for _, lv := range collected.AllVars {
			for _, cr := range lv.Refs {
				wantRead, wantWrite := ClassifyReference(cr.Ref.Identifier, manager.PatternTargets)
				if cr.IsRead != wantRead || cr.IsWrite != wantWrite {
					t.Errorf("var %q at %d: cached (%v,%v) != uncached (%v,%v)",
						lv.Name, cr.Ref.Identifier.Pos(), cr.IsRead, cr.IsWrite, wantRead, wantWrite)
				}
			}
		}
		// d, e, f are write-only inside destructuring assignment (unused); a, b, c, g, j are read (used).
		for _, name := range []string{"d", "e", "f"} {
			if lv := collected.Lookup(manager.Global, name); lv == nil || IsVariableUsed(lv) {
				t.Errorf("expected %q to be unused (write-only destructuring target)", name)
			}
		}
		for _, name := range []string{"a", "b", "c", "g", "j"} {
			if lv := collected.Lookup(manager.Global, name); lv == nil || !IsVariableUsed(lv) {
				t.Errorf("expected %q to be used", name)
			}
		}
	})

	t.Run("markIdentifiersInPattern handles direct and nested scopes accurately", func(t *testing.T) {
		t.Parallel()
		source := `
type OuterType = string;
const defaultVal = 1;
export type SimpleFn = (paramA: OuterType, paramB: number) => void;
export type NestedFn = (cb: (innerParam: OuterType) => void, mapped: { [K in keyof OuterType]: K }) => void;
export class Box {
  set value(v = (() => { const innerUsed = defaultVal; return innerUsed; })()) {}
}
`
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/pattern_scopes.ts",
			PathKey:  "/pattern_scopes.ts",
		}, source, core.ScriptKindTS)
		manager := scope.Build(sf, scope.Options{CollectReferences: true})
		collected := CollectBaseUnusedVariables(manager, nil)

		for i := range collected.AllVars {
			lv := &collected.AllVars[i]
			if !IsVariableUsed(lv) {
				t.Errorf("expected variable %q in scope kind %d to be marked used", lv.Name, lv.Scope.Kind)
			}
		}
	})

	t.Run("for-in-of single return, direct exports, and type-only imports", func(t *testing.T) {
		t.Parallel()
		source := `
import type { TypeOnly } from './types';
import { valImp } from './vals';
export const exportedTop = 1;
namespace NS {
  export const exportedNS = 2;
  const unusedNS = 3;
}
function run(obj: Record<string, number>, items: [number, number][]) {
  const localUnused = 1;
  for (const key in obj) return key ? 1 : 0;
  for (const [first, second] of items) { return; }
  const x: TypeOnly = valImp as any;
  return x;
}
`
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/micro_trims.ts",
			PathKey:  "/micro_trims.ts",
		}, source, core.ScriptKindTS)
		manager := scope.Build(sf, scope.Options{CollectReferences: true})
		collected := CollectBaseUnusedVariables(manager, nil)

		usedByName := map[string]bool{}
		for i := range collected.AllVars {
			lv := &collected.AllVars[i]
			usedByName[lv.Name] = IsVariableUsed(lv)
		}
		for name, want := range map[string]bool{
			"TypeOnly":    true,
			"valImp":      true,
			"exportedTop": true,
			"exportedNS":  true,
			"unusedNS":    false,
			"localUnused": false,
			"key":         true,
			"first":       true,
			"second":      false,
		} {
			if got := usedByName[name]; got != want {
				t.Errorf("IsVariableUsed(%q) = %v, want %v", name, got, want)
			}
		}
	})
}
