package no_misused_promises

import (
	"fmt"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/linter"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/utils"
)

func TestNoMisusedPromisesArgumentTypes(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoMisusedPromisesRule,
		[]rule_tester.ValidTestCase{
			{Code: `declare function invoke(): void; invoke();`},
			{Code: `declare function invoke(x: string): void; invoke("value");`},
			// Zero-arg and partial-arg calls with omitted optional/rest void callbacks.
			{Code: `
declare function invokeOpt(cb?: () => void): void;
declare function invokePartial(name: string, cb?: () => void, ...more: Array<() => void>): void;
class Runner {
  constructor(cb?: () => void, ...more: Array<() => void>) {}
}
invokeOpt();
invokePartial("task");
new Runner;
new Runner();
`},
			// Multi-overload where two overloads expect () => void and a third accepts () => Promise<void>.
			{Code: `
interface MultiOverload {
  (tag: string, cb: () => void): void;
  (tag: string | number, cb: (x?: never) => void): void;
  (tag: string, cb: () => Promise<void>): void;
}
declare const multi: MultiOverload;
multi("run", async () => {});
`},
			// Empty JSX expression container and literal JSX attributes (including on void-callback props).
			{
				Code: `
interface Props {
  onAction?: () => void;
  width?: number;
  disabled?: boolean;
  label?: string;
  fallback?: null;
  meta?: { count: number };
  extra?: unknown;
}
declare function Comp(props: Props): any;
const el1 = <Comp onAction={/* empty */} width={100} disabled={true} label={"ok"} fallback={null} meta={{ count: 1 }} extra={(void 0)} />;
const el2 = <Comp extra={` + "`tpl-${1}`" + `} />;
`,
				Tsx: true,
			},
			// Contextual return statements returning cheap literals in unannotated functions.
			{Code: `
const makeStr: () => string = () => {
  return "ok";
};
const makeNum = [1, 2].map(n => {
  if (n > 1) {
    return 0;
  }
  return ("fallback").length;
});
`},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code: `
export {};
declare global { interface String { (): Promise<void>; } }
declare function invoke(callback: () => void): void;
invoke("value");
`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "voidReturnArgument"}},
			},
			// JSX literal attribute when global primitive augmentation adds a Promise-returning call signature.
			{
				Code: `
export {};
declare global { interface Number { (): Promise<void>; } }
interface Props {
  onAction: () => void;
  count: number;
}
declare function Comp(props: Props): any;
const el = <Comp onAction={(42)} count={42} />;
`,
				Tsx:    true,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "voidReturnAttribute", Line: 9}},
			},
			// JSX keyword literal attribute when global Boolean augmentation adds a Promise-returning call signature.
			{
				Code: `
export {};
declare global { interface Boolean { (): Promise<void>; } }
interface Props {
  onAction: () => void;
  enabled: boolean;
}
declare function Comp(props: Props): any;
const el = <Comp onAction={(true)} enabled={true} />;
`,
				Tsx:    true,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "voidReturnAttribute", Line: 9}},
			},
			// Contextual return of augmented primitive literal where () => void is expected.
			{
				Code: `
export {};
declare global { interface String { (): Promise<void>; } }
const factory: () => () => void = () => {
  return "callable";
};
`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "voidReturnReturnValue", Line: 5}},
			},
			// Multi-overload where multiple overloads expect () => void and none accept Promise: reports once.
			{
				Code: `
interface SyncOnlyOverloads {
  (tag: string, cb: () => void): void;
  (tag: string | number, cb: (x?: never) => void): void;
  (tag: string, cb: () => number): void;
}
declare const runSync: SyncOnlyOverloads;
runSync("job", async () => {});
`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "voidReturnArgument", Line: 8}},
			},
			// >8 arguments exercising heap fallback for states/seenType slices.
			{
				Code: `
declare function manyArgs(
  a1: number, a2: number, a3: number, a4: number, a5: number,
  a6: number, a7: number, a8: number, a9: number, cb: () => void,
): void;
declare const x: number;
manyArgs(x, x, x, x, x, x, x, x, x, async () => {});
`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "voidReturnArgument", Line: 7}},
			},
			// Variadic rest-array overload cancellation on leading Promise-accepting parameter.
			{
				Code: `
interface MixedVariadic {
  (first: () => Promise<void>, ...rest: Array<() => void>): void;
  (...all: Array<() => void>): void;
}
declare const runMixed: MixedVariadic;
runMixed(
  async () => {},
  async () => {},
);
`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "voidReturnArgument", Line: 9}},
			},
		})
}

func prepareNoMisusedPromisesLintPlan(tb testing.TB, fileName string, code string) *linter.LintPlan {
	tb.Helper()
	root := fixtures.GetRootDir()
	filePath := tspath.ResolvePath(root.Dir, fileName)
	fs := utils.NewOverlayVFS(root.FS, map[string]string{filePath: code})
	host := utils.CreateCompilerHost(root.Dir, fs)
	program, err := utils.CreateProgram(true, fs, root.Dir, "tsconfig.json", host)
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
				Name:     NoMisusedPromisesRule.Name,
				Severity: rule.SeverityError,
				Run: func(ctx rule.RuleContext) rule.RuleListeners {
					return NoMisusedPromisesRule.Run(ctx, nil)
				},
			}}
		},
	})
	if err != nil {
		tb.Fatal(err)
	}
	return lintPlan
}

func buildObjectLiteralReturnsFixture(count int) string {
	var sb strings.Builder
	for i := range count {
		fmt.Fprintf(&sb, "export function defaults%d() { return { a: 1, b: 2, c: 3, d: 4 }; }\n", i)
	}
	return sb.String()
}

func buildJSXObjectLiteralStyleFixture(count int) string {
	var sb strings.Builder
	sb.WriteString(`
interface StyleProps {
  a: number;
  b: number;
  c: number;
  d: number;
}
interface WidgetProps {
  style: StyleProps;
}
declare function Widget(props: WidgetProps): any;
export function renderStyles() {
  return [
`)
	for range count {
		sb.WriteString("    <Widget style={{ a: 1, b: 2, c: 3, d: 4 }} />,\n")
	}
	sb.WriteString("  ];\n}\n")
	return sb.String()
}

func buildVariadicCallbacksFixture(argType string, count int, asyncEvery int) (string, [][2]int) {
	var sb strings.Builder
	var asyncRanges [][2]int
	fmt.Fprintf(&sb, "declare function run(...handlers: Array<%s>): void;\n", argType)
	sb.WriteString("declare const syncCb: () => void;\n")
	sb.WriteString("declare const asyncCb: () => Promise<void>;\n")
	sb.WriteString("run(\n")
	for i := range count {
		if asyncEvery > 0 && i%asyncEvery == 0 {
			start := sb.Len() + 2
			sb.WriteString("  asyncCb,\n")
			asyncRanges = append(asyncRanges, [2]int{start, start + len("asyncCb")})
		} else {
			sb.WriteString("  syncCb,\n")
		}
	}
	sb.WriteString(");\n")
	return sb.String(), asyncRanges
}

func buildDecimalReturnsFixture(branches int) string {
	var sb strings.Builder
	sb.WriteString("export function pickDecimal(x: number) {\n  switch (x) {\n")
	for i := range branches {
		fmt.Fprintf(&sb, "    case %d: return %d.125;\n", i, i)
	}
	sb.WriteString("    default: return 0.5;\n  }\n}\n")
	return sb.String()
}

func buildJSXDecimalAttributesFixture(count int) string {
	var sb strings.Builder
	sb.WriteString(`
interface WidgetProps {
  opacity: number;
}
declare function Widget(props: WidgetProps): any;
export function renderOpacities() {
  return [
`)
	for i := range count {
		fmt.Fprintf(&sb, "    <Widget opacity={%d.125} />,\n", i)
	}
	sb.WriteString("  ];\n}\n")
	return sb.String()
}

func buildUntypedAnyCallsFixture(callCount int, argCount int) string {
	var sb strings.Builder
	sb.WriteString("declare const dispatch: any;\n")
	sb.WriteString("declare const x: number;\n")
	sb.WriteString("export function runUntyped() {\n")
	var argsBuf strings.Builder
	for i := range argCount {
		if i > 0 {
			argsBuf.WriteString(", ")
		}
		argsBuf.WriteString("x")
	}
	argList := argsBuf.String()
	for range callCount {
		fmt.Fprintf(&sb, "  dispatch(%s);\n", argList)
	}
	sb.WriteString("}\n")
	return sb.String()
}

func measureBytesPerPass(runs int, fn func()) uint64 {
	fn()
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for range runs {
		fn()
	}
	runtime.ReadMemStats(&after)
	return (after.TotalAlloc - before.TotalAlloc) / uint64(runs)
}

func TestNoMisusedPromisesObjectLiteralAllocsAndVariadicScaling(t *testing.T) {
	t.Run("unannotated object literal returns avoid eager object type construction", func(t *testing.T) {
		lintPlan := prepareNoMisusedPromisesLintPlan(t, "alloc_obj_returns.ts", buildObjectLiteralReturnsFixture(60))
		var diagCount int
		runOnce := func() {
			diagCount = 0
			_, err := linter.RunLinter(linter.RunLinterOptions{
				SingleThreaded: true,
				LintPlan:       lintPlan,
				Consumer: rule.DiagnosticConsumer{
					Demand: rule.EditDemandNone,
					Report: func(_ rule.RuleDiagnostic) { diagCount++ },
				},
			})
			if err != nil {
				t.Fatal(err)
			}
		}
		runOnce()
		if diagCount != 0 {
			t.Fatalf("got %d diagnostics, want 0", diagCount)
		}
		// main baseline is ~104 allocs/pass (vs 720 when GetTypeAtLocation ran before getContextualType).
		if allocs := testing.AllocsPerRun(20, runOnce); allocs > 120 {
			t.Fatalf("60 object-literal returns allocated %.1f objects/pass, want <= 120", allocs)
		}
	})

	t.Run("JSX object literal attributes avoid eager object type construction", func(t *testing.T) {
		lintPlan := prepareNoMisusedPromisesLintPlan(t, "alloc_jsx_style.tsx", buildJSXObjectLiteralStyleFixture(60))
		var diagCount int
		runOnce := func() {
			diagCount = 0
			_, err := linter.RunLinter(linter.RunLinterOptions{
				SingleThreaded: true,
				LintPlan:       lintPlan,
				Consumer: rule.DiagnosticConsumer{
					Demand: rule.EditDemandNone,
					Report: func(_ rule.RuleDiagnostic) { diagCount++ },
				},
			})
			if err != nil {
				t.Fatal(err)
			}
		}
		runOnce()
		if diagCount != 0 {
			t.Fatalf("got %d diagnostics, want 0", diagCount)
		}
		// main baseline is ~404 allocs/pass (vs 720 when GetTypeAtLocation ran before getContextualType);
		// skipping UnionTypeParts slice allocs brings this down to ~102 allocs/pass.
		if allocs := testing.AllocsPerRun(20, runOnce); allocs > 200 {
			t.Fatalf("60 JSX style object literals allocated %.1f objects/pass, want <= 200", allocs)
		}
	})

	t.Run("unannotated decimal returns avoid numeric literal parsing queries", func(t *testing.T) {
		lintPlan := prepareNoMisusedPromisesLintPlan(t, "alloc_decimal_returns.ts", buildDecimalReturnsFixture(256))
		var diagCount int
		runOnce := func() {
			diagCount = 0
			_, err := linter.RunLinter(linter.RunLinterOptions{
				SingleThreaded: true,
				LintPlan:       lintPlan,
				Consumer: rule.DiagnosticConsumer{
					Demand: rule.EditDemandNone,
					Report: func(_ rule.RuleDiagnostic) { diagCount++ },
				},
			})
			if err != nil {
				t.Fatal(err)
			}
		}
		runOnce()
		if diagCount != 0 {
			t.Fatalf("got %d diagnostics, want 0", diagCount)
		}
		// main baseline is ~104 allocs/pass (vs 358 when returnsThenable ran before getContextualType).
		if allocs := testing.AllocsPerRun(20, runOnce); allocs > 120 {
			t.Fatalf("256 decimal-literal returns allocated %.1f objects/pass, want <= 120", allocs)
		}
	})

	t.Run("JSX decimal attributes avoid numeric literal parsing allocations", func(t *testing.T) {
		lintPlan := prepareNoMisusedPromisesLintPlan(t, "alloc_jsx_decimals.tsx", buildJSXDecimalAttributesFixture(256))
		var diagCount int
		runOnce := func() {
			diagCount = 0
			_, err := linter.RunLinter(linter.RunLinterOptions{
				SingleThreaded: true,
				LintPlan:       lintPlan,
				Consumer: rule.DiagnosticConsumer{
					Demand: rule.EditDemandNone,
					Report: func(_ rule.RuleDiagnostic) { diagCount++ },
				},
			})
			if err != nil {
				t.Fatal(err)
			}
		}
		runOnce()
		if diagCount != 0 {
			t.Fatalf("got %d diagnostics, want 0", diagCount)
		}
		if allocs := testing.AllocsPerRun(20, runOnce); allocs > 150 {
			t.Fatalf("256 JSX decimal attributes allocated %.1f objects/pass, want <= 150", allocs)
		}
	})

	t.Run("untyped any calls with 9 arguments avoid pre-signature buffer allocations", func(t *testing.T) {
		lintPlan := prepareNoMisusedPromisesLintPlan(t, "alloc_any_9_args.ts", buildUntypedAnyCallsFixture(60, 9))
		var diagCount int
		runOnce := func() {
			diagCount = 0
			_, err := linter.RunLinter(linter.RunLinterOptions{
				SingleThreaded: true,
				LintPlan:       lintPlan,
				Consumer: rule.DiagnosticConsumer{
					Demand: rule.EditDemandNone,
					Report: func(_ rule.RuleDiagnostic) { diagCount++ },
				},
			})
			if err != nil {
				t.Fatal(err)
			}
		}
		runOnce()
		if diagCount != 0 {
			t.Fatalf("got %d diagnostics, want 0", diagCount)
		}
		if allocs := testing.AllocsPerRun(20, runOnce); allocs > 120 {
			t.Fatalf("60 untyped 9-arg calls allocated %.1f objects/pass, want <= 120", allocs)
		}
		// main baseline is 7,400 B/pass (vs 12,152 B when buffers allocated eagerly).
		if bytesPerPass := measureBytesPerPass(20, runOnce); bytesPerPass > 7400 {
			t.Fatalf("60 untyped 9-arg calls allocated %d B/pass, want <= 7400", bytesPerPass)
		}
	})

	t.Run("untyped any call with 2048 arguments avoids pre-signature buffer allocations", func(t *testing.T) {
		lintPlan := prepareNoMisusedPromisesLintPlan(t, "alloc_any_2048_args.ts", buildUntypedAnyCallsFixture(1, 2048))
		var diagCount int
		runOnce := func() {
			diagCount = 0
			_, err := linter.RunLinter(linter.RunLinterOptions{
				SingleThreaded: true,
				LintPlan:       lintPlan,
				Consumer: rule.DiagnosticConsumer{
					Demand: rule.EditDemandNone,
					Report: func(_ rule.RuleDiagnostic) { diagCount++ },
				},
			})
			if err != nil {
				t.Fatal(err)
			}
		}
		runOnce()
		if diagCount != 0 {
			t.Fatalf("got %d diagnostics, want 0", diagCount)
		}
		if allocs := testing.AllocsPerRun(20, runOnce); allocs > 120 {
			t.Fatalf("2048-arg untyped call allocated %.1f objects/pass, want <= 120", allocs)
		}
		// main baseline is 6,928 B/pass (vs 27,360 B when buffers allocated eagerly).
		if bytesPerPass := measureBytesPerPass(20, runOnce); bytesPerPass > 7000 {
			t.Fatalf("2048-arg untyped call allocated %d B/pass, want <= 7000", bytesPerPass)
		}
	})

	t.Run("2048 variadic async callbacks allowed without quadratic scan", func(t *testing.T) {
		code, _ := buildVariadicCallbacksFixture("() => Promise<void>", 2048, 1)
		lintPlan := prepareNoMisusedPromisesLintPlan(t, "variadic_2048_async.ts", code)
		var diagCount int
		_, err := linter.RunLinter(linter.RunLinterOptions{
			SingleThreaded: true,
			LintPlan:       lintPlan,
			Consumer: rule.DiagnosticConsumer{
				Demand: rule.EditDemandNone,
				Report: func(_ rule.RuleDiagnostic) { diagCount++ },
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if diagCount != 0 {
			t.Fatalf("got %d diagnostics, want 0", diagCount)
		}
	})

	t.Run("512 variadic void callbacks report exact async positions", func(t *testing.T) {
		code, wantRanges := buildVariadicCallbacksFixture("() => void", 512, 64)
		lintPlan := prepareNoMisusedPromisesLintPlan(t, "variadic_512_void.ts", code)
		var gotRanges [][2]int
		_, err := linter.RunLinter(linter.RunLinterOptions{
			SingleThreaded: true,
			LintPlan:       lintPlan,
			Consumer: rule.DiagnosticConsumer{
				Demand: rule.EditDemandNone,
				Report: func(d rule.RuleDiagnostic) {
					if d.Message.Id != "voidReturnArgument" {
						t.Errorf("unexpected message id %q", d.Message.Id)
					}
					r := [2]int{d.Range.Pos(), d.Range.End()}
					if gotText := code[r[0]:r[1]]; gotText != "asyncCb" {
						t.Errorf("reported range %v points to %q, want \"asyncCb\"", r, gotText)
					}
					gotRanges = append(gotRanges, r)
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(wantRanges) != 8 {
			t.Fatalf("fixture generated %d expected ranges, want 8", len(wantRanges))
		}
		if !reflect.DeepEqual(gotRanges, wantRanges) {
			t.Fatalf("reported ranges = %v, want exact asyncCb ranges %v", gotRanges, wantRanges)
		}
	})

	t.Run("512 generic variadic void callbacks report exact async positions", func(t *testing.T) {
		var sb strings.Builder
		var wantRanges [][2]int
		sb.WriteString("declare function runGeneric<T extends () => unknown>(...handlers: T[]): void;\n")
		sb.WriteString("declare const syncCb: () => void;\n")
		sb.WriteString("declare const asyncCb: () => Promise<void>;\n")
		sb.WriteString("runGeneric<() => void>(\n")
		for i := range 512 {
			if i%128 == 0 {
				start := sb.Len() + 2
				sb.WriteString("  asyncCb,\n")
				wantRanges = append(wantRanges, [2]int{start, start + len("asyncCb")})
			} else {
				sb.WriteString("  syncCb,\n")
			}
		}
		sb.WriteString(");\n")
		sb.WriteString("runGeneric<() => Promise<void>>(asyncCb, asyncCb, asyncCb, asyncCb);\n")
		code := sb.String()

		lintPlan := prepareNoMisusedPromisesLintPlan(t, "variadic_512_generic.ts", code)
		var gotRanges [][2]int
		_, err := linter.RunLinter(linter.RunLinterOptions{
			SingleThreaded: true,
			LintPlan:       lintPlan,
			Consumer: rule.DiagnosticConsumer{
				Demand: rule.EditDemandNone,
				Report: func(d rule.RuleDiagnostic) {
					if d.Message.Id != "voidReturnArgument" {
						t.Errorf("unexpected message id %q", d.Message.Id)
					}
					r := [2]int{d.Range.Pos(), d.Range.End()}
					if gotText := code[r[0]:r[1]]; gotText != "asyncCb" {
						t.Errorf("reported range %v points to %q, want \"asyncCb\"", r, gotText)
					}
					gotRanges = append(gotRanges, r)
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(wantRanges) != 4 {
			t.Fatalf("fixture generated %d expected ranges, want 4", len(wantRanges))
		}
		if !reflect.DeepEqual(gotRanges, wantRanges) {
			t.Fatalf("reported ranges = %v, want exact asyncCb ranges %v", gotRanges, wantRanges)
		}
	})
}

func runNoMisusedPromisesBenchmark(b *testing.B, fileName string, code string) {
	b.Helper()
	lintPlan := prepareNoMisusedPromisesLintPlan(b, fileName, code)
	// One initial warm-up pass mirrors single-threaded steady-state rule benchmarks.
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

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, err := linter.RunLinter(linter.RunLinterOptions{
			SingleThreaded: true,
			LintPlan:       lintPlan,
			Consumer: rule.DiagnosticConsumer{
				Demand: rule.EditDemandNone,
				Report: func(_ rule.RuleDiagnostic) {},
			},
		})
		if err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkNoMisusedPromises(b *testing.B) {
	b.Run("JSXLiteralPropsAndReturns", func(b *testing.B) {
		var sb strings.Builder
		sb.WriteString(`
interface WidgetProps {
  id: string;
  width: number;
  disabled: boolean;
  fallback: string | null;
  tag: string;
  onAction?: () => void;
}
declare function Widget(props: WidgetProps): any;
export function renderAll(items: string[]) {
  const mapped = items.map(item => {
    if (!item) {
      return null;
    }
    return "row";
  });
  return [
    mapped,
`)
		for i := range 120 {
			fmt.Fprintf(&sb, "    <Widget id={%q} width={%d} disabled={%v} fallback={null} tag={`t-${%d}`} />,\n",
				fmt.Sprintf("w-%d", i), i*10, i%2 == 0, i)
		}
		sb.WriteString("  ];\n}\n")
		runNoMisusedPromisesBenchmark(b, "bench_jsx_literals.tsx", sb.String())
	})

	b.Run("OverloadedAndOptionalCalls", func(b *testing.B) {
		var sb strings.Builder
		sb.WriteString(`
interface Dispatcher {
  (): void;
  (event: string): void;
  (event: string, payload: number, onDone?: () => void): void;
  (event: string, payload: string, onDone?: () => void): void;
  (event: string, payload: boolean, onDone?: () => void): void;
  (event: string, payload: unknown, meta?: object, onDone?: () => Promise<void>): void;
}
class Worker {
  constructor();
  constructor(name: string, onInit?: () => void);
  constructor(_name?: string, _onInit?: () => void) {}
}
declare const dispatch: Dispatcher;
export function runAll(ev: string, num: number, str: string, flag: boolean) {
`)
		for range 80 {
			sb.WriteString("  dispatch();\n")
			sb.WriteString("  new Worker();\n")
			sb.WriteString("  dispatch(ev, num);\n")
			sb.WriteString("  dispatch(ev, str);\n")
			sb.WriteString("  dispatch(ev, flag);\n")
		}
		sb.WriteString("}\n")
		runNoMisusedPromisesBenchmark(b, "bench_overloads.ts", sb.String())
	})

	b.Run("ObjectLiteralReturns60", func(b *testing.B) {
		runNoMisusedPromisesBenchmark(b, "bench_obj_returns.ts", buildObjectLiteralReturnsFixture(60))
	})

	b.Run("JSXObjectLiteralStyle60", func(b *testing.B) {
		runNoMisusedPromisesBenchmark(b, "bench_jsx_obj_style.tsx", buildJSXObjectLiteralStyleFixture(60))
	})

	b.Run("VariadicAsyncCallbacks2048", func(b *testing.B) {
		code, _ := buildVariadicCallbacksFixture("() => Promise<void>", 2048, 1)
		runNoMisusedPromisesBenchmark(b, "bench_variadic_async_2048.ts", code)
	})

	b.Run("VariadicVoidCallbacks512", func(b *testing.B) {
		code, _ := buildVariadicCallbacksFixture("() => void", 512, 0)
		runNoMisusedPromisesBenchmark(b, "bench_variadic_void_512.ts", code)
	})

	b.Run("DecimalReturns256", func(b *testing.B) {
		runNoMisusedPromisesBenchmark(b, "bench_decimal_returns_256.ts", buildDecimalReturnsFixture(256))
	})

	b.Run("UntypedAny9Args60Calls", func(b *testing.B) {
		runNoMisusedPromisesBenchmark(b, "bench_untyped_any_9.ts", buildUntypedAnyCallsFixture(60, 9))
	})

	b.Run("UntypedAny2048Args", func(b *testing.B) {
		runNoMisusedPromisesBenchmark(b, "bench_untyped_any_2048.ts", buildUntypedAnyCallsFixture(1, 2048))
	})
}
