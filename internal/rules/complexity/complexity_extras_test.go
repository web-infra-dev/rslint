package complexity

import (
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestComplexityExtras(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&ComplexityRule,
		[]rule_tester.ValidTestCase{
			// Computed property keys on class methods, object methods, and accessors
			// evaluate in the enclosing scope, not inside the method body.
			{
				Code:    `function outer() { class C { [a || b]() { return c || d; } } }`,
				Options: 2,
			},
			{
				Code:    `function outer() { return { [a || b]() { return c || d; } }; }`,
				Options: 2,
			},
			{
				Code:    `function outer() { class C { get [a || b]() { return c || d; } set [e || f](v) { g || h; } } }`,
				Options: 3,
			},
			// Decorated class fields and methods count decorator branches toward the enclosing scope.
			{
				Code:    `function outer() { class C { @d1(a || b) @d2(c || d) x = e || f; } }`,
				Options: 3,
			},
			{
				Code:    `function outer() { class C { @d1(a || b) [c || d] = e || f; } }`,
				Options: 3,
			},
			{
				Code:    `function outer() { class C { @d1(a || b) m() { return c || d; } } }`,
				Options: 2,
			},
			// Nested class with computed field inside an outer field's computed key.
			{
				Code:    `function outer() { class C { [class D { [u || v] = p || q; } && z] = c || d; } }`,
				Options: 3,
			},
			// Class static blocks interleaved with field initializers and methods.
			{
				Code:    `class C { static { if (a) {} } x = (b = 1) => c || d; static { e || f; } }`,
				Options: 3,
			},
			// Files without optional chaining still count logical ops accurately.
			{
				Code:    `function f(a, b) { return a.x && b.y; }`,
				Options: 2,
			},
			// Modified switch mode counts switch once regardless of case count.
			{
				Code:    `function f(x) { switch (x) { case 1: case 2: case 3: case 4: return 1; } }`,
				Options: []any{map[string]any{"max": 2, "variant": "modified"}},
			},
			// PropertyDeclaration.Type expressions stay in the enclosing scope (never the field initializer).
			{
				Code:    `class C { x: { [a || b]: number } = 1; }`,
				Options: 1,
			},
			{
				Code:    `class C { accessor x: { [a || b]: number } = 1; }`,
				Options: 1,
			},
			{
				Code:    `class C { [k]: { [a ? b : c]: number } = 1; }`,
				Options: 1,
			},
			{
				Code:    `class C { @dec(e || f) x: { [a || b]: number } = 1; }`,
				Options: 1,
			},
			{
				Code:    `function outer() { class C { accessor x: { [a || b]: number } = c || d; } }`,
				Options: 2,
			},
		},
		[]rule_tester.InvalidTestCase{
			// Computed method key pushes enclosing function over max while method stays under max.
			{
				Code:    `function outer() { class C { [a || b || c]() { return d || e; } } }`,
				Options: 2,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "complex",
						Message:   "Function 'outer' has a complexity of 3. Maximum allowed is 2.",
						Line:      1,
						Column:    1,
					},
				},
			},
			// Nested class inside computed property key isolates inner field initializer from outer field and outer function.
			{
				Code:    `function outer() { class C { [class D { [u || v] = p || q || r; } && z] = c || d || e; } }`,
				Options: 2,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "complex",
						Message:   "Class field initializer has a complexity of 3. Maximum allowed is 2.",
					},
					{
						MessageId: "complex",
						Message:   "Class field initializer has a complexity of 3. Maximum allowed is 2.",
					},
					{
						MessageId: "complex",
						Message:   "Function 'outer' has a complexity of 3. Maximum allowed is 2.",
					},
				},
			},
			// Decorated field counts decorators in outer function and initializer in field initializer.
			{
				Code:    `function outer() { class C { @d1(a || b) @d2(c || d) x = e || f || g; } }`,
				Options: 2,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "complex",
						Message:   "Class field initializer has a complexity of 3. Maximum allowed is 2.",
					},
					{
						MessageId: "complex",
						Message:   "Function 'outer' has a complexity of 3. Maximum allowed is 2.",
					},
				},
			},
			// Static block interleaved with arrow default param and optional chaining.
			{
				Code:    `class C { static { a?.b?.c; } m(x = y || z) { return x?.foo?.(); } }`,
				Options: 2,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "complex",
						Message:   "Class static block has a complexity of 3. Maximum allowed is 2.",
					},
					{
						MessageId: "complex",
						Message:   "Method 'm' has a complexity of 5. Maximum allowed is 2.",
					},
				},
			},
			// PropertyDeclaration.Type branches inside an enclosing function count toward outer, not the field initializer.
			{
				Code:    `function outer() { class C { x: { [a || b]: number } = 1; } }`,
				Options: 1,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "complex",
						Message:   "Function 'outer' has a complexity of 2. Maximum allowed is 1.",
					},
				},
			},
			{
				Code:    `function outer() { class C { accessor x: { [a || b]: number } = 1; } }`,
				Options: 1,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "complex",
						Message:   "Function 'outer' has a complexity of 2. Maximum allowed is 1.",
					},
				},
			},
			{
				Code:    `function outer() { class C { [k]: { [a ? b : c]: number } = 1; } }`,
				Options: 1,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "complex",
						Message:   "Function 'outer' has a complexity of 2. Maximum allowed is 1.",
					},
				},
			},
			{
				Code:    `function outer() { class C { @dec(e || f) x: { [a || b]: number } = 1; } }`,
				Options: 2,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "complex",
						Message:   "Function 'outer' has a complexity of 3. Maximum allowed is 2.",
					},
				},
			},
			{
				Code:    `function outer() { class C { @dec(e || f) [k || m]: { [a || b]: number } = c || d; } }`,
				Options: 3,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "complex",
						Message:   "Function 'outer' has a complexity of 4. Maximum allowed is 3.",
					},
				},
			},
		},
	)
}
