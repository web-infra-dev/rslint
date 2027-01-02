import { execFileSync } from 'node:child_process';
import { mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { dirname, join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { types } from 'node:util';
import v8 from 'node:v8';
import vm from 'node:vm';
import { describe, test, expect, rs } from 'rstack/test';
import { makeMinimalProgramFrame } from '../program-frame.js';
import {
  lintFile,
  lintFileWithContext,
  prepareLintContext,
  registerLazyTypeServices,
  resetShmScratchForTests,
} from '../../../src/eslint-plugin/linter/ecma-language-plugin.js';
import { FrameCancelled } from '../../../src/languages/js/frame-cancel.js';
import { getNativeBinding } from '../../../src/native/binding.js';
import type { SharedBytes } from '../../../src/native/types.js';
import type { SourceCode } from '../../../src/eslint-plugin/source-code/source-code.js';
import {
  applyDeclaredGlobals,
  clonePlainGlobals,
  makeScopeManagerFactory,
  markInternedGlobals,
} from '../../../src/languages/js/scope-factory.js';
import {
  clonePlainJson,
  clonePlainJsonOrStructured,
  isPlainJson,
} from '../../../src/eslint-plugin/linter/options-defaults.js';
import { decodeFrame } from '../../../src/languages/js/frame.js';
import { FRAME_SCHEMAS } from '../../../src/languages/js/frame-schema.js';

describe('Global bindings and prepared rule isolation', () => {
  test('applies frozen and mutable globals with per-file inline overrides', () => {
    const frozenGlobals = Object.freeze({
      window: 'readonly' as const,
      CustomWritable: 'writable' as const,
      Array: 'off' as const,
    });

    const src = 'const x = 1;';
    const decoded = decodeFrame(
      makeMinimalProgramFrame(Buffer.from(src, 'utf8'), src.length),
    );
    const makeSm = (sourceType: 'commonjs' | 'module' = 'commonjs') =>
      makeScopeManagerFactory(decoded.ast, {
        filePath: sourceType === 'commonjs' ? 'a.cjs' : 'a.mjs',
        sourceType,
        ecmaVersion: 2024,
        useTsScope: false,
      })();

    const summarize = (sm: unknown) => {
      const gs = (
        sm as {
          globalScope: {
            variables: Array<{
              name: string;
              writeable?: boolean;
              eslintImplicitGlobalSetting?: string;
              eslintExplicitGlobal?: boolean;
              eslintExported?: boolean;
              eslintUsed?: boolean;
            }>;
          };
        }
      ).globalScope;
      return gs.variables.map((v) => ({
        name: v.name,
        writeable: v.writeable,
        implicit: v.eslintImplicitGlobalSetting,
        explicit: v.eslintExplicitGlobal,
        exported: v.eslintExported,
        used: v.eslintUsed,
      }));
    };

    const inlineGlobals = {
      require: { value: 'off' as const },
      InlineAdded: { value: 'writable' as const, comments: ['c1'] },
    };
    const smCold = makeSm('commonjs');
    const smWarm = makeSm('commonjs');
    applyDeclaredGlobals(smCold, {
      ecmaVersion: 2024,
      sourceType: 'commonjs',
      globals: frozenGlobals,
      inlineGlobals,
      exportedVariables: ['InlineAdded'],
    });
    applyDeclaredGlobals(smWarm, {
      ecmaVersion: 2024,
      sourceType: 'commonjs',
      globals: frozenGlobals,
      inlineGlobals,
      exportedVariables: ['InlineAdded'],
    });
    expect(summarize(smWarm)).toEqual(summarize(smCold));

    // Inline declarations stay local to a file.
    const smClean = makeSm('commonjs');
    applyDeclaredGlobals(smClean, {
      ecmaVersion: 2024,
      sourceType: 'commonjs',
      globals: frozenGlobals,
    });
    const cleanNames = new Set(summarize(smClean).map((v) => v.name));
    expect(cleanNames.has('require')).toBe(true);
    expect(cleanNames.has('InlineAdded')).toBe(false);
    expect(cleanNames.has('Array')).toBe(false);

    const plain = makeSm('commonjs');
    applyDeclaredGlobals(plain, { ecmaVersion: 2024, sourceType: 'commonjs' });
    const plainNames = new Set(summarize(plain).map((v) => v.name));
    expect(plainNames.has('Array')).toBe(true);
    expect(plainNames.has('require')).toBe(true);
    for (const name of ['window', 'CustomWritable', 'InlineAdded']) {
      expect(plainNames.has(name)).toBe(false);
    }

    // Mutable globals objects are NOT memoized across in-place mutations.
    const mutableGlobals: Record<string, 'readonly' | 'writable'> = {
      Alpha: 'readonly',
    };
    const smMut1 = makeSm('module');
    applyDeclaredGlobals(smMut1, {
      ecmaVersion: 2024,
      sourceType: 'module',
      globals: mutableGlobals,
    });
    mutableGlobals.Beta = 'writable';
    const smMut2 = makeSm('module');
    applyDeclaredGlobals(smMut2, {
      ecmaVersion: 2024,
      sourceType: 'module',
      globals: mutableGlobals,
    });
    expect(summarize(smMut1).some((v) => v.name === 'Beta')).toBe(false);
    expect(summarize(smMut2).some((v) => v.name === 'Beta')).toBe(true);
  });

  test('keeps builtin globals isolated across editions and source types', () => {
    const names = (ecmaVersion: number, sourceType: 'commonjs' | 'module') => {
      const globalScope = {
        set: new Map<string, unknown>(),
        variables: [],
        through: [],
      };
      applyDeclaredGlobals({ globalScope }, { ecmaVersion, sourceType });
      return globalScope.set;
    };
    expect(names(5, 'commonjs').has('Promise')).toBe(false);
    expect(names(2015, 'commonjs').has('Promise')).toBe(true);
    expect(names(2015, 'commonjs').has('require')).toBe(true);
    expect(names(2015, 'module').has('require')).toBe(false);
    expect(names(5, 'commonjs').has('Promise')).toBe(false);
  });

  test('a clone failure cannot expose shared rule options to a plugin', () => {
    const original = { allow: ['original'] };
    const seen: string[][] = [];
    const rule = {
      create({ options }: { options: [typeof original] }) {
        seen.push([...options[0].allow]);
        options[0].allow.push('modified');
        return {};
      },
    };
    const prepared = prepareLintContext(
      { cwd: '/workspace', rules: { 'test/a': { options: [original] } } },
      { plugins: [], rules: new Map([['test/a', rule]]) },
    );
    const frame = makeMinimalProgramFrame(Buffer.alloc(0), 0);
    // Deep JSON can cross the Worker boundary and still exceed the available
    // stack in structuredClone. The exact depth depends on the Node build.
    const clone = rs
      .spyOn(globalThis, 'structuredClone')
      .mockImplementationOnce(() => {
        throw new RangeError('Maximum call stack size exceeded');
      });
    try {
      for (const filePath of ['a.js', 'b.js']) {
        lintFileWithContext(
          { filePath, frame, collectFixes: false, suggestionsMode: 'off' },
          prepared,
        );
      }
    } finally {
      clone.mockRestore();
    }
    expect(seen).toEqual([['original'], ['original']]);
    expect(original.allow).toEqual(['original']);
  });

  test('PreparedLintContext preserves writable user options, WeakMap identity on frozen default presets, prototype-inherited defaultOptions, and dynamic defaults across files', () => {
    const observations: Array<{
      file: string;
      sortedAllow: string[];
      mode: unknown;
      strict: unknown;
      presetHit: boolean;
      inheritedMode: unknown;
      reactVersion: unknown;
      globalWin: unknown;
    }> = [];

    const frozenPreset = Object.freeze({ tag: 'preset-v1' });
    const presetRegistry = new WeakMap<object, string>([
      [frozenPreset, 'hit-v1'],
    ]);

    const sharedMetaProto: { defaultOptions?: readonly unknown[] } = {};
    const inheritedMeta = Object.freeze(Object.create(sharedMetaProto)) as {
      defaultOptions?: readonly unknown[];
    };

    const userMutatingAndPresetRule = Object.freeze({
      meta: Object.freeze({
        defaultOptions: Object.freeze([
          Object.freeze({
            preset: frozenPreset,
            enabled: false,
          }),
        ]),
        schema: Object.freeze([
          Object.freeze({
            type: 'object',
            properties: Object.freeze({
              allow: Object.freeze({
                type: 'array',
                default: Object.freeze(['z', 'a']),
              }),
              mode: Object.freeze({ type: 'string', default: 'auto' }),
              strict: Object.freeze({ type: 'boolean', default: false }),
              enabled: Object.freeze({ type: 'boolean', default: false }),
            }),
          }),
        ]),
      }),
      create(ctx: {
        filename: string;
        options: readonly unknown[];
        settings: Record<string, unknown>;
        languageOptions: {
          globals?: Record<string, unknown>;
          ecmaVersion?: unknown;
        };
      }) {
        const opt0 = ctx.options[0] as {
          allow: string[];
          mode: string;
          strict: boolean;
          preset: object;
        };
        const react = ctx.settings.react as { version: string };

        expect(Object.isFrozen(ctx.options)).toBe(false);
        expect(Object.isFrozen(opt0)).toBe(false);
        expect(Object.isFrozen(opt0.allow)).toBe(false);
        expect(Object.isFrozen(ctx.settings)).toBe(false);
        expect(Object.isFrozen(react)).toBe(false);
        expect(Object.isFrozen(ctx.languageOptions)).toBe(false);

        opt0.allow.sort();
        observations.push({
          file: ctx.filename,
          sortedAllow: [...opt0.allow],
          mode: opt0.mode,
          strict: opt0.strict,
          presetHit: presetRegistry.get(opt0.preset) === 'hit-v1',
          inheritedMode: undefined,
          reactVersion: react.version,
          globalWin: ctx.languageOptions.globals?.window,
        });

        // Mutate file-local user/schema-defaulted copy — must not corrupt interned userOptions.
        opt0.allow.push('injected');
        opt0.mode = 'corrupted';
        react.version = '0.0.0';
        return {};
      },
    });

    const protoInheritedRule = Object.freeze({
      meta: inheritedMeta,
      create(ctx: { filename: string; options: readonly unknown[] }) {
        const last = observations.at(-1);
        if (last && last.file === ctx.filename) {
          last.inheritedMode =
            (ctx.options[0] as { mode?: string } | undefined)?.mode ?? 'empty';
        }
        return {};
      },
    });

    // Mutable plugin rule with nested getter and writable defaultOptions updates across files.
    let nestedGetterState = 'first';
    const nestedGetterDefaultObj: Record<string, unknown> = {};
    Object.defineProperty(nestedGetterDefaultObj, 'mode', {
      get() {
        return nestedGetterState;
      },
      enumerable: true,
    });
    const writableDefaultObj = { mode: 'first' };

    const dynamicDefaultsRule = {
      meta: {
        defaultOptions: [nestedGetterDefaultObj, writableDefaultObj],
      },
      create(ctx: {
        options: readonly unknown[];
        report: (d: {
          loc: { line: number; column: number };
          message: string;
        }) => void;
      }) {
        const slot0 = ctx.options[0] as { mode: string };
        const slot1 = ctx.options[1] as { mode: string };
        ctx.report({
          loc: { line: 1, column: 0 },
          message: `${slot0.mode}|${slot1.mode}`,
        });
        nestedGetterState = 'second';
        writableDefaultObj.mode = 'second';
        return {};
      },
    };

    const loadedPlugins = {
      plugins: [],
      rules: new Map<string, unknown>([
        ['test/mutator', userMutatingAndPresetRule],
        ['test/proto-inherited', protoInheritedRule],
        ['test/dynamic-defaults', dynamicDefaultsRule],
      ]),
    };

    const prepared = prepareLintContext(
      {
        cwd: '/workspace',
        rules: {
          'test/mutator': { options: [{ strict: true, enabled: true }] },
          'test/proto-inherited': { options: [] },
          'test/dynamic-defaults': { options: [] },
        },
      },
      loadedPlugins,
    );

    const src = 'const alpha = 1;';
    const frame = makeMinimalProgramFrame(Buffer.from(src, 'utf8'), src.length);

    const res1 = lintFileWithContext(
      {
        filePath: 'file1.ts',
        frame,
        settings: { react: { version: '19.1.0' } },
        languageOptions: {
          ecmaVersion: 2024,
          sourceType: 'module',
          globals: { window: 'readonly' },
        },
        collectFixes: false,
        suggestionsMode: 'off',
      },
      prepared,
    );

    // Attach `defaultOptions` to the shared prototype AFTER File 1 ran.
    sharedMetaProto.defaultOptions = [{ mode: 'inherited' }];

    const res2 = lintFileWithContext(
      {
        filePath: 'file2.ts',
        frame,
        settings: { react: { version: '19.1.0' } },
        languageOptions: {
          ecmaVersion: 2024,
          sourceType: 'module',
          globals: { window: 'readonly' },
        },
        collectFixes: false,
        suggestionsMode: 'off',
      },
      prepared,
    );

    expect(res1.ruleErrors).toBeUndefined();
    expect(res2.ruleErrors).toBeUndefined();
    expect(res1.diagnostics.map((d) => d.message)).toEqual(['first|first']);
    expect(res2.diagnostics.map((d) => d.message)).toEqual(['second|second']);
    expect(observations).toEqual([
      {
        file: 'file1.ts',
        sortedAllow: ['a', 'z'],
        mode: 'auto',
        strict: true,
        presetHit: true,
        inheritedMode: 'empty',
        reactVersion: '19.1.0',
        globalWin: 'readonly',
      },
      {
        file: 'file2.ts',
        sortedAllow: ['a', 'z'],
        mode: 'auto',
        strict: true,
        presetHit: true,
        inheritedMode: 'inherited',
        reactVersion: '19.1.0',
        globalWin: 'readonly',
      },
    ]);
  });

  test('cancelled and unresolved files skip unused public input accessors', () => {
    const plugins = { plugins: [], rules: new Map() };
    const empty = {
      filePath: 'empty.js',
      rules: {},
      collectFixes: false,
      suggestionsMode: 'off' as const,
    };
    const cancelled = lintFile(
      {
        ...empty,
        cancelFlag: Int32Array.of(1),
        get frame(): never {
          throw Error('frame accessed');
        },
        get languageOptions(): never {
          throw Error('options accessed');
        },
      },
      plugins,
    );
    expect(cancelled.cancelled).toBe(true);
    expect(cancelled.parseError).toBeUndefined();
    const failed = lintFile(
      {
        ...empty,
        frame: makeMinimalProgramFrame(Buffer.alloc(0), 0),
        get cancelFlag(): never {
          throw Error('flag unavailable');
        },
      },
      plugins,
    );
    expect(failed.parseError).toBe('frame: flag unavailable');
    const missing = lintFile(
      {
        ...empty,
        frame: makeMinimalProgramFrame(Buffer.alloc(0), 0),
        rules: { 'probe/absent': { options: [] } },
        get settings(): never {
          throw Error('settings accessed');
        },
        get cwd(): never {
          throw Error('cwd accessed');
        },
      },
      plugins,
    );
    expect(missing.ruleErrors?.[0].rule).toBe('probe/absent');
  });

  test('scope selection uses the filename after public scope getters run', () => {
    let filename = 'virtual.js';
    const seen: unknown[] = [];
    const probe = {
      create(ctx: {
        filename: string;
        sourceCode: {
          scopeManager: {
            globalScope: { set: Map<string, { isTypeVariable?: boolean }> };
          };
        };
      }) {
        // Only the TypeScript scope manager models the type side of Array.
        const array = ctx.sourceCode.scopeManager.globalScope.set.get('Array');
        seen.push(ctx.filename, array?.isTypeVariable);
        return {};
      },
    };
    const result = lintFile(
      {
        get filePath() {
          return filename;
        },
        get scope() {
          filename = 'normalized.ts';
          return undefined;
        },
        frame: makeMinimalProgramFrame(Buffer.alloc(0), 0),
        rules: { 'probe/check': { options: [] } },
        collectFixes: false,
        suggestionsMode: 'off',
      },
      { plugins: [], rules: new Map([['probe/check', probe]]) },
    );
    expect(result.parseError).toBeUndefined();
    expect(result.ruleErrors).toBeUndefined();
    expect(seen).toEqual(['normalized.ts', true]);
  });

  test('omitted settings and language options are private to a rule', () => {
    const seen: unknown[] = [];
    const probe = {
      create(ctx: {
        settings: Record<string, unknown>;
        languageOptions: Record<string, unknown>;
      }) {
        seen.push(ctx.settings.flag, ctx.languageOptions.sourceType);
        ctx.settings.flag = true;
        ctx.languageOptions.sourceType = 'commonjs';
        return {};
      },
    };
    const files = {
      filePath: 'defaults.js',
      frame: makeMinimalProgramFrame(Buffer.alloc(0), 0),
      rules: {
        'probe/first': { options: [] },
        'probe/second': { options: [] },
      },
      collectFixes: false,
      suggestionsMode: 'off' as const,
    };
    const plugins = {
      plugins: [],
      rules: new Map([
        ['probe/first', probe],
        ['probe/second', probe],
      ]),
    };
    lintFile(files, plugins);
    lintFile({ ...files, settings: {}, languageOptions: {} }, plugins);
    expect(seen).toEqual([
      undefined,
      undefined,
      undefined,
      undefined,
      undefined,
      undefined,
      true,
      'commonjs',
    ]);
  });

  test('lazy scope uses the file globals selected before rule creation', () => {
    for (const early of [true, false]) {
      let reads = 0;
      const globals = {
        get First() {
          Object.defineProperty(this, 'Hidden', { enumerable: false });
          return 'readonly' as const;
        },
        Hidden: 'readonly' as const,
        Existing: 'readonly' as const,
      };
      const languageOptions = {
        sourceType: 'script' as const,
        get globals() {
          reads++;
          return globals;
        },
      };
      const probe = {
        create(ctx: {
          languageOptions: object;
          sourceCode: {
            ast: object;
            getScope(n: object): { set: Map<string, unknown> };
          };
          report(d: { node: object; message: string }): void;
        }) {
          if (early) ctx.sourceCode.getScope(ctx.sourceCode.ast);
          Object.defineProperty(ctx.languageOptions, 'globals', {
            value: { Injected: 'readonly' },
          });
          return {
            Program(node: object) {
              const { set } = ctx.sourceCode.getScope(node);
              ctx.report({
                node,
                message: ['Existing', 'Injected', 'Hidden']
                  .filter((name) => set.has(name))
                  .join(),
              });
            },
          };
        },
      };
      const out = lintFile(
        {
          filePath: 'globals.js',
          frame: makeMinimalProgramFrame(Buffer.alloc(0), 0),
          languageOptions,
          rules: { 'test/check': { options: [] } },
          collectFixes: false,
          suggestionsMode: 'off',
        },
        { plugins: [], rules: new Map([['test/check', probe]]) },
      );
      expect(reads).toBe(1);
      expect(out.diagnostics.map((d) => d.message)).toEqual(['Existing']);
    }
  });

  test('in-process lintFile does not cache frozen globals objects with accessor getters', () => {
    let reviewGlobalMode: 'readonly' | 'off' = 'readonly';
    const dynamicFrozenGlobals = Object.freeze({
      get ReviewGlobal() {
        return reviewGlobalMode;
      },
    });

    const probeGlobalsRule = {
      create(ctx: {
        sourceCode: {
          getScope: (node: unknown) => {
            set: Map<string, unknown>;
          };
        };
        report: (d: { node: unknown; message: string }) => void;
      }) {
        return {
          Program(node: unknown) {
            const globalScope = ctx.sourceCode.getScope(node);
            ctx.report({
              node,
              message: String(globalScope.set.has('ReviewGlobal')),
            });
          },
        };
      },
    };

    const loadedPlugins = {
      plugins: [],
      rules: new Map<string, unknown>([['test/globals', probeGlobalsRule]]),
    };

    const src = 'const x = 1;';
    const frame = makeMinimalProgramFrame(Buffer.from(src, 'utf8'), src.length);

    const first = lintFile(
      {
        filePath: 'first.js',
        frame,
        languageOptions: {
          ecmaVersion: 2024,
          sourceType: 'module',
          globals: dynamicFrozenGlobals,
        },
        rules: { 'test/globals': { options: [] } },
        collectFixes: false,
        suggestionsMode: 'off',
      },
      loadedPlugins,
    );
    reviewGlobalMode = 'off';
    const second = lintFile(
      {
        filePath: 'second.js',
        frame,
        languageOptions: {
          ecmaVersion: 2024,
          sourceType: 'module',
          globals: dynamicFrozenGlobals,
        },
        rules: { 'test/globals': { options: [] } },
        collectFixes: false,
        suggestionsMode: 'off',
      },
      loadedPlugins,
    );

    expect(first.diagnostics.map((d) => d.message)).toEqual(['true']);
    expect(second.diagnostics.map((d) => d.message)).toEqual(['false']);
  });

  test('markInternedGlobals caches pre-merged globals by (ecmaVersion, commonjs, ref) while isolating inlineGlobals', () => {
    const interned: Record<string, 'readonly' | 'writable' | 'off'> = {
      InternedOne: 'readonly',
      InternedWrite: 'writable',
      Array: 'off',
    };
    markInternedGlobals(interned);

    const src = 'const x = 1;';
    const decoded = decodeFrame(
      makeMinimalProgramFrame(Buffer.from(src, 'utf8'), src.length),
    );
    const run = (
      ecmaVersion: number,
      sourceType: 'module' | 'commonjs',
      inlineGlobals?: Record<
        string,
        { value: 'readonly' | 'writable' | 'off' }
      >,
    ) => {
      const sm = makeScopeManagerFactory(decoded.ast, {
        filePath: sourceType === 'commonjs' ? 'a.cjs' : 'a.mjs',
        sourceType,
        ecmaVersion,
        useTsScope: false,
      })() as { globalScope: { set: Map<string, { writeable?: boolean }> } };
      applyDeclaredGlobals(sm, {
        ecmaVersion,
        sourceType,
        globals: interned,
        inlineGlobals,
      });
      return sm.globalScope.set;
    };

    const s1 = run(2024, 'module');
    const s2 = run(2024, 'module');
    expect(s1.has('InternedOne')).toBe(true);
    expect(s1.get('InternedWrite')?.writeable).toBe(true);
    expect(s1.has('Array')).toBe(false);
    expect(s1.has('require')).toBe(false);
    expect(s2.has('InternedOne')).toBe(true);

    // Distinct edition / sourceType gets its own cached entry.
    const cjs = run(2024, 'commonjs');
    expect(cjs.has('require')).toBe(true);
    expect(cjs.has('InternedOne')).toBe(true);
    const es5 = run(5, 'module');
    expect(es5.has('Promise')).toBe(false);
    expect(es5.has('InternedOne')).toBe(true);

    // Per-file inlineGlobals never mutates the cached config table.
    const withInline = run(2024, 'module', {
      InlineOnly: { value: 'readonly' },
      InternedOne: { value: 'off' },
    });
    expect(withInline.has('InlineOnly')).toBe(true);
    expect(withInline.has('InternedOne')).toBe(false);

    const afterInline = run(2024, 'module');
    expect(afterInline.has('InlineOnly')).toBe(false);
    expect(afterInline.has('InternedOne')).toBe(true);
  });

  test('PreparedRuleSlot isolates plain-JSON options across files and rejects non-plain/deep/cyclic values', () => {
    const plainRule = {
      meta: {
        defaultOptions: [{ checkNaN: true }],
        schema: [
          {
            type: 'object',
            properties: {
              checkNaN: { type: 'boolean', default: false },
              allow: {
                type: 'array',
                default: ['a', 'b'],
              },
            },
          },
        ],
      },
      create(ctx: {
        options: Array<{ checkNaN: boolean; allow: string[]; extra?: boolean }>;
        report: (d: {
          loc: { line: number; column: number };
          message: string;
        }) => void;
      }) {
        const opt = ctx.options[0];
        const snapshot = `${opt.checkNaN}|${opt.allow.join(',')}|${String(opt.extra)}`;
        // Mutating file-local options must not affect subsequent files.
        opt.allow.push('mutated');
        opt.checkNaN = false;
        ctx.report({ loc: { line: 1, column: 0 }, message: snapshot });
        return {};
      },
    };

    const prepared = prepareLintContext(
      {
        cwd: '/workspace',
        rules: {
          'test/plain': { options: [{ extra: true }] },
        },
      },
      { plugins: [], rules: new Map([['test/plain', plainRule]]) },
    );
    const slot0 = prepared.ruleSlots[0];
    expect(slot0.kind).toBe('resolved');
    if (slot0.kind === 'resolved') {
      expect(slot0.plainUserOptions).toBe(true);
    }

    const frame = makeMinimalProgramFrame(
      Buffer.from('const x = 1;', 'utf8'),
      12,
    );
    const r1 = lintFileWithContext(
      { filePath: 'a.js', frame, collectFixes: false, suggestionsMode: 'off' },
      prepared,
    );
    const r2 = lintFileWithContext(
      { filePath: 'b.js', frame, collectFixes: false, suggestionsMode: 'off' },
      prepared,
    );
    expect(r1.diagnostics[0].message).toBe('true|a,b|true');
    expect(r2.diagnostics[0].message).toBe('true|a,b|true');

    // Non-plain / proxy / getter / RegExp / function / cycle / deep (>32) rejection.
    expect(isPlainJson({ a: [1, 'x', true, null] })).toBe(true);
    expect(isPlainJson({ re: /abc/ })).toBe(false);
    expect(isPlainJson({ fn: () => {} })).toBe(false);
    expect(isPlainJson(new Proxy({}, {}))).toBe(false);
    const getterObj = {};
    Object.defineProperty(getterObj, 'x', { get: () => 1, enumerable: true });
    expect(isPlainJson(getterObj)).toBe(false);
    const cyclic: Record<string, unknown> = {};
    cyclic.self = cyclic;
    expect(isPlainJson(cyclic)).toBe(false);
    let deep: Record<string, unknown> = {};
    for (let i = 0; i < 40; i++) deep = { child: deep };
    expect(isPlainJson(deep)).toBe(false);

    const nullProto = Object.assign(Object.create(null), { k: [1, 2] });
    const clonedNullProto = clonePlainJson(nullProto);
    expect(Object.getPrototypeOf(clonedNullProto)).toBeNull();
    expect(clonedNullProto.k).toEqual([1, 2]);
    expect(clonedNullProto.k).not.toBe(nullProto.k);

    const clonedRegex = clonePlainJsonOrStructured({ re: /foo/i });
    expect(clonedRegex.re).toBeInstanceOf(RegExp);
    expect(clonedRegex.re.source).toBe('foo');
    expect(clonedRegex.re.flags).toBe('i');
  });

  test('clonePlainGlobals produces plain structuredClone-able per-file objects while protecting scope-factory cache', () => {
    const sharedBacking: Record<string, 'readonly' | 'writable' | 'off'> = {
      SharedBase: 'readonly',
      Removable: 'writable',
    };
    markInternedGlobals(sharedBacking);

    const src = 'const x = 1;';
    const decoded = decodeFrame(
      makeMinimalProgramFrame(Buffer.from(src, 'utf8'), src.length),
    );
    const getScopeNames = (globals: Record<string, unknown>) => {
      const sm = makeScopeManagerFactory(decoded.ast, {
        filePath: 'a.js',
        sourceType: 'module',
        ecmaVersion: 2024,
        useTsScope: false,
      })() as { globalScope: { set: Map<string, { writeable?: boolean }> } };
      applyDeclaredGlobals(sm, {
        ecmaVersion: 2024,
        sourceType: 'module',
        globals: globals as Record<string, 'readonly' | 'writable' | 'off'>,
      });
      return sm.globalScope.set;
    };

    // Unmodified plain copy is never a Proxy, supports structuredClone, and warms cache.
    const copy0 = clonePlainGlobals(sharedBacking);
    expect(types.isProxy(copy0)).toBe(false);
    expect(structuredClone(copy0)).toEqual(sharedBacking);
    expect(copy0.SharedBase).toBe('readonly');
    expect(Object.keys(copy0)).toEqual(['SharedBase', 'Removable']);
    expect(getScopeNames(copy0).has('SharedBase')).toBe(true);
    expect(getScopeNames(copy0).has('fromFirst')).toBe(false);

    // Preserves null prototype and own __proto__ property cleanly.
    const nullBacking = Object.create(null) as Record<
      string,
      'readonly' | 'writable' | 'off'
    >;
    nullBacking.CustomNull = 'readonly';
    const nullCopy = clonePlainGlobals(nullBacking);
    expect(Object.getPrototypeOf(nullCopy)).toBeNull();
    expect(nullCopy.CustomNull).toBe('readonly');
    expect(types.isProxy(nullCopy)).toBe(false);

    const protoBacking = JSON.parse(
      '{"__proto__":"readonly","Ok":"writable"}',
    ) as Record<string, 'readonly' | 'writable' | 'off'>;
    const protoCopy = clonePlainGlobals(protoBacking);
    expect(Object.hasOwn(protoCopy, '__proto__')).toBe(true);
    expect(Object.getOwnPropertyDescriptor(protoCopy, '__proto__')?.value).toBe(
      'readonly',
    );
    expect(protoCopy.Ok).toBe('writable');

    // File 1 mutates its plain copy via set, defineProperty, deleteProperty, and freeze.
    const copy1 = clonePlainGlobals(sharedBacking);
    copy1.fromFirst = 'readonly';
    Object.defineProperty(copy1, 'DefinedOnlyHere', {
      value: 'writable',
      enumerable: true,
      configurable: false,
      writable: false,
    });
    delete copy1.Removable;
    expect(copy1.fromFirst).toBe('readonly');
    expect('Removable' in copy1).toBe(false);
    expect(() => Object.freeze(copy1)).not.toThrow();
    expect(Object.isFrozen(copy1)).toBe(true);

    // File 1's scope falls through to the uncached loop and observes mutations.
    const s1 = getScopeNames(copy1);
    expect(s1.has('fromFirst')).toBe(true);
    expect(s1.get('DefinedOnlyHere')?.writeable).toBe(true);
    expect(s1.has('Removable')).toBe(false);

    // Backing object and File 2's copy + scope stay completely untouched.
    expect('fromFirst' in sharedBacking).toBe(false);
    expect(Object.isFrozen(sharedBacking)).toBe(false);
    const copy2 = clonePlainGlobals(sharedBacking);
    expect('fromFirst' in copy2).toBe(false);
    expect(copy2.Removable).toBe('writable');
    const s2 = getScopeNames(copy2);
    expect(s2.has('fromFirst')).toBe(false);
    expect(s2.has('DefinedOnlyHere')).toBe(false);
    expect(s2.has('Removable')).toBe(true);

    // Same-length value mutation (in-place override) also bypasses cache.
    const copy3 = clonePlainGlobals(sharedBacking);
    copy3.SharedBase = 'writable';
    const s3 = getScopeNames(copy3);
    expect(s3.get('SharedBase')?.writeable).toBe(true);
  });

  test('clonePlainJson and clonePlainJsonOrStructured preserve own __proto__ in options and settings', () => {
    const protoPayload = JSON.parse('{"__proto__":{"extra":"data"}}') as Record<
      string,
      unknown
    >;
    expect(Object.hasOwn(protoPayload, '__proto__')).toBe(true);

    const clonedFast = clonePlainJson(protoPayload);
    expect(Object.hasOwn(clonedFast, '__proto__')).toBe(true);
    expect(clonedFast.extra).toBeUndefined();
    expect(
      (
        Object.getOwnPropertyDescriptor(clonedFast, '__proto__')?.value as {
          extra: string;
        }
      ).extra,
    ).toBe('data');

    const clonedOrStructured = clonePlainJsonOrStructured(protoPayload);
    expect(Object.hasOwn(clonedOrStructured, '__proto__')).toBe(true);
    expect(clonedOrStructured.extra).toBeUndefined();

    // End-to-end through rule options + settings in lintFileWithContext.
    const protoRule = Object.freeze({
      meta: Object.freeze({ schema: Object.freeze([]) }),
      create(ctx: {
        options: Record<string, unknown>[];
        settings: Record<string, unknown>;
        report: (d: {
          loc: { line: number; column: number };
          message: string;
        }) => void;
      }) {
        const opt = ctx.options[0];
        const s = ctx.settings;
        ctx.report({
          loc: { line: 1, column: 0 },
          message: [
            Object.hasOwn(opt, '__proto__'),
            opt.extra === undefined,
            Object.hasOwn(s, '__proto__'),
            s.extra === undefined,
          ].join(','),
        });
        return {};
      },
    });
    const prepared = prepareLintContext(
      {
        cwd: '/workspace',
        rules: { 'test/proto': { options: [protoPayload] } },
      },
      { plugins: [], rules: new Map([['test/proto', protoRule]]) },
    );
    const frame = makeMinimalProgramFrame(
      Buffer.from('const x = 1;', 'utf8'),
      12,
    );
    const res = lintFileWithContext(
      {
        filePath: 'a.js',
        frame,
        settings: clonePlainJsonOrStructured(protoPayload),
        collectFixes: false,
        suggestionsMode: 'off',
      },
      prepared,
    );
    expect(res.diagnostics[0]?.message).toBe('true,true,true,true');
  });

  test('preserves shared/repeated object references inside meta.defaultOptions via structuredClone fallback', () => {
    const shared = { value: 123 };
    const rule = Object.freeze({
      meta: Object.freeze({
        defaultOptions: [{ left: shared, right: shared }],
      }),
      create(ctx: {
        options: Array<{ left: { value: number }; right: { value: number } }>;
        report: (d: {
          loc: { line: number; column: number };
          message: string;
        }) => void;
      }) {
        const opt = ctx.options[0];
        const sameRef = opt.left === opt.right;
        const distinctFromOriginal = opt.left !== shared;
        const initialValue = opt.left.value;
        // Mutating through left must reflect in right on the same file,
        // without leaking to the next file.
        opt.left.value = 999;
        const mutatedReflected = opt.right.value === 999;
        ctx.report({
          loc: { line: 1, column: 0 },
          message: `${sameRef}|${distinctFromOriginal}|${initialValue}|${mutatedReflected}`,
        });
        return {};
      },
    });

    expect(isPlainJson({ left: shared, right: shared })).toBe(false);

    const prepared = prepareLintContext(
      { cwd: '/workspace', rules: { 'test/shared-default': { options: [] } } },
      { plugins: [], rules: new Map([['test/shared-default', rule]]) },
    );
    const frame = makeMinimalProgramFrame(
      Buffer.from('const x = 1;', 'utf8'),
      12,
    );
    const r1 = lintFileWithContext(
      { filePath: 'a.js', frame, collectFixes: false, suggestionsMode: 'off' },
      prepared,
    );
    const r2 = lintFileWithContext(
      { filePath: 'b.js', frame, collectFixes: false, suggestionsMode: 'off' },
      prepared,
    );
    expect(r1.diagnostics[0]?.message).toBe('true|true|123|true');
    expect(r2.diagnostics[0]?.message).toBe('true|true|123|true');

    // Disjoint mutable slot stays isolated across files even when an unrelated
    // second slot is frozen (and the frozen slot preserves WeakMap identity).
    const parent: Record<string, unknown> = {};
    const frozenSecond = Object.freeze({ name: 'strict' });
    const frozenWm = new WeakMap<object, string>([[frozenSecond, 'hit']]);
    const mixedRule = {
      meta: {
        defaultOptions: [parent, frozenSecond],
        schema: [
          {
            type: 'object',
            properties: { tags: { type: 'array', default: [] } },
          },
          { type: 'object', properties: {} },
        ],
      },
      create(ctx: {
        options: [{ tags: string[] }, object];
        report: (d: {
          loc: { line: number; column: number };
          message: string;
        }) => void;
      }) {
        const [opts, second] = ctx.options;
        const initLen = opts.tags.length;
        const leakedToParent = opts.tags === parent.tags;
        opts.tags.push('file');
        ctx.report({
          loc: { line: 1, column: 0 },
          message: `${initLen}|${leakedToParent}|${frozenWm.get(second)}`,
        });
        return {};
      },
    };
    const mixedPrepared = prepareLintContext(
      { cwd: '/workspace', rules: { 'test/mixed-default': { options: [] } } },
      { plugins: [], rules: new Map([['test/mixed-default', mixedRule]]) },
    );
    const m1 = lintFileWithContext(
      { filePath: 'a.js', frame, collectFixes: false, suggestionsMode: 'off' },
      mixedPrepared,
    );
    const m2 = lintFileWithContext(
      { filePath: 'b.js', frame, collectFixes: false, suggestionsMode: 'off' },
      mixedPrepared,
    );
    expect(m1.diagnostics[0]?.message).toBe('0|false|hit');
    expect(m2.diagnostics[0]?.message).toBe('0|false|hit');
    expect(parent).toEqual({});

    // Schema default snapshots are scoped per rule and captured on first validation
    // even when file A passes empty options (matching ESLint Config._getRuleValidator).
    let dynamicMode = 'strict';
    const sharedField = {
      type: 'object',
      default: {
        toJSON() {
          return { mode: dynamicMode };
        },
      },
    };
    const sharedSchema = [
      { type: 'object', properties: { preset: sharedField } },
    ];
    const makeModeRule = () => {
      const seenPresets: unknown[] = [];
      const rule = {
        meta: { schema: sharedSchema },
        create(ctx: {
          options: Array<{ preset?: { mode: string } }>;
          report: (d: {
            loc: { line: number; column: number };
            message: string;
          }) => void;
        }) {
          const preset = ctx.options[0]?.preset;
          seenPresets.push(preset);
          ctx.report({
            loc: { line: 1, column: 0 },
            message: preset ? preset.mode : 'empty',
          });
          return {};
        },
      };
      return { rule, seenPresets };
    };

    const ruleA = makeModeRule();
    const ruleB = makeModeRule();
    const ruleEmptyFirst = makeModeRule();
    const prepA = prepareLintContext(
      { cwd: '/workspace', rules: { 'test/a': { options: [{}] } } },
      { plugins: [], rules: new Map([['test/a', ruleA.rule]]) },
    );
    const prepEmptyA = prepareLintContext(
      { cwd: '/workspace', rules: { 'test/e': { options: [] } } },
      { plugins: [], rules: new Map([['test/e', ruleEmptyFirst.rule]]) },
    );
    expect(
      lintFileWithContext(
        {
          filePath: 'a.js',
          frame,
          collectFixes: false,
          suggestionsMode: 'off',
        },
        prepA,
      ).diagnostics[0]?.message,
    ).toBe('strict');
    expect(
      lintFileWithContext(
        {
          filePath: 'a.js',
          frame,
          collectFixes: false,
          suggestionsMode: 'off',
        },
        prepEmptyA,
      ).diagnostics[0]?.message,
    ).toBe('empty');

    dynamicMode = 'loose';

    const prepB = prepareLintContext(
      { cwd: '/workspace', rules: { 'test/b': { options: [{}] } } },
      { plugins: [], rules: new Map([['test/b', ruleB.rule]]) },
    );
    const prepEmptyB = prepareLintContext(
      { cwd: '/workspace', rules: { 'test/e': { options: [{}] } } },
      { plugins: [], rules: new Map([['test/e', ruleEmptyFirst.rule]]) },
    );
    expect(
      lintFileWithContext(
        {
          filePath: 'b.js',
          frame,
          collectFixes: false,
          suggestionsMode: 'off',
        },
        prepA,
      ).diagnostics[0]?.message,
    ).toBe('strict');
    expect(ruleA.seenPresets[0]).not.toBe(ruleA.seenPresets[1]);
    expect(
      lintFileWithContext(
        {
          filePath: 'b.js',
          frame,
          collectFixes: false,
          suggestionsMode: 'off',
        },
        prepB,
      ).diagnostics[0]?.message,
    ).toBe('loose');
    expect(
      lintFileWithContext(
        {
          filePath: 'b.js',
          frame,
          collectFixes: false,
          suggestionsMode: 'off',
        },
        prepEmptyB,
      ).diagnostics[0]?.message,
    ).toBe('strict');

    // Nested schema property getter returning a fresh field object runs once at
    // rule compilation and does not change defaults or retain field objects across files.
    let nestedCurrent = 'strict';
    let nestedGetterCalls = 0;
    const nestedGetterRule = {
      meta: {
        schema: [
          {
            type: 'object',
            properties: {
              get mode() {
                nestedGetterCalls++;
                return { type: 'string', default: nestedCurrent };
              },
            },
          },
        ],
      },
      create(ctx: {
        options: Array<{ mode?: string }>;
        report: (d: {
          loc: { line: number; column: number };
          message: string;
        }) => void;
      }) {
        ctx.report({
          loc: { line: 1, column: 0 },
          message: String(ctx.options[0]?.mode),
        });
        return {};
      },
    };
    const prepNested = prepareLintContext(
      { cwd: '/workspace', rules: { 'test/nested-getter': { options: [{}] } } },
      {
        plugins: [],
        rules: new Map([['test/nested-getter', nestedGetterRule]]),
      },
    );
    const seenModes: Array<string | undefined> = [];
    for (const file of ['a.js', 'b.js', 'c.js', 'd.js']) {
      seenModes.push(
        lintFileWithContext(
          {
            filePath: file,
            frame,
            collectFixes: false,
            suggestionsMode: 'off',
          },
          prepNested,
        ).diagnostics[0]?.message,
      );
      nestedCurrent = 'loose';
    }
    expect(seenModes).toEqual(['strict', 'strict', 'strict', 'strict']);
    expect(nestedGetterCalls).toBe(1);

    // Schema compilation runs AFTER merging defaultOptions so a getter in
    // defaultOptions that mutates a schema field takes effect for the rule's lifetime.
    const mergeOrderField = { type: 'string', default: 'loose' };
    const mergeOrderRule = {
      meta: {
        schema: [{ type: 'object', properties: { mode: mergeOrderField } }],
        defaultOptions: [
          {
            get enabled() {
              mergeOrderField.default = 'strict';
              return true;
            },
          },
        ],
      },
      create(ctx: {
        options: Array<{ enabled?: boolean; mode?: string }>;
        report: (d: {
          loc: { line: number; column: number };
          message: string;
        }) => void;
      }) {
        ctx.report({
          loc: { line: 1, column: 0 },
          message: `${ctx.options[0]?.enabled}|${ctx.options[0]?.mode}`,
        });
        return {};
      },
    };
    const prepMergeOrder = prepareLintContext(
      { cwd: '/workspace', rules: { 'test/merge-order': { options: [{}] } } },
      { plugins: [], rules: new Map([['test/merge-order', mergeOrderRule]]) },
    );
    expect(
      lintFileWithContext(
        {
          filePath: 'a.js',
          frame,
          collectFixes: false,
          suggestionsMode: 'off',
        },
        prepMergeOrder,
      ).diagnostics[0]?.message,
    ).toBe('true|strict');
    expect(
      lintFileWithContext(
        {
          filePath: 'b.js',
          frame,
          collectFixes: false,
          suggestionsMode: 'off',
        },
        prepMergeOrder,
      ).diagnostics[0]?.message,
    ).toBe('true|strict');

    // Top-level `meta.schema` getter runs lazily AFTER merging defaultOptions
    // and only ONCE per rule across files (matching ESLint Config._getRuleValidator).
    const makeLazySchemaRule = () => {
      let lazyMode = 'loose';
      let schemaReads = 0;
      const order: string[] = [];
      const rule = {
        meta: {
          get schema() {
            schemaReads++;
            order.push('schema');
            return [
              {
                type: 'object',
                properties: {
                  mode: { type: 'string', default: lazyMode },
                },
              },
            ];
          },
          defaultOptions: [
            {
              get enabled() {
                order.push('enabled');
                lazyMode = 'strict';
                return true;
              },
            },
          ],
        },
        create(ctx: {
          options: Array<{ enabled?: boolean; mode?: string }>;
          report: (d: {
            loc: { line: number; column: number };
            message: string;
          }) => void;
        }) {
          ctx.report({
            loc: { line: 1, column: 0 },
            message: `${ctx.options[0]?.enabled}|${ctx.options[0]?.mode}`,
          });
          return {};
        },
      };
      return {
        rule,
        getSchemaReads: () => schemaReads,
        order,
      };
    };

    const lazyViaContext = makeLazySchemaRule();
    const prepLazySchema = prepareLintContext(
      { cwd: '/workspace', rules: { 'test/lazy-schema': { options: [{}] } } },
      {
        plugins: [],
        rules: new Map([['test/lazy-schema', lazyViaContext.rule]]),
      },
    );
    expect(
      lintFileWithContext(
        {
          filePath: 'a.js',
          frame,
          collectFixes: false,
          suggestionsMode: 'off',
        },
        prepLazySchema,
      ).diagnostics[0]?.message,
    ).toBe('true|strict');
    expect(
      lintFileWithContext(
        {
          filePath: 'b.js',
          frame,
          collectFixes: false,
          suggestionsMode: 'off',
        },
        prepLazySchema,
      ).diagnostics[0]?.message,
    ).toBe('true|strict');
    expect(lazyViaContext.getSchemaReads()).toBe(1);
    expect(lazyViaContext.order.slice(0, 2)).toEqual(['enabled', 'schema']);

    const lazyViaLintFile = makeLazySchemaRule();
    const lazyPlugin = {
      plugins: [],
      rules: new Map([['test/lazy-schema', lazyViaLintFile.rule]]),
    };
    const lazyRules = { 'test/lazy-schema': { options: [{}] } };
    expect(
      lintFile(
        {
          filePath: 'a.js',
          cwd: '/workspace',
          frame,
          rules: lazyRules,
          collectFixes: false,
          suggestionsMode: 'off',
        },
        lazyPlugin,
      ).diagnostics[0]?.message,
    ).toBe('true|strict');
    expect(
      lintFile(
        {
          filePath: 'b.js',
          cwd: '/workspace',
          frame,
          rules: lazyRules,
          collectFixes: false,
          suggestionsMode: 'off',
        },
        lazyPlugin,
      ).diagnostics[0]?.message,
    ).toBe('true|strict');
    expect(lazyViaLintFile.getSchemaReads()).toBe(1);
    expect(lazyViaLintFile.order.slice(0, 2)).toEqual(['enabled', 'schema']);
  });

  test('short-file cancellation inside Program listener discards diagnostics and fixes and sets cancelled: true', () => {
    const cancelFlag = new Int32Array(new SharedArrayBuffer(4));
    const rule = {
      meta: { fixable: 'code' },
      create(ctx: {
        report: (d: {
          loc: { line: number; column: number };
          message: string;
          fix: (f: {
            replaceTextRange: (r: [number, number], t: string) => unknown;
          }) => unknown;
        }) => void;
      }) {
        return {
          Program() {
            ctx.report({
              loc: { line: 1, column: 0 },
              message: 'should be discarded on cancel',
              fix: (fixer) => fixer.replaceTextRange([0, 5], 'let'),
            });
            Atomics.store(cancelFlag, 0, 1);
          },
        };
      },
    };
    const src = 'const v = 1;';
    const frame = makeMinimalProgramFrame(Buffer.from(src, 'utf8'), src.length);
    const res = lintFile(
      {
        filePath: 'short.js',
        frame,
        rules: { 'test/cancel-short': { options: [] } },
        collectFixes: true,
        suggestionsMode: 'off',
        cancelFlag,
      },
      { plugins: [], rules: new Map([['test/cancel-short', rule]]) },
    );
    expect(res.cancelled).toBe(true);
    expect(res.diagnostics).toEqual([]);
    expect(res.fixes).toEqual([]);
  });
});

function makeProgramFrameWithTokensAndComments(
  source: string,
  tokens: Array<{ type: number; start: number; end: number }>,
  comments: Array<{ kind: number; start: number; end: number }>,
): Uint8Array {
  const srcBytes = Buffer.from(source, 'utf8');
  const count = 1;
  const valueCount = 3;
  const listWords = 1;
  const align4 = (n: number) => Math.ceil(n / 4) * 4;
  const typesOff = 40;
  const startsOff = align4(typesOff + count * 2);
  const endsOff = startsOff + count * 4;
  const valueStartsOff = endsOff + count * 4;
  const valuesOff = valueStartsOff + count * 4;
  const listsOff = valuesOff + valueCount * 4;
  const tokenTypesOff = listsOff + listWords * 4;
  const tokenStartsOff = align4(tokenTypesOff + tokens.length);
  const tokenEndsOff = tokenStartsOff + tokens.length * 4;
  const commentsOff = tokenEndsOff + tokens.length * 4;
  const sourceOff = commentsOff + comments.length * 12;

  const raw = new Uint8Array(sourceOff + srcBytes.length);
  const view = new DataView(raw.buffer);
  view.setUint32(0, 2, true); // FLAG_STRICT_POST_ORDER
  view.setUint32(4, 1, true); // root = 1
  view.setUint32(8, count, true);
  view.setUint32(12, valueCount, true);
  view.setUint32(16, listWords, true);
  view.setUint32(32, tokens.length, true);
  view.setUint32(36, comments.length, true);
  view.setUint16(typesOff, 0, true); // Program
  view.setUint32(startsOff, 0, true);
  view.setUint32(endsOff, source.length, true);
  view.setUint32(valueStartsOff, 0, true);
  view.setUint32(valuesOff, (2 << 29) | 0, true); // body = []
  view.setUint32(valuesOff + 4, 7 << 29, true);
  view.setUint32(valuesOff + 8, 7 << 29, true);
  view.setUint32(listsOff, 0, true);
  for (let i = 0; i < tokens.length; i++) {
    raw[tokenTypesOff + i] = tokens[i].type;
    view.setUint32(tokenStartsOff + i * 4, tokens[i].start, true);
    view.setUint32(tokenEndsOff + i * 4, tokens[i].end, true);
  }
  for (let i = 0; i < comments.length; i++) {
    view.setUint32(commentsOff + i * 12, comments[i].kind, true);
    view.setUint32(commentsOff + i * 12 + 4, comments[i].start, true);
    view.setUint32(commentsOff + i * 12 + 8, comments[i].end, true);
  }
  raw.set(srcBytes, sourceOff);
  return raw;
}

describe('SHM scratch buffer, readBytesInto fallback, lazy token parity, and frame.nodes release', () => {
  test('native readBytesInto validates target types and invalid/revoked leases', () => {
    const binding = getNativeBinding();
    expect(typeof binding.readBytesInto).toBe('function');
    const bad: SharedBytes = { lease: 0xffff_ffff, offset: 0, length: 4 };
    expect(() => binding.readBytesInto!(bad, new Uint8Array(8))).toThrow(
      /invalid or expired shared bytes/,
    );
    expect(() => binding.readBytesInto!(bad, new Uint8Array(0))).toThrow(
      /invalid or expired shared bytes/,
    );
    expect(() =>
      binding.readBytesInto!(bad, new Int32Array(4) as unknown as Uint8Array),
    ).toThrow(/Uint8Array/);
    expect(() =>
      binding.readBytesInto!(bad, new Uint8Array(new SharedArrayBuffer(8))),
    ).toThrow(/ArrayBuffer/);
    expect(() =>
      binding.readBytesInto!(bad, null as unknown as Uint8Array),
    ).toThrow(/Uint8Array/);

    // Empty-lease registration (0-byte payload) succeeds through real N-API.
    const arena = new binding.MemoryArena();
    try {
      arena.configure({
        version: 1,
        slotCount: 1,
        slotSize: 4096,
        headerSize: 4096,
        publicationStride: 16,
      });
      const lease = arena.register([{ slot: 0, generation: 1, length: 0 }]);
      expect(
        binding.readBytesInto!(
          { lease, offset: 0, length: 0 },
          new Uint8Array(0),
        ),
      ).toBe(0);
      const sentinel = new Uint8Array([9, 8, 7, 6]);
      expect(
        binding.readBytesInto!(
          { lease, offset: 0, length: 0 },
          sentinel.subarray(1, 3),
        ),
      ).toBe(0);
      expect([...sentinel]).toEqual([9, 8, 7, 6]);
      expect(arena.release(lease)).toBe(true);
      expect(() =>
        binding.readBytesInto!(
          { lease, offset: 0, length: 0 },
          new Uint8Array(0),
        ),
      ).toThrow(/invalid or expired shared bytes/);
    } finally {
      arena.close();
    }
  });

  test('reuses scratch buffer across SharedBytes files, grows, avoids pinning giant buffers, and preserves lazy token/comment parity', async () => {
    v8.setFlagsFromString('--expose_gc');
    const triggerGC = vm.runInNewContext('gc') as () => void;

    const binding = getNativeBinding();
    const originalReadBytesInto = binding.readBytesInto;
    resetShmScratchForTests();

    const frame1 = makeProgramFrameWithTokensAndComments(
      '// alpha\nconst a = 1;',
      [
        { type: 1, start: 9, end: 14 },
        { type: 0, start: 15, end: 16 },
        { type: 4, start: 19, end: 20 },
      ],
      [{ kind: 0, start: 0, end: 8 }],
    );
    const frame2 = makeProgramFrameWithTokensAndComments(
      '/* beta */ let b = 2;',
      [
        { type: 1, start: 11, end: 14 },
        { type: 0, start: 15, end: 16 },
      ],
      [{ kind: 1, start: 0, end: 10 }],
    );
    const mediumText = `// medium\n${' '.repeat(90 * 1024)}`;
    const mediumFrame = makeProgramFrameWithTokensAndComments(
      mediumText,
      [],
      [{ kind: 0, start: 0, end: 9 }],
    );
    const giantText = `// giant\n${' '.repeat(2 * 1024 * 1024 + 8192)}`;
    const giantFrame = makeProgramFrameWithTokensAndComments(
      giantText,
      [],
      [{ kind: 0, start: 0, end: 8 }],
    );

    const payloads = new Map<number, Uint8Array>([
      [1, frame1],
      [2, frame2],
      [3, mediumFrame],
      [4, giantFrame],
    ]);

    const seenTargets: Array<{
      lease: number;
      target: Uint8Array;
      len: number;
    }> = [];
    let giantBufferRef: WeakRef<ArrayBuffer> | undefined;

    binding.readBytesInto = (bytes, target) => {
      const payload = payloads.get(bytes.lease);
      if (!payload) {
        throw new Error('invalid or expired shared bytes');
      }
      seenTargets.push({
        lease: bytes.lease,
        target,
        len: target.byteLength,
      });
      if (target.byteLength < payload.byteLength) {
        return -payload.byteLength;
      }
      if (bytes.lease === 4) {
        giantBufferRef = new WeakRef(target.buffer);
      }
      target.set(payload);
      return payload.byteLength;
    };

    const capturedSourceCodes: SourceCode[] = [];
    const captureRule = {
      create(ctx: { sourceCode: SourceCode }) {
        capturedSourceCodes.push(ctx.sourceCode);
        return {};
      },
    };
    const loadedPlugins = {
      plugins: [],
      rules: new Map<string, unknown>([['test/capture', captureRule]]),
    };

    const runShared = (lease: number, lengthHint: number) =>
      lintFile(
        {
          filePath: `f${lease}.js`,
          frame: { lease, offset: 0, length: lengthHint },
          rules: { 'test/capture': { options: [] } },
          collectFixes: false,
          suggestionsMode: 'off',
        },
        loadedPlugins,
      );

    try {
      // File 1 and File 2 fit inside initial 64 KiB scratch and reuse the exact same Uint8Array.
      expect(runShared(1, frame1.byteLength).parseError).toBeUndefined();
      expect(runShared(2, frame2.byteLength).parseError).toBeUndefined();
      expect(seenTargets).toHaveLength(2);
      expect(seenTargets[0].len).toBe(64 * 1024);
      expect(seenTargets[1].target).toBe(seenTargets[0].target);

      // File 3 (~90 KiB) grows the scratch to 128 KiB and subsequent small files reuse it.
      expect(runShared(3, mediumFrame.byteLength).parseError).toBeUndefined();
      expect(seenTargets).toHaveLength(3);
      expect(seenTargets[2].len).toBe(128 * 1024);
      expect(seenTargets[2].target).not.toBe(seenTargets[0].target);

      // File 4 (> 2 MiB giant file) probes with existing 128 KiB scratch (-required),
      // allocates a temporary exact-size buffer, and does NOT pin it in shmScratch.
      const runGiant = () => runShared(4, giantFrame.byteLength);
      expect(runGiant().parseError).toBeUndefined();
      expect(seenTargets).toHaveLength(5);
      expect(seenTargets[3].target).toBe(seenTargets[2].target); // probe
      expect(seenTargets[4].len).toBe(giantFrame.byteLength); // one-shot giant buffer

      // Next small file reuses the retained 128 KiB scratch (not the > 2 MiB buffer).
      expect(runShared(1, frame1.byteLength).parseError).toBeUndefined();
      expect(seenTargets).toHaveLength(6);
      expect(seenTargets[5].target).toBe(seenTargets[2].target);
      expect(seenTargets[5].len).toBe(128 * 1024);

      // Clear our test log's strong ref to the giant target so GC can collect it.
      seenTargets.length = 0;
      expect(giantBufferRef).toBeDefined();
      for (let i = 0; i < 5 && giantBufferRef!.deref() !== undefined; i++) {
        await new Promise<void>((resolve) => setImmediate(resolve));
        triggerGC();
      }
      expect(giantBufferRef!.deref()).toBeUndefined();

      // Invalid lease with huge length fails in probe without allocating 2 GiB.
      const badHuge = runShared(999, 0x7fff_ffff);
      expect(badHuge.parseError).toContain('invalid or expired shared bytes');

      // Now lazily query tokens and comments on captured SourceCodes AFTER
      // sequential files have overwritten the shared scratch buffer multiple times!
      const sc1 = capturedSourceCodes[0];
      const sc2 = capturedSourceCodes[1];
      const sc3 = capturedSourceCodes[2];
      const sc4 = capturedSourceCodes[3];
      expect(
        sc1.getTokens(sc1.ast).map((t) => [t.type, t.value, t.range]),
      ).toEqual([
        ['Keyword', 'const', [9, 14]],
        ['Identifier', 'a', [15, 16]],
        ['Numeric', '1', [19, 20]],
      ]);
      expect(
        sc1.getAllComments().map((c) => [c.type, c.value, c.range]),
      ).toEqual([['Line', ' alpha', [0, 8]]]);
      expect(
        sc2.getTokens(sc2.ast).map((t) => [t.type, t.value, t.range]),
      ).toEqual([
        ['Keyword', 'let', [11, 14]],
        ['Identifier', 'b', [15, 16]],
      ]);
      expect(
        sc2.getAllComments().map((c) => [c.type, c.value, c.range]),
      ).toEqual([['Block', ' beta ', [0, 10]]]);
      expect(sc3.getAllComments().map((c) => c.value)).toEqual([' medium']);
      expect(sc4.getAllComments().map((c) => c.value)).toEqual([' giant']);
    } finally {
      binding.readBytesInto = originalReadBytesInto;
      resetShmScratchForTests();
    }
  });

  test('falls back transparently to readBytes when readBytesInto is absent on NativeBinding', () => {
    const binding = getNativeBinding();
    const originalReadBytesInto = binding.readBytesInto;
    const originalReadBytes = binding.readBytes;
    resetShmScratchForTests();

    const frame = makeProgramFrameWithTokensAndComments(
      '// fallback\nconst z = 7;',
      [{ type: 1, start: 12, end: 17 }],
      [{ kind: 0, start: 0, end: 11 }],
    );
    let readBytesCalls = 0;

    try {
      binding.readBytesInto = undefined;
      binding.readBytes = (bytes) => {
        readBytesCalls++;
        expect(bytes).toEqual({
          lease: 77,
          offset: 0,
          length: frame.byteLength,
        });
        return Buffer.from(frame);
      };

      const seen: string[] = [];
      const rule = {
        create(ctx: { sourceCode: SourceCode }) {
          return {
            Program(node: unknown) {
              seen.push(
                `${ctx.sourceCode.getTokens(node as never)[0]?.value}|${ctx.sourceCode.getAllComments()[0]?.value}`,
              );
            },
          };
        },
      };
      const res = lintFile(
        {
          filePath: 'fallback.js',
          frame: { lease: 77, offset: 0, length: frame.byteLength },
          rules: { 'test/fb': { options: [] } },
          collectFixes: false,
          suggestionsMode: 'off',
        },
        { plugins: [], rules: new Map([['test/fb', rule]]) },
      );
      expect(res.parseError).toBeUndefined();
      expect(readBytesCalls).toBe(1);
      expect(seen).toEqual(['const| fallback']);
    } finally {
      binding.readBytesInto = originalReadBytesInto;
      binding.readBytes = originalReadBytes;
      resetShmScratchForTests();
    }
  });

  test('detaches lazy tokens and comments from Node.js Buffer inputs overwritten after lintFile', () => {
    const raw = makeProgramFrameWithTokensAndComments(
      '// node-buf\nconst k = 42;',
      [
        { type: 1, start: 12, end: 17 },
        { type: 0, start: 18, end: 19 },
        { type: 4, start: 22, end: 24 },
      ],
      [{ kind: 0, start: 0, end: 11 }],
    );
    const nodeBuf = Buffer.from(raw);
    let capturedSourceCode: SourceCode | undefined;
    const captureRule = {
      create(ctx: { sourceCode: SourceCode }) {
        capturedSourceCode = ctx.sourceCode;
        return {};
      },
    };
    const res = lintFile(
      {
        filePath: 'node-buf.js',
        frame: nodeBuf,
        rules: { 'test/capture': { options: [] } },
        collectFixes: false,
        suggestionsMode: 'off',
      },
      { plugins: [], rules: new Map([['test/capture', captureRule]]) },
    );
    expect(res.parseError).toBeUndefined();
    // Overwrite the caller-supplied Node.js Buffer BEFORE any lazy token/comment query.
    nodeBuf.fill(0);
    expect(capturedSourceCode).toBeDefined();
    expect(
      capturedSourceCode!
        .getTokens(capturedSourceCode!.ast)
        .map((t) => [t.type, t.value, t.range]),
    ).toEqual([
      ['Keyword', 'const', [12, 17]],
      ['Identifier', 'k', [18, 19]],
      ['Numeric', '42', [22, 24]],
    ]);
    expect(
      capturedSourceCode!
        .getAllComments()
        .map((c) => [c.type, c.value, c.range]),
    ).toEqual([['Line', ' node-buf', [0, 11]]]);
  });

  test('does not mutate frame.nodes once frame is exposed to a public parserServices callback', () => {
    const frame = makeProgramFrameWithTokensAndComments('const n = 1;', [], []);
    const loaded = { plugins: [], rules: new Map() };

    // A services callback that freezes `frame` must not cause TypeError during cleanup.
    let frozenFrame: ReturnType<typeof decodeFrame> | undefined;
    const resFrozen = lintFile(
      {
        filePath: 'frozen-services.ts',
        frame,
        rules: {},
        collectFixes: false,
        suggestionsMode: 'off',
      },
      loaded,
      (decoded) => {
        frozenFrame = Object.freeze(decoded);
        return {};
      },
    );
    expect(resFrozen.parseError).toBeUndefined();
    expect(frozenFrame?.nodes.length).toBe(2);
    expect(frozenFrame?.nodes[1]).toBe(frozenFrame?.ast);

    // If a services callback freezes `frame` and then throws, the original service
    // error must surface cleanly without being masked by a TypeError.
    const resFrozenThrow = lintFile(
      {
        filePath: 'frozen-throw.ts',
        frame,
        rules: {},
        collectFixes: false,
        suggestionsMode: 'off',
      },
      loaded,
      (decoded) => {
        Object.freeze(decoded);
        throw new Error('custom services failure');
      },
    );
    expect(resFrozenThrow.parseError).toBe(
      'parser services: custom services failure',
    );

    // Custom services referencing `decoded.nodes` (even without standard node map names)
    // must remain usable after lintFile completes.
    let customLookup: (() => unknown) | undefined;
    const resCustom = lintFile(
      {
        filePath: 'custom-services.ts',
        frame,
        rules: {},
        collectFixes: false,
        suggestionsMode: 'off',
      },
      loaded,
      (decoded) => {
        customLookup = () => decoded.nodes[1];
        return { lookupRoot: customLookup };
      },
    );
    expect(resCustom.parseError).toBeUndefined();
    expect(customLookup?.()).toMatchObject({ type: 'Program' });
  });

  test('releases frame.nodes for untouched lazy syntaxOnly and typed facades while keeping it live when materialized during visit', () => {
    const frame = makeProgramFrameWithTokensAndComments('const n = 1;', [], []);
    let observedFrame: ReturnType<typeof decodeFrame> | undefined;
    let nodesLengthDuringVisit = -1;

    // Untouched lazy facade (syntaxOnly or typed): parsed.nodes stays available
    // during visit, then is released cleanly in lintFileWithContext's finally block.
    const untouchedRule = {
      create() {
        return {
          Program() {
            nodesLengthDuringVisit = observedFrame?.nodes.length ?? -1;
          },
        };
      },
    };
    const untouchedRes = lintFile(
      {
        filePath: 'lazy-untouched.ts',
        frame,
        rules: { 'test/untouched': { options: [] } },
        collectFixes: false,
        suggestionsMode: 'off',
      },
      { plugins: [], rules: new Map([['test/untouched', untouchedRule]]) },
      (decoded) => {
        observedFrame = decoded;
        const facade = { program: null };
        registerLazyTypeServices(facade, { materialized: false });
        return facade;
      },
    );
    expect(untouchedRes.parseError).toBeUndefined();
    expect(nodesLengthDuringVisit).toBe(2);
    expect(observedFrame?.nodes.length).toBe(0);

    // Untouched typed facade (own `get program()` accessor): `lintFileWithContext`
    // must NOT invoke `.program` and MUST still release `parsed.nodes`.
    let typedProgramGetterCalls = 0;
    let observedTypedFrame: ReturnType<typeof decodeFrame> | undefined;
    const untouchedTypedRes = lintFile(
      {
        filePath: 'lazy-typed-untouched.ts',
        frame,
        typeServices: {
          session: 's-typed',
          binding: { generation: 1, sourceFileName: 'lazy-typed-untouched.ts' },
          syntaxOnly: false,
        },
        rules: { 'test/untouched': { options: [] } },
        collectFixes: false,
        suggestionsMode: 'off',
      },
      { plugins: [], rules: new Map([['test/untouched', untouchedRule]]) },
      (decoded) => {
        observedTypedFrame = decoded;
        const facade = {
          get program() {
            typedProgramGetterCalls++;
            return {};
          },
        };
        registerLazyTypeServices(facade, {
          get materialized() {
            return typedProgramGetterCalls > 0;
          },
        });
        return facade;
      },
    );
    expect(untouchedTypedRes.parseError).toBeUndefined();
    expect(typedProgramGetterCalls).toBe(0);
    expect(observedTypedFrame?.nodes.length).toBe(0);

    // Materialized lazy facade: when a rule touches the TS map during
    // visit, parsed.nodes remains live after lintFile until caller's close().
    let materialized = false;
    let observedFrame2: ReturnType<typeof decodeFrame> | undefined;
    let nodesLengthWhenTouched = -1;
    const touchedRule = {
      create(ctx: {
        sourceCode: {
          parserServices?: {
            esTreeNodeToTSNodeMap?: { get: (n: object) => unknown };
          };
        };
      }) {
        return {
          Program(node: object) {
            ctx.sourceCode.parserServices?.esTreeNodeToTSNodeMap?.get(node);
            nodesLengthWhenTouched = observedFrame2?.nodes.length ?? -1;
          },
        };
      },
    };
    const touchedRes = lintFile(
      {
        filePath: 'lazy-touched.ts',
        frame,
        rules: { 'test/touched': { options: [] } },
        collectFixes: false,
        suggestionsMode: 'off',
      },
      { plugins: [], rules: new Map([['test/touched', touchedRule]]) },
      (decoded) => {
        observedFrame2 = decoded;
        const facade = {
          program: null,
          esTreeNodeToTSNodeMap: {
            get: () => {
              materialized = true;
              return decoded.nodes[1];
            },
          },
        };
        registerLazyTypeServices(facade, {
          get materialized() {
            return materialized;
          },
        });
        return facade;
      },
    );
    expect(touchedRes.parseError).toBeUndefined();
    expect(materialized).toBe(true);
    expect(nodesLengthWhenTouched).toBe(2);
    expect(observedFrame2?.nodes.length).toBe(2);

    // FrameCancelled brand matches across distinct ESM/CJS chunk instances.
    const crossChunkErr = Object.assign(new Error('cancelled'), {
      [Symbol.for('rslint.FrameCancelled')]: true,
    });
    expect(crossChunkErr instanceof FrameCancelled).toBe(true);
    expect(new Error('plain') instanceof FrameCancelled).toBe(false);
  });

  test('built lint-worker lazily loads scope-manager, esquery, and type-service-worker chunks only on demand', () => {
    const pkgRoot = resolve(
      dirname(fileURLToPath(import.meta.url)),
      '../../..',
    );
    const workerEntry = resolve(pkgRoot, 'dist/eslint-plugin/lint-worker.js');
    const frameBytes = Array.from(
      makeProgramFrameWithTokensAndComments('const x = 1;', [], []),
    );
    const script = `
      import { Worker } from 'node:worker_threads';
      import { mkdtempSync, writeFileSync, rmSync } from 'node:fs';
      import { tmpdir } from 'node:os';
      import { join } from 'node:path';

      const workerEntry = process.argv[1];
      const frame = new Uint8Array(JSON.parse(process.argv[2]));
      const dir = mkdtempSync(join(tmpdir(), 'rslint-lazy-chunks-'));
      const cfgPath = join(dir, 'rslint.config.mjs');
      writeFileSync(cfgPath, \`
        import { createRequire } from 'node:module';
        import { basename } from 'node:path';
        const req = createRequire(import.meta.url);
        function loadedChunks() {
          return Object.keys(req.cache)
            .filter((k) => k.endsWith('.cjs') && k.includes('dist'))
            .map((k) => basename(k))
            .sort();
        }
        export default [{
          plugins: {
            probe: {
              rules: {
                'bare-syntax': {
                  create(ctx) {
                    const ps = ctx.sourceCode.parserServices;
                    const keys = ps ? Object.keys(ps) : [];
                    return {
                      Program() {
                        ctx.report({
                          node: ctx.sourceCode.ast,
                          message: JSON.stringify({
                            loaded: loadedChunks(),
                            keys,
                            esMapKeys: ps?.esTreeNodeToTSNodeMap ? Object.keys(ps.esTreeNodeToTSNodeMap) : [],
                            tsMapKeys: ps?.tsNodeToESTreeNodeMap ? Object.keys(ps.tsNodeToESTreeNodeMap) : [],
                            esMapPlainProto: ps?.esTreeNodeToTSNodeMap ? Object.getPrototypeOf(ps.esTreeNodeToTSNodeMap) === Object.prototype : false,
                            tsMapPlainProto: ps?.tsNodeToESTreeNodeMap ? Object.getPrototypeOf(ps.tsNodeToESTreeNodeMap) === Object.prototype : false,
                            programIsNull: ps?.program === null,
                            hasGet: typeof ps?.esTreeNodeToTSNodeMap?.get === 'function',
                            hasHas: typeof ps?.tsNodeToESTreeNodeMap?.has === 'function',
                            emitDecoratorMetadata: ps?.emitDecoratorMetadata,
                            experimentalDecorators: ps?.experimentalDecorators,
                            isolatedDeclarations: ps?.isolatedDeclarations,
                            parserOptionsIsObj: typeof ctx.languageOptions?.parserOptions === 'object' && ctx.languageOptions?.parserOptions !== null,
                          }),
                        });
                      },
                    };
                  },
                },
                'bare-typed': {
                  create(ctx) {
                    const ps = ctx.sourceCode.parserServices;
                    const keys = ps ? Object.keys(ps) : [];
                    const programDesc = ps ? Object.getOwnPropertyDescriptor(ps, 'program') : undefined;
                    return {
                      Program() {
                        ctx.report({
                          node: ctx.sourceCode.ast,
                          message: JSON.stringify({
                            loaded: loadedChunks(),
                            keys,
                            plainProto: ps ? Object.getPrototypeOf(ps) === Object.prototype : false,
                            programIsOwnGetter:
                              typeof programDesc?.get === 'function' &&
                              programDesc?.set === undefined &&
                              programDesc?.enumerable === true &&
                              programDesc?.configurable === true,
                            esMapKeys: ps?.esTreeNodeToTSNodeMap ? Object.keys(ps.esTreeNodeToTSNodeMap) : [],
                            tsMapKeys: ps?.tsNodeToESTreeNodeMap ? Object.keys(ps.tsNodeToESTreeNodeMap) : [],
                            esMapPlainProto: ps?.esTreeNodeToTSNodeMap ? Object.getPrototypeOf(ps.esTreeNodeToTSNodeMap) === Object.prototype : false,
                            tsMapPlainProto: ps?.tsNodeToESTreeNodeMap ? Object.getPrototypeOf(ps.tsNodeToESTreeNodeMap) === Object.prototype : false,
                            typedMethodsAreFns: [
                              'getContextualType',
                              'getResolvedSignature',
                              'getTypeAtLocation',
                              'getSymbolAtLocation',
                              'getTypeFromTypeNode',
                              'getTypeOfSymbolAtLocation',
                            ].every((m) => typeof ps?.[m] === 'function'),
                            emitDecoratorMetadata: ps?.emitDecoratorMetadata,
                            experimentalDecorators: ps?.experimentalDecorators,
                            isolatedDeclarations: ps?.isolatedDeclarations,
                            parserOptionsIsObj: typeof ctx.languageOptions?.parserOptions === 'object' && ctx.languageOptions?.parserOptions !== null,
                          }),
                        });
                      },
                    };
                  },
                },
                'uses-scope-and-esquery': {
                  create(ctx) {
                    return {
                      'Program[body.length=0]'(node) {
                        const scope = ctx.sourceCode.getScope(node);
                        ctx.report({
                          node,
                          message: JSON.stringify({
                            loaded: loadedChunks(),
                            scopeType: scope?.type ?? null,
                          }),
                        });
                      },
                    };
                  },
                },
                'uses-syntax-map': {
                  create(ctx) {
                    return {
                      Program(node) {
                        const { get: esGet, has: esHas } =
                          ctx.sourceCode.parserServices.esTreeNodeToTSNodeMap;
                        const { get: tsGet, has: tsHas } =
                          ctx.sourceCode.parserServices.tsNodeToESTreeNodeMap;
                        const errs = [];
                        for (const fn of [esGet, esHas, tsGet, tsHas]) {
                          try {
                            fn(node);
                          } catch (err) {
                            errs.push(err instanceof Error ? err.message : String(err));
                          }
                        }
                        ctx.report({
                          node,
                          message: JSON.stringify({
                            loaded: loadedChunks(),
                            mapErrs: errs,
                          }),
                        });
                      },
                    };
                  },
                },
                'uses-typed-service': {
                  create(ctx) {
                    return {
                      Program(node) {
                        const ps = ctx.sourceCode.parserServices;
                        const { getTypeAtLocation } = ps;
                        const prog = ps.program;
                        const loadedAfterProgram = loadedChunks();
                        let methodErr = null;
                        try {
                          getTypeAtLocation(node);
                        } catch (err) {
                          methodErr = err instanceof Error ? err.message : String(err);
                        }
                        ctx.report({
                          node,
                          message: JSON.stringify({
                            hasProgramChecker: typeof prog?.getTypeChecker === 'function',
                            loadedAfterProgram,
                            loaded: loadedChunks(),
                            methodErr,
                          }),
                        });
                      },
                    };
                  },
                },
              },
            },
          },
        }];
      \`);

      try {
        const w = new Worker(workerEntry, {
          execArgv: [],
          workerData: {
            configs: [{ configPath: cfgPath, configDirectory: dir }],
          },
        });
        const nextMsg = () => new Promise((resolve, reject) => {
          w.once('message', resolve);
          w.once('error', reject);
        });
        const ready = await nextMsg();
        if (ready.kind !== 'ready') throw new Error('worker not ready: ' + JSON.stringify(ready));

        // Task 1: syntaxOnly + bare selector + no getScope -> ZERO lazy CJS chunks loaded!
        w.postMessage({
          kind: 'task',
          taskId: 1,
          cancelSlot: -1,
          request: {
            filePath: join(dir, 'a.ts'),
            configKey: dir,
            frame,
            typeServices: {
              session: 's1',
              binding: { generation: 1, sourceFileName: join(dir, 'a.ts') },
              syntaxOnly: true,
              emitDecoratorMetadata: true,
              experimentalDecorators: false,
              isolatedDeclarations: true,
            },
            rules: { 'probe/bare-syntax': { options: [] } },
            collectFixes: false,
            suggestionsMode: 'off',
          },
        });
        const r1 = await nextMsg();
        const d1 = JSON.parse(r1.result.diagnostics[0].message);

        // Task 1b: typed (syntaxOnly: false) + bare selector + no parserServices access ->
        // STILL ZERO lazy CJS chunks loaded (type-service-worker.cjs stays cold)!
        w.postMessage({
          kind: 'task',
          taskId: 10,
          cancelSlot: -1,
          request: {
            filePath: join(dir, 'typed.ts'),
            configKey: dir,
            frame,
            typeServices: {
              session: 's-typed',
              binding: { generation: 1, sourceFileName: join(dir, 'typed.ts') },
              syntaxOnly: false,
              emitDecoratorMetadata: false,
              experimentalDecorators: true,
              isolatedDeclarations: false,
            },
            rules: { 'probe/bare-typed': { options: [] } },
            collectFixes: false,
            suggestionsMode: 'off',
          },
        });
        const r1b = await nextMsg();
        const d1b = JSON.parse(r1b.result.diagnostics[0].message);

        // Task 2: TS getScope + non-bare esquery selector -> loads ts-scope-manager.cjs & esquery.cjs on demand (still NOT type-service-worker.cjs or eslint-scope.cjs!).
        w.postMessage({
          kind: 'task',
          taskId: 2,
          cancelSlot: -1,
          request: {
            filePath: join(dir, 'a.ts'),
            configKey: dir,
            frame,
            typeServices: {
              session: 's1',
              binding: { generation: 1, sourceFileName: join(dir, 'a.ts') },
              syntaxOnly: true,
            },
            rules: { 'probe/uses-scope-and-esquery': { options: [] } },
            collectFixes: false,
            suggestionsMode: 'off',
          },
        });
        const r2 = await nextMsg();
        const d2 = JSON.parse(r2.result.diagnostics[0].message);

        // Task 3: JS getScope -> loads eslint-scope.cjs on demand.
        w.postMessage({
          kind: 'task',
          taskId: 3,
          cancelSlot: -1,
          request: {
            filePath: join(dir, 'a.js'),
            configKey: dir,
            frame,
            rules: { 'probe/uses-scope-and-esquery': { options: [] } },
            collectFixes: false,
            suggestionsMode: 'off',
          },
        });
        const r3 = await nextMsg();
        const d3 = JSON.parse(r3.result.diagnostics[0].message);

        // Task 4: touching esTreeNodeToTSNodeMap.get() lazily loads type-service-worker.cjs
        // synchronously on demand and opens the worker type-bridge.
        let bridgeOpened = false;
        const result4Promise = new Promise((resolve, reject) => {
          const onMsg = (msg) => {
            if (msg.kind === 'type-bridge') {
              bridgeOpened = true;
              const ctrl = new Int32Array(msg.control);
              msg.port.on('message', (reqEnv) => {
                msg.port.postMessage({
                  reqId: reqEnv.reqId,
                  error: { name: 'Error', message: 'probe-bridge-ack' },
                });
                Atomics.add(ctrl, 0, 1);
                Atomics.notify(ctrl, 0);
              });
              return;
            }
            if (msg.kind === 'result' && msg.taskId === 4) {
              w.off('message', onMsg);
              resolve(msg);
            }
          };
          w.on('message', onMsg);
          w.once('error', reject);
        });
        w.postMessage({
          kind: 'task',
          taskId: 4,
          cancelSlot: -1,
          request: {
            filePath: join(dir, 'a.ts'),
            configKey: dir,
            frame,
            typeServices: {
              session: 's1',
              binding: { generation: 1, sourceFileName: join(dir, 'a.ts') },
              syntaxOnly: true,
            },
            rules: { 'probe/uses-syntax-map': { options: [] } },
            collectFixes: false,
            suggestionsMode: 'off',
          },
        });
        const r4 = await result4Promise;
        const d4 = JSON.parse(r4.result.diagnostics[0].message);

        w.postMessage({ kind: 'shutdown' });
        await new Promise((resolve) => w.once('exit', resolve));

        // Fresh worker 2: verify typed (syntaxOnly: false) access to .program and
        // destructured getTypeAtLocation lazily loads type-service-worker.cjs on demand.
        const w2 = new Worker(workerEntry, {
          execArgv: [],
          workerData: {
            configs: [{ configPath: cfgPath, configDirectory: dir }],
          },
        });
        const ready2 = await new Promise((resolve, reject) => {
          w2.once('message', resolve);
          w2.once('error', reject);
        });
        if (ready2.kind !== 'ready') throw new Error('worker2 not ready: ' + JSON.stringify(ready2));

        let typedBridgeOpened = false;
        const result5Promise = new Promise((resolve, reject) => {
          const onMsg = (msg) => {
            if (msg.kind === 'type-bridge') {
              typedBridgeOpened = true;
              const ctrl = new Int32Array(msg.control);
              msg.port.on('message', (reqEnv) => {
                msg.port.postMessage({
                  reqId: reqEnv.reqId,
                  error: { name: 'Error', message: 'typed-bridge-ack' },
                });
                Atomics.add(ctrl, 0, 1);
                Atomics.notify(ctrl, 0);
              });
              return;
            }
            if (msg.kind === 'result' && msg.taskId === 5) {
              w2.off('message', onMsg);
              resolve(msg);
            }
          };
          w2.on('message', onMsg);
          w2.once('error', reject);
        });
        w2.postMessage({
          kind: 'task',
          taskId: 5,
          cancelSlot: -1,
          request: {
            filePath: join(dir, 'typed2.ts'),
            configKey: dir,
            frame,
            typeServices: {
              session: 's-typed-2',
              binding: { generation: 1, sourceFileName: join(dir, 'typed2.ts') },
              syntaxOnly: false,
            },
            rules: { 'probe/uses-typed-service': { options: [] } },
            collectFixes: false,
            suggestionsMode: 'off',
          },
        });
        const r5 = await result5Promise;
        const d5 = JSON.parse(r5.result.diagnostics[0].message);

        w2.postMessage({ kind: 'shutdown' });
        await new Promise((resolve) => w2.once('exit', resolve));

        process.stdout.write(JSON.stringify({ d1, d1b, d2, d3, d4, d5, bridgeOpened, typedBridgeOpened }));
      } finally {
        rmSync(dir, { recursive: true, force: true });
      }
    `;
    const stdout = execFileSync(
      process.execPath,
      [
        '--input-type=module',
        '-e',
        script,
        workerEntry,
        JSON.stringify(frameBytes),
      ],
      { cwd: pkgRoot, encoding: 'utf8' },
    );
    const { d1, d1b, d2, d3, d4, d5, bridgeOpened, typedBridgeOpened } =
      JSON.parse(stdout) as {
        d1: {
          loaded: string[];
          keys: string[];
          esMapKeys: string[];
          tsMapKeys: string[];
          esMapPlainProto: boolean;
          tsMapPlainProto: boolean;
          programIsNull: boolean;
          hasGet: boolean;
          hasHas: boolean;
          emitDecoratorMetadata: boolean;
          experimentalDecorators: boolean;
          isolatedDeclarations: boolean;
          parserOptionsIsObj: boolean;
        };
        d1b: {
          loaded: string[];
          keys: string[];
          plainProto: boolean;
          programIsOwnGetter: boolean;
          esMapKeys: string[];
          tsMapKeys: string[];
          esMapPlainProto: boolean;
          tsMapPlainProto: boolean;
          typedMethodsAreFns: boolean;
          emitDecoratorMetadata: boolean;
          experimentalDecorators: boolean;
          isolatedDeclarations: boolean;
          parserOptionsIsObj: boolean;
        };
        d2: { loaded: string[]; scopeType: string | null };
        d3: { loaded: string[]; scopeType: string | null };
        d4: { loaded: string[]; mapErrs: string[] };
        d5: {
          hasProgramChecker: boolean;
          loadedAfterProgram: string[];
          loaded: string[];
          methodErr: string | null;
        };
        bridgeOpened: boolean;
        typedBridgeOpened: boolean;
      };

    expect(d1.loaded).toEqual([]);
    expect(d1.keys).toEqual([
      'esTreeNodeToTSNodeMap',
      'tsNodeToESTreeNodeMap',
      'program',
      'emitDecoratorMetadata',
      'experimentalDecorators',
      'isolatedDeclarations',
    ]);
    expect(d1.esMapKeys).toEqual(['get', 'has']);
    expect(d1.tsMapKeys).toEqual(['get', 'has']);
    expect(d1.esMapPlainProto).toBe(true);
    expect(d1.tsMapPlainProto).toBe(true);
    expect(d1.programIsNull).toBe(true);
    expect(d1.hasGet).toBe(true);
    expect(d1.hasHas).toBe(true);
    expect(d1.emitDecoratorMetadata).toBe(true);
    expect(d1.experimentalDecorators).toBe(false);
    expect(d1.isolatedDeclarations).toBe(true);
    expect(d1.parserOptionsIsObj).toBe(true);

    expect(d1b.loaded).toEqual([]);
    expect(d1b.keys).toEqual(
      Object.keys({
        ...{ esTreeNodeToTSNodeMap: {}, tsNodeToESTreeNodeMap: {} },
        get program() {
          return null;
        },
        getContextualType: () => undefined,
        getResolvedSignature: () => undefined,
        getTypeAtLocation: () => undefined,
        getSymbolAtLocation: () => undefined,
        getTypeFromTypeNode: () => undefined,
        getTypeOfSymbolAtLocation: () => undefined,
        emitDecoratorMetadata: false,
        experimentalDecorators: false,
        isolatedDeclarations: false,
      }),
    );
    expect(d1b.plainProto).toBe(true);
    expect(d1b.programIsOwnGetter).toBe(true);
    expect(d1b.esMapKeys).toEqual(['get', 'has']);
    expect(d1b.tsMapKeys).toEqual(['get', 'has']);
    expect(d1b.esMapPlainProto).toBe(true);
    expect(d1b.tsMapPlainProto).toBe(true);
    expect(d1b.typedMethodsAreFns).toBe(true);
    expect(d1b.emitDecoratorMetadata).toBe(false);
    expect(d1b.experimentalDecorators).toBe(true);
    expect(d1b.isolatedDeclarations).toBe(false);
    expect(d1b.parserOptionsIsObj).toBe(true);

    expect(d2.scopeType).toBe('global');
    expect(d2.loaded).toEqual(['esquery.cjs', 'ts-scope-manager.cjs']);

    expect(d3.scopeType).toBe('global');
    expect(d3.loaded).toEqual([
      'eslint-scope.cjs',
      'esquery.cjs',
      'ts-scope-manager.cjs',
    ]);

    expect(bridgeOpened).toBe(true);
    expect(d4.mapErrs).toEqual([
      'probe-bridge-ack',
      'probe-bridge-ack',
      'probe-bridge-ack',
      'probe-bridge-ack',
    ]);
    expect(d4.loaded).toEqual([
      'eslint-scope.cjs',
      'esquery.cjs',
      'ts-scope-manager.cjs',
      'type-service-worker.cjs',
    ]);

    expect(typedBridgeOpened).toBe(true);
    expect(d5.hasProgramChecker).toBe(true);
    expect(d5.loadedAfterProgram).toEqual(['type-service-worker.cjs']);
    expect(d5.methodErr).toBe('typed-bridge-ack');
    expect(d5.loaded).toEqual(['type-service-worker.cjs']);
  });

  test('cached parserServices.program works on subsequent files before reading ctx.sourceCode.parserServices', () => {
    const pkgRoot = resolve(
      dirname(fileURLToPath(import.meta.url)),
      '../../..',
    );
    const workerEntry = resolve(pkgRoot, 'dist/eslint-plugin/lint-worker.js');
    const frameBytes = Array.from(
      makeProgramFrameWithTokensAndComments('const x = 1;', [], []),
    );
    const script = `
      import { Worker } from 'node:worker_threads';
      import { mkdtempSync, writeFileSync, rmSync } from 'node:fs';
      import { tmpdir } from 'node:os';
      import { join } from 'node:path';

      const workerEntry = process.argv[1];
      const frame = new Uint8Array(JSON.parse(process.argv[2]));
      const dir = mkdtempSync(join(tmpdir(), 'rslint-cached-program-'));
      const cfgPath = join(dir, 'rslint.config.mjs');
      writeFileSync(cfgPath, \`
        let savedProgram;
        export default [{
          plugins: {
            probe: {
              rules: {
                'cache-program': {
                  create(ctx) {
                    return {
                      Program(node) {
                        if (!savedProgram) {
                          // Save parserServices.program on file 1 without calling any method on it.
                          savedProgram = ctx.sourceCode.parserServices.program;
                          ctx.report({ node, message: JSON.stringify({ phase: 'file1', saved: savedProgram != null }) });
                          return;
                        }
                        // On file 2, call a method on the cached program BEFORE reading ctx.sourceCode.parserServices.
                        const dirBefore = savedProgram.getCurrentDirectory();
                        const sameProgram = savedProgram === ctx.sourceCode.parserServices.program;
                        const dirAfter = savedProgram.getCurrentDirectory();
                        ctx.report({
                          node,
                          message: JSON.stringify({
                            phase: 'file2',
                            dirBefore,
                            sameProgram,
                            dirAfter,
                          }),
                        });
                      },
                    };
                  },
                },
              },
            },
          },
        }];
      \`);

      try {
        const w = new Worker(workerEntry, {
          execArgv: [],
          workerData: {
            configs: [{ configPath: cfgPath, configDirectory: dir }],
          },
        });
        const pendingResolvers = new Map();
        w.on('message', (msg) => {
          if (msg.kind === 'type-bridge') {
            const ctrl = new Int32Array(msg.control);
            msg.port.on('message', (reqEnv) => {
              msg.port.postMessage({
                reqId: reqEnv.reqId,
                result: {
                  descriptor: {
                    generation: 1,
                    currentDirectory: '/workspace',
                    compilerOptions: {},
                    languageVersion: 99,
                    sources: [],
                  },
                },
              });
              Atomics.add(ctrl, 0, 1);
              Atomics.notify(ctrl, 0);
            });
            return;
          }
          if (msg.kind === 'ready') {
            pendingResolvers.get('ready')?.(msg);
            pendingResolvers.delete('ready');
            return;
          }
          if (msg.kind === 'result') {
            pendingResolvers.get(msg.taskId)?.(msg);
            pendingResolvers.delete(msg.taskId);
          }
        });
        const waitFor = (key) => new Promise((resolve, reject) => {
          pendingResolvers.set(key, resolve);
          w.once('error', reject);
        });

        await waitFor('ready');

        const p1 = waitFor(1);
        w.postMessage({
          kind: 'task',
          taskId: 1,
          cancelSlot: -1,
          request: {
            filePath: join(dir, 'a.ts'),
            configKey: dir,
            frame,
            typeServices: {
              session: 'proj-1',
              binding: { generation: 1, sourceFileName: join(dir, 'a.ts') },
              syntaxOnly: false,
            },
            rules: { 'probe/cache-program': { options: [] } },
            collectFixes: false,
            suggestionsMode: 'off',
          },
        });
        const r1 = await p1;

        const p2 = waitFor(2);
        w.postMessage({
          kind: 'task',
          taskId: 2,
          cancelSlot: -1,
          request: {
            filePath: join(dir, 'b.ts'),
            configKey: dir,
            frame,
            typeServices: {
              session: 'proj-1',
              binding: { generation: 1, sourceFileName: join(dir, 'b.ts') },
              syntaxOnly: false,
            },
            rules: { 'probe/cache-program': { options: [] } },
            collectFixes: false,
            suggestionsMode: 'off',
          },
        });
        const r2 = await p2;

        w.postMessage({ kind: 'shutdown' });
        await new Promise((resolve) => w.once('exit', resolve));
        process.stdout.write(JSON.stringify({ r1: r1.result, r2: r2.result }));
      } finally {
        rmSync(dir, { recursive: true, force: true });
      }
    `;
    const stdout = execFileSync(
      process.execPath,
      [
        '--input-type=module',
        '-e',
        script,
        workerEntry,
        JSON.stringify(frameBytes),
      ],
      { cwd: pkgRoot, encoding: 'utf8' },
    );
    const { r1, r2 } = JSON.parse(stdout) as {
      r1: {
        parseError?: string;
        ruleErrors?: unknown[];
        diagnostics: Array<{ message: string }>;
      };
      r2: {
        parseError?: string;
        ruleErrors?: unknown[];
        diagnostics: Array<{ message: string }>;
      };
    };

    expect(r1.parseError).toBeUndefined();
    expect(r1.ruleErrors).toBeUndefined();
    expect(JSON.parse(r1.diagnostics[0].message)).toEqual({
      phase: 'file1',
      saved: true,
    });

    expect(r2.parseError).toBeUndefined();
    expect(r2.ruleErrors).toBeUndefined();
    expect(JSON.parse(r2.diagnostics[0].message)).toEqual({
      phase: 'file2',
      dirBefore: '/workspace',
      sameProgram: true,
      dirAfter: '/workspace',
    });
  });

  test('cached parserServices keeps returning its resolved .program across subsequent files while closed node maps and typed methods throw', () => {
    const pkgRoot = resolve(
      dirname(fileURLToPath(import.meta.url)),
      '../../..',
    );
    const workerEntry = resolve(pkgRoot, 'dist/eslint-plugin/lint-worker.js');
    const frameBytes = Array.from(
      makeProgramFrameWithTokensAndComments('export const v = 1;', [], []),
    );
    const script = `
      import { Worker } from 'node:worker_threads';
      import { mkdtempSync, writeFileSync, rmSync } from 'node:fs';
      import { tmpdir } from 'node:os';
      import { join } from 'node:path';

      const workerEntry = process.argv[1];
      const frame = new Uint8Array(JSON.parse(process.argv[2]));
      const dir = mkdtempSync(join(tmpdir(), 'rslint-cached-services-'));
      const cfgPath = join(dir, 'rslint.config.mjs');
      writeFileSync(cfgPath, \`
        let previous;
        export default [{
          plugins: {
            probe: {
              rules: {
                'cache-services': {
                  create(ctx) {
                    return {
                      Program(node) {
                        const services = ctx.sourceCode.parserServices;
                        const program = services.program;
                        if (previous) {
                          const sameProgram = previous.program === program;
                          let closedMapErr = null;
                          try {
                            previous.esTreeNodeToTSNodeMap.get(node);
                          } catch (err) {
                            closedMapErr = err instanceof Error ? err.message : String(err);
                          }
                          let closedTypedErr = null;
                          try {
                            previous.getTypeAtLocation(node);
                          } catch (err) {
                            closedTypedErr = err instanceof Error ? err.message : String(err);
                          }
                          ctx.report({
                            node,
                            message: JSON.stringify({
                              sameProgram,
                              closedMapErr,
                              closedTypedErr,
                            }),
                          });
                        }
                        previous = services;
                      },
                    };
                  },
                },
              },
            },
          },
        }];
      \`);

      try {
        const w = new Worker(workerEntry, {
          execArgv: [],
          workerData: {
            configs: [{ configPath: cfgPath, configDirectory: dir }],
          },
        });
        const nextMsg = () => new Promise((resolve, reject) => {
          w.once('message', resolve);
          w.once('error', reject);
        });
        const ready = await nextMsg();
        if (ready.kind !== 'ready') throw new Error('worker not ready');

        const runFile = async (taskId, name) => {
          w.postMessage({
            kind: 'task',
            taskId,
            cancelSlot: -1,
            request: {
              filePath: join(dir, name),
              configKey: dir,
              frame,
              typeServices: {
                session: 'proj-shared',
                binding: { generation: 1, sourceFileName: join(dir, name) },
                syntaxOnly: false,
              },
              rules: { 'probe/cache-services': { options: [] } },
              collectFixes: false,
              suggestionsMode: 'off',
            },
          });
          return (await nextMsg()).result;
        };

        const r1 = await runFile(1, 'a.ts');
        const r2 = await runFile(2, 'b.ts');
        const r3 = await runFile(3, 'c.ts');

        w.postMessage({ kind: 'shutdown' });
        await new Promise((resolve) => w.once('exit', resolve));
        process.stdout.write(JSON.stringify({ r1, r2, r3 }));
      } finally {
        rmSync(dir, { recursive: true, force: true });
      }
    `;
    const stdout = execFileSync(
      process.execPath,
      [
        '--input-type=module',
        '-e',
        script,
        workerEntry,
        JSON.stringify(frameBytes),
      ],
      { cwd: pkgRoot, encoding: 'utf8' },
    );
    const { r1, r2, r3 } = JSON.parse(stdout) as {
      r1: {
        parseError?: string;
        ruleErrors?: unknown[];
        diagnostics: Array<{ message: string }>;
      };
      r2: {
        parseError?: string;
        ruleErrors?: unknown[];
        diagnostics: Array<{ message: string }>;
      };
      r3: {
        parseError?: string;
        ruleErrors?: unknown[];
        diagnostics: Array<{ message: string }>;
      };
    };

    expect(r1.parseError).toBeUndefined();
    expect(r1.ruleErrors).toBeUndefined();
    expect(r1.diagnostics).toEqual([]);

    for (const res of [r2, r3]) {
      expect(res.parseError).toBeUndefined();
      expect(res.ruleErrors).toBeUndefined();
      expect(res.diagnostics).toHaveLength(1);
      expect(JSON.parse(res.diagnostics[0].message)).toEqual({
        sameProgram: true,
        closedMapErr: 'file type services are closed',
        closedTypedErr: 'file type services are closed',
      });
    }
  });

  test('deep member expressions (13,000 levels) report diagnostics cleanly in lintFile and lint-worker for enter and exit listeners', () => {
    const typeIdOf = (name: string): number =>
      FRAME_SCHEMAS.findIndex(([t]) => t === name);
    const makeDeepMemberFrame = (depth: number): Uint8Array => {
      const text = `x${'.p'.repeat(depth)};`;
      const srcBytes = Buffer.from(text, 'utf8');
      const count = 2 * depth + 3;
      const TYPE_PROGRAM = typeIdOf('Program');
      const TYPE_EXPR_STMT = typeIdOf('ExpressionStatement');
      const TYPE_MEMBER = typeIdOf('MemberExpression');
      const TYPE_IDENT = typeIdOf('Identifier');
      // Values: (depth + 1) Identifiers * 4 + depth MemberExpressions * 4 + ExprStmt * 2 + Program * 2
      const valueCount = (2 * depth + 1) * 4 + 4;
      const listWords = 2; // [1, stmtId]
      const stringCount = 3; // 0: "x", 1: "p", 2: "script"
      const stringBytes = 8 + 8 + 16; // 4-byte len + UTF-16LE chars padded to 4 bytes
      const align4 = (n: number) => Math.ceil(n / 4) * 4;
      const types = 40;
      const starts = align4(types + count * 2);
      const ends = starts + count * 4;
      const valueStarts = ends + count * 4;
      const values = valueStarts + count * 4;
      const lists = values + valueCount * 4;
      const strings = lists + listWords * 4;
      const sourceOffset = strings + stringBytes;

      const raw = new Uint8Array(sourceOffset + srcBytes.length);
      const view = new DataView(raw.buffer);
      const rootId = count;
      view.setUint32(4, rootId, true);
      view.setUint32(8, count, true);
      view.setUint32(12, valueCount, true);
      view.setUint32(16, listWords, true);
      view.setUint32(20, stringCount, true);
      view.setUint32(24, stringBytes, true);

      const MISSING = 7 << 29;
      const FALSE = 4 << 29;
      const STR = (id: number) => (3 << 29) | id;
      const NODE = (id: number) => (1 << 29) | id;
      const LIST = (off: number) => (2 << 29) | off;

      let vIdx = 0;
      const writeNode = (
        id1: number,
        typeId: number,
        start: number,
        end: number,
        vals: readonly number[],
      ) => {
        const idx0 = id1 - 1;
        view.setUint16(types + idx0 * 2, typeId, true);
        view.setUint32(starts + idx0 * 4, start, true);
        view.setUint32(ends + idx0 * 4, end, true);
        view.setUint32(valueStarts + idx0 * 4, vIdx, true);
        for (let i = 0; i < vals.length; i++) {
          view.setUint32(values + (vIdx + i) * 4, vals[i], true);
        }
        vIdx += vals.length;
      };

      // Node 1: Identifier "x"
      writeNode(1, TYPE_IDENT, 0, 1, [MISSING, STR(0), FALSE, MISSING]);
      let objId = 1;
      for (let i = 0; i < depth; i++) {
        const propId = 2 + 2 * i;
        const memId = 3 + 2 * i;
        const propStart = 2 + 2 * i;
        const propEnd = propStart + 1;
        writeNode(propId, TYPE_IDENT, propStart, propEnd, [
          MISSING,
          STR(1),
          FALSE,
          MISSING,
        ]);
        writeNode(memId, TYPE_MEMBER, 0, propEnd, [
          NODE(objId),
          NODE(propId),
          FALSE,
          FALSE,
        ]);
        objId = memId;
      }
      const stmtId = 2 * depth + 2;
      writeNode(stmtId, TYPE_EXPR_STMT, 0, text.length, [NODE(objId), MISSING]);
      writeNode(rootId, TYPE_PROGRAM, 0, text.length, [LIST(0), STR(2)]);

      view.setUint32(lists, 1, true);
      view.setUint32(lists + 4, stmtId, true);

      const writeStr = (off: number, s: string): number => {
        view.setInt32(strings + off, s.length, true);
        for (let i = 0; i < s.length; i++) {
          view.setUint16(strings + off + 4 + i * 2, s.charCodeAt(i), true);
        }
        return align4(off + 4 + s.length * 2);
      };
      let sOff = writeStr(0, 'x');
      sOff = writeStr(sOff, 'p');
      writeStr(sOff, 'script');

      raw.set(srcBytes, sourceOffset);
      return raw;
    };

    const deepFrame = makeDeepMemberFrame(13_000);
    const enterRule = {
      create(ctx: { report: (d: { node: object; message: string }) => void }) {
        return {
          Identifier(node: { name: string }) {
            if (node.name === 'x')
              ctx.report({ node, message: 'found-x-enter' });
          },
        };
      },
    };
    const exitRule = {
      create(ctx: { report: (d: { node: object; message: string }) => void }) {
        return {
          'Identifier:exit'(node: { name: string }) {
            if (node.name === 'x')
              ctx.report({ node, message: 'found-x-exit' });
          },
        };
      },
    };

    // 1. Public lintFile() — both enter-only and exit listeners
    const enterRes = lintFile(
      {
        filePath: 'deep.js',
        frame: deepFrame,
        rules: { 'test/deep-enter': { options: [] } },
        collectFixes: false,
        suggestionsMode: 'off',
      },
      { plugins: [], rules: new Map([['test/deep-enter', enterRule]]) },
    );
    expect(enterRes.parseError).toBeUndefined();
    expect(enterRes.ruleErrors).toBeUndefined();
    expect(enterRes.diagnostics.map((d) => d.message)).toEqual([
      'found-x-enter',
    ]);

    const exitRes = lintFile(
      {
        filePath: 'deep.js',
        frame: deepFrame,
        rules: { 'test/deep-exit': { options: [] } },
        collectFixes: false,
        suggestionsMode: 'off',
      },
      { plugins: [], rules: new Map([['test/deep-exit', exitRule]]) },
    );
    expect(exitRes.parseError).toBeUndefined();
    expect(exitRes.ruleErrors).toBeUndefined();
    expect(exitRes.diagnostics.map((d) => d.message)).toEqual(['found-x-exit']);

    // 2. Built lint-worker.js — both enter-only and exit listeners
    const pkgRoot = resolve(
      dirname(fileURLToPath(import.meta.url)),
      '../../..',
    );
    const workerEntry = resolve(pkgRoot, 'dist/eslint-plugin/lint-worker.js');
    const script = `
      import { Worker } from 'node:worker_threads';
      import { mkdtempSync, writeFileSync, rmSync, readFileSync } from 'node:fs';
      import { tmpdir } from 'node:os';
      import { join } from 'node:path';

      const workerEntry = process.argv[1];
      const frame = readFileSync(process.argv[2]);
      const dir = mkdtempSync(join(tmpdir(), 'rslint-deep-member-'));
      const cfgPath = join(dir, 'rslint.config.mjs');
      writeFileSync(cfgPath, \`
        export default [{
          plugins: {
            deep: {
              rules: {
                enter: {
                  create(ctx) {
                    return {
                      Identifier(node) {
                        if (node.name === 'x') ctx.report({ node, message: 'worker-enter-x' });
                      },
                    };
                  },
                },
                exit: {
                  create(ctx) {
                    return {
                      'Identifier:exit'(node) {
                        if (node.name === 'x') ctx.report({ node, message: 'worker-exit-x' });
                      },
                    };
                  },
                },
              },
            },
          },
        }];
      \`);
      try {
        const w = new Worker(workerEntry, {
          execArgv: [],
          workerData: {
            configs: [{ configPath: cfgPath, configDirectory: dir }],
          },
        });
        const nextMsg = () => new Promise((resolve, reject) => {
          w.once('message', resolve);
          w.once('error', reject);
        });
        const ready = await nextMsg();
        if (ready.kind !== 'ready') throw new Error('worker not ready');

        w.postMessage({
          kind: 'task',
          taskId: 1,
          cancelSlot: -1,
          request: {
            filePath: join(dir, 'x.js'),
            configKey: dir,
            frame,
            rules: { 'deep/enter': { options: [] } },
            collectFixes: false,
            suggestionsMode: 'off',
          },
        });
        const r1 = await nextMsg();

        w.postMessage({
          kind: 'task',
          taskId: 2,
          cancelSlot: -1,
          request: {
            filePath: join(dir, 'x.js'),
            configKey: dir,
            frame,
            rules: { 'deep/exit': { options: [] } },
            collectFixes: false,
            suggestionsMode: 'off',
          },
        });
        const r2 = await nextMsg();

        w.postMessage({ kind: 'shutdown' });
        await new Promise((resolve) => w.once('exit', resolve));
        process.stdout.write(JSON.stringify({ r1: r1.result, r2: r2.result }));
      } finally {
        rmSync(dir, { recursive: true, force: true });
      }
    `;
    const tmpFrameDir = mkdtempSync(join(tmpdir(), 'rslint-deep-frame-'));
    const tmpFramePath = join(tmpFrameDir, 'deep.bin');
    writeFileSync(tmpFramePath, deepFrame);
    let workerOut: string;
    try {
      workerOut = execFileSync(
        process.execPath,
        ['--input-type=module', '-e', script, workerEntry, tmpFramePath],
        { cwd: pkgRoot, encoding: 'utf8' },
      );
    } finally {
      rmSync(tmpFrameDir, { recursive: true, force: true });
    }
    const { r1, r2 } = JSON.parse(workerOut) as {
      r1: {
        parseError?: string;
        ruleErrors?: unknown[];
        diagnostics: Array<{ message: string }>;
      };
      r2: {
        parseError?: string;
        ruleErrors?: unknown[];
        diagnostics: Array<{ message: string }>;
      };
    };
    expect(r1.parseError).toBeUndefined();
    expect(r1.ruleErrors).toBeUndefined();
    expect(r1.diagnostics.map((d) => d.message)).toEqual(['worker-enter-x']);
    expect(r2.parseError).toBeUndefined();
    expect(r2.ruleErrors).toBeUndefined();
    expect(r2.diagnostics.map((d) => d.message)).toEqual(['worker-exit-x']);
  });

  test('preserves ESLint [-1, end] BOM-removal sentinel for both fixes and suggestions', () => {
    const bomRule = {
      meta: { fixable: 'whitespace', hasSuggestions: true },
      create(ctx: {
        report: (d: {
          loc: { line: number; column: number };
          message: string;
          fix?: (f: {
            replaceTextRange: (r: [number, number], t: string) => unknown;
          }) => unknown;
          suggest?: Array<{
            desc: string;
            fix: (f: {
              replaceTextRange: (r: [number, number], t: string) => unknown;
            }) => unknown;
          }>;
        }) => void;
      }) {
        return {
          Program() {
            ctx.report({
              loc: { line: 1, column: 0 },
              message: 'remove-bom',
              fix: (fixer) => fixer.replaceTextRange([-1, 0], ''),
              suggest: [
                {
                  desc: 'strip-bom-suggestion',
                  fix: (fixer) => fixer.replaceTextRange([-1, 0], ''),
                },
                {
                  desc: 'replace-bom-and-multibyte',
                  // Source starts with "éx" (UTF-16 index 1 = UTF-8 byte 2).
                  fix: (fixer) => fixer.replaceTextRange([-1, 1], 'e'),
                },
              ],
            });
          },
        };
      },
    };
    const src = 'éx;\n';
    const frame = makeMinimalProgramFrame(Buffer.from(src, 'utf8'), src.length);
    const res = lintFile(
      {
        filePath: 'bom.ts',
        frame,
        rules: {
          'test/bom': { options: [] },
        },
        collectFixes: true,
        suggestionsMode: 'eager',
      },
      {
        plugins: [],
        rules: new Map<string, unknown>([['test/bom', bomRule]]),
      },
    );
    expect(res.parseError).toBeUndefined();
    expect(res.ruleErrors).toBeUndefined();
    expect(res.fixes).toEqual([{ range: [-1, 0], text: '' }]);
    expect(res.diagnostics[0]?.fixes).toEqual([{ range: [-1, 0], text: '' }]);
    expect(
      res.diagnostics[0]?.suggestions?.map((s) => ({
        desc: s.desc,
        fixes: s.fixes,
      })),
    ).toEqual([
      {
        desc: 'strip-bom-suggestion',
        fixes: [{ range: [-1, 0], text: '' }],
      },
      {
        desc: 'replace-bom-and-multibyte',
        fixes: [{ range: [-1, 2], text: 'e' }],
      },
    ]);
  });

  test('isolates throwing rule meta/options inside per-rule try/catch', () => {
    const throwingMetaRule = {
      get meta() {
        throw new TypeError('broken rule meta getter');
      },
      create() {
        return {};
      },
    };
    const healthyRule = {
      meta: {},
      create(ctx: {
        report: (d: {
          loc: { line: number; column: number };
          message: string;
        }) => void;
      }) {
        return {
          Program() {
            ctx.report({
              loc: { line: 1, column: 0 },
              message: 'healthy-rule-ran',
            });
          },
        };
      },
    };
    const src = 'const x = 1;';
    const frame = makeMinimalProgramFrame(Buffer.from(src, 'utf8'), src.length);
    const res = lintFile(
      {
        filePath: 'meta-throw.ts',
        frame,
        rules: {
          'test/throwing-meta': { options: [] },
          'test/healthy': { options: [] },
        },
        collectFixes: false,
        suggestionsMode: 'off',
      },
      {
        plugins: [],
        rules: new Map<string, unknown>([
          ['test/throwing-meta', throwingMetaRule],
          ['test/healthy', healthyRule],
        ]),
      },
    );
    expect(res.parseError).toBeUndefined();
    expect(res.ruleErrors).toEqual([
      {
        rule: 'test/throwing-meta',
        message: 'create: broken rule meta getter',
      },
    ]);
    expect(res.diagnostics.map((d) => d.message)).toEqual(['healthy-rule-ran']);
  });

  test('excludes rule meta/context setup time from ruleTimes and only measures create() and listeners', () => {
    let fakeNow = 1_000;
    const nowSpy = rs
      .spyOn(performance, 'now')
      .mockImplementation(() => fakeNow);
    try {
      const timedRule = {
        meta: {
          get schema() {
            fakeNow += 500;
            return [];
          },
          get defaultOptions() {
            fakeNow += 300;
            return [];
          },
          get messages() {
            fakeNow += 200;
            return { hit: 'hit' };
          },
        },
        create(ctx: {
          report: (d: {
            loc: { line: number; column: number };
            messageId: string;
          }) => void;
        }) {
          fakeNow += 12;
          return {
            Program() {
              fakeNow += 7;
              ctx.report({
                loc: { line: 1, column: 0 },
                messageId: 'hit',
              });
            },
          };
        },
      };
      const throwingMetaRule = {
        get meta() {
          fakeNow += 400;
          throw new Error('meta failed before create');
        },
        create() {
          return {};
        },
      };
      const src = 'const x = 1;';
      const frame = makeMinimalProgramFrame(
        Buffer.from(src, 'utf8'),
        src.length,
      );
      const res = lintFile(
        {
          filePath: 'timing.ts',
          frame,
          rules: {
            'test/timed': { options: [] },
            'test/throwing-meta': { options: [] },
          },
          collectFixes: false,
          suggestionsMode: 'off',
          collectTiming: true,
        },
        {
          plugins: [],
          rules: new Map<string, unknown>([
            ['test/timed', timedRule],
            ['test/throwing-meta', throwingMetaRule],
          ]),
        },
      );
      expect(res.parseError).toBeUndefined();
      expect(res.diagnostics.map((d) => d.message)).toEqual(['hit']);
      expect(res.ruleErrors).toEqual([
        {
          rule: 'test/throwing-meta',
          message: 'create: meta failed before create',
        },
      ]);
      // Only create() (12ms) + Program listener (7ms) are charged; the 1000ms
      // spent reading meta getters and creating RuleContext is excluded.
      expect(res.ruleTimes?.['test/timed']).toBe(19);
      // Throwing before create() starts must not record any timing entry.
      expect(res.ruleTimes?.['test/throwing-meta']).toBeUndefined();
    } finally {
      nowSpy.mockRestore();
    }
  });
});
