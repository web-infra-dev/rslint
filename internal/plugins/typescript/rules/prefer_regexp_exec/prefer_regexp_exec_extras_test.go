package prefer_regexp_exec

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/linter/engine"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestPreferRegExpExecExtras(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &PreferRegExpExecRule, []rule_tester.ValidTestCase{
		// Global regex literals (bare, parenthesized, type-asserted) short-circuit without reporting.
		{Code: `const s = "abc"; s.match(/a/g);`},
		{Code: `const s = "abc"; s.match((/a/gi));`},
		{Code: `const s = "abc"; s.match((/a/g) as RegExp);`},
		{Code: `const s = "abc"; s["match"](/a/g);`},
		// Non-string receiver with invalid regex string literal stays valid.
		{Code: `const obj = { match(x: string) { return x; } }; obj.match("[unterminated");`},
	}, []rule_tester.InvalidTestCase{
		// String literal and non-global regex literal still report and fix properly.
		{
			Code:   `const s = "abc"; s.match("a/b");`,
			Output: []string{`const s = "abc"; /a\/b/.exec(s);`},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "regExpExecOverStringMatch", Line: 1, Column: 20}},
		},
		{
			Code:   `const s = "abc"; s.match(/a/i);`,
			Output: []string{`const s = "abc"; /a/i.exec(s);`},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "regExpExecOverStringMatch", Line: 1, Column: 20}},
		},
		{
			Code:   `const s = "abc"; const re = new RegExp("a", undefined); s.match(re);`,
			Output: []string{`const s = "abc"; const re = new RegExp("a", undefined); re.exec(s);`},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "regExpExecOverStringMatch", Line: 1, Column: 59}},
		},
	})
}

func TestPreferRegExpExecEditDemand(t *testing.T) {
	helper := rule_tester.NewProgramHelper(fixtures.GetRootDir())
	program, sourceFile, err := helper.CreateTestProgram(
		`const s = "abc"; s.match("foo");`,
		"edit-demand.ts",
		"tsconfig.json",
	)
	if err != nil {
		t.Fatal(err)
	}

	run := func(demand rule.EditDemand) []rule.RuleDiagnostic {
		t.Helper()
		var diagnostics []rule.RuleDiagnostic
		engine.LintSingleFile(engine.LintSingleFileOptions{
			Program:     lintprogram.NewFromCompiler(program),
			File:        sourceFile.FileName().AsString(),
			HasTypeInfo: true,
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name:     PreferRegExpExecRule.Name,
					Severity: rule.SeverityError,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						return PreferRegExpExecRule.Run(ctx, nil)
					},
				}}
			},
			Consumer: rule.DiagnosticConsumer{
				Demand: demand,
				Report: func(d rule.RuleDiagnostic) {
					diagnostics = append(diagnostics, d)
				},
			},
		})
		if len(diagnostics) != 1 {
			t.Fatalf("demand %d: got %d diagnostics, want 1", demand, len(diagnostics))
		}
		return diagnostics
	}

	none := run(rule.EditDemandNone)
	if none[0].FixesPtr != nil {
		t.Error("EditDemandNone unexpectedly materialized fixes")
	}
	autofix := run(rule.EditDemandAutofix)
	if autofix[0].FixesPtr == nil || len(*autofix[0].FixesPtr) != 1 || (*autofix[0].FixesPtr)[0].Text != "/foo/.exec(s)" {
		t.Fatalf("EditDemandAutofix produced unexpected fixes: %#v", autofix[0].FixesPtr)
	}
}
