// Ported from eslint-plugin-unicorn v81.0.2. See LICENSE.
// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/test/prefer-array-slice.js
import { RuleTester } from '../rule-tester';

const tester = new RuleTester();

const js = (code: string) => ({
  code,
  filename: 'file.js',
  languageOptions: {
    parserOptions: { project: false as const, projectService: false },
  },
});

const tsSyntaxOnly = (code: string) => ({
  code,
  filename: 'file.ts',
  languageOptions: {
    parserOptions: { project: false as const, projectService: false },
  },
});

const tsTypeAware = (code: string) => ({
  code,
  filename: 'file.ts',
});

const error = {
  messageId: 'prefer-array-slice/error',
  message:
    'Prefer `Array#slice()` over `Array#splice()` when reading from the returned array.',
};

tester.run('prefer-array-slice', null as never, {
  valid: [
    // JavaScript
    ...[
      'array.splice(index)',
      'array.splice(index, 1)[0]',
      'array.splice(index, deleteCount)[0]',
      'array.splice(index).shift()',
      'array.splice(index).length',
      'array.splice(index).at()',
      'array.splice(index).at(0, extra)',
      'array.splice(index)[0] = value',
      'array.splice(index)["length"] = value',
      'delete array.splice(index)[0]',
      'array["splice"](index)[0]',
      'array[splice](index)[0]',
      'array?.splice(index)[0]',
      'array.splice?.(index)[0]',
      'splice(index)[0]',
      'const object = {splice() { return []; }}; object.splice(index)[0]',
      '({splice() { return []; }}).splice(index)[0]',
      'const object = {splice() { return []; }, method() { return this.splice(0)[0]; }}',
      'class Custom { splice() { return []; } method() { return this.splice(0)[0]; } }',
      'class ArraySubclass extends Array { static method() { return this.splice(0)[0]; } }',
      'class Custom { splice() { return []; } } const Array = Custom; class ArraySubclass extends Array {} new ArraySubclass().splice(0)[0]',
      'class Custom { splice() { return []; } } let BaseArray = Array; BaseArray = Custom; class ArraySubclass extends BaseArray {} new ArraySubclass().splice(0)[0]',
    ].map(js),

    // TypeScript (syntax-only)
    ...[
      'array.splice(index, 1 as const)[0]',
      '(array as string[])?.splice(index)[0]',
      'declare const set: Set<string>; set.splice(index)[0]',
      'declare const string: string; string.splice(index)[0]',
      'interface Custom { splice(index: number): string[]; } declare const value: Custom; value.splice(index)[0]',
      'interface Custom { splice(index: number): string[]; } declare const value: string[] | Custom; value.splice(index)[0]',
      'interface Custom { splice(index: number): string[]; } declare const value: string[] | Custom; (value as string[] | Custom).splice(index)[0]',
      'interface Custom { splice(index: number): string[]; } function method(this: Custom) { return this.splice(0)[0]; }',
      'class Custom { splice(): string[] { return []; } } const Array = Custom; class ArraySubclass extends Array {} declare const array: ArraySubclass; array.splice(0)[0]',
    ].map(tsSyntaxOnly),

    // TypeScript (type-aware)
    ...[
      'class Custom { splice() { return [1]; } } function getValue(): Custom { return new Custom(); } const value = getValue(); value.splice(0)[0]',
      'interface Custom { splice(index: number): string[]; } function getValue(): string[] | Custom { return []; } const value = getValue(); value.splice(0)[0]',
    ].map(tsTypeAware),
  ],
  invalid: [
    // JavaScript
    ...[
      'process.argv.splice(2)[0]',
      'array.splice(index)[0]',
      'array.splice(index)[offset]',
      'array.splice(index).at(0)',
      'object.array.splice(index)[0]',
      'array.splice(/* comment */ index)[0]',
      'const array = []; array.splice(index)[0]',
      'const BaseArray = Array; class ArraySubclass extends BaseArray {} new ArraySubclass().splice(0)[0]',
      'const ArraySubclass = class extends Array {}; new ArraySubclass().splice(0)[0]',
      'class ArraySubclass extends Array {} new ArraySubclass().splice(0)[0]',
      'class ArraySubclass extends Array {} const array = new ArraySubclass(); array.splice(0)[0]',
      'class ArraySubclass extends Array { method() { return this.splice(0)[0]; } }',
    ].map((code) => ({
      ...js(code),
      errors: [error],
    })),

    // TypeScript (syntax-only)
    ...[
      'array.splice(index as number)[0]',
      'array.splice(<number>index)[0]',
      'array.splice(index!)[0]',
      'array.splice(index satisfies number)[0]',
      '(array as string[]).splice(index)[0]',
      'declare const array: string[]; array.splice(index)[0]',
      'type Strings = string[]; declare const array: Strings; array.splice(index)[0]',
      'declare const value: unknown; value.splice(index)[0]',
      'type Value = Value; declare const value: Value; value.splice(index)[0]',
      'const array = array; array.splice(index)[0]',
      'function method(this: string[]) { return this.splice(0)[0]; }',
      'class ArraySubclass extends Array<number> {} declare const array: ArraySubclass; array.splice(0)[0]',
      'const BaseArray = Array; class ArraySubclass extends BaseArray {} declare const array: ArraySubclass; array.splice(0)[0]',
      'class ArraySubclass extends Array<number> {} const array = new ArraySubclass(); array.splice(0)[0]',
    ].map((code) => ({
      ...tsSyntaxOnly(code),
      errors: [error],
    })),

    // TypeScript (type-aware)
    ...[
      'function getArray(): string[] { return []; } const array = getArray(); array.splice(0)[0]',
      'declare const ArrayConstructor: typeof Array; new ArrayConstructor().splice(0)[0]',
      'class ArraySubclass extends Array<number> {} const array = new ArraySubclass(); array.splice(0)[0]',
    ].map((code) => ({
      ...tsTypeAware(code),
      errors: [error],
    })),
  ],
});
