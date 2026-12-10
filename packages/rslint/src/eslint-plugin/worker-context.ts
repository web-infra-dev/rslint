/* rslint-disable @typescript-eslint/no-unsafe-type-assertion */
/**
 * Bounded host ↔ worker config-context interning helpers.
 *
 * Eliminates per-file `postMessage` structured-clone overhead for shared
 * `rules`, `languageOptions` (often 1,100+ globals), `settings`, `cwd`, and
 * `configKey` across multi-file batches and repeated LSP single-file requests.
 *
 * Runtime imports stay strictly free of the per-file lint pipeline so
 * `dist/eslint-plugin/host.js` remains lightweight.
 */

import { types as utilTypes } from 'node:util';

import type { LanguageOptions } from './linter/context.js';
import type {
  LintFileRequest,
  RuleConfig,
} from './linter/ecma-language-plugin.js';

export type LintTaskInput = Omit<LintFileRequest, 'cancelFlag'>;

/** Max distinct config contexts retained on the host `WorkerPool`. */
export const HOST_MAX_CONTEXTS = 128;

/** Max known `contextId`s tracked per `WorkerSlot` on the host. */
export const SLOT_MAX_CONTEXTS = 128;

/**
 * Max prepared contexts retained inside each worker thread.
 * Matches `SLOT_MAX_CONTEXTS` so FIFO `MessagePort` LRU eviction releases
 * worker-prepared records in lockstep with `slot.knownContexts` without
 * retaining unreachable entries.
 */
export const WORKER_MAX_CONTEXTS = SLOT_MAX_CONTEXTS;

/** Shared config payload attached inline on the first task for a `contextId` to a worker slot. */
export interface WireTaskContext {
  readonly contextId: number;
  readonly configKey?: string;
  readonly cwd?: string;
  readonly rules: Record<string, RuleConfig>;
  readonly languageOptions?: LanguageOptions;
  readonly settings?: Record<string, unknown>;
}

export interface HostContextEntry {
  readonly canonicalKey: string;
  readonly wire: WireTaskContext;
}

const KNOWN_LINT_TASK_KEYS = new Set<string>([
  'filePath',
  'cwd',
  'typeServices',
  'scope',
  'frame',
  'languageOptions',
  'settings',
  'rules',
  'collectFixes',
  'suggestionsMode',
  'collectTiming',
  'configKey',
]);

/**
 * Promote `key` to most-recently-used in `map` if present.
 */
export function lruGet<K, V>(map: Map<K, V>, key: K): V | undefined {
  const val = map.get(key);
  if (val === undefined) return undefined;
  map.delete(key);
  map.set(key, val);
  return val;
}

/**
 * Insert or refresh `(key, value)` as most-recently-used in `map`, evicting the
 * least-recently-used entry when `map.size >= maxEntries`.
 */
export function lruSet<K, V>(
  map: Map<K, V>,
  key: K,
  value: V,
  maxEntries: number,
): void {
  if (map.has(key)) {
    map.delete(key);
  } else if (map.size >= maxEntries) {
    const oldest = map.keys().next().value;
    if (oldest !== undefined) map.delete(oldest);
  }
  map.set(key, value);
}

/**
 * Verify `task` is a plain object carrying only known enumerable data
 * properties (no Proxy wrapper, own Symbol keys, getters/setters, non-enumerable
 * keys, or unknown extra fields). Never invokes user getters.
 */
export function isStandardLintTask(task: LintTaskInput): boolean {
  if (utilTypes.isProxy(task)) return false;
  const proto = Object.getPrototypeOf(task);
  if (proto !== Object.prototype && proto !== null) return false;
  if (Object.getOwnPropertySymbols(task).length !== 0) return false;
  const names = Object.getOwnPropertyNames(task);
  for (let i = 0; i < names.length; i++) {
    const k = names[i];
    if (!KNOWN_LINT_TASK_KEYS.has(k)) return false;
    const desc = Object.getOwnPropertyDescriptor(task, k);
    if (
      !desc ||
      desc.get !== undefined ||
      desc.set !== undefined ||
      !desc.enumerable
    ) {
      return false;
    }
  }
  return true;
}

/**
 * Compute a collision-free, structured-clone-faithful canonical digest over
 * `(configKey, cwd, rules, languageOptions, settings)` without invoking any
 * user getters or Proxy traps.
 *
 * Returns `null` when any field contains an unsupported, stateful, aliased, or
 * non-cloneable value (functions, symbols, Proxies, accessor getters/setters,
 * non-enumerable own properties, cycles, shared DAG sub-object references,
 * sparse arrays, stateful `/g` or `/y` RegExps, or exotic class instances),
 * causing `WorkerPool` to fall back to a direct un-interned `postMessage` so
 * `DataCloneError`, getter evaluation count, and intra-task object reference
 * identity (`a === b`) match Node's native `structuredClone` 100%.
 */
export function tryCanonicalizeTaskContext(task: LintTaskInput): string | null {
  try {
    if (!isStandardLintTask(task)) return null;
    const ck = task.configKey ?? '';
    if (typeof ck !== 'string') return null;
    if (task.cwd !== undefined && typeof task.cwd !== 'string') return null;
    const cwdPart =
      task.cwd === undefined ? 'u' : `s${task.cwd.length}:${task.cwd}`;

    // Single task-wide visited set: rejects both cyclic graphs and repeated DAG
    // references (`{ a: shared, b: shared }`) so `postMessage` preserves `===`.
    const seenObjects = new Set<object>();
    const rulesPart = tryCanonicalizeTree(task.rules, seenObjects);
    if (rulesPart === null) return null;
    const langPart = tryCanonicalizeTree(task.languageOptions, seenObjects);
    if (langPart === null) return null;
    const settingsPart = tryCanonicalizeTree(task.settings, seenObjects);
    if (settingsPart === null) return null;

    return `s${ck.length}:${ck}|${cwdPart}|${rulesPart}|${langPart}|${settingsPart}`;
  } catch {
    return null;
  }
}

function tryCanonicalizeTree(
  value: unknown,
  seenObjects: Set<object>,
): string | null {
  if (value === undefined) return 'u';
  if (value === null) return 'n';
  if (typeof value === 'boolean') return value ? 't' : 'f';
  if (typeof value === 'number') {
    if (Number.isNaN(value)) return 'd:NaN;';
    if (Object.is(value, -0)) return 'd:-0;';
    return `d:${String(value)};`;
  }
  if (typeof value === 'bigint') {
    return `b:${value.toString()};`;
  }
  if (typeof value === 'string') {
    return `s${value.length}:${value}`;
  }
  if (typeof value !== 'object') {
    // functions and symbols cannot be structured-cloned by postMessage.
    return null;
  }

  const obj: object = value;
  if (utilTypes.isProxy(obj)) return null;
  if (seenObjects.has(obj)) return null;
  seenObjects.add(obj);

  if (obj instanceof RegExp) {
    if (
      Object.getPrototypeOf(obj) !== RegExp.prototype ||
      obj.global ||
      obj.sticky ||
      obj.lastIndex !== 0 ||
      Object.getOwnPropertySymbols(obj).length !== 0 ||
      Object.getOwnPropertyNames(obj).length !== 1
    ) {
      return null;
    }
    return `r${obj.flags.length}:${obj.flags}:${obj.source.length}:${obj.source}`;
  }

  if (Array.isArray(obj)) {
    if (
      Object.getPrototypeOf(obj) !== Array.prototype ||
      Object.getOwnPropertySymbols(obj).length !== 0 ||
      Object.getOwnPropertyNames(obj).length !== obj.length + 1
    ) {
      return null;
    }
    const parts: string[] = [`[${obj.length}:`];
    for (let i = 0; i < obj.length; i++) {
      const desc = Object.getOwnPropertyDescriptor(obj, i);
      if (
        !desc ||
        desc.get !== undefined ||
        desc.set !== undefined ||
        !desc.enumerable
      ) {
        return null;
      }
      const elem = tryCanonicalizeTree(desc.value, seenObjects);
      if (elem === null) return null;
      parts.push(elem);
    }
    parts.push(']');
    return parts.join('');
  }

  const proto = Object.getPrototypeOf(obj);
  if (
    (proto !== Object.prototype && proto !== null) ||
    Object.getOwnPropertySymbols(obj).length !== 0
  ) {
    return null;
  }

  const names = Object.getOwnPropertyNames(obj);
  const parts: string[] = [`${proto === null ? 'o' : '{'}${names.length}:`];
  for (let i = 0; i < names.length; i++) {
    const k = names[i];
    const desc = Object.getOwnPropertyDescriptor(obj, k);
    if (
      !desc ||
      desc.get !== undefined ||
      desc.set !== undefined ||
      !desc.enumerable
    ) {
      return null;
    }
    const child = tryCanonicalizeTree(desc.value, seenObjects);
    if (child === null) return null;
    parts.push(`s${k.length}:${k}`, child);
  }
  parts.push('}');
  return parts.join('');
}

/**
 * Deep-clone a value that already passed `tryCanonicalizeTree` (a pure tree of
 * primitives, plain objects, dense plain arrays, and stateless `RegExp`s with
 * no getters, Symbols, or Proxies). Used once per `hostContexts` cache miss so
 * later caller mutations to request objects cannot desync lazy worker slots.
 */
export function clonePlainContextValue<T>(value: T): T {
  if (value === null || typeof value !== 'object') return value;
  if (value instanceof RegExp) {
    return new RegExp(value.source, value.flags) as unknown as T;
  }
  if (Array.isArray(value)) {
    const out = new Array<unknown>(value.length);
    for (let i = 0; i < value.length; i++) {
      out[i] = clonePlainContextValue(value[i]);
    }
    return out as unknown as T;
  }
  const proto = Object.getPrototypeOf(value);
  const out = (proto === null ? Object.create(null) : {}) as Record<
    string,
    unknown
  >;
  const keys = Object.keys(value);
  for (let i = 0; i < keys.length; i++) {
    const k = keys[i];
    const cloned = clonePlainContextValue(Reflect.get(value, k));
    if (k === '__proto__') {
      Object.defineProperty(out, k, {
        value: cloned,
        writable: true,
        enumerable: true,
        configurable: true,
      });
    } else {
      out[k] = cloned;
    }
  }
  return out as unknown as T;
}
