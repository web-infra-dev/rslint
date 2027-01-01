/* rslint-disable @typescript-eslint/no-unsafe-type-assertion */
/**
 * Compute a rule's runtime `context.options` from user options +
 * `rule.meta.defaultOptions`, matching ESLint v10's two passes:
 *   1. deep-merge `meta.defaultOptions` under the user array (`deepMergeArrays`);
 *   2. fill schema `properties[k].default`s in place (ajv `useDefaults`).
 *
 * ajv only fills properties of an object already occupying a slot — it never
 * creates a positional slot, so a severity-only config (no options array)
 * never fabricates an option object. A slot-level `default` (outside
 * `properties`) is likewise never materialized; `meta.defaultOptions` wins.
 */

import { types } from 'node:util';

const MAX_PLAIN_JSON_DEPTH = 32;
const NOT_PLAIN_JSON = Symbol('NOT_PLAIN_JSON');
const TYPED_ARRAY_PROTO: unknown = Object.getPrototypeOf(Uint8Array.prototype);

/**
 * The shape of `rule.meta.schema` we tolerate. ESLint's API has many
 * variations; we read defensively.
 */
export type RuleSchema =
  readonly RuleSchemaEntry[] | RuleSchemaEntry | undefined | null;

export interface RuleSchemaEntry {
  type?: string;
  default?: unknown;
  /** ajv `useDefaults` fills these into an object already at a slot. */
  properties?: Record<string, RuleSchemaEntry>;
  /**
   * Array-schema form: a single object schema can carry `items` to
   * describe its positional elements — either a tuple (`items: [e0, e1]`,
   * one entry per slot) or a single schema applied to every element
   * (`items: { … }`).
   */
  items?: RuleSchemaEntry | readonly RuleSchemaEntry[];
  // Anything else is ignored.
  [key: string]: unknown;
}

/**
 * Return a new options array where the user's values are preserved
 * verbatim, `meta.defaultOptions` is deep-merged under each slot, and
 * schema `properties[k].default`s are filled into object slots that
 * already exist. No positional slot is ever fabricated.
 *
 * @example
 * applyOptionDefaults(
 *   [{}],
 *   [{ type: 'object', properties: { mode: { default: 'auto' } } }]
 * )
 * // → [{ mode: 'auto' }]
 */
export function applyOptionDefaults(
  userOptions: readonly unknown[] | undefined,
  schema: RuleSchema,
  defaultOptions?: readonly unknown[],
  sharedJsonOptions = false,
  plainUserOptions = false,
): unknown[] {
  const hasDefaultOptions =
    Array.isArray(defaultOptions) && defaultOptions.length > 0;
  const userLen = userOptions ? userOptions.length : 0;

  // Fast path: severity-only configs with no meta.defaultOptions never
  // materialize positional slots (ajv only fills existing object slots).
  if (userLen === 0 && !hasDefaultOptions) {
    return [];
  }

  // Copy user options directly in a flat loop; only non-null object slots
  // clone (primitive-only tuples bypass cloning and schema object-default
  // filling completely).
  const ua = new Array<unknown>(userLen);
  let hasObjectSlot = false;
  for (let i = 0; i < userLen; i++) {
    const value = userOptions![i];
    if (value !== null && typeof value === 'object') {
      hasObjectSlot = true;
      ua[i] = plainUserOptions
        ? clonePlainJson(value)
        : cloneDefault(value, sharedJsonOptions);
    } else {
      ua[i] = value;
    }
  }

  // ── Step 1: `rule.meta.defaultOptions` overlay ──
  // Deep-merge each entry under the user's value for the same positional
  // slot (user wins on collision). This IS the v10
  // `deepMergeArrays(defaultOptions, userOptions)` behavior. Many real
  // plugins rely on it exclusively (e.g. `unicorn/no-null` ships
  // `defaultOptions:[{checkStrictEquality:false}]`,
  // `unicorn/prefer-number-properties` ships
  // `defaultOptions:[{checkInfinity:false,checkNaN:true}]`) — it's what
  // materializes `context.options[0]` for rules that destructure it
  // eagerly.
  if (hasDefaultOptions) {
    let defaultSeen: Map<object, unknown> | undefined;
    const singleDefaultSlot = defaultOptions.length === 1;
    for (let i = 0; i < defaultOptions.length; i++) {
      const d = defaultOptions[i];
      if (d === undefined) continue;
      if (singleDefaultSlot && ua[i] === undefined) {
        if (d !== null && typeof d === 'object') {
          // Fast path for ordinary mutable plain-JSON defaultOptions (e.g.
          // `unicorn/no-null` `[{ checkStrictEquality: false }]`): avoid
          // allocating `Map` or running frozen-tree checks when no object in
          // the tree is frozen, aliased, or non-plain.
          const fast = walkPlainJson(
            d,
            'try-clone',
            0,
            new Set<object>(),
            true,
          );
          if (fast !== NOT_PLAIN_JSON) {
            hasObjectSlot = true;
            ua[i] = fast;
            continue;
          }
        } else {
          ua[i] = d;
          continue;
        }
      }
      if (d !== null && typeof d === 'object') {
        defaultSeen ??= new Map<object, unknown>();
        const merged = mergeDefault(ua[i], d, defaultSeen);
        if (merged !== null && typeof merged === 'object') {
          hasObjectSlot = true;
        }
        ua[i] = merged;
      } else if (ua[i] === undefined) {
        ua[i] = d;
      }
    }
  }

  // ── Step 2: schema property-default fill (ajv `useDefaults: true`) ──
  // Runs AFTER step 1 so a slot that step 1 (or the user) materialized
  // gets its missing schema-default properties filled — matching v10,
  // where the rule validator validates the already-merged options array
  // in place. Only fills INTO a plain object at a slot that already
  // exists; never creates a slot (so a severity-only config stays []).
  if (hasObjectSlot && schema != null) {
    for (let i = 0; i < ua.length; i++) {
      const slot = ua[i];
      if (isRecordLikeObject(slot)) {
        const slotSchema = schemaForSlot(schema, i);
        if (slotSchema) {
          ua[i] = fillSchemaPropertyDefaults(slot, slotSchema);
        }
      }
    }
  }

  return ua;
}

/**
 * Resolve the schema entry that governs positional option slot `i`.
 *
 * ESLint accepts the per-slot schema as either an array (`[e0, e1, …]`,
 * one entry per slot) or a single object schema carrying `items` — a
 * tuple (`items: [e0, e1]`) or a single schema applied to all elements
 * (`items: { … }`). A bare non-array object schema (no `items`) is NOT a
 * per-slot schema in ESLint (it validates the whole options array and
 * ESLint rejects such a rule config), so it yields no per-slot entry.
 */
function schemaForSlot(
  schema: RuleSchema,
  i: number,
): RuleSchemaEntry | undefined {
  if (schema == null) return undefined;
  if (Array.isArray(schema)) {
    return schema[i] as RuleSchemaEntry | undefined;
  }
  const items = (schema as RuleSchemaEntry).items;
  if (items === undefined) return undefined;
  if (Array.isArray(items)) {
    return items[i] as RuleSchemaEntry | undefined;
  }
  // Single schema applies to every element.
  return items as RuleSchemaEntry;
}

/**
 * Fill `schema.properties[k].default` into `target` for each key `k`
 * that `target` is missing, then recurse into nested object schemas.
 * No-op unless `target` is a plain object (mirrors ajv `useDefaults`,
 * which only fills missing properties of an object that is present).
 */
function setOwnDataProperty(
  target: Record<string, unknown>,
  key: string,
  value: unknown,
): void {
  if (key === '__proto__') {
    Object.defineProperty(target, '__proto__', {
      value,
      writable: true,
      enumerable: true,
      configurable: true,
    });
  } else {
    target[key] = value;
  }
}

function shallowCloneRecordLikeObject(
  obj: Record<string, unknown>,
): Record<string, unknown> {
  const proto: unknown = Object.getPrototypeOf(obj);
  const copy = (
    proto === null
      ? Object.create(null)
      : proto === Object.prototype
        ? {}
        : Object.create(proto as object)
  ) as Record<string, unknown>;
  if (proto === null || proto === Object.prototype) {
    for (const key of Object.keys(obj)) {
      setOwnDataProperty(copy, key, obj[key]);
    }
    return copy;
  }
  for (const key of Reflect.ownKeys(obj)) {
    const desc = Object.getOwnPropertyDescriptor(obj, key);
    if (desc === undefined) continue;
    if ('value' in desc) {
      Object.defineProperty(copy, key, {
        value: desc.value,
        writable: true,
        enumerable: desc.enumerable,
        configurable: true,
      });
    } else {
      Object.defineProperty(copy, key, { ...desc, configurable: true });
    }
  }
  return copy;
}

function fillSchemaPropertyDefaults(
  target: unknown,
  schemaEntry: RuleSchemaEntry,
  mustCloneOnWrite = false,
): unknown {
  if (!isRecordLikeObject(target)) return target;
  const props = schemaEntry.properties;
  if (props == null || typeof props !== 'object') return target;
  const isPlain = isPlainObject(target);
  const childMustCloneOnWrite = mustCloneOnWrite || !isPlain;
  let out: Record<string, unknown> = target;
  let cloned = false;
  const ensureWritable = (key: string): Record<string, unknown> => {
    if (cloned) return out;
    const desc = Object.getOwnPropertyDescriptor(out, key);
    if (
      childMustCloneOnWrite ||
      (desc === undefined && !Object.isExtensible(out)) ||
      (desc !== undefined && desc.writable === false)
    ) {
      out = shallowCloneRecordLikeObject(out);
      cloned = true;
    }
    return out;
  };
  for (const key of Object.keys(props)) {
    const propSchema = props[key];
    if (propSchema == null || typeof propSchema !== 'object') continue;
    if (!(key in out) && 'default' in propSchema) {
      setOwnDataProperty(
        ensureWritable(key),
        key,
        cloneDefault(propSchema.default),
      );
    }
    // Recurse into a nested object schema regardless of whether the key was
    // just defaulted or supplied by the user — v10's ajv fills nested property
    // defaults at every depth. Copy-on-write preserves frozen presets and
    // untouched class instances (along with prototype methods) when no write
    // occurs, while isolating shared defaults whenever a default is inserted.
    const current = out[key];
    if (isRecordLikeObject(current)) {
      const next = fillSchemaPropertyDefaults(
        current,
        propSchema,
        childMustCloneOnWrite,
      );
      if (next !== current) {
        setOwnDataProperty(ensureWritable(key), key, next);
      }
    }
  }
  return out;
}

function isPlainObject(value: unknown): value is Record<string, unknown> {
  if (typeof value !== 'object' || value === null || Array.isArray(value)) {
    return false;
  }
  const proto: unknown = Object.getPrototypeOf(value);
  return proto === Object.prototype || proto === null;
}

function isBuiltInExoticObject(value: object): boolean {
  return (
    types.isDate(value) ||
    types.isRegExp(value) ||
    types.isMap(value) ||
    types.isSet(value) ||
    types.isAnyArrayBuffer(value) ||
    ArrayBuffer.isView(value) ||
    types.isProxy(value)
  );
}

function isRecordLikeObject(value: unknown): value is Record<string, unknown> {
  return (
    typeof value === 'object' &&
    value !== null &&
    !Array.isArray(value) &&
    !isBuiltInExoticObject(value)
  );
}

function isDeeplyFrozenPlainData(
  value: unknown,
  depth = 0,
  seen?: Set<object>,
): boolean {
  if (value === null || typeof value !== 'object') return true;
  if (
    depth > MAX_PLAIN_JSON_DEPTH ||
    !Object.isFrozen(value) ||
    types.isProxy(value)
  ) {
    return false;
  }
  const proto: unknown = Object.getPrototypeOf(value);
  if (Array.isArray(value)) {
    if (proto !== Array.prototype) return false;
  } else if (proto !== Object.prototype && proto !== null) {
    return false;
  }
  seen ??= new Set<object>();
  if (seen.has(value)) return true;
  seen.add(value);
  for (const key of Reflect.ownKeys(value)) {
    const desc = Object.getOwnPropertyDescriptor(value, key);
    if (
      desc === undefined ||
      desc.get !== undefined ||
      desc.set !== undefined ||
      !isDeeplyFrozenPlainData(desc.value, depth + 1, seen)
    ) {
      return false;
    }
  }
  return true;
}

/**
 * Deep merge `defaultValue` under `userValue`. User wins on conflicts.
 * Plain user overrides merge per-key over plain objects and class-instance
 * field bags without sharing mutable nested defaults or mutating frozen
 * presets; deeply frozen plain default objects retain identity (for
 * WeakMap-keyed frozen presets) since they cannot be mutated across files;
 * arrays, primitives, and built-in exotic/user-supplied special instances
 * (`RegExp`, `Date`, `Map`, custom matchers) use user's value verbatim when
 * present, else a cloned default.
 */
function mergeDefault(
  userValue: unknown,
  defaultValue: unknown,
  seen: Map<object, unknown>,
): unknown {
  if (userValue === undefined) {
    if (defaultValue === null || typeof defaultValue !== 'object') {
      return defaultValue;
    }
    return cloneDefaultPreservingInstances(defaultValue, seen, true);
  }
  if (isPlainObject(userValue) && isRecordLikeObject(defaultValue)) {
    const userRecord = userValue;
    const defaultRecord = defaultValue;
    const result: Record<string, unknown> =
      Object.getPrototypeOf(userRecord) === null &&
      Object.getPrototypeOf(defaultRecord) === null
        ? (Object.create(null) as Record<string, unknown>)
        : {};
    for (const k of Object.keys(defaultRecord)) {
      const defaultProp = defaultRecord[k];
      const userProp = Object.hasOwn(userRecord, k) ? userRecord[k] : undefined;
      setOwnDataProperty(result, k, mergeDefault(userProp, defaultProp, seen));
    }
    for (const k of Object.keys(userRecord)) {
      if (!Object.hasOwn(defaultRecord, k)) {
        setOwnDataProperty(result, k, userRecord[k]);
      }
    }
    return result;
  }
  return userValue;
}

function cloneDefaultPreservingInstances(
  value: unknown,
  seen: Map<object, unknown>,
  preserveFrozen = false,
): unknown {
  if (value === null || typeof value !== 'object') return value;
  const cached = seen.get(value);
  if (cached !== undefined) return cached;
  if (types.isProxy(value)) {
    return value;
  }
  if (preserveFrozen && isDeeplyFrozenPlainData(value)) {
    seen.set(value, value);
    return value;
  }
  if (Array.isArray(value)) {
    if (Object.getPrototypeOf(value) !== Array.prototype) {
      return value;
    }
    const len = value.length;
    const copy = new Array<unknown>(len);
    seen.set(value, copy);
    for (let i = 0; i < len; i++) {
      if (i in value) {
        copy[i] = cloneDefaultPreservingInstances(
          value[i],
          seen,
          preserveFrozen,
        );
      }
    }
    return copy;
  }
  if (isPlainObject(value)) {
    const copy: Record<string, unknown> =
      Object.getPrototypeOf(value) === null
        ? (Object.create(null) as Record<string, unknown>)
        : {};
    seen.set(value, copy);
    for (const k of Object.keys(value)) {
      setOwnDataProperty(
        copy,
        k,
        cloneDefaultPreservingInstances(value[k], seen, preserveFrozen),
      );
    }
    return copy;
  }
  if (value instanceof Map && Object.getPrototypeOf(value) === Map.prototype) {
    const copy = new Map<unknown, unknown>();
    seen.set(value, copy);
    for (const [k, v] of value.entries()) {
      copy.set(
        cloneDefaultPreservingInstances(k, seen, preserveFrozen),
        cloneDefaultPreservingInstances(v, seen, preserveFrozen),
      );
    }
    return copy;
  }
  if (value instanceof Set && Object.getPrototypeOf(value) === Set.prototype) {
    const copy = new Set<unknown>();
    seen.set(value, copy);
    for (const v of value.values()) {
      copy.add(cloneDefaultPreservingInstances(v, seen, preserveFrozen));
    }
    return copy;
  }
  if (
    value instanceof Date &&
    Object.getPrototypeOf(value) === Date.prototype
  ) {
    const copy = new Date(value.getTime());
    seen.set(value, copy);
    return copy;
  }
  if (
    value instanceof RegExp &&
    Object.getPrototypeOf(value) === RegExp.prototype
  ) {
    const copy = new RegExp(value.source, value.flags);
    copy.lastIndex = value.lastIndex;
    seen.set(value, copy);
    return copy;
  }
  if (
    value instanceof ArrayBuffer &&
    Object.getPrototypeOf(value) === ArrayBuffer.prototype
  ) {
    try {
      const copy = value.slice(0);
      seen.set(value, copy);
      return copy;
    } catch {
      return value;
    }
  }
  if (ArrayBuffer.isView(value) && value.buffer instanceof ArrayBuffer) {
    const proto: unknown = Object.getPrototypeOf(value);
    const isNodeBuffer = Buffer.isBuffer(value) && proto === Buffer.prototype;
    const isDataView =
      value instanceof DataView && proto === DataView.prototype;
    const isBuiltInTypedArray =
      !isNodeBuffer &&
      !isDataView &&
      Object.getPrototypeOf(proto) === TYPED_ARRAY_PROTO;
    if (isNodeBuffer || isDataView || isBuiltInTypedArray) {
      const clonedBuffer = cloneDefaultPreservingInstances(
        value.buffer,
        seen,
        false,
      );
      if (clonedBuffer instanceof ArrayBuffer) {
        let copy: ArrayBufferView;
        if (isNodeBuffer) {
          copy = Buffer.from(clonedBuffer, value.byteOffset, value.byteLength);
        } else if (isDataView) {
          copy = new DataView(clonedBuffer, value.byteOffset, value.byteLength);
        } else {
          const Ctor = value.constructor as new (
            buffer: ArrayBuffer,
            byteOffset: number,
            length: number,
          ) => ArrayBufferView;
          const bpe = (value as Uint8Array).BYTES_PER_ELEMENT;
          copy = new Ctor(
            clonedBuffer,
            value.byteOffset,
            value.byteLength / bpe,
          );
        }
        seen.set(value, copy);
        return copy;
      }
    }
    return value;
  }
  // Preserve custom class instances, functions, and host objects by identity so
  // prototype methods such as `matcher.test(...)` survive intact.
  return value;
}

function cloneDefault(value: unknown, sharedJson = false): unknown {
  if (value == null || typeof value !== 'object') return value;
  const fast = walkPlainJson(value, 'try-clone', 0, new Set<object>());
  if (fast !== NOT_PLAIN_JSON) return fast;
  if (!sharedJson) {
    return cloneDefaultPreservingInstances(value, new Map<object, unknown>());
  }
  try {
    return structuredClone(value);
  } catch {
    // A deep native JSON option can exhaust the structured clone stack even
    // after Worker delivery. Never hand the cached object to a rule.
    return JSON.parse(JSON.stringify(value)) as unknown;
  }
}

type PlainJsonWalkMode = 'validate' | 'try-clone' | 'clone';

function readOwnEnumerableDataValue(
  obj: object,
  key: string | number,
): unknown {
  const desc = Object.getOwnPropertyDescriptor(obj, key);
  if (
    desc === undefined ||
    !desc.enumerable ||
    desc.get !== undefined ||
    desc.set !== undefined
  ) {
    return NOT_PLAIN_JSON;
  }
  return desc.value;
}

function walkPlainJson(
  value: unknown,
  mode: PlainJsonWalkMode,
  depth: number,
  seen?: Set<object>,
  bailOnFrozen = false,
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
      (bailOnFrozen && Object.isFrozen(value)) ||
      seen!.has(value) ||
      types.isProxy(value) ||
      Object.getOwnPropertySymbols(value).length !== 0
    ) {
      return NOT_PLAIN_JSON;
    }
    // Keep every visited reference in `seen` across the whole graph (do NOT
    // delete on subtree exit) so both cycles and DAG shared object references
    // route through `structuredClone`, preserving reference aliasing.
    seen!.add(value);
  }

  if (Array.isArray(value)) {
    const len = value.length;
    if (
      validate &&
      (Object.getPrototypeOf(value) !== Array.prototype ||
        Object.getOwnPropertyNames(value).length !== len + 1)
    ) {
      return NOT_PLAIN_JSON;
    }
    const copy = clone ? new Array<unknown>(len) : undefined;
    for (let i = 0; i < len; i++) {
      const item = validate ? readOwnEnumerableDataValue(value, i) : value[i];
      if (item === NOT_PLAIN_JSON) return NOT_PLAIN_JSON;
      const next = walkPlainJson(item, mode, depth + 1, seen, bailOnFrozen);
      if (next === NOT_PLAIN_JSON) return NOT_PLAIN_JSON;
      if (copy !== undefined) copy[i] = next;
    }
    return copy ?? value;
  }

  const proto: unknown = Object.getPrototypeOf(value);
  if (validate && proto !== Object.prototype && proto !== null) {
    return NOT_PLAIN_JSON;
  }
  const copy: Record<string, unknown> | undefined = clone
    ? proto === null
      ? (Object.create(null) as Record<string, unknown>)
      : {}
    : undefined;
  const record = value as Record<string, unknown>;
  const names = validate
    ? Object.getOwnPropertyNames(value)
    : Object.keys(value);
  for (let i = 0; i < names.length; i++) {
    const key = names[i];
    const item = validate
      ? readOwnEnumerableDataValue(value, key)
      : record[key];
    if (item === NOT_PLAIN_JSON) return NOT_PLAIN_JSON;
    const next = walkPlainJson(item, mode, depth + 1, seen, bailOnFrozen);
    if (next === NOT_PLAIN_JSON) return NOT_PLAIN_JSON;
    if (copy !== undefined) setOwnDataProperty(copy, key, next);
  }
  return copy ?? value;
}

/**
 * Returns true iff `value` is a pure plain JSON tree (primitives, dense plain
 * arrays, plain `Object.prototype` or `null`-prototype objects with only own
 * enumerable data properties, no proxies/getters/RegExps/functions/symbols,
 * no cycles or shared object references, and depth bounded by
 * {@link MAX_PLAIN_JSON_DEPTH}).
 */
export function isPlainJson(value: unknown): boolean {
  return (
    walkPlainJson(
      value,
      'validate',
      0,
      value !== null && typeof value === 'object'
        ? new Set<object>()
        : undefined,
    ) !== NOT_PLAIN_JSON
  );
}

/**
 * Fast pure-JS deep clone for values previously verified by {@link isPlainJson}.
 * Produces fresh writable arrays and objects preserving `null`-prototype maps
 * and own `__proto__` data properties.
 */
export function clonePlainJson<T>(value: T): T {
  return walkPlainJson(value, 'clone', 0) as T;
}

/**
 * Clone a settings/options value using the fast pure-JS plain-JSON cloner when
 * eligible, falling back to `structuredClone` for arbitrary structured data.
 */
export function clonePlainJsonOrStructured<T>(value: T): T {
  if (value === null || typeof value !== 'object') return value;
  const fast = walkPlainJson(value, 'try-clone', 0, new Set<object>());
  if (fast !== NOT_PLAIN_JSON) return fast as T;
  return structuredClone(value);
}
