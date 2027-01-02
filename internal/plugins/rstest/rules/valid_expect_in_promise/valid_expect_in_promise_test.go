package valid_expect_in_promise_test

import (
	"slices"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/linter/engine"
	"github.com/web-infra-dev/rslint/internal/plugins/rstest/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/rstest/rules/valid_expect_in_promise"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func TestValidExpectInPromiseRule(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&valid_expect_in_promise.ValidExpectInPromiseRule,
		[]rule_tester.ValidTestCase{
			{Code: `test("case", async (context) => { await promise.then(value => context.expect(value).toBe(1)); });`},
			{Code: `test("case", (context) => promise.then(value => context.expect(value).toBe(1)));`},
			{Code: `test("case", () => { try { return promise.then(value => expect(value).toBe(1)); } catch (error) {} });`},
			{Code: `test("case", async () => { try { return promise.then(value => expect(value).toBe(1)); } catch (error) {} });`},
			{Code: `test("case", async () => { const pending = promise.then(value => assert.equal(value, 1)); await pending; });`},
			{Code: `test("case", () => { const pending = promise.then(value => assert.equal(value, 1)); expect(pending).resolves.toBeUndefined(); });`},
			{Code: `test("case", () => expect(promise.then(value => assert.equal(value, 1))).resolves.toBeUndefined());`},
			{Code: `test("case", async () => { await expect(promise.then(() => { expect(1).toBe(1); })).resolves["to" + "Be"](undefined); });`},
			{Code: `test("case", () => condition ? promise.then(value => assert.equal(value, 1)) : Promise.resolve());`},
			{Code: `test("case", () => condition && promise.then(value => assert.equal(value, 1)));`},
			{Code: `test("case", () => { const [pending] = [promise.then(value => assert.equal(value, 1))]; return pending; });`},
			{Code: `test("case", () => { const { pending } = { pending: promise.then(value => assert.equal(value, 1)) }; return pending; });`},
			{Code: `test("case", () => { let pending; [pending] = [promise.then(value => assert.equal(value, 1))]; return pending; });`},
			{Code: `test("case", () => { let pending; ({ pending } = { pending: promise.then(value => assert.equal(value, 1)) }); return pending; });`},
			// A logical assignment stores the chain, only conditionally, so the
			// binding is real and the value it may leave in place survives.
			{Code: `test("case", async () => { let pending; pending ||= promise.then(value => expect(value).toBe(1)); await pending; });`},
			{Code: `test("case", async () => { let pending; pending ??= promise.then(value => assert.equal(value, 1)); await pending; });`},
			{Code: `test("case", async () => { let pending = other; pending &&= promise.then(value => expect(value).toBe(1)); await pending; });`},
			{Code: `test("case", async () => { let pending; await (pending ||= promise.then(value => expect(value).toBe(1))); });`},
			{Code: `test("case", async () => { let pending = promise.then(value => expect(value).toBe(1)); pending ||= other; await pending; });`},
			// Every operator that carries the chain into the binding binds it,
			// the same way the value walks up to a direct await.
			{Code: `test("case", async () => { let pending = fallback || promise.then(value => expect(value).toBe(1)); await pending; });`},
			{Code: `test("case", async () => { let pending = fallback ?? promise.then(value => expect(value).toBe(1)); await pending; });`},
			{Code: `test("case", async () => { let pending = ready && promise.then(value => expect(value).toBe(1)); await pending; });`},
			{Code: `test("case", async () => { let pending = condition ? promise.then(value => expect(value).toBe(1)) : other; await pending; });`},
			{Code: `test("case", async () => { let pending = (setup(), promise.then(value => expect(value).toBe(1))); await pending; });`},
			{Code: `test("case", async () => { let pending = other; pending = pending || promise.then(value => expect(value).toBe(1)); await pending; });`},
			// The longhand of a preserving logical assignment keeps the promise
			// the binding already holds, because a promise is truthy.
			{Code: `test("case", async () => { let pending = promise.then(value => assert.equal(value, 1)); pending = pending || other; await pending; });`},
			// An array in a binding is consumed element-wise.
			{Code: `test("case", async () => { const pending = [promise.then(value => expect(value).toBe(1))]; await Promise.all(pending); });`},
			{Code: `test("case", async () => { const pending = [promise.then(value => expect(value).toBe(1))]; for await (const settled of pending) {} });`},
			{Code: `test("case", async () => { for await (const settled of [promise.then(value => expect(value).toBe(1))]) {} });`},
			// A spread carries every element of the binding into the literal,
			// and an element access reaches one of them, so both keep an
			// element-wise consumption of the binding.
			{Code: `test("case", async () => { const pending = [promise.then(value => expect(value).toBe(1))]; await Promise.all([...pending]); });`},
			{Code: `test("case", async () => { const pending = [promise.then(value => expect(value).toBe(1))]; await Promise.all([...pending, other()]); });`},
			{Code: `test("case", async () => { const pending = [promise.then(value => expect(value).toBe(1))]; for await (const settled of [...pending]) {} });`},
			{Code: `test("case", async () => { const pending = [promise.then(value => expect(value).toBe(1))]; await pending[0]; });`},
			// Every chain in the literal binds to the same identifier, and one
			// element-wise consumption of the binding consumes all of them.
			{Code: `test("case", async () => { const pending = [first.then(value => expect(value).toBe(1)), second.then(value => expect(value).toBe(2))]; await Promise.all(pending); });`},
			{Code: `test("case", async () => { const pending = [first.then(value => expect(value).toBe(1)), second.then(value => expect(value).toBe(2))]; for await (const settled of pending) {} });`},
			{Code: `test("case", async () => { const pending = [first.then(value => expect(value).toBe(1)), second.then(value => expect(value).toBe(2))]; await Promise.all([...pending]); });`},
			{Code: `test("case", async () => { const pending = [first.then(value => expect(value).toBe(1)), second.then(value => expect(value).toBe(2)), third.then(value => expect(value).toBe(3))]; await Promise.all(pending); });`},
			// A `for await` over a literal holding the binding consumes it, just
			// as `Promise.all` in that position does.
			{Code: `test("case", async () => { const pending = promise.then(value => expect(value).toBe(1)); for await (const settled of [pending]) {} });`},
			{Code: `test("case", async () => { const pending = promise.then(value => assert.equal(value, 1)); try { await pending; } catch (error) { throw error; } });`},
			{Code: `test("case", async () => { const pending = promise.then(value => assert.equal(value, 1)); if (!ready) { throw new Error("no"); } await pending; });`},
			{Code: `test("case", async () => { const pending = promise.then(value => assert.equal(value, 1)); try { setup(); await pending; } catch (error) { throw error; } });`},
			{Code: `test("case", async () => { const pending = promise.then(value => assert.equal(value, 1)); try { throw new Error("no"); } finally { cleanup(); } });`},
			{Code: `test("case", async () => { const pending = promise.then(value => assert.equal(value, 1)); try { await pending; } finally { cleanup(); } });`},
			{Code: `try { test("case", async () => { const pending = promise.then(value => expect(value).toBe(1)); await pending; }); } catch (error) {}`},
			{Code: `try { test("case", () => { const pending = promise.then(value => expect(value).toBe(1)); return Promise.resolve(pending); }); } catch (error) {}`},
			{Code: `try { test("case", () => { const pending = promise.then(value => expect(value).toBe(1)); return Promise.all([pending]); }); } catch (error) {}`},
			{Code: `import assert from "node:assert"; test("case", () => { promise.then(value => assert.equal(value, 1)); });`},
			{Code: `import { assert } from "chai"; test("case", () => { promise.then(value => assert.equal(value, 1)); });`},
			{Code: `const assert = createAssertionLibrary(); test("case", () => { promise.then(value => assert.equal(value, 1)); });`},
			{Code: `function handler() { queue.then(handler); } test("case", () => promise.then(handler));`},
			{Code: `function first() { queue.then(second); } function second() { queue.then(first); } test("case", () => promise.then(first));`},
			{Code: `function handler(value) { expect(value).toBe(1); return queue.then(handler); } test("case", () => promise.then(handler));`},
			{Code: `let handler; test("case", () => promise.then(handler));`},
			{Code: `declare const handler: () => void; test("case", () => promise.then(handler));`},
			{Code: `let handler: (value: unknown) => void; beforeEach(() => { handler = value => expect(value).toBe(1); }); test("case", () => promise.then(handler));`},
			{Code: `test("case", () => { promise.then(value => this.assert(value)); });`},
			{Code: `test("case", () => { promise.then(value => /a/.assert(value)); });`},
			{Code: `test("case", () => { promise.then(value => this.expect(value).toBe(1)); });`},
			// Transparent TypeScript assertions around bindings, direct consumption, and async expect sinks.
			{Code: `test("case", async () => { const pending = promise.then(v => expect(v).toBe(1)) as Promise<void>; await pending; });`},
			{Code: `test("case", async () => { const pending = promise.then(v => expect(v).toBe(1))!; await (pending as Promise<void>); });`},
			{Code: `test("case", () => promise.then(v => expect(v).toBe(1)) satisfies Promise<unknown>);`},
			{Code: `test("case", async () => { await (<Promise<void>>promise.then(v => expect(v).toBe(1))); });`},
			{Code: `test("case", async () => { const pending = promise.then(v => expect(v).toBe(1)); await expect(pending as Promise<void>).resolves.toBeUndefined(); });`},
			// Reassigned promise chains and array element consumption.
			{Code: `test("case", async () => { let p = load().then(x => expect(x).toBe(1)); p = (p as Promise<void>).then(() => {}); await p; });`},
			{Code: `test("case", async () => { let p = load().then(x => expect(x).toBe(1)); p = p.then().finally(cleanup); await p; });`},
			{Code: `test("case", async () => { let p = load().then(x => expect(x).toBe(1)); p = (setup(), p).finally(cleanup); await p; });`},
			{Code: `test("case", async () => { const pending = [promise.then(v => expect(v).toBe(1))]; await pending?.[0]; });`},
			{Code: `test("case", async () => { const pending = [promise.then(v => expect(v).toBe(1))]; const [i] = [0]; await pending[i]; });`},
			{Code: `test("case", async () => { const pending = [promise.then(v => expect(v).toBe(1))]; await pending[pending.length - 1]; });`},
			{Code: `test("case", async () => { const pending = [promise.then(v => expect(v).toBe(1))]; pending.reverse(); await Promise.all(pending); });`},
			{Code: `test("case", async () => { const pending = [promise.then(v => expect(v).toBe(1))]; pending[0] = pending[0].finally(cleanup); await Promise.all(pending); });`},
			// Local jumps targeting inner switch/loop/label still reach rethrow or leave finally non-suppressing.
			{Code: `test("switch", async () => { try { await load().then(x => expect(x).toBe(1)); } catch (e) { switch (e) { case 1: log(e); break; } throw e; } });`},
			{Code: `test("finally-switch", async () => { try { await load().then(x => expect(x).toBe(1)); } finally { switch (x) { case 1: break; } } });`},
		},
		[]rule_tester.InvalidTestCase{
			// A key behind parentheses is a chain the identifier table cannot
			// answer, so it also covers the raw-text fallback in
			// sourceMayContainPromiseChain.
			{
				Code: `test("case", () => { promise[("then")](value => expect(value).toBe(1)); });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
					Message:   "This promise should either be returned or awaited to ensure the assertions in its chain are called",
					Line:      1,
					Column:    22,
				}},
			},
			{
				Code: "test(\"case\", () => { promise[\uFEFF(\"then\")](value => expect(value).toBe(1)); });",
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
					Message:   "This promise should either be returned or awaited to ensure the assertions in its chain are called",
					Line:      1,
					Column:    22,
				}},
			},
			{
				Code: `test("case", (context) => { promise.then(value => context.expect(value).toBe(1)); });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
					Message:   "This promise should either be returned or awaited to ensure the assertions in its chain are called",
					Line:      1,
					Column:    29,
				}},
			},
			{
				Code: `test.for([1])("case", (row, context) => { promise.then(value => context.expect(value).toBe(row)); });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
					Line:      1,
					Column:    43,
				}},
			},
			{
				Code: `test("case", () => { promise.then(value => assert.equal(value, 1)); });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
					Line:      1,
					Column:    22,
				}},
			},
			{
				Code: `import { assert, test } from "@rstest/core"; test("case", () => { promise.then(value => assert.equal(value, 1)); });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
					Line:      1,
					Column:    67,
				}},
			},
			{
				Code: `import * as rstest from "@rstest/core"; rstest.test("case", () => { promise.then(value => rstest.assert.equal(value, 1)); });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
					Line:      1,
					Column:    69,
				}},
			},
			{
				Code: `import.meta.rstest.test("case", () => { promise.then(value => import.meta.rstest.assert.equal(value, 1)); });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
					Line:      1,
					Column:    41,
				}},
			},
			{
				Code: `const { assert, test } = import.meta.rstest; test("case", () => { promise.then(value => assert.equal(value, 1)); });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
					Line:      1,
					Column:    67,
				}},
			},
			{
				Code: `const api = import.meta.rstest; api.test("case", () => { promise.then(value => api.assert.equal(value, 1)); });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
					Line:      1,
					Column:    58,
				}},
			},
			{
				Code: `let api = import.meta.rstest; test("case", () => { promise.then(value => api.assert.equal(value, 1)); });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
				}},
			},
			{
				Code: `let rstest = require("@rstest/core"); test("case", () => { promise.then(value => rstest.assert.equal(value, 1)); });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
				}},
			},
			{
				Code: `import r = require("@rstest/core"); test("case", () => { promise.then(value => r.assert.equal(value, 1)); });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
				}},
			},
			{
				Code: `const method = "equal"; test("case", () => { promise.then(value => import.meta.rstest.assert[method](value, 1)); });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
				}},
			},
			{
				Code: `test("case", () => { promise.then(value => import.meta.rstest!.expect(value).toBe(1)); });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
				}},
			},
			{
				Code: `test("case", () => { promise.then(value => import.meta.rstest!.assert.equal(value, 1)); });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
				}},
			},
			{
				Code: `test("case", () => { promise.then(value => (import.meta.rstest as typeof import("@rstest/core")).expect(value).toBe(1)); });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
				}},
			},
			{
				Code: `import { expect, test } from "@rstest/playwright"; test("case", async ({ page }) => { page.goto("url").then(() => expect(page).toBeDefined()); });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
					Line:      1,
					Column:    87,
				}},
			},
			{
				Code: `test("case", () => { promise.then(value => assert(value)); });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
				}},
			},
			{
				Code: `import * as rstest from "@rstest/core"; rstest.test("case", () => { promise.then(value => rstest.assert(value)); });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
				}},
			},
			{
				Code: `test("case", () => { promise.then(value => expect(value).to.be.ok).then(value => assert.equal(value, 1)); });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
				}},
			},
			{
				Code: `function handler(value) { assert.equal(value, 1); } test("one", () => { promise.then(handler); }); test("two", () => { promise.then(handler); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "expectInFloatingPromise"},
					{MessageId: "expectInFloatingPromise"},
				},
			},
			{
				Code: `function leaf(value) { assert.equal(value, 1); } function shared() { return queue.then(leaf); } test("one", () => { promise.then(shared); }); test("two", () => { promise.then(shared); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "expectInFloatingPromise"},
					{MessageId: "expectInFloatingPromise"},
				},
			},
			{
				Code: `function leaf(value) { assert.equal(value, 1); } function shared() { queue.then(leaf); } test("one", () => promise.then(shared)); test("two", () => promise.then(shared));`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "expectInFloatingPromise"},
				},
			},
			{
				Code: `test("case", async () => { const pending = promise.then(value => assert.equal(value, 1)); try { await pending; } catch {} });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
				}},
			},
			{
				Code: `test("case", async () => { const pending = promise.then(value => assert.equal(value, 1)); try { await pending; } finally { return; } });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
				}},
			},
			{
				Code: `test("case", () => { const pending = promise.then(value => assert.equal(value, 1)); return Promise.all([[pending]]); });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
				}},
			},
			{
				Code: `test("case", () => { let pending; [pending] = [promise.then(value => assert.equal(value, 1))]; log(pending); });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
				}},
			},
			{
				Code: `test("case", () => { let pending; ({ pending } = { pending: promise.then(value => assert.equal(value, 1)) }); log(pending); });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
				}},
			},
			{
				Code: `test("case", async () => { let pending; pending ||= promise.then(value => expect(value).toBe(1)); });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
					Line:      1,
					Column:    41,
					EndColumn: 97,
				}},
			},
			// A chain stored by a logical assignment floats from the
			// assignment, and one handed to another call from its statement.
			{
				Code: `test("case", async () => { obj.pending ||= promise.then(value => expect(value).toBe(1)); });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
					Line:      1,
					Column:    28,
					EndColumn: 88,
				}},
			},
			{
				Code: `test("case", () => { list.push(promise.then(value => expect(value).toBe(1))); });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
					Line:      1,
					Column:    22,
					EndColumn: 78,
				}},
			},
			{
				Code: `test("case", () => { helper(promise.then(value => expect(value).toBe(1))); });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
					Line:      1,
					Column:    22,
					EndColumn: 75,
				}},
			},
			// Awaiting an array does not await its elements.
			{
				Code: `test("case", async () => { const pending = [promise.then(value => expect(value).toBe(1))]; await pending; });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
				}},
			},
			// `p = p && other` always replaces the promise p holds.
			{
				Code: `test("case", async () => { let pending = promise.then(value => expect(value).toBe(1)); pending = pending && other; await pending; });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
				}},
			},
			// A promise is truthy, so `&&=` always replaces the one p holds.
			{
				Code: `test("case", async () => { let pending = promise.then(value => expect(value).toBe(1)); pending &&= other; await pending; });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
				}},
			},
			// A compound arithmetic assignment does not store the promise.
			{
				Code: `test("case", async () => { let count = 0; count += promise.then(value => assert.equal(value, 1)); await count; });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
				}},
			},
			{
				Code: `test("case", () => { const pending = promise.then(value => assert.equal(value, 1)); return condition ? pending : other; });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
				}},
			},
			{
				Code: `test("case", () => { const pending = promise.then(value => assert.equal(value, 1)); return condition && pending; });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
				}},
			},
			{
				Code: `test("case", async () => { const pending = promise.then(value => assert.equal(value, 1)); try { throw new Error("caught"); } catch {} });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
				}},
			},
			{
				Code: `test("case", async () => { const pending = promise.then(value => assert.equal(value, 1)); try { throw new Error("suppressed"); } finally { return; } });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
				}},
			},
			// A write only preserves the promise a binding holds when every
			// path through the right-hand side evaluates to it.
			{
				// a conditional drops the promise on the branch that is not the binding.
				Code: `test("case", async () => { let pending = promise.then(value => assert.equal(value, 1)); pending = condition ? pending : other; await pending; });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
				}},
			},
			{
				// a truthy left operand of `||` replaces the promise.
				Code: `test("case", async () => { let pending = promise.then(value => assert.equal(value, 1)); pending = other || pending; await pending; });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
				}},
			},
			{
				// a non-nullish left operand of `??` replaces the promise.
				Code: `test("case", async () => { let pending = promise.then(value => assert.equal(value, 1)); pending = other ?? pending; await pending; });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
				}},
			},
			{
				// a falsy left operand of `&&` becomes the value.
				Code: `test("case", async () => { let pending = promise.then(value => assert.equal(value, 1)); pending = ready && pending; await pending; });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
				}},
			},
			// Reading an arbitrary property or non-chain member does not consume a promise binding.
			{
				Code:   `test("case", async () => { const p = promise.then(v => assert.equal(v, 1)); await p.foo; });`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}},
			},
			{
				Code:   `test("case", async () => { const pending = [promise.then(v => expect(v).toBe(1))]; await pending.length; });`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}},
			},
			{
				Code:   `test("case", async () => { const pending = [promise.then(v => expect(v).toBe(1))]; await pending[0].foo; });`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}},
			},
			{
				Code:   `test("case", async () => { const pending = [promise.then(v => expect(v).toBe(1))]; await pending[0]['foo']; });`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}},
			},
			{
				Code:   `test("case", async () => { const pending = [promise.then(v => expect(v).toBe(1))]; await pending[0]['then']; });`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}},
			},
			{
				Code:   `test("case", async () => { const pending = [promise.then(v => expect(v).toBe(1))]; await pending[0].then(() => {})['foo']; });`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}},
			},
			{
				Code:   `test("case", async () => { let p = load().then(x => expect(x).toBe(1)); p = p.foo().then(() => {}); await p; });`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}},
			},
			// Chained `.catch` on a binding or passing an indexed element to Promise.all/Promise.resolve does not clear the binding.
			{
				Code:   `test("case", async () => { const p = Promise.resolve(2).then(x => expect(x).toBe(1)); await p.catch(() => {}); });`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}},
			},
			{
				Code:   `test("case", async () => { const pending = [Promise.resolve(0), load().then(x => expect(x).toBe(1))]; await Promise.all([pending[0]]); });`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}},
			},
			{
				Code:   `test("case", async () => { const pending = [load().then(x => expect(x).toBe(1))]; pending[0] = Promise.resolve(); await Promise.resolve(pending[0]); });`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}},
			},
			{
				Code:   `test("case", async () => { const pending = [load().then(x => expect(x).toBe(1))]; await Promise.resolve(pending["length"]); });`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}},
			},
			{
				Code:   `test("case", async () => { const p = load().then(x => expect(x).toBe(1)); await expect(p["foo"]).resolves.toBe(1); });`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}},
			},
			{
				Code:   `test("case", async () => { const p = load().then(x => expect(x).toBe(1)); await Promise.all([p["foo"]]); });`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}},
			},
			{
				Code:   `test("case", async () => { const p = load().then(x => expect(x).toBe(1)); await Promise.resolve(p["foo"]); });`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}},
			},
			// Early return inside catch suppresses awaited rejection.
			{
				Code:   `test("case", async () => { try { await load().then(x => expect(x).toBe(1)); } catch (e) { if (cond) return; throw e; } });`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}},
			},
			// Type-only declarations sharing a handler's name do not hide the runtime function.
			{
				Code:   `function check(x: number) { expect(x).toBe(1); } type check = (x: number) => void; test("case", () => { Promise.resolve(2).then(check); });`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}},
			},
		},
	)
}

// The rule reports a floating promise only when it carries an Rstest
// assertion, so `expect` and `assert` have to resolve through
// `rstack/test` — the Rstack CLI's re-export of the Rstest core API — as well.
func TestValidExpectInPromiseRstackTestModule(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&valid_expect_in_promise.ValidExpectInPromiseRule,
		[]rule_tester.ValidTestCase{
			{Code: `import { expect, test } from "rstack/test"; test("case", async () => { await promise.then(value => expect(value).toBe(1)); });`},
			{Code: `import { assert, test } from "rstack/test"; test("case", async () => { await promise.then(value => assert.equal(value, 1)); });`},
			// An `assert` out of a sibling subpath is not the Rstest assertion.
			{Code: `import { assert } from "rstack/lib"; test("case", () => { promise.then(value => assert.equal(value, 1)); });`},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code: `import { expect, test } from "rstack/test"; test("case", () => { promise.then(value => expect(value).toBe(1)); });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
					Line:      1,
					Column:    66,
				}},
			},
			{
				Code: `import { assert, test } from "rstack/test"; test("case", () => { promise.then(value => assert.equal(value, 1)); });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
					Line:      1,
					Column:    66,
				}},
			},
			{
				Code: `import * as rstest from "rstack/test"; rstest.test("case", () => { promise.then(value => rstest.assert.equal(value, 1)); });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
					Line:      1,
					Column:    68,
				}},
			},
			{
				Code: `import * as rstest from "rstack/test"; rstest.test("case", () => { promise.then(value => rstest.assert(value)); });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
				}},
			},
		},
	)
}

func TestValidExpectInPromiseDeterministicOrder(t *testing.T) {
	t.Parallel()

	const code = `function shared(v) { assert.equal(v, 1); }
test("one", () => { promise.then(shared); });
test("two", () => { promise.then(shared); });
test("three", () => { promise.then(shared); });
test("four", () => { promise.then(shared); });
`
	root := fixtures.GetRootDir()
	filePath := tspath.ResolvePath(root.Dir, "determinism.ts")
	fs := hostfs.NewOverlayVFS(root.FS, map[string]string{filePath: code})
	host := hostfs.CreateCompilerHost(root.Dir, fs)
	compilerProgram, err := hostfs.CreateProgram(true, fs, root.Dir, "tsconfig.json", host)
	if err != nil {
		t.Fatalf("CreateProgram failed: %v", err)
	}
	prog := lintprogram.NewFromCompiler(compilerProgram)

	type diagPos struct {
		line int
		col  int
		id   string
	}
	expected := []diagPos{
		{line: 2, col: 21, id: "expectInFloatingPromise"},
		{line: 3, col: 21, id: "expectInFloatingPromise"},
		{line: 4, col: 23, id: "expectInFloatingPromise"},
		{line: 5, col: 22, id: "expectInFloatingPromise"},
	}

	for iter := range 50 {
		var got []diagPos
		engine.LintSingleFile(engine.LintSingleFileOptions{
			Program:     prog,
			File:        filePath,
			HasTypeInfo: true,
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name:     valid_expect_in_promise.ValidExpectInPromiseRule.Name,
					Severity: rule.SeverityError,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						return valid_expect_in_promise.ValidExpectInPromiseRule.Run(ctx, nil)
					},
				}}
			},
			Consumer: rule.DiagnosticConsumer{
				Demand: rule.EditDemandNone,
				Report: func(d rule.RuleDiagnostic) {
					lineIdx, colIdx := scanner.GetECMALineAndUTF16CharacterOfPosition(d.SourceFile, d.Range.Pos())
					got = append(got, diagPos{
						line: lineIdx + 1,
						col:  int(colIdx) + 1,
						id:   d.Message.Id,
					})
				},
			},
		})
		if !slices.Equal(got, expected) {
			t.Fatalf("iteration %d: diagnostics order mismatch\ngot:  %#v\nwant: %#v", iter, got, expected)
		}
	}
}
