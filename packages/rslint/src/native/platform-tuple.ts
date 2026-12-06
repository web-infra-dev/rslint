/**
 * Compute the `@rslint/native-<tuple>` platform package for the host.
 *
 * Shared by the native loader (`binding.ts`) and the packaged-isolation
 * test, so they always agree on which platform package to load vs. stage.
 */
import { spawnSync } from 'node:child_process';
import { readFileSync } from 'node:fs';

// musl detection (Linux only): a glibc `.node` and a musl `.node` are not
// interchangeable. Probe order mirrors napi-rs: ldd file → process.report →
// `ldd --version`.

function isMuslFromFilesystem(): boolean | null {
  try {
    return readFileSync('/usr/bin/ldd', 'utf-8').includes('musl');
  } catch {
    return null;
  }
}

function isMuslFromReport(): boolean | null {
  try {
    const report = process.report;
    if (typeof report?.getReport !== 'function') {
      return null;
    }
    // Avoid permanently mutating the host process's `process.report` config
    // (e.g. VS Code / Electron extension host).
    const hadExcludeNetwork = 'excludeNetwork' in report;
    const prevExcludeNetwork: unknown = Reflect.get(report, 'excludeNetwork');
    let parsed: unknown;
    try {
      Reflect.set(report, 'excludeNetwork', true);
      parsed = report.getReport();
    } finally {
      try {
        if (hadExcludeNetwork) {
          Reflect.set(report, 'excludeNetwork', prevExcludeNetwork);
        } else {
          Reflect.deleteProperty(report, 'excludeNetwork');
        }
      } catch {
        // Ignore read-only or restricted report objects.
      }
    }
    if (parsed === null || typeof parsed !== 'object') {
      return null;
    }
    if ('header' in parsed) {
      const header = parsed.header;
      if (
        header !== null &&
        typeof header === 'object' &&
        'glibcVersionRuntime' in header &&
        header.glibcVersionRuntime
      ) {
        return false;
      }
    }
    if ('sharedObjects' in parsed && Array.isArray(parsed.sharedObjects)) {
      return parsed.sharedObjects.some(
        (f: unknown) =>
          typeof f === 'string' &&
          (f.includes('libc.musl-') || f.includes('ld-musl-')),
      );
    }
    return null;
  } catch {
    return null;
  }
}

function isMuslFromChildProcess(): boolean {
  try {
    // musl's `ldd --version` prints to stderr and exits with status 1, so pipe
    // both streams via spawnSync instead of execSync (which throws and leaks
    // stderr to the parent process).
    const result = spawnSync('ldd', ['--version'], {
      encoding: 'utf8',
      stdio: ['ignore', 'pipe', 'pipe'],
    });
    const output = `${result.stdout ?? ''}${result.stderr ?? ''}`;
    return output.includes('musl');
  } catch {
    return false;
  }
}

let cachedMusl: boolean | undefined;

export function isMusl(): boolean {
  if (process.platform !== 'linux') {
    return false;
  }
  if (cachedMusl !== undefined) {
    return cachedMusl;
  }
  let musl = isMuslFromFilesystem();
  if (musl === null) {
    musl = isMuslFromReport();
  }
  if (musl === null) {
    musl = isMuslFromChildProcess();
  }
  cachedMusl = musl ?? false;
  return cachedMusl;
}

/** The platform tuple, e.g. `darwin-arm64`, `linux-x64-musl`, `win32-x64-msvc`. */
export function platformTuple(): string {
  const { platform, arch } = process;
  switch (platform) {
    case 'darwin':
      return `darwin-${arch}`;
    case 'win32':
      // Only msvc targets are built; skip napi's gnu/msvc probe, which
      // mis-detects under Electron's shared-library Node.
      return `win32-${arch}-msvc`;
    case 'linux':
      return `linux-${arch}-${isMusl() ? 'musl' : 'gnu'}`;
    default:
      throw new Error(
        `@rslint/core: unsupported platform ${platform}-${arch} (no native transport binary)`,
      );
  }
}

/** The `@rslint/native-<tuple>` platform package name for the host. */
export function platformPackageName(): string {
  return `@rslint/native-${platformTuple()}`;
}
