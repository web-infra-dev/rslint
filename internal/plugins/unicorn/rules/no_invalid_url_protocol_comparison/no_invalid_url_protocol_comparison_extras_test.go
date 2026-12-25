package no_invalid_url_protocol_comparison_test

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/linter"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/rules/no_invalid_url_protocol_comparison"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestNoInvalidURLProtocolComparisonShadowedSet(t *testing.T) {
	r := no_invalid_url_protocol_comparison.NoInvalidURLProtocolComparisonRule
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &r,
		[]rule_tester.ValidTestCase{
			{Code: `class Set { constructor(values) { this.values = values } has(p) { return this.values.includes(p.slice(0, -1)) } }
new Set(["https"]).has(new URL("https://example.com").protocol)`, FileName: "file.js"},
			{Code: `function check(Set, url: URL) { return new (Set)(["https"]).has(url.protocol) }`, FileName: "file.ts"},
			{Code: `import Set from "./set"; new Set(["https"]).has(new URL(value).protocol)`, FileName: "file.js"},
		}, nil)
}

func TestNoInvalidURLProtocolComparisonWrappedConstructors(t *testing.T) {
	r := no_invalid_url_protocol_comparison.NoInvalidURLProtocolComparisonRule
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &r,
		[]rule_tester.ValidTestCase{
			{Code: `class URL { protocol = "https" } new (URL as typeof URL)().protocol === "https"`, FileName: "file.ts"},
			{Code: `function check(Set, url: URL) { return new (Set!)(["https"]).has(url.protocol) }`, FileName: "file.ts"},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code:     `new (/* keep */ URL as typeof URL)(value).protocol === "HTTPS"`,
				FileName: "file.ts",
				Output:   []string{`new (/* keep */ URL as typeof URL)(value).protocol === "https:"`},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(1, 56, 1, 63, "https:")},
			},
			{
				Code:     `new (URL!)(value).protocol === "https"`,
				FileName: "file.ts",
				Output:   []string{`new (URL!)(value).protocol === "https:"`},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(1, 32, 1, 39, "https:")},
			},
			{
				Code:     `new (Set satisfies typeof Set)(["HTTPS"]).has(new URL(value).protocol)`,
				FileName: "file.ts",
				Output:   []string{`new (Set satisfies typeof Set)(["https:"]).has(new URL(value).protocol)`},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(1, 33, 1, 40, "https:")},
			},
		})
}

func TestNoInvalidURLProtocolComparisonEditDemand(t *testing.T) {
	r := no_invalid_url_protocol_comparison.NoInvalidURLProtocolComparisonRule
	program, file, err := rule_tester.NewProgramHelper(fixtures.GetRootDir()).CreateTestProgram("const url = new URL('https://example.com'); url.protocol === 'https'", "edit-demand.js", "tsconfig.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, demand := range []rule.EditDemand{rule.EditDemandNone, rule.EditDemandAutofix, rule.EditDemandSuggestion, rule.EditDemandAll} {
		var diagnostics []rule.RuleDiagnostic
		linter.LintSingleFile(linter.LintSingleFileOptions{
			Program: lintprogram.NewFromCompiler(program), File: file.FileName().AsString(),
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{Name: r.Name, Severity: rule.SeverityError, Run: func(ctx rule.RuleContext) rule.RuleListeners { return r.Run(ctx, nil) }}}
			},
			Consumer: rule.DiagnosticConsumer{Demand: demand, Report: func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) }},
		})
		if len(diagnostics) != 1 {
			t.Fatalf("demand %d: got %d diagnostics, want one", demand, len(diagnostics))
		}
		wantFix := demand == rule.EditDemandAutofix || demand == rule.EditDemandAll
		if (len(diagnostics[0].Fixes()) > 0) != wantFix || diagnostics[0].Suggestions != nil {
			t.Errorf("unexpected edits for demand %d: %+v", demand, diagnostics[0])
		}
	}
}
