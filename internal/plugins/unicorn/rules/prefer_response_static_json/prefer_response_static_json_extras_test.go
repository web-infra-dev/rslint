package prefer_response_static_json_test

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/linter"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/rules/prefer_response_static_json"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestPreferResponseStaticJSONEditDemand(t *testing.T) {
	r := prefer_response_static_json.PreferResponseStaticJSONRule
	program, file, err := rule_tester.NewProgramHelper(fixtures.GetRootDir()).CreateTestProgram("new Response(JSON.stringify(data))", "edit-demand.js", "tsconfig.json")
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
