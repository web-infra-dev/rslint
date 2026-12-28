/* rslint-disable @typescript-eslint/no-unsafe-type-assertion */
/**
 * Bidirectional IPC client over a Node Duplex pair (typically the CLI host
 * process's stdin/stdout, with a Go peer on the other side).
 *
 * Wire format and message shape mirror Go's `internal/ipc.Channel`:
 *
 *   `[4 bytes u32 LE length][JSON payload]`
 *   payload = WireMessage, with optional text or byte attachments
 *
 * Go supplies the shared storage layout through an internal runtime request.
 * Cross-language tests exercise the same contract through the real CLI.
 *
 * Concurrency model:
 *
 *   Node is single-threaded for JS, so no goroutines / mutexes needed —
 *   but the same hazard exists: if an inbound handler calls `sendRequest`
 *   and awaits a reply, the reply must be readable concurrently. Reads
 *   come from the stdin stream's 'data' event, which fires asynchronously
 *   via libuv — so a handler can `await` while data continues to arrive.
 *   That's the asynchrony budget we rely on.
 *
 *   Outbound requests register a Promise resolver in `pending`; the data
 *   handler routes incoming `response`/`error` frames to the matching id.
 *   Inbound requests / notifications are dispatched to user-registered
 *   handlers; for requests, the handler's resolved value (or thrown
 *   error) is wrapped into a `response`/`error` frame.
 *
 * Lifecycle:
 *
 *   - new IpcClient(stdin, stdout)
 *   - .setInboundHandler(...) and/or .registerNotification(...)
 *   - .start()                  — attaches readers / starts pumping
 *   - .sendRequest(...) / .sendNotification(...) anywhere afterward
 *   - .close()                  — stops listening, rejects pending requests
 */

import type { Readable, Writable } from 'node:stream';
import { constants as bufferConstants } from 'node:buffer';
import {
  readAttachmentBytes,
  receiveAttachments,
  type ReceivedAttachments,
  type MemoryTransport,
} from './memory-transport.js';
import { parseRpcConfiguration, type RpcTransport } from './rpc-transport.js';
import type { RpcConfiguration, RpcHostChannel } from '../native/types.js';
import type {
  IpcMessage,
  MessageKind,
  InboundRequestHandler,
  NotificationHandler,
  ErrorResponseData,
  MemoryBatch,
  MemoryMapping,
  WireMessage,
} from './protocol.js';

// Framing is the fixed wire format, independent of the runtime storage layout.
const HEADER_BYTES = 4;
const MAX_FRAME_BYTES = Math.min(
  0xffff_ffff,
  bufferConstants.MAX_LENGTH - HEADER_BYTES,
);
const RESPONSE_KIND = 'response';
const ERROR_KIND = 'error';
const TRANSPORT_CONFIG_KIND = 'transportConfig';
const TRANSPORT_RPC_OPEN_KIND = 'transportRpcOpen';
const TRANSPORT_RELEASE_KIND = 'transportRelease';
const RELEASE_POLL_MS = 25;

/** Internal record for a request awaiting its response. */
interface PendingRequest {
  resolve: (msg: IpcMessage) => void;
  reject: (err: Error) => void;
}

type WireFrame<T = unknown> = Omit<WireMessage, 'data'> & { data?: T };

export interface IpcClientOptions {
  /** Native reader storage, owned and closed by this IPC session. */
  readonly memoryTransport?: MemoryTransport;
  /** Child stdio index chosen by spawnIpcProcess for the prepared Unix fd. */
  readonly inheritedMemoryFd?: number;
  /** Optional bidirectional shared-memory RPC transport, lazily activated. */
  readonly rpcTransport?: RpcTransport;
  /** Child stdio index for the RPC shared-memory Unix fd. */
  readonly inheritedRpcFd?: number;
  /** Child stdio index for the RPC doorbell socket pair Unix fd. */
  readonly inheritedRpcDoorbellFd?: number;
  /** Spawned peer process ID (used on Windows for peer-death synchronization). */
  readonly peerPid?: number;
  /**
   * Initial buffer size for the read accumulator. Frames larger than this
   * will simply grow the buffer; this is just a starting hint for typical
   * traffic. Default 64 KiB.
   */
  readonly initialReadBufferBytes?: number;
}

/**
 * Bidirectional IPC client over a Node Duplex pair.
 */
export class IpcClient {
  // ── streams ──
  private readonly input: Readable;
  private readonly output: Writable;

  // ── routing tables ──
  private readonly pending = new Map<number, PendingRequest>();
  // Only lease release functions are retained, never handler payloads/results.
  // Each owns at least one slot, bounding this queue by the negotiated arena.
  private readonly pendingReleases = new Map<
    string,
    { id: number; response: boolean; release: ReceivedAttachments['release'] }
  >();
  private releaseTimer: NodeJS.Timeout | undefined;
  private readonly notificationHandlers = new Map<
    MessageKind,
    NotificationHandler
  >();
  private inboundHandler: InboundRequestHandler | null = null;

  // ── reader buffer ──
  // Incoming chunks accumulate in a queue and are coalesced into one
  // contiguous Buffer only when a full frame is parseable — see onChunk
  // for why a per-chunk `Buffer.concat` (the previous design) was O(N²).
  private readonly chunks: Buffer[] = [];
  private headOffset = 0;
  private bufferedBytes = 0;

  // ── state ──
  private nextId = 1;
  private closed = false;
  private started = false;
  private memory: MemoryTransport | undefined;
  private readonly inheritedMemoryFd: number | undefined;
  private rpc: RpcTransport | undefined;
  private readonly inheritedRpcFd: number | undefined;
  private readonly inheritedRpcDoorbellFd: number | undefined;
  private readonly peerPid: number | undefined;
  private rpcConfig: RpcConfiguration | undefined;
  private rpcOpenPromise: Promise<RpcHostChannel | undefined> | undefined;
  private bootstrapPromise: Promise<void> | undefined;
  private mappingSent = false;
  private preparingFirstRequest: Promise<void> | undefined;
  private finishClose!: (error: Error) => void;

  /** Resolves after teardown with the first, stable termination reason. */
  readonly done = new Promise<Error>((resolve) => {
    this.finishClose = resolve;
  });

  constructor(input: Readable, output: Writable, opts: IpcClientOptions = {}) {
    this.input = input;
    this.output = output;
    this.memory = opts.memoryTransport;
    this.inheritedMemoryFd = opts.inheritedMemoryFd;
    this.rpc = opts.rpcTransport;
    this.inheritedRpcFd = opts.inheritedRpcFd;
    this.inheritedRpcDoorbellFd = opts.inheritedRpcDoorbellFd;
    this.peerPid = opts.peerPid;
  }

  get isClosed(): boolean {
    return this.closed;
  }

  /**
   * Install the request handler for inbound non-notification frames. Set
   * before `start()`. Calling twice replaces the previous handler.
   */
  setInboundHandler(handler: InboundRequestHandler | null): void {
    this.inboundHandler = handler;
  }

  /**
   * Register a notification handler for a specific kind. Notifications are
   * id=0 frames with no reply. The same kind registered twice overwrites
   * the prior registration.
   */
  registerNotification<TIn = unknown>(
    kind: MessageKind,
    handler: NotificationHandler<TIn>,
  ): void {
    this.notificationHandlers.set(kind, handler as NotificationHandler);
  }

  /**
   * Start listening on the input stream. Idempotent — subsequent calls
   * after the first are no-ops (logged in dev as a warning).
   *
   * Both directions get error listeners. Without one on `output`, a
   * peer-closes-its-stdin (our write target) failure would surface as
   * an unhandled `error` event on the Writable — which Node treats as
   * an uncaught exception or silently drops depending on version, and
   * either way leaves pending `sendRequest`s parked on promises that
   * will never resolve. Mirroring the Go-side fix (writerLoop calls
   * Close on write error), we treat output error as terminal: reject
   * all pending and flip closed.
   */
  start(): void {
    if (this.started || this.closed) return;
    this.started = true;

    this.input.on('data', this.onChunk);
    this.input.on('end', this.onEnd);
    this.input.on('close', this.onEnd);
    this.input.on('error', this.onStreamError);
    this.output.on('error', this.onOutputError);
    // A CLEAN output close (peer ended its read side / pipe EOF /
    // `destroy()` with no error) fires no `'error'` and `write()`
    // doesn't throw — only `'close'` / `'finish'` signal it. Without
    // these, pending requests would hang forever (see onOutputClose).
    this.output.on('close', this.onOutputClose);
    this.output.on('finish', this.onOutputClose);
  }

  /**
   * Stop listening and release session resources. Every terminal path uses
   * this method, so pending requests keep the first termination reason and
   * native storage is closed once even when stream events arrive afterward.
   * The stream and child-process lifetimes remain with the caller.
   */
  close(error = new Error('IpcClient: closed')): void {
    if (this.closed) return;
    this.closed = true;

    this.input.off('data', this.onChunk);
    this.input.off('end', this.onEnd);
    this.input.off('close', this.onEnd);
    this.input.off('error', this.onStreamError);
    this.output.off('error', this.onOutputError);
    this.output.off('close', this.onOutputClose);
    this.output.off('finish', this.onOutputClose);

    this.chunks.length = 0;
    this.headOffset = 0;
    this.bufferedBytes = 0;
    this.inboundHandler = null;
    this.notificationHandlers.clear();
    for (const [, p] of this.pending) p.reject(error);
    this.pending.clear();
    clearTimeout(this.releaseTimer);
    this.releaseTimer = undefined;
    this.pendingReleases.clear();
    this.closeRpc();
    this.closeMemory();
    this.finishClose(error);
  }

  private closeRpc(): void {
    const rpc = this.rpc;
    this.rpc = undefined;
    this.rpcConfig = undefined;
    try {
      rpc?.close();
    } catch {
      // Teardown must complete silently and never mask the primary close reason.
    }
  }

  private closeMemory(): void {
    const memory = this.memory;
    // Clear ownership before calling native code: bootstrap failure and
    // reentrant close calls must not close the same storage a second time.
    this.memory = undefined;
    try {
      memory?.close();
    } catch (error) {
      // Cleanup failures cannot replace the request's termination reason or
      // interrupt remaining teardown, including when stderr is closing too.
      try {
        process.stderr.write(
          `rslint: memory transport close error: ${safeErrorMessage(error)}\n`,
        );
      } catch {
        // Teardown must complete even when stderr is unavailable.
      }
    }
  }

  /**
   * Send an outbound request and await its response. The returned promise
   * resolves with the response Message on success, or rejects on
   * peer-side error / client close / decode failure.
   *
   * Calls are reqID-multiplexed; multiple in-flight calls are safe.
   */
  async sendRequest<TIn = unknown, TOut = unknown>(
    kind: Exclude<MessageKind, 'response' | 'error'>,
    data: TIn,
    attachments?: readonly (string | Uint8Array)[],
  ): Promise<IpcMessage<TOut>> {
    if (kind === TRANSPORT_CONFIG_KIND || kind === TRANSPORT_RPC_OPEN_KIND) {
      throw new Error(`IpcClient: ${kind} is an internal request`);
    }
    if (this.closed) {
      throw new Error('IpcClient: cannot sendRequest on closed client');
    }
    if (this.memory && !this.mappingSent) await this.configureMemory();
    // A payload's toJSON may synchronously call sendRequest again. Keep only
    // bootstrap serialization ordered so the mapping stays on the first frame.
    if (this.preparingFirstRequest) await this.preparingFirstRequest;
    if (this.closed) throw await this.done;
    let finishPreparing: (() => void) | undefined;
    if (this.memory && !this.mappingSent) {
      this.preparingFirstRequest = new Promise<void>((resolve) => {
        finishPreparing = resolve;
      });
    }
    let response: Promise<IpcMessage<TOut>>;
    try {
      const mapping = this.mappingSent
        ? undefined
        : this.memory?.descriptor(this.inheritedMemoryFd);
      response = this.writeRequest(kind, data, attachments, mapping);
    } finally {
      if (finishPreparing) {
        this.preparingFirstRequest = undefined;
        finishPreparing();
      }
    }
    return response;
  }

  private async configureMemory(): Promise<void> {
    // Publish the promise before writing: even an in-process peer can reenter.
    // This RPC uses pending/write directly and never waits for its own bootstrap.
    this.bootstrapPromise ??= Promise.resolve().then(async () => {
      const memory = this.memory;
      if (!memory || this.closed) return;
      try {
        const response = await this.writeRequest(
          TRANSPORT_CONFIG_KIND,
          undefined,
        );
        if (this.closed) throw await this.done;
        memory.configure(response.data);
        if (
          this.rpc &&
          response.data !== null &&
          typeof response.data === 'object' &&
          !Array.isArray(response.data) &&
          'rpc' in response.data
        ) {
          this.rpcConfig = parseRpcConfiguration(
            (response.data as Record<string, unknown>).rpc,
          );
        }
        if (!this.rpcConfig) {
          this.closeRpc();
        }
      } catch {
        this.closeRpc();
        this.closeMemory();
        if (this.closed) throw await this.done;
        // Unsupported peers, invalid layouts and allocation failures all keep
        // the session usable with complete inline attachments, without retries.
      }
    });
    return this.bootstrapPromise;
  }

  /**
   * Lazily activate the bidirectional shared-memory RPC channel when a typed
   * plugin task is first dispatched. Cached per IpcClient across multiple lint
   * calls; silently degrades to `undefined` on unsupported peers or restricted
   * hosts so callers transparently stay on the standard JSON-RPC bridge.
   */
  async ensureRpcOpen(): Promise<RpcHostChannel | undefined> {
    if (this.closed) return undefined;
    try {
      if (this.memory && !this.mappingSent) {
        await this.configureMemory();
      } else if (this.bootstrapPromise) {
        await this.bootstrapPromise;
      }
    } catch {
      return undefined;
    }
    if (this.closed || !this.rpc || !this.rpcConfig) return undefined;
    this.rpcOpenPromise ??= (async (): Promise<RpcHostChannel | undefined> => {
      const rpc = this.rpc;
      const config = this.rpcConfig;
      if (!rpc || !config || this.closed) return undefined;
      try {
        const { mapping, hostChannel } = rpc.configure(
          config,
          this.inheritedRpcFd,
          this.inheritedRpcDoorbellFd,
          this.peerPid,
        );
        if (this.closed) {
          this.closeRpc();
          return undefined;
        }
        await this.writeRequest(TRANSPORT_RPC_OPEN_KIND, mapping);
        if (this.closed) {
          this.closeRpc();
          return undefined;
        }
        return hostChannel;
      } catch {
        this.closeRpc();
        return undefined;
      }
    })();
    return this.rpcOpenPromise;
  }

  private async writeRequest<TIn = unknown, TOut = unknown>(
    kind: string,
    data: TIn,
    attachments?: readonly (string | Uint8Array)[],
    mapping?: MemoryMapping,
  ): Promise<IpcMessage<TOut>> {
    const id = this.nextId++; // id > 0 always; notifications use 0
    const frame = encodeFrame({
      kind,
      id,
      data,
      attachments: attachments?.map((value) =>
        typeof value === 'string'
          ? { text: value }
          : {
              bytes: Buffer.from(
                value.buffer,
                value.byteOffset,
                value.byteLength,
              ).toString('base64'),
            },
      ),
      transport: mapping ? { mapping } : undefined,
    });
    if (this.closed) throw await this.done;
    // Only a successfully serialized application envelope publishes the mapping.
    if (mapping) this.mappingSent = true;
    const response = new Promise<IpcMessage<TOut>>((resolve, reject) => {
      this.pending.set(id, {
        resolve: resolve as (msg: IpcMessage) => void,
        reject,
      });
    });
    // Register pending BEFORE writing, including synchronous in-process peers.
    this.writeFrameNow(frame);
    return response;
  }

  /**
   * Fire a notification frame (id=0). Returns when the frame has been
   * handed to the underlying stream's write buffer; backpressure on the
   * pipe is handled by Node's stream layer.
   */
  sendNotification<TIn = unknown>(kind: MessageKind, data: TIn): void {
    if (this.closed) {
      throw new Error('IpcClient: cannot sendNotification on closed client');
    }
    const frame = encodeFrame({ kind, id: 0, data });
    this.writeFrameNow(frame);
  }

  /**
   * Send a `response` reply manually. Normally the framework does this
   * after an inbound request handler resolves; this method is exposed so
   * advanced users can reply asynchronously from outside the handler.
   */
  sendResponse<TOut = unknown>(reqId: number, data: TOut): void {
    this.writeResponse(RESPONSE_KIND, reqId, data);
  }

  /** Send a manual error reply; request-owned release remains internal. */
  sendErrorResponse(reqId: number, message: string): void {
    this.writeResponse(ERROR_KIND, reqId, { message });
  }

  private writeResponse(
    kind: string,
    id: number,
    data: unknown,
    released?: MemoryBatch[],
    response = false,
  ): void {
    if (this.closed) return;
    this.writeFrameNow(
      encodeFrame({
        kind,
        id,
        data,
        transport: released
          ? { released, ...(response ? { response: true } : {}) }
          : undefined,
      }),
    );
  }

  private scheduleReleases(): void {
    if (this.closed || this.releaseTimer || this.pendingReleases.size === 0)
      return;
    // A native reader may outlive a timed-out handler. Do not delay its result
    // or keep an otherwise idle process alive while waiting for reclamation.
    this.releaseTimer = setTimeout(this.pollReleases, RELEASE_POLL_MS).unref();
  }

  private releaseAttachments(
    id: number,
    received: ReceivedAttachments | undefined,
    response = false,
  ): MemoryBatch[] | undefined {
    const batches = received?.release();
    if (batches !== false) return batches;
    if (received && !this.closed) {
      const key = `${response ? 'response' : 'request'}:${id}`;
      if (this.pendingReleases.has(key)) {
        this.close(
          new Error(
            `duplicate pending shared memory ${response ? 'response' : 'request'}`,
          ),
        );
      } else {
        this.pendingReleases.set(key, {
          id,
          response,
          release: received.release.bind(received),
        });
        this.scheduleReleases();
      }
    }
    return undefined;
  }

  private readonly pollReleases = (): void => {
    this.releaseTimer = undefined;
    try {
      for (const [key, { id, response, release }] of this.pendingReleases) {
        if (this.closed) return;
        const batches = release();
        if (batches === false) continue;
        this.pendingReleases.delete(key);
        if (batches)
          this.writeResponse(
            TRANSPORT_RELEASE_KIND,
            id,
            undefined,
            batches,
            response,
          );
      }
    } catch (error) {
      this.close(
        new Error(
          `IpcClient: memory release failed: ${safeErrorMessage(error)}`,
        ),
      );
      return;
    }
    this.scheduleReleases();
  };

  // ─────────────────────────────────────────────────────────────────
  // internals
  // ─────────────────────────────────────────────────────────────────

  private writeFrameNow(frame: Buffer): void {
    // User data can close the session from toJSON during frame serialization.
    if (this.closed) return;
    // Node's stream.write returns false under backpressure but accepts
    // more data; we don't pause here because (a) IPC frames are small,
    // and (b) callers serialize their own logical pacing. If profiling
    // shows backpressure issues, switch to `await once(this.output, 'drain')`.
    //
    // Write itself may throw synchronously if the stream has already
    // errored (e.g. EPIPE after peer's stdin closed). Treat that as a
    // terminal transport failure — same cascade as onOutputError below.
    try {
      this.output.write(frame);
    } catch (err) {
      this.onOutputError(err as Error);
    }
  }

  /**
   * Output stream `error` handler. Terminal: reject all pending
   * outbound requests with a stable error so awaiters return, then
   * trigger the regular close path. Idempotent.
   */
  private readonly onOutputError = (err: Error): void => {
    if (this.closed) return;
    const wrapped = new Error(`IpcClient: output write failed: ${err.message}`);
    this.close(wrapped);
    process.stderr.write(`rslint: output write error: ${err.message}\n`);
  };

  /**
   * Output stream `'close'` / `'finish'` handler. A CLEAN close (peer
   * ended its read side / pipe EOF / `destroy()` with no error) fires
   * no `'error'` and `write()` doesn't throw, so the framed request is
   * silently dropped and its response can never arrive — without this
   * every in-flight + future `sendRequest` would hang forever (there is
   * no per-request timeout). Reject all pending and tear down, mirroring
   * `onOutputError`. Idempotent.
   */
  private readonly onOutputClose = (): void => {
    this.close(
      new Error('IpcClient: output stream closed before response received'),
    );
  };

  /**
   * stream 'data' handler — queues the chunk, then drains every COMPLETE
   * frame currently buffered.
   *
   * Why a queue instead of `this.buf = Buffer.concat([this.buf, chunk])`
   * per chunk: that re-copied the entire accumulator on every 'data'
   * event, so a single large frame delivered in K chunks cost
   * O(frameSize × K) — quadratic when a peer dribbles bytes (the
   * byte-by-byte streaming test below is the pathological case). Here a
   * chunk is only `push`ed (O(1)); the bytes for a frame are coalesced
   * into one contiguous Buffer exactly once, when the whole frame has
   * arrived (`consumeFront`). Total copying is O(total bytes), linear.
   */
  private readonly onChunk = (chunk: Buffer): void => {
    if (this.closed || chunk.length === 0) return;
    this.chunks.push(chunk);
    this.bufferedBytes += chunk.length;

    while (!this.closed && this.bufferedBytes >= HEADER_BYTES) {
      const len = this.peekHeaderLen();
      // The complete frame must fit the runtime's Buffer representation.
      if (len > MAX_FRAME_BYTES) {
        this.onStreamError(
          new Error(
            `ipc-client: frame length ${len} exceeds representable maximum ${MAX_FRAME_BYTES}`,
          ),
        );
        return;
      }
      if (this.bufferedBytes < HEADER_BYTES + len) break;

      // Whole frame is buffered: slice directly from the head chunk via
      // `headOffset` (or coalesce once across chunks) without copying the
      // remaining tail on every frame.
      const frame = this.consumeFront(HEADER_BYTES + len);
      const body = frame.subarray(HEADER_BYTES);

      let msg: WireMessage;
      try {
        msg = JSON.parse(body.toString('utf8')) as WireMessage;
      } catch (err) {
        // A runtime representation failure cannot be recovered by skipping a
        // valid request: its peer would otherwise wait forever for a response.
        if (!(err instanceof SyntaxError)) {
          this.onStreamError(err as Error);
          return;
        }
        // Malformed frame — log and skip; framing is intact (we already
        // consumed the body), so subsequent frames decode normally.
        process.stderr.write(
          `rslint: malformed JSON in frame (len=${len}): ${err.message}\n`,
        );
        continue;
      }

      if (
        msg === null ||
        typeof msg !== 'object' ||
        Array.isArray(msg) ||
        typeof msg.kind !== 'string' ||
        !Number.isSafeInteger(msg.id) ||
        msg.id < 0
      ) {
        this.onStreamError(new Error('ipc-client: invalid message envelope'));
        return;
      }

      this.dispatch(msg);
    }

    // Slab-pinning guard: detach any surviving mid-chunk tail once after the
    // drain loop exits rather than re-copying the tail after every frame in a
    // multi-frame chunk. Use a non-pooled Buffer so the residual tail neither
    // keeps a large source chunk alive nor pins a shared Buffer.poolSize slab
    // (64 KiB on Node 24.18+) while waiting for the next 'data' event.
    if (!this.closed && this.headOffset > 0 && this.chunks.length > 0) {
      const head = this.chunks[0];
      const remaining = head.length - this.headOffset;
      const tail = Buffer.allocUnsafeSlow(remaining);
      head.copy(tail, 0, this.headOffset);
      this.chunks[0] = tail;
      this.headOffset = 0;
    }
  };

  /**
   * Read the 4-byte LE frame-length header at the front of the queue
   * WITHOUT consuming it. The header may straddle chunk boundaries
   * (e.g. a peer that splits the length prefix), so read it byte-by-byte
   * across the leading chunks. Caller guarantees `bufferedBytes >= 4`.
   */
  private peekHeaderLen(): number {
    // Fast path: the whole header lives in the unread suffix of the first chunk
    // (the common case — frames usually arrive aligned).
    const first = this.chunks[0];
    if (first.length - this.headOffset >= HEADER_BYTES) {
      return first.readUInt32LE(this.headOffset);
    }
    // Slow path: header split across chunks — assemble the 4 bytes.
    let len = 0;
    let seen = 0;
    for (let ci = 0; ci < this.chunks.length && seen < HEADER_BYTES; ci++) {
      const c = this.chunks[ci];
      const start = ci === 0 ? this.headOffset : 0;
      for (let i = start; i < c.length && seen < HEADER_BYTES; i++, seen++) {
        len |= c[i] << (8 * seen);
      }
    }
    // `>>> 0` reinterprets the (possibly sign-bit-set) result as u32 LE,
    // matching Buffer.readUInt32LE.
    return len >>> 0;
  }

  /**
   * Remove and return the first `n` bytes of the queue as a single
   * contiguous Buffer. Caller guarantees `bufferedBytes >= n`.
   *
   * Advances `headOffset` in O(1) while draining frames from a single chunk;
   * `onChunk` detaches any surviving residual tail once after its loop exits
   * so no large source slab remains pinned across `'data'` events.
   */
  private consumeFront(n: number): Buffer {
    this.bufferedBytes -= n;

    // Single-chunk fast path: the unread suffix of the front chunk covers `n`.
    const first = this.chunks[0];
    const avail = first.length - this.headOffset;
    if (avail === n) {
      const start = this.headOffset;
      this.chunks.shift();
      this.headOffset = 0;
      return start === 0 ? first : first.subarray(start);
    }
    if (avail > n) {
      const start = this.headOffset;
      this.headOffset = start + n;
      return first.subarray(start, start + n);
    }

    // Multi-chunk path: gather whole chunks until `n` bytes are covered,
    // advancing `headOffset` into the final chunk if it overshoots.
    const parts: Buffer[] = [];
    let need = n;
    let consumed = 0;
    let offset = this.headOffset;
    while (need > 0) {
      const c = this.chunks[consumed];
      const chunkAvail = c.length - offset;
      if (chunkAvail <= need) {
        parts.push(offset === 0 ? c : c.subarray(offset));
        need -= chunkAvail;
        consumed++;
        offset = 0;
      } else {
        parts.push(c.subarray(offset, offset + need));
        offset += need;
        need = 0;
      }
    }
    if (consumed === this.chunks.length) {
      this.chunks.length = 0;
    } else if (consumed > 0) {
      this.chunks.splice(0, consumed);
    }
    this.headOffset = offset;
    // `Buffer.concat` allocates a fresh contiguous buffer, so the result
    // does not pin any source chunk's slab.
    return Buffer.concat(parts, n);
  }

  private readonly onEnd = (): void => {
    // EOF and clean destruction both make every future response impossible.
    this.close(new Error('IpcClient: peer closed input stream'));
  };

  private readonly onStreamError = (err: Error): void => {
    if (this.closed) return;
    this.close(new Error(`IpcClient: input read failed: ${err.message}`));
    process.stderr.write(`rslint: stream error: ${err.message}\n`);
  };

  /** Route a fully decoded frame. */
  private dispatch(msg: WireMessage): void {
    if (msg.kind === TRANSPORT_RELEASE_KIND) {
      // This endpoint never publishes shared bytes. Control frames must not
      // reach application handlers or settle an unrelated outbound request.
      this.close(new Error('IpcClient: unexpected shared memory release'));
      return;
    }
    if (msg.kind === RESPONSE_KIND || msg.kind === ERROR_KIND) {
      this.routeResponse(msg);
      return;
    }
    if (
      msg.kind === TRANSPORT_CONFIG_KIND ||
      msg.kind === TRANSPORT_RPC_OPEN_KIND
    ) {
      // Only Go handles transport control frames. Never expose them to handlers.
      if (msg.id !== 0) {
        this.sendErrorResponse(
          msg.id,
          'transport control requests are handled by Go',
        );
      }
      return;
    }
    if (msg.id === 0) {
      this.dispatchNotification(msg);
      return;
    }
    this.dispatchInboundRequest(msg);
  }

  private routeResponse(msg: WireMessage): void {
    const p = this.pending.get(msg.id);
    this.pending.delete(msg.id);
    let received: ReceivedAttachments | undefined;
    let result: IpcMessage | undefined;
    let failure: Error | undefined;
    let closedBeforeAck = false;
    try {
      if (msg.id <= 0) {
        throw new Error('invalid IPC response id');
      }
      if (
        msg.transport !== undefined &&
        (msg.transport === null ||
          typeof msg.transport !== 'object' ||
          Array.isArray(msg.transport) ||
          msg.transport.mapping !== undefined ||
          msg.transport.released !== undefined ||
          msg.transport.response !== undefined)
      ) {
        throw new Error('invalid IPC response transport metadata');
      }
      received = receiveAttachments(
        msg.attachments,
        msg.transport?.batches,
        this.memory,
      );
      if (p && msg.kind === RESPONSE_KIND) {
        result = this.handlerMessage(msg, received);
        // Responses have no handler borrow. Copy before resolving the caller;
        // no shared capability escapes into its asynchronous lifetime.
        if (received.values !== undefined)
          result.attachments = received.values.map((value) =>
            typeof value === 'string' ? value : readAttachmentBytes(value),
          );
      }
    } catch (error) {
      failure =
        error instanceof Error ? error : new Error(safeErrorMessage(error));
    } finally {
      try {
        const released = this.releaseAttachments(msg.id, received, true);
        closedBeforeAck = this.closed;
        if (released)
          this.writeResponse(
            TRANSPORT_RELEASE_KIND,
            msg.id,
            undefined,
            released,
            true,
          );
      } catch (error) {
        failure ??=
          error instanceof Error ? error : new Error(safeErrorMessage(error));
      }
    }
    if (!p) {
      if (failure !== undefined)
        this.close(
          new Error(`invalid orphan response: ${safeErrorMessage(failure)}`),
        );
      else
        process.stderr.write(
          `rslint: orphan response id=${msg.id} kind=${msg.kind}\n`,
        );
      return;
    }
    if (closedBeforeAck) {
      void this.done.then(p.reject);
    } else if (failure !== undefined) {
      p.reject(failure);
    } else if (msg.kind === ERROR_KIND) {
      const message = (msg.data as ErrorResponseData | undefined)?.message;
      p.reject(
        new Error(
          typeof message === 'string' && message.length > 0
            ? message
            : 'request failed',
        ),
      );
    } else {
      p.resolve(result!);
    }
  }

  private handlerMessage(
    msg: WireMessage,
    received: ReceivedAttachments,
  ): IpcMessage {
    const result: IpcMessage = { kind: msg.kind, id: msg.id };
    if (msg.data !== undefined) result.data = msg.data;
    if (received.values !== undefined) result.attachments = received.values;
    return result;
  }

  private dispatchNotification(msg: WireMessage): void {
    const handler = this.notificationHandlers.get(msg.kind);
    if (!handler) {
      process.stderr.write(`rslint: unhandled notification kind=${msg.kind}\n`);
      return;
    }
    void runSafely(async () => {
      // Notifications have no acknowledgement and cannot own shared storage.
      if (msg.transport?.batches !== undefined) {
        throw new Error('shared IPC attachments require a request');
      }
      const received = receiveAttachments(msg.attachments, undefined);
      await handler(this.handlerMessage(msg, received));
    }, `notification:${msg.kind}`);
  }

  private dispatchInboundRequest(msg: WireMessage): void {
    // Keep the read loop running while handlers await nested IPC or workers.
    void (async () => {
      let received: ReceivedAttachments | undefined;
      let released: MemoryBatch[] | undefined;
      let kind: string = RESPONSE_KIND;
      let result: unknown;
      try {
        if (
          msg.transport !== undefined &&
          (msg.transport === null ||
            typeof msg.transport !== 'object' ||
            Array.isArray(msg.transport) ||
            msg.transport.mapping !== undefined ||
            msg.transport.released !== undefined ||
            msg.transport.response !== undefined)
        ) {
          throw new Error('invalid inbound IPC transport metadata');
        }
        received = receiveAttachments(
          msg.attachments,
          msg.transport?.batches,
          this.memory,
        );
        const handler = this.inboundHandler;
        if (!handler) {
          throw new Error(`no inbound handler registered (kind=${msg.kind})`);
        }
        result = await handler(this.handlerMessage(msg, received));
      } catch (error) {
        kind = ERROR_KIND;
        result = {
          message: safeErrorMessage(error),
        };
      } finally {
        try {
          released = this.releaseAttachments(msg.id, received);
        } catch (error) {
          kind = ERROR_KIND;
          result = {
            message: safeErrorMessage(error),
          };
        }
      }
      try {
        this.writeResponse(kind, msg.id, result, released);
      } catch (error) {
        // Serialization can fail after the handler returned. The already-proven
        // release still belongs on its error reply, never on the business result.
        this.writeResponse(
          ERROR_KIND,
          msg.id,
          {
            message: safeErrorMessage(error),
          },
          released,
        );
      }
    })();
  }
}

// ────────────────────────────────────────────────────────────────────
// frame encode/decode helpers (exported for tests; not for general use)
// ────────────────────────────────────────────────────────────────────

/**
 * Encode an IPC message into the `[4B u32 LE length][JSON]` wire format.
 */
export function encodeFrame<T = unknown>(msg: WireFrame<T>): Buffer {
  const body = JSON.stringify(msg);
  const length = Buffer.byteLength(body, 'utf8');
  if (length > MAX_FRAME_BYTES) {
    throw new Error(
      `ipc-client: frame length ${length} exceeds representable maximum ${MAX_FRAME_BYTES}`,
    );
  }
  const out = Buffer.allocUnsafe(HEADER_BYTES + length);
  out.writeUInt32LE(length, 0);
  out.write(body, HEADER_BYTES, length, 'utf8');
  return out;
}

/**
 * Decode a single complete frame from `buf` starting at offset 0. Returns
 * the decoded message and the number of bytes consumed, or null if `buf`
 * doesn't yet contain a complete frame.
 *
 * Exposed for the protocol round-trip tests; production code uses the
 * streaming decode inside {@link IpcClient}.
 */
export function decodeFrame(
  buf: Buffer,
): { msg: WireMessage; consumed: number } | null {
  if (buf.length < HEADER_BYTES) return null;
  const len = buf.readUInt32LE(0);
  if (len > MAX_FRAME_BYTES) {
    throw new Error(
      `ipc-client: frame length ${len} exceeds representable maximum ${MAX_FRAME_BYTES}`,
    );
  }
  if (buf.length < HEADER_BYTES + len) return null;
  const body = buf.subarray(HEADER_BYTES, HEADER_BYTES + len);
  const msg = JSON.parse(body.toString('utf8')) as WireMessage;
  return { msg, consumed: HEADER_BYTES + len };
}

/**
 * runSafely invokes `fn` and traps any thrown / rejected error to stderr,
 * tagged with `tag`. Used for notification + handler bodies whose errors
 * cannot be returned to the peer.
 */
async function runSafely(fn: () => unknown, tag: string): Promise<void> {
  try {
    const ret = fn();
    if (ret instanceof Promise) await ret;
  } catch (err) {
    const message = safeErrorMessage(err);
    process.stderr.write(`rslint: handler ${tag} threw: ${message}\n`);
  }
}

/** Error conversion itself must not prevent revocation acknowledgements. */
function safeErrorMessage(error: unknown): string {
  try {
    return error instanceof Error ? String(error.message) : String(error);
  } catch {
    return 'request failed';
  }
}
