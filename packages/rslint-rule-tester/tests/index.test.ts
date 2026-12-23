import path from 'node:path';
import { beforeEach, describe, expect, rs, test } from 'rstack/test' with {
  rstest: 'importActual',
};
import * as actualTest from 'rstack/test' with { rstest: 'importActual' };
import type { LintOptions, LintResponse } from '@rslint/core/internal';
import { removeFixtureRoot } from '../src/fixture.ts';
import { RuleTester } from '../src/index.ts';

const runner = rs.hoisted(() => ({
  test: rs.fn<(name: string, callback: () => Promise<void>) => void>(),
  skip: rs.fn(),
  beforeAll: rs.fn<(callback: () => Promise<void>) => void>(),
  afterAll: rs.fn<(callback: () => Promise<void>) => void>(),
}));

const serviceMocks = rs.hoisted(() => ({
  lint: rs.fn<(request: LintOptions) => Promise<LintResponse>>(),
  close: rs.fn<(instance?: unknown) => Promise<void>>(),
  nodeCtor: rs.fn(),
  serviceCtor: rs.fn(),
  instances: [] as unknown[],
}));
const lint = serviceMocks.lint;

rs.mock('rstack/test', () => ({
  ...actualTest,
  describe: (_name: string, callback: () => void) => {
    callback();
  },
  beforeAll: runner.beforeAll,
  afterAll: runner.afterAll,
  test: Object.assign(runner.test, { skip: runner.skip }),
}));

rs.mock('@rslint/core/internal', () => ({
  NodeRslintService: class MockNodeRslintService {
    constructor(...args: readonly unknown[]) {
      serviceMocks.nodeCtor(...args);
    }
  },
}));
rs.mock('@rslint/core/service', () => ({
  RSLintService: class MockRSLintService {
    constructor(...args: readonly unknown[]) {
      serviceMocks.serviceCtor(...args);
      serviceMocks.instances.push(this);
    }
    lint = serviceMocks.lint;
    close = async (): Promise<void> => serviceMocks.close(this);
  },
}));
rs.mock('../src/fixture.ts', () => ({
  createFixtureRoot: rs
    .fn<() => Promise<string>>()
    .mockResolvedValue(path.resolve('/fixture')),
  removeFixtureRoot: rs.fn<() => Promise<void>>().mockResolvedValue(undefined),
}));

describe('RuleTester.run', () => {
  const tester = new RuleTester({ plugin: 'node' });

  beforeEach(() => {
    rs.clearAllMocks();
    serviceMocks.instances.length = 0;
    serviceMocks.close.mockResolvedValue(undefined);
  });

  test('runs core rules with the default constructor config', async () => {
    rs.mocked(lint).mockResolvedValue({
      diagnostics: [],
      errorCount: 0,
      warningCount: 0,
      fixableErrorCount: 0,
      fixableWarningCount: 0,
      fileCount: 1,
      ruleCount: 1,
    });
    new RuleTester().run('constructor-super', {
      valid: ['class A {}'],
      invalid: [],
    });
    await runner.test.mock.calls[0][1]();
    expect(lint).toHaveBeenCalledWith(
      expect.objectContaining({
        config: [
          expect.objectContaining({
            rules: { 'constructor-super': ['error'] },
          }),
        ],
      }),
    );
    expect(rs.mocked(lint).mock.calls[0][0].config?.[0]).toHaveProperty(
      'plugins',
      [],
    );
  });

  test.each(['valid', 'invalid'] as const)(
    'rejects a blank skip reason before registering a %s case',
    (kind) => {
      expect(() => {
        tester.run('no-process-exit', {
          valid: [],
          invalid: [],
          [kind]: [{ code: 'foo()', skip: '  ', errors: [] }],
        });
      }).toThrow("'skip' must be a non-empty reason");
      expect(runner.test).not.toHaveBeenCalled();
      expect(runner.skip).not.toHaveBeenCalled();
    },
  );

  test('registers a skipped case with a stated reason', () => {
    tester.run('no-process-exit', {
      valid: [{ code: 'foo()', skip: 'tsgo rejects this syntax' }],
      invalid: [],
    });
    expect(runner.skip).toHaveBeenCalledTimes(1);
    expect(runner.test).not.toHaveBeenCalled();
  });

  test('registers a runnable case with an undefined skip', () => {
    tester.run('no-process-exit', {
      valid: [{ code: 'foo()', skip: undefined }],
      invalid: [],
    });
    expect(runner.test).toHaveBeenCalledTimes(1);
    expect(runner.skip).not.toHaveBeenCalled();
  });
  test('creates a valid case only after fixture setup', async () => {
    const create = rs.fn((root: string) => ({ code: JSON.stringify(root) }));
    rs.mocked(lint).mockResolvedValue({
      diagnostics: [],
      errorCount: 0,
      warningCount: 0,
      fixableErrorCount: 0,
      fixableWarningCount: 0,
      fileCount: 1,
      ruleCount: 1,
    });
    tester.run('no-process-exit', {
      valid: [{ name: 'fixture case', create }],
      invalid: [],
    });
    expect(create).not.toHaveBeenCalled();
    await runner.beforeAll.mock.calls[0][0]();
    await runner.test.mock.calls[0][1]();
    expect(create).toHaveBeenCalledTimes(1);
    expect(create).toHaveBeenCalledWith(path.resolve('/fixture'));
    expect(lint).toHaveBeenCalledWith(
      expect.objectContaining({
        fileContents: {
          [path.resolve('/fixture/input.js')]: JSON.stringify(
            path.resolve('/fixture'),
          ),
        },
      }),
    );
  });

  test('uses one created case for diagnostics and the autofix pass', async () => {
    const create = rs.fn((root: string) => {
      const code = JSON.stringify(root);
      return {
        filename: 'src/input.js',
        code,
        settings: { 'import/resolver': { node: { paths: ['./lib'] } } },
        errors: [
          {
            messageId: 'expected',
            message: 'Expected diagnostic',
            line: 1,
            column: 1,
            endLine: 1,
            endColumn: code.length + 1,
          },
        ],
        output: '"fixed"',
      };
    });
    const root = path.resolve('/fixture');
    rs.mocked(lint)
      .mockResolvedValueOnce({
        diagnostics: [
          {
            ruleName: 'node/no-process-exit',
            messageId: 'expected',
            message: 'Expected diagnostic',
            severity: 'error',
            filePath: 'src/input.js',
            range: {
              start: { line: 1, column: 1 },
              end: { line: 1, column: JSON.stringify(root).length + 1 },
            },
            fixes: [
              {
                startPos: 0,
                endPos: JSON.stringify(root).length,
                text: '"fixed"',
              },
            ],
          },
        ],
        errorCount: 1,
        warningCount: 0,
        fixableErrorCount: 1,
        fixableWarningCount: 0,
        fileCount: 1,
        ruleCount: 1,
      })
      .mockResolvedValueOnce({
        diagnostics: [],
        output: { 'src/input.js': '"fixed"' },
        errorCount: 0,
        warningCount: 0,
        fixableErrorCount: 0,
        fixableWarningCount: 0,
        fileCount: 1,
        ruleCount: 1,
      });
    tester.run('no-process-exit', { valid: [], invalid: [{ create }] });
    await runner.beforeAll.mock.calls[0][0]();
    await runner.test.mock.calls[0][1]();
    expect(create).toHaveBeenCalledTimes(1);
    expect(lint).toHaveBeenCalledTimes(2);
    const [initial] = rs.mocked(lint).mock.calls[0];
    const [fixed] = rs.mocked(lint).mock.calls[1];
    expect(fixed).toEqual({ ...initial, fix: true });
    expect(initial.config?.[0]).toHaveProperty('settings', {
      'import/resolver': { node: { paths: ['./lib'] } },
    });
  });

  test('never creates an explicitly skipped case', async () => {
    const create = rs.fn(() => ({ code: 'x()' }));
    const reason = 'This input requires a case-insensitive filesystem.';
    tester.run('no-process-exit', {
      valid: [{ name: 'casing', skip: reason, create }],
      invalid: [],
    });
    await runner.beforeAll.mock.calls[0][0]();
    expect(runner.skip).toHaveBeenCalledTimes(1);
    expect(runner.skip.mock.calls[0][0]).toContain(reason);
    expect(create).not.toHaveBeenCalled();
    expect(lint).not.toHaveBeenCalled();
  });

  test('validates created errors before evaluating rule options', async () => {
    const options = rs.fn(() => []);
    tester.run('no-process-exit', {
      valid: [],
      invalid: [
        {
          create: () => ({ code: 'x()', errors: [], options }),
        },
      ],
    });
    await expect(runner.test.mock.calls[0][1]()).rejects.toThrow(
      'Invalid test case must have at least one error',
    );
    expect(options).not.toHaveBeenCalled();
    expect(lint).not.toHaveBeenCalled();
  });

  test.each(['name', 'skip', 'create'])(
    'rejects %s returned inside create',
    async (key) => {
      const entry = {
        create: () => ({ code: 'x()', [key]: 'late metadata' }),
      };
      tester.run('no-process-exit', { valid: [entry], invalid: [] });
      await expect(runner.test.mock.calls[0][1]()).rejects.toThrow(
        `${key} belongs outside create(root)`,
      );
      expect(lint).not.toHaveBeenCalled();
    },
  );

  test('reuses one service across cases and closes it before fixture cleanup', async () => {
    const events: string[] = [];
    serviceMocks.close.mockImplementation(async () => {
      await Promise.resolve();
      events.push('close');
    });
    rs.mocked(removeFixtureRoot).mockImplementationOnce(async () => {
      await Promise.resolve();
      events.push('removeFixtureRoot');
    });
    lint.mockResolvedValue({
      diagnostics: [],
      errorCount: 0,
      warningCount: 0,
      fixableErrorCount: 0,
      fixableWarningCount: 0,
      fileCount: 1,
      ruleCount: 1,
    });
    tester.run('no-process-exit', {
      valid: ['foo()', 'bar()'],
      invalid: [],
    });
    await runner.beforeAll.mock.calls[0][0]();
    await runner.test.mock.calls[0][1]();
    await runner.test.mock.calls[1][1]();
    await runner.afterAll.mock.calls[0][0]();
    expect(serviceMocks.serviceCtor).toHaveBeenCalledTimes(1);
    expect(lint).toHaveBeenCalledTimes(2);
    expect(events).toEqual(['close', 'removeFixtureRoot']);
  });

  test('recreates the service after a lint failure so later cases stay isolated', async () => {
    lint
      .mockRejectedValueOnce(new Error('rslint process exited unexpectedly'))
      .mockResolvedValueOnce({
        diagnostics: [],
        errorCount: 0,
        warningCount: 0,
        fixableErrorCount: 0,
        fixableWarningCount: 0,
        fileCount: 1,
        ruleCount: 1,
      });
    tester.run('no-process-exit', {
      valid: ['boom()', 'ok()'],
      invalid: [],
    });
    await runner.beforeAll.mock.calls[0][0]();
    await expect(runner.test.mock.calls[0][1]()).rejects.toThrow(
      'rslint process exited unexpectedly',
    );
    await runner.test.mock.calls[1][1]();
    await runner.afterAll.mock.calls[0][0]();
    expect(serviceMocks.serviceCtor).toHaveBeenCalledTimes(2);
    expect(serviceMocks.close).toHaveBeenCalledTimes(2);
  });

  test('preserves both IPC errors on concurrent failures without closing a replacement service', async () => {
    let rejectFirst!: (error: Error) => void;
    let rejectSecond!: (error: Error) => void;
    const okResult: LintResponse = {
      diagnostics: [],
      errorCount: 0,
      warningCount: 0,
      fixableErrorCount: 0,
      fixableWarningCount: 0,
      fileCount: 1,
      ruleCount: 1,
    };
    lint
      .mockImplementationOnce(
        async () =>
          new Promise<LintResponse>((_resolve, reject) => {
            rejectFirst = reject;
          }),
      )
      .mockImplementationOnce(
        async () =>
          new Promise<LintResponse>((_resolve, reject) => {
            rejectSecond = reject;
          }),
      )
      .mockResolvedValue(okResult);

    tester.run('no-process-exit', {
      valid: ['first()', 'second()', 'third()', 'fourth()'],
      invalid: [],
    });
    await runner.beforeAll.mock.calls[0][0]();

    const firstRun = runner.test.mock.calls[0][1]();
    const secondRun = runner.test.mock.calls[1][1]();
    expect(serviceMocks.serviceCtor).toHaveBeenCalledTimes(1);

    rejectFirst(new Error('ipc closed #1'));
    await expect(firstRun).rejects.toThrow('ipc closed #1');

    // A replacement service starts before the second in-flight call rejects.
    await runner.test.mock.calls[2][1]();
    expect(serviceMocks.serviceCtor).toHaveBeenCalledTimes(2);

    rejectSecond(new Error('ipc closed #2'));
    await expect(secondRun).rejects.toThrow('ipc closed #2');

    // The replacement service must remain active for subsequent cases.
    await runner.test.mock.calls[3][1]();
    expect(serviceMocks.serviceCtor).toHaveBeenCalledTimes(2);
    expect(
      serviceMocks.close.mock.calls.every(
        ([closedInstance]) => closedInstance === serviceMocks.instances[0],
      ),
    ).toBe(true);

    await runner.afterAll.mock.calls[0][0]();
    expect(serviceMocks.close).toHaveBeenLastCalledWith(
      serviceMocks.instances[1],
    );
  });

  test('rejects syntactically broken autofix output', async () => {
    rs.mocked(lint)
      .mockResolvedValueOnce({
        diagnostics: [
          {
            ruleName: 'node/no-process-exit',
            messageId: 'expected',
            message: 'Expected diagnostic',
            severity: 'error',
            filePath: 'input.js',
            range: {
              start: { line: 1, column: 1 },
              end: { line: 1, column: 11 },
            },
            fixes: [{ startPos: 0, endPos: 5, text: 'const' }],
          },
        ],
        errorCount: 1,
        warningCount: 0,
        fixableErrorCount: 1,
        fixableWarningCount: 0,
        fileCount: 1,
        ruleCount: 1,
      })
      .mockResolvedValueOnce({
        diagnostics: [
          {
            ruleName: 'TypeScript(TS1134)',
            messageId: '',
            message: 'Variable declaration expected.',
            severity: 'error',
            filePath: 'input.js',
            range: {
              start: { line: 1, column: 7 },
              end: { line: 1, column: 8 },
            },
          },
        ],
        output: { 'input.js': 'const = 1;' },
        errorCount: 1,
        warningCount: 0,
        fixableErrorCount: 0,
        fixableWarningCount: 0,
        fileCount: 1,
        ruleCount: 0,
      });

    tester.run('no-process-exit', {
      valid: [],
      invalid: [
        {
          code: 'var a = 1;',
          output: 'const = 1;',
          errors: [
            {
              messageId: 'expected',
              message: 'Expected diagnostic',
              line: 1,
              column: 1,
              endLine: 1,
              endColumn: 11,
            },
          ],
        },
      ],
    });
    await runner.beforeAll.mock.calls[0][0]();
    await expect(runner.test.mock.calls[0][1]()).rejects.toThrow(
      /Autofix output produced invalid syntax:[\s\S]*1:7 TypeScript\(TS1134\): Variable declaration expected\.[\s\S]*const = 1;/,
    );
  });

  test('re-parses suggestion output with a zero-rule request and passes when valid', async () => {
    const root = path.resolve('/fixture');
    rs.mocked(lint)
      .mockResolvedValueOnce({
        diagnostics: [
          {
            ruleName: 'node/no-process-exit',
            messageId: 'expected',
            message: 'Expected diagnostic',
            severity: 'error',
            filePath: 'src/a.tsx',
            range: {
              start: { line: 1, column: 1 },
              end: { line: 1, column: 11 },
            },
            suggestions: [
              {
                messageId: 'useConst',
                message: 'Use const.',
                fixes: [{ startPos: 0, endPos: 3, text: 'const' }],
              },
            ],
          },
        ],
        errorCount: 1,
        warningCount: 0,
        fixableErrorCount: 0,
        fixableWarningCount: 0,
        fileCount: 1,
        ruleCount: 1,
      })
      .mockResolvedValueOnce({
        diagnostics: [],
        errorCount: 0,
        warningCount: 0,
        fixableErrorCount: 0,
        fixableWarningCount: 0,
        fileCount: 1,
        ruleCount: 0,
      });

    tester.run('no-process-exit', {
      valid: [],
      invalid: [
        {
          filename: 'src/a.tsx',
          code: 'var a = <div />;',
          errors: [
            {
              messageId: 'expected',
              message: 'Expected diagnostic',
              line: 1,
              column: 1,
              endLine: 1,
              endColumn: 11,
              suggestions: [
                {
                  messageId: 'useConst',
                  desc: 'Use const.',
                  output: 'const a = <div />;',
                },
              ],
            },
          ],
        },
      ],
    });
    await runner.beforeAll.mock.calls[0][0]();
    await runner.test.mock.calls[0][1]();
    expect(lint).toHaveBeenCalledTimes(2);
    expect(rs.mocked(lint).mock.calls[1][0]).toEqual({
      configDirectory: root,
      workingDirectory: root,
      config: [
        {
          plugins: [],
          languageOptions: {
            globals: {},
            parserOptions: { projectService: false },
          },
          rules: {},
        },
      ],
      fileContents: { [path.join(root, 'src/a.tsx')]: 'const a = <div />;' },
    });
  });

  test('rejects syntactically broken suggestion output clearly', async () => {
    rs.mocked(lint)
      .mockResolvedValueOnce({
        diagnostics: [
          {
            ruleName: 'node/no-process-exit',
            messageId: 'expected',
            message: 'Expected diagnostic',
            severity: 'error',
            filePath: 'input.js',
            range: {
              start: { line: 1, column: 1 },
              end: { line: 1, column: 11 },
            },
            suggestions: [
              {
                messageId: 'useConst',
                message: 'Use const.',
                fixes: [{ startPos: 0, endPos: 5, text: 'const' }],
              },
            ],
          },
        ],
        errorCount: 1,
        warningCount: 0,
        fixableErrorCount: 0,
        fixableWarningCount: 0,
        fileCount: 1,
        ruleCount: 1,
      })
      .mockResolvedValueOnce({
        diagnostics: [
          {
            ruleName: 'TypeScript(TS1134)',
            messageId: '',
            message: 'Variable declaration expected.',
            severity: 'error',
            filePath: 'input.js',
            range: {
              start: { line: 1, column: 7 },
              end: { line: 1, column: 8 },
            },
          },
        ],
        errorCount: 1,
        warningCount: 0,
        fixableErrorCount: 0,
        fixableWarningCount: 0,
        fileCount: 1,
        ruleCount: 0,
      });

    tester.run('no-process-exit', {
      valid: [],
      invalid: [
        {
          code: 'var a = 1;',
          errors: [
            {
              messageId: 'expected',
              message: 'Expected diagnostic',
              line: 1,
              column: 1,
              endLine: 1,
              endColumn: 11,
              suggestions: [
                {
                  messageId: 'useConst',
                  desc: 'Use const.',
                  output: 'const = 1;',
                },
              ],
            },
          ],
        },
      ],
    });
    await runner.beforeAll.mock.calls[0][0]();
    await expect(runner.test.mock.calls[0][1]()).rejects.toThrow(
      /Output of suggestion 0 on error with message: "Expected diagnostic" produced invalid syntax:[\s\S]*1:7 TypeScript\(TS1134\): Variable declaration expected\.[\s\S]*const = 1;/,
    );
  });

  test('rejects syntactically broken expected.fix without top-level output', async () => {
    rs.mocked(lint)
      .mockResolvedValueOnce({
        diagnostics: [
          {
            ruleName: 'node/no-process-exit',
            messageId: 'expected',
            message: 'Expected diagnostic',
            severity: 'error',
            filePath: 'input.js',
            range: {
              start: { line: 1, column: 1 },
              end: { line: 1, column: 11 },
            },
            fixes: [{ startPos: 0, endPos: 5, text: 'const' }],
          },
        ],
        errorCount: 1,
        warningCount: 0,
        fixableErrorCount: 1,
        fixableWarningCount: 0,
        fileCount: 1,
        ruleCount: 1,
      })
      .mockResolvedValueOnce({
        diagnostics: [
          {
            ruleName: 'TypeScript(TS1134)',
            messageId: '',
            message: 'Variable declaration expected.',
            severity: 'error',
            filePath: 'input.js',
            range: {
              start: { line: 1, column: 7 },
              end: { line: 1, column: 8 },
            },
          },
        ],
        errorCount: 1,
        warningCount: 0,
        fixableErrorCount: 0,
        fixableWarningCount: 0,
        fileCount: 1,
        ruleCount: 0,
      });

    tester.run('no-process-exit', {
      valid: [],
      invalid: [
        {
          code: 'var a = 1;',
          errors: [
            {
              messageId: 'expected',
              message: 'Expected diagnostic',
              line: 1,
              column: 1,
              endLine: 1,
              endColumn: 11,
              fix: { range: [0, 5], text: 'const' },
            },
          ],
        },
      ],
    });
    await runner.beforeAll.mock.calls[0][0]();
    await expect(runner.test.mock.calls[0][1]()).rejects.toThrow(
      /Output of errors\[0\]\.fix produced invalid syntax:[\s\S]*1:7 TypeScript\(TS1134\): Variable declaration expected\.[\s\S]*const = 1;/,
    );
  });

  test('deduplicates identical re-parse outputs across suggestions within one case', async () => {
    rs.mocked(lint)
      .mockResolvedValueOnce({
        diagnostics: [
          {
            ruleName: 'node/no-process-exit',
            messageId: 'expected',
            message: 'First diagnostic',
            severity: 'error',
            filePath: 'input.js',
            range: {
              start: { line: 1, column: 1 },
              end: { line: 1, column: 4 },
            },
            suggestions: [
              {
                messageId: 'useConst',
                message: 'Use const.',
                fixes: [{ startPos: 0, endPos: 3, text: 'const' }],
              },
            ],
          },
          {
            ruleName: 'node/no-process-exit',
            messageId: 'expected',
            message: 'Second diagnostic',
            severity: 'error',
            filePath: 'input.js',
            range: {
              start: { line: 1, column: 5 },
              end: { line: 1, column: 6 },
            },
            suggestions: [
              {
                messageId: 'useConst',
                message: 'Use const.',
                fixes: [{ startPos: 0, endPos: 3, text: 'const' }],
              },
            ],
          },
        ],
        errorCount: 2,
        warningCount: 0,
        fixableErrorCount: 0,
        fixableWarningCount: 0,
        fileCount: 1,
        ruleCount: 1,
      })
      .mockResolvedValueOnce({
        diagnostics: [],
        errorCount: 0,
        warningCount: 0,
        fixableErrorCount: 0,
        fixableWarningCount: 0,
        fileCount: 1,
        ruleCount: 0,
      });

    tester.run('no-process-exit', {
      valid: [],
      invalid: [
        {
          code: 'var a = 1;',
          errors: [
            {
              messageId: 'expected',
              message: 'First diagnostic',
              line: 1,
              column: 1,
              endLine: 1,
              endColumn: 4,
              suggestions: [
                {
                  messageId: 'useConst',
                  desc: 'Use const.',
                  output: 'const a = 1;',
                },
              ],
            },
            {
              messageId: 'expected',
              message: 'Second diagnostic',
              line: 1,
              column: 5,
              endLine: 1,
              endColumn: 6,
              suggestions: [
                {
                  messageId: 'useConst',
                  desc: 'Use const.',
                  output: 'const a = 1;',
                },
              ],
            },
          ],
        },
      ],
    });
    await runner.beforeAll.mock.calls[0][0]();
    await runner.test.mock.calls[0][1]();
    expect(lint).toHaveBeenCalledTimes(2);
  });

  test('rejects an autofix pass that does not lint exactly one file', async () => {
    rs.mocked(lint)
      .mockResolvedValueOnce({
        diagnostics: [
          {
            ruleName: 'node/no-process-exit',
            messageId: 'expected',
            message: 'Expected diagnostic',
            severity: 'error',
            filePath: 'input.js',
            range: {
              start: { line: 1, column: 1 },
              end: { line: 1, column: 4 },
            },
            fixes: [{ startPos: 0, endPos: 3, text: 'const' }],
          },
        ],
        errorCount: 1,
        warningCount: 0,
        fixableErrorCount: 1,
        fixableWarningCount: 0,
        fileCount: 1,
        ruleCount: 1,
      })
      .mockResolvedValueOnce({
        diagnostics: [],
        output: { 'input.js': 'const a = 1;' },
        errorCount: 0,
        warningCount: 0,
        fixableErrorCount: 0,
        fixableWarningCount: 0,
        fileCount: 0,
        ruleCount: 0,
      });

    tester.run('no-process-exit', {
      valid: [],
      invalid: [
        {
          code: 'var a = 1;',
          output: 'const a = 1;',
          errors: [
            {
              messageId: 'expected',
              message: 'Expected diagnostic',
              line: 1,
              column: 1,
              endLine: 1,
              endColumn: 4,
            },
          ],
        },
      ],
    });
    await runner.beforeAll.mock.calls[0][0]();
    await expect(runner.test.mock.calls[0][1]()).rejects.toThrow(
      'Expected exactly one linted file in autofix pass',
    );
  });
});
