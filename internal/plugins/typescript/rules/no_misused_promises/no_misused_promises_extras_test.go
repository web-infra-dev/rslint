package no_misused_promises

import (
	"fmt"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/linter"
	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func TestNoMisusedPromisesArgumentTypes(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoMisusedPromisesRule,
		[]rule_tester.ValidTestCase{
			{Code: `declare function invoke(): void; invoke();`},
			{Code: `declare function invoke(x: string): void; invoke("value");`},
			// Zero-arg and partial-arg calls with omitted optional/rest void callbacks.
			{Code: `
declare function invokeOpt(cb?: () => void): void;
declare function invokePartial(name: string, cb?: () => void, ...more: Array<() => void>): void;
class Runner {
  constructor(cb?: () => void, ...more: Array<() => void>) {}
}
invokeOpt();
invokePartial("task");
new Runner;
new Runner();
`},
			// Multi-overload where two overloads expect () => void and a third accepts () => Promise<void>.
			{Code: `
interface MultiOverload {
  (tag: string, cb: () => void): void;
  (tag: string | number, cb: (x?: never) => void): void;
  (tag: string, cb: () => Promise<void>): void;
}
declare const multi: MultiOverload;
multi("run", async () => {});
`},
			// Empty JSX expression container and literal JSX attributes (including on void-callback props).
			{
				Code: `
interface Props {
  onAction?: () => void;
  width?: number;
  disabled?: boolean;
  label?: string;
  fallback?: null;
  meta?: { count: number };
  extra?: unknown;
}
declare function Comp(props: Props): any;
const el1 = <Comp onAction={/* empty */} width={100} disabled={true} label={"ok"} fallback={null} meta={{ count: 1 }} extra={(void 0)} />;
const el2 = <Comp extra={` + "`tpl-${1}`" + `} />;
`,
				Tsx: true,
			},
			// Contextual return statements returning cheap literals in unannotated functions.
			{Code: `
const makeStr: () => string = () => {
  return "ok";
};
const makeNum = [1, 2].map(n => {
  if (n > 1) {
    return 0;
  }
  return ("fallback").length;
});
`},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code: `
export {};
declare global { interface String { (): Promise<void>; } }
declare function invoke(callback: () => void): void;
invoke("value");
`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "voidReturnArgument"}},
			},
			// JSX literal attribute when global primitive augmentation adds a Promise-returning call signature.
			{
				Code: `
export {};
declare global { interface Number { (): Promise<void>; } }
interface Props {
  onAction: () => void;
  count: number;
}
declare function Comp(props: Props): any;
const el = <Comp onAction={(42)} count={42} />;
`,
				Tsx:    true,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "voidReturnAttribute", Line: 9}},
			},
			// JSX keyword literal attribute when global Boolean augmentation adds a Promise-returning call signature.
			{
				Code: `
export {};
declare global { interface Boolean { (): Promise<void>; } }
interface Props {
  onAction: () => void;
  enabled: boolean;
}
declare function Comp(props: Props): any;
const el = <Comp onAction={(true)} enabled={true} />;
`,
				Tsx:    true,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "voidReturnAttribute", Line: 9}},
			},
			// Contextual return of augmented primitive literal where () => void is expected.
			{
				Code: `
export {};
declare global { interface String { (): Promise<void>; } }
const factory: () => () => void = () => {
  return "callable";
};
`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "voidReturnReturnValue", Line: 5}},
			},
			// Multi-overload where multiple overloads expect () => void and none accept Promise: reports once.
			{
				Code: `
interface SyncOnlyOverloads {
  (tag: string, cb: () => void): void;
  (tag: string | number, cb: (x?: never) => void): void;
  (tag: string, cb: () => number): void;
}
declare const runSync: SyncOnlyOverloads;
runSync("job", async () => {});
`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "voidReturnArgument", Line: 8}},
			},
			// >8 arguments exercising heap fallback for states/seenType slices.
			{
				Code: `
declare function manyArgs(
  a1: number, a2: number, a3: number, a4: number, a5: number,
  a6: number, a7: number, a8: number, a9: number, cb: () => void,
): void;
declare const x: number;
manyArgs(x, x, x, x, x, x, x, x, x, async () => {});
`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "voidReturnArgument", Line: 7}},
			},
			// Variadic rest-array overload cancellation on leading Promise-accepting parameter.
			{
				Code: `
interface MixedVariadic {
  (first: () => Promise<void>, ...rest: Array<() => void>): void;
  (...all: Array<() => void>): void;
}
declare const runMixed: MixedVariadic;
runMixed(
  async () => {},
  async () => {},
);
`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "voidReturnArgument", Line: 9}},
			},
		})
}

func TestNoMisusedPromisesBinaryAndCommaExpressions(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoMisusedPromisesRule,
		[]rule_tester.ValidTestCase{
			// Non-conditional comma expression returning a Promise must not false-positive.
			{Code: `
declare function sideEffect(): void;
(sideEffect(), Promise.resolve(1));
const result = (sideEffect(), Promise.resolve(1));
`},
			// Non-logical binary expressions in non-conditional and conditional contexts.
			{Code: `
declare const a: number;
declare const b: number;
declare const obj: Record<string, unknown>;
declare class Foo {}
const sum = a + b;
const diff = a - b;
const eq = a === b;
const lt = a < b;
if (a === b) {}
if (a !== b) {}
if (a < b) {}
if (a <= b) {}
if (a > b) {}
if (a >= b) {}
if ('k' in obj) {}
if (obj instanceof Foo) {}
if (!(a === b)) {}
for (let i = 0; i < 10; i++) {}
`},
			// Conditional comma expression whose RHS is non-Promise is valid.
			{Code: `
if ((Promise.resolve(1), true)) {}
`},
		},
		[]rule_tester.InvalidTestCase{
			// Comma expressions returning a Promise in conditional contexts must still report.
			{
				Code: `
declare function sideEffect(): void;
if ((sideEffect(), Promise.resolve(1))) {}
`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "conditional", Line: 3}},
			},
			{
				Code: `
declare function sideEffect(): void;
const x = (sideEffect(), Promise.resolve(1)) ? 1 : 2;
`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "conditional", Line: 3}},
			},
			{
				Code: `
declare function sideEffect(): void;
while ((sideEffect(), Promise.resolve(1))) {}
`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "conditional", Line: 3}},
			},
			{
				Code: `
declare function sideEffect(): void;
do {} while ((sideEffect(), Promise.resolve(1)));
`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "conditional", Line: 3}},
			},
			{
				Code: `
declare function sideEffect(): void;
for (; (sideEffect(), Promise.resolve(1)); ) {}
`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "conditional", Line: 3}},
			},
			{
				Code: `
declare function sideEffect(): void;
const negated = !(sideEffect(), Promise.resolve(1));
`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "conditional", Line: 3}},
			},
			{
				Code: `
declare function sideEffect(): void;
const orExpr = (sideEffect(), Promise.resolve(1)) || false;
`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "conditional", Line: 3}},
			},
			{
				Code: `
declare function sideEffect(): void;
const andExpr = (sideEffect(), Promise.resolve(1)) && false;
`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "conditional", Line: 3}},
			},
			// Global Boolean thenable augmentation must still be caught in comparison conditionals.
			{
				Code: `
export {};
declare global { interface Boolean { then(cb: () => void): void; } }
declare const a: number;
declare const b: number;
if (a === b) {}
`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "conditional", Line: 6}},
			},
			// Global Number thenable augmentation must still be caught in arithmetic conditionals.
			{
				Code: `
export {};
declare global { interface Number { then(cb: () => void): void; } }
declare const a: number;
declare const b: number;
if (a + b) {}
`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "conditional", Line: 6}},
			},
		},
	)
}

func TestNoMisusedPromisesOptimizationsAndEdgeCases(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoMisusedPromisesRule,
		[]rule_tester.ValidTestCase{
			// JSX attributes with diverse non-callable expressions, identifiers, member accesses, and elements.
			{
				Code: `
interface Props {
  onAction?: () => void;
  tabIndex?: number;
  big?: bigint;
  className?: string;
  style?: { color: string; gap: number };
  items?: number[];
  pattern?: RegExp;
  disabled?: boolean;
  label?: string;
  icon?: any;
  frag?: any;
  extra?: unknown;
}
declare function Comp(props: Props): any;
declare function Icon(): any;
declare const a: number;
declare const b: number;
declare const ready: boolean;
declare const user: { name: string };
declare const list: string[];
const el = (
  <Comp
    tabIndex={0}
    big={1n}
    className={` + "`cls-${a}`" + `}
    style={{ color: "red", gap: 8 }}
    items={[1, 2, 3]}
    pattern={/abc/}
    disabled={a === b || !ready}
    label={ready ? "on" : "off"}
    icon={<Icon />}
    frag={<><Icon /></>}
    extra={user.name}
    onAction={() => {}}
  />
);
const el2 = <Comp extra={list[0]} label={user.name as string} tabIndex={a + b} disabled={-a > 0} />;
`,
				Tsx: true,
			},
			// Object literals produce anonymous types independent of global Object augmentation.
			{
				Code: `
export {};
declare global { interface Object { (): Promise<void>; } }
declare function invoke(cb: () => void): void;
invoke({ a: 1 });
`,
			},
			// Mixed literal + non-callable variable + overload/generic calls (including repeated calls).
			{
				Code: `
interface Overloaded {
  (tag: string, count: number, opts: { flag: boolean }, items: number[]): void;
  (tag: string, count: number, opts: { flag: boolean }, cb: () => void): void;
}
declare const call: Overloaded;
declare function fixedNonFn(a: string, b: number, c: boolean): void;
declare function apply<T>(fn: T): void;
declare const tag: string;
declare const count: number;
declare const syncCb: () => void;
declare const asyncCb: () => Promise<void>;
call(tag, 1, { flag: true }, [1, 2]);
call("a", count, { flag: false }, syncCb);
fixedNonFn(tag, count, true);
fixedNonFn(tag, count, false);
apply<() => Promise<void>>(asyncCb);
apply<() => void>(syncCb);
`,
			},
			// Unannotated declarations, class methods, properties, and assignments with non-callable values.
			{
				Code: `
export function plainFn(x: number) {
  return async () => x;
}
class Service {
  value = 0;
  label = "ok";
  meta = { count: 1 };
  run() {
    return async () => {};
  }
}
interface Config {
  id: string;
  count: number;
  flag: boolean;
  nested: { a: number };
  items: number[];
  onDone?: () => void;
}
declare const id: string;
declare const syncHandler: () => void;
const cfg: Config = {
  id,
  count: 1 + 2,
  flag: id === "x",
  nested: { a: 1 },
  items: [1, 2],
  onDone: syncHandler,
};
let handler: () => void = () => {};
handler = syncHandler;
`,
			},
			// Heritage clauses with non-callable / sync / static async members skip heritage resolution cleanly.
			{
				Code: `
interface Base {
  run(): void;
  label: string;
}
interface Sub extends Base {
  count: number;
  active: boolean;
  run(): void;
}
class BaseClass {
  run(): void {}
}
class SubClass extends BaseClass {
  count = 0;
  label = "ok";
  static async run(): Promise<void> {}
  run(): void {}
}
`,
			},
		},
		[]rule_tester.InvalidTestCase{
			// A later overload can return a promise, even through an optional callback.
			{
				Code: `
declare function format(key: 0): string;
declare function format(key: 1): Promise<string>;
declare const handler: typeof format | undefined;
type Handler = ((key: 1) => void) | undefined;
declare function put(value: Handler): void;
declare function put(key: string, value: Handler): void;
declare function recordValues(...values: Handler[]): void;
declare function Widget(props: { format: Handler }): any;
put(handler);
recordValues(handler);
const el = <Widget format={handler} />;
`,
				Tsx: true,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "voidReturnArgument", Line: 10},
					{MessageId: "voidReturnArgument", Line: 11},
					{MessageId: "voidReturnAttribute", Line: 12},
				},
			},
			// JSX attributes with async callbacks, identifiers, member accesses, and ternaries.
			{
				Code: `
interface Props {
  onClick?: () => void;
}
declare function Btn(props: Props): any;
declare const asyncHandler: () => Promise<void>;
declare const obj: { handler: () => Promise<void> };
declare const cond: boolean;
const a = <Btn onClick={asyncHandler} />;
const b = <Btn onClick={obj.handler} />;
const c = <Btn onClick={cond ? undefined : asyncHandler} />;
const d = <Btn onClick={async () => {}} />;
`,
				Tsx: true,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "voidReturnAttribute", Line: 9},
					{MessageId: "voidReturnAttribute", Line: 10},
					{MessageId: "voidReturnAttribute", Line: 11},
					{MessageId: "voidReturnAttribute", Line: 12},
				},
			},
			// JSX spread object literal where spread source is generic callable returning Promise.
			{
				Code: `
interface Props {
  onClick: () => void;
}
declare function Btn(props: Props): any;
function render<T extends () => Promise<void>>(fn: T) {
  return <Btn onClick={{ ...fn }} />;
}
`,
				Tsx:    true,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "voidReturnAttribute", Line: 7}},
			},
			// Global Array, generic Array<T>, ReadonlyArray, RegExp, BigInt, Number, Boolean, String augmentations.
			{
				Code: `
export {};
declare global { interface Array<T> { (): Promise<void>; } }
interface Props { onAction: () => void; }
declare function Comp(props: Props): any;
const el = <Comp onAction={[1, 2]} />;
`,
				Tsx:    true,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "voidReturnAttribute", Line: 6}},
			},
			{
				Code: `
export {};
declare global { interface Array<T> { (): T; } }
declare function invoke(cb: () => void): void;
invoke([Promise.resolve()]);
`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "voidReturnArgument", Line: 5}},
			},
			{
				Code: `
export {};
declare global { interface ReadonlyArray<T> { (): Promise<void>; } }
declare function invoke<const T>(cb: () => void, val?: T): void;
invoke([1, 2] as const);
`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "voidReturnArgument", Line: 5}},
			},
			{
				Code: `
export {};
declare global { interface RegExp { (): Promise<void>; } }
interface Props { onAction: () => void; }
declare function Comp(props: Props): any;
const el = <Comp onAction={/re/} />;
`,
				Tsx:    true,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "voidReturnAttribute", Line: 6}},
			},
			{
				Code: `
export {};
declare global { interface BigInt { (): Promise<void>; } }
interface Props { onAction: () => void; }
declare function Comp(props: Props): any;
const el = <Comp onAction={1n} />;
`,
				Tsx:    true,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "voidReturnAttribute", Line: 6}},
			},
			{
				Code: `
export {};
declare global { interface Number { (): Promise<void>; } }
interface Props { onAction: () => void; }
declare function Comp(props: Props): any;
declare const a: number;
declare const b: number;
const el1 = <Comp onAction={a + b} />;
const el2 = <Comp onAction={-1} />;
`,
				Tsx: true,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "voidReturnAttribute", Line: 8},
					{MessageId: "voidReturnAttribute", Line: 9},
				},
			},
			{
				Code: `
export {};
declare global { interface Boolean { (): Promise<void>; } }
interface Props { onAction: () => void; }
declare function Comp(props: Props): any;
declare const a: number;
declare const b: number;
declare const flag: boolean;
const el1 = <Comp onAction={a === b} />;
const el2 = <Comp onAction={!flag} />;
`,
				Tsx: true,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "voidReturnAttribute", Line: 9},
					{MessageId: "voidReturnAttribute", Line: 10},
				},
			},
			{
				Code: `
export {};
declare global { interface String { (): Promise<void>; } }
interface Props { onAction: () => void; }
declare function Comp(props: Props): any;
declare const x: number;
const el1 = <Comp onAction={` + "`t-${x}`" + `} />;
const el2 = <Comp onAction={typeof x} />;
`,
				Tsx: true,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "voidReturnAttribute", Line: 7},
					{MessageId: "voidReturnAttribute", Line: 8},
				},
			},
			{
				Code: `
export {};
declare global {
  namespace JSX {
    interface Element {
      (): Promise<void>;
    }
  }
}
interface Props { onAction: () => void; }
declare function Comp(props: Props): any;
declare function Icon(): JSX.Element;
const el = <Comp onAction={<Icon />} />;
`,
				Tsx:    true,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "voidReturnAttribute", Line: 13}},
			},
			// Overloaded function mixing literals, non-callable vars, and an async callback.
			{
				Code: `
interface Mixed {
  (a: string, b: number, c: { k: string }, cb: () => void): void;
  (a: string, b: boolean, c: { k: string }, cb: () => void): void;
}
declare const run: Mixed;
declare const tag: string;
run(tag, 42, { k: "v" }, async () => {});
`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "voidReturnArgument", Line: 8}},
			},
			// Generic function with contextually typed callback parameter (must preserve contextual typing).
			{
				Code: `
declare function run<T>(init: T, cb: (x: T) => void): void;
run(Promise.resolve(1), x => x);
`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "voidReturnArgument", Line: 3}},
			},
			// Generic function instantiated to () => void with async arrow and async identifier.
			{
				Code: `
declare function apply<T>(fn: T): void;
declare const asyncCb: () => Promise<void>;
apply<() => void>(async () => {});
apply<() => void>(asyncCb);
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "voidReturnArgument", Line: 4},
					{MessageId: "voidReturnArgument", Line: 5},
				},
			},
			// Rest array and rest tuple mixing literals and async callbacks.
			{
				Code: `
declare function runRest(tag: string, ...cbs: Array<() => void>): void;
declare function runTuple(...args: [string, () => void, number, () => void]): void;
declare const asyncCb: () => Promise<void>;
runRest("a", () => {}, asyncCb, () => {});
runTuple("a", asyncCb, 1, async () => {});
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "voidReturnArgument", Line: 5},
					{MessageId: "voidReturnArgument", Line: 6},
					{MessageId: "voidReturnArgument", Line: 6},
				},
			},
			// Contextually typed return statements (including getter with typed setter) and properties.
			{
				Code: `
declare const asyncCb: () => Promise<void>;
declare const obj: { asyncCb: () => Promise<void> };
const f1: () => () => void = () => {
  return asyncCb;
};
const f2: () => () => void = () => {
  return obj.asyncCb;
};
class Box {
  get cb() {
    return async () => {};
  }
  set cb(_v: () => void) {}
}
type Handlers = { a: () => void; asyncCb: () => void };
const handlers: Handlers = {
  a: obj.asyncCb,
  asyncCb,
};
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "voidReturnReturnValue", Line: 5},
					{MessageId: "voidReturnReturnValue", Line: 8},
					{MessageId: "voidReturnReturnValue", Line: 12},
					{MessageId: "voidReturnProperty", Line: 18},
					{MessageId: "voidReturnProperty", Line: 19},
				},
			},
			// The same handlers need checking when the target expects void callbacks.
			{
				Code: `
declare function load(id: number): void;
declare function load(id: string): Promise<void>;
type Hooks = {
  load(id: string): void;
  onLoad(id: string): void;
  save(): void;
};
const inferred = { load, onLoad: load, async save() {} };
const checked: Hooks | undefined = {
  load,
  onLoad: load,
  async save() {},
};
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "voidReturnProperty", Line: 11},
					{MessageId: "voidReturnProperty", Line: 12},
					{MessageId: "voidReturnProperty", Line: 13},
				},
			},
			// Heritage clauses with mixed non-callable fields and async method/property overrides.
			{
				Code: `
interface Base {
  run(): void;
  handler: () => void;
}
class Impl implements Base {
  count = 0;
  label = "ok";
  async run(): Promise<void> {}
  handler = async () => {};
}
interface Sub extends Base {
  extra: string;
  run(): Promise<void>;
}
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "voidReturnInheritedMethod", Line: 9},
					{MessageId: "voidReturnInheritedMethod", Line: 10},
					{MessageId: "voidReturnInheritedMethod", Line: 14},
				},
			},
			// Class heritage with globally augmented primitive field initializer.
			{
				Code: `
export {};
declare global { interface Number { (): Promise<void>; } }
interface Base {
  run: () => void;
}
class Impl implements Base {
  run = 42;
}
`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "voidReturnInheritedMethod", Line: 8}},
			},
			// Local custom thenable remains sound across non-identifier and identifier locations.
			{
				Code: `
interface CustomThenable {
  then(onfulfilled: () => void): void;
}
declare function takeVoid(cb: () => void): void;
declare const makeCustom: () => CustomThenable;
const obj: { a: () => void } = {
  a: () => ({ then(cb: () => void) { cb(); } }),
};
takeVoid(makeCustom);
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "voidReturnProperty", Line: 8},
					{MessageId: "voidReturnArgument", Line: 10},
				},
			},
			// Bug 2 regression: declaration-merged interface + unannotated class property.
			{
				Code: `
interface Base {
  run: () => void;
}
interface Impl {
  run: () => Promise<void>;
}
class Impl implements Base {
  run = 42;
}
`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "voidReturnInheritedMethod", Line: 9}},
			},
			// Bug 2 regression: constructor parameter property + duplicate unannotated class property.
			{
				Code: `
interface Base {
  run: () => void;
}
class Impl implements Base {
  constructor(public run: () => Promise<void>) {}
  run = 42;
}
`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "voidReturnInheritedMethod", Line: 7}},
			},
		},
	)
}

// Bug 1 regression: under strictNullChecks: false with global Object.then,
// `unknown` maps to emptyObjectType and is thenable — must neither miss FN
// sites nor false-positive when `() => unknown` is accepted alongside `() => void`.
func TestNoMisusedPromisesStrictNullChecksFalseUnknownThenable(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.strict-with-null-checks-off.json", t, &NoMisusedPromisesRule,
		[]rule_tester.ValidTestCase{
			{
				Code: `
export {};
declare global {
  interface Object {
    then(cb: () => void): void;
  }
}
declare function run(cb: (() => void) | (() => unknown)): void;
run(async () => {});
`,
			},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code: `
export {};
declare global {
  interface Object {
    then(cb: () => void): void;
  }
}
declare function takeVoid(cb: () => void): void;
declare const fnUnknown: () => unknown;
takeVoid(fnUnknown);
const obj: { cb: () => void } = { cb: fnUnknown };
const ret: () => () => void = () => {
  return fnUnknown;
};
const v: () => void = fnUnknown;
[1, 2].filter(fnUnknown);
interface Base {
  run: () => void;
}
class Impl implements Base {
  run = fnUnknown;
}
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "voidReturnArgument", Line: 10},
					{MessageId: "voidReturnProperty", Line: 11},
					{MessageId: "voidReturnReturnValue", Line: 13},
					{MessageId: "voidReturnVariable", Line: 15},
					{MessageId: "predicate", Line: 16},
					{MessageId: "voidReturnInheritedMethod", Line: 21},
				},
			},
			{
				Code: `
export {};
declare global {
  interface Object {
    then(cb: () => void): void;
  }
}
interface Props {
  onClick: () => void;
}
declare function Btn(props: Props): any;
declare const fnUnknown: () => unknown;
const el = <Btn onClick={fnUnknown} />;
`,
				Tsx:    true,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "voidReturnAttribute", Line: 13}},
			},
		},
	)
}

func prepareNoMisusedPromisesLintPlan(tb testing.TB, fileName string, code string) *linter.LintPlan {
	tb.Helper()
	root := fixtures.GetRootDir()
	filePath := tspath.ResolvePath(root.Dir, fileName)
	fs := hostfs.NewOverlayVFS(root.FS, map[string]string{filePath: code})
	host := hostfs.CreateCompilerHost(root.Dir, fs)
	program, err := hostfs.CreateProgram(true, fs, root.Dir, "tsconfig.json", host)
	if err != nil {
		tb.Fatal(err)
	}
	sourceFile := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(filePath))
	if sourceFile == nil {
		tb.Fatalf("source file %q not loaded", filePath)
	}
	programs := []*lintprogram.Program{lintprogram.NewFromCompiler(program)}
	lintPlan, err := linter.PrepareLintPlan(linter.PrepareLintPlanOptions{
		Programs:         programs,
		TargetsByProgram: [][]string{{sourceFile.FileName().AsString()}},
		SingleThreaded:   true,
		GetRulesForFile: func(_ *ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:     NoMisusedPromisesRule.Name,
				Severity: rule.SeverityError,
				Run: func(ctx rule.RuleContext) rule.RuleListeners {
					return NoMisusedPromisesRule.Run(ctx, nil)
				},
			}}
		},
	})
	if err != nil {
		tb.Fatal(err)
	}
	return lintPlan
}

func buildObjectLiteralReturnsFixture(count int) string {
	var sb strings.Builder
	for i := range count {
		fmt.Fprintf(&sb, "export function defaults%d() { return { a: 1, b: 2, c: 3, d: 4 }; }\n", i)
	}
	return sb.String()
}

func buildFormatOverloads(overloads int) string {
	var sb strings.Builder
	for i := range overloads {
		fmt.Fprintf(&sb, "declare function format(key: %d): string;\n", i)
	}
	return sb.String()
}

func buildInferredPropertiesFixture(overloads int, property string) string {
	var sb strings.Builder
	sb.WriteString(buildFormatOverloads(overloads))
	sb.WriteString("export const columns = [\n")
	for i := range 200 {
		fmt.Fprintf(&sb, "  { id: %d, %s },\n", i, property)
	}
	sb.WriteString("];\n")
	return sb.String()
}

var nonVoidTargets = []struct{ name, declaration, use string }{
	{
		"OverloadedCall",
		"declare function put(value: unknown): void;\ndeclare function put(key: string, value: unknown): void;",
		"put(format);",
	},
	{
		"RestArgument",
		"declare function recordValues(...values: unknown[]): void;",
		"recordValues(format);",
	},
	{
		"JSXAttribute",
		"declare function Widget(props: { format: (key: 0) => string }): any;",
		"<Widget format={format} />;",
	},
}

func buildNonVoidTargetFixture(overloads int, declaration, use string) string {
	return "export {};\n" + buildFormatOverloads(overloads) + declaration + "\n" + strings.Repeat(use+"\n", 200)
}

func buildJSXObjectLiteralStyleFixture(count int) string {
	var sb strings.Builder
	sb.WriteString(`
interface StyleProps {
  a: number;
  b: number;
  c: number;
  d: number;
}
interface WidgetProps {
  style: StyleProps;
}
declare function Widget(props: WidgetProps): any;
export function renderStyles() {
  return [
`)
	for range count {
		sb.WriteString("    <Widget style={{ a: 1, b: 2, c: 3, d: 4 }} />,\n")
	}
	sb.WriteString("  ];\n}\n")
	return sb.String()
}

func buildVariadicCallbacksFixture(argType string, count int, asyncEvery int) (string, [][2]int) {
	var sb strings.Builder
	var asyncRanges [][2]int
	fmt.Fprintf(&sb, "declare function run(...handlers: Array<%s>): void;\n", argType)
	sb.WriteString("declare const syncCb: () => void;\n")
	sb.WriteString("declare const asyncCb: () => Promise<void>;\n")
	sb.WriteString("run(\n")
	for i := range count {
		if asyncEvery > 0 && i%asyncEvery == 0 {
			start := sb.Len() + 2
			sb.WriteString("  asyncCb,\n")
			asyncRanges = append(asyncRanges, [2]int{start, start + len("asyncCb")})
		} else {
			sb.WriteString("  syncCb,\n")
		}
	}
	sb.WriteString(");\n")
	return sb.String(), asyncRanges
}

func buildDecimalReturnsFixture(branches int) string {
	var sb strings.Builder
	sb.WriteString("export function pickDecimal(x: number) {\n  switch (x) {\n")
	for i := range branches {
		fmt.Fprintf(&sb, "    case %d: return %d.125;\n", i, i)
	}
	sb.WriteString("    default: return 0.5;\n  }\n}\n")
	return sb.String()
}

func buildJSXDecimalAttributesFixture(count int) string {
	var sb strings.Builder
	sb.WriteString(`
interface WidgetProps {
  opacity: number;
}
declare function Widget(props: WidgetProps): any;
export function renderOpacities() {
  return [
`)
	for i := range count {
		fmt.Fprintf(&sb, "    <Widget opacity={%d.125} />,\n", i)
	}
	sb.WriteString("  ];\n}\n")
	return sb.String()
}

func buildUntypedAnyCallsFixture(callCount int, argCount int) string {
	var sb strings.Builder
	sb.WriteString("declare const dispatch: any;\n")
	sb.WriteString("declare const x: number;\n")
	sb.WriteString("export function runUntyped() {\n")
	var argsBuf strings.Builder
	for i := range argCount {
		if i > 0 {
			argsBuf.WriteString(", ")
		}
		argsBuf.WriteString("x")
	}
	argList := argsBuf.String()
	for range callCount {
		fmt.Fprintf(&sb, "  dispatch(%s);\n", argList)
	}
	sb.WriteString("}\n")
	return sb.String()
}

func buildBooleanReturnsFixture(count int) string {
	var sb strings.Builder
	for i := range count {
		fmt.Fprintf(&sb, "export function defaults%d() { return true; }\n", i)
	}
	return sb.String()
}

func buildBooleanSwitchReturnsFixture(branches int) string {
	var sb strings.Builder
	sb.WriteString("export function pickBool(x: number) {\n  switch (x) {\n")
	for i := range branches {
		fmt.Fprintf(&sb, "    case %d: return true;\n", i)
	}
	sb.WriteString("    default: return false;\n  }\n}\n")
	return sb.String()
}

func buildJSXBooleanAttributesFixture(count int) string {
	var sb strings.Builder
	sb.WriteString(`
interface WidgetProps {
  flag: boolean;
}
declare function Widget(props: WidgetProps): any;
export function renderFlags() {
  return [
`)
	for range count {
		sb.WriteString("    <Widget flag={true} />,\n")
	}
	sb.WriteString("  ];\n}\n")
	return sb.String()
}

func buildGenericRestCallsFixture(callCount int, totalArgCount int) string {
	var sb strings.Builder
	sb.WriteString("declare function emit<T extends unknown[]>(topic: string, ...payload: T): void;\n")
	sb.WriteString("declare const value: number;\n")
	sb.WriteString("export function runEmit() {\n")
	var argsBuf strings.Builder
	argsBuf.WriteString(`"topic"`)
	for i := 1; i < totalArgCount; i++ {
		argsBuf.WriteString(", value")
	}
	argList := argsBuf.String()
	for range callCount {
		fmt.Fprintf(&sb, "  emit(%s);\n", argList)
	}
	sb.WriteString("}\n")
	return sb.String()
}

func buildFixedParamsCallsFixture(callCount int, paramCount int) string {
	var sb strings.Builder
	sb.WriteString("declare function manyFixed(")
	var argsBuf strings.Builder
	for i := range paramCount {
		if i > 0 {
			sb.WriteString(", ")
			argsBuf.WriteString(", ")
		}
		fmt.Fprintf(&sb, "p%d: number", i)
		argsBuf.WriteString("value")
	}
	sb.WriteString("): void;\n")
	sb.WriteString("declare const value: number;\n")
	sb.WriteString("export function runFixed() {\n")
	argList := argsBuf.String()
	for range callCount {
		fmt.Fprintf(&sb, "  manyFixed(%s);\n", argList)
	}
	sb.WriteString("}\n")
	return sb.String()
}

func measureBytesPerPass(runs int, fn func()) uint64 {
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for range runs {
		fn()
	}
	runtime.ReadMemStats(&after)
	return (after.TotalAlloc - before.TotalAlloc) / uint64(runs)
}

func prepareLintPassRunner(t *testing.T, fileName string, code string) func() {
	t.Helper()
	lintPlan := prepareNoMisusedPromisesLintPlan(t, fileName, code)
	var diagCount int
	runOnce := func() {
		diagCount = 0
		_, err := linter.RunLinter(linter.RunLinterOptions{
			SingleThreaded: true,
			LintPlan:       lintPlan,
			Consumer: rule.DiagnosticConsumer{
				Demand: rule.EditDemandNone,
				Report: func(_ rule.RuleDiagnostic) { diagCount++ },
			},
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	runOnce()
	if diagCount != 0 {
		t.Fatalf("%s: got %d diagnostics, want 0", fileName, diagCount)
	}
	return runOnce
}

func measureLintPassAllocs(t *testing.T, fileName string, code string) float64 {
	t.Helper()
	runOnce := prepareLintPassRunner(t, fileName, code)
	return testing.AllocsPerRun(20, runOnce)
}

func measureLintPassCost(t *testing.T, fileName string, code string) (allocs float64, bytes uint64) {
	t.Helper()
	runOnce := prepareLintPassRunner(t, fileName, code)
	return testing.AllocsPerRun(20, runOnce), measureBytesPerPass(20, runOnce)
}

func TestNoMisusedPromisesObjectLiteralAllocsAndVariadicScaling(t *testing.T) {
	// Adding overloads to a callback should not add allocations at each use.
	checkOverloads := func(t *testing.T, fileName, singleCode, overloadedCode string) {
		t.Helper()
		single := measureLintPassAllocs(t, fileName, singleCode)
		overloaded := measureLintPassAllocs(t, fileName, overloadedCode)
		if extra := overloaded - single; extra > 20 {
			t.Fatalf("32 overloads added %.1f allocs/pass over one signature (%.1f vs %.1f), want <= 20", extra, overloaded, single)
		}
	}
	for _, target := range nonVoidTargets {
		t.Run("non-void targets skip overloads/"+target.name, func(t *testing.T) {
			checkOverloads(t, "target.tsx",
				buildNonVoidTargetFixture(1, target.declaration, target.use),
				buildNonVoidTargetFixture(32, target.declaration, target.use))
		})
	}

	for _, property := range []string{"format", "render: format", "getFormatter() { return format; }"} {
		t.Run("inferred properties skip overloads/"+property, func(t *testing.T) {
			checkOverloads(t, "columns.ts", buildInferredPropertiesFixture(1, property), buildInferredPropertiesFixture(32, property))
		})
	}

	t.Run("unannotated object literal returns avoid eager object type construction", func(t *testing.T) {
		// Compare against 60 boolean-return functions in the same build so shared
		// internal/linter per-pass overhead cancels out under -gcflags/-race.
		baseAllocs := measureLintPassAllocs(t, "alloc_bool_returns.ts", buildBooleanReturnsFixture(60))
		objAllocs := measureLintPassAllocs(t, "alloc_obj_returns.ts", buildObjectLiteralReturnsFixture(60))
		// Eager GetTypeAtLocation on 60 four-property object literals added ~616 allocs/pass.
		if extra := objAllocs - baseAllocs; extra > 20 {
			t.Fatalf("60 object-literal returns added %.1f allocs/pass over boolean baseline (%.1f vs %.1f), want <= 20", extra, objAllocs, baseAllocs)
		}
	})

	t.Run("JSX object literal attributes avoid eager object type construction", func(t *testing.T) {
		baseAllocs := measureLintPassAllocs(t, "alloc_jsx_flags.tsx", buildJSXBooleanAttributesFixture(60))
		objAllocs := measureLintPassAllocs(t, "alloc_jsx_style.tsx", buildJSXObjectLiteralStyleFixture(60))
		// Eager GetTypeAtLocation on 60 four-property JSX object literals added ~616 allocs/pass.
		if extra := objAllocs - baseAllocs; extra > 20 {
			t.Fatalf("60 JSX style object literals added %.1f allocs/pass over boolean baseline (%.1f vs %.1f), want <= 20", extra, objAllocs, baseAllocs)
		}
	})

	t.Run("unannotated decimal returns avoid numeric literal parsing queries", func(t *testing.T) {
		baseAllocs := measureLintPassAllocs(t, "alloc_bool_switch.ts", buildBooleanSwitchReturnsFixture(256))
		decAllocs := measureLintPassAllocs(t, "alloc_decimal_returns.ts", buildDecimalReturnsFixture(256))
		// Eager returnsThenable on 256 decimal literals added ~254 allocs/pass.
		if extra := decAllocs - baseAllocs; extra > 20 {
			t.Fatalf("256 decimal-literal returns added %.1f allocs/pass over boolean baseline (%.1f vs %.1f), want <= 20", extra, decAllocs, baseAllocs)
		}
	})

	t.Run("JSX decimal attributes avoid numeric literal parsing allocations", func(t *testing.T) {
		baseAllocs := measureLintPassAllocs(t, "alloc_jsx_bool_256.tsx", buildJSXBooleanAttributesFixture(256))
		decAllocs := measureLintPassAllocs(t, "alloc_jsx_decimals.tsx", buildJSXDecimalAttributesFixture(256))
		if extra := decAllocs - baseAllocs; extra > 20 {
			t.Fatalf("256 JSX decimal attributes added %.1f allocs/pass over boolean baseline (%.1f vs %.1f), want <= 20", extra, decAllocs, baseAllocs)
		}
	})

	t.Run("untyped any calls with 9 arguments avoid pre-signature buffer allocations", func(t *testing.T) {
		smallAllocs, smallBytes := measureLintPassCost(t, "alloc_any_2_args.ts", buildUntypedAnyCallsFixture(60, 2))
		largeAllocs, largeBytes := measureLintPassCost(t, "alloc_any_9_args.ts", buildUntypedAnyCallsFixture(60, 9))
		if extraAllocs := largeAllocs - smallAllocs; extraAllocs > 20 {
			t.Fatalf("60 untyped 9-arg calls added %.1f allocs/pass over 2-arg baseline (%.1f vs %.1f), want <= 20", extraAllocs, largeAllocs, smallAllocs)
		}
		// Eager buffer allocation added ~5,280 B/pass (60 * 88 B) over the 2-arg control.
		if largeBytes > smallBytes+512 {
			t.Fatalf("60 untyped 9-arg calls allocated %d B/pass vs %d B/pass for 2-arg baseline, want delta <= 512 B", largeBytes, smallBytes)
		}
	})

	t.Run("untyped any call with 2048 arguments avoids pre-signature buffer allocations", func(t *testing.T) {
		smallAllocs, smallBytes := measureLintPassCost(t, "alloc_any_1call_2_args.ts", buildUntypedAnyCallsFixture(1, 2))
		largeAllocs, largeBytes := measureLintPassCost(t, "alloc_any_2048_args.ts", buildUntypedAnyCallsFixture(1, 2048))
		if extraAllocs := largeAllocs - smallAllocs; extraAllocs > 20 {
			t.Fatalf("2048-arg untyped call added %.1f allocs/pass over 2-arg baseline (%.1f vs %.1f), want <= 20", extraAllocs, largeAllocs, smallAllocs)
		}
		// Eager buffer allocation added ~20,480 B/pass over the 2-arg control.
		if largeBytes > smallBytes+512 {
			t.Fatalf("2048-arg untyped call allocated %d B/pass vs %d B/pass for 2-arg baseline, want delta <= 512 B", largeBytes, smallBytes)
		}
	})

	t.Run("generic rest parameter calls grow buffers only through inspected fixed parameters", func(t *testing.T) {
		small9Allocs, small9Bytes := measureLintPassCost(t, "alloc_generic_rest_60x2.ts", buildGenericRestCallsFixture(60, 2))
		large9Allocs, large9Bytes := measureLintPassCost(t, "alloc_generic_rest_60x9.ts", buildGenericRestCallsFixture(60, 9))
		if extraAllocs := large9Allocs - small9Allocs; extraAllocs > 20 {
			t.Fatalf("60 generic-rest 9-arg calls added %.1f allocs/pass over 2-arg baseline (%.1f vs %.1f), want <= 20", extraAllocs, large9Allocs, small9Allocs)
		}
		// Eager full-arity sizing added ~5,760 B/pass over the 2-arg control.
		if large9Bytes > small9Bytes+512 {
			t.Fatalf("60 generic-rest 9-arg calls allocated %d B/pass vs %d B/pass for 2-arg baseline, want delta <= 512 B", large9Bytes, small9Bytes)
		}

		small2048Allocs, small2048Bytes := measureLintPassCost(t, "alloc_generic_rest_1x2.ts", buildGenericRestCallsFixture(1, 2))
		large2048Allocs, large2048Bytes := measureLintPassCost(t, "alloc_generic_rest_1x2048.ts", buildGenericRestCallsFixture(1, 2048))
		if extraAllocs := large2048Allocs - small2048Allocs; extraAllocs > 20 {
			t.Fatalf("2048-arg generic-rest call added %.1f allocs/pass over 2-arg baseline (%.1f vs %.1f), want <= 20", extraAllocs, large2048Allocs, small2048Allocs)
		}
		// Eager full-arity sizing added ~20,480 B/pass over the 2-arg control.
		if large2048Bytes > small2048Bytes+512 {
			t.Fatalf("2048-arg generic-rest call allocated %d B/pass vs %d B/pass for 2-arg baseline, want delta <= 512 B", large2048Bytes, small2048Bytes)
		}
	})

	t.Run("fixed parameter signatures reserve state buffers once per call", func(t *testing.T) {
		base8Allocs, base8Bytes := measureLintPassCost(t, "alloc_fixed_60x8.ts", buildFixedParamsCallsFixture(60, 8))
		fixed33Allocs, fixed33Bytes := measureLintPassCost(t, "alloc_fixed_60x33.ts", buildFixedParamsCallsFixture(60, 33))
		// One upfront reservation per slice across 60 calls adds 120 allocs (20,160 B),
		// whereas incremental 8->16->32->33 doubling added 360 allocs (46,080 B).
		if extraAllocs := fixed33Allocs - base8Allocs; extraAllocs > 130 {
			t.Fatalf("60 33-param calls added %.1f allocs/pass over 8-param baseline (%.1f vs %.1f), want <= 130", extraAllocs, fixed33Allocs, base8Allocs)
		}
		if fixed33Bytes > base8Bytes+22000 {
			t.Fatalf("60 33-param calls allocated %d B/pass vs %d B/pass for 8-param baseline, want delta <= 22000 B", fixed33Bytes, base8Bytes)
		}
	})

	t.Run("2048 variadic async callbacks allowed without quadratic scan", func(t *testing.T) {
		code, _ := buildVariadicCallbacksFixture("() => Promise<void>", 2048, 1)
		lintPlan := prepareNoMisusedPromisesLintPlan(t, "variadic_2048_async.ts", code)
		var diagCount int
		_, err := linter.RunLinter(linter.RunLinterOptions{
			SingleThreaded: true,
			LintPlan:       lintPlan,
			Consumer: rule.DiagnosticConsumer{
				Demand: rule.EditDemandNone,
				Report: func(_ rule.RuleDiagnostic) { diagCount++ },
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if diagCount != 0 {
			t.Fatalf("got %d diagnostics, want 0", diagCount)
		}
	})

	t.Run("512 variadic void callbacks report exact async positions", func(t *testing.T) {
		code, wantRanges := buildVariadicCallbacksFixture("() => void", 512, 64)
		lintPlan := prepareNoMisusedPromisesLintPlan(t, "variadic_512_void.ts", code)
		var gotRanges [][2]int
		_, err := linter.RunLinter(linter.RunLinterOptions{
			SingleThreaded: true,
			LintPlan:       lintPlan,
			Consumer: rule.DiagnosticConsumer{
				Demand: rule.EditDemandNone,
				Report: func(d rule.RuleDiagnostic) {
					if d.Message.Id != "voidReturnArgument" {
						t.Errorf("unexpected message id %q", d.Message.Id)
					}
					r := [2]int{d.Range.Pos(), d.Range.End()}
					if gotText := code[r[0]:r[1]]; gotText != "asyncCb" {
						t.Errorf("reported range %v points to %q, want \"asyncCb\"", r, gotText)
					}
					gotRanges = append(gotRanges, r)
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(wantRanges) != 8 {
			t.Fatalf("fixture generated %d expected ranges, want 8", len(wantRanges))
		}
		if !reflect.DeepEqual(gotRanges, wantRanges) {
			t.Fatalf("reported ranges = %v, want exact asyncCb ranges %v", gotRanges, wantRanges)
		}
	})

	t.Run("512 generic variadic void callbacks report exact async positions", func(t *testing.T) {
		var sb strings.Builder
		var wantRanges [][2]int
		sb.WriteString("declare function runGeneric<T extends () => unknown>(...handlers: T[]): void;\n")
		sb.WriteString("declare const syncCb: () => void;\n")
		sb.WriteString("declare const asyncCb: () => Promise<void>;\n")
		sb.WriteString("runGeneric<() => void>(\n")
		for i := range 512 {
			if i%128 == 0 {
				start := sb.Len() + 2
				sb.WriteString("  asyncCb,\n")
				wantRanges = append(wantRanges, [2]int{start, start + len("asyncCb")})
			} else {
				sb.WriteString("  syncCb,\n")
			}
		}
		sb.WriteString(");\n")
		sb.WriteString("runGeneric<() => Promise<void>>(asyncCb, asyncCb, asyncCb, asyncCb);\n")
		code := sb.String()

		lintPlan := prepareNoMisusedPromisesLintPlan(t, "variadic_512_generic.ts", code)
		var gotRanges [][2]int
		_, err := linter.RunLinter(linter.RunLinterOptions{
			SingleThreaded: true,
			LintPlan:       lintPlan,
			Consumer: rule.DiagnosticConsumer{
				Demand: rule.EditDemandNone,
				Report: func(d rule.RuleDiagnostic) {
					if d.Message.Id != "voidReturnArgument" {
						t.Errorf("unexpected message id %q", d.Message.Id)
					}
					r := [2]int{d.Range.Pos(), d.Range.End()}
					if gotText := code[r[0]:r[1]]; gotText != "asyncCb" {
						t.Errorf("reported range %v points to %q, want \"asyncCb\"", r, gotText)
					}
					gotRanges = append(gotRanges, r)
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(wantRanges) != 4 {
			t.Fatalf("fixture generated %d expected ranges, want 4", len(wantRanges))
		}
		if !reflect.DeepEqual(gotRanges, wantRanges) {
			t.Fatalf("reported ranges = %v, want exact asyncCb ranges %v", gotRanges, wantRanges)
		}
	})
}

func runNoMisusedPromisesBenchmark(b *testing.B, fileName string, code string) {
	b.Helper()
	lintPlan := prepareNoMisusedPromisesLintPlan(b, fileName, code)
	// One initial warm-up pass mirrors single-threaded steady-state rule benchmarks.
	if _, err := linter.RunLinter(linter.RunLinterOptions{
		SingleThreaded: true,
		LintPlan:       lintPlan,
		Consumer: rule.DiagnosticConsumer{
			Demand: rule.EditDemandNone,
			Report: func(_ rule.RuleDiagnostic) {},
		},
	}); err != nil {
		b.Fatal(err)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, err := linter.RunLinter(linter.RunLinterOptions{
			SingleThreaded: true,
			LintPlan:       lintPlan,
			Consumer: rule.DiagnosticConsumer{
				Demand: rule.EditDemandNone,
				Report: func(_ rule.RuleDiagnostic) {},
			},
		})
		if err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkNoMisusedPromises(b *testing.B) {
	for _, target := range nonVoidTargets {
		b.Run("NonVoid"+target.name, func(b *testing.B) {
			runNoMisusedPromisesBenchmark(b, "target.tsx", buildNonVoidTargetFixture(32, target.declaration, target.use))
		})
	}

	b.Run("InferredProperties", func(b *testing.B) {
		runNoMisusedPromisesBenchmark(b, "columns.ts", buildInferredPropertiesFixture(32, "format"))
	})

	b.Run("JSXLiteralPropsAndReturns", func(b *testing.B) {
		var sb strings.Builder
		sb.WriteString(`
interface WidgetProps {
  id: string;
  width: number;
  disabled: boolean;
  fallback: string | null;
  tag: string;
  onAction?: () => void;
}
declare function Widget(props: WidgetProps): any;
export function renderAll(items: string[]) {
  const mapped = items.map(item => {
    if (!item) {
      return null;
    }
    return "row";
  });
  return [
    mapped,
`)
		for i := range 120 {
			fmt.Fprintf(&sb, "    <Widget id={%q} width={%d} disabled={%v} fallback={null} tag={`t-${%d}`} />,\n",
				fmt.Sprintf("w-%d", i), i*10, i%2 == 0, i)
		}
		sb.WriteString("  ];\n}\n")
		runNoMisusedPromisesBenchmark(b, "bench_jsx_literals.tsx", sb.String())
	})

	b.Run("OverloadedAndOptionalCalls", func(b *testing.B) {
		var sb strings.Builder
		sb.WriteString(`
interface Dispatcher {
  (): void;
  (event: string): void;
  (event: string, payload: number, onDone?: () => void): void;
  (event: string, payload: string, onDone?: () => void): void;
  (event: string, payload: boolean, onDone?: () => void): void;
  (event: string, payload: unknown, meta?: object, onDone?: () => Promise<void>): void;
}
class Worker {
  constructor();
  constructor(name: string, onInit?: () => void);
  constructor(_name?: string, _onInit?: () => void) {}
}
declare const dispatch: Dispatcher;
export function runAll(ev: string, num: number, str: string, flag: boolean) {
`)
		for range 80 {
			sb.WriteString("  dispatch();\n")
			sb.WriteString("  new Worker();\n")
			sb.WriteString("  dispatch(ev, num);\n")
			sb.WriteString("  dispatch(ev, str);\n")
			sb.WriteString("  dispatch(ev, flag);\n")
		}
		sb.WriteString("}\n")
		runNoMisusedPromisesBenchmark(b, "bench_overloads.ts", sb.String())
	})

	b.Run("ObjectLiteralReturns60", func(b *testing.B) {
		runNoMisusedPromisesBenchmark(b, "bench_obj_returns.ts", buildObjectLiteralReturnsFixture(60))
	})

	b.Run("JSXObjectLiteralStyle60", func(b *testing.B) {
		runNoMisusedPromisesBenchmark(b, "bench_jsx_obj_style.tsx", buildJSXObjectLiteralStyleFixture(60))
	})

	b.Run("VariadicAsyncCallbacks2048", func(b *testing.B) {
		code, _ := buildVariadicCallbacksFixture("() => Promise<void>", 2048, 1)
		runNoMisusedPromisesBenchmark(b, "bench_variadic_async_2048.ts", code)
	})

	b.Run("VariadicVoidCallbacks512", func(b *testing.B) {
		code, _ := buildVariadicCallbacksFixture("() => void", 512, 0)
		runNoMisusedPromisesBenchmark(b, "bench_variadic_void_512.ts", code)
	})

	b.Run("DecimalReturns256", func(b *testing.B) {
		runNoMisusedPromisesBenchmark(b, "bench_decimal_returns_256.ts", buildDecimalReturnsFixture(256))
	})

	b.Run("UntypedAny9Args60Calls", func(b *testing.B) {
		runNoMisusedPromisesBenchmark(b, "bench_untyped_any_9.ts", buildUntypedAnyCallsFixture(60, 9))
	})

	b.Run("UntypedAny2048Args", func(b *testing.B) {
		runNoMisusedPromisesBenchmark(b, "bench_untyped_any_2048.ts", buildUntypedAnyCallsFixture(1, 2048))
	})

	b.Run("GenericRest9Args60Calls", func(b *testing.B) {
		runNoMisusedPromisesBenchmark(b, "bench_generic_rest_9.ts", buildGenericRestCallsFixture(60, 9))
	})

	b.Run("GenericRest2048Args", func(b *testing.B) {
		runNoMisusedPromisesBenchmark(b, "bench_generic_rest_2048.ts", buildGenericRestCallsFixture(1, 2048))
	})

	b.Run("FixedParams17Calls60", func(b *testing.B) {
		runNoMisusedPromisesBenchmark(b, "bench_fixed_17.ts", buildFixedParamsCallsFixture(60, 17))
	})

	b.Run("FixedParams33Calls60", func(b *testing.B) {
		runNoMisusedPromisesBenchmark(b, "bench_fixed_33.ts", buildFixedParamsCallsFixture(60, 33))
	})

	b.Run("FixedParams65Calls60", func(b *testing.B) {
		runNoMisusedPromisesBenchmark(b, "bench_fixed_65.ts", buildFixedParamsCallsFixture(60, 65))
	})
}

func TestNoMisusedPromisesComputedArrayPredicates(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoMisusedPromisesRule,
		[]rule_tester.ValidTestCase{
			{Code: `
export {};
declare const method: 'filter';
const xs = [1];
(xs[method])(async () => false);
`},
			{Code: `
export {};
const methods: { pick: 'some' | 'map' } = { pick: 'some' };
function change(m: typeof methods) { m.pick = 'map'; }
change(methods);
const xs = [1];
xs[methods.pick](async () => false);
`},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code: `
export {};
const methods = { pick: 'filter' } as const;
const key = methods.pick;
const xs = [1];
xs[key](async () => false);
`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "predicate", Line: 6}},
			},
			{
				Code: `
export {};
const methods = ['filter'] as const;
const xs = [1];
xs[methods[0]](async () => false);
`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "predicate", Line: 5}},
			},
			{
				Code: `
export {};
const xs = [1];
(xs.filter)(async () => false);
`,
				Errors: []rule_tester.InvalidTestCaseError{{MessageId: "predicate", Line: 4}},
			},
		},
	)
}

func TestNoMisusedPromisesMalformedArrayRestDoesNotPanic(t *testing.T) {
	rootDir := fixtures.GetRootDir()
	filePath := tspath.ResolvePath(rootDir.Dir, "no_lib_malformed_array.ts")
	tsconfigPath := tspath.ResolvePath(rootDir.Dir, "tsconfig.no-lib.json")
	code := `
interface Array { self(): this; }
interface Function {}
interface Object {}
interface Boolean {}
interface Number {}
interface String {}
interface RegExp {}
interface IArguments {}
interface PromiseLike<T> { then<TResult1 = T>(onfulfilled?: ((value: T) => TResult1) | null): PromiseLike<TResult1>; }
interface Promise<T> extends PromiseLike<T> {}

declare function takeRaw(...args: Array): void;
declare function takeElem(...args: (() => void)[]): void;
declare const asyncCb: () => Promise<void>;
takeRaw(asyncCb);
takeElem(asyncCb);
`
	fs := hostfs.NewOverlayVFS(rootDir.FS, map[string]string{
		tsconfigPath: `{"compilerOptions":{"noLib":true,"strict":true,"types":[]},"files":["no_lib_malformed_array.ts"]}`,
		filePath:     code,
	})
	compilerProgram, err := hostfs.CreateProgram(true, fs, rootDir.Dir, "tsconfig.no-lib.json", hostfs.CreateCompilerHost(rootDir.Dir, fs))
	if err != nil {
		t.Fatalf("CreateProgram failed: %v", err)
	}

	var diagnostics []rule.RuleDiagnostic
	linter.LintSingleFile(linter.LintSingleFileOptions{
		Program:     lintprogram.NewFromCompiler(compilerProgram),
		File:        filePath,
		HasTypeInfo: true,
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:             NoMisusedPromisesRule.Name,
				Severity:         rule.SeverityError,
				RequiresTypeInfo: NoMisusedPromisesRule.RequiresTypeInfo,
				Run: func(ctx rule.RuleContext) rule.RuleListeners {
					return NoMisusedPromisesRule.Run(ctx, nil)
				},
			}}
		},
		Consumer: rule.DiagnosticConsumer{
			Demand: rule.EditDemandNone,
			Report: func(d rule.RuleDiagnostic) {
				diagnostics = append(diagnostics, d)
			},
		},
	})
	if len(diagnostics) != 0 {
		t.Fatalf("expected 0 diagnostics, got %d: %#v", len(diagnostics), diagnostics)
	}
}

func TestNoMisusedPromisesArrayPredicateOrderingAndOptions(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoMisusedPromisesRule,
		[]rule_tester.ValidTestCase{
			// checksConditionals: false disables array predicate checking while keeping argument checks.
			{
				Code:    `[1, 2].filter(async () => true);`,
				Options: map[string]any{"checksConditionals": false, "checksVoidReturn": true},
			},
			// checksVoidReturn: false disables argument checking while keeping array predicate checks.
			{
				Code: `
declare function takeVoid(cb: () => void): void;
takeVoid(async () => {});
`,
				Options: map[string]any{"checksConditionals": true, "checksVoidReturn": false},
			},
		},
		[]rule_tester.InvalidTestCase{
			// checksConditionals: true with checksVoidReturn: false still runs array predicates on CallExpression.
			{
				Code:    `[1, 2].filter(async () => true);`,
				Options: map[string]any{"checksConditionals": true, "checksVoidReturn": false},
				Errors:  []rule_tester.InvalidTestCaseError{{MessageId: "predicate", Line: 1}},
			},
			// Chained array predicates preserve exact AST pre-order emission order
			// (outer .some CallExpression before inner .filter CallExpression).
			{
				Code: `
[1, 2]
  .filter(async () => true)
  .some(async () => false);
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "predicate", Line: 4},
					{MessageId: "predicate", Line: 3},
				},
			},
			// Single call triggering both voidReturnArgument and predicate emits voidReturnArgument before predicate.
			{
				Code: `
export {};
declare global {
  interface Array<T> {
    filter(cb: () => void): T[];
  }
}
[1, 2].filter(async () => {});
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "voidReturnArgument", Line: 8},
					{MessageId: "predicate", Line: 8},
				},
			},
		},
	)
}

func TestNoMisusedPromisesSigAllNonFnOptionalRestAndLiterals(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoMisusedPromisesRule,
		[]rule_tester.ValidTestCase{
			// Clean non-generic signatures with literals, omitted optionals, rest arrays, and spreads.
			{
				Code: `
declare function log(level: string, ...items: unknown[]): void;
declare function fmt(a: string, b?: number, c?: boolean): void;
declare const s: string;
declare const n: number;
declare const rest: string[];
declare const asyncCb: () => Promise<void>;
log("info", s);
log("warn", s, n, asyncCb);
log(s, ...rest);
fmt("a", n);
fmt(s);
fmt(s, n, true);
`,
			},
			// Conditional unions with nullish/primitive/plain-object constituents are not always thenable.
			{
				Code: `
interface Plain { value: number }
declare const pOrUndef: Promise<number> | undefined;
declare const pOrNull: Promise<number> | null;
declare const pOrStr: Promise<number> | string;
declare const pOrPlain: Promise<number> | Plain;
declare const flag: boolean;
declare const count: number;
declare const text: string;
declare const big: bigint;
declare const anyVal: any;
declare const voidVal: void;
if (pOrUndef) {}
if (pOrUndef) {}
if (pOrNull) {}
if (pOrStr) {}
if (pOrPlain) {}
if (pOrPlain) {}
if (flag) {}
if (count) {}
if (text) {}
if (big) {}
if (anyVal) {}
if (voidVal) {}
`,
			},
			// Unannotated object literals with multiple callable properties and methods.
			{
				Code: `
declare const asyncCb: () => Promise<void>;
const bag = {
  a: asyncCb,
  b: async () => {},
  asyncCb,
  async m1() {},
  async m2() {},
};
void bag;
`,
			},
		},
		[]rule_tester.InvalidTestCase{
			// Optional void callback: initial omitted/literal calls must NOT falsely cache sigAllNonFn.
			{
				Code: `
declare function withOptVoid(tag: string, cb?: () => void): void;
declare const s: string;
withOptVoid(s);
withOptVoid("lit");
withOptVoid("lit", async () => {});
withOptVoid(s, async () => {});
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "voidReturnArgument", Line: 6},
					{MessageId: "voidReturnArgument", Line: 7},
				},
			},
			// Rest array of void callbacks: initial short call must NOT falsely cache sigAllNonFn.
			{
				Code: `
declare function withRestVoid(tag: string, ...cbs: Array<() => void>): void;
declare const s: string;
withRestVoid(s);
withRestVoid("lit", 1 as any);
withRestVoid(s, async () => {});
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "voidReturnArgument", Line: 6},
				},
			},
			// Tuple rest containing a void callback: initial short call must NOT falsely cache sigAllNonFn.
			{
				Code: `
declare function withTupleVoid(tag: string, ...rest: [number, () => void]): void;
declare const s: string;
withTupleVoid(s);
withTupleVoid(s, 1, async () => {});
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "voidReturnArgument", Line: 5},
				},
			},
			// Leading void param skipped by literal on first call must still fire on second call.
			{
				Code: `
declare function firstVoid(cb: () => void, tag: string): void;
declare const s: string;
firstVoid(1 as any, s);
firstVoid(async () => {}, s);
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "voidReturnArgument", Line: 5},
				},
			},
			// Union where EVERY constituent is thenable still reports conditional.
			{
				Code: `
interface CustomThenable {
  then(onfulfilled: (v: number) => void): void;
}
declare const both: Promise<number> | CustomThenable;
if (both) {}
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "conditional", Line: 6},
				},
			},
			// Global String.then augmentation is still caught in conditionals.
			{
				Code: `
export {};
declare global {
  interface String {
    then(cb: () => void): void;
  }
}
declare const text: string;
if (text) {}
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "conditional", Line: 9},
				},
			},
			// Generic T whose constraint expands to Promise | Record<string, string>
			// must not cache typeNoThen[T] after checking x: T, because T itself inside
			// y: T | Promise<string> resolves a synthetic union `then` property.
			{
				Code: `
function check<T extends Promise<number> | Record<string, string>>(
  x: T,
  y: T | Promise<string>,
) {
  if (y) {}
  if (x) {}
  if (y) {}
}
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "conditional", Line: 6},
					{MessageId: "conditional", Line: 8},
				},
			},
			// Augmented ReadonlyArray<T> index 0 returning () => void must still report
			// on repeated calls to rest-parameter functions (never cached in sigAllNonFn).
			{
				Code: `
export {};
declare global {
  interface ReadonlyArray<T> {
    0: T & (() => void);
  }
}
declare function run(...items: readonly unknown[]): void;
run(async () => {});
run(async () => {});
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "voidReturnArgument", Line: 9},
					{MessageId: "voidReturnArgument", Line: 10},
				},
			},
			// Prior outside call with omitted optional arg must not cause sigAllNonFn to
			// bypass control-flow narrowing of signature's own parameter inside its body.
			{
				Code: `
declare const input: string;
declare function isHandler(fn: unknown): fn is typeof run;
run(input);
function run(value: string, cb?: unknown): void {
  if (isHandler(cb)) {
    cb(value, async () => {});
  }
}
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "voidReturnArgument", Line: 7},
				},
			},
			// Prior outside call with literal arg must not cause sigAllNonFn to bypass
			// control-flow narrowing of signature's own parameter inside its body.
			{
				Code: `
declare const input: string;
declare function isHandler(fn: unknown): fn is typeof run;
run(input, false);
function run(value: string, cb?: unknown): void {
  if (isHandler(cb)) {
    cb(value, async () => {});
  }
}
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "voidReturnArgument", Line: 7},
				},
			},
			// Reverse order: inside call before outside call must neither miss the
			// narrowed call nor poison sigAllNonFn for later outside calls.
			{
				Code: `
declare const input: string;
declare function isHandler(fn: unknown): fn is typeof run;
function run(value: string, cb?: unknown): void {
  if (isHandler(cb)) {
    cb(value, async () => {});
  }
}
run(input);
function runVoid(value: string, cb?: (() => void) | string): void {
  if (typeof cb === 'string') {
    runVoid(value, cb);
  }
}
runVoid(input, async () => {});
`,
				Errors: []rule_tester.InvalidTestCaseError{
					{MessageId: "voidReturnArgument", Line: 6},
					{MessageId: "voidReturnArgument", Line: 15},
				},
			},
		},
	)
}
