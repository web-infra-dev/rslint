const FRAME_CANCELLED_BRAND = Symbol.for('rslint.FrameCancelled');

/**
 * Cancellation sentinel thrown when a worker's shared cancel flag flips.
 * Branded with a global Symbol so `err instanceof FrameCancelled` remains true
 * even across lazy ESM/CJS worker chunks.
 */
export class FrameCancelled extends Error {
  readonly [FRAME_CANCELLED_BRAND] = true;

  static override [Symbol.hasInstance](instance: unknown): boolean {
    return (
      typeof instance === 'object' &&
      instance !== null &&
      FRAME_CANCELLED_BRAND in instance
    );
  }
}

export function checkFrameCancellation(flag?: Int32Array): void {
  if (flag && Atomics.load(flag, 0) !== 0) throw new FrameCancelled();
}
