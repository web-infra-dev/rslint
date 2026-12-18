// Ported from eslint-plugin-unicorn v81.0.2; see LICENSE.
// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/test/prefer-includes.js
// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/test/shared/simple-array-search-rule-tests.js
// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/docs/rules/prefer-includes.md
import fs from 'node:fs/promises';
import { tmpdir } from 'node:os';
import path from 'node:path';
import { runInNewContext } from 'node:vm';

import { lint, type Diagnostic } from '@rslint/core/internal';
import { cleanupTempDir } from '../../helpers/cleanup-temp-dir.js';

const ruleName = 'unicorn/prefer-includes';

interface ExpectedDiagnostic {
  messageId: string;
  message: string;
  method: 'indexOf' | 'lastIndexOf' | 'some';
}

interface MirrorCase {
  code: string;
  extension?: 'js' | 'jsx' | 'ts' | 'tsx';
  errors?: ExpectedDiagnostic[];
  fixed?: string;
  suggested?: string;
  runtime?: 'unchanged' | 'no-fix' | { before: string; suggested: string };
}

const indexOfErr: ExpectedDiagnostic = {
  messageId: 'prefer-includes',
  message:
    'Use `.includes()`, rather than `.indexOf()`, when checking for existence.',
  method: 'indexOf',
};

const lastIndexOfErr: ExpectedDiagnostic = {
  messageId: 'prefer-includes',
  message:
    'Use `.includes()`, rather than `.lastIndexOf()`, when checking for existence.',
  method: 'lastIndexOf',
};

const someErr: ExpectedDiagnostic = {
  messageId: 'prefer-includes-over-some/error',
  message:
    'Use `.includes()` instead of `.some()` when checking value existence.',
  method: 'some',
};

const someSuggestionMessage = 'Replace `.some()` with `.includes()`.';

const indexValidBase = [
  "str.indexOf('foo') < -1",
  "str.indexOf('foo') <= -2",
  "str.indexOf('foo') !== -n",
  "str.indexOf('foo') !== 1",
  "str.indexOf('foo') === -2",
  "!str.indexOf('foo') === 1",
  "!str.indexOf('foo') === -n",
  "null.indexOf('foo') !== 1",
  'something.indexOf(foo, 0, another) !== -1',
  '_.indexOf(foo, bar) !== -1',
  'lodash.indexOf(foo, bar) !== -1',
  'underscore.indexOf(foo, bar) !== -1',
];

const indexInvalidPairs: [string, string][] = [
  ["'foobar'.indexOf('foo') !== -1", "'foobar'.includes('foo')"],
  ["str.indexOf('foo') != -1", "str.includes('foo')"],
  ["str.indexOf('foo') > -1", "str.includes('foo')"],
  ["str.indexOf('foo') <= -1", "!str.includes('foo')"],
  ["str.indexOf('foo') == -1", "!str.includes('foo')"],
  ["'foobar'.indexOf('foo') >= 0", "'foobar'.includes('foo')"],
  ['[1,2,3].indexOf(4) !== -1', '[1,2,3].includes(4)'],
  ["str.indexOf('foo') < 0", "!str.includes('foo')"],
  ["''.indexOf('foo') < 0", "!''.includes('foo')"],
  ["(a || b).indexOf('foo') === -1", "!(a || b).includes('foo')"],
];

const untypedCases: MirrorCase[] = [
  // Valid indexOf / lastIndexOf
  ...indexValidBase.flatMap((code) => [
    { code },
    { code: code.replace('.indexOf', '.lastIndexOf') },
  ]),
  { code: 'foo.lastIndexOf(bar, 0) !== -1' },
  { code: 'foo.lastIndexOf(bar, 1) !== -1' },
  { code: 'values.lastIndexOf(...args) !== -1' },
  { code: 'values.lastIndexOf(value, ...rest) === -1' },
  { code: 'values.lastIndexOf((read(), needle), (readIndex(), 0)) !== -1;' },
  { code: 'values.indexOf((read(), needle), 0, extra) !== -1;' },
  { code: "str.includes('foo')" },
  { code: "'foobar'.includes('foo')" },
  { code: '[1,2,3].includes(4)' },
  { code: 'f(0) < 0' },
  { code: 'array.indexOf(NaN) !== -1' },
  { code: 'array.indexOf(NaN) === -1' },
  { code: 'array.lastIndexOf(NaN) !== -1' },
  { code: 'str.indexOf(NaN) < 0' },
  { code: 'array.indexOf(Number.NaN) !== -1' },
  { code: 'const notANumber = NaN; array.indexOf(notANumber) !== -1' },
  { code: 'array.indexOf(Math.sqrt(-1)) !== -1' },
  {
    code: 'function run(...values) { values = source; return values.indexOf(/x/) !== -1; }',
  },
  { code: 'function run({...values}) { return values.indexOf(/x/) !== -1; }' },
  { code: 'new Uint8Array([1, 2]).indexOf(/a/) !== -1;' },
  { code: 'value.indexOf(/a/) !== -1;', extension: 'ts' },
  { code: 'value.lastIndexOf(new RegExp("a")) === -1;', extension: 'ts' },
  { code: '"/a/".indexOf((/a/)) >= 0;', extension: 'ts' },
  { code: '"/a/".indexOf((read(), /a/), 0) !== -1;', extension: 'ts' },
  {
    code: 'const pattern = /a/; const alias = pattern; "/a/".indexOf(alias) !== -1;',
    extension: 'ts',
  },
  { code: '"/a/".indexOf(/* keep */ /a/) !== -1;', extension: 'ts' },
  {
    code: 'function check(value: string, pattern: RegExp) { return value.indexOf(pattern) !== -1; }',
    extension: 'ts',
  },
  {
    code: 'function check(values: Uint8Array, pattern: RegExp) { return values.indexOf(pattern) < 0; }',
    extension: 'ts',
  },
  {
    code: '(value as string).indexOf((/a/ as RegExp)) !== -1;',
    extension: 'ts',
  },
  {
    code: 'value!.lastIndexOf((/a/ satisfies RegExp)) === -1;',
    extension: 'ts',
  },
  {
    code: 'const view = <div>{value.indexOf(/a/) !== -1}</div>;',
    extension: 'jsx',
  },

  // Invalid indexOf / lastIndexOf
  ...indexInvalidPairs.flatMap(([code, fixed]) => [
    { code, errors: [indexOfErr], fixed },
    {
      code: code.replace('.indexOf', '.lastIndexOf'),
      errors: [lastIndexOfErr],
      fixed,
    },
  ]),
  {
    code: 'function f() {return(array.indexOf(read(/* keep */))) !== -1;}',
    errors: [indexOfErr],
    fixed: 'function f() {return array.includes(read(/* keep */));}',
  },
  {
    code: 'function f() {throw(array.indexOf(read(/* keep */))) !== -1;}',
    errors: [indexOfErr],
    fixed: 'function f() {throw array.includes(read(/* keep */));}',
  },
  {
    code: 'if (flag) {}else(array.indexOf(read(/* keep */))) !== -1;',
    errors: [indexOfErr],
    fixed: 'if (flag) {}else array.includes(read(/* keep */));',
  },
  {
    code: 'do(array.indexOf(read(/* keep */))) !== -1;while (flag);',
    errors: [indexOfErr],
    fixed: 'do array.includes(read(/* keep */));while (flag);',
  },
  {
    code: 'getValues(/* keep */).indexOf(value) !== -1;',
    errors: [indexOfErr],
    fixed: 'getValues(/* keep */).includes(value);',
  },
  {
    code: 'values.indexOf(getValue(/* keep */)) === -1;',
    errors: [indexOfErr],
    fixed: '!values.includes(getValue(/* keep */));',
  },
  {
    code: 'values.indexOf((/* keep */ value), 0) >= 0;',
    errors: [indexOfErr],
    fixed: 'values.includes((/* keep */ value));',
  },
  {
    code: 'values.indexOf(value, getStart(/* keep */)) !== -1;',
    errors: [indexOfErr],
    fixed: 'values.includes(value, getStart(/* keep */));',
  },
  {
    code: '(values as /* keep */ string[]).indexOf(value) !== -1;',
    extension: 'ts',
    errors: [indexOfErr],
    fixed: '(values as /* keep */ string[]).includes(value);',
  },
  {
    code: 'values.indexOf(getValue(\r\n  // keep\r\n)) === -1;',
    errors: [indexOfErr],
    fixed: '!values.includes(getValue(\r\n  // keep\r\n));',
  },
  { code: 'values./* keep */indexOf(value) !== -1;', errors: [indexOfErr] },
  {
    code: 'values.indexOf(value, (/* keep */ 0)) !== -1;',
    errors: [indexOfErr],
  },
  {
    code: '(values.indexOf(value) /* keep */) !== -1;',
    errors: [indexOfErr],
  },
  { code: 'foo.indexOf(/* keep */ x) !== -1', errors: [indexOfErr] },
  { code: 'foo.indexOf(x /* keep */) !== -1', errors: [indexOfErr] },
  { code: 'foo.indexOf(x, /* keep */ 0) !== -1', errors: [indexOfErr] },
  { code: 'foo.indexOf(x) /* keep */ !== -1', errors: [indexOfErr] },
  { code: 'foo.indexOf(x) !== /* keep */ -1', errors: [indexOfErr] },
  { code: 'foo.indexOf(x)\n// keep\n!== -1', errors: [indexOfErr] },
  {
    code: 'foo.indexOf(bar, 0) !== -1',
    errors: [indexOfErr],
    fixed: 'foo.includes(bar)',
  },
  {
    code: 'foo.indexOf(bar, 1) !== -1',
    errors: [indexOfErr],
    fixed: 'foo.includes(bar, 1)',
  },
  {
    code: 'values.indexOf(...args) !== -1',
    errors: [indexOfErr],
    fixed: 'values.includes(...args)',
  },
  {
    code: "str.lastIndexOf('foo') <= -1",
    errors: [lastIndexOfErr],
    fixed: "!str.includes('foo')",
  },
  {
    code: 'str.indexOf() !== -1',
    errors: [indexOfErr],
    fixed: 'str.includes()',
  },
  {
    code: '/** @param {Array<RegExp>} values */ function run(values) { return (values ?? []).indexOf(/x/) !== -1; }',
    errors: [indexOfErr],
    fixed:
      '/** @param {Array<RegExp>} values */ function run(values) { return (values ?? []).includes(/x/); }',
  },
  {
    code: '/** @param {...RegExp} values */ function run(...values) { return values.indexOf(/x/) !== -1; }',
    errors: [indexOfErr],
    fixed:
      '/** @param {...RegExp} values */ function run(...values) { return values.includes(/x/); }',
  },
  {
    code: 'values.indexOf(((read(), needle)), ((readIndex(), 2))) !== -1;',
    errors: [indexOfErr],
    fixed: 'values.includes((read(), needle), (readIndex(), 2));',
  },
  {
    code: 'values.indexOf((read(), needle), 0) === -1;',
    errors: [indexOfErr],
    fixed: '!values.includes((read(), needle));',
  },
  {
    code: 'values.indexOf((read(), needle), (readIndex(), 0)) < 0;',
    errors: [indexOfErr],
    fixed: '!values.includes((read(), needle), (readIndex(), 0));',
  },
  {
    code: 'values.indexOf((read(), /* keep */ needle)) !== -1;',
    errors: [indexOfErr],
    fixed: 'values.includes((read(), /* keep */ needle));',
  },
  {
    code: 'values.indexOf(needle, (readIndex(), /* keep */ 2)) !== -1;',
    errors: [indexOfErr],
    fixed: 'values.includes(needle, (readIndex(), /* keep */ 2));',
  },
  {
    code: '(values as string[]).indexOf((read(), needle as string), (readIndex(), 2 satisfies number)) !== -1;',
    extension: 'ts',
    errors: [indexOfErr],
    fixed:
      '(values as string[]).includes((read(), needle as string), (readIndex(), 2 satisfies number));',
  },
  {
    code: 'values!.lastIndexOf((read(), needle!)) == -1;',
    extension: 'ts',
    errors: [lastIndexOfErr],
    fixed: '!values!.includes((read(), needle!));',
  },
  {
    code: 'const view = <div>{values.indexOf((read(), needle)) !== -1}</div>;',
    extension: 'jsx',
    errors: [indexOfErr],
    fixed: 'const view = <div>{values.includes((read(), needle))}</div>;',
  },
  {
    code: 'function f(NaN) { return array.indexOf(NaN) !== -1; }',
    errors: [indexOfErr],
    fixed: 'function f(NaN) { return array.includes(NaN); }',
  },
  {
    code: 'const pattern = /a/; [pattern].indexOf(pattern) !== -1;',
    errors: [indexOfErr],
    fixed: 'const pattern = /a/; [pattern].includes(pattern);',
  },
  {
    code: 'const pattern = /a/; Array.of(pattern).lastIndexOf(pattern) < 0;',
    errors: [lastIndexOfErr],
    fixed: 'const pattern = /a/; !Array.of(pattern).includes(pattern);',
  },
  {
    code: 'function check(values: RegExp[], pattern: RegExp) { return values.indexOf(pattern) !== -1; }',
    extension: 'ts',
    errors: [indexOfErr],
    fixed:
      'function check(values: RegExp[], pattern: RegExp) { return values.includes(pattern); }',
  },
  {
    code: 'function check(values: readonly RegExp[], pattern: RegExp) { return values.lastIndexOf(pattern) === -1; }',
    extension: 'ts',
    errors: [lastIndexOfErr],
    fixed:
      'function check(values: readonly RegExp[], pattern: RegExp) { return !values.includes(pattern); }',
  },
  {
    code: 'const pattern = /a/; (values as RegExp[]).indexOf((pattern as RegExp)) !== -1;',
    extension: 'ts',
    errors: [indexOfErr],
    fixed:
      'const pattern = /a/; (values as RegExp[]).includes(pattern as RegExp);',
  },
  {
    code: '"a".indexOf(String(/a/)) === -1;',
    errors: [indexOfErr],
    fixed: '!"a".includes(String(/a/));',
  },
  {
    code: 'const pattern = /a/; const view = <div>{[pattern].indexOf(pattern) !== -1}</div>;',
    extension: 'jsx',
    errors: [indexOfErr],
    fixed:
      'const pattern = /a/; const view = <div>{[pattern].includes(pattern)}</div>;',
  },
  {
    code: '({array: [1]}.array.indexOf(1)) >= 0;',
    errors: [indexOfErr],
    fixed: '({array: [1]}.array).includes(1);',
  },
  {
    code: 'const found = ({array: [1]}.array.indexOf(1)) >= 0;',
    errors: [indexOfErr],
    fixed: 'const found = {array: [1]}.array.includes(1);',
  },
  {
    code: 'array.indexOf(value) < 0 as boolean;',
    extension: 'ts',
    errors: [indexOfErr],
    fixed: '!array.includes(value) as boolean;',
  },
  {
    code: 'array.indexOf(value) < 0 satisfies boolean;',
    extension: 'ts',
    errors: [indexOfErr],
    fixed: '!array.includes(value) satisfies boolean;',
  },
  {
    code: 'setup()\narray.indexOf(value) < 0 as boolean;',
    extension: 'ts',
    errors: [indexOfErr],
    fixed: 'setup()\n!array.includes(value) as boolean;',
  },
  {
    code: '(array.indexOf(value) < 0 as any) ** 2;',
    extension: 'ts',
    errors: [indexOfErr],
    fixed: '((!array.includes(value)) as any) ** 2;',
  },

  // Valid `.some()` (simple-array-search-rule-tests.js + iterators + NaN + untyped boolean)
  { code: 'const some = foo.some' },
  { code: 'foo.some()' },
  { code: 'foo.some(function (x) {return x === 1;}, bar)' },
  { code: 'foo.some(...[function (x) {return x === 1;}])' },
  { code: 'new foo.some(x => x === 1)' },
  { code: 'some(x => x === 1)' },
  { code: 'foo["some"](x => x === 1)' },
  { code: 'foo[some](x => x === 1)' },
  { code: 'foo.not_some(x => x === 1)' },
  { code: 'foo.some(myFunction)' },
  { code: 'foo.some((x, i) => x === i)' },
  { code: 'foo.some((x, i) => {return x === i})' },
  { code: 'foo.some(function(x, i) {return x === i})' },
  { code: 'foo.some(({x}) => x === 1)' },
  { code: 'foo.some(({x}) => {return x === 1})' },
  { code: 'foo.some(function({x}) {return x === 1})' },
  { code: 'foo.some(function * (x) {return x === 1})' },
  { code: 'foo.some(async (x) => x === 1)' },
  { code: 'foo.some(async (x) => {return x === 1})' },
  { code: 'foo.some(async function(x) {return x === 1})' },
  { code: 'foo.some(x => {return;})' },
  { code: 'foo.some(function (x) {return;})' },
  { code: 'foo.some((x = 1) => {return;})' },
  { code: 'foo.some(() => {return;})' },
  { code: 'foo.some(({x}) => {noop();return x === 1})' },
  { code: 'foo.some(({x}) => {bar(x === 1)})' },
  { code: 'foo.some(x => x - 1)' },
  { code: 'foo.some(x => {return x - 1})' },
  { code: 'foo.some(function (x){return x - 1})' },
  { code: 'foo.some(x => x !== 1)' },
  { code: 'foo.some(x => {return x !== 1})' },
  { code: 'foo.some(function (x){return x !== 1})' },
  { code: 'foo.some(x => 1 === 1.0)' },
  { code: 'foo.some(x => {return 1 === 1.0})' },
  { code: 'foo.some(function (x){return 1 === 1.0})' },
  { code: 'foo.some(x => x === x)' },
  { code: 'foo.some(x => y === 1)' },
  { code: 'foo.some(x => x + "foo" === "foo" + x)' },
  { code: 'foo.some(x => x === "foo" + x)' },
  { code: 'foo.some(x => x === (function (){return x === "1"})())' },
  { code: 'foo.some(function fn(x) {return x === fn(y)})' },
  { code: 'foo.some(function(x) {return x === arguments.length})' },
  { code: 'foo.some(function(x) {return x === this.length})' },
  { code: 'foo.includes(0)' },
  {
    code: 'function f(foo: Set<number>) { return foo.some(x => x === 1); }',
    extension: 'ts',
  },
  {
    code: 'const set = new Set(["a", "b", "c"]); set.values().some(value => value === "a");',
  },
  {
    code: 'const set = new Set(["a", "b", "c"]); set.values().some(value => value === "a");',
    extension: 'ts',
  },
  {
    code: 'const keys = new Map([[1, "a"]]).keys(); keys.some(key => key === 1);',
  },
  { code: 'Iterator.from([1, 2]).take(1).some(value => value === 1);' },
  {
    code: 'function* generate() { yield 1; } generate().some(value => value === 1);',
  },
  { code: 'const array = [true, false, true]; array.some(value => value);' },
  {
    code: 'const array = [true, false, true]; array.some(value => Boolean(value));',
  },
  { code: 'array.some(element => element === NaN);' },
  { code: 'array.some(element => NaN === element);' },
  { code: 'array.some(function (element) { return element === NaN; });' },
  { code: 'array.some(element => element === Number.NaN);' },
  {
    code: 'const notANumber = 0 / 0; array.some(element => element === notANumber);',
  },

  // Invalid `.some()`
  {
    code: 'values.some(x => x === "foo")',
    errors: [someErr],
    fixed: 'values.includes("foo")',
  },
  {
    code: 'values?.some(x => x === "foo")',
    errors: [someErr],
    fixed: 'values?.includes("foo")',
  },
  {
    code: 'values.some(x => "foo" === x)',
    errors: [someErr],
    fixed: 'values.includes("foo")',
  },
  {
    code: 'values.some(x => {return x === "foo";})',
    errors: [someErr],
    fixed: 'values.includes("foo")',
  },
  {
    code: 'values.some(function (x) {return x === "foo";})',
    errors: [someErr],
    fixed: 'values.includes("foo")',
  },
  {
    code: '// 1\n(0, values)\n\t// 2\n\t./* 3 */some /* 3 */ (\n\t\t/* 4 */\n\t\tx /* 5 */ => /* 6 */ x /* 7 */ === /* 8 */ "foo" /* 9 */\n\t) /* 10 */',
    errors: [someErr],
  },
  {
    code: 'foo.some(function (element) {\n\treturn element === bar.some(x => x === 1);\n});',
    errors: [someErr, someErr],
    fixed:
      'foo.some(function (element) {\n\treturn element === bar.includes(1);\n});',
    suggested: 'foo.includes(bar.some(x => x === 1));',
  },
  {
    code: 'values.some(x => x === (0, "foo"))',
    errors: [someErr],
    fixed: 'values.includes((0, "foo"))',
  },
  {
    code: 'values.some((x => x === (0, "foo")))',
    errors: [someErr],
    fixed: 'values.includes((0, "foo"))',
  },
  {
    code: 'function fn() {\n\tfoo.some(x => x === arguments.length)\n}',
    errors: [someErr],
    fixed: 'function fn() {\n\tfoo.includes(arguments.length)\n}',
  },
  {
    code: 'function fn() {\n\tfoo.some(x => x === this[1])\n}',
    errors: [someErr],
    fixed: 'function fn() {\n\tfoo.includes(this[1])\n}',
  },
  {
    code: 'values.some(x => x === foo())',
    errors: [someErr],
    suggested: 'values.includes(foo())',
  },
  {
    code: 'foo.some(function a(x) {\n\treturn x === (function (a) {\n\t\treturn a(this) === arguments[1]\n\t}).call(thisObject, anotherFunctionNamedA, secondArgument)\n})',
    errors: [someErr],
    suggested:
      'foo.includes((function (a) {\n\t\treturn a(this) === arguments[1]\n\t}).call(thisObject, anotherFunctionNamedA, secondArgument))',
  },
  ...[
    'target',
    'target.id',
    'target?.id',
    '1 + 2',
    '-2n',
    '+1n',
    'undefined',
    '/item/u',
    '`item`',
  ].map((expr) => ({
    code: `values.some(item => item === ${expr});`,
    errors: [someErr],
    fixed: `values.includes(${expr});`,
  })),
  {
    code: 'const target = 2; values.some(item => item === target);',
    errors: [someErr],
    fixed: 'const target = 2; values.includes(target);',
  },
  {
    code: 'values.some(item => item === /* keep */ target.id);',
    errors: [someErr],
  },
  { code: 'foo.some(bar => /* keep */ bar === baz)', errors: [someErr] },
  { code: 'foo.some(bar => bar /* keep */ === baz)', errors: [someErr] },
  { code: 'foo.some(bar => bar === /* keep */ baz)', errors: [someErr] },
  {
    code: 'foo.some(bar => { /* keep */ return bar === baz; })',
    errors: [someErr],
  },
  {
    code: 'function f(NaN) { return array.some(element => element === NaN); }',
    errors: [someErr],
    fixed: 'function f(NaN) { return array.includes(NaN); }',
  },
  {
    code: 'Iterator.from([1]).toArray().some(value => value === 1);',
    errors: [someErr],
    fixed: 'Iterator.from([1]).toArray().includes(1);',
  },
  {
    code: 'Object.values({first: 1}).some(value => value === 1);',
    errors: [someErr],
    fixed: 'Object.values({first: 1}).includes(1);',
  },
  {
    code: 'const values = ["small", "medium", "large"] as const; declare const input: string; values.some(value => value === input);',
    extension: 'ts',
    errors: [someErr],
    fixed:
      'const values = ["small", "medium", "large"] as const; declare const input: string; values.includes(input);',
  },
  ...[
    '(target as number)',
    '(target satisfies number)',
    'target!',
    '<number>target',
    '(-2 as number)',
    '(2 satisfies number)',
    '2!',
    '<number>2',
  ].map((expr) => ({
    code: `values.some(item => item === ${expr});`,
    extension: 'ts' as const,
    errors: [someErr],
    fixed: `values.includes(${expr});`,
  })),
  {
    code: 'values.some(item => item === (getTarget() as number));',
    extension: 'ts',
    errors: [someErr],
    suggested: 'values.includes((getTarget() as number));',
  },
  {
    code: 'function foo() {\n\treturn (bar as string[]).some(x => x === "foo");\n}',
    extension: 'ts',
    errors: [someErr],
    fixed: 'function foo() {\n\treturn (bar as string[]).includes("foo");\n}',
  },
];

const typedCases: MirrorCase[] = [
  // Type-aware simple-array-search-rule-tests.js
  ...(
    [
      [
        'const values = ["small", "medium", "large"] as const; declare const input: string; values.SEARCH;',
        'value => value === input',
      ],
      [
        'declare const values: readonly {id: string; label: string}[]; declare const input: {id: string}; values.SEARCH;',
        'value => value === input',
      ],
      [
        'const values = ["small", "medium", "large"] as const; declare const input: string; values.SEARCH;',
        'value => input === value',
      ],
      [
        'function check<Type>(value: unknown, values: readonly Type[]): value is Type { return values.SEARCH; }',
        'option => option === value',
      ],
      [
        'function check<Type extends readonly ["small", "large"]>(values: Type, input: string) { return values.SEARCH; }',
        'value => value === input',
      ],
      [
        'declare const values: string[]; declare const input: string | undefined; values.SEARCH;',
        'value => {return value === input;}',
      ],
      [
        'const values = ["small", "medium", "large"] as const; declare function getInput(): string; values.SEARCH;',
        'value => value === getInput()',
      ],
      [
        'const values = ["small", "medium", "large"] as const; declare const input: string; values.SEARCH;',
        '(value: string) => value === input',
      ],
      [
        'declare const values: string[] | number[]; declare const input: string; values.SEARCH;',
        'value => value === input',
      ],
      [
        'declare const values: readonly ["small"] | undefined; declare const input: string; values?.SEARCH;',
        'value => value === input',
      ],
      [
        'declare const values: string[] | {some(callback: (value: string) => boolean): boolean; includes?: (value: string) => boolean}; values.SEARCH;',
        '(value: string) => value === "small"',
      ],
      [
        'declare const values: string[]; declare const input: string; values.SEARCH;',
        'value => value === input',
        'input',
      ],
      [
        'declare const values: readonly {id: string; label: string}[]; declare const input: {id: string; label: string; extra: boolean}; values.SEARCH;',
        'value => value === input',
        'input',
      ],
      [
        'declare const values: string[]; declare function getInput(): string; values.SEARCH;',
        'value => value === getInput()',
        'getInput()',
        'ts',
        true,
      ],
      [
        'const values = ["small", "medium", "large"] as const; values.SEARCH;',
        'value => value === "small"',
        '"small"',
      ],
      [
        'function check<Type>(input: Type, values: readonly Type[]) { return values.SEARCH; }',
        'value => value === input',
        'input',
      ],
      [
        'function check<Type extends readonly string[]>(values: Type, input: string) { return values.SEARCH; }',
        'value => value === input',
        'input',
      ],
      [
        'declare const values: (string | undefined)[]; declare const input: string | undefined; values.SEARCH;',
        'value => value === input',
        'input',
      ],
      [
        'declare const values: string[] | (string | number)[]; declare const input: string; values.SEARCH;',
        'value => value === input',
        'input',
      ],
      [
        'declare const values: string[] | undefined; declare const input: string; values?.SEARCH;',
        'value => value === input',
        'input',
      ],
      [
        'declare const values: Uint8Array; declare const input: number; values.SEARCH;',
        'value => value === input',
        'input',
      ],
      [
        'declare const values: BigInt64Array; declare const input: unknown; values.SEARCH;',
        'value => value === input',
      ],
      [
        'declare const values: BigInt64Array; declare const input: bigint; values.SEARCH;',
        'value => value === input',
        'input',
      ],
      [
        '/** @type {readonly ("small" | "large")[]} */\nconst values = ["small", "large"];\n/** @param {string} input */\nfunction check(input) { return values.SEARCH; }',
        'value => value === input',
        undefined,
        'js',
      ],
      [
        '/** @type {string[]} */\nconst values = ["small", "large"];\n/** @param {string} input */\nfunction check(input) { return values.SEARCH; }',
        'value => value === input',
        'input',
        'js',
      ],
      [
        'declare const values: any; declare const input: string; values.SEARCH;',
        '(value: unknown) => value === input',
        'input',
      ],
      [
        'function check(values: string[], input: string | undefined) { if (typeof input !== "string") { return; } return values.SEARCH; }',
        'value => value === input',
        'input',
      ],
    ] satisfies [string, string, string?, ('js' | 'ts')?, boolean?][]
  ).map(([template, callback, value, extension = 'ts', suggestion = false]) => {
    const code = template.replace('SEARCH', `some(${callback})`);
    if (value === undefined) return { code, extension };
    const output = template.replace('SEARCH', `includes(${value})`);
    return {
      code,
      extension,
      errors: [someErr],
      ...(suggestion ? { suggested: output } : { fixed: output }),
    };
  }),

  // Type-aware iterator / custom values()
  {
    code: 'declare const values: string[] | IteratorObject<string>; values.some((value: string) => value === "a");',
    extension: 'ts',
  },
  {
    code: 'declare const collection: {values(): string[]}; collection.values().some(value => value === "a");',
    extension: 'ts',
    errors: [someErr],
    fixed:
      'declare const collection: {values(): string[]}; collection.values().includes("a");',
  },
  {
    code: 'declare const collection: {values(): Uint8Array | undefined}; collection.values()?.some(value => value === 1);',
    extension: 'ts',
    errors: [someErr],
    fixed:
      'declare const collection: {values(): Uint8Array | undefined}; collection.values()?.includes(1);',
  },

  // Type-aware RegExp & Uint8Array indexOf
  {
    code: 'function getPattern() { return /a/; } const value = "/a/"; value.indexOf(getPattern()) !== -1;',
    extension: 'ts',
  },
  {
    code: 'function getValues() { return [/a/]; } getValues().indexOf(/a/) !== -1;',
    extension: 'ts',
    errors: [indexOfErr],
    fixed: 'function getValues() { return [/a/]; } getValues().includes(/a/);',
  },
  {
    code: 'function check(values: Uint8Array, pattern: RegExp) { return values.indexOf(pattern) < 0; }',
    extension: 'ts',
    errors: [indexOfErr],
    fixed:
      'function check(values: Uint8Array, pattern: RegExp) { return !values.includes(pattern); }',
  },

  // Type-aware boolean predicates
  {
    code: 'const array: number[] = [1, 2, 3]; array.some(value => value);',
    extension: 'ts',
  },
  {
    code: 'const array: number[] = [1, 2, 3]; array.some(value => Boolean(value));',
    extension: 'ts',
  },
  {
    code: 'const array: unknown[] = [true, false, true]; array.some(value => value);',
    extension: 'ts',
  },
  {
    code: 'const array: unknown[] = [true, false, true]; array.some(value => Boolean(value));',
    extension: 'ts',
  },
  {
    code: 'const array: Boolean[] = [true, false, true]; array.some(value => value);',
    extension: 'ts',
  },
  {
    code: 'const array: Array<boolean | undefined> = [true, false, undefined]; array.some(value => value);',
    extension: 'ts',
  },
  {
    code: 'const array: Array<boolean | undefined> = [true, false, undefined]; array.some(value => Boolean(value));',
    extension: 'ts',
  },
  {
    code: 'const array: false[] = [false]; array.some(value => value);',
    extension: 'ts',
  },
  {
    code: 'const array: false[] = [false]; array.some(value => Boolean(value));',
    extension: 'ts',
  },
  {
    code: 'declare const array: false[] | boolean[]; array.some(value => value);',
    extension: 'ts',
  },
  {
    code: 'declare const array: false[] | boolean[]; array.some(value => Boolean(value));',
    extension: 'ts',
  },
  {
    code: 'declare const array: true[] | false[]; array.some(value => value);',
    extension: 'ts',
  },
  {
    code: 'declare const array: true[] | false[]; array.some(value => Boolean(value));',
    extension: 'ts',
  },
  {
    code: 'const collection: {some(callback: (value: boolean) => boolean): boolean} = {} as never; collection.some(value => value);',
    extension: 'ts',
  },
  {
    code: 'const collection: {some(callback: (value: boolean) => boolean): boolean} = {} as never; collection.some(value => Boolean(value));',
    extension: 'ts',
  },
  {
    code: 'export {}; type Array<T> = {some(callback: (value: T) => boolean): boolean}; declare const collection: Array<boolean>; collection.some(value => value);',
    extension: 'ts',
  },
  {
    code: 'export {}; type Array<T> = {some(callback: (value: T) => boolean): boolean}; declare const collection: Array<boolean>; collection.some(value => Boolean(value));',
    extension: 'ts',
  },
  {
    code: 'const array: boolean[] = [true, false, true]; array.some(value => value);',
    extension: 'ts',
    errors: [someErr],
    fixed:
      'const array: boolean[] = [true, false, true]; array.includes(true);',
  },
  {
    code: 'const array: boolean[] = [true, false, true]; array.some(value => {return value;});',
    extension: 'ts',
    errors: [someErr],
    fixed:
      'const array: boolean[] = [true, false, true]; array.includes(true);',
  },
  {
    code: 'const array: boolean[] = [true, false, true]; array.some(function (value) {return value;});',
    extension: 'ts',
    errors: [someErr],
    fixed:
      'const array: boolean[] = [true, false, true]; array.includes(true);',
  },
  {
    code: 'const array: boolean[] = [true, false, true]; array.some(value => Boolean(value));',
    extension: 'ts',
    errors: [someErr],
    fixed:
      'const array: boolean[] = [true, false, true]; array.includes(true);',
  },
  {
    code: 'const array: boolean[] = [true, false, true]; array.some(function (value) {return Boolean(value);});',
    extension: 'ts',
    errors: [someErr],
    fixed:
      'const array: boolean[] = [true, false, true]; array.includes(true);',
  },
  {
    code: 'const array: Array<boolean> = [true, false, true]; array.some(value => value);',
    extension: 'ts',
    errors: [someErr],
    fixed:
      'const array: Array<boolean> = [true, false, true]; array.includes(true);',
  },
  {
    code: 'const array: readonly boolean[] = [true, false, true]; array.some(value => value);',
    extension: 'ts',
    errors: [someErr],
    fixed:
      'const array: readonly boolean[] = [true, false, true]; array.includes(true);',
  },
  {
    code: 'const array: true[] = [true]; array.some(value => value);',
    extension: 'ts',
    errors: [someErr],
    fixed: 'const array: true[] = [true]; array.includes(true);',
  },
  {
    code: 'const array: [true, false] = [true, false]; array.some(value => value);',
    extension: 'ts',
    errors: [someErr],
    fixed: 'const array: [true, false] = [true, false]; array.includes(true);',
  },
  {
    code: 'const array: boolean[] = [true, false, true]; array.some(value => Boolean(/* keep */ value));',
    extension: 'ts',
    errors: [someErr],
  },
];

function buildRuntimeCases(): MirrorCase[] {
  const cases: MirrorCase[] = [
    // Side-effecting `.some()` suggestions preserve original vs suggested runtime behavior.
    {
      code: 'let calls = 0; function getValue() { calls++; return calls + 1; } const found = [1, 2].some(item => item === getValue()); JSON.stringify({found, calls});',
      errors: [someErr],
      suggested:
        'let calls = 0; function getValue() { calls++; return calls + 1; } const found = [1, 2].includes(getValue()); JSON.stringify({found, calls});',
      runtime: {
        before: '{"found":false,"calls":2}',
        suggested: '{"found":true,"calls":1}',
      },
    },
    {
      code: 'let value = 1; const found = [].some(item => item === (value += 1)); JSON.stringify({found, value});',
      errors: [someErr],
      suggested:
        'let value = 1; const found = [].includes((value += 1)); JSON.stringify({found, value});',
      runtime: {
        before: '{"found":false,"value":1}',
        suggested: '{"found":false,"value":2}',
      },
    },
  ];

  // Side-effect-free `.some()` autofixes match runtime behavior.
  for (const value of [
    '0',
    '-0',
    '+2',
    '-(-2)',
    '1e999',
    '-1e999',
    '"item"',
    'true',
    'false',
    'null',
    '2n',
    'undefined',
    '`item`',
    '/item/u',
    'target',
    'object.id',
    'object?.id',
    'object.missing',
  ]) {
    for (const values of [
      '[]',
      '[0, 2, "item", true, false, null, 2n, 1e999, undefined]',
    ]) {
      const setup = 'const target = 2; const object = {id: "item"};';
      cases.push({
        code: `${setup} ${values}.some(item => item === ${value});`,
        errors: [someErr],
        fixed: `${setup} ${values}.includes(${value});`,
        runtime: 'unchanged',
      });
    }
  }

  // String RegExp searches retain results across constructors and comparison polarity (must not autofix).
  for (const initializer of ['/a/', 'RegExp("a")', 'new RegExp("a", "i")']) {
    for (const method of ['indexOf', 'lastIndexOf'] as const) {
      for (const found of [false, true]) {
        for (const comparison of ['!== -1', '>= 0', '=== -1', '< 0']) {
          cases.push({
            code: `const pattern = ${initializer};\nconst value = ${found ? 'String(pattern)' : '"missing"'};\nvalue.${method}(pattern) ${comparison};`,
            runtime: 'no-fix',
          });
        }
      }
    }
  }

  // Known arrays with RegExp identity searches preserve runtime results.
  for (const initializer of [
    '[pattern]',
    'Array.of(pattern)',
    'Array.from([pattern])',
    'new Array(pattern)',
  ]) {
    for (const method of ['indexOf', 'lastIndexOf'] as const) {
      for (const search of [
        'pattern',
        '/a/',
        'new RegExp("a")',
        '(calls.push("read"), pattern)',
      ]) {
        const prefix = `const calls = [];\nconst pattern = /a/;\nconst values = ${initializer};\n`;
        const suffix = '\nJSON.stringify({result, calls});';
        cases.push({
          code: `${prefix}const result = values.${method}(${search}) !== -1;${suffix}`,
          errors: [method === 'indexOf' ? indexOfErr : lastIndexOfErr],
          fixed: `${prefix}const result = values.includes(${search});${suffix}`,
          runtime: 'unchanged',
        });
      }
    }
  }

  // Sequence search arguments & fromIndex arguments preserve evaluation order and results.
  for (const receiver of ['"abb"', '["a", "b", "b"]']) {
    for (const method of ['indexOf', 'lastIndexOf'] as const) {
      for (const needle of ['b', 'z']) {
        for (const [comparison, negative] of [
          ['!== -1', false],
          ['!= -1', false],
          ['> -1', false],
          ['>= 0', false],
          ['=== -1', true],
          ['== -1', true],
          ['<= -1', true],
          ['< 0', true],
        ] as const) {
          const header = `const calls = [];\nfunction getReceiver() { calls.push("receiver"); return ${receiver}; }\n`;
          const footer =
            '\nconst result = search();\nJSON.stringify({calls, result});';
          cases.push({
            code: `${header}function search() {return(getReceiver(/* receiver */).${method}((calls.push("first"), calls.push(/* search */ "second"), "${needle}"))) ${comparison};}${footer}`,
            errors: [method === 'indexOf' ? indexOfErr : lastIndexOfErr],
            fixed: `${header}function search() {return ${negative ? '!' : ''}getReceiver(/* receiver */).includes((calls.push("first"), calls.push(/* search */ "second"), "${needle}"));}${footer}`,
            runtime: 'unchanged',
          });
        }
      }
    }
    for (const fromIndex of [0, 2, 3, -1]) {
      for (const sequenceSearch of [false, true]) {
        const searchText = sequenceSearch
          ? '(calls.push("search"), "b")'
          : '"b"';
        cases.push({
          code: `const calls = [];\nconst result = ${receiver}.indexOf(${searchText}, (calls.push(/* keep */ "from"), ${fromIndex})) !== -1;\nJSON.stringify({calls, result});`,
          errors: [indexOfErr],
          fixed: `const calls = [];\nconst result = ${receiver}.includes(${searchText}, (calls.push(/* keep */ "from"), ${fromIndex}));\nJSON.stringify({calls, result});`,
          runtime: 'unchanged',
        });
      }
    }
  }

  return cases;
}

let root: string;
beforeAll(async () => {
  root = await fs.realpath(
    await fs.mkdtemp(path.join(tmpdir(), 'rslint-prefer-includes-')),
  );
  await fs.writeFile(
    path.join(root, 'tsconfig.json'),
    JSON.stringify({
      compilerOptions: {
        strict: true,
        allowJs: true,
        checkJs: true,
        target: 'ESNext',
        moduleDetection: 'force',
        types: [],
        noEmit: true,
      },
    }),
  );
});
afterAll(async () => {
  if (root) await cleanupTempDir(root);
});

function applyEdits(
  code: string,
  fixes: NonNullable<Diagnostic['fixes']>,
): string {
  return [...fixes]
    .sort((a, b) => b.startPos - a.startPos || b.endPos - a.endPos)
    .reduce(
      (text, edit) =>
        text.slice(0, edit.startPos) + edit.text + text.slice(edit.endPos),
      code,
    );
}

function expectedDiagnosticRanges(code: string, errors: ExpectedDiagnostic[]) {
  const ranges: {
    start: { line: number; column: number };
    end: { line: number; column: number };
  }[] = [];
  let cursor = 0;
  for (const err of errors) {
    const pattern = new RegExp(`(?:\\.|\\*/)\\s*(${err.method})\\b`, 'g');
    pattern.lastIndex = cursor;
    const match = pattern.exec(code);
    expect(match, `missing method ${err.method} in ${code}`).not.toBeNull();
    const methodOffset = match!.index + match![0].length - err.method.length;
    const before = code.slice(0, methodOffset);
    const line = before.split('\n').length;
    const column = before.length - before.lastIndexOf('\n');
    ranges.push({
      start: { line, column },
      end: { line, column: column + err.method.length },
    });
    cursor = methodOffset + err.method.length;
  }
  return ranges;
}

async function verifyCases(cases: MirrorCase[], typed = false) {
  const files = cases.map(({ extension = 'js' }, i) =>
    path.join(root, `${typed ? 'typed' : 'untyped'}-${i}.${extension}`),
  );
  const request = {
    workingDirectory: root,
    configDirectory: root,
    config: [
      {
        plugins: ['unicorn'],
        rules: { [ruleName]: 'error' },
        languageOptions: {
          parserOptions: {
            projectService: false,
            project: typed ? ['./tsconfig.json'] : false,
          },
        },
      },
    ],
    fileContents: Object.fromEntries(
      cases.map(({ code }, i) => [files[i], code]),
    ),
  };

  const result = await lint(request);
  expect(result.fileCount).toBe(cases.length);
  expect(result.ruleCount).toBe(1);

  const fixedResult = cases.some(({ runtime }) => runtime !== undefined)
    ? await lint({ ...request, fix: true })
    : undefined;
  const fixedFiles = new Map(
    Object.entries(fixedResult?.output ?? {}).map(([file, output]) => [
      path.resolve(root, file),
      output,
    ]),
  );

  for (const [i, item] of cases.entries()) {
    const file = files[i];
    const diagnostics = result.diagnostics.filter(
      (d) => path.resolve(root, d.filePath) === file,
    );
    const expectedErrors = item.errors ?? [];
    const expectedRanges = expectedDiagnosticRanges(item.code, expectedErrors);
    expect(
      diagnostics.map((d) => ({
        ruleName: d.ruleName,
        messageId: d.messageId,
        message: d.message,
        range: d.range,
      })),
      item.code,
    ).toEqual(
      expectedErrors.map((err, idx) => ({
        ruleName,
        messageId: err.messageId,
        message: err.message,
        range: expectedRanges[idx],
      })),
    );

    const fixes = diagnostics.flatMap((d) => d.fixes ?? []);
    expect(applyEdits(item.code, fixes), item.code).toBe(
      item.fixed ?? item.code,
    );

    const suggestions = diagnostics.flatMap((d) => d.suggestions ?? []);
    const suggested = suggestions.map((s) => ({
      messageId: s.messageId,
      message: s.message,
      output: applyEdits(item.code, s.fixes ?? []),
    }));
    expect(suggested, item.code).toEqual(
      item.suggested
        ? [
            {
              messageId: 'prefer-includes-over-some/suggestion',
              message: someSuggestionMessage,
              output: item.suggested,
            },
          ]
        : [],
    );

    if (item.runtime === 'no-fix') {
      expect(fixedFiles.has(file), item.code).toBe(false);
      expect(() => runInNewContext(item.code), item.code).not.toThrow();
    } else if (item.runtime === 'unchanged') {
      const output = fixedFiles.get(file);
      expect(output, item.code).toBe(item.fixed);
      expect(runInNewContext(output!), item.code).toBe(
        runInNewContext(item.code),
      );
    } else if (item.runtime) {
      expect(fixedFiles.has(file), item.code).toBe(false);
      expect(runInNewContext(item.code), item.code).toBe(item.runtime.before);
      expect(runInNewContext(suggested[0].output), item.code).toBe(
        item.runtime.suggested,
      );
    }
  }
}

describe(ruleName, () => {
  test('untyped syntax, snapshots, comments, and edits', () =>
    verifyCases(untypedCases, false));
  test('type-aware searches, iterators, RegExp, and boolean predicates', () =>
    verifyCases(typedCases, true));
  test('runtime behavior of autofixes and suggestions', () =>
    verifyCases(buildRuntimeCases(), false));
  test.skip('Vue template parser unavailable in native runner', () => {});
  test.skip('tsgo rejects unparenthesized TypeScript assertions before ** (TS1005)', () => {});
});
