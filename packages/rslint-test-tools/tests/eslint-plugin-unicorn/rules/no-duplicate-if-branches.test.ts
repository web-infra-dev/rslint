// Ported from eslint-plugin-unicorn v81.0.2. See LICENSE.
// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/test/no-duplicate-if-branches.js
import { RuleTester } from '../rule-tester';

const tester = new RuleTester();

const makeError = (line: string) => ({
  messageId: 'no-duplicate-if-branches',
  message: `This branch has the same body as the branch on line ${line}.`,
});

const js = (code: string) => ({
  code,
  filename: 'file.js',
  languageOptions: {
    parserOptions: { project: false as const, projectService: false },
  },
});

const ts = (code: string) => ({ code, filename: 'file.ts' });

tester.run('no-duplicate-if-branches', null as never, {
  valid: [
    'if (a) { callback = () => { return\n42; }; } else { callback = () => { return 42; }; }',
    'if (foo) {\n\tbar();\n} else {\n\tbaz();\n}',
    'if (foo) {\n\tbar();\n}',
    'if (foo) {\n} else {\n}',
    'if (foo) {\n\t;\n} else {\n\t;\n}',
    'if (foo) {\n} else {\n\t;\n}',
    'if (foo) {\n\t// TODO\n} else {\n\t// TODO\n}',
    'if (foo) {\n\tbar();\n} else if (baz) {\n\tqux();\n} else {\n\tquux();\n}',
    'if (foo) {\n\tbar();\n} else if (baz) {\n\tbar(1);\n}',
    "if (format === 'json') {\n\tparseJson();\n} else if (format === 'yaml') {\n\tparseYaml();\n} else {\n\tparseJson();\n}",
    "if (foo) {\n\tfoo.bar();\n} else {\n\tfoo['bar']();\n}",
    'class Unicorn {\n\t#value;\n\n\tmethod() {\n\t\tif (foo) {\n\t\t\tthis.#value;\n\t\t} else {\n\t\t\tthis.value;\n\t\t}\n\t}\n}',
    'if (foo) {\n\tconst value = \'unicorn\';\n} else {\n\tconst value = "unicorn";\n}',
    'if (foo) {\n\ta++;\n\tb;\n} else {\n\ta;\n\t++b;\n}',
    'if (foo) {\n\tif (bar) {\n\t\tbaz();\n\t}\n} else if (qux) {\n\tbaz();\n}',
    'function unicorn() {\n\tif (foo) {\n\t\treturn;\n\t}\n\n\tif (bar) {\n\t\treturn;\n\t}\n}',
  ].map(js),
  invalid: [
    {
      ...js(
        'if (isAdmin) {\n\tshowDashboard();\n\tloadStats();\n} else {\n\tshowDashboard();\n\tloadStats();\n}',
      ),
      errors: [makeError('1')],
    },
    {
      ...js('if (foo) {\n\tbar();\n} else if (baz) {\n\tbar();\n}'),
      errors: [makeError('1')],
    },
    {
      ...js(
        'if (foo) {\n\tbar();\n} else if (baz) {\n\tbar();\n} else {\n\tbar();\n}',
      ),
      errors: [makeError('1'), makeError('3')],
    },
    {
      ...js(
        'if (foo) {\n\tbar();\n} else if (baz) {\n\tqux();\n} else {\n\tqux();\n}',
      ),
      errors: [makeError('3')],
    },
    {
      ...js(
        'function unicorn() {\n\tif (foo)\n\t\treturn bar();\n\telse\n\t\treturn bar();\n}',
      ),
      errors: [makeError('3')],
    },
    {
      ...js('if (foo)\n\tbar();\nelse {\n\tbar();\n}'),
      errors: [makeError('2')],
    },
    {
      ...js('if (foo)\n\tbar();\nelse\n\tbar()'),
      errors: [makeError('2')],
    },
    {
      ...js(
        'if (foo) {\n\t// Comment does not make the branch different.\n\tbar();\n} else {\n\tbar();\n}',
      ),
      errors: [makeError('1')],
    },
    {
      ...js('if (foo) {\n\tbar(\n\t\tbaz\n\t);\n} else {\n\tbar(baz);\n}'),
      errors: [makeError('1')],
    },
    {
      ...js(
        'function unicorn() {\n\tif (foo) {\n\t\treturn bar();\n\t} else {\n\t\treturn bar()\n\t}\n}',
      ),
      errors: [makeError('2')],
    },
    {
      ...js(
        'function unicorn() {\n\tif (foo) {\n\t\tdo {\n\t\t\tbar();\n\t\t} while (baz);\n\t} else {\n\t\tdo {\n\t\t\tbar();\n\t\t} while (baz)\n\t}\n}',
      ),
      errors: [makeError('2')],
    },
    {
      ...ts(
        'if (foo) {\n\tconst bar = value as string;\n\tbaz(bar);\n} else {\n\tconst bar = value as string;\n\tbaz(bar);\n}',
      ),
      errors: [makeError('1')],
    },
    {
      ...ts(
        'if (foo) {\n\tconst bar = value satisfies string;\n\tbaz(bar!);\n} else {\n\tconst bar = value satisfies string;\n\tbaz(bar!);\n}',
      ),
      errors: [makeError('1')],
    },
    {
      ...js('if (foo) {\n\tbar();\n\t;\n} else {\n\tbar();\n}'),
      errors: [makeError('1')],
    },
  ],
});
