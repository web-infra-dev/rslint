// Ported from eslint-plugin-unicorn v81.0.2; see LICENSE.
// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/test/no-optional-chaining-on-undeclared-variable.js
package no_optional_chaining_on_undeclared_variable_test

import (
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/rules/no_optional_chaining_on_undeclared_variable"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

const messageID = "no-optional-chaining-on-undeclared-variable"

func undeclaredError(name string, line, column, endLine, endColumn int) rule_tester.InvalidTestCaseError {
	return rule_tester.InvalidTestCaseError{
		MessageId: messageID,
		Message:   "Optional chaining on undeclared variable `" + name + "` throws a ReferenceError.",
		Line:      line,
		Column:    column,
		EndLine:   endLine,
		EndColumn: endColumn,
	}
}

func TestNoOptionalChainingOnUndeclaredVariableUpstream(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&no_optional_chaining_on_undeclared_variable.NoOptionalChainingOnUndeclaredVariableRule,
		[]rule_tester.ValidTestCase{
			{Code: `let foo; foo?.bar;`, FileName: "file.js"},
			{Code: `function fn(foo) { foo?.(); }`, FileName: "file.js"},
			{
				Code:     `foo?.bar;`,
				FileName: "file.js",
				Globals:  map[string]any{"foo": "readonly"},
			},
			{Code: `globalThis.foo?.bar;`, FileName: "file.js"},
			{Code: `globalThis.foo?.();`, FileName: "file.js"},
			{Code: `getFoo()?.bar;`, FileName: "file.js"},
			{Code: `(foo || bar)?.baz;`, FileName: "file.js"},
			{Code: `this?.foo;`, FileName: "file.js"},
			{Code: `foo().bar?.baz;`, FileName: "file.js"},
			{Code: `let foo = {}; let bar; foo[bar]?.baz;`, FileName: "file.js"},
			{Code: `let foo; let bar; foo?.[bar];`, FileName: "file.js"},
			{Code: `let foo; let bar; foo?.(bar);`, FileName: "file.js"},
			{
				Code:     "class Foo extends Bar {\n\tmethod() {\n\t\tsuper.foo?.();\n\t}\n}",
				FileName: "file.js",
			},
			{
				Code:     "let foo;\nfunction fn() {\n\tfoo?.bar;\n}",
				FileName: "file.js",
			},
			{Code: `let foo; (foo?.bar as Foo)?.baz;`, FileName: "file.ts"},
			{Code: `let foo; (foo<string>)?.bar;`, FileName: "file.ts"},
			{Code: `import {foo} from "foo"; foo?.bar;`, FileName: "file.ts"},
			{Code: `type foo = {}; const foo = {}; foo?.bar;`, FileName: "file.ts"},
			{
				Code:     `type foo = {}; foo?.bar;`,
				FileName: "file.ts",
				Globals:  map[string]any{"foo": "readonly"},
			},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code:     `foo?.bar;`,
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 1, 1, 4)},
			},
			{
				Code:     `foo?.();`,
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 1, 1, 4)},
			},
			{
				Code:     `foo?.bar();`,
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 1, 1, 4)},
			},
			{
				Code:     `foo?.bar?.baz;`,
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 1, 1, 4)},
			},
			{
				Code:     `foo.bar?.();`,
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 1, 1, 4)},
			},
			{
				Code:     `foo.bar?.baz;`,
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 1, 1, 4)},
			},
			{
				Code:     `foo?.().bar?.baz;`,
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 1, 1, 4)},
			},
			{
				Code:     `foo?.bar().baz?.qux;`,
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 1, 1, 4)},
			},
			{
				Code:     `(foo?.bar)?.baz;`,
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 2, 1, 5)},
			},
			{
				Code:     `(foo?.bar)?.();`,
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 2, 1, 5)},
			},
			{
				Code:     `foo[bar]?.baz;`,
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 1, 1, 4)},
			},
			{
				Code:     `foo?.[bar];`,
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 1, 1, 4)},
			},
			{
				Code:     "function fn() {\n\tfoo?.bar;\n}",
				FileName: "file.js",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 2, 2, 2, 5)},
			},
			{
				Code:     `(foo as Foo)?.bar;`,
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 2, 1, 5)},
			},
			{
				Code:     `foo!.bar?.();`,
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 1, 1, 4)},
			},
			{
				Code:     `(foo?.bar as Foo)?.baz;`,
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 2, 1, 5)},
			},
			{
				Code:     `(foo<string>)?.bar;`,
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 2, 1, 5)},
			},
			{
				Code:     `(foo<string>)?.();`,
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 2, 1, 5)},
			},
			{
				Code:     `(foo<string>).bar?.baz;`,
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 2, 1, 5)},
			},
			{
				Code:     `type foo = {}; foo?.bar;`,
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 16, 1, 19)},
			},
			{
				Code:     `interface foo {} foo?.bar;`,
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 18, 1, 21)},
			},
			{
				Code:     `import type {foo} from "foo"; foo?.bar;`,
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 31, 1, 34)},
			},
			{
				Code:     `import {type foo} from "foo"; foo.bar?.baz;`,
				FileName: "file.ts",
				Errors:   []rule_tester.InvalidTestCaseError{undeclaredError("foo", 1, 31, 1, 34)},
			},
		},
	)
}
