import { EventEmitter } from 'node:events';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

import { describe, expect, test } from 'rstack/test';

import {
  createPluginLintHost,
  createPluginLintHostWithRpc,
} from '../../src/eslint-plugin/host.js';
import {
  WorkerPool,
  setWorkerEntryForTests,
  type LintTask,
} from '../../src/eslint-plugin/worker-pool.js';
import {
  HOST_MAX_CONTEXTS,
  SLOT_MAX_CONTEXTS,
  WORKER_MAX_CONTEXTS,
  tagIpcOwnedBatchTasks,
} from '../../src/eslint-plugin/worker-context.js';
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
  terminateCalls = 0;
  throwOnPost = false;
  onPostMessage?: () => void;

  constructor(readonly events: string[]) {
    super();
    this.stdout = new FakePipe('stdout', events);
    this.stderr = new FakePipe('stderr', events);
  }

  postMessage(message: unknown): void {
    this.events.push('postMessage');
    if (this.throwOnPost) throw new Error('postMessage failed');
    this.posted.push(message);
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
    expect(internals.pendingQueue).toEqual([]);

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
    expect(internals.pendingQueue).toEqual([]);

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
});

function makeEmptyProgramFrame(source = 'const x = null;\n'): Uint8Array {
  const srcBytes = Buffer.from(source, 'utf8');
  const count = 1;
  const valueCount = 3;
  const listWords = 1;
  const types = 40;
  const starts = 44;
  const ends = 48;
  const valueStarts = 52;
  const values = 56;
  const lists = 68;
  const sourceOffset = 72;

  const raw = new Uint8Array(sourceOffset + srcBytes.length);
  const view = new DataView(raw.buffer);
  view.setUint32(4, 1, true);
  view.setUint32(8, count, true);
  view.setUint32(12, valueCount, true);
  view.setUint32(16, listWords, true);
  view.setUint16(types, 0, true);
  view.setUint32(starts, 0, true);
  view.setUint32(ends, source.length, true);
  view.setUint32(valueStarts, 0, true);
  view.setUint32(values, (2 << 29) | 0, true);
  view.setUint32(values + 4, 7 << 29, true);
  view.setUint32(values + 8, 7 << 29, true);
  view.setUint32(lists, 0, true);
  raw.set(srcBytes, sourceOffset);
  return raw;
}

function ipcTasks(tasks: LintTask[]): LintTask[] {
  tagIpcOwnedBatchTasks(tasks);
  return tasks;
}

describe('WorkerPool config-context interning protocol and resilience', () => {
  test('sends registerContext once per worker slot, separates distinct configs under same/different configKey, and resets on respawn', async () => {
    const worker0 = new FakeWorker([]);
    const worker1 = new FakeWorker([]);
    const respawnedWorker0 = new FakeWorker([]);
    const { pool, state, slots } = makePool(worker0, worker1);
    const internals = pool as any;

    const wireAutoReply = (w: FakeWorker) => {
      w.onPostMessage = () => {
        const last = w.posted.at(-1) as
          | {
              kind?: string;
              taskId?: number;
              request?: { filePath: string };
            }
          | undefined;
        if (!last) return;
        if (last.kind === 'shutdown') {
          w.emit('exit', 0);
          return;
        }
        if (last.kind === 'task' && last.taskId !== undefined) {
          const taskId = last.taskId;
          const filePath = last.request?.filePath ?? '';
          setImmediate(() => {
            w.emit('message', {
              kind: 'result',
              taskId,
              result: {
                filePath,
                diagnostics: [],
                fixes: [],
                suggestionsCount: 0,
                cancelled: false,
              },
            });
          });
        }
      };
    };

    wireAutoReply(worker0);
    wireAutoReply(worker1);
    wireAutoReply(respawnedWorker0);
    internals.attachOngoingHandlers(slots[0]);
    internals.attachOngoingHandlers(slots[1]);

    const sharedRules = {
      'plug/a': { options: [{ check: true }] },
    };
    const sharedLangOpts = {
      ecmaVersion: 2024 as const,
      sourceType: 'module' as const,
      globals: { window: 'readonly' as const },
    };
    const sharedSettings = { react: { version: '19.0' } };
    const frame = new Uint8Array([1]);

    // Batch 1 (IPC-owned): 6 files sharing the same config context across 2 workers.
    await pool.lintBatch(
      ipcTasks(
        Array.from({ length: 6 }, (_, i) => ({
          filePath: `f${i}.ts`,
          cwd: '/repo',
          frame,
          configKey: '/repo',
          rules: sharedRules,
          languageOptions: sharedLangOpts,
          settings: sharedSettings,
          collectFixes: false,
          suggestionsMode: 'off' as const,
        })),
      ),
    );

    const w0Tasks = worker0.posted.filter(
      (m: any) => m.kind === 'task',
    ) as any[];
    const w1Tasks = worker1.posted.filter(
      (m: any) => m.kind === 'task',
    ) as any[];
    expect(w0Tasks.length).toBeGreaterThan(1);
    expect(w1Tasks.length).toBeGreaterThan(1);

    // First task on each slot carries inline registerContext; subsequent tasks omit it
    // and strip interned `(configKey, cwd, rules)` while preserving per-file
    // `languageOptions` and `settings` on `request`.
    expect(w0Tasks[0].registerContext).toBeDefined();
    expect(w0Tasks[0].contextId).toBe(1);
    expect(w1Tasks[0].registerContext).toBeDefined();
    expect(w1Tasks[0].contextId).toBe(1);
    for (const subsequent of [...w0Tasks.slice(1), ...w1Tasks.slice(1)]) {
      expect(subsequent.contextId).toBe(1);
      expect(subsequent.registerContext).toBeUndefined();
      expect('rules' in subsequent.request).toBe(false);
      expect('cwd' in subsequent.request).toBe(false);
      expect('configKey' in subsequent.request).toBe(false);
      expect('languageOptions' in subsequent.request).toBe(true);
      expect('settings' in subsequent.request).toBe(true);
    }

    // Batch 2: freshly allocated rules with identical structural values (AND tasks
    // differing only in per-file languageOptions/settings) reuse contextId 1
    // (zero registerContext sent!), while distinct rules or distinct configKey/cwd
    // get distinct contextIds — even when `onTaskDispatched` is passed.
    const prevW0Len = worker0.posted.length;
    const prevW1Len = worker1.posted.length;
    const dispatchedIds: number[] = [];
    await pool.lintBatch(
      ipcTasks([
        {
          filePath: 'same-struct.ts',
          cwd: '/repo',
          frame,
          configKey: '/repo',
          rules: { 'plug/a': { options: [{ check: true }] } },
          languageOptions: {
            ecmaVersion: 2024,
            sourceType: 'module',
            globals: { window: 'readonly' },
          },
          settings: { react: { version: '19.0' } },
          collectFixes: true,
          suggestionsMode: 'eager',
        },
        {
          filePath: 'same-cfg-diff-rules.ts',
          cwd: '/repo',
          frame,
          configKey: '/repo',
          rules: { 'plug/a': { options: [{ check: false }] } },
          languageOptions: sharedLangOpts,
          settings: sharedSettings,
          collectFixes: false,
          suggestionsMode: 'off',
        },
        {
          filePath: 'same-cfg-diff-globals.ts',
          cwd: '/repo',
          frame,
          configKey: '/repo',
          rules: sharedRules,
          languageOptions: {
            ecmaVersion: 2024,
            sourceType: 'module',
            globals: { window: 'writable' },
          },
          settings: sharedSettings,
          collectFixes: false,
          suggestionsMode: 'off',
        },
        {
          filePath: 'diff-cfg.ts',
          cwd: '/repo/sub',
          frame,
          configKey: '/repo/sub',
          rules: sharedRules,
          languageOptions: sharedLangOpts,
          settings: sharedSettings,
          collectFixes: false,
          suggestionsMode: 'off',
        },
      ]),
      (taskId) => {
        dispatchedIds.push(taskId);
      },
    );
    expect(dispatchedIds).toHaveLength(4);

    const newMessages = [
      ...worker0.posted.slice(prevW0Len),
      ...worker1.posted.slice(prevW1Len),
    ] as any[];
    const sameStructMsg = newMessages.find(
      (m) => m.request.filePath === 'same-struct.ts',
    );
    const diffRulesMsg = newMessages.find(
      (m) => m.request.filePath === 'same-cfg-diff-rules.ts',
    );
    const diffGlobalsMsg = newMessages.find(
      (m) => m.request.filePath === 'same-cfg-diff-globals.ts',
    );
    const diffCfgMsg = newMessages.find(
      (m) => m.request.filePath === 'diff-cfg.ts',
    );

    expect(sameStructMsg.contextId).toBe(1);
    expect(sameStructMsg.registerContext).toBeUndefined();
    expect(diffGlobalsMsg.contextId).toBe(1);
    expect(diffGlobalsMsg.registerContext).toBeUndefined();
    expect(diffGlobalsMsg.request.languageOptions.globals.window).toBe(
      'writable',
    );
    expect(
      new Set([
        sameStructMsg.contextId,
        diffRulesMsg.contextId,
        diffCfgMsg.contextId,
      ]).size,
    ).toBe(3);

    // Crash worker 0 -> replacement slot resets knownContexts and re-sends registerContext for contextId 1!
    const replacementSlot = makeSlot(respawnedWorker0, 0);
    internals.attachOngoingHandlers(replacementSlot);
    internals.spawnWorker = async () => replacementSlot;
    worker0.emit('exit', 1);
    await Promise.all([...internals.respawns]);
    expect(state.workers[0]).toBe(replacementSlot);

    await pool.lintBatch(
      ipcTasks([
        {
          filePath: 'after-respawn-a.ts',
          cwd: '/repo',
          frame,
          configKey: '/repo',
          rules: sharedRules,
          languageOptions: sharedLangOpts,
          settings: sharedSettings,
          collectFixes: false,
          suggestionsMode: 'off',
        },
        {
          filePath: 'after-respawn-b.ts',
          cwd: '/repo',
          frame,
          configKey: '/repo',
          rules: sharedRules,
          languageOptions: sharedLangOpts,
          settings: sharedSettings,
          collectFixes: false,
          suggestionsMode: 'off',
        },
      ]),
    );
    expect(respawnedWorker0.posted.length).toBeGreaterThanOrEqual(1);
    const respawnedFirst = respawnedWorker0.posted[0] as any;
    expect(respawnedFirst.contextId).toBe(1);
    expect(respawnedFirst.registerContext).toBeDefined();

    // Public untagged `pool.lintBatch` preserves whole-task structured cloning
    // (`contextId === undefined`, `rules` kept inline on `request`).
    const beforePublicW0 = respawnedWorker0.posted.length;
    const beforePublicW1 = worker1.posted.length;
    await pool.lintBatch([
      {
        filePath: 'public-whole-task.ts',
        cwd: '/repo',
        frame,
        configKey: '/repo',
        rules: sharedRules,
        languageOptions: sharedLangOpts,
        settings: sharedSettings,
        collectFixes: false,
        suggestionsMode: 'off',
      },
    ]);
    const publicMsgs = [
      ...respawnedWorker0.posted.slice(beforePublicW0),
      ...worker1.posted.slice(beforePublicW1),
    ] as any[];
    expect(publicMsgs).toHaveLength(1);
    expect(publicMsgs[0].contextId).toBeUndefined();
    expect(publicMsgs[0].registerContext).toBeUndefined();
    expect('rules' in publicMsgs[0].request).toBe(true);

    // Bounded LRU eviction: pushing > HOST_MAX_CONTEXTS distinct contexts caps host and slot maps.
    for (let c = 0; c < HOST_MAX_CONTEXTS + 20; c++) {
      await pool.lintBatch(
        ipcTasks([
          {
            filePath: `lru-${c}.ts`,
            frame,
            configKey: '/repo',
            rules: { 'plug/a': { options: [{ idx: c }] } },
            collectFixes: false,
            suggestionsMode: 'off',
          },
        ]),
      );
    }
    expect(internals.hostContexts.size).toBeLessThanOrEqual(HOST_MAX_CONTEXTS);
    for (const s of state.workers) {
      expect((s as any).knownContexts?.size ?? 0).toBeLessThanOrEqual(
        SLOT_MAX_CONTEXTS,
      );
    }

    await pool.shutdown();
    expect(internals.hostContexts.size).toBe(0);
  });

  test('objects with Symbol keys or Symbol values fall back to direct postMessage instead of colliding with interned empty objects', async () => {
    const worker = new FakeWorker([]);
    const { pool, slots } = makePool(worker);
    const internals = pool as any;
    worker.onPostMessage = () => {
      const last = worker.posted.at(-1) as
        | { kind?: string; taskId?: number; request?: { filePath: string } }
        | undefined;
      if (!last) return;
      if (last.kind === 'shutdown') {
        worker.emit('exit', 0);
        return;
      }
      if (last.kind === 'task' && last.taskId !== undefined) {
        const taskId = last.taskId;
        const filePath = last.request?.filePath ?? '';
        setImmediate(() => {
          worker.emit('message', {
            kind: 'result',
            taskId,
            result: {
              filePath,
              diagnostics: [],
              fixes: [],
              suggestionsCount: 0,
              cancelled: false,
            },
          });
        });
      }
    };
    internals.attachOngoingHandlers(slots[0]);

    const frame = new Uint8Array([1]);
    // 1. Prime worker slot with interned `rules: { 'plug/a': { options: [{}] } }` -> contextId = 1.
    await pool.lintBatch(
      ipcTasks([
        {
          filePath: 'primed.ts',
          frame,
          configKey: '/repo',
          rules: { 'plug/a': { options: [{}] } },
          settings: {},
          collectFixes: false,
          suggestionsMode: 'off',
        },
      ]),
    );
    expect((worker.posted[0] as any).contextId).toBe(1);
    expect((slots[0] as any).knownContexts?.has(1)).toBe(true);

    // 2. Subsequent tasks carrying Symbol keys or Symbol values in `rules`
    //    (plain objects, Arrays, RegExps) or on `task` itself MUST NOT collide
    //    with contextId = 1 and MUST fall back to direct un-interned postMessage.
    const symKeyedOptionObj: Record<PropertyKey, unknown> = {
      [Symbol('tag')]: () => {},
    };
    const symValuedOptionObj: Record<string, unknown> = {
      a: Symbol('bad'),
    };
    const symKeyedArray = Object.assign([{}] as unknown[], {
      [Symbol('arr')]: () => {},
    });
    const symKeyedRegex = Object.assign(/foo/, {
      [Symbol('re')]: () => {},
    });
    const symKeyedTask = Object.assign(
      {
        filePath: 'sym-task.ts',
        frame,
        configKey: '/repo',
        rules: { 'plug/a': { options: [{}] } },
        settings: {},
        collectFixes: false,
        suggestionsMode: 'off' as const,
      },
      { [Symbol('taskTag')]: () => {} },
    );

    await pool.lintBatch(
      ipcTasks([
        {
          filePath: 'sym-key-obj.ts',
          frame,
          configKey: '/repo',
          rules: { 'plug/a': { options: [symKeyedOptionObj] } },
          settings: {},
          collectFixes: false,
          suggestionsMode: 'off',
        },
        {
          filePath: 'sym-val.ts',
          frame,
          configKey: '/repo',
          rules: { 'plug/a': { options: [symValuedOptionObj] } },
          settings: {},
          collectFixes: false,
          suggestionsMode: 'off',
        },
        {
          filePath: 'sym-key-arr.ts',
          frame,
          configKey: '/repo',
          rules: { 'plug/a': { options: symKeyedArray } },
          settings: {},
          collectFixes: false,
          suggestionsMode: 'off',
        },
        {
          filePath: 'sym-key-re.ts',
          frame,
          configKey: '/repo',
          rules: { 'plug/a': { options: [{ pattern: symKeyedRegex }] } },
          settings: {},
          collectFixes: false,
          suggestionsMode: 'off',
        },
        symKeyedTask,
      ]),
    );

    const fallbackMsgs = worker.posted.slice(1) as any[];
    expect(fallbackMsgs).toHaveLength(5);
    for (const msg of fallbackMsgs) {
      expect(msg.contextId).toBeUndefined();
      expect(msg.registerContext).toBeUndefined();
      expect('rules' in msg.request).toBe(true);
      expect('settings' in msg.request).toBe(true);
    }

    await pool.shutdown();
  });

  test('end-to-end real worker_threads: context interning, writable file-local options/settings, multi-config, DataCloneError parity, and crash respawn', async () => {
    const tmpDir = fs.mkdtempSync(
      path.join(os.tmpdir(), 'rslint-worker-intern-'),
    );
    const pluginPath = path.join(tmpDir, 'plugin.mjs');
    const configPath = path.join(tmpDir, 'rslint.config.mjs');
    try {
      fs.writeFileSync(
        pluginPath,
        `export default {
  meta: { name: 'intern', version: '1.0.0' },
  rules: {
    probe: {
      meta: {
        defaultOptions: [{ tag: 'default' }],
        schema: [{
          type: 'object',
          properties: {
            tag: { type: 'string', default: 'default' },
            list: { type: 'array', default: ['base'] },
            crash: { type: 'boolean', default: false },
          },
        }],
      },
      create(ctx) {
        const opt = ctx.options[0];
        if (opt.crash) {
          process.exit(2);
        }
        const writableCheck =
          !Object.isFrozen(ctx.options) &&
          !Object.isFrozen(opt) &&
          !Object.isFrozen(opt.list) &&
          !Object.isFrozen(ctx.settings) &&
          !Object.isFrozen(ctx.languageOptions);
        const initialTag = opt.tag;
        const initialList = opt.list.join(',');
        const initialEnv = ctx.settings.env ?? 'none';
        // Mutate file-local options and settings in place — must succeed and never leak to subsequent files!
        opt.tag = 'MUTATED';
        opt.list.push('MUTATED');
        ctx.settings.env = 'MUTATED';
        return {
          Program(node) {
            const gs = ctx.sourceCode.getScope(node);
            const hasCustomGlobal = gs.set.has('__CUSTOM_GLOB_999__');
            ctx.report({
              node,
              message: [
                initialTag,
                initialList,
                initialEnv,
                hasCustomGlobal ? 'glob:yes' : 'glob:no',
                writableCheck ? 'writable:yes' : 'writable:no',
              ].join('|'),
            });
          },
        };
      },
    },
  },
};
`,
      );
      fs.writeFileSync(
        configPath,
        `import intern from './plugin.mjs';
export default [{ plugins: { intern } }];
`,
      );

      const globals: Record<string, 'readonly' | 'writable'> = {};
      for (let i = 0; i < 1100; i++) {
        globals[`__CUSTOM_GLOB_${i}__`] = i % 2 === 0 ? 'readonly' : 'writable';
      }

      const pool = new WorkerPool({
        configs: [{ configPath, configDirectory: tmpDir }],
        workerCount: 1,
      });
      await pool.init();

      const frame = makeEmptyProgramFrame();
      const baseTask = (filePath: string): LintTask => ({
        filePath,
        cwd: tmpDir,
        frame,
        configKey: tmpDir,
        languageOptions: {
          ecmaVersion: 2024,
          sourceType: 'module',
          globals,
        },
        settings: { env: 'prod' },
        rules: { 'intern/probe': { options: [{ tag: 'alpha' }] } },
        collectFixes: false,
        suggestionsMode: 'off',
      });

      // 1. Multi-file batch + distinct override under same configKey + DataCloneError poison tasks (function & Proxy)
      const poisonFnTask: LintTask = {
        ...baseTask('poison-fn.ts'),
        rules: {
          'intern/probe': {
            options: [{ tag: 'alpha' }],
            meta: { bad: () => 'unserializable' } as never,
          },
        },
      };
      const poisonProxyTask: LintTask = {
        ...baseTask('poison-proxy.ts'),
        settings: new Proxy({ env: 'prod' }, {}),
      };
      const overrideTask: LintTask = {
        ...baseTask('override.ts'),
        languageOptions: { ecmaVersion: 2024, sourceType: 'module' },
        settings: { env: 'staging' },
        rules: {
          'intern/probe': { options: [{ tag: 'beta', list: ['custom'] }] },
        },
      };

      const batch1 = await pool.lintBatch(
        ipcTasks([
          baseTask('f1.ts'),
          baseTask('f2.ts'),
          poisonFnTask,
          overrideTask,
          poisonProxyTask,
          baseTask('f3.ts'),
        ]),
      );

      expect(batch1[0].diagnostics[0]?.message).toBe(
        'alpha|base|prod|glob:yes|writable:yes',
      );
      expect(batch1[1].diagnostics[0]?.message).toBe(
        'alpha|base|prod|glob:yes|writable:yes',
      );
      expect(batch1[2].parseError).toMatch(/postMessage_failed/);
      expect(batch1[3].diagnostics[0]?.message).toBe(
        'beta|custom|staging|glob:no|writable:yes',
      );
      expect(batch1[4].parseError).toMatch(/postMessage_failed/);
      expect(batch1[5].diagnostics[0]?.message).toBe(
        'alpha|base|prod|glob:yes|writable:yes',
      );

      // 1b. Prime `settings: {}` on the real 1-worker pool, then verify both
      //     `settings: { [Symbol('tag')]: () => {} }` and `settings: { a: Symbol('bad') }`
      //     fall back to native postMessage instead of reusing `settings: {}`'s contextId.
      const emptySettingsTask: LintTask = {
        ...baseTask('empty-settings.ts'),
        settings: {},
      };
      const symbolKeySettingsTask: LintTask = {
        ...baseTask('symbol-key-settings.ts'),
        settings: { [Symbol('tag')]: () => {} } as Record<string, unknown>,
      };
      const symbolValSettingsTask: LintTask = {
        ...baseTask('symbol-val-settings.ts'),
        settings: { a: Symbol('bad') },
      };
      const symBatch = await pool.lintBatch(
        ipcTasks([
          emptySettingsTask,
          symbolKeySettingsTask,
          symbolValSettingsTask,
        ]),
      );
      expect(symBatch[0].parseError).toBeUndefined();
      expect(symBatch[0].diagnostics[0]?.message).toBe(
        'alpha|base|none|glob:yes|writable:yes',
      );
      // Native postMessage ignores own Symbol keys on plain objects and throws DataCloneError on Symbol values.
      expect(symBatch[1].parseError).toBeUndefined();
      expect(symBatch[2].parseError).toMatch(/postMessage_failed/);

      // 2. Trigger a real worker crash -> automatic respawn -> previously interned context re-registers cleanly!
      const crashBatch = await pool.lintBatch(
        ipcTasks([
          {
            ...baseTask('crash.ts'),
            rules: { 'intern/probe': { options: [{ crash: true }] } },
          },
        ]),
      );
      expect(crashBatch[0].parseError).toMatch(/worker_crashed/);

      const afterCrash = await pool.lintBatch(
        ipcTasks([baseTask('recovered-1.ts'), baseTask('recovered-2.ts')]),
      );
      expect(afterCrash[0].parseError).toBeUndefined();
      expect(afterCrash[0].diagnostics[0]?.message).toBe(
        'alpha|base|prod|glob:yes|writable:yes',
      );
      expect(afterCrash[1].diagnostics[0]?.message).toBe(
        'alpha|base|prod|glob:yes|writable:yes',
      );

      await pool.shutdown();
    } finally {
      await cleanupTempDir(tmpDir);
    }
  });

  test('review regressions: writable options sort, throwing rule.meta.schema isolation, post-lint caller settings mutation across 2 workers, shared-ref === & getter read count, and synchronized 128-entry LRU', async () => {
    expect(WORKER_MAX_CONTEXTS).toBe(SLOT_MAX_CONTEXTS);
    expect(WORKER_MAX_CONTEXTS).toBe(128);

    const tmpDir = fs.mkdtempSync(
      path.join(os.tmpdir(), 'rslint-worker-review-'),
    );
    const pluginPath = path.join(tmpDir, 'plugin.mjs');
    const configPath = path.join(tmpDir, 'rslint.config.mjs');
    try {
      fs.writeFileSync(
        pluginPath,
        `const moduleDefaultAllow = ['z', 'a'];
export default {
  meta: { name: 'rev', version: '1.0.0' },
  rules: {
    sortAllow: {
      meta: {
        defaultOptions: [{ allow: moduleDefaultAllow, strict: false }],
      },
      create(ctx) {
        ctx.options[0].allow.sort();
        const defaultUnfrozen = !Object.isFrozen(moduleDefaultAllow);
        return {
          Program(node) {
            ctx.report({
              node,
              message:
                ctx.options[0].allow.join(',') + '|' + String(defaultUnfrozen),
            });
          },
        };
      },
    },
    badSchema: {
      meta: {
        get schema() {
          throw new Error('broken schema getter');
        },
      },
      create() {
        return {};
      },
    },
    healthy: {
      create(ctx) {
        return {
          Program(node) {
            ctx.report({ node, message: 'healthy-ok' });
          },
        };
      },
    },
    readMode: {
      create(ctx) {
        // Brief pause when requested so 2 concurrent tasks span both workers.
        if (ctx.settings.spinMs) {
          const end = Date.now() + Number(ctx.settings.spinMs);
          while (Date.now() < end) {
            // busy wait
          }
        }
        return {
          Program(node) {
            ctx.report({ node, message: String(ctx.settings.mode) });
          },
        };
      },
    },
    compareRef: {
      create(ctx) {
        return {
          Program(node) {
            ctx.report({
              node,
              message: String(ctx.settings.a === ctx.settings.b),
            });
          },
        };
      },
    },
    readCount: {
      create(ctx) {
        return {
          Program(node) {
            ctx.report({
              node,
              message: String(ctx.settings.count),
            });
          },
        };
      },
    },
  },
};
`,
      );
      fs.writeFileSync(
        configPath,
        `import rev from './plugin.mjs';
export default [{ plugins: { rev } }];
`,
      );

      const frame = makeEmptyProgramFrame();
      const mkTask = (
        filePath: string,
        rules: LintTask['rules'],
        settings?: Record<string, unknown>,
      ): LintTask => ({
        filePath,
        cwd: tmpDir,
        frame,
        configKey: tmpDir,
        rules,
        settings,
        collectFixes: false,
        suggestionsMode: 'off',
      });

      // ── 1-worker pool checks: P1 #1, P1 #2, P2 #2, P3 #2 ──
      const singlePool = new WorkerPool({
        configs: [{ configPath, configDirectory: tmpDir }],
        workerCount: 1,
      });
      await singlePool.init();

      // P1 #1: sorting context.options[0].allow in create() with user array AND with sibling override
      const sortRes = await singlePool.lintBatch(
        ipcTasks([
          mkTask('sort-user-1.ts', {
            'rev/sortAllow': { options: [{ allow: ['z', 'a'] }] },
          }),
          mkTask('sort-user-2.ts', {
            'rev/sortAllow': { options: [{ allow: ['z', 'a'] }] },
          }),
          mkTask('sort-sibling-1.ts', {
            'rev/sortAllow': { options: [{ strict: true }] },
          }),
          mkTask('sort-sibling-2.ts', {
            'rev/sortAllow': { options: [{ strict: true }] },
          }),
        ]),
      );
      for (const r of sortRes) {
        expect(r.parseError).toBeUndefined();
        expect(r.ruleErrors).toBeUndefined();
        expect(r.diagnostics.map((d) => d.message)).toEqual(['a,z|true']);
      }

      // P1 #2: 4 files with throwing rule.meta.schema getter must NOT kill the worker
      // or exhaust retryCap=3; the 5th healthy file must succeed instead of pool_degraded.
      const metaRes = await singlePool.lintBatch(
        ipcTasks([
          mkTask('bad-1.ts', { 'rev/badSchema': { options: [] } }),
          mkTask('bad-2.ts', { 'rev/badSchema': { options: [] } }),
          mkTask('bad-3.ts', { 'rev/badSchema': { options: [] } }),
          mkTask('bad-4.ts', { 'rev/badSchema': { options: [] } }),
          mkTask('good-5.ts', { 'rev/healthy': { options: [] } }),
          mkTask('bad-6.ts', { 'rev/badSchema': { options: [] } }),
        ]),
      );
      for (const idx of [0, 1, 2, 3, 5]) {
        expect(metaRes[idx].parseError).toContain('broken schema getter');
        expect(metaRes[idx].parseError).not.toBe('pool_degraded');
      }
      expect(metaRes[4].parseError).toBeUndefined();
      expect(metaRes[4].diagnostics.map((d) => d.message)).toEqual([
        'healthy-ok',
      ]);

      // P2 #2 row 1: shared object reference `{ a: shared, b: shared }` vs `{ a: { x: 1 }, b: { x: 1 } }`
      const shared = { x: 1 };
      const refRes = await singlePool.lintBatch(
        ipcTasks([
          mkTask(
            'ref-same.ts',
            { 'rev/compareRef': { options: [] } },
            { a: shared, b: shared },
          ),
          mkTask(
            'ref-distinct.ts',
            { 'rev/compareRef': { options: [] } },
            { a: { x: 1 }, b: { x: 1 } },
          ),
          mkTask(
            'ref-same-after-intern.ts',
            { 'rev/compareRef': { options: [] } },
            { a: shared, b: shared },
          ),
        ]),
      );
      expect(refRes.map((r) => r.diagnostics[0]?.message)).toEqual([
        'true',
        'false',
        'true',
      ]);

      // P2 #2 row 2: stateful getter in settings evaluated once, followed by literal 1
      let getterReads = 0;
      const getterSettings: Record<string, unknown> = {
        get count() {
          return ++getterReads;
        },
      };
      const getterRes = await singlePool.lintBatch(
        ipcTasks([
          mkTask(
            'getter-1.ts',
            { 'rev/readCount': { options: [] } },
            getterSettings,
          ),
          mkTask(
            'literal-1.ts',
            { 'rev/readCount': { options: [] } },
            { count: 1 },
          ),
        ]),
      );
      expect(getterReads).toBe(1);
      expect(getterRes.map((r) => r.diagnostics[0]?.message)).toEqual([
        '1',
        '1',
      ]);

      // P3 #2: cycle > WORKER_MAX_CONTEXTS distinct rule contexts and re-verify evicted context #0
      for (let i = 0; i < WORKER_MAX_CONTEXTS + 8; i++) {
        const [evictRes] = await singlePool.lintBatch(
          ipcTasks([
            mkTask(
              `cap-${i}.ts`,
              { 'rev/readMode': { options: [i] } },
              { mode: `m-${i}` },
            ),
          ]),
        );
        expect(evictRes.diagnostics[0]?.message).toBe(`m-${i}`);
      }
      const [rehydrated] = await singlePool.lintBatch(
        ipcTasks([
          mkTask(
            'cap-rehydrate.ts',
            { 'rev/readMode': { options: [0] } },
            { mode: 'm-0' },
          ),
        ]),
      );
      expect(rehydrated.diagnostics[0]?.message).toBe('m-0');

      await singlePool.shutdown();

      // ── 2-worker pool check: P2 #1 post-lint caller mutation across workers ──
      const dualPool = new WorkerPool({
        configs: [{ configPath, configDirectory: tmpDir }],
        workerCount: 2,
      });
      await dualPool.init();
      // Force both worker slots warm before running the mutation scenario.
      dualPool.prewarm(200);
      await dualPool.lintBatch([
        mkTask(
          'warm-a.ts',
          { 'rev/readMode': { options: [] } },
          { mode: 'warm', spinMs: 15 },
        ),
        mkTask(
          'warm-b.ts',
          { 'rev/readMode': { options: [] } },
          { mode: 'warm', spinMs: 15 },
        ),
      ]);

      const callerSettings = { mode: 'original', spinMs: 15 };
      const callerRuleOpt = { allow: ['original', 'a'] };
      const [initial] = await dualPool.lintBatch(
        ipcTasks([
          mkTask(
            'orig-1.ts',
            {
              'rev/readMode': { options: [] },
              'rev/sortAllow': { options: [callerRuleOpt] },
            },
            callerSettings,
          ),
        ]),
      );
      expect(initial.diagnostics.map((d) => d.message)).toEqual([
        'original',
        'a,original|true',
      ]);

      // Caller mutates the first request's settings and rule options in place after completion.
      callerSettings.mode = 'edited';
      callerRuleOpt.allow[0] = 'edited';

      const freshBothWorkers = await dualPool.lintBatch(
        ipcTasks([
          mkTask(
            'orig-2.ts',
            {
              'rev/readMode': { options: [] },
              'rev/sortAllow': { options: [{ allow: ['original', 'a'] }] },
            },
            { mode: 'original', spinMs: 15 },
          ),
          mkTask(
            'orig-3.ts',
            {
              'rev/readMode': { options: [] },
              'rev/sortAllow': { options: [{ allow: ['original', 'a'] }] },
            },
            { mode: 'original', spinMs: 15 },
          ),
        ]),
      );
      expect(
        freshBothWorkers.map((r) => r.diagnostics.map((d) => d.message)),
      ).toEqual([
        ['original', 'a,original|true'],
        ['original', 'a,original|true'],
      ]);

      // Passing the mutated objects themselves reflects the edited values.
      const [editedRes] = await dualPool.lintBatch([
        mkTask(
          'edited-1.ts',
          {
            'rev/readMode': { options: [] },
            'rev/sortAllow': { options: [callerRuleOpt] },
          },
          callerSettings,
        ),
      ]);
      expect(editedRes.diagnostics.map((d) => d.message)).toEqual([
        'edited',
        'a,edited|true',
      ]);

      await dualPool.shutdown();
    } finally {
      await cleanupTempDir(tmpDir);
    }
  });

  test('round-2 review regressions: per-file globals write isolation & lazy scope, defaultOptions non-enumerable/class/shared-ref merges, task-level throwing/counting getters & RegExp own global getter, dynamic meta.defaultOptions getter, and single-read createPluginLintHost batch reuse', async () => {
    const tmpDir = fs.mkdtempSync(
      path.join(os.tmpdir(), 'rslint-worker-review2-'),
    );
    const pluginPath = path.join(tmpDir, 'plugin.mjs');
    const configPath = path.join(tmpDir, 'rslint.config.mjs');
    try {
      fs.writeFileSync(
        pluginPath,
        `class Matcher {
  constructor(expected) {
    this.expected = expected;
  }
  matches(candidate) {
    return candidate === this.expected;
  }
}

const nonEnumDefault = { keep: true };
Object.defineProperty(nonEnumDefault, 'mode', {
  value: 'hidden',
  enumerable: false,
  writable: true,
  configurable: true,
});

const sharedDefaultNode = { id: 42 };
let computedDefaultCounter = 0;

export default {
  meta: { name: 'r2', version: '1.0.0' },
  rules: {
    mutateFileGlobal: {
      create(ctx) {
        if (ctx.filename.endsWith('first.ts')) {
          ctx.languageOptions.globals.FileGlobal = 'off';
        }
        return {
          Program(node) {
            const gs = ctx.sourceCode.getScope(node);
            ctx.report({
              node,
              message:
                String(ctx.languageOptions.globals.FileGlobal) +
                '|' +
                String(gs.set.has('FileGlobal')),
            });
          },
        };
      },
    },
    nonEnumMode: {
      meta: {
        defaultOptions: [nonEnumDefault],
      },
      create(ctx) {
        return {
          Program(node) {
            ctx.report({ node, message: String(ctx.options[0].mode) });
          },
        };
      },
    },
    matcherDefault: {
      meta: {
        defaultOptions: [{ matcher: new Matcher('target'), sibling: false }],
      },
      create(ctx) {
        const ok = ctx.options[0].matcher.matches('target');
        return {
          Program(node) {
            ctx.report({
              node,
              message: String(ok) + '|' + String(ctx.options[0].sibling),
            });
          },
        };
      },
    },
    sharedDefaultRefs: {
      meta: {
        defaultOptions: [{ left: sharedDefaultNode, right: sharedDefaultNode, sibling: false }],
      },
      create(ctx) {
        const same = ctx.options[0].left === ctx.options[0].right;
        return {
          Program(node) {
            ctx.report({
              node,
              message: String(same) + '|' + String(ctx.options[0].sibling),
            });
          },
        };
      },
    },
    computedDefault: {
      meta: {
        get defaultOptions() {
          return [computedDefaultCounter];
        },
      },
      create(ctx) {
        const observed = ctx.options[0];
        computedDefaultCounter++;
        return {
          Program(node) {
            ctx.report({ node, message: String(observed) });
          },
        };
      },
    },
    readSettingsCount: {
      create(ctx) {
        return {
          Program(node) {
            ctx.report({ node, message: String(ctx.settings?.count ?? 'ok') });
          },
        };
      },
    },
    noop: {
      create() {
        return {};
      },
    },
  },
};
`,
      );
      fs.writeFileSync(
        configPath,
        `import r2 from './plugin.mjs';
export default [{ plugins: { r2 } }];
`,
      );

      const frame = makeEmptyProgramFrame();
      const pool = new WorkerPool({
        configs: [{ configPath, configDirectory: tmpDir }],
        workerCount: 1,
      });
      await pool.init();

      // 1. P1: Rule sets `context.languageOptions.globals.FileGlobal = 'off'` on first file only.
      const globalWriteRes = await pool.lintBatch(
        ipcTasks([
          {
            filePath: 'first.ts',
            cwd: tmpDir,
            frame,
            configKey: tmpDir,
            languageOptions: {
              ecmaVersion: 2024,
              sourceType: 'module',
              globals: { FileGlobal: 'readonly' },
            },
            rules: { 'r2/mutateFileGlobal': { options: [] } },
            collectFixes: false,
            suggestionsMode: 'off',
          },
          {
            filePath: 'second.ts',
            cwd: tmpDir,
            frame,
            configKey: tmpDir,
            languageOptions: {
              ecmaVersion: 2024,
              sourceType: 'module',
              globals: { FileGlobal: 'readonly' },
            },
            rules: { 'r2/mutateFileGlobal': { options: [] } },
            collectFixes: false,
            suggestionsMode: 'off',
          },
        ]),
      );
      expect(globalWriteRes.map((r) => r.diagnostics[0]?.message)).toEqual([
        'off|false',
        'readonly|true',
      ]);

      // 2. P2 #1: (a) non-enumerable default property, (b) Matcher prototype method, (c) shared default reference.
      const defaultsRes = await pool.lintBatch(
        ipcTasks([
          {
            filePath: 'non-enum-1.ts',
            cwd: tmpDir,
            frame,
            configKey: tmpDir,
            rules: { 'r2/nonEnumMode': { options: [{ mode: 'explicit' }] } },
            collectFixes: false,
            suggestionsMode: 'off',
          },
          {
            filePath: 'non-enum-2.ts',
            cwd: tmpDir,
            frame,
            configKey: tmpDir,
            rules: { 'r2/nonEnumMode': { options: [{ mode: 'explicit' }] } },
            collectFixes: false,
            suggestionsMode: 'off',
          },
          {
            filePath: 'matcher-1.ts',
            cwd: tmpDir,
            frame,
            configKey: tmpDir,
            rules: { 'r2/matcherDefault': { options: [{ sibling: true }] } },
            collectFixes: false,
            suggestionsMode: 'off',
          },
          {
            filePath: 'matcher-2.ts',
            cwd: tmpDir,
            frame,
            configKey: tmpDir,
            rules: { 'r2/matcherDefault': { options: [{ sibling: true }] } },
            collectFixes: false,
            suggestionsMode: 'off',
          },
          {
            filePath: 'shared-ref-1.ts',
            cwd: tmpDir,
            frame,
            configKey: tmpDir,
            rules: { 'r2/sharedDefaultRefs': { options: [{ sibling: true }] } },
            collectFixes: false,
            suggestionsMode: 'off',
          },
          {
            filePath: 'shared-ref-2.ts',
            cwd: tmpDir,
            frame,
            configKey: tmpDir,
            rules: { 'r2/sharedDefaultRefs': { options: [{ sibling: true }] } },
            collectFixes: false,
            suggestionsMode: 'off',
          },
        ]),
      );
      for (const r of defaultsRes) {
        expect(r.parseError).toBeUndefined();
        expect(r.ruleErrors).toBeUndefined();
      }
      expect(defaultsRes.map((r) => r.diagnostics[0]?.message)).toEqual([
        'explicit',
        'explicit',
        'true|true',
        'true|true',
        'true|true',
        'true|true',
      ]);

      // 3. P2 #2: Two tasks sharing `rules`:
      //    (a) throwing `settings` getter on task 2 must NOT reject `lintBatch`,
      //    (b) counting `settings` getter on task 2 runs once and delivers `1`,
      //    (c) own `global` getter on a RegExp option is never invoked.
      const sharedBatchRules = { 'r2/readSettingsCount': { options: [] } };
      const throwingGetterTask = {
        filePath: 'throwing-getter.ts',
        cwd: tmpDir,
        frame,
        configKey: tmpDir,
        rules: sharedBatchRules,
        collectFixes: false,
        suggestionsMode: 'off' as const,
      } as LintTask;
      Object.defineProperty(throwingGetterTask, 'settings', {
        get() {
          throw new Error('throwing task settings');
        },
        enumerable: true,
        configurable: true,
      });

      const throwBatchRes = await pool.lintBatch(
        ipcTasks([
          {
            filePath: 'healthy-before-throw.ts',
            cwd: tmpDir,
            frame,
            configKey: tmpDir,
            rules: sharedBatchRules,
            settings: { count: 7 },
            collectFixes: false,
            suggestionsMode: 'off',
          },
          throwingGetterTask,
        ]),
      );
      expect(throwBatchRes[0].parseError).toBeUndefined();
      expect(throwBatchRes[0].diagnostics[0]?.message).toBe('7');
      expect(throwBatchRes[1].parseError).toMatch(
        /postMessage_failed.*throwing task settings/,
      );

      let taskSettingsReads = 0;
      const countingGetterTask = {
        filePath: 'counting-getter.ts',
        cwd: tmpDir,
        frame,
        configKey: tmpDir,
        rules: sharedBatchRules,
        collectFixes: false,
        suggestionsMode: 'off' as const,
      } as LintTask;
      Object.defineProperty(countingGetterTask, 'settings', {
        get() {
          return { count: ++taskSettingsReads };
        },
        enumerable: true,
        configurable: true,
      });

      const countBatchRes = await pool.lintBatch(
        ipcTasks([
          {
            filePath: 'healthy-before-count.ts',
            cwd: tmpDir,
            frame,
            configKey: tmpDir,
            rules: sharedBatchRules,
            settings: { count: 1 },
            collectFixes: false,
            suggestionsMode: 'off',
          },
          countingGetterTask,
        ]),
      );
      expect(taskSettingsReads).toBe(1);
      expect(countBatchRes.map((r) => r.diagnostics[0]?.message)).toEqual([
        '1',
        '1',
      ]);

      let regExpGlobalReads = 0;
      const shadowedGlobalRegExp = /abc/;
      Object.defineProperty(shadowedGlobalRegExp, 'global', {
        get() {
          regExpGlobalReads++;
          return true;
        },
        enumerable: true,
        configurable: true,
      });
      const [regExpRes] = await pool.lintBatch(
        ipcTasks([
          {
            filePath: 'regexp-own-global.ts',
            cwd: tmpDir,
            frame,
            configKey: tmpDir,
            rules: { 'r2/noop': { options: [shadowedGlobalRegExp] } },
            collectFixes: false,
            suggestionsMode: 'off',
          },
        ]),
      );
      expect(regExpRes.parseError).toBeUndefined();
      expect(regExpGlobalReads).toBe(0);

      // 4. P3: Accessor-backed `meta.defaultOptions` advancing module state across files.
      const computedRes = await pool.lintBatch(
        ipcTasks([
          {
            filePath: 'computed-1.ts',
            cwd: tmpDir,
            frame,
            configKey: tmpDir,
            rules: { 'r2/computedDefault': { options: [] } },
            collectFixes: false,
            suggestionsMode: 'off',
          },
          {
            filePath: 'computed-2.ts',
            cwd: tmpDir,
            frame,
            configKey: tmpDir,
            rules: { 'r2/computedDefault': { options: [] } },
            collectFixes: false,
            suggestionsMode: 'off',
          },
        ]),
      );
      expect(computedRes.map((r) => r.diagnostics[0]?.message)).toEqual([
        '0',
        '1',
      ]);

      await pool.shutdown();

      // 5. Ownership contract on 32-file × 1,100-globals batch:
      //    - Go/IPC `createPluginLintHostWithRpc().lintIpc()` inspects the shared
      //      rule option ONCE for the entire 32-file batch (`optionDescriptorReads === 1`)
      //      and performs ZERO descriptor reads across the 32 × 1,100 `globals` maps.
      //    - Public `createPluginLintHost().lint()` preserves whole-task native
      //      structured cloning (`optionDescriptorReads === 0`, `globalsDescriptorReads === 0`).
      const ipcHost = await createPluginLintHostWithRpc(
        [{ configPath, configDirectory: tmpDir }],
        undefined,
        true,
      );
      const publicHost = await createPluginLintHost(
        [{ configPath, configDirectory: tmpDir }],
        undefined,
        true,
      );
      try {
        const trackedOptionObj = { check: true };
        const trackedGlobalsObjects = new Set<object>();
        const files = Array.from({ length: 32 }, (_, idx) => {
          const perFileGlobals: Record<string, 'readonly'> = {};
          for (let g = 0; g < 1100; g++) {
            perFileGlobals[`G_${g}`] = 'readonly';
          }
          trackedGlobalsObjects.add(perFileGlobals);
          return {
            path: `batch-file-${idx}.ts`,
            configKey: tmpDir,
            frameAttachment: 0,
            languageOptions: {
              ecmaVersion: 2024,
              sourceType: 'module',
              globals: perFileGlobals,
            },
            settings: { idx },
          };
        });

        const measureDescriptorReads = async (
          fn: () => ReturnType<typeof publicHost.lint>,
        ) => {
          let optionDescriptorReads = 0;
          let globalsDescriptorReads = 0;
          const origGetOwnPropDesc = Object.getOwnPropertyDescriptor;
          Object.getOwnPropertyDescriptor = ((
            target: unknown,
            prop: PropertyKey,
          ) => {
            if (target === trackedOptionObj) {
              optionDescriptorReads++;
            } else if (
              typeof target === 'object' &&
              target !== null &&
              trackedGlobalsObjects.has(target)
            ) {
              globalsDescriptorReads++;
            }
            return origGetOwnPropDesc(target, prop);
          }) as typeof Object.getOwnPropertyDescriptor;

          try {
            const result = await fn();
            return { result, optionDescriptorReads, globalsDescriptorReads };
          } finally {
            Object.getOwnPropertyDescriptor = origGetOwnPropDesc;
          }
        };

        const ipcRun = await measureDescriptorReads(() =>
          ipcHost.lintIpc(
            {
              cwd: tmpDir,
              collectFixes: false,
              rules: { 'r2/noop': { options: [trackedOptionObj] } },
              files,
            },
            undefined,
            [frame],
          ),
        );
        expect(ipcRun.result.results).toHaveLength(32);
        expect(ipcRun.result.results.every((r) => !r.parseError)).toBe(true);
        expect(ipcRun.optionDescriptorReads).toBe(1);
        expect(ipcRun.globalsDescriptorReads).toBe(0);

        const publicRun = await measureDescriptorReads(() =>
          publicHost.lint(
            {
              cwd: tmpDir,
              collectFixes: false,
              rules: { 'r2/noop': { options: [trackedOptionObj] } },
              files,
            },
            undefined,
            [frame],
          ),
        );
        expect(publicRun.result.results).toHaveLength(32);
        expect(publicRun.result.results.every((r) => !r.parseError)).toBe(true);
        expect(publicRun.optionDescriptorReads).toBe(0);
        expect(publicRun.globalsDescriptorReads).toBe(0);
      } finally {
        await ipcHost.shutdown();
        await publicHost.shutdown();
      }
    } finally {
      await cleanupTempDir(tmpDir);
    }
  });

  test('round-3 review regressions: single-pass lintBatch callback replacement & lazy array getter, nested-getter & writable-mutated plugin defaultOptions, and zero clone/eviction on warm hits or aborted requests', async () => {
    const tmpDir = fs.mkdtempSync(
      path.join(os.tmpdir(), 'rslint-worker-review3-'),
    );
    const pluginPath = path.join(tmpDir, 'plugin.mjs');
    const configPath = path.join(tmpDir, 'rslint.config.mjs');
    try {
      fs.writeFileSync(
        pluginPath,
        `let nestedModeState = 'first';
const nestedGetterDefault = {};
Object.defineProperty(nestedGetterDefault, 'mode', {
  get() {
    return nestedModeState;
  },
  enumerable: true,
});

const writableDefault = { mode: 'first' };

export default {
  meta: { name: 'r3', version: '1.0.0' },
  rules: {
    noop: {
      create() {
        return {};
      },
    },
    echoRuleAndSetting: {
      create(ctx) {
        const tag = ctx.options[0]?.tag ?? 'none';
        const s = ctx.settings?.tag ?? 'none';
        return {
          Program(node) {
            ctx.report({ node, message: ctx.filename + '|' + tag + '|' + s });
          },
        };
      },
    },
    nestedGetterDefaults: {
      meta: {
        defaultOptions: [nestedGetterDefault],
      },
      create(ctx) {
        const mode = ctx.options[0].mode;
        nestedModeState = 'second';
        return {
          Program(node) {
            ctx.report({ node, message: String(mode) });
          },
        };
      },
    },
    writableMutatedDefaults: {
      meta: {
        defaultOptions: [writableDefault],
      },
      create(ctx) {
        const mode = ctx.options[0].mode;
        writableDefault.mode = 'second';
        return {
          Program(node) {
            ctx.report({ node, message: String(mode) });
          },
        };
      },
    },
  },
};
`,
      );
      fs.writeFileSync(
        configPath,
        `import r3 from './plugin.mjs';
export default [{ plugins: { r3 } }];
`,
      );

      const frame = makeEmptyProgramFrame();
      const pool = new WorkerPool({
        configs: [{ configPath, configDirectory: tmpDir }],
        workerCount: 1,
      });
      await pool.init();

      // 1a. P2 #1: Replacing `tasks[1]` from Task 0's synchronous `onTaskDispatched`
      //     callback must run the replacement task's rules (not the original placeholder's).
      const mutableBatch: LintTask[] = [
        {
          filePath: 'first.js',
          cwd: tmpDir,
          frame,
          configKey: tmpDir,
          rules: { 'r3/noop': { options: [] } },
          collectFixes: false,
          suggestionsMode: 'off',
        },
        {
          filePath: 'placeholder.js',
          cwd: tmpDir,
          frame,
          configKey: tmpDir,
          rules: { 'r3/noop': { options: [] } },
          collectFixes: false,
          suggestionsMode: 'off',
        },
      ];
      let replacedSecond = false;
      const replaceRes = await pool.lintBatch(mutableBatch, () => {
        if (!replacedSecond) {
          replacedSecond = true;
          mutableBatch[1] = {
            filePath: 'actual.js',
            cwd: tmpDir,
            frame,
            configKey: tmpDir,
            rules: {
              'r3/echoRuleAndSetting': { options: [{ tag: 'replacement' }] },
            },
            settings: { tag: 'rep-setting' },
            collectFixes: false,
            suggestionsMode: 'off',
          };
        }
      });
      expect(replaceRes[0].diagnostics).toHaveLength(0);
      expect(replaceRes[1].filePath).toBe('actual.js');
      expect(replaceRes[1].diagnostics.map((d) => d.message)).toEqual([
        'actual.js|replacement|rep-setting',
      ]);

      // 1b. P2 #1: Lazy array entry getter on `tasks` is read ONCE, keeping its
      //     filePath, settings, and rule options paired from that single read.
      let lazyReads = 0;
      const lazyTasks = [] as LintTask[];
      Object.defineProperty(lazyTasks, '0', {
        get(): LintTask {
          const n = ++lazyReads;
          return {
            filePath: `lazy-${n}.js`,
            cwd: tmpDir,
            frame,
            configKey: tmpDir,
            rules: {
              'r3/echoRuleAndSetting': { options: [{ tag: `opt-${n}` }] },
            },
            settings: { tag: `set-${n}` },
            collectFixes: false,
            suggestionsMode: 'off',
          };
        },
        enumerable: true,
        configurable: true,
      });
      lazyTasks.length = 1;
      const lazyRes = await pool.lintBatch(lazyTasks);
      expect(lazyReads).toBe(1);
      expect(lazyRes[0].diagnostics.map((d) => d.message)).toEqual([
        'lazy-1.js|opt-1|set-1',
      ]);

      // 2. P2 #2: Nested getter `defaultOptions[0].mode` AND plugin-mutated writable
      //    `defaultOptions[0].mode` both advance `'first'` -> `'second'` across files.
      const nestedGetterRes = await pool.lintBatch(
        ipcTasks([
          {
            filePath: 'ng-1.js',
            cwd: tmpDir,
            frame,
            configKey: tmpDir,
            rules: { 'r3/nestedGetterDefaults': { options: [] } },
            collectFixes: false,
            suggestionsMode: 'off',
          },
          {
            filePath: 'ng-2.js',
            cwd: tmpDir,
            frame,
            configKey: tmpDir,
            rules: { 'r3/nestedGetterDefaults': { options: [] } },
            collectFixes: false,
            suggestionsMode: 'off',
          },
        ]),
      );
      expect(nestedGetterRes.map((r) => r.diagnostics[0]?.message)).toEqual([
        'first',
        'second',
      ]);

      const writableMutatedRes = await pool.lintBatch(
        ipcTasks([
          {
            filePath: 'wm-1.js',
            cwd: tmpDir,
            frame,
            configKey: tmpDir,
            rules: { 'r3/writableMutatedDefaults': { options: [] } },
            collectFixes: false,
            suggestionsMode: 'off',
          },
          {
            filePath: 'wm-2.js',
            cwd: tmpDir,
            frame,
            configKey: tmpDir,
            rules: { 'r3/writableMutatedDefaults': { options: [] } },
            collectFixes: false,
            suggestionsMode: 'off',
          },
        ]),
      );
      expect(writableMutatedRes.map((r) => r.diagnostics[0]?.message)).toEqual([
        'first',
        'second',
      ]);

      await pool.shutdown();

      // 3. P3: Warm IPC cache hits and already-aborted requests visit ZERO objects in
      //    `clonePlainTree`, and 130 distinct already-aborted requests do NOT evict
      //    a previously warm configuration.
      const host = await createPluginLintHostWithRpc(
        [{ configPath, configDirectory: tmpDir }],
        undefined,
        true,
      );
      try {
        const make256OptionObjects = (prefix: string) => {
          const tracked = new Set<object>();
          const arr = Array.from({ length: 256 }, (_, idx) => {
            const item = { id: idx, prefix };
            tracked.add(item);
            return item;
          });
          return { arr, tracked };
        };

        const countObjectKeysOnTracked = async <T>(
          tracked: Set<object>,
          fn: () => Promise<T>,
        ): Promise<{ result: T; copiedCount: number }> => {
          let copiedCount = 0;
          const origKeys = Object.keys;
          Object.keys = ((target: object) => {
            if (tracked.has(target)) {
              copiedCount++;
            }
            return origKeys(target);
          }) as typeof Object.keys;
          try {
            const result = await fn();
            return { result, copiedCount };
          } finally {
            Object.keys = origKeys;
          }
        };

        // Cold request warms `'warm'` configuration (copies the 256 option objects once).
        const coldPayload = make256OptionObjects('warm');
        const coldRun = await countObjectKeysOnTracked(
          coldPayload.tracked,
          () =>
            host.lintIpc(
              {
                cwd: tmpDir,
                collectFixes: false,
                rules: { 'r3/noop': { options: [coldPayload.arr] } },
                files: [
                  {
                    path: 'cold.ts',
                    configKey: tmpDir,
                    frameAttachment: 0,
                  },
                ],
              },
              undefined,
              [frame],
            ),
        );
        expect(coldRun.result.results[0]?.parseError).toBeUndefined();
        expect(coldRun.copiedCount).toBe(256);

        // Warm one-file request with fresh objects matching `'warm'` copies ZERO objects!
        const warmPayload = make256OptionObjects('warm');
        const warmRun = await countObjectKeysOnTracked(
          warmPayload.tracked,
          () =>
            host.lintIpc(
              {
                cwd: tmpDir,
                collectFixes: false,
                rules: { 'r3/noop': { options: [warmPayload.arr] } },
                files: [
                  {
                    path: 'warm-1.ts',
                    configKey: tmpDir,
                    frameAttachment: 0,
                  },
                ],
              },
              undefined,
              [frame],
            ),
        );
        expect(warmRun.result.results[0]?.parseError).toBeUndefined();
        expect(warmRun.copiedCount).toBe(0);

        // Issue 130 distinct already-aborted requests (> HOST_MAX_CONTEXTS = 128):
        // each must copy ZERO objects and must NOT evict `'warm'` from `hostContexts`.
        for (let a = 0; a < HOST_MAX_CONTEXTS + 2; a++) {
          const controller = new AbortController();
          controller.abort();
          const abortedPayload = make256OptionObjects(`aborted-${a}`);
          const abortedRun = await countObjectKeysOnTracked(
            abortedPayload.tracked,
            () =>
              host.lintIpc(
                {
                  cwd: tmpDir,
                  collectFixes: false,
                  rules: { 'r3/noop': { options: [abortedPayload.arr] } },
                  files: [
                    {
                      path: `aborted-${a}.ts`,
                      configKey: tmpDir,
                      frameAttachment: 0,
                    },
                  ],
                },
                controller.signal,
                [frame],
              ),
          );
          expect(abortedRun.result.results[0]?.cancelled).toBe(true);
          expect(abortedRun.copiedCount).toBe(0);
        }

        // Next active request for `'warm'` is STILL warm in `hostContexts` (0 copies)!
        const postAbortWarmPayload = make256OptionObjects('warm');
        const postAbortWarmRun = await countObjectKeysOnTracked(
          postAbortWarmPayload.tracked,
          () =>
            host.lintIpc(
              {
                cwd: tmpDir,
                collectFixes: false,
                rules: { 'r3/noop': { options: [postAbortWarmPayload.arr] } },
                files: [
                  {
                    path: 'warm-after-aborts.ts',
                    configKey: tmpDir,
                    frameAttachment: 0,
                  },
                ],
              },
              undefined,
              [frame],
            ),
        );
        expect(postAbortWarmRun.result.results[0]?.parseError).toBeUndefined();
        expect(postAbortWarmRun.copiedCount).toBe(0);
      } finally {
        await host.shutdown();
      }

      // Also assert directly on the wire message that 130 pre-cancelled requests
      // send 0 worker messages and trigger 0 re-registrations on the next active run.
      const fakeWorker = new FakeWorker([]);
      const { pool: fakePool, slots: fakeSlots } = makePool(fakeWorker);
      const fakeInternals = fakePool as any;
      fakeWorker.onPostMessage = () => {
        const last = fakeWorker.posted.at(-1) as
          | { kind?: string; taskId?: number; request?: { filePath: string } }
          | undefined;
        if (!last) return;
        if (last.kind === 'shutdown') {
          fakeWorker.emit('exit', 0);
          return;
        }
        if (last.kind === 'task' && last.taskId !== undefined) {
          const taskId = last.taskId;
          const filePath = last.request?.filePath ?? '';
          setImmediate(() => {
            fakeWorker.emit('message', {
              kind: 'result',
              taskId,
              result: {
                filePath,
                diagnostics: [],
                fixes: [],
                suggestionsCount: 0,
                cancelled: false,
              },
            });
          });
        }
      };
      fakeInternals.attachOngoingHandlers(fakeSlots[0]);

      await fakePool.lintBatch(
        ipcTasks([
          {
            filePath: 'warm-init.ts',
            cwd: tmpDir,
            frame,
            configKey: tmpDir,
            rules: { 'r3/noop': { options: [{ warmKey: 1 }] } },
            collectFixes: false,
            suggestionsMode: 'off',
          },
        ]),
      );
      expect(fakeWorker.posted).toHaveLength(1);
      expect((fakeWorker.posted[0] as any).registerContext).toBeDefined();
      const warmContextId = (fakeWorker.posted[0] as any).contextId;

      for (let a = 0; a < HOST_MAX_CONTEXTS + 2; a++) {
        const res = await fakePool.lintBatch(
          ipcTasks([
            {
              filePath: `cancel-${a}.ts`,
              cwd: tmpDir,
              frame,
              configKey: tmpDir,
              rules: { 'r3/noop': { options: [{ abortedIdx: a }] } },
              collectFixes: false,
              suggestionsMode: 'off',
            },
          ]),
          (id) => {
            fakePool.cancelTask(id);
          },
        );
        expect(res[0]?.cancelled).toBe(true);
      }
      // Zero worker tasks were sent during all 130 cancelled requests.
      expect(fakeWorker.posted).toHaveLength(1);

      await fakePool.lintBatch(
        ipcTasks([
          {
            filePath: 'warm-again.ts',
            cwd: tmpDir,
            frame,
            configKey: tmpDir,
            rules: { 'r3/noop': { options: [{ warmKey: 1 }] } },
            collectFixes: false,
            suggestionsMode: 'off',
          },
        ]),
      );
      expect(fakeWorker.posted).toHaveLength(2);
      expect((fakeWorker.posted[1] as any).contextId).toBe(warmContextId);
      expect((fakeWorker.posted[1] as any).registerContext).toBeUndefined();
      await fakePool.shutdown();
    } finally {
      await cleanupTempDir(tmpDir);
    }
  });

  test('round-4 review regressions: live caller rule-option mutation while second configKey is queued never poisons hostContexts, frozen defaultOptions preset WeakMap identity, and prototype-inherited defaultOptions on frozen meta', async () => {
    const tmpDirA = fs.mkdtempSync(
      path.join(os.tmpdir(), 'rslint-worker-r4-a-'),
    );
    const tmpDirB = fs.mkdtempSync(
      path.join(os.tmpdir(), 'rslint-worker-r4-b-'),
    );
    try {
      const pluginSource = `const frozenPreset = Object.freeze({ name: 'strict-preset' });
const presetWeakMap = new WeakMap([[frozenPreset, 'preset-ok']]);

const sharedMetaProto = {};
const frozenProtoMeta = Object.freeze(Object.create(sharedMetaProto));

export default {
  meta: { name: 'r4', version: '1.0.0' },
  rules: {
    modeGate: Object.freeze({
      create(ctx) {
        if (ctx.settings?.delayMs) {
          const end = Date.now() + Number(ctx.settings.delayMs);
          while (Date.now() < end) {
            // hold worker so queued sibling observes caller mutation before dispatch
          }
        }
        const mode = ctx.options[0]?.mode;
        return {
          Program(node) {
            if (mode === 'report') {
              ctx.report({ node, message: 'reported' });
            }
          },
        };
      },
    }),
    presetIdentity: Object.freeze({
      meta: Object.freeze({
        defaultOptions: Object.freeze([
          Object.freeze({ preset: frozenPreset, enabled: false }),
        ]),
      }),
      create(ctx) {
        const hit = presetWeakMap.get(ctx.options[0]?.preset) ?? 'miss';
        return {
          Program(node) {
            ctx.report({
              node,
              message: hit + '|' + String(ctx.options[0]?.enabled),
            });
          },
        };
      },
    }),
    inheritedMetaDefaults: Object.freeze({
      meta: frozenProtoMeta,
      create(ctx) {
        const mode = ctx.options[0]?.mode ?? 'none';
        if (!('defaultOptions' in sharedMetaProto)) {
          sharedMetaProto.defaultOptions = [{ mode: 'inherited' }];
        }
        return {
          Program(node) {
            ctx.report({ node, message: mode });
          },
        };
      },
    }),
  },
};
`;
      const configSource = `import r4 from './plugin.mjs';
export default [{ plugins: { r4 } }];
`;
      fs.writeFileSync(path.join(tmpDirA, 'plugin.mjs'), pluginSource);
      fs.writeFileSync(path.join(tmpDirA, 'rslint.config.mjs'), configSource);
      fs.writeFileSync(path.join(tmpDirB, 'plugin.mjs'), pluginSource);
      fs.writeFileSync(path.join(tmpDirB, 'rslint.config.mjs'), configSource);

      const frame = makeEmptyProgramFrame();
      const host = await createPluginLintHostWithRpc(
        [
          {
            configPath: path.join(tmpDirA, 'rslint.config.mjs'),
            configDirectory: tmpDirA,
          },
          {
            configPath: path.join(tmpDirB, 'rslint.config.mjs'),
            configDirectory: tmpDirB,
          },
        ],
        undefined,
        true,
      );
      try {
        // 1. P2 #1: Submit files in config A and config B sharing caller's live option
        //    through public `lint()`. After A is dispatched to the 1 real worker
        //    (while B is still queued), mutate caller's option from 'report' to 'skip'.
        const liveCallerOption = { mode: 'report' };
        const initialPromise = host.lint(
          {
            cwd: tmpDirA,
            collectFixes: false,
            rules: { 'r4/modeGate': { options: [liveCallerOption] } },
            files: [
              {
                path: path.join(tmpDirA, 'a.ts'),
                configKey: tmpDirA,
                frameAttachment: 0,
                settings: { delayMs: 25 },
              },
              {
                path: path.join(tmpDirB, 'b.ts'),
                configKey: tmpDirB,
                frameAttachment: 0,
              },
            ],
          },
          undefined,
          [frame],
        );

        // `kickQueue` already synchronously dispatched File A onto Worker 0 while
        // File B remains queued behind Worker 0's 25ms busy spin.
        liveCallerOption.mode = 'skip';

        const initialRes = await initialPromise;
        expect(initialRes.results[0]?.diagnostics).toHaveLength(1);
        expect(initialRes.results[1]?.diagnostics).toHaveLength(0);

        // Fresh request for config B with `{ mode: 'report' }` must NOT hit a
        // poisoned cache entry — must return 1 diagnostic!
        const freshBRes = await host.lint(
          {
            cwd: tmpDirA,
            collectFixes: false,
            rules: { 'r4/modeGate': { options: [{ mode: 'report' }] } },
            files: [
              {
                path: path.join(tmpDirB, 'b-fresh.ts'),
                configKey: tmpDirB,
                frameAttachment: 0,
              },
            ],
          },
          undefined,
          [frame],
        );
        expect(freshBRes.results[0]?.diagnostics).toHaveLength(1);

        // 2. P2 #2: Frozen `meta` + frozen `defaultOptions` `{ preset, enabled: false }`
        //    with user override `[{ enabled: true }]` preserves `preset` WeakMap identity
        //    across interned `lintIpc` runs (`PreparedRuleSlot`).
        const presetRes = await host.lintIpc(
          {
            cwd: tmpDirA,
            collectFixes: false,
            rules: { 'r4/presetIdentity': { options: [{ enabled: true }] } },
            files: [
              {
                path: path.join(tmpDirA, 'p1.ts'),
                configKey: tmpDirA,
                frameAttachment: 0,
              },
              {
                path: path.join(tmpDirA, 'p2.ts'),
                configKey: tmpDirA,
                frameAttachment: 0,
              },
            ],
          },
          undefined,
          [frame],
        );
        expect(
          presetRes.results.map(
            (r) => (r.diagnostics[0] as { message?: string })?.message,
          ),
        ).toEqual(['preset-ok|true', 'preset-ok|true']);

        // 3. P3: Frozen `meta` inheriting `defaultOptions` added to its prototype after File 1
        //    under interned `lintIpc` (`PreparedRuleSlot`).
        const protoRes = await host.lintIpc(
          {
            cwd: tmpDirA,
            collectFixes: false,
            rules: { 'r4/inheritedMetaDefaults': { options: [] } },
            files: [
              {
                path: path.join(tmpDirA, 'inh-1.ts'),
                configKey: tmpDirA,
                frameAttachment: 0,
              },
              {
                path: path.join(tmpDirA, 'inh-2.ts'),
                configKey: tmpDirA,
                frameAttachment: 0,
              },
            ],
          },
          undefined,
          [frame],
        );
        expect(
          protoRes.results.map(
            (r) => (r.diagnostics[0] as { message?: string })?.message,
          ),
        ).toEqual(['none', 'inherited']);
      } finally {
        await host.shutdown();
      }
    } finally {
      await cleanupTempDir(tmpDirA);
      await cleanupTempDir(tmpDirB);
    }
  });

  test('round-5 review regressions: shared settings/rule-option reference & serialization-order settings getter on public createPluginLintHost, plus 192-file 65-rule preset enumeration contract on public lint vs lintIpc', async () => {
    const tmpDir = fs.mkdtempSync(
      path.join(os.tmpdir(), 'rslint-worker-review5-'),
    );
    const pluginPath = path.join(tmpDir, 'plugin.mjs');
    const configPath = path.join(tmpDir, 'rslint.config.mjs');
    try {
      const noopRuleEntries = Array.from(
        { length: 65 },
        (_, idx) => `    noop_${idx}: { create() { return {}; } },`,
      ).join('\n');
      fs.writeFileSync(
        pluginPath,
        `export default {
  meta: { name: 'check', version: '1.0.0' },
  rules: {
    prepare: {
      create(ctx) {
        if (ctx.settings?.control && typeof ctx.settings.control === 'object') {
          ctx.settings.control.mode = 'report';
        }
        return {};
      },
    },
    gate: {
      create(ctx) {
        const mode = ctx.options[0]?.mode;
        return {
          Program(node) {
            if (mode === 'report') {
              ctx.report({ node, message: 'gated-report' });
            }
          },
        };
      },
    },
${noopRuleEntries}
  },
};
`,
      );
      fs.writeFileSync(
        configPath,
        `import check from './plugin.mjs';
export default [{ plugins: { check } }];
`,
      );

      const frame = makeEmptyProgramFrame();
      const publicHost = await createPluginLintHost(
        [{ configPath, configDirectory: tmpDir }],
        undefined,
        true,
      );
      try {
        const runSingleFile = async (
          rules: Record<string, { options?: unknown[] }>,
          settings: Record<string, unknown>,
        ) => {
          const {
            results: [res],
          } = await publicHost.lint(
            {
              cwd: tmpDir,
              collectFixes: false,
              rules,
              files: [
                {
                  path: path.join(tmpDir, 'file.js'),
                  configKey: tmpDir,
                  frameAttachment: 0,
                  settings,
                },
              ],
            },
            undefined,
            [frame],
          );
          expect(res.parseError).toBeUndefined();
          expect(res.ruleErrors).toBeUndefined();
          return res.diagnostics.map(
            (d) => (d as { message?: string }).message,
          );
        };

        // 1a. P2 #1: Same ordinary object passed to `settings.control` and rule option
        //     through public `createPluginLintHost` preserves whole-task structured-clone
        //     shared reference (`1` diagnostic when shared, `0` when independent, caller untouched).
        for (const isShared of [true, false, true]) {
          const option = { mode: 'skip' };
          const settings = { control: isShared ? option : { mode: 'skip' } };
          const messages = await runSingleFile(
            {
              'check/prepare': {},
              'check/gate': { options: [option] },
            },
            settings,
          );
          expect(messages).toEqual(isShared ? ['gated-report'] : []);
          expect(option.mode).toBe('skip');
        }

        // 1b. P2 #1: Enumerable `settings` getter mutating a rule option during
        //     native `postMessage` serialization runs once before `rules` is cloned.
        const getterMutatedOption = { mode: 'skip' };
        let getterReads = 0;
        const getterSettings: Record<string, unknown> = {
          get current() {
            getterReads++;
            getterMutatedOption.mode = 'report';
            return 'active';
          },
        };
        const getterMessages = await runSingleFile(
          {
            'check/gate': { options: [getterMutatedOption] },
          },
          getterSettings,
        );
        expect(getterReads).toBe(1);
        expect(getterMessages).toEqual(['gated-report']);

        // 2a. P2 #2: 192-file × 65-rule preset batch through public `createPluginLintHost`:
        //     ZERO JavaScript enumerations of the preset's 65 option arrays.
        const presetRules: Record<string, { options: unknown[] }> = {};
        const presetOptionArrays = new Set<object>();
        for (let r = 0; r < 65; r++) {
          const optArr = [{ indent: 2, allow: ['a', 'b'], ruleIdx: r }];
          presetOptionArrays.add(optArr);
          presetRules[`check/noop_${r}`] = { options: optArr };
        }
        const batch192Files = Array.from({ length: 192 }, (_, idx) => ({
          path: path.join(tmpDir, `f-${idx}.js`),
          configKey: tmpDir,
          frameAttachment: 0,
        }));

        const countOptionArrayEnumerations = async <T>(
          targets: Set<object>,
          fn: () => Promise<T>,
        ) => {
          let optionArrayEnumerations = 0;
          const origGetOwnPropertyNames = Object.getOwnPropertyNames;
          Object.getOwnPropertyNames = ((obj: unknown) => {
            if (typeof obj === 'object' && obj !== null && targets.has(obj)) {
              optionArrayEnumerations++;
            }
            return origGetOwnPropertyNames(obj);
          }) as typeof Object.getOwnPropertyNames;
          try {
            const result = await fn();
            return { result, optionArrayEnumerations };
          } finally {
            Object.getOwnPropertyNames = origGetOwnPropertyNames;
          }
        };

        const public192 = await countOptionArrayEnumerations(
          presetOptionArrays,
          () =>
            publicHost.lint(
              {
                cwd: tmpDir,
                collectFixes: false,
                rules: presetRules,
                files: batch192Files,
              },
              undefined,
              [frame],
            ),
        );
        expect(public192.result.results).toHaveLength(192);
        expect(public192.result.results.every((r) => !r.parseError)).toBe(true);
        expect(public192.optionArrayEnumerations).toBe(0);

        // 2b. P2 #2: Same 192-file × 65-rule preset batch through Go/IPC `lintIpc`:
        //     computes the batch rule key ONCE (`65` option arrays visited once per
        //     192-file batch, NOT `192 × 65 = 12,480` times!) and clones 0 objects on warm batches.
        const ipcHost = await createPluginLintHostWithRpc(
          [{ configPath, configDirectory: tmpDir }],
          undefined,
          true,
        );
        try {
          const coldIpc192 = await countOptionArrayEnumerations(
            presetOptionArrays,
            () =>
              ipcHost.lintIpc(
                {
                  cwd: tmpDir,
                  collectFixes: false,
                  rules: presetRules,
                  files: batch192Files,
                },
                undefined,
                [frame],
              ),
          );
          expect(coldIpc192.result.results).toHaveLength(192);
          expect(coldIpc192.result.results.every((r) => !r.parseError)).toBe(
            true,
          );
          expect(coldIpc192.optionArrayEnumerations).toBe(65);

          // Warm IPC batch with freshly decoded JSON-equivalent rule options:
          // still only 1 pass over the 65 option arrays (65, NOT 12,480) and 0 clones!
          const freshDecodedRules: Record<string, { options: unknown[] }> = {};
          const freshOptionArrays = new Set<object>();
          const freshOptionItems = new Set<object>();
          for (let r = 0; r < 65; r++) {
            const item = { indent: 2, allow: ['a', 'b'], ruleIdx: r };
            const optArr = [item];
            freshOptionItems.add(item);
            freshOptionArrays.add(optArr);
            freshDecodedRules[`check/noop_${r}`] = { options: optArr };
          }

          let warmClonedItems = 0;
          const origKeys = Object.keys;
          Object.keys = ((target: object) => {
            if (freshOptionItems.has(target)) {
              warmClonedItems++;
            }
            return origKeys(target);
          }) as typeof Object.keys;
          let warmIpc192;
          try {
            warmIpc192 = await countOptionArrayEnumerations(
              freshOptionArrays,
              () =>
                ipcHost.lintIpc(
                  {
                    cwd: tmpDir,
                    collectFixes: false,
                    rules: freshDecodedRules,
                    files: batch192Files,
                  },
                  undefined,
                  [frame],
                ),
            );
          } finally {
            Object.keys = origKeys;
          }
          expect(warmIpc192.result.results).toHaveLength(192);
          expect(warmIpc192.optionArrayEnumerations).toBe(65);
          expect(warmClonedItems).toBe(0);
        } finally {
          await ipcHost.shutdown();
        }
      } finally {
        await publicHost.shutdown();
      }
    } finally {
      await cleanupTempDir(tmpDir);
    }
  });
});
