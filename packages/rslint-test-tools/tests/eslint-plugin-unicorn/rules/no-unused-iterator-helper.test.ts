// Ported from eslint-plugin-unicorn v81.0.2 tests and documentation; see LICENSE.
// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/test/no-unused-iterator-helper.js
import path from 'node:path';
import type { RslintConfigEntry } from '@rslint/core';
import { RuleTester } from '../rule-tester';

const typedModuleOptions: RslintConfigEntry['languageOptions'] = {
  sourceType: 'module',
  parserOptions: {
    projectService: false,
    project: [
      path.resolve(
        import.meta.dirname,
        '../fixtures/no-unused-iterator-helper/tsconfig.json',
      ),
    ],
  },
};

const valid = (code: string, filename = 'src/virtual.js') => ({
  code,
  filename,
  languageOptions: { sourceType: 'module' as const },
});

const typescript = (code: string) => valid(code, 'src/virtual.ts');

function invalid(
  code: string,
  method: string,
  filename = 'src/virtual.js',
  languageOptions: RslintConfigEntry['languageOptions'] = {
    sourceType: 'module',
  },
) {
  return {
    code,
    filename,
    languageOptions,
    errors: [
      {
        messageId: 'no-unused-iterator-helper',
        message:
          'Consume the iterator returned by `.' +
          method +
          '(…)`; iterator helpers are lazy.',
      },
    ],
  };
}

new RuleTester().run('no-unused-iterator-helper', {} as never, {
  valid: [
    valid('items.map(transform);'),
    valid('[1, 2].map(transform);'),
    valid('new Uint8Array(2).filter(predicate);'),
    valid(
      'const items = new Uint8Array(2); const alias = items; alias.filter(predicate);',
    ),
    valid('Object.values(items).map(transform);'),
    valid('Iterator.from(items);'),
    valid('items.values();'),
    valid('const mapped = items.values().map(transform);'),
    valid('function run() { return items.values().map(transform); }'),
    valid('() => items.values().map(transform);'),
    valid('consume(items.values().map(transform));'),
    valid('consume(await items.values().map(transform));'),
    valid('function * generate() { yield items.values().map(transform); }'),
    valid('function * generate() { yield * items.values().map(transform); }'),
    valid('for (const item of items.values().map(transform)) {}'),
    valid('for await (const item of items.values().map(transform)) {}'),
    valid('[...items.values().map(transform)];'),
    valid('Array.from(items.values().map(transform));'),
    valid('new Set(items.values().filter(predicate));'),
    valid('items.values().map(transform).toArray();'),
    valid('items.values().map(transform).forEach(consume);'),
    valid('items.values().map(transform).next();'),
    valid('items.values().map(transform).return();'),
    valid('items.values().some(predicate);'),
    valid('items.values().every(predicate);'),
    valid('items.values().find(predicate);'),
    valid('items.values().reduce(combine);'),
    valid('for (; items.values().map(transform);) {}'),
    // Computed calls and nested discard expressions are unsupported.
    valid('items["values"]().map(transform);'),
    valid('items.values()["map"](transform);'),
    valid('condition && items.values().map(transform);'),
    valid('condition ? items.values().map(transform) : other();'),
    valid('items.values().map(transform), other();'),
    valid('items.values().map();'),
    valid('items.values(argument).map(transform);'),
    valid('text.matchAll(pattern, extra).map(transform);'),
    valid('items.values().map`template`;'),
    // Unknown and mutable bindings are intentionally not inferred.
    valid('iterator.map(transform);'),
    valid('let iterator = items.values(); iterator.map(transform);'),
    valid('const {iterator} = items.values(); iterator.map(transform);'),
    valid(
      'function generate() { return items.values(); } generate().map(transform);',
    ),
    valid(
      'function * generate() { yield 1; } function run() { const generate = () => [1]; generate().map(transform); }',
    ),
    valid(
      'async function * generate() { yield 1; } generate().map(transform);',
    ),
    valid(
      'function * generate() { yield 1; } generate = other; generate().map(transform);',
    ),
    valid(
      'const Iterator = {from: value => value}; Iterator.from(items).map(transform);',
    ),
    valid('const iterator = iterator.map(transform); iterator.map(transform);'),
    typescript('function run(items: number[]) { items.map(transform); }'),
    typescript(
      'function run(items: Iterable<number>) { items.map(transform); }',
    ),
    typescript(
      'type Iterator<T> = T[]; function run(items: Iterator<number>) { items.map(transform); }',
    ),
    typescript(
      'const iterator: Unknown = items.values(); iterator.map(transform);',
    ),
    typescript('(source as number[]).map(transform);'),
    typescript(
      '(source as Iterator<number> | number[] | undefined)!.map(transform);',
    ),
    typescript(
      'type Iterator<T> = T[]; (source as Iterator<number>).map(transform);',
    ),
    typescript(
      'declare function getItems(): number[]; getItems().map(value => value);',
    ),
    typescript(
      'async function * generate() { yield 1; } generate().map(value => value);',
    ),
    typescript(
      'class IteratorObject { map(callback: unknown) {} } declare const iterator: IteratorObject; iterator.map(transform);',
    ),
    typescript(
      'class IteratorObject { map(callback: unknown) {} } class CustomIterator extends IteratorObject {} new CustomIterator().map(transform);',
    ),
    // Documentation examples
    valid(
      'const transformed = items.values().map(transform).toArray();\nconst filtered = items.values().filter(predicate);\n\nfor (const item of filtered) {\n\tconsume(item);\n}',
    ),
  ],
  invalid: [
    invalid('items.values().map(transform);', 'map'),
    invalid('items.values().filter(predicate);', 'filter'),
    invalid('items.values().flatMap(transform);', 'flatMap'),
    invalid('items.values().take(2);', 'take'),
    invalid('items.values().drop(2);', 'drop'),
    invalid('items.keys().map(transform);', 'map'),
    invalid('items.entries().filter(predicate);', 'filter'),
    invalid('text.matchAll(pattern).map(transform);', 'map'),
    invalid('Iterator.from(items).map(transform);', 'map'),
    invalid('globalThis.Iterator.from(items).map(transform);', 'map'),
    invalid('Iterator.concat(first, second).take(2);', 'take'),
    invalid('Iterator.zip(iterables).filter(predicate);', 'filter'),
    invalid('Iterator.zipKeyed(iterables).drop(1);', 'drop'),
    invalid('items.values().map(transform).filter(predicate).take(2);', 'take'),
    invalid('items.values().filter(predicate).map(transform);', 'map'),
    invalid('items?.values().map(transform);', 'map'),
    invalid('items.values()?.map(transform);', 'map'),
    invalid('items.values().map?.(transform);', 'map'),
    invalid('void items.values().map(transform);', 'map'),
    invalid('await items.values().map(transform);', 'map'),
    invalid('const unused = void items.values().map(transform);', 'map'),
    invalid(
      'function run() { return void items.values().map(transform); }',
      'map',
    ),
    invalid(
      'const view = <div>{void items.values().map(transform)}</div>;',
      'map',
      'src/virtual.jsx',
    ),
    invalid('for (items.values().map(transform); condition;) {}', 'map'),
    invalid('for (; condition; items.values().drop(1)) {}', 'drop'),
    invalid('((items.values()).map(transform));', 'map'),
    invalid(
      'items.values() /* receiver */ .map /* method */ (/* callback */ transform);',
      'map',
    ),
    invalid('items.values().map(transform, extra);', 'map'),
    invalid('items.values().map(...callbacks);', 'map'),
    invalid('const iterator = items.values(); iterator.map(transform);', 'map'),
    invalid(
      'const iterator = items.values(); const alias = iterator; alias.drop(1);',
      'drop',
    ),
    invalid(
      'const iterator = items.values().map(transform); iterator.filter(predicate);',
      'filter',
    ),
    invalid(
      'function * generate() { yield 1; } generate().map(transform);',
      'map',
    ),
    invalid(
      'const generate = function * () { yield 1; }; generate().take(1);',
      'take',
    ),
    invalid(
      'function * generate() { yield 1; } const alias = generate; alias().map(transform);',
      'map',
    ),
    invalid(
      'function run(iterator: Iterator<number>) { iterator.map(transform); }',
      'map',
      'src/virtual.ts',
    ),
    invalid(
      'function run(iterator: IterableIterator<number>) { iterator.drop(1); }',
      'drop',
      'src/virtual.ts',
    ),
    invalid(
      'function run(iterator: StringIterator<string>) { iterator.map(transform); }',
      'map',
      'src/virtual.ts',
    ),
    invalid(
      'const iterator = items!.values(); iterator.map(transform);',
      'map',
      'src/virtual.ts',
    ),
    invalid(
      '(items.values() as Iterator<number>).map(transform);',
      'map',
      'src/virtual.ts',
    ),
    invalid('items.values().map<number>(transform);', 'map', 'src/virtual.ts'),
    invalid(
      'items.values().map(transform) as Iterator<number>;',
      'map',
      'src/virtual.ts',
    ),
    invalid(
      '<Iterator<number>>items.values().map(transform);',
      'map',
      'src/virtual.ts',
    ),
    invalid('items.values().map(transform)!;', 'map', 'src/virtual.ts'),
    invalid(
      'items.values().map(transform) satisfies Iterator<number>;',
      'map',
      'src/virtual.ts',
    ),
    invalid(
      '(await items.values().map(transform)) as Iterator<number>;',
      'map',
      'src/virtual.ts',
    ),
    invalid(
      'void (items.values().map(transform) as Iterator<number>);',
      'map',
      'src/virtual.ts',
    ),
    invalid(
      'declare function getIterator(): IteratorObject<number>; getIterator().map(value => value);',
      'map',
      'src/virtual.ts',
    ),
    invalid(
      'const iterator = "value"[Symbol.iterator](); iterator.map(value => value);',
      'map',
      'src/virtual.ts',
    ),
    invalid(
      'const iterator = new URLSearchParams()[Symbol.iterator](); iterator.map(value => value);',
      'map',
      'src/virtual.ts',
      typedModuleOptions,
    ),
    invalid(
      'function * generate() { yield 1; } generate().map(value => value);',
      'map',
      'src/virtual.ts',
    ),
    invalid(
      '(source as Iterator<number>).map(transform);',
      'map',
      'src/virtual.ts',
    ),
    invalid(
      '(<IteratorObject<number>>source).drop(1);',
      'drop',
      'src/virtual.ts',
    ),
    invalid(
      '(source as Iterator<number>)!.map(transform);',
      'map',
      'src/virtual.ts',
    ),
    invalid(
      'void await (items.values().map(transform) as Iterator<number>);',
      'map',
      'src/virtual.ts',
      typedModuleOptions,
    ),
    invalid(
      'for (; condition; items.values().filter(predicate).map(transform)) {}',
      'map',
    ),
    invalid(
      'type SetIterator<T> = T[]; function run(iterator: IteratorObject<number>) { iterator.map(transform); }',
      'map',
      'src/virtual.ts',
    ),
    invalid(
      'type SetIterator<T> = T[]; declare function getIterator(): IteratorObject<number>; getIterator().map(transform);',
      'map',
      'src/virtual.ts',
    ),
    invalid('text.matchAll().map(transform);', 'map'),
    invalid(
      'function run(iterator: IteratorObject<number> | undefined) { iterator!.map(transform); }',
      'map',
      'src/virtual.ts',
    ),
    // Documentation examples
    invalid('void items.values().filter(predicate);', 'filter'),
    invalid('await items.values().flatMap(transform);', 'flatMap'),
  ],
});
