package no_dupe_class_members

import (
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestNoDupeClassMembersExtras(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoDupeClassMembersRule,
		[]rule_tester.ValidTestCase{
			{Code: `class Empty {}`},
			{Code: `class Single { foo() {} }`},
			{Code: `class BuiltinNames { toString() {} __proto__() {} }`},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code: `class BuiltinDupes { toString() {} toString() {} }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpected", Line: 1, Column: 36},
				},
			},
			{
				Code: `class ProtoDupes { __proto__() {} __proto__() {} }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpected", Line: 1, Column: 35},
				},
			},
		},
	)
}
