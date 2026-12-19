package no_confusing_array_with_test

import (
	"testing"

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
			tsValid(`function f(foo: Set<number> | Map<string, number>) { foo.with(-1, value); }`),
			tsValid(`function f<T extends Set<number>>(foo: T) { foo.with(-1, value); }`),
			tsValid(`interface CustomObj { with(index: number, value: unknown): void } function f(foo: CustomObj) { foo.with(-1, value); }`),
			tsValid(`class CustomArray extends Array<number> {} function f(foo: CustomArray) { foo.with(-1, value); }`),
			tsValid(`class CustomArray extends Array<number> {} const foo = new CustomArray(); foo.with(-1, value);`),
			tsValid(`("abc" as Set<number>).with(-1, value)`),
			tsValid(`(foo as Set<number>).with((foo as Set<number>).length, value)`),

			// JSDoc non-array receivers in JS
			jsValid(`/** @param {Set<number>} foo */ function f(foo) { foo.with(-1, value); }`),
			jsValid(`/** @type {Map<string, number>} */ const foo = source; foo.with(-1, value);`),
			jsValid(`/** @returns {Set<number>} */ function make() { return s; } make().with(-1, value);`),
			jsValid(`/** @type {Set<number>} */ (foo).with(-1, value);`),

			// Documented differences: skipped in TS with type information
			tsValid(`class CustomList { replaceLast(value: number) { return this.with(-1, value); } with(i: number, v: number) { return this; } }`),
			tsValid(`undefined.with(-1, value)`),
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

			// Directly reportable receivers
			jsInvalid(`[1, 2].with(-1, value)`, errNegativeIndex),
			jsInvalid(`({with() {}}).with(-1, value)`, errNegativeIndex),
			jsInvalid(`(function() {}).with(-1, value)`, errNegativeIndex),
			jsInvalid(`"abc".with(-1, value)`, errNegativeIndex),
			jsInvalid(`"abc".with("abc".length, value)`, errLengthIndex),
			jsInvalid("\"abc\".with(`abc`.length, value)", errLengthIndex),
			jsInvalid(`null.with(-1, value)`, errNegativeIndex),

			// Known arrays, typed arrays, producers, unions, generics, interface heritage, JSDoc
			jsInvalid(`new Array().with(-1, value)`, errNegativeIndex),
			jsInvalid(`Array.from(x).with(-1, value)`, errNegativeIndex),
			jsInvalid(`Object.keys(x).with(-1, value)`, errNegativeIndex),
			jsInvalid(`function f(...args) { args.with(-1, value); }`, errNegativeIndex),
			jsInvalid(`Uint8Array.from(x).with(-1, value)`, errNegativeIndex),
			tsInvalid(`function f(foo: BigInt64Array) { foo.with(-1, value); }`, errNegativeIndex),
			tsInvalid(`function f(foo: Float32Array) { foo.with(foo.length, value); }`, errLengthIndex),
			tsInvalid(`function f(foo: unknown) { foo.with(-1, value); }`, errNegativeIndex),
			tsInvalid(`function f(foo: any) { foo.with(-1, value); }`, errNegativeIndex),
			tsInvalid(`function f<T extends number[]>(foo: T) { foo.with(-1, value); }`, errNegativeIndex),
			tsInvalid(`function f<T>(foo: T) { foo.with(-1, value); }`, errNegativeIndex),
			tsInvalid(`interface CustomArray extends Array<number> {} function f(foo: CustomArray) { foo.with(-1, value); }`, errNegativeIndex),
			jsInvalid(`/** @param {number[]} foo */ function f(foo) { foo.with(-1, value); }`, errNegativeIndex),
			jsInvalid(`/** @param {Uint8Array} foo */ function f(foo) { foo.with(-1, value); }`, errNegativeIndex),
			jsInvalid(`/** @returns {number[]} */ function make() { return []; } make().with(-1, value);`, errNegativeIndex),

			// Documented differences: reported in JS without type info
			jsInvalid(`class CustomList { replaceLast(value) { return this.with(-1, value); } }`, errNegativeIndex),
			jsInvalid(`undefined.with(-1, value)`, errNegativeIndex),

			// UTF-16 surrogate pair column span check
			jsInvalid(`const s = "🦄"; array.with(-1, value);`, errNegativeIndex),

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
		},
		[]rule_tester.InvalidTestCase{
			tsInvalid(`function f(foo: number[]) { foo.with(-1, value); }`, errNegativeIndex),
			tsInvalid(`function f(foo: Uint8Array) { foo.with(-1, value); }`, errNegativeIndex),
			tsInvalid(`interface CustomArray extends Array<number> {} function f(foo: CustomArray) { foo.with(-1, value); }`, errNegativeIndex),
			tsInvalid(`class CustomList { replaceLast(value: number) { return this.with(-1, value); } }`, errNegativeIndex),
			tsInvalid(`undefined.with(-1, value)`, errNegativeIndex),
		},
	)
}
