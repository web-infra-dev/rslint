import { describe, expect, test } from 'rstack/test';
import { applyEdits } from '../src/edits.ts';

const code = 'let a = 1;';

describe('applyEdits', () => {
  test('applies several edits as one change', () => {
    expect(
      applyEdits(code, [
        { startPos: 8, endPos: 9, text: '2' },
        { startPos: 0, endPos: 3, text: 'var' },
      ]),
    ).toBe('var a = 2;');
  });

  test('keeps a byte order mark outside the edit offsets', () => {
    expect(
      applyEdits('\uFEFFlet a;', [{ startPos: 0, endPos: 3, text: 'var' }]),
    ).toBe('\uFEFFvar a;');
  });

  test('uses the replacement BOM without duplicating the original', () => {
    expect(
      applyEdits('\uFEFFlet a;', [
        { startPos: 0, endPos: 3, text: '\uFEFFvar' },
      ]),
    ).toBe('\uFEFFvar a;');
  });

  test('removes the byte order mark for an edit starting at -1', () => {
    expect(
      applyEdits('\uFEFFlet a;', [{ startPos: -1, endPos: 0, text: '' }]),
    ).toBe('let a;');
  });

  test('rejects overlapping edits', () => {
    expect(() =>
      applyEdits(code, [
        { startPos: 0, endPos: 5, text: '' },
        { startPos: 4, endPos: 6, text: '' },
      ]),
    ).toThrow('overlap');
  });

  test('rejects inverted ranges', () => {
    expect(() =>
      applyEdits(code, [{ startPos: 5, endPos: 3, text: '' }]),
    ).toThrow('inverted');
  });

  test.each([
    ['startPos below -1', { startPos: -2, endPos: 0, text: '' }, 'negative'],
    ['negative endPos', { startPos: -1, endPos: -1, text: '' }, 'negative'],
    [
      'endPos past EOF',
      { startPos: 0, endPos: code.length + 1, text: '' },
      'exceeds source length',
    ],
    [
      'startPos past EOF',
      { startPos: code.length + 1, endPos: code.length + 1, text: 'x' },
      'exceeds source length',
    ],
    ['non-integer startPos', { startPos: 1.5, endPos: 2, text: '' }, 'integer'],
    ['NaN endPos', { startPos: 0, endPos: Number.NaN, text: '' }, 'integer'],
    [
      'Infinity endPos',
      { startPos: 0, endPos: Number.POSITIVE_INFINITY, text: '' },
      'integer',
    ],
    [
      '-Infinity startPos',
      { startPos: Number.NEGATIVE_INFINITY, endPos: 0, text: '' },
      'integer',
    ],
  ])('rejects out-of-bounds %s', (_, edit, message) => {
    expect(() => applyEdits(code, [edit])).toThrow(message);
  });

  test('applies [-1, 5] consistently with and without a leading BOM', () => {
    expect(
      applyEdits('\uFEFFlet a = 1;', [
        { startPos: -1, endPos: 5, text: 'const b' },
      ]),
    ).toBe('const b = 1;');
    expect(
      applyEdits('let a = 1;', [{ startPos: -1, endPos: 5, text: 'const b' }]),
    ).toBe('const b = 1;');
  });

  test('rejects edits splitting a UTF-16 surrogate pair while preserving valid astral edits', () => {
    const emojiCode = 'const s = "😀";';
    // '😀' occupies UTF-16 code units 11 (high) and 12 (low).
    expect(() =>
      applyEdits(emojiCode, [{ startPos: 12, endPos: 13, text: '' }]),
    ).toThrow('surrogate pair');
    expect(() =>
      applyEdits(emojiCode, [{ startPos: 11, endPos: 12, text: '' }]),
    ).toThrow('surrogate pair');
    expect(() =>
      applyEdits(emojiCode, [{ startPos: 12, endPos: 12, text: 'x' }]),
    ).toThrow('surrogate pair');
    expect(() =>
      applyEdits('\uFEFF😀a', [{ startPos: -1, endPos: 1, text: '' }]),
    ).toThrow('surrogate pair');

    // Whole surrogate-pair replacement and adjacent insertions stay valid.
    expect(
      applyEdits(emojiCode, [{ startPos: 11, endPos: 13, text: 'ok' }]),
    ).toBe('const s = "ok";');
    expect(
      applyEdits(emojiCode, [{ startPos: 11, endPos: 11, text: '!' }]),
    ).toBe('const s = "!😀";');
    expect(
      applyEdits(emojiCode, [{ startPos: 13, endPos: 13, text: '!' }]),
    ).toBe('const s = "😀!";');

    // Lone surrogates in source are not treated as valid pairs.
    const loneSurrogate = 'const s = "\uD800";';
    expect(
      applyEdits(loneSurrogate, [{ startPos: 12, endPos: 12, text: 'x' }]),
    ).toBe('const s = "\uD800x";');
  });
});
