// A Program with an empty body and optional tokens, encoded for decodeFrame.
export function makeMinimalProgramFrame(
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
