import { describe, expect, rs, test } from 'rstack/test';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';

import {
  CONFIG_DISCOVERY_PROTOCOL_VERSION,
  ConfigModuleHost,
  type ActivateConfigsResponse,
  type ConfigModuleActivationPlan,
  type ConfigModuleCandidate,
  type LoadConfigsRequest,
} from '../src/config/config-loader.js';

import { cleanupTempDir } from './cleanup-temp-dir.js';

interface Deferred<T> {
  promise: Promise<T>;
  resolve(value: T): void;
}

function deferred<T>(): Deferred<T> {
  let resolve!: (value: T) => void;
  const promise = new Promise<T>((res) => {
    resolve = res;
  });
  return { promise, resolve };
}

function createTempDir(): string {
  return fs.mkdtempSync(path.join(os.tmpdir(), 'rslint-config-host-test-'));
}

function candidate(
  root: string,
  id: string,
  name = `${id}.config.js`,
  configDirectory = root,
): ConfigModuleCandidate {
  const configPath = path.join(root, name);
  if (!fs.existsSync(configPath)) fs.writeFileSync(configPath, `// ${id}\n`);
  return { id, configPath, configDirectory };
}

function request(
  transactionId: string,
  candidates: ConfigModuleCandidate[],
  loadMode: 'cached' | 'fresh' = 'cached',
  singleThreaded = false,
): LoadConfigsRequest {
  return {
    protocolVersion: CONFIG_DISCOVERY_PROTOCOL_VERSION,
    transactionId,
    loadMode,
    ...(singleThreaded ? { singleThreaded: true } : {}),
    candidates,
  };
}

async function activateWithPlan(
  host: ConfigModuleHost,
  transactionId: string,
  effectiveConfigIds: string[],
): Promise<{
  response: ActivateConfigsResponse;
  plan: ConfigModuleActivationPlan;
}> {
  let plan: ConfigModuleActivationPlan | undefined;
  const response = await host.activateConfigs(
    {
      protocolVersion: CONFIG_DISCOVERY_PROTOCOL_VERSION,
      transactionId,
      effectiveConfigIds,
    },
    undefined,
    async (candidate) => {
      plan = candidate;
    },
  );
  if (!plan) throw new Error('activation prepare callback was not called');
  return { response, plan };
}

describe('ConfigModuleHost', () => {
  test('loads a batch concurrently and returns results in candidate order', async () => {
    const root = createTempDir();
    const slow = candidate(root, 'slow');
    const fast = candidate(root, 'fast');
    const slowStarted = deferred<void>();
    const fastStarted = deferred<void>();
    const releaseSlow = deferred<void>();
    const releaseFast = deferred<void>();
    const completionOrder: string[] = [];

    const host = new ConfigModuleHost({
      loadCached: async (configPath) => {
        const id = path.basename(configPath).split('.')[0];
        if (id === 'slow') {
          slowStarted.resolve();
          await releaseSlow.promise;
        } else {
          fastStarted.resolve();
          await releaseFast.promise;
        }
        completionOrder.push(id);
        return [{ name: id }];
      },
    });

    try {
      const loading = host.loadConfigs(request('tx-order', [slow, fast]));
      await Promise.all([slowStarted.promise, fastStarted.promise]);
      releaseFast.resolve();
      await Promise.resolve();
      releaseSlow.resolve();
      const response = await loading;

      expect(completionOrder).toEqual(['fast', 'slow']);
      expect(response.results.map(({ id }) => id)).toEqual(['slow', 'fast']);
      expect(response.results.map(({ status }) => status)).toEqual([
        'loaded',
        'loaded',
      ]);
    } finally {
      await cleanupTempDir(root);
    }
  });

  test('loads a batch serially when singleThreaded is requested', async () => {
    const root = createTempDir();
    const first = candidate(root, 'first');
    const second = candidate(root, 'second');
    const firstStarted = deferred<void>();
    const secondStarted = deferred<void>();
    const releaseFirst = deferred<void>();
    const releaseSecond = deferred<void>();
    const completionOrder: string[] = [];
    let secondHasStarted = false;
    const host = new ConfigModuleHost({
      loadCached: async (configPath) => {
        const id = path.basename(configPath).split('.')[0];
        if (id === 'first') {
          firstStarted.resolve();
          await releaseFirst.promise;
        } else {
          secondHasStarted = true;
          secondStarted.resolve();
          await releaseSecond.promise;
        }
        completionOrder.push(id);
        return [{ name: id }];
      },
    });

    try {
      const loading = host.loadConfigs(
        request('tx-serial', [first, second], 'cached', true),
      );
      await firstStarted.promise;
      await Promise.resolve();
      expect(secondHasStarted).toBe(false);
      releaseFirst.resolve();
      await secondStarted.promise;
      releaseSecond.resolve();
      const response = await loading;

      expect(completionOrder).toEqual(['first', 'second']);
      expect(response.results.map(({ id }) => id)).toEqual(['first', 'second']);
      await expect(
        host.loadConfigs(request('tx-serial', [], 'cached', false)),
      ).rejects.toThrow('cannot change singleThreaded mode');
    } finally {
      await cleanupTempDir(root);
    }
  });

  test('contains config evaluation and normalization failures per candidate', async () => {
    const root = createTempDir();
    const good = candidate(root, 'good');
    const runtimeFailure = candidate(root, 'runtime');
    const invalid = candidate(root, 'invalid');
    const host = new ConfigModuleHost({
      loadCached: async (configPath) => {
        const id = path.basename(configPath).split('.')[0];
        if (id === 'runtime') throw new Error('boom from config');
        if (id === 'invalid') return { rules: {} };
        return [{ rules: { 'no-console': 'error' } }];
      },
    });

    try {
      const response = await host.loadConfigs(
        request('tx-failures', [good, runtimeFailure, invalid]),
      );
      expect(response.results[0]).toMatchObject({
        id: 'good',
        status: 'loaded',
      });
      expect(response.results[1]).toMatchObject({
        id: 'runtime',
        status: 'failed',
        error: { code: 'load', message: 'boom from config' },
      });
      expect(response.results[2]).toMatchObject({
        id: 'invalid',
        status: 'failed',
        error: {
          code: 'invalid',
          message: expect.stringContaining('must export an array'),
        },
      });
      expect(
        response.results.every(
          (result) =>
            !('sourceFingerprint' in result) &&
            !('eslintPlugins' in result) &&
            (result.status !== 'loaded' ||
              result.entries.every((entry) => !('eslintPlugins' in entry))),
        ),
      ).toBe(true);
    } finally {
      await cleanupTempDir(root);
    }
  });

  test('omits eslintPlugins from loadConfigs wire entries while preserving activation metadata', async () => {
    const root = createTempDir();
    const withPlugin = candidate(root, 'with-plugin');
    let toJsonCalls = 0;
    const inheritedPluginsEntry = Object.assign(
      Object.create({
        plugins: { inherited: { rules: { check: {} } } },
      }) as Record<string, unknown>,
      { ignores: ['dist/**'] },
    );
    const host = new ConfigModuleHost({
      loadCached: async () => [
        {
          plugins: { local: { rules: { ruleB: {}, ruleA: {} } } },
          rules: { 'local/ruleA': 'error' },
          settings: {
            marker: {
              toJSON() {
                toJsonCalls++;
                return 'ok';
              },
            },
          },
        },
        {
          files: ['src/**/*.ts'],
          rules: { 'no-console': 'warn' },
        },
        inheritedPluginsEntry,
      ],
    });

    try {
      const loaded = await host.loadConfigs(
        request('tx-wire-strip', [withPlugin]),
      );
      expect(toJsonCalls).toBe(1);
      expect(loaded.results).toHaveLength(1);
      const first = loaded.results[0];
      expect(first.status).toBe('loaded');
      if (first.status === 'loaded') {
        expect(first.entries).toEqual([
          {
            plugins: ['local'],
            rules: { 'local/ruleA': 'error' },
            settings: { marker: 'ok' },
          },
          {
            files: ['src/**/*.ts'],
            rules: { 'no-console': 'warn' },
          },
          {
            ignores: ['dist/**'],
            plugins: ['inherited'],
          },
        ]);
        expect(
          first.entries.every((entry) => !('eslintPlugins' in entry)),
        ).toBe(true);
      }

      const { response, plan } = await activateWithPlan(host, 'tx-wire-strip', [
        withPlugin.id,
      ]);
      expect(response.eslintPluginEntries).toEqual([
        { prefix: 'local', ruleNames: ['ruleA', 'ruleB'] },
        { prefix: 'inherited', ruleNames: ['check'] },
      ]);
      expect(plan.configs[0].entries[0]).toMatchObject({
        eslintPlugins: { local: { ruleNames: ['ruleA', 'ruleB'] } },
      });
      expect('eslintPlugins' in plan.configs[0].entries[1]).toBe(false);
      expect(plan.configs[0].entries[2]).toMatchObject({
        ignores: ['dist/**'],
        plugins: ['inherited'],
        eslintPlugins: { inherited: { ruleNames: ['check'] } },
      });
      expect(plan.pluginConfigs).toHaveLength(1);
      expect(plan.pluginConfigs[0].configPath).toBe(withPlugin.configPath);
    } finally {
      await cleanupTempDir(root);
    }
  });

  test('uses the fresh loader only for fresh sessions', async () => {
    const root = createTempDir();
    const cachedConfig = candidate(root, 'cached');
    const freshConfig = candidate(root, 'fresh');
    const calls: string[] = [];
    const host = new ConfigModuleHost({
      loadCached: async () => {
        calls.push('cached');
        return [];
      },
      loadFresh: async () => {
        calls.push('fresh');
        return [];
      },
    });

    try {
      await host.loadConfigs(request('tx-cached', [cachedConfig], 'cached'));
      await host.loadConfigs(request('tx-fresh', [freshConfig], 'fresh'));
      expect(calls).toEqual(['cached', 'fresh']);
      await expect(
        host.loadConfigs(request('tx-fresh', [], 'cached')),
      ).rejects.toThrow('cannot change loadMode');
    } finally {
      await cleanupTempDir(root);
    }
  });

  test('uses the production config loader and normalizer by default', async () => {
    const root = createTempDir();
    const config = candidate(root, 'default', 'rslint.config.mjs');
    fs.writeFileSync(
      config.configPath,
      'export default [{ rules: { "no-console": "error" } }];\n',
    );
    const host = new ConfigModuleHost();

    try {
      const response = await host.loadConfigs(request('tx-default', [config]));
      expect(response.results[0]).toMatchObject({
        id: 'default',
        status: 'loaded',
        entries: [{ rules: { 'no-console': 'error' } }],
      });
    } finally {
      await cleanupTempDir(root);
    }
  });

  test('marks a config changed during evaluation as failed', async () => {
    const root = createTempDir();
    const changed = candidate(root, 'changed');
    const host = new ConfigModuleHost({
      loadCached: async (configPath) => {
        fs.writeFileSync(configPath, '// changed while evaluating\n');
        return [];
      },
    });

    try {
      const response = await host.loadConfigs(request('tx-changed', [changed]));
      expect(response.results[0]).toMatchObject({
        id: 'changed',
        status: 'failed',
        error: {
          code: 'CONFIG_CHANGED_DURING_LOAD',
          message: expect.stringContaining('changed while it was being loaded'),
        },
      });
    } finally {
      await cleanupTempDir(root);
    }
  });

  test('summarizes only effective configs and derives plugin descriptors', async () => {
    const root = createTempDir();
    const first = candidate(root, 'first');
    const secondDirectory = path.join(root, 'nested');
    fs.mkdirSync(secondDirectory);
    // Go's canonical path representation uses forward slashes on every OS.
    // The routing identity must survive the Node module host byte-for-byte;
    // path.normalize would otherwise rewrite it on Windows only.
    const secondRoutingDirectory = secondDirectory.replaceAll(path.sep, '/');
    const second = candidate(
      root,
      'second',
      'second.config.js',
      secondRoutingDirectory,
    );
    const host = new ConfigModuleHost({
      loadCached: async (configPath) => {
        const id = path.basename(configPath).split('.')[0];
        if (id === 'first') {
          return [
            {
              plugins: {
                shared: { rules: { alpha: {}, common: {} } },
              },
            },
          ];
        }
        return [
          {
            plugins: {
              shared: { rules: { beta: {}, common: {} } },
              nested: { rules: { only: {} } },
            },
          },
        ];
      },
    });

    try {
      const loaded = await host.loadConfigs(
        request('tx-summary', [first, second]),
      );
      // Mutating a response must not corrupt the immutable session copy.
      const firstResult = loaded.results[0];
      if (firstResult.status === 'loaded') firstResult.entries.length = 0;

      const { plan: summary } = await activateWithPlan(host, 'tx-summary', [
        'second',
        'first',
      ]);
      expect(summary.configs.map(({ id }) => id)).toEqual(['second', 'first']);
      expect(summary.configs[1].entries).toHaveLength(1);
      expect(summary.pluginConfigs).toEqual([
        {
          configPath: second.configPath,
          configDirectory: second.configDirectory,
          sourceFingerprint: summary.configs[0].sourceFingerprint,
        },
        {
          configPath: first.configPath,
          configDirectory: first.configDirectory,
          sourceFingerprint: summary.configs[1].sourceFingerprint,
        },
      ]);
      expect(summary.eslintPluginEntries).toEqual([
        { prefix: 'shared', ruleNames: ['beta', 'common', 'alpha'] },
        { prefix: 'nested', ruleNames: ['only'] },
      ]);

      const { plan: firstOnly } = await activateWithPlan(host, 'tx-summary', [
        'first',
      ]);
      expect(firstOnly.pluginConfigs).toEqual([
        {
          configPath: first.configPath,
          configDirectory: first.configDirectory,
          sourceFingerprint: firstOnly.configs[0].sourceFingerprint,
        },
      ]);
      expect(firstOnly.eslintPluginEntries).toEqual([
        { prefix: 'shared', ruleNames: ['alpha', 'common'] },
      ]);

      const { response: activation } = await activateWithPlan(
        host,
        'tx-summary',
        ['second'],
      );
      expect(activation).toEqual({
        transactionId: 'tx-summary',
        eslintPluginEntries: [
          { prefix: 'shared', ruleNames: ['beta', 'common'] },
          { prefix: 'nested', ruleNames: ['only'] },
        ],
      });
    } finally {
      await cleanupTempDir(root);
    }
  });

  test('rechecks source fingerprints before producing a session summary', async () => {
    const root = createTempDir();
    const config = candidate(root, 'stale');
    const host = new ConfigModuleHost({ loadCached: async () => [] });

    try {
      await host.loadConfigs(request('tx-stale', [config]));
      fs.writeFileSync(config.configPath, '// edited after load\n');
      await expect(
        host.activateConfigs({
          protocolVersion: CONFIG_DISCOVERY_PROTOCOL_VERSION,
          transactionId: 'tx-stale',
          effectiveConfigIds: ['stale'],
        }),
      ).rejects.toThrow('changed while it was being loaded');
    } finally {
      await cleanupTempDir(root);
    }
  });

  test('rejects activation when plugin preparation changes an effective source', async () => {
    const root = createTempDir();
    const config = candidate(root, 'prepare-race');
    const host = new ConfigModuleHost({ loadCached: async () => [] });
    const activationRequest = {
      protocolVersion: CONFIG_DISCOVERY_PROTOCOL_VERSION,
      transactionId: 'tx-prepare-race',
      effectiveConfigIds: ['prepare-race'],
    } as const;
    let prepared = false;

    try {
      await host.loadConfigs(request('tx-prepare-race', [config]));
      await expect(
        host.activateConfigs(activationRequest, undefined, async () => {
          prepared = true;
          fs.writeFileSync(config.configPath, '// worker imported new bytes\n');
        }),
      ).rejects.toThrow('plugin host was being prepared');
      expect(prepared).toBe(true);
      // The caller still owns explicit commit/abort cleanup after a rejected
      // activation; no stale activation was returned from the session.
      expect(host.deleteSession('tx-prepare-race')).toBe(true);
      expect(host.deleteSession('tx-prepare-race')).toBe(false);
    } finally {
      await cleanupTempDir(root);
    }
  });

  test('reuses a candidate ID within one session', async () => {
    const root = createTempDir();
    const config = candidate(root, 'same');
    let calls = 0;
    const host = new ConfigModuleHost({
      loadCached: async () => {
        calls++;
        return [{ name: 'original' }];
      },
    });

    try {
      const first = await host.loadConfigs(request('tx-repeat', [config]));
      if (first.results[0].status === 'loaded') {
        first.results[0].entries[0].name = 'mutated';
      }
      const second = await host.loadConfigs(request('tx-repeat', [config]));
      expect(calls).toBe(1);
      expect(second.results[0]).toMatchObject({
        status: 'loaded',
        entries: [{ name: 'original' }],
      });
    } finally {
      await cleanupTempDir(root);
    }
  });

  for (const separateBatches of [false, true]) {
    test(`keeps failed module aliases independent (separateBatches=${separateBatches})`, async () => {
      const root = createTempDir();
      const first = candidate(
        root,
        'first',
        'broken.config.mjs',
        path.join(root, 'a'),
      );
      const second = {
        ...first,
        id: 'second',
        configDirectory: path.join(root, 'b'),
      };
      const ancestor = candidate(root, 'ancestor');
      const host = new ConfigModuleHost({
        loadCached: async (configPath) => {
          if (configPath === first.configPath) throw new Error('broken module');
          return [{ name: 'ancestor' }];
        },
      });

      try {
        const initial = await host.loadConfigs(
          request(
            'tx-aliases',
            separateBatches ? [first, ancestor] : [first, second, ancestor],
          ),
        );
        const results = [...initial.results];
        if (separateBatches) {
          const later = await host.loadConfigs(request('tx-aliases', [second]));
          results.push(...later.results);
        }
        for (const id of [first.id, second.id]) {
          expect(results.find((result) => result.id === id)).toMatchObject({
            status: 'failed',
            error: { message: 'broken module' },
          });
        }
        const { plan } = await activateWithPlan(host, 'tx-aliases', [
          ancestor.id,
        ]);
        expect(
          plan.configs.map(({ configDirectory }) => configDirectory),
        ).toEqual([root]);
      } finally {
        host.deleteSession('tx-aliases');
        await cleanupTempDir(root);
      }
    });
  }

  test('rejects ambiguous IDs and unknown effective candidates', async () => {
    const root = createTempDir();
    const one = candidate(root, 'one');
    const host = new ConfigModuleHost({ loadCached: async () => [] });

    try {
      await expect(
        host.loadConfigs(request('tx-duplicates', [one, one])),
      ).rejects.toThrow('duplicate id');
      const duplicate = { ...one, id: 'duplicate' };
      await expect(
        host.loadConfigs(request('tx-paths', [one, duplicate])),
      ).rejects.toThrow('same configPath and configDirectory');
      await host.loadConfigs(request('tx-known', [one]));
      await expect(
        host.loadConfigs(request('tx-known', [duplicate])),
      ).rejects.toThrow('same configPath and configDirectory');
      await expect(
        host.activateConfigs({
          protocolVersion: CONFIG_DISCOVERY_PROTOCOL_VERSION,
          transactionId: 'tx-known',
          effectiveConfigIds: ['missing'],
        }),
      ).rejects.toThrow('unknown effective config id');
      expect(host.deleteSession('tx-known')).toBe(true);
      expect(host.deleteSession('tx-known')).toBe(false);
    } finally {
      await cleanupTempDir(root);
    }
  });

  test('skips redundant post-prepare verification when prepare is omitted and avoids re-parsing entries during activation unless accessed', async () => {
    const root = createTempDir();
    const cfg = candidate(root, 'perf-opt');
    let readSourceCalls = 0;
    const host = new ConfigModuleHost({
      loadCached: async () => [
        {
          plugins: {
            local: { rules: { ruleA: {}, ruleB: {} } },
          },
          rules: { 'local/ruleA': 'error' },
        },
      ],
      readSource: async (configPath) => {
        readSourceCalls++;
        return fs.promises.readFile(configPath);
      },
    });

    try {
      await host.loadConfigs(request('tx-opt', [cfg]));
      // #loadCandidate reads source twice (before + after module eval).
      expect(readSourceCalls).toBe(2);

      // 1. activateConfigs WITHOUT prepare: 1 fingerprint read, 0 JSON.parse calls.
      readSourceCalls = 0;
      const parseSpy = rs.spyOn(JSON, 'parse');
      try {
        const res = await host.activateConfigs({
          protocolVersion: CONFIG_DISCOVERY_PROTOCOL_VERSION,
          transactionId: 'tx-opt',
          effectiveConfigIds: ['perf-opt'],
        });
        expect(readSourceCalls).toBe(1);
        expect(parseSpy).not.toHaveBeenCalled();
        expect(res.eslintPluginEntries).toEqual([
          { prefix: 'local', ruleNames: ['ruleA', 'ruleB'] },
        ]);

        // 2. activateConfigs WITH prepare that only reads pluginConfigs/eslintPluginEntries:
        //    2 fingerprint reads (pre + post prepare), STILL 0 JSON.parse calls.
        readSourceCalls = 0;
        let seenPluginConfigs = 0;
        await host.activateConfigs(
          {
            protocolVersion: CONFIG_DISCOVERY_PROTOCOL_VERSION,
            transactionId: 'tx-opt',
            effectiveConfigIds: ['perf-opt'],
          },
          undefined,
          async (plan) => {
            seenPluginConfigs = plan.pluginConfigs.length;
          },
        );
        expect(seenPluginConfigs).toBe(1);
        expect(readSourceCalls).toBe(2);
        expect(parseSpy).not.toHaveBeenCalled();

        // 3. Reading plan.configs[0].entries lazily restores full entries with eslintPlugins
        //    and isolates mutations across activations.
        let capturedEntries: Record<string, unknown>[] | undefined;
        await host.activateConfigs(
          {
            protocolVersion: CONFIG_DISCOVERY_PROTOCOL_VERSION,
            transactionId: 'tx-opt',
            effectiveConfigIds: ['perf-opt'],
          },
          undefined,
          async (plan) => {
            capturedEntries = plan.configs[0].entries;
            (
              capturedEntries[0].eslintPlugins as Record<
                string,
                { ruleNames: string[] }
              >
            ).local.ruleNames.push('mutated');
          },
        );
        expect(parseSpy).toHaveBeenCalledTimes(1);
        expect(capturedEntries?.[0]).toMatchObject({
          eslintPlugins: {
            local: { ruleNames: ['ruleA', 'ruleB', 'mutated'] },
          },
        });
        const afterMutation = await host.activateConfigs({
          protocolVersion: CONFIG_DISCOVERY_PROTOCOL_VERSION,
          transactionId: 'tx-opt',
          effectiveConfigIds: ['perf-opt'],
        });
        expect(afterMutation.eslintPluginEntries).toEqual([
          { prefix: 'local', ruleNames: ['ruleA', 'ruleB'] },
        ]);

        // 4. Lazy EffectiveConfigModule.entries preserves Object.keys, spread,
        //    JSON.stringify, repeated-read identity, Object.freeze, and Object.seal.
        const { plan: plainPlan } = await activateWithPlan(host, 'tx-opt', [
          'perf-opt',
        ]);
        const plainCfg = plainPlan.configs[0];
        expect(Object.keys(plainCfg)).toEqual([
          'id',
          'configPath',
          'configDirectory',
          'entries',
          'sourceFingerprint',
        ]);
        const spreadCopy = { ...plainCfg };
        expect(spreadCopy.entries).toBe(plainCfg.entries);
        expect(JSON.parse(JSON.stringify(plainCfg))).toEqual(spreadCopy);

        const { plan: frozenPlan } = await activateWithPlan(host, 'tx-opt', [
          'perf-opt',
        ]);
        const frozenCfg = Object.freeze(frozenPlan.configs[0]);
        const frozenEntries1 = frozenCfg.entries;
        const frozenEntries2 = frozenCfg.entries;
        expect(frozenEntries1).toBe(frozenEntries2);
        expect(frozenEntries1[0]).toMatchObject({
          eslintPlugins: { local: { ruleNames: ['ruleA', 'ruleB'] } },
        });
        expect(() => {
          frozenCfg.entries = [];
        }).toThrow(TypeError);

        const { plan: sealedPlan } = await activateWithPlan(host, 'tx-opt', [
          'perf-opt',
        ]);
        const sealedCfg = Object.seal(sealedPlan.configs[0]);
        expect(sealedCfg.entries[0]).toMatchObject({
          rules: { 'local/ruleA': 'error' },
        });
        const replacement = [{ rules: { 'no-console': 'off' } }];
        sealedCfg.entries = replacement;
        expect(sealedCfg.entries).toBe(replacement);
      } finally {
        parseSpy.mockRestore();
      }
    } finally {
      host.deleteSession('tx-opt');
      await cleanupTempDir(root);
    }
  });

  test('rejects pending activateConfigs without prepare when session is deleted or replaced mid-flight', async () => {
    const root = createTempDir();
    const cfg = candidate(root, 'a', 'rslint.config.mjs');
    fs.writeFileSync(
      cfg.configPath,
      'export default [{ plugins: { demo: { rules: { example: {} } } } }];\n',
    );

    try {
      // 1. Immediate deleteSession while activateConfigs (without prepare) is pending
      //    using the default file loader.
      const defaultHost = new ConfigModuleHost();
      await defaultHost.loadConfigs(request('tx', [cfg]));
      const pendingImmediate = defaultHost.activateConfigs({
        protocolVersion: CONFIG_DISCOVERY_PROTOCOL_VERSION,
        transactionId: 'tx',
        effectiveConfigIds: ['a'],
      });
      expect(defaultHost.deleteSession('tx')).toBe(true);
      await expect(pendingImmediate).rejects.toThrow(
        'unknown transaction "tx"',
      );

      // 2. deleteSession while the single fingerprint read is actively in flight
      //    still rejects after await and preserves the single fingerprint read.
      let readStarted = deferred<void>();
      let releaseRead = deferred<void>();
      let pauseReads = false;
      let readCount = 0;
      const inflightHost = new ConfigModuleHost({
        loadCached: async () => [
          { plugins: { demo: { rules: { example: {} } } } },
        ],
        readSource: async (configPath) => {
          readCount++;
          if (pauseReads) {
            readStarted.resolve();
            await releaseRead.promise;
          }
          return fs.promises.readFile(configPath);
        },
      });
      await inflightHost.loadConfigs(request('tx-inflight', [cfg]));
      readCount = 0;
      pauseReads = true;

      const pendingInflight = inflightHost.activateConfigs({
        protocolVersion: CONFIG_DISCOVERY_PROTOCOL_VERSION,
        transactionId: 'tx-inflight',
        effectiveConfigIds: ['a'],
      });
      await readStarted.promise;
      expect(inflightHost.deleteSession('tx-inflight')).toBe(true);
      releaseRead.resolve();
      await expect(pendingInflight).rejects.toThrow(
        'unknown transaction "tx-inflight"',
      );
      expect(readCount).toBe(1);

      // 3. Deleting and re-registering a new session with the same transactionId
      //    while activation is in flight still rejects the superseded activation.
      pauseReads = false;
      await inflightHost.loadConfigs(request('tx-replaced', [cfg]));
      readStarted = deferred<void>();
      releaseRead = deferred<void>();
      pauseReads = true;

      const pendingReplaced = inflightHost.activateConfigs({
        protocolVersion: CONFIG_DISCOVERY_PROTOCOL_VERSION,
        transactionId: 'tx-replaced',
        effectiveConfigIds: ['a'],
      });
      await readStarted.promise;
      expect(inflightHost.deleteSession('tx-replaced')).toBe(true);
      pauseReads = false;
      await inflightHost.loadConfigs(request('tx-replaced', [cfg]));
      releaseRead.resolve();
      await expect(pendingReplaced).rejects.toThrow(
        'unknown transaction "tx-replaced"',
      );
      inflightHost.deleteSession('tx-replaced');
    } finally {
      await cleanupTempDir(root);
    }
  });

  test('does not leak empty sessions on pre-aborted or invalid initial batches and rejects deleted/replaced loadConfigs before publish', async () => {
    const root = createTempDir();
    const one = candidate(root, 'one');
    const other = candidate(root, 'other');
    const samePath = { ...one, id: 'same-path' };

    try {
      // 1. Pre-aborted loadConfigs must not allocate a session or invoke loaders.
      let loadCalls = 0;
      const host = new ConfigModuleHost({
        loadCached: async () => {
          loadCalls++;
          return [];
        },
      });
      const aborted = new AbortController();
      aborted.abort(new Error('already aborted'));
      await expect(
        host.loadConfigs(request('tx-pre-aborted', [one]), aborted.signal),
      ).rejects.toThrow('already aborted');
      expect(loadCalls).toBe(0);
      expect(host.deleteSession('tx-pre-aborted')).toBe(false);

      // 2. Failing #validateCandidateBatch on a newly created session deletes
      //    the orphaned empty session, while failing on an existing session keeps it.
      await expect(
        host.loadConfigs(request('tx-bad-new-dup', [one, one])),
      ).rejects.toThrow('duplicate id');
      expect(host.deleteSession('tx-bad-new-dup')).toBe(false);

      await expect(
        host.loadConfigs(request('tx-bad-new-path', [one, samePath])),
      ).rejects.toThrow('same configPath and configDirectory');
      expect(host.deleteSession('tx-bad-new-path')).toBe(false);

      await host.loadConfigs(request('tx-existing', [one]));
      await expect(
        host.loadConfigs(request('tx-existing', [samePath])),
      ).rejects.toThrow('same configPath and configDirectory');
      expect(host.deleteSession('tx-existing')).toBe(true);

      // 3. Deleting a session mid-load rejects before publishing results.
      let started = deferred<void>();
      let release = deferred<void>();
      let pause = true;
      const raceHost = new ConfigModuleHost({
        loadCached: async () => {
          if (pause) {
            started.resolve();
            await release.promise;
          }
          return [{ rules: { 'no-console': 'error' } }];
        },
      });

      const pendingDeleted = raceHost.loadConfigs(
        request('tx-del-load', [one]),
      );
      await started.promise;
      expect(raceHost.deleteSession('tx-del-load')).toBe(true);
      release.resolve();
      await expect(pendingDeleted).rejects.toThrow(
        'unknown transaction "tx-del-load"',
      );
      expect(raceHost.deleteSession('tx-del-load')).toBe(false);

      // 4. Deleting and recreating the same transactionId mid-load rejects the
      //    superseded loadConfigs without corrupting the replacement session.
      started = deferred<void>();
      release = deferred<void>();
      pause = true;
      const pendingSuperseded = raceHost.loadConfigs(
        request('tx-replace-load', [one]),
      );
      await started.promise;
      expect(raceHost.deleteSession('tx-replace-load')).toBe(true);
      pause = false;
      await raceHost.loadConfigs(request('tx-replace-load', [other]));
      release.resolve();
      await expect(pendingSuperseded).rejects.toThrow(
        'unknown transaction "tx-replace-load"',
      );
      // Replacement session only knows `other`, never leaked `one`.
      await expect(
        raceHost.activateConfigs({
          protocolVersion: CONFIG_DISCOVERY_PROTOCOL_VERSION,
          transactionId: 'tx-replace-load',
          effectiveConfigIds: ['one'],
        }),
      ).rejects.toThrow('unknown effective config id "one"');
      const active = await raceHost.activateConfigs({
        protocolVersion: CONFIG_DISCOVERY_PROTOCOL_VERSION,
        transactionId: 'tx-replace-load',
        effectiveConfigIds: ['other'],
      });
      expect(active.transactionId).toBe('tx-replace-load');
      raceHost.deleteSession('tx-replace-load');

      // 5. Aborting the first load on a newly-created session must not delete
      //    the session while a second load is already queued on it; once both
      //    abort, the empty session is removed cleanly.
      const queuedStart = deferred<void>();
      const queuedRelease = deferred<void>();
      const queuedHost = new ConfigModuleHost({
        loadCached: async (configPath) => {
          if (configPath === one.configPath) {
            queuedStart.resolve();
            await queuedRelease.promise;
          }
          return [{ rules: { 'no-console': 'error' } }];
        },
      });
      const abortA = new AbortController();
      const loadA = queuedHost.loadConfigs(
        request('tx-queued-abort', [one]),
        abortA.signal,
      );
      await queuedStart.promise;
      const loadB = queuedHost.loadConfigs(request('tx-queued-abort', [other]));
      abortA.abort(new Error('cancel A'));
      queuedRelease.resolve();

      await expect(loadA).rejects.toThrow('cancel A');
      const resB = await loadB;
      expect(resB.results.map((r) => ({ id: r.id, status: r.status }))).toEqual(
        [{ id: 'other', status: 'loaded' }],
      );
      const activatedB = await queuedHost.activateConfigs({
        protocolVersion: CONFIG_DISCOVERY_PROTOCOL_VERSION,
        transactionId: 'tx-queued-abort',
        effectiveConfigIds: ['other'],
      });
      expect(activatedB.transactionId).toBe('tx-queued-abort');
      expect(queuedHost.deleteSession('tx-queued-abort')).toBe(true);

      // If all queued loads on a newly-created session abort, no empty session leaks.
      const bothStart = deferred<void>();
      const bothRelease = deferred<void>();
      const bothAbortHost = new ConfigModuleHost({
        loadCached: async () => {
          bothStart.resolve();
          await bothRelease.promise;
          return [];
        },
      });
      const abortFirst = new AbortController();
      const abortSecond = new AbortController();
      const first = bothAbortHost.loadConfigs(
        request('tx-both-abort', [one]),
        abortFirst.signal,
      );
      await bothStart.promise;
      const second = bothAbortHost.loadConfigs(
        request('tx-both-abort', [other]),
        abortSecond.signal,
      );
      abortFirst.abort(new Error('cancel first'));
      abortSecond.abort(new Error('cancel second'));
      bothRelease.resolve();
      await expect(first).rejects.toThrow('cancel first');
      await expect(second).rejects.toThrow('cancel second');
      expect(bothAbortHost.deleteSession('tx-both-abort')).toBe(false);
    } finally {
      await cleanupTempDir(root);
    }
  });
});
