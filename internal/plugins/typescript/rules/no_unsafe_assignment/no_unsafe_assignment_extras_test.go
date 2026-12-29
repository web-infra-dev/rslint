package no_unsafe_assignment

import (
	"testing"

	"github.com/web-infra-dev/rslint/internal/plugins/typescript/rules/fixtures"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestNoUnsafeAssignmentFastPathExtras(t *testing.T) {
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoUnsafeAssignmentRule, []rule_tester.ValidTestCase{
		// Guaranteed non-any / non-TypeReference expressions across all sender positions.
		{
			Code: `
declare const anyVal: any;
const nested = {
  str: 'hello',
  noSub: ` + "`plain`" + `,
  num: 42,
  big: 42n,
  t: true,
  f: false,
  n: null,
  typeOf: typeof anyVal,
  deleted: delete (anyVal as { a?: number }).a,
  voided: void anyVal,
  arrow: () => anyVal,
  fn: function () { return anyVal; },
  nested: { a: (1), b: (({ c: true })) },
};
const paren = (('hello'));
const spreadString = [...'abc', ...` + "`plain`" + `];
class Box {
  a = 'hello';
  b = { c: () => anyVal };
  d = void 0;
}
function withDefaults(a = 'x', b = { c: 1 }, c = () => anyVal) {
  return [a, b, c];
}
      `,
		},
		// JSX attributes with guaranteed safe expressions.
		{
			Code: `
type Props = {
  str: string;
  num: number;
  flag: boolean;
  cb: () => void;
  style: { color: string };
};
declare function Foo(props: Props): never;
<Foo str="ok" num={1} flag={true} cb={() => {}} style={{ color: 'red' }} />;
      `,
			Tsx: true,
		},
		// strictNullChecks: false — assigning null or void 0 directly is still safe.
		{
			Code: `
const a = null;
let b = null;
const c = void 0;
let d = void 0;
const obj: { a: string; b: string } = { a: (null), b: (void 0) };
class C {
  x = null;
  y = void 0;
}
      `,
			TSConfig: "tsconfig.unstrict.json",
		},
	}, []rule_tester.InvalidTestCase{
		// JSDoc @type {any} / @satisfies casts in JS files must never be skipped.
		{
			Code: `
const a = /** @type {any} */ ("foo");
const b = /** @type {any} */ ({ x: 1 });
const c = /** @type {any} */ (() => {});
const d = /** @type {any} */ (function () {});
const e = /** @satisfies {MissingType} */ ("foo");
const obj = {
  p1: /** @type {any} */ ("foo"),
  p2: /** @type {any} */ ({ x: 1 }),
  p3: (/** @type {any} */ ("bar")),
};
let assigned = '';
assigned = /** @type {any} */ ("baz");
class Holder {
  prop = /** @type {any} */ ("qux");
}
      `,
			FileName: "jsdoc-cast.js",
			TSConfig: "tsconfig.allowJs.json",
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "anyAssignment", Line: 2},
				{MessageId: "anyAssignment", Line: 3},
				{MessageId: "anyAssignment", Line: 4},
				{MessageId: "anyAssignment", Line: 5},
				{MessageId: "anyAssignment", Line: 6},
				{MessageId: "anyAssignment", Line: 8},
				{MessageId: "anyAssignment", Line: 9},
				{MessageId: "anyAssignment", Line: 10},
				{MessageId: "anyAssignment", Line: 13},
				{MessageId: "anyAssignment", Line: 15},
			},
		},
		// Unparenthesized JSDoc @satisfies on variable declaration and object property
		// must also never be skipped.
		{
			Code: `
/** @satisfies {MissingType} */
const f = "foo";
const obj = {
  /** @satisfies {MissingType} */
  p: "foo",
};
      `,
			FileName: "jsdoc-satisfies.js",
			TSConfig: "tsconfig.allowJs.json",
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "anyAssignment", Line: 3},
				{MessageId: "anyAssignment", Line: 6},
			},
		},
		// TS2590 template-literal cross-product overflow returns errorType (TypeFlagsAny).
		{
			Code: `
type Digit = '0' | '1' | '2' | '3' | '4' | '5' | '6' | '7' | '8' | '9';
declare const d: Digit;
const x: ` + "`${string}_`" + ` = ` + "`${d}${d}${d}${d}${d}_`" + `;
const obj: { a: ` + "`${string}_`" + ` } = { a: ` + "`${d}${d}${d}${d}${d}_`" + ` };
const spread = [...` + "`${d}${d}${d}${d}${d}_`" + `] as const;
      `,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "anyAssignment", Line: 4},
				{MessageId: "anyAssignment", Line: 5},
				{MessageId: "unsafeArraySpread", Line: 6},
			},
		},
		// Nested object literal containing any must still report on the inner property.
		{
			Code: `
declare const anyVal: any;
const x = { a: { b: anyVal } };
let y: { a: { b: number } };
y = { a: { b: anyVal } };
class C {
  z = { a: { b: anyVal } };
}
      `,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "anyAssignment", Line: 3, Column: 18, EndColumn: 27},
				{MessageId: "anyAssignment", Line: 5, Column: 12, EndColumn: 21},
				{MessageId: "anyAssignment", Line: 7, Column: 14, EndColumn: 23},
			},
		},
		// Object literal containing SpreadAssignment must never be skipped.
		{
			Code: `
declare const anyVal: any;
const a = { a: { ...anyVal } };
const b = { ...anyVal };
let c: { x: number };
c = { ...anyVal };
class D {
  p = { ...anyVal };
}
      `,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "anyAssignment", Line: 3, Column: 13, EndColumn: 29},
				{MessageId: "anyAssignment", Line: 4, Column: 7, EndColumn: 24},
				{MessageId: "anyAssignment", Line: 6, Column: 1, EndColumn: 18},
				{MessageId: "anyAssignment", Line: 8, Column: 3, EndColumn: 21},
			},
		},
		// ArrayLiteralExpression containing any produces Array<any> (TypeReference) and must never be skipped.
		{
			Code: `
declare const anyVal: any;
const a: { list: string[] } = { list: [anyVal] };
const b: string[] = [anyVal];
let c: string[];
c = [anyVal];
class D {
  list: string[] = [anyVal];
}
      `,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeAssignment", Line: 3},
				{MessageId: "unsafeAssignment", Line: 4},
				{MessageId: "unsafeAssignment", Line: 6},
				{MessageId: "unsafeAssignment", Line: 8},
			},
		},
		// JSX attributes with nested object any, spread any, or array spread any.
		{
			Code: `
type Props = {
  nested: { b: number };
  spread: { b: number };
  items: string[];
};
declare function Foo(props: Props): never;
declare const anyVal: any;
<Foo nested={{ b: anyVal }} spread={{ ...anyVal }} items={[...anyVal]} />;
      `,
			Tsx: true,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "anyAssignment", Line: 9},
				{MessageId: "anyAssignment", Line: 9},
				{MessageId: "unsafeArraySpread", Line: 9},
			},
		},
		// Shadowed undefined is an Identifier and must never be skipped.
		{
			Code: `
function f(undefined: any) {
  const a = undefined;
  const obj = { a: undefined };
  return [a, obj];
}
      `,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "anyAssignment", Line: 3},
				{MessageId: "anyAssignment", Line: 4},
			},
		},
		// Under strictNullChecks: false, mutable variables initialized with null/void 0 widen to any on read.
		{
			Code: `
let a = null;
const b = a;
let c = void 0;
const d = c;
      `,
			TSConfig: "tsconfig.unstrict.json",
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "anyAssignment", Line: 3},
				{MessageId: "anyAssignment", Line: 5},
			},
		},
		// Destructuring from non-spread object literals must still inspect senderType.
		{
			Code: `
declare const anyVal: any;
const { a } = { a: anyVal };
let b: number;
({ b } = { b: anyVal });
function f({ c } = { c: anyVal }) {
  return c;
}
const { d: { e } = { e: anyVal } } = {};
      `,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeObjectPattern", Line: 3},
				{MessageId: "anyAssignment", Line: 3},
				{MessageId: "unsafeObjectPattern", Line: 5},
				{MessageId: "anyAssignment", Line: 5},
				{MessageId: "unsafeObjectPattern", Line: 6},
				{MessageId: "anyAssignment", Line: 6},
				{MessageId: "unsafeObjectPattern", Line: 9},
				{MessageId: "anyAssignment", Line: 9},
			},
		},
		// Inside a `with` statement, tsgo returns errorType for every expression.
		{
			Code: `
with ({}) {
  const x = 'foo';
  const y = -1;
  const z = void 0;
  const obj = { a: 1 };
}
      `,
			FileName: "with-stmt.js",
			TSConfig: "tsconfig.allowJs.json",
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "anyAssignment", Line: 3},
				{MessageId: "anyAssignment", Line: 4},
				{MessageId: "anyAssignment", Line: 5},
				{MessageId: "anyAssignment", Line: 6},
				{MessageId: "anyAssignment", Line: 6},
			},
		},
		// JSDoc casts on prefix unary, void, and nested pure object literals must never be skipped.
		{
			Code: `
const obj1 = {
  /** @satisfies {MissingType} */
  p: "foo",
  nested: { b: 2 },
};
const obj2 = {
  a: 1,
  b: /** @type {any} */ ({ c: 2 }),
};
const obj3 = {
  a: /** @type {any} */ (-1),
  b: /** @type {any} */ (void 0),
};
const x = /** @type {any} */ (-1);
const y = /** @type {any} */ (void 0);
      `,
			FileName: "jsdoc-unary-nested.js",
			TSConfig: "tsconfig.allowJs.json",
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "anyAssignment", Line: 4},
				{MessageId: "anyAssignment", Line: 9},
				{MessageId: "anyAssignment", Line: 12},
				{MessageId: "anyAssignment", Line: 13},
				{MessageId: "anyAssignment", Line: 15},
				{MessageId: "anyAssignment", Line: 16},
			},
		},
		// `void` inside a pure literal object (including default export) must still inspect inner expressions.
		{
			Code: `
declare const anyVal: any;
const cfg = {
  a: void ({ x: anyVal }),
  b: { c: 1 },
};
export default {
  a: 1,
  b: {
    c: 'ok',
    d: void ({ y: anyVal }),
  },
};
      `,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "anyAssignment", Line: 4},
				{MessageId: "anyAssignment", Line: 11},
			},
		},
		// Checked nested object literals must still report inner `any`, nested spread `any`,
		// and JSDoc casts/satisfies inside deep object trees.
		{
			Code: `
declare const anyVal: any;
export const a = {
  outer: {
    ...anyVal,
    inner: {
      bad: anyVal,
    },
  },
};
export default {
  l1: {
    l2: {
      bad: anyVal,
    },
  },
};
      `,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "anyAssignment", Line: 4},
				{MessageId: "anyAssignment", Line: 7},
				{MessageId: "anyAssignment", Line: 14},
			},
		},
		{
			Code: `
export default {
  a: {
    b: /** @type {any} */ ({ c: 1 }),
    /** @satisfies {MissingType} */
    d: { e: 2 },
  },
};
/** @type {Record<string, string>} */
export const typedObj = {
  /** @satisfies {MissingType} */
  a: "foo",
};
      `,
			FileName: "jsdoc-export-default-nested.js",
			TSConfig: "tsconfig.allowJs.json",
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "anyAssignment", Line: 4},
				{MessageId: "anyAssignment", Line: 6},
				{MessageId: "anyAssignment", Line: 12},
			},
		},
		// `as const` must never mask inner `as any`, nested `any` values, spreads, or `void` subexpressions.
		{
			Code: `
declare const anyVal: any;
const masked = ({ a: 1 } as any) as const;
const nestedConst = { a: { b: anyVal } } as const;
export default {
  a: { b: anyVal },
  c: { ...anyVal },
  d: void ({ x: anyVal }),
} as const;
      `,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "anyAssignment", Line: 3},
				{MessageId: "anyAssignment", Line: 4},
				{MessageId: "anyAssignment", Line: 7},
				{MessageId: "anyAssignment", Line: 6},
				{MessageId: "anyAssignment", Line: 8},
			},
		},
		// Side-effect-free functions must still inspect unsafe assignments inside their body,
		// and function expressions using `this` with noImplicitThis disabled must still report.
		{
			Code: `
const f = (x: any) => {
  const y = x;
  return y;
};
const g = function () {
  const self = this;
  return self;
};
      `,
			TSConfig: "tsconfig.unstrict.json",
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "anyAssignment", Line: 3},
				{MessageId: "anyAssignmentThis", Line: 7},
			},
		},
	})
}

func TestNoUnsafeAssignmentContextualTypingExtras(t *testing.T) {
	contextualDefaultValidCases := []string{
		// Repro: contextually typed arrow function with destructuring default `{}`.
		`export const preview: (props: { ad: { id: string } }) => void = ({ ad = {} }) => ({
  id: ad.id,
});`,
		// Contextually typed function expression with destructuring default `{}`.
		`export const preview: (props: { ad: { id: string } }) => void = function ({ ad = {} }) {
  return { id: ad.id };
};`,
		// Object literal property arrow, method, and nested object literal with contextual typing.
		`export const obj: {
  f: (props: { ad: { id: string } }) => void;
  m(props: { ad: { id: string } }): void;
  nested: { g: (props: { ad: { id: string } }) => void };
} = {
  f: ({ ad = {} }) => ({ id: ad.id }),
  m({ ad = {} }) {
    return { id: ad.id };
  },
  nested: {
    g: ({ ad = {} }) => ({ id: ad.id }),
  },
};`,
		// Class property initializer, assignment expression, and parameter default.
		`export class C {
  f: (props: { ad: { id: string } }) => void = ({ ad = {} }) => ({ id: ad.id });
}
let assignFn: (props: { ad: { id: string } }) => void;
assignFn = ({ ad = {} }) => ({ id: ad.id });
export function withDefault(
  f: (props: { ad: { id: string } }) => void = ({ ad = {} }) => ({ id: ad.id }),
) {
  return f;
}`,
		// Bare call argument and call wrapped in void / typeof / delete / object literal / contextual arrow return.
		`declare function run(f: (props: { ad: { id: string } }) => void): number;
declare function keyOf(f: (props: { ad: { id: string } }) => void): string;
declare const rec: Record<string, unknown>;
run(({ ad = {} }) => ({ id: ad.id }));
export const v = void run(({ ad = {} }) => ({ id: ad.id }));
export const t = typeof run(({ ad = {} }) => ({ id: ad.id }));
export const d = delete rec[keyOf(({ ad = {} }) => ({ id: ad.id }))];
export const r: () => number = () => {
  return run(({ ad = {} }) => ({ id: ad.id }));
};
export const o1 = { a: run(({ ad = {} }) => ({ id: ad.id })) };
export const o2 = { [keyOf(({ ad = {} }) => ({ id: ad.id }))]: 1 };`,
		// Arrow returning a contextually typed arrow.
		`export const make: () => (p: { ad: { id: string } }) => void = () => ({ ad = {} }) => ({
  id: ad.id,
});`,
		// Object literal method inside bare call, with and without sibling literal properties.
		`declare function run(o: { outer?: number; f(p: { ad: { id: string } }): void }): void;
run({ f({ ad = {} }) { return { id: ad.id }; } });
run({ outer: 1, f({ ad = {} }) { return { id: ad.id }; } });`,
		// Nested destructuring defaults, outer parameter default, tuple default, and rest sibling.
		`declare function run(f: (props: { ad: { id: string } }) => void): void;
export const p1: (props: { ad: { id: string } }) => void = ({ ad: { id } = {} }) => ({ id });
run(({ ad: { id } = {} }) => ({ id }));
export const p2: (props: { ad: { id: string } }) => void = ({ ad = {} } = {}) => ({ id: ad.id });
run(({ ad = {} } = {}) => ({ id: ad.id }));
export const p3: (props: { items: [string] }) => void = ({ items = [] }) => ({ x: items[0] });
export const p4: (props: { ad: { id: string }; extra: number }) => void = ({ ad = {}, ...rest }) => ({
  id: ad.id,
  extra: rest.extra,
});`,
		// Contextual `unknown` parameter destructured with a default must resolve to the default's type, not errorType.
		`export const f: (p: unknown) => void = ({ a = 1 }) => {
  const x = a;
  return x;
};
declare function run(o: { f(p: unknown): void }): void;
run({
  f({ x = 1 }) {
    const y = x;
    return y;
  },
});`,
		// Static property on contextually typed class expression.
		`export const C: {
  new (): object;
  fn: (props: { ad: { id: string } }) => void;
} = class {
  static fn = ({ ad = {} }) => ({ id: ad.id });
};`,
		// Pure prefix unary operators, nested pure object literals, and side-effect-free untyped functions.
		`export const a = -1;
export const b = +1;
export const c = -1n;
export const d = ~1;
export const e = !0;
export const f = !!false;
export const g = -(-1);
export const h = !void 0;
export const spread = [...'abc', ...void 0, ...(-1)];
export const cfg = {
  host: 'localhost',
  port: 8080,
  offset: -1,
  nested: ({ enabled: true, empty: null, undef: void 0 }),
};
export const add = (x: number, y: number) => x + y;
export const idFn = function (x: string) {
  return x;
};
export class Holder {
  offset = -1;
  nested = { a: 1, b: { c: 'ok' } };
  fn = (x: number) => x + 1;
}`,
		// Deeply nested default exports (pure and `satisfies`-typed) and deeply nested contextual methods.
		`export default ({
  a: { b: { c: 1 } },
  d: { e: { f: 'ok' } },
});`,
		`type Cfg = { a: { f: (p: { ad: { id: string } }) => void } };
export default {
  a: {
    f: ({ ad = {} }) => ({ id: ad.id }),
  },
} satisfies Cfg;`,
		`export const deepObj: { a: { b: { f(p: { ad: { id: string } }): void } } } = {
  a: {
    b: {
      f({ ad = {} }) {
        return { id: ad.id };
      },
    },
  },
};`,
		// Pure literal objects and literals wrapped in `as const` / `<const>`.
		`export const LIT = 'ok' as const;
export const NEG = (-1) as const;
export const STATUS = {
  ok: { code: 200, retry: false },
  busy: { code: 503, retry: true },
} as const;
export default {
  ok: { code: 200, retry: false },
  busy: { code: 503, retry: true },
} as const;`,
		`export default <const>({
  ok: { code: 200, retry: false },
});`,
		// Explicitly typed variable / class field initializers (with or without `as const`) must not
		// skip the object literal query because contextual typing may resolve `typeof fn` type queries.
		`export const fallback: ReturnType<typeof build> = { id: "" } as const;
function build(input: { item: { id: string } }) {
  return (({ item = {} }) => ({ id: item.id }))(input);
}`,
		`export const fallback: ReturnType<typeof build> = { id: "" };
function build(input: { item: { id: string } }) {
  return (({ item = {} }) => ({ id: item.id }))(input);
}`,
		`export class Box {
  fallback: ReturnType<typeof build> = { id: "" } as const;
}
function build(input: { item: { id: string } }) {
  return (({ item = {} }) => ({ id: item.id }))(input);
}`,
		`export class Box {
  fallback: ReturnType<typeof build> = { id: "" };
}
function build(input: { item: { id: string } }) {
  return (({ item = {} }) => ({ id: item.id }))(input);
}`,
		// Property typed with ReturnType<typeof fn> and standalone IIFE / callback destructuring defaults.
		`export const defaults: { title: ReturnType<typeof label> } = { title: "" } as const;
function label(input: { item: { id: string } }) {
  return (({ item = {} }) => {
    const id = item.id;
    return id;
  })(input);
}`,
		`export const defaults: { title: ReturnType<typeof label> } = { title: "" };
function label(input: { item: { id: string } }) {
  return (({ item = {} }) => {
    const id = item.id;
    return id;
  })(input);
}`,
		`export function label(input: { item: { id: string } }) {
  return (({ item = {} }) => {
    const id = item.id;
    return id;
  })(input);
}`,
		`export function label(input: [{ id: string }]) {
  return (([item = {}]) => {
    const id = item.id;
    return id;
  })(input);
}`,
		`declare function take(cb: (p: { item: { id: string } }) => void): void;
take(({ item = {} }) => {
  const id = item.id;
  return id;
});`,
		`declare function takeObj(o: { f(p: { item: { id: string } }): void }): void;
takeObj({
  f({ item = {} }) {
    const id = item.id;
    return id;
  },
});`,
		// Discriminated union contextual typing on object literal arrow property and method.
		`type Action =
  | { kind: "a"; handle: (p: { ad: { id: string } }) => void; run(p: { ad: { id: string } }): void }
  | { kind: "b"; handle: (p: { other: number }) => void; run(p: { other: number }): void };
export const act: Action = {
  kind: "a",
  handle: ({ ad = {} }) => ({ id: ad.id }),
  run({ ad = {} }) {
    return { id: ad.id };
  },
};`,
		// Contextual static class property object literal method.
		`export const C: { x: { f(p: { ad: { id: string } }): void } } = class {
  static x = {
    f({ ad = {} }) {
      return { id: ad.id };
    },
  };
};`,
	}

	var validCases []rule_tester.ValidTestCase
	for _, tsconfig := range []string{"tsconfig.unstrict.json", "tsconfig.json"} {
		for _, code := range contextualDefaultValidCases {
			validCases = append(validCases, rule_tester.ValidTestCase{
				Code:     code,
				TSConfig: tsconfig,
			})
		}
		validCases = append(validCases, rule_tester.ValidTestCase{
			Code: `declare global {
  namespace JSX {
    interface IntrinsicElements {}
    interface Element {}
  }
}
declare function Comp(p: {
  style: { color: string };
  onClick: (p: { ad: { id: string } }) => void;
}): JSX.Element;
export const el = <Comp style={{ color: 'red' }} onClick={({ ad = {} }) => ({ id: ad.id })} />;`,
			Tsx:      true,
			TSConfig: tsconfig,
		})
	}
	// Contextual ThisType<T> requires noImplicitThis (strict mode).
	validCases = append(validCases,
		rule_tester.ValidTestCase{
			Code: `declare function define<D, M>(opts: { data: D; methods: M & ThisType<D & M> }): void;
define({
  data: { count: 1 },
  methods: {
    inc() {
      const c = this.count;
      return c;
    },
  },
});`,
			TSConfig: "tsconfig.json",
		},
	)
	// JSDoc @type contextual typing on arrow function and default export in JS files must not be skipped.
	validCases = append(validCases,
		rule_tester.ValidTestCase{
			Code: `/** @type {(props: { ad: { id: string } }) => void} */
export const preview = ({ ad = {} }) => ({
  id: ad.id,
});`,
			FileName: "jsdoc-contextual-arrow.js",
			TSConfig: "tsconfig.allowJs.json",
		},
		rule_tester.ValidTestCase{
			Code: `/** @type {{ a: { f(p: { ad: { id: string } }): void } }} */
export default {
  a: {
    f({ ad = {} }) {
      return { id: ad.id };
    },
  },
};`,
			FileName: "jsdoc-contextual-export-default.js",
			TSConfig: "tsconfig.allowJs.json",
		},
		rule_tester.ValidTestCase{
			Code: `/** @type {ReturnType<typeof build>} */
export const fallback = { id: "" };
/** @param {{ item: { id: string } }} input */
function build(input) {
  return (({ item = {} }) => ({ id: item.id }))(input);
}`,
			FileName: "jsdoc-return-type-query.js",
			TSConfig: "tsconfig.allowJs.json",
		},
		rule_tester.ValidTestCase{
			Code: `/** @type {ReturnType<typeof build>} */
export default { id: "" };
/** @param {{ item: { id: string } }} input */
function build(input) {
  return (({ item = {} }) => ({ id: item.id }))(input);
}`,
			FileName: "jsdoc-export-default-return-type-query.js",
			TSConfig: "tsconfig.allowJs.json",
		},
		rule_tester.ValidTestCase{
			Code: `export const obj = {
  /** @type {ReturnType<typeof build>} */
  a: { id: "" },
};
/** @param {{ item: { id: string } }} input */
function build(input) {
  return (({ item = {} }) => ({ id: item.id }))(input);
}`,
			FileName: "jsdoc-prop-return-type-query.js",
			TSConfig: "tsconfig.allowJs.json",
		},
		rule_tester.ValidTestCase{
			Code: `export const messages = { save: "Save", cancel: "Cancel" };
export const routes = {
  home: "/",
  normalize(path = "/") {
    return path;
  },
};
/** @type {Record<string, string>} */
export default { ok: "OK", save: "Save" };`,
			FileName: "plain-js-catalog.js",
			TSConfig: "tsconfig.allowJs.json",
		},
		rule_tester.ValidTestCase{
			Code: `/** @type {{ title: ReturnType<typeof label> }} */
export default { title: "" };
/** @param {{ item: { id: string } }} input */
function label(input) {
  return (({ item = {} }) => {
    const id = item.id;
    return id;
  })(input);
}`,
			FileName: "jsdoc-export-default-prop-return-type-query.js",
			TSConfig: "tsconfig.allowJs.json",
		},
	)

	var invalidCases []rule_tester.InvalidTestCase
	for _, tsconfig := range []string{"tsconfig.unstrict.json", "tsconfig.json"} {
		// Contextual `unknown` parameter destructuring without default must produce `any`, not `error typed`.
		invalidCases = append(invalidCases, rule_tester.InvalidTestCase{
			Code: `export const f: (p: unknown) => void = ({ a }) => {
  const x = a;
  return x;
};
export const o: { f(p: unknown): void } = {
  f({ a }) {
    const x = a;
    return x;
  },
};`,
			TSConfig: tsconfig,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "anyAssignment",
					Message:   "Unsafe assignment of an `any` value.",
					Line:      2,
				},
				{
					MessageId: "anyAssignment",
					Message:   "Unsafe assignment of an `any` value.",
					Line:      7,
				},
			},
		})
		// Contextually typed parameter default widening from literal `1` to `number` must still report.
		invalidCases = append(invalidCases, rule_tester.InvalidTestCase{
			Code: `declare const m: { 1: string };
export const f: (x: 1) => void = (x = 2) => {
  const y = m[x];
  return y;
};
declare function run(f: (x: 1) => void): void;
run((x = 2) => {
  const y = m[x];
  return y;
});`,
			TSConfig: tsconfig,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "anyAssignment",
					Message:   "Unsafe assignment of an error typed value.",
					Line:      3,
				},
				{
					MessageId: "anyAssignment",
					Message:   "Unsafe assignment of an error typed value.",
					Line:      8,
				},
			},
		})
		// Truly missing property or unsafe default inside an IIFE must still report.
		invalidCases = append(invalidCases, rule_tester.InvalidTestCase{
			Code: `declare const anyVal: any;
export function badProp(input: { item: { name: string } }) {
  return (({ item = {} }) => {
    const id = item.id;
    return id;
  })(input);
}
export function badDefault(input: { item: { id: string } }) {
  return (({ item = anyVal }) => item)(input);
}`,
			TSConfig: tsconfig,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: "anyAssignment",
					Message:   "Unsafe assignment of an error typed value.",
					Line:      4,
				},
				{
					MessageId: "anyAssignment",
					Message:   "Unsafe assignment of an `any` value.",
					Line:      9,
				},
			},
		})
	}

	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoUnsafeAssignmentRule, validCases, invalidCases)
}

func TestNoUnsafeAssignmentPatternContexts(t *testing.T) {
	valid := []rule_tester.ValidTestCase{
		// for-of / for-in destructuring targets must not fire expression-only literal listeners.
		{Code: `declare let rest: any[]; for ([...rest] of [[1, 2]]) {}`},
		{Code: `declare let a: any; for ({ a } of [{ a: 1 }]) {}`},
		{Code: `declare let a: any; for ({ a } in { a: 1 }) {}`},
		{Code: `declare let a: any; for (({ a }) of [{ a: 1 }]) {}`},
		{Code: `declare let a: any; for (({ a }!) of [{ a: 1 }]) {}`},
		{Code: `declare let a: any; for ([{ a } = { a: 1 }] of [[{ a: 1 }]]) {}`},
		// Wrapped assignment targets remain in pattern context.
		{Code: `declare let a: any; ([({ a })] = [{ a: 1 }]);`},
		{Code: `declare let a: any; ([({ a })!] = [{ a: 1 }]);`},
		{Code: `declare let a: any; ([({ a } as { a: number })] = [{ a: 1 }]);`},
		// Wrapped array rest targets remain in pattern context for direct SpreadElement listener.
		{Code: `declare let rest: any[]; ([...rest] = [1, 2]);`},
		{Code: `declare let rest: any[]; (([...rest]) = [1, 2]);`},
		{Code: `declare let rest: any[]; ([...rest]! = [1, 2]);`},
		{Code: `declare let rest: any[]; [([...rest] as any[])] = [[1, 2]];`},
		{Code: `declare let rest: any[]; [([...rest] satisfies any[])] = [[1, 2]];`},
		{Code: `declare let rest: any[]; [(<any[]>[...rest])] = [[1, 2]];`},
		{Code: `declare let rest: any[]; for (([...rest]) of [[1, 2]]) {}`},
		{Code: `declare let rest: any[]; [[...rest] = []] = [[1]];`},
		// Call/new argument spreads are outside no-unsafe-assignment's array-spread check.
		{Code: `declare function fn(...args: number[]): void; declare const anyArr: any[]; fn(...anyArr);`},
		{Code: `declare class C { constructor(...args: number[]); } declare const anyArr: any[]; new C(...anyArr);`},
	}
	invalid := []rule_tester.InvalidTestCase{
		// Shorthand default initializers and nested default expressions stay ordinary expressions.
		{
			Code: `declare const anyVal: any; let a: number; ({ a = anyVal } = { a: 1 });`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "anyAssignment", Line: 1, Column: 46, EndColumn: 56},
			},
		},
		{
			Code: `declare const anyVal: any; let a: { b: number }; ({ a = { b: anyVal } } = { a: { b: 1 } });`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "anyAssignment", Line: 1, Column: 59, EndColumn: 68},
			},
		},
		{
			Code: `declare const anyVal: any; declare let a: any; for ({ a = { b: anyVal } } of [{ a: { b: 1 } }]) {}`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "anyAssignment", Line: 1, Column: 61, EndColumn: 70},
			},
		},
		{
			Code: `declare const anyArr: any[]; declare let rest: any[]; [[...rest] = [...anyArr]] = [[1]];`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeArrayPattern", Line: 1, Column: 56, EndColumn: 65},
				{MessageId: "unsafeArraySpread", Line: 1, Column: 69, EndColumn: 78},
			},
		},
		// Nested array spreads report in source order; destructuring computed keys and for-of iterables still report.
		{
			Code: `declare const anyVal: any; declare const anyArr: any[]; const xs = [...anyVal, [...anyArr], ...anyVal];`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeArraySpread", Line: 1, Column: 69, EndColumn: 78},
				{MessageId: "unsafeArraySpread", Line: 1, Column: 81, EndColumn: 90},
				{MessageId: "unsafeArraySpread", Line: 1, Column: 93, EndColumn: 102},
			},
		},
		{
			Code: `declare const anyVal: any; let a: number; ({ [[...anyVal][0]]: a } = { x: 1 });`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeArraySpread", Line: 1, Column: 48, EndColumn: 57},
			},
		},
		{
			Code: `declare const anyArr: any[]; declare let rest: any[]; for ([...rest] of [...anyArr]) {}`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeArraySpread", Line: 1, Column: 74, EndColumn: 83},
			},
		},
		{
			Code: `declare const anyVal: any; let a: number[]; ({ a = [...anyVal] } = { a: [] });`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeAssignment", Line: 1, Column: 48, EndColumn: 63},
				{MessageId: "unsafeArraySpread", Line: 1, Column: 53, EndColumn: 62},
			},
		},
	}
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoUnsafeAssignmentRule, valid, invalid)
}

func TestNoUnsafeAssignmentSyntacticAndTypeRefFastPaths(t *testing.T) {
	valid := []rule_tester.ValidTestCase{
		// Pure scalar expressions, regexps, unannotated templates, unannotated arrays,
		// annotated `: unknown`, context-free functions, object methods, and safe TypeReferences.
		{
			Code: `
declare const anyVal: any;
declare let num: number;
declare const obj: { a?: number };
declare function getStrings(): string[];
declare function getSafeMap(): Map<string, number[]>;
declare function run<T>(cb: (p: { ad: { id: string } }) => T): T;

const cmp1: boolean = anyVal === 'x';
const cmp2: boolean = anyVal !== null;
const cmp3: boolean = anyVal == 0;
const cmp4: boolean = anyVal != 0;
const cmp5: boolean = anyVal < 1;
const cmp6: boolean = anyVal <= 1;
const cmp7: boolean = anyVal > 1;
const cmp8: boolean = anyVal >= 1;
const cmp9: boolean = anyVal instanceof Error;
const cmp10: boolean = 'a' in anyVal;
const tOf: string = typeof anyVal;
const del: boolean = delete obj.a;
const neg: boolean = !anyVal;
const pos: number = +anyVal;
const minus: number | bigint = -anyVal;
const bit: number | bigint = ~anyVal;
const preInc: number = ++num;
const preDec: number = --num;
const postInc: number = num++;
const postDec: number = num--;
const re: RegExp = /foo/gi;
const tpl = ` + "`hi ${anyVal}`" + `;
const arr = [anyVal, 1];
const arrConst = [1, 2] as const;

const unk1: unknown = anyVal;
const unk2: unknown = run(({ ad = {} }) => ({ id: ad.id }));
const safeArr: string[] = getStrings();
const safeMap: Map<string, number[]> = getSafeMap();

const cbVoid: () => void = () => {
  num++;
};
const cbAnnotated: (x: number) => string = (x: number): string => String(x);
const fnExpr: () => void = function () {
  if (num > 0) return;
};
const objWithMethods = {
  a: anyVal === 1,
  b: /abc/,
  m(x: number) {
    return x + 1;
  },
  cb: () => {
    num++;
  },
};
const typedObj: {
  m(p: { ad: { id: string } }): { id: string };
  cb: () => void;
  u: unknown;
} = {
  m({ ad = {} }) {
    return { id: ad.id };
  },
  cb: () => {
    num++;
  },
  u: anyVal,
};
const contextualReturnFn: () => (p: { ad: { id: string } }) => void = () => {
  return ({ ad = {} }) => ({ id: ad.id });
};

class Holder {
  unk: unknown = anyVal;
  tpl = ` + "`id=${anyVal}`" + `;
  arr = [anyVal];
  cb: () => void = () => {
    num++;
  };
}
`,
		},
		// Static class property array literal with context-sensitive callback must keep contextual typing.
		{
			Code: `
export const C: {
  new (): object;
  handlers: Array<(p: { ad: { id: string } }) => void>;
} = class {
  static handlers = [({ ad = {} }) => ({ id: ad.id })];
};
`,
		},
	}

	invalid := []rule_tester.InvalidTestCase{
		// Binary arithmetic (`+`, `-`) must NOT be skipped.
		{
			Code: `
declare const anyVal: any;
const a = anyVal + 1;
const b = 1n - 1;
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "anyAssignment", Line: 3},
				{MessageId: "anyAssignment", Line: 4},
			},
		},
		// Redeclared `var` with earlier non-unknown type must NOT skip `: unknown`.
		{
			Code: `
declare const anyVal: any;
var x: number;
var x: unknown = anyVal;
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "anyAssignment", Line: 4},
			},
		},
		// Annotated `: unknown` object literal still checks inner properties; destructuring still checks.
		{
			Code: `
declare const anyVal: any;
const x: unknown = { a: anyVal };
const { b }: unknown = { b: anyVal };
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "anyAssignment", Line: 3},
				{MessageId: "unsafeObjectPattern", Line: 4},
				{MessageId: "anyAssignment", Line: 4},
			},
		},
		// Object-literal GetAccessor returning `any` must NOT be skipped like MethodDeclaration.
		{
			Code: `
const o: { x: number } = {
  get x(): any {
    return 1;
  },
};
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "anyAssignment", Line: 3},
			},
		},
		// Non-contextual object literal properties with `any` still report `anyAssignment` and `anyAssignmentThis`.
		{
			TSConfig: "tsconfig.unstrict.json",
			Code: `
declare const anyVal: any;
function f() {
  const o = { a: anyVal, b: this };
  return o;
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "anyAssignment", Line: 4},
				{MessageId: "anyAssignmentThis", Line: 4},
			},
		},
		// Nested TypeReference containing `any` must still report unsafeAssignment.
		{
			Code: `
declare function getUnsafeMap(): Map<string, any[]>;
const m: Map<string, number[]> = getUnsafeMap();
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeAssignment", Line: 3},
			},
		},
		// Unannotated array literal still checks nested spreads and object literal properties.
		{
			Code: `
declare const anyVal: any;
const a = [...anyVal];
const b = [{ x: anyVal }];
const [c] = [anyVal];
const d: string[] = [anyVal];
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "unsafeArraySpread", Line: 3},
				{MessageId: "anyAssignment", Line: 4},
				{MessageId: "unsafeArrayPatternFromTuple", Line: 5},
				{MessageId: "unsafeAssignment", Line: 6},
			},
		},
		// TemplateExpression under `as const` can still overflow TS2590 -> errorType.
		{
			Code: `
type Digit = '0' | '1' | '2' | '3' | '4' | '5' | '6' | '7' | '8' | '9';
declare const d: Digit;
const s = ` + "`${d}${d}${d}${d}${d}_`" + ` as const;
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "anyAssignment", Line: 4},
			},
		},
		// Const-asserted (`as const` / `<const>`) array literals with spreads can overflow
		// TS2800 (tuple too large to represent) to `errorType` (`TypeFlagsAny`).
		{
			Code: `
type Tuple10<T> = [T, T, T, T, T, T, T, T, T, T];
type Tuple100<T> = [
  ...Tuple10<T>, ...Tuple10<T>, ...Tuple10<T>, ...Tuple10<T>, ...Tuple10<T>,
  ...Tuple10<T>, ...Tuple10<T>, ...Tuple10<T>, ...Tuple10<T>, ...Tuple10<T>,
];
type Tuple1000<T> = [
  ...Tuple100<T>, ...Tuple100<T>, ...Tuple100<T>, ...Tuple100<T>, ...Tuple100<T>,
  ...Tuple100<T>, ...Tuple100<T>, ...Tuple100<T>, ...Tuple100<T>, ...Tuple100<T>,
];
type Tuple5000<T> = [
  ...Tuple1000<T>, ...Tuple1000<T>, ...Tuple1000<T>, ...Tuple1000<T>, ...Tuple1000<T>,
];
declare const items: Tuple5000<number>;
const pair = [...items, ...items] as const;
const pairAngle = <const>[...items, ...items];
class Lists {
  pair = [...items, ...items] as const;
  pairAngle = <const>[...items, ...items];
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "anyAssignment", Message: "Unsafe assignment of an error typed value.", Line: 15},
				{MessageId: "anyAssignment", Message: "Unsafe assignment of an error typed value.", Line: 16},
				{MessageId: "anyAssignment", Message: "Unsafe assignment of an error typed value.", Line: 18},
				{MessageId: "anyAssignment", Message: "Unsafe assignment of an error typed value.", Line: 19},
			},
		},
		// JSDoc casts in JS files must never be skipped for any of the new syntactic forms.
		{
			FileName: "jsdoc-fast-paths.js",
			TSConfig: "tsconfig.allowJs.json",
			Code: `
const x = 1;
const a = /** @type {any} */ (x === 1);
const b = /** @type {any} */ (!x);
const c = /** @type {any} */ (/foo/);
const d = /** @type {any} */ (` + "`hi ${x}`" + `);
const e = /** @type {any} */ ([1]);
const f = /** @type {any} */ (() => {});
/** @type {string[]} */
const g = [/** @type {any} */ (1)];
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "anyAssignment", Line: 3},
				{MessageId: "anyAssignment", Line: 4},
				{MessageId: "anyAssignment", Line: 5},
				{MessageId: "anyAssignment", Line: 6},
				{MessageId: "anyAssignment", Line: 7},
				{MessageId: "anyAssignment", Line: 8},
				{MessageId: "unsafeAssignment", Line: 10},
			},
		},
		// Inside `with` statement, TS expressions including `: unknown` and comparisons evaluate to errorType.
		{
			TSConfig: "tsconfig.unstrict.json",
			Code: `
function f(o: any) {
  with (o) {
    const a: unknown = 1;
    const b = 1 === 1;
    const c = !o;
    const d = /re/;
    const e = [1];
  }
}
`,
			Errors: []rule_tester.InvalidTestCaseError{
				{MessageId: "anyAssignment", Line: 4},
				{MessageId: "anyAssignment", Line: 5},
				{MessageId: "anyAssignment", Line: 6},
				{MessageId: "anyAssignment", Line: 7},
				{MessageId: "anyAssignment", Line: 8},
			},
		},
	}

	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &NoUnsafeAssignmentRule, valid, invalid)
}
