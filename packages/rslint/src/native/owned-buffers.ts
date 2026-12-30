/**
 * Process-wide ownership registry for standalone IPC `{ bytes }` Buffers
 * freshly decoded by `receiveAttachments` (`src/ipc/memory-transport.ts`)
 * and consumed by `resolvePluginAttachments` (`src/eslint-plugin/plugin/attachments.ts`).
 *
 * Stored on `globalThis` via `Symbol.for` so separate runtime bundles
 * (`dist/cli.js` / `dist/service.js` vs `dist/eslint-plugin/host.js`)
 * observe the exact same WeakSet without mutating Buffer instances.
 */

const OWNED_IPC_ATTACHMENTS_KEY = Symbol.for(
  '@rslint/core:ownedIpcAttachmentBuffers',
);

interface OwnedIpcRegistry {
  readonly buffers: WeakSet<Uint8Array>;
  hasMarked: boolean;
}

function getOwnedIpcRegistry(): OwnedIpcRegistry {
  const host = globalThis as Record<PropertyKey, unknown>;
  const existing = host[OWNED_IPC_ATTACHMENTS_KEY] as
    OwnedIpcRegistry | undefined;
  if (existing !== undefined) return existing;
  const created: OwnedIpcRegistry = {
    buffers: new WeakSet<Uint8Array>(),
    hasMarked: false,
  };
  host[OWNED_IPC_ATTACHMENTS_KEY] = created;
  return created;
}

function isResizableArrayBuffer(buffer: ArrayBuffer): boolean {
  return 'resizable' in buffer && buffer.resizable === true;
}

/**
 * Returns true iff `buf` owns an entire non-empty, non-resizable `ArrayBuffer`
 * (excluding pooled `Buffer` slab slices, subarray views, `SharedArrayBuffer`s,
 * and empty views).
 */
export function isTransferableStandaloneBuffer(buf: Uint8Array): boolean {
  return (
    buf.byteOffset === 0 &&
    buf.byteLength > 0 &&
    buf.buffer instanceof ArrayBuffer &&
    !isResizableArrayBuffer(buf.buffer) &&
    buf.byteLength === buf.buffer.byteLength
  );
}

/**
 * Record a freshly decoded IPC `{ bytes }` attachment `Buffer` as exclusively
 * transport-allocated so `resolvePluginAttachments` can promote uniquely
 * referenced frames to zero-copy `Worker.postMessage` transfer.
 */
export function markOwnedIpcAttachmentBuffer(buf: Uint8Array): void {
  if (!isTransferableStandaloneBuffer(buf)) return;
  const registry = getOwnedIpcRegistry();
  registry.buffers.add(buf);
  registry.hasMarked = true;
}

export function hasOwnedIpcAttachmentBuffers(): boolean {
  const host = globalThis as Record<PropertyKey, unknown>;
  const existing = host[OWNED_IPC_ATTACHMENTS_KEY] as
    OwnedIpcRegistry | undefined;
  return existing !== undefined && existing.hasMarked;
}

/**
 * Claim (and remove) an owned IPC attachment buffer mark. Returns true at most
 * once per decoded buffer, and always returns false for caller-supplied buffers.
 */
export function consumeOwnedIpcAttachmentBuffer(buf: Uint8Array): boolean {
  const host = globalThis as Record<PropertyKey, unknown>;
  const existing = host[OWNED_IPC_ATTACHMENTS_KEY] as
    OwnedIpcRegistry | undefined;
  if (existing === undefined || !existing.hasMarked) return false;
  return existing.buffers.delete(buf);
}
