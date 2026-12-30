package valid_expect_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/linter"
	"github.com/web-infra-dev/rslint/internal/plugins/rstest/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/rstest/rules/valid_expect"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/utils"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func TestValidExpectRule(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&valid_expect.ValidExpectRule,
		[]rule_tester.ValidTestCase{
			// Basic well-formed assertions.
			{Code: `expect(value).toBe(1);`},

			// Reading a property of a completed assertion is not part of the
			// chain, so the assertion stays well-formed.
			{Code: `expect(value).toBe(1).message;`},
			{Code: `const r = expect(value).toHaveBeenCalled().message;`},
			{Code: `expect(value).toBe(1)[key];`},
			{Code: `expect(value).toHaveReturned()[key]();`},
			{Code: `test("t", async () => { (await expect(value).resolves.toBe(1)).message; });`},
			{Code: `expect(value).not.toBe(1);`},
			{Code: `expect("something").toEqual("else");`},

			// Static members carry no assertion factory: no arg/await checks.
			{Code: `expect.hasAssertions();`},
			{Code: `expect.assertions(1);`},
			{Code: `expect.any(Number);`},
			{Code: `expect.stringContaining("x");`},
			{Code: `expect.resolves.toBe(1);`},
			{Code: `test("t", () => { expect.toResolve(); });`},

			// vitest maxArgs allowance: message second argument and poll/element
			// options are not excess arguments.
			{Code: `expect(value, "message").toBe(1);`},
			{Code: "expect(value, `msg ${x}`).toBe(1);"},
			{Code: `test("t", async () => { await expect.poll(() => value, { timeout: 1 }).toBe(1); });`},
			{Code: `test("t", async () => { await expect.element(locator, { timeout: 1 }).toBeVisible(); });`},

			// Chai property matchers are valid without a call.
			{Code: `expect(value).to.be.ok;`},
			{Code: `expect(value).to.be.a("string");`},
			{Code: `expect(spy).to.have.been.called;`},

			// Async assertions awaited or returned.
			{Code: `test("t", async () => { await expect(p).resolves.toBe(1); });`},
			// Direct tagged-template expect passes a template strings array, so
			// `.resolves`/`.rejects` throw synchronously rather than returning a
			// promise to await (matching upstream vitest valid-expect).
			{Code: "test(\"t\", async () => { expect`hello`.resolves.toHaveLength(1); });"},
			{Code: "test(\"t\", async () => { expect.soft`hello`.resolves.toHaveLength(1); });"},
			{Code: "test(\"t\", async () => { expect`hello`.rejects.toThrow(); });"},
			{Code: `test("t", () => { return expect(p).rejects.toThrow(); });`},
			{Code: `test("t", async () => { await expect(p).resolves.to.be.true; });`},
			{Code: `test("t", () => { return expect(p).resolves.to.be.true; });`},
			{Code: `test("t", () => expect(p).resolves.to.be.true);`},
			// A Chai chain may carry several matchers; the await/return check
			// looks at the outermost expression, not the first matcher.
			// Parentheses are nodes in the TypeScript AST but not in ESTree, so
			// the await/return check must look past them to match upstream.
			{Code: `test("t", async () => { await (expect(p).resolves.toBe(1)); });`},
			{Code: `test("t", () => { return (expect(p).resolves.toBe(1)); });`},
			{Code: `test("t", () => { return (condition ? expect(p).resolves.toBe(1) : expect(q).toBe(1)); });`},
			{Code: `test("t", async () => { await ((expect(p).resolves.to.be.true)); });`},
			{Code: `test("t", async () => { await Promise.all([(expect(p).resolves.toBe(1)), expect(q).resolves.toBe(2)]); });`},
			{Code: `test("t", async () => { await (expect(p).resolves.toBe(1)).then(() => {}); });`},
			{Code: `test("t", async () => { await expect(p).resolves.to.be.a("string").that.contains("x"); });`},
			{Code: `test("t", async () => { await expect(p).resolves.to.be.an("object").that.is.ok; });`},
			{Code: `test("t", () => { return expect(p).resolves.to.be.a("string").that.contains("x"); });`},
			{Code: `expect(value).not.toBe(1);`},
			{Code: `test("t", async () => { await expect.poll(() => value).toBe(1); });`},
			{Code: `test("poll", async () => { await expect.poll(() => "hello").toHaveLength(5); });`},
			// poll/element are not treated as async by valid-expect (matching
			// vitest: only resolves/rejects modifiers and asyncMatchers require
			// await), so a poll chain without await is not reported here.
			{Code: `test("t", () => { expect.poll(() => value).toBe(1); });`},
			{Code: `expect(1, 2).toBe(1);`, Options: []any{map[string]any{"maxArgs": 2}}},
			{
				Code:    `test("t", async () => { await expect(p).toResolveEventually(); });`,
				Options: []any{map[string]any{"asyncMatchers": []any{"toResolveEventually"}}},
			},

			// Provenance: non-Rstest expect and local shadow are ignored.
			{Code: `import { expect } from "vitest"; expect(1);`},
			{Code: `const expect = () => {}; expect(1);`},
			{Code: `foo().expect(1);`},
			{Code: `/a/.expect(1).toBe(2);`},
			{Code: `this.expect(1);`},
			{Code: `new Foo().expect(1).toBe(2);`},

			// Transparent TS assertions, Promise combinators, direct const awaits, and idiomatic Promise.try.
			{Code: `test("t", async () => { await (expect(p).resolves.toBe(1) as Promise<void>); });`},
			{Code: `test("t", () => { return expect(p).resolves.toBe(1) as Promise<void>; });`},
			{Code: `test("t", async () => { await expect(p).resolves.toBe(1).finally(() => {}); });`},
			{Code: `test("t", async () => { await Promise.all([expect(p).resolves.toBe(1)]).then(() => {}); });`},
			{Code: `test("t", async () => { await Promise.try(() => expect(p).resolves.toBe(1)); });`},
			{Code: `test("t", async () => { const check = expect(p).resolves.toBe(1); await check; });`},
			{Code: `test("t", async () => { const check = expect(p).resolves.toBe(1); switch (x) { case 1: break; } await check; });`},
			{Code: `test("t", async () => { const check = expect(p).resolves.toBe(1); for (const v of xs) { if (v) break; } await check; });`},
			{Code: `test("t", async () => { await (log(), expect(p).resolves.toBe(1)); });`},
			{Code: `test("t", async () => { await (cond ? expect(p).resolves.toBe(1) : expect(q).resolves.toBe(2)).then(() => {}); });`},
			{Code: `const Promise = globalThis.Promise; test("t", async () => { await Promise.all([expect(p).resolves.toBe(1)]); });`},
			{Code: `const { Promise: P } = globalThis; test("t", async () => { await P.all([expect(p).resolves.toBe(1)]); });`},
			{Code: `import type { Promise } from "./types"; test("t", async () => { await Promise.all([expect(p).resolves.toBe(1)]); });`},
			{Code: `interface Promise<T> {} const Promise = globalThis.Promise; test("t", async () => { await Promise.all([expect(p).resolves.toBe(1)]); });`},
			{Code: `type P = number; const P = globalThis.Promise; test("t", async () => { await P.all([expect(p).resolves.toBe(1)]); });`},
			{Code: `interface Promise<T> { custom(): void; } test("t", async () => { await Promise.all([expect(p).resolves.toBe(1)]); });`},
			{Code: `export {}; namespace Promise { export type Extra = number; } test("t", async () => { await Promise.all([expect(p).resolves.toBe(1)]); });`},
			{Code: `test("t", async () => { await Promise.all([Promise.all([expect(p).resolves.toBe(1)])]); });`},
			{Code: `test("t", async () => { await Promise.resolve(Promise.all([expect(p).resolves.toBe(1)])); });`},
			{Code: `test("t", async () => { const assertion = expect(p).resolves.toBe(1); await Promise.all([assertion.finally(cleanup)]); });`},
			{Code: `test("t", async () => { const assertion = expect(p).resolves.toBe(1); await Promise.all([Promise.resolve(assertion)]); });`},
			{Code: `test("t", async () => { const assertion = expect(p).resolves.toBe(1); await Promise.all([Promise.all([assertion])]); });`},
			{Code: `test("t", async () => { const assertion = expect(p).resolves.toBe(1); await Promise.all([Promise.race([assertion])]); });`},
			{Code: `test("t", async () => { let result: any; const assertion = expect(p).resolves.toBe(1); result = await assertion; });`},
		},
		[]rule_tester.InvalidTestCase{
			// --- arg count ---
			{
				Code: `expect().toBe(1);`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "notEnoughArgs", Column: 7, EndColumn: 8},
				},
			},
			{
				Code: `expect(1, 2, 3).toBe(1);`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "tooManyArgs", Column: 11, EndColumn: 14},
				},
			},
			{
				Code: `const 名 = 3; expect(1, 2, 名).toBe(1);`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "tooManyArgs", Column: 24, EndColumn: 27},
				},
			},
			{
				Code: `expect(value, 123).toBe(1);`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "tooManyArgs"},
				},
			},
			// jest would report tooManyArgs here; rstest allows the message arg,
			// so this appears ONLY in the valid list above. A three-arg call still
			// reports because the allowance is a single trailing message.

			// --- broken chains (reason from the expect parser) ---
			{
				Code: `expect(value);`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "matcherNotFound"},
				},
			},
			{
				Code: `expect(value).toBe;`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "matcherNotCalled"},
				},
			},
			{
				Code: `expect(value).resolves;`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "matcherNotFound"},
				},
			},
			{
				Code: `expect(value).foo.toBe(1);`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "modifierUnknown"},
				},
			},
			{
				Code: "test(\"poll\", async () => { await expect.poll`hello`.toHaveLength(1); });",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "modifierUnknown", Line: 1, Column: 34, EndLine: 1, EndColumn: 68},
				},
			},
			{
				Code: "expect.element`hello`.toBeVisible();",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "modifierUnknown", Line: 1, Column: 1, EndLine: 1, EndColumn: 36},
				},
			},

			// --- async must be awaited ---
			{
				Code: `test("t", async () => { expect(p).resolves.toBe(1); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
				Output: []string{`test("t", async () => { await expect(p).resolves.toBe(1); });`},
			},
			{
				Code: `test("t", async () => { expect(p).rejects.toThrow(); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
				Output: []string{`test("t", async () => { await expect(p).rejects.toThrow(); });`},
			},
			{
				Code: `test("t", async () => { expect(p).resolves.to.be.true; });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
				Output: []string{`test("t", async () => { await expect(p).resolves.to.be.true; });`},
			},
			{
				// A parenthesized assertion that nothing awaits still reports,
				// and the fix goes inside the parentheses.
				Code: `test("t", async () => { (expect(p).resolves.toBe(1)); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
				Output: []string{`test("t", async () => { (await expect(p).resolves.toBe(1)); });`},
			},
			{
				Code:    `test("t", () => { return (expect(p).resolves.toBe(1)); });`,
				Options: []any{map[string]any{"alwaysAwait": true}},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
				Output: []string{`test("t", async () => { await (expect(p).resolves.toBe(1)); });`},
			},
			{
				// A multi-matcher chain still reports when it is not awaited,
				// and the fix covers the whole chain.
				Code: `test("t", async () => { expect(p).resolves.to.be.a("string").that.contains("x"); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
				Output: []string{`test("t", async () => { await expect(p).resolves.to.be.a("string").that.contains("x"); });`},
			},
			{
				Code: `test("t", async () => { const all = Promise.all([expect(p).resolves.toBe(1), expect(q).resolves.toBe(2)]); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "promisesWithAsyncAssertionsMustBeAwaited"},
				},
				Output: []string{`test("t", async () => { const all = await Promise.all([expect(p).resolves.toBe(1), expect(q).resolves.toBe(2)]); });`},
			},
			{
				Code: `test("t", async () => { Promise.all([(expect(p).resolves.toBe(1)), expect(q).resolves.toBe(2)]); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "promisesWithAsyncAssertionsMustBeAwaited"},
				},
				Output: []string{`test("t", async () => { await Promise.all([(expect(p).resolves.toBe(1)), expect(q).resolves.toBe(2)]); });`},
			},
			{
				Code: `test("t", async () => { Promise.all(([expect(p).resolves.toBe(1), expect(q).resolves.toBe(2)])); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "promisesWithAsyncAssertionsMustBeAwaited"},
				},
				Output: []string{`test("t", async () => { await Promise.all(([expect(p).resolves.toBe(1), expect(q).resolves.toBe(2)])); });`},
			},
			{
				Code:    `test("t", () => { return expect(p).resolves.toBe(1); });`,
				Options: []any{map[string]any{"alwaysAwait": true}},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
				Output: []string{`test("t", async () => { await expect(p).resolves.toBe(1); });`},
			},
			{
				Code:    `expect(value).toBe(1);`,
				Options: []any{map[string]any{"minArgs": 2}},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "notEnoughArgs"},
				},
			},
			{
				Code:    `test("t", () => { expect(p).toResolveEventually(); });`,
				Options: []any{map[string]any{"asyncMatchers": []any{"toResolveEventually"}}},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
				Output: []string{`test("t", async () => { await expect(p).toResolveEventually(); });`},
			},

			// --- provenance (resolved by the expect parser) ---
			{
				Code: `import { expect as check } from "@rstest/core"; check(1);`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "matcherNotFound"},
				},
			},
			{
				Code: `test("t", ({ expect }) => { expect(1); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "matcherNotFound"},
				},
			},
			{
				Code: `import.meta.rstest!.expect(1);`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "matcherNotFound"},
				},
			},

			// Trailing index access / non-Promise method calls / cast keys.
			{
				Code: `expect(1)[0];`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "matcherNotCalled"},
				},
			},
			{
				Code: `(expect(1) as any)[0];`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "matcherNotCalled", Column: 20, EndColumn: 21},
				},
			},
			{
				Code: `test("t", async () => { await expect(p).resolves.toBe(1)(); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `test("t", async () => { await expect(p).resolves.toBe(1).toString(); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `test("t", () => { expect(p)['resolves' as const].toBe(1); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
				Output: []string{`test("t", async () => { await expect(p)['resolves' as const].toBe(1); });`},
			},

			// Promise.resolve([...]), Promise.reject(...).catch(), and Promise.try callback args do not await the inner assertion.
			{
				Code: `test("t", async () => { await Promise.resolve([expect(p).resolves.toBe(1)]); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
				Output: []string{`test("t", async () => { await Promise.resolve([await expect(p).resolves.toBe(1)]); });`},
			},
			{
				Code: `test("t", async () => { await Promise.reject(expect(p).resolves.toBe(1)).catch(() => {}); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "promisesWithAsyncAssertionsMustBeAwaited"},
				},
			},
			{
				Code: `test("t", async () => { const check = expect(p).resolves.toBe(1); await Promise.reject(check).catch(() => {}); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `test("t", async () => { await Promise.try((check: any) => { return Promise.all([check]); }, expect(p).resolves.toBe(1)); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `test("t", async () => { const check = expect(p).resolves.toBe(1); if (cond) return; await check; });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},

			// Conservative autofix safety: non-fixable functions, early return, try/catch, and sibling deadlocks.
			{
				Code: `function check(p: Promise<number>): any { expect(p).resolves.toBe(1); }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `test("t", (await: number) => { expect(Promise.resolve(await)).resolves.toBe(1); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `if (cond) function check() { expect(p).resolves.toBe(1); }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code:    `test("t", () => { if (cond) { return expect(p).resolves.toBe(1); } next(); });`,
				Options: []any{map[string]any{"alwaysAwait": true}},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
				Output: []string{`test("t", async () => { if (cond) { return await expect(p).resolves.toBe(1); } next(); });`},
			},
			{
				Code: `test("t", async () => { try { expect(p).resolves.toBe(1); } catch {} });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `test("t", async () => { let started = false; const start = (_x: unknown) => { started = true; }; start(expect(p).resolves.toBe(true)); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `test("t", async () => { let started = false; const Promise = { all: (x: any) => { started = true; return x; } }; await Promise.all([expect(p).resolves.toBe(true)]); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `test("t", async () => { let started = false; const setup = { get start() { started = true; return true; } }; await Promise.resolve([expect(p).resolves.toBe(true), expect(setup).toHaveProperty('start', true)]); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `test("t", async () => { const gate = Promise.withResolvers<number>(); const done = Promise.withResolvers<void>(); expect.extend({ toStart() { gate.resolve(1); return { pass: true, message: () => '' }; } }); await Promise.resolve([expect(gate.promise).resolves.toBe(1).then(done.resolve, done.reject), (expect(Promise.resolve(1)).resolves as any).toStart()]); await done.promise; });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
					{MessageId: "asyncMustBeAwaited"},
				},
				Output: []string{
					`test("t", async () => { const gate = Promise.withResolvers<number>(); const done = Promise.withResolvers<void>(); expect.extend({ toStart() { gate.resolve(1); return { pass: true, message: () => '' }; } }); await Promise.resolve([expect(gate.promise).resolves.toBe(1).then(done.resolve, done.reject), await (expect(Promise.resolve(1)).resolves as any).toStart()]); await done.promise; });`,
				},
			},
			{
				Code: `test("t", async () => { const gate = Promise.withResolvers<number>(); const done = Promise.withResolvers<void>(); await Promise.resolve([expect(gate.promise).resolves.toBe(1).then(done.resolve, done.reject), expect(Promise.resolve(() => { gate.resolve(1); throw new Error('boom'); })).resolves.toThrow('boom')]); await done.promise; });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
					{MessageId: "asyncMustBeAwaited"},
				},
				Output: []string{
					`test("t", async () => { const gate = Promise.withResolvers<number>(); const done = Promise.withResolvers<void>(); await Promise.resolve([expect(gate.promise).resolves.toBe(1).then(done.resolve, done.reject), await expect(Promise.resolve(() => { gate.resolve(1); throw new Error('boom'); })).resolves.toThrow('boom')]); await done.promise; });`,
				},
			},
			{
				Code: `test("t", async () => { const gate = Promise.withResolvers<number>(); const done = Promise.withResolvers<void>(); expect.addEqualityTesters([() => { gate.resolve(1); return true; }]); await Promise.resolve([expect(gate.promise).resolves.toBe(1).then(done.resolve, done.reject), expect(Promise.resolve(1)).resolves.toEqual(1)]); await done.promise; });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
					{MessageId: "asyncMustBeAwaited"},
				},
				Output: []string{
					`test("t", async () => { const gate = Promise.withResolvers<number>(); const done = Promise.withResolvers<void>(); expect.addEqualityTesters([() => { gate.resolve(1); return true; }]); await Promise.resolve([expect(gate.promise).resolves.toBe(1).then(done.resolve, done.reject), await expect(Promise.resolve(1)).resolves.toEqual(1)]); await done.promise; });`,
				},
			},
			// Red-team regressions: return/call/shadowed-expect/computed-extend/catch-var/using/class-extends/overloads/arrow-await/reject-const/withResolvers/nested-globalThis.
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
			{
				Code: `test("t", () => { const Promise = { all: (arr: any) => arr[0].then(() => {}) }; Promise.all([expect(globalThis.Promise.resolve(1)).resolves.toBe(1)]); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `import { expect as check } from "@rstest/core"; test("t", async () => { const expect = () => ({ resolves: { toBe: () => Promise.resolve() } }); await Promise.resolve([check(p).resolves.toBe(1), expect(Promise.resolve(1)).resolves.toBe(1)]); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `test("t", async () => { expect['ext' + 'end']({ toBe() { return { pass: true, message: () => '' }; } }); await Promise.resolve([expect(p).resolves.toBe(1), expect(Promise.resolve(1)).resolves.toBe(1)]); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
					{MessageId: "asyncMustBeAwaited"},
				},
				Output: []string{
					`test("t", async () => { expect['ext' + 'end']({ toBe() { return { pass: true, message: () => '' }; } }); await Promise.resolve([expect(p).resolves.toBe(1), await expect(Promise.resolve(1)).resolves.toBe(1)]); });`,
				},
			},
			{
				Code: `test("t", () => { try { work(); } catch (e) { var e = expect(p).resolves.toBe(1); e.then(() => {}); } });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `test("t", () => { using x = expect(p).resolves.toBe(1) as any; });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `class C extends (function() { expect(p).resolves.toBe(1); } as any) {}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `function f(x: number): void; function f(x: number) { expect(p).resolves.toBe(1); }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code:    `run(async () => { return expect(p).resolves.toBe(1) as unknown as Promise<string>; });`,
				Options: []any{map[string]any{"alwaysAwait": true}},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
				Output: []string{
					`run(async () => { return await (expect(p).resolves.toBe(1) as unknown as Promise<string>); });`,
				},
			},
			// Standalone sync wrappers and custom matchers stay report-only so
			// Rstest's synchronous `.resolves` TypeError / `.rejects` callback
			// invocation / TDZ throws are never turned into rejected Promises.
			{
				Code:    `function check(value: unknown) { return expect(value).resolves.toBe(1); }`,
				Options: []any{map[string]any{"alwaysAwait": true}},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code:    `function check() { return expect(() => { throw new Error("boom"); }).rejects.toThrow("boom"); }`,
				Options: []any{map[string]any{"alwaysAwait": true}},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `expect.extend({ toMatchValue(received: unknown) { expect(received).resolves.toBe(1); return Promise.resolve({ pass: true, message: () => "" }); } });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `test("spied PromiseLike variable", () => { const p: PromiseLike<number> = Promise.resolve(7); let seen = 0; p.then(() => { expect(Promise.resolve(7)).resolves.toBe(7); seen = 7; }); expect(seen).toBe(7); });`,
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
				Code: `test("primitive Promise.resolve binding", () => { const value: number = 7; return Promise.resolve(value).then(() => { expect(Promise.resolve(value)).resolves.toBe(7); }); });`,
				Output: []string{
					`test("primitive Promise.resolve binding", () => { const value: number = 7; return Promise.resolve(value).then(async () => { await expect(Promise.resolve(value)).resolves.toBe(7); }); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `export {}; class Request<T> extends Promise<T> {} test("returns new Promise subclass", () => { expect(Promise.resolve(1)).resolves.toBe(1); return new Request<number>(resolve => resolve(7)); });`,
				Output: []string{
					`export {}; class Request<T> extends Promise<T> {} test("returns new Promise subclass", async () => { await expect(Promise.resolve(1)).resolves.toBe(1); return new Request<number>(resolve => resolve(7)); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Preserve `return await` in Promise-chain callbacks (Rstest Chai matchers return Assertion, not void).
			{
				Code:    `test("preserves assertion return value in then", async () => { await Promise.resolve(1).then(() => { return expect(Promise.resolve(1)).resolves.toBe(1); }); });`,
				Options: []any{map[string]any{"alwaysAwait": true}},
				Output: []string{
					`test("preserves assertion return value in then", async () => { await Promise.resolve(1).then(async () => { return await expect(Promise.resolve(1)).resolves.toBe(1); }); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// `beforeEach` wrapped in `satisfies` with a sync cleanup union must stay report-only.
			{
				Code: `beforeEach((() => { expect(Promise.resolve(1)).resolves.toBe(1); }) satisfies () => void | (() => void));`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Narrowed `.finally(cleanup: () => undefined)` signature via `as` must stay report-only (TS2345).
			{
				Code: `interface CleanupTarget { finally(cleanup: () => undefined): Promise<number>; } test("uses a synchronous cleanup", async () => { await (Promise.resolve(7).then as () => CleanupTarget)().finally(() => { expect(Promise.resolve(7)).resolves.toBe(7); }); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Script-mode top-level `interface Promise<T>` augments global `Promise` and still autofixes.
			{
				Code: `interface Promise<T> { readonly traceId?: string; } test("script global Promise augmentation", (): Promise<void> => { expect(Promise.resolve(1)).resolves.toBe(1); return Promise.resolve(); });`,
				Output: []string{
					`interface Promise<T> { readonly traceId?: string; } test("script global Promise augmentation", async (): Promise<void> => { await expect(Promise.resolve(1)).resolves.toBe(1); return Promise.resolve(); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `const await = 1; test("t", () => { const f = (x = await) => x; expect(p).resolves.toBe(1); });`,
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
				Code: `test("t", async () => { await Promise.resolve(cond ? Promise.reject(expect(p).resolves.toBe(1)) : q).catch(() => {}); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "promisesWithAsyncAssertionsMustBeAwaited"},
				},
			},
			{
				Code: `test("t", async () => { await Promise.withResolvers(expect(p).resolves.toBe(1)); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `test("t", async () => { await Promise.withResolvers([expect(p).resolves.toBe(1)]); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `const { fake: { Promise: P } } = globalThis as any; test("t", async () => { await P.all([expect(p).resolves.toBe(1)]); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Round 2 red-team regressions: multi-arg/lazy-thenable Promise.all, declare function wrap, Promise.try.call, Promise.allSettled/any(Promise.reject(...)).
			{
				Code: `test("t", () => { const starter = { then(ok: (v: number) => void) { ok(1); } }; Promise.all([starter, cond ? expect(p).resolves.toBe(1) : undefined]); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `test("t", async () => { const iter = { *[Symbol.iterator]() { yield 1; } }; await Promise.all(iter as any, expect(p).resolves.toBe(1)); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `declare function wrap(p: Promise<void>): Promise<void>; test("t", async () => { await Promise.all([wrap(expect(Promise.resolve(1)).resolves.toBe(1))]); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `test("t", () => { Promise.try.call(Promise, (p: Promise<void>) => p.then(() => {}), expect(Promise.resolve(1)).resolves.toBe(1)); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `test("t", async () => { await Promise.allSettled([Promise.reject(expect(p).resolves.toBe(1))]); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "promisesWithAsyncAssertionsMustBeAwaited"},
				},
			},
			{
				Code: `test("t", async () => { await Promise.allSettled([cond ? Promise.reject(expect(p).resolves.toBe(1)) : q]); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "promisesWithAsyncAssertionsMustBeAwaited"},
				},
			},
			{
				Code: `test("t", async () => { await Promise.any([Promise.reject(expect(p).resolves.toBe(1)), Promise.resolve(1)]); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "promisesWithAsyncAssertionsMustBeAwaited"},
				},
			},
			{
				Code: `test("t", done => { expect(p).resolves.toBe(1).then(() => done(), done); });`,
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
				Code: `function makeGate(cond: boolean) { expect(p).resolves.toBe(1); if (cond) return; return Promise.withResolvers<number>(); }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code:    `import * as r from "@rstest/core"; test("t", () => { return r.expect(p).resolves.toBe(1); });`,
				Options: []any{map[string]any{"alwaysAwait": true}},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
				Output: []string{`import * as r from "@rstest/core"; test("t", async () => { await r.expect(p).resolves.toBe(1); });`},
			},
			{
				Code:    `import { expect as check } from "@rstest/core"; test("t", () => { return check(p).resolves.toBe(1); });`,
				Options: []any{map[string]any{"alwaysAwait": true}},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
				Output: []string{`import { expect as check } from "@rstest/core"; test("t", async () => { await check(p).resolves.toBe(1); });`},
			},
			{
				Code:    `const fn = (cond: boolean) => { return cond ? 1 : expect(p).resolves.toBe(1); };`,
				Options: []any{map[string]any{"alwaysAwait": true}},
				Errors: []rule_tester.InvalidTestCaseError{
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
				Code: `function helper() { expect(p).resolves.toBe(1); return expect.any(Number); }`,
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
				Code: `function Worker() { expect(p).resolves.toBe(1); } function isWorker(v: unknown) { return v instanceof Worker; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `const rows = [1, 2].map(n => n); test.each(rows)("checks %i", value => { if (typeof value === "function") throw new Error("Expected a number"); expect(value).toBeGreaterThan(0); expect(p).resolves.toBe(1); });`,
				Output: []string{
					`const rows = [1, 2].map(n => n); test.each(rows)("checks %i", async value => { if (typeof value === "function") throw new Error("Expected a number"); expect(value).toBeGreaterThan(0); await expect(p).resolves.toBe(1); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `function readValue() { expect(p).resolves.toBe(1); return expect.poll(() => 42); }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "matcherNotFound"},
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
				Code: `function Worker() { expect(p).resolves.toBe(1); } Reflect.construct(Worker, []);`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `const suite = { run(done: any) { expect(p).resolves.toBe(1).then(() => done(), done); } };`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `function Worker() { expect(p).resolves.toBe(1); } const Bound = Worker.bind(null); new Bound();`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `function Worker() { expect(p).resolves.toBe(1); } expect({}).not.toBeInstanceOf(Worker);`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `const p2 = new Promise<void>(() => { expect(p).resolves.toBe(1); throw new Error("sync boom"); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `expect(() => { expect(p).resolves.toBe(1); throw new Error("boom"); }).toThrow("boom");`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `function failSync(flag = true) { if (flag) throw new Error("boom"); } expect.soft(() => { expect(p).resolves.toBe(1); failSync(); }).toThrow("boom");`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `import { expect as check } from "@rstest/core"; const expect: any = () => ({ resolves: () => ({ ok: true }) }); function run() { check(Promise.resolve(1)).resolves.toBe(1); return expect(1).resolves(); }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `import { expect, test } from "@rstest/core"; function runStep(step: () => void) { expect(Promise.resolve(1)).resolves.toBe(1); step(); } test.each([() => {}])("runs a step", runStep); test("propagates errors", () => { expect(() => runStep(() => { throw new Error("step failed"); })).toThrow("step failed"); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `const worker = { start() { expect(p).resolves.toBe(1); } }; new Promise<void>(worker.start);`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `function alwaysThrows() { expect(p).resolves.toBe(1); throw new Error("boom"); } expect(() => alwaysThrows()).toThrow("boom");`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `import { test } from "@rstest/core"; function parse() { JSON.parse("{bad"); expect(Promise.resolve(1)).resolves.toBe(1); return Promise.resolve(1); } test("ctx.expect catches sync throw", ctx => { ctx.expect(parse).toThrow(SyntaxError); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `import.meta.rstest.test("meta", () => { expect(p).resolves.toBe(1); });`,
				Output: []string{
					`import.meta.rstest.test("meta", async () => { await expect(p).resolves.toBe(1); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `const schema: any = { catch(fallback: number) { return { fallback }; } }; function makeSchema() { expect(p).resolves.toBe(1); return schema.catch(0); }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `const stub: any = { resolves(v: number) { return { value: v }; } }; function makeStub() { expect(p).resolves.toBe(1); return stub.resolves(42); }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `const reading = { valueOf(): Promise<number> { return Promise.resolve(42); } }; test("t", () => { expect(p).resolves.toBe(1); return reading.valueOf(); });`,
				Output: []string{
					`const reading = { valueOf(): Promise<number> { return Promise.resolve(42); } }; test("t", async () => { await expect(p).resolves.toBe(1); return reading.valueOf(); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `let shouldThrow = true; const fw = require("@rstest/core"); fw.fit = (cb: () => void) => cb(); test("t", () => { expect(() => fw.fit(() => { expect(Promise.resolve(1)).resolves.toBe(1); if (shouldThrow) throw new Error("boom"); })).toThrow("boom"); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `const loadSchema = async () => ({ catch(cb: (ctx: { input: string }) => void) { return { parse(input: string) { cb({ input }); } }; } }); test("awaited schema catch", async () => { (await loadSchema()).catch(({ input }) => { expect(Promise.resolve(input)).resolves.toBe("bad"); }).parse("bad"); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `test("spied Promise.resolve(p).then", () => { const p = Promise.resolve(7); let seen = 0; Promise.resolve(p).then(value => { expect(Promise.resolve(value)).resolves.toBe(7); seen = value; }); expect(seen).toBe(7); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code:    `function checkJson() { return expect(Promise.resolve(JSON.parse("{"))).resolves.toEqual({}); }`,
				Options: []any{map[string]any{"alwaysAwait": true}},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `interface SyncTeardownBox { then(cb: () => void): () => void; } declare const teardownBox: SyncTeardownBox; beforeEach(() => { expect(Promise.resolve(1)).resolves.toBe(1); return teardownBox.then(() => {}); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Top-level `interface Promise<T>` in a script file augments global `Promise`.
			{
				Code: `interface Promise<T> { readonly traceId?: string; } test("script global Promise augmentation", (): Promise<void> => { expect(Promise.resolve(1)).resolves.toBe(1); return Promise.resolve(); });`,
				Output: []string{
					`interface Promise<T> { readonly traceId?: string; } test("script global Promise augmentation", async (): Promise<void> => { await expect(Promise.resolve(1)).resolves.toBe(1); return Promise.resolve(); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Contextual return assignability on `Native.resolve(7).finally(...)`.
			{
				Code: `interface CleanupResult { finally(cleanup: () => void | Promise<number>): Promise<number>; } const Native: { resolve(n: number): CleanupResult } = Promise; test("cleanup requires number promise", async () => { await Native.resolve(7).finally(() => { expect(Promise.resolve(7)).resolves.toBe(7); }); });`,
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
			// Under modern targets (`target >= ES2015`), type aliases to global `Promise<T>`
			// compile and run safely when `async` is inserted.
			{
				Code: `type Task<T> = Promise<T>; test("waits for work", (): Task<void> => { expect(Promise.resolve(7)).resolves.toBe(7); return Promise.resolve(); });`,
				Output: []string{
					`type Task<T> = Promise<T>; test("waits for work", async (): Task<void> => { await expect(Promise.resolve(7)).resolves.toBe(7); return Promise.resolve(); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Union of callback signatures & overload selection stay sound.
			{
				Code: `type Handler = ((value: "ready") => void | (() => void)) | ((value: string) => void | object); interface NativeThen { then(handler: Handler): Promise<void>; } const Native: { resolve(v: "ready"): NativeThen } = Promise; test("union callback parameter mismatch", async () => { await Native.resolve("ready").then((value: "ready") => { expect(Promise.resolve(value)).resolves.toBe("ready"); }); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `interface Ready { finally(cleanup: () => Promise<void>): Promise<string>; finally(cleanup: () => void | object): Promise<"ready">; } const Native: { resolve(v: "ready"): Ready } = Promise; test("overload steals narrower return", async () => { const state: "ready" = await Native.resolve("ready").finally(() => { expect(Promise.resolve(7)).resolves.toBe(7); }); expect(state).toBe("ready"); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `interface Task<T> extends PromiseLike<T> {} const read = (): PromiseLike<number> => Promise.resolve(7); interface Ready { then(cb: () => Task<number>, fail: ((err: unknown) => never) | null): Promise<number>; then(cb: () => Promise<number>, fail: null): Promise<number | string>; } const Native: { resolve(value: number): Ready } = Promise; test("reordered specialized overload", async () => { const n: number = await Native.resolve(7).then(() => { expect(Promise.resolve(7)).resolves.toBe(7); return read(); }, null); expect(n).toBe(7); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `interface Ready { then(cb: () => Promise<void>, fail: (err: unknown) => never): Promise<void>; then<R>(cb: () => R, fail: null): Promise<R>; } const Native: { resolve(n: number): Ready } = Promise; test("generic overload changes inferred R", async () => { const work: Promise<void> = Native.resolve(7).then(() => { expect(Promise.resolve(7)).resolves.toBe(7); }, null); await work; });`,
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
				Code: `declare function test(name: "works", cb: () => Promise<void>): void; declare function test(name: "works", cb: () => void): void; function getTitle(): "works" { return "works"; } test(getTitle(), () => { expect(Promise.resolve(7)).resolves.toBe(7); });`,
				Output: []string{
					`declare function test(name: "works", cb: () => Promise<void>): void; declare function test(name: "works", cb: () => void): void; function getTitle(): "works" { return "works"; } test(getTitle(), async () => { await expect(Promise.resolve(7)).resolves.toBe(7); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `declare function test(name: "works", cb: () => Promise<void>, val: unknown): void; declare function test(name: "works", cb: () => void, val: unknown): asserts val is string; function getTitle(): "works" { return "works"; } function run(v: unknown) { test(getTitle(), () => { expect(Promise.resolve(7)).resolves.toBe(7); }, v); return v.toUpperCase(); }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `interface Task<Tag> extends PromiseLike<number> {} declare function read(): Task<"ready">; declare function test<T>(title: string, cb: () => Task<T>): T; const inferred = test("works", () => { expect(Promise.resolve(7)).resolves.toBe(7); return read(); }); const result: "ready" = inferred; void result;`,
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
			{
				Code: `interface Data { id: number } interface Info { name: string } declare function test(title: string, cb: () => Promise<void>): Data & Info; declare function test(title: string, cb: () => void): Info & Data; test("commutative data intersection", () => { expect(Promise.resolve(7)).resolves.toBe(7); });`,
				Output: []string{
					`interface Data { id: number } interface Info { name: string } declare function test(title: string, cb: () => Promise<void>): Data & Info; declare function test(title: string, cb: () => void): Info & Data; test("commutative data intersection", async () => { await expect(Promise.resolve(7)).resolves.toBe(7); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: "interface A { [key: `http:${string}`]: number; [key: `db:${string}`]: number; } interface B { [key: `db:${string}`]: number; [key: `http:${string}`]: number; } declare function test(title: string, cb: () => Promise<void>): A; declare function test(title: string, cb: () => void): B; test(\"disjoint template index signatures\", () => { expect(Promise.resolve(7)).resolves.toBe(7); });",
				Output: []string{
					"interface A { [key: `http:${string}`]: number; [key: `db:${string}`]: number; } interface B { [key: `db:${string}`]: number; [key: `http:${string}`]: number; } declare function test(title: string, cb: () => Promise<void>): A; declare function test(title: string, cb: () => void): B; test(\"disjoint template index signatures\", async () => { await expect(Promise.resolve(7)).resolves.toBe(7); });",
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `interface A { [key: number]: { amount: number }; [key: symbol]: { unit: string }; } interface B { [key: symbol]: { unit: string }; [key: number]: { amount: number }; } declare function test(title: string, cb: () => Promise<void>): A; declare function test(title: string, cb: () => void): B; test("commutative plain-record index signatures", () => { expect(Promise.resolve(7)).resolves.toBe(7); });`,
				Output: []string{
					`interface A { [key: number]: { amount: number }; [key: symbol]: { unit: string }; } interface B { [key: symbol]: { unit: string }; [key: number]: { amount: number }; } declare function test(title: string, cb: () => Promise<void>): A; declare function test(title: string, cb: () => void): B; test("commutative plain-record index signatures", async () => { await expect(Promise.resolve(7)).resolves.toBe(7); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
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
				Code: "declare function test(title: string, cb: () => Promise<void>): {\n  /** @deprecated */\n  status: string;\n};\n/** @deprecated Use async callbacks. */\ndeclare function test(title: string, cb: () => void): {\n  status: string;\n};\nconst receipt = test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });\nvoid receipt.status;",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: "/** @internal */\nexport namespace AsyncAPI { export const status: string = 'ok'; export const code = 1; }\nexport namespace SyncAPI { export const status: string = 'ok'; export const code = 1; }\ndeclare function test(name: string, cb: () => Promise<void>): typeof AsyncAPI;\ndeclare function test(name: string, cb: () => void): typeof SyncAPI;\nexport const receipt = test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });",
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
				Code: `type Future<T> = PromiseLike<T>; declare function test<T>(title: string, cb: () => T | Future<T>): void; test("transparent Future alias", () => { expect(Promise.resolve(7)).resolves.toBe(7); });`,
				Output: []string{
					`type Future<T> = PromiseLike<T>; declare function test<T>(title: string, cb: () => T | Future<T>): void; test("transparent Future alias", async () => { await expect(Promise.resolve(7)).resolves.toBe(7); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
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
			// Inherited global Promise member variance rejects narrower Promise (TS2345),
			// while structurally compatible `PromiseLike<T>` and `Pick<PromiseLike<number>, 'then'>` autofix.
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
			// Structurally compatible `PromiseLike<T>` sub-interface still autofixes.
			{
				Code: `interface Task<T> extends PromiseLike<T> {} declare function read(): PromiseLike<number>; interface CleanupResult { finally(cleanup: () => void | Task<number>): Promise<number>; } const Native: { resolve(n: number): CleanupResult } = Promise; test("structurally compatible PromiseLike", async () => { await Native.resolve(7).finally(() => { expect(Promise.resolve(7)).resolves.toBe(7); return read(); }); });`,
				Output: []string{
					`interface Task<T> extends PromiseLike<T> {} declare function read(): PromiseLike<number>; interface CleanupResult { finally(cleanup: () => void | Task<number>): Promise<number>; } const Native: { resolve(n: number): CleanupResult } = Promise; test("structurally compatible PromiseLike", async () => { await Native.resolve(7).finally(async () => { await expect(Promise.resolve(7)).resolves.toBe(7); return read(); }); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			// Non-asserting wrappers (`satisfies`, `!`) on a fresh native Promise still autofix.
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
		},
	)
}

func TestRstestValidExpectAmbientAndGlobalPromiseDeclarations(t *testing.T) {
	root := fixtures.GetRootDir()
	root.FS = hostfs.NewOverlayVFS(root.FS, map[string]string{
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
			{
				Code: `test("vendor promise", () => { let seen = 0; vendorBox.then(value => { expect(Promise.resolve(value)).resolves.toBe(7); seen = value; }); expect(seen).toBe(7); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `test("subclass static resolve", () => { SubPromise.resolve(7).then(value => { expect(Promise.resolve(value)).resolves.toBe(7); }); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `test("stored global promise variable", () => { return realPromise.then(value => { expect(Promise.resolve(value)).resolves.toBe(1); }); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
			{
				Code: `test("stored global promise async handler", () => { return realPromise.then(async value => { expect(Promise.resolve(value)).resolves.toBe(1); }); });`,
				Output: []string{
					`test("stored global promise async handler", () => { return realPromise.then(async value => { await expect(Promise.resolve(value)).resolves.toBe(1); }); });`,
				},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "asyncMustBeAwaited"},
				},
			},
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

	t.Run("target-es5", func(t *testing.T) {
		es5Root := fixtures.GetRootDir()
		es5Root.FS = hostfs.NewOverlayVFS(es5Root.FS, map[string]string{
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
				{
					Code: `export {}; const Promise = { from: "fixture" }; test("waits", () => { expect(globalThis.Promise.resolve(7)).resolves.toBe(7); });`,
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
				{
					Code: `type Task<T> = Promise<T>; test("waits for work", (): Task<void> => { expect(Promise.resolve(7)).resolves.toBe(7); return Promise.resolve(); });`,
					Errors: []rule_tester.InvalidTestCaseError{
						{MessageId: "asyncMustBeAwaited"},
					},
				},
			},
		)
	})

	t.Run("target-es2022", func(t *testing.T) {
		es2022Root := fixtures.GetRootDir()
		es2022Root.FS = hostfs.NewOverlayVFS(es2022Root.FS, map[string]string{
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
			},
		)
	})

	t.Run("target-omitted-nodenext-and-lib-es5", func(t *testing.T) {
		nodeRoot := fixtures.GetRootDir()
		nodeRoot.FS = hostfs.NewOverlayVFS(nodeRoot.FS, map[string]string{
			tspath.ResolvePath(nodeRoot.Dir, "tsconfig-nodenext.json"): `{
  "compilerOptions": {
    "module": "NodeNext",
    "strict": true,
    "lib": ["es2015", "es2017", "esnext", "DOM"]
  }
}
`,
			tspath.ResolvePath(nodeRoot.Dir, "env-es5.d.ts"): `interface Promise<T> {
  then<R1 = T>(onfulfilled?: ((v: T) => R1 | Promise<R1>) | null): Promise<R1>;
}
declare function test(name: string, fn: () => void | Promise<void>): void;
declare function expect(v: any): { resolves: { toBe(x: number): Promise<void> } };
declare function start(): Promise<number>;
declare function idle(): Promise<void>;
`,
			tspath.ResolvePath(nodeRoot.Dir, "tsconfig-es2022-lib-es5.json"): `{
  "compilerOptions": {
    "target": "es2022",
    "lib": ["es5"],
    "strict": true
  }
}
`,
		})
		t.Run("nodenext", func(t *testing.T) {
			rule_tester.RunRuleTester(
				nodeRoot,
				"tsconfig-nodenext.json",
				t,
				&valid_expect.ValidExpectRule,
				nil,
				[]rule_tester.InvalidTestCase{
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
		t.Run("es2022-lib-es5", func(t *testing.T) {
			rule_tester.RunRuleTester(
				nodeRoot,
				"tsconfig-es2022-lib-es5.json",
				t,
				&valid_expect.ValidExpectRule,
				nil,
				[]rule_tester.InvalidTestCase{
					{
						Code: `test("explicit Promise<void> under ES2022 + lib ES5", (): Promise<void> => { expect(start()).resolves.toBe(7); return idle(); });`,
						Output: []string{
							`test("explicit Promise<void> under ES2022 + lib ES5", async (): Promise<void> => { await expect(start()).resolves.toBe(7); return idle(); });`,
						},
						Errors: []rule_tester.InvalidTestCaseError{
							{MessageId: "asyncMustBeAwaited"},
						},
					},
				},
			)
		})
		t.Run("exported-generic-result-alias-preserved", func(t *testing.T) {
			aliasRoot := fixtures.GetRootDir()
			aliasRoot.FS = hostfs.NewOverlayVFS(aliasRoot.FS, map[string]string{
				tspath.ResolvePath(aliasRoot.Dir, "factory.ts"): `interface Secret { status: string }
export type Task = Promise<Secret>;
export declare function idle(): Task;
`,
				tspath.ResolvePath(aliasRoot.Dir, "factory-fn.ts"): `interface Secret { status: string }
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
				aliasRoot,
				"tsconfig.json",
				t,
				&valid_expect.ValidExpectRule,
				nil,
				[]rule_tester.InvalidTestCase{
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
						Code: "declare function wrap<T>(v: T): { get action(): unknown; set action(value: T) };\ndeclare function test(n: string, cb: () => Promise<void>): ReturnType<typeof Registry.changed>;\ndeclare function test(n: string, cb: () => void): ReturnType<typeof Registry.sync>;\nexport namespace Registry {\n  declare class Plain { static go(v: string): void }\n  /** @internal */\n  declare class Secret { static go(v: string): void }\n  export function sync() { return wrap(Plain.go); }\n  /** @internal */\n  export function changed() { return wrap(Secret.go); }\n  export const receipt = test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });\n}",
						Errors: []rule_tester.InvalidTestCaseError{
							{MessageId: "asyncMustBeAwaited"},
						},
					},
					{
						Code: "import { Make } from './factory-fn';\ndeclare function test(n: string, cb: () => Promise<void>): ReturnType<typeof Make.changed>;\ndeclare function test(n: string, cb: () => void): ReturnType<typeof Make.sync>;\nexport const receipt = test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });",
						Output: []string{
							"import { Make } from './factory-fn';\ndeclare function test(n: string, cb: () => Promise<void>): ReturnType<typeof Make.changed>;\ndeclare function test(n: string, cb: () => void): ReturnType<typeof Make.sync>;\nexport const receipt = test('works', async () => { await expect(Promise.resolve(7)).resolves.toBe(7); });",
						},
						Errors: []rule_tester.InvalidTestCaseError{
							{MessageId: "asyncMustBeAwaited"},
						},
					},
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
					{
						Code: "import type * as api from './factory-fn';\ndeclare function test(n: string, cb: () => Promise<void>): ReturnType<typeof api.changedAlias>;\ndeclare function test(n: string, cb: () => void): ReturnType<typeof api.syncAlias>;\nexport const chosen: { value: number } = test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });",
						Output: []string{
							"import type * as api from './factory-fn';\ndeclare function test(n: string, cb: () => Promise<void>): ReturnType<typeof api.changedAlias>;\ndeclare function test(n: string, cb: () => void): ReturnType<typeof api.syncAlias>;\nexport const chosen: { value: number } = test('works', async () => { await expect(Promise.resolve(7)).resolves.toBe(7); });",
						},
						Errors: []rule_tester.InvalidTestCaseError{
							{MessageId: "asyncMustBeAwaited"},
						},
					},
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
						Code: "export namespace Other { export const x = 1; }\ntype T12 = { left: T0; right: T0 };\ntype T11 = { left: T12; right: T12 };\ntype T10 = { left: T11; right: T11 };\ntype T9 = { left: T10; right: T10 };\ntype T8 = { left: T9; right: T9 };\ntype T7 = { left: T8; right: T8 };\ntype T6 = { left: T7; right: T7 };\ntype T5 = { left: T6; right: T6 };\ntype T4 = { left: T5; right: T5 };\ntype T3 = { left: T4; right: T4 };\ntype T2 = { left: T3; right: T3 };\ntype T1 = { left: T2; right: T2 };\ntype T0 = { left: T1; right: T1 };\ndeclare function test(n: string, cb: () => Promise<void>): { root: T0 };\ndeclare function test(n: string, cb: () => void): { root: T0 };\nexport const receipt = test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });",
						Output: []string{
							"export namespace Other { export const x = 1; }\ntype T12 = { left: T0; right: T0 };\ntype T11 = { left: T12; right: T12 };\ntype T10 = { left: T11; right: T11 };\ntype T9 = { left: T10; right: T10 };\ntype T8 = { left: T9; right: T9 };\ntype T7 = { left: T8; right: T8 };\ntype T6 = { left: T7; right: T7 };\ntype T5 = { left: T6; right: T6 };\ntype T4 = { left: T5; right: T5 };\ntype T3 = { left: T4; right: T4 };\ntype T2 = { left: T3; right: T3 };\ntype T1 = { left: T2; right: T2 };\ntype T0 = { left: T1; right: T1 };\ndeclare function test(n: string, cb: () => Promise<void>): { root: T0 };\ndeclare function test(n: string, cb: () => void): { root: T0 };\nexport const receipt = test('works', async () => { await expect(Promise.resolve(7)).resolves.toBe(7); });",
						},
						Errors: []rule_tester.InvalidTestCaseError{
							{MessageId: "asyncMustBeAwaited"},
						},
					},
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
						Code: "import { idle } from './factory';\ndeclare function test<R>(name: string, cb: () => R): number;\nexport const id = test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); return idle(); });",
						Output: []string{
							"import { idle } from './factory';\ndeclare function test<R>(name: string, cb: () => R): number;\nexport const id = test('works', async () => { await expect(Promise.resolve(7)).resolves.toBe(7); return idle(); });",
						},
						Errors: []rule_tester.InvalidTestCaseError{
							{MessageId: "asyncMustBeAwaited"},
						},
					},
					{
						Code: "import * as api from './factory-fn';\ndeclare function test(n: string, cb: () => Promise<void>): ReturnType<typeof api.pick>;\ndeclare function test(n: string, cb: () => void): typeof api.visible;\nexport const receipt = test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });",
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
				},
			)
		})
		// Under `alwaysAwait: true`, a callback whose contextual return type
		// requires `Promise<R>` (`R extends object`) must keep `return await`
		// instead of stripping `return` to `Promise<void>` (TS2345).
		t.Run("preserve-returned-assertion-object", func(t *testing.T) {
			constrainedRoot := fixtures.GetRootDir()
			constrainedRoot.FS = hostfs.NewOverlayVFS(constrainedRoot.FS, map[string]string{
				tspath.ResolvePath(constrainedRoot.Dir, "runner.d.ts"): `interface Assertion {
  to: { equal(v: unknown): Promise<Assertion> };
}
declare function test<R extends object>(title: string, cb: () => Promise<R>): void;
declare function expect(v: unknown): { resolves: Assertion };
`,
				tspath.ResolvePath(constrainedRoot.Dir, "tsconfig-runner.json"): `{
  "compilerOptions": {
    "module": "NodeNext",
    "strict": true,
    "lib": ["es2015", "es2017", "esnext", "DOM"]
  }
}
`,
			})
			rule_tester.RunRuleTester(
				constrainedRoot,
				"tsconfig-runner.json",
				t,
				&valid_expect.ValidExpectRule,
				nil,
				[]rule_tester.InvalidTestCase{
					{
						Code:    `export {}; const Promise = { label: "request" }; test("works", () => { return expect(globalThis.Promise.resolve(7)).resolves.to.equal(7); });`,
						Options: map[string]interface{}{"alwaysAwait": true},
						Output: []string{
							`export {}; const Promise = { label: "request" }; test("works", async () => { return await expect(globalThis.Promise.resolve(7)).resolves.to.equal(7); });`,
						},
						Errors: []rule_tester.InvalidTestCaseError{
							{MessageId: "asyncMustBeAwaited"},
						},
					},
				},
			)
		})
	})
}

func TestValidExpectPromiseAllLinearScaling(t *testing.T) {
	var b1 strings.Builder
	b1.WriteString("test('many awaited Promise.all assertions', async () => {\n")
	for range 2000 {
		b1.WriteString("  await Promise.all([expect(p).resolves.toBe(1)]);\n")
	}
	b1.WriteString("});\n")

	var b2 strings.Builder
	b2.WriteString("test('many const-bound awaited assertions', async () => {\n")
	for i := range 2000 {
		fmt.Fprintf(&b2, "  const c%d = expect(p).resolves.toBe(1);\n", i)
	}
	b2.WriteString("  await Promise.all([")
	for i := range 2000 {
		if i > 0 {
			b2.WriteString(", ")
		}
		fmt.Fprintf(&b2, "c%d", i)
	}
	b2.WriteString("]);\n});\n")

	var b3 strings.Builder
	b3.WriteString("test('many un-awaited assertions in one Promise.resolve array', async () => {\n  await Promise.resolve([\n")
	for i := range 2000 {
		fmt.Fprintf(&b3, "    expect(p).resolves.toBe(%d),\n", i)
	}
	b3.WriteString("  ]);\n});\n")

	var b4 strings.Builder
	b4.WriteString("test('many pure literal assertions in one Promise.resolve array', async () => {\n  await Promise.resolve([\n")
	for i := range 500 {
		fmt.Fprintf(&b4, "    expect(Promise.resolve(%d)).resolves.toBe(%d),\n", i, i)
	}
	b4.WriteString("  ]);\n});\n")

	var b5 strings.Builder
	b5.WriteString("let check: any;\n")
	for i := range 400 {
		fmt.Fprintf(&b5, "check = function () { expect(p).resolves.toBe(%d); };\ntest('c%d', check);\n", i, i)
	}

	var b6 strings.Builder
	b6.WriteString("declare const cond: boolean;\nconst register = test")
	for range 400 {
		b6.WriteString(".skipIf(cond)")
	}
	b6.WriteString(";\n")
	for i := range 400 {
		fmt.Fprintf(&b6, "register('r%d', ctx => { expect(p).resolves.toBe(%d); });\n", i, i)
	}

	var b7 strings.Builder
	b7.WriteString("let run = test;\nconst base = run;\nrun = base.skipIf(false);\n")
	for i := range 400 {
		fmt.Fprintf(&b7, "{ const register = run.skipIf(false); register('g%d', ctx => { expect(p).resolves.toBe(%d); }); }\n", i, i)
	}

	var b8 strings.Builder
	b8.WriteString("let timers: any = require('node:timers');\n")
	for i := range 400 {
		fmt.Fprintf(&b8, "test('t%d', finish => { expect(p).resolves.toBe(%d); timers.setImmediate(finish); });\n", i, i)
	}

	var b9 strings.Builder
	b9.WriteString("const rows = [[1], ...[...[...[[2]]]]];\n")
	for i := range 400 {
		fmt.Fprintf(&b9, "test.each(rows)('r%d', (id, finish) => { expect(Promise.resolve(id)).resolves.toBe(id); fs.access('f', finish); });\n", i)
	}

	var b10 strings.Builder
	for i := range 4000 {
		fmt.Fprintf(&b10, "test('p%d', (): Promise<void> => { expect(Promise.resolve(%d)).resolves.toBe(%d); return Promise.resolve(); });\n", i, i, i)
	}

	var b11 strings.Builder
	for i := range 4000 {
		fmt.Fprintf(&b11, "interface Promise<T> { readonly p%d?: number; }\n", i)
	}
	for i := range 4000 {
		fmt.Fprintf(&b11, "test('m%d', (): Promise<void> => { expect(Promise.resolve(%d)).resolves.toBe(%d); return Promise.resolve(); });\n", i, i, i)
	}

	var b12 strings.Builder
	for i := range 4000 {
		fmt.Fprintf(&b12, "interface P { readonly p%d?: number; }\n", i)
	}
	b12.WriteString("const P = Promise;\n")
	for i := range 4000 {
		fmt.Fprintf(&b12, "test('a%d', async () => { await P.resolve(%d).finally(() => { expect(P.resolve(%d)).resolves.toBe(%d); }); });\n", i, i, i, i)
	}

	var b13 strings.Builder
	b13.WriteString("type Status = ")
	for i := range 1024 {
		if i > 0 {
			b13.WriteString(" | ")
		}
		fmt.Fprintf(&b13, "'s%d'", i)
	}
	b13.WriteString(";\n")
	for i := range 1024 {
		fmt.Fprintf(&b13, "test('u%d', (): Promise<Status> => { expect(Promise.resolve(%d)).resolves.toBe(%d); return Promise.resolve('s%d' as Status); });\n", i, i, i, i)
	}

	var b14 strings.Builder
	b14.WriteString("interface Ready {\n")
	for i := range 1024 {
		fmt.Fprintf(&b14, "  finally(cb: () => Promise<number>, tag: 'k%d'): Promise<string>;\n", i)
	}
	b14.WriteString("  finally(cb: () => void | object): Promise<'ready'>;\n}\n")
	b14.WriteString("const Native: { resolve(v: number): Ready } = Promise;\n")
	for i := range 1024 {
		fmt.Fprintf(&b14, "test('o%d', async () => { await Native.resolve(%d).finally(() => { expect(Promise.resolve(%d)).resolves.toBe(%d); }); });\n", i, i, i, i)
	}

	helper := rule_tester.NewProgramHelper(fixtures.GetRootDir())
	for _, tc := range []struct {
		name         string
		code         string
		wantDiagSize int
	}{
		{name: "many-promise-all", code: b1.String(), wantDiagSize: 0},
		{name: "many-const-bound", code: b2.String(), wantDiagSize: 0},
		{name: "many-floating-array", code: b3.String(), wantDiagSize: 2000},
		{name: "many-pure-floating-array", code: b4.String(), wantDiagSize: 500},
		{name: "reused-callback-binding", code: b5.String(), wantDiagSize: 400},
		{name: "shared-registration-chain", code: b6.String(), wantDiagSize: 400},
		{name: "cyclic-derived-runners", code: b7.String(), wantDiagSize: 400},
		{name: "shared-let-timers", code: b8.String(), wantDiagSize: 400},
		{name: "nested-spread-shared-rows", code: b9.String(), wantDiagSize: 400},
		{name: "many-annotated-promise-callbacks", code: b10.String(), wantDiagSize: 4000},
		{name: "many-merged-promise-augmentations", code: b11.String(), wantDiagSize: 4000},
		{name: "many-merged-alias-interfaces", code: b12.String(), wantDiagSize: 4000},
		{name: "many-shared-wide-union-callbacks", code: b13.String(), wantDiagSize: 1024},
		{name: "many-shared-overloads-1024x1024", code: b14.String(), wantDiagSize: 1024},
	} {
		program, sourceFile, err := helper.CreateTestProgram(tc.code, tc.name+".ts", "tsconfig.json")
		if err != nil {
			t.Fatalf("%s: CreateTestProgram: %v", tc.name, err)
		}
		var diagnostics []rule.RuleDiagnostic
		linter.LintSingleFile(linter.LintSingleFileOptions{
			Program:     lintprogram.NewFromCompiler(program),
			File:        sourceFile.FileName().AsString(),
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
		if len(diagnostics) != tc.wantDiagSize {
			t.Fatalf("%s reported %d diagnostics; want %d", tc.name, len(diagnostics), tc.wantDiagSize)
		}
		if tc.name == "many-merged-promise-augmentations" || tc.name == "many-merged-alias-interfaces" || tc.name == "many-shared-wide-union-callbacks" || tc.name == "many-shared-overloads-1024x1024" {
			for i, d := range diagnostics {
				if len(d.Fixes()) == 0 {
					t.Fatalf("%s diagnostic %d had no fix; expected autofix", tc.name, i)
				}
			}
		}
	}
}

func TestValidExpectSourceOnlyMode(t *testing.T) {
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
			name:         "floating-promise-try-arg.ts",
			code:         `async function run(pending: Promise<unknown>[]) { const p = Promise.resolve(1); await Promise.try(check => pending.push(check), expect(p).resolves.toBe(1)); }`,
			wantDiagSize: 1,
		},
		{
			name:         "awaited-const-binding.ts",
			code:         `async function run() { const p = Promise.resolve(1); const check = expect(p).resolves.toBe(1); await check; }`,
			wantDiagSize: 0,
		},
		{
			name:         "awaited-const-nested-promise-all.ts",
			code:         `async function run() { const p = Promise.resolve(1); const assertion = expect(p).resolves.toBe(1); await Promise.all([Promise.all([assertion])]); }`,
			wantDiagSize: 0,
		},
		{
			name:         "source-only-typeof-query.ts",
			code:         `test("t", () => { const p = expect(Promise.resolve(1)).resolves.toBe(1); type P = typeof p; });`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "source-only-unread-const-with-prop-name.ts",
			code:         `test("t", () => { const res = expect(p).resolves.toBe(1); const obj = { res: 1 }; });`,
			wantDiagSize: 1,
			wantHasFix:   true,
		},
		{
			name:         "source-only-poll-builder-return.ts",
			code:         `test("t", () => { expect(p).resolves.toBe(1); return expect.poll(() => 42); });`,
			wantDiagSize: 2,
			wantHasFix:   false,
		},
		{
			name:         "source-only-poll-matcher-return.ts",
			code:         `test("t", () => { expect(p).resolves.toBe(1); return expect.poll(() => 42).toBe(42); });`,
			wantDiagSize: 1,
			wantHasFix:   true,
		},
		{
			name:         "source-only-poll-bind-return.ts",
			code:         `test("t", () => { expect(p).resolves.toBe(1); return expect.poll(() => 42).toBe.bind(null, 42); });`,
			wantDiagSize: 2,
			wantHasFix:   false,
		},
		{
			name:         "source-only-poll-value-of-return.ts",
			code:         `test("t", () => { expect(p).resolves.toBe(1); return expect.poll(read).toBe(42).valueOf(); });`,
			wantDiagSize: 1,
			wantHasFix:   true,
		},
		{
			name:         "source-only-poll-locale-string-return.ts",
			code:         `test("t", () => { expect(p).resolves.toBe(1); return expect.poll(read).toBe.toLocaleString(); });`,
			wantDiagSize: 2,
			wantHasFix:   false,
		},
		{
			name:         "source-only-poll-fn-value-of-return.ts",
			code:         `test("t", () => { expect(p).resolves.toBe(1); return expect.poll(read).toBe.valueOf(); });`,
			wantDiagSize: 2,
			wantHasFix:   false,
		},
		{
			name:         "source-only-subclass-value-of-return.ts",
			code:         `class Reading extends Promise<number> { valueOf() { return 42; } } test("t", () => { expect(p).resolves.toBe(1); return Reading.resolve(42).then(x => x).valueOf(); });`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "source-only-promise-resolve-value-of.ts",
			code:         `test("t", () => { expect(p).resolves.toBe(1); return Promise.resolve(42).valueOf(); });`,
			wantDiagSize: 1,
			wantHasFix:   true,
		},
		{
			name:         "source-only-spied-promise-resolve-value-of.ts",
			code:         `const p = Promise.resolve(1); rs.spyOn(p, 'valueOf').mockReturnValue(42); test("t", () => { expect(p).resolves.toBe(1); return Promise.resolve(p).valueOf(); });`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "source-only-poll-to-string-call.ts",
			code:         `test("t", () => { expect(p).resolves.toBe(1); return expect.poll(() => 42).toBe(42).toString.call(null); });`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "source-only-non-promise-catch-builder.ts",
			code:         `test("t", () => { expect(p).resolves.toBe(1); return schema.catch(0); });`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "source-only-non-expect-resolves-builder.ts",
			code:         `test("t", () => { expect(p).resolves.toBe(1); return stub.resolves(42); });`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "source-only-custom-promise-static-method.ts",
			code:         `test("t", () => { expect(p).resolves.toBe(1); return Promise.syncTag(); });`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "source-only-client-expect-method-return.ts",
			code:         `test("t", () => { expect(p).resolves.toBe(1); return client.expect().resolves.status(); });`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "source-only-new-promise-then-return.ts",
			code:         `test("t", () => { expect(p).resolves.toBe(1); return new Promise(resolve => resolve(2)).then(v => v); });`,
			wantDiagSize: 1,
			wantHasFix:   true,
		},
		{
			name:         "source-only-multi-stmt-standalone-helper.ts",
			code:         `function start() { expect(p).resolves.toBe(1); return new Promise(resolve => { log.push("started"); resolve(42); }); }`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "source-only-global-assign-worker.ts",
			code:         `function Worker() { return expect(p).resolves.toBe(1); } globalWorker = Worker;`,
			options:      []any{map[string]any{"alwaysAwait": true}},
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "source-only-promise-all-value-of.ts",
			code:         `test("t", () => { expect(p).resolves.toBe(1); return Promise.all([42]).valueOf(); });`,
			wantDiagSize: 1,
			wantHasFix:   true,
		},
		{
			name:         "source-only-named-fn-expr-instanceof.ts",
			code:         `const inspect = function Worker(value: unknown) { expect(p).resolves.toBe(1); return value instanceof Worker; };`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "source-only-awaited-catch.ts",
			code:         `const loadSchema = async () => ({ catch(cb: (ctx: { input: string }) => void) { return { parse(input: string) { cb({ input }); } }; } }); test("t", async () => { (await loadSchema()).catch(({ input }) => { expect(Promise.resolve(input)).resolves.toBe("bad"); }).parse("bad"); });`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "source-only-promise-resolve-p-then.ts",
			code:         `test("t", () => { const p = Promise.resolve(7); Promise.resolve(p).then(value => { expect(Promise.resolve(value)).resolves.toBe(7); }); });`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "source-only-single-return-json-parse.ts",
			code:         `function checkJson() { return expect(Promise.resolve(JSON.parse("{"))).resolves.toEqual({}); }`,
			options:      []any{map[string]any{"alwaysAwait": true}},
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "source-only-spied-promise-like-var.ts",
			code:         `test("t", () => { const p: PromiseLike<number> = Promise.resolve(7); let seen = 0; p.then(() => { expect(Promise.resolve(7)).resolves.toBe(7); seen = 7; }); expect(seen).toBe(7); });`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "source-only-promise-done-param-handler.ts",
			code:         `test("t", () => { return Promise.resolve(7).then(done => { expect(Promise.resolve(done)).resolves.toBe(7); }); });`,
			wantDiagSize: 1,
			wantHasFix:   true,
		},
		{
			name:         "source-only-promise-primitive-const.ts",
			code:         `test("t", () => { const value: number = 7; return Promise.resolve(value).then(() => { expect(Promise.resolve(value)).resolves.toBe(7); }); });`,
			wantDiagSize: 1,
			wantHasFix:   true,
		},
		{
			name:         "source-only-top-level-promise-interface.ts",
			code:         `interface Promise<T> { readonly traceId?: string; } test("script global Promise augmentation", (): Promise<void> => { expect(Promise.resolve(1)).resolves.toBe(1); return Promise.resolve(); });`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "source-only-module-detection-force-promise-interface.ts",
			code:         `interface Promise<T> extends globalThis.Promise<T> { readonly traceId?: string; } test("checks the result", (): Promise<void> => { expect(globalThis.Promise.resolve(7)).resolves.toBe(7); return globalThis.Promise.resolve(); });`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "source-only-declare-global-promise-augment.ts",
			code:         `export {}; declare global { interface Promise<T> { readonly traceId?: string; } } test("declare global Promise augmentation", (): Promise<void> => { expect(Promise.resolve(1)).resolves.toBe(1); return Promise.resolve(); });`,
			wantDiagSize: 1,
			wantHasFix:   true,
		},
		{
			name:         "source-only-cleanup-target-sync.ts",
			code:         `interface CleanupTarget { finally(cleanup: () => undefined): Promise<number>; } test("uses a synchronous cleanup", async () => { await (Promise.resolve(7).then as () => CleanupTarget)().finally(() => { expect(Promise.resolve(7)).resolves.toBe(7); }); });`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "source-only-cast-promise-alias-sync.ts",
			code:         `interface CleanupTarget { finally(cleanup: () => undefined): Promise<number>; } interface NativeApi { resolve(n: number): CleanupTarget; } const P = Promise as unknown as NativeApi; test("cast Promise alias", async () => { await P.resolve(7).finally(() => { expect(Promise.resolve(7)).resolves.toBe(7); }); });`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "source-only-typed-promise-alias-sync.ts",
			code:         `interface CleanupResult { finally(cleanup: () => void | Promise<number>): Promise<number>; } const Native: { resolve(n: number): CleanupResult } = Promise; test("typed Promise alias", async () => { await Native.resolve(7).finally(() => { expect(Promise.resolve(7)).resolves.toBe(7); }); });`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "source-only-fresh-promise-satisfies.ts",
			code:         `test("satisfies on fresh promise", async () => { await (Promise.resolve(7) satisfies Promise<number>).finally(() => { expect(Promise.resolve(7)).resolves.toBe(7); }); });`,
			wantDiagSize: 1,
			wantHasFix:   true,
		},
		{
			name:         "source-only-fresh-promise-non-null.ts",
			code:         `test("non-null assertion on fresh promise", async () => { await Promise.resolve(7)!.finally(() => { expect(Promise.resolve(7)).resolves.toBe(7); }); });`,
			wantDiagSize: 1,
			wantHasFix:   true,
		},
		{
			name:         "source-only-top-level-runtime-promise-collision.ts",
			code:         `export {}; const Promise = { from: "fixture" }; test("waits", () => { expect(globalThis.Promise.resolve(7)).resolves.toBe(7); });`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "source-only-always-await-preserves-return.ts",
			code:         `test("works", async () => { return expect(Promise.resolve(7)).resolves.to.equal(7); });`,
			options:      []any{map[string]any{"alwaysAwait": true}},
			wantDiagSize: 1,
			wantHasFix:   true,
			wantOutput:   `test("works", async () => { return await expect(Promise.resolve(7)).resolves.to.equal(7); });`,
		},
		{
			name:         "source-only-same-file-ambient-overloads.ts",
			code:         `import { expect } from '@rstest/core'; declare function test(title: string, cb: () => Promise<void>): number; declare function test(title: string, cb: () => void): string; const result = test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); const text: string = result; void text;`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "source-only-window-index-signature-no-crash.ts",
			code:         "import { test, expect } from '@rstest/core'; declare global { interface Window { [key: `app_${string}`]: unknown } } test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });",
			wantDiagSize: 1,
			wantHasFix:   true,
		},
		{
			name:         "source-only-declare-global-promise-then-overloads.ts",
			code:         `import { expect } from '@rstest/core'; declare global { interface Promise<T> { then(cb: (value: T) => Promise<void>): Promise<'async'>; then(cb: (value: T) => void): Promise<'sync'>; } } const receipt = Promise.resolve(7).then(() => { expect(Promise.resolve(7)).resolves.toBe(7); }); const expected: Promise<'sync'> = receipt; void expected;`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "source-only-declare-global-import-meta-rstest-overloads.ts",
			code:         `import { expect } from '@rstest/core'; declare global { interface ImportMeta { rstest: { test(title: string, cb: () => Promise<void>): number; test(title: string, cb: () => void): string; }; } } const result = import.meta.rstest.test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); const text: string = result; void text;`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "source-only-declare-global-import-meta-env-still-fixes.ts",
			code:         `import { expect } from '@rstest/core'; declare global { interface ImportMeta { readonly env: { NODE_ENV: string }; } } import.meta.rstest.test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });`,
			wantDiagSize: 1,
			wantHasFix:   true,
		},
		{
			name:         "source-only-declare-module-matchers-only-still-fixes.ts",
			code:         `import { test, expect } from '@rstest/core'; declare module '@rstest/core' { interface Matchers<T> { toBeReady(): T } } test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });`,
			wantDiagSize: 1,
			wantHasFix:   true,
		},
		{
			name:         "source-only-window-test-does-not-block-bare-test.ts",
			code:         `import { expect } from '@rstest/core'; declare global { interface Window { test(t: string, cb: () => Promise<void>): number; test(t: string, cb: () => void): string; } } test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });`,
			wantDiagSize: 1,
			wantHasFix:   true,
		},
		{
			name:         "source-only-create-require-import-meta-url.ts",
			code:         `import { createRequire } from 'node:module'; const require = createRequire(import.meta.url); const { test: spec, expect } = require('@rstest/core'); spec('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });`,
			wantDiagSize: 1,
			wantHasFix:   true,
		},
		{
			name:         "source-only-non-null-asserted-imported-test.ts",
			code:         `import { test as spec, expect } from '@rstest/core'; spec!('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });`,
			wantDiagSize: 1,
			wantHasFix:   true,
		},
		{
			name:         "source-only-declare-module-interface-only-modifier-overloads.ts",
			code:         `import { test, expect } from '@rstest/core'; declare module '@rstest/core' { interface TestAPI { only(title: string, cb: () => Promise<void>): number; only(title: string, cb: () => void): string; } } const result = test.only('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); const text: string = result; void text;`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "source-only-declare-module-export-default-class-overloads.ts",
			code:         `import mod, { expect } from '@rstest/core'; declare module '@rstest/core' { export default class DefaultApi { static test(title: string, cb: () => Promise<void>): number; static test(title: string, cb: () => void): string; } } const result = mod.test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); const text: string = result; void text;`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "source-only-nodejs-require-overload-create-require-url.ts",
			code:         `import { createRequire } from 'node:module'; import { expect } from '@rstest/core'; declare global { namespace NodeJS { interface Require { (id: '@rstest/core'): { test(title: string, cb: () => undefined): void } } } } const require = createRequire(import.meta.url); const { test } = require('@rstest/core'); test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "source-only-nodejs-require-overload-create-require-filename.ts",
			code:         `import { createRequire } from 'node:module'; import { expect } from '@rstest/core'; declare global { namespace NodeJS { interface Require { (id: '@rstest/core'): { test(title: string, cb: () => undefined): void } } } } const require = createRequire(__filename); const { test } = require('@rstest/core'); test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "source-only-import-meta-index-signature-matching-rstest.ts",
			code:         "import { expect } from '@rstest/core'; declare global { interface ImportMeta { [key: `rstest${string}`]: { test(t: string, cb: () => Promise<void>): number; test(t: string, cb: () => void): string } } } const result = import.meta.rstest.test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); const text: string = result; void text;",
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "source-only-import-meta-index-signature-unrelated-app-still-fixes.ts",
			code:         "import { expect } from '@rstest/core'; declare global { interface ImportMeta { [key: `APP_${string}`]: string } } import.meta.rstest.test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });",
			wantDiagSize: 1,
			wantHasFix:   true,
		},
		{
			name:         "source-only-worker-global-scope-self-test-overload.ts",
			code:         `export {}; declare global { interface WorkerGlobalScope { test(t: string, cb: () => Promise<void>): number; test(t: string, cb: () => void): string } } const result = self.test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); const text: string = result; void text;`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "source-only-strict-script-block-function-does-not-block-outer-test.ts",
			code:         `"use strict"; { function test() {} } test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });`,
			wantDiagSize: 1,
			wantHasFix:   true,
		},
		{
			name:         "source-only-dotted-namespace-globalThis-test.ts",
			code:         `import { expect } from '@rstest/core'; declare global { namespace globalThis.test { function only(title: string, cb: () => undefined): void } } globalThis.test.only('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "source-only-event-target-self-test-overload.ts",
			code:         `export {}; declare global { interface EventTarget { test(t: string, cb: () => Promise<void>): number; test(t: string, cb: () => void): string } } const result = self.test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); const text: string = result; void text;`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "source-only-nodejs-require-unrelated-literal-create-require-still-fixes.ts",
			code:         `import { createRequire } from 'node:module'; declare global { namespace NodeJS { interface Require { (id: './settings.json'): { debug: boolean } } } } const require = createRequire(import.meta.url); const { test, expect } = require('@rstest/core'); test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });`,
			wantDiagSize: 1,
			wantHasFix:   true,
		},
		{
			name:         "source-only-promise-index-signature-then-number-still-fixes.ts",
			code:         "import { expect } from '@rstest/core'; declare global { interface Promise<T> { [key: `then${number}`]: unknown } } Promise.resolve(1).then(() => { expect(Promise.resolve(7)).resolves.toBe(7); });",
			wantDiagSize: 1,
			wantHasFix:   true,
		},
		{
			name:         "source-only-declare-global-import-equals-shadows-local-base.ts",
			code:         `import { expect } from '@rstest/core'; interface Hooks { readonly label?: string } declare namespace Harness { interface Browser { test(name: string, cb: () => Promise<void>): number; test(name: string, cb: () => void): string } } declare global { export import Hooks = Harness.Browser; interface Window extends Hooks {} } const id: string = window.test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); void id;`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "source-only-private-interface-same-named-const-window.ts",
			code:         `import { expect } from '@rstest/core'; interface TestEnvironmentExtras { readonly fixtureBaseUrl: string } const TestEnvironmentExtras = { fixtureBaseUrl: 'http://localhost' }; declare global { interface Window extends TestEnvironmentExtras {} } window.test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });`,
			wantDiagSize: 1,
			wantHasFix:   true,
		},
		{
			name:         "source-only-private-interface-reexport-from-remote-window.ts",
			code:         `import { expect } from '@rstest/core'; interface TestEnvironmentExtras { readonly fixtureBaseUrl: string } export type { TestEnvironmentExtras as ExternalExtras } from './remote.js'; declare global { interface Window extends TestEnvironmentExtras {} } window.test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });`,
			wantDiagSize: 1,
			wantHasFix:   true,
		},
		{
			name:         "source-only-export-import-merged-namespace-interface-stays-guarded.ts",
			code:         `import { expect } from '@rstest/core'; interface Hooks {} namespace Hooks { export type Version = 1 } export import PublicHooks = Hooks; declare module './case.test.js' { interface PublicHooks { test(name: string, cb: () => Promise<void>): number; test(name: string, cb: () => void): string } } declare global { interface Window extends Hooks {} } const id: string = window.test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); void id;`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "source-only-declare-global-function-selects-global-interface.ts",
			code:         `import { expect } from '@rstest/core'; interface BrowserHarness { readonly label?: string } declare global { function BrowserHarness(): void; interface Window extends BrowserHarness {} } const id: string = window.test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); void id;`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "source-only-declare-global-namespace-selects-global-interface.ts",
			code:         `import { expect } from '@rstest/core'; interface BrowserHarness { readonly label?: string } declare global { namespace BrowserHarness { export const version: number } interface Window extends BrowserHarness {} } const id: string = window.test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); }); void id;`,
			wantDiagSize: 1,
			wantHasFix:   false,
		},
		{
			name:         "source-only-unrelated-namespace-const-keeps-private-interface-window.ts",
			code:         `import { expect } from '@rstest/core'; namespace Other { export const Fixtures = 1 } interface Fixtures { readonly port: number } declare global { interface Window extends Fixtures {} } window.test('works', () => { expect(Promise.resolve(7)).resolves.toBe(7); });`,
			wantDiagSize: 1,
			wantHasFix:   true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fileName := tspath.ResolvePath(root.Dir, tc.name)
			fs := hostfs.NewOverlayVFS(root.FS, map[string]string{fileName: tc.code})
			host := hostfs.CreateCompilerHost(root.Dir, fs)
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
			if tc.wantDiagSize > 0 {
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
			}
		})
	}
}

func TestValidExpectMultiRuleAtomicSyncAutofix(t *testing.T) {
	// A sibling rule editing the arrow head (`x =>` -> `(x) =>`) conflicts with
	// valid-expect's `async ` insertion. Because every fixable diagnostic in a
	// sync function carries its own `async ` fix atomically, neither assertion
	// emits a bare `await` into a synchronous function on pass 1.
	code := "test('t', x => {\n  expect(p1).resolves.toBe(1);\n  expect(p2).resolves.toBe(2);\n});\n"
	helper := rule_tester.NewProgramHelper(fixtures.GetRootDir())
	program, sourceFile, err := helper.CreateTestProgram(code, "multi-rule-atomic.ts", "tsconfig.json")
	if err != nil {
		t.Fatal(err)
	}
	var diagnostics []rule.RuleDiagnostic
	linter.LintSingleFile(linter.LintSingleFileOptions{
		Program:     lintprogram.NewFromCompiler(program),
		File:        sourceFile.FileName().AsString(),
		HasTypeInfo: true,
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{
				{
					Name:     "synthetic/arrow-parens",
					Severity: rule.SeverityError,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						return rule.RuleListeners{
							ast.KindArrowFunction: func(node *ast.Node) {
								params := node.Parameters()
								if len(params) != 1 {
									return
								}
								r := utils.TrimNodeTextRange(ctx.SourceFile, params[0])
								ctx.ReportNodeWithDeferredFixes(params[0], rule.RuleMessage{Id: "parens", Description: "wrap"}, func() []rule.RuleFix {
									return []rule.RuleFix{rule.RuleFixReplaceRange(r, "("+ctx.SourceFile.Text()[r.Pos():r.End()]+")")}
								})
							},
						}
					},
				},
				{
					Name:     valid_expect.ValidExpectRule.Name,
					Severity: rule.SeverityError,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						return valid_expect.ValidExpectRule.Run(ctx, nil)
					},
				},
			}
		},
		Consumer: rule.DiagnosticConsumer{
			Demand: rule.EditDemandAutofix,
			Report: func(d rule.RuleDiagnostic) {
				diagnostics = append(diagnostics, d)
			},
		},
	})
	fixed, _, didFix := linter.ApplyRuleFixes(code, diagnostics)
	if !didFix {
		t.Fatal("expected pass 1 to apply arrow-parens fix")
	}
	wantPass1 := "test('t', (x) => {\n  expect(p1).resolves.toBe(1);\n  expect(p2).resolves.toBe(2);\n});\n"
	if fixed != wantPass1 {
		t.Fatalf("pass 1 output mismatch:\ngot:\n%s\nwant:\n%s", fixed, wantPass1)
	}
}
