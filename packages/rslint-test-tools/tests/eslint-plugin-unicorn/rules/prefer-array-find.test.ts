// Ported from eslint-plugin-unicorn v81.0.2. See LICENSE.
// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/test/prefer-array-find.js
import { RuleTester } from '../rule-tester';

const tester = new RuleTester();

const errZeroIndex = {
  messageId: 'error-zero-index',
  message: 'Prefer `.find(…)` over `.filter(…)[0]`.',
};
const errShift = {
  messageId: 'error-shift',
  message: 'Prefer `.find(…)` over `.filter(…).shift()`.',
};
const errPop = {
  messageId: 'error-pop',
  message: 'Prefer `.findLast(…)` over `.filter(…).pop()`.',
};
const errAtZero = {
  messageId: 'error-at-zero',
  message: 'Prefer `.find(…)` over `.filter(…).at(0)`.',
};
const errAtMinusOne = {
  messageId: 'error-at-minus-one',
  message: 'Prefer `.findLast(…)` over `.filter(…).at(-1)`.',
};
const errSliceMinusOne = {
  messageId: 'error-slice-minus-one',
  message: 'Prefer `.findLast(…)` over `.filter(…).slice(-1)`.',
};
const errDestructuringDeclaration = {
  messageId: 'error-destructuring-declaration',
  message: 'Prefer `.find(…)` over destructuring `.filter(…)`.',
};
const errDestructuringAssignment = {
  messageId: 'error-destructuring-assignment',
  message: 'Prefer `.find(…)` over destructuring `.filter(…)`.',
};
const errVariable = {
  messageId: 'error-variable',
  message: 'Prefer `.find(…)` over `.filter(…)`.',
};

const js = (code: string) => ({
  code,
  filename: 'file.js',
  languageOptions: {
    parserOptions: { project: false as const, projectService: false },
  },
});
const ts = (code: string) => ({ code, filename: 'file.ts' });
const tsx = (code: string) => ({ code, filename: 'file.tsx' });

tester.run('prefer-array-find', null as never, {
  valid: [
    // JSDoc type annotations
    ...[
      '/** @param {Map<string, number>} values */ function run(values) { return values.filter(value => value > 0)[0]; }',
      '/** @returns {Set<number>} */ function read() { return source; } read().filter(value => value > 0).shift();',
      '/** @param {() => string} read */ function run(read) { return read().filter(value => value > 0).at(0); }',
      '/** @type {ReadonlySet<number>} */ const values = source; const alias = values; alias.filter(value => value > 0).pop();',
    ].flatMap((code) => [js(code), ts(code)]),

    // TypeScript annotation wins over JSDoc
    ts(
      '/** @param {Array<number>} values */ function run(values: Set<number>) { return values.filter(value => value > 0)[0]; }',
    ),

    // Indexed calls retain their original receiver
    ...[
      'const items = array.filter(value => true); items[0]();',
      'let foo = array.filter(bar);foo[0](foo[0])[foo[0]];',
      'const items = array.filter(value => true); items[0]`template`;',
    ].map(js),
    ts('const items = array.filter(value => true); items[0]!();'),

    // `[0]`
    ...[
      'array.find(foo)',
      'array.filter(foo)',
      'array.filter(foo)[+0]',
      'array.filter(foo)[-0]',
      'array.filter(foo)[1-1]',
      'array.filter(foo)["0"]',
      'array.filter(foo).first',
      'array.filter[0]',
      'filter(foo)[0]',
      'array["filter"](foo)[0]',
      'array[filter](foo)[0]',
      'array.notFilter(foo)[0]',
      'array.filter()[0]',
      'array.filter(foo, thisArgument, extraArgument)[0]',
      'array.filter(...foo)[0]',
      'array.filter(foo)[0] += 1',
      '++ array.filter(foo)[0]',
      'array.filter(foo)[0]--',
      'delete array.filter(foo)[0]',
      '[array.filter(foo)[0] = 1] = []',
      'const foo = array.filter(Boolean); foo[0] = 1;',
      'const foo = array.filter(Boolean); foo[0]++;',
      'const foo = array.filter(Boolean); delete foo[0];',
      'const foo = array.filter(Boolean); for (foo[0] of x) {}',
      'const foo = array.filter(Boolean); ({x: foo[0]} = o);',
      'let foo = array.filter(Boolean); foo[0] += 1;',
    ].map(js),
    ts('function f(foo: Set<number>) { return foo.filter(fn)[0]; }'),

    // `.shift()`
    ...[
      'array.filter(foo).shift',
      'shift(array.filter(foo))',
      'array.filter(foo)["shift"]()',
      'array.filter(foo)[shift]()',
      'array.filter(foo).notShift()',
      'array.filter(foo).shift(extraArgument)',
      'array.filter(foo).shift(...[])',
      'array.filter.shift()',
      'filter(foo).shift()',
      'array["filter"](foo).shift()',
      'array[filter](foo).shift()',
      'array.notFilter(foo).shift()',
      'array.filter().shift()',
      'array.filter(foo, thisArgument, extraArgument).shift()',
      'array.filter(...foo).shift()',
    ].map(js),

    // `const [foo] =`
    ...[
      'function a([foo] = array.filter(bar1)) {}',
      'const foo = array.filter(bar)',
      'const items = array.filter(bar)',
      'const {0: foo} = array.filter(bar)',
      'const [] = array.filter(bar)',
      'const [foo, another] = array.filter(bar)',
      'const [, foo] = array.filter(bar)',
      'const [,] = array.filter(bar)',
      'const [...foo] = array.filter(bar)',
      'const [foo] = array.filter',
      'const [foo] = filter(bar)',
      'const [foo] = array["filter"](bar)',
      'const [foo] = array[filter](bar)',
      'const [foo] = array.notFilter(bar)',
      'const [foo] = array.filter()',
      'const [foo] = array.filter(bar, thisArgument, extraArgument)',
      'const [foo] = array.filter(...bar)',
    ].map(js),

    // `[foo] =`
    ...[
      'function a([foo] = array.filter(bar)) {}',
      'const matches = ([first] = array.filter(value => value > 0));',
      'function getMatches() { return ([first] = array.filter(predicate)); }',
      'for (; ([first] = array.filter(predicate)); ) {}',
      'const getMatches = () => ([first] = array.filter(value => value > 0));',
      'const matches = (prepare(), [first] = array.filter(value => value > 0));',
      'foo = array.filter(bar)',
      'items = array.filter(bar)',
      '({foo} = array.filter(bar))',
      '[] = array.filter(bar)',
      '[foo, another] = array.filter(bar)',
      '[, foo] = array.filter(bar)',
      '[,] = array.filter(bar)',
      '[...foo] = array.filter(bar)',
      '[foo] = array.filter',
      '[foo] = filter(bar)',
      '[foo] = array["filter"](bar)',
      '[foo] = array[filter](bar)',
      '[foo] = array.notFilter(bar)',
      '[foo] = array.filter()',
      '[foo] = array.filter(bar, thisArgument, extraArgument)',
      '[foo] = array.filter(...bar)',
    ].map(js),
    ts(
      'const matches = ([first] = array.filter(value => value > 0)) as number[];',
    ),

    // `const foo = array.filter(); foo[0]; [bar] = foo`
    ...[
      'const foo = array.find(bar), first = foo[0];',
      'const foo = array.filter(bar), first = notFoo[0];',
      'const foo = array.filter(bar), first = foo[+0];',
      'const foo2 = array.filter(bar); first = foo;',
      'const foo = array.filter(bar), first = a[foo][0];',
      'const foo = array.filter(bar), first = foo[-0];',
      'const foo = array.filter(bar), first = foo[1-1];',
      'const foo = array.filter(bar), first = foo["0"];',
      'const foo = array.filter(bar), first = foo.first;',
      'foo = array.filter(bar); const first = foo[+0];',
      'const {foo} = array.filter(bar), first = foo[0];',
      'const foo = array.filter(bar);\ndoSomething(foo);\nconst first = foo[0];',
      'var foo = array.filter(bar);\nvar foo = array.filter(bar);\nconst first = foo[0];',
      'export const foo = array.filter(bar);\nconst first = foo[0];',
      'const foo = array.find(bar); const [first] = foo;',
      'const foo = array.find(bar); [first] = foo;',
      'const foo = array.filter(bar); const [first] = notFoo;',
      'const foo = array.filter(bar); [first] = notFoo;',
      'const matches = array.filter(value => value > 0); consume(([first] = matches));',
      'const foo = array.filter(bar); const first = foo;',
      'const foo = array.filter(bar); first = foo;',
      'const foo = array.filter(bar); const {0: first} = foo;',
      'const foo = array.filter(bar); ({0: first} = foo);',
      'const foo = array.filter(bar); const [] = foo;',
      'const foo = array.filter(bar); const [first, another] = foo;',
      'const foo = array.filter(bar); [first, another] = foo;',
      'const foo = array.filter(bar); const [,first] = foo;',
      'const foo = array.filter(bar); [,first] = foo;',
      'const foo = array.filter(bar); const [,] = foo;',
      'const foo = array.filter(bar); [,] = foo;',
      'const foo = array.filter(bar); const [...first] = foo;',
      'const foo = array.filter(bar); [...first] = foo;',
      'const foo = array.filter(bar);\nfunction a([bar] = foo) {}',
      'const foo = array.filter; const first = foo[0]',
      'const foo = filter(bar); const first = foo[0]',
      'const foo = array["filter"](bar); const first = foo[0]',
      'const foo = array[filter](bar); const first = foo[0]',
      'const foo = array.notFilter(bar); const first = foo[0]',
      'const foo = array.filter(); const first = foo[0]',
      'const foo = array.filter(bar, thisArgument, extraArgument); const first = foo[0]',
      'const foo = array.filter(...bar); const first = foo[0]',
      'const item = array.find(bar), first = item;',
      'let items = array.filter(bar); console.log(items[0]); items = [1,2,3]; console.log(items[0]);',
    ].map(js),

    // `checkFromLast: false`
    ...[
      'array.filter(foo).pop()',
      'array.filter(foo).at(-1)',
      'array.filter(foo).slice(-1)[0]',
      'array.filter(foo).slice(-1).pop()',
      'array.filter(foo).slice(-1).shift()',
    ].map((code) => ({ ...js(code), options: [{ checkFromLast: false }] })),

    // `.pop()`, `.at(-1)`, `.slice(-1)`, `.at(0)`
    ...[
      'array.filter(foo).pop',
      'pop(array.filter(foo))',
      'array.filter(foo)["pop"]()',
      'array.filter(foo)[pop]()',
      'array.filter(foo).notPop()',
      'array.filter(foo).pop(extraArgument)',
      'array.filter(foo).pop(...[])',
      'array.filter(foo).at',
      'at(array.filter(foo), -1)',
      'array.filter(foo)["at"](-1)',
      'array.filter(foo)[at](-1)',
      'array.filter(foo).notAt(-1)',
      'array.filter(foo).at()',
      'array.filter(foo).at(-1, extraArgument)',
      'array.filter(foo).at(...[-1])',
      'array.filter(foo).at(1)',
      'array.filter(foo).at(+1)',
      'const ONE = 1; array.filter(foo).at(-ONE)',
      'const MINUS_ONE = -1; array.filter(foo).at(MINUS_ONE)',
      'array.filter(foo).at(-2)',
      'array.filter(foo).at(-(-1))',
      'array.filter(foo).at(-1.)',
      'array.filter(foo).at(-0b1)',
      'array.filter(foo).at(-"1")',
      'array.filter(foo).slice[0]',
      'array.filter(foo)["slice"](-1)[0]',
      'array.filter(foo)?.slice(-1)[0]',
      'array.filter(foo).slice(-1)?.[0]',
      'array.filter(foo).slice(-1)?.pop()',
      'array.filter(foo).slice(-1)?.shift()',
      'array.filter(foo).slice(-1)[0] = bar',
      'array.filter?.(foo).slice(-1)[0]',
      'array.filter(foo)?.at(0)',
      'array.filter(foo).at(+0)',
      'array.filter(foo).at(0b0)',
      'array.filter(foo).at("0")',
    ].map(js),
    ts('function f(foo: Set<number>) { return foo.filter(fn).slice(-1)[0]; }'),

    // Type annotation on identifier variable declarator
    ...[
      'const items: string[] = list.filter(fn); console.log(items[0]);',
      'let items: string[] = list.filter(fn); console.log(items[0]);',
      'const items: ReadonlyArray<string> = list.filter(fn); console.log(items[0]);',
      'const items: string[] = list.filter(fn); const [first] = items;',
    ].map(ts),
  ],

  invalid: [
    // Keyword spacing around destructuring declaration
    {
      ...js('const[first] = array.filter(value => value > 0);'),
      errors: [errDestructuringDeclaration],
    },
    {
      ...js('for (let[first] = array.filter(predicate); first; ) {}'),
      errors: [errDestructuringDeclaration],
    },
    {
      ...js(
        'const matches = array.filter(value => value > 0); var[first] = matches;',
      ),
      errors: [errVariable],
    },
    {
      ...js(
        'const initial = 0,[first] = array.filter(value => value > initial);',
      ),
      errors: [errDestructuringDeclaration],
    },
    {
      ...js('const[{name}] = array.filter(value => value);'),
      errors: [errDestructuringDeclaration],
    },

    // JSDoc typed receivers
    ...[
      [
        '/** @param {Uint8Array} values */ function run(values) { return values.filter(value => value > 0).at(0); }',
        errAtZero,
      ] as const,
      [
        '/** @returns {Array<number>} */ function read() { return source; } read().filter(value => value > 0).pop();',
        errPop,
      ] as const,
      [
        '/** @param {?Array<number>} values */ function run(values) { return values?.filter(value => value > 0).shift(); }',
        errShift,
      ] as const,
      [
        '/** @param {Array<number> | Set<number>} values */ function run(values) { return values.filter(value => value > 0)[0]; }',
        errZeroIndex,
      ] as const,
      [
        '/** @param {() => Array<number>} read */ function run(read) { return read().filter(predicate).slice(-1)[0]; }',
        errSliceMinusOne,
      ] as const,
      [
        '/** @param {Array<number>} values */ function run(values) { return values.filter(value => value > 0) /* keep */ [0]; }',
        errZeroIndex,
      ] as const,
    ].flatMap(([code, error]) => [
      { ...js(code), errors: [error] },
      { ...ts(code), errors: [error] },
    ]),
    {
      ...ts(
        '/** @param {Map<string, number>} values */ function run(values: Uint8Array) { return values.filter(value => value > 0)[0]; }',
      ),
      errors: [errZeroIndex],
    },

    // Indexed calls retain their original receiver
    ...[
      'array.filter(value => true)[0]()',
      'array.filter(predicate)[0]()',
      'array.filter(value => true)[0]?.()',
      'array.filter(value => true)[0]`template`',
      'array?.filter(value => true)[0]()',
      '(array?.filter(value => true)[0])()',
    ].map((code) => ({ ...js(code), errors: [errZeroIndex] })),
    ...[
      'array.filter(value => true).slice(-1)[0]()',
      'array.filter(value => true).slice(-1)[0]`template`',
    ].map((code) => ({ ...js(code), errors: [errSliceMinusOne] })),
    ...[
      'array.filter(value => true)[0]!()',
      '(array.filter(value => true)[0] as Function)()',
      '(array.filter(value => true)[0] satisfies Function)`template`',
    ].map((code) => ({ ...ts(code), errors: [errZeroIndex] })),
    {
      ...ts('array.filter(value => true).slice(-1)[0]!()'),
      errors: [errSliceMinusOne],
    },

    // JSX & TS expressions
    {
      ...tsx('const view = <div>{values.filter(predicate)[0]}</div>;'),
      errors: [errZeroIndex],
    },
    {
      ...ts(
        'const selected = ((values as number[]).filter(predicate)).at(-1);',
      ),
      errors: [errAtMinusOne],
    },
    {
      ...ts('values!.filter(predicate).at(0);'),
      errors: [errAtZero],
    },
    {
      ...ts('function f(array: Int8Array) { return array.filter(foo)[0]; }'),
      errors: [errZeroIndex],
    },

    // Core patterns
    { ...js('array.filter(foo)[0]'), errors: [errZeroIndex] },
    { ...js('array?.filter(foo)[0]'), errors: [errZeroIndex] },
    { ...js('array.filter(foo, thisArgument)[0]'), errors: [errZeroIndex] },
    { ...js('array.filter(foo).shift()'), errors: [errShift] },
    { ...js('array?.filter(foo).shift()'), errors: [errShift] },
    {
      ...js('const [foo] = array.filter(bar)'),
      errors: [errDestructuringDeclaration],
    },
    {
      ...js('export const [foo] = array.filter(bar)'),
      errors: [errDestructuringDeclaration],
    },
    {
      ...js('const [foo = baz] = array.filter(bar)'),
      errors: [errDestructuringDeclaration],
    },
    {
      ...js('[foo] = array.filter(bar)'),
      errors: [errDestructuringAssignment],
    },
    {
      ...js('[{foo}] = array.filter(fn);'),
      errors: [errDestructuringAssignment],
    },
    {
      ...js(
        'const available = ([first] = array.filter(value => value > 0), true);',
      ),
      errors: [errDestructuringAssignment],
    },
    {
      ...js('[foo = baz] = array.filter(bar)'),
      errors: [errDestructuringAssignment],
    },
    {
      ...js('const foo = array.filter(bar); const first = foo[0];'),
      errors: [errVariable],
    },
    {
      ...js('const items = array.filter(bar); console.log(items[0]);'),
      errors: [errVariable],
    },
    {
      ...js('const packages = array.filter(bar); console.log(packages[0]);'),
      errors: [errVariable],
    },
    {
      ...js('const symbols = array.filter(bar); console.log(symbols[0]);'),
      errors: [errVariable],
    },
    { ...js('array.filter(foo).at(0)'), errors: [errAtZero] },
    { ...js('array?.filter(foo).at(0)'), errors: [errAtZero] },
    { ...js('array.filter(foo).pop()'), errors: [errPop] },
    { ...js('array.filter(foo).at(-1)'), errors: [errAtMinusOne] },
    { ...js('array.filter(foo).slice(-1)[0]'), errors: [errSliceMinusOne] },
    { ...js('array.filter(foo).slice(-1).pop()'), errors: [errSliceMinusOne] },
    {
      ...js('array.filter(foo).slice(-1).shift()'),
      errors: [errSliceMinusOne],
    },
    { ...js('(array.filter(foo)).slice(-1)[0]'), errors: [errSliceMinusOne] },
    { ...ts('array.filter(foo).slice(-1)[0]!'), errors: [errSliceMinusOne] },

    // Mixed multi-diagnostic ordering
    {
      ...js(
        'const quz = array.filter(fn);\nconst [foo] = array.filter(quz[0]);\n[{bar: baz}] = foo[\n\tarray.filter(fn)[0]\n].filter(\n\tarray.filter(fn).shift()\n);',
      ),
      errors: [
        errVariable,
        errDestructuringDeclaration,
        errZeroIndex,
        errDestructuringAssignment,
        errShift,
      ],
    },
    {
      ...js(
        'const quz = array.find(fn);\nconst [foo] = array.filter(quz);\n({bar: baz} = foo[\n\tarray.filter(fn)[0]\n].find(\n\tarray.filter(fn).shift()\n));',
      ),
      errors: [errDestructuringDeclaration, errZeroIndex, errShift],
    },

    // Side-effect callbacks and inline callbacks
    {
      ...js('const item = values.filter(value => log(value))[0];'),
      errors: [errZeroIndex],
    },
    {
      ...js(
        'const item = values.filter(function (value) { seen.add(value); return value > 0; }).pop();',
      ),
      errors: [errPop],
    },
    {
      ...js(
        'const [item] = values.filter((value = getDefault()) => value > 0);',
      ),
      errors: [errDestructuringDeclaration],
    },
    {
      ...js(
        'const item = values.filter(async value => await check(value)).at(0);',
      ),
      errors: [errAtZero],
    },
    {
      ...js(
        'const item = values.filter(value => value.id === id, context)[0];',
      ),
      errors: [errZeroIndex],
    },
    {
      ...js(
        'const item = values.filter(function (value) { return value.id === id; }).slice(-1).pop();',
      ),
      errors: [errSliceMinusOne],
    },

    // Comments in replaced range withhold edits (still reported)
    {
      ...js('const [/* keep */ a] = b.filter(c);'),
      errors: [errDestructuringDeclaration],
    },
    {
      ...js('[/* keep */ a] = b.filter(c);'),
      errors: [errDestructuringAssignment],
    },
    { ...js('const a = b.filter(c)[/* keep */ 0];'), errors: [errZeroIndex] },
    { ...js('const a = b.filter(c) /* keep */.shift();'), errors: [errShift] },
    { ...js('const a = b.filter(c) /* keep */.at(0);'), errors: [errAtZero] },
    { ...js('const a = b.filter(c) /* keep */.pop();'), errors: [errPop] },
    {
      ...js('const a = b.filter(c) /* keep */.at(-1);'),
      errors: [errAtMinusOne],
    },

    // Comments inside `.filter(…)` are preserved
    {
      ...js('const a = b.filter(x => /* keep */ x)[0];'),
      errors: [errZeroIndex],
    },
    {
      ...js('const a = b.filter(x => /* keep */ x).shift();'),
      errors: [errShift],
    },
    {
      ...js('const a = b.filter(x => /* keep */ x).at(0);'),
      errors: [errAtZero],
    },
    { ...js('const a = b.filter(x => /* keep */ x).pop();'), errors: [errPop] },
    {
      ...js('const a = b.filter(x => /* keep */ x).at(-1);'),
      errors: [errAtMinusOne],
    },
    { ...js('const a = b./* keep */filter(c)[0];'), errors: [errZeroIndex] },
    { ...js('const a = (b.filter(c) /* keep */)[0];'), errors: [errZeroIndex] },

    // `checkFromLast: false` still checks forward patterns
    {
      ...js('array.filter(foo).at(0)'),
      options: [{ checkFromLast: false }],
      errors: [errAtZero],
    },

    // Pattern type annotations and unannotated variables in TS
    {
      ...ts('const [{id}]: {id: number}[] = foo.filter(x => x.id > 0);'),
      errors: [errDestructuringDeclaration],
    },
    {
      ...ts('const [a]: [string] = foo.filter(Boolean);'),
      errors: [errDestructuringDeclaration],
    },
    {
      ...ts('const items = list.filter(fn); console.log(items[0]);'),
      errors: [errVariable],
    },
  ],
});
