package no_unsafe_unary_minus

import (
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestNoUnsafeUnaryMinusLiteralFastPathExtras(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoUnsafeUnaryMinusRule, []rule_tester.ValidTestCase{
		{Code: `-0;`},
		{Code: `-0x10;`},
		{Code: `-1.5e2;`},
		{Code: `-(42);`},
		{Code: `-((42));`},
		{Code: `-(42n);`},
		{Code: `-((42n));`},
	}, []rule_tester.InvalidTestCase{
		// Assertion-wrapped literals must not bypass type checking.
		{
			Code:   `-(42 as unknown);`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unaryMinus"}},
		},
		{
			Code:   `-(42n as unknown);`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unaryMinus"}},
		},
		{
			Code:   `-('1');`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unaryMinus"}},
		},
		{
			Code:   `-true;`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unaryMinus"}},
		},
		{
			Code:   `-null;`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unaryMinus"}},
		},
		{
			Code:   `-undefined;`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unaryMinus"}},
		},
	})
}
