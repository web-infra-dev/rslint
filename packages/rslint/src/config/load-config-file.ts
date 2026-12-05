import path from 'node:path';
import { createRequire } from 'node:module';
import { pathToFileURL } from 'node:url';

let freshConfigLoadNonce = 0;

/**
 * Load a selected JS/TS config file.
 * TypeScript modules use native import when Node.js supports type stripping
 * and otherwise fall back to jiti. Other module formats use native import.
 */
export async function loadConfigFile(configPath: string): Promise<unknown> {
  const ext = path.extname(configPath);

  if (ext === '.ts' || ext === '.mts' || ext === '.cts') {
    // Use feature detection to decide the loading strategy (same as rsbuild).
    // process.features.typescript is available in Node.js >= 22.6.
    const useNative = Boolean(process.features.typescript);

    if (useNative) {
      const mod: Record<string, unknown> = await import(
        pathToFileURL(configPath).href
      );
      return mod.default ?? mod;
    }

    const jiti = await loadJiti(configPath);
    if (jiti) {
      const resolved = await jiti.import(configPath);
      return extractDefault(resolved);
    }

    throw new Error(
      `Failed to load TypeScript config file: ${configPath}\n` +
        `To load .ts/.mts/.cts config files, either:\n` +
        `  1. Use Node.js >= 22.6 (with native TypeScript support)\n` +
        `  2. Install jiti as a dependency: npm install -D jiti`,
    );
  }

  const mod: Record<string, unknown> = await import(
    pathToFileURL(configPath).href
  );
  return mod.default ?? mod;
}

/**
 * Load a config without reusing the config module from a previous reload.
 * TypeScript loading selects native stripping or jiti before evaluation so a
 * runtime exception from the config is propagated without executing it again.
 */
export async function loadConfigFileFresh(
  configPath: string,
): Promise<unknown> {
  const ext = path.extname(configPath);
  const requireFromConfig = createRequire(pathToFileURL(configPath));
  const evictCommonJSCache = (): void => {
    try {
      Reflect.deleteProperty(
        requireFromConfig.cache,
        requireFromConfig.resolve(configPath),
      );
    } catch {
      // ESM-only configs are not present in the CommonJS module cache.
    }
  };

  evictCommonJSCache();
  if (
    (ext === '.ts' || ext === '.mts' || ext === '.cts') &&
    !process.features.typescript
  ) {
    return loadConfigFile(configPath);
  }
  return importConfigFresh(configPath);
}

async function importConfigFresh(configPath: string): Promise<unknown> {
  const url = pathToFileURL(configPath);
  url.searchParams.set('rslint', String(freshConfigLoadNonce++));
  const mod: Record<string, unknown> = await import(url.href);
  return mod.default ?? mod;
}

/**
 * Try to load jiti (optional peer dependency).
 */
async function loadJiti(configPath: string): Promise<{
  import: (path: string) => Promise<unknown>;
} | null> {
  try {
    const { createJiti } = await import('jiti');
    return createJiti(path.dirname(configPath), { interopDefault: true });
  } catch {
    return null;
  }
}

function extractDefault(mod: unknown): unknown {
  if (typeof mod === 'object' && mod !== null && 'default' in mod) {
    return mod.default;
  }
  return mod;
}
