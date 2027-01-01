import { afterEach, describe, expect, test } from 'rstack/test';
import { BrowserRslintService } from '../src/browser.js';
import {
  createWorkerRuntime,
  encodeMessage,
  instantiateWasmModule,
} from '../src/worker.js';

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

  test('encodeMessage single-buffer encodeInto handles ASCII, multi-byte UTF-8, and surrogate boundaries', () => {
    // Pure ASCII takes the exact-sized single-buffer fast path with zero slack.
    const asciiMsg = {
      id: 1,
      kind: 'lint',
      data: { file: '/index.ts', text: 'const x = 42;' },
    };
    const asciiEncoded = encodeMessage(asciiMsg);
    expect(asciiEncoded.byteLength).toBe(asciiEncoded.buffer.byteLength);
    expect(decodeFrame(asciiEncoded)).toEqual(asciiMsg);

    // Multi-byte UTF-8 cases including 2-byte, 3-byte, 4-byte emoji, and
    // surrogate pairs landing right at the initial capacity boundary.
    const encoder = new TextEncoder();
    const cases: unknown[] = [
      { id: 2, kind: 'lint', data: { text: '' } },
      { id: 3, kind: 'lint', data: { text: 'café naïve résumé' } },
      { id: 4, kind: 'lint', data: { text: '你好世界 🚀✨' } },
      { text: 'a🚀' },
      { text: 'ab🚀' },
      { text: '🚀' + 'x'.repeat(256) },
      { text: 'x'.repeat(256) + '🚀' },
      { text: '中'.repeat(1024) + '🎉'.repeat(128) },
    ];
    for (const msg of cases) {
      const encoded = encodeMessage(msg);
      const expectedPayload = encoder.encode(JSON.stringify(msg));
      expect(encoded.byteLength).toBe(4 + expectedPayload.byteLength);
      const len =
        (encoded[0] |
          (encoded[1] << 8) |
          (encoded[2] << 16) |
          (encoded[3] << 24)) >>>
        0;
      expect(len).toBe(expectedPayload.byteLength);
      expect(encoded.subarray(4)).toEqual(expectedPayload);
      expect(decodeFrame(encoded)).toEqual(msg);
    }
  });

  test('stdin head-index queue preserves FIFO order across compaction and partial reads', async () => {
    const { fs, runtime } = setupRuntime();
    await runtime.handleRequest(
      new MessageEvent('message', {
        data: { kind: 'init', data: { wasmURL: 'mock.wasm' } },
      }),
    );

    // Queue 160 messages to cross the 64-entry compaction threshold mid-drain.
    const total = 160;
    for (let i = 0; i < total; i++) {
      await runtime.handleRequest(
        new MessageEvent('message', {
          data: { id: i + 1, kind: 'lint', data: { seq: i } },
        }),
      );
    }

    // Drain first 100 frames (triggers compaction while backlog remains),
    // enqueue 20 more, then drain all remaining frames including 1-byte reads.
    const firstBatch = readAllStdinFrames(fs, 100);
    expect(firstBatch).toHaveLength(100);
    for (let i = 0; i < 100; i++) {
      expect(firstBatch[i]).toEqual({
        id: i + 1,
        kind: 'lint',
        data: { seq: i },
      });
    }

    for (let i = total; i < total + 20; i++) {
      await runtime.handleRequest(
        new MessageEvent('message', {
          data: { id: i + 1, kind: 'lint', data: { seq: i } },
        }),
      );
    }

    // Read one frame byte-by-byte to verify stdinPos tracking with head index.
    const header = new Uint8Array(4);
    for (let b = 0; b < 4; b++) {
      let nRead = 0;
      fs.read(0, header, b, 1, null, (err: Error | null, n?: number) => {
        expect(err).toBeNull();
        nRead = n ?? 0;
      });
      expect(nRead).toBe(1);
    }
    const nextLen =
      (header[0] | (header[1] << 8) | (header[2] << 16) | (header[3] << 24)) >>>
      0;
    const nextPayload = new Uint8Array(nextLen);
    for (let b = 0; b < nextLen; b++) {
      let nRead = 0;
      fs.read(0, nextPayload, b, 1, null, (err: Error | null, n?: number) => {
        expect(err).toBeNull();
        nRead = n ?? 0;
      });
      expect(nRead).toBe(1);
    }
    expect(JSON.parse(new TextDecoder().decode(nextPayload))).toEqual({
      id: 101,
      kind: 'lint',
      data: { seq: 100 },
    });

    const rest = readAllStdinFrames(fs, total + 20 - 101);
    expect(rest).toHaveLength(79);
    for (let i = 0; i < rest.length; i++) {
      expect(rest[i]).toEqual({
        id: 102 + i,
        kind: 'lint',
        data: { seq: 101 + i },
      });
    }

    // After full drain, a new blocking read arms resumeStdin and wakes cleanly.
    const wakeBuf = new Uint8Array(256);
    let wakeBytes = 0;
    fs.read(
      0,
      wakeBuf,
      0,
      wakeBuf.length,
      null,
      (err: Error | null, n?: number) => {
        expect(err).toBeNull();
        wakeBytes = n ?? 0;
      },
    );
    expect(wakeBytes).toBe(0);
    await runtime.handleRequest(
      new MessageEvent('message', {
        data: { id: 999, kind: 'lint', data: { afterDrain: true } },
      }),
    );
    expect(decodeFrame(wakeBuf.subarray(0, wakeBytes))).toEqual({
      id: 999,
      kind: 'lint',
      data: { afterDrain: true },
    });
  });

  test('skips redundant memfs writes for unchanged content and invalidates on change, removal, and reset', async () => {
    const { runtime } = setupRuntime();
    await runtime.handleRequest(
      new MessageEvent('message', {
        data: { kind: 'init', data: { wasmURL: 'mock.wasm' } },
      }),
    );

    const innerFs = runtime.getInnerFs();
    const writes: string[] = [];
    const origWriteFileSync = innerFs.writeFileSync.bind(innerFs);
    innerFs.writeFileSync = (filePath: string, content: string) => {
      writes.push(filePath);
      origWriteFileSync(filePath, content);
    };

    // Initial seeded files are already tracked, so matching content skips write.
    await runtime.handleRequest(
      new MessageEvent('message', {
        data: {
          id: 1,
          kind: 'lint',
          data: {
            fileContents: {
              '/index.ts': 'let a:any; a.b = 10',
              '/extra.ts': 'export const v = 1;',
            },
          },
        },
      }),
    );
    expect(writes).toEqual(['/extra.ts']);

    // Repeating exact same content skips both files.
    await runtime.handleRequest(
      new MessageEvent('message', {
        data: {
          id: 2,
          kind: 'lint',
          data: {
            fileContents: {
              '/index.ts': 'let a:any; a.b = 10',
              '/extra.ts': 'export const v = 1;',
            },
          },
        },
      }),
    );
    expect(writes).toEqual(['/extra.ts']);

    // Updating only one file writes only the changed path.
    await runtime.handleRequest(
      new MessageEvent('message', {
        data: {
          id: 3,
          kind: 'lint',
          data: {
            fileContents: {
              '/index.ts': 'let a:any; a.b = 20',
              '/extra.ts': 'export const v = 1;',
            },
          },
        },
      }),
    );
    expect(writes).toEqual(['/extra.ts', '/index.ts']);
    expect(innerFs.readFileSync('/index.ts', 'utf8')).toBe(
      'let a:any; a.b = 20',
    );

    // Path alias writes (double slash, relative './', bare relative, and '..')
    // resolve against '/' so reverting via the canonical absolute path is never
    // skipped as a stale cache hit.
    await runtime.handleRequest(
      new MessageEvent('message', {
        data: {
          id: 4,
          kind: 'lint',
          data: { fileContents: { '//extra.ts': 'export const v = 2;' } },
        },
      }),
    );
    await runtime.handleRequest(
      new MessageEvent('message', {
        data: {
          id: 5,
          kind: 'lint',
          data: { fileContents: { '/extra.ts': 'export const v = 1;' } },
        },
      }),
    );
    expect(writes).toEqual([
      '/extra.ts',
      '/index.ts',
      '/extra.ts',
      '/extra.ts',
    ]);
    expect(innerFs.readFileSync('/extra.ts', 'utf8')).toBe(
      'export const v = 1;',
    );

    // Relative paths (including nested dirs) resolve via normalized VFS keys
    // without depending on process.cwd() being '/'.
    await runtime.handleRequest(
      new MessageEvent('message', {
        data: {
          id: 51,
          kind: 'lint',
          data: { fileContents: { '/dep.ts': 'v1' } },
        },
      }),
    );
    await runtime.handleRequest(
      new MessageEvent('message', {
        data: {
          id: 52,
          kind: 'lint',
          data: { fileContents: { './dep.ts': 'v2' } },
        },
      }),
    );
    expect(innerFs.readFileSync('/dep.ts', 'utf8')).toBe('v2');
    await runtime.handleRequest(
      new MessageEvent('message', {
        data: {
          id: 53,
          kind: 'lint',
          data: { fileContents: { '/dep.ts': 'v1' } },
        },
      }),
    );
    expect(innerFs.readFileSync('/dep.ts', 'utf8')).toBe('v1');

    // Bare relative path (no './' prefix), nested relative path, and parent
    // traversal resolve against '/'.
    await runtime.handleRequest(
      new MessageEvent('message', {
        data: {
          id: 54,
          kind: 'lint',
          data: {
            fileContents: {
              'dep.ts': 'v3',
              'nested/sub/app.ts': 'export const nested = 1;',
            },
          },
        },
      }),
    );
    expect(innerFs.readFileSync('/dep.ts', 'utf8')).toBe('v3');
    expect(innerFs.readFileSync('/nested/sub/app.ts', 'utf8')).toBe(
      'export const nested = 1;',
    );
    const writesBeforeDedup = writes.length;
    await runtime.handleRequest(
      new MessageEvent('message', {
        data: {
          id: 55,
          kind: 'lint',
          data: { fileContents: { '/a/../dep.ts': 'v3' } },
        },
      }),
    );
    expect(writes).toHaveLength(writesBeforeDedup);
    await runtime.handleRequest(
      new MessageEvent('message', {
        data: {
          id: 56,
          kind: 'lint',
          data: { fileContents: { '/dep.ts': 'v1' } },
        },
      }),
    );
    expect(innerFs.readFileSync('/dep.ts', 'utf8')).toBe('v1');

    // External unlink invalidates cache so identical content is restored.
    const writesBeforeUnlink = writes.length;
    innerFs.unlinkSync('/extra.ts');
    expect(innerFs.existsSync('/extra.ts')).toBe(false);
    await runtime.handleRequest(
      new MessageEvent('message', {
        data: {
          id: 6,
          kind: 'lint',
          data: { fileContents: { '/extra.ts': 'export const v = 1;' } },
        },
      }),
    );
    expect(innerFs.existsSync('/extra.ts')).toBe(true);
    expect(innerFs.readFileSync('/extra.ts', 'utf8')).toBe(
      'export const v = 1;',
    );
    expect(writes).toHaveLength(writesBeforeUnlink + 1);

    // Volume reset invalidates cache so identical content is rewritten.
    innerFs.reset();
    await runtime.handleRequest(
      new MessageEvent('message', {
        data: {
          id: 7,
          kind: 'lint',
          data: { fileContents: { '/extra.ts': 'export const v = 1;' } },
        },
      }),
    );
    expect(innerFs.readFileSync('/extra.ts', 'utf8')).toBe(
      'export const v = 1;',
    );
    expect(writes).toHaveLength(writesBeforeUnlink + 2);

    // Re-init creates a fresh volume and resets the cache cleanly.
    await runtime.handleRequest(
      new MessageEvent('message', {
        data: { kind: 'init', data: { wasmURL: 'mock.wasm' } },
      }),
    );
    const freshFs = runtime.getInnerFs();
    expect(freshFs).not.toBe(innerFs);
    expect(freshFs.existsSync('/extra.ts')).toBe(false);
    await runtime.handleRequest(
      new MessageEvent('message', {
        data: {
          id: 8,
          kind: 'lint',
          data: { fileContents: { '/extra.ts': 'export const v = 1;' } },
        },
      }),
    );
    expect(freshFs.readFileSync('/extra.ts', 'utf8')).toBe(
      'export const v = 1;',
    );
  });

  test('implements fs.readdir, fs.lstat, fs.readlink and creates parent dirs for nested fileContents paths', async () => {
    const { fs, runtime } = setupRuntime();
    await runtime.handleRequest(
      new MessageEvent('message', {
        data: { kind: 'init', data: { wasmURL: 'mock.wasm' } },
      }),
    );

    // Nested paths in fileContents create parent directories automatically.
    await runtime.handleRequest(
      new MessageEvent('message', {
        data: {
          id: 1,
          kind: 'lint',
          data: {
            fileContents: {
              '/src/nested/deep/app.ts': 'export const ok = true;',
              '/src/nested/util.ts': 'export const n = 1;',
            },
          },
        },
      }),
    );

    const innerFs = runtime.getInnerFs();
    expect(innerFs.readFileSync('/src/nested/deep/app.ts', 'utf8')).toBe(
      'export const ok = true;',
    );

    // fs.readdir lists directory entries cleanly without ENOSYS.
    const nestedEntries = await new Promise<string[]>((resolve, reject) => {
      fs.readdir('/src/nested', (err: Error | null, files: string[]) => {
        if (err) reject(err);
        else resolve(files);
      });
    });
    expect(nestedEntries.sort()).toEqual(['deep', 'util.ts']);

    // fs.lstat reports directory vs file stats and symlink stats without following.
    innerFs.symlinkSync('/src/nested/util.ts', '/src/nested/util-link.ts');
    const dirStat = await new Promise<any>((resolve, reject) => {
      fs.lstat('/src/nested/deep', (err: Error | null, st: any) => {
        if (err) reject(err);
        else resolve(st);
      });
    });
    expect(dirStat.isDirectory()).toBe(true);

    const linkStat = await new Promise<any>((resolve, reject) => {
      fs.lstat('/src/nested/util-link.ts', (err: Error | null, st: any) => {
        if (err) reject(err);
        else resolve(st);
      });
    });
    expect(linkStat.isSymbolicLink()).toBe(true);

    // fs.readlink resolves the symlink target cleanly.
    const target = await new Promise<string>((resolve, reject) => {
      fs.readlink(
        '/src/nested/util-link.ts',
        (err: Error | null, dst: string) => {
          if (err) reject(err);
          else resolve(dst);
        },
      );
    });
    expect(target).toBe('/src/nested/util.ts');
  });
});

describe('instantiateWasmModule', () => {
  // Minimal valid empty WebAssembly module (magic "\0asm" + version 1).
  const MINIMAL_WASM = new Uint8Array([
    0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00,
  ]);

  const originalFetch = globalThis.fetch;
  const originalInstantiateStreaming = WebAssembly.instantiateStreaming;

  function setMockFetch(
    impl: (input: RequestInfo | URL, init?: RequestInit) => Promise<Response>,
  ): void {
    Object.defineProperty(globalThis, 'fetch', {
      value: impl,
      configurable: true,
      writable: true,
    });
  }

  afterEach(() => {
    Object.defineProperty(globalThis, 'fetch', {
      value: originalFetch,
      configurable: true,
      writable: true,
    });
    Object.defineProperty(WebAssembly, 'instantiateStreaming', {
      value: originalInstantiateStreaming,
      configurable: true,
      writable: true,
    });
  });

  async function gzipBytes(
    bytes: Uint8Array<ArrayBuffer>,
  ): Promise<Uint8Array<ArrayBuffer>> {
    const stream = new CompressionStream('gzip');
    const writer = stream.writable.getWriter();
    const writePromise = Promise.all([writer.write(bytes), writer.close()]);
    const reader = stream.readable.getReader();
    const chunks: Uint8Array[] = [];
    let total = 0;
    while (true) {
      const { done, value } = await reader.read();
      if (done) break;
      chunks.push(value);
      total += value.byteLength;
    }
    await writePromise;
    const out = new Uint8Array(total);
    let off = 0;
    for (const chunk of chunks) {
      out.set(chunk, off);
      off += chunk.byteLength;
    }
    return out;
  }

  test('streams .wasm.gz directly into WebAssembly.instantiateStreaming without buffering arrayBuffer()', async () => {
    const gzBytes = await gzipBytes(MINIMAL_WASM);
    let arrayBufferCalled = false;
    let seenContentType: string | null = null;
    let streamingCalled = false;

    setMockFetch(async () => {
      await Promise.resolve();
      const resp = new Response(gzBytes, {
        status: 200,
        headers: { 'Content-Type': 'application/gzip' },
      });
      resp.arrayBuffer = async () => {
        arrayBufferCalled = true;
        await Promise.resolve();
        throw new Error('arrayBuffer() must not be called on streaming path');
      };
      return resp;
    });

    Object.defineProperty(WebAssembly, 'instantiateStreaming', {
      value: async (
        source: Response | PromiseLike<Response>,
        importObject?: WebAssembly.Imports,
      ) => {
        streamingCalled = true;
        const resolved = await source;
        seenContentType = resolved.headers.get('Content-Type');
        return originalInstantiateStreaming(resolved, importObject);
      },
      configurable: true,
      writable: true,
    });

    const instantiated = await instantiateWasmModule('/rslint.wasm.gz', {});
    expect(streamingCalled).toBe(true);
    expect(arrayBufferCalled).toBe(false);
    expect(seenContentType).toBe('application/wasm');
    expect(instantiated.instance).toBeInstanceOf(WebAssembly.Instance);
  });

  test('falls back to decompressGzip when WebAssembly.instantiateStreaming is unavailable', async () => {
    const gzBytes = await gzipBytes(MINIMAL_WASM);
    setMockFetch(async () => {
      await Promise.resolve();
      return new Response(gzBytes, { status: 200 });
    });

    Object.defineProperty(WebAssembly, 'instantiateStreaming', {
      value: undefined,
      configurable: true,
      writable: true,
    });

    const instantiated = await instantiateWasmModule('/rslint.wasm.gz', {});
    expect(instantiated.instance).toBeInstanceOf(WebAssembly.Instance);
  });

  test('falls back to decompressGzip when response.body is unavailable', async () => {
    const gzBytes = await gzipBytes(MINIMAL_WASM);
    let streamingCalled = false;
    setMockFetch(async () => {
      await Promise.resolve();
      const resp = new Response(gzBytes, { status: 200 });
      Object.defineProperty(resp, 'body', {
        value: null,
        configurable: true,
      });
      return resp;
    });

    Object.defineProperty(WebAssembly, 'instantiateStreaming', {
      value: async (
        source: Response | PromiseLike<Response>,
        importObject?: WebAssembly.Imports,
      ) => {
        streamingCalled = true;
        const resolved = await source;
        return originalInstantiateStreaming(resolved, importObject);
      },
      configurable: true,
      writable: true,
    });

    const instantiated = await instantiateWasmModule('/rslint.wasm.gz', {});
    expect(streamingCalled).toBe(false);
    expect(instantiated.instance).toBeInstanceOf(WebAssembly.Instance);
  });

  test('supports plain .wasm streaming and fallback when instantiateStreaming is unavailable', async () => {
    let streamingCalled = false;
    setMockFetch(async () => {
      await Promise.resolve();
      return new Response(MINIMAL_WASM, {
        status: 200,
        headers: { 'Content-Type': 'application/wasm' },
      });
    });

    Object.defineProperty(WebAssembly, 'instantiateStreaming', {
      value: async (
        source: Response | PromiseLike<Response>,
        importObject?: WebAssembly.Imports,
      ) => {
        streamingCalled = true;
        const resolved = await source;
        return originalInstantiateStreaming(resolved, importObject);
      },
      configurable: true,
      writable: true,
    });

    const streamed = await instantiateWasmModule('/rslint.wasm', {});
    expect(streamingCalled).toBe(true);
    expect(streamed.instance).toBeInstanceOf(WebAssembly.Instance);

    Object.defineProperty(WebAssembly, 'instantiateStreaming', {
      value: undefined,
      configurable: true,
      writable: true,
    });

    const buffered = await instantiateWasmModule('/rslint.wasm', {});
    expect(buffered.instance).toBeInstanceOf(WebAssembly.Instance);
  });

  test('throws on non-ok HTTP status', async () => {
    setMockFetch(async () => {
      await Promise.resolve();
      return new Response('Not Found', {
        status: 404,
        statusText: 'Not Found',
      });
    });

    await expect(instantiateWasmModule('/missing.wasm.gz', {})).rejects.toThrow(
      '404',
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
