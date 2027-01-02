// Ported from eslint-plugin-unicorn v81.0.2. See LICENSE.
// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/test/prefer-spread.js
package prefer_spread_test

import (
	"testing"

	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/web-infra-dev/rslint/internal/linter/engine"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/fixtures"
	"github.com/web-infra-dev/rslint/internal/plugins/unicorn/rules/prefer_spread"
	lintprogram "github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/rule"
	"github.com/web-infra-dev/rslint/internal/rule_tester"
)

const (
	msgArrayFrom      = "Prefer the spread operator over `Array.from(…)`."
	msgArrayConcat    = "Prefer the spread operator over `Array#concat(…)`."
	msgArraySlice     = "Prefer the spread operator over `Array#slice()`."
	msgArrayToSpliced = "Prefer the spread operator over `Array#toSpliced()`."
	msgForOf          = "Prefer the spread operator over this `for…of` loop."
)

func jsValid(code string) rule_tester.ValidTestCase {
	return rule_tester.ValidTestCase{Code: code, FileName: "file.js"}
}

func tsValid(code string) rule_tester.ValidTestCase {
	return rule_tester.ValidTestCase{Code: code, FileName: "file.ts"}
}

func errOf(id, msg string, suggestions ...rule_tester.InvalidTestCaseSuggestion) rule_tester.InvalidTestCaseError {
	return rule_tester.InvalidTestCaseError{
		MessageId:   id,
		Message:     msg,
		Suggestions: suggestions,
	}
}

func suggestSpread(output string) rule_tester.InvalidTestCaseSuggestion {
	return rule_tester.InvalidTestCaseSuggestion{
		MessageId: "spread",
		Output:    output,
	}
}

func concatSuggestions(spreadable, notSpreadable, testArg, spreadAll string) []rule_tester.InvalidTestCaseSuggestion {
	s := []rule_tester.InvalidTestCaseSuggestion{
		{MessageId: "argument-is-spreadable", Output: spreadable},
		{MessageId: "argument-is-not-spreadable", Output: notSpreadable},
	}
	if testArg != "" {
		s = append(s, rule_tester.InvalidTestCaseSuggestion{
			MessageId: "test-argument",
			Output:    testArg,
		})
	}
	if spreadAll != "" {
		s = append(s, rule_tester.InvalidTestCaseSuggestion{
			MessageId: "spread-all-arguments",
			Output:    spreadAll,
		})
	}
	return s
}

func TestPreferSpreadUpstream(t *testing.T) {
	// The Go RuleTester always compiles with tsconfig.json (including file.js).
	// Upstream runs its JS suite under syntax-only Espree and its TS suite with
	// type information, so hide the checker only for the JS cases here.
	baseRun := prefer_spread.PreferSpreadRule.Run
	r := prefer_spread.PreferSpreadRule
	r.Run = func(ctx rule.RuleContext, options []any) rule.RuleListeners {
		if ast.IsSourceFileJS(ctx.SourceFile) {
			ctx.TypeChecker = nil
		}
		return baseRun(ctx, options)
	}

	valid := []rule_tester.ValidTestCase{
		// `Array.from` non-iterable & ArrayLike
		jsValid(`const source = {0: "a", length: 1}; Array.from(source);`),
		jsValid(`const source = 42; Array.from(source);`),
		jsValid(`const source = new ArrayBuffer(8); Array.from(source);`),
		tsValid(`const source = ({0: "a", length: 1} as const); Array.from(source);`),
		tsValid(`Array.from({0: "a", length: 1} as ArrayLike<string>);`),
		tsValid(`function copy(source: ArrayLike<string>) { return Array.from(source); }`),
		tsValid(`function copy(source: Iterable<number> | ArrayLike<number>) { return Array.from(source); }`),
		tsValid(`declare const source: unknown; Array.from(source as ArrayLike<string>);`),
		tsValid(`declare const source: ArrayLike<string>; const copy = Array.from(source);`),
		tsValid(`type Values = ArrayLike<string>; declare const source: Values; const copy = Array.from(source);`),
		tsValid(`interface Values { readonly length: number; readonly [index: number]: string } declare const source: Values; const copy = Array.from(source);`),
		tsValid(`interface Values extends ArrayLike<string> { [Symbol.iterator]?(): Iterator<string> } declare const source: Values; const copy = Array.from(source);`),
		tsValid(`interface Values extends ArrayLike<string> { [Symbol.iterator]: undefined } declare const source: Values; const copy = Array.from(source);`),
		tsValid(`function copy<T extends Iterable<number> | ArrayLike<number>>(source: T) { return Array.from(source); }`),

		// `for…of`
		jsValid("const result = [existing];\nfor (const element of iterable) {\n\tresult.push(element);\n}"),
		jsValid("const result = [];\nfoo();\nfor (const element of iterable) {\n\tresult.push(element);\n}"),
		jsValid("const result = [], other = [];\nfor (const element of iterable) {\n\tresult.push(element);\n}"),
		jsValid("var result = [];\nfor (const element of iterable) {\n\tresult.push(element);\n}"),
		tsValid("using result = [];\nfor (const element of iterable) {\n\tresult.push(element);\n}"),
		tsValid("async function foo() {\n\tawait using result = [];\n\tfor (const element of iterable) {\n\t\tresult.push(element);\n\t}\n}"),
		jsValid("const result = [];\nif (condition) for (const element of iterable) {\n\tresult.push(element);\n}"),
		jsValid("const result = [];\nfor (const element of iterable) {\n\tresult.push(element);\n\tfoo();\n}"),
		jsValid("async function foo() {\n\tconst result = [];\n\tfor await (const element of iterable) {\n\t\tresult.push(element);\n\t}\n}"),
		jsValid("const result = [];\nfor (const element of iterable) {\n\tresult.push(element, other);\n}"),
		jsValid("const result = [];\nfor (const element of iterable) {\n\tresult.push(element.value);\n}"),
		jsValid("const result = [];\nfor (const element of iterable) {\n\tother.push(element);\n}"),
		jsValid("const result = [];\nfor (const result of iterable) {\n\tresult.push(result);\n}"),
		jsValid("const result = [];\nfor (var element of iterable) {\n\tresult.push(element);\n}\nconsole.log(element);"),
		tsValid("const result = [];\nfor (using element of iterable) {\n\tresult.push(element);\n}"),
		tsValid("async function foo() {\n\tconst result = [];\n\tfor await (await using element of iterable) {\n\t\tresult.push(element);\n\t}\n}"),
		jsValid("const result = [];\nfor (const element of getValues(result)) {\n\tresult.push(element);\n}"),
		jsValid("const result = [];\nfor (const [key, value] of map.entries()) {\n\tresult[key] = value;\n}"),
		jsValid("const array = new Map([['key', 'value']]);\nconst result = [];\nfor (const [index, element] of array.entries()) {\n\tresult[index] = element;\n}"),
		jsValid("const result = [];\nfor (const [index, element] of array.entries()) {\n\tresult[index] = element;\n}"),
		jsValid("const result = [];\nfor (const [index, element] of iterable.entries()) {\n\tresult[otherIndex] = element;\n}"),
		jsValid("const result = [];\nfor (const [index, element] of iterable.entries()) {\n\tresult[index] = other;\n}"),
		jsValid("const result = [];\nfor (const [index, element] of iterable.entries()) {\n\tother[index] = element;\n}"),
		jsValid(`const array = []; for (const item of items[array.length]) array.push(item);`),

		// `Array.from`
		jsValid(`[...set].map(() => {});`),
		jsValid(`Int8Array.from(set);`),
		jsValid(`Uint8Array.from(set);`),
		jsValid(`Uint8ClampedArray.from(set);`),
		jsValid(`Int16Array.from(set);`),
		jsValid(`Uint16Array.from(set);`),
		jsValid(`Int32Array.from(set);`),
		jsValid(`Uint32Array.from(set);`),
		jsValid(`Float16Array.from(set);`),
		jsValid(`Float32Array.from(set);`),
		jsValid(`Float64Array.from(set);`),
		jsValid(`BigInt64Array.from(set);`),
		jsValid(`BigUint64Array.from(set);`),
		jsValid(`new Array.from(foo);`),
		jsValid(`globalThis.Array.from(set);`),
		jsValid(`from(foo);`),
		jsValid(`Array["from"](foo);`),
		jsValid(`Array[from](foo);`),
		jsValid(`Array.foo(foo);`),
		jsValid(`foo.from(foo);`),
		jsValid(`lib.Array.from(foo);`),
		jsValid(`const Array = value; Array.from(set);`),
		jsValid(`function foo(Array) { return Array.from(set); }`),
		jsValid(`Array.from();`),
		jsValid(`Array.from(foo, mapFn, thisArg, extra);`),
		jsValid(`Array.from(...argumentsArray);`),
		jsValid(`Array.from(set, mapFn).reduce(() => {});`),
		jsValid(`Array.from(set, mapFn, thisArg).reduce(() => {});`),
		jsValid(`Array.from(set, () => {}, thisArg).reduce(() => {});`),
		jsValid(`Array.from({length: 10});`),
		jsValid(`Array.from(new ArrayBuffer(8));`),
		jsValid(`Array.from(new SharedArrayBuffer(8));`),
		jsValid(`Array.from(new DataView(new ArrayBuffer(8)));`),
		jsValid(`Array.from(Array(length).keys());`),
		jsValid(`Array.from(new Array(length).keys());`),
		tsValid(`Array.from((Array(length) as number[]).keys());`),
		tsValid(`Array.from(Array(length).keys() as Iterable<number>);`),
		jsValid(`const Array = value; Array.from(Array(length).keys());`),
		jsValid(`Array.from([...a, ...b], )`),
		jsValid(`Array.from([...a, ...b])`),
		jsValid(`const a = Array.from(5);`),
		jsValid(`const a = Array.from(null);`),
		jsValid(`const a = Array.from(true);`),
		jsValid(`const a = Array.from(1n);`),

		// `Array#concat`
		jsValid(`new Array.concat(1)`),
		jsValid(`concat(1)`),
		jsValid(`array[concat](1)`),
		jsValid(`"foo".concat("bar")`),
		jsValid(`string.concat("bar")`),
		jsValid(`string.concat("bar", "baz")`),
		jsValid(`foo.concat("bar")`),
		jsValid(`foo.concat("bar", "baz")`),
		jsValid("`${foo}`.concat(\"bar\")"),
		jsValid("const string = 'foo';\nfoo = string.concat(\"bar\");"),
		jsValid("let test = 'foo';\ntest = test.concat('bar');"),
		jsValid("const suffix = 'bar';\nfoo.concat(suffix);"),
		jsValid("const array = [,];\narray.concat(\"bar\");"),
		jsValid(`const bufA = Buffer.concat([buf1, buf2, buf3], totalLength);`),
		jsValid(`Buffer.concat([buffer]).concat(other)`),
		jsValid(`import {Buffer} from "node:buffer"; Buffer.concat([buffer]).concat(other)`),
		jsValid(`import {Buffer as NodeBuffer} from "node:buffer"; NodeBuffer.concat([buffer]).concat(other)`),
		jsValid(`import * as buffer from "node:buffer"; buffer.Buffer.concat([value]).concat(other)`),
		jsValid(`import {Buffer} from "buffer"; Buffer.concat(list).concat(other);`),
		jsValid(`global.Buffer.concat([buffer]).concat(other)`),
		jsValid(`globalThis.Buffer.concat([buffer]).concat(other)`),
		jsValid(`Foo.concat(1)`),
		jsValid(`FooBar.concat(1)`),
		jsValid(`global.Buffer.concat([])`),
		jsValid(`["1", "2"].join(",").concat("...")`),
		jsValid(`foo.join(",").concat("...")`),
		jsValid(`foo.join().concat(bar)`),
		jsValid(`foo.join(foo, bar).concat("...")`),
		jsValid(`foo.join(foo, bar).concat(bar)`),
		jsValid(`(a + b).concat(c)`),
		jsValid(`(/./).concat(value)`),
		jsValid(`({concat() {}}).concat(value)`),
		jsValid(`(function () {}).concat(value)`),
		jsValid(`(() => {}).concat(value)`),
		jsValid(`(class {}).concat(value)`),
		jsValid(`new Chainable().concat(value)`),
		jsValid(`String(value).concat(other)`),
		jsValid(`Number(value).concat(other)`),
		jsValid(`Boolean(value).concat(other)`),
		jsValid(`BigInt(value).concat(other)`),
		jsValid(`RegExp(value).concat(other)`),
		jsValid(`if (!Array.isArray(foo)) { foo.concat(bar); }`),
		jsValid(`if (Array.isArray(foo)) {} else { foo.concat(bar); }`),
		jsValid(`if (!Array.isArray(foo)) { foo = foo.concat(bar); }`),
		jsValid(`let foo; if (!Array.isArray(foo)) { foo = foo.concat(bar); }`),
		jsValid("let result = [];\nfor (const chunk of chunks) {\n\tresult = result.concat(chunk);\n}"),
		jsValid("let result = [];\nfor (const chunk of chunks) {\n\tresult = result.concat([chunk]);\n}"),
		jsValid("let result = [];\nfor (const chunk of chunks) {\n\tresult = (result.concat([chunk]));\n}"),
		jsValid(`for (let result = []; condition; result = result.concat(chunk)) {}`),
		jsValid("for (let result = []; condition;) {\n\tresult = result.concat(chunk);\n}"),
		tsValid("let result = [] as string[];\nfor (const chunk of chunks) {\n\tresult = (result as string[]).concat(chunk);\n}"),
		tsValid("let result = [] as string[];\nfor (const chunk of chunks) {\n\tresult = (result.concat(chunk) as string[]);\n}"),
		jsValid(`if (!Array.isArray(object.foo)) { object.foo = object.foo.concat(bar); }`),
		jsValid(`if (!Array.isArray(object["foo"])) { object.foo.concat(bar); }`),
		jsValid(`let foo; if (Array.isArray(foo)) { foo = []; } else { foo.concat(bar); }`),
		jsValid(`let foo; if (!Array.isArray(foo)) { const mutate = () => { foo = []; }; foo.concat(bar); }`),
		jsValid(`if (Array.isArray(object[key])) {} else { object[key].concat(value); }`),
		jsValid(`function foo() { if (!Array.isArray(this)) { this.concat(value); } }`),
		jsValid(`if (!Array.isArray(foo)) { let bar; foo.concat(value); }`),
		jsValid(`Iterator.concat(2)`),
		jsValid(`Iterator.concat([2, 3])`),
		tsValid(`interface ApolloLink { concat(next: ApolloLink): ApolloLink; } function foo(link: ApolloLink) { link.concat(next); }`),
		tsValid(`import type {ApolloLink} from "apollo-link"; function foo(link: ApolloLink) { link.concat(next); }`),
		tsValid(`import type {ApolloLink as Link} from "apollo-link"; function foo(link: Link) { link.concat(next); }`),
		tsValid(`import type * as Apollo from "apollo-link"; function foo(link: Apollo.ApolloLink) { link.concat(next); }`),
		tsValid(`import type * as Apollo from "apollo-link"; function foo(link: Apollo.Types.ApolloLink) { link.concat(next); }`),
		tsValid(`type Link = import("apollo-link").ApolloLink; declare const link: Link; link.concat(next);`),
		tsValid(`type Link = import("apollo-link").Apollo.ApolloLink; declare const link: Link; link.concat(next);`),
		tsValid(`interface ApolloLink { concat(next: ApolloLink): ApolloLink; } const link: ApolloLink = getLink(); link.concat(next);`),
		tsValid(`interface ApolloLink { concat(next: ApolloLink): ApolloLink; } (link as ApolloLink).concat(next);`),
		tsValid(`interface ApolloLink { concat(next: ApolloLink): ApolloLink; } (<ApolloLink>link).concat(next);`),
		tsValid(`interface ApolloLink { concat(next: ApolloLink): ApolloLink; } (link satisfies ApolloLink).concat(next);`),
		tsValid(`interface ApolloLink { concat(next: ApolloLink): ApolloLink; } function foo(link: ApolloLink) { link!.concat(next); }`),
		tsValid(`interface ApolloLink { concat(next: ApolloLink): ApolloLink; } type Link = ApolloLink; function foo(link: Link) { link.concat(next); }`),
		tsValid(`interface ApolloLink { concat(next: ApolloLink): ApolloLink; } function foo<Link extends ApolloLink>(link: Link) { link.concat(next); }`),
		tsValid(`function foo(value: string | number) { value.concat(next); }`),
		tsValid(`function foo(value: string) { value.concat(other); }`),
		jsValid(`({value: "🦄"}).value.slice();`),
		jsValid(`({value: "x"}).value.concat(1);`),
		tsValid(`function foo(value: Buffer) { value.concat(next); }`),
		tsValid(`function foo(value: {concat(next: unknown): unknown}) { value.concat(next); }`),
		tsValid(`({concat() {}} as any).concat(value);`),
		tsValid(`(String(value) as any).concat(other);`),
		tsValid(`(new Chainable() as any).concat(value);`),
		tsValid(`class Chainable { concat(next: Chainable) { return next; } } declare function getLink(): Chainable; const link = getLink(); link.concat(next);`),
		tsValid(`interface Link { concat(next: Link): Link; } declare const link: Link; link.concat(next);`),
		tsValid(`class Foo {} function foo(value: Foo) { value.concat(other); }`),
		tsValid(`import {ApolloLink as Link} from "@apollo/client"; function foo(link: Link) { link.concat(next); }`),
		tsValid(`import * as apollo from "@apollo/client"; function foo(link: apollo.ApolloLink) { link.concat(next); }`),
		tsValid(`function foo(value: keyof Foo) { value.concat(other); }`),
		tsValid(`declare const value: string | number; value.concat(other);`),
		tsValid(`declare const value: {a: 1} & {b: 2}; value.concat(other);`),
		tsValid(`declare const value: Set<number>; value.concat(other);`),
		tsValid(`type Value = string; type Alias = Value; { type Value = number[]; function f(value: Alias) { return value.concat("x"); } }`),
		tsValid(`type Value = string; const value: Value = source; { type Value = number[]; value.concat("x"); }`),

		// `Array#slice`
		jsValid(`String(input).slice();`),
		jsValid(`const value = String(input); value.slice(0);`),
		jsValid(`const value = Uint8Array.from(input); value.slice();`),
		jsValid(`String(input).toSpliced();`),
		tsValid(`function copy(value: string) { return value.slice(); }`),
		tsValid(`function copy(value: Uint8Array) { return value.slice(0); }`),
		tsValid(`type Bytes = Uint8Array; declare const value: Bytes; value.slice();`),
		jsValid(`new Array.slice()`),
		jsValid(`slice()`),
		jsValid(`array[slice]()`),
		jsValid(`array.slice`),
		jsValid(`array.slice(1)`),
		jsValid(`array.slice(...[])`),
		jsValid(`array.slice(...[0])`),
		jsValid(`array.slice(0 + 0)`),
		jsValid(`array.slice("")`),
		jsValid(`array.slice(null)`),
		jsValid(`const ZERO = 0;array.slice(ZERO)`),
		jsValid(`array.slice(0, array.length)`),
		jsValid(`array.slice(0, 0)`),
		jsValid(`array.notSlice()`),
		jsValid(`[...foo].slice()`),
		jsValid(`[foo].slice()`),
		jsValid(`arrayBuffer.slice()`),
		jsValid(`blob.slice()`),
		jsValid(`buffer.slice()`),
		jsValid(`file.slice()`),
		jsValid(`Foo.slice()`),
		jsValid(`class A {foo() {this.slice()}}`),
		jsValid(`scopeManager?.scopes.slice()`),
		jsValid(`object?.getArray().slice()`),
		tsValid(`object?.array!.slice()`),
		tsValid(`object?.getArray()!.slice()`),
		jsValid(`"".slice()`),
		jsValid("`${foo}`.slice()"),
		jsValid(`(a + b).slice()`),
		jsValid(`foo.join().slice()`),
		jsValid("const test = 'foo';\nconst copy = test.slice();"),
		jsValid(`new ArrayBuffer(10).slice()`),
		jsValid(`new ArrayBuffer(10).slice(0)`),
		jsValid(`new SharedArrayBuffer(10).slice()`),
		jsValid(`new SharedArrayBuffer(10).slice(0)`),
		jsValid(`new Int8Array([1, 2, 3]).slice()`),
		jsValid(`new Int8Array([1, 2, 3]).slice(0)`),
		jsValid(`new Uint8Array([10, 20, 30, 40, 50]).slice()`),
		jsValid(`new Uint8Array([10, 20, 30, 40, 50]).slice(0)`),
		jsValid(`new Uint8ClampedArray([1, 2, 3]).slice()`),
		jsValid(`new Int16Array([1, 2, 3]).slice()`),
		jsValid(`new Uint16Array([1, 2, 3]).slice()`),
		jsValid(`new Int32Array([1, 2, 3]).slice()`),
		jsValid(`new Uint32Array([1, 2, 3]).slice()`),
		jsValid(`new Float16Array([1, 2, 3]).slice()`),
		jsValid(`new Float32Array([1, 2, 3]).slice()`),
		jsValid(`new Float64Array([1, 2, 3]).slice()`),
		jsValid(`new BigInt64Array([1n, 2n, 3n]).slice()`),
		jsValid(`new BigUint64Array([1n, 2n, 3n]).slice()`),

		// `Array#toSpliced`
		jsValid(`new Array.toSpliced()`),
		jsValid(`toSpliced()`),
		jsValid(`array[toSpliced]()`),
		jsValid(`array.toSpliced`),
		jsValid(`array.toSpliced(0)`),
		jsValid(`array.toSpliced(...[])`),
		jsValid(`array.toSpliced(...[0])`),
		jsValid(`array.toSpliced(0 + 0)`),
		jsValid(`array.toSpliced("")`),
		jsValid(`array.toSpliced(null)`),
		jsValid(`const ZERO = 0;array.toSpliced(0, ZERO)`),
		jsValid(`array.toSpliced(0, array.length)`),
		jsValid(`array.toSpliced(0, 0)`),
		jsValid(`array.notToSpliced()`),
		jsValid(`"".toSpliced()`),
		jsValid(`"abc".toSpliced()`),
		jsValid("`abc`.toSpliced()"),
		jsValid(`[...foo].toSpliced()`),
		jsValid(`[foo].toSpliced()`),
		jsValid(`array.toSpliced(100, 0)`),
		jsValid(`array.toSpliced(-1, 0)`),
		jsValid(`object?.array.toSpliced()`),
		tsValid(`object?.array!.toSpliced()`),
		tsValid(`object?.getArray()!.toSpliced()`),
		jsValid(`new Uint8Array([10, 20, 30, 40, 50]).toSpliced()`),
		jsValid(`new Uint8Array(3).toSpliced()`),
		jsValid(`Uint8Array.from([1, 2, 3]).slice()`),
		jsValid(`Uint8Array.of(1, 2).slice()`),
		jsValid(`Float64Array.from([1]).slice()`),
		jsValid(`new Uint8Array(3).slice()`),

		// `String#split('')` intentionally ignored
		jsValid(`new foo.split("")`),
		jsValid(`split("")`),
		jsValid(`string[split]("")`),
		jsValid(`string.split`),
		jsValid(`string.split(1)`),
		jsValid(`string.split(..."")`),
		jsValid(`string.split(...[""])`),
		jsValid(`string.split("" + "")`),
		jsValid(`string.split(0)`),
		jsValid(`string.split(false)`),
		jsValid(`string.split(undefined)`),
		jsValid(`string.split(0n)`),
		jsValid(`string.split(null)`),
		jsValid(`string.split(/""/)`),
		jsValid("string.split(``)"),
		jsValid(`const EMPTY_STRING = ""; string.split(EMPTY_STRING)`),
		jsValid(`string.split("", limit)`),
		jsValid(`"".split(string)`),
		jsValid(`string.split()`),
		jsValid(`string.notSplit("")`),
		jsValid(`const notString = 0; notString.split("")`),
		jsValid(`"string".split("")`),
		jsValid(`"string".split('')`),
		jsValid(`unknown.split("")`),
		jsValid(`const characters = "string".split("")`),
		jsValid(`(( (( (( "string" )).split ))( (("")) ) ))`),
		jsValid("bar()\nfoo.split(\"\")"),
		jsValid(`"🦄".split("")`),
		jsValid(`const {length} = "🦄".split("")`),
		jsValid(`"string".split(/* comment */ "")`),
		jsValid(`unknown.split(/* comment */ "")`),
		tsValid(`const text: string = value; text.split("")`),

		// `super` and known non-array collections
		jsValid(`class A extends Array { b() { return super.slice(); } }`),
		jsValid(`class A extends Array { b() { return super.concat(1); } }`),
		jsValid(`class A extends Array { b() { return super.toSpliced(); } }`),
		jsValid(`class A { b() { return super.slice(); } }`),
		tsValid(`class A extends Array<number> { sliceCopy() { return super.slice(); } splicedCopy() { return super.toSpliced(); } concatCopy() { return super.concat([]); } }`),
		jsValid(`new Set([1, 2]).slice();`),
		jsValid(`const set = new Set([1, 2]); set.slice();`),
		jsValid(`const map = new Map(); map.slice();`),
		jsValid(`const set = new Set([1, 2]); set.toSpliced();`),
		jsValid(`const set = new Set([1, 2]); set.concat(1);`),
	}

	const constTypeParameterCode = "const WORDS = ['a', 'b'] as const;\n\ndeclare const withDefaults: <const T>(defaults: T) => T;\n\nwithDefaults({words: WORDS.slice()}).words.push('a');"
	const constTypeParameterSuggested = "const WORDS = ['a', 'b'] as const;\n\ndeclare const withDefaults: <const T>(defaults: T) => T;\n\nwithDefaults({words: [...WORDS]}).words.push('a');"

	invalid := []rule_tester.InvalidTestCase{
		// `for…of` nested function / timing suggestions
		{
			Code:     `function values() { return [result.length]; } const result = []; for (const value of values()) { result.push(value); } JSON.stringify(result);`,
			FileName: "file.js",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("for-of", msgForOf, suggestSpread(`function values() { return [result.length]; } const result = [...values()]; JSON.stringify(result);`)),
			},
		},
		{
			Code:     `function values() { return [result.length]; } let result = []; for (const value of values()) { result.push(value); } JSON.stringify(result);`,
			FileName: "file.js",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("for-of", msgForOf, suggestSpread(`function values() { return [result.length]; } let result = [...values()]; JSON.stringify(result);`)),
			},
		},
		{
			Code:     "const calls = [];\nfunction* values() { yield 1; calls.push(result.length); yield result.length; }\nconst result = [];\nfor (const value of values()) { result.push(value); }\nJSON.stringify({result, calls});",
			FileName: "file.js",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("for-of", msgForOf, suggestSpread("const calls = [];\nfunction* values() { yield 1; calls.push(result.length); yield result.length; }\nconst result = [...values()];\nJSON.stringify({result, calls});")),
			},
		},
		{
			Code:     `function length() { return result.length; } const result = []; for (const [index, value] of [length()].entries()) { result[index] = value; } JSON.stringify(result);`,
			FileName: "file.js",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("for-of", msgForOf, suggestSpread(`function length() { return result.length; } const result = [...[length()]]; JSON.stringify(result);`)),
			},
		},
		{
			Code:     "function values(): number[] { return [result.length]; }\nconst result: number[] = [];\nfor (const [index, value] of values().entries()) { result[index] = value; }\nJSON.stringify(result);",
			FileName: "file.ts",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("for-of", msgForOf, suggestSpread("function values(): number[] { return [result.length]; }\nconst result: number[] = [...values()];\nJSON.stringify(result);")),
			},
		},
		{
			Code:     `const result = []; for (const value of values()) { result.push(value); } function values() { return [result.length]; }`,
			FileName: "file.js",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("for-of", msgForOf, suggestSpread(`const result = [...values()]; function values() { return [result.length]; }`)),
			},
		},
		{
			Code:     `const result = []; for (const value of values()) { result.push(value); } const read = () => result;`,
			FileName: "file.js",
			Output:   []string{`const result = [...values()]; const read = () => result;`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("for-of", msgForOf)},
		},
		{
			Code:     `function values() { return [1, 2]; } const result = []; for (const value of values()) { result.push(value); } JSON.stringify(result);`,
			FileName: "file.js",
			Output:   []string{`function values() { return [1, 2]; } const result = [...values()]; JSON.stringify(result);`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("for-of", msgForOf)},
		},
		{
			Code:     `const result = []; for (const value of (/* keep */ source)) { result.push(value); }`,
			FileName: "file.js",
			Output:   []string{`const result = [...(/* keep */ source)];`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("for-of", msgForOf)},
		},
		{
			Code:     "before()\r\nconst result = [];\r\nfor (const value of source) {\r\n  result.push(value);\r\n}",
			FileName: "file.js",
			Output:   []string{"before()\r\nconst result = [...source];"},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("for-of", msgForOf)},
		},
		{
			Code:     `const result = []; for (const [index, value] of [1, 2].entries()) { result[index] = value; }`,
			FileName: "file.js",
			Output:   []string{`const result = [...[1, 2]];`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("for-of", msgForOf)},
		},
		{
			Code:     `const result: number[] = []; for (const value of (source as number[])) { result.push(value); }`,
			FileName: "file.ts",
			Output:   []string{`const result: number[] = [...(source as number[])];`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("for-of", msgForOf)},
		},
		{
			Code:     `const result: number[] = []; for (const value of (<number[]>source)) { result.push(value); }`,
			FileName: "file.ts",
			Output:   []string{`const result: number[] = [...(<number[]>source)];`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("for-of", msgForOf)},
		},
		{
			Code:     `const result: number[] = []; for (const value of (source satisfies Iterable<number>)) { result.push(value); }`,
			FileName: "file.ts",
			Output:   []string{`const result: number[] = [...(source satisfies Iterable<number>)];`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("for-of", msgForOf)},
		},
		{
			Code:     `const result: number[] = []; for (const value of source!) { result.push(value); }`,
			FileName: "file.ts",
			Output:   []string{`const result: number[] = [...source!];`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("for-of", msgForOf)},
		},
		{
			Code:     `const result = [/* keep */]; for (const value of source) { result.push(value); }`,
			FileName: "file.js",
			Errors:   []rule_tester.InvalidTestCaseError{errOf("for-of", msgForOf)},
		},
		{
			Code:     "const result = [];\nfor (const element of iterable) {\n\tresult.push(element);\n}",
			FileName: "file.js",
			Output:   []string{`const result = [...iterable];`},
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "for-of", Message: msgForOf,
				Line: 2, Column: 1, EndLine: 4, EndColumn: 2,
			}},
		},
		{
			Code:     "const result = [];\nfor (const element of iterable)\n\tresult.push(element);",
			FileName: "file.js",
			Output:   []string{`const result = [...iterable];`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("for-of", msgForOf)},
		},
		{
			Code:     "let result = [];\nfor (const element of object.items) {\n\tresult.push(element);\n}",
			FileName: "file.js",
			Output:   []string{`let result = [...object.items];`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("for-of", msgForOf)},
		},
		{
			Code:     "const result = [];\nfor (const element of (iterable)) {\n\tresult.push(element);\n}",
			FileName: "file.js",
			Output:   []string{`const result = [...(iterable)];`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("for-of", msgForOf)},
		},
		{
			Code:     "const result = [];\nfor (const element of (/* Keep this comment. */ iterable)) {\n\tresult.push(element);\n}",
			FileName: "file.js",
			Output:   []string{`const result = [...(/* Keep this comment. */ iterable)];`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("for-of", msgForOf)},
		},
		{
			Code:     "const result = [];\nfor (const [index, element] of [foo, bar].entries()) {\n\tresult[index] = element;\n}",
			FileName: "file.js",
			Output:   []string{`const result = [...[foo, bar]];`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("for-of", msgForOf)},
		},
		{
			Code:     "function foo(array: string[]) {\n\tconst result = [];\n\tfor (const [index, element] of array.entries()) {\n\t\tresult[index] = element;\n\t}\n}",
			FileName: "file.ts",
			Output:   []string{"function foo(array: string[]) {\n\tconst result = [...array];\n}"},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("for-of", msgForOf)},
		},
		{
			Code:     "function foo(values: string[]) {\n\tconst result: string[] = [];\n\tfor (const element of values) {\n\t\tresult.push(element);\n\t}\n}",
			FileName: "file.ts",
			Output:   []string{"function foo(values: string[]) {\n\tconst result: string[] = [...values];\n}"},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("for-of", msgForOf)},
		},
		{
			Code:     "const result = [];\n// Keep this comment.\nfor (const element of iterable) {\n\tresult.push(element);\n}",
			FileName: "file.js",
			Errors:   []rule_tester.InvalidTestCaseError{errOf("for-of", msgForOf)},
		},
		{
			Code:     "const result = [];\nfor (const element of iterable) {\n\t// Keep this comment.\n\tresult.push(element);\n}",
			FileName: "file.js",
			Errors:   []rule_tester.InvalidTestCaseError{errOf("for-of", msgForOf)},
		},

		// `Array.from`
		{
			Code:     `const source = [1, 2]; Array.from(source);`,
			FileName: "file.js",
			Output:   []string{`const source = [1, 2]; [...source];`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-from", msgArrayFrom)},
		},
		{
			Code:     `const source = "abc"; Array.from(source);`,
			FileName: "file.js",
			Output:   []string{`const source = "abc"; [...source];`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-from", msgArrayFrom)},
		},
		{
			Code:     `const source = new Set([1, 2]); Array.from(source);`,
			FileName: "file.js",
			Output:   []string{`const source = new Set([1, 2]); [...source];`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-from", msgArrayFrom)},
		},
		{
			Code:     `declare const source: ArrayLike<string> & Iterable<string>; const copy = Array.from(source);`,
			FileName: "file.ts",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-from", msgArrayFrom, suggestSpread(`declare const source: ArrayLike<string> & Iterable<string>; const copy = [...source];`)),
			},
		},
		{
			Code:     `const x = Array.from(set);`,
			FileName: "file.js",
			Output:   []string{`const x = [...set];`},
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "array-from", Message: msgArrayFrom,
				Line: 1, Column: 11, EndLine: 1, EndColumn: 26,
			}},
		},
		{
			Code:     `Array.from(set).map(() => {});`,
			FileName: "file.js",
			Output:   []string{`[...set].map(() => {});`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-from", msgArrayFrom)},
		},
		{
			Code:     `Array.from(new Set([1, 2])).map(() => {});`,
			FileName: "file.js",
			Output:   []string{`[...new Set([1, 2])].map(() => {});`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-from", msgArrayFrom)},
		},
		{
			Code:     `Array.from(document.querySelectorAll("*")).map(() => {});`,
			FileName: "file.js",
			Output:   []string{`[...document.querySelectorAll("*")].map(() => {});`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-from", msgArrayFrom)},
		},
		// Semicolon insertion for `Array.from`
		{
			Code:     "const foo = []\nArray.from(arrayLike).forEach(doSomething)",
			FileName: "file.js",
			Output:   []string{"const foo = []\n;[...arrayLike].forEach(doSomething)"},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-from", msgArrayFrom)},
		},
		{
			Code:     "const foo = \"1\"\nArray.from(arrayLike).forEach(doSomething)",
			FileName: "file.js",
			Output:   []string{"const foo = \"1\"\n;[...arrayLike].forEach(doSomething)"},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-from", msgArrayFrom)},
		},
		{
			Code:     "const foo = null\nArray.from(arrayLike).forEach(doSomething)",
			FileName: "file.js",
			Output:   []string{"const foo = null\n;[...arrayLike].forEach(doSomething)"},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-from", msgArrayFrom)},
		},
		{
			Code:     "const foo = true\nArray.from(arrayLike).forEach(doSomething)",
			FileName: "file.js",
			Output:   []string{"const foo = true\n;[...arrayLike].forEach(doSomething)"},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-from", msgArrayFrom)},
		},
		{
			Code:     "const foo = 1\nArray.from(arrayLike).forEach(doSomething)",
			FileName: "file.js",
			Output:   []string{"const foo = 1\n;[...arrayLike].forEach(doSomething)"},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-from", msgArrayFrom)},
		},
		{
			Code:     "const foo = /./\nArray.from(arrayLike).forEach(doSomething)",
			FileName: "file.js",
			Output:   []string{"const foo = /./\n;[...arrayLike].forEach(doSomething)"},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-from", msgArrayFrom)},
		},
		{
			Code:     "const foo = /./g\nArray.from(arrayLike).forEach(doSomething)",
			FileName: "file.js",
			Output:   []string{"const foo = /./g\n;[...arrayLike].forEach(doSomething)"},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-from", msgArrayFrom)},
		},
		{
			Code:     "const foo = bar\nArray.from(arrayLike).forEach(doSomething)",
			FileName: "file.js",
			Output:   []string{"const foo = bar\n;[...arrayLike].forEach(doSomething)"},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-from", msgArrayFrom)},
		},
		{
			Code:     "const foo = bar.baz\nArray.from(arrayLike).forEach(doSomething)",
			FileName: "file.js",
			Output:   []string{"const foo = bar.baz\n;[...arrayLike].forEach(doSomething)"},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-from", msgArrayFrom)},
		},
		{
			Code:     "function* foo() {\n\tyield Array.from(arrayLike).forEach(doSomething)\n}",
			FileName: "file.js",
			Output:   []string{"function* foo() {\n\tyield [...arrayLike].forEach(doSomething)\n}"},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-from", msgArrayFrom)},
		},
		{
			Code:     "const foo = `bar`\nArray.from(arrayLike).forEach(doSomething)",
			FileName: "file.js",
			Output:   []string{"const foo = `bar`\n;[...arrayLike].forEach(doSomething)"},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-from", msgArrayFrom)},
		},
		{
			Code:     "const foo = [];\nArray.from(arrayLike).forEach(doSomething)",
			FileName: "file.js",
			Output:   []string{"const foo = [];\n[...arrayLike].forEach(doSomething)"},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-from", msgArrayFrom)},
		},
		{
			Code:     "for (const key of Array.from(arrayLike)) {\n}",
			FileName: "file.js",
			Output:   []string{"for (const key of [...arrayLike]) {\n}"},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-from", msgArrayFrom)},
		},
		{
			Code:     "for (const key in Array.from(arrayLike)) {\n}",
			FileName: "file.js",
			Output:   []string{"for (const key in [...arrayLike]) {\n}"},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-from", msgArrayFrom)},
		},
		{
			Code:     "const foo = `${Array.from(arrayLike)}`",
			FileName: "file.js",
			Output:   []string{"const foo = `${[...arrayLike]}`"},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-from", msgArrayFrom)},
		},
		{
			Code:     "async function foo(){\n\treturn await Array.from(arrayLike)\n}",
			FileName: "file.js",
			Output:   []string{"async function foo(){\n\treturn await [...arrayLike]\n}"},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-from", msgArrayFrom)},
		},
		{
			Code:     "foo()\nArray.from(arrayLike).forEach(doSomething)",
			FileName: "file.js",
			Output:   []string{"foo()\n;[...arrayLike].forEach(doSomething)"},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-from", msgArrayFrom)},
		},
		{
			Code:     "const foo = {}\nArray.from(arrayLike).forEach(doSomething)",
			FileName: "file.js",
			Output:   []string{"const foo = {}\n;[...arrayLike].forEach(doSomething)"},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-from", msgArrayFrom)},
		},
		{
			Code:     `(Array).from(foo)`,
			FileName: "file.js",
			Output:   []string{`[...foo]`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-from", msgArrayFrom)},
		},
		{
			Code:     `(Array.from)(foo)`,
			FileName: "file.js",
			Output:   []string{`[...foo]`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-from", msgArrayFrom)},
		},
		{
			Code:     `((Array).from)(foo)`,
			FileName: "file.js",
			Output:   []string{`[...foo]`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-from", msgArrayFrom)},
		},
		{
			Code:     `(Array).from((0, foo))`,
			FileName: "file.js",
			Output:   []string{`[...(0, foo)]`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-from", msgArrayFrom)},
		},
		{
			Code:     `(Array.from)((0, foo))`,
			FileName: "file.js",
			Output:   []string{`[...(0, foo)]`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-from", msgArrayFrom)},
		},
		{
			Code:     `((Array).from)((0, foo))`,
			FileName: "file.js",
			Output:   []string{`[...(0, foo)]`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-from", msgArrayFrom)},
		},
		{
			Code:     `Array.from(a ? b : c)`,
			FileName: "file.js",
			Output:   []string{`[...a ? b : c]`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-from", msgArrayFrom)},
		},
		{
			Code:     `Array.from((0, a))`,
			FileName: "file.js",
			Output:   []string{`[...(0, a)]`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-from", msgArrayFrom)},
		},
		{
			Code:     `Array.from([...iterator.toArray(), ...other])`,
			FileName: "file.js",
			Output:   []string{`[...iterator.toArray(), ...other]`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-from", msgArrayFrom)},
		},
		{
			Code:     `Array.from([1])`,
			FileName: "file.js",
			Output:   []string{`[1]`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-from", msgArrayFrom)},
		},
		{
			Code:     `Array.from(new Map([["a", 1]]))`,
			FileName: "file.js",
			Output:   []string{`[...new Map([["a", 1]])]`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-from", msgArrayFrom)},
		},
		{
			Code:     `Array.from([1,,3])`,
			FileName: "file.js",
			Output:   []string{`[...[1,,3]]`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-from", msgArrayFrom)},
		},
		{
			Code:     `Array.from([,])`,
			FileName: "file.js",
			Output:   []string{`[...[,]]`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-from", msgArrayFrom)},
		},
		{
			Code:     `Array.from([1, , 3, ,])`,
			FileName: "file.js",
			Output:   []string{`[...[1, , 3, ,]]`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-from", msgArrayFrom)},
		},
		{
			Code:     `Array.from((/* keep */ [1]))`,
			FileName: "file.js",
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-from", msgArrayFrom)},
		},
		{
			Code:     `Array.from((/* comment */ foo))`,
			FileName: "file.js",
			Output:   []string{`[...(/* comment */ foo)]`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-from", msgArrayFrom)},
		},
		{
			Code:     `/* 1 */ Array /* 2 */ .from /* 3 */ ( /* 4 */ a /* 5 */,)`,
			FileName: "file.js",
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-from", msgArrayFrom)},
		},
		{
			Code:     `Array.from(/* comment */ foo)`,
			FileName: "file.js",
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-from", msgArrayFrom)},
		},
		{
			Code:     `const a = Array.from('abc');`,
			FileName: "file.js",
			Output:   []string{`const a = [...'abc'];`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-from", msgArrayFrom)},
		},

		// `Array#concat` side-effect suggestions
		{
			Code:     `const values = [1]; JSON.stringify(values.concat([values[0]++]));`,
			FileName: "file.js",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, suggestSpread(`const values = [1]; JSON.stringify([...values, values[0]++]);`)),
			},
		},
		{
			Code:     `const values = [1]; JSON.stringify(values.concat([values.push(2)]));`,
			FileName: "file.js",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, suggestSpread(`const values = [1]; JSON.stringify([...values, values.push(2)]);`)),
			},
		},
		{
			Code:     `const values = [1]; const alias = values; JSON.stringify(values.concat([(alias[0] = 2)]));`,
			FileName: "file.js",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, suggestSpread(`const values = [1]; const alias = values; JSON.stringify([...values, (alias[0] = 2)]);`)),
			},
		},
		{
			Code:     `const values = [1]; JSON.stringify(values.concat([0], [(values[0] = 2)]));`,
			FileName: "file.js",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, suggestSpread(`const values = [1]; JSON.stringify([...values, 0, (values[0] = 2)]);`)),
			},
		},
		{
			Code:     `const values = [1]; function change() { values[0] = 2; return [3]; } JSON.stringify(values.concat([0], change()));`,
			FileName: "file.js",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, suggestSpread(`const values = [1]; function change() { values[0] = 2; return [3]; } JSON.stringify([...values, 0].concat(change()));`)),
			},
		},
		{
			Code:     "const values = [1]; function change() { values[0] = 2; return 3; } JSON.stringify(values.concat([change`value`]));",
			FileName: "file.js",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, suggestSpread("const values = [1]; function change() { values[0] = 2; return 3; } JSON.stringify([...values, change`value`]);")),
			},
		},
		{
			Code:     `const values = [1]; function* generate() { values[0] = 2; yield 3; } const extras = generate(); JSON.stringify(values.concat([...extras]));`,
			FileName: "file.js",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, suggestSpread(`const values = [1]; function* generate() { values[0] = 2; yield 3; } const extras = generate(); JSON.stringify([...values, ...extras]);`)),
			},
		},
		{
			Code:     `const values = [1]; function* generate() { values[0] = 2; yield 3; } const extras = generate(); JSON.stringify(values.concat([0], ...extras));`,
			FileName: "file.js",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, suggestSpread(`const values = [1]; function* generate() { values[0] = 2; yield 3; } const extras = generate(); JSON.stringify([...values, 0].concat(...extras));`)),
			},
		},

		// `Array#concat` autofix & suggestions
		{
			Code:     `[1].concat(2)`,
			FileName: "file.js",
			Output:   []string{`[1, 2]`},
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "array-concat", Message: msgArrayConcat,
				Line: 1, Column: 5, EndLine: 1, EndColumn: 11,
			}},
		},
		{
			Code:     "const object = {value: [2]};\nObject.defineProperty(object, 'value', {get() { return 'bar'; }});\n[1].concat(object.value);",
			FileName: "file.js",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, concatSuggestions(
					"const object = {value: [2]};\nObject.defineProperty(object, 'value', {get() { return 'bar'; }});\n[1, ...object.value];",
					"const object = {value: [2]};\nObject.defineProperty(object, 'value', {get() { return 'bar'; }});\n[1, object.value];",
					"const object = {value: [2]};\nObject.defineProperty(object, 'value', {get() { return 'bar'; }});\n[1, ...(Array.isArray(object.value) ? object.value : [object.value])];",
					"",
				)...),
			},
		},
		{
			Code:     "const object = {value: [1]};\nObject.defineProperty(object, 'value', {get() { return 'bar'; }});\nobject.value.concat(2);",
			FileName: "file.js",
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)},
		},
		{
			Code:     `[1].concat("bar")`,
			FileName: "file.js",
			Output:   []string{`[1, "bar"]`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)},
		},
		{
			Code:     `[1].concat([2, 3])`,
			FileName: "file.js",
			Output:   []string{`[1, 2, 3]`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)},
		},
		{
			Code:     `[1].concat(2,)`,
			FileName: "file.js",
			Output:   []string{`[1, 2]`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)},
		},
		{
			Code:     `[1].concat([2, ...bar],)`,
			FileName: "file.js",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, suggestSpread(`[1, 2, ...bar]`)),
			},
		},
		{
			Code:     `[1,].concat(2)`,
			FileName: "file.js",
			Output:   []string{`[1, 2,]`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)},
		},
		{
			Code:     `[1,].concat([2, 3])`,
			FileName: "file.js",
			Output:   []string{`[1, 2, 3,]`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)},
		},
		{
			Code:     `[1,].concat(2,)`,
			FileName: "file.js",
			Output:   []string{`[1, 2,]`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)},
		},
		{
			Code:     `[1,].concat([2, 3],)`,
			FileName: "file.js",
			Output:   []string{`[1, 2, 3,]`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)},
		},
		// Array(1) single-arg sparse array constructor: reported without autofix/suggestions
		{Code: `Array(1).concat(2)`, FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)}},
		{Code: `new Array(1).concat(2)`, FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)}},
		{Code: `Array(1).concat("bar")`, FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)}},
		{Code: `new Array(1).concat("bar")`, FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)}},
		{
			Code:     `Array().concat("bar")`,
			FileName: "file.js",
			Output:   []string{`[...Array(), "bar"]`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)},
		},
		{
			Code:     `new Array().concat("bar")`,
			FileName: "file.js",
			Output:   []string{`[...new Array(), "bar"]`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)},
		},
		{
			Code:     `Array(1, 2).concat("bar")`,
			FileName: "file.js",
			Output:   []string{`[...Array(1, 2), "bar"]`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)},
		},
		{Code: `globalThis.Array().concat("bar")`, FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)}},
		{Code: `global["Array"]().concat("bar")`, FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)}},
		{Code: `new globalThis["Array"]().concat("bar")`, FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)}},
		{Code: `Array(1).concat()`, FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)}},
		{Code: `new Array(1).concat()`, FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)}},
		{Code: `Array(1).concat(foo)`, FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)}},
		{Code: `new Array(1).concat(foo)`, FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)}},
		{Code: `globalThis.Array(1).concat(2)`, FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)}},
		{Code: `globalThis.Array(1).concat(foo)`, FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)}},
		{Code: `global.Array(1).concat(2)`, FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)}},
		{Code: `globalThis["Array"](1).concat(2)`, FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)}},
		{Code: `global["Array"](1).concat(foo)`, FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)}},
		{Code: `(new globalThis.Array(1)).concat(2)`, FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)}},
		{Code: `(new global.Array(1)).concat(foo)`, FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)}},
		{Code: `(new globalThis["Array"](1)).concat(2)`, FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)}},
		{Code: `(new global["Array"](1)).concat(foo)`, FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)}},
		{Code: `foo.concat(Array(1))`, FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)}},
		{Code: `foo.concat(new Array(1))`, FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)}},
		{Code: `foo.concat(globalThis["Array"](1))`, FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)}},
		{
			Code:     `foo.concat(bar, Array(1))`,
			FileName: "file.js",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, concatSuggestions(
					`[...foo, ...bar].concat(Array(1))`,
					`[...foo, bar].concat(Array(1))`,
					`[...foo, ...(Array.isArray(bar) ? bar : [bar])].concat(Array(1))`,
					"",
				)...),
			},
		},
		{
			Code:     `foo.concat(bar, new Array(1))`,
			FileName: "file.js",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, concatSuggestions(
					`[...foo, ...bar].concat(new Array(1))`,
					`[...foo, bar].concat(new Array(1))`,
					`[...foo, ...(Array.isArray(bar) ? bar : [bar])].concat(new Array(1))`,
					"",
				)...),
			},
		},
		{
			Code:     `foo.concat(bar, globalThis["Array"](1))`,
			FileName: "file.js",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, concatSuggestions(
					`[...foo, ...bar].concat(globalThis["Array"](1))`,
					`[...foo, bar].concat(globalThis["Array"](1))`,
					`[...foo, ...(Array.isArray(bar) ? bar : [bar])].concat(globalThis["Array"](1))`,
					"",
				)...),
			},
		},
		{Code: `const Buffer = {concat: () => []}; Buffer.concat([buffer]).concat(other)`, FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)}},
		{Code: `const global = {Buffer: {concat: () => []}}; global.Buffer.concat([buffer]).concat(other)`, FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)}},
		{
			Code:     `(( (( (( [1,] )).concat ))( (([2, 3])) ,) ))`,
			FileName: "file.js",
			Output:   []string{`(( (( (( [1, 2, 3,] )) )) ))`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)},
		},
		{
			Code:     `(( (( (( [1,] )).concat ))( (([2, 3])) , bar ) ))`,
			FileName: "file.js",
			Output:   []string{`(( (( (( [1, 2, 3,] )).concat ))( bar ) ))`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)},
		},
		{
			Code:     `foo.concat(2)`,
			FileName: "file.js",
			Output:   []string{`[...foo, 2]`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)},
		},
		{
			Code:     `foo.concat([2, 3])`,
			FileName: "file.js",
			Output:   []string{`[...foo, 2, 3]`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)},
		},
		{
			Code:     `foo.concat(2,)`,
			FileName: "file.js",
			Output:   []string{`[...foo, 2]`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)},
		},
		{
			Code:     `foo.concat([2, 3],)`,
			FileName: "file.js",
			Output:   []string{`[...foo, 2, 3]`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)},
		},
		{
			Code:     `(( (( ((foo)).concat ))( (([2, 3])) ,) ))`,
			FileName: "file.js",
			Output:   []string{`(( (( [...((foo)), 2, 3] )) ))`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)},
		},
		{
			Code:     `(( (( ((foo)).concat ))( (([2, 3])) , bar ) ))`,
			FileName: "file.js",
			Output:   []string{`(( (( [...((foo)), 2, 3].concat ))( bar ) ))`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)},
		},
		{
			Code:     "bar()\nfoo.concat(2)",
			FileName: "file.js",
			Output:   []string{"bar()\n;[...foo, 2]"},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)},
		},
		{Code: `const foo = foo.concat(2)`, FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)}},
		{Code: `const foo = () => foo.concat(2)`, FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)}},
		{
			Code:     "const five = 2 + 3;\nfoo.concat(five);",
			FileName: "file.js",
			Output:   []string{"const five = 2 + 3;\n[...foo, five];"},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)},
		},
		{
			Code:     "const array = [2 + 3];\nfoo.concat(array);",
			FileName: "file.js",
			Output:   []string{"const array = [2 + 3];\n[...foo, ...array];"},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)},
		},
		{
			Code:     `foo.concat([bar])`,
			FileName: "file.js",
			Output:   []string{`[...foo, bar]`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)},
		},
		{
			Code:     `foo.concat(bar)`,
			FileName: "file.js",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, concatSuggestions(
					`[...foo, ...bar]`,
					`[...foo, bar]`,
					`[...foo, ...(Array.isArray(bar) ? bar : [bar])]`,
					"",
				)...),
			},
		},
		{
			Code:     `Array.from(set).concat([2, 3])`,
			FileName: "file.js",
			Output:   []string{`[...set].concat([2, 3])`, `[...set, 2, 3]`},
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat),
				errOf("array-from", msgArrayFrom),
			},
		},
		{
			Code:     `Array.from(set).concat("bar")`,
			FileName: "file.js",
			Output:   []string{`[...set].concat("bar")`, `[...set, "bar"]`},
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-from", msgArrayFrom),
			},
		},
		{
			Code:     `foo.concat([2, 3]).concat(4)`,
			FileName: "file.js",
			Output:   []string{`[...foo, 2, 3].concat(4)`, `[...foo, 2, 3, 4]`},
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat),
				errOf("array-concat", msgArrayConcat),
			},
		},
		{
			Code:     `foo.concat(2, 3)`,
			FileName: "file.js",
			Output:   []string{`[...foo, 2, 3]`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)},
		},
		{
			Code:     `foo.concat(2, bar)`,
			FileName: "file.js",
			Output:   []string{`[...foo, 2].concat(bar)`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)},
		},
		{
			Code:     `[...foo, 2].concat(bar)`,
			FileName: "file.js",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, concatSuggestions(
					`[...foo, 2, ...bar]`,
					`[...foo, 2, bar]`,
					`[...foo, 2, ...(Array.isArray(bar) ? bar : [bar])]`,
					"",
				)...),
			},
		},
		{
			Code:     `let sortedScores = scores.concat().sort((a, b) => b[0] - a[0]);`,
			FileName: "file.js",
			Output:   []string{`let sortedScores = [...scores].sort((a, b) => b[0] - a[0]);`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)},
		},
		{
			Code:     `foo.concat(bar, 2, 3)`,
			FileName: "file.js",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, concatSuggestions(
					`[...foo, ...bar, 2, 3]`,
					`[...foo, bar, 2, 3]`,
					`[...foo, ...(Array.isArray(bar) ? bar : [bar]), 2, 3]`,
					"",
				)...),
			},
		},
		{
			Code:     `foo.concat(bar, 2, 3, baz)`,
			FileName: "file.js",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, concatSuggestions(
					`[...foo, ...bar, 2, 3].concat(baz)`,
					`[...foo, bar, 2, 3].concat(baz)`,
					`[...foo, ...(Array.isArray(bar) ? bar : [bar]), 2, 3].concat(baz)`,
					`[...foo, ...bar, 2, 3, ...baz]`,
				)...),
			},
		},
		// Parentheses & side-effect in concat suggestions
		{
			Code:     `async function a() {return [].concat(await bar)}`,
			FileName: "file.js",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, concatSuggestions(
					`async function a() {return [...await bar]}`,
					`async function a() {return [await bar]}`,
					"",
					"",
				)...),
			},
		},
		{
			Code:     `async function a() {return [].concat((0, bar))}`,
			FileName: "file.js",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, concatSuggestions(
					`async function a() {return [...(0, bar)]}`,
					`async function a() {return [(0, bar)]}`,
					`async function a() {return [...(Array.isArray((0, bar)) ? (0, bar) : [(0, bar)])]}`,
					"",
				)...),
			},
		},
		{
			Code:     `async function a() {return [].concat(((await bar)))}`,
			FileName: "file.js",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, concatSuggestions(
					`async function a() {return [...((await bar))]}`,
					`async function a() {return [((await bar))]}`,
					"",
					"",
				)...),
			},
		},
		{
			Code:     `foo.concat((0, 1))`,
			FileName: "file.js",
			Output:   []string{`[...foo, (0, 1)]`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)},
		},
		{
			Code:     `async function a() {return (await bar).concat(1)}`,
			FileName: "file.js",
			Output:   []string{`async function a() {return [...(await bar), 1]}`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)},
		},
		{
			Code:     `[].concat(...bar)`,
			FileName: "file.js",
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)},
		},
		// Holes preservation
		{
			Code:     `[].concat([,], [])`,
			FileName: "file.js",
			Output:   []string{`[,]`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)},
		},
		{
			Code:     `[,].concat([,], [,])`,
			FileName: "file.js",
			Output:   []string{`[, , ,]`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)},
		},
		{
			Code:     `[,].concat([,,], [,])`,
			FileName: "file.js",
			Output:   []string{`[, ,, ,]`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)},
		},
		{
			Code:     `[,].concat([,], [,,])`,
			FileName: "file.js",
			Output:   []string{`[, , ,,]`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)},
		},
		{
			Code:     `[1].concat([2,], [3,])`,
			FileName: "file.js",
			Output:   []string{`[1, 2, 3,]`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)},
		},
		{
			Code:     `[1].concat([2,,], [3,,])`,
			FileName: "file.js",
			Output:   []string{`[1, 2,, 3,,]`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)},
		},
		{
			Code:     `[1,].concat([2,], [3,])`,
			FileName: "file.js",
			Output:   []string{`[1, 2, 3,]`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)},
		},
		{
			Code:     `[1,].concat([2,,], [3,,])`,
			FileName: "file.js",
			Output:   []string{`[1, 2,, 3,,]`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)},
		},
		{
			Code:     `[].concat([], [])`,
			FileName: "file.js",
			Output:   []string{`[]`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)},
		},
		{
			Code:     "const EMPTY_STRING = \"\"\nconst EMPTY_STRING_IN_ARRAY = \"\"\nconst EMPTY_STRING_IN_ARRAY_OF_ARRAY = \"\"\nconst array = [].concat(\n\tundefined,\n\tnull,\n\tEMPTY_STRING,\n\tfalse,\n\t0,\n\t[EMPTY_STRING_IN_ARRAY],\n\t[[EMPTY_STRING_IN_ARRAY_OF_ARRAY]]\n)",
			FileName: "file.js",
			Output:   []string{"const EMPTY_STRING = \"\"\nconst EMPTY_STRING_IN_ARRAY = \"\"\nconst EMPTY_STRING_IN_ARRAY_OF_ARRAY = \"\"\nconst array = [undefined, null, EMPTY_STRING, false, 0, EMPTY_STRING_IN_ARRAY, [EMPTY_STRING_IN_ARRAY_OF_ARRAY]]"},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)},
		},
		{
			Code:     `[].concat((a.b.c), 2)`,
			FileName: "file.js",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, concatSuggestions(
					`[...(a.b.c), 2]`,
					`[(a.b.c), 2]`,
					`[...(Array.isArray((a.b.c)) ? (a.b.c) : [(a.b.c)]), 2]`,
					"",
				)...),
			},
		},
		{
			Code:     `[].concat(a.b(), 2)`,
			FileName: "file.js",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, concatSuggestions(
					`[...a.b(), 2]`,
					`[a.b(), 2]`,
					"",
					"",
				)...),
			},
		},
		{
			Code:     `foo.concat(bar, 2, [3, 4], baz, 5, [6, 7])`,
			FileName: "file.js",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, concatSuggestions(
					`[...foo, ...bar, 2, 3, 4].concat(baz, 5, [6, 7])`,
					`[...foo, bar, 2, 3, 4].concat(baz, 5, [6, 7])`,
					`[...foo, ...(Array.isArray(bar) ? bar : [bar]), 2, 3, 4].concat(baz, 5, [6, 7])`,
					`[...foo, ...bar, 2, 3, 4, ...baz, 5, 6, 7]`,
				)...),
			},
		},
		{
			Code:     `foo.concat(bar, 2, 3, ...baz)`,
			FileName: "file.js",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, concatSuggestions(
					`[...foo, ...bar, 2, 3].concat(...baz)`,
					`[...foo, bar, 2, 3].concat(...baz)`,
					`[...foo, ...(Array.isArray(bar) ? bar : [bar]), 2, 3].concat(...baz)`,
					"",
				)...),
			},
		},
		{Code: `notClass.concat(1)`, FileName: "file.js", Output: []string{`[...notClass, 1]`}, Errors: []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)}},
		{Code: `_A.concat(1)`, FileName: "file.js", Output: []string{`[..._A, 1]`}, Errors: []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)}},
		{Code: `FOO.concat(1)`, FileName: "file.js", Output: []string{`[...FOO, 1]`}, Errors: []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)}},
		{Code: `A.concat(1)`, FileName: "file.js", Output: []string{`[...A, 1]`}, Errors: []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)}},
		{Code: `Foo.x.concat(1)`, FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)}},

		// Semicolon safety in embedded statements
		{Code: `if (test) foo.concat(1)`, FileName: "file.js", Output: []string{`if (test) [...foo, 1]`}, Errors: []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)}},
		{Code: `if (test) {} else foo.concat(1)`, FileName: "file.js", Output: []string{`if (test) {} else [...foo, 1]`}, Errors: []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)}},
		{Code: `for (;;) foo.concat(1)`, FileName: "file.js", Output: []string{`for (;;) [...foo, 1]`}, Errors: []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)}},
		{Code: `for (a in b) foo.concat(1)`, FileName: "file.js", Output: []string{`for (a in b) [...foo, 1]`}, Errors: []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)}},
		{Code: `for (const a of b) foo.concat(1)`, FileName: "file.js", Output: []string{`for (const a of b) [...foo, 1]`}, Errors: []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)}},
		{Code: `while (test) foo.concat(1)`, FileName: "file.js", Output: []string{`while (test) [...foo, 1]`}, Errors: []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)}},
		{Code: `do foo.concat(1); while (test)`, FileName: "file.js", Output: []string{`do [...foo, 1]; while (test)`}, Errors: []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)}},
		{
			Code:            `with (foo) foo.concat(1)`,
			FileName:        "file.js",
			LanguageOptions: rule.LanguageOptions{SourceType: "script"},
			Output:          []string{`with (foo) [...foo, 1]`},
			Errors:          []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)},
		},
		{
			Code:     "const baz = [2];\ncall(foo, ...[bar].concat(baz));",
			FileName: "file.js",
			Output:   []string{"const baz = [2];\ncall(foo, ...[bar, ...baz]);"},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)},
		},

		// Concat comments
		{Code: `foo.concat((/* keep */ [1]))`, FileName: "file.js", Output: []string{`[...foo, ...(/* keep */ [1])]`}, Errors: []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)}},
		{Code: `[1].concat([/* keep */ 2])`, FileName: "file.js", Output: []string{`[1, /* keep */ 2]`}, Errors: []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)}},
		{Code: `[1].concat([2, /* keep */], [3])`, FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)}},
		{Code: `foo.concat((/* keep */ []))`, FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)}},
		{Code: `foo.concat([/* keep */])`, FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)}},
		{Code: `foo.concat([1], /* keep */ bar)`, FileName: "file.js", Output: []string{`[...foo, 1].concat(/* keep */ bar)`}, Errors: []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)}},
		{Code: `foo.concat(/* keep */ [1], bar)`, FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)}},
		{Code: "foo.concat(\n\t// keep\n\t[1],\n\tbar,\n)", FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)}},
		{Code: "foo.concat(\n\t// keep\n\t[1],\n)", FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)}},
		{Code: `foo/* keep */.concat([1], bar)`, FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)}},
		{Code: `foo.concat(/* keep */ [1])`, FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)}},
		{Code: `foo/* keep */.concat([1])`, FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)}},
		{Code: `[1].concat(/* comment */ 2)`, FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)}},
		{Code: "[1].concat(\n\t// eslint-disable-next-line no-restricted-syntax\n\t[2, 3],\n)", FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)}},

		// `Array.isArray` control flow negative / write-before-node cases
		{
			Code:     `if (Array.isArray(foo)) { foo.concat(bar); }`,
			FileName: "file.js",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, concatSuggestions(
					`if (Array.isArray(foo)) { [...foo, ...bar]; }`,
					`if (Array.isArray(foo)) { [...foo, bar]; }`,
					`if (Array.isArray(foo)) { [...foo, ...(Array.isArray(bar) ? bar : [bar])]; }`,
					"",
				)...),
			},
		},
		{
			Code:     `const Array = {isArray: () => false}; if (!Array.isArray(foo)) { foo.concat(bar); }`,
			FileName: "file.js",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, concatSuggestions(
					`const Array = {isArray: () => false}; if (!Array.isArray(foo)) { [...foo, ...bar]; }`,
					`const Array = {isArray: () => false}; if (!Array.isArray(foo)) { [...foo, bar]; }`,
					`const Array = {isArray: () => false}; if (!Array.isArray(foo)) { [...foo, ...(Array.isArray(bar) ? bar : [bar])]; }`,
					"",
				)...),
			},
		},
		{
			Code:     `if (!Array.isArray(foo)) { const foo = []; foo.concat(bar); }`,
			FileName: "file.js",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, concatSuggestions(
					`if (!Array.isArray(foo)) { const foo = []; [...foo, ...bar]; }`,
					`if (!Array.isArray(foo)) { const foo = []; [...foo, bar]; }`,
					`if (!Array.isArray(foo)) { const foo = []; [...foo, ...(Array.isArray(bar) ? bar : [bar])]; }`,
					"",
				)...),
			},
		},
		{
			Code:     `if (!Array.isArray(foo)) { foo = []; foo.concat(bar); }`,
			FileName: "file.js",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, concatSuggestions(
					`if (!Array.isArray(foo)) { foo = []; [...foo, ...bar]; }`,
					`if (!Array.isArray(foo)) { foo = []; [...foo, bar]; }`,
					`if (!Array.isArray(foo)) { foo = []; [...foo, ...(Array.isArray(bar) ? bar : [bar])]; }`,
					"",
				)...),
			},
		},
		{
			Code:     `let foo; if (!Array.isArray(foo)) { foo = []; foo.concat(bar); }`,
			FileName: "file.js",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, concatSuggestions(
					`let foo; if (!Array.isArray(foo)) { foo = []; [...foo, ...bar]; }`,
					`let foo; if (!Array.isArray(foo)) { foo = []; [...foo, bar]; }`,
					`let foo; if (!Array.isArray(foo)) { foo = []; [...foo, ...(Array.isArray(bar) ? bar : [bar])]; }`,
					"",
				)...),
			},
		},
		{
			Code:     `function f(foo) { if (!Array.isArray(foo)) { var foo = []; foo.concat(bar); } }`,
			FileName: "file.js",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, concatSuggestions(
					`function f(foo) { if (!Array.isArray(foo)) { var foo = []; [...foo, ...bar]; } }`,
					`function f(foo) { if (!Array.isArray(foo)) { var foo = []; [...foo, bar]; } }`,
					`function f(foo) { if (!Array.isArray(foo)) { var foo = []; [...foo, ...(Array.isArray(bar) ? bar : [bar])]; } }`,
					"",
				)...),
			},
		},
		{Code: `let object = {foo: maybe}; if (!Array.isArray(object.foo)) { object = {foo: []}; object.foo.concat(bar); }`, FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)}},
		{Code: `let object = {foo: maybe}; if (!Array.isArray(object.foo)) { object["foo"] = []; object.foo.concat(bar); }`, FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)}},
		{Code: `const key = "foo"; let object = {foo: maybe}; if (!Array.isArray(object.foo)) { object[key] = []; object.foo.concat(bar); }`, FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)}},
		{Code: `let object = {foo: maybe}; if (!Array.isArray(object.foo)) { object[key] = []; object.foo.concat(bar); }`, FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)}},
		{
			Code:     `let foo; if (!Array.isArray(foo)) { [foo] = [[]]; foo.concat(bar); }`,
			FileName: "file.js",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, concatSuggestions(
					`let foo; if (!Array.isArray(foo)) { [foo] = [[]]; [...foo, ...bar]; }`,
					`let foo; if (!Array.isArray(foo)) { [foo] = [[]]; [...foo, bar]; }`,
					`let foo; if (!Array.isArray(foo)) { [foo] = [[]]; [...foo, ...(Array.isArray(bar) ? bar : [bar])]; }`,
					"",
				)...),
			},
		},
		{Code: `const object = {foo: maybe}; if (!Array.isArray(object.foo)) { const object = {foo: []}; object.foo.concat(bar); }`, FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)}},
		{Code: `if (!Array.isArray(object.foo)) { object.foo = []; object.foo.concat(bar); }`, FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)}},
		{
			Code:     `let foo; if (!Array.isArray(foo)) { callbacks.push(() => foo.concat(bar)); }`,
			FileName: "file.js",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, concatSuggestions(
					`let foo; if (!Array.isArray(foo)) { callbacks.push(() => [...foo, ...bar]); }`,
					`let foo; if (!Array.isArray(foo)) { callbacks.push(() => [...foo, bar]); }`,
					`let foo; if (!Array.isArray(foo)) { callbacks.push(() => [...foo, ...(Array.isArray(bar) ? bar : [bar])]); }`,
					"",
				)...),
			},
		},
		{
			Code:     `if (Array.isArray(other)) {} else { value.concat(other); }`,
			FileName: "file.js",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, concatSuggestions(
					`if (Array.isArray(other)) {} else { [...value, ...other]; }`,
					`if (Array.isArray(other)) {} else { [...value, other]; }`,
					`if (Array.isArray(other)) {} else { [...value, ...(Array.isArray(other) ? other : [other])]; }`,
					"",
				)...),
			},
		},
		{
			Code:     `if (!Array.isArray(foo)) { const {bar} = baz; foo.concat(value); }`,
			FileName: "file.js",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, concatSuggestions(
					`if (!Array.isArray(foo)) { const {bar} = baz; [...foo, ...value]; }`,
					`if (!Array.isArray(foo)) { const {bar} = baz; [...foo, value]; }`,
					`if (!Array.isArray(foo)) { const {bar} = baz; [...foo, ...(Array.isArray(value) ? value : [value])]; }`,
					"",
				)...),
			},
		},
		{
			Code:     `if (Array.isArray(foo)) { foo.concat(value); } else {}`,
			FileName: "file.js",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, concatSuggestions(
					`if (Array.isArray(foo)) { [...foo, ...value]; } else {}`,
					`if (Array.isArray(foo)) { [...foo, value]; } else {}`,
					`if (Array.isArray(foo)) { [...foo, ...(Array.isArray(value) ? value : [value])]; } else {}`,
					"",
				)...),
			},
		},

		// TypeScript concat cases
		{
			Code:     `function foo(array: string[]) { array.concat(item); }`,
			FileName: "file.ts",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, concatSuggestions(
					`function foo(array: string[]) { [...array, ...item]; }`,
					`function foo(array: string[]) { [...array, item]; }`,
					`function foo(array: string[]) { [...array, ...(Array.isArray(item) ? item : [item])]; }`,
					"",
				)...),
			},
		},
		{
			Code:     `function foo(array: string[]) { array.concat("item"); }`,
			FileName: "file.ts",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, suggestSpread(`function foo(array: string[]) { [...array, "item"]; }`)),
			},
		},
		{Code: `(Array(1) as number[]).concat(2);`, FileName: "file.ts", Errors: []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)}},
		{Code: `(Array(1)!).concat(foo);`, FileName: "file.ts", Errors: []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)}},
		{Code: `(<number[]>Array(1)).concat(2);`, FileName: "file.ts", Errors: []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)}},
		{Code: `(Array(1) satisfies number[]).concat(2);`, FileName: "file.ts", Errors: []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)}},
		{
			Code:     `declare const Items: string[]; Items.concat(item);`,
			FileName: "file.ts",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, concatSuggestions(
					`declare const Items: string[]; [...Items, ...item];`,
					`declare const Items: string[]; [...Items, item];`,
					`declare const Items: string[]; [...Items, ...(Array.isArray(item) ? item : [item])];`,
					"",
				)...),
			},
		},
		{
			Code:     `function foo(array: readonly string[]) { array.concat(item); }`,
			FileName: "file.ts",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, concatSuggestions(
					`function foo(array: readonly string[]) { [...array, ...item]; }`,
					`function foo(array: readonly string[]) { [...array, item]; }`,
					`function foo(array: readonly string[]) { [...array, ...(Array.isArray(item) ? item : [item])]; }`,
					"",
				)...),
			},
		},
		{
			Code:     `function foo(array: [string, string]) { array.concat(item); }`,
			FileName: "file.ts",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, concatSuggestions(
					`function foo(array: [string, string]) { [...array, ...item]; }`,
					`function foo(array: [string, string]) { [...array, item]; }`,
					`function foo(array: [string, string]) { [...array, ...(Array.isArray(item) ? item : [item])]; }`,
					"",
				)...),
			},
		},
		{
			Code:     `function foo(array: Array<string>) { array.concat(item); }`,
			FileName: "file.ts",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, concatSuggestions(
					`function foo(array: Array<string>) { [...array, ...item]; }`,
					`function foo(array: Array<string>) { [...array, item]; }`,
					`function foo(array: Array<string>) { [...array, ...(Array.isArray(item) ? item : [item])]; }`,
					"",
				)...),
			},
		},
		{
			Code:     `function foo(array: ReadonlyArray<string>) { array.concat(item); }`,
			FileName: "file.ts",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, concatSuggestions(
					`function foo(array: ReadonlyArray<string>) { [...array, ...item]; }`,
					`function foo(array: ReadonlyArray<string>) { [...array, item]; }`,
					`function foo(array: ReadonlyArray<string>) { [...array, ...(Array.isArray(item) ? item : [item])]; }`,
					"",
				)...),
			},
		},
		{
			Code:     `type Strings = string[]; function foo(array: Strings) { array.concat(item); }`,
			FileName: "file.ts",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, concatSuggestions(
					`type Strings = string[]; function foo(array: Strings) { [...array, ...item]; }`,
					`type Strings = string[]; function foo(array: Strings) { [...array, item]; }`,
					`type Strings = string[]; function foo(array: Strings) { [...array, ...(Array.isArray(item) ? item : [item])]; }`,
					"",
				)...),
			},
		},
		{
			Code:     `function foo<ArrayType extends string[]>(array: ArrayType) { array.concat(item); }`,
			FileName: "file.ts",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, concatSuggestions(
					`function foo<ArrayType extends string[]>(array: ArrayType) { [...array, ...item]; }`,
					`function foo<ArrayType extends string[]>(array: ArrayType) { [...array, item]; }`,
					`function foo<ArrayType extends string[]>(array: ArrayType) { [...array, ...(Array.isArray(item) ? item : [item])]; }`,
					"",
				)...),
			},
		},
		{
			Code:     `interface ApolloLink { concat(next: ApolloLink): ApolloLink; } function foo(value: string[] | ApolloLink) { value.concat(item); }`,
			FileName: "file.ts",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, concatSuggestions(
					`interface ApolloLink { concat(next: ApolloLink): ApolloLink; } function foo(value: string[] | ApolloLink) { [...value, ...item]; }`,
					`interface ApolloLink { concat(next: ApolloLink): ApolloLink; } function foo(value: string[] | ApolloLink) { [...value, item]; }`,
					`interface ApolloLink { concat(next: ApolloLink): ApolloLink; } function foo(value: string[] | ApolloLink) { [...value, ...(Array.isArray(item) ? item : [item])]; }`,
					"",
				)...),
			},
		},
		{
			Code:     `import type {Strings} from "./types"; declare const array: Strings; array.concat(item);`,
			FileName: "file.ts",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, concatSuggestions(
					`import type {Strings} from "./types"; declare const array: Strings; [...array, ...item];`,
					`import type {Strings} from "./types"; declare const array: Strings; [...array, item];`,
					`import type {Strings} from "./types"; declare const array: Strings; [...array, ...(Array.isArray(item) ? item : [item])];`,
					"",
				)...),
			},
		},
		{
			Code:     `function foo<T>(value: T) { value.concat(item); }`,
			FileName: "file.ts",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, concatSuggestions(
					`function foo<T>(value: T) { [...value, ...item]; }`,
					`function foo<T>(value: T) { [...value, item]; }`,
					`function foo<T>(value: T) { [...value, ...(Array.isArray(item) ? item : [item])]; }`,
					"",
				)...),
			},
		},
		{
			Code:     `type ApolloLink = unknown; declare const link: ApolloLink; link.concat(next);`,
			FileName: "file.ts",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, concatSuggestions(
					`type ApolloLink = unknown; declare const link: ApolloLink; [...link, ...next];`,
					`type ApolloLink = unknown; declare const link: ApolloLink; [...link, next];`,
					`type ApolloLink = unknown; declare const link: ApolloLink; [...link, ...(Array.isArray(next) ? next : [next])];`,
					"",
				)...),
			},
		},
		{
			Code:     `function foo<ApolloLink>(link: ApolloLink) { link.concat(next); }`,
			FileName: "file.ts",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, concatSuggestions(
					`function foo<ApolloLink>(link: ApolloLink) { [...link, ...next]; }`,
					`function foo<ApolloLink>(link: ApolloLink) { [...link, next]; }`,
					`function foo<ApolloLink>(link: ApolloLink) { [...link, ...(Array.isArray(next) ? next : [next])]; }`,
					"",
				)...),
			},
		},
		{
			Code:     `namespace Apollo { export type ApolloLink = unknown; } declare const link: Apollo.ApolloLink; link.concat(next);`,
			FileName: "file.ts",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, concatSuggestions(
					`namespace Apollo { export type ApolloLink = unknown; } declare const link: Apollo.ApolloLink; [...link, ...next];`,
					`namespace Apollo { export type ApolloLink = unknown; } declare const link: Apollo.ApolloLink; [...link, next];`,
					`namespace Apollo { export type ApolloLink = unknown; } declare const link: Apollo.ApolloLink; [...link, ...(Array.isArray(next) ? next : [next])];`,
					"",
				)...),
			},
		},
		{
			Code:     `namespace Apollo { export namespace Types { export type ApolloLink = unknown; } } declare const link: Apollo.Types.ApolloLink; link.concat(next);`,
			FileName: "file.ts",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, concatSuggestions(
					`namespace Apollo { export namespace Types { export type ApolloLink = unknown; } } declare const link: Apollo.Types.ApolloLink; [...link, ...next];`,
					`namespace Apollo { export namespace Types { export type ApolloLink = unknown; } } declare const link: Apollo.Types.ApolloLink; [...link, next];`,
					`namespace Apollo { export namespace Types { export type ApolloLink = unknown; } } declare const link: Apollo.Types.ApolloLink; [...link, ...(Array.isArray(next) ? next : [next])];`,
					"",
				)...),
			},
		},
		{
			Code:     `type Strings = ReturnType<() => string[]>; declare const array: Strings; array.concat(item);`,
			FileName: "file.ts",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, concatSuggestions(
					`type Strings = ReturnType<() => string[]>; declare const array: Strings; [...array, ...item];`,
					`type Strings = ReturnType<() => string[]>; declare const array: Strings; [...array, item];`,
					`type Strings = ReturnType<() => string[]>; declare const array: Strings; [...array, ...(Array.isArray(item) ? item : [item])];`,
					"",
				)...),
			},
		},
		{
			Code:     `declare function getArray(): string[]; const array = getArray(); array.concat(item);`,
			FileName: "file.ts",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, concatSuggestions(
					`declare function getArray(): string[]; const array = getArray(); [...array, ...item];`,
					`declare function getArray(): string[]; const array = getArray(); [...array, item];`,
					`declare function getArray(): string[]; const array = getArray(); [...array, ...(Array.isArray(item) ? item : [item])];`,
					"",
				)...),
			},
		},
		{
			Code:     "function copy() {\r\n  return values.concat([2]);\r\n}",
			FileName: "file.js",
			Output:   []string{"function copy() {\r\n  return [...values, 2];\r\n}"},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)},
		},
		{
			Code:     `render(<div>{values.concat([2])}</div>);`,
			FileName: "file.jsx",
			Output:   []string{`render(<div>{[...values, 2]}</div>);`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)},
		},
		{
			Code:     `(values as number[]).concat([2]);`,
			FileName: "file.ts",
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat, suggestSpread(`[...(values as number[]), 2];`))},
		},
		{
			Code:     `(<number[]>values).concat([2]);`,
			FileName: "file.ts",
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat, suggestSpread(`[...(<number[]>values), 2];`))},
		},
		{
			Code:     `(values satisfies number[]).concat([2]);`,
			FileName: "file.ts",
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat, suggestSpread(`[...(values satisfies number[]), 2];`))},
		},
		{
			Code:     `values!.concat([2], tail);`,
			FileName: "file.ts",
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat, suggestSpread(`[...values!, 2].concat(tail);`))},
		},

		// Receiver-array-state edge cases in TS
		{
			Code:     `import Link from "link"; function foo(link: Link) { link.concat(next); }`,
			FileName: "file.ts",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, concatSuggestions(
					`import Link from "link"; function foo(link: Link) { [...link, ...next]; }`,
					`import Link from "link"; function foo(link: Link) { [...link, next]; }`,
					`import Link from "link"; function foo(link: Link) { [...link, ...(Array.isArray(next) ? next : [next])]; }`,
					"",
				)...),
			},
		},
		{
			Code:     `const Foo = 1; function foo(value: Foo) { value.concat(other); }`,
			FileName: "file.ts",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, concatSuggestions(
					`const Foo = 1; function foo(value: Foo) { [...value, ...other]; }`,
					`const Foo = 1; function foo(value: Foo) { [...value, other]; }`,
					`const Foo = 1; function foo(value: Foo) { [...value, ...(Array.isArray(other) ? other : [other])]; }`,
					"",
				)...),
			},
		},
		{
			Code:     `function foo(value: string[] | number[]) { value.concat(other); }`,
			FileName: "file.ts",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, concatSuggestions(
					`function foo(value: string[] | number[]) { [...value, ...other]; }`,
					`function foo(value: string[] | number[]) { [...value, other]; }`,
					`function foo(value: string[] | number[]) { [...value, ...(Array.isArray(other) ? other : [other])]; }`,
					"",
				)...),
			},
		},
		{
			Code:     `function foo(value: string[] & Foo) { value.concat(other); }`,
			FileName: "file.ts",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, concatSuggestions(
					`function foo(value: string[] & Foo) { [...value, ...other]; }`,
					`function foo(value: string[] & Foo) { [...value, other]; }`,
					`function foo(value: string[] & Foo) { [...value, ...(Array.isArray(other) ? other : [other])]; }`,
					"",
				)...),
			},
		},
		{
			Code:     `function foo(value: Foo.Bar) { value.concat(other); }`,
			FileName: "file.ts",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, concatSuggestions(
					`function foo(value: Foo.Bar) { [...value, ...other]; }`,
					`function foo(value: Foo.Bar) { [...value, other]; }`,
					`function foo(value: Foo.Bar) { [...value, ...(Array.isArray(other) ? other : [other])]; }`,
					"",
				)...),
			},
		},
		{
			Code:     `function foo(link: Unknown.ApolloLink) { link.concat(next); }`,
			FileName: "file.ts",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, concatSuggestions(
					`function foo(link: Unknown.ApolloLink) { [...link, ...next]; }`,
					`function foo(link: Unknown.ApolloLink) { [...link, next]; }`,
					`function foo(link: Unknown.ApolloLink) { [...link, ...(Array.isArray(next) ? next : [next])]; }`,
					"",
				)...),
			},
		},
		{
			Code:     `type A = B; type B = A; function foo(value: A) { value.concat(other); }`,
			FileName: "file.ts",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, concatSuggestions(
					`type A = B; type B = A; function foo(value: A) { [...value, ...other]; }`,
					`type A = B; type B = A; function foo(value: A) { [...value, other]; }`,
					`type A = B; type B = A; function foo(value: A) { [...value, ...(Array.isArray(other) ? other : [other])]; }`,
					"",
				)...),
			},
		},
		{
			Code:     `declare const value: any; value.concat(other);`,
			FileName: "file.ts",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, concatSuggestions(
					`declare const value: any; [...value, ...other];`,
					`declare const value: any; [...value, other];`,
					`declare const value: any; [...value, ...(Array.isArray(other) ? other : [other])];`,
					"",
				)...),
			},
		},
		{
			Code:     `declare const value: string[] | number[]; value.concat(other);`,
			FileName: "file.ts",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, concatSuggestions(
					`declare const value: string[] | number[]; [...value, ...other];`,
					`declare const value: string[] | number[]; [...value, other];`,
					`declare const value: string[] | number[]; [...value, ...(Array.isArray(other) ? other : [other])];`,
					"",
				)...),
			},
		},
		{
			Code:     `function foo<T>(value: string[] | T) { value.concat(other); }`,
			FileName: "file.ts",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, concatSuggestions(
					`function foo<T>(value: string[] | T) { [...value, ...other]; }`,
					`function foo<T>(value: string[] | T) { [...value, other]; }`,
					`function foo<T>(value: string[] | T) { [...value, ...(Array.isArray(other) ? other : [other])]; }`,
					"",
				)...),
			},
		},
		{
			Code:     `declare const value: string[] | string; value.concat(other);`,
			FileName: "file.ts",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, concatSuggestions(
					`declare const value: string[] | string; [...value, ...other];`,
					`declare const value: string[] | string; [...value, other];`,
					`declare const value: string[] | string; [...value, ...(Array.isArray(other) ? other : [other])];`,
					"",
				)...),
			},
		},
		{
			Code:     `function foo<T extends string[]>(value: T) { value.concat(other); }`,
			FileName: "file.ts",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, concatSuggestions(
					`function foo<T extends string[]>(value: T) { [...value, ...other]; }`,
					`function foo<T extends string[]>(value: T) { [...value, other]; }`,
					`function foo<T extends string[]>(value: T) { [...value, ...(Array.isArray(other) ? other : [other])]; }`,
					"",
				)...),
			},
		},
		{
			Code:     `declare const value: string[] & {foo: 1}; value.concat(other);`,
			FileName: "file.ts",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, concatSuggestions(
					`declare const value: string[] & {foo: 1}; [...value, ...other];`,
					`declare const value: string[] & {foo: 1}; [...value, other];`,
					`declare const value: string[] & {foo: 1}; [...value, ...(Array.isArray(other) ? other : [other])];`,
					"",
				)...),
			},
		},
		{
			Code:     `function foo<T>(value: T & {foo: 1}) { value.concat(other); }`,
			FileName: "file.ts",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-concat", msgArrayConcat, concatSuggestions(
					`function foo<T>(value: T & {foo: 1}) { [...value, ...other]; }`,
					`function foo<T>(value: T & {foo: 1}) { [...value, other]; }`,
					`function foo<T>(value: T & {foo: 1}) { [...value, ...(Array.isArray(other) ? other : [other])]; }`,
					"",
				)...),
			},
		},
		{
			Code:     `type Value = number[]; type Alias = Value; { type Value = Alias; function f(value: Value) { return value.concat("x"); } }`,
			FileName: "file.ts",
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat, suggestSpread(`type Value = number[]; type Alias = Value; { type Value = Alias; function f(value: Value) { return [...value, "x"]; } }`))},
		},
		{
			Code:     `type Value = number[]; const value: Value = source; { type Value = string; value.concat("x"); }`,
			FileName: "file.ts",
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat, suggestSpread(`type Value = number[]; const value: Value = source; { type Value = string; [...value, "x"]; }`))},
		},

		// `Array#slice`
		{
			Code:     `const value = Array.of(1, 2); value.slice(0);`,
			FileName: "file.js",
			Output:   []string{`const value = Array.of(1, 2); [...value];`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-slice", msgArraySlice)},
		},
		{
			Code:     `array.slice()`,
			FileName: "file.js",
			Output:   []string{`[...array]`},
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "array-slice", Message: msgArraySlice,
				Line: 1, Column: 7, EndLine: 1, EndColumn: 12,
			}},
		},
		{
			Code:     `array.slice().slice()`,
			FileName: "file.js",
			Output:   []string{`[...array].slice()`},
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-slice", msgArraySlice),
				errOf("array-slice", msgArraySlice),
			},
		},
		{
			Code:     `array.slice(1).slice()`,
			FileName: "file.js",
			Output:   []string{`[...array.slice(1)]`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-slice", msgArraySlice)},
		},
		{
			Code:     `array.slice().slice(1)`,
			FileName: "file.js",
			Output:   []string{`[...array].slice(1)`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-slice", msgArraySlice)},
		},
		{
			Code:     `const copy = array.slice()`,
			FileName: "file.js",
			Output:   []string{`const copy = [...array]`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-slice", msgArraySlice)},
		},
		{
			Code:     `(( (( (( array )).slice ))() ))`,
			FileName: "file.js",
			Output:   []string{`(( [...(( (( array )) ))] ))`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-slice", msgArraySlice)},
		},
		{
			Code:     `(scopeManager?.scopes).slice()`,
			FileName: "file.js",
			Output:   []string{`[...(scopeManager?.scopes)]`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-slice", msgArraySlice)},
		},
		{
			Code:     `(object?.array as string[]).slice()`,
			FileName: "file.ts",
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-slice", msgArraySlice, suggestSpread(`[...(object?.array as string[])]`))},
		},
		{
			Code:     "bar()\nfoo.slice()",
			FileName: "file.js",
			Output:   []string{"bar()\n;[...foo]"},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-slice", msgArraySlice)},
		},
		{Code: `array.slice(0)`, FileName: "file.js", Output: []string{`[...array]`}, Errors: []rule_tester.InvalidTestCaseError{errOf("array-slice", msgArraySlice)}},
		{Code: `array.slice(0b0)`, FileName: "file.js", Output: []string{`[...array]`}, Errors: []rule_tester.InvalidTestCaseError{errOf("array-slice", msgArraySlice)}},
		{Code: `array.slice(0.00)`, FileName: "file.js", Output: []string{`[...array]`}, Errors: []rule_tester.InvalidTestCaseError{errOf("array-slice", msgArraySlice)}},
		{Code: `array.slice(0.00, )`, FileName: "file.js", Output: []string{`[...array]`}, Errors: []rule_tester.InvalidTestCaseError{errOf("array-slice", msgArraySlice)}},
		{Code: `(/* comment */ array).slice()`, FileName: "file.js", Output: []string{`[...(/* comment */ array)]`}, Errors: []rule_tester.InvalidTestCaseError{errOf("array-slice", msgArraySlice)}},
		{Code: `array.slice(/* comment */)`, FileName: "file.js", Errors: []rule_tester.InvalidTestCaseError{errOf("array-slice", msgArraySlice)}},
		{Code: `use(array.slice());`, FileName: "file.js", Output: []string{`use([...array]);`}, Errors: []rule_tester.InvalidTestCaseError{errOf("array-slice", msgArraySlice)}},
		{Code: `const array = [1, 2]; array.slice();`, FileName: "file.js", Output: []string{`const array = [1, 2]; [...array];`}, Errors: []rule_tester.InvalidTestCaseError{errOf("array-slice", msgArraySlice)}},
		{Code: `const array = [1, 2]; array.toSpliced();`, FileName: "file.js", Output: []string{`const array = [1, 2]; [...array];`}, Errors: []rule_tester.InvalidTestCaseError{errOf("array-to-spliced", msgArrayToSpliced)}},
		{Code: `const a = a; a.slice();`, FileName: "file.js", Output: []string{`const a = a; [...a];`}, Errors: []rule_tester.InvalidTestCaseError{errOf("array-slice", msgArraySlice)}},
		{Code: `const a = b, b = a; a.slice();`, FileName: "file.js", Output: []string{`const a = b, b = a; [...a];`}, Errors: []rule_tester.InvalidTestCaseError{errOf("array-slice", msgArraySlice)}},

		// TypeScript contextual typing suggestions vs safe unannotated initializer autofixes
		{
			Code:     constTypeParameterCode,
			FileName: "file.ts",
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-slice", msgArraySlice, suggestSpread(constTypeParameterSuggested))},
		},
		{
			Code:     `const WORDS = ['a', 'b'] as const; const defaults = {words: WORDS.slice()} as const; defaults.words.push('a');`,
			FileName: "file.ts",
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-slice", msgArraySlice, suggestSpread(`const WORDS = ['a', 'b'] as const; const defaults = {words: [...WORDS]} as const; defaults.words.push('a');`))},
		},
		{
			Code:     "const WORDS = ['a', 'b'] as const;\ndeclare function copy(words: ['a', 'b']): readonly ['a', 'b'];\ndeclare function copy(words: ('a' | 'b')[]): ('a' | 'b')[];\ncopy(WORDS.slice()).push('a');",
			FileName: "file.ts",
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-slice", msgArraySlice, suggestSpread("const WORDS = ['a', 'b'] as const;\ndeclare function copy(words: ['a', 'b']): readonly ['a', 'b'];\ndeclare function copy(words: ('a' | 'b')[]): ('a' | 'b')[];\ncopy([...WORDS]).push('a');")),
			},
		},
		{
			Code:     `declare const array: string[]; const copy = array.slice();`,
			FileName: "file.ts",
			Output:   []string{`declare const array: string[]; const copy = [...array];`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-slice", msgArraySlice)},
		},
		{
			Code:     `const array = ['a', 'b'] as const; const copy = array.slice();`,
			FileName: "file.ts",
			Output:   []string{`const array = ['a', 'b'] as const; const copy = [...array];`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-slice", msgArraySlice)},
		},
		{
			Code:     `declare const array: string[]; const copy = array.slice(0);`,
			FileName: "file.ts",
			Output:   []string{`declare const array: string[]; const copy = [...array];`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-slice", msgArraySlice)},
		},
		{
			Code:     `const array = ['a', 'b'] as const; const copy = array.slice(0);`,
			FileName: "file.ts",
			Output:   []string{`const array = ['a', 'b'] as const; const copy = [...array];`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-slice", msgArraySlice)},
		},
		{
			Code:     `declare const array: string[]; const copy = array.toSpliced();`,
			FileName: "file.ts",
			Output:   []string{`declare const array: string[]; const copy = [...array];`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-to-spliced", msgArrayToSpliced)},
		},
		{
			Code:     `const array = ['a', 'b'] as const; const copy = array.toSpliced();`,
			FileName: "file.ts",
			Output:   []string{`const array = ['a', 'b'] as const; const copy = [...array];`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-to-spliced", msgArrayToSpliced)},
		},
		{
			Code:     `declare const array: string[]; const copy = Array.from(array);`,
			FileName: "file.ts",
			Output:   []string{`declare const array: string[]; const copy = [...array];`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-from", msgArrayFrom)},
		},
		{
			Code:     `const array = ['a', 'b'] as const; const copy = Array.from(array);`,
			FileName: "file.ts",
			Output:   []string{`const array = ['a', 'b'] as const; const copy = [...array];`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-from", msgArrayFrom)},
		},
		{
			Code:     `declare const array: string[]; const copy = array.concat();`,
			FileName: "file.ts",
			Output:   []string{`declare const array: string[]; const copy = [...array];`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)},
		},
		{
			Code:     `const array = ['a', 'b'] as const; const copy = array.concat();`,
			FileName: "file.ts",
			Output:   []string{`const array = ['a', 'b'] as const; const copy = [...array];`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat)},
		},
		{
			Code:     `declare const optionalTuple: [first?: string]; const copyOptionalTuple = optionalTuple.slice();`,
			FileName: "file.ts",
			Output:   []string{`declare const optionalTuple: [first?: string]; const copyOptionalTuple = [...optionalTuple];`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-slice", msgArraySlice)},
		},
		{
			Code:     `declare const array: string[]; const copy = Array.from<string>(array);`,
			FileName: "file.ts",
			Output:   []string{`declare const array: string[]; const copy = [...array];`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-from", msgArrayFrom)},
		},
		{
			Code:     `declare const array: 'a'[]; const copy = Array.from<string>(array); copy.push('b');`,
			FileName: "file.ts",
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-from", msgArrayFrom, suggestSpread(`declare const array: 'a'[]; const copy = [...array]; copy.push('b');`))},
		},
		{
			Code:     `declare function getArray<Type>(): Type[]; const copy = Array.from<string>(getArray()); copy[0].toUpperCase();`,
			FileName: "file.ts",
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-from", msgArrayFrom, suggestSpread(`declare function getArray<Type>(): Type[]; const copy = [...getArray()]; copy[0].toUpperCase();`))},
		},
		{
			Code:     `declare const array: string[]; const copy = array.slice(/* keep */);`,
			FileName: "file.ts",
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-slice", msgArraySlice)},
		},
		{
			Code:     `declare const array: string[]; const copy = (/* keep */ array).slice();`,
			FileName: "file.ts",
			Output:   []string{`declare const array: string[]; const copy = [...(/* keep */ array)];`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-slice", msgArraySlice)},
		},
		{
			Code:     `function copy<Type>(array: Type[]) { const result = array.slice(); return result; }`,
			FileName: "file.ts",
			Output:   []string{`function copy<Type>(array: Type[]) { const result = [...array]; return result; }`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-slice", msgArraySlice)},
		},
		{
			Code:     `declare const array: readonly string[]; let copy = ((array).slice());`,
			FileName: "file.ts",
			Output:   []string{`declare const array: readonly string[]; let copy = ([...(array)]);`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-slice", msgArraySlice)},
		},
		{
			Code:     `const array = [] as const; const copy = array.slice();`,
			FileName: "file.ts",
			Output:   []string{`const array = [] as const; const copy = [...array];`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-slice", msgArraySlice)},
		},
		{
			Code:     `declare const array: string[]; const copy: readonly string[] = array.slice();`,
			FileName: "file.ts",
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-slice", msgArraySlice, suggestSpread(`declare const array: string[]; const copy: readonly string[] = [...array];`))},
		},
		{
			Code:     `declare const array: string[]; const [copy] = array.slice();`,
			FileName: "file.ts",
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-slice", msgArraySlice, suggestSpread(`declare const array: string[]; const [copy] = [...array];`))},
		},
		{
			Code:     `declare const array: string[] | number[]; const copy = array.slice();`,
			FileName: "file.ts",
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-slice", msgArraySlice, suggestSpread(`declare const array: string[] | number[]; const copy = [...array];`))},
		},
		{
			Code:     `declare const array: any; const copy = array.slice();`,
			FileName: "file.ts",
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-slice", msgArraySlice, suggestSpread(`declare const array: any; const copy = [...array];`))},
		},
		{
			Code:     `declare const array: ('a' | 'b')[]; const copy = array.concat('a');`,
			FileName: "file.ts",
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat, suggestSpread(`declare const array: ('a' | 'b')[]; const copy = [...array, 'a'];`))},
		},
		{
			Code:     `declare const array: ('a' | 'b')[]; const copy = array.concat('a', unknown);`,
			FileName: "file.ts",
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat, suggestSpread(`declare const array: ('a' | 'b')[]; const copy = [...array, 'a'].concat(unknown);`))},
		},
		{
			Code:     `const copy = Array.from([]);`,
			FileName: "file.ts",
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-from", msgArrayFrom, suggestSpread(`const copy = [];`))},
		},
		{
			Code:     `const copy = Array.from(([] as never[]));`,
			FileName: "file.ts",
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-from", msgArrayFrom, suggestSpread(`const copy = [...([] as never[])];`))},
		},
		{
			Code:     `const copy = [1, 2].concat();`,
			FileName: "file.ts",
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-concat", msgArrayConcat, suggestSpread(`const copy = [1, 2];`))},
		},
		{
			Code:     `declare const array: string[]; const copy = array.slice() as const;`,
			FileName: "file.ts",
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-slice", msgArraySlice, suggestSpread(`declare const array: string[]; const copy = [...array] as const;`))},
		},

		// `Array#toSpliced`
		{
			Code:     `array.toSpliced()`,
			FileName: "file.js",
			Output:   []string{`[...array]`},
			Errors: []rule_tester.InvalidTestCaseError{{
				MessageId: "array-to-spliced", Message: msgArrayToSpliced,
				Line: 1, Column: 7, EndLine: 1, EndColumn: 16,
			}},
		},
		{
			Code:     `array.toSpliced().toSpliced()`,
			FileName: "file.js",
			Output:   []string{`[...array].toSpliced()`},
			Errors: []rule_tester.InvalidTestCaseError{
				errOf("array-to-spliced", msgArrayToSpliced),
				errOf("array-to-spliced", msgArrayToSpliced),
			},
		},
		{
			Code:     `const copy = array.toSpliced()`,
			FileName: "file.js",
			Output:   []string{`const copy = [...array]`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-to-spliced", msgArrayToSpliced)},
		},
		{
			Code:     `(( (( (( array )).toSpliced ))() ))`,
			FileName: "file.js",
			Output:   []string{`(( [...(( (( array )) ))] ))`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-to-spliced", msgArrayToSpliced)},
		},
		{
			Code:     `(object?.array).toSpliced()`,
			FileName: "file.js",
			Output:   []string{`[...(object?.array)]`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-to-spliced", msgArrayToSpliced)},
		},
		{
			Code:     `(object?.array as string[]).toSpliced()`,
			FileName: "file.ts",
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-to-spliced", msgArrayToSpliced, suggestSpread(`[...(object?.array as string[])]`))},
		},
		{
			Code:     "bar()\nfoo.toSpliced()",
			FileName: "file.js",
			Output:   []string{"bar()\n;[...foo]"},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-to-spliced", msgArrayToSpliced)},
		},
		{
			Code:     `array.toSpliced(/* comment */)`,
			FileName: "file.js",
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-to-spliced", msgArrayToSpliced)},
		},
		{
			Code:     `items.toSpliced()`,
			FileName: "file.js",
			Output:   []string{`[...items]`},
			Errors:   []rule_tester.InvalidTestCaseError{errOf("array-to-spliced", msgArrayToSpliced)},
		},
	}

	rule_tester.RunRuleTester(fixtures.GetRootDir(), "tsconfig.json", t, &r, valid, invalid)
}

// TestPreferSpreadSyntaxOnlyTS verifies TypeScript cases when running without
// type information (mirroring upstream's syntax-only `typescript(...)` tests).
func TestPreferSpreadSyntaxOnlyTS(t *testing.T) {
	r := prefer_spread.PreferSpreadRule
	helper := rule_tester.NewProgramHelper(fixtures.GetRootDir())

	run := func(code string) []rule.RuleDiagnostic {
		t.Helper()
		rawProgram, file, err := helper.CreateTestProgram(code, "syntax-only.ts", "tsconfig.json")
		if err != nil {
			t.Fatal(err)
		}
		var diagnostics []rule.RuleDiagnostic
		engine.LintSingleFile(engine.LintSingleFileOptions{
			Program: lintprogram.NewSourceOnlyFromCompiler(rawProgram),
			File:    file.FileName().AsString(),
			GetRulesForFile: func(*ast.SourceFile) []rule.ConfiguredRule {
				return []rule.ConfiguredRule{{
					Name:     r.Name,
					Severity: rule.SeverityError,
					Run:      func(ctx rule.RuleContext) rule.RuleListeners { return r.Run(ctx, nil) },
				}}
			},
			Consumer: rule.DiagnosticConsumer{
				Demand: rule.EditDemandAll,
				Report: func(d rule.RuleDiagnostic) { diagnostics = append(diagnostics, d) },
			},
		})
		return diagnostics
	}

	// Without type info, even `const copy = array.slice()` on a typed identifier
	// must offer a suggestion rather than autofix.
	diags := run(`declare const array: string[]; const copy = array.slice();`)
	if len(diags) != 1 {
		t.Fatalf("got %d diagnostics, want 1", len(diags))
	}
	if len(diags[0].Fixes()) != 0 {
		t.Fatalf("expected no autofix without type info, got %d fixes", len(diags[0].Fixes()))
	}
	if diags[0].Suggestions == nil || len(*diags[0].Suggestions) != 1 || (*diags[0].Suggestions)[0].Message.Id != "spread" {
		t.Fatalf("expected single 'spread' suggestion without type info, got %+v", diags[0].Suggestions)
	}

	// Syntax-only annotation checks: ArrayLike skipped, ApolloLink skipped,
	// keyof skipped, and lexical type-alias shadowing respected.
	for _, code := range []string{
		`function copy(source: ArrayLike<string>) { return Array.from(source); }`,
		`import type {ApolloLink as Link} from "apollo-link"; function foo(link: Link) { link.concat(next); }`,
		`import type * as Apollo from "apollo-link"; function foo(link: Apollo.Types.ApolloLink) { link.concat(next); }`,
		`type Link = import("apollo-link").ApolloLink; declare const link: Link; link.concat(next);`,
		`function foo(value: keyof Foo) { value.concat(other); }`,
		`type Value = string; type Alias = Value; { type Value = number[]; function f(value: Alias) { return value.concat("x"); } }`,
		`type Value = string; const value: Value = source; { type Value = number[]; value.concat("x"); }`,
	} {
		if got := run(code); len(got) != 0 {
			t.Errorf("syntax-only valid case %q reported %d diagnostics", code, len(got))
		}
	}

	for _, code := range []string{
		`type Value = number[]; type Alias = Value; { type Value = Alias; function f(value: Value) { return value.concat("x"); } }`,
		`type Value = number[]; const value: Value = source; { type Value = string; value.concat("x"); }`,
		`function foo(link: Unknown.ApolloLink) { link.concat(next); }`,
	} {
		if got := run(code); len(got) != 1 {
			t.Errorf("syntax-only invalid case %q reported %d diagnostics, want 1", code, len(got))
		}
	}
}
