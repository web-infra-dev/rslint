import { createRequire } from 'node:module';
import { pathToFileURL } from 'node:url';
import {
  ConfigModuleHost,
  type PluginConfigDescriptor,
  type ActivateConfigsRequest,
  type ActivateConfigsResponse,
} from '../config/config-loader.js';
import type { IpcAttachment, RpcHostChannel } from '../ipc/index.js';
import type {
  ManagedPluginHost,
  PluginHostLifecycle,
} from '../internal/plugin-host-lifecycle.js';
import type { InternalTypeServiceHostTransport } from '../service/plugin-type-service-protocol.js';

export interface PluginLintHost extends ManagedPluginHost {
  lint(
    request: unknown,
    signal?: AbortSignal,
    attachments?: readonly IpcAttachment[],
    typeServices?: InternalTypeServiceHostTransport,
  ): Promise<unknown>;
  prewarm?(expectedFiles: number): void;
}

export interface CreatePluginLintHostOptions {
  onLog?: (record: { level: string; source: string; text: string }) => void;
  singleThreaded?: boolean;
  rpcChannel?: RpcHostChannel | (() => Promise<RpcHostChannel | undefined>);
  onPrewarmReady?: (prewarm: (expectedFiles: number) => void) => void;
  signal?: AbortSignal;
}

export type CreatePluginLintHost = (
  configs: PluginConfigDescriptor[],
  options?: CreatePluginLintHostOptions,
) => Promise<PluginLintHost>;

type PublicCreatePluginLintHost = (
  configs: PluginConfigDescriptor[],
  onLog?: CreatePluginLintHostOptions['onLog'],
  singleThreaded?: boolean,
) => Promise<PluginLintHost>;

function isRecord(value: unknown): value is Record<string, unknown> {
  return value !== null && typeof value === 'object' && !Array.isArray(value);
}

function isPluginHostFactoryModule(value: unknown): value is {
  createPluginLintHost: PublicCreatePluginLintHost;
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
    if (module.createPluginLintHostWithRpc) {
      return module.createPluginLintHostWithRpc;
    }
    return async (
      configs: PluginConfigDescriptor[],
      options?: CreatePluginLintHostOptions,
    ) =>
      module.createPluginLintHost(
        configs,
        options?.onLog,
        options?.singleThreaded,
      );
  })().catch((error: unknown) => {
    pluginHostFactoryPromise = undefined;
    throw error;
  });
  return pluginHostFactoryPromise;
}

export interface StageNativeConfigActivationOptions {
  onLog: (record: { level: string; source: string; text: string }) => void;
  isClosing: () => boolean;
  lifecycle?: Pick<
    PluginHostLifecycle<PluginLintHost>,
    'trackBuild' | 'stage' | 'shutdown'
  >;
  getRpcChannel?: () => Promise<RpcHostChannel | undefined>;
  signal?: AbortSignal;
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
  options: StageNativeConfigActivationOptions,
): Promise<{
  activation: ActivateConfigsResponse;
  pluginHost: PluginLintHost | null;
}> {
  const { onLog, isClosing, lifecycle, getRpcChannel, signal } = options;
  let pluginHost: PluginLintHost | null = null;
  try {
    const activation = await configHost.activateConfigs(
      request,
      signal,
      async (candidate) => {
        if (candidate.pluginConfigs.length === 0) return;
        if (isClosing()) throw new Error('rslint service is closing');
        const createPluginLintHost = await getPluginHostFactory();
        if (isClosing()) throw new Error('rslint service is closing');
        const rpcChannel = getRpcChannel
          ? async () => (isClosing() ? undefined : getRpcChannel())
          : undefined;
        const build = (async () => {
          const host = await createPluginLintHost(candidate.pluginConfigs, {
            onLog,
            rpcChannel,
            signal,
          });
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
