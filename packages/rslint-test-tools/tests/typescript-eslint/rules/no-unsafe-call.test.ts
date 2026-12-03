// Upstream test cases from typescript-eslint v8.74.0.
// https://github.com/typescript-eslint/typescript-eslint/blob/v8.74.0/packages/eslint-plugin/tests/rules/no-unsafe-call.test.ts
import { RuleTester } from '@rslint/rule-tester';
import { config } from '../config';

new RuleTester({
  ...config,
  languageOptions: {
    ...config.languageOptions,
    parserOptions: {
      ...config.languageOptions?.parserOptions,
      project: './tsconfig.noImplicitThis.json',
    },
  },
}).run('no-unsafe-call', {
  valid: [
    `
function foo(x: () => void) {
  x();
}
    `,
    `
function foo(x?: { a: () => void }) {
  x?.a();
}
    `,
    `
function foo(x: { a?: () => void }) {
  x.a?.();
}
    `,
    'new Map();',
    'String.raw`foo`;',
    "const x = import('./foo');",
    // https://github.com/typescript-eslint/typescript-eslint/issues/1825
    `
let foo: any = 23;
String(foo); // ERROR: Unsafe call of an any typed value
    `,
    // TS 3.9 changed this to be safe
    `
function foo<T extends any>(x: T) {
  x();
}
    `,
    `
// create a scope since it's illegal to declare a duplicate identifier
// 'Function' in the global script scope.
{
  type Function = () => void;
  const notGlobalFunctionType: Function = (() => {}) as Function;
  notGlobalFunctionType();
}
    `,
    `
interface SurprisinglySafe extends Function {
  (): string;
}
declare const safe: SurprisinglySafe;
safe();
    `,
    `
interface CallGoodConstructBad extends Function {
  (): void;
}
declare const safe: CallGoodConstructBad;
safe();
    `,
    `
interface ConstructSignatureMakesSafe extends Function {
  new (): ConstructSignatureMakesSafe;
}
declare const safe: ConstructSignatureMakesSafe;
new safe();
    `,
    `
interface SafeWithNonVoidCallSignature extends Function {
  (): void;
  (x: string): string;
}
declare const safe: SafeWithNonVoidCallSignature;
safe();
    `,
    // Function has type FunctionConstructor, so it's not within this rule's purview
    `
new Function('lol');
    `,
    // Function has type FunctionConstructor, so it's not within this rule's purview
    `
Function('lol');
    `,
  ],
  invalid: [
    {
      code: `
function foo(x: any) {
  x();
}
      `,
      errors: [
        {
          messageId: 'unsafeCall',
          message: 'Unsafe call of an `any` typed value.',
          line: 3,
          column: 3,
          endLine: 3,
          endColumn: 4,
        },
      ],
    },
    {
      code: `
function foo(x: any) {
  x?.();
}
      `,
      errors: [
        {
          messageId: 'unsafeCall',
          message: 'Unsafe call of an `any` typed value.',
          line: 3,
          column: 3,
          endLine: 3,
          endColumn: 4,
        },
      ],
    },
    {
      code: `
function foo(x: any) {
  x.a.b.c.d.e.f.g();
}
      `,
      errors: [
        {
          messageId: 'unsafeCall',
          message: 'Unsafe call of an `any` typed value.',
          line: 3,
          column: 3,
          endLine: 3,
          endColumn: 18,
        },
      ],
    },
    {
      code: `
function foo(x: any) {
  x.a.b.c.d.e.f.g?.();
}
      `,
      errors: [
        {
          messageId: 'unsafeCall',
          message: 'Unsafe call of an `any` typed value.',
          line: 3,
          column: 3,
          endLine: 3,
          endColumn: 18,
        },
      ],
    },
    {
      code: `
function foo(x: { a: any }) {
  x.a();
}
      `,
      errors: [
        {
          messageId: 'unsafeCall',
          message: 'Unsafe call of an `any` typed value.',
          line: 3,
          column: 3,
          endLine: 3,
          endColumn: 6,
        },
      ],
    },
    {
      code: `
function foo(x: { a: any }) {
  x?.a();
}
      `,
      errors: [
        {
          messageId: 'unsafeCall',
          message: 'Unsafe call of an `any` typed value.',
          line: 3,
          column: 3,
          endLine: 3,
          endColumn: 7,
        },
      ],
    },
    {
      code: `
function foo(x: { a: any }) {
  x.a?.();
}
      `,
      errors: [
        {
          messageId: 'unsafeCall',
          message: 'Unsafe call of an `any` typed value.',
          line: 3,
          column: 3,
          endLine: 3,
          endColumn: 6,
        },
      ],
    },
    {
      code: `
function foo(x: any) {
  new x();
}
      `,
      errors: [
        {
          messageId: 'unsafeNew',
          message: 'Unsafe construction of an `any` typed value.',
          line: 3,
          column: 3,
          endLine: 3,
          endColumn: 10,
        },
      ],
    },
    {
      code: `
function foo(x: { a: any }) {
  new x.a();
}
      `,
      errors: [
        {
          messageId: 'unsafeNew',
          message: 'Unsafe construction of an `any` typed value.',
          line: 3,
          column: 3,
          endLine: 3,
          endColumn: 12,
        },
      ],
    },
    {
      code: `
function foo(x: any) {
  x\`foo\`;
}
      `,
      errors: [
        {
          messageId: 'unsafeTemplateTag',
          message: 'Unsafe use of an `any` typed template tag.',
          line: 3,
          column: 3,
          endLine: 3,
          endColumn: 4,
        },
      ],
    },
    {
      code: `
function foo(x: { tag: any }) {
  x.tag\`foo\`;
}
      `,
      errors: [
        {
          messageId: 'unsafeTemplateTag',
          message: 'Unsafe use of an `any` typed template tag.',
          line: 3,
          column: 3,
          endLine: 3,
          endColumn: 8,
        },
      ],
    },
    {
      code: `
const methods = {
  methodA() {
    return this.methodB()
  },
  methodB() {
    return true
  },
};
      `,
      errors: [
        {
          messageId: 'unsafeCallThis',
          message:
            'Unsafe call of an `any` typed value. `this` is typed as an `any`.\nYou can try to fix this by turning on the `noImplicitThis` compiler option, or adding a `this` parameter to the function.',
          line: 4,
          column: 12,
          endLine: 4,
          endColumn: 24,
        },
      ],
    },
    {
      code: `
const methods = {
  methodB() {
    return true
  },
  methodC() {
    return this()
  }
};
      `,
      errors: [
        {
          messageId: 'unsafeCallThis',
          message:
            'Unsafe call of an `any` typed value. `this` is typed as an `any`.\nYou can try to fix this by turning on the `noImplicitThis` compiler option, or adding a `this` parameter to the function.',
          line: 7,
          column: 12,
          endLine: 7,
          endColumn: 16,
        },
      ],
    },
    {
      code: `
const t: Function = () => {};
t();
      `,
      errors: [
        {
          messageId: 'unsafeCall',
          message: 'Unsafe call of a `Function` typed value.',
          line: 3,
          column: 1,
          endLine: 3,
          endColumn: 2,
        },
      ],
    },
    {
      code: `
const f: Function = () => {};
f\`oo\`;
      `,
      errors: [
        {
          messageId: 'unsafeTemplateTag',
          message: 'Unsafe use of a `Function` typed template tag.',
          line: 3,
          column: 1,
          endLine: 3,
          endColumn: 2,
        },
      ],
    },
    {
      code: `
declare const maybeFunction: unknown;
if (typeof maybeFunction === 'function') {
  maybeFunction('call', 'with', 'any', 'args');
}
      `,
      errors: [
        {
          messageId: 'unsafeCall',
          message: 'Unsafe call of a `Function` typed value.',
          line: 4,
          column: 3,
          endLine: 4,
          endColumn: 16,
        },
      ],
    },
    {
      code: `
interface Unsafe extends Function {}
declare const unsafe: Unsafe;
unsafe();
      `,
      errors: [
        {
          messageId: 'unsafeCall',
          message: 'Unsafe call of a `Function` typed value.',
          line: 4,
          column: 1,
          endLine: 4,
          endColumn: 7,
        },
      ],
    },
    {
      code: `
interface Unsafe extends Function {}
declare const unsafe: Unsafe;
unsafe\`bad\`;
      `,
      errors: [
        {
          messageId: 'unsafeTemplateTag',
          message: 'Unsafe use of a `Function` typed template tag.',
          line: 4,
          column: 1,
          endLine: 4,
          endColumn: 7,
        },
      ],
    },
    {
      code: `
interface Unsafe extends Function {}
declare const unsafe: Unsafe;
new unsafe();
      `,
      errors: [
        {
          messageId: 'unsafeNew',
          message: 'Unsafe construction of a `Function` typed value.',
          line: 4,
          column: 1,
          endLine: 4,
          endColumn: 13,
        },
      ],
    },
    {
      code: `
interface UnsafeToConstruct extends Function {
  (): void;
}
declare const unsafe: UnsafeToConstruct;
new unsafe();
      `,
      errors: [
        {
          messageId: 'unsafeNew',
          message: 'Unsafe construction of a `Function` typed value.',
          line: 6,
          column: 1,
          endLine: 6,
          endColumn: 13,
        },
      ],
    },
    {
      code: `
interface StillUnsafe extends Function {
  property: string;
}
declare const unsafe: StillUnsafe;
unsafe();
      `,
      errors: [
        {
          messageId: 'unsafeCall',
          message: 'Unsafe call of a `Function` typed value.',
          line: 6,
          column: 1,
          endLine: 6,
          endColumn: 7,
        },
      ],
    },
    {
      code: `
let value: NotKnown;
value();
      `,
      errors: [
        {
          messageId: 'errorCall',
          message: 'Unsafe call of a type that could not be resolved.',
          line: 3,
          column: 1,
          endLine: 3,
          endColumn: 6,
        },
      ],
    },
    {
      code: `
let value: NotKnown;
value\`\`;
      `,
      errors: [
        {
          messageId: 'errorTemplateTag',
          message:
            'Unsafe use of a template tag whose type could not be resolved.',
          line: 3,
          column: 1,
          endLine: 3,
          endColumn: 6,
        },
      ],
    },
    {
      code: `
let value: NotKnown;
new value();
      `,
      errors: [
        {
          messageId: 'errorNew',
          message: 'Unsafe construction of a type that could not be resolved.',
          line: 3,
          column: 1,
          endLine: 3,
          endColumn: 12,
        },
      ],
    },
    {
      code: `
function callThis(this: NotKnown) {
  this();
}
      `,
      errors: [
        {
          messageId: 'errorCallThis',
          message: 'Unsafe call of a `this` type that could not be resolved.',
          line: 3,
          column: 3,
          endLine: 3,
          endColumn: 7,
        },
      ],
    },
    {
      code: `
function callThis(this: NotKnown) {
  this.method();
}
      `,
      errors: [
        {
          messageId: 'errorCallThis',
          message: 'Unsafe call of a `this` type that could not be resolved.',
          line: 3,
          column: 3,
          endLine: 3,
          endColumn: 14,
        },
      ],
    },
  ],
});
