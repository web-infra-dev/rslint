/* rslint-disable @typescript-eslint/no-unsafe-type-assertion */
/**
 * Bounded host ↔ worker rule-context interning helpers.
 *
 * Interns `(configKey, cwd, rules)` across worker slots at task dispatch time
 * while keeping per-file `languageOptions` and `settings` on each file task
 * message — matching Go's `(configKey, cwd, rules)` batch grouping, avoiding
 * host-side inspection of per-file `globals` / `settings`, and preserving
 * native `postMessage` structured-clone isolation for per-file language options
 * and settings.
 *
 * Runtime imports stay strictly free of the per-file lint pipeline so
 * `dist/eslint-plugin/host.js` remains lightweight.
 */

import { types as utilTypes } from 'node:util';

import type {
  LintFileRequest,
  RuleConfig,
} from './linter/ecma-language-plugin.js';

export type LintTaskInput = Omit<LintFileRequest, 'cancelFlag'>;

/** Max distinct rule contexts retained on the host `WorkerPool`. */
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

/** Shared rule-context payload attached inline on the first task for a `contextId` to a worker slot. */
export interface WireTaskContext {
  readonly contextId: number;
  readonly configKey?: string;
  readonly cwd?: string;
  readonly rules: Record<string, RuleConfig>;
}

export interface HostContextEntry {
  readonly canonicalKey: string;
  readonly wire: WireTaskContext;
}

/**
 * Per-batch rule-interning handle attached ONLY to Go↔Node IPC-decoded batches
 * (`CliPluginLintHost.lintIpc`), where rule and file configurations come from
 * freshly decoded JSON owned exclusively by the IPC adapter (never sharing JS
 * object references across `settings` and `rules`, and never mutated mid-batch
 * by external JS callers).
 *
 * Public `WorkerPool.lintBatch` and `createPluginLintHost().lint` tasks carry
 * no handle and always use whole-task native `postMessage` structured cloning.
 */
export interface IpcBatchRulesHandle {
  readonly trustedTaskShape: boolean;
  hasRulesKey: boolean;
  rulesRef: unknown;
  rulesPart: string | null;
  hasLast: boolean;
  lastConfigKey: string;
  lastCwd: string | undefined;
  lastRulesRef: unknown;
  lastEntry: HostContextEntry | undefined;
}

const ipcBatchHandles = new WeakMap<LintTaskInput, IpcBatchRulesHandle>();

export function tagIpcOwnedBatchTasks(
  tasks: readonly LintTaskInput[],
  trustedTaskShape = false,
): void {
  const handle: IpcBatchRulesHandle = {
    trustedTaskShape,
    hasRulesKey: false,
    rulesRef: undefined,
    rulesPart: null,
    hasLast: false,
    lastConfigKey: '',
    lastCwd: undefined,
    lastRulesRef: undefined,
    lastEntry: undefined,
  };
  for (let i = 0; i < tasks.length; i++) {
    ipcBatchHandles.set(tasks[i], handle);
  }
}

export function getIpcBatchRulesHandle(
  task: LintTaskInput,
): IpcBatchRulesHandle | undefined {
  return typeof task === 'object' && task !== null
    ? ipcBatchHandles.get(task)
    : undefined;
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
  if (typeof task !== 'object' || task === null) return false;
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
 * Verify `obj` is an unmodified `RegExp` instance whose sole own property is
 * the writable data property `lastIndex === 0` (no `Symbol` keys, no custom
 * prototype, and no own getters/properties shadowing `RegExp.prototype` flags
 * such as `global` or `sticky`). Never invokes user getters.
 */
function isPlainZeroIndexRegExp(obj: RegExp): boolean {
  if (
    Object.getPrototypeOf(obj) !== RegExp.prototype ||
    Object.getOwnPropertySymbols(obj).length !== 0
  ) {
    return false;
  }
  const names = Object.getOwnPropertyNames(obj);
  if (names.length !== 1 || names[0] !== 'lastIndex') {
    return false;
  }
  const lastIndexDesc = Object.getOwnPropertyDescriptor(obj, 'lastIndex');
  return (
    lastIndexDesc !== undefined &&
    lastIndexDesc.get === undefined &&
    lastIndexDesc.set === undefined &&
    lastIndexDesc.writable === true &&
    lastIndexDesc.value === 0
  );
}

function tryCanonicalizePlainTree(
  value: unknown,
  seen: Set<object>,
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
    return null;
  }

  const obj: object = value;
  if (utilTypes.isProxy(obj)) return null;
  if (seen.has(obj)) return null;
  seen.add(obj);

  if (obj instanceof RegExp) {
    if (!isPlainZeroIndexRegExp(obj)) {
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
      const elem = tryCanonicalizePlainTree(desc.value, seen);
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
    const child = tryCanonicalizePlainTree(desc.value, seen);
    if (child === null) return null;
    parts.push(`s${k.length}:${k}`, child);
  }
  parts.push('}');
  return parts.join('');
}

function clonePlainTree<T>(value: T): T {
  if (value === null || typeof value !== 'object') return value;
  if (value instanceof RegExp) {
    return new RegExp(value.source, value.flags) as unknown as T;
  }
  if (Array.isArray(value)) {
    const out = new Array<unknown>(value.length);
    for (let i = 0; i < value.length; i++) {
      out[i] = clonePlainTree(value[i]);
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
    const cloned = clonePlainTree((value as Record<string, unknown>)[k]);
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

/**
 * Compute a collision-free canonical key for `rules` without cloning or
 * invoking any user getters. Returns `null` if `rules` contains any non-plain,
 * aliased, accessor-backed, or unserializable value.
 */
export function tryCanonicalizeRules(rules: unknown): string | null {
  try {
    if (
      typeof rules !== 'object' ||
      rules === null ||
      Array.isArray(rules) ||
      rules instanceof RegExp
    ) {
      return null;
    }
    return tryCanonicalizePlainTree(rules, new Set<object>());
  } catch {
    return null;
  }
}

/**
 * Create an owned deep snapshot of `rules` in the same synchronous turn after
 * `tryCanonicalizeRules` succeeds. Called ONLY on a `hostContexts` cache miss
 * so warm cache hits allocate zero rule-option clones.
 */
export function cloneValidatedRules(
  rules: Record<string, RuleConfig>,
): Record<string, RuleConfig> {
  return clonePlainTree(rules);
}

export function encodeInternedContextKey(
  configKey: string,
  cwd: string | undefined,
  rulesPart: string,
): string {
  const cwdPart = cwd === undefined ? 'u' : `s${cwd.length}:${cwd}`;
  return `s${configKey.length}:${configKey}|${cwdPart}|${rulesPart}`;
}
