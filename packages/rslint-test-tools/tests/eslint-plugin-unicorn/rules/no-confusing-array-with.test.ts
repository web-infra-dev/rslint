// Ported from eslint-plugin-unicorn v81.0.2. See LICENSE.
// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/test/no-confusing-array-with.js
import { RuleTester } from '../rule-tester';

const tester = new RuleTester();

const errNegativeIndex = {
  messageId: 'negative-index',
  message: 'Avoid using a negative index with `Array#with()`.',
};

const errLengthIndex = {
  messageId: 'length-index',
  message: 'Avoid using `.length` as the index in `Array#with()`.',
};

const js = (code: string) => ({
  code,
  filename: 'file.js',
  languageOptions: {
    parserOptions: { project: false as const, projectService: false },
  },
});

const ts = (code: string) => ({ code, filename: 'file.ts' });

tester.run('no-confusing-array-with', null as never, {
  valid: [
    // Known non-array receiver (type information)
    ts('function f(foo: Set<number>) { foo.with(-1, value); }'),
    ts(
      'function f(foo: {with(index: number, value: unknown): void}) { foo.with(-1, value); }',
    ),
    // Any other constructed receiver is a known non-array, no type information needed
    ...[
      'const foo = new Foo(); foo.with(-1, value);',
      'array.with(index, value)',
      'array.with(0, value)',
      'array.with(1, value)',
      'array.with(+1, value)',
      'array.with(-0, value)',
      'array.with(-0.5, value)',
      'array.with(array.length - 1, value)',
      'array.with(otherArray.length, value)',
      // Nested unary expressions resolve to a positive index.
      'array.with(- -1, value)',
      'array.with(-(-(1)), value)',
      'array.with(index)',
      'array.with(index, value, extra)',
      'array["with"](-1, value)',
      'array?.with(-1, value)',
      'array.with?.(-1, value)',
      'with_(-1, value)',
    ].map(js),
    // TypeScript snapshot group
    ...[
      'array.with(0 as const, value)',
      'array.with(<number>0, value)',
      'array.with(0!, value)',
      'array.with(0 satisfies number, value)',
    ].map(ts),
  ],
  invalid: [
    ...[
      ['array.with(-1, value)', errNegativeIndex],
      ['array.with(-2, value)', errNegativeIndex],
      ['array.with(-1.5, value)', errNegativeIndex],
      ['array.with(- 1, value)', errNegativeIndex],
      // Nested unary expressions resolve to a negative index.
      ['array.with(- - -1, value)', errNegativeIndex],
      ['array.with(-(-(-1)), value)', errNegativeIndex],
      ['array.with(-1)', errNegativeIndex],
      ['array.with(-1, value, extra)', errNegativeIndex],
      ['array.with(array.length, value)', errLengthIndex],
      ['array.with(array.length)', errLengthIndex],
      ['array.with(array.length, value, extra)', errLengthIndex],
      ['object.items.with(object.items.length, value)', errLengthIndex],
    ].map(([code, error]) => ({
      ...js(code as string),
      errors: [error as typeof errNegativeIndex],
    })),
    // TypeScript snapshot group
    ...[
      ['array.with(-1 as const, value)', errNegativeIndex],
      ['array.with(<number>-1, value)', errNegativeIndex],
      ['array.with(-1!, value)', errNegativeIndex],
      ['array.with(-1 satisfies number, value)', errNegativeIndex],
      ['array.with(array.length as number, value)', errLengthIndex],
      ['array.with(<number>array.length, value)', errLengthIndex],
      ['array.with(array.length!, value)', errLengthIndex],
      ['array.with(array.length satisfies number, value)', errLengthIndex],
      ['array.with((array satisfies number[]).length, value)', errLengthIndex],
      ['(array satisfies number[]).with(array.length, value)', errLengthIndex],
      [
        'object.items.with((object satisfies {items: unknown[]}).items.length, value)',
        errLengthIndex,
      ],
      [
        '(object satisfies {items: unknown[]}).items.with(object.items.length, value)',
        errLengthIndex,
      ],
      // A receiver that is known to be an array must still be reported
      ['function f(foo: number[]) { foo.with(-1, value); }', errNegativeIndex],
      // A typed array shares `Array#with()` and its negative-index handling, however it is spelled
      [
        'function f(foo: Uint8Array) { foo.with(-1, value); }',
        errNegativeIndex,
      ],
      ['const foo = new Uint8Array(); foo.with(-1, value);', errNegativeIndex],
      // A union is only skipped when every member is a known non-array, so one array member is enough to report
      [
        'function f(foo: Uint8Array | number[]) { foo.with(-1, value); }',
        errNegativeIndex,
      ],
      [
        'function f(foo: number[] | Set<number>) { foo.with(-1, value); }',
        errNegativeIndex,
      ],
    ].map(([code, error]) => ({
      ...ts(code as string),
      errors: [error as typeof errNegativeIndex],
    })),
  ],
});
