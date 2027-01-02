package prefer_array_slice_test

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/web-infra-dev/rslint/internal/linter/engine"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/rules/prefer_array_slice"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
)

func TestPreferArraySliceExtras(t *testing.T) {
	valid := []rule_tester.ValidTestCase{
		// Zero-argument and spread-argument calls.
		{FileName: "case.js", Code: `array.splice()[0]`},
		{FileName: "case.js", Code: `array.splice().at(0)`},
		{FileName: "case.js", Code: `array.splice(...args)[0]`},
		{FileName: "case.js", Code: `array.splice(index).at(...args)`},

		// Optional chaining on the indexed access or `.at()` call.
		{FileName: "case.js", Code: `array.splice(index)?.[0]`},
		{FileName: "case.js", Code: `array.splice(index)?.at(0)`},
		{FileName: "case.js", Code: `array.splice(index).at?.(0)`},

		// Parenthesized optional chains terminate the chain (ESTree ChainExpression boundary).
		{FileName: "case.js", Code: `(foo?.bar.splice(index))[0]`},
		{FileName: "case.js", Code: `(foo?.bar.splice(index)).at(0)`},
		{FileName: "case.js", Code: `(foo?.bar.splice(index).at)(0)`},
		{FileName: "case.js", Code: `(foo?.bar.splice)(index)[0]`},
		{FileName: "case.js", Code: `(array?.splice)(index)[0]`},

		// Left-hand-side / write / delete targets beyond simple `=` and `delete`.
		{FileName: "case.js", Code: `array.splice(index)[0] += 1`},
		{FileName: "case.js", Code: `++array.splice(index)[0]`},
		{FileName: "case.js", Code: `array.splice(index)[0]--`},
		{FileName: "case.js", Code: `[array.splice(index)[0]] = values`},
		{FileName: "case.js", Code: `[array.splice(index)[0] = 1] = values`},
		{FileName: "case.js", Code: `[...array.splice(index)[0]] = values`},
		{FileName: "case.js", Code: `({a: array.splice(index)[0]} = obj)`},
		{FileName: "case.js", Code: `({a: array.splice(index)[0] = 1} = obj)`},
		{FileName: "case.js", Code: `({...array.splice(index)[0]} = obj)`},
		{FileName: "case.js", Code: `for (array.splice(index)[0] of items) {}`},
		{FileName: "case.js", Code: `for (array.splice(index)[0] in obj) {}`},
		{FileName: "case.js", Code: `foo?.bar.splice(index)[0] = value`},
		{FileName: "case.js", Code: `delete foo?.bar.splice(index)[0]`},
		{FileName: "case.js", Code: `/** @type {any} */ (array.splice(index)[0]) = value`},
		{FileName: "file.ts", Code: `(array.splice(index)[0] as any) = value`},
		{FileName: "file.ts", Code: `array.splice(index)[0]! = value`},
		{FileName: "file.ts", Code: `delete (array.splice(index)[0] as any)`},
		{FileName: "file.ts", Code: `[(array.splice(index)[0] as any)] = values`},

		// TypeScript expression wrappers between `.splice()` and `[0]` / `.at(0)`.
		{FileName: "file.ts", Code: `(array.splice(index) as string[])[0]`},
		{FileName: "file.ts", Code: `array.splice(index)![0]`},
		{FileName: "file.ts", Code: `(array.splice(index) satisfies string[])[0]`},
		{FileName: "file.ts", Code: `(array.splice(index) as string[]).at(0)`},
		{FileName: "file.ts", Code: `(array.splice as any)(index)[0]`},

		// Call used as the computed index rather than the indexed object, or `.at` passed as an argument.
		{FileName: "case.js", Code: `other[array.splice(index)]`},
		{FileName: "case.js", Code: `consume(array.splice(index).at)`},
		{FileName: "case.js", Code: `new (array.splice(index).at)(0)`},

		// Private `#splice` method is not `Array#splice`.
		{FileName: "case.js", Code: `class List { #splice(index) { return []; } run(i) { return this.#splice(i)[0]; } }`},

		// Direct literal / non-array expression receivers.
		{FileName: "case.js", Code: `'abc'.splice(0)[0]`},
		{FileName: "case.js", Code: "`abc`.splice(0)[0]"},
		{FileName: "case.js", Code: `(123).splice(0)[0]`},
		{FileName: "case.js", Code: `null.splice(0)[0]`},
		{FileName: "case.js", Code: `(() => {}).splice(0)[0]`},
		{FileName: "case.js", Code: `(class {}).splice(0)[0]`},

		// Typed arrays, nullable/mixed unions (including `any | Custom` / cyclic `Loop | Custom`), and non-array receivers.
		{FileName: "case.js", Code: `new Uint8Array().splice(0)[0]`},
		{FileName: "file.ts", Code: `declare const bytes: Uint8Array; bytes.splice(0)[0]`},
		{FileName: "file.ts", Code: `declare const maybe: string[] | null; maybe.splice(0)[0]`},
		{FileName: "file.ts", Code: `declare const maybe: string[] | undefined; maybe.splice(0)[0]`},
		{FileName: "file.ts", Code: `type Loop = Loop; interface Custom { splice(index: number): string[]; } declare const value: Loop | Custom; value.splice(0)[0]`},
		{FileName: "file.ts", Code: `interface Custom { splice(index: number): string[]; } declare const value: any | Custom; value.splice(0)[0]`},
		{FileName: "file.ts", Code: `class ArraySubclass extends Array<number> { static splice(i: number): number[] { return []; } } ArraySubclass.splice(0)[0]`},
		{FileName: "case.js", Code: `class Custom { splice() { return []; } } const Array = Custom; new Array().splice(0)[0]`},
		{FileName: "case.js", Code: `const Base = Base; class Sub extends Base {} new Sub().splice(0)[0]`},
		{FileName: "file.ts", Code: `const Base = Base; class Sub extends Base {} declare const sub: Sub; sub.splice(0)[0]`},
		{FileName: "file.ts", Code: `interface Cyclic extends Cyclic {} class Cyclic {} new Cyclic().splice(0)[0]`},

		// Assertions and factory bindings whose target type is a non-array (resolved via TypeChecker).
		{FileName: "file.ts", Code: `type Resolved = Awaited<Promise<Set<string>>>; declare const arr: string[]; (arr as Resolved).splice(0)[0]`},
		{FileName: "file.ts", Code: `interface Custom { splice(index: number): string[]; } const getValue = ((): string[] => []) as () => Custom; getValue().splice(0)[0]`},
		{FileName: "file.ts", Code: `interface Custom { splice(index: number): string[]; } type Getter = () => string[] | Custom; const getValue: Getter = (): string[] => []; getValue().splice(0)[0]`},

		// `this` / `super` class & object syntax variants (including headers, decorators, parameter decorators, and computed keys).
		{FileName: "case.js", Code: `const object = { splice() { return []; }, get first() { return this.splice(0)[0]; } }`},
		{FileName: "case.js", Code: `const object = { splice() { return []; }, method: function() { return this.splice(0)[0]; } }`},
		{FileName: "case.js", Code: `const object = { splice() { return []; }, method: (function() { return this.splice(0)[0]; }) }`},
		{FileName: "case.js", Code: `const object = { splice() { return []; }, method() { return (() => this.splice(0)[0])(); } }`},
		{FileName: "case.js", Code: `class Custom { splice() { return []; } first = this.splice(0)[0]; }`},
		{FileName: "case.js", Code: `class Custom { splice() { return []; } first = () => this.splice(0)[0]; }`},
		{FileName: "case.js", Code: `class Custom { splice() { return []; } [key] = this.splice(0)[0]; }`},
		{FileName: "case.js", Code: `class Custom { splice() { return []; } constructor() { this.splice(0)[0]; } }`},
		{FileName: "case.js", Code: `class ArraySubclass extends Array { static first = this.splice(0)[0]; }`},
		{FileName: "case.js", Code: `class ArraySubclass extends Array { static { this.splice(0)[0]; } }`},
		{FileName: "file.ts", Code: `class Custom { splice() { return []; } accessor first = this.splice(0)[0]; }`},
		{FileName: "file.ts", Code: `class ArraySubclass extends Array<number> { static accessor first = this.splice(0)[0]; }`},
		{FileName: "file.ts", Code: `interface Custom { splice(i: number): string[]; } class ArraySubclass extends Array<string> { method(this: Custom) { return this.splice(0)[0]; } }`},
		{FileName: "file.ts", Code: `class Custom { splice() { return []; } method(this: this) { return this.splice(0)[0]; } }`},
		{FileName: "case.js", Code: `class Custom { splice() { return []; } } class Sub extends Custom { method() { return super.splice(0)[0]; } }`},
		{FileName: "case.js", Code: `class ArraySubclass extends Array { static method() { return super.splice(0)[0]; } }`},
		{FileName: "case.js", Code: `class ArraySubclass extends Array { static { super.splice(0)[0]; } }`},
		{FileName: "case.js", Code: `class ArraySubclass extends Array { static first = super.splice(0)[0]; }`},
		{FileName: "case.js", Code: `class Custom { splice() { return []; } method() { return class Inner extends Array { [this.splice(0)[0]]() {} }; } }`},
		{FileName: "case.js", Code: `class Custom { splice() { return []; } method() { return class Inner extends (this.splice(0)[0]) {}; } }`},
		{FileName: "file.ts", Code: `declare function dec(x: unknown): any; class Custom { splice() { return []; } method() { @dec(this.splice(0)[0]) class Inner extends Array<number> {} return Inner; } }`},
		{FileName: "file.ts", Code: `declare function dec(x: unknown): any; class Custom { splice() { return []; } method() { class Inner extends Array<number> { @dec(this.splice(0)[0]) run() {} } return Inner; } }`},
		{FileName: "file.ts", Code: `declare function dec(x: unknown): any; class Custom { splice() { return []; } method() { class Inner extends Array<number> { run(@dec(this.splice(0)[0]) x: number) {} } return Inner; } }`},

		// Logical, assignment, and JSDoc receivers.
		{FileName: "case.js", Code: `const custom = { splice() { return []; } }; (cond ? array : custom).splice(0)[0]`},
		{FileName: "case.js", Code: `const custom = { splice() { return []; } }; (array || custom).splice(0)[0]`},
		{FileName: "case.js", Code: `(false ?? [1, 2]).splice(0)[0]`},
		{FileName: "case.js", Code: `(0 ?? [1, 2]).splice(0)[0]`},
		{FileName: "case.js", Code: `("" ?? [1, 2]).splice(0)[0]`},
		{FileName: "case.js", Code: `(true || [1, 2]).splice(0)[0]`},
		{FileName: "case.js", Code: `(1 || [1, 2]).splice(0)[0]`},
		{FileName: "file.ts", Code: `declare const str: string; (str || [1, 2]).splice(0)[0]`},
		{FileName: "file.ts", Code: `declare const num: number; (num ?? [1, 2]).splice(0)[0]`},
		{FileName: "file.ts", Code: `declare const numOrNull: number | null; (numOrNull ?? [1, 2]).splice(0)[0]`},
		{FileName: "file.ts", Code: `declare const arrOrBool: number[] | boolean; (arrOrBool || [1, 2]).splice(0)[0]`},
		{FileName: "file.ts", Code: `declare const arr: number[] | null; (arr ?? null).splice(0)[0]`},
		{FileName: "case.js", Code: `function first(flag, backup) { const items = flag ? [1] : null; return (items ?? backup).splice(0)[0]; }`},
		{FileName: "case.js", Code: `function first(flag, backup) { const items = flag ? [1] : false; return (items || backup).splice(0)[0]; }`},
		{FileName: "case.js", Code: `function first(flag, backup) { const items = flag ? null : backup; return (items ?? [1, 2]).splice(0)[0]; }`},
		{FileName: "case.js", Code: `function first(backup) { return ((null ?? backup) ?? [1, 2]).splice(0)[0]; }`},
		{FileName: "case.js", Code: `function first(backup) { return ((null ?? backup) || [1, 2]).splice(0)[0]; }`},
		{FileName: "case.js", Code: `function first(backup) { return ((false || backup) || [1, 2]).splice(0)[0]; }`},
		{FileName: "case.js", Code: `(null ?? backup).splice(0)[0]`},
		{FileName: "case.js", Code: `(false || backup).splice(0)[0]`},
		{FileName: "file.ts", Code: `declare const arr: number[] | null; declare const backup: unknown; (arr ?? backup).splice(0)[0]`},
		{FileName: "file.ts", Code: `declare const arr: number[] | null; declare const backup: unknown; ((arr ?? backup) ?? [1, 2]).splice(0)[0]`},
		{FileName: "case.js", Code: `class View { splice() { return []; } } async function run() { await using view = new View(); return view.splice(0)[0]; }`},
		{FileName: "case.js", Code: `let x; (x = { splice() { return []; } }).splice(0)[0]`},
		{FileName: "case.js", Code: `/** @param {Set<string>} value */ function f(value) { return value.splice(0)[0]; }`},
		{FileName: "case.js", Code: `/** @param {string[] | Set<string>} value */ function f(value) { return value.splice(0)[0]; }`},
		{FileName: "case.js", Code: `/** @param {any | Set<string>} value */ function f(value) { return value.splice(0)[0]; }`},
		{FileName: "case.js", Code: `/** @param {Object<string, (i: number) => number[]>} handlers */ function read(handlers) { return handlers.splice(1)[0]; }`},
		{FileName: "case.js", Code: `/** @param {Object.<string, (i: number) => number[]>} handlers */ function read(handlers) { return handlers.splice(1)[0]; }`},
		{FileName: "case.js", Code: `/** @returns {(function(): void) & {splice(i: number): number[]}} */ function createAPI() { return Object.assign(() => {}, {splice: () => [42]}); } createAPI().splice(1)[0];`},
		{FileName: "case.js", Code: `function read(/** @type {(function(): void) & {splice(i: number): number[]}} */ api) { return api.splice(1)[0]; }`},
		{FileName: "case.js", Code: `function read(/** @type {function(): {splice(i: number): number[]}} */ createAPI) { return createAPI().splice(1)[0]; }`},
		{FileName: "case.js", Code: `/** @type {(function(): void) & {splice(i: number): number[]}} */ (api).splice(1)[0];`},
		{FileName: "case.js", Code: `/** @type {Set<string>} */ (value).splice(0)[0]`},
		{FileName: "case.js", Code: "/** @param {function(): {splice: Function, slice: Function}} load */\nfunction read(/** @type {function(): {splice: Function, slice: Function}} */ load) {\n  if (!load) return;\n  return load().splice(1)[0];\n}\nconst values = [1, 2];\nread(() => values);"},
		{FileName: "case.js", Code: "/** @type {() => {splice: Function}} */\nlet create;\ncreate().splice(1)[0];"},
		{FileName: "case.js", Code: "/** @type {String} */ const x = getVal(); x.splice(1)[0];"},
		{FileName: "case.js", Code: "/** @type {Number} */ const x = getVal(); x.splice(1)[0];"},
		{FileName: "case.js", Code: "/** @type {Boolean} */ const x = getVal(); x.splice(1)[0];"},
		{FileName: "case.js", Code: "/** @type {Void} */ const x = getVal(); x.splice(1)[0];"},
		{FileName: "case.js", Code: "/** @type {Null} */ const x = getVal(); x.splice(1)[0];"},
		{FileName: "case.js", Code: "/** @type {Undefined} */ const x = getVal(); x.splice(1)[0];"},
		{FileName: "case.js", Code: "/** @param {...number} x */ function f(x) { return x.splice(1)[0]; }"},
		{FileName: "case.js", Code: "/** @type {Object<string, number> & (() => Set<number>)} */ const make = getVal(); make().splice(1)[0];"},
		{FileName: "case.js", Code: "/**\n * @deprecated use slice\n * @template T\n * @param {T} x\n * @returns {Set<T>}\n */\nfunction toSet(x) { return new Set([x]); }\ntoSet(1).splice(1)[0];"},
		{FileName: "case.js", Code: "export default\n/** @returns {{splice(index: number): number[]}} */\nfunction commands() {\n  return {splice(index = 0) { return [index]; }};\n}\ncommands().splice(1)[0];"},
		{FileName: "case.js", Code: "export\n/** @returns {{splice(index: number): number[]}} */\nfunction commands() {\n  return {splice(index = 0) { return [index]; }};\n}\ncommands().splice(1)[0];"},
		{FileName: "case.js", Code: "export default\n/** @param {Set<number>} items */\nfunction read(items) { return items.splice(1)[0]; }"},
		{FileName: "case.js", Code: "/** @returns {number[]} */\nexport default\n/** @returns {{splice(index: number): number[]}} */\nfunction commands() { return {splice(index = 0) { return [index]; }}; }\ncommands().splice(1)[0];"},
		{FileName: "case.js", Code: "const items = [1, 2];\n/** @type {() => {splice(i: number): number[], slice(i: number): number[]}} */\nconst load = () => items;\nload().splice(1)[0];"},
		{FileName: "case.js", Code: "const items = [1, 2];\n/** @returns {{splice(i: number): number[], slice(i: number): number[]}} */\nfunction load() { return items; }\nload().splice(1)[0];"},
		{FileName: "case.js", Code: "/** @returns {{splice(index: number): number[]}} */\nconst create = /* lazy */ (() => ({ splice(index = 0) { return [index]; } }));\nconst first = create().splice(1)[0];"},
		{FileName: "case.js", Code: "/** @returns {{splice(index: number): number[]}} */\nconst create = /** @satisfies {Function} */ (() => ({ splice(index = 0) { return [index]; } }));\nconst first = create().splice(1)[0];"},
		{FileName: "case.js", Code: "/** @returns {{splice(index: number): number[]}} */\nconst create = () => ({ splice: (index = 0) => [index] });\nconst first = /** @satisfies {Function} */ (create)().splice(1)[0];"},
		{FileName: "case.js", Code: "/** @returns {{splice(index: number): number[]}} */\nconst create = () => ({ splice: (index = 0) => [index] });\nconst first = /** @type {typeof create} */ (create)().splice(1)[0];"},
		{FileName: "case.js", Code: "/** @param {() => {splice(index: number): number[]}} load */\nfunction run(load) { return /** @satisfies {Function} */ (load)().splice(1)[0]; }"},
		{FileName: "case.js", Code: "/** @param {Set<number>} items */\nconst f = /* lazy */ ((items) => items.splice(1)[0]);"},
		{FileName: "case.js", Code: "let read;\n/** @param {{splice(index: number): number[]}} items */\n(read = (items = { splice: (i = 0) => [i] }) => items.splice(1)[0]);\nconst first = read();"},
		{FileName: "case.js", Code: "function makeReader() {\n  return (/** @param {{splice(index: number): number[]}} items */ (items) => items.splice(1)[0]);\n}"},
		{FileName: "case.js", Code: "/** @param {{splice(index: number): number[]}} items */\nexport default (items) => items.splice(1)[0];"},
		{FileName: "file.ts", Code: "export = /** @param {{splice(index: number): number[], slice(index: number): number[]}} items */ (items = [1, 2]) => items.splice(1)[0];"},
		{FileName: "file.ts", Code: "interface View { splice(start: number): number[]; slice(start: number): number[]; }\nconst items = [1, 2];\nconst load: () => View = () => items;\nload().splice(1)[0];"},
		{FileName: "file.ts", Code: "interface View { splice(start: number): number[]; slice(start: number): number[]; }\nfunction run(load?: () => View) { if (load) return load().splice(1)[0]; }"},
		{FileName: "file.ts", Code: `const handlers = {} as Record<string, (i: number) => number[]>; handlers.splice = i => [i]; handlers.splice(1)[0];`},
		{FileName: "file.ts", Code: `const commands = {splice: Array} as Readonly<{splice: ArrayConstructor}>; commands.splice("ok")[0];`},
		{FileName: "file.ts", Code: `const commands = {splice: String} as Readonly<{splice: StringConstructor}>; commands.splice("ok")[0];`},
	}

	invalid := []rule_tester.InvalidTestCase{
		// Transparent parentheses and JS JSDoc cast wrappers around `.splice()` and `.at`.
		invalidCase("case.js", `(array.splice(index))[0]`, `(array.slice(index))[0]`),
		invalidCase("case.js", `(array.splice(index)).at(0)`, `(array.slice(index)).at(0)`),
		invalidCase("case.js", `(array.splice(index).at)(0)`, `(array.slice(index).at)(0)`),
		invalidCase("case.js", `(array.splice)(index)[0]`, `(array.slice)(index)[0]`),
		invalidCase("case.js", `/** @type {string[]} */ (array.splice(index))[0]`, `/** @type {string[]} */ (array.slice(index))[0]`),
		invalidCase("case.js", `/** @satisfies {string[]} */ (array.splice(index))[0]`, `/** @satisfies {string[]} */ (array.slice(index))[0]`),
		invalidCase("case.js", `new (/** @satisfies {any} */ (Array))(4).splice(1)[0]`, `new (/** @satisfies {any} */ (Array))(4).slice(1)[0]`),
		invalidCase("case.js", `new (/** @type {typeof Array} */ (Array))(4).splice(1)[0]`, `new (/** @type {typeof Array} */ (Array))(4).slice(1)[0]`),

		// Non-optional `.splice()` inside an outer optional chain.
		invalidCase("case.js", `foo?.bar.splice(index)[0]`, `foo?.bar.slice(index)[0]`),
		invalidCase("case.js", `foo?.bar.splice(index).at(0)`, `foo?.bar.slice(index).at(0)`),
		invalidCase("case.js", `(foo?.bar).splice(index)[0]`, `(foo?.bar).slice(index)[0]`),

		// Computed non-LHS property reads and RHS of destructuring default.
		invalidCase("case.js", `array.splice(index)["length"]`, `array.slice(index)["length"]`),
		invalidCase("case.js", `array.splice(index)["at"](0)`, `array.slice(index)["at"](0)`),
		invalidCase("case.js", `[x = array.splice(index)[0]] = values`, `[x = array.slice(index)[0]] = values`),
		invalidCase("case.js", `({[array.splice(index)[0]]: x} = obj)`, `({[array.slice(index)[0]]: x} = obj)`),

		// Non-ASCII UTF-16 columns and multiline spans with trivia.
		invalidCase("case.js", `'🦄'; array.splice(0)[0]`, `'🦄'; array.slice(0)[0]`),
		invalidCase("case.js", "array\n  .splice(0)\n  [0]", "array\n  .slice(0)\n  [0]"),
		invalidCase("case.js", "array.\n  /* keep */\n  splice(0).at(0)", "array.\n  /* keep */\n  slice(0).at(0)"),

		// TypeScript call type arguments, non-transparent assertions, asserted factory calls, and generic callbacks.
		invalidCase("file.ts", `array.splice<string>(index)[0]`, `array.slice<string>(index)[0]`),
		invalidCase("file.ts", `type Resolved = Awaited<Promise<string[]>>; declare const raw: string; (raw as Resolved).splice(0)[0]`, `type Resolved = Awaited<Promise<string[]>>; declare const raw: string; (raw as Resolved).slice(0)[0]`),
		invalidCase("file.ts", `declare const raw: string; function f<T>() { return (raw as T).splice(0)[0]; }`, `declare const raw: string; function f<T>() { return (raw as T).slice(0)[0]; }`),
		invalidCase("file.ts", `function getCustom(): Set<string> { return new Set(); } (getCustom as () => string[])().splice(0)[0]`, `function getCustom(): Set<string> { return new Set(); } (getCustom as () => string[])().slice(0)[0]`),
		invalidCase("file.ts", `interface HasSplice { splice(i: number): number[] } const id: <T extends HasSplice>(x: T) => T = x => x; const items = [1, 2]; id(items).splice(1)[0]`, `interface HasSplice { splice(i: number): number[] } const id: <T extends HasSplice>(x: T) => T = x => x; const items = [1, 2]; id(items).slice(1)[0]`),
		invalidCase("file.ts", `interface HasSplice { splice(i: number): number[] } function run(id: <T extends HasSplice>(x: T) => T) { const items = [1, 2]; return id(items).splice(1)[0]; }`, `interface HasSplice { splice(i: number): number[] } function run(id: <T extends HasSplice>(x: T) => T) { const items = [1, 2]; return id(items).slice(1)[0]; }`),
		invalidCase("file.ts", `interface HasSplice { splice(i: number): number[] } const id = <T extends HasSplice>(x: T): T => x; const items = [1, 2]; id(items).splice(1)[0]`, `interface HasSplice { splice(i: number): number[] } const id = <T extends HasSplice>(x: T): T => x; const items = [1, 2]; id(items).slice(1)[0]`),
		invalidCase("case.js", `/** @param {Object} handlers */ function read(handlers) { return handlers.splice(1)[0]; }`, `/** @param {Object} handlers */ function read(handlers) { return handlers.slice(1)[0]; }`),

		// JSDoc parameter merging (inline @type + optional @param), precedence, uniqueness, and unknown/unsupported JSDoc forms.
		invalidCase("case.js",
			"/** @param {function(): {splice: Function, slice: Function}} [load] */\nfunction read(/** @type {function(): {splice: Function, slice: Function}} */ load) {\n  if (!load) return;\n  return load().splice(1)[0];\n}\nconst values = [1, 2];\nread(() => values);",
			"/** @param {function(): {splice: Function, slice: Function}} [load] */\nfunction read(/** @type {function(): {splice: Function, slice: Function}} */ load) {\n  if (!load) return;\n  return load().slice(1)[0];\n}\nconst values = [1, 2];\nread(() => values);",
		),
		invalidCase("case.js",
			"/** @param {function(): {splice: Function, slice: Function}} [load] */\nfunction read(load) {\n  if (!load) return;\n  return load().splice(1)[0];\n}\nconst values = [1, 2];\nread(() => values);",
			"/** @param {function(): {splice: Function, slice: Function}} [load] */\nfunction read(load) {\n  if (!load) return;\n  return load().slice(1)[0];\n}\nconst values = [1, 2];\nread(() => values);",
		),
		invalidCase("case.js",
			"/** @param {function(): {splice: Function}} load */\nfunction read(/** @type {unknown} */ load) { return load().splice(1)[0]; }",
			"/** @param {function(): {splice: Function}} load */\nfunction read(/** @type {unknown} */ load) { return load().slice(1)[0]; }",
		),
		invalidCase("case.js",
			"/** @param {function(): {splice: Function}=} load */\nfunction read(/** @type {function(): {splice: Function}} */ load) { return load().splice(1)[0]; }",
			"/** @param {function(): {splice: Function}=} load */\nfunction read(/** @type {function(): {splice: Function}} */ load) { return load().slice(1)[0]; }",
		),
		invalidCase("case.js",
			"/** @param [load] */\nfunction read(/** @type {function(): {splice: Function}} */ load) { return load().splice(1)[0]; }",
			"/** @param [load] */\nfunction read(/** @type {function(): {splice: Function}} */ load) { return load().slice(1)[0]; }",
		),
		invalidCase("case.js",
			"/** @param [x] */\nfunction read(x) { return x.splice(1)[0]; }",
			"/** @param [x] */\nfunction read(x) { return x.slice(1)[0]; }",
		),
		invalidCase("case.js",
			"/** @param {function(): {splice: Function}} load */\nfunction read(load = async () => ({splice() { return []; }})) { return load().splice(1)[0]; }",
			"/** @param {function(): {splice: Function}} load */\nfunction read(load = async () => ({splice() { return []; }})) { return load().slice(1)[0]; }",
		),
		invalidCase("case.js",
			"/**\n * @param {Set} x\n * @param {Array} x\n */\nfunction f(x) { return x.splice(1)[0]; }",
			"/**\n * @param {Set} x\n * @param {Array} x\n */\nfunction f(x) { return x.slice(1)[0]; }",
		),
		invalidCase("case.js",
			"/**\n * @type {Set}\n * @type {Array}\n */\nconst x = getVal(); x.splice(1)[0];",
			"/**\n * @type {Set}\n * @type {Array}\n */\nconst x = getVal(); x.slice(1)[0];",
		),
		invalidCase("case.js",
			"/**\n * @overload\n * @param {Set} x\n */\nfunction f(x) { return x.splice(1)[0]; }",
			"/**\n * @overload\n * @param {Set} x\n */\nfunction f(x) { return x.slice(1)[0]; }",
		),
		invalidCase("case.js",
			"/** @type {Set} */\nconst a = getVal(), b = getVal(); a.splice(1)[0];",
			"/** @type {Set} */\nconst a = getVal(), b = getVal(); a.slice(1)[0];",
		),
		invalidCase("case.js",
			"/** @type {unknown} */\nconst create = /** @returns {{splice: Function}} */ () => ({splice() { return []; }}); create().splice(1)[0];",
			"/** @type {unknown} */\nconst create = /** @returns {{splice: Function}} */ () => ({splice() { return []; }}); create().slice(1)[0];",
		),
		invalidCase("case.js",
			"/** @returns {{splice: Function}} */\nconst create = externalFactory; create().splice(1)[0];",
			"/** @returns {{splice: Function}} */\nconst create = externalFactory; create().slice(1)[0];",
		),
		invalidCase("case.js",
			"/** @type {{}} */ const x = [1, 2]; x.splice(1)[0];",
			"/** @type {{}} */ const x = [1, 2]; x.slice(1)[0];",
		),
		invalidCase("case.js",
			"/** @type {never} */ const x = getVal(); x.splice(1)[0];",
			"/** @type {never} */ const x = getVal(); x.slice(1)[0];",
		),
		invalidCase("case.js",
			"/** @type {?} */ const x = getVal(); x.splice(1)[0];",
			"/** @type {?} */ const x = getVal(); x.slice(1)[0];",
		),
		invalidCase("case.js",
			"/** @type {readonly Set} */ const x = getVal(); x.splice(1)[0];",
			"/** @type {readonly Set} */ const x = getVal(); x.slice(1)[0];",
		),
		invalidCase("case.js",
			"/** @type {Set} */\n// note\nconst x = getVal(); x.splice(1)[0];",
			"/** @type {Set} */\n// note\nconst x = getVal(); x.slice(1)[0];",
		),
		invalidCase("file.ts",
			"declare function getVal(): unknown;\n/** @type {Set<number>} */\nconst x = getVal() as unknown; x.splice(1)[0];",
			"declare function getVal(): unknown;\n/** @type {Set<number>} */\nconst x = getVal() as unknown; x.slice(1)[0];",
		),
		invalidCase("case.js",
			"const items = [1, 2];\n/** @returns {{splice: Function, slice: Function}} */\nfunction load() { return items; }\nconst get = load;\nget().splice(1)[0];",
			"const items = [1, 2];\n/** @returns {{splice: Function, slice: Function}} */\nfunction load() { return items; }\nconst get = load;\nget().slice(1)[0];",
		),
		invalidCase("case.js",
			"/** @param {function(): {splice: Function}} read[\"callback\"] */\nfunction f(read) { return read().splice(1)[0]; }",
			"/** @param {function(): {splice: Function}} read[\"callback\"] */\nfunction f(read) { return read().slice(1)[0]; }",
		),
		invalidCase("case.js",
			"/** @param {function(): {splice: Function}} read\u0085callback */\nfunction f(read) { return read().splice(1)[0]; }",
			"/** @param {function(): {splice: Function}} read\u0085callback */\nfunction f(read) { return read().slice(1)[0]; }",
		),
		invalidCase("case.js",
			"/** @returns {{splice(index: number): number[]}} */\nexport default\n// note\nfunction commands() { return [1, 2]; }\ncommands().splice(1)[0];",
			"/** @returns {{splice(index: number): number[]}} */\nexport default\n// note\nfunction commands() { return [1, 2]; }\ncommands().slice(1)[0];",
		),
		invalidCase("case.js",
			"const items = [1, 2];\n(/** @returns {{splice: Function, slice: Function}} */ () => items)().splice(1)[0];",
			"const items = [1, 2];\n(/** @returns {{splice: Function, slice: Function}} */ () => items)().slice(1)[0];",
		),
		invalidCase("case.js",
			"const items = [1, 2];\n/** @type {() => {splice(i: number): number[], slice(i: number): number[]}} */\nfunction load() { return items; }\nload().splice(1)[0];",
			"const items = [1, 2];\n/** @type {() => {splice(i: number): number[], slice(i: number): number[]}} */\nfunction load() { return items; }\nload().slice(1)[0];",
		),
		invalidCase("case.js",
			"const items = [1, 2];\nexport default\n/** @type {() => {splice(i: number): number[], slice(i: number): number[]}} */\nfunction load() { return items; }\nload().splice(1)[0];",
			"const items = [1, 2];\nexport default\n/** @type {() => {splice(i: number): number[], slice(i: number): number[]}} */\nfunction load() { return items; }\nload().slice(1)[0];",
		),
		invalidCase("case.js",
			"const items = [1, 2];\nconst load = /** @returns {{splice(index: number): number[], slice(index: number): number[]}} */ (() => items);\nconst first = load().splice(1)[0];",
			"const items = [1, 2];\nconst load = /** @returns {{splice(index: number): number[], slice(index: number): number[]}} */ (() => items);\nconst first = load().slice(1)[0];",
		),
		invalidCase("case.js",
			"const f = /** @param {Set<number>} items */ ((items) => items.splice(1)[0]);",
			"const f = /** @param {Set<number>} items */ ((items) => items.slice(1)[0]);",
		),
		invalidCase("case.js",
			"const values = [1, 2];\nfunction makeReader() {\n  /** @param {{splice(index: number): number[], slice(index: number): number[]}} items */\n  return ((items = values) => items.splice(1)[0]);\n}\nconst first = makeReader()();",
			"const values = [1, 2];\nfunction makeReader() {\n  /** @param {{splice(index: number): number[], slice(index: number): number[]}} items */\n  return ((items = values) => items.slice(1)[0]);\n}\nconst first = makeReader()();",
		),
		invalidCase("file.ts",
			"/** @param {{splice(index: number): number[], slice(index: number): number[]}} items */\nexport = (items = [1, 2]) => items.splice(1)[0];",
			"/** @param {{splice(index: number): number[], slice(index: number): number[]}} items */\nexport = (items = [1, 2]) => items.slice(1)[0];",
		),

		// Declaration-merged `interface` + `class` in both directions.
		invalidCase("file.ts", `interface MergedArray { tag: string } class MergedArray extends Array<number> {} new MergedArray().splice(0)[0]`, `interface MergedArray { tag: string } class MergedArray extends Array<number> {} new MergedArray().slice(0)[0]`),
		invalidCase("file.ts", `interface MergedArray extends Array<number> {} class MergedArray { tag = 'x'; } declare const a: MergedArray; a.splice(0)[0]`, `interface MergedArray extends Array<number> {} class MergedArray { tag = 'x'; } declare const a: MergedArray; a.slice(0)[0]`),
		invalidCase("file.ts", `interface MergedArray extends Array<number> {} class MergedArray { tag = 'x'; } new MergedArray().splice(0)[0]`, `interface MergedArray extends Array<number> {} class MergedArray { tag = 'x'; } new MergedArray().slice(0)[0]`),
		invalidCase("file.ts", `interface MergedArray extends Array<number> {} class MergedArray { method() { return this.splice(0)[0]; } }`, `interface MergedArray extends Array<number> {} class MergedArray { method() { return this.slice(0)[0]; } }`),

		// Explicit `this` parameters, JSDoc `@this` parity, headers/decorators/computed keys, and `super` scoping.
		invalidCase("file.ts", `class Custom { method(this: string[]) { return this.splice(0)[0]; } }`, `class Custom { method(this: string[]) { return this.slice(0)[0]; } }`),
		invalidCase("file.ts", `class Custom { splice() { return []; } method(this: any) { return this.splice(0)[0]; } }`, `class Custom { splice() { return []; } method(this: any) { return this.slice(0)[0]; } }`),
		invalidCase("file.ts", `const object = { method(this: string[]) { return this.splice(0)[0]; } }`, `const object = { method(this: string[]) { return this.slice(0)[0]; } }`),
		invalidCase("case.js", `/** @this {Set<string>} */ function f() { return this.splice(0)[0]; }`, `/** @this {Set<string>} */ function f() { return this.slice(0)[0]; }`),
		invalidCase("case.js", `class ArraySubclass extends Array { first = this.splice(0)[0]; }`, `class ArraySubclass extends Array { first = this.slice(0)[0]; }`),
		invalidCase("case.js", `class ArraySubclass extends Array { method() { return (() => this.splice(0)[0])(); } }`, `class ArraySubclass extends Array { method() { return (() => this.slice(0)[0])(); } }`),
		invalidCase("case.js", `class ArraySubclass extends Array { method() { return super.splice(0)[0]; } }`, `class ArraySubclass extends Array { method() { return super.slice(0)[0]; } }`),
		invalidCase("case.js", `class ArraySubclass extends Array { method() { class Custom { [this.splice(0)[0]]() {} } } }`, `class ArraySubclass extends Array { method() { class Custom { [this.slice(0)[0]]() {} } } }`),
		invalidCase("case.js", `class ArraySubclass extends Array { method() { class Custom extends (this.splice(0)[0]) {} } }`, `class ArraySubclass extends Array { method() { class Custom extends (this.slice(0)[0]) {} } }`),
		invalidCase("file.ts", `declare function dec(x: unknown): any; class ArraySubclass extends Array<number> { method() { class Custom { run(@dec(this.splice(0)[0]) x: number) {} } } }`, `declare function dec(x: unknown): any; class ArraySubclass extends Array<number> { method() { class Custom { run(@dec(this.slice(0)[0]) x: number) {} } } }`),
		invalidCase("file.ts", `declare function dec(x: unknown): any; class ArraySubclass extends Array<number> { method() { class Custom { constructor(@dec(this.splice(0)[0]) x: number) {} } } }`, `declare function dec(x: unknown): any; class ArraySubclass extends Array<number> { method() { class Custom { constructor(@dec(this.slice(0)[0]) x: number) {} } } }`),
		invalidCase("case.js", `class ArraySubclass extends Array { method() { class Inner extends Array { static [super.splice(0)[0]]() {} } } }`, `class ArraySubclass extends Array { method() { class Inner extends Array { static [super.slice(0)[0]]() {} } } }`),
		invalidCase("case.js", `class Custom { method() { const obj = { __proto__: Array.prototype, m() { return super.splice(0)[0]; } }; return obj; } }`, `class Custom { method() { const obj = { __proto__: Array.prototype, m() { return super.slice(0)[0]; } }; return obj; } }`),
		invalidCase("case.js", `class Custom { splice() { return []; } method() { function inner() { return this.splice(0)[0]; } return inner(); } }`, `class Custom { splice() { return []; } method() { function inner() { return this.slice(0)[0]; } return inner(); } }`),
		invalidCase("case.js", `const object = { splice() { return []; }, nested: this.splice(0)[0] }`, `const object = { splice() { return []; }, nested: this.slice(0)[0] }`),

		// Nullish-coalescing and logical-OR receivers with nullish/falsy left operands.
		invalidCase("file.ts", `declare const arr: number[] | null; (arr ?? [1, 2]).splice(0)[0]`, `declare const arr: number[] | null; (arr ?? [1, 2]).slice(0)[0]`),
		invalidCase("file.ts", `declare const arr: number[] | undefined; (arr ?? [1, 2]).splice(0)[0]`, `declare const arr: number[] | undefined; (arr ?? [1, 2]).slice(0)[0]`),
		invalidCase("file.ts", `declare const arr: number[] | false; (arr || [1, 2]).splice(0)[0]`, `declare const arr: number[] | false; (arr || [1, 2]).slice(0)[0]`),
		invalidCase("case.js", `(null ?? [1, 2]).splice(0)[0]`, `(null ?? [1, 2]).slice(0)[0]`),
		invalidCase("case.js", `(undefined ?? [1, 2]).splice(0)[0]`, `(undefined ?? [1, 2]).slice(0)[0]`),
		invalidCase("case.js", `(void 0 ?? [1, 2]).splice(0)[0]`, `(void 0 ?? [1, 2]).slice(0)[0]`),
		invalidCase("case.js", `(false || [1, 2]).splice(0)[0]`, `(false || [1, 2]).slice(0)[0]`),
		invalidCase("case.js", `(0 || [1, 2]).splice(0)[0]`, `(0 || [1, 2]).slice(0)[0]`),
		invalidCase("case.js", `("" || [1, 2]).splice(0)[0]`, `("" || [1, 2]).slice(0)[0]`),
		invalidCase("case.js", `(0n || [1, 2]).splice(0)[0]`, `(0n || [1, 2]).slice(0)[0]`),
		invalidCase("case.js", `(NaN || [1, 2]).splice(0)[0]`, `(NaN || [1, 2]).slice(0)[0]`),

		// Strict source-order diagnostics for chained and nested calls.
		{
			FileName: "case.js",
			Code:     `a.splice(0)[0].splice(1)[0]`,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: messageIDError,
					Message:   errorDescription,
					Line:      1, Column: 3, EndLine: 1, EndColumn: 9,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: messageIDSuggestion,
						Output:    `a.slice(0)[0].splice(1)[0]`,
					}},
				},
				{
					MessageId: messageIDError,
					Message:   errorDescription,
					Line:      1, Column: 16, EndLine: 1, EndColumn: 22,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: messageIDSuggestion,
						Output:    `a.splice(0)[0].slice(1)[0]`,
					}},
				},
			},
		},
		{
			FileName: "case.js",
			Code:     `a.splice(b.splice(0)[0])[0]`,
			Errors: []rule_tester.InvalidTestCaseError{
				{
					MessageId: messageIDError,
					Message:   errorDescription,
					Line:      1, Column: 3, EndLine: 1, EndColumn: 9,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: messageIDSuggestion,
						Output:    `a.slice(b.splice(0)[0])[0]`,
					}},
				},
				{
					MessageId: messageIDError,
					Message:   errorDescription,
					Line:      1, Column: 12, EndLine: 1, EndColumn: 18,
					Suggestions: []rule_tester.InvalidTestCaseSuggestion{{
						MessageId: messageIDSuggestion,
						Output:    `a.splice(b.slice(0)[0])[0]`,
					}},
				},
			},
		},
	}

	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &prefer_array_slice.PreferArraySliceRule, valid, invalid)
}

func TestPreferArraySliceSourceOnlyTS(t *testing.T) {
	// Run all upstream Block 2 syntax-only TS cases plus merged-class and diamond-chain regressions
	// without a TypeChecker to verify the pure annotation/AST path.
	cases := []struct {
		code      string
		wantCount int
	}{
		// Upstream Block 2 valid (9)
		{`array.splice(index, 1 as const)[0]`, 0},
		{`(array as string[])?.splice(index)[0]`, 0},
		{`declare const set: Set<string>; set.splice(index)[0]`, 0},
		{`declare const string: string; string.splice(index)[0]`, 0},
		{`interface Custom { splice(index: number): string[]; } declare const value: Custom; value.splice(index)[0]`, 0},
		{`interface Custom { splice(index: number): string[]; } declare const value: string[] | Custom; value.splice(index)[0]`, 0},
		{`interface Custom { splice(index: number): string[]; } declare const value: string[] | Custom; (value as string[] | Custom).splice(index)[0]`, 0},
		{`interface Custom { splice(index: number): string[]; } function method(this: Custom) { return this.splice(0)[0]; }`, 0},
		{`class Custom { splice(): string[] { return []; } } const Array = Custom; class ArraySubclass extends Array {} declare const array: ArraySubclass; array.splice(0)[0]`, 0},

		// Upstream Block 2 invalid (14)
		{`array.splice(index as number)[0]`, 1},
		{`array.splice(<number>index)[0]`, 1},
		{`array.splice(index!)[0]`, 1},
		{`array.splice(index satisfies number)[0]`, 1},
		{`(array as string[]).splice(index)[0]`, 1},
		{`declare const array: string[]; array.splice(index)[0]`, 1},
		{`type Strings = string[]; declare const array: Strings; array.splice(index)[0]`, 1},
		{`declare const value: unknown; value.splice(index)[0]`, 1},
		{`type Value = Value; declare const value: Value; value.splice(index)[0]`, 1},
		{`const array = array; array.splice(index)[0]`, 1},
		{`function method(this: string[]) { return this.splice(0)[0]; }`, 1},
		{`class ArraySubclass extends Array<number> {} declare const array: ArraySubclass; array.splice(0)[0]`, 1},
		{`const BaseArray = Array; class ArraySubclass extends BaseArray {} declare const array: ArraySubclass; array.splice(0)[0]`, 1},
		{`class ArraySubclass extends Array<number> {} const array = new ArraySubclass(); array.splice(0)[0]`, 1},

		// Source-only TS extras (merged interface+class, cyclic alias, factory, unions)
		{`interface Custom { splice(i: number): string[]; } function getValue(): Custom { return null!; } const v = getValue(); v.splice(0)[0];`, 0},
		{`const Base = Base; class Sub extends Base {} declare const sub: Sub; sub.splice(0)[0];`, 1},
		{`interface MergedArray { tag: string } class MergedArray extends Array<number> {} new MergedArray().splice(0)[0];`, 1},
		{`interface MergedArray { tag: string } class MergedArray extends Array<number> {} declare const a: MergedArray; a.splice(0)[0];`, 1},
		{`interface MergedArray extends Array<number> {} class MergedArray { tag = 'x'; } new MergedArray().splice(0)[0];`, 1},
		{`interface MergedArray extends Array<number> {} class MergedArray { tag = 'x'; } declare const a: MergedArray; a.splice(0)[0];`, 1},
		{`type Loop = Loop; interface Custom { splice(index: number): string[]; } declare const value: Loop | Custom; value.splice(0)[0];`, 0},
		{`interface Custom { splice(index: number): string[]; } declare const value: any | Custom; value.splice(0)[0];`, 0},
		{`const handlers = {} as Record<string, (i: number) => number[]>; handlers.splice = i => [i]; handlers.splice(1)[0];`, 0},
		{`const commands = {splice: Array} as Readonly<{splice: ArrayConstructor}>; commands.splice("ok")[0];`, 0},
		{`const commands = {splice: String} as Readonly<{splice: StringConstructor}>; commands.splice("ok")[0];`, 0},
		{`interface HasSplice { splice(i: number): number[] } const id: <T extends HasSplice>(x: T) => T = x => x; const items = [1, 2]; id(items).splice(1)[0];`, 1},
		{`interface HasSplice { splice(i: number): number[] } function run(id: <T extends HasSplice>(x: T) => T) { const items = [1, 2]; return id(items).splice(1)[0]; }`, 1},
		{`interface HasSplice { splice(i: number): number[] } const id = <T extends HasSplice>(x: T): T => x; const items = [1, 2]; id(items).splice(1)[0];`, 1},
		{`interface View { splice(start: number): number[]; slice(start: number): number[]; } const items = [1, 2]; const load: () => View = () => items; load().splice(1)[0];`, 1},
		{`interface View { splice(start: number): number[]; slice(start: number): number[]; } function run(load?: () => View) { if (load) return load().splice(1)[0]; }`, 1},
		{`interface View { splice(start: number): number[]; slice(start: number): number[]; } const items = [1, 2]; (((): View => items))().splice(1)[0];`, 1},
		{`/** @returns {{splice(index: number): number[]}} */ const create = /* lazy */ (() => ({ splice(index = 0) { return [index]; } })); const first = create().splice(1)[0];`, 0},
		{`let read; /** @param {{splice(index: number): number[]}} items */ (read = (items = { splice: (i = 0) => [i] }) => items.splice(1)[0]); const first = read();`, 0},
		{`/** @param {{splice(index: number): number[], slice(index: number): number[]}} items */ export = (items = [1, 2]) => items.splice(1)[0];`, 1},
		{`export = /** @param {{splice(index: number): number[], slice(index: number): number[]}} items */ (items = [1, 2]) => items.splice(1)[0];`, 0},
		// Logical `??` / `||` nullish and falsy left operand stripping in source-only TS.
		{`declare const arr: number[] | null; (arr ?? [1, 2]).splice(0)[0];`, 1},
		{`declare const arr: number[] | false; (arr || [1, 2]).splice(0)[0];`, 1},
		{`(null ?? [1, 2]).splice(0)[0];`, 1},
		{`(false || [1, 2]).splice(0)[0];`, 1},
		{`(false ?? [1, 2]).splice(0)[0];`, 0},
		{`declare const str: string; (str || [1, 2]).splice(0)[0];`, 0},
		{`declare const num: number; (num ?? [1, 2]).splice(0)[0];`, 0},
		{`declare const arrOrBool: number[] | boolean; (arrOrBool || [1, 2]).splice(0)[0];`, 0},
		{`declare const arr: number[] | null; declare const backup: unknown; (arr ?? backup).splice(0)[0];`, 0},
		{`declare const arr: number[] | null; declare const backup: unknown; ((arr ?? backup) ?? [1, 2]).splice(0)[0];`, 0},
		{`function first(flag: boolean, backup: unknown) { const items = flag ? null : backup; return (items ?? [1, 2]).splice(0)[0]; }`, 0},
		{`function first(backup: unknown) { return ((null ?? backup) ?? [1, 2]).splice(0)[0]; }`, 0},
		{`function first(backup: unknown) { return ((null ?? backup) || [1, 2]).splice(0)[0]; }`, 0},
		{`function first(backup: unknown) { return ((false || backup) || [1, 2]).splice(0)[0]; }`, 0},
		{`(null ?? backup).splice(0)[0];`, 0},
		{`(false || backup).splice(0)[0];`, 0},
		{`class View { splice() { return []; } } async function run() { await using view = new View(); return view.splice(0)[0]; }`, 0},
	}

	// Regression for exponential diamond blowup in `.ts` files (must finish in milliseconds).
	for _, init := range []string{"[]", "unknownSource"} {
		var diamond strings.Builder
		fmt.Fprintf(&diamond, "const a0 = %s;\n", init)
		for i := 1; i <= 35; i++ {
			fmt.Fprintf(&diamond, "const a%d = a%d || a%d;\n", i, i-1, i-1)
		}
		diamond.WriteString("a35.splice(0)[0];\n")
		cases = append(cases, struct {
			code      string
			wantCount int
		}{diamond.String(), 1})
	}

	root := fixtures.GetRootDir()
	for _, tc := range cases {
		file := tspath.ResolvePath(root.Dir, "source-only.ts")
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
		var count int
		engine.LintSingleFile(engine.LintSingleFileOptions{
			Program: prog,
			File:    file,
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name:     prefer_array_slice.PreferArraySliceRule.Name,
					Severity: rule.SeverityError,
					Run: func(ctx rule.RuleContext) rule.RuleListeners {
						return prefer_array_slice.PreferArraySliceRule.Run(ctx, nil)
					},
				}}
			},
			Consumer: rule.DiagnosticConsumer{
				Demand: rule.EditDemandAll,
				Report: func(rule.RuleDiagnostic) { count++ },
			},
		})
		if count != tc.wantCount {
			t.Errorf("code %q: got %d diagnostics, want %d", tc.code, count, tc.wantCount)
		}
	}
}

func TestPreferArraySliceEditDemand(t *testing.T) {
	const code = "const a = process.argv.splice(2)[0];\n" +
		"const b = array.splice(index).at(0);\n"

	t.Run("typed", func(t *testing.T) {
		tsProgram, sf, err := rule_tester.NewProgramHelper(fixtures.GetRootDir()).CreateTestProgram(code, "edit-demand.ts", "tsconfig.json")
		if err != nil {
			t.Fatal(err)
		}
		assertEditDemand(t, program.NewFromCompiler(tsProgram), sf.FileName().AsString(), 2)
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
		assertEditDemand(t, prog, file, 2)
	})
}

func assertEditDemand(t *testing.T, prog *program.Program, file string, wantCount int) {
	t.Helper()
	target := prefer_array_slice.PreferArraySliceRule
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
			if d.FixesPtr != nil && len(*d.FixesPtr) > 0 {
				t.Errorf("demand %d: unexpected autofixes for diagnostic %d: %+v", demand, i, d.FixesPtr)
			}
			wantSuggestion := demand&rule.EditDemandSuggestion != 0
			if (d.Suggestions != nil && len(*d.Suggestions) > 0) != wantSuggestion || (wantSuggestion && !reflect.DeepEqual(d.Suggestions, all[i].Suggestions)) {
				t.Errorf("demand %d: unexpected suggestions for diagnostic %d: %+v", demand, i, d.Suggestions)
			}
			if wantSuggestion && d.Suggestions != nil && len(*d.Suggestions) > 0 {
				sug := (*d.Suggestions)[0]
				if sug.Message.Id != messageIDSuggestion || sug.Message.Description != suggestionDesc {
					t.Errorf("demand %d: unexpected suggestion metadata for diagnostic %d: %+v", demand, i, sug.Message)
				}
			}
		}
	}
}
