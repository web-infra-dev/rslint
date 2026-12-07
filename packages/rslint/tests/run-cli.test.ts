import { spawn, spawnSync } from 'node:child_process';
import { once } from 'node:events';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { PassThrough } from 'node:stream';
import { fileURLToPath } from 'node:url';
import { gunzipSync } from 'node:zlib';
import { describe, expect, test } from 'rstack/test';
import { runCLI } from '../src/index.js';
import { runEngine } from '../src/cli/engine.js';
import { resolveRslintBinary } from '../src/internal/resolve-binary.js';
import { cleanupTempDir } from './cleanup-temp-dir.js';

describe('runCLI', () => {
  test('is exported from the package root', () => {
    expect(typeof runCLI).toBe('function');
  });

  test('releases its Go child when JavaScript exits during config loading', async () => {
    const cwd = fs.mkdtempSync(path.join(os.tmpdir(), 'rslint-exit-'));
    try {
      fs.writeFileSync(path.join(cwd, 'input.ts'), 'debugger;\n');
      fs.writeFileSync(
        path.join(cwd, 'rslint.config.mjs'),
        'process.exit(17); export default [];',
      );
      const bin = fileURLToPath(new URL('../bin/rslint.js', import.meta.url));
      // spawnSync also waits for inherited output pipes to close, so a Go
      // child left running after Node exits would time out here.
      const result = spawnSync(process.execPath, [bin, 'input.ts'], {
        cwd,
        encoding: 'utf8',
        timeout: 30_000,
        killSignal: 'SIGKILL',
      });
      expect(result.error).toBeUndefined();
      expect(result.status).toBe(17);
      expect(result.stdout).toBe('');
      expect(result.stderr).toBe('');
    } finally {
      await cleanupTempDir(cwd);
    }
  }, 300_000);

  test.each<NodeJS.Signals>(
    process.platform === 'win32' ? ['SIGINT'] : ['SIGHUP', 'SIGINT', 'SIGTERM'],
  )(
    'exits on %s and releases its Go child while stdout stays paused',
    async (terminationSignal) => {
      const cwd = fs.mkdtempSync(path.join(os.tmpdir(), 'rslint-interrupt-'));
      try {
        fs.writeFileSync(path.join(cwd, 'input.ts'), 'debugger;\n');
        // One row is larger than the OS pipe, so reading its first byte leaves
        // a real report write outstanding.
        fs.writeFileSync(
          path.join(cwd, 'rslint.config.mjs'),
          `export default [{ rules: { 'no-restricted-syntax': ['warn', {
          selector: 'DebuggerStatement', message: 'x'.repeat(4 * 1024 * 1024),
        }] } }];`,
        );
        const bin = fileURLToPath(new URL('../bin/rslint.js', import.meta.url));
        const child = spawn(
          process.execPath,
          [bin, '--format=jsonline', '--cpuprof=cpu.prof', 'input.ts'],
          {
            cwd,
            stdio: ['ignore', 'pipe', 'pipe'],
          },
        );
        const signal = AbortSignal.timeout(30_000);
        try {
          await once(child.stdout, 'readable', { signal });
          expect(child.stdout.read(1)?.toString()).toBe('{');
          child.stdout.on('readable', () => undefined); // Keep the pipe paused on host exit.
          // Go inherits stderr. Its EOF also proves that the child has released
          // its handles when only Node, not the foreground group, is signalled.
          const done = Promise.all([
            once(child, 'exit', { signal }),
            once(child.stderr, 'end', { signal }),
          ]);
          child.stderr.resume();
          child.kill(terminationSignal);
          const [exit] = await done;
          expect(exit).toEqual([null, terminationSignal]);
          // Windows child.kill() forcibly terminates Node and can kill its
          // entire job. On POSIX only Node is signalled, so Go can flush on EOF.
          if (process.platform !== 'win32') {
            const profile = fs.readFileSync(path.join(cwd, 'cpu.prof'));
            expect(gunzipSync(profile).length).toBeGreaterThan(0);
          }
        } finally {
          child.stdout.destroy();
          if (child.exitCode === null && child.signalCode === null) {
            const stopped = once(child, 'exit');
            child.kill('SIGKILL');
            await stopped;
          }
        }
      } finally {
        await cleanupTempDir(cwd);
      }
    },
    300_000,
  );

  test('propagates --singleThreaded parsed by Go back to Node plugin host', async () => {
    const cwd = fs.mkdtempSync(path.join(os.tmpdir(), 'rslint-single-thread-'));
    try {
      fs.writeFileSync(path.join(cwd, 'input.ts'), 'const x = 1;\n');
      fs.writeFileSync(
        path.join(cwd, 'rslint.config.mjs'),
        `export default [{
          plugins: { local: { rules: { noop: { create() { return {}; } } } } },
          rules: { 'local/noop': 'error' },
        }];`,
      );
      let observedSingleThreaded: boolean | undefined;
      let shutdownCalls = 0;
      const exitCode = await runEngine({
        binPath: resolveRslintBinary(),
        goArgs: ['--cli', 'input.ts', '--singleThreaded'],
        cwd,
        stdout: new PassThrough(),
        stderr: new PassThrough(),
        createPluginLintHost: async (_configs, _onLog, singleThreaded) => {
          observedSingleThreaded = singleThreaded;
          return {
            async lint(req: { files?: Array<{ path: string }> }) {
              return {
                results: (req.files ?? []).map((file) => ({
                  filePath: file.path,
                  diagnostics: [],
                })),
              };
            },
            async shutdown() {
              shutdownCalls++;
            },
          };
        },
      });
      expect(exitCode).toBe(0);
      expect(observedSingleThreaded).toBe(true);
      expect(shutdownCalls).toBe(1);
    } finally {
      await cleanupTempDir(cwd);
    }
  });

  test('validates flags and --config in Go with clean stderr and help priority', async () => {
    const cwd = fs.mkdtempSync(path.join(os.tmpdir(), 'rslint-cli-flags-'));
    const bin = fileURLToPath(new URL('../bin/rslint.js', import.meta.url));
    try {
      const dirAsConfig = path.join(cwd, 'config-dir');
      fs.mkdirSync(dirAsConfig);

      const helpWithMissingConfig = spawnSync(
        process.execPath,
        [bin, '--help', '--config', 'missing.json'],
        { cwd, encoding: 'utf8', timeout: 30_000 },
      );
      expect(helpWithMissingConfig.status).toBe(0);
      expect(helpWithMissingConfig.stderr).toContain('Usage:');
      expect(helpWithMissingConfig.stderr).not.toContain(
        'config file not found',
      );

      const badFormat = spawnSync(
        process.execPath,
        [bin, '--format', 'stylish'],
        { cwd, encoding: 'utf8', timeout: 30_000 },
      );
      expect(badFormat.status).toBe(2);
      expect(badFormat.stderr).toContain('invalid output format "stylish"');
      expect(badFormat.stderr).not.toContain('init failed');

      const dirConfig = spawnSync(
        process.execPath,
        [bin, '--config', dirAsConfig],
        { cwd, encoding: 'utf8', timeout: 30_000 },
      );
      expect(dirConfig.status).toBe(1);
      expect(dirConfig.stderr).toContain('is a directory');

      // Passing --api or --lsp to the CLI wrapper must fail as an unknown CLI
      // flag rather than hijacking the Go binary into API/LSP server mode.
      for (const modeFlag of ['--api', '--lsp']) {
        const result = spawnSync(process.execPath, [bin, modeFlag], {
          cwd,
          encoding: 'utf8',
          timeout: 30_000,
        });
        expect(result.status).toBe(2);
        expect(result.stderr).not.toContain('init failed');
      }

      // Attached `-cPATH` shorthand and help/init priority over typed flag errors.
      fs.writeFileSync(
        path.join(cwd, 'custom.mjs'),
        'export default [{ rules: { "no-debugger": "error" } }];\n',
      );
      fs.writeFileSync(path.join(cwd, 'clean.js'), 'const ok = 1;\n');
      const attachedShort = spawnSync(
        process.execPath,
        [bin, '-c./custom.mjs', 'clean.js'],
        { cwd, encoding: 'utf8', timeout: 30_000 },
      );
      expect(attachedShort.status, attachedShort.stderr).toBe(0);

      const helpWithBadInit = spawnSync(
        process.execPath,
        [bin, '--help', '--init=maybe'],
        { cwd, encoding: 'utf8', timeout: 30_000 },
      );
      expect(helpWithBadInit.status, helpWithBadInit.stderr).toBe(0);
      expect(helpWithBadInit.stderr).toContain('Usage:');

      const initDir = path.join(cwd, 'init-priority');
      fs.mkdirSync(initDir);
      const initWithBadMaxWarnings = spawnSync(
        process.execPath,
        [bin, '--init', '--max-warnings=oops'],
        { cwd: initDir, encoding: 'utf8', timeout: 30_000 },
      );
      expect(initWithBadMaxWarnings.status, initWithBadMaxWarnings.stderr).toBe(
        0,
      );
      expect(fs.existsSync(path.join(initDir, 'rslint.config.mjs'))).toBe(true);
    } finally {
      await cleanupTempDir(cwd);
    }
  });

  test('runCLI captures invocation cwd synchronously before process.chdir', async () => {
    const root = fs.mkdtempSync(path.join(os.tmpdir(), 'rslint-chdir-'));
    const dirA = path.join(root, 'a');
    const dirB = path.join(root, 'b');
    const origCwd = process.cwd();
    const origExitCode = process.exitCode;
    try {
      for (const dir of [dirA, dirB]) {
        fs.mkdirSync(dir);
        fs.writeFileSync(
          path.join(dir, 'rslint.config.mjs'),
          'export default [{ rules: { "no-var": "error" } }];\n',
        );
        fs.writeFileSync(path.join(dir, 'input.js'), 'var value = 1;\n');
      }
      process.chdir(dirA);
      const pending = runCLI({
        argv: ['node', 'rslint', '--fix', 'input.js'],
      });
      process.chdir(dirB);
      await pending;
      expect(process.exitCode).toBe(0);
      expect(fs.readFileSync(path.join(dirA, 'input.js'), 'utf8')).toBe(
        'let value = 1;\n',
      );
      expect(fs.readFileSync(path.join(dirB, 'input.js'), 'utf8')).toBe(
        'var value = 1;\n',
      );
    } finally {
      process.chdir(origCwd);
      process.exitCode = origExitCode;
      await cleanupTempDir(root);
    }
  });

  test.skipIf(process.platform === 'win32')(
    'resolves -c against physical invocation cwd when $PWD is a symlink',
    async () => {
      const root = fs.mkdtempSync(path.join(os.tmpdir(), 'rslint-symlink-c-'));
      const bin = fileURLToPath(new URL('../bin/rslint.js', import.meta.url));
      try {
        const physicalParent = path.join(root, 'physical');
        const physicalApp = path.join(physicalParent, 'app');
        const logicalParent = path.join(root, 'logical');
        const logicalApp = path.join(logicalParent, 'app');
        fs.mkdirSync(physicalApp, { recursive: true });
        fs.mkdirSync(logicalParent, { recursive: true });
        fs.symlinkSync(physicalApp, logicalApp);
        fs.writeFileSync(
          path.join(physicalParent, 'custom.mjs'),
          'export default [{ rules: { "no-debugger": "error" } }];\n',
        );
        fs.writeFileSync(
          path.join(logicalParent, 'custom.mjs'),
          'export default [{ rules: { "no-debugger": "off" } }];\n',
        );
        fs.writeFileSync(path.join(physicalApp, 'input.js'), 'debugger;\n');

        const result = spawnSync(
          process.execPath,
          [bin, '-c', '../custom.mjs', 'input.js'],
          {
            cwd: logicalApp,
            env: { ...process.env, PWD: logicalApp },
            encoding: 'utf8',
            timeout: 30_000,
          },
        );
        expect(result.status, result.stderr).toBe(1);
        expect(result.stdout).toContain('no-debugger');
        expect(result.stdout).toContain('input.js');
      } finally {
        await cleanupTempDir(root);
      }
    },
  );

  test('preserves empty --timing= and --config= values and allows IPC init.format to override argv format', async () => {
    const cwd = fs.mkdtempSync(path.join(os.tmpdir(), 'rslint-empty-flags-'));
    const bin = fileURLToPath(new URL('../bin/rslint.js', import.meta.url));
    try {
      fs.writeFileSync(
        path.join(cwd, 'rslint.config.mjs'),
        'export default [{ rules: { "no-debugger": "error" } }];\n',
      );
      fs.writeFileSync(path.join(cwd, 'input.js'), 'debugger;\n');

      for (const flag of ['--timing=', '--config=']) {
        const result = spawnSync(process.execPath, [bin, flag, 'input.js'], {
          cwd,
          encoding: 'utf8',
          timeout: 30_000,
        });
        expect(result.status, `${flag}: ${result.stderr}`).toBe(1);
        expect(result.stdout).toContain('no-debugger');
        expect(result.stderr).toBe('');
      }

      // IPC host startup format overrides an invalid argv format before
      // format validation runs on both the explicit `--cli` and default IPC
      // entries, while invalid formats without an override still fail with exit 2.
      for (const goArgs of [
        ['--cli', '--format=stylish', 'input.js'],
        ['--format=stylish', 'input.js'],
      ]) {
        const stdout = new PassThrough();
        const stderr = new PassThrough();
        let out = '';
        let err = '';
        stdout.on('data', (chunk) => {
          out += String(chunk);
        });
        stderr.on('data', (chunk) => {
          err += String(chunk);
        });
        const exitCode = await runEngine({
          binPath: resolveRslintBinary(),
          goArgs,
          cwd,
          stdout,
          stderr,
          extraInit: { format: 'jsonline' },
        });
        expect(exitCode, `${goArgs.join(' ')}: ${err}`).toBe(1);
        const lines = out
          .trim()
          .split('\n')
          .filter((line) => line.length > 0);
        expect(lines.length).toBeGreaterThan(0);
        const parsed = JSON.parse(lines[0]) as { ruleName?: string };
        expect(parsed.ruleName).toBe('no-debugger');

        const badStdout = new PassThrough();
        const badStderr = new PassThrough();
        let badOut = '';
        let badErr = '';
        badStdout.on('data', (chunk) => {
          badOut += String(chunk);
        });
        badStderr.on('data', (chunk) => {
          badErr += String(chunk);
        });
        const badExit = await runEngine({
          binPath: resolveRslintBinary(),
          goArgs,
          cwd,
          stdout: badStdout,
          stderr: badStderr,
        });
        expect(badExit, `${goArgs.join(' ')} without override`).toBe(2);
        expect(badOut).toBe('');
        expect(badErr).toBe('');
      }
    } finally {
      await cleanupTempDir(cwd);
    }
  });
});
