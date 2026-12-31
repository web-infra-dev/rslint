import { projectFrame } from '../languages/js/project-frame.js';
import { describe, test, expect, rs, afterEach } from 'rstack/test';
import { EventEmitter } from 'node:events';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { pathToFileURL } from 'node:url';

import { WorkerPool } from '../../../rslint/src/eslint-plugin/worker-pool.js';
import type {
  LintTask,
  WorkerPoolOptions,
} from '../../../rslint/src/eslint-plugin/worker-pool.js';

import { cleanupTempDir } from '../helpers/cleanup-temp-dir.js';
import {
  LOCAL_CONFIG_DIR,
  localConfigs,
  task,
} from './worker-pool-e2e-helpers.js';
import { SKIP_WIN32_NAPI_TEARDOWN } from './win32-napi-teardown.js';
import {
  runPoolScenario,
  formatScenarioFailure,
  POOL_SCENARIO_OUTER_DEADLOCK_SENTINEL_MS,
} from './pool-isolation/harness.js';

class QueueFakeWorker extends EventEmitter {
  readonly posted: unknown[] = [];
  terminateCalls = 0;

  postMessage(message: unknown): void {
    this.posted.push(message);
    if (
      (message as { kind?: string }).kind === 'shutdown' &&
      this.listenerCount('exit') > 0
    ) {
      queueMicrotask(() => this.emit('exit', 0));
    }
  }

  terminate(): Promise<number> {
    this.terminateCalls++;
    queueMicrotask(() => this.emit('exit', 0));
    return Promise.resolve(0);
  }
}

async function controlledPool(options: Partial<WorkerPoolOptions> = {}) {
  const logs: string[] = [];
  const pool = new WorkerPool({
    configs: localConfigs,
    workerCount: 4,
    warmupWorkerCount: 2,
    retryCap: 0,
    ...options,
    onLog: (record) => logs.push(record.text),
  });
  const state = pool as any;
  const starts: Array<{
    id: number;
    worker: QueueFakeWorker;
    ready(): void;
    fail(): void;
  }> = [];
  state.spawnWorker = (id: number) =>
    new Promise((resolve, reject) => {
      const worker = new QueueFakeWorker();
      const slot = {
        id,
        worker,
        ready: true,
        exited: false,
        respawning: false,
        inflight: new Map(),
        crashCount: 0,
        typeSessions: new Set<string>(),
      };
      let settled = false;
      starts.push({
        id,
        worker,
        ready() {
          if (settled) return;
          settled = true;
          state.attachOngoingHandlers(slot);
          resolve(slot);
        },
        fail() {
          if (settled) return;
          settled = true;
          reject(new Error('injected expansion failure'));
        },
      });
    });
  const init = pool.init();
  starts.forEach((start) => start.ready());
  await init;
  const finish = (index: number) => {
    const worker = starts[index].worker;
    let message:
      | {
          kind: string;
          taskId: number;
          request: LintTask;
        }
      | undefined;
    for (let i = worker.posted.length - 1; i >= 0; i--) {
      const candidate = worker.posted[i] as { kind?: string };
      if (candidate?.kind === 'task') {
        message = candidate as typeof message;
        break;
      }
    }
    if (!message) {
      throw new Error(`No posted task message found for worker index ${index}`);
    }
    worker.emit('message', {
      kind: 'result',
      taskId: message.taskId,
      result: {
        filePath: message.request.filePath,
        diagnostics: [],
        fixes: [],
        suggestionsCount: 0,
        cancelled: false,
      },
    });
  };
  const totalOutstanding = () =>
    state.pendingQueue.length +
    state.workers.reduce(
      (sum: number, slot: any) => sum + (slot?.inflight?.size ?? 0),
      0,
    );
  const drain = () => {
    while (totalOutstanding() > 0) {
      const before = totalOutstanding();
      let completed = 0;
      for (const slot of state.workers) {
        if (!slot || slot.inflight.size === 0) continue;
        const startIndex = starts.findIndex((s) => s.worker === slot.worker);
        if (startIndex < 0) {
          throw new Error(
            `Worker slot ${String(slot.id)} has inflight work without a tracked QueueFakeWorker`,
          );
        }
        finish(startIndex);
        completed++;
      }
      if (completed === 0 || totalOutstanding() >= before) {
        throw new Error(
          `Queue stalled with ${state.pendingQueue.length} pending task(s) and ${totalOutstanding() - state.pendingQueue.length} inflight task(s)`,
        );
      }
    }
  };
  const close = async () => {
    const shutdown = pool.shutdown();
    starts.forEach((start) => start.ready());
    await shutdown;
  };
  return { pool, state, starts, finish, drain, close, logs };
}

describe('WorkerPool demand-driven capacity', () => {
  afterEach(() => {
    rs.restoreAllMocks();
  });

  test.each(['owned', 'shared'] as const)(
    'keeps large %s frames parallel within the worker-count limit',
    async (kind) => {
      const h = await controlledPool({ workerCount: 2 });
      const input = (name: string): LintTask => ({
        ...task(name, ''),
        frame:
          kind === 'owned'
            ? new Uint8Array(3 << 20)
            : { lease: 1, offset: 0, length: 3 << 20 },
      });
      try {
        const batch = h.pool.lintBatch([
          input('large-a.ts'),
          input('large-b.ts'),
          input('large-c.ts'),
        ]);
        expect(h.starts.map((s) => s.worker.posted.length)).toEqual([1, 1]);
        h.finish(0);
        expect(h.starts.map((s) => s.worker.posted.length)).toEqual([2, 1]);
        h.finish(1);
        h.finish(0);
        expect((await batch).map((result) => result.filePath)).toEqual([
          'large-a.ts',
          'large-b.ts',
          'large-c.ts',
        ]);
      } finally {
        await h.close();
      }
    },
  );

  test.each([
    [1, 1],
    [2, 2],
    [16, 6],
  ])(
    'available parallelism %i warms one worker and scales adaptively with backlog up to %i',
    async (parallelism, maxWorkers) => {
      rs.spyOn(os, 'availableParallelism').mockReturnValue(parallelism);
      const h = await controlledPool({
        workerCount: undefined,
        warmupWorkerCount: undefined,
      });
      const baseTask = task('item.ts', '');
      const fastTask = (name: string): LintTask => ({
        ...baseTask,
        filePath: name,
      });
      try {
        expect(h.starts).toHaveLength(1);
        // Small batch (< 24 total demand) stays on the single warm worker.
        const small = h.pool.lintBatch(
          Array.from({ length: 16 }, (_, i) => fastTask(`small${i}.ts`)),
        );
        expect(h.starts).toHaveLength(1);

        // Realistic Go 32-file windows within dispatchConcurrency() = 7 (<= 224 total):
        // Window 2 pushes total demand >= 24 -> 2 workers; Window 3 >= 64 -> 3 workers;
        // Window 4 >= 96 -> 4 workers; sustained backlog windows reach 5 and 6 workers.
        const window2 = h.pool.lintBatch(
          Array.from({ length: 32 }, (_, i) => fastTask(`win2-${i}.ts`)),
        );
        expect(h.starts).toHaveLength(Math.min(maxWorkers, 2));

        const window3 = h.pool.lintBatch(
          Array.from({ length: 32 }, (_, i) => fastTask(`win3-${i}.ts`)),
        );
        expect(h.starts).toHaveLength(Math.min(maxWorkers, 3));

        const window4 = h.pool.lintBatch(
          Array.from({ length: 32 }, (_, i) => fastTask(`win4-${i}.ts`)),
        );
        expect(h.starts).toHaveLength(Math.min(maxWorkers, 4));

        const window5 = h.pool.lintBatch(
          Array.from({ length: 32 }, (_, i) => fastTask(`win5-${i}.ts`)),
        );
        expect(h.starts).toHaveLength(Math.min(maxWorkers, 5));

        const window6 = h.pool.lintBatch(
          Array.from({ length: 32 }, (_, i) => fastTask(`win6-${i}.ts`)),
        );
        expect(h.starts).toHaveLength(maxWorkers);

        h.starts.forEach((start) => start.ready());
        await Promise.all([...h.state.startingWorkers]);

        h.drain();
        const batches = await Promise.all([
          small,
          window2,
          window3,
          window4,
          window5,
          window6,
        ]);
        for (const results of batches) {
          expect(results.every((result) => !result.parseError)).toBe(true);
        }
      } finally {
        await h.close();
      }
    },
  );

  test('drain helper fails immediately if tasks remain queued with zero active workers', async () => {
    const h = await controlledPool({ workerCount: 1, warmupWorkerCount: 1 });
    try {
      h.state.workers[0].ready = false;
      const stalled = h.pool.lintBatch([task('stalled.ts', '')]);
      expect(() => h.drain()).toThrow(/Queue stalled with 1 pending task/);
      await h.close();
      expect((await stalled)[0].parseError).toBe('shutdown');
    } finally {
      await h.close();
    }
  });

  test('isolated 16-file batches stay on one worker while five concurrent 1-file batches scale to four', async () => {
    rs.spyOn(os, 'availableParallelism').mockReturnValue(8);
    const h = await controlledPool({
      workerCount: undefined,
      warmupWorkerCount: undefined,
    });
    const baseTask = task('item.ts', '');
    const fastTask = (name: string): LintTask => ({
      ...baseTask,
      filePath: name,
    });
    try {
      expect(h.starts).toHaveLength(1);
      // Repeated isolated small batches (< 24 files) keep using the 1 warm worker.
      for (let wave = 0; wave < 2; wave++) {
        const isolated = h.pool.lintBatch(
          Array.from({ length: 16 }, (_, i) =>
            fastTask(`isolated-${wave}-${i}.ts`),
          ),
        );
        expect(h.starts).toHaveLength(1);
        h.drain();
        expect((await isolated).every((r) => !r.parseError)).toBe(true);
        expect(h.starts).toHaveLength(1);
      }

      // Five concurrent 1-file requests scale the default pool up to 4 sustained workers.
      const concurrent = Array.from({ length: 5 }, (_, i) =>
        h.pool.lintBatch([fastTask(`one-${i}.ts`)]),
      );
      expect(h.starts).toHaveLength(4);
      h.starts.forEach((start) => start.ready());
      await Promise.all([...h.state.startingWorkers]);
      h.drain();
      const settled = await Promise.all(concurrent);
      expect(settled.flat().every((r) => !r.parseError)).toBe(true);
    } finally {
      await h.close();
    }
  });

  test('staggered stream of 40 one-file batches scales across completions up to five workers', async () => {
    rs.spyOn(os, 'availableParallelism').mockReturnValue(8);
    const h = await controlledPool({
      workerCount: undefined,
      warmupWorkerCount: undefined,
    });
    const baseTask = task('item.ts', '');
    const fastTask = (name: string): LintTask => ({
      ...baseTask,
      filePath: name,
    });
    try {
      const totalFiles = 40;
      const maxInFlightWindows = 5;
      let nextIndex = 0;
      const inflightBatches = new Set<Promise<unknown>>();
      const resultsByFile: string[] = [];

      const submitOne = () => {
        const idx = nextIndex++;
        const p = h.pool.lintBatch([fastTask(`opt-${idx}.ts`)]).then((r) => {
          expect(r[0].parseError).toBeUndefined();
          resultsByFile.push(r[0].filePath);
          inflightBatches.delete(p);
        });
        inflightBatches.add(p);
      };

      const finishOneAndSettle = async (startIdx: number) => {
        const before = inflightBatches.size;
        h.finish(startIdx);
        await Promise.race([...inflightBatches]);
        expect(inflightBatches.size).toBe(before - 1);
      };

      // Staggered ramp across completions:
      // 1) Initial 2-file overlap stays on 1 worker (congestion=1).
      submitOne();
      submitOne();
      expect(h.starts).toHaveLength(1);

      // 2) Complete file 0 (file 1 moves onto worker 0) and submit file 2 -> scales 1 -> 2.
      await finishOneAndSettle(0);
      expect(h.starts).toHaveLength(1);
      submitOne();
      expect(h.starts).toHaveLength(2);
      h.starts[1].ready();
      await Promise.all([...h.state.startingWorkers]);

      // 3) Drain one slot, refill so both workers 0 & 1 are busy, queue file 4, complete on worker 1, then submit file 5 -> scales 2 -> 3.
      await finishOneAndSettle(0);
      submitOne();
      submitOne();
      expect(h.starts).toHaveLength(2);
      await finishOneAndSettle(1);
      submitOne();
      expect(h.starts).toHaveLength(3);
      h.starts[2].ready();
      await Promise.all([...h.state.startingWorkers]);

      // 4) Drain one slot, refill so all 3 workers are busy, queue file 7, complete on worker 1, then submit file 8 -> scales 3 -> 4.
      await finishOneAndSettle(0);
      submitOne();
      submitOne();
      expect(h.starts).toHaveLength(3);
      await finishOneAndSettle(1);
      submitOne();
      expect(h.starts).toHaveLength(4);
      h.starts[3].ready();
      await Promise.all([...h.state.startingWorkers]);

      const admitUpToLimit = async () => {
        while (
          nextIndex < totalFiles &&
          inflightBatches.size < maxInFlightWindows
        ) {
          submitOne();
        }
        if (h.state.startingWorkers.size > 0) {
          h.starts.forEach((start) => start.ready());
          await Promise.all([...h.state.startingWorkers]);
        }
      };
      await admitUpToLimit();

      while (nextIndex < totalFiles || inflightBatches.size > 0) {
        let progressed = false;
        for (const slot of h.state.workers) {
          if (!slot || slot.inflight.size === 0) continue;
          const startIdx = h.starts.findIndex((s) => s.worker === slot.worker);
          h.finish(startIdx);
          progressed = true;
          break;
        }
        if (!progressed) {
          throw new Error('40-file stream stalled without inflight work');
        }
        await Promise.race([...inflightBatches]);
        await admitUpToLimit();
      }
      await Promise.all([...inflightBatches]);
      expect(resultsByFile).toHaveLength(40);
      expect(h.starts).toHaveLength(5);
      // Every one of the 5 workers handled tasks in the staggered 40-file stream.
      expect(h.starts.every((s) => s.worker.posted.length > 0)).toBe(true);
    } finally {
      await h.close();
    }
  });

  test.each([3, 1])(
    'transient restart failure after a warm worker crash recovers on subsequent batches (retryCap=%i)',
    async (retryCap) => {
      rs.spyOn(os, 'availableParallelism').mockReturnValue(8);
      const h = await controlledPool({
        workerCount: undefined,
        warmupWorkerCount: undefined,
        retryCap,
      });
      const baseTask = task('item.ts', '');
      const fastTask = (name: string): LintTask => ({
        ...baseTask,
        filePath: name,
      });
      try {
        expect(h.starts).toHaveLength(1);
        const crashedBatch = h.pool.lintBatch([
          fastTask('crash.ts'),
          fastTask('stranded.ts'),
        ]);
        // Warm worker crashes; its immediate respawn fails transiently.
        // Retries stay bounded within crashedBatch (no extra starts spawned).
        h.starts[0].worker.emit('exit', 1);
        expect(h.starts).toHaveLength(2);
        h.starts[1].fail();
        const crashedResults = await crashedBatch;
        expect(crashedResults[0].parseError).toMatch(/^worker_crashed/);
        expect(crashedResults[1].parseError).toBe('pool_degraded');
        expect(h.starts).toHaveLength(2);

        // Fault clears: the next three batches recover and complete cleanly.
        for (let b = 0; b < 3; b++) {
          const nextBatch = h.pool.lintBatch([
            fastTask(`ok-${b}-a.ts`),
            fastTask(`ok-${b}-b.ts`),
          ]);
          const latest = h.starts.at(-1)!;
          latest.ready();
          await Promise.all([...h.state.startingWorkers, ...h.state.respawns]);
          h.drain();
          const res = await nextBatch;
          expect(res.every((r) => !r.parseError)).toBe(true);
        }

        // Recovered pool scales up to all non-retired slots (6 when slot 0
        // remained within retryCap=3, 5 when slot 0 exhausted retryCap=1).
        const burst = Array.from({ length: 7 }, (_, i) =>
          h.pool.lintBatch([fastTask(`scale-${i}.ts`)]),
        );
        h.starts.forEach((start) => start.ready());
        await Promise.all([...h.state.startingWorkers]);
        expect(h.state.workers.filter((w: any) => w.ready)).toHaveLength(
          retryCap > 1 ? 6 : 5,
        );
        h.drain();
        const burstResults = await Promise.all(burst);
        expect(burstResults.flat().every((r) => !r.parseError)).toBe(true);
      } finally {
        await h.close();
      }
    },
  );

  test('persistent restart failure bounds recovery probes to one per batch until budgets exhaust', async () => {
    rs.spyOn(os, 'availableParallelism').mockReturnValue(8);
    const h = await controlledPool({
      workerCount: undefined,
      warmupWorkerCount: undefined,
      retryCap: 1,
    });
    try {
      // Initial warm worker (starts[0]) crashes; respawn try 1/1 (starts[1])
      // fails and exhausts slot 0's retryCap=1 budget.
      const initial = h.pool.lintBatch([task('initial.ts', '')]);
      h.starts[0].worker.emit('exit', 1);
      h.starts[1].fail();
      expect((await initial)[0].parseError).toMatch(/^worker_crashed/);
      await Promise.allSettled([...h.state.respawns]);
      expect(h.starts).toHaveLength(2);

      // The 5 unallocated spare slots each get 1 probe: each batch probes AT
      // MOST 1 worker before draining as pool_degraded.
      for (let probe = 1; probe <= 5; probe++) {
        const batch = h.pool.lintBatch(
          Array.from({ length: 10 }, (_, i) => task(`p${probe}-${i}.ts`, '')),
        );
        expect(h.starts).toHaveLength(2 + probe);
        h.starts.at(-1)!.fail();
        const res = await batch;
        expect(res.every((r) => r.parseError === 'pool_degraded')).toBe(true);
      }

      // Budget exhausted: subsequent batches drain synchronously without spawning.
      const exhausted = await h.pool.lintBatch([task('after.ts', '')]);
      expect(exhausted[0].parseError).toBe('pool_degraded');
      expect(h.starts).toHaveLength(7);
    } finally {
      await h.close();
    }
  });

  test.each([0, 1, 3])(
    'single crashed worker under persistent init failure never exceeds retryCap (%i) across batches',
    async (retryCap) => {
      const h = await controlledPool({
        workerCount: 1,
        warmupWorkerCount: 1,
        retryCap,
      });
      try {
        expect(h.starts).toHaveLength(1);
        const first = h.pool.lintBatch([
          task('crash.ts', ''),
          task('queued.ts', ''),
        ]);
        h.starts[0].worker.emit('exit', 1);
        if (retryCap > 0) {
          expect(h.starts).toHaveLength(2);
          h.starts[1].fail();
        }
        const firstRes = await first;
        await Promise.allSettled([...h.state.respawns]);
        expect(firstRes[0].parseError).toMatch(/^worker_crashed/);
        expect(firstRes[1].parseError).toBe('pool_degraded');

        for (let wave = 0; wave < retryCap + 2; wave++) {
          const before = h.starts.length;
          const batch = h.pool.lintBatch([
            task(`wave-${wave}-a.ts`, ''),
            task(`wave-${wave}-b.ts`, ''),
          ]);
          if (h.starts.length > before) {
            expect(h.starts).toHaveLength(before + 1);
            h.starts.at(-1)!.fail();
          }
          const res = await batch;
          await Promise.allSettled([...h.state.respawns]);
          expect(res.every((r) => r.parseError === 'pool_degraded')).toBe(true);
        }

        // Total worker starts = 1 initial worker + exactly retryCap replacements.
        expect(h.starts).toHaveLength(1 + retryCap);
        const tryLogs = h.logs
          .map((line) => /\btry \d+\/\d+\b/.exec(line)?.[0])
          .filter((entry): entry is string => entry !== undefined);
        expect(tryLogs).toEqual(
          Array.from(
            { length: retryCap },
            (_, idx) => `try ${idx + 1}/${retryCap}`,
          ),
        );
      } finally {
        await h.close();
      }
    },
  );

  test('later batch arriving while a prior crashed batch respawn is still in flight recovers when that respawn rejects', async () => {
    rs.spyOn(os, 'availableParallelism').mockReturnValue(8);
    const h = await controlledPool({
      workerCount: undefined,
      warmupWorkerCount: undefined,
      retryCap: 3,
    });
    const baseTask = task('item.ts', '');
    const fastTask = (name: string): LintTask => ({
      ...baseTask,
      filePath: name,
    });
    try {
      // Part 1: 1-file Batch 0 crashes slot 0 and resolves immediately on 'exit'
      // while starts[1] (respawn try 1/3) is still booting. 1-file Batch 1
      // arrives mid-respawn (queued=1, reserved by starts[1] -> no new spawn yet).
      const batch0 = h.pool.lintBatch([fastTask('crash.ts')]);
      h.starts[0].worker.emit('exit', 1);
      expect((await batch0)[0].parseError).toMatch(/^worker_crashed/);
      expect(h.starts).toHaveLength(2);

      const batch1 = h.pool.lintBatch([fastTask('mid-respawn.ts')]);
      expect(h.starts).toHaveLength(2);
      h.starts[1].fail();
      await Promise.resolve();
      // Batch 1 arrived after Batch 0's respawn started, so it gets its own
      // recovery probe (starts[2]) instead of draining as pool_degraded.
      expect(h.starts).toHaveLength(3);
      h.starts[2].ready();
      await Promise.all([...h.state.respawns]);
      h.drain();
      expect((await batch1)[0].parseError).toBeUndefined();

      // Part 2: Crash again + fail respawn (starts[3] fails) so growthDisabled=true,
      // then send 5 concurrent 1-file batches: probe starts[4] boots first, then
      // accumulated congestion scales the pool to the 4-worker sustained target.
      const crash2 = h.pool.lintBatch([fastTask('crash2.ts')]);
      h.starts[2].worker.emit('exit', 1);
      expect((await crash2)[0].parseError).toMatch(/^worker_crashed/);
      h.starts[3].fail();
      await Promise.allSettled([...h.state.respawns]);
      expect(h.starts).toHaveLength(4);

      const burst = Array.from({ length: 5 }, (_, i) =>
        h.pool.lintBatch([fastTask(`burst-${i}.ts`)]),
      );
      // Only 1 recovery probe (starts[4]) runs until the pool proves healthy.
      expect(h.starts).toHaveLength(5);
      h.starts[4].ready();
      await Promise.all([...h.state.startingWorkers]);
      // Once starts[4] comes online, accumulated congestion starts 3 more spare
      // workers to reach the 4-worker sustained target despite retired slot 0.
      expect(h.starts).toHaveLength(8);
      h.starts.forEach((start) => start.ready());
      await Promise.all([...h.state.startingWorkers]);
      h.drain();
      const burstResults = await Promise.all(burst);
      expect(burstResults.flat().every((r) => !r.parseError)).toBe(true);
    } finally {
      await h.close();
    }
  });

  test('out-of-order wave rejection drains as pool_degraded without spawning extra sequential probes', async () => {
    rs.spyOn(os, 'availableParallelism').mockReturnValue(8);
    const baseTask = task('item.ts', '');
    const fastTask = (name: string): LintTask => ({
      ...baseTask,
      filePath: name,
    });

    // Case 1: Wave 2 expansion + crash respawn reject before Wave 1 expansion.
    const h1 = await controlledPool({
      workerCount: undefined,
      warmupWorkerCount: undefined,
      retryCap: 1,
    });
    try {
      const wave1 = h1.pool.lintBatch(
        Array.from({ length: 32 }, (_, i) => fastTask(`w1-${i}.ts`)),
      );
      expect(h1.starts).toHaveLength(2);
      const wave2 = h1.pool.lintBatch(
        Array.from({ length: 32 }, (_, i) => fastTask(`w2-${i}.ts`)),
      );
      h1.starts[0].worker.emit('exit', 1);
      expect(h1.starts).toHaveLength(4);

      h1.starts[2].fail();
      h1.starts[3].fail();
      await Promise.allSettled([...h1.state.respawns]);
      expect(h1.starts).toHaveLength(4);

      h1.starts[1].fail();
      const [res1, res2] = await Promise.all([wave1, wave2]);
      expect(res1[0].parseError).toMatch(/^worker_crashed/);
      expect(res1.slice(1).every((r) => r.parseError === 'pool_degraded')).toBe(
        true,
      );
      expect(res2.every((r) => r.parseError === 'pool_degraded')).toBe(true);
      expect(h1.starts).toHaveLength(4);
    } finally {
      await h1.close();
    }

    // Case 2: Wave 2 expansion rejects before Wave 1 crash respawn.
    const h2 = await controlledPool({
      workerCount: undefined,
      warmupWorkerCount: undefined,
      retryCap: 2,
    });
    try {
      const wave1 = h2.pool.lintBatch([
        fastTask('r1-0.ts'),
        fastTask('r1-1.ts'),
      ]);
      h2.starts[0].worker.emit('exit', 1);
      expect(h2.starts).toHaveLength(2);

      const wave2 = h2.pool.lintBatch(
        Array.from({ length: 32 }, (_, i) => fastTask(`r2-${i}.ts`)),
      );
      expect(h2.starts).toHaveLength(3);

      h2.starts[2].fail();
      await Promise.allSettled([...h2.state.startingWorkers]);
      expect(h2.starts).toHaveLength(3);

      h2.starts[1].fail();
      const [res1, res2] = await Promise.all([wave1, wave2]);
      expect(res1[0].parseError).toMatch(/^worker_crashed/);
      expect(res1[1].parseError).toBe('pool_degraded');
      expect(res2.every((r) => r.parseError === 'pool_degraded')).toBe(true);
      expect(h2.starts).toHaveLength(3);
    } finally {
      await h2.close();
    }
  });

  test.each([3, 1])(
    'concurrent 5-batch burst on a degraded pool drains after one failed probe without chaining and preserves budget for later batches (retryCap=%i)',
    async (retryCap) => {
      rs.spyOn(os, 'availableParallelism').mockReturnValue(8);
      const h = await controlledPool({
        workerCount: undefined,
        warmupWorkerCount: undefined,
        retryCap,
      });
      const baseTask = task('item.ts', '');
      const fastTask = (name: string): LintTask => ({
        ...baseTask,
        filePath: name,
      });
      try {
        const initial = h.pool.lintBatch([fastTask('crash.ts')]);
        h.starts[0].worker.emit('exit', 1);
        expect((await initial)[0].parseError).toMatch(/^worker_crashed/);
        h.starts[1].fail();
        await Promise.allSettled([...h.state.respawns]);
        expect(h.starts).toHaveLength(2);

        const burst = Array.from({ length: 5 }, (_, i) =>
          h.pool.lintBatch([fastTask(`burst-${i}.ts`)]),
        );
        expect(h.starts).toHaveLength(3);

        h.starts[2].fail();
        const burstResults = await Promise.all(burst);
        await Promise.allSettled([
          ...h.state.startingWorkers,
          ...h.state.respawns,
        ]);
        expect(
          burstResults.flat().every((r) => r.parseError === 'pool_degraded'),
        ).toBe(true);
        expect(h.starts).toHaveLength(3);

        const after = h.pool.lintBatch([fastTask('after-burst.ts')]);
        expect(h.starts).toHaveLength(4);
        h.starts[3].ready();
        await Promise.all([...h.state.startingWorkers, ...h.state.respawns]);
        h.drain();
        expect((await after)[0].parseError).toBeUndefined();
      } finally {
        await h.close();
      }
    },
  );

  test.each([
    {
      label: 'fixed',
      workerCount: 4,
      warmupWorkerCount: 2,
      retryCap: 3,
      expectedReady: 4,
      expectedStarts: 7,
    },
    {
      label: 'adaptive-revive',
      workerCount: undefined,
      warmupWorkerCount: 2,
      retryCap: 3,
      expectedReady: 6,
      expectedStarts: 9,
    },
    {
      label: 'adaptive-spare-cap2',
      workerCount: undefined,
      warmupWorkerCount: 2,
      retryCap: 2,
      expectedReady: 5,
      expectedStarts: 8,
    },
    {
      label: 'adaptive-spare',
      workerCount: undefined,
      warmupWorkerCount: 2,
      retryCap: 1,
      expectedReady: 5,
      expectedStarts: 8,
    },
  ])(
    'transient restart failure with a surviving worker retries one failed slot on a later large batch and scales within remaining slot budgets ($label)',
    async ({
      workerCount,
      warmupWorkerCount,
      retryCap,
      expectedReady,
      expectedStarts,
    }) => {
      rs.spyOn(os, 'availableParallelism').mockReturnValue(8);
      const h = await controlledPool({
        workerCount,
        warmupWorkerCount,
        retryCap,
      });
      const baseTask = task('item.ts', '');
      const fastTask = (name: string): LintTask => ({
        ...baseTask,
        filePath: name,
      });
      try {
        expect(h.starts).toHaveLength(2);
        // One warm worker crashes and its replacement fails once; the surviving
        // worker completes its file and remains healthy.
        const firstBatch = h.pool.lintBatch([
          fastTask('crash.ts'),
          fastTask('survive.ts'),
        ]);
        h.starts[0].worker.emit('exit', 1);
        expect(h.starts).toHaveLength(3);
        h.starts[2].fail();
        await Promise.allSettled([...h.state.respawns]);
        h.finish(1);
        const firstResults = await firstBatch;
        expect(firstResults[0].parseError).toMatch(/^worker_crashed/);
        expect(firstResults[1].parseError).toBeUndefined();
        expect(h.starts).toHaveLength(3);

        // If the next busy wave's single retry probe also fails, no second probe
        // chains in that wave while the surviving worker drains the batch.
        const stillFaulty = h.pool.lintBatch(
          Array.from({ length: 24 }, (_, i) => fastTask(`faulty-${i}.ts`)),
        );
        expect(h.starts).toHaveLength(4);
        // Surviving worker keeps draining files while the single probe boots.
        h.finish(1);
        h.finish(1);
        expect(h.starts).toHaveLength(4);
        h.starts[3].fail();
        await Promise.allSettled([
          ...h.state.startingWorkers,
          ...h.state.respawns,
        ]);
        h.drain();
        expect((await stillFaulty).every((r) => !r.parseError)).toBe(true);
        expect(h.starts).toHaveLength(4);

        // Fault clears: a later 230-file batch probes one failed/spare slot while
        // the healthy worker continues processing files (leaving 228 >= 224 demand),
        // then scales up to all non-retired slots (6 when slot 0 remained within
        // retryCap=3, 5 when slot 0 exhausted retryCap<=2 and retired permanently).
        const busy230 = h.pool.lintBatch(
          Array.from({ length: 230 }, (_, i) => fastTask(`busy230-${i}.ts`)),
        );
        expect(h.starts).toHaveLength(5);
        // Surviving worker completes files while the single probe is still booting.
        h.finish(1);
        h.finish(1);
        expect(h.starts).toHaveLength(5);

        h.starts[4].ready();
        await Promise.all([...h.state.startingWorkers, ...h.state.respawns]);
        expect(h.starts).toHaveLength(expectedStarts);
        h.starts.forEach((s) => s.ready());
        await Promise.all([...h.state.startingWorkers, ...h.state.respawns]);
        expect(h.state.workers.filter((w: any) => w.ready)).toHaveLength(
          expectedReady,
        );

        h.drain();
        const results230 = await busy230;
        expect(results230).toHaveLength(230);
        expect(results230.every((r) => !r.parseError)).toBe(true);
      } finally {
        await h.close();
      }
    },
  );

  test.each(['immediate-respawn-fails', 'all-spawns-succeed'] as const)(
    'workers crashing on every task stay strictly bounded across 20 batches and settle into terminal pool_degraded (%s)',
    async (mode) => {
      rs.spyOn(os, 'availableParallelism').mockReturnValue(8);
      const retryCap = 1;
      const h = await controlledPool({
        workerCount: undefined,
        warmupWorkerCount: 1,
        retryCap,
      });
      const baseTask = task('item.ts', '');
      const fastTask = (name: string): LintTask => ({
        ...baseTask,
        filePath: name,
      });
      const wiredCrashers = new WeakSet<QueueFakeWorker>();
      const directRespawnStarts = new WeakSet<object>();
      const wireCrashOnTask = (entryToWire: {
        id: number;
        worker: QueueFakeWorker;
      }) => {
        const w = entryToWire.worker;
        if (wiredCrashers.has(w)) return;
        wiredCrashers.add(w);
        const origPost = w.postMessage.bind(w);
        w.postMessage = (message: unknown) => {
          origPost(message);
          if ((message as { kind?: string }).kind === 'task') {
            queueMicrotask(() => {
              const beforeExitStarts = h.starts.length;
              w.emit('exit', 1);
              for (let i = beforeExitStarts; i < h.starts.length; i++) {
                if (h.starts[i].id === entryToWire.id) {
                  directRespawnStarts.add(h.starts[i]);
                }
              }
            });
          }
        };
      };
      wireCrashOnTask(h.starts[0]);

      try {
        const outcomes: string[] = [];
        for (let b = 0; b < 24; b++) {
          const startsBefore = h.starts.length;
          const batchPromise = h.pool.lintBatch([fastTask(`loop-${b}.ts`)]);

          // Drive any newly triggered starts/respawns for this batch until settled.
          let settled = false;
          void batchPromise.then(() => {
            settled = true;
          });
          for (let step = 0; step < 20 && !settled; step++) {
            for (let idx = startsBefore; idx < h.starts.length; idx++) {
              const entry = h.starts[idx];
              wireCrashOnTask(entry);
              // In 'immediate-respawn-fails', fail direct crash respawns and let
              // recovery probes / normal expansions boot ready, exercising the
              // revive-after-failed-respawn transition.
              if (
                mode === 'immediate-respawn-fails' &&
                directRespawnStarts.has(entry)
              ) {
                entry.fail();
              } else {
                entry.ready();
              }
            }
            await Promise.resolve();
            await Promise.resolve();
          }

          const [res] = await batchPromise;
          await Promise.allSettled([
            ...h.state.startingWorkers,
            ...h.state.respawns,
          ]);
          outcomes.push(res.parseError ?? 'ok');
        }

        // Strict upper bound: 6 slots * (1 initial + retryCap replacements) = 12.
        const maxAllowedSpawns = 6 * (1 + retryCap);
        expect(h.starts.length).toBeLessThanOrEqual(maxAllowedSpawns);
        expect(h.state.workers.filter((w: any) => w.ready)).toHaveLength(0);

        // Once all 6 slots retire, subsequent batches resolve immediately as
        // pool_degraded with zero additional worker spawns.
        expect(outcomes.slice(-8).every((o) => o === 'pool_degraded')).toBe(
          true,
        );
        const finalSpawns = h.starts.length;
        for (let extra = 0; extra < 5; extra++) {
          const res = await h.pool.lintBatch([fastTask(`after-${extra}.ts`)]);
          expect(res[0].parseError).toBe('pool_degraded');
          expect(h.starts).toHaveLength(finalSpawns);
        }
      } finally {
        await h.close();
      }
    },
  );

  test('recomputes worker target from remaining demand when a replacement becomes ready instead of spawning idle workers for a nearly finished burst', async () => {
    rs.spyOn(os, 'availableParallelism').mockReturnValue(8);
    const baseTask = task('item.ts', '');
    const fastTask = (name: string): LintTask => ({
      ...baseTask,
      filePath: name,
    });

    // Case 1: Three 32-file requests (96 files) where surviving worker finishes
    // 92 of 96 files while crashed sibling's replacement is starting -> 0 extra
    // workers spawn when the replacement becomes ready (2 live workers total).
    const h = await controlledPool({
      workerCount: undefined,
      warmupWorkerCount: 2,
      retryCap: 3,
    });
    try {
      expect(h.starts).toHaveLength(2);
      const initBatch = h.pool.lintBatch([
        fastTask('crash.ts'),
        fastTask('survive.ts'),
      ]);
      h.starts[0].worker.emit('exit', 1);
      expect(h.starts).toHaveLength(3);
      h.starts[2].fail();
      await Promise.allSettled([...h.state.respawns]);
      h.finish(1);
      await initBatch;
      expect(h.starts).toHaveLength(3);

      const win1 = h.pool.lintBatch(
        Array.from({ length: 32 }, (_, i) => fastTask(`go-w1-${i}.ts`)),
      );
      const win2 = h.pool.lintBatch(
        Array.from({ length: 32 }, (_, i) => fastTask(`go-w2-${i}.ts`)),
      );
      const win3 = h.pool.lintBatch(
        Array.from({ length: 32 }, (_, i) => fastTask(`go-w3-${i}.ts`)),
      );
      expect(h.starts).toHaveLength(4);

      // Surviving worker 1 finishes 92 of the 96 files while starts[3] boots,
      // leaving only 4 files remaining.
      for (let i = 0; i < 92; i++) {
        h.finish(1);
      }
      expect(h.starts).toHaveLength(4);

      // Replacement becomes ready: no extra workers are started for the 4 left.
      h.starts[3].ready();
      await Promise.all([...h.state.startingWorkers, ...h.state.respawns]);
      expect(h.starts).toHaveLength(4);
      expect(h.state.startingWorkers.size).toBe(0);
      expect(h.state.workers.filter((w: any) => w.ready)).toHaveLength(2);

      h.drain();
      const settled = await Promise.all([win1, win2, win3]);
      expect(settled.flat()).toHaveLength(96);
      expect(settled.flat().every((r) => !r.parseError)).toBe(true);
      expect(h.starts).toHaveLength(4);
      expect(h.state.workers.filter((w: any) => w.ready)).toHaveLength(2);
    } finally {
      await h.close();
    }

    // Case 2: Five 20-file requests (100 files, congestedBatchArrivals=4) where
    // surviving worker finishes 96 of 100 files (leaving 4 in the final batch)
    // before replacement becomes ready -> reassesses congestion and spawns 0 extra.
    const h2 = await controlledPool({
      workerCount: undefined,
      warmupWorkerCount: 2,
      retryCap: 3,
    });
    try {
      const initBatch = h2.pool.lintBatch([
        fastTask('crash.ts'),
        fastTask('survive.ts'),
      ]);
      h2.starts[0].worker.emit('exit', 1);
      h2.starts[2].fail();
      await Promise.allSettled([...h2.state.respawns]);
      h2.finish(1);
      await initBatch;

      const windows = Array.from({ length: 5 }, (_, w) =>
        h2.pool.lintBatch(
          Array.from({ length: 20 }, (_, i) => fastTask(`w${w}-${i}.ts`)),
        ),
      );
      expect(h2.starts).toHaveLength(4);

      for (let i = 0; i < 96; i++) {
        h2.finish(1);
      }
      h2.starts[3].ready();
      await Promise.all([...h2.state.startingWorkers, ...h2.state.respawns]);
      expect(h2.starts).toHaveLength(4);
      expect(h2.state.workers.filter((w: any) => w.ready)).toHaveLength(2);

      h2.drain();
      const settled2 = await Promise.all(windows);
      expect(settled2.flat()).toHaveLength(100);
      expect(settled2.flat().every((r) => !r.parseError)).toBe(true);
      expect(h2.state.workers.filter((w: any) => w.ready)).toHaveLength(2);
    } finally {
      await h2.close();
    }
  });

  async function poolWithPendingReplacement() {
    rs.spyOn(os, 'availableParallelism').mockReturnValue(8);
    const baseTask = task('item.ts', '');
    const fastTask = (name: string): LintTask => ({
      ...baseTask,
      filePath: name,
    });
    const h = await controlledPool({
      workerCount: undefined,
      warmupWorkerCount: 2,
      retryCap: 3,
    });
    try {
      const initBatch = h.pool.lintBatch([
        fastTask('crash.ts'),
        fastTask('survive.ts'),
      ]);
      h.starts[0].worker.emit('exit', 1);
      h.starts[2].fail();
      await Promise.allSettled([...h.state.respawns]);
      h.finish(1);
      await initBatch;
      return { h, baseTask, fastTask };
    } catch (err) {
      await h.close();
      throw err;
    }
  }

  test.each([
    'two-requests-only',
    'three-cancelled-between',
    'three-withdrawn-after-second',
  ] as const)(
    'excludes fully withdrawn batches from worker growth at recovery (%s)',
    async (arm) => {
      const { h, baseTask, fastTask } = await poolWithPendingReplacement();
      try {
        // First request (32 files) starts replacement worker starts[3], held at startup.
        const firstRequest = h.pool.lintBatch(
          Array.from({ length: 32 }, (_, i) => fastTask(`req1-${i}.ts`)),
        );
        expect(h.starts).toHaveLength(4);

        const cancelledBatches: Array<Promise<Awaited<typeof firstRequest>>> =
          [];
        const cancelledIds: number[] = [];
        if (arm !== 'two-requests-only') {
          for (let b = 0; b < 3; b++) {
            const useRetire = arm === 'three-withdrawn-after-second' && b === 1;
            cancelledBatches.push(
              h.pool.lintBatch(
                Array.from({ length: 2 }, (_, i) => {
                  const filePath = `withdrawn-${b}-${i}.ts`;
                  return {
                    ...baseTask,
                    filePath,
                    ...(useRetire
                      ? {
                          typeServices: {
                            session: 'withdrawn-session',
                            binding: {
                              generation: 1,
                              sourceFileName: filePath,
                            },
                          },
                        }
                      : {}),
                  };
                }),
                (id) => {
                  if (!useRetire) cancelledIds.push(id);
                },
              ),
            );
          }
          if (arm === 'three-cancelled-between') {
            for (const id of cancelledIds) {
              expect(h.pool.cancelTask(id)).toBe(true);
            }
          }
        }

        // Second request with remaining work (5 files -> 32 + 5 = 37 files total).
        const secondRequest = h.pool.lintBatch(
          Array.from({ length: 5 }, (_, i) => fastTask(`req2-${i}.ts`)),
        );

        if (arm === 'three-withdrawn-after-second') {
          for (const id of cancelledIds) {
            expect(h.pool.cancelTask(id)).toBe(true);
          }
          h.pool.retireTypeServices(['withdrawn-session']);
        }

        // Surviving worker finishes 31 of 32 files: 1 running + 5 queued remain.
        for (let i = 0; i < 31; i++) {
          h.finish(1);
        }
        const startsBeforeRecovery = h.starts.length;

        // Let the held replacement worker become ready: 0 extra workers start
        // and 2 workers remain live in every arm.
        h.starts[3].ready();
        await Promise.all([...h.state.startingWorkers, ...h.state.respawns]);
        expect(h.starts.length - startsBeforeRecovery).toBe(0);
        expect(h.state.workers.filter((w: any) => w.ready)).toHaveLength(2);

        h.drain();
        const [res1, res2, withdrawn] = await Promise.all([
          firstRequest,
          secondRequest,
          Promise.all(cancelledBatches),
        ]);
        const completed = [...res1, ...res2];
        expect(completed).toHaveLength(37);
        expect(completed.every((r) => !r.cancelled && !r.parseError)).toBe(
          true,
        );
        if (arm !== 'two-requests-only') {
          expect(withdrawn.flat()).toHaveLength(6);
          expect(withdrawn.flat().every((r) => r.cancelled)).toBe(true);
        }
        expect(h.starts.length - startsBeforeRecovery).toBe(0);
        expect(h.state.workers.filter((w: any) => w.ready)).toHaveLength(2);
      } finally {
        await h.close();
      }
    },
  );

  test.each([
    'baseline',
    'three-cancelled-after-reserved-batch',
    'reserved-batch-cancelled-before-remaining',
  ] as const)(
    'excludes withdrawn batches when a queued batch fits inside a starting replacement reservation (%s)',
    async (arm) => {
      const { h, fastTask } = await poolWithPendingReplacement();
      try {
        // First request (32 files) starts replacement starts[3]; finish 31 so 1 is running and 0 queued.
        const r1 = h.pool.lintBatch(
          Array.from({ length: 32 }, (_, i) => fastTask(`r1-${i}.ts`)),
        );
        for (let i = 0; i < 31; i++) h.finish(1);

        const cancelledBatches: Array<Promise<Awaited<typeof r1>>> = [];
        const cancelledIds: number[] = [];

        if (arm === 'reserved-batch-cancelled-before-remaining') {
          cancelledBatches.push(
            h.pool.lintBatch([fastTask('c0.ts')], (id) =>
              cancelledIds.push(id),
            ),
          );
        }

        // r2 (1 file) fits inside starts[3]'s reservation when not displaced.
        const r2 = h.pool.lintBatch([fastTask('r2.ts')]);

        if (arm === 'three-cancelled-after-reserved-batch') {
          for (let b = 0; b < 3; b++) {
            cancelledBatches.push(
              h.pool.lintBatch(
                [fastTask(`c-${b}-0.ts`), fastTask(`c-${b}-1.ts`)],
                (id) => cancelledIds.push(id),
              ),
            );
          }
          for (const id of cancelledIds) {
            expect(h.pool.cancelTask(id)).toBe(true);
          }
        }

        const r3 = h.pool.lintBatch([fastTask('r3-0.ts'), fastTask('r3-1.ts')]);
        const r4 = h.pool.lintBatch([fastTask('r4-0.ts'), fastTask('r4-1.ts')]);

        if (arm === 'reserved-batch-cancelled-before-remaining') {
          for (const id of cancelledIds) {
            expect(h.pool.cancelTask(id)).toBe(true);
          }
        }

        const startsBeforeRecovery = h.starts.length;
        h.starts[3].ready();
        await Promise.all([...h.state.startingWorkers, ...h.state.respawns]);
        expect(h.starts.length - startsBeforeRecovery).toBe(0);
        expect(h.state.workers.filter((w: any) => w.ready)).toHaveLength(2);

        h.drain();
        const [res1, res2, res3, res4, withdrawn] = await Promise.all([
          r1,
          r2,
          r3,
          r4,
          Promise.all(cancelledBatches),
        ]);
        const completed = [...res1, ...res2, ...res3, ...res4];
        expect(completed).toHaveLength(37);
        expect(completed.every((r) => !r.cancelled && !r.parseError)).toBe(
          true,
        );
        expect(withdrawn.flat().every((r) => r.cancelled)).toBe(true);
      } finally {
        await h.close();
      }
    },
  );

  test.each(['without-cancelled-reserved', 'with-cancelled-reserved'] as const)(
    'preserves congestion growth for multi-file batches when an earlier reserved request is cancelled (%s)',
    async (arm) => {
      const { h, fastTask } = await poolWithPendingReplacement();
      try {
        const r1 = h.pool.lintBatch(
          Array.from({ length: 32 }, (_, i) => fastTask(`r1-${i}.ts`)),
        );
        for (let i = 0; i < 31; i++) h.finish(1);

        let cancelledBatch: Promise<Awaited<typeof r1>> | undefined;
        let cancelledId = -1;
        if (arm === 'with-cancelled-reserved') {
          cancelledBatch = h.pool.lintBatch([fastTask('c0.ts')], (id) => {
            cancelledId = id;
          });
        }

        const b1 = h.pool.lintBatch([fastTask('b1-0.ts'), fastTask('b1-1.ts')]);
        const b2 = h.pool.lintBatch([fastTask('b2-0.ts'), fastTask('b2-1.ts')]);
        const b3 = h.pool.lintBatch([fastTask('b3-0.ts'), fastTask('b3-1.ts')]);

        if (arm === 'with-cancelled-reserved') {
          expect(h.pool.cancelTask(cancelledId)).toBe(true);
        }

        h.starts[3].ready();
        await Promise.all([...h.state.respawns]);
        // Replacement becoming ready triggers expansion to a 3rd worker; mark it ready too.
        expect(h.starts).toHaveLength(5);
        h.starts[4].ready();
        await Promise.all([...h.state.startingWorkers]);
        expect(h.state.workers.filter((w: any) => w.ready)).toHaveLength(3);

        h.drain();
        const [res1, resB1, resB2, resB3, resCancelled] = await Promise.all([
          r1,
          b1,
          b2,
          b3,
          cancelledBatch ?? Promise.resolve([]),
        ]);
        const completed = [...res1, ...resB1, ...resB2, ...resB3];
        expect(completed).toHaveLength(38);
        expect(completed.every((r) => !r.cancelled && !r.parseError)).toBe(
          true,
        );
        if (arm === 'with-cancelled-reserved') {
          expect(resCancelled).toHaveLength(1);
          expect(resCancelled[0].cancelled).toBe(true);
        }
      } finally {
        await h.close();
      }
    },
  );

  test.each([
    'cancel-running-before-submissions',
    'cancel-running-after-submissions',
  ] as const)(
    'cancelling an already-running file preserves later small-batch congestion demand at recovery (%s)',
    async (arm) => {
      const { h, fastTask } = await poolWithPendingReplacement();
      try {
        // 32-file r1 with 30 finished leaves 1 running on starts[1] and 1 queued in pendingQueue.
        const r1Ids: number[] = [];
        const r1 = h.pool.lintBatch(
          Array.from({ length: 32 }, (_, i) => fastTask(`r1-${i}.ts`)),
          (id) => r1Ids.push(id),
        );
        for (let i = 0; i < 30; i++) {
          h.finish(1);
        }
        expect(h.state.pendingQueue).toHaveLength(1);

        if (arm === 'cancel-running-before-submissions') {
          expect(h.pool.cancelTask(r1Ids[30])).toBe(true);
        }

        const b1 = h.pool.lintBatch([fastTask('b1-0.ts')]);
        const b2 = h.pool.lintBatch([fastTask('b2-0.ts'), fastTask('b2-1.ts')]);
        const b3 = h.pool.lintBatch([fastTask('b3-0.ts'), fastTask('b3-1.ts')]);

        if (arm === 'cancel-running-after-submissions') {
          expect(h.pool.cancelTask(r1Ids[30])).toBe(true);
        }

        // Both arms reach recovery with 6 queued files (r1-31 + 5 from b1..b3)
        // and expand to 3 live workers (+1 worker at recovery).
        expect(h.state.pendingQueue).toHaveLength(6);
        const startsBeforeRecovery = h.starts.length;
        h.starts[3].ready();
        await Promise.all([...h.state.respawns]);
        expect(h.starts.length - startsBeforeRecovery).toBe(1);
        h.starts[4].ready();
        await Promise.all([...h.state.startingWorkers]);
        expect(h.state.workers.filter((w: any) => w.ready)).toHaveLength(3);

        // Settle the cooperatively cancelled running file on starts[1] so all 3
        // live workers participate in draining the remaining queued files.
        h.starts[1].worker.emit('message', {
          kind: 'result',
          taskId: r1Ids[30],
          result: {
            filePath: 'r1-30.ts',
            diagnostics: [],
            fixes: [],
            suggestionsCount: 0,
            cancelled: true,
          },
        });

        h.drain();
        const [res1, resB1, resB2, resB3] = await Promise.all([r1, b1, b2, b3]);
        const all = [...res1, ...resB1, ...resB2, ...resB3];
        expect(all).toHaveLength(37);
        expect(res1[30].cancelled).toBe(true);
        expect(all.filter((r) => !r.cancelled && !r.parseError)).toHaveLength(
          36,
        );
      } finally {
        await h.close();
      }
    },
  );

  test('bulk retireTypeServices and shutdown across 1,200 overlapping one-file batches avoid per-task active-wave scans', async () => {
    rs.spyOn(os, 'availableParallelism').mockReturnValue(8);
    const baseTask = task('item.ts', '');
    const typedTask = (name: string, session: string): LintTask => ({
      ...baseTask,
      filePath: name,
      typeServices: {
        session,
        binding: { generation: 1, sourceFileName: name },
      },
    });

    const countWaveValueVisits = (map: Map<unknown, unknown>) => {
      let visits = 0;
      const origValues = map.values.bind(map);
      map.values = function* (): MapIterator<unknown> {
        for (const v of origValues()) {
          visits++;
          yield v;
        }
        return undefined;
      };
      return {
        get visits() {
          return visits;
        },
        reset() {
          visits = 0;
        },
      };
    };

    // Part 1: Bulk retireTypeServices over 1,200 overlapping 1-file batches (plus 2 kept batches).
    const h1 = await controlledPool({
      workerCount: undefined,
      warmupWorkerCount: 1,
    });
    try {
      const firstIds: number[] = [];
      const retiredBatches: Array<ReturnType<typeof h1.pool.lintBatch>> = [];
      retiredBatches.push(
        h1.pool.lintBatch([typedTask('ret-0.ts', 'retire-me')], (id) =>
          firstIds.push(id),
        ),
      );
      const keptBatch1 = h1.pool.lintBatch([typedTask('keep-0.ts', 'keep-me')]);
      for (let i = 1; i < 1_200; i++) {
        retiredBatches.push(
          h1.pool.lintBatch([typedTask(`ret-${i}.ts`, 'retire-me')]),
        );
      }
      const keptBatch2 = h1.pool.lintBatch([typedTask('keep-1.ts', 'keep-me')]);

      const counter1 = countWaveValueVisits(h1.state.activeWaveCounts);
      h1.pool.retireTypeServices(['retire-me']);
      const keptBatch3 = h1.pool.lintBatch([typedTask('keep-2.ts', 'keep-me')]);
      expect(counter1.visits).toBeLessThanOrEqual(10);

      h1.starts[0].worker.emit('message', {
        kind: 'result',
        taskId: firstIds[0],
        result: {
          filePath: 'ret-0.ts',
          diagnostics: [],
          fixes: [],
          suggestionsCount: 0,
          cancelled: true,
        },
      });
      h1.starts.forEach((s) => s.ready());
      await Promise.all([...h1.state.startingWorkers]);
      h1.drain();

      const retiredResults = (await Promise.all(retiredBatches)).flat();
      expect(retiredResults).toHaveLength(1_200);
      expect(retiredResults.every((r) => r.cancelled)).toBe(true);
      const keptResults = (
        await Promise.all([keptBatch1, keptBatch2, keptBatch3])
      ).flat();
      expect(keptResults).toHaveLength(3);
      expect(keptResults.every((r) => !r.cancelled && !r.parseError)).toBe(
        true,
      );
    } finally {
      await h1.close();
    }

    // Part 2: Bulk shutdown over 1,200 overlapping 1-file batches.
    const h2 = await controlledPool({
      workerCount: 1,
      warmupWorkerCount: 1,
    });
    try {
      const batches = Array.from({ length: 1_200 }, (_, i) =>
        h2.pool.lintBatch([{ ...baseTask, filePath: `shut-${i}.ts` }]),
      );
      const counter2 = countWaveValueVisits(h2.state.activeWaveCounts);
      await h2.pool.shutdown();
      expect(counter2.visits).toBeLessThanOrEqual(10);
      const settled = (await Promise.all(batches)).flat();
      expect(settled).toHaveLength(1_200);
      expect(settled.every((r) => r.parseError === 'shutdown')).toBe(true);
    } finally {
      await h2.close();
    }

    // Part 3: Retiring all overlapping batches resets congestion tracking while idle.
    for (const workerCount of [undefined, 1] as const) {
      const h3 = await controlledPool({
        workerCount,
        warmupWorkerCount: 1,
      });
      try {
        let inflightId = -1;
        const b1 = h3.pool.lintBatch(
          Array.from({ length: 500 }, (_, i) =>
            typedTask(`idle-a-${i}.ts`, 'shared-session'),
          ),
          (id) => {
            if (inflightId === -1) inflightId = id;
          },
        );
        const b2 = h3.pool.lintBatch(
          Array.from({ length: 500 }, (_, i) =>
            typedTask(`idle-b-${i}.ts`, 'shared-session'),
          ),
        );
        h3.pool.retireTypeServices(['shared-session']);
        h3.starts[0].worker.emit('message', {
          kind: 'result',
          taskId: inflightId,
          result: {
            filePath: 'idle-a-0.ts',
            diagnostics: [],
            fixes: [],
            suggestionsCount: 0,
            cancelled: true,
          },
        });
        const settled = (await Promise.all([b1, b2])).flat();
        expect(settled).toHaveLength(1_000);
        expect(settled.every((r) => r.cancelled)).toBe(true);
        expect(h3.state.activeWaveCounts.size).toBe(0);
        expect(h3.state.congestionTracker.size).toBe(0);
      } finally {
        await h3.close();
      }
    }

    // Part 4: Replacing oldest queued 1-file requests repeatedly avoids full-batch sweeps.
    for (const workerCount of [undefined, 1] as const) {
      const h4 = await controlledPool({
        workerCount,
        warmupWorkerCount: 1,
      });
      try {
        const running = h4.pool.lintBatch([
          { ...baseTask, filePath: 'busy.ts' },
        ]);
        const queuedIds: number[] = [];
        const allPromises: Array<ReturnType<typeof h4.pool.lintBatch>> = [
          running,
        ];
        for (let i = 0; i < 400; i++) {
          allPromises.push(
            h4.pool.lintBatch([{ ...baseTask, filePath: `q-${i}.ts` }], (id) =>
              queuedIds.push(id),
            ),
          );
        }
        const counter4 = countWaveValueVisits(h4.state.activeWaveCounts);
        for (let i = 0; i < 600; i++) {
          const oldest = queuedIds.shift()!;
          expect(h4.pool.cancelTask(oldest)).toBe(true);
          allPromises.push(
            h4.pool.lintBatch(
              [{ ...baseTask, filePath: `rep-${i}.ts` }],
              (id) => queuedIds.push(id),
            ),
          );
        }
        expect(counter4.visits).toBeLessThanOrEqual(20);
        h4.starts.forEach((s) => s.ready());
        await Promise.all([...h4.state.startingWorkers]);
        h4.drain();
        const settled = (await Promise.all(allPromises)).flat();
        expect(settled.filter((r) => r.cancelled)).toHaveLength(600);
        expect(
          settled.filter((r) => !r.cancelled && !r.parseError),
        ).toHaveLength(401);
      } finally {
        await h4.close();
      }
    }

    // Part 5: Steady-state busy stream compacts completed congestion measurements without retaining history.
    const h5 = await controlledPool({
      workerCount: undefined,
      warmupWorkerCount: 1,
    });
    try {
      const inFlightPromises: Array<ReturnType<typeof h5.pool.lintBatch>> = [];
      for (let i = 0; i < 8; i++) {
        inFlightPromises.push(
          h5.pool.lintBatch([{ ...baseTask, filePath: `stream-${i}.ts` }]),
        );
      }
      h5.starts.forEach((s) => s.ready());
      await Promise.all([...h5.state.startingWorkers]);
      expect(h5.state.workers.filter((w: any) => w.ready)).toHaveLength(6);

      let workerCursor = 0;
      for (let i = 8; i < 4_000; i++) {
        h5.finish(workerCursor);
        workerCursor = (workerCursor + 1) % 6;
        inFlightPromises.push(
          h5.pool.lintBatch([{ ...baseTask, filePath: `stream-${i}.ts` }]),
        );
      }
      expect(h5.state.activeWaveCounts.size).toBeLessThanOrEqual(8);
      expect(h5.state.congestionTracker.retainedSlots).toBeLessThanOrEqual(64);
      expect(h5.state.congestionTracker.byteLength).toBeLessThanOrEqual(1_024);

      h5.drain();
      const settled5 = (await Promise.all(inFlightPromises)).flat();
      expect(settled5).toHaveLength(4_000);
      expect(settled5.every((r) => !r.cancelled && !r.parseError)).toBe(true);
      expect(h5.state.congestionTracker.hasState).toBe(false);
    } finally {
      await h5.close();
    }

    // Part 6: One long-running file on worker 0 does not prevent compacting later completed records.
    for (const slowStart of [
      'dispatched-immediately',
      'after-one-measurement',
    ] as const) {
      const h6 = await controlledPool({
        workerCount: undefined,
        warmupWorkerCount: 1,
      });
      try {
        const fastPromises: Array<ReturnType<typeof h6.pool.lintBatch>> = [];
        let slowPromise: ReturnType<typeof h6.pool.lintBatch>;
        if (slowStart === 'dispatched-immediately') {
          slowPromise = h6.pool.lintBatch([
            { ...baseTask, filePath: 'slow.ts' },
          ]);
        } else {
          fastPromises.push(
            h6.pool.lintBatch([{ ...baseTask, filePath: 'pre-0.ts' }]),
          );
          slowPromise = h6.pool.lintBatch([
            { ...baseTask, filePath: 'slow.ts' },
          ]);
          // Finish pre-0 on worker 0 so slow.ts shifts onto worker 0 after 1 measurement ([0, 1)).
          h6.finish(0);
          fastPromises.push(
            h6.pool.lintBatch([{ ...baseTask, filePath: 'pre-1.ts' }]),
          );
        }

        while (fastPromises.length < 7) {
          fastPromises.push(
            h6.pool.lintBatch([
              { ...baseTask, filePath: `fast-init-${fastPromises.length}.ts` },
            ]),
          );
        }
        h6.starts.forEach((s) => s.ready());
        await Promise.all([...h6.state.startingWorkers]);
        expect(h6.state.workers.filter((w: any) => w.ready)).toHaveLength(6);

        let fastWorker = 1;
        for (let i = fastPromises.length; i < 4_000; i++) {
          h6.finish(fastWorker);
          fastWorker = fastWorker === 5 ? 1 : fastWorker + 1;
          fastPromises.push(
            h6.pool.lintBatch([{ ...baseTask, filePath: `fast-${i}.ts` }]),
          );
          if (i === 2_000) {
            expect(
              h6.state.congestionTracker.retainedSlots,
            ).toBeLessThanOrEqual(64);
          }
        }
        // Drain only workers 1..5 so all fast files finish while slow.ts stays running on worker 0.
        while (
          h6.state.pendingQueue.length > 0 ||
          [1, 2, 3, 4, 5].some((idx) => h6.state.workers[idx].inflight.size > 0)
        ) {
          let progressed = false;
          for (const idx of [1, 2, 3, 4, 5]) {
            if (h6.state.workers[idx].inflight.size > 0) {
              h6.finish(idx);
              progressed = true;
            }
          }
          if (!progressed) break;
        }
        const settledFast = (await Promise.all(fastPromises)).flat();
        expect(settledFast).toHaveLength(4_000);
        expect(settledFast.every((r) => !r.cancelled && !r.parseError)).toBe(
          true,
        );
        expect(h6.state.pendingQueue).toHaveLength(0);
        expect(h6.state.workers[0].inflight.size).toBe(1);
        expect(h6.state.congestionTracker.retainedSlots).toBe(
          slowStart === 'dispatched-immediately' ? 0 : 1,
        );
        expect(h6.state.congestionTracker.byteLength).toBeLessThanOrEqual(512);

        h6.finish(0);
        const settledSlow = await slowPromise;
        expect(settledSlow[0].parseError).toBeUndefined();
        expect(h6.state.congestionTracker.hasState).toBe(false);
      } finally {
        await h6.close();
      }
    }

    // Part 7: Cancelled requests behind one waiting queued file automatically compact cleared slots.
    const h7 = await controlledPool({
      workerCount: undefined,
      warmupWorkerCount: 1,
    });
    try {
      const persistentPromises: Array<ReturnType<typeof h7.pool.lintBatch>> =
        [];
      for (let i = 0; i < 7; i++) {
        persistentPromises.push(
          h7.pool.lintBatch([{ ...baseTask, filePath: `persistent-${i}.ts` }]),
        );
      }
      h7.starts.forEach((s) => s.ready());
      await Promise.all([...h7.state.startingWorkers]);
      expect(h7.state.workers.filter((w: any) => w.ready)).toHaveLength(6);
      expect(h7.state.pendingQueue).toHaveLength(1);

      const cancelledEditPromises: Array<ReturnType<typeof h7.pool.lintBatch>> =
        [];
      const initialRetained = h7.state.congestionTracker.retainedSlots;
      let prevRetained = initialRetained;
      let grewAboveInitial = false;
      let sawAutoCompactionDrop = false;
      for (let i = 0; i < 4_000; i++) {
        let editId = -1;
        cancelledEditPromises.push(
          h7.pool.lintBatch([{ ...baseTask, filePath: 'edit.ts' }], (id) => {
            editId = id;
          }),
        );
        expect(h7.pool.cancelTask(editId)).toBe(true);
        const curRetained = h7.state.congestionTracker.retainedSlots;
        expect(curRetained).toBeLessThan(64);
        expect(h7.state.congestionTracker.byteLength).toBeLessThanOrEqual(
          1_536,
        );
        if (grewAboveInitial && curRetained < prevRetained) {
          sawAutoCompactionDrop = true;
          expect(curRetained).toBeLessThanOrEqual(7);
          expect(h7.state.congestionTracker.byteLength).toBeLessThanOrEqual(
            384,
          );
        }
        if (curRetained > initialRetained) {
          grewAboveInitial = true;
        }
        prevRetained = curRetained;
      }
      expect(h7.state.pendingQueue).toHaveLength(1);
      expect(sawAutoCompactionDrop).toBe(true);

      const settledCancelledEdits = (
        await Promise.all(cancelledEditPromises)
      ).flat();
      expect(settledCancelledEdits).toHaveLength(4_000);
      expect(settledCancelledEdits.every((r) => r.cancelled)).toBe(true);

      h7.drain();
      const settledPersistent = (await Promise.all(persistentPromises)).flat();
      expect(settledPersistent).toHaveLength(7);
      expect(
        settledPersistent.every((r) => !r.cancelled && !r.parseError),
      ).toBe(true);
      expect(h7.state.congestionTracker.hasState).toBe(false);
    } finally {
      await h7.close();
    }
  });

  test.each(['individual-cancel', 'bulk-retire'] as const)(
    'withdrawing 96 queued session files applies all adjustments before compaction (%s)',
    async (mode) => {
      rs.spyOn(os, 'availableParallelism').mockReturnValue(8);
      const baseTask = task('item.ts', '');
      const typedTask = (name: string, session: string): LintTask => ({
        ...baseTask,
        filePath: name,
        typeServices: {
          session,
          binding: { generation: 1, sourceFileName: name },
        },
      });
      const h = await controlledPool({
        workerCount: undefined,
        warmupWorkerCount: 1,
      });
      try {
        let initialRunningId = -1;
        const initPromise = h.pool.lintBatch(
          [{ ...baseTask, filePath: 'cancelled-running.ts' }],
          (id) => {
            initialRunningId = id;
          },
        );
        // Trigger expansion workers (starts[1]..starts[5]) via expiring session batches,
        // after cancelling the running file on worker 0 so worker 0 remains occupied mid-cancel.
        const expiringIds: number[] = [];
        const expiringPromises: Array<ReturnType<typeof h.pool.lintBatch>> = [];
        for (let i = 0; i < 4; i++) {
          expiringPromises.push(
            h.pool.lintBatch([typedTask(`exp-${i}.ts`, 'expiring')], (id) =>
              expiringIds.push(id),
            ),
          );
        }
        expect(h.starts).toHaveLength(4);
        expect(h.pool.cancelTask(initialRunningId)).toBe(true);

        for (let i = 4; i < 96; i++) {
          expiringPromises.push(
            h.pool.lintBatch([typedTask(`exp-${i}.ts`, 'expiring')], (id) =>
              expiringIds.push(id),
            ),
          );
        }

        // Queue 7 requests containing 8 files to keep (5 fit in starts[1..5] reservations + 3 overflow across 2 batches).
        const keptPromises = [
          h.pool.lintBatch([typedTask('keep-0.ts', 'keep')]),
          h.pool.lintBatch([typedTask('keep-1.ts', 'keep')]),
          h.pool.lintBatch([typedTask('keep-2.ts', 'keep')]),
          h.pool.lintBatch([typedTask('keep-3.ts', 'keep')]),
          h.pool.lintBatch([typedTask('keep-4.ts', 'keep')]),
          h.pool.lintBatch([typedTask('keep-5.ts', 'keep')]),
          h.pool.lintBatch([
            typedTask('keep-6a.ts', 'keep'),
            typedTask('keep-6b.ts', 'keep'),
          ]),
        ];
        expect(h.state.congestionTracker.retainedSlots).toBeGreaterThanOrEqual(
          64,
        );

        if (mode === 'individual-cancel') {
          for (const id of expiringIds) {
            expect(h.pool.cancelTask(id)).toBe(true);
          }
        } else {
          h.pool.retireTypeServices(['expiring']);
        }
        expect(h.state.congestedBatchArrivals).toBe(2);
        expect(h.state.congestionTracker.retainedSlots).toBeLessThanOrEqual(
          mode === 'bulk-retire' ? 8 : 32,
        );

        // Fail one pending expansion worker (starts[1]) and ready the remaining four (starts[2..5]) + finish cancelled-running.
        h.starts[1].fail();
        h.starts[2].ready();
        h.starts[3].ready();
        h.starts[4].ready();
        h.starts[5].ready();
        await Promise.allSettled([...h.state.startingWorkers]);
        h.starts[0].worker.emit('message', {
          kind: 'result',
          taskId: initialRunningId,
          result: {
            filePath: 'cancelled-running.ts',
            diagnostics: [],
            fixes: [],
            suggestionsCount: 0,
            cancelled: true,
          },
        });

        expect(h.starts).toHaveLength(6);
        expect(h.state.workers.filter((w: any) => w.ready)).toHaveLength(5);

        h.drain();
        const [initRes, expRes, keptRes] = await Promise.all([
          initPromise,
          Promise.all(expiringPromises),
          Promise.all(keptPromises),
        ]);
        expect(initRes[0].cancelled).toBe(true);
        expect(expRes.flat()).toHaveLength(96);
        expect(expRes.flat().every((r) => r.cancelled)).toBe(true);
        expect(keptRes.flat()).toHaveLength(8);
        expect(keptRes.flat().every((r) => !r.cancelled && !r.parseError)).toBe(
          true,
        );
      } finally {
        await h.close();
      }
    },
  );

  test.each(['cancel-before-next', 'cancel-after-next'] as const)(
    'cancelling a queued file enqueued after a nested epoch-resetting submission adjusts the active epoch (%s)',
    async (arm) => {
      rs.spyOn(os, 'availableParallelism').mockReturnValue(8);
      const baseTask = task('item.ts', '');
      const fastTask = (name: string): LintTask => ({
        ...baseTask,
        filePath: name,
      });
      const h = await controlledPool({
        workerCount: undefined,
        warmupWorkerCount: 1,
      });
      try {
        const outerIds: number[] = [];
        let innerPromise!: ReturnType<typeof h.pool.lintBatch>;
        const outerPromise = h.pool.lintBatch(
          [fastTask('outer-0.ts'), fastTask('outer-1.ts')],
          (id) => {
            outerIds.push(id);
            if (outerIds.length === 1) {
              expect(h.pool.cancelTask(id)).toBe(true);
              innerPromise = h.pool.lintBatch(
                Array.from({ length: 24 }, (_, i) => fastTask(`inner-${i}.ts`)),
              );
            }
          },
        );
        // Drain 23 of the 24 inner tasks on worker 0: 1 running on worker 0,
        // worker 1 still starting (1 reservation), and outer-1.ts is the 1 queued file.
        for (let i = 0; i < 23; i++) {
          h.finish(0);
        }
        expect(h.starts).toHaveLength(2);

        if (arm === 'cancel-before-next') {
          expect(h.pool.cancelTask(outerIds[1])).toBe(true);
        }
        const nextOne = h.pool.lintBatch([fastTask('next-0.ts')]);
        if (arm === 'cancel-after-next') {
          expect(h.pool.cancelTask(outerIds[1])).toBe(true);
        }
        const finalTwo = h.pool.lintBatch([
          fastTask('final-0.ts'),
          fastTask('final-1.ts'),
        ]);

        expect(h.starts).toHaveLength(2);
        h.starts[1].ready();
        await Promise.all([...h.state.startingWorkers]);
        expect(h.starts).toHaveLength(2);
        expect(h.state.workers.filter((w: any) => w.ready)).toHaveLength(2);

        h.drain();
        const [outerRes, innerRes, nextRes, finalRes] = await Promise.all([
          outerPromise,
          innerPromise,
          nextOne,
          finalTwo,
        ]);
        expect(outerRes.every((r) => r.cancelled)).toBe(true);
        const ok = [...innerRes, ...nextRes, ...finalRes];
        expect(ok).toHaveLength(27);
        expect(ok.every((r) => !r.cancelled && !r.parseError)).toBe(true);
      } finally {
        await h.close();
      }
    },
  );

  test.each(['sequential', 'chained-dispatch', 'fanout-dispatch'] as const)(
    'submitting overlapping batches from onTaskDispatched reaches the same concurrency as sequential submission (%s)',
    async (mode) => {
      rs.spyOn(os, 'availableParallelism').mockReturnValue(8);
      const h = await controlledPool({
        workerCount: undefined,
        warmupWorkerCount: 1,
      });
      try {
        const files = ['f0.ts', 'f1.ts', 'f2.ts', 'f3.ts', 'f4.ts'];
        const tasksByBatch = files.map((filePath, idx) => [
          task(filePath, `const x${idx} = ${idx}; debugger;\n`),
        ]);
        const batchPromises: Array<ReturnType<typeof h.pool.lintBatch>> =
          new Array(files.length);

        if (mode === 'sequential') {
          for (let i = 0; i < tasksByBatch.length; i++) {
            batchPromises[i] = h.pool.lintBatch(tasksByBatch[i]);
          }
        } else if (mode === 'chained-dispatch') {
          const submitFrom = (index: number) => {
            batchPromises[index] = h.pool.lintBatch(
              tasksByBatch[index],
              index + 1 < tasksByBatch.length
                ? () => submitFrom(index + 1)
                : undefined,
            );
          };
          submitFrom(0);
        } else {
          batchPromises[0] = h.pool.lintBatch(tasksByBatch[0], () => {
            for (let i = 1; i < tasksByBatch.length; i++) {
              batchPromises[i] = h.pool.lintBatch(tasksByBatch[i]);
            }
          });
        }

        expect(h.starts).toHaveLength(4);
        for (let i = 1; i < h.starts.length; i++) {
          h.starts[i].ready();
        }
        await Promise.all([...h.state.startingWorkers]);
        expect(h.state.workers.filter((w: any) => w.ready)).toHaveLength(4);

        h.drain();
        const settled = await Promise.all(batchPromises);
        expect(settled.flat().map((r) => r.filePath)).toEqual(files);
        expect(settled.flat().every((r) => !r.cancelled && !r.parseError)).toBe(
          true,
        );
      } finally {
        await h.close();
      }
    },
  );

  test('mid-batch onTaskDispatched cancellation preserves active wave recovery and re-entrant lintBatch leaves no stale waves', async () => {
    rs.spyOn(os, 'availableParallelism').mockReturnValue(8);
    const baseTask = task('item.ts', '');
    const fastTask = (name: string): LintTask => ({
      ...baseTask,
      filePath: name,
    });

    // Part 1: Degraded pool with 1 revivable slot recovers on [keep.ts, cancel.ts]
    // when onTaskDispatched cancels the second file mid-enqueue.
    const h = await controlledPool({
      workerCount: undefined,
      warmupWorkerCount: 1,
      retryCap: 2,
    });
    try {
      const crashed = h.pool.lintBatch([fastTask('crash.ts')]);
      h.starts[0].worker.emit('exit', 1);
      h.starts[1].fail();
      expect((await crashed)[0].parseError).toMatch(/^worker_crashed/);
      await Promise.allSettled([...h.state.respawns]);

      let index = 0;
      const mixed = h.pool.lintBatch(
        [fastTask('keep.ts'), fastTask('cancel.ts')],
        (id) => {
          if (index++ === 1) {
            h.pool.cancelTask(id);
          }
        },
      );
      expect(h.starts).toHaveLength(3);
      h.starts[2].ready();
      await Promise.all([...h.state.respawns]);
      h.drain();
      const mixedRes = await mixed;
      expect(mixedRes[0].parseError).toBeUndefined();
      expect(mixedRes[0].cancelled).toBe(false);
      expect(mixedRes[1].cancelled).toBe(true);
    } finally {
      await h.close();
    }

    // Part 2: Re-entrant lintBatch inside onTaskDispatched with synchronous
    // postMessage failure settles cleanly without leaking wave state.
    const h2 = await controlledPool({
      workerCount: undefined,
      warmupWorkerCount: 1,
    });
    try {
      const origPost = h2.starts[0].worker.postMessage.bind(
        h2.starts[0].worker,
      );
      let failNextTask = true;
      h2.starts[0].worker.postMessage = (message: unknown) => {
        if (failNextTask && (message as { kind?: string }).kind === 'task') {
          failNextTask = false;
          throw Object.assign(new Error('cannot clone'), {
            name: 'DataCloneError',
          });
        }
        origPost(message);
      };

      let innerPromise!: Promise<unknown>;
      const outer = h2.pool.lintBatch([fastTask('outer.ts')], () => {
        innerPromise = h2.pool.lintBatch([fastTask('inner.ts')]);
      });
      await Promise.resolve();
      h2.drain();
      const [outerRes, innerRes] = await Promise.all([outer, innerPromise]);
      expect(outerRes[0].parseError).toMatch(/^postMessage_failed/);
      expect(
        (innerRes as Array<{ parseError?: string }>)[0].parseError,
      ).toBeUndefined();
      expect(h2.starts).toHaveLength(1);
    } finally {
      await h2.close();
    }
  });

  test('cancelling an inflight task releases its wave once without dropping partially active waves or inflating later arrivals', async () => {
    rs.spyOn(os, 'availableParallelism').mockReturnValue(8);
    const baseTask = task('item.ts', '');
    const fastTask = (name: string): LintTask => ({
      ...baseTask,
      filePath: name,
    });
    const h = await controlledPool({
      workerCount: undefined,
      warmupWorkerCount: 1,
    });
    try {
      // Wave 1 has 2 files: cancel its inflight task, let the worker emit a
      // cancelled result, and keep its 2nd file active while Wave 2 + Wave 3 arrive.
      const wave1Ids: number[] = [];
      const wave1 = h.pool.lintBatch(
        [fastTask('w1-0.ts'), fastTask('w1-1.ts')],
        (id) => wave1Ids.push(id),
      );
      expect(h.pool.cancelTask(wave1Ids[0])).toBe(true);
      // Duplicate cancelTask + worker result for wave1Ids[0] must not double-release Wave 1.
      expect(h.pool.cancelTask(wave1Ids[0])).toBe(true);
      h.starts[0].worker.emit('message', {
        kind: 'result',
        taskId: wave1Ids[0],
        result: {
          filePath: 'w1-0.ts',
          diagnostics: [],
          fixes: [],
          suggestionsCount: 0,
          cancelled: true,
        },
      });

      // Wave 1's second file is now inflight on worker 0. Submit a 2-file batch
      // and cancel it completely before Wave 3 arrives -> stays on 1 worker.
      const withdrawnIds: number[] = [];
      const withdrawn = h.pool.lintBatch(
        [fastTask('cancel-0.ts'), fastTask('cancel-1.ts')],
        (id) => withdrawnIds.push(id),
      );
      for (const id of withdrawnIds) {
        expect(h.pool.cancelTask(id)).toBe(true);
      }
      const wave3 = h.pool.lintBatch([fastTask('w3-0.ts')]);
      expect(h.starts).toHaveLength(1);

      // A genuine third active wave now reaches congestion=2 and starts worker 2.
      const wave4 = h.pool.lintBatch([fastTask('w4-0.ts')]);
      expect(h.starts).toHaveLength(2);
      h.starts[1].ready();
      await Promise.all([...h.state.startingWorkers]);
      h.drain();
      const [r1, rWithdrawn, r3, r4] = await Promise.all([
        wave1,
        withdrawn,
        wave3,
        wave4,
      ]);
      expect(r1[0].cancelled).toBe(true);
      expect(r1[1].cancelled).toBe(false);
      expect(rWithdrawn.every((r) => r.cancelled)).toBe(true);
      expect(r3[0].parseError).toBeUndefined();
      expect(r4[0].parseError).toBeUndefined();
    } finally {
      await h.close();
    }
  });

  test.each([
    { windowCount: 3, expectedReady: 3, expectedStarts: 5 },
    { windowCount: 4, expectedReady: 4, expectedStarts: 6 },
  ])(
    '$windowCount 32-file Go windows arriving while a recovery probe boots scale to $expectedReady workers from remaining demand after 10 completions',
    async ({ windowCount, expectedReady, expectedStarts }) => {
      rs.spyOn(os, 'availableParallelism').mockReturnValue(8);
      const h = await controlledPool({
        workerCount: undefined,
        warmupWorkerCount: 2,
        retryCap: 3,
      });
      const baseTask = task('item.ts', '');
      const fastTask = (name: string): LintTask => ({
        ...baseTask,
        filePath: name,
      });
      try {
        expect(h.starts).toHaveLength(2);
        const initBatch = h.pool.lintBatch([
          fastTask('crash.ts'),
          fastTask('survive.ts'),
        ]);
        h.starts[0].worker.emit('exit', 1);
        expect(h.starts).toHaveLength(3);
        h.starts[2].fail();
        await Promise.allSettled([...h.state.respawns]);
        h.finish(1);
        await initBatch;
        expect(h.starts).toHaveLength(3);

        const windows = Array.from({ length: windowCount }, (_, w) =>
          h.pool.lintBatch(
            Array.from({ length: 32 }, (_, i) => fastTask(`go-w${w}-${i}.ts`)),
          ),
        );
        expect(h.starts).toHaveLength(4);

        // Surviving worker 1 finishes 10 fast files while the recovery probe boots
        // (leaving 86 remaining for 3 windows -> 3 workers, or 118 >= 96 for 4 -> 4).
        for (let i = 0; i < 10; i++) {
          h.finish(1);
        }
        expect(h.starts).toHaveLength(4);

        h.starts[3].ready();
        await Promise.all([...h.state.startingWorkers, ...h.state.respawns]);
        expect(h.starts).toHaveLength(expectedStarts);
        h.starts.forEach((s) => s.ready());
        await Promise.all([...h.state.startingWorkers]);
        expect(h.state.workers.filter((w: any) => w.ready)).toHaveLength(
          expectedReady,
        );

        h.drain();
        const settled = await Promise.all(windows);
        expect(settled.flat()).toHaveLength(windowCount * 32);
        expect(settled.flat().every((r) => !r.parseError)).toBe(true);
      } finally {
        await h.close();
      }
    },
  );

  test('large batch arriving on an idle survivor while an earlier recovery probe is still booting scales to four workers, and mid-wave expansion rejection logs warn when a newer wave recovers', async () => {
    rs.spyOn(os, 'availableParallelism').mockReturnValue(8);
    const h = await controlledPool({
      workerCount: undefined,
      warmupWorkerCount: 2,
      retryCap: 3,
    });
    const baseTask = task('item.ts', '');
    const fastTask = (name: string): LintTask => ({
      ...baseTask,
      filePath: name,
    });
    try {
      // Part 1: slot 0 crashes and replacement fails; a 2-file batch starts
      // recovery probe starts[3] and surviving slot 1 finishes both files to
      // become idle BEFORE starts[3] finishes booting.
      const initBatch = h.pool.lintBatch([
        fastTask('crash.ts'),
        fastTask('survive.ts'),
      ]);
      h.starts[0].worker.emit('exit', 1);
      h.starts[2].fail();
      await Promise.allSettled([...h.state.respawns]);
      h.finish(1);
      await initBatch;

      const smallTrigger = h.pool.lintBatch([
        fastTask('t0.ts'),
        fastTask('t1.ts'),
      ]);
      expect(h.starts).toHaveLength(4);
      h.finish(1);
      h.finish(1);
      expect((await smallTrigger).every((r) => !r.parseError)).toBe(true);
      expect(h.state.workers[1].inflight.size).toBe(0);

      // Now a 104-file batch arrives while slot 1 is idle and starts[3] is still booting.
      const big104 = h.pool.lintBatch(
        Array.from({ length: 104 }, (_, i) => fastTask(`idle-arr-${i}.ts`)),
      );
      // Slot 1 completes 5 fast files while starts[3] boots (99 >= 96 remaining).
      for (let i = 0; i < 5; i++) h.finish(1);
      h.starts[3].ready();
      await Promise.all([...h.state.startingWorkers, ...h.state.respawns]);
      expect(h.starts).toHaveLength(6);
      h.starts[4].ready();
      h.starts[5].ready();
      await Promise.all([...h.state.startingWorkers]);
      expect(h.state.workers.filter((w: any) => w.ready)).toHaveLength(4);
      h.drain();
      expect((await big104).every((r) => !r.parseError)).toBe(true);
    } finally {
      await h.close();
    }

    // Part 2: Wave 1 spare expansion rejects after Wave 2 arrived -> Wave 2
    // starts its recovery probe before logging, so no false 'pool degraded' error logs.
    const h2 = await controlledPool({
      workerCount: undefined,
      warmupWorkerCount: 1,
      retryCap: 0,
    });
    try {
      const w1 = h2.pool.lintBatch([fastTask('w1-a.ts'), fastTask('w1-b.ts')]);
      h2.starts[0].worker.emit('exit', 1);
      expect(h2.starts).toHaveLength(2);
      const w2 = h2.pool.lintBatch([fastTask('w2-a.ts')]);
      const failedStart = [...h2.state.startingWorkers];
      h2.starts[1].fail();
      await Promise.allSettled(failedStart);
      await Promise.resolve();
      expect(h2.starts).toHaveLength(3);
      expect(h2.logs.some((log) => log.includes('pool degraded'))).toBe(false);
      h2.starts[2].ready();
      await Promise.all([...h2.state.startingWorkers]);
      h2.drain();
      const [r1, r2] = await Promise.all([w1, w2]);
      expect(r1[0].parseError).toMatch(/^worker_crashed/);
      expect(r1[1].parseError).toBeUndefined();
      expect(r2[0].parseError).toBeUndefined();
    } finally {
      await h2.close();
    }
  });

  test('older recovery probe completing after a newer wave respawn failure keeps expansion suppressed until a subsequent batch', async () => {
    rs.spyOn(os, 'availableParallelism').mockReturnValue(8);
    const h = await controlledPool({
      workerCount: undefined,
      warmupWorkerCount: 2,
      retryCap: 2,
    });
    const baseTask = task('item.ts', '');
    const fastTask = (name: string): LintTask => ({
      ...baseTask,
      filePath: name,
    });
    try {
      // Wave 1: slot 0 crashes and immediate respawn (starts[2]) fails; slot 1 survives.
      const wave1 = h.pool.lintBatch([
        fastTask('w1-crash.ts'),
        fastTask('w1-ok.ts'),
      ]);
      h.starts[0].worker.emit('exit', 1);
      h.starts[2].fail();
      await Promise.allSettled([...h.state.respawns]);
      h.finish(1);
      await wave1;

      // Wave 2: starts recovery probe starts[3] on slot 0.
      const wave2 = h.pool.lintBatch(
        Array.from({ length: 32 }, (_, i) => fastTask(`w2-${i}.ts`)),
      );
      expect(h.starts).toHaveLength(4);

      // Wave 3 arrives while starts[3] is still booting; surviving slot 1 crashes
      // in Wave 3 and its immediate respawn (starts[4]) fails in Wave 3.
      const wave3 = h.pool.lintBatch(
        Array.from({ length: 64 }, (_, i) => fastTask(`w3-${i}.ts`)),
      );
      h.starts[1].worker.emit('exit', 1);
      expect(h.starts).toHaveLength(5);
      h.starts[4].fail();
      await Promise.resolve();

      // Older Wave-2 probe (starts[3]) now comes online: it serves the queue,
      // without starting extra workers during Wave 3 after Wave 3's newer failure.
      h.starts[3].ready();
      await Promise.all([...h.state.respawns]);
      expect(h.starts).toHaveLength(5);

      h.drain();
      const [res2, res3] = await Promise.all([wave2, wave3]);
      expect(res2[0].parseError).toMatch(/^worker_crashed/);
      expect(res2.slice(1).every((r) => !r.parseError)).toBe(true);
      expect(res3.every((r) => !r.parseError)).toBe(true);

      // Wave 4 (newer wave) probes slot 1, recovers, and scales to 4 ready workers.
      const wave4 = h.pool.lintBatch(
        Array.from({ length: 96 }, (_, i) => fastTask(`w4-${i}.ts`)),
      );
      expect(h.starts).toHaveLength(6);
      h.starts[5].ready();
      await Promise.all([...h.state.startingWorkers, ...h.state.respawns]);
      expect(h.starts).toHaveLength(8);
      h.starts[6].ready();
      h.starts[7].ready();
      await Promise.all([...h.state.startingWorkers]);
      expect(h.state.workers.filter((w: any) => w.ready)).toHaveLength(4);
      h.drain();
      expect((await wave4).every((r) => !r.parseError)).toBe(true);
    } finally {
      await h.close();
    }
  });

  test('spare-slot recovery probe completing after a same-wave sibling respawn failure preserves remaining spare capacity for later batches', async () => {
    rs.spyOn(os, 'availableParallelism').mockReturnValue(8);
    const h = await controlledPool({
      workerCount: undefined,
      warmupWorkerCount: 2,
      retryCap: 1,
    });
    const baseTask = task('item.ts', '');
    const fastTask = (name: string): LintTask => ({
      ...baseTask,
      filePath: name,
    });
    try {
      // Wave 1: slot 0 crashes (try 1/1) & immediate respawn (starts[2]) fails ->
      // slot 0 retires, slot 1 survives.
      const wave1 = h.pool.lintBatch([
        fastTask('w1-crash.ts'),
        fastTask('w1-ok.ts'),
      ]);
      h.starts[0].worker.emit('exit', 1);
      expect(h.starts).toHaveLength(3);
      h.starts[2].fail();
      await Promise.allSettled([...h.state.respawns]);
      h.finish(1);
      const res1 = await wave1;
      expect(res1[0].parseError).toMatch(/^worker_crashed/);
      expect(res1[1].parseError).toBeUndefined();

      // Wave 2 (32 files): spare-slot recovery probe #1 (starts[3]) fails;
      // slot 1 finishes Wave 2 without further spawns.
      const wave2 = h.pool.lintBatch(
        Array.from({ length: 32 }, (_, i) => fastTask(`w2-${i}.ts`)),
      );
      expect(h.starts).toHaveLength(4);
      const probe1 = [...h.state.startingWorkers];
      h.starts[3].fail();
      await Promise.allSettled(probe1);
      await Promise.resolve();
      expect(h.starts).toHaveLength(4);
      h.drain();
      expect((await wave2).every((r) => !r.parseError)).toBe(true);

      // Wave 3 (32 files): spare-slot probe #2 (starts[4]) starts; while booting,
      // slot 1 crashes (try 1/1) & its respawn (starts[5]) fails; probe #2 then
      // succeeds and drains Wave 3 without spawning another worker in Wave 3.
      const wave3 = h.pool.lintBatch(
        Array.from({ length: 32 }, (_, i) => fastTask(`w3-${i}.ts`)),
      );
      expect(h.starts).toHaveLength(5);
      h.starts[1].worker.emit('exit', 1);
      expect(h.starts).toHaveLength(6);
      h.starts[5].fail();
      await Promise.allSettled([...h.state.respawns]);

      h.starts[4].ready();
      await Promise.all([...h.state.startingWorkers]);
      expect(h.starts).toHaveLength(6);
      h.drain();
      const res3 = await wave3;
      expect(res3[0].parseError).toMatch(/^worker_crashed/);
      expect(res3.slice(1).every((r) => !r.parseError)).toBe(true);

      // Wave 4 (96 files): while growthDisabled is still set from Wave 3's
      // sibling failure, Wave 4 probes 1 spare worker (starts[6]) first; once
      // starts[6] succeeds, growthDisabled clears and the remaining 2 spare
      // workers (starts[7..8]) start to reach the 4-worker demand target.
      const wave4 = h.pool.lintBatch(
        Array.from({ length: 96 }, (_, i) => fastTask(`w4-${i}.ts`)),
      );
      expect(h.starts).toHaveLength(7);
      h.starts[6].ready();
      await Promise.all([...h.state.startingWorkers]);
      expect(h.starts).toHaveLength(9);
      h.starts[7].ready();
      h.starts[8].ready();
      await Promise.all([...h.state.startingWorkers]);
      expect(h.starts).toHaveLength(9);
      expect(h.state.workers.filter((w: any) => w.ready)).toHaveLength(4);
      h.drain();
      expect(h.starts[4].worker.posted.length).toBeGreaterThan(0);
      expect(h.starts[6].worker.posted.length).toBeGreaterThan(0);
      expect((await wave4).every((r) => !r.parseError)).toBe(true);
    } finally {
      await h.close();
    }
  });

  test('full pool dispatches 32-file and 10,000-file batches with zero backlog scans and caps adaptive demand scans', async () => {
    rs.spyOn(os, 'availableParallelism').mockReturnValue(8);
    const baseTask = task('item.ts', '');

    const instrumentBacklogReads = (state: any) => {
      let cancelledReads = 0;
      const origPush = state.pendingQueue.push.bind(state.pendingQueue);
      state.pendingQueue.push = (...items: any[]) => {
        for (const item of items) {
          let cancelledValue = Boolean(item.cancelled);
          Object.defineProperty(item, 'cancelled', {
            configurable: true,
            enumerable: true,
            get() {
              cancelledReads++;
              return cancelledValue;
            },
            set(next: boolean) {
              cancelledValue = next;
            },
          });
        }
        return origPush(...items);
      };
      // Each file reads `q.cancelled` once on enqueue and once on dequeue;
      // any additional read is a backlog-counting scan visit.
      return {
        reads: () => cancelledReads,
        extraBacklogVisits: (fileCount: number) =>
          cancelledReads - 2 * fileCount,
      };
    };

    for (const fileCount of [32, 10_000]) {
      const h = await controlledPool({ workerCount: 1, warmupWorkerCount: 1 });
      try {
        const tracker = instrumentBacklogReads(h.state);
        const batch = h.pool.lintBatch(
          Array.from({ length: fileCount }, () => baseTask),
        );
        h.drain();
        const results = await batch;
        expect(results).toHaveLength(fileCount);
        expect(tracker.extraBacklogVisits(fileCount)).toBe(0);
      } finally {
        await h.close();
      }
    }

    // Adaptive pool scaling partially (1 -> 3 on 80 files, with maxCapacity > 0)
    // and fully (1 -> 6 on 10,000 files) uses pendingQueue.length in O(1) (0
    // extra arrival or completion scans, bounded <= 96).
    for (const fileCount of [80, 10_000]) {
      const adaptive = await controlledPool({
        workerCount: undefined,
        warmupWorkerCount: undefined,
      });
      try {
        const tracker = instrumentBacklogReads(adaptive.state);
        const batch = adaptive.pool.lintBatch(
          Array.from({ length: fileCount }, () => baseTask),
        );
        const arrivalVisits = tracker.reads() - (fileCount + 1);
        expect(arrivalVisits).toBeGreaterThanOrEqual(0);
        expect(arrivalVisits).toBeLessThanOrEqual(96);
        expect(adaptive.starts).toHaveLength(fileCount === 80 ? 3 : 6);
        adaptive.starts.forEach((s) => s.ready());
        await Promise.all([...adaptive.state.startingWorkers]);
        adaptive.drain();
        await batch;
        // Zero additional backlog visits across all completions.
        expect(tracker.extraBacklogVisits(fileCount)).toBe(arrivalVisits);
      } finally {
        await adaptive.close();
      }
    }

    // Queued cancellations and retired type-service sessions remove entries
    // immediately so pendingQueue.length stays exact for adaptive scaling.
    const sessionAdaptive = await controlledPool({
      workerCount: undefined,
      warmupWorkerCount: undefined,
    });
    try {
      const ids: number[] = [];
      const firstWave = sessionAdaptive.pool.lintBatch(
        Array.from({ length: 40 }, (_, idx) => {
          const filePath = `mix-${idx}.ts`;
          return {
            ...baseTask,
            filePath,
            ...(idx >= 20
              ? {
                  typeServices: {
                    session: 'retired-session',
                    binding: { generation: 1, sourceFileName: filePath },
                  },
                }
              : {}),
          };
        }),
        (id) => ids.push(id),
      );
      expect(sessionAdaptive.starts).toHaveLength(2);
      // Cancel 5 queued tasks and retire 20 session tasks, dropping remaining
      // demand from 40 to 15 before the next 32-file window arrives (15 + 32 =
      // 47 < 64, so no 3rd worker spawns; stale length 72 would have spawned 3).
      for (let idx = 5; idx < 10; idx++) {
        expect(sessionAdaptive.pool.cancelTask(ids[idx])).toBe(true);
      }
      sessionAdaptive.pool.retireTypeServices(['retired-session']);
      const secondWave = sessionAdaptive.pool.lintBatch(
        Array.from({ length: 32 }, (_, idx) => ({
          ...baseTask,
          filePath: `next-${idx}.ts`,
        })),
      );
      expect(sessionAdaptive.starts).toHaveLength(2);
      sessionAdaptive.starts.forEach((s) => s.ready());
      await Promise.all([...sessionAdaptive.state.startingWorkers]);
      sessionAdaptive.drain();
      const [firstResults, secondResults] = await Promise.all([
        firstWave,
        secondWave,
      ]);
      expect(
        firstResults
          .filter((_, idx) => (idx >= 5 && idx < 10) || idx >= 20)
          .every((r) => r.cancelled),
      ).toBe(true);
      expect(
        firstResults
          .filter((_, idx) => idx < 5 || (idx >= 10 && idx < 20))
          .every((r) => !r.cancelled && !r.parseError),
      ).toBe(true);
      expect(secondResults.every((r) => !r.cancelled && !r.parseError)).toBe(
        true,
      );
    } finally {
      await sessionAdaptive.close();
    }
  });

  test('cancelled 1-file LSP edits stay on one worker and exact 32/64/96-file windows hit 2/3/4 workers', async () => {
    rs.spyOn(os, 'availableParallelism').mockReturnValue(8);
    const h = await controlledPool({
      workerCount: undefined,
      warmupWorkerCount: undefined,
    });
    const baseTask = task('item.ts', '');
    const fastTask = (name: string): LintTask => ({
      ...baseTask,
      filePath: name,
    });
    try {
      // Simulate rapid 1-file LSP edits where each previous inflight edit is
      // cancelled before the next 1-file request arrives on the same tick.
      const edits: Array<Promise<unknown>> = [];
      let prevId: number | undefined;
      for (let rev = 0; rev < 6; rev++) {
        if (prevId !== undefined) {
          h.pool.cancelTask(prevId);
        }
        edits.push(
          h.pool.lintBatch([fastTask(`edit-${rev}.ts`)], (id) => {
            prevId = id;
          }),
        );
        // Previous cancelled inflight task finishes shortly after the new edit enqueues.
        if (rev > 0) {
          const firstInflightId = [...h.state.workers[0].inflight.keys()][0];
          h.starts[0].worker.emit('message', {
            kind: 'result',
            taskId: firstInflightId,
            result: {
              filePath: `edit-${rev - 1}.ts`,
              diagnostics: [],
              fixes: [],
              suggestionsCount: 0,
              cancelled: true,
            },
          });
        }
      }
      expect(h.starts).toHaveLength(1);
      h.drain();
      await Promise.all(edits);

      // Exact Go 32-file windows (1x=32 -> 2, 2x=64 -> 3, 3x=96 -> 4).
      const w1 = h.pool.lintBatch(
        Array.from({ length: 32 }, (_, i) => fastTask(`w1-${i}.ts`)),
      );
      expect(h.starts).toHaveLength(2);
      const w2 = h.pool.lintBatch(
        Array.from({ length: 32 }, (_, i) => fastTask(`w2-${i}.ts`)),
      );
      expect(h.starts).toHaveLength(3);
      const w3 = h.pool.lintBatch(
        Array.from({ length: 32 }, (_, i) => fastTask(`w3-${i}.ts`)),
      );
      expect(h.starts).toHaveLength(4);
      h.starts.forEach((start) => start.ready());
      await Promise.all([...h.state.startingWorkers]);
      h.drain();
      await Promise.all([w1, w2, w3]);
    } finally {
      await h.close();
    }
  });

  test('adaptive pool replaces an exhausted warm worker even on small backlogs', async () => {
    rs.spyOn(os, 'availableParallelism').mockReturnValue(8);
    const h = await controlledPool({
      workerCount: undefined,
      warmupWorkerCount: undefined,
      retryCap: 0,
    });
    try {
      expect(h.starts).toHaveLength(1);
      const batch = h.pool.lintBatch([
        task('crash.ts', ''),
        task('recover-1.ts', ''),
        task('recover-2.ts', ''),
      ]);
      // Slot 0 crashes with retryCap=0; the exit handler spawns slot 1 directly
      // despite queued=2 (< 24) and logs replacement rather than pool_degraded.
      h.starts[0].worker.emit('exit', 1);
      expect(h.starts).toHaveLength(2);
      expect(h.logs.some((log) => log.includes('pool degraded'))).toBe(false);
      h.starts[1].ready();
      await Promise.all([...h.state.startingWorkers]);
      h.finish(1);
      h.finish(1);
      const results = await batch;
      expect(results[0].parseError).toMatch(/^worker_crashed/);
      expect(results[1].parseError).toBeUndefined();
      expect(results[2].parseError).toBeUndefined();
    } finally {
      await h.close();
    }
  });

  test('condemned slot mid-terminate does not block spare replacement into premature pool_degraded', async () => {
    rs.spyOn(os, 'availableParallelism').mockReturnValue(8);
    const h = await controlledPool({
      workerCount: undefined,
      warmupWorkerCount: undefined,
      retryCap: 0,
    });
    const baseTask = task('item.ts', '');
    try {
      // Grow adaptive pool to 2 slots (leaving 2 spare slots unallocated).
      const warmupBurst = h.pool.lintBatch(
        Array.from({ length: 30 }, (_, i) => ({
          ...baseTask,
          filePath: `burst${i}.ts`,
        })),
      );
      expect(h.starts).toHaveLength(2);
      h.starts[1].ready();
      await Promise.all([...h.state.startingWorkers]);
      h.drain();
      await warmupBurst;

      const batch = h.pool.lintBatch([
        { ...baseTask, filePath: 't0.ts' },
        { ...baseTask, filePath: 't1.ts' },
        { ...baseTask, filePath: 't2.ts' },
        { ...baseTask, filePath: 't3.ts' },
      ]);
      // Simulate slot 1 condemned mid-terminate (ready=false, respawning=false, exited=false)
      // when slot 0's exit fires first: spare slot 2 must still spawn instead of draining t2/t3.
      h.state.workers[1].ready = false;
      h.starts[0].worker.emit('exit', 1);
      expect(h.starts).toHaveLength(3);
      expect(h.state.pendingQueue).toHaveLength(2);
      h.starts[2].ready();
      await Promise.all([...h.state.startingWorkers]);
      h.starts[1].worker.emit('exit', 1);
      h.finish(2);
      h.finish(2);
      const results = await batch;
      expect(results[0].parseError).toMatch(/^worker_crashed/);
      expect(results[1].parseError).toMatch(/^worker_crashed/);
      expect(results[2].parseError).toBeUndefined();
      expect(results[3].parseError).toBeUndefined();
    } finally {
      await h.close();
    }
  });

  test.each([
    { options: { workerCount: 1 }, expected: 1 },
    { options: { configs: [] }, expected: 0 },
  ])(
    'default warmup respects single-worker and plugin-free pools: %j',
    async ({ options, expected }) => {
      rs.spyOn(os, 'availableParallelism').mockReturnValue(16);
      const h = await controlledPool({
        workerCount: undefined,
        warmupWorkerCount: undefined,
        ...options,
      });
      try {
        expect(h.starts).toHaveLength(expected);
      } finally {
        await h.close();
      }
    },
  );

  test('warms two workers, reuses idle workers, and caps warmup at the maximum', async () => {
    for (const [maximum, warmup, expected] of [
      [5, 2, 2],
      [5, 4, 4],
      [1, 4, 1],
    ]) {
      const h = await controlledPool({
        workerCount: maximum,
        warmupWorkerCount: warmup,
      });
      try {
        expect(h.starts).toHaveLength(expected);
        const batch = h.pool.lintBatch([task('one.ts', '')]);
        expect(h.starts).toHaveLength(expected);
        h.finish(0);
        await expect(batch).resolves.toMatchObject([{ filePath: 'one.ts' }]);
        expect(h.starts).toHaveLength(expected);
      } finally {
        await h.close();
      }
    }
  });

  test('concurrent batches reserve starting capacity, preserve FIFO, and never exceed the maximum', async () => {
    const h = await controlledPool();
    try {
      const a = h.pool.lintBatch([0, 1, 2].map((i) => task(`a${i}.ts`, '')));
      expect(h.starts).toHaveLength(3);
      const b = h.pool.lintBatch([0, 1, 2].map((i) => task(`b${i}.ts`, '')));
      expect(h.starts).toHaveLength(4);
      for (let i = 0; i < 50; i++) h.state.kickQueue();
      expect(h.starts.map((start) => start.id)).toEqual([0, 1, 2, 3]);

      const starting = [...h.state.startingWorkers] as Promise<void>[];
      // Later spawn completes first; its reservation still occupies one slot.
      h.starts[3].ready();
      await starting[1];
      expect((h.starts[3].worker.posted[0] as any).request.filePath).toBe(
        'a2.ts',
      );
      h.starts[2].ready();
      await starting[0];
      expect((h.starts[2].worker.posted[0] as any).request.filePath).toBe(
        'b0.ts',
      );
      h.finish(0);
      h.finish(1);
      expect((h.starts[0].worker.posted[1] as any).request.filePath).toBe(
        'b1.ts',
      );
      expect((h.starts[1].worker.posted[1] as any).request.filePath).toBe(
        'b2.ts',
      );
      for (let i = 0; i < 4; i++) h.finish(i);
      const [resultA, resultB] = await Promise.all([a, b]);
      expect(resultA.map((r) => r.filePath)).toEqual([
        'a0.ts',
        'a1.ts',
        'a2.ts',
      ]);
      expect(resultB.map((r) => r.filePath)).toEqual([
        'b0.ts',
        'b1.ts',
        'b2.ts',
      ]);
      expect(h.starts).toHaveLength(4);
    } finally {
      await h.close();
    }
  });

  test('already-cancelled queued tasks do not start extra workers', async () => {
    const h = await controlledPool();
    try {
      const active = h.pool.lintBatch([task('a.ts', ''), task('b.ts', '')]);
      const cancelled = h.pool.lintBatch(
        Array.from({ length: 100 }, (_, i) => task(`cancelled${i}.ts`, '')),
        (id) => h.pool.cancelTask(id),
      );
      expect(h.starts).toHaveLength(2);
      h.finish(0);
      h.finish(1);
      await active;
      expect((await cancelled).every((result) => result.cancelled)).toBe(true);
      expect(h.starts).toHaveLength(2);
    } finally {
      await h.close();
    }
  });

  test('crash replacements and growth share the capacity limit across concurrent batches', async () => {
    const h = await controlledPool({ retryCap: 1 });
    try {
      const a = h.pool.lintBatch([0, 1, 2].map((i) => task(`a${i}.ts`, '')));
      h.starts[0].worker.emit('exit', 1);
      const b = h.pool.lintBatch([0, 1].map((i) => task(`b${i}.ts`, '')));
      // Slot 0 is replaced, while new slots 2 and 3 are still starting.
      // Its replacement occupies the original slot's reserved capacity.
      expect(h.starts.map((start) => start.id)).toEqual([0, 1, 2, 0, 3]);
      expect(h.state.startingWorkers.size).toBe(2);
      expect(h.state.respawns.size).toBe(1);
      for (let i = 0; i < 50; i++) h.state.kickQueue();
      expect(h.starts).toHaveLength(5);

      h.starts[3].ready();
      await Promise.all([...h.state.respawns]);
      h.starts[4].ready();
      h.starts[2].ready();
      await Promise.all([...h.state.startingWorkers]);
      expect(h.state.workers).toHaveLength(4);
      expect(new Set(h.state.workers.map((slot: any) => slot.id)).size).toBe(4);
      for (let i = 1; i < 5; i++) h.finish(i);
      const [resultsA, resultsB] = await Promise.all([a, b]);
      expect(resultsA[0].parseError).toMatch(/^worker_crashed/);
      expect(resultsA.slice(1).every((result) => !result.parseError)).toBe(
        true,
      );
      expect(resultsB.map((result) => result.filePath)).toEqual([
        'b0.ts',
        'b1.ts',
      ]);
      expect(resultsB.every((result) => !result.parseError)).toBe(true);
      expect(h.starts).toHaveLength(5);
    } finally {
      await h.close();
    }
  });

  test('failed expansion retains warm workers and does not retry on every task', async () => {
    const h = await controlledPool();
    try {
      const batch = h.pool.lintBatch(
        [0, 1, 2, 3].map((i) => task(`f${i}.ts`, '')),
      );
      const starting = [...h.state.startingWorkers] as Promise<void>[];
      h.starts[2].fail();
      h.starts[3].fail();
      await Promise.allSettled(starting);
      expect(
        h.logs.filter((log) => log.includes('expansion failed')),
      ).toHaveLength(2);
      h.finish(0);
      h.finish(1);
      h.finish(0);
      h.finish(1);
      expect((await batch).every((result) => !result.parseError)).toBe(true);
      const later = h.pool.lintBatch(
        [0, 1, 2].map((i) => task(`later${i}.ts`, '')),
      );
      expect(h.starts).toHaveLength(4);
      h.finish(0);
      h.finish(1);
      h.finish(0);
      await later;
    } finally {
      await h.close();
    }
  });

  test('failed task serialization leaves idle workers and does not expand the pool', async () => {
    const h = await controlledPool();
    try {
      for (const { worker } of h.starts) {
        const post = worker.postMessage.bind(worker);
        worker.postMessage = (message) => {
          if ((message as { kind: string }).kind === 'task') {
            throw Object.assign(new Error('cannot clone task'), {
              name: 'DataCloneError',
            });
          }
          post(message);
        };
      }
      const results = await h.pool.lintBatch(
        Array.from({ length: 100 }, (_, i) => task(`invalid${i}.ts`, '')),
      );
      expect(
        results.every((result) =>
          result.parseError?.startsWith('postMessage_failed'),
        ),
      ).toBe(true);
      expect(h.starts).toHaveLength(2);
    } finally {
      await h.close();
    }
  });

  test('shutdown and repeated shutdown await pending expansion and reap late workers', async () => {
    const h = await controlledPool();
    const batch = h.pool.lintBatch(
      [0, 1, 2, 3].map((i) => task(`f${i}.ts`, '')),
    );
    let closed = false;
    const first = h.pool.shutdown();
    void first.then(() => {
      closed = true;
    });
    expect(h.pool.shutdown()).toBe(first);
    await Promise.resolve();
    expect(closed).toBe(false);
    expect(
      (await batch).every((result) => result.parseError === 'shutdown'),
    ).toBe(true);
    h.starts[2].ready();
    h.starts[3].ready();
    await first;
    expect(
      h.starts.slice(2).map((start) => start.worker.terminateCalls),
    ).toEqual([1, 1]);
    expect(h.state.workers).toEqual([]);
    expect(h.state.startingWorkers.size).toBe(0);
    expect(h.starts).toHaveLength(4);
  });

  test('pending expansion can serve queued work after every warm worker crashes', async () => {
    const h = await controlledPool({ workerCount: 3 });
    try {
      const batch = h.pool.lintBatch(
        [0, 1, 2].map((i) => task(`f${i}.ts`, '')),
      );
      h.starts[0].worker.emit('exit', 1);
      h.starts[1].worker.emit('exit', 1);
      expect(h.state.pendingQueue).toHaveLength(1);
      const starting = [...h.state.startingWorkers] as Promise<void>[];
      h.starts[2].ready();
      await Promise.all(starting);
      h.finish(2);
      const results = await batch;
      expect(
        results
          .slice(0, 2)
          .every((result) => result.parseError?.startsWith('worker_crashed')),
      ).toBe(true);
      expect(results[2].parseError).toBeUndefined();
      expect(h.starts).toHaveLength(3);
    } finally {
      await h.close();
    }
  });

  test('failed expansion drains the queue when all warm workers are also dead', async () => {
    const h = await controlledPool({ workerCount: 3 });
    try {
      const ids: number[] = [];
      const batch = h.pool.lintBatch(
        [0, 1, 2, 3].map((i) => task(`f${i}.ts`, '')),
        (id) => ids.push(id),
      );
      expect(h.pool.cancelTask(ids[3])).toBe(true);
      h.starts[0].worker.emit('exit', 1);
      h.starts[1].worker.emit('exit', 1);
      h.starts[2].fail();
      const results = await batch;
      expect(results[2].parseError).toBe('pool_degraded');
      expect(results[3].cancelled).toBe(true);
      expect(results[3].parseError).toBeUndefined();
      expect(h.state.pendingQueue).toHaveLength(0);
    } finally {
      await h.close();
    }
  });

  test('rejects invalid capacity instead of admitting unbounded growth', () => {
    for (const workerCount of [-1, 1.5, NaN, Infinity]) {
      expect(
        () => new WorkerPool({ configs: localConfigs, workerCount }),
      ).toThrow(/workerCount/);
    }
    for (const warmupWorkerCount of [0, -1, 1.5, NaN, Infinity]) {
      expect(
        () => new WorkerPool({ configs: localConfigs, warmupWorkerCount }),
      ).toThrow(/warmupWorkerCount/);
    }
  });

  test('shutdown from the enqueue callback settles the rest of the batch without allocating more tasks', async () => {
    const h = await controlledPool();
    try {
      let shutdown: Promise<void> | undefined;
      let callbacks = 0;
      const batch = h.pool.lintBatch(
        Array.from({ length: 100 }, (_, i) => task(`closing${i}.ts`, '')),
        () => {
          callbacks++;
          shutdown ??= h.pool.shutdown();
        },
      );
      expect(h.state.pendingQueue).toHaveLength(0);
      const results = await batch;
      await shutdown;
      expect(callbacks).toBe(1);
      expect(results).toHaveLength(100);
      expect(results.every((result) => result.parseError === 'shutdown')).toBe(
        true,
      );
      expect(h.state.cancelPool.slotInUse.some((used: number) => used)).toBe(
        false,
      );
      expect(h.starts).toHaveLength(2);
      await expect(h.pool.lintBatch([])).rejects.toThrow(/closed/);
    } finally {
      await h.close();
    }
  });

  test('shutdown from a crash log callback prevents a replacement from starting after close', async () => {
    const h = await controlledPool({ workerCount: 2, retryCap: 1 });
    try {
      let shutdown: Promise<void> | undefined;
      h.state.opts.onLog = (record: { text: string }) => {
        if (record.text.includes('respawning')) {
          shutdown = h.pool.shutdown();
        }
      };
      const batch = h.pool.lintBatch([
        task('crash.ts', ''),
        task('busy.ts', ''),
      ]);
      h.starts[0].worker.emit('exit', 1);
      expect(shutdown).toBeDefined();
      expect(h.starts).toHaveLength(2);
      await shutdown;
      const results = await batch;
      expect(results[0].parseError).toMatch(/^worker_crashed/);
      expect(results[1].parseError).toBe('shutdown');
      expect(h.state.respawns.size).toBe(0);
    } finally {
      await h.close();
      await Promise.allSettled([...h.state.respawns]);
    }
  });

  test('spreads typed session tasks across idle workers while preserving intra-session and untyped FIFO', async () => {
    const h = await controlledPool({ workerCount: 3, warmupWorkerCount: 3 });
    const baseTask = task('item.ts', '');
    const typedTask = (
      name: string,
      session: string,
      syntaxOnly = false,
    ): LintTask => ({
      ...baseTask,
      filePath: name,
      typeServices: {
        session,
        ...(syntaxOnly ? { syntaxOnly: true } : {}),
        binding: { generation: 1, sourceFileName: name },
      },
    });
    try {
      // Enqueue 3 tasks on session-A followed by 2 tasks on session-B and 1 on session-C.
      // Instead of all 3 workers piling onto session-A's single Go checker mutex,
      // worker 0 takes A0, worker 1 takes B0 (0 inflight < 1), and worker 2 takes C0 (0 inflight < 1)!
      const batch = h.pool.lintBatch([
        typedTask('A0.ts', 'sess-A'),
        typedTask('A1.ts', 'sess-A'),
        typedTask('A2.ts', 'sess-A'),
        typedTask('B0.ts', 'sess-B'),
        typedTask('B1.ts', 'sess-B'),
        typedTask('C0.ts', 'sess-C'),
      ]);
      expect((h.starts[0].worker.posted[0] as any).request.filePath).toBe(
        'A0.ts',
      );
      expect((h.starts[1].worker.posted[0] as any).request.filePath).toBe(
        'B0.ts',
      );
      expect((h.starts[2].worker.posted[0] as any).request.filePath).toBe(
        'C0.ts',
      );

      // When worker 2 finishes C0 (session-C exhausted, sess-A=1, sess-B=1),
      // remaining queue is [A1, A2, B1]; ties preserve FIFO -> A1 is picked!
      h.finish(2);
      expect((h.starts[2].worker.posted[1] as any).request.filePath).toBe(
        'A1.ts',
      );

      // Now sess-A has 2 inflight (workers 0 & 2) while sess-B has 1 (worker 1).
      // Wait: if worker 1 finishes B0 -> sess-B drops to 0 inflight, so worker 1 picks B1!
      h.finish(1);
      expect((h.starts[1].worker.posted[1] as any).request.filePath).toBe(
        'B1.ts',
      );

      h.drain();
      const results = await batch;
      expect(results.map((r) => r.filePath)).toEqual([
        'A0.ts',
        'A1.ts',
        'A2.ts',
        'B0.ts',
        'B1.ts',
        'C0.ts',
      ]);

      // SyntaxOnly tasks never contend on Go's checker mutex and keep strict FIFO.
      const syntaxBatch = h.pool.lintBatch([
        typedTask('S0.ts', 'syntax-sess', true),
        typedTask('S1.ts', 'syntax-sess', true),
        typedTask('S2.ts', 'syntax-sess', true),
        typedTask('Other.ts', 'other-sess', false),
      ]);
      expect((h.starts[0].worker.posted.at(-1) as any).request.filePath).toBe(
        'S0.ts',
      );
      expect((h.starts[1].worker.posted.at(-1) as any).request.filePath).toBe(
        'S1.ts',
      );
      expect((h.starts[2].worker.posted.at(-1) as any).request.filePath).toBe(
        'S2.ts',
      );
      h.drain();
      await syntaxBatch;
    } finally {
      await h.close();
    }
  });

  test('adaptive out-of-order session splicing preserves CongestionTracker intervals across retireTypeServices', async () => {
    rs.spyOn(os, 'availableParallelism').mockReturnValue(8);
    const h = await controlledPool({
      workerCount: undefined,
      warmupWorkerCount: 1,
    });
    const baseTask = task('item.ts', '');
    const typedTask = (name: string, session: string): LintTask => ({
      ...baseTask,
      filePath: name,
      typeServices: {
        session,
        binding: { generation: 1, sourceFileName: name },
      },
    });
    try {
      // Wave 1 (sess-A, 24 files): worker 0 takes A0; 23 queued -> starts[1] reserved.
      const waveA = h.pool.lintBatch(
        Array.from({ length: 24 }, (_, i) => typedTask(`A${i}.ts`, 'sess-A')),
      );
      expect(h.starts).toHaveLength(2);

      // Wave 2 (sess-B, 4 files): arrives while worker 0 is busy -> congestionIdx=0.
      const waveB = h.pool.lintBatch(
        Array.from({ length: 4 }, (_, i) => typedTask(`B${i}.ts`, 'sess-B')),
      );
      expect(h.state.congestedBatchArrivals).toBe(1);

      // Expansion worker 1 comes ready: sess-A already has 1 inflight on worker 0,
      // so selectNextQueuedTask splices B0 (bestIdx > 0) while A1..A23 remain queued!
      h.starts[1].ready();
      await Promise.all([...h.state.startingWorkers]);
      expect((h.starts[1].worker.posted[0] as any).request.filePath).toBe(
        'B0.ts',
      );

      // Wave 3 (sess-C, 4 files): arrives while both workers 0 & 1 are busy -> congestionIdx=1.
      const waveC = h.pool.lintBatch(
        Array.from({ length: 4 }, (_, i) => typedTask(`C${i}.ts`, 'sess-C')),
      );
      expect(h.state.congestedBatchArrivals).toBe(2);

      // Retire sess-B (cancelling inflight B0 + queued B1..B3) and sess-A (cancelling
      // inflight A0 + queued A1..A23); remaining sess-C must drain cleanly and
      // congestion accounting must settle back to 0 without leaking tracker slots.
      const a0Msg = h.starts[0].worker.posted[0] as {
        taskId: number;
        request: LintTask;
      };
      const b0Msg = h.starts[1].worker.posted[0] as {
        taskId: number;
        request: LintTask;
      };
      h.pool.retireTypeServices(['sess-B', 'sess-A']);
      for (const [idx, msg] of [
        [0, a0Msg],
        [1, b0Msg],
      ] as const) {
        h.starts[idx].worker.emit('message', {
          kind: 'result',
          taskId: msg.taskId,
          result: {
            filePath: msg.request.filePath,
            diagnostics: [],
            fixes: [],
            suggestionsCount: 0,
            cancelled: true,
          },
        });
      }
      h.starts.forEach((start) => start.ready());
      await Promise.all([...h.state.startingWorkers]);
      h.drain();

      const [resA, resB, resC] = await Promise.all([waveA, waveB, waveC]);
      expect(resA.every((r) => r.cancelled)).toBe(true);
      expect(resB.every((r) => r.cancelled)).toBe(true);
      expect(resC.every((r) => !r.cancelled && !r.parseError)).toBe(true);
      expect(h.state.congestedBatchArrivals).toBe(0);
      expect(h.state.congestionTracker.retainedSlots).toBe(0);
    } finally {
      await h.close();
    }
  });
});

/**
 * WorkerPool end-to-end — queue model: tasks wait in `pendingQueue`
 * for an idle worker. Pins the design properties of the queue
 * refactor — per-task timers start at dispatch (not enqueue), large
 * batches / backpressure complete, kickQueue is idempotent — plus the
 * teardown invariants: queued tasks settle as parseError:'shutdown' on
 * shutdown, and an exhausted-retryCap pool drains queued / future
 * batches as parseError:'pool_degraded' instead of hanging.
 */

// win32 teardown is gated by SKIP_WIN32_NAPI_TEARDOWN (see that file for the
// nodejs/node#34567 rationale); the flag is false so these run on win32 too.
describe.skipIf(SKIP_WIN32_NAPI_TEARDOWN && process.platform === 'win32')(
  'WorkerPool end-to-end with a local fixture plugin',
  () => {
    const tempDirs: string[] = [];
    afterEach(async () => {
      while (tempDirs.length > 0) {
        const dir = tempDirs.pop();
        if (dir) await cleanupTempDir(dir);
      }
    });

    // R1 (re-purposed for the queue model): the original R1 finding
    // — `Promise.all` rejecting the whole batch when no worker was
    // available — was eliminated by the queue refactor. Tasks now wait
    // in `pendingQueue` for an idle worker rather than failing
    // synchronously; transient "all workers not-ready" (mid-respawn,
    // mid-cancel) becomes a brief backlog stall instead of a batch-
    // wide reject.
    //
    // The new equivalent invariant: when the pool shuts down WHILE
    // tasks are queued, those queued tasks must still settle (not
    // hang) with a `parseError: 'shutdown'` marker — the same
    // result-shaped failure inflight tasks get. This guards against
    // a regression where the queue path drops settlement of queued
    // promises during teardown.
    test('R1: queued tasks resolve as parseError:shutdown when pool shuts down mid-batch', async () => {
      const pool = new WorkerPool({
        configs: localConfigs,
        workerCount: 1,
      });
      await pool.init();
      // Force the lone worker to look busy (not idle) so freshly-
      // enqueued tasks stay in `pendingQueue` instead of being
      // dispatched immediately. Without this the worker would grab
      // them before shutdown lands.
      // eslint-disable-next-line @typescript-eslint/no-explicit-any
      const ws = (pool as any).workers as Array<{ ready: boolean }>;
      ws[0].ready = false;

      // Kick off a 5-file batch. With the worker not-ready, all 5
      // tasks land in pendingQueue and the Promise.all stays pending.
      const batchP = pool.lintBatch(
        [1, 2, 3, 4, 5].map((i) => ({
          filePath: `q${i}.ts`,
          frame: projectFrame('fixture.ts', 'const x = null;\n'),
          rules: { 'local/no-null': { options: [] } },
          collectFixes: false,
          suggestionsMode: 'off',
          configKey: LOCAL_CONFIG_DIR,
        })),
      );

      // lintBatch enqueues synchronously before returning its Promise. Assert
      // that state directly instead of sleeping and hoping the scheduler ran.
      // eslint-disable-next-line @typescript-eslint/no-explicit-any
      expect((pool as any).pendingQueue.length).toBe(5);

      // Tear down. shutdown() must drain pendingQueue and resolve
      // every queued task with the 'shutdown' marker.
      await pool.shutdown();
      const result = await batchP;
      expect(result).toHaveLength(5);
      for (const r of result) {
        expect(r.parseError).toBe('shutdown');
        expect(r.diagnostics).toEqual([]);
        expect(r.cancelled).toBe(false);
      }
      // No leaked worker slot.
      // eslint-disable-next-line @typescript-eslint/no-explicit-any
      expect((pool as any).workers.length).toBe(0);
      // No leaked queue entries.
      // eslint-disable-next-line @typescript-eslint/no-explicit-any
      expect((pool as any).pendingQueue.length).toBe(0);
    });

    // Driving every slot past its respawn cap (crashCount=cap + terminate)
    // drains the in-flight batch as parseError:pool_degraded. The terminate of
    // an native-loaded worker can native-abort on Windows — run it isolated (see
    // ./pool-isolation). The in-child asserts pin the pool_degraded drain.
    test(
      'all workers degraded → pendingQueue drains as parseError:pool_degraded (no hang)',
      async () => {
        const r = await runPoolScenario('all-degraded');
        expect(r.verdict, formatScenarioFailure(r)).toBe('PASS');
      },
      POOL_SCENARIO_OUTER_DEADLOCK_SENTINEL_MS,
    );

    // Queue-model regression suite — five tests pinning the design
    // properties that the Finding 3 refactor introduced.

    test('queue: timers start only when each queued task is dispatched', async () => {
      // Pre-refactor every queued task armed its deadline synchronously.
      // The queue model must dispatch only one task per worker and assign each
      // queued task's deadline only when a worker takes it, monitored by one
      // shared periodic sweep timer that stops when idle.
      const nonFiringTaskTimeoutMs = 24 * 60 * 60 * 1_000;
      const pool = new WorkerPool({
        configs: [],
        taskTimeoutMs: nonFiringTaskTimeoutMs,
      });
      const internals = pool as any;
      const worker = new QueueFakeWorker();
      const slot = {
        id: 0,
        worker,
        ready: true,
        exited: false,
        respawning: false,
        inflight: new Map(),
        crashCount: 0,
      };
      internals.opts.workerCount = 1;
      internals.workers = [slot];
      internals.attachOngoingHandlers(slot);

      const tasks: LintTask[] = [];
      for (let i = 0; i < 20; i++) {
        tasks.push({
          filePath: `f${i}.ts`,
          frame: projectFrame('fixture.ts', 'const x = null;\n'),
          rules: { 'local/no-null': { options: [] } },
          collectFixes: false,
          suggestionsMode: 'off',
          configKey: LOCAL_CONFIG_DIR,
        });
      }
      const originalDispatch = internals.dispatchToWorker;
      const sweepTimers: NodeJS.Timeout[] = [];
      let perTaskSetTimeouts = 0;
      let dispatchCalls = 0;
      internals.dispatchToWorker = function (...args: unknown[]) {
        dispatchCalls++;
        const originalSetTimeout = globalThis.setTimeout;
        const originalSetInterval = globalThis.setInterval;
        globalThis.setTimeout = ((
          callback: (...callbackArgs: any[]) => void,
          delay?: number,
          ...callbackArgs: any[]
        ) => {
          if (delay === nonFiringTaskTimeoutMs) perTaskSetTimeouts++;
          return originalSetTimeout(callback, delay, ...callbackArgs);
        }) as typeof setTimeout;
        globalThis.setInterval = ((
          callback: (...callbackArgs: any[]) => void,
          delay?: number,
          ...callbackArgs: any[]
        ) => {
          const handle = originalSetInterval(callback, delay, ...callbackArgs);
          handle.unref();
          sweepTimers.push(handle);
          return handle;
        }) as typeof setInterval;
        try {
          return originalDispatch.apply(this, args);
        } finally {
          globalThis.setTimeout = originalSetTimeout;
          globalThis.setInterval = originalSetInterval;
        }
      };

      try {
        const resultsPromise = pool.lintBatch(tasks);
        expect(dispatchCalls).toBe(1);
        expect(perTaskSetTimeouts).toBe(0);
        expect(sweepTimers).toHaveLength(1);
        expect(internals.pendingQueue).toHaveLength(19);
        expect(slot.inflight.size).toBe(1);

        let prevDeadline = 0;
        for (let i = 0; i < tasks.length; i++) {
          expect(sweepTimers).toHaveLength(1);
          expect(internals.pendingQueue).toHaveLength(tasks.length - i - 1);
          expect(worker.posted).toHaveLength(i + 1);
          const message = worker.posted[i] as {
            kind: string;
            taskId: number;
          };
          expect(message.kind).toBe('task');
          const pending = slot.inflight.get(message.taskId) as {
            deadline: number;
          };
          expect(pending.deadline).toBeGreaterThanOrEqual(prevDeadline);
          prevDeadline = pending.deadline;
          worker.emit('message', {
            kind: 'result',
            taskId: message.taskId,
            result: {
              filePath: tasks[i].filePath,
              diagnostics: [{ ruleName: 'local/no-null' }],
              fixes: [],
              suggestionsCount: 0,
              cancelled: false,
            },
          });
        }

        const results = await resultsPromise;
        expect(dispatchCalls).toBe(20);
        expect(perTaskSetTimeouts).toBe(0);
        expect(sweepTimers).toHaveLength(1);
        expect(internals.timeoutSweepTimer).toBeUndefined();
        expect(
          (
            sweepTimers[0] as unknown as {
              _destroyed?: boolean;
            }
          )._destroyed,
        ).toBe(true);
        expect(results).toHaveLength(20);
        for (const result of results) {
          expect(result.parseError).toBeUndefined();
          expect(result.diagnostics).toHaveLength(1);
        }
      } finally {
        internals.dispatchToWorker = originalDispatch;
        for (const handle of sweepTimers) clearInterval(handle);
        await pool.shutdown();
      }
    });

    test('queue: kickQueue is idempotent + safe with empty queue', async () => {
      // kickQueue gets called from multiple async paths (result
      // handler, exit handler, lintBatch, postMessage_failed); a
      // bug that double-dispatches a task or trips on an empty queue
      // would surface as either an extra postMessage (file double-
      // linted) or an exception. Hammer it.
      const pool = new WorkerPool({
        configs: localConfigs,
        workerCount: 2,
      });
      await pool.init();
      try {
        // No queued tasks — repeated kicks must be no-ops.
        for (let i = 0; i < 20; i++) {
          // eslint-disable-next-line @typescript-eslint/no-explicit-any
          (pool as any).kickQueue();
        }
        // Now actually lint — pool should still work normally.
        const r = await pool.lintBatch([
          {
            filePath: 'a.ts',
            frame: projectFrame('fixture.ts', 'const x = null;\n'),
            rules: { 'local/no-null': { options: [] } },
            collectFixes: false,
            suggestionsMode: 'off',
            configKey: LOCAL_CONFIG_DIR,
          },
        ]);
        expect(r).toHaveLength(1);
        // Single file, single `null` literal → exactly ONE diagnostic.
        // `toBe(1)` (not `> 0`) catches a kickQueue double-dispatch that
        // would re-lint the file and surface duplicate diagnostics.
        expect(r[0].diagnostics.length).toBe(1);
      } finally {
        await pool.shutdown();
      }
    });

    test('queue: when batch size > worker count, all tasks complete (backpressure)', async () => {
      // 30 tasks on 2 workers — only 2 inflight at a time, the
      // remaining 28 sit in pendingQueue and get dispatched as
      // workers complete. Pre-refactor, all 30 were postMessage'd
      // immediately, the worker postMessage queue grew, later tasks
      // raced their timer. This test verifies backpressure works
      // without artificial timing assumptions.
      const pool = new WorkerPool({
        configs: localConfigs,
        workerCount: 2,
      });
      await pool.init();
      try {
        const tasks: LintTask[] = [];
        for (let i = 0; i < 30; i++) {
          tasks.push({
            filePath: `bp${i}.ts`,
            frame: projectFrame('fixture.ts', 'const x = null;\n'),
            rules: { 'local/no-null': { options: [] } },
            collectFixes: false,
            suggestionsMode: 'off',
            configKey: LOCAL_CONFIG_DIR,
          });
        }
        const results = await pool.lintBatch(tasks);
        expect(results).toHaveLength(30);
        // Every task ran successfully — no parseError, and each file's
        // single `null` literal yields exactly ONE diagnostic. `toBe(1)`
        // (not `> 0`) additionally catches a backpressure/queue-reuse
        // regression that double-dispatches a file (→ 2 diagnostics).
        for (const r of results) {
          expect(r.parseError).toBeUndefined();
          expect(r.diagnostics.length).toBe(1);
        }
      } finally {
        await pool.shutdown();
      }
    });

    // A SECOND batch issued AFTER the pool settled into the terminal degraded
    // state must also resolve pool_degraded (not hang) — Fix A. Reaching that
    // state needs a forced terminate of an native-loaded worker, which can
    // native-abort on Windows, so run it isolated (see ./pool-isolation). The
    // in-child asserts pin the terminal-state sanity checks and both drains.
    test(
      'lintBatch issued AFTER the pool settled into the terminal degraded state resolves as pool_degraded (does not hang)',
      async () => {
        const r = await runPoolScenario('lint-batch-after-degraded');
        expect(r.verdict, formatScenarioFailure(r)).toBe('PASS');
      },
      POOL_SCENARIO_OUTER_DEADLOCK_SENTINEL_MS,
    );

    test('built @rslint/core/eslint-plugin entry executes overlapping requests concurrently across four real worker threads whether submitted sequentially or from onTaskDispatched', async () => {
      const builtEntryUrl = pathToFileURL(
        path.resolve(__dirname, '../../../rslint/dist/eslint-plugin/index.js'),
      ).href;
      const { WorkerPool: BuiltWorkerPool } = (await import(
        /* rspackIgnore: true */ builtEntryUrl
      )) as typeof import('../../../rslint/src/eslint-plugin/index.js');

      const tmpRoot = fs.mkdtempSync(
        path.join(os.tmpdir(), 'rslint-worker-threads-'),
      );
      tempDirs.push(tmpRoot);
      const pluginPath = path.join(tmpRoot, 'thread-plugin.mjs');
      const configPath = path.join(tmpRoot, 'rslint.config.mjs');
      fs.writeFileSync(
        pluginPath,
        [
          "import fs from 'node:fs';",
          "import path from 'node:path';",
          "import { threadId } from 'node:worker_threads';",
          '',
          'const waitSlot = new Int32Array(new SharedArrayBuffer(4));',
          '',
          'export default {',
          "  meta: { name: 'thread-plugin', version: '1.0.0' },",
          '  rules: {',
          "    'concurrent-threads': {",
          '      meta: {',
          "        type: 'problem',",
          '        schema: [',
          '          {',
          "            type: 'object',",
          '            properties: {',
          "              barrierDir: { type: 'string' },",
          "              expectedThreads: { type: 'number' },",
          "              deadlineMs: { type: 'number' },",
          '            },',
          '            additionalProperties: false,',
          '          },',
          '        ],',
          '      },',
          '      create(context) {',
          '        const { barrierDir, expectedThreads, deadlineMs } = context.options[0];',
          '        return {',
          '          Program(node) {',
          "            const reachedPath = path.join(barrierDir, 'reached');",
          '            const activePath = path.join(barrierDir, `active-${threadId}`);',
          '            let reached = fs.existsSync(reachedPath);',
          '            if (!reached) {',
          "              fs.writeFileSync(activePath, '');",
          '              try {',
          '                while (!reached && Date.now() < deadlineMs) {',
          '                  const activeCount = fs',
          '                    .readdirSync(barrierDir)',
          "                    .filter((name) => name.startsWith('active-')).length;",
          '                  if (activeCount >= expectedThreads) {',
          "                    fs.writeFileSync(reachedPath, '');",
          '                    reached = true;',
          '                    break;',
          '                  }',
          '                  if (fs.existsSync(reachedPath)) {',
          '                    reached = true;',
          '                    break;',
          '                  }',
          '                  Atomics.wait(waitSlot, 0, 0, 10);',
          '                }',
          '                if (!reached && fs.existsSync(reachedPath)) {',
          '                  reached = true;',
          '                }',
          '              } finally {',
          '                fs.rmSync(activePath, { force: true });',
          '              }',
          '            }',
          '            context.report({',
          '              node,',
          '              message: reached',
          '                ? `concurrent:${threadId}`',
          '                : `barrier-timeout:${threadId}`,',
          '            });',
          '          },',
          '        };',
          '      },',
          '    },',
          '  },',
          '};',
          '',
        ].join('\n'),
      );
      fs.writeFileSync(
        configPath,
        [
          "import threadPlugin from './thread-plugin.mjs';",
          '',
          'export default [',
          '  {',
          '    plugins: { thread: threadPlugin },',
          "    rules: { 'thread/concurrent-threads': 'error' },",
          '  },',
          '];',
          '',
        ].join('\n'),
      );

      const parallelismSpy = rs
        .spyOn(os, 'availableParallelism')
        .mockReturnValue(8);
      try {
        const expectedFiles = Array.from(
          { length: 5 },
          (_, i) => `dispatch-${i}.ts`,
        );
        const prebuiltFrames = expectedFiles.map((filePath, i) =>
          projectFrame(filePath, `const x${i} = ${i};\n`),
        );

        for (const mode of [
          'sequential',
          'chained-dispatch',
          'fanout-dispatch',
        ] as const) {
          const barrierDir = path.join(tmpRoot, `barrier-${mode}`);
          fs.mkdirSync(barrierDir);
          const pool = new BuiltWorkerPool({
            configs: [{ configPath, configDirectory: tmpRoot }],
          });
          await pool.init();
          try {
            const deadlineMs = Date.now() + 5_000;
            const tasks: LintTask[] = expectedFiles.map((filePath, i) => ({
              filePath,
              frame: prebuiltFrames[i],
              rules: {
                'thread/concurrent-threads': {
                  options: [{ barrierDir, expectedThreads: 4, deadlineMs }],
                },
              },
              collectFixes: false,
              suggestionsMode: 'off',
              configKey: tmpRoot,
            }));
            const batches: Array<ReturnType<typeof pool.lintBatch>> = new Array(
              tasks.length,
            );
            if (mode === 'sequential') {
              for (let i = 0; i < tasks.length; i++) {
                batches[i] = pool.lintBatch([tasks[i]]);
              }
            } else if (mode === 'chained-dispatch') {
              const submitFrom = (index: number) => {
                batches[index] = pool.lintBatch(
                  [tasks[index]],
                  index + 1 < tasks.length
                    ? () => submitFrom(index + 1)
                    : undefined,
                );
              };
              submitFrom(0);
            } else {
              batches[0] = pool.lintBatch([tasks[0]], () => {
                for (let i = 1; i < tasks.length; i++) {
                  batches[i] = pool.lintBatch([tasks[i]]);
                }
              });
            }

            const results = (await Promise.all(batches)).flat();
            expect(
              results.map((r) => ({
                filePath: r.filePath,
                cancelled: r.cancelled,
                parseError: r.parseError,
                rules: r.diagnostics.map((d) => d.ruleName),
              })),
            ).toEqual(
              expectedFiles.map((filePath) => ({
                filePath,
                cancelled: false,
                parseError: undefined,
                rules: ['thread/concurrent-threads'],
              })),
            );
            const diagnostics = results.flatMap((r) => r.diagnostics);
            expect(diagnostics).toHaveLength(5);
            for (const d of diagnostics) {
              expect(d.message).toMatch(/^concurrent:\d+$/);
            }
            expect(new Set(diagnostics.map((d) => d.message)).size).toBe(4);
          } finally {
            await pool.shutdown();
          }
        }
      } finally {
        parallelismSpy.mockRestore();
      }
    }, 20_000);
  },
);
