import type { TypeServiceCompilerData } from './type-service-compiler-data.js';
import type { DecodedFrame } from './frame.js';
import type { ESTreeNode } from './types.js';
import {
  SharedByteBudget,
  WeakObjectCache,
  type ByteBudgetParticipant,
} from './type-service-cache.js';
import {
  isPacketCacheable,
  typeReplyPackets,
  TypePacketReader,
} from './type-service-codec.js';
import {
  FileSyntaxViews,
  GenerationSyntaxViews,
} from './type-service-syntax.js';
import {
  DIRECT_RECORD_OPS,
  recordQueryKey,
  typeQueryKey,
  isCacheableTypeQuery,
  nameToUnits,
  type AnyTypeServiceProjection,
  type FileBinding,
  type IndexInfoFact,
  type NamedSymbolFact,
  type QueryResults,
  type QueryTransport,
  type ScalarRequest,
  type ServiceRequest,
  type SignatureFact,
  type SymbolFact,
  type SyntaxSource,
  type TypeFact,
  type TypeServiceDescriptor,
  type TypeServiceQuery,
} from './type-service-protocol.js';
import {
  createDiagnosticView,
  createIndexInfoView,
  createReadonlyMapView,
  createSignatureView,
  createSymbolView,
  createTypeView,
  memo,
  type CheckerView,
  type ConditionalRootView,
  type DiagnosticView,
  type IndexInfoView,
  type ProgramView,
  type SignatureView,
  type SymbolView,
  type TypeView,
  type ViewHost,
} from './type-service-views.js';

export { SharedByteBudget } from './type-service-cache.js';
export { typeQueryKey } from './type-service-protocol.js';
export type {
  TypeServiceDescriptor,
  TypeServiceProjection,
  TypeServiceQuery,
} from './type-service-protocol.js';
export { createReadonlyMapView } from './type-service-views.js';
export type {
  CheckerView,
  ConditionalRootView,
  DiagnosticView,
  IndexInfoView,
  ProgramView,
  SignatureView,
  SymbolView,
  TypePredicateView,
  TypeView,
} from './type-service-views.js';

function unsupported(surface: string): never {
  throw new Error(`unsupported TypeScript operation: ${surface}`);
}

function copyPacketBytes(bytes: Readonly<Uint8Array>): Uint8Array {
  const copy = new Uint8Array(bytes.byteLength);
  copy.set(bytes);
  return copy;
}

function ownPacketBytes(
  bytes: Readonly<Uint8Array>,
  ownedReplies: boolean,
): Readonly<Uint8Array> {
  // When the transport guarantees every reply buffer is freshly allocated and
  // exclusively owned (e.g. `napi_create_buffer` from SHM RPC or `MessagePort`
  // replies in WorkerTypeServices), reuse standalone non-resizable ArrayBuffer
  // packets zero-copy. Subarray views (RTB1 bundle slices, Node Buffer pool
  // slabs), resizable ArrayBuffers, SharedArrayBuffer views, and untrusted
  // caller transports are always copied.
  if (
    ownedReplies &&
    bytes.byteOffset === 0 &&
    bytes.byteLength === bytes.buffer.byteLength &&
    bytes.buffer instanceof ArrayBuffer &&
    !('resizable' in bytes.buffer && bytes.buffer.resizable === true)
  ) {
    return bytes;
  }
  return copyPacketBytes(bytes);
}

type ObjectKind = 'type' | 'symbol' | 'signature';
interface ObjectBrand {
  readonly kind: ObjectKind;
  readonly id: number;
  knownName?: string;
}

function readCompilerOptions(
  typescript: TypeServiceCompilerData,
  input: Readonly<Record<string, unknown>>,
): Readonly<Record<string, unknown>> {
  const compilerOptions: Record<string, unknown> = { ...input };
  for (const [key, group] of [
    ['jsx', typescript.JsxEmit],
    ['moduleDetection', typescript.ModuleDetectionKind],
  ] as const) {
    const value = compilerOptions[key];
    if (typeof value === 'string') {
      const translated: unknown = Reflect.get(group, value);
      if (typeof translated !== 'number') {
        unsupported(`compilerOptions.${key}.${value}`);
      }
      compilerOptions[key] = translated;
    }
  }
  return compilerOptions;
}

export interface TypeServiceClientOptions {
  readonly maxFactsBytes: number;
  readonly maxSyntaxBytes?: number;
  readonly maxSyntaxFactsBytes?: number;
  /**
   * Opt-in for transports that guarantee every returned standalone packet
   * buffer is freshly allocated and never mutated or reused after return
   * (e.g. `WorkerTypeServices`). Defaults to `false`, copying cached packets.
   */
  readonly ownedReplies?: boolean;
  /** Optional worker-wide aggregate byte cap for cross-file syntax caches. */
  readonly sharedSyntaxBudget?: SharedByteBudget;
  /** Optional worker-wide aggregate byte cap for semantic fact caches. */
  readonly sharedFactsBudget?: SharedByteBudget;
}

interface CancellationTokenLike {
  readonly isCancellationRequested?: () => boolean;
  readonly throwIfCancellationRequested?: () => void;
}

/**
 * One worker owns this client for one Program generation. File handles own
 * ESTree mappings; canonical semantic and syntax identities survive file close.
 */
export class TypeServiceClient {
  private closed = false;
  private readonly facts = new Map<string, TypePacketReader>();
  private replyRecords: Map<string, Readonly<Uint8Array>> | undefined;
  private cancellationToken: CancellationTokenLike | undefined;
  private readonly types = new WeakObjectCache<number, TypeView>();
  private readonly symbols = new WeakObjectCache<number, SymbolView>();
  private readonly signatures = new WeakObjectCache<number, SignatureView>();
  private readonly indexInfos = new WeakObjectCache<number, IndexInfoView>();
  private readonly brands = new WeakMap<object, ObjectBrand>();
  private readonly conditionalRoots = new WeakMap<
    object,
    ConditionalRootView
  >();
  private readonly maxFactsBytes: number;
  private readonly ownedReplies: boolean;
  private readonly sharedFactsBudget: SharedByteBudget | undefined;
  private readonly factsBudgetParticipant: ByteBudgetParticipant = {
    evictOldest: () => this.evictOldestFact(),
  };
  private readonly syntax: GenerationSyntaxViews;
  private readonly viewHost: ViewHost;
  private readonly files = new Set<WeakRef<FileSyntaxViews>>();
  private readonly fileRefs = new WeakMap<
    FileSyntaxViews,
    WeakRef<FileSyntaxViews>
  >();
  private readonly fileCleanup = new FinalizationRegistry<{
    readonly ref: WeakRef<FileSyntaxViews>;
    readonly sourceFileName: string;
    readonly state: { attached: boolean };
  }>((held) => {
    this.files.delete(held.ref);
    if (held.state.attached) {
      held.state.attached = false;
      this.syntax.releaseFile(held.sourceFileName);
    }
  });
  private factBytes = 0;
  readonly program: ProgramView;
  readonly checker: CheckerView;

  constructor(
    private readonly typescript: TypeServiceCompilerData,
    readonly descriptor: TypeServiceDescriptor,
    private transport: QueryTransport | undefined,
    syntax: SyntaxSource,
    options: TypeServiceClientOptions,
  ) {
    const maxSyntaxBytes = options.maxSyntaxBytes ?? 4 << 20;
    const maxSyntaxFactsBytes = options.maxSyntaxFactsBytes ?? 1 << 20;
    if (
      !Number.isSafeInteger(options.maxFactsBytes) ||
      options.maxFactsBytes < 0 ||
      !Number.isSafeInteger(maxSyntaxBytes) ||
      maxSyntaxBytes < 0
    ) {
      throw new Error('invalid type service client budget');
    }
    if (!Number.isSafeInteger(maxSyntaxFactsBytes) || maxSyntaxFactsBytes < 0) {
      throw new Error('invalid syntax fact budget');
    }
    this.maxFactsBytes = options.maxFactsBytes;
    this.ownedReplies = options.ownedReplies === true;
    this.sharedFactsBudget = options.sharedFactsBudget;
    const ensure = () => {
      this.ensure();
    };
    this.syntax = new GenerationSyntaxViews(
      typescript,
      descriptor,
      syntax,
      (node) =>
        this.read({ op: 'nodeRecord', args: { node } }, (packet) =>
          packet.nodeFacts(),
        ),
      ensure,
      maxSyntaxBytes,
      maxSyntaxFactsBytes,
      (node) =>
        this.symbol(this.query({ op: 'declarationSymbol', args: { node } })),
      this.ownedReplies,
      options.sharedSyntaxBudget,
    );

    const errorType = () => this.query({ op: 'errorType', args: {} });
    const requiredType = (readId: () => number): TypeView =>
      this.withReplyRecords(() => {
        const t = this.type(readId());
        if (!t) throw new Error('missing expected compiler type');
        return t;
      });
    const nodeHandle = (
      op:
        | 'type'
        | 'fromTypeNode'
        | 'context'
        | 'symbol'
        | 'signature'
        | 'exportSpecifierLocalTargetSymbol'
        | 'propertySymbolOfDestructuringAssignment'
        | 'shorthandValueSymbol',
      n: object | undefined,
    ) => {
      const node = this.syntax.parseTreeLocation(n);
      if (node) return this.query({ op, args: { node } });
      return op === 'type' || op === 'fromTypeNode' ? errorType() : 0;
    };
    const typeType = (
      op:
        | 'constraint'
        | 'apparent'
        | 'baseLiteral'
        | 'nonNullable'
        | 'nonOptional'
        | 'awaited'
        | 'widened'
        | 'defaultType'
        | 'stringIndexType'
        | 'numberIndexType',
      t: object,
    ) =>
      this.withReplyRecords(() =>
        this.type(this.query({ op, args: { id: this.id(t, 'type') } })),
      );

    const isValidInt32 = (value: unknown): value is number =>
      typeof value === 'number' &&
      Number.isInteger(value) &&
      value >= -0x80000000 &&
      value <= 0x7fffffff;
    const toIndexKind = (kind: unknown): 0 | 1 => (kind === 0 ? 0 : 1);
    const optionalLocation = (node: object | null | undefined) =>
      node ? this.syntax.parseTreeLocation(node) : undefined;

    this.checker = {
      getAnyType: () =>
        requiredType(() => this.query({ op: 'anyType', args: {} })),
      getUnknownType: () =>
        requiredType(() => this.query({ op: 'unknownType', args: {} })),
      getStringType: () =>
        requiredType(() => this.query({ op: 'stringType', args: {} })),
      getNumberType: () =>
        requiredType(() => this.query({ op: 'numberType', args: {} })),
      getBooleanType: () =>
        requiredType(() => this.query({ op: 'booleanType', args: {} })),
      getBigIntType: () =>
        requiredType(() => this.query({ op: 'bigIntType', args: {} })),
      getESSymbolType: () =>
        requiredType(() => this.query({ op: 'eSSymbolType', args: {} })),
      getNonPrimitiveType: () =>
        requiredType(() => this.query({ op: 'nonPrimitiveType', args: {} })),
      getNeverType: () =>
        requiredType(() => this.query({ op: 'neverType', args: {} })),
      getNullType: () =>
        requiredType(() => this.query({ op: 'nullType', args: {} })),
      getUndefinedType: () =>
        requiredType(() => this.query({ op: 'undefinedType', args: {} })),
      getTrueType: () =>
        requiredType(() => this.query({ op: 'trueType', args: {} })),
      getFalseType: () =>
        requiredType(() => this.query({ op: 'falseType', args: {} })),
      getVoidType: () =>
        requiredType(() => this.query({ op: 'void', args: {} })),
      getStringLiteralType: (value) =>
        requiredType(() =>
          this.query({
            op: 'stringLiteralType',
            args: {
              value: nameToUnits(
                typeof value === 'string' ? value : String(value),
              ),
            },
          }),
        ),
      getNumberLiteralType: (value) => {
        const num = typeof value === 'number' ? value : Number(value);
        return requiredType(() =>
          this.query({
            op: 'numberLiteralType',
            args: Number.isNaN(num)
              ? { value: 0, nonFinite: 'NaN' }
              : num === Infinity
                ? { value: 0, nonFinite: 'Infinity' }
                : num === -Infinity
                  ? { value: 0, nonFinite: '-Infinity' }
                  : { value: Object.is(num, -0) ? 0 : num },
          }),
        );
      },
      getBigIntLiteralType: (value) => {
        if (!value || typeof value !== 'object') {
          throw new TypeError('expected PseudoBigInt');
        }
        const raw =
          typeof value.base10Value === 'string' ? value.base10Value : '';
        const base10Value = raw || '0';
        return requiredType(() =>
          this.query({
            op: 'bigIntLiteralType',
            args: {
              negative: Boolean(value.negative) && base10Value !== '0',
              base10Value,
            },
          }),
        );
      },
      getNullableType: (type, flags) => {
        const tf = this.typescript.TypeFlags;
        const masked = flags >>> 0;
        const wireFlags =
          (masked & tf.Undefined ? 1 << 2 : 0) |
          (masked & tf.Null ? 1 << 3 : 0);
        return requiredType(() =>
          this.query({
            op: 'nullableType',
            args: { id: this.id(type, 'type'), flags: wireFlags },
          }),
        );
      },
      getAmbientModules: () =>
        this.namedSymbolsFor(this.query({ op: 'ambientModules', args: {} })),
      getAugmentedPropertiesOfType: (t) =>
        this.namedSymbolsFor(
          this.query({
            op: 'augmentedPropertiesOfType',
            args: { id: this.id(t, 'type') },
          }),
        ),
      getRootSymbols: (s) =>
        this.namedSymbolsFor(
          this.query({
            op: 'rootSymbols',
            args: { id: this.id(s, 'symbol') },
          }),
        ),
      getMergedSymbol: (s) =>
        this.symbol(
          this.query({
            op: 'mergedSymbol',
            args: { id: this.id(s, 'symbol') },
          }),
        ),
      isArgumentsSymbol: (s) =>
        this.query({
          op: 'isArgumentsSymbol',
          args: { id: this.id(s, 'symbol') },
        }),
      isUndefinedSymbol: (s) =>
        this.query({
          op: 'isUndefinedSymbol',
          args: { id: this.id(s, 'symbol') },
        }),
      tryGetMemberInModuleExports: (name, moduleSymbol) => {
        const id = this.id(moduleSymbol, 'symbol');
        if (typeof name !== 'string') return undefined;
        return this.symbol(
          this.query({
            op: 'moduleMember',
            args: { id, name: nameToUnits(name) },
          }),
        );
      },
      isValidPropertyAccess: (n, name) => {
        const node = this.syntax.parseTreeLocation(n);
        if (!node || typeof name !== 'string') return false;
        return this.query({
          op: 'validPropertyAccess',
          args: { node, name: nameToUnits(name) },
        });
      },
      getExportSpecifierLocalTargetSymbol: (n) =>
        this.symbol(nodeHandle('exportSpecifierLocalTargetSymbol', n)),
      getPropertySymbolOfDestructuringAssignment: (n) =>
        this.symbol(nodeHandle('propertySymbolOfDestructuringAssignment', n)),
      getJsxIntrinsicTagNamesAt: (n) => {
        const node = this.syntax.parseTreeLocation(n);
        if (!node) {
          unsupported(
            'getJsxIntrinsicTagNamesAt on a node without a source file',
          );
        }
        return this.namedSymbolsFor(
          this.query({ op: 'jsxIntrinsicTagNamesAt', args: { node } }),
        );
      },
      getConstantValue: (n) => {
        const node = this.syntax.parseTreeLocation(n);
        return node
          ? this.query({ op: 'constantValue', args: { node } })
          : undefined;
      },
      isOptionalParameter: (n) => {
        const node = this.syntax.parseTreeLocation(n);
        return node
          ? this.query({ op: 'isOptionalParameter', args: { node } })
          : false;
      },
      isImplementationOfOverload: (n) => {
        const node = this.syntax.parseTreeLocation(n);
        return node
          ? this.query({ op: 'isImplementationOfOverload', args: { node } })
          : undefined;
      },
      getSymbolsOfParameterPropertyDeclaration: (parameter, parameterName) => {
        const node = this.syntax.parseTreeLocation(parameter);
        if (!node || typeof parameterName !== 'string') return [];
        return this.symbolsFor(
          this.query({
            op: 'parameterPropertySymbols',
            args: { node, name: nameToUnits(parameterName) },
          }),
        );
      },
      runWithCancellationToken: (token, cb) => {
        ensure();
        const previous = this.cancellationToken;
        this.cancellationToken =
          typeof token === 'object' && token !== null
            ? (token as CancellationTokenLike)
            : undefined;
        try {
          return cb(this.checker);
        } finally {
          this.cancellationToken = previous;
        }
      },
      getTypeAtLocation: (n) =>
        this.withReplyRecords(() => this.type(nodeHandle('type', n))),
      getTypeFromTypeNode: (n) =>
        this.withReplyRecords(() => this.type(nodeHandle('fromTypeNode', n))),
      getContextualType: (n) =>
        this.withReplyRecords(() => this.type(nodeHandle('context', n))),
      getContextualTypeForArgumentAtIndex: (n, index) => {
        const node = this.syntax.parseTreeLocation(n);
        if (!node) return undefined;
        if (!isValidInt32(index) || index < 0) {
          throw new TypeError('invalid argument index');
        }
        return this.withReplyRecords(() =>
          this.type(
            this.query({ op: 'contextualArgument', args: { node, index } }),
          ),
        );
      },
      getFullyQualifiedName: (symbol) =>
        this.query({
          op: 'fullyQualifiedName',
          args: { id: this.id(symbol, 'symbol') },
        }),
      symbolToString: (s, enclosing, meaning, flags) =>
        this.query({
          op: 'symbolString',
          args: {
            id: this.id(s, 'symbol'),
            kind: (meaning ?? 0) >>> 0,
            node: optionalLocation(enclosing),
            flags: flags === undefined ? undefined : flags >>> 0,
          },
        }),
      typeToTypeNode: (t, enclosing, flags) => {
        const data = this.query({
          op: 'typeNode',
          args: {
            id: this.id(t, 'type'),
            node: optionalLocation(enclosing),
            flags: flags === undefined ? undefined : flags >>> 0,
          },
        });
        return data && this.syntax.generatedTypeNode(data);
      },
      getSuggestionDiagnostics: (source) =>
        this.query({
          op: 'suggestionDiagnostics',
          args: { node: this.syntax.location(source) },
        }).map((d) => createDiagnosticView(this.viewHost, d)),
      getBaseConstraintOfType: (t) => typeType('constraint', t),
      getApparentType: (t) => typeType('apparent', t),
      getBaseTypeOfLiteralType: (t) => typeType('baseLiteral', t),
      getNonNullableType: (t) => typeType('nonNullable', t),
      isNullableType: (t) =>
        this.query({ op: 'isNullable', args: { id: this.id(t, 'type') } }),
      getNonOptionalType: (t) => typeType('nonOptional', t),
      getAwaitedType: (t) => typeType('awaited', t),
      getWidenedType: (t) => typeType('widened', t),
      getDefaultFromTypeParameter: (t) => typeType('defaultType', t),
      getBaseTypes: (t) =>
        this.withReplyRecords(() =>
          this.typesFor(
            this.query({ op: 'baseTypes', args: { id: this.id(t, 'type') } }),
          ),
        ),
      isTypeAssignableTo: (source, target) =>
        this.query({
          op: 'isTypeAssignableTo',
          args: {
            source: this.id(source, 'type'),
            target: this.id(target, 'type'),
          },
        }),
      typeToString: (t, enclosing, flags) =>
        this.query({
          op: 'typeString',
          args: {
            id: this.id(t, 'type'),
            node: optionalLocation(enclosing),
            flags: flags === undefined ? undefined : flags >>> 0,
          },
        }),
      typePredicateToString: (predicate, enclosing, flags) => {
        ensure();
        if (!predicate || typeof predicate !== 'object') {
          throw new TypeError('expected TypePredicate');
        }
        const kind =
          predicate.kind === 1 || predicate.kind === 2 || predicate.kind === 3
            ? predicate.kind
            : 0;
        const parameterIndex =
          predicate.parameterIndex == null
            ? undefined
            : isValidInt32(predicate.parameterIndex)
              ? predicate.parameterIndex
              : 0;
        return this.query({
          op: 'typePredicateString',
          args: {
            kind,
            parameterName:
              predicate.parameterName == null
                ? undefined
                : nameToUnits(
                    typeof predicate.parameterName === 'string'
                      ? predicate.parameterName
                      : String(predicate.parameterName),
                  ),
            parameterIndex,
            type: predicate.type ? this.id(predicate.type, 'type') : 0,
            node: optionalLocation(enclosing),
            flags: flags === undefined ? undefined : flags >>> 0,
          },
        });
      },
      signatureToString: (s, enclosing, flags, kind = 0) =>
        this.query({
          op: 'signatureString',
          args: {
            id: this.id(s, 'signature'),
            node: optionalLocation(enclosing),
            flags: flags === undefined ? undefined : flags >>> 0,
            kind: kind === 1 ? 1 : 0,
          },
        }),
      getSymbolAtLocation: (n) => this.symbol(nodeHandle('symbol', n)),
      getSymbolsInScope: (n, meaning) => {
        const node = this.syntax.parseTreeLocation(n);
        return node
          ? this.namedSymbolsFor(
              this.query({
                op: 'symbolsInScope',
                args: { node, meaning: meaning | 0 },
              }),
            )
          : [];
      },
      resolveName: (name, location, kind, excludeGlobals) => {
        ensure();
        const node = optionalLocation(location);
        if (typeof name !== 'string') return undefined;
        return this.symbol(
          this.query({
            op: 'resolveName',
            args: {
              name: nameToUnits(name),
              node,
              kind: kind | 0,
              excludeGlobals: Boolean(excludeGlobals),
            },
          }),
        );
      },
      getAliasedSymbol: (s) =>
        this.symbol(
          this.query({
            op: 'aliasedSymbol',
            args: { id: this.id(s, 'symbol') },
          }),
        ),
      getImmediateAliasedSymbol: (s) =>
        this.symbol(
          this.query({
            op: 'immediateAliasedSymbol',
            args: { id: this.id(s, 'symbol') },
          }),
        ),
      isUnknownSymbol: (s) =>
        this.query({
          op: 'isUnknownSymbol',
          args: { id: this.id(s, 'symbol') },
        }),
      getExportsOfModule: (s) =>
        this.namedSymbolsFor(
          this.query({
            op: 'exportsOfModule',
            args: { id: this.id(s, 'symbol') },
          }),
        ),
      getExportSymbolOfSymbol: (s) =>
        this.symbol(
          this.query({
            op: 'exportSymbol',
            args: { id: this.id(s, 'symbol') },
          }),
        ),
      getShorthandAssignmentValueSymbol: (n) =>
        this.symbol(nodeHandle('shorthandValueSymbol', n)),
      getTypeOfSymbol: (s) =>
        this.withReplyRecords(() =>
          this.type(
            this.query({
              op: 'typeOfSymbol',
              args: { id: this.id(s, 'symbol') },
            }),
          ),
        ),
      getTypeOfSymbolAtLocation: (s, n) => {
        const id = this.id(s, 'symbol');
        const node = this.syntax.parseTreeLocation(n);
        return this.withReplyRecords(() =>
          this.type(
            node
              ? this.query({ op: 'symbolType', args: { id, node } })
              : errorType(),
          ),
        );
      },
      getDeclaredTypeOfSymbol: (s) =>
        this.withReplyRecords(() =>
          this.type(
            this.query({
              op: 'declaredType',
              args: { id: this.id(s, 'symbol') },
            }),
          ),
        ),
      getPropertiesOfType: (t) =>
        this.namedSymbolsFor(
          this.query({ op: 'properties', args: { id: this.id(t, 'type') } }),
        ),
      getPropertyOfType: (t, name) => {
        const id = this.id(t, 'type');
        if (typeof name !== 'string') return undefined;
        return this.symbol(
          this.query({
            op: 'property',
            args: { id, name: nameToUnits(name) },
          }),
        );
      },
      getTypeOfPropertyOfType: (t, name) => {
        const id = this.id(t, 'type');
        if (typeof name !== 'string') return undefined;
        return this.withReplyRecords(() =>
          this.type(
            this.query({
              op: 'propertyType',
              args: { id, name: nameToUnits(name) },
            }),
          ),
        );
      },
      getIndexTypeOfType: (t, kind) =>
        typeType(
          toIndexKind(kind) === 0 ? 'stringIndexType' : 'numberIndexType',
          t,
        ),
      getIndexInfoOfType: (t, kind) =>
        this.withReplyRecords(() => {
          const [info] = this.query({
            op: 'indexInfo',
            args: { id: this.id(t, 'type'), kind: toIndexKind(kind) },
          });
          return info && this.indexInfo(info);
        }),
      getIndexInfosOfType: (t) =>
        this.withReplyRecords(() =>
          this.query({
            op: 'indexInfos',
            args: { id: this.id(t, 'type') },
          }).map((info) => this.indexInfo(info)),
        ),
      getTypeArguments: (t) => {
        const id = this.id(t, 'type');
        const view = this.types.get(id);
        if (
          ((view?.objectFlags ?? 0) & this.typescript.ObjectFlags.Reference) ===
          0
        ) {
          return [];
        }
        return this.withReplyRecords(() =>
          this.typesFor(this.query({ op: 'typeArguments', args: { id } })),
        );
      },
      isArrayType: (t) =>
        this.query({ op: 'isArray', args: { id: this.id(t, 'type') } }),
      isArrayLikeType: (t) =>
        this.query({ op: 'isArrayLike', args: { id: this.id(t, 'type') } }),
      isTupleType: (t) =>
        this.query({ op: 'isTuple', args: { id: this.id(t, 'type') } }),
      getSignatureFromDeclaration: (n) =>
        this.signature(nodeHandle('signature', n)),
      getResolvedSignature: (n, candidatesOutArray, argumentCount) => {
        const node = this.syntax.parseTreeLocation(n);
        if (!node) return undefined;
        const count =
          argumentCount !== undefined && Number.isFinite(argumentCount)
            ? Math.trunc(argumentCount)
            : undefined;
        const ids = this.query({
          op: 'resolvedSignature',
          args: {
            node,
            withCandidates: candidatesOutArray != null,
            argumentCount: count,
          },
        });
        if (candidatesOutArray != null) {
          for (let i = 1; i < ids.length; i++) {
            const candidate = this.signature(ids[i]);
            if (candidate) candidatesOutArray.push(candidate);
          }
        }
        return this.signature(ids[0] ?? 0);
      },
      getReturnTypeOfSignature: (s) =>
        this.withReplyRecords(() =>
          this.type(
            this.query({
              op: 'returnType',
              args: { id: this.id(s, 'signature') },
            }),
          ),
        ),
      getTypePredicateOfSignature: (s) =>
        this.withReplyRecords(() => {
          const fact = this.query({
            op: 'typePredicate',
            args: { id: this.id(s, 'signature') },
          });
          return fact && { ...fact, type: this.type(fact.type) };
        }),
      getSignaturesOfType: (t, kind) => {
        const id = this.id(t, 'type');
        if (kind !== 0 && kind !== 1) return [];
        return this.signaturesFor(
          this.query({
            op: 'signatures',
            args: { id, kind },
          }),
        );
      },
    };

    this.viewHost = {
      typescript: this.typescript,
      checker: this.checker,
      ensure,
      withReplyRecords: (run) => this.withReplyRecords(run),
      query: (req) => this.query(req),
      typeFact: (id) => this.typeFact(id),
      symbolFact: (id) => this.symbolFact(id),
      signatureFact: (id) => this.signatureFact(id),
      type: (id) => this.type(id),
      symbol: (id, knownName) => this.symbol(id, knownName),
      signature: (id) => this.signature(id),
      typesFor: (ids) => this.typesFor(ids),
      symbolsFor: (ids) => this.symbolsFor(ids),
      indexInfo: (fact) => this.indexInfo(fact),
      nodeRef: (ref) => this.syntax.nodeRef(ref),
      sourceView: (file) => this.syntax.sourceView(file),
      diagnosticSourceView: (file, filePath) =>
        this.syntax.diagnosticSourceView(file, filePath),
      conditionalRootFor: (node, create) => {
        const existing = this.conditionalRoots.get(node);
        if (existing) return existing;
        const created = create();
        this.conditionalRoots.set(node, created);
        return created;
      },
    };

    const compilerOptions = memo(ensure, () => {
      const options: Record<string, unknown> = {
        ...readCompilerOptions(typescript, descriptor.compilerOptions),
      };
      if (options.paths && typeof options.paths === 'object') {
        const frozenPaths: Record<string, unknown> = {};
        for (const [key, targets] of Object.entries(options.paths)) {
          frozenPaths[key] = Array.isArray(targets)
            ? Object.freeze(targets.slice())
            : targets;
        }
        options.paths = Object.freeze(frozenPaths);
      }
      return Object.freeze(options);
    });
    const rootFileNames = memo(ensure, () =>
      Object.freeze(this.query({ op: 'rootFileNames', args: {} })),
    );
    const sourceFiles = memo(ensure, () =>
      Object.freeze(
        descriptor.sources.map((s) => {
          const source = this.syntax.sourceView(s.fileName);
          if (!source) throw new Error('Program source unavailable');
          return source;
        }),
      ),
    );

    this.program = {
      getTypeChecker: () => {
        ensure();
        return this.checker;
      },
      getCompilerOptions: compilerOptions,
      getCurrentDirectory: () => {
        ensure();
        return descriptor.currentDirectory;
      },
      emit: () => {
        ensure();
        return unsupported('Program.emit');
      },
      getSourceFileByPath: (path) => this.syntax.sourceByPath(path),
      getConfigFileParsingDiagnostics: () =>
        this.diagnostics({ op: 'configFileParsingDiagnostics', args: {} }),
      getOptionsDiagnostics: () =>
        this.diagnostics({ op: 'optionsDiagnostics', args: {} }),
      getGlobalDiagnostics: () =>
        this.diagnostics({ op: 'globalDiagnostics', args: {} }),
      getSyntacticDiagnostics: (source) =>
        this.diagnostics({
          op: 'syntacticDiagnostics',
          args: { node: source && this.syntax.location(source) },
        }),
      getSemanticDiagnostics: (source) =>
        this.diagnostics({
          op: 'semanticDiagnostics',
          args: { node: source && this.syntax.location(source) },
        }),
      getDeclarationDiagnostics: (source) =>
        this.diagnostics({
          op: 'declarationDiagnostics',
          args: { node: source && this.syntax.location(source) },
        }),
      getRootFileNames: rootFileNames,
      getSourceFile: (name) => {
        ensure();
        return typeof name === 'string' && name.length > 0
          ? this.syntax.sourceView(name)
          : undefined;
      },
      getSourceFiles: sourceFiles,
      sourceFileToPackageName: createReadonlyMapView(() =>
        this.syntax.packageNames(),
      ),
      isSourceFileFromExternalLibrary: (source) =>
        this.syntax.metadata(source).external,
      isSourceFileDefaultLibrary: (source) =>
        this.syntax.metadata(source).defaultLibrary,
    };
  }

  private diagnostics(
    request: ServiceRequest<
      | 'configFileParsingDiagnostics'
      | 'optionsDiagnostics'
      | 'globalDiagnostics'
      | 'syntacticDiagnostics'
      | 'semanticDiagnostics'
      | 'declarationDiagnostics'
    >,
  ): readonly DiagnosticView[] {
    return this.query(request).map((d) =>
      createDiagnosticView(this.viewHost, d),
    );
  }

  private ensure(): void {
    if (this.closed) throw new Error('type service client is closed');
  }

  close(): void {
    this.closed = true;
    this.sharedFactsBudget?.unregister(
      this.factsBudgetParticipant,
      this.factBytes,
    );
    for (const reader of this.facts.values()) reader.close();
    this.facts.clear();
    this.replyRecords = undefined;
    this.cancellationToken = undefined;
    this.factBytes = 0;
    this.types.clear();
    this.symbols.clear();
    this.signatures.clear();
    this.indexInfos.clear();
    for (const ref of [...this.files]) {
      const syntax = ref.deref();
      if (syntax) {
        this.releaseSyntax(syntax);
        syntax.close();
      }
    }
    this.files.clear();
    this.syntax.close();
    this.transport = undefined;
  }

  [Symbol.dispose](): void {
    this.close();
  }

  private withReplyRecords<T>(run: () => T): T {
    const outer = this.replyRecords;
    this.replyRecords = new Map();
    try {
      return run();
    } finally {
      this.replyRecords = outer;
    }
  }

  private checkCancellation(): void {
    const token = this.cancellationToken;
    if (!token) return;
    if (typeof token.throwIfCancellationRequested === 'function') {
      token.throwIfCancellationRequested();
    } else if (
      typeof token.isCancellationRequested === 'function' &&
      token.isCancellationRequested()
    ) {
      throw new Error('Operation was canceled.');
    }
  }

  private read<K>(
    request: ServiceRequest,
    read: (packet: TypePacketReader) => K,
  ): K {
    this.ensure();
    this.checkCancellation();
    const transport = this.transport;
    if (!transport) throw new Error('type service transport unavailable');
    const query: TypeServiceQuery =
      this.maxFactsBytes === 0 &&
      !this.replyRecords &&
      DIRECT_RECORD_OPS.has(request.op)
        ? {
            generation: this.descriptor.generation,
            ...request,
            skipRecords: true,
          }
        : {
            generation: this.descriptor.generation,
            ...request,
          };
    if (
      !isCacheableTypeQuery(query) &&
      !(
        (query.op === 'type' || query.op === 'constantValue') &&
        this.syntax.isStableNodeQuery(query.op, query.args.node)
      )
    ) {
      const reader = this.ingest(query, transport(query, '', false));
      try {
        return read(reader);
      } finally {
        reader.close();
      }
    }
    const key = typeQueryKey(query);
    let reader = this.facts.get(key);
    if (reader) {
      this.facts.delete(key);
      this.facts.set(key, reader);
      this.sharedFactsBudget?.touch(this.factsBudgetParticipant);
    } else {
      const transientBytes = this.replyRecords?.get(key);
      if (transientBytes) {
        this.replyRecords?.delete(key);
        const transient = new TypePacketReader(transientBytes);
        try {
          return read(transient);
        } finally {
          transient.close();
        }
      }
      reader = this.ingest(query, transport(query, key, true), key);
    }
    const beforeBytes = reader.retainedBytes;
    try {
      return read(reader);
    } finally {
      if (this.facts.get(key) !== reader) {
        reader.close();
      } else {
        const delta = reader.retainedBytes - beforeBytes;
        if (delta > 0) {
          this.factBytes += delta;
          this.sharedFactsBudget?.add(this.factsBudgetParticipant, delta);
          this.evictFacts();
          this.sharedFactsBudget?.reserve(this.factsBudgetParticipant, 0);
        }
      }
    }
  }

  private evictOldestFact(): number {
    const oldest = this.facts.entries().next().value;
    if (!oldest) return 0;
    const freed = oldest[0].length * 2 + oldest[1].retainedBytes;
    this.factBytes -= freed;
    this.sharedFactsBudget?.release(freed);
    oldest[1].close();
    this.facts.delete(oldest[0]);
    return freed;
  }

  private evictFacts(reserveBytes = 0): void {
    while (this.factBytes + reserveBytes > this.maxFactsBytes) {
      if (this.evictOldestFact() === 0) break;
    }
  }

  private store(key: string, bytes: Readonly<Uint8Array>): TypePacketReader {
    const existing = this.facts.get(key);
    if (existing) return existing;
    const size = key.length * 2 + bytes.byteLength;
    if (
      size > this.maxFactsBytes ||
      (this.sharedFactsBudget !== undefined &&
        size > this.sharedFactsBudget.maxBytes)
    ) {
      return new TypePacketReader(bytes);
    }
    const reader = new TypePacketReader(
      ownPacketBytes(bytes, this.ownedReplies),
    );
    this.evictFacts(size);
    if (
      this.sharedFactsBudget !== undefined &&
      !this.sharedFactsBudget.reserve(this.factsBudgetParticipant, size)
    ) {
      return reader;
    }
    this.facts.set(key, reader);
    this.factBytes += size;
    this.sharedFactsBudget?.add(this.factsBudgetParticipant, size);
    return reader;
  }

  private ingest(
    query: TypeServiceQuery,
    bytes: Readonly<Uint8Array>,
    cacheKey?: string,
  ): TypePacketReader {
    const reply = typeReplyPackets(bytes);
    for (const record of reply.records) {
      if (!isPacketCacheable(record.packet)) continue;
      const key = recordQueryKey(query.generation, record.op, record.id);
      const reader = this.store(key, record.packet);
      if (this.facts.get(key) !== reader) {
        reader.close();
        // Keep uncached type records only for the enclosing eager view build
        // so zero-budget clients avoid re-querying without retaining memory.
        if (this.replyRecords && record.op === 'typeRecord') {
          this.replyRecords.set(key, copyPacketBytes(record.packet));
        }
      }
    }
    return cacheKey === undefined || !isPacketCacheable(reply.packet)
      ? new TypePacketReader(reply.packet)
      : this.store(cacheKey, reply.packet);
  }

  private query<Q extends ScalarRequest>(request: Q): QueryResults[Q['op']] {
    return this.read(request, (packet) => packet.scalar<Q['op']>(request.op));
  }

  private typeFact(id: number): TypeFact {
    return this.read({ op: 'typeRecord', args: { id } }, (packet) =>
      packet.typeFact(),
    );
  }

  private symbolFact(id: number): SymbolFact {
    return this.read({ op: 'symbolRecord', args: { id } }, (packet) =>
      packet.symbolFact(),
    );
  }

  private signatureFact(id: number): SignatureFact {
    return this.read({ op: 'signatureRecord', args: { id } }, (packet) =>
      packet.signatureFact(),
    );
  }

  private id(object: object, kind: ObjectKind): number {
    this.ensure();
    const brand = this.brands.get(object);
    if (brand?.kind !== kind) throw new Error(`foreign ${kind} handle`);
    return brand.id;
  }

  private intern<T extends object>(
    map: WeakObjectCache<number, T>,
    kind: ObjectKind,
    id: number,
    create: (brand: ObjectBrand) => T,
  ): T | undefined {
    this.ensure();
    if (!id) return undefined;
    const old = map.get(id);
    if (old) return old;
    const brand: ObjectBrand = { kind, id };
    const object = create(brand);
    this.brands.set(object, brand);
    map.set(id, object);
    return object;
  }

  private typesFor(ids: readonly number[]): TypeView[] {
    const out: TypeView[] = [];
    for (const id of ids) {
      const t = this.type(id);
      if (t) out.push(t);
    }
    return out;
  }

  private symbolsFor(ids: readonly number[]): SymbolView[] {
    const out: SymbolView[] = [];
    for (const id of ids) {
      const s = this.symbol(id);
      if (s) out.push(s);
    }
    return out;
  }

  private namedSymbolsFor(facts: readonly NamedSymbolFact[]): SymbolView[] {
    const out: SymbolView[] = [];
    for (const { id, name } of facts) {
      const s = this.symbol(id, name);
      if (s) out.push(s);
    }
    return out;
  }

  private signaturesFor(ids: readonly number[]): SignatureView[] {
    const out: SignatureView[] = [];
    for (const id of ids) {
      const s = this.signature(id);
      if (s) out.push(s);
    }
    return out;
  }

  private indexInfo(fact: IndexInfoFact): IndexInfoView {
    const old = this.indexInfos.get(fact.id);
    if (old) return old;
    const info = createIndexInfoView(this.viewHost, fact);
    this.indexInfos.set(fact.id, info);
    return info;
  }

  private type(id: number): TypeView | undefined {
    return this.intern(this.types, 'type', id, () =>
      createTypeView(this.viewHost, id),
    );
  }

  private symbol(id: number, knownName?: string): SymbolView | undefined {
    const view = this.intern(this.symbols, 'symbol', id, (brand) =>
      createSymbolView(this.viewHost, id, brand),
    );
    if (view && knownName !== undefined) {
      const brand = this.brands.get(view);
      if (brand) brand.knownName = knownName;
    }
    return view;
  }

  private signature(id: number): SignatureView | undefined {
    return this.intern(this.signatures, 'signature', id, () =>
      createSignatureView(this.viewHost, id),
    );
  }

  file(binding: FileBinding): TypeServiceFile {
    this.ensure();
    if (binding.generation !== this.descriptor.generation) {
      throw new Error('foreign file binding');
    }
    const state = { attached: false };
    const syntax = new FileSyntaxViews(
      this.syntax,
      binding,
      () => {
        this.ensure();
      },
      state,
      this.ownedReplies,
    );
    const ref = new WeakRef(syntax);
    this.files.add(ref);
    this.fileRefs.set(syntax, ref);
    // Track FileSyntaxViews (retained by the handle and every returned node
    // map) rather than TypeServiceFile so collecting the temporary handle
    // cannot close maps that callers still hold.
    this.fileCleanup.register(
      syntax,
      { ref, sourceFileName: binding.sourceFileName, state },
      syntax,
    );
    return new TypeServiceFile(this, binding, syntax, () => {
      this.releaseSyntax(syntax);
    });
  }

  /**
   * Open a file handle for the duration of `run` and close it automatically
   * when `run` returns (or when a returned promise/thenable settles) so
   * callers cannot leak per-file ESTree mappings.
   *
   * Any thenable return branch (including union members, `Promise` subclasses,
   * or minimal `void`-returning thenables) is normalized to a plain
   * `Promise<Awaited<...>>` so custom methods are not promised after wrapping.
   */
  withFile<T>(
    binding: FileBinding,
    run: (file: TypeServiceFile) => T,
  ): WithFileResult<T>;
  withFile<T>(
    binding: FileBinding,
    run: (file: TypeServiceFile) => PromiseLike<T>,
  ): Promise<Awaited<T>>;
  withFile(
    binding: FileBinding,
    run: (file: TypeServiceFile) => unknown,
  ): unknown {
    const file = this.file(binding);
    let pending = false;
    try {
      const result = run(file);
      if (
        (typeof result === 'object' || typeof result === 'function') &&
        result !== null
      ) {
        // Read `then` at most once, then delegate adoption to Promise.resolve
        // via a wrapper thenable so V8 schedules invoking the captured method
        // in a PromiseResolveThenableJob microtask after withFile returns.
        const then: unknown = Reflect.get(result, 'then');
        if (typeof then === 'function') {
          const settled = Promise.resolve({
            then(
              resolve: (value: unknown) => void,
              reject: (reason?: unknown) => void,
            ) {
              Reflect.apply(then, result, [resolve, reject]);
            },
          }).finally(() => {
            file.close();
          });
          pending = true;
          return settled;
        }
      }
      return result;
    } finally {
      if (!pending) file.close();
    }
  }

  private releaseSyntax(syntax: FileSyntaxViews): void {
    const ref = this.fileRefs.get(syntax);
    if (ref) {
      this.files.delete(ref);
      this.fileRefs.delete(syntax);
    }
    this.fileCleanup.unregister(syntax);
  }
}

export type WithFileResult<T> = T extends null | undefined
  ? T
  : T extends object & { then(...args: readonly never[]): unknown }
    ? Promise<Awaited<T>>
    : T;

type NodeMaps = Pick<
  FileSyntaxViews,
  'esTreeNodeToTSNodeMap' | 'tsNodeToESTreeNodeMap'
>;

export interface ParserServiceOptions {
  readonly emitDecoratorMetadata?: boolean;
  readonly experimentalDecorators?: boolean;
  readonly isolatedDeclarations?: boolean;
}

export function syntaxOnlyParserServices(
  { esTreeNodeToTSNodeMap, tsNodeToESTreeNodeMap }: Readonly<NodeMaps>,
  options?: Readonly<ParserServiceOptions>,
) {
  return {
    esTreeNodeToTSNodeMap,
    tsNodeToESTreeNodeMap,
    program: null,
    emitDecoratorMetadata: options?.emitDecoratorMetadata === true,
    experimentalDecorators: options?.experimentalDecorators === true,
    isolatedDeclarations: options?.isolatedDeclarations === true,
  };
}

export class TypeServiceFile {
  private closed = false;

  constructor(
    private readonly owner: TypeServiceClient,
    readonly binding: FileBinding,
    private readonly syntax: FileSyntaxViews,
    private readonly onClose: () => void,
  ) {}

  close(): void {
    if (this.closed) return;
    this.closed = true;
    this.syntax.close();
    this.onClose();
  }

  [Symbol.dispose](): void {
    this.close();
  }

  /**
   * Build a `lintFile` parserServices callback bound to this file handle and
   * projection, automatically forwarding per-file `parserOptions`.
   */
  parserServicesFactory(
    projection: AnyTypeServiceProjection,
    sourceFileName = this.binding.sourceFileName,
  ) {
    return (
      frame: Readonly<DecodedFrame>,
      parserOptions?: Readonly<ParserServiceOptions>,
    ) => this.parserServices(frame, projection, sourceFileName, parserOptions);
  }

  parserServices(
    frame: Readonly<DecodedFrame>,
    projection: AnyTypeServiceProjection,
    sourceFileName = this.binding.sourceFileName,
    parserOptions?: Readonly<ParserServiceOptions>,
  ) {
    if (this.closed) throw new Error('file type services are closed');
    this.syntax.attach(frame, projection, sourceFileName);
    const options = this.owner.descriptor.compilerOptions;
    if (this.owner.descriptor.syntaxOnly) {
      return syntaxOnlyParserServices(this.syntax, {
        emitDecoratorMetadata:
          parserOptions?.emitDecoratorMetadata ??
          options.emitDecoratorMetadata === true,
        experimentalDecorators:
          parserOptions?.experimentalDecorators ??
          options.experimentalDecorators === true,
        isolatedDeclarations:
          parserOptions?.isolatedDeclarations ??
          options.isolatedDeclarations === true,
      });
    }
    // A typed Program is authoritative for project compiler flags; ignore
    // per-file parserOptions overrides to match @typescript-eslint/parser.
    const owner = this.owner;
    const toTS = this.syntax.esTreeNodeToTSNodeMap.get;
    return {
      program: owner.program,
      esTreeNodeToTSNodeMap: this.syntax.esTreeNodeToTSNodeMap,
      tsNodeToESTreeNodeMap: this.syntax.tsNodeToESTreeNodeMap,
      getContextualType: (node: Readonly<ESTreeNode>) =>
        owner.checker.getContextualType(toTS(node)),
      getResolvedSignature: (
        node: Readonly<ESTreeNode>,
        candidatesOutArray?: SignatureView[],
        argumentCount?: number,
      ) =>
        owner.checker.getResolvedSignature(
          toTS(node),
          candidatesOutArray,
          argumentCount,
        ),
      getTypeAtLocation: (node: Readonly<ESTreeNode>) =>
        owner.checker.getTypeAtLocation(toTS(node)),
      getSymbolAtLocation: (node: Readonly<ESTreeNode>) =>
        owner.checker.getSymbolAtLocation(toTS(node)),
      getTypeFromTypeNode: (node: Readonly<ESTreeNode>) =>
        owner.checker.getTypeFromTypeNode(toTS(node)),
      getTypeOfSymbolAtLocation: (
        symbol: Readonly<SymbolView>,
        node: Readonly<ESTreeNode>,
      ) => owner.checker.getTypeOfSymbolAtLocation(symbol, toTS(node)),
      emitDecoratorMetadata: options.emitDecoratorMetadata === true,
      experimentalDecorators: options.experimentalDecorators === true,
      isolatedDeclarations: options.isolatedDeclarations === true,
    };
  }
}
