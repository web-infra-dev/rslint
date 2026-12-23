import assert from 'node:assert/strict';
import type { Diagnostic } from '@rslint/core/internal';

export type Edit = NonNullable<Diagnostic['fixes']>[number];

const BOM = '\uFEFF';

function isMidSurrogatePair(text: string, pos: number): boolean {
  if (pos <= 0 || pos >= text.length) return false;
  const prev = text.charCodeAt(pos - 1);
  const next = text.charCodeAt(pos);
  return prev >= 0xd800 && prev <= 0xdbff && next >= 0xdc00 && next <= 0xdfff;
}

/**
 * Applies edits as a single change. Offsets are UTF-16 and exclude a leading
 * byte order mark; an edit starting at -1 also removes the mark.
 */
export function applyEdits(code: string, edits: readonly Edit[]): string {
  const bom = code.startsWith(BOM) ? BOM : '';
  let text = bom ? code.slice(1) : code;
  let keepBom = true;
  for (const edit of edits) {
    assert.ok(
      Number.isInteger(edit.startPos) && Number.isInteger(edit.endPos),
      `Edit range must use integer offsets: ${JSON.stringify(edit)}`,
    );
    assert.ok(
      edit.startPos >= -1 && edit.endPos >= 0,
      `Edit range is out of bounds (negative offset): ${JSON.stringify(edit)}`,
    );
    assert.ok(
      edit.startPos <= edit.endPos,
      `Edit range is inverted: ${JSON.stringify(edit)}`,
    );
    assert.ok(
      edit.startPos <= text.length && edit.endPos <= text.length,
      `Edit range exceeds source length ${text.length}: ${JSON.stringify(edit)}`,
    );
    const start = Math.max(0, edit.startPos);
    assert.ok(
      !isMidSurrogatePair(text, start),
      `Edit start splits a UTF-16 surrogate pair at offset ${start}: ${JSON.stringify(edit)}`,
    );
    assert.ok(
      !isMidSurrogatePair(text, edit.endPos),
      `Edit end splits a UTF-16 surrogate pair at offset ${edit.endPos}: ${JSON.stringify(edit)}`,
    );
  }
  const sorted = [...edits].sort(
    (a, b) => a.startPos - b.startPos || a.endPos - b.endPos,
  );
  for (let i = 1; i < sorted.length; i++) {
    assert.ok(
      sorted[i].startPos >= sorted[i - 1].endPos,
      `Edits overlap: ${JSON.stringify(sorted)}`,
    );
  }
  for (const edit of sorted.reverse()) {
    const start = Math.max(0, edit.startPos);
    if (
      edit.startPos < 0 ||
      (edit.startPos === 0 && edit.text.startsWith(BOM))
    ) {
      keepBom = false;
    }
    text = text.slice(0, start) + edit.text + text.slice(edit.endPos);
  }
  return (keepBom ? bom : '') + text;
}
