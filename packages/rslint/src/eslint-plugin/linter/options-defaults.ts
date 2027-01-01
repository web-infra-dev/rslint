/* rslint-disable @typescript-eslint/no-unsafe-type-assertion */
/**
 * Compute a rule's runtime `context.options` from user options +
 * `rule.meta.defaultOptions`, matching ESLint v10's native semantics:
 *   0. normalize user options via `structuredClone` (`flat-config-schema.js`);
 *   1. deep-merge `meta.defaultOptions` under user options (`deepMergeArrays`);
 *   2. fill schema `properties[k].default`s as independent JSON values (ajv `useDefaults`).
 */

import { types } from 'node:util';

type ObjRec = Record<PropertyKey, unknown>;
type ObjPairMap = Map<object, Map<object, ObjRec>>;

const MAX_PLAIN_JSON_DEPTH = 32;
const NOT_PLAIN_JSON = Symbol('NOT_PLAIN_JSON');

// ── Cached prototype intrinsics (immune to shadowed own properties) ──
function intrinsic<T>(proto: object, key: string, kind: 'get' | 'value'): T {
  const desc = Object.getOwnPropertyDescriptor(proto, key);
  const fn: unknown = desc ? Reflect.get(desc, kind) : undefined;
  if (typeof fn !== 'function')
    throw new TypeError(`Missing intrinsic: ${key}`);
  return fn as T;
}

const propEnum = intrinsic<(this: object, k: PropertyKey) => boolean>(
  Object.prototype,
  'propertyIsEnumerable',
  'value',
);
const mapEntries = intrinsic<
  (this: Map<unknown, unknown>) => IterableIterator<[unknown, unknown]>
>(Map.prototype, 'entries', 'value');
const setValues = intrinsic<(this: Set<unknown>) => IterableIterator<unknown>>(
  Set.prototype,
  'values',
  'value',
);
const dvBuf = intrinsic<(this: DataView) => ArrayBufferLike>(
  DataView.prototype,
  'buffer',
  'get',
);
const dvLen = intrinsic<(this: DataView) => number>(
  DataView.prototype,
  'byteLength',
  'get',
);
const abDetachedDesc = Object.getOwnPropertyDescriptor(
  ArrayBuffer.prototype,
  'detached',
);
const abDetached = (
  abDetachedDesc ? Reflect.get(abDetachedDesc, 'get') : undefined
) as ((this: ArrayBuffer) => boolean) | undefined;
const taProto = Object.getPrototypeOf(Uint8Array.prototype) as object;
const taBuf = intrinsic<(this: ArrayBufferView) => ArrayBufferLike>(
  taProto,
  'buffer',
  'get',
);
const taLen = intrinsic<(this: ArrayBufferView) => number>(
  taProto,
  'length',
  'get',
);
const taCopyWithin = intrinsic<
  (
    this: ArrayBufferView,
    target: number,
    start: number,
    end: number,
  ) => ArrayBufferView
>(taProto, 'copyWithin', 'value');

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

const defineOwnData = (target: object, key: PropertyKey, value: unknown) =>
  Object.defineProperty(target, key, {
    value,
    writable: true,
    enumerable: true,
    configurable: true,
  });

const setOwnData = (target: ObjRec, key: PropertyKey, value: unknown): void => {
  if (key === '__proto__') defineOwnData(target, '__proto__', value);
  else target[key] = value;
};

function readOrdinaryData(obj: object, key: string | number): unknown {
  const d = Object.getOwnPropertyDescriptor(obj, key);
  return d && d.enumerable && d.writable && d.configurable && 'value' in d
    ? d.value
    : NOT_PLAIN_JSON;
}

function walkPlainJson(
  value: unknown,
  mode: 'validate' | 'try-clone' | 'clone',
  depth: number,
  seen?: Set<object>,
  strictJson = false,
  allowNullProto = false,
): unknown {
  if (value === null) return value;
  if (value === undefined) return strictJson ? NOT_PLAIN_JSON : value;
  const t = typeof value;
  if (t === 'string' || t === 'boolean') return value;
  if (t === 'number') {
    return strictJson && (!Number.isFinite(value) || Object.is(value, -0))
      ? NOT_PLAIN_JSON
      : value;
  }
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
      const next = walkPlainJson(
        item,
        mode,
        depth + 1,
        seen,
        strictJson,
        allowNullProto,
      );
      if (next === NOT_PLAIN_JSON) return NOT_PLAIN_JSON;
      if (copy) copy[i] = next;
    }
    return copy ?? value;
  }

  const proto: unknown = Object.getPrototypeOf(value);
  if (
    validate &&
    proto !== Object.prototype &&
    (!allowNullProto || strictJson || proto !== null)
  ) {
    return NOT_PLAIN_JSON;
  }
  const copy = clone
    ? ((proto === null ? Object.create(null) : {}) as ObjRec)
    : undefined;
  const rec = value as Record<string, unknown>;
  const names = validate
    ? Object.getOwnPropertyNames(value)
    : Object.keys(value);
  for (let i = 0; i < names.length; i++) {
    const k = names[i];
    const item = validate ? readOrdinaryData(value, k) : rec[k];
    if (item === NOT_PLAIN_JSON) return NOT_PLAIN_JSON;
    const next = walkPlainJson(
      item,
      mode,
      depth + 1,
      seen,
      strictJson,
      allowNullProto,
    );
    if (next === NOT_PLAIN_JSON) return NOT_PLAIN_JSON;
    if (copy) setOwnData(copy, k, next);
  }
  return copy ?? value;
}

/** True iff `value` is a strictly ordinary, mutable plain JSON tree. */
export function isPlainJson(value: unknown): boolean {
  const seen =
    value !== null && typeof value === 'object' ? new Set<object>() : undefined;
  return walkPlainJson(value, 'validate', 0, seen) !== NOT_PLAIN_JSON;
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

// ── Primitive 2: User option normalization (ESLint `structuredClone`) ──

function cloneUserOptions(
  userOptions: readonly unknown[],
  plainUserOptions: boolean,
  sharedJsonOptions: boolean,
): unknown[] {
  const len = userOptions.length;
  if (plainUserOptions) {
    const out = new Array<unknown>(len);
    for (let i = 0; i < len; i++) out[i] = clonePlainJson(userOptions[i]);
    return out;
  }
  const fast = walkPlainJson(userOptions, 'try-clone', 0, new Set());
  if (fast !== NOT_PLAIN_JSON) return fast as unknown[];
  const dense = new Array<unknown>(len);
  for (let i = 0; i < len; i++) dense[i] = userOptions[i];
  try {
    return structuredClone(dense);
  } catch {
    if (sharedJsonOptions) {
      return JSON.parse(JSON.stringify(dense)) as unknown[];
    }
    const out = new Array<unknown>(len);
    for (let i = 0; i < len; i++) {
      const v = dense[i];
      if (v !== null && typeof v === 'object') {
        try {
          out[i] = structuredClone(v);
        } catch {
          out[i] = v;
        }
      } else out[i] = v;
    }
    return out;
  }
}

// ── Primitive 3: Schema property default materialization (Ajv JSON) ──

type CachedSchemaDefault =
  | { readonly kind: 'none' }
  | { readonly kind: 'value'; readonly value: unknown }
  | { readonly kind: 'plain'; readonly snapshot: object }
  | { readonly kind: 'json'; readonly json: string | undefined }
  | { readonly kind: 'structured'; readonly snapshot: object };

const schemaDefaultCache = new WeakMap<RuleSchemaEntry, CachedSchemaDefault>();
const NO_SCHEMA_DEFAULT: CachedSchemaDefault = { kind: 'none' };

function getCachedSchemaDefault(
  propSchema: RuleSchemaEntry,
): CachedSchemaDefault {
  const hit = schemaDefaultCache.get(propSchema);
  if (hit !== undefined) return hit;

  const value = propSchema.default;
  let entry: CachedSchemaDefault;
  if (value === undefined) {
    entry = NO_SCHEMA_DEFAULT;
  } else if (
    value === null ||
    typeof value === 'string' ||
    typeof value === 'boolean'
  ) {
    entry = { kind: 'value', value };
  } else if (typeof value === 'number') {
    entry = {
      kind: 'value',
      value: !Number.isFinite(value) ? null : value === 0 ? 0 : value,
    };
  } else if (typeof value === 'function' || typeof value === 'symbol') {
    entry = { kind: 'value', value: undefined };
  } else if (typeof value !== 'object') {
    entry = { kind: 'value', value };
  } else {
    const fast = walkPlainJson(value, 'try-clone', 0, new Set(), true);
    if (fast !== NOT_PLAIN_JSON) {
      entry = { kind: 'plain', snapshot: fast as object };
    } else {
      try {
        entry = { kind: 'json', json: JSON.stringify(value) };
      } catch {
        try {
          entry = {
            kind: 'structured',
            snapshot: structuredClone<object>(value),
          };
        } catch {
          entry = { kind: 'value', value };
        }
      }
    }
  }
  schemaDefaultCache.set(propSchema, entry);
  return entry;
}

function materializeSchemaDefault(entry: CachedSchemaDefault): unknown {
  switch (entry.kind) {
    case 'plain':
      return clonePlainJson(entry.snapshot);
    case 'json':
      return entry.json === undefined
        ? undefined
        : (JSON.parse(entry.json) as unknown);
    case 'structured':
      return structuredClone(entry.snapshot);
    case 'value':
      return entry.value;
    default:
      return undefined;
  }
}

// ── Primitive 4: Plugin `meta.defaultOptions` native-first isolation ──

interface SlotInspection {
  cloneable: boolean;
  hasSideEffect: boolean;
  readonly nodes: Set<object>;
}

/**
 * Inspect one default slot without invoking getters or Proxy traps: reports
 * whether `structuredClone` clones it losslessly, whether any reachable object
 * has an accessor/Proxy that could mutate sibling defaults during merge, and
 * the full set of reachable objects (used for connected-component tainting).
 */
function inspectDefaultSlot(root: unknown): SlotInspection {
  const nodes = new Set<object>();
  if (root === null || typeof root !== 'object') {
    return {
      cloneable: typeof root !== 'function' && typeof root !== 'symbol',
      hasSideEffect: false,
      nodes,
    };
  }

  let cloneable = true;
  let hasSideEffect = false;
  const stack: object[] = [root];
  const enqueue = (v: unknown, checkPrimitive: boolean): void => {
    if (v !== null && typeof v === 'object') {
      if (!nodes.has(v)) stack.push(v);
    } else if (
      checkPrimitive &&
      (typeof v === 'function' || typeof v === 'symbol')
    ) {
      cloneable = false;
    }
  };

  while (stack.length > 0) {
    const n = stack.pop()!;
    if (nodes.has(n)) continue;
    nodes.add(n);
    if (types.isProxy(n)) {
      cloneable = false;
      hasSideEffect = true;
      continue;
    }

    const proto: unknown = Object.getPrototypeOf(n);
    const symKeys = Object.getOwnPropertySymbols(n);
    const names = Object.getOwnPropertyNames(n);
    if (!Object.isExtensible(n) || symKeys.length !== 0) cloneable = false;

    for (let i = 0; i < symKeys.length; i++) {
      const d = Object.getOwnPropertyDescriptor(n, symKeys[i]);
      if (d === undefined) continue;
      if (!('value' in d)) hasSideEffect = true;
      else enqueue(d.value, false);
    }

    const isArr = Array.isArray(n);
    const isRe = !isArr && types.isRegExp(n);
    let nameStart = 0;

    if (isArr) {
      if (
        proto !== Array.prototype ||
        Object.getOwnPropertyDescriptor(n, 'length')?.writable === false
      ) {
        cloneable = false;
      }
    } else if (types.isMap(n)) {
      if (proto !== Map.prototype || names.length !== 0) cloneable = false;
      for (const e of mapEntries.call(n)) {
        enqueue(e[0], true);
        enqueue(e[1], true);
      }
    } else if (types.isSet(n)) {
      if (proto !== Set.prototype || names.length !== 0) cloneable = false;
      for (const v of setValues.call(n)) enqueue(v, true);
    } else if (types.isDate(n)) {
      if (proto !== Date.prototype || names.length !== 0) cloneable = false;
    } else if (types.isArrayBuffer(n)) {
      if (
        proto !== ArrayBuffer.prototype ||
        names.length !== 0 ||
        abDetached?.call(n)
      ) {
        cloneable = false;
      }
    } else if (isRe) {
      const li = Object.getOwnPropertyDescriptor(n, 'lastIndex');
      if (li && 'value' in li) enqueue(li.value, false);
      if (
        proto !== RegExp.prototype ||
        names.length !== 1 ||
        !li ||
        !('value' in li) ||
        !li.writable ||
        li.value !== 0
      ) {
        cloneable = false;
      }
    } else if (types.isDataView(n)) {
      if (proto !== DataView.prototype || names.length !== 0) cloneable = false;
      try {
        const b = dvBuf.call(n);
        enqueue(b, false);
        if (!types.isArrayBuffer(b)) cloneable = false;
        dvLen.call(n);
      } catch {
        cloneable = false;
      }
    } else if (types.isTypedArray(n)) {
      try {
        const b = taBuf.call(n);
        enqueue(b, false);
        if (!types.isArrayBuffer(b)) cloneable = false;
        taCopyWithin.call(n, 0, 0, 0);
        const len = taLen.call(n);
        nameStart = len;
        if (
          proto === null ||
          Object.getPrototypeOf(proto) !== taProto ||
          names.length !== len
        ) {
          cloneable = false;
        }
      } catch {
        cloneable = false;
      }
    } else if (proto !== Object.prototype) {
      cloneable = false;
    }

    for (let i = nameStart; i < names.length; i++) {
      const k = names[i];
      if ((isArr && k === 'length') || (isRe && k === 'lastIndex')) continue;
      const d = Object.getOwnPropertyDescriptor(n, k);
      if (d === undefined) continue;
      if (!('value' in d)) {
        cloneable = false;
        hasSideEffect = true;
        continue;
      }
      if (cloneable) {
        if (isArr) {
          const idx = Number(k);
          if (
            !Number.isInteger(idx) ||
            idx < 0 ||
            idx >= n.length ||
            String(idx) !== k
          ) {
            cloneable = false;
          }
        }
        if (!d.enumerable || !d.writable || !d.configurable) cloneable = false;
      }
      enqueue(d.value, true);
    }
  }
  return { cloneable, hasSideEffect, nodes };
}

type PreparedDefaults =
  | { readonly mode: 'eager'; readonly values: unknown[] }
  | {
      readonly mode: 'lazy';
      readonly defLen: number;
      readonly tainted: Set<object>;
    };

function intersectsTainted(
  nodes: ReadonlySet<object>,
  tainted: ReadonlySet<object>,
): boolean {
  if (tainted.size === 0) return false;
  for (const node of nodes) if (tainted.has(node)) return true;
  return false;
}

function cloneCleanDefaultSlots(
  arr: unknown[],
  infos: readonly SlotInspection[],
  tainted: Set<object>,
): void {
  const propagateTaint = (): void => {
    let changed = tainted.size > 0;
    while (changed) {
      changed = false;
      for (let i = 0; i < infos.length; i++) {
        const info = infos[i];
        if (!info.cloneable || !intersectsTainted(info.nodes, tainted)) {
          continue;
        }
        info.cloneable = false;
        for (const node of info.nodes) tainted.add(node);
        changed = true;
      }
    }
  };

  const collectClean = (): { indices: number[]; values: unknown[] } => {
    const indices: number[] = [];
    const values: unknown[] = [];
    for (let i = 0; i < infos.length; i++) {
      if (infos[i].cloneable && infos[i].nodes.size > 0) {
        indices.push(i);
        values.push(arr[i]);
      }
    }
    return { indices, values };
  };

  propagateTaint();
  let { indices, values } = collectClean();
  if (indices.length === 0) return;

  try {
    const cloned = structuredClone(values);
    for (let j = 0; j < indices.length; j++) arr[indices[j]] = cloned[j];
    return;
  } catch {
    // Probe each clean slot (e.g. 5,000-level stack overflow), taint any slot
    // that cannot be cloned, and re-propagate so slots sharing references stay aligned.
    for (let j = 0; j < indices.length; j++) {
      const idx = indices[j];
      try {
        structuredClone(arr[idx]);
      } catch {
        infos[idx].cloneable = false;
        for (const node of infos[idx].nodes) tainted.add(node);
      }
    }
  }

  propagateTaint();
  ({ indices, values } = collectClean());
  if (indices.length === 0) return;
  try {
    const cloned = structuredClone(values);
    for (let j = 0; j < indices.length; j++) arr[indices[j]] = cloned[j];
  } catch {
    // Combined clone still exceeded stack; keep surviving slots aligned by reference.
  }
}

function prepareDefaultOptions(
  defaultOptions: readonly unknown[],
): PreparedDefaults {
  const fast = walkPlainJson(
    defaultOptions,
    'try-clone',
    0,
    new Set(),
    false,
    true,
  );
  if (fast !== NOT_PLAIN_JSON) {
    return { mode: 'eager', values: fast as unknown[] };
  }
  const len = defaultOptions.length;
  if (types.isProxy(defaultOptions)) {
    return { mode: 'lazy', defLen: len, tainted: new Set() };
  }
  const arr = new Array<unknown>(len);
  for (let i = 0; i < len; i++) {
    const d = Object.getOwnPropertyDescriptor(defaultOptions, i);
    if (d === undefined) {
      if (i in defaultOptions) {
        return { mode: 'lazy', defLen: len, tainted: new Set() };
      }
      arr[i] = undefined;
      continue;
    }
    if (!('value' in d)) {
      return { mode: 'lazy', defLen: len, tainted: new Set() };
    }
    arr[i] = d.value;
  }

  const infos = new Array<SlotInspection>(len);
  const tainted = new Set<object>();
  let hasSideEffect = false;
  for (let i = 0; i < len; i++) {
    const info = inspectDefaultSlot(arr[i]);
    if (info.hasSideEffect) hasSideEffect = true;
    infos[i] = info;
    if (!info.cloneable) for (const node of info.nodes) tainted.add(node);
  }

  if (hasSideEffect) return { mode: 'lazy', defLen: len, tainted };
  cloneCleanDefaultSlots(arr, infos, tainted);
  return { mode: 'eager', values: arr };
}

// ── Primitive 5: ESLint v10 `deepMergeArrays` + Ajv schema defaults ──

const isObj = (v: unknown): v is ObjRec =>
  typeof v === 'object' && v !== null && !Array.isArray(v);
const isPlainObj = (v: unknown): v is ObjRec => {
  if (!isObj(v) || types.isProxy(v)) return false;
  const p: unknown = Object.getPrototypeOf(v);
  return p === Object.prototype || p === null;
};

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

  const ua =
    userLen > 0
      ? cloneUserOptions(userOptions!, plainUserOptions, sharedJsonOptions)
      : [];

  if (hasDefaults) {
    const prep = prepareDefaultOptions(defaultOptions);
    const defLen = prep.mode === 'eager' ? prep.values.length : prep.defLen;
    if (defLen > ua.length) ua.length = defLen;
    let pairSeen: ObjPairMap | undefined;
    const applySlot = (i: number, d: unknown): void => {
      const u = i < userLen ? ua[i] : undefined;
      if (u === undefined) ua[i] = d;
      else if (isObj(u) && isObj(d)) {
        ua[i] = mergeDefault(u, d, (pairSeen ??= new Map()));
      }
    };

    if (prep.mode === 'eager') {
      for (let i = 0; i < defLen; i++) applySlot(i, prep.values[i]);
    } else {
      const deferredIdx: number[] = [];
      const deferredVals: unknown[] = [];
      const deferredInfos: SlotInspection[] = [];
      for (let i = 0; i < defLen; i++) {
        const d = defaultOptions[i];
        const info = inspectDefaultSlot(d);
        if (
          info.hasSideEffect ||
          (i < userLen && isObj(ua[i]) && types.isProxy(ua[i]))
        ) {
          applySlot(i, d);
          for (const node of info.nodes) prep.tainted.add(node);
          if (ua[i] !== d && ua[i] !== null && typeof ua[i] === 'object') {
            for (const node of inspectDefaultSlot(ua[i]).nodes) {
              prep.tainted.add(node);
            }
          }
        } else {
          deferredIdx.push(i);
          deferredVals.push(d);
          deferredInfos.push(info);
          if (!info.cloneable) {
            for (const node of info.nodes) prep.tainted.add(node);
          }
        }
      }
      if (deferredVals.length > 0) {
        cloneCleanDefaultSlots(deferredVals, deferredInfos, prep.tainted);
        for (let j = 0; j < deferredIdx.length; j++) {
          applySlot(deferredIdx[j], deferredVals[j]);
        }
      }
    }
  }

  if (schema != null) {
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
  pairSeen: ObjPairMap,
): unknown {
  if (userVal === undefined) return defVal;
  if (!isObj(userVal) || !isObj(defVal)) return userVal;

  let byDef = pairSeen.get(userVal);
  const existing = byDef?.get(defVal);
  if (existing !== undefined) return existing;

  const result: ObjRec = {};
  if (byDef === undefined) pairSeen.set(userVal, (byDef = new Map()));
  byDef.set(defVal, result);

  try {
    for (const k of Reflect.ownKeys(defVal)) {
      if (propEnum.call(defVal, k)) setOwnData(result, k, defVal[k]);
    }
    for (const k of Reflect.ownKeys(userVal)) {
      if (propEnum.call(userVal, k)) setOwnData(result, k, userVal[k]);
    }
    for (const k of Object.keys(userVal)) {
      if (propEnum.call(defVal, k)) {
        const d = defVal[k];
        const u = userVal[k];
        setOwnData(result, k, mergeDefault(u, d, pairSeen));
      }
    }
    return result;
  } finally {
    byDef.delete(defVal);
    if (byDef.size === 0) pairSeen.delete(userVal);
  }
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

function getInheritedDescriptor(
  obj: object,
  key: string,
): PropertyDescriptor | undefined {
  for (
    let p = Object.getPrototypeOf(obj) as object | null;
    p !== null;
    p = Object.getPrototypeOf(p) as object | null
  ) {
    const d = Object.getOwnPropertyDescriptor(p, key);
    if (d !== undefined) return d;
  }
  return undefined;
}

function fillSchemaPropertyDefaults(
  target: ObjRec,
  schemaEntry: RuleSchemaEntry,
  seen?: ObjPairMap,
): ObjRec {
  const props = schemaEntry.properties;
  if (props == null || typeof props !== 'object') return target;
  const hit = seen?.get(target)?.get(schemaEntry);
  if (hit !== undefined) return hit;

  const plain = isPlainObj(target);
  const isProxy = !plain && types.isProxy(target);
  let out = target;
  let cloned = false;
  let bySchema: Map<object, ObjRec> | undefined;

  const writeKey = (key: string, value: unknown, forceCow = false): boolean => {
    if (!plain) return Reflect.set(out, key, value);
    const d = Object.getOwnPropertyDescriptor(out, key);
    const blocked =
      d === undefined
        ? !Object.isExtensible(out)
        : 'value' in d
          ? !d.writable
          : d.set === undefined;
    if ((blocked || forceCow) && !cloned) {
      const copy = (
        Object.getPrototypeOf(out) === null ? Object.create(null) : {}
      ) as ObjRec;
      for (const k of Reflect.ownKeys(out)) {
        const kd = Object.getOwnPropertyDescriptor(out, k);
        if (kd !== undefined) {
          Object.defineProperty(copy, k, { ...kd, configurable: true });
        }
      }
      out = copy;
      cloned = true;
      bySchema?.set(schemaEntry, out);
    }
    if (blocked) defineOwnData(out, key, value);
    else setOwnData(out, key, value);
    return true;
  };

  // Pass 1: apply direct property defaults before recursing so frozen
  // self-cycles establish their CoW copy and sibling setters can update child
  // properties before nested defaults run.
  let nested: Array<[string, RuleSchemaEntry]> | undefined;
  for (const key of Object.keys(props)) {
    if (key === '__proto__') continue;
    const propSchema = props[key];
    if (propSchema == null || typeof propSchema !== 'object') continue;
    const cachedDef = getCachedSchemaDefault(propSchema);
    const hasDef = cachedDef.kind !== 'none';
    const hasNested =
      propSchema.properties != null &&
      typeof propSchema.properties === 'object';
    if (!hasDef && !hasNested) continue;

    if (hasDef) {
      const hasOwn = Object.hasOwn(out, key);
      const inhDesc = hasOwn ? undefined : getInheritedDescriptor(out, key);
      const hasProxyKey = isProxy && inhDesc === undefined && key in out;
      const cur =
        hasOwn || inhDesc !== undefined || hasProxyKey ? out[key] : undefined;
      if (cur === undefined) {
        writeKey(key, materializeSchemaDefault(cachedDef));
      }
    }
    if (hasNested) (nested ??= []).push([key, propSchema]);
  }

  if (seen !== undefined || nested !== undefined) {
    seen ??= new Map();
    bySchema = seen.get(target);
    if (bySchema === undefined) seen.set(target, (bySchema = new Map()));
    bySchema.set(schemaEntry, out);
  }

  // Pass 2: re-read each nested property fresh after all sibling setters ran.
  if (nested !== undefined) {
    for (let i = 0; i < nested.length; i++) {
      const [key, propSchema] = nested[i];
      if (!Object.hasOwn(out, key)) {
        const inhDesc = getInheritedDescriptor(out, key);
        if (
          inhDesc?.get === undefined &&
          !(isProxy && inhDesc === undefined && key in out)
        ) {
          continue;
        }
      }
      const cur = out[key];
      if (isObj(cur)) {
        const next = fillSchemaPropertyDefaults(cur, propSchema, seen);
        if (next !== cur) writeKey(key, next, true);
      }
    }
  }
  return out;
}
