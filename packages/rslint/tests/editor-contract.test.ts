/**
 * Contract test for the `@rslint/core` subpath exports consumed by the external
 * editor integration (`rstackjs/rstack-editor`).
 *
 * Ecosystem CI tests `rstack-editor` only after landing on `main` (or release
 * PRs). If a change breaks or alters these exports, open a matching change or
 * issue in `rstackjs/rstack-editor` in the same PR cycle and link both.
 */
import { execFileSync } from 'node:child_process';
import { dirname, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { describe, expect, test } from 'rstack/test';

const PACKAGE_ROOT = resolve(dirname(fileURLToPath(import.meta.url)), '..');
const EDITOR_NOTE =
  'rstackjs/rstack-editor depends on this @rslint/core surface; coordinate matching changes/issues in rstackjs/rstack-editor';

interface SubpathInspectResult {
  resolved: string;
  exports: Record<string, string>;
}

/**
 * Resolves and imports a public `@rslint/core` subpath in a fresh Node process
 * so the real `package.json` `exports` map and built `dist/` bundle are tested
 * without bundler `@typescript/source` rewriting.
 */
function inspectBuiltSubpath(subpath: string): SubpathInspectResult {
  const script = `
    const specifier = process.argv[1];
    const resolved = import.meta.resolve(specifier);
    const mod = await import(specifier);
    const exports = Object.fromEntries(
      Object.entries(mod).map(([key, value]) => [key, typeof value]),
    );
    process.stdout.write(JSON.stringify({ resolved, exports }));
  `;
  const stdout = execFileSync(
    process.execPath,
    ['--input-type=module', '-e', script, specifierFor(subpath)],
    { cwd: PACKAGE_ROOT, encoding: 'utf8' },
  );
  return JSON.parse(stdout) as SubpathInspectResult;
}

function specifierFor(subpath: string): string {
  return `@rslint/core/${subpath}`;
}

describe('rstack-editor integration surface', () => {
  test('config-loader public subpath resolves to dist and exports required APIs', () => {
    const { resolved, exports } = inspectBuiltSubpath('config-loader');

    expect(resolved, EDITOR_NOTE).toContain('/dist/');
    expect(exports.ConfigModuleHost, EDITOR_NOTE).toBe('function');
    expect(exports.CONFIG_DISCOVERY_PROTOCOL_VERSION, EDITOR_NOTE).toBe(
      'number',
    );
    expect(exports.resolveRslintBinary, EDITOR_NOTE).toBe('function');
  });

  test('eslint-plugin public subpath resolves to dist and exports required pluginLint host APIs', () => {
    const { resolved, exports } = inspectBuiltSubpath('eslint-plugin');

    expect(resolved, EDITOR_NOTE).toContain('/dist/');
    expect(exports.createPluginLintHost, EDITOR_NOTE).toBe('function');
    expect(exports.buildPluginLintTasks, EDITOR_NOTE).toBe('function');
    expect(exports.buildPluginLintResult, EDITOR_NOTE).toBe('function');
    expect(exports.WorkerPool, EDITOR_NOTE).toBe('function');
  });
});
