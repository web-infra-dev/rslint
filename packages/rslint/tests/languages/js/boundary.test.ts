/**
 * Enforces the module boundary of `packages/rslint/src/languages/js`:
 * language modules must not import plugin host, config loader, IPC, or CLI
 * modules (the dependency is strictly one-way from eslint-plugin -> languages/js).
 */
import { readdirSync, readFileSync } from 'node:fs';
import { dirname, join, relative, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { describe, expect, test } from 'rstack/test';

const SRC_ROOT = resolve(
  dirname(fileURLToPath(import.meta.url)),
  '../../../src',
);
const LANG_JS_ROOT = resolve(SRC_ROOT, 'languages/js');

const FORBIDDEN_TOP_DIRS = new Set([
  'eslint-plugin',
  'config',
  'ipc',
  'cli',
  'service',
  'internal',
]);

function walkTsFiles(dir: string): string[] {
  const out: string[] = [];
  for (const entry of readdirSync(dir, { withFileTypes: true })) {
    const full = join(dir, entry.name);
    if (entry.isDirectory()) {
      out.push(...walkTsFiles(full));
    } else if (/\.(?:[cm]?ts|[cm]?js)$/.test(entry.name)) {
      out.push(full);
    }
  }
  return out;
}

describe('languages/js dependency boundary', () => {
  test('languages/js does not import host, config, ipc, or cli layers', () => {
    const violations: string[] = [];
    const importRe =
      /(?:import|export)\s+(?:type\s+)?(?:[\s\S]*?\s+from\s+)?['"]([^'"]+)['"]/g;

    for (const file of walkTsFiles(LANG_JS_ROOT)) {
      const text = readFileSync(file, 'utf8');
      for (const match of text.matchAll(importRe)) {
        const spec = match[1];
        if (!spec.startsWith('.')) continue;
        const resolved = resolve(dirname(file), spec);
        const relToSrc = relative(SRC_ROOT, resolved).replace(/\\/g, '/');
        const topDir = relToSrc.split('/')[0];
        if (FORBIDDEN_TOP_DIRS.has(topDir)) {
          violations.push(
            `${relative(SRC_ROOT, file)} imports forbidden layer ${spec} (-> ${relToSrc})`,
          );
        }
      }
    }

    expect(violations).toEqual([]);
  });
});
