package prefer_string_starts_ends_with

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

func BenchmarkPreferStringStartsEndsWithHot(b *testing.B) {
	var sb strings.Builder
	sb.WriteString("declare const arr: number[];\n")
	sb.WriteString("declare const s: string;\n")
	sb.WriteString("declare const obj: { get(n: number): number };\n")
	sb.WriteString("export const nonAnchored = /abc[0-9]+/;\n")
	sb.WriteString("function check(i: number, x: number, y: string) {\n")
	for i := range 100 {
		fmt.Fprintf(&sb,
			"  if (arr[i] === %d && obj.get(%d) === x && s.slice(1, 3) === y && s.lastIndexOf('a') === -1 && /\\d+/.test(s) && nonAnchored.test(s)) { return %d; }\n",
			i, i, i,
		)
	}
	sb.WriteString("  return 0;\n}\n")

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
					Name:     PreferStringStartsEndsWithRule.Name,
					Severity: rule.SeverityError,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						return PreferStringStartsEndsWithRule.Run(ctx, nil)
					},
				}}
			},
			Consumer: rule.DiagnosticConsumer{Demand: rule.EditDemandNone},
		})
	}
}
