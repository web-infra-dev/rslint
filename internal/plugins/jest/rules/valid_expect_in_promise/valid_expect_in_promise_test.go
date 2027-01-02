package valid_expect_in_promise_test

import (
	"slices"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/scanner"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/linter/engine"
	"github.com/web-infra-dev/rslint/internal/plugins/jest/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/jest/rules/valid_expect_in_promise"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func TestValidExpectInPromiseRule(t *testing.T) {
	root := fixtures.GetRootDir()
	const assignFields = "tsconfig.assign.json"
	root.FS = hostfs.NewOverlayVFS(root.FS, map[string]string{
		tspath.ResolvePath(root.Dir, assignFields): `{"extends":"./tsconfig.json","compilerOptions":{"useDefineForClassFields":false}}`,
	})
	rule_tester.RunRuleTester(
		root,
		"tsconfig.json",
		t,
		&valid_expect_in_promise.ValidExpectInPromiseRule,
		[]rule_tester.ValidTestCase{
			// The local factory is initialized before the await. A later
			// failure in the factory cannot skip consuming the promise.
			{Code: `/** @jsx h */
test("case", async () => {
  const h = () => null;
  const p = promise.then(v => expect(v).toBe(1));
  try { throw 1; } catch { <div data={await p} />; } finally {}
});`, Tsx: true},
			// A compound assignment must read the property before its RHS.
			{Code: `test("case", () => { try { (null as any).x += promise.then(v => expect(v).toBe(1)); } catch {} });`},
			{Code: `test("case", () => { try { (null as any).x = 1; promise.then(v => expect(v).toBe(1)); } catch {} });`},
			// An internally caught null dereference cannot invoke a getter.
			{Code: `test("case", () => { const p = promise.then(v => expect(v).toBe(1)); try { class C { static { try { (null as any).x; } catch {} } static x = 1; } return p; } catch {} });`},
			// Defining a public field on a fresh class bypasses inherited setters.
			{Code: `test("case", () => { const p = promise.then(v => expect(v).toBe(1)); try { class C { static x = 1; } return p; } catch {} });`},
			{Code: `test("case", () => { const p = promise.then(v => expect(v).toBe(1)); try { class C { static x: number; } return p; } catch {} });`, TSConfig: assignFields},
			{Code: `test("case", () => { const p = promise.then(v => expect(v).toBe(1)); try { class C { static { try { Object.freeze(this); } catch {} } static #x = 1; } return p; } catch {} });`},
			{Code: `test("case", () => { const p = promise.then(v => expect(v).toBe(1)); try { class C { static { try { Object.freeze(this); } catch {} } } return p; } catch {} });`},
			{Code: `test("case", () => { Object.defineProperty(Object.prototype, "x", { configurable: true, get() { throw 1; } }); const p = promise.then(v => expect(v).toBe(1)); try { try { throw {x: undefined}; } catch ({x}) { return p; } finally {} } catch {} });`},
			{Code: `test("case", () => { Object.defineProperty(Array.prototype, "0", { configurable: true, get() { throw 1; } }); const p = promise.then(v => expect(v).toBe(1)); try { try { throw [undefined]; } catch ({0: x}) { return p; } finally {} } catch {} });`},
			{Code: `test("case", async () => { const p = promise.then(v => expect(v).toBe(1)); String.prototype[Symbol.iterator] = () => { throw 1; }; try { throw 1; } catch { for (const x of [1]) {} return p; } finally {} });`},
			{Code: `test("case", async () => { const p = promise.then(v => expect(v).toBe(1)); String.prototype[Symbol.iterator] = () => { throw 1; }; try { throw 1; } catch { [...[1]]; return p; } finally {} });`},
			{Code: `test("case", async () => { const p = promise.then(v => expect(v).toBe(1)); Array.prototype[Symbol.iterator] = () => { throw 1; }; try { throw 1; } catch { [..."a"]; return p; } finally {} });`},
			{Code: `test("case", () => { Object.defineProperty(Object.prototype, "x", { configurable: true, get() { throw 1; } }); const p = promise.then(v => expect(v).toBe(1)); try { try { throw {x: 1}; } catch ({x}) { return p; } finally {} } catch {} });`},
			{Code: `test("case", () => { Object.defineProperty(Array.prototype, "0", { configurable: true, get() { throw 1; } }); const p = promise.then(v => expect(v).toBe(1)); try { try { throw [void 0]; } catch ({0: x}) { return p; } finally {} } catch {} });`},
			{Code: `test("case", async () => { const p = promise.then(v => expect(v).toBe(1)); const x = 1n; try { throw 1; } catch { await x; return p; } finally {} });`},
			{Code: `test("case", async () => { const p = promise.then(v => expect(v).toBe(1)); try { throw 1; } catch { for (const [x = x] of "a") {} return p; } finally {} });`},
			{Code: `test("case", async () => { const p = promise.then(v => expect(v).toBe(1)); const key = 'value'; try { throw {value: 1}; } catch ({[key]: x = x}) {} finally {} return p; });`},
			{Code: `test("case", async () => { const p = promise.then(v => expect(v).toBe(1)); try { throw 'a'; } catch ([x = x]) {} finally {} return p; });`},
			{Code: `test("case", async () => { const p = promise.then(v => expect(v).toBe(1)); try { throw {__proto__: {}, x: 1}; } catch ({x, ...rest}) {} finally {} return p; });`},
			{Code: `test("case", () => { const p = promise.then(v => expect(v).toBe(1)); try { throw { __proto__: /a/, source: 1 }; } catch ({source}) { return p; } finally {} });`},
			{Code: `test("case", async () => { const p = promise.then(v => expect(v).toBe(1)); try { await { then: 0 }; return p; } catch {} });`},
			{Code: `test("case", () => { const p = promise.then(v => expect(v).toBe(1)); try { throw 1; } catch (e) { if (e != null) {} } finally {} return p; });`},
			{Code: `test("case", () => { const p = promise.then(v => expect(v).toBe(1)); const n = 1; try { throw 1; } catch { const x = n + 1; } finally {} return p; });`},
			{Code: `test("case", () => { const p = promise.then(v => expect(v).toBe(1)); try { throw 1; } catch { for (let i = 0, j = i; false;) {} } finally {} return p; });`},
			{Code: `test("case", () => { const p = promise.then(v => expect(v).toBe(1)); try { throw [1]; } catch ([x = x]) { return p; } finally {} });`},
			{Code: `test("case", () => { const p = promise.then(v => expect(v).toBe(1)); try { if (this) throw [1]; throw [null]; } catch ([x = x]) { return p; } finally {} });`},
			{Code: `test("case", () => { const p = promise.then(v => expect(v).toBe(1)); try { throw { value: [0] }; } catch ({ value: [x = x] }) { return p; } finally {} });`},
			{Code: `test("case", () => { const p = promise.then(v => expect(v).toBe(1)); const key = "value"; try { throw {}; } catch ({ [key]: x = 0 }) { return p; } finally {} });`},
			{Code: `test("case", () => { const p = promise.then(v => expect(v).toBe(1)); globalThis.console.log("ok"); const key = "value"; try { throw {}; } catch ({ [key]: x = 0 }) { return p; } finally {} });`},
			{Code: `test("case", async () => { let p; <div key={(p = promise.then(v => expect(v).toBe(1)), 1)}>{(await p, null)}</div>; });`, Tsx: true},
			{Code: `test("case", () => { const p = promise.then(v => expect(v).toBe(1)); let err; try { throw 1; } catch (e) { err = e; } finally {} return p; });`},
			{Code: `test("case", () => { const p = promise.then(v => expect(v).toBe(1)); try { throw { message: 1 }; } catch ({message}) { void message; } finally {} return p; });`},
			{Code: `test("case", () => { const p = promise.then(v => expect(v).toBe(1)); try { throw [1]; } catch ([x, y = x]) {} finally {} return p; });`},
			{Code: `test("case", () => { const p = promise.then(v => expect(v).toBe(1)); try { throw 1; } catch { for (const x of [1]) { void x; } } finally {} return p; });`},
			{Code: `test("case", () => { let p; do { try { continue; } finally { p = promise.then(v => expect(v).toBe(1)); } } while (false); return p; });`},
			{Code: `test("case", async () => { const p = promise.then(v => expect(v).toBe(1)); done: { try { break done; } finally { await p; } } });`},
			{Code: `test("case", async () => { const p = promise.then(v => expect(v).toBe(1)); do { try { continue; } finally { await p; } } while (false); });`},
			{Code: `test("case", async () => { const p = promise.then(v => expect(v).toBe(1)); outer: { try { try { if (flag) break outer; } finally { log(); } } finally { await p; } } });`},
			{Code: `test("case", async () => { const p = promise.then(v => expect(v).toBe(1)); let failed = false; try { throw 1; } catch { failed = true; } finally {} return p; });`},
			{Code: `test("case", async () => { const p = promise.then(v => expect(v).toBe(1)); let x; const key = 0; try { throw 1; } catch { ({ [key]: x } = [1]); return p; } finally {} });`},
			{Code: `test("case", async () => { const p = promise.then(v => expect(v).toBe(1)); const key = 0; try { throw 1; } catch { const { [key]: x } = [1]; return p; } finally {} });`},
			{Code: `test("case", () => { const p = promise.then(v => expect(v).toBe(1)); try { try { throw {values: [0]}; } catch ({values: [i]}) { return p; } } catch {} });`},
			{Code: `test("case", () => { const p = promise.then(v => expect(v).toBe(1)); try { try { throw (this ? [[0]] : [[1]]); } catch ([[i]]) { return p; } } catch {} });`},
			{Code: `test("case", () => { const p = promise.then(v => expect(v).toBe(1)); try { try { throw (true ? [[0]] : [null]); } catch ([[i]]) { return p; } } catch {} });`},
			{Code: `test("case", () => { const p = promise.then(v => expect(v).toBe(1)); try { throw 1; } catch { for (const [[x]] of [[[0]]]) {} return p; } finally {} });`},
			{Code: `test("case", async () => { const p = promise.then(v => expect(v).toBe(1)); try { throw 1; } catch { for await (const x of [...[1], , 2]) {} return p; } finally {} });`},
			{Code: `test("case", () => { const p = promise.then(v => expect(v).toBe(1)); try { try { throw [[0]]; } catch ([[i]]) { return p; } } catch {} });`},
			{Code: `test("case", () => { const a = [promise.then(v => expect(v).toBe(1))]; try { const { [0 as const]: [i] } = [[0]]; return a[i]; } catch {} });`},
			{Code: `test("case", () => { const a = [promise.then(v => expect(v).toBe(1))]; try { const { [-0]: [i] } = [[0]]; return a[i]; } catch {} });`},
			{Code: `test("case", () => { const a = [promise.then(v => expect(v).toBe(1))]; try { const { [0]: [i] = [0] } = []; return a[i]; } catch {} });`},
			{Code: `test("case", () => { const a = [promise.then(v => expect(v).toBe(1))]; try { const { [0]: [i] } = ['0']; return a[i]; } catch {} });`},
			{Code: `test("case", () => { const a = [promise.then(v => expect(v).toBe(1))]; try { const { [0]: [i] } = [[0]]; return a[i]; } catch {} });`},
			{Code: `test("case", () => { const p = promise.then(v => expect(v).toBe(1)); try { throw 1; } catch { for (const k in { get x() { throw 2; } }) {} return p; } finally {} });`},
			{Code: `test("case", () => { const p = promise.then(v => expect(v).toBe(1)); try { ({...{ __proto__: null, x: 1 }}); return p; } catch {} });`},
			{Code: `test("case", async () => { const p = promise.then(v => expect(v).toBe(1)); try { throw 1; } catch { for await (const k of [1]) {} return p; } finally {} });`},
			{Code: `test("case", () => { const a = [promise.then(v => expect(v).toBe(1))]; try { const [[i]] = [[0]]; return a[i]; } catch {} });`},
			{Code: `test("case", () => { const a = [promise.then(v => expect(v).toBe(1))]; try { const idx = [...(true ? [0] : [0])]; return a[idx[0]]; } catch {} });`},
			{Code: `test("case", () => { const p = promise.then(v => expect(v).toBe(1)); try { throw 1; } catch { for (const k in {}) {} return p; } finally {} });`},
			{Code: `test("case", () => { const a = [promise.then(v => expect(v).toBe(1))]; try { throw [0]; } catch ([i]) { return a[i]; } finally {} });`},
			{Code: `test("case", () => { const a = [promise.then(v => expect(v).toBe(1))]; try { const idx = [...[0]]; return a[idx[0]]; } catch {} });`},
			{Code: `test("case", () => { const a = [promise.then(v => expect(v).toBe(1))]; try { const [i] = [0]; return a[i]; } catch {} });`},
			{Code: `test("case", () => { const p = promise.then(v => expect(v).toBe(1)); try { throw {}; } catch ({}) { return p; } finally {} });`},
			{Code: `test("case", () => { const p = promise.then(v => expect(v).toBe(1)); try { throw {}; } catch ({...rest}) { return p; } finally {} });`},
			{Code: `test("case", () => { let p; try { try { throw 1; } catch { if (flag) return; p = promise.then(v => expect(v).toBe(1)); } finally {} return p; } catch {} });`},
			{Code: `test("case", async () => { let p; try { for (;;) { try { if (!p) return; await expect(p).resolves.toBeUndefined(); } finally { if (retry()) { p ??= promise.then(v => expect(v).toBe(1)); continue; } } p = null; return; } } finally { await p; } });`},
			{Code: `test("case", function () { let p; for (;;) { try { try { if (this) return p; } finally { if (retry()) { p ??= promise.then(v => expect(v).toBe(1)); throw 1; } } return p; } catch {} } });`},
			{Code: `test("case", () => { try { const p = promise.then(v => expect(v).toBe(1)); try { work(); } catch {} void p; return p; } finally {} });`},
			{Code: `test("case", async () => { const p = promise.then(v => expect(v).toBe(1)); try { await 0; return p; } catch {} finally {} });`},
			{Code: `test("case", () => { let p; try { try { if (a) return; p = promise.then(v => expect(v).toBe(1)); throw 1; } finally {} } catch { return p; } });`},
			{Code: `test("case", () => { const p = promise.then(v => expect(v).toBe(1)); try { const {...rest} = {}; return p; } catch {} finally {} });`},
			{Code: `test("case", () => { const p = promise.then(v => expect(v).toBe(1)); try { try { throw 1; } catch { void p; } finally {} return p; } catch {} });`},
			{Code: `test("case", async () => { const p = promise.then(v => expect(v).toBe(1)); try { await void 0; return p; } catch {} finally {} });`},
			{Code: `test("case", () => {
				const p = promise.then(v => expect(v).toBe(1));
				let failed = false;
				if (flag) {
					try { work(); return p; }
					catch { failed = true; return p; }
					finally { log(failed); }
				}
				return p;
			});`},
			{Code: `test("case", async () => { const p = promise.then(v => expect(v).toBe(1)); try { await (null ?? 0); return p; } catch {} });`},
			{Code: `test("case", async () => { const p = promise.then(v => expect(v).toBe(1)); const n = 1; try { throw 1; } catch { await n; } finally {} return p; });`},
			{Code: `test("case", async () => { const p = promise.then(v => expect(v).toBe(1)); try { await (true && 1); await (false && work()); await (true || work()); await (0 ?? work()); return p; } catch {} });`},
			// A chain created only on normal completion must not leak into the throw path.
			{Code: `test("case", async () => { let p; try { work(); p = promise.then(v => expect(v).toBe(1)); } finally { cleanup(); } await p; });`},
			{Code: `test("case", async () => { const p = promise.then(v => expect(v).toBe(1)); try { if (flag) return; } finally { await p; } });`},
			{Code: `test("case", async () => { const p = promise.then(v => expect(v).toBe(1)); try { work(); } finally { try { more(); } finally { await p; } } });`},
			{Code: `test("case", async () => { await promise.then(value => expect(value).toBe(1)); });`},
			{Code: `test("case", () => promise.then(value => expect(value).toBe(1)));`},
			{Code: `test("case", () => { try { return promise.then(value => expect(value).toBe(1)); } catch (error) {} });`},
			{Code: `test("case", async () => { try { return promise.then(value => expect(value).toBe(1)); } catch (error) {} });`},
			{Code: `test("case", async () => { const pending = promise.then(value => expect(value).toBe(1)); other = 1; await pending; });`},
			{Code: `test("case", () => { const pending = promise.then(value => expect(value).toBe(1)); return Promise.resolve(pending); });`},
			{Code: `test("case", () => { const pending = promise.then(value => expect(value).toBe(1)); return Promise.all([pending]); });`},
			{Code: `test("case", () => { const [pending] = [promise.then(value => expect(value).toBe(1))]; return pending; });`},
			{Code: `test("case", () => { const { pending } = { pending: promise.then(value => expect(value).toBe(1)) }; return pending; });`},
			{Code: `test("case", () => { let pending; [pending] = [promise.then(value => expect(value).toBe(1))]; return pending; });`},
			{Code: `test("case", () => { let pending; ({ pending } = { pending: promise.then(value => expect(value).toBe(1)) }); return pending; });`},
			// A logical assignment stores the chain, only conditionally, so the
			// binding is real and the value it may leave in place survives.
			{Code: `test("case", async () => { let pending; pending ||= promise.then(value => expect(value).toBe(1)); await pending; });`},
			{Code: `test("case", async () => { let pending; pending ??= promise.then(value => expect(value).toBe(1)); await pending; });`},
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
			{Code: `test("case", async () => { let pending = promise.then(value => expect(value).toBe(1)); pending = pending || other; await pending; });`},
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
			{Code: `test("case", () => { const pending = promise.then(value => expect(value).toBe(1)); expect(pending).resolves.toBeUndefined(); });`},
			{Code: `test("case", () => expect(promise.then(value => expect(value).toBe(1))).resolves.toBeUndefined());`},
			{Code: `test("case", () => condition ? promise.then(value => expect(value).toBe(1)) : Promise.resolve());`},
			{Code: `test("case", () => condition && promise.then(value => expect(value).toBe(1)));`},
			{Code: `test("case", async () => { const pending = promise.then(value => expect(value).toBe(1)); if (condition) await pending; else return pending; });`},
			{Code: `test("case", async () => { const pending = promise.then(value => expect(value).toBe(1)); try { await pending; } catch (error) { throw error; } });`},
			{Code: `test("case", async () => { const pending = promise.then(value => expect(value).toBe(1)); if (!ready) { throw new Error("no"); } await pending; });`},
			{Code: `test("case", async () => { const pending = promise.then(value => expect(value).toBe(1)); try { setup(); await pending; } catch (error) { throw error; } });`},
			{Code: `test("case", async () => { const pending = promise.then(value => expect(value).toBe(1)); try { throw new Error("no"); } finally { cleanup(); } });`},
			{Code: `test("case", async () => { const pending = promise.then(value => expect(value).toBe(1)); try { await pending; } finally { cleanup(); } });`},
			{Code: `try { test("case", async () => { const pending = promise.then(value => expect(value).toBe(1)); await pending; }); } catch (error) {}`},
			{Code: `try { test("case", () => { const pending = promise.then(value => expect(value).toBe(1)); return Promise.resolve(pending); }); } catch (error) {}`},
			{Code: `try { test("case", () => { const pending = promise.then(value => expect(value).toBe(1)); return Promise.all([pending]); }); } catch (error) {}`},
			{Code: `test("done", done => { promise.then(value => { expect(value).toBe(1); done(); }); });`},
			{Code: `function callback() { const pending = promise.then(value => expect(value).toBe(1)); return pending; } test("case", callback);`},
			{Code: `function handler(value) { expect(value).toBe(1); } test("one", () => promise.then(handler)); test("two", () => promise.then(handler));`},
			{Code: `function handler() { queue.then(handler); } test("case", () => promise.then(handler));`},
			{Code: `function first() { queue.then(second); } function second() { queue.then(first); } test("case", () => promise.then(first));`},
			{Code: `function handler(value) { expect(value).toBe(1); return queue.then(handler); } test("case", () => promise.then(handler));`},
			{Code: `let handler; test("case", () => promise.then(handler));`},
			{Code: `declare const handler: () => void; test("case", () => promise.then(handler));`},
			{Code: `let handler: (value: unknown) => void; beforeEach(() => { handler = value => expect(value).toBe(1); }); test("case", () => promise.then(handler));`},
			{Code: `test("done", done => { test("nested", () => {}); promise.then(value => { expect(value).toBe(1); done(); }); });`},
			// Transparent TypeScript assertions around bindings, direct consumption,
			// Promise wrappers/aggregators, and async expect sinks.
			{Code: `test("case", async () => { const pending = promise.then(v => expect(v).toBe(1)) as Promise<void>; await pending; });`},
			{Code: `test("case", async () => { const pending = promise.then(v => expect(v).toBe(1))!; await (pending as Promise<void>); });`},
			{Code: `test("case", async () => { await (promise.then(v => expect(v).toBe(1)) as Promise<void>); });`},
			{Code: `test("case", () => promise.then(v => expect(v).toBe(1)) satisfies Promise<unknown>);`},
			{Code: `test("case", async () => { await (<Promise<void>>promise.then(v => expect(v).toBe(1))); });`},
			{Code: `test("case", async () => { await expect(promise.then(v => expect(v).toBe(1)) as Promise<void>).resolves.toBeUndefined(); });`},
			{Code: `test("case", async () => { const pending = promise.then(v => expect(v).toBe(1)); await expect(pending as Promise<void>).resolves.toBeUndefined(); });`},
			{Code: `test("case", async () => { const pending = promise.then(v => expect(v).toBe(1)); await (Promise.resolve(pending as Promise<void>) as Promise<void>); });`},
			{Code: `test("case", async () => { await Promise.all([promise.then(v => expect(v).toBe(1))] as const); });`},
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
			// Plain assignment evaluates the RHS before the member store fails.
			{Code: `test("case", () => { try { (null as any).x = promise.then(v => expect(v).toBe(1)); } catch {} });`, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}}},
			{Code: `test("case", () => { try { (null as any)[0] = promise.then(v => expect(v).toBe(1)); } catch {} });`, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}}},
			// The assignment to p completes, but the failing store prevents
			// the test callback from returning it.
			{Code: `test("case", () => { let p; try { (null as any)[0] = (p = promise.then(v => expect(v).toBe(1))); return p; } catch {} });`, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}}},
			// A throwing invocation can still skip a subsequent return.
			{Code: `/** @jsx h */
test("case", () => {
  const h = () => { throw 1; };
  const p = promise.then(v => expect(v).toBe(1));
  try { <div />; return p; } catch {}
});`, Tsx: true, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}}},
			// A component lookup can fail before the first attribute.
			{Code: `/** @jsx h */
test("case", async () => {
  const h = () => null;
  const p = promise.then(v => expect(v).toBe(1));
  try { throw 1; } catch { <Widget data={await p} />; const Widget = h; } finally {}
});`, Tsx: true, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}}},
			// The block handles its own errors. Defining the field afterwards
			// can independently fail because the constructor is frozen.
			{Code: `test("case", () => { const p = promise.then(v => expect(v).toBe(1)); try { class C { static { try { Object.freeze(this); } catch {} } static x = 1; } return p; } catch {} });`, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}}},
			{Code: `test("case", () => { const p = promise.then(v => expect(v).toBe(1)); try { class C { static { try { Object.freeze(this); } catch {} } static x: number; } return p; } catch {} });`, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}}},
			{Code: `test("case", () => { const p = promise.then(v => expect(v).toBe(1)); try { (null as any)["x"]; return p; } catch {} });`, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}}},
			// Assignment emit can invoke an inherited setter even on a fresh class.
			{Code: `test("case", () => { const p = promise.then(v => expect(v).toBe(1)); try { class C { static x = 1; } return p; } catch {} });`, TSConfig: assignFields, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}}},
			{Code: `test("case", () => { const p = promise.then(v => expect(v).toBe(1)); try { class Outer { static { class Inner { static x = 1; } } } return p; } catch {} });`, TSConfig: assignFields, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}}},
			{Code: `test("case", () => { const p = promise.then(v => expect(v).toBe(1)); try { with (undefined) {} return p; } catch {} });`, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}}},
			{Code: `test("case", () => { const p = promise.then(v => expect(v).toBe(1)); try { for (const x of undefined) {} return p; } catch {} });`, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}}},
			{Code: `test("case", () => { const p = promise.then(v => expect(v).toBe(1)); try { class C extends undefined {} return p; } catch {} });`, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}}},
			{Code: `test("case", () => { const p = promise.then(v => expect(v).toBe(1)); try { using r = Infinity; return p; } catch {} });`, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}}},
			{Code: `test("case", () => { const p = promise.then(v => expect(v).toBe(1)); try { void undefined; let undefined; return p; } catch {} });`, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}}},
			{Code: `test("case", () => { const p = promise.then(v => expect(v).toBe(1)); with ({get undefined() { throw 1; }}) { try { class C { static x = undefined; } return p; } catch {} } });`, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}}},
			{Code: `test("case", () => { const p = promise.then(v => expect(v).toBe(1)); Array.prototype[Symbol.iterator] = () => { throw 1; }; try { throw 1; } catch { [...(this ? [1] : "s")]; return p; } finally {} });`, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}}},
			{Code: `test("case", () => { const p = promise.then(v => expect(v).toBe(1)); String.prototype[Symbol.iterator] = () => { throw 1; }; try { throw 1; } catch { [...(this ? [1] : "s")]; return p; } finally {} });`, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}}},
			{Code: `test("case", () => { Object.defineProperty(globalThis.Object.prototype, "x", { configurable: true, get() { throw 1; } }); const p = promise.then(v => expect(v).toBe(1)); try { try { throw {}; } catch ({x}) { return p; } finally {} } catch {} });`, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}}},
			{Code: `test("case", () => { globalThis.Object.defineProperty(globalThis.Object.prototype, "x", { configurable: true, get() { throw 1; } }); const p = promise.then(v => expect(v).toBe(1)); try { try { throw {}; } catch ({x}) { return p; } finally {} } catch {} });`, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}}},
			{Code: `test("case", () => { function install(target) { Object.defineProperty(target, "x", { get() { throw 1; } }); } install(Object.prototype); const p = promise.then(v => expect(v).toBe(1)); try { try { throw {}; } catch ({x}) { return p; } finally {} } catch {} });`, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}}},
			{Code: `test("case", () => { Object.defineProperty(Array.prototype, "x", { configurable: true, get() { throw 1; } }); const p = promise.then(v => expect(v).toBe(1)); try { try { throw []; } catch ({x}) { return p; } finally {} } catch {} });`, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}}},
			{Code: `test("case", () => { const old = Object.prototype.toString; Object.prototype.toString = () => 'other'; try { throw {'[object Object]': 0}; } catch ({[{}]: x = promise.then(v => expect(v).toBe(1))}) {} finally { Object.prototype.toString = old; } });`, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}}},
			{Code: `test("case", () => { const old = Object.prototype.toString; Object.prototype.toString = () => 'other'; with ({}) { try { throw {'[object Object]': 0}; } catch ({[{}]: x = promise.then(v => expect(v).toBe(1))}) {} finally { Object.prototype.toString = old; } } });`, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}}},
			{Code: "test(\"case\", async () => { const p = promise.then(v => expect(v).toBe(1)); const x = Symbol.iterator; try { try { throw 1; } catch { `${x}`; return p; } finally {} } catch {} });", Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}}},
			{Code: "test(\"case\", async () => { const p = promise.then(v => expect(v).toBe(1)); Object.prototype.k = Symbol.iterator; const x = ({}).k; delete Object.prototype.k; try { try { throw 1; } catch { `${x}`; return p; } finally {} } catch {} });", Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}}},
			{Code: "test(\"case\", async () => { const old = Symbol; globalThis.Symbol = {iterator: Promise.reject(1)}; const x = Symbol.iterator; globalThis.Symbol = old; const p = promise.then(v => expect(v).toBe(1)); try { try { throw 1; } catch { await x; return p; } finally {} } catch {} });", Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}}},
			{Code: "test(\"case\", () => { const old = Object.prototype.toString; Object.prototype.toString = () => 'changed'; const x = `${{}}` === '[object Object]' ? 0 : Symbol.iterator; Object.prototype.toString = old; const p = promise.then(v => expect(v).toBe(1)); try { try { throw 1; } catch { `${x}`; return p; } finally {} } catch {} });", Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}}},
			{Code: `test("case", async () => { const p = promise.then(v => expect(v).toBe(1)); const m = Math; m.abs = () => ({then(_, reject) { reject(1); }}); const x = m.abs(1); try { throw 1; } catch { await x; return p; } finally {} });`, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}}},
			{Code: `test("case", async () => { const p = promise.then(v => expect(v).toBe(1)); String.prototype[Symbol.iterator] = () => { throw 1; }; try { throw "a"; } catch ([x]) { return p; } finally {} });`, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}}},
			{Code: `test("case", async () => { const p = promise.then(v => expect(v).toBe(1)); Array.prototype[Symbol.iterator] = () => { throw 1; }; try { throw 1; } catch { for (const x of [1]) {} return p; } finally {} });`, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}}},
			{Code: `test("case", async () => { const p = promise.then(v => expect(v).toBe(1)); Array.prototype[Symbol.iterator] = () => { throw 1; }; try { throw 1; } catch { [...[1]]; return p; } finally {} });`, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}}},
			{Code: `test("case", async () => { const p = promise.then(v => expect(v).toBe(1)); globalThis.String.prototype[Symbol.iterator] = () => { throw 1; }; try { throw "a"; } catch ([x]) { return p; } finally {} });`, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}}},
			{Code: `test("case", async () => { const p = promise.then(v => expect(v).toBe(1)); const table = {ok: () => Promise.reject(1)}; const skip = () => null; const f = table[skip()?.[f()] ?? "ok"]; const result = f(); try { throw 1; } catch { await result; return p; } finally {} });`, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}}},
			{Code: `test("case", async () => { const p = promise.then(v => expect(v).toBe(1)); try { throw '😀'; } catch ([a, x = x]) {} finally {} return p; });`, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}}},
			{Code: `test("case", async () => { const p = promise.then(v => expect(v).toBe(1)); const t = {then: 0}; let alias; alias = t; alias.then = (_, reject) => reject(1); try { throw 1; } catch { await t; return p; } finally {} });`, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}}},
			{Code: `test("case", async () => { const t = {then: 0}; function change(o) { o.then = (_, reject) => reject(1); } change(t); const p = promise.then(v => expect(v).toBe(1)); try { throw 1; } catch { await t; return p; } finally {} });`, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}}},
			{Code: `test("case", () => { const p = promise.then(v => expect(v).toBe(1)); try { throw { __proto__: /a/ }; } catch ({source}) { return p; } finally {} });`, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}}},
			{
				Code:   `test("case", () => { const p = promise.then(v => expect(v).toBe(1)); const key = "value"; try { throw {}; } catch ({ [key]: x = x }) { return p; } finally {} });`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}},
			},
			{
				Code:   `test("case", () => { const p = promise.then(v => expect(v).toBe(1)); try { if (this) throw [1]; throw []; } catch ([x = x]) { return p; } finally {} });`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}},
			},
			{
				Code:   `test("case", () => { const p = promise.then(v => expect(v).toBe(1)); try { throw (this ? [1] : [void 0]); } catch ([x = x]) { return p; } finally {} });`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}},
			},
			{
				Code:   `test("case", async () => { const p = promise.then(v => expect(v).toBe(1)); try { await { then() { throw 1; } }; return p; } catch {} });`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}},
			},
			{
				Code:   `test("case", () => { const p = promise.then(v => expect(v).toBe(1)); const n = 1n; try { throw 1; } catch { const x = n + 1; } finally {} return p; });`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}},
			},
			{
				Code:   `test("case", () => { const p = promise.then(v => expect(v).toBe(1)); try { throw 1; } catch { for (let i = j, j = 0; false;) {} } finally {} return p; });`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}},
			},
			{Code: `/** @jsxRuntime automatic */
test("case", async () => { let p; <div key={(p = promise.then(v => expect(v).toBe(1)), 1)}>{(await p, null)}</div>; });`, Tsx: true, Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}}},
			{
				Code:   `test("case", () => { const p = promise.then(v => expect(v).toBe(1)); try { throw null; } catch ([x]) { return p; } finally {} });`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}},
			},
			{
				Code:   `test("case", () => { const p = promise.then(v => expect(v).toBe(1)); try { throw []; } catch ([x = x]) { return p; } finally {} });`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}},
			},
			{
				Code:   `test("case", () => { const p = promise.then(v => expect(v).toBe(1)); try { throw []; } catch ([[x] = [x]]) { return p; } finally {} });`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}},
			},
			{
				Code:   `test("case", () => { done: { try { break done; } finally { const p = promise.then(v => expect(v).toBe(1)); } } });`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}},
			},
			{
				Code:   `test("case", async () => { const p = promise.then(v => expect(v).toBe(1)); done: { try { break done; } finally { return; } } await p; });`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}},
			},
			{
				Code:   `test("case", async () => { const p = promise.then(v => expect(v).toBe(1)); const failed = false; try { throw 1; } catch { failed = true; } finally {} return p; });`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}},
			},
			{
				Code:   `test("case", async () => { const p = promise.then(v => expect(v).toBe(1)); let x; const key: any = { toString() { throw 2; } }; try { try { throw 1; } catch { ({ [key]: x } = [1]); return p; } finally {} } catch {} });`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}},
			},
			{
				Code:   `test("case", () => { const p = promise.then(v => expect(v).toBe(1)); try { try { throw {values: null}; } catch ({values: [i]}) { return p; } } catch {} });`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}},
			},
			{
				Code:   `test("case", () => { const p = promise.then(v => expect(v).toBe(1)); try { try { throw (this ? [[0]] : [null]); } catch ([[i]]) { return p; } } catch {} });`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}},
			},
			{
				Code:   `test("case", () => { const p = promise.then(v => expect(v).toBe(1)); try { throw 1; } catch { for (const [[x]] of [[[0]], [null]]) {} return p; } finally {} });`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}},
			},
			{
				Code:   `test("case", async () => { const p = promise.then(v => expect(v).toBe(1)); const failed = Promise.reject(1); try { throw 1; } catch { for await (const x of [...[failed], , 2]) {} return p; } finally {} });`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}},
			},
			{
				Code:   `test("case", () => { const p = promise.then(v => expect(v).toBe(1)); let x; try { try { throw 1; } catch { for ([[x] = []] of [[null]]) {} return p; } finally {} } catch {} });`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}},
			},
			{
				Code:   `test("case", async () => { const p = promise.then(v => expect(v).toBe(1)); const failed = Promise.reject(1); try { try { throw 1; } catch { for await (const x of ([failed] as const satisfies { [([] as const).length]: unknown })) {} return p; } finally {} } catch {} });`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}},
			},
			{
				Code:   `test("case", async () => { const p = promise.then(v => expect(v).toBe(1)); const failed = Promise.reject(1); try { try { throw 1; } catch { for await (const x of [failed]) {} return p; } finally {} } catch {} });`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}},
			},
			{
				Code:   `test("case", () => { const p = promise.then(v => expect(v).toBe(1)); const value = null; try { try { throw 1; } catch { for (const [x] of [value]) {} return p; } finally {} } catch {} });`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}},
			},
			// Destructuring the exception can itself throw before the return.
			{
				Code:   `test("case", () => { const p = promise.then(v => expect(v).toBe(1)); const key = "values"; try { throw { values: null }; } catch ({ [key]: [v] }) { return p; } finally {} });`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}},
			},
			// A throw before the return leaves the original chain pending.
			{
				Code:   `test("case", () => { const p = promise.then(v => expect(v).toBe(1)); const obj = null; try { return obj[p]; } catch {} });`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}},
			},
			{
				Code:   `test("case", async () => { const p = promise.then(v => expect(v).toBe(1)); const ready = true; try { return ready ? p.then : p; } catch {} });`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}},
			},
			{
				Code:   `test("case", () => { let p; try { try { throw 1; } catch { work(); return; } finally { p = promise.then(v => expect(v).toBe(1)); } } catch { return p; } });`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}},
			},
			{
				// Assigning to a const throws before the pending chain is returned.
				Code: `test("case", () => {
					const p = promise.then(v => expect(v).toBe(1));
					const failed = false;
					try { throw 1; } catch { failed = true; return p; } finally {}
				});`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}},
			},
			{
				// Resolving the source is safe, but copying it can invoke a getter.
				Code: `test("case", () => {
					const p = promise.then(v => expect(v).toBe(1));
					const source = { get x() { throw 1; } };
					try { ({ ...source }); } finally {} return p;
				});`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}},
			},
			{
				Code:   "test('case', () => { const p = promise.then(v => expect(v).toBe(1)); const x = Symbol(); try { `${x}`; } finally {} return p; });",
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}},
			},
			{
				// A binding created in the body reaches both callers, including the early return.
				Code:   `test("case", async () => { let p; try { if (flag) return; } finally { p = promise.then(v => expect(v).toBe(1)); } await p; });`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}},
			},
			{
				Code:   `test("case", async () => { const p = promise.then(v => expect(v).toBe(1)); try { if (flag) return; } finally { if (shouldWait) await p; } await p; });`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}},
			},
			{
				Code: `test("case", () => { promise.then(value => expect(value).toBe(1)); });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
					Line:      1,
					Column:    22,
					EndColumn: 67,
				}},
			},
			{
				Code: `test("case", () => { const pending = promise.then(value => expect(value).toBe(1)); return Promise.reject(pending); });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
					Line:      1,
					Column:    28,
				}},
			},
			{
				Code: `test("case", () => { const pending = promise.then(value => expect(value).toBe(1)); return Promise.allSettled([pending]); });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
					Line:      1,
					Column:    28,
				}},
			},
			{
				Code: `function callback() { promise.then(value => expect(value).toBe(1)); } test("case", callback);`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
					Line:      1,
					Column:    23,
				}},
			},
			{
				Code: `test("case", async () => { await first.then(() => { second.then(value => expect(value).toBe(1)); }); });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
					Line:      1,
					Column:    53,
				}},
			},
			{
				Code: `test("case", async () => { const pending = promise.then(value => expect(value).toBe(1)); if (condition) await pending; });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
					Line:      1,
					Column:    34,
				}},
			},
			{
				Code: `test("case", () => { if (condition) { promise.then(value => expect(value).toBe(1)); } });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
					Line:      1,
					Column:    39,
				}},
			},
			{
				Code: `test("case", () => { const pending = promise.then(value => expect(value).toBe(1)); return Promise.all([[pending]]); });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
				}},
			},
			{
				Code: `test("case", () => { const [pending] = [promise.then(value => expect(value).toBe(1))]; log(pending); });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
				}},
			},
			{
				Code: `test("case", () => { let pending; [pending] = [promise.then(value => expect(value).toBe(1))]; log(pending); });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
				}},
			},
			{
				Code: `test("case", () => { let pending; ({ pending } = { pending: promise.then(value => expect(value).toBe(1)) }); log(pending); });`,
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
				Code: `test("case", async () => { let count = 0; count += promise.then(value => expect(value).toBe(1)); await count; });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
				}},
			},
			{
				Code: `test("case", () => { promise.then(value => expect(value).toBe(1)).then(value => expect(value).toBe(2)); });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
				}},
			},
			{
				Code: `function handler(value) { expect(value).toBe(1); } test("one", () => { promise.then(handler); }); test("two", () => { promise.then(handler); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "expectInFloatingPromise"},
					{MessageId: "expectInFloatingPromise"},
				},
			},
			{
				Code: `function leaf(value) { expect(value).toBe(1); } function shared() { return queue.then(leaf); } test("one", () => { promise.then(shared); }); test("two", () => { promise.then(shared); });`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "expectInFloatingPromise"},
					{MessageId: "expectInFloatingPromise"},
				},
			},
			{
				Code: `function leaf(value) { expect(value).toBe(1); } function shared() { queue.then(leaf); } test("one", () => promise.then(shared)); test("two", () => promise.then(shared));`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "expectInFloatingPromise"},
				},
			},
			{
				Code: `test("case", async () => { const pending = promise.then(value => expect(value).toBe(1)); while (condition) { await pending; } });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
				}},
			},
			{
				Code: `test("case", () => { const pending = promise.then(value => expect(value).toBe(1)); return condition ? pending : other; });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
				}},
			},
			{
				Code: `test("case", () => { const pending = promise.then(value => expect(value).toBe(1)); return condition && pending; });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
				}},
			},
			{
				Code: `test("case", async () => { const pending = promise.then(value => expect(value).toBe(1)); try { await pending; } catch {} });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
				}},
			},
			{
				Code: `test("case", async () => { const pending = promise.then(value => expect(value).toBe(1)); try { await pending; } finally { return; } });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
				}},
			},
			{
				Code: `test("case", async () => { const pending = promise.then(value => expect(value).toBe(1)); try { throw new Error("caught"); } catch {} });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
				}},
			},
			{
				Code: `test("case", async () => { const pending = promise.then(value => expect(value).toBe(1)); try { throw new Error("suppressed"); } finally { return; } });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
				}},
			},
			// A write only preserves the promise a binding holds when every
			// path through the right-hand side evaluates to it.
			{
				// a conditional drops the promise on the branch that is not the binding.
				Code: `test("case", async () => { let pending = promise.then(value => expect(value).toBe(1)); pending = condition ? pending : other; await pending; });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
				}},
			},
			{
				// a truthy left operand of `||` replaces the promise.
				Code: `test("case", async () => { let pending = promise.then(value => expect(value).toBe(1)); pending = other || pending; await pending; });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
				}},
			},
			{
				// a non-nullish left operand of `??` replaces the promise.
				Code: `test("case", async () => { let pending = promise.then(value => expect(value).toBe(1)); pending = other ?? pending; await pending; });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
				}},
			},
			{
				// a falsy left operand of `&&` becomes the value.
				Code: `test("case", async () => { let pending = promise.then(value => expect(value).toBe(1)); pending = ready && pending; await pending; });`,
				Errors: []rule_tester.InvalidTestCaseError{{
					MessageId: "expectInFloatingPromise",
				}},
			},
			// Multiple tests and statements report deterministically in source order.
			{
				Code: "function shared(v) { expect(v).toBe(1); }\ntest(\"one\", () => { promise.then(shared); });\ntest(\"two\", () => { promise.then(shared); });\ntest(\"three\", () => { promise.then(shared); });\ntest(\"four\", () => { promise.then(shared); });",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "expectInFloatingPromise", Line: 2, Column: 21},
					{MessageId: "expectInFloatingPromise", Line: 3, Column: 21},
					{MessageId: "expectInFloatingPromise", Line: 4, Column: 23},
					{MessageId: "expectInFloatingPromise", Line: 5, Column: 22},
				},
			},
			{
				Code: "test(\"multi\", () => {\n  first.then(v => expect(v).toBe(1));\n  second.then(v => expect(v).toBe(2));\n});",
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "expectInFloatingPromise", Line: 2, Column: 3},
					{MessageId: "expectInFloatingPromise", Line: 3, Column: 3},
				},
			},
			// Reading an arbitrary property or non-chain member does not consume a promise binding.
			{
				Code:   `test("case", async () => { const p = promise.then(v => expect(v).toBe(1)); await p.foo; });`,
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

func TestValidExpectInPromiseDeterministicOrder(t *testing.T) {
	t.Parallel()

	const code = `function shared(v) { expect(v).toBe(1); }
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

func TestValidExpectInPromiseResolvesNamedHandlersInSourceOnlyMode(t *testing.T) {
	t.Parallel()

	const code = `function checkFn(v: number): void;
function checkFn(v: number) { expect(v).toBe(1); }
const checkVar = ((v: number) => expect(v).toBe(1)) as (v: number) => void;
test("one", () => { promise.then(checkFn); });
test("two", () => { promise.then(checkVar); });
test("safe", async () => { await promise.then(checkFn); await promise.then(checkVar); });
`
	root := fixtures.GetRootDir()
	filePath := tspath.ResolvePath(root.Dir, "source-only-handlers.ts")
	fs := hostfs.NewOverlayVFS(root.FS, map[string]string{filePath: code})
	host := hostfs.CreateCompilerHost(root.Dir, fs)
	prog, err := lintprogram.NewFromRoots(lintprogram.RootOptions{
		RootFileNames:   []string{filePath},
		CompilerOptions: &core.CompilerOptions{Module: core.ModuleKindESNext},
		Host:            host,
		SingleThreaded:  true,
	})
	if err != nil {
		t.Fatalf("NewFromRoots failed: %v", err)
	}
	if prog.CanProvideTypeChecker(prog.SourceFiles()[0]) {
		t.Fatal("expected a source-only Program with no TypeChecker")
	}

	var lines []int
	engine.LintSingleFile(engine.LintSingleFileOptions{
		Program:     prog,
		File:        filePath,
		HasTypeInfo: false,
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
				lineIdx, _ := scanner.GetECMALineAndUTF16CharacterOfPosition(d.SourceFile, d.Range.Pos())
				lines = append(lines, lineIdx+1)
			},
		},
	})
	if want := []int{4, 5}; !slices.Equal(lines, want) {
		t.Fatalf("source-only diagnostics on lines %v, want %v", lines, want)
	}
}

func TestValidExpectInPromiseSharedGateOnJest(t *testing.T) {
	t.Run("non-promise file skips analysis with zero allocations", func(t *testing.T) {
		code := `test("case", () => { try { expect("a\tb").toMatch(/\d+/); } catch (e) { fail(e); } finally { cleanup(); } });`
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/no-promise.test.ts",
			PathKey:  "/no-promise.test.ts",
		}, code, core.ScriptKindTS)
		ctx := rule.RuleContext{SourceFile: sf}.WithFileCache(rule.NewFileCache())
		allocs := testing.AllocsPerRun(50, func() {
			if listeners := valid_expect_in_promise.ValidExpectInPromiseRule.Run(ctx, nil); len(listeners) != 0 {
				t.Fatalf("unexpected listeners: %d", len(listeners))
			}
		})
		if allocs != 0 {
			t.Fatalf("ValidExpectInPromiseRule.Run allocated %.0f times on non-promise file, want 0", allocs)
		}
	})

	t.Run("escaped and parenthesized promise chains still report", func(t *testing.T) {
		rule_tester.RunRuleTester(
			fixtures.GetRootDir(),
			"tsconfig.json",
			t,
			&valid_expect_in_promise.ValidExpectInPromiseRule,
			[]rule_tester.ValidTestCase{
				{Code: `test("case", async () => { await promise["\x74hen"](v => expect(v).toBe(1)); });`},
				{Code: `test("case", () => { try { expect(1).toBe(1); } catch (e) {} finally {} });`},
			},
			[]rule_tester.InvalidTestCase{
				{
					Code:   `test("case", () => { promise["\x74hen"](v => expect(v).toBe(1)); });`,
					Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}},
				},
				{
					Code:   `test("case", () => { promise[("catch")](e => expect(e).toBeDefined()); });`,
					Errors: []rule_tester.InvalidTestCaseError{{MessageId: "expectInFloatingPromise"}},
				},
			},
		)
	})
}
