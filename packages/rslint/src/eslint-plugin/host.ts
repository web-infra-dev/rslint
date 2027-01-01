/**
 * Plugin-lint host: owns a {@link WorkerPool} and answers the reverse
 * `pluginLint` requests Go sends. Shared by the CLI engine (framed IPC),
 * the native API's config activation, and the VS Code extension's
 * PluginLintPool (LSP `rslint/pluginLint` requests), so the
 * request→tasks→result boundary lives in exactly one place.
 *
 * Also built as the CLI's private `dist/eslint-plugin/host.js` entry. Keep
 * runtime imports limited to worker coordination and protocol conversion;
 * plugin loading, frame decoding, and rule execution belong in `lint-worker.js`.
 */
import {
  WorkerPool,
  attachWorkerPoolRpc,
  canUseInternalLintBatch,
  enqueueLintBatch,
  type WorkerPoolOptions,
} from './worker-pool.js';
import {
  buildPluginLintTasks,
  buildPluginLintResult,
  type EslintPluginLintRequest,
  type EslintPluginLintResult,
  type NativeEslintPluginLintRequest,
} from './plugin/plugin-lint-protocol.js';
import type { ConfigDescriptor } from './types.js';
import type { ByteInput, RpcHostChannel } from '../native/types.js';
import { PluginTypeServices } from './type-service-host.js';
import { decodeBinaryOriginsToTables } from '../languages/js/type-service-origins-binary.js';
import type {
  InternalTypeServiceWorkerResponse,
  TypeServiceHostTransport,
  TypeServiceWorkerResponse,
} from './plugin/type-service-protocol.js';
import type { InternalTypeServiceHostTransport } from '../service/plugin-type-service-protocol.js';
import { resolvePluginAttachments } from './plugin/attachments.js';
import type {
  InternalWorkerTypeTransport,
  WorkerTypeTransport,
} from './type-service-bridge.js';

export interface PluginLintHost {
  /**
   * Run one reverse batch: build per-file tasks, lint, project results. An
   * optional AbortSignal cancels the dispatched worker tasks — the LSP path
   * wires it to a superseding keystroke / document close so the worker stops
   * instead of running to completion.
   */
  lint(
    req: EslintPluginLintRequest,
    signal?: AbortSignal,
    attachments?: readonly ByteInput[],
    typeServices?: TypeServiceHostTransport,
  ): Promise<EslintPluginLintResult>;
  /** Drain in-flight tasks and terminate the worker pool. Idempotent. */
  shutdown(): Promise<void>;
}

/**
 * Internal CLI host extension owning prewarm hints for `dist/eslint-plugin/host.js`.
 * Intentionally not re-exported from `@rslint/core/eslint-plugin` so the
 * editor-facing `PluginLintHost` contract remains unchanged.
 */
export interface CliPluginLintHost extends PluginLintHost {
  lint(
    req: NativeEslintPluginLintRequest,
    signal?: AbortSignal,
    attachments?: readonly ByteInput[],
    typeServices?: InternalTypeServiceHostTransport,
  ): Promise<EslintPluginLintResult>;
  prewarm(expectedFiles: number): void;
}

/**
 * Build a {@link PluginLintHost} over a freshly-initialized WorkerPool.
 *
 * `configs` empty ⇒ the pool spawns no workers (no-op fast path); a
 * `lint` call then returns empty per-file results. Init rejects if a
 * referenced plugin fails to import. The caller owns failure handling:
 * CLI/API abort; LSP applies its configuration transaction recovery policy.
 */
export async function createPluginLintHost(
  configs: ConfigDescriptor[],
  onLog?: WorkerPoolOptions['onLog'],
  singleThreaded?: boolean,
): Promise<PluginLintHost> {
  return createHost('public', configs, { onLog, singleThreaded });
}

export type RpcChannelProvider =
  RpcHostChannel | (() => Promise<RpcHostChannel | undefined>);

export interface CreatePluginLintHostWithRpcOptions {
  onLog?: WorkerPoolOptions['onLog'];
  singleThreaded?: boolean;
  rpcChannel?: RpcChannelProvider;
  onPrewarmReady?: (prewarm: (expectedFiles: number) => void) => void;
  signal?: AbortSignal;
}

/**
 * Internal host factory used by CLI and native API hosts to attach the optional
 * shared-memory RPC channel. Accepts either an eager `RpcHostChannel` or a lazy
 * opener invoked only when the first typed plugin task is dispatched so
 * syntax-only runs never allocate shared memory or start Go's slot scanner.
 * Intentionally not re-exported from the public `@rslint/core/eslint-plugin`
 * entrypoint so `.d.ts` and editor contracts stay unchanged.
 */
export async function createPluginLintHostWithRpc(
  configs: ConfigDescriptor[],
  options: CreatePluginLintHostWithRpcOptions = {},
): Promise<CliPluginLintHost> {
  return createHost('native', configs, options);
}

function toPublicWorkerResponse(
  reply: InternalTypeServiceWorkerResponse,
): TypeServiceWorkerResponse {
  const { projection, ...rest } = reply;
  if (!projection) return rest;
  if ('originsBinary' in projection) {
    return {
      ...rest,
      projection: {
        ...decodeBinaryOriginsToTables(projection.originsBinary),
        tree: projection.tree,
      },
    };
  }
  const origins = Array.isArray(projection.origins)
    ? projection.origins
    : Array.from(projection.origins);
  return {
    ...rest,
    projection: { ...projection, origins },
  };
}

type NativeLintRequest = NativeEslintPluginLintRequest;

async function createHost(
  source: 'public' | 'native',
  configs: ConfigDescriptor[],
  options: CreatePluginLintHostWithRpcOptions = {},
): Promise<CliPluginLintHost> {
  const { onLog, singleThreaded, rpcChannel, onPrewarmReady, signal } = options;
  // --singleThreaded caps both warmup and execution at one worker.
  const pool = new WorkerPool({
    configs,
    onLog,
    workerCount: singleThreaded ? 1 : undefined,
  });
  const rpcOpener = typeof rpcChannel === 'function' ? rpcChannel : undefined;
  if (rpcChannel && typeof rpcChannel !== 'function') {
    attachWorkerPoolRpc(pool, rpcChannel);
  }
  let rpcReady = !rpcOpener || configs.length === 0;
  let rpcOpenPromise: Promise<void> | undefined;
  let closed = false;
  const ensureRpc = async (): Promise<void> => {
    if (rpcReady || closed || !rpcOpener) return;
    rpcOpenPromise ??= Promise.resolve()
      .then(rpcOpener)
      .then(
        (channel) => {
          if (channel && !closed) {
            attachWorkerPoolRpc(pool, channel);
          }
        },
        () => undefined,
      )
      .finally(() => {
        rpcReady = true;
      });
    await rpcOpenPromise;
  };
  const types = new PluginTypeServices();
  const prewarm = (expectedFiles: number): void => {
    if (closed) return;
    pool.prewarm(expectedFiles);
  };
  const initPromise = pool.init(signal);
  try {
    if (!signal?.aborted) {
      onPrewarmReady?.(prewarm);
    }
    await initPromise;
  } catch (err) {
    closed = true;
    void initPromise.catch(() => undefined);
    await pool.shutdown().catch(() => undefined);
    throw err;
  }
  return {
    async lint(req: NativeLintRequest, signal, attachments, transport) {
      if (req.retiredTypeServices?.length) {
        // Cancel workers before retiring host sessions so in-flight reads
        // observe cancellation rather than a closed-session error.
        pool.retireTypeServices(req.retiredTypeServices);
        types.retire(req.retiredTypeServices);
      }
      if (req.files.length === 0) return { results: [] };
      const resolved = resolvePluginAttachments(req, attachments, {
        transferOwnedAttachments: source === 'native',
      });
      const tasks = buildPluginLintTasks(resolved);
      if (!transport) {
        // Backwards compatibility: older callers (e.g. an editor host before
        // wiring rslint/typeService) omit transport; strip typeServices so
        // untyped rules and scope analysis stay purely local instead of failing.
        for (const task of tasks) task.typeServices = undefined;
      } else if (
        !rpcReady &&
        !signal?.aborted &&
        tasks.some((task) => task.typeServices && !task.typeServices.syntaxOnly)
      ) {
        await ensureRpc();
      }
      // Cancel the dispatched worker tasks if the caller aborts (a superseding
      // keystroke / document close). cancelTask works whether the task is still
      // queued or already running (cooperative SAB cancel-flag).
      const dispatchedTaskIds: number[] = [];
      const onAbort = () => {
        for (const id of dispatchedTaskIds) pool.cancelTask(id);
      };
      signal?.addEventListener('abort', onAbort);
      try {
        // Only the native host receives Go-owned homogeneous batches.
        // Public JS and editor requests always use whole-task cloning.
        const ruleContextId =
          source === 'native' ? req.ruleContextId : undefined;
        const onDispatch = (taskId: number) => {
          dispatchedTaskIds.push(taskId);
          if (signal?.aborted) pool.cancelTask(taskId);
        };
        const nativeOwnedTrees = source === 'native';
        const query: InternalWorkerTypeTransport | undefined = transport
          ? async (request, taskSignal) =>
              types.query(request, taskSignal, transport, nativeOwnedTrees)
          : undefined;
        let results;
        if (canUseInternalLintBatch(pool)) {
          results = await enqueueLintBatch(
            pool,
            tasks,
            ruleContextId,
            onDispatch,
            query,
          );
        } else {
          const publicQuery: WorkerTypeTransport | undefined = query
            ? async (request, taskSignal) =>
                toPublicWorkerResponse(await query(request, taskSignal))
            : undefined;
          results = await pool.lintBatch(tasks, onDispatch, publicQuery);
        }
        return buildPluginLintResult(results);
      } finally {
        signal?.removeEventListener('abort', onAbort);
      }
    },
    prewarm,
    async shutdown() {
      closed = true;
      try {
        await pool.shutdown();
      } finally {
        types.close();
      }
    },
  };
}
