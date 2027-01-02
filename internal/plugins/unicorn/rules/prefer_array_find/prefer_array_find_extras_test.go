package prefer_array_find_test

import (
	"reflect"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/linter/engine"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/rules/prefer_array_find"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	ruleschema "github.com/web-infra-dev/rslint/internal/rule/schema"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func TestPreferArrayFindExtras(t *testing.T) {
	valid := []rule_tester.ValidTestCase{
		// Parenthesized optional chains terminate the chain (ESTree ChainExpression boundary).
		{FileName: "case.js", Code: `(array?.filter(fn))[0]`},
		{FileName: "case.js", Code: `(array?.filter(fn))?.[0]`},
		{FileName: "case.js", Code: `(array?.filter(fn)).shift()`},
		{FileName: "case.js", Code: `(array?.filter(fn)).at(0)`},
		{FileName: "case.js", Code: `(array?.filter(fn)).pop()`},
		{FileName: "case.js", Code: `(array?.filter(fn)).at(-1)`},
		{FileName: "case.js", Code: `(array?.filter(fn)).slice(-1)[0]`},
		{FileName: "case.js", Code: `(array?.filter(fn)).slice(-1).pop()`},
		// Optional chains at declaration / assignment root cannot safely become non-throwing `.find()`.
		{FileName: "case.js", Code: `const [first] = array?.filter(fn);`},
		{FileName: "case.js", Code: `const [first] = array?.bar.filter(fn);`},
		{FileName: "case.js", Code: `[first] = array?.filter(fn);`},
		{FileName: "case.js", Code: `[first] = array?.bar.filter(fn);`},
		{FileName: "case.js", Code: `const items = array?.filter(fn); items[0];`},
		{FileName: "case.js", Code: `const items = array?.bar.filter(fn); items[0];`},
		// Optional calls on trailing methods or `.filter`.
		{FileName: "case.js", Code: `array.filter?.(fn)[0]`},
		{FileName: "case.js", Code: `array.filter(fn)?.shift()`},
		{FileName: "case.js", Code: `array.filter(fn).shift?.()`},
		{FileName: "case.js", Code: `array.filter(fn)?.pop()`},
		{FileName: "case.js", Code: `array.filter(fn).at?.(0)`},
		{FileName: "case.js", Code: `array.filter(fn).at?.(-1)`},
		// Raw numeric literal edge forms.
		{FileName: "case.js", Code: `array.filter(fn)[0x0]`},
		{FileName: "case.js", Code: `array.filter(fn)[0.]`},
		{FileName: "case.js", Code: `array.filter(fn)[0n]`},
		{FileName: "case.js", Code: `array.filter(fn).at(-1n)`},
		{FileName: "case.js", Code: `array.filter(fn).slice(-1n)[0]`},
		// TypeScript type query and type assertions on variable uses.
		{FileName: "case.ts", Code: `const items = array.filter(fn); type T = typeof items; console.log(items[0]);`},
		{FileName: "case.ts", Code: `const items = array.filter(fn); const x = (items as string[])[0];`},
		{FileName: "case.ts", Code: `const items = array.filter(fn); const x = items![0];`},
		// `using` / `await using` disposes the array binding itself.
		{FileName: "case.ts", Code: `using items = array.filter(fn); console.log(items[0]);`},
		{FileName: "case.ts", Code: `async function f() { await using items = array.filter(fn); console.log(items[0]); }`},
		// Annex B `for (var ... in obj)` reassigns the variable to property keys on every iteration.
		{FileName: "case.js", Code: `for (var items = array.filter(x => x > 0) in obj) { console.log(items[0]); }`},
		// Annex B `catch (items) { var items = ... }` initializes the catch parameter, not the hoisted var.
		{FileName: "case.js", Code: `function f(arr) { try { throw [99]; } catch (items) { var items = arr.filter(x => x > 0); console.log(items); } return items[0]; }`},
		// Optional `items?.[0]` can guard an unassigned hoisted `var` or short-circuit a trailing chain.
		{FileName: "case.ts", Code: `function f(cond: boolean, arr: { name: string }[]) { if (cond) { var items = arr.filter(x => x.name.length > 0); } return items?.[0].name; }`},
		{FileName: "case.js", Code: `const items = array.filter(x => x > 0); items?.[0];`},
		// `with` can hijack identifier lookups on declaration or reference.
		{FileName: "case.js", Code: `const items = [1, 2].filter(x => x > 0); const obj = { item: 99 }; with (obj) { console.log(items[0]); }`},
		{FileName: "case.js", Code: `const obj = { item: 88 }; function f() { with (obj) { var items = [1, 2].filter(x => x > 0); } return items[0]; }`},
		// Direct `eval` in variable scope can observe the binding name or whole array.
		{FileName: "case.js", Code: `function f(arr) { const items = arr.filter(x => x > 0); console.log(items[0]); return eval("items.length"); }`},
		// Hoisted `var` that may be unassigned at a reference (including unbraced `if` or hoisted function reads) cannot drop `[0]` or destructuring.
		{FileName: "case.js", Code: `function f(cond, arr) { if (cond) { var items = arr.filter(x => x > 0); } return items[0]; }`},
		{FileName: "case.js", Code: `function run(ok) { if (ok) var items = [1, 2].filter(x => x > 0); else return items[0]; }`},
		{FileName: "case.js", Code: `function f(arr) { try { return items[0]; } catch { var items = arr.filter(x => x > 0); return items[0]; } }`},
		{FileName: "case.js", Code: `function run() { const result = read(); var items = [1, 2].filter(x => x > 0); function read() { return items[0]; } return result; }`},
		// Private method `#filter` is not `Array#filter`.
		{FileName: "case.js", Code: `class List { #filter(fn) { return []; } run(fn) { return this.#filter(fn)[0]; } }`},
		// Self-referencing `var` initializer.
		{FileName: "case.js", Code: `var items = items.filter(fn); console.log(items[0]);`},
		// Destructuring assignment used as default value inside another pattern is not discarded.
		{FileName: "case.js", Code: `[[first] = array.filter(fn)] = source;`},
		// Fallback / assignment expressions producing known non-indexed collections, and aliased `new List(3)` (matching upstream).
		{FileName: "case.js", Code: `class Rows { filter(fn) { return [1, 2].filter(fn); } } function first(enabled) { const rows = enabled ? new Rows() : null; return (rows ?? new Rows()).filter(x => x > 0)[0]; }`},
		{FileName: "case.js", Code: `class Rows { filter(fn) { return [1, 2].filter(fn); } } let rows; (rows = new Rows()).filter(x => x > 0)[0];`},
		{FileName: "case.js", Code: `const List = Array; new List(3).filter(x => x.active)[0];`},
		// Classes extending Array (including class+interface declaration merges in either order) remain excluded.
		{FileName: "case.ts", Code: `class SubArray extends Array<number> {} declare const state: { scores: SubArray }; const best = state.scores.filter(x => x > 0)[0];`},
		{FileName: "case.ts", Code: `class MergedArray extends Array<number> {} interface MergedArray { tag: string } declare const state: { scores: MergedArray }; const best = state.scores.filter(x => x > 0)[0];`},
		{FileName: "case.ts", Code: `interface MergedFirst extends Array<number> {} class MergedFirst extends Array<number> {} declare const direct: MergedFirst; const best = direct.filter(x => x > 0)[0];`},
		// JSDoc @type on an identifier alias takes precedence over the target function's `: any` return type.
		{FileName: "case.ts", Code: `class Rows { filter(fn: (n: number) => boolean) { return [1, 2].filter(fn); } } function load(): any { return new Rows(); } /** @type {() => { filter: Function }} */ const rows = load; const first = rows().filter((n: number) => n > 0)[0];`},
		// Generic parameter default without an explicit return type still respects the parameter's JSDoc @param.
		{FileName: "case.ts", Code: `class Rows { filter(fn: (n: number) => boolean) { return [1, 2].filter(fn); } } /** @param {(source: any) => { filter: Function }} get */ function first(get = <T extends { rows: any }>(x: T) => x.rows) { return get({ rows: new Rows() }).filter((n: number) => n > 0)[0]; } first();`},
	}

	invalid := []rule_tester.InvalidTestCase{
		// Non-optional `.filter` after parenthesized optional chain IS safe.
		autofixCase("case.js", `const [first] = (array?.bar).filter(x => x > 0);`, errDestructuringDeclaration, `const first = (array?.bar).find(x => x > 0);`),
		// Optional `[0]` on `.filter()` is safe (`.filter()` never returns nullish).
		autofixCase("case.js", `array.filter(x => x > 0)?.[0]`, errZeroIndex, `array.find(x => x > 0)`),
		autofixCase("case.js", `array?.filter(x => x > 0)?.[0]`, errZeroIndex, `array?.find(x => x > 0)`),
		// TypeScript type arguments on `.filter<S>()` are preserved.
		autofixCase("case.ts", `declare const values: (string | number)[]; const first = values.filter<string>((x): x is string => typeof x === 'string')[0];`, errZeroIndex, `declare const values: (string | number)[]; const first = values.find<string>((x): x is string => typeof x === 'string');`),
		// Generic callable binding whose call result instantiates to an array.
		autofixCase("case.ts", `declare const copy: <T extends { length: number }>(x: T) => T; const first = copy([1, 2]).filter(x => x > 0)[0];`, errZeroIndex, `declare const copy: <T extends { length: number }>(x: T) => T; const first = copy([1, 2]).find(x => x > 0);`),
		// Cyclic and nested union type-parameter constraints must terminate in isReplacementPartIncompatible.
		autofixCase("case.ts", `function first<T extends U | number[], U extends T | number[]>(x: T) { return x.filter((n: number) => n > 0)[0]; }`, errZeroIndex, `function first<T extends U | number[], U extends T | number[]>(x: T) { return x.find((n: number) => n > 0); }`),
		autofixCase("case.ts", `function first<T extends T | number[]>(x: T) { return x.filter((n: number) => n > 0)[0]; }`, errZeroIndex, `function first<T extends T | number[]>(x: T) { return x.find((n: number) => n > 0); }`),
		autofixCase("case.ts", `function first<T extends number[] | string[]>(x: T) { return x.filter((v: number | string) => v !== 0)[0]; }`, errZeroIndex, `function first<T extends number[] | string[]>(x: T) { return x.find((v: number | string) => v !== 0); }`),
		suggestCase(
			"case.ts",
			`interface Rows { tag: string; filter(fn: (n: number) => boolean): number[] } function first<T extends U | Rows, U extends number[]>(x: T) { return x.filter((n: number) => n > 0)[0]; }`,
			errZeroIndex,
			"find",
			`interface Rows { tag: string; filter(fn: (n: number) => boolean): number[] } function first<T extends U | Rows, U extends number[]>(x: T) { return x.find((n: number) => n > 0); }`,
		),
		// Explicit TypeScript return type on an arrow initializer takes precedence over JSDoc on the variable.
		autofixCase("case.ts", `/** @returns {{ length: number }} */ const get = (): number[] => [1, 2]; const first = get().filter(x => x > 0)[0];`, errZeroIndex, `/** @returns {{ length: number }} */ const get = (): number[] => [1, 2]; const first = get().find(x => x > 0);`),
		// JavaScript alias resolving to a class with `filter` but no `find` downgrades autofix to suggestion when the checker resolves the return type.
		{
			FileName: "case.js",
			Code:     `class Rows { /** @param {(n: number) => boolean} fn */ filter(fn) { return [1, 2].filter(fn); } } /** @returns {Rows} */ function load() { return new Rows(); } const read = load; const first = read().filter(n => n > 0)[0];`,
			Errors: []rule_tester.InvalidTestCaseError{
				makeError(
					`class Rows { /** @param {(n: number) => boolean} fn */ filter(fn) { return [1, 2].filter(fn); } } /** @returns {Rows} */ function load() { return new Rows(); } const read = load; const first = read().filter(n => n > 0)[0];`,
					errZeroIndex,
					1,
					makeSuggestion(`class Rows { /** @param {(n: number) => boolean} fn */ filter(fn) { return [1, 2].filter(fn); } } /** @returns {Rows} */ function load() { return new Rows(); } const read = load; const first = read().find(n => n > 0);`),
				),
			},
		},
		// JavaScript alias resolving to `{ filter: Function }` (zero call signatures) still withholds autofix when `find` is missing.
		{
			FileName: "case.js",
			Code:     `class Rows { /** @param {(n: number) => boolean} fn */ filter(fn) { return [1, 2].filter(fn); } } /** @returns {{ filter: Function }} */ function load() { return new Rows(); } const read = load; const first = read().filter((/** @type {number} */ n) => n > 0)[0];`,
			Errors: []rule_tester.InvalidTestCaseError{
				makeError(
					`class Rows { /** @param {(n: number) => boolean} fn */ filter(fn) { return [1, 2].filter(fn); } } /** @returns {{ filter: Function }} */ function load() { return new Rows(); } const read = load; const first = read().filter((/** @type {number} */ n) => n > 0)[0];`,
					errZeroIndex,
					1,
					makeSuggestion(`class Rows { /** @param {(n: number) => boolean} fn */ filter(fn) { return [1, 2].filter(fn); } } /** @returns {{ filter: Function }} */ function load() { return new Rows(); } const read = load; const first = read().find((/** @type {number} */ n) => n > 0);`),
				),
			},
		},
		// JavaScript JSDoc `@template {Function} F` type parameter constrained to `Function` withholds autofix when `find` is missing.
		suggestCase(
			"case.js",
			`/** @template {Function} F @param {F} filter */ function first(filter) { /** @returns {{ filter: F }} */ function load() { return { filter }; } const read = load; return read().filter((/** @type {number} */ n) => n > 0)[0]; }`,
			errZeroIndex,
			"find",
			`/** @template {Function} F @param {F} filter */ function first(filter) { /** @returns {{ filter: F }} */ function load() { return { filter }; } const read = load; return read().find((/** @type {number} */ n) => n > 0); }`,
		),
		// Explicit `as any` / inline `as () => any` / named `as Loader` / generic `as Loader<any>` keep the diagnostic while withholding the unsafe autofix.
		{
			FileName: "case.ts",
			Code:     `class Rows { filter(fn: (n: number) => boolean) { return [1, 2].filter(fn); } } function load(): unknown { return new Rows(); } /** @type {() => { filter: Function }} */ const rows = load as any; const first = rows().filter((n: number) => n > 0)[0];`,
			Errors: []rule_tester.InvalidTestCaseError{
				makeError(
					`class Rows { filter(fn: (n: number) => boolean) { return [1, 2].filter(fn); } } function load(): unknown { return new Rows(); } /** @type {() => { filter: Function }} */ const rows = load as any; const first = rows().filter((n: number) => n > 0)[0];`,
					errZeroIndex,
					1,
					makeSuggestion(`class Rows { filter(fn: (n: number) => boolean) { return [1, 2].filter(fn); } } function load(): unknown { return new Rows(); } /** @type {() => { filter: Function }} */ const rows = load as any; const first = rows().find((n: number) => n > 0);`),
				),
			},
		},
		{
			FileName: "case.ts",
			Code:     `class Rows { filter(fn: (n: number) => boolean) { return [1, 2].filter(fn); } } function load(): unknown { return new Rows(); } /** @type {() => { filter: Function }} */ const rows = load as () => any; const first = rows().filter((n: number) => n > 0)[0];`,
			Errors: []rule_tester.InvalidTestCaseError{
				makeError(
					`class Rows { filter(fn: (n: number) => boolean) { return [1, 2].filter(fn); } } function load(): unknown { return new Rows(); } /** @type {() => { filter: Function }} */ const rows = load as () => any; const first = rows().filter((n: number) => n > 0)[0];`,
					errZeroIndex,
					1,
					makeSuggestion(`class Rows { filter(fn: (n: number) => boolean) { return [1, 2].filter(fn); } } function load(): unknown { return new Rows(); } /** @type {() => { filter: Function }} */ const rows = load as () => any; const first = rows().find((n: number) => n > 0);`),
				),
			},
		},
		{
			FileName: "case.ts",
			Code:     `class Rows { filter(fn: (n: number) => boolean) { return [1, 2].filter(fn); } } function load(): unknown { return new Rows(); } type Loader = () => any; /** @type {() => { filter: Function }} */ const rows = load as Loader; const first = rows().filter((n: number) => n > 0)[0];`,
			Errors: []rule_tester.InvalidTestCaseError{
				makeError(
					`class Rows { filter(fn: (n: number) => boolean) { return [1, 2].filter(fn); } } function load(): unknown { return new Rows(); } type Loader = () => any; /** @type {() => { filter: Function }} */ const rows = load as Loader; const first = rows().filter((n: number) => n > 0)[0];`,
					errZeroIndex,
					1,
					makeSuggestion(`class Rows { filter(fn: (n: number) => boolean) { return [1, 2].filter(fn); } } function load(): unknown { return new Rows(); } type Loader = () => any; /** @type {() => { filter: Function }} */ const rows = load as Loader; const first = rows().find((n: number) => n > 0);`),
				),
			},
		},
		{
			FileName: "case.ts",
			Code:     `class Rows { filter(fn: (n: number) => boolean) { return [1, 2].filter(fn); } } function load(): unknown { return new Rows(); } type Loader<T> = () => T; /** @type {() => { filter: Function }} */ const rows = load as Loader<any>; const first = rows().filter((n: number) => n > 0)[0];`,
			Errors: []rule_tester.InvalidTestCaseError{
				makeError(
					`class Rows { filter(fn: (n: number) => boolean) { return [1, 2].filter(fn); } } function load(): unknown { return new Rows(); } type Loader<T> = () => T; /** @type {() => { filter: Function }} */ const rows = load as Loader<any>; const first = rows().filter((n: number) => n > 0)[0];`,
					errZeroIndex,
					1,
					makeSuggestion(`class Rows { filter(fn: (n: number) => boolean) { return [1, 2].filter(fn); } } function load(): unknown { return new Rows(); } type Loader<T> = () => T; /** @type {() => { filter: Function }} */ const rows = load as Loader<any>; const first = rows().find((n: number) => n > 0);`),
				),
			},
		},
		{
			FileName: "case.ts",
			Code:     `class Rows { filter(fn: (n: number) => boolean) { return [1, 2].filter(fn); } } function load(): unknown { return new Rows(); } type Loader = <T = any>() => T; /** @type {() => { filter: Function }} */ const rows = load as Loader; const first = rows().filter((n: number) => n > 0)[0];`,
			Errors: []rule_tester.InvalidTestCaseError{
				makeError(
					`class Rows { filter(fn: (n: number) => boolean) { return [1, 2].filter(fn); } } function load(): unknown { return new Rows(); } type Loader = <T = any>() => T; /** @type {() => { filter: Function }} */ const rows = load as Loader; const first = rows().filter((n: number) => n > 0)[0];`,
					errZeroIndex,
					1,
					makeSuggestion(`class Rows { filter(fn: (n: number) => boolean) { return [1, 2].filter(fn); } } function load(): unknown { return new Rows(); } type Loader = <T = any>() => T; /** @type {() => { filter: Function }} */ const rows = load as Loader; const first = rows().find((n: number) => n > 0);`),
				),
			},
		},
		{
			FileName: "case.ts",
			Code:     `class Rows { filter(fn: (n: number) => boolean) { return [1, 2].filter(fn); } } function load(): unknown { return new Rows(); } type Loader = <T>() => T; /** @type {() => { filter: Function }} */ const rows = load as Loader; const first = rows<any>().filter((n: number) => n > 0)[0];`,
			Errors: []rule_tester.InvalidTestCaseError{
				makeError(
					`class Rows { filter(fn: (n: number) => boolean) { return [1, 2].filter(fn); } } function load(): unknown { return new Rows(); } type Loader = <T>() => T; /** @type {() => { filter: Function }} */ const rows = load as Loader; const first = rows<any>().filter((n: number) => n > 0)[0];`,
					errZeroIndex,
					1,
					makeSuggestion(`class Rows { filter(fn: (n: number) => boolean) { return [1, 2].filter(fn); } } function load(): unknown { return new Rows(); } type Loader = <T>() => T; /** @type {() => { filter: Function }} */ const rows = load as Loader; const first = rows<any>().find((n: number) => n > 0);`),
				),
			},
		},
		autofixCase(
			"case.ts",
			`function load(): unknown { return [1, 2]; } interface Loader<T> { (): T } const rows = load as Loader<number[]>; const first = rows().filter((n: number) => n > 0)[0];`,
			errZeroIndex,
			`function load(): unknown { return [1, 2]; } interface Loader<T> { (): T } const rows = load as Loader<number[]>; const first = rows().find((n: number) => n > 0);`,
		),
		// Authored TypeScript assertion on callback keeps edit as suggestion.
		suggestCase("case.ts", `declare const values: number[]; const first = values.filter((x => x > 0) as (x: number) => boolean)[0];`, errZeroIndex, "find", `declare const values: number[]; const first = values.find((x => x > 0) as (x: number) => boolean);`),
		// Side effects in callbacks that downgrade autofix to suggestion.
		suggestCase("case.js", `values.filter(x => { if (x < 0) throw new Error(); return x > 0; })[0];`, errZeroIndex, "find", `values.find(x => { if (x < 0) throw new Error(); return x > 0; });`),
		suggestCase("case.js", "values.filter(x => String.raw`a${x}`)[0];", errZeroIndex, "find", "values.find(x => String.raw`a${x}`);"),
		suggestCase("case.js", `values.filter(x => [...x].length > 0)[0];`, errZeroIndex, "find", `values.find(x => [...x].length > 0);`),
		suggestCase("case.js", `values.filter(x => ({...x}).id > 0)[0];`, errZeroIndex, "find", `values.find(x => ({...x}).id > 0);`),
		suggestCase("case.js", `iterators.filter(it => { for (const v of it) { if (v > 0) return true; } return false; })[0];`, errZeroIndex, "find", `iterators.find(it => { for (const v of it) { if (v > 0) return true; } return false; });`),
		suggestCase("case.js", `values.filter(async x => { for await (const y of x) {} return true; })[0];`, errZeroIndex, "find", `values.find(async x => { for await (const y of x) {} return true; });`),
		suggestCase("case.js", `pairs.filter(([a]) => a > 0)[0];`, errZeroIndex, "find", `pairs.find(([a]) => a > 0);`),
		suggestCase("case.js", `lists.filter(([...rest]) => rest.length > 0)[0];`, errZeroIndex, "find", `lists.find(([...rest]) => rest.length > 0);`),
		suggestCase("case.js", `objects.filter(({ ...rest }) => rest.id > 0)[0];`, errZeroIndex, "find", `objects.find(({ ...rest }) => rest.id > 0);`),
		suggestCase("case.js", `values.filter(x => { with (x) { return id > 0; } })[0];`, errZeroIndex, "find", `values.find(x => { with (x) { return id > 0; } });`),
		suggestCase("case.js", `values.filter(x => { debugger; return x > 0; })[0];`, errZeroIndex, "find", `values.find(x => { debugger; return x > 0; });`),
		suggestCase("case.tsx", `values.filter(x => <Comp value={x} />)[0];`, errZeroIndex, "find", `values.find(x => <Comp value={x} />);`),
		suggestCase("case.tsx", `values.filter(x => <>{x}</>)[0];`, errZeroIndex, "find", `values.find(x => <>{x}</>);`),
		suggestCase("case.tsx", `values.filter(x => <div {...x} />)[0];`, errZeroIndex, "find", `values.find(x => <div {...x} />);`),
		suggestCase("case.ts", `values.filter(x => { using r = x; return true; })[0];`, errZeroIndex, "find", `values.find(x => { using r = x; return true; });`),
		suggestCase("case.ts", `values.filter(async x => { await using r = x; return true; })[0];`, errZeroIndex, "find", `values.find(async x => { await using r = x; return true; });`),
		suggestCase("case.ts", `values.filter(x => { @dec class C {} return x > 0; })[0];`, errZeroIndex, "find", `values.find(x => { @dec class C {} return x > 0; });`),
		// TypeScript proven getter / auto-accessor (member access and object destructuring) downgrades to suggestion.
		suggestCase("case.ts", `class Item { get id() { return 1; } } declare const xs: Item[]; xs.filter(x => x.id > 0)[0];`, errZeroIndex, "find", `class Item { get id() { return 1; } } declare const xs: Item[]; xs.find(x => x.id > 0);`),
		suggestCase("case.ts", `class Item { accessor id = 1; } declare const xs: Item[]; xs.filter(x => x.id > 0)[0];`, errZeroIndex, "find", `class Item { accessor id = 1; } declare const xs: Item[]; xs.find(x => x.id > 0);`),
		suggestCase("case.ts", `class Item { get id() { return 1; } } declare const xs: Item[]; xs.filter(({ id }) => id > 0)[0];`, errZeroIndex, "find", `class Item { get id() { return 1; } } declare const xs: Item[]; xs.find(({ id }) => id > 0);`),
		suggestCase("case.ts", `class Item { accessor id = 1; } declare const xs: Item[]; xs.filter(({ id: v }) => v > 0)[0];`, errZeroIndex, "find", `class Item { accessor id = 1; } declare const xs: Item[]; xs.find(({ id: v }) => v > 0);`),
		suggestCase("case.ts", `const k = "id"; class Item { get id() { return 1; } } declare const xs: Item[]; xs.filter(x => x[k] > 0)[0];`, errZeroIndex, "find", `const k = "id"; class Item { get id() { return 1; } } declare const xs: Item[]; xs.find(x => x[k] > 0);`),
		suggestCase("case.ts", `class Item { get id() { return 1; } } declare const xs: Item[]; xs.filter(x => x["i" + "d"] > 0)[0];`, errZeroIndex, "find", `class Item { get id() { return 1; } } declare const xs: Item[]; xs.find(x => x["i" + "d"] > 0);`),
		suggestCase("case.ts", `const k = "id"; class Item { get id() { return 1; } } declare const xs: Item[]; xs.filter(({ [k]: v }) => v > 0)[0];`, errZeroIndex, "find", `const k = "id"; class Item { get id() { return 1; } } declare const xs: Item[]; xs.find(({ [k]: v }) => v > 0);`),
		suggestCase("case.ts", `const sym = Symbol("id"); class Item { get [sym]() { return 1; } } declare const xs: Item[]; xs.filter(x => x[sym] > 0)[0];`, errZeroIndex, "find", `const sym = Symbol("id"); class Item { get [sym]() { return 1; } } declare const xs: Item[]; xs.find(x => x[sym] > 0);`),
		// Inline getters, tagged templates / spreads inside nested functions/methods (matching upstream),
		// expression-target `for..in`, sparse arrays (including asserted), and member destructuring assignments with evaluation-order risk downgrade to suggestion.
		suggestCase("case.js", "[1, 2].filter(x => ({ get ok() { return track`${x}`; } }).ok)[0];", errZeroIndex, "find", "[1, 2].find(x => ({ get ok() { return track`${x}`; } }).ok);"),
		suggestCase("case.js", `let calls = 0; [1, 2].filter(x => ({ get ok() { calls++; return true; } }).ok)[0];`, errZeroIndex, "find", `let calls = 0; [1, 2].find(x => ({ get ok() { calls++; return true; } }).ok);`),
		suggestCase("case.js", "[1, 2].filter(x => +{ valueOf() { return track`${x}`; } })[0];", errZeroIndex, "find", "[1, 2].find(x => +{ valueOf() { return track`${x}`; } });"),
		suggestCase("case.js", "[1, 2].filter(x => +{ valueOf(v = track`${x}`) { return v; } })[0];", errZeroIndex, "find", "[1, 2].find(x => +{ valueOf(v = track`${x}`) { return v; } });"),
		suggestCase("case.js", "[1, 2].filter(x => +{ valueOf: () => track`${x}` })[0];", errZeroIndex, "find", "[1, 2].find(x => +{ valueOf: () => track`${x}` });"),
		suggestCase("case.ts", "function track(...args: unknown[]) { return 1; } [1, 2].filter(x => +{ valueOf: (() => track`${x}`) as () => number })[0];", errZeroIndex, "find", "function track(...args: unknown[]) { return 1; } [1, 2].find(x => +{ valueOf: (() => track`${x}`) as () => number });"),
		suggestCase("case.js", "const key = Symbol.toPrimitive; [1, 2].filter(x => +{ [key]() { return track`${x}`; } })[0];", errZeroIndex, "find", "const key = Symbol.toPrimitive; [1, 2].find(x => +{ [key]() { return track`${x}`; } });"),
		suggestCase("case.js", `values.filter(x => { const f = () => [...x]; return x > 0; })[0];`, errZeroIndex, "find", `values.find(x => { const f = () => [...x]; return x > 0; });`),
		suggestCase("case.js", "[1, 2].filter(x => { const f = () => track`${x}`; return x > 0; })[0];", errZeroIndex, "find", "[1, 2].find(x => { const f = () => track`${x}`; return x > 0; });"),
		suggestCase("case.js", `let lastKey; [{ a: 1 }, { b: 2 }].filter(x => { for (lastKey in x) {} return true; })[0];`, errZeroIndex, "find", `let lastKey; [{ a: 1 }, { b: 2 }].find(x => { for (lastKey in x) {} return true; });`),
		suggestCase("case.js", `[, 2].filter(x => x !== 1)[0];`, errZeroIndex, "find", `[, 2].find(x => x !== 1);`),
		suggestCase("case.ts", `([, 2] as const).filter(() => true)[0];`, errZeroIndex, "find", `([, 2] as const).find(() => true);`),
		suggestCase("case.js", `new Array(3).filter(x => x.id > 0)[0];`, errZeroIndex, "find", `new Array(3).find(x => x.id > 0);`),
		suggestCase("case.ts", `const List = Array; new List<{ active: boolean }>(3).filter(x => x.active)[0];`, errZeroIndex, "find", `const List = Array; new List<{ active: boolean }>(3).find(x => x.active);`),
		suggestCase("case.ts", `const List = Array<{ active: boolean }>; new List(3).filter(x => x.active)[0];`, errZeroIndex, "find", `const List = Array<{ active: boolean }>; new List(3).find(x => x.active);`),
		suggestCase("case.ts", `const List = Array<{ active: boolean }>; new List(3).filter(x => x.active).at(-1);`, errAtMinusOne, "findLast", `const List = Array<{ active: boolean }>; new List(3).findLast(x => x.active);`),
		suggestCase("case.ts", `const List = globalThis.Array; new List<{ active: boolean }>(3).filter(x => x.active)[0];`, errZeroIndex, "find", `const List = globalThis.Array; new List<{ active: boolean }>(3).find(x => x.active);`),
		suggestCase("case.ts", `const List = globalThis["Array"]; new List<{ active: boolean }>(3).filter(x => x.active)[0];`, errZeroIndex, "find", `const List = globalThis["Array"]; new List<{ active: boolean }>(3).find(x => x.active);`),
		suggestCase("case.ts", `const { Array: List } = globalThis; new List<{ active: boolean }>(3).filter(x => x.active)[0];`, errZeroIndex, "find", `const { Array: List } = globalThis; new List<{ active: boolean }>(3).find(x => x.active);`),
		suggestCase("case.ts", `new globalThis.Array<{ active: boolean }>(3).filter(x => x.active)[0];`, errZeroIndex, "find", `new globalThis.Array<{ active: boolean }>(3).find(x => x.active);`),
		suggestCase("case.ts", `function run(Ctor: ArrayConstructor) { return new Ctor<{ active: boolean }>(3).filter(x => x.active)[0]; }`, errZeroIndex, "find", `function run(Ctor: ArrayConstructor) { return new Ctor<{ active: boolean }>(3).find(x => x.active); }`),
		suggestCase("case.ts", `function run<T extends ArrayConstructor>(Ctor: T) { return new Ctor<{ active: boolean }>(3).filter(x => x.active)[0]; }`, errZeroIndex, "find", `function run<T extends ArrayConstructor>(Ctor: T) { return new Ctor<{ active: boolean }>(3).find(x => x.active); }`),
		suggestCase("case.ts", `declare const Ctor: ArrayConstructor | (new (n: number) => { active: boolean }[]); new Ctor(3).filter(x => x.active)[0];`, errZeroIndex, "find", `declare const Ctor: ArrayConstructor | (new (n: number) => { active: boolean }[]); new Ctor(3).find(x => x.active);`),
		suggestCase("case.ts", `const List = Array; (List as any)(3).filter((x: any) => x.active)[0];`, errZeroIndex, "find", `const List = Array; (List as any)(3).find((x: any) => x.active);`),
		suggestCase("case.ts", `type Row = { active: boolean }; const List: new (n: number) => Row[] = Array; new List(3).filter(x => x.active)[0];`, errZeroIndex, "find", `type Row = { active: boolean }; const List: new (n: number) => Row[] = Array; new List(3).find(x => x.active);`),
		suggestCase("case.ts", `type Row = { active: boolean }; const List: (n: number) => Row[] = Array; List(3).filter(x => x.active)[0];`, errZeroIndex, "find", `type Row = { active: boolean }; const List: (n: number) => Row[] = Array; List(3).find(x => x.active);`),
		suggestCase("case.ts", `type Row = { active: boolean }; const List = Array as new (n: number) => Row[]; new List(3).filter(x => x.active)[0];`, errZeroIndex, "find", `type Row = { active: boolean }; const List = Array as new (n: number) => Row[]; new List(3).find(x => x.active);`),
		suggestCase("case.ts", `type Row = { active: boolean }; const List: new (n: number) => Row[] = Array; new List(3).filter(x => x.active).at(-1);`, errAtMinusOne, "findLast", `type Row = { active: boolean }; const List: new (n: number) => Row[] = Array; new List(3).findLast(x => x.active);`),
		autofixCase("case.ts", `export {}; declare const Array: new (n: number) => { active: boolean }[]; new Array(3).filter(x => x.active)[0];`, errZeroIndex, `export {}; declare const Array: new (n: number) => { active: boolean }[]; new Array(3).find(x => x.active);`),
		suggestCase("case.ts", `const dims = [3] as const; new Array<{ active: boolean }>(...dims).filter(x => x.active)[0];`, errZeroIndex, "find", `const dims = [3] as const; new Array<{ active: boolean }>(...dims).find(x => x.active);`),
		suggestCase("case.ts", `declare const dims: number[]; new Array<{ active: boolean }>(...dims).filter(x => x.active)[0];`, errZeroIndex, "find", `declare const dims: number[]; new Array<{ active: boolean }>(...dims).find(x => x.active);`),
		autofixCase("case.ts", `const List = Array; new List(1, 2).filter(x => x > 0)[0];`, errZeroIndex, `const List = Array; new List(1, 2).find(x => x > 0);`),
		autofixCase("case.ts", `const List = Array<{ active: boolean }>; new List({ active: true }, { active: false }).filter(x => x.active)[0];`, errZeroIndex, `const List = Array<{ active: boolean }>; new List({ active: true }, { active: false }).find(x => x.active);`),
		autofixCase("case.ts", `declare const rest: number[]; new Array(1, 2, ...rest).filter(x => x > 0)[0];`, errZeroIndex, `declare const rest: number[]; new Array(1, 2, ...rest).find(x => x > 0);`),
		autofixCase("case.ts", `declare const rest: string[]; new Array(...rest, "x").filter(x => x.length > 0)[0];`, errZeroIndex, `declare const rest: string[]; new Array(...rest, "x").find(x => x.length > 0);`),
		autofixCase("case.ts", `declare const Make: new (x: { active: boolean }) => { active: boolean }[]; new Make({ active: true }).filter(x => x.active)[0];`, errZeroIndex, `declare const Make: new (x: { active: boolean }) => { active: boolean }[]; new Make({ active: true }).find(x => x.active);`),
		autofixCase("case.ts", `const Array = (x: { active: boolean }) => [x]; Array({ active: true }).filter(x => x.active)[0];`, errZeroIndex, `const Array = (x: { active: boolean }) => [x]; Array({ active: true }).find(x => x.active);`),
		autofixCase("case.ts", `new Int32Array(3).filter(x => x > 0)[0];`, errZeroIndex, `new Int32Array(3).find(x => x > 0);`),
		suggestCase("case.js", `[pick().x] = arr.filter(v => v > 0);`, errDestructuringAssignment, "find", `pick().x = arr.find(v => v > 0);`),
		suggestCase("case.js", `[box.value] = rows().filter(x => x > 0);`, errDestructuringAssignment, "find", `box.value = rows().find(x => x > 0);`),
		suggestCase("case.js", `[box.value] = array.filter(x => x > 0, mutateBox());`, errDestructuringAssignment, "find", `box.value = array.find(x => x > 0, mutateBox());`),
		// Aliased Array constructor and Array subclass behind `&&` still report (matching upstream), and nested `&&` chains stay linear in TS.
		autofixCase("case.js", `const List = Array; function run(config) { const xs = config && new List(1, 2); return xs?.filter(x => x > 0)[0]; }`, errZeroIndex, `const List = Array; function run(config) { const xs = config && new List(1, 2); return xs?.find(x => x > 0); }`),
		autofixCase("case.js", `class Items extends Array {} function first(options) { const values = options && new Items(1, 2); return values?.filter(x => x > 0)[0]; }`, errZeroIndex, `class Items extends Array {} function first(options) { const values = options && new Items(1, 2); return values?.find(x => x > 0); }`),
		autofixCase("case.ts", `function first(e?: true) { const a0 = [1, 2]; const a1 = e && a0; const a2 = e && a1; const a3 = e && a2; const a4 = e && a3; const a5 = e && a4; const a6 = e && a5; const a7 = e && a6; const a8 = e && a7; const a9 = e && a8; const a10 = e && a9; const a11 = e && a10; const a12 = e && a11; const a13 = e && a12; const a14 = e && a13; const a15 = e && a14; const a16 = e && a15; return a16?.filter(n => n > 0)[0]; }`, errZeroIndex, `function first(e?: true) { const a0 = [1, 2]; const a1 = e && a0; const a2 = e && a1; const a3 = e && a2; const a4 = e && a3; const a5 = e && a4; const a6 = e && a5; const a7 = e && a6; const a8 = e && a7; const a9 = e && a8; const a10 = e && a9; const a11 = e && a10; const a12 = e && a11; const a13 = e && a12; const a14 = e && a13; const a15 = e && a14; const a16 = e && a15; return a16?.find(n => n > 0); }`),
		// TypeScript assertion / `satisfies` destructuring targets are parenthesized when `[` / `]` are removed.
		autofixCase("case.ts", `let first: number | undefined; [first as number | undefined] = [1, 2].filter(x => x > 0);`, errDestructuringAssignment, `let first: number | undefined; (first as number | undefined) = [1, 2].find(x => x > 0);`),
		autofixCase("case.ts", `let first: number | undefined; [first satisfies number | undefined] = [1, 2].filter(x => x > 0);`, errDestructuringAssignment, `let first: number | undefined; (first satisfies number | undefined) = [1, 2].find(x => x > 0);`),
		autofixCase("case.ts", `let first: number | undefined; [<number | undefined>first] = [1, 2].filter(x => x > 0);`, errDestructuringAssignment, `let first: number | undefined; (<number | undefined>first) = [1, 2].find(x => x > 0);`),
		// Replacement method / argument signature checks:
		// TypedArray#find requires boolean (including intersections, extending interfaces, unions, and generic constraints),
		// TypedArray#findLast accepts unknown, generic `<T extends Uint8Array>` preserves `this = T`,
		// custom unions missing `find`, incompatible 2nd argument, and explicit `<S>` without a type predicate downgrade to suggestion.
		suggestCase("case.ts", `declare const bytes: Uint8Array; const first = bytes.filter(x => x & 0x80)[0];`, errZeroIndex, "find", `declare const bytes: Uint8Array; const first = bytes.find(x => x & 0x80);`),
		suggestCase("case.ts", `type Bytes = Uint8Array & { tag: string }; declare const bytes: Bytes; const first = bytes.filter(x => x & 0x80)[0];`, errZeroIndex, "find", `type Bytes = Uint8Array & { tag: string }; declare const bytes: Bytes; const first = bytes.find(x => x & 0x80);`),
		suggestCase("case.ts", `interface Bytes extends Uint8Array {} declare const bytes: Bytes; const first = bytes.filter(x => x & 0x80)[0];`, errZeroIndex, "find", `interface Bytes extends Uint8Array {} declare const bytes: Bytes; const first = bytes.find(x => x & 0x80);`),
		suggestCase("case.ts", `function f<T extends Uint8Array>(bytes: T) { return bytes.filter(x => x & 0x80)[0]; }`, errZeroIndex, "find", `function f<T extends Uint8Array>(bytes: T) { return bytes.find(x => x & 0x80); }`),
		suggestCase("case.ts", `declare const bytes: Uint8Array | number[]; const first = bytes.filter(x => x & 0x80)[0];`, errZeroIndex, "find", `declare const bytes: Uint8Array | number[]; const first = bytes.find(x => x & 0x80);`),
		suggestCase("case.ts", `class Rows { filter(fn: (x: number) => boolean): number[] { return []; } } declare const xs: Rows | number[]; const first = xs.filter(x => x > 0)[0];`, errZeroIndex, "find", `class Rows { filter(fn: (x: number) => boolean): number[] { return []; } } declare const xs: Rows | number[]; const first = xs.find(x => x > 0);`),
		suggestCase("case.ts", `interface Rows { filter(fn: (n: number) => boolean, ctx: string): number[]; find(fn: (n: number) => boolean, ctx: number): number | undefined; } declare const xs: number[] | Rows; const first = xs.filter(n => n > 0, "ctx")[0];`, errZeroIndex, "find", `interface Rows { filter(fn: (n: number) => boolean, ctx: string): number[]; find(fn: (n: number) => boolean, ctx: number): number | undefined; } declare const xs: number[] | Rows; const first = xs.find(n => n > 0, "ctx");`),
		suggestCase("case.ts", `interface Rows { filter(fn: (n: number) => boolean, ctx: unknown): number[]; find(fn: (n: number) => boolean, ctx: number): number | undefined; } declare const xs: Rows | number[]; declare const context: unknown; const first = xs.filter(n => n > 0, context)[0];`, errZeroIndex, "find", `interface Rows { filter(fn: (n: number) => boolean, ctx: unknown): number[]; find(fn: (n: number) => boolean, ctx: number): number | undefined; } declare const xs: Rows | number[]; declare const context: unknown; const first = xs.find(n => n > 0, context);`),
		suggestCase("case.ts", `interface Rows { filter(fn: (n: number) => boolean, ctx: unknown): number[]; find(fn: (n: number) => boolean, ...args: [ctx: number, label?: string]): number | undefined; } declare const xs: Rows | number[]; const first = xs.filter(n => n > 0, "label")[0];`, errZeroIndex, "find", `interface Rows { filter(fn: (n: number) => boolean, ctx: unknown): number[]; find(fn: (n: number) => boolean, ...args: [ctx: number, label?: string]): number | undefined; } declare const xs: Rows | number[]; const first = xs.find(n => n > 0, "label");`),
		suggestCase("case.ts", `interface Rows { filter(fn: (n: number) => boolean, ctx: unknown): number[]; find(fn: (n: number) => boolean, ...args: [ctx: unknown, label: string]): number | undefined; } declare const xs: Rows | number[]; const first = xs.filter(n => n > 0, "label")[0];`, errZeroIndex, "find", `interface Rows { filter(fn: (n: number) => boolean, ctx: unknown): number[]; find(fn: (n: number) => boolean, ...args: [ctx: unknown, label: string]): number | undefined; } declare const xs: Rows | number[]; const first = xs.find(n => n > 0, "label");`),
		suggestCase("case.ts", `interface Rows { filter(fn: (n: number) => boolean, ctx: unknown): number[]; find(fn: (n: number) => boolean, ...args: []): number | undefined; } declare const xs: Rows | number[]; const first = xs.filter(n => n > 0, "label")[0];`, errZeroIndex, "find", `interface Rows { filter(fn: (n: number) => boolean, ctx: unknown): number[]; find(fn: (n: number) => boolean, ...args: []): number | undefined; } declare const xs: Rows | number[]; const first = xs.find(n => n > 0, "label");`),
		suggestCase("case.ts", `interface Rows { filter(fn: (n: number) => boolean, ctx?: unknown): number[]; find(fn: (n: number) => boolean, ...args: [...ids: number[], tag: string]): number | undefined; } declare const xs: Rows | number[]; const first = xs.filter(n => n > 0, 1)[0];`, errZeroIndex, "find", `interface Rows { filter(fn: (n: number) => boolean, ctx?: unknown): number[]; find(fn: (n: number) => boolean, ...args: [...ids: number[], tag: string]): number | undefined; } declare const xs: Rows | number[]; const first = xs.find(n => n > 0, 1);`),
		suggestCase("case.ts", `interface Rows { filter(fn: (n: number) => boolean, ctx?: unknown): number[]; find(fn: (n: number) => boolean, ...args: [...ids: number[], tag: string]): number | undefined; } declare const xs: Rows | number[]; const first = xs.filter(n => n > 0)[0];`, errZeroIndex, "find", `interface Rows { filter(fn: (n: number) => boolean, ctx?: unknown): number[]; find(fn: (n: number) => boolean, ...args: [...ids: number[], tag: string]): number | undefined; } declare const xs: Rows | number[]; const first = xs.find(n => n > 0);`),
		suggestCase("case.ts", `interface Rows { filter(fn: (n: number) => boolean, ctx?: unknown): number[]; findLast(fn: (n: number) => boolean, ...args: [...ids: number[], tag: string]): number | undefined; } declare const xs: Rows | number[]; const last = xs.filter(n => n > 0).pop();`, errPop, "findLast", `interface Rows { filter(fn: (n: number) => boolean, ctx?: unknown): number[]; findLast(fn: (n: number) => boolean, ...args: [...ids: number[], tag: string]): number | undefined; } declare const xs: Rows | number[]; const last = xs.findLast(n => n > 0);`),
		suggestCase("case.ts", `interface Rows { filter(fn: (n: number) => boolean, ctx?: unknown): number[]; find(fn: (n: number) => boolean, ...args: [ctx: number, ...ids: number[], tag: string]): number | undefined; } declare const xs: Rows | number[]; const first = xs.filter(n => n > 0, 1)[0];`, errZeroIndex, "find", `interface Rows { filter(fn: (n: number) => boolean, ctx?: unknown): number[]; find(fn: (n: number) => boolean, ...args: [ctx: number, ...ids: number[], tag: string]): number | undefined; } declare const xs: Rows | number[]; const first = xs.find(n => n > 0, 1);`),
		suggestCase("case.ts", `interface Rows { filter(fn: (n: number) => boolean, ctx?: unknown): number[]; find(fn: (n: number) => boolean, ...args: [] | [ctx: number, label: string]): number | undefined; } declare const xs: Rows | number[]; const first = xs.filter(n => n > 0, 1)[0];`, errZeroIndex, "find", `interface Rows { filter(fn: (n: number) => boolean, ctx?: unknown): number[]; find(fn: (n: number) => boolean, ...args: [] | [ctx: number, label: string]): number | undefined; } declare const xs: Rows | number[]; const first = xs.find(n => n > 0, 1);`),
		suggestCase("case.ts", `interface Rows<T extends unknown[]> { filter(fn: (n: number) => boolean): number[]; find(fn: (n: number) => boolean, ...args: T): number | undefined; } function f<T extends unknown[]>(xs: Rows<T> | number[]) { return xs.filter(n => n > 0)[0]; }`, errZeroIndex, "find", `interface Rows<T extends unknown[]> { filter(fn: (n: number) => boolean): number[]; find(fn: (n: number) => boolean, ...args: T): number | undefined; } function f<T extends unknown[]>(xs: Rows<T> | number[]) { return xs.find(n => n > 0); }`),
		autofixCase("case.ts", `interface Rows { filter(fn: (n: number) => boolean, ctx?: unknown): number[]; find(fn: (n: number) => boolean, ...args: readonly unknown[]): number | undefined; } declare const xs: Rows | number[]; const first = xs.filter(n => n > 0)[0];`, errZeroIndex, `interface Rows { filter(fn: (n: number) => boolean, ctx?: unknown): number[]; find(fn: (n: number) => boolean, ...args: readonly unknown[]): number | undefined; } declare const xs: Rows | number[]; const first = xs.find(n => n > 0);`),
		autofixCase("case.ts", `interface Rows { filter(fn: (n: number) => boolean, ctx: unknown): number[]; find(fn: (n: number) => boolean, ...args: [ctx: string, label?: number]): number | undefined; } declare const xs: Rows | number[]; const first = xs.filter(n => n > 0, "label")[0];`, errZeroIndex, `interface Rows { filter(fn: (n: number) => boolean, ctx: unknown): number[]; find(fn: (n: number) => boolean, ...args: [ctx: string, label?: number]): number | undefined; } declare const xs: Rows | number[]; const first = xs.find(n => n > 0, "label");`),
		suggestCase("case.ts", `interface Custom<T> extends Array<T> { filter<S>(predicate: (value: T) => boolean): S[]; } declare const xs: Custom<string | number>; const first = xs.filter<string>(x => x !== 0)[0];`, errZeroIndex, "find", `interface Custom<T> extends Array<T> { filter<S>(predicate: (value: T) => boolean): S[]; } declare const xs: Custom<string | number>; const first = xs.find<string>(x => x !== 0);`),
		autofixCase("case.ts", `declare const bytes: Uint8Array; const first = bytes.filter(x => x > 0)[0];`, errZeroIndex, `declare const bytes: Uint8Array; const first = bytes.find(x => x > 0);`),
		autofixCase("case.ts", `function f<T extends Uint8Array>(bytes: T) { return bytes.filter((x, _i, arr) => x > 0 && arr === bytes)[0]; }`, errZeroIndex, `function f<T extends Uint8Array>(bytes: T) { return bytes.find((x, _i, arr) => x > 0 && arr === bytes); }`),
		autofixCase("case.ts", `type Bytes = Uint8Array & { tag: string }; declare const bytes: Bytes; const first = bytes.filter((x, _i, arr) => x > 0 && arr.length > 0)[0];`, errZeroIndex, `type Bytes = Uint8Array & { tag: string }; declare const bytes: Bytes; const first = bytes.find((x, _i, arr) => x > 0 && arr.length > 0);`),
		autofixCase("case.ts", `declare const bytes: Uint8Array; const last = bytes.filter(x => x & 0x80).at(-1);`, errAtMinusOne, `declare const bytes: Uint8Array; const last = bytes.findLast(x => x & 0x80);`),
		autofixCase("case.ts", `type Bytes = Uint8Array & { tag: string }; declare const bytes: Bytes; const last = bytes.filter(x => x & 0x80).at(-1);`, errAtMinusOne, `type Bytes = Uint8Array & { tag: string }; declare const bytes: Bytes; const last = bytes.findLast(x => x & 0x80);`),
		autofixCase("case.ts", `interface Bytes extends Uint8Array {} declare const bytes: Bytes; const last = bytes.filter(x => x & 0x80).at(-1);`, errAtMinusOne, `interface Bytes extends Uint8Array {} declare const bytes: Bytes; const last = bytes.findLast(x => x & 0x80);`),
		// Interface bases (including multi-part merged interfaces) extending Array / TypedArray work both directly and via property access.
		autofixCase("case.ts", `interface Scores extends Array<number> {} declare const state: { scores: Scores }; const best = state.scores.filter(x => x > 0)[0];`, errZeroIndex, `interface Scores extends Array<number> {} declare const state: { scores: Scores }; const best = state.scores.find(x => x > 0);`),
		autofixCase("case.ts", `interface Scores { tag: string } interface Scores extends Array<number> {} declare const scores: Scores; const best = scores.filter(x => x > 0)[0];`, errZeroIndex, `interface Scores { tag: string } interface Scores extends Array<number> {} declare const scores: Scores; const best = scores.find(x => x > 0);`),
		autofixCase("case.ts", `interface Bytes extends Uint8Array {} declare const state: { bytes: Bytes }; const best = state.bytes.filter(x => x > 0)[0];`, errZeroIndex, `interface Bytes extends Uint8Array {} declare const state: { bytes: Bytes }; const best = state.bytes.find(x => x > 0);`),
		// `items[0]` in the `with` discriminant expression is in the outer scope, and parenthesized `return(items[0])` adds no spurious space.
		autofixCase("case.js", `const items = [1, 2].filter(x => x > 0); with (items[0]) { foo(); }`, errVariable, `const item = [1, 2].find(x => x > 0); with (item) { foo(); }`),
		autofixCase("case.js", `const items = array.filter(x => x > 0); function f() { return(items[0]); }`, errVariable, `const item = array.find(x => x > 0); function f() { return(item); }`),
		// Pure uncalled nested arrow function does NOT block autofix.
		autofixCase("case.js", `values.filter(x => { const f = () => x + 1; return x > 0; })[0];`, errZeroIndex, `values.find(x => { const f = () => x + 1; return x > 0; });`),
		// Destructuring target referencing the same filtered variable inside a computed key stays non-overlapping.
		autofixCase("case.js", `const items = array.filter(x => x > 0); [obj[items[0]]] = items;`, errVariable, `const item = array.find(x => x > 0); obj[item] = item;`),
		// Type annotation on destructuring declaration referencing filtered variable blocks edit.
		reportOnlyCase("case.ts", `const items = array.filter(x => x > 0); const [a]: [number] = items;`, errVariable),
		// Parenthesized object destructuring assignment (including JSDoc cast) does not add duplicate parentheses.
		autofixCase("case.js", `([{foo}] = array.filter(x => x > 0));`, errDestructuringAssignment, `({foo} = array.find(x => x > 0));`),
		autofixCase("case.js", `/** @type {any} */ ([{foo}] = array.filter(x => x > 0));`, errDestructuringAssignment, `/** @type {any} */ ({foo} = array.find(x => x > 0));`),
		// Destructuring assignment target starting with `let[` is parenthesized so it remains valid JS.
		autofixCase("case.js", `[let[0]] = array.filter(x => x > 0);`, errDestructuringAssignment, `(let[0] = array.find(x => x > 0));`),
		// Token-merging spacing after `else` / `do` and before `in` / `instanceof` / `as` / `satisfies`.
		autofixCase("case.js", `if (cond) a(); else[foo] = array.filter(x => x > 0);`, errDestructuringAssignment, `if (cond) a(); else foo = array.find(x => x > 0);`),
		autofixCase("case.js", `do[foo] = array.filter(x => x > 0); while (false);`, errDestructuringAssignment, `do foo = array.find(x => x > 0); while (false);`),
		autofixCase("case.js", `if (cond) a(); else[this.x] = array.filter(x => x > 0);`, errDestructuringAssignment, `if (cond) a(); else this.x = array.find(x => x > 0);`),
		autofixCase("case.js", `if (cond) a(); else[[foo]] = array.filter(x => x > 0);`, errDestructuringAssignment, `if (cond) a(); else[foo] = array.find(x => x > 0);`),
		autofixCase("case.js", `const items = array.filter(x => x > 0); if (cond) a(); else[foo] = items;`, errVariable, `const item = array.find(x => x > 0); if (cond) a(); else foo = item;`),
		autofixCase("case.js", `const items = array.filter(x => x > 0); const x = items[0]in obj;`, errVariable, `const item = array.find(x => x > 0); const x = item in obj;`),
		autofixCase("case.js", `const foo = array.filter(x => x > 0); const x = foo[0]instanceof Bar;`, errVariable, `const foo = array.find(x => x > 0); const x = foo instanceof Bar;`),
		autofixCase("case.ts", `const foo = array.filter(x => x > 0); const x = foo[0]as number;`, errVariable, `const foo = array.find(x => x > 0); const x = foo as number;`),
		autofixCase("case.ts", `const foo = array.filter(x => x > 0); const x = foo[0]satisfies number;`, errVariable, `const foo = array.find(x => x > 0); const x = foo satisfies number;`),
		// Comma expression inside `for` initializer and update.
		autofixCase("case.js", `for (prep(), [a] = array.filter(x => x > 0); a; ) {}`, errDestructuringAssignment, `for (prep(), a = array.find(x => x > 0); a; ) {}`),
		autofixCase("case.js", `for (; a; prep(), [a] = array.filter(x => x > 0)) {}`, errDestructuringAssignment, `for (; a; prep(), a = array.find(x => x > 0)) {}`),
		// JSDoc cast wrapping `.filter()` preserves the cast.
		autofixCase("case.js", `/** @type {any} */ (array.filter(x => x > 0))[0];`, errZeroIndex, `/** @type {any} */ (array.find(x => x > 0));`),
		// Inflection and reserved-name edge cases.
		autofixCase("case.js", `const cookies = array.filter(x => x > 0); console.log(cookies[0]);`, errVariable, `const cookie = array.find(x => x > 0); console.log(cookie);`),
		autofixCase("case.js", `const s = array.filter(x => x > 0); console.log(s[0]);`, errVariable, `const s = array.find(x => x > 0); console.log(s);`),
		autofixCase("case.js", `const NaNs = array.filter(x => x > 0); console.log(NaNs[0]);`, errVariable, `const NaN_ = array.find(x => x > 0); console.log(NaN_);`),
		autofixCase("case.js", "const undefined"+"s = array.filter(x => x > 0); console.log(undefined"+"s[0]);", errVariable, `const undefined_ = array.find(x => x > 0); console.log(undefined_);`),
		// Global / ambient / TS utility type / classic JSX factory collision guards.
		{
			FileName: "case.js",
			Code:     `const Maps = array.filter(x => x > 0); console.log(Maps[0]);`,
			Globals:  map[string]any{"Map": "readonly"},
			Output:   []string{`const Map_ = array.find(x => x > 0); console.log(Map_);`},
			Errors:   []rule_tester.InvalidTestCaseError{makeError(`const Maps = array.filter(x => x > 0); console.log(Maps[0]);`, errVariable, 0)},
		},
		autofixCase("case.ts", `const Nodes = [1, 2].filter(x => x > 0); console.log(Nodes[0]);`, errVariable, `const Node_ = [1, 2].find(x => x > 0); console.log(Node_);`),
		autofixCase("case.ts", `export function f() { const Records = [1, 2].filter(x => x > 0); return Records[0]; }`, errVariable, `export function f() { const Record_ = [1, 2].find(x => x > 0); return Record_; }`),
		autofixCase("case.jsx", "/** @jsx h */\nconst hs = [1, 2].filter(x => x > 0); console.log(hs[0]); const el = <div />;", errVariable, "/** @jsx h */\nconst h_ = [1, 2].find(x => x > 0); console.log(h_); const el = <div />;"),
		// Multiple subtree collisions avoid quadratic scans and pick the next free suffix.
		autofixCase("case.js", `const items = array.filter(x => x > 0); function f() { const item = 1, item_ = 2, item__ = 3; return items[0]; }`, errVariable, `const item___ = array.find(x => x > 0); function f() { const item = 1, item_ = 2, item__ = 3; return item___; }`),
		// Hoisted `var` checks sibling blocks in the enclosing function scope.
		autofixCase("case.js",
			`function f() { { var items = array.filter(x => x > 0); console.log(items[0]); } { const item = 1; } }`,
			errVariable,
			`function f() { { var item_ = array.find(x => x > 0); console.log(item_); } { const item = 1; } }`,
		),
		// Sequential multi-pass rename via extended fix range avoids creating colliding names.
		{
			FileName: "case.js",
			Code:     `const items = a.filter(x => x > 0); console.log(items[0]); { const items = b.filter(x => x > 0); console.log(items[0]); }`,
			Output: []string{
				`const item = a.find(x => x > 0); console.log(item); { const items = b.filter(x => x > 0); console.log(items[0]); }`,
				`const item = a.find(x => x > 0); console.log(item); { const item_ = b.find(x => x > 0); console.log(item_); }`,
			},
			Errors: []rule_tester.InvalidTestCaseError{
				makeError(`const items = a.filter(x => x > 0); console.log(items[0]); { const items = b.filter(x => x > 0); console.log(items[0]); }`, errVariable, 0),
				makeError(`const items = a.filter(x => x > 0); console.log(items[0]); { const items = b.filter(x => x > 0); console.log(items[0]); }`, errVariable, 1),
			},
		},
		// Explicit UTF-16 coordinates after a surrogate-pair character (`🦄` = 2 UTF-16 code units).
		{
			FileName: "case.js",
			Code:     `const x = "🦄"; array.filter(v => v > 0)[0];`,
			Output:   []string{`const x = "🦄"; array.find(v => v > 0);`},
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: errZeroIndex,
				Message:   expectedMessage(errZeroIndex),
				Line:      1,
				Column:    23,
				EndLine:   1,
				EndColumn: 29,
			}},
		},
		// Options shapes: empty object `[{}]`, explicit `[]`, `checkFromLast: true`, and `checkFromLast: false` on forward patterns.
		{
			FileName: "case.js",
			Code:     `array.filter(x => x > 0).pop();`,
			Options:  []any{map[string]any{}},
			Output:   []string{`array.findLast(x => x > 0);`},
			Errors:   []rule_tester.InvalidTestCaseError{makeError(`array.filter(x => x > 0).pop();`, errPop, 0)},
		},
		{
			FileName: "case.js",
			Code:     `array.filter(x => x > 0).pop();`,
			Options:  []any{},
			Output:   []string{`array.findLast(x => x > 0);`},
			Errors:   []rule_tester.InvalidTestCaseError{makeError(`array.filter(x => x > 0).pop();`, errPop, 0)},
		},
		{
			FileName: "case.js",
			Code:     `array.filter(x => x > 0).pop();`,
			Options:  []any{map[string]any{"checkFromLast": true}},
			Output:   []string{`array.findLast(x => x > 0);`},
			Errors:   []rule_tester.InvalidTestCaseError{makeError(`array.filter(x => x > 0).pop();`, errPop, 0)},
		},
		{
			FileName: "case.js",
			Code:     `array.filter(x => x > 0).at(0);`,
			Options:  []any{map[string]any{"checkFromLast": false}},
			Output:   []string{`array.find(x => x > 0);`},
			Errors:   []rule_tester.InvalidTestCaseError{makeError(`array.filter(x => x > 0).at(0);`, errAtZero, 0)},
		},
		{
			FileName: "case.js",
			Code:     `array.filter(x => x > 0).shift();`,
			Options:  []any{map[string]any{"checkFromLast": false}},
			Output:   []string{`array.find(x => x > 0);`},
			Errors:   []rule_tester.InvalidTestCaseError{makeError(`array.filter(x => x > 0).shift();`, errShift, 0)},
		},
	}

	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &prefer_array_find.PreferArrayFindRule, valid, invalid)
}

func TestPreferArrayFindSchema(t *testing.T) {
	validOptions := [][]any{
		{},
		{map[string]any{}},
		{map[string]any{"checkFromLast": true}},
		{map[string]any{"checkFromLast": false}},
	}
	for _, opts := range validOptions {
		if err := ruleschema.Validate(prefer_array_find.PreferArrayFindRule.Schema, opts); err != nil {
			t.Errorf("expected valid options %#v, got error: %v", opts, err)
		}
	}

	invalidOptions := [][]any{
		{map[string]any{"unknown": true}},
		{map[string]any{"checkFromLast": "false"}},
		{"invalid"},
		{map[string]any{}, map[string]any{}},
	}
	for _, opts := range invalidOptions {
		if err := ruleschema.Validate(prefer_array_find.PreferArrayFindRule.Schema, opts); err == nil {
			t.Errorf("expected invalid options %#v to fail validation", opts)
		}
	}
}

func TestPreferArrayFindCrossFileScriptVar(t *testing.T) {
	run := func(t *testing.T, withGlobals bool) []rule.RuleDiagnostic {
		t.Helper()
		root := fixtures.GetRootDir()
		appFile := tspath.ResolvePath(root.Dir, "app.ts")
		tsconfigFile := tspath.ResolvePath(root.Dir, "tsconfig-cross-file.json")
		overlay := map[string]string{
			appFile: `var items = [1, 2].filter(x => x > 0); console.log(items[0]);`,
		}
		if withGlobals {
			globalsFile := tspath.ResolvePath(root.Dir, "globals.d.ts")
			overlay[globalsFile] = `declare var items: number[];`
			overlay[tsconfigFile] = `{"compilerOptions":{"target":"esnext","lib":["esnext"]},"files":["globals.d.ts","app.ts"]}`
		} else {
			overlay[tsconfigFile] = `{"compilerOptions":{"target":"esnext","lib":["esnext"]},"files":["app.ts"]}`
		}
		fs := hostfs.NewOverlayVFS(root.FS, overlay)
		rawProg, err := hostfs.CreateProgram(true, fs, root.Dir, "tsconfig-cross-file.json", hostfs.CreateCompilerHost(root.Dir, fs))
		if err != nil {
			t.Fatal(err)
		}
		prog := program.NewFromCompiler(rawProg)
		if prog.GetSourceFile(appFile) == nil {
			t.Fatalf("expected app.ts in program")
		}
		var diagnostics []rule.RuleDiagnostic
		engine.LintSingleFile(engine.LintSingleFileOptions{
			Program:     prog,
			File:        appFile,
			HasTypeInfo: true,
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name:     prefer_array_find.PreferArrayFindRule.Name,
					Severity: rule.SeverityError,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						return prefer_array_find.PreferArrayFindRule.Run(ctx, nil)
					},
				}}
			},
			Consumer: rule.DiagnosticConsumer{
				Demand: rule.EditDemandAll,
				Report: func(d rule.RuleDiagnostic) {
					diagnostics = append(diagnostics, d)
				},
			},
		})
		return diagnostics
	}

	if got := run(t, true); len(got) != 0 {
		t.Fatalf("expected cross-file merged script var to be skipped, got %d diagnostics: %+v", len(got), got)
	}
	if got := run(t, false); len(got) != 1 {
		t.Fatalf("expected single-file script var without merge to report 1 diagnostic, got %d: %+v", len(got), got)
	}
}

func TestPreferArrayFindSourceOnlyBehavior(t *testing.T) {
	tests := []struct {
		name           string
		ext            string
		code           string
		wantCount      int
		wantAutofix    bool
		wantSuggestion bool
	}{
		{
			name:           "inline-getter-tagged-template",
			code:           "let calls = 0; function track() { calls++; return true; } [1, 2].filter(x => ({ get ok() { return track`${x}`; } }).ok)[0];",
			wantCount:      1,
			wantSuggestion: true,
		},
		{
			name:           "inline-getter-mutation",
			code:           "let calls = 0; [1, 2].filter(x => ({ get ok() { calls++; return true; } }).ok)[0];",
			wantCount:      1,
			wantSuggestion: true,
		},
		{
			name:           "outer-object-literal-getter-access",
			code:           "let calls = 0; const box = { get ok() { calls++; return true; } }; [1, 2].filter(x => box.ok)[0];",
			wantCount:      1,
			wantSuggestion: true,
		},
		{
			name:           "outer-object-literal-getter-destructuring",
			code:           "let calls = 0; const box = { get ok() { calls++; return true; } }; [1, 2].filter(x => { const { ok } = box; return ok; })[0];",
			wantCount:      1,
			wantSuggestion: true,
		},
		{
			name:           "duplicate-data-overwritten-by-getter",
			code:           "let calls = 0; const box = { ok: false, get ok() { calls++; return true; } }; [1, 2].filter(x => box.ok)[0];",
			wantCount:      1,
			wantSuggestion: true,
		},
		{
			name:           "computed-const-getter-key",
			code:           "const key = 'ok'; let calls = 0; const box = { get [key]() { calls++; return true; } }; [1, 2].filter(x => box.ok)[0];",
			wantCount:      1,
			wantSuggestion: true,
		},
		{
			name:           "chained-alias-object-getter",
			code:           "let calls = 0; const raw = { get ok() { calls++; return true; } }; const box = raw; [1, 2].filter(x => box.ok)[0];",
			wantCount:      1,
			wantSuggestion: true,
		},
		{
			name:        "getter-overwritten-by-data-prop",
			code:        "const box = { get ok() { return true; }, ok: true }; [1, 2].filter(x => box.ok)[0];",
			wantCount:   1,
			wantAutofix: true,
		},
		{
			name:        "setter-overwritten-by-data-prop",
			code:        "const box = { set ok(v) {}, ok: true }; [1, 2].filter(x => box.ok)[0];",
			wantCount:   1,
			wantAutofix: true,
		},
		{
			name:           "implicit-conversion-hook-value-of-tag",
			code:           "let calls = 0; function track() { calls++; return 1; } [1, 2].filter(x => +{ valueOf() { return track`${x}`; } })[0];",
			wantCount:      1,
			wantSuggestion: true,
		},
		{
			name:           "implicit-conversion-hook-param-default",
			code:           "let calls = 0; function track() { calls++; return 1; } [1, 2].filter(x => +{ valueOf(v = track`${x}`) { return v; } })[0];",
			wantCount:      1,
			wantSuggestion: true,
		},
		{
			name:           "implicit-conversion-hook-symbol-alias",
			code:           "const key = Symbol.toPrimitive; let count = 0; function track() { count++; return 1; } [1, 2].filter(x => +{ [key]() { return track`${x}`; } })[0];",
			wantCount:      1,
			wantSuggestion: true,
		},
		{
			name:        "pure-nested-arrow-control",
			code:        "[1, 2].filter(x => { const f = () => x + 1; return x > 0; })[0];",
			wantCount:   1,
			wantAutofix: true,
		},
		{
			name:      "fallback-custom-collection-skipped",
			code:      "class Rows { filter(fn) { return [1, 2].filter(fn); } } function first(enabled) { const rows = enabled ? new Rows() : null; return (rows ?? new Rows()).filter(x => x > 0)[0]; }",
			wantCount: 0,
		},
		{
			name:      "aliased-new-list-sparse-skipped",
			code:      "const List = Array; new List(3).filter(x => x.active)[0];",
			wantCount: 0,
		},
		{
			name:           "source-only-new-array-spread-dims",
			code:           "const dims = [3]; new Array(...dims).filter(x => x.active)[0];",
			wantCount:      1,
			wantSuggestion: true,
		},
		{
			name:           "source-only-global-this-bracket-array-call",
			code:           `const List = globalThis["Array"]; List(3).filter(x => x.active)[0];`,
			wantCount:      1,
			wantSuggestion: true,
		},
		{
			name:           "source-only-global-this-destructured-array-call",
			code:           `const { Array: List } = globalThis; List(3).filter(x => x.active)[0];`,
			wantCount:      1,
			wantSuggestion: true,
		},
		{
			name:        "aliased-array-constructor-logical-and-reported",
			code:        "const List = Array; function run(config) { const xs = config && new List(1, 2); return xs?.filter(x => x > 0)[0]; }",
			wantCount:   1,
			wantAutofix: true,
		},
		{
			name:        "array-subclass-logical-and-reported",
			code:        "class Items extends Array {} function first(options) { const values = options && new Items(1, 2); return values?.filter(x => x > 0)[0]; }",
			wantCount:   1,
			wantAutofix: true,
		},
		{
			name:      "hoisted-function-reading-var-skipped",
			code:      "function run() { const result = read(); var items = [1, 2].filter(x => x > 0); function read() { return items[0]; } return result; }",
			wantCount: 0,
		},
		{
			name:      "unbraced-if-var-skipped",
			code:      "function run(ok) { if (ok) var items = [1, 2].filter(x => x > 0); else return items[0]; }",
			wantCount: 0,
		},
		{
			name:           "ts-source-only-as-any-suggestion",
			ext:            ".ts",
			code:           `class Rows { filter(fn: (n: number) => boolean) { return [1, 2].filter(fn); } } function load(): unknown { return new Rows(); } /** @type {{ filter: Function }} */ const rows = load() as any; const first = rows.filter((n: number) => n > 0)[0];`,
			wantCount:      1,
			wantSuggestion: true,
		},
		{
			name:           "ts-source-only-named-loader-any-suggestion",
			ext:            ".ts",
			code:           `class Rows { filter(fn: (n: number) => boolean) { return [1, 2].filter(fn); } } function load(): unknown { return new Rows(); } type Loader<T> = () => T; /** @type {() => { filter: Function }} */ const rows = load as Loader<any>; const first = rows().filter((n: number) => n > 0)[0];`,
			wantCount:      1,
			wantSuggestion: true,
		},
		{
			name:           "ts-source-only-generic-default-any-suggestion",
			ext:            ".ts",
			code:           `class Rows { filter(fn: (n: number) => boolean) { return [1, 2].filter(fn); } } function load(): unknown { return new Rows(); } type Loader = <T = any>() => T; /** @type {() => { filter: Function }} */ const rows = load as Loader; const first = rows().filter((n: number) => n > 0)[0];`,
			wantCount:      1,
			wantSuggestion: true,
		},
		{
			name:           "ts-source-only-generic-call-arg-any-suggestion",
			ext:            ".ts",
			code:           `class Rows { filter(fn: (n: number) => boolean) { return [1, 2].filter(fn); } } function load(): unknown { return new Rows(); } type Loader = <T>() => T; /** @type {() => { filter: Function }} */ const rows = load as Loader; const first = rows<any>().filter((n: number) => n > 0)[0];`,
			wantCount:      1,
			wantSuggestion: true,
		},
		{
			name:           "ts-source-only-interface-loader-any-suggestion",
			ext:            ".ts",
			code:           `class Rows { filter(fn: (n: number) => boolean) { return [1, 2].filter(fn); } } function load(): unknown { return new Rows(); } interface Loader<T> { (): T } /** @type {() => { filter: Function }} */ const rows = load as Loader<any>; const first = rows().filter((n: number) => n > 0)[0];`,
			wantCount:      1,
			wantSuggestion: true,
		},
		{
			name:           "ts-source-only-interface-default-any-suggestion",
			ext:            ".ts",
			code:           `class Rows { filter(fn: (n: number) => boolean) { return [1, 2].filter(fn); } } function load(): unknown { return new Rows(); } interface Loader<T = any> { (): T } /** @type {() => { filter: Function }} */ const rows = load as Loader; const first = rows().filter((n: number) => n > 0)[0];`,
			wantCount:      1,
			wantSuggestion: true,
		},
		{
			name:           "ts-source-only-interface-extends-any-suggestion",
			ext:            ".ts",
			code:           `class Rows { filter(fn: (n: number) => boolean) { return [1, 2].filter(fn); } } function load(): unknown { return new Rows(); } interface Loader<T> { (): T } interface Sub extends Loader<any> {} /** @type {() => { filter: Function }} */ const rows = load as Sub; const first = rows().filter((n: number) => n > 0)[0];`,
			wantCount:      1,
			wantSuggestion: true,
		},
		{
			name:           "ts-source-only-qualified-alias-suggestion",
			ext:            ".ts",
			code:           `namespace NS { export type Loader = () => any; } class Rows { filter(fn: (n: number) => boolean) { return [1, 2].filter(fn); } } function load(): unknown { return new Rows(); } /** @type {() => { filter: Function }} */ const rows = load as NS.Loader; const first = rows().filter((n: number) => n > 0)[0];`,
			wantCount:      1,
			wantSuggestion: true,
		},
		{
			name:           "ts-source-only-indexed-access-suggestion",
			ext:            ".ts",
			code:           `interface Source { load: () => any } class Rows { filter(fn: (n: number) => boolean) { return [1, 2].filter(fn); } } function load(): unknown { return new Rows(); } /** @type {() => { filter: Function }} */ const rows = load as Source["load"]; const first = rows().filter((n: number) => n > 0)[0];`,
			wantCount:      1,
			wantSuggestion: true,
		},
		{
			name:           "ts-source-only-inferred-generic-arg-no-panic",
			ext:            ".ts",
			code:           `const pick = ((x: unknown) => x) as <T>(x: T) => T; const first = pick([1, 2]).filter(n => n > 0)[0];`,
			wantCount:      1,
			wantSuggestion: true,
		},
		{
			name:           "ts-source-only-generic-array-default-with-arg-suggestion",
			ext:            ".ts",
			code:           `class Rows { filter(fn: (n: number) => boolean) { return [1, 2].filter(fn); } } function identity<T>(x: T) { return x; } /** @type {(x: Rows) => { filter: Function }} */ const pick = identity as <T = number[]>(x: T) => T; const first = pick(new Rows()).filter(n => n > 0)[0];`,
			wantCount:      1,
			wantSuggestion: true,
		},
		{
			name:           "ts-source-only-unresolved-inherited-overload-suggestion",
			ext:            ".ts",
			code:           `class Rows { filter(fn: (n: number) => boolean) { return [1, 2].filter(fn); } } namespace Sources { export interface Base { (key: "rows"): Rows } } interface Loader extends Sources.Base { (key: "array"): number[] } function load(key: "array" | "rows") { return key === "array" ? [1, 2] : new Rows(); } /** @type {(key: "rows") => { filter: Function }} */ const pick = load as Loader; const first = pick("rows").filter(n => n > 0)[0];`,
			wantCount:      1,
			wantSuggestion: true,
		},
		{
			name:           "ts-source-only-interface-loader-array-suggestion",
			ext:            ".ts",
			code:           `function load(): unknown { return [1, 2]; } interface Loader<T> { (): T } const rows = load as Loader<number[]>; const first = rows().filter((n: number) => n > 0)[0];`,
			wantCount:      1,
			wantSuggestion: true,
		},
		{
			name:        "ts-source-only-ordinary-array-autofix",
			ext:         ".ts",
			code:        `const rows = [1, 2] as number[]; const first = rows.filter((n: number) => n > 0)[0];`,
			wantCount:   1,
			wantAutofix: true,
		},
	}

	root := fixtures.GetRootDir()
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ext := tc.ext
			if ext == "" {
				ext = ".js"
			}
			file := tspath.ResolvePath(root.Dir, tc.name+ext)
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
						Name:     prefer_array_find.PreferArrayFindRule.Name,
						Severity: rule.SeverityError,
						Run: func(ctx rule.RuleContext) rule.RuleListeners {
							return prefer_array_find.PreferArrayFindRule.Run(ctx, nil)
						},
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
			if tc.wantCount == 0 {
				return
			}
			d := diagnostics[0]
			hasFix := d.FixesPtr != nil && len(*d.FixesPtr) > 0
			hasSuggestion := d.Suggestions != nil && len(*d.Suggestions) > 0
			if hasFix != tc.wantAutofix || hasSuggestion != tc.wantSuggestion {
				t.Fatalf("got hasFix=%v hasSuggestion=%v, want hasFix=%v hasSuggestion=%v", hasFix, hasSuggestion, tc.wantAutofix, tc.wantSuggestion)
			}
		})
	}
}

func TestPreferArrayFindPreES2023Lib(t *testing.T) {
	root := fixtures.GetRootDir()
	appFile := tspath.ResolvePath(root.Dir, "es2022.ts")
	tsconfigFile := tspath.ResolvePath(root.Dir, "tsconfig-es2022.json")
	fs := hostfs.NewOverlayVFS(root.FS, map[string]string{
		appFile:      "declare const xs: number[];\nconst first = xs.filter(x => x > 0)[0];\nconst last = xs.filter(x => x > 0).pop();\n",
		tsconfigFile: `{"compilerOptions":{"target":"es2022","lib":["es2022"]},"files":["es2022.ts"]}`,
	})
	rawProg, err := hostfs.CreateProgram(true, fs, root.Dir, "tsconfig-es2022.json", hostfs.CreateCompilerHost(root.Dir, fs))
	if err != nil {
		t.Fatal(err)
	}
	var diagnostics []rule.RuleDiagnostic
	engine.LintSingleFile(engine.LintSingleFileOptions{
		Program:     program.NewFromCompiler(rawProg),
		File:        appFile,
		HasTypeInfo: true,
		GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
			return []rule.ConfiguredRule{{
				Name:     prefer_array_find.PreferArrayFindRule.Name,
				Severity: rule.SeverityError,
				Run: func(ctx rule.RuleContext) rule.RuleListeners {
					return prefer_array_find.PreferArrayFindRule.Run(ctx, nil)
				},
			}}
		},
		Consumer: rule.DiagnosticConsumer{
			Demand: rule.EditDemandAll,
			Report: func(d rule.RuleDiagnostic) {
				diagnostics = append(diagnostics, d)
			},
		},
	})
	if len(diagnostics) != 2 {
		t.Fatalf("got %d diagnostics, want 2: %+v", len(diagnostics), diagnostics)
	}
	// `.filter()[0]` -> `.find()` exists in es2022 and autofixes.
	if diagnostics[0].FixesPtr == nil || len(*diagnostics[0].FixesPtr) == 0 || diagnostics[0].Suggestions != nil {
		t.Fatalf("expected es2022 .find() to autofix, got fixes=%+v suggestions=%+v", diagnostics[0].FixesPtr, diagnostics[0].Suggestions)
	}
	// `.filter().pop()` -> `.findLast()` is missing in es2022 and downgrades to suggestion.
	if diagnostics[1].FixesPtr != nil || diagnostics[1].Suggestions == nil || len(*diagnostics[1].Suggestions) == 0 {
		t.Fatalf("expected es2022 .findLast() to downgrade to suggestion, got fixes=%+v suggestions=%+v", diagnostics[1].FixesPtr, diagnostics[1].Suggestions)
	}
}

func TestPreferArrayFindEditDemand(t *testing.T) {
	const code = "const a = values.filter(x => x > 0)[0];\n" +
		"const b = values.filter(predicate)[0];\n" +
		"const c = values.filter(x => x > 0) /* keep */ [0];\n" +
		"const items = values.filter(x => x > 0); console.log(items[0]);\n" +
		"const [d = fallback] = values.filter(x => x > 0);\n" +
		"const e = values.filter(x => x > 0).pop();\n" +
		"const f = values.filter(predicate).at(-1);\n" +
		"const g = values.filter(predicate).slice(-1)[0];\n"

	wantFixes := map[int]bool{0: true, 3: true, 5: true}
	wantSuggestions := map[int]string{1: "find", 6: "findLast", 7: "findLast"}

	t.Run("typed", func(t *testing.T) {
		tsProgram, sf, err := rule_tester.NewProgramHelper(fixtures.GetRootDir()).CreateTestProgram(code, "edit-demand.ts", "tsconfig.json")
		if err != nil {
			t.Fatal(err)
		}
		assertEditDemand(t, program.NewFromCompiler(tsProgram), sf.FileName().AsString(), 8, wantFixes, wantSuggestions)
	})

	t.Run("source-only", func(t *testing.T) {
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
		assertEditDemand(t, prog, file, 8, wantFixes, wantSuggestions)
	})
}

func assertEditDemand(t *testing.T, prog *program.Program, file string, wantCount int, fixIndices map[int]bool, suggestionMethods map[int]string) {
	t.Helper()
	target := prefer_array_find.PreferArrayFindRule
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
			expectedMethod, hasSuggestion := suggestionMethods[i]
			wantSuggestion := hasSuggestion && demand&rule.EditDemandSuggestion != 0
			if (d.Suggestions != nil && len(*d.Suggestions) > 0) != wantSuggestion || (wantSuggestion && !reflect.DeepEqual(d.Suggestions, all[i].Suggestions)) {
				t.Errorf("demand %d: unexpected suggestions for diagnostic %d: %+v", demand, i, d.Suggestions)
			}
			if wantSuggestion {
				sug := (*d.Suggestions)[0]
				wantDesc := "Use `." + expectedMethod + "(…)`."
				if sug.Message.Id != suggestionID || sug.Message.Description != wantDesc || sug.Message.Data["method"] != expectedMethod {
					t.Errorf("demand %d: unexpected suggestion metadata for diagnostic %d: %+v", demand, i, sug.Message)
				}
			}
		}
	}
}
