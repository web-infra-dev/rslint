package use_isnan

import (
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestUseIsNaNExtras(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&UseIsNaNRule,
		[]rule_tester.ValidTestCase{
			// Pre-filter matches conservatively on strings/comments containing "NaN",
			// and the comparison listener still reports nothing.
			{Code: `value === "NaN";`},
			{Code: `/* NaN */ value === other;`},
			// Files referencing Number without any NaN spelling skip listeners completely.
			{Code: `const n = Number(value); n === 0;`},
			// Shadowed Number with escaped computed property name.
			{Code: `const Number = { NaN: 0 }; value === Number["\x4eaN"];`},
		},
		[]rule_tester.InvalidTestCase{
			// Computed Number["NaN"] with hex, unicode, octal, identity, and line-continuation escapes.
			{
				Code:   `x === Number["\x4eaN"];`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "comparisonWithNaN", Line: 1, Column: 1}},
			},
			{
				Code:   `x === Number["\u004eaN"];`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "comparisonWithNaN", Line: 1, Column: 1}},
			},
			{
				Code:   `x === Number["\u{4e}aN"];`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "comparisonWithNaN", Line: 1, Column: 1}},
			},
			{
				Code:   `x === Number["Na\x4e"];`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "comparisonWithNaN", Line: 1, Column: 1}},
			},
			{
				Code:   "x === Number[\"Na\\\nN\"];",
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "comparisonWithNaN", Line: 1, Column: 1}},
			},
			{
				Code:   `x === Number?.["\x4eaN"];`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "comparisonWithNaN", Line: 1, Column: 1}},
			},
			{
				Code:   `x === \u004eaN;`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "comparisonWithNaN", Line: 1, Column: 1}},
			},
			{
				Code: `switch (Number["\x4eaN"]) { case Number["\u004eaN"]: break; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "switchNaN", Line: 1, Column: 1},
					{MessageId: "caseNaN", Line: 1, Column: 29},
				},
			},
			{
				Code:    `arr.indexOf(Number["\x4eaN"]);`,
				Options: []any{map[string]any{"enforceForIndexOf": true}},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "indexOfNaN", Line: 1, Column: 1}},
			},
		},
	)
}
