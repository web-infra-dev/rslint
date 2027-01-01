/**
 * Process-wide ownership registry for standalone IPC `{ bytes }` Buffers
 * freshly decoded by `receiveAttachments` (`src/ipc/memory-transport.ts`)
 * and consumed by `resolvePluginAttachments` (`src/eslint-plugin/plugin/attachments.ts`).
 *
 * Stored on `globalThis` via `Symbol.for` so separate runtime bundles
 * (`dist/cli.js` / `dist/service.js` vs `dist/eslint-plugin/host.js`)
 * observe the exact same WeakSet without mutating Buffer instances.
 */

import { isArrayBuffer } from 'node:util/types';

const OWNED_IPC_ATTACHMENTS_KEY = Symbol.for(
  '@rslint/core:ownedIpcAttachmentBuffers',
);

interface OwnedIpcRegistry {
  readonly buffers: WeakSet<Uint8Array>;
  hasMarked: boolean;
}

function isOwnedIpcRegistry(value: unknown): value is OwnedIpcRegistry {
  if (typeof value !== 'object' || value === null) return false;
  if (!('buffers' in value) || !('hasMarked' in value)) return false;
  return (
    value.buffers instanceof WeakSet && typeof value.hasMarked === 'boolean'
  );
}

function readOwnedIpcRegistry(): OwnedIpcRegistry | undefined {
  const existing: unknown = Reflect.get(globalThis, OWNED_IPC_ATTACHMENTS_KEY);
  return isOwnedIpcRegistry(existing) ? existing : undefined;
}

function getOwnedIpcRegistry(): OwnedIpcRegistry {
  const existing = readOwnedIpcRegistry();
  if (existing !== undefined) return existing;
  const created: OwnedIpcRegistry = {
    buffers: new WeakSet<Uint8Array>(),
    hasMarked: false,
  };
  Reflect.set(globalThis, OWNED_IPC_ATTACHMENTS_KEY, created);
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
export function isTransferableStandaloneBuffer(
  buf: Uint8Array,
): buf is Uint8Array<ArrayBuffer> {
  return (
    buf.byteOffset === 0 &&
    buf.byteLength > 0 &&
    isArrayBuffer(buf.buffer) &&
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
  const existing = readOwnedIpcRegistry();
  return existing !== undefined && existing.hasMarked;
}

/**
 * Claim (and remove) an owned IPC attachment buffer mark. Returns true at most
 * once per decoded buffer, and always returns false for caller-supplied buffers.
 */
export function consumeOwnedIpcAttachmentBuffer(buf: Uint8Array): boolean {
  const existing = readOwnedIpcRegistry();
  if (existing === undefined || !existing.hasMarked) return false;
  return existing.buffers.delete(buf);
}
