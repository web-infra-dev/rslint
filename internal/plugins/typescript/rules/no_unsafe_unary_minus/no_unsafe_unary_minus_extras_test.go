package no_unsafe_unary_minus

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

func TestNoUnsafeUnaryMinusLiteralFastPathExtras(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoUnsafeUnaryMinusRule, []rule_tester.ValidTestCase{
		{Code: `-0;`},
		{Code: `-0x10;`},
		{Code: `-1.5e2;`},
		{Code: `-(42);`},
		{Code: `-((42));`},
		{Code: `-(42n);`},
		{Code: `-((42n));`},
	}, []rule_tester.InvalidTestCase{
		// Assertion-wrapped literals must not bypass type checking.
		{
			Code:   `-(42 as unknown);`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unaryMinus"}},
		},
		{
			Code:   `-(42n as unknown);`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unaryMinus"}},
		},
		{
			Code:   `-('1');`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unaryMinus"}},
		},
		{
			Code:   `-true;`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unaryMinus"}},
		},
		{
			Code:   `-null;`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unaryMinus"}},
		},
		{
			Code:   `-undefined;`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unaryMinus"}},
		},
	})
}

func BenchmarkNoUnsafeUnaryMinusHot(b *testing.B) {
	var sb strings.Builder
	sb.WriteString("const numbers = [\n")
	for i := range 200 {
		fmt.Fprintf(&sb, "  -%d, -(%d), -%dn,\n", i, i+1, i+2)
	}
	sb.WriteString("];\n")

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
					Name:     NoUnsafeUnaryMinusRule.Name,
					Severity: rule.SeverityError,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						return NoUnsafeUnaryMinusRule.Run(ctx, nil)
					},
				}}
			},
			Consumer: rule.DiagnosticConsumer{Demand: rule.EditDemandNone},
		})
	}
}
