/**
 * Contract test for the `@rslint/core` subpath exports (runtime bundles and
 * `.d.ts` wire types) consumed by the external editor integration
 * (`rstackjs/rstack-editor`).
 *
 * Ecosystem CI tests `rstack-editor` only after landing on `main` (or release
 * PRs). If a change breaks or alters these exports, open a matching change or
 * issue in `rstackjs/rstack-editor` in the same PR cycle and link both.
 */
import { execFileSync } from 'node:child_process';
import { dirname, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { describe, expect, test } from 'rstack/test';
import ts from 'typescript';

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
    ['--input-type=module', '-e', script, `@rslint/core/${subpath}`],
    { cwd: PACKAGE_ROOT, encoding: 'utf8' },
  );
  return JSON.parse(stdout) as SubpathInspectResult;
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

  test('built public subpaths compile against editor wire type imports', () => {
    const virtualFile = resolve(
      PACKAGE_ROOT,
      '__editor_contract_consumer__.mts',
    );
    const consumerSource = `
      import {
        ConfigModuleHost,
        CONFIG_DISCOVERY_PROTOCOL_VERSION,
        resolveRslintBinary,
        type ActivateConfigsRequest,
        type ActivateConfigsResponse,
        type ConfigModuleCandidate,
        type ConfigModuleEslintPluginEntry,
        type ConfigModuleHostOptions,
        type ConfigModuleLoadResult,
        type EffectiveConfigModule,
        type LoadConfigsRequest,
        type LoadConfigsResponse,
        type PluginConfigDescriptor,
      } from '@rslint/core/config-loader';
      import {
        WorkerPool,
        buildPluginLintResult,
        buildPluginLintTasks,
        createPluginLintHost,
        type ConfigDescriptor,
        type EslintPluginLintRequest,
        type EslintPluginLintResult,
        type LintTask,
        type PluginLintHost,
        type ResolvedEslintPluginLintRequest,
        type TypeServiceHostRequest,
        type TypeServiceHostResponse,
        type TypeServiceHostTransport,
        type WorkerPoolOptions,
      } from '@rslint/core/eslint-plugin';

      export type EditorContractSurface = [
        typeof ConfigModuleHost,
        typeof CONFIG_DISCOVERY_PROTOCOL_VERSION,
        typeof resolveRslintBinary,
        ActivateConfigsRequest,
        ActivateConfigsResponse,
        ConfigModuleCandidate,
        ConfigModuleEslintPluginEntry,
        ConfigModuleHostOptions,
        ConfigModuleLoadResult,
        EffectiveConfigModule,
        LoadConfigsRequest,
        LoadConfigsResponse,
        PluginConfigDescriptor,
        typeof WorkerPool,
        typeof buildPluginLintResult,
        typeof buildPluginLintTasks,
        typeof createPluginLintHost,
        ConfigDescriptor,
        EslintPluginLintRequest,
        EslintPluginLintResult,
        LintTask,
        PluginLintHost,
        ResolvedEslintPluginLintRequest,
        TypeServiceHostRequest,
        TypeServiceHostResponse,
        TypeServiceHostTransport,
        WorkerPoolOptions,
      ];
    `;

    const options: ts.CompilerOptions = {
      module: ts.ModuleKind.NodeNext,
      moduleResolution: ts.ModuleResolutionKind.NodeNext,
      target: ts.ScriptTarget.ES2022,
      strict: true,
      noEmit: true,
      skipLibCheck: true,
      customConditions: [],
    };
    const baseHost = ts.createCompilerHost(options);
    const normalizedVirtual = virtualFile.replace(/\\/g, '/');
    const host: ts.CompilerHost = {
      ...baseHost,
      fileExists: (fileName) =>
        fileName.replace(/\\/g, '/') === normalizedVirtual ||
        baseHost.fileExists(fileName),
      readFile: (fileName) =>
        fileName.replace(/\\/g, '/') === normalizedVirtual
          ? consumerSource
          : baseHost.readFile(fileName),
      getSourceFile: (fileName, languageVersion, onError, shouldCreate) => {
        if (fileName.replace(/\\/g, '/') === normalizedVirtual) {
          return ts.createSourceFile(fileName, consumerSource, languageVersion);
        }
        return baseHost.getSourceFile(
          fileName,
          languageVersion,
          onError,
          shouldCreate,
        );
      },
    };

    const program = ts.createProgram([virtualFile], options, host);
    const diagnostics = ts
      .getPreEmitDiagnostics(program)
      .map((d) => ts.flattenDiagnosticMessageText(d.messageText, '\n'));
    expect(diagnostics, EDITOR_NOTE).toEqual([]);

    const loadedFiles = program
      .getSourceFiles()
      .map((sf) => sf.fileName.replace(/\\/g, '/'));
    expect(
      loadedFiles.some((f) => f.endsWith('/dist/config-loader.d.ts')),
      EDITOR_NOTE,
    ).toBe(true);
    expect(
      loadedFiles.some((f) => f.endsWith('/dist/eslint-plugin/index.d.ts')),
      EDITOR_NOTE,
    ).toBe(true);
  });
});
