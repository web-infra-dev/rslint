// Ported from eslint-plugin-unicorn v81.0.2. See LICENSE.
// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/test/no-optional-chaining-on-undeclared-variable.js
import { RuleTester } from '../rule-tester';

const tester = new RuleTester();

const undeclaredError = (name: string) => ({
  messageId: 'no-optional-chaining-on-undeclared-variable',
  message: `Optional chaining on undeclared variable \`${name}\` throws a ReferenceError.`,
});

const js = (
  code: string,
  extra?: { globals?: Record<string, 'readonly' | 'writable' | 'off'> },
) => ({
  code,
  filename: 'file.js',
  languageOptions: {
    parserOptions: { project: false as const, projectService: false },
    ...(extra?.globals ? { globals: extra.globals } : {}),
  },
});

const ts = (
  code: string,
  extra?: { globals?: Record<string, 'readonly' | 'writable' | 'off'> },
) => ({
  code,
  filename: 'file.ts',
  ...(extra?.globals ? { languageOptions: { globals: extra.globals } } : {}),
});

tester.run('no-optional-chaining-on-undeclared-variable', null as never, {
  valid: [
    js('let foo; foo?.bar;'),
    js('function fn(foo) { foo?.(); }'),
    js('foo?.bar;', { globals: { foo: 'readonly' } }),
    js('globalThis.foo?.bar;'),
    js('globalThis.foo?.();'),
    js('getFoo()?.bar;'),
    js('(foo || bar)?.baz;'),
    js('this?.foo;'),
    js('foo().bar?.baz;'),
    js('let foo = {}; let bar; foo[bar]?.baz;'),
    js('let foo; let bar; foo?.[bar];'),
    js('let foo; let bar; foo?.(bar);'),
    js('class Foo extends Bar {\n\tmethod() {\n\t\tsuper.foo?.();\n\t}\n}'),
    js('let foo;\nfunction fn() {\n\tfoo?.bar;\n}'),
    ts('let foo; (foo?.bar as Foo)?.baz;'),
    ts('let foo; (foo<string>)?.bar;'),
    ts('import {foo} from "foo"; foo?.bar;'),
    ts('type foo = {}; const foo = {}; foo?.bar;'),
    ts('type foo = {}; foo?.bar;', { globals: { foo: 'readonly' } }),
  ],
  invalid: [
    ...[
      'foo?.bar;',
      'foo?.();',
      'foo?.bar();',
      'foo?.bar?.baz;',
      'foo.bar?.();',
      'foo.bar?.baz;',
      'foo?.().bar?.baz;',
      'foo?.bar().baz?.qux;',
      '(foo?.bar)?.baz;',
      '(foo?.bar)?.();',
      'foo[bar]?.baz;',
      'foo?.[bar];',
      'function fn() {\n\tfoo?.bar;\n}',
    ].map((code) => ({
      ...js(code),
      errors: [undeclaredError('foo')],
    })),
    ...[
      '(foo as Foo)?.bar;',
      'foo!.bar?.();',
      '(foo?.bar as Foo)?.baz;',
      '(foo<string>)?.bar;',
      '(foo<string>)?.();',
      '(foo<string>).bar?.baz;',
      'type foo = {}; foo?.bar;',
      'interface foo {} foo?.bar;',
      'import type {foo} from "foo"; foo?.bar;',
      'import {type foo} from "foo"; foo.bar?.baz;',
    ].map((code) => ({
      ...ts(code),
      errors: [undeclaredError('foo')],
    })),
  ],
});
