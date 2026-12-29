import { Rslint } from '@rslint/core';
import { describe, test, expect } from 'rstack/test';
import { spawn } from 'node:child_process';
import { mkdtemp, mkdir, writeFile } from 'node:fs/promises';
import path from 'node:path';
import os from 'node:os';
import { pathToFileURL } from 'node:url';
import { cleanupTempDir } from '../cli/js-config/helpers.js';

const eslintPluginFixturesDir = path.resolve(import.meta.dirname, 'fixtures');
// These fixtures prove that the public API lets Node exit. Success is the
// validated close event; this only releases a process still alive after 30m.
const EXIT_FIXTURE_DEAD_PROCESS_WATCHDOG_MS = 30 * 60_000;
const EXIT_FIXTURE_OUTER_DEADLOCK_SENTINEL_MS = 35 * 60_000;
const EXIT_FIXTURE_OUTPUT_LIMIT_BYTES = 1024 * 1024;

async function runExitFixture(scriptName, successMarker) {
  const script = path.resolve(import.meta.dirname, '../fixtures', scriptName);
  const child = spawn(process.execPath, [script], {
    cwd: path.resolve(import.meta.dirname, '../..'),
    stdio: ['ignore', 'pipe', 'pipe'],
  });
  const stdoutChunks = [];
  const stderrChunks = [];
  let spawnError;
  let timedOut = false;
  let outputBytes = 0;
  let outputOverflow = false;

  child.stdout.on('data', (chunk) => {
    outputBytes += chunk.length;
    if (outputBytes > EXIT_FIXTURE_OUTPUT_LIMIT_BYTES) {
      outputOverflow = true;
      child.kill('SIGKILL');
      return;
    }
    stdoutChunks.push(chunk);
  });
  child.stderr.on('data', (chunk) => {
    outputBytes += chunk.length;
    if (outputBytes > EXIT_FIXTURE_OUTPUT_LIMIT_BYTES) {
      outputOverflow = true;
      child.kill('SIGKILL');
      return;
    }
    stderrChunks.push(chunk);
  });
  child.on('error', (error) => {
    spawnError = error;
  });

  const timer = setTimeout(() => {
    timedOut = true;
    child.kill('SIGKILL');
  }, EXIT_FIXTURE_DEAD_PROCESS_WATCHDOG_MS);
  timer.unref();

  const { code, signal } = await new Promise((resolve) => {
    child.on('close', (code, signal) => {
      resolve({ code, signal });
    });
  });
  clearTimeout(timer);
  const stdout = Buffer.concat(stdoutChunks).toString('utf8');
  const stderr = Buffer.concat(stderrChunks).toString('utf8');

  const details =
    `fixture=${scriptName}, code=${String(code)}, signal=${String(signal)}, ` +
    `timedOut=${String(timedOut)}, outputOverflow=${String(outputOverflow)}, ` +
    `spawnError=${String(spawnError)}\n` +
    `stdout:\n${stdout}\nstderr:\n${stderr}`;
  expect(timedOut, details).toBe(false);
  expect(outputOverflow, details).toBe(false);
  expect(spawnError, details).toBeUndefined();
  expect(signal, details).toBeNull();
  expect(code, details).toBe(0);
  expect(stdout.trim(), details).toBe(successMarker);
  expect(stderr.trim(), details).toBe('');
  expect(
    `${stdout}\n${stderr}`,
    `fixture emitted an abnormal worker marker\n${details}`,
  ).not.toMatch(
    /CLOSE_GATE_LEAKED|task_timeout|worker_crashed|timed out after|EXPECTED-NATIVE-ABORT/,
  );
}

describe('Rslint community plugin API', () => {
  test('typed lintText reads overlay syntax and refreshed dependency generations', async () => {
    const tmp = await mkdtemp(path.join(os.tmpdir(), 'rslint-api-typed-'));
    let rslint;
    try {
      const pluginUrl = pathToFileURL(
        path.join(eslintPluginFixturesDir, 'typed-plugin.mjs'),
      ).href;
      await writeFile(
        path.join(tmp, 'rslint.config.mjs'),
        `import typed from ${JSON.stringify(pluginUrl)};
export default [{ files: ['**/*.ts'], languageOptions: { parserOptions: { project: ['./tsconfig.json'] } }, plugins: { typed }, rules: { 'typed/value': 'error' } }];`,
      );
      await writeFile(
        path.join(tmp, 'tsconfig.json'),
        JSON.stringify({
          compilerOptions: { strict: true, module: 'ESNext', target: 'ES2020' },
          include: ['*.ts'],
        }),
      );
      await writeFile(path.join(tmp, 'index.ts'), 'export {};');
      const dependency = path.join(tmp, 'dependency.ts');
      await writeFile(dependency, 'export const value: string = "first";');
      rslint = new Rslint({ cwd: tmp });
      const source = 'import { value } from "./dependency";\nvalue;\n';
      const first = await rslint.lintText(source, { filePath: 'index.ts' });
      expect(first[0].messages.map((message) => message.message)).toEqual([
        'string',
      ]);
      await writeFile(dependency, 'export const value: number = 42;');
      const second = await rslint.lintText(source, { filePath: 'index.ts' });
      expect(second[0].messages.map((message) => message.message)).toEqual([
        'number',
      ]);
    } finally {
      await rslint?.close();
      await cleanupTempDir(tmp);
    }
  });

  test('lintText runs a local community plugin Program listener and returns its fix output', async () => {
    const tmp = await mkdtemp(path.join(os.tmpdir(), 'rslint-api-plugin-'));
    let rslint;
    try {
      const pluginUrl = pathToFileURL(
        path.join(eslintPluginFixturesDir, 'local-plugin.mjs'),
      ).href;
      await writeFile(
        path.join(tmp, 'rslint.config.mjs'),
        [
          `import local from ${JSON.stringify(pluginUrl)};`,
          'export default [{',
          '  plugins: { local },',
          '  rules: {',
          "    'local/program-listener': 'error',",
          "    'local/prefer-array-some': 'error',",
          '  },',
          '}];',
          '',
        ].join('\n'),
      );

      rslint = new Rslint({ cwd: tmp, fix: true });
      const [result] = await rslint.lintText(
        'const found = [1].filter(Boolean);\n',
        { filePath: 'probe.ts' },
      );
      expect(result.messages.map((message) => message.ruleId)).toEqual([
        'local/program-listener',
      ]);
      expect(result.fixableErrorCount).toBe(0);
      expect(result.output).toBe('const found = [1].some(Boolean);\n');
    } finally {
      try {
        await rslint?.close();
      } finally {
        await cleanupTempDir(tmp);
      }
    }
  });

  test('lintText preserves community plugin suggestion data', async () => {
    const tmp = await mkdtemp(path.join(os.tmpdir(), 'rslint-api-suggestion-'));
    let rslint;
    try {
      rslint = new Rslint({ cwd: tmp });
      await writeFile(
        path.join(tmp, 'rslint.config.mjs'),
        `const rule = {
  meta: {
    hasSuggestions: true,
    schema: [],
    messages: { report: 'Rename store.', rename: 'Rename {{ current }} to {{ fixed }} ({{ index }}).' },
  },
  create(context) {
    return { Identifier(node) {
      if (node.name !== 'tagged') return;
      const data = { current: node.name, fixed: '$tagged', index: 0 };
      context.report({
        node, messageId: 'report',
        suggest: [{ messageId: 'rename', data, fix: fixer => fixer.replaceText(node, data.fixed) }],
      });
    } };
  },
};
export default [{ plugins: { local: { rules: { store: rule } } }, rules: { 'local/store': 'error' } }];`,
      );
      const [result] = await rslint.lintText('const tagged = 1;\n', {
        filePath: 'probe.ts',
      });
      expect(result.messages.map((message) => message.suggestions)).toEqual([
        [
          {
            messageId: 'rename',
            desc: 'Rename tagged to $tagged (0).',
            data: { current: 'tagged', fixed: '$tagged', index: '0' },
            fix: { range: [6, 12], text: '$tagged' },
          },
        ],
      ]);
    } finally {
      await rslint?.close();
      await cleanupTempDir(tmp);
    }
  });

  test('lintFiles routes community plugins through one multi-config host', async () => {
    const tmp = await mkdtemp(
      path.join(os.tmpdir(), 'rslint-api-plugin-routing-'),
    );
    const xDir = path.join(tmp, 'packages', 'x');
    const yDir = path.join(tmp, 'packages', 'y');
    const pluginXUrl = pathToFileURL(
      path.join(eslintPluginFixturesDir, 'cfgX', 'plugin-x.mjs'),
    ).href;
    const pluginYUrl = pathToFileURL(
      path.join(eslintPluginFixturesDir, 'cfgY', 'plugin-y.mjs'),
    ).href;
    try {
      await mkdir(xDir, { recursive: true });
      await mkdir(yDir, { recursive: true });
      await writeFile(
        path.join(xDir, 'rslint.config.mjs'),
        `import plugin from ${JSON.stringify(pluginXUrl)};\n` +
          "export default [{ plugins: { px: plugin }, rules: { 'px/no-foo': 'error' } }];\n",
      );
      await writeFile(
        path.join(yDir, 'rslint.config.mjs'),
        `import plugin from ${JSON.stringify(pluginYUrl)};\n` +
          "export default [{ plugins: { py: plugin }, rules: { 'py/no-bar': 'error' } }];\n",
      );
      const source = 'const foo = 1; const bar = 2;\n';
      await writeFile(path.join(xDir, 'index.ts'), source);
      await writeFile(path.join(yDir, 'index.ts'), source);

      const rslint = new Rslint({ cwd: tmp });
      try {
        const results = await rslint.lintFiles('**/*.ts');
        const byRelativePath = new Map(
          results.map((result) => [
            path.relative(tmp, result.filePath),
            result,
          ]),
        );
        expect(
          byRelativePath
            .get(path.join('packages', 'x', 'index.ts'))
            .messages.map((message) => message.ruleId),
        ).toEqual(['px/no-foo']);
        expect(
          byRelativePath
            .get(path.join('packages', 'y', 'index.ts'))
            .messages.map((message) => message.ruleId),
        ).toEqual(['py/no-bar']);
      } finally {
        await rslint.close();
      }
    } finally {
      await cleanupTempDir(tmp);
    }
  });

  test('repeated API calls fresh-load changed config and plugin topology', async () => {
    const tmp = await mkdtemp(
      path.join(os.tmpdir(), 'rslint-api-fresh-config-'),
    );
    const configPath = path.join(tmp, 'rslint.config.mjs');
    const pluginXUrl = pathToFileURL(
      path.join(eslintPluginFixturesDir, 'cfgX', 'plugin-x.mjs'),
    ).href;
    const pluginYUrl = pathToFileURL(
      path.join(eslintPluginFixturesDir, 'cfgY', 'plugin-y.mjs'),
    ).href;
    const writeConfig = async (pluginUrl, ruleName) => {
      await writeFile(
        configPath,
        `import plugin from ${JSON.stringify(pluginUrl)};\n` +
          `export default [{ plugins: { p: plugin }, rules: { ${JSON.stringify(`p/${ruleName}`)}: 'error' } }];\n`,
      );
    };
    try {
      await writeConfig(pluginXUrl, 'no-foo');
      const rslint = new Rslint({ cwd: tmp });
      try {
        const source = 'const foo = 1; const bar = 2;\n';
        const first = await rslint.lintText(source, { filePath: 'index.ts' });
        expect(first[0].messages.map((message) => message.ruleId)).toEqual([
          'p/no-foo',
        ]);

        await writeConfig(pluginYUrl, 'no-bar');
        const second = await rslint.lintText(source, {
          filePath: 'index.ts',
        });
        expect(second[0].messages.map((message) => message.ruleId)).toEqual([
          'p/no-bar',
        ]);
      } finally {
        await rslint.close();
      }
    } finally {
      await cleanupTempDir(tmp);
    }
  });

  test('lintFiles supports structuredClone(context.languageOptions.globals) on single-file and multi-file batches', async () => {
    const tmp = await mkdtemp(
      path.join(os.tmpdir(), 'rslint-api-clone-globals-'),
    );
    try {
      await writeFile(
        path.join(tmp, 'rslint.config.mjs'),
        `export default [
  {
    files: ['**/*.js'],
    languageOptions: {
      ecmaVersion: 2024,
      sourceType: 'module',
      globals: { AppGlobal: 'readonly', ExtraOne: 'writable' },
    },
    plugins: {
      clone: {
        rules: {
          'clone-globals': {
            create(context) {
              return {
                Program(node) {
                  const cloned = structuredClone(context.languageOptions.globals);
                  if (cloned?.AppGlobal !== 'readonly') {
                    context.report({ node, message: 'unexpected cloned globals' });
                  }
                },
              };
            },
          },
        },
      },
    },
    rules: { 'clone/clone-globals': 'error' },
  },
];
`,
      );
      await writeFile(path.join(tmp, 'a.js'), 'export const a = 1;\n');
      await writeFile(path.join(tmp, 'b.js'), 'export const b = 2;\n');

      const rslint = new Rslint({ cwd: tmp });
      try {
        const single = await rslint.lintFiles('a.js');
        expect(single).toHaveLength(1);
        expect(single[0].messages).toEqual([]);

        const multi = await rslint.lintFiles(['a.js', 'b.js']);
        expect(multi).toHaveLength(2);
        expect(multi.every((r) => r.messages.length === 0)).toBe(true);
      } finally {
        await rslint.close();
      }
    } finally {
      await cleanupTempDir(tmp);
    }
  });

  // Regression for the unref() fix: a script that lints and never calls close()
  // must still let the Node process exit. Without unref the resident `--api`
  // child + its stdio pipes keep the event loop alive and the process hangs.
  test(
    'lintText without close() lets the process exit on its own (no hang)',
    async () => {
      await runExitFixture('no-close-exit.mjs', 'FIXTURE_OK:no-close');
    },
    EXIT_FIXTURE_OUTER_DEADLOCK_SENTINEL_MS,
  );

  test(
    'community plugin host initializes and shuts down before lintText returns',
    async () => {
      await runExitFixture(
        'no-close-plugin-exit.mjs',
        'FIXTURE_OK:no-close-plugin',
      );
    },
    EXIT_FIXTURE_OUTER_DEADLOCK_SENTINEL_MS,
  );

  test(
    'community plugin host shuts down when the Go lint request fails',
    async () => {
      await runExitFixture(
        'no-close-plugin-error-exit.mjs',
        'FIXTURE_OK:no-close-plugin-error',
      );
    },
    EXIT_FIXTURE_OUTER_DEADLOCK_SENTINEL_MS,
  );

  test(
    'close shuts down an active community plugin host',
    async () => {
      await runExitFixture(
        'close-active-plugin-exit.mjs',
        'FIXTURE_OK:close-active-plugin',
      );
    },
    EXIT_FIXTURE_OUTER_DEADLOCK_SENTINEL_MS,
  );
});
