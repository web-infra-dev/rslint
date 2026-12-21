// Ported from eslint-plugin-unicorn v81.0.2. See LICENSE.
// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/test/consistent-optional-chaining.js
import { RuleTester } from '../rule-tester';

const tester = new RuleTester();

const js = (code: string) => ({
  code,
  filename: 'file.js',
  languageOptions: {
    parserOptions: { project: false as const, projectService: false },
  },
});

const ts = (code: string) => ({
  code,
  filename: 'file.ts',
  languageOptions: {
    parserOptions: { project: false as const, projectService: false },
  },
});

const useOptionalError = {
  messageId: 'consistent-optional-chaining/use-optional',
  message: 'Use optional chaining consistently.',
};

const removeOptionalError = {
  messageId: 'consistent-optional-chaining/remove-optional',
  message: 'Remove unnecessary optional chaining.',
};

tester.run('consistent-optional-chaining', null as never, {
  valid: [
    ...[
      'foo?.bar || foo?.baz;',
      'foo.bar || foo.baz;',
      'foo?.bar && foo.baz;',
      'foo.bar && foo.baz;',
      'foo?.bar || bar.baz;',
      'foo.bar && bar?.baz;',
      'foo?.bar() || foo.baz;',
      'foo?.bar || foo.baz();',
      'foo?.bar.baz || foo.bar.baz;',
      'foo?.bar || (foo.baz || foo.qux);',
      'foo?.bar ?? foo.baz;',
      '({}).foo && ({})?.bar;',
    ].map(js),
    ts('(foo as Foo)?.bar && foo.baz;'),
    ts('foo!.bar || foo.baz;'),
  ],
  invalid: [
    ...(
      [
        ['foo?.bar || foo.baz;', useOptionalError],
        ['foo.bar || foo?.baz;', removeOptionalError],
        ['foo?.bar && foo?.baz;', removeOptionalError],
        ['foo.bar && foo?.baz;', removeOptionalError],
        ['foo?.[bar] || foo[bar];', useOptionalError],
        ['foo[bar] && foo?.[baz];', removeOptionalError],
        ['foo[bar]?.baz || foo[bar].qux;', useOptionalError],
        ['this?.bar || this.baz;', useOptionalError],
        ['this.bar && this?.baz;', removeOptionalError],
        [
          'class Foo extends Bar { baz() { super.foo?.bar || super.foo.baz; } }',
          useOptionalError,
        ],
        ['foo.bar?.baz || foo.bar.qux;', useOptionalError],
        ['(foo?.bar) || (foo.baz);', useOptionalError],
        ['foo?.bar || foo.baz || foo.qux;', useOptionalError],
        ['(foo)?.bar && (foo)?.baz;', removeOptionalError],
        ['(foo).bar || (foo)?.baz;', removeOptionalError],
        ['foo.bar && foo /* comment */ ?.baz;', removeOptionalError],
        ['foo?.bar || foo /* comment */ .baz;', useOptionalError],
        ['foo?.[bar] || foo /* comment */ [baz];', useOptionalError],
        ['foo?.[bar] || foo[/* comment */ baz];', useOptionalError],
        ['(foo)?.[bar] || (foo)[baz];', useOptionalError],
      ] as const
    ).map(([code, error]) => ({
      ...js(code),
      errors: [error],
    })),
    ...(
      [
        ['(foo as Foo).bar || foo?.baz;', removeOptionalError],
        ['foo!.bar || foo?.baz;', removeOptionalError],
        ['(foo?.bar as Foo) || foo.baz;', useOptionalError],
        ['((foo?.bar) satisfies Foo) || foo.baz;', useOptionalError],
      ] as const
    ).map(([code, error]) => ({
      ...ts(code),
      errors: [error],
    })),
  ],
});
