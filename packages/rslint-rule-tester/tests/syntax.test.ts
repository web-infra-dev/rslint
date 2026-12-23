import assert from 'node:assert/strict';
import path from 'node:path';
import { afterAll, beforeAll, describe, expect, test } from 'rstack/test';
import {
  NodeRslintService,
  type Diagnostic,
  type LintOptions,
} from '@rslint/core/internal';
import { RSLintService } from '@rslint/core/service';
import { checkOutput, checkResult } from '../src/diagnostics.ts';
import { createFixtureRoot, removeFixtureRoot } from '../src/fixture.ts';
import { buildLintRequest, buildParseCheckRequest } from '../src/request.ts';
import {
  checkNoSyntaxErrors,
  checkParseResult,
  formatSyntaxErrors,
  isSyntaxDiagnostic,
} from '../src/syntax.ts';

const syntaxError: Diagnostic = {
  ruleName: 'TypeScript(TS1134)',
  message: 'Variable declaration expected.',
  messageId: '',
  filePath: 'input.js',
  severity: 'error',
  range: { start: { line: 1, column: 7 }, end: { line: 1, column: 8 } },
};

const ruleDiagnostic: Diagnostic = {
  ruleName: 'no-var',
  message: 'Unexpected var.',
  messageId: 'unexpectedVar',
  filePath: 'input.js',
  severity: 'error',
  range: { start: { line: 1, column: 1 }, end: { line: 1, column: 4 } },
};

describe('isSyntaxDiagnostic', () => {
  test('matches TypeScript(TS<code>) diagnostics only', () => {
    expect(isSyntaxDiagnostic({ ruleName: 'TypeScript(TS1005)' })).toBe(true);
    expect(isSyntaxDiagnostic({ ruleName: 'TypeScript(TS17008)' })).toBe(true);
    expect(isSyntaxDiagnostic({ ruleName: 'no-var' })).toBe(false);
    expect(isSyntaxDiagnostic({ ruleName: 'import/order' })).toBe(false);
    expect(isSyntaxDiagnostic({ ruleName: 'TypeScript(TS)' })).toBe(false);
  });
});

describe('formatSyntaxErrors', () => {
  test('includes error location, code, message and full short output', () => {
    const formatted = formatSyntaxErrors(
      'Autofix output',
      [syntaxError],
      'const = 1;',
    );
    expect(formatted).toContain('Autofix output produced invalid syntax:');
    expect(formatted).toContain(
      '1:7 TypeScript(TS1134): Variable declaration expected.',
    );
    expect(formatted).toContain('Output:\nconst = 1;');
  });

  test('excerpts a focused window around the error line for long outputs', () => {
    const lines = Array.from({ length: 40 }, (_, i) => `const v${i} = ${i};`);
    lines[19] = 'const = 19;';
    const formatted = formatSyntaxErrors(
      'Autofix output',
      [
        {
          ...syntaxError,
          range: {
            start: { line: 20, column: 7 },
            end: { line: 20, column: 8 },
          },
        },
      ],
      lines.join('\n'),
    );
    expect(formatted).toContain('...\n16 | const v15 = 15;');
    expect(formatted).toContain('20 | const = 19;');
    expect(formatted).toContain('24 | const v23 = 23;\n...');
    expect(formatted).not.toContain('const v0 = 0;');
    expect(formatted).not.toContain('const v39 = 39;');
  });

  test('splits on CR, LS, PS line terminators and handles non-finite error line', () => {
    const output = Array.from(
      { length: 25 },
      (_, i) => `const v${i} = ${i};`,
    ).join('\u2028');
    const formatted = formatSyntaxErrors(
      'Autofix output',
      [
        {
          ...syntaxError,
          range: {
            start: { line: Number.NaN, column: 1 },
            end: { line: Number.NaN, column: 1 },
          },
        },
      ],
      output,
    );
    expect(formatted).toContain('1 | const v0 = 0;');
    expect(formatted).toContain('5 | const v4 = 4;\n...');
    expect(formatted).not.toContain('const v24 = 24;');
  });

  test('bounds a single 100,000-char line around an error near the end', () => {
    const output = `/*${'x'.repeat(100_000)}*/ const = 1;`;
    const errorColumn = output.indexOf('=') + 1;
    const formatted = formatSyntaxErrors(
      'Autofix output',
      [
        {
          ...syntaxError,
          range: {
            start: { line: 1, column: errorColumn },
            end: { line: 1, column: errorColumn + 1 },
          },
        },
      ],
      output,
    );
    expect(formatted).toContain('1 | ...');
    expect(formatted).toContain('*/ const = 1;');
    expect(formatted.endsWith('*/ const = 1;')).toBe(true);
    expect(formatted.length).toBeLessThan(1_000);
  });

  test('centers window with leading and trailing ellipses for a middle error on a long line', () => {
    const output = `/*${'a'.repeat(500)}*/ const = 1; /*${'b'.repeat(500)}*/`;
    const errorColumn = output.indexOf('=') + 1;
    const formatted = formatSyntaxErrors(
      'Autofix output',
      [
        {
          ...syntaxError,
          range: {
            start: { line: 1, column: errorColumn },
            end: { line: 1, column: errorColumn + 1 },
          },
        },
      ],
      output,
    );
    expect(formatted).toMatch(/1 \| \.\.\..*const = 1;.*\.\.\.$/);
    expect(formatted.length).toBeLessThan(1_000);
  });

  test('truncates long context lines adjacent to the offending line without splitting surrogate pairs', () => {
    const longContext = `// ${'😀'.repeat(150)}`;
    const longErrorLine = `/*${'😀'.repeat(250)}*/ const = 1; /*${'😀'.repeat(250)}*/`;
    const errorColumn = longErrorLine.indexOf('=') + 1;
    const output = `${longContext}\n${longErrorLine}\n${longContext}`;
    const formatted = formatSyntaxErrors(
      'Autofix output',
      [
        {
          ...syntaxError,
          range: {
            start: { line: 2, column: errorColumn },
            end: { line: 2, column: errorColumn + 1 },
          },
        },
      ],
      output,
    );
    expect(formatted).not.toMatch(
      /[\uD800-\uDBFF](?![\uDC00-\uDFFF])|(?<![\uD800-\uDBFF])[\uDC00-\uDFFF]/,
    );
    expect(formatted).toMatch(
      /1 \| \/\/ .*\.\.\.\n2 \| \.\.\..*const = 1;.*\.\.\.\n3 \| \/\/ .*\.\.\.$/,
    );
    expect(formatted.length).toBeLessThan(1_000);
  });
});

describe('checkNoSyntaxErrors', () => {
  test('ignores non-syntax rule diagnostics', () => {
    expect(() => {
      checkNoSyntaxErrors([ruleDiagnostic], 'var a = 1;', 'Autofix output');
    }).not.toThrow();
  });

  test('throws with diagnostic details and output when syntax errors exist', () => {
    expect(() => {
      checkNoSyntaxErrors(
        [ruleDiagnostic, syntaxError],
        'const = 1;',
        'Autofix output',
      );
    }).toThrow(
      /Autofix output produced invalid syntax:[\s\S]*1:7 TypeScript\(TS1134\): Variable declaration expected\.[\s\S]*const = 1;/,
    );
  });
});

describe('checkParseResult', () => {
  test('accepts a clean single-file zero-rule parse result', () => {
    expect(() => {
      checkParseResult(
        { fileCount: 1, ruleCount: 0, diagnostics: [] },
        'const a = 1;',
        'Output of suggestion 0',
      );
    }).not.toThrow();
  });

  test.each([
    [
      'fileCount',
      { fileCount: 0, ruleCount: 0, diagnostics: [] },
      'one parsed file',
    ],
    [
      'ruleCount',
      { fileCount: 1, ruleCount: 1, diagnostics: [] },
      'zero executed rules',
    ],
    [
      'syntax diagnostic',
      { fileCount: 1, ruleCount: 0, diagnostics: [syntaxError] },
      'TypeScript(TS1134)',
    ],
  ])('rejects invalid %s', (_, result, message) => {
    expect(() => {
      checkParseResult(result, 'const = 1;', 'Output of suggestion 0');
    }).toThrow(message);
  });
});

describe('tsgo re-parse integration', () => {
  let root = '';
  let service: RSLintService;

  beforeAll(async () => {
    root = await createFixtureRoot({
      'tsconfig.json': JSON.stringify({
        compilerOptions: { strict: true, jsx: 'react', allowJs: true },
        include: ['src/**/*'],
      }),
    });
    service = new RSLintService(new NodeRslintService());
  });

  afterAll(async () => {
    try {
      await service.close();
    } finally {
      if (root) await removeFixtureRoot(root);
    }
  });

  const reparse = async (
    filename: string,
    code: string,
    project = false,
  ): Promise<void> => {
    const config = project
      ? { languageOptions: { parserOptions: { project: ['./tsconfig.json'] } } }
      : {};
    const { request, filename: fullPath } = buildLintRequest(
      config,
      'no-var',
      root,
      { filename, code: 'var ok = 1;' },
    );
    const parseRequest: LintOptions = buildParseCheckRequest(
      request,
      fullPath,
      code,
    );
    const response = await service.lint(parseRequest);
    checkParseResult(response, code, `Reparse ${path.basename(filename)}`);
  };

  test.each([
    ['JS', 'src/a.js', 'const a = 1;', false],
    ['TS', 'src/a.ts', 'const a: number = 1;', true],
    [
      'TS with type mismatch (valid syntax)',
      'src/a.ts',
      'const a: number = "x";',
      true,
    ],
    ['TSX', 'src/a.tsx', 'const el = <div>{1}</div>;', true],
    ['JSX', 'src/a.jsx', 'const el = <div />;', false],
    ['MJS', 'src/a.mjs', 'export const x = await Promise.resolve(1);', false],
    ['CJS', 'src/a.cjs', 'module.exports = { ok: true };', false],
    ['d.ts', 'src/a.d.ts', 'export declare const x: number;', true],
    ['empty output', 'src/a.ts', '', true],
  ])('accepts valid %s output', async (_, filename, code, project) => {
    await expect(reparse(filename, code, project)).resolves.toBeUndefined();
  });

  test.each([
    [
      'JS syntax error',
      'src/a.js',
      'const = 1;',
      false,
      /TypeScript\(TS1134\)/,
    ],
    [
      'TS syntax error',
      'src/a.ts',
      'const a: = 1;',
      true,
      /TypeScript\(TS1110\)/,
    ],
    [
      'TSX unclosed tag',
      'src/a.tsx',
      'const el = <div>;',
      true,
      /TypeScript\(TS17008\)/,
    ],
    [
      'TS annotation in JS file',
      'src/a.js',
      'const a: number = 1;',
      true,
      /TypeScript\(TS8010\)/,
    ],
  ])(
    'rejects broken %s output clearly',
    async (_, filename, code, project, pattern) => {
      await expect(reparse(filename, code, project)).rejects.toThrow(pattern);
      await expect(reparse(filename, code, project)).rejects.toThrow(code);
    },
  );

  test('rejects unparseable input code clearly through checkResult', async () => {
    const { request } = buildLintRequest({}, 'no-var', root, {
      filename: 'src/broken.js',
      code: 'const = 1;',
    });
    const response = await service.lint(request);
    expect(() => {
      checkResult(response, [], {
        code: 'const = 1;',
        ruleName: 'no-var',
        root,
        hasOutput: false,
      });
    }).toThrow(
      /Input code produced invalid syntax:[\s\S]*TypeScript\(TS1134\)[\s\S]*const = 1;/,
    );
  });

  test('validates real autofix and suggestion outputs end-to-end with tsgo', async () => {
    const autofixCase = buildLintRequest({}, 'no-var', root, {
      filename: 'src/fix.ts',
      code: 'var a: number = 1;',
    });
    const fixed = await service.lint({ ...autofixCase.request, fix: true });
    expect(() => {
      checkOutput(
        fixed.output,
        root,
        autofixCase.filename,
        'let a: number = 1;',
        fixed.diagnostics,
      );
    }).not.toThrow();

    const suggestionCase = buildLintRequest(
      { plugin: 'unicorn' },
      'unicorn/no-negation-in-equality-check',
      root,
      {
        filename: 'src/suggest.tsx',
        code: 'const el = !foo === bar ? <div /> : null;',
      },
    );
    const initial = await service.lint(suggestionCase.request);
    const targets = checkResult(
      initial,
      [
        {
          messageId: 'no-negation-in-equality-check/error',
          message: 'Negated expression is not allowed in equality check.',
          line: 1,
          column: 12,
          endLine: 1,
          endColumn: 13,
          suggestions: [
            {
              messageId: 'no-negation-in-equality-check/suggestion',
              desc: "Switch to '!==' check.",
              output: 'const el = foo !== bar ? <div /> : null;',
            },
          ],
        },
      ],
      {
        code: 'const el = !foo === bar ? <div /> : null;',
        ruleName: 'unicorn/no-negation-in-equality-check',
        root,
        hasOutput: false,
      },
    );
    expect(targets).toHaveLength(1);
    const parsed = await service.lint(
      buildParseCheckRequest(
        suggestionCase.request,
        suggestionCase.filename,
        targets[0].output,
      ),
    );
    expect(() => {
      checkParseResult(parsed, targets[0].output, targets[0].label);
    }).not.toThrow();
  });

  test('bounds failure output on live zero-rule re-parse of a 100,000-char single line', async () => {
    const hugeLine = `/*${'x'.repeat(100_000)}*/ const = 1;`;
    let thrown: unknown;
    try {
      await reparse('src/huge.js', hugeLine);
    } catch (error) {
      thrown = error;
    }
    assert.ok(thrown instanceof Error);
    const { message } = thrown;
    expect(message).toContain('TypeScript(TS1134)');
    expect(message).toContain('1 | ...');
    expect(message).toContain('*/ const = 1;');
    expect(message.length).toBeLessThan(1_000);
  });
});
