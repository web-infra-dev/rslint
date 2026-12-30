package prefer_const

import (
	"fmt"
	"strings"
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

func TestPreferConstBatchedReadBeforeAssign(t *testing.T) {
	const count = 256
	var allRead strings.Builder
	var mixed strings.Builder
	var expectedMixedErrors []rule_tester.InvalidTestCaseError
	var expectedDefaultErrors []rule_tester.InvalidTestCaseError

	allRead.WriteString("declare function read(x: unknown): void;\n")
	mixed.WriteString("declare function read(x: unknown): void;\n")
	line := 2
	for i := range count {
		fmt.Fprintf(&allRead, "let v%d; read(v%d); v%d = 1;\n", i, i, i)
		if i%2 == 0 {
			fmt.Fprintf(&mixed, "let v%d; read(v%d); v%d = 1;\n", i, i, i)
			// With ignoreReadBeforeAssign=false, read-before-assign reports on the declaration name.
			expectedDefaultErrors = append(expectedDefaultErrors, rule_tester.InvalidTestCaseError{
				MessageId: "useConst",
				Line:      line,
				Column:    5,
			})
		} else {
			fmt.Fprintf(&mixed, "let v%d; v%d = 1;\n", i, i)
			writeCol := len(fmt.Sprintf("let v%d; ", i)) + 1
			errItem := rule_tester.InvalidTestCaseError{
				MessageId: "useConst",
				Line:      line,
				Column:    writeCol,
			}
			expectedMixedErrors = append(expectedMixedErrors, errItem)
			expectedDefaultErrors = append(expectedDefaultErrors, errItem)
		}
		line++
	}

	// Multi-scope case: uninitialized single-write `let`s across sibling and nested blocks.
	multiScope := `declare function read(x: unknown): void;
function f() {
  let outerRead;
  {
    let innerUnread;
    innerUnread = 1;
    let innerRead;
    read(innerRead);
    innerRead = 2;
  }
  read(outerRead);
  outerRead = 3;
}`

	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&PreferConstRule,
		[]rule_tester.ValidTestCase{
			{
				Code:    allRead.String(),
				Options: []any{map[string]any{"ignoreReadBeforeAssign": true}},
			},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code:    mixed.String(),
				Options: []any{map[string]any{"ignoreReadBeforeAssign": true}},
				Errors:  expectedMixedErrors,
			},
			{
				Code:   mixed.String(),
				Errors: expectedDefaultErrors,
			},
			{
				Code:    multiScope,
				Options: []any{map[string]any{"ignoreReadBeforeAssign": true}},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "useConst", Line: 6, Column: 5},
				},
			},
		},
	)
}
