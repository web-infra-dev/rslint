package related_getter_setter_pairs

import (
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestRelatedGetterSetterPairsExtras(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &RelatedGetterSetterPairsRule, []rule_tester.ValidTestCase{
		// Plain interfaces, type literals, classes, and class expressions without accessors.
		{Code: `
interface Empty {}
interface Single { a: string; }
interface Plain { a: string; b: number; m(): void; }
type Lit = { a: string; b: number };
class PlainClass { a = 1; b = 2; run() {} }
const ExprClass = class { x = 1; y = 2; };
`},
		// Setter declared before getter (matching types).
		{Code: `
class C {
  set value(v: string | number) {}
  get value(): string { return ''; }
}
const Expr = class {
  set value(v: string | number) {}
  get value(): string { return ''; }
};
interface I {
  set value(v: string | number);
  get value(): string;
}
type T = {
  set value(v: string | number);
  get value(): string;
};
`},
	}, []rule_tester.InvalidTestCase{
		// Setter declared before getter (mismatching types) across class, class expression, interface, type literal.
		{
			Code: `
class C {
  set value(v: number) {}
  get value(): string { return ''; }
}
`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "mismatch", Line: 4, Column: 16}},
		},
		{
			Code: `
const Expr = class {
  set value(v: number) {}
  get value(): string { return ''; }
};
`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "mismatch", Line: 4, Column: 16}},
		},
		{
			Code: `
interface I {
  set value(v: number);
  get value(): string;
}
`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "mismatch", Line: 4, Column: 16}},
		},
		{
			Code: `
type T = {
  set value(v: number);
  get value(): string;
};
`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "mismatch", Line: 4, Column: 16}},
		},
		// Multiple accessor pairs in one class: one valid, two invalid (getter-first and setter-first).
		{
			Code: `
class Multi {
  get ok(): string { return ''; }
  set ok(v: string | number) {}
  get bad1(): string { return ''; }
  set bad1(v: number) {}
  set bad2(v: boolean) {}
  get bad2(): number { return 0; }
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "mismatch", Line: 5, Column: 15},
				{MessageId: "mismatch", Line: 8, Column: 15},
			},
		},
	})
}
