package return_await

import (
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

// Expected diagnostics and outputs also verified with typescript-eslint v8.67.0.
func TestReturnAwaitWhitespaceAndComments(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &ReturnAwaitRule, nil, []rule_tester.InvalidTestCase{
		{
			Code:   "async function f() { return await /*keep*/ 1; }",
			Output: []string{"async function f() { return /*keep*/ 1; }"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "nonPromiseAwait", Message: "Returning an awaited value that is not a promise is not allowed.", Line: 1, Column: 29, EndLine: 1, EndColumn: 45}},
		},
		{
			Code:   "async function f() { return await\r\n 1; }",
			Output: []string{"async function f() { return 1; }"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "nonPromiseAwait", Message: "Returning an awaited value that is not a promise is not allowed.", Line: 1, Column: 29, EndLine: 2, EndColumn: 3}},
		},
		{
			Code:   "async function f() { return await(1); }",
			Output: []string{"async function f() { return (1); }"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "nonPromiseAwait", Message: "Returning an awaited value that is not a promise is not allowed.", Line: 1, Column: 29, EndLine: 1, EndColumn: 37}},
		},
		{
			Code:   "async function f() { return await /*outer*/ (await 1); }",
			Output: []string{"async function f() { return /*outer*/ (await 1); }", "async function f() { return /*outer*/ (1); }"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "nonPromiseAwait", Message: "Returning an awaited value that is not a promise is not allowed.", Line: 1, Column: 29, EndLine: 1, EndColumn: 54}},
		},
		// Concise arrow functions returning expressions starting with `{` must be parenthesized
		// when removing `await` so `{ ... }` does not become a block body or syntax error.
		{
			Code:   "const f = async () => await { a: 1, b: 2 };",
			Output: []string{"const f = async () => ({ a: 1, b: 2 });"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "nonPromiseAwait", Line: 1, Column: 23}},
		},
		{
			Code:   "const f = async () => await { a: 1 };",
			Output: []string{"const f = async () => ({ a: 1 });"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "nonPromiseAwait", Line: 1, Column: 23}},
		},
		{
			Code:   "const f = async () => await { a: 1 }.a;",
			Output: []string{"const f = async () => ({ a: 1 }.a);"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "nonPromiseAwait", Line: 1, Column: 23}},
		},
		{
			Code:   "const f = async () => await /* keep */ { a: 1 };",
			Output: []string{"const f = async () => (/* keep */ { a: 1 });"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "nonPromiseAwait", Line: 1, Column: 23}},
		},
		{
			Code:   "const f = async () => await ({ a: 1 });",
			Output: []string{"const f = async () => ({ a: 1 });"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "nonPromiseAwait", Line: 1, Column: 23}},
		},
		{
			Code:   "const f = async () => (await { a: 1 });",
			Output: []string{"const f = async () => ({ a: 1 });"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "nonPromiseAwait", Line: 1, Column: 24}},
		},
		// Removing `await` before a comment followed by a line terminator inside `return`
		// must parenthesize to avoid return-ASI terminating the return statement early.
		{
			Code:   "async function g() {\n  return await // keep\n    Promise.resolve(1);\n}",
			Output: []string{"async function g() {\n  return (// keep\n    Promise.resolve(1));\n}"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "disallowedPromiseAwait", Line: 2, Column: 10}},
		},
		{
			Code:   "async function g() {\n  return await /* keep */\n    Promise.resolve(1);\n}",
			Output: []string{"async function g() {\n  return (/* keep */\n    Promise.resolve(1));\n}"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "disallowedPromiseAwait", Line: 2, Column: 10}},
		},
		{
			Code:   "async function g() {\n  return await /* keep\n    multiline */ Promise.resolve(1);\n}",
			Output: []string{"async function g() {\n  return (/* keep\n    multiline */ Promise.resolve(1));\n}"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "disallowedPromiseAwait", Line: 2, Column: 10}},
		},
		{
			Code:   "async function g() {\n  return await // keep\n    1;\n}",
			Output: []string{"async function g() {\n  return (// keep\n    1);\n}"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "nonPromiseAwait", Line: 2, Column: 10}},
		},
		{
			Code:   "async function g() {\n  return await\n    /* keep */ Promise.resolve(1);\n}",
			Output: []string{"async function g() {\n  return /* keep */ Promise.resolve(1);\n}"},
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "disallowedPromiseAwait", Line: 2, Column: 10}},
		},
	})
}

func TestReturnAwaitUsingAndPrimitiveLiterals(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &ReturnAwaitRule, []rule_tester.ValidTestCase{
		// Primitive literals returned without await are valid in all modes.
		{
			Code:    "async function f() { return 1; }\nasync function g() { return 'a'; }\nasync function h() { return `b`; }\nasync function i() { return 1n; }\nasync function j() { return true; }\nasync function k() { return false; }\nasync function l() { return null; }",
			Options: []interface{}{"always"},
		},
		{
			Code: "async function f() { try { return 1; } catch { return 'x'; } finally { return null; } }",
		},
		// `using` in a closed inner block does not affect a subsequent return.
		{
			Code: `
declare function getRes(): Disposable;
async function f() {
  {
    using x = getRes();
  }
  return Promise.resolve(1);
}
`,
		},
		// `using` in a nested async function does not affect the outer function's return.
		{
			Code: `
declare function getRes(): Disposable;
async function outer() {
  const inner = async () => {
    using x = getRes();
    return await Promise.resolve(1);
  };
  return Promise.resolve(inner);
}
`,
		},
	}, []rule_tester.InvalidTestCase{
		// `using` and `await using` in scope require awaiting returned promises.
		{
			Code: `
declare function getRes(): Disposable;
async function f() {
  using x = getRes();
  return Promise.resolve(1);
}
`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "requiredPromiseAwait",
				Line:      5,
				Column:    10,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: "requiredPromiseAwaitSuggestion",
					Output: `
declare function getRes(): Disposable;
async function f() {
  using x = getRes();
  return await Promise.resolve(1);
}
`,
				}},
			}},
		},
		{
			Code: `
declare function getAsyncRes(): AsyncDisposable;
async function f() {
  await using x = getAsyncRes();
  return Promise.resolve(1);
}
`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "requiredPromiseAwait",
				Line:      5,
				Column:    10,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: "requiredPromiseAwaitSuggestion",
					Output: `
declare function getAsyncRes(): AsyncDisposable;
async function f() {
  await using x = getAsyncRes();
  return await Promise.resolve(1);
}
`,
				}},
			}},
		},
		// `for (using x of ...)` requires awaiting returned promises inside the loop body.
		{
			Code: `
declare const items: Disposable[];
async function f() {
  for (using x of items) {
    return Promise.resolve(1);
  }
}
`,
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "requiredPromiseAwait",
				Line:      5,
				Column:    12,
				Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
					MessageId: "requiredPromiseAwaitSuggestion",
					Output: `
declare const items: Disposable[];
async function f() {
  for (using x of items) {
    return await Promise.resolve(1);
  }
}
`,
				}},
			}},
		},
		// Awaited primitive literals must STILL report nonPromiseAwait.
		{
			Code:    "async function f() { return await 42; }",
			Options: []interface{}{"always"},
			Output:  []string{"async function f() { return 42; }"},
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "nonPromiseAwait", Line: 1, Column: 29}},
		},
		// Augmented global primitive with a callable `then` must not be falsely skipped.
		{
			Code:    "interface Number { then(cb: () => void): void }\nasync function f() { return 42; }",
			Options: []interface{}{"always"},
			Output:  []string{"interface Number { then(cb: () => void): void }\nasync function f() { return await 42; }"},
			Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "requiredPromiseAwait", Line: 2, Column: 29}},
		},
	})
}
