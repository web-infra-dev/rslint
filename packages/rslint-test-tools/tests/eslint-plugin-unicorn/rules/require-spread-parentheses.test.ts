// Ported from eslint-plugin-unicorn v81.0.2 (MIT).
// https://github.com/sindresorhus/eslint-plugin-unicorn/blob/v81.0.2/test/require-spread-parentheses.js
import path from 'node:path';

import { NodeRslintService } from '@rslint/core/internal';
import { RSLintService } from '@rslint/core/service';

import { RuleTester } from '../rule-tester';
import { buildConfigForSettings } from '../../src/util/load-test-config';

const tester = new RuleTester();

const diagnostic = {
  messageId: 'require-spread-parentheses',
  message: 'Wrap the spread argument in parentheses.',
};

interface UpstreamInvalidCase {
  code: string;
  output?: string;
  filename: string;
  expectedErrors?: number;
}

const snapshotInvalidCases: UpstreamInvalidCase[] = [
  {
    code: 'const object = {a, ...x && y};',
    output: 'const object = {a, ...(x && y)};',
    filename: 'example.js',
  },
  {
    code: 'const array = [a, ...x ? y : z];',
    output: 'const array = [a, ...(x ? y : z)];',
    filename: 'example.js',
  },
  {
    code: 'fn?.(...first ?? second);',
    output: 'fn?.(...(first ?? second));',
    filename: 'example.js',
  },
  {
    code: 'new Example(...first + second);',
    output: 'new Example(...(first + second));',
    filename: 'example.js',
  },
  {
    code: 'fn(...(first) || (second));',
    output: 'fn(...((first) || (second)));',
    filename: 'example.js',
  },
  {
    code: 'fn(...// choose\r\n  first ?? /* fallback */ second /* keep */);',
    output:
      'fn(...(// choose\r\n  first ?? /* fallback */ second) /* keep */);',
    filename: 'example.js',
  },
  {
    code: 'fn(.../** @type {string} */ /* keep */ first + second);',
    output: 'fn(...(/** @type {string} */ /* keep */ first + second));',
    filename: 'example.js',
  },
  {
    code: '<Component {...condition && props} />;',
    output: '<Component {...(condition && props)} />;',
    filename: 'example.jsx',
  },
  {
    code: 'fn(...(first as string[]) ?? second!);',
    output: 'fn(...((first as string[]) ?? second!));',
    filename: 'example.ts',
  },
  {
    code: 'fn(...args = load());',
    output: 'fn(...(args = load()));',
    filename: 'example.js',
  },
  {
    code: 'fn(...args ??= fallback);',
    output: 'fn(...(args ??= fallback));',
    filename: 'example.js',
  },
  {
    code: 'const letters = [...prefix + suffix as string];',
    output: 'const letters = [...(prefix + suffix as string)];',
    filename: 'example.ts',
  },
  {
    code: 'fn(...source satisfies string[]);',
    output: 'fn(...(source satisfies string[]));',
    filename: 'example.ts',
  },
  {
    code: 'const object = {...await load()};',
    output: 'const object = {...(await load())};',
    filename: 'example.js',
  },
  {
    code: 'function* collect() { return [...yield* source]; }',
    output: 'function* collect() { return [...(yield* source)]; }',
    filename: 'example.js',
  },
  {
    code: 'function* collect() { return fn(...yield); }',
    output: 'function* collect() { return fn(...(yield)); }',
    filename: 'example.js',
  },
  {
    code: 'fn(...<string[]>source);',
    output: 'fn(...(<string[]>source));',
    filename: 'example.ts',
  },
  {
    code: '<Component {...record(), props} />;',
    output: '<Component {...(record(), props)} />;',
    filename: 'example.tsx',
  },
];

const explicitInvalidCases: UpstreamInvalidCase[] = [
  {
    code: 'fn(... items ?? fallback);',
    output: 'fn(... (items ?? fallback));',
    filename: 'example.js',
  },
  {
    code: 'const values = [...\n// @ts-expect-error: Intentionally non-iterable.\n1 + 2];',
    filename: 'example.ts',
  },
  {
    code: 'const values = [\n// @ts-expect-error: Intentionally non-iterable.\n...1 + 2];',
    output:
      'const values = [\n// @ts-expect-error: Intentionally non-iterable.\n...(1 + 2)];',
    filename: 'example.ts',
  },
  {
    code: 'const values = [...\n/* explanation */\n/* @ts-ignore */\n1 + 2];',
    filename: 'example.js',
  },
  // Upstream nodeTest: fixes both spread arguments when their fixes overlap.
  {
    code: 'fn(...condition ? [...first || second] : third);',
    output: 'fn(...(condition ? [...(first || second)] : third));',
    filename: 'example.js',
    expectedErrors: 2,
  },
];

tester.run('require-spread-parentheses', null as never, {
  valid: [
    { code: 'const object = {a, ...(x && y)};', filename: 'example.js' },
    { code: 'const array = [a, ...((x ? y : z))];', filename: 'example.js' },
    { code: 'fn(...(first + second));', filename: 'example.js' },
    { code: 'fn(...source?.values());', filename: 'example.js' },
    {
      code: 'const object = {...{value: first + second}};',
      filename: 'example.js',
    },
    { code: 'const [first, ...rest] = values;', filename: 'example.js' },
    { code: 'const object = {...(first, second)};', filename: 'example.js' },
    { code: 'const object = {...(await load())};', filename: 'example.js' },
    { code: 'fn(...(args ??= fallback));', filename: 'example.js' },
    {
      code: '<Component {...(condition ? first : second)} />;',
      filename: 'example.jsx',
    },
    { code: 'fn(...(source as string[]));', filename: 'example.ts' },
    { code: '<Component {...await load()} />;', filename: 'example.jsx' },
    {
      code: 'function* render() { return <Component {...yield props} />; }',
      filename: 'example.jsx',
    },
  ],
  invalid: [...snapshotInvalidCases, ...explicitInvalidCases].map(
    ({ code, output, filename, expectedErrors = 1 }) => ({
      code,
      output,
      filename,
      errors: Array.from({ length: expectedErrors }, () => diagnostic),
    }),
  ),
});

// RuleTester only verifies diagnostics; verify autofix outputs (including
// skipped @ts-expect-error/@ts-ignore fixes and overlapping multi-pass fixes)
// over the real IPC pipeline.
test('applies exact upstream autofixes over IPC', async () => {
  const configFile = path.resolve(import.meta.dirname, '../rslint.config.mjs');
  const { config, configDirectory } = await buildConfigForSettings(
    configFile,
    undefined,
  );
  const service = new RSLintService(new NodeRslintService());
  try {
    const lintConfig = [
      ...config,
      { rules: { 'unicorn/require-spread-parentheses': 'error' as const } },
    ];
    for (const testCase of [...snapshotInvalidCases, ...explicitInvalidCases]) {
      const absoluteFilename = path.resolve(
        import.meta.dirname,
        '..',
        testCase.filename,
      );
      const fixed = await service.lint({
        workingDirectory: process.cwd(),
        configDirectory,
        config: lintConfig,
        fileContents: { [absoluteFilename]: testCase.code },
        fix: true,
      });

      if (testCase.output === undefined) {
        expect(fixed.output ?? {}).toEqual({});
        expect(fixed.diagnostics).toHaveLength(testCase.expectedErrors ?? 1);
      } else {
        expect(fixed.output ?? {}).toEqual({
          [testCase.filename]: testCase.output,
        });
        expect(fixed.diagnostics).toHaveLength(0);
      }
    }
  } finally {
    await service.close();
  }
});

// Skipped: rslint does not support vue-eslint-parser or Vue SFC templates.
test.skip('upstream valid: vue parser, <template><Component :items="[...&#40;primary || fallback&#41;]" /></template>', () => {});
test.skip('upstream invalid: vue parser, <script setup>const items = [...primary ?? fallback];</script>\\n<template><Component :items="[...primary ?? fallback]" /></template>', () => {});
test.skip('upstream invalid: vue parser, <template><Component v-bind="{...flag &amp;&amp; props}" /></template>', () => {});
