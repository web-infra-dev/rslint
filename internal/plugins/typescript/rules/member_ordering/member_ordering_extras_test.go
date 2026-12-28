package member_ordering

import (
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestMemberOrderingExtras(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &MemberOrderingRule, []rule_tester.ValidTestCase{
		// Single-member type literals, interfaces, and classes are trivially ordered.
		{Code: `type Single = { a: string };`},
		{Code: `type SingleOptional = { a?: string };`, Options: map[string]interface{}{"default": map[string]interface{}{"optionalityOrder": "required-first"}}},
		{Code: `interface SingleIface { foo(): void; }`},
		{Code: `class SingleClass { method() {} }`},
		{Code: `class SemicolonOnlyOneMember { ; a: string = ""; ; }`},
		// Custom order array with readonly-field fallback, decorated, static, and #private groups.
		{
			Code: `
declare function dec(target: any, key: string): void;
class CustomValid {
  #priv = 1;
  private readonly ro = 2;
  @dec
  public decField = 3;
  static make() {}
  public run() {}
}
`,
			Options: map[string]interface{}{
				"default": []interface{}{
					"#private-field",
					"private-readonly-field",
					"public-decorated-field",
					"static-method",
					"public-instance-method",
				},
			},
		},
	}, []rule_tester.InvalidTestCase{
		// Custom order array violation with grouped ranks.
		{
			Code: `
class CustomInvalid {
  public run() {}
  #priv = 1;
}
`,
			Options: map[string]interface{}{
				"default": []interface{}{
					[]interface{}{"#private-field", "private-field"},
					"public-instance-method",
				},
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "incorrectGroupOrder", Line: 4, Column: 3},
			},
		},
		// Custom order with alphabetical sorting on type literals with >=2 members.
		{
			Code: `type Pair = { b: number; a: string };`,
			Options: map[string]interface{}{
				"typeLiterals": map[string]interface{}{
					"memberTypes": []interface{}{"field"},
					"order":       "alphabetically",
				},
			},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "incorrectOrder", Line: 1, Column: 26},
			},
		},
	})
}
