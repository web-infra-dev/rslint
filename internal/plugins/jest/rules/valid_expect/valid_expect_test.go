package valid_expect_test

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/linter"
	"github.com/web-infra-dev/rslint/internal/plugins/jest/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/jest/rules/valid_expect"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/utils"
)

func TestValidExpectRule(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&valid_expect.ValidExpectRule,
		[]rule_tester.ValidTestCase{
			{Code: "expect.hasAssertions"},
			{Code: "expect.hasAssertions()"},
			{Code: "expect.extend;"},
			{Code: "expect.resolves;"},
			{Code: "expect.resolves.toBe(2);"},
			{Code: "expect(\"something\").toEqual(\"else\");"},
			{Code: "expect(true).toBeDefined();"},
			{Code: "expect([1, 2, 3]).toEqual([1, 2, 3]);"},
			{Code: "expect(undefined).not.toBeDefined();"},
			{Code: "import { expect } from 'chai'; expect(foo).to.equal(bar);"},
			{Code: "test(\"valid-expect\", () => { return expect(Promise.resolve(2)).resolves.toBeDefined(); });"},
			{Code: "test(\"valid-expect\", () => { return expect(Promise.reject(2)).rejects.toBeDefined(); });"},
			{Code: "test(\"valid-expect\", () => { return expect(Promise.resolve(2)).resolves.not.toBeDefined(); });"},
			// Parentheses are nodes in the TypeScript AST but not in ESTree, so
			// the await/return check must look past them to match upstream.
			{Code: "test(\"valid-expect\", async () => { await (expect(Promise.resolve(2)).resolves.toBeDefined()); });"},
			{Code: "test(\"valid-expect\", () => { return (expect(Promise.resolve(2)).resolves.toBeDefined()); });"},
			{Code: "test(\"valid-expect\", () => { return (condition ? expect(Promise.resolve(2)).resolves.toBeDefined() : expect(2).toBeDefined()); });"},
			{Code: "test(\"valid-expect\", async () => { await Promise.all([(expect(Promise.resolve(2)).resolves.toBeDefined()), expect(Promise.resolve(3)).resolves.toBeDefined()]); });"},
			{Code: "test(\"valid-expect\", async () => { await (expect(Promise.resolve(2)).resolves.toBeDefined()).then(() => {}); });"},
			{Code: "test(\"valid-expect\", () => { return expect(Promise.resolve(2)).rejects.not.toBeDefined(); });"},
			{Code: "test(\"valid-expect\", function () { return expect(Promise.resolve(2)).resolves.not.toBeDefined(); });"},
			{Code: "test(\"valid-expect\", function () { return expect(Promise.resolve(2)).rejects.not.toBeDefined(); });"},
			{Code: "test(\"valid-expect\", function () { return Promise.resolve(expect(Promise.resolve(2)).resolves.not.toBeDefined()); });"},
			{Code: "test(\"valid-expect\", function () { return Promise.resolve(expect(Promise.resolve(2)).rejects.not.toBeDefined()); });"},
			{Code: "test(\"valid-expect\", () => expect(Promise.resolve(2)).resolves.toBeDefined());", Options: map[string]interface{}{"alwaysAwait": true}},
			{Code: "test(\"valid-expect\", () => expect(Promise.resolve(2)).resolves.toBeDefined());"},
			{Code: "test(\"valid-expect\", () => expect(Promise.reject(2)).rejects.toBeDefined());"},
			{Code: "test(\"valid-expect\", () => expect(Promise.reject(2)).resolves.not.toBeDefined());"},
			{Code: "test(\"valid-expect\", () => expect(Promise.reject(2)).rejects.not.toBeDefined());"},
			{Code: "test(\"valid-expect\", async () => { await expect(Promise.reject(2)).resolves.not.toBeDefined(); });"},
			{Code: "test(\"valid-expect\", async () => { await expect(Promise.reject(2)).rejects.not.toBeDefined(); });"},
			{Code: "test(\"valid-expect\", async function () { await expect(Promise.reject(2)).resolves.not.toBeDefined(); });"},
			{Code: "test(\"valid-expect\", async function () { await expect(Promise.reject(2)).rejects.not.toBeDefined(); });"},
			{Code: "test(\"valid-expect\", async () => { await Promise.resolve(expect(Promise.reject(2)).rejects.not.toBeDefined()); });"},
			{Code: "test(\"valid-expect\", async () => { await Promise.reject(expect(Promise.reject(2)).rejects.not.toBeDefined()); });"},
			{Code: "test(\"valid-expect\", async () => { await Promise.all([expect(Promise.reject(2)).rejects.not.toBeDefined(), expect(Promise.reject(2)).rejects.not.toBeDefined()]); });"},
			{Code: "test(\"valid-expect\", async () => { await Promise.race([expect(Promise.reject(2)).rejects.not.toBeDefined(), expect(Promise.reject(2)).rejects.not.toBeDefined()]); });"},
			{Code: "test(\"valid-expect\", async () => { await Promise.allSettled([expect(Promise.reject(2)).rejects.not.toBeDefined(), expect(Promise.reject(2)).rejects.not.toBeDefined()]); });"},
			{Code: "test(\"valid-expect\", async () => { await Promise.any([expect(Promise.reject(2)).rejects.not.toBeDefined(), expect(Promise.reject(2)).rejects.not.toBeDefined()]); });"},
			{Code: "test(\"valid-expect\", async () => { return expect(Promise.reject(2)).resolves.not.toBeDefined().then(() => console.log(\"valid-case\")); });"},
			{Code: "test(\"valid-expect\", async () => { return expect(Promise.reject(2)).resolves.not.toBeDefined().then(() => console.log(\"valid-case\")).then(() => console.log(\"another valid case\")); });"},
			{Code: "test(\"valid-expect\", async () => { return expect(Promise.reject(2)).resolves.not.toBeDefined().catch(() => console.log(\"valid-case\")); });"},
			{Code: "test(\"valid-expect\", async () => { return expect(Promise.reject(2)).resolves.not.toBeDefined().then(() => console.log(\"valid-case\")).catch(() => console.log(\"another valid case\")); });"},
			{Code: "test(\"valid-expect\", async () => { return expect(Promise.reject(2)).resolves.not.toBeDefined().then(() => { expect(someMock).toHaveBeenCalledTimes(1); }); });"},
			{Code: "test(\"valid-expect\", async () => { await expect(Promise.reject(2)).resolves.not.toBeDefined().then(() => console.log(\"valid-case\")); });"},
			{Code: "test(\"valid-expect\", async () => { await expect(Promise.reject(2)).resolves.not.toBeDefined().then(() => console.log(\"valid-case\")).then(() => console.log(\"another valid case\")); });"},
			{Code: "test(\"valid-expect\", async () => { await expect(Promise.reject(2)).resolves.not.toBeDefined().catch(() => console.log(\"valid-case\")); });"},
			{Code: "test(\"valid-expect\", async () => { await expect(Promise.reject(2)).resolves.not.toBeDefined().then(() => console.log(\"valid-case\")).catch(() => console.log(\"another valid case\")); });"},
			{Code: "test(\"valid-expect\", async () => { await expect(Promise.reject(2)).resolves.not.toBeDefined().then(() => { expect(someMock).toHaveBeenCalledTimes(1); }); });"},
			{Code: `test("valid-expect", () => {
  return expect(functionReturningAPromise()).resolves.toEqual(1).then(() => {
    return expect(Promise.resolve(2)).resolves.toBe(1);
  });
});
    `},
			{Code: `test("valid-expect", () => {
  return expect(functionReturningAPromise()).resolves.toEqual(1).then(async () => {
    await expect(Promise.resolve(2)).resolves.toBe(1);
  });
});
    `},
			{Code: `test("valid-expect", () => {
  return expect(functionReturningAPromise()).resolves.toEqual(1).then(() => expect(Promise.resolve(2)).resolves.toBe(1));
});
    `},
			{Code: `expect.extend({
  toResolve(obj) {
    return this.isNot
      ? expect(obj).toBe(true)
      : expect(obj).resolves.not.toThrow();
  }
});
    `},
			{Code: `expect.extend({
  toResolve(obj) {
    return this.isNot
      ? expect(obj).resolves.not.toThrow()
      : expect(obj).toBe(true);
  }
});
    `},
			{Code: `expect.extend({
  toResolve(obj) {
    return this.isNot
      ? expect(obj).toBe(true)
      : anotherCondition
      ? expect(obj).resolves.not.toThrow()
      : expect(obj).toBe(false)
  }
});
    `},
			{Code: "expect(1).toBe(2);", Options: map[string]interface{}{"maxArgs": 2}},
			{Code: "expect(1, \"1 !== 2\").toBe(2);", Options: map[string]interface{}{"maxArgs": 2}},
			{Code: "expect(1, \"1 !== 2\").toBe(2);", Options: map[string]interface{}{"maxArgs": 2, "minArgs": 2}},
			{Code: "test(\"valid-expect\", () => { expect(2).not.toBe(2); });", Options: map[string]interface{}{"asyncMatchers": []interface{}{"toRejectWith"}}},
			{Code: "test(\"valid-expect\", () => { expect(Promise.reject(2)).toRejectWith(2); });", Options: map[string]interface{}{"asyncMatchers": []interface{}{"toResolveWith"}}},
			{Code: "test(\"valid-expect\", async () => { await expect(Promise.resolve(2)).toResolve(); });", Options: map[string]interface{}{"asyncMatchers": []interface{}{"toResolveWith"}}},
			{Code: "test(\"valid-expect\", async () => { expect(Promise.resolve(2)).toResolve(); });", Options: map[string]interface{}{"asyncMatchers": []interface{}{"toResolveWith"}}},
			{Code: "expect().pass();", Options: map[string]interface{}{"minArgs": 0}},
			// Non-identifier receiver chains are not Jest `expect(...)` calls.
			{Code: "foo().expect(1);"},
			{Code: "/a/.expect(1).toBe(2);"},
			{Code: "this.expect(1);"},
			{Code: "patterns[0].expect(1).toBe(2);"},
			{Code: "new Foo().expect(1).toBe(2);"},
			// Transparent TS assertions, Promise combinators, direct const awaits, and idiomatic Promise.try.
			{Code: "test(\"valid-expect\", () => { return expect(Promise.resolve(2)).resolves.toBeDefined() as Promise<void>; });"},
			{Code: "test(\"valid-expect\", async () => { await (expect(Promise.resolve(2)).resolves.toBeDefined() as Promise<void>); });"},
			{Code: "test(\"valid-expect\", async () => { await expect(p).resolves.toBe(1).finally(() => {}); });"},
			{Code: "test(\"valid-expect\", async () => { await Promise.all([expect(p).resolves.toBe(1)]).then(() => {}); });"},
			{Code: "test(\"valid-expect\", async () => { await Promise.try(() => expect(p).resolves.toBe(1)); });"},
			{Code: "test(\"valid-expect\", async () => { const check = expect(Promise.resolve(1)).resolves.toBe(1); await check; });"},
			{Code: "const Promise = globalThis.Promise; test('t', async () => { await Promise.all([expect(p).resolves.toBe(1)]); });"},
			{Code: "import type { Promise } from './types'; test('t', async () => { await Promise.all([expect(p).resolves.toBe(1)]); });"},
			{Code: "interface Promise<T> { custom(): void; } test('t', async () => { await Promise.all([expect(p).resolves.toBe(1)]); });"},
			{Code: "export {}; namespace Promise { export type Extra = number; } test('t', async () => { await Promise.all([expect(p).resolves.toBe(1)]); });"},
			{Code: "test('t', async () => { await Promise.all([Promise.all([expect(p).resolves.toBe(1)])]); });"},
			{Code: "test('t', async () => { await Promise.resolve(Promise.all([expect(p).resolves.toBe(1)])); });"},
			{Code: "test('t', async () => { const assertion = expect(p).resolves.toBe(1); await Promise.all([assertion.finally(cleanup)]); });"},
			{Code: "test('t', async () => { const assertion = expect(p).resolves.toBe(1); await Promise.all([Promise.resolve(assertion)]); });"},
			{Code: "test('t', async () => { const assertion = expect(p).resolves.toBe(1); await Promise.all([Promise.all([assertion])]); });"},
			{Code: "test('t', async () => { const assertion = expect(p).resolves.toBe(1); await Promise.all([Promise.race([assertion])]); });"},
			{Code: "test('t', async () => { let result: any; const assertion = expect(p).resolves.toBe(1); result = await assertion; });"},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code: "expect().toBe(2);",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "notEnoughArgs"},
				},
			},
			{
				Code: "expect().toBe(true);",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "notEnoughArgs", Column: 7, EndColumn: 8},
				},
			},
			{
				Code: "expect().toEqual(\"something\");",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "notEnoughArgs", Column: 7, EndColumn: 8},
				},
			},
			{
				Code: "expect(\"something\", \"else\").toEqual(\"something\");",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "tooManyArgs", Column: 21, EndColumn: 26},
				},
			},
			{
				Code:    "expect(\"something\", \"else\", \"entirely\").toEqual(\"something\");",
				Options: map[string]interface{}{"maxArgs": 2},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "tooManyArgs", Column: 29, EndColumn: 38},
				},
			},
			{
				Code:    "expect(\"something\", \"else\", \"entirely\").toEqual(\"something\");",
				Options: map[string]interface{}{"maxArgs": 2, "minArgs": 2},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "tooManyArgs", Column: 29, EndColumn: 38},
				},
			},
			{
				Code:    "expect(\"something\", \"else\", \"entirely\").toEqual(\"something\");",
				Options: map[string]interface{}{"maxArgs": 2, "minArgs": 1},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "tooManyArgs", Column: 29, EndColumn: 38},
				},
			},
			{
				Code:    "expect(\"something\").toEqual(\"something\");",
				Options: map[string]interface{}{"minArgs": 2},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "notEnoughArgs", Column: 7, EndColumn: 8},
				},
			},
			{
				Code:    "expect(\"something\", \"else\").toEqual(\"something\");",
				Options: map[string]interface{}{"maxArgs": 1, "minArgs": 3},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "notEnoughArgs", Column: 7, EndColumn: 8},
					{MessageId: "tooManyArgs", Column: 21, EndColumn: 26},
				},
			},
			{
				Code: "expect(\"something\");",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "matcherNotFound", Column: 1, EndColumn: 20},
				},
			},
			{
				Code: "expect();",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "matcherNotFound", Column: 1, EndColumn: 9},
				},
			},
			{
				Code: "expect(true).toBeDefined;",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "matcherNotCalled", Column: 14, EndColumn: 25},
				},
			},
			{
				Code: "expect(true).not.toBeDefined;",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "matcherNotCalled", Column: 18, EndColumn: 29},
				},
			},
			{
				Code: "expect(true).nope.toBeDefined;",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "matcherNotCalled", Column: 19, EndColumn: 30},
				},
			},
			{
				Code: "expect(true).nope.toBeDefined();",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "modifierUnknown", Column: 1, EndColumn: 32},
				},
			},
			{
				Code: "expect(true).not.resolves.toBeDefined();",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "modifierUnknown", Column: 1, EndColumn: 40},
				},
			},
			{
				Code: "expect(true).not.not.toBeDefined();",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "modifierUnknown", Column: 1, EndColumn: 35},
				},
			},
			{
				Code: "expect(1).not.not.each();",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "modifierUnknown", Column: 1, EndColumn: 25},
				},
			},
			{
				Code: "expect`value`();",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "matcherNotFound", Column: 1, EndColumn: 16},
				},
			},
			{
				Code: "expect(true).resolves.not.exactly.toBeDefined();",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "modifierUnknown", Column: 1, EndColumn: 48},
				},
			},
			{
				Code: "expect(true).resolves;",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "matcherNotFound", Column: 14, EndColumn: 22},
				},
			},
			{
				Code: "expect(true).rejects;",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "matcherNotFound", Column: 14, EndColumn: 21},
				},
			},
			{
				Code: "expect(true).not;",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "matcherNotFound", Column: 14, EndColumn: 17},
				},
			},
			{
				Code: "expect(Promise.resolve(2)).resolves.toBeDefined();",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited", Column: 1, EndColumn: 50},
				},
			},
			{
				Code: "expect(Promise.resolve(2)).rejects.toBeDefined();",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited", Column: 1, EndColumn: 49},
				},
			},
			{
				Code:    "expect(Promise.resolve(2)).resolves.toBeDefined();",
				Options: map[string]interface{}{"alwaysAwait": true},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited", Column: 1, EndColumn: 50},
				},
			},
			{
				Code:    "test(\"valid-expect\", () => { return (expect(Promise.resolve(2)).resolves.toBeDefined()); });",
				Options: map[string]interface{}{"alwaysAwait": true},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
				Output: []string{"test(\"valid-expect\", async () => { await (expect(Promise.resolve(2)).resolves.toBeDefined()); });"},
			},
			{
				Code: `expect.extend({
  toResolve(obj) {
    this.isNot
      ? expect(obj).toBe(true)
      : expect(obj).resolves.not.toThrow();
  }
});
      `,
				Output: []string{`expect.extend({
  async toResolve(obj) {
    this.isNot
      ? expect(obj).toBe(true)
      : await expect(obj).resolves.not.toThrow();
  }
});
      `},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited", Column: 9, EndColumn: 43},
				},
			},
			{
				Code: `expect.extend({
  toResolve(obj) {
    this.isNot
      ? expect(obj).resolves.not.toThrow()
      : expect(obj).toBe(true);
  }
});
      `,
				Output: []string{`expect.extend({
  async toResolve(obj) {
    this.isNot
      ? await expect(obj).resolves.not.toThrow()
      : expect(obj).toBe(true);
  }
});
      `},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited", Column: 9, EndColumn: 43},
				},
			},
			{
				Code: `expect.extend({
  toResolve(obj) {
    this.isNot
      ? expect(obj).toBe(true)
      : anotherCondition
      ? expect(obj).resolves.not.toThrow()
      : expect(obj).toBe(false)
  }
});
      `,
				Output: []string{`expect.extend({
  async toResolve(obj) {
    this.isNot
      ? expect(obj).toBe(true)
      : anotherCondition
      ? await expect(obj).resolves.not.toThrow()
      : expect(obj).toBe(false)
  }
});
      `},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited", Column: 9, EndColumn: 43},
				},
			},
			{
				Code:   "test(\"valid-expect\", () => { expect(Promise.resolve(2)).resolves.toBeDefined(); });",
				Output: []string{"test(\"valid-expect\", async () => { await expect(Promise.resolve(2)).resolves.toBeDefined(); });"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited", Column: 30, EndColumn: 79},
				},
			},
			{
				Code:   "test(\"valid-expect\", () => { expect(Promise.resolve(2)).toResolve(); });",
				Output: []string{"test(\"valid-expect\", async () => { await expect(Promise.resolve(2)).toResolve(); });"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited", Line: 1, Column: 30},
				},
			},
			{
				Code:   "test(\"valid-expect\", () => { expect(Promise.resolve(2)).toResolve(); });",
				Output: []string{"test(\"valid-expect\", async () => { await expect(Promise.resolve(2)).toResolve(); });"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited", Line: 1, Column: 30},
				},
			},
			{
				Code:   "test(\"valid-expect\", () => { expect(Promise.resolve(2)).toReject(); });",
				Output: []string{"test(\"valid-expect\", async () => { await expect(Promise.resolve(2)).toReject(); });"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited", Line: 1, Column: 30},
				},
			},
			{
				Code:   "test(\"valid-expect\", () => { expect(Promise.resolve(2)).not.toReject(); });",
				Output: []string{"test(\"valid-expect\", async () => { await expect(Promise.resolve(2)).not.toReject(); });"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited", Line: 1, Column: 30},
				},
			},
			{
				Code:   "test(\"valid-expect\", () => { expect(Promise.resolve(2)).resolves.not.toBeDefined(); });",
				Output: []string{"test(\"valid-expect\", async () => { await expect(Promise.resolve(2)).resolves.not.toBeDefined(); });"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited", Column: 30, EndColumn: 83},
				},
			},
			{
				Code:   "test(\"valid-expect\", () => { expect(Promise.resolve(2)).rejects.toBeDefined(); });",
				Output: []string{"test(\"valid-expect\", async () => { await expect(Promise.resolve(2)).rejects.toBeDefined(); });"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited", Column: 30, EndColumn: 78},
				},
			},
			{
				Code:   "test(\"valid-expect\", () => { expect(Promise.resolve(2)).rejects.not.toBeDefined(); });",
				Output: []string{"test(\"valid-expect\", async () => { await expect(Promise.resolve(2)).rejects.not.toBeDefined(); });"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited", Column: 30, EndColumn: 82},
				},
			},
			{
				Code:   "test(\"valid-expect\", async () => { expect(Promise.resolve(2)).resolves.toBeDefined(); });",
				Output: []string{"test(\"valid-expect\", async () => { await expect(Promise.resolve(2)).resolves.toBeDefined(); });"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited", Column: 36, EndColumn: 85},
				},
			},
			{
				Code:   "test(\"valid-expect\", async () => { expect(Promise.resolve(2)).resolves.not.toBeDefined(); });",
				Output: []string{"test(\"valid-expect\", async () => { await expect(Promise.resolve(2)).resolves.not.toBeDefined(); });"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited", Column: 36, EndColumn: 89},
				},
			},
			{
				Code:    "test(\"valid-expect\", () => { expect(Promise.reject(2)).toRejectWith(2); });",
				Output:  []string{"test(\"valid-expect\", async () => { await expect(Promise.reject(2)).toRejectWith(2); });"},
				Options: map[string]interface{}{"asyncMatchers": []interface{}{"toRejectWith"}},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited", Column: 30},
				},
			},
			{
				Code:    "test(\"valid-expect\", () => { expect(Promise.reject(2)).rejects.toBe(2); });",
				Output:  []string{"test(\"valid-expect\", async () => { await expect(Promise.reject(2)).rejects.toBe(2); });"},
				Options: map[string]interface{}{"asyncMatchers": []interface{}{"toRejectWith"}},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited", Column: 30},
				},
			},
			{
				Code: `test("valid-expect", async () => {
  expect(Promise.resolve(2)).resolves.not.toBeDefined();
  expect(Promise.resolve(1)).rejects.toBeDefined();
});
      `,
				Output: []string{`test("valid-expect", async () => {
  await expect(Promise.resolve(2)).resolves.not.toBeDefined();
  await expect(Promise.resolve(1)).rejects.toBeDefined();
});
      `},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited", Line: 2, Column: 3, EndColumn: 56},
					{MessageId: "asyncMustBeAwaited", Line: 3, Column: 3, EndColumn: 51},
				},
			},
			{
				Code: `test("valid-expect", async () => {
  await expect(Promise.resolve(2)).resolves.not.toBeDefined();
  expect(Promise.resolve(1)).rejects.toBeDefined();
});
      `,
				Output: []string{`test("valid-expect", async () => {
  await expect(Promise.resolve(2)).resolves.not.toBeDefined();
  await expect(Promise.resolve(1)).rejects.toBeDefined();
});
      `},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited", Line: 3, Column: 3, EndColumn: 51},
				},
			},
			{
				Code: `test("valid-expect", async () => {
  expect(Promise.resolve(2)).resolves.not.toBeDefined();
  return expect(Promise.resolve(1)).rejects.toBeDefined();
});
      `,
				Output: []string{`test("valid-expect", async () => {
  await expect(Promise.resolve(2)).resolves.not.toBeDefined();
  await expect(Promise.resolve(1)).rejects.toBeDefined();
});
      `},
				Options: map[string]interface{}{"alwaysAwait": true},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited", Line: 2, Column: 3, EndColumn: 56},
					{MessageId: "asyncMustBeAwaited", Line: 3, Column: 10, EndColumn: 58},
				},
			},
			{
				Code: `test("valid-expect", async () => {
  expect(Promise.resolve(2)).resolves.not.toBeDefined();
  return expect(Promise.resolve(1)).rejects.toBeDefined();
});
      `,
				Output: []string{`test("valid-expect", async () => {
  await expect(Promise.resolve(2)).resolves.not.toBeDefined();
  return expect(Promise.resolve(1)).rejects.toBeDefined();
});
      `},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited", Line: 2, Column: 3, EndColumn: 56},
				},
			},
			{
				Code: `test("valid-expect", async () => {
  await expect(Promise.resolve(2)).resolves.not.toBeDefined();
  return expect(Promise.resolve(1)).rejects.toBeDefined();
});
      `,
				Output: []string{`test("valid-expect", async () => {
  await expect(Promise.resolve(2)).resolves.not.toBeDefined();
  await expect(Promise.resolve(1)).rejects.toBeDefined();
});
      `},
				Options: map[string]interface{}{"alwaysAwait": true},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited", Line: 3, Column: 10, EndColumn: 58},
				},
			},
			{
				Code: `test("valid-expect", async () => {
  await expect(Promise.resolve(2)).toResolve();
  return expect(Promise.resolve(1)).toReject();
});
      `,
				Output: []string{`test("valid-expect", async () => {
  await expect(Promise.resolve(2)).toResolve();
  await expect(Promise.resolve(1)).toReject();
});
      `},
				Options: map[string]interface{}{"alwaysAwait": true},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited", Line: 3, Column: 10},
				},
			},
			{
				Code: `test("valid-expect", () => {
  Promise.resolve(expect(Promise.resolve(2)).resolves.not.toBeDefined());
});
      `,
				Output: []string{`test("valid-expect", async () => {
  await Promise.resolve(expect(Promise.resolve(2)).resolves.not.toBeDefined());
});
      `},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "promisesWithAsyncAssertionsMustBeAwaited", Line: 2, Column: 3, EndColumn: 73},
				},
			},
			{
				Code: `test("valid-expect", () => {
  Promise.reject(expect(Promise.resolve(2)).resolves.not.toBeDefined());
});
      `,
				Output: []string{`test("valid-expect", async () => {
  await Promise.reject(expect(Promise.resolve(2)).resolves.not.toBeDefined());
});
      `},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "promisesWithAsyncAssertionsMustBeAwaited", Line: 2, Column: 3, EndColumn: 72},
				},
			},
			{
				Code: `test("valid-expect", async () => {
  Promise.reject(expect(Promise.resolve(2)).resolves.not.toBeDefined());
});
      `,
				Output: []string{`test("valid-expect", async () => {
  await Promise.reject(expect(Promise.resolve(2)).resolves.not.toBeDefined());
});
      `},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "promisesWithAsyncAssertionsMustBeAwaited", Line: 2, Column: 3, EndColumn: 72},
				},
			},
			{
				Code: `test("valid-expect", () => {
  Promise.x(expect(Promise.resolve(2)).resolves.not.toBeDefined());
});
      `,
				Output: []string{`test("valid-expect", async () => {
  await Promise.x(expect(Promise.resolve(2)).resolves.not.toBeDefined());
});
      `},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "promisesWithAsyncAssertionsMustBeAwaited", Line: 2, Column: 3, EndColumn: 67},
				},
			},
			{
				Code: `test("valid-expect", () => {
  Promise.resolve(expect(Promise.resolve(2)).resolves.not.toBeDefined());
});
      `,
				Output: []string{`test("valid-expect", async () => {
  await Promise.resolve(expect(Promise.resolve(2)).resolves.not.toBeDefined());
});
      `},
				Options: map[string]interface{}{"alwaysAwait": true},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "promisesWithAsyncAssertionsMustBeAwaited", Line: 2, Column: 3, EndColumn: 73},
				},
			},
			{
				Code: `test("valid-expect", () => {
  Promise.all([
    expect(Promise.resolve(2)).resolves.not.toBeDefined(),
    expect(Promise.resolve(3)).resolves.not.toBeDefined(),
  ]);
});
      `,
				Output: []string{`test("valid-expect", async () => {
  await Promise.all([
    expect(Promise.resolve(2)).resolves.not.toBeDefined(),
    expect(Promise.resolve(3)).resolves.not.toBeDefined(),
  ]);
});
      `},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "promisesWithAsyncAssertionsMustBeAwaited", Line: 2, Column: 3, EndLine: 5, EndColumn: 5},
				},
			},
			{
				Code:   `test("valid-expect", () => { Promise.all([(expect(Promise.resolve(2)).resolves.toBeDefined()), expect(Promise.resolve(3)).resolves.toBeDefined()]); });`,
				Output: []string{`test("valid-expect", async () => { await Promise.all([(expect(Promise.resolve(2)).resolves.toBeDefined()), expect(Promise.resolve(3)).resolves.toBeDefined()]); });`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "promisesWithAsyncAssertionsMustBeAwaited"},
				},
			},
			{
				Code:   `test("valid-expect", () => { Promise.all(([expect(Promise.resolve(2)).resolves.toBeDefined(), expect(Promise.resolve(3)).resolves.toBeDefined()])); });`,
				Output: []string{`test("valid-expect", async () => { await Promise.all(([expect(Promise.resolve(2)).resolves.toBeDefined(), expect(Promise.resolve(3)).resolves.toBeDefined()])); });`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "promisesWithAsyncAssertionsMustBeAwaited"},
				},
			},
			{
				Code: `test("valid-expect", () => {
  Promise.x([
    expect(Promise.resolve(2)).resolves.not.toBeDefined(),
    expect(Promise.resolve(3)).resolves.not.toBeDefined(),
  ]);
});
      `,
				Output: []string{`test("valid-expect", async () => {
  await Promise.x([
    expect(Promise.resolve(2)).resolves.not.toBeDefined(),
    expect(Promise.resolve(3)).resolves.not.toBeDefined(),
  ]);
});
      `},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "promisesWithAsyncAssertionsMustBeAwaited", Line: 2, Column: 3, EndLine: 5, EndColumn: 5},
				},
			},
			{
				Code: `test("valid-expect", () => {
  Promise.all([foo(expect(Promise.resolve(2)).resolves.not.toBeDefined())]);
});
      `,
				Output: []string{`test("valid-expect", async () => {
  Promise.all([foo(await expect(Promise.resolve(2)).resolves.not.toBeDefined())]);
});
      `},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited", Line: 2, Column: 20, EndColumn: 73},
				},
			},
			{
				Code: `test("valid-expect", async () => {
  await Promise.all([foo(expect(Promise.resolve(2)).resolves.not.toBeDefined())]);
});
      `,
				Output: []string{`test("valid-expect", async () => {
  await Promise.all([foo(await expect(Promise.resolve(2)).resolves.not.toBeDefined())]);
});
      `},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited", Line: 2, Column: 26, EndColumn: 79},
				},
			},
			{
				Code: `test("valid-expect", () => {
  const assertions = [
    expect(Promise.resolve(2)).resolves.not.toBeDefined(),
    expect(Promise.resolve(3)).resolves.not.toBeDefined(),
  ]
});
      `,
				Output: []string{
					`test("valid-expect", async () => {
  const assertions = [
    await expect(Promise.resolve(2)).resolves.not.toBeDefined(),
    expect(Promise.resolve(3)).resolves.not.toBeDefined(),
  ]
});
      `,
					`test("valid-expect", async () => {
  const assertions = [
    await expect(Promise.resolve(2)).resolves.not.toBeDefined(),
    await expect(Promise.resolve(3)).resolves.not.toBeDefined(),
  ]
});
      `,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited", Line: 3, Column: 5, EndLine: 3, EndColumn: 58},
					{MessageId: "asyncMustBeAwaited", Line: 4, Column: 5, EndLine: 4, EndColumn: 58},
				},
			},
			{
				Code: `test("valid-expect", () => {
  const assertions = [
    expect(Promise.resolve(2)).toResolve(),
    expect(Promise.resolve(3)).toReject(),
  ]
});
      `,
				Output: []string{
					`test("valid-expect", async () => {
  const assertions = [
    await expect(Promise.resolve(2)).toResolve(),
    expect(Promise.resolve(3)).toReject(),
  ]
});
      `,
					`test("valid-expect", async () => {
  const assertions = [
    await expect(Promise.resolve(2)).toResolve(),
    await expect(Promise.resolve(3)).toReject(),
  ]
});
      `,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited", Line: 3, Column: 5},
					{MessageId: "asyncMustBeAwaited", Line: 4, Column: 5},
				},
			},
			{
				Code: `test("valid-expect", () => {
  const assertions = [
    expect(Promise.resolve(2)).not.toResolve(),
    expect(Promise.resolve(3)).resolves.toReject(),
  ]
});
      `,
				Output: []string{
					`test("valid-expect", async () => {
  const assertions = [
    await expect(Promise.resolve(2)).not.toResolve(),
    expect(Promise.resolve(3)).resolves.toReject(),
  ]
});
      `,
					`test("valid-expect", async () => {
  const assertions = [
    await expect(Promise.resolve(2)).not.toResolve(),
    await expect(Promise.resolve(3)).resolves.toReject(),
  ]
});
      `,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited", Line: 3, Column: 5},
					{MessageId: "asyncMustBeAwaited", Line: 4, Column: 5},
				},
			},
			{
				Code: "expect(Promise.resolve(2)).resolves.toBe;",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "matcherNotCalled", Column: 37, EndColumn: 41},
				},
			},
			{
				Code: `test("valid-expect", () => {
  return expect(functionReturningAPromise()).resolves.toEqual(1).then(() => {
    expect(Promise.resolve(2)).resolves.toBe(1);
  });
});
      `,
				Output: []string{`test("valid-expect", () => {
  return expect(functionReturningAPromise()).resolves.toEqual(1).then(async () => {
    await expect(Promise.resolve(2)).resolves.toBe(1);
  });
});
      `},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited", Line: 3, Column: 5, EndLine: 3, EndColumn: 48},
				},
			},
			{
				Code: `test("valid-expect", () => {
  return expect(functionReturningAPromise()).resolves.toEqual(1).then(async () => {
    await expect(Promise.resolve(2)).resolves.toBe(1);
    expect(Promise.resolve(4)).resolves.toBe(4);
  });
});
      `,
				Output: []string{`test("valid-expect", () => {
  return expect(functionReturningAPromise()).resolves.toEqual(1).then(async () => {
    await expect(Promise.resolve(2)).resolves.toBe(1);
    await expect(Promise.resolve(4)).resolves.toBe(4);
  });
});
      `},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited", Line: 4, Column: 5, EndLine: 4, EndColumn: 48},
				},
			},
			{
				Code: `test("valid-expect", async () => {
  await expect(Promise.resolve(1));
});
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "matcherNotFound", Column: 9, EndColumn: 35},
				},
			},
			{
				Code: "expect(true).assertions;",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "matcherNotCalled", Column: 14, EndColumn: 24},
				},
			},
			{
				Code: "import { expect as pleaseExpect } from '@jest/globals'; pleaseExpect(Promise.resolve(2)).resolves.toBe(2);",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited", Column: 57, EndColumn: 106},
				},
			},
			{
				Code: `test("valid-expect", () => {
  Promise.all.x([
    expect(Promise.resolve(2)).resolves.not.toBeDefined(),
    expect(Promise.resolve(3)).resolves.not.toBeDefined(),
  ]);
});
      `,
				Output: []string{
					`test("valid-expect", async () => {
  Promise.all.x([
    await expect(Promise.resolve(2)).resolves.not.toBeDefined(),
    expect(Promise.resolve(3)).resolves.not.toBeDefined(),
  ]);
});
      `,
					`test("valid-expect", async () => {
  Promise.all.x([
    await expect(Promise.resolve(2)).resolves.not.toBeDefined(),
    await expect(Promise.resolve(3)).resolves.not.toBeDefined(),
  ]);
});
      `,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited", Line: 3, Column: 5, EndColumn: 58},
					{MessageId: "asyncMustBeAwaited", Line: 4, Column: 5, EndColumn: 58},
				},
			},
			// Promise.resolve([...]), Promise.reject(...).catch(), and sibling-deadlock autofix withholding.
			{
				Code:   `test("t", async () => { await Promise.resolve([expect(Promise.resolve(1)).resolves.toBe(1)] as const); });`,
				Output: []string{`test("t", async () => { await Promise.resolve([await expect(Promise.resolve(1)).resolves.toBe(1)] as const); });`},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `test("t", async () => { await Promise.reject(expect(p).resolves.toBe(1)).catch(() => {}); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "promisesWithAsyncAssertionsMustBeAwaited"},
				},
			},
			{
				Code: `test("t", async () => { await Promise.try((check: any) => Promise.all([check]), expect(Promise.resolve(1)).resolves.toBe(1)); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `test("t", async () => { let started = false; const setup = { get start() { started = true; return 1; } }; await Promise.resolve([expect(Promise.resolve(true)).resolves.toBe(true), setup.start]); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `test("t", async () => { const gate = Promise.withResolvers<number>(); const done = Promise.withResolvers<void>(); expect.extend({ toStart() { gate.resolve(1); return { pass: true, message: () => '' }; } }); await Promise.resolve([expect(gate.promise).resolves.toBe(1).then(done.resolve, done.reject), expect(Promise.resolve(1)).resolves.toStart()]); await done.promise; });`,
				Output: []string{
					`test("t", async () => { const gate = Promise.withResolvers<number>(); const done = Promise.withResolvers<void>(); expect.extend({ toStart() { gate.resolve(1); return { pass: true, message: () => '' }; } }); await Promise.resolve([expect(gate.promise).resolves.toBe(1).then(done.resolve, done.reject), await expect(Promise.resolve(1)).resolves.toStart()]); await done.promise; });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `test("t", async () => { const gate = Promise.withResolvers<number>(); const done = Promise.withResolvers<void>(); await Promise.resolve([expect(gate.promise).resolves.toBe(1).then(done.resolve, done.reject), expect(Promise.resolve(() => { gate.resolve(1); throw new Error('boom'); })).resolves.toThrow('boom')]); await done.promise; });`,
				Output: []string{
					`test("t", async () => { const gate = Promise.withResolvers<number>(); const done = Promise.withResolvers<void>(); await Promise.resolve([expect(gate.promise).resolves.toBe(1).then(done.resolve, done.reject), await expect(Promise.resolve(() => { gate.resolve(1); throw new Error('boom'); })).resolves.toThrow('boom')]); await done.promise; });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `test("t", async () => { const assertions = [expect(Promise.resolve(1)).resolves.toBe(1), expect(Promise.resolve(2)).toResolve()]; await done; });`,
				Output: []string{
					`test("t", async () => { const assertions = [expect(Promise.resolve(1)).resolves.toBe(1), await expect(Promise.resolve(2)).toResolve()]; await done; });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Red-team regressions: non-combinator Promise methods, reject propagation, unsafe return/call/nested-destructuring autofixes.
			{
				Code: `test("t", async () => { await Promise.withResolvers(expect(p).resolves.toBe(1)); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `test("t", () => { Promise.withResolvers(expect(p).resolves.toBe(1)); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `test("t", async () => { const check = Promise.reject(expect(p).resolves.toBe(1)); await check.catch(() => {}); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "promisesWithAsyncAssertionsMustBeAwaited"},
				},
			},
			{
				Code: `function makeChecks(p: any) { return [expect(p).resolves.toBe(1)]; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `test("t", () => { const handle = (p: any) => p.then(() => {}); handle(expect(Promise.resolve(1)).resolves.toBe(1)); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Do not add `async` to done-callback tests/hooks, named constructors, or sync value-returning helpers; do not reorder custom matcher ahead of toResolve().
			{
				Code: `test("t", done => { expect(p).resolves.toBe(1).then(() => done(), done); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `beforeEach(done => { expect(p).resolves.toBe(1).then(() => done(), done); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `function Worker() { expect(p).resolves.toBe(1); } new Worker();`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `const cb: () => number = () => { expect(p).resolves.toBe(1); return 1; };`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `test("starts", async () => { const pending = [expect(Promise.resolve(1)).resolves.toHaveStarted(), expect(Promise.resolve(1)).toResolve()]; });`,
				Output: []string{
					`test("starts", async () => { const pending = [expect(Promise.resolve(1)).resolves.toHaveStarted(), await expect(Promise.resolve(1)).toResolve()]; });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Named done callbacks, aliased constructors, and sync expect.* helper returns must not receive `async`.
			{
				Code: `function finish(done: any) { expect(p).resolves.toBe(1).then(() => done(), done); } test("works", finish);`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `function finish(done: any) { expect(p).resolves.toBe(1).then(() => done(), done); } beforeEach(finish);`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `const finish = (cb: any) => { expect(p).resolves.toBe(1).then(() => cb(), cb); }; test("works", finish);`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `function helper() { expect(p).resolves.toBe(1); return expect.any(Number); }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `function helper() { expect(p).resolves.toBe(1); return expect.getState(); }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `function Worker() { expect(p).resolves.toBe(1); } const Alias = Worker; new Alias();`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `function Worker() { expect(p).resolves.toBe(1); } let Alias: any; Alias = Worker; new Alias();`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `let Worker: any; Worker = function() { expect(p).resolves.toBe(1); }; new Worker();`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `test("t", () => { expect(Promise.resolve(1)).resolves.toBe(1); return expect(Promise.resolve(2)).toResolve(); });`,
				Output: []string{
					`test("t", async () => { await expect(Promise.resolve(1)).resolves.toBe(1); return expect(Promise.resolve(2)).toResolve(); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Aliased Jest test registrations, setImmediate-forwarded completion callbacks, and instanceof targets must not receive `async`; table tests still autofix.
			{
				Code: `import { test as spec } from "@jest/globals"; spec("works", next => { expect(p).resolves.toBe(1).then(() => next(), next); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `import { test as spec } from "@jest/globals"; function finish(next: any) { expect(p).resolves.toBe(1).then(() => next(), next); } spec("works", finish);`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `test("works", next => { expect(p).resolves.toBe(1); setImmediate(next); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `test.each([1])("works %i", n => { expect(Promise.resolve(n)).resolves.toBe(n); });`,
				Output: []string{
					`test.each([1])("works %i", async n => { await expect(Promise.resolve(n)).resolves.toBe(n); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: "test.each`\n  a | b\n  ${1} | ${2}\n`('adds $a + $b', ({ a, b }, next) => { expect(Promise.resolve(a + b)).resolves.toBe(3); next(); });",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `test.each([10])("waits %dms", delay => { setTimeout(() => work(), delay); expect(Promise.resolve(1)).resolves.toBe(1); });`,
				Output: []string{
					`test.each([10])("waits %dms", async delay => { setTimeout(() => work(), delay); await expect(Promise.resolve(1)).resolves.toBe(1); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `function Worker() { expect(p).resolves.toBe(1); } function isWorker(v: unknown) { return v instanceof Worker; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `function Worker() { expect(p).resolves.toBe(1); } const Alias = Worker; function isWorker(v: unknown) { return v instanceof Alias; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Jest table arity done callbacks, assignment-bound test registrations, named FunctionExpression self-refs, Reflect.construct, jest.setTimeout, and shadowed `const test = it.each(...)`.
			{
				Code: `test.each([[1], [2]])("file access %i", (n, complete) => { expect(Promise.resolve(n)).resolves.toBe(n); fs.access("f", complete); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `test.each([[1, 2], [3]])("jagged row", (a, b) => { expect(Promise.resolve(a)).resolves.toBe(a); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: "test.each`\n  a | b\n  ${1} | ${2}\n`('file access', ({ a, b }, complete) => { expect(Promise.resolve(a + b)).resolves.toBe(3); fs.access('f', complete); });",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `let register: any; register = test; register("works", next => { expect(p).resolves.toBe(1); fs.access("f", next); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `test.each([[1, 2], [3, 4]])("sum %i %i", (a, b) => { expect(Promise.resolve(a + b)).resolves.toBe(a + b); });`,
				Output: []string{
					`test.each([[1, 2], [3, 4]])("sum %i %i", async (a, b) => { await expect(Promise.resolve(a + b)).resolves.toBe(a + b); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `test.each([1000])("timeout %i", timeout => { jest.setTimeout(timeout); expect(Promise.resolve(1)).resolves.toBe(1); });`,
				Output: []string{
					`test.each([1000])("timeout %i", async timeout => { jest.setTimeout(timeout); await expect(Promise.resolve(1)).resolves.toBe(1); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `const test = it.each([1000]); test("timeout %i", timeout => { expect(Promise.resolve(1)).resolves.toBe(1); });`,
				Output: []string{
					`const test = it.each([1000]); test("timeout %i", async timeout => { await expect(Promise.resolve(1)).resolves.toBe(1); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `const inspect = function Worker(value: unknown) { expect(p).resolves.toBe(1); return value instanceof Worker; };`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `const inspect = function Worker() { expect(p).resolves.toBe(1); return Worker.prototype.constructor; };`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `function Worker() { expect(p).resolves.toBe(1); } Reflect.construct(Worker, []);`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Conditional Jest registrations, Node timer/process imports, concurrent tables, const literal tables, and inline tables with spreads.
			{
				Code: `const { it } = require("@jest/globals"); const test = process.env.SKIP === "yes" ? it.skip : it; test("opens this file", finish => { expect(Promise.resolve(1)).resolves.toBe(1); fs.access("f", finish); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `const register = cond ? it.skip : it; register("opens this file", finish => { expect(Promise.resolve(1)).resolves.toBe(1); fs.access("f", finish); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `const timers = require("node:timers"); test.each(dynamicRows)("t", (n, ready) => { expect(Promise.resolve(n)).resolves.toBe(n); timers.setTimeout(ready, 0); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `const { setImmediate } = require("node:timers"); test.each(dynamicRows)("t", (n, ready) => { expect(Promise.resolve(n)).resolves.toBe(n); setImmediate(ready); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `const { nextTick } = require("node:process"); test.each(dynamicRows)("t", (n, ready) => { expect(Promise.resolve(n)).resolves.toBe(n); nextTick(ready); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `import { setTimeout } from "node:timers/promises"; test.each([10])("t", delay => { setTimeout(delay); expect(Promise.resolve(1)).resolves.toBe(1); });`,
				Output: []string{
					`import { setTimeout } from "node:timers/promises"; test.each([10])("t", async delay => { setTimeout(delay); await expect(Promise.resolve(1)).resolves.toBe(1); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `test.concurrent.each([[1, 2], [3]])("row", (n, optional) => { expect(Promise.resolve(n)).resolves.toBe(n); });`,
				Output: []string{
					`test.concurrent.each([[1, 2], [3]])("row", async (n, optional) => { await expect(Promise.resolve(n)).resolves.toBe(n); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `const rows = [[1], [2]]; test.each(rows)("row", (id, finish) => { expect(Promise.resolve(id)).resolves.toBe(id); fs.access("f", finish); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `test.each([[1], ...rest])("row", (id, finish) => { expect(Promise.resolve(id)).resolves.toBe(id); fs.access("f", finish); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `let run = test.each([[1, 2]]); run = run.each([[1]]); run("boom", (a, b) => { expect(Promise.resolve(a)).resolves.toBe(a); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `const { promises: { setTimeout } } = require("node:timers"); test.each([10, 20])("waits %dms", delay => { setTimeout(delay); expect(Promise.resolve(delay)).resolves.toBe(delay); });`,
				Output: []string{
					`const { promises: { setTimeout } } = require("node:timers"); test.each([10, 20])("waits %dms", async delay => { setTimeout(delay); await expect(Promise.resolve(delay)).resolves.toBe(delay); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Plain test.concurrent (still takes done), test.failing.each / test.concurrent.each tables, mixed/empty/spread tables, logical && guards, cyclic table aliases, and Node timers edge cases.
			{
				Code: `test.concurrent("opens this file", finish => { expect(Promise.resolve(1)).resolves.toBe(1); fs.access("f", finish); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `const run = test.concurrent; function finish(cb: any) { expect(Promise.resolve(1)).resolves.toBe(1); fs.access("f", cb); } run("opens", finish);`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `(/node/.test(process.release.name) && test.each([[1, 2]]))("t", (a, b) => { expect(Promise.resolve(a)).resolves.toBe(a); });`,
				Output: []string{
					`(/node/.test(process.release.name) && test.each([[1, 2]]))("t", async (a, b) => { await expect(Promise.resolve(a)).resolves.toBe(a); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `let run: any = test; const pairs = run.each([[1, 2], [3, 4]]); run = pairs; pairs("t", (a: number, b: number) => { expect(Promise.resolve(a)).resolves.toBe(a); });`,
				Output: []string{
					`let run: any = test; const pairs = run.each([[1, 2], [3, 4]]); run = pairs; pairs("t", async (a: number, b: number) => { await expect(Promise.resolve(a)).resolves.toBe(a); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `test.each([[], null, undefined])("mixed", v => { expect(Promise.resolve(1)).resolves.toBe(1); });`,
				Output: []string{
					`test.each([[], null, undefined])("mixed", async v => { await expect(Promise.resolve(1)).resolves.toBe(1); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `const rows = [[1, 2], [3]]; test.failing.each(rows)("row", (a, b) => { expect(Promise.resolve(a)).resolves.toBe(a); });`,
				Output: []string{
					`const rows = [[1, 2], [3]]; test.failing.each(rows)("row", async (a, b) => { await expect(Promise.resolve(a)).resolves.toBe(a); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `const runner = cond ? test.concurrent.each([[1]]) : test.each([[1, 2]]); runner("t", (a, b) => { expect(Promise.resolve(a)).resolves.toBe(a); });`,
				Output: []string{
					`const runner = cond ? test.concurrent.each([[1]]) : test.each([[1, 2]]); runner("t", async (a, b) => { await expect(Promise.resolve(a)).resolves.toBe(a); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `let timers: any = require("node:timers"); timers = timers.promises; test.each([10])("t", delay => { timers.setTimeout(delay); expect(Promise.resolve(1)).resolves.toBe(1); });`,
				Output: []string{
					`let timers: any = require("node:timers"); timers = timers.promises; test.each([10])("t", async delay => { timers.setTimeout(delay); await expect(Promise.resolve(1)).resolves.toBe(1); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `function run(require: any) { const timers = require("node:timers"); test.each([10])("t", delay => { timers.setTimeout(delay); expect(Promise.resolve(1)).resolves.toBe(1); }); }`,
				Output: []string{
					`function run(require: any) { const timers = require("node:timers"); test.each([10])("t", async delay => { timers.setTimeout(delay); await expect(Promise.resolve(1)).resolves.toBe(1); }); }`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `const rows = [[1], [2]]; expect(rows[0][0]).toBe(1); test.each(rows)("row", (id, finish) => { expect(Promise.resolve(id)).resolves.toBe(id); fs.access("f", finish); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `const rows = [[1]]; rows[0]["push"](2); test.each(rows)("row", (a, b) => { expect(Promise.resolve(a)).resolves.toBe(a); });`,
				Output: []string{
					`const rows = [[1]]; rows[0]["push"](2); test.each(rows)("row", async (a, b) => { await expect(Promise.resolve(a)).resolves.toBe(a); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `const extra = [[]]; test.each([...extra, []])("empty", finish => { expect(Promise.resolve(1)).resolves.toBe(1); fs.access("f", finish); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `import { default as timers } from "node:timers"; test.each(dynamicRows)("t", (n, finish) => { expect(Promise.resolve(n)).resolves.toBe(n); timers.setTimeout(finish, 0); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `test.concurrent.each([() => 1, () => 2])("fn row", fn => { fn(); expect(Promise.resolve(1)).resolves.toBe(1); });`,
				Output: []string{
					`test.concurrent.each([() => 1, () => 2])("fn row", async fn => { fn(); await expect(Promise.resolve(1)).resolves.toBe(1); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// createRequire Node timers, pre-reassignment timer capture, afterAll timer clearing, Array.of tables, 10-step alias narrowing cycle, and mixed 1D tables with const/void/spread.
			{
				Code: `import { createRequire } from "node:module"; const require = createRequire(import.meta.url); const timers = require("node:timers"); test.each(dynamicRows)("t", (n, finish) => { expect(Promise.resolve(n)).resolves.toBe(n); timers.setImmediate(finish); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `let timers: any = require("node:timers"); const { setImmediate: schedule } = timers; timers = timers.promises; test.each(dynamicRows)("t", (n, finish) => { expect(Promise.resolve(n)).resolves.toBe(n); schedule(finish); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `let timers: any = require("node:timers"); test.each(dynamicRows)("t", (n, finish) => { expect(Promise.resolve(n)).resolves.toBe(n); timers.setImmediate(finish); }); afterAll(() => { timers = null; });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `const runner = parallel ? test.concurrent.each([[1]]) : test.each(Array.of(1, 2)); runner("t", (n, finish) => { expect(Promise.resolve(n)).resolves.toBe(n); if (typeof finish === "function") fs.access("f", finish); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `let selected: any = test.each([[1, 2]]); let hub: any = test.each([[1, 2, 3, 4, 5, 6, 7, 8, 9, 10]]); let run: any = selected; run = test; let narrow: any = selected; narrow = test.each([[1]]); const late = narrow; hub = late; hub = run.each([[1, 2, 3, 4, 5, 6, 7, 8, 9]]); hub = run.each([[1, 2, 3, 4, 5, 6, 7, 8]]); hub = run.each([[1, 2, 3, 4, 5, 6, 7]]); hub = run.each([[1, 2, 3, 4, 5, 6]]); hub = run.each([[1, 2, 3, 4, 5]]); hub = run.each([[1, 2, 3, 4]]); hub = run.each([[1, 2, 3]]); hub = run.each([[1, 2]]); hub = late; selected = hub; selected("reads a file", (id: number, finish: any) => { expect(Promise.resolve(id)).resolves.toBe(id); fs.access("f", finish); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `const missing = null; test.each([missing, []])("t", v => { expect(Promise.resolve(1)).resolves.toBe(1); });`,
				Output: []string{
					`const missing = null; test.each([missing, []])("t", async v => { await expect(Promise.resolve(1)).resolves.toBe(1); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `test.each([void 0, []])("t", v => { expect(Promise.resolve(1)).resolves.toBe(1); });`,
				Output: []string{
					`test.each([void 0, []])("t", async v => { await expect(Promise.resolve(1)).resolves.toBe(1); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `const extra = [null]; test.each([...extra, []])("t", v => { expect(Promise.resolve(1)).resolves.toBe(1); });`,
				Output: []string{
					`const extra = [null]; test.each([...extra, []])("t", async v => { await expect(Promise.resolve(1)).resolves.toBe(1); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Shallow-spread mutation escape, depth-truncated table cache poisoning, no-op/restored timer writes, and Array.of() row elements.
			{
				Code: `const missing = null; const rows = [[1, 2], missing]; test.each([...[...rows]])("first", x => { expect(Promise.resolve(x)).resolves.toBe(x); }); test.each(rows)("second", (a, b) => { expect(Promise.resolve(a)).resolves.toBe(a); });`,
				Output: []string{
					`const missing = null; const rows = [[1, 2], missing]; test.each([...[...rows]])("first", async x => { await expect(Promise.resolve(x)).resolves.toBe(x); }); test.each(rows)("second", (a, b) => { expect(Promise.resolve(a)).resolves.toBe(a); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `let timers: any = require("node:timers"); timers ??= require("node:timers/promises"); test.each(dynamicRows)("t", (n, finish) => { expect(Promise.resolve(n)).resolves.toBe(n); timers.setImmediate(finish); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `let timers: any = require("node:timers"); timers = timers.promises; timers = require("node:timers"); test.each(dynamicRows)("t", (n, finish) => { expect(Promise.resolve(n)).resolves.toBe(n); timers.setImmediate(finish); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `test.each([Array.of(1), [1, 2]])("row", (a, b) => { expect(Promise.resolve(a)).resolves.toBe(a); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `const missing = null; const rows = [[1, 2], missing]; test.each([...[...rows]])("nested", (a, b) => { expect(Promise.resolve(a)).resolves.toBe(a); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `let timers: any = require("node:timers"); obj?.foo(timers = timers.promises); test.each(dynamicRows)("t", (n, finish) => { expect(Promise.resolve(n)).resolves.toBe(n); timers.setImmediate(finish); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `let timers: any = require("node:timers"); ({ a = (timers = timers.promises) } = obj); test.each(dynamicRows)("t", (n, finish) => { expect(Promise.resolve(n)).resolves.toBe(n); timers.setImmediate(finish); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Deeply nested spreads, wrapped `require` callees, non-test `.each` mutation,
			// mixed concurrent/dynamic tables, reassigned callback timers, exact-width tables,
			// `Array.of(...extra, [])`, and `describe.each` row mutation.
			{
				Code: `const rows = [[1], ...[...[...[[2]]]]]; test.each(rows)("read %p", (id, finish) => { expect(Promise.resolve(id)).resolves.toBe(id); fs.access("f", finish); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `const timers = require!("node:timers"); test.each(dynamicRows)("t", (n, finish) => { expect(Promise.resolve(n)).resolves.toBe(n); timers.setImmediate(finish); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `const timers = (require)("node:timers"); test.each(dynamicRows)("t", (n, finish) => { expect(Promise.resolve(n)).resolves.toBe(n); timers.setImmediate(finish); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `const timers = (require as typeof require)("node:timers"); test.each(dynamicRows)("t", (n, finish) => { expect(Promise.resolve(n)).resolves.toBe(n); timers.setImmediate(finish); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `const extra = [null]; queue.each(extra, visit); test.each([...extra, []])("t", finish => { expect(Promise.resolve(1)).resolves.toBe(1); fs.access("f", finish); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `const rows = [1, 2].map(n => n); const runner = parallel ? test.concurrent.each([[1]]) : test.each(rows); runner("t", (n, finish) => { expect(Promise.resolve(n)).resolves.toBe(n); if (typeof finish === "function") fs.access("f", finish); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `let schedule: any = require("node:timers").setImmediate; schedule = require("node:timers").setTimeout; test.each(dynamicRows)("t", (n, finish) => { expect(Promise.resolve(n)).resolves.toBe(n); schedule(finish); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `let schedule: any = require("node:timers").setImmediate; schedule = timers.promises.setTimeout; schedule = require("node:timers").setTimeout; test.each(dynamicRows)("t", (n, finish) => { expect(Promise.resolve(n)).resolves.toBe(n); schedule(finish); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `const cb = (done: any) => { expect(Promise.resolve(1)).resolves.toBe(1); done(); }; test.each([1])("t", cb); [cb].forEach(fn => test("other", fn));`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `const runner = cond ? test.each([1, 2]) : makeRunner(); runner("t", (done: any) => { expect(Promise.resolve(1)).resolves.toBe(1); done(); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Exported callback, same-file non-test runner branch, opaque concurrent branch,
			// aliased test import table, and imported timer reassignment.
			{
				Code: `export const work = (done: any) => { expect(Promise.resolve(1)).resolves.toBe(1); done(); }; test.each([[1]])("table", work);`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `const work = (done: any) => { expect(Promise.resolve(1)).resolves.toBe(1); done(); }; export const exported = work; test.each([[1]])("table", work);`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `function customRunner(name: string, cb: any) { cb(() => {}); } const run = cond ? test.each([[1]]) : customRunner; run("works", (done: any) => { expect(Promise.resolve(1)).resolves.toBe(1); done(); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `const run = cond ? test.concurrent.each([[1]]) : unknownRunner; function work(done: any) { expect(Promise.resolve(1)).resolves.toBe(1); done(); } test.each([[1]])("table", work); run("custom", work);`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `import { test as spec } from "@jest/globals"; const rows = [[1, 2]]; spec.each(rows)("row", (a, b, finish) => { expect(Promise.resolve(a)).resolves.toBe(a); fs.access("f", finish); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `import { setTimeout as st } from "node:timers"; let schedule: any = require("node:timers").setImmediate; schedule = st; test.each(dynamicRows)("works", (x, done) => { expect(Promise.resolve(x)).resolves.toBe(x); schedule(done); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `import * as nt from "node:timers"; let timers: any = require("node:timers"); timers = nt; test.each(dynamicRows)("works", (x, finish) => { expect(Promise.resolve(x)).resolves.toBe(x); timers.setImmediate(finish); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `let timers: any = require("node:timers"); beforeAll(() => { timers = timers.promises; }); test.each([1, 2])("t", delay => { timers.setTimeout(delay); expect(Promise.resolve(1)).resolves.toBe(1); });`,
				Output: []string{
					`let timers: any = require("node:timers"); beforeAll(() => { timers = timers.promises; }); test.each([1, 2])("t", async delay => { timers.setTimeout(delay); await expect(Promise.resolve(1)).resolves.toBe(1); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `let timers: any = require("node:timers"); test.each([1, 2])("t", delay => { timers.setTimeout(delay); expect(Promise.resolve(1)).resolves.toBe(1); }); timers = timers.promises;`,
				Output: []string{
					`let timers: any = require("node:timers"); test.each([1, 2])("t", async delay => { timers.setTimeout(delay); await expect(Promise.resolve(1)).resolves.toBe(1); }); timers = timers.promises;`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `const extra = [null]; test.each(Array.of(...extra, []))("t", v => { expect(Promise.resolve(1)).resolves.toBe(1); });`,
				Output: []string{
					`const extra = [null]; test.each(Array.of(...extra, []))("t", async v => { await expect(Promise.resolve(1)).resolves.toBe(1); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `const rows = [[1], [2]]; describe.each([...rows, null])("s", row => { if (Array.isArray(row)) row.push(3); }); test.each(rows)("t", (a, b) => { expect(Promise.resolve(a)).resolves.toBe(a); });`,
				Output: []string{
					`const rows = [[1], [2]]; describe.each([...rows, null])("s", row => { if (Array.isArray(row)) row.push(3); }); test.each(rows)("t", async (a, b) => { await expect(Promise.resolve(a)).resolves.toBe(a); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
		},
	)
}

func TestJestValidExpectSourceOnlyMode(t *testing.T) {
	root := fixtures.GetRootDir()
	code := `async function run(pending: Promise<unknown>[]) { const p = Promise.resolve(1); await Promise.try(check => pending.push(check), expect(p).resolves.toBe(1)); }`
	fileName := tspath.ResolvePath(root.Dir, "jest-source-only-floating.ts")
	fs := utils.NewOverlayVFS(root.FS, map[string]string{fileName: code})
	host := utils.CreateCompilerHost(root.Dir, fs)
	sourceProgram, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		RootFileNames:   []string{fileName},
		Host:            host,
		CompilerOptions: &core.CompilerOptions{Module: core.ModuleKindESNext},
		SingleThreaded:  true,
	})
	if err != nil {
		t.Fatalf("NewFromRoots: %v", err)
	}
	if sourceProgram.CanProvideTypeChecker(sourceProgram.SourceFiles()[0]) {
		t.Fatal("expected a source-only Program with no TypeChecker")
	}
	lintPlan, err := linter.PrepareLintPlan(linter.PrepareLintPlanOptions{
		Programs:         []*lintprogram.Program{sourceProgram},
		TargetsByProgram: [][]string{{fileName}},
		SingleThreaded:   true,
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:     valid_expect.ValidExpectRule.Name,
				Severity: rule.SeverityError,
				Run: func(ctx rule.RuleContext) rule.RuleListeners {
					return valid_expect.ValidExpectRule.Run(ctx, nil)
				},
			}}
		},
	})
	if err != nil {
		t.Fatalf("PrepareLintPlan: %v", err)
	}
	var diagnostics []rule.RuleDiagnostic
	if _, err := linter.RunLinter(linter.RunLinterOptions{
		SingleThreaded: true,
		LintPlan:       lintPlan,
		Consumer: rule.DiagnosticConsumer{
			Report: func(d rule.RuleDiagnostic) {
				diagnostics = append(diagnostics, d)
			},
		},
	}); err != nil {
		t.Fatalf("RunLinter: %v", err)
	}
	if len(diagnostics) != 1 {
		t.Fatalf("reported %d diagnostics; want 1", len(diagnostics))
	}
}
