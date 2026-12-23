package no_non_null_asserted_nullish_coalescing

import (
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestNoNonNullAssertedNullishCoalescingRule(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoNonNullAssertedNullishCoalescingRule, []rule_tester.ValidTestCase{
		{Code: `foo ?? bar;`},
		{Code: `foo ?? bar!;`},
		{Code: `foo.bazz ?? bar;`},
		{Code: `foo.bazz ?? bar!;`},
		{Code: `foo!.bazz ?? bar;`},
		{Code: `foo!.bazz ?? bar!;`},
		{Code: `foo() ?? bar;`},
		{Code: `foo() ?? bar!;`},
		{Code: `(foo ?? bar)!;`},
		// Variable declared without initializer or definite assignment — no prior assignment
		{Code: `
let x: string;
x! ?? '';
`},
		{Code: `
let x: string;
x ?? '';
`},
		{Code: `
let x!: string;
x ?? '';
`},
		// foo(x) is not an assignment to x
		{Code: `
let x: string;
foo(x);
x! ?? '';
`},
		// Assignment is after the node
		{Code: `
let x: string;
x! ?? '';
x = foo();
`},
		{Code: `
let x: string;
foo(x);
x! ?? '';
x = foo();
`},
		// Initialized but no non-null assertion
		{Code: `
let x = foo();
x ?? '';
`},
		// Function scope
		{Code: `
function foo() {
  let x: string;
  return x ?? '';
}
`},
		{Code: `
let x: string;
function foo() {
  return x ?? '';
}
`},
		// Parenthesized unassigned identifier
		{Code: `
let x: string;
(x)! ?? '';
`},
		{Code: `
let x: string;
((x))! ?? '';
`},
		// Switch case clause scope
		{Code: `
switch (1) {
  case 1:
    let z: string;
    z! ?? '';
    break;
}
`},
		// Declaration positioned after the assertion does not count as prior assignment
		{Code: `
function g() {
  return w! ?? '';
}
let w: string | undefined = 'a';
`},
		// Bare parameters without default values and ambient declarations without initializer
		{Code: `
function f(y?: string) {
  return y! ?? '';
}
`},
		{Code: `
declare const foo: string | undefined;
(foo!) ?? 'bar';
`},
		{Code: `
try {} catch (e) {
  e! ?? '';
}
`},
	}, []rule_tester.InvalidTestCase{
		{
			Code: `foo! ?? bar;`,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "noNonNullAssertedNullishCoalescing",
					Line:      1,
					Column:    1,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "suggestRemovingNonNull",
							Output:    `foo ?? bar;`,
						},
					},
				},
			},
		},
		{
			Code: `foo! ?? bar!;`,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "noNonNullAssertedNullishCoalescing",
					Line:      1,
					Column:    1,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "suggestRemovingNonNull",
							Output:    `foo ?? bar!;`,
						},
					},
				},
			},
		},
		{
			Code: `foo.bazz! ?? bar;`,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "noNonNullAssertedNullishCoalescing",
					Line:      1,
					Column:    1,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "suggestRemovingNonNull",
							Output:    `foo.bazz ?? bar;`,
						},
					},
				},
			},
		},
		{
			Code: `foo.bazz! ?? bar!;`,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "noNonNullAssertedNullishCoalescing",
					Line:      1,
					Column:    1,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "suggestRemovingNonNull",
							Output:    `foo.bazz ?? bar!;`,
						},
					},
				},
			},
		},
		{
			Code: `foo!.bazz! ?? bar;`,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "noNonNullAssertedNullishCoalescing",
					Line:      1,
					Column:    1,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "suggestRemovingNonNull",
							Output:    `foo!.bazz ?? bar;`,
						},
					},
				},
			},
		},
		{
			Code: `foo!.bazz! ?? bar!;`,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "noNonNullAssertedNullishCoalescing",
					Line:      1,
					Column:    1,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "suggestRemovingNonNull",
							Output:    `foo!.bazz ?? bar!;`,
						},
					},
				},
			},
		},
		{
			Code: `foo()! ?? bar;`,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "noNonNullAssertedNullishCoalescing",
					Line:      1,
					Column:    1,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "suggestRemovingNonNull",
							Output:    `foo() ?? bar;`,
						},
					},
				},
			},
		},
		{
			Code: `foo()! ?? bar!;`,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "noNonNullAssertedNullishCoalescing",
					Line:      1,
					Column:    1,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "suggestRemovingNonNull",
							Output:    `foo() ?? bar!;`,
						},
					},
				},
			},
		},
		// Definite assignment
		{
			Code: `
let x!: string;
x! ?? '';
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "noNonNullAssertedNullishCoalescing",
					Line:      3,
					Column:    1,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "suggestRemovingNonNull",
							Output: `
let x!: string;
x ?? '';
`,
						},
					},
				},
			},
		},
		// Assignment before node
		{
			Code: `
let x: string;
x = foo();
x! ?? '';
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "noNonNullAssertedNullishCoalescing",
					Line:      4,
					Column:    1,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "suggestRemovingNonNull",
							Output: `
let x: string;
x = foo();
x ?? '';
`,
						},
					},
				},
			},
		},
		// Assignment before and after
		{
			Code: `
let x: string;
x = foo();
x! ?? '';
x = foo();
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "noNonNullAssertedNullishCoalescing",
					Line:      4,
					Column:    1,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "suggestRemovingNonNull",
							Output: `
let x: string;
x = foo();
x ?? '';
x = foo();
`,
						},
					},
				},
			},
		},
		// Initialized variable
		{
			Code: `
let x = foo();
x! ?? '';
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "noNonNullAssertedNullishCoalescing",
					Line:      3,
					Column:    1,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "suggestRemovingNonNull",
							Output: `
let x = foo();
x ?? '';
`,
						},
					},
				},
			},
		},
		// Definite assignment in function scope
		{
			Code: `
function foo() {
  let x!: string;
  return x! ?? '';
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "noNonNullAssertedNullishCoalescing",
					Line:      4,
					Column:    10,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "suggestRemovingNonNull",
							Output: `
function foo() {
  let x!: string;
  return x ?? '';
}
`,
						},
					},
				},
			},
		},
		// Definite assignment in outer scope, used in function
		{
			Code: `
let x!: string;
function foo() {
  return x! ?? '';
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "noNonNullAssertedNullishCoalescing",
					Line:      4,
					Column:    10,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "suggestRemovingNonNull",
							Output: `
let x!: string;
function foo() {
  return x ?? '';
}
`,
						},
					},
				},
			},
		},
		// Parenthesized non-null expression on left of ??
		{
			Code: `
const foo: string | undefined = undefined;
(foo!) ?? 'bar';
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "noNonNullAssertedNullishCoalescing",
					Line:      3,
					Column:    2,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "suggestRemovingNonNull",
							Output: `
const foo: string | undefined = undefined;
(foo) ?? 'bar';
`,
						},
					},
				},
			},
		},
		{
			Code: `
const foo: string | undefined = undefined;
((foo!)) ?? 'bar';
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "noNonNullAssertedNullishCoalescing",
					Line:      3,
					Column:    3,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "suggestRemovingNonNull",
							Output: `
const foo: string | undefined = undefined;
((foo)) ?? 'bar';
`,
						},
					},
				},
			},
		},
		// Parenthesized initialized identifier inside non-null assertion: suggestion removes `!`, not `)`
		{
			Code: `
const foo: string | undefined = 'a';
(foo)! ?? 'bar';
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "noNonNullAssertedNullishCoalescing",
					Line:      3,
					Column:    1,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "suggestRemovingNonNull",
							Output: `
const foo: string | undefined = 'a';
(foo) ?? 'bar';
`,
						},
					},
				},
			},
		},
		// Nested assignment inside if block
		{
			Code: `
let x: string;
if (Math.random() > 0.5) {
  x = 'a';
}
x! ?? '';
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "noNonNullAssertedNullishCoalescing",
					Line:      6,
					Column:    1,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "suggestRemovingNonNull",
							Output: `
let x: string;
if (Math.random() > 0.5) {
  x = 'a';
}
x ?? '';
`,
						},
					},
				},
			},
		},
		// Destructuring assignments before ??
		{
			Code: `
let x: string;
({ x } = { x: 'a' });
x! ?? '';
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "noNonNullAssertedNullishCoalescing",
					Line:      4,
					Column:    1,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "suggestRemovingNonNull",
							Output: `
let x: string;
({ x } = { x: 'a' });
x ?? '';
`,
						},
					},
				},
			},
		},
		{
			Code: `
let x: string;
[x] = ['a'];
x! ?? '';
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "noNonNullAssertedNullishCoalescing",
					Line:      4,
					Column:    1,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "suggestRemovingNonNull",
							Output: `
let x: string;
[x] = ['a'];
x ?? '';
`,
						},
					},
				},
			},
		},
		// For-of shadow does not fall through to outer unassigned let
		{
			Code: `
let y: string;
for (const y of ['a']) {
  y! ?? '';
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "noNonNullAssertedNullishCoalescing",
					Line:      4,
					Column:    3,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "suggestRemovingNonNull",
							Output: `
let y: string;
for (const y of ['a']) {
  y ?? '';
}
`,
						},
					},
				},
			},
		},
		// Defaulted parameter shadow does not fall through to outer unassigned let
		{
			Code: `
let y: string;
function f(y = '') {
  return y! ?? '';
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "noNonNullAssertedNullishCoalescing",
					Line:      4,
					Column:    10,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "suggestRemovingNonNull",
							Output: `
let y: string;
function f(y = '') {
  return y ?? '';
}
`,
						},
					},
				},
			},
		},
		// Destructured parameter with default value
		{
			Code: `
function f({ a = '' }: { a?: string }) {
  return a! ?? '';
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "noNonNullAssertedNullishCoalescing",
					Line:      3,
					Column:    10,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{
							MessageId: "suggestRemovingNonNull",
							Output: `
function f({ a = '' }: { a?: string }) {
  return a ?? '';
}
`,
						},
					},
				},
			},
		},
	})
}
