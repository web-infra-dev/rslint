import { EventEmitter } from 'node:events';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

import { Worker } from 'node:worker_threads';
import { describe, expect, rs, test } from 'rstack/test';

import {
  createPluginLintHost,
  createPluginLintHostWithRpc,
} from '../../src/eslint-plugin/host.js';
import {
  markOwnedFrameBuffer,
  resolvePluginAttachments,
} from '../../src/eslint-plugin/plugin/attachments.js';
import {
  readAttachmentBytes,
  receiveAttachments,
} from '../../src/ipc/memory-transport.js';
import {
  WorkerPool,
  enqueueLintBatch,
  setWorkerEntryForTests,
  type LintTask,
  type WorkerTask,
} from '../../src/eslint-plugin/worker-pool.js';
import { makeMinimalProgramFrame } from './program-frame.js';
import { cleanupTempDir } from '../cleanup-temp-dir.js';

setWorkerEntryForTests(
  fileURLToPath(
    new URL('../../dist/eslint-plugin/lint-worker.js', import.meta.url),
  ),
);

class FakePipe {
  constructor(
    private readonly name: string,
    private readonly events: string[],
  ) {}

  destroy(): void {
    this.events.push(`${this.name}:destroy`);
  }
}

class FakeWorker extends EventEmitter {
  readonly stdout: FakePipe;
  readonly stderr: FakePipe;
  readonly posted: unknown[] = [];
  readonly postedTransfers: Array<readonly unknown[] | undefined> = [];
  terminateCalls = 0;
  throwOnPost = false;
  onPostMessage?: () => void;

  constructor(readonly events: string[]) {
    super();
    this.stdout = new FakePipe('stdout', events);
    this.stderr = new FakePipe('stderr', events);
  }

  postMessage(message: unknown, transferList?: readonly unknown[]): void {
    this.events.push('postMessage');
    if (this.throwOnPost) throw new Error('postMessage failed');
    this.posted.push(message);
    this.postedTransfers.push(transferList);
    this.onPostMessage?.();
  }

  terminate(): Promise<number> {
    this.terminateCalls++;
    this.events.push('terminate');
    return Promise.resolve(1);
  }
}

interface TestSlot {
  id: number;
  worker: FakeWorker;
  ready: boolean;
  exited: boolean;
  respawning: boolean;
  inflight: Map<number, never>;
  crashCount: number;
  typeSessions: Set<string>;
}

interface TestPoolState {
  opts: { workerCount: number };
  workers: TestSlot[];
  closed: boolean;
}

function makeSlot(worker: FakeWorker, id: number): TestSlot {
  return {
    id,
    worker,
    ready: true,
    exited: false,
    respawning: false,
    inflight: new Map(),
    crashCount: 0,
    typeSessions: new Set(),
  };
}

function makePool(...workers: FakeWorker[]): {
  pool: WorkerPool;
  state: TestPoolState;
  slots: TestSlot[];
} {
  // Empty configs ensure construction itself cannot create a real Worker. The
  // tests then install structurally faithful in-memory slots.
  const pool = new WorkerPool({ configs: [] });
  const state = pool as unknown as TestPoolState;
  const slots = workers.map<TestSlot>(makeSlot);
  for (const slot of slots) {
    slot.worker.on('exit', () => {
      slot.ready = false;
      slot.exited = true;
    });
  }
  state.opts.workerCount = workers.length;
  state.workers = slots;
  return { pool, state, slots };
}

interface CapturedTimer {
  delay: number;
  cleared: boolean;
  fired: boolean;
  fire(): void;
}

function beginShutdownWithCapturedTimers(pool: WorkerPool): {
  shutdown: Promise<void>;
  timers: CapturedTimer[];
  restore(): void;
} {
  const originalSetTimeout = globalThis.setTimeout;
  const originalClearTimeout = globalThis.clearTimeout;
  const timers: CapturedTimer[] = [];

  globalThis.setTimeout = ((
    callback: (...args: unknown[]) => void,
    delay?: number,
    ...args: unknown[]
  ) => {
    const timer: CapturedTimer = {
      delay: delay ?? 0,
      cleared: false,
      fired: false,
      fire() {
        if (timer.cleared || timer.fired) return;
        timer.fired = true;
        callback(...args);
      },
    };
    timers.push(timer);
    return timer as unknown as NodeJS.Timeout;
  }) as typeof setTimeout;
  globalThis.clearTimeout = ((handle: NodeJS.Timeout) => {
    const timer = handle as unknown as CapturedTimer;
    if (timers.includes(timer)) timer.cleared = true;
  }) as typeof clearTimeout;

  try {
    const shutdown = pool.shutdown();
    return {
      shutdown,
      timers,
      restore() {
        globalThis.setTimeout = originalSetTimeout;
        globalThis.clearTimeout = originalClearTimeout;
      },
    };
  } catch (err) {
    globalThis.setTimeout = originalSetTimeout;
    globalThis.clearTimeout = originalClearTimeout;
    throw err;
  }
}

describe('WorkerPool shutdown state machine (no real Worker)', () => {
  test('shutdown racing queued warmup completions cannot publish successful initialization', async () => {
    const pool = new WorkerPool({
      configs: [{ configPath: 'fake', configDirectory: 'fake' }],
      workerCount: 2,
      warmupWorkerCount: 2,
    });
    const state = pool as any;
    const workers: FakeWorker[] = [];
    const ready: Array<() => void> = [];
    state.spawnWorker = (id: number) =>
      new Promise((resolve) => {
        const worker = new FakeWorker([]);
        workers.push(worker);
        ready.push(() => resolve(makeSlot(worker, id)));
      });
    await expect(pool.lintBatch([])).rejects.toThrow(/not initialized/);
    const init = pool.init().then(
      () => 'initialized',
      (error: Error) => error.message,
    );
    await expect(pool.init()).rejects.toThrow(/init called twice/);
    expect(workers).toHaveLength(2);
    // Both ready messages have resolved their spawn promises, but adoption
    // is still queued as microtasks when shutdown begins.
    ready.forEach((resolve) => resolve());
    const shutdown = pool.shutdown();
    expect(pool.shutdown()).toBe(shutdown);
    await shutdown;
    expect(await init).toMatch(/closed/);
    expect(workers.map((worker) => worker.terminateCalls)).toEqual([1, 1]);
    expect(state.workers).toEqual([]);
    expect(state.startingWorkers.size).toBe(0);
    await expect(pool.init()).rejects.toThrow(/closed/);
    await expect(pool.lintBatch([])).rejects.toThrow(/closed/);
  });

  test('worker exit after waiter registration cancels the fallback', async () => {
    const events: string[] = [];
    const worker = new FakeWorker(events);
    const { pool, state } = makePool(worker);
    const capture = beginShutdownWithCapturedTimers(pool);
    try {
      expect(capture.timers).toHaveLength(1);
      expect(capture.timers[0].delay).toBe(5_000);
      expect(worker.posted).toEqual([{ kind: 'shutdown' }]);

      worker.emit('exit', 0);
      expect(capture.timers[0].cleared).toBe(true);
    } finally {
      capture.restore();
    }

    await capture.shutdown;
    expect(worker.terminateCalls).toBe(0);
    expect(state.workers).toEqual([]);
  });

  test('exit while posting shutdown is observed without arming a stale timer', async () => {
    const events: string[] = [];
    const worker = new FakeWorker(events);
    const { pool, state } = makePool(worker);
    worker.onPostMessage = () => worker.emit('exit', 0);

    const capture = beginShutdownWithCapturedTimers(pool);
    capture.restore();
    await capture.shutdown;

    expect(capture.timers).toEqual([]);
    expect(worker.terminateCalls).toBe(0);
    expect(state.workers).toEqual([]);
  });

  test('fallback fires at the configured grace and closes pipes first', async () => {
    const events: string[] = [];
    const worker = new FakeWorker(events);
    const { pool, state } = makePool(worker);
    const capture = beginShutdownWithCapturedTimers(pool);
    try {
      expect(capture.timers).toHaveLength(1);
      expect(capture.timers[0].delay).toBe(5_000);
      capture.timers[0].fire();
    } finally {
      capture.restore();
    }

    await capture.shutdown;
    expect(events).toEqual([
      'postMessage',
      'stdout:destroy',
      'stderr:destroy',
      'terminate',
    ]);
    expect(worker.terminateCalls).toBe(1);
    expect(state.workers).toEqual([]);
  });

  test('postMessage failure still leaves a bounded terminate fallback', async () => {
    const events: string[] = [];
    const worker = new FakeWorker(events);
    worker.throwOnPost = true;
    const { pool, state } = makePool(worker);
    const capture = beginShutdownWithCapturedTimers(pool);
    try {
      expect(capture.timers).toHaveLength(1);
      expect(capture.timers[0].delay).toBe(5_000);
      capture.timers[0].fire();
    } finally {
      capture.restore();
    }

    await capture.shutdown;
    expect(worker.terminateCalls).toBe(1);
    expect(state.workers).toEqual([]);
  });

  test('already-exited slots and repeated shutdown do not arm timers', async () => {
    const events: string[] = [];
    const worker = new FakeWorker(events);
    const { pool, state, slots } = makePool(worker);
    slots[0].exited = true;
    slots[0].ready = false;

    const first = beginShutdownWithCapturedTimers(pool);
    first.restore();
    await first.shutdown;
    expect(first.timers).toEqual([]);
    expect(worker.terminateCalls).toBe(0);
    expect(state.workers).toEqual([]);

    const second = beginShutdownWithCapturedTimers(pool);
    second.restore();
    await second.shutdown;
    expect(second.timers).toEqual([]);
    expect(worker.terminateCalls).toBe(0);
  });

  test('empty pool shutdown arms no timer', async () => {
    const { pool, state } = makePool();
    const capture = beginShutdownWithCapturedTimers(pool);
    capture.restore();
    await capture.shutdown;

    expect(capture.timers).toEqual([]);
    expect(state.workers).toEqual([]);
  });

  test('a pending sibling respawn survives another respawn rejection and services the queue', async () => {
    const firstWorker = new FakeWorker([]);
    const secondWorker = new FakeWorker([]);
    const replacementWorker = new FakeWorker([]);
    const { pool, state, slots } = makePool(firstWorker, secondWorker);
    const internals = pool as any;
    internals.attachOngoingHandlers(slots[0]);
    internals.attachOngoingHandlers(slots[1]);
    slots[0].ready = false;
    slots[1].ready = false;

    const batch = pool.lintBatch([
      {
        filePath: 'queued.ts',
        frame: new Uint8Array([1]),
        rules: {},
        collectFixes: false,
        suggestionsMode: 'off',
      },
    ]);
    let batchSettled = false;
    void batch.then(
      () => {
        batchSettled = true;
      },
      () => {
        batchSettled = true;
      },
    );
    expect(internals.pendingQueue).toHaveLength(1);

    const replacementSlot = makeSlot(replacementWorker, 1);
    internals.attachOngoingHandlers(replacementSlot);
    let releaseSecondRespawn!: () => void;
    const secondRespawnGate = new Promise<void>((resolve) => {
      releaseSecondRespawn = resolve;
    });
    internals.spawnWorker = async (id: number) => {
      if (id === 0) throw new Error('first respawn rejected');
      expect(id).toBe(1);
      await secondRespawnGate;
      return replacementSlot;
    };

    // Start B's pending respawn first, then reject A's. Both transitions run
    // through the real ongoing exit handler; no state is injected manually.
    secondWorker.emit('exit', 42);
    firstWorker.emit('exit', 43);
    const respawns = [...internals.respawns] as Promise<void>[];
    expect(respawns).toHaveLength(2);
    await respawns[1];

    expect(slots[0].respawning).toBe(false);
    expect(slots[1].respawning).toBe(true);
    expect(batchSettled).toBe(false);
    expect(internals.pendingQueue).toHaveLength(1);

    releaseSecondRespawn();
    await Promise.all(respawns);
    expect(state.workers[1]).toBe(replacementSlot);
    expect(replacementWorker.posted).toHaveLength(1);
    expect(internals.pendingQueue).toHaveLength(0);

    const posted = replacementWorker.posted[0] as { taskId: number };
    replacementWorker.emit('message', {
      kind: 'result',
      taskId: posted.taskId,
      result: {
        filePath: 'queued.ts',
        diagnostics: [],
        fixes: [],
        suggestionsCount: 0,
        cancelled: false,
      },
    });
    await expect(batch).resolves.toMatchObject([
      {
        filePath: 'queued.ts',
        cancelled: false,
      },
    ]);
  });

  test('a worker published during init can be replaced before sibling spawn settles', async () => {
    const pool = new WorkerPool({
      configs: [{ configPath: 'fake', configDirectory: 'fake' }],
      workerCount: 2,
      warmupWorkerCount: 2,
    });
    const internals = pool as any;
    const first = new FakeWorker([]);
    const second = new FakeWorker([]);
    const replacement = new FakeWorker([]);
    const firstSlot = makeSlot(first, 0);
    const secondSlot = makeSlot(second, 1);
    const replacementSlot = makeSlot(replacement, 0);
    internals.attachOngoingHandlers(firstSlot);
    internals.attachOngoingHandlers(secondSlot);
    internals.attachOngoingHandlers(replacementSlot);

    let releaseSecond!: () => void;
    const secondGate = new Promise<void>((resolve) => {
      releaseSecond = resolve;
    });
    let markFirstPublished!: () => void;
    const firstPublished = new Promise<void>((resolve) => {
      markFirstPublished = resolve;
    });
    const workers: TestSlot[] = [];
    internals.workers = new Proxy(workers, {
      get(target, property, receiver) {
        if (property === 'push') {
          return (...values: TestSlot[]) => {
            const length = target.push(...values);
            if (values.includes(firstSlot)) markFirstPublished();
            return length;
          };
        }
        return Reflect.get(target, property, receiver);
      },
    });

    let spawnCall = 0;
    let markRespawnStarted!: () => void;
    const respawnStarted = new Promise<void>((resolve) => {
      markRespawnStarted = resolve;
    });
    internals.spawnWorker = async (id: number) => {
      spawnCall++;
      if (spawnCall === 1) return firstSlot;
      if (spawnCall === 2) {
        await secondGate;
        return secondSlot;
      }
      expect(id).toBe(0);
      markRespawnStarted();
      return replacementSlot;
    };

    const init = pool.init();
    await firstPublished;
    expect(workers).toEqual([firstSlot]);
    first.emit('exit', 42);
    await respawnStarted;
    await Promise.all([...internals.respawns]);
    expect(workers[0]).toBe(replacementSlot);

    releaseSecond();
    await init;
    expect(workers).toHaveLength(2);
    expect(workers.every((slot) => slot.ready)).toBe(true);
  });

  test('mixed slots wait for graceful exit and forced exit together', async () => {
    const firstWorker = new FakeWorker([]);
    const secondWorker = new FakeWorker([]);
    const { pool, state } = makePool(firstWorker, secondWorker);
    const capture = beginShutdownWithCapturedTimers(pool);
    try {
      expect(capture.timers.map((timer) => timer.delay)).toEqual([
        5_000, 5_000,
      ]);
      firstWorker.emit('exit', 0);
      capture.timers[1].fire();
    } finally {
      capture.restore();
    }

    await capture.shutdown;
    expect(firstWorker.terminateCalls).toBe(0);
    expect(secondWorker.terminateCalls).toBe(1);
    expect(state.workers).toEqual([]);
  });

  test('retireTypeServices immediately resolves queued tasks for retired sessions while workers are busy', async () => {
    const busyWorker = new FakeWorker([]);
    const { pool, state } = makePool(busyWorker);
    const internals = pool as unknown as {
      attachOngoingHandlers: (slot: unknown) => void;
      pendingQueue: unknown[];
    };
    internals.attachOngoingHandlers(state.workers[0]);

    // First task occupies the single worker; second task stays queued in pendingQueue.
    const batch1 = pool.lintBatch([
      {
        filePath: 'busy.ts',
        frame: new Uint8Array(),
        configKey: '/cfg',
        rules: {},
        collectFixes: false,
        suggestionsMode: 'off',
      },
    ]);
    const batch2 = pool.lintBatch([
      {
        filePath: 'queued.ts',
        frame: new Uint8Array(),
        configKey: '/cfg',
        rules: {},
        collectFixes: false,
        suggestionsMode: 'off',
        typeServices: {
          session: 'retired-session',
          binding: { generation: 1, sourceFileName: 'queued.ts' },
        },
      },
    ]);
    expect(internals.pendingQueue).toHaveLength(1);

    pool.retireTypeServices(['retired-session']);

    // Queued task for the retired session resolves immediately without waiting for busyWorker.
    const retiredResults = await batch2;
    expect(retiredResults).toHaveLength(1);
    expect(retiredResults[0].cancelled).toBe(true);
    expect(retiredResults[0].parseError).toBeUndefined();
    expect(internals.pendingQueue).toHaveLength(0);

    // Finish busyWorker task cleanly.
    const busyMsg = busyWorker.posted[0] as { taskId: number };
    busyWorker.emit('message', {
      kind: 'result',
      taskId: busyMsg.taskId,
      result: {
        filePath: 'busy.ts',
        diagnostics: [],
        fixes: [],
        suggestionsCount: 0,
        cancelled: false,
      },
    });
    const busyResults = await batch1;
    expect(busyResults[0].cancelled).toBe(false);
  });

  test('prewarm scales bounded background workers on an initialized adaptive pool', async () => {
    const pool = new WorkerPool({
      configs: [{ configPath: 'fake', configDirectory: 'fake' }],
    });
    const internals = pool as any;
    internals.opts.workerCount = 4;
    const spawnedIds: number[] = [];
    const resolveSpawns = new Map<number, () => void>();
    internals.spawnWorker = (id: number) => {
      spawnedIds.push(id);
      return new Promise((resolve) => {
        resolveSpawns.set(id, () => {
          const worker = new FakeWorker([]);
          worker.onPostMessage = () => {
            const last = worker.posted.at(-1) as { kind?: string } | undefined;
            if (last?.kind === 'shutdown') worker.emit('exit', 0);
          };
          const slot = makeSlot(worker, id);
          internals.attachOngoingHandlers(slot);
          resolve(slot);
        });
      });
    };

    const initPromise = pool.init();
    expect(spawnedIds).toEqual([0]);
    resolveSpawns.get(0)!();
    await initPromise;
    expect(spawnedIds).toEqual([0]);

    // Small demand (< 24) stays single-worker; >= 96 scales to workerCount (4).
    pool.prewarm(12);
    expect(spawnedIds).toEqual([0]);

    pool.prewarm(160);
    expect(spawnedIds).toEqual([0, 1, 2, 3]);
    // Repeated prewarm while expansion workers are starting is idempotent.
    pool.prewarm(160);
    expect(spawnedIds).toEqual([0, 1, 2, 3]);
    for (const id of [1, 2, 3]) {
      resolveSpawns.get(id)!();
    }
    await new Promise<void>((resolve) => setImmediate(resolve));
    expect(internals.workers).toHaveLength(4);
    await pool.shutdown();
  });

  const makeAutoReplySlot = (
    internals: any,
    id: number,
    shouldCrashTask?: (worker: FakeWorker) => boolean,
  ) => {
    const worker = new FakeWorker([]);
    worker.onPostMessage = () => {
      const last = worker.posted.at(-1) as
        { kind?: string; taskId?: number } | undefined;
      if (!last) return;
      if (last.kind === 'shutdown') {
        worker.emit('exit', 0);
        return;
      }
      if (last.taskId !== undefined) {
        if (shouldCrashTask?.(worker)) {
          return;
        }
        const taskId = last.taskId;
        setImmediate(() => {
          worker.emit('message', {
            kind: 'result',
            taskId,
            result: {
              filePath: 'ok.ts',
              diagnostics: [],
              fixes: [],
              suggestionsCount: 0,
              cancelled: false,
            },
          });
        });
      }
    };
    const slot = makeSlot(worker, id);
    internals.attachOngoingHandlers(slot);
    return slot;
  };

  const makeRecoveryTasks = (count: number, prefix: string) =>
    Array.from({ length: count }, (_, idx) => ({
      filePath: `${prefix}_${idx}.ts`,
      frame: new Uint8Array(),
      configKey: '/cfg',
      rules: {},
      collectFixes: false,
      suggestionsMode: 'off' as const,
    }));

  test('failed prewarm allows subsequent queued batches to recover and expand to 4 workers', async () => {
    const pool = new WorkerPool({
      configs: [{ configPath: 'fake', configDirectory: 'fake' }],
    });
    const internals = pool as any;
    internals.opts.workerCount = 6;

    let failExpansion = false;
    internals.spawnWorker = async (id: number) => {
      if (failExpansion) {
        throw new Error('transient prewarm spawn failure');
      }
      return makeAutoReplySlot(internals, id);
    };

    await pool.init();
    expect(internals.workers).toHaveLength(1);

    failExpansion = true;
    pool.prewarm(192);
    await new Promise<void>((resolve) => setImmediate(resolve));
    expect(internals.growthDisabled).toBe(true);
    expect(internals.workers).toHaveLength(1);

    // Transient failure clears; two 96-file batches recover growth and reach 4 workers.
    failExpansion = false;
    await pool.lintBatch(makeRecoveryTasks(96, 'b1'));
    await pool.lintBatch(makeRecoveryTasks(96, 'b2'));
    expect(internals.growthDisabled).toBe(false);
    expect(internals.workers).toHaveLength(4);
    await pool.shutdown();
  });

  test('mixed prewarm where late worker succeeds after earlier failures still recovers to 4 workers', async () => {
    for (const succeedFirst of [true, false]) {
      const pool = new WorkerPool({
        configs: [{ configPath: 'fake', configDirectory: 'fake' }],
      });
      const internals = pool as any;
      internals.opts.workerCount = 4;

      let prewarmPhase = true;
      const deferredPrewarm = new Map<
        number,
        { resolve: (slot: any) => void; reject: (err: Error) => void }
      >();

      internals.spawnWorker = (id: number) => {
        if (prewarmPhase && id >= 1 && id <= 3) {
          return new Promise((resolve, reject) => {
            deferredPrewarm.set(id, { resolve, reject });
          });
        }
        return Promise.resolve(makeAutoReplySlot(internals, id));
      };

      await pool.init();
      pool.prewarm(192);
      expect([...deferredPrewarm.keys()]).toEqual([1, 2, 3]);

      if (succeedFirst) {
        deferredPrewarm.get(3)!.resolve(makeAutoReplySlot(internals, 3));
        await new Promise<void>((r) => setImmediate(r));
        deferredPrewarm.get(1)!.reject(new Error('prewarm fail 1'));
        deferredPrewarm.get(2)!.reject(new Error('prewarm fail 2'));
      } else {
        deferredPrewarm.get(1)!.reject(new Error('prewarm fail 1'));
        deferredPrewarm.get(2)!.reject(new Error('prewarm fail 2'));
        await new Promise<void>((r) => setImmediate(r));
        deferredPrewarm.get(3)!.resolve(makeAutoReplySlot(internals, 3));
      }
      await new Promise<void>((r) => setImmediate(r));
      prewarmPhase = false;
      expect(internals.workers).toHaveLength(2);

      await pool.lintBatch(makeRecoveryTasks(96, 'b1'));
      expect(internals.workers).toHaveLength(4);
      await pool.lintBatch(makeRecoveryTasks(96, 'b2'));
      expect(internals.growthDisabled).toBe(false);
      await pool.shutdown();
    }
  });

  test('successful slot replacement after failed prewarm clears prewarm failure state', async () => {
    const runSequence = async (withFailedPrewarm: boolean): Promise<number> => {
      const pool = new WorkerPool({
        configs: [{ configPath: 'fake', configDirectory: 'fake' }],
      });
      const internals = pool as any;
      internals.opts.workerCount = 4;

      let phase: 'init' | 'prewarmFail' | 'replaceOk' | 'expandFail' = 'init';
      let ordinaryExpansionAttempts = 0;
      let crashFirstTask = false;

      internals.spawnWorker = async (id: number) => {
        if (phase === 'prewarmFail') {
          throw new Error('prewarm failure');
        }
        if (phase === 'expandFail') {
          ordinaryExpansionAttempts++;
          throw new Error('ordinary expansion failure');
        }
        return makeAutoReplySlot(internals, id, (worker) => {
          if (!crashFirstTask) return false;
          crashFirstTask = false;
          setImmediate(() => worker.emit('exit', 1));
          return true;
        });
      };

      await pool.init();
      if (withFailedPrewarm) {
        phase = 'prewarmFail';
        pool.prewarm(192);
        await new Promise<void>((r) => setImmediate(r));

        phase = 'replaceOk';
        crashFirstTask = true;
        await pool.lintBatch(makeRecoveryTasks(2, 'recover'));
      }

      phase = 'expandFail';
      await pool.lintBatch(makeRecoveryTasks(32, 'w1'));
      await pool.lintBatch(makeRecoveryTasks(32, 'w2'));
      await pool.shutdown();
      return ordinaryExpansionAttempts;
    };

    const withPrewarmAttempts = await runSequence(true);
    const withoutPrewarmAttempts = await runSequence(false);
    expect(withoutPrewarmAttempts).toBe(1);
    expect(withPrewarmAttempts).toBe(withoutPrewarmAttempts);
  });

  test('prewarm spawns expansion workers in parallel while init() is still pending and cleans up on init failure', async () => {
    const pool = new WorkerPool({
      configs: [{ configPath: 'fake', configDirectory: 'fake' }],
    });
    const internals = pool as any;
    internals.opts.workerCount = 4;
    const spawnedIds: number[] = [];
    const createdWorkers = new Map<number, FakeWorker>();
    const resolvers = new Map<
      number,
      { resolve: (slot: TestSlot) => void; reject: (err: Error) => void }
    >();
    internals.spawnWorker = (id: number) => {
      spawnedIds.push(id);
      const worker = new FakeWorker([]);
      worker.onPostMessage = () => {
        const last = worker.posted.at(-1) as { kind?: string } | undefined;
        if (last?.kind === 'shutdown') worker.emit('exit', 0);
      };
      createdWorkers.set(id, worker);
      internals.initializingWorkers.add(worker);
      return new Promise((resolve, reject) => {
        resolvers.set(id, {
          resolve: (slot) => {
            internals.initializingWorkers.delete(worker);
            resolve(slot);
          },
          reject: (err) => {
            internals.initializingWorkers.delete(worker);
            reject(err);
          },
        });
      });
    };

    // Calling prewarm before init() starts is a no-op.
    pool.prewarm(160);
    expect(spawnedIds).toEqual([]);

    const initPromise = pool.init();
    expect(spawnedIds).toEqual([0]);

    // Small demand (< 24) does not spawn extra workers during init().
    pool.prewarm(12);
    expect(spawnedIds).toEqual([0]);

    // High demand during init() spawns expansion workers 1..3 in parallel with worker 0.
    pool.prewarm(160);
    expect(spawnedIds).toEqual([0, 1, 2, 3]);
    // Repeated prewarm while all 4 workers are starting is idempotent.
    pool.prewarm(160);
    expect(spawnedIds).toEqual([0, 1, 2, 3]);

    // Resolve worker 1 BEFORE worker 0, then resolve worker 0; init() resolves
    // immediately without waiting for workers 2..3, which join in parallel.
    for (const id of [1, 0]) {
      const slot = makeSlot(createdWorkers.get(id)!, id);
      internals.attachOngoingHandlers(slot);
      resolvers.get(id)!.resolve(slot);
    }
    await initPromise;
    expect(internals.workers).toHaveLength(2);
    for (const id of [2, 3]) {
      const slot = makeSlot(createdWorkers.get(id)!, id);
      internals.attachOngoingHandlers(slot);
      resolvers.get(id)!.resolve(slot);
    }
    await new Promise<void>((r) => setImmediate(r));
    expect(internals.workers).toHaveLength(4);
    await pool.shutdown();

    // Failure path: if worker 0 fails after prewarm spawned workers 1..3 in parallel,
    // init() terminates all parallel prewarm workers cleanly and rejects with worker 0's error.
    const failingPool = new WorkerPool({
      configs: [{ configPath: 'fake', configDirectory: 'fake' }],
    });
    const failInternals = failingPool as any;
    failInternals.opts.workerCount = 4;
    const failWorkers: FakeWorker[] = [];
    const failResolvers = new Map<
      number,
      { resolve: (slot: TestSlot) => void; reject: (err: Error) => void }
    >();
    failInternals.spawnWorker = (id: number) => {
      const worker = new FakeWorker([]);
      failWorkers.push(worker);
      failInternals.initializingWorkers.add(worker);
      return new Promise((resolve, reject) => {
        const settleReject = (err: Error) => {
          failInternals.initializingWorkers.delete(worker);
          reject(err);
        };
        const origTerminate = worker.terminate.bind(worker);
        worker.terminate = async () => {
          const code = await origTerminate();
          settleReject(new Error('terminated'));
          return code;
        };
        failResolvers.set(id, {
          resolve: (slot) => {
            failInternals.initializingWorkers.delete(worker);
            resolve(slot);
          },
          reject: settleReject,
        });
      });
    };

    const failedInit = failingPool.init();
    failingPool.prewarm(160);
    expect(failWorkers).toHaveLength(4);

    // Reject worker 0 while workers 1..3 are still initializing; close(true)
    // must actively terminate all parallel prewarm workers.
    failResolvers.get(0)!.reject(new Error('broken plugin import'));
    await expect(failedInit).rejects.toThrow('broken plugin import');
    expect(failWorkers.slice(1).every((w) => w.terminateCalls === 1)).toBe(
      true,
    );
    expect(failInternals.workers).toEqual([]);
  });

  test('createPluginLintHostWithRpc registers prewarm callback synchronously before init completes', async () => {
    const prewarmCalls: number[] = [];
    let releaseInit!: () => void;
    const initGate = new Promise<void>((resolve) => {
      releaseInit = resolve;
    });
    let initStarted = false;
    const prewarmSpy = rs
      .spyOn(WorkerPool.prototype, 'prewarm')
      .mockImplementation((expectedFiles: number) => {
        prewarmCalls.push(expectedFiles);
      });
    const initSpy = rs
      .spyOn(WorkerPool.prototype, 'init')
      .mockImplementation(async () => {
        initStarted = true;
        await initGate;
      });
    try {
      let earlyPrewarm: ((expectedFiles: number) => void) | undefined;
      const hostPromise = createPluginLintHostWithRpc(
        [{ configPath: 'fake', configDirectory: 'fake' }],
        undefined,
        false,
        undefined,
        (prewarm) => {
          expect(initStarted).toBe(true);
          earlyPrewarm = prewarm;
        },
      );
      expect(earlyPrewarm).toBeTypeOf('function');
      earlyPrewarm!(192);
      expect(prewarmCalls).toEqual([192]);
      releaseInit();
      const host = await hostPromise;
      await host.shutdown();
    } finally {
      initSpy.mockRestore();
      prewarmSpy.mockRestore();
    }
  });

  test('pendingQueue O(1) deque preserves FIFO order, compacts after shifts, and handles front/back mid-queue removals', async () => {
    const worker = new FakeWorker([]);
    const { pool, slots } = makePool(worker);
    const internals = pool as any;
    internals.attachOngoingHandlers(slots[0]);

    const dispatchedIds: number[] = [];
    const tasks = Array.from({ length: 150 }, (_, i) => ({
      filePath: `f${i}.ts`,
      frame: new Uint8Array(),
      configKey: '/cfg',
      rules: {},
      collectFixes: false,
      suggestionsMode: 'off' as const,
    }));
    const batch = pool.lintBatch(tasks, (id) => dispatchedIds.push(id));
    expect(internals.pendingQueue).toHaveLength(149);

    // Cancel a task near the front (front-half shift) and near the back (back-half shift).
    expect(pool.cancelTask(dispatchedIds[3])).toBe(true);
    expect(pool.cancelTask(dispatchedIds[140])).toBe(true);
    expect(internals.pendingQueue).toHaveLength(147);

    // Drain every remaining task in order and verify FIFO + compaction when empty.
    const seenFiles: string[] = [];
    while (slots[0].inflight.size > 0) {
      const last = worker.posted.at(-1) as {
        taskId: number;
        request: LintTask;
      };
      seenFiles.push(last.request.filePath);
      worker.emit('message', {
        kind: 'result',
        taskId: last.taskId,
        result: {
          filePath: last.request.filePath,
          diagnostics: [],
          fixes: [],
          suggestionsCount: 0,
          cancelled: false,
        },
      });
    }
    const results = await batch;
    expect(internals.pendingQueue).toHaveLength(0);
    expect(seenFiles).toHaveLength(148);
    expect(seenFiles[0]).toBe('f0.ts');
    expect(seenFiles[2]).toBe('f2.ts');
    expect(seenFiles[3]).toBe('f4.ts'); // f3 was cancelled
    expect(seenFiles.at(-1)).toBe('f149.ts');
    expect(results[3].cancelled).toBe(true);
    expect(results[140].cancelled).toBe(true);
    expect(results.filter((r) => !r.cancelled)).toHaveLength(148);
    await pool.shutdown();
  });

  test('single shared periodic timeout sweep tracks multiple tasks with one interval, stops on idle, and enforces short timeouts', async () => {
    const worker = new FakeWorker([]);
    const { pool, slots } = makePool(worker);
    const internals = pool as any;
    internals.opts.taskTimeoutMs = 40;
    internals.opts.retryCap = 0;
    internals.attachOngoingHandlers(slots[0]);

    const setIntervalSpy = rs.spyOn(globalThis, 'setInterval');
    const clearIntervalSpy = rs.spyOn(globalThis, 'clearInterval');
    const setTimeoutSpy = rs.spyOn(globalThis, 'setTimeout');
    try {
      const tasks = Array.from({ length: 5 }, (_, i) => ({
        filePath: `fast${i}.ts`,
        frame: new Uint8Array(),
        configKey: '/cfg',
        rules: {},
        collectFixes: false,
        suggestionsMode: 'off' as const,
      }));
      const batch = pool.lintBatch(tasks);
      // Exactly ONE shared sweep interval for all 5 tasks and ZERO per-task setTimeout calls.
      expect(setIntervalSpy).toHaveBeenCalledTimes(1);
      expect(setTimeoutSpy).not.toHaveBeenCalled();

      for (let i = 0; i < 5; i++) {
        const msg = worker.posted[i] as { taskId: number; request: LintTask };
        worker.emit('message', {
          kind: 'result',
          taskId: msg.taskId,
          result: {
            filePath: msg.request.filePath,
            diagnostics: [],
            fixes: [],
            suggestionsCount: 0,
            cancelled: false,
          },
        });
      }
      await batch;
      // Sweep timer stops immediately when inflight drops to 0.
      expect(clearIntervalSpy).toHaveBeenCalledTimes(1);
      expect(internals.timeoutSweepTimer).toBeUndefined();
      expect(internals.inflightCount).toBe(0);

      // Short timeout (40ms) fires accurately on a hung task without per-task setTimeout.
      const hungBatch = pool.lintBatch([
        {
          filePath: 'hung.ts',
          frame: new Uint8Array(),
          configKey: '/cfg',
          rules: {},
          collectFixes: false,
          suggestionsMode: 'off',
        },
      ]);
      expect(setIntervalSpy).toHaveBeenCalledTimes(2);
      const [hungResult] = await hungBatch;
      expect(hungResult.parseError).toBe('task_timeout');
      expect(worker.terminateCalls).toBe(1);
      expect(internals.timeoutSweepTimer).toBeUndefined();
      expect(internals.inflightCount).toBe(0);
    } finally {
      setIntervalSpy.mockRestore();
      clearIntervalSpy.mockRestore();
      setTimeoutSpy.mockRestore();
      await pool.shutdown();
    }
  });
});

describe('Worker rule contexts', () => {
  test('public queue sees task replacements and reads only at dispatch', async () => {
    const worker = new FakeWorker([]);
    const { pool, slots, state } = makePool(worker);
    const handlers = state as TestPoolState & {
      attachOngoingHandlers(slot: TestSlot): void;
    };
    handlers.attachOngoingHandlers(slots[0]);
    worker.onPostMessage = () => {
      const msg = worker.posted.at(-1) as WorkerTask | { kind: 'shutdown' };
      if (msg.kind === 'shutdown') {
        worker.emit('exit', 0);
        return;
      }
      setImmediate(() =>
        worker.emit('message', {
          kind: 'result',
          taskId: msg.taskId,
          result: {
            filePath: msg.request.filePath,
            diagnostics: [],
            fixes: [],
            suggestionsCount: 0,
            cancelled: false,
          },
        }),
      );
    };
    const base: LintTask = {
      filePath: 'first.js',
      frame: makeMinimalProgramFrame(Buffer.alloc(0), 0),
      rules: {},
      collectFixes: false,
      suggestionsMode: 'off',
    };
    const tasks = [base, { ...base, filePath: 'original.js' }];
    let reads = 0;
    const replaced = {
      ...base,
      filePath: 'replacement.js',
      get settings() {
        reads++;
        return {};
      },
    };
    try {
      // A transparent wrapper must preserve the public receiver contract.
      const wrapped = new Proxy(pool, {});
      const results = await wrapped.lintBatch(tasks, () => {
        tasks[1] = replaced;
      });
      expect(results.map((r) => r.filePath)).toEqual([
        'first.js',
        'replacement.js',
      ]);
      // A fake port does no structured cloning. The pool must forward the
      // original object without inspecting it for cache eligibility.
      expect(reads).toBe(0);
      expect((worker.posted[1] as WorkerTask).request).toBe(replaced);
    } finally {
      await pool.shutdown();
    }
  });

  function probeProject() {
    const dir = fs.mkdtempSync(
      path.join(os.tmpdir(), 'rslint-worker-context-'),
    );
    const configPath = path.join(dir, 'rslint.config.mjs');
    fs.writeFileSync(
      configPath,
      `
      const mutate = {
        create(ctx) {
          ctx.settings.ref.items[0] = 'written';
          if (ctx.settings.task) ctx.settings.task.cwd = 'changed';
          return {};
        }
      };
      const probe = {
        create(ctx) {
          if (ctx.settings.crash) process.exit(1);
          const option = ctx.options[0];
          const value = option.items.join();
          option.items.sort();
          return { Program(node) {
            const globals = ctx.sourceCode.getScope(node).set;
            ctx.report({node,message:[value,ctx.settings.label ?? ctx.cwd,globals.has('One')].join('|')});
            if (ctx.settings.failNextCwd) {
              const cwd = process.cwd;
              process.cwd = () => {
                process.cwd = cwd;
                throw new Error('simulated cwd failure');
              };
            }
          }};
        }
      };
      const plugin = {meta:{name:'plug',version:'1.0.0'},rules:{probe,mutate}};
      export default [{plugins:{plug:plugin},rules:{'plug/probe':'error'}}];
    `,
    );
    const config = [{ configDirectory: dir, configPath }];
    const frame = makeMinimalProgramFrame(Buffer.alloc(0), 0);
    const request = (key: string, size = 1) => ({
      ruleContextId: key,
      cwd: dir,
      collectFixes: false,
      rules: { 'plug/probe': { options: [{ items: [key, 'a'] }] } },
      files: Array.from({ length: size }, (_, i) => ({
        path: path.join(dir, i + '.js'),
        frameAttachment: 0,
        configKey: dir,
        settings: { label: String(i) },
        languageOptions: {
          sourceType: 'script',
          globals: { One: i === 0 ? 'readonly' : 'off' },
        },
      })),
    });
    return { dir, config, frame, request };
  }

  test('IPC windows isolate file options and retain only the active rule plan', async () => {
    const { dir, config, frame, request } = probeProject();
    const host = await createPluginLintHostWithRpc(config, undefined, true);
    const sent = rs.spyOn(Worker.prototype, 'postMessage');
    try {
      for (const count of [32, 1]) {
        const out = await host.lint(request('z', count), undefined, [frame]);
        expect(out.results.map((f) => f.diagnostics[0])).toEqual(
          Array.from({ length: count }, (_, i) =>
            expect.objectContaining({ message: `z,a|${i}|${i === 0}` }),
          ),
        );
      }
      const messages = sent.mock.calls
        .map(([message]) => message)
        .filter((m) => m.kind === 'task');
      expect(messages).toHaveLength(33);
      expect(messages[0].registerContext.rules['plug/probe']).toBeDefined();
      expect(
        messages
          .slice(1)
          .every(
            (m) =>
              m.contextId === messages[0].contextId &&
              !m.registerContext &&
              !m.request.rules,
          ),
      ).toBe(true);
      // An older Go binary sends no identity. It must not reuse this plan.
      const legacy = { ...request('legacy'), ruleContextId: undefined };
      const plain = await host.lint(legacy, undefined, [frame]);
      expect(plain.results[0].diagnostics[0]).toMatchObject({
        message: 'legacy,a|0|true',
      });
      const aborted = AbortSignal.abort();
      const stopped = await host.lint(request('other'), aborted, [frame]);
      expect(stopped.results[0].cancelled).toBe(true);
      // A rejected send cannot change either side of the current plan.
      const broken = request('broken');
      Object.assign(broken.files[0].settings, { bad: Symbol() });
      const failed = await host.lint(broken, undefined, [frame]);
      expect(failed.results[0].parseError).toContain('postMessage_failed');
      sent.mockClear();
      const keys = ['z', 'b', 'b', 'z'];
      const switched = await Promise.all(
        keys.map((key) => host.lint(request(key), undefined, [frame])),
      );
      expect(
        switched.map((out) => out.results[0].diagnostics[0].message),
      ).toEqual(keys.map((key) => key + ',a|0|true'));
      expect(
        sent.mock.calls
          .filter(([msg]) => msg.kind === 'task')
          .map(
            ([msg]) =>
              msg.registerContext?.rules['plug/probe'].options[0].items[0],
          ),
      ).toEqual([undefined, 'b', undefined, 'z']);
    } finally {
      sent.mockRestore();
      await host.shutdown();
      await cleanupTempDir(dir);
    }
  });

  test('compact tasks retry the current plan after preparation fails', async () => {
    const { dir, config, frame, request } = probeProject();
    const host = await createPluginLintHostWithRpc(config, undefined, true);
    try {
      const arm = request('z');
      Object.assign(arm.files[0].settings, { failNextCwd: true });
      await host.lint(arm, undefined, [frame]);
      const retry = () =>
        host.lint({ ...request('retry'), cwd: undefined }, undefined, [frame]);
      expect((await retry()).results[0].parseError).toContain(
        'simulated cwd failure',
      );
      expect((await retry()).results[0].diagnostics[0]).toMatchObject({
        message: 'retry,a|0|true',
      });
      const bad = request('broken');
      bad.files[0].configKey = '/undeclared';
      for (let i = 0; i < 2; i++) {
        const result = await host.lint(bad, undefined, [frame]);
        expect(result.results[0].parseError).toContain('not declared');
      }
    } finally {
      await host.shutdown();
      await cleanupTempDir(dir);
    }
  });

  test('a replacement worker receives the rules again for the same IPC key', async () => {
    const { dir, config, frame, request } = probeProject();
    const host = await createPluginLintHostWithRpc(config, undefined, true);
    try {
      const run = () => host.lint(request('z'), undefined, [frame]);
      const expected = { message: 'z,a|0|true' };
      expect((await run()).results[0].diagnostics[0]).toMatchObject(expected);
      const crash = request('z');
      Object.assign(crash.files[0].settings, { crash: true });
      const failed = await host.lint(crash, undefined, [frame]);
      expect(failed.results[0].parseError).toContain('worker_crashed');
      expect((await run()).results[0].diagnostics[0]).toMatchObject(expected);
    } finally {
      await host.shutdown();
      await cleanupTempDir(dir);
    }
  });

  test('a public task keeps its own cwd when settings refer back to the task', async () => {
    const { dir, config, frame, request } = probeProject();
    const pool = new WorkerPool({ configs: config, workerCount: 1 });
    try {
      await pool.init();
      const { rules } = request('z');
      const ref = rules['plug/probe'].options[0];
      const task: LintTask = {
        filePath: path.join(dir, 'a.js'),
        configKey: dir,
        cwd: dir,
        rules: { 'plug/mutate': { options: [] }, ...rules },
        frame,
        collectFixes: false,
        suggestionsMode: 'off',
      };
      task.settings = { task, ref };
      const [result] = await pool.lintBatch([task]);
      // Top-level fields are copied for the run. Nested references still alias.
      expect(result.diagnostics[0]?.message).toBe(`written,a|${dir}|false`);
      expect(task.cwd).toBe(dir);
      expect(ref.items).toEqual(['z', 'a']);
    } finally {
      await pool.shutdown();
      await cleanupTempDir(dir);
    }
  });

  test('public hosts preserve whole-task cloning even with caller-supplied keys', async () => {
    const { dir, config, frame, request } = probeProject();
    const publicHost = await createPluginLintHost(config, undefined, true);
    try {
      expect(publicHost).toHaveProperty('prewarm', expect.any(Function));
      expect(publicHost).not.toHaveProperty('lintIpc');
      const req = request('z');
      let reads = 0;
      const option = req.rules['plug/probe'].options[0];
      const settings = {
        get label() {
          reads++;
          option.items[0] = 'updated';
          return 'public';
        },
      };
      req.files[0].settings = settings;
      const out = await publicHost.lint(req, undefined, [frame]);
      expect(out.results[0].diagnostics[0]).toMatchObject({
        message: 'updated,a|public|true',
      });
      expect(reads).toBe(1);
      expect(option.items).toEqual(['updated', 'a']);
      const next = await publicHost.lint(request('z'), undefined, [frame]);
      expect(next.results[0].diagnostics[0]).toMatchObject({
        message: 'z,a|0|true',
      });
      // Whole-task cloning preserves references shared between settings
      // and the next rule's options. The caller's graph stays unchanged.
      for (const shared of [true, false]) {
        const input = request('z');
        const ref = input.rules['plug/probe'].options[0];
        const aliased = {
          ...input,
          rules: { 'plug/mutate': { options: [] }, ...input.rules },
          files: [
            {
              ...input.files[0],
              settings: {
                label: 'alias',
                ref: shared ? ref : structuredClone(ref),
              },
            },
          ],
        };
        const result = await publicHost.lint(aliased, undefined, [frame]);
        expect(result.results[0].diagnostics[0]).toMatchObject({
          message: (shared ? 'written' : 'z') + ',a|alias|true',
        });
        expect(ref.items).toEqual(['z', 'a']);
      }
      const invalid = {
        ...req,
        files: [{ ...req.files[0], settings: { bad: Symbol() } }],
      };
      expect(
        (await publicHost.lint(invalid, undefined, [frame])).results[0]
          .parseError,
      ).toBeTruthy();
      expect(
        (await publicHost.lint(request('again'), undefined, [frame])).results[0]
          .parseError,
      ).toBeUndefined();
    } finally {
      await publicHost.shutdown();
      await cleanupTempDir(dir);
    }
  });

  test('native IPC interns languageOptionsTable and settingsTable per worker across batches without freezing globals', async () => {
    const dir = fs.mkdtempSync(
      path.join(os.tmpdir(), 'rslint-worker-env-intern-'),
    );
    const configPath = path.join(dir, 'rslint.config.mjs');
    fs.writeFileSync(
      configPath,
      `
      const check = {
        create(ctx) {
          if (ctx.settings.crash) process.exit(1);
          const frozenGlobals = Object.isFrozen(ctx.languageOptions.globals);
          // Mutating top-level languageOptions and nested settings must stay file-local.
          ctx.languageOptions.sourceType = 'commonjs';
          const ver = ctx.settings.react.version;
          ctx.settings.react.version = 'mutated';
          return {
            Program(node) {
              const scope = ctx.sourceCode.getScope(node);
              ctx.report({
                node,
                message: [ver, frozenGlobals, scope.set.has('SharedGlobal'), scope.set.has('ExtraGlobal')].join('|'),
              });
            },
          };
        },
      };
      export default [{ plugins: { env: { rules: { check } } } }];
    `,
    );
    const config = [{ configDirectory: dir, configPath }];
    const frame = makeMinimalProgramFrame(Buffer.alloc(0), 0);
    const host = await createPluginLintHostWithRpc(config, undefined, true);
    const sent = rs.spyOn(Worker.prototype, 'postMessage');
    try {
      const makeBatch = (count: number) => ({
        ruleContextId: 'ctx-env',
        cwd: dir,
        collectFixes: false,
        rules: { 'env/check': { options: [] } },
        languageOptionsTable: [
          {
            ecmaVersion: 2024,
            sourceType: 'module',
            globals: { SharedGlobal: 'readonly', ExtraGlobal: 'writable' },
          },
        ],
        languageOptionsIds: ['lang-id-1'],
        settingsTable: [{ react: { version: '19.0' } }],
        settingsIds: ['settings-id-1'],
        files: Array.from({ length: count }, (_, i) => ({
          path: path.join(dir, `f${i}.js`),
          frameAttachment: 0,
          configKey: dir,
          languageOptionsIndex: 0,
          settingsIndex: 0,
        })),
      });

      const first = await host.lint(makeBatch(4), undefined, [frame]);
      const second = await host.lint(makeBatch(2), undefined, [frame]);
      for (const res of [...first.results, ...second.results]) {
        expect(res.parseError).toBeUndefined();
        expect(res.diagnostics[0]).toMatchObject({
          message: '19.0|false|true|true',
        });
      }

      const taskMessages = sent.mock.calls
        .map(([m]) => m as Record<string, unknown>)
        .filter((m) => m.kind === 'task');
      expect(taskMessages).toHaveLength(6);
      // Only the very first task registers languageOptions and settings; all 5
      // subsequent tasks (including across batch 2!) send integer IDs only.
      expect(taskMessages[0].languageOptionsId).toBe(0);
      expect(taskMessages[0].registerLanguageOptions).toBeDefined();
      expect(taskMessages[0].settingsId).toBe(0);
      expect(taskMessages[0].registerSettings).toBeDefined();
      for (const msg of taskMessages.slice(1)) {
        expect(msg.languageOptionsId).toBe(0);
        expect(msg.registerLanguageOptions).toBeUndefined();
        expect(msg.settingsId).toBe(0);
        expect(msg.registerSettings).toBeUndefined();
        const req = msg.request as Record<string, unknown>;
        expect(req.languageOptions).toBeUndefined();
        expect(req.settings).toBeUndefined();
      }

      // After a worker crash, the replacement worker receives fresh registrations.
      const crashReq = {
        ruleContextId: 'ctx-env',
        cwd: dir,
        collectFixes: false,
        rules: { 'env/check': { options: [] } },
        files: [
          {
            path: path.join(dir, 'crash.js'),
            frameAttachment: 0,
            configKey: dir,
            settings: { crash: true },
          },
        ],
      };
      const crashed = await host.lint(crashReq, undefined, [frame]);
      expect(crashed.results[0].parseError).toContain('worker_crashed');

      sent.mockClear();
      const recovered = await host.lint(makeBatch(2), undefined, [frame]);
      for (const res of recovered.results) {
        expect(res.diagnostics[0]).toMatchObject({
          message: '19.0|false|true|true',
        });
      }
      const afterCrash = sent.mock.calls
        .map(([m]) => m as Record<string, unknown>)
        .filter((m) => m.kind === 'task');
      expect(afterCrash[0].registerLanguageOptions).toBeDefined();
      expect(afterCrash[1].registerLanguageOptions).toBeUndefined();
    } finally {
      sent.mockRestore();
      await host.shutdown();
      await cleanupTempDir(dir);
    }
  });

  test('postMessage transfers only owned standalone ArrayBuffers and skips shared, pooled, sliced, resizable, and caller-reused frames', async () => {
    const worker = new FakeWorker([]);
    const { pool, slots } = makePool(worker);
    (
      pool as unknown as { attachOngoingHandlers(slot: TestSlot): void }
    ).attachOngoingHandlers(slots[0]);
    worker.onPostMessage = () => {
      const msg = worker.posted.at(-1) as WorkerTask;
      if (msg.kind === 'task') {
        queueMicrotask(() => {
          worker.emit('message', {
            kind: 'result',
            taskId: msg.taskId,
            result: {
              filePath: msg.request.filePath,
              diagnostics: [],
              fixes: [],
              suggestionsCount: 0,
              cancelled: false,
            },
          });
        });
      }
    };

    const makeTask = (
      filePath: string,
      frame: LintTask['frame'],
    ): LintTask => ({
      filePath,
      frame,
      rules: {},
      collectFixes: false,
      suggestionsMode: 'off',
      configKey: '',
    });

    // 1. Owned standalone exact-slice Uint8Array -> transferred once (both paths).
    const ownedPublic = new Uint8Array(4096);
    markOwnedFrameBuffer(ownedPublic);
    const ownedCompact = new Uint8Array(4096);
    markOwnedFrameBuffer(ownedCompact);

    // 2. Standalone base64 inline Buffer (>= Buffer.poolSize) from resolvePluginAttachments -> transferred.
    const standaloneSrc = ' '.repeat(Buffer.poolSize);
    const standaloneInlineRaw = makeMinimalProgramFrame(
      Buffer.from(standaloneSrc, 'utf8'),
      standaloneSrc.length,
    );
    const resolvedStandalone = resolvePluginAttachments({
      collectFixes: false,
      files: [
        {
          path: 'standalone-inline.ts',
          frame: Buffer.from(standaloneInlineRaw).toString('base64'),
        },
      ],
    });
    const standaloneInlineBuf = resolvedStandalone.files[0].frame as Uint8Array;
    expect(standaloneInlineBuf.byteOffset).toBe(0);
    expect(standaloneInlineBuf.byteLength).toBe(
      standaloneInlineBuf.buffer.byteLength,
    );

    // 3. Small base64 inline Buffer uses Node's pooled Buffer slab -> NOT transferred.
    const smallInlineRaw = makeMinimalProgramFrame(
      Buffer.from('1;', 'utf8'),
      2,
    );
    const resolvedSmall = resolvePluginAttachments({
      collectFixes: false,
      files: [
        {
          path: 'small-inline.ts',
          frame: Buffer.from(smallInlineRaw).toString('base64'),
        },
      ],
    });

    // 4. Caller-owned exact Uint8Array (not marked owned) -> NOT transferred.
    const callerOwned = new Uint8Array(4096);

    // 5. SharedArrayBuffer view (even if markOwnedFrameBuffer is called) -> NOT transferred.
    const sabView = new Uint8Array(new SharedArrayBuffer(4096));
    markOwnedFrameBuffer(sabView);

    // 6. Subarray slice (non-zero byteOffset or shorter byteLength) -> NOT transferred.
    const backing = new Uint8Array(8192);
    const offsetSlice = backing.subarray(16, 4112);
    const prefixSlice = backing.subarray(0, 4096);
    markOwnedFrameBuffer(offsetSlice);
    markOwnedFrameBuffer(prefixSlice);

    // 7. Resizable ArrayBuffer -> NOT transferred.
    const resizableView = new Uint8Array(
      new ArrayBuffer(4096, { maxByteLength: 8192 }),
    );
    markOwnedFrameBuffer(resizableView);

    // 8. Empty Uint8Array and SharedBytes -> NOT transferred.
    const emptyView = new Uint8Array(0);
    markOwnedFrameBuffer(emptyView);
    const shmCap = { lease: 1, offset: 0, length: 4096 };

    await pool.lintBatch([
      makeTask('owned-public.ts', ownedPublic),
      makeTask('owned-public-second-use.ts', ownedPublic),
      makeTask('standalone-inline.ts', standaloneInlineBuf),
      makeTask('small-inline.ts', resolvedSmall.files[0].frame),
      makeTask('caller-owned.ts', callerOwned),
      makeTask('sab.ts', sabView),
      makeTask('offset-slice.ts', offsetSlice),
      makeTask('prefix-slice.ts', prefixSlice),
      makeTask('resizable.ts', resizableView),
      makeTask('empty.ts', emptyView),
      makeTask('shm.ts', shmCap),
    ]);

    await enqueueLintBatch(
      pool,
      [
        makeTask('owned-compact.ts', ownedCompact),
        makeTask('caller-compact.ts', callerOwned),
      ],
      'ctx-transfer',
    );

    expect(worker.postedTransfers).toEqual([
      [ownedPublic.buffer],
      undefined, // second use of same owned view must not transfer again
      [standaloneInlineBuf.buffer],
      undefined, // pooled small Buffer slab
      undefined, // caller-owned unmarked buffer
      undefined, // SharedArrayBuffer
      undefined, // non-zero byteOffset slice
      undefined, // partial byteLength slice
      undefined, // resizable ArrayBuffer
      undefined, // empty Uint8Array
      undefined, // SharedBytes
      [ownedCompact.buffer], // compact path owned buffer
      undefined, // compact path caller-owned buffer
    ]);

    // Public task with getter on `frame` must not trigger the getter before postMessage.
    let frameGetterCalls = 0;
    const getterTask: LintTask = {
      filePath: 'getter.ts',
      get frame() {
        frameGetterCalls++;
        return callerOwned;
      },
      rules: {},
      collectFixes: false,
      suggestionsMode: 'off',
      configKey: '',
    };
    await pool.lintBatch([getterTask]);
    // FakeWorker does not structuredClone, so 0 calls proves WorkerPool didn't invoke getter.
    expect(frameGetterCalls).toBe(0);
  });

  test('createPluginLintHost transfers standalone base64 inline frames zero-copy to real workers', async () => {
    const { dir, config } = probeProject();
    const host = await createPluginLintHost(config, undefined, true);
    const sent = rs.spyOn(Worker.prototype, 'postMessage');
    try {
      const standaloneSrc = ' '.repeat(Buffer.poolSize);
      const standaloneFrame = makeMinimalProgramFrame(
        Buffer.from(standaloneSrc, 'utf8'),
        standaloneSrc.length,
      );
      const out = await host.lint({
        cwd: dir,
        collectFixes: false,
        rules: { 'plug/probe': { options: [{ items: ['inline', 'ok'] }] } },
        files: [
          {
            path: path.join(dir, 'standalone.js'),
            frame: Buffer.from(standaloneFrame).toString('base64'),
            configKey: dir,
            settings: { label: 'transfer' },
            languageOptions: {
              sourceType: 'script',
              globals: { One: 'readonly' },
            },
          },
        ],
      });
      expect(out.results[0].parseError).toBeUndefined();
      expect(out.results[0].diagnostics[0]).toMatchObject({
        message: 'inline,ok|transfer|true',
      });
      const taskCall = sent.mock.calls.find(
        ([msg]) => (msg as { kind?: string })?.kind === 'task',
      );
      expect(taskCall).toBeDefined();
      const transferList = taskCall?.[1] as unknown[] | undefined;
      expect(Array.isArray(transferList)).toBe(true);
      expect(transferList).toHaveLength(1);
      expect(transferList?.[0]).toBeInstanceOf(ArrayBuffer);
    } finally {
      sent.mockRestore();
      await host.shutdown();
      await cleanupTempDir(dir);
    }
  });

  test('createPluginLintHostWithRpc transfers unique non-SHM IPC { bytes } attachments zero-copy and skips multi-referenced ones', async () => {
    const { dir, config } = probeProject();
    const host = await createPluginLintHostWithRpc(config, undefined, true);
    const sent = rs.spyOn(Worker.prototype, 'postMessage');
    try {
      const standaloneSrc = ' '.repeat(Buffer.poolSize);
      const standaloneFrame = makeMinimalProgramFrame(
        Buffer.from(standaloneSrc, 'utf8'),
        standaloneSrc.length,
      );
      const b64 = Buffer.from(standaloneFrame).toString('base64');

      // 1. Single unique IPC `{ bytes }` attachment -> transferred zero-copy.
      const receivedUnique = receiveAttachments([{ bytes: b64 }], undefined);
      const outUnique = await host.lint(
        {
          ruleContextId: 'ipc-bytes-unique',
          cwd: dir,
          collectFixes: false,
          rules: { 'plug/probe': { options: [{ items: ['ipc', 'ok'] }] } },
          files: [
            {
              path: path.join(dir, 'u0.js'),
              frameAttachment: 0,
              configKey: dir,
              settings: { label: 'u0' },
              languageOptions: {
                sourceType: 'script',
                globals: { One: 'readonly' },
              },
            },
          ],
        },
        undefined,
        receivedUnique.values,
      );
      expect(outUnique.results[0].parseError).toBeUndefined();
      expect(outUnique.results[0].diagnostics[0]).toMatchObject({
        message: 'ipc,ok|u0|true',
      });
      const uniqueCall = sent.mock.calls.find(
        ([m]) => (m as { kind?: string })?.kind === 'task',
      );
      const uniqueTransfer = uniqueCall?.[1] as unknown[] | undefined;
      expect(Array.isArray(uniqueTransfer)).toBe(true);
      expect(uniqueTransfer).toHaveLength(1);
      expect(uniqueTransfer?.[0]).toBeInstanceOf(ArrayBuffer);

      // 2. Multi-referenced IPC `{ bytes }` attachment -> NOT transferred; both files succeed.
      sent.mockClear();
      const receivedShared = receiveAttachments([{ bytes: b64 }], undefined);
      const outShared = await host.lint(
        {
          ruleContextId: 'ipc-bytes-shared',
          cwd: dir,
          collectFixes: false,
          rules: { 'plug/probe': { options: [{ items: ['ipc', 'ok'] }] } },
          files: [
            {
              path: path.join(dir, 's0.js'),
              frameAttachment: 0,
              configKey: dir,
              settings: { label: 's0' },
              languageOptions: {
                sourceType: 'script',
                globals: { One: 'readonly' },
              },
            },
            {
              path: path.join(dir, 's1.js'),
              frameAttachment: 0,
              configKey: dir,
              settings: { label: 's1' },
              languageOptions: {
                sourceType: 'script',
                globals: { One: 'readonly' },
              },
            },
          ],
        },
        undefined,
        receivedShared.values,
      );
      expect(outShared.results.map((r) => r.diagnostics[0]?.message)).toEqual([
        'ipc,ok|s0|true',
        'ipc,ok|s1|true',
      ]);
      for (const [, transferList] of sent.mock.calls) {
        expect(transferList).toBeUndefined();
      }
    } finally {
      sent.mockRestore();
      await host.shutdown();
      await cleanupTempDir(dir);
    }
  });

  test('public createPluginLintHost never detaches IPC { bytes } attachments held or reused by callers', async () => {
    const { dir, config } = probeProject();
    const publicHost = await createPluginLintHost(config, undefined, true);
    const sent = rs.spyOn(Worker.prototype, 'postMessage');
    try {
      const standaloneSrc = ' '.repeat(Buffer.poolSize);
      const standaloneFrame = makeMinimalProgramFrame(
        Buffer.from(standaloneSrc, 'utf8'),
        standaloneSrc.length,
      );
      const b64 = Buffer.from(standaloneFrame).toString('base64');

      const received = receiveAttachments([{ bytes: b64 }], undefined);
      const saved = readAttachmentBytes(received.values![0]);
      const req = {
        cwd: dir,
        collectFixes: false,
        rules: { 'plug/probe': { options: [{ items: ['pub', 'ok'] }] } },
        files: [
          {
            path: path.join(dir, 'reuse.js'),
            frameAttachment: 0,
            configKey: dir,
            settings: { label: 'reuse' },
            languageOptions: {
              sourceType: 'script',
              globals: { One: 'readonly' },
            },
          },
        ],
      };

      const first = await publicHost.lint(req, undefined, received.values);
      expect(first.results[0].parseError).toBeUndefined();
      expect(first.results[0].diagnostics[0]).toMatchObject({
        message: 'pub,ok|reuse|true',
      });
      // Saved Buffer from readAttachmentBytes must remain intact (not detached).
      expect(saved.byteLength).toBe(standaloneFrame.byteLength);
      expect(saved.equals(standaloneFrame)).toBe(true);

      // Reusing the same attachments array in a second publicHost.lint() call must succeed.
      const second = await publicHost.lint(req, undefined, received.values);
      expect(second.results[0].parseError).toBeUndefined();
      expect(second.results[0].diagnostics[0]).toMatchObject({
        message: 'pub,ok|reuse|true',
      });
      expect(saved.byteLength).toBe(standaloneFrame.byteLength);

      for (const [, transferList] of sent.mock.calls) {
        expect(transferList).toBeUndefined();
      }
    } finally {
      sent.mockRestore();
      await publicHost.shutdown();
      await cleanupTempDir(dir);
    }
  });

  test('late config-loaded and result messages enforce expired deadlines before the next sweep tick', async () => {
    const cfgA = {
      configPath: '/cfg-a/rslint.config.ts',
      configDirectory: '/cfg-a',
    };
    const cfgB = {
      configPath: '/cfg-b/rslint.config.ts',
      configDirectory: '/cfg-b',
    };

    // 1. Late `config-loaded` arriving after the import deadline elapsed must
    //    trigger `task_timeout` instead of resetting into a fresh task deadline.
    {
      const pool = new WorkerPool({
        configs: [cfgA, cfgB],
        workerCount: 1,
        warmupWorkerCount: 1,
        workerInitTimeoutMs: 5_000,
        taskTimeoutMs: 5_000,
        retryCap: 0,
      });
      const worker = new FakeWorker([]);
      const slot = {
        ...makeSlot(worker, 0),
        lazyConfigs: true,
        loadedConfigKeys: new Set<string>(),
      };
      const internals = pool as any;
      internals.workers = [slot];
      internals.attachOngoingHandlers(slot);

      const batch = pool.lintBatch([
        {
          filePath: 'lazy-import.ts',
          frame: new Uint8Array(),
          configKey: cfgA.configDirectory,
          rules: {},
          collectFixes: false,
          suggestionsMode: 'off',
        },
      ]);
      expect(slot.inflight.size).toBe(1);
      const [taskId, pending] = [
        ...(slot.inflight as Map<number, any>).entries(),
      ][0];
      expect(pending.awaitingConfigLoad).toBe(true);
      expect(pending.timeoutPhase).toBe('init');

      // Backdate the deadline before the periodic sweep fires.
      pending.deadline = performance.now() - 1;
      worker.emit('message', {
        kind: 'config-loaded',
        taskId,
        configKey: cfgA.configDirectory,
      });

      const results = await batch;
      expect(results).toHaveLength(1);
      expect(results[0]).toMatchObject({
        filePath: 'lazy-import.ts',
        parseError: 'task_timeout',
        cancelled: false,
      });
      expect(slot.inflight.size).toBe(0);
      expect(slot.ready).toBe(false);
      expect(worker.terminateCalls).toBe(1);
      expect(slot.loadedConfigKeys.has(cfgA.configDirectory)).toBe(false);

      worker.emit('exit', 1);
      await pool.shutdown();
    }

    // 2. Late `result` arriving after the task deadline elapsed must trigger
    //    `task_timeout` instead of resolving as a late success.
    {
      const pool = new WorkerPool({
        configs: [cfgA],
        workerCount: 1,
        warmupWorkerCount: 1,
        taskTimeoutMs: 5_000,
        retryCap: 0,
      });
      const worker = new FakeWorker([]);
      const slot = {
        ...makeSlot(worker, 0),
        lazyConfigs: false,
        loadedConfigKeys: new Set([cfgA.configDirectory]),
      };
      const internals = pool as any;
      internals.workers = [slot];
      internals.attachOngoingHandlers(slot);

      const batch = pool.lintBatch([
        {
          filePath: 'late-result.ts',
          frame: new Uint8Array(),
          configKey: cfgA.configDirectory,
          rules: {},
          collectFixes: false,
          suggestionsMode: 'off',
        },
      ]);
      expect(slot.inflight.size).toBe(1);
      const [taskId, pending] = [
        ...(slot.inflight as Map<number, any>).entries(),
      ][0];
      expect(pending.timeoutPhase).toBe('task');

      // Backdate the deadline before the periodic sweep fires.
      pending.deadline = performance.now() - 1;
      worker.emit('message', {
        kind: 'result',
        taskId,
        result: {
          filePath: 'late-result.ts',
          diagnostics: [],
          fixes: [],
          suggestionsCount: 0,
          cancelled: false,
        },
      });

      const results = await batch;
      expect(results).toHaveLength(1);
      expect(results[0]).toMatchObject({
        filePath: 'late-result.ts',
        parseError: 'task_timeout',
        cancelled: false,
      });
      expect(slot.inflight.size).toBe(0);
      expect(slot.ready).toBe(false);
      expect(worker.terminateCalls).toBe(1);

      worker.emit('exit', 1);
      await pool.shutdown();
    }
  });

  test('accessor-backed filePath on queued tasks is read once during postMessage and throwing getters never crash the host', async () => {
    class CloningFakeWorker extends FakeWorker {
      override postMessage(
        message: unknown,
        transferList?: readonly unknown[],
      ): void {
        this.events.push('postMessage');
        if (this.throwOnPost) throw new Error('postMessage failed');
        // Mirror worker_threads.Worker.postMessage structured cloning so
        // getter invocations and throws match real runtime behavior.
        const cloned = structuredClone(message);
        this.posted.push(cloned);
        this.postedTransfers.push(transferList);
        this.onPostMessage?.();
      }
    }

    const baseTask = {
      frame: new Uint8Array(),
      configKey: '/cfg',
      rules: {},
      collectFixes: false,
      suggestionsMode: 'off' as const,
    };

    // 1. Stateful getters on queued tasks execute exactly once (during
    //    structured clone) and deliver their first-read value to the worker.
    {
      const worker = new CloningFakeWorker([]);
      const { pool, state } = makePool(worker);
      const internals = pool as any;
      internals.attachOngoingHandlers(state.workers[0]);

      let statefulReads = 0;
      const secondTask: LintTask = {
        ...baseTask,
        get filePath(): string {
          statefulReads++;
          return statefulReads === 1 ? 'first-read.js' : 'second-read.js';
        },
      };
      let oneShotReads = 0;
      const thirdTask: LintTask = {
        ...baseTask,
        get filePath(): string {
          oneShotReads++;
          if (oneShotReads === 1) return 'third-only-read.js';
          throw new Error('unexpected second read');
        },
      };

      const batch = pool.lintBatch([
        { ...baseTask, filePath: 'first.js' },
        secondTask,
        thirdTask,
      ]);

      // Complete task 1 -> kicks queued secondTask inside worker 'message' handler.
      // Accessor-backed `filePath` is materialized once at enqueue time and
      // frozen onto a shallow clone so postMessage never invokes the getter again.
      const msg1 = worker.posted[0] as {
        taskId: number;
        request: { filePath: string };
      };
      expect(msg1.request.filePath).toBe('first.js');
      expect(statefulReads).toBe(1);
      expect(oneShotReads).toBe(1);

      worker.emit('message', {
        kind: 'result',
        taskId: msg1.taskId,
        result: {
          filePath: msg1.request.filePath,
          diagnostics: [],
          fixes: [],
          suggestionsCount: 0,
          cancelled: false,
        },
      });

      const msg2 = worker.posted[1] as {
        taskId: number;
        request: { filePath: string };
      };
      expect(statefulReads).toBe(1);
      expect(msg2.request.filePath).toBe('first-read.js');
      worker.emit('message', {
        kind: 'result',
        taskId: msg2.taskId,
        result: {
          filePath: msg2.request.filePath,
          diagnostics: [],
          fixes: [],
          suggestionsCount: 0,
          cancelled: false,
        },
      });

      const msg3 = worker.posted[2] as {
        taskId: number;
        request: { filePath: string };
      };
      expect(oneShotReads).toBe(1);
      expect(msg3.request.filePath).toBe('third-only-read.js');
      worker.emit('message', {
        kind: 'result',
        taskId: msg3.taskId,
        result: {
          filePath: msg3.request.filePath,
          diagnostics: [],
          fixes: [],
          suggestionsCount: 0,
          cancelled: false,
        },
      });

      const results = await batch;
      expect(results.map((r) => r.filePath)).toEqual([
        'first.js',
        'first-read.js',
        'third-only-read.js',
      ]);
      expect(results.every((r) => r.parseError === undefined)).toBe(true);
      expect(statefulReads).toBe(1);
      expect(oneShotReads).toBe(1);

      worker.emit('exit', 0);
      await pool.shutdown();
    }

    // 2. Throwing getters on queued tasks during postMessage AND during
    //    timeout/error settlement never throw out of the message listener.
    {
      const worker = new CloningFakeWorker([]);
      const { pool, state } = makePool(worker);
      const internals = pool as any;
      internals.opts.retryCap = 0;
      internals.attachOngoingHandlers(state.workers[0]);

      const throwingOnPost: LintTask = {
        ...baseTask,
        get filePath(): string {
          throw new Error('getter boom');
        },
      };

      const batch = pool.lintBatch([
        { ...baseTask, filePath: 'first.js' },
        throwingOnPost,
      ]);

      const msg1 = worker.posted[0] as { taskId: number };
      expect(() => {
        worker.emit('message', {
          kind: 'result',
          taskId: msg1.taskId,
          result: {
            filePath: 'first.js',
            diagnostics: [],
            fixes: [],
            suggestionsCount: 0,
            cancelled: false,
          },
        });
      }).not.toThrow();

      const results = await batch;
      expect(results[0].filePath).toBe('first.js');
      expect(results[0].parseError).toBeUndefined();
      expect(results[1]).toMatchObject({
        filePath: '',
        cancelled: false,
        parseError: 'postMessage_failed: getter boom',
      });

      worker.emit('exit', 1);
      await pool.shutdown();
    }

    // 3. A getter that succeeds on read 1 (during postMessage) and throws on
    //    read 2 settles cleanly on timeout without leaking an uncaught error.
    {
      const worker = new CloningFakeWorker([]);
      const { pool, state } = makePool(worker);
      const internals = pool as any;
      internals.opts.retryCap = 0;
      internals.attachOngoingHandlers(state.workers[0]);

      let reads = 0;
      const throwOnSecondRead: LintTask = {
        ...baseTask,
        get filePath(): string {
          reads++;
          if (reads === 1) return 'timed-out.js';
          throw new Error('second read boom');
        },
      };

      const batch = pool.lintBatch([throwOnSecondRead]);
      expect(reads).toBe(1);
      const pending = [
        ...(state.workers[0].inflight as Map<number, any>).values(),
      ][0];
      pending.deadline = performance.now() - 1;
      expect(() => {
        internals.sweepTimeouts();
      }).not.toThrow();

      const results = await batch;
      expect(results[0]).toMatchObject({
        filePath: 'timed-out.js',
        parseError: 'task_timeout',
        cancelled: false,
      });
      expect(reads).toBe(1);

      worker.emit('exit', 1);
      await pool.shutdown();
    }

    // 4. End-to-end against a real 1-worker WorkerPool: a queued task whose
    //    `filePath` getter succeeds on read 1 and throws on read 2 succeeds on
    //    its single structured-clone read, and a queued task whose getter
    //    throws on read 1 settles cleanly without crashing the host.
    {
      const { dir, config } = probeProject();
      const pool = new WorkerPool({
        configs: config,
        workerCount: 1,
        warmupWorkerCount: 1,
      });
      await pool.init();
      try {
        const frameBytes = makeMinimalProgramFrame(
          Buffer.from('1;', 'utf8'),
          2,
        );
        let secondReads = 0;
        const secondPath = path.join(dir, 'second.js');
        const second: LintTask = {
          frame: frameBytes,
          configKey: dir,
          cwd: dir,
          rules: {},
          collectFixes: false,
          suggestionsMode: 'off',
          get filePath(): string {
            secondReads++;
            if (secondReads === 1) return secondPath;
            throw new Error('boom on second read');
          },
        };
        const thirdThrowing: LintTask = {
          frame: frameBytes,
          configKey: dir,
          cwd: dir,
          rules: {},
          collectFixes: false,
          suggestionsMode: 'off',
          get filePath(): string {
            throw new Error('boom on first read');
          },
        };

        const results = await pool.lintBatch([
          {
            filePath: path.join(dir, 'first.js'),
            frame: frameBytes,
            configKey: dir,
            cwd: dir,
            rules: {},
            collectFixes: false,
            suggestionsMode: 'off',
          },
          second,
          thirdThrowing,
        ]);

        expect(secondReads).toBe(1);
        expect(results[0].filePath).toBe(path.join(dir, 'first.js'));
        expect(results[0].parseError).toBeUndefined();
        expect(results[1].filePath).toBe(secondPath);
        expect(results[1].parseError).toBeUndefined();
        expect(results[2]).toMatchObject({
          filePath: '',
          cancelled: false,
          parseError: 'postMessage_failed: boom on first read',
        });
      } finally {
        await pool.shutdown();
        await cleanupTempDir(dir);
      }
    }
  });

  test('parallel prewarm keeps eager worker ahead of faster lazy expansion workers and prefers workers with config already loaded', async () => {
    const cfgA = {
      configPath: '/repo/a/rslint.config.ts',
      configDirectory: '/repo/a',
    };
    const cfgB = {
      configPath: '/repo/b/rslint.config.ts',
      configDirectory: '/repo/b',
    };
    const pool = new WorkerPool({ configs: [cfgA, cfgB] });
    const internals = pool as any;
    internals.opts.workerCount = 3;

    const slotsById = new Map<number, any>();
    const workersById = new Map<number, FakeWorker>();
    const resolveSpawns = new Map<number, () => void>();

    internals.spawnWorker = (id: number, lazyConfigs = false) =>
      new Promise((resolve) => {
        resolveSpawns.set(id, () => {
          const worker = new FakeWorker([]);
          worker.onPostMessage = () => {
            const last = worker.posted.at(-1) as { kind?: string } | undefined;
            if (last?.kind === 'shutdown') worker.emit('exit', 0);
          };
          const slot = {
            ...makeSlot(worker, id),
            lazyConfigs,
            loadedConfigKeys: lazyConfigs
              ? new Set<string>()
              : new Set([cfgA.configDirectory, cfgB.configDirectory]),
          };
          slotsById.set(id, slot);
          workersById.set(id, worker);
          internals.attachOngoingHandlers(slot);
          resolve(slot);
        });
      });

    // Start eager worker 0, then trigger parallel prewarm for lazy expansion
    // workers 1 and 2 while worker 0 is still importing configs.
    const initPromise = pool.init();
    pool.prewarm(160);
    expect([...resolveSpawns.keys()]).toEqual([0, 1, 2]);

    // Lazy expansion workers 1 and 2 finish fingerprint verification BEFORE
    // eager worker 0 finishes importing configs A & B.
    resolveSpawns.get(2)!();
    resolveSpawns.get(1)!();
    await new Promise<void>((resolve) => setImmediate(resolve));
    expect(internals.workers.map((s: { id: number }) => s.id)).toEqual([1, 2]);

    // Now eager worker 0 finishes and must be placed ahead of lazy workers.
    resolveSpawns.get(0)!();
    await initPromise;
    expect(internals.workers.map((s: { id: number }) => s.id)).toEqual([
      0, 1, 2,
    ]);

    const w0 = workersById.get(0)!;
    const w1 = workersById.get(1)!;
    const w2 = workersById.get(2)!;
    const slot0 = slotsById.get(0)!;
    const slot2 = slotsById.get(2)!;

    // 1. First cfgA task dispatches to eager worker 0 (already loaded cfgA),
    //    NOT to either lazy expansion worker (zero duplicate config-A import).
    const firstBatch = pool.lintBatch([
      {
        filePath: '/repo/a/one.ts',
        frame: new Uint8Array(),
        configKey: cfgA.configDirectory,
        rules: {},
        collectFixes: false,
        suggestionsMode: 'off',
      },
    ]);
    expect(w0.posted).toHaveLength(1);
    expect(w1.posted).toHaveLength(0);
    expect(w2.posted).toHaveLength(0);
    const pending0 = [...(slot0.inflight as Map<number, any>).values()][0];
    expect(pending0.awaitingConfigLoad).toBe(false);

    // 2. While eager worker 0 is busy, mark lazy worker 2 (slot index 2) as
    //    already having cfgB loaded while lazy worker 1 (slot index 1) does
    //    not. The next cfgB task must prefer worker 2 over worker 1.
    slot2.loadedConfigKeys.add(cfgB.configDirectory);
    const secondBatch = pool.lintBatch([
      {
        filePath: '/repo/b/one.ts',
        frame: new Uint8Array(),
        configKey: cfgB.configDirectory,
        rules: {},
        collectFixes: false,
        suggestionsMode: 'off',
      },
    ]);
    expect(w1.posted).toHaveLength(0);
    expect(w2.posted).toHaveLength(1);
    const pending2 = [...(slot2.inflight as Map<number, any>).values()][0];
    expect(pending2.awaitingConfigLoad).toBe(false);

    // Complete both in-flight tasks and shut down cleanly.
    const msg0 = w0.posted[0] as { taskId: number };
    w0.emit('message', {
      kind: 'result',
      taskId: msg0.taskId,
      result: {
        filePath: '/repo/a/one.ts',
        diagnostics: [],
        fixes: [],
        suggestionsCount: 0,
        cancelled: false,
      },
    });
    const msg2 = w2.posted[0] as { taskId: number };
    w2.emit('message', {
      kind: 'result',
      taskId: msg2.taskId,
      result: {
        filePath: '/repo/b/one.ts',
        diagnostics: [],
        fixes: [],
        suggestionsCount: 0,
        cancelled: false,
      },
    });

    const [res1, res2] = await Promise.all([firstBatch, secondBatch]);
    expect(res1[0].filePath).toBe('/repo/a/one.ts');
    expect(res2[0].filePath).toBe('/repo/b/one.ts');
    await pool.shutdown();
  });

  test('accessor-backed typeServices and typeServices.session preserve bridge queries and retireTypeServices with single getter reads', async () => {
    const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'rslint-ts-accessor-'));
    const configPath = path.join(dir, 'rslint.config.mjs');
    fs.writeFileSync(
      configPath,
      `
      const queryDir = {
        create(ctx) {
          return {
            Program(node) {
              const currentDir = ctx.sourceCode.parserServices.program.getCurrentDirectory();
              ctx.report({ node, message: currentDir });
            },
          };
        },
      };
      export default [{
        plugins: { tp: { rules: { 'query-dir': queryDir } } },
        rules: { 'tp/query-dir': 'error' },
      }];
      `,
      'utf8',
    );
    const pool = new WorkerPool({
      configs: [{ configDirectory: dir, configPath }],
      workerCount: 1,
      warmupWorkerCount: 1,
    });
    await pool.init();
    try {
      const frameBytes = makeMinimalProgramFrame(Buffer.from('1;', 'utf8'), 2);
      const seenSessions: string[] = [];
      const makeDescriptor = (filePath: string) => ({
        generation: 1,
        currentDirectory: '/virtual-repo',
        compilerOptions: {},
        sources: [
          {
            fileName: filePath,
            path: filePath,
            packages: [],
            external: false,
            defaultLibrary: false,
            isDeclarationFile: false,
          },
        ],
        packageNames: [],
      });

      // 1. Both `typeServices: { get session() }` and `get typeServices()`
      //    evaluate each getter once and pass HostTypeBridge session validation.
      const fileA = path.join(dir, 'a.ts');
      const fileB = path.join(dir, 'b.ts');
      let sessionReads = 0;
      let tsReads = 0;
      let nestedSessionReads = 0;

      const taskA: LintTask = {
        filePath: fileA,
        frame: frameBytes,
        configKey: dir,
        cwd: dir,
        rules: { 'tp/query-dir': { options: [] } },
        collectFixes: false,
        suggestionsMode: 'off',
        typeServices: {
          get session(): string {
            sessionReads++;
            if (sessionReads === 1) return 's-getter';
            throw new Error('session getter read twice');
          },
          binding: { generation: 1, sourceFileName: fileA },
        },
      };
      const taskB: LintTask = {
        filePath: fileB,
        frame: frameBytes,
        configKey: dir,
        cwd: dir,
        rules: { 'tp/query-dir': { options: [] } },
        collectFixes: false,
        suggestionsMode: 'off',
        get typeServices() {
          tsReads++;
          if (tsReads > 1) throw new Error('typeServices getter read twice');
          return {
            get session(): string {
              nestedSessionReads++;
              if (nestedSessionReads === 1) return 's-nested';
              throw new Error('nested session getter read twice');
            },
            binding: { generation: 1, sourceFileName: fileB },
          };
        },
      };

      const results = await pool.lintBatch(
        [taskA, taskB],
        undefined,
        async (req) => {
          seenSessions.push(req.session);
          const fileName = req.session === 's-getter' ? fileA : fileB;
          return { descriptor: makeDescriptor(fileName) };
        },
      );

      expect(sessionReads).toBe(1);
      expect(tsReads).toBe(1);
      expect(nestedSessionReads).toBe(1);
      expect(seenSessions).toEqual(['s-getter', 's-nested']);
      expect(results[0].parseError).toBeUndefined();
      expect(results[0].ruleErrors).toBeUndefined();
      expect(results[0].diagnostics.map((d) => d.message)).toEqual([
        '/virtual-repo',
      ]);
      expect(results[1].parseError).toBeUndefined();
      expect(results[1].ruleErrors).toBeUndefined();
      expect(results[1].diagnostics.map((d) => d.message)).toEqual([
        '/virtual-repo',
      ]);

      // 2. `retireTypeServices` cancels queued tasks whose `typeServices` or
      //    `typeServices.session` is accessor-backed without running them.
      const busyFile = path.join(dir, 'busy.ts');
      const queuedFile1 = path.join(dir, 'queued1.ts');
      const queuedFile2 = path.join(dir, 'queued2.ts');
      let releaseBusy!: () => void;
      const busyGate = new Promise<void>((resolve) => {
        releaseBusy = resolve;
      });
      let markBusyEntered!: () => void;
      const busyEntered = new Promise<void>((resolve) => {
        markBusyEntered = resolve;
      });

      let retireSessionReads = 0;
      let retireTsReads = 0;
      const retireTransportSessions: string[] = [];

      const batch2 = pool.lintBatch(
        [
          {
            filePath: busyFile,
            frame: frameBytes,
            configKey: dir,
            cwd: dir,
            rules: { 'tp/query-dir': { options: [] } },
            collectFixes: false,
            suggestionsMode: 'off',
            typeServices: {
              session: 's-busy',
              binding: { generation: 1, sourceFileName: busyFile },
            },
          },
          {
            filePath: queuedFile1,
            frame: frameBytes,
            configKey: dir,
            cwd: dir,
            rules: { 'tp/query-dir': { options: [] } },
            collectFixes: false,
            suggestionsMode: 'off',
            typeServices: {
              get session(): string {
                retireSessionReads++;
                if (retireSessionReads === 1) return 's-retire';
                throw new Error('retire session getter read twice');
              },
              binding: { generation: 1, sourceFileName: queuedFile1 },
            },
          },
          {
            filePath: queuedFile2,
            frame: frameBytes,
            configKey: dir,
            cwd: dir,
            rules: { 'tp/query-dir': { options: [] } },
            collectFixes: false,
            suggestionsMode: 'off',
            get typeServices() {
              retireTsReads++;
              if (retireTsReads > 1) {
                throw new Error('retire typeServices getter read twice');
              }
              return {
                session: 's-retire',
                binding: { generation: 1, sourceFileName: queuedFile2 },
              };
            },
          },
        ],
        undefined,
        async (req) => {
          retireTransportSessions.push(req.session);
          if (req.session === 's-busy') {
            markBusyEntered();
            await busyGate;
          }
          return { descriptor: makeDescriptor(busyFile) };
        },
      );

      await busyEntered;
      pool.retireTypeServices(['s-retire']);
      releaseBusy();

      const results2 = await batch2;
      expect(retireSessionReads).toBe(1);
      expect(retireTsReads).toBe(1);
      expect(retireTransportSessions).toEqual(['s-busy']);
      expect(results2[0].cancelled).toBe(false);
      expect(results2[0].diagnostics.map((d) => d.message)).toEqual([
        '/virtual-repo',
      ]);
      expect(results2[1]).toMatchObject({
        filePath: queuedFile1,
        cancelled: true,
        diagnostics: [],
      });
      expect(results2[1].parseError).toBeUndefined();
      expect(results2[2]).toMatchObject({
        filePath: queuedFile2,
        cancelled: true,
        diagnostics: [],
      });
      expect(results2[2].parseError).toBeUndefined();
    } finally {
      await pool.shutdown();
      await cleanupTempDir(dir);
    }
  });

  test('accessor-backed configKey selects lazy config-load timeout budget and reads getter once', async () => {
    const root = fs.mkdtempSync(
      path.join(os.tmpdir(), 'rslint-config-key-accessor-'),
    );
    const dirA = path.join(root, 'pkgA');
    const dirB = path.join(root, 'pkgB');
    fs.mkdirSync(dirA);
    fs.mkdirSync(dirB);
    const cfgA = path.join(dirA, 'rslint.config.mjs');
    const cfgB = path.join(dirB, 'rslint.config.mjs');

    fs.writeFileSync(
      cfgA,
      `export default [{
        plugins: {
          pa: {
            rules: {
              gate: {
                create(ctx) {
                  return {
                    Program(node) {
                      const dir = ctx.sourceCode.parserServices.program.getCurrentDirectory();
                      ctx.report({ node, message: 'from-A:' + dir });
                    },
                  };
                },
              },
              fast: {
                create(ctx) {
                  return {
                    Program(node) {
                      ctx.report({ node, message: 'fast-A' });
                    },
                  };
                },
              },
            },
          },
        },
      }];
      `,
      'utf8',
    );
    // Slow lazy import: 500ms > taskTimeoutMs (250ms), < workerInitTimeoutMs (5000ms).
    fs.writeFileSync(
      cfgB,
      `await new Promise((r) => setTimeout(r, 500));
      export default [{
        plugins: {
          pb: {
            rules: {
              flag: {
                create(ctx) {
                  return {
                    Program(node) {
                      ctx.report({ node, message: 'from-B' });
                    },
                  };
                },
              },
            },
          },
        },
      }];
      `,
      'utf8',
    );

    const pool = new WorkerPool({
      configs: [
        { configPath: cfgA, configDirectory: dirA },
        { configPath: cfgB, configDirectory: dirB },
      ],
      workerCount: 2,
      warmupWorkerCount: 1,
      workerInitTimeoutMs: 5_000,
      taskTimeoutMs: 250,
      retryCap: 0,
    });
    await pool.init();
    try {
      const frameBytes = makeMinimalProgramFrame(Buffer.from('1;', 'utf8'), 2);
      const fileA = path.join(dirA, 'a.ts');
      const fileB = path.join(dirB, 'b.ts');
      const descriptorA = {
        generation: 1,
        currentDirectory: dirA,
        compilerOptions: {},
        sources: [
          {
            fileName: fileA,
            path: fileA,
            packages: [],
            external: false,
            defaultLibrary: false,
            isDeclarationFile: false,
          },
        ],
        packageNames: [],
      };

      // Step 1: Spawn lazy expansion worker #1 with cfgA only (so #1 has NOT loaded cfgB).
      let releaseWarmup!: () => void;
      const warmupGate = new Promise<void>((resolve) => {
        releaseWarmup = resolve;
      });
      let markWarmupEntered!: () => void;
      const warmupEntered = new Promise<void>((resolve) => {
        markWarmupEntered = resolve;
      });
      const warmupBatch = pool.lintBatch(
        [
          {
            filePath: fileA,
            frame: frameBytes,
            configKey: dirA,
            cwd: dirA,
            rules: { 'pa/gate': { options: [] } },
            collectFixes: false,
            suggestionsMode: 'off',
            typeServices: {
              session: 's-warm',
              binding: { generation: 1, sourceFileName: fileA },
            },
          },
          {
            filePath: path.join(dirA, 'a2.ts'),
            frame: frameBytes,
            configKey: dirA,
            cwd: dirA,
            rules: { 'pa/fast': { options: [] } },
            collectFixes: false,
            suggestionsMode: 'off',
          },
        ],
        undefined,
        async () => {
          markWarmupEntered();
          await warmupGate;
          return { descriptor: descriptorA };
        },
      );
      await warmupEntered;
      // Release warmup worker #0 immediately; worker #1 was already triggered
      // because 2 tasks arrived with only 1 worker.
      releaseWarmup();
      await warmupBatch;
      await Promise.all([...(pool as any).startingWorkers]);
      expect((pool as any).workers).toHaveLength(2);
      expect((pool as any).workers[1].lazyConfigs).toBe(true);
      expect((pool as any).workers[1].loadedConfigKeys.has(dirB)).toBe(false);

      // Step 2: Occupy eager worker #0 briefly so the accessor-backed cfgB
      // task MUST dispatch to lazy worker #1 and load cfgB under workerInitTimeoutMs.
      let releaseHold!: () => void;
      const holdGate = new Promise<void>((resolve) => {
        releaseHold = resolve;
      });
      let markHoldEntered!: () => void;
      const holdEntered = new Promise<void>((resolve) => {
        markHoldEntered = resolve;
      });

      let configKeyReads = 0;
      const cfgBTask: LintTask = {
        filePath: fileB,
        frame: frameBytes,
        cwd: dirB,
        rules: { 'pb/flag': { options: [] } },
        collectFixes: false,
        suggestionsMode: 'off',
        get configKey(): string {
          configKeyReads++;
          if (configKeyReads === 1) return dirB;
          throw new Error('configKey getter read twice');
        },
      };

      const mixed = pool.lintBatch(
        [
          {
            filePath: fileA,
            frame: frameBytes,
            configKey: dirA,
            cwd: dirA,
            rules: { 'pa/gate': { options: [] } },
            collectFixes: false,
            suggestionsMode: 'off',
            typeServices: {
              session: 's-hold',
              binding: { generation: 1, sourceFileName: fileA },
            },
          },
          cfgBTask,
        ],
        undefined,
        async () => {
          markHoldEntered();
          await holdGate;
          return { descriptor: descriptorA };
        },
      );
      await holdEntered;
      // Both tasks are already dispatched: worker #0 is running `pa/gate` and
      // worker #1 is lazily importing cfgB under workerInitTimeoutMs.
      const lazySlot = (pool as any).workers[1];
      const lazyPending = [...lazySlot.inflight.values()][0];
      expect(lazyPending?.awaitingConfigLoad).toBe(true);
      expect(lazyPending?.timeoutPhase).toBe('init');
      releaseHold();

      const mixedResults = await mixed;
      expect(configKeyReads).toBe(1);
      expect(mixedResults[0].parseError).toBeUndefined();
      expect(mixedResults[1].parseError).toBeUndefined();
      expect(mixedResults[1].diagnostics.map((d) => d.message)).toEqual([
        'from-B',
      ]);
    } finally {
      await pool.shutdown();
      await cleanupTempDir(root);
    }
  });

  test('filePath getter is read once on pre-dispatch cancel, empty pool, and mid-batch shutdown', async () => {
    const baseTask = {
      frame: new Uint8Array(),
      configKey: '/cfg',
      rules: {},
      collectFixes: false,
      suggestionsMode: 'off' as const,
    };

    // 1. Pre-dispatch cancellation via onTaskDispatched reads stateful getter once.
    {
      const worker = new FakeWorker([]);
      const { pool, state } = makePool(worker);
      const internals = pool as any;
      internals.attachOngoingHandlers(state.workers[0]);

      let reads = 0;
      const statefulTask: LintTask = {
        ...baseTask,
        get filePath(): string {
          return `entry-${++reads}.js`;
        },
      };

      const [res] = await pool.lintBatch([statefulTask], (id) => {
        pool.cancelTask(id);
      });
      expect(reads).toBe(1);
      expect(res).toMatchObject({
        filePath: 'entry-1.js',
        cancelled: true,
      });
      expect(res.parseError).toBeUndefined();
      expect(worker.posted).toHaveLength(0);

      worker.emit('exit', 0);
      await pool.shutdown();
    }

    // 2. One-shot getter returning 'cancel.js' on read 1 and throwing on read 2
    //    preserves 'cancel.js' on both queued cancel and empty-pool fast path.
    {
      const worker = new FakeWorker([]);
      const { pool, state } = makePool(worker);
      const internals = pool as any;
      internals.attachOngoingHandlers(state.workers[0]);

      let cancelReads = 0;
      const oneShotCancelTask: LintTask = {
        ...baseTask,
        get filePath(): string {
          cancelReads++;
          if (cancelReads === 1) return 'cancel.js';
          throw new Error('second read forbidden');
        },
      };

      const [cancelRes] = await pool.lintBatch([oneShotCancelTask], (id) => {
        pool.cancelTask(id);
      });
      expect(cancelReads).toBe(1);
      expect(cancelRes).toMatchObject({
        filePath: 'cancel.js',
        cancelled: true,
      });
      expect(cancelRes.parseError).toBeUndefined();

      worker.emit('exit', 0);
      await pool.shutdown();
    }

    // 3. Empty pool (`workerCount === 0`) reads one-shot `filePath` getter once.
    {
      const emptyPool = new WorkerPool({ configs: [] });
      await emptyPool.init();
      let emptyReads = 0;
      const oneShotEmptyTask: LintTask = {
        ...baseTask,
        get filePath(): string {
          emptyReads++;
          if (emptyReads === 1) return 'cancel.js';
          throw new Error('second read forbidden');
        },
      };

      const [emptyRes] = await emptyPool.lintBatch([oneShotEmptyTask]);
      expect(emptyReads).toBe(1);
      expect(emptyRes).toMatchObject({
        filePath: 'cancel.js',
        cancelled: false,
      });
      expect(emptyRes.parseError).toBeUndefined();
      await emptyPool.shutdown();
    }

    // 4. Mid-batch shutdown inside onTaskDispatched reads remaining task's
    //    one-shot `filePath` getter once.
    {
      const worker = new FakeWorker([]);
      const { pool, state } = makePool(worker);
      const internals = pool as any;
      internals.attachOngoingHandlers(state.workers[0]);

      let closedReads = 0;
      const secondTask: LintTask = {
        ...baseTask,
        get filePath(): string {
          closedReads++;
          if (closedReads === 1) return 'closed.js';
          throw new Error('second read forbidden');
        },
      };

      let calls = 0;
      const batch = pool.lintBatch(
        [{ ...baseTask, filePath: 'first.js' }, secondTask],
        () => {
          calls++;
          if (calls === 1) {
            void pool.shutdown();
          }
        },
      );
      worker.emit('exit', 0);
      const results = await batch;
      expect(closedReads).toBe(1);
      expect(results[1]).toMatchObject({
        filePath: 'closed.js',
        cancelled: false,
        parseError: 'shutdown',
      });
    }
  });
});
