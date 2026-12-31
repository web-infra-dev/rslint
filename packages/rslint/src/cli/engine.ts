/**
 * Engine: Node-side host for the Go↔Node IPC CLI handshake.
 *
 * Spawns the Go binary (which defaults to runCLI / IPC mode), drives the
 * `init` handshake, forwards the Go child's `output` frames to stdout, and
 * acks `shutdown`. Go owns native linting and configuration planning; this
 * engine also routes reverse plugin-lint requests through a PluginLintHost.
 *
 * Exit codes propagate from the Go child (or 2 on a host-level failure).
 */
import type { ChildProcess } from 'node:child_process';
import path from 'node:path';
import {
  spawnIpcProcess,
  type IpcProcessOptions,
  type IpcAttachment,
  type IpcMessage,
  type RpcHostChannel,
} from '../ipc/index.js';
import {
  CONFIG_DISCOVERY_PROTOCOL_VERSION,
  ConfigModuleHost,
  type PluginConfigDescriptor,
  type ActivateConfigsRequest,
  type ActivateConfigsResponse,
  type LoadConfigsRequest,
} from '../config/config-loader.js';

import type { InternalTypeServiceHostTransport } from '../service/plugin-type-service-protocol.js';
import {
  resolveNativeTypeServiceReply,
  type NativeTypeServiceResponse,
} from '../internal/plugin-type-service.js';
import { PluginHostLifecycle } from '../internal/plugin-host-lifecycle.js';

interface CliPluginLintHost {
  lint(
    req: unknown,
    signal?: AbortSignal,
    attachments?: readonly IpcAttachment[],
    typeServices?: InternalTypeServiceHostTransport,
  ): Promise<unknown>;
  prewarm?(expectedFiles: number): void;
  shutdown(): Promise<void>;
}

type CreatePluginLintHost = (
  configs: PluginConfigDescriptor[],
  onLog?: (rec: { level: string; source: string; text: string }) => void,
  singleThreaded?: boolean,
) => Promise<CliPluginLintHost>;

type CreatePluginLintHostWithRpc = (
  configs: PluginConfigDescriptor[],
  onLog?: (rec: { level: string; source: string; text: string }) => void,
  singleThreaded?: boolean,
  rpcChannel?: RpcHostChannel | (() => Promise<RpcHostChannel | undefined>),
  onPrewarmReady?: (prewarm: (expectedFiles: number) => void) => void,
) => Promise<CliPluginLintHost>;

function isRecord(value: unknown): value is Record<string, unknown> {
  return value !== null && typeof value === 'object' && !Array.isArray(value);
}

function isPluginHostFactoryModule(value: unknown): value is {
  createPluginLintHost: CreatePluginLintHost;
  createPluginLintHostWithRpc?: CreatePluginLintHostWithRpc;
} {
  return isRecord(value) && typeof value.createPluginLintHost === 'function';
}

function isConfigModuleCandidate(value: unknown): boolean {
  return (
    isRecord(value) &&
    typeof value.id === 'string' &&
    typeof value.configPath === 'string' &&
    typeof value.configDirectory === 'string'
  );
}

function isLoadConfigsRequest(value: unknown): value is LoadConfigsRequest {
  return (
    isRecord(value) &&
    value.protocolVersion === CONFIG_DISCOVERY_PROTOCOL_VERSION &&
    typeof value.transactionId === 'string' &&
    (value.loadMode === 'cached' || value.loadMode === 'fresh') &&
    (value.singleThreaded === undefined ||
      typeof value.singleThreaded === 'boolean') &&
    Array.isArray(value.candidates) &&
    value.candidates.every(isConfigModuleCandidate)
  );
}

function isActivateConfigsRequest(
  value: unknown,
): value is ActivateConfigsRequest {
  return (
    isRecord(value) &&
    value.protocolVersion === CONFIG_DISCOVERY_PROTOCOL_VERSION &&
    typeof value.transactionId === 'string' &&
    Array.isArray(value.effectiveConfigIds) &&
    value.effectiveConfigIds.every((id) => typeof id === 'string')
  );
}

function isOutputRequest(
  value: unknown,
): value is { stream: 'stdout'; text: string } {
  return (
    isRecord(value) &&
    value.stream === 'stdout' &&
    typeof value.text === 'string'
  );
}

function isPrewarmPluginsNotification(
  value: unknown,
): value is { expectedFiles: number } {
  return (
    isRecord(value) &&
    typeof value.expectedFiles === 'number' &&
    Number.isFinite(value.expectedFiles)
  );
}

function asError(value: unknown): Error {
  return value instanceof Error ? value : new Error(String(value));
}

/**
 * Tracks completion callbacks, rather than `write()` return values: a false
 * return means the chunk was accepted under backpressure, not that it was
 * flushed. The tracker retains no report text or Promise array; under sustained
 * backpressure the Writable owns one small completion callback per roughly
 * 8 KiB IPC output chunk alongside the chunks it already buffers.
 */
class StdoutWriteBarrier {
  private accepting = true;
  private closed = false;
  private pendingWrites = 0;
  private failure: Error | null = null;
  private readonly waiters = new Set<() => void>();

  constructor(private readonly stream: NodeJS.WritableStream) {
    // Writable failures also emit `error`; handling the event prevents EPIPE
    // from becoming an uncaught exception and covers streams that omit a write
    // callback after failing.
    stream.on('error', this.onError);
    stream.on('close', this.onClose);
    stream.on('finish', this.onClose);
  }

  write(text: string): void {
    if (!this.accepting || this.closed) {
      this.recordFailure(
        new Error(
          `engine: stdout write after ${
            this.closed ? 'stream close' : 'flush began'
          }`,
        ),
      );
      return;
    }

    this.pendingWrites++;
    let completed = false;
    const complete = (error?: Error | null): void => {
      if (completed) return;
      completed = true;
      this.pendingWrites--;
      if (error) {
        this.recordFailure(asError(error));
      } else {
        this.wakeWaiters();
      }
    };

    try {
      this.stream.write(text, complete);
    } catch (error) {
      if (completed) {
        this.recordFailure(asError(error));
      } else {
        complete(asError(error));
      }
    }
  }

  /** Write one chunk and acknowledge it only after the destination callback. */
  async writeAndFlush(text: string): Promise<void> {
    this.write(text);
    await this.waitForPendingWrites();
  }

  async sealAndFlush(): Promise<void> {
    this.accepting = false;

    // IpcClient dispatches all complete frames in one input chunk
    // synchronously. Yield once so an illegal output notification following
    // shutdown in that same chunk is observed before shutdown is acknowledged.
    await Promise.resolve();

    await this.waitForPendingWrites();
  }

  dispose(): void {
    this.stream.off('error', this.onError);
    this.stream.off('close', this.onClose);
    this.stream.off('finish', this.onClose);
    if (this.pendingWrites > 0 && !this.failure) {
      this.recordFailure(
        new Error(`engine stopped with ${this.pendingWrites} pending write(s)`),
      );
    }
  }

  private readonly onError = (error: Error): void => {
    this.recordFailure(asError(error));
  };

  private readonly onClose = (): void => {
    this.closed = true;
    if (this.pendingWrites > 0) {
      this.recordFailure(
        new Error(
          `engine: stdout stream closed with ${this.pendingWrites} pending write(s)`,
        ),
      );
    }
  };

  private recordFailure(error: Error): void {
    if (!this.failure) this.failure = error;
    this.wakeWaiters();
  }

  private wakeWaiters(): void {
    for (const resolve of this.waiters) resolve();
    this.waiters.clear();
  }

  private async waitForPendingWrites(): Promise<void> {
    while (!this.failure && this.pendingWrites > 0) {
      await new Promise<void>((resolve) => {
        this.waiters.add(resolve);
      });
    }
    if (this.failure) {
      throw new Error(
        `engine: stdout forwarding failed: ${this.failure.message}`,
      );
    }
  }
}

// POSIX: a process killed by signal N exits 128+N. Node reports the signal
// NAME, so map the ones we can receive; collapsing all to 130 would mislabel
// a SIGTERM/SIGKILL teardown as a Ctrl-C.
const SIGNAL_EXIT_CODES: Record<string, number> = {
  SIGHUP: 129,
  SIGINT: 130,
  SIGQUIT: 131,
  SIGTERM: 143,
  SIGKILL: 137,
};

export interface EngineRunOptions {
  /** Path to the Go rslint binary. */
  binPath: string;
  /** Args forwarded to the Go binary (raw user CLI flags and targets). */
  goArgs: string[];
  /** Working directory (defaults to process.cwd()). */
  cwd?: string;
  /** Runtime hints forwarded in the `init` payload's `runtime` block. */
  runtime?: { singleThreaded?: boolean; startTimeMs?: number };
  /**
   * Extra fields merged into the `init` payload (positional files, --format,
   * --fix, workingDirectory). Pass-through so the engine stays unaware of CLI
   * flag layout.
   */
  extraInit?: Record<string, unknown>;
  /** stdout sink (default process.stdout). Lets tests capture output. */
  stdout?: NodeJS.WritableStream;
  /** stderr sink (default process.stderr). */
  stderr?: NodeJS.WritableStream;
  /** @internal Dependency seam for activation-race and cleanup tests. */
  createPluginLintHost?: CreatePluginLintHost;
  /** @internal Dependency seam for post-prepare lifecycle tests. */
  configModuleHost?: ConfigModuleHost;
  /** @internal Dependency seam for source ownership and fallback tests. */
  createMemoryTransport?: IpcProcessOptions['createMemoryTransport'];
}

export async function runEngine(opts: EngineRunOptions): Promise<number> {
  const stdout = opts.stdout ?? process.stdout;
  const stderr = opts.stderr ?? process.stderr;
  // TTY fact for the Go side's color decision, probed on the actual sink the
  // forwarded output frames land on. Only this process can observe it — the
  // Go child's own stdout is the IPC pipe. Non-TTY sinks (pipes, files, test
  // streams) have no isTTY property, which coerces to false here.
  // rslint-disable-next-line @typescript-eslint/no-unsafe-type-assertion
  const stdoutIsTTY = (stdout as Partial<NodeJS.WriteStream>).isTTY === true;

  const cwd = opts.cwd !== undefined ? path.resolve(opts.cwd) : undefined;
  const { child, client: ipc } = spawnIpcProcess({
    binPath: opts.binPath,
    goArgs: opts.goArgs,
    cwd,
    createMemoryTransport: opts.createMemoryTransport,
  });

  // childExit always RESOLVES (never rejects); awaits race against it so a
  // child that drops out mid-handshake unwinds cleanly instead of hanging.
  // Attached BEFORE any await so an immediate spawn error (ENOENT/EACCES) or
  // instant exit is observed rather than crashing the process as 'unhandled'.
  type ChildExit = { code: number };
  const childExit = new Promise<ChildExit>((resolve) => {
    let resolved = false;
    const settle = (code: number) => {
      if (!resolved) {
        resolved = true;
        resolve({ code });
      }
    };
    child.once('error', (err) => {
      stderr.write(`rslint: Go spawn/runtime error: ${err.message}\n`);
      settle(2);
    });
    child.once('exit', (code, signal) => {
      settle(
        code != null
          ? code
          : signal != null
            ? (SIGNAL_EXIT_CODES[signal] ?? 128)
            : 1,
      );
    });
  });

  const waitForExit = async (): Promise<ChildExit> => {
    const exited = await Promise.race([
      childExit,
      ipc.done.then(() => undefined),
    ]);
    if (exited) return exited;

    // EOF may arrive before the child's exit event, including successful fast
    // paths. Preserve that exit code, but bound a disconnected child's lifetime.
    let timer: ReturnType<typeof setTimeout> | undefined;
    try {
      const naturalExit = await Promise.race([
        childExit,
        new Promise<undefined>((resolve) => {
          timer = setTimeout(() => {
            resolve(undefined);
          }, KILL_GRACE_MS);
          timer.unref();
        }),
      ]);
      if (naturalExit) return naturalExit;
      stderr.write(
        'rslint: Go IPC closed without process exit; terminating Go process\n',
      );
      safeKillGo(child);
      await childExit;
      return { code: 2 };
    } finally {
      if (timer) clearTimeout(timer);
    }
  };

  type RaceResult<T> =
    { kind: 'task'; value: T } | { kind: 'exit'; state: ChildExit };
  const raceWithExit = async <T>(task: Promise<T>): Promise<RaceResult<T>> =>
    Promise.race<RaceResult<T>>([
      task.then((value) => ({ kind: 'task' as const, value })),
      childExit.then((state) => ({ kind: 'exit' as const, state })),
    ]);

  // Host the ESLint-plugin worker pool that answers Go's reverse
  // `pluginLint` requests. Loaded via a runtime dynamic import: the
  // `: string` path type stops the library dts build (which excludes
  // src/eslint-plugin/**) from type-checking the worker module, and
  // `webpackIgnore` keeps rslib from bundling it into the engine chunk — it
  // must stay a sibling so the worker's `import.meta.url` resolution finds
  // lint-worker.js. Resolves at runtime to dist/eslint-plugin/host.js.
  let pluginHost: CliPluginLintHost | null = null;
  let singleThreaded: boolean | undefined = opts.runtime?.singleThreaded;
  let pendingPrewarmFiles = 0;
  const pendingPrewarms = new Set<(expectedFiles: number) => void>();
  const configModuleHost = opts.configModuleHost ?? new ConfigModuleHost();
  const configTransactions = new Set<string>();
  let shuttingDown = false;
  const configAbort = new AbortController();
  let configActivation:
    | {
        request: ActivateConfigsRequest;
        metadata: Promise<ActivateConfigsResponse>;
        ready: Promise<ActivateConfigsResponse>;
      }
    | undefined;
  const pluginHosts = new PluginHostLifecycle<CliPluginLintHost>();

  const shutdownPluginHost = async (
    host: CliPluginLintHost | null,
  ): Promise<void> => {
    if (!host) return;
    await pluginHosts.shutdown(host);
  };

  const publishPluginHost = async (
    host: CliPluginLintHost | null,
  ): Promise<void> => {
    if (!host) return;
    if (shuttingDown) {
      await shutdownPluginHost(host).catch(() => undefined);
      return;
    }
    pluginHosts.publish(host);
    pluginHost = host;
  };

  const buildPluginHost = async (
    pluginConfigs: PluginConfigDescriptor[],
  ): Promise<CliPluginLintHost | null> => {
    const build = (async () => {
      if (pluginConfigs.length === 0 || shuttingDown) return null;
      const onLog = (rec: { level: string; source: string; text: string }) =>
        stderr.write(`[rslint:plugin] ${rec.text}\n`);
      let host: CliPluginLintHost;
      if (opts.createPluginLintHost) {
        if (shuttingDown) return null;
        host = await opts.createPluginLintHost(
          pluginConfigs,
          onLog,
          singleThreaded,
        );
      } else {
        // Resolve the standalone host beside the built CLI chunks. Importing
        // the public index would also load the worker's lint runtime here.
        const pluginEntry: string = './eslint-plugin/host.js';
        const mod: unknown = await import(pluginEntry);
        if (!isPluginHostFactoryModule(mod)) {
          throw new Error(
            'rslint ESLint-plugin entry does not export createPluginLintHost',
          );
        }
        if (shuttingDown) return null;
        let registeredPrewarm: ((expectedFiles: number) => void) | undefined;
        try {
          host = mod.createPluginLintHostWithRpc
            ? await mod.createPluginLintHostWithRpc(
                pluginConfigs,
                onLog,
                singleThreaded,
                async () => (shuttingDown ? undefined : ipc.ensureRpcOpen()),
                (prewarm) => {
                  if (shuttingDown || singleThreaded) return;
                  registeredPrewarm = prewarm;
                  pendingPrewarms.add(prewarm);
                  if (pendingPrewarmFiles > 0) {
                    prewarm(pendingPrewarmFiles);
                  }
                },
              )
            : await mod.createPluginLintHost(
                pluginConfigs,
                onLog,
                singleThreaded,
              );
        } finally {
          if (registeredPrewarm) pendingPrewarms.delete(registeredPrewarm);
        }
      }
      if (shuttingDown) {
        await shutdownPluginHost(host).catch(() => undefined);
        return null;
      }
      pluginHosts.stage(host);
      if (pendingPrewarmFiles > 0) {
        host.prewarm?.(pendingPrewarmFiles);
      }
      return host;
    })();
    return pluginHosts.trackBuild(build);
  };

  const activateConfigs = (request: ActivateConfigsRequest) => {
    if (shuttingDown)
      throw new Error('engine: config activation after shutdown');
    if (configActivation) {
      const previous = configActivation.request;
      if (
        previous.transactionId !== request.transactionId ||
        previous.effectiveConfigIds.length !==
          request.effectiveConfigIds.length ||
        previous.effectiveConfigIds.some(
          (id, index) => id !== request.effectiveConfigIds[index],
        )
      ) {
        throw new Error('engine: conflicting config activation');
      }
      return configActivation;
    }
    // One CLI invocation owns one selection. Snapshot it so both fingerprint
    // checks and every waiter refer to the same effective sources.
    const selected = {
      ...request,
      effectiveConfigIds: [...request.effectiveConfigIds],
    };
    let resolveMetadata!: (response: ActivateConfigsResponse) => void;
    let rejectMetadata!: (error: unknown) => void;
    const metadata = new Promise<ActivateConfigsResponse>((resolve, reject) => {
      resolveMetadata = resolve;
      rejectMetadata = reject;
    });
    void metadata.catch(() => undefined);
    let stagedPluginHost: CliPluginLintHost | null = null;
    const ready = (async () => {
      try {
        const response = await configModuleHost.activateConfigs(
          selected,
          configAbort.signal,
          async (activation) => {
            if (activation.pluginConfigs.length > 0) {
              // This response permits read-only Go planning, never execution.
              // The original activation still owns preparation and its second
              // fingerprint check; activateConfigs below awaits that result.
              resolveMetadata({
                transactionId: activation.transactionId,
                eslintPluginEntries: activation.eslintPluginEntries,
              });
            }
            stagedPluginHost = await buildPluginHost(activation.pluginConfigs);
          },
        );
        await publishPluginHost(stagedPluginHost);
        stagedPluginHost = null;
        return response;
      } catch (error) {
        await shutdownPluginHost(stagedPluginHost).catch(() => undefined);
        throw error;
      }
    })();
    // Observe failure immediately, even before Go reaches its final barrier.
    // Native-only runs receive fully validated metadata.
    void ready.then(resolveMetadata, rejectMetadata);
    configActivation = { request: selected, metadata, ready };
    return configActivation;
  };

  // Keep Node's native termination behavior, which works even if stdout is
  // blocked in a synchronous write. Go cancels and exits when this IPC parent
  // disappears; no JavaScript signal callback is needed to stop the child.
  const forwardedStdout = new StdoutWriteBarrier(stdout);

  // Every return, including init failure, releases the plugin worker pool.
  try {
    const queryTypeServices = async (query: unknown) =>
      resolveNativeTypeServiceReply(
        await ipc.sendRequest<unknown, NativeTypeServiceResponse>(
          'typeService',
          query,
        ),
      );

    // Wire handlers BEFORE start so the first frame Go writes is routable.
    ipc.setInboundHandler(async (msg) => {
      switch (msg.kind) {
        case 'loadConfigs': {
          if (shuttingDown || configActivation) {
            throw new Error('engine: config load after activation or shutdown');
          }
          if (!isLoadConfigsRequest(msg.data)) {
            throw new Error('engine: invalid loadConfigs request');
          }
          const request = msg.data;
          if (request.singleThreaded === true) {
            singleThreaded = true;
          }
          configTransactions.add(request.transactionId);
          const response = await configModuleHost.loadConfigs(
            request,
            configAbort.signal,
          );
          return response;
        }
        case 'prepareConfigs':
        case 'activateConfigs': {
          if (!isActivateConfigsRequest(msg.data)) {
            throw new Error('engine: invalid activateConfigs request');
          }
          const activation = activateConfigs(msg.data);
          return msg.kind === 'prepareConfigs'
            ? activation.metadata
            : activation.ready;
        }
        case 'output': {
          if (!isOutputRequest(msg.data)) {
            throw new Error('engine: invalid acknowledged output request');
          }
          await forwardedStdout.writeAndFlush(msg.data.text);
          return { ok: true };
        }
        case 'shutdown': {
          // Go sends shutdown only after its last output notification. Seal
          // forwarding and wait for the actual destination callbacks. The
          // response is Go's barrier: only after receiving it may Go write
          // deferred stderr (the timing table).
          await forwardedStdout.sealAndFlush();
          // Teardown happens via the child 'exit' event below.
          return { ok: true };
        }
        case 'pluginLint':
          if (configActivation) await configActivation.ready;
          // Go dispatched a plugin-lint batch in parallel with native linting.
          // Go only dispatches after activation returned plugin metadata, so a
          // missing published host is a protocol/lifecycle failure. Surface it
          // instead of returning an empty false-green result.
          if (!pluginHost) {
            throw new Error(
              'engine: pluginLint requested without an activated plugin host',
            );
          }
          return pluginHost.lint(
            msg.data,
            undefined,
            msg.attachments,
            queryTypeServices,
          );
        default:
          throw new Error(`engine: unexpected inbound kind '${msg.kind}'`);
      }
    });
    ipc.registerNotification(
      'output',
      (msg: IpcMessage<{ stream?: string; text?: string }>) => {
        const text = msg.data?.text;
        if (text != null) forwardedStdout.write(text);
      },
    );
    ipc.registerNotification('prewarmPlugins', (msg: IpcMessage<unknown>) => {
      if (
        shuttingDown ||
        singleThreaded ||
        !isPrewarmPluginsNotification(msg.data)
      ) {
        return;
      }
      const expectedFiles = Math.trunc(msg.data.expectedFiles);
      if (expectedFiles <= 0) return;
      pendingPrewarmFiles = Math.max(pendingPrewarmFiles, expectedFiles);
      if (pluginHost) {
        pluginHost.prewarm?.(pendingPrewarmFiles);
        return;
      }
      for (const prewarm of pendingPrewarms) {
        prewarm(pendingPrewarmFiles);
      }
      for (const host of pluginHosts.stagedHosts()) {
        host.prewarm?.(pendingPrewarmFiles);
      }
    });
    ipc.start();

    // Send `init` and await Go's ack, racing the child dropping out.
    {
      let outcome: RaceResult<IpcMessage<unknown>>;
      try {
        outcome = await raceWithExit(
          ipc.sendRequest('init', {
            ...(cwd !== undefined &&
            opts.extraInit?.workingDirectory === undefined
              ? { workingDirectory: cwd }
              : {}),
            ...(opts.extraInit ?? {}),
            runtime: {
              stdoutIsTTY,
              singleThreaded: opts.runtime?.singleThreaded,
              ...(opts.runtime?.startTimeMs !== undefined &&
              Number.isFinite(opts.runtime.startTimeMs)
                ? { startTimeMs: Math.trunc(opts.runtime.startTimeMs) }
                : {}),
            },
          }),
        );
      } catch (error) {
        const closedByTransport = ipc.isClosed && error === (await ipc.done);
        if (!closedByTransport) {
          // A rejected init is an application failure, not the normal EOF/exit
          // race, even if EOF arrived before this catch continuation ran.
          // Stop promptly instead of granting the disconnect grace.
          stderr.write(`rslint: init failed: ${asError(error).message}\n`);
          safeKillGo(child);
          await childExit;
          return 2;
        }
        // Fast paths can close stdout without an init acknowledgement. Their
        // natural exit remains authoritative within the disconnect grace.
        const state = await waitForExit();
        if (state.code === 0) return 0;
        stderr.write(`rslint: init failed (Go exited ${state.code})\n`);
        return state.code;
      }
      if (outcome.kind === 'exit') {
        return outcome.state.code;
      }
      const data = outcome.value.data;
      const ok =
        typeof data === 'object' &&
        data !== null &&
        'ok' in data &&
        data.ok === true;
      if (!ok) {
        stderr.write(
          `rslint: Go rejected init: ${JSON.stringify(outcome.value.data)}\n`,
        );
        safeKillGo(child);
        await childExit;
        return 2;
      }
    }

    // Output forwarding + shutdown ack happen in the handlers above. A closed
    // IPC session must not leave us waiting forever for a disconnected child.
    const finalExit = await waitForExit();
    return finalExit.code;
  } finally {
    shuttingDown = true;
    pendingPrewarms.clear();
    configAbort.abort();
    await pluginHosts.shutdownAll();
    ipc.close();
    for (const transactionId of configTransactions) {
      configModuleHost.deleteSession(transactionId);
    }
    forwardedStdout.dispose();
  }
}

// ─── helpers ─────────────────────────────────────────────────────────

const KILL_GRACE_MS = 5_000;

/**
 * Escalating kill: SIGTERM first (lets the binary flush stderr / send a clean
 * IPC shutdown), then SIGKILL after a grace period if it's still alive. The
 * timer is unref'd so it never keeps the Node event loop alive on its own.
 */
function safeKillGo(child: ChildProcess): void {
  try {
    if (child.killed) return;
    child.kill('SIGTERM');
  } catch {
    return;
  }
  const killTimer = setTimeout(() => {
    if (child.exitCode == null && child.signalCode == null) {
      try {
        child.kill('SIGKILL');
      } catch {
        /* ignore — process likely just exited */
      }
    }
  }, KILL_GRACE_MS);
  if (typeof killTimer.unref === 'function') killTimer.unref();
  child.once('exit', () => {
    clearTimeout(killTimer);
  });
}
