package no_unnecessary_type_arguments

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

func TestNoUnnecessaryTypeArgumentsExtras(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoUnnecessaryTypeArgumentsRule, []rule_tester.ValidTestCase{
		// Calls, new expressions, tagged templates, type references, heritage
		// clauses, and JSX elements with no type arguments at all.
		{
			Code: `
function fn<T = string>(x?: T) { return x; }
class Base<T = number> {}
interface Iface<T = boolean> {}
function tag<T = string>(s: TemplateStringsArray) { return s; }
function Comp<T = string>() { return <div />; }
class Sub extends Base implements Iface {}
const a: Base = new Base();
const b = fn('hi');
const c = tag` + "`hello`" + `;
const d = <Comp></Comp>;
const e = <Comp />;
`,
			Tsx: true,
		},
		// Single-declaration symbol with non-default type argument.
		{
			Code: `
interface Box<T = string> { value: T }
type NumBox = Box<number>;
`,
		},
	}, []rule_tester.InvalidTestCase{
		// Single-declaration symbol with default type argument (skips clone/sort).
		{
			Code: `
interface Box<T = string> { value: T }
type StrBox = Box<string>;
`,
			Output: []string{`
interface Box<T = string> { value: T }
type StrBox = Box;
`},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unnecessaryTypeParameter", Line: 3, Column: 19},
			},
		},
		// Merged declarations (class + interface) still sort by context.
		{
			Code: `
class Merged<T = number> {}
interface Merged<T = string> {}
type AsType = Merged<string>;
class AsValue extends Merged<number> {}
`,
			Output: []string{`
class Merged<T = number> {}
interface Merged<T = string> {}
type AsType = Merged;
class AsValue extends Merged {}
`},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unnecessaryTypeParameter", Line: 4, Column: 22},
				{MessageId: "unnecessaryTypeParameter", Line: 5, Column: 30},
			},
		},
	})
}

func BenchmarkNoUnnecessaryTypeArguments(b *testing.B) {
	var sb strings.Builder
	sb.WriteString(`
function id<T = string>(x: T): T { return x; }
function pair<A = number, B = string>(a: A, b: B): [A, B] { return [a, b]; }
class Box<T = number> { constructor(public value: T) {} }
interface Wrapper<T = string> { item: T; }
function tag<T = string>(s: TemplateStringsArray, v: T): string { return String(v); }
function Comp<T = string>(props: { v: T }) { return <div>{String(props.v)}</div>; }
export function exercise(n: number, s: string) {
  let out: unknown;
`)
	for i := range 80 {
		fmt.Fprintf(&sb, "  const b%d: Box = new Box(n);\n", i)
		fmt.Fprintf(&sb, "  const w%d: Wrapper = { item: s };\n", i)
		fmt.Fprintf(&sb, "  out = [id(s), pair(n, s), tag`v=${s}`, <Comp v={s} />, <Comp v={s}></Comp>, b%d, w%d];\n", i, i)
	}
	for range 5 {
		sb.WriteString("  out = [id<number>(n), new Box<string>(s), <Comp<number> v={n} />];\n")
	}
	sb.WriteString("  return out;\n}\n")

	root := fixtures.GetRootDir()
	filePath := tspath.ResolvePath(root.Dir, "bench_no_unnecessary_type_arguments.tsx")
	fs := hostfs.NewOverlayVFS(root.FS, map[string]string{filePath: sb.String()})
	host := hostfs.CreateCompilerHost(root.Dir, fs)
	compilerProgram, err := hostfs.CreateProgram(true, fs, root.Dir, "tsconfig.json", host)
	if err != nil {
		b.Fatal(err)
	}
	sourceFile := compilerProgram.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
	lintPlan, err := linter.PrepareLintPlan(linter.PrepareLintPlanOptions{
		Programs:         []*lintprogram.Program{lintprogram.NewFromCompiler(compilerProgram)},
		TargetsByProgram: [][]string{{sourceFile.FileName().AsString()}},
		SingleThreaded:   true,
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:             NoUnnecessaryTypeArgumentsRule.Name,
				Severity:         rule.SeverityError,
				RequiresTypeInfo: true,
				Run: func(ctx rule.RuleContext) rule.RuleListeners {
					return NoUnnecessaryTypeArgumentsRule.Run(ctx, nil)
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
		if _, err := linter.RunLinter(linter.RunLinterOptions{
			SingleThreaded: true,
			LintPlan:       lintPlan,
			Consumer:       rule.DiagnosticConsumer{Demand: rule.EditDemandNone, Report: func(rule.RuleDiagnostic) {}},
		}); err != nil {
			b.Fatal(err)
		}
	}
}
