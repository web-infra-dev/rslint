// Ported from eslint-plugin-unicorn v81.0.2 (MIT).
// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/test/no-leading-empty-lines.js
import { RuleTester } from '../rule-tester';

const tester = new RuleTester();

const diagnostic = {
  messageId: 'no-leading-empty-lines',
  message: 'Do not use empty lines at the beginning of a file.',
};

const invalid = (code: string, filename = 'example.js') => ({
  code,
  filename,
  errors: [diagnostic],
});

// Complete upstream snapshot group, retaining unsupported cases as explained skips.
tester.run('no-leading-empty-lines', null as never, {
  valid: [
    'const value = 1;',
    '  const value = 1;',
    '\tconst value = 1;',
    ' \t ',
    'const value = 1;\n\n\n',
    '// Comment\n\nconst value = 1;',
    '/*\n\nComment\n*/',
    '`\n\nvalue`;',
    '#!/usr/bin/env node\n\nconsole.log("value");',
    '\u00A0\nconst value = 1;',
    '\u2028const value = 1;',
    '\uFEFFconst value = 1;',
  ].map((code) => ({ code, filename: 'example.js' })),
  invalid: [
    invalid('\nconst value = 1;'),
    invalid('\n\n\nconst value = 1;'),
    invalid(' \t\n\t \n  const value = 1;'),
    invalid('\r\n\r\n\tconst value = 1;\r\n'),
    invalid(' \r\rconst value = 1;\r'),
    invalid('\n\r\n\rconst value = 1;\n'),
    invalid('\n\n'),
    invalid(' \n\t \n  '),
    invalid('\n// Comment\n\nconst value = 1;'),
    invalid('\n/*\n\nComment\n*/'),
    invalid('\n`\n\nvalue`;'),
    invalid('\n\u00A0\nconst value = 1;'),
    invalid('\nconst value = "value" as string;', 'example.ts'),
    invalid('\n<div />;', 'example.jsx'),
    invalid('\uFEFF\n\n  const value = 2;'),
  ],
});

const unsupportedCases = [
  {
    code: '\n/* eslint unicorn/no-leading-empty-lines: off */\nconst value = 1;',
    filename: 'example.js',
    reason: 'inline rule-configuration comments',
    expected: 'valid',
  },
  {
    code: '\n<template><div /></template>\n<script>\n\n</script>',
    filename: 'example.vue',
    reason: 'vue parser',
    expected: 'invalid',
  },
  {
    code: '\n\n<script>\nconst value = `\n\ntext`;\n</script>\n<pre>\n\n{value}\n</pre>',
    filename: 'example.svelte',
    reason: 'svelte parser',
    expected: 'invalid',
  },
  {
    code: '\n<!-- Comment -->\n<div>\n\nText\n</div>',
    filename: 'example.html',
    reason: 'html parser',
    expected: 'invalid',
  },
  {
    code: '  a { color: red; }\n\n',
    filename: 'example.css',
    reason: 'css language',
    expected: 'valid/invalid/BOM/whitespace-only',
  },
  {
    code: '  {"value": 1}\n\n',
    filename: 'example.json',
    reason: 'json language',
    expected: 'valid/invalid/BOM',
  },
  {
    code: '// Comment\n\n{"value": 1}',
    filename: 'example.jsonc',
    reason: 'jsonc language',
    expected: 'valid/invalid/BOM',
  },
  {
    code: '{value: "first\\\n\\\nlast"}\n\n',
    filename: 'example.json5',
    reason: 'json5 language',
    expected: 'valid/invalid/BOM',
  },
  {
    code: '  <!-- Comment -->\n<pre>\n\nText\n</pre>\n\n',
    filename: 'example.html',
    reason: 'html language',
    expected: 'valid/invalid/BOM/whitespace-only',
  },
  {
    code: '    indented code\n\n\nParagraph\n\n',
    filename: 'example.md',
    reason: 'markdown language',
    expected: 'valid/invalid/BOM/whitespace-only',
  },
  {
    code: '# Title\n\n- [x] Task\n\n',
    filename: 'example.md',
    reason: 'markdown/gfm language',
    expected: 'valid/invalid/BOM',
  },
  {
    code: '# Comment\nvalue = """\n\nText\n"""\n\n',
    filename: 'example.toml',
    reason: 'toml language',
    expected: 'valid/invalid/BOM/whitespace-only',
  },
  {
    code: '# Comment\n---\nvalue: |+\n\n  Text\n\n\n',
    filename: 'example.yaml',
    reason: 'yaml language',
    expected: 'valid/invalid/BOM/whitespace-only',
  },
];

for (const item of unsupportedCases) {
  test.skip(`upstream ${item.expected}: ${item.reason}, ${item.filename}, ${JSON.stringify(item.code)}`, () => {});
}
test.skip('upstream processor: ignores virtual files from processors', () => {});
test.skip('upstream processor: checks processor output that retains the physical filename', () => {});
