// Ported from eslint-plugin-unicorn v81.0.2. See LICENSE.
// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/test/no-top-level-assignment-in-function.js
import { RuleTester } from '../rule-tester';

const tester = new RuleTester();

const makeError = (name: string) => ({
  messageId: 'no-top-level-assignment-in-function',
  message: `Do not assign to top-level variable \`${name}\` from inside a function.`,
});

const js = (code: string) => ({
  code,
  filename: 'file.js',
  languageOptions: {
    parserOptions: { project: false as const, projectService: false },
  },
});

const ts = (code: string) => ({ code, filename: 'file.ts' });

tester.run('no-top-level-assignment-in-function', null as never, {
  valid: [
    ...[
      'let cache;\ncache = new Map();',
      'let cache;\nfunction build() {\n\treturn cache;\n}',
      'const state = {};\nfunction build() {\n\tstate.cache = new Map();\n}',
      'function build() {\n\tlet cache;\n\tcache = new Map();\n}',
      'function build() {\n\tlet cache;\n\tfunction reset() {\n\t\tcache = new Map();\n\t}\n\treset();\n}',
      'if (enabled) {\n\tlet cache;\n\tfunction build() {\n\t\tcache = new Map();\n\t}\n\tbuild();\n}',
      'let cache;\nfunction build(cache) {\n\tcache = new Map();\n}',
      "import cache from 'cache';\nfunction build() {\n\treturn cache;\n}",
      'let cache;\nclass Cache {\n\tstatic {\n\t\tcache = new Map();\n\t}\n}',
      'let cache;\nclass Cache {\n\tfield = (cache = new Map());\n}',
      '/* global cache:readonly */\nfunction build() {\n\treturn cache;\n}',
      '/* global cache:writable */\nfunction build() {\n\tcache = new Map();\n}',
    ].map(js),
    ts(
      'let cache;\ntype Cache = typeof cache;\nfunction build(value: Cache) {\n\treturn value;\n}',
    ),
  ],
  invalid: [
    ...[
      ['let cache;\nfunction build() {\n\tcache = new Map();\n}', 'cache'],
      [
        'let cache;\nconst build = function () {\n\tcache = new Map();\n};',
        'cache',
      ],
      ['let cache;\nconst build = () => {\n\tcache = new Map();\n};', 'cache'],
      [
        'let cache;\nfunction build() {\n\tfunction reset() {\n\t\tcache = new Map();\n\t}\n\treset();\n}',
        'cache',
      ],
      [
        'let cache;\nclass Builder {\n\tbuild() {\n\t\tcache = new Map();\n\t}\n}',
        'cache',
      ],
      ['let index = 0;\nfunction next() {\n\tindex++;\n}', 'index'],
      ['let index = 0;\nfunction next() {\n\t--index;\n}', 'index'],
      ['let count = 0;\nfunction increment() {\n\tcount += 1;\n}', 'count'],
      ['let cache;\nfunction build(value) {\n\tcache ||= value;\n}', 'cache'],
      ['let cache;\nfunction build(value) {\n\tcache ??= value;\n}', 'cache'],
      [
        'function cache() {}\nfunction build() {\n\tcache = undefined;\n}',
        'cache',
      ],
      [
        "import cache from 'cache';\nfunction build() {\n\tcache = new Map();\n}",
        'cache',
      ],
      [
        'if (enabled) {\n\tvar cache;\n}\nfunction build() {\n\tcache = new Map();\n}',
        'cache',
      ],
      [
        'let cache;\nclass Cache {\n\tfield = () => {\n\t\tcache = new Map();\n\t};\n}',
        'cache',
      ],
      [
        'let cache;\nfunction build(object) {\n\t({cache} = object);\n}',
        'cache',
      ],
      ['let cache;\nfunction build(array) {\n\t[cache] = array;\n}', 'cache'],
      [
        'let key;\nfunction build(object) {\n\tfor (key in object) {\n\t\tconsole.log(key);\n\t}\n}',
        'key',
      ],
      [
        'let value;\nfunction build(values) {\n\tfor (value of values) {\n\t\tconsole.log(value);\n\t}\n}',
        'value',
      ],
    ].map(([code, name]) => ({
      ...js(code),
      errors: [makeError(name)],
    })),
    {
      ...ts(
        'let cache;\nfunction build(value: typeof cache) {\n\tcache = value;\n}',
      ),
      errors: [makeError('cache')],
    },
  ],
});
