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
import { describe, test, expect } from 'rstack/test';

import { makeFixer } from '../../../src/eslint-plugin/linter/fixer.js';
import {
  lintFile,
  lintFileWithContext,
  prepareLintContext,
} from '../../../src/eslint-plugin/linter/ecma-language-plugin.js';
import { applyDisableDirectives } from '../../../src/eslint-plugin/linter/apply-disable-directives.js';
import {
  buildDiagnostic,
  getDiagnosticStartLoc,
  type Diagnostic,
} from '../../../src/eslint-plugin/linter/diagnostic-builder.js';
import {
  parseDirectiveRuleIds,
  type EngineDisableDirective,
} from '../../../src/eslint-plugin/source-code/directive-comments.js';
import {
  applyDeclaredGlobals,
  makeScopeManagerFactory,
} from '../../../src/languages/js/scope-factory.js';
import {
  buildLineStartOffsets,
  buildUtf16ToByteMap,
  createLineCursor,
  createUtf16ToByteMapper,
  offsetToLineColumn,
  type LocPosition,
} from '../../../src/languages/js/positions.js';
import { decodeFrame } from '../../../src/languages/js/frame.js';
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
});

function makeMinimalProgramFrame(
  srcBytes: Uint8Array,
  utf16Length: number,
  tokens: Array<{ type: number; start: number; end: number }> = [],
): Uint8Array {
  const count = 1;
  const valueCount = 3;
  const listWords = 1;
  const tokenCount = tokens.length;
  const align4 = (n: number) => Math.ceil(n / 4) * 4;
  const types = 40;
  const starts = align4(types + count * 2);
  const ends = starts + count * 4;
  const valueStarts = ends + count * 4;
  const values = valueStarts + count * 4;
  const lists = values + valueCount * 4;
  const tokenTypesOffset = lists + listWords * 4;
  const tokenStartsOffset = align4(tokenTypesOffset + tokenCount);
  const tokenEndsOffset = tokenStartsOffset + tokenCount * 4;
  const sourceOffset = tokenEndsOffset + tokenCount * 4;

  const raw = new Uint8Array(sourceOffset + srcBytes.length);
  const view = new DataView(raw.buffer);
  view.setUint32(4, 1, true); // root = 1
  view.setUint32(8, count, true);
  view.setUint32(12, valueCount, true);
  view.setUint32(16, listWords, true);
  view.setUint32(32, tokenCount, true);

  view.setUint16(types, 0, true); // Program
  view.setUint32(starts, 0, true);
  view.setUint32(ends, utf16Length, true);
  view.setUint32(valueStarts, 0, true);
  view.setUint32(values, (2 << 29) | 0, true); // body = empty list at 0
  for (let i = 1; i < valueCount; i++) {
    view.setUint32(values + i * 4, 7 << 29, true);
  }
  view.setUint32(lists, 0, true);
  for (let i = 0; i < tokenCount; i++) {
    raw[tokenTypesOffset + i] = tokens[i].type;
    view.setUint32(tokenStartsOffset + i * 4, tokens[i].start, true);
    view.setUint32(tokenEndsOffset + i * 4, tokens[i].end, true);
  }
  raw.set(srcBytes, sourceOffset);
  return raw;
}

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
});

// ─────────────────────────────────────────────────────────────────────
// Reference linear applyDisableDirectives oracle + 2,000-case fuzz test
// ─────────────────────────────────────────────────────────────────────

function referenceApplyDisableDirectives(opts: {
  directives: readonly EngineDisableDirective[];
  diagnostics: readonly Diagnostic[];
  lineStartOffsets: readonly number[];
}): Diagnostic[] {
  if (opts.diagnostics.length === 0) return [];
  if (opts.directives.length === 0) return opts.diagnostics.slice();

  interface RefBlock {
    type: 'disable' | 'enable';
    line: number;
    column: number;
    ruleId: string | null;
  }
  const blockDirectives: RefBlock[] = [];
  const lineDisabled = new Map<number, Set<string> | null>();

  for (const d of opts.directives) {
    const ruleIds = parseDirectiveRuleIds(d.value);
    if (d.type === 'disable' || d.type === 'enable') {
      if (ruleIds === null) {
        blockDirectives.push({
          type: d.type,
          line: d.startLine,
          column: d.startColumn,
          ruleId: null,
        });
      } else {
        for (const r of ruleIds) {
          blockDirectives.push({
            type: d.type,
            line: d.startLine,
            column: d.startColumn,
            ruleId: r,
          });
        }
      }
    } else {
      const targetLine =
        d.type === 'disable-line' ? d.startLine : d.endLine + 1;
      if (ruleIds === null) {
        lineDisabled.set(targetLine, null);
      } else {
        const existing = lineDisabled.get(targetLine);
        if (existing !== null) {
          if (existing === undefined) {
            lineDisabled.set(targetLine, new Set(ruleIds));
          } else {
            for (const r of ruleIds) existing.add(r);
          }
        }
      }
    }
  }
  blockDirectives.sort((a, b) => a.line - b.line || a.column - b.column);

  if (blockDirectives.length === 0 && lineDisabled.size === 0) {
    return opts.diagnostics.slice();
  }

  const refIsLineDisabled = (loc: LocPosition, ruleName: string): boolean => {
    let targetLine: number;
    if (loc.column >= 0) {
      targetLine = loc.line;
    } else if (!(loc.column >= -1)) {
      targetLine = loc.line - 1;
    } else {
      return false;
    }
    const entry = lineDisabled.get(targetLine);
    if (entry === undefined) return false;
    return entry === null || entry.has(ruleName);
  };

  const refIsBlockDisabled = (loc: LocPosition, ruleName: string): boolean => {
    let active = 0;
    for (let i = 0; i < blockDirectives.length; i++) {
      const dir = blockDirectives[i];
      if (!(
        dir.line < loc.line ||
        (dir.line === loc.line && dir.column <= loc.column)
      )) {
        break;
      }
      if (dir.ruleId === null || dir.ruleId === ruleName) {
        if (dir.type === 'disable') {
          active++;
        } else {
          active = 0;
        }
      }
    }
    return active > 0;
  };

  const out: Diagnostic[] = [];
  for (const d of opts.diagnostics) {
    const loc =
      getDiagnosticStartLoc(d) ??
      (opts.lineStartOffsets.length === 0
        ? { line: 1, column: d.startPos }
        : offsetToLineColumn(d.startPos, opts.lineStartOffsets));
    if (lineDisabled.size > 0 && refIsLineDisabled(loc, d.ruleName)) {
      continue;
    }
    if (blockDirectives.length > 0 && refIsBlockDisabled(loc, d.ruleName)) {
      continue;
    }
    out.push(d);
  }
  return out;
}

describe('applyDisableDirectives rule-bucketed binary search differential parity', () => {
  test('wildcard disable followed by specific enable (and vice versa) matches ESLint state machine', () => {
    const lso = [0, 20, 40, 60, 80, 100];
    const directives: EngineDisableDirective[] = [
      {
        type: 'disable',
        value: '',
        startLine: 1,
        startColumn: 0,
        endLine: 1,
      },
      {
        type: 'enable',
        value: 'no-console',
        startLine: 2,
        startColumn: 0,
        endLine: 2,
      },
      {
        type: 'disable',
        value: 'no-console, no-alert',
        startLine: 4,
        startColumn: 5,
        endLine: 4,
      },
      {
        type: 'enable',
        value: '',
        startLine: 5,
        startColumn: 0,
        endLine: 5,
      },
      {
        type: 'disable',
        value: 'no-debugger',
        startLine: 6,
        startColumn: 0,
        endLine: 6,
      },
    ];
    const diagnostics: Diagnostic[] = [
      // Line 3: no-console re-enabled by specific enable, no-alert still suppressed by wildcard!
      { ruleName: 'no-console', message: 'c3', startPos: 42, endPos: 45 },
      { ruleName: 'no-alert', message: 'a3', startPos: 42, endPos: 45 },
      // Line 4 col 4 (before col 5 disable): no-console still enabled!
      { ruleName: 'no-console', message: 'c4-pre', startPos: 64, endPos: 65 },
      // Line 4 col 5 (exact boundary): no-console disabled again!
      { ruleName: 'no-console', message: 'c4-at', startPos: 65, endPos: 66 },
      // Line 5 col 2 (after wildcard enable): both no-console and no-alert re-enabled!
      { ruleName: 'no-console', message: 'c5', startPos: 82, endPos: 84 },
      { ruleName: 'no-alert', message: 'a5', startPos: 82, endPos: 84 },
    ];

    const actual = applyDisableDirectives({
      directives,
      diagnostics,
      lineStartOffsets: lso,
    });
    const expected = referenceApplyDisableDirectives({
      directives,
      diagnostics,
      lineStartOffsets: lso,
    });
    expect(actual).toEqual(expected);
    expect(actual.map((d) => d.message)).toEqual(['c3', 'c4-pre', 'c5', 'a5']);
  });

  test('2,000 randomized directive + diagnostic streams have 0 differences vs linear oracle', () => {
    let seed = 0x9e3779b9;
    const nextRand = (): number => {
      seed = (Math.imul(seed, 1664525) + 1013904223) >>> 0;
      return seed;
    };
    const pick = <T>(arr: readonly T[]): T => arr[nextRand() % arr.length];

    const rules = [
      'plugin/r0',
      'plugin/r1',
      'plugin/r2',
      'plugin/r3',
      'plugin/r4',
      'plugin/r5',
      'other/unmentioned',
    ] as const;
    const dirKinds = [
      'disable',
      'enable',
      'disable',
      'enable',
      'disable-line',
      'disable-next-line',
    ] as const;
    const specialCols = [-2, -1.5, -1, -0.5, 0, 1, 5, 12, 999];
    const fixer = makeFixer();
    const dummyText = Array.from(
      { length: 30 },
      (_, i) => `const line_${i} = ${i};`,
    ).join('\n');
    const lso = buildLineStartOffsets(dummyText);

    for (let caseIdx = 0; caseIdx < 2000; caseIdx++) {
      // Span fast-path (0..4) and indexed binary-search (5..45) directive counts.
      const dirCount =
        caseIdx < 200 ? caseIdx % 7 : (nextRand() % 42) + (caseIdx % 5);
      const diagCount =
        caseIdx < 200 ? (caseIdx * 3) % 6 : (nextRand() % 45) + 1;

      const directives: EngineDisableDirective[] = [];
      for (let i = 0; i < dirCount; i++) {
        const type = pick(dirKinds);
        // Cluster lines/columns tightly on odd cases to force same-(line, col) ties.
        const maxLines = caseIdx % 2 === 0 ? 28 : 6;
        const startLine = (nextRand() % maxLines) + 1;
        const startColumn =
          caseIdx % 2 === 0 ? nextRand() % 20 : (nextRand() % 3) * 4;
        const endLine =
          type === 'disable-next-line' && nextRand() % 5 === 0
            ? startLine + (nextRand() % 3)
            : startLine;

        const mode = nextRand() % 5;
        let value: string;
        if (mode === 0) {
          value = nextRand() % 2 === 0 ? '' : '   ';
        } else if (mode === 1) {
          value = pick(rules);
        } else if (mode === 2) {
          value = `${pick(rules)}, ${pick(rules)}`;
        } else if (mode === 3) {
          value = `${pick(rules)}, ${pick(rules)}, ${pick(rules)} -- reason`;
        } else {
          value = '-- justification-only wildcard';
        }

        directives.push({
          type,
          value,
          startLine,
          startColumn,
          endLine,
        });
      }

      const diagnostics: Diagnostic[] = [];
      for (let j = 0; j < diagCount; j++) {
        const ruleName = pick(rules);
        const locKind = nextRand() % 5;
        if (locKind === 0) {
          // Raw offset diagnostic
          const pos = nextRand() % (dummyText.length + 1);
          diagnostics.push({
            ruleName,
            message: `m${j}`,
            startPos: pos,
            endPos: pos,
          });
        } else if (locKind === 1) {
          // Special column (including -1, -2, -0.5, 999)
          const line = (nextRand() % 32) - 1; // includes 0 and past-EOF
          const col = pick(specialCols);
          const built = buildDiagnostic({
            ruleName,
            descriptor: { loc: { line, column: col }, message: `m${j}` },
            text: dummyText,
            messages: {},
            fixer,
            collectFixes: false,
            suggestionsMode: 'off',
            lsoCache: lso,
          });
          if (built) diagnostics.push(built);
        } else if (locKind === 2) {
          // Omitted column -> declaredStartLoc.column === NaN
          const line = (nextRand() % 30) + 1;
          const built = buildDiagnostic({
            ruleName,
            descriptor: { loc: { line } as never, message: `m${j}` },
            text: dummyText,
            messages: {},
            fixer,
            collectFixes: false,
            suggestionsMode: 'off',
            lsoCache: lso,
          });
          if (built) diagnostics.push(built);
        } else if (locKind === 3) {
          // Explicit null column -> coerced to 0
          const line = (nextRand() % 30) + 1;
          const built = buildDiagnostic({
            ruleName,
            descriptor: {
              loc: { line, column: null } as never,
              message: `m${j}`,
            },
            text: dummyText,
            messages: {},
            fixer,
            collectFixes: false,
            suggestionsMode: 'off',
            lsoCache: lso,
          });
          if (built) diagnostics.push(built);
        } else {
          // Exact tie probe on an existing directive's (startLine, startColumn)
          const refDir = directives.length > 0 ? pick(directives) : undefined;
          const line = refDir ? refDir.startLine : 1;
          const col = refDir ? refDir.startColumn + ((nextRand() % 3) - 1) : 0;
          const built = buildDiagnostic({
            ruleName,
            descriptor: { loc: { line, column: col }, message: `m${j}` },
            text: dummyText,
            messages: {},
            fixer,
            collectFixes: false,
            suggestionsMode: 'off',
            lsoCache: lso,
          });
          if (built) diagnostics.push(built);
        }
      }

      const useEmptyLso = caseIdx % 37 === 0;
      const effectiveLso = useEmptyLso ? [] : lso;
      const actual = applyDisableDirectives({
        directives,
        diagnostics,
        lineStartOffsets: effectiveLso,
      });
      const expected = referenceApplyDisableDirectives({
        directives,
        diagnostics,
        lineStartOffsets: effectiveLso,
      });
      expect(actual).toEqual(expected);
    }
  });
});

// ─────────────────────────────────────────────────────────────────────
// Pre-computed config globals + deeply-frozen PreparedLintContext tests
// ─────────────────────────────────────────────────────────────────────

describe('applyDeclaredGlobals caching and PreparedLintContext mutation safety', () => {
  test('applyDeclaredGlobals caches frozen plain-data globals maps, re-reads mutable globals, and preserves inline global overrides', () => {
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

    // Subsequent call without inlineGlobals proves cached table was not mutated by inlineGlobals overlay.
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
      undefined,
      loadedPlugins,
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
      undefined,
      loadedPlugins,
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
});
