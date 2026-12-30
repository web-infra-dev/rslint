// TestOneVarComputedAssignmentKey locks in rule behavior inside an evaluated
// computed property name of a destructuring assignment target. The shared
// traversal contract is covered by internal/linter; this test protects the
// rule's listener-to-diagnostic integration.
package one_var

import (
	"fmt"
	"strings"
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestOneVarComputedAssignmentKey(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&OneVarRule,
		nil,
		[]rule_tester.InvalidTestCase{
			{
				Code: `({ [(() => {
switch (value) { case 1: var first; var second; break; }
})()]: target } = source);`,
				Options: []interface{}{"always"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "combine", Line: 2, Column: 37, EndLine: 2, EndColumn: 48},
				},
			},
		},
	)
}

func TestOneVarLongIfElseIfChain(t *testing.T) {
	const branches = 200
	var varChain strings.Builder
	var letChain strings.Builder
	var varErrors []rule_tester.InvalidTestCaseError

	varChain.WriteString("function f() { ")
	letChain.WriteString("function f() { ")
	for i := range branches {
		if i == 0 {
			fmt.Fprintf(&varChain, "if (c%d) { var v%d = %d; }", i, i, i)
			fmt.Fprintf(&letChain, "if (c%d) { let v%d = %d; }", i, i, i)
		} else {
			fmt.Fprintf(&varChain, " else if (c%d) { var v%d = %d; }", i, i, i)
			fmt.Fprintf(&letChain, " else if (c%d) { let v%d = %d; }", i, i, i)
			varErrors = append(varErrors, rule_tester.InvalidTestCaseError{
				MessageId: "combine",
			})
		}
	}
	varChain.WriteString(" }")
	letChain.WriteString(" }")

	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&OneVarRule,
		[]rule_tester.ValidTestCase{
			{
				Code:    letChain.String(),
				Options: []interface{}{map[string]interface{}{"let": "always"}},
			},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code:    varChain.String(),
				Options: []interface{}{"always"},
				Errors:  varErrors,
			},
		},
	)
}
