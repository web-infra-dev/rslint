import path from 'node:path';
import util from 'node:util';
import { afterAll } from 'rstack/test';

import type { RslintConfigEntry } from '@rslint/core';
import {
  NodeRslintService,
  type LintOptions,
  type LintResponse,
} from '@rslint/core/internal';
import { RSLintService } from '@rslint/core/service';

import { buildConfigForSettings } from '../src/util/load-test-config';
import { rejectFocusedCases } from '../src/util/reject-focused-cases';

interface SuggestionOutput {
  messageId?: string;
  desc?: string;
  data?: Record<string, unknown> | undefined;
  output: string;
}

interface TestCaseError {
  message?: string | RegExp;
  messageId?: string;
  /**
   * @deprecated `type` is deprecated and will be removed in the next major version.
   */
  type?: string | undefined;
  data?: any;
  line?: number | undefined;
  column?: number | undefined;
  endLine?: number | undefined;
  endColumn?: number | undefined;
  suggestions?: SuggestionOutput[] | undefined;
}

// Port from 'eslint'
export interface ValidTestCase {
  name?: string;
  code: string;
  options?: any;
  filename?: string | undefined;
  languageOptions?: RslintConfigEntry['languageOptions'];
  only?: boolean;
  settings?: Record<string, any> | undefined;
}

export interface InvalidTestCase extends ValidTestCase {
  errors: number | (TestCaseError | string)[];
  output?: string | null | undefined;
}

export class RuleTester {
  run(
    ruleName: string,
    _rule: never,
    cases: {
      valid: ValidTestCase[];
      invalid: InvalidTestCase[];
    },
  ) {
    ruleName = 'unicorn/' + ruleName;
    rejectFocusedCases(cases);
    describe(ruleName, () => {
      const cwd = process.cwd();
      const config = path.resolve(import.meta.dirname, './rslint.config.mjs');
      let service: RSLintService | undefined;
      const runLint = async (request: LintOptions): Promise<LintResponse> => {
        const active = (service ??= new RSLintService(new NodeRslintService()));
        try {
          return await active.lint(request);
        } catch (error) {
          if (service === active) {
            service = undefined;
          }
          await active.close().catch(() => undefined);
          throw error;
        }
      };
      afterAll(async () => {
        const active = service;
        service = undefined;
        await active?.close();
      });

      test('valid', async () => {
        for (const validCase of cases.valid) {
          const code =
            typeof validCase === 'string' ? validCase : validCase.code;

          const options =
            typeof validCase === 'string' ? [] : validCase.options || [];
          const languageOptions =
            typeof validCase === 'string'
              ? undefined
              : validCase.languageOptions;
          const settings =
            typeof validCase === 'string' ? undefined : validCase.settings;
          const defaultFilename = 'src/virtual.tsx';
          const filename =
            typeof validCase === 'string'
              ? defaultFilename
              : (validCase.filename ?? defaultFilename);
          const absoluteFilename = path.resolve(import.meta.dirname, filename);

          const { config: resolvedConfig, configDirectory } =
            await buildConfigForSettings(config, settings);
          const diags = await runLint({
            config: [
              ...resolvedConfig,
              {
                ...(languageOptions ? { languageOptions } : {}),
                rules: {
                  [ruleName]:
                    Array.isArray(options) && options.length > 0
                      ? ['error', ...options]
                      : 'error',
                },
              },
            ],
            configDirectory,
            workingDirectory: cwd,
            fileContents: {
              [absoluteFilename]: code,
            },
          });

          assert(
            diags.diagnostics?.length === 0,
            `Expected no diagnostics for valid case (${filename}), but got: ${JSON.stringify(diags)}\nCode: ${code}`,
          );
        }
      });
      test('invalid', async () => {
        for (const item of cases.invalid) {
          assert.ok(
            item.errors || item.errors === 0,
            `Did not specify errors for an invalid test of ${ruleName}`,
          );
          if (Array.isArray(item.errors) && item.errors.length === 0) {
            assert.fail('Invalid cases must have at least one error');
          }

          const { code, options = [], settings, languageOptions } = item;
          const defaultFilename = 'src/virtual.tsx';
          const filename =
            typeof item === 'string'
              ? defaultFilename
              : (item.filename ?? defaultFilename);
          const absoluteFilename = path.resolve(import.meta.dirname, filename);
          const { config: resolvedConfig, configDirectory } =
            await buildConfigForSettings(config, settings);
          const diags = await runLint({
            config: [
              ...resolvedConfig,
              {
                ...(languageOptions ? { languageOptions } : {}),
                rules: {
                  [ruleName]:
                    Array.isArray(options) && options.length > 0
                      ? ['error', ...options]
                      : 'error',
                },
              },
            ],
            configDirectory,
            workingDirectory: cwd,
            fileContents: {
              [absoluteFilename]: code,
            },
          });

          if (typeof item.errors === 'number') {
            if (item.errors === 0) {
              assert.fail(
                "Invalid cases must have 'error' value greater than 0",
              );
            }

            assert.strictEqual(
              diags.diagnostics.length,
              item.errors,
              util.format(
                'Should have %d error%s but had %d: %s',
                item.errors,
                item.errors === 1 ? '' : 's',
                diags.diagnostics.length,
                util.inspect(diags.diagnostics),
              ),
            );
          } else {
            assert.strictEqual(
              diags.diagnostics.length,
              item.errors.length,
              util.format(
                'Should have %d error%s but had %d for filename %s: %s',
                item.errors.length,
                item.errors.length === 1 ? '' : 's',
                diags.diagnostics.length,
                filename,
                util.inspect(diags.diagnostics),
              ),
            );

            const hasMessageOfThisRule = diags.diagnostics.some(
              (d) => d.ruleName === ruleName,
            );

            for (let i = 0, l = item.errors.length; i < l; i++) {
              const error = item.errors[i];
              const message = diags.diagnostics[i];

              assert(
                hasMessageOfThisRule,
                `Error rule name should be the same as the name of the rule being tested. Got ${message.ruleName}, expected ${ruleName}`,
              );
              if (typeof error === 'string' || error instanceof RegExp) {
                assertMessageMatches(message.message, error);
                assert.ok(
                  message.suggestions === void 0,
                  `Error at index ${i} has suggestions. Please convert the test error into an object and specify 'suggestions' property on it to test suggestions.`,
                );
              } else if (typeof error === 'object' && error !== null) {
                if (typeof error.message === 'string') {
                  assertMessageMatches(message.message, error.message);
                }
                if (error.messageId !== undefined) {
                  assert.strictEqual(message.messageId, error.messageId);
                }
              }
            }
          }
        }
      });
    });
  }
}

function assertMessageMatches(actual: string, expected: string | RegExp): void {
  if (expected instanceof RegExp) {
    assert.ok(
      expected.test(actual),
      `Expected '${actual}' to match ${expected}`,
    );
  } else {
    assert.strictEqual(actual, expected);
  }
}
