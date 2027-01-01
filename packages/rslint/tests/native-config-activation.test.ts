import { describe, expect, test } from 'rstack/test';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { fingerprintConfigSource } from '../src/config/config-source.js';

import { stageNativeConfigActivation } from '../src/api/native-config-activation.js';
import { PluginHostLifecycle } from '../src/internal/plugin-host-lifecycle.js';
import {
  CONFIG_DISCOVERY_PROTOCOL_VERSION,
  ConfigModuleHost,
} from '../src/config/config-loader.js';
import { cleanupTempDir } from './cleanup-temp-dir.js';

describe('native API config activation', () => {
  test('shutdownAll does not settle before every host shutdown settles', async () => {
    const lifecycle = new PluginHostLifecycle();
    let shutdownCalls = 0;
    let markShutdownStarted!: () => void;
    const shutdownStarted = new Promise<void>((resolve) => {
      markShutdownStarted = resolve;
    });
    let releaseShutdown!: () => void;
    const shutdownGate = new Promise<void>((resolve) => {
      releaseShutdown = resolve;
    });
    lifecycle.stage({
      async lint() {
        return { results: [] };
      },
      async shutdown() {
        shutdownCalls++;
        markShutdownStarted();
        await shutdownGate;
      },
    });

    let settled = false;
    const shutdownAll = lifecycle.shutdownAll().finally(() => {
      settled = true;
    });
    try {
      await shutdownStarted;
      // Hold the semantic gate across a full turn. A fire-and-forget
      // shutdownAll implementation would settle here even though the host
      // teardown is still deliberately blocked.
      await new Promise<void>((resolve) => setImmediate(resolve));
      expect(settled).toBe(false);
      expect(shutdownCalls).toBe(1);
    } finally {
      releaseShutdown();
    }
    await shutdownAll;
    expect(settled).toBe(true);
    expect(shutdownCalls).toBe(1);
  });

  test('shutdownAll awaits already-in-flight shutdown(host) calls', async () => {
    const lifecycle = new PluginHostLifecycle();
    let shutdownCalls = 0;
    let markShutdownStarted!: () => void;
    const shutdownStarted = new Promise<void>((resolve) => {
      markShutdownStarted = resolve;
    });
    let releaseShutdown!: () => void;
    const shutdownGate = new Promise<void>((resolve) => {
      releaseShutdown = resolve;
    });
    const host = {
      async lint() {
        return { results: [] };
      },
      async shutdown() {
        shutdownCalls++;
        markShutdownStarted();
        await shutdownGate;
      },
    };
    lifecycle.stage(host);

    const directShutdown = lifecycle.shutdown(host);
    await shutdownStarted;

    let shutdownAllSettled = false;
    const shutdownAll = lifecycle.shutdownAll().finally(() => {
      shutdownAllSettled = true;
    });
    try {
      await new Promise<void>((resolve) => setImmediate(resolve));
      expect(shutdownAllSettled).toBe(false);
      expect(shutdownCalls).toBe(1);
    } finally {
      releaseShutdown();
    }
    await Promise.all([directShutdown, shutdownAll]);
    expect(shutdownAllSettled).toBe(true);
    expect(shutdownCalls).toBe(1);
  });

  test('shuts down a newly created plugin host when its config changes during creation', async () => {
    const root = fs.mkdtempSync(
      path.join(os.tmpdir(), 'rslint-api-config-activation-'),
    );
    const configPath = path.join(root, 'rslint.config.mjs');
    fs.writeFileSync(configPath, '// original config bytes\n');
    const configHost = new ConfigModuleHost({
      loadCached: async () => [
        {
          plugins: { local: { rules: { example: {} } } },
        },
      ],
    });
    const request = {
      protocolVersion: CONFIG_DISCOVERY_PROTOCOL_VERSION,
      transactionId: 'api-prepare-race',
      effectiveConfigIds: ['root'],
    } as const;
    let createCalls = 0;
    let shutdownCalls = 0;

    try {
      await configHost.loadConfigs({
        protocolVersion: CONFIG_DISCOVERY_PROTOCOL_VERSION,
        transactionId: request.transactionId,
        loadMode: 'cached',
        candidates: [
          {
            id: 'root',
            configPath,
            configDirectory: root,
          },
        ],
      });

      await expect(
        stageNativeConfigActivation(
          configHost,
          request,
          async () => async (configs) => {
            expect(configs).toEqual([
              {
                configPath,
                configDirectory: root,
                sourceFingerprint: fingerprintConfigSource(
                  fs.readFileSync(configPath),
                ),
              },
            ]);
            createCalls++;
            fs.writeFileSync(configPath, '// bytes imported by worker\n');
            return {
              async lint() {
                return { results: [] };
              },
              async shutdown() {
                shutdownCalls++;
              },
            };
          },
          {
            onLog: () => undefined,
            isClosing: () => false,
          },
        ),
      ).rejects.toThrow('plugin host was being prepared');
      expect(createCalls).toBe(1);
      expect(shutdownCalls).toBe(1);
    } finally {
      configHost.deleteSession(request.transactionId);
      await cleanupTempDir(root);
    }
  });

  test('registers a staged host before post-prepare verification so close can drain it', async () => {
    const root = fs.mkdtempSync(
      path.join(os.tmpdir(), 'rslint-api-config-staged-close-'),
    );
    const configPath = path.join(root, 'rslint.config.mjs');
    fs.writeFileSync(configPath, '// stable config bytes\n');
    let fingerprintReads = 0;
    let releasePostPrepare!: () => void;
    let markPostPrepareStarted!: () => void;
    const postPrepareStarted = new Promise<void>((resolve) => {
      markPostPrepareStarted = resolve;
    });
    const postPrepareGate = new Promise<void>((resolve) => {
      releasePostPrepare = resolve;
    });
    const configHost = new ConfigModuleHost({
      loadCached: async () => [
        { plugins: { local: { rules: { example: {} } } } },
      ],
      readSource: async (sourcePath) => {
        fingerprintReads++;
        if (fingerprintReads === 4) {
          markPostPrepareStarted();
          await postPrepareGate;
        }
        return fs.promises.readFile(sourcePath);
      },
    });
    const request = {
      protocolVersion: CONFIG_DISCOVERY_PROTOCOL_VERSION,
      transactionId: 'api-staged-close',
      effectiveConfigIds: ['root'],
    } as const;
    const lifecycle = new PluginHostLifecycle();
    let closing = false;
    let shutdownCalls = 0;

    try {
      await configHost.loadConfigs({
        protocolVersion: CONFIG_DISCOVERY_PROTOCOL_VERSION,
        transactionId: request.transactionId,
        loadMode: 'cached',
        candidates: [
          {
            id: 'root',
            configPath,
            configDirectory: root,
          },
        ],
      });

      const activation = stageNativeConfigActivation(
        configHost,
        request,
        async () => async () => ({
          async lint() {
            return { results: [] };
          },
          async shutdown() {
            shutdownCalls++;
          },
        }),
        {
          onLog: () => undefined,
          isClosing: () => closing,
          lifecycle,
        },
      );
      await postPrepareStarted;
      closing = true;
      await lifecycle.shutdownAll();
      expect(shutdownCalls).toBe(1);

      releasePostPrepare();
      await expect(activation).rejects.toThrow('rslint service is closing');
      expect(shutdownCalls).toBe(1);
    } finally {
      releasePostPrepare();
      configHost.deleteSession(request.transactionId);
      await cleanupTempDir(root);
    }
  });

  test('defers getRpcChannel until the created plugin host requests it', async () => {
    const root = fs.mkdtempSync(
      path.join(os.tmpdir(), 'rslint-api-lazy-rpc-activation-'),
    );
    const configPath = path.join(root, 'rslint.config.mjs');
    fs.writeFileSync(configPath, '// stable config bytes\n');
    const configHost = new ConfigModuleHost({
      loadCached: async () => [
        { plugins: { local: { rules: { example: {} } } } },
      ],
    });
    const request = {
      protocolVersion: CONFIG_DISCOVERY_PROTOCOL_VERSION,
      transactionId: 'api-lazy-rpc',
      effectiveConfigIds: ['root'],
    } as const;
    let rpcOpenCalls = 0;
    let receivedRpcArg: unknown;

    try {
      await configHost.loadConfigs({
        protocolVersion: CONFIG_DISCOVERY_PROTOCOL_VERSION,
        transactionId: request.transactionId,
        loadMode: 'cached',
        candidates: [
          {
            id: 'root',
            configPath,
            configDirectory: root,
          },
        ],
      });

      const { pluginHost } = await stageNativeConfigActivation(
        configHost,
        request,
        async () => async (_configs, options) => {
          receivedRpcArg = options?.rpcChannel;
          return {
            async lint() {
              return { results: [] };
            },
            async shutdown() {
              return undefined;
            },
          };
        },
        {
          onLog: () => undefined,
          isClosing: () => false,
          getRpcChannel: async () => {
            rpcOpenCalls++;
            return undefined;
          },
        },
      );

      expect(pluginHost).not.toBeNull();
      expect(rpcOpenCalls).toBe(0);
      expect(typeof receivedRpcArg).toBe('function');
      await (receivedRpcArg as () => Promise<unknown>)();
      expect(rpcOpenCalls).toBe(1);
      await pluginHost?.shutdown();
    } finally {
      configHost.deleteSession(request.transactionId);
      await cleanupTempDir(root);
    }
  });

  test('forwards AbortSignal to createPluginLintHost and cancels in-flight build', async () => {
    const root = fs.mkdtempSync(
      path.join(os.tmpdir(), 'rslint-api-abort-activation-'),
    );
    const configPath = path.join(root, 'rslint.config.mjs');
    fs.writeFileSync(configPath, '// stable config bytes\n');
    const configHost = new ConfigModuleHost({
      loadCached: async () => [
        { plugins: { local: { rules: { example: {} } } } },
      ],
    });
    const request = {
      protocolVersion: CONFIG_DISCOVERY_PROTOCOL_VERSION,
      transactionId: 'api-abort-signal',
      effectiveConfigIds: ['root'],
    } as const;
    const controller = new AbortController();
    let receivedSignal: AbortSignal | undefined;
    let receivedPrewarm: unknown;
    let markBuildStarted!: () => void;
    const buildStarted = new Promise<void>((resolve) => {
      markBuildStarted = resolve;
    });

    try {
      await configHost.loadConfigs({
        protocolVersion: CONFIG_DISCOVERY_PROTOCOL_VERSION,
        transactionId: request.transactionId,
        loadMode: 'cached',
        candidates: [
          {
            id: 'root',
            configPath,
            configDirectory: root,
          },
        ],
      });

      const activation = stageNativeConfigActivation(
        configHost,
        request,
        async () => async (_configs, options) => {
          receivedPrewarm = options?.onPrewarmReady;
          receivedSignal = options?.signal;
          markBuildStarted();
          return new Promise((_resolve, reject) => {
            options?.signal?.addEventListener(
              'abort',
              () => {
                reject(
                  options.signal?.reason instanceof Error
                    ? options.signal.reason
                    : new Error('aborted'),
                );
              },
              { once: true },
            );
          });
        },
        {
          onLog: () => undefined,
          isClosing: () => controller.signal.aborted,
          getRpcChannel: async () => undefined,
          signal: controller.signal,
        },
      );

      await buildStarted;
      expect(receivedPrewarm).toBeUndefined();
      expect(receivedSignal).toBe(controller.signal);
      controller.abort(new Error('rslint service is closing'));
      await expect(activation).rejects.toThrow('rslint service is closing');
    } finally {
      configHost.deleteSession(request.transactionId);
      await cleanupTempDir(root);
    }
  });
});
