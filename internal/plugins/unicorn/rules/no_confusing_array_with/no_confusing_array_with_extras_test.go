package no_confusing_array_with_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/parser"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/rules/no_confusing_array_with"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

func TestNoConfusingArrayWithExtras(t *testing.T) {
	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&no_confusing_array_with.NoConfusingArrayWithRule,
		[]rule_tester.ValidTestCase{
			// Numeric literal boundary & non-negative values
			jsValid(`array.with(-0.0, value)`),
			jsValid(`array.with(+0, value)`),
			jsValid(`array.with(-0x0, value)`),
			jsValid(`array.with(-0o0, value)`),
			jsValid(`array.with(-0b0, value)`),
			jsValid(`array.with(-0.9999999999999999, value)`),
			jsValid(`array.with(-1e-1, value)`),
			jsValid(`array.with(-1e-400, value)`),
			jsValid(`array.with(+-+-1, value)`),
			jsValid(`array.with(+(-(-1)), value)`),
			tsValid(`array.with(-0.5 as number, value)`),
			tsValid(`array.with((-0) as const, value)`),
			tsValid(`array.with((-(-1 as number)) as const, value)`),

			// Non-numeric literals and non-static expressions
			jsValid(`array.with(-1n, value)`),
			jsValid(`array.with(-'1', value)`),
			jsValid(`array.with(-true, value)`),
			jsValid(`array.with(-null, value)`),
			jsValid(`array.with(-undefined, value)`),
			jsValid(`array.with(-Infinity, value)`),
			jsValid(`array.with(-NaN, value)`),
			jsValid(`array.with(~0, value)`),
			jsValid(`array.with(0 - 1, value)`),
			jsValid(`array.with(-index, value)`),

			// Call syntax edge cases
			jsValid(`array.with()`),
			jsValid(`new array.with(-1, value)`),
			jsValid(`array.with`),
			jsValid(`(array?.with)(-1, value)`),
			jsValid(`(a?.b.with)(-1, value)`),
			tsValid(`(array.with as any)(-1, value)`),
			tsValid(`(array.with<number>)(-1, value)`),
			jsValid(`array.with(...[-1, value])`),
			jsValid(`class C { #with(i, v) {} f() { this.#with(-1, 0); } }`),

			// .length matching edge cases
			jsValid(`array.with(array['length'], value)`),
			jsValid(`array.with(array?.length, value)`),
			jsValid(`class C { #length = 1; f() { this.with(this.#length, 0); } }`),
			jsValid(`array.with(array.length + 0, value)`),
			jsValid(`array.with(+array.length, value)`),
			jsValid(`a.b.with(a?.b.length, value)`),
			jsValid(`a?.b.with(a?.b.length, value)`),
			tsValid(`array.with((array?.length)!, value)`),
			tsValid(`a.b.with(a?.b!.length, value)`),
			jsValid(`matrix[i].with(matrix[j].length, value)`),
			jsValid(`const k = 'items'; object.items.with(object[k].length, value);`),
			jsValid(`class C { #items = [1]; f() { this.#items.with(this['#items'].length, 0); } }`),
			jsValid(`getArray().with(getArray().length, value)`),
			jsValid(`[1, 2].with([1, 2].length, value)`),

			// Receiver classification: known non-arrays
			jsValid(`(() => {}).with(-1, value)`),
			jsValid(`(class {}).with(-1, value)`),
			jsValid(`new Map().with(-1, value)`),
			jsValid(`new Set().with(-1, value)`),
			jsValid(`const s = new Set(); s.with(-1, value);`),
			jsValid(`const obj = {}; Object.freeze(obj).with(-1, value);`),
			jsValid(`const obj = {}; Object.seal(obj).with(-1, value);`),
			jsValid(`const obj = Object.freeze({}); Object.preventExtensions(obj).with(-1, value);`),
			tsValid(`const s = new Set(); Object.seal(s).with(-1, value);`),
			tsValid(`declare const copy: <T extends { length: number }>(x: T) => T; copy({ length: 1, with() {} }).with(-1, 0);`),
			tsValid(`declare const pick: { (x: Set<number>): Set<number>; (x: number[]): number[]; }; pick(new Set()).with(-1, 0);`),
			tsValid(`function f<T extends Set<number>>(xs: T & Pick<number[], "with">) { return xs.with(-1, 0); }`),
			jsValid(`(void 0).with(-1, value)`),
			tsValid(`(void 0).with(-1, value)`),
			tsValid(`function f(foo: Set<number> | Map<string, number>) { foo.with(-1, value); }`),
			tsValid(`function f<T extends Set<number>>(foo: T) { foo.with(-1, value); }`),
			tsValid(`interface CustomObj { with(index: number, value: unknown): void } function f(foo: CustomObj) { foo.with(-1, value); }`),
			tsValid(`function f(foo: { length: number; with(index: number, value: unknown): void }) { foo.with(foo.length, value); }`),
			tsValid(`function f(foo: Set<number> & { extra: true }) { foo.with(-1, value); }`),
			tsValid(`class CustomArray extends Array<number> {} function f(foo: CustomArray) { foo.with(-1, value); }`),
			tsValid(`class CustomArray extends Array<number> {} const foo = new CustomArray(); foo.with(-1, value);`),
			tsValid(`class CustomList { replaceLast(value: number) { return this.with(-1, value); } }`),
			tsValid(`class CustomList extends Array<number> { replaceLast(value: number) { return this.with(-1, value); } }`),
			tsValid(`undefined.with(-1, value)`),
			tsValid(`("abc" as Set<number>).with(-1, value)`),
			tsValid(`("abc" as unknown).with(-1, value)`),
			tsValid(`(foo as Set<number>).with((foo as Set<number>).length, value)`),
			tsValid(`function f(foo: unknown) { (foo as Date).with(-1, value); }`),
			tsValid(`function f(arr: number[]) { (arr as Date).with(-1, value); }`),
			tsValid(`function f(arr: number[]) { (arr as Record<string, number>).with(-1, value); }`),
			tsValid(`interface Box { set: Set<number>; } function f(arr: number[]) { (arr as Box['set']).with(-1, value); }`),

			// JSDoc non-array receivers in JS
			jsValid(`/** @param {Set<number>} foo */ function f(foo) { foo.with(-1, value); }`),
			jsValid(`/** @type {Map<string, number>} */ const foo = source; foo.with(-1, value);`),
			jsValid(`/** @returns {Set<number>} */ function make() { return s; } make().with(-1, value);`),
			jsValid("/**\n * @template T\n * @param {T} item\n * @returns {{ length: number, with: (index: number, value: T) => T }}\n */\nfunction makeBox(item) { return { length: 1, with(index, value) { return index < 0 ? item : value; } }; }\nconst box = makeBox(1); box.with(-1, 2); box.with(box.length, 2);"),
			jsValid("/**\n * @template T\n * @param {T} item\n * @returns {{ length: number, with: (index: number, value: T) => T }}\n */\nconst makeBox = item => ({ length: 1, with(index, value) { return index < 0 ? item : value; } });\nconst box = makeBox(1); box.with(-1, 2); box.with(box.length, 2);"),
			jsValid(`/** @type {() => Set<number>} */ let make; make().with(-1, value);`),
			tsValid(`/** @returns {number[]} */ const get = (): { length: number } => ({ length: 1 }); get().with(-1, 0);`),
			tsValid(`function load(): any { return {}; } /** @type {() => { length: number }} */ const rows = load; rows().with(-1, 0);`),
			tsValid(`/** @param {() => { length: number }} get */ function update(get = () => [1, 2]) { get().with(-1, 0); }`),

			// Documented differences from upstream in JavaScript
			jsValid(`/** @type {Set<number>} */ (foo).with(-1, value);`),
			jsValid(`Number(1).with(-1, value)`),
			jsValid(`String('a').with(-1, value)`),
			jsValid(`Boolean(1).with(-1, value)`),
			jsValid(`Math.abs(-1).with(-1, value)`),
		},
		[]rule_tester.InvalidTestCase{
			// Numeric literal formats & unary combinations
			jsInvalid(`array.with(-0x1, value)`, errNegativeIndex),
			jsInvalid(`array.with(-0o1, value)`, errNegativeIndex),
			jsInvalid(`array.with(-0b1, value)`, errNegativeIndex),
			jsInvalid(`array.with(-1_0, value)`, errNegativeIndex),
			jsInvalid(`array.with(-1.0, value)`, errNegativeIndex),
			jsInvalid(`array.with(-1e2, value)`, errNegativeIndex),
			jsInvalid(`array.with(-1e309, value)`, errNegativeIndex),
			jsInvalid(`array.with(-0.99999999999999999, value)`, errNegativeIndex),
			jsInvalid(`array.with(+ -1, value)`, errNegativeIndex),
			jsInvalid(`array.with(- +1, value)`, errNegativeIndex),
			jsInvalid(`array.with(-(+1), value)`, errNegativeIndex),
			jsInvalid(`array.with(+(-1), value)`, errNegativeIndex),

			// Nested TS wrappers inside unary operators
			tsInvalid(`array.with(-(1 as const), value)`, errNegativeIndex),
			tsInvalid(`array.with(-(<number>1), value)`, errNegativeIndex),
			tsInvalid(`array.with(-(1!), value)`, errNegativeIndex),
			tsInvalid(`array.with(-(1 satisfies number), value)`, errNegativeIndex),
			tsInvalid(`array.with((-(-(-1 as number))) as const, value)`, errNegativeIndex),

			// Call syntax & spread arguments
			jsInvalid(`(array.with)(-1, value)`, errNegativeIndex),
			jsInvalid(`a?.b.with(-1, value)`, errNegativeIndex),
			tsInvalid(`array.with<number>(-1, value)`, errNegativeIndex),
			jsInvalid(`array.with(-1, ...rest)`, errNegativeIndex),
			jsInvalid(`array.with(array.length, ...rest)`, errLengthIndex),

			// .length reference matching edge cases
			jsInvalid(`array.with((array.length), value)`, errLengthIndex),
			jsInvalid(`a?.b.with(a.b.length, value)`, errLengthIndex),
			jsInvalid(`(a?.b).with((a?.b).length, value)`, errLengthIndex),
			jsInvalid(`a.b.with((a?.b).length, value)`, errLengthIndex),
			tsInvalid(`a.b.with((a?.b)!.length, value)`, errLengthIndex),
			jsInvalid(`object.items.with(object['items'].length, value)`, errLengthIndex),
			jsInvalid(`object['a' + 'b'].with(object.ab.length, value)`, errLengthIndex),
			jsInvalid(`matrix[0].with(matrix['0'].length, value)`, errLengthIndex),
			jsInvalid(`matrix[i].with(matrix[i].length, value)`, errLengthIndex),
			tsInvalid(`(array as number[]).with(array.length, value)`, errLengthIndex),
			tsInvalid(`array.with((array as any).length, value)`, errLengthIndex),
			tsInvalid(`object['items' as const].with(object.items.length, value)`, errLengthIndex),
			tsInvalid(`matrix[i as number].with(matrix[i].length, value)`, errLengthIndex),
			jsInvalid(`class C { #items = [1]; f() { this.#items.with(this.#items.length, 0); } }`, errLengthIndex),

			// Directly reportable receivers (JS and TS)
			jsInvalid(`[1, 2].with(-1, value)`, errNegativeIndex),
			jsInvalid(`({with() {}}).with(-1, value)`, errNegativeIndex),
			jsInvalid(`(function() {}).with(-1, value)`, errNegativeIndex),
			jsInvalid(`"abc".with(-1, value)`, errNegativeIndex),
			jsInvalid(`"abc".with("abc".length, value)`, errLengthIndex),
			jsInvalid("\"abc\".with(`abc`.length, value)", errLengthIndex),
			jsInvalid(`null.with(-1, value)`, errNegativeIndex),
			jsInvalid(`(/** @type {Set<number>} */ ('abc')).with(-1, value)`, errNegativeIndex),
			tsInvalid(`[1, 2].with(-1, value)`, errNegativeIndex),
			tsInvalid(`({with() {}}).with(-1, value)`, errNegativeIndex),
			tsInvalid(`"abc".with(-1, value)`, errNegativeIndex),
			tsInvalid(`null.with(-1, value)`, errNegativeIndex),

			// Known arrays, typed arrays, producers, unions, intersections, generics, assertions, interface heritage, JSDoc
			jsInvalid(`new Array().with(-1, value)`, errNegativeIndex),
			jsInvalid(`Array.from(x).with(-1, value)`, errNegativeIndex),
			jsInvalid(`Object.keys(x).with(-1, value)`, errNegativeIndex),
			jsInvalid(`function f(...args) { args.with(-1, value); }`, errNegativeIndex),
			jsInvalid(`Uint8Array.from(x).with(-1, value)`, errNegativeIndex),
			jsInvalid(`const foo = new Uint8Array(); foo.with(-1, value);`, errNegativeIndex),
			jsInvalid(`const arr = [1, 2]; Object.freeze(arr).with(-1, value);`, errNegativeIndex),
			jsInvalid(`const xs = Object.freeze(new Proxy([1, 2], {})); xs.with(xs.length, 3);`, errLengthIndex),
			jsInvalid(`const u = new Uint8Array(); Object.freeze(u).with(-1, value);`, errNegativeIndex),
			jsInvalid(`const Object = { freeze: x => [1] }; const obj = {}; Object.freeze(obj).with(-1, value);`, errNegativeIndex),
			jsInvalid(`Object.freeze({}, extra).with(-1, value)`, errNegativeIndex),
			jsInvalid(`let obj = {}; Object.freeze(obj).with(-1, value);`, errNegativeIndex),
			jsInvalid(`this.with(this.length, value)`, errLengthIndex),
			tsInvalid(`function f(foo: BigInt64Array) { foo.with(-1, value); }`, errNegativeIndex),
			tsInvalid(`function f(foo: Float32Array) { foo.with(foo.length, value); }`, errLengthIndex),
			tsInvalid(`function f(foo: ReadonlyArray<number>) { foo.with(-1, value); }`, errNegativeIndex),
			tsInvalid(`function f(foo: readonly number[]) { foo.with(-1, value); }`, errNegativeIndex),
			tsInvalid(`function f(foo: [number, string]) { foo.with(-1, value); }`, errNegativeIndex),
			tsInvalid(`function f(foo: number[] | undefined) { foo.with(-1, value); }`, errNegativeIndex),
			tsInvalid(`function f(foo: number[] | null) { foo.with(-1, value); }`, errNegativeIndex),
			tsInvalid(`function f(foo: number[] & { extra: true }) { foo.with(-1, value); }`, errNegativeIndex),
			tsInvalid(`function f(foo: unknown) { foo.with(-1, value); }`, errNegativeIndex),
			tsInvalid(`function f(foo: any) { foo.with(-1, value); }`, errNegativeIndex),
			tsInvalid(`function f<T extends number[]>(foo: T) { foo.with(-1, value); }`, errNegativeIndex),
			tsInvalid(`function f<T>(foo: T) { foo.with(-1, value); }`, errNegativeIndex),
			tsInvalid(`const foo = new Foo(); function f<T>() { (foo as T).with(-1, value); }`, errNegativeIndex),
			tsInvalid(`interface Box { items: number[]; } (new Foo() as Box['items']).with(-1, value);`, errNegativeIndex),
			tsInvalid(`([1, 2] as const).with(-1, value)`, errNegativeIndex),
			tsInvalid(`([] as Pick<number[], "with">).with(-1, 0)`, errNegativeIndex),
			tsInvalid(`interface List { with(index: number, value: number): number[] } const make: () => number[] | List = (): List => []; make().with(-1, 0);`, errNegativeIndex),
			tsInvalid(`const id: <T extends { length: number }>(x: T) => T = x => x; const xs = id([1, 2]); xs.with(xs.length, 3);`, errLengthIndex),
			tsInvalid(`const id: <T extends { length: number }>(x: T) => T = x => x; id<number[]>([]).with(-1, 0);`, errNegativeIndex),
			tsInvalid(`declare const copy: <T extends { length: number }>(x: T) => T; copy([1, 2]).with(-1, 0);`, errNegativeIndex),
			tsInvalid(`function run(copy: <T extends { length: number }>(x: T) => T) { copy([1, 2]).with(-1, 0); }`, errNegativeIndex),
			tsInvalid(`declare const pick: { (x: Set<number>): Set<number>; (x: number[]): number[]; }; pick([1, 2]).with(-1, 0);`, errNegativeIndex),
			tsInvalid(`const make: any = (): Set<number> => new Set(); make().with(-1, 0);`, errNegativeIndex),
			tsInvalid(`function replace<T>(xs: T & Pick<number[], "with">) { return xs.with(-1, 0); }`, errNegativeIndex),
			tsInvalid(`function replace<T>(xs: unknown) { return (xs as T & Pick<number[], "with">).with(-1, 0); }`, errNegativeIndex),
			tsInvalid(`const make = ((): Set<number> => new Set()) as () => number[]; make().with(-1, value);`, errNegativeIndex),
			tsInvalid(`(((): Set<number> => new Set()) as () => number[])().with(-1, value);`, errNegativeIndex),
			tsInvalid(`/** @returns {{ length: number }} */ const get = (): number[] => [1, 2]; const xs = get(); xs.with(xs.length, 3);`, errLengthIndex),
			tsInvalid(`/** @returns {{ length: number }} */ const get = function (): number[] { return [1, 2]; }; get().with(-1, 0);`, errNegativeIndex),
			tsInvalid(`/** @type {() => { length: number }} */ const get = (): number[] => [1, 2]; get().with(-1, 0);`, errNegativeIndex),
			tsInvalid(`/** @returns {{ length: number }} */ const get = (): any => [1, 2]; get().with(-1, 0);`, errNegativeIndex),
			tsInvalid(`/** @returns {{ length: number }} */ const get = (() => [1, 2]) as () => number[]; get().with(-1, 0);`, errNegativeIndex),
			tsInvalid(`function base(): number[] { return [1, 2]; } /** @returns {{ length: number }} */ const get = base; get().with(-1, 0);`, errNegativeIndex),
			tsInvalid(`/** @param {() => { length: number }} get */ function update(get = (): number[] => [1, 2]) { const xs = get(); xs.with(xs.length, 3); }`, errLengthIndex),
			tsInvalid(`/** @param {() => { length: number }} get */ function update(get = (() => [1, 2]) as () => number[]) { const xs = get(); xs.with(xs.length, 3); }`, errLengthIndex),
			tsInvalid(`/** @returns {{ length: number, with: Function }} */ function load() { return [1, 2]; } const read = load; const xs = read(); xs.with(xs.length, 3);`, errLengthIndex),
			tsInvalid(`/** @type {() => { length: number, with: Function }} */ let load = [() => [1, 2]].at(0); const xs = load!(); xs.with(xs.length, 3);`, errLengthIndex),
			tsInvalid(`/** @type {() => { length: number, with: Function }} */ const load = () => [1, 2]; const xs = (load satisfies () => unknown)(); xs.with(xs.length, 3);`, errLengthIndex),
			tsInvalid(`/** @type {() => { length: number, with: Function }} */ let load = [() => [1, 2]].at(0); const xs = load?.(); xs!.with(xs!.length, 3);`, errLengthIndex),
			tsInvalid(`const xs = (/** @returns {{ length: number, with: Function }} */ () => [1, 2])(); xs.with(xs.length, 3);`, errLengthIndex),
			tsInvalid(`function load() { return [1, 2]; } /** @type {() => { length: number, with: Function }} */ const read = load as () => number[]; const xs = read(); xs.with(xs.length, 3);`, errLengthIndex),
			tsInvalid(`function load() { return [1, 2]; } /** @type {() => { length: number, with: Function }} */ const read = <() => number[]>load; const xs = read(); xs.with(xs.length, 3);`, errLengthIndex),
			tsInvalid(`function load() { return [1, 2]; } /** @type {() => { length: number, with: Function }} */ const read = load as any; const xs = read(); xs.with(xs.length, 3);`, errLengthIndex),
			tsInvalid(`/** @type {{ length: number, with: Function }} */ const xs = [1, 2] as number[]; xs.with(xs.length, 3);`, errLengthIndex),
			tsInvalid(`interface CustomArray extends Array<number> {} function f(foo: CustomArray) { foo.with(-1, value); }`, errNegativeIndex),
			jsInvalid(`/** @param {number[]} foo */ function f(foo) { foo.with(-1, value); }`, errNegativeIndex),
			jsInvalid(`/** @param {Uint8Array} foo */ function f(foo) { foo.with(-1, value); }`, errNegativeIndex),
			jsInvalid(`/** @returns {number[]} */ function make() { return []; } make().with(-1, value);`, errNegativeIndex),
			jsInvalid("/** @template T @param {T} item @returns {T[]} */ function makeArray(item) { return [item]; } const xs = makeArray(1); xs.with(-1, 2);", errNegativeIndex),
			jsInvalid("/** @template T @param {T} item @returns {T[]} */ const makeArray = item => [item]; const xs = makeArray(1); xs.with(xs.length, 2);", errLengthIndex),
			jsInvalid("/** @template {{ length: number }} T @param {T} x @returns {T} */ function id(x) { return x; } const xs = id([1, 2]); xs.with(xs.length, 3);", errLengthIndex),
			jsInvalid(`/** @returns {{ length: number, with: Function }} */ function load() { return [1, 2]; } const read = load; const xs = read(); xs.with(xs.length, 3);`, errLengthIndex),
			jsInvalid(`class CustomList { replaceLast(value) { return this.with(-1, value); } }`, errNegativeIndex),
			jsInvalid(`undefined.with(-1, value)`, errNegativeIndex),
			// Documented difference: unannotated inferred non-array receiver in JS
			jsInvalid(`function getBox() { return { with(i, v) {} }; } getBox().with(-1, value);`, errNegativeIndex),

			// Explicit literal UTF-16 surrogate pair and multiline span checks
			{
				Code:     `const s = "🦄"; array.with(-1, value);`,
				FileName: "file.js",
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: errNegativeIndex,
						Message:   expectedMessage(errNegativeIndex),
						Line:      1,
						Column:    23,
						EndLine:   1,
						EndColumn: 27,
					},
				},
			},
			{
				Code:     "array\n  .\n  with(-1, value)",
				FileName: "file.js",
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: errNegativeIndex,
						Message:   expectedMessage(errNegativeIndex),
						Line:      3,
						Column:    3,
						EndLine:   3,
						EndColumn: 7,
					},
				},
			},
			{
				Code:     `array.with (-1, value)`,
				FileName: "file.js",
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: errNegativeIndex,
						Message:   expectedMessage(errNegativeIndex),
						Line:      1,
						Column:    7,
						EndLine:   1,
						EndColumn: 11,
					},
				},
			},

			// Chained and nested calls
			{
				Code:     `array.with(-1, value).with(-2, value)`,
				FileName: "file.js",
				Errors: []rule_tester.InvalidTestCaseError{
					makeError(`array.with(-1, value).with(-2, value)`, errNegativeIndex, 1),
					makeError(`array.with(-1, value).with(-2, value)`, errNegativeIndex, 0),
				},
			},
			{
				Code:     `array.with(-1, array.with(array.length, value))`,
				FileName: "file.js",
				Errors: []rule_tester.InvalidTestCaseError{
					makeError(`array.with(-1, array.with(array.length, value))`, errNegativeIndex, 0),
					makeError(`array.with(-1, array.with(array.length, value))`, errLengthIndex, 1),
				},
			},
		},
	)
}

// TestNoConfusingArrayWithSourceOnlyTS verifies syntactic TypeScript annotation
// handling when the rule runs without a TypeChecker.
func TestNoConfusingArrayWithSourceOnlyTS(t *testing.T) {
	sourceOnlyRule := rule.Rule{
		Name:   no_confusing_array_with.NoConfusingArrayWithRule.Name,
		Schema: no_confusing_array_with.NoConfusingArrayWithRule.Schema,
		Run: func(ctx rule.RuleContext, options []any) rule.RuleListeners {
			ctx.TypeChecker = nil
			return no_confusing_array_with.NoConfusingArrayWithRule.Run(ctx, options)
		},
	}

	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&sourceOnlyRule,
		[]rule_tester.ValidTestCase{
			tsValid(`function f(foo: Set<number>) { foo.with(-1, value); }`),
			tsValid(`function f(foo: {with(index: number, value: unknown): void}) { foo.with(-1, value); }`),
			tsValid(`class CustomArray extends Array<number> {} function f(foo: CustomArray) { foo.with(-1, value); }`),
			tsValid(`/** @returns {number[]} */ const get = (): { length: number } => ({ length: 1 }); get().with(-1, 0);`),
			tsValid(`function load(): any { return {}; } /** @type {() => { length: number }} */ const rows = load; rows().with(-1, 0);`),
			tsValid(`/** @param {() => { length: number }} get */ function update(get = () => [1, 2]) { get().with(-1, 0); }`),
		},
		[]rule_tester.InvalidTestCase{
			tsInvalid(`function f(foo: number[]) { foo.with(-1, value); }`, errNegativeIndex),
			tsInvalid(`function f(foo: Uint8Array) { foo.with(-1, value); }`, errNegativeIndex),
			tsInvalid(`interface CustomArray extends Array<number> {} function f(foo: CustomArray) { foo.with(-1, value); }`, errNegativeIndex),
			tsInvalid(`class CustomList { replaceLast(value: number) { return this.with(-1, value); } }`, errNegativeIndex),
			tsInvalid(`undefined.with(-1, value)`, errNegativeIndex),
			tsInvalid(`const foo = new Foo(); function f<T>() { (foo as T).with(-1, value); }`, errNegativeIndex),
			tsInvalid(`const id: <T extends { length: number }>(x: T) => T = x => x; const xs = id([1, 2]); xs.with(xs.length, 3);`, errLengthIndex),
			tsInvalid(`declare const copy: <T extends { length: number }>(x: T) => T; copy([1, 2]).with(-1, 0);`, errNegativeIndex),
			tsInvalid(`/** @returns {{ length: number }} */ const get = (): number[] => [1, 2]; const xs = get(); xs.with(xs.length, 3);`, errLengthIndex),
			tsInvalid(`/** @returns {{ length: number }} */ const get = function (): number[] { return [1, 2]; }; get().with(-1, 0);`, errNegativeIndex),
			tsInvalid(`/** @type {() => { length: number }} */ const get = (): number[] => [1, 2]; get().with(-1, 0);`, errNegativeIndex),
			tsInvalid(`/** @returns {{ length: number }} */ const get = (): any => [1, 2]; get().with(-1, 0);`, errNegativeIndex),
			tsInvalid(`/** @returns {{ length: number }} */ const get = (() => [1, 2]) as () => number[]; get().with(-1, 0);`, errNegativeIndex),
			tsInvalid(`function base(): number[] { return [1, 2]; } /** @returns {{ length: number }} */ const get = base; get().with(-1, 0);`, errNegativeIndex),
			tsInvalid(`/** @param {() => { length: number }} get */ function update(get = (): number[] => [1, 2]) { const xs = get(); xs.with(xs.length, 3); }`, errLengthIndex),
			tsInvalid(`/** @param {() => { length: number }} get */ function update(get = (() => [1, 2]) as () => number[]) { const xs = get(); xs.with(xs.length, 3); }`, errLengthIndex),
			tsInvalid(`/** @returns {{ length: number, with: Function }} */ function load() { return [1, 2]; } const read = load; const xs = read(); xs.with(xs.length, 3);`, errLengthIndex),
			tsInvalid(`/** @type {() => { length: number, with: Function }} */ let load = [() => [1, 2]].at(0); const xs = load!(); xs.with(xs.length, 3);`, errLengthIndex),
			tsInvalid(`/** @type {() => { length: number, with: Function }} */ const load = () => [1, 2]; const xs = (load satisfies () => unknown)(); xs.with(xs.length, 3);`, errLengthIndex),
			tsInvalid(`/** @type {() => { length: number, with: Function }} */ let load = [() => [1, 2]].at(0); const xs = load?.(); xs!.with(xs!.length, 3);`, errLengthIndex),
			tsInvalid(`const xs = (/** @returns {{ length: number, with: Function }} */ () => [1, 2])(); xs.with(xs.length, 3);`, errLengthIndex),
			tsInvalid(`function load() { return [1, 2]; } /** @type {() => { length: number, with: Function }} */ const read = load as () => number[]; const xs = read(); xs.with(xs.length, 3);`, errLengthIndex),
			tsInvalid(`function load() { return [1, 2]; } /** @type {() => { length: number, with: Function }} */ const read = <() => number[]>load; const xs = read(); xs.with(xs.length, 3);`, errLengthIndex),
			tsInvalid(`function load() { return [1, 2]; } /** @type {() => { length: number, with: Function }} */ const read = load as any; const xs = read(); xs.with(xs.length, 3);`, errLengthIndex),
			tsInvalid(`/** @type {{ length: number, with: Function }} */ const xs = [1, 2] as number[]; xs.with(xs.length, 3);`, errLengthIndex),
			tsInvalid(`([1, 2] as const).with(-1, value)`, errNegativeIndex),
		},
	)
}

// TestNoConfusingArrayWithDeepLogicalDAG guards against exponential receiver
// walks on logical DAGs (`a_k = a_{k-1} || a_{k-1}`), both in TypeScript and
// through JavaScript `Object.freeze(...)`.
func TestNoConfusingArrayWithDeepLogicalDAG(t *testing.T) {
	buildDAG := func(init, call string) string {
		var sb strings.Builder
		sb.WriteString("const a0 = " + init + ";\n")
		for i := 1; i <= 30; i++ {
			fmt.Fprintf(&sb, "const a%d = a%d || a%d;\n", i, i-1, i-1)
		}
		sb.WriteString(call + "\n")
		return sb.String()
	}

	tsCode := buildDAG("[1] as number[]", "a30.with(-1, 0);")
	jsArrayCode := buildDAG("[]", "Object.freeze(a30).with(-1, 0);")
	jsObjectCode := buildDAG("{}", "Object.freeze(a30).with(-1, 0);")

	rule_tester.RunRuleTester(
		fixtures.GetRootDir(),
		"tsconfig.json",
		t,
		&no_confusing_array_with.NoConfusingArrayWithRule,
		[]rule_tester.ValidTestCase{
			{Code: jsObjectCode, FileName: "file.js"},
		},
		[]rule_tester.InvalidTestCase{
			{
				Code:     tsCode,
				FileName: "file.ts",
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: errNegativeIndex,
						Message:   expectedMessage(errNegativeIndex),
						Line:      32,
						Column:    5,
						EndLine:   32,
						EndColumn: 9,
					},
				},
			},
			{
				Code:     jsArrayCode,
				FileName: "file.js",
				Errors: []rule_tester.InvalidTestCaseError{
					{
						MessageId: errNegativeIndex,
						Message:   expectedMessage(errNegativeIndex),
						Line:      32,
						Column:    20,
						EndLine:   32,
						EndColumn: 24,
					},
				},
			},
		},
	)
}

// TestNoConfusingArrayWithErrorRecovery verifies that incomplete or malformed
// syntax parsed with error recovery never panics in the rule listener.
func TestNoConfusingArrayWithErrorRecovery(t *testing.T) {
	for _, code := range []string{
		`array.with(-)`,
		`array.with(+)`,
		`array.with(.length)`,
		`array.with(array.)`,
		`array.with(, value)`,
		`array.with((()))`,
		`array.with(-0x, value)`,
		`array.with(-0_, value)`,
	} {
		t.Run(code, func(t *testing.T) {
			sourceFile := parser.ParseSourceFile(ast.SourceFileParseOptions{
				FileName: "/error_recovery.js",
				PathKey:  "/error_recovery.js",
			}, code, core.ScriptKindJS)
			listeners := no_confusing_array_with.NoConfusingArrayWithRule.Run(rule.RuleContext{
				SourceFile: sourceFile,
			}, nil)
			onCall := listeners[ast.KindCallExpression]
			var visit func(*ast.Node) bool
			visit = func(node *ast.Node) bool {
				if node.Kind == ast.KindCallExpression {
					onCall(node)
				}
				node.ForEachChild(visit)
				return false
			}
			sourceFile.AsNode().ForEachChild(visit)
		})
	}
}
