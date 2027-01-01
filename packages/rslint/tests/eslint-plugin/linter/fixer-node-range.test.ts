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
import { applyOptionDefaults } from '../../../src/eslint-plugin/linter/options-defaults.js';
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
    const mergedNull = applyOptionDefaults([nullUser], undefined, [
      nullDefault,
    ]);
    expect(Object.getPrototypeOf(mergedNull[0])).toBeNull();
    expect(mergedNull[0]).toEqual(
      Object.assign(Object.create(null) as Record<string, unknown>, {
        a: 1,
        b: [2],
      }),
    );
  });

  test('preserves deeply frozen preset WeakMap identity while copy-on-write filling nested schema defaults', () => {
    const fn = () => 'ok';
    const sym = Symbol('tag');
    const frozenPreset = Object.freeze({ id: 'preset-v1' });
    const shallowFrozenWithMutable = Object.freeze({ items: ['a'] });
    const frozenDefault = Object.freeze({
      cb: fn,
      sym,
      preset: frozenPreset,
      shallow: shallowFrozenWithMutable,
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
    (mergedFrozen[0].shallow as { items: string[] }).items.push('mutated');
    expect(shallowFrozenWithMutable.items).toEqual(['a']);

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
        expect(f1[0].enabled.includes(f1[0].preset)).toBe(true);
        expect(f1[0].enabled).not.toBe(f2[0].enabled);
        f1[0].enabled.push({ name: 'extra' });
        expect(f2[0].enabled).toEqual([frozenSharedPreset]);
      }
    }

    const untouchedPreset = Object.freeze({ id: 'keep-identity' });
    const frozenNested = Object.freeze({ a: 1 });
    const frozenDate = new Date('2026-07-01T00:00:00.000Z');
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
          when: {
            type: 'object',
            properties: {
              extra: { type: 'string', default: 'attached-to-cloned-date' },
            },
          },
        },
      },
    ];
    for (const userOpts of [[], [{}]]) {
      const filled = applyOptionDefaults(userOpts, schemaWithNestedDefaults, [
        Object.freeze({
          nested: frozenNested,
          preset: untouchedPreset,
          when: frozenDate,
        }),
      ]) as Array<{
        nested: { a: number; b: boolean };
        preset: { id: string };
        when: Date & { extra?: string };
      }>;
      expect(filled[0].nested).toEqual({ a: 1, b: true });
      expect(filled[0].nested).not.toBe(frozenNested);
      expect(frozenNested).toEqual({ a: 1 });
      expect(filled[0].preset).toBe(untouchedPreset);
      expect(filled[0].when).toBeInstanceOf(Date);
      expect(filled[0].when).not.toBe(frozenDate);
      expect(filled[0].when.getTime()).toBe(frozenDate.getTime());
      expect(filled[0].when.extra).toBe('attached-to-cloned-date');
      expect('extra' in frozenDate).toBe(false);
    }
  });

  test('preserves intra-file reference aliasing across mutable defaults while isolating separate files', () => {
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
  });

  test('merges class-instance defaults on plain overrides, fills schema defaults via copy-on-write, and preserves untouched instance methods', () => {
    class CustomMatcher {
      readonly match = () => true;
      constructor(public readonly pattern: string) {}
    }
    const userRe = /bar/g;
    const defaultRe = /foo/i;
    const defaultDate = Object.freeze(new Date('2025-01-01T00:00:00.000Z'));
    const userMap = new Map([['k', 1]]);
    const userInst = new CustomMatcher('hello');
    const mergedSpecial = applyOptionDefaults(
      [{ re: userRe, map: userMap, inst: userInst }],
      undefined,
      [
        {
          re: defaultRe,
          date: defaultDate,
          map: { fallback: true },
          inst: { fallback: true },
        },
      ],
    ) as Array<{
      re: RegExp;
      date: Date;
      map: Map<string, number>;
      inst: CustomMatcher;
    }>;
    expect(mergedSpecial[0].re).toBeInstanceOf(RegExp);
    expect(mergedSpecial[0].re.source).toBe('bar');
    expect(mergedSpecial[0].re.flags).toBe('g');
    expect(mergedSpecial[0].date).toBeInstanceOf(Date);
    expect(mergedSpecial[0].date.toISOString()).toBe(
      '2025-01-01T00:00:00.000Z',
    );
    expect(mergedSpecial[0].date).not.toBe(defaultDate);
    expect(mergedSpecial[0].map).toBeInstanceOf(Map);
    expect(mergedSpecial[0].map.get('k')).toBe(1);
    expect(mergedSpecial[0].inst).toBeInstanceOf(CustomMatcher);
    expect(mergedSpecial[0].inst.pattern).toBe('hello');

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
    expect(overridden[0].policy.mode).toBe('strict');
    expect(overridden[0].policy.warn).toBe(false);
    overridden[0].policy.sub.level = 99;
    expect(sharedPolicy.sub.level).toBe(1);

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

    // 4. Non-enumerable default properties never shadow explicit user overrides,
    //    and enumerable symbol keys on defaults survive both merge and cloning.
    const hiddenDefault = Object.defineProperty({}, 'warn', {
      value: false,
      enumerable: false,
    });
    const mergedHidden = applyOptionDefaults([{ warn: true }], undefined, [
      hiddenDefault,
    ]) as Array<{ warn?: boolean }>;
    expect(mergedHidden[0].warn).toBe(true);

    const marked = Symbol('marked');
    const symbolDefault = { [marked]: 'strict', nested: { flag: true } };
    for (const userOpts of [[], [{ warn: true }]]) {
      const mergedSym = applyOptionDefaults(userOpts, undefined, [
        symbolDefault,
      ]) as Array<Record<PropertyKey, unknown>>;
      expect(mergedSym[0][marked]).toBe('strict');
      expect(mergedSym[0].nested).toEqual({ flag: true });
      expect(mergedSym[0].nested).not.toBe(symbolDefault.nested);
    }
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

    // 5. Transparent Proxy defaults merge on partial plain overrides and fill
    //    schema defaults on the real Proxy receiver (matching ESLint).
    const proxyOverrideTarget = { mode: 'strict', warn: true };
    const proxyOverride = applyOptionDefaults(
      [{ policy: { warn: false } }],
      undefined,
      [{ policy: new Proxy(proxyOverrideTarget, {}) }],
    ) as Array<{ policy: { mode: string; warn: boolean } }>;
    expect(proxyOverride[0].policy).toEqual({ mode: 'strict', warn: false });
    expect(proxyOverrideTarget.warn).toBe(true);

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

    // 6. Built-in objects (`Uint8Array`, `RegExp`) also follow ESLint's
    //    non-null, non-array object merge and schema-fill semantics while
    //    keeping shared defaults untouched.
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

  test('clones Node Buffers and sibling binary views over one shared per-file ArrayBuffer', () => {
    const srcBytes = new Uint8Array([0, 1, 2]);
    const srcView = new DataView(srcBytes.buffer, 1);
    const srcBuf = new ArrayBuffer(4);
    new Uint8Array(srcBuf).set([9, 8, 7, 6]);
    const srcPrefix = Buffer.from('hi');

    const defaultOpts = [
      {
        prefix: srcPrefix,
        bytes: srcBytes,
        view: srcView,
        buf: srcBuf,
      },
    ];
    type BinOpt = {
      prefix: Buffer;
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

      // Node Buffer retains Buffer prototype and methods.
      expect(Buffer.isBuffer(fileA[0].prefix)).toBe(true);
      expect(fileA[0].prefix.readUInt16BE(0)).toBe(0x6869);

      // Sibling views share one private backing ArrayBuffer within a file.
      expect(fileA[0].bytes.buffer).toBe(fileA[0].view.buffer);
      expect(fileA[0].bytes.buffer).not.toBe(srcBytes.buffer);
      expect(fileA[0].view.getUint8(0)).toBe(1);
      fileA[0].bytes[1] = 42;
      expect(fileA[0].view.getUint8(0)).toBe(42);

      // Writes are isolated from other files and from the shared default.
      expect(fileB[0].bytes.buffer).toBe(fileB[0].view.buffer);
      expect(fileB[0].bytes.buffer).not.toBe(fileA[0].bytes.buffer);
      expect(fileB[0].bytes[1]).toBe(1);
      expect(fileB[0].view.getUint8(0)).toBe(1);
      expect(srcBytes[1]).toBe(1);

      fileA[0].prefix[0] = 0x58;
      expect(fileB[0].prefix.toString()).toBe('hi');
      expect(srcPrefix.toString()).toBe('hi');

      new Uint8Array(fileA[0].buf)[0] = 77;
      expect([...new Uint8Array(fileB[0].buf)]).toEqual([9, 8, 7, 6]);
    }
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
