import type { RpcHostChannel } from '../ipc/index.js';

export type RpcChannelProvider =
  RpcHostChannel | (() => Promise<RpcHostChannel | undefined>);

export interface CreatePluginLintHostOptions {
  onLog?: (record: {
    level: string;
    source: 'plugin' | 'runner';
    text: string;
  }) => void;
  singleThreaded?: boolean;
  rpcChannel?: RpcChannelProvider;
  onPrewarmReady?: (prewarm: (expectedFiles: number) => void) => void;
  signal?: AbortSignal;
}

export interface ManagedPluginHost {
  shutdown(): Promise<void>;
}

/** @internal Resource registry shared by CLI engine, API activation, and lifecycle tests. */
export class PluginHostLifecycle<
  THost extends ManagedPluginHost = ManagedPluginHost,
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
