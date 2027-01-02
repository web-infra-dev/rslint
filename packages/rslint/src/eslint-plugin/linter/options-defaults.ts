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

export type RuleSchema =
  readonly RuleSchemaEntry[] | RuleSchemaEntry | undefined | null;

export type RuleSchemaSource = RuleSchema | (() => RuleSchema);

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

function cloneNonPlainUserOptions(
  userOptions: readonly unknown[],
  sharedJsonOptions: boolean,
): unknown[] {
  const len = userOptions.length;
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

// ── Primitive 3: Schema property default compilation & materialization (Ajv JSON) ──

type CachedSchemaDefault =
  | { readonly kind: 'none' }
  | { readonly kind: 'value'; readonly value: unknown }
  | { readonly kind: 'plain'; readonly snapshot: object }
  | { readonly kind: 'json'; readonly json: string | undefined }
  | { readonly kind: 'structured'; readonly snapshot: object };

interface CompiledSchemaProp {
  readonly key: string;
  readonly def: CachedSchemaDefault;
  readonly nested?: CompiledSchemaNode;
}

interface CompiledSchemaNode {
  readonly entries: readonly CompiledSchemaProp[];
}

type CompiledRuleSchema =
  | { readonly kind: 'none' }
  | {
      readonly kind: 'tuple';
      readonly slots: readonly (CompiledSchemaNode | undefined)[];
    }
  | { readonly kind: 'single'; readonly item: CompiledSchemaNode | undefined };

const ruleSchemaCache = new WeakMap<object, CompiledRuleSchema>();
const NO_SCHEMA_DEFAULT: CachedSchemaDefault = { kind: 'none' };
const EMPTY_COMPILED_SCHEMA: CompiledRuleSchema = { kind: 'none' };

function compileSchemaDefault(
  propSchema: RuleSchemaEntry,
): CachedSchemaDefault {
  const value = propSchema.default;
  if (value === undefined) return NO_SCHEMA_DEFAULT;
  if (
    value === null ||
    typeof value === 'string' ||
    typeof value === 'boolean'
  ) {
    return { kind: 'value', value };
  }
  if (typeof value === 'number') {
    return {
      kind: 'value',
      value: !Number.isFinite(value) ? null : value === 0 ? 0 : value,
    };
  }
  if (typeof value === 'function' || typeof value === 'symbol') {
    return { kind: 'value', value: undefined };
  }
  if (typeof value !== 'object') return { kind: 'value', value };
  const fast = walkPlainJson(value, 'try-clone', 0, new Set(), true);
  if (fast !== NOT_PLAIN_JSON) {
    return { kind: 'plain', snapshot: fast as object };
  }
  try {
    return { kind: 'json', json: JSON.stringify(value) };
  } catch {
    try {
      return {
        kind: 'structured',
        snapshot: structuredClone<object>(value),
      };
    } catch {
      return { kind: 'value', value };
    }
  }
}

function compileSchemaNode(
  entry: RuleSchemaEntry,
  visited: Map<RuleSchemaEntry, CompiledSchemaNode | null>,
): CompiledSchemaNode | undefined {
  const existing = visited.get(entry);
  if (existing !== undefined) return existing ?? undefined;
  const props = entry.properties;
  if (props == null || typeof props !== 'object') {
    visited.set(entry, null);
    return undefined;
  }

  const entries: CompiledSchemaProp[] = [];
  const node: CompiledSchemaNode = { entries };
  visited.set(entry, node);

  for (const key of Object.keys(props)) {
    if (key === '__proto__') continue;
    const propSchema = props[key];
    if (propSchema == null || typeof propSchema !== 'object') continue;
    const def = compileSchemaDefault(propSchema);
    const nested = compileSchemaNode(propSchema, visited);
    if (def.kind !== 'none' || nested !== undefined) {
      entries.push(nested !== undefined ? { key, def, nested } : { key, def });
    }
  }
  if (entries.length === 0) {
    visited.set(entry, null);
    return undefined;
  }
  return node;
}

function compileSchemaTuple(
  items: readonly RuleSchemaEntry[],
  visited: Map<RuleSchemaEntry, CompiledSchemaNode | null>,
): CompiledRuleSchema {
  const slots = new Array<CompiledSchemaNode | undefined>(items.length);
  let any = false;
  for (let i = 0; i < items.length; i++) {
    const entry = items[i] as RuleSchemaEntry | undefined;
    if (entry != null && typeof entry === 'object') {
      const node = compileSchemaNode(entry, visited);
      if (node !== undefined) {
        slots[i] = node;
        any = true;
      }
    }
  }
  return any ? { kind: 'tuple', slots } : EMPTY_COMPILED_SCHEMA;
}

/**
 * Compile a rule's schema into an immutable default-fill snapshot once per rule
 * (matching ESLint's cached Ajv validator without retaining live schema objects).
 */
function getOrCompileRuleSchema(
  owner: object,
  schema: readonly RuleSchemaEntry[] | RuleSchemaEntry,
): CompiledRuleSchema {
  const cached = ruleSchemaCache.get(owner);
  if (cached !== undefined) return cached;

  const visited = new Map<RuleSchemaEntry, CompiledSchemaNode | null>();
  let compiled: CompiledRuleSchema;
  if (Array.isArray(schema)) {
    compiled = compileSchemaTuple(schema, visited);
  } else {
    const items = (schema as RuleSchemaEntry).items;
    if (Array.isArray(items)) {
      compiled = compileSchemaTuple(items, visited);
    } else if (items != null && typeof items === 'object') {
      const item = compileSchemaNode(items as RuleSchemaEntry, visited);
      compiled =
        item !== undefined ? { kind: 'single', item } : EMPTY_COMPILED_SCHEMA;
    } else {
      compiled = EMPTY_COMPILED_SCHEMA;
    }
  }
  ruleSchemaCache.set(owner, compiled);
  return compiled;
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
      hasSideEffect: typeof root === 'function',
      nodes,
    };
  }

  let cloneable = true;
  let hasOpaque = false;
  const stack: object[] = [root];
  const enqueue = (v: unknown, checkPrimitive: boolean): void => {
    if (v !== null && typeof v === 'object') {
      if (!nodes.has(v)) stack.push(v);
    } else if (typeof v === 'function') {
      cloneable = false;
      hasOpaque = true;
    } else if (checkPrimitive && typeof v === 'symbol') {
      cloneable = false;
    }
  };

  while (stack.length > 0) {
    const n = stack.pop()!;
    if (nodes.has(n)) continue;
    nodes.add(n);
    if (
      types.isProxy(n) ||
      types.isWeakMap(n) ||
      types.isWeakSet(n) ||
      types.isPromise(n)
    ) {
      return { cloneable: false, hasSideEffect: true, nodes };
    }

    const proto: unknown = Object.getPrototypeOf(n);
    const symKeys = Object.getOwnPropertySymbols(n);
    const names = Object.getOwnPropertyNames(n);
    if (!Object.isExtensible(n) || symKeys.length !== 0) cloneable = false;

    for (let i = 0; i < symKeys.length; i++) {
      const d = Object.getOwnPropertyDescriptor(n, symKeys[i]);
      if (d === undefined) continue;
      if (!('value' in d)) {
        return { cloneable: false, hasSideEffect: true, nodes };
      }
      enqueue(d.value, false);
      if (hasOpaque) return { cloneable: false, hasSideEffect: true, nodes };
    }

    const isArr = Array.isArray(n);
    const isRe = !isArr && types.isRegExp(n);
    let nameStart = 0;

    if (isArr) {
      if (proto !== Array.prototype) {
        return { cloneable: false, hasSideEffect: true, nodes };
      }
      if (Object.getOwnPropertyDescriptor(n, 'length')?.writable === false) {
        cloneable = false;
      }
    } else if (types.isMap(n)) {
      if (proto !== Map.prototype) {
        return { cloneable: false, hasSideEffect: true, nodes };
      }
      if (names.length !== 0) cloneable = false;
      for (const e of mapEntries.call(n)) {
        enqueue(e[0], true);
        enqueue(e[1], true);
        if (hasOpaque) return { cloneable: false, hasSideEffect: true, nodes };
      }
    } else if (types.isSet(n)) {
      if (proto !== Set.prototype) {
        return { cloneable: false, hasSideEffect: true, nodes };
      }
      if (names.length !== 0) cloneable = false;
      for (const v of setValues.call(n)) {
        enqueue(v, true);
        if (hasOpaque) return { cloneable: false, hasSideEffect: true, nodes };
      }
    } else if (types.isDate(n)) {
      if (proto !== Date.prototype) {
        return { cloneable: false, hasSideEffect: true, nodes };
      }
      if (names.length !== 0) cloneable = false;
    } else if (types.isArrayBuffer(n)) {
      if (proto !== ArrayBuffer.prototype) {
        return { cloneable: false, hasSideEffect: true, nodes };
      }
      if (names.length !== 0) cloneable = false;
    } else if (types.isSharedArrayBuffer(n)) {
      if (proto !== SharedArrayBuffer.prototype) {
        return { cloneable: false, hasSideEffect: true, nodes };
      }
      cloneable = false;
    } else if (isRe) {
      if (proto !== RegExp.prototype) {
        return { cloneable: false, hasSideEffect: true, nodes };
      }
      const li = Object.getOwnPropertyDescriptor(n, 'lastIndex');
      if (li && 'value' in li) {
        enqueue(li.value, false);
        if (hasOpaque) return { cloneable: false, hasSideEffect: true, nodes };
      }
      if (
        names.length !== 1 ||
        !li ||
        !('value' in li) ||
        !li.writable ||
        li.value !== 0
      ) {
        cloneable = false;
      }
    } else if (types.isDataView(n)) {
      if (proto !== DataView.prototype) {
        return { cloneable: false, hasSideEffect: true, nodes };
      }
      if (names.length !== 0) cloneable = false;
      const b = dvBuf.call(n);
      enqueue(b, false);
      if (!types.isArrayBuffer(b)) cloneable = false;
    } else if (types.isTypedArray(n)) {
      const isStdTa =
        proto !== null && Object.getPrototypeOf(proto) === taProto;
      const isNodeBuf = Buffer.isBuffer(n) && proto === Buffer.prototype;
      if (!isStdTa && !isNodeBuf) {
        return { cloneable: false, hasSideEffect: true, nodes };
      }
      const b = taBuf.call(n);
      enqueue(b, false);
      if (!types.isArrayBuffer(b)) cloneable = false;
      const len = taLen.call(n);
      nameStart = len;
      if (!isStdTa || names.length !== len) cloneable = false;
    } else if (proto !== Object.prototype) {
      if (proto !== null) {
        return { cloneable: false, hasSideEffect: true, nodes };
      }
      cloneable = false;
    }

    for (let i = nameStart; i < names.length; i++) {
      const k = names[i];
      if ((isArr && k === 'length') || (isRe && k === 'lastIndex')) continue;
      const d = Object.getOwnPropertyDescriptor(n, k);
      if (d === undefined) continue;
      if (!('value' in d)) {
        return { cloneable: false, hasSideEffect: true, nodes };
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
      if (hasOpaque) return { cloneable: false, hasSideEffect: true, nodes };
    }
  }
  return { cloneable, hasSideEffect: false, nodes };
}

type PreparedDefaults =
  | { readonly mode: 'plain'; readonly values: unknown[] }
  | { readonly mode: 'eager'; readonly values: unknown[] }
  | { readonly mode: 'passthrough'; readonly defLen: number };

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
    // Probe each clean slot (e.g. detached/OOB binary views or deep stack
    // overflow), taint any slot that cannot be cloned, and re-propagate so
    // slots sharing references stay aligned.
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

function tryClonePlainDefaultSlots(
  defaultOptions: readonly unknown[],
): unknown[] | typeof NOT_PLAIN_JSON {
  if (types.isProxy(defaultOptions)) return NOT_PLAIN_JSON;
  const len = defaultOptions.length;
  const out = new Array<unknown>(len);
  let seen: Set<object> | undefined;
  for (let i = 0; i < len; i++) {
    const d = Object.getOwnPropertyDescriptor(defaultOptions, i);
    if (d === undefined) {
      if (i in defaultOptions) return NOT_PLAIN_JSON;
      out[i] = undefined;
      continue;
    }
    if (!('value' in d)) return NOT_PLAIN_JSON;
    const v = d.value;
    if (v !== null && typeof v === 'object') {
      const cloned = walkPlainJson(
        v,
        'try-clone',
        0,
        (seen ??= new Set()),
        false,
        true,
      );
      if (cloned === NOT_PLAIN_JSON) return NOT_PLAIN_JSON;
      out[i] = cloned;
    } else if (
      v === null ||
      v === undefined ||
      typeof v === 'string' ||
      typeof v === 'number' ||
      typeof v === 'boolean'
    ) {
      out[i] = v;
    } else {
      return NOT_PLAIN_JSON;
    }
  }
  return out;
}

function prepareDefaultOptions(
  defaultOptions: readonly unknown[],
): PreparedDefaults {
  const fast = tryClonePlainDefaultSlots(defaultOptions);
  if (fast !== NOT_PLAIN_JSON) {
    return { mode: 'plain', values: fast };
  }
  const len = defaultOptions.length;
  if (types.isProxy(defaultOptions)) {
    return { mode: 'passthrough', defLen: len };
  }
  const arr = new Array<unknown>(len);
  for (let i = 0; i < len; i++) {
    const d = Object.getOwnPropertyDescriptor(defaultOptions, i);
    if (d === undefined) {
      if (i in defaultOptions) return { mode: 'passthrough', defLen: len };
      arr[i] = undefined;
      continue;
    }
    if (!('value' in d)) return { mode: 'passthrough', defLen: len };
    arr[i] = d.value;
  }

  const infos = new Array<SlotInspection>(len);
  const tainted = new Set<object>();
  for (let i = 0; i < len; i++) {
    const info = inspectDefaultSlot(arr[i]);
    if (info.hasSideEffect) return { mode: 'passthrough', defLen: len };
    infos[i] = info;
    if (!info.cloneable) for (const node of info.nodes) tainted.add(node);
  }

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

function resolveCompiledRuleSchema(
  schema: RuleSchemaSource,
  schemaCacheOwner?: object,
): CompiledRuleSchema {
  if (schemaCacheOwner !== undefined) {
    const hit = ruleSchemaCache.get(schemaCacheOwner);
    if (hit !== undefined) return hit;
  }
  const raw = typeof schema === 'function' ? schema() : schema;
  if (raw == null || typeof raw !== 'object') {
    if (schemaCacheOwner !== undefined) {
      ruleSchemaCache.set(schemaCacheOwner, EMPTY_COMPILED_SCHEMA);
    }
    return EMPTY_COMPILED_SCHEMA;
  }
  return getOrCompileRuleSchema(schemaCacheOwner ?? raw, raw);
}

export function applyOptionDefaults(
  userOptions: readonly unknown[] | undefined,
  schema: RuleSchemaSource,
  defaultOptions?: readonly unknown[],
  sharedJsonOptions = false,
  plainUserOptions = false,
  schemaCacheOwner?: object,
): unknown[] {
  const hasDefaults =
    Array.isArray(defaultOptions) && defaultOptions.length > 0;
  const userLen = userOptions ? userOptions.length : 0;
  if (userLen === 0 && !hasDefaults) {
    resolveCompiledRuleSchema(schema, schemaCacheOwner);
    return [];
  }

  let ua: unknown[];
  let userIsPlain: boolean;
  if (userLen === 0) {
    ua = [];
    userIsPlain = true;
  } else if (plainUserOptions) {
    ua = new Array<unknown>(userLen);
    for (let i = 0; i < userLen; i++) ua[i] = clonePlainJson(userOptions![i]);
    userIsPlain = true;
  } else {
    const fast = walkPlainJson(userOptions!, 'try-clone', 0, new Set());
    if (fast !== NOT_PLAIN_JSON) {
      ua = fast as unknown[];
      userIsPlain = true;
    } else {
      ua = cloneNonPlainUserOptions(userOptions!, sharedJsonOptions);
      userIsPlain = false;
    }
  }

  if (hasDefaults) {
    const prep = prepareDefaultOptions(defaultOptions);
    const defLen =
      prep.mode === 'passthrough' ? prep.defLen : prep.values.length;
    if (defLen > ua.length) ua.length = defLen;
    if (prep.mode === 'plain' && userIsPlain) {
      for (let i = 0; i < defLen; i++) {
        const d = prep.values[i];
        const u = i < userLen ? ua[i] : undefined;
        if (u === undefined) ua[i] = d;
        else if (isObj(u) && isObj(d)) {
          ua[i] = mergePlainJsonObject(u, d);
        }
      }
    } else {
      let pairSeen: ObjPairMap | undefined;
      const applySlot = (i: number, d: unknown): void => {
        const u = i < userLen ? ua[i] : undefined;
        if (u === undefined) ua[i] = d;
        else if (isObj(u) && isObj(d)) {
          ua[i] = mergeDefault(u, d, (pairSeen ??= new Map()));
        }
      };

      if (prep.mode === 'passthrough') {
        for (let i = 0; i < defLen; i++) applySlot(i, defaultOptions[i]);
      } else {
        for (let i = 0; i < defLen; i++) applySlot(i, prep.values[i]);
      }
    }
  }

  const compiled = resolveCompiledRuleSchema(schema, schemaCacheOwner);
  if (compiled.kind !== 'none') {
    for (let i = 0; i < ua.length; i++) {
      const slot = ua[i];
      if (isObj(slot)) {
        const slotNode =
          compiled.kind === 'tuple' ? compiled.slots[i] : compiled.item;
        if (slotNode !== undefined) {
          ua[i] = fillSchemaPropertyDefaults(slot, slotNode);
        }
      }
    }
  }
  return ua;
}

/**
 * Fast merge for two freshly cloned, acyclic plain-JSON objects (no symbols,
 * accessors, proxies, cycles, or shared references). Mutates `defVal` in place
 * when it already has `Object.prototype`, preserving exact ESLint key order.
 */
function mergePlainJsonObject(userVal: ObjRec, defVal: ObjRec): ObjRec {
  let target: ObjRec;
  if (Object.getPrototypeOf(defVal) === Object.prototype) {
    target = defVal;
  } else {
    target = {};
    const dKeys = Object.keys(defVal);
    for (let i = 0; i < dKeys.length; i++) {
      const k = dKeys[i];
      setOwnData(target, k, defVal[k]);
    }
  }
  const uKeys = Object.keys(userVal);
  for (let i = 0; i < uKeys.length; i++) {
    const k = uKeys[i];
    const u = userVal[k];
    if (u === undefined) {
      if (!Object.hasOwn(target, k)) setOwnData(target, k, undefined);
      continue;
    }
    const d = Object.hasOwn(target, k) ? target[k] : undefined;
    if (isObj(u) && isObj(d)) {
      setOwnData(target, k, mergePlainJsonObject(u, d));
    } else {
      setOwnData(target, k, u);
    }
  }
  return target;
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
  schemaNode: CompiledSchemaNode,
  seen?: ObjPairMap,
): ObjRec {
  const entries = schemaNode.entries;
  if (entries.length === 0) return target;
  const hit = seen?.get(target)?.get(schemaNode);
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
      bySchema?.set(schemaNode, out);
    }
    if (blocked) defineOwnData(out, key, value);
    else setOwnData(out, key, value);
    return true;
  };

  // Pass 1: apply direct property defaults before recursing so frozen
  // self-cycles establish their CoW copy and sibling setters can update child
  // properties before nested defaults run.
  let nested: Array<readonly [string, CompiledSchemaNode]> | undefined;
  for (let i = 0; i < entries.length; i++) {
    const prop = entries[i];
    if (prop.def.kind !== 'none') {
      const cur =
        isProxy ||
        Object.hasOwn(out, prop.key) ||
        getInheritedDescriptor(out, prop.key) !== undefined
          ? out[prop.key]
          : undefined;
      if (cur === undefined) {
        writeKey(prop.key, materializeSchemaDefault(prop.def));
      }
    }
    if (prop.nested !== undefined) {
      (nested ??= []).push([prop.key, prop.nested]);
    }
  }

  if (seen !== undefined || nested !== undefined) {
    seen ??= new Map();
    bySchema = seen.get(target);
    if (bySchema === undefined) seen.set(target, (bySchema = new Map()));
    bySchema.set(schemaNode, out);
  }

  // Pass 2: re-read each nested property fresh after all sibling setters ran.
  if (nested !== undefined) {
    for (let i = 0; i < nested.length; i++) {
      const [key, nestedNode] = nested[i];
      let cur: unknown;
      if (isProxy) {
        cur = out[key];
        if (!isObj(cur)) continue;
        if (!Object.hasOwn(out, key)) {
          const inhDesc = getInheritedDescriptor(out, key);
          if (
            inhDesc !== undefined &&
            inhDesc.get === undefined &&
            'value' in inhDesc &&
            Object.is(cur, inhDesc.value)
          ) {
            continue;
          }
        }
      } else {
        if (!Object.hasOwn(out, key)) {
          const inhDesc = getInheritedDescriptor(out, key);
          if (inhDesc?.get === undefined) continue;
        }
        cur = out[key];
        if (!isObj(cur)) continue;
      }
      const next = fillSchemaPropertyDefaults(cur, nestedNode, seen);
      if (next !== cur) writeKey(key, next, true);
    }
  }
  return out;
}
