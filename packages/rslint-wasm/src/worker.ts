// @ts-nocheck
import '../wasm_exec';
import * as memfs from 'memfs';
/// <reference lib="webworker" />

/**
 * Web Worker implementation for rslint in browser environment
 * This worker handles communication with the rslint binary or WASM implementation
 */

export interface IpcMessage {
  id?: number;
  kind: string;
  data: any;
}

export interface WorkerRuntimeDeps {
  postMessage: (message: any, transfer?: Transferable[]) => void;
  fs: any;
  process: any;
  initializeWasm?: (wasmURL: string) => Promise<void>;
}

const encoder = new TextEncoder();

/**
 * Decompress gzip data using DecompressionStream API
 */
async function decompressGzip(
  compressedData: ArrayBuffer,
): Promise<ArrayBuffer> {
  const stream = new DecompressionStream('gzip');
  const writer = stream.writable.getWriter();
  writer.write(compressedData);
  writer.close();

  const reader = stream.readable.getReader();
  const chunks: Uint8Array[] = [];
  let totalLength = 0;

  while (true) {
    const { done, value } = await reader.read();
    if (done) break;
    chunks.push(value);
    totalLength += value.length;
  }

  const result = new Uint8Array(totalLength);
  let offset = 0;
  for (const chunk of chunks) {
    result.set(chunk, offset);
    offset += chunk.length;
  }

  return result.buffer;
}

/**
 * Initialize the rslint process (could be WASM or other browser-compatible implementation)
 */
async function initializeRslint(wasmURL: string): Promise<void> {
  try {
    console.log('Initializing rslint with WASM URL:', wasmURL);
    const go = new Go();
    go.argv = ['rslint', '--api'];
    console.log('go', go.importObject);

    let wasmSource: BufferSource | WebAssembly.Module;

    // Check if the URL is a gzip file
    if (wasmURL.endsWith('.gz')) {
      const response = await fetch(wasmURL);
      const compressedData = await response.arrayBuffer();
      wasmSource = await decompressGzip(compressedData);
      const result = await WebAssembly.instantiate(wasmSource, go.importObject);
      go.run(result.instance);
    } else {
      const result = await WebAssembly.instantiateStreaming(
        fetch(wasmURL),
        go.importObject,
      );
      go.run(result.instance);
    }

    console.log('Rslint worker initialized');
  } catch (error) {
    console.error('Failed to initialize rslint:', error);
    throw error;
  }
}

export function encodeMessage(message: any): Uint8Array {
  // Serialize to JSON
  const json = JSON.stringify(message);

  // Encode JSON string as UTF-8
  const jsonBytes = encoder.encode(json);

  // Allocate 4 bytes for length + payload
  const buffer = new Uint8Array(4 + jsonBytes.length);
  const len = jsonBytes.length;

  // Write length as little endian
  buffer[0] = len & 0xff;
  buffer[1] = (len >>> 8) & 0xff;
  buffer[2] = (len >>> 16) & 0xff;
  buffer[3] = (len >>> 24) & 0xff;

  // Copy payload after the 4-byte header
  buffer.set(jsonBytes, 4);

  return buffer;
}

export function createWorkerRuntime(deps: WorkerRuntimeDeps): {
  handleRequest: (event: MessageEvent) => Promise<void>;
  handleError: (error: ErrorEvent) => void;
  getInnerFs: () => any;
} {
  const { postMessage, fs, process } = deps;
  const initWasm = deps.initializeWasm ?? initializeRslint;

  let stdin: Uint8Array[] = [];
  let resumeStdin: (() => void) | undefined;
  let stdinPos = 0;
  let stderr = '';
  const decoder = new TextDecoder();
  let servicePromise: Promise<void> | undefined;
  let innerFs: any;

  async function ensureServiceIsRunning(): Promise<void> {
    if (!servicePromise) {
      throw new Error('service is not running');
    }
    return await servicePromise;
  }

  function enqueueStdin(message: IpcMessage): void {
    const buffer = encodeMessage(message);
    stdin.push(buffer);
    // Clear resumeStdin before invoking so a subsequent queued message cannot
    // re-trigger a completed read callback, while still allowing the resumed
    // read (or its Go callback) to register a new waiter synchronously.
    const resume = resumeStdin;
    if (resume) {
      resumeStdin = undefined;
      resume();
    }
  }

  async function handleInit(id: number | undefined, data: any): Promise<void> {
    const tsconfig = {
      compilerOptions: {
        strictNullChecks: true,
      },
      include: ['**/*.ts'],
    };
    // Config is delivered per-request over IPC (data.config → Go HandleLint),
    // never read from the VFS, so the default volume only seeds the source
    // file and its tsconfig.
    innerFs = memfs.Volume.fromJSON({
      '/tsconfig.json': JSON.stringify(tsconfig),
      '/index.ts': 'let a:any; a.b = 10',
    });
    // Store inner_fs globally so callers inspecting the worker global can access it
    (globalThis as any).__rslint_inner_fs = innerFs;

    stdin = [];
    resumeStdin = undefined;
    stdinPos = 0;
    stderr = '';

    process.cwd = () => {
      return '/';
    };

    fs.writeSync = (fd: number, buffer: Uint8Array) => {
      if (fd === 1) {
        // Go's wasm_exec passes a view over the entire WebAssembly.Memory.buffer.
        // Copy only the written byte slice so postMessage never clones or transfers
        // the whole WASM linear memory.
        const copy = buffer.slice();
        postMessage(copy, [copy.buffer]);
      } else if (fd === 2) {
        stderr += decoder.decode(buffer, { stream: true });
        const parts = stderr.split('\n');
        if (parts.length > 1) console.log(parts.slice(0, -1).join('\n'));
        stderr = parts[parts.length - 1];
      } else {
        throw new Error('Bad write');
      }
      return buffer.length;
    };
    fs.stat = (path: any, callback: any) => {
      innerFs.stat(path, (err: any, stat: any) => {
        callback(err, stat);
      });
    };
    fs.readFile = (path: any, callback: any) => {
      innerFs.readFile(path, (err: any, content: any) => {
        callback(err, content);
      });
    };
    fs.readFileSync = (path: any, options: any) => {
      return innerFs.readFileSync(path, options);
    };
    fs.open = (path: any, flags: any, mode: any, callback: any) => {
      innerFs.open(path, flags, mode, (err: any, fd: any) => {
        callback(err, fd);
      });
    };
    fs.openSync = (path: any, flags: any, mode: any) => {
      return innerFs.openSync(path, flags, mode);
    };
    fs.fstat = (fd: any, callback: any) => {
      innerFs.fstat(fd, callback);
    };
    fs.close = (fd: any, callback: any) => {
      innerFs.close(fd, (err: any, res: any) => {
        callback(err, res);
      });
    };

    fs.read = (
      fd: number,
      buffer: Uint8Array,
      offset: number,
      length: number,
      position: number | null,
      callback: (err: Error | null, count?: number) => void,
    ) => {
      if (fd !== 0 || position !== null) {
        innerFs.read(
          fd,
          buffer,
          offset,
          length,
          position as any,
          (err: Error | null, bytesRead?: number) => {
            callback(err, bytesRead);
          },
        );
        return;
      }

      if (stdin.length === 0) {
        resumeStdin = () =>
          fs.read(fd, buffer, offset, length, position, callback);
        return;
      }

      const first = stdin[0];
      const count = Math.max(0, Math.min(length, first.length - stdinPos));
      buffer.set(first.subarray(stdinPos, stdinPos + count), offset);
      stdinPos += count;
      if (stdinPos === first.length) {
        stdin.shift();
        stdinPos = 0;
      }
      callback(null, count);
    };

    await initWasm(data.wasmURL);
    const ready = encodeMessage({
      id,
      kind: 'response',
      data: {
        status: 'ok',
      },
    });
    postMessage(ready, [ready.buffer]);
  }

  /**
   * Handle messages from the main thread
   */
  async function handleRequest(event: MessageEvent): Promise<void> {
    const { id, kind, data } = event.data as IpcMessage;

    try {
      // handle worker setup
      if (kind === 'init') {
        servicePromise = handleInit(id, data);
        await servicePromise;
        return;
      }

      await ensureServiceIsRunning();

      // Write any fileContents to the virtual filesystem before processing
      if (data && data.fileContents && typeof data.fileContents === 'object') {
        if (innerFs) {
          for (const [path, content] of Object.entries(data.fileContents)) {
            if (typeof content === 'string') {
              try {
                innerFs.writeFileSync(path, content);
              } catch (e) {
                console.warn(`Failed to write ${path} to VFS:`, e);
              }
            }
          }
        }
      }

      enqueueStdin({ id, kind, data });
    } catch (error) {
      // Send error back to main thread
      const errBuf = encodeMessage({
        id,
        kind: 'error',
        data: {
          message: error instanceof Error ? error.message : String(error),
        },
      });
      postMessage(errBuf, [errBuf.buffer]);
    }
  }

  /**
   * Handle worker errors
   */
  function handleError(error: ErrorEvent): void {
    console.error('Worker error:', error);
  }

  return {
    handleRequest,
    handleError,
    getInnerFs: () => innerFs,
  };
}

// Set up event listeners when running inside a Web Worker
if (
  typeof self !== 'undefined' &&
  typeof self.addEventListener === 'function'
) {
  const runtime = createWorkerRuntime({
    postMessage: (message, transfer) =>
      transfer
        ? self.postMessage(message, transfer)
        : self.postMessage(message),
    fs: globalThis.fs,
    process: globalThis.process,
  });
  self.addEventListener('message', runtime.handleRequest);
  self.addEventListener('error', runtime.handleError);
}
