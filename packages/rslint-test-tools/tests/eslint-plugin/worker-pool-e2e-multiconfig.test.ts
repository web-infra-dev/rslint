import { projectFrame } from '../languages/js/project-frame.js';
import { describe, test, expect } from 'rstack/test';
import { mkdtemp, readFile, writeFile } from 'node:fs/promises';
import { fingerprintConfigSource } from '../../../rslint/src/config/config-source.js';
import os from 'node:os';
import path from 'node:path';
import { finished } from 'node:stream/promises';

import { WorkerPool } from '../../../rslint/src/eslint-plugin/worker-pool.js';
import { SKIP_WIN32_NAPI_TEARDOWN } from './win32-napi-teardown.js';
import { cleanupTempDir } from '../helpers/cleanup-temp-dir.js';

/**
 * WorkerPool end-to-end — multi-config (monorepo) dispatch: a single
 * worker holding several configs routes each task to its own
 * configKey-bound plugin set (same-module/different-prefix AND fully
 * disjoint plugin sets), an unknown configKey surfaces a parseError
 * instead of silently empty-rules, and a rule's fix() throw is
 * forwarded through onLog (LSP-visible).
 */

// win32 teardown is gated by SKIP_WIN32_NAPI_TEARDOWN (see that file for the
// nodejs/node#34567 rationale); the flag is false so these run on win32 too.
describe.skipIf(SKIP_WIN32_NAPI_TEARDOWN && process.platform === 'win32')(
  'WorkerPool end-to-end with a local fixture plugin',
  () => {
    // Multi-config (monorepo) dispatch — a single worker holds TWO
    // configs under different directories with the SAME plugin module
    // under DIFFERENT prefixes (`pkgA` vs `pkgB`). Each task's `configKey`
    // selects which config's `LoadedPlugins` the worker uses to resolve
    // the rule. A bug that mixes them up would either return
    // "rule not found" for one prefix or silently route to the wrong
    // config's plugin instance — both visible as diagnostics that
    // never fire on the affected file.
    test('multi-config dispatch routes each file to its own configKey-bound plugins', async () => {
      const cfgADir = path.resolve(__dirname, 'fixtures', 'cfgA');
      const cfgBDir = path.resolve(__dirname, 'fixtures', 'cfgB');

      const pool = new WorkerPool({
        configs: [
          {
            configPath: path.join(cfgADir, 'rslint.config.mjs'),
            configDirectory: cfgADir,
          },
          {
            configPath: path.join(cfgBDir, 'rslint.config.mjs'),
            configDirectory: cfgBDir,
          },
        ],
        workerCount: 1, // single worker holds both configs, exercises the per-config map
      });
      await pool.init();

      // Same file source, different configKey + rule prefix:
      //   - File under cfgA → rule `pkgA/no-null` MUST fire
      //   - File under cfgB → rule `pkgB/no-null` MUST fire
      const NULL_SRC = 'const x = null;';
      const results = await pool.lintBatch([
        {
          filePath: 'a.ts',
          frame: projectFrame('fixture.ts', NULL_SRC),
          rules: { 'pkgA/no-null': { options: [] } },
          collectFixes: false,
          suggestionsMode: 'off',
          configKey: cfgADir,
        },
        {
          filePath: 'b.ts',
          frame: projectFrame('fixture.ts', NULL_SRC),
          rules: { 'pkgB/no-null': { options: [] } },
          collectFixes: false,
          suggestionsMode: 'off',
          configKey: cfgBDir,
        },
      ]);

      expect(results).toHaveLength(2);
      // File a (configKey=cfgA): pkgA/no-null fires.
      expect(results[0].parseError).toBeUndefined();
      expect(results[0].diagnostics).toHaveLength(1);
      expect(results[0].diagnostics[0].ruleName).toBe('pkgA/no-null');
      // File b (configKey=cfgB): pkgB/no-null fires.
      expect(results[1].parseError).toBeUndefined();
      expect(results[1].diagnostics).toHaveLength(1);
      expect(results[1].diagnostics[0].ruleName).toBe('pkgB/no-null');

      // Cross-confusion regression: a file under cfgA asking for
      // `pkgB/no-null` must NOT resolve — cfgA's LoadedPlugins doesn't
      // hold pkgB. A worker bug that "falls back" to the union of all
      // configs would produce a hit here.
      const cross = await pool.lintBatch([
        {
          filePath: 'cross.ts',
          frame: projectFrame('fixture.ts', NULL_SRC),
          rules: { 'pkgB/no-null': { options: [] } },
          collectFixes: false,
          suggestionsMode: 'off',
          configKey: cfgADir,
        },
      ]);
      expect(cross[0].parseError).toBeUndefined();
      expect(cross[0].diagnostics).toHaveLength(0);
      // ruleErrors is the strict signal — cfgA's plugin set doesn't
      // know about pkgB/no-null, so resolveRule returns null and the
      // rule resolver records it.
      expect(cross[0].ruleErrors?.some((e) => e.rule === 'pkgB/no-null')).toBe(
        true,
      );

      await pool.shutdown();
    });

    // Same monorepo-style dispatch as the cfgA/cfgB test above, but
    // BOTH dimensions diverge: cfgX exposes only `plugin-x` (module
    // `./plugin-x.mjs`) under prefix `px`, cfgY exposes only the
    // disjoint `plugin-y` module under prefix `py`. The two plugins
    // share zero identity — different module URL, different rule names,
    // different prefix. The earlier test guards same-module/different-
    // prefix; this one guards the harder claim that the worker's
    // per-config `loadedPluginsByDir` keeps two ENTIRELY DIFFERENT
    // plugin sets isolated, with no shared registry that could leak
    // rules from one config into the other's task.
    test('multi-config dispatch with disjoint plugin sets stays isolated', async () => {
      const cfgXDir = path.resolve(__dirname, 'fixtures', 'cfgX');
      const cfgYDir = path.resolve(__dirname, 'fixtures', 'cfgY');

      const pool = new WorkerPool({
        configs: [
          {
            configPath: path.join(cfgXDir, 'rslint.config.mjs'),
            configDirectory: cfgXDir,
          },
          {
            configPath: path.join(cfgYDir, 'rslint.config.mjs'),
            configDirectory: cfgYDir,
          },
        ],
        workerCount: 1, // single worker holds both → exercises per-config map
      });
      await pool.init();

      // Source mentions BOTH banned identifiers. The rule that fires
      // is determined purely by which plugin the file's configKey
      // routes to — `foo` should only flag under cfgX, `bar` only
      // under cfgY.
      const SRC = 'const foo = 1; const bar = 2;';

      const results = await pool.lintBatch([
        {
          filePath: 'x.ts',
          frame: projectFrame('fixture.ts', SRC),
          rules: { 'px/no-foo': { options: [] } },
          collectFixes: false,
          suggestionsMode: 'off',
          configKey: cfgXDir,
        },
        {
          filePath: 'y.ts',
          frame: projectFrame('fixture.ts', SRC),
          rules: { 'py/no-bar': { options: [] } },
          collectFixes: false,
          suggestionsMode: 'off',
          configKey: cfgYDir,
        },
      ]);

      expect(results).toHaveLength(2);

      // cfgX file: only `px/no-foo` fires, flagging `foo` exactly once.
      expect(results[0].parseError).toBeUndefined();
      expect(results[0].diagnostics).toHaveLength(1);
      expect(results[0].diagnostics[0].ruleName).toBe('px/no-foo');

      // cfgY file: only `py/no-bar` fires, flagging `bar` exactly once.
      expect(results[1].parseError).toBeUndefined();
      expect(results[1].diagnostics).toHaveLength(1);
      expect(results[1].diagnostics[0].ruleName).toBe('py/no-bar');

      // Cross-confusion both directions: requesting plugin Y's rule on
      // a cfgX file (or X's rule on a cfgY file) must NOT resolve.
      // resolveRule returning null surfaces as a ruleErrors entry; a
      // worker bug that merged the two LoadedPlugins would silently
      // produce diagnostics here instead.
      const cross = await pool.lintBatch([
        {
          filePath: 'cross-x-asks-y.ts',
          frame: projectFrame('fixture.ts', SRC),
          rules: { 'py/no-bar': { options: [] } },
          collectFixes: false,
          suggestionsMode: 'off',
          configKey: cfgXDir,
        },
        {
          filePath: 'cross-y-asks-x.ts',
          frame: projectFrame('fixture.ts', SRC),
          rules: { 'px/no-foo': { options: [] } },
          collectFixes: false,
          suggestionsMode: 'off',
          configKey: cfgYDir,
        },
      ]);

      expect(cross[0].diagnostics).toHaveLength(0);
      expect(cross[0].ruleErrors?.some((e) => e.rule === 'py/no-bar')).toBe(
        true,
      );
      expect(cross[1].diagnostics).toHaveLength(0);
      expect(cross[1].ruleErrors?.some((e) => e.rule === 'px/no-foo')).toBe(
        true,
      );

      await pool.shutdown();
    });

    // Unknown configKey on the wire is treated as an internal-invariant
    // violation: the host contract guarantees every configKey was declared
    // in WorkerPoolOptions.configs[]. Silently linting with empty rules
    // would mask the bug — the worker emits a parseError pointing at the
    // missing key so the host can surface it.
    test('unknown configKey produces parseError, not silent empty-rules', async () => {
      const cfgADir = path.resolve(__dirname, 'fixtures', 'cfgA');

      const pool = new WorkerPool({
        configs: [
          {
            configPath: path.join(cfgADir, 'rslint.config.mjs'),
            configDirectory: cfgADir,
          },
        ],
        workerCount: 1,
      });
      await pool.init();

      const bogusKey = '/not/in/worker/configs';
      const results = await pool.lintBatch([
        {
          filePath: 'rogue.ts',
          frame: projectFrame('fixture.ts', 'const x = null;'),
          rules: { 'pkgA/no-null': { options: [] } },
          collectFixes: false,
          suggestionsMode: 'off',
          configKey: bogusKey,
        },
      ]);

      expect(results).toHaveLength(1);
      expect(results[0].diagnostics).toHaveLength(0);
      expect(results[0].parseError).toBeDefined();
      // The error message must name BOTH the rogue key and the set of
      // configured directories so an operator can tell whether the host
      // sent the wrong key or the worker was built with the wrong set.
      expect(results[0].parseError).toMatch(/configKey/);
      expect(results[0].parseError).toContain(bogusKey);
      expect(results[0].parseError).toContain(cfgADir);

      await pool.shutdown();
    });

    // R4: rule-side warnings (listener throw, fix() throw, suggest fix
    // throw, invalid fix return) used to go through `process.stderr.write`
    // directly. Under LSP that lands in VS Code's hidden "Window"
    // channel — invisible to a user trying to debug a misbehaving
    // plugin. After R4, the runner uses `console.error`; WorkerPool captures
    // the worker's stderr and forwards it through `onLog` to the host's
    // user-visible log channel.
    //
    // This test pins the wire path end-to-end: a fixture rule whose
    // fix() throws → onLog sees the forwarded error string. Pre-fix,
    // the rule's stderr never reached `onLog`.
    test('R4: rule fix() throw is forwarded through onLog (LSP-visible)', async () => {
      // Write a tiny fixture plugin + config that always errors in fix().
      const fxDir = await mkdtemp(path.join(os.tmpdir(), 'rslint-r4-log-'));
      const pluginPath = path.join(fxDir, '_r4-bad-fix-plugin.mjs');
      const cfgPath = path.join(fxDir, '_r4-bad-fix.config.mjs');
      await writeFile(
        pluginPath,
        `export default {
  meta: { name: 'r4', version: '0.0.0' },
  rules: {
    'bad-fix': {
      meta: { type: 'problem', fixable: 'code', schema: [] },
      create(ctx) {
        return {
          Identifier(node) {
            ctx.report({
              node,
              message: 'bad',
              // Throw inside fix(). diagnostic-builder must swallow
              // it (drop the fix, keep the diagnostic) and write a
              // helpful log line that R4 now routes through
              // console.error → parentPort.
              fix: () => { throw new Error('R4_FIX_BOOM'); },
            });
          },
        };
      },
    },
  },
};
`,
        'utf8',
      );
      await writeFile(
        cfgPath,
        `import p from './_r4-bad-fix-plugin.mjs';
export default [{ plugins: { r4: p } }];
`,
        'utf8',
      );

      let errorText = '';
      let matchedSource: string | undefined;
      const pool = new WorkerPool({
        configs: [{ configPath: cfgPath, configDirectory: fxDir }],
        workerCount: 1,
        onLog: (rec) => {
          if (rec.level !== 'error') return;
          errorText += rec.text;
          if (
            matchedSource === undefined &&
            /r4\/bad-fix.*fix\(\) threw.*R4_FIX_BOOM/.test(errorText)
          ) {
            matchedSource = rec.source;
          }
        },
      });

      try {
        await pool.init();
        // Register the terminal stream barrier before asking the worker to
        // emit. If forwarding regresses, shutdown still ends/closes stderr;
        // the subsequent synchronous marker assertion then fails instead of
        // awaiting a semantic promise forever.
        // eslint-disable-next-line @typescript-eslint/no-explicit-any
        const workerStderr = (pool as any).workers[0]?.worker.stderr;
        expect(workerStderr).toBeDefined();
        const stderrDrained = finished(workerStderr);
        // Mark an early stream failure as handled immediately; awaiting the
        // original promise below still fails the test with the exact error.
        void stderrDrained.catch(() => undefined);
        await pool.lintBatch([
          {
            filePath: 't.ts',
            frame: projectFrame('fixture.ts', 'const trigger = 1;'),
            rules: { 'r4/bad-fix': { options: [] } },
            collectFixes: true,
            suggestionsMode: 'off',
            configKey: fxDir,
          },
        ]);

        // The forwarded error log rides the worker's stderr STREAM
        // (spawnWorker wires `stderr.on('data')` to onLog), delivered
        // INDEPENDENTLY of the `result` message that resolves lintBatch
        // above: two separate async channels with no ordering guarantee,
        // so the log chunk can still be in flight when the await settles
        // (reliably so on Windows, where pipe scheduling differs from
        // Linux). Drive the worker to exit first — shutdown() posts
        // {kind:'shutdown'} → parentPort.close() → stderr EOF →
        // flushOnEnd, forcing every buffered chunk out regardless of pipe
        // buffering. Stream termination is the fail-fast observation
        // boundary; marker presence remains the semantic success condition.
        await pool.shutdown();
        await stderrDrained;
        expect(errorText).toMatch(/r4\/bad-fix.*fix\(\) threw.*R4_FIX_BOOM/);
        // Source must be 'plugin' (runner-side console.error from
        // diagnostic-builder running inside the worker, forwarded through
        // the worker's captured stderr stream).
        expect(matchedSource).toBe('plugin');
      } finally {
        // Idempotent (this.closed guard) — the in-body shutdown already
        // ran on the happy path; this also covers an early throw before it.
        await pool.shutdown();
        await cleanupTempDir(fxDir);
      }
    });

    test('multi-config expansion workers lazily load only dispatched configs while keeping warmup eager and fingerprint checks intact', async () => {
      const root = await mkdtemp(path.join(os.tmpdir(), 'rslint-lazy-expand-'));
      const dirA = path.join(root, 'pkgA');
      const dirB = path.join(root, 'pkgB');
      const logA = path.join(root, 'loads-a.txt');
      const logB = path.join(root, 'loads-b.txt');
      const { mkdirSync } = await import('node:fs');
      mkdirSync(dirA);
      mkdirSync(dirB);
      const cfgA = path.join(dirA, 'rslint.config.mjs');
      const cfgB = path.join(dirB, 'rslint.config.mjs');

      await writeFile(
        cfgA,
        `import fs from 'node:fs';
fs.appendFileSync(${JSON.stringify(logA)}, '1\\n');
export default [{
  plugins: {
    pa: {
      rules: {
        flag: {
          create(ctx) {
            return {
              Program(node) {
                ctx.report({ node, message: 'from-A' });
              },
            };
          },
        },
      },
    },
  },
}];
`,
        'utf8',
      );
      await writeFile(
        cfgB,
        `import fs from 'node:fs';
fs.appendFileSync(${JSON.stringify(logB)}, '1\\n');
export default [{
  plugins: {
    pb: {
      rules: {
        flag: {
          create(ctx) {
            return {
              Program(node) {
                ctx.report({ node, message: 'from-B' });
              },
            };
          },
        },
      },
    },
  },
}];
`,
        'utf8',
      );
      const fpA = fingerprintConfigSource(await readFile(cfgA));
      const fpB = fingerprintConfigSource(await readFile(cfgB));

      const pool = new WorkerPool({
        configs: [
          { configPath: cfgA, configDirectory: dirA, sourceFingerprint: fpA },
          { configPath: cfgB, configDirectory: dirB, sourceFingerprint: fpB },
        ],
        workerCount: 3,
        warmupWorkerCount: 1,
      });
      try {
        await pool.init();
        // Warmup worker #0 eagerly loaded BOTH configs.
        const initLoadsA = (await readFile(logA, 'utf8'))
          .trim()
          .split('\n').length;
        const initLoadsB = (await readFile(logB, 'utf8'))
          .trim()
          .split('\n').length;
        expect(initLoadsA).toBe(1);
        expect(initLoadsB).toBe(1);

        // Dispatch enough cfgA tasks to spawn expansion workers #1 and #2.
        const frame = projectFrame('a.ts', 'const a = 1;');
        const results = await pool.lintBatch(
          Array.from({ length: 12 }, (_, i) => ({
            filePath: `a${i}.ts`,
            frame,
            rules: { 'pa/flag': { options: [] } },
            collectFixes: false,
            suggestionsMode: 'off' as const,
            configKey: dirA,
          })),
        );
        await Promise.all([...(pool as any).startingWorkers]);
        expect((pool as any).workers).toHaveLength(3);
        for (const r of results) {
          expect(r.parseError).toBeUndefined();
          expect(r.diagnostics[0]?.message).toBe('from-A');
        }
        // Expansion workers must NEVER have imported unused cfgB!
        const afterLoadsB = (await readFile(logB, 'utf8'))
          .trim()
          .split('\n').length;
        expect(afterLoadsB).toBe(1);
      } finally {
        await pool.shutdown();
        await cleanupTempDir(root);
      }
    });

    test('lazy config import on expansion worker runs under workerInitTimeoutMs rather than taskTimeoutMs', async () => {
      const root = await mkdtemp(
        path.join(os.tmpdir(), 'rslint-lazy-init-timeout-'),
      );
      const dirA = path.join(root, 'pkgA');
      const dirB = path.join(root, 'pkgB');
      const logB = path.join(root, 'loads-b.txt');
      const { mkdirSync } = await import('node:fs');
      mkdirSync(dirA);
      mkdirSync(dirB);
      const cfgA = path.join(dirA, 'rslint.config.mjs');
      const cfgB = path.join(dirB, 'rslint.config.mjs');

      // cfgA has a short busy rule (~120ms, safely under 250ms taskTimeoutMs) so
      // warmup worker #0 stays occupied while cfgB is routed to expansion worker #1.
      await writeFile(
        cfgA,
        `export default [{
  plugins: {
    pa: {
      rules: {
        hold: {
          create(ctx) {
            return {
              Program(node) {
                const until = Date.now() + 120;
                while (Date.now() < until) {}
                ctx.report({ node, message: 'from-A' });
              },
            };
          },
        },
      },
    },
  },
}];
`,
        'utf8',
      );
      // cfgB takes 700ms to import (> 250ms taskTimeoutMs, < 5000ms workerInitTimeoutMs).
      await writeFile(
        cfgB,
        `import fs from 'node:fs';
await new Promise((r) => setTimeout(r, 700));
fs.appendFileSync(${JSON.stringify(logB)}, '1\\n');
export default [{
  plugins: {
    pb: {
      rules: {
        flag: {
          create(ctx) {
            return {
              Program(node) {
                ctx.report({ node, message: 'from-B' });
              },
            };
          },
        },
      },
    },
  },
}];
`,
        'utf8',
      );
      const fpA = fingerprintConfigSource(await readFile(cfgA));
      const fpB = fingerprintConfigSource(await readFile(cfgB));

      const pool = new WorkerPool({
        configs: [
          { configPath: cfgA, configDirectory: dirA, sourceFingerprint: fpA },
          { configPath: cfgB, configDirectory: dirB, sourceFingerprint: fpB },
        ],
        workerCount: 2,
        warmupWorkerCount: 1,
        workerInitTimeoutMs: 5_000,
        taskTimeoutMs: 250,
      });
      try {
        await pool.init();
        // Warmup worker #0 loaded cfgB once at init.
        expect((await readFile(logB, 'utf8')).trim().split('\n')).toHaveLength(
          1,
        );

        // First spawn expansion worker #1 with cfgA tasks only (so #1 has NOT loaded cfgB).
        const frame = projectFrame('a.ts', 'const a = 1;');
        const warmupBatch = await pool.lintBatch([
          {
            filePath: 'a1.ts',
            frame,
            rules: { 'pa/hold': { options: [] } },
            collectFixes: false,
            suggestionsMode: 'off',
            configKey: dirA,
          },
          {
            filePath: 'a2.ts',
            frame,
            rules: { 'pa/hold': { options: [] } },
            collectFixes: false,
            suggestionsMode: 'off',
            configKey: dirA,
          },
        ]);
        await Promise.all([...(pool as any).startingWorkers]);
        expect((pool as any).workers).toHaveLength(2);
        for (const r of warmupBatch) {
          expect(r.parseError).toBeUndefined();
        }
        // Expansion worker #1 still hasn't loaded cfgB.
        expect((await readFile(logB, 'utf8')).trim().split('\n')).toHaveLength(
          1,
        );

        // Now dispatch cfgA (to occupy worker #0 for ~120ms) + two cfgB tasks
        // so at least one cfgB task MUST run on lazy expansion worker #1 and
        // trigger the 700ms lazy import under workerInitTimeoutMs (5000ms), NOT
        // taskTimeoutMs (250ms).
        const mixed = await pool.lintBatch([
          {
            filePath: 'hold.ts',
            frame,
            rules: { 'pa/hold': { options: [] } },
            collectFixes: false,
            suggestionsMode: 'off',
            configKey: dirA,
          },
          {
            filePath: 'b1.ts',
            frame,
            rules: { 'pb/flag': { options: [] } },
            collectFixes: false,
            suggestionsMode: 'off',
            configKey: dirB,
          },
          {
            filePath: 'b2.ts',
            frame,
            rules: { 'pb/flag': { options: [] } },
            collectFixes: false,
            suggestionsMode: 'off',
            configKey: dirB,
          },
        ]);
        for (const r of mixed) {
          expect(r.parseError).toBeUndefined();
        }
        expect(mixed[1].diagnostics[0]?.message).toBe('from-B');
        expect(mixed[2].diagnostics[0]?.message).toBe('from-B');
        // Expansion worker #1 lazily imported cfgB (total loads = 2).
        expect((await readFile(logB, 'utf8')).trim().split('\n')).toHaveLength(
          2,
        );
      } finally {
        await pool.shutdown();
        await cleanupTempDir(root);
      }
    });
  },
);
