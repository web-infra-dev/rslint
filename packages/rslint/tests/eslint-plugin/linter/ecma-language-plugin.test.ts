import { types } from 'node:util';
import { describe, test, expect, rs } from 'rstack/test';
import { makeMinimalProgramFrame } from '../program-frame.js';
import {
  lintFile,
  lintFileWithContext,
  prepareLintContext,
} from '../../../src/eslint-plugin/linter/ecma-language-plugin.js';
import {
  applyDeclaredGlobals,
  clonePlainGlobals,
  makeScopeManagerFactory,
  markInternedGlobals,
  registerInternedGlobalsCopy,
} from '../../../src/languages/js/scope-factory.js';
import {
  buildPreparedOptionsTemplate,
  clonePlainJson,
  clonePlainJsonOrStructured,
  isPlainJson,
} from '../../../src/eslint-plugin/linter/options-defaults.js';
import { decodeFrame } from '../../../src/languages/js/frame.js';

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

  test('PreparedRuleSlot caches plain-JSON optionsTemplate for frozen rules and falls back for non-plain/deep/cyclic defaults', () => {
    const frozenPlainRule = Object.freeze({
      meta: Object.freeze({
        defaultOptions: Object.freeze([Object.freeze({ checkNaN: true })]),
        schema: Object.freeze([
          Object.freeze({
            type: 'object',
            properties: Object.freeze({
              checkNaN: Object.freeze({ type: 'boolean', default: false }),
              allow: Object.freeze({
                type: 'array',
                default: Object.freeze(['a', 'b']),
              }),
            }),
          }),
        ]),
      }),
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
    });

    const prepared = prepareLintContext(
      {
        cwd: '/workspace',
        rules: {
          'test/frozen-plain': { options: [{ extra: true }] },
        },
      },
      { plugins: [], rules: new Map([['test/frozen-plain', frozenPlainRule]]) },
    );
    const slot0 = prepared.ruleSlots[0];
    expect(slot0.kind).toBe('resolved');
    if (slot0.kind === 'resolved') {
      expect(slot0.optionsTemplate).toEqual([
        { checkNaN: true, extra: true, allow: ['a', 'b'] },
      ]);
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

    const regexpRule = Object.freeze({
      meta: Object.freeze({
        defaultOptions: Object.freeze([Object.freeze({ re: /foo/ })]),
      }),
      create: () => ({}),
    });
    expect(buildPreparedOptionsTemplate(regexpRule, [], true)).toBeUndefined();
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
    const copy3: Record<string, 'readonly' | 'writable' | 'off'> = {
      SharedBase: 'readonly',
      Removable: 'writable',
    };
    registerInternedGlobalsCopy(copy3, sharedBacking);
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
    const shared = Object.freeze({ value: 123 });
    const rule = Object.freeze({
      meta: Object.freeze({
        defaultOptions: Object.freeze([
          Object.freeze({ left: shared, right: shared }),
        ]),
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
    expect(buildPreparedOptionsTemplate(rule, [], true)).toBeUndefined();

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
