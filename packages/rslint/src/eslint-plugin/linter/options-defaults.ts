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
  // invoke structuredClone (primitive-only tuples bypass cloning and schema
  // object-default filling completely).
  const ua = new Array<unknown>(userLen);
  let hasObjectSlot = false;
  for (let i = 0; i < userLen; i++) {
    const value = userOptions![i];
    if (value !== null && typeof value === 'object') {
      hasObjectSlot = true;
      ua[i] = cloneDefault(value, sharedJsonOptions);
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
      target[key] = cloneDefault(propSchema.default);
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
      result[k] = mergeDefault(
        (userValue as Record<string, unknown>)[k],
        (defaultValue as Record<string, unknown>)[k],
      );
    }
    return result;
  }
  return userValue;
}

function cloneDefault(value: unknown, sharedJson = false): unknown {
  if (value == null || typeof value !== 'object') return value;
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
