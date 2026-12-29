package non_nullable_type_assertion_style

import (
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestNonNullableTypeAssertionStyleExtras(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NonNullableTypeAssertionStyleRule,
		[]rule_tester.ValidTestCase{
			// Mutually cyclic type-parameter constraints must terminate without
			// stack overflow and conservatively treat the circular type parameter
			// as potentially nullable.
			{Code: `
function f<T extends U | string, U extends T | string>(x: T | undefined): T {
  return x as T;
}
`},
			{Code: `
function f<
  T extends U | string,
  U extends V | number,
  V extends T | boolean,
>(x: T | undefined): T {
  return x as T;
}
`},
			{Code: `
function f<T extends U | undefined, U extends T | string>(x: T | undefined): T {
  return x as T;
}
`},
			{Code: `
function f<T extends T | string>(x: T | undefined): T {
  return x as T;
}
`},
		},
		[]rule_tester.InvalidTestCase{
			// Non-cyclic diamond DAG of non-nullable constraints must still report
			// preferNonNullAssertion (active-path cycle tracking must not confuse
			// shared DAG nodes with cycles).
			{
				Code: `
function f<C extends string, A extends C, B extends C, T extends A | B>(
  x: T | undefined,
): T {
  return x as T;
}
`,
				Output: []string{`
function f<C extends string, A extends C, B extends C, T extends A | B>(
  x: T | undefined,
): T {
  return x!;
}
`},
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "preferNonNullAssertion",
						Line:      5,
						Column:    10,
						EndLine:   5,
						EndColumn: 16,
					},
				},
			},
		},
	)
}
