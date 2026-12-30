/** Canonical identity while a plugin can still observe the object. Dead values
 * and their keys are released without retaining a generation's visited graph. */
export class WeakObjectCache<K, V extends object> {
  private readonly values = new Map<K, WeakRef<V>>();
  private readonly collected = new FinalizationRegistry<K>((key) => {
    if (!this.values.get(key)?.deref()) this.values.delete(key);
  });
  get(key: K): V | undefined {
    const reference = this.values.get(key),
      value = reference?.deref();
    if (reference && !value) this.values.delete(key);
    return value;
  }
  set(key: K, value: V): void {
    this.values.set(key, new WeakRef(value));
    this.collected.register(value, key);
  }
  clear(): void {
    this.values.clear();
  }
}

export interface ByteBudgetParticipant {
  evictOldest(): number;
}

/**
 * Worker-wide aggregate byte cap shared across multiple independent per-session
 * LRU caches. Participants are ordered by recency (LRU participant first); when
 * retaining `bytes` would exceed `maxBytes`, oldest entries are evicted from
 * least-recently-used sibling sessions before falling back to the requesting
 * session.
 */
export class SharedByteBudget {
  private readonly participants = new Set<ByteBudgetParticipant>();
  private usedBytes = 0;

  constructor(readonly maxBytes: number) {
    if (!Number.isSafeInteger(maxBytes) || maxBytes < 0) {
      throw new Error('invalid shared byte budget');
    }
  }

  get bytes(): number {
    return this.usedBytes;
  }

  touch(participant: ByteBudgetParticipant): void {
    this.participants.delete(participant);
    this.participants.add(participant);
  }

  reserve(participant: ByteBudgetParticipant, bytes: number): boolean {
    if (bytes > this.maxBytes) return false;
    this.touch(participant);
    while (this.usedBytes + bytes > this.maxBytes) {
      let evicted = 0;
      for (const candidate of this.participants) {
        if (candidate === participant) continue;
        evicted = candidate.evictOldest();
        if (evicted > 0) break;
      }
      if (evicted === 0) {
        evicted = participant.evictOldest();
      }
      if (evicted === 0) break;
    }
    return this.usedBytes + bytes <= this.maxBytes;
  }

  add(participant: ByteBudgetParticipant, bytes: number): void {
    if (bytes <= 0) return;
    this.touch(participant);
    this.usedBytes += bytes;
  }

  release(bytes: number): void {
    if (bytes <= 0) return;
    this.usedBytes = Math.max(0, this.usedBytes - bytes);
  }

  unregister(participant: ByteBudgetParticipant, remainingBytes: number): void {
    this.participants.delete(participant);
    this.release(remainingBytes);
  }
}
