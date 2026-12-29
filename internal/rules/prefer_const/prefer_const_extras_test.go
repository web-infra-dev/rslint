package prefer_const

import (
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestPreferConstExtras(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&PreferConstRule,
		[]rule_tester.ValidTestCase{
			// Substring matches like "delete" / "palette" / "complete" do not trigger listeners.
			{Code: `const palette = { complete: true }; delete palette.complete;`},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code:   `let[a] = [1];`,
				Output: []string{`const[a] = [1];`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "useConst", Line: 1, Column: 5},
				},
			},
		},
	)
}
