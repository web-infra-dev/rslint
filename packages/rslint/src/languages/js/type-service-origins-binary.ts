import type {
  ChainAlias,
  SequenceAlias,
  TypeServiceProjection,
} from './type-service-protocol.js';

const BINARY_ORIGINS_MAGIC = 0x314f5452; // "RTO1"
const BINARY_ORIGINS_FLAG_DENSE_REVERSE = 1 << 0;
const BINARY_ORIGINS_HEADER_WORDS = 8;
const HOST_IS_LITTLE_ENDIAN =
  new Uint8Array(new Uint32Array([1]).buffer)[0] === 1;

export function isOwnedStandaloneArrayBuffer(
  bytes: Readonly<Uint8Array>,
): bytes is Uint8Array<ArrayBuffer> {
  return (
    bytes.byteOffset === 0 &&
    bytes.byteLength === bytes.buffer.byteLength &&
    bytes.buffer instanceof ArrayBuffer &&
    !('resizable' in bytes.buffer && bytes.buffer.resizable === true)
  );
}

export interface DecodedBinaryOrigins {
  readonly origins: Uint32Array;
  readonly reverseDense?: Uint32Array;
  readonly reverseMap?: Map<number, number>;
  readonly firstTokens?: Uint32Array;
  readonly aliases: readonly SequenceAlias[];
  readonly sequenceMembers: ReadonlyMap<number, readonly number[]>;
  readonly chainAliases: readonly ChainAlias[];
}

export function decodeBinaryOrigins(
  raw: Readonly<Uint8Array>,
  ownedProjection: boolean,
): DecodedBinaryOrigins {
  if (
    raw.byteLength < BINARY_ORIGINS_HEADER_WORDS * 4 ||
    (raw.byteLength & 3) !== 0
  ) {
    throw new Error('stale or incompatible projection origins');
  }
  const totalWords = raw.byteLength >>> 2;
  let words: Uint32Array;
  if (
    HOST_IS_LITTLE_ENDIAN &&
    ownedProjection &&
    isOwnedStandaloneArrayBuffer(raw)
  ) {
    words = new Uint32Array(raw.buffer, 0, totalWords);
  } else if (HOST_IS_LITTLE_ENDIAN) {
    const copy = new Uint8Array(raw.byteLength);
    copy.set(raw);
    words = new Uint32Array(copy.buffer, 0, totalWords);
  } else {
    const dv = new DataView(raw.buffer, raw.byteOffset, raw.byteLength);
    words = new Uint32Array(totalWords);
    for (let i = 0; i < totalWords; i++) {
      words[i] = dv.getUint32(i * 4, true);
    }
  }

  if (words[0] !== BINARY_ORIGINS_MAGIC) {
    throw new Error('stale or incompatible projection origins');
  }
  const flags = words[1];
  if ((flags & ~BINARY_ORIGINS_FLAG_DENSE_REVERSE) !== 0) {
    throw new Error('stale or incompatible projection origins');
  }
  const denseReverse = (flags & BINARY_ORIGINS_FLAG_DENSE_REVERSE) !== 0;
  const originsLen = words[2];
  const reverseCount = words[3];
  const firstTokensCount = words[4];
  const aliasesCount = words[5];
  const seqMembersGroups = words[6];
  const chainAliasesCount = words[7];

  let pos = BINARY_ORIGINS_HEADER_WORDS;
  if (pos + originsLen > totalWords) {
    throw new Error('stale or incompatible projection origins');
  }
  const origins = words.subarray(pos, pos + originsLen);
  pos += originsLen;

  let reverseDense: Uint32Array | undefined;
  let reverseMap: Map<number, number> | undefined;
  if (denseReverse) {
    if (pos + reverseCount > totalWords) {
      throw new Error('stale or incompatible projection origins');
    }
    reverseDense = words.subarray(pos, pos + reverseCount);
    pos += reverseCount;
  } else {
    const reverseWords = reverseCount * 2;
    if (pos + reverseWords > totalWords) {
      throw new Error('stale or incompatible projection origins');
    }
    reverseMap = new Map<number, number>();
    for (let i = 0; i < reverseCount; i++) {
      reverseMap.set(words[pos], words[pos + 1]);
      pos += 2;
    }
  }

  const firstTokenWords = firstTokensCount * 2;
  if (pos + firstTokenWords > totalWords) {
    throw new Error('stale or incompatible projection origins');
  }
  const firstTokens =
    firstTokensCount > 0
      ? words.subarray(pos, pos + firstTokenWords)
      : undefined;
  pos += firstTokenWords;

  const aliasWords = aliasesCount * 5;
  if (pos + aliasWords > totalWords) {
    throw new Error('stale or incompatible projection origins');
  }
  const aliases: SequenceAlias[] = [];
  for (let i = 0; i < aliasesCount; i++) {
    aliases.push({
      index: words[pos],
      sequence: words[pos + 1],
      count: words[pos + 2],
      start: words[pos + 3],
      end: words[pos + 4],
    });
    pos += 5;
  }

  const sequenceMembers = new Map<number, readonly number[]>();
  for (let g = 0; g < seqMembersGroups; g++) {
    if (pos + 2 > totalWords) {
      throw new Error('stale or incompatible projection origins');
    }
    const seqId = words[pos];
    const count = words[pos + 1];
    pos += 2;
    if (pos + count > totalWords) {
      throw new Error('stale or incompatible projection origins');
    }
    const members = new Array<number>(count);
    for (let j = 0; j < count; j++) {
      members[j] = words[pos + j];
    }
    pos += count;
    sequenceMembers.set(seqId, members);
  }

  const chainWords = chainAliasesCount * 5;
  if (pos + chainWords > totalWords) {
    throw new Error('stale or incompatible projection origins');
  }
  const chainAliases: ChainAlias[] = [];
  for (let i = 0; i < chainAliasesCount; i++) {
    chainAliases.push({
      index: words[pos],
      origin: words[pos + 1],
      expression: words[pos + 2],
      start: words[pos + 3],
      end: words[pos + 4],
    });
    pos += 5;
  }

  if (pos !== totalWords) {
    throw new Error('stale or incompatible projection origins');
  }
  return {
    origins,
    reverseDense,
    reverseMap,
    firstTokens,
    aliases,
    sequenceMembers,
    chainAliases,
  };
}

/**
 * Decode a compact "RTO1" binary origin attachment into the public
 * `TypeServiceProjection` table fields (`origins`, `reverse`, `aliases`, etc.).
 * Used by public `RSLintService.queryPluginTypes()` so public callers always
 * receive the complete structured `TypeServiceHostResponse['projection']`.
 */
export function decodeBinaryOriginsToTables(
  raw: Readonly<Uint8Array>,
): Omit<TypeServiceProjection, 'sourceFileName' | 'binding' | 'tree'> {
  const decoded = decodeBinaryOrigins(raw, false);
  const origins = Array.from(decoded.origins);
  const reverse: Record<string, number> = {};
  if (decoded.reverseDense) {
    for (let i = 0; i < decoded.reverseDense.length; i++) {
      const estreeId = decoded.reverseDense[i];
      if (estreeId !== 0) reverse[String(i)] = estreeId;
    }
  } else if (decoded.reverseMap) {
    for (const [tsIdx, estreeId] of decoded.reverseMap) {
      reverse[String(tsIdx)] = estreeId;
    }
  }
  let firstTokens: Record<number, number> | undefined;
  if (decoded.firstTokens && decoded.firstTokens.length > 0) {
    firstTokens = {};
    for (let i = 0; i < decoded.firstTokens.length; i += 2) {
      firstTokens[decoded.firstTokens[i]] = decoded.firstTokens[i + 1];
    }
  }
  let sequenceMembers: Record<number, readonly number[]> | undefined;
  if (decoded.sequenceMembers.size > 0) {
    sequenceMembers = {};
    for (const [seqId, members] of decoded.sequenceMembers) {
      sequenceMembers[seqId] = members;
    }
  }
  return {
    origins,
    ...(firstTokens ? { firstTokens } : {}),
    reverse,
    aliases: decoded.aliases.length > 0 ? decoded.aliases : null,
    ...(sequenceMembers ? { sequenceMembers } : {}),
    ...(decoded.chainAliases.length > 0
      ? { chainAliases: decoded.chainAliases }
      : {}),
  };
}
