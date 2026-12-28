/**
 * Compact binary request encoder for the direct shared-memory RPC fast path.
 * Mirrors `internal/typeservice/binary_request.go` byte-for-byte.
 *
 * Writes directly into a reusable worker-owned `Uint8Array` scratch buffer so
 * hot-path checker queries perform zero intermediate buffer allocations.
 * Returns `0` for operations excluded from SHM (`ProgramRequest`,
 * `suggestionDiagnostics`) or requests exceeding `dst.byteLength`, signaling
 * the caller to route transparently through `HostTypeBridge`.
 */
import type { NodeRef, TypeServiceQuery } from './type-service-protocol.js';

const FLAG_SKIP_RECORDS = 0x01;
const INLINE_FILE_SENTINEL = 0xffff_ffff;
const NAME_UTF16_FLAG = 0x8000_0000;
const OP_RAW_JSON = 255;
const MAX_CACHED_SESSION_BYTES = 256;

const encoder = new TextEncoder();

let cachedSession = '';
let cachedSessionBytes: Uint8Array | undefined;

function getCachedSessionBytes(session: string): Uint8Array | undefined {
  if (session.length === 0 || session.length > MAX_CACHED_SESSION_BYTES) {
    return undefined;
  }
  if (session === cachedSession && cachedSessionBytes !== undefined) {
    return cachedSessionBytes;
  }
  const len = session.length;
  const ascii = new Uint8Array(len);
  for (let i = 0; i < len; i++) {
    const code = session.charCodeAt(i);
    if (code >= 0x80) {
      const encoded = encoder.encode(session);
      if (encoded.byteLength <= MAX_CACHED_SESSION_BYTES) {
        cachedSession = session;
        cachedSessionBytes = encoded;
      }
      return encoded;
    }
    ascii[i] = code;
  }
  cachedSession = session;
  cachedSessionBytes = ascii;
  return ascii;
}

function isU32(value: number): boolean {
  return Number.isInteger(value) && value >= 0 && value <= 0xffff_ffff;
}

function isI32(value: number): boolean {
  return (
    Number.isInteger(value) && value >= -0x8000_0000 && value <= 0x7fff_ffff
  );
}

class BinaryWriter {
  pos = 0;
  inUse = false;
  readonly view: DataView;

  constructor(private readonly buf: Uint8Array) {
    this.view = new DataView(buf.buffer, buf.byteOffset, buf.byteLength);
  }

  private ensure(n: number): boolean {
    return this.pos + n <= this.buf.byteLength;
  }

  u8(v: number): boolean {
    if (!this.ensure(1)) return false;
    this.buf[this.pos++] = v & 0xff;
    return true;
  }

  u16(v: number): boolean {
    if (!this.ensure(2)) return false;
    this.view.setUint16(this.pos, v, true);
    this.pos += 2;
    return true;
  }

  u32(v: number): boolean {
    if (!isU32(v) || !this.ensure(4)) return false;
    this.view.setUint32(this.pos, v, true);
    this.pos += 4;
    return true;
  }

  i32(v: number): boolean {
    if (!isI32(v) || !this.ensure(4)) return false;
    this.view.setInt32(this.pos, v, true);
    this.pos += 4;
    return true;
  }

  bytes(data: Uint8Array): boolean {
    if (!this.ensure(data.byteLength)) return false;
    this.buf.set(data, this.pos);
    this.pos += data.byteLength;
    return true;
  }

  asciiOrUtf8Bytes(str: string): number {
    // Single-pass optimistic ASCII copy without TextEncoder allocation;
    // UTF-8 byte length is always >= UTF-16 code unit length, so failing
    // `ensure(len)` guarantees the encoded string cannot fit.
    const start = this.pos;
    const len = str.length;
    if (!this.ensure(len)) return -1;
    for (let i = 0; i < len; i++) {
      const code = str.charCodeAt(i);
      if (code >= 0x80) {
        const encoded = encoder.encode(str);
        if (!this.ensure(encoded.byteLength)) return -1;
        this.buf.set(encoded, start);
        this.pos = start + encoded.byteLength;
        return encoded.byteLength;
      }
      this.buf[start + i] = code;
    }
    this.pos = start + len;
    return len;
  }

  nodeRef(node: NodeRef, fileIndex: ReadonlyMap<string, number>): boolean {
    const idx = fileIndex.get(node.file);
    if (idx !== undefined) {
      if (!this.u32(idx)) return false;
    } else {
      if (!this.u32(INLINE_FILE_SENTINEL)) return false;
      const lenPos = this.pos;
      if (!this.ensure(4)) return false;
      this.pos += 4;
      const written = this.asciiOrUtf8Bytes(node.file);
      if (written < 0) return false;
      this.view.setUint32(lenPos, written, true);
    }
    if (!this.u32(node.index)) return false;
    if (node.token === undefined) {
      return this.u8(0);
    }
    return (
      this.u8(1) &&
      this.i32(node.token.kind) &&
      this.i32(node.token.pos) &&
      this.i32(node.token.end)
    );
  }

  name(units: readonly number[]): boolean {
    const len = units.length;
    if (len > 0x7fff_ffff) return false;
    const start = this.pos;
    const dataStart = start + 4;
    if (!this.ensure(4 + len)) return false;
    let i = 0;
    for (; i < len; i++) {
      const u = units[i];
      if (!Number.isInteger(u) || u < 0 || u > 0xffff) return false;
      if (u >= 0x80) break;
      this.buf[dataStart + i] = u;
    }
    if (i === len) {
      this.view.setUint32(start, len, true);
      this.pos = dataStart + len;
      return true;
    }
    if (!this.ensure(4 + len * 2)) return false;
    this.view.setUint32(start, (NAME_UTF16_FLAG | len) >>> 0, true);
    for (let k = 0; k < i; k++) {
      this.view.setUint16(dataStart + k * 2, units[k], true);
    }
    for (let k = i; k < len; k++) {
      const u = units[k];
      if (!Number.isInteger(u) || u < 0 || u > 0xffff) return false;
      this.view.setUint16(dataStart + k * 2, u, true);
    }
    this.pos = dataStart + len * 2;
    return true;
  }

  op(code: number): number {
    return this.u8(code) ? this.pos : 0;
  }

  nodeOp(
    code: number,
    node: NodeRef,
    fileIndex: ReadonlyMap<string, number>,
  ): number {
    return this.u8(code) && this.nodeRef(node, fileIndex) ? this.pos : 0;
  }

  idOp(code: number, id: number): number {
    return this.u8(code) && this.u32(id) ? this.pos : 0;
  }

  printOp(
    code: number,
    args: {
      readonly id: number;
      readonly node: NodeRef | undefined;
      readonly flags: number | undefined;
    },
    kind: number,
    fileIndex: ReadonlyMap<string, number>,
  ): number {
    const presence = (args.node != null ? 1 : 0) | (args.flags != null ? 2 : 0);
    if (
      !this.u8(code) ||
      !this.u32(args.id) ||
      !this.u8(presence) ||
      !this.u32(kind)
    ) {
      return 0;
    }
    if (args.flags != null && !this.u32(args.flags)) return 0;
    if (args.node != null && !this.nodeRef(args.node, fileIndex)) return 0;
    return this.pos;
  }
}

const writerCache = new WeakMap<Uint8Array, BinaryWriter>();

function isResizableOrGrowable(buf: ArrayBufferLike): boolean {
  if (buf instanceof ArrayBuffer) {
    return 'resizable' in buf && buf.resizable === true;
  }
  if (
    typeof SharedArrayBuffer !== 'undefined' &&
    buf instanceof SharedArrayBuffer
  ) {
    return 'growable' in buf && buf.growable === true;
  }
  return true;
}

function acquireWriter(dst: Uint8Array): BinaryWriter {
  if (isResizableOrGrowable(dst.buffer)) {
    const isolated = new BinaryWriter(dst);
    isolated.inUse = true;
    return isolated;
  }
  const cached = writerCache.get(dst);
  if (cached) {
    if (!cached.inUse) {
      cached.inUse = true;
      cached.pos = 0;
      return cached;
    }
    // Reentrant call targeting the same buffer: use an isolated writer.
    const isolated = new BinaryWriter(dst);
    isolated.inUse = true;
    return isolated;
  }
  const writer = new BinaryWriter(dst);
  writer.inUse = true;
  writerCache.set(dst, writer);
  return writer;
}

/**
 * Encode one semantic `TypeServiceQuery` into `dst`.
 * Returns the written byte length (> 0) on success, or `0` when the query
 * must fall back to `HostTypeBridge` (excluded op, overflow, or out-of-range int).
 */
export function encodeBinaryTypeQuery(
  dst: Uint8Array,
  session: string,
  query: TypeServiceQuery,
  fileIndex: ReadonlyMap<string, number>,
): number {
  if (dst.byteLength === 0) return 0;
  switch (query.op) {
    // Excluded from SHM (always routed through HostTypeBridge).
    case 'rootFileNames':
    case 'configFileParsingDiagnostics':
    case 'optionsDiagnostics':
    case 'globalDiagnostics':
    case 'syntacticDiagnostics':
    case 'semanticDiagnostics':
    case 'declarationDiagnostics':
    case 'suggestionDiagnostics':
      return 0;
  }

  const w = acquireWriter(dst);
  try {
    // Header: [sessionLen: u16][sessionBytes][generation: u32][flags: u8][opCode: u8]
    const cachedSessionBuf = getCachedSessionBytes(session);
    if (cachedSessionBuf !== undefined) {
      if (!w.u16(cachedSessionBuf.byteLength) || !w.bytes(cachedSessionBuf)) {
        return 0;
      }
    } else {
      if (session.length > 0xffff || !w.u16(0)) return 0;
      const sessionBytes = w.asciiOrUtf8Bytes(session);
      if (sessionBytes <= 0 || sessionBytes > 0xffff) return 0;
      w.view.setUint16(0, sessionBytes, true);
    }
    if (!w.u32(query.generation)) return 0;
    if (!w.u8(query.skipRecords ? FLAG_SKIP_RECORDS : 0)) return 0;

    switch (query.op) {
      // CheckerRequest (1..16)
      case 'errorType':
        return w.op(1);
      case 'anyType':
        return w.op(2);
      case 'unknownType':
        return w.op(3);
      case 'stringType':
        return w.op(4);
      case 'numberType':
        return w.op(5);
      case 'booleanType':
        return w.op(6);
      case 'bigIntType':
        return w.op(7);
      case 'eSSymbolType':
        return w.op(8);
      case 'nonPrimitiveType':
        return w.op(9);
      case 'neverType':
        return w.op(10);
      case 'nullType':
        return w.op(11);
      case 'undefinedType':
        return w.op(12);
      case 'trueType':
        return w.op(13);
      case 'falseType':
        return w.op(14);
      case 'void':
        return w.op(15);
      case 'ambientModules':
        return w.op(16);

      // NodeRequest (20..33)
      case 'type':
        return w.nodeOp(20, query.args.node, fileIndex);
      case 'fromTypeNode':
        return w.nodeOp(21, query.args.node, fileIndex);
      case 'context':
        return w.nodeOp(22, query.args.node, fileIndex);
      case 'symbol':
        return w.nodeOp(23, query.args.node, fileIndex);
      case 'declarationSymbol':
        return w.nodeOp(24, query.args.node, fileIndex);
      case 'signature':
        return w.nodeOp(25, query.args.node, fileIndex);
      case 'nodeRecord':
        return w.nodeOp(26, query.args.node, fileIndex);
      case 'shorthandValueSymbol':
        return w.nodeOp(27, query.args.node, fileIndex);
      case 'exportSpecifierLocalTargetSymbol':
        return w.nodeOp(28, query.args.node, fileIndex);
      case 'propertySymbolOfDestructuringAssignment':
        return w.nodeOp(29, query.args.node, fileIndex);
      case 'jsxIntrinsicTagNamesAt':
        return w.nodeOp(30, query.args.node, fileIndex);
      case 'constantValue':
        return w.nodeOp(31, query.args.node, fileIndex);
      case 'isOptionalParameter':
        return w.nodeOp(32, query.args.node, fileIndex);
      case 'isImplementationOfOverload':
        return w.nodeOp(33, query.args.node, fileIndex);

      // TypeRequest (40..63)
      case 'constraint':
        return w.idOp(40, query.args.id);
      case 'apparent':
        return w.idOp(41, query.args.id);
      case 'baseLiteral':
        return w.idOp(42, query.args.id);
      case 'nonNullable':
        return w.idOp(43, query.args.id);
      case 'properties':
        return w.idOp(44, query.args.id);
      case 'augmentedPropertiesOfType':
        return w.idOp(45, query.args.id);
      case 'typeArguments':
        return w.idOp(46, query.args.id);
      case 'isArray':
        return w.idOp(47, query.args.id);
      case 'isArrayLike':
        return w.idOp(48, query.args.id);
      case 'isTuple':
        return w.idOp(49, query.args.id);
      case 'numberIndexType':
        return w.idOp(50, query.args.id);
      case 'stringIndexType':
        return w.idOp(51, query.args.id);
      case 'typeRecord':
        return w.idOp(52, query.args.id);
      case 'typeDetails':
        return w.idOp(53, query.args.id);
      case 'declaredIndexInfos':
        return w.idOp(54, query.args.id);
      case 'awaited':
        return w.idOp(55, query.args.id);
      case 'widened':
        return w.idOp(56, query.args.id);
      case 'baseTypes':
        return w.idOp(57, query.args.id);
      case 'defaultType':
        return w.idOp(58, query.args.id);
      case 'indexInfos':
        return w.idOp(59, query.args.id);
      case 'mappedFields':
        return w.idOp(60, query.args.id);
      case 'classThisType':
        return w.idOp(61, query.args.id);
      case 'isNullable':
        return w.idOp(62, query.args.id);
      case 'nonOptional':
        return w.idOp(63, query.args.id);

      // SymbolRequest (65..79)
      case 'rootSymbols':
        return w.idOp(65, query.args.id);
      case 'mergedSymbol':
        return w.idOp(66, query.args.id);
      case 'isArgumentsSymbol':
        return w.idOp(67, query.args.id);
      case 'isUndefinedSymbol':
        return w.idOp(68, query.args.id);
      case 'aliasedSymbol':
        return w.idOp(69, query.args.id);
      case 'immediateAliasedSymbol':
        return w.idOp(70, query.args.id);
      case 'isUnknownSymbol':
        return w.idOp(71, query.args.id);
      case 'exportsOfModule':
        return w.idOp(72, query.args.id);
      case 'exportSymbol':
        return w.idOp(73, query.args.id);
      case 'fullyQualifiedName':
        return w.idOp(74, query.args.id);
      case 'symbolMembers':
        return w.idOp(75, query.args.id);
      case 'symbolExports':
        return w.idOp(76, query.args.id);
      case 'declaredType':
        return w.idOp(77, query.args.id);
      case 'typeOfSymbol':
        return w.idOp(78, query.args.id);
      case 'symbolRecord':
        return w.idOp(79, query.args.id);

      // SignatureRequest (80..84)
      case 'returnType':
        return w.idOp(80, query.args.id);
      case 'signatureRecord':
        return w.idOp(81, query.args.id);
      case 'typePredicate':
        return w.idOp(82, query.args.id);
      case 'signatureDocumentation':
        return w.idOp(83, query.args.id);
      case 'signatureJSDocTags':
        return w.idOp(84, query.args.id);

      // Multi-argument ops (90..115)
      case 'isTypeAssignableTo':
        return w.u8(90) && w.u32(query.args.source) && w.u32(query.args.target)
          ? w.pos
          : 0;
      case 'signatures':
        return w.u8(91) && w.u32(query.args.id) && w.u32(query.args.kind)
          ? w.pos
          : 0;
      case 'indexInfo':
        return w.u8(92) && w.u32(query.args.id) && w.u32(query.args.kind)
          ? w.pos
          : 0;
      case 'nullableType':
        return w.u8(93) && w.u32(query.args.id) && w.u32(query.args.flags)
          ? w.pos
          : 0;
      case 'parameterType':
        return w.u8(94) && w.u32(query.args.id) && w.i32(query.args.position)
          ? w.pos
          : 0;
      case 'symbolDocumentation':
        return w.u8(95) &&
          w.u32(query.args.id) &&
          w.u8(query.args.withChecker ? 1 : 0)
          ? w.pos
          : 0;
      case 'symbolJSDocTags':
        return w.u8(96) &&
          w.u32(query.args.id) &&
          w.u8(query.args.withChecker ? 1 : 0)
          ? w.pos
          : 0;
      case 'property':
        return w.u8(100) && w.u32(query.args.id) && w.name(query.args.name)
          ? w.pos
          : 0;
      case 'propertyType':
        return w.u8(101) && w.u32(query.args.id) && w.name(query.args.name)
          ? w.pos
          : 0;
      case 'moduleMember':
        return w.u8(102) && w.u32(query.args.id) && w.name(query.args.name)
          ? w.pos
          : 0;
      case 'symbolType':
        return w.u8(110) &&
          w.u32(query.args.id) &&
          w.nodeRef(query.args.node, fileIndex)
          ? w.pos
          : 0;
      case 'contextualArgument':
        return w.u8(111) &&
          w.nodeRef(query.args.node, fileIndex) &&
          w.i32(query.args.index)
          ? w.pos
          : 0;
      case 'resolvedSignature': {
        const optFlags =
          (query.args.withCandidates ? 1 : 0) |
          (query.args.argumentCount !== undefined ? 2 : 0);
        if (
          !w.u8(112) ||
          !w.nodeRef(query.args.node, fileIndex) ||
          !w.u8(optFlags)
        ) {
          return 0;
        }
        if (
          query.args.argumentCount !== undefined &&
          !w.i32(query.args.argumentCount)
        ) {
          return 0;
        }
        return w.pos;
      }
      case 'symbolsInScope':
        return w.u8(113) &&
          w.nodeRef(query.args.node, fileIndex) &&
          w.i32(query.args.meaning)
          ? w.pos
          : 0;
      case 'validPropertyAccess':
        return w.u8(114) &&
          w.nodeRef(query.args.node, fileIndex) &&
          w.name(query.args.name)
          ? w.pos
          : 0;
      case 'parameterPropertySymbols':
        return w.u8(115) &&
          w.nodeRef(query.args.node, fileIndex) &&
          w.name(query.args.name)
          ? w.pos
          : 0;

      // PrintRequest (120..123)
      case 'typeString':
        return w.printOp(120, query.args, 0, fileIndex);
      case 'signatureString':
        return w.printOp(121, query.args, query.args.kind, fileIndex);
      case 'symbolString':
        return w.printOp(122, query.args, query.args.kind, fileIndex);
      case 'typeNode':
        return w.printOp(123, query.args, 0, fileIndex);

      // OP_RAW_JSON escape hatch for rare ops.
      case 'stringLiteralType':
      case 'numberLiteralType':
      case 'bigIntLiteralType':
      case 'typePredicateString':
      case 'resolveName': {
        if (!w.u8(OP_RAW_JSON)) return 0;
        const raw = JSON.stringify(query);
        const written = w.asciiOrUtf8Bytes(raw);
        return written > 0 ? w.pos : 0;
      }

      default: {
        const _exhaustive: never = query;
        return _exhaustive;
      }
    }
  } finally {
    w.pos = 0;
    w.inUse = false;
  }
}
