package no_dupe_else_if

import (
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestNoDupeElseIfExtras(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoDupeElseIfRule,
		[]rule_tester.ValidTestCase{
			// Different string quote styles produce different literal tokens.
			{Code: `if (a === 'x') {} else if (a === "x") {}`},
			// Different regex flags produce different regex tokens.
			{Code: `if (/a/g.test(x)) {} else if (/a/i.test(x)) {}`},
			// Different numeric literal spellings stay distinct under token comparison.
			{Code: `if (a === 1) {} else if (a === 0x1) {}`},
			{Code: `if (a === 1) {} else if (a === 1.0) {}`},
			{Code: `if (a === 1000) {} else if (a === 1_000) {}`},
			{Code: `if (a === 1n) {} else if (a === 0x1n) {}`},
			// Nested parentheses remain visible tokens inside compound expressions.
			{Code: `if ((a) + b) {} else if (a + b) {}`},
		},
		[]rule_tester.InvalidTestCase{
			// Comments and whitespace trivia are ignored when comparing tokens.
			{
				Code: `if (a /* c1 */ === b) {} else if (a === /* c2 */ b) {}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpected", Line: 1, Column: 35},
				},
			},
			{
				Code: "if (a\n===\nb) {} else if (a === b) {}",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpected", Line: 3, Column: 16},
				},
			},
			// Identical string, regex, number, and template token streams are duplicates.
			{
				Code: `if (a === 'x') {} else if (a === 'x') {}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpected", Line: 1, Column: 28},
				},
			},
			{
				Code: `if (/a/g.test(x)) {} else if (/a/g.test(x)) {}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpected", Line: 1, Column: 31},
				},
			},
			{
				Code: `if (a === 0x1) {} else if (a === 0x1) {}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpected", Line: 1, Column: 28},
				},
			},
			{
				Code: "if (`a${x}`) {} else if (`a${x}`) {}",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpected", Line: 1, Column: 26},
				},
			},
		},
	)
}
