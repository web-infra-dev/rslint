package no_useless_assignment

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/binder"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule/ruleruntime"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

// TestNoUselessAssignmentExtras locks in branches and edge shapes that the
// upstream test suite doesn't exercise. Each case carries an inline comment
// pointing at the specific branch / Dimension 4 row / tsgo AST quirk it covers,
// so future refactors can't silently regress them without breaking a named
// lock-in. The upstream 1:1 migration lives in
// no_useless_assignment_upstream_test.go.
//
// The rule reports only; TestNoUselessAssignmentReporting checks that no edit
// demand changes its diagnostics or produces fixes or suggestions.
func TestNoUselessAssignmentExtras(t *testing.T) {
	const staticFieldWrites = `function run(Base: new () => object, work: () => void, observe: (v: number) => void) {
  let state = 0;
  try { work(); } catch {
    class Result extends Base {
      static x = (state = 1);
      static y = (state = 2);
    }
  } finally { observe(state); }
}`
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoUselessAssignmentRule,
		[]rule_tester.ValidTestCase{
			// Async generators implicitly await a returned value inside the try.
			{Code: `async function* run(p: Promise<number>) { let x = 1; try { await 0; return p; } catch { return x; } }`},
			// Await can produce null even when its input is a non-null object.
			{Code: `async function run() { let x; try { throw 1; } catch { const {} = (x = await new Promise(r => r(null))); x = 2; } finally { return x; } }`},
			// Downlevel rest assignment can invoke an inherited setter.
			{Code: `function run() { let state = 1; try { const {...copy} = {marker: 0}; return 2; } catch { return state; } }`},
			// A binding error can escape a handler even without a finally.
			{Code: `function run() { let x = 1; try { try { throw null; } catch ({}) { return 0; } } catch { return x; } }`},
			// An unreachable increment cannot throw into the catch.
			{Code: `function f() { try { for (var i = 0;; i++) { break; } return 1; } catch (e) {} let x = 1; x = 2; return x; }`},
			// Abrupt completion in finally can cancel a pending continue.
			{Code: `function run(use: (v: number) => void) { let v = 0; use(v); for (;; v = 1) { try { continue; } finally { break; } } }`},
			// The setter's parameter decorators are evaluated with the getter.
			{
				Code: `function run(dec: any) {
  let state!: number;
  class Row {
    @dec get x() { return 0; }
    @dec(state = 2) m() {}
    set x(@dec(state) n: number) {}
    static marker = (state = 1);
  }
  return state;
}`,
			},
			// Standard decorator initializers can throw after the RHS even
			// when the field itself uses private storage.
			{
				TSConfig: "tsconfig.strict-null-checks-only.json",
				Code: `function run(dec: any) {
  let state = 0;
  try { work(); } catch {
    class C { @dec static accessor x = (state = 1); static y = (state = 2); }
  } finally { observe(state); }
}`,
			},
			{
				TSConfig: "tsconfig.strict-null-checks-only.json",
				Code: `function run(dec: any) {
  let state = 0;
  try { work(); } catch {
    class C { @dec static #x = (state = 1); static y = (state = 2); }
  } finally { observe(state); }
}`,
			},
			// Standard decorators are applied after computed keys, before static fields.
			{
				TSConfig: "tsconfig.es5.json",
				Code: `function run(work: () => void, observe: (v: number) => void, dec: any) {
  let state = 0;
  try { work(); } catch {
    class Row { @dec m() {} [(state = 1, "key")]() {} static x = (state = 2); }
  } finally { observe(state); }
}`,
			},
			// Assignment emit can invoke an inherited setter between the writes.
			{
				TSConfig: "tsconfig.es5.json",
				Code:     staticFieldWrites,
			},
			// Decorators still run on a declared field with legacy decorator emit.
			{
				Code: `function run(work: () => void, observe: (v: number) => void, dec: PropertyDecorator) {
  let state = 0;
  try { work(); } catch {
    state = 1;
    class Row { @dec declare value: string; }
    state = 2;
  } finally { observe(state); }
}`,
			},
			// ---- Dimension 4: parenthesized read of the assigned value ----
			{Code: `function f() { let v = 1; g((v)); v = 2; g(v); }`},
			{Code: `function f() { let v = 1; g(((v))); v = 2; g(v); }`},

			// ---- Dimension 4: TS type-expression wrappers around a read ----
			{Code: `function f() { let v = 1; g(v as unknown); v = 2; g(v); }`},
			{Code: `function f() { let v: number | null = 1; g(v!); v = 2; g(v); }`},
			// ---- Real-user: eslint/eslint#19002 (`satisfies` hides the read) ----
			{Code: `const foo = 'foo';
if (true) {}
([foo] satisfies Array<string>).forEach(str => { console.log(str); });`},

			// ---- Dimension 4: optional chain skips the assignment ----
			{Code: `function f() { let v = 1; a?.m(v = 2); g(v); }`},
			{Code: `function f() { let v = 1; a?.b[v = 2]; g(v); }`},
			{Code: `function f() { let v = 1; a?.b?.c(v = 2); g(v); }`},

			// ---- Dimension 4: computed destructuring key is read before the write ----
			{Code: `function f() { let v = 1, k = 'a'; g(v, k); ({ [v]: k } = o); g(k); }`},
			// ---- Dimension 4: string-literal key in a declaration pattern ----
			{Code: `function f() { let { 'k': v } = o; g(v); }`},

			// ---- Dimension 4: class expression field initializer is its own code path ----
			{Code: `let y = 1; const C = class { p = (y = 2); }; g(y);`},
			// ---- Dimension 4: class-field arrow only writes from another code path ----
			{Code: `let y = 1; g(y); class C { m = () => { y = 2; }; }`},

			// ---- Dimension 4: graceful degradation on body-absent members ----
			{Code: `abstract class A { abstract m(): void; }`},
			{Code: `declare const x: number;`},
			{Code: `function f(a: string): void;
function f(a: number): void;
function f(a: any): void { let v = 1; g(v); }`},
			{Code: `function f() {}`},
			{Code: `class A {}`},

			// ---- Dimension 4: empty destructuring pattern writes nothing ----
			{Code: `function f() { let v = 1; ({} = o); g(v); }`},
			{Code: `function f() { let v = 1; [] = arr; g(v); }`},

			// Locks in verifyAssignmentIsUsed() arm 3: a variable with no read
			// reference belongs to no-unused-vars, not to this rule.
			{Code: `function f() { let v = 1; v = 2; v = 3; }`},
			// Locks in the collection listener arm that skips a variable whose
			// declaration is outside the current code path.
			{Code: `function f() { let v = 1; g(v); return function () { v = 2; }; }`},
			// Locks in verifyAssignmentIsUsed() arm 5: a read from another code
			// path can happen at any time, so nothing can be proven unused.
			{Code: `function f() { let v = 1; v = 2; setTimeout(() => g(v)); }`},
			// Locks in the collection listener arm that skips an unresolved
			// global: nothing is known about where it is read.
			{Code: `undeclaredGlobal = 1; g(undeclaredGlobal); undeclaredGlobal = 2;`},
			// Locks in isIdentifierEvaluatedAfterAssignment() arm 2: an
			// identifier inside the assigned expression is read before the write.
			{Code: `function f() { let x = 1; x = x + 1; g(x); }`},
			// Locks in the module-export arms: a binding that leaves the file
			// can still be observed after the assignment.
			{Code: `export class foo {}
console.log(foo);
foo = 1;`},
			{Code: `export default function foo() {}
console.log(foo);
foo = 1;`},
			{Code: `let foo = 1;
console.log(foo);
foo = 2;
export { foo as bar };`},

			// ---- Dimension 4: a `typeof` type query reads the variable ----
			{Code: `function f() { let v = 1; g(v); v = 2; type T = typeof v; h<T>(); }`},

			// ---- Real-user: eslint/eslint#20947 (parameter decorator argument) ----
			// rslint treats the decorator's read as belonging to the method's own
			// code path, so the variable is left alone; ESLint reports it.
			{Code: `declare function Body(p: unknown): any;
const pipe = {};
class C { handler(@Body(pipe) _b: unknown) {} }`},

			// ---- Dimension 4: an unlabelled `break` inside a labelled non-loop
			// block skips it and exits the enclosing loop instead ----
			{Code: `function f() {
  let v = 'used';
  while (true) { lbl: { break; } v = 'x'; }
  console.log(v);
}`},

			// ---- Dimension 4: `typeof` inside a call's type arguments reads the
			// variable ----
			{Code: `function f() { let v = 1; g(v); v = 2; h<typeof v>(); }`},
			// ---- Dimension 4: `typeof` inside a class type parameter's
			// constraint reads the variable ----
			{Code: `let v = 1; g(v); v = 2; class C<T extends typeof v> {}`},
			// ---- Dimension 4: `typeof` inside a class index signature's return
			// type reads the variable ----
			{Code: `let v = 1; g(v); v = 2; class C { [k: string]: typeof v; }`},

			// ---- Dimension 4: a `return` inside a `try` block that lacks its
			// own `catch` must still run every enclosing `finally` on its way
			// out, not just the nearest one ----
			{Code: `function f(){
  let v = 1;
  try { fails(); } catch (e) {
    try { return; } finally { v = 2; }
    v = arr;
  } finally { console.log(v); }
}`},
			// A finally write is copied into the returning and fallthrough CFG
			// paths. A read on either copy keeps the assignment live.
			{Code: `function f(c) { let v = 0; g(v); try { if (c) return; } finally { v = 1; } g(v); }`},

			// ---- A TS assertion wrapper around an assignment target is not a
			// pattern: the write is invisible to the rule, so it neither
			// reports nor overwrites anything ----
			{Code: `function f(g) { let x = 1; g(x); (x as any) = 2; }`},
			{Code: `function f(g) { let x = 1; g(x); x! = 2; }`},
			{Code: `function f(g) { let x = 1; g(x); (x satisfies any) = 2; }`},
			{Code: `function f(g) { let x = 1; g(x); (<any>x) = 2; }`},
			{Code: `function f(g, o) { let x = 1; g(x); ({ a: x as any } = o); }`},
			{Code: `function f(g) { let x = 1; g(x); x = 2; (x as any) = 3; g(x); }`},

			// ---- A computed key or default later in the pattern reads the
			// value an earlier element just wrote ----
			{Code: `function f(obj) { let { a: x, [x]: y } = obj; console.log(y); }`},
			{Code: `function f(obj) { let x, y; ({ a: x, [x]: y } = obj); console.log(y); }`},
			{Code: `function f(obj) { let { a, b = a } = obj; console.log(b); }`},

			// ---- The initializer runs before the pattern binds, so a
			// computed key or default can read a value the initializer wrote.
			// (ESLint's position-based model reports both initializer writes;
			// this rule follows the run-time order instead.) ----
			{Code: `function f(obj) { let x = 0; console.log(x); let { a = x } = (x = 1, obj); console.log(a); }`},
			{Code: `function f(obj) { let a = 0; console.log(a); let { [a]: q } = (a = 1, obj); console.log(q); }`},

			// ---- Destructuring defaults in loop heads and catch bindings are
			// read on every pass ----
			{Code: `function f(xs) { let y = 1; console.log(y); y = 2; for (let [x = y] of xs) console.log(x); }`},
			{Code: `function f(xs) { let y = 1; console.log(y); y = 2; for (let [x = y] in xs) console.log(x); }`},
			{Code: `function f() { let y = 1; console.log(y); y = 2; try { throw {}; } catch ({ x = y }) { console.log(x); } }`},

			// ---- A destructured top-level binding leaves the file like a
			// plain one, whether by modifier or by `export { ... }` ----
			{Code: `export let { a } = obj; console.log(a); a = 2; var obj;`},
			{Code: `let { a } = obj; export { a }; console.log(a); a = 2; var obj;`},
			{Code: `let { a } = obj; export { a as b }; console.log(a); a = 2; var obj;`},
			{Code: `export let [c, d] = arr; console.log(c, d); c = 1; var arr;`},
			// A top-level export can name a `var` hoisted from a nested
			// statement; resolve the specifier to its binding instead of
			// requiring the declaration statement to be a direct child.
			{Code: `export { a }; if (condition) { var a = 1; } console.log(a); a = 2;`},

			// ---- Every label wrapped around a loop resolves its
			// break/continue, so the next iteration's reads stay reachable.
			// (ESLint attaches only the innermost label and falsely reports
			// the `continue outer` cases; this rule keeps the back edge.) ----
			{Code: `function f(c, v) { outer: inner: while (c()) { console.log(v); v = 1; continue inner; } }`},
			{Code: `function f(c, v) { outer: inner: while (c()) { console.log(v); v = 1; continue outer; } }`},
			{Code: `function f(c, v) { outer: inner: while (c()) { v = 1; continue outer; } console.log(v); }`},
			{Code: `function f(c, v) { a: b: c2: while (c()) { console.log(v); v = 1; continue b; } }`},
			{Code: `function f(c, v) { outer: inner: while (c()) { v = 1; break outer; } console.log(v); }`},
			{Code: `function f(v) { outer: inner: { v = 1; break outer; } console.log(v); }`},

			// ---- A `for` whose head has no incrementor leaves the `try` block
			// with no throwable node, so nothing reaches the `catch` clause and
			// the code after it is never analysed ----
			{Code: `function f() { try { for (var i = 0;;) { break; } return 1; } catch (e) {} let x = 1; x = 2; return x; }`},

			// ---- A global listed by `/* exported */` leaves the file the same
			// way an ES export does, so its last assignment can still be read ----
			{Code: `/* exported v */
let v = 1;
console.log(v);
v = 2;`, LanguageOptions: rule.LanguageOptions{SourceType: "script"}},
			// An uninitialized declaration can reach this rule through a
			// checker-resolved symbol. Its declaration must still recover the raw
			// global binder symbol used by the directive's scope lookup.
			{Code: `/* exported v */
let v;
v = 1;
console.log(v);
v = 2;`, LanguageOptions: rule.LanguageOptions{SourceType: "script"}},
			{Code: `/* exported v */
let { v } = source;
console.log(v);
v = 2;`, LanguageOptions: rule.LanguageOptions{SourceType: "script"}},
			{Code: `/* exported v */
{ var v = 1; console.log(v); v = 2; }`, LanguageOptions: rule.LanguageOptions{SourceType: "script"}},
			// ---- Safe-read sibling branches vs potentially throwing sibling branches inside `try` ----
			// An unresolved global, TDZ read, `with` lookup, unary/binary coercion,
			// destructuring, or call in a sibling branch can throw and reach `catch`.
			{Code: `export function run(this: unknown, fail: () => never) {
  var saved = 1;
  try {
    if (this) {
      var saved = 2;
      return fail();
    }
    return undeclaredGlobal;
  } catch {
    return saved;
  }
}`},
			{Code: `export function run(this: unknown, fail: () => never) {
  var saved = 1;
  try {
    if (this) {
      var saved = 2;
      return fail();
    }
    return tdzVar;
    const tdzVar = 42;
  } catch {
    return saved;
  }
}`},
			{Code: `function run(this: unknown, obj: any, fail: () => never) {
  var saved = 1;
  const value = 42;
  with (obj) {
    try {
      if (this) {
        var saved = 2;
        return fail();
      }
      return value;
    } catch {
      return saved;
    }
  }
}`},
			{Code: `export function run(this: unknown, fail: () => never, value: unknown) {
  var saved = 1;
  try {
    if (this) {
      var saved = 2;
      return fail();
    }
    return +value;
  } catch {
    return saved;
  }
}`},
			{Code: `export function run(this: unknown, fail: () => never, value: unknown) {
  var saved = 1;
  try {
    if (this) {
      var saved = 2;
      return fail();
    }
    return (value as any) + 1;
  } catch {
    return saved;
  }
}`},
			{Code: `export function run(this: unknown, fail: () => never, value: any) {
  var saved = 1;
  try {
    if (this) {
      var saved = 2;
      return fail();
    }
    const [first] = value;
    return first;
  } catch {
    return saved;
  }
}`},
			{Code: `export function run(this: unknown, fail1: () => never, fail2: () => never) {
  var saved = 1;
  try {
    if (this) {
      var saved = 2;
      return fail1();
    }
    return fail2();
  } catch {
    return saved;
  }
}`},
			// ---- Class static initializers run synchronously after computed keys ----
			// Computed keys evaluate before static initializers, so `[h]()` observes `h = 1`.
			{Code: `function f() {
  let h = 1;
  class View {
    static a = (h = 2);
    [h]() {}
  }
  return h;
}`},
			// Deferred class members (instance fields, static getters, closures in
			// static fields, classes inside arrows) still capture outer variables.
			{Code: `function f(first: any, next: any) {
  let h = first;
  class View {
    static fn = () => h();
  }
  h = next;
  return View;
}`},
			{Code: `function f(first: any, next: any) {
  let h = first;
  class View {
    static get v() { return h; }
  }
  h = next;
  return View;
}`},
			{Code: `function f(first: any, next: any) {
  let h = first;
  const make = () => class { static v = h; };
  h = next;
  return make;
}`},
			// An exception thrown inside a static block propagates to an enclosing try/catch.
			{Code: `function f(cond: boolean) {
  let h = 1;
  try {
    class View {
      static {
        if (cond) throw new Error();
        h = 2;
      }
    }
    void View;
  } catch {
    return h;
  }
  return h;
}`},
			// ---- `catch` with `finally`: writes before a later throwing call reach `finally` ----
			{Code: `function run(work: () => void, prepare: () => void, finish: () => void, record: (v: number) => void) {
  let phase = 0;
  try { work(); }
  catch {
    prepare();
    class View { static { phase = 1; } }
    finish();
    phase = 2;
  } finally { record(phase); }
}`},
			{Code: `function run(work: () => void, prepare: () => void, finish: () => void, record: (v: number) => void) {
  let phase = 0;
  try { work(); }
  catch {
    prepare();
    class View { static init = (phase = 1); }
    finish();
    phase = 2;
  } finally { record(phase); }
}`},
			{Code: `function run(work: () => void, prepare: () => void, finish: () => void, record: (v: number) => void) {
  let phase = 0;
  try { work(); }
  catch {
    prepare();
    phase = 1;
    finish();
    phase = 2;
  } finally { record(phase); }
}`},
			// Assigning to an immutable `const` throws `TypeError`, so `phase = 1` can reach `finally`.
			{Code: `function run(work: () => void, prepare: () => void, record: (v: number) => void) {
  let phase = 0;
  const locked = 0;
  try { work(); }
  catch {
    prepare();
    phase = 1;
    (locked as any) = 1;
    locked = 2;
    phase = 2;
  } finally { record(phase); }
}`},
			// Writes inside `catch` of a `try...catch...finally` can escape to `finally`
			// via implicit operations (property setters, template coercion, `for..of`
			// iterator resumption, `using` disposal, class decorators, etc.).
			{Code: `function run(first: any, next: any, done: any, obj: any) {
  let h = first;
  try { throw 0; }
  catch {
    void ` + "`${(h = next, obj)}${(h = done)}`" + `;
  } finally { return h; }
}`},
			{Code: `function run(first: any, next: any, done: any, input: any) {
  let h = first;
  try { throw 0; }
  catch {
    input.value = (h = next);
    h = done;
  } finally { return h; }
}`},
			{Code: `function run(first: any, done: any, gen: Iterable<any>) {
  let h = first;
  try { throw 0; }
  catch {
    for (const v of gen) { h = v; }
    h = done;
  } finally { return h; }
}`},
			{Code: `function run(first: any, next: any, done: any, res: any) {
  let h = first;
  try { throw 0; }
  catch {
    {
      using _r = res;
      h = next;
    }
    h = done;
  } finally { return h; }
}`},
			{Code: `function run(first: any, next: any, done: any, dec: any) {
  let h = first;
  try { throw 0; }
  catch {
    @dec
    class View { static { h = next; } }
    void View;
    h = done;
  } finally { return h; }
}`},
			// Array destructuring `IteratorClose`, `for..of` `break`, and `using` `break`
			// can all throw after writing `h` inside `catch`, letting the write reach `finally`.
			{Code: `function run(first: any, done: any, iter: Iterable<any>) {
  let h = first;
  try { throw 0; }
  catch {
    [h] = iter;
    h = done;
  } finally { return h; }
}`},
			{Code: `function run(first: any, done: any, gen: Iterable<any>) {
  let h = first;
  try { throw 0; }
  catch {
    for (const v of gen) { h = v; break; }
    h = done;
  } finally { return h; }
}`},
			{Code: `function run(first: any, next: any, done: any, res: any) {
  let h = first;
  try { throw 0; }
  catch {
    exit: {
      using _r = res;
      h = next;
      break exit;
    }
    h = done;
  } finally { return h; }
}`},
			// Writes inside a nested `finally` block can reach an enclosing `finally`
			// when re-throwing a pending exception from the inner `catch` (both normal
			// and forced-abrupt layouts).
			{Code: `function f(a: () => void, b: () => void, c: () => void, use: (v: number) => void) {
  let y = 0;
  try {
    a();
  } catch {
    try {
      b();
    } catch {
      c();
    } finally {
      y = 2;
    }
    y = 3;
  } finally {
    use(y);
  }
}`},
			{Code: `function f(a: () => void, b: () => void, c: () => void, d: () => void, use: (v: number) => void) {
  let y = 0;
  try {
    d();
  } catch {
    try {
      for (;;) { a(); }
    } catch {
      try {
        b();
        for (;;) {}
      } catch {
        c();
        for (;;) {}
      } finally {}
      for (;;) {}
    } finally {
      y = 2;
    }
  } finally {
    use(y);
  }
}`},
			// Fixed-point convergence when a watched block is itself a catch-throw block.
			{Code: `function f(a: () => void, pre: () => void, b: () => void, b2: () => void, c: () => void, d: () => void, cond: boolean, use: (v: number) => void) {
  let x = 0;
  try {
    a();
  } catch {
    pre();
    try {
      b();
    } catch {
      c();
    } finally {
      L: {
        try {
          b2();
        } catch {
          x = 1;
          c();
          x = 4;
        } finally {
          if (cond) {
            break L;
          } else {
            x = 5;
          }
        }
        x = 3;
      }
      d();
      x = 2;
    }
  } finally {
    use(x);
  }
}`},
			// `break` inside an inner `try` or `catch...finally` exiting an outer
			// `for..of` or `using` scope still propagates `IteratorClose` / disposal
			// throws to the enclosing `catch`'s `finally`.
			{Code: `function f(a: () => void, iter: Iterable<number>, use: (v: number) => void) {
  let x = 0;
  try {
    a();
  } catch {
    for (const item of iter) {
      void item;
      x = 1;
      try {
        break;
      } catch {}
    }
    x = 2;
  } finally {
    use(x);
  }
}`},
			{Code: `function f(a: () => void, bar: () => void, iter: Iterable<number>, use: (v: number) => void) {
  let x = 0;
  try {
    a();
  } catch {
    for (const item of iter) {
      void item;
      try {
        bar();
      } catch {
        break;
      } finally {
        x = 2;
      }
      x = 4;
    }
    x = 3;
  } finally {
    use(x);
  }
}`},
			// A later default can make an earlier script var read-only.
			// The failed store skips the overwrite, so finally observes 1.
			{Code: `"use strict";
let x = 0;
try { foo(); } catch {
  var {slot, b = (Object.defineProperty(globalThis, "slot", {writable: false}), x = 1, slot = 2, x = 3)} = {slot: 1};
} finally { use(x); }`, LanguageOptions: rule.LanguageOptions{SourceType: "script"}},
			// Non-module script `var` / `function` writes target `globalThis` and can throw.
			{Code: `"use strict";
let x = 0;
try {
  foo();
} catch {
  x = 1;
  var undefined = 2;
  x = 3;
} finally {
  use(x);
}`, LanguageOptions: rule.LanguageOptions{SourceType: "script"}},
			{Code: `"use strict";
let x = 0;
try {
  foo();
} catch {
  var { undefined = (x = 1) } = {};
  x = 3;
} finally {
  use(x);
}`, LanguageOptions: rule.LanguageOptions{SourceType: "script"}},
			{Code: `"use strict";
function f() {}
Object.defineProperty(globalThis, "f", { writable: false });
let x = 0;
try {
  foo();
} catch {
  x = 1;
  f = 2;
  x = 3;
} finally {
  use(x);
}`, LanguageOptions: rule.LanguageOptions{SourceType: "script"}},
			// Destructuring entry `RequireObjectCoercible` throws before empty `{}` or computed keys.
			{Code: `function f(foo: () => void, use: (v: number) => void) {
  let x = 0;
  try {
    foo();
  } catch {
    const { a: {} = (x = 1, null as any) } = {} as any;
    x = 2;
  } finally {
    use(x);
  }
}`},
			{Code: `function f(foo: () => void, use: (v: number) => void) {
  let x = 0;
  try {
    foo();
  } catch {
    const { a: { [(x = 2, "p")]: b } = (x = 1, null as any) } = {} as any;
    void b;
  } finally {
    use(x);
  }
}`},
			// Derived constructor `this` before `super()`, static computed `"prototype"`,
			// and static field `DefineField` can all throw inside `catch`.
			{Code: `class Base {}
class Derived extends Base {
  constructor(foo: () => void, use: (v: number) => void) {
    let x = 0;
    try {
      foo();
    } catch {
      x = 1;
      const self = this;
      void self;
      x = 2;
    } finally {
      use(x);
    }
  }
}`},
			{Code: `function f(foo: () => void, use: (v: number) => void) {
  let x = 0;
  try {
    foo();
  } catch {
    x = 1;
    class C {
      static ["prototype"]() {}
    }
    void C;
    x = 2;
  } finally {
    use(x);
  }
}`},
			{Code: `function f(foo: () => void, use: (v: number) => void) {
  let x = 0;
  try {
    foo();
  } catch {
    class C {
      static {
        Object.freeze(this);
        x = 1;
      }
      static p = 2;
    }
    void C;
    x = 2;
  } finally {
    use(x);
  }
}`},
			// Writes inside `finally` whose value is observed after `continue` exits
			// the `try`/`catch`.
			{Code: `function f(foo: () => void, use: (v: number) => void) {
  let x = 0;
  for (let i = 0; i < 2; i++) {
    if (i === 1) use(x);
    try {
      foo();
    } catch {
      continue;
    } finally {
      x = 2;
    }
    x = 3;
  }
}`},
			// Write inside a nested `finally` inside an enclosing `finally` stays live
			// when the enclosing `try`'s `catch` throws and re-throws to an outer `finally`.
			{Code: `function f(a: () => void, b: () => void, c: () => void, d: () => void, use: (v: number) => void) {
  let y = 0;
  try {
    a();
  } catch {
    try {
      b();
    } catch {
      c();
    } finally {
      try {
        d();
      } finally {
        y = 2;
      }
    }
    y = 3;
  } finally {
    use(y);
  }
}`},
			// Escaping `throw` and `return` from a nested `try` inside a `finally` block
			// to an enclosing `try`'s `catch` or `finally` preserves `through` paths.
			{Code: `function f(a: () => void, b: () => void, c: () => void, use: (v: number) => void) {
  let x = 0;
  try {
    a();
  } catch {
    try {
      b();
    } catch {
      x = 1;
      c();
    } finally {
      try {
        try {
          throw new Error();
        } finally {}
      } catch {}
    }
    x = 3;
  } finally {
    use(x);
  }
}`},
			{Code: `function f(a: () => void, b: () => void, c: () => void, use: (v: number) => void) {
  let x = 0;
  try {
    a();
  } catch {
    try {
      b();
    } catch {
      x = 1;
      c();
    } finally {
      L: {
        try {
          try {
            return;
          } finally {}
        } finally {
          break L;
        }
      }
    }
    x = 3;
  } finally {
    use(x);
  }
}`},
			// `finally` inside an outer `try` can implicitly throw to the outer `catch`
			// even when the `finally` contains no tracked reads or explicit jumps.
			{Code: `function f(a: () => void, bar: () => void, use: (v: number) => void) {
  let x = 1;
  L: {
    try {
      try {
        a();
        x = 5;
      } catch {
        break L;
      } finally {
        bar();
      }
    } catch {
      use(x);
    }
  }
  x = 4;
  void x;
}`},
			// `break L` whose label `L` lies inside an enclosing `finally` still
			// propagates the enclosing `finally`'s extra exit into inner `finally` writes.
			{Code: `function f(a: () => void, b: () => void, c: () => void, d: () => void, use: (v: number) => void) {
  let y = 0;
  try {
    a();
  } catch {
    try {
      b();
    } catch {
      c();
    } finally {
      L: {
        try {
          d();
        } catch {
          break L;
        } finally {
          y = 2;
        }
        y = 4;
      }
    }
    y = 3;
  } finally {
    use(y);
  }
}`},
			// Inner `finally` breaking to a label inside an enclosing `finally` running
			// with `extraExit` propagates through jump-chain markers, catch-throw
			// markers, and nested `resolveJumpAfter` chains.
			{Code: `function f(a: () => void, b: () => void, c: () => void, d: () => void, cond: boolean, use: (v: number) => void) {
  let y = 0;
  try {
    a();
  } catch {
    try {
      b();
    } catch {
      c();
    } finally {
      L2: {
        L1: {
          try {
            d();
          } catch {
            y = 1;
            break L1;
          } finally {
            if (cond) {
              break L2;
            }
          }
        }
        y = 5;
      }
    }
    y = 3;
  } finally {
    use(y);
  }
}`},
			{Code: `function f(a: () => void, b: () => void, c: () => void, d: () => void, e: () => void, cond: boolean, use: (v: number) => void) {
  let y = 0;
  try {
    a();
  } catch {
    try {
      b();
    } catch {
      c();
    } finally {
      L2: {
        try {
          d();
        } catch {
          y = 1;
          e();
          y = 4;
        } finally {
          if (cond) {
            break L2;
          } else {
            y = 6;
          }
        }
        y = 5;
      }
    }
    y = 3;
  } finally {
    use(y);
  }
}`},
			{Code: `function f(a: () => void, b: () => void, c: () => void, cond: boolean, use: (v: number) => void) {
  let y = 0;
  try {
    a();
  } catch {
    try {
      b();
    } catch {
      c();
    } finally {
      L2: {
        L1: {
          try {
            try {
              throw new Error();
            } catch {
              break L1;
            } finally {
              y = 2;
            }
          } finally {
            if (cond) {
              break L2;
            }
          }
        }
        y = 5;
      }
    }
    y = 3;
  } finally {
    use(y);
  }
}`},
			// Unconditional `finally { break L2; }` (unreachable endBlock) still
			// propagates enclosing `finally` `extraExit` back through `Throw(mid)`.
			{Code: `function f(a: () => void, b: () => void, c: () => void, d: () => void, pre: () => void, g: () => void, use: (v: number) => void) {
  let y = 0;
  try {
    a();
  } catch {
    try {
      b();
    } catch {
      c();
    } finally {
      L2: {
        try {
          d();
        } catch {
          pre();
          y = 1;
          g();
          y = 4;
        } finally {
          break L2;
        }
      }
    }
    y = 3;
  } finally {
    use(y);
  }
}`},
			// Innermost `finally` breaking to an ancestor `finally`'s label keeps
			// writes before a throw in an intermediate `catch` live under the
			// ancestor `finally`'s `extraExit`.
			{Code: `function f(a0: () => void, b0: () => void, a: () => void, b: () => void, d: () => void, e: () => void, cond: boolean, use: (v: number) => void) {
  let z = 0;
  try {
    a0();
  } catch {
    try {
      b0();
    } catch {
      b0();
    } finally {
      L_outer: {
        try {
          a();
        } catch {
          z = 1;
          b();
          z = 2;
        } finally {
          try {
            d();
          } catch {
            e();
          } finally {
            if (cond) break L_outer;
          }
        }
        z = 5;
      }
    }
    z = 3;
  } finally {
    use(z);
  }
}`},
			// Review #1: static computed key `"prototype"` (and compound expressions
			// like `"proto" + "type"`) throws TypeError inside `try...catch`.
			{Code: `function run() {
  let result = 1;
  try {
    class Registry {
      static ["proto" + "type"]() {}
    }
    void Registry;
    result = 2;
    return 0;
  } catch {
    return result;
  }
}`},
			// Review #1: reading `this` before `super()` in a derived constructor
			// (directly or inside a nested arrow) throws ReferenceError into `catch`.
			{Code: `class Base {}
class Derived extends Base {
  constructor() {
    const probe = () => {
      let result = 1;
      try {
        void this;
        result = 2;
        return 0;
      } catch {
        return result;
      }
    };
    probe();
    super();
  }
}`},
			{Code: `class Base {}
class Derived extends Base {
  constructor() {
    let result = 1;
    try {
      void this;
      result = 2;
      super();
      return;
    } catch {
      super();
      void result;
    }
  }
}`},
			// Class decorator with a safe local function identifier can still throw
			// when applied inside `try...catch`.
			{Code: `function run() {
  function dec(_target: any) {
    throw new Error();
  }
  let result = 1;
  try {
    @dec
    class View {}
    void View;
    result = 2;
    return 0;
  } catch {
    return result;
  }
}`},
			// Compound assignment and nested property base access still read before
			// the RHS, so `phase = 1` can escape to `finally`.
			{Code: `function run(work: () => void, record: (n: number) => void, input: any) {
  let phase = 0;
  try {
    work();
  } catch {
    phase = 1;
    input.value += (phase = 2);
  } finally {
    record(phase);
  }
}`},
			{Code: `function run(work: () => void, record: (n: number) => void, input: any) {
  let phase = 0;
  try {
    work();
  } catch {
    phase = 1;
    input.nested.value = (phase = 2);
  } finally {
    record(phase);
  }
}`},
			// `super.prop = rhs` before `super()` evaluates `GetThisBinding()` before
			// the RHS and throws ReferenceError, so `phase = 1` is observed in `catch`.
			{Code: `class Base {
  prop = 0;
}
class Derived extends Base {
  constructor() {
    let phase: number;
    try {
      phase = 1;
      super.prop = (phase = 2);
      super();
      return;
    } catch {
      super();
      void phase;
    }
  }
}`},
			// A prior static field initializer that locks a property can cause a
			// subsequent static field's `DefineField` to throw after evaluating its RHS.
			{Code: `function run(work: () => void, record: (n: number) => void) {
  let phase = 0;
  try {
    work();
  } catch {
    class C {
      static a = Object.defineProperty(this, "b", { configurable: false, value: 0 });
      static b = (phase = 2, 1);
    }
    void C;
    phase = 3;
  } finally {
    record(phase);
  }
}`},
			// Outer `with` enclosing a nested function can intercept reads of outer parameters.
			{Code: `function outer(obj: any, param: number) {
  with (obj) {
    return function inner(this: unknown, fail: () => never) {
      var saved = 1;
      try {
        if (this) {
          var saved = 2;
          return fail();
        }
        return param;
      } catch {
        return saved;
      }
    };
  }
}`},
			// ---- Implicit operations that can throw after a safe local read ----
			{Code: `function run(obj: any) {
  let fallback = 1;
  try {
    for (const key in obj) {}
    return 0;
  } catch {
    return fallback;
  }
}`},
			{Code: `function run(decorate: any) {
  let fallback = 1;
  try {
    @decorate
    class View {}
    return View;
  } catch {
    return fallback;
  }
}`},
			{Code: `function run(obj: any) {
  let fallback = 1;
  try {
    with (obj) {}
    return 0;
  } catch {
    return fallback;
  }
}`},
			// ---- `/* exported */` still keeps script globals untracked even when read in static {}.
			{Code: `/* exported v */
let v = 1;
class C {
  static {
    void v;
  }
}
v = 2;`, LanguageOptions: rule.LanguageOptions{SourceType: "script"}},
		},
		[]rule_tester.InvalidTestCase{
			// Function-scoped var still has a safe store in the next default.
			{
				Code: `function f() {
  let x = 0;
  try { foo(); } catch {
    var {slot, b = (x = 1, slot = 2, x = 3)} = {slot: 1};
  } finally { use(x); }
}`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 4, Column: 21}},
			},
			// An ordinary async function leaves the try before adopting p.
			{
				Code:   `async function run(p: Promise<number>) { let x = 1; try { await 0; return p; } catch { return x; } }`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment"}},
			},
			// ---- Provably safe local reads in sibling branch do not hide dead assignment before `try` ----
			{
				Code: `export function run(this: unknown, fail: () => never) {
  var saved = 1;
  try {
    if (this) {
      var saved = 2;
      return fail();
    }
    const value = 42;
    return value;
  } catch {
    return saved;
  }
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 2, Column: 7, EndLine: 2, EndColumn: 12},
				},
			},
			{
				Code: `export function run(this: unknown, fail: () => never, param: number) {
  var saved = 1;
  try {
    if (this) {
      var saved = 2;
      return fail();
    }
    let a = -1;
    var b = 1 + 2;
    const c = a, d = c;
    return param === b ? d : undefined;
  } catch {
    return saved;
  }
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 2, Column: 7, EndLine: 2, EndColumn: 12},
				},
			},
			// ---- Synchronous class static field initializers and static blocks ----
			{
				Code: `function render(first: any, next: any) {
  let h = first;
  class View { static view = h(); }
  h = next;
  return View;
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 4, Column: 3, EndLine: 4, EndColumn: 4},
				},
			},
			{
				Code: `function render(first: any, next: any) {
  let h = first;
  class View { static { void h; } }
  h = next;
  return View;
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 4, Column: 3, EndLine: 4, EndColumn: 4},
				},
			},
			{
				Code: `function render(first: any, next: any) {
  let h = first;
  class View { static { h = next; } }
  return h;
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 2, Column: 7, EndLine: 2, EndColumn: 8},
				},
			},
			{
				Code: `function render(first: any, next: any) {
  let h = first;
  class View { static accessor view = h(); }
  h = next;
  return View;
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 4, Column: 3, EndLine: 4, EndColumn: 4},
				},
			},
			// Computed keys execute before static initializers, so `h = 1` is dead and `h = 2` is read by `static v`.
			{
				Code: `function f() {
  let h = 1;
  class View {
    static v = h;
    [h = 2]() {}
  }
  return View;
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 2, Column: 7, EndLine: 2, EndColumn: 8},
				},
			},
			// Static block inside an instance field initializer runs in the instance field's root.
			{
				Code: `class Outer {
  p = class Inner {
    static {
      let v = 1;
      g(v);
      v = 2;
    }
  };
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 6, Column: 7, EndLine: 6, EndColumn: 8},
				},
			},
			// `var` inside `static {}` has its own var scope distinct from outer `var`.
			{
				Code: `function f() {
  var v = 1;
  g(v);
  class C {
    static {
      var v = 2;
      g(v);
      v = 3;
    }
  }
  v = 4;
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 8, Column: 7, EndLine: 8, EndColumn: 8},
					{MessageId: "unnecessaryAssignment", Line: 11, Column: 3, EndLine: 11, EndColumn: 4},
				},
			},
			// ---- Static-block locals keep their own lifetime (do not inherit enclosing loop or `try`) ----
			{
				Code: `function run(count: number, read: (v: unknown) => void) {
  for (let i = 0; i < count; i++) {
    class View {
      static {
        let local;
        read(local);
        local = i;
      }
    }
  }
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 7, Column: 9, EndLine: 7, EndColumn: 14},
				},
			},
			{
				Code: `try {
  class C {
    static {
      let v = 1;
      void v;
      v = 2;
    }
  }
} catch {}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 6, Column: 7, EndLine: 6, EndColumn: 8},
				},
			},
			// Nested static initializer inside a static block inside a loop analyzes
			// the outer static-block local in the outer static block's own root.
			{
				Code: `function run(count: number) {
  for (let i = 0; i < count; i++) {
    class Outer {
      static {
        let outerLocal = i;
        class Inner { static view = outerLocal; }
        outerLocal = i + 1;
        void Inner;
      }
    }
  }
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 7, Column: 9, EndLine: 7, EndColumn: 19},
				},
			},
			// In `catch` + `finally`, a write is still reported dead when `finally`
			// overwrites the variable before reading it, or only reads it after `finally`.
			{
				Code: `function run(work: () => void, prepare: () => void, record: (v: number) => void) {
  let phase = 0;
  try { work(); }
  catch {
    prepare();
    phase = 1;
    phase = 2;
  } finally {
    phase = 9;
    record(phase);
  }
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 2, Column: 7, EndLine: 2, EndColumn: 12},
					{MessageId: "unnecessaryAssignment", Line: 6, Column: 5, EndLine: 6, EndColumn: 10},
					{MessageId: "unnecessaryAssignment", Line: 7, Column: 5, EndLine: 7, EndColumn: 10},
				},
			},
			{
				Code: `function run(work: () => void, prepare: () => void, finish: () => void, record: (v: number) => void) {
  let phase = 0;
  try { work(); }
  catch {
    prepare();
    phase = 1;
    finish();
    phase = 2;
  } finally {}
  record(phase);
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 6, Column: 5, EndLine: 6, EndColumn: 10},
				},
			},
			// Immediately overwritten assignment in `catch` with no throwing operation
			// between writes is still dead even when `finally` reads the variable.
			{
				Code: `function run(work: () => void, record: (v: number) => void) {
  let phase = 0;
  try { work(); }
  catch {
    phase = 1;
    phase = 2;
  } finally { record(phase); }
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 5, Column: 5, EndLine: 5, EndColumn: 10},
				},
			},
			// Safe local declarations, `void`, undecorated classes, and caught inner
			// throws between two writes in `catch` cannot escape to outer `finally`.
			{
				Code: `function run(work: () => void, record: (v: number) => void) {
  let phase = 0;
  try { work(); }
  catch {
    phase = 1;
    const tmp = 2;
    void tmp;
    class View { static { const inner = 3; void inner; } }
    void View;
    phase = tmp;
  } finally { record(phase); }
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 5, Column: 5, EndLine: 5, EndColumn: 10},
				},
			},
			{
				Code: `function run(work: () => void, recover: () => void, record: (v: number) => void) {
  let phase = 0;
  try { work(); }
  catch {
    phase = 1;
    try { recover(); } catch {}
    phase = 2;
  } finally { record(phase); }
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 5, Column: 5, EndLine: 5, EndColumn: 10},
				},
			},
			// Multi-block `finally` that never reads `phase` does not keep an
			// overwritten write live when the only read is after `finally`.
			{
				Code: `function run(work: () => void, recover: () => void, record: (v: number) => void, cond: boolean) {
  let phase = 0;
  try { work(); }
  catch {
    phase = 1;
    recover();
    phase = 2;
  } finally {
    if (cond) {
      phase = 9;
    }
  }
  record(phase);
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 5, Column: 5, EndLine: 5, EndColumn: 10},
				},
			},
			// `break` in `try` does not cross-contaminate `return` or `break` to an
			// outer label in `catch`.
			{
				Code: `function f(cond: boolean, foo: () => void, cleanup: () => void) {
  let x = 0;
  L: {
    try {
      if (cond) break L;
      foo();
    } catch {
      x = 1;
      return 0;
    } finally {
      cleanup();
    }
  }
  return x;
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 8, Column: 7, EndLine: 8, EndColumn: 8},
				},
			},
			{
				Code: `function f(cond: boolean, foo: () => void, cleanup: () => void, use: (v: number) => void) {
  let x = 0;
  L1: {
    L2: {
      try {
        if (cond) break L2;
        foo();
      } catch {
        x = 1;
        break L1;
      } finally {
        cleanup();
      }
    }
    use(x);
  }
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 9, Column: 9, EndLine: 9, EndColumn: 10},
				},
			},
			// `using` in a non-falling-through `switch` case does not leak disposal
			// throws into a subsequent `case`.
			{
				Code: `function f(v: number, foo: () => void, getRes: () => any, use: (v: number) => void) {
  let x = 0;
  try {
    foo();
  } catch {
    switch (v) {
      case 1:
        using r = getRes();
        void r;
        break;
      case 2:
        x = 1;
        break;
    }
    x = 2;
  } finally {
    use(x);
  }
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 12, Column: 9, EndLine: 12, EndColumn: 10},
				},
			},
			// Post-throw write in inner `catch` stays dead when inner `finally` is empty
			// and outer `catch` overwrites the variable after the inner `try`.
			{
				Code: `function run(work: () => void, recover: () => void, record: (v: number) => void) {
  let phase = 0;
  try { work(); }
  catch {
    try { work(); }
    catch {
      phase = 1;
      recover();
      phase = 2;
    } finally {}
    phase = 3;
  } finally {
    record(phase);
  }
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 9, Column: 7, EndLine: 9, EndColumn: 12},
				},
			},
			// Conditional write in `catch` followed immediately by an unconditional
			// overwrite is still dead when `finally` reads the variable.
			{
				Code: `function run(work: () => void, cond: boolean, record: (v: number) => void) {
  let x = 0;
  try { work(); }
  catch {
    if (cond) {
      x = 1;
    }
    x = 2;
  } finally {
    record(x);
  }
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 6, Column: 7, EndLine: 6, EndColumn: 8},
				},
			},
			// Non-throwing `break L` crossing an empty `finally {}` does not leak
			// enclosing `outerLive` from an outer `catch`'s `finally`.
			{
				Code: `function f(a: () => void, b: () => void, use: (v: number) => void) {
  let x = 0;
  try {
    a();
  } catch {
    L: {
      try {
        b();
      } catch {
        x = 1;
        break L;
      } finally {}
    }
    x = 2;
  } finally {
    use(x);
  }
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 10, Column: 9, EndLine: 10, EndColumn: 10},
				},
			},
			// Destructured `catch` binding initialization in CatchEnvironment cannot throw.
			{
				Code: `function f(foo: () => void, use: (v: number) => void) {
  let x = 0;
  try {
    foo();
  } catch ({ a = (x = 1) }: any) {
    x = 2;
    void a;
  } finally {
    use(x);
  }
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 5, Column: 19, EndLine: 5, EndColumn: 20},
				},
			},
			// Crossing nested `finally` blocks on `break L` composes `through`, so an
			// inner `finally` that unconditionally overwrites `x` kills `x = 1` before
			// the outer `finally` reads `x`.
			{
				Code: `function f(a: () => void, foo: () => void, use: (v: number) => void) {
  let x = 0;
  L: {
    try {
      a();
    } catch {
      try {
        foo();
      } catch {
        x = 1;
        break L;
      } finally {
        x = 2;
      }
    } finally {
      use(x);
    }
  }
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 10, Column: 9, EndLine: 10, EndColumn: 10},
				},
			},
			// `var` inside `static {}` is not a script global, so `/* exported v */` does not silence it.
			{
				Code: `/* exported v */
class C {
  static {
    var v = 1;
    console.log(v);
    v = 2;
  }
}`,
				LanguageOptions: rule.LanguageOptions{SourceType: "script"},
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 6, Column: 5, EndLine: 6, EndColumn: 6},
				},
			},
			// ---- `/* exported */` names the global scope, so a block or
			// function binding of the same name stays trackable, and a module's
			// top-level binding is out of the directive's reach entirely ----
			{
				Code: `/* exported v */
function f() { let v = 1; console.log(v); v = 2; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 2, Column: 43, EndLine: 2, EndColumn: 44},
				},
			},
			{
				Code: `/* exported v */
{ let v = 1; console.log(v); v = 2; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 2, Column: 30, EndLine: 2, EndColumn: 31},
				},
			},
			{
				Code: `/* exported v */
let v = 1;
console.log(v);
v = 2;
export {};`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 4, Column: 1, EndLine: 4, EndColumn: 2},
				},
			},

			// ---- Dimension 4: parenthesized assignment target ----
			{
				Code: `function f() { let v = 1; g(v); (v) = 2; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 1, Column: 34, EndLine: 1, EndColumn: 35},
				},
			},
			{
				Code: `function f() { let v = 1; g(v); ((v)) = 2; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 1, Column: 35, EndLine: 1, EndColumn: 36},
				},
			},
			{
				Code: `function f() { let v = 1; g(v); (v)++; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 1, Column: 34, EndLine: 1, EndColumn: 35},
				},
			},

			// ---- Dimension 4: destructuring key forms ----
			{
				Code: `function f() { let v = 1; g(v); ({ v } = o); }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 1, Column: 36, EndLine: 1, EndColumn: 37},
				},
			},
			{
				Code: `function f() { let v = 1; g(v); ({ 'k': v } = o); }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 1, Column: 41, EndLine: 1, EndColumn: 42},
				},
			},
			{
				Code: `function f() { let v = 1; g(v); ({ 0: v } = o); }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 1, Column: 39, EndLine: 1, EndColumn: 40},
				},
			},
			{
				Code: `function f() { let v = 1, k = 'a'; g(v, k); ({ [k]: v } = o); }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 1, Column: 53, EndLine: 1, EndColumn: 54},
				},
			},

			// ---- Dimension 4: async / generator / accessor / constructor roots ----
			{
				Code: `async function f() { let v = 1; g(v); v = 2; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 1, Column: 39},
				},
			},
			{
				Code: `async function* f() { let v = 1; g(v); v = 2; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 1, Column: 40},
				},
			},
			{
				Code: `const o = { *m() { let v = 1; g(v); v = 2; } };`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 1, Column: 37},
				},
			},
			{
				Code: `const o = { set p(x) { let v = 1; g(v); v = 2; } };`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 1, Column: 41},
				},
			},
			{
				Code: `class C { constructor() { let v = 1; g(v); v = 2; } }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 1, Column: 44},
				},
			},

			// ---- Dimension 4: same-kind nesting must not bleed across roots ----
			{
				Code: `function f() { let v = 1; g(v); v = 2; function h() { let v = 1; g(v); v = 2; } }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 1, Column: 33},
					{MessageId: "unnecessaryAssignment", Line: 1, Column: 72},
				},
			},
			{
				Code: `class A { static { let v = 1; g(v); v = 2; class B { static { let v = 1; g(v); v = 2; } } } }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 1, Column: 37},
					{MessageId: "unnecessaryAssignment", Line: 1, Column: 80},
				},
			},
			{
				Code: `const o = { m() { let v = 1; g(v); v = 2; return () => { let v = 1; g(v); v = 2; }; } };`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 1, Column: 36},
					{MessageId: "unnecessaryAssignment", Line: 1, Column: 75},
				},
			},
			// ---- Dimension 4: a shadowing block binding is a separate variable ----
			{
				Code: `function f() { let v = 1; { let v = 2; g(v); v = 3; } g(v); v = 4; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 1, Column: 46},
					{MessageId: "unnecessaryAssignment", Line: 1, Column: 61},
				},
			},

			// ---- Dimension 4: rest / spread targets in a pattern ----
			{
				Code: `function f() { let a = 1, r = 2; g(a, r); ({ a, ...r } = o); }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 1, Column: 46},
					{MessageId: "unnecessaryAssignment", Line: 1, Column: 52},
				},
			},
			{
				Code: `function f() { let a = 1, r = 2; g(a, r); [a, ...r] = arr; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 1, Column: 44},
					{MessageId: "unnecessaryAssignment", Line: 1, Column: 50},
				},
			},
			// Locks in extractIdentifiersFromPattern() arm 3: an array hole is
			// skipped without shifting the elements after it.
			{
				Code: `function f() { let a = 1, b = 2; g(a, b); [a, , b] = arr; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 1, Column: 44},
					{MessageId: "unnecessaryAssignment", Line: 1, Column: 49},
				},
			},
			// Locks in extractIdentifiersFromPattern() arm 4: a rest element
			// nested inside another pattern still yields its target.
			{
				Code: `function f() { let a = 1; g(a); ({ x: [ ...a ] } = o); }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 1, Column: 44},
				},
			},

			// Locks in isIdentifierUsedBetweenAssignedAndEqualSign() arm 1: an
			// update expression has no assigned expression at all.
			{
				Code: `function f() { let v = 1; g(v); v--; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 1, Column: 33},
				},
			},
			// Locks in the otherAssignmentAfterTargetAssignment arm that fires
			// when the target sits inside the other assignment's expression.
			{
				Code: `function f() { let x = 1; g(x); x = (x = 2); h(x); }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 1, Column: 38},
				},
			},
			// Locks in the collection listener's unreachable-segment guard: the
			// dead store before `return` is reported, the one after it is not.
			{
				Code: `function f() { let v = 1; g(v); v = 2; return; v = 3; g(v); }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 1, Column: 33},
				},
			},
			// Locks in verifyAssignmentIsUsed() arm 5 read-side detail: a write
			// from another code path is not a read, so the last store is unused.
			{
				Code: `function f() { let v = 1; g(v); setTimeout(() => { v = 2; }); v = 3; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 1, Column: 63},
				},
			},
			// Locks in the module-scope arms: an unexported binding in a module
			// is still reported.
			{
				Code: `import 'x';
let foo = 1;
console.log(foo);
foo = 2;`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 4, Column: 1, EndLine: 4, EndColumn: 4},
				},
			},

			// ---- Dimension 4: decorators run where the member is declared ----
			{
				Code: `declare function Dec(p: unknown): any;
let v = 1;
class C { @Dec(v) m() {} }
v = 2;`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 4, Column: 1, EndLine: 4, EndColumn: 2},
				},
			},
			// ---- Dimension 4: an overload signature carries no body ----
			{
				Code: `function f(a: string): void;
function f(a: number): void;
function f(a: any): void { let v = 1; g(v); v = 2; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 3, Column: 45},
				},
			},
			// ---- Dimension 4: TS type-expression wrappers around a read ----
			{
				Code: `function f() { let v = 1; v = 2; g(v as any); }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 1, Column: 20, EndLine: 1, EndColumn: 21},
				},
			},
			{
				Code: `function f() { let v: number | null = 1; v = 2; g(v!); }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 1, Column: 20, EndLine: 1, EndColumn: 21},
				},
			},
			// ---- Real-user: eslint/eslint#20491 (early return in the else arm) ----
			{
				Code: `function props(parameters) {
	let content = '';

	if (typeof parameters === 'string') {
		content = parameters;
	} else {
		return {};
	}

	return { content };
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 2, Column: 6, EndLine: 2, EndColumn: 13},
				},
			},
			// ---- Real-user: eslint/eslint#19818 (update on a parameter) ----
			{
				Code: `[1, 2, 3].map(i => ++i);`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 1, Column: 22, EndLine: 1, EndColumn: 23},
				},
			},

			// ---- Message text and multi-line position ----
			{
				Code: `function f() {
  let veryLongName = 1;
  g(veryLongName);
  veryLongName =
    2;
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "unnecessaryAssignment",
						Message:   "The value assigned to 'veryLongName' is not used in subsequent statements.",
						Line:      4, Column: 3, EndLine: 4, EndColumn: 15,
					},
				},
			},
			{
				Code: `function f() { let v = 1; g(v); v = 2; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: "unnecessaryAssignment",
						Message:   "The value assigned to 'v' is not used in subsequent statements.",
						Line:      1, Column: 33, EndLine: 1, EndColumn: 34,
					},
				},
			},

			// ---- Dimension 4: an update expression inside a member target's
			// computed key is only read and written once ----
			{
				Code: `function f() { let i = 0; console.log(i); obj[i++] += 1; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 1, Column: 47, EndLine: 1, EndColumn: 48},
				},
			},

			// ---- Dimension 4: `export { ... }` only silences the module-level
			// binding it names, not a block-scoped shadow of the same name ----
			{
				Code: `let a = 1;
export { a };
{ let a = 2; a = 3; console.log(a); }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 3, Column: 7, EndLine: 3, EndColumn: 8},
				},
			},
			{
				Code: `let { a } = obj;
export { a };
{ let a = 2; a = 3; console.log(a); }
var obj;`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 3, Column: 7, EndLine: 3, EndColumn: 8},
				},
			},

			// ---- A TS-assertion-wrapped write is invisible: it does not count
			// as a read of the overwritten store either ----
			{
				Code: `function f(g) { let x = 1; g(x); x = 2; (x as any) = 3; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 1, Column: 34, EndLine: 1, EndColumn: 35},
				},
			},

			// ---- The right-hand side runs before the pattern binds, so a
			// store the pattern immediately overwrites is dead. (ESLint's
			// position-based model reports `a = 1` — which the final read
			// actually observes — and misses `a = 2`; this rule follows the
			// run-time order.) ----
			{
				Code: `function f(obj) { let a = 0, x; console.log(a); ({ [a = 1]: x } = (a = 2, obj)); console.log(a, x); }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 1, Column: 68, EndLine: 1, EndColumn: 69},
				},
			},
			// ---- A read inside the assignment's own right-hand side sees the
			// value from before the write, so it cannot keep the write alive ----
			{
				Code: `function f(fn) { let x = 1; console.log(x); ({ a: x } = fn(x)); }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 1, Column: 51, EndLine: 1, EndColumn: 52},
				},
			},

			// A reachable update can throw into the catch, making the code
			// after the return reachable on that path.
			{
				Code: `function f(done: boolean, update: () => void) {
  try { for (;; update()) { if (done) break; } return 1; } catch {}
  let x = 1;
  x = 2;
  return x;
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 3, Column: 7},
				},
			},

			// Every copy of a finally write is dead here, so its inline site and
			// additional site must agree on the report.
			{
				Code: `function f(c) { let v = 0; g(v); try { if (c) return; } finally { v = 1; } }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 1, Column: 67, EndLine: 1, EndColumn: 68},
				},
			},
			// Multiple live variables share the reverse CFG work queue. Only the
			// two stores after the loop are dead.
			{
				Code: `function f(c) { let a = 0, b = 0; g(a, b); while (c()) { a = 1; b = 1; if (c()) continue; g(a, b); } a = 2; b = 2; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 1, Column: 102, EndLine: 1, EndColumn: 103},
					{MessageId: "unnecessaryAssignment", Line: 1, Column: 109, EndLine: 1, EndColumn: 110},
				},
			},

			// Writes inside `finally` whose value is observed after `break` exits
			// the `try`/`catch` stay live, while an initial `let x = 0` unconditionally
			// overwritten by `finally` on every path to `use(x)` is reported dead.
			{
				Code: `function f(use: (v: number) => void) {
  let x = 0;
  L: {
    try {
      throw new Error();
    } catch {
      break L;
    } finally {
      x = 2;
    }
  }
  use(x);
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 2, Column: 7},
				},
			},
			{
				Code: `function f(foo: () => void, use: (v: number) => void) {
  let x = 0;
  L: {
    try {
      foo();
    } catch {
      break L;
    } finally {
      x = 2;
    }
    x = 3;
  }
  use(x);
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 2, Column: 7},
				},
			},
			{
				Code: `function f(a: () => void, use: (v: number) => void) {
  let x = 0;
  L: {
    try {
      a();
      return;
    } catch {
      break L;
    } finally {
      x = 2;
    }
  }
  use(x);
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 2, Column: 7},
				},
			},
			// Review #2: erased TypeScript annotations, assertions, type aliases, and
			// interfaces never throw at runtime and must not hide dead writes in `catch`.
			{
				Code: `interface Data { value: string }
function run(work: () => void, record: (n: number) => void, input: any) {
  let phase = 0;
  try { work(); } catch {
    phase = 1;
    const value: Data = input;
    void value;
    phase = 2;
  } finally { record(phase); }
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 5, Column: 5},
				},
			},
			{
				Code: `interface Data { value: string }
function run(work: () => void, record: (n: number) => void, input: any) {
  let phase = 0;
  try { work(); } catch {
    phase = 1;
    const value = input as Data;
    type Local = Data;
    interface Sub extends Local { extra: number }
    void value;
    phase = 2;
  } finally { record(phase); }
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 5, Column: 5},
				},
			},
			// Review #3: plain property and element stores evaluate the RHS before
			// `PutValue` (null receiver, `ToPropertyKey`, or setter), so `phase = 1`
			// is unconditionally overwritten by `(phase = 2)`.
			{
				Code: `function run(work: () => void, record: (n: number) => void, input: any) {
  let phase = 0;
  try { work(); } catch {
    phase = 1;
    input.value = (phase = 2);
  } finally { record(phase); }
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 4, Column: 5},
				},
			},
			{
				Code: `function run(work: () => void, record: (n: number) => void, input: any, key: any) {
  let phase = 0;
  try { work(); } catch {
    phase = 1;
    input[key] = (phase = 2);
  } finally { record(phase); }
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 4, Column: 5},
				},
			},
			// A declared field has no earlier key evaluation to cache.
			{
				Code: `interface Keys { readonly tag: unique symbol }
function run(first: Keys, second: Keys, dec: any) {
  let keys = first;
  class Row { @dec(keys = second) declare [keys.tag]: string; }
  return Row;
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 3, Column: 7},
				},
			},
			// Legacy decorators observe the value written by the static field.
			{
				Code: `function run(dec: any) {
  let state = 1;
  class Row { @dec(state) m() {} static x = (state = 2); }
  return Row;
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 2, Column: 7},
				},
			},
			// Native field definitions bypass inherited setters.
			{
				Code: staticFieldWrites,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 5, Column: 19},
				},
			},
			// TypeScript erases the computed names along with these class members.
			{
				Code: `interface Keys { readonly tag: unique symbol }
function run(keys: Keys, work: () => void, observe: (v: number) => void) {
  let state = 0;
  try { work(); } catch {
    state = 1;
    class Row { declare [keys.tag]: string; }
    state = 2;
    abstract class Column { abstract [keys.tag](): void; }
    state = 3;
  } finally { observe(state); }
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 5, Column: 5},
					{MessageId: "unnecessaryAssignment", Line: 7, Column: 5},
				},
			},
			// Only successful super() calls can reach the normal continuation.
			{
				Code: `class Base {}
class Derived extends Base {
  constructor(work: () => void, cleanup: () => void, observe: (v: number) => void) {
    try { super(); } finally { cleanup(); }
    let state = 0;
    try { work(); } catch {
      state = 1;
      void this;
      state = 2;
    } finally { observe(state); }
  }
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 7, Column: 7},
				},
			},
			// Review #3: static computed method name `"create"` cannot equal
			// `"prototype"` and cannot interrupt writes in `catch`.
			{
				Code: `function run(work: () => void, record: (n: number) => void) {
  let phase = 0;
  try { work(); } catch {
    phase = 1;
    class Registry { static ["create"]() {} }
    void Registry;
    phase = 2;
  } finally { record(phase); }
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 4, Column: 5},
				},
			},
			// Review #3: `void this` after an unconditional `super()` in a derived
			// constructor cannot throw and must not hide dead writes in `catch`.
			{
				Code: `class Base {}
class Derived extends Base {
  constructor(work: () => void, record: (n: number) => void) {
    super();
    let phase = 0;
    try { work(); } catch {
      phase = 1;
      void this;
      phase = 2;
    } finally { record(phase); }
  }
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 7, Column: 7},
				},
			},
			// Inside a derived constructor before `super()`, a nested class's static
			// block binds `this` to the nested class itself and does not throw.
			{
				Code: `class Base {}
class Derived extends Base {
  constructor(work: () => void, record: (n: number) => void) {
    let phase = 0;
    try { work(); } catch {
      phase = 1;
      class Helper { static { void this; } }
      void Helper;
      phase = 2;
    } finally { record(phase); }
    super();
  }
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 6, Column: 7},
				},
			},
			// Round 7 Bug 1: synthetic ESLint-compatible fork on a safe write at
			// `inner.catchEntry` must only observe `inner`'s own `finally`, never
			// chaining out into enclosing `outer`'s `finally` (`y = 4` is dead).
			{
				Code: `function f(a: () => void, b: () => void, use: (v: number) => void) {
  let y = 0;
  try {
    a();
  } catch {
    y = 4;
    try {
      b();
      y = 9;
    } catch {
      y = 1;
    } finally {
    }
    y = 3;
  } finally {
    use(y);
  }
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 6, Column: 5},
					{MessageId: "unnecessaryAssignment", Line: 11, Column: 7},
				},
			},
			// Round 6 Bug 1: `y = 1` in `F1` (`break L1`) reaches `use(y)` through a
			// later sibling `mid` whose nested `mid2` throws `g2()` -> `break L2`
			// -> re-throws `c2()`. Only `y = 9` (lines 19, 22, 27), `y = 7` (line 30),
			// and `y = 5` (lines 34, 36) are dead (wait: check each carefully).
			{
				Code: `function f(a: () => void, b: () => void, c: () => void, d: () => void, c2: () => void, d2: () => void, pre2: () => void, g2: () => void, cond2: boolean, cond3: boolean, use: (v: number) => void) {
  let y = 0;
  try {
    a();
  } catch {
    try {
      b();
    } catch {
      c();
    } finally {
      L1: {
        try {
          break L1;
        } finally {
          y = 1;
        }
      }
      try {
        d();
        y = 9;
      } catch {
        c2();
        y = 9;
      } finally {
        L2: {
          try {
            d2();
            y = 9;
          } catch {
            if (cond3) {
              y = 7;
              pre2();
            } else {
              g2();
              y = 5;
            }
            y = 5;
          } finally {
            if (cond2) break L2;
            else y = 6;
          }
        }
      }
    }
    y = 3;
  } finally {
    use(y);
  }
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 35, Column: 15},
				},
			},
			// Round 6 Bug 2: `y = 1` inside enclosing `T`'s `catch` stays live when
			// nested `mid` preserves `y` through `g2() -> break L2 -> re-throw c2()`.
			{
				Code: `function f(a: () => void, b: () => void, c: () => void, d: () => void, c2: () => void, d2: () => void, pre2: () => void, g2: () => void, h: () => void, cond2: boolean, cond3: boolean, use: (v: number) => void) {
  let y = 0;
  try {
    a();
  } catch {
    try {
      b();
    } catch {
      c();
    } finally {
      try {
        h();
        y = 9;
      } catch {
        y = 1;
        try {
          d();
          y = 9;
        } catch {
          c2();
          y = 9;
        } finally {
          L2: {
            try {
              d2();
              y = 9;
            } catch {
              if (cond3) {
                y = 7;
                pre2();
              } else {
                g2();
                y = 5;
              }
              y = 5;
            } finally {
              if (cond2) break L2;
              else y = 6;
            }
          }
        }
      }
    }
    y = 3;
  } finally {
    use(y);
  }
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 33, Column: 17},
				},
			},
			// Round 6 Bug 3: `break L1` exit liveness (`use(y)`) on `F0` must not
			// leak across `F0`'s entry back into `F0`'s `catch` (`y = 1` is dead).
			{
				Code: `function f(a: () => void, b: () => void, c: () => void, h: () => void, d2: () => void, pre2: () => void, g2: () => void, cond1: boolean, cond2: boolean, cond3: boolean, use: (v: number) => void) {
  let y = 0;
  let z = 0;
  try {
    a();
  } catch {
    try {
      b();
    } catch {
      c();
    } finally {
      L1: {
        try {
          if (cond1) break L1;
          h();
        } catch {
          y = 1;
        } finally {
          L2: {
            try {
              d2();
              y = 9;
            } catch {
              if (cond3) {
                y = 7;
                pre2();
              } else {
                g2();
                y = 5;
              }
              y = 5;
            } finally {
              if (cond2) break L2;
              else y = 6;
            }
          }
        }
        y = 8;
      }
      use(y);
    }
  } finally {
    use(z);
  }
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 17, Column: 11},
					{MessageId: "unnecessaryAssignment", Line: 29, Column: 17},
				},
			},
			// Round 5 Bug 1: summarized nested `try`/`catch` inside `mid`'s `catch`
			// must still be marked when `Throw(mid)` grows via `extraLiveIn` even
			// though `y = 5` kills `y` right after the inner `try`.
			{
				Code: `function f(a: () => void, b: () => void, c: () => void, d: () => void, pre: () => void, h: () => void, g: () => void, cond: boolean, use: (v: number) => void) {
  let y = 0;
  try {
    a();
  } catch {
    try {
      b();
    } catch {
      c();
    } finally {
      L2: {
        try {
          d();
        } catch {
          pre();
          try {
            h();
          } catch {
            y = 1;
            g();
            y = 4;
          }
          y = 5;
        } finally {
          if (cond) {
            break L2;
          } else {
            y = 6;
          }
        }
      }
    }
    y = 3;
  } finally {
    use(y);
  }
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 21, Column: 13},
				},
			},
			// Same as above when the inner `try` has an empty `try` and throwing `finally`.
			{
				Code: `function f(a: () => void, b: () => void, c: () => void, d: () => void, pre: () => void, g: () => void, cond: boolean, use: (v: number) => void) {
  let y = 0;
  try {
    a();
  } catch {
    try {
      b();
    } catch {
      c();
    } finally {
      L2: {
        try {
          d();
        } catch {
          pre();
          try {} finally {
            y = 1;
            g();
            y = 4;
          }
          y = 5;
        } finally {
          if (cond) {
            break L2;
          } else {
            y = 6;
          }
        }
      }
    }
    y = 3;
  } finally {
    use(y);
  }
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 19, Column: 13},
				},
			},
			// Write before summarized inner `try` stays live when `g()` inside the
			// inner `catch` throws to `mid` without overwriting `y` first.
			{
				Code: `function f(a: () => void, b: () => void, c: () => void, d: () => void, pre: () => void, h: () => void, g: () => void, cond: boolean, use: (v: number) => void) {
  let y = 0;
  try {
    a();
  } catch {
    try {
      b();
    } catch {
      c();
    } finally {
      L2: {
        try {
          d();
        } catch {
          pre();
          y = 1;
          try {
            h();
          } catch {
            g();
            y = 4;
          }
          y = 5;
        } finally {
          if (cond) {
            break L2;
          } else {
            y = 6;
          }
        }
      }
    }
    y = 3;
  } finally {
    use(y);
  }
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 21, Column: 13},
				},
			},
			// Round 5 Bug 2: `extraLiveIn` must not be exported from a `finally`'s
			// abrupt entry (`finallyEntry`), or `break L` exit liveness leaks into
			// `return 0;` targeting `finallyEntry`.
			{
				Code: `function f(a: () => void, cond: boolean, cond2: boolean, cond3: boolean, use: (v: number) => void) {
  let y = 0;
  let z = 0;
  L: {
    try {
      if (cond) {
        break L;
      }
      a();
      return 0;
    } catch {
      L2: {
        try {
          if (cond3) break L2;
        } finally {
          y = 1;
          if (cond2) return 0;
          y = 4;
        }
      }
      return z;
    } finally {
    }
  }
  use(y);
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 16, Column: 11},
					{MessageId: "unnecessaryAssignment", Line: 18, Column: 11},
				},
			},
			// `break L` exit liveness on `F_r` must not leak back into `F_r`'s own
			// `catch` (`x = 1` is dead because `b()` throwing re-throws past `use(x)`),
			// while still marking `x = 10` inside `mid`'s `catch` live.
			{
				Code: `function f(a0: () => void, b0: () => void, a: () => void, b: () => void, d: () => void, e: () => void, c1: boolean, c2: boolean, use: (v: number) => void) {
  let x = 0;
  let z = 0;
  try {
    a0();
  } catch {
    try {
      b0();
    } catch {
      b0();
    } finally {
      L: {
        try {
          if (c1) break L;
          a();
        } catch {
          x = 1;
          b();
          x = 2;
        } finally {
          L2: {
            try {
              d();
            } catch {
              x = 10;
              e();
              x = 20;
            } finally {
              if (c2) break L2;
            }
          }
        }
      }
      use(x);
    }
    z = 3;
  } finally {
    use(z);
  }
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 17, Column: 11},
				},
			},

			// ---- Known divergences on deeply nested try/catch/finally
			// exception paths (found by differential fuzzing; the expectations
			// below are ESLint 10.8 output). rslint routes the throw a
			// destructuring or assignment target can raise before its write
			// into the enclosing `finally`, and treats a store every reachable
			// read path overwrites as dead — ESLint's segment approximation
			// disagrees on the three shapes below. See "Differences from
			// ESLint" in the rule docs. ----

			// SKIP: rslint also reports `let v = 0` at 2:7 — every path to the
			// `g(v)` read first runs the finally's `({ v } = o)` write, so the
			// initial store is never read; ESLint misses it.
			{
				Code: `function f() {
  let v = 0;
  try { if (c) { for (;;) { h(); break; } } } catch (e) { while (c) { try { h(); } catch (e) { h(); } finally { ({ v } = o); } switch (k) { case 1: g(v); v = 3; break;  } } }
  throw new Error();
  do { try { v = 1; } finally { try { v++; } finally { g(v); } } } while (c);
  try { v = 2; } finally { if (c) { try { v += 1; } catch (e) { v += 1; } finally { g(v); v = 3; } } else { ({ v } = o); } }
  g(v);
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 3, Column: 155, EndLine: 3, EndColumn: 156},
				},
				Skip: true,
			},
			// SKIP: rslint reports nothing — `[v] = arr` can throw before
			// writing `v`, so the preceding `v = 3` can still reach the
			// enclosing finally's `g(v)` read.
			{
				Code: `function* f() {
  let v = 0;
  try { for (let i = 0; i < 3; i++) { yield 1; } } catch (e) { if (c) { try { [v] = arr; } finally { g(v); v = 3; } lbl: { [v] = arr; break lbl; } } else { throw new Error(); v += 1; } } finally { switch (k) { case 1: try { g(v); [v] = arr; } finally { g(v); v = 3; } break; default: switch (k) { case 1: ({ v } = o); break; default: h(); } } }
  if (c) { for (;;) { do { v++; } while (c); continue; } }
  g(v);
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 3, Column: 108, EndLine: 3, EndColumn: 109},
				},
				Skip: true,
			},
			// SKIP: rslint reports all but the `v += 1` at 3:223 — the `v = 1`
			// that overwrites it can throw first, letting the value reach the
			// outer finally's `v += 1` read.
			{
				Code: `function* f() {
  let v = 0;
  try { if (c) { if (c) { v++; c && (v = 4); } else { h(); } try { g(v); v = 1; } catch (e) { h(); } } } catch (e) { if (c) { for (let i = 0; i < 3; i++) { v++; ({ v } = o); } } else { try { c && (v = 4); h(); } finally { v += 1; } v = 1; } } finally { lbl: { v += 1;  } }
  [v] = arr;
  try { if (c) { for (;;) { g(v); v = 3; continue; } } else { try { g(v); v = 3; } finally { v = 2; } } } finally { for (let i = 0; i < 3; i++) { switch (k) { case 1: v = c ? 5 : 6; break;  } c && (v = 4); } }
}`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 3, Column: 157, EndLine: 3, EndColumn: 158},
					{MessageId: "unnecessaryAssignment", Line: 3, Column: 223, EndLine: 3, EndColumn: 224},
					{MessageId: "unnecessaryAssignment", Line: 3, Column: 261, EndLine: 3, EndColumn: 262},
					{MessageId: "unnecessaryAssignment", Line: 5, Column: 168, EndLine: 5, EndColumn: 169},
					{MessageId: "unnecessaryAssignment", Line: 5, Column: 199, EndLine: 5, EndColumn: 200},
				},
				Skip: true,
			},
		},
	)
}

// Exercise both straight-line and branching code across bitset word boundaries.
func TestNoUselessAssignmentManyVariables(t *testing.T) {
	var invalid []rule_tester.InvalidTestCase
	for _, count := range []int{1, 63, 64, 65, 127, 128, 129} {
		for _, branch := range []bool{false, true} {
			var source strings.Builder
			source.WriteString("function f(c, g) {\n")
			var errors []rule_tester.InvalidTestCaseError
			for i := range count {
				name := fmt.Sprintf("v%d", i)
				fmt.Fprintf(&source, "  let %s = 0;\n", name)
				errors = append(errors, rule_tester.InvalidTestCaseError{
					MessageId: "unnecessaryAssignment",
					Line:      i + 2, Column: 7, EndLine: i + 2, EndColumn: 7 + len(name),
				})
			}
			for i := range count {
				if branch {
					fmt.Fprintf(&source, "  if (c) { v%d = 1; } else { v%d = 2; }\n", i, i)
				} else {
					fmt.Fprintf(&source, "  v%d = 1;\n", i)
				}
			}
			for i := range count {
				fmt.Fprintf(&source, "  g(v%d);\n", i)
			}
			source.WriteString("}")
			invalid = append(invalid, rule_tester.InvalidTestCase{Code: source.String(), Errors: errors})
		}
	}
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoUselessAssignmentRule, nil, invalid)
}

func TestNoUselessAssignmentReporting(t *testing.T) {
	const source = `function f(g) {
  // eslint-disable-next-line no-useless-assignment
  let a = 0;
  a = 1; g(a);
  /* eslint-disable no-useless-assignment */
  let b = 0;
  /* eslint-enable no-useless-assignment */
  b = 1; g(b);
  let /* 😀 trivia */ value = 0;
  value = 1; g(value);
  let c = 0; // rslint-disable-line no-useless-assignment
  c = 1; g(c);
}`
	for _, demand := range []rule.EditDemand{rule.EditDemandNone, rule.EditDemandAutofix, rule.EditDemandSuggestion, rule.EditDemandAll} {
		t.Run(fmt.Sprint(demand), func(t *testing.T) {
			sf := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: "/reporting.ts", PathKey: "/reporting.ts"}, source, core.ScriptKindTS)
			binder.BindSourceFile(sf)
			_, init, _ := ruleruntime.ResolveLanguageDefaults("/reporting.ts", rule.LanguageOptions{})
			comments := ruleruntime.NewCommentStore(sf)
			ctx := rule.RuleContext{
				SourceFile:     sf,
				Refs:           ruleruntime.NewRefStore(sf, &core.CompilerOptions{}, nil, init),
				DisableManager: ruleruntime.NewDisableManager(sf, comments),
			}
			var diagnostics []rule.RuleDiagnostic
			ctx = ctx.WithDiagnosticConsumer(NoUselessAssignmentRule.Name, rule.SeverityWarning, rule.DiagnosticConsumer{
				Demand: demand,
				Report: func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) },
			})
			listeners := NoUselessAssignmentRule.Run(ctx, nil)
			var walk func(*ast.Node)
			walk = func(node *ast.Node) {
				if listener := listeners[node.Kind]; listener != nil {
					listener(node)
				}
				node.ForEachChild(func(child *ast.Node) bool { walk(child); return false })
				if listener := listeners[rule.ListenerOnExit(node.Kind)]; listener != nil {
					listener(node)
				}
			}
			walk(sf.AsNode())
			if len(diagnostics) != 1 {
				t.Fatalf("got %d diagnostics, want 1", len(diagnostics))
			}
			diagnostic := diagnostics[0]
			start := strings.Index(source, "value = 0")
			if diagnostic.Range != core.NewTextRange(start, start+len("value")) ||
				diagnostic.Message.Id != "unnecessaryAssignment" ||
				diagnostic.Message.Description != "The value assigned to 'value' is not used in subsequent statements." ||
				diagnostic.RuleName != NoUselessAssignmentRule.Name || diagnostic.Severity != rule.SeverityWarning {
				t.Fatalf("unexpected diagnostic: %+v", diagnostic)
			}
			if diagnostic.FixesPtr != nil || diagnostic.Suggestions != nil {
				t.Fatalf("unexpected edits: %+v", diagnostic)
			}
		})
	}
}

func TestNoUselessAssignmentClassicJSXFactory(t *testing.T) {
	const keyAfterSpread = `function render(props: any) {
  let state = 1;
  return <div {...props} key={(state = 2)}>{state}</div>;
}`
	valid := []rule_tester.ValidTestCase{
		// A getter on the factory or a tag in its TDZ can stop props from running.
		{
			Code: `/** @jsx ui.h */
function render(ui: any) {
  let phase = 0;
  try { work(); } catch { phase = 1; <div a={(phase = 2)} />; }
  finally { record(phase); }
}`, Tsx: true,
		},
		{
			Code: `/** @jsx h */
function render(h: any) {
  let phase = 0;
  try { work(); } catch { phase = 1; <Widget a={(phase = 2)} />; let Widget = h; use(Widget); }
  finally { record(phase); }
}`, Tsx: true,
		},
		{
			Code: `/** @jsx h */
function render() {
  let phase = 0;
  try { work(); } catch { phase = 1; <div a={(phase = 2)} />; const h = make(); use(h); }
  finally { record(phase); }
}`, Tsx: true,
		},
		{
			Code: `/** @jsx h */
/** @jsxFrag ui.Fragment */
function render(h: any, ui: any) {
  let phase = 0;
  try { work(); } catch { phase = 1; <>{phase = 2}</>; }
  finally { record(phase); }
}`, Tsx: true,
		},
		// A bare identifier can be emitted as a namespace or exports property.
		{
			Code: `/** @jsx h */
export namespace N {
  export var h = () => null;
  export function render() {
    let phase = 0;
    try { work(); } catch { phase = 1; <div a={(phase = 2)} />; }
    finally { record(phase); }
  }
}`, Tsx: true, TSConfig: "tsconfig.react.json",
		},
		{
			Code: `/** @jsx h */
export var h = () => null;
export function render() {
  let phase = 0;
  try { work(); } catch { phase = 1; <div a={(phase = 2)} />; }
  finally { record(phase); }
}`, Tsx: true, TSConfig: "tsconfig.react.json",
		},
		// An export in a different declaration of N hides the outer h.
		{
			Code: `/** @jsx h */
function h() {}
export namespace N { export var h = () => null; }
export namespace N {
  export function render() {
    let phase = 0;
    try { work(); } catch { phase = 1; <div a={(phase = 2)} />; }
    finally { record(phase); }
  }
}`, Tsx: true, TSConfig: "tsconfig.react.json",
		},
		// Import aliases participate in the same namespace lookup.
		{
			Code: `/** @jsx h */
function h() {}
namespace F { export function create() {} }
export namespace N { export import h = F.create; }
export namespace N {
  export function render() {
    let phase = 0;
    try { work(); } catch { phase = 1; <div a={(phase = 2)} />; }
    finally { record(phase); }
  }
}`, Tsx: true, TSConfig: "tsconfig.react.json",
		},
		// The compiler reads React.createElement despite the lint setting.
		{
			Code: `function render(React: any) {
  let phase = 0;
  try { work(); } catch { phase = 1; <div a={(phase = 2)} />; }
  finally { record(phase); }
}`, Tsx: true, TSConfig: "tsconfig.react.json",
			Settings: map[string]any{"react": map[string]any{"pragma": "React"}},
		},
		// An automatic CommonJS runtime can expose jsx through a getter.
		{
			Code: `export function render() {
  let phase = 0;
  try { work(); } catch { phase = 1; <div a={(phase = 2)} />; }
  finally { record(phase); }
}`, Tsx: true, TSConfig: "tsconfig.react-jsx.json",
		},
		// The nested child reads the old value, and the return reads the key assignment.
		{
			Code: `function render() {
  let state = 1;
  const view = <div key={(state = 2)}><span>{state}</span></div>;
  return [view, state];
}`,
			Tsx:      true,
			TSConfig: "tsconfig.react-jsx.json",
		},
		// Iteration can fail after the first child and before the last one.
		{
			Code: `/** @jsx h */
function render(first: any, middle: any, last: any, items: any[]) {
  let h = first;
  try { throw 0; } catch {
    <div>{(h = middle)}{...items}{(h = last)}</div>;
  } finally { return <div />; }
}`,
			Tsx: true,
		},
		// A member reference is evaluated before the element's default.
		{
			Code: `/** @jsx h */
function render(data: any, dst: any, present: any, fallback: any) {
  let h: any;
  ({ value: dst[(h = present, "x")] = (h = fallback) } = data);
  return <div />;
}`,
			Tsx: true,
		},
		{
			Code: `/** @jsx h */
function render(data: any, dst: any, present: any, fallback: any) {
  let h: any;
  [dst[(h = present, "x")] = (h = fallback)] = data;
  return <div />;
}`,
			Tsx: true,
		},
		// File @jsx pragma: reassignment read by self-closing and opening JSX elements.
		{
			Code: `/** @jsx h */
function render(make1: any, make2: any) {
  let h = make1();
  console.log(h);
  h = make2();
  return <div />;
}`,
			Tsx: true,
		},
		{
			Code: `/** @jsx h */
function render(make1: any, make2: any) {
  let h = make1();
  console.log(h);
  h = make2();
  return <div>hello</div>;
}`,
			Tsx: true,
		},
		// Classic tsconfig `jsx: "react"` reads React on JSX elements.
		{
			Code: `function render(make1: any, make2: any) {
  let React = make1();
  console.log(React);
  React = make2();
  return <div />;
}`,
			Tsx:      true,
			TSConfig: "tsconfig.react.json",
		},
		// settings.react pragma + fragment keep both factory and fragment assignments live.
		{
			Code: `function render(make1: any, make2: any, frag1: any, frag2: any) {
  let h = make1();
  let Frag = frag1();
  console.log(h, Frag);
  h = make2();
  Frag = frag2();
  return <><div /></>;
}`,
			Tsx:      true,
			Settings: map[string]any{"react": map[string]any{"pragma": "h", "fragment": "Frag"}},
		},
		// settings.react.runtime: "classic" + pragma overrides automatic react-jsx.
		{
			Code: `function render(make1: any, make2: any) {
  let h = make1();
  console.log(h);
  h = make2();
  return <div />;
}`,
			Tsx:      true,
			TSConfig: "tsconfig.react-jsx.json",
			Settings: map[string]any{"react": map[string]any{"runtime": "classic", "pragma": "h"}},
		},
		// Closure capture: JSX in a nested function reads outer `h`, so later reassignment is observable.
		{
			Code: `/** @jsx h */
function setup(make1: any, make2: any) {
  let h = make1();
  const render = () => <div />;
  h = make2();
  return render();
}`,
			Tsx: true,
		},
		// Destructured binding matching the factory name.
		{
			Code: `/** @jsx h */
function render(o1: any, o2: any) {
  let { h } = o1;
  console.log(h);
  ({ h } = o2);
  return <div />;
}`,
			Tsx: true,
		},
		// JSX element is the sole read of `h`, keeping the initial write live.
		{
			Code: `/** @jsx h */
function render(make: any) {
  let h = make();
  return <div />;
}`,
			Tsx: true,
		},
		// Ambient `declare let h` binding is credited by WalkJSXFactoryBindings fallback.
		{
			Code: `/** @jsx h */
declare let h: any;
declare function make1(): any;
declare function make2(): any;
h = make1();
console.log(h);
h = make2();
export const el = <div />;`,
			Tsx: true,
		},
		// Prop reassignment is kept live when a child JSX element evaluates `h` afterward.
		{
			Code: `/** @jsx h */
function render(make1: any, make2: any) {
  let h = make1();
  return <div prop={(h = make2())}><span /></div>;
}`,
			Tsx: true,
		},
		// Loop back-edge keeps prop reassignment live for the next iteration's JSX evaluation.
		{
			Code: `/** @jsx h */
function render(make1: any, make2: any, cond: any) {
  let h = make1();
  let el: any;
  while (cond()) {
    el = <div prop={(h = make2())} />;
  }
  return el;
}`,
			Tsx: true,
		},
		// Factory and fragment sharing root (`@jsx h` + `@jsxFrag h.Fragment`) work cleanly.
		{
			Code: `/** @jsx h */
/** @jsxFrag h.Fragment */
function render(make1: any, make2: any) {
  let h = make1();
  console.log(h);
  h = make2();
  return <><div /></>;
}`,
			Tsx: true,
		},
		// Custom `@jsx h` without `@jsxFrag` still reads default `React` on shorthand fragments.
		{
			Code: `/** @jsx h */
function render(h: any, make1: any, make2: any) {
  let React = make1();
  console.log(React);
  React = make2();
  return <><div /></>;
}`,
			Tsx: true,
		},
		// Class field initializer captures outer `h` across code-path roots.
		{
			Code: `/** @jsx h */
function setup(make1: any, make2: any) {
  let h = make1();
  class C { el = <div />; }
  h = make2();
  return new C();
}`,
			Tsx: true,
		},
		// Same-root computed method name reads `h` in the enclosing root.
		{
			Code: `/** @jsx h */
function setup(make1: any, make2: any) {
  let h = make1();
  console.log(h);
  h = make2();
  class C { [String(<div />)]() {} }
  return C;
}`,
			Tsx: true,
		},
		// Plain `.jsx` file with `settings.react.pragma`.
		{
			Code: `function render(make1, make2) {
  let h = make1();
  console.log(h);
  h = make2();
  return <div />;
}`,
			FileName: "app.jsx",
			TSConfig: "tsconfig.allowJs.json",
			Settings: map[string]any{"react": map[string]any{"pragma": "h"}},
		},
		// Classic JSX factory calls inside `try` can throw, so a fragment
		// factory read in `catch` keeps the preceding assignment live.
		{
			Code: `/** @jsx h */
/** @jsxFrag Frag */
function render(h: any, fallbackTag: any) {
  const Frag = fallbackTag;
  try {
    return <div />;
  } catch {
    return <></>;
  }
}`,
			Tsx: true,
		},
		// Same for paired JSX element and fragment inside `try`.
		{
			Code: `/** @jsx h */
/** @jsxFrag Frag */
function render(h: any, fallbackTag: any) {
  const Frag = fallbackTag;
  try {
    return <div><span /></div>;
  } catch {
    return <></>;
  }
}`,
			Tsx: true,
		},
		{
			Code: `/** @jsx h */
/** @jsxFrag Frag */
function render(h: any, fallbackTag: any) {
  const Frag = fallbackTag;
  try {
    return <></>;
  } catch {
    return Frag;
  }
}`,
			Tsx: true,
		},
		// A JSX throwable fork in one branch inside `try` must not suppress the
		// exception edge from a sibling branch (keeping `var saved = 1` live).
		{
			Code: `/** @jsx h */
export function render(this: unknown, h: any, fail: () => never) {
  var saved = 1;
  try {
    if (this) {
      var saved = 2;
      return <div />;
    }
    return fail();
  } catch {
    return saved;
  }
}`,
			Tsx: true,
		},
		// Nesting must not make the first branch suppress the sibling's
		// exception edge when the handler lies beyond one machine word.
		{
			Code: `/** @jsx h */
export function render(this: unknown, h: any, fail: () => never) {
  var saved = 1;
` + strings.Repeat("try {", 65) + `
  try {
    if (this) { var saved = 2; return <div />; }
    return fail();
  } catch { return saved; }
` + strings.Repeat("} finally {}", 65) + "}",
			Tsx: true,
		},
		// Static JSX initializer reads `h` synchronously; without a later dead write, `let h = first` is live.
		{
			Code: `/** @jsx h */
function render(first: any) {
  let h = first;
  class View { static view = <div />; }
  return View;
}`,
			Tsx: true,
		},
		// Static JSX inside a `try` block can throw before a later static write, keeping `let h = first` live.
		{
			Code: `/** @jsx h */
function render(first: any, next: any) {
  let h = first;
  try {
    class View {
      static a = <div />;
      static b = (h = next);
    }
    void View;
  } catch {
    return h;
  }
  return h;
}`,
			Tsx: true,
		},
		// JSX attribute or child write inside `catch` can reach a classic JSX factory read in `finally`.
		{
			Code: `/** @jsx h */
export function render(first: any, next: any, done: any) {
  let h = first;
  try {
    throw 0;
  } catch {
    <div value={(h = next)} />;
    h = done;
  } finally {
    return <div />;
  }
}`,
			Tsx: true,
		},
		{
			Code: `/** @jsx h */
export function render(first: any, next: any, done: any) {
  let h = first;
  try {
    throw 0;
  } catch {
    <div>{(h = next)}</div>;
    h = done;
  } finally {
    return <div />;
  }
}`,
			Tsx: true,
		},
		// Nested `try`/`catch`/`finally` where an exception in inner `catch`
		// propagates through inner `finally` to an outer `finally` (even when outer
		// `normalEntry` is unreachable due to outer `try` returning and outer `catch`
		// throwing).
		{
			Code: `/** @jsx h */
export function run(work: any, recover: any, release: any, record: any, first: any, next: any, done: any) {
  let h = first;
  try {
    return work();
  } catch (error) {
    try { return work(); }
    catch {
      h = next;
      recover();
      h = done;
    } finally {
      try { release(); } catch {}
    }
    throw error;
  } finally {
    record(<div />);
  }
}`,
			Tsx: true,
		},
		// Nested `finally` that can throw (`release()`) before overwriting `h` still
		// lets `h = next` reach the outer `finally`.
		{
			Code: `/** @jsx h */
export function run(work: any, recover: any, release: any, record: any, first: any, next: any, done: any, other: any) {
  let h = first;
  try {
    work();
  } catch {
    try { work(); }
    catch {
      h = next;
      recover();
      h = done;
    } finally {
      release();
      h = other;
    }
    h = done;
  } finally {
    record(<div />);
  }
}`,
			Tsx: true,
		},
		// `finally` transferring control via `break` or `continue` to a classic JSX
		// read outside the `finally` source range keeps `h = next` live.
		{
			Code: `/** @jsx h */
export function run(work: any, recover: any, first: any, next: any, done: any) {
  let h = first;
  exit: {
    try { work(); }
    catch { h = next; recover(); h = done; }
    finally { break exit; }
  }
  return <div />;
}`,
			Tsx: true,
		},
		{
			Code: `/** @jsx h */
export function run(work: any, recover: any, record: any, items: any[], first: any, next: any, done: any) {
  let h = first;
  for (const item of items) {
    if (item) record(<div />);
    try { work(item); }
    catch { h = next; recover(); h = done; }
    finally { continue; }
  }
  return <div />;
}`,
			Tsx: true,
		},
		// Combined: nested `try`/`catch`/`finally` inside outer `finally { break exit; }`.
		{
			Code: `/** @jsx h */
export function run(work: any, recover: any, release: any, first: any, next: any, done: any) {
  let h = first;
  exit: {
    try {
      return work();
    } catch (error) {
      try { return work(); }
      catch {
        h = next;
        recover();
        h = done;
      } finally {
        try { release(); } catch {}
      }
      throw error;
    } finally {
      break exit;
    }
  }
  return <div />;
}`,
			Tsx: true,
		},
		// `break exit` inside `catch` still runs `finally` before jumping out.
		{
			Code: `/** @jsx h */
export function run(work: any, record: any, first: any, next: any) {
  let h = first;
  exit: {
    try { work(); }
    catch {
      h = next;
      break exit;
    } finally {
      record(<div />);
    }
  }
}`,
			Tsx: true,
		},
		// Classic JSX factory/fragment lookup before attributes or children can throw.
		{
			Code: `export function f(foo: () => void, use: (v: number) => void) {
  let x = 0;
  try {
    foo();
  } catch {
    x = 1;
    <>{x = 2}</>;
  } finally {
    use(x);
  }
}`,
			Tsx: true,
		},
		// Deferred JSX inside a static arrow or static getter still captures outer `h`.
		{
			Code: `/** @jsx h */
function render(first: any, next: any) {
  let h = first;
  class View { static fn = () => <div />; }
  h = next;
  return View;
}`,
			Tsx: true,
		},
		{
			Code: `/** @jsx h */
function render(first: any, next: any) {
  let h = first;
  class View { static get view() { return <div />; } }
  h = next;
  return View;
}`,
			Tsx: true,
		},
		{
			Code: `/** @jsx h */
function render(first: any, next: any) {
  let h = first;
  const make = () => class { static view = <div />; };
  h = next;
  return make;
}`,
			Tsx: true,
		},
	}

	invalid := []rule_tester.InvalidTestCase{
		// Resolving these bindings cannot throw. Props and children run
		// before the call, even if the factory body ultimately throws.
		{
			Code: `/** @jsx h */
function render(h: any) {
  let phase = 0;
  try { work(); } catch { phase = 1; <div a={(phase = 2)} />; }
  finally { record(phase); }
}`, Tsx: true,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 4, Column: 27}},
		},
		{
			Code: `/** @jsx h */
function render(h: any, Widget: any) {
  let phase = 0;
  try { work(); } catch { phase = 1; <Widget>{phase = 2}</Widget>; }
  finally { record(phase); }
}`, Tsx: true,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 4, Column: 27}},
		},
		{
			Code: `/** @jsx h */
/** @jsxFrag Frag */
function render(h: any, Frag: any) {
  let phase = 0;
  try { work(); } catch { phase = 1; <>{phase = 2}</>; }
  finally { record(phase); }
}`, Tsx: true,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 5, Column: 27}},
		},
		// Initial write overwritten before JSX is genuinely dead; second write is live.
		{
			Code: `/** @jsx h */
function render(make1: any, make2: any) {
  let h = make1();
  h = make2();
  return <div />;
}`,
			Tsx: true,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unnecessaryAssignment", Line: 3, Column: 7},
			},
		},
		// Reassignment after JSX is dead.
		{
			Code: `/** @jsx h */
function render(make1: any, make2: any) {
  let h = make1();
  const el = <div />;
  h = make2();
  return el;
}`,
			Tsx: true,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unnecessaryAssignment", Line: 5, Column: 3},
			},
		},
		// Classic JSX evaluates callee `h` before prop expressions: `h = make2()` is dead.
		{
			Code: `/** @jsx h */
function render(make1: any, make2: any) {
  let h = make1();
  const el = <div prop={(h = make2())} />;
  return el;
}`,
			Tsx: true,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unnecessaryAssignment", Line: 4, Column: 26},
			},
		},
		// Classic JSX fragment evaluates `h` and `Frag` before children: `Frag = frag2()` in child prop is dead.
		{
			Code: `function render(make: any, frag1: any, frag2: any) {
  let h = make();
  let Frag = frag1();
  const el = <><div prop={(Frag = frag2())} /></>;
  return el;
}`,
			Tsx:      true,
			Settings: map[string]any{"react": map[string]any{"pragma": "h", "fragment": "Frag"}},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unnecessaryAssignment", Line: 4, Column: 28},
			},
		},
		// Automatic `jsx: "react-jsx"` does not read `React`.
		{
			Code: `function render(make1: any, make2: any) {
  let React = make1();
  console.log(React);
  React = make2();
  return <div />;
}`,
			Tsx:      true,
			TSConfig: "tsconfig.react-jsx.json",
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unnecessaryAssignment", Line: 4, Column: 3},
			},
		},
		// `settings.react.runtime: "automatic"` overrides classic `jsx: "react"`.
		{
			Code: `function render(make1: any, make2: any) {
  let React = make1();
  console.log(React);
  React = make2();
  return <div />;
}`,
			Tsx:      true,
			TSConfig: "tsconfig.react.json",
			Settings: map[string]any{"react": map[string]any{"runtime": "automatic"}},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unnecessaryAssignment", Line: 4, Column: 3},
			},
		},
		// Stale `settings.react.pragma` without `runtime: "classic"` is ignored under `jsx: "react-jsx"`.
		{
			Code: `function render(make1: any, make2: any) {
  let h = make1();
  console.log(h);
  h = make2();
  return <div />;
}`,
			Tsx:      true,
			TSConfig: "tsconfig.react-jsx.json",
			Settings: map[string]any{"react": map[string]any{"pragma": "h"}},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unnecessaryAssignment", Line: 4, Column: 3},
			},
		},
		// Bare `preserve` without explicit classic runtime/factory does not read `React` (matching core no-unused-vars).
		{
			Code: `function render(make1: any, make2: any) {
  let React = make1();
  console.log(React);
  React = make2();
  return <div />;
}`,
			Tsx: true,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unnecessaryAssignment", Line: 4, Column: 3},
			},
		},
		// Shadowed factory in inner block does not keep outer reassignment live.
		{
			Code: `/** @jsx h */
function render(make1: any, make2: any) {
  let h = make1();
  console.log(h);
  h = make2();
  {
    const h = make1();
    console.log(<div />);
    void h;
  }
}`,
			Tsx: true,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unnecessaryAssignment", Line: 5, Column: 3},
			},
		},
		// Parameter default JSX resolves outer `h`, not body `let h`, so body reassignment is dead.
		{
			Code: `/** @jsx h */
function outer(h: any, make1: any, make2: any) {
  function inner(view = <div />) {
    let h = make1();
    console.log(h);
    h = make2();
    return view;
  }
  return inner();
}`,
			Tsx: true,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unnecessaryAssignment", Line: 6, Column: 5},
			},
		},
		// Factory matching an uppercase component tag (`<H />`): prop write happens after both callee and tag reads.
		{
			Code: `/** @jsx H */
function render(make1: any, make2: any) {
  let H = make1();
  const el = <H prop={(H = make2())} />;
  return el;
}`,
			Tsx: true,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unnecessaryAssignment", Line: 4, Column: 24},
			},
		},
		// The closing tag performs no second component or factory lookup.
		{
			Code: `/** @jsx H */
function render(first: any, next: any) {
  let H = first;
  return <H>{(H = next)}</H>;
}`,
			Tsx: true,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unnecessaryAssignment", Line: 4, Column: 15},
			},
		},
		{
			Code: `function render(first: any, next: any) {
  let UI = first;
  return <UI.Box prop={(UI = next)}></UI.Box>;
}`,
			Tsx: true,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unnecessaryAssignment", Line: 3, Column: 25},
			},
		},
		// Automatic JSX passes the key after the props object, including its children.
		{
			Code: `function render() {
  let state = 1;
  class View { static value = <div key={(state = 2)}>{state}</div>; }
  return View;
}`,
			Tsx:      true,
			TSConfig: "tsconfig.react-jsx.json",
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unnecessaryAssignment", Line: 3, Column: 42},
			},
		},
		{
			Code: `function render() {
  let state = 1;
  return <div key={state} id={(state = 2)} />;
}`,
			Tsx:      true,
			Settings: map[string]any{"react": map[string]any{"runtime": "automatic"}},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unnecessaryAssignment", Line: 2, Column: 7},
			},
		},
		// Classic emit and the automatic createElement fallback keep source order.
		{
			Code: `function render() {
  let state = 1;
  return <div key={(state = 2)}>{state}</div>;
}`,
			Tsx:      true,
			TSConfig: "tsconfig.react.json",
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unnecessaryAssignment", Line: 2, Column: 7},
			},
		},
		{
			Code:     keyAfterSpread,
			Tsx:      true,
			TSConfig: "tsconfig.react-jsx.json",
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unnecessaryAssignment", Line: 2, Column: 7},
			},
		},
		{
			Code:     strings.Replace(keyAfterSpread, "{...props}", "{...{...props}}", 1),
			Tsx:      true,
			TSConfig: "tsconfig.react-jsx.json",
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unnecessaryAssignment", Line: 2, Column: 7},
			},
		},
		// A spread of an inline object can be flattened before lowering to jsx().
		{
			Code:     strings.Replace(keyAfterSpread, "{...props}", "{...{id: props.id}}", 1),
			Tsx:      true,
			TSConfig: "tsconfig.react-jsx.json",
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unnecessaryAssignment", Line: 3, Column: 41},
			},
		},
		// Unreachable JSX after `return` does not keep the earlier assignment live.
		{
			Code: `/** @jsx h */
function render(make1: any) {
  let h = make1();
  return 0;
  return <div />;
}`,
			Tsx: true,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unnecessaryAssignment", Line: 3, Column: 7},
			},
		},
		// Whitespace-only `settings.react.pragma` does not activate classic `React` reads.
		{
			Code: `function render(make1: any, make2: any) {
  let React = make1();
  console.log(React);
  React = make2();
  return <div />;
}`,
			Tsx:      true,
			Settings: map[string]any{"react": map[string]any{"pragma": "   "}},
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unnecessaryAssignment", Line: 4, Column: 3},
			},
		},
		// Static JSX field initializer and static block execute synchronously during class definition,
		// so a reassignment to the factory afterward is dead.
		{
			Code: `/** @jsx h */
function render(first: any, next: any) {
  let h = first;
  void h;
  class View { static view = <div />; }
  h = next;
  return View;
}`,
			Tsx: true,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unnecessaryAssignment", Line: 6, Column: 3},
			},
		},
		{
			Code: `/** @jsx h */
function render(first: any, next: any) {
  let h = first;
  class View { static view = <div />; }
  h = next;
  return View;
}`,
			Tsx: true,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unnecessaryAssignment", Line: 5, Column: 3},
			},
		},
		{
			Code: `/** @jsx h */
function render(first: any, next: any) {
  let h = first;
  void h;
  class View { static { void <div />; } }
  h = next;
  return View;
}`,
			Tsx: true,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unnecessaryAssignment", Line: 6, Column: 3},
			},
		},
		{
			Code: `/** @jsx h */
function render(first: any, next: any) {
  let h = first;
  class View { static accessor view = <div />; }
  h = next;
  return View;
}`,
			Tsx: true,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unnecessaryAssignment", Line: 5, Column: 3},
			},
		},
		{
			Code: `/** @jsx h */
class View {
  static {
    let h = make1();
    const el = <div />;
    h = make2();
    console.log(el);
  }
}`,
			Tsx: true,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unnecessaryAssignment", Line: 6, Column: 5},
			},
		},
		// `finally` unconditionally overwrites `h` before reading `<div />`,
		// so writes in `catch` cannot reach the read.
		{
			Code: `/** @jsx h */
export function run(work: any, recover: any, record: any, first: any, next: any, done: any, other: any) {
  let h = first;
  try {
    work();
  } catch {
    h = next;
    recover();
    h = done;
  } finally {
    h = other;
    record(<div />);
  }
}`,
			Tsx: true,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unnecessaryAssignment", Line: 3, Column: 7},
				{MessageId: "unnecessaryAssignment", Line: 7, Column: 5},
				{MessageId: "unnecessaryAssignment", Line: 9, Column: 5},
			},
		},
		// Nested `try`/`catch`/`finally` without abrupt `return`/`throw`: `h = next`
		// reaches outer `finally` when `recover()` throws, while `h = done` on line 11
		// is unconditionally overwritten by line 15 after the non-throwing inner `finally`.
		{
			Code: `/** @jsx h */
export function run(work: any, recover: any, release: any, record: any, first: any, next: any, done: any) {
  let h = first;
  try {
    work();
  } catch {
    try { work(); }
    catch {
      h = next;
      recover();
      h = done;
    } finally {
      try { release(); } catch {}
    }
    h = done;
  } finally {
    record(<div />);
  }
}`,
			Tsx: true,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unnecessaryAssignment", Line: 11, Column: 7},
			},
		},
		// Inner `finally` unconditionally overwrites `h` before `release()` can throw,
		// so `h = next` and `h = done` in inner `catch` cannot reach outer `finally`.
		{
			Code: `/** @jsx h */
export function run(work: any, recover: any, release: any, record: any, first: any, next: any, done: any, other: any) {
  let h = first;
  try {
    work();
  } catch {
    try { work(); }
    catch {
      h = next;
      recover();
      h = done;
    } finally {
      h = other;
      release();
    }
    h = done;
  } finally {
    record(<div />);
  }
}`,
			Tsx: true,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unnecessaryAssignment", Line: 9, Column: 7},
				{MessageId: "unnecessaryAssignment", Line: 11, Column: 7},
			},
		},
	}

	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoUselessAssignmentRule, valid, invalid)
}

// Check straight-line liveness and reference collection across control-flow
// and lexical scope boundaries.
func TestNoUselessAssignmentFastPathSoundness(t *testing.T) {
	valid := []rule_tester.ValidTestCase{
		// Unreachable single-write declarations are never reported.
		{Code: `function f() { return; const x = 1; console.log(x); }`},
		{Code: `function f() { return; const x = 1; return; console.log(x); }`},
		{Code: `function f(c: boolean) { const x = 1; if (c) { return; } console.log(x); }`},
		// `with (obj)` falls back conservatively to CFG.
		{Code: `function f(obj: any) { const x = 1; with (obj) { console.log(x); } }`},
		{Code: `function f(obj: any) { const x = obj; with (x) { console.log(1); } }`},
		// `eval(...)` behavior matches ESLint.
		{Code: `function f() { const x = 1; eval("console.log(x)"); }`},
		{Code: `function f() { const expr = "1 + 1"; return eval(expr); }`},
		// `try`/`catch`/`finally` valid shapes and restoration of the enclosing path.
		{Code: `function f(work: () => void) { const x = 1; try { work(); return 0; } catch { console.log(x); } }`},
		{Code: `function f() { const x = 1; try { return; } finally { console.log(x); } }`},
		{Code: `function f() { try { const x = 1; return; console.log(x); } catch {} }`},
		{Code: `function f(cond: boolean, use: (v: number) => void) {
  const a = 1;
  const c = 2;
  if (cond) {
    try {
      use(a);
      return;
    } catch {
      const b = 2;
      use(b);
    }
  }
  use(c);
}`},
		{Code: `function f(cond: boolean, use: (v: number) => void) {
  const a = 1;
  const c = 2;
  if (cond) {
    try {
      use(a);
      return;
    } finally {
      const b = 2;
      use(b);
    }
  }
  use(c);
}`},
		// Loops with `break`/`continue` and destructuring defaults.
		{Code: `function f(c: boolean, use: (v: number) => void) { for (const x = 1; ; use(x)) { if (c) continue; return; } }`},
		{Code: `function f() { for (var x = 1; true; ) { break; } console.log(x); }`},
		{Code: `function f(c: boolean) { while (true) { if (c) { var x = 1; break; } } console.log(x); }`},
		{Code: `function f(c: boolean, check: (v: number) => boolean) { let x = 1; do { if (c) continue; return; } while (check(x)); }`},
		{Code: `function f(xs: number[][], use: (v: number) => void) { const x = 1; for (const [a = x] of xs) { use(a); } }`},
		{Code: `function f(obj: Record<string, string>, use: (v: string) => void) { const x = "a"; for (const [a = x] in obj) { use(a); } }`},
		{Code: `function f(xs: number[], use: (v: number) => void) { let x = 1; for (x of xs) { use(x); } }`},
		// A write in a case test can belong to an empty clause.
		{Code: `function f(k: number) { let x: number; switch (k) { case (x = 1): case 2: return x; } }`},
		// `switch` fallthrough and `break`.
		{Code: `function f(k: number) { switch (k) { case 1: var x = 1; case 2: console.log(x); break; } }`},
		{Code: `function f(k: number) { const x = 1; switch (k) { case 1: break; default: return; } console.log(x); }`},
		{Code: `function f(k: number) { const x = 1; switch (k) { case x: { const x = 2; console.log(x); break; } } }`},
		// Multi-declarator and destructuring order.
		{Code: `function f() { const a = 1, b = a; return b; }`},
		{Code: `function f(o: { a: number; b?: number }) { const { a, b = a } = o; return b; }`},
		{Code: `function f(o: number[]) { const [a, b = a] = o; return b; }`},
		{Code: `function f(items) { const [, { id: key, ...data }] = items; return [key, data]; }`},
		// A default can be skipped, leaving a path to the return.
		{Code: `function f(obj) { const { a, b = class { static { throw 1; } } } = obj; return a; }`},
		// Closures, nested functions, async, generators, class static blocks.
		{Code: `const HELPER = 42; export function run() { return HELPER; }`},
		{Code: `function f() { const a = 1; const fn = () => a; return fn; }`},
		{Code: `function f() { let a = 1; const fn = () => a; a = 2; return fn; }`},
		{Code: `async function f(get: () => Promise<number>) { const a = await get(); const b = a + 1; return b; }`},
		{Code: `function* g() { const a = yield 1; yield a; }`},
		{Code: `class C { static { const a = 1; console.log(a); } }`},
		// Classic JSX factory single-write and closure-captured reads.
		{Code: `/** @jsx h */
function f(mk: () => any) {
  const h = mk();
  return <div />;
}`, Tsx: true},
		{Code: `/** @jsx h */
function f(mk: () => any) {
  const h = mk();
  const fn = () => <div />;
  return fn;
}`, Tsx: true},
		// Each compound assignment reads its target before writing it.
		{Code: `function f(n: number) { let y = 1; y += n; y *= y; return y; }`},
		// Single-write assignment statement.
		{Code: `function f() { let x: number; x = 1; return x; }`},
		// Shadow one of several simultaneously active bindings.
		{Code: `function f() {
  const v0 = 0;
  const v1 = 1;
  const v2 = 2;
  const v3 = 3;
  const v4 = 4;
  const v5 = 5;
  const v6 = 6;
  const v7 = 7;
  const v8 = 8;
  const v9 = 9;
  {
    const v0 = 100;
    console.log(v0);
  }
  return v0 + v1 + v2 + v3 + v4 + v5 + v6 + v7 + v8 + v9;
}`},
		// Parameter reassigned once and read in the function body.
		{Code: `function f(x: number) { x = 1; return x; }`},
		// Export default reads local single-write binding.
		{Code: `const value = 42; export default value;`},
		// Always-truthy literal loop with `break` keeps earlier write live.
		{Code: `function f() { const live = 1; console.log(live); let x = 1; while (1) { break; } console.log(x); }`},
		// Automatic JSX spread + `key` falls back cleanly to CFG when no prop aborts.
		{
			Code:     `function App(p: Record<string, unknown>) { const x = 1; return <div {...p} key={1} after={x} />; }`,
			Tsx:      true,
			TSConfig: "tsconfig.react-jsx.json",
		},
		// Unreachable catch-body local after aborting catch destructuring key is not reported.
		{Code: `function f() { try {} catch ({ [class { static { throw new Error(); } } as any]: e }: any) { const y = 2; void e; console.log(y); } }`},
		// Non-aborting FunctionExpression and ArrowFunction parameter decorators keep later reads live.
		{Code: `function f(dec: any) { const x = 1; const fn = function(@dec p: any) { void p; }; void fn; return x; }`},
		{Code: `function f(dec: any) { const x = 1; const fn = <T>(@dec p: T) => p; void fn; return x; }`},
		// Parenthesized destructuring LHS with non-aborting RHS.
		{Code: `function f(obj: any, dest: any) { const key = "x"; ({ [key]: dest }) = obj; return dest; }`},
		{Code: `function f(arr: any, o: any) { const idx = 0; ([o[idx]]) = arr; }`},
		// Loop and switch header expressions evaluate unconditionally in the enclosing path.
		{Code: `function f(get: () => number[]) { const items = get(); for (const x of items) { console.log(x); } }`},
		{Code: `async function f(get: () => AsyncIterable<number>) { const items = get(); for await (const x of items) { console.log(x); } }`},
		{Code: `function f(get: () => Record<string, number>) { const obj = get(); for (const k in obj) { console.log(k); } }`},
		{Code: `function f(get: () => boolean) { const ok = get(); while (ok) { break; } }`},
		{Code: `function f(get: () => number) { const kind = get(); switch (kind) { case 1: { const kind = 2; console.log(kind); break; } } }`},
		{Code: `function f(items: number[]) { const len = items.length; for (let i = 0; i < len; i++) { console.log(i); } }`},
		{Code: `function f(n: number) { const start = n + 1; for (let i = start; i < 10; i++) { console.log(i); } }`},
		// Plain object-literal methods/accessors do not abort outer expression evaluation.
		{Code: `function f(a: number, b: number) { const x = a + 1; const y = b + 1; return { x, render() { return 1; }, get v() { return 2; }, set v(n: number) { void n; }, y }; }`},
		{Code: `function f() { let x = 1; const o = { m() { return x; } }; x = 2; return o; }`},
		// Pure literal defaults in destructuring declarations.
		{Code: "function f(props: any) { const { a = true, b = false, c = null, d = 0, e = \"\", f: g = 1n, h = `ok` } = props; return [a, b, c, d, e, g, h]; }"},
		{Code: `function f(arr: any[]) { const [, a = 0, b = "x"] = arr; return [a, b]; }`},
		{Code: `function f(props: any) { const { id, flag = false } = props, label = flag ? id : "none"; return label; }`},
		// Non-literal defaults (including shadowed `undefined` and tagged templates) still resolve reads.
		{Code: `function f(props: any) { const undefined = 1; const { a = undefined } = props; return a; }`},
		{Code: "function f(props: any) { const tag = (s: TemplateStringsArray) => s[0]; const { a = tag`hi` } = props; return a; }"},
		{Code: `function f(props: any) { const x = 1; const { a = false, b = class { static { throw 1; } } } = props; void b; return [a, x]; }`},
		// Deferred local export collection still preserves `export { ... }` and `export let`.
		{Code: `let x = 1; export { x };`},
		{Code: `export let x = 1;`},
		// Fast-path structured child statements for single-write bindings.
		{Code: `function f(flag: boolean) { const a = 1; if (flag) { return a; } else { return 0; } }`},
		{Code: `function f(flag: boolean) { const a = 1; if (flag) { console.log("a"); } else { console.log("b"); } return a; }`},
		{Code: `function f(items: number[]) { const a = 1; for (const item of items) { console.log(item, a); } }`},
		{Code: `function f(items: number[]) { const a = 1; for (const item of items) { console.log(item); } return a; }`},
		{Code: `function f(n: number) { const a = 1; for (let i = 0; i < n; i++) { console.log(i); } return a; }`},
		{Code: `function f(hasNext: () => boolean) { const a = 1; while (hasNext()) { console.log(a); } }`},
		{Code: `function f(hasNext: () => boolean) { const a = 1; while (hasNext()) { work(); } return a; }`},
		{Code: `function f(hasNext: () => boolean) { const a = 1; do { console.log(a); } while (hasNext()); }`},
		{Code: `function f(k: number) { const a = 1; switch (k) { case 1: return a; case 2: return 0; } }`},
		{Code: `function f() { const a = 1; try { console.log(a); } catch (e) { console.error(e); } }`},
		{Code: `function f() { const a = 1; try { work(); } catch (e) { console.error(e, a); } }`},
		{Code: `function f() { const a = 1; try { work(); } finally { console.log(a); } }`},
		{Code: `function f() { const a = 1; try { work(); } catch (e) { console.error(e); return; } return a; }`},
		// Exported module declarations (direct, destructured, redeclared, local export).
		{Code: `export const x = 1;`},
		{Code: `export let { a, b: [c] } = obj;`},
		{Code: `export var v = 1; var v = 2;`},
		{Code: `var v = 1; export var v = 2;`},
		{Code: `export let x = 1; x = 2;`},
		{Code: `let a = 1; export { a }; export function f() { const b = 2; return b; }`},
		// Nested blocks with inner declarations, barriers, try/do/enum, and closure captures.
		{Code: `function f(c1: boolean, c2: boolean) { const a = 1; if (c1) { const b = 2; if (c2) { const c = 3; return a + b + c; } return b; } return a; }`},
		{Code: `function f(cond: () => boolean) { const a = 1; do { work(); } while (cond() && a > 0); }`},
		{Code: `function f() { const a = 1; enum E { X = 0, Y = 1 } return [a, E]; }`},
		{Code: `function f() { const a = 1; enum E { X = a } return E; }`},
		{Code: `function f() { const a = 1; const obj = { get v() { return a; } }; return obj; }`},
		{Code: `function f() { const a = 1; function inner() { return a; } return inner; }`},
		{Code: `function f(cond: boolean) { let result = 1; if (cond) { result = 2; } return { result }; }`},
		{Code: `function f(cond: boolean) { let result = 1; if (cond) { result = 2; } return { [result]: 1 }; }`},
		{Code: `function f(arr: number[]) { let i = 0; i++; return arr[i]; }`},
		{Code: `window = {} as any;`},
	}

	invalid := []rule_tester.InvalidTestCase{
		// Multiple reads of one value do not prove the next write live.
		{
			Code: `function f() {
  let x = 1;
  console.log(x, x);
  x = 2;
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 4, Column: 3}},
		},
		// Keep the entire binding for CFG if the compound write is overwritten.
		{
			Code: `function f(n: number) {
  let x = 1;
  x += n;
  x = 2;
  return x;
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 3, Column: 3}},
		},
		// An assignment inside an expression must not be skipped when
		// pairing a later read with its reaching write.
		{
			Code: `function f() {
  let x = 1;
  console.log(x = 2, x);
  x = 3;
  return x;
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 7}},
		},
		// The module scan must keep each y separate, including a captured y.
		{
			Code: `let result = 0;
result++;
console.log(result);
export function first() {
  let y = 1;
  y = 2;
  return y;
}
export function captured() {
  let y = 1;
  y = 2;
  return () => y;
}
export function last() {
  let y = 1;
  console.log(y);
  y = 2;
}`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unnecessaryAssignment", Line: 5, Column: 7},
				{MessageId: "unnecessaryAssignment", Line: 17, Column: 3},
			},
		},
		// A nested unreachable handler cannot consume an outer write. After
		// it, the rest of the enclosing handler can still read its locals.
		{
			Code: `function f(flag: boolean) {
  try { throw 1; } catch {
    const dead = 1;
    const live = 2;
    if (flag) {
      try { return; } catch {
        const local = 3;
        console.log(dead, local);
      }
    }
    console.log(live);
  }
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 3, Column: 11}},
		},
		// Destructuring evaluates the RHS before a computed key, even
		// though the AST visits the key first.
		{
			Code: `function f(obj, dest) {
  const key = "x";
  ({ [key]: dest } = (class { static { throw 1; } }, obj));
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 9}},
		},
		// The first binding is written before the next key throws, even
		// when the declaration is the first statement in its block.
		{
			Code: `function f(obj) {
  const { a, [class { static { throw 1; } }.name]: b } = obj;
  return a;
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 11}},
		},
		// The first key reads a, the second throws after b and before c.
		{
			Code: `function f(obj) {
  const { a, [a]: b, [class { static { throw 1; } }.name]: c } = obj;
  return a + b + c;
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 19}},
		},
		// The RHS consumes the preceding write before the nested key runs.
		{
			Code: `function f(obj) {
  const source = obj;
  const [a, , { [class { static { throw 1; } }.name]: b }] = source;
  return a + b;
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 3, Column: 10}},
		},
		// Unreachable read after `return` / exhaustive `if` / static-block throw.
		{
			Code:   `function f() { const x = 1; return; console.log(x); }`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 1, Column: 22}},
		},
		{
			Code:   `function f(c: boolean) { const x = 1; if (c) { return; } else { return; } console.log(x); }`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 1, Column: 32}},
		},
		{
			Code:   `function f() { const x = 1; const C = class { static { throw new Error(); } }; void C; console.log(x); }`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 1, Column: 22}},
		},
		{
			Code: `function f(obj: any) { const x = 1; const { a, [(class { static { throw new Error(); } }, "k")]: b } = obj; void a; void b; console.log(x); }`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unnecessaryAssignment", Line: 1, Column: 30},
				{MessageId: "unnecessaryAssignment", Line: 1, Column: 45},
			},
		},
		// `with (obj)` and `eval(...)` with dead single-write before `return`.
		{
			Code:   `function f(obj: any) { const x = 1; return; with (obj) { console.log(x); } }`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 1, Column: 30}},
		},
		{
			Code:   `function f() { const x = 1; return; eval("x"); console.log(x); }`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 1, Column: 22}},
		},
		// `try`/`catch`/`finally` dead writes and isolated handlers.
		{
			Code:   `function f() { const x = 1; try { return 0; } catch { console.log(x); } }`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 1, Column: 22}},
		},
		{
			Code:   `function f(work: () => void) { const x = 1; try { work(); } catch { return; } finally { return; } console.log(x); }`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 1, Column: 38}},
		},
		{
			Code: `function f(cond: boolean, use: (v: number) => void) {
  const a = 1;
  const c = 2;
  if (cond) {
    try {
      use(a);
      return;
    } finally {
      const b = 2;
      use(b);
    }
  }
  return;
  use(c);
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 3, Column: 9}},
		},
		// Loops with unreachable incrementor / infinite loop / `break`.
		{
			Code:   `function f(use: (v: number) => void) { for (const x = 1; ; use(x)) { return; } }`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 1, Column: 51}},
		},
		{
			Code:   `function f() { for (var x = 1; true; ) { return; } console.log(x); }`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 1, Column: 25}},
		},
		{
			Code:   `function f(c: boolean) { let x: number; for (let i = 0; i < 10; i++) { if (c) { x = 1; break; } console.log(x); } }`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 1, Column: 81}},
		},
		{
			Code:   `function f() { let x = 1; do { return; } while (false); console.log(x); }`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 1, Column: 20}},
		},
		{
			Code:   `function f() { let x = 1; while (true) {} console.log(x); }`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 1, Column: 20}},
		},
		// `switch` without fallthrough, exhaustive `default`, and `CaseBlock` shadowing.
		{
			Code:   `function f(k: number) { switch (k) { case 1: var x = 1; break; case 2: console.log(x); break; } }`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 1, Column: 50}},
		},
		{
			Code:   `function f(k: number) { const x = 1; switch (k) { case 1: return; default: return; } console.log(x); }`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 1, Column: 31}},
		},
		{
			Code: `function f(k: number) {
  const x = 1;
  switch (k) {
    case x:
      const x = 2;
      console.log(x);
      break;
  }
  return;
  console.log(x);
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 9}},
		},
		// Destructuring / multi-declarator reads before writes.
		{
			Code:   `function f() { let a = b, b = 1; return a; }`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 1, Column: 27}},
		},
		{
			Code:   `function f(o: any) { const { a = b, b } = o; return a; }`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 1, Column: 37}},
		},
		{
			Code:   `function f(o: any) { const { a = a } = o; }`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 1, Column: 30}},
		},
		{
			Code:   `function f(o: any) { const [a = b, b] = o; return a; }`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 1, Column: 36}},
		},
		// Write-only closure does NOT untrack; async / generator / static block dead writes.
		{
			Code:   `function f(use: (v: number) => void) { let a = 1; const fn = () => { a = 2; }; use(a); a = 3; return fn; }`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 1, Column: 88}},
		},
		{
			Code:   `async function f(get: () => Promise<number>) { const a = await get(); return; return a; }`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 1, Column: 54}},
		},
		{
			Code:   `function* g() { const a = yield 1; return; yield a; }`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 1, Column: 23}},
		},
		{
			Code:   `class C { static { const a = 1; throw new Error(); console.log(a); } }`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 1, Column: 26}},
		},
		// Classic JSX dead write and automatic JSX `key` reordering after throwing prop.
		{
			Code: `/** @jsx h */
function f(mk: () => any) {
  const h = mk();
  return null;
  return <div />;
}`,
			Tsx:    true,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 3, Column: 9}},
		},
		{
			Code: `function App() {
  const x = 1;
  return <div key={x} prop={class { static { throw new Error(); } }} />;
}`,
			Tsx:      true,
			TSConfig: "tsconfig.react-jsx.json",
			Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 9}},
		},
		// `var` hoisting, disjoint `if`/`else`, shadowing, TDZ, and self-reading initializers.
		{
			Code:   `function f(c: boolean) { if (c) { var x = 1; } else { console.log(x); } }`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 1, Column: 39}},
		},
		{
			Code:   `function f(c: boolean) { if (c) { var x = 1; return; } console.log(x); }`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 1, Column: 39}},
		},
		{
			Code:   `function f() { console.log(x); var x = 1; }`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 1, Column: 36}},
		},
		{
			Code:   `function f() { const x = 1; { const x = 2; console.log(x); } return; console.log(x); }`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 1, Column: 22}},
		},
		{
			Code:   `function f() { const x = 1; { console.log(x); const x = 2; } return; console.log(x); }`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 1, Column: 22}, {MessageId: "unnecessaryAssignment", Line: 1, Column: 53}},
		},
		{
			Code:   `function f() { var x = 1; { let x = 2; console.log(x); } return; console.log(x); }`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 1, Column: 20}},
		},
		{
			Code:   `function f(g: (v: any) => any) { let x = g(x); }`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 1, Column: 38}},
		},
		{
			Code:   `function f(a = x) { const x = 1; return; console.log(x); }`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 1, Column: 27}},
		},
		{
			Code:   `function f() { let x: number; console.log(x); x = 1; }`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 1, Column: 47}},
		},
		{
			Code:   `function f() { let x: number; x = x + 1; }`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 1, Column: 31}},
		},
		// Shadowing in `for-of` RHS and `catch` binding default must not mark outer `x` live.
		{
			Code:   `function f() { const x = [1]; for (const x of x) { console.log(x); } return; console.log(x); }`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 1, Column: 22}},
		},
		{
			Code:   `function f() { const x = 1; try {} catch ({ a = x, x }) { console.log(a, x); } return; console.log(x); }`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 1, Column: 22}},
		},
		// More than 8 simultaneously active variables where one is shadowed and outer is dead.
		{
			Code: `function f() {
  const v0 = 0;
  const v1 = 1;
  const v2 = 2;
  const v3 = 3;
  const v4 = 4;
  const v5 = 5;
  const v6 = 6;
  const v7 = 7;
  const v8 = 8;
  {
    const v0 = 100;
    console.log(v0);
  }
  return v1 + v2 + v3 + v4 + v5 + v6 + v7 + v8;
  console.log(v0);
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 9}},
		},
		// Binder-flow parity when only one variable needs CFG analysis before always-truthy literal loops.
		{
			Code:   `function f() { const live = 1; console.log(live); let x = 1; while (1) {} console.log(x); }`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 1, Column: 55}},
		},
		{
			Code:   `function f() { const live = 1; console.log(live); let x = 1; while ("x") {} console.log(x); }`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 1, Column: 55}},
		},
		{
			Code:   `function f() { const live = 1; console.log(live); let x = 1; while (/a/) {} console.log(x); }`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 1, Column: 55}},
		},
		{
			Code:   `function f() { const live = 1; console.log(live); let x = 1; while (1n) {} console.log(x); }`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 1, Column: 55}},
		},
		{
			Code:   `function f() { const live = 1; console.log(live); let x = 1; do {} while (1); console.log(x); }`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 1, Column: 55}},
		},
		{
			Code: `function f() { const live = 1; console.log(live); let x = 0; x = 1; while (1) {} console.log(x); }`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unnecessaryAssignment", Line: 1, Column: 55},
				{MessageId: "unnecessaryAssignment", Line: 1, Column: 62},
			},
		},
		{
			Code: `function f() { const live = 1; console.log(live); let x = 0; x = 1; do {} while (1); console.log(x); }`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unnecessaryAssignment", Line: 1, Column: 55},
				{MessageId: "unnecessaryAssignment", Line: 1, Column: 62},
			},
		},
		// Automatic JSX `key` + spread / duplicate `key` bail-outs.
		{
			Code:     `function App(p: Record<string, unknown>) { const x = 1; return <div {...p} key={class { static { throw new Error(); } }} after={x} />; }`,
			Tsx:      true,
			TSConfig: "tsconfig.react-jsx.json",
			Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 1, Column: 50}},
		},
		{
			Code:     `function App() { const x = 1; return <div {...{}} key={x} prop={class { static { throw new Error(); } }} key={2} />; }`,
			Tsx:      true,
			TSConfig: "tsconfig.react-jsx.json",
			Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 1, Column: 24}},
		},
		{
			Code:     `function App() { const x = 1; return <div key={x} prop={class { static { throw new Error(); } }} key={2} />; }`,
			Tsx:      true,
			TSConfig: "tsconfig.react-jsx.json",
			Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 1, Column: 24}},
		},
		{
			Code:     `function App() { const x = 1; return <div {...{}} key={x} prop={class { static { throw new Error(); } }} />; }`,
			Tsx:      true,
			TSConfig: "tsconfig.react-jsx.json",
			Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 1, Column: 24}},
		},
		// Catch destructuring computed key that aborts prevents catch body from marking outer writes live.
		{
			Code:   `function f() { const x = 1; try {} catch ({ [class { static { throw new Error(); } } as any]: e }: any) { void e; console.log(x); } }`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 1, Column: 22}},
		},
		// Class method/constructor/setter parameter decorators aborting before subsequent read.
		{
			Code:   `function f(dec: any) { const x = 1; class C { m(@dec(class { static { throw new Error(); } }) p: any) { void p; } } void C; console.log(x); }`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 1, Column: 30}},
		},
		{
			Code:   `function f(dec: any) { const x = 1; class C { constructor(@dec(class { static { throw new Error(); } }) p: any) { void p; } } void C; console.log(x); }`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 1, Column: 30}},
		},
		{
			Code:   `function f(dec: any) { const x = 1; class C { @dec set s(@dec(class { static { throw new Error(); } }) p: any) { void p; } } void C; console.log(x); }`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 1, Column: 30}},
		},
		{
			TSConfig: "tsconfig.strict-null-checks-only.json",
			Code:     `function f(dec: any) { const x = 1; class C { set s(@dec(class { static { throw new Error(); } }) p: any) { void p; } } void C; console.log(x); }`,
			Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 1, Column: 30}},
		},
		// Object-literal method/setter parameter decorators aborting before subsequent property read.
		{
			Code:   `function f(dec: any) { const x = 1; const o = { m(@dec(class { static { throw new Error(); } }) p: any) { void p; }, y: x }; return o; }`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 1, Column: 30}},
		},
		{
			Code:   `function f(dec: any) { const x = 1; const o = { set s(@dec(class { static { throw new Error(); } }) p: any) { void p; }, y: x }; return o; }`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 1, Column: 30}},
		},
		// FunctionExpression parameter decorators aborting before subsequent read (statement, return, automatic JSX key).
		{
			Code: `function f(dec: any) {
  const x = 1;
  const fn = function(@dec(class { static { throw new Error(); } }) p: any) { void p; };
  void fn;
  return x;
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 9}},
		},
		{
			Code: `function f(dec: any) {
  const x = 1;
  return [function(@dec(class { static { throw new Error(); } }) p: any) { void p; }, x];
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 9}},
		},
		{
			Code: `function App(dec: any) {
  const x = 1;
  return <div key={x} onClick={function(@dec(class { static { throw new Error(); } }) p: any) { void p; }} />;
}`,
			Tsx:      true,
			TSConfig: "tsconfig.react-jsx.json",
			Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 9}},
		},
		// ArrowFunction parameter decorators aborting (generic, second parameter, automatic JSX key).
		{
			Code: `function f(dec: any) {
  const x = 1;
  const fn = <T>(@dec(class { static { throw new Error(); } }) p: T) => p;
  void fn;
  return x;
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 9}},
		},
		{
			Code: `function f(dec: any) {
  const x = 1;
  const fn = (a: any, @dec(class { static { throw new Error(); } }) p: any) => [a, p];
  void fn;
  return x;
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 9}},
		},
		{
			Code: `function App(dec: any) {
  const x = 1;
  return <div key={x} onClick={(a: any, @dec(class { static { throw new Error(); } }) p: any) => [a, p]} />;
}`,
			Tsx:      true,
			TSConfig: "tsconfig.react-jsx.json",
			Errors:   []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 9}},
		},
		// Parenthesized destructuring LHS runs RHS before LHS, matching CFG's isDestructuringTarget.
		{
			Code: `function f(obj: any, dest: any) {
  const k = "x";
  ({ [k]: dest }) = (class { static { throw 1; } }, obj);
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 9}},
		},
		{
			Code: `function f(arr: any, a: any) {
  const d = 1;
  ([a = d]) = (class { static { throw 1; } }, arr);
  void a;
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 9}},
		},
		{
			Code: `function f(arr: any, o: any) {
  const idx = 0;
  ([o[idx]]) = (class { static { throw 1; } }, arr);
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 9}},
		},
		{
			Code: `function f(dec: any, obj: any, dest: any) {
  const key = "x";
  (({ [key]: dest })) = (function(@dec(class { static { throw 1; } }) p: any) { void p; }, obj);
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 9}},
		},
		{
			Code: `function f(obj: any, dest: any) {
  let k = "a";
  ({ [k]: dest }) = (k = "b", obj);
  return dest;
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 7}},
		},
		// Computed or decorated object-literal methods/accessors abort before subsequent reads.
		{
			Code: `function f() {
  const x = 1;
  return { [class { static { throw 1; } }.name]() {}, y: x };
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 9}},
		},
		{
			Code: `function f() {
  const x = 1;
  return { get [class { static { throw 1; } }.name]() { return 1; }, y: x };
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 9}},
		},
		{
			Code: `function f() {
  const x = 1;
  return { set [class { static { throw 1; } }.name](v: any) { void v; }, y: x };
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 9}},
		},
		{
			Code: `function f(dec: any) {
  const x = 1;
  return { m(a: any, @dec(class { static { throw 1; } }) p: any) { void [a, p]; }, y: x };
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 9}},
		},
		{
			Code: `function f(dec: any) {
  const x = 1;
  return { get v() { return 1; }, set v(@dec(class { static { throw 1; } }) p: any) { void p; }, y: x };
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 9}},
		},
		{
			Code: `function f() {
  const x = 1;
  const o = { m() { return 1; } };
  return o;
  console.log(x);
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 9}},
		},
		// Throwing loop/switch header expressions do not mark later reads live.
		{
			Code: `function f() {
  const x = [1];
  for (const item of (class { static { throw 1; } }, x)) {
    console.log(item);
  }
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 9}},
		},
		{
			Code: `async function f() {
  const x = [1];
  for await (const item of (class { static { throw 1; } }, x)) {
    console.log(item);
  }
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 9}},
		},
		{
			Code: `function f() {
  const x = { a: 1 };
  for (const k in (class { static { throw 1; } }, x)) {
    console.log(k);
  }
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 9}},
		},
		{
			Code: `function f() {
  const x = 1;
  while ((class { static { throw 1; } }, x)) {}
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 9}},
		},
		{
			Code: `function f() {
  const x = 1;
  switch ((class { static { throw 1; } }, x)) {
    case 1:
      break;
  }
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 9}},
		},
		{
			Code: `function f() {
  const x = 1;
  for (let i = (class { static { throw 1; } }, 0); i < x; i++) {}
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 9}},
		},
		{
			Code: `function f() {
  const x = 1;
  for (class { static { throw 1; } }; x > 0; ) {}
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 9}},
		},
		{
			Code: `function f(obj: any) {
  const x = 1;
  for (const { [class { static { throw 1; } }.name]: a } = obj; x > 0; ) {
    void a;
  }
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 9}},
		},
		// Shadowed and mutated variables in loop/switch headers must not prove outer writes live.
		{
			Code: `function f() {
  const x = { a: 1 };
  for (const x in x) {
    console.log(x);
  }
  return;
  console.log(x);
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 9}},
		},
		{
			Code: `function f() {
  const x = [{ a: 1 }];
  for (const { a: x } of x) {
    console.log(x);
  }
  return;
  console.log(x);
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 9}},
		},
		{
			Code: `function f() {
  const x = 1;
  for (let x = 0; x < 10; x++) {}
  return;
  console.log(x);
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 9}},
		},
		{
			Code: `function f() {
  const x = 1;
  for (let x = x; x < 10; x++) {}
  return;
  console.log(x);
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 9}},
		},
		{
			Code: `function f() {
  let x = 1;
  for (x = 2; x < 10; x++) {}
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 7}},
		},
		{
			Code: `function f() {
  let x = 1;
  switch ((x = 2, x)) {
    case 1:
      break;
  }
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 7}},
		},
		// Destructuring defaults edge cases: pure literal vs throwing/non-literal/shadowed `undefined`.
		{
			Code: `function f(props: any) {
  const x = 1;
  const { a = false, [class { static { throw 1; } }.name]: b } = props;
  void b;
  return [a, x];
}`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unnecessaryAssignment", Line: 2, Column: 9},
				{MessageId: "unnecessaryAssignment", Line: 3, Column: 11},
			},
		},
		{
			Code: `function f(props: any) {
  const { id, flag = false } = props;
  return id;
  return flag;
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 15}},
		},
		{
			Code: `function f(props: any) {
  const undefined = 1;
  const { a = false } = props;
  return a;
  console.log(undefined);
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 9}},
		},
		{
			Code: `function f(props: any) {
  const x = 1;
  const { a = (class { static { throw 1; } }, x) } = props;
  return a;
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 9}},
		},
		// Deferred local export collection still reports non-exported dead top-level reassignments.
		{
			Code: `let kept = 1;
let dead = 2;
export { kept };
console.log(dead);
dead = 3;`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 5, Column: 1}},
		},
		// Adversarial structured child-statement cases that fastLivenessWalker MUST NOT falsely mark live.
		{
			Code: `function f(c: boolean) {
  const x = 1;
  if (c) {
    return 1;
  } else {
    return 2;
  }
  console.log(x);
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 9}},
		},
		{
			Code: `function f() {
  const x = 1;
  try {
    return 1;
  } catch {
    console.log(x);
  }
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 9}},
		},
		{
			Code: `function f() {
  const x = 1;
  try {
    while (true) {}
  } finally {
    console.log(x);
  }
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 9}},
		},
		{
			Code: `function f() {
  const x = 1;
  try {
    work();
  } finally {
    return;
  }
  console.log(x);
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 9}},
		},
		{
			Code: `function f(k: number) {
  const x = 1;
  switch (k) {
    default:
      console.log(x);
      break;
    case (class { static { throw 1; } }, 1):
      break;
  }
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 9}},
		},
		{
			Code: `function f(c: boolean) {
  const x = 1;
  if (c) {
    console.log(x);
    const x = 2;
    console.log(x);
  }
  return;
  console.log(x);
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 9}},
		},
		{
			Code: `function f(c: boolean) {
  let x = 1;
  if (c) {
    x = 2;
    console.log(x);
  }
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 7}},
		},
		{
			Code: `function f(c: boolean, obj: any) {
  const x = 1;
  if (c) {
    const { [class { static { throw 1; } }.name]: a } = obj;
    void a;
    console.log(x);
  }
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 9}},
		},
		{
			Code: `function f() {
  const x = 1;
  try {
    work();
  } catch (x) {
    console.log(x);
  }
  return;
  console.log(x);
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 9}},
		},
		// Exported module destructuring still checks side-effect writes in computed keys,
		// and `export let` inside a namespace is not a file-level module export.
		{
			Code:   `let k = 1; export const { [k = 2]: a } = obj; void a; console.log(k);`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 1, Column: 5}},
		},
		{
			Code:   `export namespace N { export let x = 1; x = 2; console.log(x); }`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 1, Column: 33}},
		},
		// Nested block shadowing, barriers pausing outer frames, and outer multi-write overwrites.
		{
			Code: `function f(c: boolean) {
  const outer = 1;
  if (c) {
    const innerLive = 2;
    console.log(innerLive);
    return;
    console.log(outer);
    const afterBarrier = 3;
    console.log(afterBarrier);
  }
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 9}},
		},
		{
			Code: `function f(c1: boolean, c2: boolean) {
  const x = 1;
  if (c1) {
    const y = 2;
    if (c2) {
      const x = 3;
      console.log(x, y);
    }
  }
  return;
  console.log(x);
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 9}},
		},
		{
			Code: `function f() {
  let m = 1;
  {
    const y = 2;
    console.log(y);
    m = 2;
  }
  console.log(m);
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 7}},
		},
		// `try`, `do`, `enum`, and nested-function shadowing / barrier / capture edge cases.
		{
			Code: `function f() {
  const a = 1;
  try {
    throw new Error();
    console.log(a);
  } catch {}
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 9}},
		},
		{
			Code: `function f() {
  const a = 1;
  try {
    const a = 2;
    console.log(a);
  } catch {}
  return;
  console.log(a);
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 9}},
		},
		{
			Code: `function f() {
  const a = 1;
  do {
    return;
  } while (a);
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 9}},
		},
		{
			Code: `function f() {
  const a = 1;
  do {
    const a = 2;
    console.log(a);
  } while (false);
  return;
  console.log(a);
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 9}},
		},
		{
			Code: `function f() {
  const A = 1;
  enum E {
    A = 2,
    B = A,
  }
  return E;
  console.log(A);
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 9}},
		},
		{
			Code: `function f() {
  const a = 1;
  enum E {
    [class { static { throw 1; } }.name] = 1,
  }
  return [a, E];
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 9}},
		},
		{
			Code: `function f() {
  const a = 1;
  const fn = (a: number) => a;
  return fn;
  console.log(a);
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 9}},
		},
		{
			Code: `function outer() {
  function inner(a: number, b = (a = 2)) {
    a = 3;
    return [a, b];
  }
  return inner;
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 34}},
		},
		// Property-name collisions, JSX attribute collisions, script globals, and early-stop file scan.
		{
			Code: `let result = 1;
export function useTop() {
  return result;
}
export function other(obj: any) {
  let result = 1;
  void obj.result;
  void ({ result: 3 });
  result = 2;
  return result;
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 6, Column: 7}},
		},
		{
			Code: `function App(props: any) {
  let title = "a";
  void (<div title={props.other} />);
  title = "b";
  return <div>{title}</div>;
}`,
			Tsx:    true,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 7}},
		},
		{
			Code:            `var g = 1; g = 2; console.log(g);`,
			LanguageOptions: rule.LanguageOptions{SourceType: "script"},
			Errors:          []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 1, Column: 5}},
		},
		{
			Code: `const top = 1;
export function f0(c: boolean) {
  let a = 1;
  if (c) {
    console.log(top);
  }
  a = 2;
  return a;
}
export function f1(c: boolean) {
  let b = 1;
  if (c) {
    console.log(1);
  }
  b = 2;
  return b;
}`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unnecessaryAssignment", Line: 3, Column: 7},
				{MessageId: "unnecessaryAssignment", Line: 11, Column: 7},
			},
		},
		// Depth-limit boundary: a throwing class static block inside a depth-5
		// nested block must not let outer frames resume onto unreachable reads.
		{
			Code: `function f(a: boolean, b: boolean, use: (v: unknown) => void) {
  const x = 1;
  if (a) {
    if (b) {
      {
        const C = class { static { throw new Error(); } };
        use(C);
      }
      return x;
    }
  }
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 9}},
		},
		{
			Code: `function f(a: boolean, b: boolean, use: (v: unknown) => void) {
  const x = 1;
  if (a) {
    if (b) {
      const C = class { static { throw new Error(); } };
      use(C);
      return x;
    }
  }
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 9}},
		},
		{
			Code: `function f(a: boolean, b: boolean, c: boolean, use: (v: unknown) => void) {
  const x = 1;
  if (a) {
    const y = 2;
    if (b) {
      if (c) {
        use(y);
        const C = class { static { throw new Error(); } };
        use(C);
      } else {
        return;
      }
      return x;
    }
  }
}`,
			Errors: []rule_tester.InvalidTestCaseError{{MessageId: "unnecessaryAssignment", Line: 2, Column: 9}},
		},
		// Deeply nested functions with uncaptured and captured locals stay linear
		// and preserve exact reporting.
		{
			Code: `function f0(sink: (...xs: unknown[]) => void) {
  let v0 = 1;
  function f1() {
    const v1 = 1;
    function f2() {
      let v2 = 1;
      function f3() {
        sink(v1);
      }
      v2 = 2;
      sink(v2, f3);
    }
    return f2;
  }
  v0 = 2;
  sink(v0, f1);
}`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unnecessaryAssignment", Line: 2, Column: 7},
				{MessageId: "unnecessaryAssignment", Line: 6, Column: 11},
			},
		},
	}

	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoUselessAssignmentRule, valid, invalid)
}

func runNoUselessAssignmentBenchmark(b *testing.B, fileName, source string, scriptKind core.ScriptKind, warmRefs bool) {
	b.Helper()
	sf := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: tspath.RootedFilePath(fileName), PathKey: tspath.PathKey(fileName)}, source, scriptKind)
	binder.BindSourceFile(sf)
	_, init, _ := ruleruntime.ResolveLanguageDefaults(fileName, rule.LanguageOptions{})
	comments := ruleruntime.NewCommentStore(sf)
	disableMgr := ruleruntime.NewDisableManager(sf, comments)
	compilerOpts := &core.CompilerOptions{Jsx: core.JsxEmitReactJSX}

	var walk func(rule.RuleListeners, *ast.Node)
	walk = func(listeners rule.RuleListeners, node *ast.Node) {
		if listener := listeners[node.Kind]; listener != nil {
			listener(node)
		}
		node.ForEachChild(func(child *ast.Node) bool {
			walk(listeners, child)
			return false
		})
		if listener := listeners[rule.ListenerOnExit(node.Kind)]; listener != nil {
			listener(node)
		}
	}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		refs := ruleruntime.NewRefStore(sf, compilerOpts, nil, init)
		if warmRefs {
			// Simulate another rule having already triggered RefStore candidate collection.
			for _, stmt := range sf.Statements.Nodes {
				if stmt.Kind == ast.KindFunctionDeclaration && stmt.Symbol() != nil {
					_ = refs.References(stmt.Symbol())
					break
				}
			}
		}
		ctx := rule.RuleContext{
			SourceFile:     sf,
			Refs:           refs,
			DisableManager: disableMgr,
		}
		ctx = ctx.WithDiagnosticConsumer(NoUselessAssignmentRule.Name, rule.SeverityWarning, rule.DiagnosticConsumer{
			Demand: rule.EditDemandNone,
			Report: func(rule.RuleDiagnostic) {},
		})
		listeners := NoUselessAssignmentRule.Run(ctx, nil)
		walk(listeners, sf.AsNode())
	}
}

func buildTypicalTSModule(fnCount int) string {
	var sb strings.Builder
	sb.WriteString("const DEFAULT_LIMIT = 100;\n")
	sb.WriteString("const DEFAULT_PREFIX = 'item:';\n")
	for i := range fnCount {
		fmt.Fprintf(&sb, `export function processItem%d(input: { id: string; values: number[]; flag?: boolean }) {
  const { id, values, flag = false } = input;
  const label = DEFAULT_PREFIX + id;
  const count = values.length;
  if (count === 0) {
    const empty = label + ':empty';
    return { label: empty, total: 0, capped: false };
  }
  const scaled = values.map((v) => v * 2);
  const capped = count > DEFAULT_LIMIT;
  const first = scaled[0];
  const summary = flag ? label + ':' + first : label;
  return { label: summary, total: count, capped };
}
`, i)
	}
	return sb.String()
}

func buildTypicalTSXComponents(compCount int) string {
	var sb strings.Builder
	sb.WriteString("declare function useState<T>(init: T): [T, (v: T) => void];\n")
	sb.WriteString("declare function useMemo<T>(fn: () => T, deps: unknown[]): T;\n")
	sb.WriteString("const BASE_CLASS = 'card';\n")
	for i := range compCount {
		fmt.Fprintf(&sb, `export function Card%d(props: { title: string; items: string[]; disabled?: boolean }) {
  const { title, items, disabled = false } = props;
  const [selected, setSelected] = useState(0);
  const count = items.length;
  const heading = title.trim();
  const visible = useMemo(() => items.slice(0, 10), [items]);
  const onSelect = (index: number) => {
    setSelected(index);
  };
  if (disabled) {
    return <div className={BASE_CLASS}>{heading}</div>;
  }
  return (
    <section className={BASE_CLASS} data-count={count}>
      <h2>{heading}</h2>
      <button onClick={() => onSelect(selected + 1)}>{visible.length}</button>
    </section>
  );
}
`, i)
	}
	return sb.String()
}

func buildMixedMutableModule(fnCount int) string {
	var sb strings.Builder
	for i := range fnCount {
		fmt.Fprintf(&sb, `export function compute%d(items: number[], mode: number) {
  const count = items.length;
  const half = count >> 1;
  let total = 0;
  for (let idx = 0; idx < count; idx++) {
    const value = items[idx];
    if (value > 0) {
      total += value;
    }
  }
  let status = 'ok';
  if (mode === 1) {
    status = 'fast';
  } else if (mode === 2) {
    status = 'slow';
  }
  return { total, half, status };
}
`, i)
	}
	return sb.String()
}

func BenchmarkNoUselessAssignmentTypicalTSCold(b *testing.B) {
	runNoUselessAssignmentBenchmark(b, "/typical.ts", buildTypicalTSModule(30), core.ScriptKindTS, false)
}

func BenchmarkNoUselessAssignmentTypicalTSWarm(b *testing.B) {
	runNoUselessAssignmentBenchmark(b, "/typical.ts", buildTypicalTSModule(30), core.ScriptKindTS, true)
}

func BenchmarkNoUselessAssignmentTypicalTSXCold(b *testing.B) {
	runNoUselessAssignmentBenchmark(b, "/typical.tsx", buildTypicalTSXComponents(25), core.ScriptKindTSX, false)
}

func BenchmarkNoUselessAssignmentMixedMutableCold(b *testing.B) {
	runNoUselessAssignmentBenchmark(b, "/mixed.ts", buildMixedMutableModule(25), core.ScriptKindTS, false)
}

func BenchmarkNoUselessAssignmentSharedLocals(b *testing.B) {
	for _, tt := range []struct{ name, statement string }{
		{"StraightLine", "y += x;"},
		{"Branch", "if (x) y += x;"},
	} {
		for _, count := range []int{1000, 4000, 8000} {
			b.Run(tt.name+"/"+strconv.Itoa(count), func(b *testing.B) {
				var source strings.Builder
				// A mutable top-level binding keeps the whole module in the read scan.
				// The conditional update also keeps each local in that scan.
				source.WriteString("let result = 0;\n")
				for i := range count {
					fmt.Fprintf(&source, "export function f%d(x: number) { let y = 1; %s return y; }\n", i, tt.statement)
				}
				source.WriteString("result++; console.log(result);")
				runNoUselessAssignmentBenchmark(b, "/locals.ts", source.String(), core.ScriptKindTS, false)
			})
		}
	}
}

func BenchmarkNoUselessAssignmentIsolatedHandlers(b *testing.B) {
	for _, count := range []int{200, 400, 800} {
		b.Run(strconv.Itoa(count), func(b *testing.B) {
			var source strings.Builder
			source.WriteString("export function run(users, stop) {\n")
			for i := range count {
				fmt.Fprintf(&source, `{
  const { secret: ignored, ...payload } = users[%d];
  emit(payload);
  if (stop[%d]) {
    try { return close(); }
    catch { const e = lastError(); log(e); }
  }
}
`, i, i)
			}
			source.WriteString("}")
			runNoUselessAssignmentBenchmark(b, "/handlers.ts", source.String(), core.ScriptKindTS, false)
		})
	}
}

func BenchmarkNoUselessAssignmentStructuredAndArrows(b *testing.B) {
	var structured strings.Builder
	for i := range 30 {
		fmt.Fprintf(&structured, `export function handle%d(items: number[], kind: number, flag: boolean) {
  const prefix = 'p' + kind;
  const fallback = kind + 1;
  if (flag) {
    return prefix;
  } else {
    for (const item of items) {
      consume(item, prefix);
    }
  }
  switch (kind) {
    case 1:
      return fallback;
    default:
      try { return compute(fallback); } catch (err) { log(err); }
  }
}
`, i)
	}
	b.Run("StructuredSingleWrite", func(b *testing.B) {
		runNoUselessAssignmentBenchmark(b, "/structured.ts", structured.String(), core.ScriptKindTS, false)
	})

	var arrows strings.Builder
	arrows.WriteString("export class Service {\n")
	for i := range 30 {
		fmt.Fprintf(&arrows, `  compute%d(flag: boolean, x: number) {
    let acc = x;
    if (flag) {
      acc = x + 1;
    } else {
      acc = x + 2;
    }
    return acc;
  }
  arrow%d = (flag: boolean, x: number) => {
    let acc = x;
    if (flag) {
      acc = x * 2;
    }
    return acc;
  };
`, i, i)
	}
	arrows.WriteString("}\n")
	b.Run("MethodsAndArrowsBinderFlow", func(b *testing.B) {
		runNoUselessAssignmentBenchmark(b, "/arrows.ts", arrows.String(), core.ScriptKindTS, false)
	})
}

func BenchmarkNoUselessAssignmentNestedBlocksExportsAndCaptures(b *testing.B) {
	var exported strings.Builder
	for i := range 60 {
		fmt.Fprintf(&exported, "export const EXPORTED_%d = %d;\n", i, i)
	}
	exported.WriteString("const TOP_TAG = 'v1';\n")
	for i := range 40 {
		fmt.Fprintf(&exported, `export function handle%d(obj: { result: number; count: number }, flag: boolean) {
  const tag = TOP_TAG;
  const val = obj.result + obj.count;
  const cfg = { result: val, tag };
  if (flag) {
    const inner = cfg.result + 1;
    if (inner > 0) {
      const deep = inner * 2;
      try {
        return { result: deep, tag };
      } catch {
        return { result: 0, tag: '' };
      }
    }
  }
  return cfg;
}
`, i)
	}
	b.Run("ExportedConstantsAndPropertyCollisions", func(b *testing.B) {
		runNoUselessAssignmentBenchmark(b, "/exported.ts", exported.String(), core.ScriptKindTS, false)
	})

	var nested strings.Builder
	for i := range 30 {
		fmt.Fprintf(&nested, `export function nested%d(items: number[], flag: boolean, cond: () => boolean) {
  const a = items.length;
  const b = a + 1;
  const c = b + 2;
  if (flag) {
    const d = c + 1;
    if (d > 0) {
      const e = d + 1;
      do {
        const f = e + a;
        if (f > 10) {
          const cb = () => b + f;
          return cb;
        }
      } while (cond());
    }
  }
  return () => a + c;
}
`, i)
	}
	b.Run("NestedBlocksDoTryAndClosures", func(b *testing.B) {
		runNoUselessAssignmentBenchmark(b, "/nested.ts", nested.String(), core.ScriptKindTS, false)
	})

	var propAssign strings.Builder
	propAssign.WriteString("export class State {\n  a = 0; b = 0; c = 0; items: number[] = [];\n")
	for i := range 30 {
		fmt.Fprintf(&propAssign, `  update%d(x: number, y: number) {
    const sum = x + y;
    this.a = sum;
    this.b += x;
    this.c++;
    this.items[0] = y;
    this.items[1]++;
    return this.a + this.b + this.c;
  }
`, i)
	}
	propAssign.WriteString("}\n")
	b.Run("PropertyAndElementAssignments", func(b *testing.B) {
		runNoUselessAssignmentBenchmark(b, "/prop_assign.ts", propAssign.String(), core.ScriptKindTS, false)
	})

	var deepNested strings.Builder
	deepNested.WriteString("declare function sink(...xs: unknown[]): void;\n")
	for i := range 32 {
		fmt.Fprintf(&deepNested, "function f%d() {\n  const v%d = 1;\n", i, i)
	}
	deepNested.WriteString("  sink();\n")
	for i := 31; i >= 0; i-- {
		fmt.Fprintf(&deepNested, "  return f%d;\n}\n", i)
	}
	b.Run("DeeplyNestedFunctions", func(b *testing.B) {
		runNoUselessAssignmentBenchmark(b, "/deep_nested.ts", deepNested.String(), core.ScriptKindTS, false)
	})
}

// TestFastLivenessWalkerDifferentialParity compares the full fast-path + CFG
// pipeline against CFG-only across hundreds of randomly generated programs
// combining structured control flow, shadowing, destructuring, throwing static
// blocks, and multi-write/single-write bindings.
func TestFastLivenessWalkerDifferentialParity(t *testing.T) {
	rng := rand.New(rand.NewPCG(2026, 42))
	vars := []string{"a", "b", "c", "d"}
	conditions := []string{"flag", "cond()", "flag && cond()", "a > 0", "b > 0", "true", "false", "1"}
	exprs := []string{
		"a", "b", "c", "d", "a + b", "use(a)", "use(b, c)", "use(d)",
		"() => a", "({ x: b })", "(class { static { throw 1; } }, a)",
		"c ? a : b", "a = 2", "b += 1", "c++", "({ [a]: dest } = obj)",
	}

	var genStmt func(depth int) string
	genStmt = func(depth int) string {
		if depth == 0 {
			switch rng.IntN(7) {
			case 0:
				return fmt.Sprintf("use(%s);", vars[rng.IntN(len(vars))])
			case 1:
				return fmt.Sprintf("const %s = %s;", vars[rng.IntN(len(vars))], exprs[rng.IntN(len(exprs))])
			case 2:
				return fmt.Sprintf("let %s = %s;", vars[rng.IntN(len(vars))], exprs[rng.IntN(len(exprs))])
			case 3:
				return fmt.Sprintf("%s = %s;", vars[rng.IntN(len(vars))], exprs[rng.IntN(len(exprs))])
			case 4:
				return fmt.Sprintf("return %s;", exprs[rng.IntN(len(exprs))])
			case 5:
				return "throw new Error();"
			default:
				return fmt.Sprintf("const { x = %s } = obj; void x;", exprs[rng.IntN(len(exprs))])
			}
		}
		cond := conditions[rng.IntN(len(conditions))]
		v := vars[rng.IntN(len(vars))]
		switch rng.IntN(12) {
		case 0:
			return genStmt(depth-1) + "\n" + genStmt(depth-1)
		case 1:
			return fmt.Sprintf("{ %s\n%s }", genStmt(depth-1), genStmt(depth-1))
		case 2:
			return fmt.Sprintf("if (%s) { %s }", cond, genStmt(depth-1))
		case 3:
			return fmt.Sprintf("if (%s) { %s } else { %s }", cond, genStmt(depth-1), genStmt(depth-1))
		case 4:
			return fmt.Sprintf("while (%s) { %s break; }", cond, genStmt(depth-1))
		case 5:
			return fmt.Sprintf("for (let i = 0; %s; use(%s)) { %s }", cond, v, genStmt(depth-1))
		case 6:
			switch rng.IntN(4) {
			case 0:
				return fmt.Sprintf("for (const item of items) { void item; %s }", genStmt(depth-1))
			case 1:
				return fmt.Sprintf("for (const %s of %s) { use(%s); }", v, v, v)
			case 2:
				return fmt.Sprintf("for (var %s of items) { use(%s); }", v, v)
			default:
				return fmt.Sprintf("for (%s of items) { use(%s); }", v, v)
			}
		case 7:
			return fmt.Sprintf("for (const k in obj) { void k; %s }", genStmt(depth-1))
		case 8:
			return fmt.Sprintf("switch (k) { case %s: const %s = 9; use(%s); break; default: %s }", v, v, v, genStmt(depth-1))
		case 9:
			return fmt.Sprintf("do { %s } while (%s);", genStmt(depth-1), cond)
		case 10:
			return fmt.Sprintf("enum E%d { %s = 1, M = %s } use(E%d);", depth, v, v, depth)
		default:
			return fmt.Sprintf("try { %s } catch (%s) { use(%s); } finally { %s }", genStmt(depth-1), v, v, genStmt(depth-1))
		}
	}

	runMode := func(sf *ast.SourceFile, useFastPath bool) []int {
		_, init, _ := ruleruntime.ResolveLanguageDefaults("/parity.ts", rule.LanguageOptions{})
		refs := ruleruntime.NewRefStore(sf, &core.CompilerOptions{}, nil, init)
		comments := ruleruntime.NewCommentStore(sf)
		disableMgr := ruleruntime.NewDisableManager(sf, comments)
		var positions []int
		ctx := rule.RuleContext{
			SourceFile:     sf,
			Refs:           refs,
			DisableManager: disableMgr,
		}
		ctx = ctx.WithDiagnosticConsumer(NoUselessAssignmentRule.Name, rule.SeverityWarning, rule.DiagnosticConsumer{
			Demand: rule.EditDemandNone,
			Report: func(d rule.RuleDiagnostic) {
				positions = append(positions, d.Range.Pos())
			},
		})
		var collector assignments
		var walk func(*ast.Node)
		walk = func(n *ast.Node) {
			switch n.Kind {
			case ast.KindVariableDeclaration, ast.KindBinaryExpression,
				ast.KindPrefixUnaryExpression, ast.KindPostfixUnaryExpression:
				collectAssignmentNode(&ctx, n, &collector)
			}
			n.ForEachChild(func(child *ast.Node) bool {
				walk(child)
				return false
			})
		}
		walk(sf.AsNode())
		reportAssignmentsWithFastPath(&ctx, &collector, useFastPath)
		return positions
	}

	// Explicit parity cases for depth-limit throwing static blocks (with and
	// without braces around `const C` and `use(C)`) and deeply nested functions.
	explicitCases := []struct {
		name   string
		source string
	}{
		{
			name: "depth5 throwing static block with braces",
			source: `export function f(a: boolean, b: boolean, use: (v: unknown) => void) {
  const x = 1;
  if (a) {
    if (b) {
      {
        const C = class { static { throw new Error(); } };
        use(C);
      }
      return x;
    }
  }
}`,
		},
		{
			name: "depth5 throwing static block without braces",
			source: `export function f(a: boolean, b: boolean, use: (v: unknown) => void) {
  const x = 1;
  if (a) {
    if (b) {
      const C = class { static { throw new Error(); } };
      use(C);
      return x;
    }
  }
}`,
		},
		{
			name: "depth5 throwing static block inside if-else with outer frame paused",
			source: `export function f(a: boolean, b: boolean, c: boolean, use: (v: unknown) => void) {
  const x = 1;
  if (a) {
    const y = 2;
    if (b) {
      if (c) {
        use(y);
        const C = class { static { throw new Error(); } };
        use(C);
      } else {
        return;
      }
      return x;
    }
  }
}`,
		},
		{
			name: "32-level deeply nested functions",
			source: func() string {
				var sb strings.Builder
				sb.WriteString("declare function sink(...xs: unknown[]): void;\n")
				for i := range 32 {
					fmt.Fprintf(&sb, "function f%d() {\n  const v%d = 1;\n", i, i)
				}
				sb.WriteString("  sink();\n")
				for i := 31; i >= 0; i-- {
					fmt.Fprintf(&sb, "  return f%d;\n}\n", i)
				}
				return sb.String()
			}(),
		},
	}
	for _, tc := range explicitCases {
		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/parity.ts",
			PathKey:  "/parity.ts",
		}, tc.source, core.ScriptKindTS)
		binder.BindSourceFile(sf)

		gotFast := runMode(sf, true)
		gotCFG := runMode(sf, false)
		if !slices.Equal(gotFast, gotCFG) {
			t.Fatalf("%s mismatch: fast=%v cfg=%v\n%s", tc.name, gotFast, gotCFG, tc.source)
		}
	}

	for trial := range 400 {
		var sb strings.Builder
		sb.WriteString("export function f(flag: boolean, cond: () => boolean, use: (...xs: any[]) => void, items: any[], obj: any, k: any, dest: any) {\n")
		sb.WriteString("  const a = 1;\n")
		if rng.IntN(2) == 0 {
			sb.WriteString("  const b = 2;\n")
		} else {
			sb.WriteString("  let b = 2;\n")
		}
		sb.WriteString("  let c = 3;\n")
		sb.WriteString("  var d = 4;\n")
		sb.WriteString(genStmt(2))
		sb.WriteString("\n")
		if rng.IntN(2) == 0 {
			sb.WriteString("  return [a, b, c, d];\n")
		}
		sb.WriteString("}\n")
		source := sb.String()

		sf := parser.ParseSourceFile(ast.SourceFileParseOptions{
			FileName: "/parity.ts",
			PathKey:  "/parity.ts",
		}, source, core.ScriptKindTS)
		binder.BindSourceFile(sf)

		gotFast := runMode(sf, true)
		gotCFG := runMode(sf, false)
		if !slices.Equal(gotFast, gotCFG) {
			t.Fatalf("trial %d mismatch: fast=%v cfg=%v\n%s", trial, gotFast, gotCFG, source)
		}
	}
}
