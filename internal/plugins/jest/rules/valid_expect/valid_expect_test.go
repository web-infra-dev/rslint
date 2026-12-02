package valid_expect_test

import (
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"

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
			// Synchronous custom matchers are report-only (converting them to `async`
			// turns synchronous throws/invalid returns into rejected Promises);
			// already-`async` custom matchers still autofix `await`.
			{
				Code: `expect.extend({
  toResolve(obj) {
    this.isNot
      ? expect(obj).toBe(true)
      : expect(obj).resolves.not.toThrow();
  }
});
      `,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited", Column: 9, EndColumn: 43},
				},
			},
			{
				Code: `expect.extend({
  async toResolve(obj) {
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
			// Jest `.resolves`/`.rejects` returns the subject's own `.then(...)` result,
			// so a synchronous Promise input (`SynchronousPromise`) invokes `.then(cb)`
			// synchronously. Sync handlers stay report-only; already-`async` handlers
			// (next case) still autofix `await`.
			{
				Code: `test("valid-expect", () => {
  return expect(functionReturningAPromise()).resolves.toEqual(1).then(() => {
    expect(Promise.resolve(2)).resolves.toBe(1);
  });
});
      `,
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
			// In Jest, any sync function with required parameters (`fn.length > 0`) may
			// receive a completion callback via `test`, hooks, `test.each`, aliases, or
			// custom wrappers and must not be auto-converted to `async`; already-`async`
			// and zero-length callbacks still autofix safely, and constructors/instanceof
			// targets never receive `async`.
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
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `test.each([1])("works %i", async n => { expect(Promise.resolve(n)).resolves.toBe(n); });`,
				Output: []string{
					`test.each([1])("works %i", async n => { await expect(Promise.resolve(n)).resolves.toBe(n); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `test.each([1])("zero-length callback", () => { expect(Promise.resolve(1)).resolves.toBe(1); });`,
				Output: []string{
					`test.each([1])("zero-length callback", async () => { await expect(Promise.resolve(1)).resolves.toBe(1); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `test.each([1])("rest callback", (...args: any[]) => { expect(Promise.resolve(args[0])).resolves.toBe(1); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `test.each([1])("defaulted callback", (x = 1) => { expect(Promise.resolve(x)).resolves.toBe(1); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `test("defaulted done callback under ES5 emit", (done = () => {}) => { expect(Promise.resolve(1)).resolves.toBe(1); setTimeout(() => done(), 0); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `function verify(done = () => {}) { expect(Promise.resolve(1)).resolves.toBe(1); done(); } test("finishes", done => verify(done));`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `const { describe } = require("@jest/globals"); describe("s", () => { expect(Promise.resolve(1)).resolves.toBe(1); test("passes", () => { expect(1).toBe(1); }); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `const suite = describe; suite("s", () => { expect(Promise.resolve(1)).resolves.toBe(1); test("passes", () => { expect(1).toBe(1); }); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `const check = expect; check(() => { expect(Promise.resolve(1)).resolves.toBe(1); }).not.toThrow();`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `const suite = { register() { expect(Promise.resolve(1)).resolves.toBe(1); test("p", () => { expect(1).toBe(1); }); } }; describe("suite", suite.register);`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `const service = { run() { expect(Promise.resolve(1)).resolves.toBe(1); } }; expect(service.run).not.toThrow();`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `function alwaysThrows() { expect(Promise.resolve(1)).resolves.toBe(1); throw new Error("boom"); } expect(() => alwaysThrows()).toThrow("boom");`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `function getStatus(client: any) { expect(Promise.resolve(1)).resolves.toBe(1); return client.expect().resolves.status(); }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `import { expect as check } from "@jest/globals"; check.extend({ toComplete(value: unknown) { check(Promise.resolve(value)).resolves.toBe(value); return Promise.resolve({ pass: true, message: () => "" }); } });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `import { expect as check } from "@jest/globals"; check.extend({ async toComplete(value: unknown) { check(Promise.resolve(value)).resolves.toBe(value); return Promise.resolve({ pass: true, message: () => "" }); } });`,
				Output: []string{
					`import { expect as check } from "@jest/globals"; check.extend({ async toComplete(value: unknown) { await check(Promise.resolve(value)).resolves.toBe(value); return Promise.resolve({ pass: true, message: () => "" }); } });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `test("t", () => { expect(Promise.resolve(1)).resolves.toBe(1); return new Promise(resolve => resolve(2)).then(v => v); });`,
				Output: []string{
					`test("t", async () => { await expect(Promise.resolve(1)).resolves.toBe(1); return new Promise(resolve => resolve(2)).then(v => v); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `const log: string[] = []; function start() { expect(Promise.resolve(1)).resolves.toBe(1); return new Promise(resolve => { log.push("started"); resolve(42); }); }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `let raw = "{bad"; function run() { expect(Promise.resolve(1)).resolves.toBe(1); return Promise.all([JSON.parse(raw)]); }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `const shared = Promise.resolve(42); function getShared(): Promise<number> { return shared; } function run() { expect(Promise.resolve(1)).resolves.toBe(1); return getShared(); }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `export {}; interface Promise<T> { then<R>(fn: (v: T) => R): R; } function makeBox(): Promise<number> { return { then: fn => fn(1) }; } const box = makeBox(); box.then(() => { expect(globalThis.Promise.resolve(1)).resolves.toBe(1); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `let shouldThrow = true; const fw = require("@jest/globals"); fw.fit = (cb: () => void) => cb(); test("t", () => { expect(() => fw.fit(() => { expect(Promise.resolve(1)).resolves.toBe(1); if (shouldThrow) throw new Error("boom"); })).toThrow("boom"); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Strict modifier allowlist, destructuring defaults, native Promise type checks,
			// expect.extend throws, Case 4 fresh-promise/statement/escape checks, and dynamic keys.
			{
				Code: `let shouldThrow = true; (test as any).runSync = (cb: () => void) => cb(); test("t", () => { expect(() => (test as any).runSync(() => { expect(Promise.resolve(1)).resolves.toBe(1); if (shouldThrow) throw new Error("boom"); })).toThrow("boom"); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `let shouldThrow = true; const { fit = (cb: () => void) => cb() } = require("@jest/globals"); test("t", () => { expect(() => fit(() => { expect(Promise.resolve(1)).resolves.toBe(1); if (shouldThrow) throw new Error("boom"); })).toThrow("boom"); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `class SyncBox<T> { constructor(private v: T) {} then<R>(fn: (x: T) => R): R { return fn(this.v); } } const box = new SyncBox(1); box.then(() => { expect(Promise.resolve(1)).resolves.toBe(1); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `let maybe: Promise<number> | undefined = undefined; function getMaybe() { expect(Promise.resolve(1)).resolves.toBe(1); return maybe; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `expect.extend({ toMatchValue(received: unknown) { if (received == null) { throw new TypeError("null"); } expect(Promise.resolve(received)).resolves.toBe(received); return Promise.resolve({ pass: true, message: () => "" }); } });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `let raw = "{bad"; function parseAndCheck() { const data = JSON.parse(raw); expect(Promise.resolve(data.id)).resolves.toBe(1); return Promise.resolve(data); }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `const log: string[] = []; function start() { expect(Promise.resolve(1)).resolves.toBe(1); log.push("started"); return Promise.resolve("done"); }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `const cached = Promise.resolve(42); function getCached() { expect(Promise.resolve(1)).resolves.toBe(1); return Promise.resolve(cached); }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `function Worker() { expect(Promise.resolve(1)).resolves.toBe(1); return Promise.resolve({ ok: true }); } const registry = { Worker }; new registry.Worker();`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `let k: string = "toString"; function getTag() { expect(Promise.resolve(1)).resolves.toBe(1); return (expect(Promise.resolve(1)).resolves as any)[k](); }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "matcherNotFound"},
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `const check = expect; check.extend({ toComplete(value: unknown) { expect(Promise.resolve(value)).resolves.toBe(value); return Promise.resolve({ pass: true, message: () => "" }); } });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `const check = expect; check.extend({ async toComplete(value: unknown) { expect(Promise.resolve(value)).resolves.toBe(value); return Promise.resolve({ pass: true, message: () => "" }); } });`,
				Output: []string{
					`const check = expect; check.extend({ async toComplete(value: unknown) { await expect(Promise.resolve(value)).resolves.toBe(value); return Promise.resolve({ pass: true, message: () => "" }); } });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `test("optional ts param still has runtime length 1", (done?: () => void) => { expect(Promise.resolve(1)).resolves.toBe(1); done?.(); });`,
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
				Code: `const rows = [[1], [2]]; const spec = test; spec.each(rows)("reads %i", (id, finish) => { expect(Promise.resolve(id)).resolves.toBe(id); fs.access("f", finish); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `import { test as fixtureTest } from "./fixture"; fixtureTest.each([[1]])("t", finish => { expect(Promise.resolve(1)).resolves.toBe(1); setImmediate(finish); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `const rows = [1, 2].map(n => n); const runner = parallel ? test.concurrent.each([[1]]) : test.each(rows); runner("t", (n, finish) => { expect(Promise.resolve(n)).resolves.toBe(n); if (finish) fs.access("f", finish); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `let schedule: any = require("node:timers").setImmediate; const defer = setTimeout; schedule = defer; test.each(dynamicRows)("t", (n, finish) => { expect(Promise.resolve(n)).resolves.toBe(n); schedule(finish); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `const rows = [[1], ...[...[...[[2]]]]]; test.each(rows)("read %p", (id, finish) => { expect(Promise.resolve(id)).resolves.toBe(id); fs.access("f", finish); });`,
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
			{
				Code: `const suite = { run(done: () => void) { expect(Promise.resolve(1)).resolves.toBe(1).then(() => done(), done); } }; test("works", suite.run);`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `class Suite { static run(done: () => void) { expect(Promise.resolve(1)).resolves.toBe(1).then(() => done(), done); } } test("works", Suite.run);`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `function Worker() { expect(Promise.resolve(1)).resolves.toBe(1); } const Bound = Worker.bind(null); new Bound();`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `new ((function () { expect(Promise.resolve(1)).resolves.toBe(1); }).bind(null))();`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `function Worker() { expect(Promise.resolve(1)).resolves.toBe(1); } expect({}).not.toBeInstanceOf(Worker);`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `describe("suite", () => { expect(Promise.resolve(1)).resolves.toBe(1); test("passes", () => { expect(1).toBe(1); }); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `function suite() { expect(Promise.resolve(1)).resolves.toBe(1); test("passes", () => { expect(1).toBe(1); }); } describe("suite", suite);`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `import { describe as suite, test, expect } from "@jest/globals"; suite("s", () => { expect(Promise.resolve(1)).resolves.toBe(1); test("passes", () => { expect(1).toBe(1); }); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `function failSync(flag = true) { if (flag) throw new Error("boom"); } function run() { expect(Promise.resolve(1)).resolves.toBe(1); failSync(); } expect(run).toThrow("boom");`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `function failSync(flag = true) { if (flag) throw new Error("boom"); } const exec = () => { expect(Promise.resolve(1)).resolves.toBe(1); failSync(); }; new Promise<void>(exec);`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `const p = new Promise<void>(() => { expect(Promise.resolve(1)).resolves.toBe(1); throw new Error("sync boom"); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `expect(() => { expect(Promise.resolve(1)).resolves.toBe(1); throw new Error("boom"); }).toThrow("boom");`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `const schema: any = { catch(fallback: number) { return { fallback }; } }; function makeSchema() { expect(Promise.resolve(1)).resolves.toBe(1); return schema.catch(0); }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `const stub: any = { resolves(v: number) { return { value: v }; } }; function makeStub() { expect(Promise.resolve(1)).resolves.toBe(1); return stub.resolves(42); }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Awaited values are unwrapped (not Promises): `(await loadSchema()).catch(cb)`
			// can invoke `cb` synchronously (e.g. Zod schema `.catch()`).
			{
				Code: `const loadSchema = async () => ({ catch(cb: (ctx: { input: string }) => void) { return { parse(input: string) { cb({ input }); } }; } }); test("awaited schema catch", async () => { (await loadSchema()).catch(({ input }) => { expect(Promise.resolve(input)).resolves.toBe("bad"); }).parse("bad"); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `const loadSchema = async () => ({ catch(cb: () => void) { return { parse() { cb(); } }; } }); test("awaited schema zero-arg catch", async () => { (await loadSchema()).catch(() => { expect(Promise.resolve(1)).resolves.toBe(1); }).parse(); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// `Promise.resolve(p)` returns `p` unchanged when `p` is already a Promise,
			// preserving any spied/mocked `p.then` that runs synchronously.
			{
				Code: `test("spied Promise.resolve(p).then", () => { const p = Promise.resolve(7); let seen = 0; Promise.resolve(p).then(value => { expect(Promise.resolve(value)).resolves.toBe(7); seen = value; }); expect(seen).toBe(7); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `test("spied Promise.resolve(p).then zero-arg", () => { const p = Promise.resolve(7); let seen = 0; Promise.resolve(p).then(() => { expect(Promise.resolve(7)).resolves.toBe(7); seen = 7; }); expect(seen).toBe(7); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `test("spied Promise.resolve(p).then chained", () => { const p = Promise.resolve(7); Promise.resolve(p).then(x => x).then(() => { expect(Promise.resolve(7)).resolves.toBe(7); }); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// A `PromiseLike<T>` variable initialized from `Promise.resolve(7)` can be
			// spied synchronously and must not be treated as a fresh native Promise.
			{
				Code: `test("spied PromiseLike variable", () => { const p: PromiseLike<number> = Promise.resolve(7); let seen = 0; p.then(() => { expect(Promise.resolve(7)).resolves.toBe(7); seen = 7; }); expect(seen).toBe(7); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Native Promise handlers with parameters (including `done`) are never Jest
			// test-runner `done` callbacks and still autofix.
			{
				Code: `test("native promise value handler", () => { return Promise.resolve(7).then(value => { expect(Promise.resolve(value)).resolves.toBe(7); }); });`,
				Output: []string{
					`test("native promise value handler", () => { return Promise.resolve(7).then(async value => { await expect(Promise.resolve(value)).resolves.toBe(7); }); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `test("native promise error handler", () => { return Promise.reject(7).catch(error => { expect(Promise.resolve(error)).resolves.toBe(7); }); });`,
				Output: []string{
					`test("native promise error handler", () => { return Promise.reject(7).catch(async error => { await expect(Promise.resolve(error)).resolves.toBe(7); }); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `test("native promise done-named handler", () => { return Promise.resolve(7).then(done => { expect(Promise.resolve(done)).resolves.toBe(7); }); });`,
				Output: []string{
					`test("native promise done-named handler", () => { return Promise.resolve(7).then(async done => { await expect(Promise.resolve(done)).resolves.toBe(7); }); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Stored `Promise<T>` variables, factory methods typed as `Promise<T>`, and
			// `expect(nonFresh).resolves`/`.rejects` chains can deliver callbacks
			// synchronously (spied `.then`, `SynchronousPromise`, Promise subclasses),
			// so their sync `.then` handlers stay report-only until marked `async`.
			{
				Code: `class Users { static all(): Promise<number> { return Promise.resolve(7); } } test("factory typed as Promise<T>", () => { return Users.all().then(() => { expect(Promise.resolve(1)).resolves.toBe(1); }); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `declare const condition: boolean; test("stored narrowed Promise<T> variable", () => { const task = condition ? Promise.resolve(7) : undefined; if (!task) throw new Error("missing"); return task.then(() => { expect(Promise.resolve(7)).resolves.toBe(7); }); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `test("stored Promise.resolve(p) alias with spied then", () => { const p = Promise.resolve(7); const same = Promise.resolve(p); let seen = 0; same.then(() => { expect(Promise.resolve(7)).resolves.toBe(7); seen = 7; }); expect(seen).toBe(7); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `class Immediate<T> extends Promise<T> {} test("destructured subclass withResolvers", () => { const { promise, resolve } = Immediate.withResolvers<number>(); resolve(7); promise.then(() => { expect(Promise.resolve(7)).resolves.toBe(7); }); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `declare const SynchronousPromise: { resolve<T>(v: T): Promise<T> }; test("expect resolves preserves synchronous input scheduling", async () => { let notified = false; const completion = expect(SynchronousPromise.resolve(7)).resolves.toBe(7).then(value => { expect(Promise.resolve(value)).resolves.toBeUndefined(); notified = true; }); expect(notified).toBe(true); await completion; });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `declare const SynchronousPromise: { reject(e: unknown): Promise<never> }; test("expect rejects preserves synchronous input scheduling", async () => { let notified = false; const completion = expect(SynchronousPromise.reject(new Error("boom"))).rejects.toThrow("boom").then(value => { expect(Promise.resolve(value)).resolves.toBeUndefined(); notified = true; }); expect(notified).toBe(true); await completion; });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Known primitive `Promise.resolve(value)` allocates a fresh native Promise.
			{
				Code: `test("primitive Promise.resolve binding", () => { const value: number = 7; return Promise.resolve(value).then(() => { expect(Promise.resolve(value)).resolves.toBe(7); }); });`,
				Output: []string{
					`test("primitive Promise.resolve binding", () => { const value: number = 7; return Promise.resolve(value).then(async () => { await expect(Promise.resolve(value)).resolves.toBe(7); }); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// `object` (`TypeFlagsNonPrimitive`), `void` callbacks, spreads, and
			// Promise subclasses with `any`-typed `then` overrides must stay report-only.
			{
				Code: `test("object-typed Promise.resolve arg", () => { const obj: object = Promise.resolve(7); Promise.resolve(obj).then(() => { expect(Promise.resolve(7)).resolves.toBe(7); }); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `test("void-typed Promise.resolve arg", () => { const p = Promise.resolve(7); const get: () => void = () => p; Promise.resolve(get()).then(() => { expect(Promise.resolve(7)).resolves.toBe(7); }); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `test("spread Promise.resolve arg", () => { const empty: [] = []; const p = Promise.resolve(7); Promise.resolve(...empty, p).then(() => { expect(Promise.resolve(7)).resolves.toBe(7); }); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `class SyncPromise<T> extends Promise<T> { override then(cb?: any): any { cb?.(7); return Promise.resolve(7); } } test("any-typed subclass then", () => { SyncPromise.resolve(7).then(() => { expect(Promise.resolve(7)).resolves.toBe(7); }); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Mutable property covariance can store a spied Promise inside a `number`-typed
			// field, so `Promise.resolve(box.value)` is not syntactically fresh.
			{
				Code: `test("covariant number field holding spied Promise", () => { const p = Promise.resolve(7); const box: { value: number } = { value: 0 }; const slot: { value: number | Promise<number> } = box; slot.value = p; Promise.resolve(box.value).then(() => { expect(Promise.resolve(7)).resolves.toBe(7); }); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Shadowed local `interface Promise<T>` in an external module triggers TS1064 if
			// converted to `async`, whereas a top-level `interface Promise<T>` in a script
			// file augments the global `Promise` and still autofixes safely.
			{
				Code: `export {}; interface Promise<T> extends globalThis.Promise<T> { __tag?: true } test("local Promise annotation", (): Promise<void> => { expect(globalThis.Promise.resolve(1)).resolves.toBe(1); return globalThis.Promise.resolve(); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `interface Promise<T> { readonly traceId?: string; } test("script global Promise augmentation", (): Promise<void> => { expect(Promise.resolve(1)).resolves.toBe(1); return Promise.resolve(); });`,
				Output: []string{
					`interface Promise<T> { readonly traceId?: string; } test("script global Promise augmentation", async (): Promise<void> => { await expect(Promise.resolve(1)).resolves.toBe(1); return Promise.resolve(); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Narrowed `.finally(cleanup: () => undefined)` signature via `as` must not
			// convert the cleanup callback to `async` (TS2345).
			{
				Code: `interface CleanupTarget { finally(cleanup: () => undefined): Promise<number>; } test("uses a synchronous cleanup", async () => { await (Promise.resolve(7).then as () => CleanupTarget)().finally(() => { expect(Promise.resolve(7)).resolves.toBe(7); }); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `interface OverloadedCleanup { (): undefined; (x: number): void; } interface CleanupTarget { finally(cleanup: OverloadedCleanup): Promise<number>; } test("overloaded cleanup signature", async () => { await (Promise.resolve(7).then as () => CleanupTarget)().finally(() => { expect(Promise.resolve(7)).resolves.toBe(7); }); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `interface CleanupTarget { finally(cleanup: () => undefined): Promise<number>; } interface NativeApi { resolve(n: number): CleanupTarget; } const P = Promise as unknown as NativeApi; test("constructor alias cast cleanup", async () => { await P.resolve(7).finally(() => { expect(Promise.resolve(7)).resolves.toBe(7); }); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Contextual return assignability: `Promise<void>` is rejected by
			// `void | Promise<number>` (TS2345) and `void | SubPromise<void>`,
			// accepted by `void | object`, and a `Promise<number>`-returning
			// callback is accepted by `void | Promise<number>`.
			{
				Code: `interface CleanupResult { finally(cleanup: () => void | Promise<number>): Promise<number>; } const Native: { resolve(n: number): CleanupResult } = Promise; test("cleanup requires number promise", async () => { await Native.resolve(7).finally(() => { expect(Promise.resolve(7)).resolves.toBe(7); }); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `declare const flag: boolean; interface CleanupResult { finally(cleanup: () => void | Promise<number>): Promise<number>; } const Native: { resolve(n: number): CleanupResult } = Promise; test("cleanup union return merges undefined", async () => { await Native.resolve(7).finally(() => { if (flag) return; expect(Promise.resolve(7)).resolves.toBe(7); return Promise.resolve(42); }); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `interface CleanupResult { finally(cleanup: () => void | Promise<number>): Promise<number>; } const Native: { resolve(n: number): CleanupResult } = Promise; test("cleanup returns Promise<number>", async () => { await Native.resolve(7).finally(() => { expect(Promise.resolve(7)).resolves.toBe(7); return Promise.resolve(42); }); });`,
				Output: []string{
					`interface CleanupResult { finally(cleanup: () => void | Promise<number>): Promise<number>; } const Native: { resolve(n: number): CleanupResult } = Promise; test("cleanup returns Promise<number>", async () => { await Native.resolve(7).finally(async () => { await expect(Promise.resolve(7)).resolves.toBe(7); return Promise.resolve(42); }); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `interface CleanupResult { finally(cleanup: () => void | object): Promise<number>; } const Native: { resolve(n: number): CleanupResult } = Promise; test("cleanup accepts object", async () => { await Native.resolve(7).finally(() => { expect(Promise.resolve(7)).resolves.toBe(7); }); });`,
				Output: []string{
					`interface CleanupResult { finally(cleanup: () => void | object): Promise<number>; } const Native: { resolve(n: number): CleanupResult } = Promise; test("cleanup accepts object", async () => { await Native.resolve(7).finally(async () => { await expect(Promise.resolve(7)).resolves.toBe(7); }); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `interface TaggedPromise<T> extends Promise<T> { readonly tag: 1; } declare function mkTagged(): TaggedPromise<void>; interface CleanupResult { finally(cleanup: () => void | TaggedPromise<void>): Promise<number>; } const Native: { resolve(n: number): CleanupResult } = Promise; test("cleanup requires TaggedPromise", async () => { await Native.resolve(7).finally(() => { expect(Promise.resolve(7)).resolves.toBe(7); return mkTagged(); }); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Undefined return parts in `.then(...)` (`Promise<number> | undefined` and `PromiseLike<undefined>`) still autofix.
			{
				Code: `declare const flag: boolean; test("then with conditional Promise return", async () => { await Promise.resolve(7).then(() => { expect(Promise.resolve(7)).resolves.toBe(7); if (flag) return Promise.resolve(42); }); });`,
				Output: []string{
					`declare const flag: boolean; test("then with conditional Promise return", async () => { await Promise.resolve(7).then(async () => { await expect(Promise.resolve(7)).resolves.toBe(7); if (flag) return Promise.resolve(42); }); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `declare const pl: PromiseLike<undefined>; test("then returning PromiseLike<undefined>", async () => { await Promise.resolve(7).then(() => { expect(Promise.resolve(7)).resolves.toBe(7); return pl; }); });`,
				Output: []string{
					`declare const pl: PromiseLike<undefined>; test("then returning PromiseLike<undefined>", async () => { await Promise.resolve(7).then(async () => { await expect(Promise.resolve(7)).resolves.toBe(7); return pl; }); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Outer generic / indexed / conditional / structural targets must not introduce TS2345.
			{
				Code: `function run<T>() { interface CleanupResult { finally(cleanup: () => void | T): Promise<number>; } const Native: { resolve(n: number): CleanupResult } = Promise; return Native.resolve(7).finally(() => { expect(Promise.resolve(7)).resolves.toBe(7); }); }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `function run<T extends { k: number }>() { interface CleanupResult { finally(cleanup: () => void | T["k"]): Promise<number>; } const Native: { resolve(n: number): CleanupResult } = Promise; return Native.resolve(7).finally(() => { expect(Promise.resolve(7)).resolves.toBe(7); }); }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `function run<T>() { interface CleanupResult { finally(cleanup: () => void | (T extends string ? number : boolean)): Promise<number>; } const Native: { resolve(n: number): CleanupResult } = Promise; return Native.resolve(7).finally(() => { expect(Promise.resolve(7)).resolves.toBe(7); }); }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `interface WeirdThenable { then(onfulfilled?: (v: number) => void): void; catch(): Promise<void>; } declare function mkWeird(): WeirdThenable; interface CleanupResult { finally(cleanup: () => { catch(): Promise<void> }): Promise<number>; } const Native: { resolve(n: number): CleanupResult } = Promise; test("structural catch target", async () => { await Native.resolve(7).finally(() => { expect(Promise.resolve(7)).resolves.toBe(7); return mkWeird(); }); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Invalid awaited Promise targets (`Promise<{ then(): void }>`) must not introduce TS1058.
			{
				Code: `type BadPromise = Promise<{ then(): void }>; declare const p: BadPromise; test("TS1058 annotated return", (): BadPromise => { expect(Promise.resolve(7)).resolves.toBe(7); return p; });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `declare const p: Promise<{ then(): void }>; interface CleanupResult { finally(cleanup: () => Promise<{ then(): void }>): Promise<number>; } const Native: { resolve(n: number): CleanupResult } = Promise; test("TS1058 inferred return", async () => { await Native.resolve(7).finally(() => { expect(Promise.resolve(7)).resolves.toBe(7); return p; }); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `type BadUnion = Promise<{ then(): void } | number>; declare const p: BadUnion; test("TS1058 annotated union inside Promise", (): BadUnion => { expect(Promise.resolve(7)).resolves.toBe(7); return p; });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `declare const flag: boolean; declare const p: Promise<{ then(): void }>; test("TS1058 union with undefined return", async () => { await Promise.resolve(7).finally(() => { expect(Promise.resolve(7)).resolves.toBe(7); if (flag) return p; }); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `declare const p: Promise<{ then(): void } | number>; interface CleanupResult { finally(cleanup: () => void | Promise<{ then(): void } | number>): Promise<number>; } const Native: { resolve(n: number): CleanupResult } = Promise; test("TS1058 inferred union inside Promise", async () => { await Native.resolve(7).finally(() => { expect(Promise.resolve(7)).resolves.toBe(7); return p; }); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `interface BadSelf { then(f: (v: BadSelf | number) => any): any; } declare const p: Promise<BadSelf>; test("TS1062 cyclic union thenable", (): Promise<BadSelf> => { expect(Promise.resolve(7)).resolves.toBe(7); return p; });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Under modern targets (`target >= ES2015`, such as default `esnext`),
			// type aliases to global `Promise<T>` compile and run safely when `async`
			// is inserted; ES5 TS1055 / TS2529 guards are tested under `target-es5`.
			{
				Code: `type Task<T> = Promise<T>; test("waits for work", (): Task<void> => { expect(Promise.resolve(7)).resolves.toBe(7); return Promise.resolve(); });`,
				Output: []string{
					`type Task<T> = Promise<T>; test("waits for work", async (): Task<void> => { await expect(Promise.resolve(7)).resolves.toBe(7); return Promise.resolve(); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `declare function loadWork(): Promise<void>; test("ReturnType annotation", (): ReturnType<typeof loadWork> => { expect(Promise.resolve(7)).resolves.toBe(7); return Promise.resolve(); });`,
				Output: []string{
					`declare function loadWork(): Promise<void>; test("ReturnType annotation", async (): ReturnType<typeof loadWork> => { await expect(Promise.resolve(7)).resolves.toBe(7); return Promise.resolve(); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `export {}; const Promise = { from: "fixture" }; test("waits on native async target", () => { expect(globalThis.Promise.resolve(7)).resolves.toBe(7); });`,
				Output: []string{
					`export {}; const Promise = { from: "fixture" }; test("waits on native async target", async () => { await expect(globalThis.Promise.resolve(7)).resolves.toBe(7); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Union of callback signatures: an arm whose parameter type is incompatible
			// with `fn` (`string` vs `'ready'`) or requires extra properties/construct
			// signatures must not rescue a rejecting arm (TS2345).
			{
				Code: `type Handler = ((value: "ready") => void | (() => void)) | ((value: string) => void | object); interface NativeThen { then(handler: Handler): Promise<void>; } const Native: { resolve(v: "ready"): NativeThen } = Promise; test("union callback parameter mismatch", async () => { await Native.resolve("ready").then((value: "ready") => { expect(Promise.resolve(value)).resolves.toBe("ready"); }); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `type Handler = ((value: "ready") => void | (() => void)) | { (value: "ready"): void | object; brand: number }; interface NativeThen { then(handler: Handler): Promise<unknown>; } const Native: { resolve(v: "ready"): NativeThen } = Promise; test("union callable object arm", async () => { await Native.resolve("ready").then((value: "ready") => { expect(Promise.resolve(value)).resolves.toBe("ready"); }); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `type Handler = ((value: "ready") => void | (() => void)) | { (value: "ready"): void | object; name?: number }; interface NativeThen { then(handler: Handler): Promise<unknown>; } const Native: { resolve(v: "ready"): NativeThen } = Promise; test("union optional conflicting Function prop", async () => { await Native.resolve("ready").then((value: "ready") => { expect(Promise.resolve(value)).resolves.toBe("ready"); }); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `type Handler = ((value: "ready") => void | (() => void)) | ((value: string) => void | object); interface NativeThen { then(handler: Handler): Promise<void>; } const Native: { resolve(v: "ready"): NativeThen } = Promise; test("union callback parameter match", async () => { await Native.resolve("ready").then((value: string) => { expect(Promise.resolve(value)).resolves.toBe("ready"); }); });`,
				Output: []string{
					`type Handler = ((value: "ready") => void | (() => void)) | ((value: string) => void | object); interface NativeThen { then(handler: Handler): Promise<void>; } const Native: { resolve(v: "ready"): NativeThen } = Promise; test("union callback parameter match", async () => { await Native.resolve("ready").then(async (value: string) => { await expect(Promise.resolve(value)).resolves.toBe("ready"); }); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Overloaded calls: withhold `async` when an earlier overload with a
			// different return type would steal resolution (TS2322).
			{
				Code: `interface Ready { finally(cleanup: () => Promise<void>): Promise<string>; finally(cleanup: () => void | object): Promise<"ready">; } const Native: { resolve(v: "ready"): Ready } = Promise; test("overload steals narrower return", async () => { const state: "ready" = await Native.resolve("ready").finally(() => { expect(Promise.resolve(7)).resolves.toBe(7); }); expect(state).toBe("ready"); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `interface Ready { finally(cleanup: (...args: any[]) => Promise<void>): Promise<string>; finally(cleanup: () => void | object): Promise<"ready">; } const Native: { resolve(v: "ready"): Ready } = Promise; test("overload with rest param cb", async () => { const state: "ready" = await Native.resolve("ready").finally(() => { expect(Promise.resolve(7)).resolves.toBe(7); }); expect(state).toBe("ready"); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `interface Ready { then(handler: (value: string) => Promise<void>): Promise<string>; then(handler: (value: "ready") => void | object): Promise<"ready">; } const Native: { resolve(v: "ready"): Ready } = Promise; test("overload with unannotated callback param", async () => { const state: "ready" = await Native.resolve("ready").then((value) => { expect(Promise.resolve(value)).resolves.toBe("ready"); }); expect(state).toBe("ready"); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `interface Cleanup<Cb, R> { finally(cleanup: Cb): Promise<R>; } type Ready = Cleanup<() => Promise<void>, string> & Cleanup<() => void | object, "ready">; const Native: { resolve(v: "ready"): Ready } = Promise; test("intersection overload sharing declaration", async () => { const state: "ready" = await Native.resolve("ready").finally(() => { expect(Promise.resolve(7)).resolves.toBe(7); }); expect(state).toBe("ready"); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `interface Ready { then(onfulfilled: () => Promise<void>, onrejected: (err: string) => void): Promise<string>; then(onfulfilled: () => void | object, onrejected: (err: number) => void): Promise<"ready">; } const Native: { resolve(v: "ready"): Ready } = Promise; test("overload with sibling contextual callback", async () => { const state: "ready" = await Native.resolve("ready").then(() => { expect(Promise.resolve(7)).resolves.toBe(7); }, (err) => { void err; }); expect(state).toBe("ready"); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `interface Ready { then(onfulfilled: () => Promise<void>, onrejected: (err: string) => void): Promise<void>; then(onfulfilled: () => void | object, onrejected: (err: number) => void): Promise<void>; } const Native: { resolve(v: "ready"): Ready } = Promise; test("overload same return changes sibling param", async () => { await Native.resolve("ready").then(() => { expect(Promise.resolve(7)).resolves.toBe(7); }, (err) => { const n: number = err; void n; }); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `interface Ready { finally(cleanup: () => Promise<void>): Promise<"ready">; finally(cleanup: () => void | object): Promise<"ready">; } const Native: { resolve(v: "ready"): Ready } = Promise; test("overload with identical return", async () => { const state: "ready" = await Native.resolve("ready").finally(() => { expect(Promise.resolve(7)).resolves.toBe(7); }); expect(state).toBe("ready"); });`,
				Output: []string{
					`interface Ready { finally(cleanup: () => Promise<void>): Promise<"ready">; finally(cleanup: () => void | object): Promise<"ready">; } const Native: { resolve(v: "ready"): Ready } = Promise; test("overload with identical return", async () => { const state: "ready" = await Native.resolve("ready").finally(async () => { await expect(Promise.resolve(7)).resolves.toBe(7); }); expect(state).toBe("ready"); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Later overloads reordered ahead by specialized literal parameters (`fail: null`)
			// or winning the subtype pass via `any` sibling args must stay report-only (TS2322).
			{
				Code: `interface Task<T> extends PromiseLike<T> {} const read = (): PromiseLike<number> => Promise.resolve(7); interface Ready { then(cb: () => Task<number>, fail: ((err: unknown) => never) | null): Promise<number>; then(cb: () => Promise<number>, fail: null): Promise<number | string>; } const Native: { resolve(value: number): Ready } = Promise; test("reordered specialized overload", async () => { const n: number = await Native.resolve(7).then(() => { expect(Promise.resolve(7)).resolves.toBe(7); return read(); }, null); expect(n).toBe(7); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `interface Task<T> extends PromiseLike<T> {} const read = (): PromiseLike<number> => Promise.resolve(7); interface Ready { then(cb: () => Task<number>, fail: ((err: unknown) => never) | null): Promise<number>; then(cb: () => Promise<number>, fail: null): Promise<number | string>; } const Native: { resolve(value: number): Ready | undefined } = Promise; test("optional chain reordered specialized overload", async () => { const n: number | undefined = await Native.resolve(7)?.then(() => { expect(Promise.resolve(7)).resolves.toBe(7); return read(); }, null); expect(n).toBe(7); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `interface Task<T> extends PromiseLike<T> {} const read = (): PromiseLike<number> => Promise.resolve(7); declare const anyArg: any; interface Ready { then(cb: () => Task<number>, extra: string): Promise<number>; then(cb: () => Promise<number>, extra: any): Promise<number | string>; } const Native: { resolve(value: number): Ready } = Promise; test("later overload wins subtype pass via any sibling", async () => { const n: number = await Native.resolve(7).then(() => { expect(Promise.resolve(7)).resolves.toBe(7); return read(); }, anyArg); expect(n).toBe(7); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Later overload winning Pass 1 (`subtypeRelation`) without top-level `any`:
			// `requireOptionalProperties` on `TargetA` and nested `any` in `PromiseLike<any>`.
			{
				Code: `interface TargetA extends PromiseLike<number> { opt?: string } const read = (): PromiseLike<number> => Promise.resolve(7); interface Ready { finally(cb: () => TargetA): Promise<number>; finally(cb: () => Promise<number>): Promise<number | string>; } const Native: { resolve(n: number): Ready } = Promise; test("later overload wins subtype pass via optional prop", async () => { const n: number = await Native.resolve(7).finally(() => { expect(Promise.resolve(7)).resolves.toBe(7); return read(); }); expect(n).toBe(7); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `const read = (): PromiseLike<any> => Promise.resolve(7); interface Ready { then(cb: () => PromiseLike<number>): Promise<number>; then(cb: () => Promise<any>): Promise<number | string>; } const Native: { resolve(n: number): Ready } = Promise; test("later overload wins subtype pass via nested any", async () => { const n: number = await Native.resolve(7).then(() => { expect(Promise.resolve(7)).resolves.toBe(7); return read(); }); expect(n).toBe(7); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Generic overload cache soundness: Call 1 instantiating `T = number` (matching
			// an earlier overload's return type) must not poison Call 2 (`T = string`).
			{
				Code: `const readNum = (): PromiseLike<number> => Promise.resolve(7); const readStr = (): PromiseLike<string> => Promise.resolve("ok"); interface Ready { then(cb: () => Promise<unknown>): Promise<number>; then<T>(cb: () => PromiseLike<T>): Promise<T>; } const Native: { resolve(n: number): Ready } = Promise; test("call 1", async () => { const n: number = await Native.resolve(7).then(() => { expect(Promise.resolve(7)).resolves.toBe(7); return readNum(); }); expect(n).toBe(7); }); test("call 2", async () => { const s: string = await Native.resolve(7).then(() => { expect(Promise.resolve(7)).resolves.toBe(7); return readStr(); }); expect(s).toBe("ok"); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Generic call whose inferred type argument `R` would change from `void`
			// to `Promise<void>` (or collapse nested `Promise<Promise<T>>`) must stay
			// report-only (TS2322), while standard `R | PromiseLike<R>` still autofixes.
			{
				Code: `interface Ready { then(cb: () => Promise<void>, fail: (err: unknown) => never): Promise<void>; then<R>(cb: () => R, fail: null): Promise<R>; } const Native: { resolve(n: number): Ready } = Promise; test("generic overload changes inferred R", async () => { const work: Promise<void> = Native.resolve(7).then(() => { expect(Promise.resolve(7)).resolves.toBe(7); }, null); await work; });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `interface Ready { then<R>(cb: () => R, fail: null): Promise<R>; } const Native: { resolve(n: number): Ready } = Promise; test("single generic signature changes inferred R", async () => { const work: Promise<void> = Native.resolve(7).then(() => { expect(Promise.resolve(7)).resolves.toBe(7); }, null); await work; });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `declare const pp: Promise<Promise<number>>; interface Ready { then<R>(cb: () => R | PromiseLike<R>): Promise<R>; } const Native: { resolve(n: number): Ready } = Promise; test("nested promise collapses inferred R", async () => { const work: Promise<Promise<number>> = Native.resolve(7).then(() => { expect(Promise.resolve(7)).resolves.toBe(7); return pp; }); await work; });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `interface Ready { then(cb: () => Promise<void>, fail: (err: unknown) => never): Promise<void>; then<R>(cb: () => R | PromiseLike<R>, fail: null): Promise<R>; } const Native: { resolve(n: number): Ready } = Promise; test("generic PromiseLike-unwrapping overload autofixes", async () => { const work: Promise<void> = Native.resolve(7).then(() => { expect(Promise.resolve(7)).resolves.toBe(7); }, null); await work; });`,
				Output: []string{
					`interface Ready { then(cb: () => Promise<void>, fail: (err: unknown) => never): Promise<void>; then<R>(cb: () => R | PromiseLike<R>, fail: null): Promise<R>; } const Native: { resolve(n: number): Ready } = Promise; test("generic PromiseLike-unwrapping overload autofixes", async () => { const work: Promise<void> = Native.resolve(7).then(async () => { await expect(Promise.resolve(7)).resolves.toBe(7); }, null); await work; });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Type predicates, `this` parameters, and callback parameters also observe inferred `R`.
			{
				Code: `declare function test<R>(name: unknown, cb: () => R): name is R; declare const label: unknown; if (test(label, () => { expect(Promise.resolve(7)).resolves.toBe(7); })) { const x: void = label; void x; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `interface Ready { accept?: (v: void) => void; then<R>(this: { accept?: (v: NoInfer<R>) => void }, cb: () => R): void; } const Native: { resolve(n: number): Ready } = Promise; test("generic this parameter observes R", async () => { Native.resolve(7).then(() => { expect(Promise.resolve(7)).resolves.toBe(7); }); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `interface Ready { then<R>(cb: (v: number, extra?: NoInfer<R>) => R): void; } const Native: { resolve(n: number): Ready } = Promise; test("generic callback parameter observes R", async () => { Native.resolve(7).then((v: number, extra?: void) => { void v; void extra; expect(Promise.resolve(7)).resolves.toBe(7); }); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Explicit type arguments disable TypeScript inference completely (even when
			// trailing type parameters take defaults), so `.then<unknown>` still autofixes.
			{
				Code: `test("explicit type arg on Promise.then", async () => { await Promise.resolve(7).then<unknown>(() => { expect(Promise.resolve(7)).resolves.toBe(7); }); });`,
				Output: []string{
					`test("explicit type arg on Promise.then", async () => { await Promise.resolve(7).then<unknown>(async () => { await expect(Promise.resolve(7)).resolves.toBe(7); }); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `test("explicit union type arg on Promise.then", async () => { await Promise.resolve(7).then<void | number>(() => { expect(Promise.resolve(7)).resolves.toBe(7); }); });`,
				Output: []string{
					`test("explicit union type arg on Promise.then", async () => { await Promise.resolve(7).then<void | number>(async () => { await expect(Promise.resolve(7)).resolves.toBe(7); }); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Object payloads (`{ id: 7 }`), generic outer `Promise.all(items)` (`items: T[]`),
			// and unrelated generic titles (`test<T>(name: T, cb: () => void)`) do not
			// depend on the target signature's inferred callback return type and must autofix.
			{
				Code: `declare function later(id: number): Promise<number>; test("object payload in Promise.then", async () => { await Promise.resolve({ id: 7 }).then(row => { expect(later(row.id)).resolves.toBe(7); }); });`,
				Output: []string{
					`declare function later(id: number): Promise<number>; test("object payload in Promise.then", async () => { await Promise.resolve({ id: 7 }).then(async row => { await expect(later(row.id)).resolves.toBe(7); }); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `declare function later(n: number): Promise<number>; function checkAll<T>(items: T[]) { return Promise.all(items).then(rows => { expect(later(rows.length)).resolves.toBe(0); }); }`,
				Output: []string{
					`declare function later(n: number): Promise<number>; function checkAll<T>(items: T[]) { return Promise.all(items).then(async rows => { await expect(later(rows.length)).resolves.toBe(0); }); }`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `declare function test<T>(name: T, cb: () => void): void; test("generic title with void cb", () => { expect(Promise.resolve(7)).resolves.toBe(7); });`,
				Output: []string{
					`declare function test<T>(name: T, cb: () => void): void; test("generic title with void cb", async () => { await expect(Promise.resolve(7)).resolves.toBe(7); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Equivalent overloads must keep autofix for computed titles (`getTitle()`)
			// and buckets with more than 16 equivalent candidates.
			{
				Code: `declare function test(name: "works", cb: () => Promise<void>): void; declare function test(name: "works", cb: () => void): void; function getTitle(): "works" { return "works"; } test(getTitle(), () => { expect(Promise.resolve(7)).resolves.toBe(7); });`,
				Output: []string{
					`declare function test(name: "works", cb: () => Promise<void>): void; declare function test(name: "works", cb: () => void): void; function getTitle(): "works" { return "works"; } test(getTitle(), async () => { await expect(Promise.resolve(7)).resolves.toBe(7); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `declare function test(name: "other", cb: () => Promise<void>): string; ` +
					strings.Repeat(`declare function test(name: "works", cb: () => Promise<void>): void; `, 20) +
					`declare function test(name: "works", cb: () => void): void; test("works", () => { expect(Promise.resolve(7)).resolves.toBe(7); });`,
				Output: []string{
					`declare function test(name: "other", cb: () => Promise<void>): string; ` +
						strings.Repeat(`declare function test(name: "works", cb: () => Promise<void>): void; `, 20) +
						`declare function test(name: "works", cb: () => void): void; test("works", async () => { await expect(Promise.resolve(7)).resolves.toBe(7); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// A contextually-typed generic wrapper shares `Runner`'s type parameter `R`
			// pointer at the call site, so `R` can infer to `R` itself and must NOT
			// autofix when turning `cb` async would widen `R` to `Promise<unknown>`.
			{
				Code: `type Runner = <R extends PromiseLike<unknown>>(title: string, cb: () => R | Promise<unknown>, check?: (r: R) => void) => R; declare const test: Runner; const wrap: Runner = (title, cb, check) => { const value = cb(); const r = test(title, () => { expect(Promise.resolve(7)).resolves.toBe(7); return value; }); check?.(r); return r; };`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `type Runner = <R extends PromiseLike<unknown>>(title?: string, cb?: () => R | void) => R; declare const test: Runner; const wrap: Runner = () => { return test("works", () => { expect(Promise.resolve(7)).resolves.toBe(7); }); };`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Overloads that differ by type predicate (`asserts val is string`),
			// `this:` parameter type, callback parameter contextual type, or
			// callback awaited return contextual type are NOT equivalent and must
			// skip autofix.
			{
				Code: `declare function test(name: "works", cb: () => Promise<void>, val: unknown): void; declare function test(name: "works", cb: () => void, val: unknown): asserts val is string; function getTitle(): "works" { return "works"; } function run(v: unknown) { test(getTitle(), () => { expect(Promise.resolve(7)).resolves.toBe(7); }, v); return v.toUpperCase(); }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `declare function test(this: { a: number }, name: "works", cb: () => Promise<void>): void; declare function test(this: void, name: "works", cb: () => void): void; function getTitle(): "works" { return "works"; } test(getTitle(), () => { expect(Promise.resolve(7)).resolves.toBe(7); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `declare function test(name: "works", cb: (x: string) => Promise<void>): void; declare function test(name: "works", cb: (x: number) => void): void; function getTitle(): "works" { return "works"; } test(getTitle(), (x) => { const n: number = x; expect(Promise.resolve(n)).resolves.toBe(7); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `declare const cond: boolean; declare function test(name: "works", cb: () => Promise<((x: string) => void) | undefined>): void; declare function test(name: "works", cb: () => Promise<((x: number) => void) | undefined> | void): void; function getTitle(): "works" { return "works"; } test(getTitle(), () => { expect(Promise.resolve(7)).resolves.toBe(7); if (cond) { return Promise.resolve((x) => { const n: number = x; void n; }); } });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Phantom type arguments on generic interfaces/aliases are observable via
			// type argument inference (`Task<Tag>` -> `Promise<number>`, `Ticket<'sync'>`
			// vs `Ticket<'async'>`, `Box<'sync'>` vs `Box<'async'>`), so autofix must be skipped.
			{
				Code: `interface Task<Tag> extends PromiseLike<number> {} declare function read(): Task<"ready">; declare function test<T>(title: string, cb: () => Task<T>): T; const inferred = test("works", () => { expect(Promise.resolve(7)).resolves.toBe(7); return read(); }); const result: "ready" = inferred; void result;`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `interface Task<Tag> extends Promise<number> {} declare function read(): Task<"ready">; declare function test<T>(title: string, cb: () => Task<T>): T; const inferred = test("works", () => { expect(Promise.resolve(7)).resolves.toBe(7); return read(); }); const result: "ready" = inferred; void result;`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `interface Task<Tag> extends PromiseLike<number> {} declare function read(): Task<"ready">; interface TaggedThen { then<Tag>(onfulfilled: () => Task<Tag>, onrejected?: (reason: Tag) => void): Promise<void>; } const Native: { resolve(v: number): TaggedThen } = Promise as unknown as { resolve(v: number): TaggedThen }; test("typed then loses phantom tag", async () => { await Native.resolve(1).then(() => { expect(Promise.resolve(7)).resolves.toBe(7); return read(); }, (reason) => { void reason.length; }); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `interface Ticket<T> { id: number } declare function test(title: "works", cb: () => Promise<void>): Ticket<"async">; declare function test(title: "works", cb: () => void): Ticket<"sync">; declare function tagOf<T>(ticket: Ticket<T>): T; function getTitle(): "works" { return "works"; } const receipt = test(getTitle(), () => { expect(Promise.resolve(7)).resolves.toBe(7); }); const tag = tagOf(receipt); const expected: "sync" = tag; void expected;`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `type Box<T> = { id: number }; declare function test(title: "works", cb: () => Promise<void>): Box<"async">; declare function test(title: "works", cb: () => void): Box<"sync">; declare function tagOf<T>(box: Box<T>): T; function getTitle(): "works" { return "works"; } const receipt = test(getTitle(), () => { expect(Promise.resolve(7)).resolves.toBe(7); }); const tag = tagOf(receipt); const expected: "sync" = tag; void expected;`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Generic type alias wrapping PromiseLike/Promise (`type TaggedTask<V, Tag> = PromiseLike<V>`),
			// interface vs type-literal implicit index signature, accessor setter write types,
			// abstract/private constructors, and method vs function-property variance are all
			// observable in TypeScript and must skip autofix.
			{
				Code: `type TaggedTask<V, Tag> = PromiseLike<V>; declare function read(): TaggedTask<number, "ready">; declare function test<V, Tag>(title: string, cb: () => TaggedTask<V, Tag>): [V, Tag]; const inferred = test("works", () => { expect(Promise.resolve(7)).resolves.toBe(7); return read(); }); const result: [number, "ready"] = inferred; void result;`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `interface AsyncReceipt { id: number } type SyncReceipt = { id: number }; declare function test(title: "works", cb: () => Promise<void>): AsyncReceipt; declare function test(title: "works", cb: () => void): SyncReceipt; function getTitle(): "works" { return "works"; } const receipt = test(getTitle(), () => { expect(Promise.resolve(7)).resolves.toBe(7); }); const record: Record<string, number> = receipt; void record;`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `interface AsyncAcc { get value(): number; set value(v: number); } interface SyncAcc { get value(): number; set value(v: string | number); } declare function test(title: "works", cb: () => Promise<void>): AsyncAcc; declare function test(title: "works", cb: () => void): SyncAcc; function getTitle(): "works" { return "works"; } const acc = test(getTitle(), () => { expect(Promise.resolve(7)).resolves.toBe(7); }); acc.value = "hello";`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `declare function test(title: "works", cb: () => Promise<void>): abstract new () => { id: number }; declare function test(title: "works", cb: () => void): new () => { id: number }; function getTitle(): "works" { return "works"; } const Ctor = test(getTitle(), () => { expect(Promise.resolve(7)).resolves.toBe(7); }); const inst = new Ctor(); void inst;`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `declare class PrivateCtor { id: number; private constructor(); } declare class PublicCtor { id: number; constructor(); } declare function test(title: "works", cb: () => Promise<void>): typeof PrivateCtor; declare function test(title: "works", cb: () => void): typeof PublicCtor; function getTitle(): "works" { return "works"; } const Ctor = test(getTitle(), () => { expect(Promise.resolve(7)).resolves.toBe(7); }); const inst = new Ctor(); void inst;`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `interface AsyncObj { f: (x: string | number) => void } interface SyncObj { f(x: string | number): void } declare function test(title: "works", cb: () => Promise<void>): AsyncObj; declare function test(title: "works", cb: () => void): SyncObj; function getTitle(): "works" { return "works"; } let obj = test(getTitle(), () => { expect(Promise.resolve(7)).resolves.toBe(7); }); obj = { f: (x: number) => { void x; } }; void obj;`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Duplicate-arm union (`{ id: number } | { id: number }`) vs single type (`{ id: number }`)
			// is distinguishable via `Equal<X, Y>`, and distinct classes with `private constructor()`
			// are nominal to their declaring class (`TS2673`).
			{
				Code: `type Equal<X, Y> = (<T>() => T extends X ? 1 : 2) extends (<T>() => T extends Y ? 1 : 2) ? true : false; declare function test(title: "works", cb: () => Promise<void>): { id: number } | { id: number }; declare function test(title: "works", cb: () => void): { id: number }; function getTitle(): "works" { return "works"; } const res = test(getTitle(), () => { expect(Promise.resolve(7)).resolves.toBe(7); }); const ok: Equal<typeof res, { id: number }> = true; void ok;`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `class AsyncClass { id = 1; private constructor() {} static run(): void {} } class SyncClass { id = 1; private constructor() {} static run(): void { const Ctor = test(getTitle(), () => { expect(Promise.resolve(7)).resolves.toBe(7); }); const inst = new Ctor(); void inst; } } declare function test(title: "works", cb: () => Promise<void>): typeof AsyncClass; declare function test(title: "works", cb: () => void): typeof SyncClass; function getTitle(): "works" { return "works"; } void AsyncClass; void SyncClass;`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Callable intersection constituent order is observable (`ReadNumber & ReadString`
			// resolves `read("key")` to `number`, while `ReadString & ReadNumber` resolves to `string`),
			// including when wrapped inside a merged property of an object intersection.
			{
				Code: `type ReadNumber = (key: string) => number; type ReadString = (key: string) => string; declare function test(title: "works", cb?: (() => Promise<void>) | null): ReadNumber & ReadString; declare function test(title: "works", cb?: (() => void) | null): ReadString & ReadNumber; function getTitle(): "works" { return "works"; } const read = test(getTitle(), () => { expect(Promise.resolve(7)).resolves.toBe(7); }); const value: string = read("key"); void value;`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `type ReadNumber = (key: string) => number; type ReadString = (key: string) => string; declare function test(title: "works", cb?: (() => Promise<void>) | null): { read: ReadNumber } & { read: ReadString }; declare function test(title: "works", cb?: (() => void) | null): { read: ReadString } & { read: ReadNumber }; function getTitle(): "works" { return "works"; } const holder = test(getTitle(), () => { expect(Promise.resolve(7)).resolves.toBe(7); }); const value: string = holder.read("key"); void value;`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Setter-property merged intersection clears SymbolFlagsSetAccessor but keeps order-sensitive writeType.
			{
				Code: `type ReadNumber = (key: string) => number; type ReadString = (key: string) => string; interface A { set read(v: ReadNumber); } interface B { read: ReadString; } declare function captureWrite<T>(box: { set read(v: T) }): T; declare function test(title: "works", cb?: (() => Promise<void>) | null): A & B; declare function test(title: "works", cb?: (() => void) | null): B & A; function getTitle(): "works" { return "works"; } const holder = test(getTitle(), () => { expect(Promise.resolve(7)).resolves.toBe(7); }); const value: string = captureWrite(holder)("key"); void value;`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Overlapping template-literal index signatures intersect value types in declaration/constituent order.
			{
				Code: "type ReadNumber = (key: string) => number; type ReadString = (key: string) => string; interface A { [key: `app_${string}`]: ReadNumber; } interface B { [key: `${string}_api`]: ReadString; } declare function test(title: \"works\", cb?: (() => Promise<void>) | null): A & B; declare function test(title: \"works\", cb?: (() => void) | null): B & A; function getTitle(): \"works\" { return \"works\"; } const holder = test(getTitle(), () => { expect(Promise.resolve(7)).resolves.toBe(7); }); const value: string = holder.app_foo_api(\"key\"); void value;",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Overlapping template-literal index signatures on plain object types are also order-sensitive when values do not commute.
			{
				Code: "type ReadNumber = (key: string) => number; type ReadString = (key: string) => string; interface A { [key: `app_${string}`]: ReadNumber; [key: `${string}_api`]: ReadString; } interface B { [key: `${string}_api`]: ReadString; [key: `app_${string}`]: ReadNumber; } declare function test(title: \"works\", cb?: (() => Promise<void>) | null): A; declare function test(title: \"works\", cb?: (() => void) | null): B; function getTitle(): \"works\" { return \"works\"; } const holder = test(getTitle(), () => { expect(Promise.resolve(7)).resolves.toBe(7); }); const value: string = holder.app_foo_api(\"key\"); void value;",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Non-string index signatures with identical/primitive value types (e.g.
			// `http:${string}: number` and `db:${string}: number`) remain observably
			// identical regardless of declaration order.
			{
				Code: "interface A { [key: `http:${string}`]: number; [key: `db:${string}`]: number; } interface B { [key: `db:${string}`]: number; [key: `http:${string}`]: number; } declare function test(title: string, cb: () => Promise<void>): A; declare function test(title: string, cb: () => void): B; test(\"commutative template index signatures\", () => { expect(Promise.resolve(7)).resolves.toBe(7); });",
				Output: []string{
					"interface A { [key: `http:${string}`]: number; [key: `db:${string}`]: number; } interface B { [key: `db:${string}`]: number; [key: `http:${string}`]: number; } declare function test(title: string, cb: () => Promise<void>): A; declare function test(title: string, cb: () => void): B; test(\"commutative template index signatures\", async () => { await expect(Promise.resolve(7)).resolves.toBe(7); });",
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Any pair of non-string index signatures with non-commutative callable value types
			// is observable under `never`/`any` indexing (even with disjoint prefixes or symbol/number keys).
			{
				Code: "type ReadNumber = (key: string) => number; type ReadString = (key: string) => string; interface A { [key: `http:${string}`]: ReadNumber; [key: `db:${string}`]: ReadString; } interface B { [key: `db:${string}`]: ReadString; [key: `http:${string}`]: ReadNumber; } declare function test(title: \"works\", cb: () => Promise<void>): A; declare function test(title: \"works\", cb: () => void): B; const holder = test(\"works\", () => { expect(Promise.resolve(7)).resolves.toBe(7); }); const r: ReturnType<(typeof holder)[never]> = 1; void r;",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: "type ReadNumber = (key: string) => number; type ReadString = (key: string) => string; interface A { [key: symbol]: ReadNumber; [key: number]: ReadString; } interface B { [key: number]: ReadString; [key: symbol]: ReadNumber; } declare function test(title: \"works\", cb: () => Promise<void>): A; declare function test(title: \"works\", cb: () => void): B; const holder = test(\"works\", () => { expect(Promise.resolve(7)).resolves.toBe(7); }); const r: ReturnType<(typeof holder)[never]> = 1; void r;",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Reversed `number` and `symbol` index signatures with plain record values autofix
			// when the registration call discards its return value, but remain report-only when
			// captured (because intersecting `typeof holder & C` exposes non-string index order).
			{
				Code: `interface A { [key: number]: { amount: number }; [key: symbol]: { unit: string }; } interface B { [key: symbol]: { unit: string }; [key: number]: { amount: number }; } declare function test(title: string, cb: () => Promise<void>): A; declare function test(title: string, cb: () => void): B; test("commutative plain-record index signatures", () => { expect(Promise.resolve(7)).resolves.toBe(7); });`,
				Output: []string{
					`interface A { [key: number]: { amount: number }; [key: symbol]: { unit: string }; } interface B { [key: symbol]: { unit: string }; [key: number]: { amount: number }; } declare function test(title: string, cb: () => Promise<void>): A; declare function test(title: string, cb: () => void): B; test("commutative plain-record index signatures", async () => { await expect(Promise.resolve(7)).resolves.toBe(7); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Guarded/branched discarded registrations (`&&`, `?:`, comma statement) still propagate
			// discarded-result equivalence for reversed index-signature maps.
			{
				Code: "interface A { [key: `http:${string}`]: number; [key: `db:${string}`]: number; } interface B { [key: `db:${string}`]: number; [key: `http:${string}`]: number; } declare function test(title: string, cb: () => Promise<void>): A; declare function test(title: string, cb: () => void): B; declare const enabled: boolean; enabled && test(\"guarded logical registration\", () => { expect(Promise.resolve(7)).resolves.toBe(7); });",
				Output: []string{
					"interface A { [key: `http:${string}`]: number; [key: `db:${string}`]: number; } interface B { [key: `db:${string}`]: number; [key: `http:${string}`]: number; } declare function test(title: string, cb: () => Promise<void>): A; declare function test(title: string, cb: () => void): B; declare const enabled: boolean; enabled && test(\"guarded logical registration\", async () => { await expect(Promise.resolve(7)).resolves.toBe(7); });",
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: "interface A { [key: `http:${string}`]: number; [key: `db:${string}`]: number; } interface B { [key: `db:${string}`]: number; [key: `http:${string}`]: number; } declare function test(title: string, cb: () => Promise<void>): A; declare function test(title: string, cb: () => void): B; declare const enabled: boolean; enabled ? test(\"guarded conditional registration\", () => { expect(Promise.resolve(7)).resolves.toBe(7); }) : undefined;",
				Output: []string{
					"interface A { [key: `http:${string}`]: number; [key: `db:${string}`]: number; } interface B { [key: `db:${string}`]: number; [key: `http:${string}`]: number; } declare function test(title: string, cb: () => Promise<void>): A; declare function test(title: string, cb: () => void): B; declare const enabled: boolean; enabled ? test(\"guarded conditional registration\", async () => { await expect(Promise.resolve(7)).resolves.toBe(7); }) : undefined;",
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: "interface A { [key: `http:${string}`]: number; [key: `db:${string}`]: number; } interface B { [key: `db:${string}`]: number; [key: `http:${string}`]: number; } declare function test(title: string, cb: () => Promise<void>): A; declare function test(title: string, cb: () => void): B; declare function setup(): void; (setup(), test(\"comma statement registration\", () => { expect(Promise.resolve(7)).resolves.toBe(7); }));",
				Output: []string{
					"interface A { [key: `http:${string}`]: number; [key: `db:${string}`]: number; } interface B { [key: `db:${string}`]: number; [key: `http:${string}`]: number; } declare function test(title: string, cb: () => Promise<void>): A; declare function test(title: string, cb: () => void): B; declare function setup(): void; (setup(), test(\"comma statement registration\", async () => { await expect(Promise.resolve(7)).resolves.toBe(7); }));",
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Switching onto a `@deprecated` overload must be rejected even when the call discards its return value,
			// while moving OFF a `@deprecated` sync overload onto a supported async overload must keep autofixing.
			{
				Code: "interface Ticket<Mode> { id: number }\n/** @deprecated Use testAsync for asynchronous callbacks. */\ndeclare function test(title: string, cb: () => Promise<void>): Ticket<'legacy'>;\ndeclare function test(title: string, cb: () => void): Ticket<'current'>;\ntest('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: "declare function test(title: string, cb: () => Promise<void>): void;\n/** @deprecated Use async callbacks. */\ndeclare function test(title: string, cb: () => void): void;\ntest('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });",
				Output: []string{
					"declare function test(title: string, cb: () => Promise<void>): void;\n/** @deprecated Use async callbacks. */\ndeclare function test(title: string, cb: () => void): void;\ntest('works', async () => { await expect(Promise.resolve(7)).resolves.toBe(7); });",
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// 17+ mixed deprecated/supported overloads: moving off a `@deprecated`
			// sync fallback onto a supported async overload must keep autofixing even
			// past the 16-candidate per-call probe limit, while moving off a supported
			// sync overload onto a `@deprecated` async group must remain blocked.
			{
				Code: func() string {
					var b strings.Builder
					b.WriteString("declare function test(title: string, cb: () => Promise<void>): void;\n")
					for i := 1; i < 16; i++ {
						fmt.Fprintf(&b, "/** @deprecated Legacy option %d. */\ndeclare function test(title: string, cb: () => Promise<void>, extra?: 'opt%d'): void;\n", i, i)
					}
					b.WriteString("/** @deprecated Use async callbacks. */\ndeclare function test(title: string, cb: () => void): void;\n")
					b.WriteString("test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });")
					return b.String()
				}(),
				Output: []string{
					func() string {
						var b strings.Builder
						b.WriteString("declare function test(title: string, cb: () => Promise<void>): void;\n")
						for i := 1; i < 16; i++ {
							fmt.Fprintf(&b, "/** @deprecated Legacy option %d. */\ndeclare function test(title: string, cb: () => Promise<void>, extra?: 'opt%d'): void;\n", i, i)
						}
						b.WriteString("/** @deprecated Use async callbacks. */\ndeclare function test(title: string, cb: () => void): void;\n")
						b.WriteString("test('works', async () => { await expect(Promise.resolve(7)).resolves.toBe(7); });")
						return b.String()
					}(),
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: func() string {
					var b strings.Builder
					for i := range 16 {
						fmt.Fprintf(&b, "/** @deprecated Legacy async %d. */\ndeclare function test(title: string, cb: () => Promise<void>, extra?: 'opt%d'): void;\n", i, i)
					}
					b.WriteString("declare function test(title: string, cb: () => void): void;\n")
					b.WriteString("test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });")
					return b.String()
				}(),
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Captured/exported return types must preserve nominal interface identity
			// and property metadata (`@internal`, `@deprecated`, `readonly`) across
			// overloads so `.d.ts` emit (`stripInternal`) and `@typescript-eslint/no-deprecated`
			// surfaces cannot regress, while identical shared return types still autofix.
			{
				Code: func() string {
					var b strings.Builder
					b.WriteString("export interface AsyncReceipt {\n  /** @internal */\n  status: string;\n}\n")
					b.WriteString("export interface SyncReceipt {\n  status: string;\n}\n")
					b.WriteString("declare function test(title: string, cb: () => Promise<void>): AsyncReceipt;\n")
					for i := 1; i < 16; i++ {
						fmt.Fprintf(&b, "/** @deprecated Legacy mode %d. */\ndeclare function test(title: string, cb: () => Promise<void>, opts?: { mode: 'm%d' }): AsyncReceipt;\n", i, i)
					}
					b.WriteString("/** @deprecated Use async callbacks. */\ndeclare function test(title: string, cb: () => void): SyncReceipt;\n")
					b.WriteString("export const receipt = test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });")
					return b.String()
				}(),
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: func() string {
					var b strings.Builder
					b.WriteString("export interface AsyncReceipt {\n  /** @deprecated Use code instead. */\n  status: string;\n}\n")
					b.WriteString("export interface SyncReceipt {\n  status: string;\n}\n")
					b.WriteString("declare function test(title: string, cb: () => Promise<void>): AsyncReceipt;\n")
					for i := 1; i < 16; i++ {
						fmt.Fprintf(&b, "/** @deprecated Legacy mode %d. */\ndeclare function test(title: string, cb: () => Promise<void>, opts?: { mode: 'm%d' }): AsyncReceipt;\n", i, i)
					}
					b.WriteString("/** @deprecated Use async callbacks. */\ndeclare function test(title: string, cb: () => void): SyncReceipt;\n")
					b.WriteString("const receipt = test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });\nvoid receipt.status;")
					return b.String()
				}(),
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: "declare function test(title: string, cb: () => Promise<void>): {\n  /** @internal */\n  status: string;\n};\n/** @deprecated Use async callbacks. */\ndeclare function test(title: string, cb: () => void): {\n  status: string;\n};\nexport const receipt = test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: "declare function test(title: string, cb: () => Promise<void>): {\n  /** @deprecated */\n  status: string;\n};\n/** @deprecated Use async callbacks. */\ndeclare function test(title: string, cb: () => void): {\n  status: string;\n};\nconst receipt = test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });\nvoid receipt.status;",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: "declare function test(title: string, cb: () => Promise<void>): { readonly status: string };\n/** @deprecated Use async callbacks. */\ndeclare function test(title: string, cb: () => void): { status: string };\nconst receipt = test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });\nreceipt.status = 'ok';",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Distinct namespace objects (`typeof AsyncAPI` vs `typeof SyncAPI`) and
			// distinct non-generic return aliases (`/** @internal */ type AsyncReceipt`)
			// must stay blocked when the result is captured/exported, whereas
			// equivalent non-generic parameter aliases (`AsyncTitle` vs `SyncTitle`)
			// and shared namespace objects keep autofixing.
			{
				Code: "/** @internal */\nexport namespace AsyncAPI { export const status: string = 'ok'; export const code = 1; }\nexport namespace SyncAPI { export const status: string = 'ok'; export const code = 1; }\ndeclare function test(name: string, cb: () => Promise<void>): typeof AsyncAPI;\ndeclare function test(name: string, cb: () => void): typeof SyncAPI;\nexport const receipt = test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: "export namespace SharedAPI { export const status: string = 'ok'; export const code = 1; }\ndeclare function test(name: string, cb: () => Promise<void>): typeof SharedAPI;\ndeclare function test(name: string, cb: () => void): typeof SharedAPI;\nexport const receipt = test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });",
				Output: []string{
					"export namespace SharedAPI { export const status: string = 'ok'; export const code = 1; }\ndeclare function test(name: string, cb: () => Promise<void>): typeof SharedAPI;\ndeclare function test(name: string, cb: () => void): typeof SharedAPI;\nexport const receipt = test('works', async () => { await expect(Promise.resolve(7)).resolves.toBe(7); });",
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: "/** @internal */\nexport type AsyncReceipt = { status: string };\nexport type SyncReceipt = { status: string };\ndeclare function test(name: string, cb: () => Promise<void>): AsyncReceipt;\ndeclare function test(name: string, cb: () => void): SyncReceipt;\nexport const receipt = test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: "type AsyncTitle = 'works' | 'slow';\ntype SyncTitle = 'works' | 'slow';\ndeclare function test(name: AsyncTitle, cb: () => Promise<void>): void;\ndeclare function test(name: SyncTitle, cb: () => void): void;\ntest('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });",
				Output: []string{
					"type AsyncTitle = 'works' | 'slow';\ntype SyncTitle = 'works' | 'slow';\ndeclare function test(name: AsyncTitle, cb: () => Promise<void>): void;\ndeclare function test(name: SyncTitle, cb: () => void): void;\ntest('works', async () => { await expect(Promise.resolve(7)).resolves.toBe(7); });",
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Distinct named function declarations with identical non-deprecated,
			// non-internal signatures (`typeof onAsync` vs `typeof onSync`) remain
			// structurally equivalent in callback parameter positions, while a
			// `@deprecated` listener still blocks the edit.
			{
				Code: "declare function onAsync(s: string): void;\ndeclare function onSync(s: string): void;\ndeclare function test(n: string, cb: (notify: typeof onAsync) => Promise<void>): void;\ndeclare function test(n: string, cb: (notify: typeof onSync) => void): void;\ntest('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });",
				Output: []string{
					"declare function onAsync(s: string): void;\ndeclare function onSync(s: string): void;\ndeclare function test(n: string, cb: (notify: typeof onAsync) => Promise<void>): void;\ndeclare function test(n: string, cb: (notify: typeof onSync) => void): void;\ntest('works', async () => { await expect(Promise.resolve(7)).resolves.toBe(7); });",
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: "/** @deprecated */\ndeclare function onAsync(s: string): void;\ndeclare function onSync(s: string): void;\ndeclare function test(n: string, cb: (notify: typeof onAsync) => Promise<void>): void;\ndeclare function test(n: string, cb: (notify: typeof onSync) => void): void;\ntest('works', notify => { notify('hi'); expect(Promise.resolve(7)).resolves.toBe(7); });",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Distinct named functions returned by overloads still autofix when the
			// caller supplies an explicit type annotation or immediately invokes the
			// returned function (consuming the outer callable symbol).
			{
				Code: "declare function onAsync(s: string): void;\ndeclare function onSync(s: string): void;\ndeclare function test(n: string, cb: () => Promise<void>): typeof onAsync;\ndeclare function test(n: string, cb: () => void): typeof onSync;\nexport const cleanup: (s: string) => void = test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });",
				Output: []string{
					"declare function onAsync(s: string): void;\ndeclare function onSync(s: string): void;\ndeclare function test(n: string, cb: () => Promise<void>): typeof onAsync;\ndeclare function test(n: string, cb: () => void): typeof onSync;\nexport const cleanup: (s: string) => void = test('works', async () => { await expect(Promise.resolve(7)).resolves.toBe(7); });",
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: "declare function onAsync(s: string): void;\ndeclare function onSync(s: string): void;\ndeclare function test(n: string, cb: () => Promise<void>): typeof onAsync;\ndeclare function test(n: string, cb: () => void): typeof onSync;\nexport const result = test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); })('hello');",
				Output: []string{
					"declare function onAsync(s: string): void;\ndeclare function onSync(s: string): void;\ndeclare function test(n: string, cb: () => Promise<void>): typeof onAsync;\ndeclare function test(n: string, cb: () => void): typeof onSync;\nexport const result = test('works', async () => { await expect(Promise.resolve(7)).resolves.toBe(7); })('hello');",
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: func() string {
					var b strings.Builder
					b.WriteString("export interface Receipt { status: string }\n")
					b.WriteString("declare function test(title: string, cb: () => Promise<void>): Receipt;\n")
					for i := 1; i < 16; i++ {
						fmt.Fprintf(&b, "/** @deprecated Legacy mode %d. */\ndeclare function test(title: string, cb: () => Promise<void>, opts?: { mode: 'm%d' }): Receipt;\n", i, i)
					}
					b.WriteString("/** @deprecated Use async callbacks. */\ndeclare function test(title: string, cb: () => void): Receipt;\n")
					b.WriteString("export const receipt = test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });")
					return b.String()
				}(),
				Output: []string{
					func() string {
						var b strings.Builder
						b.WriteString("export interface Receipt { status: string }\n")
						b.WriteString("declare function test(title: string, cb: () => Promise<void>): Receipt;\n")
						for i := 1; i < 16; i++ {
							fmt.Fprintf(&b, "/** @deprecated Legacy mode %d. */\ndeclare function test(title: string, cb: () => Promise<void>, opts?: { mode: 'm%d' }): Receipt;\n", i, i)
						}
						b.WriteString("/** @deprecated Use async callbacks. */\ndeclare function test(title: string, cb: () => void): Receipt;\n")
						b.WriteString("export const receipt = test('works', async () => { await expect(Promise.resolve(7)).resolves.toBe(7); });")
						return b.String()
					}(),
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `interface A { [key: number]: { amount: number }; [key: symbol]: { unit: string }; } interface B { [key: symbol]: { unit: string }; [key: number]: { amount: number }; } interface C { [key: number]: () => number; [key: symbol]: () => string; } declare function test(title: string, cb: () => Promise<void>): A; declare function test(title: string, cb: () => void): B; const holder = test("captured index-signature order", () => { expect(Promise.resolve(7)).resolves.toBe(7); }); const r: ReturnType<(typeof holder & C)[never]> = 1; void r;`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Reversed `number` and `symbol` index signatures whose value types carry colliding
			// callable properties or string index signatures do NOT commute under `never`/`any` indexing.
			{
				Code: `type ReadNumber = (key: string) => number; type ReadString = (key: string) => string; interface A { [key: number]: { read: ReadNumber }; [key: symbol]: { read: ReadString }; } interface B { [key: symbol]: { read: ReadString }; [key: number]: { read: ReadNumber }; } declare function test(title: "works", cb: () => Promise<void>): A; declare function test(title: "works", cb: () => void): B; const holder = test("works", () => { expect(Promise.resolve(7)).resolves.toBe(7); }); const r: ReturnType<(typeof holder)[never]["read"]> = 1; void r;`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `type ReadNumber = (key: string) => number; type ReadString = (key: string) => string; interface A { [key: number]: { [k: string]: ReadNumber }; [key: symbol]: { [k: string]: ReadString }; } interface B { [key: symbol]: { [k: string]: ReadString }; [key: number]: { [k: string]: ReadNumber }; } declare function test(title: "works", cb: () => Promise<void>): A; declare function test(title: "works", cb: () => void): B; const holder = test("works", () => { expect(Promise.resolve(7)).resolves.toBe(7); }); const r: ReturnType<(typeof holder)[never]["k"]> = 1; void r;`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Pure data intersections with no call/construct signatures are commutative
			// (`Data & Info` and `Info & Data` are observably identical).
			{
				Code: `interface Data { id: number } interface Info { name: string } declare function test(title: string, cb: () => Promise<void>): Data & Info; declare function test(title: string, cb: () => void): Info & Data; test("commutative data intersection", () => { expect(Promise.resolve(7)).resolves.toBe(7); });`,
				Output: []string{
					`interface Data { id: number } interface Info { name: string } declare function test(title: string, cb: () => Promise<void>): Data & Info; declare function test(title: string, cb: () => void): Info & Data; test("commutative data intersection", async () => { await expect(Promise.resolve(7)).resolves.toBe(7); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Transparent one-parameter `PromiseLike<T>` / `Promise<T>` aliases must keep
			// working autofixes, while phantom/non-transparent aliases must stay report-only.
			{
				Code: `type Future<T> = PromiseLike<T>; declare function test<T>(title: string, cb: () => T | Future<T>): void; test("transparent Future alias", () => { expect(Promise.resolve(7)).resolves.toBe(7); });`,
				Output: []string{
					`type Future<T> = PromiseLike<T>; declare function test<T>(title: string, cb: () => T | Future<T>): void; test("transparent Future alias", async () => { await expect(Promise.resolve(7)).resolves.toBe(7); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `type AsyncFuture<T> = Promise<T>; declare function test<T>(title: string, cb: () => T | AsyncFuture<T>): void; test("transparent Promise alias", () => { expect(Promise.resolve(7)).resolves.toBe(7); });`,
				Output: []string{
					`type AsyncFuture<T> = Promise<T>; declare function test<T>(title: string, cb: () => T | AsyncFuture<T>): void; test("transparent Promise alias", async () => { await expect(Promise.resolve(7)).resolves.toBe(7); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `type TaggedNum<Tag> = PromiseLike<number>; declare function read(): TaggedNum<"ready">; declare function test<Tag>(title: string, cb: () => TaggedNum<Tag>): Tag; const tag: "ready" = test("phantom 1-param alias", () => { expect(Promise.resolve(7)).resolves.toBe(7); return read(); }); void tag;`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `type NoInferFuture<T> = PromiseLike<NoInfer<T>>; declare function test<T>(title: string, cb: () => T | NoInferFuture<T>): T; const res: void = test("NoInfer wrapped alias", () => { expect(Promise.resolve(7)).resolves.toBe(7); }); void res;`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Equivalent overloads with nullable handlers (`(() => ...) | null`),
			// union results (`boolean | PromiseLike<boolean>`, `("a" | "b") | PromiseLike<"a" | "b">`),
			// labeled tuples, and repeated `Partial<{ ... }>` mapped types must preserve autofix.
			{
				Code: `declare function check(): PromiseLike<[x: number]>; interface Ready { then(cb: () => Promise<[x: number]>): Promise<[x: number]>; then(cb: () => [x: number] | PromiseLike<[x: number]>): Promise<[x: number]>; } const Native: { resolve(v: number): Ready } = Promise; test("labeled tuple result overload", async () => { await Native.resolve(1).then(() => { expect(Promise.resolve(7)).resolves.toBe(7); return check(); }); });`,
				Output: []string{
					`declare function check(): PromiseLike<[x: number]>; interface Ready { then(cb: () => Promise<[x: number]>): Promise<[x: number]>; then(cb: () => [x: number] | PromiseLike<[x: number]>): Promise<[x: number]>; } const Native: { resolve(v: number): Ready } = Promise; test("labeled tuple result overload", async () => { await Native.resolve(1).then(async () => { await expect(Promise.resolve(7)).resolves.toBe(7); return check(); }); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `declare function test(title: "works", cb: () => Promise<void>): Partial<{ id: number }>; declare function test(title: "works", cb: () => void): Partial<{ id: number }>; function getTitle(): "works" { return "works"; } test(getTitle(), () => { expect(Promise.resolve(7)).resolves.toBe(7); });`,
				Output: []string{
					`declare function test(title: "works", cb: () => Promise<void>): Partial<{ id: number }>; declare function test(title: "works", cb: () => void): Partial<{ id: number }>; function getTitle(): "works" { return "works"; } test(getTitle(), async () => { await expect(Promise.resolve(7)).resolves.toBe(7); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `interface Ready { then(cb?: (() => Promise<void>) | null): Promise<void>; then(cb?: (() => void) | null): Promise<void>; } const Native: { resolve(v: number): Ready } = Promise; test("nullable handler overload", async () => { await Native.resolve(1).then(() => { expect(Promise.resolve(7)).resolves.toBe(7); }); });`,
				Output: []string{
					`interface Ready { then(cb?: (() => Promise<void>) | null): Promise<void>; then(cb?: (() => void) | null): Promise<void>; } const Native: { resolve(v: number): Ready } = Promise; test("nullable handler overload", async () => { await Native.resolve(1).then(async () => { await expect(Promise.resolve(7)).resolves.toBe(7); }); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `declare function check(): PromiseLike<boolean>; interface Ready { then(cb: () => Promise<boolean>): Promise<boolean>; then(cb: () => boolean | PromiseLike<boolean>): Promise<boolean>; } const Native: { resolve(v: number): Ready } = Promise; test("boolean union result overload", async () => { await Native.resolve(1).then(() => { expect(Promise.resolve(7)).resolves.toBe(7); return check(); }); });`,
				Output: []string{
					`declare function check(): PromiseLike<boolean>; interface Ready { then(cb: () => Promise<boolean>): Promise<boolean>; then(cb: () => boolean | PromiseLike<boolean>): Promise<boolean>; } const Native: { resolve(v: number): Ready } = Promise; test("boolean union result overload", async () => { await Native.resolve(1).then(async () => { await expect(Promise.resolve(7)).resolves.toBe(7); return check(); }); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `declare function check(): PromiseLike<"a" | "b">; interface Ready { then(cb: () => Promise<"a" | "b">): Promise<"a" | "b">; then(cb: () => ("a" | "b") | PromiseLike<"a" | "b">): Promise<"a" | "b">; } const Native: { resolve(v: number): Ready } = Promise; test("literal union result overload", async () => { await Native.resolve(1).then(() => { expect(Promise.resolve(7)).resolves.toBe(7); return check(); }); });`,
				Output: []string{
					`declare function check(): PromiseLike<"a" | "b">; interface Ready { then(cb: () => Promise<"a" | "b">): Promise<"a" | "b">; then(cb: () => ("a" | "b") | PromiseLike<"a" | "b">): Promise<"a" | "b">; } const Native: { resolve(v: number): Ready } = Promise; test("literal union result overload", async () => { await Native.resolve(1).then(async () => { await expect(Promise.resolve(7)).resolves.toBe(7); return check(); }); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Non-weak intersections (`object & { foo?: number }`) accept inline functions
			// and must not be filtered out as non-callable overloads.
			{
				Code: `type Weakish = object & { foo?: number }; interface Task<T> extends PromiseLike<T> { opt?: string } const read = (): Task<number> => Promise.resolve(7); interface Ready { finally(cb: Weakish): Promise<string>; finally(cb: () => Task<number>): Promise<number>; } const Native: { resolve(n: number): Ready } = Promise; test("non-weak intersection overload", async () => { const n: number = await Native.resolve(7).finally(() => { expect(Promise.resolve(7)).resolves.toBe(7); return read(); }); expect(n).toBe(7); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Incompatible overloads (explicit type arguments against non-generic overload,
			// or literal sibling mismatch) must not suppress autofix.
			{
				Code: `interface Ready { finally(cleanup: () => Promise<void>): Promise<string>; finally<T>(cleanup: () => void | object): Promise<"ready">; } const Native: { resolve(v: "ready"): Ready } = Promise; test("explicit type argument skips non-generic overload", async () => { const state: "ready" = await Native.resolve("ready").finally<void>(() => { expect(Promise.resolve(7)).resolves.toBe(7); }); expect(state).toBe("ready"); });`,
				Output: []string{
					`interface Ready { finally(cleanup: () => Promise<void>): Promise<string>; finally<T>(cleanup: () => void | object): Promise<"ready">; } const Native: { resolve(v: "ready"): Ready } = Promise; test("explicit type argument skips non-generic overload", async () => { const state: "ready" = await Native.resolve("ready").finally<void>(async () => { await expect(Promise.resolve(7)).resolves.toBe(7); }); expect(state).toBe("ready"); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `interface Ready { then(tag: "other", cb: () => Promise<void>): Promise<string>; then(tag: string, cb: () => void | object): Promise<"ready">; } const Native: { resolve(v: "ready"): Ready } = Promise; test("literal sibling mismatch skips other overload", async () => { const state: "ready" = await Native.resolve("ready").then("audit", () => { expect(Promise.resolve(7)).resolves.toBe(7); }); expect(state).toBe("ready"); });`,
				Output: []string{
					`interface Ready { then(tag: "other", cb: () => Promise<void>): Promise<string>; then(tag: string, cb: () => void | object): Promise<"ready">; } const Native: { resolve(v: "ready"): Ready } = Promise; test("literal sibling mismatch skips other overload", async () => { const state: "ready" = await Native.resolve("ready").then("audit", async () => { await expect(Promise.resolve(7)).resolves.toBe(7); }); expect(state).toBe("ready"); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// A context-sensitive generic sibling (`id("other")`) widens to `string`
			// under the sync overload but narrows to `"other"` if `async` activates the earlier overload.
			{
				Code: `declare function id<T>(x: T): T; interface Ready { then(tag: "other", cb: () => Promise<void>): Promise<string>; then(tag: string, cb: () => void | object): Promise<"ready">; } const Native: { resolve(v: "ready"): Ready } = Promise; test("context-sensitive generic sibling matches earlier literal overload", async () => { const state: "ready" = await Native.resolve("ready").then(id("other"), () => { expect(Promise.resolve(7)).resolves.toBe(7); }); expect(state).toBe("ready"); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Inherited global Promise member variance under strictFunctionTypes (TS2345)
			// must reject autofix, while mapped `Pick<PromiseLike<number>, 'then'>` still fixes.
			{
				Code: `export {}; declare global { interface Promise<T> { onValue: (v: T) => void } } interface Target extends Promise<number | string> {} interface Source extends Target { then: Promise<number>["then"] } declare const read: () => Source; interface Ready { finally(cleanup: () => Target): Promise<number>; } const Native: { resolve(n: number): Ready } = Promise; test("inherited Promise member rejects narrower Promise", async () => { await Native.resolve(7).finally(() => { expect(Promise.resolve(7)).resolves.toBe(7); return read(); }); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `declare function read(): PromiseLike<number>; interface Ready { finally(cleanup: () => Pick<PromiseLike<number>, "then">): Promise<number>; } const Native: { resolve(n: number): Ready } = Promise; test("mapped Pick of PromiseLike then autofixes", async () => { await Native.resolve(7).finally(() => { expect(Promise.resolve(7)).resolves.toBe(7); return read(); }); });`,
				Output: []string{
					`declare function read(): PromiseLike<number>; interface Ready { finally(cleanup: () => Pick<PromiseLike<number>, "then">): Promise<number>; } const Native: { resolve(n: number): Ready } = Promise; test("mapped Pick of PromiseLike then autofixes", async () => { await Native.resolve(7).finally(async () => { await expect(Promise.resolve(7)).resolves.toBe(7); return read(); }); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Structurally compatible `PromiseLike<T>` sub-interfaces still autofix,
			// while custom `then`/`catch` overrides stay blocked.
			{
				Code: `interface Task<T> extends PromiseLike<T> {} declare function read(): PromiseLike<number>; interface CleanupResult { finally(cleanup: () => void | Task<number>): Promise<number>; } const Native: { resolve(n: number): CleanupResult } = Promise; test("structurally compatible PromiseLike", async () => { await Native.resolve(7).finally(() => { expect(Promise.resolve(7)).resolves.toBe(7); return read(); }); });`,
				Output: []string{
					`interface Task<T> extends PromiseLike<T> {} declare function read(): PromiseLike<number>; interface CleanupResult { finally(cleanup: () => void | Task<number>): Promise<number>; } const Native: { resolve(n: number): CleanupResult } = Promise; test("structurally compatible PromiseLike", async () => { await Native.resolve(7).finally(async () => { await expect(Promise.resolve(7)).resolves.toBe(7); return read(); }); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `interface Target { then(onfulfilled: ((v: number) => void) & ((v: string) => void)): void; } declare function read(): Target; interface CleanupResult { finally(cleanup: () => void | Target): Promise<number>; } const Native: { resolve(n: number): CleanupResult } = Promise; test("custom then with intersection onfulfilled", async () => { await Native.resolve(7).finally(() => { expect(Promise.resolve(7)).resolves.toBe(7); return read(); }); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Deeply nested Promise exceeding depth cap must not poison valid shallow callbacks.
			{
				Code: `type P1 = Promise<number>; type P2 = Promise<P1>; type P3 = Promise<P2>; type P4 = Promise<P3>; type P5 = Promise<P4>; type P6 = Promise<P5>; type P7 = Promise<P6>; type P8 = Promise<P7>; type P9 = Promise<P8>; declare function deep(): P9; test("deep first", (): Promise<P9> => { expect(Promise.resolve(7)).resolves.toBe(7); return Promise.resolve(deep()); }); test("shallow second still fixes", (): Promise<Promise<number>> => { expect(Promise.resolve(7)).resolves.toBe(7); return Promise.resolve(Promise.resolve(7)); });`,
				Output: []string{
					`type P1 = Promise<number>; type P2 = Promise<P1>; type P3 = Promise<P2>; type P4 = Promise<P3>; type P5 = Promise<P4>; type P6 = Promise<P5>; type P7 = Promise<P6>; type P8 = Promise<P7>; type P9 = Promise<P8>; declare function deep(): P9; test("deep first", (): Promise<P9> => { expect(Promise.resolve(7)).resolves.toBe(7); return Promise.resolve(deep()); }); test("shallow second still fixes", async (): Promise<Promise<number>> => { await expect(Promise.resolve(7)).resolves.toBe(7); return Promise.resolve(Promise.resolve(7)); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `interface BadTask<T> extends PromiseLike<T> { catch(): Promise<void>; } declare function read(): PromiseLike<number>; interface CleanupResult { finally(cleanup: () => void | BadTask<number>): Promise<number>; } const Native: { resolve(n: number): CleanupResult } = Promise; test("PromiseLike sub-interface with incompatible catch", async () => { await Native.resolve(7).finally(() => { expect(Promise.resolve(7)).resolves.toBe(7); return read(); }); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `interface BadReturnThen { then(onfulfilled?: (v: number) => void): Promise<string>; } declare function read(): PromiseLike<number>; interface CleanupResult { finally(cleanup: () => void | BadReturnThen): Promise<number>; } const Native: { resolve(n: number): CleanupResult } = Promise; test("custom then returning Promise<string>", async () => { await Native.resolve(7).finally(() => { expect(Promise.resolve(7)).resolves.toBe(7); return read(); }); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Non-asserting wrappers (`satisfies`, `!`) on a fresh native Promise
			// preserve the native signature and still autofix.
			{
				Code: `test("fresh promise with satisfies", async () => { await (Promise.resolve(7) satisfies Promise<number>).finally(() => { expect(Promise.resolve(7)).resolves.toBe(7); }); });`,
				Output: []string{
					`test("fresh promise with satisfies", async () => { await (Promise.resolve(7) satisfies Promise<number>).finally(async () => { await expect(Promise.resolve(7)).resolves.toBe(7); }); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `test("fresh promise with non-null assertion", async () => { await Promise.resolve(7)!.finally(() => { expect(Promise.resolve(7)).resolves.toBe(7); }); });`,
				Output: []string{
					`test("fresh promise with non-null assertion", async () => { await Promise.resolve(7)!.finally(async () => { await expect(Promise.resolve(7)).resolves.toBe(7); }); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Callbacks wrapped in `satisfies`/`as` may constrain the return type (e.g. `void | number`).
			{
				Code: `test("then callback wrapped in satisfies", async () => { await Promise.resolve(1).then((() => { expect(Promise.resolve(1)).resolves.toBe(1); }) satisfies () => void | number); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Under `alwaysAwait`, `.then(...)` handlers and tests with earlier value returns
			// preserve `return await` instead of stripping `return`.
			{
				Code:    `test("then preserves return await", async () => { await Promise.resolve(1).then(() => { return expect(Promise.resolve(1)).resolves.toBe(1); }); });`,
				Options: map[string]interface{}{"alwaysAwait": true},
				Output: []string{
					`test("then preserves return await", async () => { await Promise.resolve(1).then(async () => { return await expect(Promise.resolve(1)).resolves.toBe(1); }); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code:    `declare const flag: boolean; test("earlier value return preserves return await", () => { if (flag) { return Promise.resolve(1); } return expect(Promise.resolve(1)).resolves.toBe(1); });`,
				Options: map[string]interface{}{"alwaysAwait": true},
				Output: []string{
					`declare const flag: boolean; test("earlier value return preserves return await", async () => { if (flag) { return Promise.resolve(1); } return await expect(Promise.resolve(1)).resolves.toBe(1); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Returning a directly constructed `Promise` subclass from a zero-arg test still autofixes.
			{
				Code: `export {}; class Request<T> extends Promise<T> {} test("returns new Promise subclass", () => { expect(Promise.resolve(1)).resolves.toBe(1); return new Request<number>(resolve => resolve(7)); });`,
				Output: []string{
					`export {}; class Request<T> extends Promise<T> {} test("returns new Promise subclass", async () => { await expect(Promise.resolve(1)).resolves.toBe(1); return new Request<number>(resolve => resolve(7)); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Standalone sync helpers remain report-only under `alwaysAwait` (TDZ,
			// optional chaining, missing matchers, sync throws, or `isAsyncFunction`).
			{
				Code:    `test("TDZ sync throw", () => { function check() { return expect(Promise.resolve(later)).resolves.toBe(1); } expect(() => check()).toThrow(ReferenceError); const later = 1; });`,
				Options: map[string]interface{}{"alwaysAwait": true},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code:    `function check() { return expect(Promise.resolve(1)).toResolve(); }`,
				Options: map[string]interface{}{"alwaysAwait": true},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code:    `function check() { return expect(Promise.resolve(1)).resolves.toBe(1); }`,
				Options: map[string]interface{}{"alwaysAwait": true},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code:    `export const check = () => { return expect(Promise.resolve(1)).resolves.toBe(1); };`,
				Options: map[string]interface{}{"alwaysAwait": true},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Custom matchers that can throw without an explicit `throw` statement
			// (e.g. `JSON.parse`, inline call args, property access, or sync `expect`).
			{
				Code: `import { expect as check } from "@jest/globals"; check.extend({ toParse(raw: string) { const data = JSON.parse(raw); check(Promise.resolve(data)).resolves.toEqual({}); return Promise.resolve({ pass: true, message: () => "" }); } });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `const check = expect; check.extend({ toParse(raw: string) { const data = JSON.parse(raw); expect(Promise.resolve(data)).resolves.toEqual({}); return Promise.resolve({ pass: true, message: () => "" }); } });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `expect.extend({ toParse(raw: string) { expect(Promise.resolve(JSON.parse(raw))).resolves.toEqual({}); return Promise.resolve({ pass: true, message: () => "" }); } });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `expect.extend({ toCheck(x: number) { expect(x).toBe(1); expect(Promise.resolve(x)).resolves.toBe(1); return Promise.resolve({ pass: true, message: () => "" }); } });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Single-return wrappers whose arguments or parameters can throw synchronously
			// must not convert sync throws into rejected Promises under `alwaysAwait`.
			{
				Code:    `function checkJson() { return expect(Promise.resolve(JSON.parse("{"))).resolves.toEqual({}); }`,
				Options: map[string]interface{}{"alwaysAwait": true},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code:    `function checkDestruct({ a }: any) { return expect(Promise.resolve(a)).resolves.toBe(1); }`,
				Options: map[string]interface{}{"alwaysAwait": true},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Passing a function as the test name (arg 0) is not a test callback.
			{
				Code: `test(function namedTest() { expect(Promise.resolve(1)).resolves.toBe(1); } as any, () => {});`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
		},
	)
}

func TestJestValidExpectAmbientAndGlobalPromiseDeclarations(t *testing.T) {
	root := fixtures.GetRootDir()
	root.FS = utils.NewOverlayVFS(root.FS, map[string]string{
		tspath.ResolvePath(root.Dir, "vendor-promise.d.ts"): `declare namespace Vendor {
  interface Promise<T> {
    then<R>(cb: (value: T) => R): R;
  }
}
declare const vendorBox: Vendor.Promise<number>;
declare const realPromise: Promise<number>;
declare function queryThenable(): PromiseLike<number>;
declare class SubPromise<T> extends Promise<T> {}
declare function querySubPromise(): SubPromise<number>;
declare const subPromise: SubPromise<number>;
`,
		tspath.ResolvePath(root.Dir, "global-promise-augment.d.ts"): `export {};
declare global {
  interface Promise<T> {
    traceId?: string;
  }
}
`,
	})
	rule_tester.RunRuleTester(
		root,
		"tsconfig.json",
		t,
		&valid_expect.ValidExpectRule,
		nil,
		[]rule_tester.InvalidTestCase{
			// Ambient namespace `Vendor.Promise<T>` must not be mistaken for global `Promise`.
			{
				Code: `test("vendor promise 1-param", () => { let seen = 0; vendorBox.then(value => { expect(Promise.resolve(value)).resolves.toBe(7); seen = value; }); expect(seen).toBe(7); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `test("vendor promise 0-param", () => { let seen = 0; vendorBox.then(() => { expect(Promise.resolve(7)).resolves.toBe(7); seen = 7; }); expect(seen).toBe(7); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Promise subclass `.then` and inherited static `SubPromise.resolve`/`withResolvers`
			// may invoke callbacks synchronously even though lib types them as `Promise<T>`.
			{
				Code: `test("subclass promise receiver", () => { subPromise.then(() => { expect(Promise.resolve(1)).resolves.toBe(1); }); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `test("subclass static resolve", () => { SubPromise.resolve(7).then(() => { expect(Promise.resolve(7)).resolves.toBe(7); }); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `test("subclass withResolvers promise", () => { SubPromise.withResolvers<number>().promise.then(() => { expect(Promise.resolve(7)).resolves.toBe(7); }); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Stored `Promise<number>` variables stay report-only (a `Promise<T>`
			// variable can hold `SynchronousPromise` or a spied `.then`); already-`async`
			// handlers still autofix `await`.
			{
				Code: `test("stored global promise variable", () => { return realPromise.then(() => { expect(Promise.resolve(1)).resolves.toBe(1); }); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `test("stored global promise async handler", () => { return realPromise.then(async () => { expect(Promise.resolve(1)).resolves.toBe(1); }); });`,
				Output: []string{
					`test("stored global promise async handler", () => { return realPromise.then(async () => { await expect(Promise.resolve(1)).resolves.toBe(1); }); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Ordinary zero-arg tests returning `PromiseLike<T>` or a `Promise` subclass still autofix.
			{
				Code: `test("returns thenable", () => { expect(Promise.resolve(1)).resolves.toBe(1); return queryThenable(); });`,
				Output: []string{
					`test("returns thenable", async () => { await expect(Promise.resolve(1)).resolves.toBe(1); return queryThenable(); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `test("returns promise subclass", () => { expect(Promise.resolve(1)).resolves.toBe(1); return querySubPromise(); });`,
				Output: []string{
					`test("returns promise subclass", async () => { await expect(Promise.resolve(1)).resolves.toBe(1); return querySubPromise(); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
		},
	)

	// Under `moduleDetection: "force"`, a top-level `interface Promise<T>` without
	// imports/exports is module-local, so adding `async` to `(): Promise<void>`
	// would trigger TS1064.
	t.Run("module-detection-force", func(t *testing.T) {
		forceRoot := fixtures.GetRootDir()
		forceRoot.FS = utils.NewOverlayVFS(forceRoot.FS, map[string]string{
			tspath.ResolvePath(forceRoot.Dir, "tsconfig-module-force.json"): `{
  "extends": "./tsconfig.json",
  "compilerOptions": {
    "moduleDetection": "force"
  }
}
`,
		})
		rule_tester.RunRuleTester(
			forceRoot,
			"tsconfig-module-force.json",
			t,
			&valid_expect.ValidExpectRule,
			nil,
			[]rule_tester.InvalidTestCase{
				{
					Code: `interface Promise<T> extends globalThis.Promise<T> { readonly traceId?: string; } test("checks the result", (): Promise<void> => { expect(globalThis.Promise.resolve(7)).resolves.toBe(7); return globalThis.Promise.resolve(); });`,
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
			},
		)
	})

	// Under `target: "es5"`, downlevel async emit uses the annotation's entity name
	// as `__awaiter`'s constructor (TS1055 / wrong ctor) and reserves top-level
	// `Promise` in modules containing async functions (TS2529).
	t.Run("target-es5", func(t *testing.T) {
		es5Root := fixtures.GetRootDir()
		es5Root.FS = utils.NewOverlayVFS(es5Root.FS, map[string]string{
			tspath.ResolvePath(es5Root.Dir, "contract.ts"): `export interface Result { value: number }
`,
			tspath.ResolvePath(es5Root.Dir, "tsconfig-es5.json"): `{
  "extends": "./tsconfig.json",
  "compilerOptions": {
    "target": "es5"
  }
}
`,
		})
		rule_tester.RunRuleTester(
			es5Root,
			"tsconfig-es5.json",
			t,
			&valid_expect.ValidExpectRule,
			nil,
			[]rule_tester.InvalidTestCase{
				// TS2529: module-local runtime `Promise` declaration or type-only namespace
				// import `import type * as Promise` collides with ES5/ES2016 async helper.
				{
					Code: `export {}; const Promise = { from: "fixture" }; test("waits", () => { expect(globalThis.Promise.resolve(7)).resolves.toBe(7); });`,
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
				{
					Code: `export {}; const Promise = { from: "fixture" }; test("waits", (): globalThis.Promise<void> => { expect(globalThis.Promise.resolve(7)).resolves.toBe(7); return globalThis.Promise.resolve(); });`,
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
				{
					Code: `import type * as Promise from "./contract"; type Result = Promise.Result; test("waits", () => { expect(globalThis.Promise.resolve(7)).resolves.toBe(7); });`,
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
				// Type-only `Promise` alias does not collide with ES5 `__awaiter` runtime identifier (no TS2529).
				{
					Code: `export {}; type Promise = number; test("type-only Promise", () => { expect(globalThis.Promise.resolve(7)).resolves.toBe(7); });`,
					Output: []string{
						`export {}; type Promise = number; test("type-only Promise", async () => { await expect(globalThis.Promise.resolve(7)).resolves.toBe(7); });`,
					},
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
				// ES5 TS1055 / wrong `__awaiter` constructor guards.
				{
					Code: `type Task<T> = Promise<T>; test("waits for work", (): Task<void> => { expect(Promise.resolve(7)).resolves.toBe(7); return Promise.resolve(); });`,
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
				{
					Code: `declare function loadWork(): Promise<void>; test("ReturnType annotation", (): ReturnType<typeof loadWork> => { expect(Promise.resolve(7)).resolves.toBe(7); return Promise.resolve(); });`,
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
				{
					Code: `export {}; const Promise = function FakeCtor() { throw new Error("wrong ctor"); } as unknown as PromiseConstructor; test("value-shadowed Promise annotation", (): Promise<void> => { expect(globalThis.Promise.resolve(7)).resolves.toBe(7); return globalThis.Promise.resolve(); });`,
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
				{
					Code: `test("body-local Promise shadow", (): Promise<void> => { const Promise = 1; void Promise; expect(globalThis.Promise.resolve(7)).resolves.toBe(7); return globalThis.Promise.resolve(); });`,
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
				{
					Code: `export {}; declare const Promise: number; void Promise; test("ambient module Promise shadow", (): Promise<void> => { expect(globalThis.Promise.resolve(7)).resolves.toBe(7); return globalThis.Promise.resolve(); });`,
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
				{
					Code: `function outer() { if (true) { var Promise = 1; void Promise; } test("hoisted var Promise shadow", (): Promise<void> => { expect(globalThis.Promise.resolve(7)).resolves.toBe(7); return globalThis.Promise.resolve(); }); }`,
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
				{
					Code: `export {}; namespace Promise { export const enum E { A = 1 } } test("const-enum namespace Promise shadow", (): Promise<void> => { void Promise.E.A; expect(globalThis.Promise.resolve(7)).resolves.toBe(7); return globalThis.Promise.resolve(); });`,
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
				{
					Code: `test("unshadowed Promise annotation", (): Promise<void> => { expect(Promise.resolve(7)).resolves.toBe(7); return Promise.resolve(); });`,
					Output: []string{
						`test("unshadowed Promise annotation", async (): Promise<void> => { await expect(Promise.resolve(7)).resolves.toBe(7); return Promise.resolve(); });`,
					},
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
			},
		)
	})

	// Under `target: "es2016"`, TS2529 still applies to top-level runtime `Promise`
	// declarations, while type aliases like `Task<void>` no longer trigger ES5 TS1055.
	t.Run("target-es2016", func(t *testing.T) {
		es2016Root := fixtures.GetRootDir()
		es2016Root.FS = utils.NewOverlayVFS(es2016Root.FS, map[string]string{
			tspath.ResolvePath(es2016Root.Dir, "tsconfig-es2016.json"): `{
  "extends": "./tsconfig.json",
  "compilerOptions": {
    "target": "es2016"
  }
}
`,
		})
		rule_tester.RunRuleTester(
			es2016Root,
			"tsconfig-es2016.json",
			t,
			&valid_expect.ValidExpectRule,
			nil,
			[]rule_tester.InvalidTestCase{
				{
					Code: `export {}; const Promise = { from: "fixture" }; test("waits", () => { expect(globalThis.Promise.resolve(7)).resolves.toBe(7); });`,
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
				{
					Code: `type Task<T> = Promise<T>; test("waits for work", (): Task<void> => { expect(Promise.resolve(7)).resolves.toBe(7); return Promise.resolve(); });`,
					Output: []string{
						`type Task<T> = Promise<T>; test("waits for work", async (): Task<void> => { await expect(Promise.resolve(7)).resolves.toBe(7); return Promise.resolve(); });`,
					},
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
			},
		)
	})

	// Under `target: "es2022"`, native async emit avoids both TS1055 and TS2529.
	t.Run("target-es2022", func(t *testing.T) {
		es2022Root := fixtures.GetRootDir()
		es2022Root.FS = utils.NewOverlayVFS(es2022Root.FS, map[string]string{
			tspath.ResolvePath(es2022Root.Dir, "tsconfig-es2022.json"): `{
  "extends": "./tsconfig.json",
  "compilerOptions": {
    "target": "es2022"
  }
}
`,
		})
		rule_tester.RunRuleTester(
			es2022Root,
			"tsconfig-es2022.json",
			t,
			&valid_expect.ValidExpectRule,
			nil,
			[]rule_tester.InvalidTestCase{
				{
					Code: `type Task<T> = Promise<T>; test("waits for work", (): Task<void> => { expect(Promise.resolve(7)).resolves.toBe(7); return Promise.resolve(); });`,
					Output: []string{
						`type Task<T> = Promise<T>; test("waits for work", async (): Task<void> => { await expect(Promise.resolve(7)).resolves.toBe(7); return Promise.resolve(); });`,
					},
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
				{
					Code: `export {}; const Promise = { from: "fixture" }; test("waits", () => { expect(globalThis.Promise.resolve(7)).resolves.toBe(7); });`,
					Output: []string{
						`export {}; const Promise = { from: "fixture" }; test("waits", async () => { await expect(globalThis.Promise.resolve(7)).resolves.toBe(7); });`,
					},
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
			},
		)
	})

	// Exported generic call result whose inferred `R` is an exported alias to
	// `Promise<Secret>` (`Task`) must not degrade to `Promise<Secret>` (TS4023)
	// when `R` escapes via the call's return type or an assertion predicate
	// (`asserts value is R`), whereas discarded calls and calls whose return type
	// is independent of `R` (`number`) still autofix.
	t.Run("exported-generic-result-alias-preserved", func(t *testing.T) {
		aliasRoot := fixtures.GetRootDir()
		aliasRoot.FS = utils.NewOverlayVFS(aliasRoot.FS, map[string]string{
			tspath.ResolvePath(aliasRoot.Dir, "factory.ts"): `interface Secret { status: string }
export type Task = Promise<Secret>;
export declare function idle(): Task;
`,
		})
		rule_tester.RunRuleTester(
			aliasRoot,
			"tsconfig.json",
			t,
			&valid_expect.ValidExpectRule,
			nil,
			[]rule_tester.InvalidTestCase{
				{
					Code: "import { idle } from './factory';\ndeclare function test<R>(name: string, cb: () => R): R;\nexport const receipt = test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); return idle(); });",
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
				{
					Code: "import { idle } from './factory';\ndeclare function test<R>(n: string, cb: () => R, value: unknown): asserts value is R;\ndeclare const value: unknown;\ntest('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); return idle(); }, value);\nexport const receipt = value;",
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
				{
					Code: "import { idle } from './factory';\ndeclare function test<R>(n: string, cb: () => R, value: unknown): asserts value;\ndeclare const value: unknown;\ntest('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); return idle(); }, value);\nexport const receipt = value;",
					Output: []string{
						"import { idle } from './factory';\ndeclare function test<R>(n: string, cb: () => R, value: unknown): asserts value;\ndeclare const value: unknown;\ntest('works', async () => { await expect(Promise.resolve(7)).resolves.toBe(7); return idle(); }, value);\nexport const receipt = value;",
					},
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
				{
					Code: "import { idle } from './factory';\ndeclare function test<R>(n: string, cb: () => R, value: unknown): value is R;\ndeclare const value: unknown;\ntest('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); return idle(); }, value);\nexport const receipt = value;",
					Output: []string{
						"import { idle } from './factory';\ndeclare function test<R>(n: string, cb: () => R, value: unknown): value is R;\ndeclare const value: unknown;\ntest('works', async () => { await expect(Promise.resolve(7)).resolves.toBe(7); return idle(); }, value);\nexport const receipt = value;",
					},
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
				{
					Code: "import { idle } from './factory';\ndeclare function test<R>(n: string, cb: () => R, value: unknown): value is R;\ndeclare const value: unknown;\nexport const checked = test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); return idle(); }, value) ? value : null;",
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
				{
					Code: "import { idle } from './factory';\ndeclare function test<R>(name: string, cb: () => R): number;\nexport const id = test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); return idle(); });",
					Output: []string{
						"import { idle } from './factory';\ndeclare function test<R>(name: string, cb: () => R): number;\nexport const id = test('works', async () => { await expect(Promise.resolve(7)).resolves.toBe(7); return idle(); });",
					},
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
				{
					Code: "import { idle } from './factory';\ndeclare function test<R>(name: string, cb: () => R): R;\ntest('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); return idle(); });",
					Output: []string{
						"import { idle } from './factory';\ndeclare function test<R>(name: string, cb: () => R): R;\ntest('works', async () => { await expect(Promise.resolve(7)).resolves.toBe(7); return idle(); });",
					},
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
			},
		)
	})

	// Exported overload result returning `typeof hidden`, `typeof Hidden.cleanup`,
	// or a private top-level arrow/function expression vs an exported equivalent
	// must stay report-only so declaration emit does not degrade to an unnameable
	// private parameter type (TS4023).
	t.Run("exported-named-function-return-types", func(t *testing.T) {
		fnRoot := fixtures.GetRootDir()
		fnRoot.FS = utils.NewOverlayVFS(fnRoot.FS, map[string]string{
			tspath.ResolvePath(fnRoot.Dir, "factory-fn.ts"): `interface Secret { status: string }
declare function hidden(x: Secret): void;
export declare function visible(x: Secret): void;
export declare function pick(): typeof hidden;
declare function hiddenSelf(v: Secret): typeof hiddenSelf;
/** @internal */
export declare function internalSelf(v: Secret): typeof internalSelf;
export declare function visibleSelf(v: Secret): typeof visibleSelf;
export declare function pickSelf(): typeof hiddenSelf;
declare class Hidden { static cleanup(v: Secret): void }
export declare class Public { static cleanup(v: Secret): void }
export declare function pickStatic(): typeof Hidden.cleanup;
const hiddenArrow = (v: Secret): void => { void v; };
export const visibleArrow = (v: Secret): void => { void v; };
export declare function pickArrow(): typeof hiddenArrow;
const hiddenFnExpr = function (v: Secret): void { void v; };
export const visibleFnExpr = function (v: Secret): void { void v; };
export declare function pickFnExpr(): typeof hiddenFnExpr;
const privateArrowSync = (v: string): void => { void v; };
const privateArrowChanged = (v: string): void => { void v; };
export function syncPrivateArrow() { return privateArrowSync; }
export function changedPrivateArrow() { return privateArrowChanged; }
class PrivateStaticSync { static run(v: string): void { void v; } }
class PrivateStaticChanged { static run(v: string): void { void v; } }
export function syncPrivateStatic() { return PrivateStaticSync.run; }
export function changedPrivateStatic() { return PrivateStaticChanged.run; }
const privateFnExprSync = function (v: string): void { void v; };
const privateFnExprChanged = function (v: string): void { void v; };
export function syncPrivateFnExpr() { return privateFnExprSync; }
export function changedPrivateFnExpr() { return privateFnExprChanged; }
function privateFnSync(v: string): void { void v; }
function privateFnChanged(v: string): void { void v; }
export function syncPrivateFn() { return privateFnSync; }
export function changedPrivateFn() { return privateFnChanged; }
export declare function token(): Secret;
declare function syncWrittenParam(v: ReturnType<typeof token>): void;
declare function asyncWrittenParam(v: Secret): void;
export declare function syncWritten(): typeof syncWrittenParam;
export declare function changedWritten(): typeof asyncWrittenParam;
export namespace Make {
  const hiddenSync = (v: string): void => { void v; };
  const hiddenChanged = (v: string): void => { void v; };
  export function sync() { return hiddenSync; }
  export function changed() { return hiddenChanged; }
}
export namespace LeftInternal {
  /** @internal */
  declare class Plain { static go(v: string): void }
  /** @internal */
  export declare function sync(): typeof Plain.go;
}
export namespace MakeInternal {
  declare class Plain { static go(v: string): void }
  /** @internal */
  declare class Hidden { static go(v: string): void }
  declare class HiddenMethod {
    /** @internal */
    static go(v: string): void
  }
  export declare function sync(): typeof Plain.go;
  /** @internal */
  export declare function changed(): typeof Hidden.go;
  /** @internal */
  export declare function changedMethod(): typeof HiddenMethod.go;
}
/** @internal */
export namespace SecretNS {
  export declare class Hidden { static go(v: string): void }
}
export declare function changedSecretNs(): typeof SecretNS.Hidden.go;
type PlainAlias = { value: number };
/** @internal */
type HiddenAlias = { value: number };
export declare function syncAlias(): PlainAlias;
/** @internal */
export declare function changedAlias(): HiddenAlias;
type HiddenMemberAlias = {
  /** @internal */
  value: string;
};
type HiddenIndexAlias = {
  /** @internal */
  [k: string]: string;
};
type HiddenCallAlias = {
  /** @internal */
  (): void;
};
type HiddenCtorAlias = {
  /** @internal */
  new (): object;
};
type HiddenMethodAlias = {
  /** @internal */
  run(v: string): void;
};
export declare function makeHiddenMember(): HiddenMemberAlias;
export declare function makeHiddenIndex(): HiddenIndexAlias;
export declare function makeHiddenCall(): HiddenCallAlias;
export declare function makeHiddenCtor(): HiddenCtorAlias;
export declare function makeHiddenMethod(): HiddenMethodAlias;
export type PublicOpt = { timeout: number };
/** @internal */
export type InternalOpt = { timeout: number };
export type PublicShape = { value: string };
type PrivateShape = { value: string };
/** @internal */
export type { PrivateShape as HiddenExportedShape };
const domKeySync = (e: keyof HTMLElementEventMap): void => { void e; };
const domKeyChanged = (e: keyof HTMLElementEventMap): void => { void e; };
export function syncDomKey() { return domKeySync; }
export function changedDomKey() { return domKeyChanged; }
`,
		})
		rule_tester.RunRuleTester(
			fnRoot,
			"tsconfig.json",
			t,
			&valid_expect.ValidExpectRule,
			nil,
			[]rule_tester.InvalidTestCase{
				{
					Code: "import * as api from './factory-fn';\ndeclare function test(n: string, cb: () => Promise<void>): ReturnType<typeof api.pick>;\ndeclare function test(n: string, cb: () => void): typeof api.visible;\nexport const receipt = test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });",
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
				{
					Code: "import * as api from './factory-fn';\ndeclare function test(n: string, cb: () => Promise<void>): ReturnType<typeof api.changedWritten>;\ndeclare function test(n: string, cb: () => void): ReturnType<typeof api.syncWritten>;\nexport const receipt = test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });",
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
				{
					Code: "declare function test(n: string, cb: () => Promise<void>): ReturnType<typeof Registry.changed>;\ndeclare function test(n: string, cb: () => void): ReturnType<typeof Registry.sync>;\nfunction choose() { return test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); }\nexport namespace Registry {\n  const visible = (v: string): void => { void v; };\n  /** @internal */\n  const hidden = (v: string): void => { void v; };\n  export function sync() { return visible; }\n  /** @internal */\n  export function changed() { return hidden; }\n  export const receipt = choose();\n}",
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
				{
					Code: "declare function test(n: string, cb: () => Promise<void>): ReturnType<typeof Registry.changed>;\ndeclare function test(n: string, cb: () => void): ReturnType<typeof Registry.sync>;\nfunction choose() { return test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); }\nexport namespace Registry {\n  const visible = (v: string): void => { void v; };\n  const hidden = (v: string): void => { void v; };\n  export function sync() { return visible; }\n  export function changed() { return hidden; }\n  export const receipt = choose();\n}",
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
				// A setter write type inside an exported same-file namespace can
				// expose `typeof Plain.go` vs stripped `typeof Secret.go` (TS2304).
				{
					Code: "declare function wrap<T>(v: T): { get action(): unknown; set action(value: T) };\ndeclare function test(n: string, cb: () => Promise<void>): ReturnType<typeof Registry.changed>;\ndeclare function test(n: string, cb: () => void): ReturnType<typeof Registry.sync>;\nexport namespace Registry {\n  declare class Plain { static go(v: string): void }\n  /** @internal */\n  declare class Secret { static go(v: string): void }\n  export function sync() { return wrap(Plain.go); }\n  /** @internal */\n  export function changed() { return wrap(Secret.go); }\n  export const receipt = test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });\n}",
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
				// Private arrows inside an external imported namespace are inaccessible
				// in the consumer module and both emit `(v: string) => void`.
				{
					Code: "import { Make } from './factory-fn';\ndeclare function test(n: string, cb: () => Promise<void>): ReturnType<typeof Make.changed>;\ndeclare function test(n: string, cb: () => void): ReturnType<typeof Make.sync>;\nexport const receipt = test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });",
					Output: []string{
						"import { Make } from './factory-fn';\ndeclare function test(n: string, cb: () => Promise<void>): ReturnType<typeof Make.changed>;\ndeclare function test(n: string, cb: () => void): ReturnType<typeof Make.sync>;\nexport const receipt = test('works', async () => { await expect(Promise.resolve(7)).resolves.toBe(7); });",
					},
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
				// Exported helpers returning a cross-file `@internal` class static
				// method, `@internal` namespace member, or `@internal` type alias must
				// not autofix (consumers back in the declaring file with `stripInternal`
				// would emit a stripped reference -> TS2304).
				{
					Code: "import type * as api from './factory-fn';\ndeclare function test(n: string, cb: () => Promise<void>): ReturnType<typeof api.MakeInternal.changed>;\ndeclare function test(n: string, cb: () => void): ReturnType<typeof api.MakeInternal.sync>;\nexport function choose() { return test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); }",
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
				{
					Code: "import type * as api from './factory-fn';\ndeclare function test(n: string, cb: () => Promise<void>): ReturnType<typeof api.changedSecretNs>;\ndeclare function test(n: string, cb: () => void): ReturnType<typeof api.MakeInternal.sync>;\nexport function choose() { return test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); }",
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
				{
					Code: "import type * as api from './factory-fn';\ndeclare function test(n: string, cb: () => Promise<void>): ReturnType<typeof api.changedAlias>;\ndeclare function test(n: string, cb: () => void): ReturnType<typeof api.syncAlias>;\nexport function choose() { return test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); }",
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
				// Two distinct `@internal` cross-file methods (e.g. `@internal` class in
				// `LeftInternal` vs `@internal` method or class in `MakeInternal`) are
				// not emit-interchangeable: in `MakeInternal`, the first falls back
				// structurally while the second emits a stripped `typeof` (TS2339/TS2304).
				{
					Code: "import type * as api from './factory-fn';\ndeclare function test(n: string, cb: () => Promise<void>): ReturnType<typeof api.MakeInternal.changedMethod>;\ndeclare function test(n: string, cb: () => void): ReturnType<typeof api.LeftInternal.sync>;\nexport function choose() { return test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); }",
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
				{
					Code: "import type * as api from './factory-fn';\ndeclare function test(n: string, cb: () => Promise<void>): ReturnType<typeof api.MakeInternal.changed>;\ndeclare function test(n: string, cb: () => void): ReturnType<typeof api.LeftInternal.sync>;\nexport function choose() { return test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); }",
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
				// An explicit result annotation fixes the emitted `.d.ts` type so
				// switching between structurally identical plain vs `@internal` aliases
				// produces byte-identical declarations and stays fixable.
				{
					Code: "import type * as api from './factory-fn';\ndeclare function test(n: string, cb: () => Promise<void>): ReturnType<typeof api.changedAlias>;\ndeclare function test(n: string, cb: () => void): ReturnType<typeof api.syncAlias>;\nexport const chosen: { value: number } = test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });",
					Output: []string{
						"import type * as api from './factory-fn';\ndeclare function test(n: string, cb: () => Promise<void>): ReturnType<typeof api.changedAlias>;\ndeclare function test(n: string, cb: () => void): ReturnType<typeof api.syncAlias>;\nexport const chosen: { value: number } = test('works', async () => { await expect(Promise.resolve(7)).resolves.toBe(7); });",
					},
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
				// Sibling callback parameters, directly invoked result parameters, and
				// assertion callback parameters can leak a stripped `@internal` alias
				// into an export (e.g. `exports.current = v` -> TS2694), so they must
				// not autofix even when the call result itself is `void`.
				{
					Code: "import type * as api from './factory-fn';\ndeclare function test(n: string, cb: () => Promise<void>, inspect: (v: ReturnType<typeof api.changedAlias>) => void): void;\ndeclare function test(n: string, cb: () => void, inspect: (v: ReturnType<typeof api.syncAlias>) => void): void;\nexport let current: unknown;\ntest('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }, (v) => { current = v; });",
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
				{
					Code: "import type * as api from './factory-fn';\ndeclare function test(n: string, cb: () => Promise<void>): (inspect: (v: ReturnType<typeof api.changedAlias>) => void) => void;\ndeclare function test(n: string, cb: () => void): (inspect: (v: ReturnType<typeof api.syncAlias>) => void) => void;\nexport let current: unknown;\ntest('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); })((v) => { current = v; });",
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
				{
					Code: "import type * as api from './factory-fn';\ndeclare function test(n: string, cb: (v: ReturnType<typeof api.changedAlias>) => Promise<void>): void;\ndeclare function test(n: string, cb: (v: ReturnType<typeof api.syncAlias>) => void): void;\nexport let current: unknown;\ntest('works', (v) => { current = v; expect(Promise.resolve(7)).resolves.toBe(7); });",
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
				// Identical inline return types with `@internal` property or method
				// signature JSDoc produce byte-identical `.d.ts` output across both
				// overloads and stay fixable.
				{
					Code: "declare function test(n: string, cb: () => Promise<void>): {\n  /** @internal */\n  value: string;\n};\ndeclare function test(n: string, cb: () => void): {\n  /** @internal */\n  value: string;\n};\nexport const val = test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });",
					Output: []string{
						"declare function test(n: string, cb: () => Promise<void>): {\n  /** @internal */\n  value: string;\n};\ndeclare function test(n: string, cb: () => void): {\n  /** @internal */\n  value: string;\n};\nexport const val = test('works', async () => { await expect(Promise.resolve(7)).resolves.toBe(7); });",
					},
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
				{
					Code: "declare function test(n: string, cb: () => Promise<void>): {\n  /** @internal */\n  run(v: string): void;\n};\ndeclare function test(n: string, cb: () => void): {\n  /** @internal */\n  run(v: string): void;\n};\nexport const val = test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });",
					Output: []string{
						"declare function test(n: string, cb: () => Promise<void>): {\n  /** @internal */\n  run(v: string): void;\n};\ndeclare function test(n: string, cb: () => void): {\n  /** @internal */\n  run(v: string): void;\n};\nexport const val = test('works', async () => { await expect(Promise.resolve(7)).resolves.toBe(7); });",
					},
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
				// Inline `@internal` members are retained by `NodeBuilder`, whereas
				// named cross-file type aliases have their `@internal` members stripped
				// by `DeclarationTransformer` (TS2339/TS7053/TS2349/TS2351).
				{
					Code: "import type * as api from './factory-fn';\ndeclare function test(n: string, cb: () => Promise<void>): ReturnType<typeof api.makeHiddenMember>;\ndeclare function test(n: string, cb: () => void): {\n  /** @internal */\n  value: string;\n};\nexport function choose() { return test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); }",
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
				{
					Code: "import type * as api from './factory-fn';\ndeclare function test(n: string, cb: () => Promise<void>): ReturnType<typeof api.makeHiddenIndex>;\ndeclare function test(n: string, cb: () => void): {\n  /** @internal */\n  [k: string]: string;\n};\nexport function choose() { return test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); }",
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
				{
					Code: "import type * as api from './factory-fn';\ndeclare function test(n: string, cb: () => Promise<void>): ReturnType<typeof api.makeHiddenCall>;\ndeclare function test(n: string, cb: () => void): {\n  /** @internal */\n  (): void;\n};\nexport function choose() { return test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); }",
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
				{
					Code: "import type * as api from './factory-fn';\ndeclare function test(n: string, cb: () => Promise<void>): ReturnType<typeof api.makeHiddenCtor>;\ndeclare function test(n: string, cb: () => void): {\n  /** @internal */\n  new (): object;\n};\nexport function choose() { return test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); }",
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
				{
					Code: "import type * as api from './factory-fn';\ndeclare function test(n: string, cb: () => Promise<void>): ReturnType<typeof api.makeHiddenMethod>;\ndeclare function test(n: string, cb: () => void): {\n  /** @internal */\n  run(v: string): void;\n};\nexport function choose() { return test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); }",
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
				// A stripped named export (`/** @internal */ export type { PrivateShape as HiddenExportedShape }`)
				// must not leak through a sibling callback or a directly invoked result's callback (TS2694).
				{
					Code: "import type { PublicShape, HiddenExportedShape } from './factory-fn';\ndeclare function test(n: string, cb: () => Promise<void>, inspect: (v: HiddenExportedShape) => void): void;\ndeclare function test(n: string, cb: () => void, inspect: (v: PublicShape) => void): void;\nexport let current: unknown;\ntest('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }, (v) => { current = v; });",
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
				{
					Code: "import type { PublicShape, HiddenExportedShape } from './factory-fn';\ndeclare function test(n: string, cb: () => Promise<void>): (inspect: (v: HiddenExportedShape) => void) => void;\ndeclare function test(n: string, cb: () => void): (inspect: (v: PublicShape) => void) => void;\nexport let current: unknown;\ntest('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); })((v) => { current = v; });",
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
				// Pure option literals, typed property reads (`configs.preferred`), and
				// zero-arg void sibling callbacks cannot leak contextual parameter
				// aliases and stay fixable.
				{
					Code: "import type { PublicOpt, InternalOpt } from './factory-fn';\ndeclare function test(n: string, cb: () => Promise<void>, opts: InternalOpt): void;\ndeclare function test(n: string, cb: () => void, opts: PublicOpt): void;\ntest('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }, { timeout: 1000 });",
					Output: []string{
						"import type { PublicOpt, InternalOpt } from './factory-fn';\ndeclare function test(n: string, cb: () => Promise<void>, opts: InternalOpt): void;\ndeclare function test(n: string, cb: () => void, opts: PublicOpt): void;\ntest('works', async () => { await expect(Promise.resolve(7)).resolves.toBe(7); }, { timeout: 1000 });",
					},
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
				{
					Code: "import type { PublicOpt, InternalOpt } from './factory-fn';\ndeclare const configs: { readonly preferred: { timeout: number } };\ndeclare function test(n: string, cb: () => Promise<void>, opts: InternalOpt): void;\ndeclare function test(n: string, cb: () => void, opts: PublicOpt): void;\ntest('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }, configs.preferred);",
					Output: []string{
						"import type { PublicOpt, InternalOpt } from './factory-fn';\ndeclare const configs: { readonly preferred: { timeout: number } };\ndeclare function test(n: string, cb: () => Promise<void>, opts: InternalOpt): void;\ndeclare function test(n: string, cb: () => void, opts: PublicOpt): void;\ntest('works', async () => { await expect(Promise.resolve(7)).resolves.toBe(7); }, configs.preferred);",
					},
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
				{
					Code: "import type { PublicShape, HiddenExportedShape } from './factory-fn';\ndeclare function test(n: string, cb: () => Promise<void>, inspect: (v: HiddenExportedShape) => void): void;\ndeclare function test(n: string, cb: () => void, inspect: (v: PublicShape) => void): void;\ntest('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }, () => { void 0; });",
					Output: []string{
						"import type { PublicShape, HiddenExportedShape } from './factory-fn';\ndeclare function test(n: string, cb: () => Promise<void>, inspect: (v: HiddenExportedShape) => void): void;\ndeclare function test(n: string, cb: () => void, inspect: (v: PublicShape) => void): void;\ntest('works', async () => { await expect(Promise.resolve(7)).resolves.toBe(7); }, () => { void 0; });",
					},
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
				// Literal-valued property/element reads (`labels.ok`, `labels['ok']`)
				// are context-insensitive and select the matching literal overload
				// bucket (both as primary and secondary discriminants).
				{
					Code: "declare const labels: { readonly ok: 'ok' };\ndeclare function test(n: string, cb: () => void, mode: 'other'): 2;\ndeclare function test(n: string, cb: () => Promise<void>, mode: 'ok'): 1;\ndeclare function test(n: string, cb: () => void, mode: 'ok'): 1;\nexport const receipt = test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }, labels.ok);",
					Output: []string{
						"declare const labels: { readonly ok: 'ok' };\ndeclare function test(n: string, cb: () => void, mode: 'other'): 2;\ndeclare function test(n: string, cb: () => Promise<void>, mode: 'ok'): 1;\ndeclare function test(n: string, cb: () => void, mode: 'ok'): 1;\nexport const receipt = test('works', async () => { await expect(Promise.resolve(7)).resolves.toBe(7); }, labels.ok);",
					},
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
				{
					Code: "declare const labels: { readonly ok: 'ok' };\ndeclare function test(n: 'works', cb: () => void, mode: 'other'): 2;\ndeclare function test(n: 'works', cb: () => Promise<void>, mode: 'ok'): 1;\ndeclare function test(n: 'works', cb: () => void, mode: 'ok'): 1;\nexport const receipt = test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }, labels['ok']);",
					Output: []string{
						"declare const labels: { readonly ok: 'ok' };\ndeclare function test(n: 'works', cb: () => void, mode: 'other'): 2;\ndeclare function test(n: 'works', cb: () => Promise<void>, mode: 'ok'): 1;\ndeclare function test(n: 'works', cb: () => void, mode: 'ok'): 1;\nexport const receipt = test('works', async () => { await expect(Promise.resolve(7)).resolves.toBe(7); }, labels['ok']);",
					},
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
				// A 12-level cyclic diamond (`T0 -> { left: T1; right: T1 } ... T12 -> T0`)
				// with an exported namespace in the same file must collapse via Tarjan SCC
				// in O(V+E) instead of exhausting the 256-visit budget.
				{
					Code: "export namespace Other { export const x = 1; }\ntype T12 = { left: T0; right: T0 };\ntype T11 = { left: T12; right: T12 };\ntype T10 = { left: T11; right: T11 };\ntype T9 = { left: T10; right: T10 };\ntype T8 = { left: T9; right: T9 };\ntype T7 = { left: T8; right: T8 };\ntype T6 = { left: T7; right: T7 };\ntype T5 = { left: T6; right: T6 };\ntype T4 = { left: T5; right: T5 };\ntype T3 = { left: T4; right: T4 };\ntype T2 = { left: T3; right: T3 };\ntype T1 = { left: T2; right: T2 };\ntype T0 = { left: T1; right: T1 };\ndeclare function test(n: string, cb: () => Promise<void>): { root: T0 };\ndeclare function test(n: string, cb: () => void): { root: T0 };\nexport const receipt = test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });",
					Output: []string{
						"export namespace Other { export const x = 1; }\ntype T12 = { left: T0; right: T0 };\ntype T11 = { left: T12; right: T12 };\ntype T10 = { left: T11; right: T11 };\ntype T9 = { left: T10; right: T10 };\ntype T8 = { left: T9; right: T9 };\ntype T7 = { left: T8; right: T8 };\ntype T6 = { left: T7; right: T7 };\ntype T5 = { left: T6; right: T6 };\ntype T4 = { left: T5; right: T5 };\ntype T3 = { left: T4; right: T4 };\ntype T2 = { left: T3; right: T3 };\ntype T1 = { left: T2; right: T2 };\ntype T0 = { left: T1; right: T1 };\ndeclare function test(n: string, cb: () => Promise<void>): { root: T0 };\ndeclare function test(n: string, cb: () => void): { root: T0 };\nexport const receipt = test('works', async () => { await expect(Promise.resolve(7)).resolves.toBe(7); });",
					},
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
				// Wide primitive/literal unions such as `keyof HTMLElementEventMap`
				// must not exhaust namespace-scope traversal (even when an unrelated
				// namespace exists in the same file).
				{
					Code: "import * as api from './factory-fn';\nexport namespace Other { export const x = 1; }\ndeclare function test(n: string, cb: () => Promise<void>): ReturnType<typeof api.changedDomKey>;\ndeclare function test(n: string, cb: () => void): ReturnType<typeof api.syncDomKey>;\nexport const receipt = test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });",
					Output: []string{
						"import * as api from './factory-fn';\nexport namespace Other { export const x = 1; }\ndeclare function test(n: string, cb: () => Promise<void>): ReturnType<typeof api.changedDomKey>;\ndeclare function test(n: string, cb: () => void): ReturnType<typeof api.syncDomKey>;\nexport const receipt = test('works', async () => { await expect(Promise.resolve(7)).resolves.toBe(7); });",
					},
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
				{
					Code: "import * as api from './factory-fn';\ndeclare function test(n: string, cb: () => Promise<void>): ReturnType<typeof api.pickSelf>;\ndeclare function test(n: string, cb: () => void): typeof api.visibleSelf;\nexport const receipt = test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); })({ status: 'ok' });",
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
				{
					Code: "import * as api from './factory-fn';\ndeclare function test(n: string, cb: () => Promise<void>): typeof api.internalSelf;\ndeclare function test(n: string, cb: () => void): typeof api.visibleSelf;\nexport const receipt = test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); })({ status: 'ok' });",
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
				{
					Code: "import * as api from './factory-fn';\ndeclare function test(n: string, cb: () => Promise<void>): ReturnType<typeof api.pickStatic>;\ndeclare function test(n: string, cb: () => void): typeof api.Public.cleanup;\nexport const receipt = test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });",
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
				{
					Code: "import * as api from './factory-fn';\ndeclare function test(n: string, cb: () => Promise<void>): ReturnType<typeof api.pickArrow>;\ndeclare function test(n: string, cb: () => void): typeof api.visibleArrow;\nexport const receipt = test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });",
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
				{
					Code: "import * as api from './factory-fn';\ndeclare function test(n: string, cb: () => Promise<void>): ReturnType<typeof api.pickFnExpr>;\ndeclare function test(n: string, cb: () => void): typeof api.visibleFnExpr;\nexport const receipt = test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });",
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
				// Module-private callables whose symbols are not accessible in the
				// consumer module both fall back to structural `(v: string) => void`
				// declaration emit, so switching between them preserves `.d.ts` output.
				{
					Code: "import * as api from './factory-fn';\ndeclare function test(n: string, cb: () => Promise<void>): ReturnType<typeof api.changedPrivateArrow>;\ndeclare function test(n: string, cb: () => void): ReturnType<typeof api.syncPrivateArrow>;\nexport const receipt = test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });",
					Output: []string{
						"import * as api from './factory-fn';\ndeclare function test(n: string, cb: () => Promise<void>): ReturnType<typeof api.changedPrivateArrow>;\ndeclare function test(n: string, cb: () => void): ReturnType<typeof api.syncPrivateArrow>;\nexport const receipt = test('works', async () => { await expect(Promise.resolve(7)).resolves.toBe(7); });",
					},
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
				{
					Code: "import * as api from './factory-fn';\ndeclare function test(n: string, cb: () => Promise<void>): ReturnType<typeof api.changedPrivateStatic>;\ndeclare function test(n: string, cb: () => void): ReturnType<typeof api.syncPrivateStatic>;\nexport const receipt = test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });",
					Output: []string{
						"import * as api from './factory-fn';\ndeclare function test(n: string, cb: () => Promise<void>): ReturnType<typeof api.changedPrivateStatic>;\ndeclare function test(n: string, cb: () => void): ReturnType<typeof api.syncPrivateStatic>;\nexport const receipt = test('works', async () => { await expect(Promise.resolve(7)).resolves.toBe(7); });",
					},
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
				{
					Code: "import * as api from './factory-fn';\ndeclare function test(n: string, cb: () => Promise<void>): ReturnType<typeof api.changedPrivateFnExpr>;\ndeclare function test(n: string, cb: () => void): ReturnType<typeof api.syncPrivateFnExpr>;\nexport const receipt = test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });",
					Output: []string{
						"import * as api from './factory-fn';\ndeclare function test(n: string, cb: () => Promise<void>): ReturnType<typeof api.changedPrivateFnExpr>;\ndeclare function test(n: string, cb: () => void): ReturnType<typeof api.syncPrivateFnExpr>;\nexport const receipt = test('works', async () => { await expect(Promise.resolve(7)).resolves.toBe(7); });",
					},
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
				{
					Code: "import * as api from './factory-fn';\ndeclare function test(n: string, cb: () => Promise<void>): ReturnType<typeof api.changedPrivateFn>;\ndeclare function test(n: string, cb: () => void): ReturnType<typeof api.syncPrivateFn>;\nexport const receipt = test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });",
					Output: []string{
						"import * as api from './factory-fn';\ndeclare function test(n: string, cb: () => Promise<void>): ReturnType<typeof api.changedPrivateFn>;\ndeclare function test(n: string, cb: () => void): ReturnType<typeof api.syncPrivateFn>;\nexport const receipt = test('works', async () => { await expect(Promise.resolve(7)).resolves.toBe(7); });",
					},
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
			},
		)
	})

	// Distinct module namespace objects (`typeof import('./async-api')` vs
	// `typeof import('./sync-api')`) must not be conflated when the result is
	// captured/exported (e.g. `/** @internal */ export { status }` + `stripInternal`).
	t.Run("distinct-module-namespace-return-types", func(t *testing.T) {
		nsRoot := fixtures.GetRootDir()
		nsRoot.FS = utils.NewOverlayVFS(nsRoot.FS, map[string]string{
			tspath.ResolvePath(nsRoot.Dir, "common.ts"): `export const status: string = 'ok';
`,
			tspath.ResolvePath(nsRoot.Dir, "sync-api.ts"): `export { status } from './common';
export const code = 1;
`,
			tspath.ResolvePath(nsRoot.Dir, "async-api.ts"): `/** @internal */
export { status } from './common';
export const code = 1;
`,
		})
		rule_tester.RunRuleTester(
			nsRoot,
			"tsconfig.json",
			t,
			&valid_expect.ValidExpectRule,
			nil,
			[]rule_tester.InvalidTestCase{
				{
					Code: "declare function test(name: string, cb: () => Promise<void>): typeof import('./async-api');\ndeclare function test(name: string, cb: () => void): typeof import('./sync-api');\nexport const receipt = test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });",
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
			},
		)
	})

	// Under `exactOptionalPropertyTypes: true`, `box.fail` has tsgo's `missingType`
	// (distinct pointer from `undefinedType`), which must still match `fail?: null` in `byLiteral`.
	t.Run("exact-optional-property-types", func(t *testing.T) {
		exactRoot := fixtures.GetRootDir()
		exactRoot.FS = utils.NewOverlayVFS(exactRoot.FS, map[string]string{
			tspath.ResolvePath(exactRoot.Dir, "tsconfig-exact-opt.json"): `{
  "extends": "./tsconfig.json",
  "compilerOptions": {
    "exactOptionalPropertyTypes": true
  }
}
`,
		})
		rule_tester.RunRuleTester(
			exactRoot,
			"tsconfig-exact-opt.json",
			t,
			&valid_expect.ValidExpectRule,
			nil,
			[]rule_tester.InvalidTestCase{
				{
					Code: `interface Task<T> extends PromiseLike<T> {} const read = (): PromiseLike<number> => Promise.resolve(7); declare const box: { fail?: never }; const t = box.fail; interface Ready { then(cb: () => Promise<number>, fail?: null): Promise<number | string>; then(cb: () => Task<number>, fail?: ((err: unknown) => never) | null): Promise<number>; } const Native: { resolve(n: number): Ready } = Promise; test("missingType matches optional null overload", async () => { const n: number = await Native.resolve(7).then(() => { expect(Promise.resolve(7)).resolves.toBe(7); return read(); }, t); expect(n).toBe(7); });`,
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
			},
		)
	})

	// When `lib: ["es5"]` provides `interface Promise<T>` without a global `Promise`
	// constructor value:
	// - unannotated callbacks with no preserved value return stay report-only (TS2468/TS2705),
	// - explicit `(): Promise<void>` under `target: "es2022"` and callbacks returning `idle()` autofix,
	// - explicit `(): Promise<void>` under `target: "es5"` stays report-only (TS2705).
	t.Run("lib-es5-no-promise-value", func(t *testing.T) {
		noValRoot := fixtures.GetRootDir()
		noValRoot.FS = utils.NewOverlayVFS(noValRoot.FS, map[string]string{
			tspath.ResolvePath(noValRoot.Dir, "env.d.ts"): `interface Promise<T> {
  then<R1 = T>(onfulfilled?: ((v: T) => R1 | Promise<R1>) | null): Promise<R1>;
}
declare function test(name: string, fn: () => void | Promise<void>): void;
declare function expect(v: any): { resolves: { toBe(x: number): Promise<void> } };
declare const p: Promise<number>;
declare const cond: boolean;
declare function start(): Promise<number>;
declare function idle(): Promise<void>;
`,
			tspath.ResolvePath(noValRoot.Dir, "tsconfig-es5-lib.json"): `{
  "compilerOptions": {
    "target": "es2022",
    "lib": ["es5"],
    "strict": true
  }
}
`,
			tspath.ResolvePath(noValRoot.Dir, "tsconfig-es5-target-and-lib.json"): `{
  "compilerOptions": {
    "target": "es5",
    "lib": ["es5"],
    "strict": true
  }
}
`,
		})
		t.Run("target-es2022", func(t *testing.T) {
			rule_tester.RunRuleTester(
				noValRoot,
				"tsconfig-es5-lib.json",
				t,
				&valid_expect.ValidExpectRule,
				nil,
				[]rule_tester.InvalidTestCase{
					{
						Code: `test("type-only global Promise", () => { expect(p).resolves.toBe(7); });`,
						Errors: []rule_tester.InvalidTestCaseError{
							{MessageId: "asyncMustBeAwaited"},
						},
					},
					{
						Code:    `test("alwaysAwait preserves return await without Promise ctor", () => { return expect(start()).resolves.toBe(7); });`,
						Options: map[string]interface{}{"alwaysAwait": true},
						Output: []string{
							`test("alwaysAwait preserves return await without Promise ctor", async () => { return await expect(start()).resolves.toBe(7); });`,
						},
						Errors: []rule_tester.InvalidTestCaseError{
							{MessageId: "asyncMustBeAwaited"},
						},
					},
					{
						Code:    `test("non-terminal return under alwaysAwait without Promise ctor", () => { if (cond) { return expect(start()).resolves.toBe(7); } return idle(); });`,
						Options: map[string]interface{}{"alwaysAwait": true},
						Output: []string{
							`test("non-terminal return under alwaysAwait without Promise ctor", async () => { if (cond) { return await expect(start()).resolves.toBe(7); } return idle(); });`,
						},
						Errors: []rule_tester.InvalidTestCaseError{
							{MessageId: "asyncMustBeAwaited"},
						},
					},
					{
						Code: `test("explicit Promise<void> under ES2022 + lib ES5", (): Promise<void> => { expect(start()).resolves.toBe(7); return idle(); });`,
						Output: []string{
							`test("explicit Promise<void> under ES2022 + lib ES5", async (): Promise<void> => { await expect(start()).resolves.toBe(7); return idle(); });`,
						},
						Errors: []rule_tester.InvalidTestCaseError{
							{MessageId: "asyncMustBeAwaited"},
						},
					},
					{
						Code: `test("preserved return idle() under ES2022 + lib ES5", () => { expect(start()).resolves.toBe(7); return idle(); });`,
						Output: []string{
							`test("preserved return idle() under ES2022 + lib ES5", async () => { await expect(start()).resolves.toBe(7); return idle(); });`,
						},
						Errors: []rule_tester.InvalidTestCaseError{
							{MessageId: "asyncMustBeAwaited"},
						},
					},
				},
			)
		})
		t.Run("target-es5", func(t *testing.T) {
			rule_tester.RunRuleTester(
				noValRoot,
				"tsconfig-es5-target-and-lib.json",
				t,
				&valid_expect.ValidExpectRule,
				nil,
				[]rule_tester.InvalidTestCase{
					{
						Code: `test("explicit Promise<void> under ES5 + lib ES5", (): Promise<void> => { expect(start()).resolves.toBe(7); return idle(); });`,
						Errors: []rule_tester.InvalidTestCaseError{
							{MessageId: "asyncMustBeAwaited"},
						},
					},
				},
			)
		})
	})

	// When `target` is omitted from tsconfig, follow tsgo's `GetEmitScriptTarget()`
	// (modern native-async target across CommonJS, Node16, and NodeNext).
	t.Run("target-omitted", func(t *testing.T) {
		omittedRoot := fixtures.GetRootDir()
		omittedRoot.FS = utils.NewOverlayVFS(omittedRoot.FS, map[string]string{
			tspath.ResolvePath(omittedRoot.Dir, "tsconfig-omitted-target.json"): `{
  "compilerOptions": {
    "module": "commonjs",
    "strict": true,
    "lib": ["es2015", "es2017", "esnext", "DOM"]
  }
}
`,
			tspath.ResolvePath(omittedRoot.Dir, "tsconfig-omitted-node16.json"): `{
  "compilerOptions": {
    "module": "Node16",
    "strict": true,
    "lib": ["es2015", "es2017", "esnext", "DOM"]
  }
}
`,
			tspath.ResolvePath(omittedRoot.Dir, "tsconfig-omitted-nodenext.json"): `{
  "compilerOptions": {
    "module": "NodeNext",
    "strict": true,
    "lib": ["es2015", "es2017", "esnext", "DOM"]
  }
}
`,
		})
		for _, cfg := range []string{"tsconfig-omitted-target.json", "tsconfig-omitted-node16.json", "tsconfig-omitted-nodenext.json"} {
			t.Run(cfg, func(t *testing.T) {
				rule_tester.RunRuleTester(
					omittedRoot,
					cfg,
					t,
					&valid_expect.ValidExpectRule,
					nil,
					[]rule_tester.InvalidTestCase{
						{
							Code: `export {}; const Promise = { from: "fixture" }; test("omitted target uses tsgo emit target", () => { expect(globalThis.Promise.resolve(7)).resolves.toBe(7); });`,
							Output: []string{
								`export {}; const Promise = { from: "fixture" }; test("omitted target uses tsgo emit target", async () => { await expect(globalThis.Promise.resolve(7)).resolves.toBe(7); });`,
							},
							Errors: []rule_tester.InvalidTestCaseError{
								{MessageId: "asyncMustBeAwaited"},
							},
						},
						{
							Code: `type Task<T> = Promise<T>; test("omitted target alias autofixes", (): Task<void> => { expect(Promise.resolve(7)).resolves.toBe(7); return Promise.resolve(); });`,
							Output: []string{
								`type Task<T> = Promise<T>; test("omitted target alias autofixes", async (): Task<void> => { await expect(Promise.resolve(7)).resolves.toBe(7); return Promise.resolve(); });`,
							},
							Errors: []rule_tester.InvalidTestCaseError{
								{MessageId: "asyncMustBeAwaited"},
							},
						},
					},
				)
			})
		}
	})
}

func TestJestValidExpectSourceOnlyMode(t *testing.T) {
	root := fixtures.GetRootDir()
	for _, tc := range []struct {
		name         string
		code         string
		options      []any
		wantDiagSize int
		wantHasFix   bool
		wantOutput   string
	}{
		{
			name:         "jest-source-only-floating.ts",
			code:         `async function run(pending: Promise<unknown>[]) { const p = Promise.resolve(1); await Promise.try(check => pending.push(check), expect(p).resolves.toBe(1)); }`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-awaited-catch.ts",
			code:         `const loadSchema = async () => ({ catch(cb: (ctx: { input: string }) => void) { return { parse(input: string) { cb({ input }); } }; } }); test("t", async () => { (await loadSchema()).catch(({ input }) => { expect(Promise.resolve(input)).resolves.toBe("bad"); }).parse("bad"); });`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-promise-resolve-p-then.ts",
			code:         `test("t", () => { const p = Promise.resolve(7); Promise.resolve(p).then(() => { expect(Promise.resolve(7)).resolves.toBe(7); }); });`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-check-extend-json-parse.ts",
			code:         `import { expect as check } from "@jest/globals"; check.extend({ toParse(raw: string) { const data = JSON.parse(raw); check(Promise.resolve(data)).resolves.toEqual({}); return Promise.resolve({ pass: true, message: () => "" }); } });`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-single-return-json-parse.ts",
			code:         `function checkJson() { return expect(Promise.resolve(JSON.parse("{"))).resolves.toEqual({}); }`,
			options:      []any{map[string]any{"alwaysAwait": true}},
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-spied-promise-like-var.ts",
			code:         `test("t", () => { const p: PromiseLike<number> = Promise.resolve(7); let seen = 0; p.then(() => { expect(Promise.resolve(7)).resolves.toBe(7); seen = 7; }); expect(seen).toBe(7); });`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-promise-value-handler.ts",
			code:         `test("t", () => { return Promise.resolve(7).then(value => { expect(Promise.resolve(value)).resolves.toBe(7); }); });`,
			wantDiagSize: 1,
			wantHasFix:   true,
		},
		{
			name:         "jest-source-only-promise-primitive-const.ts",
			code:         `test("t", () => { const value: number = 7; return Promise.resolve(value).then(() => { expect(Promise.resolve(value)).resolves.toBe(7); }); });`,
			wantDiagSize: 1,
			wantHasFix:   true,
		},
		{
			name:         "jest-source-only-expect-resolves-sync-promise-then.ts",
			code:         `test("t", async () => { let notified = false; const completion = expect(SynchronousPromise.resolve(7)).resolves.toBe(7).then(value => { expect(Promise.resolve(value)).resolves.toBeUndefined(); notified = true; }); expect(notified).toBe(true); await completion; });`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-with-shadows-promise.js",
			code:         `test("with shadows Promise", () => { with ({ Promise: SynchronousPromise }) { Promise.resolve(7).then(() => { expect(globalThis.Promise.resolve(7)).resolves.toBe(7); }); } });`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-with-shadows-const-promise-alias.js",
			code:         `test("with shadows const P", () => { const P = Promise; with ({ P: SynchronousPromise }) { P.resolve(7).then(() => { expect(globalThis.Promise.resolve(7)).resolves.toBe(7); }); } });`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-switch-case-local-promise-type.ts",
			code:         `export {}; switch (1) { case 1: type Promise<T> = PromiseLike<T>; globalThis.Promise.resolve(1).then((): Promise<void> => { expect(globalThis.Promise.resolve(1)).resolves.toBe(1); return globalThis.Promise.resolve(); }); break; }`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-top-level-promise-interface.ts",
			code:         `interface Promise<T> { readonly traceId?: string; } test("script global Promise augmentation", (): Promise<void> => { expect(Promise.resolve(1)).resolves.toBe(1); return Promise.resolve(); });`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-module-detection-force-promise-interface.ts",
			code:         `interface Promise<T> extends globalThis.Promise<T> { readonly traceId?: string; } test("checks the result", (): Promise<void> => { expect(globalThis.Promise.resolve(7)).resolves.toBe(7); return globalThis.Promise.resolve(); });`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-declare-global-promise-augment.ts",
			code:         `export {}; declare global { interface Promise<T> { readonly traceId?: string; } } test("declare global Promise augmentation", (): Promise<void> => { expect(Promise.resolve(1)).resolves.toBe(1); return Promise.resolve(); });`,
			wantDiagSize: 1,
			wantHasFix:   true,
		},
		{
			name:         "jest-source-only-cleanup-target-sync.ts",
			code:         `interface CleanupTarget { finally(cleanup: () => undefined): Promise<number>; } test("uses a synchronous cleanup", async () => { await (Promise.resolve(7).then as () => CleanupTarget)().finally(() => { expect(Promise.resolve(7)).resolves.toBe(7); }); });`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-cast-promise-resolve-sync.ts",
			code:         `interface CleanupTarget { finally(cleanup: () => undefined): Promise<number>; } test("cast Promise.resolve", async () => { await (Promise.resolve as (v: number) => CleanupTarget)(7).finally(() => { expect(Promise.resolve(7)).resolves.toBe(7); }); });`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-cast-promise-alias-sync.ts",
			code:         `interface CleanupTarget { finally(cleanup: () => undefined): Promise<number>; } interface NativeApi { resolve(n: number): CleanupTarget; } const P = Promise as unknown as NativeApi; test("cast Promise alias", async () => { await P.resolve(7).finally(() => { expect(Promise.resolve(7)).resolves.toBe(7); }); });`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-typed-promise-alias-sync.ts",
			code:         `interface CleanupResult { finally(cleanup: () => void | Promise<number>): Promise<number>; } const Native: { resolve(n: number): CleanupResult } = Promise; test("typed Promise alias", async () => { await Native.resolve(7).finally(() => { expect(Promise.resolve(7)).resolves.toBe(7); }); });`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-destructured-default-promise-alias.ts",
			code:         `interface CleanupResult { finally(cleanup: () => void | Promise<number>): Promise<number>; } interface NativeApi { resolve(n: number): CleanupResult; } const { Promise: P = null as unknown as NativeApi } = globalThis; test("destructured default Promise alias", async () => { await P.resolve(7).finally(() => { expect(Promise.resolve(7)).resolves.toBe(7); }); });`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-fresh-promise-satisfies.ts",
			code:         `test("satisfies on fresh promise", async () => { await (Promise.resolve(7) satisfies Promise<number>).finally(() => { expect(Promise.resolve(7)).resolves.toBe(7); }); });`,
			wantDiagSize: 1,
			wantHasFix:   true,
		},
		{
			name:         "jest-source-only-fresh-promise-non-null.ts",
			code:         `test("non-null assertion on fresh promise", async () => { await Promise.resolve(7)!.finally(() => { expect(Promise.resolve(7)).resolves.toBe(7); }); });`,
			wantDiagSize: 1,
			wantHasFix:   true,
		},
		{
			name:         "jest-source-only-top-level-runtime-promise-collision.ts",
			code:         `export {}; const Promise = { from: "fixture" }; test("waits", () => { expect(globalThis.Promise.resolve(7)).resolves.toBe(7); });`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-type-only-namespace-promise-import.ts",
			code:         `import type * as Promise from "./contract"; type Result = Promise.Result; test("waits", () => { expect(globalThis.Promise.resolve(7)).resolves.toBe(7); });`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-always-await-preserves-return.ts",
			code:         `test("waits", async () => { return expect(Promise.resolve(7)).resolves.toBe(7); });`,
			options:      []any{map[string]any{"alwaysAwait": true}},
			wantDiagSize: 1,
			wantHasFix:   true,
			wantOutput:   `test("waits", async () => { return await expect(Promise.resolve(7)).resolves.toBe(7); });`,
		},
		{
			name:         "jest-source-only-same-file-ambient-overloads.ts",
			code:         `import { expect } from '@jest/globals'; declare function test(title: string, cb: () => Promise<void>): number; declare function test(title: string, cb: () => void): string; const result = test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); const text: string = result; void text;`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-declare-global-test-overloads.ts",
			code:         `import { expect } from '@jest/globals'; declare global { function test(title: string, cb: () => Promise<void>): number; function test(title: string, cb: () => void): string; } const result = test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); const text: string = result; void text;`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-script-globalThis-ambient-overloads.ts",
			code:         `declare function test(title: string, cb: () => Promise<void>): number; declare function test(title: string, cb: () => void): string; const result = globalThis.test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); const text: string = result; void text;`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-module-augmentation-test.ts",
			code:         `import { expect, test } from '@jest/globals'; declare module '@jest/globals' { export function test(title: string, cb: () => Promise<void>): number; export function test(title: string, cb: () => void): string; } const result = test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); const text: string = result; void text;`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-cast-test-callee.ts",
			code:         `(test as ((title: string, cb: () => void) => void))('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-ambient-promise-const.ts",
			code:         `import { expect } from '@jest/globals'; declare const Promise: { resolve(v: number): { then(cb: () => Promise<void>): number; then(cb: () => void): string } }; const result = Promise.resolve(1).then(() => { expect(globalThis.Promise.resolve(7)).resolves.toBe(7); }); const text: string = result; void text;`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-ambient-promise-constructor-interface.ts",
			code:         `import { expect } from '@jest/globals'; declare global { interface PromiseConstructor { resolve(v: 1): { then(cb: () => Promise<void>): number; then(cb: () => void): string } } } const result = Promise.resolve(1).then(() => { expect(Promise.resolve(7)).resolves.toBe(7); }); const text: string = result; void text;`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-cast-globalThis-test.ts",
			code:         `import { expect } from '@jest/globals'; const result = (globalThis as unknown as { test(t: string, cb: () => Promise<void>): number; test(t: string, cb: () => void): string }).test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); const text: string = result; void text;`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-cast-namespace-import-test.ts",
			code:         `import { expect } from '@jest/globals'; import * as jestGlobals from '@jest/globals'; const result = (jestGlobals as unknown as { test(t: string, cb: () => Promise<void>): number; test(t: string, cb: () => void): string }).test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); const text: string = result; void text;`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-cast-alias-of-framework-test.ts",
			code:         `import { expect } from '@jest/globals'; import * as jestGlobals from '@jest/globals'; const run = jestGlobals.test as unknown as { (t: string, cb: () => Promise<void>): number; (t: string, cb: () => void): string }; const result = run('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); const text: string = result; void text;`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-ambient-require-overloads.ts",
			code:         `import { expect } from '@jest/globals'; declare function require(id: '@jest/globals'): { test(t: string, cb: () => Promise<void>): number; test(t: string, cb: () => void): string }; const result = require('@jest/globals').test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); const text: string = result; void text;`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-script-namespace-test-globalThis.ts",
			code:         `namespace test { export function only(t: string, cb: () => Promise<void>): number; export function only(t: string, cb: () => void): string; export function only(t: string, cb: () => any): any { return ''; } } const result = globalThis.test.only('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); const text: string = result; void text;`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-script-hoisted-var-test.ts",
			code:         `if (true) { var test: { (t: string, cb: () => Promise<void>): number; (t: string, cb: () => void): string }; } const result = globalThis.test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); const text: string = result; void text;`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-window-heritage-global-aug.ts",
			code:         `import { expect } from '@jest/globals'; interface Custom { test(t: string, cb: () => Promise<void>): number; test(t: string, cb: () => void): string } declare global { interface Window extends Custom {} } const result = window.test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); const text: string = result; void text;`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-module-local-window-interface-still-fixes.ts",
			code:         `import { expect } from '@jest/globals'; interface Window { test: string } test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });`,
			wantDiagSize: 1,
			wantHasFix:   true,
		},
		{
			name:         "jest-source-only-module-local-window-namespace-still-fixes.ts",
			code:         `import { expect } from '@jest/globals'; namespace window { export function test() {} } test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });`,
			wantDiagSize: 1,
			wantHasFix:   true,
		},
		{
			name:         "jest-source-only-window-index-signature-no-crash.ts",
			code:         "import { test, expect } from '@jest/globals'; declare global { interface Window { [key: `app_${string}`]: unknown } } test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });",
			wantDiagSize: 1,
			wantHasFix:   true,
		},
		{
			name:         "jest-source-only-declare-global-promise-then-overloads.ts",
			code:         `import { expect } from '@jest/globals'; declare global { interface Promise<T> { then(cb: (value: T) => Promise<void>): Promise<'async'>; then(cb: (value: T) => void): Promise<'sync'>; } } const receipt = Promise.resolve(7).then(() => { expect(Promise.resolve(7)).resolves.toBe(7); }); const expected: Promise<'sync'> = receipt; void expected;`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-declare-global-promise-catch-overloads.ts",
			code:         `import { expect } from '@jest/globals'; declare global { interface Promise<T> { catch(cb: (reason: unknown) => Promise<void>): Promise<'async'>; catch(cb: (reason: unknown) => void): Promise<'sync'>; } } const receipt = Promise.reject(7).catch(() => { expect(Promise.resolve(7)).resolves.toBe(7); }); const expected: Promise<'sync'> = receipt; void expected;`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-declare-global-promise-finally-overloads.ts",
			code:         `import { expect } from '@jest/globals'; declare global { interface Promise<T> { finally(cb: () => Promise<void>): Promise<'async'>; finally(cb: () => void): Promise<'sync'>; } } const receipt = Promise.resolve(7).finally(() => { expect(Promise.resolve(7)).resolves.toBe(7); }); const expected: Promise<'sync'> = receipt; void expected;`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-script-for-var-test.ts",
			code:         `for (var test: { (t: string, cb: () => Promise<void>): number; (t: string, cb: () => void): string } = null as any; false; ) {} const result = globalThis.test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); const text: string = result; void text;`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-script-for-of-var-test.ts",
			code:         `declare const items: Array<{ (t: string, cb: () => Promise<void>): number; (t: string, cb: () => void): string }>; for (var test of items) {} const result = globalThis.test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); const text: string = result; void text;`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-window-computed-const-key-overload.ts",
			code:         `import { expect } from '@jest/globals'; const key = 'test' as const; declare global { interface Window { [key](t: string, cb: () => Promise<void>): number; [key](t: string, cb: () => void): string; } } const result = window.test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); const text: string = result; void text;`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-window-test-does-not-block-bare-test.ts",
			code:         `import { expect } from '@jest/globals'; declare global { interface Window { test(t: string, cb: () => Promise<void>): number; test(t: string, cb: () => void): string; } } test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });`,
			wantDiagSize: 1,
			wantHasFix:   true,
		},
		{
			name:         "jest-source-only-window-extends-does-not-block-promise-then.ts",
			code:         `import { expect } from '@jest/globals'; interface Settings { mode: string } declare global { interface Window extends Settings {} } Promise.resolve(1).then(() => { expect(Promise.resolve(7)).resolves.toBe(7); });`,
			wantDiagSize: 1,
			wantHasFix:   true,
		},
		{
			name:         "jest-source-only-create-require-import-meta-url.ts",
			code:         `import { createRequire } from 'node:module'; const require = createRequire(import.meta.url); const { test: spec, expect } = require('@jest/globals'); spec('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });`,
			wantDiagSize: 1,
			wantHasFix:   true,
		},
		{
			name:         "jest-source-only-create-require-filename.ts",
			code:         `import { createRequire } from 'node:module'; const require = createRequire(__filename); const { test: spec, expect } = require('@jest/globals'); spec('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });`,
			wantDiagSize: 1,
			wantHasFix:   true,
		},
		{
			name:         "jest-source-only-create-require-annotated-rejected.ts",
			code:         `import { createRequire } from 'node:module'; const require: (id: '@jest/globals') => { test(t: string, cb: () => Promise<void>): number; test(t: string, cb: () => void): string; expect: any } = createRequire(import.meta.url) as any; const { test: spec, expect } = require('@jest/globals'); const result = spec('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); const text: string = result; void text;`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-non-null-asserted-imported-test.ts",
			code:         `import { test as spec, expect } from '@jest/globals'; spec!('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });`,
			wantDiagSize: 1,
			wantHasFix:   true,
		},
		{
			name:         "jest-source-only-declare-module-matchers-only-still-fixes.ts",
			code:         `import { test, expect } from '@jest/globals'; declare module '@jest/globals' { interface Matchers<R> { toBeReady(): R } } test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });`,
			wantDiagSize: 1,
			wantHasFix:   true,
		},
		{
			name:         "jest-source-only-self-inherits-window-overload.ts",
			code:         `export {}; declare global { interface Window { test(t: string, cb: () => Promise<void>): number; test(t: string, cb: () => void): string; } } const result = self.test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); const text: string = result; void text;`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-window-inherits-globalThis-namespace-overload.ts",
			code:         `import { expect } from '@jest/globals'; declare global { namespace globalThis { function test(t: string, cb: () => Promise<void>): number; function test(t: string, cb: () => void): string; } } const result = window.test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); const text: string = result; void text;`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-narrowed-create-require-alias-rejected.ts",
			code:         `import { createRequire } from 'node:module'; type StrictRequire = (id: '@jest/globals') => { test(title: string, cb: () => Promise<void>): number; test(title: string, cb: () => void): string; expect: any }; const makeReq: (url: string) => StrictRequire = createRequire; const require = makeReq(import.meta.url); const { test, expect } = require('@jest/globals'); const result = test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); const text: string = result; void text;`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-nodejs-require-overload-create-require-url.ts",
			code:         `import { createRequire } from 'node:module'; import { expect } from '@jest/globals'; declare global { namespace NodeJS { interface Require { (id: '@jest/globals'): { test(title: string, cb: () => undefined): void } } } } const require = createRequire(import.meta.url); const { test } = require('@jest/globals'); test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-nodejs-require-overload-create-require-filename.ts",
			code:         `import { createRequire } from 'node:module'; import { expect } from '@jest/globals'; declare global { namespace NodeJS { interface Require { (id: '@jest/globals'): { test(title: string, cb: () => undefined): void } } } } const require = createRequire(__filename); const { test } = require('@jest/globals'); test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-nodejs-require-non-callable-prop-still-fixes.ts",
			code:         `import { createRequire } from 'node:module'; import { expect } from '@jest/globals'; declare global { namespace NodeJS { interface Require { readonly custom?: number } } } const require = createRequire(import.meta.url); const { test } = require('@jest/globals'); test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });`,
			wantDiagSize: 1,
			wantHasFix:   true,
		},
		{
			name:         "jest-source-only-window-index-signature-matching-test-window.ts",
			code:         "import { expect } from '@jest/globals'; declare global { interface Window { [key: `test${string}`]: { (t: string, cb: () => Promise<void>): number; (t: string, cb: () => void): string } } } const result = window.test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); const text: string = result; void text;",
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-window-index-signature-matching-test-self.ts",
			code:         "import { expect } from '@jest/globals'; declare global { interface Window { [key: `test${string}`]: { (t: string, cb: () => Promise<void>): number; (t: string, cb: () => void): string } } } const result = self.test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); const text: string = result; void text;",
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-window-index-signature-matching-test-does-not-block-bare-test.ts",
			code:         "import { expect } from '@jest/globals'; declare global { interface Window { [key: `test${string}`]: { (t: string, cb: () => Promise<void>): number; (t: string, cb: () => void): string } } } test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });",
			wantDiagSize: 1,
			wantHasFix:   true,
		},
		{
			name:         "jest-source-only-declare-global-jest-it-overload.ts",
			code:         `export {}; declare global { namespace jest { interface It { (title: string, cb: () => Promise<void>): number; (title: string, cb: () => void): string } } } const result = test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); const text: string = result; void text;`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-declare-global-jest-each-overload.ts",
			code:         `export {}; declare global { namespace jest { interface Each { (cases: readonly number[]): { (title: string, cb: () => Promise<void>): number; (title: string, cb: () => void): string } } } } const result = test.each([1])('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); const text: string = result; void text;`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-declare-global-jest-matchers-still-fixes.ts",
			code:         `export {}; declare global { namespace jest { interface Matchers<R> { toBeWithinRange(a: number, b: number): R } } } test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });`,
			wantDiagSize: 1,
			wantHasFix:   true,
		},
		{
			name:         "jest-source-only-worker-global-scope-self-test-overload.ts",
			code:         `export {}; declare global { interface WorkerGlobalScope { test(t: string, cb: () => Promise<void>): number; test(t: string, cb: () => void): string } } const result = self.test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); const text: string = result; void text;`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-worker-global-scope-does-not-block-bare-test.ts",
			code:         `export {}; declare global { interface WorkerGlobalScope { test(t: string, cb: () => Promise<void>): number; test(t: string, cb: () => void): string } } test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });`,
			wantDiagSize: 1,
			wantHasFix:   true,
		},
		{
			name:         "jest-source-only-strict-script-block-function-does-not-block-outer-test.ts",
			code:         `"use strict"; { function test() {} } test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });`,
			wantDiagSize: 1,
			wantHasFix:   true,
		},
		{
			name:         "jest-source-only-strict-script-block-function-still-blocks-inner-test.ts",
			code:         `"use strict"; { function test(t: string, cb: () => void) { cb(); } test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); }`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-dotted-namespace-globalThis-test.ts",
			code:         `import { expect } from '@jest/globals'; declare global { namespace globalThis.test { function only(title: string, cb: () => undefined): void } } globalThis.test.only('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-dotted-namespace-window-test.ts",
			code:         `import { expect } from '@jest/globals'; declare global { namespace window.test { function only(title: string, cb: () => undefined): void } } window.test.only('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-declare-module-jest-types-it-base-overload.ts",
			code:         `import { test, expect } from '@jest/globals'; declare module '@jest/types' { namespace Global { interface ItBase { (title: string, cb: () => Promise<void>): number; (title: string, cb: () => void): string } } } const result = test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); const text: string = result; void text;`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-declare-module-jest-types-failing-overload.ts",
			code:         `import { test, expect } from '@jest/globals'; declare module '@jest/types' { namespace Global { interface Failing<T> { (title: string, cb: () => Promise<void>): number; (title: string, cb: () => void): string } } } const result = test.failing('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); const text: string = result; void text;`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-declare-module-jest-types-failing-does-not-block-ordinary-test.ts",
			code:         `import { test, expect } from '@jest/globals'; declare module '@jest/types' { namespace Global { interface Failing<T> { (title: string, cb: () => Promise<void>): number; (title: string, cb: () => void): string } } } test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });`,
			wantDiagSize: 1,
			wantHasFix:   true,
		},
		{
			name:         "jest-source-only-declare-module-jest-types-concurrent-base-does-not-block-ordinary-test.ts",
			code:         `import { test, expect } from '@jest/globals'; declare module '@jest/types' { namespace Global { interface ItConcurrentBase { (title: string, cb: () => undefined): void } } } test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });`,
			wantDiagSize: 1,
			wantHasFix:   true,
		},
		{
			name:         "jest-source-only-declare-module-jest-types-concurrent-base-blocks-concurrent-test.ts",
			code:         `import { test, expect } from '@jest/globals'; declare module '@jest/types' { namespace Global { interface ItConcurrentBase { (title: string, cb: () => undefined): void } } } test.concurrent('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-declare-module-jest-types-global-additions-extends-local-env.ts",
			code:         `import { test, expect } from '@jest/globals'; interface LocalEnv { readonly fixtureBaseUrl: string } declare module '@jest/types' { namespace Global { interface GlobalAdditions extends LocalEnv {} } } test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });`,
			wantDiagSize: 1,
			wantHasFix:   true,
		},
		{
			name:         "jest-source-only-declare-global-import-equals-shadows-local-base.ts",
			code:         `import { expect } from '@jest/globals'; interface Hooks { readonly label?: string } declare namespace Harness { interface Browser { test(name: string, cb: () => Promise<void>): number; test(name: string, cb: () => void): string } } declare global { export import Hooks = Harness.Browser; interface Window extends Hooks {} } const id: string = window.test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); void id;`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-exported-interface-base-stays-guarded.ts",
			code:         `import { expect } from '@jest/globals'; export interface Hooks { readonly label?: string } declare global { interface Window extends Hooks {} } const id: string = window.test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); void id;`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-export-type-interface-base-stays-guarded.ts",
			code:         `import { expect } from '@jest/globals'; interface Hooks { readonly label?: string } export type { Hooks }; declare global { interface Window extends Hooks {} } const id: string = window.test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); void id;`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-export-type-aliased-local-interface-base-stays-guarded.ts",
			code:         `import { expect } from '@jest/globals'; interface Hooks { readonly label?: string } export type { Hooks as ExternalHooks }; declare global { interface Window extends Hooks {} } const id: string = window.test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); void id;`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-private-interface-same-named-const-global-additions.ts",
			code:         `import { test, expect } from '@jest/globals'; interface TestEnvironmentExtras { readonly fixtureBaseUrl: string } const TestEnvironmentExtras = { fixtureBaseUrl: 'http://localhost' }; declare module '@jest/types' { namespace Global { interface GlobalAdditions extends TestEnvironmentExtras {} } } test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });`,
			wantDiagSize: 1,
			wantHasFix:   true,
		},
		{
			name:         "jest-source-only-private-interface-reexport-from-remote-global-additions.ts",
			code:         `import { test, expect } from '@jest/globals'; interface TestEnvironmentExtras { readonly fixtureBaseUrl: string } export type { TestEnvironmentExtras as ExternalExtras } from './remote.js'; declare module '@jest/types' { namespace Global { interface GlobalAdditions extends TestEnvironmentExtras {} } } test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });`,
			wantDiagSize: 1,
			wantHasFix:   true,
		},
		{
			name:         "jest-source-only-private-interface-same-named-const-window.ts",
			code:         `import { expect } from '@jest/globals'; interface TestEnvironmentExtras { readonly fixtureBaseUrl: string } const TestEnvironmentExtras = { fixtureBaseUrl: 'http://localhost' }; declare global { interface Window extends TestEnvironmentExtras {} } window.test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });`,
			wantDiagSize: 1,
			wantHasFix:   true,
		},
		{
			name:         "jest-source-only-local-export-alias-target-does-not-disqualify-private-interface.ts",
			code:         `import { expect } from '@jest/globals'; interface PrivateEnv { readonly fixtureBaseUrl: string } interface Other { readonly id: number } export type { Other as PrivateEnv }; declare global { interface Window extends PrivateEnv {} } window.test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });`,
			wantDiagSize: 1,
			wantHasFix:   true,
		},
		{
			name:         "jest-source-only-export-import-merged-namespace-interface-stays-guarded.ts",
			code:         `import { expect } from '@jest/globals'; interface Hooks {} namespace Hooks { export type Version = 1 } export import PublicHooks = Hooks; declare module './case.test.js' { interface PublicHooks { test(name: string, cb: () => Promise<void>): number; test(name: string, cb: () => void): string } } declare global { interface Window extends Hooks {} } const id: string = window.test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); void id;`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-declare-global-function-selects-global-interface.ts",
			code:         `import { expect } from '@jest/globals'; interface BrowserHarness { readonly label?: string } declare global { function BrowserHarness(): void; interface Window extends BrowserHarness {} } const id: string = window.test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); void id;`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-declare-global-namespace-selects-global-interface.ts",
			code:         `import { expect } from '@jest/globals'; interface BrowserHarness { readonly label?: string } declare global { namespace BrowserHarness { export const version: number } interface Window extends BrowserHarness {} } const id: string = window.test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); void id;`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-declare-global-var-selects-global-interface.ts",
			code:         `import { expect } from '@jest/globals'; interface BrowserHarness { readonly label?: string } declare global { var BrowserHarness: number; interface Window extends BrowserHarness {} } const id: string = window.test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); void id;`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-unrelated-namespace-const-keeps-private-interface-window.ts",
			code:         `import { expect } from '@jest/globals'; namespace Other { export const Fixtures = 1 } interface Fixtures { readonly port: number } declare global { interface Window extends Fixtures {} } window.test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });`,
			wantDiagSize: 1,
			wantHasFix:   true,
		},
		{
			name:         "jest-source-only-unrelated-namespace-const-keeps-private-interface-jest-types.ts",
			code:         `import { test, expect } from '@jest/globals'; namespace Other { export const Fixtures = 1 } interface Fixtures { readonly port: number } declare module '@jest/types' { namespace Global { interface GlobalAdditions extends Fixtures {} } } test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });`,
			wantDiagSize: 1,
			wantHasFix:   true,
		},
		{
			name:         "jest-source-only-enclosing-jest-types-var-shadows-private-interface.ts",
			code:         `import { test, expect } from '@jest/globals'; interface Fixtures { readonly port: number } declare module '@jest/types' { namespace Global { var Fixtures: number; interface GlobalAdditions extends Fixtures {} } } test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-aliased-declare-module-shadows-private-interface.ts",
			code:         `import { test, expect } from '@jest/globals'; interface Fixtures { readonly port: number } declare module '@jest/types' { namespace Global { interface GlobalAdditions extends Fixtures {} } } declare module '@project/jest-types' { namespace Global { interface Fixtures { test(title: string, cb: () => Promise<void>): number; test(title: string, cb: () => void): string } } } const id: string = test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); void id;`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-sibling-namespace-interface-shadows-private-interface.ts",
			code:         `import { test, expect } from '@jest/globals'; interface Fixtures { readonly port: number } declare module '@jest/types' { namespace Global { interface GlobalAdditions extends Fixtures {} } namespace Tools { interface Fixtures { readonly toolName: string } } } const id: string = test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); void id;`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-same-specifier-sibling-data-only-interface-shadows-private-interface.ts",
			code:         `import { expect, test } from '@jest/globals'; interface Fixtures { port: number } declare module '@jest/types' { namespace Global { interface GlobalAdditions extends Fixtures {} } } declare module '@jest/types' { namespace Tools { interface Fixtures { readonly note?: string } } } const id: string = test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); void id;`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-sibling-namespace-other-name-keeps-private-interface.ts",
			code:         `import { test, expect } from '@jest/globals'; interface Fixtures { readonly port: number } declare module '@jest/types' { namespace Global { interface GlobalAdditions extends Fixtures {} } namespace Tools { interface Other { readonly toolName: string } } } test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });`,
			wantDiagSize: 1,
			wantHasFix:   true,
		},
		{
			name:         "jest-source-only-reexported-namespace-augmentation-shadows-private-interface.ts",
			code:         `import { expect, test } from '@jest/globals'; export { Global as Tools } from '@jest/types'; interface Fixtures { readonly port: number } declare module '@jest/types' { namespace Global { interface GlobalAdditions extends Fixtures {} } } declare module './case.test.js' { namespace Tools { interface Fixtures { test(n: string, cb: () => Promise<void>): number; test(n: string, cb: () => void): string } } } const id: string = test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); void id;`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-same-specifier-sibling-namespace-test-overload-shadows-private-interface.ts",
			code:         `import { expect, test } from '@jest/globals'; interface Fixtures { readonly port: number } declare module '@jest/types' { namespace Global { interface GlobalAdditions extends Fixtures {} } } declare module '@jest/types' { namespace Tools { interface Fixtures { test(n: string, cb: () => Promise<void>): number; test(n: string, cb: () => void): string } } } const id: string = test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); void id;`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-other-module-value-keeps-private-interface.ts",
			code:         `import { expect, test } from '@jest/globals'; interface Fixtures { readonly port: number } declare module '@jest/types' { namespace Global { interface GlobalAdditions extends Fixtures {} } } declare module '@app/settings' { namespace Tools { const Fixtures: number } } test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });`,
			wantDiagSize: 1,
			wantHasFix:   true,
		},
		{
			name:         "jest-source-only-reexported-namespace-data-only-augmentation-shadows-private-interface.ts",
			code:         `import { expect, test } from '@jest/globals'; export { Global as Tools } from '@jest/types'; interface Fixtures { port: number } declare module '@jest/types' { namespace Global { interface GlobalAdditions extends Fixtures {} } } declare module './case.test.js' { namespace Tools { interface Fixtures { readonly note?: string } } } const id: string = test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); void id;`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-sibling-namespace-type-alias-shadows-private-interface.ts",
			code:         `import { expect, test } from '@jest/globals'; interface Fixtures { readonly port: number } declare module '@jest/types' { namespace Global { interface GlobalAdditions extends Fixtures {} } namespace Tools { type Fixtures = { readonly toolName: string } } } const id: string = test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); void id;`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-sibling-namespace-risky-type-alias-shadows-private-interface.ts",
			code:         `import { expect, test } from '@jest/globals'; interface Fixtures { readonly port: number } declare module '@jest/types' { namespace Global { interface GlobalAdditions extends Fixtures {} } namespace Tools { type Fixtures = { test(n: string, cb: () => Promise<void>): number; test(n: string, cb: () => void): string } } } const id: string = test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); void id;`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-sibling-namespace-empty-export-keeps-private-interface.ts",
			code:         `import { expect, test } from '@jest/globals'; interface Fixtures { readonly port: number } declare module '@jest/types' { namespace Global { interface GlobalAdditions extends Fixtures {} } namespace Tools { interface Other { readonly toolName: string }; export {} } } test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });`,
			wantDiagSize: 1,
			wantHasFix:   true,
		},
		{
			name:         "jest-source-only-sibling-namespace-primitive-type-alias-shadows-private-interface.ts",
			code:         `import { expect, test } from '@jest/globals'; interface Fixtures { readonly port: number } declare module '@jest/types' { namespace Global { interface GlobalAdditions extends Fixtures {} } namespace Tools { type Fixtures = string } } const id: string = test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); void id;`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-script-ambient-module-nested-global-jest-it.ts",
			code:         `declare module 'some-pkg' { global { namespace jest { interface It { (title: string, cb: () => Promise<void>): number; (title: string, cb: () => void): string } } } } const result = test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); const text: string = result; void text;`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-event-target-window-test-overload.ts",
			code:         `export {}; declare global { interface EventTarget { test(t: string, cb: () => Promise<void>): number; test(t: string, cb: () => void): string } } const result = window.test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); const text: string = result; void text;`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-event-target-self-test-overload.ts",
			code:         `export {}; declare global { interface EventTarget { test(t: string, cb: () => Promise<void>): number; test(t: string, cb: () => void): string } } const result = self.test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); const text: string = result; void text;`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "jest-source-only-event-target-does-not-block-bare-test.ts",
			code:         `export {}; declare global { interface EventTarget { test(t: string, cb: () => Promise<void>): number; test(t: string, cb: () => void): string } } test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });`,
			wantDiagSize: 1,
			wantHasFix:   true,
		},
		{
			name:         "jest-source-only-nodejs-require-unrelated-literal-direct-require-still-fixes.ts",
			code:         `declare global { namespace NodeJS { interface Require { (id: './settings.json'): { debug: boolean } } } } const { test, expect } = require('@jest/globals'); test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });`,
			wantDiagSize: 1,
			wantHasFix:   true,
		},
		{
			name:         "jest-source-only-nodejs-require-unrelated-literal-create-require-still-fixes.ts",
			code:         `import { createRequire } from 'node:module'; declare global { namespace NodeJS { interface Require { (id: './settings.json'): { debug: boolean } } } } const require = createRequire(import.meta.url); const { test, expect } = require('@jest/globals'); test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });`,
			wantDiagSize: 1,
			wantHasFix:   true,
		},
		{
			name:         "jest-source-only-declare-global-jest-each-does-not-block-ordinary-test.ts",
			code:         `export {}; declare global { namespace jest { interface Each { (cases: readonly number[]): { (title: string, cb: () => Promise<void>): number; (title: string, cb: () => void): string } } } } test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });`,
			wantDiagSize: 1,
			wantHasFix:   true,
		},
		{
			name:         "jest-source-only-promise-index-signature-then-number-still-fixes.ts",
			code:         "import { expect } from '@jest/globals'; declare global { interface Promise<T> { [key: `then${number}`]: { (cb: () => Promise<void>): number; (cb: () => void): string } } } Promise.resolve(1).then(() => { expect(Promise.resolve(7)).resolves.toBe(7); });",
			wantDiagSize: 1,
			wantHasFix:   true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fileName := tspath.ResolvePath(root.Dir, tc.name)
			fs := utils.NewOverlayVFS(root.FS, map[string]string{fileName: tc.code})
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
							return valid_expect.ValidExpectRule.Run(ctx, tc.options)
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
					Demand: rule.EditDemandAutofix,
					Report: func(d rule.RuleDiagnostic) {
						diagnostics = append(diagnostics, d)
					},
				},
			}); err != nil {
				t.Fatalf("RunLinter: %v", err)
			}
			if len(diagnostics) != tc.wantDiagSize {
				t.Fatalf("%s reported %d diagnostics; want %d", tc.name, len(diagnostics), tc.wantDiagSize)
			}
			gotHasFix := false
			for _, d := range diagnostics {
				if len(d.Fixes()) > 0 {
					gotHasFix = true
					break
				}
			}
			if gotHasFix != tc.wantHasFix {
				t.Fatalf("%s hasFix = %v; want %v", tc.name, gotHasFix, tc.wantHasFix)
			}
			if tc.wantOutput != "" {
				output, _, applied := linter.ApplyRuleFixes(tc.code, diagnostics)
				if !applied || output != tc.wantOutput {
					t.Fatalf("%s output = %q; want %q", tc.name, output, tc.wantOutput)
				}
			}
		})
	}
}

func TestJestValidExpectLinearScaling(t *testing.T) {
	var mergedPromise strings.Builder
	for i := range 4000 {
		fmt.Fprintf(&mergedPromise, "interface Promise<T> { readonly p%d?: number; }\n", i)
	}
	for i := range 4000 {
		fmt.Fprintf(&mergedPromise, "test('m%d', (): Promise<void> => { expect(Promise.resolve(%d)).resolves.toBe(%d); return Promise.resolve(); });\n", i, i, i)
	}

	var wideUnion strings.Builder
	wideUnion.WriteString("type Status = ")
	for i := range 1024 {
		if i > 0 {
			wideUnion.WriteString(" | ")
		}
		fmt.Fprintf(&wideUnion, "'s%d'", i)
	}
	wideUnion.WriteString(";\n")
	for i := range 1024 {
		fmt.Fprintf(&wideUnion, "test('u%d', (): Promise<Status> => { expect(Promise.resolve(%d)).resolves.toBe(%d); return Promise.resolve('s%d' as Status); });\n", i, i, i, i)
	}

	var sharedOverloads strings.Builder
	sharedOverloads.WriteString("interface Ready {\n")
	for i := range 1024 {
		fmt.Fprintf(&sharedOverloads, "  finally(cb: () => Promise<number>, tag: 'k%d'): Promise<string>;\n", i)
	}
	sharedOverloads.WriteString("  finally(cb: () => void | object): Promise<'ready'>;\n}\n")
	sharedOverloads.WriteString("const Native: { resolve(v: number): Ready } = Promise;\n")
	for i := range 1024 {
		fmt.Fprintf(&sharedOverloads, "test('o%d', async () => { await Native.resolve(%d).finally(() => { expect(Promise.resolve(%d)).resolves.toBe(%d); }); });\n", i, i, i, i)
	}

	var literalOverloads strings.Builder
	literalOverloads.WriteString("interface ReadyLit {\n")
	for i := range 1024 {
		fmt.Fprintf(&literalOverloads, "  then(tag: 'k%d', cb: () => Promise<void>): Promise<string>;\n", i)
	}
	literalOverloads.WriteString("  then(tag: string, cb: () => void | object): Promise<'ready'>;\n}\n")
	literalOverloads.WriteString("const NativeLit: { resolve(v: number): ReadyLit } = Promise;\n")
	for i := range 1024 {
		fmt.Fprintf(&literalOverloads, "test('l%d', async () => { await NativeLit.resolve(%d).then('audit', () => { expect(Promise.resolve(%d)).resolves.toBe(%d); }); });\n", i, i, i, i)
	}

	var multiColLiteralOverloads strings.Builder
	for i := range 1024 {
		fmt.Fprintf(&multiColLiteralOverloads, "declare function test(fixed: 'x', cb: () => Promise<void>, tag: 'k%d'): string;\n", i)
	}
	multiColLiteralOverloads.WriteString("declare function test(fixed: string, cb: () => void | object, tag: string): 'ready';\n")
	for i := range 1024 {
		fmt.Fprintf(&multiColLiteralOverloads, "test('x', () => { expect(Promise.resolve(%d)).resolves.toBe(%d); }, 'audit');\n", i, i)
	}

	var enumFallbackOverloads strings.Builder
	enumFallbackOverloads.WriteString("enum E {\n")
	for i := range 512 {
		fmt.Fprintf(&enumFallbackOverloads, "  E%d = %d,\n", i, i)
	}
	enumFallbackOverloads.WriteString("}\ninterface ReadyEnum {\n")
	for i := range 512 {
		fmt.Fprintf(&enumFallbackOverloads, "  then(tag: E.E%d, cb: () => Promise<void>): Promise<string>;\n", i)
	}
	enumFallbackOverloads.WriteString("  then(tag: number, cb: () => void | object): Promise<'ready'>;\n}\n")
	enumFallbackOverloads.WriteString("const NativeEnum: { resolve(v: number): ReadyEnum } = Promise;\n")
	for i := range 512 {
		fmt.Fprintf(&enumFallbackOverloads, "test('e%d', async () => { await NativeEnum.resolve(%d).then(999, () => { expect(Promise.resolve(%d)).resolves.toBe(%d); }); });\n", i, i, i, i)
	}

	var distinctTitleOverloads strings.Builder
	for i := range 1024 {
		fmt.Fprintf(&distinctTitleOverloads, "declare function test(title: 't%d', cb: () => Promise<void>): string;\n", i)
		fmt.Fprintf(&distinctTitleOverloads, "declare function test(title: 't%d', cb: () => void | object): 't%d';\n", i, i)
	}
	for i := range 1024 {
		fmt.Fprintf(&distinctTitleOverloads, "test('t%d', () => { expect(Promise.resolve(%d)).resolves.toBe(%d); });\n", i, i, i)
	}

	var sharedUnionOverloads strings.Builder
	sharedUnionOverloads.WriteString("type Labels = ")
	for i := range 1024 {
		if i > 0 {
			sharedUnionOverloads.WriteString(" | ")
		}
		fmt.Fprintf(&sharedUnionOverloads, "'case%d'", i)
	}
	sharedUnionOverloads.WriteString(";\n")
	for i := range 1024 {
		fmt.Fprintf(&sharedUnionOverloads, "declare function test(title: Labels, cb: () => Promise<void>): 'r%d';\n", i)
	}
	sharedUnionOverloads.WriteString("declare function test(title: Labels, cb: () => void | object): 'fallback';\n")
	for i := range 128 {
		fmt.Fprintf(&sharedUnionOverloads, "test('case%d', () => { expect(Promise.resolve(%d)).resolves.toBe(%d); });\n", i, i, i)
	}

	var distinctWideUnionOverloads strings.Builder
	distinctWideUnionOverloads.WriteString("type BaseLabels = ")
	for i := range 256 {
		if i > 0 {
			distinctWideUnionOverloads.WriteString(" | ")
		}
		fmt.Fprintf(&distinctWideUnionOverloads, "'base%d'", i)
	}
	distinctWideUnionOverloads.WriteString(";\n")
	for i := range 256 {
		fmt.Fprintf(&distinctWideUnionOverloads, "declare function test(title: BaseLabels | 'extra%d', cb: () => Promise<void>): 'r%d';\n", i, i)
	}
	distinctWideUnionOverloads.WriteString("declare function test(title: BaseLabels, cb: () => void | object): 'fallback';\n")
	for i := range 256 {
		fmt.Fprintf(&distinctWideUnionOverloads, "test('base%d', () => { expect(Promise.resolve(%d)).resolves.toBe(%d); });\n", i, i, i)
	}

	var overloadedEnclosingFn strings.Builder
	overloadedEnclosingFn.WriteString("interface OverloadedRunner {\n")
	for i := range 2048 {
		fmt.Fprintf(&overloadedEnclosingFn, "  (tag: 'k%d'): void;\n", i)
	}
	overloadedEnclosingFn.WriteString("  (): void;\n}\nconst run: OverloadedRunner = () => {\n")
	for i := range 2048 {
		fmt.Fprintf(&overloadedEnclosingFn, "  Promise.resolve(%d).then(v => { expect(Promise.resolve(v)).resolves.toBe(%d); });\n", i, i)
	}
	overloadedEnclosingFn.WriteString("};\nvoid run;\n")

	var sharedGenericOverloads strings.Builder
	sharedGenericOverloads.WriteString("interface SharedGenericRunner {\n")
	for i := range 1024 {
		fmt.Fprintf(&sharedGenericOverloads, "  <T%d>(tag: 'k%d', v: T%d): void;\n", i, i, i)
	}
	sharedGenericOverloads.WriteString("  (): void;\n}\n")
	for i := range 1024 {
		fmt.Fprintf(&sharedGenericOverloads, "const fn%d: SharedGenericRunner = () => { Promise.resolve(%d).then(v => { expect(Promise.resolve(v)).resolves.toBe(%d); }); };\nvoid fn%d;\n", i, i, i, i)
	}

	helper := rule_tester.NewProgramHelper(fixtures.GetRootDir())
	for _, tc := range []struct {
		name         string
		code         string
		wantDiagSize int
		wantFix      bool
	}{
		{name: "jest-merged-promise-augmentations", code: mergedPromise.String(), wantDiagSize: 4000, wantFix: true},
		{name: "jest-shared-wide-union", code: wideUnion.String(), wantDiagSize: 1024, wantFix: true},
		{name: "jest-shared-overloads-1024x1024", code: sharedOverloads.String(), wantDiagSize: 1024, wantFix: true},
		{name: "jest-literal-overloads-1024x1024", code: literalOverloads.String(), wantDiagSize: 1024, wantFix: true},
		{name: "jest-multi-column-literal-overloads-1024x1024", code: multiColLiteralOverloads.String(), wantDiagSize: 1024, wantFix: true},
		{name: "jest-enum-fallback-overloads-512x512", code: enumFallbackOverloads.String(), wantDiagSize: 512, wantFix: false},
		{name: "jest-distinct-overload-titles-1024x2048", code: distinctTitleOverloads.String(), wantDiagSize: 1024, wantFix: false},
		{name: "jest-shared-union-overloads-1024x1024", code: sharedUnionOverloads.String(), wantDiagSize: 128, wantFix: false},
		{name: "jest-distinct-wide-union-overloads-256x256", code: distinctWideUnionOverloads.String(), wantDiagSize: 256, wantFix: false},
		{name: "jest-overloaded-enclosing-fn-2048x2048", code: overloadedEnclosingFn.String(), wantDiagSize: 2048, wantFix: true},
		{name: "jest-shared-generic-overloads-1024x1024", code: sharedGenericOverloads.String(), wantDiagSize: 1024, wantFix: true},
	} {
		program, sourceFile, err := helper.CreateTestProgram(tc.code, tc.name+".ts", "tsconfig.json")
		if err != nil {
			t.Fatalf("%s: CreateTestProgram: %v", tc.name, err)
		}
		var diagnostics []rule.RuleDiagnostic
		start := time.Now()
		linter.LintSingleFile(linter.LintSingleFileOptions{
			Program:     lintprogram.NewFromCompiler(program),
			File:        sourceFile.FileName(),
			HasTypeInfo: true,
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name:     valid_expect.ValidExpectRule.Name,
					Severity: rule.SeverityError,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						return valid_expect.ValidExpectRule.Run(ctx, nil)
					},
				}}
			},
			Consumer: rule.DiagnosticConsumer{
				Demand: rule.EditDemandAutofix,
				Report: func(d rule.RuleDiagnostic) {
					diagnostics = append(diagnostics, d)
				},
			},
		})
		if elapsed := time.Since(start); elapsed > 10*time.Second {
			t.Fatalf("%s took %v; expected linear-time execution", tc.name, elapsed)
		}
		if len(diagnostics) != tc.wantDiagSize {
			t.Fatalf("%s reported %d diagnostics; want %d", tc.name, len(diagnostics), tc.wantDiagSize)
		}
		if tc.wantFix {
			for i, d := range diagnostics {
				if len(d.Fixes()) == 0 {
					t.Fatalf("%s diagnostic %d had no fix; expected autofix", tc.name, i)
				}
			}
		}
	}

	// Source-only scaling: 2,048 same-file ambient `test` overloads and 2,048
	// calls must classify the symbol once rather than rescanning all overloads
	// on every call.
	var sourceOnlyAmbientOverloads strings.Builder
	sourceOnlyAmbientOverloads.WriteString("import { expect } from '@jest/globals';\n")
	for i := range 2048 {
		fmt.Fprintf(&sourceOnlyAmbientOverloads, "declare function test(title: 'k%d', cb: () => void): void;\n", i)
	}
	for i := range 2048 {
		fmt.Fprintf(&sourceOnlyAmbientOverloads, "test('k%d', () => { expect(Promise.resolve(%d)).resolves.toBe(%d); });\n", i, i, i)
	}
	root := fixtures.GetRootDir()
	scalingFile := tspath.ResolvePath(root.Dir, "jest-source-only-ambient-overloads-2048x2048.ts")
	scalingFS := utils.NewOverlayVFS(root.FS, map[string]string{scalingFile: sourceOnlyAmbientOverloads.String()})
	scalingHost := utils.CreateCompilerHost(root.Dir, scalingFS)
	sourceProgram, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		RootFileNames:   []string{scalingFile},
		Host:            scalingHost,
		CompilerOptions: &core.CompilerOptions{Module: core.ModuleKindESNext},
		SingleThreaded:  true,
	})
	if err != nil {
		t.Fatalf("source-only scaling NewFromRoots: %v", err)
	}
	lintPlan, err := linter.PrepareLintPlan(linter.PrepareLintPlanOptions{
		Programs:         []*lintprogram.Program{sourceProgram},
		TargetsByProgram: [][]string{{scalingFile}},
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
		t.Fatalf("source-only scaling PrepareLintPlan: %v", err)
	}
	var sourceOnlyDiags []rule.RuleDiagnostic
	start := time.Now()
	if _, err := linter.RunLinter(linter.RunLinterOptions{
		SingleThreaded: true,
		LintPlan:       lintPlan,
		Consumer: rule.DiagnosticConsumer{
			Demand: rule.EditDemandAutofix,
			Report: func(d rule.RuleDiagnostic) {
				sourceOnlyDiags = append(sourceOnlyDiags, d)
			},
		},
	}); err != nil {
		t.Fatalf("source-only scaling RunLinter: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("jest-source-only-ambient-overloads-2048x2048 took %v; expected linear-time execution", elapsed)
	}
	if len(sourceOnlyDiags) != 2048 {
		t.Fatalf("jest-source-only-ambient-overloads-2048x2048 reported %d diagnostics; want 2048", len(sourceOnlyDiags))
	}
	for i, d := range sourceOnlyDiags {
		if len(d.Fixes()) != 0 {
			t.Fatalf("jest-source-only-ambient-overloads-2048x2048 diagnostic %d unexpectedly had a fix", i)
		}
	}

	// Source-only scaling: 2,048 ambient `require` overloads and 2,048
	// `require('@jest/globals').test(...)` calls must also scale linearly.
	var sourceOnlyRequireOverloads strings.Builder
	sourceOnlyRequireOverloads.WriteString("import { expect } from '@jest/globals';\n")
	for i := range 2048 {
		fmt.Fprintf(&sourceOnlyRequireOverloads, "declare function require(id: 'm%d'): { test(t: string, cb: () => void): void };\n", i)
	}
	for i := range 2048 {
		fmt.Fprintf(&sourceOnlyRequireOverloads, "require('@jest/globals').test('k%d', () => { expect(Promise.resolve(%d)).resolves.toBe(%d); });\n", i, i, i)
	}
	reqScalingFile := tspath.ResolvePath(root.Dir, "jest-source-only-ambient-require-overloads-2048x2048.ts")
	reqScalingFS := utils.NewOverlayVFS(root.FS, map[string]string{reqScalingFile: sourceOnlyRequireOverloads.String()})
	reqScalingHost := utils.CreateCompilerHost(root.Dir, reqScalingFS)
	reqSourceProgram, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		RootFileNames:   []string{reqScalingFile},
		Host:            reqScalingHost,
		CompilerOptions: &core.CompilerOptions{Module: core.ModuleKindESNext},
		SingleThreaded:  true,
	})
	if err != nil {
		t.Fatalf("source-only require scaling NewFromRoots: %v", err)
	}
	reqLintPlan, err := linter.PrepareLintPlan(linter.PrepareLintPlanOptions{
		Programs:         []*lintprogram.Program{reqSourceProgram},
		TargetsByProgram: [][]string{{reqScalingFile}},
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
		t.Fatalf("source-only require scaling PrepareLintPlan: %v", err)
	}
	var reqSourceOnlyDiags []rule.RuleDiagnostic
	reqStart := time.Now()
	if _, err := linter.RunLinter(linter.RunLinterOptions{
		SingleThreaded: true,
		LintPlan:       reqLintPlan,
		Consumer: rule.DiagnosticConsumer{
			Demand: rule.EditDemandAutofix,
			Report: func(d rule.RuleDiagnostic) {
				reqSourceOnlyDiags = append(reqSourceOnlyDiags, d)
			},
		},
	}); err != nil {
		t.Fatalf("source-only require scaling RunLinter: %v", err)
	}
	if elapsed := time.Since(reqStart); elapsed > 2*time.Second {
		t.Fatalf("jest-source-only-ambient-require-overloads-2048x2048 took %v; expected linear-time execution", elapsed)
	}
	if len(reqSourceOnlyDiags) != 2048 {
		t.Fatalf("jest-source-only-ambient-require-overloads-2048x2048 reported %d diagnostics; want 2048", len(reqSourceOnlyDiags))
	}
	for i, d := range reqSourceOnlyDiags {
		if len(d.Fixes()) != 0 {
			t.Fatalf("jest-source-only-ambient-require-overloads-2048x2048 diagnostic %d unexpectedly had a fix", i)
		}
	}

	// Source-only scaling: 64 `NodeJS.Require` overloads with 10 adjacent template
	// placeholders (9 wildcards + final `${number}`) must complete in a few
	// milliseconds via DP memoization; without memoization this workload explores
	// tens of millions of backtracking splits and blows past the 200ms bound.
	var templateOverloads strings.Builder
	templateOverloads.WriteString("import { createRequire } from 'node:module';\n")
	templateOverloads.WriteString("type AssetPrefix = string;\n")
	templateOverloads.WriteString("declare global {\n  namespace NodeJS {\n    interface Require {\n")
	for i := range 64 {
		fmt.Fprintf(&templateOverloads, "      (id: `${AssetPrefix}${string}${string}${string}${string}${string}${string}${string}${string}${number}`): { v: %d };\n", i)
	}
	templateOverloads.WriteString("    }\n  }\n}\n")
	templateOverloads.WriteString("const require = createRequire(import.meta.url);\n")
	templateOverloads.WriteString("const { test, expect } = require('@jest/globals');\n")
	templateOverloads.WriteString("test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });\n")
	tplScalingFile := tspath.ResolvePath(root.Dir, "jest-source-only-adjacent-template-placeholders.ts")
	tplScalingFS := utils.NewOverlayVFS(root.FS, map[string]string{tplScalingFile: templateOverloads.String()})
	tplScalingHost := utils.CreateCompilerHost(root.Dir, tplScalingFS)
	tplSourceProgram, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		RootFileNames:   []string{tplScalingFile},
		Host:            tplScalingHost,
		CompilerOptions: &core.CompilerOptions{Module: core.ModuleKindESNext},
		SingleThreaded:  true,
	})
	if err != nil {
		t.Fatalf("source-only template scaling NewFromRoots: %v", err)
	}
	tplLintPlan, err := linter.PrepareLintPlan(linter.PrepareLintPlanOptions{
		Programs:         []*lintprogram.Program{tplSourceProgram},
		TargetsByProgram: [][]string{{tplScalingFile}},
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
		t.Fatalf("source-only template scaling PrepareLintPlan: %v", err)
	}
	var tplDiags []rule.RuleDiagnostic
	tplStart := time.Now()
	if _, err := linter.RunLinter(linter.RunLinterOptions{
		SingleThreaded: true,
		LintPlan:       tplLintPlan,
		Consumer: rule.DiagnosticConsumer{
			Demand: rule.EditDemandAutofix,
			Report: func(d rule.RuleDiagnostic) {
				tplDiags = append(tplDiags, d)
			},
		},
	}); err != nil {
		t.Fatalf("source-only template scaling RunLinter: %v", err)
	}
	if elapsed := time.Since(tplStart); elapsed > 200*time.Millisecond {
		t.Fatalf("jest-source-only-adjacent-template-placeholders took %v; expected memoized scan under 200ms", elapsed)
	}
	if len(tplDiags) != 1 || len(tplDiags[0].Fixes()) == 0 {
		t.Fatalf("jest-source-only-adjacent-template-placeholders got %d diagnostics (fixes=%v); want 1 fixable diagnostic", len(tplDiags), len(tplDiags) > 0 && len(tplDiags[0].Fixes()) > 0)
	}

	// Source-only scaling: 16,384 local base interfaces extended by `Window`
	// must index module-private interfaces once in O(N) rather than rescanning
	// top-level declarations for every base (which visits 2.68e8 statements and
	// blows past the 200ms bound).
	var localBases strings.Builder
	localBases.WriteString("import { expect } from '@jest/globals';\n")
	for i := range 16384 {
		fmt.Fprintf(&localBases, "interface LocalBase%d { readonly f%d?: number }\n", i, i)
	}
	localBases.WriteString("declare global {\n  interface Window extends ")
	for i := range 16384 {
		if i > 0 {
			localBases.WriteString(", ")
		}
		fmt.Fprintf(&localBases, "LocalBase%d", i)
	}
	localBases.WriteString(" {}\n}\nwindow.test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });\n")
	basesScalingFile := tspath.ResolvePath(root.Dir, "jest-source-only-window-16384-local-bases.ts")
	basesScalingFS := utils.NewOverlayVFS(root.FS, map[string]string{basesScalingFile: localBases.String()})
	basesScalingHost := utils.CreateCompilerHost(root.Dir, basesScalingFS)
	basesSourceProgram, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		RootFileNames:   []string{basesScalingFile},
		Host:            basesScalingHost,
		CompilerOptions: &core.CompilerOptions{Module: core.ModuleKindESNext},
		SingleThreaded:  true,
	})
	if err != nil {
		t.Fatalf("source-only local bases scaling NewFromRoots: %v", err)
	}
	basesLintPlan, err := linter.PrepareLintPlan(linter.PrepareLintPlanOptions{
		Programs:         []*lintprogram.Program{basesSourceProgram},
		TargetsByProgram: [][]string{{basesScalingFile}},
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
		t.Fatalf("source-only local bases scaling PrepareLintPlan: %v", err)
	}
	var basesDiags []rule.RuleDiagnostic
	basesStart := time.Now()
	if _, err := linter.RunLinter(linter.RunLinterOptions{
		SingleThreaded: true,
		LintPlan:       basesLintPlan,
		Consumer: rule.DiagnosticConsumer{
			Demand: rule.EditDemandAutofix,
			Report: func(d rule.RuleDiagnostic) {
				basesDiags = append(basesDiags, d)
			},
		},
	}); err != nil {
		t.Fatalf("source-only local bases scaling RunLinter: %v", err)
	}
	if elapsed := time.Since(basesStart); elapsed > 200*time.Millisecond {
		t.Fatalf("jest-source-only-window-16384-local-bases took %v; expected single-pass O(N) scan under 200ms", elapsed)
	}
	if len(basesDiags) != 1 || len(basesDiags[0].Fixes()) == 0 {
		t.Fatalf("jest-source-only-window-16384-local-bases got %d diagnostics (fixes=%v); want 1 fixable diagnostic", len(basesDiags), len(basesDiags) > 0 && len(basesDiags[0].Fixes()) > 0)
	}

	// Source-only scaling: a generic interface with 16,384 type parameters
	// extending 16,384 instantiations of `Marker<Id>` (which itself carries
	// members) must build its type-parameter set once and visit `Marker` once in
	// O(N) rather than scanning all type parameters or members per base.
	var genericBases strings.Builder
	genericBases.WriteString("import { expect } from '@jest/globals';\n")
	genericBases.WriteString("interface Marker<Id> { readonly id?: Id }\n")
	genericBases.WriteString("interface GenericHost<")
	for i := range 16384 {
		if i > 0 {
			genericBases.WriteString(", ")
		}
		fmt.Fprintf(&genericBases, "T%d = %d", i, i)
	}
	genericBases.WriteString("> extends ")
	for i := range 16384 {
		if i > 0 {
			genericBases.WriteString(", ")
		}
		fmt.Fprintf(&genericBases, "Marker<T%d>", i)
	}
	genericBases.WriteString(" {}\ndeclare global {\n  interface Window extends GenericHost {}\n}\nwindow.test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });\n")
	genericScalingFile := tspath.ResolvePath(root.Dir, "jest-source-only-window-generic-bases-16384x16384.ts")
	genericScalingFS := utils.NewOverlayVFS(root.FS, map[string]string{genericScalingFile: genericBases.String()})
	genericScalingHost := utils.CreateCompilerHost(root.Dir, genericScalingFS)
	genericSourceProgram, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		RootFileNames:   []string{genericScalingFile},
		Host:            genericScalingHost,
		CompilerOptions: &core.CompilerOptions{Module: core.ModuleKindESNext},
		SingleThreaded:  true,
	})
	if err != nil {
		t.Fatalf("source-only generic bases scaling NewFromRoots: %v", err)
	}
	genericLintPlan, err := linter.PrepareLintPlan(linter.PrepareLintPlanOptions{
		Programs:         []*lintprogram.Program{genericSourceProgram},
		TargetsByProgram: [][]string{{genericScalingFile}},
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
		t.Fatalf("source-only generic bases scaling PrepareLintPlan: %v", err)
	}
	var genericDiags []rule.RuleDiagnostic
	genericStart := time.Now()
	if _, err := linter.RunLinter(linter.RunLinterOptions{
		SingleThreaded: true,
		LintPlan:       genericLintPlan,
		Consumer: rule.DiagnosticConsumer{
			Demand: rule.EditDemandAutofix,
			Report: func(d rule.RuleDiagnostic) {
				genericDiags = append(genericDiags, d)
			},
		},
	}); err != nil {
		t.Fatalf("source-only generic bases scaling RunLinter: %v", err)
	}
	if elapsed := time.Since(genericStart); elapsed > 200*time.Millisecond {
		t.Fatalf("jest-source-only-window-generic-bases-16384x16384 took %v; expected O(N) scan under 200ms", elapsed)
	}
	if len(genericDiags) != 1 || len(genericDiags[0].Fixes()) == 0 {
		t.Fatalf("jest-source-only-window-generic-bases-16384x16384 got %d diagnostics (fixes=%v); want 1 fixable diagnostic", len(genericDiags), len(genericDiags) > 0 && len(genericDiags[0].Fixes()) > 0)
	}

	// Typed scaling: 512 registrations capturing results from two overloads
	// whose anonymous object properties carry 64 KiB of leading line comments
	// must cache `@internal`/`@deprecated` scans per declaration rather than
	// rescanning comments on every call.
	var commentedOverloads strings.Builder
	commentBlock := strings.Repeat("// documentation line for receipt value property\n", 1400)
	commentedOverloads.WriteString("declare function test(title: string, cb: () => Promise<void>): {\n")
	commentedOverloads.WriteString(commentBlock)
	commentedOverloads.WriteString("  value: number;\n};\n")
	commentedOverloads.WriteString("declare function test(title: string, cb: () => void): {\n")
	commentedOverloads.WriteString(commentBlock)
	commentedOverloads.WriteString("  value: number;\n};\n")
	for i := range 512 {
		fmt.Fprintf(&commentedOverloads, "const r%d = test('c%d', () => { expect(Promise.resolve(%d)).resolves.toBe(%d); });\nvoid r%d;\n", i, i, i, i, i)
	}
	commentProgram, commentFile, err := helper.CreateTestProgram(commentedOverloads.String(), "jest-cached-property-comment-scans.ts", "tsconfig.json")
	if err != nil {
		t.Fatalf("jest-cached-property-comment-scans: CreateTestProgram: %v", err)
	}
	var commentDiags []rule.RuleDiagnostic
	commentStart := time.Now()
	linter.LintSingleFile(linter.LintSingleFileOptions{
		Program:     lintprogram.NewFromCompiler(commentProgram),
		File:        commentFile.FileName(),
		HasTypeInfo: true,
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:     valid_expect.ValidExpectRule.Name,
				Severity: rule.SeverityError,
				Run: func(ctx rule.RuleContext) rule.RuleListeners {
					return valid_expect.ValidExpectRule.Run(ctx, nil)
				},
			}}
		},
		Consumer: rule.DiagnosticConsumer{
			Demand: rule.EditDemandAutofix,
			Report: func(d rule.RuleDiagnostic) {
				commentDiags = append(commentDiags, d)
			},
		},
	})
	if elapsed := time.Since(commentStart); elapsed > 250*time.Millisecond {
		t.Fatalf("jest-cached-property-comment-scans took %v; expected cached per-declaration scan under 250ms", elapsed)
	}
	if len(commentDiags) != 512 {
		t.Fatalf("jest-cached-property-comment-scans reported %d diagnostics; want 512", len(commentDiags))
	}
	for i, d := range commentDiags {
		if len(d.Fixes()) == 0 {
			t.Fatalf("jest-cached-property-comment-scans diagnostic %d had no fix; expected autofix", i)
		}
	}

	// Source-only allocation scaling: a 2,048-level dotted namespace chain
	// (`declare namespace Tree.Level.Level... {}`) must not allocate quadratic
	// scope-key prefixes when indexing module-private interfaces.
	var deepNamespace strings.Builder
	deepNamespace.WriteString("import { expect } from '@jest/globals';\n")
	deepNamespace.WriteString("interface LocalEnv { readonly port: number }\n")
	deepNamespace.WriteString("declare namespace Tree")
	for range 2048 {
		deepNamespace.WriteString(".Level")
	}
	deepNamespace.WriteString(" { export const version: number }\n")
	deepNamespace.WriteString("declare global {\n  interface Window extends LocalEnv {}\n}\n")
	deepNamespace.WriteString("window.test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });\n")
	deepNSFile := tspath.ResolvePath(root.Dir, "jest-source-only-deep-dotted-namespace-2048.ts")
	deepNamespaceFS := utils.NewOverlayVFS(root.FS, map[string]string{deepNSFile: deepNamespace.String()})
	deepNSHost := utils.CreateCompilerHost(root.Dir, deepNamespaceFS)
	deepNSProgram, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		RootFileNames:   []string{deepNSFile},
		Host:            deepNSHost,
		CompilerOptions: &core.CompilerOptions{Module: core.ModuleKindESNext},
		SingleThreaded:  true,
	})
	if err != nil {
		t.Fatalf("deep dotted namespace NewFromRoots: %v", err)
	}
	deepNSPlan, err := linter.PrepareLintPlan(linter.PrepareLintPlanOptions{
		Programs:         []*lintprogram.Program{deepNSProgram},
		TargetsByProgram: [][]string{{deepNSFile}},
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
		t.Fatalf("deep dotted namespace PrepareLintPlan: %v", err)
	}
	var deepNSDiags []rule.RuleDiagnostic
	var memBefore, memAfter runtime.MemStats
	runtime.ReadMemStats(&memBefore)
	deepNSStart := time.Now()
	if _, err := linter.RunLinter(linter.RunLinterOptions{
		SingleThreaded: true,
		LintPlan:       deepNSPlan,
		Consumer: rule.DiagnosticConsumer{
			Demand: rule.EditDemandAutofix,
			Report: func(d rule.RuleDiagnostic) {
				deepNSDiags = append(deepNSDiags, d)
			},
		},
	}); err != nil {
		t.Fatalf("deep dotted namespace RunLinter: %v", err)
	}
	deepNSElapsed := time.Since(deepNSStart)
	runtime.ReadMemStats(&memAfter)
	if deepNSElapsed > 200*time.Millisecond {
		t.Fatalf("jest-source-only-deep-dotted-namespace-2048 took %v; expected linear scan under 200ms", deepNSElapsed)
	}
	if allocBytes := memAfter.TotalAlloc - memBefore.TotalAlloc; allocBytes > 4<<20 {
		t.Fatalf("jest-source-only-deep-dotted-namespace-2048 allocated %d bytes; expected under 4 MiB", allocBytes)
	}
	if len(deepNSDiags) != 1 || len(deepNSDiags[0].Fixes()) == 0 {
		t.Fatalf("jest-source-only-deep-dotted-namespace-2048 got %d diagnostics (fixes=%v); want 1 fixable diagnostic", len(deepNSDiags), len(deepNSDiags) > 0 && len(deepNSDiags[0].Fixes()) > 0)
	}

	// Typed scaling: 1,024 registrations sharing two overloads whose callback
	// listener parameters each have 1,024 call signatures (differing only in
	// `@deprecated` on the final signature) must cache observable type equality
	// per `(a, b, strictEmit)` pair instead of rescanning all 1,024 signatures
	// on every registration.
	var listenerOverloads strings.Builder
	for i := range 1023 {
		fmt.Fprintf(&listenerOverloads, "declare function onAsync(tag: 'k%d'): void;\n", i)
		fmt.Fprintf(&listenerOverloads, "declare function onSync(tag: 'k%d'): void;\n", i)
	}
	listenerOverloads.WriteString("/** @deprecated */\ndeclare function onAsync(tag: 'last'): void;\n")
	listenerOverloads.WriteString("declare function onSync(tag: 'last'): void;\n")
	listenerOverloads.WriteString("declare function test(n: string, cb: (notify: typeof onAsync) => Promise<void>): void;\n")
	listenerOverloads.WriteString("declare function test(n: string, cb: (notify: typeof onSync) => void): void;\n")
	for i := range 1024 {
		fmt.Fprintf(&listenerOverloads, "test('c%d', () => { expect(Promise.resolve(%d)).resolves.toBe(%d); });\n", i, i, i)
	}
	listenerProgram, listenerFile, err := helper.CreateTestProgram(listenerOverloads.String(), "jest-cached-listener-overloads-1024x1024.ts", "tsconfig.json")
	if err != nil {
		t.Fatalf("jest-cached-listener-overloads-1024x1024: CreateTestProgram: %v", err)
	}
	var listenerDiags []rule.RuleDiagnostic
	listenerStart := time.Now()
	linter.LintSingleFile(linter.LintSingleFileOptions{
		Program:     lintprogram.NewFromCompiler(listenerProgram),
		File:        listenerFile.FileName(),
		HasTypeInfo: true,
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:     valid_expect.ValidExpectRule.Name,
				Severity: rule.SeverityError,
				Run: func(ctx rule.RuleContext) rule.RuleListeners {
					return valid_expect.ValidExpectRule.Run(ctx, nil)
				},
			}}
		},
		Consumer: rule.DiagnosticConsumer{
			Demand: rule.EditDemandAutofix,
			Report: func(d rule.RuleDiagnostic) {
				listenerDiags = append(listenerDiags, d)
			},
		},
	})
	if elapsed := time.Since(listenerStart); elapsed > 200*time.Millisecond {
		t.Fatalf("jest-cached-listener-overloads-1024x1024 took %v; expected cached listener comparison under 200ms", elapsed)
	}
	if len(listenerDiags) != 1024 {
		t.Fatalf("jest-cached-listener-overloads-1024x1024 reported %d diagnostics; want 1024", len(listenerDiags))
	}
	for i, d := range listenerDiags {
		if len(d.Fixes()) != 0 {
			t.Fatalf("jest-cached-listener-overloads-1024x1024 diagnostic %d unexpectedly had a fix", i)
		}
	}

	// Typed scaling: 1,024 registrations inside 32 nested generic functions where
	// `test` has 1,024 type parameters and returns a fixed `number`, and each
	// callback already returns `Promise<void>`, must take the fast path
	// (`fnRetType == asyncRet`) without walking enclosing generic scopes.
	var nestedGenericRegs strings.Builder
	nestedGenericRegs.WriteString("declare function test<R")
	for i := 1; i < 1024; i++ {
		fmt.Fprintf(&nestedGenericRegs, ", T%d = %d", i, i)
	}
	nestedGenericRegs.WriteString(">(name: string, cb: () => R): number;\n")
	for i := range 32 {
		fmt.Fprintf(&nestedGenericRegs, "function outer%d<A%d>() {\n", i, i)
	}
	for i := range 1024 {
		fmt.Fprintf(&nestedGenericRegs, "  const id%d = test('g%d', () => { expect(Promise.resolve(%d)).resolves.toBe(%d); return Promise.resolve(); });\n  void id%d;\n", i, i, i, i, i)
	}
	for range 32 {
		nestedGenericRegs.WriteString("}\n")
	}
	nestedGenericRegs.WriteString("void outer0;\n")
	nestedGenProgram, nestedGenFile, err := helper.CreateTestProgram(nestedGenericRegs.String(), "jest-nested-generic-fast-path-1024x1024.ts", "tsconfig.json")
	if err != nil {
		t.Fatalf("jest-nested-generic-fast-path-1024x1024: CreateTestProgram: %v", err)
	}
	nestedGenLintProg := lintprogram.NewFromCompiler(nestedGenProgram)
	nestedGenRules := func(*ast.SourceFile) []rule.ConfiguredRule {
		return []rule.ConfiguredRule{{
			Name:     valid_expect.ValidExpectRule.Name,
			Severity: rule.SeverityError,
			Run: func(ctx rule.RuleContext) rule.RuleListeners {
				return valid_expect.ValidExpectRule.Run(ctx, nil)
			},
		}}
	}
	// Warm tsgo's lazy Checker once so the timed run measures rule execution
	// rather than initial generic instantiation inside tsgo.
	linter.LintSingleFile(linter.LintSingleFileOptions{
		Program:         nestedGenLintProg,
		File:            nestedGenFile.FileName(),
		HasTypeInfo:     true,
		GetRulesForFile: nestedGenRules,
		Consumer:        rule.DiagnosticConsumer{Demand: rule.EditDemandAutofix, Report: func(rule.RuleDiagnostic) {}},
	})
	var nestedGenDiags []rule.RuleDiagnostic
	nestedGenStart := time.Now()
	linter.LintSingleFile(linter.LintSingleFileOptions{
		Program:         nestedGenLintProg,
		File:            nestedGenFile.FileName(),
		HasTypeInfo:     true,
		GetRulesForFile: nestedGenRules,
		Consumer: rule.DiagnosticConsumer{
			Demand: rule.EditDemandAutofix,
			Report: func(d rule.RuleDiagnostic) {
				nestedGenDiags = append(nestedGenDiags, d)
			},
		},
	})
	if elapsed := time.Since(nestedGenStart); elapsed > 60*time.Millisecond {
		t.Fatalf("jest-nested-generic-fast-path-1024x1024 took %v; expected fast path under 60ms", elapsed)
	}
	if len(nestedGenDiags) != 1024 {
		t.Fatalf("jest-nested-generic-fast-path-1024x1024 reported %d diagnostics; want 1024", len(nestedGenDiags))
	}
	for i, d := range nestedGenDiags {
		if len(d.Fixes()) == 0 {
			t.Fatalf("jest-nested-generic-fast-path-1024x1024 diagnostic %d had no fix; expected autofix", i)
		}
	}

	// Typed scaling: 1,024 `if (n === i) return test(...)` registrations nested
	// inside 1,024 shared blocks within one explicitly return-annotated function
	// must memoize enclosing-function return-type lookups in O(N) instead of
	// re-walking all ancestor blocks on every return statement.
	var nestedReturnRegs strings.Builder
	nestedReturnRegs.WriteString("type SyncResult = { readonly ok: boolean };\n")
	nestedReturnRegs.WriteString("type AsyncResult = { readonly ok: boolean };\n")
	nestedReturnRegs.WriteString("declare function test(name: string, cb: () => Promise<void>): AsyncResult;\n")
	nestedReturnRegs.WriteString("declare function test(name: string, cb: () => void): SyncResult;\n")
	nestedReturnRegs.WriteString("function run(n: number): SyncResult {\n")
	for i := range 1024 {
		fmt.Fprintf(&nestedReturnRegs, "{\nif (n === %d) return test('r%d', () => { expect(Promise.resolve(%d)).resolves.toBe(%d); });\n", i, i, i, i)
	}
	for range 1024 {
		nestedReturnRegs.WriteString("}\n")
	}
	nestedReturnRegs.WriteString("return { ok: true };\n}\nvoid run;\n")
	nestedRetProgram, nestedRetFile, err := helper.CreateTestProgram(nestedReturnRegs.String(), "jest-nested-blocks-return-annotation-1024x1024.ts", "tsconfig.json")
	if err != nil {
		t.Fatalf("jest-nested-blocks-return-annotation-1024x1024: CreateTestProgram: %v", err)
	}
	nestedRetLintProg := lintprogram.NewFromCompiler(nestedRetProgram)
	nestedRetRules := func(*ast.SourceFile) []rule.ConfiguredRule {
		return []rule.ConfiguredRule{{
			Name:     valid_expect.ValidExpectRule.Name,
			Severity: rule.SeverityError,
			Run: func(ctx rule.RuleContext) rule.RuleListeners {
				return valid_expect.ValidExpectRule.Run(ctx, nil)
			},
		}}
	}
	linter.LintSingleFile(linter.LintSingleFileOptions{
		Program:         nestedRetLintProg,
		File:            nestedRetFile.FileName(),
		HasTypeInfo:     true,
		GetRulesForFile: nestedRetRules,
		Consumer:        rule.DiagnosticConsumer{Demand: rule.EditDemandAutofix, Report: func(rule.RuleDiagnostic) {}},
	})
	var nestedRetDiags []rule.RuleDiagnostic
	nestedRetStart := time.Now()
	linter.LintSingleFile(linter.LintSingleFileOptions{
		Program:         nestedRetLintProg,
		File:            nestedRetFile.FileName(),
		HasTypeInfo:     true,
		GetRulesForFile: nestedRetRules,
		Consumer: rule.DiagnosticConsumer{
			Demand: rule.EditDemandAutofix,
			Report: func(d rule.RuleDiagnostic) {
				nestedRetDiags = append(nestedRetDiags, d)
			},
		},
	})
	if elapsed := time.Since(nestedRetStart); elapsed > 200*time.Millisecond {
		t.Fatalf("jest-nested-blocks-return-annotation-1024x1024 took %v; expected memoized return-annotation walk under 200ms", elapsed)
	}
	if len(nestedRetDiags) != 1024 {
		t.Fatalf("jest-nested-blocks-return-annotation-1024x1024 reported %d diagnostics; want 1024", len(nestedRetDiags))
	}
	for i, d := range nestedRetDiags {
		if len(d.Fixes()) == 0 {
			t.Fatalf("jest-nested-blocks-return-annotation-1024x1024 diagnostic %d had no fix; expected autofix", i)
		}
	}

	// Typed scaling: 512 reopened `export namespace Cases` blocks calling a
	// shared 512-overload runner must reuse a single cached overload index
	// rather than rebuilding it once per namespace block.
	var reopenedNSRegs strings.Builder
	for i := range 512 {
		fmt.Fprintf(&reopenedNSRegs, "declare function test(title: 'row%d', cb: () => Promise<void>): number;\n", i)
	}
	reopenedNSRegs.WriteString("declare function test(title: 'row0', cb: () => void): number;\n")
	for i := range 512 {
		fmt.Fprintf(&reopenedNSRegs, "export namespace Cases {\n  export const receipt%d = test('row0', () => { expect(Promise.resolve(%d)).resolves.toBe(%d); });\n}\n", i, i, i)
	}
	reopenedNSProgram, reopenedNSFile, err := helper.CreateTestProgram(reopenedNSRegs.String(), "jest-reopened-namespace-overloads-512x512.ts", "tsconfig.json")
	if err != nil {
		t.Fatalf("jest-reopened-namespace-overloads-512x512: CreateTestProgram: %v", err)
	}
	reopenedNSLintProg := lintprogram.NewFromCompiler(reopenedNSProgram)
	reopenedNSRules := func(*ast.SourceFile) []rule.ConfiguredRule {
		return []rule.ConfiguredRule{{
			Name:     valid_expect.ValidExpectRule.Name,
			Severity: rule.SeverityError,
			Run: func(ctx rule.RuleContext) rule.RuleListeners {
				return valid_expect.ValidExpectRule.Run(ctx, nil)
			},
		}}
	}
	linter.LintSingleFile(linter.LintSingleFileOptions{
		Program:         reopenedNSLintProg,
		File:            reopenedNSFile.FileName(),
		HasTypeInfo:     true,
		GetRulesForFile: reopenedNSRules,
		Consumer:        rule.DiagnosticConsumer{Demand: rule.EditDemandAutofix, Report: func(rule.RuleDiagnostic) {}},
	})
	var reopenedNSDiags []rule.RuleDiagnostic
	reopenedNSStart := time.Now()
	linter.LintSingleFile(linter.LintSingleFileOptions{
		Program:         reopenedNSLintProg,
		File:            reopenedNSFile.FileName(),
		HasTypeInfo:     true,
		GetRulesForFile: reopenedNSRules,
		Consumer: rule.DiagnosticConsumer{
			Demand: rule.EditDemandAutofix,
			Report: func(d rule.RuleDiagnostic) {
				reopenedNSDiags = append(reopenedNSDiags, d)
			},
		},
	})
	if elapsed := time.Since(reopenedNSStart); elapsed > 100*time.Millisecond {
		t.Fatalf("jest-reopened-namespace-overloads-512x512 took %v; expected shared overload table under 100ms", elapsed)
	}
	if len(reopenedNSDiags) != 512 {
		t.Fatalf("jest-reopened-namespace-overloads-512x512 reported %d diagnostics; want 512", len(reopenedNSDiags))
	}
	for i, d := range reopenedNSDiags {
		if len(d.Fixes()) == 0 {
			t.Fatalf("jest-reopened-namespace-overloads-512x512 diagnostic %d had no fix; expected autofix", i)
		}
	}

	// Source-only scaling: 2,048 legal redeclarations of `declare var field: 'metadata'`
	// paired with 2,048 module-augmentation interfaces declaring `[field]: string`
	// must not eagerly scan unrelated ambient interfaces or re-walk `field`'s
	// declarations for every computed member.
	var computedKeyRepeated strings.Builder
	computedKeyRepeated.WriteString("import { expect } from '@jest/globals';\n")
	computedKeyRepeated.WriteString("interface LocalEnv { readonly port: number }\n")
	for range 2048 {
		computedKeyRepeated.WriteString("declare var field: 'metadata';\n")
	}
	computedKeyRepeated.WriteString("declare module '@app/meta' {\n")
	for i := range 2048 {
		fmt.Fprintf(&computedKeyRepeated, "  interface Entry%d { [field]: string }\n", i)
	}
	computedKeyRepeated.WriteString("}\n")
	computedKeyRepeated.WriteString("declare global {\n  interface Window extends LocalEnv {}\n}\n")
	computedKeyRepeated.WriteString("window.test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });\n")
	computedKeyFile := tspath.ResolvePath(root.Dir, "jest-source-only-computed-key-repeated-2048x2048.ts")
	computedKeyFS := utils.NewOverlayVFS(root.FS, map[string]string{computedKeyFile: computedKeyRepeated.String()})
	computedKeyHost := utils.CreateCompilerHost(root.Dir, computedKeyFS)
	computedKeyProg, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		RootFileNames:   []string{computedKeyFile},
		Host:            computedKeyHost,
		CompilerOptions: &core.CompilerOptions{Module: core.ModuleKindESNext},
	})
	if err != nil {
		t.Fatalf("jest-source-only-computed-key-repeated-2048x2048: NewFromRoots: %v", err)
	}
	var computedKeyDiags []rule.RuleDiagnostic
	computedKeyStart := time.Now()
	linter.LintSingleFile(linter.LintSingleFileOptions{
		Program:     computedKeyProg,
		File:        computedKeyFile,
		HasTypeInfo: false,
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:     valid_expect.ValidExpectRule.Name,
				Severity: rule.SeverityError,
				Run: func(ctx rule.RuleContext) rule.RuleListeners {
					return valid_expect.ValidExpectRule.Run(ctx, nil)
				},
			}}
		},
		Consumer: rule.DiagnosticConsumer{
			Demand: rule.EditDemandAutofix,
			Report: func(d rule.RuleDiagnostic) {
				computedKeyDiags = append(computedKeyDiags, d)
			},
		},
	})
	if elapsed := time.Since(computedKeyStart); elapsed > 100*time.Millisecond {
		t.Fatalf("jest-source-only-computed-key-repeated-2048x2048 took %v; expected lazy/memoized computed-key check under 100ms", elapsed)
	}
	if len(computedKeyDiags) != 1 || len(computedKeyDiags[0].Fixes()) == 0 {
		t.Fatalf("jest-source-only-computed-key-repeated-2048x2048 expected 1 fixable diagnostic, got %d diagnostics", len(computedKeyDiags))
	}

	// Source-only scaling: 1,024 `GlobalAdditions extends Fixtures` augmentations
	// sharing 1,024 sibling `type Fixtures = { readonly mN: string }` declarations
	// must cache the same-specifier lookup per `(spec, name)` in O(N) instead of
	// rescanning all sibling members on every heritage clause.
	var siblingShadowCache strings.Builder
	siblingShadowCache.WriteString("import { expect, test } from '@jest/globals';\n")
	siblingShadowCache.WriteString("interface Fixtures { readonly port: number }\n")
	siblingShadowCache.WriteString("declare module '@jest/types' {\n  namespace Global {\n")
	for range 1024 {
		siblingShadowCache.WriteString("    interface GlobalAdditions extends Fixtures {}\n")
	}
	siblingShadowCache.WriteString("  }\n")
	for i := range 1024 {
		fmt.Fprintf(&siblingShadowCache, "  namespace Tools%d { type Fixtures = { readonly m%d: string } }\n", i, i)
	}
	siblingShadowCache.WriteString("}\n")
	siblingShadowCache.WriteString("test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });\n")
	siblingShadowFile := tspath.ResolvePath(root.Dir, "jest-source-only-sibling-type-shadow-cache-1024x1024.ts")
	siblingShadowFS := utils.NewOverlayVFS(root.FS, map[string]string{siblingShadowFile: siblingShadowCache.String()})
	siblingShadowHost := utils.CreateCompilerHost(root.Dir, siblingShadowFS)
	siblingShadowProg, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		RootFileNames:   []string{siblingShadowFile},
		Host:            siblingShadowHost,
		CompilerOptions: &core.CompilerOptions{Module: core.ModuleKindESNext},
	})
	if err != nil {
		t.Fatalf("jest-source-only-sibling-type-shadow-cache-1024x1024: NewFromRoots: %v", err)
	}
	var siblingShadowDiags []rule.RuleDiagnostic
	siblingShadowStart := time.Now()
	linter.LintSingleFile(linter.LintSingleFileOptions{
		Program:     siblingShadowProg,
		File:        siblingShadowFile,
		HasTypeInfo: false,
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:     valid_expect.ValidExpectRule.Name,
				Severity: rule.SeverityError,
				Run: func(ctx rule.RuleContext) rule.RuleListeners {
					return valid_expect.ValidExpectRule.Run(ctx, nil)
				},
			}}
		},
		Consumer: rule.DiagnosticConsumer{
			Demand: rule.EditDemandAutofix,
			Report: func(d rule.RuleDiagnostic) {
				siblingShadowDiags = append(siblingShadowDiags, d)
			},
		},
	})
	if elapsed := time.Since(siblingShadowStart); elapsed > 100*time.Millisecond {
		t.Fatalf("jest-source-only-sibling-type-shadow-cache-1024x1024 took %v; expected O(1) ambient type shadow lookup under 100ms", elapsed)
	}
	if len(siblingShadowDiags) != 1 || len(siblingShadowDiags[0].Fixes()) != 0 {
		t.Fatalf("jest-source-only-sibling-type-shadow-cache-1024x1024 expected 1 unfixable diagnostic, got %d diagnostics", len(siblingShadowDiags))
	}

	// Typed scaling: 512 registration overload pairs returning distinct anonymous
	// `{ value: Payload }` wrappers around one 512-way merged `Payload` interface
	// (with an unrelated same-file namespace so namespace discovery runs) must
	// reuse one `NodeBuilder` and cache symbol accessibility + declaring-namespace
	// lookups in O(N).
	var mergedPayloadRegs strings.Builder
	mergedPayloadRegs.WriteString("export namespace Unrelated { export const tag = 1; }\n")
	for i := range 512 {
		fmt.Fprintf(&mergedPayloadRegs, "export interface Payload { readonly p%d?: number }\n", i)
	}
	for i := range 512 {
		fmt.Fprintf(&mergedPayloadRegs, "declare function test(title: 'w%d', cb: () => Promise<void>): { value: Payload };\n", i)
		fmt.Fprintf(&mergedPayloadRegs, "declare function test(title: 'w%d', cb: () => void): { value: Payload };\n", i)
	}
	for i := range 512 {
		fmt.Fprintf(&mergedPayloadRegs, "export const w%d = test('w%d', () => { expect(Promise.resolve(%d)).resolves.toBe(%d); });\n", i, i, i, i)
	}
	mergedPayloadProg, mergedPayloadFile, err := helper.CreateTestProgram(mergedPayloadRegs.String(), "jest-merged-payload-wrappers-512x512.ts", "tsconfig.json")
	if err != nil {
		t.Fatalf("jest-merged-payload-wrappers-512x512: CreateTestProgram: %v", err)
	}
	mergedPayloadLintProg := lintprogram.NewFromCompiler(mergedPayloadProg)
	mergedPayloadRules := func(*ast.SourceFile) []rule.ConfiguredRule {
		return []rule.ConfiguredRule{{
			Name:     valid_expect.ValidExpectRule.Name,
			Severity: rule.SeverityError,
			Run: func(ctx rule.RuleContext) rule.RuleListeners {
				return valid_expect.ValidExpectRule.Run(ctx, nil)
			},
		}}
	}
	linter.LintSingleFile(linter.LintSingleFileOptions{
		Program:         mergedPayloadLintProg,
		File:            mergedPayloadFile.FileName(),
		HasTypeInfo:     true,
		GetRulesForFile: mergedPayloadRules,
		Consumer:        rule.DiagnosticConsumer{Demand: rule.EditDemandAutofix, Report: func(rule.RuleDiagnostic) {}},
	})
	var mergedPayloadDiags []rule.RuleDiagnostic
	mergedPayloadStart := time.Now()
	linter.LintSingleFile(linter.LintSingleFileOptions{
		Program:         mergedPayloadLintProg,
		File:            mergedPayloadFile.FileName(),
		HasTypeInfo:     true,
		GetRulesForFile: mergedPayloadRules,
		Consumer: rule.DiagnosticConsumer{
			Demand: rule.EditDemandAutofix,
			Report: func(d rule.RuleDiagnostic) {
				mergedPayloadDiags = append(mergedPayloadDiags, d)
			},
		},
	})
	if elapsed := time.Since(mergedPayloadStart); elapsed > 150*time.Millisecond {
		t.Fatalf("jest-merged-payload-wrappers-512x512 took %v; expected cached NodeBuilder/symbol scans under 150ms", elapsed)
	}
	if len(mergedPayloadDiags) != 512 {
		t.Fatalf("jest-merged-payload-wrappers-512x512 reported %d diagnostics; want 512", len(mergedPayloadDiags))
	}
	for i, d := range mergedPayloadDiags {
		if len(d.Fixes()) == 0 {
			t.Fatalf("jest-merged-payload-wrappers-512x512 diagnostic %d had no fix; expected autofix", i)
		}
	}

	// Typed scaling: 8,192 reopened namespace blocks declaring `Registry.Payload`
	// must stop collecting declaring scopes at the 9th distinct block in O(1)
	// instead of scanning all 8,192 declarations with quadratic membership checks.
	var reopenedPayload strings.Builder
	for range 8192 {
		reopenedPayload.WriteString("export namespace Registry { export interface Payload {} }\n")
	}
	reopenedPayload.WriteString("declare function test(title: string, cb: () => Promise<void>): { value: Registry.Payload };\n")
	reopenedPayload.WriteString("declare function test(title: string, cb: () => void): { value: Registry.Payload };\n")
	reopenedPayload.WriteString("export const receipt = test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });\n")
	reopenedPayloadProg, reopenedPayloadFile, err := helper.CreateTestProgram(reopenedPayload.String(), "jest-reopened-namespace-payload-8192.ts", "tsconfig.json")
	if err != nil {
		t.Fatalf("jest-reopened-namespace-payload-8192: CreateTestProgram: %v", err)
	}
	reopenedPayloadLintProg := lintprogram.NewFromCompiler(reopenedPayloadProg)
	linter.LintSingleFile(linter.LintSingleFileOptions{
		Program:         reopenedPayloadLintProg,
		File:            reopenedPayloadFile.FileName(),
		HasTypeInfo:     true,
		GetRulesForFile: mergedPayloadRules,
		Consumer:        rule.DiagnosticConsumer{Demand: rule.EditDemandAutofix, Report: func(rule.RuleDiagnostic) {}},
	})
	var reopenedPayloadDiags []rule.RuleDiagnostic
	reopenedPayloadStart := time.Now()
	linter.LintSingleFile(linter.LintSingleFileOptions{
		Program:         reopenedPayloadLintProg,
		File:            reopenedPayloadFile.FileName(),
		HasTypeInfo:     true,
		GetRulesForFile: mergedPayloadRules,
		Consumer: rule.DiagnosticConsumer{
			Demand: rule.EditDemandAutofix,
			Report: func(d rule.RuleDiagnostic) {
				reopenedPayloadDiags = append(reopenedPayloadDiags, d)
			},
		},
	})
	if elapsed := time.Since(reopenedPayloadStart); elapsed > 100*time.Millisecond {
		t.Fatalf("jest-reopened-namespace-payload-8192 took %v; expected early-stop scope cap under 100ms", elapsed)
	}
	if len(reopenedPayloadDiags) != 1 || len(reopenedPayloadDiags[0].Fixes()) != 0 {
		t.Fatalf("jest-reopened-namespace-payload-8192 expected 1 unfixable diagnostic, got %d diagnostics", len(reopenedPayloadDiags))
	}

	// Typed scaling: 1,024 overload pairs returning distinct `{ value: Payload }`
	// wrappers over one shared 8,192-member string-literal union `Payload` (with
	// an unrelated same-file namespace so namespace discovery runs) must memoize
	// the shared inner union once instead of re-walking 8,192 arms per wrapper.
	var sharedUnion strings.Builder
	sharedUnion.WriteString("export namespace Unrelated { export const tag = 1; }\n")
	sharedUnion.WriteString("type Payload = ")
	for i := range 8192 {
		if i > 0 {
			sharedUnion.WriteString(" | ")
		}
		fmt.Fprintf(&sharedUnion, "'k%d'", i)
	}
	sharedUnion.WriteString(";\n")
	for i := range 1024 {
		fmt.Fprintf(&sharedUnion, "declare function test(title: 'u%d', cb: () => Promise<void>): { value: Payload };\n", i)
		fmt.Fprintf(&sharedUnion, "declare function test(title: 'u%d', cb: () => void): { value: Payload };\n", i)
	}
	for i := range 1024 {
		fmt.Fprintf(&sharedUnion, "export const u%d = test('u%d', () => { expect(Promise.resolve(%d)).resolves.toBe(%d); });\n", i, i, i, i)
	}
	sharedUnionProg, sharedUnionFile, err := helper.CreateTestProgram(sharedUnion.String(), "jest-shared-union-wrappers-1024x8192.ts", "tsconfig.json")
	if err != nil {
		t.Fatalf("jest-shared-union-wrappers-1024x8192: CreateTestProgram: %v", err)
	}
	sharedUnionLintProg := lintprogram.NewFromCompiler(sharedUnionProg)
	linter.LintSingleFile(linter.LintSingleFileOptions{
		Program:         sharedUnionLintProg,
		File:            sharedUnionFile.FileName(),
		HasTypeInfo:     true,
		GetRulesForFile: mergedPayloadRules,
		Consumer:        rule.DiagnosticConsumer{Demand: rule.EditDemandAutofix, Report: func(rule.RuleDiagnostic) {}},
	})
	var sharedUnionDiags []rule.RuleDiagnostic
	sharedUnionStart := time.Now()
	linter.LintSingleFile(linter.LintSingleFileOptions{
		Program:         sharedUnionLintProg,
		File:            sharedUnionFile.FileName(),
		HasTypeInfo:     true,
		GetRulesForFile: mergedPayloadRules,
		Consumer: rule.DiagnosticConsumer{
			Demand: rule.EditDemandAutofix,
			Report: func(d rule.RuleDiagnostic) {
				sharedUnionDiags = append(sharedUnionDiags, d)
			},
		},
	})
	if elapsed := time.Since(sharedUnionStart); elapsed > 200*time.Millisecond {
		t.Fatalf("jest-shared-union-wrappers-1024x8192 took %v; expected memoized inner union walk under 200ms", elapsed)
	}
	if len(sharedUnionDiags) != 1024 {
		t.Fatalf("jest-shared-union-wrappers-1024x8192 reported %d diagnostics; want 1024", len(sharedUnionDiags))
	}
	for i, d := range sharedUnionDiags {
		if len(d.Fixes()) == 0 {
			t.Fatalf("jest-shared-union-wrappers-1024x8192 diagnostic %d had no fix; expected autofix", i)
		}
	}

	// Typed scaling: 256 registrations with 8 properties each sharing a
	// recursive union of 4,096 string literals (with an unrelated namespace)
	// must cache the recursive SCC once via Tarjan instead of re-walking it.
	var recUnion strings.Builder
	recUnion.WriteString("export namespace Unrelated { export const tag = 1; }\n")
	recUnion.WriteString("type RecPayload = { self: RecPayload }")
	for i := range 4096 {
		fmt.Fprintf(&recUnion, " | 'r%d'", i)
	}
	recUnion.WriteString(";\n")
	for i := range 256 {
		fmt.Fprintf(&recUnion, "declare function test(title: 'r%d', cb: () => Promise<void>): { p0: RecPayload; p1: RecPayload; p2: RecPayload; p3: RecPayload; p4: RecPayload; p5: RecPayload; p6: RecPayload; p7: RecPayload };\n", i)
		fmt.Fprintf(&recUnion, "declare function test(title: 'r%d', cb: () => void): { p0: RecPayload; p1: RecPayload; p2: RecPayload; p3: RecPayload; p4: RecPayload; p5: RecPayload; p6: RecPayload; p7: RecPayload };\n", i)
	}
	for i := range 256 {
		fmt.Fprintf(&recUnion, "export const r%d = test('r%d', () => { expect(Promise.resolve(%d)).resolves.toBe(%d); });\n", i, i, i, i)
	}
	recUnionProg, recUnionFile, err := helper.CreateTestProgram(recUnion.String(), "jest-recursive-union-256x8x4096.ts", "tsconfig.json")
	if err != nil {
		t.Fatalf("jest-recursive-union-256x8x4096: CreateTestProgram: %v", err)
	}
	recUnionLintProg := lintprogram.NewFromCompiler(recUnionProg)
	linter.LintSingleFile(linter.LintSingleFileOptions{
		Program:         recUnionLintProg,
		File:            recUnionFile.FileName(),
		HasTypeInfo:     true,
		GetRulesForFile: mergedPayloadRules,
		Consumer:        rule.DiagnosticConsumer{Demand: rule.EditDemandAutofix, Report: func(rule.RuleDiagnostic) {}},
	})
	var recUnionDiags []rule.RuleDiagnostic
	recUnionStart := time.Now()
	linter.LintSingleFile(linter.LintSingleFileOptions{
		Program:         recUnionLintProg,
		File:            recUnionFile.FileName(),
		HasTypeInfo:     true,
		GetRulesForFile: mergedPayloadRules,
		Consumer: rule.DiagnosticConsumer{
			Demand: rule.EditDemandAutofix,
			Report: func(d rule.RuleDiagnostic) {
				recUnionDiags = append(recUnionDiags, d)
			},
		},
	})
	if elapsed := time.Since(recUnionStart); elapsed > 150*time.Millisecond {
		t.Fatalf("jest-recursive-union-256x8x4096 took %v; expected Tarjan SCC cached recursive union under 150ms", elapsed)
	}
	if len(recUnionDiags) != 256 {
		t.Fatalf("jest-recursive-union-256x8x4096 reported %d diagnostics; want 256", len(recUnionDiags))
	}
	for i, d := range recUnionDiags {
		if len(d.Fixes()) == 0 {
			t.Fatalf("jest-recursive-union-256x8x4096 diagnostic %d had no fix; expected autofix", i)
		}
	}

	// Typed scaling: 1,024 registrations using a generic alias merged with
	// 1,024 namespaces must cache symbol-level `@internal` lookups in O(1)
	// instead of rescanning all 1,024 merged declarations per pair.
	var mergedAlias strings.Builder
	mergedAlias.WriteString("export type Envelope<T> = { value: T };\n")
	for i := range 1024 {
		fmt.Fprintf(&mergedAlias, "export namespace Envelope { export const k%d = %d; }\n", i, i)
	}
	for i := range 1024 {
		fmt.Fprintf(&mergedAlias, "declare function test(title: 'e%d', cb: () => Promise<void>): Envelope<'e%d'>;\n", i, i)
		fmt.Fprintf(&mergedAlias, "declare function test(title: 'e%d', cb: () => void): Envelope<'e%d'>;\n", i, i)
	}
	for i := range 1024 {
		fmt.Fprintf(&mergedAlias, "export const e%d = test('e%d', () => { expect(Promise.resolve(%d)).resolves.toBe(%d); });\n", i, i, i, i)
	}
	mergedAliasProg, mergedAliasFile, err := helper.CreateTestProgram(mergedAlias.String(), "jest-merged-generic-alias-1024x1024.ts", "tsconfig.json")
	if err != nil {
		t.Fatalf("jest-merged-generic-alias-1024x1024: CreateTestProgram: %v", err)
	}
	mergedAliasLintProg := lintprogram.NewFromCompiler(mergedAliasProg)
	linter.LintSingleFile(linter.LintSingleFileOptions{
		Program:         mergedAliasLintProg,
		File:            mergedAliasFile.FileName(),
		HasTypeInfo:     true,
		GetRulesForFile: mergedPayloadRules,
		Consumer:        rule.DiagnosticConsumer{Demand: rule.EditDemandAutofix, Report: func(rule.RuleDiagnostic) {}},
	})
	var mergedAliasDiags []rule.RuleDiagnostic
	mergedAliasStart := time.Now()
	linter.LintSingleFile(linter.LintSingleFileOptions{
		Program:         mergedAliasLintProg,
		File:            mergedAliasFile.FileName(),
		HasTypeInfo:     true,
		GetRulesForFile: mergedPayloadRules,
		Consumer: rule.DiagnosticConsumer{
			Demand: rule.EditDemandAutofix,
			Report: func(d rule.RuleDiagnostic) {
				mergedAliasDiags = append(mergedAliasDiags, d)
			},
		},
	})
	if elapsed := time.Since(mergedAliasStart); elapsed > 150*time.Millisecond {
		t.Fatalf("jest-merged-generic-alias-1024x1024 took %v; expected O(1) symbol @internal cache under 150ms", elapsed)
	}
	if len(mergedAliasDiags) != 1024 {
		t.Fatalf("jest-merged-generic-alias-1024x1024 reported %d diagnostics; want 1024", len(mergedAliasDiags))
	}
	for i, d := range mergedAliasDiags {
		if len(d.Fixes()) == 0 {
			t.Fatalf("jest-merged-generic-alias-1024x1024 diagnostic %d had no fix; expected autofix", i)
		}
	}

	// Typed scaling: a registration inside 2,048 documented nested namespaces
	// (`/** @public */ export namespace N_k { ... }`) must pass the already
	// resolved `*ast.SourceFile` into `decl.JSDoc(sf)` in O(N) instead of
	// calling `decl.JSDoc(nil)` and walking to the file root per level (O(N^2)).
	var nestedSeg strings.Builder
	for i := range 2048 {
		fmt.Fprintf(&nestedSeg, "/** @public */\nexport namespace N%d {\n", i)
	}
	nestedSeg.WriteString("  declare function test(title: string, cb: () => Promise<void>): { value: number };\n")
	nestedSeg.WriteString("  declare function test(title: string, cb: () => void): { value: number };\n")
	nestedSeg.WriteString("  export const receipt = test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });\n")
	for range 2048 {
		nestedSeg.WriteString("}\n")
	}
	nestedSegProg, nestedSegFile, err := helper.CreateTestProgram(nestedSeg.String(), "jest-deep-nested-namespace-2048.ts", "tsconfig.json")
	if err != nil {
		t.Fatalf("jest-deep-nested-namespace-2048: CreateTestProgram: %v", err)
	}
	nestedSegLintProg := lintprogram.NewFromCompiler(nestedSegProg)
	linter.LintSingleFile(linter.LintSingleFileOptions{
		Program:         nestedSegLintProg,
		File:            nestedSegFile.FileName(),
		HasTypeInfo:     true,
		GetRulesForFile: mergedPayloadRules,
		Consumer:        rule.DiagnosticConsumer{Demand: rule.EditDemandAutofix, Report: func(rule.RuleDiagnostic) {}},
	})
	var nestedSegDiags []rule.RuleDiagnostic
	nestedSegStart := time.Now()
	linter.LintSingleFile(linter.LintSingleFileOptions{
		Program:         nestedSegLintProg,
		File:            nestedSegFile.FileName(),
		HasTypeInfo:     true,
		GetRulesForFile: mergedPayloadRules,
		Consumer: rule.DiagnosticConsumer{
			Demand: rule.EditDemandAutofix,
			Report: func(d rule.RuleDiagnostic) {
				nestedSegDiags = append(nestedSegDiags, d)
			},
		},
	})
	if elapsed := time.Since(nestedSegStart); elapsed > 100*time.Millisecond {
		t.Fatalf("jest-deep-nested-namespace-2048 took %v; expected single-pass source-file lookup under 100ms", elapsed)
	}
	if len(nestedSegDiags) != 1 || len(nestedSegDiags[0].Fixes()) == 0 {
		t.Fatalf("jest-deep-nested-namespace-2048 expected 1 fixable diagnostic, got %d diagnostics", len(nestedSegDiags))
	}

	// Typed scaling: 256 registrations wrapping 10 distinct object-valued
	// fields BEFORE 6 nested `{ nested: ... }` wrappers around one shared
	// recursive union of 4,096 literals plus a 264-node cycle (above the
	// 256-node visit limit) must still cache `{ok: false}` on the shared union
	// on the first registration regardless of wrapper nesting depth.
	var overLimit strings.Builder
	overLimit.WriteString("export namespace Unrelated { export const tag = 1; }\n")
	for i := range 10 {
		fmt.Fprintf(&overLimit, "type Prefix%d = { p%d: number };\n", i, i)
	}
	overLimit.WriteString("type OverLimit = Chain0")
	for i := range 4096 {
		fmt.Fprintf(&overLimit, " | 'o%d'", i)
	}
	overLimit.WriteString(";\n")
	for i := range 263 {
		fmt.Fprintf(&overLimit, "type Chain%d = { next: Chain%d };\n", i, i+1)
	}
	overLimit.WriteString("type Chain263 = { next: OverLimit };\n")
	for i := range 256 {
		fmt.Fprintf(&overLimit, "declare function test(title: 'o%d', cb: () => Promise<void>): { f0: Prefix0; f1: Prefix1; f2: Prefix2; f3: Prefix3; f4: Prefix4; f5: Prefix5; f6: Prefix6; f7: Prefix7; f8: Prefix8; f9: Prefix9; payload: { a: { b: { c: { d: { e: { f: OverLimit } } } } } } };\n", i)
		fmt.Fprintf(&overLimit, "declare function test(title: 'o%d', cb: () => void): { f0: Prefix0; f1: Prefix1; f2: Prefix2; f3: Prefix3; f4: Prefix4; f5: Prefix5; f6: Prefix6; f7: Prefix7; f8: Prefix8; f9: Prefix9; payload: { a: { b: { c: { d: { e: { f: OverLimit } } } } } } };\n", i)
	}
	for i := range 256 {
		fmt.Fprintf(&overLimit, "export const o%d = test('o%d', () => { expect(Promise.resolve(%d)).resolves.toBe(%d); });\n", i, i, i, i)
	}
	overLimitProg, overLimitFile, err := helper.CreateTestProgram(overLimit.String(), "jest-overlimit-recursive-union-256x4096.ts", "tsconfig.json")
	if err != nil {
		t.Fatalf("jest-overlimit-recursive-union-256x4096: CreateTestProgram: %v", err)
	}
	overLimitLintProg := lintprogram.NewFromCompiler(overLimitProg)
	linter.LintSingleFile(linter.LintSingleFileOptions{
		Program:         overLimitLintProg,
		File:            overLimitFile.FileName(),
		HasTypeInfo:     true,
		GetRulesForFile: mergedPayloadRules,
		Consumer:        rule.DiagnosticConsumer{Demand: rule.EditDemandAutofix, Report: func(rule.RuleDiagnostic) {}},
	})
	var overLimitDiags []rule.RuleDiagnostic
	overLimitStart := time.Now()
	linter.LintSingleFile(linter.LintSingleFileOptions{
		Program:         overLimitLintProg,
		File:            overLimitFile.FileName(),
		HasTypeInfo:     true,
		GetRulesForFile: mergedPayloadRules,
		Consumer: rule.DiagnosticConsumer{
			Demand: rule.EditDemandAutofix,
			Report: func(d rule.RuleDiagnostic) {
				overLimitDiags = append(overLimitDiags, d)
			},
		},
	})
	if elapsed := time.Since(overLimitStart); elapsed > 250*time.Millisecond {
		t.Fatalf("jest-overlimit-recursive-union-256x4096 took %v; expected cached oversized union under 250ms", elapsed)
	}
	if len(overLimitDiags) != 256 {
		t.Fatalf("jest-overlimit-recursive-union-256x4096 reported %d diagnostics; want 256", len(overLimitDiags))
	}
	for i, d := range overLimitDiags {
		if len(d.Fixes()) != 0 {
			t.Fatalf("jest-overlimit-recursive-union-256x4096 diagnostic %d unexpectedly offered a fix", i)
		}
	}

	// Typed scaling: 128 registrations across 256 overloads with 128 distinct
	// combinations of identifier vs arrow sibling arguments must build the
	// shared overload table ONCE (independent of `strictParamMask`) instead of
	// rebuilding all 256 candidates per combination.
	var varyingMask strings.Builder
	varyingMask.WriteString("type Observer = (item: { value: number }) => void;\n")
	varyingMask.WriteString("declare const ignore: Observer;\n")
	for i := range 128 {
		fmt.Fprintf(&varyingMask, "declare function test(title: 'm%d', cb: () => Promise<void>, o0: Observer, o1: Observer, o2: Observer, o3: Observer, o4: Observer, o5: Observer, o6: Observer): void;\n", i)
		fmt.Fprintf(&varyingMask, "declare function test(title: 'm%d', cb: () => void, o0: Observer, o1: Observer, o2: Observer, o3: Observer, o4: Observer, o5: Observer, o6: Observer): void;\n", i)
	}
	for i := range 128 {
		fmt.Fprintf(&varyingMask, "test('m%d', () => { expect(Promise.resolve(%d)).resolves.toBe(%d); }", i, i, i)
		for b := range 7 {
			if i&(1<<uint(b)) != 0 {
				varyingMask.WriteString(", item => { void item; }")
			} else {
				varyingMask.WriteString(", ignore")
			}
		}
		varyingMask.WriteString(");\n")
	}
	varyingMaskProg, varyingMaskFile, err := helper.CreateTestProgram(varyingMask.String(), "jest-varying-sibling-masks-128x256.ts", "tsconfig.json")
	if err != nil {
		t.Fatalf("jest-varying-sibling-masks-128x256: CreateTestProgram: %v", err)
	}
	varyingMaskLintProg := lintprogram.NewFromCompiler(varyingMaskProg)
	linter.LintSingleFile(linter.LintSingleFileOptions{
		Program:         varyingMaskLintProg,
		File:            varyingMaskFile.FileName(),
		HasTypeInfo:     true,
		GetRulesForFile: mergedPayloadRules,
		Consumer:        rule.DiagnosticConsumer{Demand: rule.EditDemandAutofix, Report: func(rule.RuleDiagnostic) {}},
	})
	var varyingMaskDiags []rule.RuleDiagnostic
	varyingMaskStart := time.Now()
	linter.LintSingleFile(linter.LintSingleFileOptions{
		Program:         varyingMaskLintProg,
		File:            varyingMaskFile.FileName(),
		HasTypeInfo:     true,
		GetRulesForFile: mergedPayloadRules,
		Consumer: rule.DiagnosticConsumer{
			Demand: rule.EditDemandAutofix,
			Report: func(d rule.RuleDiagnostic) {
				varyingMaskDiags = append(varyingMaskDiags, d)
			},
		},
	})
	if elapsed := time.Since(varyingMaskStart); elapsed > 100*time.Millisecond {
		t.Fatalf("jest-varying-sibling-masks-128x256 took %v; expected shared overload table under 100ms", elapsed)
	}
	if len(varyingMaskDiags) != 128 {
		t.Fatalf("jest-varying-sibling-masks-128x256 reported %d diagnostics; want 128", len(varyingMaskDiags))
	}
	for i, d := range varyingMaskDiags {
		if len(d.Fixes()) == 0 {
			t.Fatalf("jest-varying-sibling-masks-128x256 diagnostic %d had no fix; expected autofix", i)
		}
	}

	// Typed scaling: 256 registrations whose 4-level wrapper precedes a shared
	// 4,096-literal + 264-cycle union with 5 × 58-key mapped-type groups (290
	// distinct object types > 256) must stop each active node as soon as its
	// own budget exceeds 256 and filter wide literal union arms at most once.
	var mappedOverLimit strings.Builder
	mappedOverLimit.WriteString("export namespace Markers { export const version = 1; }\n")
	mappedOverLimit.WriteString("type GroupKeys = 'k0'")
	for k := 1; k < 58; k++ {
		fmt.Fprintf(&mappedOverLimit, " | 'k%d'", k)
	}
	mappedOverLimit.WriteString(";\n")
	mappedOverLimit.WriteString("type FieldGroup<R extends number, G extends number> = { [K in GroupKeys]: { reg: R; grp: G; key: K } };\n")
	mappedOverLimit.WriteString("type Payload = Chain0")
	for i := range 4096 {
		fmt.Fprintf(&mappedOverLimit, " | 'p%d'", i)
	}
	mappedOverLimit.WriteString(";\n")
	for i := range 263 {
		fmt.Fprintf(&mappedOverLimit, "type Chain%d = { next: Chain%d };\n", i, i+1)
	}
	mappedOverLimit.WriteString("type Chain263 = { next: Payload };\n")
	for i := range 256 {
		fmt.Fprintf(&mappedOverLimit, "declare function test(title: 'p%d', cb: () => Promise<void>): { a: { b: { c: { d: { g0: FieldGroup<%d, 0>; g1: FieldGroup<%d, 1>; g2: FieldGroup<%d, 2>; g3: FieldGroup<%d, 3>; g4: FieldGroup<%d, 4>; payload: Payload } } } } };\n", i, i, i, i, i, i)
		fmt.Fprintf(&mappedOverLimit, "declare function test(title: 'p%d', cb: () => void): { a: { b: { c: { d: { g0: FieldGroup<%d, 0>; g1: FieldGroup<%d, 1>; g2: FieldGroup<%d, 2>; g3: FieldGroup<%d, 3>; g4: FieldGroup<%d, 4>; payload: Payload } } } } };\n", i, i, i, i, i, i)
	}
	for i := range 256 {
		fmt.Fprintf(&mappedOverLimit, "export const m%d = test('p%d', () => { expect(Promise.resolve(%d)).resolves.toBe(%d); });\n", i, i, i, i)
	}
	mappedOverLimitProg, mappedOverLimitFile, err := helper.CreateTestProgram(mappedOverLimit.String(), "jest-preceding-mapped-groups-overlimit-union-256.ts", "tsconfig.json")
	if err != nil {
		t.Fatalf("jest-preceding-mapped-groups-overlimit-union-256: CreateTestProgram: %v", err)
	}
	mappedOverLimitLintProg := lintprogram.NewFromCompiler(mappedOverLimitProg)
	linter.LintSingleFile(linter.LintSingleFileOptions{
		Program:         mappedOverLimitLintProg,
		File:            mappedOverLimitFile.FileName(),
		HasTypeInfo:     true,
		GetRulesForFile: mergedPayloadRules,
		Consumer:        rule.DiagnosticConsumer{Demand: rule.EditDemandAutofix, Report: func(rule.RuleDiagnostic) {}},
	})
	var mappedOverLimitDiags []rule.RuleDiagnostic
	mappedOverLimitStart := time.Now()
	linter.LintSingleFile(linter.LintSingleFileOptions{
		Program:         mappedOverLimitLintProg,
		File:            mappedOverLimitFile.FileName(),
		HasTypeInfo:     true,
		GetRulesForFile: mergedPayloadRules,
		Consumer: rule.DiagnosticConsumer{
			Demand: rule.EditDemandAutofix,
			Report: func(d rule.RuleDiagnostic) {
				mappedOverLimitDiags = append(mappedOverLimitDiags, d)
			},
		},
	})
	if elapsed := time.Since(mappedOverLimitStart); elapsed > 250*time.Millisecond {
		t.Fatalf("jest-preceding-mapped-groups-overlimit-union-256 took %v; expected early-stopped Tarjan traversal under 250ms", elapsed)
	}
	if len(mappedOverLimitDiags) != 256 {
		t.Fatalf("jest-preceding-mapped-groups-overlimit-union-256 reported %d diagnostics; want 256", len(mappedOverLimitDiags))
	}
	for i, d := range mappedOverLimitDiags {
		if len(d.Fixes()) != 0 {
			t.Fatalf("jest-preceding-mapped-groups-overlimit-union-256 diagnostic %d unexpectedly offered a fix", i)
		}
	}

	// Typed scaling: 128 registrations with distinct 7-bit contextual-argument
	// masks against 254 identical async overloads, 1 structurally equivalent
	// alias-diverging overload at #254, and 1 sync overload at #255 must record
	// the earliest strict mismatch per parameter position once in O(M + N)
	// instead of rescanning the 254-overload prefix per mask.
	var varyingPrefix strings.Builder
	varyingPrefix.WriteString("export type Public = { value: number };\n")
	varyingPrefix.WriteString("export type Other = { value: number };\n")
	varyingPrefix.WriteString("type PublicObs = (v: Public) => void;\n")
	varyingPrefix.WriteString("type OtherObs = (v: Other) => void;\n")
	varyingPrefix.WriteString("declare const ignore: PublicObs;\n")
	for range 254 {
		varyingPrefix.WriteString("declare function test(title: string, cb: () => Promise<void>, o0: PublicObs, o1: PublicObs, o2: PublicObs, o3: PublicObs, o4: PublicObs, o5: PublicObs, o6: PublicObs): void;\n")
	}
	varyingPrefix.WriteString("declare function test(title: string, cb: () => Promise<void>, o0: OtherObs, o1: OtherObs, o2: OtherObs, o3: OtherObs, o4: OtherObs, o5: OtherObs, o6: OtherObs): void;\n")
	varyingPrefix.WriteString("declare function test(title: string, cb: () => void, o0: PublicObs, o1: PublicObs, o2: PublicObs, o3: PublicObs, o4: PublicObs, o5: PublicObs, o6: PublicObs): void;\n")
	for i := range 128 {
		fmt.Fprintf(&varyingPrefix, "test('m%d', () => { expect(Promise.resolve(%d)).resolves.toBe(%d); }", i, i, i)
		for b := range 7 {
			if i&(1<<uint(b)) != 0 {
				varyingPrefix.WriteString(", v => { void v.value; }")
			} else {
				varyingPrefix.WriteString(", ignore")
			}
		}
		varyingPrefix.WriteString(");\n")
	}
	varyingPrefixProg, varyingPrefixFile, err := helper.CreateTestProgram(varyingPrefix.String(), "jest-varying-masks-long-prefix-128x256.ts", "tsconfig.json")
	if err != nil {
		t.Fatalf("jest-varying-masks-long-prefix-128x256: CreateTestProgram: %v", err)
	}
	varyingPrefixLintProg := lintprogram.NewFromCompiler(varyingPrefixProg)
	linter.LintSingleFile(linter.LintSingleFileOptions{
		Program:         varyingPrefixLintProg,
		File:            varyingPrefixFile.FileName(),
		HasTypeInfo:     true,
		GetRulesForFile: mergedPayloadRules,
		Consumer:        rule.DiagnosticConsumer{Demand: rule.EditDemandAutofix, Report: func(rule.RuleDiagnostic) {}},
	})
	var varyingPrefixDiags []rule.RuleDiagnostic
	varyingPrefixStart := time.Now()
	linter.LintSingleFile(linter.LintSingleFileOptions{
		Program:         varyingPrefixLintProg,
		File:            varyingPrefixFile.FileName(),
		HasTypeInfo:     true,
		GetRulesForFile: mergedPayloadRules,
		Consumer: rule.DiagnosticConsumer{
			Demand: rule.EditDemandAutofix,
			Report: func(d rule.RuleDiagnostic) {
				varyingPrefixDiags = append(varyingPrefixDiags, d)
			},
		},
	})
	if elapsed := time.Since(varyingPrefixStart); elapsed > 100*time.Millisecond {
		t.Fatalf("jest-varying-masks-long-prefix-128x256 took %v; expected O(M+N) per-parameter strict diff lookup under 100ms", elapsed)
	}
	if len(varyingPrefixDiags) != 128 {
		t.Fatalf("jest-varying-masks-long-prefix-128x256 reported %d diagnostics; want 128", len(varyingPrefixDiags))
	}
	fixCount := 0
	for _, d := range varyingPrefixDiags {
		if len(d.Fixes()) > 0 {
			fixCount++
		}
	}
	if fixCount != 1 {
		t.Fatalf("jest-varying-masks-long-prefix-128x256 offered %d fixes; want 1", fixCount)
	}

	// Typed scaling: 256 registrations each returning a distinct union of 2,048
	// shared object variants (starting with a 65-property object that triggers
	// early exit) plus one registration-specific variant must stop on member 0
	// without eagerly copying or scanning trailing union members.
	var wideObjUnion strings.Builder
	wideObjUnion.WriteString("export namespace Markers { export const version = 1; }\n")
	wideObjUnion.WriteString("type Wide65 = {")
	for p := range 65 {
		fmt.Fprintf(&wideObjUnion, " p%d: number;", p)
	}
	wideObjUnion.WriteString(" };\n")
	wideObjUnion.WriteString("type SharedObjects = Wide65")
	for s := range 2047 {
		fmt.Fprintf(&wideObjUnion, " | { s%d: number }", s)
	}
	wideObjUnion.WriteString(";\n")
	for i := range 256 {
		fmt.Fprintf(&wideObjUnion, "declare function test(title: 'w%d', cb: () => Promise<void>): SharedObjects | { u%d: number };\n", i, i)
		fmt.Fprintf(&wideObjUnion, "declare function test(title: 'w%d', cb: () => void): SharedObjects | { u%d: number };\n", i, i)
	}
	for i := range 256 {
		fmt.Fprintf(&wideObjUnion, "export const w%d = test('w%d', () => { expect(Promise.resolve(%d)).resolves.toBe(%d); });\n", i, i, i, i)
	}
	wideObjUnionProg, wideObjUnionFile, err := helper.CreateTestProgram(wideObjUnion.String(), "jest-wide-object-union-early-exit-256x2048.ts", "tsconfig.json")
	if err != nil {
		t.Fatalf("jest-wide-object-union-early-exit-256x2048: CreateTestProgram: %v", err)
	}
	wideObjUnionLintProg := lintprogram.NewFromCompiler(wideObjUnionProg)
	linter.LintSingleFile(linter.LintSingleFileOptions{
		Program:         wideObjUnionLintProg,
		File:            wideObjUnionFile.FileName(),
		HasTypeInfo:     true,
		GetRulesForFile: mergedPayloadRules,
		Consumer:        rule.DiagnosticConsumer{Demand: rule.EditDemandAutofix, Report: func(rule.RuleDiagnostic) {}},
	})
	var wideObjUnionDiags []rule.RuleDiagnostic
	wideObjUnionStart := time.Now()
	linter.LintSingleFile(linter.LintSingleFileOptions{
		Program:         wideObjUnionLintProg,
		File:            wideObjUnionFile.FileName(),
		HasTypeInfo:     true,
		GetRulesForFile: mergedPayloadRules,
		Consumer: rule.DiagnosticConsumer{
			Demand: rule.EditDemandAutofix,
			Report: func(d rule.RuleDiagnostic) {
				wideObjUnionDiags = append(wideObjUnionDiags, d)
			},
		},
	})
	if elapsed := time.Since(wideObjUnionStart); elapsed > 100*time.Millisecond {
		t.Fatalf("jest-wide-object-union-early-exit-256x2048 took %v; expected lazy early-exit under 100ms", elapsed)
	}
	if len(wideObjUnionDiags) != 256 {
		t.Fatalf("jest-wide-object-union-early-exit-256x2048 reported %d diagnostics; want 256", len(wideObjUnionDiags))
	}
	for i, d := range wideObjUnionDiags {
		if len(d.Fixes()) != 0 {
			t.Fatalf("jest-wide-object-union-early-exit-256x2048 diagnostic %d unexpectedly offered a fix", i)
		}
	}
}
