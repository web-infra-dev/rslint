package max_lines

import (
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestMaxLinesExtras(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&MaxLinesRule,
		[]rule_tester.ValidTestCase{
			// Files already at or under max must still pass with skipComments and skipBlankLines.
			{
				Code:    "// header\n\nconst a = 1;\n",
				Options: []any{map[string]any{"max": 3, "skipComments": true, "skipBlankLines": true}},
			},
			// max: 0 with only blank lines and comments stays valid when both skips are enabled.
			{
				Code:    "// comment\n\n",
				Options: []any{map[string]any{"max": 0, "skipComments": true, "skipBlankLines": true}},
			},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code:    "const a = 1;\n",
				Options: []any{map[string]any{"max": 0, "skipComments": true, "skipBlankLines": true}},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "exceed", Line: 1, Column: 1},
				},
			},
		},
	)
}
