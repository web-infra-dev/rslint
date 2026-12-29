/// <reference lib="webworker" />

import type {
  RslintServiceInterface,
  RSlintOptions,
  PendingMessage,
  IpcMessage,
} from '@rslint/core/service';

const EMPTY_CHUNK = new Uint8Array(0);

/**
 * Browser implementation of RslintService using web workers
 */
export class BrowserRslintService implements RslintServiceInterface {
  private nextMessageId: number;
  private readonly pendingMessages: Map<number, PendingMessage>;
  private worker: Worker | null;
  private readonly workerUrl: string;
  private readonly ownsWorkerUrl: boolean;
  private workerUrlRevoked: boolean;
  private readonly decoder: TextDecoder;
  private chunks: Uint8Array[];
  private chunkHead: number;
  private chunkOffset: number;
  private bufferedBytes: number;
  private expectedSize: number | null;

  constructor(
    options: RSlintOptions & {
      workerUrl: string;
      wasmUrl: string;
      revokeWorkerUrl?: boolean;
    },
  ) {
    this.workerUrl = options.workerUrl;
    this.ownsWorkerUrl = options.revokeWorkerUrl === true;
    this.workerUrlRevoked = false;
    this.nextMessageId = 1;
    this.pendingMessages = new Map();
    this.worker = null;
    this.chunks = [];
    this.chunkHead = 0;
    this.chunkOffset = 0;
    this.bufferedBytes = 0;
    this.expectedSize = null;
    try {
      this.decoder = new TextDecoder();
      // In browser, we need to use a web worker that can run the rslint binary
      // This would typically be a WASM version or a worker that can spawn processes
      this.ensureWorker(options.wasmUrl);
    } catch (err) {
      this.revokeWorkerUrl();
      throw err;
    }
  }

  private revokeWorkerUrl(): void {
    if (this.ownsWorkerUrl && !this.workerUrlRevoked) {
      this.workerUrlRevoked = true;
      URL.revokeObjectURL(this.workerUrl);
    }
  }

  /**
   * Initialize the web worker
   */
  private ensureWorker(wasmUrl: string): Worker {
    if (!this.worker) {
      try {
        this.worker = new Worker(this.workerUrl, { name: 'rslint-worker.js' });
      } catch (err) {
        this.revokeWorkerUrl();
        throw err;
      }

      this.worker.onmessage = (event) => {
        // Once the worker has booted and posted its first message, the blob
        // script URL has finished loading and is safe to revoke.
        this.revokeWorkerUrl();
        this.handlePacket(event.data);
      };

      this.worker.onerror = (error) => {
        this.revokeWorkerUrl();
        console.error('Worker error:', error);
        // Reject all pending messages
        for (const [, pending] of this.pendingMessages) {
          pending.reject(new Error(`Worker error: ${error.message}`));
        }
        this.pendingMessages.clear();
      };
      this.worker.postMessage({
        kind: 'init',
        data: { version: '1.0.0', wasmURL: wasmUrl },
      });
    }
    return this.worker;
  }

  private advance(count: number): void {
    this.bufferedBytes -= count;
    let remaining = count;
    while (remaining > 0) {
      const head = this.chunks[this.chunkHead];
      const avail = head.byteLength - this.chunkOffset;
      if (remaining < avail) {
        this.chunkOffset += remaining;
        return;
      }
      remaining -= avail;
      this.chunks[this.chunkHead] = EMPTY_CHUNK;
      this.chunkHead++;
      this.chunkOffset = 0;
    }
    this.compactChunks();
  }

  private compactChunks(): void {
    if (this.chunkHead === this.chunks.length) {
      this.chunks.length = 0;
      this.chunkHead = 0;
      this.chunkOffset = 0;
    } else if (
      this.chunkHead > 64 &&
      this.chunkHead * 2 >= this.chunks.length
    ) {
      this.chunks = this.chunks.slice(this.chunkHead);
      this.chunkHead = 0;
    }
  }

  private readUint32LE(): number {
    const head = this.chunks[this.chunkHead];
    const o = this.chunkOffset;
    if (head.byteLength - o >= 4) {
      const value =
        (head[o] |
          (head[o + 1] << 8) |
          (head[o + 2] << 16) |
          (head[o + 3] << 24)) >>>
        0;
      this.advance(4);
      return value;
    }
    let value = 0;
    for (let shift = 0; shift < 32; shift += 8) {
      const chunk = this.chunks[this.chunkHead];
      value |= chunk[this.chunkOffset] << shift;
      this.advance(1);
    }
    return value >>> 0;
  }

  private readBytes(size: number): Uint8Array {
    if (size === 0) return EMPTY_CHUNK;
    const head = this.chunks[this.chunkHead];
    const avail = head.byteLength - this.chunkOffset;
    if (avail >= size) {
      const view = head.subarray(this.chunkOffset, this.chunkOffset + size);
      this.advance(size);
      return view;
    }
    const out = new Uint8Array(size);
    let written = 0;
    while (written < size) {
      const chunk = this.chunks[this.chunkHead];
      const chunkAvail = chunk.byteLength - this.chunkOffset;
      const toCopy = Math.min(chunkAvail, size - written);
      out.set(
        chunk.subarray(this.chunkOffset, this.chunkOffset + toCopy),
        written,
      );
      written += toCopy;
      this.advance(toCopy);
    }
    return out;
  }

  /**
   * Handle incoming binary data chunks
   */
  private handlePacket(chunk: Uint8Array): void {
    if (chunk.byteLength === 0) return;
    this.chunks.push(chunk);
    this.bufferedBytes += chunk.byteLength;

    // Process complete messages
    while (true) {
      // Read message length if we don't have it yet
      if (this.expectedSize === null) {
        if (this.bufferedBytes < 4) return;
        this.expectedSize = this.readUint32LE();
      }

      // Check if we have the full message
      if (this.bufferedBytes < this.expectedSize) return;

      const size = this.expectedSize;
      this.expectedSize = null;
      const messageBytes = this.readBytes(size);
      const message = this.decoder.decode(messageBytes);

      // Handle the message
      try {
        const parsed: IpcMessage = JSON.parse(message);
        this.handleResponse(parsed);
      } catch (err) {
        console.error('Error parsing message:', err);
      }
    }
  }

  /**
   * Send a message to the worker
   */
  async sendMessage(kind: string, data: any): Promise<any> {
    const worker = this.worker;
    if (!worker) {
      return Promise.reject(new Error('Service terminated'));
    }
    return new Promise((resolve, reject) => {
      const id = this.nextMessageId++;
      const message: IpcMessage = { id, kind, data };

      // Register promise callbacks
      this.pendingMessages.set(id, { resolve, reject });

      // Send message to worker
      worker.postMessage(message);
    });
  }

  /**
   * Handle messages from the worker
   */
  private handleResponse(message: IpcMessage): void {
    const { id, kind, data } = message;
    const pending = this.pendingMessages.get(id);
    if (!pending) return;

    this.pendingMessages.delete(id);

    if (kind === 'error') {
      pending.reject(new Error(data.message));
    } else {
      pending.resolve(data);
    }
  }

  /**
   * Terminate the worker
   */
  terminate(): void {
    this.revokeWorkerUrl();
    this.chunks = [];
    this.chunkHead = 0;
    this.chunkOffset = 0;
    this.bufferedBytes = 0;
    this.expectedSize = null;
    if (this.worker) {
      // Reject all pending messages
      for (const [, pending] of this.pendingMessages) {
        pending.reject(new Error('Service terminated'));
      }
      this.pendingMessages.clear();

      this.worker.terminate();
      this.worker = null;
    }
  }
}
