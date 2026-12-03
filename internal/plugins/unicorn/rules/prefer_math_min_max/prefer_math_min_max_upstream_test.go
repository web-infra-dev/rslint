package prefer_math_min_max_test

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/rules/prefer_math_min_max"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/testutil"
)

// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v80.0.0/test/prefer-math-min-max.js
// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v80.0.0/docs/rules/prefer-math-min-max.md
// Diagnostic ranges and suggestions use Unicorn 80.0.0 and ESLint 10.16.0.
func TestPreferMathMinMaxUpstream(t *testing.T) {
	// Repeated TypeScript cases use the Go tester's compiler program here.
	// Source-only TypeScript cases are tested separately below, and the JS
	// mirror runs them with and without a project.
	valid := []rule_tester.ValidTestCase{
		// String initializers and parameter defaults
		{FileName: "input.js", Code: `const value = "1"; value > 2 ? 2 : value;`},
		{FileName: "input.js", Code: "const value = `1`; value > 2 ? 2 : value;"},
		{FileName: "input.js", Code: "const value = ``; value < 2 ? value : 2;"},
		{FileName: "input.js", Code: "const value = `\\u0031`; value > 2 ? value : 2;"},
		{FileName: "input.js", Code: `function foo(value = "1") { return value > 2 ? 2 : value; }`},
		{FileName: "input.js", Code: "function foo(value = `1`) { return value > 2 ? 2 : value; }"},
		{FileName: "input.js", Code: "function foo(value = ``) { return value < 2 ? value : 2; }"},

		// Preserved and discarded comments
		{FileName: "input.js", Code: `const value = 1n; (/* keep */ value) > 0 ? value : 0;`},

		// BigInt and number JSDoc in JavaScript
		{FileName: "input.js", Code: `/** @param {bigint} input */ function run(input) { const value = input * 2n; return value > 0 ? value : 0; }`},
		{FileName: "input.js", Code: `/** @type {bigint} */ let value; value > 0 ? 0 : value;`},
		{FileName: "input.js", Code: `/** @param {bigint} value */ function run(value) { return value > 0 ? value : 0; }`},
		{FileName: "input.js", Code: `/** @param {number | bigint} value */ function run(value, limit) { return value < limit ? limit : value; }`},
		{FileName: "input.js", Code: `/** @param {?bigint} value */ function run(value) { return value <= 0 ? value : 0; }`},
		{FileName: "input.js", Code: `/** @param {bigint} [value] */ function run(value) { return value >= 0 ? 0 : value; }`},
		{FileName: "input.js", Code: `/** @param {number | bigint} limit */ function run(value, limit) { return limit > value ? limit : value; }`},
		{FileName: "input.js", Code: `/** @returns {number | bigint} */ function read() { return source; } let value = read(); value > 0 ? value : 0;`},
		{FileName: "input.js", Code: `/** @returns {number | bigint} */ function read() { return source; } function run(value = read()) { return value > 0 ? value : 0; }`},
		{FileName: "input.js", Code: `/** @param {number | bigint} input */ function run(input) { const value = -input; return value < 0 ? value : 0; }`},

		// JSDoc on TypeScript parameters
		{FileName: "input.ts", Code: `/** @param {bigint} value */ function run(value) { return value > 0 ? value : 0; }`},
		{FileName: "input.ts", Code: `/** @param {number | bigint} limit */ function run(value, limit) { return value < limit ? value : limit; }`},

		// JSDoc with the JavaScript parser
		{FileName: "input.js", Code: `/** @returns {bigint} */ function read() { return source; } const value = read(); value > 0 ? value : 0;`},
		{FileName: "input.js", Code: `/** @param {() => bigint} read */ function run(read) { const value = read(); return value > 0 ? value : 0; }`},
		{FileName: "input.js", Code: `/** @type {bigint} */ const value = source; const alias = value; alias < 0 ? alias : 0;`},
		{FileName: "input.js", Code: `/** @returns {bigint} */ function read() { return source; } function run(value = read()) { return value > 0 ? value : 0; }`},
		{FileName: "input.js", Code: `/** @param {bigint} first
 * @param {bigint} second */
function run(first, second) { const value = condition ? first : second; return value > 0 ? value : 0; }`},

		// JSDoc in TypeScript mode
		{FileName: "input.ts", Code: `/** @returns {bigint} */ function read() { return source; } const value = read(); value > 0 ? value : 0;`},
		{FileName: "input.ts", Code: `/** @param {() => bigint} read */ function run(read) { const value = read(); return value > 0 ? value : 0; }`},
		{FileName: "input.ts", Code: `/** @type {bigint} */ const value = source; const alias = value; alias < 0 ? alias : 0;`},
		{FileName: "input.ts", Code: `/** @returns {bigint} */ function read() { return source; } function run(value = read()) { return value > 0 ? value : 0; }`},
		{FileName: "input.ts", Code: `/** @param {bigint} first
 * @param {bigint} second */
function run(first, second) { const value = condition ? first : second; return value > 0 ? value : 0; }`},

		// Native return type precedence in TypeScript mode
		{FileName: "input.ts", Code: `/** @returns {number} */ function read(): bigint { return source; } const value = read(); value > 0 ? value : 0;`},

		// JavaScript snapshots
		{FileName: "input.js", Code: `height > 10 ? height : 20`},
		{FileName: "input.js", Code: `height > 50 ? Math.min(50, height) : height`},
		{FileName: "input.js", Code: `foo ? foo : bar`},
		{FileName: "input.js", Code: `foo > 10n ? 10n : foo`},
		{FileName: "input.js", Code: `foo > BigInt(10) ? BigInt(10) : foo`},
		{FileName: "input.js", Code: `new Date() > foo ? foo : new Date()`},
		{FileName: "input.js", Code: `foo > new Date(0) ? new Date(0) : foo`},
		{FileName: "input.js", Code: `var now = new Date();
var later = new Date();
var value = now > later ? later : now;`},
		{FileName: "input.js", Code: `const start = new Date();
var value = start > foo ? foo : start;`},
		{FileName: "input.js", Code: `const start = new Date();
function foo() {
	return start > foo ? foo : start;
}`},
		{FileName: "input.js", Code: `const start = 'text';
function foo() {
	return start > foo ? foo : start;
}`},
		{FileName: "input.js", Code: `const a = BigInt(1);
const value = a > 0 ? 0 : a;`},
		{FileName: "input.js", Code: `const a = -1n;
const value = a > 0 ? 0 : a;`},
		{FileName: "input.js", Code: `function foo(a = BigInt(1)) {
	return a > 0 ? 0 : a;
}`},
		{FileName: "input.js", Code: `function foo(a = 'string', b) {
  return a > b ? a : b;
}`},

		// TypeScript snapshots (known non-numbers and unknown operands)
		{FileName: "input.ts", Code: `function foo(a, b) {
	return (a as bigint) > b ? a : b;
}`},
		{FileName: "input.ts", Code: `function foo(a, b) {
	return (a as string) > b ? a : b;
}`},
		{FileName: "input.ts", Code: `function foo(a, b) {
	return (<bigint>a) > b ? a : b;
}`},
		{FileName: "input.ts", Code: `function foo(a, b) {
	return (<string>a) > b ? a : b;
}`},
		{FileName: "input.ts", Code: `function foo(a: string, b) {
	return a > b ? a : b;
}`},
		{FileName: "input.ts", Code: `function foo(a, b: string) {
	return a > b ? a : b;
}`},
		{FileName: "input.ts", Code: `function foo(a: bigint, b: bigint) {
	return a > b ? a : b;
}`},
		{FileName: "input.ts", Code: `function foo(a: Date, b: Date) {
	return a > b ? a : b;
}`},
		{FileName: "input.ts", Code: `var foo: Date;
var bar: Date;
var value = foo > bar ? bar : foo;`},
		{FileName: "input.ts", Code: `var foo = 10;
var bar = '20';

var value = foo > bar ? bar : foo;`},
		{FileName: "input.ts", Code: `var foo = 10;
var bar: string;

var value = foo > bar ? bar : foo;`},
		{FileName: "input.ts", Code: `function foo(a, b) {
	return (a as string)! > b ? (a as string)! : b;
}`},
		{FileName: "input.ts", Code: `function foo(a, b) {
	return (<string>a)! > b ? (<string>a)! : b;
}`},
		{FileName: "input.ts", Code: `function foo(a, b) {
	return (a as Foo) > b ? a : b;
}`},
		{FileName: "input.ts", Code: `function foo(a, b) {
	return (a as number) > b ? a : b;
}`},
		{FileName: "input.ts", Code: `function foo(a, b) {
	return (a as unknown as number) > b ? a : b;
}`},
		{FileName: "input.ts", Code: `var foo = 10;

var value = foo > bar ? bar : foo;`},
		{FileName: "input.ts", Code: `function foo(a, b) {
	return (a as number) > b ? (a as number) : b;
}`},
		{FileName: "input.ts", Code: `function foo(a, b) {
	return (<number>a) > b ? (<number>a) : b;
}`},
		{FileName: "input.ts", Code: `function foo(a, b) {
	return a! > b ? a! : b;
}`},
		{FileName: "input.ts", Code: `function foo(a, b) {
	return (a as Number) > b ? a : b;
}`},

		// Non-number expressions in JavaScript
		{FileName: "input.js", Code: `const a = [f()] > 0 ? 0 : [f()];`},
		{FileName: "input.js", Code: `const a = ({a: f()}) > 0 ? 0 : ({a: f()});`},
		{FileName: "input.js", Code: "const a = `${x}` > 0 ? 0 : `${x}`;"},
		{FileName: "input.js", Code: "const a = `1` > 0 ? 0 : `1`;"},
		{FileName: "input.js", Code: `const a = [() => f()] > 0 ? 0 : [() => f()];`},

		// Inferred callback parameters and non-number TypeScript types
		{FileName: "input.ts", Code: `const bigIntMax = (...args: bigint[]) => args.reduce((previous, current) => current > previous ? current : previous, BigInt(Number.MIN_SAFE_INTEGER));`},
		{FileName: "input.ts", Code: `function maximum(first: any, second: any) { return first > second ? first : second; }`},
		{FileName: "input.ts", Code: `function maximum(first: unknown, second: unknown) { return first > second ? first : second; }`},
		{FileName: "input.ts", Code: `function maximum(first, second) { return first > second ? first : second; }`},
		{FileName: "input.ts", Code: `function maximum(value: number | undefined) { return value > 0 ? value : 0; }`},
		{FileName: "input.ts", Code: `function maximum(value: Number) { return value > 0 ? value : 0; }`},

		// JSDoc non-number annotations in JavaScript
		{FileName: "input.js", Code: `/** @param {string} value */ function run(value) { return value > 0 ? value : 0; }`},
		{FileName: "input.js", Code: `/** @param {boolean} value */ function run(value) { return value < 0 ? value : 0; }`},
		{FileName: "input.js", Code: `/** @param {Date} value */ function run(value) { return value > 0 ? value : 0; }`},
		{FileName: "input.js", Code: `/** @param {number | string} value */ function run(value) { return value > 0 ? value : 0; }`},

		// Direct non-number literals, built-in conversions, and nullish operands
		{FileName: "input.js", Code: `"10" > value ? "10" : value;`},
		{FileName: "input.js", Code: "`10` < value ? `10` : value;"},
		{FileName: "input.js", Code: `true > value ? true : value;`},
		{FileName: "input.js", Code: `Boolean(input) > value ? Boolean(input) : value;`},
		{FileName: "input.js", Code: `String(input) < value ? String(input) : value;`},
		{FileName: "input.js", Code: `const values = []; values > value ? values : value;`},
		{FileName: "input.js", Code: `[] < value ? [] : value;`},
		{FileName: "input.js", Code: `null > value ? null : value;`},
		{FileName: "input.js", Code: `undefined < value ? value : undefined;`},
		{FileName: "input.js", Code: `void 0 > value ? void 0 : value;`},

		// Object, function, class, regex, and new expressions
		{FileName: "input.js", Code: `({}) > other ? ({}) : other;`},
		{FileName: "input.js", Code: `const value = ({}); const alias = value; alias < other ? alias : other;`},
		{FileName: "input.js", Code: `/pattern/ > other ? /pattern/ : other;`},
		{FileName: "input.js", Code: `const value = /pattern/; const alias = value; alias < other ? alias : other;`},
		{FileName: "input.js", Code: `(() => 1) > other ? (() => 1) : other;`},
		{FileName: "input.js", Code: `const value = (() => 1); const alias = value; alias < other ? alias : other;`},
		{FileName: "input.js", Code: `(function () {}) > other ? (function () {}) : other;`},
		{FileName: "input.js", Code: `const value = (function () {}); const alias = value; alias < other ? alias : other;`},
		{FileName: "input.js", Code: `(class {}) > other ? (class {}) : other;`},
		{FileName: "input.js", Code: `const value = (class {}); const alias = value; alias < other ? alias : other;`},
		{FileName: "input.js", Code: `new Number(1) > other ? new Number(1) : other;`},
		{FileName: "input.js", Code: `const value = new Number(1); const alias = value; alias < other ? alias : other;`},
		{FileName: "input.js", Code: `new CustomValue() > other ? new CustomValue() : other;`},
		{FileName: "input.js", Code: `const value = new CustomValue(); const alias = value; alias < other ? alias : other;`},
		{FileName: "input.js", Code: `null > other ? null : other;`},
		{FileName: "input.js", Code: `const value = null; const alias = value; alias < other ? alias : other;`},
		{FileName: "input.js", Code: `undefined > other ? undefined : other;`},
		{FileName: "input.js", Code: `const value = undefined; const alias = value; alias < other ? alias : other;`},
		{FileName: "input.js", Code: `void effect() > other ? void effect() : other;`},
		{FileName: "input.js", Code: `const value = void effect(); const alias = value; alias < other ? alias : other;`},
		{FileName: "input.js", Code: `const value = condition ? {} : 1; value > other ? value : other;`},
		{FileName: "input.js", Code: `const value = (effect(), {}); value < other ? value : other;`},

		// Defaults and mutable initializers
		{FileName: "input.js", Code: `function minimum(value = []) { return value > 0 ? 0 : value; }`},
		{FileName: "input.js", Code: `let value = []; value > 0 ? 0 : value;`},
		{FileName: "input.js", Code: `var value = []; value > 0 ? 0 : value;`},
		{FileName: "input.js", Code: `function minimum(value = {}) { return value > 0 ? 0 : value; }`},
		{FileName: "input.js", Code: `let value = {}; value > 0 ? 0 : value;`},
		{FileName: "input.js", Code: `var value = {}; value > 0 ? 0 : value;`},
		{FileName: "input.js", Code: `function minimum(value = new Date()) { return value > 0 ? 0 : value; }`},
		{FileName: "input.js", Code: `let value = new Date(); value > 0 ? 0 : value;`},
		{FileName: "input.js", Code: `var value = new Date(); value > 0 ? 0 : value;`},
		{FileName: "input.js", Code: `function minimum(value = String(input)) { return value > 0 ? 0 : value; }`},
		{FileName: "input.js", Code: `let value = String(input); value > 0 ? 0 : value;`},
		{FileName: "input.js", Code: `var value = String(input); value > 0 ? 0 : value;`},
		{FileName: "input.js", Code: `function minimum(value = Boolean(input)) { return value > 0 ? 0 : value; }`},
		{FileName: "input.js", Code: `let value = Boolean(input); value > 0 ? 0 : value;`},
		{FileName: "input.js", Code: `var value = Boolean(input); value > 0 ? 0 : value;`},
		{FileName: "input.js", Code: `function minimum(value = undefined) { return value > 0 ? 0 : value; }`},
		{FileName: "input.js", Code: `let value = undefined; value > 0 ? 0 : value;`},
		{FileName: "input.js", Code: `var value = undefined; value > 0 ? 0 : value;`},
		{FileName: "input.js", Code: `function minimum(value = void effect()) { return value > 0 ? 0 : value; }`},
		{FileName: "input.js", Code: `let value = void effect(); value > 0 ? 0 : value;`},
		{FileName: "input.js", Code: `var value = void effect(); value > 0 ? 0 : value;`},

		// Destructured non-number bindings in typed TypeScript
		{FileName: "input.ts", Code: `const {value} = {value: "text"}; value > 0 ? value : 0;`},
		{FileName: "input.ts", Code: `const [value] = [1n]; value > 0 ? value : 0;`},

		// Documentation examples
		{FileName: "input.js", Code: `Math.min(height, 50);`},
		{FileName: "input.js", Code: `Math.max(height, 50);`},

		// Runtime regression inputs
		{FileName: "input.js", Code: `/** @param {bigint} value */ function run(value) { return value < 0 ? value : 0; } run(-5n);`},
		{FileName: "input.js", Code: `/** @param {bigint} value */ function run(value) { return value > 0 ? value : 0; } run(5n);`},
	}
	invalid := []rule_tester.InvalidTestCase{
		// Comments inside operand parentheses
		minMaxCase("input.js", `(/* keep */ height) > 50 ? 50 : height;`, "min", 1, 1, 1, 39, `Math.min((/* keep */ height), 50);`),
		minMaxCase("input.js", `height < (50 /* keep */) ? 50 : height;`, "max", 1, 1, 1, 39, `Math.max(height, (50 /* keep */));`),

		// Preserved and discarded comments
		minMaxCase("input.js", `((height /* keep */)) >= 50 ? 50 : height;`, "min", 1, 1, 1, 42, `Math.min(((height /* keep */)), 50);`),
		minMaxCase("input.js", `(/* left */ height) > (50 /* right */) ? height : 50;`, "max", 1, 1, 1, 53, `Math.max((/* left */ height), (50 /* right */));`),
		minMaxCase("input.js", "height < (50 // keep\r\n) ? height : 50;", "min", 1, 1, 2, 16, "Math.min(height, (50 // keep\r\n));"),
		minMaxCase("input.js", `(/* keep */ first, height) < 50 ? 50 : (first, height);`, "max", 1, 1, 1, 55, `Math.max((/* keep */ first, height), 50);`),
		minMaxCase("input.ts", `(height as /* keep */ number) > 50 ? 50 : height;`, "min", 1, 1, 1, 49, `Math.min(height as /* keep */ number, 50);`),
		minMaxCase("input.js", `(height /* discard */ > 50) ? 50 : height;`, "min", 1, 1, 1, 42, ""),
		minMaxCase("input.js", `(/* discard */ height > 50) ? 50 : height;`, "min", 1, 1, 1, 42, ""),
		minMaxCase("input.js", `height > 50 ? 50 : (/* discard */ height);`, "min", 1, 1, 1, 42, ""),
		minMaxCase("input.js", `(/* keep */ read()) > 50 ? 50 : read();`, "min", 1, 1, 1, 39, ""),

		// BigInt and number JSDoc in JavaScript
		minMaxCase("input.js", `/** @param {number} value */ function run(value) { return value > 0 ? 0 : value; }`, "min", 1, 59, 1, 80, `/** @param {number} value */ function run(value) { return Math.min(value, 0); }`),
		minMaxCase("input.js", `/** @param {number} value */ function run(value) { return value > 0 ? value : 0; }`, "max", 1, 59, 1, 80, `/** @param {number} value */ function run(value) { return Math.max(value, 0); }`),

		// JSDoc on TypeScript parameters
		minMaxCase("input.ts", `/** @param {bigint} value */ function run(value: number) { return value > 0 ? value : 0; }`, "max", 1, 67, 1, 88, `/** @param {bigint} value */ function run(value: number) { return Math.max(value, 0); }`),

		// JSDoc with the JavaScript parser
		minMaxCase("input.js", `/** @returns {number} */ function read() { return source; } const value = read(); value > 0 ? value : 0;`, "max", 1, 83, 1, 104, `/** @returns {number} */ function read() { return source; } const value = read(); Math.max(value, 0);`),

		// JSDoc in TypeScript mode
		minMaxCase("input.ts", `/** @returns {number} */ function read() { return source; } const value = read(); value > 0 ? value : 0;`, "max", 1, 83, 1, 104, `/** @returns {number} */ function read() { return source; } const value = read(); Math.max(value, 0);`),

		// Native return type precedence in TypeScript mode
		minMaxCase("input.ts", `/** @returns {bigint} */ function read(): number { return source; } const value = read(); value > 0 ? value : 0;`, "max", 1, 91, 1, 112, `/** @returns {bigint} */ function read(): number { return source; } const value = read(); Math.max(value, 0);`),

		// NaN and signed zero
		minMaxCase("input.js", `const value = NaN; value > 0 ? value : 0;`, "max", 1, 20, 1, 41, `const value = NaN; Math.max(value, 0);`),
		minMaxCase("input.js", `const value = -0; value < 0 ? value : 0;`, "min", 1, 19, 1, 40, `const value = -0; Math.min(value, 0);`),

		// JavaScript snapshots
		minMaxCase("input.js", `height > 50 ? 50 : height`, "min", 1, 1, 1, 26, `Math.min(height, 50)`),
		minMaxCase("input.js", `height >= 50 ? 50 : height`, "min", 1, 1, 1, 27, `Math.min(height, 50)`),
		minMaxCase("input.js", `height < 50 ? height : 50`, "min", 1, 1, 1, 26, `Math.min(height, 50)`),
		minMaxCase("input.js", `height <= 50 ? height : 50`, "min", 1, 1, 1, 27, `Math.min(height, 50)`),
		minMaxCase("input.js", `height > maxHeight ? maxHeight : height`, "min", 1, 1, 1, 40, `Math.min(height, maxHeight)`),
		minMaxCase("input.js", `height < maxHeight ? height : maxHeight`, "min", 1, 1, 1, 40, `Math.min(height, maxHeight)`),
		minMaxCase("input.js", `window.height > 50 ? 50 : window.height`, "min", 1, 1, 1, 40, `Math.min(window.height, 50)`),
		minMaxCase("input.js", `window.height < 50 ? window.height : 50`, "min", 1, 1, 1, 40, `Math.min(window.height, 50)`),
		minMaxCase("input.js", `height > 50 ? height : 50`, "max", 1, 1, 1, 26, `Math.max(height, 50)`),
		minMaxCase("input.js", `height >= 50 ? height : 50`, "max", 1, 1, 1, 27, `Math.max(height, 50)`),
		minMaxCase("input.js", `height < 50 ? 50 : height`, "max", 1, 1, 1, 26, `Math.max(height, 50)`),
		minMaxCase("input.js", `height <= 50 ? 50 : height`, "max", 1, 1, 1, 27, `Math.max(height, 50)`),
		minMaxCase("input.js", `height > maxHeight ? height : maxHeight`, "max", 1, 1, 1, 40, `Math.max(height, maxHeight)`),
		minMaxCase("input.js", `height < maxHeight ? maxHeight : height`, "max", 1, 1, 1, 40, `Math.max(height, maxHeight)`),
		minMaxCase("input.js", `function a() {
	return +foo > 10 ? 10 : +foo
}`, "min", 2, 9, 2, 30, `function a() {
	return Math.min(+foo, 10)
}`),
		minMaxCase("input.js", `function a() {
	return+foo > 10 ? 10 : +foo
}`, "min", 2, 8, 2, 29, `function a() {
	return Math.min(+foo, 10)
}`),
		minMaxCase("input.js", `(0,foo) > 10 ? 10 : (0,foo)`, "min", 1, 1, 1, 28, `Math.min((0,foo), 10)`),
		minMaxCase("input.js", `foo > (0,bar) ? foo : (0,bar)`, "max", 1, 1, 1, 30, `Math.max(foo, (0,bar))`),
		minMaxCase("input.js", `Number(x) > 50 ? 50 : Number(x)`, "min", 1, 1, 1, 32, ""),
		minMaxCase("input.js", `foo.bar() > 10 ? 10 : foo.bar()`, "min", 1, 1, 1, 32, ""),
		minMaxCase("input.js", `async function foo() {
	return await foo.bar() > 10 ? 10 : await foo.bar()
}`, "min", 2, 9, 2, 52, ""),
		minMaxCase("input.js", `async function foo() {
	await(+foo > 10 ? 10 : +foo)
}`, "min", 2, 8, 2, 29, `async function foo() {
	await (Math.min(+foo, 10))
}`),
		minMaxCase("input.js", `function foo() {
	return(foo.bar() > 10) ? 10 : foo.bar()
}`, "min", 2, 8, 2, 41, ""),
		minMaxCase("input.js", `function* foo() {
	yield+foo > 10 ? 10 : +foo
}`, "min", 2, 7, 2, 28, `function* foo() {
	yield Math.min(+foo, 10)
}`),
		minMaxCase("input.js", `export default+foo > 10 ? 10 : +foo`, "min", 1, 15, 1, 36, `export default Math.min(+foo, 10)`),
		minMaxCase("input.js", `foo.length > bar.length ? bar.length : foo.length`, "min", 1, 1, 1, 50, `Math.min(foo.length, bar.length)`),

		// Comments outside comparison operands
		minMaxCase("input.js", `const value = height > // keep
	50 ? 50 : height;`, "min", 1, 15, 2, 18, ""),
		minMaxCase("input.js", `const value = height > /* keep */ 50 ? 50 : height;`, "min", 1, 15, 1, 51, ""),
		minMaxCase("input.js", `const value = height > 50 /* keep */ ? 50 : height;`, "min", 1, 15, 1, 51, ""),
		minMaxCase("input.js", `const value = height > 50 ? 50 /* keep */ : height;`, "min", 1, 15, 1, 51, ""),
		minMaxCase("input.js", `const value = height > 50 ? /* keep */ 50 : height;`, "min", 1, 15, 1, 51, ""),
		minMaxCase("input.js", `const value = height > 50 ? 50 : height;`, "min", 1, 15, 1, 40, `const value = Math.min(height, 50);`),

		// TypeScript snapshots
		minMaxCase("input.ts", `var foo: number;
var bar: number;

var value = foo > bar ? bar : foo;`, "min", 4, 13, 4, 34, `var foo: number;
var bar: number;

var value = Math.min(foo, bar);`),
		minMaxCase("input.ts", `function minimum(value, limit: number) { return (value as number) < limit ? value : limit; }`, "min", 1, 49, 1, 90,
			`function minimum(value, limit: number) { return Math.min(value as number, limit); }`),
		minMaxCase("input.ts", `function minimum(value, limit: number) { return (<number>value) < limit ? value : limit; }`, "min", 1, 49, 1, 88,
			`function minimum(value, limit: number) { return Math.min(<number>value, limit); }`),
		minMaxCase("input.ts", `function minimum(value: number, limit: number) { return value! < limit ? value! : limit; }`, "min", 1, 57, 1, 88,
			`function minimum(value: number, limit: number) { return Math.min(value!, limit); }`),
		minMaxCase("input.ts", `function minimum(value: number, limit: number) { return (value satisfies number) < limit ? (value satisfies number) : limit; }`, "min", 1, 57, 1, 124,
			`function minimum(value: number, limit: number) { return Math.min(value satisfies number, limit); }`),

		// Repeated evaluation of operands
		minMaxCase("input.js", `const a = f() > 0 ? f() : 0;`, "max", 1, 11, 1, 28, ""),
		minMaxCase("input.js", `const a = values[index()] > 0 ? values[index()] : 0;`, "max", 1, 11, 1, 52, ""),
		minMaxCase("input.js", `const a = object?.read() > 0 ? object?.read() : 0;`, "max", 1, 11, 1, 50, ""),
		minMaxCase("input.js", `const a = (x++, y) > 0 ? 0 : (x++, y);`, "min", 1, 11, 1, 38, ""),
		minMaxCase("input.js", `const a = (x = 1, y) > 0 ? 0 : (x = 1, y);`, "min", 1, 11, 1, 42, ""),
		minMaxCase("input.js", `const a = (x || f()) > 0 ? 0 : (x || f());`, "min", 1, 11, 1, 42, ""),
		minMaxCase("input.js", `const a = (x ? f() : g()) > 0 ? 0 : (x ? f() : g());`, "min", 1, 11, 1, 52, ""),
		minMaxCase("input.js", `const a = (x, y) > 0 ? 0 : (x, y);`, "min", 1, 11, 1, 34, `const a = Math.min((x, y), 0);`),
		minMaxCase("input.js", `const a = values[index] > 0 ? values[index] : 0;`, "max", 1, 11, 1, 48, `const a = Math.max(values[index], 0);`),
		minMaxCase("input.js", `import foo from "foo"; const a = foo > 0 ? 0 : foo;`, "min", 1, 34, 1, 51, `import foo from "foo"; const a = Math.min(foo, 0);`),

		// Typed TypeScript and JavaScript filename-based mode
		minMaxCase("input.ts", `function maximum(first: number, second: number) { return first > second ? first : second; }`, "max", 1, 58, 1, 89,
			`function maximum(first: number, second: number) { return Math.max(first, second); }`),
		minMaxCase("input.js", `function maximum(first, second) { return first > second ? first : second; }`, "max", 1, 42, 1, 73,
			`function maximum(first, second) { return Math.max(first, second); }`),
		minMaxCase("input.ts", `const value = 1; value > 0 ? value : 0;`, "max", 1, 18, 1, 39, `const value = 1; Math.max(value, 0);`),
		minMaxCase("input.tsx", `const value = 1; value > 0 ? value : 0;`, "max", 1, 18, 1, 39, `const value = 1; Math.max(value, 0);`),
		minMaxCase("input.mts", `const value = 1; value > 0 ? value : 0;`, "max", 1, 18, 1, 39, `const value = 1; Math.max(value, 0);`),
		minMaxCase("input.cts", `const value = 1; value > 0 ? value : 0;`, "max", 1, 18, 1, 39, `const value = 1; Math.max(value, 0);`),
		minMaxCase("input.ts", `function maximum(...values: number[]) { return values.reduce((first, second) => first > second ? first : second); }`, "max", 1, 81, 1, 112,
			`function maximum(...values: number[]) { return values.reduce((first, second) => Math.max(first, second)); }`),

		// Non-simple operands (class static effects, spread, delete, JSX)
		minMaxCase("input.js", `[class { static value = effect(); }].length > 0 ? [class { static value = effect(); }].length : 0;`, "max", 1, 1, 1, 98, ""),
		minMaxCase("input.js", `[class { static { effect(); } }].length > 0 ? [class { static { effect(); } }].length : 0;`, "max", 1, 1, 1, 90, ""),
		minMaxCase("input.js", `[class extends effect() {}].length > 0 ? [class extends effect() {}].length : 0;`, "max", 1, 1, 1, 80, ""),
		minMaxCase("input.js", `[class { [effect()]() {} }].length > 0 ? [class { [effect()]() {} }].length : 0;`, "max", 1, 1, 1, 80, ""),
		minMaxCase("input.js", `[...values].length > 0 ? [...values].length : 0;`, "max", 1, 1, 1, 48, ""),
		minMaxCase("input.js", `(delete object.a, object.b) > (delete object.b, 0) ? (delete object.a, object.b) : (delete object.b, 0);`, "max", 1, 1, 1, 104, ""),
		minMaxCase("input.jsx", `[<Component />].length > 0 ? [<Component />].length : 0;`, "max", 1, 1, 1, 56, ""),

		// Numeric and unknown parameter defaults in JavaScript
		minMaxCase("input.js", `function minimum(value = 1) { return value > 0 ? 0 : value; }`, "min", 1, 38, 1, 59,
			`function minimum(value = 1) { return Math.min(value, 0); }`),
		minMaxCase("input.js", `function minimum(value = input) { return value > 0 ? 0 : value; }`, "min", 1, 42, 1, 63,
			`function minimum(value = input) { return Math.min(value, 0); }`),

		// Class member expressions (this, super, private fields)
		minMaxCase("input.js", `class Example extends Base { maximum() { return this.value > super.value ? this.value : super.value; } }`, "max", 1, 49, 1, 100,
			`class Example extends Base { maximum() { return Math.max(this.value, super.value); } }`),
		minMaxCase("input.js", `class Example { #value; minimum() { return this.#value < 0 ? this.#value : 0; } }`, "min", 1, 44, 1, 77,
			`class Example { #value; minimum() { return Math.min(this.#value, 0); } }`),

		// Destructuring initializers describe the container, not the extracted value
		minMaxCase("input.js", `const {value} = {value: 1}; value > 0 ? value : 0;`, "max", 1, 29, 1, 50,
			`const {value} = {value: 1}; Math.max(value, 0);`),
		minMaxCase("input.js", `const [value] = [1]; value > 0 ? value : 0;`, "max", 1, 22, 1, 43,
			`const [value] = [1]; Math.max(value, 0);`),
		minMaxCase("input.ts", `const {value} = {value: 1}; value > 0 ? value : 0;`, "max", 1, 29, 1, 50,
			`const {value} = {value: 1}; Math.max(value, 0);`),
		minMaxCase("input.ts", `const [value] = [1]; value > 0 ? value : 0;`, "max", 1, 22, 1, 43,
			`const [value] = [1]; Math.max(value, 0);`),

		// Documentation examples
		minMaxCase("input.js", `height > 50 ? 50 : height;`, "min", 1, 1, 1, 26, `Math.min(height, 50);`),
		minMaxCase("input.js", `height > 50 ? height : 50;`, "max", 1, 1, 1, 26, `Math.max(height, 50);`),
		minMaxCase("input.js", `height >= 50 ? 50 : height;`, "min", 1, 1, 1, 27, `Math.min(height, 50);`),
		minMaxCase("input.js", `height >= 50 ? height : 50;`, "max", 1, 1, 1, 27, `Math.max(height, 50);`),
		minMaxCase("input.js", `height < 50 ? height : 50;`, "min", 1, 1, 1, 26, `Math.min(height, 50);`),
		minMaxCase("input.js", `height < 50 ? 50 : height;`, "max", 1, 1, 1, 26, `Math.max(height, 50);`),
		minMaxCase("input.js", `height <= 50 ? height : 50;`, "min", 1, 1, 1, 27, `Math.min(height, 50);`),
		minMaxCase("input.js", `height <= 50 ? 50 : height;`, "max", 1, 1, 1, 27, `Math.max(height, 50);`),

		// Runtime regression inputs
		minMaxCase("input.js", `(/* keep */ value) > limit ? value : limit;`, "max", 1, 1, 1, 43, `Math.max((/* keep */ value), limit);`),
		minMaxCase("input.js", `(/* keep */ value) < limit ? value : limit;`, "min", 1, 1, 1, 43, `Math.min((/* keep */ value), limit);`),
	}
	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &prefer_math_min_max.PreferMathMinMaxRule, valid, invalid)
}

func TestPreferMathMinMaxUpstreamSyntaxOnlyTS(t *testing.T) {
	// Upstream tests these TypeScript cases without project type information:
	// inferred callback parameters and mutable var bindings without annotations
	// are skipped, while explicit annotations and const literals are reported.
	cases := []struct {
		name     string
		fileName string
		code     string
		want     int
	}{
		{
			name:     "inferred reduce callback without type info",
			fileName: "file.ts",
			code:     `function maximum(...values: number[]) { return values.reduce((first, second) => first > second ? first : second); }`,
			want:     0,
		},
		{
			name:     "mutable var bindings without type info",
			fileName: "file.ts",
			code:     "var foo = 10;\nvar bar = 20;\nvar value = foo > bar ? bar : foo;",
			want:     0,
		},
		{
			name:     "unannotated destructured object without type info",
			fileName: "file.ts",
			code:     `const {value} = {value: 1}; value > 0 ? value : 0;`,
			want:     0,
		},
		{
			name:     "explicitly annotated params without type info",
			fileName: "file.ts",
			code:     `function maximum(first: number, second: number) { return first > second ? first : second; }`,
			want:     1,
		},
		{
			name:     "const literal across tsx without type info",
			fileName: "file.tsx",
			code:     `const value = 1; value > 0 ? value : 0;`,
			want:     1,
		},
		{
			name:     "const literal across mts without type info",
			fileName: "file.mts",
			code:     `const value = 1; value > 0 ? value : 0;`,
			want:     1,
		},
		{
			name:     "const literal across cts without type info",
			fileName: "file.cts",
			code:     `const value = 1; value > 0 ? value : 0;`,
			want:     1,
		},
	}

	target := prefer_math_min_max.PreferMathMinMaxRule
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sourceProgram, fileName := sourceOnlyMinMaxProgram(t, tc.fileName, tc.code)
			var diagnostics []rule.RuleDiagnostic
			testutil.LintProgram(t, testutil.LintProgramOptions{
				Program: sourceProgram,
				Files:   []string{fileName},
				GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
					return []rule.ConfiguredRule{{
						Name:     target.Name,
						Severity: rule.SeverityError,
						Run: func(ctx rule.RuleContext) rule.RuleListeners {
							if ctx.TypeChecker != nil {
								t.Fatal("expected a project-free file")
							}
							return target.Run(ctx, nil)
						},
					}}
				},
				OnDiagnostic: func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) },
			})
			if len(diagnostics) != tc.want {
				t.Fatalf("got %d diagnostics, want %d for %q", len(diagnostics), tc.want, tc.code)
			}
		})
	}
}

func minMaxCase(filename, code, method string, line, column, endLine, endColumn int, suggestion string) rule_tester.InvalidTestCase {
	diagnostic := rule_tester.InvalidTestCaseError{
		MessageId: "prefer-math-min-max",
		Message:   "Prefer `Math." + method + "()` to simplify ternary expressions.",
		Line:      line, Column: column, EndLine: endLine, EndColumn: endColumn,
	}
	if suggestion != "" {
		diagnostic.Suggestions = []rule_tester.InvalidTestCaseSuggestion{{
			MessageId: "replace-with-math-min-max",
			Output:    suggestion,
		}}
	}
	return rule_tester.InvalidTestCase{FileName: filename, Code: code, Errors: []rule_tester.InvalidTestCaseError{diagnostic}}
}
