// Ported from eslint-plugin-unicorn v81.0.2. See LICENSE.
// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/test/prefer-spread.js
import { RuleTester } from '../rule-tester';

const tester = new RuleTester();

const arrayFrom = {
  messageId: 'array-from',
  message: 'Prefer the spread operator over `Array.from(…)`.',
};

const arrayConcat = {
  messageId: 'array-concat',
  message: 'Prefer the spread operator over `Array#concat(…)`.',
};

const arraySlice = {
  messageId: 'array-slice',
  message: 'Prefer the spread operator over `Array#slice()`.',
};

const arrayToSpliced = {
  messageId: 'array-to-spliced',
  message: 'Prefer the spread operator over `Array#toSpliced()`.',
};

const forOf = {
  messageId: 'for-of',
  message: 'Prefer the spread operator over this `for…of` loop.',
};

const js = (code: string) => ({
  code,
  filename: 'file.js',
  languageOptions: {
    parserOptions: { project: false as const, projectService: false },
  },
});
const typedJs = (code: string) => ({ code, filename: 'file.js' });
const ts = (code: string) => ({ code, filename: 'file.ts' });

tester.run('prefer-spread', null as never, {
  valid: [
    // `Array.from`
    ...[
      'const source = {0: "a", length: 1}; Array.from(source);',
      'const source = 42; Array.from(source);',
      'const source = new ArrayBuffer(8); Array.from(source);',
      '[...set].map(() => {});',
      'Uint8Array.from(set);',
      'Float64Array.from(set);',
      'BigUint64Array.from(set);',
      'new Array.from(foo);',
      'globalThis.Array.from(set);',
      'from(foo);',
      'Array["from"](foo);',
      'Array[from](foo);',
      'Array.foo(foo);',
      'foo.from(foo);',
      'lib.Array.from(foo);',
      'const Array = value; Array.from(set);',
      'function foo(Array) { return Array.from(set); }',
      'Array.from();',
      'Array.from(foo, mapFn, thisArg, extra);',
      'Array.from(...argumentsArray);',
      'Array.from(set, mapFn).reduce(() => {});',
      'Array.from({length: 10});',
      'Array.from(new ArrayBuffer(8));',
      'Array.from(new SharedArrayBuffer(8));',
      'Array.from(new DataView(new ArrayBuffer(8)));',
      'Array.from(Array(length).keys());',
      'Array.from(new Array(length).keys());',
      'Array.from([...a, ...b]);',
      'const a = Array.from(5);',
      'const a = Array.from(null);',
      'const a = Array.from(true);',
      'const a = Array.from(1n);',
    ].map(js),
    ...[
      'const source = ({0: "a", length: 1} as const); Array.from(source);',
      'Array.from({0: "a", length: 1} as ArrayLike<string>);',
      'function copy(source: ArrayLike<string>) { return Array.from(source); }',
      'function copy(source: Iterable<number> | ArrayLike<number>) { return Array.from(source); }',
      'interface Values { readonly length: number; readonly [index: number]: string } declare const source: Values; const copy = Array.from(source);',
      'interface Values extends ArrayLike<string> { [Symbol.iterator]?(): Iterator<string> } declare const source: Values; const copy = Array.from(source);',
      'Array.from((Array(length) as number[]).keys());',
    ].map(ts),
    ...[
      '// @ts-check\n/** @param {ArrayLike<string>} items */\nfunction copy(items) { return Array.from(items); }',
      '// @ts-check\n/** @param {Uint8Array} bytes */\nfunction copy(bytes) { return bytes.slice(); }',
    ].map(typedJs),

    // `for…of`
    ...[
      'const result = [existing];\nfor (const element of iterable) { result.push(element); }',
      'const result = [];\nfoo();\nfor (const element of iterable) { result.push(element); }',
      'const result = [], other = [];\nfor (const element of iterable) { result.push(element); }',
      'var result = [];\nfor (const element of iterable) { result.push(element); }',
      'const result = [];\nif (condition) for (const element of iterable) { result.push(element); }',
      'async function foo() {\n\tconst result = [];\n\tfor await (const element of iterable) { result.push(element); }\n}',
      'const result = [];\nfor (const result of iterable) { result.push(result); }',
      'const result = [];\nfor (const element of getValues(result)) { result.push(element); }',
      'const result = [];\nfor (const [key, value] of map.entries()) { result[key] = value; }',
      'const result = [];\nfor (const [index, element] of array.entries()) { result[index] = element; }',
      'const array = []; for (const item of items[array.length]) array.push(item);',
    ].map(js),
    ...[
      'using result = [];\nfor (const element of iterable) { result.push(element); }',
      'const result = [];\nfor (using element of iterable) { result.push(element); }',
    ].map(ts),

    // `Array#concat`
    ...[
      'new Array.concat(1)',
      'concat(1)',
      'array[concat](1)',
      '"foo".concat("bar")',
      'foo.concat("bar", "baz")',
      '`${foo}`.concat("bar")',
      'const array = [,]; array.concat("bar");',
      'const bufA = Buffer.concat([buf1, buf2, buf3], totalLength);',
      'Buffer.concat([buffer]).concat(other)',
      'import {Buffer} from "node:buffer"; Buffer.concat([buffer]).concat(other)',
      'FooBar.concat(1)',
      'foo.join(",").concat("...")',
      '(a + b).concat(c)',
      '({concat() {}}).concat(value)',
      'new Chainable().concat(value)',
      'String(value).concat(other)',
      'if (!Array.isArray(foo)) { foo.concat(bar); }',
      'if (Array.isArray(foo)) {} else { foo.concat(bar); }',
      'let result = [];\nfor (const chunk of chunks) { result = result.concat(chunk); }',
      'Iterator.concat([2, 3])',
      '({value: "x"}).value.concat(1);',
      'class A extends Array { b() { return super.concat(1); } }',
      'const set = new Set([1, 2]); set.concat(1);',
    ].map(js),
    ...[
      'interface ApolloLink { concat(next: ApolloLink): ApolloLink; } function foo(link: ApolloLink) { link.concat(next); }',
      'import type {ApolloLink as Link} from "apollo-link"; function foo(link: Link) { link.concat(next); }',
      'import type * as Apollo from "apollo-link"; function foo(link: Apollo.Types.ApolloLink) { link.concat(next); }',
      'type Link = import("apollo-link").ApolloLink; declare const link: Link; link.concat(next);',
      'function foo(value: string | number) { value.concat(next); }',
      'function foo(value: Buffer) { value.concat(next); }',
      '({concat() {}} as any).concat(value);',
      'function foo(value: keyof Foo) { value.concat(other); }',
      'declare const value: Set<number>; value.concat(other);',
      'type Value = string; type Alias = Value; { type Value = number[]; function f(value: Alias) { return value.concat("x"); } }',
    ].map(ts),

    // `Array#slice`, `Array#toSpliced`, `String#split`
    ...[
      'String(input).slice();',
      'const value = Uint8Array.from(input); value.slice();',
      'String(input).toSpliced();',
      'array.slice(1)',
      'array.slice(...[])',
      'array.slice(0, array.length)',
      '[...foo].slice()',
      'arrayBuffer.slice()',
      'blob.slice()',
      'buffer.slice()',
      'file.slice()',
      'class A {foo() {this.slice()}}',
      'scopeManager?.scopes.slice()',
      'new Uint8Array([1, 2, 3]).slice()',
      'new ArrayBuffer(10).slice(0)',
      'array.toSpliced(0)',
      '"".toSpliced()',
      '[foo].toSpliced()',
      'object?.array.toSpliced()',
      'new Uint8Array(3).toSpliced()',
      '"string".split("")',
      'unknown.split("")',
      'class A extends Array { b() { return super.slice(); } }',
      'const set = new Set([1, 2]); set.slice();',
    ].map(js),
    ...[
      'function copy(value: string) { return value.slice(); }',
      'function copy(value: Uint8Array) { return value.slice(0); }',
      'object?.array!.slice()',
      'object?.array!.toSpliced()',
      'class A extends Array<number> { sliceCopy() { return super.slice(); } }',
    ].map(ts),
  ],
  invalid: [
    // `Array.from`
    { ...js('const x = Array.from(set);'), errors: [arrayFrom] },
    { ...js('Array.from(set).map(() => {});'), errors: [arrayFrom] },
    { ...js('Array.from([1,,3])'), errors: [arrayFrom] },
    {
      ...js('Array.from([...iterator.toArray(), ...other])'),
      errors: [arrayFrom],
    },
    { ...js("const a = Array.from('abc');"), errors: [arrayFrom] },
    {
      ...ts(
        'declare const source: ArrayLike<string> & Iterable<string>; const copy = Array.from(source);',
      ),
      errors: [arrayFrom],
    },
    {
      ...ts(
        'declare const array: string[]; const copy = Array.from<string>(array);',
      ),
      errors: [arrayFrom],
    },

    // `for…of`
    {
      ...js(
        'const result = [];\nfor (const element of iterable) {\n\tresult.push(element);\n}',
      ),
      errors: [forOf],
    },
    {
      ...js(
        'const result = [];\nfor (const [index, element] of [foo, bar].entries()) {\n\tresult[index] = element;\n}',
      ),
      errors: [forOf],
    },
    {
      ...js(
        'function values() { return [result.length]; } const result = []; for (const value of values()) { result.push(value); }',
      ),
      errors: [forOf],
    },
    {
      ...ts(
        'function foo(array: string[]) {\n\tconst result = [];\n\tfor (const [index, element] of array.entries()) {\n\t\tresult[index] = element;\n\t}\n}',
      ),
      errors: [forOf],
    },
    {
      ...ts(
        'function foo(values: string[]) {\n\tconst result: string[] = [];\n\tfor (const element of values) {\n\t\tresult.push(element);\n\t}\n}',
      ),
      errors: [forOf],
    },

    // `Array#concat`
    { ...js('[1].concat(2)'), errors: [arrayConcat] },
    { ...js('[1].concat("bar")'), errors: [arrayConcat] },
    { ...js('foo.concat([2, 3])'), errors: [arrayConcat] },
    { ...js('foo.concat(bar)'), errors: [arrayConcat] },
    { ...js('foo.concat(bar, 2, 3, baz)'), errors: [arrayConcat] },
    { ...js('[].concat(...bar)'), errors: [arrayConcat] },
    { ...js('Array(1).concat(2)'), errors: [arrayConcat] },
    {
      ...js('foo.concat([2, 3]).concat(4)'),
      errors: [arrayConcat, arrayConcat],
    },
    { ...js('[,].concat([,], [,])'), errors: [arrayConcat] },
    {
      ...js('if (Array.isArray(foo)) { foo.concat(bar); }'),
      errors: [arrayConcat],
    },
    {
      ...js('if (!Array.isArray(foo)) { foo = []; foo.concat(bar); }'),
      errors: [arrayConcat],
    },
    {
      ...js(
        'const values = [1]; JSON.stringify(values.concat([values[0]++]));',
      ),
      errors: [arrayConcat],
    },
    {
      ...ts('function foo(array: string[]) { array.concat("item"); }'),
      errors: [arrayConcat],
    },
    {
      ...ts('function foo<T>(value: T & {foo: 1}) { value.concat(other); }'),
      errors: [arrayConcat],
    },
    {
      ...ts(
        'type Value = number[]; type Alias = Value; { type Value = Alias; function f(value: Value) { return value.concat("x"); } }',
      ),
      errors: [arrayConcat],
    },

    // `Array#slice` & `Array#toSpliced`
    { ...js('array.slice()'), errors: [arraySlice] },
    { ...js('array.slice(0)'), errors: [arraySlice] },
    { ...js('array.slice(0b0)'), errors: [arraySlice] },
    { ...js('(scopeManager?.scopes).slice()'), errors: [arraySlice] },
    { ...js('(( (( (( array )).slice ))() ))'), errors: [arraySlice] },
    { ...ts('(object?.array as string[]).slice()'), errors: [arraySlice] },
    {
      ...ts(
        "const WORDS = ['a', 'b'] as const; declare const withDefaults: <const T>(defaults: T) => T; withDefaults({words: WORDS.slice()}).words.push('a');",
      ),
      errors: [arraySlice],
    },
    { ...js('array.toSpliced()'), errors: [arrayToSpliced] },
    { ...js('(object?.array).toSpliced()'), errors: [arrayToSpliced] },
    {
      ...ts('(object?.array as string[]).toSpliced()'),
      errors: [arrayToSpliced],
    },
  ],
});
