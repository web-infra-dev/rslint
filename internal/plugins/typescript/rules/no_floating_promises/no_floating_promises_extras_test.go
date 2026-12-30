package no_floating_promises

import (
	"slices"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/checker"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/testutil"
	"github.com/web-infra-dev/rslint/internal/testutil/embedfs"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func TestNoFloatingPromisesExtras(t *testing.T) {
	const decoratedField = `declare function wrap<T>(fn: (init: T) => T): (target: undefined, ctx: ClassFieldDecoratorContext) => T;

class C {
  @wrap((init) => {
    if (init) {
      const c = Object.assign(new C(), { run: init });
      c.run(() => {});
    }
    return init;
  })
  x!: Promise<void> | (() => void);
}
`
	const callbackOverloads = `declare function on(event: "sync", cb: () => void): void;
declare function on(event: "async", cb: () => void): Promise<void>;
`
	const thenableNumber = `interface Number { then(resolve: () => void, reject: () => void): void }
declare function register(cb: () => void): number;
`
	const overloads = `interface Shared {}
interface Left extends Shared {}
interface Right extends Shared {}
interface Result extends Left, Right, Promise<void> {}
declare function choose(x: number): void;
declare function choose(x: string): Result;
choose(1);
`
	const arrayUnion = `interface Array<T> {
  run<U extends T>(x: U): (string | number) extends T ? Promise<void> : void;
}
declare const items: string[] | number[];
`
	safeCallOpts := map[string]interface{}{
		"allowForKnownSafeCalls": []interface{}{
			map[string]interface{}{"from": "file", "name": []interface{}{"safeCall", "safeArrayCall"}, "path": "file.ts"},
		},
	}
	safePromiseOpts := map[string]interface{}{
		"allowForKnownSafePromises": []interface{}{
			map[string]interface{}{"from": "file", "name": []interface{}{"SafePromise"}},
		},
	}
	voidAwait := func(voidOut, awaitOut string) []rule_tester.InvalidTestCaseSuggestion {
		return []rule_tester.InvalidTestCaseSuggestion{
			{MessageId: "floatingFixVoid", Output: voidOut},
			{MessageId: "floatingFixAwait", Output: awaitOut},
		}
	}
	awaitOnly := func(awaitOut string) []rule_tester.InvalidTestCaseSuggestion {
		return []rule_tester.InvalidTestCaseSuggestion{
			{MessageId: "floatingFixAwait", Output: awaitOut},
		}
	}

	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoFloatingPromisesRule,
		[]rule_tester.ValidTestCase{
			// allowForKnownSafeCalls with floating, parenthesized, promise-array, non-floating, and handled calls.
			{
				Code: `
declare function safeCall(): Promise<void>;
declare function getSafeCall(): typeof safeCall;
declare function safeArrayCall(): Promise<void>[];
declare function syncCall(): void;
declare function unsafeCall(): Promise<void>;
safeCall();
(safeCall());
getSafeCall()();
safeArrayCall();
syncCall();
unsafeCall().catch(() => {});
`,
				FileName: "file.ts",
				Options:  safeCallOpts,
			},
			// ignoreVoid: true with parenthesized and nested void expressions.
			{
				Code: `
declare const promiseArray: Promise<number>[];
declare const cond: boolean;
(void Promise.resolve());
((void (Promise.resolve())));
(void promiseArray);
123, void Promise.resolve();
void Promise.resolve(), 123;
Promise.resolve().catch(() => {}) || void Promise.resolve();
cond ? Promise.resolve().catch(() => {}) : void Promise.resolve();
`,
				Options: map[string]interface{}{"ignoreVoid": true},
			},
			// Non-promise intrinsic types and non-promise arrays/tuples under checkThenables.
			{
				Code: `
declare function voidFn(): void;
declare function neverFn(): never;
declare const anyVal: any;
declare const maybeStr: string | undefined;
declare const anyArr: any[];
declare const nullableTuple: [null, undefined];
voidFn(); neverFn(); anyVal; undefined; null; maybeStr; anyArr; nullableTuple;
`,
				Options: map[string]interface{}{"checkThenables": true},
			},
			// allowForKnownSafePromises allows arrays of safe promises.
			{
				Code: `
class SafePromise<T> extends Promise<T> {}
declare const safeArr: SafePromise<number>[];
safeArr;
`,
				Options: safePromiseOpts,
			},
			// Generic constrained to void becomes void after getApparentType under checkThenables.
			{
				Code:    "const f = <T extends void>(x: T) => { x; };",
				Options: map[string]interface{}{"checkThenables": true},
			},
			// Generic Effect-style calls and unions returning non-Promise objects.
			{
				Code: `
interface Effect<A, E, R> { readonly _A: A; readonly _E: E; readonly _R: R; }
interface RuntimeFiber<A, E> { readonly _A: A; readonly _E: E; }
declare namespace Effect {
  function gen<A, E, R>(fn: () => Generator<Effect<any, E, R>, A, any>): Effect<A, E, R>;
  function tap<A, E, R, B>(self: Effect<A, E, R>, f: (a: A) => B): Effect<A, E, R>;
  function runFork<A, E>(self: Effect<A, E, never>): RuntimeFiber<A, E>;
  function maybe<A>(x: A): Effect<A, never, never> | undefined;
}
Effect.gen(function* () { return 1; });
Effect.tap(Effect.gen(function* () { return 1; }), (x) => x + 1);
Effect.runFork(Effect.gen(function* () { return 1; }));
Effect.maybe(42);
`,
			},
			{
				Code: `
interface Effect<A, E, R> { readonly _A: A; readonly _E: E; readonly _R: R; }
declare function makeEffect<A>(x: A): Effect<A, never, never>;
declare function getRecord<T>(x: T): { [k: string]: Function };
declare function getAnyRecord<T>(x: T): { [k: string]: any };
makeEffect(1);
getRecord(1);
getAnyRecord(1);
`,
				Options: map[string]interface{}{"checkThenables": true},
			},
			// Overloaded calls where all overloads or the selected overload are non-Promise.
			{
				Code: `
declare function on(event: 'data', cb: (x: string) => void): void;
declare function on(event: 'close', cb: () => void): number;
declare function dual(x: string): void;
declare function dual(x: number): Promise<void>;
on('data', () => {});
on('close', () => {});
dual('sync');
`,
			},
			// super(...) always evaluates to void, even inside a Promise subclass.
			{
				Code: `
class Base { constructor(public x: number) {} }
class Derived extends Base {
  constructor() {
    super(1);
  }
}
class MyPromise extends Promise<number> {
  constructor(executor: (resolve: (value: number) => void, reject: (reason?: unknown) => void) => void) {
    super(executor);
  }
}
`,
			},
			// this-returning method on a non-Promise class, constructors, optional chaining, and callable unions.
			{
				Code: `
class Chainable {
  chain(): this { return this; }
}
class Box<T> {
  constructor(public value: T) {}
}
declare const chainable: Chainable;
declare const maybeVoidFn: (() => void) | undefined;
declare const maybeObj: { run(): void; nested: { work(): number } } | undefined;
declare const unionCallable: (() => void) | (() => number);
chainable.chain();
new Box<number>(1);
new Map<string, number>();
new Date();
maybeVoidFn?.();
maybeObj?.run();
maybeObj?.nested.work();
unionCallable();
Symbol();
Symbol.for('k');
`,
				Options: map[string]interface{}{"checkThenables": true},
			},
			// Type predicates and assertion predicates without Boolean.then augmentation.
			{
				Code: `
declare function isPromise(x: unknown): x is Promise<void>;
declare function assertPromise(x: unknown): asserts x is Promise<void>;
declare const v: unknown;
isPromise(v);
assertPromise(v);
`,
				Options: map[string]interface{}{"checkThenables": true},
			},
			// Syntactic fast paths (primitives, unary, postfix, delete, typeof, binary, functions, object literals).
			{
				Code: `
declare let n: number;
declare const s: string;
declare const b: boolean;
declare const obj: { k?: number };
'use strict';
123;
1n;
true;
false;
null;
` + "`a${s}`;" + `
!b;
+n;
-n;
~n;
++n;
--n;
n++;
n--;
delete obj.k;
typeof n;
n === 1;
n < 2;
'k' in obj;
n + 1;
n - 1;
n * 2;
n | 1;
() => {};
(function () {});
({ a: 1 });
({ then(_a: () => void, _b: () => void) {} });
`,
			},
			{
				Code: `
declare let n: number;
declare const s: string;
declare const obj: { k?: number };
'hi';
123;
1n;
true;
null;
` + "`a${s}`;" + `
!s;
++n;
n--;
delete obj.k;
typeof n;
n === 1;
n + 1;
() => {};
(function () {});
`,
				Options: map[string]interface{}{"checkThenables": true},
			},
			// Overloaded and generic-class methods returning non-Promise interfaces.
			{
				Code: `
interface IDisposable { dispose(): void; }
class Emitter<T> {
  event(cb: (e: T) => void): IDisposable;
  event(cb: (e: T) => void, thisArg: unknown): IDisposable;
  event(_cb: (e: T) => void, _thisArg?: unknown): IDisposable {
    return { dispose() {} };
  }
}
declare const emitter: Emitter<number>;
emitter.event((x) => { void x; });
emitter.event((x) => { void x; }, null);
`,
			},
			// allowForKnownSafePromises still applies to generic/overloaded calls returning a safe Promise subtype.
			{
				Code: `
class SafePromise<T> extends Promise<T> {}
declare function makeSafe<T>(x: T): SafePromise<T>;
declare function makeSafeOrSync(x: string): void;
declare function makeSafeOrSync(x: number): SafePromise<number>;
makeSafe(1);
makeSafeOrSync(1);
`,
				Options: safePromiseOpts,
			},
			// Safe concrete Array / ReadonlyArray / Tuple returns (including 2-level nested entries).
			{
				Code: `
interface Effect<A, E, R> { readonly _A: A; readonly _E: E; readonly _R: R; }
declare function split(s: string, sep: string): string[];
declare function getReadonly(n: number): readonly number[];
declare function makePair(a: string, b: number): [string, number];
declare function getEntries(o: object): [string, number][];
declare function getEffects<A>(x: A): Effect<A, never, never>[];
declare function getEffectTuple<A>(x: A): [Effect<A, never, never>, string];
declare function getEmptyTuple(x: number): [];
split('a,b', ',');
getReadonly(1);
makePair('a', 1);
getEntries({});
getEffects(1);
getEffectTuple(1);
getEmptyTuple(1);
`,
				Options: map[string]interface{}{"checkThenables": true},
			},
			// Under checkThenables: false, generic classes/interfaces extending T extends object
			// (where declared base constraint is object, not Promise/Array) match upstream parity (no error).
			{
				Code: `
function wrapCtor<T extends object>(Base: new () => T) {
  class Sub extends Base {}
  return new Sub();
}
type Id<T> = T;
interface Wrap<T extends object> extends Id<T> {}
declare function makeWrap<T extends object>(x: T): Wrap<T>;
declare const PCtor: new () => Promise<number>;
declare const TCtor: new () => { then(a: () => void, b: () => void): void };
declare const ArrCtor: new () => Promise<number>[];
declare const p: Promise<number>;
wrapCtor(PCtor);
wrapCtor(TCtor);
wrapCtor(ArrCtor);
makeWrap(p);
`,
			},
		},
		[]rule_tester.InvalidTestCase{
			// allowForKnownSafeCalls still reports unsafe floating calls and chained calls on safe functions.
			{
				Code:     "declare function unsafeCall(): Promise<void>;\nunsafeCall();",
				FileName: "file.ts",
				Options:  safeCallOpts,
				Errors: []rule_tester.InvalidTestCaseError{{
					Line: 2, MessageId: "floatingVoid",
					Suggestions: voidAwait("declare function unsafeCall(): Promise<void>;\nvoid unsafeCall();", "declare function unsafeCall(): Promise<void>;\nawait unsafeCall();"),
				}},
			},
			{
				Code:     "declare function safeCall(): Promise<void>;\nsafeCall().catch(123 as any);",
				FileName: "file.ts",
				Options:  safeCallOpts,
				Errors: []rule_tester.InvalidTestCaseError{{
					Line: 2, MessageId: "floatingUselessRejectionHandlerVoid",
					Suggestions: voidAwait("declare function safeCall(): Promise<void>;\nvoid safeCall().catch(123 as any);", "declare function safeCall(): Promise<void>;\nawait safeCall().catch(123 as any);"),
				}},
			},
			// ignoreVoid: false with parenthesized and nested void expressions.
			{
				Code:    "(void Promise.resolve());",
				Options: map[string]interface{}{"ignoreVoid": false},
				Errors:  []rule_tester.InvalidTestCaseError{{Line: 1, MessageId: "floating", Suggestions: awaitOnly("(await Promise.resolve());")}},
			},
			{
				Code:    "declare const promiseArray: Promise<number>[];\n(void promiseArray);",
				Options: map[string]interface{}{"ignoreVoid": false},
				Errors:  []rule_tester.InvalidTestCaseError{{Line: 2, MessageId: "floatingPromiseArray"}},
			},
			{
				Code:    "123, void Promise.resolve();",
				Options: map[string]interface{}{"ignoreVoid": false},
				Errors:  []rule_tester.InvalidTestCaseError{{Line: 1, MessageId: "floating", Suggestions: awaitOnly("await (123, void Promise.resolve());")}},
			},
			{
				Code:    "Promise.resolve().catch(() => {}) || void Promise.resolve();",
				Options: map[string]interface{}{"ignoreVoid": false},
				Errors:  []rule_tester.InvalidTestCaseError{{Line: 1, MessageId: "floating", Suggestions: awaitOnly("await (Promise.resolve().catch(() => {}) || void Promise.resolve());")}},
			},
			// Awaited promise arrays, tuples with nullable promise elements, and constrained promise-array generics.
			{
				Code: `
async function test<A extends Promise<number>[]>(
  tupleWithNullablePromise: [string, Promise<number> | null],
  getPromiseArray: () => Promise<Promise<number>[]>,
  genericArr: A,
) {
  tupleWithNullablePromise;
  await getPromiseArray();
  genericArr;
}
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{Line: 7, MessageId: "floatingPromiseArrayVoid"},
					{Line: 8, MessageId: "floatingPromiseArrayVoid"},
					{Line: 9, MessageId: "floatingPromiseArrayVoid"},
				},
			},
			// Union containing void is not skipped by the intrinsic fast path.
			{
				Code: "declare const p: Promise<number> | void;\np;",
				Errors: []rule_tester.InvalidTestCaseError{{
					Line: 2, MessageId: "floatingVoid",
					Suggestions: voidAwait("declare const p: Promise<number> | void;\nvoid p;", "declare const p: Promise<number> | void;\nawait p;"),
				}},
			},
			// Generic constrained to Promise.
			{
				Code: "function f<T extends Promise<number>>(p: T) { p; }",
				Errors: []rule_tester.InvalidTestCaseError{{
					Line: 1, MessageId: "floatingVoid",
					Suggestions: voidAwait("function f<T extends Promise<number>>(p: T) { void p; }", "function f<T extends Promise<number>>(p: T) { await p; }"),
				}},
			},
			// Nullable thenable under checkThenables skips undefined and checks the thenable branch.
			{
				Code:    "interface T { then(a: () => void, b: () => void): T }\ndeclare const x: T | undefined;\nx;",
				Options: map[string]interface{}{"checkThenables": true},
				Errors: []rule_tester.InvalidTestCaseError{{
					Line: 3, MessageId: "floatingVoid",
					Suggestions: voidAwait("interface T { then(a: () => void, b: () => void): T }\ndeclare const x: T | undefined;\nvoid x;", "interface T { then(a: () => void, b: () => void): T }\ndeclare const x: T | undefined;\nawait x;"),
				}},
			},
			// allowForKnownSafePromises requires all union constituents to match, so SafePromise | undefined still reports.
			{
				Code:    "class SafePromise<T> extends Promise<T> {}\ndeclare const maybeSafe: SafePromise<number> | undefined;\nmaybeSafe;",
				Options: safePromiseOpts,
				Errors: []rule_tester.InvalidTestCaseError{{
					Line: 3, MessageId: "floatingVoid",
					Suggestions: voidAwait("class SafePromise<T> extends Promise<T> {}\ndeclare const maybeSafe: SafePromise<number> | undefined;\nvoid maybeSafe;", "class SafePromise<T> extends Promise<T> {}\ndeclare const maybeSafe: SafePromise<number> | undefined;\nawait maybeSafe;"),
				}},
			},
			// unknown under strictNullChecks: false is not skipped by nonPromiseTypeFlags and sees augmented Object.then.
			{
				Code:     "interface Object { then(a: () => void, b: () => void): void }\ndeclare const u: unknown;\nu;",
				TSConfig: "tsconfig.strict-with-null-checks-off.json",
				Options:  map[string]interface{}{"checkThenables": true},
				Errors: []rule_tester.InvalidTestCaseError{{
					Line: 3, MessageId: "floatingVoid",
					Suggestions: voidAwait("interface Object { then(a: () => void, b: () => void): void }\ndeclare const u: unknown;\nvoid u;", "interface Object { then(a: () => void, b: () => void): void }\ndeclare const u: unknown;\nawait u;"),
				}},
			},
			// Generic identity and Promise-returning Effect runner are not skipped.
			{
				Code: "declare function id<T>(x: T): T;\nid(Promise.resolve(1));",
				Errors: []rule_tester.InvalidTestCaseError{{
					Line: 2, MessageId: "floatingVoid",
					Suggestions: voidAwait("declare function id<T>(x: T): T;\nvoid id(Promise.resolve(1));", "declare function id<T>(x: T): T;\nawait id(Promise.resolve(1));"),
				}},
			},
			// The standard field decorator's initializer has a synthetic signature.
			{
				Code:     decoratedField,
				TSConfig: "tsconfig.strict-null-checks-only.json",
				Errors: []rule_tester.InvalidTestCaseError{{
					Line: 7, MessageId: "floatingVoid",
					Suggestions: voidAwait(
						strings.Replace(decoratedField, "c.run", "void c.run", 1),
						strings.Replace(decoratedField, "c.run", "await c.run", 1),
					),
				}},
			},
			// Overloaded call selecting a Promise-returning overload.
			{
				Code: callbackOverloads + `on("async", () => {});`,
				Errors: []rule_tester.InvalidTestCaseError{{
					Line: 3, MessageId: "floatingVoid",
					Suggestions: voidAwait(callbackOverloads+`void on("async", () => {});`, callbackOverloads+`await on("async", () => {});`),
				}},
			},
			{
				Code: "declare function dual(x: string): void;\ndeclare function dual(x: number): Promise<void>;\ndual(1);",
				Errors: []rule_tester.InvalidTestCaseError{{
					Line: 3, MessageId: "floatingVoid",
					Suggestions: voidAwait("declare function dual(x: string): void;\ndeclare function dual(x: number): Promise<void>;\nvoid dual(1);", "declare function dual(x: string): void;\ndeclare function dual(x: number): Promise<void>;\nawait dual(1);"),
				}},
			},
			// Only the string overload returns a Promise through its bases.
			{
				Code: overloads + "choose('task');",
				Errors: []rule_tester.InvalidTestCaseError{{
					Line: 8, MessageId: "floatingVoid",
					Suggestions: voidAwait(overloads+"void choose('task');", overloads+"await choose('task');"),
				}},
			},
			// super.asyncMethod() is not skipped like super().
			{
				Code: "class Base { async work(): Promise<void> {} }\nclass Sub extends Base { m() { super.work(); } }",
				Errors: []rule_tester.InvalidTestCaseError{{
					Line: 2, MessageId: "floatingVoid",
					Suggestions: voidAwait("class Base { async work(): Promise<void> {} }\nclass Sub extends Base { m() { void super.work(); } }", "class Base { async work(): Promise<void> {} }\nclass Sub extends Base { m() { await super.work(); } }"),
				}},
			},
			// this-returning methods on Promise subtypes and generic intersections with Promise.
			{
				Code: "interface PromiseChainable extends Promise<number> { chain(): this }\ndeclare const p: PromiseChainable;\np.chain();",
				Errors: []rule_tester.InvalidTestCaseError{{
					Line: 3, MessageId: "floatingVoid",
					Suggestions: voidAwait("interface PromiseChainable extends Promise<number> { chain(): this }\ndeclare const p: PromiseChainable;\nvoid p.chain();", "interface PromiseChainable extends Promise<number> { chain(): this }\ndeclare const p: PromiseChainable;\nawait p.chain();"),
				}},
			},
			{
				Code: "interface Chainable { chain(): this }\nfunction f<T extends Chainable & Promise<number>>(x: T) { x.chain(); }",
				Errors: []rule_tester.InvalidTestCaseError{{
					Line: 2, MessageId: "floatingVoid",
					Suggestions: voidAwait("interface Chainable { chain(): this }\nfunction f<T extends Chainable & Promise<number>>(x: T) { void x.chain(); }", "interface Chainable { chain(): this }\nfunction f<T extends Chainable & Promise<number>>(x: T) { await x.chain(); }"),
				}},
			},
			// Constructor calls returning Promise, Promise subclass, Promise array, mixin Promise, and thenable.
			{
				Code: "new Promise<void>(() => {});",
				Errors: []rule_tester.InvalidTestCaseError{{
					Line: 1, MessageId: "floatingVoid",
					Suggestions: voidAwait("void new Promise<void>(() => {});", "await new Promise<void>(() => {});"),
				}},
			},
			{
				Code: "class Derived<T> extends Promise<T> {}\nnew Derived<number>(() => {});",
				Errors: []rule_tester.InvalidTestCaseError{{
					Line: 2, MessageId: "floatingVoid",
					Suggestions: voidAwait("class Derived<T> extends Promise<T> {}\nvoid new Derived<number>(() => {});", "class Derived<T> extends Promise<T> {}\nawait new Derived<number>(() => {});"),
				}},
			},
			{
				Code:   "new Array(Promise.resolve(1));",
				Errors: []rule_tester.InvalidTestCaseError{{Line: 1, MessageId: "floatingPromiseArrayVoid"}},
			},
			{
				Code:    "class MyThenable { then(_a: () => void, _b: () => void) {} }\nnew MyThenable();",
				Options: map[string]interface{}{"checkThenables": true},
				Errors: []rule_tester.InvalidTestCaseError{{
					Line: 2, MessageId: "floatingVoid",
					Suggestions: voidAwait("class MyThenable { then(_a: () => void, _b: () => void) {} }\nvoid new MyThenable();", "class MyThenable { then(_a: () => void, _b: () => void) {} }\nawait new MyThenable();"),
				}},
			},
			{
				Code: "function mixin<T extends new (...args: any[]) => any>(Base: T) { return class extends Base { extra = 1; }; }\nconst SubPromise = mixin(Promise);\nnew SubPromise(() => {});",
				Errors: []rule_tester.InvalidTestCaseError{{
					Line: 3, MessageId: "floatingVoid",
					Suggestions: voidAwait("function mixin<T extends new (...args: any[]) => any>(Base: T) { return class extends Base { extra = 1; }; }\nconst SubPromise = mixin(Promise);\nvoid new SubPromise(() => {});", "function mixin<T extends new (...args: any[]) => any>(Base: T) { return class extends Base { extra = 1; }; }\nconst SubPromise = mixin(Promise);\nawait new SubPromise(() => {});"),
				}},
			},
			// Generic calls returning Array<T>, ReadonlyArray<T>, [T], and Readonly<T> of Promises.
			{
				Code: `
declare function makeArr<T>(x: T): T[];
declare function makeReadonlyArr<T>(x: T): readonly T[];
declare function makeTuple<T>(x: T): [T];
declare function makeMapped<T>(x: T): Readonly<T>;
makeArr(Promise.resolve(1));
makeReadonlyArr(Promise.resolve(1));
makeTuple(Promise.resolve(1));
makeMapped([Promise.resolve(1)]);
declare function array<T>(x: T): Array<T>;
declare function readonlyArray<T>(x: T): ReadonlyArray<T>;
array(Promise.resolve(1));
readonlyArray(Promise.resolve(1));
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{Line: 6, MessageId: "floatingPromiseArrayVoid"},
					{Line: 7, MessageId: "floatingPromiseArrayVoid"},
					{Line: 8, MessageId: "floatingPromiseArrayVoid"},
					{Line: 9, MessageId: "floatingPromiseArrayVoid"},
					{Line: 12, MessageId: "floatingPromiseArrayVoid"},
					{Line: 13, MessageId: "floatingPromiseArrayVoid"},
				},
			},
			// checkThenables: generic call returning anonymous thenable, generic Box<T> with then: T, static then class, and object literal.
			{
				Code:    "declare function makeThenable<T>(x: T): { then(a: () => void, b: () => void): T };\nmakeThenable(1);",
				Options: map[string]interface{}{"checkThenables": true},
				Errors: []rule_tester.InvalidTestCaseError{{
					Line: 2, MessageId: "floatingVoid",
					Suggestions: voidAwait("declare function makeThenable<T>(x: T): { then(a: () => void, b: () => void): T };\nvoid makeThenable(1);", "declare function makeThenable<T>(x: T): { then(a: () => void, b: () => void): T };\nawait makeThenable(1);"),
				}},
			},
			{
				Code:    "interface Box<T> { then: T }\ndeclare function box<T>(x: T): Box<T>;\nbox((_a: () => void, _b: () => void) => {});",
				Options: map[string]interface{}{"checkThenables": true},
				Errors: []rule_tester.InvalidTestCaseError{{
					Line: 3, MessageId: "floatingVoid",
					Suggestions: voidAwait("interface Box<T> { then: T }\ndeclare function box<T>(x: T): Box<T>;\nvoid box((_a: () => void, _b: () => void) => {});", "interface Box<T> { then: T }\ndeclare function box<T>(x: T): Box<T>;\nawait box((_a: () => void, _b: () => void) => {});"),
				}},
			},
			{
				Code:    "class StaticThen { static then(_a: () => void, _b: () => void) {} }\ndeclare function getStaticThen<T>(_x: T): typeof StaticThen;\ngetStaticThen(1);",
				Options: map[string]interface{}{"checkThenables": true},
				Errors: []rule_tester.InvalidTestCaseError{{
					Line: 3, MessageId: "floatingVoid",
					Suggestions: voidAwait("class StaticThen { static then(_a: () => void, _b: () => void) {} }\ndeclare function getStaticThen<T>(_x: T): typeof StaticThen;\nvoid getStaticThen(1);", "class StaticThen { static then(_a: () => void, _b: () => void) {} }\ndeclare function getStaticThen<T>(_x: T): typeof StaticThen;\nawait getStaticThen(1);"),
				}},
			},
			{
				Code:    "({ then(_a: () => void, _b: () => void) {} });",
				Options: map[string]interface{}{"checkThenables": true},
				Errors: []rule_tester.InvalidTestCaseError{{
					Line: 1, MessageId: "floatingVoid",
					Suggestions: voidAwait("void ({ then(_a: () => void, _b: () => void) {} });", "await ({ then(_a: () => void, _b: () => void) {} });"),
				}},
			},
			// Global primitive/Object/Function thenable augmentations under checkThenables: true.
			{
				Code:    thenableNumber + "register(() => {});",
				Options: map[string]any{"checkThenables": true},
				Errors: []rule_tester.InvalidTestCaseError{{
					Line: 3, MessageId: "floatingVoid",
					Suggestions: voidAwait(thenableNumber+"void register(() => {});", thenableNumber+"await register(() => {});"),
				}},
			},
			{
				Code:    "interface Number { then(a: () => void, b: () => void): void }\ndeclare let n: number;\ndeclare function getNum(): number;\n123;\nn++;\ngetNum();",
				Options: map[string]interface{}{"checkThenables": true},
				Errors: []rule_tester.InvalidTestCaseError{
					{
						Line: 4, MessageId: "floatingVoid",
						Suggestions: voidAwait("interface Number { then(a: () => void, b: () => void): void }\ndeclare let n: number;\ndeclare function getNum(): number;\nvoid 123;\nn++;\ngetNum();", "interface Number { then(a: () => void, b: () => void): void }\ndeclare let n: number;\ndeclare function getNum(): number;\nawait 123;\nn++;\ngetNum();"),
					},
					{
						Line: 5, MessageId: "floatingVoid",
						Suggestions: voidAwait("interface Number { then(a: () => void, b: () => void): void }\ndeclare let n: number;\ndeclare function getNum(): number;\n123;\nvoid n++;\ngetNum();", "interface Number { then(a: () => void, b: () => void): void }\ndeclare let n: number;\ndeclare function getNum(): number;\n123;\nawait n++;\ngetNum();"),
					},
					{
						Line: 6, MessageId: "floatingVoid",
						Suggestions: voidAwait("interface Number { then(a: () => void, b: () => void): void }\ndeclare let n: number;\ndeclare function getNum(): number;\n123;\nn++;\nvoid getNum();", "interface Number { then(a: () => void, b: () => void): void }\ndeclare let n: number;\ndeclare function getNum(): number;\n123;\nn++;\nawait getNum();"),
					},
				},
			},
			{
				Code:    "interface Boolean { then(a: () => void, b: () => void): void }\ndeclare function isFoo(x: unknown): x is string;\ndeclare const x: unknown;\n!x;\nx === 1;\nisFoo(x);",
				Options: map[string]interface{}{"checkThenables": true},
				Errors: []rule_tester.InvalidTestCaseError{
					{
						Line: 4, MessageId: "floatingVoid",
						Suggestions: voidAwait("interface Boolean { then(a: () => void, b: () => void): void }\ndeclare function isFoo(x: unknown): x is string;\ndeclare const x: unknown;\nvoid (!x);\nx === 1;\nisFoo(x);", "interface Boolean { then(a: () => void, b: () => void): void }\ndeclare function isFoo(x: unknown): x is string;\ndeclare const x: unknown;\nawait (!x);\nx === 1;\nisFoo(x);"),
					},
					{
						Line: 5, MessageId: "floatingVoid",
						Suggestions: voidAwait("interface Boolean { then(a: () => void, b: () => void): void }\ndeclare function isFoo(x: unknown): x is string;\ndeclare const x: unknown;\n!x;\nvoid (x === 1);\nisFoo(x);", "interface Boolean { then(a: () => void, b: () => void): void }\ndeclare function isFoo(x: unknown): x is string;\ndeclare const x: unknown;\n!x;\nawait (x === 1);\nisFoo(x);"),
					},
					{
						Line: 6, MessageId: "floatingVoid",
						Suggestions: voidAwait("interface Boolean { then(a: () => void, b: () => void): void }\ndeclare function isFoo(x: unknown): x is string;\ndeclare const x: unknown;\n!x;\nx === 1;\nvoid isFoo(x);", "interface Boolean { then(a: () => void, b: () => void): void }\ndeclare function isFoo(x: unknown): x is string;\ndeclare const x: unknown;\n!x;\nx === 1;\nawait isFoo(x);"),
					},
				},
			},
			{
				Code:    "interface String { then(a: () => void, b: () => void): void }\ndeclare function getStr(): string;\ndeclare const x: unknown;\n'hi';\ntypeof x;\ngetStr();",
				Options: map[string]interface{}{"checkThenables": true},
				Errors: []rule_tester.InvalidTestCaseError{
					{
						Line: 4, MessageId: "floatingVoid",
						Suggestions: voidAwait("interface String { then(a: () => void, b: () => void): void }\ndeclare function getStr(): string;\ndeclare const x: unknown;\nvoid 'hi';\ntypeof x;\ngetStr();", "interface String { then(a: () => void, b: () => void): void }\ndeclare function getStr(): string;\ndeclare const x: unknown;\nawait 'hi';\ntypeof x;\ngetStr();"),
					},
					{
						Line: 5, MessageId: "floatingVoid",
						Suggestions: voidAwait("interface String { then(a: () => void, b: () => void): void }\ndeclare function getStr(): string;\ndeclare const x: unknown;\n'hi';\nvoid (typeof x);\ngetStr();", "interface String { then(a: () => void, b: () => void): void }\ndeclare function getStr(): string;\ndeclare const x: unknown;\n'hi';\nawait (typeof x);\ngetStr();"),
					},
					{
						Line: 6, MessageId: "floatingVoid",
						Suggestions: voidAwait("interface String { then(a: () => void, b: () => void): void }\ndeclare function getStr(): string;\ndeclare const x: unknown;\n'hi';\ntypeof x;\nvoid getStr();", "interface String { then(a: () => void, b: () => void): void }\ndeclare function getStr(): string;\ndeclare const x: unknown;\n'hi';\ntypeof x;\nawait getStr();"),
					},
				},
			},
			{
				Code:    "interface BigInt { then(a: () => void, b: () => void): void }\ninterface Symbol { then(a: () => void, b: () => void): void }\n1n;\nSymbol();",
				Options: map[string]interface{}{"checkThenables": true},
				Errors: []rule_tester.InvalidTestCaseError{
					{
						Line: 3, MessageId: "floatingVoid",
						Suggestions: voidAwait("interface BigInt { then(a: () => void, b: () => void): void }\ninterface Symbol { then(a: () => void, b: () => void): void }\nvoid 1n;\nSymbol();", "interface BigInt { then(a: () => void, b: () => void): void }\ninterface Symbol { then(a: () => void, b: () => void): void }\nawait 1n;\nSymbol();"),
					},
					{
						Line: 4, MessageId: "floatingVoid",
						Suggestions: voidAwait("interface BigInt { then(a: () => void, b: () => void): void }\ninterface Symbol { then(a: () => void, b: () => void): void }\n1n;\nvoid Symbol();", "interface BigInt { then(a: () => void, b: () => void): void }\ninterface Symbol { then(a: () => void, b: () => void): void }\n1n;\nawait Symbol();"),
					},
				},
			},
			{
				Code:    "interface Function { then(a: () => void, b: () => void): void }\n(() => {});\n(function () {});",
				Options: map[string]interface{}{"checkThenables": true},
				Errors: []rule_tester.InvalidTestCaseError{
					{
						Line: 2, MessageId: "floatingVoid",
						Suggestions: voidAwait("interface Function { then(a: () => void, b: () => void): void }\nvoid (() => {});\n(function () {});", "interface Function { then(a: () => void, b: () => void): void }\nawait (() => {});\n(function () {});"),
					},
					{
						Line: 3, MessageId: "floatingVoid",
						Suggestions: voidAwait("interface Function { then(a: () => void, b: () => void): void }\n(() => {});\nvoid (function () {});", "interface Function { then(a: () => void, b: () => void): void }\n(() => {});\nawait (function () {});"),
					},
				},
			},
			{
				Code:    "interface Object { then(a: () => void, b: () => void): void }\ninterface Effect<A> { value: A }\ndeclare function getObj(): object;\ndeclare function makeEffect<A>(x: A): Effect<A>;\ngetObj();\nmakeEffect(1);\n({});",
				Options: map[string]interface{}{"checkThenables": true},
				Errors: []rule_tester.InvalidTestCaseError{
					{
						Line: 5, MessageId: "floatingVoid",
						Suggestions: voidAwait("interface Object { then(a: () => void, b: () => void): void }\ninterface Effect<A> { value: A }\ndeclare function getObj(): object;\ndeclare function makeEffect<A>(x: A): Effect<A>;\nvoid getObj();\nmakeEffect(1);\n({});", "interface Object { then(a: () => void, b: () => void): void }\ninterface Effect<A> { value: A }\ndeclare function getObj(): object;\ndeclare function makeEffect<A>(x: A): Effect<A>;\nawait getObj();\nmakeEffect(1);\n({});"),
					},
					{
						Line: 6, MessageId: "floatingVoid",
						Suggestions: voidAwait("interface Object { then(a: () => void, b: () => void): void }\ninterface Effect<A> { value: A }\ndeclare function getObj(): object;\ndeclare function makeEffect<A>(x: A): Effect<A>;\ngetObj();\nvoid makeEffect(1);\n({});", "interface Object { then(a: () => void, b: () => void): void }\ninterface Effect<A> { value: A }\ndeclare function getObj(): object;\ndeclare function makeEffect<A>(x: A): Effect<A>;\ngetObj();\nawait makeEffect(1);\n({});"),
					},
					{
						Line: 7, MessageId: "floatingVoid",
						Suggestions: voidAwait("interface Object { then(a: () => void, b: () => void): void }\ninterface Effect<A> { value: A }\ndeclare function getObj(): object;\ndeclare function makeEffect<A>(x: A): Effect<A>;\ngetObj();\nmakeEffect(1);\nvoid ({});", "interface Object { then(a: () => void, b: () => void): void }\ninterface Effect<A> { value: A }\ndeclare function getObj(): object;\ndeclare function makeEffect<A>(x: A): Effect<A>;\ngetObj();\nmakeEffect(1);\nawait ({});"),
					},
				},
			},
			// Global primitive extending Promise under default checkThenables: false.
			{
				Code: "interface String extends Promise<any> {}\ndeclare function getStr(): string;\n'hi';\ngetStr();",
				Errors: []rule_tester.InvalidTestCaseError{
					{
						Line: 3, MessageId: "floatingVoid",
						Suggestions: voidAwait("interface String extends Promise<any> {}\ndeclare function getStr(): string;\nvoid 'hi';\ngetStr();", "interface String extends Promise<any> {}\ndeclare function getStr(): string;\nawait 'hi';\ngetStr();"),
					},
					{
						Line: 4, MessageId: "floatingVoid",
						Suggestions: voidAwait("interface String extends Promise<any> {}\ndeclare function getStr(): string;\n'hi';\nvoid getStr();", "interface String extends Promise<any> {}\ndeclare function getStr(): string;\n'hi';\nawait getStr();"),
					},
				},
			},
			{
				Code: "interface Number extends Promise<any> {}\ndeclare function getNum(): number;\n123;\n1 + 2;\ngetNum();",
				Errors: []rule_tester.InvalidTestCaseError{
					{
						Line: 3, MessageId: "floatingVoid",
						Suggestions: voidAwait("interface Number extends Promise<any> {}\ndeclare function getNum(): number;\nvoid 123;\n1 + 2;\ngetNum();", "interface Number extends Promise<any> {}\ndeclare function getNum(): number;\nawait 123;\n1 + 2;\ngetNum();"),
					},
					{
						Line: 4, MessageId: "floatingVoid",
						Suggestions: voidAwait("interface Number extends Promise<any> {}\ndeclare function getNum(): number;\n123;\nvoid (1 + 2);\ngetNum();", "interface Number extends Promise<any> {}\ndeclare function getNum(): number;\n123;\nawait (1 + 2);\ngetNum();"),
					},
					{
						Line: 5, MessageId: "floatingVoid",
						Suggestions: voidAwait("interface Number extends Promise<any> {}\ndeclare function getNum(): number;\n123;\n1 + 2;\nvoid getNum();", "interface Number extends Promise<any> {}\ndeclare function getNum(): number;\n123;\n1 + 2;\nawait getNum();"),
					},
				},
			},
			// TypeScript combines the incompatible array methods on (string | number)[].
			{
				Code: arrayUnion + "items.run(1);",
				Errors: []rule_tester.InvalidTestCaseError{{
					Line: 5, MessageId: "floatingVoid",
					Suggestions: voidAwait(arrayUnion+"void items.run(1);", arrayUnion+"await items.run(1);"),
				}},
			},
			// Optional chaining, union of callables, and dynamic import().
			{
				Code: "declare const maybeAsync: (() => Promise<void>) | undefined;\ndeclare const maybeObj: { run(): Promise<void> } | undefined;\nmaybeAsync?.();\nmaybeObj?.run();",
				Errors: []rule_tester.InvalidTestCaseError{
					{
						Line: 3, MessageId: "floatingVoid",
						Suggestions: voidAwait("declare const maybeAsync: (() => Promise<void>) | undefined;\ndeclare const maybeObj: { run(): Promise<void> } | undefined;\nvoid maybeAsync?.();\nmaybeObj?.run();", "declare const maybeAsync: (() => Promise<void>) | undefined;\ndeclare const maybeObj: { run(): Promise<void> } | undefined;\nawait maybeAsync?.();\nmaybeObj?.run();"),
					},
					{
						Line: 4, MessageId: "floatingVoid",
						Suggestions: voidAwait("declare const maybeAsync: (() => Promise<void>) | undefined;\ndeclare const maybeObj: { run(): Promise<void> } | undefined;\nmaybeAsync?.();\nvoid maybeObj?.run();", "declare const maybeAsync: (() => Promise<void>) | undefined;\ndeclare const maybeObj: { run(): Promise<void> } | undefined;\nmaybeAsync?.();\nawait maybeObj?.run();"),
					},
				},
			},
			{
				Code: "declare const fn: (() => void) | (() => Promise<void>);\nfn();",
				Errors: []rule_tester.InvalidTestCaseError{{
					Line: 2, MessageId: "floatingVoid",
					Suggestions: voidAwait("declare const fn: (() => void) | (() => Promise<void>);\nvoid fn();", "declare const fn: (() => void) | (() => Promise<void>);\nawait fn();"),
				}},
			},
			{
				Code: "import('./foo');",
				Errors: []rule_tester.InvalidTestCaseError{{
					Line: 1, MessageId: "floatingVoid",
					Suggestions: voidAwait("void import('./foo');", "await import('./foo');"),
				}},
			},
			{
				Code:    "import.defer('./foo');",
				Options: safeCallOpts,
				Errors: []rule_tester.InvalidTestCaseError{{
					Line: 1, MessageId: "floatingVoid",
					Suggestions: voidAwait("void import.defer('./foo');", "await import.defer('./foo');"),
				}},
			},
			{
				Code:    "import.source('./foo');",
				Options: safeCallOpts,
				Errors: []rule_tester.InvalidTestCaseError{{
					Line: 1, MessageId: "floatingVoid",
					Suggestions: voidAwait("void import.source('./foo');", "await import.source('./foo');"),
				}},
			},
			// Union containing intersection promise arrays (NonNullable<T>, Promise[] & object) reports floatingPromiseArrayVoid.
			{
				Code: `
function f<A extends Promise<number>[], B extends [Promise<number>]>(
  a1: NonNullable<A> | undefined,
  b1: NonNullable<B> | undefined,
  a2: (Promise<number>[] & object) | undefined,
  a3: (Promise<number>[] & object) | Promise<number>,
  a4: A & {},
  cond: boolean,
) {
  a1;
  b1;
  a2;
  a3;
  cond ? a4 : null;
}
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{Line: 10, MessageId: "floatingPromiseArrayVoid"},
					{Line: 11, MessageId: "floatingPromiseArrayVoid"},
					{Line: 12, MessageId: "floatingPromiseArrayVoid"},
					{Line: 13, MessageId: "floatingPromiseArrayVoid"},
					{Line: 14, MessageId: "floatingPromiseArrayVoid"},
				},
			},
			{
				Code:     "function f<T>(x: (Promise<number>[] & T) | string) { x; }",
				TSConfig: "tsconfig.strict-with-null-checks-off.json",
				Errors:   []rule_tester.InvalidTestCaseError{{Line: 1, MessageId: "floatingPromiseArrayVoid"}},
			},
			// Object literal spread of generic Promise, tagged template returning Promise, and logical/coalescing expressions.
			{
				Code: "function f<T extends Promise<number>>(p: T) { ({ ...p }); }",
				Errors: []rule_tester.InvalidTestCaseError{{
					Line: 1, MessageId: "floatingVoid",
					Suggestions: voidAwait("function f<T extends Promise<number>>(p: T) { void ({ ...p }); }", "function f<T extends Promise<number>>(p: T) { await ({ ...p }); }"),
				}},
			},
			{
				Code: "declare function tag(s: TemplateStringsArray): Promise<void>;\ntag`hello`;",
				Errors: []rule_tester.InvalidTestCaseError{{
					Line: 2, MessageId: "floatingVoid",
					Suggestions: voidAwait("declare function tag(s: TemplateStringsArray): Promise<void>;\nvoid tag`hello`;", "declare function tag(s: TemplateStringsArray): Promise<void>;\nawait tag`hello`;"),
				}},
			},
			{
				Code: "declare const cond: boolean;\ndeclare const opt: undefined;\ndeclare function asyncFn(): Promise<void>;\ncond && asyncFn();\nopt || asyncFn();\nopt ?? asyncFn();",
				Errors: []rule_tester.InvalidTestCaseError{
					{
						Line: 4, MessageId: "floatingVoid",
						Suggestions: voidAwait("declare const cond: boolean;\ndeclare const opt: undefined;\ndeclare function asyncFn(): Promise<void>;\nvoid (cond && asyncFn());\nopt || asyncFn();\nopt ?? asyncFn();", "declare const cond: boolean;\ndeclare const opt: undefined;\ndeclare function asyncFn(): Promise<void>;\nawait (cond && asyncFn());\nopt || asyncFn();\nopt ?? asyncFn();"),
					},
					{
						Line: 5, MessageId: "floatingVoid",
						Suggestions: voidAwait("declare const cond: boolean;\ndeclare const opt: undefined;\ndeclare function asyncFn(): Promise<void>;\ncond && asyncFn();\nvoid (opt || asyncFn());\nopt ?? asyncFn();", "declare const cond: boolean;\ndeclare const opt: undefined;\ndeclare function asyncFn(): Promise<void>;\ncond && asyncFn();\nawait (opt || asyncFn());\nopt ?? asyncFn();"),
					},
					{
						Line: 6, MessageId: "floatingVoid",
						Suggestions: voidAwait("declare const cond: boolean;\ndeclare const opt: undefined;\ndeclare function asyncFn(): Promise<void>;\ncond && asyncFn();\nopt || asyncFn();\nvoid (opt ?? asyncFn());", "declare const cond: boolean;\ndeclare const opt: undefined;\ndeclare function asyncFn(): Promise<void>;\ncond && asyncFn();\nopt || asyncFn();\nawait (opt ?? asyncFn());"),
					},
				},
			},
			// Generic class/interface extending a type parameter (wrapCtor / Wrap<T> / new WrapCtor) under checkThenables: false and true.
			{
				Code:    "function wrapCtor<T extends object>(Base: new () => T) {\n  class Sub extends Base {}\n  return new Sub();\n}\ndeclare const PCtor: new () => Promise<number>;\nwrapCtor(PCtor);",
				Options: map[string]interface{}{"checkThenables": true},
				Errors: []rule_tester.InvalidTestCaseError{{
					Line: 6, MessageId: "floatingVoid",
					Suggestions: voidAwait("function wrapCtor<T extends object>(Base: new () => T) {\n  class Sub extends Base {}\n  return new Sub();\n}\ndeclare const PCtor: new () => Promise<number>;\nvoid wrapCtor(PCtor);", "function wrapCtor<T extends object>(Base: new () => T) {\n  class Sub extends Base {}\n  return new Sub();\n}\ndeclare const PCtor: new () => Promise<number>;\nawait wrapCtor(PCtor);"),
				}},
			},
			{
				Code:    "function wrapCtor<T extends object>(Base: new () => T) {\n  class Sub extends Base {}\n  return new Sub();\n}\ndeclare const TCtor: new () => { then(a: () => void, b: () => void): void };\nwrapCtor(TCtor);",
				Options: map[string]interface{}{"checkThenables": true},
				Errors: []rule_tester.InvalidTestCaseError{{
					Line: 6, MessageId: "floatingVoid",
					Suggestions: voidAwait("function wrapCtor<T extends object>(Base: new () => T) {\n  class Sub extends Base {}\n  return new Sub();\n}\ndeclare const TCtor: new () => { then(a: () => void, b: () => void): void };\nvoid wrapCtor(TCtor);", "function wrapCtor<T extends object>(Base: new () => T) {\n  class Sub extends Base {}\n  return new Sub();\n}\ndeclare const TCtor: new () => { then(a: () => void, b: () => void): void };\nawait wrapCtor(TCtor);"),
				}},
			},
			{
				Code: "function wrapPromiseCtor<T extends Promise<number>>(Base: new () => T) {\n  class Sub extends Base {}\n  return new Sub();\n}\ndeclare const PCtor: new () => Promise<number>;\nwrapPromiseCtor(PCtor);",
				Errors: []rule_tester.InvalidTestCaseError{{
					Line: 6, MessageId: "floatingVoid",
					Suggestions: voidAwait("function wrapPromiseCtor<T extends Promise<number>>(Base: new () => T) {\n  class Sub extends Base {}\n  return new Sub();\n}\ndeclare const PCtor: new () => Promise<number>;\nvoid wrapPromiseCtor(PCtor);", "function wrapPromiseCtor<T extends Promise<number>>(Base: new () => T) {\n  class Sub extends Base {}\n  return new Sub();\n}\ndeclare const PCtor: new () => Promise<number>;\nawait wrapPromiseCtor(PCtor);"),
				}},
			},
			{
				Code:    "type Id<T> = T;\ninterface Wrap<T extends object> extends Id<T> {}\ndeclare function makeWrap<T extends object>(x: T): Wrap<T>;\ndeclare const p: Promise<number>;\nmakeWrap(p);",
				Options: map[string]interface{}{"checkThenables": true},
				Errors: []rule_tester.InvalidTestCaseError{{
					Line: 5, MessageId: "floatingVoid",
					Suggestions: voidAwait("type Id<T> = T;\ninterface Wrap<T extends object> extends Id<T> {}\ndeclare function makeWrap<T extends object>(x: T): Wrap<T>;\ndeclare const p: Promise<number>;\nvoid makeWrap(p);", "type Id<T> = T;\ninterface Wrap<T extends object> extends Id<T> {}\ndeclare function makeWrap<T extends object>(x: T): Wrap<T>;\ndeclare const p: Promise<number>;\nawait makeWrap(p);"),
				}},
			},
			{
				Code:    "type Id<T> = T;\ninterface Wrap<T extends object> extends Id<T> {}\ndeclare function makeWrap<T extends object>(x: T): Wrap<T>;\ndeclare const th: { then(a: () => void, b: () => void): void };\nmakeWrap(th);",
				Options: map[string]interface{}{"checkThenables": true},
				Errors: []rule_tester.InvalidTestCaseError{{
					Line: 5, MessageId: "floatingVoid",
					Suggestions: voidAwait("type Id<T> = T;\ninterface Wrap<T extends object> extends Id<T> {}\ndeclare function makeWrap<T extends object>(x: T): Wrap<T>;\ndeclare const th: { then(a: () => void, b: () => void): void };\nvoid makeWrap(th);", "type Id<T> = T;\ninterface Wrap<T extends object> extends Id<T> {}\ndeclare function makeWrap<T extends object>(x: T): Wrap<T>;\ndeclare const th: { then(a: () => void, b: () => void): void };\nawait makeWrap(th);"),
				}},
			},
			{
				Code:    "type Id<T> = T;\ninterface Wrap<T extends object> extends Id<T> {}\ninterface WrapCtor { new <T extends object>(x: T): Wrap<T>; }\ndeclare const WrapCtor: WrapCtor;\nnew WrapCtor(Promise.resolve(1));",
				Options: map[string]interface{}{"checkThenables": true},
				Errors: []rule_tester.InvalidTestCaseError{{
					Line: 5, MessageId: "floatingVoid",
					Suggestions: voidAwait("type Id<T> = T;\ninterface Wrap<T extends object> extends Id<T> {}\ninterface WrapCtor { new <T extends object>(x: T): Wrap<T>; }\ndeclare const WrapCtor: WrapCtor;\nvoid new WrapCtor(Promise.resolve(1));", "type Id<T> = T;\ninterface Wrap<T extends object> extends Id<T> {}\ninterface WrapCtor { new <T extends object>(x: T): Wrap<T>; }\ndeclare const WrapCtor: WrapCtor;\nawait new WrapCtor(Promise.resolve(1));"),
				}},
			},
			{
				Code:    "type Id<T> = T;\ninterface Wrap<T extends object> extends Id<T> {}\ninterface WrapCtor { new <T extends object>(x: T): Wrap<T>; }\ndeclare const WrapCtor: WrapCtor;\ndeclare const th: { then(a: () => void, b: () => void): void };\nnew WrapCtor(th);",
				Options: map[string]interface{}{"checkThenables": true},
				Errors: []rule_tester.InvalidTestCaseError{{
					Line: 6, MessageId: "floatingVoid",
					Suggestions: voidAwait("type Id<T> = T;\ninterface Wrap<T extends object> extends Id<T> {}\ninterface WrapCtor { new <T extends object>(x: T): Wrap<T>; }\ndeclare const WrapCtor: WrapCtor;\ndeclare const th: { then(a: () => void, b: () => void): void };\nvoid new WrapCtor(th);", "type Id<T> = T;\ninterface Wrap<T extends object> extends Id<T> {}\ninterface WrapCtor { new <T extends object>(x: T): Wrap<T>; }\ndeclare const WrapCtor: WrapCtor;\ndeclare const th: { then(a: () => void, b: () => void): void };\nawait new WrapCtor(th);"),
				}},
			},
			// Variadic tuple return and augmented Array<T> are not skipped.
			{
				Code:   "declare function variadic<T extends unknown[]>(...args: T): [string, ...T];\nvariadic(Promise.resolve(1));",
				Errors: []rule_tester.InvalidTestCaseError{{Line: 2, MessageId: "floatingPromiseArrayVoid"}},
			},
			{
				Code:    "interface Array<T> { then(a: () => void, b: () => void): void }\ndeclare function getStrings(n: number): string[];\ngetStrings(1);",
				Options: map[string]interface{}{"checkThenables": true},
				Errors: []rule_tester.InvalidTestCaseError{{
					Line: 3, MessageId: "floatingVoid",
					Suggestions: voidAwait("interface Array<T> { then(a: () => void, b: () => void): void }\ndeclare function getStrings(n: number): string[];\nvoid getStrings(1);", "interface Array<T> { then(a: () => void, b: () => void): void }\ndeclare function getStrings(n: number): string[];\nawait getStrings(1);"),
				}},
			},
			{
				Code: "interface Array<T> extends Promise<any> {}\ndeclare function getStrings(n: number): string[];\ngetStrings(1);",
				Errors: []rule_tester.InvalidTestCaseError{{
					Line: 3, MessageId: "floatingVoid",
					Suggestions: voidAwait("interface Array<T> extends Promise<any> {}\ndeclare function getStrings(n: number): string[];\nvoid getStrings(1);", "interface Array<T> extends Promise<any> {}\ndeclare function getStrings(n: number): string[];\nawait getStrings(1);"),
				}},
			},
			// Non-generic calls with arguments and promise chains.
			{
				Code: "declare function runAsync(x: number): Promise<void>;\nrunAsync(1);\nrunAsync(1).then(() => {});\nrunAsync(1).finally(() => {});",
				Errors: []rule_tester.InvalidTestCaseError{
					{
						Line: 2, MessageId: "floatingVoid",
						Suggestions: voidAwait("declare function runAsync(x: number): Promise<void>;\nvoid runAsync(1);\nrunAsync(1).then(() => {});\nrunAsync(1).finally(() => {});", "declare function runAsync(x: number): Promise<void>;\nawait runAsync(1);\nrunAsync(1).then(() => {});\nrunAsync(1).finally(() => {});"),
					},
					{
						Line: 3, MessageId: "floatingVoid",
						Suggestions: voidAwait("declare function runAsync(x: number): Promise<void>;\nrunAsync(1);\nvoid runAsync(1).then(() => {});\nrunAsync(1).finally(() => {});", "declare function runAsync(x: number): Promise<void>;\nrunAsync(1);\nawait runAsync(1).then(() => {});\nrunAsync(1).finally(() => {});"),
					},
					{
						Line: 4, MessageId: "floatingVoid",
						Suggestions: voidAwait("declare function runAsync(x: number): Promise<void>;\nrunAsync(1);\nrunAsync(1).then(() => {});\nvoid runAsync(1).finally(() => {});", "declare function runAsync(x: number): Promise<void>;\nrunAsync(1);\nrunAsync(1).then(() => {});\nawait runAsync(1).finally(() => {});"),
					},
				},
			},
		},
	)
}

func TestNoFloatingPromisesDeferredReturnDiagnostics(t *testing.T) {
	const types = `
interface Link { value: Link }
type Value<T> = T extends { value: infer V } ? Value<V> : T;
`
	const nestedCall = `
interface Repo<T> { get(): Value<T> }
declare const repo: Repo<Link>;
repo.get()("event");
`
	const api = `
interface Api<T> { safeCall(event: string): Value<T> }
declare const api: Api<Link>;
`
	safeCallOpts := []any{map[string]any{"allowForKnownSafeCalls": []any{"safeCall"}}}
	for _, tc := range []struct {
		name    string
		calls   string
		options []any
		want    []int32
	}{
		{
			name: "unused call and construct overloads",
			calls: `
interface Repo<T> {
  get(x: string, cb: () => void): void;
  get(x: number, cb: () => void): Value<T>;
  new (x: string): {};
  new (x: number): Value<T>;
}
declare const repo: Repo<Link>;
repo.get("ok", () => {});
new repo("ok");
`,
			want: []int32{2322},
		},
		{
			name: "selected generic return keeps its source location",
			calls: `
declare function read<U>(x: U): Value<Link>;
read(1);
`,
			want: []int32{2589, 2322},
		},
		{
			name:  "nested call keeps its source location",
			calls: nestedCall,
			want:  []int32{2589, 2322},
		},
		{
			name:    "nested call with a safe call list",
			calls:   nestedCall,
			options: safeCallOpts,
			want:    []int32{2589, 2322},
		},
		{
			name: "with calls neither resolve names nor mark parameters as used",
			calls: `
function run(unused: () => void, obj: any) {
  with (obj) {
    missing();
    unused();
  }
}
`,
			options: safeCallOpts,
			want:    []int32{6133, 1101, 2410, 2322},
		},
		{
			name:    "safe call via property access",
			calls:   api + `api.safeCall("event");`,
			options: safeCallOpts,
			want:    []int32{2589, 2322},
		},
		{
			name:    "safe call via element access",
			calls:   api + `api["safeCall"]("event");`,
			options: safeCallOpts,
			want:    []int32{2589, 2322},
		},
		{
			name: "nested safe call defers parameter instantiation",
			calls: `
interface Api<T> { safeCall(event: Value<T>): void }
declare const api: Api<Link>;
declare function get(): typeof api.safeCall;
get()("event");
`,
			options: safeCallOpts,
			want:    []int32{2589, 2322},
		},
		{
			name: "asserted callee keeps its source location",
			calls: `
declare const fn: unknown;
(fn as Value<Link>)("event");
`,
			want: []int32{2589, 2322},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code := types + tc.calls + `
const mustBeNumber: number = "bad";`
			root := fixtures.GetRootDir()
			file := tspath.ResolvePath(root.Dir, "file.ts")
			fs := hostfs.NewOverlayVFS(root.FS, map[string]string{file: code})
			raw, err := hostfs.CreateProgramFromOptionsLenient(true,
				&core.CompilerOptions{Target: core.ScriptTargetES2020, Strict: core.TSTrue, NoUnusedParameters: core.TSTrue},
				[]string{file}, hostfs.CreateCompilerHost(root.Dir, fs))
			if err != nil {
				t.Fatal(err)
			}
			p := program.NewFromCompiler(raw)
			// Lint before the first no-emit query so a cached result cannot hide
			// a global diagnostic from premature instantiation.
			testutil.LintProgram(t, testutil.LintProgramOptions{
				Program: p,
				Files:   []string{file},
				GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
					return []rule.ConfiguredRule{{
						Name:             NoFloatingPromisesRule.Name,
						Severity:         rule.SeverityError,
						RequiresTypeInfo: true,
						Run: func(ctx rule.RuleContext) rule.RuleListeners {
							return NoFloatingPromisesRule.Run(ctx, tc.options)
						},
					}}
				},
				OnDiagnostic: func(d rule.RuleDiagnostic) { t.Errorf("unexpected lint diagnostic: %v", d.Message) },
			})
			if globals := raw.GetGlobalDiagnostics(t.Context()); len(globals) != 0 {
				t.Errorf("unexpected global diagnostics after linting: %v", globals)
			}
			var got []int32
			for _, d := range p.NoEmitDiagnostics(t.Context()) {
				if d.File() == nil {
					t.Errorf("unexpected fileless diagnostic: %v", d)
				}
				got = append(got, d.Code())
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("no-emit diagnostics after linting = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestNoFloatingPromisesCommonJSRequire(t *testing.T) {
	baseRoot := fixtures.GetRootDir()
	overlay := hostfs.NewOverlayVFS(baseRoot.FS, map[string]string{
		tspath.ResolvePath(baseRoot.Dir, "promise-mod.js"): "module.exports = Promise.resolve(1);\n",
		tspath.ResolvePath(baseRoot.Dir, "sync-mod.js"):    "module.exports = { ok: true };\n",
	})
	root := embedfs.Root{Dir: baseRoot.Dir, FS: overlay}

	rule_tester.RunRuleTester(root, "tsconfig.allow-js.json", t, &NoFloatingPromisesRule,
		[]rule_tester.ValidTestCase{
			{
				Code:     "require('./sync-mod');",
				FileName: "legacy.js",
			},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code:     "require('./promise-mod');",
				FileName: "legacy.js",
				Errors: []rule_tester.InvalidTestCaseError{{
					Line: 1, MessageId: "floatingVoid",
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{MessageId: "floatingFixVoid", Output: "void require('./promise-mod');"},
						{MessageId: "floatingFixAwait", Output: "await require('./promise-mod');"},
					},
				}},
			},
			// JS JSDoc @template {object} T with class Sub extends Base under checkThenables: true.
			{
				Code:     "/**\n * @template {object} T\n * @param {new () => T} Base\n */\nfunction wrapCtor(Base) {\n  class Sub extends Base {}\n  return new Sub();\n}\n/** @type {new () => Promise<number>} */\nlet PCtor;\nwrapCtor(PCtor);",
				FileName: "legacy.js",
				Options:  map[string]interface{}{"checkThenables": true},
				Errors: []rule_tester.InvalidTestCaseError{{
					Line: 11, MessageId: "floatingVoid",
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{MessageId: "floatingFixVoid", Output: "/**\n * @template {object} T\n * @param {new () => T} Base\n */\nfunction wrapCtor(Base) {\n  class Sub extends Base {}\n  return new Sub();\n}\n/** @type {new () => Promise<number>} */\nlet PCtor;\nvoid wrapCtor(PCtor);"},
						{MessageId: "floatingFixAwait", Output: "/**\n * @template {object} T\n * @param {new () => T} Base\n */\nfunction wrapCtor(Base) {\n  class Sub extends Base {}\n  return new Sub();\n}\n/** @type {new () => Promise<number>} */\nlet PCtor;\nawait wrapCtor(PCtor);"},
					},
				}},
			},
			// JS JSDoc @template {Promise<number>} T with class Sub extends Base under default checkThenables: false.
			{
				Code:     "/**\n * @template {Promise<number>} T\n * @param {new () => T} Base\n */\nfunction wrapPromiseCtor(Base) {\n  class Sub extends Base {}\n  return new Sub();\n}\n/** @type {new () => Promise<number>} */\nlet PCtor;\nwrapPromiseCtor(PCtor);",
				FileName: "legacy.js",
				Errors: []rule_tester.InvalidTestCaseError{{
					Line: 11, MessageId: "floatingVoid",
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{MessageId: "floatingFixVoid", Output: "/**\n * @template {Promise<number>} T\n * @param {new () => T} Base\n */\nfunction wrapPromiseCtor(Base) {\n  class Sub extends Base {}\n  return new Sub();\n}\n/** @type {new () => Promise<number>} */\nlet PCtor;\nvoid wrapPromiseCtor(PCtor);"},
						{MessageId: "floatingFixAwait", Output: "/**\n * @template {Promise<number>} T\n * @param {new () => T} Base\n */\nfunction wrapPromiseCtor(Base) {\n  class Sub extends Base {}\n  return new Sub();\n}\n/** @type {new () => Promise<number>} */\nlet PCtor;\nawait wrapPromiseCtor(PCtor);"},
					},
				}},
			},
			{
				Code:     "/**\n * @template {object} T\n * @param {new () => T} Base\n */\nfunction wrapCtor(Base) {\n  class Sub extends Base {}\n  return new Sub();\n}\n/** @type {new () => { then(a: () => void, b: () => void): void }} */\nlet TCtor;\nwrapCtor(TCtor);",
				FileName: "legacy.js",
				Options:  map[string]interface{}{"checkThenables": true},
				Errors: []rule_tester.InvalidTestCaseError{{
					Line: 11, MessageId: "floatingVoid",
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{MessageId: "floatingFixVoid", Output: "/**\n * @template {object} T\n * @param {new () => T} Base\n */\nfunction wrapCtor(Base) {\n  class Sub extends Base {}\n  return new Sub();\n}\n/** @type {new () => { then(a: () => void, b: () => void): void }} */\nlet TCtor;\nvoid wrapCtor(TCtor);"},
						{MessageId: "floatingFixAwait", Output: "/**\n * @template {object} T\n * @param {new () => T} Base\n */\nfunction wrapCtor(Base) {\n  class Sub extends Base {}\n  return new Sub();\n}\n/** @type {new () => { then(a: () => void, b: () => void): void }} */\nlet TCtor;\nawait wrapCtor(TCtor);"},
					},
				}},
			},
		},
	)
}

func TestNoFloatingPromisesParenthesizedSubExpressions(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoFloatingPromisesRule,
		[]rule_tester.ValidTestCase{
			{Code: `
declare const cond: boolean;
let x: Promise<void>;
cond && (x = Promise.resolve());
`},
			{Code: `
declare const cond: boolean;
cond && (Promise.resolve().catch(() => {}));
`},
			{Code: `(Promise.resolve().catch)(() => {});`},
			{Code: `(Promise.resolve().then)(() => {}, () => {});`},
			{Code: `
declare const cond: boolean;
cond ? (Promise.resolve().catch(() => {})) : (Promise.resolve().then(() => {}, () => {}));
`},
			{Code: `
declare const cond: boolean;
cond && (Promise.resolve().catch(() => {}), Promise.resolve().catch(() => {}));
`},
			{Code: `
declare const p: Promise<number>;
(p.then)(undefined, () => {});
`},
			{Code: `
declare const p: Promise<number>;
const a: [] = [];
p.catch(() => {}).finally(...a);
`},
			{
				Code:    `((async () => {})());`,
				Options: map[string]interface{}{"ignoreIIFE": true},
			},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code: `(Promise.resolve(), 1), 2;`,
				Errors: []rule_tester.InvalidTestCaseError{{
					Line: 1, MessageId: "floatingVoid",
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{MessageId: "floatingFixVoid", Output: `void ((Promise.resolve(), 1), 2);`},
						{MessageId: "floatingFixAwait", Output: `await ((Promise.resolve(), 1), 2);`},
					},
				}},
			},
			{
				Code:    `void (Promise.resolve(), 1);`,
				Options: map[string]interface{}{"ignoreVoid": false},
				Errors: []rule_tester.InvalidTestCaseError{{
					Line: 1, MessageId: "floating",
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{MessageId: "floatingFixAwait", Output: `await (Promise.resolve(), 1);`},
					},
				}},
			},
			{
				Code: `(Promise.resolve().catch)(123);`,
				Errors: []rule_tester.InvalidTestCaseError{{
					Line: 1, MessageId: "floatingUselessRejectionHandlerVoid",
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{MessageId: "floatingFixVoid", Output: `void (Promise.resolve().catch)(123);`},
						{MessageId: "floatingFixAwait", Output: `await (Promise.resolve().catch)(123);`},
					},
				}},
			},
			{
				Code: `((Promise.resolve()).finally)(() => {});`,
				Errors: []rule_tester.InvalidTestCaseError{{
					Line: 1, MessageId: "floatingVoid",
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{MessageId: "floatingFixVoid", Output: `void ((Promise.resolve()).finally)(() => {});`},
						{MessageId: "floatingFixAwait", Output: `await ((Promise.resolve()).finally)(() => {});`},
					},
				}},
			},
			{
				Code: `
declare const cond: boolean;
cond && (Promise.resolve().catch(123));
`,
				Errors: []rule_tester.InvalidTestCaseError{{
					Line: 3, MessageId: "floatingUselessRejectionHandlerVoid",
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{MessageId: "floatingFixVoid", Output: "\ndeclare const cond: boolean;\nvoid (cond && (Promise.resolve().catch(123)));\n"},
						{MessageId: "floatingFixAwait", Output: "\ndeclare const cond: boolean;\nawait (cond && (Promise.resolve().catch(123)));\n"},
					},
				}},
			},
			{
				Code: `
declare const p: Promise<number>;
const a: [] = [];
(p.then)(...a, () => {});
`,
				Errors: []rule_tester.InvalidTestCaseError{{
					Line: 4, MessageId: "floatingVoid",
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{MessageId: "floatingFixVoid", Output: "\ndeclare const p: Promise<number>;\nconst a: [] = [];\nvoid (p.then)(...a, () => {});\n"},
						{MessageId: "floatingFixAwait", Output: "\ndeclare const p: Promise<number>;\nconst a: [] = [];\nawait (p.then)(...a, () => {});\n"},
					},
				}},
			},
			{
				Code: `
declare const p: Promise<number>;
const a: [] = [];
p.then(...a, () => {});
`,
				Errors: []rule_tester.InvalidTestCaseError{{
					Line: 4, MessageId: "floatingVoid",
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{MessageId: "floatingFixVoid", Output: "\ndeclare const p: Promise<number>;\nconst a: [] = [];\nvoid p.then(...a, () => {});\n"},
						{MessageId: "floatingFixAwait", Output: "\ndeclare const p: Promise<number>;\nconst a: [] = [];\nawait p.then(...a, () => {});\n"},
					},
				}},
			},
			{
				Code: `
declare const p: Promise<number>;
const a: [] = [];
p.then(() => {}, ...a);
`,
				Errors: []rule_tester.InvalidTestCaseError{{
					Line: 4, MessageId: "floatingVoid",
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{MessageId: "floatingFixVoid", Output: "\ndeclare const p: Promise<number>;\nconst a: [] = [];\nvoid p.then(() => {}, ...a);\n"},
						{MessageId: "floatingFixAwait", Output: "\ndeclare const p: Promise<number>;\nconst a: [] = [];\nawait p.then(() => {}, ...a);\n"},
					},
				}},
			},
			{
				Code: `
declare const p: Promise<number>;
const a: [] = [];
p.catch(...a);
`,
				Errors: []rule_tester.InvalidTestCaseError{{
					Line: 4, MessageId: "floatingVoid",
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{MessageId: "floatingFixVoid", Output: "\ndeclare const p: Promise<number>;\nconst a: [] = [];\nvoid p.catch(...a);\n"},
						{MessageId: "floatingFixAwait", Output: "\ndeclare const p: Promise<number>;\nconst a: [] = [];\nawait p.catch(...a);\n"},
					},
				}},
			},
			// Broadened canSkipCallbackCall must still report when an overload returns Promise,
			// a Promise-extending interface, or ReadonlyArray<Promise<...>>.
			{
				Code: `
interface IDisposable { dispose(): void; }
declare function sub(kind: 'sync', cb: () => void): IDisposable;
declare function sub(kind: 'async', cb: () => void): Promise<void>;
sub('async', () => {});
`,
				Errors: []rule_tester.InvalidTestCaseError{{
					Line: 5, MessageId: "floatingVoid",
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{
						{MessageId: "floatingFixVoid", Output: "\ninterface IDisposable { dispose(): void; }\ndeclare function sub(kind: 'sync', cb: () => void): IDisposable;\ndeclare function sub(kind: 'async', cb: () => void): Promise<void>;\nvoid sub('async', () => {});\n"},
						{MessageId: "floatingFixAwait", Output: "\ninterface IDisposable { dispose(): void; }\ndeclare function sub(kind: 'sync', cb: () => void): IDisposable;\ndeclare function sub(kind: 'async', cb: () => void): Promise<void>;\nawait sub('async', () => {});\n"},
					},
				}},
			},
			{
				Code: `
declare function makeRO(cb: () => void): ReadonlyArray<Promise<void>>;
makeRO(() => {});
`,
				Errors: []rule_tester.InvalidTestCaseError{{Line: 3, MessageId: "floatingPromiseArrayVoid"}},
			},
			// Fused union loop preserves promise-array priority over promise and await.
			{
				Code: `
declare const mixed: Promise<void> | Promise<void>[];
mixed;
async function f() {
  await mixed;
}
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{Line: 3, MessageId: "floatingPromiseArrayVoid"},
					{Line: 5, MessageId: "floatingPromiseArrayVoid"},
				},
			},
		},
	)
}

func TestNoFloatingPromisesZeroArgArrayNoPanic(t *testing.T) {
	if got := firstTypeArgument(nil); got != nil {
		t.Fatalf("firstTypeArgument(nil) = %v, want nil", got)
	}
	if got := firstTypeArgument([]*checker.Type{}); got != nil {
		t.Fatalf("firstTypeArgument(empty) = %v, want nil", got)
	}
	first := new(checker.Type)
	second := new(checker.Type)
	if got := firstTypeArgument([]*checker.Type{first, second}); got != first {
		t.Fatalf("firstTypeArgument([first, second]) = %v, want %v", got, first)
	}

	root := fixtures.GetRootDir()
	const noLibConfig = "tsconfig.no-lib-array.json"
	root.FS = hostfs.NewOverlayVFS(root.FS, map[string]string{
		tspath.ResolvePath(root.Dir, noLibConfig): `{"compilerOptions":{"target":"esnext","module":"esnext","strict":true,"noLib":true}}`,
	})
	rule_tester.RunRuleTester(root, noLibConfig, t, &NoFloatingPromisesRule, []rule_tester.ValidTestCase{
		// Custom zero-type-argument global `interface Array {}` must not panic
		// when checking whether an apparent array type holds Promises.
		{
			Code: `
interface Array {}
declare const arr: Array;
arr;
`,
		},
	}, nil)
}

func TestNoFloatingPromisesShardCacheOptionIsolation(t *testing.T) {
	// Two files on the same checker shard with opposite checkThenables options
	// must not share global primitive thenable probes when String is augmented
	// with a then method.
	root := fixtures.GetRootDir()
	fileOff := tspath.ResolvePath(root.Dir, "off.ts")
	fileOn := tspath.ResolvePath(root.Dir, "on.ts")
	dts := tspath.ResolvePath(root.Dir, "augment.d.ts")
	fs := hostfs.NewOverlayVFS(root.FS, map[string]string{
		dts:     "interface String { then(a: () => void, b: () => void): void }\n",
		fileOff: "'hello';\n",
		fileOn:  "'world';\n",
	})
	raw, err := hostfs.CreateProgramFromOptionsLenient(true,
		&core.CompilerOptions{Target: core.ScriptTargetES2020, Strict: core.TSTrue},
		[]string{dts, fileOff, fileOn}, hostfs.CreateCompilerHost(root.Dir, fs))
	if err != nil {
		t.Fatal(err)
	}
	p := program.NewFromCompiler(raw)
	reported := map[string]int{}
	testutil.LintProgram(t, testutil.LintProgramOptions{
		Program: p,
		Files:   []string{fileOff, fileOn},
		GetRulesForFile: func(sf *ast.SourceFile) []rule.ConfiguredRule {
			checkThenables := sf.FileName().AsString() == fileOn
			opts := []any{map[string]any{"checkThenables": checkThenables}}
			return []rule.ConfiguredRule{{
				Name:             NoFloatingPromisesRule.Name,
				Severity:         rule.SeverityError,
				RequiresTypeInfo: true,
				Run: func(ctx rule.RuleContext) rule.RuleListeners {
					return NoFloatingPromisesRule.Run(ctx, opts)
				},
			}}
		},
		OnDiagnostic: func(d rule.RuleDiagnostic) {
			reported[d.FilePath]++
		},
	})
	if reported[fileOff] != 0 || reported[fileOn] != 1 {
		t.Fatalf("shard cache leaked checkThenables across files: off=%d (want 0), on=%d (want 1)", reported[fileOff], reported[fileOn])
	}
}
