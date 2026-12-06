/**
 * Regression tests for two diagnostic surfaces:
 *
 *   - `diagnostic-builder` position-form `descriptor.loc` (Position
 *     shape with `line` / `column` directly on `loc`) must default
 *     `column` to 0 — pre-fix `lineStartOffset(...) + undefined === NaN`
 *     shipped NaN positions onto the wire.
 *
 *   - `sourceCode.getDisableDirectives()` must surface `rslint-*`
 *     prefixed directives alongside `eslint-*`. The suppression
 *     engine and `getInlineConfigNodes` already treat the two
 *     prefixes as equivalent first-class kinds; the inspection API
 *     was the missing piece.
 */
import { describe, test, expect } from 'rstack/test';

import { lintFile } from '../project-frame.js';
import type { LoadedPlugins } from '../../../../rslint/src/eslint-plugin/plugin/plugin-loader.js';
import type { RuleContext } from '../../../../rslint/src/eslint-plugin/linter/context.js';

// ── Test helpers ──────────────────────────────────────────────────

function makeReportingPlugin(fire: (ctx: RuleContext) => void): LoadedPlugins {
  return {
    plugins: [],
    rules: new Map<string, unknown>([
      [
        'stub/probe',
        {
          meta: { name: 'probe' },
          create(ctx: RuleContext) {
            return {
              Program() {
                fire(ctx);
              },
            };
          },
        },
      ],
    ]),
  };
}

function defaultRequest(text: string) {
  return {
    filePath: 'probe.js',
    text,
    rules: { 'stub/probe': { options: [] } },
    collectFixes: false,
    suggestionsMode: 'off' as const,
  };
}

// ── P1 #7 — diagnostic-builder position-form loc ──────────────────

describe('diagnostic-builder: position-form descriptor.loc defaults', () => {
  test('plugin report({ loc: { line: 1 } }) without column → startPos === 0 (not NaN)', () => {
    const loaded = makeReportingPlugin((ctx) => {
      // Position form, intentionally omit `column` — matches the
      // ESLint v10 contract: missing `column` defaults to 0.
      ctx.report({
        loc: { line: 1 } as never,
        message: 'no column',
      });
    });

    const result = lintFile(defaultRequest('const x = 1;\n'), loaded);
    expect(result.parseError).toBeUndefined();
    expect(result.diagnostics).toHaveLength(1);
    const d = result.diagnostics[0];
    // Pre-fix: `lineStartOffset(lso, 1, ...) + undefined === NaN`,
    // then converted through `u16ToByte[NaN] === undefined`. Post-fix:
    // column defaults to 0, lineStartOffset returns 0 (line 1), startPos
    // === 0, endPos === 0.
    expect(Number.isNaN(d.startPos)).toBe(false);
    expect(d.startPos).toBe(0);
    expect(d.endPos).toBe(0);
  });

  test('plugin report({ loc: { line: 2, column: 4 } }) — both fields present, unchanged behavior', () => {
    const text = 'const x = 1;\nconst y = 2;\n';
    const loaded = makeReportingPlugin((ctx) => {
      ctx.report({
        loc: { line: 2, column: 4 } as never,
        message: 'normal position',
      });
    });

    const result = lintFile(defaultRequest(text), loaded);
    expect(result.parseError).toBeUndefined();
    expect(result.diagnostics).toHaveLength(1);
    // Line 2 starts at offset 13 (after the first line + \n). column 4
    // → byte offset 17. After u16→byte conversion (ASCII = identity)
    // startPos === 17. Pin the value to lock the contract.
    expect(result.diagnostics[0].startPos).toBe(17);
  });
});

// ── P1 #6 — out-of-range loc clamps to text length ────────────────

describe('ecma-language-plugin: diagnostic positions clamped to source text length', () => {
  test('report at line beyond EOF yields clamped startPos (not undefined)', () => {
    // Pre-fix: `lineStartOffset` clamped line, but `+ column` had no
    // upper bound and `u16ToByte[超界] === undefined` leaked onto the
    // wire. Post-fix: every u16→byte access goes through `clamp` so
    // the worst case is `startPos === sourceText.length` (one-past-end).
    const text = 'const x = 1;\n';
    const loaded = makeReportingPlugin((ctx) => {
      ctx.report({
        loc: { line: 9999, column: 5 } as never,
        message: 'past EOF',
      });
    });
    const result = lintFile(defaultRequest(text), loaded);
    expect(result.parseError).toBeUndefined();
    expect(result.diagnostics).toHaveLength(1);
    const d = result.diagnostics[0];
    expect(d.startPos).toBeDefined();
    expect(d.endPos).toBeDefined();
    expect(typeof d.startPos).toBe('number');
    expect(typeof d.endPos).toBe('number');
    // Clamped to total byte length — never above.
    expect(d.startPos).toBeLessThanOrEqual(text.length);
    expect(d.endPos).toBeLessThanOrEqual(text.length);
  });

  test('column beyond line length still produces in-range byte offset', () => {
    const text = 'abc\n'; // 4 chars total
    const loaded = makeReportingPlugin((ctx) => {
      ctx.report({
        loc: { line: 1, column: 999 } as never,
        message: 'column past line end',
      });
    });
    const result = lintFile(defaultRequest(text), loaded);
    expect(result.parseError).toBeUndefined();
    const d = result.diagnostics[0];
    // line 1 lineStart = 0, + 999 = 999 → clamped to text.length = 4.
    expect(d.startPos).toBe(4);
    expect(d.endPos).toBe(4);
  });

  test('negative loc.column (defensive) → clamped to 0', () => {
    const text = 'x;\n';
    const loaded = makeReportingPlugin((ctx) => {
      ctx.report({
        loc: { line: 1, column: -5 } as never,
        message: 'negative column',
      });
    });
    const result = lintFile(defaultRequest(text), loaded);
    expect(result.parseError).toBeUndefined();
    expect(result.diagnostics[0].startPos).toBe(0);
  });
});

// ── P1 #10 — getDisableDirectives sees rslint-* prefix ────────────

describe('sourceCode.getDisableDirectives: rslint-* prefix recognition', () => {
  test('returns rslint-disable + rslint-disable-line + rslint-disable-next-line + rslint-enable alongside eslint-*', () => {
    interface DirShape {
      type: 'disable' | 'enable' | 'disable-next-line' | 'disable-line';
      value: string;
    }
    const observed: { directives: DirShape[] } = { directives: [] };

    const loaded: LoadedPlugins = {
      plugins: [],
      rules: new Map<string, unknown>([
        [
          'stub/probe',
          {
            meta: { name: 'probe' },
            create(ctx: RuleContext) {
              return {
                Program() {
                  // Capture from the inspection API, NOT from the
                  // suppression engine. Pre-fix, the switch in
                  // `source-code.ts` only recognised the eslint-*
                  // labels and the rslint-* directives were silently
                  // dropped from this array even though
                  // apply-disable-directives still honored them.
                  const dirs = ctx.sourceCode.getDisableDirectives();
                  observed.directives = dirs.directives.map((d) => ({
                    type: d.type,
                    value: d.value,
                  }));
                },
              };
            },
          },
        ],
      ]),
    };

    const src =
      '/* eslint-disable no-undef */\n' +
      '/* rslint-disable no-console */\n' +
      'foo; // rslint-disable-line no-undef\n' +
      '// rslint-disable-next-line no-debugger\n' +
      'bar;\n' +
      '/* rslint-enable no-console */\n';

    const result = lintFile(defaultRequest(src), loaded);
    expect(result.parseError).toBeUndefined();

    // Order is source order. Pin the full set so a regression that
    // drops one prefix is immediately visible.
    expect(observed.directives).toEqual([
      { type: 'disable', value: 'no-undef' },
      { type: 'disable', value: 'no-console' },
      { type: 'disable-line', value: 'no-undef' },
      { type: 'disable-next-line', value: 'no-debugger' },
      { type: 'enable', value: 'no-console' },
    ]);
  });

  test('mixed eslint-/rslint- with same rule id → both surface as disable directives', () => {
    interface DirShape {
      type: 'disable' | 'enable' | 'disable-next-line' | 'disable-line';
      value: string;
    }
    const observed: { directives: DirShape[] } = { directives: [] };
    const loaded: LoadedPlugins = {
      plugins: [],
      rules: new Map<string, unknown>([
        [
          'stub/probe',
          {
            meta: { name: 'probe' },
            create(ctx: RuleContext) {
              return {
                Program() {
                  const d = ctx.sourceCode.getDisableDirectives();
                  observed.directives = d.directives.map((x) => ({
                    type: x.type,
                    value: x.value,
                  }));
                },
              };
            },
          },
        ],
      ]),
    };

    const src =
      '/* eslint-disable foo */\n' + '/* rslint-disable foo */\nconst x = 1;\n';
    const result = lintFile(defaultRequest(src), loaded);
    expect(result.parseError).toBeUndefined();
    // Both surface (not deduplicated by prefix — they're distinct
    // source nodes; the suppression engine independently merges them).
    expect(observed.directives).toEqual([
      { type: 'disable', value: 'foo' },
      { type: 'disable', value: 'foo' },
    ]);
  });
});

describe('apply-disable-directives: final-line EOF offsets and line-boundary ordering', () => {
  function reportProgram(filePath: string, text: string) {
    const loaded = makeReportingPlugin((ctx) => {
      ctx.report({
        node: ctx.sourceCode.ast as never,
        message: 'program diagnostic',
      });
    });
    return lintFile(
      {
        filePath,
        text,
        rules: { 'stub/probe': { options: [] } },
        collectFixes: false,
        suggestionsMode: 'off',
      },
      loaded,
    );
  }

  function reportAtEOF(filePath: string, text: string) {
    const loaded = makeReportingPlugin((ctx) => {
      ctx.report({
        loc: {
          start: ctx.sourceCode.getLocFromIndex(text.length),
          end: ctx.sourceCode.getLocFromIndex(text.length),
        },
        message: 'missing trailing newline',
      });
    });
    return lintFile(
      {
        filePath,
        text,
        rules: { 'stub/probe': { options: [] } },
        collectFixes: false,
        suggestionsMode: 'off',
      },
      loaded,
    );
  }

  test('eslint-disable-line on final line without trailing newline suppresses EOF diagnostics', () => {
    // TSESTree Program range on comment-only files is [len, len].
    expect(
      reportProgram('comment-only.ts', '// eslint-disable-line stub/probe')
        .diagnostics,
    ).toHaveLength(0);
    // eol-last-style EOF diagnostic at [len, len] on a code line without \n.
    expect(
      reportAtEOF('no-eol.js', 'const x = 1; // eslint-disable-line stub/probe')
        .diagnostics,
    ).toHaveLength(0);
    // With a trailing newline, Program sits on line 2 col 0 — line 1's disable-line must NOT suppress it.
    expect(
      reportProgram('comment-only.ts', '// eslint-disable-line stub/probe\n')
        .diagnostics,
    ).toHaveLength(1);
  });

  test('eslint-disable-next-line targeting final line suppresses EOF, while past-EOF next-line does not', () => {
    expect(
      reportProgram(
        'comment-only.ts',
        '// eslint-disable-next-line stub/probe\n// comment',
      ).diagnostics,
    ).toHaveLength(0);
    // With trailing newline, line 2 exists (Program at line 2 col 0) → suppressed.
    expect(
      reportProgram(
        'comment-only.ts',
        '// eslint-disable-next-line stub/probe\n',
      ).diagnostics,
    ).toHaveLength(0);
    // No trailing newline: line 2 does not exist → must NOT suppress line 1 EOF diagnostic.
    expect(
      reportProgram('comment-only.ts', '// eslint-disable-next-line stub/probe')
        .diagnostics,
    ).toHaveLength(1);
    expect(
      reportAtEOF(
        'no-eol.js',
        'const x = 1; // eslint-disable-next-line stub/probe',
      ).diagnostics,
    ).toHaveLength(1);
    // CRLF trailing terminator: multi-line disable-next-line suppresses EOF on line 4.
    expect(
      reportProgram(
        'comment-only.ts',
        '/* eslint-disable-next-line stub/probe --\r\n reason\r\n */\r\n',
      ).diagnostics,
    ).toHaveLength(0);
  });

  test('same-line disable-next-line followed by disable-line keeps next line suppressed', () => {
    const loaded: LoadedPlugins = {
      plugins: [],
      rules: new Map<string, unknown>([
        [
          'stub/a',
          {
            meta: { name: 'a' },
            create(ctx: RuleContext) {
              return {
                Identifier(node: unknown) {
                  ctx.report({ node: node as never, message: 'no a' });
                },
              };
            },
          },
        ],
        [
          'stub/b',
          {
            meta: { name: 'b' },
            create(ctx: RuleContext) {
              return {
                Identifier(node: unknown) {
                  ctx.report({ node: node as never, message: 'no b' });
                },
              };
            },
          },
        ],
      ]),
    };
    const result = lintFile(
      {
        filePath: 'both.js',
        text: 'foo; /* eslint-disable-next-line stub/b */ // eslint-disable-line\nbar;\n',
        rules: {
          'stub/a': { options: [] },
          'stub/b': { options: [] },
        },
        collectFixes: false,
        suggestionsMode: 'off',
      },
      loaded,
    );
    expect(result.parseError).toBeUndefined();
    // Line 1 is unscoped-disabled (both a and b suppressed); line 2 has stub/b
    // disabled while stub/a reports on `bar`.
    expect(result.diagnostics.map((d) => d.ruleName)).toEqual(['stub/a']);
  });

  test('getInlineConfigNodes, getDisableDirectives, and suppression agree on Unicode whitespace', () => {
    for (const sep of ['\u00a0', '\u2028', '\v', '\f']) {
      let inlineCount = -1;
      let disableTypes: string[] = [];
      const loaded: LoadedPlugins = {
        plugins: [],
        rules: new Map<string, unknown>([
          [
            'stub/ws',
            {
              meta: { name: 'ws' },
              create(ctx: RuleContext) {
                return {
                  Program() {
                    inlineCount = ctx.sourceCode.getInlineConfigNodes().length;
                    disableTypes = ctx.sourceCode
                      .getDisableDirectives()
                      .directives.map((d) => `${d.type}:${d.value}`);
                  },
                  Identifier(node: unknown) {
                    ctx.report({ node: node as never, message: 'hit' });
                  },
                };
              },
            },
          ],
        ]),
      };
      const code = `/* eslint-disable${sep}stub/ws */\nfoo;\n`;
      const result = lintFile(
        {
          filePath: 'ws.js',
          text: code,
          rules: { 'stub/ws': { options: [] } },
          collectFixes: false,
          suggestionsMode: 'off',
        },
        loaded,
      );
      expect(result.parseError).toBeUndefined();
      expect(inlineCount).toBe(1);
      expect(disableTypes).toEqual(['disable:stub/ws']);
      expect(result.diagnostics).toEqual([]);
    }
  });

  test('merges multiple line disables on the same target line and keeps block enables independent', () => {
    const makeIdentRule = (id: string) => ({
      meta: { name: id },
      create(ctx: RuleContext) {
        return {
          Identifier(node: unknown) {
            ctx.report({ node: node as never, message: `hit:${id}` });
          },
        };
      },
    });
    const loaded = {
      plugins: [],
      rules: new Map<string, unknown>([
        ['stub/a', makeIdentRule('a')],
        ['stub/b', makeIdentRule('b')],
        ['stub/c', makeIdentRule('c')],
      ]),
    };
    const allRules = {
      'stub/a': { options: [] },
      'stub/b': { options: [] },
      'stub/c': { options: [] },
    };

    // Specific + specific merge on the same target line: both suppressed, third rule still fires.
    const merged = lintFile(
      {
        filePath: 'merge.js',
        text: '// eslint-disable-next-line stub/a\nfoo; // eslint-disable-line stub/b\n',
        rules: allRules,
        collectFixes: false,
        suggestionsMode: 'off',
      },
      loaded,
    );
    expect(merged.diagnostics.map((d) => d.ruleName)).toEqual(['stub/c']);

    // Wildcard-then-specific and specific-then-wildcard both suppress all rules on that line.
    for (const text of [
      '// eslint-disable-next-line\nfoo; // eslint-disable-line stub/a\n',
      '// eslint-disable-next-line stub/a\nfoo; // eslint-disable-line\n',
    ]) {
      const res = lintFile(
        {
          filePath: 'wildcard-merge.js',
          text,
          rules: allRules,
          collectFixes: false,
          suggestionsMode: 'off',
        },
        loaded,
      );
      expect(res.diagnostics).toEqual([]);
    }

    // Block enable on the target line does not clear an active disable-next-line.
    const blockIndependent = lintFile(
      {
        filePath: 'independent.js',
        text: '/* eslint-disable-next-line stub/a */\n/* eslint-enable stub/a */ foo;\n',
        rules: { 'stub/a': { options: [] } },
        collectFixes: false,
        suggestionsMode: 'off',
      },
      loaded,
    );
    expect(blockIndependent.diagnostics).toEqual([]);
  });

  test('ignores multiline disable-line directives and respects CR/LS/PS EOF terminators', () => {
    let inlineFirst: unknown;
    let inlineSecond: unknown;
    let problems: Array<{ message: string }> = [];
    const loaded = {
      plugins: [],
      rules: new Map<string, unknown>([
        [
          'stub/eol',
          {
            meta: { name: 'eol' },
            create(ctx: RuleContext) {
              return {
                Program() {
                  inlineFirst = ctx.sourceCode.getInlineConfigNodes();
                  inlineSecond = ctx.sourceCode.getInlineConfigNodes();
                  problems = ctx.sourceCode.getDisableDirectives().problems;
                },
                Identifier(node: unknown) {
                  ctx.report({ node: node as never, message: 'hit' });
                },
              };
            },
          },
        ],
      ]),
    };

    const multiline = lintFile(
      {
        filePath: 'multiline.js',
        text: 'foo; /* eslint-disable-line\n stub/eol */\n',
        rules: { 'stub/eol': { options: [] } },
        collectFixes: false,
        suggestionsMode: 'off',
      },
      loaded,
    );
    // getInlineConfigNodes is cached across calls and retains the malformed node.
    expect(inlineFirst).toBe(inlineSecond);
    expect(Array.isArray(inlineFirst) && inlineFirst.length).toBe(1);
    expect(problems).toHaveLength(1);
    expect(problems[0].message).toContain('should not span multiple lines');
    expect(multiline.diagnostics).toHaveLength(1);

    // Lone CR, U+2028 (LS), and U+2029 (PS) end lines identically at EOF.
    for (const eol of ['\r', '\u2028', '\u2029']) {
      const code = `const x = 1;${eol}// eslint-disable-next-line stub/eol${eol}`;
      let reported = 0;
      const eofRule = {
        plugins: [],
        rules: new Map<string, unknown>([
          [
            'stub/eol',
            {
              meta: { name: 'eol' },
              create(ctx: RuleContext) {
                return {
                  'Program:exit'(node: unknown) {
                    reported++;
                    ctx.report({
                      node: node as never,
                      loc: {
                        start: { line: 3, column: 0 },
                        end: { line: 3, column: 0 },
                      },
                      message: 'eof',
                    });
                  },
                };
              },
            },
          ],
        ]),
      };
      const res = lintFile(
        {
          filePath: 'unicode-eol.js',
          text: code,
          rules: { 'stub/eol': { options: [] } },
          collectFixes: false,
          suggestionsMode: 'off',
        },
        eofRule,
      );
      expect(reported).toBe(1);
      expect(res.diagnostics).toEqual([]);
    }
  });

  test('preserves column -1 diagnostics on disabled lines (no-abusive-eslint-disable / no-unlimited-disable)', () => {
    // Line 1 wildcard disable-line: rules reporting at column -1 must survive
    // with wire startPos clamped to 0, matching ESLint v10.
    const reportAtNegCol = (line: number) =>
      makeReportingPlugin((ctx) => {
        ctx.report({
          loc: {
            start: { line, column: -1 },
            end: { line, column: 20 },
          },
          message: 'unlimited disable',
        });
      });

    const line1 = lintFile(
      {
        filePath: 'first-line.js',
        text: 'value(); // eslint-disable-line\n',
        rules: { 'stub/probe': { options: [] } },
        collectFixes: false,
        suggestionsMode: 'off',
      },
      reportAtNegCol(1),
    );
    expect(line1.diagnostics).toHaveLength(1);
    expect(line1.diagnostics[0].startPos).toBe(0);

    // Consecutive line disables: line 2's column -1 must not wrap onto line 1.
    const line2 = lintFile(
      {
        filePath: 'second-line.js',
        text: 'a(); // eslint-disable-line\nb(); // eslint-disable-line\n',
        rules: { 'stub/probe': { options: [] } },
        collectFixes: false,
        suggestionsMode: 'off',
      },
      reportAtNegCol(2),
    );
    expect(line2.diagnostics).toHaveLength(1);

    // First-line block disable: column -1 is before (1, 0), so it survives.
    const block1 = lintFile(
      {
        filePath: 'block-first-line.js',
        text: '/* eslint-disable */\nvalue();\n',
        rules: { 'stub/probe': { options: [] } },
        collectFixes: false,
        suggestionsMode: 'off',
      },
      reportAtNegCol(1),
    );
    expect(block1.diagnostics).toHaveLength(1);
    expect(block1.diagnostics[0].startPos).toBe(0);
  });

  test('matches declared line and column before wire clamping for out-of-range locs', () => {
    const reportAt = (line: number, column: number) =>
      makeReportingPlugin((ctx) => {
        ctx.report({
          loc: { line, column },
          message: 'out-of-range',
        });
      });

    // 1-line file without trailing newline: { line: 2, column: 0 } survives
    // line 1's disable-line (wire startPos clamps to EOF), while disable-next-line
    // targeting line 2 suppresses it.
    const noEolDisableLine = 'value(); // eslint-disable-line stub/probe';
    const survived = lintFile(
      {
        filePath: 'no-eol.js',
        text: noEolDisableLine,
        rules: { 'stub/probe': { options: [] } },
        collectFixes: false,
        suggestionsMode: 'off',
      },
      reportAt(2, 0),
    );
    expect(survived.diagnostics).toHaveLength(1);
    expect(survived.diagnostics[0].startPos).toBe(noEolDisableLine.length);

    const suppressedByNextLine = lintFile(
      {
        filePath: 'no-eol-next.js',
        text: 'value(); // eslint-disable-next-line stub/probe',
        rules: { 'stub/probe': { options: [] } },
        collectFixes: false,
        suggestionsMode: 'off',
      },
      reportAt(2, 0),
    );
    expect(suppressedByNextLine.diagnostics).toEqual([]);

    // { line: 1, column: 999 } stays on line 1 (not overflowed onto line 2).
    const overflowCol = lintFile(
      {
        filePath: 'overflow-col.js',
        text: 'a();\nb(); // eslint-disable-line stub/probe\n',
        rules: { 'stub/probe': { options: [] } },
        collectFixes: false,
        suggestionsMode: 'off',
      },
      reportAt(1, 999),
    );
    expect(overflowCol.diagnostics).toHaveLength(1);

    // { line: 0, column: 0 } is not collapsed onto line 1's disable-line.
    const lineZero = lintFile(
      {
        filePath: 'line-zero.js',
        text: 'a(); // eslint-disable-line stub/probe\n',
        rules: { 'stub/probe': { options: [] } },
        collectFixes: false,
        suggestionsMode: 'off',
      },
      reportAt(0, 0),
    );
    expect(lineZero.diagnostics).toHaveLength(1);
    expect(lineZero.ruleErrors ?? []).toEqual([]);
  });

  test('columns below -1 fall inside the preceding line disable interval, matching ESLint', () => {
    const reportAt = (line: number, column: number) =>
      makeReportingPlugin((ctx) => {
        ctx.report({
          loc: { line, column },
          message: 'negative-col',
        });
      });

    // ESLint ends line 1's suppression at 0-based (line 2, column -1), so
    // (line 2, column -2) still falls inside line 1's disable-line interval.
    const line2ColMinus2 = lintFile(
      {
        filePath: 'neg-col-2.js',
        text: 'value(); // eslint-disable-line stub/probe\nsecond();\n',
        rules: { 'stub/probe': { options: [] } },
        collectFixes: false,
        suggestionsMode: 'off',
      },
      reportAt(2, -2),
    );
    expect(line2ColMinus2.ruleErrors ?? []).toEqual([]);
    expect(line2ColMinus2.diagnostics).toEqual([]);

    // Same boundary for disable-next-line (targets line 2, ends at (3, -1)).
    const nextLineColMinus2 = lintFile(
      {
        filePath: 'neg-col-next.js',
        text: '// eslint-disable-next-line stub/probe\nsecond();\nthird();\n',
        rules: { 'stub/probe': { options: [] } },
        collectFixes: false,
        suggestionsMode: 'off',
      },
      reportAt(3, -2),
    );
    expect(nextLineColMinus2.ruleErrors ?? []).toEqual([]);
    expect(nextLineColMinus2.diagnostics).toEqual([]);

    // (line 1, column -2) has no preceding line 0 directive and stays unsuppressed.
    const line1ColMinus2 = lintFile(
      {
        filePath: 'neg-col-1.js',
        text: 'value(); // eslint-disable-line stub/probe\n',
        rules: { 'stub/probe': { options: [] } },
        collectFixes: false,
        suggestionsMode: 'off',
      },
      reportAt(1, -2),
    );
    expect(line1ColMinus2.ruleErrors ?? []).toEqual([]);
    expect(line1ColMinus2.diagnostics).toHaveLength(1);

    // Fractional columns in [-1, 0) (e.g. -0.5) fall outside both line 1's
    // interval [(1, 0), (2, -1)) and line 2's interval [(2, 0), (3, -1)).
    const line2ColMinusHalf = lintFile(
      {
        filePath: 'neg-col-half.js',
        text: 'value(); // eslint-disable-line stub/probe\nsecond();\n',
        rules: { 'stub/probe': { options: [] } },
        collectFixes: false,
        suggestionsMode: 'off',
      },
      reportAt(2, -0.5),
    );
    expect(line2ColMinusHalf.ruleErrors ?? []).toEqual([]);
    expect(line2ColMinusHalf.diagnostics).toHaveLength(1);

    // Fractional columns strictly below -1 (e.g. -1.5) still fall inside line 1.
    const line2ColMinusOneHalf = lintFile(
      {
        filePath: 'neg-col-1-5.js',
        text: 'value(); // eslint-disable-line stub/probe\nsecond();\n',
        rules: { 'stub/probe': { options: [] } },
        collectFixes: false,
        suggestionsMode: 'off',
      },
      reportAt(2, -1.5),
    );
    expect(line2ColMinusOneHalf.ruleErrors ?? []).toEqual([]);
    expect(line2ColMinusOneHalf.diagnostics).toEqual([]);

    // NaN column matches ESLint's compareLocations: line 1's closing enable at
    // (2, -1) does not fire because `-1 - NaN <= 0` is false, while line 2's
    // disable at (2, 0) also does not fire (`0 - NaN <= 0` is false).
    const nanColLine1Disabled = lintFile(
      {
        filePath: 'nan-col-line1.js',
        text: 'first(); // eslint-disable-line stub/probe\nsecond();\n',
        rules: { 'stub/probe': { options: [] } },
        collectFixes: false,
        suggestionsMode: 'off',
      },
      reportAt(2, Number.NaN),
    );
    expect(nanColLine1Disabled.ruleErrors ?? []).toEqual([]);
    expect(nanColLine1Disabled.diagnostics).toEqual([]);

    const nanColLine2Disabled = lintFile(
      {
        filePath: 'nan-col-line2.js',
        text: 'first();\nsecond(); // eslint-disable-line stub/probe\n',
        rules: { 'stub/probe': { options: [] } },
        collectFixes: false,
        suggestionsMode: 'off',
      },
      reportAt(2, Number.NaN),
    );
    expect(nanColLine2Disabled.ruleErrors ?? []).toEqual([]);
    expect(nanColLine2Disabled.diagnostics).toHaveLength(1);
  });

  test('plugin mutations to comments, getDisableDirectives, or getInlineConfigNodes cannot alter suppression', () => {
    const makePlugins = (
      mutate: (ctx: RuleContext) => void,
    ): LoadedPlugins => ({
      plugins: [],
      rules: new Map<string, unknown>([
        [
          'demo/report',
          {
            meta: { name: 'report' },
            create(ctx: RuleContext) {
              return {
                CallExpression(node: unknown) {
                  ctx.report({ node: node as never, message: 'hit' });
                },
              };
            },
          },
        ],
        [
          'demo/inspect',
          {
            meta: { name: 'inspect' },
            create(ctx: RuleContext) {
              return {
                Program() {
                  mutate(ctx);
                },
              };
            },
          },
        ],
      ]),
    });

    const rules = {
      'demo/report': { options: [] },
      'demo/inspect': { options: [] },
    };

    const mutateDirectives = makePlugins((ctx) => {
      const { directives } = ctx.sourceCode.getDisableDirectives();
      directives.pop();
      if (directives[0]) {
        directives[0].type = 'enable';
        directives[0].value = 'other/rule';
        directives[0].node.loc.start.line = 999;
      }
      ctx.sourceCode.getInlineConfigNodes().pop();
    });

    // Disable followed by enable: popping the enable entry must not hide the report.
    const withEnable = lintFile(
      {
        filePath: 'mutate-enable.js',
        text: '/* eslint-disable demo/report */\n/* eslint-enable demo/report */\ncall();\n',
        rules,
        collectFixes: false,
        suggestionsMode: 'off',
      },
      mutateDirectives,
    );
    expect(withEnable.ruleErrors ?? []).toEqual([]);
    expect(withEnable.diagnostics).toHaveLength(1);

    // Disable only: popping the disable entry must not expose the report.
    const disableOnly = lintFile(
      {
        filePath: 'mutate-disable.js',
        text: '/* eslint-disable demo/report */\ncall();\n',
        rules,
        collectFixes: false,
        suggestionsMode: 'off',
      },
      mutateDirectives,
    );
    expect(disableOnly.ruleErrors ?? []).toEqual([]);
    expect(disableOnly.diagnostics).toEqual([]);

    // Mutating comment.loc / comment.value / comment.type directly BEFORE any
    // directive query must produce the same result as querying first.
    const enableBoundaryCode =
      '/* eslint-disable demo/report */\n/* eslint-enable demo/report */ call();\n';
    for (const queryBeforeMutate of [false, true]) {
      const res = lintFile(
        {
          filePath: `mutate-comment-${queryBeforeMutate ? 'after' : 'before'}.js`,
          text: enableBoundaryCode,
          rules,
          collectFixes: false,
          suggestionsMode: 'off',
        },
        makePlugins((ctx) => {
          if (queryBeforeMutate) {
            ctx.sourceCode.getInlineConfigNodes();
          }
          const enable = ctx.sourceCode.getAllComments()[1];
          enable.loc.start.line += 1;
          enable.loc.end.line += 1;
          enable.value = 'mutated';
          enable.type = 'Shebang';
        }),
      );
      expect(res.ruleErrors ?? []).toEqual([]);
      expect(res.diagnostics).toHaveLength(1);
    }
  });

  test('caches getInlineConfigNodes/getDisableDirectives without reading mutable ast.comments values', () => {
    const comments = Array.from(
      { length: 100 },
      (_, i) => `/* note ${i} */`,
    ).join('\n');
    const code = `${comments}\n/* eslint-disable */\nalert(1);\n`;
    let astCommentValueReads = 0;
    let astCommentCount = 0;
    let inline1: unknown[] | undefined;
    let inline2: unknown[] | undefined;
    let disables1: { directives: unknown[]; problems: unknown[] } | undefined;
    let disables2: { directives: unknown[]; problems: unknown[] } | undefined;
    const loaded: LoadedPlugins = {
      plugins: [],
      rules: new Map<string, unknown>([
        [
          'stub/inspect',
          {
            meta: { name: 'inspect' },
            create(ctx: RuleContext) {
              return {
                Program() {
                  const astComments = (
                    ctx.sourceCode.ast as unknown as {
                      comments: Array<{ value: string }>;
                    }
                  ).comments;
                  astCommentCount = astComments.length;
                  for (const comment of astComments) {
                    const raw = comment.value;
                    Object.defineProperty(comment, 'value', {
                      configurable: true,
                      enumerable: true,
                      get() {
                        astCommentValueReads++;
                        return raw;
                      },
                    });
                  }
                  inline1 = ctx.sourceCode.getInlineConfigNodes();
                  inline2 = ctx.sourceCode.getInlineConfigNodes();
                  disables1 = ctx.sourceCode.getDisableDirectives();
                  disables2 = ctx.sourceCode.getDisableDirectives();
                },
                CallExpression(node: unknown) {
                  ctx.report({ node: node as never, message: 'hit' });
                },
              };
            },
          },
        ],
      ]),
    };
    const res = lintFile(
      {
        filePath: 'single-pass.js',
        text: code,
        rules: { 'stub/inspect': { options: [] } },
        collectFixes: false,
        suggestionsMode: 'off',
      },
      loaded,
    );
    expect(res.ruleErrors ?? []).toEqual([]);
    expect(res.diagnostics).toEqual([]);
    expect(astCommentCount).toBe(101);
    expect(inline1).toBe(inline2);
    expect(inline1).toHaveLength(1);
    expect(disables1).toBe(disables2);
    expect(disables1?.directives).toHaveLength(1);
    // Directive parsing reads immutable projected comment entries rather than
    // mutable plugin-facing `ast.comments` objects.
    expect(astCommentValueReads).toBe(0);
  });

  test('wrapping ctx.sourceCode in a Proxy on the first rule cannot bypass file-wide disable directives', () => {
    const code = '/* eslint-disable demo/report */\nfirst();';
    const loaded: LoadedPlugins = {
      plugins: [],
      rules: new Map<string, unknown>([
        [
          'demo/observer',
          {
            meta: { name: 'observer' },
            create(ctx: RuleContext) {
              return {
                Program() {
                  Reflect.set(ctx, 'sourceCode', new Proxy(ctx.sourceCode, {}));
                },
              };
            },
          },
        ],
        [
          'demo/report',
          {
            meta: { name: 'report', fixable: 'whitespace' },
            create(ctx: RuleContext) {
              return {
                Program(node: unknown) {
                  ctx.report({
                    node: node as never,
                    message: 'missing eol',
                    fix: (fixer) =>
                      fixer.insertTextAfterRange(
                        [code.length, code.length],
                        '\n',
                      ),
                  });
                },
              };
            },
          },
        ],
      ]),
    };

    const res = lintFile(
      {
        filePath: 'proxy-source-code.js',
        text: code,
        rules: {
          'demo/observer': { options: [] },
          'demo/report': { options: [] },
        },
        collectFixes: true,
        suggestionsMode: 'off',
      },
      loaded,
    );
    expect(res.ruleErrors ?? []).toEqual([]);
    expect(res.diagnostics).toEqual([]);
    expect(res.fixes).toEqual([]);
  });

  test('preserves omitted column for disable-directive matching while defaulting wire offset to 0', () => {
    const eofText = '// eslint-disable-next-line stub/probe\n';

    const reportLineOnly = makeReportingPlugin((ctx) => {
      ctx.report({
        loc: { line: ctx.sourceCode.lines.length } as never,
        message: 'last line',
      });
    });
    const reportRangeLineOnly = makeReportingPlugin((ctx) => {
      ctx.report({
        loc: { start: { line: ctx.sourceCode.lines.length } } as never,
        message: 'last line range',
      });
    });
    const reportExplicitCol0 = makeReportingPlugin((ctx) => {
      ctx.report({
        loc: { line: ctx.sourceCode.lines.length, column: 0 },
        message: 'last line col 0',
      });
    });

    const lineOnlyRes = lintFile(
      {
        filePath: 'eof-line-only.js',
        text: eofText,
        rules: { 'stub/probe': { options: [] } },
        collectFixes: false,
        suggestionsMode: 'off',
      },
      reportLineOnly,
    );
    expect(lineOnlyRes.diagnostics).toHaveLength(1);
    expect(lineOnlyRes.diagnostics[0].startPos).toBe(eofText.length);
    expect(lineOnlyRes.diagnostics[0].endPos).toBe(eofText.length);

    const rangeLineOnlyRes = lintFile(
      {
        filePath: 'eof-range-line-only.js',
        text: eofText,
        rules: { 'stub/probe': { options: [] } },
        collectFixes: false,
        suggestionsMode: 'off',
      },
      reportRangeLineOnly,
    );
    expect(rangeLineOnlyRes.diagnostics).toHaveLength(1);
    expect(rangeLineOnlyRes.diagnostics[0].startPos).toBe(eofText.length);

    const explicitCol0Res = lintFile(
      {
        filePath: 'eof-col0.js',
        text: eofText,
        rules: { 'stub/probe': { options: [] } },
        collectFixes: false,
        suggestionsMode: 'off',
      },
      reportExplicitCol0,
    );
    expect(explicitCol0Res.diagnostics).toEqual([]);

    // Omitted column on line 2 still falls inside line 1's disable-line
    // interval and block-disable from line 1, matching ESLint's compareLocations.
    const prevLineDisable = lintFile(
      {
        filePath: 'prev-line-disable.js',
        text: 'a(); // eslint-disable-line stub/probe\n',
        rules: { 'stub/probe': { options: [] } },
        collectFixes: false,
        suggestionsMode: 'off',
      },
      reportLineOnly,
    );
    expect(prevLineDisable.diagnostics).toEqual([]);
  });

  test('treats explicit column: null as 0 (distinct from omitted undefined) for disable directives and autofixes', () => {
    const disabledCode =
      '// eslint-disable-next-line demo/probe\nbefore();\nafter();\n';
    const enabledCode = '// ordinary comment\nbefore();\nafter();\n';

    const makeNullColumnPlugin = (
      form: 'position' | 'range' | 'node',
    ): LoadedPlugins => ({
      plugins: [],
      rules: new Map<string, unknown>([
        [
          'demo/probe',
          {
            meta: { name: 'probe', fixable: 'code' },
            create(ctx: RuleContext) {
              return {
                Identifier(node: { name?: string; range?: [number, number] }) {
                  if (node.name !== 'before') return;
                  if (form === 'position') {
                    ctx.report({
                      loc: { line: 2, column: null } as never,
                      message: 'rename before',
                      fix: (fixer) =>
                        fixer.replaceText(node as never, 'changed'),
                    });
                  } else if (form === 'range') {
                    ctx.report({
                      loc: {
                        start: { line: 2, column: null },
                        end: { line: 2, column: 6 },
                      } as never,
                      message: 'rename before',
                      fix: (fixer) =>
                        fixer.replaceText(node as never, 'changed'),
                    });
                  } else {
                    ctx.report({
                      node: {
                        type: 'Identifier',
                        loc: {
                          start: { line: 2, column: null },
                          end: { line: 2, column: 6 },
                        },
                      } as never,
                      message: 'rename before',
                      fix: (fixer) =>
                        fixer.replaceText(node as never, 'changed'),
                    });
                  }
                },
              };
            },
          },
        ],
      ]),
    });

    for (const form of ['position', 'range', 'node'] as const) {
      const suppressed = lintFile(
        {
          filePath: `null-col-disabled-${form}.ts`,
          text: disabledCode,
          rules: { 'demo/probe': { options: [] } },
          collectFixes: true,
          suggestionsMode: 'off',
        },
        makeNullColumnPlugin(form),
      );
      expect(suppressed.ruleErrors ?? []).toEqual([]);
      expect(suppressed.diagnostics).toEqual([]);
      expect(suppressed.fixes).toEqual([]);

      const reported = lintFile(
        {
          filePath: `null-col-enabled-${form}.ts`,
          text: enabledCode,
          rules: { 'demo/probe': { options: [] } },
          collectFixes: true,
          suggestionsMode: 'off',
        },
        makeNullColumnPlugin(form),
      );
      expect(reported.ruleErrors ?? []).toEqual([]);
      expect(reported.diagnostics).toHaveLength(1);
      expect(reported.fixes).toHaveLength(1);
    }
  });
});
