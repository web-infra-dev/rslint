package no_empty_pattern

import (
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestNoEmptyPatternRule(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoEmptyPatternRule,
		[]rule_tester.ValidTestCase{
			{Code: `var {a} = obj;`},
			{Code: `var [a] = arr;`},
			{Code: `var {a = 1} = obj;`},
			{Code: `var [a = 1] = arr;`},
			{Code: `function foo({a}) {}`},
			{Code: `function foo([a]) {}`},
			{Code: `var {a: {b}} = obj;`},
			{Code: `var {a: [b]} = obj;`},
			// allowObjectPatternsAsParameters: direct parameter
			{
				Code:    `function foo({}) {}`,
				Options: []any{map[string]interface{}{"allowObjectPatternsAsParameters": true}},
			},
			// allowObjectPatternsAsParameters: parameter with empty object default
			{
				Code:    `function foo({} = {}) {}`,
				Options: []any{map[string]interface{}{"allowObjectPatternsAsParameters": true}},
			},
			// allowObjectPatternsAsParameters: arrow function
			{
				Code:    `({}) => {}`,
				Options: []any{map[string]interface{}{"allowObjectPatternsAsParameters": true}},
			},
			{
				Code:    `({} = {}) => {}`,
				Options: []any{map[string]interface{}{"allowObjectPatternsAsParameters": true}},
			},
			// Plain object/array literals and defaults in destructuring assignments
			{Code: `const x = {}; const y = [];`},
			{Code: `({ a = {} } = foo);`},
			{Code: `({ a: b = [] } = foo);`},
			{Code: `([,] = foo);`},
			{Code: `for (const a of [{}]) {}`},
			{Code: `({ [{}]: a } = foo);`},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code: `var {} = obj;`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpected", Line: 1, Column: 5},
				},
			},
			{
				Code: `var [] = arr;`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpected", Line: 1, Column: 5},
				},
			},
			{
				Code: `var {a: {}} = obj;`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpected", Line: 1, Column: 9},
				},
			},
			{
				Code: `var {a: []} = obj;`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpected", Line: 1, Column: 9},
				},
			},
			{
				Code: `function foo({}) {}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpected", Line: 1, Column: 14},
				},
			},
			{
				Code: `function foo([]) {}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpected", Line: 1, Column: 14},
				},
			},
			// Arrow function with empty patterns
			{
				Code: `({}) => {}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpected", Line: 1, Column: 2},
				},
			},
			{
				Code: `([]) => {}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpected", Line: 1, Column: 2},
				},
			},
			// allowObjectPatternsAsParameters: non-empty default should still report
			{
				Code:    `function foo({} = {a: 1}) {}`,
				Options: []any{map[string]interface{}{"allowObjectPatternsAsParameters": true}},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpected", Line: 1, Column: 14},
				},
			},
			// allowObjectPatternsAsParameters: non-object default should still report
			{
				Code:    `function foo({} = bar) {}`,
				Options: []any{map[string]interface{}{"allowObjectPatternsAsParameters": true}},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpected", Line: 1, Column: 14},
				},
			},
			// Destructuring assignments and for-in/for-of targets
			{
				Code: `({} = foo);`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpected", Message: "Unexpected empty object pattern.", Line: 1, Column: 2},
				},
			},
			{
				Code: `([] = bar);`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpected", Message: "Unexpected empty array pattern.", Line: 1, Column: 2},
				},
			},
			{
				Code: `({ a: {} } = baz);`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpected", Message: "Unexpected empty object pattern.", Line: 1, Column: 7},
				},
			},
			{
				Code: `({ a: [] } = baz);`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpected", Message: "Unexpected empty array pattern.", Line: 1, Column: 7},
				},
			},
			{
				Code: `for ({} of items) {}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpected", Message: "Unexpected empty object pattern.", Line: 1, Column: 6},
				},
			},
			{
				Code: `for ([] in obj) {}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpected", Message: "Unexpected empty array pattern.", Line: 1, Column: 6},
				},
			},
			{
				Code: `({ a: {} = {} } = foo);`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpected", Message: "Unexpected empty object pattern.", Line: 1, Column: 7},
				},
			},
			{
				Code: `([...[]] = foo);`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpected", Message: "Unexpected empty array pattern.", Line: 1, Column: 6},
				},
			},
		},
	)
}
