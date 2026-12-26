package no_redundant_type_constituents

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

func TestNoRedundantTypeConstituentsExtras(t *testing.T) {
	valid := []rule_tester.ValidTestCase{
		// Non-watched syntactic fast-path constituents (including rest-free tuples
		// and readonly arrays/tuples) remain valid in unions and intersections.
		{Code: `
type U =
  | undefined
  | null
  | void
  | symbol
  | object
  | { a: number }
  | (() => void)
  | (new () => object)
  | string[]
  | [string, number]
  | [a: string, b?: number]
  | readonly string[]
  | readonly [string, number];
`},
		// A rest-free tuple containing `never` is a tuple object, not `never`.
		{Code: `type T = [never] | string;`},
		{Code: `type T = readonly [never] | string;`},
		// Returning a 1-element sentinel (not nil) preserves union length in
		// intersections so mixed unions like `('a' | null) & string` are NOT
		// misclassified as all-literal unions.
		{Code: `type T = ('a' | null) & string;`},
		{Code: `type T = ('a' | undefined) & string;`},
		{Code: `type T = ('a' | void) & string;`},
		{Code: `type T = ('a' | symbol) & string;`},
		{Code: `type T = ('a' | object) & string;`},
		{Code: `type T = ('a' | { x: number }) & string;`},
		{Code: `type T = ('a' | (() => void)) & string;`},
		{Code: `type T = ('a' | string[]) & string;`},
		{Code: `type T = ('a' | [number]) & string;`},
		{Code: `type T = ('a' | readonly [number]) & string;`},
		{Code: `type T = ('a' | 'b' | null) & string;`},
		// Branded literal intersections have literalTypes > 0 and primitiveTypes == 0.
		{Code: `type S = 'a' & { readonly brand: unique symbol };`},
		{Code: `type N = 1 & { readonly brand: unique symbol };`},
		{Code: `type B = 1n & { readonly brand: unique symbol };`},
		{Code: `type Bool = true & { readonly brand: unique symbol };`},
	}

	invalid := []rule_tester.InvalidTestCase{
		// Tuple types WITH rest elements (unnamed or named, mutable or readonly)
		// can collapse to `never` or distribute over unions and must NOT take the
		// rest-free tuple fast path.
		{
			Code: `type T = [...never] | string;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "overridden",
				Message:   "'never' is overridden by other types in this union type.",
				Line:      1,
				Column:    10,
			}},
		},
		{
			Code: `type T = [...rest: never] | string;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "overridden",
				Message:   "'never' is overridden by other types in this union type.",
				Line:      1,
				Column:    10,
			}},
		},
		{
			Code: `type T = readonly [...never] | string;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "overridden",
				Message:   "'never' is overridden by other types in this union type.",
				Line:      1,
				Column:    10,
			}},
		},
		{
			Code: `type T = [...never] & string;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "overrides",
				Message:   "'never' overrides all other types in this intersection type.",
				Line:      1,
				Column:    10,
			}},
		},
		// `keyof` TypeOperator must NOT take the fast path.
		{
			Code: `type T = keyof {} | string;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "overridden",
				Message:   "'never' is overridden by other types in this union type.",
				Line:      1,
				Column:    10,
			}},
		},
		{
			Code: `type T = keyof { a: 1 } | string;`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "literalOverridden",
				Message:   `"a" is overridden by string in this union type.`,
				Line:      1,
				Column:    10,
			}},
		},
	}

	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoRedundantTypeConstituentsRule, valid, invalid)
}

func BenchmarkNoRedundantTypeConstituents(b *testing.B) {
	var sb strings.Builder
	for i := range 200 {
		fmt.Fprintf(&sb, "export type U%d = string | undefined | null | { id: number } | string[] | [number, boolean] | (() => void);\n", i)
		fmt.Fprintf(&sb, "export type I%d = 'tag' & { readonly id: number };\n", i)
	}

	root := fixtures.GetRootDir()
	filePath := tspath.ResolvePath(root.Dir, "bench_no_redundant_type_constituents.ts")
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
				Name:             NoRedundantTypeConstituentsRule.Name,
				Severity:         rule.SeverityError,
				RequiresTypeInfo: true,
				Run: func(ctx rule.RuleContext) rule.RuleListeners {
					return NoRedundantTypeConstituentsRule.Run(ctx, nil)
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
