/* rslint-disable @typescript-eslint/no-unsafe-type-assertion */
/**
 * WorkerPool: warm a small set of worker_threads, then grow up to the worker
 * limit as lint tasks queue behind busy workers. Survives
 * worker crashes by respawning (capped retries) and failing the affected
 * in-flight tasks. Honors `--singleThreaded` (workerCount=1) and supports
 * cooperative cancellation via the SAB-backed cancel-flag pool.
 *
 * Lifecycle:
 *
 *   const pool = new WorkerPool({...})
 *   await pool.init()                       // waits for the warm workers
 *   const results = await pool.lintBatch(tasks)
 *   pool.cancel(taskId)                     // optional, mid-flight
 *   await pool.shutdown()                   // graceful drain + worker exit
 *
 * Failure isolation — each class of failure is contained at the smallest
 * scope it can be, so a per-file rule throw doesn't take down a worker
 * and a worker crash doesn't take down the pool:
 *
 *   - **Plugin import / init fails or hangs**
 *       init() rejects with the worker's reported message and
 *       terminates any surviving workers.
 *   - **Listener throws on a node**
 *       caught inside the worker (ecma-language-plugin), surfaced in
 *       result.ruleErrors; not a pool concern.
 *   - **Frame decoding fails for one file**
 *       result.parseError set; lintBatch continues with other files.
 *   - **Per-task timeout (default 30s)**
 *       terminate the worker, respawn, mark only that task as plugin-lint-failed.
 *   - **Worker thread crashes**
 *       all in-flight tasks on that worker are rejected with
 *       {parseError: 'worker_crashed'}; pool respawns up to retryCap.
 */

import { Worker, type WorkerOptions } from 'node:worker_threads';
import { fileURLToPath } from 'node:url';
import { StringDecoder } from 'node:string_decoder';
import os from 'node:os';

import { CancelFlagPool } from './cancel-flag.js';
import type {
  CompactFileLintInput,
  LintFileRequest,
  LintFileResult,
} from './linter/ecma-language-plugin.js';
import type { ConfigDescriptor } from './types.js';
import type { OpenTypeServiceBridge } from './plugin/type-service-protocol.js';
import type { RpcHostChannel, WorkerRpcDescriptor } from '../native/types.js';
import {
  HostTypeBridge,
  type InternalWorkerTypeTransport,
  type WorkerTypeTransport,
} from './type-service-bridge.js';
import {
  getInternedEnvKey,
  hasMarkedOwnedFrameBuffers,
  takeTransferableFrameBuffer,
} from './plugin/attachments.js';

function takeTransferableTaskFrame(task: LintTask): ArrayBuffer | undefined {
  if (!hasMarkedOwnedFrameBuffers()) return undefined;
  // Inspect own data descriptor without invoking any caller-defined getter on
  // public tasks (so side-effecting getters still execute exactly once during
  // structured clone).
  const desc = Object.getOwnPropertyDescriptor(task, 'frame');
  if (!desc || !('value' in desc)) return undefined;
  return takeTransferableFrameBuffer(desc.value);
}

interface MaterializedTask {
  readonly payload: LintTask;
  readonly filePath: string;
  readonly configKey: string;
  readonly typeSession?: string;
  readonly checkerSession?: string;
  readonly metadataErrorMessage?: string;
}

function formatThrownErrorMessage(err: unknown): string {
  return err instanceof Error ? err.message : String(err);
}

function findPropertyDescriptor(
  obj: object,
  key: string,
): PropertyDescriptor | undefined {
  let cur: object | null = obj;
  while (cur !== null && cur !== Object.prototype) {
    const desc = Object.getOwnPropertyDescriptor(cur, key);
    if (desc !== undefined) return desc;
    cur = Object.getPrototypeOf(cur) as object | null;
  }
  return undefined;
}

function makeDataDescriptor(
  value: unknown,
  sourceDesc: PropertyDescriptor | undefined,
): PropertyDescriptor {
  return {
    value,
    enumerable: sourceDesc ? sourceDesc.enumerable !== false : true,
    writable: true,
    configurable: true,
  };
}

function cloneWithOverrides<T extends object>(
  obj: T,
  overrides: PropertyDescriptorMap,
): T {
  const descriptors: PropertyDescriptorMap = Object.getOwnPropertyDescriptors(
    obj as object,
  );
  for (const key of Object.keys(overrides)) {
    descriptors[key] = overrides[key];
  }
  return Object.create(
    Object.getPrototypeOf(obj) as object | null,
    descriptors,
  ) as T;
}

/**
 * Inspect task metadata (`filePath`, `configKey`, `typeServices.session`,
 * `typeServices.syntaxOnly`) once at enqueue time.
 *
 * - Plain tasks (data descriptors only — the common fast path): zero cloning,
 *   zero extra object copies, `payload === task`.
 * - Accessor-backed tasks: each getter is evaluated at most once inside a
 *   guarded `try/catch`, and a descriptor-preserving shallow clone replaces
 *   only the resolved accessor properties with plain data descriptors so host
 *   tracking (`retireTypeServices`, bridge session checks, worker selection,
 *   lazy-config timeout budget) and `postMessage` always observe the exact
 *   same value without invoking any getter twice or touching unrelated getters.
 */
function materializeTaskMetadata(task: LintTask): MaterializedTask {
  let taskOverrides: Record<string, PropertyDescriptor> | undefined;

  // 1. filePath
  const filePathDesc = findPropertyDescriptor(task, 'filePath');
  let filePath = '';
  if (filePathDesc !== undefined) {
    if ('value' in filePathDesc) {
      if (typeof filePathDesc.value === 'string') {
        filePath = filePathDesc.value;
      }
    } else {
      try {
        const rawFilePath: unknown = task.filePath;
        if (typeof rawFilePath === 'string') {
          filePath = rawFilePath;
        }
        (taskOverrides ??= {}).filePath = makeDataDescriptor(
          rawFilePath,
          filePathDesc,
        );
      } catch (err) {
        return {
          payload: task,
          filePath: '',
          configKey: '',
          metadataErrorMessage: formatThrownErrorMessage(err),
        };
      }
    }
  }

  // 2. configKey
  const configKeyDesc = findPropertyDescriptor(task, 'configKey');
  let configKey = '';
  if (configKeyDesc !== undefined) {
    if ('value' in configKeyDesc) {
      if (typeof configKeyDesc.value === 'string') {
        configKey = configKeyDesc.value;
      }
    } else {
      try {
        const rawConfigKey: unknown = task.configKey;
        if (typeof rawConfigKey === 'string') {
          configKey = rawConfigKey;
        }
        (taskOverrides ??= {}).configKey = makeDataDescriptor(
          rawConfigKey,
          configKeyDesc,
        );
      } catch (err) {
        return {
          payload: task,
          filePath,
          configKey: '',
          metadataErrorMessage: formatThrownErrorMessage(err),
        };
      }
    }
  }

  // 3. typeServices (and nested session / syntaxOnly)
  const typeServicesDesc = findPropertyDescriptor(task, 'typeServices');
  let typeSession: string | undefined;
  let checkerSession: string | undefined;
  if (typeServicesDesc !== undefined) {
    let rawTypeServices: unknown;
    let typeServicesWasAccessor = false;
    if ('value' in typeServicesDesc) {
      rawTypeServices = typeServicesDesc.value;
    } else {
      typeServicesWasAccessor = true;
      try {
        rawTypeServices = task.typeServices;
      } catch (err) {
        return {
          payload: task,
          filePath,
          configKey,
          metadataErrorMessage: formatThrownErrorMessage(err),
        };
      }
    }

    let finalTypeServices = rawTypeServices;
    if (rawTypeServices !== null && typeof rawTypeServices === 'object') {
      let tsOverrides: Record<string, PropertyDescriptor> | undefined;

      const sessionDesc = findPropertyDescriptor(rawTypeServices, 'session');
      if (sessionDesc !== undefined) {
        if ('value' in sessionDesc) {
          if (typeof sessionDesc.value === 'string') {
            typeSession = sessionDesc.value;
          }
        } else {
          try {
            const rawSession: unknown = (
              rawTypeServices as { session?: unknown }
            ).session;
            if (typeof rawSession === 'string') {
              typeSession = rawSession;
            }
            (tsOverrides ??= {}).session = makeDataDescriptor(
              rawSession,
              sessionDesc,
            );
          } catch (err) {
            return {
              payload: task,
              filePath,
              configKey,
              metadataErrorMessage: formatThrownErrorMessage(err),
            };
          }
        }
      }

      const syntaxOnlyDesc = findPropertyDescriptor(
        rawTypeServices,
        'syntaxOnly',
      );
      let syntaxOnly = false;
      if (syntaxOnlyDesc !== undefined) {
        if ('value' in syntaxOnlyDesc) {
          syntaxOnly = syntaxOnlyDesc.value === true;
        } else {
          try {
            const rawSyntaxOnly: unknown = (
              rawTypeServices as { syntaxOnly?: unknown }
            ).syntaxOnly;
            syntaxOnly = rawSyntaxOnly === true;
            (tsOverrides ??= {}).syntaxOnly = makeDataDescriptor(
              rawSyntaxOnly,
              syntaxOnlyDesc,
            );
          } catch (err) {
            return {
              payload: task,
              filePath,
              configKey,
              metadataErrorMessage: formatThrownErrorMessage(err),
            };
          }
        }
      }

      if (typeSession !== undefined && !syntaxOnly) {
        checkerSession = typeSession;
      }

      if (tsOverrides !== undefined) {
        finalTypeServices = cloneWithOverrides(rawTypeServices, tsOverrides);
      }
    }

    if (typeServicesWasAccessor || finalTypeServices !== rawTypeServices) {
      (taskOverrides ??= {}).typeServices = makeDataDescriptor(
        finalTypeServices,
        typeServicesDesc,
      );
    }
  }

  const payload =
    taskOverrides !== undefined
      ? cloneWithOverrides(task, taskOverrides)
      : task;

  return {
    payload,
    filePath,
    configKey,
    typeSession,
    checkerSession,
  };
}

function readTaskFilePathSafely(task: LintTask | undefined): string {
  if (!task) return '';
  try {
    const value: unknown = task.filePath;
    return typeof value === 'string' ? value : '';
  } catch {
    return '';
  }
}

// ─── Configuration ─────────────────────────────────────────────────────

export interface WorkerPoolOptions {
  /**
   * Each user rslint config file passed directly to the worker; the
   * worker imports each one once at init via
   * `loadPluginsFromConfigs`, caches the resulting `LoadedPlugins` per
   * `configDirectory`, and per-file lint tasks pick the right one via
   * the task's `configKey`.
   *
   * Empty array means "no plugin work" — the pool spawns no workers
   * (`workerCount=0` fast path) and `lintBatch` short-circuits to
   * empty per-file results.
   */
  configs: ConfigDescriptor[];
  /** Maximum worker count, including workers starting up. Default min(6, availableParallelism()). */
  workerCount?: number;
  /**
   * Initial workers, capped by workerCount. Default 1 when workerCount is
   * omitted, or min(2, availableParallelism()) when workerCount is explicit.
   */
  warmupWorkerCount?: number;
  /** Per-task soft deadline (ms). Default 30_000. */
  taskTimeoutMs?: number;
  /** Worker init timeout (ms). Default 60_000. */
  workerInitTimeoutMs?: number;
  /** Max worker respawns per crashed worker before giving up. Default 3. */
  retryCap?: number;
  /** Hook called when a runner-side log is received (`console.*` from plugins / pool diagnostics). */
  onLog?: (rec: {
    level: string;
    source: 'plugin' | 'runner';
    text: string;
  }) => void;
}

/** A single task as the pool sees it; equivalent to LintFileRequest minus cancelFlag (pool injects). */
export type LintTask = Omit<LintFileRequest, 'cancelFlag'>;

// ─── Internal types ────────────────────────────────────────────────────

export type WorkerRuleSeed = Pick<LintTask, 'configKey' | 'cwd' | 'rules'>;

export type WorkerTask = {
  kind: 'task';
  taskId: number;
  cancelSlot: number;
} & (
  | { request: LintTask; contextId?: undefined }
  | {
      request: CompactFileLintInput;
      contextId: string;
      registerContext?: WorkerRuleSeed;
      languageOptionsId?: number;
      registerLanguageOptions?: LintTask['languageOptions'];
      settingsId?: number;
      registerSettings?: LintTask['settings'];
    }
);

const MAX_INTERNED_ENV_SLOTS = 32;

interface InternedSlotPlan {
  readonly id: number;
  readonly register: boolean;
  readonly evictedKey?: string;
}

function planInternedSlot(
  cache: Map<string, number>,
  key: string,
): InternedSlotPlan {
  const existing = cache.get(key);
  if (existing !== undefined) {
    return { id: existing, register: false };
  }
  if (cache.size < MAX_INTERNED_ENV_SLOTS) {
    return { id: cache.size, register: true };
  }
  const oldest = cache.entries().next().value!;
  return { id: oldest[1], register: true, evictedKey: oldest[0] };
}

function commitInternedSlot(
  cache: Map<string, number>,
  key: string,
  plan: InternedSlotPlan,
): void {
  if (plan.evictedKey !== undefined) {
    cache.delete(plan.evictedKey);
  }
  cache.delete(key);
  cache.set(key, plan.id);
}

interface WorkerSlot {
  id: number;
  worker: Worker;
  ready: boolean;
  /** True for multi-config expansion workers that verify fingerprints eagerly
   *  but import each config directory lazily on first dispatched task. */
  lazyConfigs?: boolean;
  /** Config directory keys already imported in this worker thread. */
  loadedConfigKeys: Set<string>;
  /**
   * Set to `true` by the `'exit'` handler once the worker thread has
   * fully torn down. `shutdown()` skips waiting on these — the 'exit'
   * event already fired so `once('exit')` would never resolve and the
   * 5s `terminate()` fallback would be the only thing that frees the
   * promise.
   */
  exited: boolean;
  /**
   * `true` between the `spawnWorker(slot.id)` call in the exit handler
   * and that promise settling. `drainQueueIfAllSlotsDegraded` treats
   * a respawning slot as potentially-recoverable, so a transient
   * `ready=false` window during respawn doesn't trigger the terminal
   * `pool_degraded` drain. Without this, a multi-worker pool where
   * slot A's respawn rejects while slot B is mid-respawn would mis-
   * drain the queue even though B is about to come back online.
   */
  respawning: boolean;
  /** Tasks currently dispatched to this worker, by taskId. */
  inflight: Map<number, PendingTask>;
  /** Total replacement attempts charged to this worker slot against retryCap. */
  crashCount: number;
  /** Set when this slot's most recent replacement rejected while crashCount < retryCap,
   *  so a later recovery attempt can retry replacing this slot within retryCap. */
  respawnFailed?: boolean;
  /** Batch wave at which this slot was synchronously condemned (timeout / dead
   *  postMessage), before its async 'exit' event fires. */
  condemnedAtWave?: number;
  typeSessions: Set<string>;
  /** The last native rule plan successfully sent to this worker. */
  ruleContextId?: string;
  /** Bounded LRU of interned `languageOptions` keys -> slot IDs on this worker. */
  internedLanguageOptions?: Map<string, number>;
  /** Bounded LRU of interned `settings` keys -> slot IDs on this worker. */
  internedSettings?: Map<string, number>;
  /** Persistent synchronous type-service channel owned by this worker. */
  typeBridge?: HostTypeBridge;
  /** Optional leased shared-memory RPC slot for direct Worker↔Go queries. */
  rpc?: WorkerRpcDescriptor;
}

interface PendingTask {
  taskId: number;
  filePath: string;
  cancelSlot: number;
  resolve: (r: LintFileResult) => void;
  /** Monotonic `performance.now()` deadline when this task times out. */
  deadline: number;
  /** Configured timeout duration (ms) for the active phase. */
  timeoutMs: number;
  /** Active timeout phase: lazy config import vs task lint execution. */
  timeoutPhase: 'init' | 'task';
  /** True while an expansion worker is lazily importing this task's config under workerInitTimeoutMs. */
  awaitingConfigLoad?: boolean;
  cancelled: boolean;
  typeServices?: InternalWorkerTypeTransport;
  typeSession?: string;
  checkerSession?: string;
  wave: number;
  measureEpoch: number;
  measureStart: number;
  measureEnd: number;
  waveReleased: boolean;
}

// ─── Implementation ────────────────────────────────────────────────────

/**
 * Worker entry (`lint-worker.js`) path.
 *
 * Production: this module is bundled into `dist/eslint-plugin/host.js` and
 * `dist/eslint-plugin/index.js`. Both resolve the sibling `./lint-worker.js`
 * relative to `import.meta.url`, independently of the caller's cwd.
 *
 * Tests / dev: this runs from `src/eslint-plugin/*.ts` (rstest transforms it on
 * the fly), but `worker_threads` can't execute TypeScript — it needs the built
 * `.js`. The rstest setup file calls `setWorkerEntryForTests()` to point at the
 * rslib output. (Run `pnpm build` once before testing.)
 */
let testWorkerEntry: string | undefined;

/**
 * Test-only override for the worker entry path. The source-run tests (rstest)
 * can't load this module's `.ts` siblings in a worker thread, so the rstest
 * setup file points this at the built `dist/eslint-plugin/lint-worker.js`. Not
 * re-exported from the package entry — production never calls it and always
 * resolves the bundled sibling below.
 */
export function setWorkerEntryForTests(path: string): void {
  testWorkerEntry = path;
}

const resolveWorkerFile = (): string =>
  testWorkerEntry ??
  fileURLToPath(
    new URL(/* rspackIgnore: true */ './lint-worker.js', import.meta.url),
  );

/**
 * Grace period to wait for a worker to exit on its own before forcing
 * `terminate()`. Shared by `shutdown()` (after a cooperative
 * `{kind:'shutdown'}` message) and the init-error path (the worker
 * self-exits via `process.exitCode = 1`). Forcing `terminate()` only as
 * a fallback avoids racing the worker's own native / stdio teardown —
 * see the native-abort note on `terminateWorker`.
 */
const WORKER_EXIT_GRACE_MS = 5_000;

/**
 * Terminate a worker, closing its piped stdout/stderr FIRST.
 *
 * Mitigates a windows-latest-only crash: `worker.terminate()` abruptly
 * kills the thread while its stdio named pipes are still live, and
 * libuv's concurrent pipe teardown during that kill can fault BELOW the
 * JS layer (a native abort — rstest's forked test child intercepts
 * `uncaughtException` / `unhandledRejection` / `process.exit`, so the
 * only way that child can "exit unexpectedly" is a native fault). It
 * surfaced only in the high-terminate-churn `worker-pool-e2e` suite.
 * Closing our read end first makes the pipe teardown deterministic and
 * removes that race — and is sound teardown hygiene on every platform.
 * Trailing worker output is intentionally dropped (the worker is being
 * killed); `destroy()` errors are swallowed by the `ignorePipeError`
 * listeners wired in `spawnWorker`. Returns `terminate()`'s promise so
 * callers can chain `.then` / `.catch` / `.finally` unchanged.
 */
async function terminateWorker(worker: Worker): Promise<number> {
  worker.stdout?.destroy();
  worker.stderr?.destroy();
  return worker.terminate();
}

/**
 * A task that has been received by `lintBatch` but not yet posted to a
 * worker. Each `QueuedTask` gets a `taskId` + `cancelSlot` allocated
 * up-front (so callers can use `cancelTask(taskId)` before the task
 * ever reaches a worker). The pool drains this queue via `kickQueue`:
 * each idle worker takes one queued task, moves it into `slot.inflight`
 * via `dispatchToWorker`, and only THEN does its 30 s timer start —
 * so backlog wait time doesn't count against the per-task timeout.
 */
interface QueuedTask {
  task: LintTask;
  filePath: string;
  configKey: string;
  typeSession?: string;
  checkerSession?: string;
  metadataErrorMessage?: string;
  ruleContextId?: string;
  taskId: number;
  cancelSlot: number;
  resolve: (r: LintFileResult) => void;
  typeServices?: InternalWorkerTypeTransport;
  /** Set by `cancelTask` when the task is cancelled while still in
   *  the queue (not yet dispatched). `kickQueue` skips cancelled
   *  entries and resolves them as cancelled without ever posting to
   *  a worker. */
  cancelled: boolean;
  wave: number;
  measureEpoch: number;
  measureStart: number;
  measureEnd: number;
  waveReleased: boolean;
}

/**
 * Head-index FIFO deque for queued lint tasks.
 *
 * Replaces `Array.prototype.shift()` (O(Q) per dequeue) with O(1) amortized
 * enqueue/dequeue, releasing references immediately as the head advances and
 * compacting when empty or half-consumed. Mid-queue removals shift whichever
 * half is smaller so bounded prefix scans (<= 256) never move a large tail.
 */
class PendingTaskDeque {
  private items: Array<QueuedTask | undefined> = [];
  private head = 0;
  private tail = 0;

  get length(): number {
    return this.tail - this.head;
  }

  push(...items: QueuedTask[]): number {
    for (let i = 0; i < items.length; i++) {
      this.items[this.tail++] = items[i];
    }
    return this.tail - this.head;
  }

  peek(): QueuedTask | undefined {
    return this.head < this.tail ? this.items[this.head] : undefined;
  }

  at(offset: number): QueuedTask | undefined {
    const idx = this.head + offset;
    return offset >= 0 && idx < this.tail ? this.items[idx] : undefined;
  }

  shift(): QueuedTask | undefined {
    if (this.head >= this.tail) return undefined;
    const item = this.items[this.head];
    this.items[this.head++] = undefined;
    this.maybeCompact();
    return item;
  }

  removeAt(offset: number): QueuedTask | undefined {
    const len = this.tail - this.head;
    if (offset < 0 || offset >= len) return undefined;
    if (offset === 0) return this.shift();
    const target = this.head + offset;
    const item = this.items[target];
    if (offset < len >> 1) {
      for (let i = target; i > this.head; i--) {
        this.items[i] = this.items[i - 1];
      }
      this.items[this.head++] = undefined;
    } else {
      const last = this.tail - 1;
      for (let i = target; i < last; i++) {
        this.items[i] = this.items[i + 1];
      }
      this.tail = last;
      this.items.length = last;
    }
    this.maybeCompact();
    return item;
  }

  removeByTaskId(taskId: number): QueuedTask | undefined {
    for (let i = this.head; i < this.tail; i++) {
      if (this.items[i]!.taskId === taskId) {
        return this.removeAt(i - this.head);
      }
    }
    return undefined;
  }

  extractMatching(predicate: (q: QueuedTask) => boolean): QueuedTask[] {
    const removed: QueuedTask[] = [];
    if (this.head >= this.tail) return removed;
    let write = 0;
    for (let i = this.head; i < this.tail; i++) {
      const item = this.items[i]!;
      if (predicate(item)) {
        removed.push(item);
      } else {
        this.items[write++] = item;
      }
    }
    this.items.length = write;
    this.head = 0;
    this.tail = write;
    return removed;
  }

  clear(): void {
    this.head = 0;
    this.tail = 0;
    this.items.length = 0;
  }

  *[Symbol.iterator](): IterableIterator<QueuedTask> {
    for (let i = this.head; i < this.tail; i++) {
      yield this.items[i]!;
    }
  }

  private maybeCompact(): void {
    const len = this.tail - this.head;
    if (len === 0) {
      this.head = 0;
      this.tail = 0;
      this.items.length = 0;
      return;
    }
    if (this.head >= 64 && this.head * 2 >= this.tail) {
      for (let i = 0; i < len; i++) {
        this.items[i] = this.items[this.head + i];
      }
      this.items.length = len;
      this.head = 0;
      this.tail = len;
    }
  }
}

interface WaveState {
  active: number;
  settledUncancelled: boolean;
  epoch: number;
  congestionIdx?: number;
}

const CONGESTION_INF = 0x3fff_ffff;
const EMPTY_INT32 = new Int32Array(0);
const EMPTY_UINT32 = new Uint32Array(0);

function lowerBound(ids: Uint32Array, len: number, target: number): number {
  let lo = 0;
  let hi = len;
  while (lo < hi) {
    const mid = (lo + hi) >>> 1;
    if (ids[mid] < target) {
      lo = mid + 1;
    } else {
      hi = mid;
    }
  }
  return lo;
}

/**
 * Bounded O(log W) range-decrement / min-query segment tree over congested
 * measurements in the current busy epoch. Stores only primitive typed arrays
 * (zero batch-object or JS-array references), tracks live mutable leaves in a
 * binary-indexed tree (`mutableBit`) so cleared slots never mask compaction, and
 * coordinate-compresses settled records outside live tasks' `[measureStart,
 * measureEnd)` intervals into `leadingPinned` / `trailingPinned` / merged
 * interior leaf counts (`CONGESTION_INF + count`).
 */
class CongestionTracker {
  private nextLogical = 0;
  private physLen = 0;
  private popCursor = 0;
  private leadingPinned = 0;
  private trailingPinned = 0;
  private leafCap = 0;
  private logicalIds = EMPTY_UINT32;
  private minTree = EMPTY_INT32;
  private addTree = EMPTY_INT32;
  private mutableBit = EMPTY_INT32;

  get size(): number {
    return this.nextLogical;
  }

  get retainedSlots(): number {
    return this.physLen;
  }

  get byteLength(): number {
    return (
      this.minTree.byteLength +
      this.addTree.byteLength +
      this.mutableBit.byteLength +
      this.logicalIds.byteLength
    );
  }

  get hasState(): boolean {
    return (
      this.physLen > 0 ||
      this.leadingPinned > 0 ||
      this.trailingPinned > 0 ||
      this.leafCap > 0
    );
  }

  reset(): void {
    this.nextLogical = 0;
    this.physLen = 0;
    this.popCursor = 0;
    this.leadingPinned = 0;
    this.trailingPinned = 0;
    if (this.leafCap === 0) return;
    this.leafCap = 0;
    this.logicalIds = EMPTY_UINT32;
    this.minTree = EMPTY_INT32;
    this.addTree = EMPTY_INT32;
    this.mutableBit = EMPTY_INT32;
  }

  append(overflow: number): number {
    while (this.trailingPinned > 0) {
      const mergedCount = Math.min(CONGESTION_INF, this.trailingPinned);
      const runIdx = this.physLen++;
      if (runIdx >= this.leafCap) {
        this.grow(runIdx + 1);
      }
      this.logicalIds[runIdx] = this.nextLogical - 1;
      this.setLeaf(
        1,
        0,
        this.leafCap - 1,
        runIdx,
        CONGESTION_INF + mergedCount,
      );
      this.trailingPinned -= mergedCount;
    }
    const logicalIdx = this.nextLogical++;
    const physIdx = this.physLen++;
    if (physIdx >= this.leafCap) {
      this.grow(physIdx + 1);
    }
    this.logicalIds[physIdx] = logicalIdx;
    this.setLeaf(1, 0, this.leafCap - 1, physIdx, overflow);
    this.bitAdd(physIdx, 1);
    return logicalIdx;
  }

  retire(logicalIdx: number): boolean {
    if (this.physLen === 0 || this.leafCap === 0) return false;
    const physIdx = lowerBound(this.logicalIds, this.physLen, logicalIdx);
    if (physIdx >= this.physLen || this.logicalIds[physIdx] !== logicalIdx) {
      return false;
    }
    return this.clearLeafIfActive(1, 0, this.leafCap - 1, physIdx);
  }

  decrementRange(logicalLeft: number, logicalRightExclusive: number): number {
    if (
      logicalLeft >= logicalRightExclusive ||
      this.physLen === 0 ||
      this.leafCap === 0 ||
      this.minTree[1] >= CONGESTION_INF
    ) {
      return 0;
    }
    const left = lowerBound(this.logicalIds, this.physLen, logicalLeft);
    const right =
      lowerBound(this.logicalIds, this.physLen, logicalRightExclusive) - 1;
    if (left > right) return 0;
    this.updateRange(1, 0, this.leafCap - 1, left, right, -1);
    let cleared = 0;
    while (this.minTree[1] <= 0) {
      this.popNonPositive(1, 0, this.leafCap - 1);
      cleared++;
    }
    return cleared;
  }

  popOldestActive(count: number): number {
    let popped = 0;
    if (this.leadingPinned > 0 && popped < count) {
      const take = Math.min(count - popped, this.leadingPinned);
      this.leadingPinned -= take;
      popped += take;
    }
    while (popped < count && this.popCursor < this.physLen) {
      const leafNode = this.leafCap + this.popCursor;
      const raw = this.minTree[leafNode];
      if (raw === CONGESTION_INF) {
        this.popCursor++;
        continue;
      }
      if (raw > CONGESTION_INF) {
        const avail = raw - CONGESTION_INF;
        const take = Math.min(count - popped, avail);
        this.minTree[leafNode] = CONGESTION_INF + (avail - take);
        popped += take;
        if (avail === take) {
          this.popCursor++;
        }
        continue;
      }
      this.clearLeafIfActive(1, 0, this.leafCap - 1, this.popCursor);
      this.popCursor++;
      popped++;
    }
    if (this.trailingPinned > 0 && popped < count) {
      const take = Math.min(count - popped, this.trailingPinned);
      this.trailingPinned -= take;
      popped += take;
    }
    return popped;
  }

  countMutableSlots(
    queueMinStart: number,
    inflightIntervals: ReadonlyArray<readonly [number, number]>,
    pinnedPoints: readonly number[],
  ): number {
    if (this.physLen === 0 || this.leafCap === 0) return 0;
    const queueSplit = lowerBound(this.logicalIds, this.physLen, queueMinStart);
    let count = this.bitRangeSum(queueSplit, this.physLen);
    if (queueSplit === 0) return count;

    const ranges: Array<[number, number]> = [];
    for (const [l, r] of inflightIntervals) {
      const end = Math.min(r, queueMinStart);
      if (l < end) {
        ranges.push([l, end]);
      }
    }
    for (const pt of pinnedPoints) {
      if (pt < queueMinStart) {
        ranges.push([pt, pt + 1]);
      }
    }
    if (ranges.length === 0) return count;
    ranges.sort((a, b) => a[0] - b[0]);
    let curL = ranges[0][0];
    let curR = ranges[0][1];
    for (let i = 1; i < ranges.length; i++) {
      const [nl, nr] = ranges[i];
      if (nl <= curR) {
        if (nr > curR) curR = nr;
      } else {
        count += this.bitRangeSum(
          lowerBound(this.logicalIds, queueSplit, curL),
          lowerBound(this.logicalIds, queueSplit, curR),
        );
        curL = nl;
        curR = nr;
      }
    }
    count += this.bitRangeSum(
      lowerBound(this.logicalIds, queueSplit, curL),
      lowerBound(this.logicalIds, queueSplit, curR),
    );
    return count;
  }

  compact(
    queueMinStart: number,
    inflightIntervals: ReadonlyArray<readonly [number, number]>,
    pinnedPoints: readonly number[],
  ): void {
    if (this.physLen === 0 || this.leafCap === 0) return;
    const vals = new Int32Array(this.physLen);
    const counts = new Int32Array(this.physLen);
    this.collectLeaves(1, 0, this.leafCap - 1, 0, this.physLen, vals, counts);

    const isMutableId = (id: number): boolean => {
      if (id >= queueMinStart) return true;
      for (const [l, r] of inflightIntervals) {
        if (id >= l && id < r) return true;
      }
      for (const pt of pinnedPoints) {
        if (id === pt) return true;
      }
      return false;
    };

    const nextIds = new Uint32Array(this.physLen);
    const nextVals = new Int32Array(this.physLen);
    const nextCounts = new Int32Array(this.physLen);
    let keepLen = 0;
    let pendingImmutableCount = 0;
    let pendingImmutableId = 0;
    let seenMutable = false;

    for (let i = 0; i < this.physLen; i++) {
      const c = counts[i];
      if (c <= 0) continue;
      const id = this.logicalIds[i];
      const v = vals[i];
      if (v < CONGESTION_INF && isMutableId(id)) {
        if (pendingImmutableCount > 0) {
          if (!seenMutable) {
            this.leadingPinned += pendingImmutableCount;
          } else {
            nextIds[keepLen] = pendingImmutableId;
            nextVals[keepLen] = CONGESTION_INF;
            nextCounts[keepLen] = pendingImmutableCount;
            keepLen++;
          }
          pendingImmutableCount = 0;
        }
        seenMutable = true;
        nextIds[keepLen] = id;
        nextVals[keepLen] = v;
        nextCounts[keepLen] = 1;
        keepLen++;
      } else {
        if (pendingImmutableCount === 0) {
          pendingImmutableId = id;
        }
        pendingImmutableCount += c;
      }
    }

    if (pendingImmutableCount > 0) {
      if (!seenMutable) {
        this.leadingPinned += pendingImmutableCount + this.trailingPinned;
        this.trailingPinned = 0;
      } else {
        this.trailingPinned += pendingImmutableCount;
      }
    }

    this.physLen = keepLen;
    this.popCursor = 0;
    if (keepLen === 0) {
      this.leafCap = 0;
      this.logicalIds = EMPTY_UINT32;
      this.minTree = EMPTY_INT32;
      this.addTree = EMPTY_INT32;
      this.mutableBit = EMPTY_INT32;
      return;
    }
    let nextCap = 16;
    while (nextCap < keepLen) {
      nextCap <<= 1;
    }
    this.rebuildTrees(nextCap, keepLen, nextIds, nextVals, nextCounts);
  }

  private grow(needed: number): void {
    const prevCap = this.leafCap;
    const existingCount = needed - 1;
    let nextCap = Math.max(16, prevCap);
    while (nextCap < needed) {
      nextCap <<= 1;
    }
    const prevValues = new Int32Array(existingCount);
    const prevCounts = new Int32Array(existingCount);
    if (existingCount > 0 && prevCap > 0) {
      this.collectLeaves(
        1,
        0,
        prevCap - 1,
        0,
        existingCount,
        prevValues,
        prevCounts,
      );
    }
    this.rebuildTrees(
      nextCap,
      existingCount,
      this.logicalIds,
      prevValues,
      prevCounts,
    );
  }

  private rebuildTrees(
    nextCap: number,
    count: number,
    srcIds: Uint32Array,
    srcVals: Int32Array,
    srcCounts: Int32Array,
  ): void {
    const reuse = nextCap === this.leafCap;
    const logicalIds = reuse ? this.logicalIds : new Uint32Array(nextCap);
    const minTree = reuse ? this.minTree : new Int32Array(nextCap << 1);
    const addTree = reuse ? this.addTree : new Int32Array(nextCap << 1);
    const mutableBit = reuse ? this.mutableBit : new Int32Array(nextCap);
    if (srcIds !== logicalIds && count > 0) {
      logicalIds.set(srcIds.subarray(0, count), 0);
    }
    if (count < nextCap) {
      logicalIds.fill(0, count);
    }
    minTree.fill(CONGESTION_INF);
    addTree.fill(0);
    mutableBit.fill(0);
    for (let i = 0; i < count; i++) {
      const c = srcCounts[i];
      if (c <= 0) {
        minTree[nextCap + i] = CONGESTION_INF;
      } else if (srcVals[i] >= CONGESTION_INF) {
        minTree[nextCap + i] = CONGESTION_INF + Math.min(CONGESTION_INF, c);
      } else {
        minTree[nextCap + i] = srcVals[i];
        mutableBit[i] = 1;
      }
    }
    for (let node = nextCap - 1; node >= 1; node--) {
      const l = minTree[node << 1];
      const r = minTree[(node << 1) | 1];
      const m = l < r ? l : r;
      minTree[node] = m >= CONGESTION_INF ? CONGESTION_INF : m;
    }
    for (let i = 0; i < nextCap; i++) {
      const parent = i | (i + 1);
      if (parent < nextCap) {
        mutableBit[parent] += mutableBit[i];
      }
    }
    this.leafCap = nextCap;
    this.logicalIds = logicalIds;
    this.minTree = minTree;
    this.addTree = addTree;
    this.mutableBit = mutableBit;
  }

  private bitAdd(idx: number, delta: number): void {
    for (let i = idx; i < this.leafCap; i |= i + 1) {
      this.mutableBit[i] += delta;
    }
  }

  private bitPrefixSum(endExclusive: number): number {
    let sum = 0;
    for (let i = endExclusive - 1; i >= 0; i = (i & (i + 1)) - 1) {
      sum += this.mutableBit[i];
    }
    return sum;
  }

  private bitRangeSum(leftInclusive: number, rightExclusive: number): number {
    if (leftInclusive >= rightExclusive) return 0;
    return this.bitPrefixSum(rightExclusive) - this.bitPrefixSum(leftInclusive);
  }

  private collectLeaves(
    node: number,
    l: number,
    r: number,
    accAdd: number,
    limit: number,
    outVals: Int32Array,
    outCounts: Int32Array,
  ): void {
    if (l >= limit) return;
    if (l === r) {
      const raw = this.minTree[node];
      if (raw >= CONGESTION_INF) {
        outVals[l] = CONGESTION_INF;
        outCounts[l] = raw - CONGESTION_INF;
      } else {
        outVals[l] = raw + accAdd;
        outCounts[l] = 1;
      }
      return;
    }
    const nextAdd = accAdd + this.addTree[node];
    const mid = (l + r) >> 1;
    this.collectLeaves(node << 1, l, mid, nextAdd, limit, outVals, outCounts);
    if (mid + 1 < limit) {
      this.collectLeaves(
        (node << 1) | 1,
        mid + 1,
        r,
        nextAdd,
        limit,
        outVals,
        outCounts,
      );
    }
  }

  private applyAdd(node: number, delta: number): void {
    if (this.minTree[node] >= CONGESTION_INF) return;
    this.minTree[node] += delta;
    this.addTree[node] += delta;
  }

  private pushDown(node: number): void {
    const tag = this.addTree[node];
    if (tag !== 0) {
      this.applyAdd(node << 1, tag);
      this.applyAdd((node << 1) | 1, tag);
      this.addTree[node] = 0;
    }
  }

  private pullUp(node: number): void {
    const l = this.minTree[node << 1];
    const r = this.minTree[(node << 1) | 1];
    const m = l < r ? l : r;
    this.minTree[node] = m >= CONGESTION_INF ? CONGESTION_INF : m;
  }

  private setLeaf(
    node: number,
    l: number,
    r: number,
    idx: number,
    val: number,
  ): void {
    if (l === r) {
      this.minTree[node] = val;
      this.addTree[node] = 0;
      return;
    }
    this.pushDown(node);
    const mid = (l + r) >> 1;
    if (idx <= mid) {
      this.setLeaf(node << 1, l, mid, idx, val);
    } else {
      this.setLeaf((node << 1) | 1, mid + 1, r, idx, val);
    }
    this.pullUp(node);
  }

  private clearLeafIfActive(
    node: number,
    l: number,
    r: number,
    idx: number,
  ): boolean {
    if (this.minTree[node] >= CONGESTION_INF) return false;
    if (l === r) {
      this.minTree[node] = CONGESTION_INF;
      this.addTree[node] = 0;
      this.bitAdd(l, -1);
      return true;
    }
    this.pushDown(node);
    const mid = (l + r) >> 1;
    const cleared =
      idx <= mid
        ? this.clearLeafIfActive(node << 1, l, mid, idx)
        : this.clearLeafIfActive((node << 1) | 1, mid + 1, r, idx);
    if (cleared) {
      this.pullUp(node);
    }
    return cleared;
  }

  private updateRange(
    node: number,
    l: number,
    r: number,
    ql: number,
    qr: number,
    delta: number,
  ): void {
    if (this.minTree[node] >= CONGESTION_INF) return;
    if (ql <= l && r <= qr) {
      this.applyAdd(node, delta);
      return;
    }
    this.pushDown(node);
    const mid = (l + r) >> 1;
    if (ql <= mid) {
      this.updateRange(node << 1, l, mid, ql, qr, delta);
    }
    if (qr > mid) {
      this.updateRange((node << 1) | 1, mid + 1, r, ql, qr, delta);
    }
    this.pullUp(node);
  }

  private popNonPositive(node: number, l: number, r: number): void {
    if (l === r) {
      this.minTree[node] = CONGESTION_INF;
      this.addTree[node] = 0;
      this.bitAdd(l, -1);
      return;
    }
    this.pushDown(node);
    const mid = (l + r) >> 1;
    if (this.minTree[node << 1] <= 0) {
      this.popNonPositive(node << 1, l, mid);
    } else {
      this.popNonPositive((node << 1) | 1, mid + 1, r);
    }
    this.pullUp(node);
  }
}

const workerPoolRpcChannels = new WeakMap<WorkerPool, RpcHostChannel>();
const workerPoolRpcAttachHooks = new WeakMap<WorkerPool, () => void>();
const nativeWorkerPools = new WeakSet<WorkerPool>();
let defaultWorkerPoolLintBatch: WorkerPool['lintBatch'] | undefined;

/**
 * Returns true when `pool` is a real `WorkerPool` instance whose `lintBatch`
 * method has not been overridden by a mock, spy, or subclass.
 */
export function canUseInternalLintBatch(pool: WorkerPool): boolean {
  return (
    nativeWorkerPools.has(pool) && pool.lintBatch === defaultWorkerPoolLintBatch
  );
}

/**
 * Internal helper that attaches an optional `RpcHostChannel` before or after
 * `init()` without altering the public `WorkerPool` / `WorkerPoolOptions`
 * `.d.ts` contract or bypassing module spies on `new WorkerPool(...)`.
 */
export function attachWorkerPoolRpc(
  pool: WorkerPool,
  rpcChannel?: RpcHostChannel,
): void {
  if (!rpcChannel) return;
  if (workerPoolRpcChannels.get(pool) === rpcChannel) return;
  workerPoolRpcChannels.set(pool, rpcChannel);
  workerPoolRpcAttachHooks.get(pool)?.();
}

function getRpcChannel(pool: WorkerPool): RpcHostChannel | undefined {
  return workerPoolRpcChannels.get(pool);
}

function abortSlotRpc(pool: WorkerPool, slot: WorkerSlot): void {
  if (slot.rpc) {
    getRpcChannel(pool)?.abortSlot(slot.rpc.slot);
  }
}

function releaseSlotRpc(pool: WorkerPool, slot: WorkerSlot): void {
  const rpc = slot.rpc;
  if (!rpc) return;
  slot.rpc = undefined;
  getRpcChannel(pool)?.releaseSlot(rpc.slot);
}

const DEFAULT_MAX_WORKERS = 6;

/**
 * Target live worker count for default adaptive pools, stepped by total
 * non-cancelled demand (inflight + queued). Small/medium thresholds (24 / 64 /
 * 96 / 160 = 0.75×, 2×, 3×, 5× of Go's 32-file pluginWindowFiles) keep single
 * small batches on 1 V8 isolate and medium runs within 1–4 workers, while
 * sustained high-backlog bursts up to Go's observation-wide dispatch ceiling
 * (dispatchConcurrency() * pluginWindowFiles = 7 * 32 = 224 tasks in
 * internal/linter/eslint_plugin.go, or congestedBatchArrivals) reach up to 6
 * workers.
 */
function desiredAdaptiveWorkers(totalDemand: number): number {
  if (totalDemand < 24) return 1;
  if (totalDemand < 64) return 2;
  if (totalDemand < 96) return 3;
  if (totalDemand < 160) return 4;
  if (totalDemand < 224) return 5;
  return DEFAULT_MAX_WORKERS;
}

// The native host can pass a Go-owned rule identity. Keep this entry point
// internal to the package and off the public WorkerPool prototype.
export let enqueueLintBatch: (
  pool: WorkerPool,
  tasks: LintTask[],
  ruleContextId: string | undefined,
  onTaskDispatched?: (taskId: number) => void,
  typeServices?: InternalWorkerTypeTransport,
) => Promise<LintFileResult[]>;

export class WorkerPool {
  private readonly opts: Required<Omit<WorkerPoolOptions, 'onLog'>> & {
    onLog?: WorkerPoolOptions['onLog'];
  };
  private readonly adaptiveGrowth: boolean;
  private readonly cancelPool: CancelFlagPool;
  private workers: WorkerSlot[] = [];
  private nextTaskId = 1;
  private nextWorkerId = 0;
  private closed = false;
  private initStarted = false;
  private shutdownPromise?: Promise<void>;
  /** A failed spawn keeps the remaining live workers without a retry storm;
   *  a later busy wave probes one recovery worker within remaining budgets. */
  private growthDisabled = false;
  /** Counts failed spare-slot recovery probes after exited slots exhaust their
   *  retry cap, bounding recovery attempts on persistent faults. */
  private failedRecoveryProbes = 0;
  /** Monotonic allocator for per-lintBatch wave identifiers. */
  private nextWaveId = 0;
  /** O(log M) range-decrement tracker over congested batches in the current epoch. */
  private readonly congestionTracker = new CongestionTracker();
  /** Defers tracker compaction until a bulk retirement applies all task adjustments. */
  private suppressCompaction = false;
  /** Highest wave with non-cancelled tasks admitted into the pool, used to
   *  distinguish same-batch spawn failures from later batches arriving mid-respawn. */
  private batchWave = 0;
  /** Highest batchWave whose spawn/respawn attempt rejected. */
  private lastFailedWave = -1;
  /** True when a prewarm expansion failed before any queued batch recovery probe. */
  private prewarmFailed = false;
  /** Consecutive lintBatch arrivals that found no idle ready worker and left
   *  unreserved queued tasks, enabling adaptive scale-up on small-batch streams. */
  private congestedBatchArrivals = 0;
  /** Monotonic busy-epoch id so fully cancelled batches can undo congestion
   *  only within the epoch in which they arrived. */
  private congestionEpoch = 1;
  /** O(1) active uncancelled task counts keyed by batch wave; entries are deleted
   *  immediately when their uncancelled count hits zero. */
  private readonly activeWaveCounts = new Map<number, WaveState>();
  /** Initial and additional workers that have not yet been adopted or reaped. */
  private readonly startingWorkers = new Set<Promise<void>>();
  /** Threads still importing configs can be stopped immediately at shutdown. */
  private readonly initializingWorkers = new Set<Worker>();
  /** Failed imports can reject before their worker exits; keep owning the thread. */
  private readonly workerExits = new Set<Promise<void>>();
  /** Pool-level backlog. `kickQueue` moves entries to idle workers
   *  one at a time. Each worker carries at most ONE inflight task —
   *  the cap exists so per-task timeouts only measure actual
   *  execution time, not "stuck behind 30 other tasks on the worker's
   *  postMessage queue" wait time. Otherwise a 100-file batch on 8
   *  workers makes the last ~12 tasks per worker race a 30 s timer
   *  before the worker even reaches them, terminating the worker and
   *  marking everything else inflight on that worker as `worker_crashed`. */
  private readonly pendingQueue = new PendingTaskDeque();
  /** Total tasks currently tracked in `slot.inflight` across all workers. */
  private inflightCount = 0;
  /** Single shared periodic timer sweeping `slot.inflight` deadlines while `inflightCount > 0`. */
  private timeoutSweepTimer?: NodeJS.Timeout;
  /**
   * In-flight respawn promises. A crashed worker's `'exit'` handler
   * kicks off `spawnWorker(id)` asynchronously; `shutdown()` awaits
   * these so it doesn't return while a freshly-spawned replacement
   * thread is still booting (which would leave an orphan worker alive
   * past `await pool.shutdown()`). Each promise resolves only after
   * the replacement is either adopted or — when `closed` raced ahead
   * — fully terminated.
   */
  /** Distinct config directory keys declared in `opts.configs`. */
  private readonly declaredConfigKeys: ReadonlySet<string>;
  private readonly respawns = new Set<Promise<void>>();

  constructor(opts: WorkerPoolOptions) {
    this.adaptiveGrowth =
      opts.configs.length > 0 && opts.workerCount === undefined;
    const workerCount =
      opts.configs.length === 0
        ? 0
        : (opts.workerCount ??
          Math.min(
            DEFAULT_MAX_WORKERS,
            Math.max(1, os.availableParallelism()),
          ));
    const warmupWorkerCount =
      opts.warmupWorkerCount ??
      (opts.workerCount === undefined
        ? 1
        : Math.min(2, Math.max(1, os.availableParallelism())));
    if (!Number.isInteger(workerCount) || workerCount < 0) {
      throw new RangeError(
        'WorkerPool: workerCount must be a non-negative integer',
      );
    }
    if (
      workerCount > 0 &&
      (!Number.isInteger(warmupWorkerCount) || warmupWorkerCount < 1)
    ) {
      throw new RangeError(
        'WorkerPool: warmupWorkerCount must be a positive integer',
      );
    }
    this.opts = {
      configs: opts.configs.map((config) => ({ ...config })),
      workerCount,
      warmupWorkerCount: Math.min(workerCount, warmupWorkerCount),
      taskTimeoutMs: opts.taskTimeoutMs ?? 30_000,
      workerInitTimeoutMs: opts.workerInitTimeoutMs ?? 60_000,
      retryCap: opts.retryCap ?? 3,
      onLog: opts.onLog,
    };
    this.declaredConfigKeys = new Set(
      this.opts.configs.map((config) => config.configDirectory),
    );
    // Cancel pool: lintBatch dispatches every task in a batch up-front
    // via Promise.all, so the concurrent-in-flight count equals the
    // batch size, NOT the worker count. The previous workerCount × 8
    // formula silently exhausted on batches over ~64 tasks (cancel
    // returned -1 for any task beyond capacity → cancellation no-ops).
    // CancelFlagPool starts at INITIAL_SLOTS (1024) and doubles its
    // backing SharedArrayBuffer on demand up to MAX_CAPACITY, so it
    // scales to arbitrarily large batches without an explicit size hint.
    this.cancelPool = new CancelFlagPool();
    nativeWorkerPools.add(this);
    workerPoolRpcAttachHooks.set(this, () => {
      this.attachRpcToExistingWorkers();
    });
  }

  private attachSlotRpc(slot: WorkerSlot): void {
    if (this.closed || slot.exited || slot.rpc) return;
    const channel = getRpcChannel(this);
    if (!channel) return;
    const rpc = channel.acquireSlot();
    if (!rpc) return;
    slot.rpc = rpc;
    try {
      slot.worker.postMessage({ kind: 'attach-rpc', rpc });
    } catch {
      releaseSlotRpc(this, slot);
    }
  }

  private attachRpcToExistingWorkers(): void {
    if (this.closed) return;
    for (const slot of this.workers) {
      this.attachSlotRpc(slot);
    }
  }

  private allocateTaskId(): number {
    const id = this.nextTaskId;
    // Stay within positive signed 31-bit ints so SAB Int32 cancellation slots
    // never suffer signed truncation or collide with initial zero.
    this.nextTaskId = id >= 0x7fff_ffff ? 1 : id + 1;
    return id;
  }

  private closeSlotTypeBridge(slot: WorkerSlot): void {
    const bridge = slot.typeBridge;
    if (bridge) {
      slot.typeBridge = undefined;
      bridge.close();
    }
    abortSlotRpc(this, slot);
  }

  /**
   * Spawn the warm workers and wait until all report 'ready'. Rejects on the
   * first worker init failure — the entire pool is unusable if any
   * plugin fails to load (the user's config references rules from a
   * plugin that didn't import, so every subsequent lintBatch would
   * surface "rule not found").
   *
   * `workerCount=0` is a no-op fast path used when there are zero
   * ESLint plugin entries: the Go side never reaches the dispatcher
   * (no rule has IsEslintPluginRule=true), so a real worker pool is
   * wasted overhead. We still go through the IPC handshake — this lets
   * the CLI keep ONE code path regardless of whether plugins are
   * configured.
   */
  async init(): Promise<void> {
    if (this.closed) throw new Error('WorkerPool: closed');
    if (this.initStarted) {
      throw new Error('WorkerPool: init called twice');
    }
    this.initStarted = true;
    if (this.opts.workerCount === 0) return;
    // Adopt ready workers immediately so crash recovery can find their slots.
    // Wait for all starts before cleaning up a failed warmup.
    const settled = await Promise.allSettled(
      Array.from(
        { length: this.opts.warmupWorkerCount },
        // rslint-disable-next-line @typescript-eslint/promise-function-async -- Preserve the tracked startup promise.
        () => this.startWorker(),
      ),
    );
    const failure = settled.find((result) => result.status === 'rejected');
    if (failure) {
      // Init failure and concurrent shutdown must await the same teardown.
      this.shutdownPromise ??= this.close(true);
      await this.shutdownPromise;
      throw failure.reason instanceof Error
        ? failure.reason
        : new Error(`worker spawn rejected: ${String(failure.reason)}`);
    }
    if (this.closed) {
      await this.shutdownPromise;
      throw new Error('WorkerPool: closed during initialization');
    }
  }

  /**
   * Hint upcoming plugin-lint file demand so adaptive pools can start
   * additional background workers in parallel while worker 0 finishes init
   * and Go constructs TypeScript Programs.
   */
  prewarm(expectedFiles: number): void {
    if (
      this.closed ||
      !Number.isFinite(expectedFiles) ||
      (this.workers.length === 0 &&
        (!this.initStarted || this.startingWorkers.size === 0))
    ) {
      return;
    }
    const demand = Math.trunc(expectedFiles);
    if (
      !this.adaptiveGrowth ||
      demand <= 0 ||
      this.opts.workerCount <= 1 ||
      this.growthDisabled
    ) {
      return;
    }
    let liveOrReserved = this.startingWorkers.size;
    for (const slot of this.workers) {
      if (slot.ready || slot.respawning) liveOrReserved++;
    }
    const desired = Math.min(
      this.opts.workerCount,
      demand,
      Math.max(this.opts.warmupWorkerCount, desiredAdaptiveWorkers(demand)),
    );
    const spareSlots =
      this.opts.workerCount - this.workers.length - this.startingWorkers.size;
    const toSpawn = Math.min(spareSlots, desired - liveOrReserved);
    for (let i = 0; i < toSpawn && !this.closed; i++) {
      this.spawnExpansionWorker(false, this.batchWave, true);
    }
  }

  /**
   * Queue tasks for idle workers; resolve as a per-task result array.
   *
   * @param onTaskDispatched optional callback invoked synchronously with
   *   each task's internal taskId after the task has been fully tracked
   *   (cancelSlot acquired, `pendingQueue` populated) but BEFORE the task
   *   is posted to the worker. Two use cases:
   *
   *     1. **ID bookkeeping** — callers that need a list of dispatched
   *        ids (e.g. the VS Code extension host mapping LSP
   *        `$/cancelRequest` reqId → taskId) collect them here.
   *
   *     2. **Cancel-before-start** — callers that have observed a
   *        cancel signal mid-dispatch can call `cancelTask(taskId)` from
   *        inside this callback. Because the task is already queued,
   *        cancellation prevents dispatch and does not trigger pool growth.
   *
   *   The callback runs before any await, so the caller's bookkeeping
   *   is guaranteed populated before any task can complete.
   */
  async lintBatch(
    tasks: LintTask[],
    onTaskDispatched?: (taskId: number) => void,
    typeServices?: WorkerTypeTransport,
  ): Promise<LintFileResult[]> {
    return enqueueLintBatch(
      this,
      tasks,
      undefined,
      onTaskDispatched,
      typeServices,
    );
  }

  static {
    // rslint-disable-next-line @typescript-eslint/unbound-method -- Only compare method identity; never call this reference.
    defaultWorkerPoolLintBatch = WorkerPool.prototype.lintBatch;
    // A static block gives the shared queue access to private pool state
    // without adding a member to the exported class or its declaration.
    enqueueLintBatch = async (
      pool,
      tasks,
      ruleContextId,
      onTaskDispatched,
      typeServices,
    ) => {
      if (pool.closed) throw new Error('WorkerPool: closed');
      if (pool.opts.workerCount === 0) {
        // Empty pool: should not normally be invoked (Go side has no compat
        // rules to batch when entries=[]), but tolerate it gracefully so a
        // misconfigured caller doesn't crash. Each task gets a fully
        // populated empty result so downstream merge code is unchanged.
        return tasks.map((t) => ({
          filePath: readTaskFilePathSafely(t),
          diagnostics: [],
          fixes: [],
          suggestionsCount: 0,
          cancelled: false,
        }));
      }
      if (pool.workers.length === 0)
        throw new Error('WorkerPool: not initialized');

      let hadBusyPoolBeforeEnqueue = false;
      if (pool.adaptiveGrowth) {
        let availableIdleSlots = 0;
        for (const s of pool.workers) {
          if (s.ready && !pool.hasUncancelledInflight(s)) availableIdleSlots++;
        }
        hadBusyPoolBeforeEnqueue =
          (pool.workers.some((s) => s.ready) || pool.pendingQueue.length > 0) &&
          pool.pendingQueue.length >= availableIdleSlots;
        if (
          !hadBusyPoolBeforeEnqueue &&
          tasks.length > 0 &&
          !pool.closed &&
          (pool.congestedBatchArrivals > 0 ||
            pool.congestionTracker.hasState ||
            pool.activeWaveCounts.size === 0)
        ) {
          pool.resetCongestionEpoch();
        }
      }
      const epochAtEnqueue = pool.congestionEpoch;

      // Enqueue every task synchronously (no awaits before this loop
      // finishes — `onTaskDispatched` runs in caller order so the
      // VS Code extension's reqId→taskId map stays consistent with the
      // input array). `cancelTask` works against in-queue entries too,
      // so callers can cancel before the task ever hits a worker.
      const candidateWave = ++pool.nextWaveId;
      let enqueuedUncancelled = 0;
      const promises = tasks.map(
        async (task) =>
          new Promise<LintFileResult>((resolve) => {
            // The callback for an earlier task may synchronously shut down
            // the pool. That shutdown already drained the queue; never add
            // later tasks to a closed pool with no worker left to settle them.
            if (pool.closed) {
              resolve({
                filePath: readTaskFilePathSafely(task),
                diagnostics: [],
                fixes: [],
                suggestionsCount: 0,
                cancelled: false,
                parseError: 'shutdown',
              });
              return;
            }
            const taskId = pool.allocateTaskId();
            const cancelSlot = pool.cancelPool.acquire();
            const taskEpoch = pool.adaptiveGrowth ? pool.congestionEpoch : 0;
            const measureCursor = pool.adaptiveGrowth
              ? pool.congestionTracker.size
              : 0;
            const materialized = materializeTaskMetadata(task);
            const q: QueuedTask = {
              task: materialized.payload,
              filePath: materialized.filePath,
              configKey: materialized.configKey,
              typeSession: materialized.typeSession,
              checkerSession: materialized.checkerSession,
              metadataErrorMessage: materialized.metadataErrorMessage,
              ruleContextId,
              taskId,
              cancelSlot,
              resolve,
              cancelled: false,
              typeServices,
              wave: candidateWave,
              measureEpoch: taskEpoch,
              measureStart: measureCursor,
              measureEnd: measureCursor,
              waveReleased: false,
            };
            pool.pendingQueue.push(q);
            pool.retainWave(candidateWave, pool.congestionEpoch);
            onTaskDispatched?.(taskId);
            if (!q.cancelled) {
              enqueuedUncancelled++;
            }
          }),
      );
      const waveState = pool.activeWaveCounts.get(candidateWave);
      const hasActiveWave = (waveState?.active ?? 0) > 0;
      const isBusyArrival =
        pool.adaptiveGrowth &&
        hadBusyPoolBeforeEnqueue &&
        pool.congestionEpoch === epochAtEnqueue &&
        pool.activeWaveCounts.size > 1;
      if (hasActiveWave && !pool.closed) {
        pool.batchWave = Math.max(pool.batchWave, candidateWave);
      }
      const arrivalWave =
        isBusyArrival && hasActiveWave && enqueuedUncancelled > 0
          ? candidateWave
          : undefined;
      // Drain as many queued tasks as there are idle workers right now (and if
      // queued work remains, scale or probe recovery for exited slots within
      // remaining budgets). Subsequent drains run from result/exit/respawn handlers.
      pool.kickQueue(arrivalWave, true);
      // If the pool has ALREADY settled into the terminal degraded state
      // (every worker thread has EXITED on a PRIOR batch — each slot's
      // respawn cap exhausted, or a respawn rejected — so none is ready,
      // respawning, or even alive), there is no future event left to
      // drain THIS freshly-enqueued batch: `kickQueue` above skipped
      // every not-ready slot, and the exit/respawn handlers that normally
      // call `drainQueueIfAllSlotsDegraded` already fired for the earlier
      // crashes and won't fire again. Without draining here the tasks sit
      // in `pendingQueue` forever and `Promise.all(promises)` never
      // settles → permanent hang.
      //
      // Gate strictly on `every slot has exited`. This is the ONLY
      // genuinely-terminal shape:
      //   - a ready/respawning slot ⇒ normal path, leave the batch to the
      //     worker / a later handler (the task's "normal path unchanged"
      //     requirement);
      //   - a slot that is merely `ready=false` but still ALIVE
      //     (`exited=false`) — e.g. a worker briefly busy, or a caller
      //     that toggled readiness — is NOT terminal: `shutdown()` /
      //     `kickQueue` will still service or drain its queued tasks, so
      //     stamping them `pool_degraded` here would be wrong (it would
      //     preempt a pending `cancelTask`/`shutdown` outcome).
      // `drainQueueIfAllSlotsDegraded`'s own guard (`some(ready ||
      // respawning)`) can't make this distinction (it ignores `exited`),
      // so the discriminator lives here at the call site; we still reuse
      // the function for its `pool_degraded` result shape rather than
      // duplicating it.
      if (pool.workers.length > 0 && pool.workers.every((s) => s.exited)) {
        pool.drainQueueIfAllSlotsDegraded();
      }
      return Promise.all(promises);
    };
  }

  /**
   * Move queued tasks onto idle workers. Each worker takes AT MOST ONE
   * task — the per-worker concurrency cap is what makes the per-task
   * timeout meaningful (it measures real execution time, not backlog
   * wait + execution). Called from:
   *
   *   - `lintBatch` after enqueue
   *   - the `result` message handler (`attachOngoingHandlers`) after a
   *     task completes
   *   - the `exit` handler after a respawn, so the replacement worker
   *     can pick up the backlog
   *
   * Idempotent + cheap: bails on the first non-idle worker for each
   * loop pass and on an empty queue.
   *
   * Pre-cancelled entries (set by `cancelTask` while still queued)
   * are resolved here without ever being posted to a worker.
   */
  private hasUncancelledInflight(slot: WorkerSlot): boolean {
    for (const pending of slot.inflight.values()) {
      if (!pending.cancelled) return true;
    }
    return false;
  }

  private retainWave(wave: number, epoch: number): void {
    const existing = this.activeWaveCounts.get(wave);
    if (existing) {
      existing.active++;
      existing.epoch = epoch;
      return;
    }
    this.activeWaveCounts.set(wave, {
      active: 1,
      settledUncancelled: false,
      epoch,
    });
  }

  private releaseWave(
    taskRef: {
      wave: number;
      measureEpoch: number;
      measureStart: number;
      measureEnd: number;
      waveReleased: boolean;
    },
    settledUncancelled: boolean,
  ): void {
    if (taskRef.waveReleased) return;
    taskRef.waveReleased = true;
    const state = this.activeWaveCounts.get(taskRef.wave);
    if (!state) return;
    let cleared = 0;
    if (settledUncancelled) {
      state.settledUncancelled = true;
    } else if (
      this.adaptiveGrowth &&
      taskRef.measureEpoch === this.congestionEpoch &&
      taskRef.measureStart < taskRef.measureEnd
    ) {
      cleared = this.congestionTracker.decrementRange(
        taskRef.measureStart,
        taskRef.measureEnd,
      );
      if (cleared > 0) {
        this.congestedBatchArrivals = Math.max(
          0,
          this.congestedBatchArrivals - cleared,
        );
      }
    }
    state.active--;
    if (state.active > 0) {
      if (
        cleared > 0 &&
        this.adaptiveGrowth &&
        !this.suppressCompaction &&
        this.congestionTracker.retainedSlots >= 64
      ) {
        this.maybeCompactCongestionTracker();
      }
      return;
    }
    this.activeWaveCounts.delete(taskRef.wave);
    if (
      this.adaptiveGrowth &&
      !state.settledUncancelled &&
      state.epoch === this.congestionEpoch &&
      state.congestionIdx !== undefined
    ) {
      if (this.congestionTracker.retire(state.congestionIdx)) {
        this.congestedBatchArrivals = Math.max(
          0,
          this.congestedBatchArrivals - 1,
        );
      }
      state.congestionIdx = undefined;
    }
    if (
      this.adaptiveGrowth &&
      !this.suppressCompaction &&
      (this.congestionTracker.retainedSlots >= 64 ||
        this.pendingQueue.length === 0)
    ) {
      this.maybeCompactCongestionTracker();
    }
  }

  private maybeCompactCongestionTracker(): void {
    if (this.suppressCompaction) return;
    const retained = this.congestionTracker.retainedSlots;
    if (retained === 0) return;
    if (retained < 64 && this.pendingQueue.length > 0) return;

    let queueMinStart = this.congestionTracker.size;
    for (let i = 0, len = this.pendingQueue.length; i < len; i++) {
      const q = this.pendingQueue.at(i)!;
      if (q.cancelled || q.measureEpoch !== this.congestionEpoch) continue;
      queueMinStart = q.measureStart;
      break;
    }

    const inflightIntervals: Array<readonly [number, number]> = [];
    const pinnedPoints: number[] = [];
    for (const slot of this.workers) {
      for (const p of slot.inflight.values()) {
        if (p.cancelled || p.measureEpoch !== this.congestionEpoch) continue;
        if (p.measureStart < p.measureEnd) {
          inflightIntervals.push([p.measureStart, p.measureEnd]);
        }
        const waveState = this.activeWaveCounts.get(p.wave);
        if (
          waveState &&
          !waveState.settledUncancelled &&
          waveState.epoch === this.congestionEpoch &&
          waveState.congestionIdx !== undefined &&
          waveState.congestionIdx < queueMinStart
        ) {
          pinnedPoints.push(waveState.congestionIdx);
        }
      }
    }

    const mutableCount = this.congestionTracker.countMutableSlots(
      queueMinStart,
      inflightIntervals,
      pinnedPoints,
    );
    const maxCompacted = mutableCount === 0 ? 0 : mutableCount * 2 - 1;
    if (
      (retained >= 64 && maxCompacted * 2 <= retained) ||
      (this.pendingQueue.length === 0 && retained > maxCompacted)
    ) {
      this.congestionTracker.compact(
        queueMinStart,
        inflightIntervals,
        pinnedPoints,
      );
    }
  }

  private resetCongestionEpoch(): void {
    this.congestionEpoch++;
    this.congestedBatchArrivals = 0;
    this.congestionTracker.reset();
  }

  private resetCongestedArrivalsIfQuiescent(): void {
    if (this.congestedBatchArrivals === 0 && !this.congestionTracker.hasState) {
      return;
    }
    if (this.workers.some((slot) => this.hasUncancelledInflight(slot))) return;
    if (this.pendingQueue.length > 0) return;
    this.resetCongestionEpoch();
  }

  private selectNextQueuedTask(measureCursor: number): QueuedTask | undefined {
    while (this.pendingQueue.length > 0) {
      const head = this.pendingQueue.peek()!;
      if (head.cancelled) {
        this.pendingQueue.shift();
        if (this.adaptiveGrowth && head.measureEpoch === this.congestionEpoch) {
          head.measureEnd = measureCursor;
        }
        this.releaseWave(head, false);
        this.cancelPool.release(head.cancelSlot);
        head.resolve({
          filePath: head.filePath,
          diagnostics: [],
          fixes: [],
          suggestionsCount: 0,
          cancelled: true,
        });
        continue;
      }

      const headSession = head.checkerSession;
      if (!headSession || this.pendingQueue.length === 1) {
        const q = this.pendingQueue.shift()!;
        if (this.adaptiveGrowth && q.measureEpoch === this.congestionEpoch) {
          q.measureEnd = measureCursor;
        }
        return q;
      }

      // Count active uncancelled inflight workers on headSession and other
      // typed sessions in a single pass (<= 6 slots) so single-session typed
      // projects never allocate a Map or re-scan workers.
      let headInflight = 0;
      let otherCheckerInflight = 0;
      for (const s of this.workers) {
        for (const p of s.inflight.values()) {
          if (p.cancelled || !p.checkerSession) continue;
          if (p.checkerSession === headSession) {
            headInflight++;
          } else {
            otherCheckerInflight++;
          }
        }
      }
      if (headInflight === 0) {
        const q = this.pendingQueue.shift()!;
        if (this.adaptiveGrowth && q.measureEpoch === this.congestionEpoch) {
          q.measureEnd = measureCursor;
        }
        return q;
      }

      // headSession's single Go checker mutex already has >= 1 inflight worker.
      // Spread idle workers across distinct typed sessions (or untyped/syntaxOnly
      // tasks) within a bounded prefix while preserving intra-session FIFO and
      // ascending measureStart order among remaining queue items.
      let inflightBySession: Map<string, number> | undefined;
      if (otherCheckerInflight > 0) {
        inflightBySession = new Map<string, number>();
        for (const s of this.workers) {
          for (const p of s.inflight.values()) {
            if (!p.cancelled && p.checkerSession) {
              inflightBySession.set(
                p.checkerSession,
                (inflightBySession.get(p.checkerSession) ?? 0) + 1,
              );
            }
          }
        }
      }
      let bestIdx = 0;
      let bestInflight = headInflight;
      const scanLimit = Math.min(this.pendingQueue.length, 256);
      for (let i = 1; i < scanLimit; i++) {
        const cand = this.pendingQueue.at(i)!;
        if (cand.cancelled) continue;
        const candSession = cand.checkerSession;
        const candInflight = !candSession
          ? 0
          : candSession === headSession
            ? headInflight
            : inflightBySession
              ? (inflightBySession.get(candSession) ?? 0)
              : 0;
        if (candInflight < bestInflight) {
          bestIdx = i;
          bestInflight = candInflight;
          if (bestInflight === 0) break;
        }
      }
      const q =
        bestIdx === 0
          ? this.pendingQueue.shift()!
          : this.pendingQueue.removeAt(bestIdx)!;
      if (this.adaptiveGrowth && q.measureEpoch === this.congestionEpoch) {
        q.measureEnd = measureCursor;
      }
      return q;
    }
    return undefined;
  }

  private hasIdleWorker(excludedSlots?: ReadonlySet<WorkerSlot>): boolean {
    for (const slot of this.workers) {
      if (slot.ready && slot.inflight.size === 0 && !excludedSlots?.has(slot)) {
        return true;
      }
    }
    return false;
  }

  private findIdleWorkerForTask(
    configKey: string,
    excludedSlots?: ReadonlySet<WorkerSlot>,
  ): WorkerSlot | undefined {
    const checkLoadedConfig =
      this.opts.configs.length > 1 && this.declaredConfigKeys.has(configKey);

    let firstIdle: WorkerSlot | undefined;
    for (const slot of this.workers) {
      if (!slot.ready || slot.inflight.size > 0) continue;
      if (excludedSlots?.has(slot)) continue;
      if (!checkLoadedConfig) return slot;
      if (
        slot.lazyConfigs !== true ||
        (slot.loadedConfigKeys?.has(configKey) ?? false)
      ) {
        return slot;
      }
      firstIdle ??= slot;
    }
    return firstIdle;
  }

  private adoptWorkerSlot(slot: WorkerSlot): void {
    // Keep eager warmup workers ahead of lazy expansion workers (and preserve
    // ascending slot.id within each tier) so an expansion worker that finishes
    // fingerprint-only init early never jumps ahead of an eager worker that
    // already imported all configs.
    const slotLazy = slot.lazyConfigs === true;
    let insertAt = this.workers.length;
    for (let i = 0; i < this.workers.length; i++) {
      const existing = this.workers[i];
      const existingLazy = existing.lazyConfigs === true;
      if (
        (!slotLazy && existingLazy) ||
        (slotLazy === existingLazy && slot.id < existing.id)
      ) {
        insertAt = i;
        break;
      }
    }
    if (insertAt === this.workers.length) {
      this.workers.push(slot);
    } else {
      this.workers.splice(insertAt, 0, slot);
    }
  }

  private kickQueue(arrivalWave?: number, fromBatchEnqueue = false): void {
    if (this.closed) return;
    if (this.pendingQueue.length === 0) {
      this.resetCongestedArrivalsIfQuiescent();
      if (this.inflightCount === 0) this.stopTimeoutSweep();
      return;
    }
    let idleBudget = 0;
    for (const slot of this.workers) {
      if (slot.ready && slot.inflight.size === 0) idleBudget++;
    }
    if (idleBudget > 0) {
      const measureCursor = this.adaptiveGrowth
        ? this.congestionTracker.size
        : 0;
      let failedSlots: Set<WorkerSlot> | undefined;
      while (!this.closed && idleBudget > 0 && this.pendingQueue.length > 0) {
        if (!this.hasIdleWorker(failedSlots)) break;
        const q = this.selectNextQueuedTask(measureCursor);
        if (!q) break;
        const slot = this.findIdleWorkerForTask(q.configKey, failedSlots);
        if (!slot) break;
        idleBudget--;
        if (!this.dispatchToWorker(slot, q)) {
          (failedSlots ??= new Set()).add(slot);
        }
      }
    }
    this.resetCongestedArrivalsIfQuiescent();
    if (this.pendingQueue.length === 0) {
      if (this.inflightCount === 0) this.stopTimeoutSweep();
      return;
    }
    this.growForQueue(arrivalWave, fromBatchEnqueue);
  }

  /** Reserve capacity synchronously, before worker initialization can yield. */
  // rslint-disable-next-line @typescript-eslint/promise-function-async -- Return the promise tracked by startingWorkers.
  private startWorker(lazyConfigs = false): Promise<void> {
    const start = this.spawnWorker(this.nextWorkerId++, lazyConfigs)
      .then(async (slot) => {
        if (this.closed) {
          await terminateWorker(slot.worker).catch(() => undefined);
          return;
        }
        this.adoptWorkerSlot(slot);
      })
      .finally(() => this.startingWorkers.delete(start));
    this.startingWorkers.add(start);
    return start;
  }

  private spawnExpansionWorker(
    isRecoveryProbe = false,
    originWave = this.batchWave,
    fromPrewarm = false,
  ): void {
    // Keep warmup workers eager for fail-fast validation and single-config
    // expansion eager; in multi-config monorepos, expansion workers verify
    // fingerprints on boot and import each config directory lazily on demand.
    const lazyConfigs = this.opts.configs.length > 1;
    void this.startWorker(lazyConfigs).then(
      () => {
        if (this.closed) return;
        this.failedRecoveryProbes = 0;
        if (originWave > this.lastFailedWave) {
          this.growthDisabled = false;
          this.prewarmFailed = false;
        }
        this.kickQueue();
      },
      (error: unknown) => {
        if (this.closed) return;
        if (isRecoveryProbe) {
          this.failedRecoveryProbes++;
        }
        if (fromPrewarm) {
          this.prewarmFailed = true;
        }
        this.lastFailedWave = Math.max(
          this.lastFailedWave,
          isRecoveryProbe ? this.batchWave : originWave,
        );
        this.growthDisabled = true;
        this.kickQueue();
        if (this.closed) return;
        const hasLive =
          this.startingWorkers.size > 0 ||
          this.workers.some((s) => s.ready || s.respawning);
        const detail = error instanceof Error ? error.message : String(error);
        this.opts.onLog?.({
          level: hasLive ? 'warn' : 'error',
          source: 'runner',
          text: hasLive
            ? `worker expansion failed; retaining initialized workers: ${detail}`
            : `worker expansion failed; pool degraded: ${detail}`,
        });
        this.drainQueueIfAllSlotsDegraded();
      },
    );
  }

  private isRevivableSlot(slot: WorkerSlot): boolean {
    return (
      slot.exited &&
      !slot.respawning &&
      Boolean(slot.respawnFailed) &&
      slot.crashCount < this.opts.retryCap
    );
  }

  private reviveSlot(
    slot: WorkerSlot,
    isRecoveryProbe: boolean,
    originWave: number,
  ): void {
    slot.crashCount++;
    slot.respawning = true;
    slot.respawnFailed = false;
    if (isRecoveryProbe) {
      this.growthDisabled = true;
    }
    this.opts.onLog?.({
      level: 'warn',
      source: 'runner',
      text: `recovering degraded pool; respawning worker (try ${slot.crashCount}/${this.opts.retryCap})`,
    });
    if (this.closed) {
      slot.respawning = false;
      return;
    }
    this.spawnReplacementForSlot(slot, isRecoveryProbe, originWave);
  }

  private tryRecoverFailedSlot(revivable: WorkerSlot | undefined): void {
    if (revivable) {
      this.reviveSlot(revivable, true, this.batchWave);
      return;
    }

    const spareSlots =
      this.opts.workerCount - this.workers.length - this.startingWorkers.size;
    if (spareSlots <= 0 || this.failedRecoveryProbes >= spareSlots) return;
    this.spawnExpansionWorker(true, this.batchWave);
  }

  private growForQueue(arrivalWave?: number, fromBatchEnqueue = false): void {
    if (this.closed) return;
    const queued = this.pendingQueue.length;
    if (queued <= 0) return;

    let respawning = 0;
    let revivableCount = 0;
    let liveReadyOrRespawning = 0;
    let activeUncancelled = 0;
    let hasFailedSlot = false;
    let revivableSlot: WorkerSlot | undefined;

    for (const slot of this.workers) {
      // A failed postMessage can leave an idle worker for the deferred queue
      // kick. A bad task payload must not cause unnecessary expansion.
      if (slot.ready && slot.inflight.size === 0) {
        this.resetCongestionEpoch();
        return;
      }
      if (slot.respawning) {
        respawning++;
      }
      if (slot.ready || slot.respawning) {
        liveReadyOrRespawning++;
      }
      if (slot.exited && !slot.respawning) {
        hasFailedSlot = true;
        if (this.isRevivableSlot(slot)) {
          revivableCount++;
          revivableSlot ??= slot;
        }
      }
      if (this.adaptiveGrowth) {
        for (const pending of slot.inflight.values()) {
          if (!pending.cancelled) {
            activeUncancelled++;
          }
        }
      }
    }

    const starting = this.startingWorkers.size;
    // A starting or respawning worker will take a queued task when ready.
    // Count those reservations across concurrent batches before adding more.
    const unreservedQueued = queued - starting - respawning;
    if (
      this.adaptiveGrowth &&
      arrivalWave !== undefined &&
      unreservedQueued > 0
    ) {
      const arrivalState = this.activeWaveCounts.get(arrivalWave);
      if (
        arrivalState &&
        arrivalState.epoch === this.congestionEpoch &&
        arrivalState.congestionIdx === undefined
      ) {
        arrivalState.congestionIdx =
          this.congestionTracker.append(unreservedQueued);
        this.congestedBatchArrivals++;
        this.maybeCompactCongestionTracker();
      }
    }
    if (unreservedQueued <= 0) return;

    const liveOrReserved = liveReadyOrRespawning + starting;
    const spareSlots = Math.max(
      0,
      this.opts.workerCount - this.workers.length - starting,
    );
    const maxCapacity = spareSlots + revivableCount;
    const canProbeRecovery =
      this.growthDisabled &&
      (hasFailedSlot || this.prewarmFailed) &&
      starting === 0 &&
      respawning === 0 &&
      this.batchWave > this.lastFailedWave &&
      (revivableSlot !== undefined ||
        (spareSlots > 0 && this.failedRecoveryProbes < spareSlots));
    const canGrowNormally = !this.growthDisabled && maxCapacity > 0;
    if (!canGrowNormally && !canProbeRecovery) return;

    if (
      !fromBatchEnqueue &&
      this.adaptiveGrowth &&
      this.congestedBatchArrivals > 0
    ) {
      const clamped = Math.min(
        this.congestedBatchArrivals,
        unreservedQueued,
        Math.max(0, this.activeWaveCounts.size - 1),
      );
      const excess = this.congestedBatchArrivals - clamped;
      if (excess > 0) {
        this.congestionTracker.popOldestActive(excess);
        this.congestedBatchArrivals = clamped;
        this.maybeCompactCongestionTracker();
      }
    }

    const capacityTarget = canGrowNormally ? maxCapacity : 1;
    let capacity = capacityTarget;
    if (this.adaptiveGrowth) {
      // Match drainQueueIfAllSlotsDegraded's liveness predicate (ready || respawning)
      // so a condemned slot mid-terminate (ready=false, respawning=false, exited=false)
      // does not block spare-slot replacement and race into pool_degraded.
      const totalDemand = activeUncancelled + queued;
      const currentTarget = desiredAdaptiveWorkers(totalDemand);
      const sustainedTarget =
        this.congestedBatchArrivals >= 2
          ? Math.min(
              DEFAULT_MAX_WORKERS,
              Math.max(
                this.congestedBatchArrivals,
                arrivalWave !== undefined ? liveOrReserved + 1 : 1,
              ),
            )
          : 1;
      const desired = Math.min(
        this.opts.workerCount,
        totalDemand,
        Math.max(this.opts.warmupWorkerCount, currentTarget, sustainedTarget),
      );
      capacity = Math.min(capacityTarget, desired - liveOrReserved);
      if (capacity <= 0) return;
    }

    if (this.growthDisabled) {
      this.tryRecoverFailedSlot(revivableSlot);
      return;
    }

    let remaining = Math.min(unreservedQueued, capacity);
    if (revivableCount > 0) {
      for (const slot of this.workers) {
        if (remaining <= 0 || this.closed) break;
        if (!this.isRevivableSlot(slot)) continue;
        this.reviveSlot(slot, false, this.batchWave);
        remaining--;
      }
    }
    for (let i = 0; i < remaining && !this.closed; i++) {
      this.spawnExpansionWorker(false, this.batchWave);
    }
  }

  /** Cancel a task by taskId. Best-effort.
   *
   *   - In-flight (already on a worker): set the SAB cancel flag —
   *     worker bails at the next per-node visit.
   *   - Queued (not yet dispatched): remove from `pendingQueue`,
   *     release its cancel slot, and resolve immediately as cancelled
   *     without posting to a worker.
   *   - Otherwise (already completed / never existed): no-op, returns
   *     false.
   *
   * RACE NOTE: a `true` return does NOT guarantee the task's result is
   * suppressed. Cancellation is cooperative (polled per-node in
   * `listener-merge`), so a worker that has already finished its
   * traversal but whose result is still in flight will deliver that
   * result with `cancelled: false` and complete diagnostics — the flag
   * is no longer read. The returned result is itself correct/complete;
   * callers that need to drop a cancelled task's output must key off
   * each result's own `cancelled` field, not this method's return. */
  private resolveCancelledQueued(q: QueuedTask): void {
    this.releaseWave(q, false);
    this.cancelPool.release(q.cancelSlot);
    q.resolve({
      filePath: q.filePath,
      diagnostics: [],
      fixes: [],
      suggestionsCount: 0,
      cancelled: true,
    });
  }

  cancelTask(taskId: number): boolean {
    for (const w of this.workers) {
      const p = w.inflight.get(taskId);
      if (p) {
        this.cancelPool.cancel(p.cancelSlot);
        p.cancelled = true;
        this.releaseWave(p, false);
        w.typeBridge?.cancelTask(p.taskId);
        abortSlotRpc(this, w);
        this.resetCongestedArrivalsIfQuiescent();
        return true;
      }
    }
    const q = this.pendingQueue.removeByTaskId(taskId);
    if (q !== undefined) {
      if (this.adaptiveGrowth && q.measureEpoch === this.congestionEpoch) {
        q.measureEnd = this.congestionTracker.size;
      }
      q.cancelled = true;
      this.resolveCancelledQueued(q);
      if (this.inflightCount === 0 && this.pendingQueue.length === 0) {
        this.stopTimeoutSweep();
      }
      this.resetCongestedArrivalsIfQuiescent();
      return true;
    }
    return false;
  }

  retireTypeServices(sessions: readonly string[]): void {
    const retired = new Set(sessions);
    this.suppressCompaction = true;
    try {
      if (this.pendingQueue.length > 0) {
        const cancelled = this.pendingQueue.extractMatching((queued) => {
          if (
            queued.typeSession !== undefined &&
            retired.has(queued.typeSession)
          ) {
            queued.cancelled = true;
            return true;
          }
          return false;
        });
        if (cancelled.length > 0) {
          const measureEnd = this.adaptiveGrowth
            ? this.congestionTracker.size
            : 0;
          for (const q of cancelled) {
            if (
              this.adaptiveGrowth &&
              q.measureEpoch === this.congestionEpoch
            ) {
              q.measureEnd = measureEnd;
            }
            this.resolveCancelledQueued(q);
          }
        }
      }
      for (const slot of this.workers) {
        for (const pending of slot.inflight.values()) {
          if (pending.typeSession && retired.has(pending.typeSession))
            this.cancelTask(pending.taskId);
        }
        const known = sessions.filter((session) =>
          slot.typeSessions.delete(session),
        );
        if (known.length && !slot.exited) {
          try {
            slot.worker.postMessage({ kind: 'retire-types', sessions: known });
          } catch {
            /* The exit handler owns a worker that stopped during retirement. */
          }
        }
      }
    } finally {
      this.suppressCompaction = false;
    }
    if (this.adaptiveGrowth) {
      this.maybeCompactCongestionTracker();
    }
    if (this.inflightCount === 0 && this.pendingQueue.length === 0) {
      this.stopTimeoutSweep();
    }
    this.resetCongestedArrivalsIfQuiescent();
  }

  /** Graceful shutdown — message all workers, wait for exit. */
  // rslint-disable-next-line @typescript-eslint/promise-function-async -- Repeated calls share this exact promise.
  shutdown(): Promise<void> {
    this.shutdownPromise ??= this.close();
    return this.shutdownPromise;
  }

  private async close(force = false): Promise<void> {
    if (this.closed) return;
    this.closed = true;
    if (this.opts.workerCount === 0) {
      // No workers spawned — nothing to drain.
      return;
    }
    // Reject any still-pending tasks so callers don't hang. The
    // 'shutdown' kind keeps the resolver from labelling these as
    // worker crashes (which would inflate strict-runner counters and
    // mislead operators).
    this.stopTimeoutSweep();
    this.inflightCount = 0;
    const reason = new Error('WorkerPool: shutdown requested');
    for (const w of this.workers) {
      for (const [, p] of w.inflight) {
        // Each slot is released here or by its worker's exit listener before
        // inflight.clear() drops the task bookkeeping.
        if (p.typeSession && !w.exited) {
          // The synchronous query waiter must observe cancellation until its
          // worker exits. No slot can be reused after this pool is closed.
          this.cancelPool.cancel(p.cancelSlot);
          w.worker.once('exit', () => {
            this.cancelPool.release(p.cancelSlot);
          });
        } else this.cancelPool.release(p.cancelSlot);
        this.rejectPendingTask(p, reason, 'shutdown');
      }
      w.inflight.clear();
      this.closeSlotTypeBridge(w);
    }
    // Drain the backlog the same way: each queued task resolves with
    // `parseError: 'shutdown'` so callers awaiting `lintBatch` get a
    // result-shaped failure rather than hanging on a Promise that
    // would never settle (no worker will ever pick it up).
    for (let i = 0, len = this.pendingQueue.length; i < len; i++) {
      const q = this.pendingQueue.at(i)!;
      this.cancelPool.release(q.cancelSlot);
      if (q.cancelled) {
        // User called `cancelTask(taskId)` between enqueue and drain.
        // Surface it as a cancellation (matches the kickQueue path
        // for queued+cancelled entries) instead of mislabelling as a
        // shutdown failure — host strict-runner counters and LSP
        // result categorisation distinguish the two.
        q.resolve({
          filePath: q.filePath,
          diagnostics: [],
          fixes: [],
          suggestionsCount: 0,
          cancelled: true,
        });
      } else {
        q.resolve({
          filePath: q.filePath,
          diagnostics: [],
          fixes: [],
          suggestionsCount: 0,
          cancelled: false,
          parseError: 'shutdown',
        });
      }
    }
    this.pendingQueue.clear();
    this.activeWaveCounts.clear();
    this.resetCongestionEpoch();
    // No task can use a worker that is still initializing. Do not make a short
    // invocation wait for speculative plugin imports (or their 60s timeout).
    for (const worker of this.initializingWorkers) {
      void terminateWorker(worker).catch(() => undefined);
    }
    // Init failure terminates survivors immediately; normal shutdown lets
    // ready workers exit cooperatively before using the grace fallback.
    if (!force) {
      for (const w of this.workers) {
        try {
          w.worker.postMessage({ kind: 'shutdown' });
        } catch {
          /* ignore */
        }
      }
    }
    // Wait for actual termination (grace then terminate). Skip slots
    // that already fired 'exit' — for those, `once('exit')` never
    // resolves (event already happened) and the 5s `terminate()`
    // fallback would be the only thing freeing the promise, blocking
    // shutdown on every dead slot.
    const exitWaits = this.workers.map(async (w) => {
      if (w.exited) return;
      if (force) {
        await terminateWorker(w.worker).catch(() => undefined);
        return;
      }
      return new Promise<void>((resolveOk) => {
        const t = setTimeout(() => {
          void terminateWorker(w.worker).finally(() => {
            resolveOk();
          });
        }, WORKER_EXIT_GRACE_MS);
        w.worker.once('exit', () => {
          clearTimeout(t);
          resolveOk();
        });
      });
    });
    // Also await any in-flight respawns kicked off by a crash that
    // raced this shutdown. `this.closed` is already true, so each
    // respawn's `.then` takes the terminate-the-new-worker branch and
    // resolves only once that thread is dead — without this await,
    // `shutdown()` could return while a replacement worker was still
    // booting (running plugin imports), leaving an orphan thread that
    // keeps the process alive past `await pool.shutdown()`.
    await Promise.all([
      Promise.all(exitWaits),
      Promise.allSettled([...this.startingWorkers]),
      Promise.allSettled([...this.respawns]),
      Promise.all([...this.workerExits]),
    ]);
    this.workers = [];
  }

  // ── private ──────────────────────────────────────────────────────

  /**
   * Spawn one worker and wait for its 'ready' (or 'init-error') message.
   * On init error or init-timeout, throws — caller (init) reports up.
   */
  private async spawnWorker(
    id: number,
    lazyConfigs = false,
  ): Promise<WorkerSlot> {
    return new Promise((resolveOk, reject) => {
      const rpc = getRpcChannel(this)?.acquireSlot();
      const workerOptions: WorkerOptions = {
        workerData: {
          cancelSab: this.cancelPool.sharedBuffer,
          configs: this.opts.configs,
          ...(lazyConfigs ? { lazyConfigs: true } : {}),
          ...(rpc ? { rpc } : {}),
        },
        // Capture worker stdout/stderr instead of letting them inherit
        // the parent's. Native console behavior inside plugin code is
        // preserved (plugins still call the unpatched `console.log`),
        // but the resulting output goes into a per-worker readable
        // stream that we forward to `onLog` below — keeping the
        // parent's stdout (the rslint CLI / LSP JSON-RPC channel)
        // pristine. The previous design monkey-patched `console.*` in
        // the worker, which altered plugin-visible behavior; this
        // approach does not.
        stdout: true,
        stderr: true,
      };
      let worker: Worker;
      try {
        worker = new Worker(resolveWorkerFile(), workerOptions);
      } catch (err) {
        if (rpc) getRpcChannel(this)?.releaseSlot(rpc.slot);
        reject(err instanceof Error ? err : new Error(String(err)));
        return;
      }
      const slot: WorkerSlot = {
        id,
        worker,
        ready: false,
        lazyConfigs,
        loadedConfigKeys: lazyConfigs
          ? new Set()
          : new Set(this.declaredConfigKeys),
        exited: false,
        respawning: false,
        inflight: new Map(),
        crashCount: 0,
        typeSessions: new Set(),
        rpc,
      };
      const exited = new Promise<void>((resolve) => {
        worker.once('exit', () => {
          this.initializingWorkers.delete(worker);
          releaseSlotRpc(this, slot);
          resolve();
        });
      });
      this.initializingWorkers.add(worker);
      this.workerExits.add(exited);
      void exited.then(() => this.workerExits.delete(exited));

      // Forward worker stdout / stderr to the host's `onLog`. Plugin
      // code (and any runner-internal `console.*` calls inside the
      // worker) write into these streams via the unpatched native
      // console; we expose the bytes to the host with a stable shape.
      // `source: 'plugin'` matches what the prior in-process
      // postMessage path stamped, preserving downstream
      // categorisation (VS Code OutputChannel routing etc.).
      //
      // `StringDecoder` accumulates trailing incomplete UTF-8 sequences
      // across chunk boundaries. A bare `buf.toString('utf8')` per
      // chunk would replace any byte straddling a chunk split with
      // U+FFFD (e.g. a multi-byte CJK / emoji character split between
      // two reads), corrupting plugin log output. One decoder per
      // stream because stdout/stderr are independent pipes.
      const stdoutDecoder = new StringDecoder('utf8');
      const stderrDecoder = new StringDecoder('utf8');
      const forwardStream =
        (level: 'log' | 'error', decoder: StringDecoder) => (buf: Buffer) => {
          const text = decoder.write(buf);
          if (text.length === 0) return;
          this.opts.onLog?.({
            level,
            source: 'plugin',
            text,
          });
        };
      // Flush whatever the decoder is still holding when the stream
      // closes — typically empty, but a truncated tail byte would
      // otherwise be silently dropped instead of surfacing as U+FFFD.
      const flushOnEnd =
        (level: 'log' | 'error', decoder: StringDecoder) => () => {
          const tail = decoder.end();
          if (tail.length === 0) return;
          this.opts.onLog?.({
            level,
            source: 'plugin',
            text: tail,
          });
        };
      worker.stdout?.on('data', forwardStream('log', stdoutDecoder));
      worker.stdout?.on('end', flushOnEnd('log', stdoutDecoder));
      worker.stderr?.on('data', forwardStream('error', stderrDecoder));
      worker.stderr?.on('end', flushOnEnd('error', stderrDecoder));
      // Swallow `'error'` on the stdout/stderr pipes. These are
      // best-effort log-forwarding pipes; when a worker is torn down via
      // `terminateWorker()` (init/task timeout, crash respawn, or the
      // shutdown grace fallback), Windows can destroy the pipes mid-flight
      // and emit `'error'` (EPIPE / ERR_STREAM_PREMATURE_CLOSE) where
      // macOS/Linux emit a clean `'end'`. A stream `'error'` with NO
      // listener is re-thrown by Node as an UNCAUGHT exception that would
      // kill the host, so we listen and no-op. NOTE: this handles only the
      // JS-level pipe error; it is NOT the fix for the separate
      // windows-latest *native* abort during terminate of a native-loaded
      // worker (see the note on `terminateWorker`).
      const ignorePipeError = (): void => {
        /* best-effort log pipe; teardown errors are expected */
      };
      worker.stdout?.on('error', ignorePipeError);
      worker.stderr?.on('error', ignorePipeError);

      const initTimer = setTimeout(() => {
        void terminateWorker(worker);
        reject(
          new Error(
            `worker init timed out after ${this.opts.workerInitTimeoutMs}ms`,
          ),
        );
      }, this.opts.workerInitTimeoutMs);

      // Spawn-phase `exit` listener. A worker that hard-exits during
      // init — plugin module-top-level `process.exit()`, OOM, segfault
      // — emits only `'exit'` (no `message`, and a clean exit doesn't
      // fire `'error'`). Without this listener the spawn promise would
      // neither resolve nor reject until the 60 s `initTimer` fired,
      // hanging `init()` and then mis-reporting the crash as an init
      // timeout. Reject immediately with the exit code instead. Removed
      // on `'ready'` so the permanent exit/respawn handler in
      // `attachOngoingHandlers` is the only one live afterward.
      const onExit = (code: number) => {
        clearTimeout(initTimer);
        reject(
          new Error(
            `worker exited during init (code=${code}) before sending ready`,
          ),
        );
      };
      const onMessage = (msg: { kind: string; [k: string]: unknown }) => {
        if (msg.kind === 'ready') {
          clearTimeout(initTimer);
          this.initializingWorkers.delete(worker);
          slot.ready = true;
          worker.off('message', onMessage);
          worker.off('exit', onExit);
          worker.off('error', onError);
          this.attachOngoingHandlers(slot);
          this.attachSlotRpc(slot);
          resolveOk(slot);
        } else if (msg.kind === 'init-error') {
          clearTimeout(initTimer);
          // This worker is already exiting. Preserve its cooperative grace
          // path instead of racing native teardown with another termination.
          this.initializingWorkers.delete(worker);
          worker.off('message', onMessage);
          worker.off('exit', onExit);
          // Keep `onError` attached. An UNHANDLED 'error' on a Worker is
          // re-thrown by Node as an uncaught exception in the host, so a
          // teardown fault after init-error (e.g. a plugin import's
          // floating rejection firing once the worker keeps running) would
          // crash the host. onError firing late here is a harmless no-op —
          // we've already rejected — but it keeps the error safety net up.
          // (The 'ready' path can drop onError because
          // `attachOngoingHandlers` installs a permanent replacement; this
          // path has none, so we must keep it.)
          //
          // Do NOT force-terminate here. `sendInitError` (lint-worker.ts)
          // has already set the worker's `process.exitCode = 1` and
          // dropped its inbound listener, so the thread is winding itself
          // down. Calling `terminate()` on a worker that is concurrently
          // tearing down its own native byte transport + piped stdio is a
          // prime trigger for the windows-latest native abort. Reject
          // immediately (init failed; message preserved), let the worker
          // exit on its own, and fall back to terminate() only if it
          // somehow doesn't exit within the grace window. `.unref()` the
          // fallback so it never holds the host's event loop open — a
          // stuck worker dies with the process anyway.
          const graceTimer = setTimeout(() => {
            void terminateWorker(worker);
          }, WORKER_EXIT_GRACE_MS);
          graceTimer.unref();
          worker.once('exit', () => {
            clearTimeout(graceTimer);
          });
          reject(new Error(`worker init failed: ${String(msg.message)}`));
        } else {
          // Unexpected pre-ready message — ignore.
        }
      };
      const onError = (err: Error) => {
        clearTimeout(initTimer);
        this.initializingWorkers.delete(worker);
        worker.off('exit', onExit);
        reject(new Error(`worker error during init: ${err.message}`));
      };
      worker.on('message', onMessage);
      worker.once('error', onError);
      worker.once('exit', onExit);
    });
  }

  /**
   * Wire post-init handlers: result routing, log-forwarding, and crash recovery.
   */
  private attachOngoingHandlers(slot: WorkerSlot): void {
    slot.worker.on('message', (msg: { kind: string; [k: string]: unknown }) => {
      if (msg.kind === 'type-bridge') {
        this.attachTypeBridge(slot, msg as unknown as OpenTypeServiceBridge);
        return;
      }
      if (msg.kind === 'config-loaded') {
        const taskId = msg.taskId as number;
        const p = slot.inflight.get(taskId);
        if (p) {
          const now = performance.now();
          // Enforce an elapsed deadline even if the periodic sweep timer has
          // not fired yet so a late `config-loaded` cannot reset an expired
          // import deadline into a fresh task deadline.
          if (now >= p.deadline) {
            this.handleTaskTimeout(slot, p);
            return;
          }
          if (typeof msg.configKey === 'string') {
            slot.loadedConfigKeys?.add(msg.configKey);
          }
          if (p.awaitingConfigLoad) {
            p.awaitingConfigLoad = false;
            p.timeoutPhase = 'task';
            p.timeoutMs = this.opts.taskTimeoutMs;
            p.deadline = now + this.opts.taskTimeoutMs;
          }
        } else if (typeof msg.configKey === 'string') {
          slot.loadedConfigKeys?.add(msg.configKey);
        }
        return;
      }
      // Note: the previous `kind: 'log'` branch is gone — plugin /
      // runner-internal `console.*` output now flows through the
      // worker's stdout/stderr streams (wired in `spawnWorker`), not
      // through postMessage.
      if (msg.kind === 'result') {
        const taskId = msg.taskId as number;
        const p = slot.inflight.get(taskId);
        // `if (!p) return` covers the late-result race: after a task
        // timeout the entry is deleted and the worker terminated, but
        // the worker can still deliver a pending result message before
        // its 'exit' event fires. `nextTaskId` is monotonic per-pool,
        // so the lookup is guaranteed to return either the original
        // (still-pending) PendingTask or undefined — never some other
        // task that happens to share the id.
        if (!p) return;
        // Enforce an elapsed deadline before accepting a late result that
        // arrived between periodic sweep ticks.
        if (performance.now() >= p.deadline) {
          this.handleTaskTimeout(slot, p);
          return;
        }
        slot.inflight.delete(taskId);
        this.onInflightRemoved();
        slot.typeBridge?.resetCancelledTask();
        this.cancelPool.release(p.cancelSlot);
        const result = msg.result as LintFileResult;
        this.releaseWave(p, !p.cancelled && !result.cancelled);
        p.resolve(result);
        // Worker is now idle — pull the next queued task onto it.
        // Without this kick a 100-task batch on 8 workers would never
        // progress past the first 8 tasks: each worker dispatches once
        // (from lintBatch), completes, then sits idle while 92 tasks
        // wait forever in the queue.
        this.kickQueue();
      }
    });

    slot.worker.on('error', (err) => {
      this.opts.onLog?.({
        level: 'error',
        source: 'runner',
        text: `worker error: ${err instanceof Error ? err.message : String(err)}`,
      });
    });

    slot.worker.on('exit', (code) => {
      // Reject all in-flight tasks on this worker.
      const clearedInflight = slot.inflight.size;
      for (const [, p] of slot.inflight) {
        this.cancelPool.release(p.cancelSlot);
        this.releaseWave(p, !p.cancelled);
        this.rejectPendingTask(p, new Error(`worker exited with code ${code}`));
      }
      slot.inflight.clear();
      if (clearedInflight > 0) {
        this.inflightCount = Math.max(0, this.inflightCount - clearedInflight);
        if (this.inflightCount === 0 && this.pendingQueue.length === 0) {
          this.stopTimeoutSweep();
        }
      }
      this.resetCongestedArrivalsIfQuiescent();
      this.closeSlotTypeBridge(slot);
      releaseSlotRpc(this, slot);
      slot.ready = false;
      slot.exited = true;

      const originWave = slot.condemnedAtWave ?? this.batchWave;
      slot.condemnedAtWave = undefined;

      // Respawn if we haven't exhausted the retry cap and we're still alive.
      if (!this.closed && slot.crashCount < this.opts.retryCap) {
        slot.crashCount++;
        slot.respawning = true;
        slot.respawnFailed = false;
        this.opts.onLog?.({
          level: 'warn',
          source: 'runner',
          text: `worker exited unexpectedly (code=${code}); respawning (try ${slot.crashCount}/${this.opts.retryCap})`,
        });
        // An embedding host may shut down from its log callback. Re-check
        // before constructing a replacement, after shutdown captured the
        // threads it owns and will await.
        if (this.closed) {
          slot.respawning = false;
          return;
        }
        this.spawnReplacementForSlot(slot, false, originWave);
      } else if (!this.closed && slot.crashCount >= this.opts.retryCap) {
        slot.respawnFailed = false;
        // An adaptive pool that warmed fewer than workerCount slots may still
        // have unallocated capacity (or a revivable sibling slot from an
        // earlier wave) to take over queued tasks before degrading.
        this.growForQueue();
        const hasActiveOrSpare =
          this.startingWorkers.size > 0 ||
          this.workers.some((s) => s.ready || s.respawning) ||
          (!this.growthDisabled &&
            (this.workers.length + this.startingWorkers.size <
              this.opts.workerCount ||
              this.workers.some((s) => this.isRevivableSlot(s))));
        this.opts.onLog?.({
          level: hasActiveOrSpare ? 'warn' : 'error',
          source: 'runner',
          text: hasActiveOrSpare
            ? `worker respawn cap reached (${this.opts.retryCap}); spare pool capacity available`
            : `worker respawn cap reached (${this.opts.retryCap}); pool degraded`,
        });
        this.drainQueueIfAllSlotsDegraded();
      }
    });
  }

  private spawnReplacementForSlot(
    slot: WorkerSlot,
    isRecoveryProbe = false,
    originWave = this.batchWave,
  ): void {
    // Replace this slot with a fresh worker. We re-use init's logic.
    //
    // Race window: this.closed can flip to true BETWEEN the caller's check
    // and the .then callback below (shutdown() called while spawnWorker is in
    // flight). The .then callback must re-check and tear down the freshly-built
    // worker if we've already shut down — otherwise the new worker_threads leak
    // past shutdown() returning, keeping the Node process alive. The resulting
    // promise is registered in `this.respawns` so shutdown() can AWAIT this
    // teardown rather than returning mid-boot.
    const respawnP = this.spawnWorker(slot.id, Boolean(slot.lazyConfigs)).then(
      (newSlot): void | Promise<void> => {
        slot.respawning = false;
        if (this.closed) {
          // Shutdown raced ahead. Terminate the new worker and
          // RETURN the terminate promise so an awaiting shutdown()
          // (via `this.respawns`) actually waits for the thread to
          // die instead of resolving while it's still booting.
          return terminateWorker(newSlot.worker).then(
            () => {
              /* terminated */
            },
            () => {
              /* best-effort */
            },
          );
        }
        // Preserve the unified replacement attempt count across replacements so retryCap caps.
        newSlot.crashCount = slot.crashCount;
        // Replace in the workers list at the same index (id position).
        const idx = this.workers.findIndex((w) => w.id === slot.id);
        if (idx >= 0) {
          this.workers[idx] = newSlot;
        } else {
          // The original slot is no longer in `this.workers` —
          // either init() failed before assigning (workers === [])
          // or shutdown moved on. Defense in depth alongside the
          // `closed = true` flip in init's failure path: even if
          // some future caller forgets to flip `closed`, this
          // branch makes sure the freshly spawned worker isn't
          // stranded as an orphan thread.
          terminateWorker(newSlot.worker).catch(() => {
            /* best-effort */
          });
          return;
        }
        if (originWave > this.lastFailedWave) {
          this.growthDisabled = false;
          this.failedRecoveryProbes = 0;
          this.prewarmFailed = false;
        }
        // Replacement is ready and idle — let it pick up queued
        // tasks that piled up while the original was respawning.
        this.kickQueue();
      },
      (err) => {
        slot.respawning = false;
        if (this.closed) return;
        slot.respawnFailed = slot.crashCount < this.opts.retryCap;
        this.opts.onLog?.({
          level: 'error',
          source: 'runner',
          text: `worker respawn failed: ${(err as Error).message}`,
        });
        // Respawn rejected: suppress further expansion during `originWave`
        // (avoiding duplicate init timeouts on broken configs). If a newer
        // `lintBatch()` arrived while this prior-wave respawn was in flight,
        // let that newer wave probe one recovery worker before checking
        // terminal degradation.
        this.lastFailedWave = Math.max(
          this.lastFailedWave,
          isRecoveryProbe ? this.batchWave : originWave,
        );
        this.growthDisabled = true;
        if (!isRecoveryProbe && this.batchWave > this.lastFailedWave) {
          this.growForQueue();
        }
        this.drainQueueIfAllSlotsDegraded();
      },
    );
    // Track the in-flight respawn so shutdown() can await it (and
    // the closed-branch teardown above) instead of returning while
    // the replacement thread is still booting.
    this.respawns.add(respawnP);
    void respawnP.finally(() => this.respawns.delete(respawnP));
  }

  private attachTypeBridge(slot: WorkerSlot, msg: OpenTypeServiceBridge): void {
    if (this.closed || slot.exited || !slot.ready || slot.typeBridge) {
      HostTypeBridge.reject(msg);
      return;
    }
    const bridge = HostTypeBridge.attach(
      msg,
      (taskId) => (this.closed ? undefined : slot.inflight.get(taskId)),
      (failed) => {
        if (slot.typeBridge === failed) slot.typeBridge = undefined;
      },
    );
    if (!bridge) return;
    slot.typeBridge = bridge;
    for (const p of slot.inflight.values()) {
      if (p.cancelled) {
        bridge.cancelTask(p.taskId);
      }
    }
  }

  /**
   * Last-chance drain for the "every worker exhausted its respawn
   * cap" terminal state. Iterates `pendingQueue`, releases each
   * cancel-slot, and resolves with `parseError: 'pool_degraded'` so
   * the host distinguishes this case from a normal `shutdown` /
   * `worker_crashed` per-task failure. Idempotent: if `pendingQueue`
   * is already empty, the loop is a no-op.
   */
  private drainQueueIfAllSlotsDegraded(): void {
    if (this.closed) return;
    if (this.startingWorkers.size > 0) return;
    // A slot is "potentially recoverable" if it's either currently
    // serving (`ready`) or in the middle of a respawn that might
    // succeed (`respawning`). Only when EVERY slot is terminally dead
    // is the pool unable to make progress and the queue safe to drain
    // with `pool_degraded`. Pre-fix the check was `some(s => s.ready)`,
    // which treated a mid-respawn slot identically to a permanently
    // dead one — so a multi-worker pool where slot A's respawn
    // rejected while slot B was still spawning would mis-drain the
    // queue even though B was about to come back.
    if (this.workers.some((s) => s.ready || s.respawning)) return;
    if (this.pendingQueue.length === 0) return;
    const measureEnd = this.adaptiveGrowth ? this.congestionTracker.size : 0;
    for (let i = 0, len = this.pendingQueue.length; i < len; i++) {
      const q = this.pendingQueue.at(i)!;
      if (this.adaptiveGrowth && q.measureEpoch === this.congestionEpoch) {
        q.measureEnd = measureEnd;
      }
      this.releaseWave(q, !q.cancelled);
      this.cancelPool.release(q.cancelSlot);
      q.resolve({
        filePath: q.filePath,
        diagnostics: [],
        fixes: [],
        suggestionsCount: 0,
        cancelled: q.cancelled,
        ...(q.cancelled ? {} : { parseError: 'pool_degraded' }),
      });
    }
    this.pendingQueue.clear();
    if (this.inflightCount === 0) this.stopTimeoutSweep();
    this.resetCongestedArrivalsIfQuiescent();
  }

  private rejectPendingTask(
    pending: PendingTask,
    err: Error,
    kind: 'crash' | 'shutdown' = 'crash',
  ): void {
    // Unify rejection shape with timeout: prefer a result-shaped failure over
    // a thrown error so callers mark only this file as plugin-lint-failed.
    // `parseError` prefix distinguishes shutdown from unexpected worker crash.
    const parseError =
      kind === 'shutdown' ? 'shutdown' : `worker_crashed: ${err.message}`;
    pending.resolve({
      filePath: pending.filePath,
      diagnostics: [],
      fixes: [],
      suggestionsCount: 0,
      cancelled: false,
      parseError,
    });
  }

  private ensureTimeoutSweep(): void {
    if (this.timeoutSweepTimer !== undefined || this.closed) return;
    const minTimeoutMs = Math.min(
      this.opts.taskTimeoutMs,
      this.opts.workerInitTimeoutMs,
    );
    const intervalMs = Math.min(
      250,
      Math.max(10, Math.floor(minTimeoutMs / 4)),
    );
    this.timeoutSweepTimer = setInterval(() => {
      this.sweepTimeouts();
    }, intervalMs);
    this.timeoutSweepTimer.unref();
  }

  private stopTimeoutSweep(): void {
    if (this.timeoutSweepTimer !== undefined) {
      clearInterval(this.timeoutSweepTimer);
      this.timeoutSweepTimer = undefined;
    }
  }

  private onInflightRemoved(): void {
    if (this.inflightCount > 0) {
      this.inflightCount--;
    }
    // Keep the shared sweep timer armed across back-to-back dequeues so a
    // single-worker pool doesn't clear and recreate setInterval on every file.
    if (this.inflightCount === 0 && this.pendingQueue.length === 0) {
      this.stopTimeoutSweep();
    }
  }

  private sweepTimeouts(): void {
    if (this.closed) {
      this.stopTimeoutSweep();
      return;
    }
    const now = performance.now();
    let activeCount = 0;
    let expired: Array<{ slot: WorkerSlot; pending: PendingTask }> | undefined;
    for (const slot of this.workers) {
      if (slot.inflight.size === 0) continue;
      for (const pending of slot.inflight.values()) {
        activeCount++;
        if (now >= pending.deadline) {
          (expired ??= []).push({ slot, pending });
        }
      }
    }
    if (expired !== undefined) {
      for (const { slot, pending } of expired) {
        if (this.closed) break;
        this.handleTaskTimeout(slot, pending);
      }
    } else if (activeCount === 0) {
      this.inflightCount = 0;
      this.stopTimeoutSweep();
    }
  }

  private handleTaskTimeout(slot: WorkerSlot, pending: PendingTask): void {
    const { taskId, cancelSlot, timeoutMs, timeoutPhase } = pending;
    if (!slot.inflight.has(taskId)) return;
    // Signal cooperative cancellation BEFORE closing bridge / aborting SHM
    // slot, and defer releasing cancelSlot until the worker exits so a live
    // synchronous worker call never observes a recycled slot.
    this.cancelPool.cancel(cancelSlot);
    this.closeSlotTypeBridge(slot);
    // Timeout fired: terminate the worker (its exit handler triggers
    // respawn) and fail just this task. Under the queue model each worker
    // has concurrency cap = 1, so there are no sibling inflight tasks on
    // this worker to reject.
    slot.inflight.delete(taskId);
    this.onInflightRemoved();
    this.releaseWave(pending, !pending.cancelled);
    this.resetCongestedArrivalsIfQuiescent();
    if (slot.exited) {
      this.cancelPool.release(cancelSlot);
    } else {
      slot.worker.once('exit', () => {
        this.cancelPool.release(cancelSlot);
      });
    }
    // Mark the slot not-ready SYNCHRONOUSLY before yielding. The
    // exit handler (which sets ready=false during real cleanup)
    // runs async on the worker's 'exit' event — until that fires,
    // kickQueue would see this still-alive-looking slot, hand it
    // the next queued task, and the postMessage would then fail
    // because the worker is mid-terminate. The cascade would
    // mis-tag every task post-terminate as `postMessage_failed`
    // instead of `worker_crashed`. Setting ready=false here
    // closes the race window.
    slot.ready = false;
    slot.condemnedAtWave = this.batchWave;
    // Also mark the slot respawning SYNCHRONOUSLY when the exit
    // handler will actually respawn it. Gate IDENTICALLY to the exit
    // handler's respawn decision (`crashCount < retryCap` before increment).
    if (slot.crashCount < this.opts.retryCap) {
      slot.respawning = true;
    }
    this.opts.onLog?.({
      level: 'warn',
      source: 'runner',
      text:
        timeoutPhase === 'init'
          ? `worker config init timed out after ${timeoutMs}ms; terminating worker`
          : `worker task timed out after ${timeoutMs}ms; terminating worker`,
    });
    // Reject this task with a "plugin-lint-failed"-shaped result.
    pending.resolve({
      filePath: pending.filePath,
      diagnostics: [],
      fixes: [],
      suggestionsCount: 0,
      cancelled: false,
      parseError: 'task_timeout',
    });
    // Force termination — exit handler respawns.
    void terminateWorker(slot.worker);
  }

  /**
   * Post one queued task to a specific (idle) worker slot. Caller is
   * `kickQueue`, which has already verified the slot is ready +
   * idle. taskId / cancelSlot were allocated at `lintBatch` enqueue
   * time, so cancellation works against queued AND inflight tasks.
   *
   * The per-task deadline starts HERE — when the worker actually
   * takes the task off the queue — not at enqueue time. A single shared
   * periodic sweep checks `slot.inflight` deadlines while tasks are active,
   * avoiding per-file `setTimeout`/`clearTimeout` churn.
   *
   * Returns `true` when the message was posted to the worker, or `false`
   * when the task failed before or during `postMessage` (so `kickQueue`
   * does not reuse the same slot within the same synchronous pass).
   */
  private dispatchToWorker(slot: WorkerSlot, q: QueuedTask): boolean {
    const {
      task,
      filePath,
      configKey: taskConfigKey,
      typeSession,
      checkerSession,
      metadataErrorMessage,
      taskId,
      cancelSlot,
      resolve: resolveOk,
    } = q;

    if (metadataErrorMessage !== undefined) {
      this.releaseWave(q, !q.cancelled);
      this.resetCongestedArrivalsIfQuiescent();
      this.cancelPool.release(cancelSlot);
      resolveOk({
        filePath,
        diagnostics: [],
        fixes: [],
        suggestionsCount: 0,
        cancelled: false,
        parseError: `postMessage_failed: ${metadataErrorMessage}`,
      });
      queueMicrotask(() => {
        this.kickQueue();
      });
      return false;
    }

    const awaitingConfigLoad =
      slot.lazyConfigs === true &&
      this.declaredConfigKeys.has(taskConfigKey) &&
      !(slot.loadedConfigKeys?.has(taskConfigKey) ?? false);

    const timeoutPhase: 'init' | 'task' = awaitingConfigLoad ? 'init' : 'task';
    const timeoutMs = awaitingConfigLoad
      ? this.opts.workerInitTimeoutMs
      : this.opts.taskTimeoutMs;

    const pending: PendingTask = {
      taskId,
      filePath,
      cancelSlot,
      cancelled: false,
      awaitingConfigLoad,
      timeoutPhase,
      timeoutMs,
      deadline: performance.now() + timeoutMs,
      typeServices: q.typeServices,
      typeSession,
      checkerSession,
      wave: q.wave,
      measureEpoch: q.measureEpoch,
      measureStart: q.measureStart,
      measureEnd: q.measureEnd,
      waveReleased: q.waveReleased,
      resolve: resolveOk,
    };
    slot.inflight.set(taskId, pending);
    this.inflightCount++;
    this.ensureTimeoutSweep();

    // postMessage can throw before the message is dispatched:
    //   - structuredClone failure (unserializable field in `task`)
    //   - worker died between kickQueue selection and now (race)
    //   - allocator pressure / Node bug
    //
    // Without a catch, the throw escapes the synchronous caller (the
    // result is a thrown sync error rather than a resolved Promise),
    // but the bookkeeping above (timer scheduled, cancelSlot acquired,
    // inflight.set) is never undone. The timer would later fire, find
    // a taskId still on this slot, and attempt to
    // `slot.worker.terminate()` on a possibly-already-replaced slot —
    // at best wasted work, at worst spurious termination of an
    // innocent successor.
    try {
      const contextId = q.ruleContextId;
      if (contextId === undefined) {
        const message = {
          kind: 'task' as const,
          taskId,
          cancelSlot,
          request: task,
        };
        const transfer = takeTransferableTaskFrame(task);
        if (transfer) {
          slot.worker.postMessage(message, [transfer]);
        } else {
          slot.worker.postMessage(message);
        }
      } else {
        const { configKey, cwd, rules, ...restRequest } = task;
        const langKey = getInternedEnvKey(restRequest.languageOptions);
        const settingsKey = getInternedEnvKey(restRequest.settings);

        let langCache: Map<string, number> | undefined;
        let langPlan: InternedSlotPlan | undefined;
        if (langKey !== undefined) {
          langCache = slot.internedLanguageOptions ?? new Map<string, number>();
          langPlan = planInternedSlot(langCache, langKey);
        }

        let settingsCache: Map<string, number> | undefined;
        let settingsPlan: InternedSlotPlan | undefined;
        if (settingsKey !== undefined) {
          settingsCache = slot.internedSettings ?? new Map<string, number>();
          settingsPlan = planInternedSlot(settingsCache, settingsKey);
        }

        const request: CompactFileLintInput =
          langPlan !== undefined || settingsPlan !== undefined
            ? {
                ...restRequest,
                ...(langPlan !== undefined
                  ? { languageOptions: undefined }
                  : {}),
                ...(settingsPlan !== undefined ? { settings: undefined } : {}),
              }
            : restRequest;
        const message: WorkerTask = {
          kind: 'task',
          taskId,
          cancelSlot,
          contextId,
          request,
        };
        if (slot.ruleContextId !== contextId) {
          message.registerContext = { configKey, cwd, rules };
        }
        if (langPlan !== undefined) {
          message.languageOptionsId = langPlan.id;
          if (langPlan.register) {
            message.registerLanguageOptions = restRequest.languageOptions;
          }
        }
        if (settingsPlan !== undefined) {
          message.settingsId = settingsPlan.id;
          if (settingsPlan.register) {
            message.registerSettings = restRequest.settings;
          }
        }
        const transfer = takeTransferableFrameBuffer(restRequest.frame);
        if (transfer) {
          slot.worker.postMessage(message, [transfer]);
        } else {
          slot.worker.postMessage(message);
        }
        // A failed structured clone leaves the worker on its previous plan/tables.
        slot.ruleContextId = contextId;
        if (
          langKey !== undefined &&
          langCache !== undefined &&
          langPlan !== undefined
        ) {
          commitInternedSlot(langCache, langKey, langPlan);
          slot.internedLanguageOptions = langCache;
        }
        if (
          settingsKey !== undefined &&
          settingsCache !== undefined &&
          settingsPlan !== undefined
        ) {
          commitInternedSlot(settingsCache, settingsKey, settingsPlan);
          slot.internedSettings = settingsCache;
        }
      }
      if (pending.checkerSession) slot.typeSessions.add(pending.checkerSession);
      return true;
    } catch (err) {
      if (slot.inflight.delete(taskId)) {
        this.onInflightRemoved();
      }
      this.releaseWave(pending, !pending.cancelled);
      this.resetCongestedArrivalsIfQuiescent();
      this.cancelPool.release(cancelSlot);
      // postMessage throws in TWO distinct scenarios that look the
      // same at this catch site but are very different operationally:
      //
      //   1. `DataCloneError` — the SPECIFIC `task` payload contains
      //      something structured-clone can't transfer (a function
      //      on rule.meta, a circular ref, etc.). The worker thread
      //      itself is alive and healthy; only THIS task is poison.
      //      The next queued task is a normal LintTask and will
      //      postMessage fine. Keep `ready = true` so the slot keeps
      //      draining the queue.
      //
      //   2. `Worker is not running` (and any other catch reason) —
      //      the worker really did die between pickup and postMessage
      //      (rare race). Set `ready = false` so kickQueue stops
      //      dispatching to this dead slot synchronously. Without
      //      this, the synchronous `kickQueue()` below would
      //      immediately re-dispatch the next pending task to the
      //      same dead slot, postMessage would throw again, the
      //      catch would recurse — every queued task on this slot's
      //      next round-robin pass would be mis-tagged
      //      `postMessage_failed` instead of `worker_crashed` (which
      //      is what the eventual 'exit' handler stamps).
      const errName =
        err instanceof Error
          ? err.name
          : typeof err === 'object' && err !== null && 'name' in err
            ? String((err as { name: unknown }).name)
            : '';
      const errMessage = err instanceof Error ? err.message : String(err);
      if (errName !== 'DataCloneError') {
        slot.ready = false;
        if (!slot.exited) {
          slot.condemnedAtWave = this.batchWave;
          if (slot.crashCount < this.opts.retryCap) {
            slot.respawning = true;
          }
          void terminateWorker(slot.worker);
        }
      }
      resolveOk({
        filePath,
        diagnostics: [],
        fixes: [],
        suggestionsCount: 0,
        cancelled: false,
        parseError: `postMessage_failed: ${errMessage}`,
      });
      // Re-drain the queue, DEFERRED via `queueMicrotask` rather than a
      // direct call (#2). For DataCloneError the slot stays ready and
      // kickQueue re-dispatches the next queued task here; if that task is
      // ALSO non-cloneable a synchronous call recurses
      // (kickQueue → dispatch → catch → kickQueue → …) and overflows the
      // stack on a batch of many poison tasks — turning per-file
      // degradation into a batch-wide `RangeError`. The microtask hop gives
      // each re-dispatch a fresh stack frame, so every poison file degrades
      // to `postMessage_failed` independently. For the dead-worker case
      // ready=false makes kickQueue skip this slot until 'exit' + respawn.
      queueMicrotask(() => {
        this.kickQueue();
      });
      return false;
    }
  }
}
