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
			// Computed key read before destructuring write counts as readBeforeAssign.
			{
				Code:    `let a; ({[a]: a} = obj);`,
				Options: []any{map[string]any{"ignoreReadBeforeAssign": true}},
			},
			// Pre-declaration write followed by post-declaration read still honors ignoreReadBeforeAssign.
			{
				Code:    `a = 1; let a; console.log(a);`,
				Options: []any{map[string]any{"ignoreReadBeforeAssign": true}},
			},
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
