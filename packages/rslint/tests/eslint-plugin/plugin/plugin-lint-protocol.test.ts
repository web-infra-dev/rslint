import { describe, test, expect } from 'rstack/test';
import {
  buildPluginLintTasks,
  buildPluginLintResult,
  type EslintPluginLintRequest,
  type ResolvedEslintPluginLintRequest,
} from '../../../src/eslint-plugin/plugin/plugin-lint-protocol.js';
import type { LintFileResult } from '../../../src/eslint-plugin/linter/ecma-language-plugin.js';
import {
  getInternedEnvKey,
  resolvePluginAttachments,
} from '../../../src/eslint-plugin/plugin/attachments.js';
import type { NativeEslintPluginLintRequest } from '../../../src/eslint-plugin/plugin/plugin-lint-protocol.js';

describe('binary plugin frame boundary', () => {
  test('resolves owned bytes and capabilities without decoding either', () => {
    const owned = new Uint8Array([0, 255, 1]),
      capability = { lease: 7, offset: 3, length: 2 };
    const req: EslintPluginLintRequest = {
      collectFixes: true,
      files: [
        { path: 'a.ts', frameAttachment: 0, configKey: 'config' },
        { path: 'b.ts', frame: 'AP8B' },
        { path: 'c.ts', frameAttachment: 1 },
        { path: 'd.ts', frame: 'AA==' },
        { path: 'e.ts', frame: 'AAA=' },
      ],
    };
    const resolved = resolvePluginAttachments(req, [owned, capability]);
    expect(resolved.files[0].frame).toBe(owned);
    expect(resolved.files[1].frame).toEqual(Buffer.from(owned));
    expect(resolved.files[2].frame).toBe(capability);
    expect(resolved.files[3].frame).toEqual(Buffer.from([0]));
    expect(resolved.files[4].frame).toEqual(Buffer.from([0, 0]));
    expect(req.files[0].frameAttachment).toBe(0);
  });

  test('resolves deduplicated languageOptionsTable and settingsTable indices and rejects out-of-bounds indices', () => {
    const sharedLang = { ecmaVersion: 2024, sourceType: 'module' };
    const sharedSettings = { react: { version: '19' } };
    const inlineSettings = { react: { version: '18' } };
    const req: NativeEslintPluginLintRequest = {
      collectFixes: false,
      languageOptionsTable: [sharedLang],
      languageOptionsIds: ['lang-hash-1'],
      settingsTable: [sharedSettings],
      settingsIds: ['settings-hash-1'],
      files: [
        {
          path: 'a.ts',
          frameAttachment: 0,
          languageOptionsIndex: 0,
          settingsIndex: 0,
        },
        {
          path: 'b.ts',
          frameAttachment: 0,
          languageOptionsIndex: 0,
          settings: inlineSettings,
        },
      ],
    };
    const resolved = resolvePluginAttachments(req, [new Uint8Array([1])]);
    expect(resolved.files[0].languageOptions).toBe(sharedLang);
    expect(resolved.files[1].languageOptions).toBe(sharedLang);
    expect(resolved.files[0].settings).toBe(sharedSettings);
    expect(resolved.files[1].settings).toBe(inlineSettings);
    expect(getInternedEnvKey(sharedLang)).toBe('l:lang-hash-1');
    expect(getInternedEnvKey(sharedSettings)).toBe('s:settings-hash-1');
    expect(getInternedEnvKey(inlineSettings)).toBeUndefined();

    expect(() =>
      resolvePluginAttachments(
        {
          collectFixes: false,
          languageOptionsTable: [sharedLang],
          files: [
            { path: 'bad.ts', frameAttachment: 0, languageOptionsIndex: 1 },
          ],
        },
        [new Uint8Array([1])],
      ),
    ).toThrow(/invalid plugin languageOptions table index/);

    expect(() =>
      resolvePluginAttachments(
        {
          collectFixes: false,
          settingsTable: [sharedSettings],
          files: [{ path: 'bad.ts', frameAttachment: 0, settingsIndex: -1 }],
        },
        [new Uint8Array([1])],
      ),
    ).toThrow(/invalid plugin settings table index/);
  });
});

function input(
  files: ResolvedEslintPluginLintRequest['files'],
  opts: Partial<ResolvedEslintPluginLintRequest> = {},
): ResolvedEslintPluginLintRequest {
  return { files, collectFixes: false, ...opts };
}

describe('buildPluginLintTasks', () => {
  test('forwards native source capabilities without decoding or reading files', () => {
    const frame = { lease: 1, offset: 0, length: 12 };
    const tasks = buildPluginLintTasks(input([{ path: '/missing.ts', frame }]));
    expect(tasks[0].frame).toBe(frame);
    expect(tasks[0].text).toBeUndefined();
  });
  test('configKey absent on file → empty string on task', () => {
    const tasks = buildPluginLintTasks(
      input([{ path: '/a.ts', frame: new Uint8Array([1]) }]),
    );
    expect(tasks).toHaveLength(1);
    expect(tasks[0].configKey).toBe('');
  });

  test('configKey passes through verbatim', () => {
    const tasks = buildPluginLintTasks(
      input([
        {
          path: '/proj/pkg-a/a.ts',
          frame: new Uint8Array([1]),
          configKey: '/proj/pkg-a',
        },
      ]),
    );
    expect(tasks).toHaveLength(1);
    expect(tasks[0].configKey).toBe('/proj/pkg-a');
  });

  test('shared rules / collectFixes / suggestionsMode propagate to every task', () => {
    const tasks = buildPluginLintTasks(
      input(
        [
          { path: '/a.ts', frame: new Uint8Array([1]) },
          { path: '/b.ts', frame: new Uint8Array([1]) },
        ],
        {
          rules: {
            'uc/no-null': { options: [{ checkStrictEquality: true }] },
            'uc/prefer-array-some': { options: [] },
          },
          collectFixes: true,
          suggestionsMode: 'eager',
        },
      ),
    );
    expect(tasks).toHaveLength(2);
    for (const t of tasks) {
      expect(t.collectFixes).toBe(true);
      expect(t.suggestionsMode).toBe('eager');
      expect(Object.keys(t.rules).sort()).toEqual([
        'uc/no-null',
        'uc/prefer-array-some',
      ]);
      expect(t.rules['uc/no-null'].options).toEqual([
        { checkStrictEquality: true },
      ]);
    }
  });

  test('rules / collectFixes / suggestionsMode defaults are sensible', () => {
    const tasks = buildPluginLintTasks({
      cwd: '/workspace/pkg',
      files: [{ path: '/a.ts', frame: new Uint8Array([1]) }],
      collectFixes: false,
    });
    expect(tasks[0].cwd).toBe('/workspace/pkg');
    expect(tasks[0].collectFixes).toBe(false);
    expect(tasks[0].suggestionsMode).toBe('off');
    expect(tasks[0].rules).toEqual({});
  });

  test('languageOptions, settings, and scope pass through opaquely', () => {
    const langOpts = { parserOptions: { ecmaVersion: 2024 as const } };
    const settings = { react: { version: '19.0.0' } };
    const scope = { typescript: true, lib: ['es2022'] };
    const tasks = buildPluginLintTasks(
      input([
        {
          path: '/a.tsx',
          frame: new Uint8Array([1]),
          languageOptions: langOpts,
          settings,
          scope,
        },
      ]),
    );
    expect(tasks[0].languageOptions).toBe(langOpts);
    expect(tasks[0].settings).toBe(settings);
    expect(tasks[0].scope).toBe(scope);
  });
});

describe('buildPluginLintResult', () => {
  test('projects to the 6-field wire shape, drops aggregate convenience fields', () => {
    const results: LintFileResult[] = [
      {
        filePath: '/a.ts',
        diagnostics: [
          {
            ruleName: 'uc/no-null',
            message: 'do not use null',
            startPos: 10,
            endPos: 14,
          },
        ],
        // Aggregate convenience fields: present on LintFileResult,
        // absent on the wire shape Go decodes. The projection MUST
        // drop them so we can't silently grow the wire contract by
        // accident.
        fixes: [{ range: [10, 14], text: 'undefined' }],
        suggestionsCount: 0,
        cancelled: false,
      },
    ];
    const projected = buildPluginLintResult(results);
    expect(projected.results).toHaveLength(1);
    const r = projected.results[0];
    // Exactly the 6 Go-visible fields, no more.
    expect(Object.keys(r).sort()).toEqual(
      [
        'cancelled',
        'diagnostics',
        'filePath',
        'parseError',
        'ruleErrors',
        'ruleTimes',
      ].sort(),
    );
    expect(r.filePath).toBe('/a.ts');
    expect(r.diagnostics).toHaveLength(1);
    expect(r.cancelled).toBe(false);
  });

  test('forwards parseError and ruleErrors when present', () => {
    const results: LintFileResult[] = [
      {
        filePath: '/broken.ts',
        diagnostics: [],
        fixes: [],
        suggestionsCount: 0,
        cancelled: false,
        parseError: 'parse: unexpected token',
        ruleErrors: [
          { rule: 'uc/no-null', message: 'create threw: x undefined' },
        ],
      },
    ];
    const projected = buildPluginLintResult(results);
    expect(projected.results[0].parseError).toBe('parse: unexpected token');
    expect(projected.results[0].ruleErrors).toEqual([
      { rule: 'uc/no-null', message: 'create threw: x undefined' },
    ]);
  });

  test('empty input yields empty results array (not undefined)', () => {
    expect(buildPluginLintResult([])).toEqual({ results: [] });
  });
});
