package prefer_response_static_json_test

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/linter/engine"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/rules/prefer_response_static_json"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestPreferResponseStaticJSONExtras(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &prefer_response_static_json.PreferResponseStaticJSONRule,
		nil,
		[]rule_tester.InvalidTestCase{
			{
				Code:     "new Response((JSON).stringify({ v: 1 }));",
				FileName: "file.js",
				Output:   []string{"Response.json({ v: 1 });"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(1, 14, 1, 30)},
			},
			{
				Code:     "new Response((/* keep */ JSON).stringify(data));",
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(1, 14, 1, 41)},
			},
			{
				Code:     "{ class Response {}\nnew Response(JSON.stringify({ v: 1 })); }",
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(2, 14, 2, 28)},
			},
			{
				Code:     "{ const JSON = { stringify: () => \"redacted\" };\nnew Response(JSON.stringify({ v: 1 })); }",
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(2, 14, 2, 28)},
			},
			{
				Code:     "function send(JSON) {\nnew Response((JSON).stringify(data));\n}",
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(2, 14, 2, 30)},
			},
			{
				Code:     `new Response(JSON.stringify(Symbol("x")));`,
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(1, 14, 1, 28)},
			},
			{
				Code:     "new Response(JSON.stringify((globalThis.Symbol() as unknown)!));",
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(1, 14, 1, 28)},
			},
			{
				Code:     "function f(Symbol) {\nreturn new Response(JSON.stringify(Symbol()));\n}",
				FileName: "file.js",
				Output:   []string{"function f(Symbol) {\nreturn Response.json(Symbol());\n}"},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(2, 21, 2, 35)},
			},
			{
				Code:     "const data = { v: 1 };\nconst opts = { get status() { data.v++; return 200; } };\nnew Response(JSON.stringify(data), { status: opts.status });",
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(3, 14, 3, 28)},
			},
			{
				Code:     `new Response(JSON.stringify(data), { status: opts["status"] });`,
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(1, 14, 1, 28)},
			},
		},
	)
}

func TestPreferResponseStaticJSONEditDemand(t *testing.T) {
	r := prefer_response_static_json.PreferResponseStaticJSONRule
	program, file, err := rule_tester.NewProgramHelper(fixtures.GetRootDir()).CreateTestProgram("new Response(JSON.stringify(data))", "edit-demand.js", "tsconfig.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, demand := range []rule.EditDemand{rule.EditDemandNone, rule.EditDemandAutofix, rule.EditDemandSuggestion, rule.EditDemandAll} {
		var diagnostics []rule.RuleDiagnostic
		engine.LintSingleFile(engine.LintSingleFileOptions{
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
