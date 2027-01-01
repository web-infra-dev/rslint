/* rslint-disable @typescript-eslint/no-unsafe-type-assertion */
/** Resolve the matching Go producer's frame attachments, inline bytes, and batch option tables. */
import { isUint8Array } from 'node:util/types';
import type { ByteInput, SharedBytes } from '../../native/types.js';
import {
  consumeOwnedIpcAttachmentBuffer,
  hasOwnedIpcAttachmentBuffers,
  isTransferableStandaloneBuffer,
} from '../../native/owned-buffers.js';
import type {
  EslintPluginLintRequest,
  NativeEslintPluginLintRequest,
  ResolvedEslintPluginLintRequest,
} from './plugin-lint-protocol.js';

const internedEnvKeys = new WeakMap<object, string>();
const ownedFrameBuffers = new WeakSet<Uint8Array>();
let hasMarkedOwnedFrames = false;
let nextLocalEnvKey = 0;

/**
 * Mark a host-allocated, single-consumer frame view as eligible for zero-copy
 * `ArrayBuffer` transfer across `Worker.postMessage`.
 *
 * Only call this for buffers freshly constructed exclusively for one task
 * (never caller-supplied, shared, cached, pooled, or reused buffers).
 */
export function markOwnedFrameBuffer(buf: Uint8Array): void {
  if (isTransferableStandaloneBuffer(buf)) {
    ownedFrameBuffers.add(buf);
    hasMarkedOwnedFrames = true;
  }
}

export function hasMarkedOwnedFrameBuffers(): boolean {
  return hasMarkedOwnedFrames;
}

/**
 * Claim the backing `ArrayBuffer` of an owned single-consumer frame for a
 * single `Worker.postMessage` transfer list. Returns `undefined` for
 * `SharedBytes`, caller-owned/reused views, `SharedArrayBuffer`s, resizable
 * `ArrayBuffer`s, pooled `Buffer` slices, subarray views, or empty buffers.
 */
export function takeTransferableFrameBuffer(
  frame: unknown,
): ArrayBuffer | undefined {
  if (!hasMarkedOwnedFrames || !isUint8Array(frame)) return undefined;
  if (!ownedFrameBuffers.delete(frame)) return undefined;
  if (!isTransferableStandaloneBuffer(frame)) {
    return undefined;
  }
  return frame.buffer;
}

/**
 * Look up the stable interning key associated with a deduplicated
 * `languageOptions` or `settings` table entry resolved by
 * {@link resolvePluginAttachments}. Returns `undefined` for non-table inline
 * values so public callers and tests keep whole-task cloning untouched.
 */
export function getInternedEnvKey(value: unknown): string | undefined {
  if (value === null || typeof value !== 'object') return undefined;
  return internedEnvKeys.get(value);
}

function registerTableKeys(
  table: readonly unknown[] | undefined,
  ids: readonly string[] | undefined,
  prefix: 'l' | 's',
): void {
  if (table === undefined) return;
  if (!Array.isArray(table)) {
    throw new Error(
      `invalid plugin ${prefix === 'l' ? 'languageOptions' : 'settings'} table`,
    );
  }
  for (let i = 0; i < table.length; i++) {
    const entry = table[i];
    if (entry === null || typeof entry !== 'object') continue;
    const wireId = ids?.[i];
    const key =
      typeof wireId === 'string' && wireId.length > 0
        ? `${prefix}:${wireId}`
        : `${prefix}:local:${++nextLocalEnvKey}`;
    internedEnvKeys.set(entry, key);
  }
}

function resolveTableEntry<T>(
  table: readonly T[] | undefined,
  index: number,
  label: string,
): T {
  if (
    !Array.isArray(table) ||
    !Number.isInteger(index) ||
    index < 0 ||
    index >= table.length
  ) {
    throw new Error(`invalid plugin ${label} table index: ${String(index)}`);
  }
  return table[index];
}

function isSharedBytes(value: unknown): value is SharedBytes {
  if (value === null || typeof value !== 'object') return false;
  const candidate = value as Record<string, unknown>;
  return (
    typeof candidate.lease === 'number' &&
    typeof candidate.offset === 'number' &&
    typeof candidate.length === 'number'
  );
}

function resolveFrameAttachment(
  attachments: readonly ByteInput[],
  index: unknown,
): Uint8Array | SharedBytes {
  if (
    typeof index !== 'number' ||
    !Number.isInteger(index) ||
    index < 0 ||
    index >= attachments.length
  ) {
    throw new Error(`invalid plugin frame attachment index: ${String(index)}`);
  }
  const value: unknown = attachments[index];
  if (isUint8Array(value) || isSharedBytes(value)) {
    return value;
  }
  throw new Error(
    `plugin frame attachment ${index} is neither Uint8Array nor SharedBytes`,
  );
}

export interface ResolvePluginAttachmentsOptions {
  /**
   * Promote uniquely referenced transport-decoded `{ bytes }` IPC Buffers to
   * zero-copy `Worker.postMessage` transfer.
   *
   * Only enable in private single-use native IPC hosts where callers never
   * retain or reuse `attachments` after `lint()`. Public callers may inspect
   * or reuse attachment Buffers across multiple calls, so this defaults to
   * `false`.
   */
  readonly transferOwnedAttachments?: boolean;
}

export function resolvePluginAttachments(
  input: EslintPluginLintRequest | NativeEslintPluginLintRequest,
  attachments: readonly ByteInput[] = [],
  options?: ResolvePluginAttachmentsOptions,
): ResolvedEslintPluginLintRequest {
  const native = input as NativeEslintPluginLintRequest;
  const {
    languageOptionsTable,
    languageOptionsIds,
    settingsTable,
    settingsIds,
    ...restReq
  } = native;
  registerTableKeys(languageOptionsTable, languageOptionsIds, 'l');
  registerTableKeys(settingsTable, settingsIds, 's');

  // Only when explicitly opted in by the private native IPC host and non-SHM
  // IPC `{ bytes }` fallback buffers are active, count backing ArrayBuffer
  // references across this request so only uniquely referenced transport-owned
  // Buffers are promoted to zero-copy transfer (duplicate attachment indices
  // share the same backing buffer and increment its count to >= 2 as well).
  const allowTransferOwned = options?.transferOwnedAttachments === true;
  let attachmentBufferCounts: Map<ArrayBufferLike, number> | undefined;
  if (
    allowTransferOwned &&
    attachments.length > 0 &&
    hasOwnedIpcAttachmentBuffers()
  ) {
    for (let i = 0; i < native.files.length; i++) {
      const idx = native.files[i].frameAttachment;
      if (
        typeof idx === 'number' &&
        Number.isInteger(idx) &&
        idx >= 0 &&
        idx < attachments.length
      ) {
        const candidate = attachments[idx];
        // Defer allocating the count map until a Uint8Array is seen so SHM-only
        // batches avoid it even after a prior non-SHM `{ bytes }` fallback.
        if (isUint8Array(candidate)) {
          attachmentBufferCounts ??= new Map();
          attachmentBufferCounts.set(
            candidate.buffer,
            (attachmentBufferCounts.get(candidate.buffer) ?? 0) + 1,
          );
        }
      }
    }
  }

  return {
    ...restReq,
    files: native.files.map(
      ({
        frame,
        frameAttachment,
        languageOptionsIndex,
        settingsIndex,
        ...rest
      }) => {
        const resolvedLanguageOptions =
          languageOptionsIndex !== undefined
            ? resolveTableEntry(
                languageOptionsTable,
                languageOptionsIndex,
                'languageOptions',
              )
            : rest.languageOptions;
        const resolvedSettings =
          settingsIndex !== undefined
            ? resolveTableEntry(settingsTable, settingsIndex, 'settings')
            : rest.settings;
        let resolvedFrame: Uint8Array | SharedBytes;
        if (frameAttachment === undefined) {
          const decoded = Buffer.from(frame, 'base64');
          markOwnedFrameBuffer(decoded);
          resolvedFrame = decoded;
        } else {
          resolvedFrame = resolveFrameAttachment(attachments, frameAttachment);
          if (
            allowTransferOwned &&
            isUint8Array(resolvedFrame) &&
            consumeOwnedIpcAttachmentBuffer(resolvedFrame) &&
            attachmentBufferCounts?.get(resolvedFrame.buffer) === 1
          ) {
            markOwnedFrameBuffer(resolvedFrame);
          }
        }
        return {
          ...rest,
          languageOptions: resolvedLanguageOptions,
          settings: resolvedSettings,
          frame: resolvedFrame,
        };
      },
    ),
  };
}
