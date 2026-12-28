// cspell:ignore onsole
// TestNoConsoleComputedAssignmentKey locks in rule behavior inside an evaluated
// computed property name of a destructuring assignment target. The shared
// traversal contract is covered by internal/linter; this test protects the
// rule's listener-to-diagnostic integration.
package no_console

import (
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestNoConsoleComputedAssignmentKey(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoConsoleRule,
		[]rule_tester.ValidTestCase{
			{
				Code:    `\u0063onsole.warn(value);`,
				Options: []any{map[string]any{"allow": []any{"warn"}}},
			},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code: `({ [(() => { console.log(value); })()]: target } = source);`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpected", Line: 1, Column: 14, EndLine: 1, EndColumn: 25},
				},
			},
			// Escaped identifier must not be bypassed by SourceFileMayHaveIdentifier.
			{
				Code: `\u0063onsole.log(value);`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unexpected", Line: 1, Column: 1, EndLine: 1, EndColumn: 17},
				},
			},
		},
	)
}
