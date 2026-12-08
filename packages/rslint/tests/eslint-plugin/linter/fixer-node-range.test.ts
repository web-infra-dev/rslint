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
import { lintFile } from '../../../src/eslint-plugin/linter/ecma-language-plugin.js';
import {
  buildLineStartOffsets,
  buildUtf16ToByteMap,
  createLineCursor,
  createUtf16ToByteMapper,
  offsetToLineColumn,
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
