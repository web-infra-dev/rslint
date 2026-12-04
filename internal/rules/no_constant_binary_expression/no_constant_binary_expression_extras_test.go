package no_constant_binary_expression

import (
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

// ESLint reports the operand that makes the expression constant, and ESTree
// has no parentheses around it. Expectations were checked against ESLint
// 10.16.0.
func TestNoConstantBinaryExpressionExtrasReportedOperand(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoConstantBinaryExpressionRule,
		[]rule_tester.ValidTestCase{
			{Code: `true === !x`},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code: `({ value: x }) ?? y`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "constantShortCircuit", Message: "Unexpected constant nullishness on the left-hand side of a `??` expression.", Line: 1, Column: 2, EndLine: 1, EndColumn: 14},
				},
			},
			{
				Code: `x === ({ value: y })`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "alwaysNew", Message: "Unexpected comparison to newly constructed object. These two values can never be equal.", Line: 1, Column: 8, EndLine: 1, EndColumn: 20},
				},
			},
			{
				Code: `({}) == ([])`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "bothAlwaysNew", Message: "Unexpected comparison of two newly constructed objects. These two values can never be equal.", Line: 1, Column: 2, EndLine: 1, EndColumn: 4},
				},
			},
			{
				Code: `(true) && x`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "constantShortCircuit", Message: "Unexpected constant truthiness on the left-hand side of a `&&` expression.", Line: 1, Column: 2, EndLine: 1, EndColumn: 6},
				},
			},
			{
				Code: `x + y == null`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "constantBinaryOperand", Message: "Unexpected constant binary expression. Compares constantly with the right-hand side of the `==`.", Line: 1, Column: 1, EndLine: 1, EndColumn: 6},
				},
			},
			{
				Code: `null == x + y`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "constantBinaryOperand", Message: "Unexpected constant binary expression. Compares constantly with the left-hand side of the `==`.", Line: 1, Column: 9, EndLine: 1, EndColumn: 14},
				},
			},
			{
				Code: `(x + y) === undefined`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "constantBinaryOperand", Message: "Unexpected constant binary expression. Compares constantly with the right-hand side of the `===`.", Line: 1, Column: 2, EndLine: 1, EndColumn: 7},
				},
			},
		},
	)
}
