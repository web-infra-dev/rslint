package no_template_curly_in_string

import (
	"regexp"
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestNoTemplateCurlyInStringExtras(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoTemplateCurlyInStringRule,
		[]rule_tester.ValidTestCase{
			{Code: `""`},
			{Code: `"${}"`},
			{Code: `"${}${}"`},
			{Code: `"${"`},
			{Code: `"}"`},
			{Code: `"}${}"`},
			{Code: `"\u0024{}"`},
			{Code: "`hello ${a}`"},
		},
		[]rule_tester.InvalidTestCase{
			// Escaped dollar/brace sequences decode in StringLiteral.Text to `${...}`,
			// so matching must operate on the decoded literal text rather than raw source.
			{
				Code: `"\u0024{a}"`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedTemplateExpression", Line: 1, Column: 1},
				},
			},
			{
				Code: `"\x24{a}"`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedTemplateExpression", Line: 1, Column: 1},
				},
			},
			{
				Code: `"$\u007ba}"`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedTemplateExpression", Line: 1, Column: 1},
				},
			},
			{
				Code: `"\u{24}{a}"`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedTemplateExpression", Line: 1, Column: 1},
				},
			},
			{
				Code: `"${\u0061}"`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedTemplateExpression", Line: 1, Column: 1},
				},
			},
			// Empty `${}` followed by a non-empty `${a}` still matches.
			{
				Code: `"${}${a}"`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedTemplateExpression", Line: 1, Column: 1},
				},
			},
			{
				Code: `"$${a}"`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedTemplateExpression", Line: 1, Column: 1},
				},
			},
			{
				Code: `"${${a}}"`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedTemplateExpression", Line: 1, Column: 1},
				},
			},
			{
				Code: `"${a\nb}"`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedTemplateExpression", Line: 1, Column: 1},
				},
			},
			{
				Code: `"\\${a}"`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpectedTemplateExpression", Line: 1, Column: 1},
				},
			},
		},
	)
}

func TestContainsTemplateCurlyMatchesRegexp(t *testing.T) {
	t.Parallel()
	re := regexp.MustCompile(`\$\{[^}]+\}`)
	cases := []string{
		"",
		"$",
		"{",
		"}",
		"${",
		"${}",
		"${}${}${}",
		"${}${a}",
		"${a",
		"}${a}",
		"$${a}",
		"${${a}}",
		"${\n}",
		"${é}",
		"${ }",
		"prefix ${x} suffix",
		"no braces at all",
		"${}${}${a",
	}
	for _, input := range cases {
		if got, want := containsTemplateCurly(input), re.MatchString(input); got != want {
			t.Errorf("containsTemplateCurly(%q) = %v, want %v", input, got, want)
		}
	}
}
