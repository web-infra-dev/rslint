import { createRequire } from 'node:module';
import { isMusl } from '../native/platform-tuple.js';

const require = createRequire(import.meta.url);

export function resolveBinaryTuples(
  platform: NodeJS.Platform = process.platform,
  arch: string = process.arch,
  musl?: boolean,
): string[] {
  if (platform === 'linux') {
    const preferMusl = musl ?? isMusl();
    return preferMusl
      ? [`linux-${arch}-musl`, `linux-${arch}-gnu`]
      : [`linux-${arch}-gnu`, `linux-${arch}-musl`];
  }
  if (platform === 'win32') {
    return [`win32-${arch}-msvc`];
  }
  return [`${platform}-${arch}`];
}

export function resolveRslintBinary(): string {
  const tuples = resolveBinaryTuples();

  for (const tuple of tuples) {
    try {
      return require.resolve(`@rslint/native-${tuple}/bin`);
    } catch {
      // Try the next supported tuple.
    }
  }

  throw new Error(
    `rslint: no native binary for ${process.platform}-${process.arch} ` +
      `(looked for @rslint/native-{${tuples.join(',')}})`,
  );
}
