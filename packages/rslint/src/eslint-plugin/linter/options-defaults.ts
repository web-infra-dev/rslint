/* rslint-disable @typescript-eslint/no-unsafe-type-assertion */
/**
 * Compute a rule's runtime `context.options` from user options +
 * `rule.meta.defaultOptions`, matching ESLint v10's two passes:
 *   1. deep-merge `meta.defaultOptions` under the user array (`deepMergeArrays`);
 *   2. fill schema `properties[k].default`s in place (ajv `useDefaults`).
 */

import { types } from 'node:util';

const MAX_PLAIN_JSON_DEPTH = 32;
const NOT_PLAIN_JSON = Symbol('NOT_PLAIN_JSON');

// ── Cached prototype intrinsics (immune to shadowed own properties) ──
type TypedArrayCtor = new (
  buffer: ArrayBuffer,
  byteOffset?: number,
  length?: number,
) => ArrayBufferView;
type ResizableAbCtor = new (
  n: number,
  o?: { maxByteLength?: number },
) => ArrayBuffer;

const propGetter = <T, R>(proto: object, key: string) =>
  Object.getOwnPropertyDescriptor(proto, key)?.get as
    ((this: T) => R) | undefined;

const propEnum = Object.prototype.propertyIsEnumerable;
const mapForEach = Map.prototype.forEach;
const mapSet = Map.prototype.set;
const setForEach = Set.prototype.forEach;
const setAdd = Set.prototype.add;
const dateGetTime = Date.prototype.getTime;
const reSource = propGetter<RegExp, string>(RegExp.prototype, 'source')!;
const RE_FLAGS = (
  [
    ['hasIndices', 'd'],
    ['global', 'g'],
    ['ignoreCase', 'i'],
    ['multiline', 'm'],
    ['dotAll', 's'],
    ['unicode', 'u'],
    ['unicodeSets', 'v'],
    ['sticky', 'y'],
  ] as const
).flatMap(([k, c]) => {
  const g = propGetter<RegExp, boolean>(RegExp.prototype, k);
  return g ? [[g, c] as const] : [];
});

const abProto = ArrayBuffer.prototype;
const abLen = propGetter<ArrayBuffer, number>(abProto, 'byteLength')!;
const abDetached = propGetter<ArrayBuffer, boolean>(abProto, 'detached');
const abResizable = propGetter<ArrayBuffer, boolean>(abProto, 'resizable');
const abMaxLen = propGetter<ArrayBuffer, number>(abProto, 'maxByteLength');
const abResize = (
  abProto as unknown as {
    resize?: (this: ArrayBuffer, newByteLength: number) => void;
  }
).resize;

const dvProto = DataView.prototype;
const dvBuf = propGetter<DataView, ArrayBufferLike>(dvProto, 'buffer')!;
const dvOff = propGetter<DataView, number>(dvProto, 'byteOffset')!;
const dvLen = propGetter<DataView, number>(dvProto, 'byteLength')!;

const taProto = Object.getPrototypeOf(Uint8Array.prototype) as object;
const taBuf = propGetter<ArrayBufferView, ArrayBufferLike>(taProto, 'buffer')!;
const taOff = propGetter<ArrayBufferView, number>(taProto, 'byteOffset')!;
const taByteLen = propGetter<ArrayBufferView, number>(taProto, 'byteLength')!;
const taLen = propGetter<ArrayBufferView, number>(taProto, 'length')!;
const taCopyWithin = (taProto as Uint8Array).copyWithin;

const TA_CTORS = new Map<object, { Ctor: TypedArrayCtor; bpe: number }>();
for (const c of [
  Int8Array,
  Uint8Array,
  Uint8ClampedArray,
  Int16Array,
  Uint16Array,
  Int32Array,
  Uint32Array,
  Float32Array,
  Float64Array,
  BigInt64Array,
  BigUint64Array,
  (globalThis as Record<string, unknown>).Float16Array,
]) {
  if (typeof c === 'function') {
    const tc = c as TypedArrayCtor & {
      prototype: object;
      BYTES_PER_ELEMENT: number;
    };
    TA_CTORS.set(tc.prototype, { Ctor: tc, bpe: tc.BYTES_PER_ELEMENT });
  }
}

export type RuleSchema =
  readonly RuleSchemaEntry[] | RuleSchemaEntry | undefined | null;

export interface RuleSchemaEntry {
  type?: string;
  default?: unknown;
  properties?: Record<string, RuleSchemaEntry>;
  items?: RuleSchemaEntry | readonly RuleSchemaEntry[];
  [key: string]: unknown;
}

// ── Primitive 1: Fast mutable plain-JSON validator / cloner ──

type PlainJsonWalkMode = 'validate' | 'try-clone' | 'clone';

const defineOwnData = (target: object, key: PropertyKey, value: unknown) =>
  Object.defineProperty(target, key, {
    value,
    writable: true,
    enumerable: true,
    configurable: true,
  });

const setOwnDataProperty = (
  target: Record<PropertyKey, unknown>,
  key: PropertyKey,
  value: unknown,
): void => {
  if (key === '__proto__') defineOwnData(target, '__proto__', value);
  else target[key] = value;
};

function readOrdinaryData(obj: object, key: string | number): unknown {
  const d = Object.getOwnPropertyDescriptor(obj, key);
  return d !== undefined &&
    d.enumerable &&
    d.writable &&
    d.configurable &&
    'value' in d
    ? d.value
    : NOT_PLAIN_JSON;
}

function walkPlainJson(
  value: unknown,
  mode: PlainJsonWalkMode,
  depth: number,
  seen?: Set<object>,
): unknown {
  if (value === null || value === undefined) return value;
  const t = typeof value;
  if (t === 'string' || t === 'number' || t === 'boolean') return value;
  if (t !== 'object') return mode === 'clone' ? value : NOT_PLAIN_JSON;

  const validate = mode !== 'clone';
  const clone = mode !== 'validate';
  if (validate) {
    if (
      depth > MAX_PLAIN_JSON_DEPTH ||
      seen!.has(value) ||
      types.isProxy(value) ||
      !Object.isExtensible(value) ||
      Object.getOwnPropertySymbols(value).length !== 0
    ) {
      return NOT_PLAIN_JSON;
    }
    seen!.add(value);
  }

  if (Array.isArray(value)) {
    const len = value.length;
    if (
      validate &&
      (Object.getPrototypeOf(value) !== Array.prototype ||
        Object.getOwnPropertyNames(value).length !== len + 1 ||
        Object.getOwnPropertyDescriptor(value, 'length')?.writable === false)
    ) {
      return NOT_PLAIN_JSON;
    }
    const copy = clone ? new Array<unknown>(len) : undefined;
    for (let i = 0; i < len; i++) {
      const item = validate ? readOrdinaryData(value, i) : value[i];
      if (item === NOT_PLAIN_JSON) return NOT_PLAIN_JSON;
      const next = walkPlainJson(item, mode, depth + 1, seen);
      if (next === NOT_PLAIN_JSON) return NOT_PLAIN_JSON;
      if (copy !== undefined) copy[i] = next;
    }
    return copy ?? value;
  }

  const proto: unknown = Object.getPrototypeOf(value);
  if (validate && proto !== Object.prototype && proto !== null) {
    return NOT_PLAIN_JSON;
  }
  const copy = clone
    ? ((proto === null ? Object.create(null) : {}) as Record<string, unknown>)
    : undefined;
  const rec = value as Record<string, unknown>;
  const names = validate
    ? Object.getOwnPropertyNames(value)
    : Object.keys(value);
  for (let i = 0; i < names.length; i++) {
    const k = names[i];
    const item = validate ? readOrdinaryData(value, k) : rec[k];
    if (item === NOT_PLAIN_JSON) return NOT_PLAIN_JSON;
    const next = walkPlainJson(item, mode, depth + 1, seen);
    if (next === NOT_PLAIN_JSON) return NOT_PLAIN_JSON;
    if (copy !== undefined) setOwnDataProperty(copy, k, next);
  }
  return copy ?? value;
}

/** True iff `value` is a strictly ordinary, mutable plain JSON tree. */
export function isPlainJson(value: unknown): boolean {
  return (
    walkPlainJson(
      value,
      'validate',
      0,
      value !== null && typeof value === 'object' ? new Set() : undefined,
    ) !== NOT_PLAIN_JSON
  );
}

/** Fast pure-JS deep clone for values verified by {@link isPlainJson}. */
export function clonePlainJson<T>(value: T): T {
  return walkPlainJson(value, 'clone', 0) as T;
}

/** Fast plain-JSON clone with `structuredClone` fallback for settings/options. */
export function clonePlainJsonOrStructured<T>(value: T): T {
  if (value === null || typeof value !== 'object') return value;
  const fast = walkPlainJson(value, 'try-clone', 0, new Set());
  return fast !== NOT_PLAIN_JSON ? (fast as T) : structuredClone(value);
}

// ── Primitive 2: Descriptor-faithful own-property cloner (deep + CoW) ──

interface CloneState {
  readonly seen: Map<object, unknown>;
  readonly preserveFrozen: boolean;
  frozenMemo?: Map<object, boolean>;
}

function cloneOwnProperties(
  src: object,
  dst: object,
  state?: CloneState,
  skipKey?: PropertyKey,
  startIndex = 0,
): void {
  const keys = Reflect.ownKeys(src);
  const forceWritable = state !== undefined && !state.preserveFrozen;
  for (let i = startIndex; i < keys.length; i++) {
    const key = keys[i];
    if (key === skipKey) continue;
    const d = Object.getOwnPropertyDescriptor(src, key);
    if (d === undefined) continue;
    const desc: PropertyDescriptor =
      state === undefined
        ? { ...d, configurable: true }
        : 'value' in d
          ? { ...d, value: cloneValue(d.value, state) }
          : { ...d };
    if (forceWritable) {
      if ('value' in desc) desc.writable = true;
      desc.configurable = true;
    }
    Object.defineProperty(dst, key, desc);
  }
}

// ── Primitive 3: Intrinsic-safe built-in cloning + memoized frozen check ──

const isObj = (v: unknown): v is Record<PropertyKey, unknown> =>
  typeof v === 'object' && v !== null && !Array.isArray(v);
const isPlainObjLike = (v: unknown): v is Record<PropertyKey, unknown> => {
  if (!isObj(v)) return false;
  const p: unknown = Object.getPrototypeOf(v);
  return p === Object.prototype || p === null;
};
const isPlainObj = (v: unknown): v is Record<PropertyKey, unknown> =>
  isPlainObjLike(v) && !types.isProxy(v);

function isDeeplyFrozenPlainData(
  root: object,
  memo: Map<object, boolean>,
): boolean {
  const hit = memo.get(root);
  if (hit !== undefined) return hit;

  const visited = new Set<object>();
  const parent = new Map<object, object>();
  const stack: object[] = [root];

  const fail = (node: object): false => {
    for (
      let cur: object | undefined = node;
      cur !== undefined;
      cur = parent.get(cur)
    ) {
      memo.set(cur, false);
    }
    return false;
  };

  while (stack.length > 0) {
    const n = stack.pop()!;
    if (visited.has(n)) continue;
    const prev = memo.get(n);
    if (prev === true) continue;
    if (prev === false) return fail(n);

    const p: unknown = Object.getPrototypeOf(n);
    const validShape = Array.isArray(n)
      ? p === Array.prototype
      : p === Object.prototype || p === null;
    if (!Object.isFrozen(n) || types.isProxy(n) || !validShape) {
      return fail(n);
    }

    visited.add(n);
    for (const k of Reflect.ownKeys(n)) {
      const d = Object.getOwnPropertyDescriptor(n, k);
      if (d === undefined || !('value' in d)) return fail(n);
      const v = d.value;
      if (v !== null && typeof v === 'object') {
        if (visited.has(v)) continue;
        const vPrev = memo.get(v);
        if (vPrev === true) continue;
        if (vPrev === false) return fail(n);
        if (!parent.has(v)) parent.set(v, n);
        stack.push(v);
      }
    }
  }

  for (const v of visited) memo.set(v, true);
  return true;
}

function cloneValue(value: unknown, state: CloneState): unknown {
  if (value === null || typeof value !== 'object') return value;
  const cached = state.seen.get(value);
  if (cached !== undefined) return cached;
  if (types.isProxy(value)) return value;
  if (
    state.preserveFrozen &&
    isDeeplyFrozenPlainData(value, (state.frozenMemo ??= new Map()))
  ) {
    state.seen.set(value, value);
    return value;
  }

  const proto: unknown = Object.getPrototypeOf(value);
  let copy: object;
  let skipKey: PropertyKey | undefined;

  if (Array.isArray(value)) {
    if (proto !== Array.prototype) return value;
    skipKey = 'length';
    state.seen.set(value, (copy = new Array<unknown>(value.length)));
  } else if (proto === Object.prototype || proto === null) {
    copy = (proto === null ? Object.create(null) : {}) as object;
    state.seen.set(value, copy);
  } else if (types.isMap(value) && proto === Map.prototype) {
    const m = new Map<unknown, unknown>();
    state.seen.set(value, (copy = m));
    mapForEach.call(value, (v, k) =>
      mapSet.call(m, cloneValue(k, state), cloneValue(v, state)),
    );
  } else if (types.isSet(value) && proto === Set.prototype) {
    const s = new Set<unknown>();
    state.seen.set(value, (copy = s));
    setForEach.call(value, (v) => setAdd.call(s, cloneValue(v, state)));
  } else if (types.isDate(value) && proto === Date.prototype) {
    state.seen.set(value, (copy = new Date(dateGetTime.call(value))));
  } else if (types.isRegExp(value) && proto === RegExp.prototype) {
    let flags = '';
    for (const [g, c] of RE_FLAGS) if (g.call(value)) flags += c;
    const re = new RegExp(reSource.call(value), flags);
    state.seen.set(value, (copy = re));
    skipKey = 'lastIndex';
    const li = Object.getOwnPropertyDescriptor(value, 'lastIndex');
    if (li !== undefined && 'value' in li) {
      Object.defineProperty(re, 'lastIndex', {
        value: cloneValue(li.value, state),
        writable: !state.preserveFrozen ? true : li.writable,
      });
    }
  } else if (types.isArrayBuffer(value) && proto === ArrayBuffer.prototype) {
    if (abDetached?.call(value)) {
      state.seen.set(value, value);
      return value;
    }
    const len = abLen.call(value);
    const ab = abResizable?.call(value)
      ? new (ArrayBuffer as unknown as ResizableAbCtor)(len, {
          maxByteLength: abMaxLen!.call(value),
        })
      : new ArrayBuffer(len);
    if (len > 0) new Uint8Array(ab).set(new Uint8Array(value));
    state.seen.set(value, (copy = ab));
  } else if (ArrayBuffer.isView(value)) {
    return cloneBinaryView(value, proto, state);
  } else {
    return value;
  }

  cloneOwnProperties(value, copy, state, skipKey);
  return copy;
}

function isLengthTrackingView(
  value: ArrayBufferView,
  isDv: boolean,
  off: number,
  bLen: number,
  unitBytes: number,
): boolean {
  if (abResize === undefined || abMaxLen === undefined) return false;
  try {
    const probe = structuredClone(value);
    const pb = (
      isDv ? dvBuf.call(probe as DataView) : taBuf.call(probe)
    ) as ArrayBuffer;
    if (abMaxLen.call(pb) >= off + bLen + unitBytes) {
      abResize.call(pb, off + bLen + unitBytes);
      return (
        (isDv ? dvLen.call(probe as DataView) : taByteLen.call(probe)) ===
        bLen + unitBytes
      );
    }
    if (bLen >= unitBytes) {
      abResize.call(pb, off + bLen - unitBytes);
      if (!isDv) taCopyWithin.call(probe, 0, 0, 0);
      return (
        (isDv ? dvLen.call(probe as DataView) : taByteLen.call(probe)) ===
        bLen - unitBytes
      );
    }
    return false;
  } catch {
    return false;
  }
}

function cloneBinaryView(
  value: ArrayBufferView,
  proto: unknown,
  state: CloneState,
): ArrayBufferView {
  const isDv = types.isDataView(value) && proto === dvProto;
  const isBuf = !isDv && proto === Buffer.prototype && Buffer.isBuffer(value);
  const ta =
    !isDv && !isBuf && types.isTypedArray(value)
      ? TA_CTORS.get(proto as object)
      : undefined;
  if (!isDv && !isBuf && ta === undefined) return value;

  try {
    const buf = isDv ? dvBuf.call(value as DataView) : taBuf.call(value);
    if (!types.isArrayBuffer(buf) || abDetached?.call(buf)) return value;
    const resizable = Boolean(abResizable?.call(buf));
    if (!isDv && resizable) taCopyWithin.call(value, 0, 0, 0);

    const off = isDv ? dvOff.call(value as DataView) : taOff.call(value);
    const bLen = isDv ? dvLen.call(value as DataView) : taByteLen.call(value);
    const len = isDv ? 0 : taLen.call(value);
    const clonedBuf = cloneValue(buf, state);
    if (!types.isArrayBuffer(clonedBuf) || clonedBuf === buf) return value;
    const existing = state.seen.get(value);
    if (existing !== undefined) return existing as ArrayBufferView;

    const unitBytes = isDv || isBuf ? 1 : ta!.bpe;
    const rem = resizable ? abLen.call(buf) - (off + bLen) : -1;
    const tracking =
      resizable &&
      rem >= 0 &&
      rem < unitBytes &&
      isLengthTrackingView(value, isDv, off, bLen, unitBytes);
    const copy: ArrayBufferView = isDv
      ? tracking
        ? new DataView(clonedBuf, off)
        : new DataView(clonedBuf, off, bLen)
      : isBuf
        ? tracking
          ? Buffer.from(clonedBuf, off)
          : Buffer.from(clonedBuf, off, bLen)
        : tracking
          ? new ta!.Ctor(clonedBuf, off)
          : new ta!.Ctor(clonedBuf, off, len);
    state.seen.set(value, copy);
    cloneOwnProperties(value, copy, state, undefined, len);
    return copy;
  } catch {
    return value;
  }
}

// ── Primitive 4: ESLint v10 2-pass orchestration ──

function cloneRoot(
  value: unknown,
  state: CloneState | undefined,
  preserveFrozen: boolean,
  jsonFallback = false,
): unknown {
  if (value === null || typeof value !== 'object') return value;
  if (state === undefined) {
    const fast = walkPlainJson(value, 'try-clone', 0, new Set());
    if (fast !== NOT_PLAIN_JSON) return fast;
  }
  try {
    return cloneValue(value, state ?? { seen: new Map(), preserveFrozen });
  } catch (err) {
    if (jsonFallback && err instanceof RangeError) {
      return JSON.parse(JSON.stringify(value)) as unknown;
    }
    throw err;
  }
}

export function applyOptionDefaults(
  userOptions: readonly unknown[] | undefined,
  schema: RuleSchema,
  defaultOptions?: readonly unknown[],
  sharedJsonOptions = false,
  plainUserOptions = false,
): unknown[] {
  const hasDefaults =
    Array.isArray(defaultOptions) && defaultOptions.length > 0;
  const userLen = userOptions ? userOptions.length : 0;
  if (userLen === 0 && !hasDefaults) return [];

  const ua = new Array<unknown>(
    hasDefaults ? Math.max(userLen, defaultOptions.length) : userLen,
  );
  let userObjCount = 0;
  for (let i = 0; i < userLen; i++) {
    const v = userOptions![i];
    ua[i] = v;
    if (v !== null && typeof v === 'object') userObjCount++;
  }
  let hasObjectSlot = userObjCount > 0;
  if (userObjCount > 0) {
    const userState: CloneState | undefined =
      !plainUserOptions && userObjCount > 1
        ? { seen: new Map(), preserveFrozen: !sharedJsonOptions }
        : undefined;
    for (let i = 0; i < userLen; i++) {
      const v = ua[i];
      if (v !== null && typeof v === 'object') {
        ua[i] = plainUserOptions
          ? clonePlainJson(v)
          : cloneRoot(v, userState, !sharedJsonOptions, sharedJsonOptions);
      }
    }
  }

  // Step 1: `rule.meta.defaultOptions` overlay (`deepMergeArrays`)
  if (hasDefaults) {
    let defState: CloneState | undefined;
    let pairSeen:
      Map<object, Map<object, Record<PropertyKey, unknown>>> | undefined;
    const getDef = (): CloneState =>
      (defState ??= { seen: new Map(), preserveFrozen: true });
    for (let i = 0; i < defaultOptions.length; i++) {
      const d = defaultOptions[i];
      const u = i < userLen ? ua[i] : undefined;
      if (u === undefined) {
        if (d !== null && typeof d === 'object') hasObjectSlot = true;
        ua[i] = cloneRoot(
          d,
          defaultOptions.length === 1 ? undefined : getDef(),
          true,
        );
      } else if (isPlainObjLike(u) && isObj(d)) {
        hasObjectSlot = true;
        ua[i] = mergeDefault(u, d, getDef(), (pairSeen ??= new Map()));
      }
    }
  }

  // Step 2: schema property-default fill (ajv `useDefaults: true`)
  if (hasObjectSlot && schema != null) {
    for (let i = 0; i < ua.length; i++) {
      const slot = ua[i];
      if (isObj(slot)) {
        const slotSchema = schemaForSlot(schema, i);
        if (slotSchema) ua[i] = fillSchemaPropertyDefaults(slot, slotSchema);
      }
    }
  }
  return ua;
}

function mergeDefault(
  userVal: unknown,
  defVal: unknown,
  defState: CloneState,
  pairSeen: Map<object, Map<object, Record<PropertyKey, unknown>>>,
): unknown {
  if (userVal === undefined) return cloneValue(defVal, defState);
  if (!isPlainObjLike(userVal) || !isObj(defVal)) return userVal;

  let byDef = pairSeen.get(userVal);
  const existing = byDef?.get(defVal);
  if (existing !== undefined) return existing;

  const result = (
    Object.getPrototypeOf(userVal) === null &&
    Object.getPrototypeOf(defVal) === null
      ? Object.create(null)
      : {}
  ) as Record<PropertyKey, unknown>;
  if (byDef === undefined) pairSeen.set(userVal, (byDef = new Map()));
  byDef.set(defVal, result);

  for (const k of Reflect.ownKeys(defVal)) {
    if (!propEnum.call(defVal, k)) continue;
    const val = propEnum.call(userVal, k)
      ? typeof k === 'string'
        ? mergeDefault(userVal[k], defVal[k], defState, pairSeen)
        : userVal[k]
      : cloneValue(defVal[k], defState);
    setOwnDataProperty(result, k, val);
  }
  for (const k of Reflect.ownKeys(userVal)) {
    if (propEnum.call(userVal, k) && !propEnum.call(defVal, k)) {
      setOwnDataProperty(result, k, userVal[k]);
    }
  }
  return result;
}

function schemaForSlot(
  schema: RuleSchema,
  i: number,
): RuleSchemaEntry | undefined {
  if (schema == null) return undefined;
  if (Array.isArray(schema)) return schema[i] as RuleSchemaEntry | undefined;
  const items = (schema as RuleSchemaEntry).items;
  if (items === undefined) return undefined;
  return (Array.isArray(items) ? items[i] : items) as
    RuleSchemaEntry | undefined;
}

function isWriteBlocked(
  obj: Record<PropertyKey, unknown>,
  key: string,
): boolean {
  const d = Object.getOwnPropertyDescriptor(obj, key);
  if (d === undefined) return !Object.isExtensible(obj);
  return 'value' in d ? !d.writable : d.set === undefined;
}

function fillSchemaPropertyDefaults(
  target: Record<PropertyKey, unknown>,
  schemaEntry: RuleSchemaEntry,
  seen?: Map<object, Map<object, Record<PropertyKey, unknown>>>,
): Record<PropertyKey, unknown> {
  const props = schemaEntry.properties;
  if (props == null || typeof props !== 'object') return target;

  const hit = seen?.get(target)?.get(schemaEntry);
  if (hit !== undefined) return hit;

  const plain = isPlainObj(target);
  let out = target;
  let cloned = false;
  let bySchema: Map<object, Record<PropertyKey, unknown>> | undefined;

  const writeKey = (key: string, value: unknown): boolean => {
    if (!plain) return Reflect.set(out, key, value);
    const blocked = isWriteBlocked(out, key);
    if (blocked && !cloned) {
      const copy = (
        Object.getPrototypeOf(out) === null ? Object.create(null) : {}
      ) as Record<PropertyKey, unknown>;
      cloneOwnProperties(out, copy);
      out = copy;
      cloned = true;
      bySchema?.set(schemaEntry, out);
    }
    if (blocked) defineOwnData(out, key, value);
    else setOwnDataProperty(out, key, value);
    return true;
  };

  let nested: Array<[string, RuleSchemaEntry, unknown, boolean]> | undefined;
  for (const key of Object.keys(props)) {
    if (key === '__proto__') continue;
    const propSchema = props[key];
    if (propSchema == null || typeof propSchema !== 'object') continue;
    const hasDef = propSchema.default !== undefined;
    const hasNested =
      propSchema.properties != null &&
      typeof propSchema.properties === 'object';
    if (!hasDef && !hasNested) continue;

    if (hasDef) {
      const hasOwn = Object.hasOwn(out, key);
      let cur = hasOwn ? out[key] : undefined;
      let present = hasOwn;
      if (hasOwn ? cur === undefined : !(key in out)) {
        const val = cloneRoot(propSchema.default, undefined, false);
        if (writeKey(key, val)) {
          cur = val;
          present = true;
        }
      }
      if (hasNested && present && isObj(cur)) {
        (nested ??= []).push([key, propSchema, cur, true]);
      }
    } else {
      (nested ??= []).push([key, propSchema, undefined, false]);
    }
  }

  if (seen !== undefined || nested !== undefined) {
    seen ??= new Map();
    bySchema = seen.get(target);
    if (bySchema === undefined) seen.set(target, (bySchema = new Map()));
    bySchema.set(schemaEntry, out);
  }

  if (nested !== undefined) {
    for (let i = 0; i < nested.length; i++) {
      const [key, propSchema, stashed, hasStashed] = nested[i];
      if (!hasStashed && !Object.hasOwn(out, key)) continue;
      const cur = hasStashed ? stashed : out[key];
      if (isObj(cur)) {
        const next = fillSchemaPropertyDefaults(cur, propSchema, seen);
        if (next !== cur) writeKey(key, next);
      }
    }
  }
  return out;
}
