import { describe, expect, test } from 'rstack/test';

import { RSLintService } from '../src/service/service.js';
import {
  API_BINARY_TYPE_ORIGINS_CAPABILITY,
  API_COMPACT_PLUGIN_BATCH_CAPABILITY,
  API_REVERSE_CONFIG_LOAD_CAPABILITY,
  API_REVERSE_PLUGIN_LINT_CAPABILITY,
} from '../src/service/protocol.js';
import { enableCompactPluginWire } from '../src/service/compact-wire.js';
import {
  resolveNativeTypeServiceReply,
  resolveTypeServiceReply,
} from '../src/internal/plugin-type-service.js';
import { normalizeWindowsRootKey, projectFix } from '../src/api/rslint.js';
import type { IpcAttachment } from '../src/ipc/protocol.js';
import type {
  InboundRequestHandler,
  IpcMessage,
  RslintServiceInterface,
} from '../src/types.js';

class ReverseLintBackend implements RslintServiceInterface {
  inbound: InboundRequestHandler | null = null;
  lintPayloads: unknown[] = [];
  handshakes: string[][] = [];
  attachments?: readonly IpcAttachment[];

  protected beforeReverseLint(): Promise<void> {
    return Promise.resolve();
  }

  setInboundHandler(handler: InboundRequestHandler | null): void {
    this.inbound = handler;
  }

  async sendMessage(kind: string, data: any): Promise<any> {
    if (kind === 'handshake') {
      this.handshakes.push([...(data.capabilities ?? [])]);
      return {
        version: '6.0.0',
        ok: true,
        capabilities: ['reversePluginLint'],
      };
    }
    if (kind === 'exit') return {};
    if (kind !== 'lint') throw new Error(`unexpected kind ${kind}`);

    this.lintPayloads.push(data);
    await this.beforeReverseLint();
    if (!this.inbound) throw new Error('missing inbound handler');
    return this.inbound({
      id: 100,
      kind: 'pluginLint',
      data: { token: data.files?.[0] ?? data.patterns?.[0] },
      ...(this.attachments === undefined
        ? {}
        : { attachments: this.attachments }),
    } satisfies IpcMessage);
  }

  terminate(): void {
    // No process is owned by this in-memory backend.
  }
}

class GatedReverseLintBackend extends ReverseLintBackend {
  readonly firstLintStarted: Promise<void>;
  private markFirstLintStarted!: () => void;
  private readonly firstLintGate: Promise<void>;
  private releaseFirstLintGate!: () => void;
  private lintCount = 0;

  constructor() {
    super();
    this.firstLintStarted = new Promise((resolve) => {
      this.markFirstLintStarted = resolve;
    });
    this.firstLintGate = new Promise((resolve) => {
      this.releaseFirstLintGate = resolve;
    });
  }

  releaseFirstLint(): void {
    this.releaseFirstLintGate();
  }

  protected override async beforeReverseLint(): Promise<void> {
    this.lintCount++;
    if (this.lintCount !== 1) return;
    this.markFirstLintStarted();
    await this.firstLintGate;
  }
}

class HangingExitBackend extends ReverseLintBackend {
  terminated = false;
  exitRequests = 0;
  readonly exitRequested: Promise<void>;
  private markExitRequested!: () => void;

  constructor() {
    super();
    this.exitRequested = new Promise((resolve) => {
      this.markExitRequested = resolve;
    });
  }

  override async sendMessage(kind: string, data: any): Promise<any> {
    if (kind === 'exit') {
      this.exitRequests++;
      this.markExitRequested();
      return new Promise(() => {
        // Deliberately unresolved to exercise forced shutdown.
      });
    }
    return super.sendMessage(kind, data);
  }

  override terminate(): void {
    this.terminated = true;
  }
}

class HangingLintBackend extends ReverseLintBackend {
  terminated = false;
  exitRequests = 0;
  readonly lintStarted: Promise<void>;
  private markLintStarted!: () => void;

  constructor() {
    super();
    this.lintStarted = new Promise((resolve) => {
      this.markLintStarted = resolve;
    });
  }

  override async sendMessage(kind: string, data: any): Promise<any> {
    if (kind === 'lint') {
      this.markLintStarted();
      return new Promise(() => {
        // Deliberately unresolved to keep the lint request active.
      });
    }
    if (kind === 'exit') {
      this.exitRequests++;
      return {};
    }
    return super.sendMessage(kind, data);
  }

  override terminate(): void {
    this.terminated = true;
  }
}

interface CapturedTimer {
  delay: number;
  fired: boolean;
  readonly cleared: boolean;
  fire: () => void;
}

const NON_FIRING_TIMER_DELAY_MS = 24 * 60 * 60 * 1_000;

function captureServiceCloseTimer(service: RSLintService): {
  close: Promise<void>;
  timers: CapturedTimer[];
} {
  const originalSetTimeout = globalThis.setTimeout;
  const timers: CapturedTimer[] = [];

  globalThis.setTimeout = ((
    callback: (...args: any[]) => void,
    delay?: number,
    ...args: any[]
  ) => {
    if (delay !== 1_000) {
      return originalSetTimeout(callback, delay, ...args);
    }
    // Return a real (unref'ed) handle so production can clear it through the
    // original global after this synchronous capture window is restored.
    const handle = originalSetTimeout(
      () => undefined,
      NON_FIRING_TIMER_DELAY_MS,
    );
    handle.unref();
    const timer: CapturedTimer = {
      delay,
      fired: false,
      get cleared() {
        return (
          (handle as unknown as { _destroyed?: boolean })._destroyed === true
        );
      },
      fire() {
        if (timer.fired || timer.cleared) return;
        timer.fired = true;
        callback(...args);
      },
    };
    timers.push(timer);
    return handle;
  }) as typeof setTimeout;
  try {
    return { close: service.close(), timers };
  } finally {
    // close() installs its timeout before returning its Promise. Never retain
    // a global patch across an await: Rstest timeouts do not cancel a stuck
    // test body, so async restoration would leak into later tests.
    globalThis.setTimeout = originalSetTimeout;
  }
}

class ReverseConfigBackend extends ReverseLintBackend {
  handshakeCapabilities: string[] = [];

  override async sendMessage(kind: string, data: any): Promise<any> {
    if (kind === 'handshake') {
      this.handshakeCapabilities = [...(data.capabilities ?? [])];
      return {
        version: '6.0.0',
        ok: true,
        capabilities: [API_REVERSE_CONFIG_LOAD_CAPABILITY],
      };
    }
    if (kind === 'lint') {
      if (!this.inbound) throw new Error('missing inbound handler');
      const loaded = await this.inbound({
        id: 101,
        kind: 'loadConfigs',
        data: { transactionId: 'tx-service', candidates: ['candidate'] },
      });
      const activated = await this.inbound({
        id: 102,
        kind: 'activateConfigs',
        data: { transactionId: 'tx-service', effectiveConfigIds: ['config'] },
      });
      return { loaded, activated };
    }
    return super.sendMessage(kind, data);
  }
}

describe('RSLintService reverse lint request scoping', () => {
  test('forwards eslintPlugins and dispatches pluginLint to the call handler', async () => {
    const backend = new ReverseLintBackend();
    const service = new RSLintService(backend);
    const eslintPlugins = [{ prefix: 'local', ruleNames: ['program'] }];

    await expect(
      service.lint(
        { files: ['a.ts'], eslintPlugins },
        { pluginLint: (request) => ({ request, ok: true }) },
      ),
    ).resolves.toEqual({ request: { token: 'a.ts' }, ok: true });
    expect(backend.lintPayloads[0]).toMatchObject({ eslintPlugins });
    expect(backend.handshakes).toEqual([['reversePluginLint']]);
    await service.close();
  });

  test('opts into attachment-aware plugin callbacks without requiring a new peer capability', async () => {
    const backend = new ReverseLintBackend();
    const service = new RSLintService(backend);
    try {
      // The backend deliberately returns only the older reversePluginLint
      // capability. Optional attachment acceleration must not reject it.
      await expect(
        service.lint(
          { files: ['a.ts'] },
          {
            pluginLint: (request, attachments) => ({ request, attachments }),
          },
        ),
      ).resolves.toEqual({
        request: { token: 'a.ts' },
        attachments: undefined,
      });
      expect(backend.handshakes[0]).toEqual(['reversePluginLint']);

      const attachments = [
        'text',
        Buffer.from([0, 255, 128]),
        { lease: 42, offset: 0, length: 3 },
      ];
      backend.attachments = attachments;
      await service.lint(
        { files: ['b.ts'] },
        {
          pluginLint: (_request, received) => {
            expect(received).toBe(attachments);
            return { diagnostics: [] };
          },
        },
      );
      // Attachment context is request-scoped and cannot leak into the next handler.
      backend.attachments = undefined;
      await service.lint(
        { files: ['c.ts'] },
        { pluginLint: () => ({ diagnostics: [] }) },
      );
      expect(backend.handshakes[2]).toEqual(['reversePluginLint']);
    } finally {
      await service.close();
    }
  });

  test('forwards canonical paths parallel to lint files', async () => {
    const backend = new ReverseLintBackend();
    const service = new RSLintService(backend);

    await service.lint(
      {
        files: ['/lexical/a.ts'],
        canonicalFiles: ['/physical/a.ts'],
        fileScanDirectories: [['/work/src']],
      },
      { pluginLint: () => ({ diagnostics: [] }) },
    );
    expect(backend.lintPayloads[0]).toMatchObject({
      files: ['/lexical/a.ts'],
      canonicalFiles: ['/physical/a.ts'],
      fileScanDirectories: [['/work/src']],
    });
    await service.close();
  });

  test('forwards raw patterns without expanding them in JavaScript', async () => {
    const backend = new ReverseLintBackend();
    const service = new RSLintService(backend);
    try {
      await service.lint(
        { patterns: ['src/@(a|b).ts', 'src/[ab].ts'] },
        { pluginLint: () => ({ diagnostics: [] }) },
      );
      expect(backend.lintPayloads[0]).toMatchObject({
        patterns: ['src/@(a|b).ts', 'src/[ab].ts'],
      });
      expect(backend.lintPayloads[0].files).toBeUndefined();
    } finally {
      await service.close();
    }
  });

  test('serializes concurrent lint frames so handlers cannot overwrite each other', async () => {
    const backend = new GatedReverseLintBackend();
    const service = new RSLintService(backend);

    const first = service.lint(
      { files: ['a.ts'] },
      { pluginLint: () => ({ host: 'a' }) },
    );
    await backend.firstLintStarted;
    const second = service.lint(
      { files: ['b.ts'] },
      { pluginLint: () => ({ host: 'b' }) },
    );

    try {
      expect(backend.lintPayloads).toHaveLength(1);
      backend.releaseFirstLint();
      await expect(first).resolves.toEqual({ host: 'a' });
      await expect(second).resolves.toEqual({ host: 'b' });
      expect(backend.lintPayloads).toHaveLength(2);
    } finally {
      backend.releaseFirstLint();
      await service.close();
    }
  });

  test('rejects an incompatible backend protocol before linting', async () => {
    const backend = new ReverseLintBackend();
    backend.sendMessage = async (kind: string, data: any): Promise<any> => {
      if (kind === 'handshake') return { version: '1.0.0', ok: true };
      return ReverseLintBackend.prototype.sendMessage.call(backend, kind, data);
    };
    const service = new RSLintService(backend);
    await expect(service.lint({ files: ['a.ts'] })).rejects.toThrow(
      /protocol mismatch.*6\.0\.0.*1\.0\.0/,
    );
    await service.close();
  });

  test('requires negotiated reverse lint support for community plugins', async () => {
    const backend = new ReverseLintBackend();
    backend.sendMessage = async (kind: string, data: any): Promise<any> => {
      if (kind === 'handshake') {
        return { version: '6.0.0', ok: true, capabilities: [] };
      }
      return ReverseLintBackend.prototype.sendMessage.call(backend, kind, data);
    };
    const service = new RSLintService(backend);
    await expect(
      service.lint(
        { files: ['a.ts'] },
        { pluginLint: () => ({ diagnostics: [] }) },
      ),
    ).rejects.toThrow(/does not support reverse pluginLint/);
    await service.close();
  });

  test('negotiates and dispatches reverse config discovery requests', async () => {
    const backend = new ReverseConfigBackend();
    const service = new RSLintService(backend);

    await expect(
      service.lint(
        { configDiscovery: {} },
        {
          loadConfigs: (request) => ({ loaded: request }),
          activateConfigs: (request) => ({ activated: request }),
        },
      ),
    ).resolves.toEqual({
      loaded: {
        loaded: {
          transactionId: 'tx-service',
          candidates: ['candidate'],
        },
      },
      activated: {
        activated: {
          transactionId: 'tx-service',
          effectiveConfigIds: ['config'],
        },
      },
    });
    expect(backend.handshakeCapabilities).toEqual([
      API_REVERSE_CONFIG_LOAD_CAPABILITY,
    ]);
    expect(backend.lintPayloads).toEqual([]);
    await service.close();
  });

  test('requires negotiated reverse config loading support', async () => {
    const backend = new ReverseLintBackend();
    const service = new RSLintService(backend);
    await expect(
      service.lint(
        { configDiscovery: {} },
        {
          loadConfigs: () => ({ results: [] }),
          activateConfigs: () => ({ eslintPluginEntries: [] }),
        },
      ),
    ).rejects.toThrow(/does not support reverse config loading/);
    await service.close();
  });

  test('requires reverse config handlers as an atomic pair', async () => {
    const service = new RSLintService(new ReverseConfigBackend());
    await expect(
      service.lint(
        { configDiscovery: {} },
        { loadConfigs: () => ({ results: [] }) },
      ),
    ).rejects.toThrow(/loadConfigs and activateConfigs handlers together/);
    await service.close();
  });

  test('bounds graceful shutdown when the peer never acknowledges exit', async () => {
    const backend = new HangingExitBackend();
    const service = new RSLintService(backend);
    const captured = captureServiceCloseTimer(service);
    expect(captured.timers).toHaveLength(1);
    expect(captured.timers[0]?.delay).toBe(1_000);
    // Observe the actual exit request rather than assuming how many promise
    // layers the idle queue needs before dispatching it.
    await backend.exitRequested;
    expect(backend.exitRequests).toBe(1);
    captured.timers[0]?.fire();
    await captured.close;
    expect(captured.timers).toHaveLength(1);
    expect(backend.terminated).toBe(true);
    expect(backend.exitRequests).toBe(1);
    expect(captured.timers[0]?.fired).toBe(true);
    expect(captured.timers[0]?.cleared).toBe(true);
  });

  test('starts the shutdown bound while an active request is hung', async () => {
    const backend = new HangingLintBackend();
    const service = new RSLintService(backend);
    void service.lint({ files: ['hung.ts'] });
    await backend.lintStarted;

    const captured = captureServiceCloseTimer(service);
    expect(captured.timers).toHaveLength(1);
    expect(captured.timers[0]?.delay).toBe(1_000);
    expect(backend.exitRequests).toBe(0);
    captured.timers[0]?.fire();
    await captured.close;
    expect(captured.timers).toHaveLength(1);
    expect(backend.terminated).toBe(true);
    expect(backend.exitRequests).toBe(0);
    expect(captured.timers[0]?.fired).toBe(true);
    expect(captured.timers[0]?.cleared).toBe(true);
  });
});

describe('Rslint API fix projection and Windows root key normalization', () => {
  test('projectFix rejects unmerged multi-edit wire payloads loudly', () => {
    expect(projectFix(undefined)).toBeUndefined();
    expect(projectFix([])).toBeUndefined();
    expect(projectFix([{ startPos: 0, endPos: 3, text: 'bar' }])).toEqual({
      range: [0, 3],
      text: 'bar',
    });
    expect(() =>
      projectFix([
        { startPos: 0, endPos: 1, text: 'a' },
        { startPos: 2, endPos: 3, text: 'b' },
      ]),
    ).toThrow(/protocol error.*at most 1 pre-merged fix/);
  });

  test('normalizeWindowsRootKey folds drive and UNC server roots only on win32', () => {
    expect(normalizeWindowsRootKey('C:\\Repo\\Src\\a.ts', true)).toBe(
      'c:\\Repo\\Src\\a.ts',
    );
    expect(normalizeWindowsRootKey('c:\\Repo\\Src\\a.ts', true)).toBe(
      'c:\\Repo\\Src\\a.ts',
    );
    expect(normalizeWindowsRootKey('\\\\SERVER\\Share\\Repo\\a.ts', true)).toBe(
      '\\\\server\\Share\\Repo\\a.ts',
    );
    expect(normalizeWindowsRootKey('C:\\Repo\\Src\\a.ts', false)).toBe(
      'C:\\Repo\\Src\\a.ts',
    );
  });
});

describe('Compact plugin wire capability negotiation & public queryPluginTypes decoding', () => {
  test('enableCompactPluginWire advertises compact wire capabilities while tolerating legacy reversePluginLint-only peers', async () => {
    const backend = new ReverseLintBackend();
    const service = new RSLintService(backend);
    enableCompactPluginWire(service);
    try {
      await service.lint(
        { files: ['a.ts'] },
        { pluginLint: () => ({ diagnostics: [] }) },
      );
      expect(backend.handshakes).toEqual([
        [
          API_REVERSE_PLUGIN_LINT_CAPABILITY,
          API_COMPACT_PLUGIN_BATCH_CAPABILITY,
          API_BINARY_TYPE_ORIGINS_CAPABILITY,
        ],
      ]);
    } finally {
      await service.close();
    }
  });

  test('public resolveTypeServiceReply and RSLintService.queryPluginTypes return decoded origins/reverse/aliases', async () => {
    // Build a valid RTO1 little-endian binary origin payload:
    // origins=[0, 7, 11], dense reverse=[0,..,7:1,..,11:2], firstTokens={2:9},
    // aliases=[{10, 2, 2, 0, 5}], sequenceMembers={2:[1, 2]}, chainAliases=[{20, 7, 1, 0, 3}]
    const words = [
      0x314f5452, // "RTO1"
      1, // flags: dense reverse
      3, // originsLen
      12, // reverseDenseLen
      1, // firstTokensCount
      1, // aliasesCount
      1, // sequenceMembersGroups
      1, // chainAliasesCount
      // origins
      0,
      7,
      11,
      // dense reverse (indices 0..11)
      0,
      0,
      0,
      0,
      0,
      0,
      0,
      1,
      0,
      0,
      0,
      2,
      // firstTokens: (estreeId=2, firstTokenOf=9)
      2,
      9,
      // aliases: (index=10, sequence=2, count=2, start=0, end=5)
      10,
      2,
      2,
      0,
      5,
      // sequenceMembers: seqId=2, count=2, [1, 2]
      2,
      2,
      1,
      2,
      // chainAliases: (index=20, origin=7, expression=1, start=0, end=3)
      20,
      7,
      1,
      0,
      3,
    ];
    const originsBuf = Buffer.alloc(words.length * 4);
    for (let i = 0; i < words.length; i++) {
      originsBuf.writeUInt32LE(words[i], i * 4);
    }
    const treeBuf = Buffer.from([1, 2, 3, 4]);
    const ipcReply = {
      id: 1,
      kind: 'response',
      data: {
        projection: { treeAttachment: 0, originsAttachment: 1 },
      },
      attachments: [treeBuf, originsBuf],
    };

    // Internal native resolver keeps zero-copy originsBinary.
    const internalResolved = resolveNativeTypeServiceReply(ipcReply);
    expect(internalResolved.projection).toBeDefined();
    expect(
      internalResolved.projection &&
        'originsBinary' in internalResolved.projection,
    ).toBe(true);

    // Public resolver + RSLintService.queryPluginTypes always decode to full
    // required origins, reverse, and aliases (never originsBinary-only).
    const publicResolved = resolveTypeServiceReply(ipcReply);
    expect(publicResolved.projection).toEqual({
      tree: treeBuf,
      origins: [0, 7, 11],
      reverse: { '7': 1, '11': 2 },
      firstTokens: { 2: 9 },
      aliases: [{ index: 10, sequence: 2, count: 2, start: 0, end: 5 }],
      sequenceMembers: { 2: [1, 2] },
      chainAliases: [{ index: 20, origin: 7, expression: 1, start: 0, end: 3 }],
    });
    expect('originsBinary' in (publicResolved.projection ?? {})).toBe(false);

    // Verify through RSLintService.queryPluginTypes during an active pluginLint.
    const backend = new ReverseLintBackend();
    backend.queryPluginTypes = async () => resolveTypeServiceReply(ipcReply);
    const service = new RSLintService(backend);
    try {
      let queriedProjection: unknown;
      await service.lint(
        { files: ['a.ts'] },
        {
          pluginLint: async () => {
            const reply = await service.queryPluginTypes({
              session: 's1',
              generation: 1,
              projection: 'a.ts',
            });
            queriedProjection = reply.projection;
            return { diagnostics: [] };
          },
        },
      );
      expect(queriedProjection).toEqual(publicResolved.projection);
    } finally {
      await service.close();
    }
  });
});

describe('RSLintService close rejects queued requests', () => {
  test('rejects queued lint and getAstInfo calls when close() is requested while an earlier lint is active', async () => {
    const sentKinds: string[] = [];
    class TrackingGatedBackend extends GatedReverseLintBackend {
      override async sendMessage(kind: string, data: any): Promise<any> {
        sentKinds.push(kind);
        if (kind === 'getAstInfo') return { node: null };
        return super.sendMessage(kind, data);
      }
    }

    const backend = new TrackingGatedBackend();
    const service = new RSLintService(backend);

    const firstLint = service.lint(
      { files: ['first.ts'] },
      { pluginLint: () => ({ ok: 'first' }) },
    );
    await backend.firstLintStarted;

    // Queue both a second lint() and a getAstInfo() while firstLint is in flight.
    const queuedLint = service.lint(
      { files: ['second.ts'] },
      { pluginLint: () => ({ ok: 'second' }) },
    );
    const queuedAstInfo = service.getAstInfo({
      fileContent: 'const x = 1;',
      sourceFileName: 'a.ts',
      position: 0,
    });

    // Request close before firstLint finishes; queued requests must reject on
    // dequeue instead of issuing late handshake/lint/getAstInfo requests.
    const closing = service.close();
    backend.releaseFirstLint();

    await expect(firstLint).resolves.toEqual({ ok: 'first' });
    await expect(queuedLint).rejects.toThrow('rslint service is closing');
    await expect(queuedAstInfo).rejects.toThrow('rslint service is closing');
    await closing;

    expect(sentKinds).toEqual(['handshake', 'lint', 'exit']);
    expect(backend.lintPayloads).toHaveLength(1);
  });
});
