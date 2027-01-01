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
const EMPTY_CHUNK = new Uint8Array(0);

function normalizeVfsPath(filePath: string): string {
  if (
    filePath.startsWith('/') &&
    !filePath.includes('//') &&
    !filePath.includes('/.')
  ) {
    return filePath;
  }
  const trailingSlash = filePath.length > 1 && filePath.endsWith('/');
  const parts = filePath.split('/');
  const resolved: string[] = [];
  for (const part of parts) {
    if (!part || part === '.') continue;
    if (part === '..') {
      resolved.pop();
    } else {
      resolved.push(part);
    }
  }
  const normalized = '/' + resolved.join('/');
  return trailingSlash && normalized.length > 1 ? normalized + '/' : normalized;
}

function dirnameVfsPath(normalizedPath: string): string {
  const trimmed =
    normalizedPath.length > 1 && normalizedPath.endsWith('/')
      ? normalizedPath.slice(0, -1)
      : normalizedPath;
  const idx = trimmed.lastIndexOf('/');
  return idx <= 0 ? '/' : trimmed.slice(0, idx);
}

/**
 * Decompress gzip data using DecompressionStream API
 */
async function decompressGzip(
  compressedData: ArrayBuffer,
): Promise<ArrayBuffer> {
  const stream = new DecompressionStream('gzip');
  const writer = stream.writable.getWriter();
  const writePromise = Promise.all([
    writer.write(new Uint8Array(compressedData)),
    writer.close(),
  ]);
  // Prevent unhandled rejection if the reader fails first on corrupt gzip data.
  writePromise.catch(() => undefined);

  const reader = stream.readable.getReader();
  const chunks: Uint8Array[] = [];
  let totalLength = 0;

  while (true) {
    const { done, value } = await reader.read();
    if (done) break;
    chunks.push(value);
    totalLength += value.length;
  }

  await writePromise;

  const result = new Uint8Array(totalLength);
  let offset = 0;
  for (const chunk of chunks) {
    result.set(chunk, offset);
    offset += chunk.length;
  }

  return result.buffer;
}

/**
 * Fetch and instantiate a WebAssembly module, streaming `.wasm.gz` through
 * `DecompressionStream('gzip')` directly into `WebAssembly.instantiateStreaming`
 * when supported so startup avoids buffering multiple full copies in RAM.
 */
export async function instantiateWasmModule(
  wasmURL: string,
  importObject: WebAssembly.Imports,
): Promise<WebAssembly.WebAssemblyInstantiatedSource> {
  const response = await fetch(wasmURL);
  if (response.ok === false) {
    throw new Error(
      `Failed to fetch WASM from ${wasmURL}: ${response.status} ${response.statusText}`,
    );
  }

  if (wasmURL.endsWith('.gz')) {
    if (
      typeof WebAssembly.instantiateStreaming === 'function' &&
      typeof Response === 'function' &&
      typeof DecompressionStream === 'function' &&
      response.body != null &&
      typeof response.body.pipeThrough === 'function'
    ) {
      const decompressedResponse = new Response(
        response.body.pipeThrough(new DecompressionStream('gzip')),
        {
          headers: { 'Content-Type': 'application/wasm' },
        },
      );
      return WebAssembly.instantiateStreaming(
        decompressedResponse,
        importObject,
      );
    }
    const compressedData = await response.arrayBuffer();
    const wasmSource = await decompressGzip(compressedData);
    return WebAssembly.instantiate(wasmSource, importObject);
  }

  if (typeof WebAssembly.instantiateStreaming === 'function') {
    return WebAssembly.instantiateStreaming(response, importObject);
  }

  const wasmSource = await response.arrayBuffer();
  return WebAssembly.instantiate(wasmSource, importObject);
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

    const result = await instantiateWasmModule(wasmURL, go.importObject);
    go.run(result.instance);

    console.log('Rslint worker initialized');
  } catch (error) {
    console.error('Failed to initialize rslint:', error);
    throw error;
  }
}

export function encodeMessage(message: any): Uint8Array {
  // Serialize to JSON
  const json = JSON.stringify(message) ?? '';

  // Fast path: encode directly into a single [4-byte LE length | payload] buffer
  // sized for ASCII payloads, avoiding the intermediate Uint8Array + copy.
  const initial = new Uint8Array(4 + json.length);
  let buffer = initial;
  const first = encoder.encodeInto(json, initial.subarray(4));
  let len = first.written;

  if (first.read < json.length) {
    // Non-ASCII characters expanded beyond 1 byte per UTF-16 code unit;
    // every remaining UTF-16 code unit encodes to at most 3 UTF-8 bytes.
    const remaining = json.slice(first.read);
    const grown = new Uint8Array(4 + len + remaining.length * 3);
    grown.set(initial.subarray(4, 4 + len), 4);
    const rest = encoder.encodeInto(remaining, grown.subarray(4 + len));
    len += rest.written;
    buffer = grown.subarray(0, 4 + len);
  }

  // Write length as little endian
  buffer[0] = len & 0xff;
  buffer[1] = (len >>> 8) & 0xff;
  buffer[2] = (len >>> 16) & 0xff;
  buffer[3] = (len >>> 24) & 0xff;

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
  let stdinHead = 0;
  let resumeStdin: (() => void) | undefined;
  let stdinPos = 0;
  let stderr = '';
  const decoder = new TextDecoder();
  let servicePromise: Promise<void> | undefined;
  let innerFs: any;
  let writtenFiles = new Map<string, string>();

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
    const initialFiles: Record<string, string> = {
      '/tsconfig.json': JSON.stringify(tsconfig),
      '/index.ts': 'let a:any; a.b = 10',
    };
    innerFs = memfs.Volume.fromJSON(initialFiles);
    writtenFiles = new Map(Object.entries(initialFiles));
    // Store inner_fs globally so callers inspecting the worker global can access it
    (globalThis as any).__rslint_inner_fs = innerFs;

    stdin = [];
    stdinHead = 0;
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
    fs.lstat = (path: any, callback: any) => innerFs.lstat(path, callback);
    fs.readdir = (path: any, callback: any) => innerFs.readdir(path, callback);
    fs.readlink = (path: any, callback: any) =>
      innerFs.readlink(path, callback);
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

      if (stdinHead === stdin.length) {
        resumeStdin = () =>
          fs.read(fd, buffer, offset, length, position, callback);
        return;
      }

      const first = stdin[stdinHead];
      const count = Math.max(0, Math.min(length, first.length - stdinPos));
      buffer.set(first.subarray(stdinPos, stdinPos + count), offset);
      stdinPos += count;
      if (stdinPos === first.length) {
        // Release the consumed buffer immediately while keeping the array packed.
        stdin[stdinHead] = EMPTY_CHUNK;
        stdinHead++;
        stdinPos = 0;
        if (stdinHead === stdin.length) {
          stdin.length = 0;
          stdinHead = 0;
        } else if (stdinHead >= 64 && stdinHead * 2 >= stdin.length) {
          stdin = stdin.slice(stdinHead);
          stdinHead = 0;
        }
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
              const key = normalizeVfsPath(path);
              if (
                writtenFiles.get(key) === content &&
                (typeof innerFs.existsSync !== 'function' ||
                  innerFs.existsSync(key))
              ) {
                continue;
              }
              try {
                const parentDir = dirnameVfsPath(key);
                if (
                  parentDir !== '/' &&
                  typeof innerFs.mkdirSync === 'function'
                ) {
                  innerFs.mkdirSync(parentDir, { recursive: true });
                }
                innerFs.writeFileSync(key, content);
                writtenFiles.set(key, content);
              } catch (e) {
                writtenFiles.delete(key);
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
