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
 * Sized at `2 * SLOT_MAX_CONTEXTS` so `slot.knownContexts ⊆ workerContexts`
 * holds with wide margin on top of strict FIFO `MessagePort` LRU ordering.
 */
export const WORKER_MAX_CONTEXTS = 256;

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
 * Verify `task` is a plain object carrying only known `LintTask` properties
 * (no Proxy wrapper, own Symbol keys, or unknown extra fields).
 */
export function isStandardLintTask(task: LintTaskInput): boolean {
  if (utilTypes.isProxy(task)) return false;
  const proto = Object.getPrototypeOf(task);
  if (proto !== Object.prototype && proto !== null) return false;
  if (Object.getOwnPropertySymbols(task).length !== 0) return false;
  for (const k in task) {
    if (!KNOWN_LINT_TASK_KEYS.has(k)) return false;
  }
  return true;
}

/**
 * Compute a collision-free, structured-clone-faithful canonical digest over
 * `(configKey, cwd, rules, languageOptions, settings)`.
 *
 * Returns `null` when any field contains an unsupported or non-cloneable
 * value (functions, symbols, Proxies, cycles, sparse arrays, stateful `/g` or
 * `/y` RegExps, or exotic class instances), causing `WorkerPool` to fall back
 * to a direct un-interned `postMessage` so `DataCloneError` and exotic clone
 * semantics behave identically to Node's native `structuredClone`.
 */
export function tryCanonicalizeTaskContext(
  task: LintTaskInput,
  memo: WeakMap<object, string | null>,
): string | null {
  try {
    if (!isStandardLintTask(task)) return null;
    const ck = task.configKey ?? '';
    if (typeof ck !== 'string') return null;
    if (task.cwd !== undefined && typeof task.cwd !== 'string') return null;
    const cwdPart =
      task.cwd === undefined ? 'u' : `s${task.cwd.length}:${task.cwd}`;

    const active = new Set<object>();
    const rulesPart = tryCanonicalizeValue(task.rules, memo, active);
    if (rulesPart === null) return null;
    const langPart = tryCanonicalizeValue(task.languageOptions, memo, active);
    if (langPart === null) return null;
    const settingsPart = tryCanonicalizeValue(task.settings, memo, active);
    if (settingsPart === null) return null;

    return `s${ck.length}:${ck}|${cwdPart}|${rulesPart}|${langPart}|${settingsPart}`;
  } catch {
    return null;
  }
}

function tryCanonicalizeValue(
  value: unknown,
  memo: WeakMap<object, string | null>,
  active: Set<object>,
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
  if (active.has(obj)) return null;
  const cached = memo.get(obj);
  if (cached !== undefined) return cached;

  if (obj instanceof RegExp) {
    if (
      Object.getPrototypeOf(obj) !== RegExp.prototype ||
      obj.global ||
      obj.sticky ||
      obj.lastIndex !== 0 ||
      Object.keys(obj).length !== 0 ||
      Object.getOwnPropertySymbols(obj).length !== 0
    ) {
      memo.set(obj, null);
      return null;
    }
    const encoded = `r${obj.flags.length}:${obj.flags}:${obj.source.length}:${obj.source}`;
    memo.set(obj, encoded);
    return encoded;
  }

  if (Array.isArray(obj)) {
    if (
      Object.getPrototypeOf(obj) !== Array.prototype ||
      Object.keys(obj).length !== obj.length ||
      Object.getOwnPropertySymbols(obj).length !== 0
    ) {
      memo.set(obj, null);
      return null;
    }
    active.add(obj);
    const parts: string[] = [`[${obj.length}:`];
    for (let i = 0; i < obj.length; i++) {
      if (!Object.hasOwn(obj, i)) {
        active.delete(obj);
        memo.set(obj, null);
        return null;
      }
      const elem = tryCanonicalizeValue(obj[i], memo, active);
      if (elem === null) {
        active.delete(obj);
        memo.set(obj, null);
        return null;
      }
      parts.push(elem);
    }
    parts.push(']');
    active.delete(obj);
    const encoded = parts.join('');
    memo.set(obj, encoded);
    return encoded;
  }

  const proto = Object.getPrototypeOf(obj);
  if (
    (proto !== Object.prototype && proto !== null) ||
    Object.getOwnPropertySymbols(obj).length !== 0
  ) {
    memo.set(obj, null);
    return null;
  }

  active.add(obj);
  const keys = Object.keys(obj);
  const parts: string[] = [`${proto === null ? 'o' : '{'}${keys.length}:`];
  for (let i = 0; i < keys.length; i++) {
    const k = keys[i];
    const child = tryCanonicalizeValue(Reflect.get(obj, k), memo, active);
    if (child === null) {
      active.delete(obj);
      memo.set(obj, null);
      return null;
    }
    parts.push(`s${k.length}:${k}`, child);
  }
  parts.push('}');
  active.delete(obj);
  const encoded = parts.join('');
  memo.set(obj, encoded);
  return encoded;
}
