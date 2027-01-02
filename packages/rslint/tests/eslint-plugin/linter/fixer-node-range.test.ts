/**
 * Regression test for review P1 #11.
 *
 * `RuleFixer` node-API methods (`replaceText` / `insertTextBefore` /
 * `insertTextAfter` / `remove`) used to read `node.range` without
 * checking whether the field was actually present. Plugins that
 * construct synthetic AST nodes (helpers, codemod-style migrations,
 * `react-internal`-style extension nodes) and hand them to the fixer
 * would trigger `copyRange(undefined)` → generic `TypeError` → the
 * fixer's outer try/catch in `diagnostic-builder` absorbed the throw
 * into a single `console.error` line and dropped the fix on the
 * floor. User running `--fix` saw no edit and had no recoverable
 * signal pointing at the rule.
 *
 * Post-fix: each method calls `assertNodeRange(node, methodName)`
 * which throws a clearly attributed `TypeError` referencing the
 * fixer method. The wrapping try/catch then surfaces the throw
 * normally — for the runtime path it still ends in the rule-error
 * channel, but the message is now actionable.
 */
import v8 from 'node:v8';
import vm from 'node:vm';
import { describe, test, expect } from 'rstack/test';

import { makeMinimalProgramFrame } from '../program-frame.js';
import {
  makeFixer,
  SHARED_FIXER,
} from '../../../src/eslint-plugin/linter/fixer.js';
import { createRuleContext } from '../../../src/eslint-plugin/linter/context.js';
import {
  applyOptionDefaults,
  isPlainJson,
} from '../../../src/eslint-plugin/linter/options-defaults.js';
import { createSourceCode } from '../../../src/eslint-plugin/source-code/source-code.js';
import { lintFile } from '../../../src/eslint-plugin/linter/ecma-language-plugin.js';
import {
  buildLineStartOffsets,
  buildUtf16ToByteMap,
  createLineCursor,
  createUtf16ToByteMapper,
  offsetToLineColumn,
} from '../../../src/languages/js/positions.js';
import {
  decodeFrame,
  releaseFrameNodes,
} from '../../../src/languages/js/frame.js';
import {
  FRAME_FALLBACK_CHILD_KEYS,
  FRAME_SCHEMAS,
} from '../../../src/languages/js/frame-schema.js';
import { VISITOR_KEYS } from '../../../src/languages/js/visitor-keys.js';
import {
  buildToken,
  buildTokens,
} from '../../../src/languages/js/token-builder.js';

describe('RuleFixer: guards against synthetic node without range', () => {
  const fixer = makeFixer();

  test('replaceText on a node without range throws a clearly-attributed TypeError', () => {
    const synthetic = { type: 'Identifier', name: 'foo' } as never;
    expect(() => fixer.replaceText(synthetic, 'bar')).toThrow(TypeError);
    try {
      fixer.replaceText(synthetic, 'bar');
    } catch (err) {
      expect((err as Error).message).toContain('replaceText');
      expect((err as Error).message).toContain('range');
    }
  });

  test('insertTextBefore on a node without range throws', () => {
    const synthetic = { type: 'CallExpression' } as never;
    expect(() => fixer.insertTextBefore(synthetic, 'x')).toThrow(TypeError);
  });

  test('insertTextAfter on a node without range throws', () => {
    const synthetic = { type: 'CallExpression' } as never;
    expect(() => fixer.insertTextAfter(synthetic, 'x')).toThrow(TypeError);
  });

  test('remove on a node without range throws', () => {
    const synthetic = { type: 'CallExpression' } as never;
    expect(() => fixer.remove(synthetic)).toThrow(TypeError);
  });

  test('replaceText on a node WITH valid range works (no regression)', () => {
    const node = { type: 'Identifier', range: [5, 10] as const } as never;
    const fix = fixer.replaceText(node, 'baz');
    expect(fix.range).toEqual([5, 10]);
    expect(fix.text).toBe('baz');
  });

  test('range-API variants are unaffected by the guard (range passed directly)', () => {
    // The *-Range methods don't go through node.range, so they
    // should keep working even with synthetic / inferred ranges.
    expect(fixer.replaceTextRange([1, 3], 'ok')).toEqual({
      range: [1, 3],
      text: 'ok',
    });
    expect(fixer.removeRange([4, 7])).toEqual({ range: [4, 7], text: '' });
    expect(fixer.insertTextBeforeRange([2, 5], '/* */')).toEqual({
      range: [2, 2],
      text: '/* */',
    });
    expect(fixer.insertTextAfterRange([2, 5], '/* */')).toEqual({
      range: [5, 5],
      text: '/* */',
    });
  });

  test('SHARED_FIXER is frozen and reused across makeFixer() calls', () => {
    expect(Object.isFrozen(SHARED_FIXER)).toBe(true);
    expect(Object.isFrozen(Object.getPrototypeOf(SHARED_FIXER))).toBe(true);
    expect(makeFixer()).toBe(SHARED_FIXER);
    expect(makeFixer()).toBe(makeFixer());
    expect(() => {
      (SHARED_FIXER as unknown as Record<string, unknown>).replaceText = null;
    }).toThrow(TypeError);
    expect(() => {
      (
        Object.getPrototypeOf(SHARED_FIXER) as Record<string, unknown>
      ).replaceText = null;
    }).toThrow(TypeError);
  });

  test('Proxy wrapping SHARED_FIXER can override inherited methods in suggestions (ECMA-262 [[Get]] invariant)', () => {
    const text = 'if (!a) { a = b; }';
    const srcBytes = Buffer.from(text, 'utf8');
    const rule = {
      meta: { hasSuggestions: true },
      create(ctx: {
        report: (d: {
          node: unknown;
          message: string;
          suggest: Array<{
            desc: string;
            fix: (f: ReturnType<typeof makeFixer>) => unknown;
          }>;
        }) => void;
      }) {
        return {
          Program(node: unknown) {
            const baseFix = (f: ReturnType<typeof makeFixer>) =>
              f.insertTextBefore(node as never, ' ||= ');
            ctx.report({
              node,
              message: 'use logical assignment',
              suggest: [
                {
                  desc: 'Use ||= operator',
                  fix: (f) => baseFix(f),
                },
                {
                  desc: 'Use ??= operator',
                  fix: (f) => {
                    // Mirrors eslint-plugin-unicorn's logical-assignment-operators:
                    // wraps fixer in a Proxy intercepting insertTextBefore.
                    const proxied = new Proxy(f, {
                      get(target, prop, receiver) {
                        if (prop === 'insertTextBefore') {
                          return (targetNode: never, inserted: string) =>
                            target.insertTextBefore(
                              targetNode,
                              inserted.replace('||=', '??='),
                            );
                        }
                        return Reflect.get(target, prop, receiver);
                      },
                    });
                    return baseFix(proxied);
                  },
                },
              ],
            });
          },
        };
      },
    };

    const res = lintFile(
      {
        filePath: 'logical-assignment.js',
        frame: makeMinimalProgramFrame(srcBytes, text.length),
        rules: { 'unicorn/logical-assignment-operators': { options: [] } },
        collectFixes: false,
        suggestionsMode: 'eager',
      },
      {
        plugins: [],
        rules: new Map([['unicorn/logical-assignment-operators', rule]]),
      },
    );

    expect(res.parseError).toBeUndefined();
    expect(res.ruleErrors).toBeUndefined();
    expect(res.diagnostics).toHaveLength(1);
    expect(res.suggestionsCount).toBe(2);
    expect(res.diagnostics[0].suggestions).toEqual([
      {
        desc: 'Use ||= operator',
        fixes: [{ range: [0, 0], text: ' ||= ' }],
      },
      {
        desc: 'Use ??= operator',
        fixes: [{ range: [0, 0], text: ' ??= ' }],
      },
    ]);
  });

  test('createRuleContext lazily allocates diagnostics and clears cleanly on drain', () => {
    const text = 'const x = 1;';
    const ast = {
      type: 'Program',
      range: [0, text.length] as [number, number],
      loc: {
        start: { line: 1, column: 0 },
        end: { line: 1, column: text.length },
      },
      start: 0,
      end: text.length,
    };
    const sc = createSourceCode({
      text,
      ast,
      scopeManagerFactory: () => ({}),
    });
    const ctx = createRuleContext({
      ruleName: 'test/lazy',
      filePath: '/tmp/a.js',
      userOptions: [],
      settings: {},
      text,
      sourceCode: sc,
      collectFixes: false,
      suggestionsMode: 'off',
    });

    // Clean file: drain returns empty array
    expect(ctx._drainDiagnostics()).toEqual([]);

    // Report once, drain once, verify second drain is empty and subsequent report works
    ctx.report({ node: ast, message: 'first' });
    const firstDrain = ctx._drainDiagnostics();
    expect(firstDrain).toHaveLength(1);
    expect(firstDrain[0].message).toBe('first');
    expect(ctx._drainDiagnostics()).toEqual([]);

    ctx.report({ node: ast, message: 'second' });
    const secondDrain = ctx._drainDiagnostics();
    expect(secondDrain).toHaveLength(1);
    expect(secondDrain[0].message).toBe('second');
    expect(firstDrain).toHaveLength(1);
  });
});

describe('applyOptionDefaults', () => {
  test('fast-paths empty and primitive-only option arrays while cloning object slots', () => {
    const empty1 = applyOptionDefaults([], undefined);
    const empty2 = applyOptionDefaults(undefined, undefined);
    expect(empty1).toEqual([]);
    expect(empty2).toEqual([]);
    expect(empty1).not.toBe(empty2);

    const primInput = ['always', 2, true, null, undefined] as const;
    const primOut = applyOptionDefaults(primInput, [
      { type: 'string', default: 'ignored' },
    ]);
    expect(primOut).toEqual(['always', 2, true, null, undefined]);
    expect(primOut).not.toBe(primInput);

    const nestedInput = [{ nested: { count: 1 } }];
    const nestedOut = applyOptionDefaults(
      nestedInput,
      [{ type: 'object', properties: { flag: { default: true } } }],
      undefined,
      true,
    ) as Array<{ nested: { count: number }; flag?: boolean }>;
    expect(nestedOut).toEqual([{ nested: { count: 1 }, flag: true }]);
    nestedOut[0].nested.count = 99;
    expect(nestedInput[0].nested.count).toBe(1);
  });

  test('materializes dense undefined defaultOptions slots and respects user explicit undefined (ESLint parity)', () => {
    for (const def of [
      [undefined],
      [undefined, 'b'],
      ['a', undefined],
      // eslint-disable-next-line no-sparse-arrays
      [, 'b'],
    ]) {
      const out = applyOptionDefaults([], undefined, def);
      expect(out.length).toBe(def.length);
      for (let i = 0; i < def.length; i++) {
        expect(i in out).toBe(true);
        expect(out[i]).toBe(def[i]);
      }
    }

    // Explicit undefined in user object falls back to defaultOptions.
    expect(
      applyOptionDefaults([{ a: undefined, b: undefined }], undefined, [
        { a: 1, b: { c: 2 } },
      ]),
    ).toEqual([{ a: 1, b: { c: 2 } }]);

    // User object over array default keeps user object verbatim.
    expect(applyOptionDefaults([{ a: 1 }], undefined, [[10, 20]])).toEqual([
      { a: 1 },
    ]);
  });

  test('clones mutable nested defaults across files and isolates own __proto__ and null prototypes', () => {
    const defaultOpts = [
      {
        allow: ['foo'],
        nested: { enabled: true, tags: ['a'] },
      },
    ];
    const mergedA = applyOptionDefaults([{ extra: 1 }], undefined, defaultOpts);
    const mergedB = applyOptionDefaults([{ extra: 2 }], undefined, defaultOpts);
    (mergedA[0] as { allow: string[] }).allow.push('mutated');
    (
      mergedA[0] as { nested: { enabled: boolean; tags: string[] } }
    ).nested.enabled = false;
    (mergedA[0] as { nested: { tags: string[] } }).nested.tags.push('b');
    expect(defaultOpts[0]).toEqual({
      allow: ['foo'],
      nested: { enabled: true, tags: ['a'] },
    });
    expect(mergedB[0]).toEqual({
      allow: ['foo'],
      nested: { enabled: true, tags: ['a'] },
      extra: 2,
    });

    const userWithProto = JSON.parse(
      '{"__proto__":{"polluted":true}}',
    ) as Record<string, unknown>;
    const defaultWithProto = JSON.parse(
      '{"__proto__":{"fromDefault":1},"toString":"literal"}',
    ) as Record<string, unknown>;
    const mergedProto = applyOptionDefaults([userWithProto], undefined, [
      defaultWithProto,
    ]) as Array<Record<string, unknown>>;
    expect(({} as Record<string, unknown>).polluted).toBeUndefined();
    expect(Object.getPrototypeOf(mergedProto[0])).toBe(Object.prototype);
    expect(
      Object.getOwnPropertyDescriptor(mergedProto[0], '__proto__')?.value,
    ).toEqual({
      fromDefault: 1,
      polluted: true,
    });
    expect(mergedProto[0].toString).toBe('literal');

    const nullUser = Object.assign(
      Object.create(null) as Record<string, unknown>,
      { a: 1 },
    );
    const nullDefault = Object.assign(
      Object.create(null) as Record<string, unknown>,
      { b: [2] },
    );
    // ESLint v10 normalizes userOptions with structuredClone and returns plain {}
    // from deepMergeObjects, so null-prototype user options consistently get
    // Object.prototype regardless of sibling slots.
    const singleNullUser = applyOptionDefaults([nullUser], undefined);
    const siblingNullUser = applyOptionDefaults(
      [nullUser, new Date(0)],
      undefined,
    );
    expect(Object.getPrototypeOf(singleNullUser[0])).toBe(Object.prototype);
    expect(Object.getPrototypeOf(siblingNullUser[0])).toBe(Object.prototype);
    expect(singleNullUser[0]).toEqual({ a: 1 });
    expect(siblingNullUser[0]).toEqual({ a: 1 });

    const mergedNull = applyOptionDefaults([nullUser], undefined, [
      nullDefault,
    ]);
    expect(Object.getPrototypeOf(mergedNull[0])).toBe(Object.prototype);
    expect(mergedNull[0]).toEqual({ a: 1, b: [2] });
  });

  test('isPlainJson rejects frozen/sealed/non-writable/non-configurable objects and structured-clones frozen user options', () => {
    expect(isPlainJson({ a: [1, 'x', true, null, undefined] })).toBe(true);
    expect(isPlainJson(Object.freeze({ a: 1 }))).toBe(false);
    expect(isPlainJson(Object.seal({ a: 1 }))).toBe(false);
    expect(isPlainJson(Object.preventExtensions({ a: 1 }))).toBe(false);
    expect(isPlainJson(Object.freeze([1, 2]))).toBe(false);
    expect(
      isPlainJson(
        Object.defineProperty({}, 'a', {
          value: 1,
          writable: false,
          enumerable: true,
          configurable: true,
        }),
      ),
    ).toBe(false);
    expect(
      isPlainJson(
        Object.defineProperty({}, 'a', {
          value: 1,
          writable: true,
          enumerable: true,
          configurable: false,
        }),
      ),
    ).toBe(false);
    expect(
      isPlainJson(Object.defineProperty([1], 'length', { writable: false })),
    ).toBe(false);

    // ESLint v10 normalizes userOptions with structuredClone, so frozen user
    // options become writable file-local copies for both direct and worker callers.
    const frozenUser = Object.freeze({
      mode: 'strict',
      list: Object.freeze(['b', 'a']),
    });
    for (const sharedJson of [false, true]) {
      const out = applyOptionDefaults(
        [frozenUser],
        undefined,
        undefined,
        sharedJson,
      ) as Array<{ mode: string; list: string[] }>;
      expect(out[0]).not.toBe(frozenUser);
      expect(Object.isFrozen(out[0])).toBe(false);
      expect(out[0].list.sort()).toEqual(['a', 'b']);
      out[0].mode = 'loose';
      out[0].list.push('c');
      expect(frozenUser).toEqual({ mode: 'strict', list: ['b', 'a'] });
    }
  });

  test('preserves deeply frozen preset WeakMap identity while copy-on-write filling nested schema defaults', () => {
    const fn = () => 'ok';
    const sym = Symbol('tag');
    const frozenPreset = Object.freeze({ id: 'preset-v1' });
    const frozenDefault = Object.freeze({
      cb: fn,
      sym,
      preset: frozenPreset,
      list: Object.freeze(['x']),
    });
    const mergedFrozen = applyOptionDefaults([{ userKey: true }], undefined, [
      frozenDefault,
    ]) as Array<Record<string, unknown>>;
    expect(mergedFrozen[0].cb).toBe(fn);
    expect(mergedFrozen[0].sym).toBe(sym);
    expect(mergedFrozen[0].preset).toBe(frozenPreset);
    expect(mergedFrozen[0].list).toEqual(['x']);
    expect(mergedFrozen[0].userKey).toBe(true);
    expect(Object.isFrozen(mergedFrozen[0])).toBe(false);
    expect('userKey' in frozenDefault).toBe(false);

    const frozenSharedPreset = Object.freeze({ name: 'strict' });
    const frozenPresetMessages = new WeakMap<object, string>([
      [frozenSharedPreset, 'strict preset selected'],
    ]);
    for (const orderedDefaults of [
      [
        {
          enabled: [frozenSharedPreset],
          preset: frozenSharedPreset,
          other: false,
        },
      ],
      [
        {
          preset: frozenSharedPreset,
          enabled: [frozenSharedPreset],
          other: false,
        },
      ],
    ]) {
      for (const userOpts of [
        [],
        [{ other: true }],
        [{ enabled: undefined, other: true }],
        [{ preset: undefined, other: true }],
      ]) {
        const f1 = applyOptionDefaults(
          userOpts,
          undefined,
          orderedDefaults,
        ) as Array<{
          preset: { name: string };
          enabled: Array<{ name: string }>;
          other: boolean;
        }>;
        const f2 = applyOptionDefaults(
          userOpts,
          undefined,
          orderedDefaults,
        ) as Array<{
          preset: { name: string };
          enabled: Array<{ name: string }>;
          other: boolean;
        }>;
        expect(frozenPresetMessages.get(f1[0].preset)).toBe(
          'strict preset selected',
        );
        expect(frozenPresetMessages.get(f2[0].preset)).toBe(
          'strict preset selected',
        );
        expect(f1[0].enabled.includes(f1[0].preset)).toBe(true);
      }
    }

    const untouchedPreset = Object.freeze({ id: 'keep-identity' });
    const frozenNested = Object.freeze({ a: 1 });
    const schemaWithNestedDefaults = [
      {
        type: 'object',
        properties: {
          nested: {
            type: 'object',
            properties: {
              b: { type: 'boolean', default: true },
            },
          },
          preset: {
            type: 'object',
            properties: {
              id: { type: 'string', default: 'ignored-already-present' },
            },
          },
        },
      },
    ];
    for (const userOpts of [[], [{}]]) {
      const frozenParent = Object.freeze({
        nested: frozenNested,
        preset: untouchedPreset,
      });
      const writableParent = {
        nested: frozenNested,
        preset: untouchedPreset,
      };
      const writableGrand = { parent: writableParent };
      const grandSchema = [
        {
          type: 'object',
          properties: { parent: schemaWithNestedDefaults[0] },
        },
      ];
      for (const parent of [frozenParent, writableParent]) {
        const filled = applyOptionDefaults(userOpts, schemaWithNestedDefaults, [
          parent,
        ]) as Array<{
          nested: { a: number; b: boolean };
          preset: { id: string };
        }>;
        expect(filled[0]).not.toBe(parent);
        expect(filled[0].nested).toEqual({ a: 1, b: true });
        expect(filled[0].nested).not.toBe(frozenNested);
        expect(frozenNested).toEqual({ a: 1 });
        expect(parent.nested).toBe(frozenNested);
        expect((parent.nested as Record<string, unknown>).b).toBeUndefined();
        expect(filled[0].preset).toBe(untouchedPreset);
      }
      const [filledGrand] = applyOptionDefaults(userOpts, grandSchema, [
        writableGrand,
      ]) as [
        { parent: { nested: { a: number; b: boolean }; preset: unknown } },
      ];
      expect(filledGrand).not.toBe(writableGrand);
      expect(writableGrand.parent).toBe(writableParent);
      expect(writableParent.nested).toBe(frozenNested);
      expect(filledGrand.parent.nested).toEqual({ a: 1, b: true });
    }

    // Writable parent over frozen preset with no missing schema defaults keeps identity.
    const untouchedParent = { preset: untouchedPreset };
    const untouchedWm = new WeakMap<object, string>([
      [untouchedPreset, 'strict'],
    ]);
    const [noWriteOut] = applyOptionDefaults(
      [],
      [
        {
          type: 'object',
          properties: {
            preset: {
              type: 'object',
              properties: { id: { type: 'string', default: 'ignored' } },
            },
          },
        },
      ],
      [untouchedParent],
    ) as [typeof untouchedParent];
    expect(noWriteOut).toBe(untouchedParent);
    expect(noWriteOut.preset).toBe(untouchedPreset);
    expect(untouchedWm.get(noWriteOut.preset)).toBe('strict');

    const pureA: Record<string, unknown> = {};
    const pureB: Record<string, unknown> = { pureA };
    pureA.pureB = pureB;
    Object.freeze(pureA);
    Object.freeze(pureB);
    const [pureOut] = applyOptionDefaults([], undefined, [
      { pureA, pureB },
    ]) as Array<{ pureA: unknown; pureB: unknown }>;
    expect(pureOut.pureA).toBe(pureA);
    expect(pureOut.pureB).toBe(pureB);
  });

  test('preserves intra-file and cross-slot reference aliasing across userOptions and defaultOptions while isolating files', () => {
    const sharedPreset = { name: 'strict' };
    const sharedPattern = /^item$/u;
    const sharedDate = new Date('2026-06-01T00:00:00.000Z');
    const sharedDefaults = [
      {
        preset: sharedPreset,
        enabled: [sharedPreset],
        checks: {
          patterns: [sharedPattern],
          messages: new Map<RegExp, string>([[sharedPattern, 'matched item']]),
          dates: [sharedDate],
          dateLabels: new Map<Date, string>([[sharedDate, 'launch']]),
        },
        other: false,
      },
    ];
    type SharedOpt = {
      preset: { name: string };
      enabled: Array<{ name: string }>;
      checks: {
        patterns: RegExp[];
        messages: Map<RegExp, string>;
        dates: Date[];
        dateLabels: Map<Date, string>;
      };
      other: boolean;
    };

    for (const userOpts of [[{ other: true }], []]) {
      const fileA = applyOptionDefaults(
        userOpts,
        undefined,
        sharedDefaults,
      ) as SharedOpt[];
      const fileB = applyOptionDefaults(
        userOpts,
        undefined,
        sharedDefaults,
      ) as SharedOpt[];
      expect(fileA[0].enabled.includes(fileA[0].preset)).toBe(true);
      expect(fileA[0].checks.messages.get(fileA[0].checks.patterns[0])).toBe(
        'matched item',
      );
      expect(fileA[0].checks.dateLabels.get(fileA[0].checks.dates[0])).toBe(
        'launch',
      );
      expect(fileA[0].preset).not.toBe(sharedPreset);
      expect(fileA[0].preset).not.toBe(fileB[0].preset);
      expect(fileA[0].checks.patterns[0]).not.toBe(sharedPattern);
      expect(fileA[0].checks.patterns[0]).not.toBe(fileB[0].checks.patterns[0]);
      fileA[0].preset.name = 'mutated';
      expect(fileB[0].preset.name).toBe('strict');
      expect(sharedPreset.name).toBe('strict');
    }

    // Cross-slot aliasing in userOptions (both sharedJsonOptions = false & true) and defaultOptions.
    const crossSlot = { count: 1 };
    for (const sharedJson of [false, true]) {
      const uOut = applyOptionDefaults(
        [crossSlot, crossSlot],
        undefined,
        undefined,
        sharedJson,
        false,
      ) as Array<{ count: number }>;
      expect(uOut[0]).toBe(uOut[1]);
      expect(uOut[0]).not.toBe(crossSlot);
      uOut[0].count = 9;
      expect(uOut[1].count).toBe(9);
      expect(crossSlot.count).toBe(1);
    }
    const dOut = applyOptionDefaults([], undefined, [
      crossSlot,
      crossSlot,
    ]) as Array<{ count: number }>;
    expect(dOut[0]).toBe(dOut[1]);
    expect(dOut[0]).not.toBe(crossSlot);
  });

  test('clones sparse arrays in O(ownKeys) and preserves descriptors/accessors without invoking getters', () => {
    const pureSparse = new Array<unknown>(5_000_000);
    pureSparse[4_999_999] = { ok: true };
    const [outPure] = applyOptionDefaults([], undefined, [pureSparse]) as [
      unknown[],
    ];
    expect(outPure.length).toBe(5_000_000);
    expect(1 in outPure).toBe(false);
    expect(4_999_999 in outPure).toBe(true);
    expect(outPure[4_999_999]).toEqual({ ok: true });
    expect(outPure[4_999_999]).not.toBe(pureSparse[4_999_999]);

    const sparse = new Array<unknown>(5_000_000);
    sparse[4_999_999] = { ok: true };
    const extraSym = Symbol('arrSym');
    Object.defineProperty(sparse, 'tag', {
      value: 'sparse',
      enumerable: false,
      writable: false,
      configurable: true,
    });
    (sparse as unknown as Record<PropertyKey, unknown>)[extraSym] = 7;
    let getterCalls = 0;
    Object.defineProperty(sparse, 0, {
      get() {
        getterCalls++;
        return 'lazy';
      },
      enumerable: true,
      configurable: true,
    });

    const [outArr] = applyOptionDefaults([], undefined, [sparse]) as [
      unknown[] & Record<PropertyKey, unknown>,
    ];
    expect(getterCalls).toBe(0);
    expect(outArr.length).toBe(5_000_000);
    expect(1 in outArr).toBe(false);
    expect(4_999_999 in outArr).toBe(true);
    expect(outArr[4_999_999]).toEqual({ ok: true });
    expect(Object.getOwnPropertyDescriptor(outArr, 'tag')).toEqual({
      value: 'sparse',
      enumerable: false,
      writable: false,
      configurable: true,
    });
    expect(outArr[extraSym]).toBe(7);
    expect(outArr[0]).toBe('lazy');
    expect(getterCalls).toBe(1);

    // Plain object descriptor fidelity: non-enumerable, non-writable, and getters not invoked.
    let objGetterCalls = 0;
    const descSrc: Record<string, unknown> = {};
    Object.defineProperty(descSrc, 'lazy', {
      get() {
        objGetterCalls++;
        return 42;
      },
      enumerable: true,
      configurable: true,
    });
    Object.defineProperty(descSrc, 'hidden', {
      value: { nested: 1 },
      enumerable: false,
      writable: false,
      configurable: false,
    });
    const [outObj] = applyOptionDefaults([], undefined, [descSrc]) as [
      Record<string, unknown>,
    ];
    expect(objGetterCalls).toBe(0);
    expect(typeof Object.getOwnPropertyDescriptor(outObj, 'lazy')?.get).toBe(
      'function',
    );
    const hiddenDesc = Object.getOwnPropertyDescriptor(outObj, 'hidden');
    expect(hiddenDesc?.enumerable).toBe(false);
    expect(hiddenDesc?.writable).toBe(false);
    expect(hiddenDesc?.configurable).toBe(false);
    expect(hiddenDesc?.value).toEqual({ nested: 1 });
    expect(outObj.lazy).toBe(42);
    expect(objGetterCalls).toBe(1);
  });

  test('merges class-instance defaults and user instances, fills schema defaults safely, and preserves untouched instance methods', () => {
    const userRe = /bar/g;
    userRe.test('bar'); // advance lastIndex to 3
    const defaultRe = /foo/gi;
    defaultRe.test('foo'); // advance lastIndex to 3
    const defaultDate = Object.freeze(new Date('2025-01-01T00:00:00.000Z'));
    const userMap = new Map([['k', 1]]);

    // Non-colliding user RegExp (lastIndex reset to 0) and Map survive alongside
    // default Date and default RegExp (lastIndex preserved), matching ESLint 10.17.0.
    const mergedSpecial = applyOptionDefaults(
      [{ re: userRe, map: userMap }],
      undefined,
      [{ defRe: defaultRe, date: defaultDate }],
    ) as Array<{
      re: RegExp;
      defRe: RegExp;
      date: Date;
      map: Map<string, number>;
    }>;
    expect(mergedSpecial[0].re).toBeInstanceOf(RegExp);
    expect(mergedSpecial[0].re.source).toBe('bar');
    expect(mergedSpecial[0].re.flags).toBe('g');
    expect(mergedSpecial[0].re.lastIndex).toBe(0);
    expect(mergedSpecial[0].re.test('bar')).toBe(true);
    expect(userRe.lastIndex).toBe(3);
    expect(mergedSpecial[0].defRe).toBeInstanceOf(RegExp);
    expect(mergedSpecial[0].defRe.lastIndex).toBe(3);
    expect(mergedSpecial[0].date).toBeInstanceOf(Date);
    expect(mergedSpecial[0].date.toISOString()).toBe(
      '2025-01-01T00:00:00.000Z',
    );
    expect(mergedSpecial[0].map).toBeInstanceOf(Map);
    expect(mergedSpecial[0].map.get('k')).toBe(1);

    // Pure mutable default Date + RegExp (lastIndex === 0) are isolated via structuredClone.
    const zeroRe = /baz/g;
    const mutableDate = new Date('2025-01-01T00:00:00.000Z');
    const [clonedSpecial] = applyOptionDefaults([], undefined, [
      { re: zeroRe, date: mutableDate },
    ]) as [{ re: RegExp; date: Date }];
    expect(clonedSpecial.re).not.toBe(zeroRe);
    expect(clonedSpecial.date).not.toBe(mutableDate);
    expect(clonedSpecial.date.toISOString()).toBe('2025-01-01T00:00:00.000Z');

    // Direct JS caller class instance & nested Map override merge per ESLint 10.17.0
    // without mutating the caller's instance.
    class User {
      warn = false;
    }
    const callerUser = new User();
    const mergedUserInst = applyOptionDefaults(
      [callerUser],
      [
        {
          type: 'object',
          properties: {
            mode: { type: 'string', default: 'schema' },
            warn: { type: 'boolean' },
          },
        },
      ],
      [{ mode: 'preset', warn: true }],
    ) as Array<{ mode: string; warn: boolean }>;
    expect(mergedUserInst).toEqual([{ mode: 'preset', warn: false }]);
    expect('mode' in callerUser).toBe(false);

    const nestedMapOverride = applyOptionDefaults(
      [{ m: new Map([['b', 2]]) }],
      undefined,
      [{ m: { mode: 'preset', warn: true } }],
    );
    expect(nestedMapOverride).toEqual([{ m: { mode: 'preset', warn: true } }]);

    class Policy {
      #mode = 'strict';
      mode = 'strict';
      warn = true;
      sub = { level: 1 };
      isStrict(): boolean {
        return this.#mode === 'strict';
      }
    }

    // 1. Plain user override merges own fields of a class-backed default (ESLint parity).
    const sharedPolicy = new Policy();
    const overridden = applyOptionDefaults(
      [{ policy: { warn: false } }],
      undefined,
      [{ policy: sharedPolicy }],
    ) as Array<{
      policy: { mode: string; warn: boolean; sub: { level: number } };
    }>;
    expect(overridden[0].policy).not.toBe(sharedPolicy);
    expect(overridden[0].policy.mode).toBe('strict');
    expect(overridden[0].policy.warn).toBe(false);
    expect(sharedPolicy.warn).toBe(true);

    // 2. Untouched class instance retains prototype methods & private fields when no schema writes occur.
    const untouched = applyOptionDefaults([{ other: true }], undefined, [
      { policy: sharedPolicy, tags: ['a'], other: false },
    ]) as Array<{ policy: Policy; tags: string[]; other: boolean }>;
    expect(untouched[0].policy).toBe(sharedPolicy);
    expect(untouched[0].policy.isStrict()).toBe(true);
    untouched[0].tags.push('mutated');
    expect(untouched[0].other).toBe(true);

    // 3. Schema defaults inside an untouched class instance preserve the real
    //    receiver so methods reading `#private` fields keep working (matching ESLint).
    const policySchema = [
      {
        type: 'object',
        properties: {
          policy: {
            type: 'object',
            properties: {
              extra: { type: 'boolean', default: true },
              sub: {
                type: 'object',
                properties: {
                  nestedFlag: { type: 'string', default: 'filled' },
                },
              },
            },
          },
        },
      },
    ];
    for (const userOpts of [[], [{ other: true }]]) {
      const policy = new Policy();
      const filled = applyOptionDefaults(userOpts, policySchema, [
        { policy },
      ]) as Array<{
        policy: Policy & {
          extra?: boolean;
          sub: { level: number; nestedFlag?: string };
        };
      }>;
      expect(filled[0].policy).toBe(policy);
      expect(filled[0].policy.isStrict()).toBe(true);
      expect(filled[0].policy.extra).toBe(true);
      expect(filled[0].policy.sub).toEqual({
        level: 1,
        nestedFlag: 'filled',
      });
    }

    // 4. Non-enumerable default/user properties and symbol keys match ESLint.
    const hiddenDefault = Object.defineProperty({}, 'warn', {
      value: false,
      enumerable: false,
    });
    const mergedHidden = applyOptionDefaults([{ warn: true }], undefined, [
      hiddenDefault,
    ]) as Array<{ warn?: boolean }>;
    expect(mergedHidden[0].warn).toBe(true);

    const hiddenUser = Object.defineProperty({}, 'warn', {
      value: false,
      enumerable: false,
    });
    expect(
      applyOptionDefaults([hiddenUser], undefined, [{ warn: true }]),
    ).toEqual([{ warn: true }]);

    const marked = Symbol('marked');
    const colliding = Symbol('colliding');
    const symbolDefault = {
      [marked]: 'strict',
      [colliding]: { fromDef: 1, shared: 2 },
      nested: { flag: true },
    };
    for (const userOpts of [
      [],
      [{ warn: true, [colliding]: { fromUser: 3 } }],
    ]) {
      const mergedSym = applyOptionDefaults(userOpts, undefined, [
        symbolDefault,
      ]) as Array<Record<PropertyKey, unknown>>;
      expect(mergedSym[0][marked]).toBe('strict');
      expect(mergedSym[0].nested).toEqual({ flag: true });
      // structuredClone strips user symbol keys (matching ESLint v10), so the default symbol survives.
      expect(mergedSym[0][colliding]).toEqual({ fromDef: 1, shared: 2 });
    }
    // In the non-cloneable JS fallback, colliding enumerable user symbol takes user value verbatim.
    const mergedFallbackSym = applyOptionDefaults(
      [{ warn: true, cb: () => {}, [colliding]: { fromUser: 3 } }],
      undefined,
      [symbolDefault],
    ) as Array<Record<PropertyKey, unknown>>;
    expect(mergedFallbackSym[0][marked]).toBe('strict');
    expect(mergedFallbackSym[0][colliding]).toEqual({ fromUser: 3 });
    const frozenSymbolDefault = Object.freeze({ [marked]: 'strict' });
    const filledFrozenSym = applyOptionDefaults(
      [],
      [
        {
          type: 'object',
          properties: { added: { type: 'boolean', default: true } },
        },
      ],
      [frozenSymbolDefault],
    ) as Array<Record<PropertyKey, unknown>>;
    expect(filledFrozenSym[0][marked]).toBe('strict');
    expect(filledFrozenSym[0].added).toBe(true);
    expect('added' in frozenSymbolDefault).toBe(false);

    // 5. Transparent Proxy on BOTH default and user sides merges cleanly and
    //    fills schema defaults on the real Proxy receiver (matching ESLint).
    const proxyOverrideTarget = { mode: 'strict', warn: true };
    const proxyOverride = applyOptionDefaults(
      [{ policy: { warn: false } }],
      undefined,
      [{ policy: new Proxy(proxyOverrideTarget, {}) }],
    ) as Array<{ policy: { mode: string; warn: boolean } }>;
    expect(proxyOverride[0].policy).toEqual({ mode: 'strict', warn: false });
    expect(proxyOverrideTarget.warn).toBe(true);

    const userProxyMerged = applyOptionDefaults(
      [new Proxy({ warn: false }, {})],
      undefined,
      [{ mode: 'strict', warn: true }],
    ) as Array<{ mode: string; warn: boolean }>;
    expect(userProxyMerged[0]).toEqual({ mode: 'strict', warn: false });

    const proxySchemaTarget: { mode: string; warn: boolean; extra?: boolean } =
      { mode: 'strict', warn: true };
    const proxyPolicy = new Proxy(proxySchemaTarget, {});
    const proxySchemaFilled = applyOptionDefaults(
      [{ other: true }],
      [
        {
          type: 'object',
          properties: {
            policy: {
              type: 'object',
              properties: { extra: { type: 'boolean', default: true } },
            },
          },
        },
      ],
      [{ policy: proxyPolicy }],
    ) as Array<{
      policy: { mode: string; warn: boolean; extra?: boolean };
      other: boolean;
    }>;
    expect(proxySchemaFilled[0].policy).toBe(proxyPolicy);
    expect(proxySchemaFilled[0].policy.extra).toBe(true);
    expect(proxySchemaFilled[0].policy.mode).toBe('strict');

    // 6. Built-in objects (`Uint8Array`, `RegExp`) follow ESLint merge & schema fill.
    const defaultBytes = new Uint8Array([10, 20]);
    const overriddenBytes = applyOptionDefaults(
      [{ policy: { 1: 99 } }],
      undefined,
      [{ policy: defaultBytes }],
    ) as Array<{ policy: Record<string, number> }>;
    expect(overriddenBytes[0].policy).toEqual({ 0: 10, 1: 99 });
    expect([...defaultBytes]).toEqual([10, 20]);

    const defaultRegex = /abc/u;
    const filledRegex = applyOptionDefaults(
      [{ other: true }],
      [
        {
          type: 'object',
          properties: {
            policy: {
              type: 'object',
              properties: { warn: { type: 'boolean', default: true } },
            },
          },
        },
      ],
      [{ policy: defaultRegex }],
    ) as Array<{ policy: RegExp & { warn?: boolean } }>;
    expect(filledRegex[0].policy).toBeInstanceOf(RegExp);
    expect(filledRegex[0].policy.source).toBe('abc');
    expect(filledRegex[0].policy.flags).toBe('u');
    expect(filledRegex[0].policy.warn).toBe(true);
    expect('warn' in defaultRegex).toBe(false);
  });

  test('fills own undefined schema properties, guards __proto__/inherited prototypes, and handles CoW & cyclic graphs safely', () => {
    // 1. Own undefined filled (matching Ajv useDefaults), including nested defaults.
    const ownUndefSchema = [
      {
        type: 'object',
        properties: {
          a: { default: 1 },
          sub: {
            type: 'object',
            default: { x: 1 },
            properties: { y: { default: 2 } },
          },
        },
      },
    ];
    expect(
      applyOptionDefaults([{ a: undefined, sub: undefined }], ownUndefSchema),
    ).toEqual([{ a: 1, sub: { x: 1, y: 2 } }]);

    // 2. Schema __proto__ never pollutes Object.prototype or sets __proto__.
    const protoProps = JSON.parse(
      '{"__proto__":{"type":"object","default":{"evil":1},"properties":{"polluted":{"default":true}}},"ok":{"default":42}}',
    ) as Record<string, never>;
    const protoSchema = [{ type: 'object', properties: protoProps }];
    const [pOut] = applyOptionDefaults([{}], protoSchema) as [
      Record<string, unknown>,
    ];
    expect(pOut).toEqual({ ok: 42 });
    expect(Object.hasOwn(pOut, '__proto__')).toBe(false);
    expect(({} as Record<string, unknown>).evil).toBeUndefined();
    expect(({} as Record<string, unknown>).polluted).toBeUndefined();
    const [pNullOut] = applyOptionDefaults(
      [Object.create(null)],
      protoSchema,
    ) as [Record<string, unknown>];
    expect(Object.hasOwn(pNullOut, '__proto__')).toBe(false);
    expect(pNullOut.ok).toBe(42);

    // 3. Inherited prototype data property is never mutated by nested schema fill
    //    (both in defaultOptions preserving the prototype and normalized userOptions).
    const sharedProto = { nested: { inner: 1 } };
    const inheritedDef = Object.create(sharedProto) as Record<string, unknown>;
    const [inhDefOut] = applyOptionDefaults(
      [],
      [
        {
          type: 'object',
          properties: {
            nested: {
              type: 'object',
              default: { fromDef: true },
              properties: { leaked: { default: true } },
            },
            added: { default: 9 },
          },
        },
      ],
      [inheritedDef],
    ) as [Record<string, unknown>];
    expect(
      (sharedProto.nested as Record<string, unknown>).leaked,
    ).toBeUndefined();
    expect(Object.hasOwn(inhDefOut, 'nested')).toBe(false);
    expect(inhDefOut.added).toBe(9);

    const inheritedUser = Object.create(sharedProto) as Record<string, unknown>;
    applyOptionDefaults(
      [inheritedUser],
      [
        {
          type: 'object',
          properties: {
            nested: {
              type: 'object',
              default: { fromDef: true },
              properties: { leaked: { default: true } },
            },
          },
        },
      ],
    );
    expect(
      (sharedProto.nested as Record<string, unknown>).leaked,
    ).toBeUndefined();

    // 4. CoW on frozen/non-writable/getter-only plain object handles sibling writes
    //    without invoking untouched getters, and invokes checked getters at most once.
    let untouchedCalls = 0;
    let checkedCalls = 0;
    const cowBase: Record<string, unknown> = {};
    Object.defineProperty(cowBase, 'a', {
      value: undefined,
      writable: false,
      enumerable: true,
      configurable: false,
    });
    Object.defineProperty(cowBase, 'b', {
      get() {
        return undefined;
      },
      enumerable: true,
      configurable: false,
    });
    Object.defineProperty(cowBase, 'present', {
      get() {
        checkedCalls++;
        return 'keep';
      },
      enumerable: true,
      configurable: false,
    });
    Object.defineProperty(cowBase, 'untouched', {
      get() {
        untouchedCalls++;
        return 123;
      },
      enumerable: true,
      configurable: false,
    });
    Object.defineProperty(cowBase, 'hidden', {
      value: 'secret',
      enumerable: false,
      writable: false,
      configurable: false,
    });
    Object.freeze(cowBase);

    const [cowOut] = applyOptionDefaults(
      [],
      [
        {
          type: 'object',
          properties: {
            a: { default: 1 },
            b: { default: 2 },
            c: { default: 3 },
            present: { default: 'ignored' },
            untouched: { type: 'number' },
          },
        },
      ],
      [cowBase],
    ) as [Record<string, unknown>];
    expect(untouchedCalls).toBe(0);
    expect(checkedCalls).toBe(1);
    expect(cowOut.a).toBe(1);
    expect(cowOut.b).toBe(2);
    expect(cowOut.c).toBe(3);
    expect(cowOut.present).toBe('keep');
    expect(Object.getOwnPropertyDescriptor(cowOut, 'hidden')?.value).toBe(
      'secret',
    );
    expect(Object.getOwnPropertyDescriptor(cowOut, 'hidden')?.enumerable).toBe(
      false,
    );
    expect(cowOut.untouched).toBe(123);
    expect(untouchedCalls).toBe(1);
    expect('c' in cowBase).toBe(false);

    // 5. Plain object with getter-only returning frozen child CoWs both child and parent;
    //    class instance with #private field and own getter-only/non-writable frozen child never throws.
    const frozenChild = Object.freeze({ x: 1 });
    const plainHolder: Record<string, unknown> = {};
    Object.defineProperty(plainHolder, 'child', {
      get() {
        return frozenChild;
      },
      enumerable: true,
      configurable: false,
    });
    const [holderOut] = applyOptionDefaults(
      [],
      [
        {
          type: 'object',
          properties: {
            child: { type: 'object', properties: { y: { default: 2 } } },
          },
        },
      ],
      [plainHolder],
    ) as [{ child: { x: number; y: number } }];
    expect(holderOut.child).toEqual({ x: 1, y: 2 });
    expect('y' in frozenChild).toBe(false);

    class PrivateHolder {
      #secret = 'ok';
      getSecret(): string {
        return this.#secret;
      }
    }
    const inst = new PrivateHolder();
    Object.defineProperty(inst, 'child', {
      get() {
        return frozenChild;
      },
      enumerable: true,
      configurable: false,
    });
    Object.defineProperty(inst, 'ro', {
      value: frozenChild,
      writable: false,
      enumerable: true,
      configurable: false,
    });
    const [instOut] = applyOptionDefaults(
      [],
      [
        {
          type: 'object',
          properties: {
            child: { type: 'object', properties: { y: { default: 2 } } },
            ro: { type: 'object', properties: { y: { default: 2 } } },
            added: { default: true },
          },
        },
      ],
      [inst],
    ) as [PrivateHolder & { added?: boolean }];
    expect(instOut).toBe(inst);
    expect(instOut.getSecret()).toBe('ok');
    expect(instOut.added).toBe(true);
    expect('y' in frozenChild).toBe(false);

    // 6. Dual-cyclic merge and cyclic schema/data terminate cleanly.
    const uCyc: Record<string, unknown> = { fromUser: 1 };
    uCyc.self = uCyc;
    const dCyc: Record<string, unknown> = { fromDef: 2 };
    dCyc.self = dCyc;
    const cycSchema: Record<string, unknown> = {
      type: 'object',
      properties: { flag: { default: true } },
    };
    (cycSchema.properties as Record<string, unknown>).self = cycSchema;
    const [cycMerged] = applyOptionDefaults(
      [uCyc],
      [cycSchema as never],
      [dCyc],
    ) as [Record<string, unknown>];
    expect(cycMerged.fromUser).toBe(1);
    expect(cycMerged.fromDef).toBe(2);
    expect(cycMerged.flag).toBe(true);
    expect(cycMerged.self).toBe(cycMerged);
  });

  test('clones Node Buffers, sibling/resizable/detached binary views, and built-ins safely even with shadowed intrinsics', () => {
    const srcBytes = new Uint8Array([0, 1, 2]);
    const srcView = new DataView(srcBytes.buffer, 1);
    const srcBuf = new ArrayBuffer(4);
    new Uint8Array(srcBuf).set([9, 8, 7, 6]);
    const srcPrefix = Buffer.from('hi');

    const defaultOpts = [
      {
        bytes: srcBytes,
        view: srcView,
        buf: srcBuf,
      },
    ];
    type BinOpt = {
      bytes: Uint8Array;
      view: DataView;
      buf: ArrayBuffer;
    };

    for (const userOpts of [[], [{ other: true }]]) {
      const fileA = applyOptionDefaults(
        userOpts,
        undefined,
        defaultOpts,
      ) as BinOpt[];
      const fileB = applyOptionDefaults(
        userOpts,
        undefined,
        defaultOpts,
      ) as BinOpt[];

      expect(fileA[0].bytes.buffer).toBe(fileA[0].view.buffer);
      expect(fileA[0].bytes.buffer).not.toBe(srcBytes.buffer);
      expect(fileA[0].view.getUint8(0)).toBe(1);
      fileA[0].bytes[1] = 42;
      expect(fileA[0].view.getUint8(0)).toBe(42);

      expect(fileB[0].bytes.buffer).toBe(fileB[0].view.buffer);
      expect(fileB[0].bytes.buffer).not.toBe(fileA[0].bytes.buffer);
      expect(fileB[0].bytes[1]).toBe(1);
      expect(fileB[0].view.getUint8(0)).toBe(1);
      expect(srcBytes[1]).toBe(1);

      new Uint8Array(fileA[0].buf)[0] = 77;
      expect([...new Uint8Array(fileB[0].buf)]).toEqual([9, 8, 7, 6]);
    }

    // Node Buffer in defaultOptions stays a live Buffer (not degraded to Uint8Array).
    const [bufOut] = applyOptionDefaults([], undefined, [
      { prefix: srcPrefix },
    ]) as [{ prefix: Buffer }];
    expect(Buffer.isBuffer(bufOut.prefix)).toBe(true);
    expect(bufOut.prefix.readUInt16BE(0)).toBe(0x6869);

    // Detached ArrayBuffer + views return by identity without crashing.
    const dab = new ArrayBuffer(4);
    const dTa = new Uint8Array(dab);
    const dDv = new DataView(dab);
    structuredClone(dab, { transfer: [dab] });
    const [detOut] = applyOptionDefaults([], undefined, [
      { dab, dTa, dDv },
    ]) as [{ dab: ArrayBuffer; dTa: Uint8Array; dDv: DataView }];
    expect(detOut.dab).toBe(dab);
    expect(detOut.dTa).toBe(dTa);
    expect(detOut.dDv).toBe(dDv);

    // Resizable ArrayBuffer + length-tracking vs fixed views + shrunk-OOB views.
    type ResizableAb = ArrayBuffer & {
      readonly resizable: boolean;
      readonly maxByteLength: number;
      resize(newByteLength: number): void;
    };
    const ResizableCtor = ArrayBuffer as unknown as new (
      len: number,
      opts: { maxByteLength: number },
    ) => ResizableAb;
    const rab = new ResizableCtor(4, { maxByteLength: 16 });
    new Uint8Array(rab).set([10, 20, 30, 40]);
    const ltTa = new Uint8Array(rab, 1);
    const fxTa = new Uint8Array(rab, 1, 2);
    const ltDv = new DataView(rab, 1);
    const fxDv = new DataView(rab, 1, 2);
    const [resOut] = applyOptionDefaults([], undefined, [
      { rab, ltTa, fxTa, ltDv, fxDv },
    ]) as [
      {
        rab: ResizableAb;
        ltTa: Uint8Array;
        fxTa: Uint8Array;
        ltDv: DataView;
        fxDv: DataView;
      },
    ];
    expect(resOut.rab).not.toBe(rab);
    expect(resOut.rab.resizable).toBe(true);
    expect(resOut.rab.maxByteLength).toBe(16);
    expect(resOut.ltTa.buffer).toBe(resOut.rab);
    expect(resOut.fxTa.buffer).toBe(resOut.rab);
    expect(resOut.ltDv.buffer).toBe(resOut.rab);
    expect(resOut.fxDv.buffer).toBe(resOut.rab);
    resOut.rab.resize(8);
    expect(resOut.ltTa.length).toBe(7);
    expect(resOut.fxTa.length).toBe(2);
    expect(resOut.ltDv.byteLength).toBe(7);
    expect(resOut.fxDv.byteLength).toBe(2);
    expect(rab.byteLength).toBe(4);

    const oobBuf = new ResizableCtor(8, { maxByteLength: 16 });
    const oobTa = new Uint8Array(oobBuf, 4, 4);
    const oobBI = new BigInt64Array(oobBuf, 0, 1);
    const oobDv = new DataView(oobBuf, 4, 4);
    oobBuf.resize(2);
    const [oobOut] = applyOptionDefaults([], undefined, [
      { oobTa, oobBI, oobDv },
    ]) as [{ oobTa: Uint8Array; oobBI: BigInt64Array; oobDv: DataView }];
    expect(oobOut.oobTa).toBe(oobTa);
    expect(oobOut.oobBI).toBe(oobBI);
    expect(oobOut.oobDv).toBe(oobDv);

    // SharedArrayBuffer views preserved by identity.
    const sab = new SharedArrayBuffer(4);
    const sabView = new Int32Array(sab);
    sabView[0] = 77;
    const [sabOut] = applyOptionDefaults([], undefined, [{ sab, sabView }]) as [
      { sab: SharedArrayBuffer; sabView: Int32Array },
    ];
    expect(sabOut.sab).toBe(sab);
    expect(sabOut.sabView).toBe(sabView);

    // Shadowed prototype properties on built-ins never crash and extra own props survive.
    const shadU8 = new Uint8Array([1, 2, 3]);
    Object.defineProperties(shadU8, {
      constructor: { value: null, enumerable: true, configurable: true },
      BYTES_PER_ELEMENT: { value: 0, enumerable: true, configurable: true },
      buffer: { value: null, enumerable: true, configurable: true },
      byteOffset: { value: 999, enumerable: true, configurable: true },
      byteLength: { value: 999, enumerable: true, configurable: true },
      length: { value: 999, enumerable: true, configurable: true },
      copyWithin: {
        value: () => {
          throw new Error('shadowed');
        },
        enumerable: true,
        configurable: true,
      },
      extra: { value: { v: 1 }, enumerable: true, configurable: true },
    });
    const shadMap = new Map([['k', { a: 1 }]]);
    Object.defineProperty(shadMap, 'entries', {
      value: null,
      configurable: true,
    });
    Object.defineProperty(shadMap, 'forEach', {
      value: null,
      configurable: true,
    });
    let shadMapGetterCalls = 0;
    Object.defineProperty(shadMap, 'boom', {
      get() {
        shadMapGetterCalls++;
        return 1;
      },
      enumerable: true,
      configurable: true,
    });
    const shadSet = new Set([{ b: 2 }]);
    Object.defineProperty(shadSet, 'values', {
      value: null,
      configurable: true,
    });
    Object.defineProperty(shadSet, 'forEach', {
      value: null,
      configurable: true,
    });
    const shadDate = new Date(1700000000000);
    Object.defineProperty(shadDate, 'getTime', {
      value: () => {
        throw new Error('shadowed');
      },
      configurable: true,
    });
    (shadDate as unknown as Record<string, unknown>).tag = 'd1';
    const shadRe = /foo/gi;
    shadRe.lastIndex = 2;
    Object.defineProperty(shadRe, 'lastIndex', { writable: false });
    Object.defineProperty(shadRe, 'source', {
      value: 'FAKE',
      configurable: true,
    });
    Object.defineProperty(shadRe, 'flags', {
      value: 'u',
      configurable: true,
    });
    Object.defineProperty(shadRe, 'global', {
      value: false,
      configurable: true,
    });
    (shadRe as unknown as Record<string, unknown>).note = 're1';
    const shadAb = new ArrayBuffer(4);
    new Uint8Array(shadAb).set([5, 6, 7, 8]);
    Object.defineProperty(shadAb, 'constructor', {
      value: {
        [Symbol.species]() {
          throw new Error('species');
        },
      },
      configurable: true,
    });
    Object.defineProperty(shadAb, 'slice', { value: null, configurable: true });
    Object.defineProperty(shadAb, 'byteLength', {
      value: 999,
      configurable: true,
    });
    Object.defineProperty(shadAb, 'detached', {
      value: true,
      configurable: true,
    });
    const shadDv = new DataView(shadAb, 1, 2);
    Object.defineProperty(shadDv, 'buffer', {
      value: null,
      configurable: true,
    });
    Object.defineProperty(shadDv, 'byteOffset', {
      value: 999,
      configurable: true,
    });
    Object.defineProperty(shadDv, 'byteLength', {
      value: 999,
      configurable: true,
    });

    const [shadOut] = applyOptionDefaults([], undefined, [
      { shadU8, shadMap, shadSet, shadDate, shadRe, shadAb, shadDv },
    ]) as [
      {
        shadU8: Uint8Array & { extra: { v: number } };
        shadMap: Map<string, { a: number }>;
        shadSet: Set<{ b: number }>;
        shadDate: Date & { tag: string };
        shadRe: RegExp & { note: string };
        shadAb: ArrayBuffer;
        shadDv: DataView;
      },
    ];
    expect(shadMapGetterCalls).toBe(0);
    expect([...shadOut.shadU8]).toEqual([1, 2, 3]);
    expect(shadOut.shadU8.extra).toEqual({ v: 1 });
    expect(Map.prototype.get.call(shadOut.shadMap, 'k')).toEqual({ a: 1 });
    expect(shadOut.shadSet.size).toBe(1);
    expect(Date.prototype.getTime.call(shadOut.shadDate)).toBe(1700000000000);
    expect(shadOut.shadDate.tag).toBe('d1');
    expect(
      Object.getOwnPropertyDescriptor(RegExp.prototype, 'source')!.get!.call(
        shadOut.shadRe,
      ),
    ).toBe('foo');
    expect(
      Object.getOwnPropertyDescriptor(RegExp.prototype, 'global')!.get!.call(
        shadOut.shadRe,
      ),
    ).toBe(true);
    expect(shadOut.shadRe.lastIndex).toBe(2);
    expect(
      Object.getOwnPropertyDescriptor(shadOut.shadRe, 'lastIndex')?.writable,
    ).toBe(false);
    expect(shadOut.shadRe.note).toBe('re1');
    expect([...new Uint8Array(shadOut.shadAb)]).toEqual([5, 6, 7, 8]);
    expect(
      Object.getOwnPropertyDescriptor(DataView.prototype, 'buffer')!.get!.call(
        shadOut.shadDv,
      ),
    ).toBe(shadOut.shadAb);
    expect(shadOut.shadDv.getUint8(0)).toBe(6);

    // All 11 built-in TypedArray variants clone cleanly.
    const allViews = [
      new Int8Array([-1, 2]),
      new Uint8Array([1, 2]),
      new Uint8ClampedArray([0, 255]),
      new Int16Array([-100, 200]),
      new Uint16Array([100, 200]),
      new Int32Array([-1000, 2000]),
      new Uint32Array([1000, 2000]),
      new Float32Array([1.5, 2.5]),
      new Float64Array([1.25, 2.75]),
      new BigInt64Array([-1n, 2n]),
      new BigUint64Array([1n, 2n]),
    ];
    const [clonedViews] = applyOptionDefaults([], undefined, [allViews]) as [
      Array<ArrayBufferView & Iterable<unknown>>,
    ];
    for (let i = 0; i < allViews.length; i++) {
      expect(Object.getPrototypeOf(clonedViews[i])).toBe(
        Object.getPrototypeOf(allViews[i]),
      );
      expect(clonedViews[i]).not.toBe(allViews[i]);
      expect(clonedViews[i].buffer).not.toBe(allViews[i].buffer);
      expect([...clonedViews[i]]).toEqual([...allViews[i]]);
    }
  });

  test('handles diamond DAG/multi-edge cyclic schemas, deep frozen chains, read-only Proxies, single-read userOptions, and default: undefined', () => {
    // 1. Depth-30 diamond DAG + matching diamond schema runs in O(|V|*|S|), not O(2^30),
    //    and preserves diamond aliasing after CoW on the frozen leaf.
    let dagNode: Record<string, unknown> = Object.freeze({ leaf: true });
    let dagSchema: Record<string, unknown> = {
      type: 'object',
      properties: { filled: { default: 42 } },
    };
    for (let i = 0; i < 30; i++) {
      dagNode = Object.freeze({ left: dagNode, right: dagNode });
      dagSchema = {
        type: 'object',
        properties: { left: dagSchema, right: dagSchema },
      };
    }
    const [dagOut] = applyOptionDefaults(
      [],
      [dagSchema as never],
      [dagNode],
    ) as [Record<string, unknown>];
    let curDag = dagOut;
    for (let i = 0; i < 30; i++) {
      expect(curDag.left).toBe(curDag.right);
      curDag = curDag.left as Record<string, unknown>;
    }
    expect(curDag).toEqual({ leaf: true, filled: 42 });

    // Multi-edge cycle + frozen self-cycle where `self` precedes `flag` in schema keys.
    const frozenSelf: Record<string, unknown> = {};
    frozenSelf.self = frozenSelf;
    frozenSelf.alt = frozenSelf;
    Object.freeze(frozenSelf);
    const selfSchema: Record<string, unknown> = {
      type: 'object',
      properties: { self: null, alt: null, flag: { default: true } },
    };
    (selfSchema.properties as Record<string, unknown>).self = selfSchema;
    (selfSchema.properties as Record<string, unknown>).alt = selfSchema;
    const [selfOut] = applyOptionDefaults(
      [],
      [selfSchema as never],
      [frozenSelf],
    ) as [Record<string, unknown>];
    expect(selfOut).not.toBe(frozenSelf);
    expect(selfOut.flag).toBe(true);
    expect(selfOut.self).toBe(selfOut);
    expect(selfOut.alt).toBe(selfOut);
    expect('flag' in frozenSelf).toBe(false);

    // 2. Arbitrarily deep frozen chain (depth 1000) finishes in O(1) without stack overflow:
    //    frozen defaultOptions are retained by identity (preserving WeakMap lookups).
    let deepPure: Record<string, unknown> = Object.freeze({ leaf: 1 });
    for (let i = 0; i < 1000; i++) deepPure = Object.freeze({ next: deepPure });
    const pureWm = new WeakMap<object, string>([[deepPure, 'deep-hit']]);
    const [deepPureOut] = applyOptionDefaults([], undefined, [deepPure]) as [
      Record<string, unknown>,
    ];
    expect(deepPureOut).toBe(deepPure);
    expect(pureWm.get(deepPureOut)).toBe('deep-hit');

    let deepMut: Record<string, unknown> = { leaf: [] as number[] };
    for (let i = 0; i < 1000; i++) deepMut = Object.freeze({ next: deepMut });
    const [deepMutOut] = applyOptionDefaults([], undefined, [deepMut]) as [
      Record<string, unknown>,
    ];
    expect(deepMutOut).toBe(deepMut);

    // 3. Frozen / read-only Proxy in schema fill uses Reflect.set and never throws TypeError.
    const frozenProxy = new Proxy(Object.freeze({ mode: 'strict' }), {});
    const rejectSetProxy = new Proxy({ mode: 'strict' }, { set: () => false });
    const proxySchema = [
      {
        type: 'object',
        properties: {
          p1: { type: 'object', properties: { extra: { default: true } } },
          p2: { type: 'object', properties: { extra: { default: true } } },
        },
      },
    ];
    const [proxyOut] = applyOptionDefaults([], proxySchema, [
      { p1: frozenProxy, p2: rejectSetProxy },
    ]) as [{ p1: { mode: string }; p2: { mode: string } }];
    expect(proxyOut.p1).toBe(frozenProxy);
    expect(proxyOut.p2).toBe(rejectSetProxy);
    expect('extra' in proxyOut.p1).toBe(false);
    expect('extra' in proxyOut.p2).toBe(false);

    // 4. userOptions reads each slot once and never invokes userOptions.filter.
    let slot0Reads = 0;
    let slot1Reads = 0;
    const sharedObj = { k: 1 };
    const hostileUserOpts: unknown[] = new Array<unknown>(2);
    Object.defineProperty(hostileUserOpts, 0, {
      get() {
        slot0Reads++;
        return sharedObj;
      },
      enumerable: true,
    });
    Object.defineProperty(hostileUserOpts, 1, {
      get() {
        slot1Reads++;
        return sharedObj;
      },
      enumerable: true,
    });
    Object.defineProperty(hostileUserOpts, 'filter', {
      value: () => {
        throw new Error('must not call filter');
      },
    });
    const hostileOut = applyOptionDefaults(
      hostileUserOpts,
      undefined,
    ) as Array<{ k: number }>;
    expect(slot0Reads).toBe(1);
    expect(slot1Reads).toBe(1);
    expect(hostileOut[0]).toBe(hostileOut[1]);
    expect(hostileOut[0]).not.toBe(sharedObj);

    // 5. Schema `{ default: undefined }` does not materialize an own property (Ajv parity).
    const [undefDefOut] = applyOptionDefaults(
      [{}],
      [
        {
          type: 'object',
          properties: {
            a: { default: undefined },
            b: { default: null },
            c: { default: 1 },
          },
        },
      ],
    ) as [Record<string, unknown>];
    expect(Object.hasOwn(undefDefOut, 'a')).toBe(false);
    expect(undefDefOut).toEqual({ b: null, c: 1 });
  });

  test('preserves ArrayBuffer->view back-reference cycles and exact resizable length-tracking vs fixed-length views', () => {
    // 1. Extra custom property on ArrayBuffer retains references safely without crashing.
    const cycAb = new ArrayBuffer(4);
    new Uint8Array(cycAb).set([1, 2, 3, 4]);
    const cycTa = new Uint8Array(cycAb);
    (cycAb as unknown as Record<string, unknown>).view = cycTa;
    const [cycTaOut] = applyOptionDefaults([], undefined, [cycTa]) as [
      Uint8Array & { buffer: ArrayBuffer & { view: Uint8Array } },
    ];
    expect(cycTaOut).toBe(cycTa);
    expect(cycTaOut.buffer.view).toBe(cycTaOut);
    expect([...cycTaOut]).toEqual([1, 2, 3, 4]);

    // 2. Exact length-tracking vs fixed-length detection on resizable ArrayBuffer
    //    even when `byteOffset + byteLength === buf.byteLength` (TypedArray, DataView, and at maxByteLength).
    type ResizableAb = ArrayBuffer & {
      readonly resizable: boolean;
      readonly maxByteLength: number;
      resize(newByteLength: number): void;
    };
    const ResizableCtor = ArrayBuffer as unknown as new (
      len: number,
      opts: { maxByteLength: number },
    ) => ResizableAb;

    const rab = new ResizableCtor(4, { maxByteLength: 16 });
    new Uint8Array(rab).set([10, 20, 30, 40]);
    const ltTa = new Uint8Array(rab, 1);
    const fxTa = new Uint8Array(rab, 1, 3); // exact end match, but fixed!
    const ltDv = new DataView(rab, 1);
    const fxDv = new DataView(rab, 1, 3); // exact end match, but fixed!

    const [resOut] = applyOptionDefaults([], undefined, [
      { rab, ltTa, fxTa, ltDv, fxDv },
    ]) as [
      {
        rab: ResizableAb;
        ltTa: Uint8Array;
        fxTa: Uint8Array;
        ltDv: DataView;
        fxDv: DataView;
      },
    ];
    expect(resOut.rab).not.toBe(rab);
    resOut.rab.resize(8);
    expect(resOut.ltTa.length).toBe(7);
    expect(resOut.fxTa.length).toBe(3);
    expect(resOut.ltDv.byteLength).toBe(7);
    expect(resOut.fxDv.byteLength).toBe(3);
    expect(rab.byteLength).toBe(4);

    // At maxByteLength (shrink verifies native structuredClone preserves tracking bit).
    const rabMax = new ResizableCtor(1, { maxByteLength: 1 });
    const ltMaxTa = new Uint8Array(rabMax, 0);
    const fxMaxTa = new Uint8Array(rabMax, 0, 1);
    const [maxOut] = applyOptionDefaults([], undefined, [
      { rabMax, ltMaxTa, fxMaxTa },
    ]) as [
      {
        rabMax: ResizableAb;
        ltMaxTa: Uint8Array;
        fxMaxTa: Uint8Array;
      },
    ];
    expect(maxOut.rabMax).not.toBe(rabMax);
    maxOut.rabMax.resize(0);
    expect(() => maxOut.ltMaxTa.copyWithin(0, 0, 0)).not.toThrow();
    expect(() => maxOut.fxMaxTa.copyWithin(0, 0, 0)).toThrow(TypeError);
  });

  test('isolates class-instance schema defaults, invokes prototype setters/getters, handles 5000-level defaults without RangeError, and isolates sibling [u,u]+[d,d] slots', () => {
    // Review #1: Schema default class instance never leaks across files.
    class Preset {
      allow: string[] = [];
    }
    const preset = new Preset();
    const presetSchema = [
      {
        type: 'object',
        properties: { preset: { type: 'object', default: preset } },
      },
    ];
    const [f1] = applyOptionDefaults([{}], presetSchema) as [
      { preset: { allow: string[] } },
    ];
    expect(f1.preset.allow).toEqual([]);
    f1.preset.allow.push('file1');
    const [f2] = applyOptionDefaults([{}], presetSchema) as [
      { preset: { allow: string[] } },
    ];
    expect(f2.preset.allow).toEqual([]);
    expect(preset.allow).toEqual([]);

    // Review #2: Prototype setter receives default, copying setter gets nested
    // defaults applied to the stored value, and prototype getter nested object fills.
    class Options {
      #mode: string | undefined;
      #nested: Record<string, unknown> | undefined;
      get mode(): string | undefined {
        return this.#mode;
      }
      set mode(v: string | undefined) {
        this.#mode = v;
      }
      get nested(): Record<string, unknown> | undefined {
        return this.#nested;
      }
      set nested(v: Record<string, unknown> | undefined) {
        this.#nested = v ? { ...v, copied: true } : v;
      }
    }
    const optSchema = [
      {
        type: 'object',
        properties: {
          mode: { type: 'string', default: 'allow' },
          nested: {
            type: 'object',
            default: { a: 1 },
            properties: { b: { type: 'number', default: 2 } },
          },
        },
      },
    ];
    const [optOut] = applyOptionDefaults([], optSchema, [new Options()]) as [
      Options,
    ];
    expect(optOut.mode).toBe('allow');
    expect(optOut.nested).toEqual({ a: 1, copied: true, b: 2 });

    class OptionsWithNested {
      #nested: Record<string, unknown> = { a: 1 };
      get nested(): Record<string, unknown> {
        return this.#nested;
      }
    }
    const [nestedGetterOut] = applyOptionDefaults(
      [],
      [
        {
          type: 'object',
          properties: {
            nested: {
              type: 'object',
              properties: { b: { type: 'number', default: 2 } },
            },
          },
        },
      ],
      [new OptionsWithNested()],
    ) as [OptionsWithNested];
    expect(nestedGetterOut.nested).toEqual({ a: 1, b: 2 });

    // Review #3: 5,000-level deep plugin defaults do not throw RangeError (matching ESLint v10).
    let deepRoot: Record<string, unknown> = { ok: true };
    for (let i = 0; i < 5000; i++) deepRoot = { next: deepRoot };
    const [deepCloned] = applyOptionDefaults(
      [],
      [{ type: 'object' }],
      [deepRoot],
    ) as [Record<string, unknown>];
    let cur = deepCloned;
    for (let i = 0; i < 5000; i++) cur = cur.next as Record<string, unknown>;
    expect(cur.ok).toBe(true);

    // Review #5: Two slots [u, u] + [d, d] receive independent merges ['a', 'b'].
    const sharedD = {};
    const sharedU = {};
    const twoSlotSchema = [
      {
        type: 'object',
        properties: { mode: { type: 'string', default: 'a' } },
      },
      {
        type: 'object',
        properties: { mode: { type: 'string', default: 'b' } },
      },
    ];
    const twoSlotOut = applyOptionDefaults([sharedU, sharedU], twoSlotSchema, [
      sharedD,
      sharedD,
    ]) as Array<{ mode: string }>;
    expect(twoSlotOut[0]).not.toBe(twoSlotOut[1]);
    expect(twoSlotOut.map((o) => o.mode)).toEqual(['a', 'b']);

    // Review #6: User RegExp /x/g with lastIndex = 1 resets to 0 on normalization.
    const uRe = /x/g;
    expect(uRe.test('x')).toBe(true);
    expect(uRe.lastIndex).toBe(1);
    const [reOut] = applyOptionDefaults([{ r: uRe }], undefined) as [
      { r: RegExp },
    ];
    expect(reOut.r.lastIndex).toBe(0);
    expect(reOut.r.test('x')).toBe(true);
    expect(uRe.lastIndex).toBe(1);

    // Sibling properties sharing the same user/default objects receive independent merges.
    const sibD = {};
    const sibU = {};
    const modeSchema = (value: string) => ({
      type: 'object',
      properties: { mode: { type: 'string', default: value } },
    });
    const [sibOut] = applyOptionDefaults(
      [{ left: sibU, right: sibU }],
      [
        {
          type: 'object',
          properties: { left: modeSchema('a'), right: modeSchema('b') },
        },
      ],
      [{ left: sibD, right: sibD }],
    ) as [{ left: { mode: string }; right: { mode: string } }];
    expect(sibOut.left).not.toBe(sibOut.right);
    expect([sibOut.left.mode, sibOut.right.mode]).toEqual(['a', 'b']);

    // Regression 2: SharedArrayBuffer, Error, and built-in subclasses in userOptions survive intact.
    class MyMap extends Map<string, number> {}
    class MyDate extends Date {}
    class MyUint8Array extends Uint8Array {}
    const userSab = new SharedArrayBuffer(4);
    new Int32Array(userSab)[0] = 42;
    const userErr = new TypeError('boom');
    const userSubMap = new MyMap([['a', 1]]);
    const userSubDate = new MyDate('2026-01-01T00:00:00.000Z');
    const userSubTa = new MyUint8Array([7, 8]);
    const [subOut] = applyOptionDefaults(
      [
        {
          sab: userSab,
          err: userErr,
          map: userSubMap,
          date: userSubDate,
          ta: userSubTa,
        },
      ],
      undefined,
    ) as [
      {
        sab: SharedArrayBuffer;
        err: Error;
        map: Map<string, number>;
        date: Date;
        ta: Uint8Array;
      },
    ];
    expect(subOut.sab).toBeInstanceOf(SharedArrayBuffer);
    expect(new Int32Array(subOut.sab)[0]).toBe(42);
    new Int32Array(subOut.sab)[0] = 99;
    expect(new Int32Array(userSab)[0]).toBe(99);
    expect(subOut.err).toBeInstanceOf(TypeError);
    expect(subOut.err.message).toBe('boom');
    expect(subOut.err).not.toBe(userErr);
    expect(subOut.map).toBeInstanceOf(Map);
    expect(subOut.map.get('a')).toBe(1);
    expect(subOut.date).toBeInstanceOf(Date);
    expect(subOut.date.toISOString()).toBe('2026-01-01T00:00:00.000Z');
    expect(subOut.ta).toBeInstanceOf(Uint8Array);
    expect([...subOut.ta]).toEqual([7, 8]);

    // Regression 3: Virtual Proxy with has/get traps keeps virtual values and fills nested defaults.
    const virtualNested: Record<string, unknown> = { a: 1 };
    const virtualProxy = new Proxy(
      {},
      {
        has: (_t, prop) => prop === 'mode' || prop === 'nested',
        get: (_t, prop) =>
          prop === 'mode'
            ? 'strict'
            : prop === 'nested'
              ? virtualNested
              : undefined,
      },
    );
    const [vpOut] = applyOptionDefaults(
      [],
      [
        {
          type: 'object',
          properties: {
            mode: { type: 'string', default: 'loose' },
            nested: {
              type: 'object',
              properties: { b: { type: 'number', default: 2 } },
            },
          },
        },
      ],
      [virtualProxy],
    ) as [{ mode: string; nested: Record<string, unknown> }];
    expect(vpOut).toBe(virtualProxy);
    expect(vpOut.mode).toBe('strict');
    expect(vpOut.nested).toEqual({ a: 1, b: 2 });

    // Schema defaults materialize as independent JSON values (matching ESLint v10 Ajv).
    const nullSchemaDef = Object.assign(
      Object.create(null) as Record<string, unknown>,
      { k: [1] },
    );
    const bufSchemaDef = Buffer.from('ok');
    const [sdOut] = applyOptionDefaults(
      [{}],
      [
        {
          type: 'object',
          properties: {
            map: { type: 'object', default: nullSchemaDef },
            buf: { type: 'object', default: bufSchemaDef },
            obj: { type: 'object', default: { a: undefined, b: 1 } },
            arr: { type: 'array', default: [undefined, 1] },
          },
        },
      ],
    ) as [
      {
        map: { k: number[] };
        buf: { type: string; data: number[] };
        obj: Record<string, unknown>;
        arr: unknown[];
      },
    ];
    expect(Object.getPrototypeOf(sdOut.map)).toBe(Object.prototype);
    expect(sdOut.map).toEqual({ k: [1] });
    expect(sdOut.map.k).not.toBe(nullSchemaDef.k);
    expect(Buffer.isBuffer(sdOut.buf)).toBe(false);
    expect(sdOut.buf).toEqual({ type: 'Buffer', data: [111, 107] });
    expect(Object.hasOwn(sdOut.obj, 'a')).toBe(false);
    expect(sdOut.obj).toEqual({ b: 1 });
    expect(sdOut.arr).toEqual([null, 1]);

    // Non-JSON top-level schema defaults and `toJSON() => undefined` match ESLint v10 Ajv
    // without leaking mutable backing objects across files.
    const toJsonUndefDef = {
      mutable: [] as string[],
      toJSON() {
        return undefined;
      },
    };
    const [nonJsonOut] = applyOptionDefaults(
      [{}],
      [
        {
          type: 'object',
          properties: {
            dropped: { default: toJsonUndefDef },
            nan: { default: Number.NaN },
            inf: { default: Number.POSITIVE_INFINITY },
            negZero: { default: -0 },
            fn: { default: () => 1 },
            sym: { default: Symbol('s') },
          },
        },
      ],
    ) as [Record<string, unknown>];
    expect(Object.hasOwn(nonJsonOut, 'dropped')).toBe(true);
    expect(nonJsonOut.dropped).toBeUndefined();
    expect(nonJsonOut.nan).toBeNull();
    expect(nonJsonOut.inf).toBeNull();
    expect(Object.is(nonJsonOut.negZero, 0)).toBe(true);
    expect(Object.hasOwn(nonJsonOut, 'fn')).toBe(true);
    expect(nonJsonOut.fn).toBeUndefined();
    expect(Object.hasOwn(nonJsonOut, 'sym')).toBe(true);
    expect(nonJsonOut.sym).toBeUndefined();
  });

  test('matches ESLint v10 native cloning for getters, sibling setters, retained class references, and Error.cause', () => {
    // 1. Schema default getter closing over a backing array isolates each file.
    const schemaBacking: string[] = [];
    const schemaPreset = {
      get allow() {
        return schemaBacking;
      },
    };
    const getterSchema = [
      {
        type: 'object',
        properties: {
          preset: { type: 'object', default: schemaPreset },
        },
      },
    ];
    const [fileA] = applyOptionDefaults([{}], getterSchema) as [
      { preset: { allow: string[] } },
    ];
    const lenA = fileA.preset.allow.length;
    fileA.preset.allow.push('a');
    const [fileB] = applyOptionDefaults([{}], getterSchema) as [
      { preset: { allow: string[] } },
    ];
    const lenB = fileB.preset.allow.length;
    fileB.preset.allow.push('b');
    expect([lenA, lenB]).toEqual([0, 0]);
    expect(schemaBacking).toEqual([]);

    // 2. Sibling setter replacing `this.nested` receives nested defaults in Pass 2.
    class RedirectOptions {
      nested: Record<string, unknown> = {};
      #enabled: boolean | undefined;
      get enabled() {
        return this.#enabled;
      }
      set enabled(flag: boolean | undefined) {
        this.#enabled = flag;
        this.nested = { flag };
      }
    }
    const redirectSchema = [
      {
        type: 'object',
        properties: {
          nested: {
            type: 'object',
            default: {},
            properties: { mode: { type: 'string', default: 'ok' } },
          },
          enabled: { type: 'boolean', default: true },
        },
      },
    ];
    const [redirectOut] = applyOptionDefaults([], redirectSchema, [
      new RedirectOptions(),
    ]) as [RedirectOptions];
    expect(redirectOut.nested).toEqual({ flag: true, mode: 'ok' });

    // 3. Direct JS user option getters and frozen lists produce isolated writable data
    //    via native structuredClone, and a non-cloneable sibling slot still clones cloneable slots.
    const userBacking: string[] = [];
    const userOpt = {
      get allow() {
        return userBacking;
      },
      list: Object.freeze(['b', 'a']),
    };
    const [uA] = applyOptionDefaults([userOpt], undefined) as [
      { allow: string[]; list: string[] },
    ];
    const uLenA = uA.allow.length;
    uA.allow.push('a');
    expect(uA.list.sort()).toEqual(['a', 'b']);

    const [uB] = applyOptionDefaults([userOpt], undefined) as [
      { allow: string[]; list: string[] },
    ];
    const uLenB = uB.allow.length;
    uB.allow.push('b');
    expect([uLenA, uLenB]).toEqual([0, 0]);
    expect(userBacking).toEqual([]);
    expect(userOpt.list).toEqual(['b', 'a']);

    const fnSlot = { cb: () => 'ok' };
    const [clonedSlot, keptFnSlot] = applyOptionDefaults(
      [userOpt, fnSlot],
      undefined,
    ) as [{ allow: string[]; list: string[] }, typeof fnSlot];
    expect(clonedSlot.list.sort()).toEqual(['a', 'b']);
    expect(keptFnSlot).toBe(fnSlot);

    // 4a. Default options sharing an object between a retained class instance and a
    //     sibling property preserve reference identity (matching ESLint v10).
    for (const userOpts of [[], [{ extra: true }]]) {
      const shared: Record<string, unknown> = {};
      const sharedBuf = new ArrayBuffer(2);
      class Holder {
        item = shared;
        view = new Uint8Array(sharedBuf);
      }
      const holderSchema = [
        {
          type: 'object',
          properties: {
            ref: {
              type: 'object',
              properties: { mode: { type: 'string', default: 'ok' } },
            },
          },
        },
      ];
      const [hOut] = applyOptionDefaults(userOpts, holderSchema, [
        { ref: shared, buf: sharedBuf, holder: new Holder() },
      ]) as [
        {
          ref: Record<string, unknown>;
          buf: ArrayBuffer;
          holder: Holder;
        },
      ];
      expect(hOut.ref).toBe(hOut.holder.item);
      expect(hOut.ref.mode).toBe('ok');
      expect(hOut.holder.item.mode).toBe('ok');
      expect(hOut.buf).toBe(hOut.holder.view.buffer);
    }

    // 4b. User options with Error({ cause }) preserve shared identity via structuredClone.
    const detail = { token: 42 };
    const err = new TypeError('message', { cause: detail });
    const [errOut] = applyOptionDefaults([{ detail, err }], undefined) as [
      { detail: { token: number }; err: TypeError },
    ];
    expect(errOut.err).toBeInstanceOf(TypeError);
    expect(errOut.err).not.toBe(err);
    expect(errOut.detail).not.toBe(detail);
    expect(errOut.err.cause).toBe(errOut.detail);
    expect(errOut.detail.token).toBe(42);

    // 5. `defaultOptions` carrying a shadowed `slice` property never throws.
    const shadowedDefault = Object.assign([{ mode: 'default' }], {
      slice: 'tag',
    });
    expect(applyOptionDefaults([], undefined, shadowedDefault)).toEqual([
      { mode: 'default' },
    ]);

    // 6. Direct JS `userOptions` with non-enumerable positional slot or sparse hole
    //    match ESLint v10 positional copy semantics while preserving cross-slot aliases.
    const nonEnumUser = Object.defineProperty([], 0, {
      value: { mode: 'user' },
      enumerable: false,
    });
    expect(
      applyOptionDefaults(nonEnumUser, undefined, [{ mode: 'default' }]),
    ).toEqual([{ mode: 'user' }]);

    // eslint-disable-next-line no-sparse-arrays
    const sparseUser = [, 5];
    const sparseOut = applyOptionDefaults(sparseUser, undefined);
    expect(Object.hasOwn(sparseOut, 0)).toBe(true);
    expect(sparseOut).toEqual([undefined, 5]);

    const aliased = { k: 1 };
    const aliasedNonEnum = Object.defineProperties([], {
      0: { value: aliased, enumerable: false },
      1: { value: aliased, enumerable: true },
    });
    const aliasedOut = applyOptionDefaults(aliasedNonEnum, undefined) as Array<{
      k: number;
    }>;
    expect(aliasedOut[0]).toBe(aliasedOut[1]);
    expect(aliasedOut[0]).not.toBe(aliased);

    // 7. `mergeDefault` matches ESLint v10 `deepMergeObjects` getter read order
    //    (spread first, then revisit overlapping string keys reading default then user),
    //    and lazily reads later default positions after earlier getters finish merging.
    let nestedReads = 0;
    const getterDefault = {
      get nested() {
        return { mode: ++nestedReads === 1 ? 'first' : 'second' };
      },
    };
    expect(
      applyOptionDefaults([{ nested: { enabled: false } }], undefined, [
        getterDefault,
      ]),
    ).toEqual([{ nested: { mode: 'second', enabled: false } }]);

    const mutatingDefaults: unknown[] = [
      {
        get mode() {
          mutatingDefaults[1] = 'strict';
          return 'manual';
        },
      },
      'loose',
    ];
    expect(
      applyOptionDefaults(
        [{}],
        [{ type: 'object' }, { type: 'string' }],
        mutatingDefaults,
      ),
    ).toEqual([{ mode: 'manual' }, 'strict']);

    // 8. Connected-component tainting isolates disjoint mutable slots while preserving
    //    aliases among clean slots and shared references into retained class instances.
    const a = { count: 0 };
    const frozenSibling = Object.freeze({ name: 'strict' });
    const [a0, a1, f2] = applyOptionDefaults([], undefined, [
      a,
      a,
      frozenSibling,
    ]) as [{ count: number }, { count: number }, object];
    expect(a0).toBe(a1);
    expect(a0).not.toBe(a);
    expect(f2).toBe(frozenSibling);

    const holderShared: Record<string, unknown> = {};
    class CrossSlotHolder {
      item = holderShared;
    }
    const [hSlot, refSlot] = applyOptionDefaults(
      [],
      [
        { type: 'object' },
        {
          type: 'object',
          properties: {
            ref: {
              type: 'object',
              properties: { mode: { type: 'string', default: 'ok' } },
            },
          },
        },
      ],
      [new CrossSlotHolder(), { ref: holderShared }],
    ) as [CrossSlotHolder, { ref: Record<string, unknown> }];
    expect(refSlot.ref).toBe(hSlot.item);
    expect(hSlot.item.mode).toBe('ok');

    // 9. Schema defaults are captured once per RuleSchemaEntry (matching ESLint's cached
    //    compiled Ajv validator) while still delivering independent copies per file.
    let dynamicMode = 'strict';
    const dynamicPreset = {
      mode: dynamicMode,
      toJSON() {
        return { mode: dynamicMode };
      },
    };
    const cachedSchema = [
      {
        type: 'object',
        properties: {
          preset: { type: 'object', default: dynamicPreset },
        },
      },
    ];
    const [sFile1] = applyOptionDefaults([{}], cachedSchema) as [
      { preset: { mode: string } },
    ];
    dynamicMode = 'relaxed';
    const [sFile2] = applyOptionDefaults([{}], cachedSchema) as [
      { preset: { mode: string } },
    ];
    expect(sFile1.preset).toEqual({ mode: 'strict' });
    expect(sFile2.preset).toEqual({ mode: 'strict' });
    expect(sFile1.preset).not.toBe(sFile2.preset);
    sFile1.preset.mode = 'mutated';
    expect(sFile2.preset.mode).toBe('strict');

    // 10. Unified lazy-mode deferred batch cloning & sparse holes preserve cross-slot
    //     aliasing and Holder tainting across array getters and side-effecting slots.
    const sh1 = { v: 1 };
    class LazyHolder {
      item = sh1;
    }
    const sparseDefault = new Array<unknown>(3);
    sparseDefault[1] = { ref: sh1 };
    sparseDefault[2] = new LazyHolder();
    const [sp0, sp1, sp2] = applyOptionDefaults(
      [],
      undefined,
      sparseDefault,
    ) as [undefined, { ref: typeof sh1 }, LazyHolder];
    expect(sp0).toBeUndefined();
    expect(sp1.ref).toBe(sp2.item);

    const sh2 = { v: 2 };
    class GetterSlotHolder {
      item = sh2;
    }
    const arrGetterDefaults: unknown[] = new Array<unknown>(3);
    Object.defineProperty(arrGetterDefaults, 0, {
      get: () => 'from-getter',
      enumerable: true,
      configurable: true,
    });
    arrGetterDefaults[1] = { ref: sh2 };
    arrGetterDefaults[2] = new GetterSlotHolder();
    const [ag0, ag1, ag2] = applyOptionDefaults(
      [],
      undefined,
      arrGetterDefaults,
    ) as [string, { ref: typeof sh2 }, GetterSlotHolder];
    expect(ag0).toBe('from-getter');
    expect(ag1.ref).toBe(ag2.item);

    const sh3 = { v: 3 };
    const [g0, g1, g2] = applyOptionDefaults([], undefined, [
      {
        get mode() {
          return 'm';
        },
      },
      sh3,
      sh3,
    ]) as [{ mode: string }, typeof sh3, typeof sh3];
    expect(g0.mode).toBe('m');
    expect(g1).toBe(g2);

    const sh4 = { v: 4 };
    const dynDef: unknown[] = [
      {
        get mode() {
          dynDef[1] = { ref: sh4 };
          return 'm';
        },
      },
      {},
      { ref: sh4 },
    ];
    const [d0, d1, d2] = applyOptionDefaults(
      [{}, { extra: 2 }],
      undefined,
      dynDef,
    ) as [
      { mode: string },
      { ref: typeof sh4; extra: number },
      { ref: typeof sh4 },
    ];
    expect(d0).toEqual({ mode: 'm' });
    expect(d1.extra).toBe(2);
    expect(d1.ref).toBe(d2.ref);

    // Retained getter or Proxy preserves shared object identity even with omitted userOptions.
    for (const firstSlot of [
      (shared: Record<string, unknown>) => ({
        get preset() {
          return shared;
        },
      }),
      (shared: Record<string, unknown>) => new Proxy({ preset: shared }, {}),
    ]) {
      const shOmit: Record<string, unknown> = {};
      const omitSchema = [
        { type: 'object' },
        {
          type: 'object',
          properties: { mode: { type: 'string', default: 'strict' } },
        },
      ];
      const [omitA, omitB] = applyOptionDefaults([], omitSchema, [
        firstSlot(shOmit),
        shOmit,
      ]) as [{ preset: Record<string, unknown> }, Record<string, unknown>];
      expect(omitA.preset).toBe(omitB);
      expect(omitA.preset.mode).toBe('strict');
      expect(omitB.mode).toBe('strict');
    }

    const sh5 = { v: 5 };
    const [gm0, gm1] = applyOptionDefaults([{}], undefined, [
      {
        get a() {
          return sh5;
        },
      },
      sh5,
    ]) as [{ a: typeof sh5 }, typeof sh5];
    expect(gm0.a).toBe(gm1);

    // Later getter cannot retroactively alter an earlier option merge (ESLint index order).
    const firstOrder = { mode: 'strict' };
    const [ord0, ord1] = applyOptionDefaults(
      [{}, {}],
      [{ type: 'object' }, { type: 'object' }],
      [
        firstOrder,
        {
          get label() {
            firstOrder.mode = 'loose';
            return 'B';
          },
        },
      ],
    ) as [{ mode: string }, { label: string }];
    expect(ord0.mode).toBe('strict');
    expect(ord1.label).toBe('B');

    // Per-rule schema default cache isolates different rules sharing a schema/field
    // and captures defaults on first validation even when File A passes empty options.
    let ruleMode = 'strict';
    const sharedField = {
      type: 'object',
      default: {
        toJSON() {
          return { mode: ruleMode };
        },
      },
    };
    const sharedSchema = [
      { type: 'object', properties: { preset: sharedField } },
    ];
    const ruleOwnerA = {};
    const ruleOwnerB = {};
    const ruleOwnerEmpty = {};

    const [ra1] = applyOptionDefaults(
      [{}],
      sharedSchema,
      undefined,
      false,
      false,
      ruleOwnerA,
    ) as [{ preset: { mode: string } }];
    // Empty first validation on ruleOwnerEmpty still captures 'strict'.
    expect(
      applyOptionDefaults(
        [],
        sharedSchema,
        undefined,
        false,
        false,
        ruleOwnerEmpty,
      ),
    ).toEqual([]);

    ruleMode = 'loose';

    const [ra2] = applyOptionDefaults(
      [{}],
      sharedSchema,
      undefined,
      false,
      false,
      ruleOwnerA,
    ) as [{ preset: { mode: string } }];
    const [rb1] = applyOptionDefaults(
      [{}],
      sharedSchema,
      undefined,
      false,
      false,
      ruleOwnerB,
    ) as [{ preset: { mode: string } }];
    const [re2] = applyOptionDefaults(
      [{}],
      sharedSchema,
      undefined,
      false,
      false,
      ruleOwnerEmpty,
    ) as [{ preset: { mode: string } }];
    expect(ra1.preset.mode).toBe('strict');
    expect(ra2.preset.mode).toBe('strict');
    expect(ra2.preset).not.toBe(ra1.preset);
    expect(rb1.preset.mode).toBe('loose');
    expect(re2.preset.mode).toBe('strict');

    // Dynamic `get schema()` returning fresh schema objects per call reuses the
    // cached schema captured on first validation for the same rule owner.
    let dynMode = 'strict';
    const dynOwner = {};
    const makeDynSchema = () => [
      {
        type: 'object',
        properties: {
          preset: {
            type: 'object',
            default: {
              toJSON() {
                return { mode: dynMode };
              },
            },
          },
        },
      },
    ];
    const [dyn1] = applyOptionDefaults(
      [{}],
      makeDynSchema(),
      undefined,
      false,
      false,
      dynOwner,
    ) as [{ preset: { mode: string } }];
    dynMode = 'loose';
    const [dyn2] = applyOptionDefaults(
      [{}],
      makeDynSchema(),
      undefined,
      false,
      false,
      dynOwner,
    ) as [{ preset: { mode: string } }];
    expect(dyn1.preset.mode).toBe('strict');
    expect(dyn2.preset.mode).toBe('strict');
    expect(dyn2.preset).not.toBe(dyn1.preset);

    // Nested schema property getter returning fresh field objects compiles once
    // into an immutable snapshot without re-invoking the getter on later files.
    let propGetterMode = 'strict';
    let propGetterCalls = 0;
    const propGetterSchema = [
      {
        type: 'object',
        properties: {
          get mode() {
            propGetterCalls++;
            return { type: 'string', default: propGetterMode };
          },
        },
      },
    ];
    const propGetterOwner = {};
    const getterResults: string[] = [];
    for (let i = 0; i < 4; i++) {
      const [out] = applyOptionDefaults(
        [{}],
        propGetterSchema,
        undefined,
        false,
        false,
        propGetterOwner,
      ) as [{ mode: string }];
      getterResults.push(out.mode);
      propGetterMode = 'loose';
    }
    expect(getterResults).toEqual(['strict', 'strict', 'strict', 'strict']);
    expect(propGetterCalls).toBe(1);

    // Schema compilation runs after defaultOptions merge so a merge-time getter
    // updating schema field defaults is captured on first validation.
    const lateField = { type: 'string', default: 'loose' };
    const lateSchema = [{ type: 'object', properties: { mode: lateField } }];
    const lateDefaults = [
      {
        get enabled() {
          lateField.default = 'strict';
          return true;
        },
      },
    ];
    const lateOwner = {};
    expect(
      applyOptionDefaults(
        [{}],
        lateSchema,
        lateDefaults,
        false,
        false,
        lateOwner,
      ),
    ).toEqual([{ enabled: true, mode: 'strict' }]);
    expect(
      applyOptionDefaults(
        [{}],
        lateSchema,
        lateDefaults,
        false,
        false,
        lateOwner,
      ),
    ).toEqual([{ enabled: true, mode: 'strict' }]);

    // Opaque containers/prototypes/closures in defaultOptions preserve shared
    // object references across slots via index-order passthrough.
    const opaqueSchema = [
      { type: 'object' },
      {
        type: 'object',
        properties: { mode: { type: 'string', default: 'strict' } },
      },
    ];
    const protoShared: Record<string, unknown> = {};
    class ProtoHolder {
      get preset() {
        return protoShared;
      }
    }
    const [ph0, ph1] = applyOptionDefaults(undefined, opaqueSchema, [
      new ProtoHolder(),
      protoShared,
    ]) as [ProtoHolder, Record<string, unknown>];
    expect(ph0.preset).toBe(ph1);
    expect(ph0.preset.mode).toBe('strict');

    const baseShared: Record<string, unknown> = {};
    class BaseProto {
      declare preset: Record<string, unknown>;
    }
    BaseProto.prototype.preset = baseShared;
    const [bp0, bp1] = applyOptionDefaults(undefined, opaqueSchema, [
      new BaseProto(),
      baseShared,
    ]) as [BaseProto, Record<string, unknown>];
    expect(bp0.preset).toBe(bp1);
    expect(bp0.preset.mode).toBe('strict');

    const privShared: Record<string, unknown> = {};
    class PrivateBox {
      #inner: Record<string, unknown>;
      constructor(v: Record<string, unknown>) {
        this.#inner = v;
      }
      getInner() {
        return this.#inner;
      }
    }
    const [pb0, pb1] = applyOptionDefaults(undefined, opaqueSchema, [
      new PrivateBox(privShared),
      privShared,
    ]) as [PrivateBox, Record<string, unknown>];
    expect(pb0.getInner()).toBe(pb1);
    expect(pb0.getInner().mode).toBe('strict');

    const wmShared: Record<string, unknown> = {};
    const wm = new WeakMap<object, string>([[wmShared, 'hit']]);
    const ws = new WeakSet<object>([wmShared]);
    const [wmOut, wsOut, wmSlot] = applyOptionDefaults(
      undefined,
      [
        { type: 'object' },
        { type: 'object' },
        {
          type: 'object',
          properties: { mode: { type: 'string', default: 'strict' } },
        },
      ],
      [wm, ws, wmShared],
    ) as [WeakMap<object, string>, WeakSet<object>, Record<string, unknown>];
    expect(wmOut.get(wmSlot)).toBe('hit');
    expect(wsOut.has(wmSlot)).toBe(true);
    expect(wmSlot.mode).toBe('strict');

    const fnShared: Record<string, unknown> = {};
    const [fn0, fn1] = applyOptionDefaults(undefined, opaqueSchema, [
      { getPreset: () => fnShared },
      fnShared,
    ]) as [
      { getPreset: () => Record<string, unknown> },
      Record<string, unknown>,
    ];
    expect(fn0.getPreset()).toBe(fn1);
    expect(fn0.getPreset().mode).toBe('strict');

    // 11. RegExp.lastIndex object refs and shrunk-OOB TypedArray/DataView taint shared refs.
    const reShared = { tag: 1 };
    const objLiRe = /a/g;
    (objLiRe as unknown as { lastIndex: unknown }).lastIndex = reShared;
    const [reRefSlot, reOut] = applyOptionDefaults([], undefined, [
      { ref: reShared },
      objLiRe,
    ]) as [{ ref: unknown }, RegExp];
    expect(reRefSlot.ref).toBe(reOut.lastIndex);

    type ResizableAb = ArrayBuffer & { resize(n: number): void };
    const ResizableCtor = ArrayBuffer as unknown as new (
      len: number,
      opts: { maxByteLength: number },
    ) => ResizableAb;
    const oobRabTa = new ResizableCtor(8, { maxByteLength: 16 });
    const oobTa = new Uint8Array(oobRabTa, 4, 4);
    oobRabTa.resize(2);
    const [bufSlotTa, taSlot] = applyOptionDefaults([], undefined, [
      { buf: oobRabTa },
      oobTa,
    ]) as [{ buf: ArrayBuffer }, Uint8Array];
    expect(bufSlotTa.buf).toBe(taSlot.buffer);

    const oobRabDv = new ResizableCtor(8, { maxByteLength: 16 });
    const oobDv = new DataView(oobRabDv, 4, 4);
    oobRabDv.resize(2);
    const [bufSlotDv, dvSlot] = applyOptionDefaults([], undefined, [
      { buf: oobRabDv },
      oobDv,
    ]) as [{ buf: ArrayBuffer }, DataView];
    expect(bufSlotDv.buf).toBe(dvSlot.buffer);

    // 12. 5,000-level deep slot failing structuredClone taints sibling slot sharing its leaf.
    const deepShared = { leaf: true };
    let deep5k: Record<string, unknown> = { ref: deepShared };
    for (let i = 0; i < 5000; i++) deep5k = { next: deep5k };
    const disjointClean = { ok: 1 };
    const [rDeep, rShallow, rClean0, rClean1] = applyOptionDefaults(
      [],
      undefined,
      [deep5k, { ref: deepShared }, disjointClean, disjointClean],
    ) as [
      Record<string, unknown>,
      { ref: typeof deepShared },
      typeof disjointClean,
      typeof disjointClean,
    ];
    let curDeep = rDeep;
    for (let i = 0; i < 5000; i++) {
      curDeep = curDeep.next as Record<string, unknown>;
    }
    expect(curDeep.ref).toBe(rShallow.ref);
    expect(rClean0).toBe(rClean1);
    expect(rClean0).not.toBe(disjointClean);
  });

  test('plain-JSON default merge fast path preserves key order, undefined keys, null-proto defaults, own __proto__, and frozen outer defaultOptions arrays', () => {
    const frozenOuterDefaults = Object.freeze([
      {
        a: { keep: 1, override: 'def', arr: ['x'] },
        b: 2,
      },
    ]);
    const user = [
      {
        a: { override: 'user', extra: true, keep: undefined },
        b: undefined,
        onlyUserUndef: undefined,
        toString: { custom: true },
      },
    ];
    const [m1] = applyOptionDefaults(
      user,
      undefined,
      frozenOuterDefaults,
      true,
      true,
    ) as [Record<string, unknown>];
    const [m2] = applyOptionDefaults(
      user,
      undefined,
      frozenOuterDefaults,
      true,
      true,
    ) as [Record<string, unknown>];

    expect(Object.keys(m1)).toEqual(['a', 'b', 'onlyUserUndef', 'toString']);
    expect(Object.hasOwn(m1, 'onlyUserUndef')).toBe(true);
    expect(m1.onlyUserUndef).toBeUndefined();
    expect(m1.b).toBe(2);
    expect(m1.toString).toEqual({ custom: true });
    expect(m1.a).toEqual({
      keep: 1,
      override: 'user',
      arr: ['x'],
      extra: true,
    });
    // Cross-file isolation of untouched nested default arrays.
    ((m1.a as Record<string, unknown>).arr as string[]).push('mutated');
    expect((m2.a as Record<string, unknown>).arr).toEqual(['x']);
    expect(frozenOuterDefaults[0].a.arr).toEqual(['x']);

    // Null-prototype default object merged with plain user object produces Object.prototype
    // and merges own `__proto__` data properties without prototype pollution.
    const nullDef = Object.create(null) as Record<string, unknown>;
    nullDef.base = 1;
    Object.defineProperty(nullDef, '__proto__', {
      value: { dKey: true },
      enumerable: true,
      writable: true,
      configurable: true,
    });
    const userWithProto: Record<string, unknown> = { extra: 2 };
    Object.defineProperty(userWithProto, '__proto__', {
      value: { uKey: true },
      enumerable: true,
      writable: true,
      configurable: true,
    });
    const [mergedNull] = applyOptionDefaults(
      [userWithProto],
      undefined,
      [nullDef],
      true,
      true,
    ) as [Record<string, unknown>];
    expect(Object.getPrototypeOf(mergedNull)).toBe(Object.prototype);
    expect(mergedNull.base).toBe(1);
    expect(mergedNull.extra).toBe(2);
    expect(
      Object.getOwnPropertyDescriptor(mergedNull, '__proto__')?.value,
    ).toEqual({
      dKey: true,
      uKey: true,
    });
    expect(({} as Record<string, unknown>).uKey).toBeUndefined();
  });

  test('caches empty shared-DAG schema subgraphs without leaking placeholders', () => {
    const sharedEmpty = {
      type: 'object',
      properties: { x: { type: 'string' } },
    };
    const dagSchema = [
      {
        type: 'object',
        properties: { a: sharedEmpty, b: sharedEmpty },
      },
    ];
    let dagReads = 0;
    const dagTarget = {
      get a() {
        dagReads++;
        return {};
      },
      get b() {
        dagReads++;
        return {};
      },
    };
    const [dagOut] = applyOptionDefaults([], dagSchema, [dagTarget]) as [
      typeof dagTarget,
    ];
    expect(dagOut).toBe(dagTarget);
    expect(dagReads).toBe(0);
  });

  test('fills defaults on get-only Proxies, prototype-shadowing Proxies, and Proxies with frozen children', () => {
    // 1. get-only Proxy (no `has` trap) keeps virtual values in Pass 1 and
    //    fills nested defaults in Pass 2.
    const virtualNested: Record<string, unknown> = { a: 1 };
    const getOnlyProxy = new Proxy(
      {},
      {
        get: (_t, prop) =>
          prop === 'mode'
            ? 'strict'
            : prop === 'nested'
              ? virtualNested
              : undefined,
      },
    );
    const proxySchema = [
      {
        type: 'object',
        properties: {
          mode: { type: 'string', default: 'loose' },
          nested: {
            type: 'object',
            properties: { b: { type: 'number', default: 2 } },
          },
        },
      },
    ];
    const [goOut] = applyOptionDefaults([], proxySchema, [getOnlyProxy]) as [
      { mode: string; nested: Record<string, unknown> },
    ];
    expect(goOut).toBe(getOnlyProxy);
    expect(goOut.mode).toBe('strict');
    expect(goOut.nested).toEqual({ a: 1, b: 2 });

    // 2. Proxy shadowing an inherited prototype data property fills the
    //    shadowed nested object while leaving the prototype's object untouched.
    const sharedProto = {
      mode: 'from-proto',
      nested: { fromProto: true },
    };
    const shadowedNested: Record<string, unknown> = { shadowed: true };
    const shadowingProxy = new Proxy(Object.create(sharedProto) as object, {
      get: (_t, prop) =>
        prop === 'nested'
          ? shadowedNested
          : prop === 'mode'
            ? 'from-proxy'
            : undefined,
    });
    const [shOut] = applyOptionDefaults([], proxySchema, [shadowingProxy]) as [
      { mode: string; nested: Record<string, unknown> },
    ];
    expect(shOut).toBe(shadowingProxy);
    expect(shOut.mode).toBe('from-proxy');
    expect(shadowedNested).toEqual({ shadowed: true, b: 2 });
    expect((sharedProto.nested as Record<string, unknown>).b).toBeUndefined();

    // 3. Transparent Proxy forwarding an inherited prototype data property
    //    still protects the shared prototype object from mutation.
    const transparentProto = { nested: { inner: 1 } };
    const transparentProxy = new Proxy(
      Object.create(transparentProto) as object,
      {},
    );
    applyOptionDefaults([], proxySchema, [transparentProxy]);
    expect(
      (transparentProto.nested as Record<string, unknown>).b,
    ).toBeUndefined();

    // 4. Transparent Proxy with frozen child preserves the Proxy receiver so
    //    getters see the updated child, `delete` removes properties, and
    //    `Object.freeze` succeeds.
    const nestedFlagSchema = [
      {
        type: 'object',
        properties: {
          nested: {
            type: 'object',
            properties: { flag: { type: 'boolean', default: true } },
          },
        },
      },
    ];
    const proxyWithGetter = new Proxy(
      {
        nested: Object.freeze({} as { flag?: boolean }),
        get flag() {
          return this.nested.flag;
        },
        debug: true as boolean | undefined,
      },
      {},
    );
    const [getterProxyOut] = applyOptionDefaults([], nestedFlagSchema, [
      proxyWithGetter,
    ]) as [typeof proxyWithGetter];
    expect(getterProxyOut).toBe(proxyWithGetter);
    expect([getterProxyOut.nested.flag, getterProxyOut.flag]).toEqual([
      true,
      true,
    ]);
    expect(delete getterProxyOut.debug).toBe(true);
    expect(getterProxyOut.debug).toBeUndefined();
    expect(Object.isFrozen(Object.freeze(getterProxyOut))).toBe(true);

    // 5. Proxies with custom `get` traps (both virtual keys and overridden own
    //    keys) keep their trap behavior when a frozen child CoWs in Pass 2.
    const virtualTrapProxy = new Proxy(
      { nested: Object.freeze({} as { flag?: boolean }) },
      {
        get(target, prop, receiver) {
          if (prop === 'mode') return 'strict';
          return Reflect.get(target, prop, receiver) as unknown;
        },
      },
    );
    const [virtualTrapOut] = applyOptionDefaults([], nestedFlagSchema, [
      virtualTrapProxy,
    ]) as [{ mode: string; nested: { flag: boolean } }];
    expect(virtualTrapOut).toBe(virtualTrapProxy);
    expect(virtualTrapOut.mode).toBe('strict');
    expect(virtualTrapOut.nested.flag).toBe(true);

    const overrideTrapProxy = new Proxy(
      { mode: 'loose', nested: Object.freeze({} as { flag?: boolean }) },
      {
        get(target, prop, receiver) {
          if (prop === 'mode') return 'strict';
          return Reflect.get(target, prop, receiver) as unknown;
        },
      },
    );
    const [overrideTrapOut] = applyOptionDefaults([], nestedFlagSchema, [
      overrideTrapProxy,
    ]) as [{ mode: string; nested: { flag: boolean } }];
    expect(overrideTrapOut).toBe(overrideTrapProxy);
    expect(overrideTrapOut.mode).toBe('strict');
    expect(overrideTrapOut.nested.flag).toBe(true);
  });
});

describe('createUtf16ToByteMapper differential parity with buildUtf16ToByteMap', () => {
  const boundaryCases: string[] = [];
  for (const pad of [
    13, 14, 15, 16, 17, 18, 29, 30, 31, 32, 33, 34, 61, 62, 63, 64, 65, 66,
  ]) {
    boundaryCases.push('a'.repeat(pad) + '😀' + 'b'.repeat(40));
    boundaryCases.push('a'.repeat(pad) + '😀😀' + '中文'.repeat(20));
    boundaryCases.push('a'.repeat(pad) + '\ud800' + 'b'.repeat(40));
    boundaryCases.push('a'.repeat(pad) + '\udc00' + 'b'.repeat(40));
  }
  boundaryCases.push(
    '😀'.repeat(100),
    'x' + '😀'.repeat(100),
    'é'.repeat(200),
    '中文测试'.repeat(60),
    '中'.repeat(16),
    '中'.repeat(32),
    '中'.repeat(64),
    'é'.repeat(128),
    'a'.repeat(14) + '😀',
    'a'.repeat(15) + '\ud800',
    'a'.repeat(15) + '\ud800\ud800\udc00' + 'b'.repeat(40),
    'a'.repeat(15) + '\udc00\ud800\udc00' + 'b'.repeat(40),
    'a'.repeat(14) + '\ud800\udc00\udc00' + 'b'.repeat(40),
    'a'.repeat(62) + '😀',
    'a'.repeat(63) + '\ud800',
    'a'.repeat(63) + '\ud800\ud800\udc00' + 'b'.repeat(70),
    'a'.repeat(63) + '\udc00\ud800\udc00' + 'b'.repeat(70),
    'a'.repeat(62) + '\ud800\udc00\udc00' + 'b'.repeat(70),
  );

  const corpus = [
    '',
    'const x = 123;\nfunction plain() { return "ascii"; }\n',
    'café résumé ñß',
    'é'.repeat(48),
    '中文测试 ➜ 東京 \u2028 \u2029 \ufffd',
    '😀',
    'a😀b',
    '😀😁😂🤣😃😄😅😆😉😊'.repeat(5),
    '\ud800',
    '\udc00',
    '\ud800lead',
    'trail\ud800',
    '\udc00leadLow',
    'trailLow\udc00',
    'mid\ud800high\udc00low',
    '\ud800\ud800\udc00',
    '\ud800\udc00\udc00',
    '\udc00\ud800',
    '\udbff\udfff\ud800\udfff\udc00x中文😀\ud83dabc\ude00',
    ...boundaryCases,
  ];

  test('matches refMap[u] and split-scalar detection at every offset 0..len (including 16-unit block boundaries)', () => {
    for (const text of corpus) {
      const len = text.length;
      const refMap = buildUtf16ToByteMap(text);
      const mapper = createUtf16ToByteMapper(text);
      for (let u = 0; u <= len; u++) {
        expect(mapper.toByte(u)).toBe(refMap[u]);
        const expectedSplit = u > 0 && u < len && refMap[u] === refMap[u - 1];
        expect(mapper.isSplitScalar(u)).toBe(expectedSplit);
      }
      // Reverse walk exercises non-monotonic block lookups when prevU > u.
      for (let u = len; u >= 0; u--) {
        expect(mapper.toByte(u)).toBe(refMap[u]);
      }
      // Out-of-bounds and fractional offsets clamp deterministically.
      expect(mapper.toByte(-5)).toBe(0);
      expect(mapper.toByte(NaN)).toBe(0);
      expect(mapper.toByte(len + 10)).toBe(refMap[len]);
      expect(mapper.toByte(Infinity)).toBe(refMap[len]);
      if (len >= 2) {
        expect(mapper.toByte(1.9)).toBe(refMap[1]);
      }
      expect(mapper.isSplitScalar(-1)).toBe(false);
      expect(mapper.isSplitScalar(len)).toBe(false);
      expect(mapper.isSplitScalar(len + 1)).toBe(false);
    }
  });

  test('matches refMap[u] across paired diagnostic/fix endpoints and pseudo-random cursor jumps', () => {
    const rich =
      'const m = "' +
      '中文😀é\ud800x\udc00y😀😁'.repeat(24) +
      '";\n' +
      'x' +
      '😀'.repeat(40);
    const len = rich.length;
    const refMap = buildUtf16ToByteMap(rich);
    const mapper = createUtf16ToByteMapper(rich);

    // Simulate diagnostic [s, e] followed by autofix [s, e], [s + 1, e - 1], and [e, e]
    // across both intra-block (span <= 15) and cross-block spans, including low-surrogate starts.
    for (let s = 0; s < len; s += 3) {
      for (const span of [0, 1, 2, 5, 15, 16, 33]) {
        const e = Math.min(len, s + span);
        expect(mapper.toByte(s)).toBe(refMap[s]);
        expect(mapper.toByte(e)).toBe(refMap[e]);
        // Exact repeat ([s, e] fix after [s, e] diagnostic -> 2-slot cache hit)
        expect(mapper.toByte(s)).toBe(refMap[s]);
        expect(mapper.toByte(e)).toBe(refMap[e]);
        // Inner quote-trim style ([s + 1, e - 1]) -> same-block forward cursor advance from s
        if (s + 1 <= e - 1) {
          expect(mapper.toByte(s + 1)).toBe(refMap[s + 1]);
          expect(mapper.toByte(e - 1)).toBe(refMap[e - 1]);
        }
        // Zero-width insertion at end ([e, e])
        expect(mapper.toByte(e)).toBe(refMap[e]);
        expect(mapper.toByte(e)).toBe(refMap[e]);
      }
    }

    // Deterministic LCG pseudo-random walk across all surrogate/block states.
    let seed = 0x12345678;
    for (let step = 0; step < 2000; step++) {
      seed = (Math.imul(seed, 1664525) + 1013904223) >>> 0;
      const u = seed % (len + 1);
      expect(mapper.toByte(u)).toBe(refMap[u]);
    }
  });

  test('never populates V8 RegExp.input static match state with source text', () => {
    /(?:)/.exec('sentinel');
    expect(Reflect.get(RegExp, 'input')).toBe('sentinel');

    const nonAscii = '/* 中文 😀 */\n' + 'const value = 1;\n'.repeat(200);
    const mapper = createUtf16ToByteMapper(nonAscii);
    expect(mapper.toByte(nonAscii.length)).toBe(
      Buffer.byteLength(nonAscii, 'utf8'),
    );
    expect(Reflect.get(RegExp, 'input')).toBe('sentinel');

    const reportProgramRule = {
      meta: {},
      create(ctx: { report: (d: { node: unknown; message: string }) => void }) {
        return {
          Program(node: unknown) {
            ctx.report({ node, message: 'on-program' });
          },
        };
      },
    };
    /(?:)/.exec('sentinel');
    const res = lintFile(
      {
        filePath: 'regexp-input.js',
        frame: makeMinimalProgramFrame(
          Buffer.from(nonAscii, 'utf8'),
          nonAscii.length,
        ),
        rules: { 't/prog': { options: [] } },
        collectFixes: false,
        suggestionsMode: 'off',
      },
      { plugins: [], rules: new Map([['t/prog', reportProgramRule]]) },
    );
    expect(res.parseError).toBeUndefined();
    expect(res.diagnostics).toHaveLength(1);
    expect(Reflect.get(RegExp, 'input')).not.toBe(nonAscii);
  });

  test('lintFile expands fixes that split surrogate pairs to UTF-8 scalar boundaries', () => {
    const text = 'const s = "a😀b";';
    const srcBytes = Buffer.from(text, 'utf8');
    expect(text.length).toBe(17);
    expect(srcBytes.length).toBe(19);
    const emojiIdx = text.indexOf('😀');
    const rule = {
      meta: { fixable: 'code' as const },
      create(ctx: {
        report: (d: {
          node: unknown;
          message: string;
          fix: (f: ReturnType<typeof makeFixer>) => unknown;
        }) => void;
      }) {
        return {
          Program(node: unknown) {
            ctx.report({
              node,
              message: 'split',
              // Replace from middle of emoji (low surrogate) through 'b'
              fix: (f) => f.replaceTextRange([emojiIdx + 1, emojiIdx + 3], 'X'),
            });
          },
        };
      },
    };

    // 1. Valid UTF-8 frame -> Program.end is encoded in UTF-16 code units (17)
    const validFrame = makeMinimalProgramFrame(srcBytes, text.length);
    expect(decodeFrame(validFrame).ast.range).toEqual([0, 17]);
    const validRes = lintFile(
      {
        filePath: 'split.js',
        frame: validFrame,
        rules: { 't/split': { options: [] } },
        collectFixes: true,
        suggestionsMode: 'off',
      },
      { plugins: [], rules: new Map([['t/split', rule]]) },
    );
    expect(validRes.parseError).toBeUndefined();
    expect(validRes.diagnostics[0]?.startPos).toBe(0);
    expect(validRes.diagnostics[0]?.endPos).toBe(19);
    expect(validRes.fixes).toEqual([
      { range: [emojiIdx, emojiIdx + 5], text: '\ufffdX' },
    ]);

    // 2. Invalid UTF-8 trailing byte (1 U+FFFD -> 18 UTF-16 units, 20 bytes)
    const invalidSrc = Buffer.concat([srcBytes, Buffer.from([0x80])]);
    const invalidFrame = makeMinimalProgramFrame(invalidSrc, text.length + 1);
    expect(decodeFrame(invalidFrame).ast.range).toEqual([0, 18]);
    const invalidRes = lintFile(
      {
        filePath: 'split-invalid.js',
        frame: invalidFrame,
        rules: { 't/split': { options: [] } },
        collectFixes: true,
        suggestionsMode: 'off',
      },
      { plugins: [], rules: new Map([['t/split', rule]]) },
    );
    expect(invalidRes.parseError).toBeUndefined();
    expect(invalidRes.diagnostics[0]?.startPos).toBe(0);
    expect(invalidRes.diagnostics[0]?.endPos).toBe(20);
    expect(invalidRes.fixes).toEqual([
      { range: [emojiIdx, emojiIdx + 5], text: '\ufffdX' },
    ]);
  });
});

describe('createLineCursor and decodeFrame bulk token copy', () => {
  test('createLineCursor matches offsetToLineColumn across forward, backward, and random jumps', () => {
    for (const text of [
      'single line only',
      'a\nb\r\nc\rd\u2028e\u2029f\nconst end = 1;',
    ]) {
      const lso = buildLineStartOffsets(text);
      const cursor = createLineCursor(lso);
      for (let i = 0; i <= text.length; i++) {
        expect(cursor.locate(i)).toEqual(offsetToLineColumn(i, lso));
      }
      for (let i = text.length; i >= 0; i--) {
        expect(cursor.locate(i)).toEqual(offsetToLineColumn(i, lso));
      }
      // Container [0, end] followed by child ranges and multi-line jumps
      const probes: Array<[number, number]> = [
        [0, text.length],
        [0, Math.min(2, text.length)],
        [Math.floor(text.length / 2), text.length],
        [1, Math.min(4, text.length)],
        [text.length, text.length],
        [0, 0],
      ];
      for (const [start, end] of probes) {
        expect(cursor.locFromRange(start, end)).toEqual({
          start: offsetToLineColumn(start, lso),
          end: offsetToLineColumn(end, lso),
        });
      }
    }
  });

  test('decodeFrame copies token columns identically on aligned and unaligned buffers and detaches from input', () => {
    const source = 'let x =\n1';
    const srcBytes = Buffer.from(source, 'utf8');
    const expectedTypes = [1, 0, 4]; // Keyword, Identifier, Numeric
    const expectedStarts = [0, 4, 8];
    const expectedEnds = [3, 5, 9];
    const raw = makeMinimalProgramFrame(srcBytes, source.length, [
      { type: 1, start: 0, end: 3 },
      { type: 0, start: 4, end: 5 },
      { type: 4, start: 8, end: 9 },
    ]);

    for (const padOffset of [0, 1, 2, 3, 4, 7, 8]) {
      const backing = new Uint8Array(padOffset + raw.length + 8);
      backing.set(raw, padOffset);
      const slice = backing.subarray(padOffset, padOffset + raw.length);
      const decoded = decodeFrame(slice);
      // Zero the backing buffer after decode to prove owned copies.
      backing.fill(0);

      expect([...decoded.tokenTypes]).toEqual(expectedTypes);
      expect([...decoded.tokenStarts]).toEqual(expectedStarts);
      expect([...decoded.tokenEnds]).toEqual(expectedEnds);

      const tokens = buildTokens(
        decoded.tokenTypes,
        decoded.tokenStarts,
        decoded.tokenEnds,
        decoded.text,
        decoded.lineStarts,
      );
      const cursor = createLineCursor(decoded.lineStarts);
      for (let i = 0; i < expectedTypes.length; i++) {
        expect(tokens[i]).toEqual(
          buildToken(
            expectedTypes[i],
            expectedStarts[i],
            expectedEnds[i],
            decoded.text,
            decoded.lineStarts,
          ),
        );
        expect(tokens[i]).toEqual(
          buildToken(
            expectedTypes[i],
            expectedStarts[i],
            expectedEnds[i],
            decoded.text,
            decoded.lineStarts,
            cursor,
          ),
        );
      }
      expect(tokens[2].loc).toEqual({
        start: { line: 2, column: 0 },
        end: { line: 2, column: 1 },
      });
    }
  });

  test('decodeFrame 2-pass parent linking matches canonical visitor order across aligned and unaligned buffers', () => {
    const typeIdOf = (name: string): number => {
      const idx = FRAME_SCHEMAS.findIndex(([type]) => type === name);
      if (idx < 0) throw new Error(`missing schema ${name}`);
      return idx;
    };
    const fieldCount = (typeId: number): number =>
      FRAME_SCHEMAS[typeId][1].length;
    const fieldIdx = (typeId: number, field: string): number => {
      const idx = FRAME_SCHEMAS[typeId][1].indexOf(field);
      if (idx < 0)
        throw new Error(
          `missing field ${field} on ${FRAME_SCHEMAS[typeId][0]}`,
        );
      return idx;
    };

    const TAG_NULL = 0 << 29;
    const tagNode = (id: number) => (1 << 29) | id;
    const tagList = (off: number) => (2 << 29) | off;
    const tagStr = (id: number) => (3 << 29) | id;
    const TAG_FALSE = 4 << 29;
    const TAG_TRUE = 5 << 29;
    const TAG_UNDEF = 7 << 29;

    // Build a multi-shape AST frame covering direct children, lists with sparse
    // null holes, regex Literal ($regexPattern/$regexFlags), invalid-regex Literal,
    // TemplateLiteral/TemplateElement ($cooked/$raw), and fallback child key
    // (TSJSDocNullableType -> typeAnnotation).
    const source = '// lead\n[a, , /foo/gi, `hi`] /* tail */';
    const srcBytes = Buffer.from(source, 'utf8');

    const strings: string[] = [
      'module', // 0
      'a', // 1
      'foo', // 2
      'gi', // 3
      '/foo/gi', // 4
      'hi', // 5
      '(((', // 6 (invalid regex pattern)
      'g', // 7
    ];
    const stringBuffers = strings.map((s) => {
      const byteLen = Math.ceil((4 + s.length * 2) / 4) * 4;
      const buf = new Uint8Array(byteLen);
      const dv = new DataView(buf.buffer);
      dv.setInt32(0, s.length, true);
      for (let i = 0; i < s.length; i++) {
        dv.setUint16(4 + i * 2, s.charCodeAt(i), true);
      }
      return buf;
    });
    const stringBytesTotal = stringBuffers.reduce((a, b) => a + b.length, 0);

    const nodesSpec: Array<{
      type: string;
      start: number;
      end: number;
      fields: Record<string, number>;
    }> = [];
    const listsWords: number[] = [];
    const pushList = (ids: number[]): number => {
      const off = listsWords.length;
      listsWords.push(ids.length, ...ids);
      return off;
    };

    // IDs (1-based):
    // 1: Program (body: [2, 10])
    // 2: ExpressionStatement (expression: 3)
    // 3: ArrayExpression (elements: [4, 0 (null hole), 5, 6, 9])
    // 4: Identifier ('a')
    // 5: Literal (regex /foo/gi)
    // 6: TemplateLiteral (expressions: [], quasis: [7])
    // 7: TemplateElement (tail: true, $cooked: 'hi', $raw: 'hi')
    // 8: TSStringKeyword (child of 10 via FRAME_FALLBACK_CHILD_KEYS)
    // 9: Literal (invalid regex -> value: null)
    // 10: TSJSDocNullableType (typeAnnotation: 8, postfix: false)
    const progBodyList = pushList([2, 10]);
    const arrayElementsList = pushList([4, 0, 5, 6, 9]);
    const emptyExprsList = pushList([]);
    const quasisList = pushList([7]);

    nodesSpec.push(
      {
        type: 'Program',
        start: 0,
        end: source.length,
        fields: { body: tagList(progBodyList), sourceType: tagStr(0) },
      },
      {
        type: 'ExpressionStatement',
        start: 8,
        end: 29,
        fields: { expression: tagNode(3) },
      },
      {
        type: 'ArrayExpression',
        start: 8,
        end: 29,
        fields: { elements: tagList(arrayElementsList) },
      },
      {
        type: 'Identifier',
        start: 9,
        end: 10,
        fields: { name: tagStr(1) },
      },
      {
        type: 'Literal',
        start: 14,
        end: 21,
        fields: {
          value: TAG_NULL,
          raw: tagStr(4),
          $regexPattern: tagStr(2),
          $regexFlags: tagStr(3),
        },
      },
      {
        type: 'TemplateLiteral',
        start: 23,
        end: 27,
        fields: {
          expressions: tagList(emptyExprsList),
          quasis: tagList(quasisList),
        },
      },
      {
        type: 'TemplateElement',
        start: 24,
        end: 26,
        fields: { tail: TAG_TRUE, $cooked: tagStr(5), $raw: tagStr(5) },
      },
      {
        type: 'TSStringKeyword',
        start: 0,
        end: 0,
        fields: {},
      },
      {
        type: 'Literal',
        start: 14,
        end: 21,
        fields: {
          value: TAG_NULL,
          raw: tagStr(6),
          $regexPattern: tagStr(6),
          $regexFlags: tagStr(7),
        },
      },
      {
        type: 'TSJSDocNullableType',
        start: 0,
        end: 0,
        fields: { typeAnnotation: tagNode(8), postfix: TAG_FALSE },
      },
    );

    const count = nodesSpec.length;
    const typeIds = nodesSpec.map((n) => typeIdOf(n.type));
    const valueStartsArr: number[] = [];
    const valuesWords: number[] = [];
    for (let i = 0; i < count; i++) {
      valueStartsArr.push(valuesWords.length);
      const tid = typeIds[i];
      const fCount = fieldCount(tid);
      const start = valuesWords.length;
      for (let f = 0; f < fCount; f++) valuesWords.push(TAG_UNDEF);
      for (const [fname, val] of Object.entries(nodesSpec[i].fields)) {
        valuesWords[start + fieldIdx(tid, fname)] = val;
      }
    }

    const blockStart = source.indexOf('/*');
    const commentsSpec = [
      { kind: 0, start: 0, end: 7 }, // Line: '// lead'
      { kind: 1, start: blockStart, end: source.length }, // Block: '/* tail */'
    ];
    const align4 = (n: number) => Math.ceil(n / 4) * 4;
    const typesOff = 40;
    const startsOff = align4(typesOff + count * 2);
    const endsOff = startsOff + count * 4;
    const valueStartsOff = endsOff + count * 4;
    const valuesOff = valueStartsOff + count * 4;
    const listsOff = valuesOff + valuesWords.length * 4;
    const stringsOff = listsOff + listsWords.length * 4;
    const numbersOff = stringsOff + stringBytesTotal;
    const tokenTypesOff = numbersOff;
    const tokenStartsOff = align4(tokenTypesOff);
    const tokenEndsOff = tokenStartsOff;
    const commentsOff = tokenEndsOff;
    const sourceOff = commentsOff + commentsSpec.length * 12;

    const raw = new Uint8Array(sourceOff + srcBytes.length);
    const dv = new DataView(raw.buffer);
    dv.setUint32(4, 1, true); // root = 1
    dv.setUint32(8, count, true);
    dv.setUint32(12, valuesWords.length, true);
    dv.setUint32(16, listsWords.length, true);
    dv.setUint32(20, strings.length, true);
    dv.setUint32(24, stringBytesTotal, true);
    dv.setUint32(36, commentsSpec.length, true);

    for (let i = 0; i < count; i++) {
      dv.setUint16(typesOff + i * 2, typeIds[i], true);
      dv.setUint32(startsOff + i * 4, nodesSpec[i].start, true);
      dv.setUint32(endsOff + i * 4, nodesSpec[i].end, true);
      dv.setUint32(valueStartsOff + i * 4, valueStartsArr[i], true);
    }
    for (let i = 0; i < valuesWords.length; i++) {
      dv.setUint32(valuesOff + i * 4, valuesWords[i], true);
    }
    for (let i = 0; i < listsWords.length; i++) {
      dv.setUint32(listsOff + i * 4, listsWords[i], true);
    }
    let sCursor = stringsOff;
    for (const buf of stringBuffers) {
      raw.set(buf, sCursor);
      sCursor += buf.length;
    }
    for (let i = 0; i < commentsSpec.length; i++) {
      dv.setUint32(commentsOff + i * 12, commentsSpec[i].kind, true);
      dv.setUint32(commentsOff + i * 12 + 4, commentsSpec[i].start, true);
      dv.setUint32(commentsOff + i * 12 + 8, commentsSpec[i].end, true);
    }
    raw.set(srcBytes, sourceOff);

    let baselineAst: unknown;
    for (const padOffset of [0, 1, 2, 3, 4]) {
      const backing = new Uint8Array(padOffset + raw.length + 4);
      backing.set(raw, padOffset);
      const decoded = decodeFrame(
        backing.subarray(padOffset, padOffset + raw.length),
      );
      const ast = decoded.ast as unknown as Record<string, unknown>;
      expect(ast.parent).toBeNull();

      // Independently walk every node in canonical visitor order and assert exact .parent identity.
      let visitedCount = 0;
      const checkTree = (
        node: Record<string, unknown>,
        expectedParent: Record<string, unknown> | null,
      ) => {
        visitedCount++;
        expect(node.parent).toBe(expectedParent);
        const keys =
          VISITOR_KEYS[node.type as string] ??
          FRAME_FALLBACK_CHILD_KEYS[node.type as string] ??
          [];
        for (const key of keys) {
          const child = node[key];
          if (Array.isArray(child)) {
            for (const elem of child) {
              if (elem && typeof elem === 'object') {
                checkTree(elem as Record<string, unknown>, node);
              }
            }
          } else if (child && typeof child === 'object') {
            checkTree(child as Record<string, unknown>, node);
          }
        }
      };
      checkTree(ast, null);
      expect(visitedCount).toBe(count);

      // Verify Literal regex, invalid regex, TemplateElement, sparse null hole, and comments.
      const body = ast.body as Array<Record<string, unknown>>;
      const elements = (body[0].expression as Record<string, unknown>)
        .elements as Array<Record<string, unknown> | null>;
      expect(elements[1]).toBeNull();
      expect(elements[2]?.regex).toEqual({ pattern: 'foo', flags: 'gi' });
      expect(elements[2]?.value).toBeInstanceOf(RegExp);
      expect((elements[2]?.value as RegExp).source).toBe('foo');
      expect((elements[2]?.value as RegExp).flags).toBe('gi');
      const tpl = elements[3] as Record<string, unknown>;
      expect((tpl.quasis as Array<Record<string, unknown>>)[0].value).toEqual({
        cooked: 'hi',
        raw: 'hi',
      });
      expect(elements[4]?.regex).toEqual({ pattern: '(((', flags: 'g' });
      expect(elements[4]?.value).toBeNull();
      expect(decoded.comments).toEqual([
        { type: 'Line', value: ' lead', start: 0, end: 7 },
        {
          type: 'Block',
          value: ' tail ',
          start: blockStart,
          end: source.length,
        },
      ]);

      if (padOffset === 0) {
        baselineAst = ast;
      } else {
        expect(ast).toEqual(baselineAst);
      }
    }
  });

  test('buildLineStartOffsets LF-only SIMD fast path matches ECMAScript line terminators', () => {
    const cases: Array<[string, number[]]> = [
      ['', [0]],
      ['single line', [0]],
      ['\n', [0, 1]],
      ['\n\n\n', [0, 1, 2, 3]],
      ['a\nb\nc', [0, 2, 4]],
      ['a\nb\n', [0, 2, 4]],
      ['😀\n世界\nend', [0, 3, 6]],
      ['a\r\nb\rc\u2028d\u2029e\nf', [0, 3, 5, 7, 9, 11]],
      ['\r\n\r\n', [0, 2, 4]],
    ];
    for (const [text, expected] of cases) {
      expect(buildLineStartOffsets(text)).toEqual(expected);
    }
  });

  test('decodeFrame single-pass monomorphic factories match 2-pass fallback in schema key order, descriptors, tiny strings, and lazy comments', () => {
    const typeIdOf = (name: string): number => {
      const idx = FRAME_SCHEMAS.findIndex(([type]) => type === name);
      if (idx < 0) throw new Error(`missing schema ${name}`);
      return idx;
    };
    const fieldCount = (typeId: number): number =>
      FRAME_SCHEMAS[typeId][1].length;
    const fieldIdx = (typeId: number, field: string): number => {
      const idx = FRAME_SCHEMAS[typeId][1].indexOf(field);
      if (idx < 0)
        throw new Error(
          `missing field ${field} on ${FRAME_SCHEMAS[typeId][0]}`,
        );
      return idx;
    };

    const TAG_NULL = 0 << 29;
    const tagNode = (id: number) => (1 << 29) | id;
    const tagList = (off: number) => (2 << 29) | off;
    const tagStr = (id: number) => (3 << 29) | id;
    const TAG_FALSE = 4 << 29;
    const TAG_TRUE = 5 << 29;
    const tagNum = (id: number) => (6 << 29) | id;
    const TAG_UNDEF = 7 << 29;

    // Source carries 1..4 byte ASCII spans, a 2-byte UTF-8 non-ASCII span ("é"),
    // a 3-byte UTF-8 CJK span ("世"), and comments for lazy materialization.
    const source = '// c1\na ab abc abcd é 世 /* c2 */';
    const srcBytes = Buffer.from(source, 'utf8');
    const spanOf = (sub: string): { offset: number; byteLen: number } => {
      const subBytes = Buffer.from(sub, 'utf8');
      const offset = srcBytes.indexOf(subBytes);
      if (offset < 0) throw new Error(`missing span ${sub}`);
      return { offset, byteLen: subBytes.length };
    };

    const stringRecords: Uint8Array[] = [];
    const addUtf16String = (s: string): number => {
      const id = stringRecords.length;
      const byteLen = Math.ceil((4 + s.length * 2) / 4) * 4;
      const buf = new Uint8Array(byteLen);
      const dv = new DataView(buf.buffer);
      dv.setInt32(0, s.length, true);
      for (let i = 0; i < s.length; i++) {
        dv.setUint16(4 + i * 2, s.charCodeAt(i), true);
      }
      stringRecords.push(buf);
      return id;
    };
    const addSourceSpanString = (sub: string): number => {
      const id = stringRecords.length;
      const { offset, byteLen } = spanOf(sub);
      const buf = new Uint8Array(8);
      const dv = new DataView(buf.buffer);
      dv.setInt32(0, ~byteLen, true);
      dv.setUint32(4, offset, true);
      stringRecords.push(buf);
      return id;
    };

    const sModule = addUtf16String('module');
    const sEmpty = addUtf16String('');
    const sU1 = addUtf16String('x');
    const sU2 = addUtf16String('xy');
    const sU3 = addUtf16String('xyz');
    const sU4 = addUtf16String('four');
    const sSurrogate = addUtf16String('\ud800a');
    const sSrc1 = addSourceSpanString('a');
    const sSrc2 = addSourceSpanString('ab');
    const sSrc3 = addSourceSpanString('abc');
    const sSrc4 = addSourceSpanString('abcd');
    const sSrcNonAscii2 = addSourceSpanString('é');
    const sSrcNonAscii3 = addSourceSpanString('世');
    const sPlus = addUtf16String('+');
    const sAnd = addUtf16String('&&');
    const sEq = addUtf16String('=');
    const sInit = addUtf16String('init');
    const sConst = addUtf16String('const');
    const sUseStrict = addUtf16String('use strict');
    const sRawNum = addUtf16String('42.5');
    const sBigInt = addUtf16String('9007199254740993');
    const sRawBigInt = addUtf16String('9007199254740993n');
    const sPat = addUtf16String('a+');
    const sFlags = addUtf16String('gi');
    const sRawRe = addUtf16String('/a+/gi');
    const sBadPat = addUtf16String('(((');
    const sRawStr = addUtf16String('"hi"');
    const sJsxText = addUtf16String('hello');

    const numbersArr = [42.5];
    const listsWords: number[] = [];
    const pushList = (ids: number[]): number => {
      const off = listsWords.length;
      listsWords.push(ids.length, ...ids);
      return off;
    };
    const emptyList = pushList([]);

    const nodesSpec: Array<{
      type: string;
      start: number;
      end: number;
      fields: Record<string, number>;
    }> = [];
    const addNode = (
      type: string,
      fields: Record<string, number>,
      start = 0,
      end = 1,
    ): number => {
      nodesSpec.push({ type, start, end, fields });
      return nodesSpec.length; // 1-based strict post-order ID
    };

    // Build every hot ESTree node shape strictly in post-order (children first).
    const idJs = addNode('Identifier', { name: tagStr(sSrc1) });
    const idTs = addNode('Identifier', {
      decorators: tagList(emptyList),
      name: tagStr(sSrc3),
      optional: TAG_FALSE,
    });
    const tsKw = addNode('TSStringKeyword', {});
    const tsAnn = addNode('TSTypeAnnotation', {
      typeAnnotation: tagNode(tsKw),
    });
    const idTsAnn = addNode('Identifier', {
      decorators: tagList(emptyList),
      name: tagStr(sSrc4),
      optional: TAG_TRUE,
      typeAnnotation: tagNode(tsAnn),
    });
    const tsRefNoArgs = addNode('TSTypeReference', {
      typeName: tagNode(addNode('Identifier', { name: tagStr(sSrcNonAscii2) })),
    });
    const tsRefWithArgs = addNode('TSTypeReference', {
      typeName: tagNode(addNode('Identifier', { name: tagStr(sSrcNonAscii3) })),
      typeArguments: tagNode(
        addNode('TSTypeParameterInstantiation', {
          params: tagList(pushList([tsRefNoArgs])),
        }),
      ),
    });

    const litNum = addNode('Literal', {
      value: tagNum(0),
      raw: tagStr(sRawNum),
    });
    const litStr = addNode('Literal', {
      value: tagStr(sSurrogate),
      raw: tagStr(sRawStr),
    });
    const litBool = addNode('Literal', {
      value: TAG_TRUE,
      raw: tagStr(sU4),
    });
    const litNull = addNode('Literal', {
      value: TAG_NULL,
      raw: tagStr(sEmpty),
    });
    const litBig = addNode('Literal', {
      value: TAG_NULL,
      raw: tagStr(sRawBigInt),
      bigint: tagStr(sBigInt),
    });
    const litRe = addNode('Literal', {
      value: TAG_NULL,
      raw: tagStr(sRawRe),
      $regexPattern: tagStr(sPat),
      $regexFlags: tagStr(sFlags),
    });
    const litBadRe = addNode('Literal', {
      value: TAG_NULL,
      raw: tagStr(sBadPat),
      $regexPattern: tagStr(sBadPat),
      $regexFlags: tagStr(sFlags),
    });

    const thisExpr = addNode('ThisExpression', {});
    const member = addNode('MemberExpression', {
      object: tagNode(thisExpr),
      property: tagNode(idJs),
      computed: TAG_FALSE,
      optional: TAG_TRUE,
    });
    const callNoTypeArgs = addNode('CallExpression', {
      callee: tagNode(member),
      arguments: tagList(pushList([litNum, litStr])),
      optional: TAG_FALSE,
    });
    const callWithTypeArgs = addNode('CallExpression', {
      callee: tagNode(idTs),
      arguments: tagList(pushList([litBool, litNull, litBig])),
      optional: TAG_TRUE,
      typeArguments: tagNode(
        addNode('TSTypeParameterInstantiation', {
          params: tagList(pushList([tsRefWithArgs])),
        }),
      ),
    });

    const bin = addNode('BinaryExpression', {
      left: tagNode(callNoTypeArgs),
      operator: tagStr(sPlus),
      right: tagNode(callWithTypeArgs),
    });
    const log = addNode('LogicalExpression', {
      left: tagNode(bin),
      operator: tagStr(sAnd),
      right: tagNode(litRe),
    });
    const assign = addNode('AssignmentExpression', {
      left: tagNode(addNode('Identifier', { name: tagStr(sSrc2) })),
      operator: tagStr(sEq),
      right: tagNode(log),
    });

    const propJs = addNode('Property', {
      key: tagNode(addNode('Identifier', { name: tagStr(sU1) })),
      value: tagNode(assign),
      kind: tagStr(sInit),
      method: TAG_FALSE,
      shorthand: TAG_FALSE,
      computed: TAG_FALSE,
    });
    const propTs = addNode('Property', {
      key: tagNode(addNode('Identifier', { name: tagStr(sU2) })),
      value: tagNode(litBadRe),
      kind: tagStr(sInit),
      method: TAG_FALSE,
      shorthand: TAG_FALSE,
      computed: TAG_FALSE,
      optional: TAG_TRUE,
    });
    const objExpr = addNode('ObjectExpression', {
      properties: tagList(pushList([propJs, propTs])),
    });
    const spread = addNode('SpreadElement', { argument: tagNode(objExpr) });
    const arrExpr = addNode('ArrayExpression', {
      elements: tagList(pushList([spread, 0])),
    });
    const unary = addNode('UnaryExpression', {
      operator: tagStr(sPlus),
      prefix: TAG_TRUE,
      argument: tagNode(arrExpr),
    });
    const awaitExpr = addNode('AwaitExpression', {
      argument: tagNode(unary),
    });
    const newExpr = addNode('NewExpression', {
      callee: tagNode(addNode('Identifier', { name: tagStr(sU3) })),
      arguments: tagList(pushList([awaitExpr])),
    });
    const tplElem1 = addNode('TemplateElement', {
      tail: TAG_FALSE,
      $cooked: tagStr(sSrc3),
      $raw: tagStr(sSrc3),
    });
    const tplElem2 = addNode('TemplateElement', {
      tail: TAG_TRUE,
      $cooked: TAG_NULL,
      $raw: tagStr(sRawStr),
    });
    const tplLit = addNode('TemplateLiteral', {
      expressions: tagList(pushList([newExpr])),
      quasis: tagList(pushList([tplElem1, tplElem2])),
    });
    const cond = addNode('ConditionalExpression', {
      test: tagNode(addNode('Identifier', { name: tagStr(sU1) })),
      consequent: tagNode(tplLit),
      alternate: tagNode(addNode('Identifier', { name: tagStr(sU2) })),
    });

    const jsxIdOpen = addNode('JSXIdentifier', { name: tagStr(sSrc3) });
    const jsxIdAttr = addNode('JSXIdentifier', { name: tagStr(sSrc4) });
    const jsxContainer = addNode('JSXExpressionContainer', {
      expression: tagNode(cond),
    });
    const jsxAttr = addNode('JSXAttribute', {
      name: tagNode(jsxIdAttr),
      value: tagNode(jsxContainer),
    });
    const jsxOpen = addNode('JSXOpeningElement', {
      name: tagNode(jsxIdOpen),
      attributes: tagList(pushList([jsxAttr])),
      selfClosing: TAG_FALSE,
    });
    const jsxText = addNode('JSXText', {
      value: tagStr(sJsxText),
      raw: tagStr(sJsxText),
    });
    const jsxClose = addNode('JSXClosingElement', {
      name: tagNode(addNode('JSXIdentifier', { name: tagStr(sSrc3) })),
    });
    const jsxEl = addNode('JSXElement', {
      openingElement: tagNode(jsxOpen),
      children: tagList(pushList([jsxText])),
      closingElement: tagNode(jsxClose),
    });

    const retStmt = addNode('ReturnStatement', { argument: tagNode(jsxEl) });
    const blockStmt = addNode('BlockStatement', {
      body: tagList(pushList([retStmt])),
    });
    const arrowNoRet = addNode('ArrowFunctionExpression', {
      id: TAG_NULL,
      params: tagList(pushList([idTsAnn])),
      body: tagNode(blockStmt),
      generator: TAG_FALSE,
      async: TAG_TRUE,
      expression: TAG_FALSE,
    });
    const arrowWithRet = addNode('ArrowFunctionExpression', {
      id: TAG_NULL,
      params: tagList(emptyList),
      body: tagNode(arrowNoRet),
      generator: TAG_FALSE,
      async: TAG_FALSE,
      expression: TAG_TRUE,
      returnType: tagNode(
        addNode('TSTypeAnnotation', {
          typeAnnotation: tagNode(addNode('TSVoidKeyword', {})),
        }),
      ),
    });

    const declJs = addNode('VariableDeclarator', {
      id: tagNode(addNode('Identifier', { name: tagStr(sSrc1) })),
      init: tagNode(arrowWithRet),
    });
    const varDeclJs = addNode('VariableDeclaration', {
      declarations: tagList(pushList([declJs])),
      kind: tagStr(sConst),
    });
    const declTs = addNode('VariableDeclarator', {
      id: tagNode(addNode('Identifier', { name: tagStr(sSrc2) })),
      init: TAG_NULL,
      definite: TAG_TRUE,
    });
    const varDeclTs = addNode('VariableDeclaration', {
      declarations: tagList(pushList([declTs])),
      declare: TAG_FALSE,
      kind: tagStr(sConst),
    });
    const exprStmtDirective = addNode('ExpressionStatement', {
      expression: tagNode(
        addNode('Literal', { value: tagStr(sUseStrict), raw: tagStr(sRawStr) }),
      ),
      directive: tagStr(sUseStrict),
    });
    const exprStmtPlain = addNode('ExpressionStatement', {
      expression: tagNode(addNode('Identifier', { name: tagStr(sU4) })),
    });
    const ifStmt = addNode('IfStatement', {
      test: tagNode(addNode('Identifier', { name: tagStr(sU1) })),
      consequent: tagNode(exprStmtPlain),
      alternate: TAG_NULL,
    });
    const rootId = addNode(
      'Program',
      {
        body: tagList(
          pushList([exprStmtDirective, varDeclJs, varDeclTs, ifStmt]),
        ),
        sourceType: tagStr(sModule),
      },
      0,
      source.length,
    );

    const count = nodesSpec.length;
    const typeIds = nodesSpec.map((n) => typeIdOf(n.type));
    const valueStartsArr: number[] = [];
    const valuesWords: number[] = [];
    for (let i = 0; i < count; i++) {
      valueStartsArr.push(valuesWords.length);
      const tid = typeIds[i];
      const fCount = fieldCount(tid);
      const start = valuesWords.length;
      for (let f = 0; f < fCount; f++) valuesWords.push(TAG_UNDEF);
      for (const [fname, val] of Object.entries(nodesSpec[i].fields)) {
        valuesWords[start + fieldIdx(tid, fname)] = val;
      }
    }

    const stringBytesTotal = stringRecords.reduce((a, b) => a + b.length, 0);
    const blockCommentStart = source.indexOf('/*');
    const commentsSpec = [
      { kind: 0, start: 0, end: 5 },
      { kind: 1, start: blockCommentStart, end: source.length },
    ];
    const align4 = (n: number) => Math.ceil(n / 4) * 4;
    const typesOff = 40;
    const startsOff = align4(typesOff + count * 2);
    const endsOff = startsOff + count * 4;
    const valueStartsOff = endsOff + count * 4;
    const valuesOff = valueStartsOff + count * 4;
    const listsOff = valuesOff + valuesWords.length * 4;
    const stringsOff = listsOff + listsWords.length * 4;
    const numbersOff = stringsOff + stringBytesTotal;
    const tokenTypesOff = numbersOff + numbersArr.length * 8;
    const tokenStartsOff = align4(tokenTypesOff);
    const tokenEndsOff = tokenStartsOff;
    const commentsOff = tokenEndsOff;
    const sourceOff = commentsOff + commentsSpec.length * 12;

    const buildFrame = (flagsWord: number): Uint8Array => {
      const raw = new Uint8Array(sourceOff + srcBytes.length);
      const dv = new DataView(raw.buffer);
      dv.setUint32(0, flagsWord, true);
      dv.setUint32(4, rootId, true);
      dv.setUint32(8, count, true);
      dv.setUint32(12, valuesWords.length, true);
      dv.setUint32(16, listsWords.length, true);
      dv.setUint32(20, stringRecords.length, true);
      dv.setUint32(24, stringBytesTotal, true);
      dv.setUint32(28, numbersArr.length, true);
      dv.setUint32(36, commentsSpec.length, true);
      for (let i = 0; i < count; i++) {
        dv.setUint16(typesOff + i * 2, typeIds[i], true);
        dv.setUint32(startsOff + i * 4, nodesSpec[i].start, true);
        dv.setUint32(endsOff + i * 4, nodesSpec[i].end, true);
        dv.setUint32(valueStartsOff + i * 4, valueStartsArr[i], true);
      }
      for (let i = 0; i < valuesWords.length; i++) {
        dv.setUint32(valuesOff + i * 4, valuesWords[i], true);
      }
      for (let i = 0; i < listsWords.length; i++) {
        dv.setUint32(listsOff + i * 4, listsWords[i], true);
      }
      let sCursor = stringsOff;
      for (const buf of stringRecords) {
        raw.set(buf, sCursor);
        sCursor += buf.length;
      }
      for (let i = 0; i < numbersArr.length; i++) {
        dv.setFloat64(numbersOff + i * 8, numbersArr[i], true);
      }
      for (let i = 0; i < commentsSpec.length; i++) {
        dv.setUint32(commentsOff + i * 12, commentsSpec[i].kind, true);
        dv.setUint32(commentsOff + i * 12 + 4, commentsSpec[i].start, true);
        dv.setUint32(commentsOff + i * 12 + 8, commentsSpec[i].end, true);
      }
      raw.set(srcBytes, sourceOff);
      return raw;
    };

    const twoPassFrame = buildFrame(0);
    const singlePassFrame = buildFrame(2); // FLAG_STRICT_POST_ORDER
    const unalignedBacking = new Uint8Array(singlePassFrame.length + 5);
    unalignedBacking.set(singlePassFrame, 1);

    const decodedTwoPass = decodeFrame(twoPassFrame);
    const decodedSinglePass = decodeFrame(singlePassFrame);
    const decodedUnaligned = decodeFrame(
      unalignedBacking.subarray(1, 1 + singlePassFrame.length),
    );
    // Zero the input buffer after decode to prove commentData and strings are owned copies.
    singlePassFrame.fill(0);
    unalignedBacking.fill(0);

    expect(decodedSinglePass.nodes.length).toBe(decodedTwoPass.nodes.length);
    for (let id = 1; id <= count; id++) {
      const got = decodedSinglePass.nodes[id] as Record<string, unknown>;
      const gotUnaligned = decodedUnaligned.nodes[id] as Record<
        string,
        unknown
      >;
      const want = decodedTwoPass.nodes[id] as Record<string, unknown>;

      expect(Object.getPrototypeOf(got)).toBe(Object.prototype);
      expect(Object.keys(got)).toEqual(Object.keys(want));
      expect(Object.keys(gotUnaligned)).toEqual(Object.keys(want));
      for (const key of Object.keys(got)) {
        const desc = Object.getOwnPropertyDescriptor(got, key);
        expect(desc?.enumerable).toBe(true);
        expect(desc?.writable).toBe(true);
        expect(desc?.configurable).toBe(true);
      }
      // Verify parent identity points to the matching node index.
      const wantParent = want.parent as Record<string, unknown> | null;
      const gotParent = got.parent as Record<string, unknown> | null;
      if (wantParent === null) {
        expect(gotParent).toBeNull();
      } else {
        const parentIdx = decodedTwoPass.nodes.indexOf(wantParent as never);
        expect(parentIdx).toBeGreaterThan(0);
        expect(gotParent).toBe(decodedSinglePass.nodes[parentIdx]);
      }
    }
    expect(decodedSinglePass.ast).toEqual(decodedTwoPass.ast);
    expect(decodedUnaligned.ast).toEqual(decodedTwoPass.ast);
    expect(
      (decodedSinglePass.nodes[litBig] as Record<string, unknown>).value,
    ).toBe(BigInt('9007199254740993'));
    expect(
      (decodedSinglePass.nodes[litStr] as Record<string, unknown>).value,
    ).toBe('\ud800a');
    expect(
      (decodedSinglePass.nodes[idJs] as Record<string, unknown>).name,
    ).toBe('a');
    expect(
      (decodedSinglePass.nodes[idTs] as Record<string, unknown>).name,
    ).toBe('abc');
    expect(
      (decodedSinglePass.nodes[idTsAnn] as Record<string, unknown>).name,
    ).toBe('abcd');

    // Verify lazy comments getter caches and survives zeroing the source buffer.
    expect([...decodedSinglePass.commentData]).toEqual([
      0,
      0,
      5,
      1,
      blockCommentStart,
      source.length,
    ]);
    const commentsFirst = decodedSinglePass.comments;
    expect(decodedSinglePass.comments).toBe(commentsFirst);
    expect(commentsFirst).toEqual([
      { type: 'Line', value: ' c1', start: 0, end: 5 },
      {
        type: 'Block',
        value: ' c2 ',
        start: blockCommentStart,
        end: source.length,
      },
    ]);
    expect(decodedUnaligned.comments).toEqual(commentsFirst);
  });

  test('decodeFrame lazy comments getter does not retain the input ArrayBuffer', async () => {
    v8.setFlagsFromString('--expose_gc');
    const triggerGC = vm.runInNewContext('gc') as () => void;

    const decodeOwned = () => {
      // Build a large (~1 MiB) frame with a comment to catch any closure
      // context retaining `bytes` / `bytes.buffer`.
      const src = `// keep me\n${' '.repeat(1 << 20)}`;
      const srcBytes = Buffer.from(src, 'utf8');
      const count = 1;
      const valueCount = 2;
      const listWords = 1;
      const commentCount = 1;
      const align4 = (n: number) => Math.ceil(n / 4) * 4;
      const typesOff = 40;
      const startsOff = align4(typesOff + count * 2);
      const endsOff = startsOff + count * 4;
      const valueStartsOff = endsOff + count * 4;
      const valuesOff = valueStartsOff + count * 4;
      const listsOff = valuesOff + valueCount * 4;
      const commentsOff = listsOff + listWords * 4;
      const sourceOff = commentsOff + commentCount * 12;

      const input = new Uint8Array(sourceOff + srcBytes.length);
      const dv = new DataView(input.buffer);
      dv.setUint32(0, 2, true); // FLAG_STRICT_POST_ORDER
      dv.setUint32(4, 1, true); // root = 1
      dv.setUint32(8, count, true);
      dv.setUint32(12, valueCount, true);
      dv.setUint32(16, listWords, true);
      dv.setUint32(36, commentCount, true);
      dv.setUint16(typesOff, 0, true); // Program
      dv.setUint32(startsOff, 0, true);
      dv.setUint32(endsOff, src.length, true);
      dv.setUint32(valueStartsOff, 0, true);
      dv.setUint32(valuesOff, (2 << 29) | 0, true); // body: []
      dv.setUint32(valuesOff + 4, 7 << 29, true); // sourceType: undefined
      dv.setUint32(listsOff, 0, true);
      dv.setUint32(commentsOff, 0, true); // Line
      dv.setUint32(commentsOff + 4, 0, true);
      dv.setUint32(commentsOff + 8, 10, true);
      input.set(srcBytes, sourceOff);

      const inputBufferRef = new WeakRef(input.buffer);
      const decoded = decodeFrame(input);
      return { decoded, inputBufferRef };
    };

    const { decoded, inputBufferRef } = decodeOwned();
    // WeakRef targets cannot clear in the same job turn they were created.
    for (
      let attempt = 0;
      attempt < 5 && inputBufferRef.deref() !== undefined;
      attempt++
    ) {
      await new Promise<void>((resolve) => setImmediate(resolve));
      triggerGC();
    }
    expect(inputBufferRef.deref()).toBeUndefined();
    // Lazy comment materialization still works after input.buffer is collected.
    expect(decoded.comments).toEqual([
      { type: 'Line', value: ' keep me', start: 0, end: 10 },
    ]);
  });

  test('decodeFrame lazy token/comment columns survive scratch overwrite, unaligned stringBytes, and empty/comment-only frames', () => {
    const buildWithTokensAndComments = (
      source: string,
      tokens: Array<{ type: number; start: number; end: number }>,
      comments: Array<{ kind: number; start: number; end: number }>,
      extraUnalignedStringBytes = 0,
    ): Uint8Array => {
      const srcBytes = Buffer.from(source, 'utf8');
      const count = 1;
      const valueCount = 2;
      const listWords = 1;
      const align4 = (n: number) => Math.ceil(n / 4) * 4;
      const typesOff = 40;
      const startsOff = align4(typesOff + count * 2);
      const endsOff = startsOff + count * 4;
      const valueStartsOff = endsOff + count * 4;
      const valuesOff = valueStartsOff + count * 4;
      const listsOff = valuesOff + valueCount * 4;
      const stringsOff = listsOff + listWords * 4;
      const tokenTypesOff = stringsOff + extraUnalignedStringBytes;
      const tokenStartsOff = align4(tokenTypesOff + tokens.length);
      const tokenEndsOff = tokenStartsOff + tokens.length * 4;
      const commentsOff = tokenEndsOff + tokens.length * 4;
      const sourceOff = commentsOff + comments.length * 12;

      const raw = new Uint8Array(sourceOff + srcBytes.length);
      const dv = new DataView(raw.buffer);
      dv.setUint32(0, 2, true); // FLAG_STRICT_POST_ORDER
      dv.setUint32(4, 1, true); // root = 1
      dv.setUint32(8, count, true);
      dv.setUint32(12, valueCount, true);
      dv.setUint32(16, listWords, true);
      dv.setUint32(24, extraUnalignedStringBytes, true);
      dv.setUint32(32, tokens.length, true);
      dv.setUint32(36, comments.length, true);
      dv.setUint16(typesOff, 0, true); // Program
      dv.setUint32(startsOff, 0, true);
      dv.setUint32(endsOff, source.length, true);
      dv.setUint32(valueStartsOff, 0, true);
      dv.setUint32(valuesOff, (2 << 29) | 0, true);
      dv.setUint32(valuesOff + 4, 7 << 29, true);
      dv.setUint32(listsOff, 0, true);
      for (let i = 0; i < tokens.length; i++) {
        raw[tokenTypesOff + i] = tokens[i].type;
        dv.setUint32(tokenStartsOff + i * 4, tokens[i].start, true);
        dv.setUint32(tokenEndsOff + i * 4, tokens[i].end, true);
      }
      for (let i = 0; i < comments.length; i++) {
        dv.setUint32(commentsOff + i * 12, comments[i].kind, true);
        dv.setUint32(commentsOff + i * 12 + 4, comments[i].start, true);
        dv.setUint32(commentsOff + i * 12 + 8, comments[i].end, true);
      }
      raw.set(srcBytes, sourceOff);
      return raw;
    };

    // Simulate a single shared scratch buffer overwritten by two sequential frames.
    const frameA = buildWithTokensAndComments(
      '// first\nconst a = 1;',
      [
        { type: 1, start: 9, end: 14 },
        { type: 0, start: 15, end: 16 },
        { type: 4, start: 19, end: 20 },
      ],
      [{ kind: 0, start: 0, end: 8 }],
    );
    const frameB = buildWithTokensAndComments(
      '/* second */ let b = 2;',
      [
        { type: 1, start: 13, end: 16 },
        { type: 0, start: 17, end: 18 },
      ],
      [{ kind: 1, start: 0, end: 12 }],
    );
    const scratch = new Uint8Array(Math.max(frameA.length, frameB.length));
    scratch.set(frameA);
    const decodedA = decodeFrame(scratch.subarray(0, frameA.length));
    // Overwrite scratch with frame B BEFORE accessing any lazy getter on decodedA.
    scratch.fill(0xff);
    scratch.set(frameB);
    const decodedB = decodeFrame(scratch.subarray(0, frameB.length));
    scratch.fill(0);

    // Lazy getters must be cached and completely detached from scratch.
    expect(decodedA.tokenTypes).toBe(decodedA.tokenTypes);
    expect(decodedA.tokenStarts).toBe(decodedA.tokenStarts);
    expect(decodedA.tokenEnds).toBe(decodedA.tokenEnds);
    expect(decodedA.commentData).toBe(decodedA.commentData);
    expect([...decodedA.tokenTypes]).toEqual([1, 0, 4]);
    expect([...decodedA.tokenStarts]).toEqual([9, 15, 19]);
    expect([...decodedA.tokenEnds]).toEqual([14, 16, 20]);
    expect([...decodedA.commentData]).toEqual([0, 0, 8]);
    expect(decodedA.comments).toEqual([
      { type: 'Line', value: ' first', start: 0, end: 8 },
    ]);

    expect([...decodedB.tokenTypes]).toEqual([1, 0]);
    expect([...decodedB.tokenStarts]).toEqual([13, 17]);
    expect([...decodedB.tokenEnds]).toEqual([16, 18]);
    expect([...decodedB.commentData]).toEqual([1, 0, 12]);
    expect(decodedB.comments).toEqual([
      { type: 'Block', value: ' second ', start: 0, end: 12 },
    ]);

    // Unaligned tokenTypesOffset (extraUnalignedStringBytes = 1) falls back via DataView.
    const unalignedStringsFrame = buildWithTokensAndComments(
      '// u\nlet x;',
      [
        { type: 1, start: 5, end: 8 },
        { type: 0, start: 9, end: 10 },
      ],
      [{ kind: 0, start: 0, end: 4 }],
      1,
    );
    const decodedUnaligned = decodeFrame(unalignedStringsFrame);
    unalignedStringsFrame.fill(0);
    expect([...decodedUnaligned.tokenTypes]).toEqual([1, 0]);
    expect([...decodedUnaligned.tokenStarts]).toEqual([5, 9]);
    expect([...decodedUnaligned.tokenEnds]).toEqual([8, 10]);
    expect([...decodedUnaligned.commentData]).toEqual([0, 0, 4]);
    expect(decodedUnaligned.comments).toEqual([
      { type: 'Line', value: ' u', start: 0, end: 4 },
    ]);

    // Empty token+comment frame and comment-only frame.
    const emptyDecoded = decodeFrame(buildWithTokensAndComments('', [], []));
    expect(emptyDecoded.tokenTypes.length).toBe(0);
    expect(emptyDecoded.tokenStarts.length).toBe(0);
    expect(emptyDecoded.tokenEnds.length).toBe(0);
    expect(emptyDecoded.commentData.length).toBe(0);
    expect(emptyDecoded.comments).toEqual([]);

    const commentOnly = decodeFrame(
      buildWithTokensAndComments(
        '// solo',
        [],
        [{ kind: 0, start: 0, end: 7 }],
      ),
    );
    expect(commentOnly.tokenTypes.length).toBe(0);
    expect([...commentOnly.commentData]).toEqual([0, 0, 7]);
    expect(commentOnly.comments).toEqual([
      { type: 'Line', value: ' solo', start: 0, end: 7 },
    ]);

    // Node.js Buffer inputs must also detach their lazy packed token/comment store
    // (Buffer.prototype.slice returns a shared view, unlike Uint8Array.prototype.slice).
    const nodeBuf = Buffer.from(frameA);
    const decodedFromNodeBuf = decodeFrame(nodeBuf);
    nodeBuf.fill(0);
    expect(decodedFromNodeBuf.tokenTypes.buffer).not.toBe(nodeBuf.buffer);
    expect([...decodedFromNodeBuf.tokenTypes]).toEqual([1, 0, 4]);
    expect([...decodedFromNodeBuf.tokenStarts]).toEqual([9, 15, 19]);
    expect([...decodedFromNodeBuf.tokenEnds]).toEqual([14, 16, 20]);
    expect([...decodedFromNodeBuf.commentData]).toEqual([0, 0, 8]);
    expect(decodedFromNodeBuf.comments).toEqual([
      { type: 'Line', value: ' first', start: 0, end: 8 },
    ]);

    // releaseFrameNodes drops the reference on DecodedFrame without mutating retained arrays.
    const retainedNodes = decodedA.nodes;
    expect(retainedNodes.length).toBe(2);
    releaseFrameNodes(decodedA);
    expect(decodedA.nodes.length).toBe(0);
    expect(retainedNodes.length).toBe(2);
    expect(retainedNodes[1]).toBe(decodedA.ast);
  });

  test('token-builder decodes leading-zero \\u{...} escapes and parses regex literals without pinning RegExp.input', () => {
    // Espree identifier (code 0) with >6 hex digits (leading zeros) per ECMAScript §12.9.4.
    const identSrc = '\\u{00000061}b\\u{0000000000000063}';
    const identTok = buildToken(0, 0, identSrc.length, identSrc, [0]);
    expect(identTok.type).toBe('Identifier');
    expect(identTok.value).toBe('abc');

    // Astral codepoint with leading zeros (U+10FFFF is max valid code point).
    const maxCpSrc = '\\u{000010ffff}';
    const maxCpTok = buildToken(0, 0, maxCpSrc.length, maxCpSrc, [0]);
    expect(maxCpTok.value).toBe(String.fromCodePoint(0x10ffff));

    // Out-of-range (>0x10FFFF) and empty braces fall back verbatim without overflow.
    const overflowSrc = '\\u{110000}_\\u{10000000000000000}_\\u{}';
    const overflowTok = buildToken(0, 0, overflowSrc.length, overflowSrc, [0]);
    expect(overflowTok.value).toBe(overflowSrc);

    // Espree private identifier (code 9) strips '#' and decodes leading-zero escapes.
    const privSrc = '#f\\u{0000006f}o';
    const privTok = buildToken(9, 0, privSrc.length, privSrc, [0]);
    expect(privTok.type).toBe('PrivateIdentifier');
    expect(privTok.value).toBe('foo');

    // Regex literal (code 5) parses pattern and flags without calling RegExp.exec
    // (preserving V8 RegExp.input so large source strings are never globally pinned).
    /sentinel/.exec('sentinel-input');
    const regexCases: Array<[string, { pattern: string; flags: string }]> = [
      ['/foo/gi', { pattern: 'foo', flags: 'gi' }],
      ['/a\\/b/u', { pattern: 'a\\/b', flags: 'u' }],
      ['/[a/b]/ms', { pattern: '[a/b]', flags: 'ms' }],
      ['/no-flags/', { pattern: 'no-flags', flags: '' }],
      ['/bad-flag/G', { pattern: '', flags: '' }],
      ['/unterminated', { pattern: '', flags: '' }],
    ];
    for (const [src, expectedRegex] of regexCases) {
      const tok = buildToken(5, 0, src.length, src, [0]);
      expect(tok.type).toBe('RegularExpression');
      expect(tok.value).toBe(src);
      expect(tok.regex).toEqual(expectedRegex);
    }
    expect(RegExp.input).toBe('sentinel-input');
  });
});
