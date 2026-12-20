// Ported from eslint-plugin-unicorn v81.0.2 (MIT).
// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/test/no-leading-empty-lines.js
import path from 'node:path';

import { NodeRslintService } from '@rslint/core/internal';
import { RSLintService } from '@rslint/core/service';

import { RuleTester } from '../rule-tester';
import { buildConfigForSettings } from '../../src/util/load-test-config';

const tester = new RuleTester();

const diagnostic = {
  messageId: 'no-leading-empty-lines',
  message: 'Do not use empty lines at the beginning of a file.',
};

interface UpstreamInvalidCase {
  code: string;
  output: string;
  endLine: number;
  filename: string;
}

const snapshotInvalidCases: UpstreamInvalidCase[] = [
  {
    code: '\nconst value = 1;',
    output: 'const value = 1;',
    endLine: 2,
    filename: 'example.js',
  },
  {
    code: '\n\n\nconst value = 1;',
    output: 'const value = 1;',
    endLine: 4,
    filename: 'example.js',
  },
  {
    code: ' \t\n\t \n  const value = 1;',
    output: '  const value = 1;',
    endLine: 3,
    filename: 'example.js',
  },
  {
    code: '\r\n\r\n\tconst value = 1;\r\n',
    output: '\tconst value = 1;\r\n',
    endLine: 3,
    filename: 'example.js',
  },
  {
    code: ' \r\rconst value = 1;\r',
    output: 'const value = 1;\r',
    endLine: 3,
    filename: 'example.js',
  },
  {
    code: '\n\r\n\rconst value = 1;\n',
    output: 'const value = 1;\n',
    endLine: 4,
    filename: 'example.js',
  },
  {
    code: '\n\n',
    output: '',
    endLine: 3,
    filename: 'example.js',
  },
  {
    code: ' \n\t \n  ',
    output: '  ',
    endLine: 3,
    filename: 'example.js',
  },
  {
    code: '\n// Comment\n\nconst value = 1;',
    output: '// Comment\n\nconst value = 1;',
    endLine: 2,
    filename: 'example.js',
  },
  {
    code: '\n/*\n\nComment\n*/',
    output: '/*\n\nComment\n*/',
    endLine: 2,
    filename: 'example.js',
  },
  {
    code: '\n`\n\nvalue`;',
    output: '`\n\nvalue`;',
    endLine: 2,
    filename: 'example.js',
  },
  {
    code: '\n\u00A0\nconst value = 1;',
    output: '\u00A0\nconst value = 1;',
    endLine: 2,
    filename: 'example.js',
  },
  {
    code: '\nconst value = "value" as string;',
    output: 'const value = "value" as string;',
    endLine: 2,
    filename: 'example.ts',
  },
  {
    code: '\n<div />;',
    output: '<div />;',
    endLine: 2,
    filename: 'example.jsx',
  },
];

const bomInvalidCases: UpstreamInvalidCase[] = [
  {
    code: '\uFEFF\n\n  const value = 2;',
    output: '\uFEFF  const value = 2;',
    endLine: 3,
    filename: 'example.js',
  },
];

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
  invalid: snapshotInvalidCases.map(({ code, output, filename }) => ({
    code,
    output,
    filename,
    errors: [diagnostic],
  })),
});

// Explicit upstream BOM testRule group.
tester.run('no-leading-empty-lines', null as never, {
  valid: [],
  invalid: bomInvalidCases.map(({ code, output, filename }) => ({
    code,
    output,
    filename,
    errors: [diagnostic],
  })),
});

// RuleTester only checks diagnostics; verify exact wire ranges, autofix output,
// and BOM preservation over the real IPC pipeline.
test('applies exact upstream autofixes and diagnostic ranges over IPC', async () => {
  const configFile = path.resolve(import.meta.dirname, '../rslint.config.mjs');
  const { config, configDirectory } = await buildConfigForSettings(
    configFile,
    undefined,
  );
  const service = new RSLintService(new NodeRslintService());
  try {
    for (const testCase of [...snapshotInvalidCases, ...bomInvalidCases]) {
      const absoluteFilename = path.resolve(
        import.meta.dirname,
        '..',
        testCase.filename,
      );
      const lintConfig = [
        ...config,
        { rules: { 'unicorn/no-leading-empty-lines': 'error' as const } },
      ];

      const unfixed = await service.lint({
        workingDirectory: process.cwd(),
        configDirectory,
        config: lintConfig,
        fileContents: { [absoluteFilename]: testCase.code },
      });
      expect(unfixed.diagnostics).toHaveLength(1);
      expect(unfixed.diagnostics[0]).toMatchObject({
        ruleName: 'unicorn/no-leading-empty-lines',
        messageId: diagnostic.messageId,
        message: diagnostic.message,
        range: {
          start: { line: 1, column: 1 },
          end: { line: testCase.endLine, column: 1 },
        },
      });

      const fixed = await service.lint({
        workingDirectory: process.cwd(),
        configDirectory,
        config: lintConfig,
        fileContents: { [absoluteFilename]: testCase.code },
        fix: true,
      });
      expect(fixed.output ?? {}).toEqual({
        [testCase.filename]: testCase.output,
      });
      expect(fixed.diagnostics).toHaveLength(0);
    }
  } finally {
    await service.close();
  }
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
