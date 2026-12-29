import { afterEach, describe, expect, test } from 'rstack/test';
import { BrowserRslintService } from '../src/browser.js';
import { createWorkerRuntime, encodeMessage } from '../src/worker.js';

function decodeFrame(bytes: Uint8Array): unknown {
  const len =
    (bytes[0] | (bytes[1] << 8) | (bytes[2] << 16) | (bytes[3] << 24)) >>> 0;
  expect(bytes.byteLength).toBe(4 + len);
  return JSON.parse(new TextDecoder().decode(bytes.subarray(4)));
}

function readAllStdinFrames(fs: any, count: number): unknown[] {
  const frames: unknown[] = [];
  for (let i = 0; i < count; i++) {
    const header = new Uint8Array(4);
    let headerRead = 0;
    fs.read(0, header, 0, 4, null, (err: Error | null, n?: number) => {
      expect(err).toBeNull();
      headerRead = n ?? 0;
    });
    expect(headerRead).toBe(4);
    const len =
      (header[0] | (header[1] << 8) | (header[2] << 16) | (header[3] << 24)) >>>
      0;
    const payload = new Uint8Array(len);
    let payloadRead = 0;
    fs.read(0, payload, 0, len, null, (err: Error | null, n?: number) => {
      expect(err).toBeNull();
      payloadRead = n ?? 0;
    });
    expect(payloadRead).toBe(len);
    frames.push(JSON.parse(new TextDecoder().decode(payload)));
  }
  return frames;
}

describe('rslint-wasm worker runtime', () => {
  function setupRuntime() {
    const posted: Array<{ message: Uint8Array; transfer?: Transferable[] }> =
      [];
    const fs: Record<string, any> = {};
    const proc: Record<string, any> = {};
    const runtime = createWorkerRuntime({
      postMessage: (message: Uint8Array, transfer?: Transferable[]) => {
        posted.push({ message, transfer });
      },
      fs,
      process: proc,
      initializeWasm: async () => {
        await Promise.resolve();
      },
    });
    return { posted, fs, proc, runtime };
  }

  test('preserves caller message IDs without shadowing and does not leak pendingMessages', async () => {
    const { posted, fs, runtime } = setupRuntime();

    // Request before init fails with the caller's exact ID
    await runtime.handleRequest({
      data: { id: 99, kind: 'lint', data: {} },
    } as MessageEvent);
    expect(posted).toHaveLength(1);
    expect(decodeFrame(posted[0].message)).toEqual({
      id: 99,
      kind: 'error',
      data: { message: 'service is not running' },
    });

    await runtime.handleRequest({
      data: { kind: 'init', data: { wasmURL: 'mock.wasm' } },
    } as MessageEvent);
    expect(posted).toHaveLength(2);
    expect(decodeFrame(posted[1].message)).toEqual({
      kind: 'response',
      data: { status: 'ok' },
    });

    // Send non-sequential IDs and verify exact IDs are written to WASM stdin
    await runtime.handleRequest({
      data: { id: 7, kind: 'handshake', data: { version: 1 } },
    } as MessageEvent);
    await runtime.handleRequest({
      data: { id: 42, kind: 'lint', data: { files: ['/index.ts'] } },
    } as MessageEvent);
    await runtime.handleRequest({
      data: { id: 1001, kind: 'exit', data: {} },
    } as MessageEvent);

    const frames = readAllStdinFrames(fs, 3);
    expect(frames).toEqual([
      { id: 7, kind: 'handshake', data: { version: 1 } },
      { id: 42, kind: 'lint', data: { files: ['/index.ts'] } },
      { id: 1001, kind: 'exit', data: {} },
    ]);

    // Triggering handleError must not post phantom errors for previously forwarded IDs
    const postedBeforeError = posted.length;
    runtime.handleError({ message: 'boom' } as ErrorEvent);
    expect(posted).toHaveLength(postedBeforeError);
  });

  test('fs.readFileSync and fs.openSync return values from memfs', async () => {
    const { fs, runtime } = setupRuntime();
    await runtime.handleRequest({
      data: { kind: 'init', data: { wasmURL: 'mock.wasm' } },
    } as MessageEvent);

    const content = fs.readFileSync('/index.ts', 'utf8');
    expect(content).toBe('let a:any; a.b = 10');

    const fd = fs.openSync('/tsconfig.json', 'r');
    expect(typeof fd).toBe('number');
    expect(fd).toBeGreaterThan(2);
  });

  test('fs.read for non-stdin fd returns immediately without double callback or stdin corruption', async () => {
    const { fs, runtime } = setupRuntime();
    await runtime.handleRequest({
      data: { kind: 'init', data: { wasmURL: 'mock.wasm' } },
    } as MessageEvent);

    // Case 1: stdin already has a queued message when reading a regular file
    await runtime.handleRequest({
      data: { id: 10, kind: 'lint', data: { tag: 'keep-me' } },
    } as MessageEvent);

    const fd1 = fs.openSync('/index.ts', 'r');
    const buf1 = new Uint8Array(64);
    let calls1 = 0;
    const bytesRead1 = await new Promise<number>((resolve, reject) => {
      fs.read(fd1, buf1, 0, buf1.length, 0, (err: Error | null, n?: number) => {
        calls1++;
        if (err) reject(err);
        else resolve(n ?? 0);
      });
    });
    // Allow any stray sync/async second callback to settle
    await new Promise((r) => setTimeout(r, 10));
    expect(calls1).toBe(1);
    expect(new TextDecoder().decode(buf1.subarray(0, bytesRead1))).toBe(
      'let a:any; a.b = 10',
    );
    // Stdin message must remain completely untouched
    expect(readAllStdinFrames(fs, 1)).toEqual([
      { id: 10, kind: 'lint', data: { tag: 'keep-me' } },
    ]);

    // Case 2: stdin is empty when reading a regular file; a subsequent stdin
    // write must NOT re-invoke the file read callback or overwrite its buffer
    const fd2 = fs.openSync('/index.ts', 'r');
    const buf2 = new Uint8Array(64);
    let calls2 = 0;
    const bytesRead2 = await new Promise<number>((resolve, reject) => {
      fs.read(
        fd2,
        buf2,
        0,
        buf2.length,
        null,
        (err: Error | null, n?: number) => {
          calls2++;
          if (err) reject(err);
          else resolve(n ?? 0);
        },
      );
    });
    expect(calls2).toBe(1);
    const snapshot = buf2.slice();

    await runtime.handleRequest({
      data: { id: 11, kind: 'lint', data: { tag: 'after-file-read' } },
    } as MessageEvent);
    await new Promise((r) => setTimeout(r, 10));

    expect(calls2).toBe(1);
    expect(buf2).toEqual(snapshot);
    expect(new TextDecoder().decode(buf2.subarray(0, bytesRead2))).toBe(
      'let a:any; a.b = 10',
    );
    expect(readAllStdinFrames(fs, 1)).toEqual([
      { id: 11, kind: 'lint', data: { tag: 'after-file-read' } },
    ]);
  });

  test('clears resumeStdin before invocation so subsequent messages do not re-trigger stale reads', async () => {
    const { fs, runtime } = setupRuntime();
    await runtime.handleRequest({
      data: { kind: 'init', data: { wasmURL: 'mock.wasm' } },
    } as MessageEvent);

    // Block on empty stdin
    const buf1 = new Uint8Array(256);
    let cb1Calls = 0;
    let cb1Bytes = 0;
    fs.read(0, buf1, 0, buf1.length, null, (err: Error | null, n?: number) => {
      expect(err).toBeNull();
      cb1Calls++;
      cb1Bytes = n ?? 0;
    });
    expect(cb1Calls).toBe(0);

    // First message wakes the waiter once
    await runtime.handleRequest({
      data: { id: 1, kind: 'handshake', data: {} },
    } as MessageEvent);
    expect(cb1Calls).toBe(1);
    const firstSnapshot = buf1.slice();
    expect(decodeFrame(buf1.subarray(0, cb1Bytes))).toEqual({
      id: 1,
      kind: 'handshake',
      data: {},
    });

    // Second message arrives before Go issues another fs.read:
    // cb1 MUST NOT fire again and buf1 MUST NOT be overwritten
    await runtime.handleRequest({
      data: { id: 2, kind: 'lint', data: { ok: true } },
    } as MessageEvent);
    expect(cb1Calls).toBe(1);
    expect(buf1).toEqual(firstSnapshot);

    // Go issues its next fs.read and receives message #2 cleanly
    const buf2 = new Uint8Array(256);
    let cb2Bytes = 0;
    fs.read(0, buf2, 0, buf2.length, null, (err: Error | null, n?: number) => {
      expect(err).toBeNull();
      cb2Bytes = n ?? 0;
    });
    expect(decodeFrame(buf2.subarray(0, cb2Bytes))).toEqual({
      id: 2,
      kind: 'lint',
      data: { ok: true },
    });

    // Synchronous re-registration inside the resumed callback must stay armed
    const buf3 = new Uint8Array(256);
    const buf4 = new Uint8Array(256);
    let cb4Bytes = 0;
    fs.read(0, buf3, 0, buf3.length, null, () => {
      fs.read(
        0,
        buf4,
        0,
        buf4.length,
        null,
        (err: Error | null, n?: number) => {
          expect(err).toBeNull();
          cb4Bytes = n ?? 0;
        },
      );
    });

    await runtime.handleRequest({
      data: { id: 3, kind: 'lint', data: { step: 3 } },
    } as MessageEvent);
    expect(cb4Bytes).toBe(0);

    await runtime.handleRequest({
      data: { id: 4, kind: 'lint', data: { step: 4 } },
    } as MessageEvent);
    expect(decodeFrame(buf4.subarray(0, cb4Bytes))).toEqual({
      id: 4,
      kind: 'lint',
      data: { step: 4 },
    });
  });

  test('fs.writeSync(1, buffer) copies only the written slice instead of posting WebAssembly.Memory.buffer', async () => {
    const { posted, fs, runtime } = setupRuntime();
    await runtime.handleRequest({
      data: { kind: 'init', data: { wasmURL: 'mock.wasm' } },
    } as MessageEvent);
    posted.length = 0;

    // Simulate a 1 MiB WebAssembly linear memory with a 16-byte slice at offset 4096
    const wasmMemory = new ArrayBuffer(1024 * 1024);
    const slice = new Uint8Array(wasmMemory, 4096, 16);
    for (let i = 0; i < slice.length; i++) {
      slice[i] = 0xa0 + i;
    }

    const written = fs.writeSync(1, slice);
    expect(written).toBe(16);

    // Mutate the original WASM memory immediately after writeSync returns
    slice.fill(0xff);

    expect(posted).toHaveLength(1);
    const postedBuf = posted[0].message;
    expect(postedBuf.byteLength).toBe(16);
    expect(postedBuf.byteOffset).toBe(0);
    expect(postedBuf.buffer).not.toBe(wasmMemory);
    expect(postedBuf.buffer.byteLength).toBe(16);
    expect(posted[0].transfer).toEqual([postedBuf.buffer]);
    expect(Array.from(postedBuf)).toEqual(
      Array.from({ length: 16 }, (_, i) => 0xa0 + i),
    );
  });
});

describe('BrowserRslintService', () => {
  const originalWorker = globalThis.Worker;
  const originalRevokeObjectURL = URL.revokeObjectURL;
  const originalTextDecoder = globalThis.TextDecoder;

  afterEach(() => {
    globalThis.Worker = originalWorker;
    URL.revokeObjectURL = originalRevokeObjectURL;
    globalThis.TextDecoder = originalTextDecoder;
  });

  function installMockWorker(opts?: { throwOnConstruct?: Error }) {
    const instances: MockWorker[] = [];
    class MockWorker {
      onmessage: ((event: MessageEvent) => void) | null = null;
      onerror: ((event: ErrorEvent) => void) | null = null;
      readonly posted: unknown[] = [];
      terminated = false;

      constructor(
        public readonly url: string,
        public readonly options?: WorkerOptions,
      ) {
        if (opts?.throwOnConstruct) {
          throw opts.throwOnConstruct;
        }
        instances.push(this);
      }

      postMessage(msg: unknown): void {
        this.posted.push(msg);
      }

      terminate(): void {
        this.terminated = true;
      }

      emitChunk(chunk: Uint8Array): void {
        this.onmessage?.({ data: chunk } as MessageEvent);
      }

      emitError(message: string): void {
        this.onerror?.({ message } as ErrorEvent);
      }
    }
    globalThis.Worker = MockWorker as unknown as typeof Worker;
    return instances;
  }

  test('decodes 1-byte split headers, multi-frame packets, and offset views using a single shared TextDecoder', async () => {
    const workers = installMockWorker();
    let decoderConstructions = 0;
    const RealTextDecoder = originalTextDecoder;
    globalThis.TextDecoder = class CountingTextDecoder extends RealTextDecoder {
      constructor(...args: ConstructorParameters<typeof TextDecoder>) {
        super(...args);
        decoderConstructions++;
      }
    } as typeof TextDecoder;

    const service = new BrowserRslintService({
      workerUrl: 'blob:test-worker',
      wasmUrl: 'mock.wasm',
    });
    expect(decoderConstructions).toBe(1);
    const worker = workers[0];

    // 1. Feed a UTF-8 frame 1 byte at a time (splits 4-byte header + multi-byte UTF-8)
    const p1 = service.sendMessage('lint', { file: 'a.ts' });
    const frame1 = encodeMessage({
      id: 1,
      kind: 'response',
      data: { greeting: '你好 🚀' },
    });
    for (let i = 0; i < frame1.byteLength; i++) {
      worker.emitChunk(frame1.subarray(i, i + 1));
    }
    expect(await p1).toEqual({ greeting: '你好 🚀' });

    // 2. Feed 50 concatenated frames in a single chunk backed by a larger padded buffer
    const promises: Array<Promise<unknown>> = [];
    const frames: Uint8Array[] = [];
    let totalBytes = 0;
    for (let i = 0; i < 50; i++) {
      const id = i + 2;
      promises.push(service.sendMessage('lint', { index: i }));
      const encoded = encodeMessage({
        id,
        kind: 'response',
        data: { index: i, label: `item-${i}` },
      });
      frames.push(encoded);
      totalBytes += encoded.byteLength;
    }
    const padded = new Uint8Array(13 + totalBytes + 7);
    let offset = 13;
    for (const f of frames) {
      padded.set(f, offset);
      offset += f.byteLength;
    }
    worker.emitChunk(padded.subarray(13, 13 + totalBytes));

    const results = await Promise.all(promises);
    for (let i = 0; i < 50; i++) {
      expect(results[i]).toEqual({ index: i, label: `item-${i}` });
    }

    // Must not allocate a new TextDecoder per frame
    expect(decoderConstructions).toBe(1);

    service.terminate();
  });

  test('revokes owned blob workerUrl cleanly on first message, terminate, error, or constructor failure', async () => {
    const revoked: string[] = [];
    URL.revokeObjectURL = (url: string) => {
      revoked.push(url);
    };

    // 1. Revoked once on first message (after async worker script fetch finishes)
    const workers = installMockWorker();
    const svc1 = new BrowserRslintService({
      workerUrl: 'blob:owned-1',
      wasmUrl: 'mock.wasm',
      revokeWorkerUrl: true,
    });
    expect(revoked).toEqual([]);
    workers[0].emitChunk(
      encodeMessage({ kind: 'response', data: { status: 'ok' } }),
    );
    expect(revoked).toEqual(['blob:owned-1']);
    svc1.terminate();
    expect(revoked).toEqual(['blob:owned-1']);

    // 2. Revoked once on terminate() if terminated before first message
    revoked.length = 0;
    const svc2 = new BrowserRslintService({
      workerUrl: 'blob:owned-2',
      wasmUrl: 'mock.wasm',
      revokeWorkerUrl: true,
    });
    expect(revoked).toEqual([]);
    svc2.terminate();
    expect(revoked).toEqual(['blob:owned-2']);
    svc2.terminate();
    expect(revoked).toEqual(['blob:owned-2']);

    // 3. Revoked once on worker.onerror
    revoked.length = 0;
    const svc3 = new BrowserRslintService({
      workerUrl: 'blob:owned-3',
      wasmUrl: 'mock.wasm',
      revokeWorkerUrl: true,
    });
    const pending = svc3.sendMessage('lint', {});
    workers[2].emitError('script failed');
    await expect(pending).rejects.toThrow('Worker error: script failed');
    expect(revoked).toEqual(['blob:owned-3']);
    svc3.terminate();
    expect(revoked).toEqual(['blob:owned-3']);

    // 4. Revoked once when new Worker() throws synchronously
    revoked.length = 0;
    installMockWorker({ throwOnConstruct: new Error('blocked') });
    expect(
      () =>
        new BrowserRslintService({
          workerUrl: 'blob:owned-4',
          wasmUrl: 'mock.wasm',
          revokeWorkerUrl: true,
        }),
    ).toThrow('blocked');
    expect(revoked).toEqual(['blob:owned-4']);

    // 5. Caller-managed worker URLs are never revoked
    revoked.length = 0;
    const nonOwnedWorkers = installMockWorker();
    const svc5 = new BrowserRslintService({
      workerUrl: '/static/rslint-worker.js',
      wasmUrl: 'mock.wasm',
    });
    nonOwnedWorkers[0].emitChunk(
      encodeMessage({ kind: 'response', data: { status: 'ok' } }),
    );
    svc5.terminate();
    expect(revoked).toEqual([]);
  });
});
