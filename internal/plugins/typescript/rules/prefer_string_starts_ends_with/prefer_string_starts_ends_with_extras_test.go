package prefer_string_starts_ends_with

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/linter/engine"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestPreferStringStartsEndsWithHotPathExtras(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &PreferStringStartsEndsWithRule, []rule_tester.ValidTestCase{
		// Non-string element access even at index 0 or length - 1.
		{Code: `declare const arr: string[]; arr[0] === 'a'; arr[arr.length - 1] === 'a';`},
		// String element access at non-start / non-end indices.
		{Code: `declare const s: string; declare const i: number; s[i] === 'a'; s[1] === 'a'; s[s.length - 2] === 'a';`},
		// charAt at non-start / non-end indices.
		{Code: `declare const s: string; s.charAt(1) === 'a'; s.charAt(0, 1) === 'a';`},
		// slice / substring with non-matching arg counts or non-matching shapes.
		{Code: `declare const s: string; s.slice(1, 3) === 'ab'; s.slice(0) === 'a'; s.slice(0, 2, 3) === 'ab';`},
		{Code: `declare const arr: string[]; arr.slice(0, 3) === 'abc';`},
		{Code: `declare const s: string; s.substring(1, 3) === 'ab'; s.substring(0, 2, 3) === 'ab';`},
		// lastIndexOf with non-matching RHS.
		{Code: `declare const s: string; s.lastIndexOf('abc') === 0; s.lastIndexOf('abc') === s.length + 3;`},
		// Non-anchored regex variable (including exported or escaping) must stay silent.
		{Code: `export const re = /\d+/; declare const s: string; re.test(s);`},
		{Code: `const re = /abc/i; declare const s: string; re.test(s);`},
		{Code: `declare const s: string; s.match(/\d+/) === null;`},
		// TDZ binding before declaration stays silent.
		{Code: `function f(s: string) { re.test(s); const re = /^foo/; }`},
	}, []rule_tester.InvalidTestCase{
		{
			Code:   `declare const s: string; s[0] === 'a';`,
			Output: []string{`declare const s: string; s.startsWith('a');`},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
		},
		{
			Code:   `declare const s: string; s[s.length - 1] === 'a';`,
			Output: []string{`declare const s: string; s.endsWith('a');`},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferEndsWith"}},
		},
		{
			Code:   `declare const s: string; s.charAt(0) === 'a';`,
			Output: []string{`declare const s: string; s.startsWith('a');`},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
		},
		{
			Code:   `declare const s: string; s.charAt(s.length - 1) === 'a';`,
			Output: []string{`declare const s: string; s.endsWith('a');`},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferEndsWith"}},
		},
		{
			Code:   `declare const s: string; s.slice(0, 3) === 'abc';`,
			Output: []string{`declare const s: string; s.startsWith('abc');`},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
		},
		{
			Code:   `declare const s: string; s.slice(-3) === 'abc';`,
			Output: []string{`declare const s: string; s.endsWith('abc');`},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferEndsWith"}},
		},
		{
			Code:   `declare const s: string; s.slice(s.length - 3, s.length) === 'abc';`,
			Output: []string{`declare const s: string; s.endsWith('abc');`},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferEndsWith"}},
		},
		{
			Code:   `declare const s: string; s.substring(-3) === 'abc';`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferEndsWith"}},
		},
		{
			Code:   `declare const s: string; s.substring(s.length - 3, s.length) === 'abc';`,
			Output: []string{`declare const s: string; s.endsWith('abc');`},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferEndsWith"}},
		},
		{
			Code:   `declare const s: string; s.lastIndexOf('abc') === s.length - 3;`,
			Output: []string{`declare const s: string; s.endsWith('abc');`},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferEndsWith"}},
		},
		{
			Code:   `declare const s: string; s.match(/^foo/) === null;`,
			Output: []string{`declare const s: string; !s.startsWith("foo");`},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
		},
		// Exported anchored regex reports without autofix (preserves binding safety).
		{
			Code:   `export const re = /^foo/; declare const s: string; re.test(s);`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
		},
		// Non-exported anchored regex reports with autofix.
		{
			Code:   `const re = /^foo/; declare const s: string; re.test(s);`,
			Output: []string{`const re = /^foo/; declare const s: string; s.startsWith("foo");`},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "preferStartsWith"}},
		},
	})
}

func TestRegExpFixSafetyDeferredUnderEditDemandAndSuppression(t *testing.T) {
	const unsuppressedCode = `const re1 = /^foo/;
const re2 = /bar$/;
function check(s: string) {
  re1.test(s);
  s.match(re2) === null;
}
`
	const expectedFixed = `const re1 = /^foo/;
const re2 = /bar$/;
function check(s: string) {
  s.startsWith("foo");
  !s.endsWith("bar");
}
`
	const suppressedCode = `const re1 = /^foo/;
const re2 = /bar$/;
function check(s: string) {
  // eslint-disable-next-line @typescript-eslint/prefer-string-starts-ends-with
  re1.test(s);
  // eslint-disable-next-line @typescript-eslint/prefer-string-starts-ends-with
  s.match(re2) === null;
}
`

	runCase := func(t *testing.T, fileName, code string, demand rule.EditDemand) (*ruleHelper, []rule.RuleDiagnostic) {
		t.Helper()
		helper := rule_tester.NewProgramHelper(fixtures.GetRootDir())
		prog, sourceFile, err := helper.CreateTestProgram(code, fileName, "tsconfig.json")
		if err != nil {
			t.Fatal(err)
		}

		var h *ruleHelper
		var diagnostics []rule.RuleDiagnostic
		engine.LintSingleFile(engine.LintSingleFileOptions{
			Program:     lintprogram.NewFromCompiler(prog),
			File:        sourceFile.FileName().AsString(),
			HasTypeInfo: true,
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name:     PreferStringStartsEndsWithRule.Name,
					Severity: rule.SeverityError,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						h = &ruleHelper{ctx: ctx}
						return rule.RuleListeners{
							ast.KindBinaryExpression: func(node *ast.Node) {
								binary := node.AsBinaryExpression()
								if binary == nil || binary.Left == nil {
									return
								}
								if ci, ok := getCallInfo(binary.Left); ok && ci.methodName == "match" {
									h.checkMatch(binary.Left, binary.Right, binary.OperatorToken.Kind, ci)
								}
							},
							ast.KindCallExpression: func(node *ast.Node) {
								h.checkRegExpTest(node)
							},
						}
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
		return h, diagnostics
	}

	for _, tc := range []struct {
		name   string
		demand rule.EditDemand
	}{
		{name: "diagnostics-only", demand: rule.EditDemandNone},
		{name: "suggestions-only", demand: rule.EditDemandSuggestion},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, diags := runCase(t, "deferred-"+tc.name+".ts", unsuppressedCode, tc.demand)
			if len(diags) != 2 {
				t.Fatalf("diagnostics = %d, want 2", len(diags))
			}
			if diags[0].Message.Id != "preferStartsWith" || diags[1].Message.Id != "preferEndsWith" {
				t.Fatalf("message ids = [%q, %q], want [preferStartsWith, preferEndsWith]", diags[0].Message.Id, diags[1].Message.Id)
			}
			for i, d := range diags {
				if d.FixesPtr != nil {
					t.Errorf("diagnostic %d unexpectedly attached fixes under %s", i, tc.name)
				}
			}
			if h.escapeRefScans != 0 {
				t.Errorf("escapeRefScans = %d, want 0 under %s", h.escapeRefScans, tc.name)
			}
			if h.precedingStmtChecks != 0 {
				t.Errorf("precedingStmtChecks = %d, want 0 under %s", h.precedingStmtChecks, tc.name)
			}
		})
	}

	t.Run("suppressed-under-all-edits", func(t *testing.T) {
		h, diags := runCase(t, "deferred-suppressed.ts", suppressedCode, rule.EditDemandAll)
		if len(diags) != 0 {
			t.Fatalf("diagnostics = %d, want 0", len(diags))
		}
		if h.escapeRefScans != 0 {
			t.Errorf("escapeRefScans = %d, want 0 for suppressed diagnostics", h.escapeRefScans)
		}
		if h.precedingStmtChecks != 0 {
			t.Errorf("precedingStmtChecks = %d, want 0 for suppressed diagnostics", h.precedingStmtChecks)
		}
	})

	t.Run("autofix-demanded", func(t *testing.T) {
		h, diags := runCase(t, "deferred-autofix.ts", unsuppressedCode, rule.EditDemandAutofix)
		if len(diags) != 2 {
			t.Fatalf("diagnostics = %d, want 2", len(diags))
		}
		if diags[0].Message.Id != "preferStartsWith" || diags[1].Message.Id != "preferEndsWith" {
			t.Fatalf("message ids = [%q, %q], want [preferStartsWith, preferEndsWith]", diags[0].Message.Id, diags[1].Message.Id)
		}
		if h.escapeRefScans == 0 {
			t.Errorf("escapeRefScans = 0, want > 0 when autofixes are requested")
		}
		if h.precedingStmtChecks == 0 {
			t.Errorf("precedingStmtChecks = 0, want > 0 when autofixes are requested")
		}
		fixed, _, applied := engine.ApplyRuleFixes(unsuppressedCode, diags)
		if !applied {
			t.Fatal("expected autofixes to be applied")
		}
		if fixed != expectedFixed {
			t.Fatalf("fixed output:\n%s\nwant:\n%s", fixed, expectedFixed)
		}
	})
}
