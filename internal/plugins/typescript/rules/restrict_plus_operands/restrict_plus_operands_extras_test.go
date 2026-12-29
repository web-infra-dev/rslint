package restrict_plus_operands

import (
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestRestrictPlusOperandsDefaultCompiledStringLike(t *testing.T) {
	if got, want := defaultCompiledOptions.stringLike, formatStringLike(defaultCompiledOptions.opts); got != want {
		t.Fatalf("defaultCompiledOptions.stringLike = %q, want %q", got, want)
	}
}

func TestRestrictPlusOperandsLiteralFastPathExtras(t *testing.T) {
	strictOpts := map[string]any{
		"allowAny":             false,
		"allowBoolean":         false,
		"allowNullish":         false,
		"allowNumberAndString": false,
		"allowRegExp":          false,
	}

	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &RestrictPlusOperandsRule, []rule_tester.ValidTestCase{
		// Same-kind literal pairs are valid under the strictest option set.
		{Code: `const a = 1 + 2;`, Options: strictOpts},
		{Code: `const a = (1) + ((2));`, Options: strictOpts},
		{Code: `const a = 'x' + 'y';`, Options: strictOpts},
		{Code: "const a = `x` + 'y';", Options: strictOpts},
		{Code: "const a = `x` + `y`;", Options: strictOpts},
		{Code: `const a = ('x') + ('y');`, Options: strictOpts},
		{Code: `const a = 1n + 2n;`, Options: strictOpts},
		{Code: `const a = (1n) + (2n);`, Options: strictOpts},
		{Code: `let x = 1; x += 2;`, Options: strictOpts},
		{
			Code: `let x = 'a'; x += 1;`,
			Options: map[string]any{
				"allowNumberAndString":    false,
				"skipCompoundAssignments": true,
			},
		},
	}, []rule_tester.InvalidTestCase{
		// Mixed literal pairs must still report.
		{
			Code:    `const a = 'x' + 1;`,
			Options: strictOpts,
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "mismatched"}},
		},
		{
			Code:    "const a = `x` + 1;",
			Options: strictOpts,
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "mismatched"}},
		},
		{
			Code:    `const a = 1 + 'x';`,
			Options: strictOpts,
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "mismatched"}},
		},
		{
			Code:    `const a = 'x' + 1n;`,
			Options: strictOpts,
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "mismatched"}},
		},
		{
			Code:    `const a = 1 + 1n;`,
			Options: strictOpts,
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "bigintAndNumber"}},
		},
		{
			Code:    `const a = (1) + (1n);`,
			Options: strictOpts,
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "bigintAndNumber"}},
		},
		// Assertion-wrapped literals must not bypass type checking.
		{
			Code:    `const a = 1 + (2 as unknown);`,
			Options: strictOpts,
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "invalid"}},
		},
		{
			Code:    `const a = 'x' + ('y' as any);`,
			Options: strictOpts,
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "invalid"}},
		},
		// Compound assignment with skipCompoundAssignments: false.
		{
			Code:    `let x = 'a'; x += 1;`,
			Options: strictOpts,
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "mismatched"}},
		},
	})
}
