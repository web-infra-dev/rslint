import type ts from 'typescript';
import type { TypeServiceCompilerData } from './type-service-compiler-data.js';
import type {
  DiagnosticFact,
  IndexInfoFact,
  NodeRef,
  QueryResults,
  ScalarRequest,
  SignatureFact,
  SymbolFact,
  TypeDetailFact,
  TypeFact,
} from './type-service-protocol.js';

export interface ConditionalRootView {
  readonly node: object;
  readonly checkType: TypeView;
  readonly extendsType: TypeView;
  readonly isDistributive: boolean;
  readonly inferTypeParameters?: readonly TypeView[];
  readonly outerTypeParameters?: readonly TypeView[];
  readonly aliasSymbol?: SymbolView;
  readonly aliasTypeArguments?: readonly TypeView[];
}

export interface TypeView {
  readonly checker: CheckerView;
  readonly id: number;
  readonly flags: number;
  readonly symbol?: SymbolView;
  readonly aliasSymbol?: SymbolView;
  readonly intrinsicName?: string;
  readonly escapedName?: string;
  readonly objectFlags?: number;
  readonly value?: TypeFact['value'];
  readonly types?: readonly TypeView[];
  readonly texts?: readonly string[];
  readonly type?: TypeView;
  readonly objectType?: TypeView;
  readonly indexType?: TypeView;
  readonly checkType?: TypeView;
  readonly extendsType?: TypeView;
  readonly root?: ConditionalRootView;
  readonly target?: TypeView;
  readonly typeArguments?: readonly TypeView[];
  readonly aliasTypeArguments?: readonly TypeView[];
  readonly typeParameters?: readonly TypeView[];
  readonly outerTypeParameters?: readonly TypeView[];
  readonly localTypeParameters?: readonly TypeView[];
  readonly typeParameter?: TypeView;
  readonly constraintType?: TypeView;
  readonly templateType?: TypeView;
  readonly modifiersType?: TypeView;
  readonly thisType?: TypeView;
  readonly declaredIndexInfos?: readonly IndexInfoView[];
  readonly combinedFlags?: number;
  readonly readonly?: boolean;
  readonly elementFlags?: readonly number[];
  readonly minLength?: number;
  readonly fixedLength?: number;
  readonly hasRestElement?: boolean;
  readonly labeledElementDeclarations?: readonly (object | undefined)[];
  getFlags(): number;
  getSymbol(): SymbolView | undefined;
  isUnion(): boolean;
  isIntersection(): boolean;
  isUnionOrIntersection(): boolean;
  isLiteral(): boolean;
  isStringLiteral(): boolean;
  isNumberLiteral(): boolean;
  isTypeParameter(): boolean;
  isClassOrInterface(): boolean;
  isClass(): boolean;
  isIndexType(): boolean;
  getCallSignatures(): readonly SignatureView[];
  getConstructSignatures(): readonly SignatureView[];
  getProperties(): SymbolView[];
  getApparentProperties(): SymbolView[];
  getProperty(name: string): SymbolView | undefined;
  isNullableType(): boolean;
  getNonNullableType(): TypeView | undefined;
  getNonOptionalType(): TypeView | undefined;
  getConstraint(): TypeView | undefined;
  getDefault(): TypeView | undefined;
  getBaseTypes(): TypeView[] | undefined;
  getStringIndexType(): TypeView | undefined;
  getNumberIndexType(): TypeView | undefined;
}

export interface SymbolView {
  readonly id: number;
  readonly name: string;
  readonly escapedName: string;
  readonly flags: number;
  readonly parent: SymbolView | undefined;
  readonly declarations: readonly object[] | undefined;
  readonly valueDeclaration: object | undefined;
  readonly exports: ReadonlyMap<string, SymbolView> | undefined;
  readonly members: ReadonlyMap<string, SymbolView> | undefined;
  readonly links:
    | { readonly checkFlags: number; readonly type: TypeView | undefined }
    | undefined;
  getName(): string;
  getEscapedName(): string;
  getFlags(): number;
  getDeclarations(): readonly object[] | undefined;
  getDocumentationComment(
    checker?: CheckerView,
  ): readonly ts.SymbolDisplayPart[];
  getJsDocTags(checker?: CheckerView): readonly ts.JSDocTagInfo[];
}

export interface SignatureView {
  readonly id: number;
  readonly parameters: readonly SymbolView[];
  readonly declaration: object | undefined;
  readonly typeParameters: readonly TypeView[] | undefined;
  readonly thisParameter: SymbolView | undefined;
  readonly minArgumentCount: number;
  getParameters(): readonly SymbolView[];
  getTypeParameters(): readonly TypeView[] | undefined;
  getTypeParameterAtPosition(position: number): TypeView | undefined;
  getDeclaration(): object | undefined;
  getReturnType(): TypeView | undefined;
  getDocumentationComment(
    checker?: CheckerView,
  ): readonly ts.SymbolDisplayPart[];
  getJsDocTags(): readonly ts.JSDocTagInfo[];
}

export interface IndexInfoView {
  readonly keyType: TypeView;
  readonly type: TypeView;
  readonly isReadonly: boolean;
  readonly declaration: object | undefined;
}

export interface TypePredicateView {
  readonly kind: number;
  readonly parameterName: string | undefined;
  readonly parameterIndex: number | undefined;
  readonly type: TypeView | undefined;
}

export interface DiagnosticView extends Omit<
  ts.Diagnostic,
  'file' | 'relatedInformation'
> {
  readonly file: object | undefined;
  readonly relatedInformation?: readonly DiagnosticView[];
}

export interface CheckerView {
  getAnyType(): TypeView;
  getUnknownType(): TypeView;
  getStringType(): TypeView;
  getNumberType(): TypeView;
  getBooleanType(): TypeView;
  getBigIntType(): TypeView;
  getESSymbolType(): TypeView;
  getNonPrimitiveType(): TypeView;
  getNeverType(): TypeView;
  getNullType(): TypeView;
  getUndefinedType(): TypeView;
  getTrueType(): TypeView;
  getFalseType(): TypeView;
  getVoidType(): TypeView;
  getStringLiteralType(value: string): TypeView;
  getNumberLiteralType(value: number): TypeView;
  getBigIntLiteralType(value: Readonly<ts.PseudoBigInt>): TypeView;
  getNullableType(type: object, flags: number): TypeView;
  getAmbientModules(): readonly SymbolView[];
  getAugmentedPropertiesOfType(t: object): readonly SymbolView[];
  getRootSymbols(s: object): readonly SymbolView[];
  getMergedSymbol(s: object): SymbolView | undefined;
  isArgumentsSymbol(s: object): boolean;
  isUndefinedSymbol(s: object): boolean;
  tryGetMemberInModuleExports(
    name: string,
    moduleSymbol: object,
  ): SymbolView | undefined;
  isValidPropertyAccess(n: object, name: string): boolean;
  getExportSpecifierLocalTargetSymbol(n: object): SymbolView | undefined;
  getPropertySymbolOfDestructuringAssignment(n: object): SymbolView | undefined;
  getJsxIntrinsicTagNamesAt(n: object): readonly SymbolView[];
  getConstantValue(n: object): string | number | undefined;
  isOptionalParameter(n: object): boolean;
  isImplementationOfOverload(n: object): boolean | undefined;
  getSymbolsOfParameterPropertyDeclaration(
    parameter: object,
    parameterName: string,
  ): readonly SymbolView[];
  runWithCancellationToken<T>(
    token: unknown,
    cb: (checker: CheckerView) => T,
  ): T;
  getTypeAtLocation(n: object | undefined): TypeView | undefined;
  getTypeFromTypeNode(n: object | undefined): TypeView | undefined;
  getContextualType(n: object | undefined): TypeView | undefined;
  getContextualTypeForArgumentAtIndex(
    n: object,
    index: number,
  ): TypeView | undefined;
  getFullyQualifiedName(symbol: object): string;
  symbolToString(
    s: object,
    enclosing?: object,
    meaning?: number,
    flags?: number,
  ): string;
  typeToTypeNode(
    type: object,
    enclosing?: object,
    flags?: number,
  ): object | undefined;
  getSuggestionDiagnostics(source: object): readonly DiagnosticView[];
  getBaseConstraintOfType(t: object): TypeView | undefined;
  getApparentType(t: object): TypeView | undefined;
  getBaseTypeOfLiteralType(t: object): TypeView | undefined;
  getNonNullableType(t: object): TypeView | undefined;
  isNullableType(t: object): boolean;
  getNonOptionalType(t: object): TypeView | undefined;
  getAwaitedType(t: object): TypeView | undefined;
  getWidenedType(t: object): TypeView | undefined;
  getBaseTypes(t: object): readonly TypeView[];
  getDefaultFromTypeParameter(t: object): TypeView | undefined;
  isTypeAssignableTo(source: object, target: object): boolean;
  typeToString(t: object, enclosing?: object, flags?: number): string;
  typePredicateToString(
    predicate: Readonly<TypePredicateView>,
    enclosing?: object,
    flags?: number,
  ): string;
  signatureToString(
    s: object,
    enclosing?: object,
    flags?: number,
    kind?: number,
  ): string;
  getSymbolAtLocation(n: object | undefined): SymbolView | undefined;
  getSymbolsInScope(n: object, meaning: number): readonly SymbolView[];
  resolveName(
    name: string,
    location: object | undefined,
    meaning: number,
    excludeGlobals: boolean,
  ): SymbolView | undefined;
  getAliasedSymbol(s: object): SymbolView | undefined;
  getImmediateAliasedSymbol(s: object): SymbolView | undefined;
  isUnknownSymbol(s: object): boolean;
  getExportsOfModule(s: object): readonly SymbolView[];
  getExportSymbolOfSymbol(s: object): SymbolView | undefined;
  getShorthandAssignmentValueSymbol(
    n: object | undefined,
  ): SymbolView | undefined;
  getTypeOfSymbol(s: object): TypeView | undefined;
  getTypeOfSymbolAtLocation(
    s: object,
    n: object | undefined,
  ): TypeView | undefined;
  getDeclaredTypeOfSymbol(s: object): TypeView | undefined;
  getPropertiesOfType(t: object): readonly SymbolView[];
  getPropertyOfType(t: object, name: string): SymbolView | undefined;
  getTypeOfPropertyOfType(t: object, name: string): TypeView | undefined;
  getIndexTypeOfType(t: object, kind: number): TypeView | undefined;
  getIndexInfoOfType(t: object, kind: number): IndexInfoView | undefined;
  getIndexInfosOfType(t: object): readonly IndexInfoView[];
  getTypeArguments(t: object): readonly TypeView[];
  isArrayType(t: object): boolean;
  isArrayLikeType(t: object): boolean;
  isTupleType(t: object): boolean;
  getSignatureFromDeclaration(n: object): SignatureView | undefined;
  getResolvedSignature(
    n: object | undefined,
    candidatesOutArray?: SignatureView[],
    argumentCount?: number,
  ): SignatureView | undefined;
  getReturnTypeOfSignature(s: object): TypeView | undefined;
  getTypePredicateOfSignature(s: object): TypePredicateView | undefined;
  getSignaturesOfType(t: object, kind: number): readonly SignatureView[];
}

export interface ProgramView {
  getConfigFileParsingDiagnostics(): readonly DiagnosticView[];
  getOptionsDiagnostics(): readonly DiagnosticView[];
  getGlobalDiagnostics(): readonly DiagnosticView[];
  getSyntacticDiagnostics(source?: object): readonly DiagnosticView[];
  getSemanticDiagnostics(source?: object): readonly DiagnosticView[];
  getDeclarationDiagnostics(source?: object): readonly DiagnosticView[];
  getRootFileNames(): readonly string[];
  emit(): never;
  getTypeChecker(): CheckerView;
  getCompilerOptions(): Readonly<Record<string, unknown>>;
  getCurrentDirectory(): string;
  getSourceFileByPath(path: string): object | undefined;
  getSourceFile(name: string): object | undefined;
  getSourceFiles(): readonly object[];
  readonly sourceFileToPackageName: ReadonlyMap<string, string>;
  isSourceFileFromExternalLibrary(source: object): boolean;
  isSourceFileDefaultLibrary(source: object): boolean;
}

export interface ViewHost {
  readonly typescript: TypeServiceCompilerData;
  readonly checker: CheckerView;
  ensure(): void;
  withReplyRecords<T>(run: () => T): T;
  query<Q extends ScalarRequest>(request: Q): QueryResults[Q['op']];
  typeFact(id: number): TypeFact;
  symbolFact(id: number): SymbolFact;
  signatureFact(id: number): SignatureFact;
  type(id: number): TypeView | undefined;
  symbol(id: number, knownName?: string): SymbolView | undefined;
  signature(id: number): SignatureView | undefined;
  typesFor(ids: readonly number[]): readonly TypeView[];
  symbolsFor(ids: readonly number[]): readonly SymbolView[];
  indexInfo(fact: IndexInfoFact): IndexInfoView;
  nodeRef(ref: NodeRef | undefined): object | undefined;
  sourceView(file: string): object | undefined;
  diagnosticSourceView(file: string, filePath?: string): object | undefined;
  conditionalRootFor(
    node: object,
    create: () => ConditionalRootView,
  ): ConditionalRootView;
}

const UNSET = Symbol('unset');
type Cached<T> = T | typeof UNSET;

export function memo<T>(ensure: () => void, read: () => T): () => T {
  let cached: Cached<T> = UNSET;
  return () => {
    ensure();
    if (cached === UNSET) cached = read();
    return cached;
  };
}

function* guardMapIterator<T>(
  read: () => unknown,
  inner: IterableIterator<T>,
): MapIterator<T> {
  while (true) {
    read();
    const step = inner.next();
    if (step.done) return undefined;
    yield step.value;
  }
}

class ReadonlyMapView<K, V> implements ReadonlyMap<K, V> {
  readonly #read: () => ReadonlyMap<K, V>;

  constructor(read: () => ReadonlyMap<K, V>) {
    this.#read = read;
  }

  get [Symbol.toStringTag](): string {
    return 'Map';
  }

  get size(): number {
    return this.#read().size;
  }

  get(key: K): V | undefined {
    return this.#read().get(key);
  }

  has(key: K): boolean {
    return this.#read().has(key);
  }

  keys(): MapIterator<K> {
    return guardMapIterator(this.#read, this.#read().keys());
  }

  values(): MapIterator<V> {
    return guardMapIterator(this.#read, this.#read().values());
  }

  entries(): MapIterator<[K, V]> {
    return guardMapIterator(this.#read, this.#read().entries());
  }

  forEach(
    callbackfn: (value: V, key: K, map: ReadonlyMap<K, V>) => void,
    thisArg?: unknown,
  ): void {
    const map = this.#read();
    if (typeof callbackfn !== 'function') {
      throw new TypeError(`${String(callbackfn)} is not a function`);
    }
    for (const [key, value] of map.entries()) {
      this.#read();
      callbackfn.call(thisArg, value, key, this);
    }
  }

  declare [Symbol.iterator]: () => MapIterator<[K, V]>;
}

const readonlyMapEntriesDescriptor = Object.getOwnPropertyDescriptor(
  ReadonlyMapView.prototype,
  'entries',
);
if (readonlyMapEntriesDescriptor) {
  Object.defineProperty(
    ReadonlyMapView.prototype,
    Symbol.iterator,
    readonlyMapEntriesDescriptor,
  );
}

export function createReadonlyMapView<K, V>(
  read: () => ReadonlyMap<K, V>,
): ReadonlyMap<K, V> {
  return Object.freeze(new ReadonlyMapView(read));
}

function unsupportedFlag(name: string): never {
  throw new Error(`unsupported TypeScript operation: ${name}`);
}

function defineReadonlyValue(
  target: object,
  key: string,
  value: unknown,
): void {
  Object.defineProperty(target, key, {
    value,
    writable: false,
    enumerable: true,
    configurable: false,
  });
}

function readonlyGetterDescriptor<T>(
  get: (this: T) => unknown,
): PropertyDescriptor {
  return {
    get,
    enumerable: true,
    configurable: false,
  };
}

function configurableGetterDescriptor<T>(
  get: (this: T) => unknown,
): PropertyDescriptor {
  return {
    get,
    enumerable: true,
    configurable: true,
  };
}

/**
 * Fixed-shape `TypeView` implementation with kind-appropriate own getters via
 * shared static `PropertyDescriptor`s and `#private` lazy slots. Avoids JS
 * Proxy reflection traps, per-client `WeakMap`s, `{ value }` wrapper boxes,
 * and per-instance getter/memo closures while preserving exact `in`,
 * `Object.keys`, `hasOwnProperty`, and `Object.getOwnPropertyDescriptor`
 * semantics.
 */
class TypeViewImpl implements TypeView {
  declare readonly id: number;
  declare readonly checker: CheckerView;
  declare readonly flags: number;
  declare readonly symbol?: SymbolView;
  declare readonly aliasSymbol?: SymbolView;
  declare readonly intrinsicName?: string;
  declare readonly escapedName?: string;
  declare readonly objectFlags?: number;
  declare readonly value?: TypeFact['value'];
  declare readonly types?: readonly TypeView[];
  declare readonly texts?: readonly string[];
  declare readonly type?: TypeView;
  declare readonly objectType?: TypeView;
  declare readonly indexType?: TypeView;
  declare readonly checkType?: TypeView;
  declare readonly extendsType?: TypeView;
  declare readonly root?: ConditionalRootView;
  declare readonly target?: TypeView;
  declare readonly aliasTypeArguments?: readonly TypeView[];
  declare readonly typeParameters?: readonly TypeView[];
  declare readonly outerTypeParameters?: readonly TypeView[];
  declare readonly localTypeParameters?: readonly TypeView[];
  declare readonly typeParameter?: TypeView;
  declare readonly constraintType?: TypeView;
  declare readonly templateType?: TypeView;
  declare readonly modifiersType?: TypeView;
  declare readonly thisType?: TypeView;
  declare readonly declaredIndexInfos?: readonly IndexInfoView[];
  declare readonly combinedFlags?: number;
  declare readonly readonly?: boolean;
  declare readonly elementFlags?: readonly number[];
  declare readonly minLength?: number;
  declare readonly fixedLength?: number;
  declare readonly hasRestElement?: boolean;
  declare readonly labeledElementDeclarations?: readonly (object | undefined)[];

  readonly #host: Readonly<ViewHost>;
  readonly #id: number;
  readonly #flags: number;
  readonly #objectFlags: number | undefined;
  readonly #symbolId: number;
  readonly #aliasId: number;
  readonly #targetId: number;
  readonly #intrinsicName: string | undefined;
  readonly #escapedName: string | undefined;
  readonly #literalValue: TypeFact['value'];
  readonly #tuple: TypeFact['tuple'];
  readonly #typeOperandIds: readonly number[] | undefined;
  readonly #aliasTypeArgumentIds: readonly number[] | undefined;
  readonly #typeParameterIds: readonly number[] | undefined;

  // Lazy checker-backed caches (replaces 13 WeakMaps + { value } boxes)
  #typeArguments: Cached<readonly TypeView[] | undefined> = UNSET;
  #callSignatures: Cached<readonly SignatureView[]> = UNSET;
  #constructSignatures: Cached<readonly SignatureView[]> = UNSET;
  #properties: Cached<readonly SymbolView[]> = UNSET;
  #apparentProperties: Cached<readonly SymbolView[]> = UNSET;
  #isNullableType: Cached<boolean> = UNSET;
  #nonNullableType: Cached<TypeView | undefined> = UNSET;
  #nonOptionalType: Cached<TypeView | undefined> = UNSET;
  #constraint: Cached<TypeView | undefined> = UNSET;
  #defaultType: Cached<TypeView | undefined> = UNSET;
  #baseTypes: Cached<readonly TypeView[] | undefined> = UNSET;
  #stringIndexType: Cached<TypeView | undefined> = UNSET;
  #numberIndexType: Cached<TypeView | undefined> = UNSET;

  // Lazy fact/detail caches (replaces per-instance memo() closures)
  #details: Cached<TypeDetailFact> = UNSET;
  #symbol: Cached<SymbolView | undefined> = UNSET;
  #aliasSymbol: Cached<SymbolView | undefined> = UNSET;
  #target: Cached<TypeView | undefined> = UNSET;
  #typeOperands: Cached<readonly TypeView[] | undefined> = UNSET;
  #aliasTypeArguments: Cached<readonly TypeView[] | undefined> = UNSET;
  #typeParameters: Cached<readonly TypeView[] | undefined> = UNSET;
  #conditionalRoot: Cached<ConditionalRootView | undefined> = UNSET;
  #thisType: Cached<TypeView | undefined> = UNSET;

  static readonly #BASE_DESCRIPTORS: PropertyDescriptorMap = {
    checker: readonlyGetterDescriptor<TypeViewImpl>(function () {
      this.#host.ensure();
      return this.#host.checker;
    }),
    flags: readonlyGetterDescriptor<TypeViewImpl>(function () {
      this.#host.ensure();
      return this.#flags;
    }),
  };

  static readonly #DESC_OBJECT_FLAGS = readonlyGetterDescriptor<TypeViewImpl>(
    function () {
      this.#host.ensure();
      return this.#objectFlags;
    },
  );

  static readonly #DESC_SYMBOL = readonlyGetterDescriptor<TypeViewImpl>(
    function () {
      this.#host.ensure();
      if (this.#symbol === UNSET) {
        this.#symbol = this.#host.symbol(this.#symbolId);
      }
      return this.#symbol;
    },
  );

  static readonly #ALIAS_DESCRIPTORS: PropertyDescriptorMap = {
    aliasSymbol: readonlyGetterDescriptor<TypeViewImpl>(function () {
      this.#host.ensure();
      if (this.#aliasSymbol === UNSET) {
        this.#aliasSymbol = this.#host.symbol(this.#aliasId);
      }
      return this.#aliasSymbol;
    }),
    aliasTypeArguments: readonlyGetterDescriptor<TypeViewImpl>(function () {
      this.#host.ensure();
      if (this.#aliasTypeArguments === UNSET) {
        this.#aliasTypeArguments = this.#typeList(this.#aliasTypeArgumentIds);
      }
      return this.#aliasTypeArguments;
    }),
  };

  static readonly #DESC_INTRINSIC_NAME = readonlyGetterDescriptor<TypeViewImpl>(
    function () {
      this.#host.ensure();
      return this.#intrinsicName;
    },
  );

  static readonly #DESC_ESCAPED_NAME = readonlyGetterDescriptor<TypeViewImpl>(
    function () {
      this.#host.ensure();
      return this.#escapedName;
    },
  );

  static readonly #DESC_VALUE = readonlyGetterDescriptor<TypeViewImpl>(
    function () {
      this.#host.ensure();
      return this.#literalValue;
    },
  );

  static readonly #DESC_TYPES = readonlyGetterDescriptor<TypeViewImpl>(
    function () {
      return this.#getTypeOperands();
    },
  );

  static readonly #DESC_TEXTS = readonlyGetterDescriptor<TypeViewImpl>(
    function () {
      const texts = this.#getDetails().texts;
      return texts && Object.freeze(texts);
    },
  );

  static readonly #DESC_TYPE = readonlyGetterDescriptor<TypeViewImpl>(
    function () {
      return this.#getTypeOperands()?.[0];
    },
  );

  static readonly #INDEXED_ACCESS_DESCRIPTORS: PropertyDescriptorMap = {
    objectType: readonlyGetterDescriptor<TypeViewImpl>(function () {
      return this.#getTypeOperands()?.[0];
    }),
    indexType: readonlyGetterDescriptor<TypeViewImpl>(function () {
      return this.#getTypeOperands()?.[1];
    }),
  };

  static readonly #CONDITIONAL_DESCRIPTORS: PropertyDescriptorMap = {
    checkType: readonlyGetterDescriptor<TypeViewImpl>(function () {
      return this.#getTypeOperands()?.[0];
    }),
    extendsType: readonlyGetterDescriptor<TypeViewImpl>(function () {
      return this.#getTypeOperands()?.[1];
    }),
    root: readonlyGetterDescriptor<TypeViewImpl>(function () {
      return this.#getConditionalRoot();
    }),
  };

  static readonly #DESC_TARGET = readonlyGetterDescriptor<TypeViewImpl>(
    function () {
      this.#host.ensure();
      if (this.#target === UNSET) {
        this.#target = this.#host.type(this.#targetId);
      }
      return this.#target;
    },
  );

  static readonly #CLASS_DESCRIPTORS: PropertyDescriptorMap = {
    typeParameters: readonlyGetterDescriptor<TypeViewImpl>(function () {
      this.#host.ensure();
      if (this.#typeParameters === UNSET) {
        this.#typeParameters = this.#typeList(this.#typeParameterIds);
      }
      return this.#typeParameters;
    }),
    outerTypeParameters: readonlyGetterDescriptor<TypeViewImpl>(function () {
      return this.#typeList(this.#getDetails().outer);
    }),
    localTypeParameters: readonlyGetterDescriptor<TypeViewImpl>(function () {
      return this.#typeList(this.#getDetails().local);
    }),
    thisType: readonlyGetterDescriptor<TypeViewImpl>(function () {
      this.#host.ensure();
      if (this.#thisType === UNSET) {
        this.#thisType = this.#host.withReplyRecords(() =>
          this.#host.type(
            this.#host.query({ op: 'classThisType', args: { id: this.#id } }),
          ),
        );
      }
      return this.#thisType;
    }),
    declaredIndexInfos: readonlyGetterDescriptor<TypeViewImpl>(function () {
      return this.#host.withReplyRecords(() => {
        const infos = this.#host.query({
          op: 'declaredIndexInfos',
          args: { id: this.#id },
        });
        if (!infos) return undefined;
        const out = new Array<IndexInfoView>(infos.length);
        for (let i = 0; i < infos.length; i++) {
          out[i] = this.#host.indexInfo(infos[i]);
        }
        return Object.freeze(out);
      });
    }),
  };

  static readonly #TUPLE_DESCRIPTORS: PropertyDescriptorMap = {
    combinedFlags: readonlyGetterDescriptor<TypeViewImpl>(function () {
      this.#host.ensure();
      return this.#tuple!.combinedFlags;
    }),
    readonly: readonlyGetterDescriptor<TypeViewImpl>(function () {
      this.#host.ensure();
      return this.#tuple!.readonly;
    }),
    elementFlags: readonlyGetterDescriptor<TypeViewImpl>(function () {
      const elements = this.#getDetails().elements;
      return elements && Object.freeze(elements);
    }),
    minLength: readonlyGetterDescriptor<TypeViewImpl>(function () {
      return this.#getDetails().minLength;
    }),
    fixedLength: readonlyGetterDescriptor<TypeViewImpl>(function () {
      return this.#getDetails().fixedLength;
    }),
    hasRestElement: readonlyGetterDescriptor<TypeViewImpl>(function () {
      const elements = this.#getDetails().elements;
      if (!elements) return undefined;
      for (let i = 0; i < elements.length; i++) {
        if ((elements[i] & 12) !== 0) return true;
      }
      return false;
    }),
    labeledElementDeclarations: readonlyGetterDescriptor<TypeViewImpl>(
      function () {
        const labels = this.#getDetails().labels;
        if (!labels) return undefined;
        const out = new Array<object | undefined>(labels.length);
        for (let i = 0; i < labels.length; i++) {
          out[i] = this.#host.nodeRef(labels[i]);
        }
        return Object.freeze(out);
      },
    ),
  };

  static readonly #MAPPED_DESCRIPTORS: PropertyDescriptorMap = {
    typeParameter: readonlyGetterDescriptor<TypeViewImpl>(function () {
      return this.#readMapped(0);
    }),
    constraintType: readonlyGetterDescriptor<TypeViewImpl>(function () {
      return this.#readMapped(1);
    }),
    templateType: readonlyGetterDescriptor<TypeViewImpl>(function () {
      return this.#readMapped(2);
    }),
    modifiersType: readonlyGetterDescriptor<TypeViewImpl>(function () {
      return this.#readMapped(3);
    }),
  };

  constructor(host: Readonly<ViewHost>, id: number) {
    this.#host = host;
    this.#id = id;
    const tf = host.typescript.TypeFlags;
    const of = host.typescript.ObjectFlags;

    const fact = host.typeFact(id);
    let flagsValue = 0;
    for (let i = 0; i < fact.flags.length; i++) {
      const name = fact.flags[i];
      if (name === 'None') continue;
      const flag: unknown = Reflect.get(tf, name);
      if (typeof flag !== 'number') unsupportedFlag(`TypeFlags.${name}`);
      flagsValue |= flag;
    }

    let objectFlagsValue: number | undefined;
    if (fact.objectFlags !== undefined) {
      let acc = 0;
      for (let i = 0; i < fact.objectFlags.length; i++) {
        const name = fact.objectFlags[i];
        const flag: unknown = Reflect.get(of, name);
        if (typeof flag !== 'number') unsupportedFlag(`ObjectFlags.${name}`);
        acc |= flag;
      }
      objectFlagsValue = acc;
    }

    const literalRaw = fact.value;
    this.#flags = flagsValue;
    this.#objectFlags = objectFlagsValue;
    this.#symbolId = fact.symbol;
    this.#aliasId = fact.aliasSymbol;
    this.#targetId = fact.target;
    this.#intrinsicName = fact.intrinsicName;
    this.#escapedName = fact.escapedName;
    this.#literalValue =
      typeof literalRaw === 'object'
        ? Object.freeze({ ...literalRaw })
        : literalRaw;
    this.#tuple = fact.tuple;
    this.#typeOperandIds = fact.typeOperands;
    this.#aliasTypeArgumentIds = fact.aliasTypeArguments;
    this.#typeParameterIds = fact.typeParameters;

    defineReadonlyValue(this, 'id', id);
    Object.defineProperties(this, TypeViewImpl.#BASE_DESCRIPTORS);

    const objFlags = objectFlagsValue ?? 0;

    if (objectFlagsValue !== undefined) {
      Object.defineProperty(
        this,
        'objectFlags',
        TypeViewImpl.#DESC_OBJECT_FLAGS,
      );
    }
    if (
      (flagsValue &
        (tf.Object |
          tf.TypeParameter |
          tf.StringLiteral |
          tf.NumberLiteral |
          tf.BigIntLiteral |
          tf.StringMapping)) !==
        0 ||
      fact.symbol !== 0
    ) {
      Object.defineProperty(this, 'symbol', TypeViewImpl.#DESC_SYMBOL);
    }
    if (
      fact.aliasSymbol !== 0 ||
      (flagsValue &
        (tf.UnionOrIntersection | tf.Conditional | tf.IndexedAccess)) !==
        0 ||
      (objFlags & (of.Mapped | of.Instantiated)) !== 0
    ) {
      Object.defineProperties(this, TypeViewImpl.#ALIAS_DESCRIPTORS);
    }
    if (fact.intrinsicName !== undefined) {
      Object.defineProperty(
        this,
        'intrinsicName',
        TypeViewImpl.#DESC_INTRINSIC_NAME,
      );
    }
    if (fact.escapedName !== undefined) {
      Object.defineProperty(
        this,
        'escapedName',
        TypeViewImpl.#DESC_ESCAPED_NAME,
      );
    }
    if (this.#literalValue !== undefined) {
      Object.defineProperty(this, 'value', TypeViewImpl.#DESC_VALUE);
    }
    if ((flagsValue & (tf.UnionOrIntersection | tf.TemplateLiteral)) !== 0) {
      Object.defineProperty(this, 'types', TypeViewImpl.#DESC_TYPES);
    }
    if ((flagsValue & tf.TemplateLiteral) !== 0) {
      Object.defineProperty(this, 'texts', TypeViewImpl.#DESC_TEXTS);
    }
    if ((flagsValue & (tf.Index | tf.StringMapping)) !== 0) {
      Object.defineProperty(this, 'type', TypeViewImpl.#DESC_TYPE);
    }
    if ((flagsValue & tf.IndexedAccess) !== 0) {
      Object.defineProperties(this, TypeViewImpl.#INDEXED_ACCESS_DESCRIPTORS);
    }
    if ((flagsValue & tf.Conditional) !== 0) {
      Object.defineProperties(this, TypeViewImpl.#CONDITIONAL_DESCRIPTORS);
    }
    if (fact.target !== 0) {
      Object.defineProperty(this, 'target', TypeViewImpl.#DESC_TARGET);
    }
    if (
      (objFlags & (of.ClassOrInterface | of.Tuple)) !== 0 &&
      (fact.target === 0 || fact.target === id)
    ) {
      Object.defineProperties(this, TypeViewImpl.#CLASS_DESCRIPTORS);
    }
    if (fact.tuple !== undefined) {
      Object.defineProperties(this, TypeViewImpl.#TUPLE_DESCRIPTORS);
    }
    if ((objFlags & of.Mapped) !== 0) {
      Object.defineProperties(this, TypeViewImpl.#MAPPED_DESCRIPTORS);
    }
  }

  #typeList(
    ids: readonly number[] | undefined,
  ): readonly TypeView[] | undefined {
    return ids ? Object.freeze(this.#host.typesFor(ids)) : undefined;
  }

  #getDetails(): TypeDetailFact {
    this.#host.ensure();
    if (this.#details === UNSET) {
      this.#details = this.#host.query({
        op: 'typeDetails',
        args: { id: this.#id },
      });
    }
    return this.#details;
  }

  #getTypeOperands(): readonly TypeView[] | undefined {
    this.#host.ensure();
    if (this.#typeOperands === UNSET) {
      this.#typeOperands = this.#typeList(this.#typeOperandIds);
    }
    return this.#typeOperands;
  }

  #getConditionalRoot(): ConditionalRootView | undefined {
    this.#host.ensure();
    if (this.#conditionalRoot === UNSET) {
      const d = this.#getDetails();
      const node = this.#host.nodeRef(d.root);
      this.#conditionalRoot = node
        ? this.#host.conditionalRootFor(node, () => {
            const checkType = this.#host.type(d.rootCheck);
            const extendsType = this.#host.type(d.rootExtends);
            if (!checkType || !extendsType) {
              throw new Error('incomplete conditional root type');
            }
            return Object.freeze({
              node,
              checkType,
              extendsType,
              isDistributive: d.distributive,
              inferTypeParameters: this.#typeList(d.infer),
              outerTypeParameters: this.#typeList(d.rootOuter),
              aliasSymbol: this.#host.symbol(d.rootAlias),
              aliasTypeArguments: this.#typeList(d.rootArguments),
            });
          })
        : undefined;
    }
    return this.#conditionalRoot;
  }

  #readMapped(index: 0 | 1 | 2 | 3): TypeView | undefined {
    return this.#host.withReplyRecords(() => {
      const ids = this.#host.query({
        op: 'mappedFields',
        args: { id: this.#id },
      });
      return this.#host.type(ids[index] ?? 0);
    });
  }

  get typeArguments(): readonly TypeView[] | undefined {
    this.#host.ensure();
    if (this.#typeArguments === UNSET) {
      this.#typeArguments =
        (this.#objectFlags ?? 0) & this.#host.typescript.ObjectFlags.Reference
          ? Object.freeze(this.#host.checker.getTypeArguments(this))
          : undefined;
    }
    return this.#typeArguments;
  }

  getFlags(): number {
    return this.flags;
  }

  getSymbol(): SymbolView | undefined {
    return this.symbol;
  }

  isUnion(): boolean {
    return !!(this.flags & this.#host.typescript.TypeFlags.Union);
  }

  isIntersection(): boolean {
    return !!(this.flags & this.#host.typescript.TypeFlags.Intersection);
  }

  isUnionOrIntersection(): boolean {
    return !!(this.flags & this.#host.typescript.TypeFlags.UnionOrIntersection);
  }

  isLiteral(): boolean {
    const tf = this.#host.typescript.TypeFlags;
    return !!(
      this.flags &
      (tf.StringLiteral | tf.NumberLiteral | tf.BigIntLiteral)
    );
  }

  isStringLiteral(): boolean {
    return !!(this.flags & this.#host.typescript.TypeFlags.StringLiteral);
  }

  isNumberLiteral(): boolean {
    return !!(this.flags & this.#host.typescript.TypeFlags.NumberLiteral);
  }

  isTypeParameter(): boolean {
    return !!(this.flags & this.#host.typescript.TypeFlags.TypeParameter);
  }

  isClassOrInterface(): boolean {
    return !!(
      (this.objectFlags ?? 0) &
      this.#host.typescript.ObjectFlags.ClassOrInterface
    );
  }

  isClass(): boolean {
    return !!(
      (this.objectFlags ?? 0) & this.#host.typescript.ObjectFlags.Class
    );
  }

  isIndexType(): boolean {
    return !!(this.flags & this.#host.typescript.TypeFlags.Index);
  }

  getCallSignatures(): readonly SignatureView[] {
    this.#host.ensure();
    if (this.#callSignatures === UNSET) {
      this.#callSignatures = Object.freeze(
        this.#host.checker.getSignaturesOfType(this, 0),
      );
    }
    return this.#callSignatures;
  }

  getConstructSignatures(): readonly SignatureView[] {
    this.#host.ensure();
    if (this.#constructSignatures === UNSET) {
      this.#constructSignatures = Object.freeze(
        this.#host.checker.getSignaturesOfType(this, 1),
      );
    }
    return this.#constructSignatures;
  }

  getProperties(): SymbolView[] {
    this.#host.ensure();
    if (this.#properties === UNSET) {
      this.#properties = Object.freeze(
        this.#host.checker.getPropertiesOfType(this),
      );
    }
    return this.#properties.slice();
  }

  getApparentProperties(): SymbolView[] {
    this.#host.ensure();
    if (this.#apparentProperties === UNSET) {
      this.#apparentProperties = Object.freeze(
        this.#host.checker.getAugmentedPropertiesOfType(this),
      );
    }
    return this.#apparentProperties.slice();
  }

  getProperty(name: string): SymbolView | undefined {
    return this.#host.checker.getPropertyOfType(this, name);
  }

  isNullableType(): boolean {
    this.#host.ensure();
    if (this.#isNullableType === UNSET) {
      this.#isNullableType = this.#host.checker.isNullableType(this);
    }
    return this.#isNullableType;
  }

  getNonNullableType(): TypeView | undefined {
    this.#host.ensure();
    if (this.#nonNullableType === UNSET) {
      this.#nonNullableType = this.#host.checker.getNonNullableType(this);
    }
    return this.#nonNullableType;
  }

  getNonOptionalType(): TypeView | undefined {
    this.#host.ensure();
    if (this.#nonOptionalType === UNSET) {
      this.#nonOptionalType = this.#host.checker.getNonOptionalType(this);
    }
    return this.#nonOptionalType;
  }

  getConstraint(): TypeView | undefined {
    this.#host.ensure();
    if (this.#constraint === UNSET) {
      this.#constraint = this.#host.checker.getBaseConstraintOfType(this);
    }
    return this.#constraint;
  }

  getDefault(): TypeView | undefined {
    this.#host.ensure();
    if (this.#defaultType === UNSET) {
      this.#defaultType = this.isTypeParameter()
        ? this.#host.checker.getDefaultFromTypeParameter(this)
        : undefined;
    }
    return this.#defaultType;
  }

  getBaseTypes(): TypeView[] | undefined {
    this.#host.ensure();
    if (this.#baseTypes === UNSET) {
      this.#baseTypes = this.isClassOrInterface()
        ? Object.freeze(this.#host.checker.getBaseTypes(this))
        : undefined;
    }
    return this.#baseTypes?.slice();
  }

  getStringIndexType(): TypeView | undefined {
    this.#host.ensure();
    if (this.#stringIndexType === UNSET) {
      this.#stringIndexType = this.#host.checker.getIndexTypeOfType(this, 0);
    }
    return this.#stringIndexType;
  }

  getNumberIndexType(): TypeView | undefined {
    this.#host.ensure();
    if (this.#numberIndexType === UNSET) {
      this.#numberIndexType = this.#host.checker.getIndexTypeOfType(this, 1);
    }
    return this.#numberIndexType;
  }
}

export function createTypeView(host: Readonly<ViewHost>, id: number): TypeView {
  return new TypeViewImpl(host, id);
}

function freezeDisplayParts(
  parts: readonly ts.SymbolDisplayPart[],
): readonly ts.SymbolDisplayPart[] {
  for (const part of parts) Object.freeze(part);
  return Object.freeze(parts);
}

function freezeJsDocTags(
  tags: readonly ts.JSDocTagInfo[],
): readonly ts.JSDocTagInfo[] {
  for (const tag of tags) {
    if (tag.text) freezeDisplayParts(tag.text);
    Object.freeze(tag);
  }
  return Object.freeze(tags);
}

class SymbolLinksViewImpl {
  declare readonly checkFlags: number;
  declare readonly type: TypeView | undefined;

  readonly #host: Readonly<ViewHost>;
  readonly #id: number;
  readonly #checkFlags: number;

  static readonly #OWN_DESCRIPTORS: PropertyDescriptorMap = {
    checkFlags: configurableGetterDescriptor<SymbolLinksViewImpl>(function () {
      this.#host.ensure();
      return this.#checkFlags;
    }),
    type: configurableGetterDescriptor<SymbolLinksViewImpl>(function () {
      return this.#host.withReplyRecords(() =>
        this.#host.type(
          this.#host.query({ op: 'typeOfSymbol', args: { id: this.#id } }),
        ),
      );
    }),
  };

  constructor(host: Readonly<ViewHost>, id: number, checkFlags: number) {
    this.#host = host;
    this.#id = id;
    this.#checkFlags = checkFlags;
    Object.defineProperties(this, SymbolLinksViewImpl.#OWN_DESCRIPTORS);
  }
}

export type KnownNameSource =
  { readonly knownName?: string } | (() => string | undefined);

class SymbolViewImpl implements SymbolView {
  readonly id: number;
  declare readonly name: string;
  declare readonly escapedName: string;
  declare readonly flags: number;
  declare readonly parent: SymbolView | undefined;
  declare readonly declarations: readonly object[] | undefined;
  declare readonly valueDeclaration: object | undefined;
  declare readonly exports: ReadonlyMap<string, SymbolView> | undefined;
  declare readonly members: ReadonlyMap<string, SymbolView> | undefined;
  declare readonly links: SymbolView['links'];

  readonly #host: Readonly<ViewHost>;
  readonly #knownName: KnownNameSource;

  #fact: Cached<SymbolFact> = UNSET;
  #name: Cached<string> = UNSET;
  #escapedName: Cached<string> = UNSET;
  #flags: Cached<number> = UNSET;
  #parent: Cached<SymbolView | undefined> = UNSET;
  #declarations: Cached<readonly object[] | undefined> = UNSET;
  #valueDeclaration: Cached<object | undefined> = UNSET;
  // Cache separately by `withChecker` so calls with/without checker never poison
  // each other, and freeze returned arrays so rules cannot mutate cached results.
  #docWithChecker: readonly ts.SymbolDisplayPart[] | undefined = undefined;
  #docWithoutChecker: readonly ts.SymbolDisplayPart[] | undefined = undefined;
  #tagsWithChecker: readonly ts.JSDocTagInfo[] | undefined = undefined;
  #tagsWithoutChecker: readonly ts.JSDocTagInfo[] | undefined = undefined;
  #links: SymbolView['links'] = undefined;

  static readonly #OWN_DESCRIPTORS: PropertyDescriptorMap = {
    name: configurableGetterDescriptor<SymbolViewImpl>(function () {
      return this.getName();
    }),
    escapedName: configurableGetterDescriptor<SymbolViewImpl>(function () {
      return this.getEscapedName();
    }),
    flags: configurableGetterDescriptor<SymbolViewImpl>(function () {
      return this.getFlags();
    }),
    parent: configurableGetterDescriptor<SymbolViewImpl>(function () {
      this.#host.ensure();
      if (this.#parent === UNSET) {
        this.#parent = this.#host.symbol(this.#getFact().parent);
      }
      return this.#parent;
    }),
    declarations: configurableGetterDescriptor<SymbolViewImpl>(function () {
      return this.getDeclarations();
    }),
    valueDeclaration: configurableGetterDescriptor<SymbolViewImpl>(function () {
      this.#host.ensure();
      if (this.#valueDeclaration === UNSET) {
        this.#valueDeclaration = this.#host.nodeRef(
          this.#getFact().valueDeclaration,
        );
      }
      return this.#valueDeclaration;
    }),
    exports: configurableGetterDescriptor<SymbolViewImpl>(function () {
      return this.#readTable('symbolExports');
    }),
    members: configurableGetterDescriptor<SymbolViewImpl>(function () {
      return this.#readTable('symbolMembers');
    }),
    links: configurableGetterDescriptor<SymbolViewImpl>(function () {
      this.#host.ensure();
      if (this.#links) return this.#links;
      const checkFlags = this.#getFact().checkFlags;
      if (checkFlags === undefined) return undefined;
      return (this.#links = new SymbolLinksViewImpl(
        this.#host,
        this.id,
        checkFlags,
      ));
    }),
  };

  constructor(
    host: Readonly<ViewHost>,
    id: number,
    knownName: KnownNameSource,
  ) {
    this.id = id;
    this.#host = host;
    this.#knownName = knownName;
    Object.defineProperties(this, SymbolViewImpl.#OWN_DESCRIPTORS);
  }

  #getFact(): SymbolFact {
    this.#host.ensure();
    if (this.#fact === UNSET) {
      this.#fact = this.#host.symbolFact(this.id);
    }
    return this.#fact;
  }

  #readTable(
    op: 'symbolMembers' | 'symbolExports',
  ): ReadonlyMap<string, SymbolView> | undefined {
    const entries = this.#host.query({ op, args: { id: this.id } });
    if (!entries) return undefined;
    const map = new Map<string, SymbolView>();
    for (const entry of entries) {
      const sym = this.#host.symbol(entry.id);
      if (sym) map.set(entry.name, sym);
    }
    return map;
  }

  #checkWithChecker(checker: CheckerView | null | undefined): boolean {
    this.#host.ensure();
    if (checker != null && checker !== this.#host.checker) {
      throw new Error('foreign type service checker');
    }
    return checker != null;
  }

  getName(): string {
    this.#host.ensure();
    if (this.#name === UNSET) {
      const known =
        typeof this.#knownName === 'function'
          ? this.#knownName()
          : this.#knownName.knownName;
      this.#name = known ?? this.#getFact().name;
    }
    return this.#name;
  }

  getEscapedName(): string {
    this.#host.ensure();
    if (this.#escapedName === UNSET) {
      this.#escapedName = this.#getFact().escapedName;
    }
    return this.#escapedName;
  }

  getFlags(): number {
    this.#host.ensure();
    if (this.#flags === UNSET) {
      this.#flags = this.#getFact().flags;
    }
    return this.#flags;
  }

  getDeclarations(): readonly object[] | undefined {
    this.#host.ensure();
    if (this.#declarations === UNSET) {
      const refs = this.#getFact().declarations;
      if (!refs) {
        this.#declarations = undefined;
      } else {
        const nodes: object[] = [];
        for (const ref of refs) {
          const node = this.#host.nodeRef(ref);
          if (node) nodes.push(node);
        }
        this.#declarations = Object.freeze(nodes);
      }
    }
    return this.#declarations;
  }

  getDocumentationComment(
    checker?: CheckerView,
  ): readonly ts.SymbolDisplayPart[] {
    const useChecker = this.#checkWithChecker(checker);
    if (useChecker) {
      return (this.#docWithChecker ??= freezeDisplayParts(
        this.#host.query({
          op: 'symbolDocumentation',
          args: { id: this.id, withChecker: true },
        }),
      ));
    }
    return (this.#docWithoutChecker ??= freezeDisplayParts(
      this.#host.query({
        op: 'symbolDocumentation',
        args: { id: this.id, withChecker: false },
      }),
    ));
  }

  getJsDocTags(checker?: CheckerView): readonly ts.JSDocTagInfo[] {
    const useChecker = this.#checkWithChecker(checker);
    if (useChecker) {
      return (this.#tagsWithChecker ??= freezeJsDocTags(
        this.#host.query({
          op: 'symbolJSDocTags',
          args: { id: this.id, withChecker: true },
        }),
      ));
    }
    return (this.#tagsWithoutChecker ??= freezeJsDocTags(
      this.#host.query({
        op: 'symbolJSDocTags',
        args: { id: this.id, withChecker: false },
      }),
    ));
  }
}

export function createSymbolView(
  host: Readonly<ViewHost>,
  id: number,
  knownName: KnownNameSource,
): SymbolView {
  return new SymbolViewImpl(host, id, knownName);
}

class SignatureViewImpl implements SignatureView {
  readonly id: number;
  declare readonly parameters: readonly SymbolView[];
  declare readonly declaration: object | undefined;
  declare readonly typeParameters: readonly TypeView[] | undefined;
  declare readonly thisParameter: SymbolView | undefined;
  declare readonly minArgumentCount: number;

  readonly #host: Readonly<ViewHost>;

  #fact: Cached<SignatureFact> = UNSET;
  #parameters: Cached<readonly SymbolView[]> = UNSET;
  #declaration: Cached<object | undefined> = UNSET;
  #typeParameters: Cached<readonly TypeView[] | undefined> = UNSET;
  #thisParameter: Cached<SymbolView | undefined> = UNSET;
  #minArgumentCount: Cached<number> = UNSET;
  #returnType: Cached<TypeView | undefined> = UNSET;
  #documentation: Cached<readonly ts.SymbolDisplayPart[]> = UNSET;
  #jsDocTags: Cached<readonly ts.JSDocTagInfo[]> = UNSET;

  static readonly #OWN_DESCRIPTORS: PropertyDescriptorMap = {
    parameters: configurableGetterDescriptor<SignatureViewImpl>(function () {
      return this.getParameters();
    }),
    declaration: configurableGetterDescriptor<SignatureViewImpl>(function () {
      return this.getDeclaration();
    }),
    typeParameters: configurableGetterDescriptor<SignatureViewImpl>(
      function () {
        return this.getTypeParameters();
      },
    ),
    thisParameter: configurableGetterDescriptor<SignatureViewImpl>(function () {
      this.#host.ensure();
      if (this.#thisParameter === UNSET) {
        this.#thisParameter = this.#host.symbol(this.#getFact().thisParameter);
      }
      return this.#thisParameter;
    }),
    minArgumentCount: configurableGetterDescriptor<SignatureViewImpl>(
      function () {
        this.#host.ensure();
        if (this.#minArgumentCount === UNSET) {
          this.#minArgumentCount = this.#getFact().minArgumentCount;
        }
        return this.#minArgumentCount;
      },
    ),
  };

  constructor(host: Readonly<ViewHost>, id: number) {
    this.id = id;
    this.#host = host;
    Object.defineProperties(this, SignatureViewImpl.#OWN_DESCRIPTORS);
  }

  #getFact(): SignatureFact {
    this.#host.ensure();
    if (this.#fact === UNSET) {
      this.#fact = this.#host.signatureFact(this.id);
    }
    return this.#fact;
  }

  getParameters(): readonly SymbolView[] {
    this.#host.ensure();
    if (this.#parameters === UNSET) {
      this.#parameters = Object.freeze(
        this.#host.symbolsFor(this.#getFact().parameters),
      );
    }
    return this.#parameters;
  }

  getTypeParameters(): readonly TypeView[] | undefined {
    this.#host.ensure();
    if (this.#typeParameters === UNSET) {
      const ids = this.#getFact().typeParameters;
      this.#typeParameters = ids
        ? Object.freeze(this.#host.typesFor(ids))
        : undefined;
    }
    return this.#typeParameters;
  }

  getTypeParameterAtPosition(position: number): TypeView | undefined {
    this.#host.ensure();
    if (
      typeof position !== 'number' ||
      !Number.isInteger(position) ||
      position < 0 ||
      position > 0x7fffffff
    ) {
      throw new TypeError('invalid parameter position');
    }
    return this.#host.withReplyRecords(() =>
      this.#host.type(
        this.#host.query({
          op: 'parameterType',
          args: { id: this.id, position },
        }),
      ),
    );
  }

  getDeclaration(): object | undefined {
    this.#host.ensure();
    if (this.#declaration === UNSET) {
      this.#declaration = this.#host.nodeRef(this.#getFact().declaration);
    }
    return this.#declaration;
  }

  getReturnType(): TypeView | undefined {
    this.#host.ensure();
    if (this.#returnType === UNSET) {
      this.#returnType = this.#host.withReplyRecords(() =>
        this.#host.type(
          this.#host.query({ op: 'returnType', args: { id: this.id } }),
        ),
      );
    }
    return this.#returnType;
  }

  getDocumentationComment(): readonly ts.SymbolDisplayPart[] {
    this.#host.ensure();
    if (this.#documentation === UNSET) {
      this.#documentation = freezeDisplayParts(
        this.#host.query({
          op: 'signatureDocumentation',
          args: { id: this.id },
        }),
      );
    }
    return this.#documentation;
  }

  getJsDocTags(): readonly ts.JSDocTagInfo[] {
    this.#host.ensure();
    if (this.#jsDocTags === UNSET) {
      this.#jsDocTags = freezeJsDocTags(
        this.#host.query({ op: 'signatureJSDocTags', args: { id: this.id } }),
      );
    }
    return this.#jsDocTags;
  }
}

export function createSignatureView(
  host: Readonly<ViewHost>,
  id: number,
): SignatureView {
  return new SignatureViewImpl(host, id);
}

export function createIndexInfoView(
  host: Readonly<ViewHost>,
  fact: IndexInfoFact,
): IndexInfoView {
  const keyType = host.type(fact.keyType);
  const valueType = host.type(fact.type);
  if (!keyType || !valueType) {
    throw new Error('incomplete index info type');
  }
  return Object.freeze({
    keyType,
    type: valueType,
    isReadonly: fact.isReadonly,
    declaration: host.nodeRef(fact.declaration),
  });
}

function diagnosticMessage(root: DiagnosticFact): ts.DiagnosticMessageChain {
  const rootNode: ts.DiagnosticMessageChain = {
    code: root.code,
    category: root.category,
    messageText: root.text,
    next: undefined,
  };
  const stack: {
    readonly fact: DiagnosticFact;
    readonly node: ts.DiagnosticMessageChain;
  }[] = [{ fact: root, node: rootNode }];
  while (stack.length > 0) {
    const entry = stack.pop();
    if (!entry || entry.fact.chain.length === 0) continue;
    const next: ts.DiagnosticMessageChain[] = [];
    for (const child of entry.fact.chain) {
      const childNode: ts.DiagnosticMessageChain = {
        code: child.code,
        category: child.category,
        messageText: child.text,
        next: undefined,
      };
      next.push(childNode);
      if (child.chain.length > 0) {
        stack.push({ fact: child, node: childNode });
      }
    }
    entry.node.next = next;
  }
  return rootNode;
}

export function createDiagnosticView(
  host: Readonly<ViewHost>,
  root: DiagnosticFact,
): DiagnosticView {
  type MutableDiagnosticView = {
    -readonly [K in keyof DiagnosticView]: DiagnosticView[K];
  };
  const makeView = (d: DiagnosticFact): MutableDiagnosticView => ({
    file: d.fileName
      ? host.diagnosticSourceView(d.fileName, d.filePath)
      : undefined,
    start: d.fileName ? d.start : undefined,
    length: d.fileName ? d.length : undefined,
    code: d.code,
    category: d.category,
    source: d.source,
    messageText: d.chain.length ? diagnosticMessage(d) : d.text,
    reportsDeprecated: d.reportsDeprecated,
    reportsUnnecessary: d.reportsUnnecessary,
    relatedInformation: undefined,
  });
  const rootView = makeView(root);
  const stack: {
    readonly fact: DiagnosticFact;
    readonly view: MutableDiagnosticView;
  }[] = [{ fact: root, view: rootView }];
  while (stack.length > 0) {
    const entry = stack.pop();
    if (!entry || entry.fact.related.length === 0) continue;
    const related: MutableDiagnosticView[] = [];
    for (const item of entry.fact.related) {
      const itemView = makeView(item);
      related.push(itemView);
      if (item.related.length > 0) {
        stack.push({ fact: item, view: itemView });
      }
    }
    entry.view.relatedInformation = related;
  }
  return rootView;
}
