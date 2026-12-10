/* rslint-disable @typescript-eslint/no-unsafe-type-assertion */
/**
 * Bounded host ↔ worker rule-context interning helpers.
 *
 * Interns `(configKey, cwd, rules)` across worker slots while keeping per-file
 * `languageOptions` and `settings` on each file task message — matching Go's
 * `(configKey, cwd, rules)` batch grouping, avoiding host-side inspection of
 * per-file `globals` / `settings`, and preserving native `postMessage`
 * structured-clone isolation for per-file language options and settings.
 *
 * Runtime imports stay strictly free of the per-file lint pipeline so
 * `dist/eslint-plugin/host.js` remains lightweight.
 */

import { types as utilTypes } from 'node:util';

import type {
  LintFileRequest,
  RuleConfig,
} from './linter/ecma-language-plugin.js';
import { clonePlainTree, tryCanonicalizePlainTree } from './plain-tree.js';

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
 * Tasks created internally by `host.ts` (`createPluginLintHost`) from
 * `buildPluginLintTasks` are plain object literals never exposed to user code,
 * so they need no per-file top-level property-descriptor scan.
 */
const hostOwnedTasks = new WeakSet<LintTaskInput>();

export function markHostOwnedTasks(tasks: readonly LintTaskInput[]): void {
  for (let i = 0; i < tasks.length; i++) {
    hostOwnedTasks.add(tasks[i]);
  }
}

export function isHostOwnedTask(task: LintTaskInput): boolean {
  return hostOwnedTasks.has(task);
}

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
    return tryCanonicalizePlainTree(rules);
  } catch {
    return null;
  }
}

/**
 * Create an owned deep snapshot of `rules` that already passed
 * `tryCanonicalizeRules`. Called ONLY on a `hostContexts` cache miss so warm
 * cache hits allocate zero rule-option clones.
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
