package prefer_rest_params

import (
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestPreferRestParamsRule(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&PreferRestParamsRule,
		// Valid cases - ported from ESLint
		[]rule_tester.ValidTestCase{
			{Code: `arguments;`},
			{Code: `function foo(arguments: any) { arguments; }`},
			{Code: `function foo() { var arguments: any; arguments; }`},
			{Code: `var foo = () => arguments;`},
			{Code: `function foo(...args: any[]) { args; }`},
			{Code: `function foo() { arguments.length; }`},
			{Code: `function foo() { arguments.callee; }`},
			// var arguments in nested block — hoisted to function scope, shadows built-in
			{Code: `function foo() { if (true) { var arguments: any = []; } arguments; }`},
			// let arguments in block — reference INSIDE the block refers to block-scoped variable
			{Code: `function foo() { { let arguments: any = 1; arguments; } }`},
			// const arguments in block — same as above
			{Code: `function foo() { { const arguments: any = 1; arguments; } }`},
			// for-of with let arguments — loop variable shadows inside loop body
			{Code: `function foo() { for (let arguments of []) { arguments; } }`},
			// for-in with let arguments — same as above
			{Code: `function foo() { for (let arguments in {}) { arguments; } }`},
			// catch clause parameter named arguments — shadows inside catch body
			{Code: `function foo() { try {} catch(arguments) { arguments; } }`},
			// function expression named "arguments" — name does NOT shadow implicit arguments
			// (function name is in FunctionNameScope, not function body scope)
			{Code: `var foo = function arguments() { };`},
			// Parenthesized non-computed member access
			{Code: `function foo() { (arguments).length; }`},
			{Code: `function foo() { ((arguments)).callee; }`},
			{Code: `function foo() { (arguments)?.length; }`},
			// Labels named "arguments" are not variable references
			{Code: "function foo() {\n  arguments: while (true) {\n    break arguments;\n  }\n}"},
			{Code: "function foo() {\n  arguments: while (true) {\n    continue arguments;\n  }\n}"},
			// TypeScript types, interfaces, enums, classes, and type references named "arguments"
			{Code: "function bar() {\n  type arguments = number;\n  let x: arguments = 1;\n}"},
			{Code: "function bar() {\n  interface arguments { a: number }\n  let x: arguments;\n}"},
			{Code: "function bar() {\n  enum arguments { A }\n  return arguments;\n}"},
			{Code: "function bar() {\n  class arguments {}\n  return arguments;\n}"},
			{Code: "function bar() {\n  const C = class arguments {};\n  return C;\n}"},
			{Code: "function bar() {\n  function inner<arguments>(x: arguments) { return x; }\n  return inner;\n}"},
			// Named ClassExpression shadows `arguments` inside class body and computed keys
			{Code: `function f() { const C = class arguments { x = arguments; }; }`},
			{Code: `function f() { const C = class arguments { [arguments]() {} }; }`},
			{Code: `function f() { const C = class arguments { static { arguments; } }; }`},
			// Switch CaseBlock lexical declarations shadow `arguments` inside the switch
			{Code: `function f(x) { switch (x) { case 1: class arguments {} arguments; } }`},
			{Code: `function f(x) { switch (x) { case 1: function arguments() {} arguments; } }`},
			{Code: `function f(x) { switch (x) { case 1: let arguments = 1; arguments; } }`},
			// Destructuring parameter binding `arguments` shadows implicit `arguments`
			{Code: `function f({ arguments }: any) { arguments; }`},
			// Explicit arrow parameter named `arguments` shadows outer `arguments`
			{
				Code:            "function outer() {\n  const read = (arguments = 1) => {\n    return arguments;\n  };\n  return read();\n}",
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
			},
			// Parenthesized member access in arrow parameter default is allowed
			{
				Code:            "function outer() {\n  const read = (x = (arguments).length) => {\n    const arguments = [1];\n    return x;\n  };\n  return read();\n}",
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
			},
			// Non-arrow function's own parameter defaults / header annotations
			{
				Code:            "function read(x = arguments[0]) { var arguments = [1]; return x + arguments[0]; }",
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
			},
			{Code: "function read(x = arguments[0]) { return x; }"},
			{Code: "function read(x = () => arguments[0]) { return x(); }"},
			{Code: "function read({ a = arguments[0] } = {}) { return a; }"},
			{Code: "function outer() { function inner(x = arguments[0]) { return x; } return inner(); }"},
			{Code: "class C { m(x = arguments[0]) { return x; } }"},
			{Code: "function foo(): typeof arguments { return null as any; }"},
			{Code: "function foo(x: typeof arguments) { return x; }"},
		},
		// Invalid cases - ported from ESLint
		[]rule_tester.InvalidTestCase{
			{
				Code: `function foo() { arguments; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "preferRestParams", Line: 1, Column: 18},
				},
			},
			{
				Code: `function foo() { arguments[0]; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "preferRestParams", Line: 1, Column: 18},
				},
			},
			{
				Code: `function foo() { arguments[1]; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "preferRestParams", Line: 1, Column: 18},
				},
			},
			// Computed member access with Symbol
			{
				Code: `function foo() { arguments[Symbol.iterator]; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "preferRestParams", Line: 1, Column: 18},
				},
			},
			// Storing arguments in a variable
			{
				Code: `function foo() { var x = arguments; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "preferRestParams", Line: 1, Column: 26},
				},
			},
			// let arguments in a block does NOT shadow the implicit arguments outside the block
			{
				Code: `function foo() { { let arguments: any = 1; } arguments; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "preferRestParams", Line: 1, Column: 46},
				},
			},
			// Arrow function — arguments refers to enclosing non-arrow function
			{
				Code: `function foo() { var f = () => arguments; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "preferRestParams", Line: 1, Column: 32},
				},
			},
			// Function expression
			{
				Code: `var foo = function() { arguments; };`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "preferRestParams", Line: 1, Column: 24},
				},
			},
			// Class constructor
			{
				Code: `class C { constructor() { arguments; } }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "preferRestParams", Line: 1, Column: 27},
				},
			},
			// Destructuring parameter — does NOT shadow implicit arguments
			{
				Code: `function foo({ arguments: a }: any) { arguments; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "preferRestParams", Line: 1, Column: 39},
				},
			},
			// Function expression named "arguments" — name does NOT shadow body arguments
			{
				Code: `var foo = function arguments() { arguments; };`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "preferRestParams", Line: 1, Column: 34},
				},
			},
			// Catch parameter is block-scoped — does NOT shadow arguments outside catch
			{
				Code: `function foo() { try {} catch(arguments) {} arguments; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "preferRestParams", Line: 1, Column: 45},
				},
			},
			// Shorthand property in object literal — IS a reference to arguments
			{
				Code: `function foo() { var x = { arguments }; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "preferRestParams", Line: 1, Column: 28},
				},
			},
			// Method
			{
				Code: `var obj = { method() { arguments; } };`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "preferRestParams", Line: 1, Column: 24},
				},
			},
			// Getter
			{
				Code: `var obj = { get x() { arguments; } };`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "preferRestParams", Line: 1, Column: 23},
				},
			},
			// Setter
			{
				Code: `var obj = { set x(v: any) { arguments; } };`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "preferRestParams", Line: 1, Column: 29},
				},
			},
			// Nested arrows — arguments passes through multiple arrow boundaries
			{
				Code: `function foo() { var f = () => () => arguments; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "preferRestParams", Line: 1, Column: 38},
				},
			},
			// typeof arguments
			{
				Code: `function foo() { typeof arguments; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "preferRestParams", Line: 1, Column: 25},
				},
			},
			// Spread arguments
			{
				Code: `function foo() { bar(...arguments); }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "preferRestParams", Line: 1, Column: 25},
				},
			},
			// Parenthesized computed access and TS type assertion on member access still report
			{
				Code: `function foo() { (arguments)[0]; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "preferRestParams", Line: 1, Column: 19},
				},
			},
			{
				Code: `function foo() { (arguments as any).length; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "preferRestParams", Line: 1, Column: 19},
				},
			},
			// typeof arguments in a type query references runtime arguments
			{
				Code: `function bar() { type X = typeof arguments; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "preferRestParams", Line: 1, Column: 34},
				},
			},
			// Type-only declarations do NOT shadow runtime `arguments`
			{
				Code: `function f() { type arguments = number; arguments; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "preferRestParams", Line: 1, Column: 41},
				},
			},
			{
				Code: `function f() { { type arguments = number; arguments; } }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "preferRestParams", Line: 1, Column: 43},
				},
			},
			// Switch block declarations do not leak outside switch or into discriminant
			{
				Code: `function f(x) { switch (x) { case 1: let arguments = 1; } arguments; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "preferRestParams", Line: 1, Column: 59},
				},
			},
			{
				Code: `function f() { switch (arguments) { case 1: let arguments = 1; } }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "preferRestParams", Line: 1, Column: 24},
				},
			},
			// Arrow parameter default evaluates outside arrow body's lexical scope,
			// so body `const`/`var arguments` does not shadow outer `arguments`.
			{
				Code:            "function outer() {\n  const read = (x = arguments[0]) => {\n    const arguments = [1];\n    return x + arguments[0];\n  };\n  return read();\n}",
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "preferRestParams", Line: 2, Column: 21},
				},
			},
			{
				Code:            "function outer() {\n  const read = (x = arguments[0]) => {\n    var arguments = [1];\n    return x + arguments[0];\n  };\n  return read();\n}",
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "preferRestParams", Line: 2, Column: 21},
				},
			},
			// Own parameter default is skipped, but body `arguments` still reports
			{
				Code: "function read(x = arguments[0]) { return arguments[1]; }",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "preferRestParams", Line: 1, Column: 42},
				},
			},
			// Inner non-arrow function body inside a parameter default still reports
			{
				Code: "function read(x = function() { return arguments[0]; }) { return x(); }",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "preferRestParams", Line: 1, Column: 39},
				},
			},
			// Computed method keys evaluate in enclosing function scope, not method header
			{
				Code: "function outer() { const obj = { [arguments[0]](x) { return x; } }; return obj; }",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "preferRestParams", Line: 1, Column: 35},
				},
			},
			{
				Code: "function outer() { class C { [arguments[0]](x) { return x; } } return C; }",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "preferRestParams", Line: 1, Column: 31},
				},
			},
		},
	)
}
