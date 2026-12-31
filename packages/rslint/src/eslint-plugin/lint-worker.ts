/* rslint-disable @typescript-eslint/no-unsafe-type-assertion */
/**
 * Worker-thread entry for the runner.
 *
 * Lifecycle:
 *
 *   parent ──spawn(workerData={configs, cancelSab})──▶
 *     1. await loadPluginsFromConfigs(configs) — each ConfigDescriptor
 *        is imported once, the resulting plugin set is cached per
 *        configDirectory for the worker's entire lifetime
 *     2. send {kind:'ready'} to parent
 *     3. on every {kind:'task'} message:
 *          - resolve a registered rule plan or select plugins by configKey
 *          - run lintFileWithContext()
 *          - postMessage {kind:'result', taskId, result}
 *     4. on {kind:'shutdown'} → process.exit(0)
 *
 * Note: plugin `console.*` is intentionally NOT patched in-process
 * (see the longer comment around the init block). The host captures
 * the worker's stdout/stderr streams and forwards them to `onLog`.
 *
 * If init fails (config import error, Node version too old, etc.) the
 * worker sends {kind:'init-error', message} and exits non-zero.
 */

import { createRequire } from 'node:module';
import { fileURLToPath } from 'node:url';
import { parentPort, workerData } from 'node:worker_threads';

import {
  lintFileWithContext,
  prepareLintContext,
  registerLazyTypeServices,
  type CompactFileLintInput,
  type LintFileResult,
  type LintContext,
  type PreparedLintContext,
} from './linter/ecma-language-plugin.js';
import type { LanguageOptions } from './linter/context.js';
import { clonePlainJsonOrStructured } from './linter/options-defaults.js';
import {
  loadPluginsFromConfigs,
  verifyConfigFingerprints,
  type LoadedPlugins,
} from './plugin/plugin-loader.js';
import { viewForSlot } from './cancel-flag.js';
import type { WorkerRuleSeed, WorkerTask } from './worker-pool.js';
import type { ConfigDescriptor } from './types.js';
import type { PluginFileTypeServices } from './plugin/type-service-protocol.js';
import type { WorkerTypeServices } from './type-service-worker.js';
import type { WorkerRpcDescriptor } from '../native/types.js';
import {
  FrameCancelled,
  checkFrameCancellation,
  releaseFrameNodes,
  type DecodedFrame,
} from '../languages/js/frame.js';
import { clonePlainGlobals } from '../languages/js/scope-factory.js';

// ─── Worker bootstrap data ──────────────────────────────────────────────

interface WorkerInitData {
  /** SAB shared with main thread; viewForSlot picks one Int32 view per task. */
  cancelSab?: SharedArrayBuffer;
  /**
   * List of rslint config files this worker is responsible for. Worker
   * imports each one at init via `loadPluginsFromConfigs`, caches the
   * result keyed by `configDirectory`, and uses `request.configKey` to
   * pick the right `LoadedPlugins` per task.
   */
  configs: ConfigDescriptor[];
  /**
   * When true (multi-config expansion workers), verify fingerprints on init
   * and lazily import each `configDirectory` only when a task selects it.
   */
  lazyConfigs?: boolean;
  /** Optional leased shared-memory RPC slot for direct Worker↔Go type queries. */
  rpc?: WorkerRpcDescriptor;
}

// ─── Messages ──────────────────────────────────────────────────────────

interface ShutdownMessage {
  kind: 'shutdown';
}

type InboundMessage =
  | WorkerTask
  | ShutdownMessage
  | { kind: 'retire-types'; sessions: string[] }
  | { kind: 'attach-rpc'; rpc: WorkerRpcDescriptor };

interface ReadyMessage {
  kind: 'ready';
}
interface InitErrorMessage {
  kind: 'init-error';
  message: string;
}
interface ConfigLoadedMessage {
  kind: 'config-loaded';
  taskId: number;
  configKey: string;
}
interface ResultMessage {
  kind: 'result';
  taskId: number;
  result: LintFileResult;
}
// ─── Worker implementation ─────────────────────────────────────────────

if (!parentPort) {
  // Not running as a worker — refuse to bootstrap. (The main thread import
  // path doesn't trigger top-level execution because nothing here runs at
  // import-time outside this guard.)
  throw new Error('lint-worker.ts loaded outside a worker_thread context');
}

// Plugin `console.*` output is NOT monkey-patched here. The main
// thread spawns this worker with `{ stdout: true, stderr: true }`
// (see `worker-pool.ts::spawnWorker`); native console behavior is
// preserved inside the worker, and the captured streams are
// forwarded to the host's `onLog` channel from there. Patching
// console in-process would have altered plugin-visible behavior
// (e.g. `console.assert(true)` becoming non-silent), so we
// intentionally don't.

// ── 1. Init: load plugins ──
//
// configs-flow: `data.configs[]` is a list of rslint config files.
// Each is imported once and the resulting plugin set is stored in
// `loadedPluginsByDir`, keyed by `configDirectory`. The per-task
// dispatcher uses `request.configKey` to pick the right
// `LoadedPlugins`. Each config's plugins are naturally anchored at
// the config file's own location (Node's ESM resolver walks
// node_modules from the config file's directory), so monorepos with
// independent plugin installs per sub-package route correctly.
let loadedPluginsByDir: Map<string, LoadedPlugins> = new Map();
let pendingConfigsByDir: Map<string, ConfigDescriptor[]> | undefined;
let declaredConfigKeys: string[] = [];

const init = async () => {
  const data = workerData as WorkerInitData;
  const seenKeys = new Set<string>();
  declaredConfigKeys = [];
  for (const cfg of data.configs) {
    if (!seenKeys.has(cfg.configDirectory)) {
      seenKeys.add(cfg.configDirectory);
      declaredConfigKeys.push(cfg.configDirectory);
    }
  }
  try {
    if (data.lazyConfigs) {
      await verifyConfigFingerprints(data.configs);
      const pending = new Map<string, ConfigDescriptor[]>();
      for (const cfg of data.configs) {
        const list = pending.get(cfg.configDirectory);
        if (list) list.push(cfg);
        else pending.set(cfg.configDirectory, [cfg]);
      }
      pendingConfigsByDir = pending;
      loadedPluginsByDir = new Map();
    } else {
      loadedPluginsByDir = await loadPluginsFromConfigs(data.configs);
      pendingConfigsByDir = undefined;
    }
  } catch (err) {
    sendInitError((err as Error)?.message ?? String(err));
    return;
  }
  const ready: ReadyMessage = { kind: 'ready' };
  parentPort!.postMessage(ready);
};

function sendInitError(message: string): void {
  const m: InitErrorMessage = { kind: 'init-error', message };
  parentPort!.postMessage(m);
  // Setting `process.exitCode` instead of calling `process.exit(1)`
  // lets the current event loop drain naturally before the worker
  // terminates. The previous `setImmediate(() => process.exit(1))`
  // assumed Node's MessagePort flush ordering would deliver the
  // init-error message before the immediate fires; that holds in
  // practice but the spec doesn't guarantee it. Exit-code semantics
  // are identical (non-zero exit signals init failure to the
  // parent's WorkerPool spawn handler) and the parent gets the
  // structured `init-error` message reliably.
  process.exitCode = 1;
  // Remove the inbound message listener so the worker doesn't keep
  // the event loop alive waiting for tasks it will never service.
  parentPort?.removeAllListeners('message');
}

let typeServices: WorkerTypeServices | undefined;
type WorkerTypeServicesCtor = typeof WorkerTypeServices;
let cachedWorkerTypeServicesCtor: WorkerTypeServicesCtor | undefined;
const workerRequire = createRequire(import.meta.url);
const TYPE_SERVICE_WORKER_CHUNK = './type-service-worker.cjs';

const initData = workerData as WorkerInitData;
const cancelSab = initData.cancelSab;
let workerRpc: WorkerRpcDescriptor | undefined = initData.rpc;
let closing = false;

function ensureWorkerTypeServices(): WorkerTypeServices {
  if (typeServices !== undefined) return typeServices;
  if (cachedWorkerTypeServicesCtor === undefined) {
    const chunkPath = fileURLToPath(
      new URL(
        /* rspackIgnore: true */ TYPE_SERVICE_WORKER_CHUNK,
        import.meta.url,
      ),
    );
    const mod = workerRequire(chunkPath) as {
      WorkerTypeServices: WorkerTypeServicesCtor;
    };
    cachedWorkerTypeServicesCtor = mod.WorkerTypeServices;
  }
  typeServices = new cachedWorkerTypeServicesCtor(parentPort!, workerRpc);
  return typeServices;
}

type WorkerFileTypesHandle = ReturnType<WorkerTypeServices['file']>;
type WorkerParserServices = ReturnType<WorkerFileTypesHandle['services']>;
type WorkerTypedParserServices = Extract<
  WorkerParserServices,
  { getTypeAtLocation: (...args: never[]) => unknown }
>;
type WorkerParserOptions = Parameters<WorkerFileTypesHandle['services']>[1];

/**
 * Lightweight per-file facade for BOTH `syntaxOnly: true` and typed
 * (`syntaxOnly !== true`) files. Preserves the exact `WorkerTypeServices.file`
 * property surface (including plain own `{ get, has }` map objects safe for
 * destructuring and the own `get program()` accessor on typed files) without
 * loading or evaluating `type-service-worker.cjs` unless a rule actually
 * invokes a map, reads `.program`, or calls a typed service method.
 */
class LazyFileTypeServicesLease {
  readonly #input: PluginFileTypeServices;
  readonly #taskId: number;
  readonly #cancelFlag: Int32Array | undefined;
  #frame: DecodedFrame | undefined;
  #parserOptions: WorkerParserOptions | undefined;
  #realFile: WorkerFileTypesHandle | undefined;
  #realServices: WorkerParserServices | undefined;
  // Mirrors `WorkerTypeServices.file`'s `session()` closure: once a typed
  // file resolves its session `ProgramView` while active, subsequent `.program`
  // reads on a cached `parserServices` object keep returning that session-level
  // `ProgramView` even after the file closes, without retaining the closed
  // file's `DecodedFrame` or node maps.
  #cachedProgram: WorkerParserServices['program'] | undefined;
  #closed = false;

  constructor(
    input: PluginFileTypeServices,
    taskId: number,
    cancelFlag: Int32Array | undefined,
  ) {
    this.#input = input;
    this.#taskId = taskId;
    this.#cancelFlag = cancelFlag;
  }

  get materialized(): boolean {
    return this.#realFile !== undefined;
  }

  readonly services = (
    parsed: DecodedFrame,
    parserOptions?: WorkerParserOptions,
  ): WorkerParserServices => {
    this.#frame = parsed;
    this.#parserOptions = parserOptions;
    const readProgram = () => this.readProgram();
    const maps = {
      esTreeNodeToTSNodeMap: {
        get: (node: object) => {
          const res = this.materialize().esTreeNodeToTSNodeMap.get(
            node as never,
          );
          this.captureProgramIfActive();
          return res;
        },
        has: (node: object) => {
          const res = this.materialize().esTreeNodeToTSNodeMap.has(
            node as never,
          );
          this.captureProgramIfActive();
          return res;
        },
      },
      tsNodeToESTreeNodeMap: {
        get: (node: object) => {
          const res = this.materialize().tsNodeToESTreeNodeMap.get(node);
          this.captureProgramIfActive();
          return res;
        },
        has: (node: object) => {
          const res = this.materialize().tsNodeToESTreeNodeMap.has(node);
          this.captureProgramIfActive();
          return res;
        },
      },
    };
    const facade = (this.#input.syntaxOnly === true
      ? {
          ...maps,
          program: null,
          emitDecoratorMetadata:
            (parserOptions?.emitDecoratorMetadata ??
              this.#input.emitDecoratorMetadata === true) === true,
          experimentalDecorators:
            (parserOptions?.experimentalDecorators ??
              this.#input.experimentalDecorators === true) === true,
          isolatedDeclarations:
            (parserOptions?.isolatedDeclarations ??
              this.#input.isolatedDeclarations === true) === true,
        }
      : {
          ...maps,
          get program() {
            return readProgram();
          },
          getContextualType: (
            ...args: Parameters<WorkerTypedParserServices['getContextualType']>
          ) => {
            const res = this.materializeTyped().getContextualType(...args);
            this.captureProgramIfActive();
            return res;
          },
          getResolvedSignature: (
            ...args: Parameters<
              WorkerTypedParserServices['getResolvedSignature']
            >
          ) => {
            const res = this.materializeTyped().getResolvedSignature(...args);
            this.captureProgramIfActive();
            return res;
          },
          getTypeAtLocation: (
            ...args: Parameters<WorkerTypedParserServices['getTypeAtLocation']>
          ) => {
            const res = this.materializeTyped().getTypeAtLocation(...args);
            this.captureProgramIfActive();
            return res;
          },
          getSymbolAtLocation: (
            ...args: Parameters<
              WorkerTypedParserServices['getSymbolAtLocation']
            >
          ) => {
            const res = this.materializeTyped().getSymbolAtLocation(...args);
            this.captureProgramIfActive();
            return res;
          },
          getTypeFromTypeNode: (
            ...args: Parameters<
              WorkerTypedParserServices['getTypeFromTypeNode']
            >
          ) => {
            const res = this.materializeTyped().getTypeFromTypeNode(...args);
            this.captureProgramIfActive();
            return res;
          },
          getTypeOfSymbolAtLocation: (
            ...args: Parameters<
              WorkerTypedParserServices['getTypeOfSymbolAtLocation']
            >
          ) => {
            const res = this.materializeTyped().getTypeOfSymbolAtLocation(
              ...args,
            );
            this.captureProgramIfActive();
            return res;
          },
          emitDecoratorMetadata: this.#input.emitDecoratorMetadata === true,
          experimentalDecorators: this.#input.experimentalDecorators === true,
          isolatedDeclarations: this.#input.isolatedDeclarations === true,
        }) as unknown as WorkerParserServices;
    registerLazyTypeServices(facade, this);
    return facade;
  };

  readProgram(): WorkerParserServices['program'] {
    if (this.#cachedProgram !== undefined) {
      return this.#cachedProgram;
    }
    const program = this.materialize().program;
    this.#cachedProgram = program;
    return program;
  }

  captureProgramIfActive(): void {
    if (
      this.#cachedProgram === undefined &&
      this.#realServices !== undefined &&
      this.#input.syntaxOnly !== true
    ) {
      this.#cachedProgram = this.#realServices.program;
    }
  }

  materialize(): WorkerParserServices {
    if (this.#closed) {
      throw new Error('file type services are closed');
    }
    checkFrameCancellation(this.#cancelFlag);
    if (closing) throw new FrameCancelled();
    if (this.#realServices !== undefined) {
      return this.#realServices;
    }
    if (this.#frame === undefined) {
      throw new Error('file type services are closed');
    }
    const workerTypes = ensureWorkerTypeServices();
    const realFile = workerTypes.file(
      this.#input,
      this.#taskId,
      this.#cancelFlag,
    );
    this.#realFile = realFile;
    try {
      this.#realServices = realFile.services(this.#frame, this.#parserOptions);
    } catch (err) {
      realFile.close();
      this.#realFile = undefined;
      throw err;
    }
    return this.#realServices;
  }

  materializeTyped(): WorkerTypedParserServices {
    return this.materialize() as WorkerTypedParserServices;
  }

  close(): void {
    const frame = this.#frame;
    this.#closed = true;
    this.#frame = undefined;
    this.#parserOptions = undefined;
    this.#realFile?.close();
    this.#realFile = undefined;
    this.#realServices = undefined;
    if (frame !== undefined) {
      releaseFrameNodes(frame);
    }
  }
}

type ActiveFileTypeServices = LazyFileTypeServicesLease | WorkerFileTypesHandle;

function openFileTypeServices(
  input: PluginFileTypeServices,
  taskId: number,
  cancelFlag: Int32Array | undefined,
): ActiveFileTypeServices {
  checkFrameCancellation(cancelFlag);
  if (closing) throw new FrameCancelled();
  // Once type-service-worker.cjs has already been loaded on an earlier file
  // (for example, when a rule cached `parserServices.program`), activate this
  // file's lease eagerly so session-level handles see an active file lease even
  // if a rule uses a cached handle before reading `ctx.sourceCode.parserServices`.
  if (typeServices !== undefined) {
    return typeServices.file(input, taskId, cancelFlag);
  }
  return new LazyFileTypeServicesLease(input, taskId, cancelFlag);
}

// Cache length-1 Int32Array views over the growable cancel SAB for low slot
// indices (which CancelFlagPool recycles via a LIFO stack), avoiding per-file
// typed-array allocations on the hot path.
const CANCEL_VIEW_CACHE_MAX_SLOT = 1024;
const cancelFlagViews: Array<Int32Array | undefined> = [];

function getCancelFlagView(slot: number): Int32Array | undefined {
  if (!cancelSab || slot < 0) return undefined;
  if (slot < CANCEL_VIEW_CACHE_MAX_SLOT) {
    let view = cancelFlagViews[slot];
    if (view === undefined) {
      view = viewForSlot(cancelSab, slot);
      cancelFlagViews[slot] = view;
    }
    return view;
  }
  return viewForSlot(cancelSab, slot);
}

// Go groups files by rule configuration. Keep only the current plan and
// select it synchronously before awaiting type services for an individual file.
let activePlan:
  | {
      id: string;
      configKey: string;
      value: PreparedLintContext | WorkerRuleSeed;
    }
  | undefined;

// Bounded per-worker tables of interned languageOptions & settings sent once
// per unique Go config map on native compact tasks.
const internedLanguageOptions: Array<LanguageOptions | undefined> = [];
const internedSettings: Array<Record<string, unknown> | undefined> = [];

function selectPlugins(configKey?: string): LoadedPlugins | string {
  const key = configKey ?? '';
  return (
    loadedPluginsByDir.get(key) ??
    `worker: configKey ${JSON.stringify(key)} not declared in workerData.configs[]; known: [${declaredConfigKeys.join(', ')}]`
  );
}

async function ensureConfigLoaded(
  configKey: string | undefined,
  cancelFlag: Int32Array | undefined,
): Promise<boolean> {
  if (configKey === undefined || pendingConfigsByDir === undefined) {
    return false;
  }
  if (loadedPluginsByDir.has(configKey)) return false;
  const descriptors = pendingConfigsByDir.get(configKey);
  if (descriptors === undefined) return false;
  checkFrameCancellation(cancelFlag);
  const loaded = await loadPluginsFromConfigs(descriptors);
  checkFrameCancellation(cancelFlag);
  if (closing) throw new FrameCancelled();
  for (const [dir, plugins] of loaded) {
    loadedPluginsByDir.set(dir, plugins);
  }
  pendingConfigsByDir.delete(configKey);
  return true;
}

function resolveContext(msg: WorkerTask): LintContext | string {
  if (msg.contextId === undefined) {
    // Settings can refer back to a public task. Snapshot its top-level
    // fields just like the file input, preserving aliases inside the task.
    const { configKey, cwd, rules } = msg.request;
    const selected = selectPlugins(configKey);
    return typeof selected === 'string'
      ? selected
      : { seed: { cwd, rules }, loadedPlugins: selected };
  }
  const { contextId } = msg;
  if (activePlan?.id !== contextId)
    return `worker: contextId ${contextId} not registered`;
  const current = activePlan.value;
  if ('ruleSlots' in current) return current;
  const selected = selectPlugins(current.configKey);
  if (typeof selected === 'string') return selected;
  const prepared = prepareLintContext(current, selected);
  activePlan.value = prepared;
  return prepared;
}

// ── 2. Task dispatch ──
parentPort.on('message', (msg: InboundMessage) => {
  handleInboundMessage(msg);
});

type ResolvedTaskExecution =
  | { readonly errorResult: LintFileResult }
  | {
      readonly errorResult?: undefined;
      readonly context: LintContext;
      readonly languageOptions: LanguageOptions | undefined;
      readonly settings: Record<string, unknown> | undefined;
    };

function resolveTaskExecution(msg: WorkerTask): ResolvedTaskExecution {
  const context = resolveContext(msg);
  if (typeof context === 'string') {
    return {
      errorResult: {
        filePath: msg.request.filePath,
        diagnostics: [],
        fixes: [],
        suggestionsCount: 0,
        cancelled: false,
        parseError: context,
      },
    };
  }
  let languageOptions = msg.request.languageOptions;
  let settings = msg.request.settings;
  let internError: string | undefined;
  if (msg.contextId !== undefined) {
    if (msg.languageOptionsId !== undefined) {
      const shared = internedLanguageOptions[msg.languageOptionsId];
      if (shared === undefined) {
        internError = `worker: languageOptionsId ${msg.languageOptionsId} not registered`;
      } else {
        // Shallow 1-level copy per file with a genuine plain per-file
        // `globals` object (never a Proxy, so `structuredClone` works)
        // linked to the immutable backing snapshot so unmodified files
        // hit scope-factory's pre-merged globals cache cleanly.
        const sharedGlobals = shared.globals;
        const sharedParserOptions = shared.parserOptions;
        languageOptions = {
          ...shared,
          ...(sharedGlobals !== undefined &&
          sharedGlobals !== null &&
          typeof sharedGlobals === 'object'
            ? { globals: clonePlainGlobals(sharedGlobals) }
            : {}),
          ...(sharedParserOptions !== undefined &&
          sharedParserOptions !== null &&
          typeof sharedParserOptions === 'object'
            ? {
                parserOptions: clonePlainJsonOrStructured(sharedParserOptions),
              }
            : {}),
        };
      }
    }
    if (internError === undefined && msg.settingsId !== undefined) {
      const shared = internedSettings[msg.settingsId];
      if (shared === undefined) {
        internError = `worker: settingsId ${msg.settingsId} not registered`;
      } else {
        settings = clonePlainJsonOrStructured(shared);
      }
    }
  }
  if (internError !== undefined) {
    return {
      errorResult: {
        filePath: msg.request.filePath,
        diagnostics: [],
        fixes: [],
        suggestionsCount: 0,
        cancelled: false,
        parseError: internError,
      },
    };
  }
  return { context, languageOptions, settings };
}

function buildWorkerExceptionResult(
  filePath: string,
  err: unknown,
): LintFileResult {
  return {
    filePath,
    diagnostics: [],
    fixes: [],
    suggestionsCount: 0,
    cancelled: err instanceof FrameCancelled,
    parseError:
      err instanceof FrameCancelled
        ? undefined
        : `worker exception: ${(err as Error)?.message ?? err}`,
  };
}

function runTaskSync(
  msg: WorkerTask,
  cancelFlag: Int32Array | undefined,
): void {
  let result: LintFileResult;
  let fileTypes: ActiveFileTypeServices | undefined;
  try {
    const resolved = resolveTaskExecution(msg);
    if (resolved.errorResult !== undefined) {
      result = resolved.errorResult;
    } else {
      if (msg.request.typeServices) {
        fileTypes = openFileTypeServices(
          msg.request.typeServices,
          msg.taskId,
          cancelFlag,
        );
      }
      const { context, languageOptions, settings } = resolved;
      const fileInput: CompactFileLintInput =
        languageOptions !== msg.request.languageOptions ||
        settings !== msg.request.settings ||
        cancelFlag !== undefined
          ? { ...msg.request, languageOptions, settings, cancelFlag }
          : msg.request;
      result = lintFileWithContext(fileInput, context, fileTypes?.services);
    }
  } catch (err) {
    // The runner captures expected errors internally; this catch
    // is purely belt-and-suspenders so a programming bug or broken
    // plugin metadata getter doesn't kill the worker.
    result = buildWorkerExceptionResult(msg.request.filePath, err);
  } finally {
    fileTypes?.close();
  }
  const out: ResultMessage = { kind: 'result', taskId: msg.taskId, result };
  if (!closing) parentPort!.postMessage(out);
}

async function runTaskAsync(
  msg: WorkerTask,
  cancelFlag: Int32Array | undefined,
  neededConfigKey: string | undefined,
): Promise<void> {
  let result: LintFileResult;
  let fileTypes: ActiveFileTypeServices | undefined;
  try {
    const loadedLazyConfig = await ensureConfigLoaded(
      neededConfigKey,
      cancelFlag,
    );
    if (loadedLazyConfig && neededConfigKey !== undefined && !closing) {
      const loadedMsg: ConfigLoadedMessage = {
        kind: 'config-loaded',
        taskId: msg.taskId,
        configKey: neededConfigKey,
      };
      parentPort!.postMessage(loadedMsg);
    }
    const resolved = resolveTaskExecution(msg);
    if (resolved.errorResult !== undefined) {
      result = resolved.errorResult;
    } else {
      if (msg.request.typeServices) {
        fileTypes = openFileTypeServices(
          msg.request.typeServices,
          msg.taskId,
          cancelFlag,
        );
      }
      const { context, languageOptions, settings } = resolved;
      const fileInput: CompactFileLintInput =
        languageOptions !== msg.request.languageOptions ||
        settings !== msg.request.settings ||
        cancelFlag !== undefined
          ? { ...msg.request, languageOptions, settings, cancelFlag }
          : msg.request;
      result = lintFileWithContext(fileInput, context, fileTypes?.services);
    }
  } catch (err) {
    result = buildWorkerExceptionResult(msg.request.filePath, err);
  } finally {
    fileTypes?.close();
  }
  const out: ResultMessage = { kind: 'result', taskId: msg.taskId, result };
  if (!closing) parentPort!.postMessage(out);
}

function handleInboundMessage(msg: InboundMessage): void {
  if (msg.kind === 'attach-rpc') {
    workerRpc = msg.rpc;
    typeServices?.attachRpc(msg.rpc);
    return;
  }
  if (msg.kind === 'retire-types') {
    typeServices?.retire(msg.sessions);
    return;
  }
  if (msg.kind === 'shutdown') {
    closing = true;
    activePlan = undefined;
    internedLanguageOptions.length = 0;
    internedSettings.length = 0;
    cancelFlagViews.length = 0;
    typeServices?.close();
    // Use `parentPort.close()` instead of `process.exit(0)`. Per Node
    // docs, `MessagePort.close()` delivers any already-queued
    // outbound messages first, THEN closes the channel — the worker
    // then exits cleanly with code 0 once the event loop has no more
    // work. `process.exit(0)` terminates immediately and CAN drop
    // already-posted result messages that hadn't flushed out of the
    // outbound buffer yet — the host then mis-labels a successful
    // lint as `parseError: 'shutdown'` (its drain path rejects the
    // task when no result arrived).
    //
    // Defensive: also remove the message listener so we don't pick
    // up any extra inbound messages that race between the parent's
    // shutdown send and its terminate fallback.
    parentPort?.removeAllListeners('message');
    parentPort?.close();
    return;
  }

  if (msg.kind === 'task') {
    const cancelFlag = getCancelFlagView(msg.cancelSlot);

    // Apply slot registrations synchronously before any cancellation/await so
    // the worker's interned tables stay strictly in lockstep with the pool.
    if (msg.contextId !== undefined) {
      if (msg.registerContext !== undefined) {
        activePlan = {
          id: msg.contextId,
          configKey: msg.registerContext.configKey ?? '',
          value: msg.registerContext,
        };
      }
      if (
        msg.languageOptionsId !== undefined &&
        msg.registerLanguageOptions !== undefined
      ) {
        internedLanguageOptions[msg.languageOptionsId] =
          msg.registerLanguageOptions;
      }
      if (msg.settingsId !== undefined && msg.registerSettings !== undefined) {
        internedSettings[msg.settingsId] = msg.registerSettings;
      }
    }

    const neededConfigKey =
      msg.contextId === undefined
        ? (msg.request.configKey ?? '')
        : activePlan?.id === msg.contextId
          ? activePlan.configKey
          : undefined;
    const needsLazyConfig =
      pendingConfigsByDir !== undefined &&
      neededConfigKey !== undefined &&
      !loadedPluginsByDir.has(neededConfigKey) &&
      pendingConfigsByDir.has(neededConfigKey);

    if (!needsLazyConfig) {
      // Hot path: avoid Promise allocations and an await microtask hop on
      // every file once configs are initialized (type-service-worker.cjs loads
      // synchronously on demand when a typed file or TS syntax map is used).
      runTaskSync(msg, cancelFlag);
      return;
    }

    void runTaskAsync(msg, cancelFlag, neededConfigKey).catch(
      (err: unknown) => {
        process.nextTick(() => {
          throw err;
        });
      },
    );
  }
}

// Kick off init asynchronously.
void init();
