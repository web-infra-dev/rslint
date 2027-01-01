import { execFileSync } from 'node:child_process';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { describe, expect, rs, test } from 'rstack/test';
import ts from 'typescript';
import { TYPESCRIPT_COMPILER_DATA } from '../src/languages/js/type-service-compiler-data.generated.js';
import { encodeBinaryTypeQuery } from '../src/languages/js/type-service-request-codec.js';
import { createPluginLintHostWithRpc } from '../src/eslint-plugin/host.js';
import * as workerPoolMod from '../src/eslint-plugin/worker-pool.js';
import { PluginTypeServices } from '../src/eslint-plugin/type-service-host.js';
import {
  HostTypeBridge,
  recordReplyTransfers,
} from '../src/eslint-plugin/type-service-bridge.js';
import { WorkerTypeServices } from '../src/eslint-plugin/type-service-worker.js';
import * as bindingMod from '../src/native/binding.js';
import type {
  MemoryArena,
  NativeBinding,
  RpcSlotClient,
  WorkerRpcDescriptor,
} from '../src/native/binding.js';
import { FrameCancelled } from '../src/languages/js/frame.js';
import {
  BRIDGE_CONTROL_BYTES,
  BRIDGE_WAKE_IDX,
  type TypeServiceBridgeReplyEnvelope,
  type TypeServiceWorkerResponse,
} from '../src/eslint-plugin/plugin/type-service-protocol.js';
import {
  MessageChannel,
  receiveMessageOnPort,
  type MessagePort,
} from 'node:worker_threads';
import {
  resolveNativeTypeServiceReply,
  resolveTypeServiceReply,
} from '../src/internal/plugin-type-service.js';
import {
  SharedByteBudget,
  TypeServiceClient,
  typeQueryKey,
} from '../src/languages/js/type-service.js';
import { recordQueryKey } from '../src/languages/js/type-service-protocol.js';
import { TypePacketReader } from '../src/languages/js/type-service-codec.js';
import {
  FileSyntaxViews,
  GenerationSyntaxViews,
} from '../src/languages/js/type-service-syntax.js';
import type { DecodedFrame } from '../src/languages/js/frame.js';
import type { ESTreeNode } from '../src/languages/js/types.js';
import type { TypeServiceProjection } from '../src/languages/js/type-service-protocol.js';
import {
  createSignatureView,
  createSymbolView,
  createTypeView,
  type ViewHost,
} from '../src/languages/js/type-service-views.js';
import type {
  TypeServiceHostRequest,
  TypeServiceHostResponse,
} from '../src/eslint-plugin/plugin/type-service-protocol.js';

function forwardEnum(
  table: Record<string, string | number>,
): Record<string, number> {
  const result: Record<string, number> = {};
  for (const [key, value] of Object.entries(table)) {
    if (typeof value === 'number') {
      result[key] = value;
    }
  }
  return result;
}

describe('TYPESCRIPT_COMPILER_DATA', () => {
  test('matches devDependencies typescript compiler data and stays in sync with generator', () => {
    const genScript = path.resolve(
      path.dirname(fileURLToPath(import.meta.url)),
      '../../../scripts/gen-type-service-enums.mjs',
    );
    execFileSync(process.execPath, [genScript, '--check'], {
      stdio: 'pipe',
    });

    expect(TYPESCRIPT_COMPILER_DATA.SyntaxKind).toEqual(
      forwardEnum(ts.SyntaxKind),
    );
    expect(TYPESCRIPT_COMPILER_DATA.TypeFlags).toEqual(
      forwardEnum(ts.TypeFlags),
    );
    expect(TYPESCRIPT_COMPILER_DATA.ObjectFlags).toEqual(
      forwardEnum(ts.ObjectFlags),
    );
    expect(TYPESCRIPT_COMPILER_DATA.NodeFlags).toEqual(
      forwardEnum(ts.NodeFlags),
    );
    expect(TYPESCRIPT_COMPILER_DATA.JsxEmit).toEqual(forwardEnum(ts.JsxEmit));
    expect(TYPESCRIPT_COMPILER_DATA.ModuleDetectionKind).toEqual(
      forwardEnum(ts.ModuleDetectionKind),
    );
    expect(TYPESCRIPT_COMPILER_DATA.ScriptTarget).toEqual(
      forwardEnum(ts.ScriptTarget),
    );
    expect(Array.isArray(TYPESCRIPT_COMPILER_DATA.builderEmitFlags)).toBe(true);
    expect(TYPESCRIPT_COMPILER_DATA.builderEmitFlags).toHaveLength(8);
    expect(TYPESCRIPT_COMPILER_DATA.jsDocKinds.FunctionDeclaration).toBe(true);
    expect(TYPESCRIPT_COMPILER_DATA.jsDocKinds.ModuleBlock).toBe(true);
  });
});

describe('PluginTypeServices', () => {
  const descriptor = {
    generation: 1,
    currentDirectory: '/repo',
    compilerOptions: {},
    languageVersion: ts.ScriptTarget.LatestStandard,
    sources: [],
  };

  test('leader cancellation does not poison concurrent follower opening the same session', async () => {
    const host = new PluginTypeServices();
    let openCalls = 0;
    let openSignal: AbortSignal | undefined;
    let resolveOpen!: (res: TypeServiceHostResponse) => void;
    const openDeferred = new Promise<TypeServiceHostResponse>((resolve) => {
      resolveOpen = resolve;
    });

    const transport = async (
      req: TypeServiceHostRequest,
      signal?: AbortSignal,
    ): Promise<TypeServiceHostResponse> => {
      if (req.open) {
        openCalls++;
        openSignal = signal;
        return openDeferred;
      }
      if (req.projection) {
        return {
          projection: {
            origins: [],
            reverse: {},
            aliases: null,
            tree: new Uint8Array([1, 2, 3]),
          },
        };
      }
      return {};
    };

    const leaderAbort = new AbortController();
    const followerAbort = new AbortController();

    const leaderPromise = host.query(
      { session: 's1', generation: 1, open: true, projection: '/repo/a.ts' },
      leaderAbort.signal,
      transport,
    );
    const followerPromise = host.query(
      { session: 's1', generation: 1, open: true, projection: '/repo/b.ts' },
      followerAbort.signal,
      transport,
    );

    leaderAbort.abort();
    await expect(leaderPromise).rejects.toMatchObject({ name: 'AbortError' });
    expect(openSignal?.aborted).toBe(false);

    resolveOpen({ descriptor });
    const followerResult = await followerPromise;
    expect(openCalls).toBe(1);
    expect(followerResult.descriptor).toEqual(descriptor);
    expect(followerResult.projection?.tree).toEqual(new Uint8Array([1, 2, 3]));
    host.close();
  });

  test('leader per-file projection failure does not fail concurrent follower', async () => {
    const host = new PluginTypeServices();
    const transport = async (
      req: TypeServiceHostRequest,
    ): Promise<TypeServiceHostResponse> => {
      if (req.open) return { descriptor };
      if (req.projection === '/repo/a.ts') {
        throw new Error('broken projection for a.ts');
      }
      return {
        projection: {
          origins: [],
          reverse: {},
          aliases: null,
          tree: new Uint8Array([4, 5]),
        },
      };
    };

    const ac = new AbortController();
    const [aResult, bResult] = await Promise.allSettled([
      host.query(
        { session: 's2', generation: 1, open: true, projection: '/repo/a.ts' },
        ac.signal,
        transport,
      ),
      host.query(
        { session: 's2', generation: 1, open: true, projection: '/repo/b.ts' },
        ac.signal,
        transport,
      ),
    ]);

    expect(aResult.status).toBe('rejected');
    expect(bResult.status).toBe('fulfilled');
    if (bResult.status === 'fulfilled') {
      expect(bResult.value.descriptor).toEqual(descriptor);
      expect(bResult.value.projection?.tree).toEqual(new Uint8Array([4, 5]));
    }
    host.close();
  });

  test('aborting all waiters aborts the underlying open transport signal and cleans session state', async () => {
    const host = new PluginTypeServices();
    let openSignal: AbortSignal | undefined;
    let openCalls = 0;

    const transport = async (
      req: TypeServiceHostRequest,
      signal?: AbortSignal,
    ): Promise<TypeServiceHostResponse> => {
      if (req.open) {
        openCalls++;
        if (openCalls === 1) {
          openSignal = signal;
          return new Promise(() => {
            // intentionally hangs until aborted
          });
        }
        return { descriptor };
      }
      return {};
    };

    const firstAbort = new AbortController();
    const first = host.query(
      { session: 's3', generation: 1, open: true },
      firstAbort.signal,
      transport,
    );
    firstAbort.abort();
    await expect(first).rejects.toMatchObject({ name: 'AbortError' });
    expect(openSignal?.aborted).toBe(true);

    const retry = await host.query(
      { session: 's3', generation: 1, open: true },
      new AbortController().signal,
      transport,
    );
    expect(openCalls).toBe(2);
    expect(retry.descriptor).toEqual(descriptor);
    host.close();
  });

  test('caches cacheable queries across workers without extra transport calls and clears on retire', async () => {
    const host = new PluginTypeServices();
    let queryCalls = 0;
    const transport = async (
      req: TypeServiceHostRequest,
    ): Promise<TypeServiceHostResponse> => {
      if (req.open) return { descriptor };
      if (req.queries) {
        queryCalls++;
        return {
          packets: req.queries.map(
            (_, idx) => new Uint8Array([queryCalls, idx]),
          ),
        };
      }
      return {};
    };

    const ac = new AbortController();
    await host.query(
      { session: 'cache-1', generation: 1, open: true },
      ac.signal,
      transport,
    );

    // Non-cacheable queries always hit transport.
    await host.query(
      {
        session: 'cache-1',
        generation: 1,
        queries: [{ generation: 1, op: 'semanticDiagnostics', args: {} }],
      },
      ac.signal,
      transport,
    );
    await host.query(
      {
        session: 'cache-1',
        generation: 1,
        queries: [{ generation: 1, op: 'semanticDiagnostics', args: {} }],
      },
      ac.signal,
      transport,
    );
    expect(queryCalls).toBe(2);

    // First cacheable query populates the bounded host cache; repeat hits memory.
    const first = await host.query(
      {
        session: 'cache-1',
        generation: 1,
        queries: [{ generation: 1, op: 'void', args: {} }],
      },
      ac.signal,
      transport,
    );
    const second = await host.query(
      {
        session: 'cache-1',
        generation: 1,
        queries: [{ generation: 1, op: 'void', args: {} }],
      },
      ac.signal,
      transport,
    );
    expect(queryCalls).toBe(3);
    expect(second.packets).toEqual(first.packets);

    // Retiring removes the session and rejects further non-open queries.
    host.retire(['cache-1']);
    await expect(
      host.query(
        {
          session: 'cache-1',
          generation: 1,
          queries: [{ generation: 1, op: 'void', args: {} }],
        },
        ac.signal,
        transport,
      ),
    ).rejects.toMatchObject({ name: 'TypeServiceClosedError' });
    host.close();
  });

  test('validates syntaxOnly descriptor generation and avoids invoking transport when already aborted', async () => {
    const host = new PluginTypeServices();
    let calls = 0;
    const transport = async (): Promise<TypeServiceHostResponse> => {
      calls++;
      return {
        descriptor: { ...descriptor, generation: 99 },
      };
    };

    const aborted = new AbortController();
    aborted.abort();
    await expect(
      host.query(
        { session: 's-abort', generation: 1, open: true },
        aborted.signal,
        transport,
      ),
    ).rejects.toMatchObject({ name: 'AbortError' });
    expect(calls).toBe(0);

    await expect(
      host.query(
        { session: 's-syntax', generation: 1, open: true, syntaxOnly: true },
        new AbortController().signal,
        transport,
      ),
    ).rejects.toThrow(/missing or foreign type service descriptor/);
    host.close();
  });

  test('concurrent open+projection closed status and host.close() surface TypeServiceClosedError instead of AbortError', async () => {
    // Case 1: projection returns status:'closed' before open settles.
    const host1 = new PluginTypeServices();
    let resolveOpen!: (res: TypeServiceHostResponse) => void;
    const transport1 = async (
      req: TypeServiceHostRequest,
    ): Promise<TypeServiceHostResponse> => {
      if (req.open) {
        return new Promise((resolve) => {
          resolveOpen = resolve;
        });
      }
      return { status: 'closed' };
    };
    const p1 = host1.query(
      {
        session: 'race-1',
        generation: 1,
        open: true,
        projection: '/repo/a.ts',
      },
      new AbortController().signal,
      transport1,
    );
    await expect(p1).rejects.toMatchObject({ name: 'TypeServiceClosedError' });
    resolveOpen({ descriptor });
    host1.close();

    // Case 2: host.close() while openSession is in flight.
    const host2 = new PluginTypeServices();
    const transport2 = async (): Promise<TypeServiceHostResponse> =>
      new Promise(() => {
        // intentionally pending until close()
      });
    const p2 = host2.query(
      { session: 'race-2', generation: 1, open: true },
      new AbortController().signal,
      transport2,
    );
    host2.close();
    await expect(p2).rejects.toMatchObject({ name: 'TypeServiceClosedError' });
  });

  test('caches supplemental bundle records, detaches slices, and preserves warm cache when global headroom is tight', async () => {
    const host = new PluginTypeServices();
    const ac = new AbortController();

    // Build a valid 0x31425452 bundle containing a 4-byte primary packet plus
    // one supplemental typeRecord (tag=1, id=42, payload=[9,8,7,6]).
    const primary = new Uint8Array([1, 2, 3, 4]);
    const supplemental = new Uint8Array([9, 8, 7, 6]);
    const bundleBacking = new ArrayBuffer(64);
    const bundleSlice = new Uint8Array(
      bundleBacking,
      8,
      12 + 16 + primary.byteLength + supplemental.byteLength,
    );
    const view = new DataView(
      bundleSlice.buffer,
      bundleSlice.byteOffset,
      bundleSlice.byteLength,
    );
    view.setUint32(0, 0x31425452, true);
    view.setUint32(4, primary.byteLength, true);
    view.setUint32(8, 1, true);
    const packetStart = 12 + 16;
    const suppOffset = packetStart + primary.byteLength;
    view.setUint32(12, 1, true); // tag 1 = typeRecord
    view.setUint32(16, 42, true); // id = 42
    view.setUint32(20, suppOffset, true);
    view.setUint32(24, supplemental.byteLength, true);
    bundleSlice.set(primary, packetStart);
    bundleSlice.set(supplemental, suppOffset);

    let calls = 0;
    const transport = async (
      req: TypeServiceHostRequest,
    ): Promise<TypeServiceHostResponse> => {
      if (req.open) return { descriptor };
      calls++;
      return { packets: req.queries!.map(() => bundleSlice) };
    };

    await host.query(
      { session: 'supp-1', generation: 1, open: true },
      ac.signal,
      transport,
    );
    await host.query(
      {
        session: 'supp-1',
        generation: 1,
        queries: [{ generation: 1, op: 'void', args: {} }],
      },
      ac.signal,
      transport,
    );
    expect(calls).toBe(1);

    // Querying the supplemental typeRecord hits the host cache with zero extra calls,
    // and its cached Uint8Array is detached from the larger 64-byte backing buffer.
    const suppHit = await host.query(
      {
        session: 'supp-1',
        generation: 1,
        queries: [{ generation: 1, op: 'typeRecord', args: { id: 42 } }],
      },
      ac.signal,
      transport,
    );
    expect(calls).toBe(1);
    expect(suppHit.packets).toEqual([supplemental]);
    expect(suppHit.packets![0].buffer.byteLength).toBe(supplemental.byteLength);

    // Fill 4 sessions near the 32 MiB host budget, then attempt to cache a packet
    // larger than remaining global headroom in a 5th session — existing warm entries
    // in the 5th session must not be wiped.
    const sevenMiB = new Uint8Array(7 << 20);
    const bigTransport = async (
      req: TypeServiceHostRequest,
    ): Promise<TypeServiceHostResponse> => {
      if (req.open) return { descriptor };
      return { packets: req.queries!.map(() => sevenMiB) };
    };
    for (const id of ['fill-1', 'fill-2', 'fill-3', 'fill-4']) {
      await host.query(
        { session: id, generation: 1, open: true },
        ac.signal,
        bigTransport,
      );
      await host.query(
        {
          session: id,
          generation: 1,
          queries: [{ generation: 1, op: 'void', args: {} }],
        },
        ac.signal,
        bigTransport,
      );
    }
    // 28 MiB retained across fill-1..4; 4 MiB headroom left globally.
    // Trying to store a 5 MiB packet in supp-1 must NOT evict supp-1's warm cached entries.
    const fiveMiB = new Uint8Array(5 << 20);
    await host.query(
      {
        session: 'supp-1',
        generation: 1,
        queries: [{ generation: 1, op: 'anyType', args: {} }],
      },
      ac.signal,
      async () => ({ packets: [fiveMiB] }),
    );
    const stillWarm = await host.query(
      {
        session: 'supp-1',
        generation: 1,
        queries: [{ generation: 1, op: 'typeRecord', args: { id: 42 } }],
      },
      ac.signal,
      transport,
    );
    expect(calls).toBe(1);
    expect(stillWarm.packets).toEqual([supplemental]);
    host.close();
  });

  test('refreshes LRU recency on cache reads and distinguishes retire() vs close() errors on in-flight queries', async () => {
    const host = new PluginTypeServices();
    const ac = new AbortController();
    let calls = 0;
    const threeMiB = (tag: number) => {
      const buf = new Uint8Array(3 << 20);
      buf[0] = tag;
      return buf;
    };
    const transport = async (
      req: TypeServiceHostRequest,
    ): Promise<TypeServiceHostResponse> => {
      if (req.open) return { descriptor };
      calls++;
      return {
        packets: req.queries!.map((q) =>
          threeMiB((q.args as { id: number }).id),
        ),
      };
    };

    await host.query(
      { session: 'lru-1', generation: 1, open: true },
      ac.signal,
      transport,
    );
    // Insert 1 (3 MiB) and 2 (3 MiB) sequentially under the 8 MiB session cap.
    await host.query(
      {
        session: 'lru-1',
        generation: 1,
        queries: [{ generation: 1, op: 'typeRecord', args: { id: 1 } }],
      },
      ac.signal,
      transport,
    );
    await host.query(
      {
        session: 'lru-1',
        generation: 1,
        queries: [{ generation: 1, op: 'typeRecord', args: { id: 2 } }],
      },
      ac.signal,
      transport,
    );
    // Read 1 so it becomes MRU ahead of 2.
    await host.query(
      {
        session: 'lru-1',
        generation: 1,
        queries: [{ generation: 1, op: 'typeRecord', args: { id: 1 } }],
      },
      ac.signal,
      transport,
    );
    expect(calls).toBe(2);
    // Insert 3 (3 MiB) -> exceeds 8 MiB session cap, must evict 2 (LRU) and retain 1 (MRU).
    await host.query(
      {
        session: 'lru-1',
        generation: 1,
        queries: [{ generation: 1, op: 'typeRecord', args: { id: 3 } }],
      },
      ac.signal,
      transport,
    );
    expect(calls).toBe(3);

    // Reading 1 is still a cache hit; reading 2 misses and invokes transport.
    await host.query(
      {
        session: 'lru-1',
        generation: 1,
        queries: [{ generation: 1, op: 'typeRecord', args: { id: 1 } }],
      },
      ac.signal,
      transport,
    );
    expect(calls).toBe(3);
    await host.query(
      {
        session: 'lru-1',
        generation: 1,
        queries: [{ generation: 1, op: 'typeRecord', args: { id: 2 } }],
      },
      ac.signal,
      transport,
    );
    expect(calls).toBe(4);

    // retire() on an in-flight query rejects with AbortError.
    const hangingTransport = async (
      req: TypeServiceHostRequest,
    ): Promise<TypeServiceHostResponse> => {
      if (req.open) return { descriptor };
      return new Promise(() => {
        /* stays pending until retire/close */
      });
    };
    const pendingRetire = host.query(
      {
        session: 'lru-1',
        generation: 1,
        queries: [{ generation: 1, op: 'typeRecord', args: { id: 99 } }],
      },
      ac.signal,
      hangingTransport,
    );
    host.retire(['lru-1']);
    await expect(pendingRetire).rejects.toMatchObject({ name: 'AbortError' });

    // close() on an in-flight query rejects with TypeServiceClosedError.
    await host.query(
      { session: 'lru-2', generation: 1, open: true },
      ac.signal,
      hangingTransport,
    );
    const pendingClose = host.query(
      {
        session: 'lru-2',
        generation: 1,
        queries: [{ generation: 1, op: 'typeRecord', args: { id: 100 } }],
      },
      ac.signal,
      hangingTransport,
    );
    host.close();
    await expect(pendingClose).rejects.toMatchObject({
      name: 'TypeServiceClosedError',
    });
  });

  test('respects Go non-cacheable RTS6 bit-31 flag, detaches base64 slabs, preserves close() precedence, and aborts in-flight queries', async () => {
    const host = new PluginTypeServices();
    const ac = new AbortController();

    // Build an RTS6 packet with bit 31 set (non-cacheable mutable symbolRecord).
    const nonCacheable = new Uint8Array(12);
    const ncView = new DataView(nonCacheable.buffer);
    ncView.setUint32(0, 0x36535452, true); // "RTS6"
    ncView.setUint32(4, 6 | 0x80000000, true); // packetSymbol | non-cacheable
    ncView.setUint32(8, 0, true);

    let symCalls = 0;
    let directSignal: AbortSignal | undefined;
    const transport = async (
      req: TypeServiceHostRequest,
      signal?: AbortSignal,
    ): Promise<TypeServiceHostResponse> => {
      if (req.open) return { descriptor };
      if (req.queries?.[0].op === 'symbolRecord') {
        symCalls++;
        // Return base64 so we also assert slab detachment on small packets.
        return { packets: [Buffer.from(nonCacheable).toString('base64')] };
      }
      directSignal = signal;
      return new Promise((_resolve, reject) => {
        signal?.addEventListener(
          'abort',
          () => {
            // Simulate an AbortSignal-aware transport rejecting with AbortError
            // ahead of PluginTypeServices' own listener.
            reject(new DOMException('transport aborted', 'AbortError'));
          },
          { once: true },
        );
      });
    };

    await host.query(
      { session: 'guard-1', generation: 1, open: true },
      ac.signal,
      transport,
    );

    const r1 = await host.query(
      {
        session: 'guard-1',
        generation: 1,
        queries: [{ generation: 1, op: 'symbolRecord', args: { id: 5 } }],
      },
      ac.signal,
      transport,
    );
    const r2 = await host.query(
      {
        session: 'guard-1',
        generation: 1,
        queries: [{ generation: 1, op: 'symbolRecord', args: { id: 5 } }],
      },
      ac.signal,
      transport,
    );
    // Bit-31 non-cacheable packet must NEVER be served from host cache.
    expect(symCalls).toBe(2);
    // Decoded base64 packet must be detached from Node's 8 KiB Buffer pool slab.
    expect(r1.packets![0].buffer.byteLength).toBe(nonCacheable.byteLength);
    expect(r2.packets![0].buffer.byteLength).toBe(nonCacheable.byteLength);

    // Direct-bypass semanticDiagnostics query must abort on host.close() and
    // preserve TypeServiceClosedError even when transport rejects with AbortError.
    const diagPromise = host.query(
      {
        session: 'guard-1',
        generation: 1,
        queries: [{ generation: 1, op: 'semanticDiagnostics', args: {} }],
      },
      ac.signal,
      transport,
    );
    host.close();
    expect(directSignal?.aborted).toBe(true);
    await expect(diagPromise).rejects.toMatchObject({
      name: 'TypeServiceClosedError',
    });
  });
});

describe('resolveTypeServiceReply', () => {
  test('resolves zero-copy Uint8Array attachment slices, inline packets, projection, source, and status', () => {
    const backing = new Uint8Array([0, 10, 20, 30, 40, 50]);
    const slice = backing.subarray(2, 5); // [20, 30, 40] with non-zero byteOffset

    const attached = resolveTypeServiceReply({
      kind: 'response',
      id: 1,
      data: {
        projection: {
          origins: [],
          reverse: {},
          aliases: null,
          treeAttachment: 0,
        },
        packetAttachments: [0],
        source: { fileName: '/a.ts', path: '/a.ts', treeAttachment: 0 },
      },
      attachments: [slice],
    });
    expect(Buffer.isBuffer(attached.projection?.tree)).toBe(true);
    expect(attached.projection?.tree).toEqual(Buffer.from([20, 30, 40]));
    expect((attached.projection?.tree as Buffer).buffer).toBe(backing.buffer);
    expect(attached.packets).toEqual([Buffer.from([20, 30, 40])]);
    expect(attached.source?.tree).toEqual(Buffer.from([20, 30, 40]));

    const inlineBase64 = Buffer.from([1, 2, 3]).toString('base64');
    const inlineAndMeta = resolveTypeServiceReply({
      kind: 'response',
      id: 2,
      data: {
        packets: [inlineBase64],
        source: { fileName: '/meta.ts', path: '/meta.ts' },
      },
    });
    expect(inlineAndMeta.packets).toEqual([inlineBase64]);
    expect(inlineAndMeta.source).toEqual({
      fileName: '/meta.ts',
      path: '/meta.ts',
      tree: undefined,
    });

    const closed = resolveTypeServiceReply({
      kind: 'response',
      id: 3,
      data: { status: 'closed' },
    });
    expect(closed.status).toBe('closed');

    expect(() =>
      resolveTypeServiceReply({
        kind: 'response',
        id: 4,
        data: { packetAttachments: [1] },
        attachments: [slice],
      }),
    ).toThrow(/invalid type service attachment index/);

    expect(() =>
      resolveTypeServiceReply({
        kind: 'response',
        id: 5,
        data: { packetAttachments: [0] },
        attachments: ['not-binary'],
      }),
    ).toThrow(/not binary/);
  });
});

describe('encodeBinaryTypeQuery', () => {
  test('encodes compact binary shapes, UTF-16 lone surrogates, tokens, optional flags, and excludes ProgramRequest/suggestionDiagnostics', () => {
    const dst = new Uint8Array(4096);
    const files = new Map<string, number>([['/repo/a.ts', 2]]);

    // Excluded ops return 0 so callers fall back to HostTypeBridge.
    expect(
      encodeBinaryTypeQuery(
        dst,
        'demo',
        { generation: 1, op: 'rootFileNames', args: {} },
        files,
      ),
    ).toBe(0);
    expect(
      encodeBinaryTypeQuery(
        dst,
        'demo',
        {
          generation: 1,
          op: 'suggestionDiagnostics',
          args: { node: { file: '/repo/a.ts', index: 1 } },
        },
        files,
      ),
    ).toBe(0);

    // Compact NodeRequest with indexed file + token + skipRecords.
    const n1 = encodeBinaryTypeQuery(
      dst,
      'demo-1',
      {
        generation: 7,
        op: 'type',
        skipRecords: true,
        args: {
          node: {
            file: '/repo/a.ts',
            index: 42,
            token: { kind: 80, pos: 10, end: 15 },
          },
        },
      },
      files,
    );
    expect(n1).toBe(2 + 6 + 4 + 1 + 1 + 4 + 4 + 1 + 12);
    const view = new DataView(dst.buffer);
    expect(view.getUint16(0, true)).toBe(6);
    expect(view.getUint32(8, true)).toBe(7);
    expect(dst[12]).toBe(1); // skipRecords
    expect(dst[13]).toBe(20); // op 'type'
    expect(view.getUint32(14, true)).toBe(2); // fileIdx
    expect(view.getUint32(18, true)).toBe(42);
    expect(dst[22]).toBe(1); // hasToken

    // PropertyRequest with lone UTF-16 surrogate uses UTF-16 flag (bit 31).
    const n2 = encodeBinaryTypeQuery(
      dst,
      's',
      {
        generation: 1,
        op: 'property',
        args: { id: 9, name: [0x61, 0xd800, 0x62] },
      },
      files,
    );
    expect(n2).toBe(2 + 1 + 4 + 1 + 1 + 4 + 4 + 6);
    expect(view.getUint32(13, true)).toBe(0x8000_0003);
    expect(view.getUint16(19, true)).toBe(0xd800);

    // PrintRequest distinguishes undefined flags vs explicit flags: 0.
    const nNil = encodeBinaryTypeQuery(
      dst,
      's',
      {
        generation: 1,
        op: 'typeString',
        args: { id: 5, node: undefined, flags: undefined },
      },
      files,
    );
    const nZero = encodeBinaryTypeQuery(
      dst,
      's',
      {
        generation: 1,
        op: 'typeString',
        args: { id: 5, node: undefined, flags: 0 },
      },
      files,
    );
    expect(nZero).toBe(nNil + 4);

    // Tiny buffer overflow cleanly returns 0 without throwing.
    expect(
      encodeBinaryTypeQuery(
        new Uint8Array(8),
        'demo-1',
        { generation: 1, op: 'void', args: {} },
        files,
      ),
    ).toBe(0);

    // Empty session is rejected and repeated calls with the same session/dst
    // reuse the cached writer and session bytes without corrupting output.
    expect(
      encodeBinaryTypeQuery(
        dst,
        '',
        { generation: 1, op: 'void', args: {} },
        files,
      ),
    ).toBe(0);
    const repeatA = encodeBinaryTypeQuery(
      dst,
      'session-repeat',
      { generation: 3, op: 'stringType', args: {} },
      files,
    );
    const snapA = dst.slice(0, repeatA);
    const repeatB = encodeBinaryTypeQuery(
      dst,
      'session-repeat',
      { generation: 3, op: 'stringType', args: {} },
      files,
    );
    expect(repeatB).toBe(repeatA);
    expect(dst.slice(0, repeatB)).toEqual(snapA);

    // Non-ASCII and long (> 256 byte) sessions encode accurately.
    const utf8Session = '会话-αβ';
    const utf8Len = encodeBinaryTypeQuery(
      dst,
      utf8Session,
      { generation: 2, op: 'numberType', args: {} },
      files,
    );
    expect(utf8Len).toBe(
      2 + Buffer.byteLength(utf8Session, 'utf8') + 4 + 1 + 1,
    );
    const longSession = 's'.repeat(300);
    const longLen = encodeBinaryTypeQuery(
      dst,
      longSession,
      { generation: 2, op: 'numberType', args: {} },
      files,
    );
    expect(longLen).toBe(2 + 300 + 4 + 1 + 1);

    // Reentrant encoding (both to a distinct buffer and to the same buffer)
    // does not alias the cached BinaryWriter's cursor position.
    const innerDst = new Uint8Array(256);
    let innerDistinctLen = 0;
    let innerSameLen = 0;
    const rawPayload = {
      generation: 1,
      op: 'stringLiteralType' as const,
      args: { value: [65] },
    };
    const expectedOuterLen =
      2 +
      'outer'.length +
      4 +
      1 +
      1 +
      Buffer.byteLength(JSON.stringify(rawPayload), 'utf8');
    const reentrantDistinct = {
      ...rawPayload,
      toJSON() {
        innerDistinctLen = encodeBinaryTypeQuery(
          innerDst,
          'inner',
          { generation: 9, op: 'void', args: {} },
          files,
        );
        return rawPayload;
      },
    };
    const outerDistinctLen = encodeBinaryTypeQuery(
      dst,
      'outer',
      reentrantDistinct,
      files,
    );
    expect(innerDistinctLen).toBe(2 + 5 + 4 + 1 + 1);
    expect(innerDst[2 + 5 + 4 + 1]).toBe(15); // op 'void'
    expect(outerDistinctLen).toBe(expectedOuterLen);
    expect(dst[2 + 5 + 4 + 1]).toBe(255); // OP_RAW_JSON

    const reentrantSame = {
      ...rawPayload,
      toJSON() {
        innerSameLen = encodeBinaryTypeQuery(
          dst,
          'inner',
          { generation: 9, op: 'void', args: {} },
          files,
        );
        return rawPayload;
      },
    };
    const outerSameLen = encodeBinaryTypeQuery(
      dst,
      'outer',
      reentrantSame,
      files,
    );
    expect(innerSameLen).toBe(2 + 5 + 4 + 1 + 1);
    // Outer writer's pos stays isolated even when inner reentered on the same dst.
    expect(outerSameLen).toBe(expectedOuterLen);

    // Zero-length dst returns 0 cleanly without throwing.
    expect(
      encodeBinaryTypeQuery(
        new Uint8Array(0),
        's',
        { generation: 1, op: 'void', args: {} },
        files,
      ),
    ).toBe(0);

    // An exception thrown mid-encode resets `inUse` so subsequent encodes on the same dst succeed.
    expect(() =>
      encodeBinaryTypeQuery(
        dst,
        's',
        {
          generation: 1,
          op: 'stringLiteralType',
          args: { value: [65] },
          toJSON() {
            throw new Error('boom in toJSON');
          },
        } as Parameters<typeof encodeBinaryTypeQuery>[2],
        files,
      ),
    ).toThrow('boom in toJSON');
    expect(
      encodeBinaryTypeQuery(
        dst,
        's',
        { generation: 1, op: 'void', args: {} },
        files,
      ),
    ).toBe(2 + 1 + 4 + 1 + 1);

    // Resizable ArrayBuffer bypasses writerCache so grow/shrink never uses stale DataView bounds.
    type ResizableArrayBufferCtor = new (
      byteLength: number,
      options: { maxByteLength: number },
    ) => ArrayBuffer & { resize(newByteLength: number): void };
    const ResizableArrayBuffer =
      ArrayBuffer as unknown as ResizableArrayBufferCtor;
    const resizableBuf = new ResizableArrayBuffer(8, { maxByteLength: 256 });
    const resizableView = new Uint8Array(resizableBuf);
    // Initially too small (8 bytes < 9 needed for session "s" + void).
    expect(
      encodeBinaryTypeQuery(
        resizableView,
        's',
        { generation: 1, op: 'void', args: {} },
        files,
      ),
    ).toBe(0);
    // Grow buffer: encode must now succeed.
    resizableBuf.resize(64);
    expect(
      encodeBinaryTypeQuery(
        resizableView,
        's',
        { generation: 1, op: 'void', args: {} },
        files,
      ),
    ).toBe(9);
    // Shrink buffer back below needed length: must cleanly return 0.
    resizableBuf.resize(4);
    expect(
      encodeBinaryTypeQuery(
        resizableView,
        's',
        { generation: 1, op: 'void', args: {} },
        files,
      ),
    ).toBe(0);

    // Spot-check single-source-of-truth opcodes across checker, node, ID, and raw-JSON families.
    const expectOpCode = (
      query: Parameters<typeof encodeBinaryTypeQuery>[2],
      expectedCode: number,
    ) => {
      const len = encodeBinaryTypeQuery(dst, 's', query, files);
      expect(len).toBeGreaterThan(8);
      expect(dst[8]).toBe(expectedCode);
    };
    expectOpCode({ generation: 1, op: 'void', args: {} }, 15);
    expectOpCode(
      {
        generation: 1,
        op: 'isImplementationOfOverload',
        args: { node: { file: '/repo/a.ts', index: 3 } },
      },
      33,
    );
    expectOpCode({ generation: 1, op: 'classThisType', args: { id: 7 } }, 61);
    expectOpCode({ generation: 1, op: 'isNullable', args: { id: 7 } }, 62);
    expectOpCode({ generation: 1, op: 'nonOptional', args: { id: 7 } }, 63);
    expectOpCode({ generation: 1, op: 'symbolRecord', args: { id: 8 } }, 79);
    expectOpCode(
      { generation: 1, op: 'signatureJSDocTags', args: { id: 9 } },
      84,
    );
    expectOpCode(
      {
        generation: 1,
        op: 'stringLiteralType',
        args: { value: [97, 98] },
      },
      255,
    );
  });
});

describe('createPluginLintHostWithRpc lazy RPC activation', () => {
  test('skips opening SHM RPC for syntax-only tasks and opens once on first typed task', async () => {
    const spyPool = rs.spyOn(workerPoolMod, 'WorkerPool').mockImplementation(
      () =>
        ({
          init: async () => undefined,
          lintBatch: async () => [],
          cancelTask: () => false,
          retireTypeServices: () => undefined,
          shutdown: async () => undefined,
        }) as unknown as InstanceType<typeof workerPoolMod.WorkerPool>,
    );
    const spyAttach = rs.spyOn(workerPoolMod, 'attachWorkerPoolRpc');
    let openCalls = 0;
    const fakeChannel = {
      slotSize: 65536,
      acquireSlot: () => undefined,
      abortSlot: () => undefined,
      releaseSlot: () => undefined,
    };
    const fakeTransport = async () => ({});
    const baseFile = {
      path: '/repo/a.ts',
      frame: Buffer.from([]).toString('base64'),
      configKey: '/repo',
    };

    try {
      const host = await createPluginLintHostWithRpc(
        [{ configPath: '/repo/rslint.config.ts', configDirectory: '/repo' }],
        {
          singleThreaded: false,
          rpcChannel: async () => {
            openCalls++;
            return fakeChannel;
          },
        },
      );
      expect(openCalls).toBe(0);
      expect(spyAttach).not.toHaveBeenCalled();

      // Syntax-only batch must not open SHM RPC.
      await host.lint(
        {
          files: [
            {
              ...baseFile,
              typeServices: {
                syntaxOnly: true,
                session: 's-syntax',
                binding: { generation: 1, sourceFileName: '/repo/a.ts' },
              },
            },
          ],
          rules: {},
          collectFixes: false,
        },
        undefined,
        undefined,
        fakeTransport,
      );
      expect(openCalls).toBe(0);
      expect(spyAttach).not.toHaveBeenCalled();

      // Typed batch without transport must not open SHM RPC.
      await host.lint({
        files: [
          {
            ...baseFile,
            typeServices: {
              session: 's-typed',
              binding: { generation: 1, sourceFileName: '/repo/a.ts' },
            },
          },
        ],
        rules: {},
        collectFixes: false,
      });
      expect(openCalls).toBe(0);

      // Already-aborted typed batch must not open SHM RPC.
      const aborted = new AbortController();
      aborted.abort();
      await host.lint(
        {
          files: [
            {
              ...baseFile,
              typeServices: {
                session: 's-typed',
                binding: { generation: 1, sourceFileName: '/repo/a.ts' },
              },
            },
          ],
          rules: {},
          collectFixes: false,
        },
        aborted.signal,
        undefined,
        fakeTransport,
      );
      expect(openCalls).toBe(0);

      // First active typed batch opens SHM RPC once and attaches it to the pool.
      await host.lint(
        {
          files: [
            {
              ...baseFile,
              typeServices: {
                session: 's-typed',
                binding: { generation: 1, sourceFileName: '/repo/a.ts' },
              },
            },
          ],
          rules: {},
          collectFixes: false,
        },
        undefined,
        undefined,
        fakeTransport,
      );
      expect(openCalls).toBe(1);
      expect(spyAttach).toHaveBeenCalledTimes(1);

      // Subsequent typed batches reuse the already-attached channel.
      await host.lint(
        {
          files: [
            {
              ...baseFile,
              typeServices: {
                session: 's-typed-2',
                binding: { generation: 2, sourceFileName: '/repo/b.ts' },
              },
            },
          ],
          rules: {},
          collectFixes: false,
        },
        undefined,
        undefined,
        fakeTransport,
      );
      expect(openCalls).toBe(1);
      expect(spyAttach).toHaveBeenCalledTimes(1);

      await host.shutdown();
    } finally {
      spyAttach.mockRestore();
      spyPool.mockRestore();
    }
  });
});

describe('WorkerTypeServices program.sourceFileToPackageName ReadonlyMap', () => {
  test('exposes full frozen ReadonlyMap with lazy load, Map reflection, and post-retire iterator guards', () => {
    const { port1: parentPort, port2: hostPort } = new MessageChannel();
    const worker = new WorkerTypeServices(parentPort);

    let openCalls = 0;
    let hostBridgePort: MessagePort | undefined;
    const workerDesc = {
      generation: 1,
      currentDirectory: '/repo',
      compilerOptions: {},
      sources: [
        {
          fileName: '/repo/src/index.ts',
          path: '/repo/src/index.ts',
          packages: [],
          external: false,
          defaultLibrary: false,
          isDeclarationFile: false,
        },
        {
          fileName: '/repo/node_modules/Alpha/index.d.ts',
          path: '/repo/node_modules/alpha/index.d.ts',
          packages: ['alpha/index.d.ts'],
          external: true,
          defaultLibrary: false,
          isDeclarationFile: true,
        },
        {
          fileName: '/repo/node_modules/Beta/index.d.ts',
          path: '/repo/node_modules/beta/index.d.ts',
          packages: ['beta/index.d.ts'],
          external: true,
          defaultLibrary: false,
          isDeclarationFile: true,
        },
      ],
      packageNames: [
        { path: '/repo/node_modules/alpha/index.d.ts', name: 'alpha' },
        { path: '/repo/node_modules/beta/index.d.ts', name: 'beta' },
        {
          path: '/repo/node_modules/beta/node_modules/alpha/index.d.ts',
          name: 'alpha',
        },
      ],
    };

    // Intercept bridge initialization and pre-queue the `open` reply for reqId 1
    // so synchronous `receiveMessageOnPort` completes immediately on the same thread.
    parentPort.postMessage = ((msg: any) => {
      if (msg?.kind === 'type-bridge' && msg.port) {
        openCalls++;
        hostBridgePort = msg.port as MessagePort;
        hostBridgePort.postMessage({
          reqId: 1,
          result: { descriptor: workerDesc },
        });
      }
    }) as typeof parentPort.postMessage;

    const lease = worker.file(
      {
        session: 's-pkg',
        binding: { generation: 1, sourceFileName: '/repo/src/index.ts' },
      },
      1,
    );
    try {
      const services = lease.services({} as any);
      const prog = services.program!;
      const pkgMap = prog.sourceFileToPackageName;

      // Lazy: merely reading `program.sourceFileToPackageName` must not trigger open().
      expect(openCalls).toBe(0);
      expect(Object.isFrozen(pkgMap)).toBe(true);
      expect(Object.prototype.toString.call(pkgMap)).toBe('[object Map]');
      expect(Object.keys(pkgMap)).toEqual([]);
      expect(pkgMap[Symbol.iterator]).toBe(pkgMap.entries);
      expect(openCalls).toBe(0);

      // First query loads descriptor lazily and exposes canonical path entries
      // in descriptor.packageNames order (including redirected nested installs).
      expect(pkgMap.size).toBe(3);
      expect(openCalls).toBe(1);
      expect(pkgMap.has('/repo/node_modules/alpha/index.d.ts')).toBe(true);
      expect(pkgMap.has('/repo/node_modules/Alpha/index.d.ts')).toBe(false);
      expect(
        pkgMap.has('/repo/node_modules/beta/node_modules/alpha/index.d.ts'),
      ).toBe(true);
      expect(pkgMap.get('/repo/node_modules/alpha/index.d.ts')).toBe('alpha');
      expect([...pkgMap.keys()]).toEqual([
        '/repo/node_modules/alpha/index.d.ts',
        '/repo/node_modules/beta/index.d.ts',
        '/repo/node_modules/beta/node_modules/alpha/index.d.ts',
      ]);
      expect([...pkgMap.values()]).toEqual(['alpha', 'beta', 'alpha']);
      expect([...pkgMap.entries()]).toEqual([
        ['/repo/node_modules/alpha/index.d.ts', 'alpha'],
        ['/repo/node_modules/beta/index.d.ts', 'beta'],
        ['/repo/node_modules/beta/node_modules/alpha/index.d.ts', 'alpha'],
      ]);
      expect([...pkgMap]).toEqual([...pkgMap.entries()]);

      const seen: [string, string][] = [];
      const ctx = { tag: 'worker' };
      pkgMap.forEach(function (
        this: typeof ctx,
        value: string,
        key: string,
        mapRef: ReadonlyMap<string, string>,
      ) {
        expect(this).toBe(ctx);
        expect(mapRef).toBe(pkgMap);
        seen.push([key, value]);
      }, ctx);
      expect(seen).toEqual([...pkgMap.entries()]);
      expect(() => pkgMap.forEach(null as any)).toThrow(TypeError);

      // Iterator obtained before retire() must throw on .next() after retire().
      const liveIter = pkgMap.entries();
      expect(liveIter.next().value).toEqual([
        '/repo/node_modules/alpha/index.d.ts',
        'alpha',
      ]);
      worker.retire(['s-pkg']);
      expect(() => liveIter.next()).toThrow('closed');
      expect(() => pkgMap.size).toThrow('closed');
      expect(() => pkgMap.get('/repo/node_modules/alpha/index.d.ts')).toThrow(
        'closed',
      );
      expect(() => pkgMap.has('/repo/node_modules/alpha/index.d.ts')).toThrow(
        'closed',
      );
      expect(() => pkgMap.keys()).toThrow('closed');
      expect(() => pkgMap.values()).toThrow('closed');
      expect(() => pkgMap.entries()).toThrow('closed');
      expect(() => pkgMap.forEach(() => undefined)).toThrow('closed');
    } finally {
      lease.close();
      worker.close();
      parentPort.close();
      hostPort.close();
      hostBridgePort?.close();
    }
  });
});

describe('WorkerTypeServices native RpcSlotClient wiring', () => {
  function makeTypeReplyBundle(id: number, intrinsicName: string): Buffer {
    const primary = Buffer.alloc(16);
    primary.writeUInt32LE(0x36535452, 0); // "RTS6"
    primary.writeUInt32LE(1, 4); // kind 1 = uint32 handle
    primary.writeUInt32LE(id, 8);

    const supp = Buffer.alloc(128);
    supp.writeUInt32LE(0x36535452, 0); // "RTS6"
    supp.writeUInt32LE(5, 4); // kind 5 = packetType
    supp.writeUInt32LE(64, 8); // flags list offset
    supp.writeUInt32LE(92, 20); // intrinsicName string offset
    supp.writeUInt32LE(1, 64); // 1 flag
    supp.writeUInt32LE(72, 68); // flag[0] at 72
    const writeUtf16 = (off: number, s: string) => {
      supp.writeUInt32LE(s.length, off);
      for (let i = 0; i < s.length; i++) {
        supp.writeUInt16LE(s.charCodeAt(i), off + 4 + i * 2);
      }
    };
    writeUtf16(72, 'String');
    writeUtf16(92, intrinsicName);

    const pStart = 12 + 16; // RTB1 header (12) + 1 supplemental entry (16)
    const sStart = pStart + primary.length;
    const bundle = Buffer.alloc(sStart + supp.length);
    bundle.writeUInt32LE(0x31425452, 0); // "RTB1"
    bundle.writeUInt32LE(primary.length, 4);
    bundle.writeUInt32LE(1, 8); // 1 supplemental record
    bundle.writeUInt32LE(1, 12); // tag 1 = typeRecord
    bundle.writeUInt32LE(id, 16);
    bundle.writeUInt32LE(sStart, 20);
    bundle.writeUInt32LE(supp.length, 24);
    primary.copy(bundle, pStart);
    supp.copy(bundle, sStart);
    return bundle;
  }

  function makeStubBinding(
    overrides: Readonly<Partial<NativeBinding>>,
  ): NativeBinding {
    class StubMemoryArena implements MemoryArena {
      fd() {
        return null;
      }
      configure() {
        return undefined;
      }
      descriptor() {
        return { version: 1 };
      }
      register() {
        return 0;
      }
      release() {
        return false;
      }
      close() {
        return undefined;
      }
    }
    return {
      MemoryArena: StubMemoryArena,
      readBytes: () => Buffer.alloc(0),
      ...overrides,
    };
  }

  function setupWorkerRpcHarness(
    rpc?: WorkerRpcDescriptor,
    cancelFlag?: Int32Array,
  ) {
    const { port1: parentPort, port2: hostPort } = new MessageChannel();
    const worker = new WorkerTypeServices(parentPort, rpc);
    let hostBridgePort: MessagePort | undefined;
    let bridgeControlSab: SharedArrayBuffer | undefined;
    const workerDesc = {
      generation: 1,
      currentDirectory: '/repo',
      compilerOptions: {},
      sources: [
        {
          fileName: '/repo/src/index.ts',
          path: '/repo/src/index.ts',
          packages: [],
          external: false,
          defaultLibrary: false,
          isDeclarationFile: false,
        },
      ],
    };
    const isTypeBridgeMessage = (
      value: unknown,
    ): value is {
      readonly kind: 'type-bridge';
      readonly port: MessagePort;
      readonly control: SharedArrayBuffer;
    } =>
      typeof value === 'object' &&
      value !== null &&
      'kind' in value &&
      value.kind === 'type-bridge' &&
      'port' in value &&
      value.port instanceof parentPort.constructor &&
      'control' in value &&
      value.control instanceof SharedArrayBuffer;

    const origAtomicsWait = Atomics.wait.bind(Atomics);
    const waitSpy = rs
      .spyOn(Atomics, 'wait')
      .mockImplementation((typedArray, index, value, timeout) => {
        if (bridgeControlSab && typedArray.buffer === bridgeControlSab) {
          throw new Error(
            'unexpected Atomics.wait on HostTypeBridge with no queued reply',
          );
        }
        return origAtomicsWait(typedArray, index, value, timeout);
      });

    const postMessageSpy = rs
      .spyOn(parentPort, 'postMessage')
      .mockImplementation((msg: unknown) => {
        if (isTypeBridgeMessage(msg)) {
          hostBridgePort = msg.port;
          bridgeControlSab = msg.control;
          hostBridgePort.postMessage({
            reqId: 1,
            result: { descriptor: workerDesc },
          });
        }
      });

    const emptyFrame: DecodedFrame = {
      ast: {
        type: 'Program',
        range: [0, 0],
        loc: { start: { line: 1, column: 0 }, end: { line: 1, column: 0 } },
        start: 0,
        end: 0,
      },
      nodes: [],
      text: '',
      hasBOM: false,
      lineStarts: [0],
      tokenTypes: new Uint8Array(0),
      tokenStarts: new Uint32Array(0),
      tokenEnds: new Uint32Array(0),
      commentData: new Uint32Array(0),
      comments: [],
    };
    const lease = worker.file(
      {
        session: 's-rpc',
        binding: { generation: 1, sourceFileName: '/repo/src/index.ts' },
      },
      1,
      cancelFlag,
    );
    const cleanup = () => {
      waitSpy.mockRestore();
      postMessageSpy.mockRestore();
      lease.close();
      worker.close();
      parentPort.close();
      hostPort.close();
      hostBridgePort?.close();
    };
    try {
      const services = lease.services(emptyFrame);
      if (!services.program) {
        throw new Error('expected typed program');
      }
      const checker = services.program.getTypeChecker();

      const drainBridgeRequests = (): unknown[] => {
        const envelopes: unknown[] = [];
        if (!hostBridgePort) return envelopes;
        let raw = receiveMessageOnPort(hostBridgePort);
        while (raw !== undefined) {
          envelopes.push(raw.message);
          raw = receiveMessageOnPort(hostBridgePort);
        }
        return envelopes;
      };

      // Consume the initial `open` request (reqId 1) so subsequent drains only
      // observe query fallbacks sent over HostTypeBridge.
      expect(drainBridgeRequests()).toHaveLength(1);

      return {
        worker,
        checker,
        queueBridgeReply(reqId: number, packets: readonly Uint8Array[]) {
          if (!hostBridgePort) {
            throw new Error('expected initialized host bridge port');
          }
          hostBridgePort.postMessage({
            reqId,
            result: { packets: [...packets] },
          });
        },
        drainBridgeRequests,
        cleanup,
      };
    } catch (error) {
      cleanup();
      throw error;
    }
  }

  test('constructs RpcSlotClient once per lease and reuses callSync without calling stateless rpcCallSync', () => {
    const constructed: Array<[number, number, number]> = [];
    const callArgs: Array<{
      reqLen: number;
      cancelFlag: Int32Array;
    }> = [];
    let closeCalls = 0;
    let nextHandle = 100;
    const statelessCalls: unknown[] = [];

    class FakeRpcSlotClient implements RpcSlotClient {
      constructor(
        channelId: number,
        private readonly slotIdx: number,
        private readonly workerEpoch: number,
      ) {
        constructed.push([channelId, slotIdx, workerEpoch]);
      }
      slot() {
        return this.slotIdx;
      }
      epoch() {
        return this.workerEpoch;
      }
      callSync(
        reqBuf: Uint8Array,
        reqLen: number,
        cancelFlag: Int32Array,
        statusOut: Int32Array,
      ): Buffer | null {
        expect(reqBuf).toBeInstanceOf(Uint8Array);
        expect(reqLen).toBeGreaterThan(0);
        callArgs.push({ reqLen, cancelFlag });
        statusOut[0] = 0; // RPC_STATUS_OK
        return makeTypeReplyBundle(nextHandle++, 'string');
      }
      close() {
        closeCalls++;
      }
    }

    const spy = rs.spyOn(bindingMod, 'getNativeBinding').mockReturnValue(
      makeStubBinding({
        RpcSlotClient: FakeRpcSlotClient,
        rpcCallSync: (...args) => {
          statelessCalls.push(args);
          return null;
        },
      }),
    );

    const cancelFlag = new Int32Array(new SharedArrayBuffer(4));
    const harness = setupWorkerRpcHarness(
      { channelId: 7, slot: 2, epoch: 11, slotSize: 4096 },
      cancelFlag,
    );
    try {
      // Lazy construction: opening descriptor over bridge does not construct RpcSlotClient.
      expect(constructed).toEqual([]);

      expect(harness.checker.getStringType().id).toBe(100);
      expect(harness.checker.getNumberType().id).toBe(101);
      expect(harness.checker.getBooleanType().id).toBe(102);

      expect(constructed).toEqual([[7, 2, 11]]);
      expect(spy).toHaveBeenCalledTimes(1);
      expect(callArgs).toHaveLength(3);
      expect(callArgs[0].cancelFlag).toBe(cancelFlag);
      expect(callArgs[1].cancelFlag).toBe(cancelFlag);
      expect(callArgs[2].cancelFlag).toBe(cancelFlag);
      expect(statelessCalls).toEqual([]);
      expect(harness.drainBridgeRequests()).toEqual([]);
      expect(closeCalls).toBe(0);

      // WorkerTypeServices.close() detaches immediately and is idempotent.
      harness.worker.close();
      expect(closeCalls).toBe(1);
      harness.worker.close();
      expect(closeCalls).toBe(1);
    } finally {
      harness.cleanup();
      spy.mockRestore();
    }
  });

  test('attachRpc closes previous RpcSlotClient and constructs a new client for the new lease', () => {
    const events: string[] = [];
    let nextHandle = 200;

    class TrackingRpcSlotClient implements RpcSlotClient {
      private closed = false;
      constructor(
        private readonly channelId: number,
        private readonly slotIdx: number,
        private readonly workerEpoch: number,
      ) {
        events.push(`new:${channelId}:${slotIdx}:${workerEpoch}`);
      }
      slot() {
        return this.slotIdx;
      }
      epoch() {
        return this.workerEpoch;
      }
      callSync(
        _reqBuf: Uint8Array,
        _reqLen: number,
        _cancelFlag: Int32Array,
        statusOut: Int32Array,
      ): Buffer | null {
        if (this.closed) {
          throw new Error('callSync invoked on closed RpcSlotClient');
        }
        events.push(
          `call:${this.channelId}:${this.slotIdx}:${this.workerEpoch}`,
        );
        statusOut[0] = 0; // RPC_STATUS_OK
        return makeTypeReplyBundle(nextHandle++, 'string');
      }
      close() {
        this.closed = true;
        events.push(
          `close:${this.channelId}:${this.slotIdx}:${this.workerEpoch}`,
        );
      }
    }

    const spy = rs
      .spyOn(bindingMod, 'getNativeBinding')
      .mockReturnValue(
        makeStubBinding({ RpcSlotClient: TrackingRpcSlotClient }),
      );

    const harness = setupWorkerRpcHarness({
      channelId: 1,
      slot: 0,
      epoch: 3,
      slotSize: 4096,
    });
    try {
      expect(harness.checker.getStringType().id).toBe(200);
      expect(events).toEqual(['new:1:0:3', 'call:1:0:3']);

      // Re-attaching immediately closes the old slot client before switching lease.
      harness.worker.attachRpc({
        channelId: 2,
        slot: 1,
        epoch: 9,
        slotSize: 8192,
      });
      expect(events).toEqual(['new:1:0:3', 'call:1:0:3', 'close:1:0:3']);

      expect(harness.checker.getNumberType().id).toBe(201);
      expect(harness.checker.getBooleanType().id).toBe(202);
      expect(events).toEqual([
        'new:1:0:3',
        'call:1:0:3',
        'close:1:0:3',
        'new:2:1:9',
        'call:2:1:9',
        'call:2:1:9',
      ]);
      expect(harness.drainBridgeRequests()).toEqual([]);

      harness.worker.close();
      expect(events).toEqual([
        'new:1:0:3',
        'call:1:0:3',
        'close:1:0:3',
        'new:2:1:9',
        'call:2:1:9',
        'call:2:1:9',
        'close:2:1:9',
      ]);
    } finally {
      harness.cleanup();
      spy.mockRestore();
    }
  });

  test('RPC_STATUS_UNAVAILABLE closes RpcSlotClient, disables RPC, and falls back to HostTypeBridge (while RPC_STATUS_FALLBACK keeps client alive)', () => {
    let constructions = 0;
    let calls = 0;
    let closeCalls = 0;
    let nextStatus = 4; // First call: transient RPC_STATUS_FALLBACK

    class StatusRpcSlotClient implements RpcSlotClient {
      constructor() {
        constructions++;
      }
      slot() {
        return 0;
      }
      epoch() {
        return 1;
      }
      callSync(
        _reqBuf: Uint8Array,
        _reqLen: number,
        _cancelFlag: Int32Array,
        statusOut: Int32Array,
      ): Buffer | null {
        calls++;
        statusOut[0] = nextStatus;
        return nextStatus === 0 ? makeTypeReplyBundle(301, 'number') : null;
      }
      close() {
        closeCalls++;
      }
    }

    const spy = rs
      .spyOn(bindingMod, 'getNativeBinding')
      .mockReturnValue(makeStubBinding({ RpcSlotClient: StatusRpcSlotClient }));

    const harness = setupWorkerRpcHarness({
      channelId: 5,
      slot: 0,
      epoch: 1,
      slotSize: 4096,
    });
    try {
      // 1. Transient RPC_STATUS_FALLBACK falls back to bridge for this query
      // without closing or disabling the pinned RpcSlotClient.
      harness.queueBridgeReply(2, [makeTypeReplyBundle(300, 'string')]);
      expect(harness.checker.getStringType().id).toBe(300);
      expect(constructions).toBe(1);
      expect(calls).toBe(1);
      expect(closeCalls).toBe(0);
      expect(harness.drainBridgeRequests()).toHaveLength(1);

      // 2. Subsequent query still reuses the same live RpcSlotClient.
      nextStatus = 0; // RPC_STATUS_OK
      expect(harness.checker.getNumberType().id).toBe(301);
      expect(constructions).toBe(1);
      expect(calls).toBe(2);
      expect(closeCalls).toBe(0);
      expect(harness.drainBridgeRequests()).toEqual([]);

      // 3. Permanent RPC_STATUS_UNAVAILABLE closes RpcSlotClient, disables RPC,
      // and falls back transparently to HostTypeBridge.
      nextStatus = 5; // RPC_STATUS_UNAVAILABLE
      harness.queueBridgeReply(3, [makeTypeReplyBundle(302, 'boolean')]);
      expect(harness.checker.getBooleanType().id).toBe(302);
      expect(calls).toBe(3);
      expect(closeCalls).toBe(1);
      expect(harness.drainBridgeRequests()).toHaveLength(1);

      // 4. Subsequent queries bypass RPC completely and go straight to bridge.
      harness.queueBridgeReply(4, [makeTypeReplyBundle(303, 'void')]);
      expect(harness.checker.getVoidType().id).toBe(303);
      expect(constructions).toBe(1);
      expect(calls).toBe(3);
      expect(closeCalls).toBe(1);
      expect(harness.drainBridgeRequests()).toHaveLength(1);

      // 5. WorkerTypeServices.close() does not double-close an already-closed client.
      harness.worker.close();
      expect(closeCalls).toBe(1);
    } finally {
      harness.cleanup();
      spy.mockRestore();
    }
  });

  test('RPC_STATUS_UNAVAILABLE still closes RpcSlotClient when task cancellation races', () => {
    let closeCalls = 0;
    const cancelFlag = new Int32Array(new SharedArrayBuffer(4));

    class CancellingUnavailableClient implements RpcSlotClient {
      slot() {
        return 0;
      }
      epoch() {
        return 1;
      }
      callSync(
        _reqBuf: Uint8Array,
        _reqLen: number,
        flag: Int32Array,
        statusOut: Int32Array,
      ): Buffer | null {
        Atomics.store(flag, 0, 1);
        statusOut[0] = 5; // RPC_STATUS_UNAVAILABLE
        return null;
      }
      close() {
        closeCalls++;
      }
    }

    const spy = rs
      .spyOn(bindingMod, 'getNativeBinding')
      .mockReturnValue(
        makeStubBinding({ RpcSlotClient: CancellingUnavailableClient }),
      );

    const harness = setupWorkerRpcHarness(
      { channelId: 9, slot: 0, epoch: 1, slotSize: 4096 },
      cancelFlag,
    );
    try {
      expect(() => harness.checker.getStringType()).toThrow(FrameCancelled);
      expect(closeCalls).toBe(1);
      expect(harness.drainBridgeRequests()).toEqual([]);
    } finally {
      harness.cleanup();
      spy.mockRestore();
    }
  });

  test('falls back transparently to stateless rpcCallSync when RpcSlotClient is absent on NativeBinding', () => {
    const calls: Array<{
      channelId: number;
      slot: number;
      epoch: number;
      reqLen: number;
    }> = [];
    let nextHandle = 400;

    const spy = rs.spyOn(bindingMod, 'getNativeBinding').mockReturnValue(
      makeStubBinding({
        RpcSlotClient: undefined,
        rpcCallSync: (
          channelId,
          slot,
          epoch,
          _reqBuf,
          reqLen,
          _cancelFlag,
          statusOut,
        ) => {
          calls.push({ channelId, slot, epoch, reqLen });
          statusOut[0] = 0; // RPC_STATUS_OK
          return makeTypeReplyBundle(nextHandle++, 'string');
        },
      }),
    );

    const harness = setupWorkerRpcHarness({
      channelId: 12,
      slot: 3,
      epoch: 4,
      slotSize: 4096,
    });
    try {
      expect(harness.checker.getStringType().id).toBe(400);
      expect(harness.checker.getNumberType().id).toBe(401);
      expect(spy).toHaveBeenCalledTimes(1);
      expect(calls).toHaveLength(2);
      expect(calls[0]).toMatchObject({ channelId: 12, slot: 3, epoch: 4 });
      expect(calls[1]).toMatchObject({ channelId: 12, slot: 3, epoch: 4 });
      expect(harness.drainBridgeRequests()).toEqual([]);
    } finally {
      harness.cleanup();
      spy.mockRestore();
    }
  });

  test('disables RPC and falls back to HostTypeBridge when RpcSlotClient constructor throws on closed/stale channel', () => {
    let attempts = 0;
    let statelessCalls = 0;

    class ClosedChannelClient implements RpcSlotClient {
      constructor() {
        attempts++;
        throw Object.assign(new Error('invalid or closed RPC channel'), {
          code: 'GenericFailure',
        });
      }
      slot() {
        return 0;
      }
      epoch() {
        return 0;
      }
      callSync() {
        return null;
      }
      close() {
        return undefined;
      }
    }

    const spy = rs.spyOn(bindingMod, 'getNativeBinding').mockReturnValue(
      makeStubBinding({
        RpcSlotClient: ClosedChannelClient,
        rpcCallSync: () => {
          statelessCalls++;
          return null;
        },
      }),
    );

    const harness = setupWorkerRpcHarness({
      channelId: 99,
      slot: 0,
      epoch: 1,
      slotSize: 4096,
    });
    try {
      harness.queueBridgeReply(2, [makeTypeReplyBundle(500, 'string')]);
      expect(harness.checker.getStringType().id).toBe(500);
      expect(attempts).toBe(1);
      expect(statelessCalls).toBe(0);
      expect(harness.drainBridgeRequests()).toHaveLength(1);

      // Subsequent queries must stay disabled without retrying construction or rpcCallSync.
      harness.queueBridgeReply(3, [makeTypeReplyBundle(501, 'number')]);
      expect(harness.checker.getNumberType().id).toBe(501);
      expect(attempts).toBe(1);
      expect(statelessCalls).toBe(0);
      expect(harness.drainBridgeRequests()).toHaveLength(1);
    } finally {
      harness.cleanup();
      spy.mockRestore();
    }
  });

  test('does not swallow napi-rs NumberExpected Error thrown by RpcSlotClient constructor or disable RPC', () => {
    let attempts = 0;
    let statelessCalls = 0;

    class MissingEpochClient implements RpcSlotClient {
      constructor() {
        attempts++;
        throw Object.assign(
          new Error(
            'Failed to convert JavaScript value `Undefined` into rust type `u32`',
          ),
          { code: 'NumberExpected' },
        );
      }
      slot() {
        return 0;
      }
      epoch() {
        return 0;
      }
      callSync() {
        return null;
      }
      close() {
        return undefined;
      }
    }

    const spy = rs.spyOn(bindingMod, 'getNativeBinding').mockReturnValue(
      makeStubBinding({
        RpcSlotClient: MissingEpochClient,
        rpcCallSync: () => {
          statelessCalls++;
          return null;
        },
      }),
    );

    const harness = setupWorkerRpcHarness({
      channelId: 42,
      slot: 0,
      epoch: 1,
      slotSize: 4096,
    });
    try {
      expect(() => harness.checker.getStringType()).toThrow(
        'Failed to convert JavaScript value `Undefined` into rust type `u32`',
      );
      expect(attempts).toBe(1);
      // RPC must remain enabled (not silently disabled) so the next query also
      // attempts construction and surfaces the mismatch rather than falling back.
      expect(() => harness.checker.getNumberType()).toThrow(
        'Failed to convert JavaScript value `Undefined` into rust type `u32`',
      );
      expect(attempts).toBe(2);
      expect(statelessCalls).toBe(0);
      expect(harness.drainBridgeRequests()).toEqual([]);
    } finally {
      harness.cleanup();
      spy.mockRestore();
    }
  });

  test('does not swallow TypeError thrown by RpcSlotClient constructor', () => {
    class BrokenTypeErrorClient implements RpcSlotClient {
      constructor() {
        throw new TypeError('invalid argument type');
      }
      slot() {
        return 0;
      }
      epoch() {
        return 0;
      }
      callSync() {
        return null;
      }
      close() {
        return undefined;
      }
    }

    const spy = rs
      .spyOn(bindingMod, 'getNativeBinding')
      .mockReturnValue(
        makeStubBinding({ RpcSlotClient: BrokenTypeErrorClient }),
      );

    const harness = setupWorkerRpcHarness({
      channelId: 42,
      slot: 0,
      epoch: 1,
      slotSize: 4096,
    });
    try {
      expect(() => harness.checker.getStringType()).toThrow(TypeError);
      expect(harness.drainBridgeRequests()).toEqual([]);
    } finally {
      harness.cleanup();
      spy.mockRestore();
    }
  });
});

describe('TypeServiceClient packet buffer detachment', () => {
  test('TypeServiceClient detaches Buffer/SharedArrayBuffer packet slices via Uint8Array.prototype.slice', () => {
    // Build an RTB1 bundle inside a SharedArrayBuffer-backed Node Buffer so
    // Buffer.prototype.slice() would NOT detach, verifying copyPacketBytes
    // invokes Uint8Array.prototype.slice and detaches from mutable transport memory.
    function makeTypeRecordPacket(intrinsicName: string): Uint8Array {
      // RTS6 packet layout for packetType (kind = 5):
      // [0..4]: 0x36535452 ("RTS6")
      // [4..8]: 5 (packetType)
      // [8..52]: 11 u32 fields (flagsOff, symbol, aliasSymbol, intrinsicOff, escapedOff,
      //          objFlagsOff, literalKind, literalOff, operandsOff, target, aliasArgsOff, typeParamsOff, hasTuple)
      // Wait: check exact packetType header size: 12 + 13*4 = 64 bytes + string/list payloads.
      const buf = new Uint8Array(128);
      const dv = new DataView(buf.buffer);
      dv.setUint32(0, 0x36535452, true); // "RTS6"
      dv.setUint32(4, 5, true); // packetType
      // flags list at offset 64: count=1, strOff=72 ("String")
      dv.setUint32(8, 64, true); // flags list offset
      dv.setUint32(20, 92, true); // intrinsicName string offset
      dv.setUint32(64, 1, true); // 1 flag
      dv.setUint32(68, 72, true); // flag[0] at 72
      const writeUtf16 = (off: number, s: string) => {
        dv.setUint32(off, s.length, true);
        for (let i = 0; i < s.length; i++) {
          dv.setUint16(off + 4 + i * 2, s.charCodeAt(i), true);
        }
      };
      writeUtf16(72, 'String'); // 4 + 12 = 16 bytes -> 72..88
      writeUtf16(92, intrinsicName);
      return buf;
    }

    // Scalar ID reply packet (kind = 1, value = 42) + supplemental typeRecords id=42 & id=43
    const makeScalarHandle = (id: number): Uint8Array => {
      const p = new Uint8Array(16);
      const dv = new DataView(p.buffer);
      dv.setUint32(0, 0x36535452, true);
      dv.setUint32(4, 1, true); // kind 1 = uint32 handle
      dv.setUint32(8, id, true);
      return p;
    };

    const primary42 = makeScalarHandle(42);
    const primary43 = makeScalarHandle(43);
    const supp42 = makeTypeRecordPacket('string');
    const supp43 = makeTypeRecordPacket('number');

    const sab = new SharedArrayBuffer(1024);
    const bundleLen =
      12 + 32 + primary42.length + supp42.length + supp43.length;
    const bundleBuf = Buffer.from(sab, 16, bundleLen);
    const bdv = new DataView(
      bundleBuf.buffer,
      bundleBuf.byteOffset,
      bundleBuf.byteLength,
    );
    bdv.setUint32(0, 0x31425452, true); // "RTB1"
    bdv.setUint32(4, primary42.length, true);
    bdv.setUint32(8, 2, true); // 2 supplemental records
    const pStart = 12 + 32;
    const s42Start = pStart + primary42.length;
    const s43Start = s42Start + supp42.length;
    bdv.setUint32(12, 1, true); // tag 1 = typeRecord
    bdv.setUint32(16, 42, true);
    bdv.setUint32(20, s42Start, true);
    bdv.setUint32(24, supp42.length, true);
    bdv.setUint32(28, 1, true); // tag 1 = typeRecord
    bdv.setUint32(32, 43, true);
    bdv.setUint32(36, s43Start, true);
    bdv.setUint32(40, supp43.length, true);
    bundleBuf.set(primary42, pStart);
    bundleBuf.set(supp42, s42Start);
    bundleBuf.set(supp43, s43Start);

    const ops: string[] = [];
    const client = new TypeServiceClient(
      TYPESCRIPT_COMPILER_DATA,
      {
        generation: 1,
        currentDirectory: '/repo',
        compilerOptions: {},
        sources: [],
      },
      (q) => {
        ops.push(q.op);
        if (q.op === 'stringType') return bundleBuf;
        if (q.op === 'numberType') return primary43;
        throw new Error(`unexpected op: ${q.op}`);
      },
      () => undefined,
      { maxFactsBytes: 64 * 1024 },
    );
    try {
      expect(client.checker.getStringType().intrinsicName).toBe('string');
      expect(ops).toEqual(['stringType']);
      // Wipe the SharedArrayBuffer transport slot completely.
      // Supplemental typeRecord(43) has NOT been decoded into a TypeView yet —
      // it only lives in `this.facts` via `store()`. If `store()` had used
      // `Buffer.prototype.slice()` instead of `Uint8Array.prototype.slice`,
      // decoding id=43 below would read zeroed bytes and throw!
      new Uint8Array(sab).fill(0);
      expect(client.checker.getNumberType().intrinsicName).toBe('number');
      expect(ops).toEqual(['stringType', 'numberType']);
    } finally {
      client.close();
    }
  });

  test('TypeServiceClient copies standalone buffers by default and reuses only non-resizable standalone ArrayBuffers when ownedReplies is true', () => {
    const makeTypeRecord = (intrinsicName: string): Uint8Array => {
      const buf = new Uint8Array(128);
      const dv = new DataView(buf.buffer);
      dv.setUint32(0, 0x36535452, true); // "RTS6"
      dv.setUint32(4, 5, true); // packetType
      dv.setUint32(8, 64, true); // flags list offset
      dv.setUint32(20, 92, true); // intrinsicName offset
      dv.setUint32(64, 1, true);
      dv.setUint32(68, 72, true);
      const writeUtf16 = (off: number, s: string) => {
        dv.setUint32(off, s.length, true);
        for (let i = 0; i < s.length; i++) {
          dv.setUint16(off + 4 + i * 2, s.charCodeAt(i), true);
        }
      };
      writeUtf16(72, 'String');
      writeUtf16(92, intrinsicName);
      return buf;
    };
    const makeScalarHandle = (id: number): Uint8Array => {
      const p = new Uint8Array(16);
      const dv = new DataView(p.buffer);
      dv.setUint32(0, 0x36535452, true);
      dv.setUint32(4, 1, true); // uint32 handle
      dv.setUint32(8, id, true);
      return p;
    };

    // Default (ownedReplies omitted/false): reusable scratch standalone buffer MUST be copied.
    const reusableScratch = makeScalarHandle(10);
    const defaultClient = new TypeServiceClient(
      TYPESCRIPT_COMPILER_DATA,
      {
        generation: 1,
        currentDirectory: '/repo',
        compilerOptions: {},
        sources: [],
      },
      (q) => {
        if (q.op === 'stringType') return reusableScratch;
        if (q.op === 'typeRecord' && q.args.id === 10) {
          return makeTypeRecord('string');
        }
        throw new Error(`unexpected op: ${q.op}`);
      },
      () => undefined,
      { maxFactsBytes: 64 * 1024 },
    );
    try {
      expect(defaultClient.checker.getStringType().intrinsicName).toBe(
        'string',
      );
      const defaultFacts = (
        defaultClient as unknown as {
          facts: Map<string, { bytes?: Buffer }>;
        }
      ).facts;
      const firstReader = [...defaultFacts.values()][0];
      expect(firstReader.bytes?.buffer).not.toBe(reusableScratch.buffer);
      reusableScratch.fill(0);
      expect(firstReader.bytes?.readUInt32LE(8)).toBe(10);
    } finally {
      defaultClient.close();
    }

    // Opt-in ownedReplies: true reuses standalone non-resizable ArrayBuffers while
    // still copying subarray slices, SharedArrayBuffers, and resizable ArrayBuffers.
    const standalone = makeScalarHandle(10);
    const slab = new Uint8Array(64);
    slab.set(makeScalarHandle(20), 16);
    const subarrayPacket = slab.subarray(16, 32);
    const sab = new SharedArrayBuffer(16);
    const sabPacket = new Uint8Array(sab);
    sabPacket.set(makeScalarHandle(30));
    type ResizableArrayBufferCtor = new (
      byteLength: number,
      options: { maxByteLength: number },
    ) => ArrayBuffer & { resize(newByteLength: number): void };
    const ResizableArrayBuffer =
      ArrayBuffer as unknown as ResizableArrayBufferCtor;
    const resizableAb = new ResizableArrayBuffer(16, { maxByteLength: 64 });
    const resizablePacket = new Uint8Array(resizableAb);
    resizablePacket.set(makeScalarHandle(40));

    const typeRec10 = makeTypeRecord('string');
    const typeRecSlab = new Uint8Array(256);
    typeRecSlab.set(makeTypeRecord('number'), 32);
    const typeRec20 = typeRecSlab.subarray(32, 32 + 128);
    const typeRecSab = new SharedArrayBuffer(128);
    const typeRec30 = new Uint8Array(typeRecSab);
    typeRec30.set(makeTypeRecord('boolean'));
    const typeRec40 = makeTypeRecord('any');

    const client = new TypeServiceClient(
      TYPESCRIPT_COMPILER_DATA,
      {
        generation: 1,
        currentDirectory: '/repo',
        compilerOptions: {},
        sources: [],
      },
      (q) => {
        if (q.op === 'stringType') return standalone;
        if (q.op === 'numberType') return subarrayPacket;
        if (q.op === 'booleanType') return sabPacket;
        if (q.op === 'anyType') return resizablePacket;
        if (q.op === 'typeRecord') {
          if (q.args.id === 10) return typeRec10;
          if (q.args.id === 20) return typeRec20;
          if (q.args.id === 30) return typeRec30;
          if (q.args.id === 40) return typeRec40;
        }
        throw new Error(`unexpected op: ${q.op}`);
      },
      () => undefined,
      { maxFactsBytes: 64 * 1024, ownedReplies: true },
    );

    try {
      expect(client.checker.getStringType().intrinsicName).toBe('string');
      expect(client.checker.getNumberType().intrinsicName).toBe('number');
      expect(client.checker.getBooleanType().intrinsicName).toBe('boolean');
      expect(client.checker.getAnyType().intrinsicName).toBe('any');

      const facts = (
        client as unknown as {
          facts: Map<string, { bytes?: Buffer }>;
        }
      ).facts;
      const readers = [...facts.values()];
      expect(readers).toHaveLength(8);
      // Standalone non-resizable ArrayBuffer replies reuse the same ArrayBuffer (zero-copy).
      expect(readers[0].bytes?.buffer).toBe(standalone.buffer);
      expect(readers[1].bytes?.buffer).toBe(typeRec10.buffer);
      // Subarray slices are copied into detached ArrayBuffers.
      expect(readers[2].bytes?.buffer).not.toBe(slab.buffer);
      expect(readers[2].bytes?.buffer.byteLength).toBe(16);
      expect(readers[3].bytes?.buffer).not.toBe(typeRecSlab.buffer);
      expect(readers[3].bytes?.buffer.byteLength).toBe(128);
      // Full-size SharedArrayBuffer views are copied into private ArrayBuffers.
      expect(readers[4].bytes?.buffer).toBeInstanceOf(ArrayBuffer);
      expect(readers[4].bytes?.buffer).not.toBe(sab);
      expect(readers[5].bytes?.buffer).toBeInstanceOf(ArrayBuffer);
      expect(readers[5].bytes?.buffer).not.toBe(typeRecSab);
      // Resizable ArrayBuffer views are copied into fixed detached ArrayBuffers.
      expect(readers[6].bytes?.buffer).not.toBe(resizableAb);
      expect(readers[6].bytes?.buffer.byteLength).toBe(16);

      // Wiping slab, SAB, and resizing resizableAb does not corrupt cached readers.
      slab.fill(0);
      typeRecSlab.fill(0);
      sabPacket.fill(0);
      typeRec30.fill(0);
      resizableAb.resize(0);
      expect(readers[2].bytes?.readUInt32LE(8)).toBe(20);
      expect(readers[4].bytes?.readUInt32LE(8)).toBe(30);
      expect(readers[6].bytes?.readUInt32LE(8)).toBe(40);
    } finally {
      client.close();
    }
  });
});

describe('HostTypeBridge buffer transfer', () => {
  test('transfers only explicitly marked host-owned projection/source ArrayBuffers without detaching public caller buffers, subarray views, SharedArrayBuffers, or cached packets', async () => {
    const { port1: workerPort, port2: hostPort } = new MessageChannel();
    const control = new SharedArrayBuffer(BRIDGE_CONTROL_BYTES);
    const controlView = new Int32Array(control);
    let nextReply!: () => TypeServiceWorkerResponse;
    const activeTask = {
      taskId: 1,
      cancelled: false,
      typeSession: 's-transfer',
      typeServices: async () => nextReply(),
    };
    const bridge = HostTypeBridge.attach(
      { kind: 'type-bridge', port: hostPort, control },
      (taskId) => (taskId === activeTask.taskId ? activeTask : undefined),
      () => undefined,
    );
    expect(bridge).toBeDefined();

    const waitReply = async (
      reqId: number,
    ): Promise<TypeServiceBridgeReplyEnvelope> => {
      const deadline = Date.now() + 2000;
      while (Date.now() < deadline) {
        const raw = receiveMessageOnPort(workerPort);
        if (raw) return raw.message as TypeServiceBridgeReplyEnvelope;
        await new Promise((resolve) => setTimeout(resolve, 2));
      }
      throw new Error(`timed out waiting for bridge reply ${reqId}`);
    };

    try {
      // 1. Explicitly recorded host-owned projection.tree -> transferred (detached on host).
      const ownedProj = new Uint8Array([1, 2, 3, 4]);
      nextReply = () =>
        recordReplyTransfers(
          {
            projection: {
              origins: [],
              reverse: {},
              aliases: null,
              tree: ownedProj,
            },
          },
          [ownedProj],
        );
      workerPort.postMessage({
        taskId: 1,
        reqId: 1,
        request: { session: 's-transfer', generation: 1, projection: '/a.ts' },
      });
      const r1 = await waitReply(1);
      expect([...r1.result!.projection!.tree]).toEqual([1, 2, 3, 4]);
      expect(ownedProj.buffer.byteLength).toBe(0);

      // 2. Explicitly recorded host-owned source.tree -> transferred (detached on host).
      const ownedSource = new Uint8Array([5, 6, 7]);
      nextReply = () =>
        recordReplyTransfers(
          {
            source: { fileName: '/b.ts', tree: ownedSource },
          },
          [ownedSource],
        );
      workerPort.postMessage({
        taskId: 1,
        reqId: 2,
        request: { session: 's-transfer', generation: 1, source: '/b.ts' },
      });
      const r2 = await waitReply(2);
      expect([...r2.result!.source!.tree!]).toEqual([5, 6, 7]);
      expect(ownedSource.buffer.byteLength).toBe(0);

      // 3. Unmarked standalone Uint8Array from a public/custom transport -> NOT detached.
      const callerCached = new Uint8Array([11, 22, 33, 44]);
      const publicHost = new PluginTypeServices();
      const publicDescriptor = {
        generation: 1,
        currentDirectory: '/repo',
        compilerOptions: {},
        sources: [],
      };
      const publicReply = await publicHost.query(
        {
          session: 's-public',
          generation: 1,
          open: true,
          projection: '/cached.ts',
        },
        new AbortController().signal,
        async (req) =>
          req.open
            ? { descriptor: publicDescriptor }
            : {
                projection: {
                  origins: [],
                  reverse: {},
                  aliases: null,
                  tree: callerCached,
                },
              },
      );
      nextReply = () => publicReply;
      workerPort.postMessage({
        taskId: 1,
        reqId: 3,
        request: {
          session: 's-transfer',
          generation: 1,
          projection: '/cached.ts',
        },
      });
      const r3 = await waitReply(3);
      expect([...r3.result!.projection!.tree]).toEqual([11, 22, 33, 44]);
      // Caller's cached standalone Uint8Array remains intact and reusable!
      expect(callerCached.buffer.byteLength).toBe(4);
      expect([...callerCached]).toEqual([11, 22, 33, 44]);

      // 4. Base64-decoded projection.tree from PluginTypeServices -> freshly minted & transferred.
      const base64Reply = await publicHost.query(
        {
          session: 's-public',
          generation: 1,
          projection: '/b64.ts',
        },
        new AbortController().signal,
        async () => ({
          projection: {
            origins: [],
            reverse: {},
            aliases: null,
            tree: Buffer.from([71, 72, 73]).toString('base64'),
          },
        }),
      );
      const b64Tree = base64Reply.projection!.tree;
      nextReply = () => base64Reply;
      workerPort.postMessage({
        taskId: 1,
        reqId: 4,
        request: {
          session: 's-transfer',
          generation: 1,
          projection: '/b64.ts',
        },
      });
      const r4 = await waitReply(4);
      expect([...r4.result!.projection!.tree]).toEqual([71, 72, 73]);
      expect(b64Tree.buffer.byteLength).toBe(0);
      publicHost.close();

      // 5. Subarray projection.tree -> NOT transferred so sibling views on the slab stay intact.
      const slab = new Uint8Array([9, 9, 10, 20, 30, 9]);
      const slice = slab.subarray(2, 5);
      nextReply = () => ({
        projection: {
          origins: [],
          reverse: {},
          aliases: null,
          tree: slice,
        },
      });
      workerPort.postMessage({
        taskId: 1,
        reqId: 5,
        request: { session: 's-transfer', generation: 1, projection: '/c.ts' },
      });
      const r5 = await waitReply(5);
      expect([...r5.result!.projection!.tree]).toEqual([10, 20, 30]);
      expect(slab.buffer.byteLength).toBe(6);
      expect([...slab]).toEqual([9, 9, 10, 20, 30, 9]);

      // 6. SharedArrayBuffer-backed projection.tree -> safely cloned without DataCloneError.
      const sab = new SharedArrayBuffer(4);
      const sabTree = new Uint8Array(sab);
      sabTree.set([41, 42, 43, 44]);
      nextReply = () => ({
        projection: {
          origins: [],
          reverse: {},
          aliases: null,
          tree: sabTree,
        },
      });
      workerPort.postMessage({
        taskId: 1,
        reqId: 6,
        request: { session: 's-transfer', generation: 1, projection: '/d.ts' },
      });
      const r6 = await waitReply(6);
      expect([...r6.result!.projection!.tree]).toEqual([41, 42, 43, 44]);

      // 7. Cached packets -> NEVER transferred (remain intact on host).
      const cachedPacket = new Uint8Array([82, 84, 83, 54]);
      nextReply = () => ({ packets: [cachedPacket] });
      workerPort.postMessage({
        taskId: 1,
        reqId: 7,
        request: { session: 's-transfer', generation: 1, queries: [] },
      });
      const r7 = await waitReply(7);
      expect([...r7.result!.packets![0]]).toEqual([82, 84, 83, 54]);
      expect(cachedPacket.buffer.byteLength).toBe(4);
      expect([...cachedPacket]).toEqual([82, 84, 83, 54]);

      // 8. Native PluginTypeServices host replies (assumeTransportOwnedTrees=true)
      //    record transfer lists at construction time for both projection and source trees.
      const nativeHost = new PluginTypeServices();
      const nativeDescriptor = {
        generation: 1,
        currentDirectory: '/repo',
        compilerOptions: {},
        sources: [],
      };
      const nativeProjTree = new Uint8Array([61, 62, 63]);
      const nativeProjReply = await nativeHost.query(
        {
          session: 's-native',
          generation: 1,
          open: true,
          projection: '/native-proj.ts',
        },
        new AbortController().signal,
        async (req) =>
          req.open
            ? { descriptor: nativeDescriptor }
            : {
                projection: {
                  origins: [],
                  reverse: {},
                  aliases: null,
                  tree: nativeProjTree,
                },
              },
        true,
      );
      nextReply = () => nativeProjReply;
      workerPort.postMessage({
        taskId: 1,
        reqId: 8,
        request: {
          session: 's-transfer',
          generation: 1,
          projection: '/native-proj.ts',
        },
      });
      const r8 = await waitReply(8);
      expect([...r8.result!.projection!.tree]).toEqual([61, 62, 63]);
      expect(nativeProjTree.buffer.byteLength).toBe(0);

      const nativeSourceTree = new Uint8Array([64, 65]);
      const nativeSourceReply = await nativeHost.query(
        {
          session: 's-native',
          generation: 1,
          source: '/native-src.ts',
        },
        new AbortController().signal,
        async () => ({
          source: { fileName: '/native-src.ts', tree: nativeSourceTree },
        }),
        true,
      );
      nextReply = () => nativeSourceReply;
      workerPort.postMessage({
        taskId: 1,
        reqId: 9,
        request: {
          session: 's-transfer',
          generation: 1,
          source: '/native-src.ts',
        },
      });
      const r9 = await waitReply(9);
      expect([...r9.result!.source!.tree!]).toEqual([64, 65]);
      expect(nativeSourceTree.buffer.byteLength).toBe(0);
      nativeHost.close();

      // 9. Custom transport replies with single-shot getters (trees.shift()):
      //    HostTypeBridge must not inspect custom replies before postMessage,
      //    so each getter runs exactly once and the worker receives [10, 20].
      const sourceTrees: Array<Uint8Array | undefined> = [
        new Uint8Array([10, 20]),
      ];
      let sourceGetterCalls = 0;
      const wakeBeforeSingleShot = Atomics.load(controlView, BRIDGE_WAKE_IDX);
      nextReply = () => ({
        source: {
          fileName: '/getter-once.ts',
          get tree() {
            sourceGetterCalls++;
            return sourceTrees.shift();
          },
        },
      });
      workerPort.postMessage({
        taskId: 1,
        reqId: 10,
        request: {
          session: 's-transfer',
          generation: 1,
          source: '/getter-once.ts',
        },
      });
      const r10 = await waitReply(10);
      expect(sourceGetterCalls).toBe(1);
      expect(r10.error).toBeUndefined();
      expect([...r10.result!.source!.tree!]).toEqual([10, 20]);
      expect(Atomics.load(controlView, BRIDGE_WAKE_IDX)).toBeGreaterThan(
        wakeBeforeSingleShot,
      );

      const projectionTrees: Array<Uint8Array | undefined> = [
        new Uint8Array([10, 20]),
      ];
      let projectionGetterCalls = 0;
      nextReply = () => ({
        projection: {
          origins: [],
          reverse: {},
          aliases: null,
          get tree() {
            projectionGetterCalls++;
            return projectionTrees.shift() as Uint8Array;
          },
        },
      });
      workerPort.postMessage({
        taskId: 1,
        reqId: 11,
        request: {
          session: 's-transfer',
          generation: 1,
          projection: '/getter-once-proj.ts',
        },
      });
      const r11 = await waitReply(11);
      expect(projectionGetterCalls).toBe(1);
      expect(r11.error).toBeUndefined();
      expect([...r11.result!.projection!.tree]).toEqual([10, 20]);

      // 10. Custom transport reply whose getter throws Error('read failed'):
      //     HostTypeBridge catches inside try, emits no unhandled rejection,
      //     sends an error reply, wakes the worker cleanly, and stays usable.
      const unhandledRejections: unknown[] = [];
      const onUnhandledRejection = (reason: unknown) => {
        unhandledRejections.push(reason);
      };
      process.on('unhandledRejection', onUnhandledRejection);
      try {
        let throwingCalls = 0;
        const wakeBeforeThrow = Atomics.load(controlView, BRIDGE_WAKE_IDX);
        nextReply = () => ({
          source: {
            fileName: '/getter-throws.ts',
            get tree(): Uint8Array {
              throwingCalls++;
              throw new Error('read failed');
            },
          },
        });
        workerPort.postMessage({
          taskId: 1,
          reqId: 12,
          request: {
            session: 's-transfer',
            generation: 1,
            source: '/getter-throws.ts',
          },
        });
        const r12 = await waitReply(12);
        // Wait a timer turn so any accidental unhandled rejection would surface.
        await new Promise((resolve) => setTimeout(resolve, 10));
        expect(throwingCalls).toBe(1);
        expect(unhandledRejections).toEqual([]);
        expect(r12).toEqual({
          reqId: 12,
          error: { name: 'Error', message: 'read failed' },
        });
        expect(Atomics.load(controlView, BRIDGE_WAKE_IDX)).toBeGreaterThan(
          wakeBeforeThrow,
        );

        // Subsequent request over the same bridge continues working normally.
        nextReply = () => ({
          source: { fileName: '/after-throw.ts', tree: new Uint8Array([99]) },
        });
        workerPort.postMessage({
          taskId: 1,
          reqId: 13,
          request: {
            session: 's-transfer',
            generation: 1,
            source: '/after-throw.ts',
          },
        });
        const r13 = await waitReply(13);
        expect(r13.error).toBeUndefined();
        expect([...r13.result!.source!.tree!]).toEqual([99]);
      } finally {
        process.off('unhandledRejection', onUnhandledRejection);
      }
    } finally {
      bridge?.close();
      workerPort.close();
    }
  });

  test('TypeView, SymbolView, and SignatureView preserve descriptor/enumerability/in/prototype semantics with shared static getters', () => {
    const typeFacts = new Map<number, ReturnType<ViewHost['typeFact']>>([
      [
        1,
        {
          flags: ['String'],
          symbol: 0,
          aliasSymbol: 0,
          intrinsicName: 'string',
          escapedName: undefined,
          objectFlags: undefined,
          value: undefined,
          typeOperands: undefined,
          target: 0,
          aliasTypeArguments: undefined,
          typeParameters: undefined,
          tuple: undefined,
        },
      ],
      [
        2,
        {
          flags: ['Union'],
          symbol: 0,
          aliasSymbol: 0,
          intrinsicName: undefined,
          escapedName: undefined,
          objectFlags: undefined,
          value: undefined,
          typeOperands: [1, 3],
          target: 0,
          aliasTypeArguments: undefined,
          typeParameters: undefined,
          tuple: undefined,
        },
      ],
      [
        3,
        {
          flags: ['StringLiteral'],
          symbol: 0,
          aliasSymbol: 0,
          intrinsicName: undefined,
          escapedName: undefined,
          objectFlags: undefined,
          value: 'hello',
          typeOperands: undefined,
          target: 0,
          aliasTypeArguments: undefined,
          typeParameters: undefined,
          tuple: undefined,
        },
      ],
      [
        4,
        {
          flags: ['Object'],
          symbol: 10,
          aliasSymbol: 0,
          intrinsicName: undefined,
          escapedName: undefined,
          objectFlags: ['Mapped'],
          value: undefined,
          typeOperands: undefined,
          target: 0,
          aliasTypeArguments: undefined,
          typeParameters: undefined,
          tuple: undefined,
        },
      ],
    ]);

    const views = new Map<number, ReturnType<typeof createTypeView>>();
    const dummyChecker = {} as ViewHost['checker'];
    const host: ViewHost = {
      typescript: TYPESCRIPT_COMPILER_DATA,
      checker: dummyChecker,
      ensure: () => undefined,
      withReplyRecords: (run) => run(),
      query: (() => {
        throw new Error('unexpected query');
      }) as ViewHost['query'],
      typeFact: (id) => typeFacts.get(id)!,
      symbolFact: () => ({
        name: 'sym',
        escapedName: 'sym',
        flags: 1,
        checkFlags: undefined,
        parent: 0,
        declarations: undefined,
        valueDeclaration: undefined,
      }),
      signatureFact: () => ({
        parameters: [],
        declaration: undefined,
        typeParameters: undefined,
        thisParameter: 0,
        minArgumentCount: 0,
      }),
      type: (id) => views.get(id),
      symbol: () => undefined,
      signature: () => undefined,
      typesFor: (ids) =>
        ids.map((i) => views.get(i)!).filter((v) => v !== undefined),
      symbolsFor: () => [],
      indexInfo: () => {
        throw new Error('unexpected indexInfo');
      },
      nodeRef: () => undefined,
      sourceView: () => undefined,
      diagnosticSourceView: () => undefined,
      conditionalRootFor: (_node, create) => create(),
    };

    const strType = createTypeView(host, 1);
    const litType = createTypeView(host, 3);
    views.set(1, strType);
    views.set(3, litType);
    const unionType = createTypeView(host, 2);
    const mappedType = createTypeView(host, 4);

    // Exact own-property descriptor & enumerability semantics on TypeView
    expect(Object.keys(strType)).toEqual([
      'id',
      'checker',
      'flags',
      'intrinsicName',
    ]);
    expect(Object.keys(unionType)).toEqual([
      'id',
      'checker',
      'flags',
      'aliasSymbol',
      'aliasTypeArguments',
      'types',
    ]);
    expect(Object.keys(litType)).toEqual([
      'id',
      'checker',
      'flags',
      'symbol',
      'value',
    ]);
    expect(Object.keys(mappedType)).toEqual([
      'id',
      'checker',
      'flags',
      'objectFlags',
      'symbol',
      'aliasSymbol',
      'aliasTypeArguments',
      'typeParameter',
      'constraintType',
      'templateType',
      'modifiersType',
    ]);

    expect('types' in unionType).toBe(true);
    expect('types' in strType).toBe(false);
    expect('typeParameter' in mappedType).toBe(true);
    expect('typeParameter' in strType).toBe(false);
    expect('value' in litType).toBe(true);
    expect('value' in strType).toBe(false);
    expect('typeArguments' in strType).toBe(true);
    expect(Object.prototype.hasOwnProperty.call(strType, 'flags')).toBe(true);
    expect(Object.prototype.hasOwnProperty.call(strType, 'typeArguments')).toBe(
      false,
    );

    expect(Object.getOwnPropertyDescriptor(strType, 'id')).toEqual({
      value: 1,
      writable: false,
      enumerable: true,
      configurable: false,
    });
    const strFlagsDesc = Object.getOwnPropertyDescriptor(strType, 'flags');
    const unionFlagsDesc = Object.getOwnPropertyDescriptor(unionType, 'flags');
    expect(strFlagsDesc?.enumerable).toBe(true);
    expect(strFlagsDesc?.configurable).toBe(false);
    expect(typeof strFlagsDesc?.get).toBe('function');
    // Shared static getter descriptor across instances (no per-instance closure)
    expect(strFlagsDesc?.get).toBe(unionFlagsDesc?.get);
    expect(Object.getPrototypeOf(strType)).toBe(
      Object.getPrototypeOf(unionType),
    );
    expect(Object.getOwnPropertyDescriptor(strType, 'typeArguments')).toBe(
      undefined,
    );
    expect(unionType.types).toEqual([strType, litType]);
    expect(litType.value).toBe('hello');

    // Exact own-property descriptor & prototype semantics on SymbolView
    const sym1 = createSymbolView(host, 10, { knownName: 'alpha' });
    const sym2 = createSymbolView(host, 11, { knownName: 'beta' });
    expect(Object.keys(sym1)).toEqual([
      'id',
      'name',
      'escapedName',
      'flags',
      'parent',
      'declarations',
      'valueDeclaration',
      'exports',
      'members',
      'links',
    ]);
    expect('name' in sym1).toBe(true);
    expect('getName' in sym1).toBe(true);
    expect(Object.prototype.hasOwnProperty.call(sym1, 'name')).toBe(true);
    expect(Object.prototype.hasOwnProperty.call(sym1, 'getName')).toBe(false);
    const symNameDesc1 = Object.getOwnPropertyDescriptor(sym1, 'name');
    const symNameDesc2 = Object.getOwnPropertyDescriptor(sym2, 'name');
    expect(symNameDesc1?.enumerable).toBe(true);
    expect(symNameDesc1?.get).toBe(symNameDesc2?.get);
    expect(sym1.name).toBe('alpha');
    expect(sym1.getName()).toBe('alpha');

    // Exact own-property descriptor & prototype semantics on SignatureView
    const sig1 = createSignatureView(host, 20);
    const sig2 = createSignatureView(host, 21);
    expect(Object.keys(sig1)).toEqual([
      'id',
      'parameters',
      'declaration',
      'typeParameters',
      'thisParameter',
      'minArgumentCount',
    ]);
    expect('parameters' in sig1).toBe(true);
    expect('getReturnType' in sig1).toBe(true);
    expect(Object.prototype.hasOwnProperty.call(sig1, 'parameters')).toBe(true);
    expect(Object.prototype.hasOwnProperty.call(sig1, 'getReturnType')).toBe(
      false,
    );
    const sigParamDesc1 = Object.getOwnPropertyDescriptor(sig1, 'parameters');
    const sigParamDesc2 = Object.getOwnPropertyDescriptor(sig2, 'parameters');
    expect(sigParamDesc1?.enumerable).toBe(true);
    expect(sigParamDesc1?.get).toBe(sigParamDesc2?.get);
    expect(sig1.parameters).toEqual([]);
    expect(sig1.minArgumentCount).toBe(0);
  });

  test('TypePacketReader lazily allocates strings, accounts for them in retainedBytes/LRU eviction, and recordQueryKey matches typeQueryKey', () => {
    for (const op of [
      'typeRecord',
      'symbolRecord',
      'signatureRecord',
    ] as const) {
      expect(recordQueryKey(7, op, 12345)).toBe(
        typeQueryKey({ generation: 7, op, args: { id: 12345 } }),
      );
    }

    const makeStringPacket = (text: string): Uint8Array => {
      const buf = new Uint8Array(16 + text.length * 2);
      const dv = new DataView(buf.buffer);
      dv.setUint32(0, 0x36535452, true); // RTS6
      dv.setUint32(4, 3, true); // kind 3 = string
      dv.setUint32(8, 12, true); // string offset = 12
      dv.setUint32(12, text.length, true);
      for (let i = 0; i < text.length; i++) {
        dv.setUint16(16 + i * 2, text.charCodeAt(i), true);
      }
      return buf;
    };

    const makeHandlePacket = (id: number): Uint8Array => {
      const buf = new Uint8Array(16);
      const dv = new DataView(buf.buffer);
      dv.setUint32(0, 0x36535452, true);
      dv.setUint32(4, 1, true); // kind 1 = uint32
      dv.setUint32(8, id, true);
      return buf;
    };

    const makeTypeRecord = (intrinsicName: string): Uint8Array => {
      const buf = new Uint8Array(128);
      const dv = new DataView(buf.buffer);
      dv.setUint32(0, 0x36535452, true);
      dv.setUint32(4, 5, true);
      dv.setUint32(8, 64, true);
      dv.setUint32(20, 92, true);
      dv.setUint32(64, 1, true);
      dv.setUint32(68, 72, true);
      const writeUtf16 = (off: number, s: string) => {
        dv.setUint32(off, s.length, true);
        for (let i = 0; i < s.length; i++) {
          dv.setUint16(off + 4 + i * 2, s.charCodeAt(i), true);
        }
      };
      writeUtf16(72, 'String');
      writeUtf16(92, intrinsicName);
      return buf;
    };

    const intReader = new TypePacketReader(makeHandlePacket(42));
    expect(intReader.retainedBytes).toBe(16);
    expect(intReader.scalar('stringType')).toBe(42);
    // Non-string packets never allocate or charge for decoded strings
    expect(intReader.retainedBytes).toBe(16);
    intReader.close();
    expect(intReader.retainedBytes).toBe(0);

    const payload = 'x'.repeat(200);
    const strPacket = makeStringPacket(payload);
    const strReader = new TypePacketReader(strPacket);
    expect(strReader.retainedBytes).toBe(strPacket.byteLength);
    expect(strReader.scalar('typeString')).toBe(payload);
    expect(strReader.retainedBytes).toBeGreaterThan(strPacket.byteLength);
    const afterFirstRead = strReader.retainedBytes;
    // Cached repeat read does not double-count stringBytes
    expect(strReader.scalar('typeString')).toBe(payload);
    expect(strReader.retainedBytes).toBe(afterFirstRead);
    strReader.close();
    expect(strReader.retainedBytes).toBe(0);

    // Tight budget: two string packets fit raw byteLength, but once their
    // decoded strings are accounted for, the second evicts the first.
    const longA = 'A'.repeat(250);
    const longB = 'B'.repeat(250);
    const pktA = makeStringPacket(longA);
    const pktB = makeStringPacket(longB);
    let typeStringCalls = 0;
    const client = new TypeServiceClient(
      TYPESCRIPT_COMPILER_DATA,
      {
        generation: 1,
        currentDirectory: '/repo',
        compilerOptions: {},
        sources: [],
      },
      (q) => {
        if (q.op === 'stringType') return makeHandlePacket(1);
        if (q.op === 'numberType') return makeHandlePacket(2);
        if (q.op === 'typeRecord') {
          return makeTypeRecord(q.args.id === 1 ? 'string' : 'number');
        }
        if (q.op === 'typeString') {
          typeStringCalls++;
          return q.args.id === 1 ? pktA : pktB;
        }
        throw new Error(`unexpected op: ${q.op}`);
      },
      () => undefined,
      // Raw pktA + pktB is ~1032 bytes, but each decoded string adds ~532 bytes
      // so both together (~2100+ bytes) exceed 1500 bytes and must trigger LRU eviction.
      { maxFactsBytes: 1500 },
    );
    try {
      const t1 = client.checker.getStringType();
      const t2 = client.checker.getNumberType();
      expect(client.checker.typeToString(t1)).toBe(longA);
      expect(client.checker.typeToString(t2)).toBe(longB);
      expect(typeStringCalls).toBe(2);
      // t1's string packet should have been evicted by t2's decoded string bytes
      expect(client.checker.typeToString(t1)).toBe(longA);
      expect(typeStringCalls).toBe(3);
    } finally {
      client.close();
    }
  });

  test('FileSyntaxViews clones projection.reverse by default and shares it without cloning when ownedProjection is true', () => {
    const fakeTsNode = {};
    const fakeEstreeNode: ESTreeNode = {
      type: 'Identifier',
      range: [0, 1],
      loc: { start: { line: 1, column: 0 }, end: { line: 1, column: 1 } },
      start: 0,
      end: 1,
    };
    const fakeRegistry = {
      attach: () => undefined,
      releaseFile: () => undefined,
      sourceView: () => undefined,
      locationOrUndefined: (n: object) =>
        n === fakeTsNode ? { file: '/a.ts', index: 5 } : undefined,
      nodeRef: () => fakeTsNode,
      firstToken: () => undefined,
    };
    const frame = {
      text: 'x',
      hasBOM: false,
      ast: fakeEstreeNode,
      nodes: [undefined, fakeEstreeNode],
      lineStarts: [0],
      comments: [],
      tokenTypes: new Uint8Array(0),
      tokenStarts: new Uint32Array(0),
      tokenEnds: new Uint32Array(0),
    } as unknown as DecodedFrame;
    const binding = { generation: 1, sourceFileName: '/a.ts' };

    // 1. Default (ownedProjection = false): defensive copy isolates caller mutation
    const callerReverse: Record<string, number> = { 5: 1 };
    const defaultProj: TypeServiceProjection = {
      sourceFileName: '/a.ts',
      binding,
      tree: new Uint8Array(0),
      origins: [0, 5],
      reverse: callerReverse,
      aliases: null,
    };
    const unowned = new FileSyntaxViews(
      fakeRegistry as never,
      binding,
      () => undefined,
    );
    unowned.attach(frame, defaultProj, '/a.ts');
    delete callerReverse[5];
    expect(unowned.tsNodeToESTreeNodeMap.get(fakeTsNode)).toBe(fakeEstreeNode);
    unowned.close();

    // 2. ownedProjection = true: avoids cloning projection.reverse
    let ownKeysCalls = 0;
    const ownedReverse = new Proxy<Record<string, number>>(
      { 5: 1 },
      {
        ownKeys(target) {
          ownKeysCalls++;
          return Reflect.ownKeys(target);
        },
      },
    );
    const ownedProj: TypeServiceProjection = {
      sourceFileName: '/a.ts',
      binding,
      tree: new Uint8Array(0),
      origins: [0, 5],
      reverse: ownedReverse,
      aliases: null,
    };
    const owned = new FileSyntaxViews(
      fakeRegistry as never,
      binding,
      () => undefined,
      { attached: false },
      true,
    );
    owned.attach(frame, ownedProj, '/a.ts');
    expect(ownKeysCalls).toBe(0);
    expect(owned.tsNodeToESTreeNodeMap.get(fakeTsNode)).toBe(fakeEstreeNode);
    owned.close();
  });

  test('binary RTO1 origins attachment resolves, transfers zero-copy, decodes dense/sparse/aliases, and populates lazy Map forward views', async () => {
    function buildRto1(opts: {
      denseReverse: boolean;
      origins: number[];
      reverseEntries: Array<[number, number]>;
      firstTokens?: Array<[number, number]>;
      aliases?: Array<[number, number, number, number, number]>;
      seqMembers?: Array<[number, number[]]>;
      chainAliases?: Array<[number, number, number, number, number]>;
    }): Uint8Array {
      const firstTokens = opts.firstTokens ?? [];
      const aliases = opts.aliases ?? [];
      const seqMembers = opts.seqMembers ?? [];
      const chainAliases = opts.chainAliases ?? [];
      let reverseWords = opts.reverseEntries.length * 2;
      let reverseCount = opts.reverseEntries.length;
      if (opts.denseReverse) {
        const maxKey = opts.reverseEntries.reduce(
          (m, [k]) => Math.max(m, k),
          -1,
        );
        reverseCount = maxKey + 1;
        reverseWords = reverseCount;
      }
      const seqWords = seqMembers.reduce((s, [, m]) => s + 2 + m.length, 0);
      const totalWords =
        8 +
        opts.origins.length +
        reverseWords +
        firstTokens.length * 2 +
        aliases.length * 5 +
        seqWords +
        chainAliases.length * 5;
      const out = new Uint8Array(totalWords * 4);
      const dv = new DataView(out.buffer);
      const put = (idx: number, val: number) =>
        dv.setUint32(idx * 4, val, true);
      put(0, 0x314f5452); // "RTO1"
      put(1, opts.denseReverse ? 1 : 0);
      put(2, opts.origins.length);
      put(3, reverseCount);
      put(4, firstTokens.length);
      put(5, aliases.length);
      put(6, seqMembers.length);
      put(7, chainAliases.length);
      let pos = 8;
      for (const v of opts.origins) put(pos++, v);
      if (opts.denseReverse) {
        for (const [k, v] of opts.reverseEntries) put(pos + k, v);
        pos += reverseWords;
      } else {
        for (const [k, v] of opts.reverseEntries) {
          put(pos++, k);
          put(pos++, v);
        }
      }
      for (const [k, v] of firstTokens) {
        put(pos++, k);
        put(pos++, v);
      }
      for (const a of aliases) {
        for (const v of a) put(pos++, v);
      }
      for (const [seqId, members] of seqMembers) {
        put(pos++, seqId);
        put(pos++, members.length);
        for (const m of members) put(pos++, m);
      }
      for (const c of chainAliases) {
        for (const v of c) put(pos++, v);
      }
      return out;
    }

    // 1. resolveTypeServiceReply reads originsAttachment alongside treeAttachment.
    const treeBuf = Buffer.from([1, 2, 3, 4]);
    const originsBuf = buildRto1({
      denseReverse: true,
      origins: [0, 5, 0],
      reverseEntries: [[5, 1]],
      firstTokens: [[2, 7]],
      aliases: [[20, 1, 1, 0, 1]],
      seqMembers: [[1, [1]]],
      chainAliases: [[30, 31, 1, 0, 1]],
    });
    const nativeResolved = resolveNativeTypeServiceReply({
      kind: 'response',
      id: 1,
      data: {
        projection: { treeAttachment: 0, originsAttachment: 1 },
      },
      attachments: [treeBuf, originsBuf],
    });
    expect(nativeResolved.projection?.tree).toEqual(treeBuf);
    expect(
      nativeResolved.projection &&
        'originsBinary' in nativeResolved.projection &&
        nativeResolved.projection.originsBinary,
    ).toEqual(Buffer.from(originsBuf));

    const publicResolved = resolveTypeServiceReply({
      kind: 'response',
      id: 1,
      data: {
        projection: { treeAttachment: 0, originsAttachment: 1 },
      },
      attachments: [treeBuf, originsBuf],
    });
    expect(publicResolved.projection?.tree).toEqual(treeBuf);
    expect(publicResolved.projection?.origins).toEqual([0, 5, 0]);
    expect(publicResolved.projection?.reverse).toEqual({ '5': 1 });

    // 2. PluginTypeServices transfers BOTH tree and originsBinary over MessagePort.
    const host = new PluginTypeServices();
    const replyTree = new Uint8Array([9, 8, 7]);
    const replyOrigins = new Uint8Array(originsBuf);
    const workerReply = await host.query(
      { session: 'bin-1', generation: 1, open: true, projection: '/a.ts' },
      new AbortController().signal,
      async (req) => {
        if (req.open) {
          return {
            descriptor: {
              generation: 1,
              currentDirectory: '/',
              compilerOptions: {},
              languageVersion: ts.ScriptTarget.LatestStandard,
              sources: [],
            },
          };
        }
        return {
          projection: { tree: replyTree, originsBinary: replyOrigins },
        };
      },
      true,
    );
    expect(workerReply.projection?.tree).toBe(replyTree);
    expect(workerReply.projection?.originsBinary).toBe(replyOrigins);
    host.close();

    // 3. FileSyntaxViews decodes dense & sparse RTO1, lazily populates Map forward,
    //    and clears it on close().
    const tsNode5 = {};
    const tsToken7 = {};
    const tsNode20 = {};
    const tsNode30 = {};
    const tsNode31 = {};
    const n1: ESTreeNode = {
      type: 'Identifier',
      range: [0, 1],
      loc: { start: { line: 1, column: 0 }, end: { line: 1, column: 1 } },
      start: 0,
      end: 1,
    };
    const n2: ESTreeNode = {
      type: 'Identifier',
      range: [1, 2],
      loc: { start: { line: 1, column: 1 }, end: { line: 1, column: 2 } },
      start: 1,
      end: 2,
    };
    const fakeRegistry = {
      attach: () => undefined,
      releaseFile: () => undefined,
      sourceView: () => undefined,
      locationOrUndefined: (n: object) => {
        if (n === tsNode5) return { file: '/a.ts', index: 5 };
        if (n === tsNode20) return { file: '/a.ts', index: 20 };
        if (n === tsNode30) return { file: '/a.ts', index: 30 };
        return undefined;
      },
      nodeRef: ({ index }: { file: string; index: number }) =>
        index === 5 ? tsNode5 : index === 31 ? tsNode31 : undefined,
      firstToken: ({ index }: { file: string; index: number }) =>
        index === 7 ? tsToken7 : undefined,
    };
    const frame = {
      text: 'xy',
      hasBOM: false,
      ast: n1,
      nodes: [undefined, n1, n2],
      lineStarts: [0],
      comments: [],
      tokenTypes: new Uint8Array(0),
      tokenStarts: new Uint32Array(0),
      tokenEnds: new Uint32Array(0),
    } as unknown as DecodedFrame;
    const binding = { generation: 1, sourceFileName: '/a.ts' };

    const view = new FileSyntaxViews(
      fakeRegistry as never,
      binding,
      () => undefined,
      { attached: false },
      true,
    );
    const ownedBinary = new Uint8Array(originsBuf);
    view.attach(
      frame,
      {
        sourceFileName: '/a.ts',
        binding,
        tree: new Uint8Array(0),
        originsBinary: ownedBinary,
      },
      '/a.ts',
    );
    const internal = view as unknown as {
      forward?: Map<ESTreeNode, number>;
      reverseDense?: Uint32Array;
    };
    // Forward Map is not eagerly constructed until esTreeNodeToTSNodeMap is used.
    expect(internal.forward).toBeUndefined();
    // Dense reverse shares the owned binary buffer zero-copy.
    expect(internal.reverseDense?.buffer).toBe(ownedBinary.buffer);

    expect(view.tsNodeToESTreeNodeMap.has(tsNode5)).toBe(true);
    expect(view.tsNodeToESTreeNodeMap.get(tsNode5)).toBe(n1);
    const seqAlias = view.tsNodeToESTreeNodeMap.get(tsNode20);
    expect(seqAlias?.type).toBe('SequenceExpression');
    const chainAlias = view.tsNodeToESTreeNodeMap.get(tsNode30);
    expect(chainAlias?.type).toBe('ChainExpression');
    expect(internal.forward).toBeUndefined();

    // Accessing esTreeNodeToTSNodeMap lazily builds a Map (not WeakMap) including
    // direct origins, firstTokens, and previously materialized aliases.
    expect(view.esTreeNodeToTSNodeMap.get(n1)).toBe(tsNode5);
    expect(internal.forward).toBeInstanceOf(Map);
    expect(view.esTreeNodeToTSNodeMap.get(n2)).toBe(tsToken7);
    expect(view.esTreeNodeToTSNodeMap.get(chainAlias!)).toBe(tsNode31);
    view.close();
    expect(internal.forward).toBeUndefined();

    // Sparse reverse mode + invalid binary rejection.
    const sparseBinary = buildRto1({
      denseReverse: false,
      origins: [0, 5, 0],
      reverseEntries: [
        [5, 1],
        [999999, 0],
      ],
    });
    const sparseView = new FileSyntaxViews(
      fakeRegistry as never,
      binding,
      () => undefined,
      { attached: false },
      false,
    );
    sparseView.attach(
      frame,
      {
        sourceFileName: '/a.ts',
        binding,
        tree: new Uint8Array(0),
        originsBinary: sparseBinary,
      },
      '/a.ts',
    );
    expect(sparseView.tsNodeToESTreeNodeMap.get(tsNode5)).toBe(n1);
    sparseView.close();

    const badView = new FileSyntaxViews(
      fakeRegistry as never,
      binding,
      () => undefined,
    );
    expect(() =>
      badView.attach(
        frame,
        {
          sourceFileName: '/a.ts',
          binding,
          tree: new Uint8Array(0),
          originsBinary: new Uint8Array([1, 2, 3, 4]),
        },
        '/a.ts',
      ),
    ).toThrow(/stale or incompatible projection origins/);
  });

  test('SharedByteBudget evicts LRU sibling sessions before self and releases bytes on close', () => {
    const budget = new SharedByteBudget(100);
    const evicted: string[] = [];
    let aBytes = 60;
    let bBytes = 30;
    const pA = {
      evictOldest() {
        if (aBytes === 0) return 0;
        const freed = Math.min(30, aBytes);
        aBytes -= freed;
        budget.release(freed);
        evicted.push(`A:${freed}`);
        return freed;
      },
    };
    const pB = {
      evictOldest() {
        if (bBytes === 0) return 0;
        const freed = Math.min(30, bBytes);
        bBytes -= freed;
        budget.release(freed);
        evicted.push(`B:${freed}`);
        return freed;
      },
    };

    expect(budget.reserve(pA, 60)).toBe(true);
    budget.add(pA, 60);
    expect(budget.reserve(pB, 30)).toBe(true);
    budget.add(pB, 30);
    expect(budget.bytes).toBe(90);

    // Reserving 35 more for B must evict LRU sibling A before B.
    expect(budget.reserve(pB, 35)).toBe(true);
    budget.add(pB, 35);
    bBytes += 35;
    expect(evicted).toEqual(['A:30']);
    expect(budget.bytes).toBe(95);

    budget.unregister(pA, aBytes);
    budget.unregister(pB, bBytes);
    expect(budget.bytes).toBe(0);

    // Verify GenerationSyntaxViews constructor accepts ownedReplies & sharedSyntaxBudget
    // and unregisters cleanly on close.
    const syntax = new GenerationSyntaxViews(
      TYPESCRIPT_COMPILER_DATA,
      {
        generation: 1,
        currentDirectory: '/',
        compilerOptions: {},
        languageVersion: ts.ScriptTarget.LatestStandard,
        sources: [],
      },
      undefined,
      () => [],
      () => undefined,
      4 << 20,
      1 << 20,
      () => undefined,
      true,
      budget,
    );
    syntax.close();
    expect(budget.bytes).toBe(0);
  });
});
