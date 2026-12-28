package prefer_readonly

import (
	"fmt"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/cachedvfs"
	"github.com/web-infra-dev/rslint/internal/linter"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func TestPreferReadonlyCyclePanicRegressions(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &PreferReadonlyRule, []rule_tester.ValidTestCase{
		// Cyclic class self-inheritance must not stack-overflow typeIsOrHasBaseType.
		{Code: `
class Self extends Self {
  private x = 1;
  m(other: Self) {
    other.x = 2;
  }
}
`},
		// Method before constructor modifying a constructor parameter property.
		{Code: `
class C {
  m() {
    this.x = 2;
  }
  constructor(private x: number) {}
}
`},
		// Class with zero private members must not fail or report.
		{Code: `
class PublicOnly {
  public x = 1;
  protected y = 2;
  private readonly z = 3;
  m(obj: { x: number }) {
    this.x = 2;
    obj.x = 3;
  }
}
`},
		// Destructuring assignment to a private member still marks it modified.
		{Code: `
class Destructured {
  private a = 1;
  private b = 2;
  m(src: { a: number }, arr: [number]) {
    ({ a: this.a } = src);
    [this.b] = arr;
  }
}
`},
		// Same-named instance and static private members both modified.
		{Code: `
class BothModified {
  private x = 1;
  private static x = 2;
  m() {
    this.x = 10;
    BothModified.x = 20;
  }
}
`},
	}, []rule_tester.InvalidTestCase{
		// Same-named instance and static private members where only instance is modified.
		{
			Code: `
class OnlyInstanceModified {
  private x = 1;
  private static x = 2;
  m() {
    this.x = 10;
  }
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferReadonly", Line: 4},
			},
			Output: []string{`
class OnlyInstanceModified {
  private x = 1;
  private static readonly x = 2;
  m() {
    this.x = 10;
  }
}
`},
		},
		// Same-named instance and static private members where only static is modified.
		{
			Code: `
class OnlyStaticModified {
  private x = 1;
  private static x = 2;
  m() {
    OnlyStaticModified.x = 20;
  }
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferReadonly", Line: 3},
			},
			Output: []string{`
class OnlyStaticModified {
  private readonly x = 1;
  private static x = 2;
  m() {
    OnlyStaticModified.x = 20;
  }
}
`},
		},
		// Unmodified constructor parameter property alongside a method before constructor.
		{
			Code: `
class ParamPropUnmodified {
  m(other: { x: number }) {
    other.x = 2;
  }
  constructor(private x: number) {}
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferReadonly", Line: 6},
			},
			Output: []string{`
class ParamPropUnmodified {
  m(other: { x: number }) {
    other.x = 2;
  }
  constructor(private readonly x: number) {}
}
`},
		},
		// Cyclic class inheritance on an unrelated receiver type must terminate cleanly.
		{
			Code: `
class A extends A {
  x = 1;
}
class C {
  private x = 1;
  m(a: A) {
    a.x = 2;
  }
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferReadonly", Line: 6},
			},
			Output: []string{`
class A extends A {
  x = 1;
}
class C {
  private readonly x = 1;
  m(a: A) {
    a.x = 2;
  }
}
`},
		},
		// Mutually cyclic interface inheritance on a receiver type must not stack-overflow.
		{
			Code: `
interface A extends B {
  x: number;
}
interface B extends A {
  y: number;
}
class C {
  private x = 1;
  m(a: A) {
    a.x = 2;
  }
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferReadonly", Line: 9},
			},
			Output: []string{`
interface A extends B {
  x: number;
}
interface B extends A {
  y: number;
}
class C {
  private readonly x = 1;
  m(a: A) {
    a.x = 2;
  }
}
`},
		},
		// Cyclic generic type-parameter constraints must not stack-overflow getTypeToClassRelation.
		{
			Code: `
class C {
  private x = 1;
  m<T extends U, U extends T>(a: T) {
    (a as any).x = 2;
    a.x = 2;
  }
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferReadonly", Line: 3},
			},
			Output: []string{`
class C {
  private readonly x = 1;
  m<T extends U, U extends T>(a: T) {
    (a as any).x = 2;
    a.x = 2;
  }
}
`},
		},
		// Cyclic self-constrained type parameter must not stack-overflow getTypeToClassRelation.
		{
			Code: `
class C {
  private x = 1;
  m<T extends T>(a: T) {
    a.x = 2;
  }
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferReadonly", Line: 3},
			},
			Output: []string{`
class C {
  private readonly x = 1;
  m<T extends T>(a: T) {
    a.x = 2;
  }
}
`},
		},
		// Cyclic generic base class expansion must terminate cleanly.
		{
			Code: `
interface Loop<T> extends Loop<Loop<T>> {
  x: number;
}
class C {
  private x = 1;
  m(a: Loop<number>) {
    a.x = 2;
  }
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "preferReadonly", Line: 6},
			},
			Output: []string{`
interface Loop<T> extends Loop<Loop<T>> {
  x: number;
}
class C {
  private readonly x = 1;
  m(a: Loop<number>) {
    a.x = 2;
  }
}
`},
		},
	})
}

func benchmarkPreferReadonly(b *testing.B, source string, options []any, wantDiagnostics int) {
	b.Helper()
	rootDir := fixtures.GetRootDir()
	virtualFiles := map[string]string{
		tspath.ResolvePath(rootDir.Dir, "main.ts"): source,
	}
	fs := hostfs.NewOverlayVFS(cachedvfs.From(rootDir.FS), virtualFiles)
	host := hostfs.CreateCompilerHost(rootDir.Dir, fs)
	compilerProgram, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.json", host)
	if err != nil {
		b.Fatalf("failed to create program: %v", err)
	}
	sf := compilerProgram.GetSourceFile(tspath.RootedFilePathFromAbsolute(tspath.ResolvePath(rootDir.Dir, "main.ts")))
	if sf == nil {
		b.Fatal("failed to resolve main.ts")
	}
	programs := []*lintprogram.Program{lintprogram.NewFromCompiler(compilerProgram)}
	lintPlan, err := linter.PrepareLintPlan(linter.PrepareLintPlanOptions{
		Programs:         programs,
		TargetsByProgram: [][]string{{sf.FileName().AsString()}},
		SingleThreaded:   true,
		GetRulesForFile: func(_ *ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:             PreferReadonlyRule.Name,
				Severity:         rule.SeverityError,
				RequiresTypeInfo: PreferReadonlyRule.RequiresTypeInfo,
				Run: func(ctx rule.RuleContext) rule.RuleListeners {
					return PreferReadonlyRule.Run(ctx, options)
				},
			}}
		},
	})
	if err != nil {
		b.Fatalf("PrepareLintPlan: %v", err)
	}

	if _, err := linter.RunLinter(linter.RunLinterOptions{
		SingleThreaded: true,
		LintPlan:       lintPlan,
		Consumer:       rule.DiagnosticConsumer{Report: func(rule.RuleDiagnostic) {}},
	}); err != nil {
		b.Fatalf("warmup RunLinter: %v", err)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		count := 0
		_, err := linter.RunLinter(linter.RunLinterOptions{
			SingleThreaded: true,
			LintPlan:       lintPlan,
			Consumer: rule.DiagnosticConsumer{
				Report: func(_ rule.RuleDiagnostic) {
					count++
				},
			},
		})
		if err != nil {
			b.Fatalf("RunLinter: %v", err)
		}
		if count != wantDiagnostics {
			b.Fatalf("expected %d diagnostics, got %d", wantDiagnostics, count)
		}
	}
}

func BenchmarkPreferReadonlyNoPrivateMembers(b *testing.B) {
	var source strings.Builder
	source.WriteString("interface Bag { a: number; b: number; c: number; }\n")
	for i := range 80 {
		fmt.Fprintf(&source, `export class PublicClass%d {
  public a = 1;
  protected b = 2;
  private readonly c = 3;
  update(bag: Bag) {
    this.a = bag.a + 1;
    this.b += bag.b;
    bag.a = this.c;
    bag.b++;
    ({ a: bag.c } = bag);
  }
}
`, i)
	}
	benchmarkPreferReadonly(b, source.String(), nil, 0)
}

func BenchmarkPreferReadonlyUnrelatedWrites(b *testing.B) {
	var source strings.Builder
	source.WriteString("interface Bag { a: number; b: number; c: number; d: number; }\n")
	for i := range 40 {
		fmt.Fprintf(&source, `export class MixedClass%d {
  private secret = 1;
  public pub = 2;
  update(bag: Bag) {
    this.pub = bag.a + 1;
    bag.a = 1;
    bag.b = 2;
    bag.c = 3;
    bag.d = 4;
    bag.a += bag.b;
    bag.c++;
    ({ a: bag.a, b: bag.b } = bag);
    return this.secret + bag.d;
  }
}
`, i)
	}
	benchmarkPreferReadonly(b, source.String(), nil, 40)
}
