package no_misused_promises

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
			// >8 arguments exercising heap fallback for touched/seenType slices.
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
		})
}

func runNoMisusedPromisesBenchmark(b *testing.B, fileName string, code string) {
	b.Helper()
	root := fixtures.GetRootDir()
	filePath := tspath.ResolvePath(root.Dir, fileName)
	fs := utils.NewOverlayVFS(root.FS, map[string]string{filePath: code})
	host := utils.CreateCompilerHost(root.Dir, fs)
	program, err := utils.CreateProgram(true, fs, root.Dir, "tsconfig.json", host)
	if err != nil {
		b.Fatal(err)
	}
	sourceFile := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
	if sourceFile == nil {
		b.Fatalf("source file %q not loaded", filePath)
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
}
