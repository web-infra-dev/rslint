package no_iterator

import (
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestNoIteratorExtras(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoIteratorRule,
		[]rule_tester.ValidTestCase{
			{Code: `var a = obj.iterator;`},
		},
		[]rule_tester.InvalidTestCase{
			// Escaped identifiers and computed string keys must not be bypassed.
			{
				Code: `obj["\x5f_iterator__"] = function() {};`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noIterator", Line: 1, Column: 1},
				},
			},
			{
				Code: `obj.\u005f_iterator__ = function() {};`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "noIterator", Line: 1, Column: 1},
				},
			},
		},
	)
}
