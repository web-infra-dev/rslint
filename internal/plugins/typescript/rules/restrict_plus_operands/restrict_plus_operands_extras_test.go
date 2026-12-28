package restrict_plus_operands

import (
	"fmt"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/linter"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestRestrictPlusOperandsDefaultCompiledStringLike(t *testing.T) {
	if got, want := defaultCompiledOptions.stringLike, formatStringLike(defaultCompiledOptions.opts); got != want {
		t.Fatalf("defaultCompiledOptions.stringLike = %q, want %q", got, want)
	}
}

func TestRestrictPlusOperandsLiteralFastPathExtras(t *testing.T) {
	strictOpts := map[string]any{
		"allowAny":             false,
		"allowBoolean":         false,
		"allowNullish":         false,
		"allowNumberAndString": false,
		"allowRegExp":          false,
	}

	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &RestrictPlusOperandsRule, []rule_tester.ValidTestCase{
		// Same-kind literal pairs are valid under the strictest option set.
		{Code: `const a = 1 + 2;`, Options: strictOpts},
		{Code: `const a = (1) + ((2));`, Options: strictOpts},
		{Code: `const a = 'x' + 'y';`, Options: strictOpts},
		{Code: "const a = `x` + 'y';", Options: strictOpts},
		{Code: "const a = `x` + `y`;", Options: strictOpts},
		{Code: `const a = ('x') + ('y');`, Options: strictOpts},
		{Code: `const a = 1n + 2n;`, Options: strictOpts},
		{Code: `const a = (1n) + (2n);`, Options: strictOpts},
		{Code: `let x = 1; x += 2;`, Options: strictOpts},
		{
			Code: `let x = 'a'; x += 1;`,
			Options: map[string]any{
				"allowNumberAndString":    false,
				"skipCompoundAssignments": true,
			},
		},
	}, []rule_tester.InvalidTestCase{
		// Mixed literal pairs must still report.
		{
			Code:    `const a = 'x' + 1;`,
			Options: strictOpts,
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "mismatched"}},
		},
		{
			Code:    "const a = `x` + 1;",
			Options: strictOpts,
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "mismatched"}},
		},
		{
			Code:    `const a = 1 + 'x';`,
			Options: strictOpts,
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "mismatched"}},
		},
		{
			Code:    `const a = 'x' + 1n;`,
			Options: strictOpts,
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "mismatched"}},
		},
		{
			Code:    `const a = 1 + 1n;`,
			Options: strictOpts,
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "bigintAndNumber"}},
		},
		{
			Code:    `const a = (1) + (1n);`,
			Options: strictOpts,
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "bigintAndNumber"}},
		},
		// Assertion-wrapped literals must not bypass type checking.
		{
			Code:    `const a = 1 + (2 as unknown);`,
			Options: strictOpts,
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "invalid"}},
		},
		{
			Code:    `const a = 'x' + ('y' as any);`,
			Options: strictOpts,
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "invalid"}},
		},
		// Compound assignment with skipCompoundAssignments: false.
		{
			Code:    `let x = 'a'; x += 1;`,
			Options: strictOpts,
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "mismatched"}},
		},
	})
}

func BenchmarkRestrictPlusOperandsHot(b *testing.B) {
	var sb strings.Builder
	sb.WriteString("function compute() {\n")
	for i := range 100 {
		fmt.Fprintf(&sb, "  const n%d = %d + %d; const s%d = 'a' + 'b'; const t%d = `x` + 'y'; const bi%d = %dn + %dn;\n", i, i, i+1, i, i, i, i, i+1)
	}
	sb.WriteString("  return [n0, s0, t0, bi0];\n}\n")

	helper := rule_tester.NewProgramHelper(fixtures.GetRootDir())
	prog, sourceFile, err := helper.CreateTestProgram(sb.String(), "bench.ts", "tsconfig.json")
	if err != nil {
		b.Fatal(err)
	}
	lintProg := lintprogram.NewFromCompiler(prog)
	fileName := sourceFile.FileName().AsString()

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		linter.LintSingleFile(linter.LintSingleFileOptions{
			Program:     lintProg,
			File:        fileName,
			HasTypeInfo: true,
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name:     RestrictPlusOperandsRule.Name,
					Severity: rule.SeverityError,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						return RestrictPlusOperandsRule.Run(ctx, nil)
					},
				}}
			},
			Consumer: rule.DiagnosticConsumer{Demand: rule.EditDemandNone},
		})
	}
}
