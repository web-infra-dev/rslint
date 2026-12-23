import path from 'node:path';
import type { LintOptions } from '@rslint/core/internal';
import type { RuleTesterConfig, TestCase, ValidTestCase } from './types.ts';

/** Builds the lint request that runs one rule over one case. */
export function buildLintRequest(
  config: RuleTesterConfig,
  ruleName: string,
  root: string,
  item: ValidTestCase | TestCase,
): { request: LintOptions; filename: string } {
  const { languageOptions } = config;
  const filename = path.join(
    root,
    item.filename ?? config.filename ?? 'input.js',
  );
  const options =
    typeof item.options === 'function'
      ? item.options(root)
      : (item.options ?? []);
  const request: LintOptions = {
    configDirectory: root,
    workingDirectory: root,
    config: [
      {
        plugins: config.plugin ? [config.plugin] : [],
        languageOptions: {
          ...languageOptions,
          ...item.languageOptions,
          globals: {
            ...languageOptions?.globals,
            ...item.languageOptions?.globals,
          },
          parserOptions: {
            projectService: false,
            ...languageOptions?.parserOptions,
            ...item.languageOptions?.parserOptions,
          },
        },
        settings: item.settings,
        rules: { [ruleName]: ['error', ...options] },
      },
    ],
    fileContents: { [filename]: item.code },
  };
  return { request, filename };
}

/**
 * Builds a zero-rule lint request that re-parses `code` with the same
 * filename, fixture root, and language options to surface tsgo syntax errors.
 */
export function buildParseCheckRequest(
  request: LintOptions,
  filename: string,
  code: string,
): LintOptions {
  const entry = request.config?.[0];
  return {
    configDirectory: request.configDirectory,
    workingDirectory: request.workingDirectory,
    config: [
      {
        plugins: [],
        ...(entry?.languageOptions !== undefined
          ? { languageOptions: entry.languageOptions }
          : {}),
        rules: {},
      },
    ],
    fileContents: { [filename]: code },
  };
}
