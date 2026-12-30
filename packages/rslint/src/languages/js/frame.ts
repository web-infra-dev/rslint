/* rslint-disable @typescript-eslint/no-unsafe-type-assertion */
/** Decode final ESTree records into ordinary, worker-owned JavaScript objects. */
import { FRAME_FALLBACK_CHILD_KEYS, FRAME_SCHEMAS } from './frame-schema.js';
import { VISITOR_KEYS } from './visitor-keys.js';
import {
  buildLineStartOffsets,
  createLineCursor,
  type SourceLocation,
} from './positions.js';
import type { ESTreeNode } from './types.js';

const HEADER = 40;
const FLAG_HAS_BOM = 1 << 0;
const FLAG_STRICT_POST_ORDER = 1 << 1;
const MASK = 0x1fffffff;
const IS_LITTLE_ENDIAN = new Uint8Array(new Uint16Array([1]).buffer)[0] === 1;
const decoder = new TextDecoder('utf-8', { fatal: true, ignoreBOM: true });
// Structural child fields use the canonical visitor order. Precompute bitmasks
// per schema so Pass 2 links `.parent` pointers directly while materializing
// fields instead of performing a separate third AST walk.
// Masks reserve bit `fields.length` for synthetic `regex`/`value` slots, so all
// schemas must stay within 30 fields to fit a non-negative 31-bit JS bitmask.
const CHILD_FIELD_MASKS = FRAME_SCHEMAS.map(([type, fields]) => {
  if (fields.length > 30) {
    throw new Error(
      `ESTree frame schema ${type} has ${fields.length} fields (max 30 for bitmask encoding)`,
    );
  }
  let mask = 0;
  for (const key of VISITOR_KEYS[type] ?? FRAME_FALLBACK_CHILD_KEYS[type]) {
    const index = fields.indexOf(key);
    if (index >= 0) mask |= 1 << index;
  }
  return mask;
});
const VISIBLE_FIELD_MASKS = FRAME_SCHEMAS.map(([, fields]) => {
  let mask = 0;
  for (let index = 0; index < fields.length; index++) {
    if (fields[index][0] !== '$') mask |= 1 << index;
  }
  return mask;
});
const typeIdOf = (name: string): number =>
  FRAME_SCHEMAS.findIndex(([type]) => type === name);

const LITERAL_TYPE_ID = typeIdOf('Literal');
const LITERAL_REGEX_PATTERN_INDEX =
  LITERAL_TYPE_ID >= 0
    ? FRAME_SCHEMAS[LITERAL_TYPE_ID][1].indexOf('$regexPattern')
    : -1;
const LITERAL_REGEX_FLAGS_INDEX =
  LITERAL_TYPE_ID >= 0
    ? FRAME_SCHEMAS[LITERAL_TYPE_ID][1].indexOf('$regexFlags')
    : -1;
const TEMPLATE_ELEMENT_TYPE_ID = typeIdOf('TemplateElement');

const TYPE_IDENTIFIER = typeIdOf('Identifier');
const TYPE_MEMBER_EXPRESSION = typeIdOf('MemberExpression');
const TYPE_CALL_EXPRESSION = typeIdOf('CallExpression');
const TYPE_PROPERTY = typeIdOf('Property');
const TYPE_EXPRESSION_STATEMENT = typeIdOf('ExpressionStatement');
const TYPE_BINARY_EXPRESSION = typeIdOf('BinaryExpression');
const TYPE_LOGICAL_EXPRESSION = typeIdOf('LogicalExpression');
const TYPE_ASSIGNMENT_EXPRESSION = typeIdOf('AssignmentExpression');
const TYPE_BLOCK_STATEMENT = typeIdOf('BlockStatement');
const TYPE_VARIABLE_DECLARATOR = typeIdOf('VariableDeclarator');
const TYPE_VARIABLE_DECLARATION = typeIdOf('VariableDeclaration');
const TYPE_OBJECT_EXPRESSION = typeIdOf('ObjectExpression');
const TYPE_ARRAY_EXPRESSION = typeIdOf('ArrayExpression');
const TYPE_RETURN_STATEMENT = typeIdOf('ReturnStatement');
const TYPE_IF_STATEMENT = typeIdOf('IfStatement');
const TYPE_UNARY_EXPRESSION = typeIdOf('UnaryExpression');
const TYPE_THIS_EXPRESSION = typeIdOf('ThisExpression');
const TYPE_CONDITIONAL_EXPRESSION = typeIdOf('ConditionalExpression');
const TYPE_ARROW_FUNCTION_EXPRESSION = typeIdOf('ArrowFunctionExpression');
const TYPE_SPREAD_ELEMENT = typeIdOf('SpreadElement');
const TYPE_AWAIT_EXPRESSION = typeIdOf('AwaitExpression');
const TYPE_NEW_EXPRESSION = typeIdOf('NewExpression');
const TYPE_TEMPLATE_LITERAL = typeIdOf('TemplateLiteral');
const TYPE_TS_TYPE_ANNOTATION = typeIdOf('TSTypeAnnotation');
const TYPE_TS_TYPE_REFERENCE = typeIdOf('TSTypeReference');
const TYPE_JSX_IDENTIFIER = typeIdOf('JSXIdentifier');
const TYPE_JSX_ATTRIBUTE = typeIdOf('JSXAttribute');
const TYPE_JSX_EXPRESSION_CONTAINER = typeIdOf('JSXExpressionContainer');
const TYPE_JSX_OPENING_ELEMENT = typeIdOf('JSXOpeningElement');
const TYPE_JSX_ELEMENT = typeIdOf('JSXElement');
const TYPE_JSX_TEXT = typeIdOf('JSXText');

type FrameNode = ESTreeNode & Record<string, unknown>;
type NodeConstructor = new (
  start: number,
  end: number,
  loc: SourceLocation,
  mask: number,
) => FrameNode;

function makeFallbackNodeConstructor(
  type: string,
  fields: readonly string[],
): NodeConstructor {
  function Node(
    this: FrameNode,
    start: number,
    end: number,
    loc: SourceLocation,
    mask: number,
  ): void {
    this.type = type;
    this.start = start;
    this.end = end;
    this.range = [start, end];
    this.loc = loc;
    for (let index = 0; index < fields.length; index++) {
      if ((mask & (1 << index)) !== 0) this[fields[index]] = undefined;
    }
  }
  Node.prototype = Object.prototype;
  return Node as unknown as NodeConstructor;
}

// Keep node-constructor caching and creation on module-level class prototype
// methods so production bundlers cannot inline the `Node` constructor function
// into `decodeFrame` (which would otherwise capture `decodeFrame`'s V8 closure
// context and pin the first input frame buffer inside the cache forever).
class NodeConstructorCache {
  private readonly fallback: readonly NodeConstructor[] = FRAME_SCHEMAS.map(
    ([type, fields]) => makeFallbackNodeConstructor(type, fields),
  );
  // Keep the instance layout stable when a schema has different present fields
  // (for example JS and TS identifiers). Only schema keys are cached, never
  // frame data. Unexpected combinations use the generic constructor after
  // eight variants rather than growing a cache.
  private readonly variants: ReadonlyArray<Map<number, NodeConstructor>> =
    FRAME_SCHEMAS.map(() => new Map<number, NodeConstructor>());

  private makeFixed(type: string, keys: readonly string[]): NodeConstructor {
    function Node(
      this: FrameNode,
      start: number,
      end: number,
      loc: SourceLocation,
    ): void {
      this.type = type;
      this.start = start;
      this.end = end;
      this.range = [start, end];
      this.loc = loc;
      for (let index = 0; index < keys.length; index++) {
        this[keys[index]] = undefined;
      }
    }
    // Plugins receive ordinary objects with the usual Object prototype.
    Node.prototype = Object.prototype;
    return Node as unknown as NodeConstructor;
  }

  resolve(typeID: number, mask: number): NodeConstructor {
    const variants = this.variants[typeID];
    const cached = variants.get(mask);
    if (cached) return cached;
    if (variants.size === 8) return this.fallback[typeID];
    const schema = FRAME_SCHEMAS[typeID];
    const type = schema[0],
      fields = schema[1];
    const keys: string[] = [];
    for (let index = 0; index < fields.length; index++) {
      if ((mask & (1 << index)) !== 0) keys.push(fields[index]);
    }
    if ((mask & (1 << fields.length)) !== 0) {
      keys.push(typeID === LITERAL_TYPE_ID ? 'regex' : 'value');
    }
    keys.push('parent');
    const constructor = this.makeFixed(type, keys);
    variants.set(mask, constructor);
    return constructor;
  }
}

const nodeConstructorCache = new NodeConstructorCache();

export class FrameCancelled extends Error {}

export function checkFrameCancellation(flag?: Int32Array): void {
  if (flag && Atomics.load(flag, 0) !== 0) throw new FrameCancelled();
}

export interface FrameComment {
  type: 'Line' | 'Block' | 'Shebang';
  value: string;
  start: number;
  end: number;
}

export interface DecodedFrame {
  ast: ESTreeNode;
  /** One-based projection IDs, for an optional exact compiler origin table. */
  nodes: ReadonlyArray<ESTreeNode | undefined>;
  text: string;
  /** Original byte positions when source decoding replaces invalid bytes. */
  utf16ToByte?: number[];
  hasBOM: boolean;
  lineStarts: number[];
  readonly tokenTypes: Uint8Array;
  readonly tokenStarts: Uint32Array;
  readonly tokenEnds: Uint32Array;
  /** Owned copy of Go-projected comment triples `[kind, start, end, ...]`. */
  readonly commentData: Uint32Array;
  /** Lazily materialized from `commentData` and `text` on first access. */
  readonly comments: FrameComment[];
}

export interface LazyTokenCommentSource {
  readonly commentData: Uint32Array;
  readonly parsedTokens: {
    types: Uint8Array;
    starts: Uint32Array;
    ends: Uint32Array;
  };
}

const EMPTY_NODES: ReadonlyArray<ESTreeNode | undefined> = Object.freeze([]);

function decodePackedU32(
  packed: Uint8Array | undefined,
  relOffset: number,
  count: number,
): Uint32Array {
  if (count === 0 || packed === undefined) return new Uint32Array(0);
  const byteOffset = packed.byteOffset + relOffset;
  if (IS_LITTLE_ENDIAN && (byteOffset & 3) === 0) {
    return new Uint32Array(packed.buffer, byteOffset, count);
  }
  const out = new Uint32Array(count);
  const view = new DataView(
    packed.buffer,
    packed.byteOffset,
    packed.byteLength,
  );
  for (let i = 0; i < count; i++) {
    out[i] = view.getUint32(relOffset + i * 4, true);
  }
  return out;
}

/**
 * Compact owned backing for Go-projected token and comment columns.
 * Holds only a single detached `Uint8Array` slice of the packed `[tokenTypes,
 * tokenStarts, tokenEnds, commentData]` tail from the wire frame and exposes
 * TypedArray views lazily on first access so files whose rules never query
 * token or comment APIs avoid 4 eager TypedArray allocations and copies.
 */
class LazyTokenCommentStore implements LazyTokenCommentSource {
  readonly #packed: Uint8Array | undefined;
  readonly #tokenCount: number;
  readonly #commentCount: number;
  readonly #relTokenStarts: number;
  readonly #relTokenEnds: number;
  readonly #relComments: number;
  #tokenTypes?: Uint8Array;
  #tokenStarts?: Uint32Array;
  #tokenEnds?: Uint32Array;
  #commentData?: Uint32Array;
  #parsedTokens?: {
    types: Uint8Array;
    starts: Uint32Array;
    ends: Uint32Array;
  };

  constructor(
    packed: Uint8Array | undefined,
    tokenCount: number,
    commentCount: number,
    relTokenStarts: number,
    relTokenEnds: number,
    relComments: number,
  ) {
    this.#packed = packed;
    this.#tokenCount = tokenCount;
    this.#commentCount = commentCount;
    this.#relTokenStarts = relTokenStarts;
    this.#relTokenEnds = relTokenEnds;
    this.#relComments = relComments;
  }

  get tokenTypes(): Uint8Array {
    if (this.#tokenTypes === undefined) {
      this.#tokenTypes =
        this.#tokenCount === 0 || this.#packed === undefined
          ? new Uint8Array(0)
          : new Uint8Array(
              this.#packed.buffer,
              this.#packed.byteOffset,
              this.#tokenCount,
            );
    }
    return this.#tokenTypes;
  }

  get tokenStarts(): Uint32Array {
    if (this.#tokenStarts === undefined) {
      this.#tokenStarts = decodePackedU32(
        this.#packed,
        this.#relTokenStarts,
        this.#tokenCount,
      );
    }
    return this.#tokenStarts;
  }

  get tokenEnds(): Uint32Array {
    if (this.#tokenEnds === undefined) {
      this.#tokenEnds = decodePackedU32(
        this.#packed,
        this.#relTokenEnds,
        this.#tokenCount,
      );
    }
    return this.#tokenEnds;
  }

  get commentData(): Uint32Array {
    if (this.#commentData === undefined) {
      this.#commentData = decodePackedU32(
        this.#packed,
        this.#relComments,
        this.#commentCount * 3,
      );
    }
    return this.#commentData;
  }

  get parsedTokens(): {
    types: Uint8Array;
    starts: Uint32Array;
    ends: Uint32Array;
  } {
    if (this.#parsedTokens === undefined) {
      this.#parsedTokens = {
        types: this.tokenTypes,
        starts: this.tokenStarts,
        ends: this.tokenEnds,
      };
    }
    return this.#parsedTokens;
  }
}

function materializeFrameComments(
  commentData: Uint32Array,
  text: string,
): FrameComment[] {
  const count = (commentData.length / 3) | 0;
  const out: FrameComment[] = new Array(count);
  for (let index = 0; index < count; index++) {
    const cIdx = index * 3;
    const kind = commentData[cIdx];
    const start = commentData[cIdx + 1];
    const end = commentData[cIdx + 2];
    const type: FrameComment['type'] =
      kind === 1 ? 'Block' : kind === 2 ? 'Shebang' : 'Line';
    const valueEnd =
      kind === 1 && end - start >= 4 && text.endsWith('*/', end)
        ? end - 2
        : end;
    out[index] = {
      type,
      value: text.slice(start + 2, valueEnd),
      start,
      end,
    };
  }
  return out;
}

// Implement DecodedFrame with module-level prototype getters so production
// bundlers cannot inline getters into `decodeFrame` and capture the input
// ArrayBuffer or decoder scratch inside V8's closure context.
class DecodedFrameImpl implements DecodedFrame {
  ast: ESTreeNode;
  nodes: ReadonlyArray<ESTreeNode | undefined>;
  text: string;
  utf16ToByte?: number[];
  hasBOM: boolean;
  lineStarts: number[];
  readonly #tokenComments: LazyTokenCommentStore;
  #cachedComments?: FrameComment[];

  constructor(
    ast: ESTreeNode,
    nodes: ReadonlyArray<ESTreeNode | undefined>,
    text: string,
    utf16ToByte: number[] | undefined,
    hasBOM: boolean,
    lineStarts: number[],
    tokenComments: LazyTokenCommentStore,
  ) {
    this.ast = ast;
    this.nodes = nodes;
    this.text = text;
    this.utf16ToByte = utf16ToByte;
    this.hasBOM = hasBOM;
    this.lineStarts = lineStarts;
    this.#tokenComments = tokenComments;
  }

  get tokenTypes(): Uint8Array {
    return this.#tokenComments.tokenTypes;
  }

  get tokenStarts(): Uint32Array {
    return this.#tokenComments.tokenStarts;
  }

  get tokenEnds(): Uint32Array {
    return this.#tokenComments.tokenEnds;
  }

  get commentData(): Uint32Array {
    return this.#tokenComments.commentData;
  }

  get comments(): FrameComment[] {
    if (this.#cachedComments === undefined) {
      this.#cachedComments = materializeFrameComments(
        this.commentData,
        this.text,
      );
    }
    return this.#cachedComments;
  }

  getTokenCommentSource(): LazyTokenCommentSource {
    return this.#tokenComments;
  }
}

/**
 * Extract the detached lazy token/comment backing from a decoded frame so
 * `SourceCode` can materialize token/comment views on demand without retaining
 * `DecodedFrame` or its dense `nodes` table.
 */
export function getFrameTokenCommentSource(
  frame: DecodedFrame,
): LazyTokenCommentSource {
  if (frame instanceof DecodedFrameImpl) {
    return frame.getTokenCommentSource();
  }
  return {
    get commentData(): Uint32Array {
      return frame.commentData;
    },
    get parsedTokens(): {
      types: Uint8Array;
      starts: Uint32Array;
      ends: Uint32Array;
    } {
      return {
        types: frame.tokenTypes,
        starts: frame.tokenStarts,
        ends: frame.tokenEnds,
      };
    },
  };
}

/**
 * Release the dense flat `nodes` array reference on a decoded frame once no
 * live `parserServices` / origin-map handle can still query it.
 */
export function releaseFrameNodes(frame: DecodedFrame): void {
  frame.nodes = EMPTY_NODES;
}

function linkChild(child: FrameNode | null, parent: FrameNode): void {
  if (child !== null) child.parent = parent;
}

function linkList(
  list: ReadonlyArray<FrameNode | null>,
  parent: FrameNode,
): void {
  for (let j = 0; j < list.length; j++) {
    const child = list[j];
    if (child !== null) child.parent = parent;
  }
}

// Concise static object-literal factories for the hottest ESTree node shapes.
// Each factory initializes every present field in exact schema order with
// final values so V8 allocates directly into a monomorphic in-object hidden
// class with Object.prototype and immediately links `.parent`.
function makeBinaryLike(
  type: string,
  start: number,
  end: number,
  loc: SourceLocation,
  left: FrameNode | null,
  operator: string,
  right: FrameNode | null,
): FrameNode {
  const node: FrameNode = {
    type,
    start,
    end,
    range: [start, end],
    loc,
    left,
    operator,
    right,
    parent: undefined,
  };
  linkChild(left, node);
  linkChild(right, node);
  return node;
}

function makeArgumentNode(
  type: string,
  start: number,
  end: number,
  loc: SourceLocation,
  argument: FrameNode | null,
): FrameNode {
  const node: FrameNode = {
    type,
    start,
    end,
    range: [start, end],
    loc,
    argument,
    parent: undefined,
  };
  linkChild(argument, node);
  return node;
}

function makeBranchNode(
  type: string,
  start: number,
  end: number,
  loc: SourceLocation,
  test: FrameNode | null,
  consequent: FrameNode | null,
  alternate: FrameNode | null,
): FrameNode {
  const node: FrameNode = {
    type,
    start,
    end,
    range: [start, end],
    loc,
    test,
    consequent,
    alternate,
    parent: undefined,
  };
  linkChild(test, node);
  linkChild(consequent, node);
  linkChild(alternate, node);
  return node;
}

function decodeCompilerSource(
  bytes: Uint8Array,
  cancelFlag?: Int32Array,
): Pick<DecodedFrame, 'text' | 'utf16ToByte'> {
  // Match the compiler's code units: each invalid byte becomes U+FFFD,
  // while WTF-8 preserves lone surrogates. Keep original byte positions;
  // re-encoding replacement characters would shift diagnostics and edits.
  const utf16ToByte: number[] = [],
    units: number[] = [],
    chunks: string[] = [];
  const continuation = (value: number): boolean =>
    value >= 0x80 && value <= 0xbf;
  let checkAt = 0;
  for (let offset = 0; offset < bytes.length;) {
    if (offset >= checkAt) {
      checkFrameCancellation(cancelFlag);
      checkAt = offset + 4096;
    }
    const first = bytes[offset],
      second = bytes[offset + 1],
      third = bytes[offset + 2],
      fourth = bytes[offset + 3];
    let code = first,
      width = 1;
    if (first >= 0xc2 && first <= 0xdf && continuation(second)) {
      code = ((first & 0x1f) << 6) | (second & 0x3f);
      width = 2;
    } else if (
      first >= 0xe0 &&
      first <= 0xef &&
      continuation(second) &&
      continuation(third) &&
      (first !== 0xe0 || second >= 0xa0)
    ) {
      code = ((first & 0xf) << 12) | ((second & 0x3f) << 6) | (third & 0x3f);
      width = 3;
    } else if (
      first >= 0xf0 &&
      first <= 0xf4 &&
      continuation(second) &&
      continuation(third) &&
      continuation(fourth) &&
      (first !== 0xf0 || second >= 0x90) &&
      (first !== 0xf4 || second <= 0x8f)
    ) {
      code =
        ((first & 7) << 18) |
        ((second & 0x3f) << 12) |
        ((third & 0x3f) << 6) |
        (fourth & 0x3f);
      width = 4;
    } else if (first >= 0x80) code = 0xfffd;
    utf16ToByte.push(offset);
    if (code > 0xffff) {
      units.push(0xd800 + ((code - 0x10000) >> 10));
      utf16ToByte.push(offset);
      units.push(0xdc00 + ((code - 0x10000) & 0x3ff));
    } else units.push(code);
    offset += width;
    if (units.length >= 4096) {
      chunks.push(String.fromCharCode(...units));
      units.length = 0;
    }
  }
  chunks.push(String.fromCharCode(...units));
  utf16ToByte.push(bytes.length);
  return { text: chunks.join(''), utf16ToByte };
}

export function decodeFrame(
  bytes: Uint8Array,
  cancelFlag?: Int32Array,
): DecodedFrame {
  checkFrameCancellation(cancelFlag);
  const invalid = (): never => {
    throw new Error('invalid ESTree frame');
  };
  if (bytes.byteLength < HEADER) invalid();
  const view = new DataView(bytes.buffer, bytes.byteOffset, bytes.byteLength);
  const u32 = (offset: number): number => view.getUint32(offset, true);
  const flags = u32(0),
    root = u32(4),
    count = u32(8),
    valueCount = u32(12);
  const listWords = u32(16),
    stringCount = u32(20),
    stringBytes = u32(24),
    numberCount = u32(28);
  const tokenCount = u32(32),
    commentCount = u32(36);
  // Derive every section in Number arithmetic before allocating from counts.
  // Each count is u32, so these sums cannot overflow JavaScript's safe integers.
  const align4 = (n: number): number => Math.ceil(n / 4) * 4;
  const types = HEADER,
    starts = align4(types + count * 2),
    ends = starts + count * 4;
  const valueStarts = ends + count * 4,
    values = valueStarts + count * 4;
  const lists = values + valueCount * 4,
    strings = lists + listWords * 4;
  const numbers = strings + stringBytes,
    tokenTypesOffset = numbers + numberCount * 8;
  const tokenStartsOffset = align4(tokenTypesOffset + tokenCount),
    tokenEndsOffset = tokenStartsOffset + tokenCount * 4;
  const commentsOffset = tokenEndsOffset + tokenCount * 4,
    source = commentsOffset + commentCount * 12;
  // Reject an incomplete body before allocating from header counts. Record
  // shapes, references and ranges belong to the matching Go producer, not a
  // second validation pass here.
  if (source > bytes.byteLength || stringCount * 4 > stringBytes) invalid();

  const poll = (index: number): void => {
    if ((index & 1023) === 0) checkFrameCancellation(cancelFlag);
  };
  // String references are sequential IDs. A compact offset column and an
  // owned-string cache replace a per-file hash table of record boundaries.
  const stringOffsets = new Uint32Array(stringCount);
  const stringCache = new Array<string | undefined>(stringCount);
  for (let offset = 0, index = 0; index < stringCount; index++) {
    poll(index);
    stringOffsets[index] = offset;
    const encoded = view.getInt32(strings + offset, true);
    offset = encoded < 0 ? offset + 8 : align4(offset + 4 + encoded * 2);
  }
  let text: string, utf16ToByte: number[] | undefined;
  try {
    text = decoder.decode(bytes.subarray(source));
  } catch {
    ({ text, utf16ToByte } = decodeCompilerSource(
      bytes.subarray(source),
      cancelFlag,
    ));
  }
  const lineStarts = buildLineStartOffsets(text);
  const aligned = IS_LITTLE_ENDIAN && (bytes.byteOffset & 3) === 0;
  const typesU16 = aligned
    ? new Uint16Array(bytes.buffer, bytes.byteOffset + types, count)
    : null;
  const startsU32 = aligned
    ? new Uint32Array(bytes.buffer, bytes.byteOffset + starts, count)
    : null;
  const endsU32 = aligned
    ? new Uint32Array(bytes.buffer, bytes.byteOffset + ends, count)
    : null;
  const valueStartsU32 = aligned
    ? new Uint32Array(bytes.buffer, bytes.byteOffset + valueStarts, count)
    : null;
  const valuesU32 = aligned
    ? new Uint32Array(bytes.buffer, bytes.byteOffset + values, valueCount)
    : null;
  const listsU32 = aligned
    ? new Uint32Array(bytes.buffer, bytes.byteOffset + lists, listWords)
    : null;
  const nodes = new Array<FrameNode>(count + 1);
  const stringData = Buffer.from(
    bytes.buffer,
    bytes.byteOffset,
    bytes.byteLength,
  );
  const readString = (id: number): string => {
    const cached = stringCache[id];
    if (cached !== undefined) return cached;
    const base = strings + stringOffsets[id],
      encoded = view.getInt32(base, true);
    let value: string;
    if (encoded < 0) {
      const length = ~encoded;
      const start = source + view.getUint32(base + 4, true),
        end = start + length;
      // Decode source spans into owned strings, never slices of the full text
      // or views of transport bytes. Chunk boundaries stay on UTF-8 scalars.
      if (length <= 4) {
        if (length === 0) {
          value = '';
        } else if (length === 1) {
          const b0 = bytes[start];
          value =
            b0 < 0x80
              ? String.fromCharCode(b0)
              : stringData.toString('utf8', start, end);
        } else if (length === 2) {
          const b0 = bytes[start],
            b1 = bytes[start + 1];
          value =
            (b0 | b1) < 0x80
              ? String.fromCharCode(b0, b1)
              : stringData.toString('utf8', start, end);
        } else if (length === 3) {
          const b0 = bytes[start],
            b1 = bytes[start + 1],
            b2 = bytes[start + 2];
          value =
            (b0 | b1 | b2) < 0x80
              ? String.fromCharCode(b0, b1, b2)
              : stringData.toString('utf8', start, end);
        } else {
          const b0 = bytes[start],
            b1 = bytes[start + 1],
            b2 = bytes[start + 2],
            b3 = bytes[start + 3];
          value =
            (b0 | b1 | b2 | b3) < 0x80
              ? String.fromCharCode(b0, b1, b2, b3)
              : stringData.toString('utf8', start, end);
        }
      } else if (length < 8192) {
        value = stringData.toString('utf8', start, end);
      } else {
        value = '';
        for (let offset = start; offset < end;) {
          checkFrameCancellation(cancelFlag);
          let next = Math.min(end, offset + 8192);
          while (next < end && (bytes[next] & 0xc0) === 0x80) next--;
          value += stringData.toString('utf8', offset, next);
          offset = next;
        }
      }
      stringCache[id] = value;
      return value;
    }
    const length = encoded;
    // Decode UTF-16 code units into owned JS strings, including unpaired
    // surrogates. Chunking keeps cancellation observable for large literals.
    if (length <= 4) {
      const p = base + 4;
      if (length === 0) {
        value = '';
      } else if (length === 1) {
        value = String.fromCharCode(bytes[p] | (bytes[p + 1] << 8));
      } else if (length === 2) {
        value = String.fromCharCode(
          bytes[p] | (bytes[p + 1] << 8),
          bytes[p + 2] | (bytes[p + 3] << 8),
        );
      } else if (length === 3) {
        value = String.fromCharCode(
          bytes[p] | (bytes[p + 1] << 8),
          bytes[p + 2] | (bytes[p + 3] << 8),
          bytes[p + 4] | (bytes[p + 5] << 8),
        );
      } else {
        value = String.fromCharCode(
          bytes[p] | (bytes[p + 1] << 8),
          bytes[p + 2] | (bytes[p + 3] << 8),
          bytes[p + 4] | (bytes[p + 5] << 8),
          bytes[p + 6] | (bytes[p + 7] << 8),
        );
      }
    } else if (length < 4096) {
      value = stringData.toString('utf16le', base + 4, base + 4 + length * 2);
    } else {
      value = '';
      for (let start = 0; start < length; start += 4096) {
        checkFrameCancellation(cancelFlag);
        value += stringData.toString(
          'utf16le',
          base + 4 + start * 2,
          base + 4 + Math.min(length, start + 4096) * 2,
        );
      }
    }
    stringCache[id] = value;
    return value;
  };
  const createGenericNode = (
    typeID: number,
    start: number,
    end: number,
    loc: SourceLocation,
    baseWord: number,
  ): FrameNode => {
    const fields = FRAME_SCHEMAS[typeID][1];
    const visibleMask = VISIBLE_FIELD_MASKS[typeID];
    let mask = 0;
    if (valuesU32) {
      for (let index = 0; index < fields.length; index++) {
        if (
          (visibleMask & (1 << index)) !== 0 &&
          valuesU32[baseWord + index] >>> 29 !== 7
        ) {
          mask |= 1 << index;
        }
      }
      if (
        (typeID === LITERAL_TYPE_ID &&
          valuesU32[baseWord + LITERAL_REGEX_PATTERN_INDEX] >>> 29 === 3 &&
          valuesU32[baseWord + LITERAL_REGEX_FLAGS_INDEX] >>> 29 === 3) ||
        typeID === TEMPLATE_ELEMENT_TYPE_ID
      ) {
        mask |= 1 << fields.length;
      }
    } else {
      const base = values + baseWord * 4;
      for (let index = 0; index < fields.length; index++) {
        if (
          (visibleMask & (1 << index)) !== 0 &&
          view.getUint32(base + index * 4, true) >>> 29 !== 7
        ) {
          mask |= 1 << index;
        }
      }
      if (
        (typeID === LITERAL_TYPE_ID &&
          view.getUint32(base + LITERAL_REGEX_PATTERN_INDEX * 4, true) >>>
            29 ===
            3 &&
          view.getUint32(base + LITERAL_REGEX_FLAGS_INDEX * 4, true) >>> 29 ===
            3) ||
        typeID === TEMPLATE_ELEMENT_TYPE_ID
      ) {
        mask |= 1 << fields.length;
      }
    }
    const Constructor = nodeConstructorCache.resolve(typeID, mask);
    return new Constructor(start, end, loc, mask);
  };
  const populateNodeFields = (
    node: FrameNode,
    typeID: number,
    baseWord: number,
  ): void => {
    const fields = FRAME_SCHEMAS[typeID][1];
    const childMask = CHILD_FIELD_MASKS[typeID];
    const visibleMask = VISIBLE_FIELD_MASKS[typeID];
    let pattern: unknown, flagsVal: unknown, cooked: unknown, raw: unknown;
    for (let i = 0; i < fields.length; i++) {
      const encoded = valuesU32
        ? valuesU32[baseWord + i]
        : view.getUint32(values + (baseWord + i) * 4, true);
      const tag = encoded >>> 29;
      if (tag === 7) continue;
      const payload = encoded & MASK;
      const isChild = (childMask & (1 << i)) !== 0;
      let value: unknown;
      switch (tag) {
        case 0:
          value = null;
          break;
        case 1: {
          const child = nodes[payload];
          if (isChild) child.parent = node;
          value = child;
          break;
        }
        case 2: {
          if (listsU32) {
            const length = listsU32[payload];
            const result = new Array<ESTreeNode | null>(length);
            const listStart = payload + 1;
            if (isChild) {
              for (let j = 0; j < length; j++) {
                poll(j);
                const childID = listsU32[listStart + j];
                if (childID === 0) {
                  result[j] = null;
                } else {
                  const child = nodes[childID];
                  child.parent = node;
                  result[j] = child;
                }
              }
            } else {
              for (let j = 0; j < length; j++) {
                poll(j);
                const childID = listsU32[listStart + j];
                result[j] = childID === 0 ? null : nodes[childID];
              }
            }
            value = result;
          } else {
            const listBase = lists + payload * 4;
            const length = view.getUint32(listBase, true);
            const result = new Array<ESTreeNode | null>(length);
            if (isChild) {
              for (let j = 0; j < length; j++) {
                poll(j);
                const childID = view.getUint32(listBase + 4 + j * 4, true);
                if (childID === 0) {
                  result[j] = null;
                } else {
                  const child = nodes[childID];
                  child.parent = node;
                  result[j] = child;
                }
              }
            } else {
              for (let j = 0; j < length; j++) {
                poll(j);
                const childID = view.getUint32(listBase + 4 + j * 4, true);
                result[j] = childID === 0 ? null : nodes[childID];
              }
            }
            value = result;
          }
          break;
        }
        case 3:
          value = readString(payload);
          break;
        case 4:
          value = false;
          break;
        case 5:
          value = true;
          break;
        case 6:
          value = view.getFloat64(numbers + payload * 8, true);
          break;
      }
      const fieldName = fields[i];
      if ((visibleMask & (1 << i)) !== 0) {
        node[fieldName] = value;
      } else if (fieldName === '$regexPattern') {
        pattern = value;
      } else if (fieldName === '$regexFlags') {
        flagsVal = value;
      } else if (fieldName === '$cooked') {
        cooked = value;
      } else if (fieldName === '$raw') {
        raw = value;
      }
    }
    if (typeID === LITERAL_TYPE_ID) {
      if (typeof pattern === 'string' && typeof flagsVal === 'string') {
        node.regex = { pattern, flags: flagsVal };
        try {
          node.value = new RegExp(pattern, flagsVal);
        } catch {
          node.value = null;
        }
      }
      if (typeof node.bigint === 'string') node.value = BigInt(node.bigint);
    } else if (typeID === TEMPLATE_ELEMENT_TYPE_ID) {
      node.value = { cooked, raw };
    }
  };
  const lineCursor = createLineCursor(lineStarts);
  const isStrictPostOrder = (flags & FLAG_STRICT_POST_ORDER) !== 0;
  if (
    isStrictPostOrder &&
    typesU16 &&
    startsU32 &&
    endsU32 &&
    valueStartsU32 &&
    valuesU32 &&
    listsU32
  ) {
    // Single-pass monomorphic decoding: strict post-order guarantees every
    // referenced child ID is strictly less than the current node ID, so hot
    // node types materialize directly via static object literals with final
    // property values and immediate `.parent` linkage.
    const readAlignedList = (payload: number): Array<FrameNode | null> => {
      const length = listsU32[payload];
      if (length === 0) return [];
      const result = new Array<FrameNode | null>(length);
      const listStart = payload + 1;
      for (let j = 0; j < length; j++) {
        poll(j);
        const childID = listsU32[listStart + j];
        result[j] = childID === 0 ? null : nodes[childID];
      }
      return result;
    };
    const decodeAlignedNode = (
      typeID: number,
      start: number,
      end: number,
      loc: SourceLocation,
      baseWord: number,
    ): FrameNode | null => {
      switch (typeID) {
        case TYPE_IDENTIFIER: {
          const w0 = valuesU32[baseWord],
            w1 = valuesU32[baseWord + 1],
            w2 = valuesU32[baseWord + 2],
            w3 = valuesU32[baseWord + 3];
          const t0 = w0 >>> 29,
            t1 = w1 >>> 29,
            t2 = w2 >>> 29,
            t3 = w3 >>> 29;
          if (t1 !== 3) return null;
          if (t0 === 7 && t2 === 7 && t3 === 7) {
            return {
              type: 'Identifier',
              start,
              end,
              range: [start, end],
              loc,
              name: readString(w1 & MASK),
              parent: undefined,
            };
          }
          if (t0 === 2 && (t2 === 4 || t2 === 5)) {
            if (t3 === 7) {
              const decorators = readAlignedList(w0 & MASK);
              const node: FrameNode = {
                type: 'Identifier',
                start,
                end,
                range: [start, end],
                loc,
                decorators,
                name: readString(w1 & MASK),
                optional: t2 === 5,
                parent: undefined,
              };
              if (decorators.length > 0) linkList(decorators, node);
              return node;
            }
            if (t3 <= 1) {
              const decorators = readAlignedList(w0 & MASK);
              const typeAnnotation = t3 === 1 ? nodes[w3 & MASK] : null;
              const node: FrameNode = {
                type: 'Identifier',
                start,
                end,
                range: [start, end],
                loc,
                decorators,
                name: readString(w1 & MASK),
                optional: t2 === 5,
                typeAnnotation,
                parent: undefined,
              };
              if (decorators.length > 0) linkList(decorators, node);
              linkChild(typeAnnotation, node);
              return node;
            }
          }
          return null;
        }
        case LITERAL_TYPE_ID: {
          const w0 = valuesU32[baseWord],
            w1 = valuesU32[baseWord + 1],
            w2 = valuesU32[baseWord + 2],
            w3 = valuesU32[baseWord + 3],
            w4 = valuesU32[baseWord + 4];
          const t0 = w0 >>> 29,
            t1 = w1 >>> 29,
            t2 = w2 >>> 29,
            t3 = w3 >>> 29,
            t4 = w4 >>> 29;
          if (t0 === 7 || t1 !== 3) return null;
          if (t2 === 7 && t3 === 7 && t4 === 7) {
            let value: unknown;
            if (t0 === 3) value = readString(w0 & MASK);
            else if (t0 === 6)
              value = view.getFloat64(numbers + (w0 & MASK) * 8, true);
            else if (t0 === 5) value = true;
            else if (t0 === 4) value = false;
            else if (t0 === 0) value = null;
            else return null;
            return {
              type: 'Literal',
              start,
              end,
              range: [start, end],
              loc,
              value,
              raw: readString(w1 & MASK),
              parent: undefined,
            };
          }
          if (t2 === 7 && t3 === 3 && t4 === 3) {
            const pattern = readString(w3 & MASK);
            const regexFlags = readString(w4 & MASK);
            let value: RegExp | null;
            try {
              value = new RegExp(pattern, regexFlags);
            } catch {
              value = null;
            }
            return {
              type: 'Literal',
              start,
              end,
              range: [start, end],
              loc,
              value,
              raw: readString(w1 & MASK),
              regex: { pattern, flags: regexFlags },
              parent: undefined,
            };
          }
          if (t2 === 3 && t3 === 7 && t4 === 7) {
            const bigint = readString(w2 & MASK);
            return {
              type: 'Literal',
              start,
              end,
              range: [start, end],
              loc,
              value: BigInt(bigint),
              raw: readString(w1 & MASK),
              bigint,
              parent: undefined,
            };
          }
          return null;
        }
        case TYPE_MEMBER_EXPRESSION: {
          const w0 = valuesU32[baseWord],
            w1 = valuesU32[baseWord + 1],
            w2 = valuesU32[baseWord + 2],
            w3 = valuesU32[baseWord + 3];
          const t0 = w0 >>> 29,
            t1 = w1 >>> 29,
            t2 = w2 >>> 29,
            t3 = w3 >>> 29;
          if (
            t0 > 1 ||
            t1 > 1 ||
            (t2 !== 4 && t2 !== 5) ||
            (t3 !== 4 && t3 !== 5)
          ) {
            return null;
          }
          const object = t0 === 1 ? nodes[w0 & MASK] : null;
          const property = t1 === 1 ? nodes[w1 & MASK] : null;
          const node: FrameNode = {
            type: 'MemberExpression',
            start,
            end,
            range: [start, end],
            loc,
            object,
            property,
            computed: t2 === 5,
            optional: t3 === 5,
            parent: undefined,
          };
          linkChild(object, node);
          linkChild(property, node);
          return node;
        }
        case TYPE_CALL_EXPRESSION: {
          const w0 = valuesU32[baseWord],
            w1 = valuesU32[baseWord + 1],
            w2 = valuesU32[baseWord + 2],
            w3 = valuesU32[baseWord + 3];
          const t0 = w0 >>> 29,
            t1 = w1 >>> 29,
            t2 = w2 >>> 29,
            t3 = w3 >>> 29;
          if (t0 > 1 || t1 !== 2 || (t2 !== 4 && t2 !== 5)) return null;
          if (t3 === 7) {
            const callee = t0 === 1 ? nodes[w0 & MASK] : null;
            const args = readAlignedList(w1 & MASK);
            const node: FrameNode = {
              type: 'CallExpression',
              start,
              end,
              range: [start, end],
              loc,
              callee,
              arguments: args,
              optional: t2 === 5,
              parent: undefined,
            };
            linkChild(callee, node);
            if (args.length > 0) linkList(args, node);
            return node;
          }
          if (t3 <= 1) {
            const callee = t0 === 1 ? nodes[w0 & MASK] : null;
            const args = readAlignedList(w1 & MASK);
            const typeArguments = t3 === 1 ? nodes[w3 & MASK] : null;
            const node: FrameNode = {
              type: 'CallExpression',
              start,
              end,
              range: [start, end],
              loc,
              callee,
              arguments: args,
              optional: t2 === 5,
              typeArguments,
              parent: undefined,
            };
            linkChild(callee, node);
            linkChild(typeArguments, node);
            if (args.length > 0) linkList(args, node);
            return node;
          }
          return null;
        }
        case TYPE_PROPERTY: {
          const w0 = valuesU32[baseWord],
            w1 = valuesU32[baseWord + 1],
            w2 = valuesU32[baseWord + 2],
            w3 = valuesU32[baseWord + 3],
            w4 = valuesU32[baseWord + 4],
            w5 = valuesU32[baseWord + 5],
            w6 = valuesU32[baseWord + 6];
          const t0 = w0 >>> 29,
            t1 = w1 >>> 29,
            t2 = w2 >>> 29,
            t3 = w3 >>> 29,
            t4 = w4 >>> 29,
            t5 = w5 >>> 29,
            t6 = w6 >>> 29;
          if (
            t0 > 1 ||
            t1 > 1 ||
            t2 !== 3 ||
            (t3 !== 4 && t3 !== 5) ||
            (t4 !== 4 && t4 !== 5) ||
            (t5 !== 4 && t5 !== 5)
          ) {
            return null;
          }
          if (t6 === 7) {
            const key = t0 === 1 ? nodes[w0 & MASK] : null;
            const value = t1 === 1 ? nodes[w1 & MASK] : null;
            const node: FrameNode = {
              type: 'Property',
              start,
              end,
              range: [start, end],
              loc,
              key,
              value,
              kind: readString(w2 & MASK),
              method: t3 === 5,
              shorthand: t4 === 5,
              computed: t5 === 5,
              parent: undefined,
            };
            linkChild(key, node);
            linkChild(value, node);
            return node;
          }
          if (t6 === 4 || t6 === 5) {
            const key = t0 === 1 ? nodes[w0 & MASK] : null;
            const value = t1 === 1 ? nodes[w1 & MASK] : null;
            const node: FrameNode = {
              type: 'Property',
              start,
              end,
              range: [start, end],
              loc,
              key,
              value,
              kind: readString(w2 & MASK),
              method: t3 === 5,
              shorthand: t4 === 5,
              computed: t5 === 5,
              optional: t6 === 5,
              parent: undefined,
            };
            linkChild(key, node);
            linkChild(value, node);
            return node;
          }
          return null;
        }
        case TYPE_EXPRESSION_STATEMENT: {
          const w0 = valuesU32[baseWord],
            w1 = valuesU32[baseWord + 1];
          const t0 = w0 >>> 29,
            t1 = w1 >>> 29;
          if (t0 > 1) return null;
          if (t1 === 7) {
            const expression = t0 === 1 ? nodes[w0 & MASK] : null;
            const node: FrameNode = {
              type: 'ExpressionStatement',
              start,
              end,
              range: [start, end],
              loc,
              expression,
              parent: undefined,
            };
            linkChild(expression, node);
            return node;
          }
          if (t1 === 3) {
            const expression = t0 === 1 ? nodes[w0 & MASK] : null;
            const node: FrameNode = {
              type: 'ExpressionStatement',
              start,
              end,
              range: [start, end],
              loc,
              expression,
              directive: readString(w1 & MASK),
              parent: undefined,
            };
            linkChild(expression, node);
            return node;
          }
          return null;
        }
        case TYPE_BINARY_EXPRESSION:
        case TYPE_LOGICAL_EXPRESSION:
        case TYPE_ASSIGNMENT_EXPRESSION: {
          const w0 = valuesU32[baseWord],
            w1 = valuesU32[baseWord + 1],
            w2 = valuesU32[baseWord + 2];
          const t0 = w0 >>> 29,
            t1 = w1 >>> 29,
            t2 = w2 >>> 29;
          if (t0 > 1 || t1 !== 3 || t2 > 1) return null;
          return makeBinaryLike(
            FRAME_SCHEMAS[typeID][0],
            start,
            end,
            loc,
            t0 === 1 ? nodes[w0 & MASK] : null,
            readString(w1 & MASK),
            t2 === 1 ? nodes[w2 & MASK] : null,
          );
        }
        case TYPE_BLOCK_STATEMENT: {
          const w0 = valuesU32[baseWord];
          if (w0 >>> 29 !== 2) return null;
          const body = readAlignedList(w0 & MASK);
          const node: FrameNode = {
            type: 'BlockStatement',
            start,
            end,
            range: [start, end],
            loc,
            body,
            parent: undefined,
          };
          if (body.length > 0) linkList(body, node);
          return node;
        }
        case TYPE_VARIABLE_DECLARATOR: {
          const w0 = valuesU32[baseWord],
            w1 = valuesU32[baseWord + 1],
            w2 = valuesU32[baseWord + 2];
          const t0 = w0 >>> 29,
            t1 = w1 >>> 29,
            t2 = w2 >>> 29;
          if (t0 > 1 || t1 > 1) return null;
          if (t2 === 7) {
            const idNode = t0 === 1 ? nodes[w0 & MASK] : null;
            const init = t1 === 1 ? nodes[w1 & MASK] : null;
            const node: FrameNode = {
              type: 'VariableDeclarator',
              start,
              end,
              range: [start, end],
              loc,
              id: idNode,
              init,
              parent: undefined,
            };
            linkChild(idNode, node);
            linkChild(init, node);
            return node;
          }
          if (t2 === 4 || t2 === 5) {
            const idNode = t0 === 1 ? nodes[w0 & MASK] : null;
            const init = t1 === 1 ? nodes[w1 & MASK] : null;
            const node: FrameNode = {
              type: 'VariableDeclarator',
              start,
              end,
              range: [start, end],
              loc,
              id: idNode,
              init,
              definite: t2 === 5,
              parent: undefined,
            };
            linkChild(idNode, node);
            linkChild(init, node);
            return node;
          }
          return null;
        }
        case TYPE_VARIABLE_DECLARATION: {
          const w0 = valuesU32[baseWord],
            w1 = valuesU32[baseWord + 1],
            w2 = valuesU32[baseWord + 2];
          const t0 = w0 >>> 29,
            t1 = w1 >>> 29,
            t2 = w2 >>> 29;
          if (t0 !== 2 || t2 !== 3) return null;
          if (t1 === 7) {
            const declarations = readAlignedList(w0 & MASK);
            const node: FrameNode = {
              type: 'VariableDeclaration',
              start,
              end,
              range: [start, end],
              loc,
              declarations,
              kind: readString(w2 & MASK),
              parent: undefined,
            };
            if (declarations.length > 0) linkList(declarations, node);
            return node;
          }
          if (t1 === 4 || t1 === 5) {
            const declarations = readAlignedList(w0 & MASK);
            const node: FrameNode = {
              type: 'VariableDeclaration',
              start,
              end,
              range: [start, end],
              loc,
              declarations,
              declare: t1 === 5,
              kind: readString(w2 & MASK),
              parent: undefined,
            };
            if (declarations.length > 0) linkList(declarations, node);
            return node;
          }
          return null;
        }
        case TYPE_OBJECT_EXPRESSION: {
          const w0 = valuesU32[baseWord];
          if (w0 >>> 29 !== 2) return null;
          const properties = readAlignedList(w0 & MASK);
          const node: FrameNode = {
            type: 'ObjectExpression',
            start,
            end,
            range: [start, end],
            loc,
            properties,
            parent: undefined,
          };
          if (properties.length > 0) linkList(properties, node);
          return node;
        }
        case TYPE_ARRAY_EXPRESSION: {
          const w0 = valuesU32[baseWord];
          if (w0 >>> 29 !== 2) return null;
          const elements = readAlignedList(w0 & MASK);
          const node: FrameNode = {
            type: 'ArrayExpression',
            start,
            end,
            range: [start, end],
            loc,
            elements,
            parent: undefined,
          };
          if (elements.length > 0) linkList(elements, node);
          return node;
        }
        case TYPE_TS_TYPE_ANNOTATION: {
          const w0 = valuesU32[baseWord];
          const t0 = w0 >>> 29;
          if (t0 > 1) return null;
          const typeAnnotation = t0 === 1 ? nodes[w0 & MASK] : null;
          const node: FrameNode = {
            type: 'TSTypeAnnotation',
            start,
            end,
            range: [start, end],
            loc,
            typeAnnotation,
            parent: undefined,
          };
          linkChild(typeAnnotation, node);
          return node;
        }
        case TYPE_TS_TYPE_REFERENCE: {
          const w0 = valuesU32[baseWord],
            w1 = valuesU32[baseWord + 1];
          const t0 = w0 >>> 29,
            t1 = w1 >>> 29;
          if (t0 > 1) return null;
          if (t1 === 7) {
            const typeName = t0 === 1 ? nodes[w0 & MASK] : null;
            const node: FrameNode = {
              type: 'TSTypeReference',
              start,
              end,
              range: [start, end],
              loc,
              typeName,
              parent: undefined,
            };
            linkChild(typeName, node);
            return node;
          }
          if (t1 <= 1) {
            const typeName = t0 === 1 ? nodes[w0 & MASK] : null;
            const typeArguments = t1 === 1 ? nodes[w1 & MASK] : null;
            const node: FrameNode = {
              type: 'TSTypeReference',
              start,
              end,
              range: [start, end],
              loc,
              typeName,
              typeArguments,
              parent: undefined,
            };
            linkChild(typeName, node);
            linkChild(typeArguments, node);
            return node;
          }
          return null;
        }
        case TYPE_RETURN_STATEMENT:
        case TYPE_SPREAD_ELEMENT:
        case TYPE_AWAIT_EXPRESSION: {
          const w0 = valuesU32[baseWord];
          const t0 = w0 >>> 29;
          if (t0 > 1) return null;
          return makeArgumentNode(
            FRAME_SCHEMAS[typeID][0],
            start,
            end,
            loc,
            t0 === 1 ? nodes[w0 & MASK] : null,
          );
        }
        case TYPE_IF_STATEMENT:
        case TYPE_CONDITIONAL_EXPRESSION: {
          const w0 = valuesU32[baseWord],
            w1 = valuesU32[baseWord + 1],
            w2 = valuesU32[baseWord + 2];
          const t0 = w0 >>> 29,
            t1 = w1 >>> 29,
            t2 = w2 >>> 29;
          if (t0 > 1 || t1 > 1 || t2 > 1) return null;
          return makeBranchNode(
            FRAME_SCHEMAS[typeID][0],
            start,
            end,
            loc,
            t0 === 1 ? nodes[w0 & MASK] : null,
            t1 === 1 ? nodes[w1 & MASK] : null,
            t2 === 1 ? nodes[w2 & MASK] : null,
          );
        }
        case TYPE_UNARY_EXPRESSION: {
          const w0 = valuesU32[baseWord],
            w1 = valuesU32[baseWord + 1],
            w2 = valuesU32[baseWord + 2];
          const t0 = w0 >>> 29,
            t1 = w1 >>> 29,
            t2 = w2 >>> 29;
          if (t0 !== 3 || (t1 !== 4 && t1 !== 5) || t2 > 1) return null;
          const argument = t2 === 1 ? nodes[w2 & MASK] : null;
          const node: FrameNode = {
            type: 'UnaryExpression',
            start,
            end,
            range: [start, end],
            loc,
            operator: readString(w0 & MASK),
            prefix: t1 === 5,
            argument,
            parent: undefined,
          };
          linkChild(argument, node);
          return node;
        }
        case TYPE_THIS_EXPRESSION:
          return {
            type: 'ThisExpression',
            start,
            end,
            range: [start, end],
            loc,
            parent: undefined,
          };
        case TYPE_ARROW_FUNCTION_EXPRESSION: {
          const w0 = valuesU32[baseWord],
            w1 = valuesU32[baseWord + 1],
            w2 = valuesU32[baseWord + 2],
            w3 = valuesU32[baseWord + 3],
            w4 = valuesU32[baseWord + 4],
            w5 = valuesU32[baseWord + 5],
            w6 = valuesU32[baseWord + 6],
            w7 = valuesU32[baseWord + 7];
          const t0 = w0 >>> 29,
            t1 = w1 >>> 29,
            t2 = w2 >>> 29,
            t3 = w3 >>> 29,
            t4 = w4 >>> 29,
            t5 = w5 >>> 29,
            t6 = w6 >>> 29,
            t7 = w7 >>> 29;
          if (
            t0 !== 0 ||
            t1 !== 2 ||
            t2 > 1 ||
            (t3 !== 4 && t3 !== 5) ||
            (t4 !== 4 && t4 !== 5) ||
            (t5 !== 4 && t5 !== 5) ||
            t6 !== 7
          ) {
            return null;
          }
          if (t7 === 7) {
            const params = readAlignedList(w1 & MASK);
            const body = t2 === 1 ? nodes[w2 & MASK] : null;
            const node: FrameNode = {
              type: 'ArrowFunctionExpression',
              start,
              end,
              range: [start, end],
              loc,
              id: null,
              params,
              body,
              generator: t3 === 5,
              async: t4 === 5,
              expression: t5 === 5,
              parent: undefined,
            };
            if (params.length > 0) linkList(params, node);
            linkChild(body, node);
            return node;
          }
          if (t7 <= 1) {
            const params = readAlignedList(w1 & MASK);
            const body = t2 === 1 ? nodes[w2 & MASK] : null;
            const returnType = t7 === 1 ? nodes[w7 & MASK] : null;
            const node: FrameNode = {
              type: 'ArrowFunctionExpression',
              start,
              end,
              range: [start, end],
              loc,
              id: null,
              params,
              body,
              generator: t3 === 5,
              async: t4 === 5,
              expression: t5 === 5,
              returnType,
              parent: undefined,
            };
            if (params.length > 0) linkList(params, node);
            linkChild(returnType, node);
            linkChild(body, node);
            return node;
          }
          return null;
        }
        case TYPE_NEW_EXPRESSION: {
          const w0 = valuesU32[baseWord],
            w1 = valuesU32[baseWord + 1],
            w2 = valuesU32[baseWord + 2];
          const t0 = w0 >>> 29,
            t1 = w1 >>> 29,
            t2 = w2 >>> 29;
          if (t0 > 1 || t1 !== 2 || t2 !== 7) return null;
          const callee = t0 === 1 ? nodes[w0 & MASK] : null;
          const args = readAlignedList(w1 & MASK);
          const node: FrameNode = {
            type: 'NewExpression',
            start,
            end,
            range: [start, end],
            loc,
            callee,
            arguments: args,
            parent: undefined,
          };
          linkChild(callee, node);
          if (args.length > 0) linkList(args, node);
          return node;
        }
        case TYPE_TEMPLATE_LITERAL: {
          const w0 = valuesU32[baseWord],
            w1 = valuesU32[baseWord + 1];
          if (w0 >>> 29 !== 2 || w1 >>> 29 !== 2) return null;
          const expressions = readAlignedList(w0 & MASK);
          const quasis = readAlignedList(w1 & MASK);
          const node: FrameNode = {
            type: 'TemplateLiteral',
            start,
            end,
            range: [start, end],
            loc,
            expressions,
            quasis,
            parent: undefined,
          };
          if (quasis.length > 0) linkList(quasis, node);
          if (expressions.length > 0) linkList(expressions, node);
          return node;
        }
        case TEMPLATE_ELEMENT_TYPE_ID: {
          const w0 = valuesU32[baseWord],
            w1 = valuesU32[baseWord + 1],
            w2 = valuesU32[baseWord + 2];
          const t0 = w0 >>> 29,
            t1 = w1 >>> 29,
            t2 = w2 >>> 29;
          if ((t0 !== 4 && t0 !== 5) || (t1 !== 3 && t1 !== 0) || t2 !== 3) {
            return null;
          }
          return {
            type: 'TemplateElement',
            start,
            end,
            range: [start, end],
            loc,
            tail: t0 === 5,
            value: {
              cooked: t1 === 3 ? readString(w1 & MASK) : null,
              raw: readString(w2 & MASK),
            },
            parent: undefined,
          };
        }
        case TYPE_JSX_IDENTIFIER: {
          const w0 = valuesU32[baseWord];
          if (w0 >>> 29 !== 3) return null;
          return {
            type: 'JSXIdentifier',
            start,
            end,
            range: [start, end],
            loc,
            name: readString(w0 & MASK),
            parent: undefined,
          };
        }
        case TYPE_JSX_ATTRIBUTE: {
          const w0 = valuesU32[baseWord],
            w1 = valuesU32[baseWord + 1];
          const t0 = w0 >>> 29,
            t1 = w1 >>> 29;
          if (t0 > 1 || t1 > 1) return null;
          const name = t0 === 1 ? nodes[w0 & MASK] : null;
          const value = t1 === 1 ? nodes[w1 & MASK] : null;
          const node: FrameNode = {
            type: 'JSXAttribute',
            start,
            end,
            range: [start, end],
            loc,
            name,
            value,
            parent: undefined,
          };
          linkChild(name, node);
          linkChild(value, node);
          return node;
        }
        case TYPE_JSX_EXPRESSION_CONTAINER: {
          const w0 = valuesU32[baseWord];
          const t0 = w0 >>> 29;
          if (t0 > 1) return null;
          const expression = t0 === 1 ? nodes[w0 & MASK] : null;
          const node: FrameNode = {
            type: 'JSXExpressionContainer',
            start,
            end,
            range: [start, end],
            loc,
            expression,
            parent: undefined,
          };
          linkChild(expression, node);
          return node;
        }
        case TYPE_JSX_OPENING_ELEMENT: {
          const w0 = valuesU32[baseWord],
            w1 = valuesU32[baseWord + 1],
            w2 = valuesU32[baseWord + 2],
            w3 = valuesU32[baseWord + 3];
          const t0 = w0 >>> 29,
            t1 = w1 >>> 29,
            t2 = w2 >>> 29,
            t3 = w3 >>> 29;
          if (t0 > 1 || t1 !== 2 || (t2 !== 4 && t2 !== 5) || t3 !== 7) {
            return null;
          }
          const name = t0 === 1 ? nodes[w0 & MASK] : null;
          const attributes = readAlignedList(w1 & MASK);
          const node: FrameNode = {
            type: 'JSXOpeningElement',
            start,
            end,
            range: [start, end],
            loc,
            name,
            attributes,
            selfClosing: t2 === 5,
            parent: undefined,
          };
          linkChild(name, node);
          if (attributes.length > 0) linkList(attributes, node);
          return node;
        }
        case TYPE_JSX_ELEMENT: {
          const w0 = valuesU32[baseWord],
            w1 = valuesU32[baseWord + 1],
            w2 = valuesU32[baseWord + 2];
          const t0 = w0 >>> 29,
            t1 = w1 >>> 29,
            t2 = w2 >>> 29;
          if (t0 > 1 || t1 !== 2 || t2 > 1) return null;
          const openingElement = t0 === 1 ? nodes[w0 & MASK] : null;
          const children = readAlignedList(w1 & MASK);
          const closingElement = t2 === 1 ? nodes[w2 & MASK] : null;
          const node: FrameNode = {
            type: 'JSXElement',
            start,
            end,
            range: [start, end],
            loc,
            openingElement,
            children,
            closingElement,
            parent: undefined,
          };
          linkChild(openingElement, node);
          if (children.length > 0) linkList(children, node);
          linkChild(closingElement, node);
          return node;
        }
        case TYPE_JSX_TEXT: {
          const w0 = valuesU32[baseWord],
            w1 = valuesU32[baseWord + 1];
          if (w0 >>> 29 !== 3 || w1 >>> 29 !== 3) return null;
          return {
            type: 'JSXText',
            start,
            end,
            range: [start, end],
            loc,
            value: readString(w0 & MASK),
            raw: readString(w1 & MASK),
            parent: undefined,
          };
        }
        default:
          return null;
      }
    };
    for (let id = 1; id <= count; id++) {
      poll(id);
      const idx = id - 1;
      const start = startsU32[idx];
      const end = endsU32[idx];
      const loc = lineCursor.locFromRange(start, end);
      const typeID = typesU16[idx];
      const baseWord = valueStartsU32[idx];
      const fastNode = decodeAlignedNode(typeID, start, end, loc, baseWord);
      if (fastNode !== null) {
        nodes[id] = fastNode;
      } else {
        const node = createGenericNode(typeID, start, end, loc, baseWord);
        populateNodeFields(node, typeID, baseWord);
        nodes[id] = node;
      }
    }
  } else if (isStrictPostOrder) {
    // Unaligned / big-endian strict post-order single-pass fallback.
    for (let id = 1; id <= count; id++) {
      poll(id);
      const idx = id - 1;
      const start = view.getUint32(starts + idx * 4, true);
      const end = view.getUint32(ends + idx * 4, true);
      const typeID = view.getUint16(types + idx * 2, true);
      const baseWord = view.getUint32(valueStarts + idx * 4, true);
      const node = createGenericNode(
        typeID,
        start,
        end,
        lineCursor.locFromRange(start, end),
        baseWord,
      );
      populateNodeFields(node, typeID, baseWord);
      nodes[id] = node;
    }
  } else {
    // Legacy 2-pass fallback for frames without the strict post-order flag.
    if (typesU16 && startsU32 && endsU32 && valueStartsU32) {
      for (let id = 1; id <= count; id++) {
        poll(id);
        const idx = id - 1;
        const start = startsU32[idx];
        const end = endsU32[idx];
        nodes[id] = createGenericNode(
          typesU16[idx],
          start,
          end,
          lineCursor.locFromRange(start, end),
          valueStartsU32[idx],
        );
      }
      for (let id = 1; id <= count; id++) {
        poll(id);
        const idx = id - 1;
        populateNodeFields(nodes[id], typesU16[idx], valueStartsU32[idx]);
      }
    } else {
      for (let id = 1; id <= count; id++) {
        poll(id);
        const idx = id - 1;
        const start = view.getUint32(starts + idx * 4, true);
        const end = view.getUint32(ends + idx * 4, true);
        nodes[id] = createGenericNode(
          view.getUint16(types + idx * 2, true),
          start,
          end,
          lineCursor.locFromRange(start, end),
          view.getUint32(valueStarts + idx * 4, true),
        );
      }
      for (let id = 1; id <= count; id++) {
        poll(id);
        const idx = id - 1;
        populateNodeFields(
          nodes[id],
          view.getUint16(types + idx * 2, true),
          view.getUint32(valueStarts + idx * 4, true),
        );
      }
    }
  }
  // ESLint sets `Program.parent = null` (Traverser starts at `_traverse(ast, null)`).
  nodes[root].parent = null;
  // Copy only the contiguous packed token+comment tail into a single detached
  // Uint8Array copy so overwriting a reusable SHM scratch buffer or Node Buffer
  // (or GC'ing the input frame buffer) cannot corrupt lazy token/comment views,
  // while files that never query tokens or comments pay zero TypedArray view
  // allocations. Use `new Uint8Array(bytes.subarray(...))` rather than
  // `bytes.slice(...)` because Node's `Buffer.prototype.slice` returns a shared
  // view over the input backing store instead of copying.
  const packedTokenComments =
    tokenCount === 0 && commentCount === 0
      ? undefined
      : new Uint8Array(bytes.subarray(tokenTypesOffset, source));
  checkFrameCancellation(cancelFlag);
  return new DecodedFrameImpl(
    nodes[root],
    nodes,
    text,
    utf16ToByte,
    (flags & FLAG_HAS_BOM) !== 0,
    lineStarts,
    new LazyTokenCommentStore(
      packedTokenComments,
      tokenCount,
      commentCount,
      tokenStartsOffset - tokenTypesOffset,
      tokenEndsOffset - tokenTypesOffset,
      commentsOffset - tokenTypesOffset,
    ),
  );
}
