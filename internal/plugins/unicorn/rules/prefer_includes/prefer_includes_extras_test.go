package prefer_includes_test

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/linter/engine"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/rules/prefer_includes"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func TestPreferIncludesExtras(t *testing.T) {
	deepOr := `""`
	for range 11 {
		deepOr = "(" + deepOr + " || " + deepOr + ")"
	}

	valid := []rule_tester.ValidTestCase{
		// Optional chains on indexOf/lastIndexOf can short-circuit to undefined.
		{Code: `foo?.indexOf('a') !== -1;`, FileName: "case.js"},
		{Code: `foo.indexOf?.('a') !== -1;`, FileName: "case.js"},
		{Code: `foo?.bar.indexOf('a') !== -1;`, FileName: "case.js"},
		{Code: `foo()?.lastIndexOf('a') === -1;`, FileName: "case.js"},
		{Code: `foo?.indexOf('a') < 0;`, FileName: "case.js"},
		// Computed lookups and private methods are not dot-property indexOf/lastIndexOf/some calls.
		{Code: `values[indexOf](x) !== -1;`, FileName: "case.js"},
		{Code: `values['indexOf'](x) !== -1;`, FileName: "case.js"},
		{Code: `class List { #indexOf(x) { return -1; } #some(cb) { return false; } f(x) { return this.#indexOf(x) !== -1 || this.#some(v => v === x); } }`, FileName: "case.js"},
		// Optional calls and parenthesized optional-chain callees on some.
		{Code: `values.some?.(x => x === needle);`, FileName: "case.js"},
		{Code: `(values?.some)(x => x === needle);`, FileName: "case.js"},
		// Non-plain parameters / TS assertions on LHS or RHS or callback.
		{Code: `values.some((x = fallback) => x === needle);`, FileName: "case.js"},
		{Code: `values.some((...x) => x === needle);`, FileName: "case.js"},
		{Code: `values.some(x => { return x === needle; unreachable(); });`, FileName: "case.js"},
		{Code: `values.some((x => x === needle) as any); values.some!(x => x === needle);`, FileName: "case.ts"},
		{Code: `values.some(x => (x as number) === needle);`, FileName: "case.ts"},
		{Code: `values.some(x => x === ({x}));`, FileName: "case.js"},
		{Code: `(values.indexOf(x) as number) !== -1; values.indexOf(x)! !== -1;`, FileName: "case.ts"},
		{Code: `values.indexOf(x) >= -0; values.indexOf(x) >= 0n; values.indexOf(x) !== -1n; values.indexOf(x) !== +1;`, FileName: "case.js"},
		// Spread in args[0] can be empty, making args[1] the search element.
		{Code: `"/a/".indexOf(...args, /a/) !== -1;`, FileName: "case.js"},
		{Code: `[NaN].indexOf(...args, NaN) !== -1;`, FileName: "case.js"},
		// Sparse arrays with potentially-undefined search values.
		{Code: `[, 1].some(x => x === undefined);`, FileName: "case.js"},
		{Code: `[, 1].indexOf(undefined) !== -1;`, FileName: "case.js"},
		{Code: `[, 1].indexOf() !== -1;`, FileName: "case.js"},
		{Code: `const u = undefined; [, 1, null].some(x => x === u);`, FileName: "case.js"},
		{Code: `const values = [, 1]; const alias = values; values.some(x => x === undefined); alias.lastIndexOf(undefined) === -1;`, FileName: "case.js"},
		{Code: `new Array(2).some(x => x === undefined); const values = Array(2); values.indexOf(undefined) !== -1;`, FileName: "case.js"},
		{Code: `function hasMissing(n: number) { return new Array(n).some(x => x === undefined); }`, FileName: "case.ts"},
		{Code: `function f(x: number | undefined) { return [, 1].indexOf(x) !== -1; }`, FileName: "case.ts"},
		// Callback-scoped bindings that would change if extracted out of `.some()`.
		{Code: `values.some(function (x) { return x === new.target; });`, FileName: "case.js"},
		{Code: `values.some(function (x) { return x === (() => this.value)(); });`, FileName: "case.js"},
		{Code: `values.some(function (x) { return x === (() => arguments[0])(); });`, FileName: "case.js"},
		{Code: `declare const values: unknown[], needle: unknown; values.some(<T,>(x: T) => x === (needle as T));`, FileName: "case.tsx"},
		{Code: `declare const values: unknown[], needle: unknown; values.some(x => x === (needle as typeof x));`, FileName: "case.ts"},
		// Extracting await/yield identifiers into async, static-block, or generator scopes.
		{Code: `const await = 1; async function f(v) { return v.some(x => x === await); }`, FileName: "case.js"},
		{Code: `const await = { foo: 1 }; async function f(v) { return v.some(x => x === await.foo); }`, FileName: "case.js"},
		{Code: `const await = 1; class C { static { [1].some(x => x === await); } }`, FileName: "case.js"},
		{Code: `const yield = 1; function* g(v) { return v.some(x => x === yield); }`, FileName: "case.js"},
		{Code: `const yield = { foo: 1 }; function* g(v) { return v.some(x => x === yield.foo); }`, FileName: "case.js"},
		{Code: `const await = 1; async function f(v) { return v.some(x => x === { [await]() {} }); }`, FileName: "case.js"},
		// Shadowed Boolean and non-boolean array elements in boolean predicates.
		{Code: `const Boolean = (v: boolean) => !v; const flags: boolean[] = [true, false]; flags.some(v => Boolean(v));`, FileName: "case.ts"},
		{Code: `const flags: boolean[] = [true, false]; flags.some(Boolean => Boolean(Boolean));`, FileName: "case.ts"},
		{Code: `const flags: boolean[] = [true, false]; flags.some(v => Boolean?.(v));`, FileName: "case.ts"},
		{Code: `const flags: boolean[] = [true, false]; flags.some(v => (v as boolean));`, FileName: "case.ts"},
		{Code: `const items: any[] = [1, "hello"]; items.some((value: boolean) => value);`, FileName: "case.ts"},
		{Code: `const items = [1, "hello"]; items.some(/** @param {boolean} value */ (value) => value);`, FileName: "case.js"},
		// Boxed String / string-mapping types reject RegExp in `.includes()`.
		{Code: `new String("/a/").indexOf(/a/) !== -1;`, FileName: "case.ts"},
		{Code: `function f(s: String) { return s.indexOf(/a/) !== -1; }`, FileName: "case.ts"},
		{Code: `class MyString extends String {} new MyString("/a/").indexOf(/a/) !== -1;`, FileName: "case.ts"},
		{Code: `function g(s: Uppercase<string>) { return s.indexOf(/a/) !== -1; }`, FileName: "case.ts"},
		// RegExp via unresolved assertions, mixed unions, conditionals, logical expressions, JSDoc casts, globalThis, unmodified let.
		{Code: `declare const map: { pattern: RegExp }; declare const s: string, x: unknown; s.indexOf(x as typeof map["pattern"]) !== -1;`, FileName: "case.ts"},
		{Code: `const p = cond ? /a/ : new RegExp("b"); value.indexOf(p) !== -1;`, FileName: "case.js"},
		{Code: `"/a/".indexOf(cond ? /a/ : "b") !== -1;`, FileName: "case.js"},
		{Code: `"/a/".indexOf(a || /a/) !== -1;`, FileName: "case.js"},
		{Code: `"/a/".indexOf(a ?? /a/) !== -1;`, FileName: "case.js"},
		{Code: `"/a/".indexOf(cond && /a/) !== -1;`, FileName: "case.js"},
		{Code: `function f(s: string, p: string | RegExp) { return s.indexOf(p) !== -1; }`, FileName: "case.ts"},
		{Code: `function g(s: string, p?: RegExp) { return s.indexOf(p) !== -1; }`, FileName: "case.ts"},
		{Code: `/** @param {RegExp} p */ function f(s, p) { return s.indexOf(p) !== -1; }`, FileName: "case.js"},
		{Code: `function f(s, x) { return s.indexOf((/** @type {RegExp} */ (x))) !== -1; }`, FileName: "case.js"},
		{Code: `"/a/".indexOf(new globalThis.RegExp("a")) !== -1;`, FileName: "case.js"},
		{Code: `"/a/".indexOf(RegExp?.("a")) !== -1;`, FileName: "case.js"},
		{Code: `let p = /a/; "/a/".indexOf(p) !== -1;`, FileName: "case.js"},
		// JS iterator unions / inferred generator returns under allowJs + ESNext lib.
		{Code: "/** @type {string[] | IteratorObject<string>} */\nconst values = getValues();\nvalues.some(value => value === \"a\");", FileName: "case.js"},
		{Code: "/** @returns {IteratorObject<number>} */\nfunction getRows() {\n  return [1, 2].values();\n}\n/** @type {IteratorObject<number> | number[]} */\nconst rows = getRows();\nrows.some(x => x === 2);", FileName: "case.js"},
		{Code: "/** @returns {IteratorObject<number>} */\nfunction getRows() {\n  return [1, 2].values();\n}\n/** @type {any} */\nconst rows = getRows();\nrows.some(x => x === 2);", FileName: "case.js"},
		{Code: `function* gen() { yield "a"; } const values = flag ? ["a"] : gen(); values.some(value => value === "a");`, FileName: "case.js"},
		{Code: `const set = new Set(["a", "b"]); function getIter() { return set.values(); } getIter().some(value => value === "a");`, FileName: "case.js"},
		// Inline JSDoc cast widening the search value in `.some()`.
		{Code: "/** @type {readonly (\"small\" | \"large\")[]} */\nconst values = [\"small\", \"large\"];\n/** @param {\"small\"} input */\nfunction check(input) { return values.some(value => value === /** @type {string} */ (input)); }", FileName: "case.js"},
		// Computed NaN via Number / parseFloat / Number.parseFloat / Date.parse / charCodeAt / Array#at / String#at (direct and aliased).
		{Code: `[NaN].indexOf(Number("bad")) !== -1;`, FileName: "case.js"},
		{Code: `[NaN].lastIndexOf(Number.parseFloat("bad")) !== -1;`, FileName: "case.js"},
		{Code: `const needle = Number.parseFloat("bad"); [NaN].some(x => x === needle);`, FileName: "case.js"},
		{Code: `const toNum = Number; [NaN].indexOf(toNum("bad")) !== -1;`, FileName: "case.js"},
		{Code: `[NaN].indexOf(parseFloat("bad")) !== -1;`, FileName: "case.js"},
		{Code: `[NaN].indexOf("".charCodeAt(0)) !== -1;`, FileName: "case.js"},
		{Code: `[NaN].indexOf(Date.parse("")) !== -1;`, FileName: "case.js"},
		{Code: `const missing = Date.parse(""); [NaN].some(x => x === missing);`, FileName: "case.js"},
		{Code: `const dp = Date.parse; [NaN].indexOf(dp("")) !== -1;`, FileName: "case.js"},
		{Code: `[NaN].indexOf(Date.parse("0000-00-00 00:00:00")) !== -1;`, FileName: "case.js"},
		{Code: `const t = Date.parse("0000-00-00 00:00:00"); [NaN].some(x => x === t);`, FileName: "case.js"},
		{Code: `[NaN].indexOf(Date.parse("2024-01-01T24:00:00.0001Z")) !== -1;`, FileName: "case.js"},
		{Code: `const t = Date.parse("2024-01-01T24:00:00.0001Z"); [NaN].some(x => x === t);`, FileName: "case.js"},
		{Code: `const seconds = Date.parse("2024-13-01 00:00:00") / 1000; [NaN].indexOf(seconds) !== -1;`, FileName: "case.js"},
		{Code: `const seconds = Date.parse("2024-13-01 00:00:00") / 1000; [NaN].lastIndexOf(seconds) === -1;`, FileName: "case.js"},
		{Code: `const seconds = Date.parse("2024-13-01 00:00:00") / 1000; [NaN].some(t => t === seconds);`, FileName: "case.js"},
		{Code: `const seconds = Math.floor(Date.parse("2024-13-01 00:00:00") / 1000); [NaN].indexOf(seconds) !== -1;`, FileName: "case.js"},
		{Code: `const start = Date.parse("2024-01-01T00:00:00"); const end = Date.parse("2024-13-01T00:00:00"); const elapsed = end - start; [NaN].indexOf(elapsed) !== -1;`, FileName: "case.js"},
		{Code: `const start = Date.parse("2024-01-01T00:00:00"); const end = Date.parse("2024-13-01T00:00:00"); const elapsed = end - start; [NaN].lastIndexOf(elapsed) === -1;`, FileName: "case.js"},
		{Code: `const start = Date.parse("2024-01-01T00:00:00"); const end = Date.parse("2024-13-01T00:00:00"); const elapsed = end - start; [NaN].some(t => t === elapsed);`, FileName: "case.js"},
		{Code: `const start = Date.parse("2024-01-01 00:00:00"); const end = Date.parse("2024-13-01 00:00:00"); const elapsed = start ? end - start : 0; [NaN].indexOf(elapsed) !== -1;`, FileName: "case.js"},
		{Code: `const start = Date.parse("2024-01-01 00:00:00"); const end = Date.parse("2024-13-01 00:00:00"); const elapsed = start ? end - start : 0; [NaN].lastIndexOf(elapsed) === -1;`, FileName: "case.js"},
		{Code: `const start = Date.parse("2024-01-01 00:00:00"); const end = Date.parse("2024-13-01 00:00:00"); const elapsed = start ? end - start : 0; [NaN].some(t => t === elapsed);`, FileName: "case.js"},
		{Code: `const start = Date.parse("2024-02-01T00:00:00"); const end = Date.parse("2024-01-01T00:00:00"); const duration = end >= start ? end - start : undefined; const value = Number(duration); [NaN].indexOf(value) !== -1;`, FileName: "case.js"},
		{Code: `const start = Date.parse("2024-02-01T00:00:00"); const end = Date.parse("2024-01-01T00:00:00"); const duration = end >= start ? end - start : undefined; const value = Number(duration); [NaN].lastIndexOf(value) === -1;`, FileName: "case.js"},
		{Code: `const start = Date.parse("2024-02-01T00:00:00"); const end = Date.parse("2024-01-01T00:00:00"); const duration = end >= start ? end - start : undefined; const value = Number(duration); [NaN].some(t => t === value);`, FileName: "case.js"},
		{Code: `const start = Date.parse("2024-02-01T00:00:00"); const end = Date.parse("2024-01-01T00:00:00"); const duration = end >= start ? end - start : Infinity; const value = duration % 1000; [NaN].indexOf(value) !== -1;`, FileName: "case.js"},
		{Code: `const start = Date.parse("2024-02-01T00:00:00"); const end = Date.parse("2024-01-01T00:00:00"); const duration = end >= start ? end - start : Infinity; const value = duration % 1000; [NaN].some(t => t === value);`, FileName: "case.js"},
		{Code: `const ms = Date.parse("2024-13-01 00:00:00"); const value = Number((ms / 1000).toFixed(2)); [NaN].indexOf(value) !== -1;`, FileName: "case.js"},
		{Code: `const ms = Date.parse("2024-13-01 00:00:00"); const value = Number((ms / 1000).toFixed(2)); [NaN].lastIndexOf(value) === -1;`, FileName: "case.js"},
		{Code: `const ms = Date.parse("2024-13-01 00:00:00"); const value = Number((ms / 1000).toFixed(2)); [NaN].some(t => t === value);`, FileName: "case.js"},
		{Code: `const ms = Date.parse("2024-13-01 00:00:00"); const value = Boolean(ms) ? ms : NaN; [NaN].indexOf(value) !== -1;`, FileName: "case.js"},
		{Code: `const ms = Date.parse("2024-13-01 00:00:00"); const value = Boolean(ms) ? ms : NaN; [NaN].lastIndexOf(value) === -1;`, FileName: "case.js"},
		{Code: `const ms = Date.parse("2024-13-01 00:00:00"); const value = Boolean(ms) ? ms : NaN; [NaN].some(t => t === value);`, FileName: "case.js"},
		{Code: `const value = Number((NaN).toFixed(2)); [NaN].indexOf(value) !== -1;`, FileName: "case.js"},
		{Code: `const value = Boolean(0) ? 1 : NaN; [NaN].indexOf(value) !== -1;`, FileName: "case.js"},
		{Code: `const value = +new Date("bad"); [NaN].indexOf(value) !== -1;`, FileName: "case.js"},
		{Code: `[NaN].indexOf(Number["NaN".normalize()]) !== -1;`, FileName: "case.js"},
		{Code: `[NaN].lastIndexOf(Number["NaN".normalize()]) === -1;`, FileName: "case.js"},
		{Code: `[NaN].some(x => x === Number["NaN".normalize()]);`, FileName: "case.js"},
		{Code: `const N = Number; [NaN].indexOf(N.NaN) !== -1;`, FileName: "case.js"},
		{Code: `const N = Number; [NaN].indexOf(N["NaN".normalize()]) !== -1;`, FileName: "case.js"},
		{Code: `[NaN].indexOf(Number([].at(0))) !== -1;`, FileName: "case.js"},
		{Code: `const empty = []; [NaN].indexOf(Number(empty.at(0))) !== -1;`, FileName: "case.js"},
		{Code: `[NaN].indexOf(Number("".at(0))) !== -1;`, FileName: "case.js"},
		{Code: `[NaN].indexOf(Number("".codePointAt(0))) !== -1;`, FileName: "case.js"},
		{Code: `[NaN].indexOf(Number([1, 2].slice(0))) !== -1;`, FileName: "case.js"},
		{Code: `[NaN].indexOf(Number([1, , 3, 4].slice()[1])) !== -1;`, FileName: "case.js"},
		// Function initializer RegExp return annotations (typed mode).
		{Code: `const getPattern = /** @returns {RegExp} */ () => /a/; "/a/".indexOf(getPattern()) !== -1;`, FileName: "case.js"},
		{Code: `const getPattern = (): RegExp => /a/; declare const value: any; value.indexOf(getPattern()) !== -1;`, FileName: "case.ts"},
		// RegExp walk exhaustion fails closed on string receiver in typed mode.
		{Code: `"/a/".indexOf(` + deepOr + ` || /a/) !== -1;`, FileName: "case.js"},
	}

	invalid := []rule_tester.InvalidTestCase{
		// Parenthesized optional chain terminates optionality before `.indexOf()`.
		indexInvalid("case.js", `(foo?.bar).indexOf('x') !== -1;`, "indexOf", `(foo?.bar).includes('x');`),
		// Spread in args[0] must NOT strip args[1] === 0.
		indexInvalid("case.js", `[0].indexOf(...args, 0) !== -1;`, "indexOf", `[0].includes(...args, 0);`),
		// Numeric literal variants and `-0` preserved as fromIndex.
		indexInvalid("case.js", `arr.indexOf(x) !== -1.0;`, "indexOf", `arr.includes(x);`),
		indexInvalid("case.js", `arr.indexOf(x) !== -0x1;`, "indexOf", `arr.includes(x);`),
		indexInvalid("case.js", `arr.indexOf(x) >= 0.0;`, "indexOf", `arr.includes(x);`),
		indexInvalid("case.js", `arr.indexOf(x, 0x0) !== -1;`, "indexOf", `arr.includes(x);`),
		indexInvalid("case.js", `arr.indexOf(x, -0) !== -1;`, "indexOf", `arr.includes(x, -0);`),
		indexInvalid("case.ts", `arr.indexOf(x, (0 as number)) !== -1;`, "indexOf", `arr.includes(x, 0 as number);`),
		// Negated object-derived receiver prefix, arrow body, spacing, and JSDoc cast before `**`.
		indexInvalid("case.js", `({array: [1]}.array.indexOf(1)) < 0;`, "indexOf", `!{array: [1]}.array.includes(1);`),
		indexInvalid("case.js", `const fn = () => ({array: [1]}.array.indexOf(1)) >= 0;`, "indexOf", `const fn = () => ({array: [1]}.array).includes(1);`),
		indexInvalid("case.js", `function f() {return(array.indexOf(value)) === -1;}`, "indexOf", `function f() {return !array.includes(value);}`),
		indexInvalid("case.ts", `(array.indexOf(value) < 0 as any).toString();`, "indexOf", `(!array.includes(value) as any).toString();`),
		indexInvalid("case.ts", `array.indexOf(value) < (0)as boolean;`, "indexOf", `!array.includes(value) as boolean;`),
		indexInvalid("case.ts", `(array.indexOf(value) !== -1)as boolean;`, "indexOf", `(array.includes(value)) as boolean;`),
		indexInvalid("case.js", `/** @type {any} */ (array.indexOf(value) < 0) ** 2;`, "indexOf", `/** @type {any} */ (!array.includes(value)) ** 2;`),
		// Shadowed RegExp constructor, `/a/ && "b"`, and JSDoc non-string receiver in JS.
		indexInvalid("case.js", `function f(RegExp) { return value.indexOf(RegExp("a")) !== -1; }`, "indexOf", `function f(RegExp) { return value.includes(RegExp("a")); }`),
		indexInvalid("case.js", `"/a/".indexOf(/a/ && "b") !== -1;`, "indexOf", `"/a/".includes(/a/ && "b");`),
		indexInvalid("case.js", `/** @param {number} values */ function f(values) { return values.indexOf(/a/) !== -1; }`, "indexOf", `/** @param {number} values */ function f(values) { return values.includes(/a/); }`),
		// Non-NaN numeric conversions, 3+ element slices, and shadowed builtins still report.
		indexInvalid("case.js", `[NaN].indexOf(Number("1")) !== -1;`, "indexOf", `[NaN].includes(Number("1"));`),
		indexInvalid("case.js", `[NaN].indexOf(Number.parseFloat("1.5")) !== -1;`, "indexOf", `[NaN].includes(Number.parseFloat("1.5"));`),
		indexInvalid("case.js", `[NaN].indexOf(Date.parse("2020-01-01")) !== -1;`, "indexOf", `[NaN].includes(Date.parse("2020-01-01"));`),
		indexInvalid("case.js", `[NaN].indexOf(Date.parse("2024-01-01T00:00:00")) !== -1;`, "indexOf", `[NaN].includes(Date.parse("2024-01-01T00:00:00"));`),
		indexInvalid("case.js", `[NaN].indexOf(Date.parse("2024-01-01T24:00:00.0000Z")) !== -1;`, "indexOf", `[NaN].includes(Date.parse("2024-01-01T24:00:00.0000Z"));`),
		indexInvalid("case.js", `[0].indexOf(Date.parse("Thu, 01 Jan 1970 00:00:00 GMT")) !== -1;`, "indexOf", `[0].includes(Date.parse("Thu, 01 Jan 1970 00:00:00 GMT"));`),
		indexInvalid("case.js", `[NaN].indexOf(Date.parse("2024-13-01 00:00:00") || 0) !== -1;`, "indexOf", `[NaN].includes(Date.parse("2024-13-01 00:00:00") || 0);`),
		indexInvalid("case.js", `[NaN].indexOf(Date.parse("2024-13-01 00:00:00") | 0) !== -1;`, "indexOf", `[NaN].includes(Date.parse("2024-13-01 00:00:00") | 0);`),
		indexInvalid("case.js", `[NaN].indexOf(Date.parse(input)) !== -1;`, "indexOf", `[NaN].includes(Date.parse(input));`),
		indexInvalid("case.js", `const ms = Date.parse("2024-13-01 00:00:00"); ["NaN"].indexOf((ms / 1000).toFixed(2)) !== -1;`, "indexOf", `const ms = Date.parse("2024-13-01 00:00:00"); ["NaN"].includes((ms / 1000).toFixed(2));`),
		indexInvalid("case.js", `const ms = Date.parse("2024-13-01 00:00:00"); [0, 1].indexOf(Boolean(ms) ? 1 : 0) !== -1;`, "indexOf", `const ms = Date.parse("2024-13-01 00:00:00"); [0, 1].includes(Boolean(ms) ? 1 : 0);`),
		indexInvalid("case.js", `const value = Number((input / 1000).toFixed(2)); [NaN].indexOf(value) !== -1;`, "indexOf", `const value = Number((input / 1000).toFixed(2)); [NaN].includes(value);`),
		indexInvalid("case.js", `[NaN].indexOf(Number[key]) !== -1;`, "indexOf", `[NaN].includes(Number[key]);`),
		indexInvalid("case.js", `const N = Number; [1].indexOf(N.MAX_VALUE) !== -1;`, "indexOf", `const N = Number; [1].includes(N.MAX_VALUE);`),
		indexInvalid("case.js", `[NaN].indexOf(Number([1].at(0))) !== -1;`, "indexOf", `[NaN].includes(Number([1].at(0)));`),
		indexInvalid("case.js", `[1].indexOf([1, 2, 3].slice()[0]) !== -1;`, "indexOf", `[1].includes([1, 2, 3].slice()[0]);`),
		indexInvalid("case.js", `[1].indexOf([1, , 3, 4].slice()[3]) !== -1;`, "indexOf", `[1].includes([1, , 3, 4].slice()[3]);`),
		indexInvalid("case.js", `function f(Number) { return [NaN].indexOf(Number("bad")) !== -1; }`, "indexOf", `function f(Number) { return [NaN].includes(Number("bad")); }`),
		indexInvalid("case.js", `function f(Date) { return [NaN].indexOf(Date.parse("")) !== -1; }`, "indexOf", `function f(Date) { return [NaN].includes(Date.parse("")); }`),
		// Sparse array searching for non-undefined (literal, folded null, typed number, typed null), dense Array(0), single string arg, shadowed Array.
		indexInvalid("case.js", `[, 1].indexOf(1) !== -1;`, "indexOf", `[, 1].includes(1);`),
		someInvalid("case.js", `[, 1].some(x => x === 1);`, `[, 1].includes(1);`, ""),
		indexInvalid("case.js", `const n = null; [, 1].indexOf(n) !== -1;`, "indexOf", `const n = null; [, 1].includes(n);`),
		someInvalid("case.js", `const n = null; [, 1, null].some(x => x === n);`, `const n = null; [, 1, null].includes(n);`, ""),
		indexInvalid("case.ts", `function f(x: number) { return [, 1].indexOf(x) !== -1; }`, "indexOf", `function f(x: number) { return [, 1].includes(x); }`),
		indexInvalid("case.ts", `function f(x: null) { return [, 1].indexOf(x) !== -1; }`, "indexOf", `function f(x: null) { return [, 1].includes(x); }`),
		someInvalid("case.js", `Array(0).some(x => x === undefined);`, `Array(0).includes(undefined);`, ""),
		indexInvalid("case.js", `new Array("x").indexOf(undefined) !== -1;`, "indexOf", `new Array("x").includes(undefined);`),
		indexInvalid("case.js", `function f(Array) { return new Array(2).indexOf(undefined) !== -1; }`, "indexOf", `function f(Array) { return new Array(2).includes(undefined); }`),
		// Non-reference await/yield property names & nested non-async function stay safe.
		someInvalid("case.js", `async function f(v, obj) { return v.some(x => x === obj.await); }`, `async function f(v, obj) { return v.includes(obj.await); }`, ""),
		someInvalid("case.js", `const await = 1; async function f(v) { return v.some(x => x === (() => await)); }`, `const await = 1; async function f(v) { return v.includes((() => await)); }`, ""),
		// Non-ASCII UTF-16 positions & parenthesized value in `.some()`.
		someInvalid("case.js", `const label = '🧪'; values.some((x) => ((x) === ((label))));`, `const label = '🧪'; values.includes((label));`, ""),
		indexInvalid("case.js", `const label = '🧪'; values.indexOf(label) !== -1;`, "indexOf", `const label = '🧪'; values.includes(label);`),
		// Nested optional member chain and JSX.
		someInvalid("case.js", `values?.items.some(x => x === needle);`, `values?.items.includes(needle);`, ""),
		someInvalid("case.jsx", `<List has={values.some(x => x === needle)} />;`, `<List has={values.includes(needle)} />;`, ""),
		// Proven getters (dot, element access, optional element access, TS auto-accessor, ClassExpression evaluated positions) get suggestions.
		someInvalid("case.ts", `let reads = 0; const target = { get value() { return ++reads; } }; [0, 2].some(x => x === target.value);`,
			"", `let reads = 0; const target = { get value() { return ++reads; } }; [0, 2].includes(target.value);`),
		someInvalid("case.ts", `let reads = 0; const target = { get value() { return ++reads; } }; [0, 2].some(x => x === target["value"]);`,
			"", `let reads = 0; const target = { get value() { return ++reads; } }; [0, 2].includes(target["value"]);`),
		someInvalid("case.ts", `let reads = 0; const target: { get value(): number } | undefined = { get value() { return ++reads; } }; [0, 2].some(x => x === target?.["value"]);`,
			"", `let reads = 0; const target: { get value(): number } | undefined = { get value() { return ++reads; } }; [0, 2].includes(target?.["value"]);`),
		someInvalid("case.ts", `class Box { accessor value = 1; } const box = new Box(); [0, 2].some(x => x === box.value);`,
			"", `class Box { accessor value = 1; } const box = new Box(); [0, 2].includes(box.value);`),
		someInvalid("case.ts", `const target = { get Base() { return Object; } }; declare const values: unknown[]; values.some(x => x === class extends target.Base {});`,
			"", `const target = { get Base() { return Object; } }; declare const values: unknown[]; values.includes(class extends target.Base {});`),
		someInvalid("case.ts", `const target = { get key() { return "m"; } }; declare const values: unknown[]; values.some(x => x === class { [target.key]() {} });`,
			"", `const target = { get key() { return "m"; } }; declare const values: unknown[]; values.includes(class { [target.key]() {} });`),
		someInvalid("case.ts", `const target = { get val() { return 1; } }; declare const values: unknown[]; values.some(x => x === class { static x = target.val; });`,
			"", `const target = { get val() { return 1; } }; declare const values: unknown[]; values.includes(class { static x = target.val; });`),
		someInvalid("case.ts", `const target = { get val() { return 1; } }; declare const values: unknown[]; values.some(x => x === class { static { target.val; } });`,
			"", `const target = { get val() { return 1; } }; declare const values: unknown[]; values.includes(class { static { target.val; } });`),
		// Getter inside an unexecuted object method body does NOT downgrade to suggestion.
		someInvalid("case.ts", `const target = { get value() { return 1; } }; declare const values: object[]; values.some(x => x === { m() { return target.value; } });`,
			`const target = { get value() { return 1; } }; declare const values: object[]; values.includes({ m() { return target.value; } });`, ""),
		// Tagged template and side-effecting template interpolation in `.some()` get suggestions.
		someInvalid("case.js", "values.some(x => x === makeValue`ready`);", "", "values.includes(makeValue`ready`);"),
		someInvalid("case.js", "values.some(x => x === `${getTag()}`);", "", "values.includes(`${getTag()}`);"),
		// JSDoc casts on callback or comparison -> report without edit.
		someInvalid("case.js", `const values = ["foo"]; const needle = "foo"; values.some((/** @type {(x: string) => boolean} */ (x => x === needle)));`, "", ""),
		someInvalid("case.js", `values.some(x => (/** @type {boolean} */ (x === needle)));`, "", ""),
		someInvalid("case.js", `const flags = [true, false]; flags.some((/** @type {(v: boolean) => boolean} */ (v => v)));`, "", ""),
		someInvalid("case.js", `const values = ["foo"]; const needle = "foo"; values.some(/** @this {{name: string}} */ function (x) { return x === needle; });`,
			`const values = ["foo"]; const needle = "foo"; values.includes(/** @this {{name: string}} */ needle);`, ""),
		// Unused callback type parameter is safe to remove.
		someInvalid("case.ts", `declare const values: unknown[], needle: unknown; values.some(<T>(x: T) => x === needle);`,
			`declare const values: unknown[], needle: unknown; values.includes(needle);`, ""),
		// Parameter named Boolean with identity return is still a boolean predicate.
		someInvalid("case.ts", `const flags: boolean[] = [true, false]; flags.some(Boolean => Boolean);`,
			`const flags: boolean[] = [true, false]; flags.includes(true);`, ""),
		// Comments around callback outside its span are preserved.
		someInvalid("case.js", `values.some(/* before */ x => x === needle /* after */);`,
			`values.includes(/* before */ needle /* after */);`, ""),
		// Unicode escape in method identifier still triggers the rule (pre-filter soundness).
		{
			FileName: "case.js",
			Code:     `arr.ind\u0065xOf('a') !== -1;`,
			Output:   []string{`arr.includes('a');`},
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "prefer-includes",
				Message:   "Use `.includes()`, rather than `.indexOf()`, when checking for existence.",
				Line:      1,
				Column:    5,
				EndLine:   1,
				EndColumn: 17,
			}},
		},
		{
			FileName: "case.js",
			Code:     `arr.s\u006fme(x => x === 'a');`,
			Output:   []string{`arr.includes('a');`},
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "prefer-includes-over-some/error",
				Message:   "Use `.includes()` instead of `.some()` when checking value existence.",
				Line:      1,
				Column:    5,
				EndLine:   1,
				EndColumn: 14,
			}},
		},
		{
			FileName: "case.js",
			Code:     "/** @deprecated */\nconst rows = [1, 2];\nrows.some(x => x === 2);",
			Output:   []string{"/** @deprecated */\nconst rows = [1, 2];\nrows.includes(2);"},
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "prefer-includes-over-some/error",
				Message:   "Use `.includes()` instead of `.some()` when checking value existence.",
				Line:      3,
				Column:    6,
				EndLine:   3,
				EndColumn: 10,
			}},
		},
	}

	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &prefer_includes.PreferIncludesRule, valid, invalid)
}

func TestPreferIncludesSourceOnlyExtras(t *testing.T) {
	buildDeepOrExpr := func(depth int) string {
		expr := `""`
		for range depth {
			expr = "(" + expr + " || " + expr + ")"
		}
		return expr
	}

	buildLetDAG := func(leaf0, leaf1, receiver string, count int) string {
		var sb strings.Builder
		sb.WriteString("function match(flags) {\n")
		fmt.Fprintf(&sb, "let v0 = %s, v1 = %s;\n", leaf0, leaf1)
		for i := 2; i < count; i++ {
			fmt.Fprintf(&sb, "let v%d = flags[%d] ? v%d : v%d;\n", i, i, i-1, i-2)
		}
		fmt.Fprintf(&sb, "return %s.indexOf(v%d) !== -1;\n}\n", receiver, count-1)
		return sb.String()
	}

	// Source-only (no TypeChecker) regression tests for local return annotations,
	// computed NaN, DAG memoization, and parser-recovered missing nodes.
	cases := []struct {
		name      string
		file      string
		code      string
		wantCount int
	}{
		{
			name:      "local TS RegExp return annotation",
			file:      "case.ts",
			code:      `function getPattern(): RegExp { return unknownCall(); } str.indexOf(getPattern()) !== -1;`,
			wantCount: 0,
		},
		{
			name:      "local JSDoc RegExp return annotation",
			file:      "case.js",
			code:      "/** @returns {RegExp} */\nfunction getPattern() { return unknownCall(); }\nstr.indexOf(getPattern()) !== -1;",
			wantCount: 0,
		},
		{
			name:      "arrow initializer JSDoc RegExp return annotation",
			file:      "case.js",
			code:      "const getPattern = /** @returns {RegExp} */ () => /a/;\n\"/a/\".indexOf(getPattern()) !== -1;",
			wantCount: 0,
		},
		{
			name:      "arrow initializer TS RegExp return annotation with any receiver",
			file:      "case.ts",
			code:      "const getPattern = (): RegExp => /a/;\ndeclare const value: any;\nvalue.indexOf(getPattern()) !== -1;",
			wantCount: 0,
		},
		{
			name:      "function expression TS RegExp return annotation",
			file:      "case.ts",
			code:      "const getPattern = function(): RegExp { return unknownCall(); };\nvalue.indexOf(getPattern()) !== -1;",
			wantCount: 0,
		},
		{
			name:      "TS callable variable annotation returning RegExp",
			file:      "case.ts",
			code:      "const getPattern: () => RegExp = unknownFn;\nvalue.indexOf(getPattern()) !== -1;",
			wantCount: 0,
		},
		{
			name:      "JSDoc callable variable annotation returning RegExp",
			file:      "case.js",
			code:      "/** @type {() => RegExp} */\nconst getPattern = unknownFn;\n\"/a/\".indexOf(getPattern()) !== -1;",
			wantCount: 0,
		},
		{
			name:      "IIFE JSDoc RegExp return annotation",
			file:      "case.js",
			code:      "\"/a/\".indexOf((/** @returns {RegExp} */ () => unknownCall())()) !== -1;",
			wantCount: 0,
		},
		{
			name:      "reassigned let function binding does not suppress diagnostic",
			file:      "case.ts",
			code:      "let getPattern = (): RegExp => /a/;\ngetPattern = () => \"a\";\n\"/a/\".indexOf(getPattern()) !== -1;",
			wantCount: 1,
		},
		{
			name:      "async function with JSDoc RegExp return does not suppress diagnostic",
			file:      "case.js",
			code:      "/** @returns {RegExp} */\nasync function getPattern() {}\n\"/a/\".indexOf(getPattern()) !== -1;",
			wantCount: 1,
		},
		{
			name:      "binding JSDoc callable type overrides arrow @returns",
			file:      "case.js",
			code:      "/** @type {() => string} */\nconst getPattern = /** @returns {RegExp} */ () => /a/;\n\"/a/\".indexOf(getPattern()) !== -1;",
			wantCount: 1,
		},
		{
			name:      "computed NaN via Number in source-only mode",
			file:      "case.js",
			code:      `[NaN].indexOf(Number("bad")) !== -1;`,
			wantCount: 0,
		},
		{
			name:      "computed NaN via Number.parseFloat in source-only mode",
			file:      "case.js",
			code:      `const needle = Number.parseFloat("bad"); [NaN].some(x => x === needle);`,
			wantCount: 0,
		},
		{
			name:      "computed NaN via Date.parse in source-only mode",
			file:      "case.js",
			code:      `[NaN].indexOf(Date.parse("")) !== -1;`,
			wantCount: 0,
		},
		{
			name:      "computed NaN via Date.parse alias in some source-only mode",
			file:      "case.js",
			code:      `const missing = Date.parse(""); [NaN].some(x => x === missing);`,
			wantCount: 0,
		},
		{
			name:      "invalid space-separated Date.parse in source-only mode",
			file:      "case.js",
			code:      `[NaN].indexOf(Date.parse("0000-00-00 00:00:00")) !== -1;`,
			wantCount: 0,
		},
		{
			name:      "invalid space-separated Date.parse alias in some source-only mode",
			file:      "case.js",
			code:      `const t = Date.parse("0000-00-00 00:00:00"); [NaN].some(x => x === t);`,
			wantCount: 0,
		},
		{
			name:      "invalid hour-24 fractional Date.parse in source-only mode",
			file:      "case.js",
			code:      `[NaN].indexOf(Date.parse("2024-01-01T24:00:00.0001Z")) !== -1;`,
			wantCount: 0,
		},
		{
			name:      "invalid hour-24 fractional Date.parse alias in some source-only mode",
			file:      "case.js",
			code:      `const t = Date.parse("2024-01-01T24:00:00.0001Z"); [NaN].some(x => x === t);`,
			wantCount: 0,
		},
		{
			name:      "invalid Date.parse divided by 1000 in indexOf/lastIndexOf/some source-only mode",
			file:      "case.js",
			code:      `const seconds = Date.parse("2024-13-01 00:00:00") / 1000; [NaN].indexOf(seconds) !== -1; [NaN].lastIndexOf(seconds) === -1; [NaN].some(t => t === seconds);`,
			wantCount: 0,
		},
		{
			name:      "Math.floor of invalid Date.parse in source-only mode",
			file:      "case.js",
			code:      `const seconds = Math.floor(Date.parse("2024-13-01 00:00:00") / 1000); [NaN].some(t => t === seconds);`,
			wantCount: 0,
		},
		{
			name:      "finite fallback Date.parse || 0 still reports in source-only mode",
			file:      "case.js",
			code:      `[NaN].indexOf(Date.parse("2024-13-01 00:00:00") || 0) !== -1;`,
			wantCount: 1,
		},
		{
			name:      "valid toUTCString Date.parse still reports in source-only mode",
			file:      "case.js",
			code:      `[0].indexOf(Date.parse("Thu, 01 Jan 1970 00:00:00 GMT")) !== -1;`,
			wantCount: 1,
		},
		{
			name:      "subtracting local timestamp from invalid ISO Date.parse skips in source-only mode",
			file:      "case.js",
			code:      `const start = Date.parse("2024-01-01T00:00:00"); const end = Date.parse("2024-13-01T00:00:00"); const elapsed = end - start; [NaN].indexOf(elapsed) !== -1; [NaN].lastIndexOf(elapsed) === -1; [NaN].some(t => t === elapsed);`,
			wantCount: 0,
		},
		{
			name:      "branching on parsed date skips when reachable branch may be NaN in source-only mode",
			file:      "case.js",
			code:      `const start = Date.parse("2024-01-01 00:00:00"); const end = Date.parse("2024-13-01 00:00:00"); const elapsed = start ? end - start : 0; [NaN].indexOf(elapsed) !== -1; [NaN].lastIndexOf(elapsed) === -1; [NaN].some(t => t === elapsed);`,
			wantCount: 0,
		},
		{
			name:      "date comparison fallback to undefined or Infinity skips in source-only mode",
			file:      "case.js",
			code:      `const start = Date.parse("2024-02-01T00:00:00"); const end = Date.parse("2024-01-01T00:00:00"); const d1 = Number(end >= start ? end - start : undefined); const d2 = (end >= start ? end - start : Infinity) % 1000; [NaN].indexOf(d1) !== -1; [NaN].lastIndexOf(d1) === -1; [NaN].some(t => t === d1); [NaN].indexOf(d2) !== -1; [NaN].some(t => t === d2);`,
			wantCount: 0,
		},
		{
			name:      "wrapped Date.parse and closed static NaN calls skip in source-only mode",
			file:      "case.js",
			code:      `const ms = Date.parse("2024-13-01 00:00:00"); const v1 = Number((ms / 1000).toFixed(2)); const v2 = Boolean(ms) ? ms : NaN; const v3 = Number((NaN).toFixed(2)); const v4 = +new Date("bad"); const N = Number; [NaN].indexOf(v1) !== -1; [NaN].lastIndexOf(v1) === -1; [NaN].some(t => t === v1); [NaN].indexOf(v2) !== -1; [NaN].lastIndexOf(v2) === -1; [NaN].some(t => t === v2); [NaN].indexOf(v3) !== -1; [NaN].indexOf(v4) !== -1; [NaN].indexOf(Number["NaN".normalize()]) !== -1; [NaN].lastIndexOf(Number["NaN".normalize()]) === -1; [NaN].some(t => t === Number["NaN".normalize()]); [NaN].indexOf(N.NaN) !== -1;`,
			wantCount: 0,
		},
		{
			name:      "bare local-timezone ISO Date.parse still reports in source-only mode",
			file:      "case.js",
			code:      `[0].indexOf(Date.parse("2024-01-01T00:00:00")) !== -1;`,
			wantCount: 1,
		},
		{
			name:      "three-element slice does not panic in source-only mode",
			file:      "case.js",
			code:      `[1].indexOf([1, 2, 3].slice()[0]) !== -1;`,
			wantCount: 1,
		},
		{
			name:      "sparse four-element slice does not panic in source-only mode",
			file:      "case.js",
			code:      `[1].indexOf([1, , 3, 4].slice()[3]) !== -1;`,
			wantCount: 1,
		},
		{
			name:      "computed NaN via Array#at in source-only mode",
			file:      "case.js",
			code:      `[NaN].indexOf(Number([].at(0))) !== -1;`,
			wantCount: 0,
		},
		{
			name:      "RegExp walk exhaustion fails closed on string receiver",
			file:      "case.js",
			code:      `"/a/".indexOf(` + buildDeepOrExpr(11) + ` || /a/) !== -1;`,
			wantCount: 0,
		},
		{
			name:      "RegExp walk exhaustion still reports on known array receiver",
			file:      "case.js",
			code:      `["/a/"].indexOf(` + buildDeepOrExpr(11) + ` || /a/) !== -1;`,
			wantCount: 1,
		},
		{
			name:      "35-binding unmodified let DAG with string leaves stays linear",
			file:      "case.js",
			code:      buildLetDAG(`'a'`, `'b'`, `['a']`, 35),
			wantCount: 1,
		},
		{
			name:      "35-binding unmodified let DAG with unknown leaves stays linear",
			file:      "case.js",
			code:      buildLetDAG(`unknownA()`, `unknownB()`, `str`, 35),
			wantCount: 1,
		},
		{
			name:      "35-binding unmodified let DAG propagating RegExp leaf skips string receiver",
			file:      "case.js",
			code:      buildLetDAG(`/a/`, `'b'`, `"/a/"`, 35),
			wantCount: 0,
		},
		{
			name:      "missing receiver does not panic",
			file:      "case.js",
			code:      ` .indexOf('a') !== -1`,
			wantCount: 0,
		},
		{
			name:      "missing second argument does not panic",
			file:      "case.js",
			code:      `arr.indexOf(a, ( )) !== -1`,
			wantCount: 0,
		},
		{
			name:      "empty parens argument does not panic",
			file:      "case.js",
			code:      `arr.indexOf(( )) !== -1`,
			wantCount: 0,
		},
		{
			name:      "missing receiver in some does not panic",
			file:      "case.js",
			code:      ` .some(x => x === 'a')`,
			wantCount: 0,
		},
		{
			name:      "missing callback body in some does not panic",
			file:      "case.js",
			code:      `values.some(x => )`,
			wantCount: 0,
		},
		{
			name:      "missing comparison rhs in some does not panic",
			file:      "case.js",
			code:      `values.some(x => x === )`,
			wantCount: 0,
		},
		{
			name: "const initialized from iterator-returning call skips some rewrite under wider jsdoc union",
			file: "case.js",
			code: `/** @returns {IteratorObject<number>} */
function getRows() {
  return [1, 2].values();
}
/** @type {IteratorObject<number> | number[]} */
const rows = getRows();
rows.some(x => x === 2);`,
			wantCount: 0,
		},
		{
			name: "const initialized from iterator-returning call skips some rewrite under jsdoc any",
			file: "case.js",
			code: `/** @returns {IteratorObject<number>} */
function getRows() {
  return [1, 2].values();
}
/** @type {any} */
const rows = getRows();
rows.some(x => x === 2);`,
			wantCount: 0,
		},
		{
			name:      "deprecated tag on plain array does not panic and still reports some",
			file:      "case.js",
			code:      "/** @deprecated */\nconst rows = [1, 2];\nrows.some(x => x === 2);",
			wantCount: 1,
		},
	}

	root := fixtures.GetRootDir()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			file := tspath.ResolvePath(root.Dir, tc.file)
			fs := hostfs.NewOverlayVFS(root.FS, map[string]string{file: tc.code})
			prog, err := program.NewFromRoots(program.RootOptions{
				Host:            hostfs.CreateCompilerHost(root.Dir, fs),
				RootFileNames:   []string{file},
				CompilerOptions: program.SourceOnlyCompilerOptions(),
				SingleThreaded:  true,
			})
			if err != nil {
				t.Fatal(err)
			}
			var diagnostics []rule.RuleDiagnostic
			engine.LintSingleFile(engine.LintSingleFileOptions{
				Program: prog,
				File:    file,
				GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
					return []rule.ConfiguredRule{{
						Name:     prefer_includes.PreferIncludesRule.Name,
						Severity: rule.SeverityError,
						Run:      func(ctx rule.RuleContext) rule.RuleListeners { return prefer_includes.PreferIncludesRule.Run(ctx, nil) },
					}}
				},
				Consumer: rule.DiagnosticConsumer{
					Demand: rule.EditDemandAll,
					Report: func(d rule.RuleDiagnostic) {
						diagnostics = append(diagnostics, d)
					},
				},
			})
			if len(diagnostics) != tc.wantCount {
				t.Fatalf("got %d diagnostics, want %d: %+v", len(diagnostics), tc.wantCount, diagnostics)
			}
		})
	}
}

func TestPreferIncludesEditDemand(t *testing.T) {
	t.Run("typed", func(t *testing.T) {
		const code = "declare const values: string[], flags: boolean[];\n" +
			"declare function next(): string;\n" +
			"values.indexOf('a') !== -1;\n" +
			"values.some(x => x === 'a');\n" +
			"values.some(x => x === next());\n" +
			"flags.some(flag => flag);\n" +
			"values.some(x => x === /* keep */ next());\n" +
			"values.indexOf(/* keep */ 'a') !== -1;\n"

		tsProgram, sf, err := rule_tester.NewProgramHelper(fixtures.GetRootDir()).CreateTestProgram(code, "edit-demand.ts", "tsconfig.json")
		if err != nil {
			t.Fatal(err)
		}
		assertEditDemand(t, program.NewFromCompiler(tsProgram), sf.FileName().AsString(), 6,
			map[int]bool{0: true, 1: true, 3: true},
			map[int]bool{2: true},
		)
	})

	t.Run("source-only", func(t *testing.T) {
		const code = "values.indexOf('a') !== -1;\n" +
			"values.some(x => x === 'a');\n" +
			"values.some(x => x === next());\n" +
			"values.some(x => x === /* keep */ next());\n" +
			"values.indexOf(/* keep */ 'a') !== -1;\n"

		root := fixtures.GetRootDir()
		file := tspath.ResolvePath(root.Dir, "edit-demand.js")
		fs := hostfs.NewOverlayVFS(root.FS, map[string]string{file: code})
		prog, err := program.NewFromRoots(program.RootOptions{
			Host:            hostfs.CreateCompilerHost(root.Dir, fs),
			RootFileNames:   []string{file},
			CompilerOptions: program.SourceOnlyCompilerOptions(),
			SingleThreaded:  true,
		})
		if err != nil {
			t.Fatal(err)
		}
		assertEditDemand(t, prog, file, 5,
			map[int]bool{0: true, 1: true},
			map[int]bool{2: true},
		)
	})
}

func assertEditDemand(t *testing.T, prog *program.Program, file string, wantCount int, fixIndices, suggestionIndices map[int]bool) {
	t.Helper()
	target := prefer_includes.PreferIncludesRule
	var all []rule.RuleDiagnostic
	for _, demand := range []rule.EditDemand{rule.EditDemandAll, rule.EditDemandNone, rule.EditDemandAutofix, rule.EditDemandSuggestion} {
		var diagnostics []rule.RuleDiagnostic
		engine.LintSingleFile(engine.LintSingleFileOptions{
			Program: prog,
			File:    file,
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name:     target.Name,
					Severity: rule.SeverityError,
					Run:      func(ctx rule.RuleContext) rule.RuleListeners { return target.Run(ctx, nil) },
				}}
			},
			Consumer: rule.DiagnosticConsumer{
				Demand: demand,
				Report: func(d rule.RuleDiagnostic) {
					diagnostics = append(diagnostics, d)
				},
			},
		})
		if len(diagnostics) != wantCount {
			t.Fatalf("demand %d: got %d diagnostics, want %d", demand, len(diagnostics), wantCount)
		}
		if demand == rule.EditDemandAll {
			all = diagnostics
		}
		for i, d := range diagnostics {
			if d.Range != all[i].Range || !reflect.DeepEqual(d.Message, all[i].Message) {
				t.Errorf("demand %d changed diagnostic %d", demand, i)
			}
			wantFix := fixIndices[i] && demand&rule.EditDemandAutofix != 0
			if (d.FixesPtr != nil && len(*d.FixesPtr) > 0) != wantFix || (wantFix && !reflect.DeepEqual(d.FixesPtr, all[i].FixesPtr)) {
				t.Errorf("demand %d: unexpected fixes for diagnostic %d: %+v", demand, i, d.FixesPtr)
			}
			wantSuggestion := suggestionIndices[i] && demand&rule.EditDemandSuggestion != 0
			if (d.Suggestions != nil && len(*d.Suggestions) > 0) != wantSuggestion || (wantSuggestion && !reflect.DeepEqual(d.Suggestions, all[i].Suggestions)) {
				t.Errorf("demand %d: unexpected suggestions for diagnostic %d: %+v", demand, i, d.Suggestions)
			}
		}
	}
}

func TestPreferIncludesCrossFileNaN(t *testing.T) {
	root := fixtures.GetRootDir()
	fileA := tspath.ResolvePath(root.Dir, "cross_nan_a.ts")
	fileB := tspath.ResolvePath(root.Dir, "cross_nan_b.ts")
	fs := hostfs.NewOverlayVFS(root.FS, map[string]string{
		fileA: `let needle = NaN;
const data = [NaN];
let safe = "ok";
`,
		fileB: `[NaN].indexOf(needle) !== -1;
[NaN].indexOf(data[0]) !== -1;
[NaN].some(x => x === needle);
[NaN].some(x => x === data[0]);
["ok"].indexOf(safe) !== -1;
`,
	})
	tsProgram, err := hostfs.CreateProgram(true, fs, root.Dir, "tsconfig.json", hostfs.CreateCompilerHost(root.Dir, fs))
	if err != nil {
		t.Fatal(err)
	}
	prog := program.NewFromCompiler(tsProgram)
	sourceB := prog.GetSourceFile(fileB).Text()

	var diagnostics []rule.RuleDiagnostic
	engine.LintSingleFile(engine.LintSingleFileOptions{
		Program: prog,
		File:    fileB,
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:     prefer_includes.PreferIncludesRule.Name,
				Severity: rule.SeverityError,
				Run:      func(ctx rule.RuleContext) rule.RuleListeners { return prefer_includes.PreferIncludesRule.Run(ctx, nil) },
			}}
		},
		Consumer: rule.DiagnosticConsumer{
			Demand: rule.EditDemandAll,
			Report: func(d rule.RuleDiagnostic) {
				diagnostics = append(diagnostics, d)
			},
		},
	})

	// Only `["ok"].indexOf(safe) !== -1;` should be reported; cross-file
	// `let needle = NaN` and `const data = [NaN]` must stay withheld so autofix
	// does not flip `false` to `true` at runtime.
	if len(diagnostics) != 1 {
		t.Fatalf("got %d diagnostics, want 1: %+v", len(diagnostics), diagnostics)
	}
	lineStart := strings.LastIndex(sourceB[:diagnostics[0].Range.Pos()], "\n") + 1
	lineEnd := strings.Index(sourceB[lineStart:], "\n")
	if lineEnd < 0 {
		lineEnd = len(sourceB) - lineStart
	}
	gotLine := sourceB[lineStart : lineStart+lineEnd]
	if gotLine != `["ok"].indexOf(safe) !== -1;` {
		t.Fatalf("unexpected diagnostic on line %q, want %q", gotLine, `["ok"].indexOf(safe) !== -1;`)
	}
}

func TestPreferIncludesCrossFileSparseArray(t *testing.T) {
	root := fixtures.GetRootDir()
	fileA := tspath.ResolvePath(root.Dir, "cross_sparse_a.ts")
	fileB := tspath.ResolvePath(root.Dir, "cross_sparse_b.ts")
	fs := hostfs.NewOverlayVFS(root.FS, map[string]string{
		fileA: `const sparse = [, 1];
const sparseCtor = new Array(2);
const dense = [1, 2];
declare const ext: (number | undefined)[];
`,
		fileB: `sparse.indexOf(undefined) !== -1;
sparse.some(x => x === undefined);
sparseCtor.indexOf(undefined) !== -1;
sparse.indexOf(1) !== -1;
dense.indexOf(undefined) !== -1;
ext.indexOf(undefined) !== -1;
`,
	})
	tsProgram, err := hostfs.CreateProgram(true, fs, root.Dir, "tsconfig.json", hostfs.CreateCompilerHost(root.Dir, fs))
	if err != nil {
		t.Fatal(err)
	}
	prog := program.NewFromCompiler(tsProgram)
	sourceB := prog.GetSourceFile(fileB).Text()

	var diagnostics []rule.RuleDiagnostic
	engine.LintSingleFile(engine.LintSingleFileOptions{
		Program: prog,
		File:    fileB,
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:     prefer_includes.PreferIncludesRule.Name,
				Severity: rule.SeverityError,
				Run:      func(ctx rule.RuleContext) rule.RuleListeners { return prefer_includes.PreferIncludesRule.Run(ctx, nil) },
			}}
		},
		Consumer: rule.DiagnosticConsumer{
			Demand: rule.EditDemandAll,
			Report: func(d rule.RuleDiagnostic) {
				diagnostics = append(diagnostics, d)
			},
		},
	})

	wantLines := []string{
		`sparse.indexOf(1) !== -1;`,
		`dense.indexOf(undefined) !== -1;`,
		`ext.indexOf(undefined) !== -1;`,
	}
	if len(diagnostics) != len(wantLines) {
		t.Fatalf("got %d diagnostics, want %d: %+v", len(diagnostics), len(wantLines), diagnostics)
	}
	for i, d := range diagnostics {
		lineStart := strings.LastIndex(sourceB[:d.Range.Pos()], "\n") + 1
		lineEnd := strings.Index(sourceB[lineStart:], "\n")
		if lineEnd < 0 {
			lineEnd = len(sourceB) - lineStart
		}
		gotLine := sourceB[lineStart : lineStart+lineEnd]
		if gotLine != wantLines[i] {
			t.Fatalf("diagnostic %d on line %q, want %q", i, gotLine, wantLines[i])
		}
	}
}
