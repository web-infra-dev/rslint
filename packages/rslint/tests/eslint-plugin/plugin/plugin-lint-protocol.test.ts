import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import vm from 'node:vm';
import { describe, test, expect } from 'rstack/test';
import { createPluginLintHost } from '../../../src/eslint-plugin/host.js';
import { setWorkerEntryForTests } from '../../../src/eslint-plugin/worker-pool.js';
import {
  buildPluginLintTasks,
  buildPluginLintResult,
  type EslintPluginLintRequest,
  type ResolvedEslintPluginLintRequest,
} from '../../../src/eslint-plugin/plugin/plugin-lint-protocol.js';
import type { LintFileResult } from '../../../src/eslint-plugin/linter/ecma-language-plugin.js';
import {
  getInternedEnvKey,
  resolvePluginAttachments,
  takeTransferableFrameBuffer,
} from '../../../src/eslint-plugin/plugin/attachments.js';
import { receiveAttachments } from '../../../src/ipc/memory-transport.js';
import type { NativeEslintPluginLintRequest } from '../../../src/eslint-plugin/plugin/plugin-lint-protocol.js';
import { makeMinimalProgramFrame } from '../program-frame.js';
import { cleanupTempDir } from '../../cleanup-temp-dir.js';

setWorkerEntryForTests(
  fileURLToPath(
    new URL('../../../dist/eslint-plugin/lint-worker.js', import.meta.url),
  ),
);

describe('binary plugin frame boundary', () => {
  test('resolves owned bytes and capabilities without decoding either', () => {
    const owned = new Uint8Array([0, 255, 1]),
      capability = { lease: 7, offset: 3, length: 2 };
    const req: EslintPluginLintRequest = {
      collectFixes: true,
      files: [
        { path: 'a.ts', frameAttachment: 0, configKey: 'config' },
        { path: 'b.ts', frame: 'AP8B' },
        { path: 'c.ts', frameAttachment: 1 },
        { path: 'd.ts', frame: 'AA==' },
        { path: 'e.ts', frame: 'AAA=' },
      ],
    };
    const resolved = resolvePluginAttachments(req, [owned, capability]);
    expect(resolved.files[0].frame).toBe(owned);
    expect(resolved.files[1].frame).toEqual(Buffer.from(owned));
    expect(resolved.files[2].frame).toBe(capability);
    expect(resolved.files[3].frame).toEqual(Buffer.from([0]));
    expect(resolved.files[4].frame).toEqual(Buffer.from([0, 0]));
    expect(req.files[0].frameAttachment).toBe(0);
  });

  test('resolves deduplicated languageOptionsTable and settingsTable indices and rejects out-of-bounds indices', () => {
    const sharedLang = { ecmaVersion: 2024, sourceType: 'module' };
    const sharedSettings = { react: { version: '19' } };
    const inlineSettings = { react: { version: '18' } };
    const req: NativeEslintPluginLintRequest = {
      collectFixes: false,
      languageOptionsTable: [sharedLang],
      languageOptionsIds: ['lang-hash-1'],
      settingsTable: [sharedSettings],
      settingsIds: ['settings-hash-1'],
      files: [
        {
          path: 'a.ts',
          frameAttachment: 0,
          languageOptionsIndex: 0,
          settingsIndex: 0,
        },
        {
          path: 'b.ts',
          frameAttachment: 0,
          languageOptionsIndex: 0,
          settings: inlineSettings,
        },
      ],
    };
    const resolved = resolvePluginAttachments(req, [new Uint8Array([1])]);
    expect(resolved.files[0].languageOptions).toBe(sharedLang);
    expect(resolved.files[1].languageOptions).toBe(sharedLang);
    expect(resolved.files[0].settings).toBe(sharedSettings);
    expect(resolved.files[1].settings).toBe(inlineSettings);
    expect(getInternedEnvKey(sharedLang)).toBe('l:lang-hash-1');
    expect(getInternedEnvKey(sharedSettings)).toBe('s:settings-hash-1');
    expect(getInternedEnvKey(inlineSettings)).toBeUndefined();

    expect(() =>
      resolvePluginAttachments(
        {
          collectFixes: false,
          languageOptionsTable: [sharedLang],
          files: [
            { path: 'bad.ts', frameAttachment: 0, languageOptionsIndex: 1 },
          ],
        },
        [new Uint8Array([1])],
      ),
    ).toThrow(/invalid plugin languageOptions table index/);

    expect(() =>
      resolvePluginAttachments(
        {
          collectFixes: false,
          settingsTable: [sharedSettings],
          files: [{ path: 'bad.ts', frameAttachment: 0, settingsIndex: -1 }],
        },
        [new Uint8Array([1])],
      ),
    ).toThrow(/invalid plugin settings table index/);
  });

  test('promotes uniquely referenced non-SHM IPC { bytes } Buffers to zero-copy transfer only when opted in, while skipping shared, pooled, and caller-owned attachments', () => {
    const standaloneRaw = Buffer.alloc(Buffer.poolSize, 0x2a);
    const standaloneB64 = standaloneRaw.toString('base64');
    const smallB64 = Buffer.from([1, 2, 3, 4]).toString('base64');

    // 0. Default (public path, transferOwnedAttachments omitted / false) -> NEVER transferred.
    const receivedDefault = receiveAttachments(
      [{ bytes: standaloneB64 }],
      undefined,
    );
    const resolvedDefault = resolvePluginAttachments(
      {
        collectFixes: false,
        files: [{ path: 'public-default.ts', frameAttachment: 0 }],
      },
      receivedDefault.values,
    );
    expect(
      takeTransferableFrameBuffer(resolvedDefault.files[0].frame),
    ).toBeUndefined();

    // 1. Unique reference to freshly decoded standalone IPC `{ bytes }` Buffer with opt-in -> transferred once.
    const receivedUnique = receiveAttachments(
      [{ bytes: standaloneB64 }, { bytes: smallB64 }],
      undefined,
    );
    const resolvedUnique = resolvePluginAttachments(
      {
        collectFixes: false,
        files: [
          { path: 'unique-large.ts', frameAttachment: 0 },
          { path: 'unique-small.ts', frameAttachment: 1 },
        ],
      },
      receivedUnique.values,
      { transferOwnedAttachments: true },
    );
    const largeFrame = resolvedUnique.files[0].frame as Uint8Array;
    const smallFrame = resolvedUnique.files[1].frame as Uint8Array;
    expect(largeFrame.byteOffset).toBe(0);
    expect(largeFrame.byteLength).toBe(largeFrame.buffer.byteLength);
    expect(takeTransferableFrameBuffer(largeFrame)).toBe(largeFrame.buffer);
    // Second claim must return undefined (single-consumer).
    expect(takeTransferableFrameBuffer(largeFrame)).toBeUndefined();
    // Small pooled Buffer slab must never transfer.
    expect(takeTransferableFrameBuffer(smallFrame)).toBeUndefined();

    // 2. Multi-referenced `frameAttachment` index -> NEVER transferred.
    const receivedSharedIdx = receiveAttachments(
      [{ bytes: standaloneB64 }],
      undefined,
    );
    const resolvedSharedIdx = resolvePluginAttachments(
      {
        collectFixes: false,
        files: [
          { path: 'dup-a.ts', frameAttachment: 0 },
          { path: 'dup-b.ts', frameAttachment: 0 },
        ],
      },
      receivedSharedIdx.values,
      { transferOwnedAttachments: true },
    );
    expect(resolvedSharedIdx.files[0].frame).toBe(
      resolvedSharedIdx.files[1].frame,
    );
    expect(
      takeTransferableFrameBuffer(resolvedSharedIdx.files[0].frame),
    ).toBeUndefined();
    expect(
      takeTransferableFrameBuffer(resolvedSharedIdx.files[1].frame),
    ).toBeUndefined();

    // 3. Distinct indices aliasing the same decoded Buffer / ArrayBuffer -> NEVER transferred.
    const receivedAliased = receiveAttachments(
      [{ bytes: standaloneB64 }],
      undefined,
    );
    const aliasedBuf = receivedAliased.values![0] as Uint8Array;
    const resolvedAliased = resolvePluginAttachments(
      {
        collectFixes: false,
        files: [
          { path: 'alias-a.ts', frameAttachment: 0 },
          { path: 'alias-b.ts', frameAttachment: 1 },
        ],
      },
      [aliasedBuf, aliasedBuf],
      { transferOwnedAttachments: true },
    );
    expect(
      takeTransferableFrameBuffer(resolvedAliased.files[0].frame),
    ).toBeUndefined();
    expect(
      takeTransferableFrameBuffer(resolvedAliased.files[1].frame),
    ).toBeUndefined();

    // 4. Caller-supplied standalone Buffer (not decoded by receiveAttachments) -> NEVER transferred.
    const callerStandalone = Buffer.allocUnsafeSlow(Buffer.poolSize);
    expect(callerStandalone.byteOffset).toBe(0);
    expect(callerStandalone.byteLength).toBe(
      callerStandalone.buffer.byteLength,
    );
    const resolvedCaller = resolvePluginAttachments(
      {
        collectFixes: false,
        files: [{ path: 'caller.ts', frameAttachment: 0 }],
      },
      [callerStandalone],
      { transferOwnedAttachments: true },
    );
    expect(
      takeTransferableFrameBuffer(resolvedCaller.files[0].frame),
    ).toBeUndefined();

    // 5. Mixed request: unique standalone transfers while shared index & SharedBytes do not.
    const receivedMixed = receiveAttachments(
      [{ bytes: standaloneB64 }, { bytes: standaloneB64 }],
      undefined,
    );
    const shmCap = { lease: 3, offset: 0, length: Buffer.poolSize };
    const resolvedMixed = resolvePluginAttachments(
      {
        collectFixes: false,
        files: [
          { path: 'm-unique.ts', frameAttachment: 0 },
          { path: 'm-shared-1.ts', frameAttachment: 1 },
          { path: 'm-shared-2.ts', frameAttachment: 1 },
          { path: 'm-shm.ts', frameAttachment: 2 },
        ],
      },
      [...receivedMixed.values!, shmCap],
      { transferOwnedAttachments: true },
    );
    const mUnique = resolvedMixed.files[0].frame as Uint8Array;
    expect(takeTransferableFrameBuffer(mUnique)).toBe(mUnique.buffer);
    expect(
      takeTransferableFrameBuffer(resolvedMixed.files[1].frame),
    ).toBeUndefined();
    expect(
      takeTransferableFrameBuffer(resolvedMixed.files[2].frame),
    ).toBeUndefined();
    expect(
      takeTransferableFrameBuffer(resolvedMixed.files[3].frame),
    ).toBeUndefined();
  });

  test('rejects invalid frameAttachment indices and non-frame attachment payloads', () => {
    const buf = new Uint8Array([1, 2, 3]);
    for (const badIndex of [-1, 1, 0.5, Number.NaN, '0' as unknown as number]) {
      expect(() =>
        resolvePluginAttachments(
          {
            collectFixes: false,
            files: [{ path: 'bad.ts', frameAttachment: badIndex }],
          },
          [buf],
        ),
      ).toThrow(/invalid plugin frame attachment index/);
    }

    for (const badPayload of [
      'not-binary',
      { lease: 1, offset: 0 },
      null,
    ] as unknown[]) {
      expect(() =>
        resolvePluginAttachments(
          {
            collectFixes: false,
            files: [{ path: 'bad.ts', frameAttachment: 0 }],
          },
          [badPayload as never],
        ),
      ).toThrow(
        /plugin frame attachment 0 is neither Uint8Array nor SharedBytes/,
      );
    }
  });

  test('skips Map and Uint32Array allocation for SHM-only batches after a non-SHM fallback while preserving Uint8Array aliasing checks', () => {
    const standaloneRaw = Buffer.alloc(Buffer.poolSize, 0x3b);
    const standaloneB64 = standaloneRaw.toString('base64');

    // Trigger the sticky process-wide owned IPC attachment flag.
    receiveAttachments([{ bytes: standaloneB64 }], undefined);

    const OriginalUint32Array = globalThis.Uint32Array;
    const OriginalMap = globalThis.Map;
    let uint32AllocCount = 0;
    let mapAllocCount = 0;
    globalThis.Uint32Array = new Proxy(OriginalUint32Array, {
      construct(target, args: unknown[], newTarget) {
        uint32AllocCount++;
        return Reflect.construct(target, args, newTarget) as Uint32Array;
      },
    });
    globalThis.Map = new Proxy(OriginalMap, {
      construct(target, args: unknown[], newTarget) {
        mapAllocCount++;
        return Reflect.construct(target, args, newTarget) as Map<
          unknown,
          unknown
        >;
      },
    });

    try {
      // SHM-only batch: neither Uint32Array nor Map should allocate.
      const shmA = { lease: 10, offset: 0, length: 64 };
      const shmB = { lease: 11, offset: 0, length: 128 };
      const resolvedShmOnly = resolvePluginAttachments(
        {
          collectFixes: false,
          files: [
            { path: 'shm-a.ts', frameAttachment: 0 },
            { path: 'shm-b.ts', frameAttachment: 1 },
          ],
        },
        [shmA, shmB],
        { transferOwnedAttachments: true },
      );
      expect(uint32AllocCount).toBe(0);
      expect(mapAllocCount).toBe(0);
      expect(resolvedShmOnly.files[0].frame).toBe(shmA);
      expect(resolvedShmOnly.files[1].frame).toBe(shmB);

      // Mixed batch with a standalone owned buffer and a subarray view aliasing
      // its backing ArrayBuffer: count map allocates once (no Uint32Array) and excludes both.
      const receivedAliased = receiveAttachments(
        [{ bytes: standaloneB64 }],
        undefined,
      );
      const ownedBuf = receivedAliased.values![0] as Uint8Array;
      const aliasedSubarray = ownedBuf.subarray(0, 16);
      const resolvedAliasedSubarray = resolvePluginAttachments(
        {
          collectFixes: false,
          files: [
            { path: 'lead-shm.ts', frameAttachment: 0 },
            { path: 'owned.ts', frameAttachment: 1 },
            { path: 'subarray-alias.ts', frameAttachment: 2 },
          ],
        },
        [shmA, ownedBuf, aliasedSubarray],
        { transferOwnedAttachments: true },
      );
      expect(uint32AllocCount).toBe(0);
      expect(mapAllocCount).toBe(1);
      expect(resolvedAliasedSubarray.files[0].frame).toBe(shmA);
      expect(
        takeTransferableFrameBuffer(resolvedAliasedSubarray.files[1].frame),
      ).toBeUndefined();
      expect(
        takeTransferableFrameBuffer(resolvedAliasedSubarray.files[2].frame),
      ).toBeUndefined();

      // Mixed batch where an SHM entry precedes a unique owned Uint8Array:
      // deferred allocation still promotes the unique buffer without Uint32Array.
      const receivedUnique = receiveAttachments(
        [{ bytes: standaloneB64 }],
        undefined,
      );
      const uniqueBuf = receivedUnique.values![0] as Uint8Array;
      const resolvedDeferred = resolvePluginAttachments(
        {
          collectFixes: false,
          files: [
            { path: 'lead-shm.ts', frameAttachment: 0 },
            { path: 'unique-after-shm.ts', frameAttachment: 1 },
          ],
        },
        [shmB, uniqueBuf],
        { transferOwnedAttachments: true },
      );
      expect(uint32AllocCount).toBe(0);
      expect(mapAllocCount).toBe(2);
      expect(resolvedDeferred.files[0].frame).toBe(shmB);
      expect(takeTransferableFrameBuffer(uniqueBuf)).toBe(uniqueBuf.buffer);
      expect(takeTransferableFrameBuffer(uniqueBuf)).toBeUndefined();
    } finally {
      globalThis.Uint32Array = OriginalUint32Array;
      globalThis.Map = OriginalMap;
    }
  });

  test('accepts cross-realm Uint8Array frames in resolvePluginAttachments and host.lint with identical diagnostics', async () => {
    const src = 'const x = 1;';
    const localFrame = makeMinimalProgramFrame(
      Buffer.from(src, 'utf8'),
      src.length,
    );
    const crossRealmFrame = vm.runInNewContext('new Uint8Array(bytes)', {
      bytes: localFrame,
    }) as Uint8Array;
    expect(crossRealmFrame instanceof Uint8Array).toBe(false);

    // 1. resolvePluginAttachments accepts cross-realm Uint8Array and preserves
    //    caller ownership + cross-realm aliasing checks against owned buffers.
    const resolvedCross = resolvePluginAttachments(
      {
        collectFixes: false,
        files: [{ path: 'vm.ts', frameAttachment: 0 }],
      },
      [crossRealmFrame],
      { transferOwnedAttachments: true },
    );
    expect(resolvedCross.files[0].frame).toBe(crossRealmFrame);
    expect(
      takeTransferableFrameBuffer(resolvedCross.files[0].frame),
    ).toBeUndefined();

    const standaloneRaw = Buffer.alloc(Buffer.poolSize, 0x41);
    const receivedOwned = receiveAttachments(
      [{ bytes: standaloneRaw.toString('base64') }],
      undefined,
    );
    const ownedBuf = receivedOwned.values![0] as Uint8Array;
    const crossRealmAlias = vm.runInNewContext('new Uint8Array(buf, 0, 16)', {
      buf: ownedBuf.buffer,
    }) as Uint8Array;
    expect(crossRealmAlias instanceof Uint8Array).toBe(false);
    const resolvedAliased = resolvePluginAttachments(
      {
        collectFixes: false,
        files: [
          { path: 'owned.ts', frameAttachment: 0 },
          { path: 'vm-alias.ts', frameAttachment: 1 },
        ],
      },
      [ownedBuf, crossRealmAlias],
      { transferOwnedAttachments: true },
    );
    expect(
      takeTransferableFrameBuffer(resolvedAliased.files[0].frame),
    ).toBeUndefined();

    // 2. End-to-end host.lint with a cross-realm Uint8Array attachment yields
    //    identical diagnostics to a same-realm Uint8Array attachment.
    const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'rslint-vm-frame-'));
    const configPath = path.join(dir, 'rslint.config.mjs');
    fs.writeFileSync(
      configPath,
      [
        'export default [{',
        '  plugins: {',
        '    plug: {',
        '      rules: {',
        '        flag: {',
        '          create(ctx) {',
        '            return {',
        '              Program(node) {',
        "                ctx.report({ node, message: 'flagged-program' });",
        '              },',
        '            };',
        '          },',
        '        },',
        '      },',
        '    },',
        '  },',
        '}];',
      ].join('\n'),
    );
    const host = await createPluginLintHost(
      [{ configPath, configDirectory: dir }],
      undefined,
      true,
    );
    try {
      const req = {
        cwd: dir,
        collectFixes: false,
        rules: { 'plug/flag': { options: [] } },
        files: [
          {
            path: path.join(dir, 'sample.ts'),
            frameAttachment: 0,
            configKey: dir,
          },
        ],
      };
      const localResult = await host.lint(req, undefined, [localFrame]);
      const crossResult = await host.lint(req, undefined, [crossRealmFrame]);
      expect(localResult.results[0].parseError).toBeUndefined();
      expect(crossResult.results[0].parseError).toBeUndefined();
      expect(crossResult.results[0].diagnostics).toEqual(
        localResult.results[0].diagnostics,
      );
      expect(crossResult.results[0].diagnostics[0]).toMatchObject({
        message: 'flagged-program',
      });
      // Caller-supplied cross-realm buffer must remain intact (not detached).
      expect(crossRealmFrame.byteLength).toBe(localFrame.byteLength);
    } finally {
      await host.shutdown();
      await cleanupTempDir(dir);
    }
  });
});

function input(
  files: ResolvedEslintPluginLintRequest['files'],
  opts: Partial<ResolvedEslintPluginLintRequest> = {},
): ResolvedEslintPluginLintRequest {
  return { files, collectFixes: false, ...opts };
}

describe('buildPluginLintTasks', () => {
  test('forwards native source capabilities without decoding or reading files', () => {
    const frame = { lease: 1, offset: 0, length: 12 };
    const tasks = buildPluginLintTasks(input([{ path: '/missing.ts', frame }]));
    expect(tasks[0].frame).toBe(frame);
    expect(tasks[0].text).toBeUndefined();
  });
  test('configKey absent on file → empty string on task', () => {
    const tasks = buildPluginLintTasks(
      input([{ path: '/a.ts', frame: new Uint8Array([1]) }]),
    );
    expect(tasks).toHaveLength(1);
    expect(tasks[0].configKey).toBe('');
  });

  test('configKey passes through verbatim', () => {
    const tasks = buildPluginLintTasks(
      input([
        {
          path: '/proj/pkg-a/a.ts',
          frame: new Uint8Array([1]),
          configKey: '/proj/pkg-a',
        },
      ]),
    );
    expect(tasks).toHaveLength(1);
    expect(tasks[0].configKey).toBe('/proj/pkg-a');
  });

  test('shared rules / collectFixes / suggestionsMode propagate to every task', () => {
    const tasks = buildPluginLintTasks(
      input(
        [
          { path: '/a.ts', frame: new Uint8Array([1]) },
          { path: '/b.ts', frame: new Uint8Array([1]) },
        ],
        {
          rules: {
            'uc/no-null': { options: [{ checkStrictEquality: true }] },
            'uc/prefer-array-some': { options: [] },
          },
          collectFixes: true,
          suggestionsMode: 'eager',
        },
      ),
    );
    expect(tasks).toHaveLength(2);
    for (const t of tasks) {
      expect(t.collectFixes).toBe(true);
      expect(t.suggestionsMode).toBe('eager');
      expect(Object.keys(t.rules).sort()).toEqual([
        'uc/no-null',
        'uc/prefer-array-some',
      ]);
      expect(t.rules['uc/no-null'].options).toEqual([
        { checkStrictEquality: true },
      ]);
    }
  });

  test('rules / collectFixes / suggestionsMode defaults are sensible', () => {
    const tasks = buildPluginLintTasks({
      cwd: '/workspace/pkg',
      files: [{ path: '/a.ts', frame: new Uint8Array([1]) }],
      collectFixes: false,
    });
    expect(tasks[0].cwd).toBe('/workspace/pkg');
    expect(tasks[0].collectFixes).toBe(false);
    expect(tasks[0].suggestionsMode).toBe('off');
    expect(tasks[0].rules).toEqual({});
  });

  test('languageOptions, settings, and scope pass through opaquely', () => {
    const langOpts = { parserOptions: { ecmaVersion: 2024 as const } };
    const settings = { react: { version: '19.0.0' } };
    const scope = { typescript: true, lib: ['es2022'] };
    const tasks = buildPluginLintTasks(
      input([
        {
          path: '/a.tsx',
          frame: new Uint8Array([1]),
          languageOptions: langOpts,
          settings,
          scope,
        },
      ]),
    );
    expect(tasks[0].languageOptions).toBe(langOpts);
    expect(tasks[0].settings).toBe(settings);
    expect(tasks[0].scope).toBe(scope);
  });
});

describe('buildPluginLintResult', () => {
  test('projects to the 6-field wire shape, drops aggregate convenience fields', () => {
    const results: LintFileResult[] = [
      {
        filePath: '/a.ts',
        diagnostics: [
          {
            ruleName: 'uc/no-null',
            message: 'do not use null',
            startPos: 10,
            endPos: 14,
          },
        ],
        // Aggregate convenience fields: present on LintFileResult,
        // absent on the wire shape Go decodes. The projection MUST
        // drop them so we can't silently grow the wire contract by
        // accident.
        fixes: [{ range: [10, 14], text: 'undefined' }],
        suggestionsCount: 0,
        cancelled: false,
      },
    ];
    const projected = buildPluginLintResult(results);
    expect(projected.results).toHaveLength(1);
    const r = projected.results[0];
    // Exactly the 6 Go-visible fields, no more.
    expect(Object.keys(r).sort()).toEqual(
      [
        'cancelled',
        'diagnostics',
        'filePath',
        'parseError',
        'ruleErrors',
        'ruleTimes',
      ].sort(),
    );
    expect(r.filePath).toBe('/a.ts');
    expect(r.diagnostics).toHaveLength(1);
    expect(r.cancelled).toBe(false);
  });

  test('forwards parseError and ruleErrors when present', () => {
    const results: LintFileResult[] = [
      {
        filePath: '/broken.ts',
        diagnostics: [],
        fixes: [],
        suggestionsCount: 0,
        cancelled: false,
        parseError: 'parse: unexpected token',
        ruleErrors: [
          { rule: 'uc/no-null', message: 'create threw: x undefined' },
        ],
      },
    ];
    const projected = buildPluginLintResult(results);
    expect(projected.results[0].parseError).toBe('parse: unexpected token');
    expect(projected.results[0].ruleErrors).toEqual([
      { rule: 'uc/no-null', message: 'create threw: x undefined' },
    ]);
  });

  test('empty input yields empty results array (not undefined)', () => {
    expect(buildPluginLintResult([])).toEqual({ results: [] });
  });
});
