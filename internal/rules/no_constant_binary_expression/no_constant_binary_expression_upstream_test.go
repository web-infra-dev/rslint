package no_constant_binary_expression

import (
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

// checkRelationalComparisons cases from ESLint v10.8.1
// tests/lib/rules/no-constant-binary-expression.js. The rest of the upstream
// suite is still covered by no_constant_binary_expression_test.go.
func TestNoConstantBinaryExpressionUpstreamRelational(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoConstantBinaryExpressionRule,
		[]rule_tester.ValidTestCase{
			{Code: `5 < 10`},
			{Code: `5 <= 10`},
			{Code: `10 > 5`},
			{Code: `10 >= 5`},
			{Code: `'a' < 'b'`},
			{Code: `undefined >= 5`},
			{Code: "`` < ``"},
			{Code: `1n < 2n`},
			{Code: `null >= 5`},
			{Code: `5 < 10`, Options: []any{map[string]any{"checkRelationalComparisons": false}}},
			{Code: `x < 5`, Options: []any{map[string]any{"checkRelationalComparisons": true}}},
			{Code: `5 < x`, Options: []any{map[string]any{"checkRelationalComparisons": true}}},
			{Code: `x > y`, Options: []any{map[string]any{"checkRelationalComparisons": true}}},
			{Code: `x >= undefined`, Options: []any{map[string]any{"checkRelationalComparisons": true}}},
			{Code: "`${x}` < 5", Options: []any{map[string]any{"checkRelationalComparisons": true}}},
			{Code: "5 > `${x}`", Options: []any{map[string]any{"checkRelationalComparisons": true}}},
			{Code: `~x < 10`, Options: []any{map[string]any{"checkRelationalComparisons": true}}},
			{Code: `-x >= 5`, Options: []any{map[string]any{"checkRelationalComparisons": true}}},
			{Code: `x < /a/`, Options: []any{map[string]any{"checkRelationalComparisons": true}}},
			{Code: `/a/ >= x`, Options: []any{map[string]any{"checkRelationalComparisons": true}}},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code:    `5 < 10`,
				Options: []any{map[string]any{"checkRelationalComparisons": true}},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "constantRelationalComparison", Message: "Unexpected constant relational comparison. Both sides of the `<` are literal values.", Line: 1, Column: 1, EndLine: 1, EndColumn: 7},
				},
			},
			{
				Code:    `5 <= 10`,
				Options: []any{map[string]any{"checkRelationalComparisons": true}},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "constantRelationalComparison", Message: "Unexpected constant relational comparison. Both sides of the `<=` are literal values.", Line: 1, Column: 1, EndLine: 1, EndColumn: 8},
				},
			},
			{
				Code:    `10 > 5`,
				Options: []any{map[string]any{"checkRelationalComparisons": true}},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "constantRelationalComparison", Message: "Unexpected constant relational comparison. Both sides of the `>` are literal values.", Line: 1, Column: 1, EndLine: 1, EndColumn: 7},
				},
			},
			{
				Code:    `10 >= 5`,
				Options: []any{map[string]any{"checkRelationalComparisons": true}},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "constantRelationalComparison", Message: "Unexpected constant relational comparison. Both sides of the `>=` are literal values.", Line: 1, Column: 1, EndLine: 1, EndColumn: 8},
				},
			},
			{
				Code:    `'a' < 'b'`,
				Options: []any{map[string]any{"checkRelationalComparisons": true}},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "constantRelationalComparison", Message: "Unexpected constant relational comparison. Both sides of the `<` are literal values.", Line: 1, Column: 1, EndLine: 1, EndColumn: 10},
				},
			},
			{
				Code:    `true >= false`,
				Options: []any{map[string]any{"checkRelationalComparisons": true}},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "constantRelationalComparison", Message: "Unexpected constant relational comparison. Both sides of the `>=` are literal values.", Line: 1, Column: 1, EndLine: 1, EndColumn: 14},
				},
			},
			{
				Code:    `undefined < 5`,
				Options: []any{map[string]any{"checkRelationalComparisons": true}},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "constantRelationalComparison", Message: "Unexpected constant relational comparison. Both sides of the `<` are literal values.", Line: 1, Column: 1, EndLine: 1, EndColumn: 14},
				},
			},
			{
				Code:    `5 > undefined`,
				Options: []any{map[string]any{"checkRelationalComparisons": true}},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "constantRelationalComparison", Message: "Unexpected constant relational comparison. Both sides of the `>` are literal values.", Line: 1, Column: 1, EndLine: 1, EndColumn: 14},
				},
			},
			{
				Code:    "`` < ``",
				Options: []any{map[string]any{"checkRelationalComparisons": true}},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "constantRelationalComparison", Message: "Unexpected constant relational comparison. Both sides of the `<` are literal values.", Line: 1, Column: 1, EndLine: 1, EndColumn: 8},
				},
			},
			{
				Code:    "`` >= 5",
				Options: []any{map[string]any{"checkRelationalComparisons": true}},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "constantRelationalComparison", Message: "Unexpected constant relational comparison. Both sides of the `>=` are literal values.", Line: 1, Column: 1, EndLine: 1, EndColumn: 8},
				},
			},
			{
				Code:    "`foo` < `bar`",
				Options: []any{map[string]any{"checkRelationalComparisons": true}},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "constantRelationalComparison", Message: "Unexpected constant relational comparison. Both sides of the `<` are literal values.", Line: 1, Column: 1, EndLine: 1, EndColumn: 14},
				},
			},
			{
				Code:    `1n < 2n`,
				Options: []any{map[string]any{"checkRelationalComparisons": true}},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "constantRelationalComparison", Message: "Unexpected constant relational comparison. Both sides of the `<` are literal values.", Line: 1, Column: 1, EndLine: 1, EndColumn: 8},
				},
			},
			{
				Code:    `null >= 5`,
				Options: []any{map[string]any{"checkRelationalComparisons": true}},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "constantRelationalComparison", Message: "Unexpected constant relational comparison. Both sides of the `>=` are literal values.", Line: 1, Column: 1, EndLine: 1, EndColumn: 10},
				},
			},
			{
				Code:    `-5 < 10`,
				Options: []any{map[string]any{"checkRelationalComparisons": true}},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "constantRelationalComparison", Message: "Unexpected constant relational comparison. Both sides of the `<` are literal values.", Line: 1, Column: 1, EndLine: 1, EndColumn: 8},
				},
			},
			{
				Code:    `10 >= +5`,
				Options: []any{map[string]any{"checkRelationalComparisons": true}},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "constantRelationalComparison", Message: "Unexpected constant relational comparison. Both sides of the `>=` are literal values.", Line: 1, Column: 1, EndLine: 1, EndColumn: 9},
				},
			},
			{
				Code:    `~5 <= 10`,
				Options: []any{map[string]any{"checkRelationalComparisons": true}},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "constantRelationalComparison", Message: "Unexpected constant relational comparison. Both sides of the `<=` are literal values.", Line: 1, Column: 1, EndLine: 1, EndColumn: 9},
				},
			},
			{
				Code:    `~1 > ~2`,
				Options: []any{map[string]any{"checkRelationalComparisons": true}},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "constantRelationalComparison", Message: "Unexpected constant relational comparison. Both sides of the `>` are literal values.", Line: 1, Column: 1, EndLine: 1, EndColumn: 8},
				},
			},
			{
				Code:    `/a/ < /b/`,
				Options: []any{map[string]any{"checkRelationalComparisons": true}},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "constantRelationalComparison", Message: "Unexpected constant relational comparison. Both sides of the `<` are literal values.", Line: 1, Column: 1, EndLine: 1, EndColumn: 10},
				},
			},
			{
				Code:    `/a/ >= /b/`,
				Options: []any{map[string]any{"checkRelationalComparisons": true}},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "constantRelationalComparison", Message: "Unexpected constant relational comparison. Both sides of the `>=` are literal values.", Line: 1, Column: 1, EndLine: 1, EndColumn: 11},
				},
			},
		},
	)
}
