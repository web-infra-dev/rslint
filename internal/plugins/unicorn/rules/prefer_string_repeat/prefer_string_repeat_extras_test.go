package prefer_string_repeat_test

import (
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/linter"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/rules/prefer_string_repeat"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func TestPreferStringRepeatInlineSnapshots(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &prefer_string_repeat.PreferStringRepeatRule,
		[]rule_tester.ValidTestCase{
			{Code: `expect(value).toMatchInlineSnapshot("   ", "message");`, FileName: "file.js"},
			{Code: `expect(value, "message").toMatchInlineSnapshot("   ");`, FileName: "file.js"},
			{Code: `expect(value).toMatchInlineSnapshot({id: expect.any(Number)}, "   ");`, FileName: "file.js"},
			{Code: `expect(fn).toThrowErrorMatchingInlineSnapshot("   ");`, FileName: "file.js"},
			{Code: "expect(promise).resolves.toMatchInlineSnapshot(`   `);", FileName: "file.js"},
			{Code: `expect(promise).rejects.toThrowErrorMatchingInlineSnapshot(("   "), "message");`, FileName: "file.js"},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code:     `expect(value).toMatchInlineSnapshot("ok", "   ");`,
				FileName: "file.js",
				Output:   []string{`expect(value).toMatchInlineSnapshot("ok", ' '.repeat(3));`},
				Errors:   []rule_tester.InvalidTestCaseError{expectedError(1, 43, 1, 48)},
			},
		})
}

func TestPreferStringRepeatEditDemand(t *testing.T) {
	r := prefer_string_repeat.PreferStringRepeatRule
	for _, fileName := range []string{"edit-demand.js", "edit-demand.ts"} {
		program, file, err := rule_tester.NewProgramHelper(fixtures.GetRootDir()).CreateTestProgram("const string = \"   \";", fileName, "tsconfig.json")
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
			typed := strings.HasSuffix(fileName, ".ts")
			wantFix := !typed && (demand == rule.EditDemandAutofix || demand == rule.EditDemandAll)
			wantSuggestion := typed && (demand == rule.EditDemandSuggestion || demand == rule.EditDemandAll)
			if (len(diagnostics[0].Fixes()) > 0) != wantFix || (diagnostics[0].Suggestions != nil) != wantSuggestion {
				t.Errorf("%s: unexpected edits for demand %d: %+v", fileName, demand, diagnostics[0])
			}
		}
	}
}

func TestPreferStringRepeatUnicodeCheckDirective(t *testing.T) {
	var cases []rule_tester.InvalidTestCase
	for _, directive := range []string{"/**\u00a0@ts-check */\n", "///\ufeff@ts-check\n"} {
		err := expectedError(2, 16, 2, 22)
		err.Suggestions = []rule_tester.InvalidTestCaseSuggestion{{MessageId: "replace", Output: directive + "const indent = ' '.repeat(4);"}}
		cases = append(cases, rule_tester.InvalidTestCase{Code: directive + "const indent = '    ';", FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{err}})
	}
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &prefer_string_repeat.PreferStringRepeatRule, nil, cases)
}

func TestPreferStringRepeatCheckedJavaScript(t *testing.T) {
	root := fixtures.GetRootDir()
	root.FS = hostfs.NewOverlayVFS(root.FS, map[string]string{
		tspath.ResolvePath(root.Dir, "checked.json"): `{"compilerOptions":{"target":"esnext","allowJs":true,"checkJs":true}}`,
	})
	err := expectedError(1, 16, 1, 22)
	err.Suggestions = []rule_tester.InvalidTestCaseSuggestion{{MessageId: "replace", Output: "const indent = ' '.repeat(4);"}}
	rule_tester.RunRuleTester(root, "checked.json", t, &prefer_string_repeat.PreferStringRepeatRule, nil, []rule_tester.InvalidTestCase{
		{Code: "const indent = '    ';", FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{err}},
	})
}
