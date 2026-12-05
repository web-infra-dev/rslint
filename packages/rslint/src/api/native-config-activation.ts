import { createRequire } from 'node:module';
import { pathToFileURL } from 'node:url';
import {
  ConfigModuleHost,
  type PluginConfigDescriptor,
  type ActivateConfigsRequest,
  type ActivateConfigsResponse,
} from '../config/config-loader.js';
import type { IpcAttachment, RpcHostChannel } from '../ipc/index.js';
import type { TypeServiceHostTransport } from '../service/plugin-type-service-protocol.js';

export interface PluginLintHost {
  lint(
    request: unknown,
    signal?: AbortSignal,
    attachments?: readonly IpcAttachment[],
    typeServices?: TypeServiceHostTransport,
  ): Promise<unknown>;
  shutdown(): Promise<void>;
}

type CreatePluginLintHost = (
  configs: PluginConfigDescriptor[],
  onLog?: (record: { level: string; source: string; text: string }) => void,
  singleThreaded?: boolean,
  rpcChannel?: RpcHostChannel | (() => Promise<RpcHostChannel | undefined>),
) => Promise<PluginLintHost>;

function isRecord(value: unknown): value is Record<string, unknown> {
  return value !== null && typeof value === 'object' && !Array.isArray(value);
}

function isPluginHostFactoryModule(value: unknown): value is {
  createPluginLintHost: CreatePluginLintHost;
  createPluginLintHostWithRpc?: CreatePluginLintHost;
} {
  return isRecord(value) && typeof value.createPluginLintHost === 'function';
}

function isPluginLintHost(value: unknown): value is PluginLintHost {
  return (
    isRecord(value) &&
    typeof value.lint === 'function' &&
    typeof value.shutdown === 'function'
  );
}

let pluginHostFactoryPromise: Promise<CreatePluginLintHost> | undefined;

export async function loadPluginHostFactory(): Promise<CreatePluginLintHost> {
  pluginHostFactoryPromise ??= (async () => {
    // Resolve the public entry without evaluating its full lint runtime. Keep
    // the private host anchored to the installed package when the API is bundled
    // into a consumer whose output directory has no host or worker assets.
    const publicEntry = createRequire(import.meta.url).resolve(
      '@rslint/core/eslint-plugin',
    );
    const pluginEntry = new URL('./host.js', pathToFileURL(publicEntry)).href;
    const module: unknown = await import(/* webpackIgnore: true */ pluginEntry);
    if (!isPluginHostFactoryModule(module)) {
      throw new Error(
        'rslint ESLint-plugin entry does not export createPluginLintHost',
      );
    }
    return module.createPluginLintHostWithRpc ?? module.createPluginLintHost;
  })();
  const factory = await pluginHostFactoryPromise;
  return factory;
}

/** @internal Resource registry shared by CLI engine, API activation, and lifecycle tests. */
export class PluginHostLifecycle<
  THost extends PluginLintHost = PluginLintHost,
> {
  readonly #pendingBuilds = new Set<Promise<unknown>>();
  readonly #staged = new Set<THost>();
  readonly #active = new Set<THost>();
  readonly #shutdowns = new WeakMap<THost, Promise<void>>();
  readonly #pendingShutdowns = new Set<Promise<void>>();

  async trackBuild<T>(build: Promise<T>): Promise<T> {
    this.#pendingBuilds.add(build);
    void build.then(
      () => this.#pendingBuilds.delete(build),
      () => this.#pendingBuilds.delete(build),
    );
    const result = await build;
    return result;
  }

  stage(host: THost): void {
    this.#staged.add(host);
  }

  stagedHosts(): Iterable<THost> {
    return this.#staged;
  }

  publish(host: THost): void {
    this.#staged.delete(host);
    this.#active.add(host);
  }

  async shutdown(host: THost): Promise<void> {
    this.#staged.delete(host);
    this.#active.delete(host);
    let shutdown = this.#shutdowns.get(host);
    if (!shutdown) {
      const pending = Promise.resolve().then(async () => {
        await host.shutdown();
      });
      shutdown = pending;
      this.#shutdowns.set(host, pending);
      this.#pendingShutdowns.add(pending);
      const clear = (): void => {
        this.#pendingShutdowns.delete(pending);
      };
      void pending.then(clear, clear);
    }
    await shutdown;
  }

  async shutdownAll(): Promise<void> {
    while (
      this.#pendingBuilds.size > 0 ||
      this.#staged.size > 0 ||
      this.#active.size > 0 ||
      this.#pendingShutdowns.size > 0
    ) {
      if (this.#pendingBuilds.size > 0) {
        await Promise.allSettled([...this.#pendingBuilds]);
      }
      for (const host of new Set([...this.#staged, ...this.#active])) {
        void this.shutdown(host).catch(() => undefined);
      }
      if (this.#pendingShutdowns.size > 0) {
        await Promise.allSettled([...this.#pendingShutdowns]);
      }
    }
  }
}

/**
 * Stage one native-discovery activation without exposing a worker imported
 * from config bytes that differ from Go's normalized entries.
 *
 * @internal Exported from this internal module for lifecycle regression tests;
 * the module is intentionally not exposed through the package exports.
 */
export async function stageNativeConfigActivation(
  configHost: ConfigModuleHost,
  request: ActivateConfigsRequest,
  getPluginHostFactory: () => Promise<CreatePluginLintHost>,
  onLog: (record: { level: string; source: string; text: string }) => void,
  isClosing: () => boolean,
  lifecycle?: PluginHostLifecycle,
  getRpcChannel?: () => Promise<RpcHostChannel | undefined>,
): Promise<{
  activation: ActivateConfigsResponse;
  pluginHost: PluginLintHost | null;
}> {
  let pluginHost: PluginLintHost | null = null;
  try {
    const activation = await configHost.activateConfigs(
      request,
      undefined,
      async (candidate) => {
        if (candidate.pluginConfigs.length === 0) return;
        if (isClosing()) throw new Error('rslint service is closing');
        const createPluginLintHost = await getPluginHostFactory();
        if (isClosing()) throw new Error('rslint service is closing');
        const rpcOpener = getRpcChannel
          ? async () => (isClosing() ? undefined : getRpcChannel())
          : undefined;
        const build = (async () => {
          const host = rpcOpener
            ? await createPluginLintHost(
                candidate.pluginConfigs,
                onLog,
                undefined,
                rpcOpener,
              )
            : await createPluginLintHost(candidate.pluginConfigs, onLog);
          lifecycle?.stage(host);
          return host;
        })();
        pluginHost = await (lifecycle?.trackBuild(build) ?? build);
        if (isClosing()) throw new Error('rslint service is closing');
      },
    );
    // close() can start while the post-prepare fingerprint read is pending.
    if (isClosing()) throw new Error('rslint service is closing');
    return { activation, pluginHost };
  } catch (error) {
    try {
      const createdHost: unknown = pluginHost;
      if (isPluginLintHost(createdHost)) {
        await (lifecycle?.shutdown(createdHost) ?? createdHost.shutdown());
      }
    } catch {
      // Preserve the activation error: the source mismatch is what Go must
      // receive, while the host has still been asked to terminate.
    }
    throw error;
  }
}
