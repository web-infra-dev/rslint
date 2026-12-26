package no_unnecessary_condition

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

func TestNoUnnecessaryConditionExtras(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoUnnecessaryConditionRule, []rule_tester.ValidTestCase{
		// Binary comparisons against primitive literals on non-literal LHS.
		{Code: `
declare const n: number;
declare const s: string;
declare const b: boolean;
declare const bi: bigint;
if (n === 0) {}
if (n !== 1) {}
if (n < 10) {}
if (n <= -1) {}
if (n > 0) {}
if (n >= 5) {}
if (s === 'foo') {}
if (s !== "bar") {}
if (s === ` + "`baz`" + `) {}
if (b === true) {}
if (b !== false) {}
if (bi === 0n) {}
if (bi !== 1n) {}
`},
		// Branded types compared against literals remain valid.
		{Code: `
type BrandId = string & { readonly __brand: 'id' };
declare const id: BrandId;
if (id === 'abc') {}
if (id !== '') {}
`},
		// Non-strict-null-checks opt-in: non-literal vs null/undefined is valid.
		{
			Code: `
declare const s: string;
declare const n: number;
if (s === null) {}
if (s === undefined) {}
if (n === 0) {}
`,
			TSConfig: "tsconfig.strict-with-null-checks-off.json",
			Options:  map[string]any{"allowRuleToRunWithoutStrictNullChecksIKnowWhatIAmDoing": true},
		},
		// Switch with many literal cases on a non-singleton discriminant.
		{Code: `
declare const kind: 'a' | 'b' | 'c' | 'd';
switch (kind) {
  case 'a': break;
  case 'b': break;
  case 'c': break;
  case 'd': break;
}
`},
		// Optional chain on index signatures (template-literal, branded string, symbol).
		{Code: `
type Key = string & { readonly __brand: 'key' };
declare const recStr: ({ [k: string]: { v: string } | undefined }) | undefined;
declare const recNum: ({ [k: number]: { v: string } | undefined }) | undefined;
declare const recTpl: ({ [k: ` + "`id_${string}`" + `]: { v: string } | undefined }) | undefined;
declare const recBrand: ({ [k: Key]: { v: string } | undefined }) | undefined;
recStr?.foo?.v;
recNum?.[0]?.v;
recTpl?.id_1?.v;
declare const k: Key;
recBrand?.[k]?.v;
`},
		// Optional chain with symbol index signature and noUncheckedIndexedAccess.
		{
			Code: `
declare const sym: symbol;
declare const rec: ({ [k: symbol]: { v: string } }) | undefined;
rec?.[sym]?.v;
`,
			TSConfig: "tsconfig.noUncheckedIndexedAccess.json",
		},
		// TS 5.5 inferred type predicate & overloaded predicate when checkTypePredicates is on.
		{
			Code: `
const isStr = (x: string | number) => typeof x === 'string';
declare const val: string | number;
if (isStr(val)) {}
declare function overloaded(x: number): void;
declare function overloaded(x: string | null): x is string;
declare const maybeStr: string | null;
overloaded(1);
if (overloaded(maybeStr)) {}
import('./missing');
`,
			Options: map[string]any{"checkTypePredicates": true},
		},
	}, []rule_tester.InvalidTestCase{
		// Literal comparisons still caught even with parens or unary minus.
		{
			Code: `
declare const n: 0;
if (n === 0) {}
if (n === (0)) {}
if (-1 === -1) {}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "comparisonBetweenLiteralTypes", Line: 3, Column: 5},
				{MessageId: "comparisonBetweenLiteralTypes", Line: 4, Column: 5},
				{MessageId: "comparisonBetweenLiteralTypes", Line: 5, Column: 5},
			},
		},
		// Non-literal vs null / undefined / void 0 / AsExpression-to-null still reports noOverlapBooleanExpression.
		{
			Code: `
declare const s: string;
if (s === null) {}
if (s === undefined) {}
if (s === void 0) {}
if (s === (0 as unknown as null)) {}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "noOverlapBooleanExpression", Line: 3, Column: 5},
				{MessageId: "noOverlapBooleanExpression", Line: 4, Column: 5},
				{MessageId: "noOverlapBooleanExpression", Line: 5, Column: 5},
				{MessageId: "noOverlapBooleanExpression", Line: 6, Column: 5},
			},
		},
		// Unnecessary optional chain on non-nullable property of a nullable object
		// whose index signature has non-nullable values (and noUncheckedIndexedAccess=false).
		{
			Code: `
declare const rec: ({ [k: string]: { v: string } }) | undefined;
rec?.foo?.v;
`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "neverOptionalChain", Line: 3, Column: 9,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: "suggestRemoveOptionalChain",
					Output: `
declare const rec: ({ [k: string]: { v: string } }) | undefined;
rec?.foo.v;
`,
				}},
			}},
		},
		// Template-literal index signature with non-nullable value: second ?. is unnecessary.
		{
			Code: `
declare const rec: ({ [k: ` + "`id_${string}`" + `]: { v: string } }) | undefined;
rec?.id_1?.v;
`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "neverOptionalChain", Line: 3, Column: 10,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: "suggestRemoveOptionalChain",
					Output: `
declare const rec: ({ [k: ` + "`id_${string}`" + `]: { v: string } }) | undefined;
rec?.id_1.v;
`,
				}},
			}},
		},
		// TS 5.5 inferred type predicate already satisfied.
		{
			Code: `
const isStr = (x: string | number) => typeof x === 'string';
declare const s: string;
if (isStr(s)) {}
`,
			Options: map[string]any{"checkTypePredicates": true},
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "typeGuardAlreadyIsType", Line: 4, Column: 11}},
		},
		// Overloaded type predicate matching predicate overload on already-narrowed arg.
		{
			Code: `
declare function check(x: number): void;
declare function check(x: string | null): x is string;
declare const s: string;
if (check(s)) {}
`,
			Options: map[string]any{"checkTypePredicates": true},
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "typeGuardAlreadyIsType", Line: 5, Column: 11}},
		},
	})
}

func BenchmarkNoUnnecessaryCondition(b *testing.B) {
	var sb strings.Builder
	sb.WriteString(`
interface Node {
  kind: string;
  value: number;
  nested?: { label: string; getTag(): string };
  dict: { [k: string]: { name: string } };
  getSelf(): Node;
}
function helper(a: number, b: string, c: boolean): number { return c ? a + b.length : a; }
`)
	for i := range 25 {
		fmt.Fprintf(&sb, `
export function fn%d(n: Node, x: number, s: string, flag: boolean, maybe: Node | undefined, dict: ({ [k: string]: { name: string } }) | undefined) {
  let total = 0;
  switch (s) {
    case 'a%d': total += 1; break;
    case 'b%d': total += 2; break;
    case 'c%d': total += 3; break;
    case 'd%d': total += 4; break;
  }
  if (x === %d) { total += helper(x, s, flag); }
  if (s !== 'v%d') { total += helper(x + 1, s, flag); }
  if (flag === true) { total += 1; }
  if (x < %d) { total += 2; }
  const a = maybe?.nested?.label;
  const c = n.getSelf()?.dict.foo?.name;
  const d = dict?.bar?.name;
  return total + (a?.length ?? 0) + (c?.length ?? 0) + (d?.length ?? 0);
}
`, i, i, i, i, i, i, i, i+10)
	}

	root := fixtures.GetRootDir()
	filePath := tspath.ResolvePath(root.Dir, "bench_no_unnecessary_condition.ts")
	fs := hostfs.NewOverlayVFS(root.FS, map[string]string{filePath: sb.String()})
	host := hostfs.CreateCompilerHost(root.Dir, fs)
	compilerProgram, err := hostfs.CreateProgram(true, fs, root.Dir, "tsconfig.json", host)
	if err != nil {
		b.Fatal(err)
	}
	sourceFile := compilerProgram.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))

	for _, checkPred := range []bool{false, true} {
		name := "Default"
		if checkPred {
			name = "CheckTypePredicates"
		}
		b.Run(name, func(b *testing.B) {
			opts := []any{map[string]any{"checkTypePredicates": checkPred}}
			lintPlan, err := linter.PrepareLintPlan(linter.PrepareLintPlanOptions{
				Programs:         []*lintprogram.Program{lintprogram.NewFromCompiler(compilerProgram)},
				TargetsByProgram: [][]string{{sourceFile.FileName().AsString()}},
				SingleThreaded:   true,
				GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
					return []rule.ConfiguredRule{{
						Name:             NoUnnecessaryConditionRule.Name,
						Severity:         rule.SeverityError,
						RequiresTypeInfo: true,
						Run: func(ctx rule.RuleContext) rule.RuleListeners {
							return NoUnnecessaryConditionRule.Run(ctx, opts)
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
		})
	}
}
