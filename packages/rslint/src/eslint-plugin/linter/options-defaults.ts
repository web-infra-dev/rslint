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
    for (let i = 0; i < defaultOptions.length; i++) {
      const d = defaultOptions[i];
      if (d === undefined) continue;
      const merged = mergeDefault(ua[i], d);
      if (merged !== null && typeof merged === 'object') {
        hasObjectSlot = true;
      }
      ua[i] = merged;
    }
  }

  // ── Step 2: schema property-default fill (ajv `useDefaults: true`) ──
  // Runs AFTER step 1 so a slot that step 1 (or the user) materialized
  // gets its missing schema-default properties filled — matching v10,
  // where the rule validator validates the already-merged options array
  // in place. Only fills INTO an object value at a slot that already
  // exists; never creates a slot (so a severity-only config stays []).
  if (hasObjectSlot && schema != null) {
    for (let i = 0; i < ua.length; i++) {
      const slot = ua[i];
      if (isPlainObject(slot)) {
        const slotSchema = schemaForSlot(schema, i);
        if (slotSchema) fillSchemaPropertyDefaults(slot, slotSchema);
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

function fillSchemaPropertyDefaults(
  target: unknown,
  schemaEntry: RuleSchemaEntry,
): void {
  if (!isPlainObject(target)) return;
  const props = schemaEntry.properties;
  if (props == null || typeof props !== 'object') return;
  for (const key of Object.keys(props)) {
    const propSchema = props[key];
    if (propSchema == null || typeof propSchema !== 'object') continue;
    if (!(key in target) && 'default' in propSchema) {
      setOwnDataProperty(target, key, cloneDefault(propSchema.default));
    }
    // Recurse into a nested object schema regardless of whether the key
    // was just defaulted or supplied by the user — v10's ajv fills
    // nested property defaults at every depth.
    if (isPlainObject(target[key])) {
      fillSchemaPropertyDefaults(target[key], propSchema);
    }
  }
}

function isPlainObject(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}

/**
 * Deep merge `defaultValue` under `userValue`. User wins on conflicts.
 * Objects merge per-key; arrays / primitives use user's value verbatim
 * when present, else default.
 */
function mergeDefault(userValue: unknown, defaultValue: unknown): unknown {
  if (userValue === undefined) {
    return cloneDefault(defaultValue);
  }
  if (
    userValue &&
    defaultValue &&
    typeof userValue === 'object' &&
    typeof defaultValue === 'object' &&
    !Array.isArray(userValue) &&
    !Array.isArray(defaultValue)
  ) {
    const result: Record<string, unknown> = {
      ...(defaultValue as Record<string, unknown>),
    };
    for (const k of Object.keys(userValue)) {
      setOwnDataProperty(
        result,
        k,
        mergeDefault(
          (userValue as Record<string, unknown>)[k],
          (defaultValue as Record<string, unknown>)[k],
        ),
      );
    }
    return result;
  }
  return userValue;
}

function cloneDefault(value: unknown, sharedJson = false): unknown {
  if (value == null || typeof value !== 'object') return value;
  const fast = tryClonePlainJson(value, 0, new Set<object>());
  if (fast !== NOT_PLAIN_JSON) return fast;
  try {
    return structuredClone(value);
  } catch {
    // A deep native JSON option can exhaust the structured clone stack even
    // after Worker delivery. Never hand the cached object to a rule.
    if (sharedJson) return JSON.parse(JSON.stringify(value)) as unknown;

    // JS callers and plugin defaults may contain functions or proxies.
    // Preserve their identity when structured cloning is unsupported.
    return value;
  }
}

function isPlainJsonImpl(
  value: unknown,
  requireFrozen: boolean,
  depth: number,
  seen: Set<object>,
): boolean {
  if (value === null || value === undefined) return true;
  const t = typeof value;
  if (t === 'string' || t === 'number' || t === 'boolean') return true;
  if (t !== 'object') return false;
  if (depth > MAX_PLAIN_JSON_DEPTH) return false;
  if (seen.has(value)) return false;
  if (types.isProxy(value)) return false;
  if (requireFrozen && !Object.isFrozen(value)) return false;
  if (Object.getOwnPropertySymbols(value).length !== 0) return false;
  // Keep every visited reference in `seen` across the whole graph (do NOT
  // delete on subtree exit) so both cycles and DAG shared object references
  // route through `structuredClone`, preserving reference aliasing.
  seen.add(value);
  if (Array.isArray(value)) {
    if (Object.getPrototypeOf(value) !== Array.prototype) return false;
    const len = value.length;
    if (Object.getOwnPropertyNames(value).length !== len + 1) return false;
    for (let i = 0; i < len; i++) {
      const desc = Object.getOwnPropertyDescriptor(value, i);
      if (
        desc === undefined ||
        !desc.enumerable ||
        desc.get !== undefined ||
        desc.set !== undefined
      ) {
        return false;
      }
      if (!isPlainJsonImpl(desc.value, requireFrozen, depth + 1, seen)) {
        return false;
      }
    }
    return true;
  }
  const proto: unknown = Object.getPrototypeOf(value);
  if (proto !== Object.prototype && proto !== null) return false;
  const names = Object.getOwnPropertyNames(value);
  for (let i = 0; i < names.length; i++) {
    const desc = Object.getOwnPropertyDescriptor(value, names[i]);
    if (
      desc === undefined ||
      !desc.enumerable ||
      desc.get !== undefined ||
      desc.set !== undefined
    ) {
      return false;
    }
    if (!isPlainJsonImpl(desc.value, requireFrozen, depth + 1, seen)) {
      return false;
    }
  }
  return true;
}

/**
 * Returns true iff `value` is pure plain JSON tree (primitives, dense plain
 * arrays, plain `Object.prototype` or `null`-prototype objects with only own
 * enumerable data properties, no proxies/getters/RegExps/functions/symbols,
 * no cycles or shared object references, and depth bounded by
 * {@link MAX_PLAIN_JSON_DEPTH}).
 */
export function isPlainJson(value: unknown): boolean {
  if (value === null || typeof value !== 'object') {
    return (
      value === null ||
      value === undefined ||
      typeof value === 'string' ||
      typeof value === 'number' ||
      typeof value === 'boolean'
    );
  }
  return isPlainJsonImpl(value, false, 0, new Set<object>());
}

/**
 * Fast pure-JS deep clone for values previously verified by {@link isPlainJson}.
 * Produces fresh writable arrays and objects preserving `null`-prototype maps
 * and own `__proto__` data properties.
 */
export function clonePlainJson<T>(value: T): T {
  if (value === null || typeof value !== 'object') return value;
  if (Array.isArray(value)) {
    const len = value.length;
    const copy = new Array<unknown>(len);
    for (let i = 0; i < len; i++) {
      copy[i] = clonePlainJson(value[i]);
    }
    return copy as unknown as T;
  }
  const proto: unknown = Object.getPrototypeOf(value);
  const copy: Record<string, unknown> =
    proto === null ? (Object.create(null) as Record<string, unknown>) : {};
  const record = value as Record<string, unknown>;
  for (const key in record) {
    if (Object.hasOwn(record, key)) {
      setOwnDataProperty(copy, key, clonePlainJson(record[key]));
    }
  }
  return copy as unknown as T;
}

function tryClonePlainJson(
  value: unknown,
  depth: number,
  seen: Set<object>,
): unknown {
  if (value === null || value === undefined) return value;
  const t = typeof value;
  if (t === 'string' || t === 'number' || t === 'boolean') return value;
  if (t !== 'object') return NOT_PLAIN_JSON;
  if (depth > MAX_PLAIN_JSON_DEPTH) return NOT_PLAIN_JSON;
  if (seen.has(value)) return NOT_PLAIN_JSON;
  if (types.isProxy(value)) return NOT_PLAIN_JSON;
  if (Object.getOwnPropertySymbols(value).length !== 0) return NOT_PLAIN_JSON;
  // Never delete from `seen`: any DAG shared object reference falls back to
  // `structuredClone` so object identity aliasing is preserved.
  seen.add(value);
  if (Array.isArray(value)) {
    if (Object.getPrototypeOf(value) !== Array.prototype) return NOT_PLAIN_JSON;
    const len = value.length;
    if (Object.getOwnPropertyNames(value).length !== len + 1) {
      return NOT_PLAIN_JSON;
    }
    const copy = new Array<unknown>(len);
    for (let i = 0; i < len; i++) {
      const desc = Object.getOwnPropertyDescriptor(value, i);
      if (
        desc === undefined ||
        !desc.enumerable ||
        desc.get !== undefined ||
        desc.set !== undefined
      ) {
        return NOT_PLAIN_JSON;
      }
      const cloned = tryClonePlainJson(desc.value, depth + 1, seen);
      if (cloned === NOT_PLAIN_JSON) return NOT_PLAIN_JSON;
      copy[i] = cloned;
    }
    return copy;
  }
  const proto: unknown = Object.getPrototypeOf(value);
  if (proto !== Object.prototype && proto !== null) return NOT_PLAIN_JSON;
  const names = Object.getOwnPropertyNames(value);
  const copy: Record<string, unknown> =
    proto === null ? (Object.create(null) as Record<string, unknown>) : {};
  for (let i = 0; i < names.length; i++) {
    const key = names[i];
    const desc = Object.getOwnPropertyDescriptor(value, key);
    if (
      desc === undefined ||
      !desc.enumerable ||
      desc.get !== undefined ||
      desc.set !== undefined
    ) {
      return NOT_PLAIN_JSON;
    }
    const cloned = tryClonePlainJson(desc.value, depth + 1, seen);
    if (cloned === NOT_PLAIN_JSON) return NOT_PLAIN_JSON;
    setOwnDataProperty(copy, key, cloned);
  }
  return copy;
}

/**
 * Clone a settings/options value using the fast pure-JS plain-JSON cloner when
 * eligible, falling back to `structuredClone` for arbitrary structured data.
 */
export function clonePlainJsonOrStructured<T>(value: T): T {
  if (value === null || typeof value !== 'object') return value;
  const fast = tryClonePlainJson(value, 0, new Set<object>());
  if (fast !== NOT_PLAIN_JSON) return fast as T;
  return structuredClone(value);
}

function mergePreservesDefaultObjectRef(
  userVal: unknown,
  defaultVal: unknown,
): boolean {
  if (
    userVal !== undefined &&
    isPlainObject(userVal) &&
    isPlainObject(defaultVal)
  ) {
    for (const k of Object.keys(defaultVal)) {
      if (!Object.hasOwn(userVal, k)) {
        const dv = defaultVal[k];
        if (dv !== null && typeof dv === 'object') return true;
      } else if (mergePreservesDefaultObjectRef(userVal[k], defaultVal[k])) {
        return true;
      }
    }
  }
  return false;
}

function readFrozenOwnDataProp(
  obj: object,
  key: string,
): { ok: true; value: unknown } | { ok: false } {
  if (!Object.hasOwn(obj, key)) {
    if (key in obj) return { ok: false };
    return { ok: true, value: undefined };
  }
  const desc = Object.getOwnPropertyDescriptor(obj, key);
  if (desc === undefined || desc.get !== undefined || desc.set !== undefined) {
    return { ok: false };
  }
  return { ok: true, value: desc.value };
}

/**
 * Pre-compute a reusable plain-JSON options template for a prepared rule slot
 * when the rule's `meta`, `defaultOptions`, and `schema` are provably immutable
 * plain JSON (frozen, standard/null prototype, no proxies/getters/symbols) and
 * merging preserves no object identity from `defaultOptions`.
 *
 * Returns `undefined` for mutable, prototype-inherited, dynamic, or
 * identity-preserving defaults so those fall back to per-file
 * `applyOptionDefaults`.
 */
export function buildPreparedOptionsTemplate(
  rule: unknown,
  userOptions: readonly unknown[],
  plainUserOptions: boolean,
): readonly unknown[] | undefined {
  if (!plainUserOptions) return undefined;
  if (
    rule === null ||
    typeof rule !== 'object' ||
    types.isProxy(rule) ||
    !Object.isFrozen(rule)
  ) {
    return undefined;
  }
  const ruleProto: unknown = Object.getPrototypeOf(rule);
  if (ruleProto !== Object.prototype && ruleProto !== null) return undefined;

  const metaProp = readFrozenOwnDataProp(rule, 'meta');
  if (!metaProp.ok) return undefined;
  const meta = metaProp.value;
  let schema: RuleSchema;
  let defaultOptions: readonly unknown[] | undefined;

  if (meta !== undefined) {
    if (
      meta === null ||
      typeof meta !== 'object' ||
      types.isProxy(meta) ||
      !Object.isFrozen(meta)
    ) {
      return undefined;
    }
    const metaProto: unknown = Object.getPrototypeOf(meta);
    if (metaProto !== Object.prototype && metaProto !== null) return undefined;

    const schemaProp = readFrozenOwnDataProp(meta, 'schema');
    if (!schemaProp.ok) return undefined;
    if (schemaProp.value !== undefined && schemaProp.value !== null) {
      if (!isPlainJsonImpl(schemaProp.value, true, 0, new Set<object>())) {
        return undefined;
      }
      schema = schemaProp.value as RuleSchema;
    }

    const defaultsProp = readFrozenOwnDataProp(meta, 'defaultOptions');
    if (!defaultsProp.ok) return undefined;
    if (defaultsProp.value !== undefined) {
      if (
        !Array.isArray(defaultsProp.value) ||
        !isPlainJsonImpl(defaultsProp.value, true, 0, new Set<object>())
      ) {
        return undefined;
      }
      const defs = defaultsProp.value as readonly unknown[];
      for (let i = 0; i < defs.length; i++) {
        if (mergePreservesDefaultObjectRef(userOptions[i], defs[i])) {
          return undefined;
        }
      }
      defaultOptions = defs;
    }
  }

  const template = applyOptionDefaults(
    userOptions,
    schema,
    defaultOptions,
    true,
    true,
  );
  if (!isPlainJsonImpl(template, false, 0, new Set<object>())) return undefined;
  return template;
}
