package no_useless_assignment

import (
	"fmt"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/binder"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule"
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
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&NoUselessAssignmentRule,
		[]rule_tester.ValidTestCase{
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

			// ---- A `for` incrementor inside a `try` block is laid out before
			// the body, so it is one of the throwable nodes the block forks on
			// even when the body always leaves the loop abruptly; the code after
			// the `catch` clause stays reachable and is analysed ----
			{
				Code: `function f() { try { for (var i = 0;; i++) { break; } return 1; } catch (e) {} let x = 1; x = 2; return x; }`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "unnecessaryAssignment", Line: 1, Column: 84, EndLine: 1, EndColumn: 85},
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
			_, init, _ := rule.ResolveLanguageDefaults("/reporting.ts", rule.LanguageOptions{})
			comments := rule.NewCommentStore(sf)
			ctx := rule.RuleContext{
				SourceFile:     sf,
				Refs:           rule.NewRefStore(sf, &core.CompilerOptions{}, nil, init),
				DisableManager: rule.NewDisableManager(sf, comments),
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
	valid := []rule_tester.ValidTestCase{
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
	}

	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoUselessAssignmentRule, valid, invalid)
}
