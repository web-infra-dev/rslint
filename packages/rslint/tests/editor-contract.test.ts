/**
 * Contract test for the `@rslint/core` subpath exports consumed by the external
 * editor integration (`rstackjs/rstack-editor`).
 *
 * Ecosystem CI tests `rstack-editor` only after landing on `main` (or release
 * PRs). If a change breaks or alters these exports, open a matching change or
 * issue in `rstackjs/rstack-editor` in the same PR cycle and link both.
 */
import { readFileSync } from 'node:fs';
import { dirname, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { describe, expect, test } from 'rstack/test';

import * as configLoader from '../src/config/config-loader.js';
import * as eslintPlugin from '../src/eslint-plugin/index.js';

const PACKAGE_ROOT = resolve(dirname(fileURLToPath(import.meta.url)), '..');
const EDITOR_NOTE =
  'rstackjs/rstack-editor depends on this @rslint/core surface; coordinate matching changes/issues in rstackjs/rstack-editor';

describe('rstack-editor integration surface', () => {
  test('package.json exposes config-loader and eslint-plugin subpaths', () => {
    const pkg = JSON.parse(
      readFileSync(resolve(PACKAGE_ROOT, 'package.json'), 'utf8'),
    ) as { exports?: Record<string, unknown> };

    expect(pkg.exports?.['./config-loader'], EDITOR_NOTE).toBeDefined();
    expect(pkg.exports?.['./eslint-plugin'], EDITOR_NOTE).toBeDefined();
  });

  test('config-loader exports required runtime APIs', () => {
    expect(typeof configLoader.ConfigModuleHost, EDITOR_NOTE).toBe('function');
    expect(
      typeof configLoader.CONFIG_DISCOVERY_PROTOCOL_VERSION,
      EDITOR_NOTE,
    ).toBe('number');
    expect(typeof configLoader.resolveRslintBinary, EDITOR_NOTE).toBe(
      'function',
    );
  });

  test('eslint-plugin exports required pluginLint host APIs', () => {
    expect(typeof eslintPlugin.createPluginLintHost, EDITOR_NOTE).toBe(
      'function',
    );
    expect(typeof eslintPlugin.buildPluginLintTasks, EDITOR_NOTE).toBe(
      'function',
    );
    expect(typeof eslintPlugin.buildPluginLintResult, EDITOR_NOTE).toBe(
      'function',
    );
    expect(typeof eslintPlugin.WorkerPool, EDITOR_NOTE).toBe('function');
  });
});
